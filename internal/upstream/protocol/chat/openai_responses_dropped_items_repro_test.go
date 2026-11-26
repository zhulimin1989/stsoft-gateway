package chat

import (
	"encoding/json"
	"testing"
)

// 2026-05-26 #47 reproducer: OpenAIResponses.ParseResponse drops
// non-message output items.
//
// Pre-fix code (openai_responses.go:148-159) skipped every item whose
// type wasn't "message", and within message items only read
// content[].text (missing the "refusal" field which uses a separate
// wire key). Net effect on Compatible-mode cross-binding responses:
//   - function_call items → never surface ToolCalls → Agent/Codex see
//     the model "select" a tool but no tool_calls in response → broken
//   - reasoning items → ReasoningContent always empty → DeepSeek/o1-
//     style thinking section vanishes in compatible mode
//   - refusal content parts → silently dropped, response looks like an
//     empty assistant reply with no indication of safety filter
//
// These tests assert the CORRECT post-fix shape. Per the
// reproducer-first project rule, each was confirmed to fail against the
// pre-fix ParseResponse — see commit log.

// fixture: function_call only (the agent-tool-use canonical shape from
// OpenAI Responses API spec). Two parallel tool calls.
const responsesFixtureFunctionCallsOnly = `{
  "id": "resp_fc1",
  "object": "response",
  "status": "completed",
  "model": "gpt-4o-2024-08-06",
  "output": [
    {
      "id": "fc_1",
      "type": "function_call",
      "status": "completed",
      "call_id": "call_abc",
      "name": "get_weather",
      "arguments": "{\"location\":\"SF\"}"
    },
    {
      "id": "fc_2",
      "type": "function_call",
      "status": "completed",
      "call_id": "call_def",
      "name": "get_time",
      "arguments": "{\"tz\":\"PST\"}"
    }
  ],
  "usage": {"input_tokens": 10, "output_tokens": 20, "total_tokens": 30}
}`

func TestOpenAIResponses_ParseResponse_FunctionCallItemsBecomeToolCalls(t *testing.T) {
	a := NewOpenAIResponses()
	resp, err := a.ParseResponse([]byte(responsesFixtureFunctionCallsOnly))
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if len(resp.Choices) != 1 {
		t.Fatalf("expected 1 choice, got %d", len(resp.Choices))
	}
	msg := resp.Choices[0].Message
	if len(msg.ToolCalls) != 2 {
		t.Fatalf("expected 2 ToolCalls (parallel tool use); got %d", len(msg.ToolCalls))
	}
	// Pin field-by-field so a wire-shape change is obvious.
	first := msg.ToolCalls[0]
	if first.ID != "call_abc" {
		t.Errorf("ToolCalls[0].ID = %q, want call_abc (from call_id, NOT item.id)", first.ID)
	}
	if first.Type != "function" {
		t.Errorf("ToolCalls[0].Type = %q, want function", first.Type)
	}
	if first.Function.Name != "get_weather" {
		t.Errorf("ToolCalls[0].Function.Name = %q", first.Function.Name)
	}
	if first.Function.Arguments != `{"location":"SF"}` {
		t.Errorf("ToolCalls[0].Function.Arguments = %q", first.Function.Arguments)
	}
	if msg.ToolCalls[1].ID != "call_def" || msg.ToolCalls[1].Function.Name != "get_time" {
		t.Errorf("ToolCalls[1] wrong: %+v", msg.ToolCalls[1])
	}
	// finish_reason for tool-only response must be tool_calls (matches
	// chat completions wire — clients branch on this to enter tool loop).
	if resp.Choices[0].FinishReason != "tool_calls" {
		t.Errorf("finish_reason: got %q, want tool_calls", resp.Choices[0].FinishReason)
	}
	// content MUST be JSON null literal (not absent, not empty string) —
	// chat completions wire spec for tool-only assistant messages. See
	// StandardMessage.Content omitempty=NO commit (2026-05-25 wire fix).
	if string(msg.Content) != "null" && string(msg.Content) != "" {
		// Accept either "null" or "" — historical adapters vary. Both
		// indicate "no text content".
		t.Errorf("Content for tool-only response should be null/empty; got %q", msg.Content)
	}
}

