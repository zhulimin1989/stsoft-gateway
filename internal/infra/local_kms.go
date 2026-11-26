package infra

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/hkdf"
)

// secureRand is the entropy source for nonce generation. crypto/rand reads
// the OS CSPRNG; we alias it here so tests can swap in deterministic
// readers without touching call sites.
var secureRand io.Reader = cryptorand.Reader

// LocalKMSDecryptor decrypts vendor API key ciphertext using a shared
// secret configured in gateway.yaml. Intended as the fallback path when
// AWS KMS is not available (on-premise / dev / migration phases).
//
// Cryptographic scheme (audit-friendly choices, no rolled crypto):
//
//   1. HKDF-SHA256(secret, salt="gw-vendor-key-v1", info="aes-256-gcm")
//      derives a 32-byte AES-256 key. HMAC-SHA256 is the underlying
//      primitive (RFC 5869).
//   2. AES-256-GCM encrypts the plaintext with a fresh 12-byte nonce.
//      GCM provides authenticated encryption — both confidentiality and
//      tamper detection in one operation.
//   3. Wire format: nonce(12) || ciphertext || tag(16), base64-encoded.
//
// Threat model:
//   - Anyone holding the shared secret can decrypt; treat the secret as
//     a long-lived symmetric key (rotate via control-plane migration).
//   - Worse than AWS KMS (no IAM separation), better than plaintext.
//
// See cmd/gateway-local-encrypt for an ops helper that produces the
// `enc:local:<base64>` ciphertext format the control plane should write
// into KeyPoolConfig.plaintext.
type LocalKMSDecryptor struct {
	derivedKey []byte
	// secretFingerprint is sha256(secret)[:6] hex — used in decrypt
	// error messages so ops can cross-check whether publisher and
	// gateway are running the same KMS_HMAC_SECRET without logging
	// the secret itself. Stable across restarts of the same process
	// for the same secret value.
	secretFingerprint string
}

const (
	// localKMSPrefix marks ciphertext encrypted by LocalKMSDecryptor so
	// the dispatcher can route to the right decryptor at runtime.
	localKMSPrefix = "local:"
	// HKDF salt + info are version-tagged so we can rotate the derivation
	// scheme without breaking already-encrypted data (bump v1 -> v2).
	localKMSSalt = "gw-vendor-key-v1"
	localKMSInfo = "aes-256-gcm"
	// GCM standard: 12-byte nonce + 16-byte tag. AES-256 → 32-byte key.
	localKMSNonceLen = 12
)

// NewLocalKMSDecryptor builds a decryptor from a shared secret string.
// The secret SHOULD be at least 32 chars / 256 bits of entropy; shorter
// secrets are accepted to remain useful in dev but yield weak keys.
func NewLocalKMSDecryptor(secret string) (*LocalKMSDecryptor, error) {
	if secret == "" {
		return nil, errors.New("local kms: shared secret is empty")
	}
	derived := make([]byte, 32) // AES-256
	r := hkdf.New(sha256.New, []byte(secret), []byte(localKMSSalt), []byte(localKMSInfo))
	if _, err := io.ReadFull(r, derived); err != nil {
		return nil, fmt.Errorf("local kms: hkdf derive: %w", err)
	}
	sum := sha256.Sum256([]byte(secret))
	fingerprint := fmt.Sprintf("%x", sum[:3]) // 6 hex chars; enough to cross-check, not enough to attack
	return &LocalKMSDecryptor{derivedKey: derived, secretFingerprint: fingerprint}, nil
}

// SecretFingerprint exposes a short non-reversible fingerprint of the
// configured shared secret (sha256(secret)[:6] hex). Safe to log; ops use
// it to confirm publisher and gateway are configured with the same
// KMS_HMAC_SECRET. Returns "" if the decryptor was built without a secret
// (test fixtures).
func (d *LocalKMSDecryptor) SecretFingerprint() string {
	if d == nil {
		return ""
	}
	return d.secretFingerprint
}

