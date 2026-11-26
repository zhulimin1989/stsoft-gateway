package response

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// PR-22BB / Compatible mode 现状盘点: formatter_responses.go 长期没有 unit test,
// 仅靠 internal/e2e/responses_e2e_test.go 的 19 个端到端 case 兜底。补一组针对
// FormatResponse 的针对性单测,锁定 (1) 现有行为不退化 (2) reasoning_content
// 非流式翻译这一新加能力的字段映射。

func TestResponsesFormatter_FormatResponse_TextOnly(t *testing.T) {
	f := NewResponsesFormatter()
	std := &model.StandardResponse{
		ID:    "resp_123",
		Model: "gpt-4o",
		Choices: []model.StandardChoice{{
			Message: model.StandardMessage{
				Role:    "assistant",
				Content: json.RawMessage(`"hello world"`),
			},
		}},
		Usage: model.StandardUsage{InputTokens: 5, OutputTokens: 2, TotalTokens: 7},
	}
	body, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if !strings.Contains(s, `"type":"message"`) {
		t.Errorf("expected message output type, got %s", s)
	}
	if !strings.Contains(s, `"output_text"`) {
		t.Errorf("expected output_text content type, got %s", s)
	}
	if !strings.Contains(s, `"hello world"`) {
		t.Errorf("expected content text, got %s", s)
	}
	if strings.Contains(s, `"type":"reasoning"`) {
		t.Errorf("no ReasoningContent set; reasoning output must NOT be emitted, got %s", s)
	}
}

func TestResponsesFormatter_FormatResponse_FinishReasonMapsStatus(t *testing.T) {
	f := NewResponsesFormatter()
	std := &model.StandardResponse{
		ID:    "resp_length",
		Model: "glm-4.7",
		Choices: []model.StandardChoice{{
			FinishReason: "length",
			Message: model.StandardMessage{
				Role:    "assistant",
				Content: json.RawMessage(`"partial"`),
			},
		}},
	}
	body, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	var resp responsesAPIResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("unmarshal response: %v body=%s", err, body)
	}
	if resp.Status != "incomplete" {
		t.Fatalf("response.status=%q want incomplete", resp.Status)
	}
	if len(resp.Output) != 1 || resp.Output[0].Status != "incomplete" {
		t.Fatalf("output status not mapped from finish_reason: %+v", resp.Output)
	}
}

func TestResponsesFormatter_FormatResponse_WithToolCalls(t *testing.T) {
	f := NewResponsesFormatter()
	std := &model.StandardResponse{
		ID:    "resp_456",
		Model: "gpt-4o",
		Choices: []model.StandardChoice{{
			Message: model.StandardMessage{
				Role: "assistant",
				ToolCalls: []model.ToolCall{{
					ID:   "call_abc",
					Type: "function",
					Function: model.FunctionCall{
						Name:      "get_weather",
						Arguments: `{"city":"SF"}`,
					},
				}},
			},
		}},
	}
	body, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if !strings.Contains(s, `"type":"function_call"`) {
		t.Errorf("expected function_call output type, got %s", s)
	}
	if !strings.Contains(s, `"call_id":"call_abc"`) {
		t.Errorf("expected call_id, got %s", s)
	}
	if !strings.Contains(s, `"name":"get_weather"`) {
		t.Errorf("expected function name, got %s", s)
	}
	if !strings.Contains(s, `"arguments":"{\"city\":\"SF\"}"`) {
		t.Errorf("expected arguments JSON-string, got %s", s)
	}
}

// PR-22BB §3.6 reasoning 字段映射决策: Chat 非流式响应里的 reasoning_content
// (DeepSeek / o1-style thinking) 必须翻译成 Responses output[type=reasoning,
// summary=[{type:"summary_text",text:...}]] 输出。Compatible mode 之前一直
// 默默丢弃此字段。
func TestResponsesFormatter_FormatResponse_WithReasoningContent(t *testing.T) {
	f := NewResponsesFormatter()
	std := &model.StandardResponse{
		ID:    "resp_789",
		Model: "deepseek-reasoner",
		Choices: []model.StandardChoice{{
			Message: model.StandardMessage{
				Role:             "assistant",
				Content:          json.RawMessage(`"final answer"`),
				ReasoningContent: "step 1 think\nstep 2 conclude",
			},
		}},
	}
	body, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if !strings.Contains(s, `"type":"reasoning"`) {
		t.Errorf("expected reasoning output type, got %s", s)
	}
	if !strings.Contains(s, `"type":"summary_text"`) {
		t.Errorf("expected summary_text part type inside reasoning summary, got %s", s)
	}
	if !strings.Contains(s, `"step 1 think\nstep 2 conclude"`) {
		t.Errorf("expected reasoning summary text, got %s", s)
	}
	// final answer message 仍要在
	if !strings.Contains(s, `"final answer"`) {
		t.Errorf("expected message content to still be present, got %s", s)
	}
}

