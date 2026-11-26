package response

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

type failingFormatter struct{}

func (f *failingFormatter) FormatResponse(_ *model.StandardResponse) ([]byte, error) {
	return nil, assertErr("format failed")
}

func (f *failingFormatter) FormatEvent(_ *model.StandardStreamEvent) ([]byte, error) {
	return nil, assertErr("format failed")
}

func (f *failingFormatter) ContentType() string { return "application/json" }
func (f *failingFormatter) Name() string        { return "failing" }

type assertErr string

func (e assertErr) Error() string { return string(e) }

func newResponderForTest(t *testing.T, formatter ResponseFormatter) *Responder {
	t.Helper()

	adapters := upstream.NewAdapterRegistry()
	adapters.RegisterResponse("openai", chat.NewOpenAI())

	formatters := NewFormatterRegistry()
	if formatter != nil {
		formatters.Register("openai", formatter)
	}

	return NewResponder(adapters, formatters)
}

func formatDispositionFor(rc *model.RequestContext, field string) *model.FieldDisposition {
	for i := range rc.FieldDispositions {
		if rc.FieldDispositions[i].Direction == model.FieldDirectionResponse &&
			rc.FieldDispositions[i].FieldPath == field &&
			rc.FieldDispositions[i].Reason == "response_format" {
			return &rc.FieldDispositions[i]
		}
	}
	return nil
}

func TestExecutedOutboundSpec_UsesExecutedOutboundProtocolOnly(t *testing.T) {
	spec := executedOutboundSpec(&model.RequestContext{
		ProviderID:               "anthropic",
		ExecutedApiType:          "anthropic",
		ExecutedOutboundProtocol: "openai",
	})
	if spec == nil || spec.OutboundProtocol != "openai" {
		t.Fatalf("expected executed outbound protocol to win, got %+v", spec)
	}

	if got := executedOutboundSpec(&model.RequestContext{
		ProviderID:      "openai",
		ExecutedApiType: "openai",
		InboundProtocol: "openai",
	}); got != nil {
		t.Fatalf("expected no provider_id/api_type fallback when ExecutedOutboundProtocol is empty, got %+v", got)
	}
}

func TestResponderWriteResult_FormatsResponseAndInjectsGatewayMeta(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	// This test asserts that _gateway.provider / model_id are surfaced;
	// new default disclosure is anonymized which strips them. Switch the
	// responder to debug mode so the assertions still hold.
	responder.SetDisclosure(configsync.DisclosurePolicy{Mode: "debug"}.Resolve())
	rc := &model.RequestContext{
		RequestID:                "req-1",
		ProviderID:               "openai",
		ExecutedOutboundProtocol: "openai",
		UpstreamModel:            "gpt-4o",
		InboundProtocol:          "openai",
		StartTime:                time.Now().Add(-150 * time.Millisecond),
		TTFBMs:                   23,
		IdempotencyKey:           "test-idem-key", // required for ResponseBody caching
	}
	result := &model.UpstreamResult{
		Success:    true,
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       []byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12}}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("expected application/json, got %q", got)
	}
	if rc.InputTokens != 5 || rc.OutputTokens != 7 || rc.TotalTokens != 12 {
		t.Fatalf("expected usage 5/7/12, got %d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "provider" {
		t.Fatalf("expected token source provider, got %q", rc.TokenSource)
	}
	if rc.FinishReason != "stop" {
		t.Fatalf("expected finish reason stop, got %q", rc.FinishReason)
	}
	if rc.ResponseSizeBytes != len(rr.Body.Bytes()) {
		t.Fatalf("expected response size %d, got %d", len(rr.Body.Bytes()), rc.ResponseSizeBytes)
	}
	if string(rc.ResponseBody) != rr.Body.String() {
		t.Fatalf("expected response body cached for idempotency")
	}

	var payload map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	usage, ok := payload["usage"].(map[string]any)
	if !ok {
		t.Fatalf("expected usage object, got %+v", payload["usage"])
	}
	gateway, ok := usage["_gateway"].(map[string]any)
	if !ok {
		t.Fatalf("expected _gateway metadata, got %+v", usage)
	}
	if gateway["provider"] != "openai" {
		t.Fatalf("expected provider openai, got %+v", gateway["provider"])
	}
	if gateway["model_id"] != "gpt-4o" {
		t.Fatalf("expected model_id gpt-4o, got %+v", gateway["model_id"])
	}
	if gateway["ttfb_ms"] != float64(23) {
		t.Fatalf("expected ttfb_ms 23, got %+v", gateway["ttfb_ms"])
	}
}

func TestResponderWriteResult_FastPathCapturesTopLevelResponseIDAndFinalizesAttempt(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	responder.SetResponseFastPath(true)
	rc := &model.RequestContext{
		RequestID:                "req-anthropic-fast-id",
		ProviderID:               "anthropic-compatible",
		ExecutedOutboundProtocol: bindingspec.OutboundAnthropic,
		InboundProtocol:          bindingspec.OutboundAnthropic,
		ResponseContract:         model.ResponseContractAnthropic,
		StartTime:                time.Now(),
		EventAttempts:            []model.RequestEventAttempt{{AttemptIndex: 1, Status: "success"}},
	}
	result := &model.UpstreamResult{
		Success:    true,
		StatusCode: http.StatusOK,
		Body:       []byte(`{"id":"msg_fast_123","type":"message","role":"assistant","content":[{"type":"text","text":"hi"}],"usage":{"input_tokens":2,"output_tokens":3}}`),
	}

	responder.WriteResult(httptest.NewRecorder(), rc, result)

	if rc.ResponseTransformMode != "fast_path" {
		t.Fatalf("ResponseTransformMode=%q, want fast_path", rc.ResponseTransformMode)
	}
	if rc.ResponseID != "msg_fast_123" {
		t.Fatalf("ResponseID=%q, want msg_fast_123", rc.ResponseID)
	}
	if got := rc.EventAttempts[0].UpstreamResponseID; got != "msg_fast_123" {
		t.Fatalf("final attempt UpstreamResponseID=%q, want msg_fast_123", got)
	}
}

func TestResponderWriteResult_AdapterPathFinalizesParsedResponseIDOnAttempt(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	responder.SetResponseFastPath(false)
	rc := &model.RequestContext{
		RequestID:                "req-adapter-id",
		ProviderID:               "openai",
		ExecutedOutboundProtocol: bindingspec.OutboundOpenAI,
		InboundProtocol:          bindingspec.OutboundOpenAI,
		ResponseContract:         model.ResponseContractChatCompletions,
		StartTime:                time.Now(),
		EventAttempts:            []model.RequestEventAttempt{{AttemptIndex: 1, Status: "success"}},
	}
	result := &model.UpstreamResult{
		Success:    true,
		StatusCode: http.StatusOK,
		Body:       []byte(`{"id":"chatcmpl_adapter_123","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5}}`),
	}

	responder.WriteResult(httptest.NewRecorder(), rc, result)

	if rc.ResponseTransformMode != "adapter_transform" {
		t.Fatalf("ResponseTransformMode=%q, want adapter_transform", rc.ResponseTransformMode)
	}
	if rc.ResponseID != "chatcmpl_adapter_123" {
		t.Fatalf("ResponseID=%q, want chatcmpl_adapter_123", rc.ResponseID)
	}
	if got := rc.EventAttempts[0].UpstreamResponseID; got != "chatcmpl_adapter_123" {
		t.Fatalf("final attempt UpstreamResponseID=%q, want chatcmpl_adapter_123", got)
	}
}

