package response

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// BuildErrorMetadata returns the metadata map to attach to an APIError,
// honoring the platform's resolved disclosure policy.
//
// Always present when available (regardless of policy):
//   - upstream_status: original upstream HTTP status code, when positive
//
// Conditionally added (governed by disclosure):
//   - upstream_raw: first ~512B of upstream response body
//   - provider_name: provider code (e.g., "openai", "anthropic"),
//     resolved by providerNameLookup; falls back to the raw UUID when
//     the lookup is nil or misses.
//
// rc may be nil; result may be nil; both are tolerated. providerNameLookup
// may be nil — in that case we just emit the raw provider ID. Returns nil
// when there is genuinely nothing to put in the map (no request_id,
// no policy fields available) so the omitempty JSON tag elides it.
func BuildErrorMetadata(rc *model.RequestContext, result *model.UpstreamResult, d configsync.ResolvedDisclosure, providerNameLookup func(id string) string) map[string]any {
	meta := map[string]any{}

	// #68: request_id NOT added to metadata — APIError.RequestID is
	// serialized at envelope level (`error.request_id`) via the JSON
	// tag, so a metadata copy is pure duplication. SanitizeErrorMetadata
	// still white-lists `request_id` as a defensive entry in case some
	// other call site adds it; this is the canonical no-add place.

	if rc != nil {
		if d.ExposeProviderName && rc.ProviderID != "" {
			name := rc.ProviderID
			if providerNameLookup != nil {
				if resolved := providerNameLookup(rc.ProviderID); resolved != "" {
					name = resolved
				}
			}
			meta["provider_name"] = name
		}
	}

	if result != nil && result.StatusCode > 0 && !model.IsClientCancellationResult(result) {
		meta["upstream_status"] = result.StatusCode
	}

	if d.ExposeUpstreamRawBody && rc != nil && rc.UpstreamErrorBody != "" {
		meta["upstream_raw"] = rc.UpstreamErrorBody
	} else if d.ExposeUpstreamRawBody && result != nil && len(result.Body) > 0 {
		// Fallback when rc.UpstreamErrorBody hasn't been populated yet
		// (e.g. early-exit error paths that skip the responder body
		// truncation). Truncate inline to keep payload bounded.
		body := string(result.Body)
		if len(body) > 512 {
			body = body[:512] + "…"
		}
		meta["upstream_raw"] = body
	}

	if len(meta) == 0 {
		return nil
	}
	return meta
}

func InferResponseContractFromPath(path string) string {
	switch {
	// Anthropic-namespaced endpoints. HasPrefix (not exact match) so
	// /v1/messages AND /v1/messages/count_tokens both get Anthropic
	// envelope. Pre-2026-05-20 exact-match version routed
	// count_tokens auth/panic/overload/drain errors to OpenAI flat
	// shape — Anthropic SDK clients on count_tokens received an
	// envelope with no outer `type` field.
	case path == "/v1/messages" || strings.HasPrefix(path, "/v1/messages/"):
		return model.ResponseContractAnthropic
	case strings.HasPrefix(path, "/v1beta/models/"):
		return model.ResponseContractGemini
	case path == "/v1/responses":
		return model.ResponseContractResponses
	default:
		return model.ResponseContractChatCompletions
	}
}

func WriteProtocolErrorForPath(w http.ResponseWriter, path string, apiErr *model.APIError) {
	WriteProtocolError(w, InferResponseContractFromPath(path), apiErr)
}

func WriteProtocolError(w http.ResponseWriter, contract string, apiErr *model.APIError) {
	if apiErr == nil {
		apiErr = model.ErrInternal
	}
	// Single funnel for disclosure-aware Message rewriting. New error
	// sites get the resale-mode anonymization for free by routing
	// through here. transparent / debug mode is a pass-through.
	apiErr = SanitizeErrorMessage(apiErr)
	// #66: same funnel for Metadata. dispatch.go routing errors attach
	// provider_id / inbound_protocol directly via WithMetadata, bypassing
	// BuildErrorMetadata's disclosure gate; this reverse white-list is the
	// systemic net so no internal key reaches the client wire.
	apiErr = withMetadata(apiErr, SanitizeErrorMetadata(apiErr.Metadata))

	switch contract {
	case model.ResponseContractAnthropic, model.ResponseContractCountTokens:
		writeAnthropicError(w, apiErr)
	case model.ResponseContractGemini:
		writeGeminiError(w, apiErr)
	default:
		model.WriteError(w, apiErr)
	}
}