// 顺序约束: Responses spec 要求 reasoning output 排在 message output 前面
// (客户端 codex CLI 按 output[i] 顺序消费,reasoning 在前才能展示 "thinking..."
// UI 阶段)。
func TestResponsesFormatter_FormatResponse_ReasoningPrecedesMessage(t *testing.T) {
	f := NewResponsesFormatter()
	std := &model.StandardResponse{
		ID: "resp_seq",
		Choices: []model.StandardChoice{{
			Message: model.StandardMessage{
				Role:             "assistant",
				Content:          json.RawMessage(`"answer"`),
				ReasoningContent: "think",
			},
		}},
	}
	body, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	reasoningIdx := strings.Index(string(body), `"type":"reasoning"`)
	messageIdx := strings.Index(string(body), `"type":"message"`)
	if reasoningIdx < 0 || messageIdx < 0 {
		t.Fatalf("expected both reasoning and message in output, got %s", body)
	}
	if reasoningIdx > messageIdx {
		t.Errorf("reasoning must precede message in output array, got reasoningIdx=%d messageIdx=%d", reasoningIdx, messageIdx)
	}
}

// Task #9 (2026-05-23): streaming reasoning_content (DeepSeek/o1) 翻译。
// Bug: 之前 FormatEventWithState 完全不读 event.ReasoningDelta, Compatible
// 路径上 reasoning 段在流式响应里被默默丢。补 4 个测试 lock 行为。

func TestResponsesFormatter_Streaming_ReasoningDelta_EmitsAddedAndDelta(t *testing.T) {
	f := NewResponsesFormatter()
	state := &ResponsesSSEState{}
	event := &model.StandardStreamEvent{
		ID:             "stream_abc",
		ReasoningDelta: "step 1 ",
	}
	body, err := f.FormatEventWithState(event, state)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if !strings.Contains(s, `"type":"response.output_item.added"`) {
		t.Errorf("expected output_item.added on first reasoning delta, got: %s", s)
	}
	if !strings.Contains(s, `"type":"reasoning"`) {
		t.Errorf("expected item.type=reasoning, got: %s", s)
	}
	if !strings.Contains(s, `"type":"response.reasoning_summary_text.delta"`) {
		t.Errorf("expected reasoning_summary_text.delta, got: %s", s)
	}
	if !strings.Contains(s, `"delta":"step 1 "`) {
		t.Errorf("expected delta text, got: %s", s)
	}
	if state.Reasoning == nil || !state.Reasoning.Started {
		t.Errorf("expected state.Reasoning.Started=true, got: %+v", state.Reasoning)
	}
	if state.Reasoning.TextBuf.String() != "step 1 " {
		t.Errorf("expected TextBuf accum, got: %q", state.Reasoning.TextBuf.String())
	}
}

