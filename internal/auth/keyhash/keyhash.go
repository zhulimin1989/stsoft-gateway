// Package keyhash centralises the algorithm that turns a raw user API key
// into its KeyMeta lookup hash. The algorithm and secret MUST match
// the control-server side (tokenplatform-control-server/internal/keyhash).
// A mismatch makes every key issued by control-server fail validation at
// the gateway.
//
// Contract (also enforced by cross-repo test vectors):
//
//	hash = hex(HMAC-SHA256(rawKey, secret))
//
// Output is lowercase hex, exactly 64 characters.
//
// Why HMAC and not plain SHA256: without a secret, anyone who learns a raw
// key can independently compute its hash and look up the KeyMeta record;
// the database column then leaks as much as the raw key would. HMAC with a
// process-private secret prevents the data-at-rest leak from being usable.
//
// Secret rotation: hash output changes when secret rotates, but the
// platform indexes balance / quota state by KeyID (stable), so a rotation
// only requires re-issuing fresh KeyHash entries from raw keys. Raw keys
// are not stored — they must be re-derived from a key vault or, more
// practically, customers must rotate their keys.
//
// 2026-05-16: package restored after an inadvertent revert that demoted the
// gateway side to plain SHA-256 while control-server kept HMAC-SHA256 —
// the divergence broke every API key validation in production. Restored
// byte-for-byte to keep both sides interoperable.
package keyhash

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// Compute returns hex(HMAC-SHA256(rawKey, secret)).
// Both arguments are treated as opaque byte strings; callers must trim
// or normalize before calling. Returns a 64-char lowercase hex string.
//
// Panics if secret is empty — that would silently degrade the HMAC into
// a (broken) SHA256-keyed-by-empty-string and defeat the whole point of
// switching from plain SHA256. Callers must validate config at startup.
func Compute(rawKey, secret string) string {
	if secret == "" {
		panic("keyhash: HMAC secret is empty; this would silently fall back to an unkeyed digest")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(rawKey))
	return hex.EncodeToString(mac.Sum(nil))
}
