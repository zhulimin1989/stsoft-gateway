package response

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

type mockSSEParser struct{}

type staticSSEParser struct {
	event *model.StandardStreamEvent
}

type namedFailingSSEParser struct {
	name string
}

func (p *namedFailingSSEParser) Name() string { return p.name }

func (p *namedFailingSSEParser) ParseEvent([]byte) (*model.StandardStreamEvent, error) {
	return nil, errors.New("legacy ParseEvent must not be used")
}

func (p *staticSSEParser) ParseEvent([]byte) (*model.StandardStreamEvent, error) {
	return p.event, nil
}

func (p *mockSSEParser) ParseEvent(line []byte) (*model.StandardStreamEvent, error) {
	s := string(line)
	if s == "" {
		return nil, nil
	}
	if len(s) > 6 && s[:6] == "data: " {
		data := s[6:]
		if data == "[DONE]" {
			return &model.StandardStreamEvent{Done: true}, nil
		}
		var payload struct {
			Object  string `json:"object"`
			ID      string `json:"id"`
			Model   string `json:"model"`
			Choices []struct {
				Index int `json:"index"`
				Delta struct {
					Content          string `json:"content"`
					Role             string `json:"role"`
					ReasoningContent string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage *model.StandardUsage `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			return nil, err
		}
		event := &model.StandardStreamEvent{
			ID:     payload.ID,
			Object: payload.Object,
			Model:  payload.Model,
			Usage:  payload.Usage,
		}
		for _, choice := range payload.Choices {
			event.OutputIndex = choice.Index
			event.TextDelta += choice.Delta.Content
			event.ReasoningDelta += choice.Delta.ReasoningContent
			if event.Role == "" {
				event.Role = choice.Delta.Role
			}
			for _, tc := range choice.Delta.ToolCalls {
				event.ToolCallDeltas = append(event.ToolCallDeltas, model.ToolCallDelta{
					Index: tc.Index,
					ID:    tc.ID,
					Type:  tc.Type,
					Function: model.FunctionCallDelta{
						Name:      tc.Function.Name,
						Arguments: tc.Function.Arguments,
					},
				})
			}
			if event.FinishReason == "" {
				event.FinishReason = choice.FinishReason
			}
		}
		return event, nil
	}
	return nil, nil
}

func TestSSETransformWriter_Passthrough(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewOpenAIFormatter() // OpenAI → OpenAI is passthrough

	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	// Write a data line
	tw.Write([]byte(`data: {"choices":[{"delta":{"content":"hi"}}]}`))
	tw.Write([]byte("\n"))
	tw.Flush()

	body := rec.Body.String()
	if body == "" {
		t.Error("expected non-empty body")
	}
}

func TestSSETransformWriter_CrossProtocol_OpenAIToAnthropic(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"} // parses OpenAI format
	formatter := NewAnthropicFormatter()

	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	// Send OpenAI upstream SSE chunk
	line := `data: {"object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"hello"}}]}`
	tw.Write([]byte(line))

	body := rec.Body.String()
	// Should be converted to Anthropic format
	if body == "" {
		t.Error("expected non-empty transformed body")
	}
	for _, token := range []string{
		"event: message_start",
		"event: content_block_start",
		"event: content_block_delta",
		`"text":"hello"`,
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("expected transformed body to contain %q, got %s", token, body)
		}
	}
}

func TestSSETransformWriter_UsesStreamParserSessionForKnownParser(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewOpenAIFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	line := `data: {"id":"chunk_1","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"content":"hello"}}]}`
	if _, err := tw.Write([]byte(line)); err != nil {
		t.Fatalf("write: %v", err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"id":"chunk_1"`) || !strings.Contains(body, `"content":"hello"`) {
		t.Fatalf("expected session-parsed OpenAI chunk, got %s", body)
	}
}

func TestSSETransformWriter_AnthropicSessionMapsFinishReasonForOpenAIClient(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "anthropic_messages"}
	formatter := NewOpenAIFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	chunk := "event: message_delta\n" +
		`data: {"type":"message_delta","usage":{"output_tokens":4},"delta":{"stop_reason":"end_turn"}}` +
		"\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` +
		"\n\n"
	if _, err := tw.Write([]byte(chunk)); err != nil {
		t.Fatalf("write: %v", err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"finish_reason":"stop"`) {
		t.Fatalf("Anthropic end_turn must map to OpenAI stop, got %s", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("Anthropic message_stop must map to OpenAI [DONE], got %s", body)
	}
}

func TestSSETransformWriter_AnthropicSessionMapsToolUseForOpenAIClient(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "anthropic_messages"}
	formatter := NewOpenAIFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	chunk := "event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"}}` +
		"\n\n"
	if _, err := tw.Write([]byte(chunk)); err != nil {
		t.Fatalf("write: %v", err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) {
		t.Fatalf("Anthropic tool_use must map to OpenAI tool_calls, got %s", body)
	}
}

func TestSSETransformWriter_GeminiSessionMapsFinishAndDoneForOpenAIClient(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "gemini_generate"}
	formatter := NewOpenAIFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	chunk := `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"lookup","args":{"q":"weather"}}}]},"finishReason":"STOP"}]}` + "\n\n"
	if _, err := tw.Write([]byte(chunk)); err != nil {
		t.Fatalf("write: %v", err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) {
		t.Fatalf("Gemini STOP with functionCall must map to OpenAI tool_calls, got %s", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("Gemini terminal finishReason must synthesize OpenAI [DONE], got %s", body)
	}
}

func TestSSETransformWriter_Golden_OpenAIUpstreamToAnthropicClientFullStream(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewAnthropicFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	chunk := `data: {"id":"chatcmpl_1","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"hello"}}]}` + "\n\n" +
		`data: {"id":"chatcmpl_1","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}` + "\n\n" +
		"data: [DONE]\n\n"
	if _, err := tw.Write([]byte(chunk)); err != nil {
		t.Fatalf("write: %v", err)
	}

	body := rec.Body.String()
	assertOrderedSubstrings(t, body,
		"event: message_start",
		"event: content_block_start",
		"event: content_block_delta",
		`"text":"hello"`,
		"event: content_block_stop",
		"event: message_delta",
		`"stop_reason":"end_turn"`,
		"event: message_stop",
	)
}

func TestSSETransformWriter_Golden_AnthropicUpstreamToOpenAIClientFullStream(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "anthropic_messages"}
	formatter := NewOpenAIFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	chunk := "event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","usage":{"input_tokens":2,"output_tokens":1},"delta":{"stop_reason":"end_turn"}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"
	if _, err := tw.Write([]byte(chunk)); err != nil {
		t.Fatalf("write: %v", err)
	}

	body := rec.Body.String()
	assertOrderedSubstrings(t, body,
		`"content":"hello"`,
		`"prompt_tokens":2,"completion_tokens":1,"total_tokens":3`,
		`"finish_reason":"stop"`,
		"data: [DONE]",
	)
	if strings.Contains(body, "end_turn") {
		t.Fatalf("Anthropic-native finish reason leaked to OpenAI client: %s", body)
	}
}

func TestSSETransformWriter_Golden_AnthropicToolUseToOpenAIClient(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "anthropic_messages"}
	formatter := NewOpenAIFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	chunk := "event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"lookup","input":{}}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"weather\"}"}}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"
	if _, err := tw.Write([]byte(chunk)); err != nil {
		t.Fatalf("write: %v", err)
	}

	body := rec.Body.String()
	assertOrderedSubstrings(t, body,
		`"tool_calls"`,
		`"id":"toolu_1"`,
		`"name":"lookup"`,
		`"{\"q\":\"weather\"}"`,
		`"finish_reason":"tool_calls"`,
		"data: [DONE]",
	)
	if strings.Contains(body, "tool_use") {
		t.Fatalf("Anthropic-native tool stop reason leaked to OpenAI client: %s", body)
	}
}

func TestSSETransformWriter_Golden_GeminiToolUseToOpenAIClient(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "gemini_generate"}
	formatter := NewOpenAIFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	chunk := `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"lookup","args":{"q":"weather"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1,"totalTokenCount":3}}` + "\n\n"
	if _, err := tw.Write([]byte(chunk)); err != nil {
		t.Fatalf("write: %v", err)
	}

	body := rec.Body.String()
	assertOrderedSubstrings(t, body,
		`"tool_calls"`,
		`"name":"lookup"`,
		`"{\"q\":\"weather\"}"`,
		`"finish_reason":"tool_calls"`,
		"data: [DONE]",
	)
	if strings.Contains(body, `"finish_reason":"STOP"`) {
		t.Fatalf("Gemini-native finish reason leaked to OpenAI client: %s", body)
	}
}

func TestSSETransformWriter_Golden_GeminiTextStopToAnthropicClient(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "gemini_generate"}
	formatter := NewAnthropicFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	chunk := `data: {"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1,"totalTokenCount":3}}` + "\n\n"
	if _, err := tw.Write([]byte(chunk)); err != nil {
		t.Fatalf("write: %v", err)
	}
	body := rec.Body.String()
	assertOrderedSubstrings(t, body,
		"event: message_start",
		`"text":"hi"`,
		"event: content_block_stop",
		"event: message_delta",
		`"stop_reason":"end_turn"`,
		"event: message_stop",
	)
}

func TestSSETransformWriter_FailsClosedForNamedParserWithoutSession(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "cohere_v2_chat"}
	formatter := NewOpenAIFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	chunk := `data: {"type":"message-end","delta":{"finish_reason":"COMPLETE"}}` + "\n\n"
	if _, err := tw.Write([]byte(chunk)); err == nil {
		t.Fatal("expected unsupported named parser to fail closed")
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("unsupported named parser must not passthrough bytes; got %q", rec.Body.String())
	}
}

func TestSSETransform_CrossProtocolBridgeParseErrorFailsClosed(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewAnthropicFormatter()
	rc := &model.RequestContext{
		RequestID:                "req-bridge-parse-error",
		InboundProtocol:          bindingspec.InboundAnthropic,
		ExecutedOutboundProtocol: bindingspec.OutboundOpenAI,
		ExecutedBridge:           bindingspec.BridgeAnthropicToOpenAIChat,
		ResponseContract:         model.ResponseContractAnthropic,
	}
	tw := NewSSETransformWriterWithPolicy(rec, parser, formatter, rc, ResponseTransformPolicy{
		InboundProtocol:  rc.InboundProtocol,
		OutboundProtocol: rc.ExecutedOutboundProtocol,
		BridgeKind:       rc.ExecutedBridge,
	})

	rawOpenAI := []byte(`data: {"object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":`) // malformed JSON
	_, err := tw.Write(rawOpenAI)
	if err == nil {
		t.Fatal("bridge transform parse error must fail closed")
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("bridge parse error must not passthrough raw upstream bytes, got %q", rec.Body.String())
	}
	for _, leak := range []string{`"choices"`, `"delta"`, "chat.completion.chunk"} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Fatalf("Anthropic client stream leaked OpenAI marker %q in %q", leak, rec.Body.String())
		}
	}
	if strings.Contains(err.Error(), "overloaded_error") {
		t.Fatalf("bridge transform error must not be reported as overloaded_error: %v", err)
	}
	if !strings.Contains(err.Error(), "response_transform_failed") {
		t.Fatalf("bridge transform error should be diagnostic, got %v", err)
	}
	if rec.Code == http.StatusOK && rec.Body.Len() > 0 {
		t.Fatalf("bridge parse error must not become a 200 SSE raw passthrough, code=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestSSETransform_SameWireParseErrorExistingBehavior(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewOpenAIFormatter()
	rc := &model.RequestContext{
		RequestID:                "req-same-wire-parse-error",
		InboundProtocol:          bindingspec.InboundOpenAI,
		ExecutedOutboundProtocol: bindingspec.OutboundOpenAI,
		ResponseContract:         model.ResponseContractChatCompletions,
	}
	tw := NewSSETransformWriterWithPolicy(rec, parser, formatter, rc, ResponseTransformPolicy{
		InboundProtocol:  rc.InboundProtocol,
		OutboundProtocol: rc.ExecutedOutboundProtocol,
	})

	rawOpenAI := []byte(`data: {"object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":`) // malformed JSON
	if _, err := tw.Write(rawOpenAI); err != nil {
		t.Fatalf("same-wire parse error should preserve existing raw passthrough behavior: %v", err)
	}
	if got := rec.Body.String(); got != string(rawOpenAI) {
		t.Fatalf("same-wire parse error should passthrough raw bytes\n got: %q\nwant: %q", got, rawOpenAI)
	}
}

func assertOrderedSubstrings(t *testing.T, body string, tokens ...string) {
	t.Helper()
	pos := 0
	for _, token := range tokens {
		idx := strings.Index(body[pos:], token)
		if idx < 0 {
			t.Fatalf("expected body to contain %q after offset %d, got %s", token, pos, body)
		}
		pos += idx + len(token)
	}
}

func TestSSETransformWriter_Done(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewAnthropicFormatter()

	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	// Send DONE signal
	tw.Write([]byte("data: [DONE]"))

	body := rec.Body.String()
	// Anthropic uses message_stop instead of [DONE]
	if body == "" {
		t.Error("expected non-empty body for DONE")
	}
	for _, token := range []string{
		"event: message_start",
		"event: message_stop",
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("expected Anthropic DONE body to contain %q, got %s", token, body)
		}
	}
}

func TestSSETransformWriter_EmptyLine(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewOpenAIFormatter()

	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	// Empty line should pass through
	n, err := tw.Write([]byte("\n"))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("expected 1 byte written, got %d", n)
	}
}

func TestSSETransformWriter_NonDataLine(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewOpenAIFormatter()

	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	// Comment line should pass through
	tw.Write([]byte(": keep-alive"))

	body := rec.Body.String()
	if body != ": keep-alive" {
		t.Errorf("expected passthrough for comment, got %s", body)
	}
}

func TestSSETransformWriter_InjectFinalUsageIfNeeded(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewOpenAIFormatter()
	rc := &model.RequestContext{
		UpstreamModel: "gpt-4o",
		InputTokens:   10,
		OutputTokens:  5,
		TotalTokens:   15,
	}
	rc.SetTokenExtra("cache_hit_tokens", 3)
	rc.SetTokenExtra("cache_write_tokens", 1)
	rc.SetTokenExtra("cache_miss_tokens", 7)

	tw := NewSSETransformWriter(rec, parser, formatter, rc)
	if err := tw.InjectFinalUsageIfNeeded(); err != nil {
		t.Fatalf("inject final usage: %v", err)
	}

	body := rec.Body.String()
	if body == "" {
		t.Fatal("expected synthetic usage chunk")
	}
	if !json.Valid([]byte(body[len("data: ") : len(body)-2])) {
		t.Fatalf("expected valid JSON chunk, got %q", body)
	}
}

func TestSSETransformWriter_RecordsStreamFieldDispositions(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewOpenAIFormatter()
	rc := &model.RequestContext{
		EndpointApiType: "openai",
		InboundProtocol: "openai",
		ProviderID:      "openai",
	}
	tw := NewSSETransformWriter(rec, parser, formatter, rc)

	line := `data: {"object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"hello","reasoning_content":"think","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"weather\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`
	if _, err := tw.Write([]byte(line)); err != nil {
		t.Fatalf("write stream chunk: %v", err)
	}
	if _, err := tw.Write([]byte(line)); err != nil {
		t.Fatalf("write duplicate stream chunk: %v", err)
	}

	want := map[string]string{
		"$.choices[].delta.content":           "sse_text_extraction",
		"$.choices[].delta.reasoning_content": "sse_reasoning_extraction",
		"$.choices[].delta.tool_calls":        "sse_tool_extraction",
		"$.choices[].finish_reason":           "sse_finish_reason_extraction",
		"$.usage":                             "sse_usage_extraction",
	}
	for field, reason := range want {
		got := streamDispositionFor(rc, field, reason)
		if got == nil {
			t.Fatalf("missing disposition field=%s reason=%s in %+v", field, reason, rc.FieldDispositions)
		}
		if got.Action != model.FieldActionExtracted {
			t.Fatalf("field=%s action=%s, want extracted", field, got.Action)
		}
		if got.RawBodyKind != "upstream_response" || got.TargetStage != "standard_stream_event" {
			t.Fatalf("field=%s disposition has wrong correlation: %+v", field, got)
		}
	}
	if count := streamDispositionCount(rc, "$.choices[].delta.content", "sse_text_extraction"); count != 1 {
		t.Fatalf("expected deduplicated text disposition, got %d", count)
	}
}

func TestSSETransformWriter_RecordsSyntheticUsageDisposition(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewOpenAIFormatter()
	rc := &model.RequestContext{
		EndpointApiType: "openai",
		InboundProtocol: "openai",
		ProviderID:      "openai",
		UpstreamModel:   "gpt-4o",
		InputTokens:     10,
		OutputTokens:    5,
		TotalTokens:     15,
	}
	tw := NewSSETransformWriter(rec, parser, formatter, rc)

	if err := tw.InjectFinalUsageIfNeeded(); err != nil {
		t.Fatalf("inject final usage: %v", err)
	}
	got := streamDispositionFor(rc, "$.usage", "sse_usage_fallback")
	if got == nil {
		t.Fatalf("missing synthetic usage disposition in %+v", rc.FieldDispositions)
	}
	if got.Action != model.FieldActionSynthesized {
		t.Fatalf("synthetic usage action=%s, want synthesized", got.Action)
	}
}

func TestSSETransformWriter_CrossProtocol_OpenAIToAnthropic_ToolCalls(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewAnthropicFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	line := `data: {"object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"weather\"}"}}]}}]}`
	if _, err := tw.Write([]byte(line)); err != nil {
		t.Fatalf("write tool delta: %v", err)
	}

	body := rec.Body.String()
	for _, token := range []string{
		"event: content_block_start",
		`"type":"tool_use"`,
		`"name":"lookup"`,
		"event: content_block_delta",
		`"partial_json":"{\"q\":\"weather\"}"`,
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("expected tool transformed body to contain %q, got %s", token, body)
		}
	}
}