func TestResponsesFormatter_SSE_ReasoningFirstStream_EmitsFullLifecycleEnvelope(t *testing.T) {
	f := NewResponsesFormatter()
	state := &ResponsesSSEState{}
	var combined string

	body1, err := f.FormatEventWithState(&model.StandardStreamEvent{
		ID:             "resp_reason",
		Model:          "glm-5",
		ReasoningDelta: "thinking ",
	}, state)
	if err != nil {
		t.Fatal(err)
	}
	combined += string(body1)

	body2, err := f.FormatEventWithState(&model.StandardStreamEvent{
		ID:        "resp_reason",
		Model:     "glm-5",
		TextDelta: "answer",
	}, state)
	if err != nil {
		t.Fatal(err)
	}
	combined += string(body2)

	body3, err := f.FormatEventWithState(&model.StandardStreamEvent{
		ID:         "resp_reason",
		Model:      "glm-5",
		OutputText: "answer",
		Usage:      &model.StandardUsage{InputTokens: 5, OutputTokens: 7, TotalTokens: 12},
	}, state)
	if err != nil {
		t.Fatal(err)
	}
	combined += string(body3)

	payloads := parseSSEPayloads(t, combined)
	var seq []string
	for _, payload := range payloads {
		if eventType, _ := payload["type"].(string); eventType != "" {
			seq = append(seq, eventType)
		}
	}
	// Lifecycle order: the reasoning item is fully closed (summary_text.done +
	// output_item.done) BEFORE the message item opens (output_item.added),
	// matching real OpenAI Responses. Pre-fix this was interleaved (message
	// opened and streamed text while reasoning was still open), which trips
	// Codex 0.141's active-item state machine (openai/codex#16801).
	want := []string{
		"response.created",
		"response.in_progress",
		"response.output_item.added",          // reasoning
		"response.reasoning_summary_text.delta",
		"response.reasoning_summary_text.done", // reasoning closes...
		"response.output_item.done",            // ...reasoning item done
		"response.output_item.added",           // message opens after reasoning closed
		"response.content_part.added",
		"response.output_text.delta",
		"response.output_text.done",
		"response.content_part.done",
		"response.output_item.done", // message
		"response.completed",
	}
	if len(seq) != len(want) {
		t.Fatalf("event count mismatch:\ngot:  %v\nwant: %v\nbody:\n%s", seq, want, combined)
	}
	for i, eventType := range want {
		if seq[i] != eventType {
			t.Fatalf("seq[%d]: got %q, want %q\nfull seq: %v\nbody:\n%s", i, seq[i], eventType, seq, combined)
		}
	}

	reasoningAddedItem := payloadItem(t, payloads[2])
	if reasoningAddedItem["type"] != "reasoning" {
		t.Fatalf("third event must add reasoning item, got item=%v", reasoningAddedItem)
	}
	summary, ok := reasoningAddedItem["summary"].([]any)
	if !ok {
		t.Fatalf("reasoning output_item.added must carry summary:[], got item=%v", reasoningAddedItem)
	}
	if len(summary) != 0 {
		t.Fatalf("reasoning output_item.added summary len=%d, want 0; item=%v", len(summary), reasoningAddedItem)
	}
	if payloads[3]["item_id"] != reasoningAddedItem["id"] {
		t.Fatalf("reasoning delta item_id=%v must match added item id=%v", payloads[3]["item_id"], reasoningAddedItem["id"])
	}

	messageAddedItem := payloadItem(t, payloads[6])
	if messageAddedItem["type"] != "message" {
		t.Fatalf("message output_item.added (payloads[6]) expected after reasoning closes, got item=%v", messageAddedItem)
	}
	if messageAddedItem["id"] != state.MessageItemID {
		t.Fatalf("message added id=%v, state.MessageItemID=%q", messageAddedItem["id"], state.MessageItemID)
	}
}

func TestResponsesFormatter_SSE_ReasoningOutputItemsCarryCodexRequiredSummary(t *testing.T) {
	f := NewResponsesFormatter()
	state := &ResponsesSSEState{}
	var combined string

	body1, err := f.FormatEventWithState(&model.StandardStreamEvent{
		ID:             "resp_reason_shape",
		Model:          "glm-5",
		ReasoningDelta: "think",
	}, state)
	if err != nil {
		t.Fatal(err)
	}
	combined += string(body1)

	body2, err := f.FormatEventWithState(&model.StandardStreamEvent{
		ID:         "resp_reason_shape",
		Model:      "glm-5",
		OutputText: "answer",
		Usage:      &model.StandardUsage{InputTokens: 1, OutputTokens: 2, TotalTokens: 3},
	}, state)
	if err != nil {
		t.Fatal(err)
	}
	combined += string(body2)

	var reasoningAdded map[string]any
	var reasoningDone map[string]any
	for _, payload := range parseSSEPayloads(t, combined) {
		if payload["type"] != "response.output_item.added" && payload["type"] != "response.output_item.done" {
			continue
		}
		item := payloadItem(t, payload)
		if item["type"] != "reasoning" {
			continue
		}
		switch payload["type"] {
		case "response.output_item.added":
			reasoningAdded = item
		case "response.output_item.done":
			reasoningDone = item
		}
	}
	if reasoningAdded == nil {
		t.Fatalf("missing reasoning output_item.added in stream:\n%s", combined)
	}
	if reasoningDone == nil {
		t.Fatalf("missing reasoning output_item.done in stream:\n%s", combined)
	}
	addedSummary, ok := reasoningAdded["summary"].([]any)
	if !ok {
		t.Fatalf("reasoning added item must include required summary array for Codex parsing, item=%v", reasoningAdded)
	}
	if len(addedSummary) != 0 {
		t.Fatalf("reasoning added summary len=%d, want 0; item=%v", len(addedSummary), reasoningAdded)
	}
	doneSummary, ok := reasoningDone["summary"].([]any)
	if !ok {
		t.Fatalf("reasoning done item must include required summary array, item=%v", reasoningDone)
	}
	if len(doneSummary) != 1 {
		t.Fatalf("reasoning done summary len=%d, want 1; item=%v", len(doneSummary), reasoningDone)
	}
	part, ok := doneSummary[0].(map[string]any)
	if !ok || part["type"] != "summary_text" || part["text"] != "think" {
		t.Fatalf("reasoning done summary[0]=%v, want summary_text think", doneSummary[0])
	}
}