func TestResponderWriteResult_RecordsResponseFormatDisposition(t *testing.T) {
	adapters := upstream.NewAdapterRegistry()
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	formatters := NewFormatterRegistry()
	formatters.Register(model.ResponseContractAnthropic, NewAnthropicFormatter())
	responder := NewResponder(adapters, formatters)

	rc := &model.RequestContext{
		RequestID:                "req-format-disposition",
		ProviderID:               "openai",
		ExecutedOutboundProtocol: "openai",
		ExecutedBridge:           bindingspec.BridgeAnthropicToOpenAIChat,
		InboundProtocol:          "anthropic",
		ResponseContract:         model.ResponseContractAnthropic,
		StartTime:                time.Now(),
	}
	result := &model.UpstreamResult{
		Success:    true,
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       []byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12}}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	d := formatDispositionFor(rc, "$")
	if d == nil {
		t.Fatalf("expected response format disposition, got %+v", rc.FieldDispositions)
	}
	if d.Action != model.FieldActionTranslated {
		t.Fatalf("Action=%q, want %q", d.Action, model.FieldActionTranslated)
	}
	if d.SourceStage != "standard_response" || d.TargetStage != "client_response" {
		t.Fatalf("stages=(%q,%q), want standard_response/client_response", d.SourceStage, d.TargetStage)
	}
	if d.ProtocolFrom != "openai" || d.ProtocolTo != "anthropic" {
		t.Fatalf("protocols=(%q,%q), want openai/anthropic", d.ProtocolFrom, d.ProtocolTo)
	}
	if d.Feature != model.ResponseContractAnthropic || d.ProviderID != "openai" {
		t.Fatalf("context feature/provider=(%q,%q), want %q/openai", d.Feature, d.ProviderID, model.ResponseContractAnthropic)
	}
	if d.RawBodyKind != "client_response" {
		t.Fatalf("RawBodyKind=%q, want client_response", d.RawBodyKind)
	}
}

