package chat

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestAnthropic_BuildRequest_HappyPath(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.anthropic.com",
		UpstreamModel: "claude-3-5-sonnet-20241022",
		APIKey:        "sk-ant-x",
		AuthType:      "x-api-key",
	}
	std := &model.StandardRequest{
		Model:     "claude-3-5-sonnet",
		MaxTokens: 1024,
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if req.Method != "POST" {
		t.Errorf("method = %s", req.Method)
	}
	if want := "https://api.anthropic.com/v1/messages"; req.URL.String() != want {
		t.Errorf("url = %s, want %s", req.URL.String(), want)
	}
	if got := req.Header.Get("x-api-key"); got != "sk-ant-x" {
		t.Errorf("x-api-key = %q", got)
	}
	if got := req.Header.Get("anthropic-version"); got != "2023-06-01" {
		t.Errorf("anthropic-version default = %q, want 2023-06-01", got)
	}
	if got := req.Header.Get("anthropic-beta"); got != "" {
		t.Errorf("beta header should be empty by default, got %q", got)
	}
}

// task #98: anthropic-beta must only land in the request when the plan
// asks for it. The header being sticky/unconditional would mean every
// request advertises beta features regardless of whether the model
// supports them — Anthropic accepts but downgrades, and we'd lose the
// telemetry signal of "real beta traffic vs. fallthrough".
func TestAnthropic_BuildRequest_AnthropicBetaFromPlan(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.anthropic.com",
		UpstreamModel: "claude-3-5-sonnet",
		APIKey:        "sk-x",
		AuthType:      "x-api-key",
		AnthropicBeta: "prompt-caching-2024-07-31,extended-cache-ttl-2025-04-11",
		APIVersion:    "2024-10-22",
	}
	std := &model.StandardRequest{Model: "claude-3-5-sonnet", MaxTokens: 1}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if got, want := req.Header.Get("anthropic-version"), "2024-10-22"; got != want {
		t.Errorf("anthropic-version = %q, want %q", got, want)
	}
	if got, want := req.Header.Get("anthropic-beta"), "prompt-caching-2024-07-31,extended-cache-ttl-2025-04-11"; got != want {
		t.Errorf("anthropic-beta = %q, want %q", got, want)
	}
}

func TestAnthropic_BuildRequest_UsesOutboundSpec(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:       "https://proxy.example.com/root",
		UpstreamModel: "claude-3-5-sonnet",
		APIKey:        "sk-x",
		AuthType:      "x-api-key",
		APIVersion:    "2024-10-22",
		AnthropicBeta: "prompt-caching-2024-07-31",
		OutboundSpec: &model.OutboundSpec{
			Method:       "POST",
			PathPrefix:   "/anthropic/v1",
			PathTemplate: "/messages",
			AuthScheme:   "x-api-key",
		},
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{Model: "claude-3-5-sonnet", MaxTokens: 1})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if req.Method != "POST" {
		t.Fatalf("method=%s, want POST", req.Method)
	}
	if want := "https://proxy.example.com/root/anthropic/v1/messages"; req.URL.String() != want {
		t.Fatalf("url=%s, want %s", req.URL.String(), want)
	}
	if got := req.Header.Get("x-api-key"); got != "sk-x" {
		t.Fatalf("x-api-key=%q, want sk-x", got)
	}
	if got := req.Header.Get("anthropic-version"); got != "2024-10-22" {
		t.Fatalf("anthropic-version=%q, want 2024-10-22", got)
	}
	if got := req.Header.Get("anthropic-beta"); got != "prompt-caching-2024-07-31" {
		t.Fatalf("anthropic-beta=%q, want prompt-caching-2024-07-31", got)
	}
}

func TestAnthropic_BuildRequest_NilOutboundSpecUsesLegacy(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.anthropic.com",
		UpstreamModel: "claude-3-5-sonnet",
		APIKey:        "sk-x",
		AuthType:      "x-api-key",
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{Model: "claude-3-5-sonnet", MaxTokens: 1})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if want := "https://api.anthropic.com/v1/messages"; req.URL.String() != want {
		t.Fatalf("url=%s, want legacy URL %s", req.URL.String(), want)
	}
}