func TestResponsesFormatter_SSE_CompletedMessageIDMatchesStreamMessageItemID(t *testing.T) {
	f := NewResponsesFormatter()
	state := &ResponsesSSEState{}
	var combined string

	body1, err := f.FormatEventWithState(&model.StandardStreamEvent{
		ID:        "resp_msg_id",
		Model:     "glm-5",
		TextDelta: "hello",
	}, state)
	if err != nil {
		t.Fatal(err)
	}
	combined += string(body1)

	body2, err := f.FormatEventWithState(&model.StandardStreamEvent{
		ID:         "resp_msg_id",
		Model:      "glm-5",
		OutputText: "hello",
		Usage:      &model.StandardUsage{InputTokens: 2, OutputTokens: 3, TotalTokens: 5},
	}, state)
	if err != nil {
		t.Fatal(err)
	}
	combined += string(body2)

	var streamMessageID string
	var completedMessageID string
	for _, payload := range parseSSEPayloads(t, combined) {
		switch payload["type"] {
		case "response.output_item.added":
			item := payloadItem(t, payload)
			if item["type"] == "message" {
				streamMessageID, _ = item["id"].(string)
			}
		case "response.completed":
			resp, ok := payload["response"].(map[string]any)
			if !ok {
				t.Fatalf("response.completed missing response object: %v", payload)
			}
			output, ok := resp["output"].([]any)
			if !ok {
				t.Fatalf("response.completed response.output missing array: %v", resp)
			}
			for _, raw := range output {
				item, ok := raw.(map[string]any)
				if !ok {
					t.Fatalf("response.output item is not object: %v", raw)
				}
				if item["type"] == "message" {
					completedMessageID, _ = item["id"].(string)
				}
			}
		}
	}
	if streamMessageID == "" {
		t.Fatalf("missing streamed message output_item.added in stream:\n%s", combined)
	}
	if completedMessageID == "" {
		t.Fatalf("missing message item in response.completed output:\n%s", combined)
	}
	if completedMessageID != streamMessageID {
		t.Fatalf("completed message id=%q, want streamed message id=%q\nbody:\n%s", completedMessageID, streamMessageID, combined)
	}
}

func TestResponsesFormatter_Streaming_ReasoningDelta_Subsequent_OnlyDelta(t *testing.T) {
	f := NewResponsesFormatter()
	state := &ResponsesSSEState{}
	// First chunk
	_, _ = f.FormatEventWithState(&model.StandardStreamEvent{ID: "s", ReasoningDelta: "a"}, state)
	// Second chunk should NOT re-emit output_item.added
	body, err := f.FormatEventWithState(&model.StandardStreamEvent{ID: "s", ReasoningDelta: "b"}, state)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if strings.Contains(s, `"type":"response.output_item.added"`) {
		t.Errorf("subsequent chunk must NOT re-emit output_item.added, got: %s", s)
	}
	if !strings.Contains(s, `"type":"response.reasoning_summary_text.delta"`) {
		t.Errorf("expected reasoning_summary_text.delta on subsequent chunk, got: %s", s)
	}
	if state.Reasoning.TextBuf.String() != "ab" {
		t.Errorf("expected TextBuf accumulated 'ab', got: %q", state.Reasoning.TextBuf.String())
	}
}

