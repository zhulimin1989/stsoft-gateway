package model

import (
	"crypto/subtle"
	"regexp"
)

// ProviderAccountRef is an opaque, non-secret control-plane identifier. Empty
// is accepted during the SHADOW rollout. Non-empty values are preserved
// exactly and constrained to a small portable ASCII alphabet so Gateway and
// Billing can join on the value without UUID/vendor-format assumptions.
var providerAccountRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func IsValidProviderAccountRef(ref string) bool {
	return ref == "" || providerAccountRefPattern.MatchString(ref)
}

// ProviderAccountRefMatchesSecret reports an exact byte-for-byte conflict
// without normalizing either value. Callers use it after credential decryption
// so an opaque account identity can never become a plaintext API key. Empty
// values are not identities or credentials and therefore never conflict.
func ProviderAccountRefMatchesSecret(ref, secret string) bool {
	if ref == "" || secret == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(ref), []byte(secret)) == 1
}
