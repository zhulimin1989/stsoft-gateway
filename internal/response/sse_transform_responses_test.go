package response

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// Test audit #28: SSETransformWriter.formatEvents() has a Responses-formatter
// special-case branch that wires per-stream ResponsesSSEState into
// FormatEventWithState. The pre-existing sse_transform_test.go only exercises
// OpenAI / Anthropic formatters, leaving the stateful Responses path uncovered
// at the transform layer. The tests below drive a real *ResponsesFormatter
// through SSETransformWriter so:
//   - the type-assertion branch is hit (not the fallback FormatEvent loop)
//   - multi-chunk state is reused across Write() calls (tool accumulators)
//   - the wire shape matches what ResponsesFormatter.FormatEventWithState emits
//   - InjectFinalUsageIfNeeded routes through the same stateful path

// TestSSETransformWriter_ResponsesFormatter_TextDelta verifies the writer
// routes events through FormatEventWithState and emits the
// response.output_text.delta envelope on a single text chunk.
func TestSSETransformWriter_ResponsesFormatter_TextDelta(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewResponsesFormatter()

	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	line := `data: {"object":"response","id":"resp_1","choices":[{"index":0,"delta":{"content":"hello"}}]}`
	if _, err := tw.Write([]byte(line)); err != nil {
		t.Fatalf("write text delta: %v", err)
	}

	body := rec.Body.String()
	if body == "" {
		t.Fatal("expected non-empty Responses-formatted body")
	}
	for _, token := range []string{
		`"type":"response.output_text.delta"`,
		`"response_id":"resp_1"`,
		`"delta":"hello"`,
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("expected Responses body to contain %q, got %s", token, body)
		}
	}
	// B-01 (2026-05-23 P-76): first chunk now emits the full lifecycle
	// envelope opener (response.created → in_progress → output_item.added →
	// content_part.added) before output_text.delta. Codex CLI / openai-python
	// ≥1.40 require these to be present in order; previously their absence
	// made deltas silently dropped with `OutputTextDelta without active item`.
	if !strings.HasPrefix(body, "event: response.created\n") {
		t.Fatalf("expected first envelope event to be response.created, got prefix: %.200q", body)
	}
	// Lifecycle events present in order before delta:
	wantPrefixOrder := []string{
		"event: response.created",
		"event: response.in_progress",
		"event: response.output_item.added",
		"event: response.content_part.added",
		"event: response.output_text.delta",
	}
	cursor := 0
	for _, wantEv := range wantPrefixOrder {
		idx := strings.Index(body[cursor:], wantEv)
		if idx < 0 {
			t.Fatalf("missing or out-of-order envelope event %q after cursor=%d; body:\n%s", wantEv, cursor, body)
		}
		cursor += idx + len(wantEv)
	}
	if !strings.HasSuffix(body, "\n\n") {
		t.Fatalf("expected body to end with double newline, got %q", body)
	}
}

