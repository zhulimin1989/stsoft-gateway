package chat

import (
	"encoding/json"
	"io"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestCohereV2_BuildRequest_URLAndAuth(t *testing.T) {
	a := NewCohereV2()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.cohere.com",
		UpstreamModel: "command-r-plus-08-2024",
		APIKey:        "co-test",
	}
	std := &model.StandardRequest{
		Model:    "cohere-cmd",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if want := "https://api.cohere.com/v2/chat"; req.URL.String() != want {
		t.Errorf("url = %q, want %q", req.URL.String(), want)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer co-test" {
		t.Errorf("auth = %q, want Bearer co-test", got)
	}
}

func TestCohereV2_BuildRequest_BodyHasUpstreamModelAndSimpleStringContent(t *testing.T) {
	a := NewCohereV2()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.cohere.com",
		UpstreamModel: "command-r-08-2024",
		APIKey:        "co-x",
	}
	std := &model.StandardRequest{
		Model:    "cmd-shorthand",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hello world"`)}},
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(req.Body)
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got["model"] != "command-r-08-2024" {
		t.Errorf("body.model = %v, want plan.UpstreamModel to win", got["model"])
	}
	msgs, _ := got["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("messages = %d", len(msgs))
	}
	m := msgs[0].(map[string]any)
	if m["role"] != "user" || m["content"] != "hello world" {
		t.Errorf("message wrong: %+v", m)
	}
}

// OpenAI-shaped content arrays ({type:"text",text:"..."}) flatten to a
// plain string on the Cohere wire — both Cohere accepts string form and
// it keeps the wire compact.
func TestCohereV2_BuildRequest_FlattensContentBlocks(t *testing.T) {
	a := NewCohereV2()
	std := &model.StandardRequest{
		Model: "cohere-cmd",
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"part A"},{"type":"text","text":" part B"}]`)},
		},
	}
	plan := model.AttemptPlan{BaseURL: "https://api.cohere.com", UpstreamModel: "command-r", APIKey: "k"}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(req.Body)
	var got map[string]any
	_ = json.Unmarshal(body, &got)
	msgs, _ := got["messages"].([]any)
	m := msgs[0].(map[string]any)
	if m["content"] != "part A part B" {
		t.Errorf("flatten wrong: %v", m["content"])
	}
}

// p (NOT top_p) is the Cohere field name. Pinning this prevents the
// silent "topP sent as top_p, Cohere ignores it" bug.
func TestCohereV2_BuildRequest_TopPIsRenamedToP(t *testing.T) {
	a := NewCohereV2()
	topP := 0.85
	std := &model.StandardRequest{
		Model:    "cohere-cmd",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		TopP:     &topP,
	}
	plan := model.AttemptPlan{BaseURL: "https://api.cohere.com", UpstreamModel: "command-r", APIKey: "k"}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(req.Body)
	var got map[string]any
	_ = json.Unmarshal(body, &got)
	if got["p"] != 0.85 {
		t.Errorf("Cohere body must use `p` (not top_p), got: %+v", got)
	}
	if _, has := got["top_p"]; has {
		t.Errorf("body must NOT carry top_p (Cohere ignores it), got: %v", got["top_p"])
	}
}

func TestCohereV2_ParseResponse_TextAndUsageMapping(t *testing.T) {
	a := NewCohereV2()
	body := []byte(`{
		"id": "abc-123",
		"finish_reason": "COMPLETE",
		"message": {
			"role": "assistant",
			"content": [{"type":"text","text":"Hello"},{"type":"text","text":" world"}]
		},
		"usage": {
			"billed_units": {"input_tokens":5,"output_tokens":2},
			"tokens": {"input_tokens":71,"output_tokens":26}
		}
	}`)
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ID != "abc-123" {
		t.Errorf("id = %q", resp.ID)
	}
	if resp.Choices[0].FinishReason != "stop" {
		t.Errorf("COMPLETE should map to stop, got %q", resp.Choices[0].FinishReason)
	}
	var content string
	_ = json.Unmarshal(resp.Choices[0].Message.Content, &content)
	if content != "Hello world" {
		t.Errorf("content = %q, want 'Hello world'", content)
	}
	// PromptTokens prefers tokens.* (raw) over billed_units.* (deduped).
	if resp.Usage.PromptTokens != 71 || resp.Usage.CompletionTokens != 26 {
		t.Errorf("usage = %+v, want raw tokens.* (71/26 not billed_units 5/2)", resp.Usage)
	}
}

func TestCohereV2_ParseResponse_ToolCallsAndPlan(t *testing.T) {
	a := NewCohereV2()
	body := []byte(`{
		"id":"x",
		"finish_reason":"TOOL_CALLS",
		"message": {
			"role":"assistant",
			"content": [],
			"tool_plan": "I will call get_weather then summarise.",
			"tool_calls": [{
				"id":"call_1",
				"type":"function",
				"function":{"name":"get_weather","arguments":"{\"city\":\"NYC\"}"}
			}]
		},
		"usage": {"tokens":{"input_tokens":10,"output_tokens":5}}
	}`)
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Choices[0].FinishReason != "tool_calls" {
		t.Errorf("TOOL_CALLS should map to tool_calls, got %q", resp.Choices[0].FinishReason)
	}
	var content string
	_ = json.Unmarshal(resp.Choices[0].Message.Content, &content)
	if content != "I will call get_weather then summarise." {
		t.Errorf("tool_plan must surface as message.content when content[] is empty, got %q", content)
	}
	if len(resp.Choices[0].Message.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d", len(resp.Choices[0].Message.ToolCalls))
	}
	tc := resp.Choices[0].Message.ToolCalls[0]
	if tc.ID != "call_1" || tc.Function.Name != "get_weather" {
		t.Errorf("tool call wrong: %+v", tc)
	}
}

// Each SSE event type test: pin the mapping from Cohere wire event
// to gateway internal StandardStreamEvent.
func TestCohereV2_ParseSSEEvent_MessageStart(t *testing.T) {
	a := NewCohereV2()
	line := []byte(`data: {"type":"message-start","id":"msg-1","delta":{"message":{"role":"assistant"}}}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatal(err)
	}
	if ev == nil || ev.ID != "msg-1" || ev.Role != "assistant" || ev.NativeEventType != "message-start" {
		t.Errorf("ev = %+v", ev)
	}
}