func TestAnthropic_BuildRequestRaw_DedicatedZhipuPathPrefixKeepsV1(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:       "https://open.bigmodel.cn",
		UpstreamModel: "glm-4.7",
		APIKey:        "zhipu-key",
		AuthType:      "x-api-key",
		OutboundSpec: &model.OutboundSpec{
			Method:       "POST",
			PathPrefix:   "/api/anthropic/v1",
			PathTemplate: "/messages",
			AuthScheme:   "x-api-key",
		},
	}

	req, err := a.BuildRequestRaw(plan, []byte(`{"model":"glm-4.7","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	if want := "https://open.bigmodel.cn/api/anthropic/v1/messages"; req.URL.String() != want {
		t.Fatalf("url=%s, want dedicated URL %s", req.URL.String(), want)
	}
}

func TestAnthropic_BuildRequestRaw_DedicatedZhipuPathPrefixWithoutV1AddsProtocolVersion(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:       "https://open.bigmodel.cn",
		UpstreamModel: "glm-4.7",
		APIKey:        "zhipu-key",
		AuthType:      "x-api-key",
		OutboundSpec: &model.OutboundSpec{
			Method:       "POST",
			PathPrefix:   "/api/anthropic",
			PathTemplate: "/messages",
			AuthScheme:   "x-api-key",
		},
	}

	req, err := a.BuildRequestRaw(plan, []byte(`{"model":"glm-4.7","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	if want := "https://open.bigmodel.cn/api/anthropic/v1/messages"; req.URL.String() != want {
		t.Fatalf("url=%s, want dedicated URL %s", req.URL.String(), want)
	}
}

func TestAnthropic_BuildRequestRaw_StandardDefaultPathPrefixKeepsV1Messages(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.anthropic.com",
		UpstreamModel: "claude-3-5-sonnet",
		APIKey:        "sk-x",
		AuthType:      "x-api-key",
	}

	req, err := a.BuildRequestRaw(plan, []byte(`{"model":"claude-3-5-sonnet","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	if want := "https://api.anthropic.com/v1/messages"; req.URL.String() != want {
		t.Fatalf("url=%s, want standard URL %s", req.URL.String(), want)
	}
}

func TestAnthropic_BuildRequest_OutboundSpecEmptyPathPrefixUsesV1(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.anthropic.com",
		UpstreamModel: "claude-3-5-sonnet",
		APIKey:        "sk-x",
		AuthType:      "x-api-key",
		OutboundSpec: &model.OutboundSpec{
			PathTemplate: "/messages",
			AuthScheme:   "x-api-key",
		},
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{Model: "claude-3-5-sonnet", MaxTokens: 1})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if want := "https://api.anthropic.com/v1/messages"; req.URL.String() != want {
		t.Fatalf("url=%s, want OutboundSpec empty PathPrefix fallback URL %s", req.URL.String(), want)
	}
}

func TestAnthropic_BuildRequest_OutboundSpecEmptyPathPrefixAndTemplateUsesV1Messages(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.anthropic.com",
		UpstreamModel: "claude-3-5-sonnet",
		APIKey:        "sk-x",
		AuthType:      "x-api-key",
		OutboundSpec:  &model.OutboundSpec{},
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{Model: "claude-3-5-sonnet", MaxTokens: 1})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if want := "https://api.anthropic.com/v1/messages"; req.URL.String() != want {
		t.Fatalf("url=%s, want OutboundSpec empty prefix/template fallback URL %s", req.URL.String(), want)
	}
}

func TestAnthropic_BuildRequest_OutboundSpecSlashNormalization(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.anthropic.com/v1/",
		UpstreamModel: "claude-3-5-sonnet",
		APIKey:        "sk-x",
		AuthType:      "x-api-key",
		OutboundSpec: &model.OutboundSpec{
			PathPrefix:   "/v1/",
			PathTemplate: "/messages",
		},
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{Model: "claude-3-5-sonnet", MaxTokens: 1})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if want := "https://api.anthropic.com/v1/messages"; req.URL.String() != want {
		t.Fatalf("url=%s, want normalized %s", req.URL.String(), want)
	}
}

// ---- BUG-5: client anthropic-beta header passthrough + merge ----
// 现状(probe-040 仅 platform-forced):adapter 只从 plan.AnthropicBeta 写
// header — 客户端 SDK(anthropic-python prompt-caching helper)发的
// anthropic-beta 完全被吞。BUG-5 修复:union plan.ClientAnthropicBeta
// (decoder 从 inbound header 读) 与 plan.AnthropicBeta(平台 forced)。
// 客户端不能"覆盖"平台 forced(union 不删除),只能"加"自己的 beta。

func TestAnthropic_BuildRequest_ClientBetaOnly_Forwarded(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:             "https://api.anthropic.com",
		UpstreamModel:       "claude-3-5-sonnet",
		APIKey:              "sk-x",
		AuthType:            "x-api-key",
		ClientAnthropicBeta: "prompt-caching-2024-07-31",
	}
	std := &model.StandardRequest{Model: "claude-3-5-sonnet", MaxTokens: 1}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if got, want := req.Header.Get("anthropic-beta"), "prompt-caching-2024-07-31"; got != want {
		t.Errorf("anthropic-beta = %q, want %q", got, want)
	}
}

func TestAnthropic_BuildRequest_ClientAndPlatformBeta_Merged(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:             "https://api.anthropic.com",
		UpstreamModel:       "claude-3-5-sonnet",
		APIKey:              "sk-x",
		AuthType:            "x-api-key",
		AnthropicBeta:       "extended-cache-ttl-2025-04-11", // platform-forced
		ClientAnthropicBeta: "prompt-caching-2024-07-31",     // client requested
	}
	std := &model.StandardRequest{Model: "claude-3-5-sonnet", MaxTokens: 1}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	got := req.Header.Get("anthropic-beta")
	// Union — both betas must be present. Order: platform-forced first
	// (deterministic for caching), client appended.
	if !strings.Contains(got, "extended-cache-ttl-2025-04-11") {
		t.Errorf("expected platform beta in header, got %q", got)
	}
	if !strings.Contains(got, "prompt-caching-2024-07-31") {
		t.Errorf("expected client beta in header, got %q", got)
	}
}

func TestAnthropic_BuildRequest_DuplicateBeta_Deduped(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:             "https://api.anthropic.com",
		UpstreamModel:       "claude-3-5-sonnet",
		APIKey:              "sk-x",
		AuthType:            "x-api-key",
		AnthropicBeta:       "prompt-caching-2024-07-31,extended-cache-ttl-2025-04-11",
		ClientAnthropicBeta: "prompt-caching-2024-07-31", // dup with platform
	}
	std := &model.StandardRequest{Model: "claude-3-5-sonnet", MaxTokens: 1}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	got := req.Header.Get("anthropic-beta")
	// Each beta must appear exactly once (no double-include).
	if strings.Count(got, "prompt-caching-2024-07-31") != 1 {
		t.Errorf("duplicate prompt-caching-2024-07-31 in header: %q", got)
	}
	if strings.Count(got, "extended-cache-ttl-2025-04-11") != 1 {
		t.Errorf("duplicate extended-cache-ttl-2025-04-11 in header: %q", got)
	}
}

func TestAnthropic_BuildRequest_ClientBetaWhitespace_Cleaned(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:             "https://api.anthropic.com",
		UpstreamModel:       "claude-3-5-sonnet",
		APIKey:              "sk-x",
		AuthType:            "x-api-key",
		ClientAnthropicBeta: " prompt-caching-2024-07-31 , , extended-cache-ttl-2025-04-11 ",
	}
	std := &model.StandardRequest{Model: "claude-3-5-sonnet", MaxTokens: 1}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	got := req.Header.Get("anthropic-beta")
	// No leading/trailing whitespace, no empty entries.
	if strings.Contains(got, " ,") || strings.Contains(got, ", ") {
		t.Errorf("entries not trimmed: %q", got)
	}
	if strings.Contains(got, ",,") {
		t.Errorf("empty entries leaked through: %q", got)
	}
}

func TestAnthropic_BuildRequest_NoBetas_NoHeader(t *testing.T) {
	a := NewAnthropic()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.anthropic.com",
		UpstreamModel: "claude-3-5-sonnet",
		APIKey:        "sk-x",
		AuthType:      "x-api-key",
	}
	std := &model.StandardRequest{Model: "claude-3-5-sonnet", MaxTokens: 1}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if got := req.Header.Get("anthropic-beta"); got != "" {
		t.Errorf("expected no anthropic-beta header, got %q", got)
	}
}

// task #102: PromptTokens = input + cache_creation + cache_read; the
// split lives in dedicated CacheHit/CacheWrite fields. Downstream pricing
// applies the per-tier multipliers from those fields, not from
// PromptTokens, so the latter being the SUM doesn't double-bill.
func TestAnthropic_ParseResponse_CacheTokenAccounting(t *testing.T) {
	a := NewAnthropic()
	body := []byte(`{
		"id":"msg_01","type":"message","model":"claude-3-5-sonnet","role":"assistant",
		"content":[{"type":"text","text":"hi"}],
		"stop_reason":"end_turn",
		"usage":{"input_tokens":50,"output_tokens":20,"cache_creation_input_tokens":100,"cache_read_input_tokens":200}
	}`)
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if resp.Usage.PromptTokens != 350 { // 50 + 100 + 200
		t.Errorf("PromptTokens = %d, want 350 (sum of fresh + cache_creation + cache_read)", resp.Usage.PromptTokens)
	}
	if resp.Usage.CacheHitTokens != 200 {
		t.Errorf("CacheHitTokens = %d, want 200", resp.Usage.CacheHitTokens)
	}
	if resp.Usage.CacheWriteTokens != 100 {
		t.Errorf("CacheWriteTokens = %d, want 100", resp.Usage.CacheWriteTokens)
	}
	if resp.Usage.OutputTokens != 20 {
		t.Errorf("OutputTokens = %d, want 20", resp.Usage.OutputTokens)
	}
}

func TestAnthropic_ParseResponse_PreservesNativeThinkingBlocks(t *testing.T) {
	a := NewAnthropic()
	body := []byte(`{
		"id":"msg_01","type":"message","model":"claude-3-7-sonnet","role":"assistant",
		"content":[
			{"type":"thinking","thinking":"private reasoning","signature":"sig-1"},
			{"type":"redacted_thinking","data":"encrypted"},
			{"type":"text","text":"answer"}
		],
		"stop_reason":"end_turn",
		"usage":{"input_tokens":10,"output_tokens":5}
	}`)
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if len(resp.Choices) != 1 {
		t.Fatalf("choices len=%d, want 1", len(resp.Choices))
	}
	blocks := resp.Choices[0].Message.AnthropicContentBlocks
	if len(blocks) != 3 {
		t.Fatalf("native blocks len=%d, want 3: %+v", len(blocks), blocks)
	}
	if blocks[0].Type != "thinking" || blocks[0].Thinking != "private reasoning" || blocks[0].Signature != "sig-1" {
		t.Fatalf("thinking block not preserved: %+v", blocks[0])
	}
	if blocks[1].Type != "redacted_thinking" || blocks[1].Data != "encrypted" {
		t.Fatalf("redacted block not preserved: %+v", blocks[1])
	}
}

func TestAnthropic_ParseResponse_StopReasonMapping(t *testing.T) {
	a := NewAnthropic()
	// M-62 (2026-05-23): map every Anthropic-canonical stop_reason to an
	// OpenAI-canonical finish_reason so cross-protocol clients (OpenAI
	// SDKs) see only spec values {stop, length, tool_calls,
	// content_filter, function_call}. Pre-fix, refusal / stop_sequence /
	// pause_turn leaked verbatim and broke SDK switch-on-finish_reason
	// paths.
	cases := []struct {
		in   string
		want string
	}{
		{"end_turn", "stop"},
		{"max_tokens", "length"},
		{"tool_use", "tool_calls"},
		// stop_sequence (custom stop string hit): semantically "stop" — the
		// completion ended cleanly at a caller-provided boundary.
		{"stop_sequence", "stop"},
		// refusal (Claude 3.5+ safety refusal): OpenAI canonical for
		// safety-mediated completion-end is content_filter.
		{"refusal", "content_filter"},
		// pause_turn (server-tool long-running pause): treat as natural
		// stopping point — the turn isn't done yet but THIS message is.
		{"pause_turn", "stop"},
		// Unknown future values stay passthrough as a forward-compat
		// safety net (so a brand-new Anthropic reason doesn't get
		// mis-classified by a stale mapping).
		{"weird_unknown", "weird_unknown"},
	}
	for _, tc := range cases {
		body, _ := json.Marshal(map[string]any{
			"id": "m", "type": "message", "model": "x", "role": "assistant",
			"content":     []map[string]string{{"type": "text", "text": "."}},
			"stop_reason": tc.in,
			"usage":       map[string]int{"input_tokens": 1, "output_tokens": 1},
		})
		resp, err := a.ParseResponse(body)
		if err != nil {
			t.Fatalf("ParseResponse %q: %v", tc.in, err)
		}
		if resp.Choices[0].FinishReason != tc.want {
			t.Errorf("stop_reason %q → finish_reason %q, want %q",
				tc.in, resp.Choices[0].FinishReason, tc.want)
		}
	}
}

// SSE event-type dispatch — sample each branch we actually emit at the
// gateway layer. Anthropic's frame schema is documented at
// https://docs.anthropic.com/en/api/messages-streaming
func TestAnthropic_ParseSSEEvent_MessageStart(t *testing.T) {
	a := NewAnthropic()
	line := []byte(`data: {"type":"message_start","message":{"id":"m1","model":"claude","role":"assistant","usage":{"input_tokens":10,"output_tokens":0}}}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ev == nil || ev.NativeEventType != "message_start" {
		t.Fatalf("got %+v", ev)
	}
	if ev.ID != "m1" || ev.Model != "claude" || ev.Role != "assistant" {
		t.Errorf("metadata wrong: %+v", ev)
	}
	if ev.Usage == nil || ev.Usage.InputTokens != 10 {
		t.Errorf("usage = %+v", ev.Usage)
	}
}

func TestAnthropic_ParseSSEEvent_TextDelta(t *testing.T) {
	a := NewAnthropic()
	line := []byte(`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hi"}}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ev == nil || ev.TextDelta != "Hi" || ev.OutputIndex != 0 {
		t.Errorf("got %+v", ev)
	}
	if ev.NativeEventType != "content_block_delta" || ev.ContentBlockType != "text" {
		t.Errorf("native marker missing: %+v", ev)
	}
}

func TestAnthropic_ParseSSEEvent_ToolUseStart(t *testing.T) {
	a := NewAnthropic()
	line := []byte(`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{}}}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ev == nil || ev.ContentBlockType != "tool_use" {
		t.Fatalf("got %+v", ev)
	}
	if len(ev.ToolCallDeltas) != 1 {
		t.Fatalf("tool deltas = %d", len(ev.ToolCallDeltas))
	}
	if ev.ToolCallDeltas[0].ID != "toolu_1" || ev.ToolCallDeltas[0].Function.Name != "get_weather" {
		t.Errorf("tool delta = %+v", ev.ToolCallDeltas[0])
	}
}

// M-63 (2026-05-23): signature_delta carries Anthropic's cryptographic
// signature over the preceding thinking block. Anthropic REQUIRES this
// be echoed back unmodified on the next turn's request; missing
// signature → upstream rejects with 400. Pre-fix, content_block_delta
// with delta.type="signature_delta" fell through the ParseSSEEvent
// switch and returned (nil, nil) — silently lost across the
// parse→format roundtrip even for same-protocol Anthropic→Anthropic
// streams (since SSETransformWriter always wraps the inner writer).
func TestAnthropic_ParseSSEEvent_SignatureDeltaPreserved(t *testing.T) {
	a := NewAnthropic()
	line := []byte(`data: {"type":"content_block_delta","index":1,"delta":{"type":"signature_delta","signature":"abc123signature=="}}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ev == nil {
		t.Fatal("signature_delta dropped (returned nil event)")
	}
	if ev.SignatureDelta != "abc123signature==" {
		t.Errorf("SignatureDelta = %q, want abc123signature==", ev.SignatureDelta)
	}
	if ev.ContentBlockType != "thinking" {
		t.Errorf("ContentBlockType = %q, want thinking", ev.ContentBlockType)
	}
	if ev.OutputIndex != 1 {
		t.Errorf("OutputIndex = %d, want 1", ev.OutputIndex)
	}
}

// task #99: redacted_thinking must survive end-to-end so the next turn
// can echo it back — Anthropic refuses to continue thinking chains
// without the original blob.
func TestAnthropic_ParseSSEEvent_RedactedThinkingPreserved(t *testing.T) {
	a := NewAnthropic()
	line := []byte(`data: {"type":"content_block_start","index":2,"content_block":{"type":"redacted_thinking","data":"OPAQUEBLOBBLABLA"}}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ev == nil || ev.RedactedThinkingData != "OPAQUEBLOBBLABLA" {
		t.Errorf("got %+v", ev)
	}
}

func TestAnthropic_ParseSSEEvent_MessageDeltaStopAndUsage(t *testing.T) {
	a := NewAnthropic()
	line := []byte(`data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":150,"cache_creation_input_tokens":40,"cache_read_input_tokens":80}}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ev == nil || ev.FinishReason != "length" {
		t.Errorf("finish_reason = %q, want length", ev.FinishReason)
	}
	if ev.Usage == nil || ev.Usage.OutputTokens != 150 {
		t.Errorf("usage = %+v", ev.Usage)
	}
}

func TestAnthropic_ParseSSEEvent_MessageDeltaPreservesTerminalInputUsage(t *testing.T) {
	a := NewAnthropic()
	line := []byte(`data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"input_tokens":250,"output_tokens":150,"cache_creation_input_tokens":40,"cache_read_input_tokens":80}}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ev == nil || ev.Usage == nil || ev.Usage.InputTokens != 370 ||
		ev.Usage.OutputTokens != 150 || ev.Usage.TotalTokens != 520 {
		t.Errorf("usage = %+v", ev.Usage)
	}
}

func TestAnthropic_ParseSSEEvent_MessageStop(t *testing.T) {
	a := NewAnthropic()
	ev, err := a.ParseSSEEvent([]byte(`data: {"type":"message_stop"}`))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ev == nil || !ev.Done {
		t.Errorf("ev = %+v, want Done=true", ev)
	}
}

func TestAnthropic_ParseSSEEvent_NonDataLine(t *testing.T) {
	a := NewAnthropic()
	ev, err := a.ParseSSEEvent([]byte("event: ping"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if ev != nil {
		t.Errorf("non-data should produce nil, got %+v", ev)
	}
}

func TestAnthropic_BuildRequestRaw_PreservesBody(t *testing.T) {
	a := NewAnthropic()
	body := []byte(`{"model":"claude-3","messages":[]}`)
	req, err := a.BuildRequestRaw(model.AttemptPlan{
		BaseURL:  "https://api.anthropic.com",
		APIKey:   "k",
		AuthType: "x-api-key",
	}, body)
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	got, _ := io.ReadAll(req.Body)
	if string(got) != string(body) {
		t.Errorf("body modified: got %q, want %q", got, body)
	}
}

// P0 #86 (2026-05-21): Anthropic Claude 4 TTL bucket breakdown + service_tier
// + server_tool_use + container_use_input_tokens + stop_sequence must all
// surface on StandardUsage.TokenExtras / VendorExtras with vendor-raw keys.
// Gateway does not normalize — billing service indexes per key.
func TestAnthropic_ParseResponse_PushesP0VendorExtras(t *testing.T) {
	body := []byte(`{
		"id": "msg_p0",
		"type": "message",
		"role": "assistant",
		"model": "claude-sonnet-4-5",
		"content": [{"type":"text","text":"ok"}],
		"stop_reason": "end_turn",
		"stop_sequence": "</done>",
		"usage": {
			"input_tokens": 100,
			"output_tokens": 50,
			"cache_creation_input_tokens": 248,
			"cache_read_input_tokens": 4000,
			"cache_creation": {
				"ephemeral_5m_input_tokens": 148,
				"ephemeral_1h_input_tokens": 100
			},
			"server_tool_use": {"web_search_requests": 3},
			"container_use_input_tokens": 75,
			"service_tier": "priority"
		}
	}`)

	a := NewAnthropic()
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	wantTokens := map[string]int64{
		"anthropic_ephemeral_5m_input_tokens":  148,
		"anthropic_ephemeral_1h_input_tokens":  100,
		"anthropic_web_search_requests":        3,
		"anthropic_container_use_input_tokens": 75,
	}
	for k, want := range wantTokens {
		if got := resp.Usage.TokenExtras[k]; got != want {
			t.Errorf("TokenExtras[%q]=%d, want %d", k, got, want)
		}
	}
	if got := resp.Usage.VendorExtras["service_tier"]; got != "priority" {
		t.Errorf("VendorExtras[service_tier]=%q, want priority", got)
	}
	if got := resp.Usage.VendorExtras["stop_sequence"]; got != "</done>" {
		t.Errorf("VendorExtras[stop_sequence]=%q, want </done>", got)
	}
}

func TestAnthropic_ParseResponse_OmitsZeroExtras(t *testing.T) {
	// Claude 3 (no cache_creation breakdown / no tools): TokenExtras+
	// VendorExtras should be nil / empty so we don't pollute the maps.
	body := []byte(`{
		"id": "msg_x",
		"type": "message",
		"role": "assistant",
		"model": "claude-haiku",
		"content": [{"type":"text","text":"ok"}],
		"stop_reason": "end_turn",
		"usage": {"input_tokens": 10, "output_tokens": 5}
	}`)
	a := NewAnthropic()
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if len(resp.Usage.TokenExtras) != 0 {
		t.Errorf("TokenExtras should be empty for non-cache Claude 3 call; got %v", resp.Usage.TokenExtras)
	}
	if len(resp.Usage.VendorExtras) != 0 {
		t.Errorf("VendorExtras should be empty without service_tier/stop_sequence; got %v", resp.Usage.VendorExtras)
	}
}
