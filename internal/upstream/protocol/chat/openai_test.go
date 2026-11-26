package chat

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Sanity: the new OpenAI adapter must produce a request shape equivalent
// to the legacy adapter_openai.go BuildRequest output. We don't assert
// the legacy adapter's exact bytes here (that's covered in upstream's own
// tests) but we do pin the request-level invariants the legacy adapter
// also held: HTTP method, URL composition, Content-Type, auth header,
// body containing the upstream model name.
func TestOpenAI_BuildRequest_HappyPath(t *testing.T) {
	a := NewOpenAI()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.openai.com",
		UpstreamModel: "gpt-4o-2024-08-06",
		APIKey:        "sk-test",
		AuthType:      "bearer",
	}
	std := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"hello"`)},
		},
	}

	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if req.Method != "POST" {
		t.Errorf("method = %s, want POST", req.Method)
	}
	if want := "https://api.openai.com/v1/chat/completions"; req.URL.String() != want {
		t.Errorf("url = %s, want %s", req.URL.String(), want)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer sk-test" {
		t.Errorf("auth header = %q, want %q", got, "Bearer sk-test")
	}
	if got := req.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("content-type = %q, want application/json", got)
	}

	body, _ := io.ReadAll(req.Body)
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("body unmarshal: %v", err)
	}
	// UpstreamModel from the plan must take precedence over std.Model —
	// this is the rename point where gateway's logical name (gpt-4o) gets
	// translated to whatever the upstream really expects (gpt-4o-2024-08-06).
	if decoded["model"] != "gpt-4o-2024-08-06" {
		t.Errorf("body.model = %v, want gpt-4o-2024-08-06 (UpstreamModel wins)", decoded["model"])
	}
}

func TestOpenAI_BuildRequest_XAPIKeyAuth(t *testing.T) {
	a := NewOpenAI()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.openai.com",
		UpstreamModel: "gpt-4o",
		APIKey:        "sk-x",
		AuthType:      "x-api-key",
	}
	std := &model.StandardRequest{Model: "gpt-4o"}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if req.Header.Get("Authorization") != "" {
		t.Errorf("Authorization header should be empty under x-api-key auth, got %q", req.Header.Get("Authorization"))
	}
	if got := req.Header.Get("X-API-Key"); got != "sk-x" {
		t.Errorf("x-api-key = %q, want sk-x", got)
	}
}

func TestOpenAI_BuildRequest_UsesOutboundSpec(t *testing.T) {
	a := NewOpenAI()
	plan := model.AttemptPlan{
		BaseURL:       "https://proxy.example.com/root",
		UpstreamModel: "gpt-4o",
		APIKey:        "sk-x",
		AuthType:      "bearer",
		OutboundSpec: &model.OutboundSpec{
			Method:       "POST",
			PathPrefix:   "/openai/v1",
			PathTemplate: "/chat/completions",
			AuthScheme:   "x-api-key",
		},
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{Model: "gpt-4o"})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if req.Method != "POST" {
		t.Fatalf("method=%s, want POST", req.Method)
	}
	if want := "https://proxy.example.com/root/openai/v1/chat/completions"; req.URL.String() != want {
		t.Fatalf("url=%s, want %s", req.URL.String(), want)
	}
	if got := req.Header.Get("X-API-Key"); got != "sk-x" {
		t.Fatalf("X-API-Key=%q, want sk-x", got)
	}
	if got := req.Header.Get("Authorization"); got != "" {
		t.Fatalf("Authorization should be empty, got %q", got)
	}
}

func TestOpenAI_BuildRequest_NilOutboundSpecUsesLegacy(t *testing.T) {
	a := NewOpenAI()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.openai.com",
		UpstreamModel: "gpt-4o",
		APIKey:        "sk-x",
		AuthType:      "bearer",
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{Model: "gpt-4o"})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if want := "https://api.openai.com/v1/chat/completions"; req.URL.String() != want {
		t.Fatalf("url=%s, want legacy URL %s", req.URL.String(), want)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer sk-x" {
		t.Fatalf("Authorization=%q, want Bearer sk-x", got)
	}
}

func TestOpenAI_BuildRequest_OutboundSpecSlashNormalization(t *testing.T) {
	a := NewOpenAI()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.openai.com/v1/",
		UpstreamModel: "gpt-4o",
		APIKey:        "sk-x",
		AuthType:      "bearer",
		OutboundSpec: &model.OutboundSpec{
			PathPrefix:   "/v1/",
			PathTemplate: "/chat/completions",
			AuthScheme:   "bearer",
		},
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{Model: "gpt-4o"})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if want := "https://api.openai.com/v1/chat/completions"; req.URL.String() != want {
		t.Fatalf("url=%s, want normalized %s", req.URL.String(), want)
	}
}

func TestOpenAI_BuildRequest_UsesOutboundSpecQueryTemplate(t *testing.T) {
	a := NewOpenAI()
	plan := model.AttemptPlan{
		BaseURL:       "https://proxy.example/gw",
		UpstreamModel: "gpt-4o",
		APIKey:        "sk-x",
		AuthType:      "bearer",
		OutboundSpec: &model.OutboundSpec{
			PathPrefix:    "/openai",
			PathTemplate:  "/chat",
			QueryTemplate: "model={upstream_model}&trace=true",
			AuthScheme:    "bearer",
		},
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{Model: "gpt-4o"})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if want := "https://proxy.example/gw/openai/chat?model=gpt-4o&trace=true"; req.URL.String() != want {
		t.Fatalf("url=%s, want %s", req.URL.String(), want)
	}
}

// BuildRequestRaw is the same-protocol fast path: the body bytes are
// already in OpenAI shape and should be forwarded verbatim, only the
// URL/auth wrapping is the adapter's job.
func TestOpenAI_BuildRequestRaw_PassesBytesThrough(t *testing.T) {
	a := NewOpenAI()
	plan := model.AttemptPlan{
		BaseURL:  "https://api.openai.com",
		APIKey:   "sk-x",
		AuthType: "bearer",
	}
	rawBody := []byte(`{"model":"gpt-4o","messages":[]}`)
	req, err := a.BuildRequestRaw(plan, rawBody)
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	got, _ := io.ReadAll(req.Body)
	if string(got) != string(rawBody) {
		t.Errorf("body modified: got %q, want %q", got, rawBody)
	}
}

// JoinURL must dedupe overlapping path segments — relevant for base URLs
// configured with the full official endpoint string.
func TestOpenAI_BuildRequest_DedupesOverlappingBaseURL(t *testing.T) {
	a := NewOpenAI()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.openai.com/v1/chat/completions",
		UpstreamModel: "gpt-4o",
		APIKey:        "sk-x",
		AuthType:      "bearer",
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{Model: "gpt-4o"})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if want := "https://api.openai.com/v1/chat/completions"; req.URL.String() != want {
		t.Errorf("url = %s, want %s (no dup)", req.URL.String(), want)
	}
}

func TestOpenAI_ParseResponse_PromptCacheDetails(t *testing.T) {
	a := NewOpenAI()
	body := []byte(`{
		"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hi"}}],
		"usage":{
			"prompt_tokens":100,"completion_tokens":50,"total_tokens":150,
			"prompt_tokens_details":{"cached_tokens":40},
			"completion_tokens_details":{"reasoning_tokens":10,"audio_tokens":0}
		}
	}`)
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if resp.ID != "chatcmpl-1" {
		t.Errorf("id = %q", resp.ID)
	}
	if resp.Usage.PromptTokens != 100 || resp.Usage.CompletionTokens != 50 {
		t.Errorf("usage = %+v", resp.Usage)
	}
	if resp.Usage.PromptTokensDetails == nil || resp.Usage.PromptTokensDetails.CachedTokens != 40 {
		t.Errorf("prompt cache details wrong: %+v", resp.Usage.PromptTokensDetails)
	}
	if resp.Usage.CompletionTokensDetails == nil || resp.Usage.CompletionTokensDetails.ReasoningTokens != 10 {
		t.Errorf("completion details wrong: %+v", resp.Usage.CompletionTokensDetails)
	}
	if resp.Usage.ProviderUsage == nil || !resp.Usage.ProviderUsage.IsCompleteAndValid() ||
		!resp.Usage.ProviderUsage.CacheReadInputTokensReported ||
		resp.Usage.ProviderUsage.CacheReadInputTokens != 40 {
		t.Fatalf("presence-aware provider usage missing nested cache fact: %+v", resp.Usage.ProviderUsage)
	}
}

func TestOpenAI_ParseResponse_KimiTopLevelCachedTokens(t *testing.T) {
	a := NewOpenAI()
	body := []byte(`{
		"id":"chatcmpl-kimi-1","object":"chat.completion","model":"kimi-k2.6",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hi"}}],
		"usage":{
			"prompt_tokens":100,"completion_tokens":50,"total_tokens":150,
			"cached_tokens":40
		}
	}`)
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if resp.Usage.PromptTokens != 100 {
		t.Fatalf("PromptTokens=%d, want 100 (Kimi prompt_tokens already includes cache hits)", resp.Usage.PromptTokens)
	}
	if got := resp.Usage.TokenExtras["cached_tokens"]; got != 40 {
		t.Fatalf("TokenExtras[cached_tokens]=%d, want 40", got)
	}
	if resp.Usage.TotalTokens != 150 {
		t.Fatalf("TotalTokens=%d, want 150", resp.Usage.TotalTokens)
	}
	if resp.Usage.ProviderUsage == nil || !resp.Usage.ProviderUsage.IsCompleteAndValid() ||
		resp.Usage.ProviderUsage.InputTokens != 100 || resp.Usage.ProviderUsage.OutputTokens != 50 ||
		resp.Usage.ProviderUsage.CacheReadInputTokens != 40 ||
		!resp.Usage.ProviderUsage.CacheReadInputTokensReported {
		t.Fatalf("Kimi provider snapshot=%+v, want complete input/output/cache-read evidence", resp.Usage.ProviderUsage)
	}
}

func TestOpenAI_ParseResponse_ExplicitAllZeroUsageRemainsAuthoritative(t *testing.T) {
	resp, err := NewOpenAI().ParseResponse([]byte(`{
		"id":"chatcmpl-zero","object":"chat.completion","model":"gpt-4o",
		"choices":[],
		"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0,
			"prompt_tokens_details":{"cached_tokens":0}}
	}`))
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if resp.Usage.ProviderUsage == nil || !resp.Usage.ProviderUsage.IsCompleteAndValid() ||
		!resp.Usage.ProviderUsage.InputTokensReported || !resp.Usage.ProviderUsage.OutputTokensReported ||
		!resp.Usage.ProviderUsage.CacheReadInputTokensReported {
		t.Fatalf("provider snapshot=%+v, want authoritative explicit zero", resp.Usage.ProviderUsage)
	}
}

func TestOpenAI_ParseResponse_OpenAICompatVendorExtensions(t *testing.T) {
	a := NewOpenAI()
	body := []byte(`{
		"id":"chatcmpl-minimax","object":"chat.completion","model":"MiniMax-M3",
		"choices":[{
			"index":0,
			"message":{
				"role":"assistant",
				"content":"hi",
				"reasoning_content":"thinking",
				"reasoning_details":[{"type":"text","text":"thinking"}]
			}
		}],
		"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3},
		"input_sensitive":false,
		"input_sensitive_type":0,
		"output_sensitive":true,
		"output_sensitive_type":5,
		"base_resp":{"status_code":0,"status_msg":""}
	}`)
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	msg := resp.Choices[0].Message
	if string(msg.ReasoningDetails) != `[{"type":"text","text":"thinking"}]` {
		t.Fatalf("reasoning_details not preserved: %s", msg.ReasoningDetails)
	}
	extras := resp.Usage.VendorExtras
	if extras["input_sensitive"] != "false" || extras["output_sensitive"] != "true" {
		t.Fatalf("sensitive flags not preserved: %+v", extras)
	}
	if extras["output_sensitive_type"] != "5" || !strings.Contains(extras["base_resp"], `"status_code":0`) {
		t.Fatalf("MiniMax response extras not preserved: %+v", extras)
	}
}

func TestOpenAI_ParseSSEEvent_SingleChoice(t *testing.T) {
	a := NewOpenAI()
	line := []byte(`data: {"id":"c1","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":""}]}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatalf("ParseSSEEvent: %v", err)
	}
	if ev == nil {
		t.Fatal("ev = nil")
	}
	if ev.TextDelta != "hi" {
		t.Errorf("text delta = %q, want hi", ev.TextDelta)
	}
	if ev.Model != "gpt-4o" || ev.ID != "c1" {
		t.Errorf("ev metadata wrong: id=%q model=%q", ev.ID, ev.Model)
	}
}