func TestSSETransformWriter_OpenAIFormatter_SynthesizesChunkIDAndKeepsToolIndex(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewOpenAIFormatter()
	rc := &model.RequestContext{
		RequestID:       "req-abc",
		InboundProtocol: "openai",
		Model:           "glm-5-turbo",
		UpstreamModel:   "glm-5-turbo",
	}
	tw := NewSSETransformWriter(rec, parser, formatter, rc)

	first := `data: {"object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":"}}]}}]}`
	second := `data: {"object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"weather\"}"}}]}}]}`
	if _, err := tw.Write([]byte(first)); err != nil {
		t.Fatalf("write first tool chunk: %v", err)
	}
	if _, err := tw.Write([]byte(second)); err != nil {
		t.Fatalf("write second tool chunk: %v", err)
	}

	payloads := openAIStreamPayloadsFromBody(t, rec.Body.String())
	if len(payloads) != 2 {
		t.Fatalf("expected 2 stream payloads, got %d body=%s", len(payloads), rec.Body.String())
	}
	for i, payload := range payloads {
		if got := payload["id"]; got != "chatcmpl-gw-req-abc" {
			t.Fatalf("payload[%d] id=%v, want synthesized string id; payload=%+v", i, got, payload)
		}
		if got := payload["model"]; got != "glm-5-turbo" {
			t.Fatalf("payload[%d] model=%v, want fallback model", i, got)
		}
		choices := payload["choices"].([]any)
		delta := choices[0].(map[string]any)["delta"].(map[string]any)
		toolCall := delta["tool_calls"].([]any)[0].(map[string]any)
		if idx, ok := toolCall["index"].(float64); !ok || idx != 0 {
			t.Fatalf("payload[%d] tool_call index=0 must be present, got %+v", i, toolCall)
		}
		if i == 0 && toolCall["id"] != "call_1" {
			t.Fatalf("first tool chunk must preserve upstream tool id, got %+v", toolCall)
		}
		if i == 1 {
			if _, ok := toolCall["id"]; ok {
				t.Fatalf("continuation tool chunk should not synthesize/repeat tool id, got %+v", toolCall)
			}
		}
	}
}