func writeAnthropicError(w http.ResponseWriter, apiErr *model.APIError) {
	w.Header().Set("Content-Type", "application/json")
	// BUG-7: surface Retry-After hint (in seconds) for rate-limit-style
	// errors. Anthropic SDK (anthropic-python ≥ 0.30) honours this on
	// 429 retries; absent header forces 1s constant backoff.
	if apiErr.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(apiErr.RetryAfter))
	}
	w.WriteHeader(apiErr.HTTPStatus)
	errorObj := map[string]any{
		"type":    mapAnthropicErrorType(apiErr),
		"code":    apiErr.Code,
		"message": apiErr.Message,
	}
	if len(apiErr.Metadata) > 0 {
		errorObj["metadata"] = apiErr.Metadata
	}
	payload := map[string]any{
		"type":  "error",
		"error": errorObj,
	}
	if apiErr.RequestID != "" {
		payload["request_id"] = apiErr.RequestID
	}
	_ = json.NewEncoder(w).Encode(payload)
}

// writeGeminiError emits an error envelope that follows Google's
// `google.rpc.Status` shape (see https://ai.google.dev/api/rest/v1):
//
//	{"error": {"code": <int HTTP status>, "message": "...", "status": "<ENUM>"}}
//
// `code` is the numeric HTTP status (not a string enum); `status` is
// the gRPC-style enum (INVALID_ARGUMENT / RESOURCE_EXHAUSTED / ...).
// The gateway's internal string code (apiErr.Code, e.g. "rate_limit_exceeded")
// is preserved as metadata.gateway_code so the body remains debuggable
// without violating Gemini's schema — Google SDKs treat unknown
// metadata fields as opaque pass-through.
func writeGeminiError(w http.ResponseWriter, apiErr *model.APIError) {
	w.Header().Set("Content-Type", "application/json")
	// BUG-7: surface Retry-After on rate-limit errors so Google
	// Generative SDK (genai-python ≥ 0.7) backs off correctly. Without
	// it the SDK uses an exponential default starting at 1s.
	if apiErr.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(apiErr.RetryAfter))
	}
	w.WriteHeader(apiErr.HTTPStatus)
	errorObj := map[string]any{
		"code":    apiErr.HTTPStatus,
		"message": apiErr.Message,
		"status":  mapGeminiErrorStatus(apiErr.HTTPStatus),
	}
	// Gateway's internal code (string enum) is non-standard for Gemini
	// — surface it via metadata so SDK type-checking on the standard
	// `code` field doesn't error out, but operators can still match on it.
	metadata := map[string]any{}
	if apiErr.Code != "" {
		metadata["gateway_code"] = apiErr.Code
	}
	if apiErr.Type != "" {
		metadata["gateway_type"] = apiErr.Type
	}
	for k, v := range apiErr.Metadata {
		metadata[k] = v
	}
	if len(metadata) > 0 {
		errorObj["details"] = []map[string]any{{
			"@type":    "type.googleapis.com/google.rpc.DebugInfo",
			"metadata": metadata,
		}}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"error": errorObj})
}

func mapAnthropicErrorType(apiErr *model.APIError) string {
	if apiErr == nil {
		return "api_error"
	}
	switch {
	case apiErr.HTTPStatus == http.StatusUnauthorized:
		return "authentication_error"
	case apiErr.HTTPStatus == http.StatusForbidden:
		return "permission_error"
	case apiErr.HTTPStatus == http.StatusTooManyRequests:
		return "rate_limit_error"
	case apiErr.HTTPStatus == http.StatusServiceUnavailable:
		return "overloaded_error"
	case apiErr.HTTPStatus >= 500:
		return "api_error"
	default:
		return "invalid_request_error"
	}
}

func mapGeminiErrorStatus(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusMethodNotAllowed:
		// gRPC canonical: 405 → UNIMPLEMENTED (the operation isn't
		// supported on this resource via this verb). BUG-1 fallback
		// surfaces 405 on Gemini path when client uses GET/PUT/DELETE.
		return "UNIMPLEMENTED"
	case http.StatusConflict:
		return "ABORTED"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	default:
		if status >= 500 {
			return "INTERNAL"
		}
		return "UNKNOWN"
	}
}

type providerErrorPayload struct {
	Message   string
	Type      string
	Code      string
	Param     string
	RequestID string
}

