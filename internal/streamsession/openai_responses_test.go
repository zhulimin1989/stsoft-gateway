package streamsession

import (
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestOpenAIResponsesSSESession_NativeEvents(t *testing.T) {
	s := NewOpenAIResponsesSSESession()
	frames := "" +
		"event: response.created\n" +
		`data: {"type":"response.created","response":{"id":"resp_1","model":"gpt-4o","status":"in_progress"}}` + "\n\n" +
		"event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"msg_1","content_index":0,"delta":"hi"}` + "\n\n" +
		"event: response.completed\n" +
		`data: {"type":"response.completed","response":{"id":"resp_1","model":"gpt-4o","status":"completed","usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}` + "\n\n"

	events, err := s.Feed([]byte(frames))
	if err != nil {
		t.Fatalf("Feed: %v", err)
	}
	wantTypes := []model.StandardEventType{
		"",
		model.StandardEventText,
		model.StandardEventTurnDone,
	}
	if !reflect.DeepEqual(eventTypes(events), wantTypes) {
		t.Fatalf("types=%v, want %v; events=%+v", eventTypes(events), wantTypes, events)
	}
	if events[0].NativeEventType != "response.created" || events[0].ID != "resp_1" {
		t.Fatalf("created event=%+v", events[0])
	}
	if events[1].NativeEventType != "response.output_text.delta" || events[1].TextDelta != "hi" {
		t.Fatalf("text delta=%+v", events[1])
	}
	if events[2].NativeEventType != "response.completed" || events[2].FinishReason != "stop" {
		t.Fatalf("completed event=%+v", events[2])
	}
	if events[2].Usage == nil || events[2].Usage.PromptTokens != 3 || events[2].Usage.CompletionTokens != 2 {
		t.Fatalf("usage=%+v", events[2].Usage)
	}
}
