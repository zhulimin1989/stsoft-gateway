package streamsession

import (
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestAnthropicMessagesSSESession_TextReasoningUsageDoneSequence(t *testing.T) {
	s := NewAnthropicMessagesSSESession()
	frames := "" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"think"}}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","usage":{"output_tokens":4},"delta":{"stop_reason":"end_turn"}}` + "\n\n"

	events, err := s.Feed([]byte(frames))
	if err != nil {
		t.Fatalf("Feed: %v", err)
	}
	wantTypes := []model.StandardEventType{
		model.StandardEventText,
		model.StandardEventReasoning,
		model.StandardEventUsage,
		model.StandardEventTurnDone,
	}
	if !reflect.DeepEqual(eventTypes(events), wantTypes) {
		t.Fatalf("types=%v, want %v; events=%+v", eventTypes(events), wantTypes, events)
	}
	if events[0].TextDelta != "hello" || events[1].ReasoningDelta != "think" {
		t.Fatalf("content events=%+v", events[:2])
	}
	if events[2].Usage == nil || events[2].Usage.OutputTokens != 4 {
		t.Fatalf("usage event=%+v", events[2].Usage)
	}
	if events[3].FinishReason != "stop" {
		t.Fatalf("finish reason=%q, want stop", events[3].FinishReason)
	}
}

func TestAnthropicMessagesSSESession_ToolCallLifecycle(t *testing.T) {
	s := NewAnthropicMessagesSSESession()
	frames := "" +
		"event: content_block_start\n" +
		`data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"lookup","input":{}}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"q\""}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":":\"weather\"}"}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"

	events, err := s.Feed([]byte(frames))
	if err != nil {
		t.Fatalf("Feed: %v", err)
	}
	wantTypes := []model.StandardEventType{
		model.StandardEventTool,
		model.StandardEventTool,
		model.StandardEventTool,
		model.StandardEventTool,
		model.StandardEventTurnDone,
	}
	if !reflect.DeepEqual(eventTypes(events), wantTypes) {
		t.Fatalf("types=%v, want %v; events=%+v", eventTypes(events), wantTypes, events)
	}
	final := events[3]
	if len(final.CompletedToolCalls) != 1 {
		t.Fatalf("final tool event=%+v", final)
	}
	call := final.CompletedToolCalls[0]
	if call.ID != "toolu_1" || call.Function.Name != "lookup" || call.Function.Arguments != `{"q":"weather"}` {
		t.Fatalf("completed call=%+v", call)
	}
}