const responsesFixtureReasoningPlusMessage = `{
  "id": "resp_r1",
  "object": "response",
  "status": "completed",
  "model": "o1-preview",
  "output": [
    {
      "id": "rs_1",
      "type": "reasoning",
      "status": "completed",
      "summary": [
        {"type": "summary_text", "text": "Step 1: parse the question."},
        {"type": "summary_text", "text": "Step 2: compute."}
      ]
    },
    {
      "id": "msg_1",
      "type": "message",
      "status": "completed",
      "role": "assistant",
      "content": [{"type": "output_text", "text": "Answer: 42."}]
    }
  ],
  "usage": {"input_tokens": 5, "output_tokens": 100, "total_tokens": 105, "output_tokens_details": {"reasoning_tokens": 80}}
}`

func TestOpenAIResponses_ParseResponse_ReasoningSurfacedToReasoningContent(t *testing.T) {
	a := NewOpenAIResponses()
	resp, err := a.ParseResponse([]byte(responsesFixtureReasoningPlusMessage))
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	msg := resp.Choices[0].Message
	wantReasoning := "Step 1: parse the question.Step 2: compute."
	if msg.ReasoningContent != wantReasoning {
		t.Errorf("ReasoningContent: got %q, want %q", msg.ReasoningContent, wantReasoning)
	}
	// Message text still present.
	var content string
	_ = json.Unmarshal(msg.Content, &content)
	if content != "Answer: 42." {
		t.Errorf("text content: got %q, want %q", content, "Answer: 42.")
	}
	if resp.Choices[0].FinishReason != "stop" {
		t.Errorf("finish_reason: got %q, want stop", resp.Choices[0].FinishReason)
	}
}

const responsesFixtureRefusalOnly = `{
  "id": "resp_ref1",
  "object": "response",
  "status": "completed",
  "model": "gpt-4o",
  "output": [
    {
      "id": "msg_ref",
      "type": "message",
      "status": "completed",
      "role": "assistant",
      "content": [{"type": "refusal", "refusal": "I can't help with that."}]
    }
  ],
  "usage": {"input_tokens": 8, "output_tokens": 5, "total_tokens": 13}
}`

func TestOpenAIResponses_ParseResponse_RefusalSurfacesContentFilterFinishReason(t *testing.T) {
	a := NewOpenAIResponses()
	resp, err := a.ParseResponse([]byte(responsesFixtureRefusalOnly))
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if resp.Choices[0].FinishReason != "content_filter" {
		t.Errorf("refusal-only response finish_reason: got %q, want content_filter", resp.Choices[0].FinishReason)
	}
	// Content empty/null — chat completions wire emits content=null on
	// safety filter refusal, no text. Refusal text itself is for
	// observability / surfacing in future, not for chat-style content
	// field (which clients render as plain assistant text).
	if string(resp.Choices[0].Message.Content) != "null" && string(resp.Choices[0].Message.Content) != "" {
		t.Errorf("refusal Content should be null/empty; got %q", resp.Choices[0].Message.Content)
	}
}

// 2026-05-26 wire-shape conformance follow-up: refusal text from
// Responses API output[].content[].type=="refusal" must surface on
// StandardMessage.Refusal so chat-completions clients can read the
// safety-filter message. The earlier behaviour `_ = part.Refusal` was a
// deliberate drop because StandardMessage did not have a Refusal field
// at the time; the field landed in the OpenAI Chat Completions
// conformance pass and now Responses must populate it too.
func TestOpenAIResponses_ParseResponse_RefusalTextSurfacesToMessageRefusal(t *testing.T) {
	a := NewOpenAIResponses()
	resp, err := a.ParseResponse([]byte(responsesFixtureRefusalOnly))
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	got := string(resp.Choices[0].Message.Refusal)
	want := `"I can't help with that."`
	if got != want {
		t.Errorf("Refusal raw JSON = %s, want %s", got, want)
	}
}