func TestResponsesFormatter_Streaming_Reasoning_FinalUsage_EmitsDoneAndCompleted(t *testing.T) {
	f := NewResponsesFormatter()
	state := &ResponsesSSEState{}
	// stream some reasoning chunks
	_, _ = f.FormatEventWithState(&model.StandardStreamEvent{ID: "s", ReasoningDelta: "think"}, state)
	// final chunk carries Usage → triggers done frames + response.completed
	body, err := f.FormatEventWithState(&model.StandardStreamEvent{
		ID:    "s",
		Model: "deepseek-reasoner",
		Usage: &model.StandardUsage{InputTokens: 5, OutputTokens: 10, TotalTokens: 15},
	}, state)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if !strings.Contains(s, `"type":"response.reasoning_summary_text.done"`) {
		t.Errorf("expected reasoning_summary_text.done in final frames, got: %s", s)
	}
	if !strings.Contains(s, `"text":"think"`) {
		t.Errorf("expected reasoning done.text='think', got: %s", s)
	}
	if !strings.Contains(s, `"type":"response.output_item.done"`) {
		t.Errorf("expected output_item.done in final frames, got: %s", s)
	}
	if !strings.Contains(s, `"type":"response.completed"`) {
		t.Errorf("expected response.completed in final frames, got: %s", s)
	}
	// reasoning item must appear in completed.output[]
	if !strings.Contains(s, `"summary":[{"type":"summary_text","text":"think"}]`) {
		t.Errorf("expected completed.output[] to contain reasoning item with summary, got: %s", s)
	}
	if !state.Reasoning.DoneSent {
		t.Errorf("expected DoneSent=true after final usage frame")
	}
}

func TestResponsesFormatter_Streaming_NoReasoning_NoExtraFrames(t *testing.T) {
	f := NewResponsesFormatter()
	state := &ResponsesSSEState{}
	body, err := f.FormatEventWithState(&model.StandardStreamEvent{
		ID:        "s",
		TextDelta: "hello",
	}, state)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if strings.Contains(s, "reasoning") {
		t.Errorf("expected no reasoning-related frames when no ReasoningDelta, got: %s", s)
	}
	if state.Reasoning != nil {
		t.Errorf("expected state.Reasoning to remain nil, got: %+v", state.Reasoning)
	}
}

// ReasoningContent + tool_calls 共存 (常见 o1 tools 路径): reasoning 输出在最前,
// function_call 在中, message 在最后 (即使 content 为空也会发一个空 message,
// ---- M-8 SSE event: line (OpenAI Responses SDK compatibility) ----

// Each SSE frame must include `event: <type>\n` per OpenAI Responses spec.
// Strict SDKs (openai-python ≥ 1.40) parse on event name; without it the
// frame is treated as a generic data event and structured handlers (e.g.
// `client.responses.stream(...)._on_text_delta`) never fire.

func TestResponsesFormatter_SSE_HasEventLine_TextDelta(t *testing.T) {
	f := NewResponsesFormatter()
	event := &model.StandardStreamEvent{ID: "resp_1", TextDelta: "hi"}
	body, err := f.FormatEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if !strings.Contains(s, "event: response.output_text.delta\n") {
		t.Errorf("missing event line; got SSE frame:\n%s", s)
	}
	if !strings.Contains(s, `"type":"response.output_text.delta"`) {
		t.Errorf("missing type field in JSON: %s", s)
	}
}

func TestResponsesFormatter_SSE_EventNameMatchesTypeField(t *testing.T) {
	// Parses every SSE frame and asserts each event: line exactly matches the
	// "type" of the next data: JSON object. Catches drift if either side
	// is edited in isolation.
	f := NewResponsesFormatter()
	state := &ResponsesSSEState{}
	// 1) text delta
	body1, _ := f.FormatEventWithState(&model.StandardStreamEvent{ID: "s", TextDelta: "hi"}, state)
	// 2) reasoning delta (first chunk emits item.added + reasoning_summary.delta)
	body2, _ := f.FormatEventWithState(&model.StandardStreamEvent{ID: "s", ReasoningDelta: "think"}, state)
	combined := string(body1) + string(body2)
	for _, frame := range splitSSEFrames(combined) {
		eventName, dataJSON := parseSSEFrame(frame)
		if eventName == "" {
			t.Errorf("frame missing event: line:\n%s", frame)
			continue
		}
		if dataJSON == "" {
			continue // e.g. terminator
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(dataJSON), &payload); err != nil {
			t.Errorf("frame data not valid JSON: %s (err=%v)", dataJSON, err)
			continue
		}
		typeField, _ := payload["type"].(string)
		if typeField == "" {
			continue // some frames have no type (e.g. final usage-only)
		}
		if eventName != typeField {
			t.Errorf("event name %q != JSON type %q in frame:\n%s", eventName, typeField, frame)
		}
	}
}

