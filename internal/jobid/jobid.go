// Package jobid implements HMAC-signed, self-contained video task job ids
// (ADR-0017 §4). A job id carries all routing information needed to poll an
// async upstream task without any request body, model hint, or server-side
// state, and is tamper-proofed with HMAC-SHA256 plus tenant scope binding.
//
// The package depends only on the standard library.
//
// Wire format:
//
//	video_<kid>_<base64url(payloadJSON)>_<base64url(hmac_sha256(secret[kid], payloadJSON))>
//
// base64url is RawURLEncoding (no padding). The HMAC is computed over the raw
// canonical JSON bytes of the payload; verification operates on the decoded
// payload segment bytes, never on re-serialized JSON.
package jobid

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"strings"
	"time"
)

// Prefix is the fixed leading marker of every video job id.
const Prefix = "video_"

// KindVideoTask is the only payload kind accepted by this codec.
const KindVideoTask = "video_task"

// Version is the payload schema version stamped into new ids.
const Version = 1

// Sentinel errors returned by DecodeAndVerify and NewCodec. Callers map these
// to distinct HTTP status codes; compare with errors.Is.
var (
	// ErrMalformed covers structural failures: bad prefix, missing segments,
	// invalid base64, non-JSON payload, or unsupported payload version.
	ErrMalformed = errors.New("jobid: malformed id")
	// ErrUnknownKID means the id references a key id absent from the codec.
	ErrUnknownKID = errors.New("jobid: unknown key id")
	// ErrBadSignature means the HMAC did not verify.
	ErrBadSignature = errors.New("jobid: bad signature")
	// ErrExpired means now is past the payload EXP.
	ErrExpired = errors.New("jobid: expired")
	// ErrWrongKind means the payload kind is not "video_task".
	ErrWrongKind = errors.New("jobid: wrong kind")
)

// Payload is the canonical JSON body embedded in a job id. Field order is
// fixed by struct declaration order via encoding/json Marshal.
type Payload struct {
	V          int    `json:"v"`           // schema version, =1
	Kind       string `json:"kind"`        // "video_task"
	Wire       string `json:"wire"`        // upstream wire protocol, e.g. "ark"
	ProviderID string `json:"provider_id"` // control-plane provider id
	BaseURLID  string `json:"base_url_id"` // optional base URL id, may be empty
	Model      string `json:"model"`       // upstream model name
	UpTaskID   string `json:"up_task_id"`  // upstream task id (cgt-*)
	UpKeyRef   string `json:"up_key_ref"`  // keypool stable reference, never a plaintext key
	ScopeHash  string `json:"scope_hash"`  // tenant binding, see ScopeHash
	IAT        int64  `json:"iat"`         // issued-at, unix seconds
	EXP        int64  `json:"exp"`         // expiry, unix seconds; id is valid while now <= exp
	Nonce      string `json:"nonce"`       // 8 random bytes, base64url
}

// Codec signs and verifies job ids. It holds one or more HMAC secrets keyed
// by kid; Encode always signs with the active kid, DecodeAndVerify selects
// the secret named by the id, which enables key rotation.
type Codec struct {
	secrets   map[string][]byte
	activeKID string
}

// sigB64Len is the length of a base64url-encoded (unpadded) HMAC-SHA256
// signature: 32 bytes -> 43 chars. Because '_' is part of the base64url
// alphabet, segment splitting relies on this fixed length: the signature is
// always the trailing 43 characters, preceded by a '_' separator.
const sigB64Len = 43

// b64 is the id segment encoding: base64url, no padding, canonical
// (strict) trailing-bit checking on decode to rule out id malleability.
var b64 = base64.RawURLEncoding.Strict()

// NewCodec builds a Codec. It rejects an activeKID missing from secrets,
// empty secrets, empty kids, and kids containing '_' (which would make the
// wire format ambiguous).
func NewCodec(secrets map[string][]byte, activeKID string) (*Codec, error) {
	if len(secrets) == 0 {
		return nil, errors.New("jobid: no secrets configured")
	}
	cp := make(map[string][]byte, len(secrets))
	for kid, secret := range secrets {
		if kid == "" {
			return nil, errors.New("jobid: empty kid")
		}
		if strings.ContainsRune(kid, '_') {
			return nil, fmt.Errorf("jobid: kid %q contains '_'", kid)
		}
		if len(secret) == 0 {
			return nil, fmt.Errorf("jobid: empty secret for kid %q", kid)
		}
		// Defensive copy: the codec must not observe later caller mutation.
		cp[kid] = append([]byte(nil), secret...)
	}
	if _, ok := cp[activeKID]; !ok {
		return nil, fmt.Errorf("jobid: active kid %q not in secrets", activeKID)
	}
	return &Codec{secrets: cp, activeKID: activeKID}, nil
}