// TestSSETransformWriter_ResponsesFormatter_ToolCall_StateAcrossChunks is the
// regression for the stateful-streaming branch: tool_call partial JSON must
// accumulate across multiple Write() calls (different SSE chunks), with
// response.output_item.added emitted exactly once and
// response.function_call_arguments.delta emitted on every chunk that carries
// non-empty arguments. If the transform layer ever drops the state pointer
// (i.e. accidentally routes through stateless FormatEvent), the second
// chunk would re-emit .added or drop the delta entirely — this test catches
// both regressions.
func TestSSETransformWriter_ResponsesFormatter_ToolCall_StateAcrossChunks(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewResponsesFormatter()

	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	// Chunk 1: first tool_call delta with ID + Name + partial args. This
	// should emit response.output_item.added + arguments.delta.
	first := `data: {"object":"response","id":"resp_2","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_x","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"a"}}]}}]}`
	if _, err := tw.Write([]byte(first)); err != nil {
		t.Fatalf("write tool chunk 1: %v", err)
	}

	// Chunk 2: continuation of args only — must NOT re-emit .added; must
	// emit a second arguments.delta. This is the load-bearing assertion
	// for state being reused across Write() calls.
	second := `data: {"object":"response","id":"resp_2","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"bc\"}"}}]}}]}`
	if _, err := tw.Write([]byte(second)); err != nil {
		t.Fatalf("write tool chunk 2: %v", err)
	}

	body := rec.Body.String()
	addedCount := strings.Count(body, `"type":"response.output_item.added"`)
	if addedCount != 1 {
		t.Fatalf("expected exactly one response.output_item.added (state reused across chunks), got %d in body:\n%s", addedCount, body)
	}
	deltaCount := strings.Count(body, `"type":"response.function_call_arguments.delta"`)
	if deltaCount != 2 {
		t.Fatalf("expected two arguments.delta frames (one per chunk), got %d in body:\n%s", deltaCount, body)
	}
	// First delta carries the first partial fragment, second delta carries
	// the continuation. Both must reference the same item_id (fc_call_x)
	// — i.e. the accumulator survived between Write() calls.
	if !strings.Contains(body, `"item_id":"fc_call_x"`) {
		t.Fatalf("expected item_id derived from call_id 'call_x', got %s", body)
	}
	if !strings.Contains(body, `"delta":"{\"q\":\"a"`) {
		t.Fatalf("expected first args fragment in body, got %s", body)
	}
	if !strings.Contains(body, `"delta":"bc\"}"`) {
		t.Fatalf("expected second args fragment in body, got %s", body)
	}
	// .added should appear before the first .delta in stream order.
	addedIdx := strings.Index(body, `"type":"response.output_item.added"`)
	firstDeltaIdx := strings.Index(body, `"type":"response.function_call_arguments.delta"`)
	if addedIdx < 0 || firstDeltaIdx < 0 || addedIdx > firstDeltaIdx {
		t.Fatalf("expected output_item.added before first arguments.delta, got body:\n%s", body)
	}
}

