package response

import (
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-25 wire-shape conformance: ensure non-streaming Anthropic
// `/v1/messages` responses match the official Anthropic API contract,
// down to the **presence** of fields that real Anthropic always emits
// even when their value is null / 0 / empty.
//
// Trigger: a real Claude Code crash (`undefined is not an object
// (evaluating 'H.slice')`) was traced to malformed assistant entries
// in ~/.claude jsonl. The SDK wraps each upstream response into an
// internal envelope and persists it; if the upstream response omits
// fields the wrapper assumes are present, the wrap drops to a
// degraded path that writes the assistant entry without `uuid`,
// which then crashes the next launch's history load.
//
// Single relays (sub2api, oneproxy) don't trip this because they
// byte-forward upstream Anthropic JSON. Our gateway runs every
// response through StandardResponse → AnthropicFormatter, and the
// Go struct definitions had `omitempty` / missing fields on:
//   - stop_sequence            (real API: always null when no match)
//   - usage.cache_creation_input_tokens (real API: always 0 when no cache)
//   - usage.cache_read_input_tokens     (real API: always 0 when no cache)
//   - tool_use content.input   (real API: always {} when no args)
//   - stop_reason              (real API: always set on terminal messages)
//
// Each test below LOCKS the contract so a future change to the
// struct (re-adding omitempty / dropping a field) fails CI loud
// instead of breaking Claude Code silently in production.

func decodeFormatterOutput(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("decode: %v\nraw=%s", err, data)
	}
	return parsed
}

func TestAnthropicFormatter_AlwaysEmitsStopSequence(t *testing.T) {
	// Anthropic real API: every terminal message includes "stop_sequence"
	// (null when no sequence triggered, string when one did). Claude Code's
	// internal usage envelope expects this field; absence forces undefined
	// in downstream code paths.
	f := NewAnthropicFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	_, present := parsed["stop_sequence"]
	if !present {
		t.Fatalf("stop_sequence field must always be present (null is OK); raw=%s", data)
	}
	// Default when no sequence triggered must be JSON null, not "".
	if v, _ := parsed["stop_sequence"]; v != nil {
		t.Errorf("stop_sequence default must be JSON null; got %v (raw=%s)", v, data)
	}
}

func TestAnthropicFormatter_ProjectsStopSequenceValue(t *testing.T) {
	f := NewAnthropicFormatter()
	std := testStdResponse()
	std.Usage.VendorExtras = map[string]string{"stop_sequence": "END"}
	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	if got := parsed["stop_sequence"]; got != "END" {
		t.Fatalf("stop_sequence=%v, want END; raw=%s", got, data)
	}
}

func TestAnthropicFormatter_PreservesNativeThinkingBlocks(t *testing.T) {
	f := NewAnthropicFormatter()
	std := &model.StandardResponse{
		ID:    "msg-thinking",
		Model: "claude-3-7-sonnet",
		Choices: []model.StandardChoice{{
			FinishReason: "stop",
			Message: model.StandardMessage{
				Role: "assistant",
				AnthropicContentBlocks: []model.AnthropicContentBlock{
					{Type: "thinking", Thinking: "private reasoning", Signature: "sig-1"},
					{Type: "redacted_thinking", Data: "encrypted"},
					{Type: "text", Text: "answer"},
				},
			},
		}},
	}
	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	content, ok := parsed["content"].([]any)
	if !ok || len(content) != 3 {
		t.Fatalf("content len=%d, want 3; raw=%s", len(content), data)
	}
	thinking := content[0].(map[string]any)
	if thinking["type"] != "thinking" || thinking["thinking"] != "private reasoning" || thinking["signature"] != "sig-1" {
		t.Fatalf("thinking block not preserved: %+v raw=%s", thinking, data)
	}
	redacted := content[1].(map[string]any)
	if redacted["type"] != "redacted_thinking" || redacted["data"] != "encrypted" {
		t.Fatalf("redacted thinking block not preserved: %+v raw=%s", redacted, data)
	}
}

