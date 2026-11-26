package auth

import "github.com/tokenplatform/gateway/internal/model"

// credentialInvalidCodes enumerates the APIError.Code values that
// indicate "the presented credential is not (or no longer) valid" —
// the classic brute-force-scanner signal AbuseDetector was designed to
// detect. The codes track 1:1 with the 401 errors in
// internal/model/errors.go:
//
//   ErrInvalidAPIKey   → invalid_api_key
//   ErrKeyNotFound     → api_key_not_found
//   ErrKeyExpired      → api_key_expired
//   ErrKeyRevoked      → api_key_revoked
//
// Everything else — key_suspended, ip_blocked, model_not_allowed,
// guardrail_violation, the assorted 429/402 paths — is a "credential is
// fine, this specific request is denied" case and MUST NOT feed the
// abuse counter. Counting them caused legit perf-test traffic to ban
// its own source IP (Bug#3, 2026-05-22): a single misconfigured
// model name racks up 20 model_not_allowed 403s in 5 min and the
// detector escalates to a 1-hour IP ban.
//
// Self-feedback is also blocked by virtue of code-based filtering:
// IPBlocklistChecker and AbuseDetector themselves emit code=ip_blocked
// (auth_error), which is absent from this whitelist — so a banned IP
// hitting subsequent 403s doesn't extend its own ban TTL.
var credentialInvalidCodes = map[string]bool{
	"invalid_api_key":   true,
	"api_key_not_found": true,
	"api_key_expired":   true,
	"api_key_revoked":   true,
}

// ShouldRecordAuthFailure reports whether apiErr is a brute-force signal
// worth feeding to AbuseDetector.RecordAuthFailure. Centralizes the
// policy used by ingress/server.go authAndDispatch + handleModels hooks
// so additions stay single-sourced.
//
// Nil-safe: returns false on nil input.
func ShouldRecordAuthFailure(apiErr *model.APIError) bool {
	if apiErr == nil {
		return false
	}
	return credentialInvalidCodes[apiErr.Code]
}