func TestResponsesFormatter_SSE_HasEventLine_ReasoningDelta(t *testing.T) {
	f := NewResponsesFormatter()
	state := &ResponsesSSEState{}
	body, err := f.FormatEventWithState(&model.StandardStreamEvent{ID: "s", ReasoningDelta: "thought"}, state)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if !strings.Contains(s, "event: response.output_item.added\n") {
		t.Errorf("missing event: response.output_item.added line in first reasoning chunk:\n%s", s)
	}
	if !strings.Contains(s, "event: response.reasoning_summary_text.delta\n") {
		t.Errorf("missing event: response.reasoning_summary_text.delta line:\n%s", s)
	}
}

// splitSSEFrames splits an SSE stream by \n\n separators (RFC).
func splitSSEFrames(stream string) []string {
	frames := strings.Split(stream, "\n\n")
	out := make([]string, 0, len(frames))
	for _, f := range frames {
		if strings.TrimSpace(f) != "" {
			out = append(out, f)
		}
	}
	return out
}

// parseSSEFrame returns (eventName, dataJSON) extracted from a single SSE frame.
func parseSSEFrame(frame string) (eventName, dataJSON string) {
	for _, line := range strings.Split(frame, "\n") {
		switch {
		case strings.HasPrefix(line, "event: "):
			eventName = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			dataJSON = strings.TrimPrefix(line, "data: ")
		}
	}
	return
}

func parseSSEPayloads(t *testing.T, stream string) []map[string]any {
	t.Helper()
	var payloads []map[string]any
	for _, frame := range splitSSEFrames(stream) {
		_, dataJSON := parseSSEFrame(frame)
		if dataJSON == "" {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(dataJSON), &payload); err != nil {
			t.Fatalf("unmarshal SSE payload %q: %v", dataJSON, err)
		}
		payloads = append(payloads, payload)
	}
	return payloads
}

func payloadItem(t *testing.T, payload map[string]any) map[string]any {
	t.Helper()
	item, ok := payload["item"].(map[string]any)
	if !ok {
		t.Fatalf("payload missing item object: %v", payload)
	}
	return item
}

// B-01 (2026-05-23 P-76): Codex CLI 等严格按 OpenAI Responses SSE state
// machine 跟 active item 的客户端,要求 text 流式响应按完整 envelope 序列
// 发送(real OpenAI wire spec):
//
//	response.created → response.in_progress
//	→ response.output_item.added (type=message)
//	→ response.content_part.added (type=output_text)
//	→ response.output_text.delta × N
//	→ response.output_text.done
//	→ response.content_part.done
//	→ response.output_item.done
//	→ response.completed
//
// 历史 Compatible 模式下,formatter 跳过 created/in_progress/item.added/
// content_part.added/*.done 五类 envelope 事件,直接发 output_text.delta +
// response.completed。Codex CLI 看到 output_text.delta 时没有 active item /
// content part,日志 ERROR `OutputTextDelta without active item`,文本被丢弃,
// 用户屏幕只显示 "tokens used 30" 没有模型回答。
//
// 锁定:首条 TextDelta 进入时合成开场 envelope;尾条 usage frame 前合成收场
// envelope;中间 delta 不重复发开场。Reasoning / Tool 路径不受影响(它们已
// 各自 emit output_item.added)。
func TestResponsesFormatter_SSE_TextStream_EmitsFullLifecycleEnvelope(t *testing.T) {
	f := NewResponsesFormatter()
	state := &ResponsesSSEState{}

	// Two text deltas + one final usage frame — exercises both the opener
	// synthesize-on-first-delta path and the closer synthesize-before-completed
	// path.
	var combined string
	body1, err := f.FormatEventWithState(&model.StandardStreamEvent{ID: "resp_abc", Model: "gpt-4o", TextDelta: "hello"}, state)
	if err != nil {
		t.Fatal(err)
	}
	combined += string(body1)

	body2, err := f.FormatEventWithState(&model.StandardStreamEvent{ID: "resp_abc", Model: "gpt-4o", TextDelta: " world"}, state)
	if err != nil {
		t.Fatal(err)
	}
	combined += string(body2)

	body3, err := f.FormatEventWithState(&model.StandardStreamEvent{
		ID:    "resp_abc",
		Model: "gpt-4o",
		Usage: &model.StandardUsage{InputTokens: 5, OutputTokens: 2, TotalTokens: 7},
	}, state)
	if err != nil {
		t.Fatal(err)
	}
	combined += string(body3)

	// Collect event names in emission order.
	var seq []string
	for _, frame := range splitSSEFrames(combined) {
		name, _ := parseSSEFrame(frame)
		if name != "" {
			seq = append(seq, name)
		}
	}

	want := []string{
		"response.created",
		"response.in_progress",
		"response.output_item.added",  // for message item
		"response.content_part.added", // for output_text part
		"response.output_text.delta",  // hello
		"response.output_text.delta",  // " world"
		"response.output_text.done",
		"response.content_part.done",
		"response.output_item.done",
		"response.completed",
	}
	if len(seq) != len(want) {
		t.Fatalf("event count mismatch:\ngot:  %v\nwant: %v\nbody:\n%s", seq, want, combined)
	}
	for i, ev := range want {
		if seq[i] != ev {
			t.Errorf("seq[%d]: got %q, want %q\nfull seq: %v", i, seq[i], ev, seq)
		}
	}
}

