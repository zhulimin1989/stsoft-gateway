package streamsession

import (
	"errors"
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestOpenAIChatSSESession_TextUsageDoneSequence(t *testing.T) {
	s := NewOpenAIChatSSESession()

	var got []model.StandardEvent
	feed := func(frame string) {
		t.Helper()
		events, err := s.Feed([]byte(frame))
		if err != nil {
			t.Fatalf("Feed(%q): %v", frame, err)
		}
		got = append(got, events...)
	}

	feed(`data: {"choices":[{"delta":{"content":"hel"}}]}` + "\n\n")
	feed(`data: {"choices":[{"delta":{"content":"lo"}}]}` + "\n\n")
	feed(`data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}` + "\n\n")
	feed("data: [DONE]\n\n")

	wantTypes := []model.StandardEventType{
		model.StandardEventText,
		model.StandardEventText,
		model.StandardEventUsage,
		model.StandardEventTurnDone,
	}
	if !reflect.DeepEqual(eventTypes(got), wantTypes) {
		t.Fatalf("types = %v, want %v; events=%+v", eventTypes(got), wantTypes, got)
	}
	if got[0].TextDelta != "hel" || got[1].TextDelta != "lo" {
		t.Fatalf("text deltas = %q %q, want hel lo", got[0].TextDelta, got[1].TextDelta)
	}
	if got[2].Usage == nil || got[2].Usage.PromptTokens != 3 || got[2].Usage.CompletionTokens != 2 || got[2].Usage.TotalTokens != 5 {
		t.Fatalf("usage event = %+v", got[2].Usage)
	}

	events, err := s.Finalize()
	if err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("Finalize after [DONE] emitted %+v, want none", events)
	}
}

func TestOpenAIChatSSESession_AcceptsBarePayloadsAndCombinedFrames(t *testing.T) {
	s := NewOpenAIChatSSESession()
	events, err := s.Feed([]byte(`{"choices":[{"delta":{"content":"x"}}]}`))
	if err != nil {
		t.Fatalf("Feed bare payload: %v", err)
	}
	if len(events) != 1 || events[0].Type != model.StandardEventText || events[0].TextDelta != "x" {
		t.Fatalf("bare events = %+v", events)
	}

	events, err = s.Feed([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"y\"}}]}\n\ndata: [DONE]\n\n"))
	if err != nil {
		t.Fatalf("Feed combined frames: %v", err)
	}
	wantTypes := []model.StandardEventType{model.StandardEventText, model.StandardEventTurnDone}
	if !reflect.DeepEqual(eventTypes(events), wantTypes) {
		t.Fatalf("combined types = %v, want %v; events=%+v", eventTypes(events), wantTypes, events)
	}
}

func TestOpenAIChatSSESession_FinalizeOnError(t *testing.T) {
	s := NewOpenAIChatSSESession()
	events, err := s.FinalizeOnError(errors.New("upstream read failed"))
	if err != nil {
		t.Fatalf("FinalizeOnError: %v", err)
	}
	if len(events) != 1 || events[0].Type != model.StandardEventError || events[0].ErrorMessage != "upstream read failed" {
		t.Fatalf("error events = %+v", events)
	}

	again, err := s.Finalize()
	if err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	if len(again) != 0 {
		t.Fatalf("Finalize after error emitted %+v, want none", again)
	}
}

func TestOpenAIChatSSESession_ToolCallLifecycleCompletesArguments(t *testing.T) {
	s := NewOpenAIChatSSESession()
	frames := "" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\""}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":":\"NYC\"}"}}]}}]}` + "\n\n" +
		"data: [DONE]\n\n"

	events, err := s.Feed([]byte(frames))
	if err != nil {
		t.Fatalf("Feed: %v", err)
	}
	if len(events) != 4 {
		t.Fatalf("events len=%d, want 4: %+v", len(events), events)
	}
	finalTool := events[2]
	if finalTool.Type != model.StandardEventTool || len(finalTool.CompletedToolCalls) != 1 {
		t.Fatalf("completed tool event = %+v", finalTool)
	}
	call := finalTool.CompletedToolCalls[0]
	if call.ID != "call_1" || call.Function.Name != "get_weather" || call.Function.Arguments != `{"city":"NYC"}` {
		t.Fatalf("completed call = %+v", call)
	}
	if len(finalTool.InvalidToolCalls) != 0 {
		t.Fatalf("unexpected invalid tool calls: %+v", finalTool.InvalidToolCalls)
	}
	if events[3].Type != model.StandardEventTurnDone {
		t.Fatalf("last event = %+v, want turn_done", events[3])
	}
}

func TestOpenAIChatSSESession_InvalidToolCallIsIsolated(t *testing.T) {
	s := NewOpenAIChatSSESession()
	_, err := s.Feed([]byte(`data: {"choices":[{"delta":{"content":"still ok","tool_calls":[{"index":0,"id":"bad","function":{"name":"bad_tool","arguments":"{\"unterminated\""}}]}}]}` + "\n\n"))
	if err != nil {
		t.Fatalf("Feed: %v", err)
	}
	events, err := s.Finalize()
	if err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events len=%d, want invalid tool + turn_done: %+v", len(events), events)
	}
	if len(events[0].InvalidToolCalls) != 1 {
		t.Fatalf("invalid tool event = %+v", events[0])
	}
	invalid := events[0].InvalidToolCalls[0]
	if invalid.ID != "bad" || invalid.Name != "bad_tool" || invalid.Reason != "invalid_json_arguments" {
		t.Fatalf("invalid tool call = %+v", invalid)
	}
	if events[1].Type != model.StandardEventTurnDone {
		t.Fatalf("last event = %+v, want turn_done", events[1])
	}
}

func TestOpenAIChatSSESession_MissingToolMetadataIsInvalid(t *testing.T) {
	s := NewOpenAIChatSSESession()
	_, err := s.Feed([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":\"SF\"}"}}]}}]}` + "\n\n"))
	if err != nil {
		t.Fatalf("Feed: %v", err)
	}
	events, err := s.Finalize()
	if err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events len=%d, want invalid tool + turn_done: %+v", len(events), events)
	}
	if len(events[0].CompletedToolCalls) != 0 {
		t.Fatalf("missing metadata must not complete tool calls: %+v", events[0].CompletedToolCalls)
	}
	if len(events[0].InvalidToolCalls) != 1 {
		t.Fatalf("invalid tool event = %+v", events[0])
	}
	invalid := events[0].InvalidToolCalls[0]
	if invalid.Reason != "missing_tool_metadata" || invalid.Arguments != `{"city":"SF"}` {
		t.Fatalf("invalid tool call = %+v", invalid)
	}
}

func eventTypes(events []model.StandardEvent) []model.StandardEventType {
	out := make([]model.StandardEventType, 0, len(events))
	for _, event := range events {
		out = append(out, event.Type)
	}
	return out
}
