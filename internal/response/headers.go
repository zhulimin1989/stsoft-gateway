package response

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// WriteResponseHeaders adds all platform response headers per design spec.
// Design ref: 网关接口规范.md — Universal Response Headers
//
// Privacy notes:
//   - X-Model-ID emits the LOGICAL model (rc.ActualModel after fallback,
//     or rc.RequestedModel pre-routing). NEVER the upstream wire string
//     (rc.UpstreamModel like "claude-3-5-sonnet-20240620"), which would
//     directly disclose the upstream provider in anonymized mode.
//   - X-Upstream-Request-ID is gated by d.ExposeProviderName. Even
//     though the ID itself is opaque, format/length fingerprints
//     differ across providers (Anthropic `req_011CSW...`, OpenAI
//     `req_abc...`), so leaking it would bypass anonymized mode.
//   - X-Provider / X-Gateway-Actual-Model are emitted by their own
//     gated functions further below.
func WriteResponseHeaders(w http.ResponseWriter, rc *model.RequestContext, d configsync.ResolvedDisclosure) {
	// X-Request-ID — always present
	w.Header().Set("X-Request-ID", rc.RequestID)
	if rc.InboundProtocol == "anthropic" {
		w.Header().Set("Request-Id", rc.RequestID)
	}
	if rc.ClientRequestID != "" {
		w.Header().Set("X-Client-Request-ID", rc.ClientRequestID)
	}

	// X-Provider is emitted separately by WriteProviderHeader because
	// disclosure policy determines whether provider identity may leak.

	// X-Model-ID — logical model that actually served the request.
	if model := preferLogicalModelHeader(rc); model != "" {
		w.Header().Set("X-Model-ID", model)
	}
	if rc.RoutingStrategy != "" {
		w.Header().Set("X-Routing-Strategy", rc.RoutingStrategy)
	}
	if rc.RoutingReason != "" {
		w.Header().Set("X-Routing-Reason", rc.RoutingReason)
	}
	if rc.FallbackCount > 0 {
		w.Header().Set("X-Fallback-Count", fmt.Sprintf("%d", rc.FallbackCount))
	}
	if rc.UpstreamRequestID != "" && d.ExposeProviderName {
		w.Header().Set("X-Upstream-Request-ID", rc.UpstreamRequestID)
	}
	if rc.UpstreamRetryAfterMs > 0 {
		w.Header().Set("Retry-After", fmt.Sprintf("%d", retryAfterSecondsFromMs(rc.UpstreamRetryAfterMs)))
	}
	if rc.TokenSource != "" {
		w.Header().Set("X-Token-Source", rc.TokenSource)
	}
	if dropped := droppedToolsHeaderValue(rc); dropped != "" {
		w.Header().Set("X-Gateway-Dropped-Tools", dropped)
	}
	if rc.ProtocolStrategyTrace.EffectiveMaxAllowedLoss != "" {
		w.Header().Set("X-Gateway-Protocol-Max-Loss", rc.ProtocolStrategyTrace.EffectiveMaxAllowedLoss)
	}
	if rc.ProtocolStrategyTrace.BridgeLossyTier != "" {
		w.Header().Set("X-Gateway-Protocol-Bridge-Lossy-Tier", rc.ProtocolStrategyTrace.BridgeLossyTier)
	}
	if rc.ProtocolStrategyTrace.ReasonCode != "" {
		w.Header().Set("X-Gateway-Protocol-Reason", rc.ProtocolStrategyTrace.ReasonCode)
	}
	if rc.ProtocolStrategyTrace.Degraded {
		w.Header().Set("X-Gateway-Protocol-Degraded", "true")
	}

	if rc.Meta == nil {
		return
	}

	rateLimitPolicies := matchedRateLimitPolicies(rc)

	// X-RateLimit-Limit-RPM / X-RateLimit-Remaining-RPM
	if rpmLimit := rateLimitHeaderValue(rateLimitPolicies, "rpm"); rpmLimit > 0 {
		w.Header().Set("X-RateLimit-Limit-RPM", fmt.Sprintf("%d", rpmLimit))
		w.Header().Set("X-RateLimit-Remaining-RPM", fmt.Sprintf("%d", rc.RPMRemaining))
	}

	// X-RateLimit-Limit-TPM / X-RateLimit-Remaining-TPM
	if tpmLimit := rateLimitHeaderValue(rateLimitPolicies, "tpm"); tpmLimit > 0 {
		w.Header().Set("X-RateLimit-Limit-TPM", fmt.Sprintf("%d", tpmLimit))
		w.Header().Set("X-RateLimit-Remaining-TPM", fmt.Sprintf("%d", rc.TPMRemaining))
	}
}