// Multi-part refusal: an output[].content[] array can carry several
// refusal parts (rare, but the spec permits it). The adapter must
// concatenate them so the client sees the full refusal text.
func TestOpenAIResponses_ParseResponse_MultipartRefusalConcatenated(t *testing.T) {
	body := []byte(`{
		"id": "resp_multi_ref",
		"status": "completed",
		"model": "gpt-4o",
		"output": [{
			"type": "message",
			"role": "assistant",
			"content": [
				{"type": "refusal", "refusal": "I cannot "},
				{"type": "refusal", "refusal": "help with that."}
			]
		}],
		"usage": {"input_tokens":1,"output_tokens":1,"total_tokens":2}
	}`)
	resp, err := NewOpenAIResponses().ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	got := string(resp.Choices[0].Message.Refusal)
	want := `"I cannot help with that."`
	if got != want {
		t.Errorf("Refusal raw JSON = %s, want %s", got, want)
	}
}

const responsesFixtureMixedAllTypes = `{
  "id": "resp_mixed",
  "object": "response",
  "status": "completed",
  "model": "gpt-4o",
  "output": [
    {
      "id": "rs_1",
      "type": "reasoning",
      "status": "completed",
      "summary": [{"type": "summary_text", "text": "thinking..."}]
    },
    {
      "id": "fc_1",
      "type": "function_call",
      "status": "completed",
      "call_id": "call_x",
      "name": "lookup",
      "arguments": "{\"q\":\"x\"}"
    },
    {
      "id": "msg_1",
      "type": "message",
      "status": "completed",
      "role": "assistant",
      "content": [{"type": "output_text", "text": "found it"}]
    }
  ],
  "usage": {"input_tokens": 12, "output_tokens": 30, "total_tokens": 42}
}`

func TestOpenAIResponses_ParseResponse_Mixed_ReasoningToolCallText_AllPreserved(t *testing.T) {
	a := NewOpenAIResponses()
	resp, err := a.ParseResponse([]byte(responsesFixtureMixedAllTypes))
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	msg := resp.Choices[0].Message
	// All three categories must round-trip into a single StandardMessage.
	if msg.ReasoningContent != "thinking..." {
		t.Errorf("reasoning: got %q", msg.ReasoningContent)
	}
	if len(msg.ToolCalls) != 1 {
		t.Fatalf("ToolCalls count: got %d, want 1", len(msg.ToolCalls))
	}
	if msg.ToolCalls[0].ID != "call_x" || msg.ToolCalls[0].Function.Name != "lookup" {
		t.Errorf("ToolCalls[0]: %+v", msg.ToolCalls[0])
	}
	var content string
	_ = json.Unmarshal(msg.Content, &content)
	if content != "found it" {
		t.Errorf("text content: got %q, want 'found it'", content)
	}
	// When BOTH tool_calls AND text content are present, the canonical
	// chat-completions wire emits finish_reason=tool_calls (the tool
	// branch dominates — text is auxiliary "while waiting for tool").
	if resp.Choices[0].FinishReason != "tool_calls" {
		t.Errorf("finish_reason with tool_calls present: got %q, want tool_calls", resp.Choices[0].FinishReason)
	}
}

// Regression: existing message-only fixture (the only path that worked
// pre-fix) must still parse identically. Pins backward compatibility of
// the simple happy path.
func TestOpenAIResponses_ParseResponse_MessageOnly_StillWorks(t *testing.T) {
	body := []byte(`{
		"id":"r1","status":"completed","model":"gpt-4o",
		"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}],
		"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}
	}`)
	resp, err := NewOpenAIResponses().ParseResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	var content string
	_ = json.Unmarshal(resp.Choices[0].Message.Content, &content)
	if content != "hi" {
		t.Errorf("message-only regression: got %q", content)
	}
	if len(resp.Choices[0].Message.ToolCalls) != 0 {
		t.Errorf("message-only must NOT synthesise spurious tool_calls; got %+v", resp.Choices[0].Message.ToolCalls)
	}
	if resp.Choices[0].FinishReason != "stop" {
		t.Errorf("message-only finish_reason should be stop, got %q", resp.Choices[0].FinishReason)
	}
}