func ParseProviderErrorBody(body []byte) providerErrorPayload {
	var anthropic struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
		Error     struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &anthropic); err == nil && anthropic.Error.Message != "" &&
		(anthropic.RequestID != "" || anthropic.Type == "error") {
		return providerErrorPayload{
			Message:   anthropic.Error.Message,
			Type:      anthropic.Error.Type,
			RequestID: anthropic.RequestID,
		}
	}

	var openAI struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
			Param   string `json:"param"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &openAI); err == nil && openAI.Error.Message != "" {
		return providerErrorPayload{
			Message: openAI.Error.Message,
			Type:    openAI.Error.Type,
			Code:    openAI.Error.Code,
			Param:   openAI.Error.Param,
		}
	}

	var gemini struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &gemini); err == nil && gemini.Error.Message != "" {
		return providerErrorPayload{
			Message: gemini.Error.Message,
			Type:    gemini.Error.Status,
		}
	}

	return providerErrorPayload{}
}

// BuildProtocolAwareUpstreamError builds the client-facing APIError for a
// failed upstream attempt. Backwards-compatible wrapper that exposes
// upstream details unconditionally — kept for callers (tests, legacy
// paths) that haven't been migrated to the disclosure-aware variant.
//
// Prefer BuildProtocolAwareUpstreamErrorWithDisclosure when the caller
// has a ResolvedDisclosure handy (production responder always does).
func BuildProtocolAwareUpstreamError(rc *model.RequestContext, result *model.UpstreamResult) *model.APIError {
	return BuildProtocolAwareUpstreamErrorWithDisclosure(rc, result, configsync.ResolvedDisclosure{
		ExposeProviderName:    true,
		ExposeUpstreamStatus:  true,
		ExposeUpstreamRawBody: true,
	})
}

// BuildProtocolAwareUpstreamErrorWithDisclosure honours the platform's
// disclosure mode when deciding whether to surface upstream-provided
// error text to the client.
//
// Anonymized mode: gateway-facing message / type stay verbatim
// (`StandardizeUpstreamError` output), so upstream model names, project
// IDs, vendor wording etc. cannot leak through 4xx / 429 responses.
// Transparent / debug / custom: upstream message + type / code are
// preserved (the legacy behavior — useful for debugging client errors
// like "invalid temperature").
func BuildProtocolAwareUpstreamErrorWithDisclosure(rc *model.RequestContext, result *model.UpstreamResult, d configsync.ResolvedDisclosure) *model.APIError {
	if result == nil {
		return model.ErrUpstreamUnavailable.WithRequestID(rc.RequestID)
	}

	if rc != nil && rc.ResponseContract == model.ResponseContractCountTokens {
		return buildCountTokensUpstreamError(rc, result, d)
	}

	if dedicated := dedicatedUpstreamError(rc, result); dedicated != nil {
		if result.RetryAfterMs > 0 {
			dedicated.RetryAfter = int(math.Ceil(float64(result.RetryAfterMs) / 1000.0))
		}
		return dedicated
	}

	base := StandardizeUpstreamError(result.StatusCode)
	if base == nil {
		base = &model.APIError{
			HTTPStatus: result.StatusCode,
			Type:       "server_error",
			Code:       "upstream_error",
			Message:    http.StatusText(result.StatusCode),
		}
	}
	if sameWireClientErrorStatusShouldPassThrough(rc, result.StatusCode) {
		base.HTTPStatus = result.StatusCode
	}
	base = base.WithRequestID(rc.RequestID)

	parsed := ParseProviderErrorBody(result.Body)
	if parsed.RequestID != "" && rc != nil && rc.UpstreamRequestID == "" {
		rc.UpstreamRequestID = parsed.RequestID
	}

	if parsed.Param != "" {
		base.Param = parsed.Param
	}
	if result.RetryAfterMs > 0 {
		base.RetryAfter = int(math.Ceil(float64(result.RetryAfterMs) / 1000.0))
	}

	// Upstream-text passthrough is only safe when disclosure mode allows
	// it. ExposeUpstreamRawBody is the canonical proxy for "operator
	// opted into showing provider internals" — when it's off (anonymized
	// mode), the gateway-facing message wins and the upstream wording
	// rides on metadata.upstream_raw (which is itself gated).
	allowUpstreamText := d.ExposeUpstreamRawBody

	// Preserve provider detail on client-side errors and 429, but keep provider
	// auth / 5xx failures normalized to gateway-facing messages.
	if allowUpstreamText && parsed.Message != "" && result.StatusCode != http.StatusUnauthorized &&
		result.StatusCode != http.StatusForbidden && result.StatusCode < 500 {
		base.Message = parsed.Message
	}
	if allowUpstreamText && parsed.Code != "" && base.Code == "upstream_client_error" {
		base.Code = parsed.Code
	}
	if allowUpstreamText && parsed.Type != "" && result.StatusCode < 500 && result.StatusCode != http.StatusUnauthorized &&
		result.StatusCode != http.StatusForbidden {
		base.Type = parsed.Type
	}
	return base
}

func dedicatedUpstreamError(rc *model.RequestContext, result *model.UpstreamResult) *model.APIError {
	if rc == nil || result == nil || rc.CredentialSource != model.CredentialSourceDedicatedUpstream {
		return nil
	}
	var apiErr *model.APIError
	switch result.StatusCode {
	case http.StatusUnauthorized:
		apiErr = &model.APIError{
			HTTPStatus: http.StatusUnauthorized,
			Type:       "authentication_error",
			Code:       "dedicated_upstream_unauthorized",
			Message:    "Dedicated upstream credential was rejected",
		}
	case http.StatusForbidden:
		apiErr = &model.APIError{
			HTTPStatus: http.StatusForbidden,
			Type:       "permission_error",
			Code:       "dedicated_upstream_forbidden",
			Message:    "Dedicated upstream credential was forbidden",
		}
	case http.StatusTooManyRequests:
		apiErr = &model.APIError{
			HTTPStatus: http.StatusTooManyRequests,
			Type:       "rate_limit_error",
			Code:       "dedicated_upstream_rate_limited",
			Message:    "Dedicated upstream rate limit exceeded",
		}
	default:
		return nil
	}
	return apiErr.WithRequestID(rc.RequestID)
}

func sameWireClientErrorStatusShouldPassThrough(rc *model.RequestContext, status int) bool {
	if rc == nil || status < 400 || status >= 500 {
		return false
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return false
	}
	return bindingspec.SameWireProtocol(rc.InboundProtocol, rc.ExecutedOutboundProtocol)
}

func buildCountTokensUpstreamError(rc *model.RequestContext, result *model.UpstreamResult, d configsync.ResolvedDisclosure) *model.APIError {
	parsed := ParseProviderErrorBody(result.Body)
	if parsed.RequestID != "" && rc != nil && rc.UpstreamRequestID == "" {
		rc.UpstreamRequestID = parsed.RequestID
	}
	base := &model.APIError{
		HTTPStatus: result.StatusCode,
		Type:       countTokensType(result.StatusCode, parsed.Type),
		Code:       countTokensCode(result.StatusCode, parsed.Code),
		Message:    countTokensMessage(result.StatusCode),
	}
	if rc != nil {
		base = base.WithRequestID(rc.RequestID)
	}
	if parsed.Param != "" {
		base.Param = parsed.Param
	}
	if result.RetryAfterMs > 0 {
		base.RetryAfter = int(math.Ceil(float64(result.RetryAfterMs) / 1000.0))
	}
	if d.ExposeUpstreamRawBody && parsed.Message != "" {
		base.Message = parsed.Message
	}
	return base
}

func countTokensType(status int, parsedType string) string {
	if parsedType != "" {
		return parsedType
	}
	switch status {
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusServiceUnavailable:
		return "overloaded_error"
	default:
		if status >= 500 {
			return "api_error"
		}
		return "invalid_request_error"
	}
}

func countTokensCode(status int, parsedCode string) string {
	if parsedCode != "" {
		return parsedCode
	}
	switch status {
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusTooManyRequests:
		return "rpm_exceeded"
	case http.StatusServiceUnavailable:
		return "overloaded_error"
	default:
		if status >= 500 {
			return "api_error"
		}
		return "invalid_request"
	}
}

func countTokensMessage(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "Authentication failed"
	case http.StatusForbidden:
		return "Permission denied"
	case http.StatusTooManyRequests:
		return "Rate limit exceeded"
	case http.StatusServiceUnavailable:
		return "Service temporarily unavailable"
	default:
		if status >= 500 {
			return "Service temporarily unavailable"
		}
		return "The request was rejected as invalid"
	}
}
