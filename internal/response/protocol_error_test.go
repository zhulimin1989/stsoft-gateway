package response

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestWriteProtocolError_Anthropic(t *testing.T) {
	rr := httptest.NewRecorder()
	WriteProtocolError(rr, model.ResponseContractAnthropic, &model.APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "invalid_param",
		Message:    "messages is required",
		RequestID:  "req-1",
	})

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rr.Code)
	}

	var payload map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["type"] != "error" {
		t.Fatalf("expected type=error, got %+v", payload["type"])
	}
	if payload["request_id"] != "req-1" {
		t.Fatalf("expected request_id=req-1, got %+v", payload["request_id"])
	}
	errObj := payload["error"].(map[string]any)
	if errObj["type"] != "invalid_request_error" {
		t.Fatalf("expected anthropic invalid_request_error, got %+v", errObj["type"])
	}
}

func TestWriteProtocolError_Gemini(t *testing.T) {
	rr := httptest.NewRecorder()
	WriteProtocolError(rr, model.ResponseContractGemini, &model.APIError{
		HTTPStatus: http.StatusTooManyRequests,
		Code:       "rate_limit_exceeded",
		Type:       "rate_limit_error",
		Message:    "slow down",
	})

	var payload map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	errObj := payload["error"].(map[string]any)
	if errObj["status"] != "RESOURCE_EXHAUSTED" {
		t.Fatalf("expected RESOURCE_EXHAUSTED, got %+v", errObj["status"])
	}
	// Gemini protocol: code is a numeric HTTP status. JSON-decoded
	// numbers come back as float64.
	codeFloat, ok := errObj["code"].(float64)
	if !ok || int(codeFloat) != http.StatusTooManyRequests {
		t.Fatalf("code must be numeric HTTP status, got %T %v", errObj["code"], errObj["code"])
	}
	// Non-standard fields removed.
	if _, has := errObj["http_code"]; has {
		t.Fatalf("http_code is non-standard for Gemini and must not appear, got %+v", errObj)
	}
	if _, has := errObj["type"]; has {
		t.Fatalf("type is non-standard for Gemini envelope; must live under details metadata, got %+v", errObj)
	}
	// Gateway's internal string code is preserved via details metadata.
	details, ok := errObj["details"].([]any)
	if !ok || len(details) == 0 {
		t.Fatalf("expected details array carrying gateway_code metadata, got %+v", errObj)
	}
	d0, _ := details[0].(map[string]any)
	meta, _ := d0["metadata"].(map[string]any)
	if meta["gateway_code"] != "rate_limit_exceeded" {
		t.Errorf("gateway_code = %v, want rate_limit_exceeded", meta["gateway_code"])
	}
	if meta["gateway_type"] != "rate_limit_error" {
		t.Errorf("gateway_type = %v, want rate_limit_error", meta["gateway_type"])
	}
}

// ---- BUG-7 Retry-After header emit on rate-limit errors ----

func TestWriteProtocolError_OpenAI_RetryAfterHeaderEmitted(t *testing.T) {
	rr := httptest.NewRecorder()
	WriteProtocolError(rr, model.ResponseContractChatCompletions, &model.APIError{
		HTTPStatus: 429,
		Type:       "rate_limit_error",
		Code:       "rpm_exceeded",
		Message:    "too many requests",
		RetryAfter: 60,
	})
	if got := rr.Header().Get("Retry-After"); got != "60" {
		t.Errorf("expected Retry-After:60 on OpenAI 429, got %q", got)
	}
}

func TestWriteProtocolError_Anthropic_RetryAfterHeaderEmitted(t *testing.T) {
	rr := httptest.NewRecorder()
	WriteProtocolError(rr, model.ResponseContractAnthropic, &model.APIError{
		HTTPStatus: 429,
		Type:       "rate_limit_error",
		Code:       "rpm_exceeded",
		Message:    "too many requests",
		RetryAfter: 60,
	})
	if got := rr.Header().Get("Retry-After"); got != "60" {
		t.Errorf("expected Retry-After:60 on Anthropic 429, got %q", got)
	}
}