// TestSSETransformWriter_ResponsesFormatter_CompletedWithToolDone covers the
// terminal envelope: when a usage-bearing chunk arrives after tool deltas,
// the formatter must emit arguments.done frames for every accumulated tool
// call followed by a response.completed frame that includes the assembled
// function_call output items. This validates that SSEState.Responses is the
// same instance from the tool deltas onward — if state were re-initialised
// per chunk, the .done frames would be empty.
func TestSSETransformWriter_ResponsesFormatter_CompletedWithToolDone(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewResponsesFormatter()

	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	// Accumulate a tool call across one chunk.
	toolLine := `data: {"object":"response","id":"resp_3","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_y","type":"function","function":{"name":"search","arguments":"{\"q\":\"go\"}"}}]}}]}`
	if _, err := tw.Write([]byte(toolLine)); err != nil {
		t.Fatalf("write tool chunk: %v", err)
	}
	// Terminal usage chunk — should fold accumulated tool into completed
	// output[] and emit arguments.done.
	usageLine := `data: {"object":"response","id":"resp_3","model":"gpt-4o","usage":{"prompt_tokens":7,"completion_tokens":4,"total_tokens":11}}`
	if _, err := tw.Write([]byte(usageLine)); err != nil {
		t.Fatalf("write usage chunk: %v", err)
	}

	body := rec.Body.String()
	if !strings.Contains(body, `"type":"response.function_call_arguments.done"`) {
		t.Fatalf("expected arguments.done frame on completion, got %s", body)
	}
	if !strings.Contains(body, `"type":"response.completed"`) {
		t.Fatalf("expected response.completed frame, got %s", body)
	}
	// arguments.done must contain the full assembled args string.
	if !strings.Contains(body, `"arguments":"{\"q\":\"go\"}"`) {
		t.Fatalf("expected fully assembled args in done frame, got %s", body)
	}
	// response.completed envelope should reflect the assembled function_call
	// item — confirms buildCompleted received the same state.Tools map.
	doneIdx := strings.Index(body, `"type":"response.function_call_arguments.done"`)
	completedIdx := strings.Index(body, `"type":"response.completed"`)
	if doneIdx < 0 || completedIdx < 0 || doneIdx > completedIdx {
		t.Fatalf("expected arguments.done before response.completed, got %s", body)
	}

	// Pull the completed envelope out and verify it carries the function_call
	// item assembled from state.Tools. The frame layout is
	// `data: {...}\n\n`, so trim the data: prefix and trailing newlines.
	completedFrame := body[completedIdx:]
	// Strip the leading `"type":"response.completed"` JSON prefix back to
	// the enclosing `data: { ... }\n\n` boundary so we can json-parse it.
	frameStart := strings.LastIndex(body[:completedIdx], "data: ")
	if frameStart < 0 {
		t.Fatalf("could not find data: boundary before completed envelope, body=%s", body)
	}
	frameEnd := strings.Index(completedFrame, "\n\n")
	if frameEnd < 0 {
		t.Fatalf("could not find frame terminator after completed envelope, body=%s", body)
	}
	completedJSON := body[frameStart+len("data: ") : completedIdx+frameEnd]
	var parsed struct {
		Type     string `json:"type"`
		Response struct {
			ID     string `json:"id"`
			Object string `json:"object"`
			Status string `json:"status"`
			Output []struct {
				Type      string `json:"type"`
				CallID    string `json:"call_id"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"output"`
			Usage struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
				TotalTokens  int `json:"total_tokens"`
			} `json:"usage"`
		} `json:"response"`
	}
	if err := json.Unmarshal([]byte(completedJSON), &parsed); err != nil {
		t.Fatalf("parse completed envelope: %v\nbody=%s", err, completedJSON)
	}
	if parsed.Type != "response.completed" {
		t.Fatalf("expected completed type, got %q", parsed.Type)
	}
	if parsed.Response.Status != "completed" {
		t.Fatalf("expected response.status=completed, got %q", parsed.Response.Status)
	}
	if parsed.Response.Usage.InputTokens != 7 || parsed.Response.Usage.OutputTokens != 4 {
		t.Fatalf("expected usage{input=7,output=4}, got %+v", parsed.Response.Usage)
	}
	var foundFC bool
	for _, item := range parsed.Response.Output {
		if item.Type == "function_call" && item.CallID == "call_y" && item.Name == "search" && item.Arguments == `{"q":"go"}` {
			foundFC = true
		}
	}
	if !foundFC {
		t.Fatalf("expected function_call item with assembled args in completed envelope, got %+v", parsed.Response.Output)
	}
}