// Encode signs p with the active kid and returns the job id string.
// It stamps V=1 when p.V is zero and Kind=KindVideoTask when p.Kind is
// empty, and generates a fresh crypto/rand nonce when p.Nonce is empty.
func (c *Codec) Encode(p Payload) (string, error) {
	if p.V == 0 {
		p.V = Version
	}
	if p.Kind == "" {
		p.Kind = KindVideoTask
	}
	if p.Nonce == "" {
		var nb [8]byte
		if _, err := rand.Read(nb[:]); err != nil {
			return "", fmt.Errorf("jobid: nonce generation: %w", err)
		}
		p.Nonce = b64.EncodeToString(nb[:])
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("jobid: payload marshal: %w", err)
	}
	sig := sign(c.secrets[c.activeKID], payload)
	return Prefix + c.activeKID +
		"_" + b64.EncodeToString(payload) +
		"_" + b64.EncodeToString(sig), nil
}

// DecodeAndVerify parses id, verifies its HMAC with the secret named by the
// embedded kid, and validates kind, version, and expiry against now.
// Check order: format -> kid -> signature -> JSON parse -> kind/version -> exp.
// The signature is always verified before the payload bytes reach the JSON
// parser. Expiry uses unix-second resolution: the id stays valid while
// now.Unix() <= EXP (now==exp is valid); ErrExpired only after that second.
func (c *Codec) DecodeAndVerify(id string, now time.Time) (Payload, error) {
	rest, ok := strings.CutPrefix(id, Prefix)
	if !ok {
		return Payload{}, ErrMalformed
	}
	kid, rest, ok := strings.Cut(rest, "_")
	if !ok || kid == "" {
		return Payload{}, ErrMalformed
	}
	// rest = <payload_b64> '_' <sig_b64>; payload may itself contain '_',
	// so split by the fixed signature length from the right.
	if len(rest) < sigB64Len+2 { // at least 1 payload char + '_' + signature
		return Payload{}, ErrMalformed
	}
	sep := len(rest) - sigB64Len - 1
	if rest[sep] != '_' {
		return Payload{}, ErrMalformed
	}
	payloadBytes, err := b64.DecodeString(rest[:sep])
	if err != nil {
		return Payload{}, ErrMalformed
	}
	sig, err := b64.DecodeString(rest[sep+1:])
	if err != nil {
		return Payload{}, ErrMalformed
	}
	secret, ok := c.secrets[kid]
	if !ok {
		return Payload{}, ErrUnknownKID
	}
	if !hmac.Equal(sig, sign(secret, payloadBytes)) {
		return Payload{}, ErrBadSignature
	}
	var p Payload
	if err := json.Unmarshal(payloadBytes, &p); err != nil {
		return Payload{}, ErrMalformed
	}
	if p.Kind != KindVideoTask {
		return Payload{}, ErrWrongKind
	}
	if p.V != Version {
		return Payload{}, ErrMalformed
	}
	if now.Unix() > p.EXP {
		return Payload{}, ErrExpired
	}
	return p, nil
}

// ScopeHash computes base64url(hmac_sha256(secret, productID||0x00||userID||0x00||inboundKeyID)).
// The NUL separator prevents concatenation ambiguity between fields.
func ScopeHash(secret []byte, productID, userID, inboundKeyID string) string {
	mac := hmac.New(sha256.New, secret)
	writeString(mac, productID)
	writeString(mac, "\x00")
	writeString(mac, userID)
	writeString(mac, "\x00")
	writeString(mac, inboundKeyID)
	return b64.EncodeToString(mac.Sum(nil))
}

// Hash returns the hex-encoded SHA-256 of id, for logging without exposing
// the full id.
func Hash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

// sign returns hmac_sha256(secret, payload).
func sign(secret, payload []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write(payload) // hash.Hash.Write never returns an error
	return mac.Sum(nil)
}

// writeString feeds s into the mac; hash.Hash.Write never returns an error.
func writeString(mac hash.Hash, s string) {
	_, _ = mac.Write([]byte(s))
}