func TestWriteProtocolError_Gemini_RetryAfterHeaderEmitted(t *testing.T) {
	rr := httptest.NewRecorder()
	WriteProtocolError(rr, model.ResponseContractGemini, &model.APIError{
		HTTPStatus: 429,
		Type:       "rate_limit_error",
		Code:       "rpm_exceeded",
		Message:    "too many requests",
		RetryAfter: 60,
	})
	if got := rr.Header().Get("Retry-After"); got != "60" {
		t.Errorf("expected Retry-After:60 on Gemini 429, got %q", got)
	}
}

// RetryAfter=0 must NOT emit a header (zero-value means "no hint").
func TestWriteProtocolError_NoRetryAfter_HeaderAbsent(t *testing.T) {
	rr := httptest.NewRecorder()
	WriteProtocolError(rr, model.ResponseContractChatCompletions, &model.APIError{
		HTTPStatus: 400,
		Type:       "invalid_request_error",
		Code:       "missing_param",
		Message:    "bad",
	})
	if got := rr.Header().Get("Retry-After"); got != "" {
		t.Errorf("expected no Retry-After header when RetryAfter=0, got %q", got)
	}
}

func TestAPIError_WithRetryAfter(t *testing.T) {
	base := model.ErrRPMExceeded
	if base.RetryAfter != 0 {
		t.Errorf("base ErrRPMExceeded should have RetryAfter=0, got %d", base.RetryAfter)
	}
	hinted := base.WithRetryAfter(45)
	if hinted.RetryAfter != 45 {
		t.Errorf("expected RetryAfter=45, got %d", hinted.RetryAfter)
	}
	// Ensure original is unchanged (defensive copy semantics).
	if base.RetryAfter != 0 {
		t.Errorf("WithRetryAfter must not mutate the receiver; base.RetryAfter=%d", base.RetryAfter)
	}
}

func TestWriteProtocolError_CountTokens_UsesAnthropicEnvelope(t *testing.T) {
	rr := httptest.NewRecorder()
	WriteProtocolError(rr, model.ResponseContractCountTokens, &model.APIError{
		HTTPStatus: http.StatusTooManyRequests,
		Type:       "rate_limit_error",
		Code:       "rpm_exceeded",
		Message:    "too many requests",
		RequestID:  "req-ct-1",
	})

	var payload map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["type"] != "error" {
		t.Fatalf("expected count_tokens to use anthropic envelope, got %+v", payload)
	}
	if payload["request_id"] != "req-ct-1" {
		t.Fatalf("expected request_id=req-ct-1, got %+v", payload["request_id"])
	}
	errObj := payload["error"].(map[string]any)
	if errObj["type"] != "rate_limit_error" {
		t.Fatalf("expected anthropic rate_limit_error, got %+v", errObj["type"])
	}
	if errObj["code"] != "rpm_exceeded" {
		t.Fatalf("expected code=rpm_exceeded, got %+v", errObj["code"])
	}
}

func TestBuildProtocolAwareUpstreamError_Anonymized_HidesUpstreamMessage(t *testing.T) {
	// Anonymized mode (the production default) must NOT pass upstream
	// `message` / `type` / `code` through to the client. Otherwise
	// provider name, model name, or project ID embedded in upstream
	// text leaks via 4xx / 429 responses.
	rc := &model.RequestContext{RequestID: "req-1"}
	result := &model.UpstreamResult{
		StatusCode: http.StatusTooManyRequests,
		Body:       []byte(`{"error":{"message":"OpenAI rate limit exceeded for org-abc on gpt-4o","type":"rate_limit_error","code":"quota_exceeded"}}`),
	}
	d := configsync.DisclosurePolicy{Mode: "anonymized"}.Resolve()
	apiErr := BuildProtocolAwareUpstreamErrorWithDisclosure(rc, result, d)

	if strings.Contains(apiErr.Message, "OpenAI") || strings.Contains(apiErr.Message, "gpt-4o") || strings.Contains(apiErr.Message, "org-abc") {
		t.Fatalf("anonymized mode must scrub upstream message; got %q", apiErr.Message)
	}
	// Standardized gateway message wins.
	if apiErr.Message == "" {
		t.Fatalf("expected fallback gateway message, got empty")
	}
}