func TestOpenAI_ParseSSEEvent_DoneSentinel(t *testing.T) {
	a := NewOpenAI()
	ev, err := a.ParseSSEEvent([]byte("data: [DONE]"))
	if err != nil {
		t.Fatalf("ParseSSEEvent: %v", err)
	}
	if ev == nil || !ev.Done {
		t.Errorf("ev = %+v, want Done=true", ev)
	}
}

// ParseSSEEvents fan-out: a single chunk with two choices must produce
// two events (covers n>1 / parallel tool calls). Usage must attach to the
// first event only so SSEState's usage accumulator doesn't double-count.
func TestOpenAI_ParseSSEEvents_FansOutMultiChoice(t *testing.T) {
	a := NewOpenAI()
	line := []byte(`data: {"id":"c1","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"content":"A"}},{"index":1,"delta":{"content":"B"}}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`)
	events, err := a.ParseSSEEvents(line)
	if err != nil {
		t.Fatalf("ParseSSEEvents: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2", len(events))
	}
	if events[0].TextDelta != "A" || events[1].TextDelta != "B" {
		t.Errorf("deltas = %q / %q", events[0].TextDelta, events[1].TextDelta)
	}
	if events[0].Usage == nil {
		t.Error("first event must carry usage")
	}
	if events[1].Usage != nil {
		t.Error("second event must NOT carry usage (would double-count)")
	}
}

