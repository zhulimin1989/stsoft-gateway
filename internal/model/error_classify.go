package model

import "strings"

// ClassifyError maps an UpstreamResult + RequestContext into one of the
// 12 ErrorClass categories that drive fallback + circuit-breaker decisions.
//
// Single source of truth — moved from internal/dispatch so internal/runtime
// can consume it without an import cycle. dispatch.ClassifyError is now a
// thin re-export.
//
// PR-22AU+AW+AY: account-scoped classes were retired (no per-account
// fallback layer exists). 401 account_disabled / 403 default / 429
// org-rate-limit all collapse to AuthInvalidKey or RateLimitProvider — the
// only remaining "skip this key" and "skip this provider" decisions.
//
// Decision tree (in order — first match wins):
//  1. Streamed mid-abort regardless of status → ErrClassStreamMidAbort
//  2. NoRetry sentinel → ErrClassTerminalClient
//  3. IsContextLengthExceeded → ErrClassContextExceeded
//  4. 401 / 403 body keyword → AuthInvalidKey
//  5. 429 + scope keyword → RateLimitProvider / RateLimitKey
//  6. 404 + model keyword → ModelUnavailable
//  7. 400 + content keyword → TerminalContent
//  8. 400 / 422 default → TerminalClient
//  9. 408 / 504 / network → TransientNetwork
// 10. 5xx default → TransientServer
// 11. Success → ErrClassNone
//
// rc may be nil — when it is, stream mid-abort detection falls back to
// res.Streamed alone (sufficient: streamed=true means bytes are already
// on the wire, retry is impossible).
func ClassifyError(res *UpstreamResult, rc *RequestContext) ErrorClass {
	if res == nil {
		return ErrClassNone
	}
	if res.Success {
		return ErrClassNone
	}

	// Mid-stream abort — bytes already on wire, no retry possible.
	// Checked BEFORE Normalized.Class so a streamed-then-failed response
	// is classified as StreamMidAbort regardless of what the normalizer
	// decided from the (possibly-empty) body.
	if rc != nil && rc.DisconnectStage == "stream_mid" {
		return ErrClassStreamMidAbort
	}
	if res.Streamed {
		return ErrClassStreamMidAbort
	}

	if res.NoRetry {
		return ErrClassTerminalClient
	}

	// PR-22S.2: prefer the structured class from the per-bundle normalizer
	// when transport ran it. The legacy keyword + status logic below is the
	// fallback for synthesized UpstreamResult values that didn't go through
	// transport (e.g. early adapter errors).
	if res.Normalized != nil && res.Normalized.Class != "" {
		return res.Normalized.Class
	}

	if res.IsContextLengthExceeded {
		return ErrClassContextExceeded
	}

	body := bodyLower(res.Body)
	status := res.StatusCode

	switch {
	case status == 401:
		// PR-22AU+AW+AY: account_deactivated / org_disabled previously
		// branched to AuthAccountDisabled. The class is gone — no
		// per-account fallback layer to escalate to — so a 401 means
		// "this key is dead" and the matrix walks to the next key.
		return ErrClassAuthInvalidKey

	case status == 403:
		// Same collapse: 403 is treated as "this key is bad", whether
		// the wording suggests invalid_api_key or account_deactivated.
		return ErrClassAuthInvalidKey

	case status == 429:
		// Account-scoped throttles (RetryAfter ≥ 60s, org/account
		// keywords) get folded into RateLimitProvider so the fallback
		// matrix still escalates past the whole provider rather than
		// pointlessly cycling sibling keys.
		if containsAny(body, "provider quota", "global rate limit",
			"global tpm", "tpm exhausted globally") ||
			res.RetryAfterMs >= 60_000 ||
			containsAny(body, "organization rate limit", "org rate limit",
				"account rate limit", "monthly limit") {
			return ErrClassRateLimitProvider
		}
		return ErrClassRateLimitKey

	case status == 404:
		if containsAny(body, "model_not_found", "model not found",
			"unknown model", "model_unknown", "no such model") {
			return ErrClassModelUnavailable
		}
		return ErrClassTerminalClient

	case status == 400 || status == 422:
		if containsAny(body, "content_policy", "content policy",
			"safety", "moderation", "harmful") {
			return ErrClassTerminalContent
		}
		return ErrClassTerminalClient

	case status == 408 || status == 504:
		return ErrClassTransientNetwork

	case status >= 500 && status < 600:
		return ErrClassTransientServer

	case status == 0:
		return ErrClassTransientNetwork

	case status >= 400 && status < 500:
		return ErrClassTerminalClient
	}

	return ErrClassTransientServer
}

func bodyLower(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if len(b) > 1024 {
		b = b[:1024]
	}
	return strings.ToLower(string(b))
}

func containsAny(haystack string, needles ...string) bool {
	if haystack == "" {
		return false
	}
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}