func TestBuildProtocolAwareUpstreamError_Transparent_PreservesUpstreamMessage(t *testing.T) {
	// Transparent / debug modes opt into provider leakage explicitly.
	rc := &model.RequestContext{RequestID: "req-2"}
	result := &model.UpstreamResult{
		StatusCode: http.StatusBadRequest,
		Body:       []byte(`{"error":{"message":"invalid temperature","type":"invalid_request_error","code":"invalid_temperature"}}`),
	}
	d := configsync.DisclosurePolicy{Mode: "debug"}.Resolve()
	apiErr := BuildProtocolAwareUpstreamErrorWithDisclosure(rc, result, d)

	if apiErr.Message != "invalid temperature" {
		t.Fatalf("debug mode should preserve upstream message verbatim, got %q", apiErr.Message)
	}
}

func TestBuildProtocolAwareUpstreamError_OpenAIStyle(t *testing.T) {
	rc := &model.RequestContext{RequestID: "req-1"}
	result := &model.UpstreamResult{
		StatusCode:   http.StatusTooManyRequests,
		RetryAfterMs: 2100,
		Body:         []byte(`{"error":{"message":"quota exhausted","type":"rate_limit_error","code":"quota_exceeded"}}`),
	}

	apiErr := BuildProtocolAwareUpstreamError(rc, result)
	if apiErr.Message != "quota exhausted" {
		t.Fatalf("expected provider message preserved, got %q", apiErr.Message)
	}
	if apiErr.RetryAfter != 3 {
		t.Fatalf("expected retry_after=3, got %d", apiErr.RetryAfter)
	}
}