func TestCohereV2_ParseSSEEvent_ContentDelta(t *testing.T) {
	a := NewCohereV2()
	line := []byte(`data: {"type":"content-delta","index":0,"delta":{"message":{"content":{"text":"hi "}}}}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatal(err)
	}
	if ev == nil || ev.TextDelta != "hi " || ev.OutputIndex != 0 {
		t.Errorf("ev = %+v", ev)
	}
	if ev.NativeEventType != "content-delta" {
		t.Errorf("native event type missing: %+v", ev)
	}
}

func TestCohereV2_ParseSSEEvent_ToolCallSequence(t *testing.T) {
	a := NewCohereV2()

	start := []byte(`data: {"type":"tool-call-start","index":0,"delta":{"message":{"tool_calls":{"id":"call_x","type":"function","function":{"name":"get_weather","arguments":"{"}}}}}`)
	startEv, err := a.ParseSSEEvent(start)
	if err != nil {
		t.Fatal(err)
	}
	if startEv == nil || len(startEv.ToolCallDeltas) != 1 || startEv.ToolCallDeltas[0].ID != "call_x" {
		t.Errorf("tool-call-start: %+v", startEv)
	}

	delta := []byte(`data: {"type":"tool-call-delta","index":0,"delta":{"message":{"tool_calls":{"function":{"arguments":"\"city\":\"NYC\"}"}}}}}`)
	deltaEv, err := a.ParseSSEEvent(delta)
	if err != nil {
		t.Fatal(err)
	}
	if deltaEv == nil || len(deltaEv.ToolCallDeltas) != 1 {
		t.Fatalf("tool-call-delta: %+v", deltaEv)
	}
	if got := deltaEv.ToolCallDeltas[0].Function.Arguments; got != `"city":"NYC"}` {
		t.Errorf("tool-call-delta arguments = %q", got)
	}
}

// message-end carries finish_reason + final usage; Done=true so
// downstream formatters emit their terminator frame.
func TestCohereV2_ParseSSEEvent_MessageEndCarriesUsageAndDone(t *testing.T) {
	a := NewCohereV2()
	line := []byte(`data: {"type":"message-end","delta":{"finish_reason":"COMPLETE","usage":{"tokens":{"input_tokens":71,"output_tokens":26}}}}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatal(err)
	}
	if ev == nil || !ev.Done {
		t.Fatalf("ev = %+v, want Done=true", ev)
	}
	if ev.FinishReason != "stop" {
		t.Errorf("finish_reason = %q, want stop (mapped from COMPLETE)", ev.FinishReason)
	}
	if ev.Usage == nil || ev.Usage.InputTokens != 71 || ev.Usage.OutputTokens != 26 {
		t.Errorf("usage = %+v", ev.Usage)
	}
}

// Unknown event types (citation-start, future types) must not break the
// stream. The adapter silently skips them.
func TestCohereV2_ParseSSEEvent_UnknownEventTypeSkipped(t *testing.T) {
	a := NewCohereV2()
	line := []byte(`data: {"type":"citation-start","index":0,"delta":{}}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatal(err)
	}
	if ev != nil {
		t.Errorf("unknown event type must produce nil ev, got %+v", ev)
	}
}

func TestCohereV2_ParseSSEEvent_NonDataLine(t *testing.T) {
	a := NewCohereV2()
	ev, err := a.ParseSSEEvent([]byte("event: message-start"))
	if err != nil {
		t.Fatal(err)
	}
	if ev != nil {
		t.Errorf("non-data line should produce nil, got %+v", ev)
	}
}

func TestCohereV2_FinishReasonMapping(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"COMPLETE", "stop"},
		{"MAX_TOKENS", "length"},
		{"TOOL_CALLS", "tool_calls"},
		{"ERROR_TOXIC", "content_filter"},
		{"UNKNOWN_FUTURE", "unknown_future"},
	}
	for _, tc := range cases {
		if got := mapCohereV2FinishReason(tc.in); got != tc.want {
			t.Errorf("map(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCohereV2_Name(t *testing.T) {
	if got, want := NewCohereV2().Name(), "cohere_v2_chat"; got != want {
		t.Errorf("Name() = %q, want %q", got, want)
	}
}
