package streamsession

import (
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestGeminiGenerateSSESession_TextReasoningUsageDoneSequence(t *testing.T) {
	s := NewGeminiGenerateSSESession()
	frames := "" +
		`data: {"candidates":[{"content":{"parts":[{"text":"hello"}]}}]}` + "\n\n" +
		`data: {"candidates":[{"content":{"parts":[{"text":"think","thought":true}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":6,"thoughtsTokenCount":1,"cachedContentTokenCount":4}}` + "\n\n"

	events, err := s.Feed([]byte(frames))
	if err != nil {
		t.Fatalf("Feed: %v", err)
	}
	wantTypes := []model.StandardEventType{
		model.StandardEventText,
		model.StandardEventReasoning,
		model.StandardEventTurnDone,
	}
	if !reflect.DeepEqual(eventTypes(events), wantTypes) {
		t.Fatalf("types=%v, want %v; events=%+v", eventTypes(events), wantTypes, events)
	}
	if events[0].TextDelta != "hello" || events[1].ReasoningDelta != "think" {
		t.Fatalf("content events=%+v", events[:2])
	}
	usage := events[2].Usage
	if usage == nil || usage.PromptTokens != 3 || usage.CompletionTokens != 3 || usage.TotalTokens != 6 || usage.ReasoningTokens != 1 || usage.CacheHitTokens != 4 {
		t.Fatalf("usage=%+v", usage)
	}
	if events[2].FinishReason != "stop" {
		t.Fatalf("finish reason=%q, want stop", events[2].FinishReason)
	}
}

func TestGeminiGenerateSSESession_FunctionCallPart(t *testing.T) {
	s := NewGeminiGenerateSSESession()
	events, err := s.Feed([]byte(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"lookup","args":{"q":"weather"}}}]}}]}`))
	if err != nil {
		t.Fatalf("Feed: %v", err)
	}
	if len(events) != 1 || events[0].Type != model.StandardEventTool || len(events[0].ToolCallDeltas) != 1 {
		t.Fatalf("events=%+v", events)
	}
	delta := events[0].ToolCallDeltas[0]
	if delta.Function.Name != "lookup" || delta.Function.Arguments != `{"q":"weather"}` {
		t.Fatalf("tool delta=%+v", delta)
	}
}

func TestGeminiGenerateSSESession_MalformedFunctionCallNotToolCalls(t *testing.T) {
	s := NewGeminiGenerateSSESession()
	events, err := s.Feed([]byte(`data: {"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL"}]}` + "\n\n"))
	if err != nil {
		t.Fatalf("Feed: %v", err)
	}
	if len(events) != 1 || events[0].Type != model.StandardEventTurnDone {
		t.Fatalf("events=%+v, want single turn_done", events)
	}
	if events[0].FinishReason != "malformed_function_call" {
		t.Fatalf("FinishReason=%q, want malformed_function_call", events[0].FinishReason)
	}
}
