package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWriteOpenAIStream_DefaultSpecDoesNotInjectMalformedFirstChunk(t *testing.T) {
	rec := httptest.NewRecorder()
	sc := Scenario{
		StatusCode: 200,
		Usage:      &UsageSpec{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5},
		Stream: &StreamSpec{
			Chunks: []StreamChunk{
				{Type: "delta", Content: "hello"},
				{Type: "done"},
			},
		},
	}

	writeOpenAIStream(rec, sc, "gpt-4o", "stop")

	body := rec.Body.String()
	if strings.Contains(body, "{malformed-json}") {
		t.Fatalf("default stream must not inject malformed chunk: %q", body)
	}
	if !strings.Contains(body, `"content":"hello"`) {
		t.Fatalf("expected normal first delta chunk, got %q", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("expected terminal [DONE], got %q", body)
	}
}

func TestWriteOpenAIStream_AllowsExplicitMalformedChunkAtZero(t *testing.T) {
	rec := httptest.NewRecorder()
	at := 0
	sc := Scenario{
		StatusCode: 200,
		Stream: &StreamSpec{
			MalformedChunkAt: &at,
			Chunks: []StreamChunk{
				{Type: "delta", Content: "hello"},
				{Type: "done"},
			},
		},
	}

	writeOpenAIStream(rec, sc, "gpt-4o", "stop")

	if !strings.Contains(rec.Body.String(), "{malformed-json}") {
		t.Fatalf("explicit malformed_chunk_at=0 must corrupt first chunk, got %q", rec.Body.String())
	}
}

// TestWriteOpenAIStream_ToolCallDeltaWire — per OpenAI OpenAPI
// ChatCompletionMessageToolCallChunk schema:
//
//	first chunk: {index, id, type:"function", function:{name, arguments:""}}
//	following:   {index, function:{arguments:"<fragment>"}}
//	done chunk:  finish_reason="tool_calls"
//
// Real OpenAI server splits tool call arguments across many small chunks; the
// client must accumulate arguments fragments and parse the joined string as
// JSON at the end. The mockllm fixture supports this via Type:"tool_call_delta"
// chunks.
func TestWriteOpenAIStream_ToolCallDeltaWire(t *testing.T) {
	rec := httptest.NewRecorder()
	sc := Scenario{
		StatusCode: 200,
		Usage:      &UsageSpec{PromptTokens: 5, CompletionTokens: 3, TotalTokens: 8},
		Stream: &StreamSpec{
			Chunks: []StreamChunk{
				{Type: "tool_call_delta", ToolIndex: 0, ToolID: "call_abc", ToolName: "get_weather", ToolArgsFragment: ""},
				{Type: "tool_call_delta", ToolIndex: 0, ToolArgsFragment: "{\"ci"},
				{Type: "tool_call_delta", ToolIndex: 0, ToolArgsFragment: "ty\":\"To"},
				{Type: "tool_call_delta", ToolIndex: 0, ToolArgsFragment: "kyo\"}"},
				{Type: "done"},
			},
		},
	}

	writeOpenAIStream(rec, sc, "gpt-4o", "tool_calls")

	body := rec.Body.String()

	// 1. First chunk must include id + type:"function" + function.name + empty arguments
	if !strings.Contains(body, `"id":"call_abc"`) {
		t.Fatalf("first chunk missing tool id, body=%q", body)
	}
	if !strings.Contains(body, `"type":"function"`) {
		t.Fatalf("first chunk missing type=function, body=%q", body)
	}
	if !strings.Contains(body, `"name":"get_weather"`) {
		t.Fatalf("first chunk missing function.name, body=%q", body)
	}

	// 2. Following chunks must NOT repeat id / name (per OpenAI wire spec); they
	//    only carry function.arguments fragments.
	idCount := strings.Count(body, `"id":"call_abc"`)
	if idCount != 1 {
		t.Fatalf("id should appear only on first tool chunk, got %d occurrences in %q", idCount, body)
	}

	// 3. Accumulating function.arguments across all SSE frames must produce
	//    valid JSON {"city":"Tokyo"} — this is the contract a real SDK relies on.
	var accumulated bytes.Buffer
	scanner := bytes.Split([]byte(body), []byte("\n\n"))
	for _, frame := range scanner {
		s := bytes.TrimPrefix(frame, []byte("data: "))
		if len(s) == 0 || bytes.Equal(s, []byte("[DONE]")) {
			continue
		}
		var env struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Index    int `json:"index"`
						Function struct {
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(s, &env); err != nil {
			continue
		}
		for _, c := range env.Choices {
			for _, tc := range c.Delta.ToolCalls {
				accumulated.WriteString(tc.Function.Arguments)
			}
		}
	}
	args := accumulated.String()
	if args != `{"city":"Tokyo"}` {
		t.Fatalf("accumulated arguments mismatch: got %q want %q", args, `{"city":"Tokyo"}`)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(args), &parsed); err != nil {
		t.Fatalf("accumulated arguments not valid JSON: %v (%q)", err, args)
	}

	// 4. Done frame must emit finish_reason=tool_calls
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) {
		t.Fatalf("done frame must emit finish_reason=tool_calls, body=%q", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("expected terminal [DONE] frame, body=%q", body)
	}
}

// TestWriteAnthropicStream_ToolUseWire — per docs.anthropic.com messages-streaming:
//
//	event: message_start
//	event: content_block_start { content_block: { type: "tool_use", id, name, input: {} } }
//	event: content_block_delta  { delta: { type: "input_json_delta", partial_json: "..." } } × N
//	event: content_block_stop
//	event: message_delta        { delta: { stop_reason: "tool_use" }, usage: { output_tokens } }
//	event: message_stop
//
// Notes:
//   - content_block_start carries a placeholder `input: {}` empty object.
//     Real Anthropic does not progressively fill the object; clients must
//     accumulate partial_json strings across multiple input_json_delta frames
//     and JSON.parse the final string. BUG-FC-001 was about a gateway that
//     mistakenly emitted Arguments:"{}" on placeholder and then appended
//     partial_json, producing invalid JSON like {}{"city":"Tokyo"}.
func TestWriteAnthropicStream_ToolUseWire(t *testing.T) {
	rec := httptest.NewRecorder()
	sc := Scenario{
		StatusCode: 200,
		Usage:      &UsageSpec{PromptTokens: 7, CompletionTokens: 9, TotalTokens: 16},
	}
	writeAnthropicStreamTool(rec, sc, "claude-sonnet-4-6", "get_weather")

	body := rec.Body.String()

	// 1. Required wire events present in order
	required := []string{
		"event: message_start",
		"event: content_block_start",
		"event: content_block_delta",
		"event: content_block_stop",
		"event: message_delta",
		"event: message_stop",
	}
	idx := 0
	for _, ev := range required {
		i := strings.Index(body[idx:], ev)
		if i < 0 {
			t.Fatalf("missing wire event %q in order, body=%q", ev, body)
		}
		idx += i + len(ev)
	}

	// 2. content_block_start has tool_use with id + name + empty input placeholder
	if !strings.Contains(body, `"type":"tool_use"`) {
		t.Fatalf("missing tool_use in content_block_start, body=%q", body)
	}
	if !strings.Contains(body, `"name":"get_weather"`) {
		t.Fatalf("missing tool name, body=%q", body)
	}
	if !strings.Contains(body, `"input":{}`) {
		t.Fatalf("content_block_start must carry empty input placeholder {}, body=%q", body)
	}

	// 3. Accumulating partial_json across all input_json_delta frames must
	//    produce valid JSON {"city":"Tokyo"} — the real contract.
	var accumulated bytes.Buffer
	for _, frame := range strings.Split(body, "\n\n") {
		// keep only data: lines that don't include literal placeholder
		lines := strings.Split(frame, "\n")
		for _, ln := range lines {
			if !strings.HasPrefix(ln, "data: ") {
				continue
			}
			payload := strings.TrimPrefix(ln, "data: ")
			var env struct {
				Type  string `json:"type"`
				Delta struct {
					Type        string `json:"type"`
					PartialJSON string `json:"partial_json"`
				} `json:"delta"`
			}
			if err := json.Unmarshal([]byte(payload), &env); err != nil {
				continue
			}
			if env.Type == "content_block_delta" && env.Delta.Type == "input_json_delta" {
				accumulated.WriteString(env.Delta.PartialJSON)
			}
		}
	}
	args := accumulated.String()
	if args != `{"city":"Tokyo"}` {
		t.Fatalf("accumulated partial_json mismatch: got %q want %q", args, `{"city":"Tokyo"}`)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(args), &parsed); err != nil {
		t.Fatalf("accumulated partial_json not valid JSON: %v (%q)", err, args)
	}

	// 4. message_delta stop_reason=tool_use
	if !strings.Contains(body, `"stop_reason":"tool_use"`) {
		t.Fatalf("message_delta must carry stop_reason=tool_use, body=%q", body)
	}
}

func TestWriteOpenAIStream_FinishCommentAndDoneMarker(t *testing.T) {
	rec := httptest.NewRecorder()
	sc := Scenario{
		StatusCode: 200,
		Stream: &StreamSpec{
			Chunks: []StreamChunk{
				{Type: "delta", Content: "hi"},
				{Type: "finish"},
				{Type: "comment", Content: "keepalive"},
				{Type: "comment"},
				{Type: "done_marker"},
			},
		},
	}
	writeOpenAIStream(rec, sc, "gpt-4o", "stop")
	body := rec.Body.String()
	if !strings.Contains(body, `"finish_reason":"stop"`) {
		t.Fatalf("finish chunk missing finish_reason: %q", body)
	}
	if strings.Count(body, "data: [DONE]") != 1 {
		t.Fatalf("want exactly one [DONE] from done_marker, got %q", body)
	}
	if !strings.Contains(body, ": keepalive\n\n") {
		t.Fatalf("want SSE comment heartbeats, got %q", body)
	}
}

func TestWriteOpenAIStream_HangAfterChunkStopsFurtherFrames(t *testing.T) {
	rec := httptest.NewRecorder()
	hangAt := 0
	sc := Scenario{
		StatusCode: 200,
		Stream: &StreamSpec{
			HangAfterChunk: &hangAt,
			HangForMs:      1,
			Chunks: []StreamChunk{
				{Type: "delta", Content: "hi"},
				{Type: "usage"},
				{Type: "done"},
			},
		},
	}
	writeOpenAIStream(rec, sc, "gpt-4o", "stop")
	body := rec.Body.String()
	if !strings.Contains(body, `"content":"hi"`) {
		t.Fatalf("expected first delta, got %q", body)
	}
	if strings.Contains(body, `"usage"`) || strings.Contains(body, "[DONE]") {
		t.Fatalf("hang_after_chunk must not emit later frames: %q", body)
	}
}