// TestResponderWriteResult_OpenAIWireShape pins OpenAI's actual wire shape:
// prompt_tokens / completion_tokens / total_tokens + prompt_tokens_details.cached_tokens
// + completion_tokens_details.reasoning_tokens. No top-level cache_hit_tokens —
// that's a gateway-internal canonical key, not what OpenAI returns.
// Source: platform.openai.com/docs/api-reference/chat.
func TestResponderWriteResult_OpenAIWireShape(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	rc := &model.RequestContext{
		RequestID:                "req-usage-openai",
		ProviderID:               "openai",
		ExecutedOutboundProtocol: "openai",
		UpstreamModel:            "gpt-4o",
		InboundProtocol:          "openai",
		StartTime:                time.Now().Add(-100 * time.Millisecond),
	}
	result := &model.UpstreamResult{
		Success:    true,
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body: []byte(`{
			"id":"chatcmpl-usage","object":"chat.completion","model":"gpt-4o",
			"choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],
			"usage":{
				"prompt_tokens":100,"completion_tokens":50,"total_tokens":150,
				"prompt_tokens_details":{"cached_tokens":40},
				"completion_tokens_details":{"reasoning_tokens":10}
			}
		}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rc.InputTokens != 100 || rc.OutputTokens != 50 || rc.TotalTokens != 150 {
		t.Fatalf("expected usage 100/50/150, got %d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if got := rc.TokenExtra("cached_tokens"); got != 40 {
		t.Fatalf("expected cached_tokens=40 (pass-through), got %d", got)
	}
	if got := rc.TokenExtra("reasoning_tokens"); got != 10 {
		t.Fatalf("expected reasoning_tokens=10 (pass-through), got %d", got)
	}

	var payload map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	usage := payload["usage"].(map[string]any)
	if usage["prompt_tokens"].(float64) != 100 {
		t.Fatalf("expected prompt_tokens=100 in formatted response, got %v", usage["prompt_tokens"])
	}
	details := usage["prompt_tokens_details"].(map[string]any)
	if details["cached_tokens"].(float64) != 40 {
		t.Fatalf("expected formatted cached_tokens=40, got %v", details["cached_tokens"])
	}
}

// TestResponderWriteResult_AnthropicWireShape pins Anthropic Messages API:
// input_tokens / output_tokens (not prompt/completion) + cache_creation_input_tokens
// / cache_read_input_tokens at usage top level. Per anthropic.go semantic
// rc.InputTokens sums fresh + cache_creation + cache_read.
// Source: docs.anthropic.com/en/api/messages.
func TestResponderWriteResult_AnthropicWireShape(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	rc := &model.RequestContext{
		RequestID:       "req-usage-anthropic",
		ProviderID:      "anthropic",
		UpstreamModel:   "claude-3-5-sonnet-20241022",
		InboundProtocol: "anthropic",
		StartTime:       time.Now().Add(-100 * time.Millisecond),
	}
	result := &model.UpstreamResult{
		Success:    true,
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body: []byte(`{
			"id":"msg_xyz","type":"message","role":"assistant","model":"claude-3-5-sonnet-20241022",
			"stop_reason":"end_turn",
			"content":[{"type":"text","text":"hello"}],
			"usage":{
				"input_tokens":50,
				"output_tokens":20,
				"cache_creation_input_tokens":100,
				"cache_read_input_tokens":200
			}
		}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	// Anthropic semantic: InputTokens = fresh 50 + cache_creation 100 + cache_read 200 = 350
	if rc.InputTokens != 350 {
		t.Fatalf("expected InputTokens=350 (50+100+200, anthropic.go sum semantic), got %d", rc.InputTokens)
	}
	if rc.OutputTokens != 20 {
		t.Fatalf("expected OutputTokens=20, got %d", rc.OutputTokens)
	}
	if got := rc.TokenExtra("cache_read_input_tokens"); got != 200 {
		t.Fatalf("expected cache_read_input_tokens=200 (pass-through), got %d", got)
	}
	if got := rc.TokenExtra("cache_creation_input_tokens"); got != 100 {
		t.Fatalf("expected cache_creation_input_tokens=100 (pass-through), got %d", got)
	}
}

// TestResponderWriteResult_DeepSeekWireShape pins DeepSeek's OpenAI-compat
// extension: prompt_cache_hit_tokens / prompt_cache_miss_tokens at usage top
// level (not nested in prompt_tokens_details — that's the OpenAI quirk).
// Source: api-docs.deepseek.com.
func TestResponderWriteResult_DeepSeekWireShape(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	rc := &model.RequestContext{
		RequestID:       "req-usage-deepseek",
		ProviderID:      "deepseek",
		UpstreamModel:   "deepseek-chat",
		InboundProtocol: "openai",
		StartTime:       time.Now().Add(-100 * time.Millisecond),
	}
	result := &model.UpstreamResult{
		Success:    true,
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body: []byte(`{
			"id":"chatcmpl-ds","object":"chat.completion","model":"deepseek-chat",
			"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
			"usage":{
				"prompt_tokens":100,"completion_tokens":30,"total_tokens":130,
				"prompt_cache_hit_tokens":70,
				"prompt_cache_miss_tokens":30
			}
		}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rc.InputTokens != 100 || rc.OutputTokens != 30 || rc.TotalTokens != 130 {
		t.Fatalf("expected usage 100/30/130, got %d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if got := rc.TokenExtra("prompt_cache_hit_tokens"); got != 70 {
		t.Fatalf("expected prompt_cache_hit_tokens=70 (pass-through), got %d", got)
	}
	if got := rc.TokenExtra("prompt_cache_miss_tokens"); got != 30 {
		t.Fatalf("expected prompt_cache_miss_tokens=30 (pass-through), got %d", got)
	}
}

func TestResponderWriteResult_WritesPlatformHeaders(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	responder.SetDisclosure(configsync.DisclosurePolicy{Mode: "debug"}.Resolve())

	rc := &model.RequestContext{
		RequestID:         "req-hdr",
		ClientRequestID:   "client-hdr",
		ProviderID:        "openai",
		ActualModel:       "gpt-4o-2024-08-06", // post-fallback logical model surfaces in X-Model-ID
		UpstreamModel:     "gpt-4o-2024-08-06", // wire string; must NOT leak through X-Model-ID
		InboundProtocol:   "openai",
		RoutingStrategy:   "weight",
		RoutingReason:     "fallback_chain",
		FallbackCount:     1,
		UpstreamRequestID: "up-req-1",
		TokenSource:       "provider",
		RPMRemaining:      97,
		TPMRemaining:      4900,
		Meta: testutil.NewKeyMetaWithPolicies(
			"k1",
			testutil.RateLimitPolicy("rpm", "key", "k1", 100),
			testutil.RateLimitPolicy("tpm", "key", "k1", 5000),
		),
		MatchedPolicies: model.PolicyMatchSet{
			Resolved: true,
			RateLimit: []model.EffectivePolicy{
				testutil.RateLimitPolicy("rpm", "key", "k1", 100),
				testutil.RateLimitPolicy("tpm", "key", "k1", 5000),
			},
		},
	}
	result := &model.UpstreamResult{
		Success:    true,
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       []byte(`{"id":"chatcmpl-hdr","object":"chat.completion","model":"gpt-4o-2024-08-06","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if got := rr.Header().Get("X-Request-ID"); got != "req-hdr" {
		t.Fatalf("expected X-Request-ID=req-hdr, got %q", got)
	}
	if got := rr.Header().Get("X-Client-Request-ID"); got != "client-hdr" {
		t.Fatalf("expected X-Client-Request-ID=client-hdr, got %q", got)
	}
	if got := rr.Header().Get("X-Provider"); got != "openai" {
		t.Fatalf("expected X-Provider=openai, got %q", got)
	}
	if got := rr.Header().Get("X-Model-ID"); got != "gpt-4o-2024-08-06" {
		t.Fatalf("expected X-Model-ID set, got %q", got)
	}
	if got := rr.Header().Get("X-RateLimit-Limit-RPM"); got != "100" {
		t.Fatalf("expected X-RateLimit-Limit-RPM=100, got %q", got)
	}
	if got := rr.Header().Get("X-RateLimit-Remaining-RPM"); got != "97" {
		t.Fatalf("expected X-RateLimit-Remaining-RPM=97, got %q", got)
	}
	if got := rr.Header().Get("X-RateLimit-Limit-TPM"); got != "5000" {
		t.Fatalf("expected X-RateLimit-Limit-TPM=5000, got %q", got)
	}
	if got := rr.Header().Get("X-RateLimit-Remaining-TPM"); got != "4900" {
		t.Fatalf("expected X-RateLimit-Remaining-TPM=4900, got %q", got)
	}
	if got := rr.Header().Get("X-Model-Used"); got != "" {
		t.Fatalf("expected legacy X-Model-Used to stay empty, got %q", got)
	}
}

// Cohere v2 uses its own wire shape (tokens.input_tokens / output_tokens
// nested) that usage_extractor.go's usageData doesn't recognize. Forcing
// the adapter path keeps ParseResponse → applyUsageToRequestContext on
// duty, which the cohere_v2 adapter implements correctly. G3 (2026-05-22).
func TestResponderCanResponseFastPath_DisablesForCohereV2(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	responder.SetResponseFastPath(true)

	rc := &model.RequestContext{
		InboundProtocol:  "openai",
		ResponseContract: model.ResponseContractChatCompletions,
	}
	result := &model.UpstreamResult{StatusCode: http.StatusOK}

	if responder.canResponseFastPath(rc, result, "cohere_v2") {
		t.Fatal("cohere_v2 must stay on adapter path — usageData doesn't recognize tokens.* nesting")
	}
}

func TestResponder_RuntimeSettersCloneMaps(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())

	codes := map[string]string{"provider-1": "openai"}
	responder.SetProviderCodes(codes)
	responder.SetResponseFastPath(true)
	responder.SetDisclosure(configsync.DisclosurePolicy{Mode: "debug"}.Resolve())

	codes["provider-1"] = "mutated"

	rt := responder.runtime()
	if rt.providerCodes["provider-1"] != "openai" {
		t.Fatalf("expected provider codes snapshot to be cloned, got %+v", rt.providerCodes)
	}
	if !rt.responseFastPath {
		t.Fatal("expected response fast path enabled in runtime snapshot")
	}
	if !rt.disclosure.ExposeProviderName {
		t.Fatalf("expected debug disclosure snapshot, got %+v", rt.disclosure)
	}
}

func TestResponderWriteResult_UpstreamErrorRestoredToInboundProtocol(t *testing.T) {
	responder := NewResponder(nil, nil)
	rc := &model.RequestContext{
		RequestID:        "req-err",
		ResponseContract: model.ResponseContractAnthropic,
		InboundProtocol:  "anthropic",
	}
	body := []byte(`{"error":{"message":"quota exhausted"}}`)
	result := &model.UpstreamResult{
		StatusCode: http.StatusTooManyRequests,
		Body:       body,
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", rr.Code)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("expected default application/json, got %q", got)
	}
	if rc.ResponseSizeBytes != len(body) {
		t.Fatalf("expected response size %d, got %d", len(body), rc.ResponseSizeBytes)
	}
	var payload map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode protocol error: %v", err)
	}
	if payload["type"] != "error" {
		t.Fatalf("expected anthropic error envelope, got %+v", payload)
	}
}

func TestResponderWriteResult_StreamingOnlyUpdatesContext(t *testing.T) {
	responder := NewResponder(nil, nil)
	rc := &model.RequestContext{RequestID: "req-stream"}
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Streamed:   true,
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rc.StatusCode != http.StatusOK {
		t.Fatalf("expected rc status 200, got %d", rc.StatusCode)
	}
	if rr.Body.Len() != 0 {
		t.Fatalf("expected no body for streamed response, got %q", rr.Body.String())
	}
	if rr.Header().Get("Content-Type") != "" {
		t.Fatalf("expected no content type to be written")
	}
}

// TestResponderWriteResult_FormattingFailureFallsBackToRaw covers the
// SAME-PROTOCOL fallback path (openai inbound + openai upstream): the raw
// body has the right wire shape, so falling back to passthrough preserves
// the protocol contract even when the formatter errors.
func TestResponderWriteResult_FormattingFailureFallsBackToRaw(t *testing.T) {
	responder := newResponderForTest(t, &failingFormatter{})
	rc := &model.RequestContext{
		RequestID:                "req-fallback",
		ProviderID:               "openai",
		ExecutedOutboundProtocol: "openai",
		UpstreamModel:            "gpt-4o",
		InboundProtocol:          "openai",
	}
	body := []byte(`{"id":"chatcmpl-2","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"fallback"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`)
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       body,
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if rr.Body.String() != string(body) {
		t.Fatalf("expected raw passthrough body, got %q", rr.Body.String())
	}
	if rc.InputTokens != 3 || rc.OutputTokens != 4 || rc.TotalTokens != 7 {
		t.Fatalf("expected usage 3/4/7, got %d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "provider" {
		t.Fatalf("expected provider token source, got %q", rc.TokenSource)
	}
	if rc.FinishReason != "stop" {
		t.Fatalf("expected finish reason stop, got %q", rc.FinishReason)
	}
}

// TestResponderWriteResult_PassthroughCachesFilteredBodyNotRaw is the GW-1
// regression: when a request has an idempotency key and the passthrough
// fallback path is taken, the cached body must be the disclosure-filtered
// body so the replay reproduces the same anonymized response. Caching the
// raw upstream body would leak system_fingerprint / provider model on the
// second hit.
func TestResponderWriteResult_PassthroughCachesFilteredBodyNotRaw(t *testing.T) {
	responder := newResponderForTest(t, &failingFormatter{})
	// Anonymized disclosure: strip system_fingerprint, rewrite model.
	responder.SetDisclosure(configsync.DisclosurePolicy{Mode: "anonymized"}.Resolve())
	rc := &model.RequestContext{
		RequestID:       "req-replay-leak",
		ProviderID:      "openai",
		Model:           "platform-gpt",
		UpstreamModel:   "gpt-4o",
		InboundProtocol: "openai",
		IdempotencyKey:  "idem-leak-key",
	}
	rawBody := []byte(`{"id":"chatcmpl-leak","object":"chat.completion","model":"gpt-4o","system_fingerprint":"fp_secret_v3","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       rawBody,
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	written := rr.Body.String()
	if strings.Contains(written, "system_fingerprint") {
		t.Fatalf("written body must NOT contain system_fingerprint, got %q", written)
	}
	if strings.Contains(written, "fp_secret_v3") {
		t.Fatalf("written body leaked the fingerprint value, got %q", written)
	}
	// The cached replay body MUST equal the filtered body, not the raw upstream.
	if string(rc.ResponseBody) != written {
		t.Fatalf("cached body must equal written body\n got:    %q\n wanted: %q", string(rc.ResponseBody), written)
	}
	if strings.Contains(string(rc.ResponseBody), "system_fingerprint") || strings.Contains(string(rc.ResponseBody), "fp_secret_v3") {
		t.Fatalf("cached body leaked the fingerprint, got %q", string(rc.ResponseBody))
	}
	if rc.ResponseSizeBytes != len(rr.Body.Bytes()) {
		t.Fatalf("ResponseSizeBytes %d does not match written %d", rc.ResponseSizeBytes, len(rr.Body.Bytes()))
	}
}

// TestResponderWriteResult_CrossProtocolFormatFailureReturns502 covers the
// CROSS-PROTOCOL safety guard. When inbound (anthropic) and upstream
// (openai) speak different protocols and the formatter fails, the raw
// upstream body would be openai-shaped — wrong for the anthropic client.
// The gateway must surface a structured 502 instead of silently forwarding
// the wrong wire format.
func TestResponderWriteResult_CrossProtocolFormatFailureReturns502(t *testing.T) {
	responder := newResponderForTest(t, &failingFormatter{})
	rc := &model.RequestContext{
		RequestID:                "req-cross-fail",
		ProviderID:               "openai", // upstream provider catalog ID
		ExecutedOutboundProtocol: "openai", // upstream wire protocol
		UpstreamModel:            "gpt-4o",
		InboundProtocol:          "anthropic", // client expects anthropic shape
		ResponseContract:         model.ResponseContractAnthropic,
	}
	body := []byte(`{"id":"chatcmpl-1","choices":[{"message":{"role":"assistant","content":"hi"}}]}`)
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       body,
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rr.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 BadGateway on cross-protocol transform failure, got %d", rr.Code)
	}
	// The error body must not be the raw upstream response (which is
	// openai-shaped and would mislead the anthropic client).
	if rr.Body.String() == string(body) {
		t.Fatalf("response body must NOT be the raw upstream payload on cross-protocol failure")
	}
	if rc.StatusCode != http.StatusBadGateway {
		t.Errorf("rc.StatusCode = %d, want 502", rc.StatusCode)
	}
}

func TestInboundMatchesUpstream(t *testing.T) {
	tests := []struct {
		name     string
		inbound  string
		upstream string
		want     bool
	}{
		{name: "openai same wire", inbound: "openai", upstream: "openai", want: true},
		{name: "glm same wire", inbound: "glm", upstream: "glm", want: true},
		{name: "responses distinct from openai", inbound: "responses", upstream: "openai", want: false},
		{name: "openai shares wire family with glm", inbound: "openai", upstream: "glm", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := inboundMatchesUpstream(tt.inbound, tt.upstream); got != tt.want {
				t.Fatalf("inboundMatchesUpstream(%q, %q)=%v, want %v", tt.inbound, tt.upstream, got, tt.want)
			}
		})
	}
}

// TestInjectGatewayMeta_WritesInPartsWithoutExtraAllocation verifies that the
// gateway metadata is written to the ResponseWriter without assembling a single
// concatenated buffer — the client receives identical bytes either way.
func TestInjectGatewayMeta_WritesInPartsWithoutExtraAllocation(t *testing.T) {
	body := []byte(`{"id":"chatcmpl-1","choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)
	rc := &model.RequestContext{
		RequestID:  "req-gw",
		ProviderID: "openai",
		Model:      "gpt-4o",
	}

	// Collect what is written to the ResponseWriter
	rr := httptest.NewRecorder()
	writeBodyWithGatewayMeta(rr, body, rc, configsync.DisclosurePolicy{Mode: "debug"}.Resolve())
	written := rr.Body.Bytes()

	// The written bytes must be valid JSON containing both the original payload
	// and the injected _gateway field.
	var got map[string]any
	if err := json.Unmarshal(written, &got); err != nil {
		t.Fatalf("written output is not valid JSON: %v\nbody: %s", err, written)
	}
	// _gateway is injected inside the "usage" object
	usage, ok := got["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage field missing or wrong type in: %s", written)
	}
	if _, ok := usage["_gateway"]; !ok {
		t.Errorf("_gateway not found inside usage: %s", written)
	}
	if int(usage["total_tokens"].(float64)) != 15 {
		t.Errorf("usage corrupted: %v", usage)
	}
}

// TestInjectGatewayMeta_NoUsageField_WritesBodyUnchanged verifies that when the
// response has no "usage" field the body is written as-is, with no _gateway injection.
func TestInjectGatewayMeta_NoUsageField_WritesBodyUnchanged(t *testing.T) {
	body := []byte(`{"id":"chatcmpl-2","choices":[]}`)
	rc := &model.RequestContext{RequestID: "req-no-usage"}

	rr := httptest.NewRecorder()
	writeBodyWithGatewayMeta(rr, body, rc, configsync.AnonymizedDisclosure)

	if got := rr.Body.String(); got != string(body) {
		t.Errorf("expected body unchanged, got %s", got)
	}
}

// TestResponseBody_OnlyPopulatedWhenIdempotencyKeySet verifies that rc.ResponseBody
// is only populated when the request carries an Idempotency-Key, so we skip the
// body copy for the ~95%% of requests that don't use idempotency.
func TestResponseBody_OnlyPopulatedWhenIdempotencyKeySet(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())

	upstream_body := []byte(`{"id":"c1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8},"model":"gpt-4o"}`)

	t.Run("no idempotency key: ResponseBody is empty", func(t *testing.T) {
		rc := &model.RequestContext{
			RequestID: "req-no-idem", ProviderID: "openai",
			ResponseContract: "openai", InboundProtocol: "openai",
		}
		result := &model.UpstreamResult{StatusCode: 200, Body: upstream_body}
		rr := httptest.NewRecorder()
		responder.WriteResult(rr, rc, result)

		if len(rc.ResponseBody) != 0 {
			t.Errorf("expected empty ResponseBody when no idempotency key, got %d bytes", len(rc.ResponseBody))
		}
	})

	t.Run("with idempotency key: ResponseBody is populated", func(t *testing.T) {
		rc := &model.RequestContext{
			RequestID: "req-idem", ProviderID: "openai",
			ResponseContract: "openai", InboundProtocol: "openai",
			IdempotencyKey: "idem-abc123",
		}
		result := &model.UpstreamResult{StatusCode: 200, Body: upstream_body}
		rr := httptest.NewRecorder()
		responder.WriteResult(rr, rc, result)

		if len(rc.ResponseBody) == 0 {
			t.Errorf("expected ResponseBody populated when idempotency key set")
		}
		if string(rc.ResponseBody) != rr.Body.String() {
			t.Errorf("ResponseBody should match what was written to client")
		}
	})
}

func TestResponderWriteResult_EmptyErrorBodyStandardizesResponse(t *testing.T) {
	responder := NewResponder(nil, nil)
	rc := &model.RequestContext{RequestID: "req-empty"}
	result := &model.UpstreamResult{
		StatusCode: http.StatusBadGateway,
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rr.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", rr.Code)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("expected application/json, got %q", got)
	}

	var payload map[string]map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	errObj := payload["error"]
	if errObj["request_id"] != "req-empty" {
		t.Fatalf("expected request_id req-empty, got %+v", errObj["request_id"])
	}
	message, _ := errObj["message"].(string)
	// 2026-05-26: sanitize now collapses upstream_error variants
	// (Bad Gateway / Gateway Timeout / ...) into a uniform customer-
	// facing phrase. HTTP status (502) still distinguishes the class
	// — the message text is generic on purpose to avoid leaking
	// supply-chain detail.
	if message != "Service temporarily unavailable" {
		t.Fatalf("expected generic sanitized message, got %q", message)
	}
}

// EX-14 (probe-021, 2026-05-23): upstream timeouts surfaced as 504 from
// transport.go with an empty body. Responder's empty-body branch used to
// label every empty 4xx/5xx as `empty_error_body`, masking the high-signal
// timeout/network classes — ops dashboards & alerts couldn't distinguish
// "upstream missed deadline" from "upstream sent a status with no body".
// Lock the per-status mapping so future refactors keep the distinction.
func TestResponderWriteResult_EmptyBodyTimeoutMarksUpstreamTimeout(t *testing.T) {
	responder := NewResponder(nil, nil)
	rc := &model.RequestContext{RequestID: "req-timeout", StartTime: time.Now()}
	result := &model.UpstreamResult{
		StatusCode: http.StatusGatewayTimeout,
		// No body — transport.go sets 504 + err when net.Error.Timeout()
		// or ctx.DeadlineExceeded fires before the upstream sends bytes.
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rc.FailureCode != "upstream_timeout" {
		t.Errorf("FailureCode=%q, want upstream_timeout (504 empty-body must classify as timeout, not empty_error_body)", rc.FailureCode)
	}
	if rc.FailureStage != "response" {
		t.Errorf("FailureStage=%q, want response", rc.FailureStage)
	}
}

// EX-14 sibling: 502 (TCP refused / network unreachable / DNS fail) also
// arrives at the responder with an empty body. Distinct from timeout so
// runbook can route "vendor reachable but slow" vs "vendor unreachable".
func TestResponderWriteResult_EmptyBodyBadGatewayMarksUpstreamUnreachable(t *testing.T) {
	responder := NewResponder(nil, nil)
	rc := &model.RequestContext{RequestID: "req-badgw", StartTime: time.Now()}
	result := &model.UpstreamResult{
		StatusCode: http.StatusBadGateway,
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rc.FailureCode != "upstream_unreachable" {
		t.Errorf("FailureCode=%q, want upstream_unreachable", rc.FailureCode)
	}
}

// Pure empty-body case (e.g. 500 with empty body): keep the original
// `empty_error_body` semantics so existing dashboards filtering on it
// stay valid.
func TestResponderWriteResult_EmptyBody500KeepsEmptyErrorBody(t *testing.T) {
	responder := NewResponder(nil, nil)
	rc := &model.RequestContext{RequestID: "req-500-empty", StartTime: time.Now()}
	result := &model.UpstreamResult{
		StatusCode: http.StatusInternalServerError,
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rc.FailureCode != "empty_error_body" {
		t.Errorf("FailureCode=%q, want empty_error_body (500 with empty body)", rc.FailureCode)
	}
}

// Production bug (2026-05-22): captured ErrorEvent for model_not_found
// has fail_stage="response" + latency_ms=1 — semantically wrong since
// model_not_found is rejected at the routing planner stage, well before
// any response handling. Root cause: responder.WriteError hardcoded
// stage="response" while being called from dispatch.handlePlannerError
// (routing-stage rejections), responder upstream-error paths (response
// stage), and dispatch panic recovery (panic stage). Fix: WriteError
// takes a `stage` parameter and the caller supplies its actual stage.
func TestResponderWriteError_UsesPassedStage(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	rc := &model.RequestContext{
		RequestID: "req-stage-test",
		StartTime: time.Now(),
	}
	apiErr := model.ErrModelNotFound.WithRequestID("req-stage-test")

	rr := httptest.NewRecorder()
	responder.WriteError(rr, rc, apiErr, "routing")

	if rc.FailureStage != "routing" {
		t.Errorf("FailureStage=%q, want routing (caller's stage must propagate)", rc.FailureStage)
	}
	if rc.FailureCode != "model_not_found" {
		t.Errorf("FailureCode=%q, want model_not_found", rc.FailureCode)
	}
	if rc.FailureType != "invalid_request_error" {
		t.Errorf("FailureType=%q, want invalid_request_error", rc.FailureType)
	}
	if rc.StatusCode != http.StatusBadRequest {
		t.Errorf("StatusCode=%d, want 400", rc.StatusCode)
	}
}

// Empty stage falls back to "response" so legacy / unit-test callers that
// don't know their stage still get a sensible default. This preserves
// the original implicit behaviour.
func TestResponderWriteError_EmptyStageDefaultsToResponse(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	rc := &model.RequestContext{
		RequestID: "req-empty-stage",
		StartTime: time.Now(),
	}
	apiErr := &model.APIError{
		HTTPStatus: http.StatusInternalServerError,
		Type:       "server_error",
		Code:       "internal_error",
		Message:    "oops",
	}

	rr := httptest.NewRecorder()
	responder.WriteError(rr, rc, apiErr, "")

	if rc.FailureStage != "response" {
		t.Errorf("FailureStage=%q, want response (empty-stage fallback)", rc.FailureStage)
	}
}

// Different stages survive end-to-end through MarkFailure → rc.FailureStage.
func TestResponderWriteError_VariousStages(t *testing.T) {
	cases := []struct {
		name  string
		stage string
	}{
		{"routing stage", "routing"},
		{"auth stage", "auth"},
		{"dispatch stage", "dispatch"},
		{"upstream stage", "upstream"},
		{"providerctl stage", "providerctl"},
		{"panic stage", "panic"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			responder := newResponderForTest(t, NewOpenAIFormatter())
			rc := &model.RequestContext{RequestID: "req-" + tc.stage, StartTime: time.Now()}
			apiErr := &model.APIError{HTTPStatus: 500, Code: "x", Message: "y"}

			rr := httptest.NewRecorder()
			responder.WriteError(rr, rc, apiErr, tc.stage)

			if rc.FailureStage != tc.stage {
				t.Errorf("FailureStage=%q, want %q", rc.FailureStage, tc.stage)
			}
		})
	}
}

// Production bug (2026-05-22): Zhipu glm-5/5.1/5-turbo + claude-opus-4-6 via
// 第三方代理 — 非流式响应返 Content-Type=text/event-stream + 裸 JSON body.
// 客户端按 SSE 严格解析会挂. 根因:responder.go 三处 (fast_path / passthrough_
// count_tokens / 最终 passthrough) 都把上游 Content-Type 透传给客户端,而上游 /
// 代理可能错误标 text/event-stream. 非流路径正确语义应永远 application/json,
// 跟 result.Streamed=true 早返的 SSE 路径相互独立(SSE 由 sse_transport.go 自己
// 设 Content-Type).
//
// 修法:三处非流 path 都 hardcode application/json,不再 copy upstream.

// Fast path 路径:同协议 2xx 直接 forward 上游 body, 但 Content-Type 永远写成
// application/json — 即使上游错误标 text/event-stream.
func TestResponderWriteResult_FastPath_AlwaysApplicationJSONContentType(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	responder.SetResponseFastPath(true)
	rc := &model.RequestContext{
		RequestID:                "req-fastpath-ct",
		ProviderID:               "openai",
		ExecutedOutboundProtocol: "openai",
		InboundProtocol:          "openai",
		ResponseContract:         model.ResponseContractChatCompletions,
		StartTime:                time.Now(),
	}
	// Body already carries prompt_tokens_details / completion_tokens_details
	// so the contract patch is a no-op (Fields=[]) and ResponseTransformMode
	// stays "fast_path". Without these fields the patch fires and the mode
	// becomes "contract_patch" — also a valid path, but this test is about
	// the Content-Type normalization, so we keep it on the no-patch branch.
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		// 模拟上游错误标 SSE Content-Type
		Headers: map[string]string{"Content-Type": "text/event-stream"},
		Body:    []byte(`{"id":"c1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rc.ResponseTransformMode != "fast_path" {
		t.Fatalf("expected fast_path, got %q", rc.ResponseTransformMode)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type=%q, want application/json (must not propagate upstream's text/event-stream on non-streamed response)", got)
	}
}

func TestResponderWriteResult_FastPath_OpenAICompatibleContractPatch(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	responder.SetResponseFastPath(true)
	// X-Gateway-Response-Transform-Mode is gated on ExposeUpstreamStatus, which
	// the default anonymized preset keeps OFF. Opt into the diagnostic header
	// just for this test so we can verify the new contract_patch value lands.
	responder.SetDisclosure(configsync.ResolvedDisclosure{ExposeUpstreamStatus: true})
	rc := &model.RequestContext{
		RequestID:                "req-openai-compat-patch",
		ProviderID:               "kimi",
		ExecutedApiType:          "openai",
		ExecutedOutboundProtocol: "openai",
		InboundProtocol:          "openai",
		ResponseContract:         model.ResponseContractChatCompletions,
		StartTime:                time.Now(),
	}
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       []byte(`{"id":"c1","object":"chat.completion","model":"kimi-k2.6","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2},"vendor_extra":"kept"}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rc.ResponseTransformMode != "contract_patch" {
		t.Fatalf("ResponseTransformMode=%q, want contract_patch", rc.ResponseTransformMode)
	}
	if got := rr.Header().Get("X-Gateway-Response-Transform-Mode"); got != "contract_patch" {
		t.Fatalf("transform header=%q, want contract_patch", got)
	}
	wantFields := []string{
		"usage.prompt_tokens_details",
		"usage.prompt_tokens_details.cached_tokens",
		"usage.completion_tokens_details",
		"usage.completion_tokens_details.reasoning_tokens",
	}
	if strings.Join(rc.ResponsePatchedFields, ",") != strings.Join(wantFields, ",") {
		t.Fatalf("patched fields=%v, want %v", rc.ResponsePatchedFields, wantFields)
	}

	var payload map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v\nbody=%s", err, rr.Body.String())
	}
	if payload["vendor_extra"] != "kept" {
		t.Fatalf("unknown provider field must be preserved, got %+v", payload["vendor_extra"])
	}
	usage := payload["usage"].(map[string]any)
	promptDetails := usage["prompt_tokens_details"].(map[string]any)
	if promptDetails["cached_tokens"].(float64) != 0 {
		t.Fatalf("cached_tokens=%v, want 0", promptDetails["cached_tokens"])
	}
	completionDetails := usage["completion_tokens_details"].(map[string]any)
	if completionDetails["reasoning_tokens"].(float64) != 0 {
		t.Fatalf("reasoning_tokens=%v, want 0", completionDetails["reasoning_tokens"])
	}
}

// TestResponderWriteResult_FastPath_OpenAIOfficialPatchesMissingFields locks
// the post-2026-05-25 behavior: even when ProviderID matches the literal
// "openai" string, the fast_path contract patch still fills missing
// prompt_tokens_details.cached_tokens / completion_tokens_details.reasoning_tokens
// defaults. The old "trusted first-party skip" was unsafe because providerID
// is just a catalog string — a third-party OpenAI-compat proxy or sub2api
// stub can be registered under provider_id="openai" and reply with a usage
// block that omits prompt_tokens_details, leaving SDK clients with NaN /
// missing-key crashes on usage.prompt_tokens_details.cached_tokens.
// The patch is additive-only — existing field values are never overwritten —
// so on real OpenAI upstream (which does emit the nested objects) this is a
// no-op. See 2026-05-25 缓存命中测试报告 root cause analysis.
func TestResponderWriteResult_FastPath_OpenAIOfficialPatchesMissingFields(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	responder.SetResponseFastPath(true)
	responder.SetDisclosure(configsync.ResolvedDisclosure{ExposeUpstreamStatus: true})
	rc := &model.RequestContext{
		RequestID:                "req-openai-official-patch",
		ProviderID:               "openai",
		ExecutedApiType:          "openai",
		ExecutedOutboundProtocol: "openai",
		InboundProtocol:          "openai",
		ResponseContract:         model.ResponseContractChatCompletions,
		StartTime:                time.Now(),
	}
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       []byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rc.ResponseTransformMode != "contract_patch" {
		t.Fatalf("ResponseTransformMode=%q, want contract_patch (additive defaults must run even for provider_id=openai)", rc.ResponseTransformMode)
	}
	wantFields := []string{
		"usage.prompt_tokens_details",
		"usage.prompt_tokens_details.cached_tokens",
		"usage.completion_tokens_details",
		"usage.completion_tokens_details.reasoning_tokens",
	}
	if strings.Join(rc.ResponsePatchedFields, ",") != strings.Join(wantFields, ",") {
		t.Fatalf("patched fields=%v, want %v", rc.ResponsePatchedFields, wantFields)
	}
	var payload map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	usage := payload["usage"].(map[string]any)
	promptDetails, ok := usage["prompt_tokens_details"].(map[string]any)
	if !ok {
		t.Fatalf("prompt_tokens_details missing after patch: %+v", usage)
	}
	if promptDetails["cached_tokens"].(float64) != 0 {
		t.Fatalf("cached_tokens=%v, want 0", promptDetails["cached_tokens"])
	}
	completionDetails, ok := usage["completion_tokens_details"].(map[string]any)
	if !ok {
		t.Fatalf("completion_tokens_details missing after patch: %+v", usage)
	}
	if completionDetails["reasoning_tokens"].(float64) != 0 {
		t.Fatalf("reasoning_tokens=%v, want 0", completionDetails["reasoning_tokens"])
	}
}

// TestResponderWriteResult_FastPath_OpenAIOfficialPatchNoOpWhenPresent locks
// the patch's additive-only contract: when the upstream already emits the
// nested usage detail objects, the patch must leave them untouched and not
// re-zero a real provider-supplied cached_tokens count. Even when ProviderID
// is the literal "openai", real upstream values must round-trip unmodified.
func TestResponderWriteResult_FastPath_OpenAIOfficialPatchNoOpWhenPresent(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	responder.SetResponseFastPath(true)
	rc := &model.RequestContext{
		RequestID:                "req-openai-official-noop",
		ProviderID:               "openai",
		ExecutedApiType:          "openai",
		ExecutedOutboundProtocol: "openai",
		InboundProtocol:          "openai",
		ResponseContract:         model.ResponseContractChatCompletions,
		StartTime:                time.Now(),
	}
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body: []byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"},` +
			`{"index":1}],"usage":{"prompt_tokens":1200,"completion_tokens":50,"total_tokens":1250,` +
			`"prompt_tokens_details":{"cached_tokens":900},"completion_tokens_details":{"reasoning_tokens":20}}}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	var payload map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	usage := payload["usage"].(map[string]any)
	promptDetails := usage["prompt_tokens_details"].(map[string]any)
	if promptDetails["cached_tokens"].(float64) != 900 {
		t.Fatalf("real cached_tokens=900 was overwritten, got %v", promptDetails["cached_tokens"])
	}
	completionDetails := usage["completion_tokens_details"].(map[string]any)
	if completionDetails["reasoning_tokens"].(float64) != 20 {
		t.Fatalf("real reasoning_tokens=20 was overwritten, got %v", completionDetails["reasoning_tokens"])
	}
}

// PR-CP-FIX (2026-05-26): Anthropic fast_path must NOT synthesise
// cache_creation_input_tokens / cache_read_input_tokens when upstream
// omitted them. Test previously asserted the opposite (commit edce6dc
// injected zeros under the "client SDK breaks on missing key" framing),
// but Anthropic's SDK models these fields as Optional[int]=None and
// does NOT crash on omit. Injecting 0 turned "unknown" into "known
// zero" and polluted downstream billing reconciliation.
//
// New contract: pass-through verbatim. ResponseTransformMode stays
// "fast_path" (no patch applied), ResponsePatchedFields is empty, and
// the cache_* keys must NOT appear in the response.
func TestResponderWriteResult_FastPath_AnthropicMissingCacheFields_StayOmitted(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	responder.SetResponseFastPath(true)
	rc := &model.RequestContext{
		RequestID:                "req-anthropic-no-cache",
		ProviderID:               "anthropic",
		ExecutedApiType:          "anthropic",
		ExecutedOutboundProtocol: "anthropic",
		InboundProtocol:          "anthropic",
		ResponseContract:         model.ResponseContractAnthropic,
		StartTime:                time.Now(),
	}
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2}}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rc.ResponseTransformMode != "fast_path" {
		t.Fatalf("ResponseTransformMode=%q, want fast_path (Anthropic patcher is now no-op)", rc.ResponseTransformMode)
	}
	if len(rc.ResponsePatchedFields) != 0 {
		t.Fatalf("ResponsePatchedFields must be empty (no patch applied); got %v", rc.ResponsePatchedFields)
	}
	var payload map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	usage := payload["usage"].(map[string]any)
	if _, exists := usage["cache_creation_input_tokens"]; exists {
		t.Fatalf("cache_creation_input_tokens must NOT be synthesised on Anthropic fast_path; usage=%+v", usage)
	}
	if _, exists := usage["cache_read_input_tokens"]; exists {
		t.Fatalf("cache_read_input_tokens must NOT be synthesised on Anthropic fast_path; usage=%+v", usage)
	}
}

// TestResponderWriteResult_FastPath_AnthropicOfficialPatchNoOpWhenPresent
// locks the additive-only contract on the Anthropic side: a real upstream
// cache_creation_input_tokens / cache_read_input_tokens must NOT be zeroed
// by the patch even when ProviderID is the literal "anthropic".
func TestResponderWriteResult_FastPath_AnthropicOfficialPatchNoOpWhenPresent(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	responder.SetResponseFastPath(true)
	rc := &model.RequestContext{
		RequestID:                "req-anthropic-official-noop",
		ProviderID:               "anthropic",
		ExecutedApiType:          "anthropic",
		ExecutedOutboundProtocol: "anthropic",
		InboundProtocol:          "anthropic",
		ResponseContract:         model.ResponseContractAnthropic,
		StartTime:                time.Now(),
	}
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body: []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn",` +
			`"usage":{"input_tokens":50,"output_tokens":20,"cache_creation_input_tokens":100,"cache_read_input_tokens":200}}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	var payload map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	usage := payload["usage"].(map[string]any)
	if usage["cache_creation_input_tokens"].(float64) != 100 {
		t.Fatalf("real cache_creation_input_tokens=100 was overwritten, got %v", usage["cache_creation_input_tokens"])
	}
	if usage["cache_read_input_tokens"].(float64) != 200 {
		t.Fatalf("real cache_read_input_tokens=200 was overwritten, got %v", usage["cache_read_input_tokens"])
	}
}

// PR-CP-FIX (2026-05-26): same semantic as the official-anthropic case
// above, with a sub2api-style proxy registered under a different
// provider_id but advertising anthropic api_type. The patcher applies
// to Anthropic-wire responses (selected by ApiType) regardless of
// ProviderID. The contract is the same — no synthesis.
func TestResponderWriteResult_FastPath_AnthropicCompatibleProxy_OmittedCacheStaysOmitted(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	responder.SetResponseFastPath(true)
	rc := &model.RequestContext{
		RequestID:                "req-anthropic-compat-no-cache",
		ProviderID:               "anthropic-proxy",
		ExecutedApiType:          "anthropic",
		ExecutedOutboundProtocol: "anthropic",
		InboundProtocol:          "anthropic",
		ResponseContract:         model.ResponseContractAnthropic,
		StartTime:                time.Now(),
	}
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       []byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":2}}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rc.ResponseTransformMode != "fast_path" {
		t.Fatalf("ResponseTransformMode=%q, want fast_path", rc.ResponseTransformMode)
	}
	if len(rc.ResponsePatchedFields) != 0 {
		t.Fatalf("ResponsePatchedFields must be empty; got %v", rc.ResponsePatchedFields)
	}
	var payload map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	usage := payload["usage"].(map[string]any)
	if _, exists := usage["cache_creation_input_tokens"]; exists {
		t.Fatalf("cache_creation_input_tokens must NOT be synthesised; usage=%+v", usage)
	}
	if _, exists := usage["cache_read_input_tokens"]; exists {
		t.Fatalf("cache_read_input_tokens must NOT be synthesised; usage=%+v", usage)
	}
}

func TestResponderWriteResult_FastPath_ContractPatchFailurePreservesRaw(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	responder.SetResponseFastPath(true)
	rc := &model.RequestContext{
		RequestID:                "req-openai-compat-patch-fail",
		ProviderID:               "kimi",
		ExecutedApiType:          "openai",
		ExecutedOutboundProtocol: "openai",
		InboundProtocol:          "openai",
		ResponseContract:         model.ResponseContractChatCompletions,
		StartTime:                time.Now(),
	}
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       []byte(`{"choices":[`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rc.ResponseTransformMode != "contract_patch_failed_raw_passthrough" {
		t.Fatalf("ResponseTransformMode=%q, want contract_patch_failed_raw_passthrough", rc.ResponseTransformMode)
	}
	if rr.Body.String() != string(result.Body) {
		t.Fatalf("patch failure must preserve raw body, got %q want %q", rr.Body.String(), string(result.Body))
	}
}

// The previous "TrustedOpenAINotPatched" / "TrustedAnthropicNotPatched"
// tests locked an inverted contract: they asserted that fast_path responses
// from provider_id="openai" / "anthropic" must be byte-for-byte raw and skip
// the additive contract patch. That assumption broke in the field because
// providerID is just a catalog string — sub2api proxies and claudecode-router
// stubs registered under those names returned usage blocks missing the
// nested detail objects and SDK clients crashed. The post-2026-05-25
// contract is: the patch runs unconditionally on every OpenAI / Anthropic
// wire fast_path response, and is additive-only (existing values never
// overwritten). Coverage for the additive-only invariant lives in
// TestResponderWriteResult_FastPath_OpenAIOfficialPatchNoOpWhenPresent and
// TestResponderWriteResult_FastPath_AnthropicOfficialPatchNoOpWhenPresent.

// A compatible vendor's response that already carries every contract field
// must still report response_path=fast_path — there is nothing to patch.
// "contract_patch" is reserved for runs where the patcher actually changed
// the body; otherwise downstream metrics would over-count patching activity.
func TestResponderWriteResult_FastPath_CompatiblePatchAttemptedButNoChange(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	responder.SetResponseFastPath(true)
	rc := &model.RequestContext{
		RequestID:                "req-openai-compat-noop",
		ProviderID:               "kimi",
		ExecutedApiType:          "openai",
		ExecutedOutboundProtocol: "openai",
		InboundProtocol:          "openai",
		ResponseContract:         model.ResponseContractChatCompletions,
		StartTime:                time.Now(),
	}
	// Already complete — both prompt_tokens_details.cached_tokens and
	// completion_tokens_details.reasoning_tokens present.
	rawBody := []byte(`{"id":"c1","object":"chat.completion","model":"kimi-k2.6","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}}`)
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       rawBody,
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rc.ResponseTransformMode != "fast_path" {
		t.Fatalf("ResponseTransformMode=%q, want fast_path (no-op patch must stay as fast_path, not upgrade to contract_patch)", rc.ResponseTransformMode)
	}
	if len(rc.ResponsePatchedFields) != 0 {
		t.Fatalf("no-op patch must report zero patched fields, got %v", rc.ResponsePatchedFields)
	}
}

// Passthrough 路径 (无 adapter/formatter,raw body forward):同样不能传染上游
// text/event-stream Content-Type.
func TestResponderWriteResult_Passthrough_AlwaysApplicationJSONContentType(t *testing.T) {
	// 构造一个无 adapter/formatter 的 responder 让请求走最终 passthrough 路径
	adapters := upstream.NewAdapterRegistry()
	formatters := NewFormatterRegistry()
	responder := NewResponder(adapters, formatters)
	rc := &model.RequestContext{
		RequestID:       "req-passthrough-ct",
		ProviderID:      "openai",
		InboundProtocol: "openai",
		StartTime:       time.Now(),
	}
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "text/event-stream"},
		Body:       []byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"x"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if got := rr.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type=%q, want application/json on passthrough path", got)
	}
}

// /v1/messages/count_tokens passthrough 路径也不能传染.
func TestResponderWriteResult_CountTokensPassthrough_AlwaysApplicationJSONContentType(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	rc := &model.RequestContext{
		RequestID:        "req-count-tokens-ct",
		ProviderID:       "anthropic",
		InboundProtocol:  "anthropic",
		ResponseContract: model.ResponseContractCountTokens,
		StartTime:        time.Now(),
	}
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "text/event-stream"},
		Body:       []byte(`{"input_tokens":42}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rc.ResponseTransformMode != "passthrough_count_tokens" {
		t.Fatalf("expected passthrough_count_tokens, got %q", rc.ResponseTransformMode)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type=%q, want application/json on count_tokens passthrough", got)
	}
}

// Regression:即使上游正常返 application/json,gateway 也是 application/json
// (确认 hardcode 不会破坏正常路径)
func TestResponderWriteResult_FastPath_NormalContentTypePreserved(t *testing.T) {
	responder := newResponderForTest(t, NewOpenAIFormatter())
	responder.SetResponseFastPath(true)
	rc := &model.RequestContext{
		RequestID:                "req-fastpath-normal",
		ProviderID:               "openai",
		ExecutedOutboundProtocol: "openai",
		InboundProtocol:          "openai",
		ResponseContract:         model.ResponseContractChatCompletions,
		StartTime:                time.Now(),
	}
	result := &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       []byte(`{"id":"c1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if got := rr.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type=%q, want application/json", got)
	}
}