func TestOpenAI_ParseSSEEvents_UsageOnlyTailFrame(t *testing.T) {
	a := NewOpenAI()
	line := []byte(`data: {"id":"c1","object":"chat.completion.chunk","model":"gpt-4o","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)
	events, err := a.ParseSSEEvents(line)
	if err != nil {
		t.Fatalf("ParseSSEEvents: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1 usage-only", len(events))
	}
	if events[0].Usage == nil || events[0].Usage.TotalTokens != 30 {
		t.Errorf("usage-only frame missing usage: %+v", events[0])
	}
	if events[0].TextDelta != "" {
		t.Errorf("usage-only frame must not carry delta, got %q", events[0].TextDelta)
	}
}

func TestOpenAI_ParseSSEEvents_NonDataLine(t *testing.T) {
	a := NewOpenAI()
	events, err := a.ParseSSEEvents([]byte("event: ping"))
	if err != nil {
		t.Fatalf("ParseSSEEvents: %v", err)
	}
	if events != nil {
		t.Errorf("non-data line should produce nil, got %+v", events)
	}
}

// P0 #86 (2026-05-21): OpenAI Predicted Outputs (accepted/rejected
// prediction tokens) + service_tier + system_fingerprint must surface
// on StandardUsage.TokenExtras / VendorExtras.
func TestOpenAI_ParseResponse_PushesP0VendorExtras(t *testing.T) {
	body := []byte(`{
		"id": "chatcmpl-p0",
		"object": "chat.completion",
		"model": "gpt-o3-2026",
		"system_fingerprint": "fp_abc123",
		"service_tier": "priority",
		"choices": [{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],
		"usage": {
			"prompt_tokens": 100,
			"completion_tokens": 50,
			"total_tokens": 150,
			"completion_tokens_details": {
				"reasoning_tokens": 20,
				"accepted_prediction_tokens": 8,
				"rejected_prediction_tokens": 3
			}
		}
	}`)
	a := NewOpenAI()
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if got := resp.Usage.TokenExtras["openai_accepted_prediction_tokens"]; got != 8 {
		t.Errorf("TokenExtras[openai_accepted_prediction_tokens]=%d, want 8", got)
	}
	if got := resp.Usage.TokenExtras["openai_rejected_prediction_tokens"]; got != 3 {
		t.Errorf("TokenExtras[openai_rejected_prediction_tokens]=%d, want 3", got)
	}
	if got := resp.Usage.VendorExtras["service_tier"]; got != "priority" {
		t.Errorf("VendorExtras[service_tier]=%q, want priority", got)
	}
	if got := resp.Usage.VendorExtras["system_fingerprint"]; got != "fp_abc123" {
		t.Errorf("VendorExtras[system_fingerprint]=%q, want fp_abc123", got)
	}
}

// 2026-05-26 wire-shape conformance: SystemFingerprint / ServiceTier are
// now first-class on StandardResponse (in addition to the VendorExtras
// telemetry line). Cross-checks that ParseResponse lifts both values into
// the typed fields so the OpenAI formatter can surface them on the wire
// body without indirecting through VendorExtras.
func TestOpenAI_ParseResponse_LiftsSystemFingerprintToFirstClass(t *testing.T) {
	body := []byte(`{
		"id": "chatcmpl-fp",
		"object": "chat.completion",
		"model": "gpt-5.4",
		"system_fingerprint": "fp_xyz789",
		"choices": [{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
		"usage": {"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}
	}`)
	resp, err := NewOpenAI().ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if resp.SystemFingerprint == nil {
		t.Fatalf("SystemFingerprint must be set as first-class field; raw body has system_fingerprint=fp_xyz789")
	}
	if *resp.SystemFingerprint != "fp_xyz789" {
		t.Errorf("SystemFingerprint=%q, want fp_xyz789", *resp.SystemFingerprint)
	}
	// VendorExtras backward-compat line still populated (billing reads it).
	if got := resp.Usage.VendorExtras["system_fingerprint"]; got != "fp_xyz789" {
		t.Errorf("VendorExtras[system_fingerprint]=%q must still be set for billing; got %q", got, "fp_xyz789")
	}
}

func TestOpenAI_ParseResponse_LiftsServiceTierToFirstClass(t *testing.T) {
	body := []byte(`{
		"id": "chatcmpl-tier",
		"object": "chat.completion",
		"model": "gpt-5.4",
		"service_tier": "priority",
		"choices": [{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
		"usage": {"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}
	}`)
	resp, err := NewOpenAI().ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if resp.ServiceTier == nil {
		t.Fatalf("ServiceTier must be set as first-class field; raw body has service_tier=priority")
	}
	if *resp.ServiceTier != "priority" {
		t.Errorf("ServiceTier=%q, want priority", *resp.ServiceTier)
	}
}

func TestOpenAI_ParseResponse_NilFirstClassWhenUpstreamOmitted(t *testing.T) {
	// Upstream returned no system_fingerprint / service_tier (common: many
	// OpenAI-compatible relays do not echo them back). First-class fields
	// must stay nil so the formatter emits null on the client wire body.
	body := []byte(`{
		"id": "chatcmpl-nofp",
		"object": "chat.completion",
		"model": "gpt-4o-mini",
		"choices": [{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
		"usage": {"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}
	}`)
	resp, err := NewOpenAI().ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if resp.SystemFingerprint != nil {
		t.Errorf("SystemFingerprint=%v, want nil when upstream omitted", *resp.SystemFingerprint)
	}
	if resp.ServiceTier != nil {
		t.Errorf("ServiceTier=%v, want nil when upstream omitted", *resp.ServiceTier)
	}
}

func TestOpenAI_ParseResponse_PreservesRefusalText(t *testing.T) {
	// GPT-5+ emits `refusal: "..."` when the assistant refused. Adapter
	// must surface that string on StandardMessage.Refusal so the formatter
	// can write it back on the client wire body. Earlier the Refusal
	// field did not exist on StandardMessage; json.Unmarshal silently
	// dropped the upstream value.
	body := []byte(`{
		"id": "chatcmpl-ref",
		"object": "chat.completion",
		"model": "gpt-5.4",
		"choices": [{
			"index": 0,
			"message": {
				"role": "assistant",
				"content": null,
				"refusal": "I'm sorry, I cannot help with that."
			},
			"finish_reason": "stop"
		}],
		"usage": {"prompt_tokens":10,"completion_tokens":15,"total_tokens":25}
	}`)
	resp, err := NewOpenAI().ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if len(resp.Choices) == 0 {
		t.Fatalf("no choices parsed")
	}
	got := string(resp.Choices[0].Message.Refusal)
	want := `"I'm sorry, I cannot help with that."`
	if got != want {
		t.Errorf("Refusal raw JSON = %s, want %s", got, want)
	}
}

func TestOpenAI_ParseResponse_RefusalNilWhenUpstreamOmitted(t *testing.T) {
	// Plain text response, no refusal field on upstream — gateway must
	// not synthesise a refusal value. The formatter补 null at format
	// time so the wire emits `"refusal": null`.
	body := []byte(`{
		"id": "chatcmpl-noref",
		"object": "chat.completion",
		"model": "gpt-4o",
		"choices": [{
			"index": 0,
			"message": {"role":"assistant","content":"hi"},
			"finish_reason": "stop"
		}],
		"usage": {"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}
	}`)
	resp, err := NewOpenAI().ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if len(resp.Choices) == 0 {
		t.Fatalf("no choices parsed")
	}
	if resp.Choices[0].Message.Refusal != nil {
		t.Errorf("Refusal=%s, want nil when upstream omitted", resp.Choices[0].Message.Refusal)
	}
}