func retryAfterSecondsFromMs(retryAfterMs int64) int64 {
	seconds := (retryAfterMs + 999) / 1000
	if seconds < 1 {
		seconds = 1
	}
	return seconds
}

func droppedToolsHeaderValue(rc *model.RequestContext) string {
	if rc == nil || len(rc.Hints.DroppedBuiltinTools) == 0 {
		return ""
	}
	seen := make(map[string]struct{}, len(rc.Hints.DroppedBuiltinTools))
	values := make([]string, 0, len(rc.Hints.DroppedBuiltinTools))
	for _, toolType := range rc.Hints.DroppedBuiltinTools {
		toolType = strings.TrimSpace(toolType)
		if toolType == "" {
			continue
		}
		if _, ok := seen[toolType]; ok {
			continue
		}
		seen[toolType] = struct{}{}
		values = append(values, toolType)
	}
	return strings.Join(values, ",")
}

// preferLogicalModelHeader picks the safest model string to surface in
// X-Model-ID. ActualModel wins (set by executor on a successful upstream
// attempt; carries the logical model name post-fallback). On early-exit
// paths where ActualModel hasn't been written yet (auth failure / decode
// error / pre-routing reject) we fall back to RequestedModel — that's
// the value the client already sent, so emitting it back leaks nothing
// new. Never returns rc.UpstreamModel.
func preferLogicalModelHeader(rc *model.RequestContext) string {
	if rc == nil {
		return ""
	}
	if rc.ActualModel != "" {
		return rc.ActualModel
	}
	if rc.RequestedModel != "" {
		return rc.RequestedModel
	}
	if rc.Model != "" {
		return rc.Model
	}
	return ""
}

// WriteProviderHeader sets the X-Provider header. The expose flag is
// driven by DisclosurePolicy (true in debug/transparent, false in
// anonymized) — the X-Provider header reveals which upstream provider
// served the request, so it is anonymized-mode poison unless gated.
func WriteProviderHeader(w http.ResponseWriter, providerID string, expose bool) {
	if !expose || providerID == "" {
		return
	}
	w.Header().Set("X-Provider", providerID)
}

// WriteActualModelHeader sets the X-Gateway-Actual-Model header when both
// (a) the platform config opts in and (b) rc has an ActualModel recorded.
// The header reveals the logical model that actually served the request,
// which differs from the requested model only when fallback engaged.
// Off by default for privacy; downstream tooling can enable per-deployment.
func WriteActualModelHeader(w http.ResponseWriter, rc *model.RequestContext, expose bool) {
	if !expose || rc == nil || rc.ActualModel == "" {
		return
	}
	w.Header().Set("X-Gateway-Actual-Model", rc.ActualModel)
}

