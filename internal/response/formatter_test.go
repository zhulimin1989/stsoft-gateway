package response

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func testStdResponse() *model.StandardResponse {
	return &model.StandardResponse{
		ID:     "chatcmpl-123",
		Object: "chat.completion",
		Model:  "gpt-4o",
		Choices: []model.StandardChoice{{
			Index:        0,
			FinishReason: "stop",
			Message: model.StandardMessage{
				Role:    "assistant",
				Content: json.RawMessage(`"Hello!"`),
			},
		}},
		Usage: model.StandardUsage{
			PromptTokens:     10,
			CompletionTokens: 5,
			TotalTokens:      15,
		},
	}
}

// ---- OpenAI Formatter ----

func TestOpenAIFormatter_FormatResponse(t *testing.T) {
	f := NewOpenAIFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}

	var parsed map[string]any
	json.Unmarshal(data, &parsed)

	if parsed["id"] != "chatcmpl-123" {
		t.Errorf("expected id=chatcmpl-123, got %v", parsed["id"])
	}
	if parsed["object"] != "chat.completion" {
		t.Errorf("expected object=chat.completion, got %v", parsed["object"])
	}
	if f.ContentType() != "application/json" {
		t.Errorf("expected application/json, got %s", f.ContentType())
	}
}

func TestOpenAIFormatter_FormatResponse_RicherUsage(t *testing.T) {
	f := NewOpenAIFormatter()
	std := testStdResponse()
	std.Usage = model.StandardUsage{
		InputTokens:           10,
		OutputTokens:          5,
		TotalTokens:           15,
		CacheHitTokens:        3,
		CacheWriteTokens:      1,
		PromptCacheMissTokens: 7,
	}

	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}

	var parsed map[string]any
	json.Unmarshal(data, &parsed)
	usage := parsed["usage"].(map[string]any)
	if usage["prompt_tokens"].(float64) != 10 {
		t.Errorf("expected prompt_tokens=10, got %v", usage["prompt_tokens"])
	}
	if usage["input_tokens"].(float64) != 10 {
		t.Errorf("expected input_tokens=10, got %v", usage["input_tokens"])
	}
	if usage["cache_hit_tokens"].(float64) != 3 {
		t.Errorf("expected cache_hit_tokens=3, got %v", usage["cache_hit_tokens"])
	}
	details := usage["prompt_tokens_details"].(map[string]any)
	if details["cached_tokens"].(float64) != 3 {
		t.Errorf("expected cached_tokens=3, got %v", details["cached_tokens"])
	}
}

func TestOpenAIFormatter_FormatEvent_Done(t *testing.T) {
	f := NewOpenAIFormatter()
	data, err := f.FormatEvent(&model.StandardStreamEvent{Done: true})
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "data: [DONE]\n\n" {
		t.Errorf("expected data: [DONE], got %s", string(data))
	}
}

