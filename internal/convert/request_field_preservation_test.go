package convert

import (
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// PR8-A Request Field Preservation oracle (design doc 2026-06-02 §12.3 首批
// request high-impact fields). Same-protocol OpenAI->OpenAI conversion must
// not silently drop the high-impact request fields a client sent. This is the
// outbound counterpart to the response-side wire-conformance tests; worry A
// (request params lost when adapting to upstream) is structurally less
// protected because there is no outbound round-trip oracle yet.
//
// Fields owned by OTHER protocols (Anthropic Thinking, Gemini TopK/Safety)
// are intentionally stripped and covered by
// TestStandardToOpenAI_StripsInternalAndProviderSpecificFields — this test
// only pins the fields OpenAI Chat Completions itself accepts.
func TestStandardToOpenAI_PreservesHighImpactRequestFields(t *testing.T) {
	effort := "high"
	parallel := false
	std := &model.StandardRequest{
		Model:             "gpt-4o",
		Messages:          []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Tools:             []model.StandardTool{{Type: "function", Function: model.ToolFunction{Name: "get_weather"}}},
		ToolChoice:        json.RawMessage(`"auto"`),
		ParallelToolCalls: &parallel,
		ResponseFormat:    json.RawMessage(`{"type":"json_object"}`),
		Stream:            true,
		StreamOptions:     json.RawMessage(`{"include_usage":true}`),
		ReasoningEffort:   &effort,
	}

	body, err := StandardToOpenAI(std, Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("StandardToOpenAI: %v", err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal upstream body: %v", err)
	}

	// Each high-impact field the client sent must survive to the upstream body.
	for _, field := range []string{"tools", "tool_choice", "parallel_tool_calls", "response_format", "stream", "stream_options"} {
		if _, ok := got[field]; !ok {
			t.Errorf("high-impact request field %q was dropped from the upstream OpenAI body (worry A); body=%s", field, body)
		}
	}
	// reasoning_effort is resolved from the unified Reasoning/ReasoningEffort
	// into OpenAI's reasoning_effort field — it must not vanish.
	if _, ok := got["reasoning_effort"]; !ok {
		t.Errorf("reasoning_effort was dropped from the upstream OpenAI body; body=%s", body)
	}

	// tool_choice value must be preserved verbatim, not normalized away.
	if tc := string(got["tool_choice"]); tc != `"auto"` {
		t.Errorf("tool_choice value drifted: got %s want \"auto\"", tc)
	}
}

// prompt_cache_key arrives on the OpenAI face and, whenever the request carries
// max_tokens, is re-serialized through StandardToOpenAI instead of zero-copied.
// It must survive that rewrite (decode -> convert), and must never leak into an
// Anthropic upstream body, whose API rejects unknown top-level fields.
func TestPromptCacheKey_SurvivesOpenAIConvertAndStaysOffAnthropic(t *testing.T) {
	var std model.StandardRequest
	if err := json.Unmarshal([]byte(`{
		"model":"kimi-k3",
		"max_tokens":16,
		"prompt_cache_key":"conv-42",
		"messages":[{"role":"user","content":"hi"}]
	}`), &std); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if std.PromptCacheKey != "conv-42" {
		t.Fatalf("decoded PromptCacheKey=%q, want conv-42", std.PromptCacheKey)
	}

	body, err := StandardToOpenAI(&std, Options{UpstreamModel: "TCADP/kimi-k3"})
	if err != nil {
		t.Fatalf("StandardToOpenAI: %v", err)
	}
	var openai map[string]json.RawMessage
	if err := json.Unmarshal(body, &openai); err != nil {
		t.Fatalf("unmarshal openai body: %v", err)
	}
	if string(openai["prompt_cache_key"]) != `"conv-42"` {
		t.Fatalf("openai prompt_cache_key=%s, want \"conv-42\" body=%s", openai["prompt_cache_key"], body)
	}

	body, err = StandardToAnthropic(&std, Options{UpstreamModel: "claude"})
	if err != nil {
		t.Fatalf("StandardToAnthropic: %v", err)
	}
	var anthropic map[string]json.RawMessage
	if err := json.Unmarshal(body, &anthropic); err != nil {
		t.Fatalf("unmarshal anthropic body: %v", err)
	}
	if _, ok := anthropic["prompt_cache_key"]; ok {
		t.Fatalf("prompt_cache_key leaked into anthropic body: %s", body)
	}

	std.PromptCacheKey = ""
	body, err = StandardToOpenAI(&std, Options{UpstreamModel: "TCADP/kimi-k3"})
	if err != nil {
		t.Fatalf("StandardToOpenAI without key: %v", err)
	}
	openai = nil
	if err := json.Unmarshal(body, &openai); err != nil {
		t.Fatalf("unmarshal openai body: %v", err)
	}
	if _, ok := openai["prompt_cache_key"]; ok {
		t.Fatalf("prompt_cache_key must stay absent when caller omitted it: %s", body)
	}
}
