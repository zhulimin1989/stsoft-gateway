package model

// DeriveExitPoint computes a compact "<stage>.<code>" identifier that
// names where a request ended. Same logic ingress / observe / billing
// all consume — defined here in model so callers don't pull each other
// in just to derive this string.
//
// Values:
//
//	"upstream.success"                 — 200 from upstream, full path completed
//	"upstream.upstream_http_error"     — 5xx exhausted retries
//	"auth.invalid_api_key"             — auth chain rejected
//	"routing.no_available_provider"    — planner returned no plans
//	"providerctl.gate_reject"          — per-provider gate rejected
//	"ingress.invalid_request"          — decoder rejected
//	"ingress.idempotent_replay"        — served from idempotency cache
//	"panic.panic"                      — recovery middleware caught panic
//	"unknown.unknown"                  — defensive fallback (should not appear in prod)
//
// Idempotent-replay path takes priority over any FailureStage left
// over from earlier auth attempts. Success path synthesizes
// "upstream.success" because successful runs leave FailureStage blank.
func DeriveExitPoint(rc *RequestContext) string {
	if rc == nil {
		return "unknown.unknown"
	}
	if rc.IsIdempotentReplay {
		return "ingress.idempotent_replay"
	}
	stage := rc.FailureStage
	code := rc.FailureCode
	if stage == "" && rc.StatusCode >= 200 && rc.StatusCode < 300 {
		return "upstream.success"
	}
	if stage == "" {
		stage = "unknown"
	}
	if code == "" {
		code = "unknown"
	}
	return stage + "." + code
}