func TestAnthropicFormatter_AlwaysEmitsCacheCreationInputTokens(t *testing.T) {
	// Real API: cache_creation_input_tokens always emitted (0 when no
	// cache). Claude Code's usage default is `cache_creation_input_tokens: 0`
	// — if our response omits the field, JS reads `undefined` and any later
	// arithmetic (delta accumulation, billing summary) NaN's.
	f := NewAnthropicFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	usage, ok := parsed["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage not an object; raw=%s", data)
	}
	if _, present := usage["cache_creation_input_tokens"]; !present {
		t.Fatalf("usage.cache_creation_input_tokens must always be present (0 is OK); raw=%s", data)
	}
}

func TestAnthropicFormatter_AlwaysEmitsCacheReadInputTokens(t *testing.T) {
	f := NewAnthropicFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	usage, ok := parsed["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage not an object; raw=%s", data)
	}
	if _, present := usage["cache_read_input_tokens"]; !present {
		t.Fatalf("usage.cache_read_input_tokens must always be present (0 is OK); raw=%s", data)
	}
}

func TestAnthropicFormatter_ToolUseBlockAlwaysHasInput(t *testing.T) {
	// Real API: every tool_use block carries `input: {}` even when the
	// model called the tool with no arguments. Claude Code's tool_use
	// handler indexes block.input directly without a presence guard.
	f := NewAnthropicFormatter()
	std := &model.StandardResponse{
		ID:    "msg-toolnoarg",
		Model: "claude-3-5-sonnet",
		Choices: []model.StandardChoice{{
			FinishReason: "tool_calls",
			Message: model.StandardMessage{
				Role: "assistant",
				ToolCalls: []model.ToolCall{{
					ID:   "call_1",
					Type: "function",
					Function: model.FunctionCall{
						Name: "noop_tool",
						// Arguments intentionally empty — the edge case
						// that exposes the omitempty bug.
					},
				}},
			},
		}},
	}
	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	content, ok := parsed["content"].([]any)
	if !ok || len(content) == 0 {
		t.Fatalf("expected content array; raw=%s", data)
	}
	block := content[0].(map[string]any)
	if block["type"] != "tool_use" {
		t.Fatalf("expected tool_use block; got type=%v raw=%s", block["type"], data)
	}
	inp, present := block["input"]
	if !present {
		t.Fatalf("tool_use block must carry input field even when args empty; raw=%s", data)
	}
	// Must be an object, not null.
	if _, ok := inp.(map[string]any); !ok {
		t.Errorf("tool_use.input must be a JSON object; got %T (%v); raw=%s", inp, inp, data)
	}
}

func TestAnthropicFormatter_StopReasonNeverOmitted(t *testing.T) {
	// Even when FinishReason is empty (rare, can happen on early
	// disconnect / fallback paths), stop_reason must still appear in
	// the response — Anthropic terminal messages always carry it.
	f := NewAnthropicFormatter()
	std := testStdResponse()
	std.Choices[0].FinishReason = ""
	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	if _, present := parsed["stop_reason"]; !present {
		t.Fatalf("stop_reason must always be present on terminal response; raw=%s", data)
	}
}

func TestAnthropicFormatter_FullWireShape_TerminalMessage(t *testing.T) {
	// Cumulative: a basic 200 OK Anthropic response must satisfy ALL
	// the contract presence requirements simultaneously. This is the
	// regression sentinel — if any single guard above gets defeated,
	// this one fails too with one clear diagnostic.
	f := NewAnthropicFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)

	requiredTopLevel := []string{
		"id", "type", "role", "model", "content",
		"stop_reason", "stop_sequence", "usage",
	}
	for _, k := range requiredTopLevel {
		if _, present := parsed[k]; !present {
			t.Errorf("missing top-level field %q in Anthropic response; raw=%s", k, data)
		}
	}
	usage, ok := parsed["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage not an object; raw=%s", data)
	}
	requiredUsage := []string{
		"input_tokens", "output_tokens",
		"cache_creation_input_tokens", "cache_read_input_tokens",
	}
	for _, k := range requiredUsage {
		if _, present := usage[k]; !present {
			t.Errorf("missing usage field %q; raw=%s", k, data)
		}
	}
}