// Decrypt accepts ciphertext that may carry the `local:` sub-prefix (the
// outer `enc:` prefix is stripped by DecryptKeyValue). Without the
// `local:` sub-prefix we assume the ciphertext was produced by AWS KMS
// and bail out — wiring guarantees only the matching decryptor is used,
// but defense-in-depth costs nothing.
func (d *LocalKMSDecryptor) Decrypt(_ context.Context, ciphertext string) (string, error) {
	payload := ciphertext
	if len(payload) >= len(localKMSPrefix) && payload[:len(localKMSPrefix)] == localKMSPrefix {
		payload = payload[len(localKMSPrefix):]
	} else {
		return "", fmt.Errorf("local kms: missing 'local:' sub-prefix (got %q); ciphertext was not produced by this decryptor — check whether publisher wrote AWS-KMS ciphertext while gateway is in HMAC mode", safeCiphertextHead(ciphertext))
	}

	blob, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return "", fmt.Errorf("local kms: base64 decode failed (payload_len=%d, head=%q): %w", len(payload), safeCiphertextHead(payload), err)
	}
	if len(blob) < localKMSNonceLen+16 {
		return "", fmt.Errorf("local kms: ciphertext too short (got %d bytes, need >= %d = nonce+tag)", len(blob), localKMSNonceLen+16)
	}

	nonce := blob[:localKMSNonceLen]
	ct := blob[localKMSNonceLen:]

	block, err := aes.NewCipher(d.derivedKey)
	if err != nil {
		return "", fmt.Errorf("local kms: cipher init: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("local kms: gcm init: %w", err)
	}
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		// gcm.Open failure with valid blob length almost always means
		// wrong derived key (= publisher used a different KMS_HMAC_SECRET
		// or HKDF salt/info constants drifted). Include the gateway-side
		// fingerprint so ops can compare against publisher's. Format:
		//   gateway_secret_fp=ab12cd ciphertext_total=128 nonce_len=12 body_len=116
		return "", fmt.Errorf(
			"local kms: gcm open authentication failed — derived AES key does not match the ciphertext's key (gateway_secret_fp=%s ciphertext_total=%d nonce_len=%d body_len=%d). Most likely: publisher and gateway are configured with DIFFERENT KMS_HMAC_SECRET values, or publisher rotated the secret and gateway hasn't restarted with the new one. Compare this gateway_secret_fp against `sha256(secret)[:6]` on the publisher host. Underlying: %w",
			d.secretFingerprint, len(blob), localKMSNonceLen, len(ct), err)
	}
	return string(plain), nil
}

// safeCiphertextHead returns a short prefix of the ciphertext suitable
// for logging (first 12 chars max). Even if the payload turns out to
// actually be plaintext-ish, 12 chars of a base64 blob is far from
// reversing AES-GCM — and helps ops eyeball whether the right prefix
// shape arrived (e.g. base64 vs URL-safe base64 vs raw bytes).
func safeCiphertextHead(s string) string {
	const max = 12
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

// LocalKMSEncrypt is the inverse of Decrypt — call sites: cmd/gateway-local-encrypt
// helper that ops uses to produce ciphertext for KeyPoolConfig.plaintext.
// Returns "local:<base64>" (without the outer `enc:` prefix; the caller
// stitches `enc:` + this value).
func LocalKMSEncrypt(secret, plaintext string) (string, error) {
	d, err := NewLocalKMSDecryptor(secret)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(d.derivedKey)
	if err != nil {
		return "", fmt.Errorf("local kms: cipher init: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("local kms: gcm init: %w", err)
	}
	nonce := make([]byte, localKMSNonceLen)
	if _, err := io.ReadFull(secureRand, nonce); err != nil {
		return "", fmt.Errorf("local kms: nonce: %w", err)
	}
	ct := gcm.Seal(nil, nonce, []byte(plaintext), nil)
	blob := make([]byte, 0, len(nonce)+len(ct))
	blob = append(blob, nonce...)
	blob = append(blob, ct...)
	return localKMSPrefix + base64.StdEncoding.EncodeToString(blob), nil
}