func TestBuildProtocolAwareUpstreamError_AnthropicRequestIDCapture(t *testing.T) {
	rc := &model.RequestContext{RequestID: "req-1"}
	result := &model.UpstreamResult{
		StatusCode: http.StatusBadRequest,
		Body:       []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"bad input"},"request_id":"anth-123"}`),
	}

	apiErr := BuildProtocolAwareUpstreamError(rc, result)
	if apiErr.Message != "bad input" {
		t.Fatalf("expected bad input, got %q", apiErr.Message)
	}
	if rc.UpstreamRequestID != "anth-123" {
		t.Fatalf("expected rc.UpstreamRequestID=anth-123, got %q", rc.UpstreamRequestID)
	}
}

// Audit #91: table-driven coverage of InferResponseContractFromPath +
// the per-protocol status enum maps (mapAnthropicErrorType /
// mapGeminiErrorStatus). Previous tests only sampled 2 cells (Anthropic
// 400, Gemini 429), leaving the status ladder + path inference free to
// drift silently.
//
// Bug this also catches (audit follow-up, 2026-05-20):
// /v1/messages/count_tokens used to fall through to ChatCompletions
// contract because path inference was an exact match on "/v1/messages".
// Anthropic SDK clients on count_tokens received OpenAI-flat envelopes.
// HasPrefix fix landed alongside this test.
func TestInferResponseContractFromPath(t *testing.T) {
	cases := []struct {
		name string
		path string
		want string
	}{
		// Anthropic namespace — both exact /v1/messages and sub-paths
		// must route to Anthropic envelope.
		{"messages_exact", "/v1/messages", model.ResponseContractAnthropic},
		{"messages_count_tokens", "/v1/messages/count_tokens", model.ResponseContractAnthropic},

		// Gemini — generateContent / streamGenerateContent are both
		// under /v1beta/models/* prefix.
		{"gemini_generate", "/v1beta/models/gemini-1.5-pro:generateContent", model.ResponseContractGemini},
		{"gemini_stream", "/v1beta/models/gemini-1.5-pro:streamGenerateContent", model.ResponseContractGemini},
		{"gemini_models_list", "/v1beta/models", model.ResponseContractChatCompletions}, // not /v1beta/models/

		// Responses — exact match only; client-side feature.
		{"responses_exact", "/v1/responses", model.ResponseContractResponses},
		{"responses_with_id", "/v1/responses/resp_abc", model.ResponseContractChatCompletions}, // GET retrieve goes default

		// OpenAI flat (default fallback).
		{"chat", "/v1/chat/completions", model.ResponseContractChatCompletions},
		{"embeddings", "/v1/embeddings", model.ResponseContractChatCompletions},
		{"models", "/v1/models", model.ResponseContractChatCompletions},
		{"rerank", "/v1/rerank", model.ResponseContractChatCompletions},
		{"unknown", "/something/random", model.ResponseContractChatCompletions},
		{"empty", "", model.ResponseContractChatCompletions},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := InferResponseContractFromPath(c.path)
			if got != c.want {
				t.Errorf("path %q: got %q want %q", c.path, got, c.want)
			}
		})
	}
}

// Audit #91: mapAnthropicErrorType per-status mapping table. Pins every
// status that has a dedicated branch — any future refactor that drops
// a case (or flips the wrong canonical Type for a status) trips here.
// Anthropic-canonical types — overloaded_error is Anthropic-specific
// (NOT in OpenAI's 5-class set) and is intentionally used by /v1/messages
// SDKs for 503 retry decisions.
func TestMapAnthropicErrorType_StatusLadder(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{http.StatusBadRequest, "invalid_request_error"},            // 400
		{http.StatusUnauthorized, "authentication_error"},           // 401
		{http.StatusForbidden, "permission_error"},                  // 403
		{http.StatusNotFound, "invalid_request_error"},              // 404 — falls to default
		{http.StatusRequestEntityTooLarge, "invalid_request_error"}, // 413
		{http.StatusUnprocessableEntity, "invalid_request_error"},   // 422
		{http.StatusTooManyRequests, "rate_limit_error"},            // 429
		{http.StatusInternalServerError, "api_error"},               // 500
		{http.StatusBadGateway, "api_error"},                        // 502
		{http.StatusServiceUnavailable, "overloaded_error"},         // 503
		{http.StatusGatewayTimeout, "api_error"},                    // 504
	}
	for _, c := range cases {
		t.Run(strings.ReplaceAll(http.StatusText(c.status), " ", "_"), func(t *testing.T) {
			got := mapAnthropicErrorType(&model.APIError{HTTPStatus: c.status})
			if got != c.want {
				t.Errorf("status %d: got %q want %q", c.status, got, c.want)
			}
		})
	}
	// Nil safety: callers in writeAnthropicError have already validated
	// apiErr non-nil, but defense-in-depth.
	if got := mapAnthropicErrorType(nil); got != "api_error" {
		t.Errorf("nil apiErr fallback: got %q want api_error", got)
	}
}

// Audit #91: mapGeminiErrorStatus enum ladder per google.rpc.Status spec.
// Each branch maps an HTTP status to its canonical enum; drift here
// would break Google SDK consumers' type assertions on error.status.
func TestMapGeminiErrorStatus_EnumLadder(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{http.StatusBadRequest, "INVALID_ARGUMENT"},            // 400
		{http.StatusUnauthorized, "UNAUTHENTICATED"},           // 401
		{http.StatusForbidden, "PERMISSION_DENIED"},            // 403
		{http.StatusNotFound, "NOT_FOUND"},                     // 404
		{http.StatusConflict, "ABORTED"},                       // 409
		{http.StatusRequestEntityTooLarge, "INVALID_ARGUMENT"}, // 413 reuses 400's enum
		{http.StatusTooManyRequests, "RESOURCE_EXHAUSTED"},     // 429
		{http.StatusInternalServerError, "INTERNAL"},           // 500
		{http.StatusBadGateway, "INTERNAL"},                    // 502 (>=500 default)
		{http.StatusServiceUnavailable, "UNAVAILABLE"},         // 503
		{http.StatusGatewayTimeout, "INTERNAL"},                // 504 (>=500 default)
		{http.StatusTeapot, "UNKNOWN"},                         // 418 — non-mapped 4xx
		{0, "UNKNOWN"},                                         // missing status
	}
	for _, c := range cases {
		t.Run(strings.ReplaceAll(http.StatusText(c.status)+"_"+fmtInt(c.status), " ", "_"), func(t *testing.T) {
			got := mapGeminiErrorStatus(c.status)
			if got != c.want {
				t.Errorf("status %d: got %q want %q", c.status, got, c.want)
			}
		})
	}
}

func fmtInt(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [12]byte
	pos := len(buf)
	n := i
	for n > 0 {
		pos--
		buf[pos] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[pos:])
}