// ----------------------------------------------------------------------
// 2026-05-26 follow-up wire-shape conformance: usage.cache_creation
// (nested object, 5m/1h TTL bucket breakdown) and usage.service_tier
// (priority/standard/batch enum). Anthropic 2026 official response example
// shows both as always-on:
//
//   "usage": {
//     "input_tokens": 9, "output_tokens": 21,
//     "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0,
//     "cache_creation": {"ephemeral_5m_input_tokens":0, "ephemeral_1h_input_tokens":0},
//     "service_tier": "standard"
//   }
//
// SDKs (Python anthropic, JS @anthropic-ai/sdk) read these unconditionally
// in 2026+ versions; field absence triggers None/undefined and arithmetic
// downstream NaN's the same way cache_creation_input_tokens did.

func TestAnthropicFormatter_AlwaysEmitsCacheCreationObject(t *testing.T) {
	// usage.cache_creation nested object with ephemeral 5m/1h breakdown
	// is always emitted by real API. Key must be present; value must be
	// an object (0 zeros are OK) not null / not absent.
	f := NewAnthropicFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	usage, ok := parsed["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage not an object; raw=%s", data)
	}
	cc, present := usage["cache_creation"]
	if !present {
		t.Fatalf("usage.cache_creation key must always be present (real Anthropic always emits the 5m/1h breakdown object); raw=%s", data)
	}
	ccMap, ok := cc.(map[string]any)
	if !ok {
		t.Fatalf("usage.cache_creation must be an object even with zero values; got %T (%v); raw=%s", cc, cc, data)
	}
	for _, k := range []string{"ephemeral_5m_input_tokens", "ephemeral_1h_input_tokens"} {
		if _, present := ccMap[k]; !present {
			t.Errorf("usage.cache_creation.%s must be present (0 is OK); raw=%s", k, data)
		}
	}
}

func TestAnthropicFormatter_AlwaysEmitsServiceTier_NullWhenAbsent(t *testing.T) {
	// Real Anthropic API returns service_tier="standard"/"priority"/"batch"
	// on every response. Gateway in cross-protocol transform (OpenAI
	// upstream → Anthropic client) does not have a tier to project, so
	// null is the right wire value — but the key must still appear so SDK
	// `usage.service_tier` access does not raise AttributeError.
	f := NewAnthropicFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	usage, ok := parsed["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage not an object; raw=%s", data)
	}
	if _, present := usage["service_tier"]; !present {
		t.Fatalf("usage.service_tier key must always be present (null OK when upstream did not supply); raw=%s", data)
	}
}

func TestAnthropicFormatter_PreservesServiceTier_WhenUpstreamSupplied(t *testing.T) {
	// When the adapter pushed service_tier into VendorExtras (the existing
	// pass-through line), the formatter must surface it on wire.
	f := NewAnthropicFormatter()
	std := testStdResponse()
	std.Usage.VendorExtras = map[string]string{"service_tier": "priority"}
	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	usage := parsed["usage"].(map[string]any)
	got, ok := usage["service_tier"].(string)
	if !ok {
		t.Fatalf("service_tier must serialise as upstream string; got %T (%v); raw=%s", usage["service_tier"], usage["service_tier"], data)
	}
	if got != "priority" {
		t.Errorf("service_tier=%q, want priority; raw=%s", got, data)
	}
}

func TestAnthropicFormatter_PreservesCacheCreationBreakdown_WhenUpstreamSupplied(t *testing.T) {
	// When the adapter pushed ephemeral_5m / ephemeral_1h into TokenExtras
	// (the existing pass-through line), the formatter must surface both
	// under usage.cache_creation.
	f := NewAnthropicFormatter()
	std := testStdResponse()
	std.Usage.TokenExtras = map[string]int64{
		"anthropic_ephemeral_5m_input_tokens": 120,
		"anthropic_ephemeral_1h_input_tokens": 45,
	}
	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	usage := parsed["usage"].(map[string]any)
	cc, ok := usage["cache_creation"].(map[string]any)
	if !ok {
		t.Fatalf("cache_creation must be object when ephemeral extras present; raw=%s", data)
	}
	if v, _ := cc["ephemeral_5m_input_tokens"].(float64); v != 120 {
		t.Errorf("ephemeral_5m_input_tokens=%v, want 120; raw=%s", cc["ephemeral_5m_input_tokens"], data)
	}
	if v, _ := cc["ephemeral_1h_input_tokens"].(float64); v != 45 {
		t.Errorf("ephemeral_1h_input_tokens=%v, want 45; raw=%s", cc["ephemeral_1h_input_tokens"], data)
	}
}