func TestOpenAIFormatter_FormatEvent_ReasoningAndToolCalls(t *testing.T) {
	f := NewOpenAIFormatter()
	data, err := f.FormatEvent(&model.StandardStreamEvent{
		ID:             "chatcmpl-123",
		Object:         "chat.completion.chunk",
		Model:          "gpt-4o",
		ReasoningDelta: "thinking",
		ToolCallDeltas: []model.ToolCallDelta{{
			Index: 0,
			ID:    "call_1",
			Type:  "function",
			Function: model.FunctionCallDelta{
				Name:      "lookup",
				Arguments: `{"q":"weather"}`,
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	const prefix = "data: "
	if string(data[:len(prefix)]) != prefix {
		t.Fatalf("unexpected SSE prefix: %s", string(data))
	}
	payload := data[len(prefix) : len(data)-2]
	var parsed map[string]any
	if err := json.Unmarshal(payload, &parsed); err != nil {
		t.Fatalf("decode chunk: %v", err)
	}
	choices := parsed["choices"].([]any)
	delta := choices[0].(map[string]any)["delta"].(map[string]any)
	if delta["reasoning_content"] != "thinking" {
		t.Fatalf("expected reasoning_content=thinking, got %+v", delta["reasoning_content"])
	}
	toolCalls := delta["tool_calls"].([]any)
	if len(toolCalls) != 1 {
		t.Fatalf("expected 1 tool call delta, got %+v", toolCalls)
	}
	toolCall := toolCalls[0].(map[string]any)
	if idx, ok := toolCall["index"].(float64); !ok || idx != 0 {
		t.Fatalf("expected tool_call index=0 to be present, got %+v", toolCall)
	}
}

func TestOpenAIFormatter_FormatEvent_UsageOnlyChunkKeepsEmptyChoices(t *testing.T) {
	f := NewOpenAIFormatter()
	data, err := f.FormatEvent(&model.StandardStreamEvent{
		ID:     "chatcmpl-usage",
		Object: "chat.completion.chunk",
		Model:  "gpt-4o",
		Usage: &model.StandardUsage{
			PromptTokens:     10,
			CompletionTokens: 5,
			TotalTokens:      15,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	const prefix = "data: "
	if string(data[:len(prefix)]) != prefix {
		t.Fatalf("unexpected SSE prefix: %s", string(data))
	}
	payload := data[len(prefix) : len(data)-2]
	var parsed map[string]any
	if err := json.Unmarshal(payload, &parsed); err != nil {
		t.Fatalf("decode chunk: %v", err)
	}
	choicesRaw, ok := parsed["choices"]
	if !ok {
		t.Fatalf("expected choices field to be present, got %+v", parsed)
	}
	choices, ok := choicesRaw.([]any)
	if !ok {
		t.Fatalf("expected choices to decode as array, got %T", choicesRaw)
	}
	if len(choices) != 0 {
		t.Fatalf("expected usage-only chunk to keep empty choices, got %+v", choices)
	}
}

func TestResponsesFormatter_FormatResponse(t *testing.T) {
	f := NewResponsesFormatter()
	std := testStdResponse()
	std.Usage = model.StandardUsage{
		InputTokens:      10,
		OutputTokens:     5,
		TotalTokens:      15,
		CacheHitTokens:   3,
		CacheWriteTokens: 1,
	}

	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}

	var parsed map[string]any
	json.Unmarshal(data, &parsed)

	if parsed["object"] != "response" {
		t.Fatalf("expected object=response, got %v", parsed["object"])
	}
	if parsed["output_text"] != "Hello!" {
		t.Fatalf("expected output_text=Hello!, got %v", parsed["output_text"])
	}
	output := parsed["output"].([]any)
	if len(output) == 0 {
		t.Fatal("expected output items")
	}
	usage := parsed["usage"].(map[string]any)
	if usage["input_tokens"].(float64) != 10 {
		t.Fatalf("expected input_tokens=10, got %v", usage["input_tokens"])
	}
	inputDetails := usage["input_tokens_details"].(map[string]any)
	if inputDetails["cached_tokens"].(float64) != 3 {
		t.Fatalf("expected cached_tokens=3, got %v", inputDetails["cached_tokens"])
	}
}

// ---- Anthropic Formatter ----

func TestAnthropicFormatter_FormatResponse(t *testing.T) {
	f := NewAnthropicFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}

	var parsed map[string]any
	json.Unmarshal(data, &parsed)

	// Should be Anthropic format
	if parsed["type"] != "message" {
		t.Errorf("expected type=message, got %v", parsed["type"])
	}
	if parsed["role"] != "assistant" {
		t.Errorf("expected role=assistant, got %v", parsed["role"])
	}
	if parsed["id"] != "chatcmpl-123" {
		t.Errorf("expected id=chatcmpl-123, got %v", parsed["id"])
	}

	// stop_reason should be mapped: stop → end_turn
	if parsed["stop_reason"] != "end_turn" {
		t.Errorf("expected stop_reason=end_turn, got %v", parsed["stop_reason"])
	}

	// Content should be array of content blocks
	content := parsed["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("expected 1 content block, got %d", len(content))
	}
	block := content[0].(map[string]any)
	if block["type"] != "text" {
		t.Errorf("expected type=text, got %v", block["type"])
	}
	if block["text"] != "Hello!" {
		t.Errorf("expected text=Hello!, got %v", block["text"])
	}

	// Usage should use Anthropic field names
	usage := parsed["usage"].(map[string]any)
	if usage["input_tokens"].(float64) != 10 {
		t.Errorf("expected input_tokens=10, got %v", usage["input_tokens"])
	}
	if usage["output_tokens"].(float64) != 5 {
		t.Errorf("expected output_tokens=5, got %v", usage["output_tokens"])
	}
}

func TestAnthropicFormatter_FormatResponse_GeneratesMissingID(t *testing.T) {
	f := NewAnthropicFormatter()
	std := testStdResponse()
	std.ID = ""
	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}

	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	id, _ := parsed["id"].(string)
	if id == "" || !strings.HasPrefix(id, "msg_") {
		t.Fatalf("expected generated Anthropic message id with msg_ prefix, got %q", id)
	}
}

// task #102: Anthropic→Anthropic wire round-trip — 内部 PromptTokens 滚动加合，
// formatter 出 wire 时把 cache 部分减回去，最终 input_tokens 仍是仅 fresh 部分。
// 上游原始 usage = {input_tokens: 12, cache_creation: 4, cache_read: 6} 经
// 网关后 Anthropic 客户端拿到的 wire 格式 input_tokens 必须仍是 12（spec 要求）。
func TestAnthropicFormatter_CacheUsage_WireSemantics(t *testing.T) {
	f := NewAnthropicFormatter()
	std := &model.StandardResponse{
		ID:    "msg-cache",
		Model: "claude-3-5-sonnet",
		Choices: []model.StandardChoice{{
			Index:        0,
			FinishReason: "stop",
			Message:      model.StandardMessage{Role: "assistant", Content: json.RawMessage(`"ok"`)},
		}},
		Usage: model.StandardUsage{
			// adapter ParseResponse 滚动加合：12 fresh + 4 cache_creation + 6 cache_read = 22
			PromptTokens:     22,
			InputTokens:      22,
			CompletionTokens: 8,
			OutputTokens:     8,
			TotalTokens:      30,
			CacheWriteTokens: 4,
			CacheHitTokens:   6,
		},
	}
	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	usage := parsed["usage"].(map[string]any)
	if usage["input_tokens"].(float64) != 12 {
		t.Errorf("wire input_tokens 应该减回 fresh=12（22-4-6），got %v", usage["input_tokens"])
	}
	if usage["output_tokens"].(float64) != 8 {
		t.Errorf("wire output_tokens=8, got %v", usage["output_tokens"])
	}
	if usage["cache_creation_input_tokens"].(float64) != 4 {
		t.Errorf("wire cache_creation_input_tokens=4, got %v", usage["cache_creation_input_tokens"])
	}
	if usage["cache_read_input_tokens"].(float64) != 6 {
		t.Errorf("wire cache_read_input_tokens=6, got %v", usage["cache_read_input_tokens"])
	}
}

// task #102: 防御性 fallback — 当 InputTokens / cache 字段不一致（fresh 算出来
// 是负数）时，formatter 不应输出负数。极罕见，多半上游 bug。
func TestAnthropicFormatter_CacheUsage_DefensiveNegative(t *testing.T) {
	f := NewAnthropicFormatter()
	std := &model.StandardResponse{
		ID:    "msg-bad",
		Model: "claude-3-5-sonnet",
		Choices: []model.StandardChoice{{
			Index: 0, FinishReason: "stop",
			Message: model.StandardMessage{Role: "assistant", Content: json.RawMessage(`"ok"`)},
		}},
		Usage: model.StandardUsage{
			InputTokens:      5, // 比 cache 小，subtract 会得 -5
			PromptTokens:     5,
			OutputTokens:     1,
			CompletionTokens: 1,
			CacheHitTokens:   10, // 不一致：cache 都比 InputTokens 大
		},
	}
	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	usage := parsed["usage"].(map[string]any)
	// fallback 把 InputTokens 原值吐出去（5），不允许负数。
	if usage["input_tokens"].(float64) < 0 {
		t.Errorf("input_tokens 不能是负数，got %v", usage["input_tokens"])
	}
}

func TestAnthropicFormatter_FinishReasonMapping(t *testing.T) {
	tests := []struct {
		standard  string
		anthropic string
	}{
		{"stop", "end_turn"},
		{"length", "max_tokens"},
		{"tool_calls", "tool_use"},
	}

	for _, tt := range tests {
		got := mapFinishReasonToAnthropic(tt.standard)
		if got != tt.anthropic {
			t.Errorf("mapFinishReasonToAnthropic(%q) = %q, want %q", tt.standard, got, tt.anthropic)
		}
	}
}

func TestAnthropicFormatter_ToolUseResponse(t *testing.T) {
	f := NewAnthropicFormatter()
	std := &model.StandardResponse{
		ID:    "msg-123",
		Model: "claude-3-5-sonnet",
		Choices: []model.StandardChoice{{
			Index:        0,
			FinishReason: "tool_calls",
			Message: model.StandardMessage{
				Role: "assistant",
				ToolCalls: []model.ToolCall{{
					ID:   "call_1",
					Type: "function",
					Function: model.FunctionCall{
						Name:      "get_weather",
						Arguments: `{"location":"Tokyo"}`,
					},
				}},
			},
		}},
		Usage: model.StandardUsage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
	}

	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}

	var parsed map[string]any
	json.Unmarshal(data, &parsed)

	if parsed["stop_reason"] != "tool_use" {
		t.Errorf("expected stop_reason=tool_use, got %v", parsed["stop_reason"])
	}

	content := parsed["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("expected 1 content block, got %d", len(content))
	}
	block := content[0].(map[string]any)
	if block["type"] != "tool_use" {
		t.Errorf("expected type=tool_use, got %v", block["type"])
	}
	if block["name"] != "get_weather" {
		t.Errorf("expected name=get_weather, got %v", block["name"])
	}
}

func TestAnthropicFormatter_EmptyContent(t *testing.T) {
	f := NewAnthropicFormatter()
	std := &model.StandardResponse{ID: "msg-empty", Model: "claude"}
	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}

	var parsed map[string]any
	json.Unmarshal(data, &parsed)

	// Should have at least one empty text content block
	content := parsed["content"].([]any)
	if len(content) == 0 {
		t.Error("expected at least one content block for empty response")
	}
}

func TestAnthropicFormatter_FormatEvent_Done(t *testing.T) {
	f := NewAnthropicFormatter()
	data, err := f.FormatEvent(&model.StandardStreamEvent{Done: true})
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n" {
		t.Errorf("expected message_stop event, got %s", string(data))
	}
}

func TestAnthropicFormatter_FormatEvent_Usage(t *testing.T) {
	f := NewAnthropicFormatter()
	data, err := f.FormatEvent(&model.StandardStreamEvent{
		Usage: &model.StandardUsage{
			InputTokens:      10,
			OutputTokens:     5,
			CacheHitTokens:   2,
			CacheWriteTokens: 1,
			TotalTokens:      15,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Fatal("expected usage SSE event")
	}
	var wrapper map[string]any
	lines := string(data)
	const prefix = "event: message_delta\ndata: "
	if len(lines) <= len(prefix) || lines[:len(prefix)] != prefix {
		t.Fatalf("unexpected anthropic SSE payload: %s", lines)
	}
	payload := lines[len(prefix) : len(lines)-2]
	if err := json.Unmarshal([]byte(payload), &wrapper); err != nil {
		t.Fatalf("decode anthropic usage payload: %v", err)
	}
	usage := wrapper["usage"].(map[string]any)
	if usage["cache_read_input_tokens"].(float64) != 2 {
		t.Fatalf("expected cache_read_input_tokens=2, got %v", usage["cache_read_input_tokens"])
	}
}

func TestAnthropicFormatter_FormatEvent_NativeMessageStart(t *testing.T) {
	f := NewAnthropicFormatter()
	data, err := f.FormatEvent(&model.StandardStreamEvent{
		ID:              "msg_1",
		Model:           "claude-3-5-sonnet",
		Role:            "assistant",
		NativeEventType: "message_start",
		Usage: &model.StandardUsage{
			// task #102: InputTokens 是滚动加合后的总 input
			// = fresh(8) + cache_creation(1) + cache_read(3) = 12
			InputTokens:      12,
			CacheHitTokens:   3,
			CacheWriteTokens: 1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "event: message_start\ndata: "
	if string(data[:len(prefix)]) != prefix {
		t.Fatalf("unexpected payload: %s", data)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data[len(prefix):len(data)-2], &parsed); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	message := parsed["message"].(map[string]any)
	if message["id"] != "msg_1" || message["model"] != "claude-3-5-sonnet" {
		t.Fatalf("unexpected message payload: %+v", message)
	}
	content, ok := message["content"].([]any)
	if !ok {
		t.Fatalf("message.content must be present as [] for Anthropic SDK MessageStream, got %T (%+v)", message["content"], message)
	}
	if len(content) != 0 {
		t.Fatalf("message.content must start empty, got %+v", content)
	}
	if _, ok := message["stop_reason"]; !ok {
		t.Fatalf("message.stop_reason must be present as null for Anthropic SDK MessageStream: %+v", message)
	}
	if message["stop_reason"] != nil {
		t.Fatalf("message.stop_reason must be null at message_start, got %+v", message["stop_reason"])
	}
	if _, ok := message["stop_sequence"]; !ok {
		t.Fatalf("message.stop_sequence must be present as null for Anthropic SDK MessageStream: %+v", message)
	}
	if message["stop_sequence"] != nil {
		t.Fatalf("message.stop_sequence must be null at message_start, got %+v", message["stop_sequence"])
	}
	usage := message["usage"].(map[string]any)
	// task #102: Anthropic wire 协议 input_tokens 仅 fresh，formatter 在出 wire
	// 时要把 cache 部分减回去：fresh = 12 - 1 - 3 = 8。
	if usage["input_tokens"].(float64) != 8 {
		t.Fatalf("expected wire input_tokens=8 (fresh = total 12 - cache_creation 1 - cache_read 3), got %+v", usage)
	}
	if usage["cache_creation_input_tokens"].(float64) != 1 {
		t.Fatalf("expected cache_creation_input_tokens=1, got %+v", usage)
	}
	if usage["cache_read_input_tokens"].(float64) != 3 {
		t.Fatalf("expected cache_read_input_tokens=3, got %+v", usage)
	}
}

func TestAnthropicFormatter_FormatEvent_NativeMessageStartGeneratesMissingID(t *testing.T) {
	f := NewAnthropicFormatter()
	data, err := f.FormatEvent(&model.StandardStreamEvent{
		Model:           "claude-3-5-sonnet",
		Role:            "assistant",
		NativeEventType: "message_start",
	})
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "event: message_start\ndata: "
	if string(data[:len(prefix)]) != prefix {
		t.Fatalf("unexpected payload: %s", data)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data[len(prefix):len(data)-2], &parsed); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	message := parsed["message"].(map[string]any)
	id, _ := message["id"].(string)
	if id == "" || !strings.HasPrefix(id, "msg_") {
		t.Fatalf("expected generated Anthropic message id with msg_ prefix, got %q", id)
	}
}

func TestAnthropicFormatter_FormatEvent_NativeMessageStartSDKRequiredDefaults(t *testing.T) {
	f := NewAnthropicFormatter()
	data, err := f.FormatEvent(&model.StandardStreamEvent{
		ID:              "msg_no_usage",
		Model:           "claude-3-5-sonnet",
		NativeEventType: "message_start",
	})
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "event: message_start\ndata: "
	if string(data[:len(prefix)]) != prefix {
		t.Fatalf("unexpected payload: %s", data)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data[len(prefix):len(data)-2], &parsed); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	message := parsed["message"].(map[string]any)
	if _, ok := message["content"].([]any); !ok {
		t.Fatalf("message.content must be present as [] for Anthropic SDK MessageStream, got %+v", message)
	}
	if _, ok := message["stop_reason"]; !ok || message["stop_reason"] != nil {
		t.Fatalf("message.stop_reason must be present as null, got %+v", message)
	}
	if _, ok := message["stop_sequence"]; !ok || message["stop_sequence"] != nil {
		t.Fatalf("message.stop_sequence must be present as null, got %+v", message)
	}
	usage, ok := message["usage"].(map[string]any)
	if !ok {
		t.Fatalf("message.usage must be present for Anthropic SDK MessageStream, got %+v", message)
	}
	if usage["input_tokens"].(float64) != 0 || usage["output_tokens"].(float64) != 0 {
		t.Fatalf("expected zero usage defaults, got %+v", usage)
	}
}

func TestAnthropicFormatter_FormatEvent_NativeMessageDeltaSDKRequiredUsage(t *testing.T) {
	f := NewAnthropicFormatter()
	data, err := f.FormatEvent(&model.StandardStreamEvent{
		NativeEventType: "message_delta",
		FinishReason:    "stop",
	})
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "event: message_delta\ndata: "
	if string(data[:len(prefix)]) != prefix {
		t.Fatalf("unexpected payload: %s", data)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data[len(prefix):len(data)-2], &parsed); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	usage, ok := parsed["usage"].(map[string]any)
	if !ok {
		t.Fatalf("message_delta.usage must be present for Anthropic SDK MessageStream, got %+v", parsed)
	}
	if usage["output_tokens"].(float64) != 0 {
		t.Fatalf("expected zero output_tokens default, got %+v", usage)
	}
}

// M-63 (2026-05-23): AnthropicFormatter must emit signature_delta back
// to clients so multi-turn extended thinking works. SignatureDelta on
// StandardStreamEvent (set by chat.Anthropic.ParseSSEEvent on
// signature_delta upstream frames) round-trips to wire.
func TestAnthropicFormatter_FormatEvent_SignatureDeltaRoundTrip(t *testing.T) {
	f := NewAnthropicFormatter()
	data, err := f.FormatEvent(&model.StandardStreamEvent{
		NativeEventType:  "content_block_delta",
		ContentBlockType: "thinking",
		OutputIndex:      1,
		SignatureDelta:   "abc123signature==",
	})
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "event: content_block_delta\ndata: "
	if string(data[:len(prefix)]) != prefix {
		t.Fatalf("missing wire event header: %s", data)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data[len(prefix):len(data)-2], &parsed); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	delta := parsed["delta"].(map[string]any)
	if delta["type"] != "signature_delta" {
		t.Errorf("delta.type = %v, want signature_delta", delta["type"])
	}
	if delta["signature"] != "abc123signature==" {
		t.Errorf("delta.signature = %v, want abc123signature==", delta["signature"])
	}
}

func TestAnthropicFormatter_FormatEvent_NativeToolSequence(t *testing.T) {
	f := NewAnthropicFormatter()
	start, err := f.FormatEvent(&model.StandardStreamEvent{
		NativeEventType:  "content_block_start",
		ContentBlockType: "tool_use",
		OutputIndex:      1,
		ToolCallDeltas: []model.ToolCallDelta{{
			ID:   "toolu_1",
			Type: "function",
			Function: model.FunctionCallDelta{
				Name: "lookup",
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	delta, err := f.FormatEvent(&model.StandardStreamEvent{
		NativeEventType:  "content_block_delta",
		ContentBlockType: "tool_use",
		OutputIndex:      1,
		ToolCallDeltas: []model.ToolCallDelta{{
			Type: "function",
			Function: model.FunctionCallDelta{
				Arguments: `{"q":"weather"}`,
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(start[:len("event: content_block_start")]) != "event: content_block_start" {
		t.Fatalf("unexpected start event: %s", start)
	}
	if string(delta[:len("event: content_block_delta")]) != "event: content_block_delta" {
		t.Fatalf("unexpected delta event: %s", delta)
	}
}

// ---- Gemini Formatter ----

func TestGeminiFormatter_FormatResponse(t *testing.T) {
	f := NewGeminiFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}

	var parsed map[string]any
	json.Unmarshal(data, &parsed)

	// Should use Gemini format: candidates
	candidates := parsed["candidates"].([]any)
	if len(candidates) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(candidates))
	}

	cand := candidates[0].(map[string]any)
	// finishReason: stop → STOP
	if cand["finishReason"] != "STOP" {
		t.Errorf("expected finishReason=STOP, got %v", cand["finishReason"])
	}

	// Content should use role "model"
	content := cand["content"].(map[string]any)
	if content["role"] != "model" {
		t.Errorf("expected role=model, got %v", content["role"])
	}

	parts := content["parts"].([]any)
	if len(parts) != 1 {
		t.Fatalf("expected 1 part, got %d", len(parts))
	}
	if parts[0].(map[string]any)["text"] != "Hello!" {
		t.Errorf("expected text=Hello!, got %v", parts[0])
	}

	// Usage should use Gemini field names
	usage := parsed["usageMetadata"].(map[string]any)
	if usage["promptTokenCount"].(float64) != 10 {
		t.Errorf("expected promptTokenCount=10, got %v", usage["promptTokenCount"])
	}
	if usage["candidatesTokenCount"].(float64) != 5 {
		t.Errorf("expected candidatesTokenCount=5, got %v", usage["candidatesTokenCount"])
	}
}

func TestGeminiFormatter_FinishReasonMapping(t *testing.T) {
	tests := []struct {
		standard string
		gemini   string
	}{
		{"stop", "STOP"},
		{"length", "MAX_TOKENS"},
		{"tool_calls", "STOP"},
	}

	for _, tt := range tests {
		got := mapFinishReasonToGemini(tt.standard)
		if got != tt.gemini {
			t.Errorf("mapFinishReasonToGemini(%q) = %q, want %q", tt.standard, got, tt.gemini)
		}
	}
}

func TestGeminiFormatter_FunctionCallResponse(t *testing.T) {
	f := NewGeminiFormatter()
	std := &model.StandardResponse{
		Model: "gemini-1.5-pro",
		Choices: []model.StandardChoice{{
			Index:        0,
			FinishReason: "tool_calls",
			Message: model.StandardMessage{
				Role: "assistant",
				ToolCalls: []model.ToolCall{{
					ID:   "call_1",
					Type: "function",
					Function: model.FunctionCall{
						Name:      "get_weather",
						Arguments: `{"location":"Tokyo"}`,
					},
				}},
			},
		}},
		Usage: model.StandardUsage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
	}

	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}

	var parsed map[string]any
	json.Unmarshal(data, &parsed)

	cand := parsed["candidates"].([]any)[0].(map[string]any)
	if cand["finishReason"] != "STOP" {
		t.Errorf("expected finishReason=STOP, got %v", cand["finishReason"])
	}

	parts := cand["content"].(map[string]any)["parts"].([]any)
	if len(parts) != 1 {
		t.Fatalf("expected 1 part, got %d", len(parts))
	}
	fc := parts[0].(map[string]any)["functionCall"].(map[string]any)
	if fc["name"] != "get_weather" {
		t.Errorf("expected name=get_weather, got %v", fc["name"])
	}
}

// ---- FormatterRegistry ----

func TestFormatterRegistry(t *testing.T) {
	reg := NewFormatterRegistry()
	reg.Register("openai", NewOpenAIFormatter())
	reg.Register("responses", NewResponsesFormatter())
	reg.Register("anthropic", NewAnthropicFormatter())
	reg.Register("gemini", NewGeminiFormatter())

	if reg.Get("openai") == nil {
		t.Error("expected openai formatter")
	}
	if reg.Get("anthropic") == nil {
		t.Error("expected anthropic formatter")
	}
	if reg.Get("gemini") == nil {
		t.Error("expected gemini formatter")
	}
	if reg.Get("responses") == nil {
		t.Error("expected responses formatter")
	}
	if reg.Get("unknown") != nil {
		t.Error("expected nil for unknown")
	}
}

// TestRegression_B04_AnthropicMessageStartContentArrayPreserved is an
// explicitly-named regression test for bug B-04 (commit cd1b938,
// 2026-05-23: "fix(anthropic): preserve stream message defaults").
//
// Why a named regression test (audit §6, 2026-05-24): the SDK-required
// defaults are also asserted in
// TestAnthropicFormatter_FormatEvent_NativeMessageStartSDKRequiredDefaults,
// but that test reads like a forward-looking spec check. A future refactor
// that "cleans up" the formatter might delete a contract assertion without
// realizing it was the only thing standing between gateway and B-04
// returning. The B-04 prefix in this test's name keeps the link visible.
//
// The four invariants of the B-04 fix:
//  1. message.content MUST be an empty array (not absent/null) — Anthropic
//     SDK MessageStream reader does len(content) without nil-check.
//  2. message.stop_reason MUST be present as JSON null.
//  3. message.stop_sequence MUST be present as JSON null.
//  4. message.usage MUST be a usage object (even when StandardUsage is
//     empty — zero values, not absent).
//
// Pre-fix shape (broken): message_start lacked content/stop_reason/
// stop_sequence and omitted usage when Usage was nil/empty.
func TestRegression_B04_AnthropicMessageStartContentArrayPreserved(t *testing.T) {
	f := NewAnthropicFormatter()

	// Case A: Usage is nil — pre-B-04, this would omit `usage` entirely.
	// Post-fix, usage must be present as a zero-valued object.
	t.Run("usage_nil", func(t *testing.T) {
		data, err := f.FormatEvent(&model.StandardStreamEvent{
			ID:              "msg_b04_nil_usage",
			Model:           "claude-3-5-sonnet",
			NativeEventType: "message_start",
		})
		if err != nil {
			t.Fatalf("format failed: %v", err)
		}
		assertB04MessageStartShape(t, data)
	})

	// Case B: Usage is present but all zero values — pre-B-04, HasValues()
	// would return false and `usage` would be omitted. Post-fix, usage must
	// still be emitted as zeros.
	t.Run("usage_zero_values", func(t *testing.T) {
		data, err := f.FormatEvent(&model.StandardStreamEvent{
			ID:              "msg_b04_zero_usage",
			Model:           "claude-3-5-sonnet",
			NativeEventType: "message_start",
			Usage:           &model.StandardUsage{},
		})
		if err != nil {
			t.Fatalf("format failed: %v", err)
		}
		assertB04MessageStartShape(t, data)
	})
}

func assertB04MessageStartShape(t *testing.T, data []byte) {
	t.Helper()
	const prefix = "event: message_start\ndata: "
	if len(data) < len(prefix) || string(data[:len(prefix)]) != prefix {
		t.Fatalf("B-04: missing event/data prefix: %q", data)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data[len(prefix):len(data)-2], &parsed); err != nil {
		t.Fatalf("B-04: payload not valid JSON: %v (raw=%s)", err, data)
	}
	message, ok := parsed["message"].(map[string]any)
	if !ok {
		t.Fatalf("B-04: parsed.message must be an object, got %T", parsed["message"])
	}
	// Invariant 1: content is empty array (not absent, not null).
	content, ok := message["content"].([]any)
	if !ok {
		t.Fatalf("B-04 regression: message.content must be JSON [] (got %T = %+v)", message["content"], message["content"])
	}
	if len(content) != 0 {
		t.Fatalf("B-04 regression: message.content must start empty, got %d entries", len(content))
	}
	// Invariant 2: stop_reason present, value null.
	if raw, present := message["stop_reason"]; !present {
		t.Fatalf("B-04 regression: message.stop_reason key missing entirely (Anthropic SDK requires it as null)")
	} else if raw != nil {
		t.Fatalf("B-04 regression: message.stop_reason must be JSON null at message_start, got %+v", raw)
	}
	// Invariant 3: stop_sequence present, value null.
	if raw, present := message["stop_sequence"]; !present {
		t.Fatalf("B-04 regression: message.stop_sequence key missing entirely (Anthropic SDK requires it as null)")
	} else if raw != nil {
		t.Fatalf("B-04 regression: message.stop_sequence must be JSON null at message_start, got %+v", raw)
	}
	// Invariant 4: usage is present as an object (even when zero).
	usage, ok := message["usage"].(map[string]any)
	if !ok {
		t.Fatalf("B-04 regression: message.usage must be a JSON object (got %T = %+v)", message["usage"], message["usage"])
	}
	// SDK reads usage.input_tokens / output_tokens without nil-check; both
	// MUST exist with zero values (not omitempty-stripped).
	if _, present := usage["input_tokens"]; !present {
		t.Fatalf("B-04 regression: usage.input_tokens key missing (SDK reads without nil-check)")
	}
	if _, present := usage["output_tokens"]; !present {
		t.Fatalf("B-04 regression: usage.output_tokens key missing (SDK reads without nil-check)")
	}
}