func TestSSETransformWriter_ResponsesFormatter_EmulatedBackfillsFinalToolCallLifecycle(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewResponsesFormatter()
	rc := &model.RequestContext{
		ResponseContract: model.ResponseContractResponses,
		ResponsesMode:    model.ResponsesModeEmulated,
		InboundProtocol:  "responses",
		UpstreamModel:    "glm-4.7",
	}
	tw := NewSSETransformWriter(rec, parser, formatter, rc)

	output, fallback := tw.formatEvents([]*model.StandardStreamEvent{{
		ID:    "resp_glm_final_tool",
		Model: "glm-4.7",
		CompletedToolCalls: []model.ToolCall{{
			ID:   "call_final",
			Type: "function",
			Function: model.FunctionCall{
				Name:      "lookup_weather",
				Arguments: `{"city":"SF"}`,
			},
		}},
		Usage: &model.StandardUsage{InputTokens: 9, OutputTokens: 4, TotalTokens: 13},
	}})
	if fallback {
		t.Fatal("responses emulated formatting must not fall back to raw SSE")
	}
	if _, err := rec.Write(output.Bytes()); err != nil {
		t.Fatalf("write formatted output: %v", err)
	}

	body := rec.Body.String()
	wantOrder := []string{
		"event: response.created",
		"event: response.in_progress",
		`"type":"response.output_item.added"`,
		`"type":"response.function_call_arguments.delta"`,
		`"type":"response.function_call_arguments.done"`,
		`"type":"response.output_item.done"`,
		`"type":"response.completed"`,
	}
	cursor := 0
	for _, want := range wantOrder {
		idx := strings.Index(body[cursor:], want)
		if idx < 0 {
			t.Fatalf("missing or out-of-order %q after cursor=%d; body:\n%s", want, cursor, body)
		}
		cursor += idx + len(want)
	}
	for _, want := range []string{
		`"id":"fc_call_final"`,
		`"call_id":"call_final"`,
		`"name":"lookup_weather"`,
		`"delta":"{\"city\":\"SF\"}"`,
		`"arguments":"{\"city\":\"SF\"}"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected final tool lifecycle payload %q in body:\n%s", want, body)
		}
	}

	completedIdx := strings.Index(body, `"type":"response.completed"`)
	frameStart := strings.LastIndex(body[:completedIdx], "data: ")
	if frameStart < 0 {
		t.Fatalf("could not find completed data frame boundary, body=%s", body)
	}
	frameEnd := strings.Index(body[completedIdx:], "\n\n")
	if frameEnd < 0 {
		t.Fatalf("could not find completed frame terminator, body=%s", body)
	}
	completedJSON := body[frameStart+len("data: ") : completedIdx+frameEnd]
	var parsed struct {
		Response struct {
			ID    string `json:"id"`
			Usage struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
				TotalTokens  int `json:"total_tokens"`
			} `json:"usage"`
		} `json:"response"`
	}
	if err := json.Unmarshal([]byte(completedJSON), &parsed); err != nil {
		t.Fatalf("parse completed envelope: %v\nbody=%s", err, completedJSON)
	}
	if parsed.Response.ID != "resp_glm_final_tool" {
		t.Fatalf("completed response.id=%q want resp_glm_final_tool", parsed.Response.ID)
	}
	if parsed.Response.Usage.InputTokens != 9 || parsed.Response.Usage.OutputTokens != 4 || parsed.Response.Usage.TotalTokens != 13 {
		t.Fatalf("completed usage=%+v want 9/4/13", parsed.Response.Usage)
	}
}

func TestSSETransformWriter_ResponsesFormatter_InvalidToolFinalizationFailsResponse(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewResponsesFormatter()

	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	toolLine := `data: {"object":"response","id":"resp_bad","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_bad","type":"function","function":{"name":"broken","arguments":"{\"unterminated\""}}]}}]}`
	if _, err := tw.Write([]byte(toolLine)); err != nil {
		t.Fatalf("write invalid tool chunk: %v", err)
	}
	if err := tw.FinalizeSSEStream(); err != nil {
		t.Fatalf("FinalizeSSEStream: %v", err)
	}

	body := rec.Body.String()
	if !strings.Contains(body, `"type":"response.failed"`) {
		t.Fatalf("expected response.failed invalid marker, got %s", body)
	}
	if !strings.Contains(body, `"code":"invalid_tool_call"`) || !strings.Contains(body, `"reason":"invalid_json_arguments"`) {
		t.Fatalf("expected invalid tool details in failure frame, got %s", body)
	}
	for _, forbidden := range []string{
		`"type":"response.function_call_arguments.done"`,
		`"type":"response.completed"`,
		`"type":"function_call","status":"completed"`,
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("invalid tool arguments must not complete via %q; body:\n%s", forbidden, body)
		}
	}
}

// TestSSETransformWriter_ResponsesFormatter_InjectFinalUsage verifies that
// the synthetic-usage injection path also routes through the Responses
// stateful branch, so when upstream omits the final usage frame the
// gateway-emitted response.completed envelope still carries token counters
// from rc. Also asserts no fallback-passthrough occurred (the formatter
// did not return an error).
func TestSSETransformWriter_ResponsesFormatter_InjectFinalUsage(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewResponsesFormatter()
	rc := &model.RequestContext{
		UpstreamModel: "gpt-4o",
		InputTokens:   11,
		OutputTokens:  6,
		TotalTokens:   17,
	}

	tw := NewSSETransformWriter(rec, parser, formatter, rc)
	// Drive a single text chunk so state.LastID / OutputText get populated.
	line := `data: {"object":"response","id":"resp_4","model":"gpt-4o","choices":[{"index":0,"delta":{"content":"world"}}]}`
	if _, err := tw.Write([]byte(line)); err != nil {
		t.Fatalf("write text chunk: %v", err)
	}
	if err := tw.InjectFinalUsageIfNeeded(); err != nil {
		t.Fatalf("inject final usage: %v", err)
	}

	body := rec.Body.String()
	if !strings.Contains(body, `"type":"response.output_text.delta"`) {
		t.Fatalf("expected text delta in body, got %s", body)
	}
	if !strings.Contains(body, `"type":"response.completed"`) {
		t.Fatalf("expected synthetic response.completed envelope, got %s", body)
	}
	if !strings.Contains(body, `"input_tokens":11`) || !strings.Contains(body, `"output_tokens":6`) {
		t.Fatalf("expected usage from rc baseline in injected envelope, got %s", body)
	}
}

// TestSSETransformWriter_ResponsesFormatter_NonDataLine confirms that the
// Responses-formatter branch still honours passthrough on unparseable chunks.
// The parser returns (nil, nil), the converter short-circuits with nil
// events, and the writer falls back to writing the raw bytes unmodified —
// just like the OpenAI/Anthropic formatters do.
func TestSSETransformWriter_ResponsesFormatter_NonDataLine(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewResponsesFormatter()

	tw := NewSSETransformWriter(rec, parser, formatter, nil)
	if _, err := tw.Write([]byte(": keep-alive")); err != nil {
		t.Fatalf("write keepalive: %v", err)
	}
	if got := rec.Body.String(); got != ": keep-alive" {
		t.Fatalf("expected passthrough of keepalive line, got %q", got)
	}
}

func TestSSETransformWriter_ResponsesBridge_OpenAIChatRoleOnlyFrameIsRecognizedNoop(t *testing.T) {
	tw, rec := newResponsesBridgeTransformWriter()

	roleOnly := []byte(`data: {"id":"chatcmpl_noop","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}` + "\n\n")
	if _, err := tw.Write(roleOnly); err != nil {
		t.Fatalf("role-only chat chunk must be a recognized no-op, got %v", err)
	}
	if got := rec.Body.String(); got != "" {
		t.Fatalf("recognized no-op must not emit downstream Responses frames, got %q", got)
	}
}

