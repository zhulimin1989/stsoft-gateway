package auth

import (
	"net/http"
	"strings"
)

// ExtractAPIKey is the canonical lenient client-API-key extractor.
// Returns the raw token (no Bearer prefix). Empty string when no key
// is present on any supported channel.
//
// Lookup priority (must stay in lock-step with provider conventions
// and existing client SDKs):
//
//  1. Authorization: Bearer <token>  (case-insensitive scheme + tolerant of leading whitespace)
//  2. x-api-key: <token>             (Anthropic / Azure)
//  3. x-goog-api-key: <token>        (Gemini)
//  4. ?key=<token>                   (Gemini SDK fallback)
//
// Returning the *same* string from this single helper across the auth
// chain is mandatory — having two extractor copies historically led to
// the revoked-keys-bypass bug (audit finding #48 / 2026-05-19):
// KeyValidator accepted "bearer tk-xxx" / "  Bearer tk-xxx" via
// case-insensitive + trim, while RevokedKeysChecker used strict
// "Bearer " HasPrefix and saw an empty token → no hash → revoked set
// never matched → revoked-key still authenticated.
//
// Anyone adding a new checker that needs the raw token MUST call this
// helper instead of re-implementing extraction — even subtle drift
// (lowercase / surrounding whitespace) reopens the same bypass.
func ExtractAPIKey(r *http.Request) string {
	if token := extractBearerToken(r.Header.Get("Authorization")); token != "" {
		return token
	}
	if key := r.Header.Get("x-api-key"); key != "" {
		if key = strings.TrimSpace(key); key != "" {
			return key
		}
	}
	if key := r.Header.Get("x-goog-api-key"); key != "" {
		if key = strings.TrimSpace(key); key != "" {
			return key
		}
	}
	if key := r.URL.Query().Get("key"); key != "" {
		if key = strings.TrimSpace(key); key != "" {
			return key
		}
	}
	return ""
}

// HasEquivalentBearerAndXAPIKey reports whether the request carries the same
// non-empty client credential through both supported Anthropic-style entry
// points. This is the only cross-scheme combination ingress may treat as
// redundant instead of ambiguous. Parsing deliberately shares the canonical
// Bearer rules used by ExtractAPIKey so admission and downstream auth cannot
// disagree over whitespace or scheme casing.
func HasEquivalentBearerAndXAPIKey(r *http.Request) bool {
	if r == nil {
		return false
	}
	bearer := extractBearerToken(r.Header.Get("Authorization"))
	xAPIKey := strings.TrimSpace(r.Header.Get("x-api-key"))
	return bearer != "" && xAPIKey != "" && bearer == xAPIKey
}

func extractBearerToken(value string) string {
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(strings.ToLower(value), "bearer ") {
		return ""
	}
	return strings.TrimSpace(value[len("bearer "):])
}