func openAIStreamPayloadsFromBody(t *testing.T, body string) []map[string]any {
	t.Helper()
	var payloads []map[string]any
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		raw := strings.TrimPrefix(line, "data: ")
		if raw == "[DONE]" {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatalf("decode stream payload %q: %v", raw, err)
		}
		payloads = append(payloads, payload)
	}
	return payloads
}

func streamDispositionFor(rc *model.RequestContext, field, reason string) *model.FieldDisposition {
	for i := range rc.FieldDispositions {
		d := &rc.FieldDispositions[i]
		if d.Direction == model.FieldDirectionResponse && d.FieldPath == field && d.Reason == reason {
			return d
		}
	}
	return nil
}

func streamDispositionCount(rc *model.RequestContext, field, reason string) int {
	count := 0
	for i := range rc.FieldDispositions {
		d := rc.FieldDispositions[i]
		if d.Direction == model.FieldDirectionResponse && d.FieldPath == field && d.Reason == reason {
			count++
		}
	}
	return count
}

func TestSSETransformWriter_InjectFinalUsageIfNeeded_NoDuplicateAfterRealUsage(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewOpenAIFormatter()
	rc := &model.RequestContext{
		UpstreamModel: "gpt-4o",
		InputTokens:   10,
		OutputTokens:  5,
		TotalTokens:   15,
	}

	tw := NewSSETransformWriter(rec, parser, formatter, rc)
	if _, err := tw.Write([]byte(`data: {"object":"chat.completion.chunk","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)); err != nil {
		t.Fatalf("write real usage chunk: %v", err)
	}
	before := rec.Body.Len()
	if err := tw.InjectFinalUsageIfNeeded(); err != nil {
		t.Fatalf("inject final usage: %v", err)
	}
	if rec.Body.Len() != before {
		t.Fatalf("expected no duplicate usage injection, body len %d -> %d", before, rec.Body.Len())
	}
}

func TestSSETransformWriter_AnthropicMessageStartUsage_DoesNotSuppressFinalUsage(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "anthropic_messages"}
	formatter := NewAnthropicFormatter()
	rc := &model.RequestContext{
		UpstreamModel: "claude",
		InputTokens:   12,
		OutputTokens:  5,
		TotalTokens:   17,
	}

	tw := NewSSETransformWriter(rec, parser, formatter, rc)
	chunk := "event: message_start\n" +
		`data: {"type":"message_start","usage":{"input_tokens":12}}` + "\n\n"
	if _, err := tw.Write([]byte(chunk)); err != nil {
		t.Fatalf("write message_start: %v", err)
	}
	before := rec.Body.String()
	if !strings.Contains(before, "event: message_start") {
		t.Fatalf("expected message_start frame, got %s", before)
	}
	if err := tw.InjectFinalUsageIfNeeded(); err != nil {
		t.Fatalf("inject final usage: %v", err)
	}
	after := rec.Body.String()
	if !strings.Contains(after, "event: message_delta") {
		t.Fatalf("expected injected final usage chunk, got %s", after)
	}
}