func TestSSETransformWriter_ResponsesBridge_OpenAIChatEmptyDeltaFrameIsRecognizedNoop(t *testing.T) {
	tw, rec := newResponsesBridgeTransformWriter()

	emptyDelta := []byte(`data: {"id":"chatcmpl_noop","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":null}]}` + "\n\n")
	if _, err := tw.Write(emptyDelta); err != nil {
		t.Fatalf("empty-delta chat chunk must be a recognized no-op, got %v", err)
	}
	if got := rec.Body.String(); got != "" {
		t.Fatalf("recognized no-op must not emit downstream Responses frames, got %q", got)
	}
}

func TestSSETransformWriter_ResponsesBridge_KimiLikeStreamCompletesAfterNoopAndChoiceUsage(t *testing.T) {
	tw, rec := newResponsesBridgeTransformWriter()

	frames := []string{
		`data: {"id":"chatcmpl_kimi","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_kimi","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{"reasoning_content":"The"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_kimi","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{"reasoning_content":" user"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_kimi","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_kimi","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{"content":"!"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_kimi","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{},"finish_reason":"stop","usage":{"prompt_tokens":9,"completion_tokens":34,"total_tokens":43,"completion_tokens_details":{"reasoning_tokens":23}}}]}`,
		`data: [DONE]`,
	}
	for i, frame := range frames {
		if _, err := tw.Write([]byte(frame + "\n\n")); err != nil {
			t.Fatalf("write Kimi-like frame %d: %v\nframe=%s", i, err, frame)
		}
	}
	if err := tw.FinalizeSSEStream(); err != nil {
		t.Fatalf("FinalizeSSEStream: %v", err)
	}
	if err := tw.InjectFinalCompletedIfNeeded(); err != nil {
		t.Fatalf("InjectFinalCompletedIfNeeded: %v", err)
	}

	body := rec.Body.String()
	// Reasoning item fully closes (summary_text.done) BEFORE the message item's
	// second output_item.added — matching real OpenAI's "finalize reasoning,
	// then open next item" lifecycle (openai/codex#16801). Pre-fix the message
	// added + text deltas were interleaved ahead of reasoning_summary_text.done.
	assertOrderedSubstrings(t, body,
		"event: response.created",
		"event: response.in_progress",
		`"type":"response.output_item.added"`, // reasoning
		`"type":"response.reasoning_summary_text.delta"`,
		`"type":"response.reasoning_summary_text.done"`, // reasoning closes first
		`"type":"response.output_item.added"`,           // message opens after
		`"type":"response.content_part.added"`,
		`"type":"response.output_text.delta"`,
		`"type":"response.output_text.done"`,
		`"type":"response.content_part.done"`,
		`"type":"response.output_item.done"`,
		`"type":"response.completed"`,
	)
	if strings.Contains(body, `"delta":""`) {
		t.Fatalf("recognized no-op must not emit empty text deltas, body:\n%s", body)
	}
	if strings.Count(body, `"type":"response.completed"`) != 1 {
		t.Fatalf("expected exactly one response.completed, body:\n%s", body)
	}
	completedIdx := strings.Index(body, `"type":"response.completed"`)
	frameStart := strings.LastIndex(body[:completedIdx], "data: ")
	if frameStart < 0 {
		t.Fatalf("could not find completed data frame boundary, body=%s", body)
	}
	frameEnd := strings.Index(body[completedIdx:], "\n\n")
	if frameEnd < 0 {
		t.Fatalf("could not find completed frame terminator, body=%s", body)
	}
	completedJSON := body[frameStart+len("data: ") : completedIdx+frameEnd]
	var parsed struct {
		Response struct {
			Usage struct {
				InputTokens         int `json:"input_tokens"`
				OutputTokens        int `json:"output_tokens"`
				TotalTokens         int `json:"total_tokens"`
				OutputTokensDetails struct {
					ReasoningTokens int `json:"reasoning_tokens"`
				} `json:"output_tokens_details"`
			} `json:"usage"`
		} `json:"response"`
	}
	if err := json.Unmarshal([]byte(completedJSON), &parsed); err != nil {
		t.Fatalf("parse completed envelope: %v\nbody=%s", err, completedJSON)
	}
	if parsed.Response.Usage.InputTokens != 9 || parsed.Response.Usage.OutputTokens != 34 || parsed.Response.Usage.TotalTokens != 43 {
		t.Fatalf("completed usage=%+v want 9/34/43", parsed.Response.Usage)
	}
	if got := parsed.Response.Usage.OutputTokensDetails.ReasoningTokens; got != 23 {
		t.Fatalf("completed reasoning_tokens=%d want 23", got)
	}
}