// WriteGatewayDiagnosticHeaders emits provider-native debugging side-channel
// headers — gated by `expose`, which callers wire to the disclosure-policy
// passthrough flag (debug / transparent presets). In the default `anonymized`
// preset this function is a no-op.
//
// Headers emitted (each only if its source field is non-empty):
//
//	X-Gateway-Stream-End-Reason       — see model.StreamEnd* constants
//	X-Gateway-Native-Finish-Reason    — upstream's raw FinishReason
//	                                    pre-normalization (provider terms:
//	                                    OpenAI "stop" / Anthropic "end_turn"
//	                                    / Gemini "STOP", etc.)
//	X-Gateway-Response-Transform-Mode — fast_path / adapter_transform /
//	                                    passthrough / passthrough_error /
//	                                    transform_fallback
//	X-Gateway-Upstream-Protocol       — wire protocol of the upstream
//	                                    request (openai_compat / azure_openai
//	                                    / anthropic_messages / gemini_generate)
//
// Why a side-channel: the primary response body keeps a stable shape that
// matches the client's expected protocol. Provider-specific quirks would
// be lost in normalization but are critical for debugging — emitting them
// as response headers means SRE can inspect upstream behavior post-hoc
// without changing the contract clients consume.
func WriteGatewayDiagnosticHeaders(w http.ResponseWriter, rc *model.RequestContext, expose bool) {
	if !expose || rc == nil {
		return
	}
	if rc.StreamEndReason != "" {
		w.Header().Set("X-Gateway-Stream-End-Reason", rc.StreamEndReason)
	}
	if rc.NativeFinishReason != "" {
		w.Header().Set("X-Gateway-Native-Finish-Reason", rc.NativeFinishReason)
	}
	if rc.ResponseTransformMode != "" {
		w.Header().Set("X-Gateway-Response-Transform-Mode", rc.ResponseTransformMode)
	}
	if rc.UpstreamProtocol != "" {
		w.Header().Set("X-Gateway-Upstream-Protocol", rc.UpstreamProtocol)
	}
}

// StandardizeUpstreamError converts upstream HTTP status to platform error.
// Design ref: 网关接口规范.md — Standard Error Response
func StandardizeUpstreamError(upstreamStatus int) *model.APIError {
	switch {
	case upstreamStatus == 429:
		return model.ErrRPMExceeded
	case upstreamStatus == 401 || upstreamStatus == 403:
		return model.ErrUpstreamUnavailable // hide provider auth issues
	case upstreamStatus >= 500:
		return model.ErrUpstreamUnavailable
	case upstreamStatus >= 400:
		// #68 (2026-05-27): production envelope leaked three things —
		//   1. Type was "server_error" with HTTPStatus 400; OpenAI SDKs
		//      pick BadRequestError vs APIError on Type, so the mismatch
		//      broke client classification. Aligns to "invalid_request_error".
		//   2. Code was "upstream_client_error"; the literal "upstream"
		//      passes through Code (Message goes through SanitizeErrorMessage
		//      but Code does not), leaking the relay architecture to
		//      anonymized customers. Renamed to OpenAI-canonical
		//      "invalid_request".
		//   3. anonymizedMessageForCode now has a precise white-list
		//      entry for "invalid_request" so anonymized mode no longer
		//      collapses 4xx upstream rejections to the generic
		//      statusClassGeneric "Bad request" — operators get a clearer
		//      hint that the upstream judged the request invalid.
		return &model.APIError{
			HTTPStatus: http.StatusBadRequest,
			Type:       "invalid_request_error",
			Code:       "invalid_request",
			// Anonymized-safe phrasing — no "upstream"/"provider"/"vendor"
			// leak words, so SanitizeErrorMessage passes it through
			// verbatim (more informative than the legacy fallback "Bad
			// request" the previous Message produced after sanitize).
			Message: "The request was rejected as invalid",
		}
	default:
		return nil
	}
}

func rateLimitHeaderValue(policies []model.EffectivePolicy, metric string) int64 {
	for _, policy := range policies {
		if policy.PolicyType != "rate_limit" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(policy.Metric), metric) {
			return policy.LimitValue
		}
	}
	return 0
}

func matchedRateLimitPolicies(rc *model.RequestContext) []model.EffectivePolicy {
	if rc == nil || rc.Meta == nil {
		return nil
	}
	if rc.MatchedPolicies.Resolved {
		return rc.MatchedPolicies.RateLimit
	}
	return rc.Meta.Policies
}
