package chat

import (
	"encoding/json"
	"strings"
	"testing"
)

// Repro for bug report 2026-05-23 FC-001[anthropic]: response.arguments
// came back as `{}{"city":"Shanghai"}` — a corrupted concatenation.
// Test ParseResponse (non-stream path) with the exact upstream shape
// production saw, to nail down whether the bug is in non-stream or
// stream-with-materialization.
func TestAnthropic_ParseResponse_ToolUseArguments_NotConcatenated(t *testing.T) {
	body := []byte(`{
		"id":"msg_01WnQTfBXxfaok45wB9PXQpT",
		"type":"message",
		"role":"assistant",
		"model":"claude-sonnet-4-6",
		"content":[
			{"type":"text","text":"Let me check the weather in Shanghai for you!"},
			{"type":"tool_use","id":"toolu_01UXcTTnEUkv8eujA82rui96","name":"get_weather","input":{"city":"Shanghai"}}
		],
		"stop_reason":"tool_use",
		"usage":{"input_tokens":607,"output_tokens":64}
	}`)

	a := NewAnthropic()
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if len(resp.Choices) != 1 {
		t.Fatalf("expected 1 choice, got %d", len(resp.Choices))
	}
	tcs := resp.Choices[0].Message.ToolCalls
	if len(tcs) != 1 {
		t.Fatalf("expected 1 tool_call, got %d", len(tcs))
	}
	args := tcs[0].Function.Arguments
	t.Logf("Arguments=%q", args)
	if strings.Contains(args, "{}{") {
		t.Errorf("REPRO BUG: concatenated arguments: %q", args)
	}
	// Should be a single valid JSON object.
	var parsed map[string]any
	if err := json.Unmarshal([]byte(args), &parsed); err != nil {
		t.Errorf("arguments not valid JSON: %q (err=%v)", args, err)
	}
	if parsed["city"] != "Shanghai" {
		t.Errorf("arguments.city=%v, want Shanghai", parsed["city"])
	}
}

// Repro for the SSE path. If upstream sends content_block_start with
// empty input={} and then input_json_delta deltas, the FunctionCallDelta
// at start carries "{}" — clients concatenate per-Index, so the final
// arguments string becomes "{}<all-deltas>" = "{}{...}".
func TestAnthropic_ParseSSEEvent_ToolUseStart_ShouldNotEmitEmptyInputAsArgument(t *testing.T) {
	a := NewAnthropic()

	// Frame 1: content_block_start with empty placeholder input ({}).
	startLine := []byte(`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_X","name":"get_weather","input":{}}}`)
	ev1, err := a.ParseSSEEvent(startLine)
	if err != nil {
		t.Fatalf("start parse: %v", err)
	}
	if ev1 == nil || len(ev1.ToolCallDeltas) != 1 {
		t.Fatalf("expected 1 delta on start, got %+v", ev1)
	}
	startArg := ev1.ToolCallDeltas[0].Function.Arguments
	t.Logf("Start args=%q", startArg)
	if startArg != "" {
		t.Errorf("start frame must emit Arguments=\"\" (Anthropic input:{} is a placeholder; real args arrive via input_json_delta); got %q which clients concatenate into invalid JSON like `{}{...}`", startArg)
	}

	// Frame 2: content_block_delta input_json_delta carrying real args.
	deltaLine := []byte(`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"city\":\"Shanghai\"}"}}`)
	ev2, err := a.ParseSSEEvent(deltaLine)
	if err != nil {
		t.Fatalf("delta parse: %v", err)
	}
	if ev2 == nil || len(ev2.ToolCallDeltas) != 1 {
		t.Fatalf("expected 1 delta, got %+v", ev2)
	}
	deltaArg := ev2.ToolCallDeltas[0].Function.Arguments
	t.Logf("Delta args=%q", deltaArg)
	if deltaArg != `{"city":"Shanghai"}` {
		t.Errorf("delta args=%q want {\"city\":\"Shanghai\"}", deltaArg)
	}

	// Combined as a client would (concatenate per Index):
	combined := startArg + deltaArg
	t.Logf("Client-side accumulated args=%q", combined)
	if strings.Contains(combined, "{}{") {
		t.Errorf("client accumulation produces invalid JSON: %q", combined)
	}
}