// Subsequent text deltas in the same stream must NOT re-emit envelope-opening
// events. The flags MessageItemAdded / ContentPartAdded / CreatedSent are
// one-shot per stream.
func TestResponsesFormatter_SSE_TextStream_OpenersNotDuplicated(t *testing.T) {
	f := NewResponsesFormatter()
	state := &ResponsesSSEState{}

	_, _ = f.FormatEventWithState(&model.StandardStreamEvent{ID: "s", Model: "gpt-4o", TextDelta: "a"}, state)
	body2, _ := f.FormatEventWithState(&model.StandardStreamEvent{ID: "s", Model: "gpt-4o", TextDelta: "b"}, state)

	s := string(body2)
	for _, banned := range []string{
		"response.created",
		"response.in_progress",
		"response.output_item.added",
		"response.content_part.added",
	} {
		if strings.Contains(s, banned) {
			t.Errorf("second delta must NOT re-emit %q (one-shot per stream); body:\n%s", banned, s)
		}
	}
	if !strings.Contains(s, "response.output_text.delta") {
		t.Errorf("second delta should still emit output_text.delta; body:\n%s", s)
	}
}

// Stateless FormatEvent path (no state) is used by formatters that aren't
// part of the new lifecycle machine — must NOT change to avoid breaking
// other tests / paths. Only FormatEventWithState gets the new behavior.
func TestResponsesFormatter_SSE_StatelessFormatEvent_NoLifecycleEnvelope(t *testing.T) {
	f := NewResponsesFormatter()
	body, err := f.FormatEvent(&model.StandardStreamEvent{ID: "s", Model: "gpt-4o", TextDelta: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if !strings.Contains(s, "response.output_text.delta") {
		t.Errorf("stateless path should still emit text delta; got %s", s)
	}
	for _, banned := range []string{"response.created", "response.in_progress", "response.output_item.added", "response.content_part.added"} {
		if strings.Contains(s, banned) {
			t.Errorf("stateless FormatEvent must NOT emit %q (it has no state to track lifecycle); body:\n%s", banned, s)
		}
	}
}

// 见现有 line 110 "text != "" || len(message.ToolCalls) == 0" 分支)。
func TestResponsesFormatter_FormatResponse_ReasoningWithToolCalls(t *testing.T) {
	f := NewResponsesFormatter()
	std := &model.StandardResponse{
		ID: "resp_mix",
		Choices: []model.StandardChoice{{
			Message: model.StandardMessage{
				Role:             "assistant",
				ReasoningContent: "decide to call tool",
				ToolCalls: []model.ToolCall{{
					ID: "call_x", Type: "function",
					Function: model.FunctionCall{Name: "lookup", Arguments: `{}`},
				}},
			},
		}},
	}
	body, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	reasoningIdx := strings.Index(s, `"type":"reasoning"`)
	functionCallIdx := strings.Index(s, `"type":"function_call"`)
	if reasoningIdx < 0 || functionCallIdx < 0 {
		t.Fatalf("expected both reasoning and function_call in output, got %s", s)
	}
	if reasoningIdx > functionCallIdx {
		t.Errorf("reasoning must precede function_call, got reasoningIdx=%d functionCallIdx=%d", reasoningIdx, functionCallIdx)
	}
}