func TestSSETransformWriter_ResponsesBridge_UnknownFrameStillFailsClosed(t *testing.T) {
	tw, rec := newResponsesBridgeTransformWriter()

	_, err := tw.Write([]byte("event: upstream-debug\n\n"))
	if err == nil {
		t.Fatal("unknown non-control frame must fail closed")
	}
	if !strings.Contains(err.Error(), "stream_frame_unrecognized") {
		t.Fatalf("unknown frame should report stream_frame_unrecognized, got %v", err)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("unknown bridge frame must not passthrough bytes, got %q", rec.Body.String())
	}
}

func newResponsesBridgeTransformWriter() (*SSETransformWriter, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	rc := &model.RequestContext{
		ResponseContract: model.ResponseContractResponses,
		ResponsesMode:    model.ResponsesModeEmulated,
		InboundProtocol:  bindingspec.InboundResponses,
		UpstreamModel:    "kimi-k2.7-code",
	}
	tw := NewSSETransformWriterWithPolicy(rec, &namedFailingSSEParser{name: "openai_chat"}, NewResponsesFormatter(), rc, ResponseTransformPolicy{
		InboundProtocol:  bindingspec.InboundResponses,
		OutboundProtocol: bindingspec.OutboundOpenAI,
		BridgeKind:       bindingspec.BridgeResponsesToChat,
	})
	return tw, rec
}

