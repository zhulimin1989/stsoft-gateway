package model

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// APIError is the standard error response format.
// Design ref: 网关接口规范.md — 标准错误响应格式
// Format: {"error":{"message":"...","type":"...","code":"...","param":null,"request_id":"...","metadata":{...}}}
//
// Metadata carries optional diagnostic fields (provider_name,
// upstream_status, upstream_raw, etc.) that the responder fills based
// on the platform's DisclosurePolicy. Always omitted when empty so the
// envelope shape stays clean for clients on anonymized mode.
type APIError struct {
	HTTPStatus int            `json:"-"`
	Message    string         `json:"message"`
	Type       string         `json:"type"`
	Code       string         `json:"code"`
	Param      string         `json:"param,omitempty"`
	RequestID  string         `json:"request_id,omitempty"`
	RetryAfter int            `json:"retry_after,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("[%s] %s: %s", e.Type, e.Code, e.Message)
}

// WithRequestID returns a copy of the error with request_id set.
func (e *APIError) WithRequestID(requestID string) *APIError {
	copy := *e
	copy.RequestID = requestID
	return &copy
}

// WithParam returns a copy of the error with param set.
func (e *APIError) WithParam(param string) *APIError {
	copy := *e
	copy.Param = param
	return &copy
}

// WithMetadata returns a copy with the given metadata map attached.
// Caller-built map is shared by reference — safe because the response
// is written and discarded immediately. Nil or empty maps are stored
// as nil so json:"metadata,omitempty" elides the field.
func (e *APIError) WithMetadata(meta map[string]any) *APIError {
	copy := *e
	if len(meta) == 0 {
		copy.Metadata = nil
	} else {
		copy.Metadata = meta
	}
	return &copy
}

// WithRetryAfter returns a copy with the Retry-After hint set to `secs`.
// When the resulting error is written via WriteError / writeAnthropicError
// / writeGeminiError, a `Retry-After: <secs>` HTTP response header is
// emitted automatically — clients (OpenAI SDK ≥ 1.40, Anthropic SDK,
// Stripe / GCP libraries) honour this for backoff. BUG-7.
func (e *APIError) WithRetryAfter(secs int) *APIError {
	copy := *e
	copy.RetryAfter = secs
	return &copy
}

// WriteError writes a standard JSON error response. Emits Retry-After
// HTTP header automatically when err.RetryAfter > 0 (BUG-7).
func WriteError(w http.ResponseWriter, err *APIError) {
	w.Header().Set("Content-Type", "application/json")
	if err.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(err.RetryAfter))
	}
	w.WriteHeader(err.HTTPStatus)
	json.NewEncoder(w).Encode(map[string]any{"error": err})
}

// WriteErrorWithRC writes a standard JSON error response, auto-filling request_id from RequestContext.
func WriteErrorWithRC(w http.ResponseWriter, err *APIError, rc *RequestContext) {
	if rc != nil && rc.RequestID != "" {
		err = err.WithRequestID(rc.RequestID)
	}
	WriteError(w, err)
}

const (
	CodeCrossProtocolContentNotAllowed     = "cross_protocol_content_not_allowed"
	CodeCrossProtocolToolHistoryNotAllowed = "cross_protocol_tool_history_not_allowed"
)

func NewCrossProtocolContentNotAllowed(param, message string) *APIError {
	return newCrossProtocolReject(CodeCrossProtocolContentNotAllowed, param, message)
}

func NewCrossProtocolToolHistoryNotAllowed(param, message string) *APIError {
	return newCrossProtocolReject(CodeCrossProtocolToolHistoryNotAllowed, param, message)
}

func newCrossProtocolReject(code, param, message string) *APIError {
	message = strings.TrimSpace(message)
	if message == "" {
		message = code
	} else if !strings.Contains(message, code) {
		message = code + ": " + message
	}
	return &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       code,
		Message:    message,
		Param:      param,
	}
}

// ---- 400 Invalid Request ----

var (
	ErrInvalidJSON = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "invalid_request",
		Message:    "Request body is not valid JSON",
	}
	ErrMissingModel = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "missing_param",
		Message:    "model is required",
		Param:      "model",
	}
	ErrMissingMessages = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "missing_param",
		Message:    "messages is required",
		Param:      "messages",
	}
	ErrMissingMaxTokens = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "missing_param",
		Message:    "max_tokens is required",
		Param:      "max_tokens",
	}
	ErrMissingInput = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "missing_param",
		Message:    "input is required",
		Param:      "input",
	}
	ErrEmptyMessages = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "invalid_param",
		Message:    "messages must not be empty",
		Param:      "messages",
	}
	ErrModelNotFound = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "model_not_found",
		Message:    "Model not found in catalog",
		Param:      "model",
	}
	// PR-22Z: ingress strictly rejects "provider/model" style names —
	// the gateway no longer accepts LiteLLM-style prefixes. Clients
	// must pass a bare model name (e.g. "gpt-4o" not "openai/gpt-4o");
	// provider selection is the gateway's job, expressed via routes /
	// route_policy / X-Provider headers — not via the model string.
	ErrModelHasProviderPrefix = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "invalid_model_format",
		Message:    "model must be a bare model name; provider-prefixed names like \"openai/gpt-4o\" are not supported — pass \"gpt-4o\" instead",
		Param:      "model",
	}
	ErrPayloadTooLarge = &APIError{
		HTTPStatus: http.StatusRequestEntityTooLarge,
		Type:       "invalid_request_error",
		Code:       "payload_too_large",
		Message:    "Request body exceeds maximum allowed size",
	}
	// Idempotency-Key strict format: 1-128 token-safe ASCII chars
	// ([0-9a-zA-Z_.~-]). Whitespace / control chars / non-ASCII rejected to
	// keep Redis keyspace safe and prevent log injection.
	ErrInvalidIdempotencyKey = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "invalid_idempotency_key",
		Message:    "Idempotency-Key must be 1-128 chars of [0-9a-zA-Z_.~-]; UUID or ULID recommended",
	}
	ErrInvalidInput = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "invalid_param",
		Message:    "input must be a string or array of response items",
		Param:      "input",
	}
	// Some upstream embeddings APIs are single-input only. The gateway must
	// reject batch arrays loudly rather than silently truncating them to one
	// item, because partial-success 200s would corrupt caller assumptions.
	ErrEmbeddingBatchNotSupported = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "invalid_param",
		Message:    "the selected embeddings model supports only a single input per request; send one string at a time",
		Param:      "input",
	}
	// PR-22AN.13: Responses fields that require upstream server-side
	// state must not be silently stripped. Compatible mode rejects them
	// so clients do not believe a prior turn was resumed when it was not.
	ErrResponsesNativeRequired = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "responses_native_required",
		Message:    "Responses fields that require upstream server-side state require provider with api_types=[\"openai_responses\"]. The current binding only supports stateless mode.",
	}
	// 2026-05-26 P0-2: Responses-API server-side builtin tools (web_search,
	// code_interpreter, file_search, image_generation, computer_use_preview,
	// ...) only execute on the OpenAI Responses upstream — Compatible mode
	// can't run them. Pre-2026-05-26 the gateway silently dropped them via
	// rc.Hints.DroppedBuiltinTools and the client got a text-only reply
	// believing the tools had executed (the response just looked like the
	// model couldn't answer). That's an availability lie; reject up-front
	// so the client gets a deterministic error and admins reconfigure the
	// provider with api_types=["openai_responses"]. Same fix-path as
	// responses_native_required.
	ErrResponsesBuiltinToolsNotSupported = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "responses_builtin_tools_not_supported",
		Message:    "Responses builtin tools (web_search/code_interpreter/file_search/...) require provider with api_types=[\"openai_responses\"]. The current binding only supports Compatible (stateless) mode and cannot execute server-side tools.",
	}
	ErrResponsesUnsupportedFeature = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "responses_unsupported_feature",
		Message:    "The selected Responses bridge cannot emulate one or more requested Responses features. Configure a provider with api_types=[\"openai_responses\"] for native passthrough.",
	}
	// PR-22AN.13: X-Gateway-Responses-Mode is retired. Strict mode
	// returns 400 immediately on its presence; default mode logs a
	// deprecation warning and continues.
	ErrResponsesModeHeaderRetired = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "responses_mode_header_retired",
		Message:    "X-Gateway-Responses-Mode header is retired. Native passthrough is configured via provider protocol_bindings with outbound_protocol=\"openai_responses\".",
	}

	// ---- 401 Authentication ----

	ErrMissingAPIKey = &APIError{
		HTTPStatus: http.StatusUnauthorized,
		Type:       "authentication_error",
		Code:       "missing_api_key",
		Message:    "API key is required. Pass it via Authorization: Bearer header",
	}
	// RFC 9110 §11.6.2: user agent MUST send a single Authorization field.
	// Multiple conflicting auth sources are also an identity-confusion vector
	// when a proxy and gateway disagree on which value to use. Ingress permits
	// only the non-ambiguous compatibility case where Authorization: Bearer and
	// x-api-key carry the exact same token.
	ErrMultipleAuthHeaders = &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "multiple_authorization_headers",
		Message:    "Multiple conflicting authorization credentials are not allowed; send one credential, or the same token via Authorization: Bearer and x-api-key",
	}
	ErrInvalidAPIKey = &APIError{
		HTTPStatus: http.StatusUnauthorized,
		Type:       "authentication_error",
		Code:       "invalid_api_key",
		Message:    "Invalid API key",
	}
	ErrKeyNotFound = &APIError{
		HTTPStatus: http.StatusUnauthorized,
		Type:       "authentication_error",
		Code:       "invalid_api_key",
		Message:    "API key not found",
	}
	ErrKeyExpired = &APIError{
		HTTPStatus: http.StatusUnauthorized,
		Type:       "authentication_error",
		Code:       "api_key_expired",
		Message:    "API key has expired",
	}
	ErrKeyRevoked = &APIError{
		HTTPStatus: http.StatusUnauthorized,
		Type:       "authentication_error",
		Code:       "api_key_revoked",
		Message:    "API key has been revoked",
	}

	// ---- 403 Permission Denied ----

	ErrKeySuspended = &APIError{
		HTTPStatus: http.StatusForbidden,
		Type:       "permission_error",
		Code:       "key_suspended",
		Message:    "API key is suspended",
	}
	ErrKeyRefundDraining = &APIError{
		HTTPStatus: http.StatusForbidden,
		Type:       "permission_error",
		Code:       "key_refund_draining",
		Message:    "API key is temporarily unavailable while its plan refund is being reviewed",
	}
	ErrRefundDrainUnavailable = &APIError{
		HTTPStatus: http.StatusServiceUnavailable,
		Type:       "server_error",
		Code:       "refund_drain_unavailable",
		Message:    "API key admission is temporarily unavailable",
	}
	ErrIPNotAllowed = &APIError{
		HTTPStatus: http.StatusForbidden,
		Type:       "permission_error",
		Code:       "ip_blocked",
		Message:    "IP not in whitelist",
	}
	ErrModelNotAllowed = &APIError{
		HTTPStatus: http.StatusForbidden,
		Type:       "permission_error",
		Code:       "model_not_allowed",
		Message:    "Model not allowed for this key",
	}
	// G7 ProductContext admission (ADR-0010/0011): the ingress gate the
	// request entered asserts a product set that does not include the
	// product this key is entitled to (e.g. a PAYG key hitting a
	// coding-plan-only endpoint). Client-side authorization error —
	// retrying the same key on the same endpoint can never succeed.
	// Message is deliberately generic: internal product IDs
	// (gate_products / key_product / gate_pattern) surface only on
	// decision events and slog, never on the wire.
	//
	// MUST NOT be added to auth.credentialInvalidCodes (abuse_signal.go):
	// like model_not_allowed this is "credential valid, this request
	// denied" — feeding it to AbuseDetector would recreate Bug#3
	// (perf-test traffic banning its own source IP).
	ErrProductContextMismatch = &APIError{
		HTTPStatus: http.StatusForbidden,
		Type:       "permission_error",
		Code:       "product_context_mismatch",
		Message:    "API key is not entitled to the product served by this endpoint",
	}

	// ---- 405 Method Not Allowed ----

	ErrMethodNotAllowed = &APIError{
		HTTPStatus: http.StatusMethodNotAllowed,
		Type:       "invalid_request_error",
		Code:       "method_not_allowed",
		Message:    "Method not allowed",
	}

	// ---- 404 Not Found ----

	ErrNotFound = &APIError{
		HTTPStatus: http.StatusNotFound,
		Type:       "invalid_request_error",
		Code:       "not_found",
		Message:    "Endpoint not found",
	}

	// ---- 409 Conflict ----
	// Type 保持 OpenAI canonical invalid_request_error(客户端输入矛盾,
	// 自己可以换 idempotency key 解决); HTTP 409 + Code 仍精确表达冲突类型.

	ErrIdempotencyConflict = &APIError{
		HTTPStatus: http.StatusConflict,
		Type:       "invalid_request_error",
		Code:       "idempotency_conflict",
		Message:    "Idempotency key reused with different request body",
	}

	// ---- 422 Unprocessable ----

	ErrContextLengthExceeded = &APIError{
		HTTPStatus: http.StatusUnprocessableEntity,
		Type:       "invalid_request_error",
		Code:       "context_length_exceeded",
		Message:    "Request exceeds model context length",
	}
	ErrUnsupportedParam = &APIError{
		HTTPStatus: http.StatusUnprocessableEntity,
		Type:       "invalid_request_error",
		Code:       "unsupported_param",
		Message:    "Parameter not supported by target provider",
	}
	// BUG-4 (2026-05-23): capability mismatch (the request requires a feature
	// — tools / vision / json_mode / reasoning / extended_thinking — that no
	// candidate route declares). Used to fall through to 503
	// `no_available_provider`, which is wrong on two counts:
	//   1. status 503 → Anthropic / OpenAI SDKs interpret as "overloaded" and
	//      enter exponential backoff retry, but retrying the same body will
	//      never succeed — the route catalog is stable across the retry
	//      window.
	//   2. Anthropic protocol envelope renders 503 as
	//      `type:"overloaded_error"`, which is the canonical signal for
	//      "vendor capacity issue" — masking what's actually a client-side
	//      "this feature isn't available for the model you asked for" error.
	// 422 + invalid_request_error tells the SDK to fail fast and surface the
	// specific missing_capability via APIError.Metadata so callers can pick
	// a different model or strip the unsupported feature.
	ErrCapabilityNotSupported = &APIError{
		HTTPStatus: http.StatusUnprocessableEntity,
		Type:       "invalid_request_error",
		Code:       "capability_not_supported",
		Message:    "Requested feature is not supported by any available route for this model",
	}
	// ErrInvalidKeyPolicy surfaces a publisher contract violation on the
	// KeyMeta this request authenticated against (window_reject without a
	// window, malformed policy schema, etc.). Previously masked as 500
	// internal_error which (a) misled customers into thinking the gateway
	// was broken when the publisher data was bad, and (b) triggered
	// upstream SDK retry-with-backoff loops that wasted their quota.
	//
	// 422 + invalid_request_error tells well-behaved SDKs to fail fast,
	// and a discriminating Code lets ops dashboards split this from the
	// "real" internal_error bucket. The publisher contract detail stays
	// in the gateway slog (`keymeta contract validation failed`) — we
	// don't echo it to the client, because policy field names are an
	// internal control-plane concern.
	ErrInvalidKeyPolicy = &APIError{
		HTTPStatus: http.StatusUnprocessableEntity,
		Type:       "invalid_request_error",
		Code:       "invalid_key_policy",
		Message:    "API key is configured with an invalid policy; contact platform support",
	}
	// ---- 429 Rate Limit ----

	ErrRPMExceeded = &APIError{
		HTTPStatus: http.StatusTooManyRequests,
		Type:       "rate_limit_error",
		Code:       "rpm_exceeded",
		Message:    "Requests per minute limit exceeded",
	}
	ErrTPMExceeded = &APIError{
		HTTPStatus: http.StatusTooManyRequests,
		Type:       "rate_limit_error",
		Code:       "tpm_exceeded",
		Message:    "Tokens per minute limit exceeded",
	}
	ErrConcurrencyExceeded = &APIError{
		HTTPStatus: http.StatusTooManyRequests,
		Type:       "rate_limit_error",
		Code:       "concurrency_exceeded",
		Message:    "Concurrency limit exceeded",
	}
	ErrTenantRateLimitExceeded = &APIError{
		HTTPStatus: http.StatusTooManyRequests,
		Type:       "rate_limit_error",
		Code:       "tenant_rate_limit_exceeded",
		Message:    "Tenant request rate exceeded",
	}

	// Aliases for backward compatibility within codebase
	ErrRateLimited = ErrRPMExceeded

	// ---- 500 Gateway Error ----

	ErrInternal = &APIError{
		HTTPStatus: http.StatusInternalServerError,
		Type:       "server_error",
		Code:       "internal_error",
		Message:    "An internal error occurred",
	}
	ErrLocalRateLimited = &APIError{
		HTTPStatus: http.StatusServiceUnavailable,
		Type:       "server_error",
		Code:       "overloaded",
		Message:    "Server is overloaded, please retry later",
	}
	// BUG-7: Redis fail-closed in platform/provider rate limiter is a
	// server-side limiter outage (not a rate-limit). Dedicated code lets
	// clients distinguish "service problem retry-with-backoff" from
	// "you hit your quota throttle". Keeps 503 status — caller may wrap
	// with WithRetryAfter(N) for a hint.
	ErrLimiterUnavailable = &APIError{
		HTTPStatus: http.StatusServiceUnavailable,
		Type:       "server_error",
		Code:       "limiter_unavailable",
		Message:    "Rate limiter temporarily unavailable, please retry shortly",
	}

	// ---- 502 Upstream Error (Type 暴露给客户端时归到 server_error
	//   以避免泄漏"上游"架构概念; HTTP 502 + Code 仍精确表达"上游不可用") ----

	ErrUpstreamUnavailable = &APIError{
		HTTPStatus: http.StatusBadGateway,
		Type:       "server_error",
		Code:       "upstream_unavailable",
		Message:    "Upstream provider is unavailable",
	}
	// ErrUpstreamKeyInvalid is the precise variant of ErrUpstreamUnavailable
	// for "all attempts failed with 401/403 auth_invalid_key/auth_forbidden"
	// — i.e., upstream actively rejected our key(s), not "vendor is down".
	// Distinguishing these matters operationally:
	//   - upstream_unavailable → SRE looks at vendor status, network, CB
	//   - upstream_key_invalid → SRE looks at gateway-side key config
	//     (wrong vendor key in a relay pool, expired key, rotated upstream
	//     creds, AllowedModels mis-set on this key, etc.)
	// The HTTP status stays 502 because, from the client's perspective,
	// gateway-to-upstream conversation is still "bad gateway" (not
	// client-side auth — client's own key was fine).
	// 2026-05-21 incident: misclassified as upstream_unavailable made SRE
	// chase a healthy relay station for hours. The actual cause was a
	// Claude key sitting in the "other" pool being randomly handed to a
	// gpt-5.4 request — see docs/2026-05-19-test-audit-findings.md and
	// the BUG-7 commit message for the full trace.
	ErrUpstreamKeyInvalid = &APIError{
		HTTPStatus: http.StatusBadGateway,
		Type:       "server_error",
		Code:       "upstream_key_invalid",
		Message:    "Upstream rejected gateway credentials",
	}
	// ErrResponseTransformFailed is surfaced when the gateway successfully
	// receives an upstream response but cannot translate it into the inbound
	// client protocol — typically because ParseResponse returned an error,
	// the standard response was empty, or the formatter failed. Returning
	// the raw upstream body would violate the protocol contract, so the
	// gateway returns this 502 instead.
	ErrResponseTransformFailed = &APIError{
		HTTPStatus: http.StatusBadGateway,
		Type:       "server_error",
		Code:       "response_transform_failed",
		Message:    "Failed to translate upstream response to client protocol",
	}
	// BUG-10 (2026-05-22): upstream returned a body larger than the
	// configured cap (upstream.max_response_bytes, default 50 MiB). The
	// gateway tears the response down instead of forwarding it so a
	// misbehaving upstream cannot amplify memory pressure on the gateway
	// (probe-064 reproduced 1M× amplification via OpenAI n=999999).
	ErrUpstreamResponseTooLarge = &APIError{
		HTTPStatus: http.StatusBadGateway,
		Type:       "server_error",
		Code:       "upstream_response_too_large",
		Message:    "Upstream response exceeded configured size limit",
	}

	// ---- 504 Upstream Timeout ----

	ErrUpstreamTimeout = &APIError{
		HTTPStatus: http.StatusGatewayTimeout,
		Type:       "server_error",
		Code:       "upstream_timeout",
		Message:    "Request to upstream timed out",
	}
	ErrUpstreamTTFBTimeout = &APIError{
		HTTPStatus: http.StatusGatewayTimeout,
		Type:       "server_error",
		Code:       "upstream_ttfb_timeout",
		Message:    "Upstream first token timeout",
	}
	ErrUpstreamStreamTimeout = &APIError{
		HTTPStatus: http.StatusGatewayTimeout,
		Type:       "server_error",
		Code:       "upstream_stream_timeout",
		Message:    "Upstream streaming timeout",
	}

	// Legacy alias
	ErrGatewayTimeout = ErrUpstreamTimeout
)
