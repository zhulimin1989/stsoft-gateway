package response

import (
	"strings"
	"sync/atomic"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// error_sanitize.go owns the "what does the customer see in the error
// JSON" decision. The gateway's internal APIError.Message strings are
// engineer-readable and routinely mention "Upstream provider" / "No
// available provider" — fine for debug/transparent disclosure mode,
// leaks the resale-platform supply chain in anonymized mode.
//
// Single hook: WriteProtocolError calls SanitizeErrorMessage before
// any per-protocol formatter. New error sites get sanitization
// automatically by going through that one funnel.

// activeDisclosure is the package-level snapshot of the resolved
// disclosure policy. Mirrors Responder.runtime.disclosure but lives
// here so WriteProtocolError (a package function with no Responder
// reference — called from panic recovery, ingress decode-error
// paths, etc.) can consult it without signature plumbing.
//
// Responder.SetDisclosure updates both copies in lock-step.
var activeDisclosure atomic.Pointer[configsync.ResolvedDisclosure]

// SetActiveDisclosure installs the package-level disclosure snapshot.
// Called from Responder.SetDisclosure on every platform-config
// reload. Default before first call is AnonymizedDisclosure
// (loadActiveDisclosure handles the nil case).
func SetActiveDisclosure(d configsync.ResolvedDisclosure) {
	activeDisclosure.Store(&d)
}

func loadActiveDisclosure() configsync.ResolvedDisclosure {
	if p := activeDisclosure.Load(); p != nil {
		return *p
	}
	return configsync.AnonymizedDisclosure
}

// SanitizeErrorMessage returns a copy of apiErr with the Message
// rewritten per the active disclosure policy. Code / Type / HTTPStatus
// stay verbatim — customer-side switch-on-Code keeps working.
//
// Anonymized mode (default) — white-list-first design:
//
//  1. Code registered in anonymizedMessageForCode → use that mapping.
//     Single source of truth; updating message text doesn't drift
//     across call-sites.
//  2. HTTPStatus 5xx not in white-list → force "Service temporarily
//     unavailable". Server-side errors are the leak surface; if a new
//     5xx Code appears without a white-list entry it gets a safe
//     generic instead of leaking whatever message the caller wrote.
//  3. HTTPStatus < 500 (or unset) not in white-list → return verbatim
//     iff the message doesn't contain banned words ("upstream" /
//     "provider" / "vendor"). 4xx messages are gateway-side validation
//     strings we author by hand; they carry actionable detail
//     (missing param name, invalid model name) the customer needs.
//     If a 4xx ever leaks a banned word, fall back to a status-class
//     generic ("Authentication failed" / "Access denied" / etc.)
//     rather than doing keyword surgery — the old keyword scrubber
//     missed snake_case internal ids like `key_route_cb_open`.
//
// Transparent / debug (ExposeUpstreamStatus=true) → return verbatim.
//
// nil input returns nil so callers can chain without nil-check.
func SanitizeErrorMessage(apiErr *model.APIError) *model.APIError {
	if apiErr == nil {
		return nil
	}
	d := loadActiveDisclosure()
	if d.ExposeUpstreamStatus {
		return apiErr
	}
	if msg := anonymizedMessageForCode(apiErr.Code); msg != "" {
		return withMessage(apiErr, msg)
	}
	if apiErr.HTTPStatus >= 500 {
		return withMessage(apiErr, "Service temporarily unavailable")
	}
	if hasLeakWord(apiErr.Message) {
		return withMessage(apiErr, statusClassGeneric(apiErr.HTTPStatus))
	}
	return apiErr
}

// safeErrorMetadataKeys is the reverse white-list of metadata keys that
// may reach a client error response in ANY disclosure mode. Deny-by-
// default: a key not listed here (and not in the disclosure-gated set
// below) is dropped. This is the #66 fix — dispatch.go routing errors
// were calling apiErr.WithMetadata({provider_id, inbound_protocol, ...})
// which bypassed BuildErrorMetadata's disclosure gate and leaked the
// upstream supply chain to the client.
//
// Customer-actionable keys only:
//   - request_id        : support correlation (gateway's own id)
//   - missing_capability: which feature the request asked for that no route serves
//   - missing_param     : which request param is unsupported
//   - reject_stage      : coarse routing layer that rejected the request
//   - param             : OpenAI-style invalid-param pointer
//   - gateway_code      : internal Code surfaced for Gemini SDK compat
//     (already client-visible via the error envelope)
//   - gateway_type      : internal Type, same rationale
//   - upstream_status   : bare upstream HTTP status integer; resale-safe
var safeErrorMetadataKeys = map[string]struct{}{
	"request_id":         {},
	"missing_capability": {},
	"missing_param":      {},
	"reject_stage":       {},
	"param":              {},
	"gateway_code":       {},
	"gateway_type":       {},
	"upstream_status":    {},
}

// SanitizeErrorMetadata applies the reverse white-list to an APIError's
// Metadata map per the active disclosure policy. Single funnel: hooked
// into WriteProtocolError next to SanitizeErrorMessage so every error
// site gets it for free.
//
//   - debug/transparent (ExposeUpstreamStatus=true): full passthrough,
//     same proxy SanitizeErrorMessage uses.
//   - anonymized (default): only safeErrorMetadataKeys survive, plus
//     disclosure-gated keys (provider_name / upstream_raw) when their
//     flag is on. Everything else — provider_id,
//     inbound_protocol, unusable_reason, and any future internal key —
//     is dropped.
//
// Returns nil when nothing survives so the omitempty JSON tag elides an
// empty metadata object. Never mutates the input map.
func SanitizeErrorMetadata(meta map[string]any) map[string]any {
	if len(meta) == 0 {
		return nil
	}
	d := loadActiveDisclosure()
	if d.ExposeUpstreamStatus {
		return meta
	}
	out := make(map[string]any, len(meta))
	for k, v := range meta {
		if _, ok := safeErrorMetadataKeys[k]; ok {
			out[k] = v
			continue
		}
		switch k {
		case "provider_name":
			if d.ExposeProviderName {
				out[k] = v
			}
		case "upstream_raw":
			if d.ExposeUpstreamRawBody {
				out[k] = v
			}
			// upstream_status is an unconditionally white-listed bare
			// integer, including in anonymized mode; provider_id is an
			// internal UUID and is NEVER white-listed (provider_name is
			// the disclosed form).
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// withMetadata returns the same pointer when Metadata is unchanged,
// otherwise a shallow copy with Metadata replaced — mirrors withMessage
// so the no-rewrite happy path stays allocation-free.
func withMetadata(e *model.APIError, m map[string]any) *model.APIError {
	if len(e.Metadata) == len(m) {
		// Same length AND every original key still present ⇒ unchanged
		// (sanitize only ever removes keys, never adds), so reuse.
		same := true
		for k := range e.Metadata {
			if _, ok := m[k]; !ok {
				same = false
				break
			}
		}
		if same {
			return e
		}
	}
	cp := *e
	cp.Metadata = m
	return &cp
}

// withMessage returns the same pointer when Message is already correct,
// otherwise a shallow copy with Message replaced. Keeps allocation-free
// happy path so common "no rewrite" cases don't churn the GC.
func withMessage(e *model.APIError, m string) *model.APIError {
	if e.Message == m {
		return e
	}
	cp := *e
	cp.Message = m
	return &cp
}

// hasLeakWord returns true when the message contains any of the banned
// supply-chain words. Used in 4xx anti-leak guard — if a hand-curated
// gateway error message ever names "upstream"/"provider"/"vendor",
// sanitize forces it to a status-class generic.
func hasLeakWord(s string) bool {
	if s == "" {
		return false
	}
	low := strings.ToLower(s)
	return strings.Contains(low, "upstream") ||
		strings.Contains(low, "provider") ||
		strings.Contains(low, "vendor")
}

// statusClassGeneric returns a neutral message keyed off the HTTP
// status class. Used as the 4xx fallback when the message contains
// banned words and there's no precise white-list mapping. Default
// (status 0 / unknown) treats the input as "bad request" — anonymized
// mode never invents server-side context the caller didn't claim.
func statusClassGeneric(status int) string {
	switch status {
	case 401:
		return "Authentication failed"
	case 403:
		return "Access denied"
	case 404:
		return "Resource not found"
	case 429:
		return "Rate limit exceeded"
	}
	if status >= 400 && status < 500 {
		return "Bad request"
	}
	if status >= 500 && status < 600 {
		return "Service temporarily unavailable"
	}
	return "Bad request"
}

// anonymizedMessageForCode returns a stable, supply-chain-safe
// replacement Message for a known error code. Empty string means "no
// precise mapping — caller falls back to generic word scrubbing".
//
// Codes here are the same identifiers in model/errors.go; keep them
// in sync. Adding a new error code that mentions upstream/provider
// should add an entry here too.
func anonymizedMessageForCode(code string) string {
	switch code {
	// 502 — upstream connectivity / response shape
	case "upstream_unavailable":
		return "Service temporarily unavailable"
	case "upstream_key_invalid":
		// Distinct Code (lets SRE dashboards split key-config issues
		// from vendor-down) but client-visible message stays generic —
		// "credentials" leaks gateway architecture (clients don't know
		// they're behind a relay, they sent their own API key fine).
		return "Service temporarily unavailable"
	case "upstream_response_too_large":
		return "Response exceeded size limit"
	case "upstream_error":
		// Responder emits this Code when the upstream returned a status
		// with no body / a connection error. The Message has already
		// been through anonymizeUpstreamErrorMessage (responder.go:238)
		// to strip URL/IP leaks; this white-list entry just collapses
		// the variants (Bad Gateway / Gateway Timeout / ...) into the
		// uniform customer phrase. HTTP status carries the precise code.
		return "Service temporarily unavailable"
	case "response_transform_failed":
		return "Failed to process service response"

	// 504 — upstream timeout family
	case "upstream_timeout":
		return "Request timed out"
	case "upstream_ttfb_timeout":
		return "First token timed out"
	case "upstream_stream_timeout":
		return "Streaming response timed out"

	// 503 — gateway-side routing layer
	case "no_available_provider":
		return "Service temporarily unavailable"
	case "no_keys_configured":
		// Admin hasn't added upstream keys for this model yet. Distinct
		// from "all keys cooling" — fixing requires platform admin
		// action, not waiting. Client cannot retry into success.
		return "Service not configured for this model"
	case "provider_circuit_open":
		// Internal: CB on the candidate (provider, key, model) pool
		// tripped from upstream 5xx/429 bursts. Client only needs to
		// know "wait + retry" — Retry-After is set at the error site.
		return "Service temporarily unavailable, please retry later"
	case "keys_rate_limited":
		// 429: every PoolKey for this model is in upstream-429 cooldown.
		// Retry-After carries the real remaining cooling; the client only
		// needs "rate limited, retry later" (no internal key detail).
		return "Rate limit reached, please retry later"
	case "session_affinity_unavailable":
		// Internal: previous_response_id pointed to an upstream
		// (provider, key) that is no longer routable. Client needs
		// to start a fresh turn rather than retry.
		return "Previous response is no longer available; please start a new turn"
	case "overloaded":
		// Gateway-level admission throttle (local QPS / platform CC
		// limiter). Retry-with-backoff resolves; explicit message so
		// the fallback doesn't collapse this to a generic phrase
		// (the existing wording was already client-safe).
		return "Server is overloaded, please retry later"
	case "limiter_unavailable":
		// Redis fail-closed in the rate limiter — gateway side
		// infrastructure issue, not a quota throttle. Distinct from
		// upstream availability so client retry logic doesn't conflate
		// "you hit your quota" with "our limiter is down".
		return "Rate limiter temporarily unavailable, please retry shortly"

	// 500 — gateway internal
	case "internal_error":
		// Generic panic / unexpected internal failure. Retain the
		// neutral phrasing the model.ErrInternal default already had;
		// white-listing prevents the fallback from broadening it to
		// "Service temporarily unavailable" which obscures the 500 vs
		// 503 distinction for ops.
		return "An internal error occurred"
	case "upstream_http_error":
		return "Service error"

	// 400 — Responses Native binding required; admin-actionable but
	// still scrub the "provider" word for resale customers
	case "responses_native_required":
		return "Stateful Responses fields require a binding that supports server-side state; the current configuration only supports stateless mode"
	case "responses_mode_header_retired":
		return "X-Gateway-Responses-Mode header is retired. Native passthrough is configured server-side."

	default:
		return ""
	}
}

// 2026-05-26: scrubUpstreamWords (keyword-replacement black-list)
// removed in favor of white-list + status-class fallback above. The
// keyword approach silently missed:
//   - snake_case internal ids inside parens, e.g.
//     "Provider temporarily unavailable (key_route_cb_open)" → only
//     the "Provider" prefix got swapped, the id leaked.
//   - concept words like "circuit-open", "session-affinity" that
//     don't match the four banned roots but still leak architecture.
//   - any future internal id a new error site coins.
//
// Every existing replacement now lives in anonymizedMessageForCode
// under its specific error Code, so adding a new sanitize-sensitive
// error means adding a single switch case (not a regex), and the
// status-class fallback covers anything that escapes.