// parseResponsesDataFrames extracts every `data: {json}` payload from a
// transformed Responses SSE body as decoded maps (skips `[DONE]`).
func parseResponsesDataFrames(t *testing.T, body string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if payload == "[DONE]" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(payload), &m); err != nil {
			t.Fatalf("decode data frame %q: %v", payload, err)
		}
		out = append(out, m)
	}
	return out
}

// Bug A regression: when a thinking model emits a reasoning item followed by a
// message item, each output item must get a DISTINCT, monotonically increasing
// output_index (reasoning=0, message=1). Pre-fix, reasoning hardcoded 0 and the
// message reused event.OutputIndex (=choice.Index=0), so both collided at 0 and
// real Codex 0.141 logged `OutputTextDelta without active item` (the message's
// text deltas referenced an index whose item was already closed by the
// reasoning output_item.done).
func TestSSETransformWriter_ResponsesBridge_ReasoningAndMessageGetDistinctOutputIndex(t *testing.T) {
	tw, rec := newResponsesBridgeTransformWriter()

	frames := []string{
		`data: {"id":"chatcmpl_idx","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_idx","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{"reasoning_content":"thinking"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_idx","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_idx","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{},"finish_reason":"stop","usage":{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12}}]}`,
		`data: [DONE]`,
	}
	for i, frame := range frames {
		if _, err := tw.Write([]byte(frame + "\n\n")); err != nil {
			t.Fatalf("write frame %d: %v", i, err)
		}
	}
	if err := tw.FinalizeSSEStream(); err != nil {
		t.Fatalf("FinalizeSSEStream: %v", err)
	}
	if err := tw.InjectFinalCompletedIfNeeded(); err != nil {
		t.Fatalf("InjectFinalCompletedIfNeeded: %v", err)
	}

	body := rec.Body.String()
	idxOf := func(m map[string]any) (int, bool) {
		v, ok := m["output_index"]
		if !ok {
			return 0, false
		}
		f, ok := v.(float64)
		return int(f), ok
	}

	var reasoningIdx, messageAddedIdx = -1, -1
	for _, m := range parseResponsesDataFrames(t, body) {
		typ, _ := m["type"].(string)
		switch typ {
		case "response.output_item.added":
			item, _ := m["item"].(map[string]any)
			itemType, _ := item["type"].(string)
			idx, ok := idxOf(m)
			if !ok {
				t.Fatalf("output_item.added missing output_index: %v", m)
			}
			if itemType == "reasoning" {
				reasoningIdx = idx
			}
			if itemType == "message" {
				messageAddedIdx = idx
			}
		case "response.output_text.delta", "response.output_text.done",
			"response.content_part.added", "response.content_part.done":
			idx, ok := idxOf(m)
			if !ok {
				t.Fatalf("%s missing output_index: %v", typ, m)
			}
			if idx == reasoningIdx && reasoningIdx >= 0 {
				t.Fatalf("%s reuses reasoning output_index %d (active-item collision): %v", typ, idx, m)
			}
		}
	}

	if reasoningIdx != 0 {
		t.Fatalf("reasoning item output_index = %d, want 0", reasoningIdx)
	}
	if messageAddedIdx != 1 {
		t.Fatalf("message item output_index = %d, want 1 (must not collide with reasoning at 0)", messageAddedIdx)
	}
}

// Bug B regression: Kimi emits usage TWICE on the wire — once nested in the
// finish chunk's choices[0].usage and once as a trailing top-level usage chunk.
// Both reach the formatter as usage-bearing StandardEvents. The streaming
// usage->completed path lacked the `!CompletedSent` idempotency guard that the
// inject / force / passthrough paths already had, so it emitted
// response.completed twice. Assert exactly one.
func TestSSETransformWriter_ResponsesBridge_DoubleUsageEmitsSingleCompleted(t *testing.T) {
	tw, rec := newResponsesBridgeTransformWriter()

	frames := []string{
		`data: {"id":"chatcmpl_dbl","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_dbl","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_dbl","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{},"finish_reason":"stop","usage":{"prompt_tokens":9,"completion_tokens":3,"total_tokens":12}}]}`,
		`data: {"id":"chatcmpl_dbl","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[],"usage":{"prompt_tokens":9,"completion_tokens":3,"total_tokens":12}}`,
		`data: [DONE]`,
	}
	for i, frame := range frames {
		if _, err := tw.Write([]byte(frame + "\n\n")); err != nil {
			t.Fatalf("write frame %d: %v", i, err)
		}
	}
	if err := tw.FinalizeSSEStream(); err != nil {
		t.Fatalf("FinalizeSSEStream: %v", err)
	}
	if err := tw.InjectFinalCompletedIfNeeded(); err != nil {
		t.Fatalf("InjectFinalCompletedIfNeeded: %v", err)
	}

	body := rec.Body.String()
	if got := strings.Count(body, `"type":"response.completed"`); got != 1 {
		t.Fatalf("expected exactly one response.completed across double-usage stream, got %d\nbody:\n%s", got, body)
	}
}

// Bug C regression: the reasoning item must be fully closed (reasoning_summary_
// text.done + output_item.done) BEFORE the message item opens
// (output_item.added) and before any output_text.delta. Real OpenAI Responses
// finalizes the reasoning item before opening the next item; Codex 0.141's
// active-item state machine logs `OutputTextDelta without active item` when the
// message's text deltas arrive while the reasoning item is still open
// (openai/codex#16801). Pre-fix the gateway opened the message and streamed all
// text deltas while reasoning was still open, closing reasoning only at the
// usage/completed phase.
func TestSSETransformWriter_ResponsesBridge_ReasoningClosesBeforeMessageOpens(t *testing.T) {
	tw, rec := newResponsesBridgeTransformWriter()

	frames := []string{
		`data: {"id":"chatcmpl_life","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_life","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{"reasoning_content":"thinking"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_life","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl_life","object":"chat.completion.chunk","model":"kimi-k2.7-code","choices":[{"index":0,"delta":{},"finish_reason":"stop","usage":{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12}}]}`,
		`data: [DONE]`,
	}
	for i, frame := range frames {
		if _, err := tw.Write([]byte(frame + "\n\n")); err != nil {
			t.Fatalf("write frame %d: %v", i, err)
		}
	}
	if err := tw.FinalizeSSEStream(); err != nil {
		t.Fatalf("FinalizeSSEStream: %v", err)
	}
	if err := tw.InjectFinalCompletedIfNeeded(); err != nil {
		t.Fatalf("InjectFinalCompletedIfNeeded: %v", err)
	}

	body := rec.Body.String()
	reasoningDone := strings.Index(body, `"type":"reasoning","status":"completed"`)
	msgAdded := strings.Index(body, `"type":"message","status":"in_progress"`)
	firstDelta := strings.Index(body, `"type":"response.output_text.delta"`)
	if reasoningDone < 0 || msgAdded < 0 || firstDelta < 0 {
		t.Fatalf("missing frames: reasoningDone=%d msgAdded=%d firstDelta=%d\nbody:\n%s", reasoningDone, msgAdded, firstDelta, body)
	}
	if reasoningDone >= msgAdded {
		t.Fatalf("reasoning item must close (idx %d) before message item opens (idx %d) — interleaved lifecycle trips Codex active-item tracking\nbody:\n%s", reasoningDone, msgAdded, body)
	}
	if msgAdded >= firstDelta {
		t.Fatalf("message item must open (idx %d) before first output_text.delta (idx %d)", msgAdded, firstDelta)
	}
}
