package response

import (
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	chatproto "github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

// fakeSession returns a preconfigured event for any input. Useful for
// table-driven tests where we want to exercise the converter's state machine
// rather than upstream parsing.
type fakeSession struct {
	events []*model.StandardStreamEvent
	index  int
}

func (p *fakeSession) Feed([]byte) ([]model.StandardEvent, error) {
	if p.index >= len(p.events) {
		return nil, nil
	}
	ev := p.events[p.index]
	p.index++
	return []model.StandardEvent{streamEventToStandardEvent(ev)}, nil
}

func (p *fakeSession) Finalize() ([]model.StandardEvent, error) { return nil, nil }

func (p *fakeSession) FinalizeOnError(error) ([]model.StandardEvent, error) { return nil, nil }

func streamEventToStandardEvent(ev *model.StandardStreamEvent) model.StandardEvent {
	if ev == nil {
		return model.StandardEvent{}
	}
	out := model.StandardEvent{
		ID:                   ev.ID,
		Object:               ev.Object,
		Model:                ev.Model,
		OutputIndex:          ev.OutputIndex,
		NativeEventType:      ev.NativeEventType,
		ContentBlockType:     ev.ContentBlockType,
		Usage:                ev.Usage,
		FinishReason:         ev.FinishReason,
		ToolCallDeltas:       ev.ToolCallDeltas,
		CompletedToolCalls:   ev.CompletedToolCalls,
		InvalidToolCalls:     ev.InvalidToolCalls,
		RedactedThinkingData: ev.RedactedThinkingData,
		SignatureDelta:       ev.SignatureDelta,
	}
	switch {
	case ev.Done:
		out.Type = model.StandardEventTurnDone
	case ev.FinishReason != "" && ev.Usage != nil:
		out.Type = model.StandardEventUsage
	case ev.FinishReason != "":
		out.Type = model.StandardEventTurnDone
	case ev.Usage != nil:
		out.Type = model.StandardEventUsage
	case ev.TextDelta != "":
		out.Type = model.StandardEventText
		out.TextDelta = ev.TextDelta
	case ev.ReasoningDelta != "":
		out.Type = model.StandardEventReasoning
		out.ReasoningDelta = ev.ReasoningDelta
	case len(ev.ToolCallDeltas) > 0 || len(ev.CompletedToolCalls) > 0 || len(ev.InvalidToolCalls) > 0:
		out.Type = model.StandardEventTool
	default:
		// Native metadata-only events keep Type empty; standardEventsToStreamEvents
		// forwards them by NativeEventType / id fields.
	}
	return out
}

func TestSSEConverter_OpenAIChatDonePreservesCompletedToolCalls(t *testing.T) {
	converter := NewSSEConverter(chatproto.NewOpenAI(), NewOpenAIFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	events, err := converter.Convert([]byte(
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\""}}]}}]}`+"\n\n"+
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":":\"NYC\"}"}}]}}]}`+"\n\n"+
			"data: [DONE]\n\n",
	), &state)
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if len(events) != 4 {
		t.Fatalf("events len=%d, want two deltas + completed tool + done: %+v", len(events), events)
	}
	finalTool := events[2]
	if len(finalTool.ToolCallDeltas) != 0 {
		t.Fatalf("finalized tool event must not carry deltas: %+v", finalTool.ToolCallDeltas)
	}
	if len(finalTool.CompletedToolCalls) != 1 {
		t.Fatalf("completed tool calls = %+v, want one", finalTool.CompletedToolCalls)
	}
	call := finalTool.CompletedToolCalls[0]
	if call.ID != "call_1" || call.Function.Name != "get_weather" || call.Function.Arguments != `{"city":"NYC"}` {
		t.Fatalf("completed call = %+v", call)
	}
	if !events[3].Done {
		t.Fatalf("last event = %+v, want done", events[3])
	}
}

func TestSSEConverter_OpenAIChatEOFPreservesCompletedToolCalls(t *testing.T) {
	converter := NewSSEConverter(chatproto.NewOpenAI(), NewOpenAIFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	if _, err := converter.Convert([]byte(
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_lookup","type":"function","function":{"name":"lookup","arguments":"{\"q\""}}]}}]}`+"\n\n"+
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":":\"sf\"}"}}]}}]}`+"\n\n",
	), &state); err != nil {
		t.Fatalf("Convert: %v", err)
	}
	events, err := converter.Finalize(&state)
	if err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events len=%d, want completed tool + done: %+v", len(events), events)
	}
	if len(events[0].ToolCallDeltas) != 0 {
		t.Fatalf("finalized tool event must not carry deltas: %+v", events[0].ToolCallDeltas)
	}
	if len(events[0].CompletedToolCalls) != 1 {
		t.Fatalf("completed tool calls = %+v, want one", events[0].CompletedToolCalls)
	}
	call := events[0].CompletedToolCalls[0]
	if call.ID != "call_lookup" || call.Function.Name != "lookup" || call.Function.Arguments != `{"q":"sf"}` {
		t.Fatalf("completed call = %+v", call)
	}
	if !events[1].Done {
		t.Fatalf("last event = %+v, want done", events[1])
	}
}

func TestSSEConverter_OpenAIChatInvalidArgumentsPreserved(t *testing.T) {
	converter := NewSSEConverter(chatproto.NewOpenAI(), NewOpenAIFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	events, err := converter.Convert([]byte(
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"bad","type":"function","function":{"name":"bad_tool","arguments":"{\"unterminated\""}}]}}]}`+"\n\n"+
			"data: [DONE]\n\n",
	), &state)
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("events len=%d, want delta + invalid tool + done: %+v", len(events), events)
	}
	finalTool := events[1]
	if len(finalTool.ToolCallDeltas) != 0 {
		t.Fatalf("finalized tool event must not carry deltas: %+v", finalTool.ToolCallDeltas)
	}
	if len(finalTool.InvalidToolCalls) != 1 {
		t.Fatalf("invalid tool calls = %+v, want one", finalTool.InvalidToolCalls)
	}
	invalid := finalTool.InvalidToolCalls[0]
	if invalid.ID != "bad" || invalid.Name != "bad_tool" || invalid.Reason != "invalid_json_arguments" {
		t.Fatalf("invalid tool call = %+v", invalid)
	}
	if len(finalTool.CompletedToolCalls) != 0 {
		t.Fatalf("unexpected completed tool calls: %+v", finalTool.CompletedToolCalls)
	}
}

func TestSSEConverter_OpenAIPassthrough(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{TextDelta: "hello", OutputIndex: 0},
	}}
	converter := NewSSEConverterFromSession(session, NewOpenAIFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	events, err := converter.Convert([]byte("ignored"), &state)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 event for OpenAI passthrough, got %d", len(events))
	}
	if events[0].TextDelta != "hello" {
		t.Errorf("expected TextDelta=hello, got %q", events[0].TextDelta)
	}
	if state.OutputText.String() != "hello" {
		t.Errorf("expected OutputText accumulator to track text, got %q", state.OutputText.String())
	}
}

func TestSSEConverter_AnthropicExpansion_FirstChunkEmitsMessageStart(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{TextDelta: "hi", OutputIndex: 0, Role: "assistant"},
	}}
	converter := NewSSEConverterFromSession(session, NewAnthropicFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	events, err := converter.Convert([]byte("ignored"), &state)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	// Expect message_start, content_block_start(text), content_block_delta(text)
	if len(events) != 3 {
		t.Fatalf("expected 3 events for first text chunk, got %d", len(events))
	}
	wants := []string{"message_start", "content_block_start", "content_block_delta"}
	for i, w := range wants {
		if events[i].NativeEventType != w {
			t.Errorf("event[%d]: want %s, got %s", i, w, events[i].NativeEventType)
		}
	}
	if !state.Anthropic.MessageStarted {
		t.Error("expected MessageStarted=true after first chunk")
	}
	if events[0].ID == "" || !strings.HasPrefix(events[0].ID, "msg_") {
		t.Fatalf("expected generated Anthropic message id with msg_ prefix, got %q", events[0].ID)
	}
	if state.Anthropic.MessageID != events[0].ID {
		t.Fatalf("expected state MessageID=%q, got %q", events[0].ID, state.Anthropic.MessageID)
	}
}

func TestSSEConverter_AnthropicExpansion_PreservesUpstreamMessageID(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{ID: "chatcmpl-1", TextDelta: "hi", OutputIndex: 0, Role: "assistant"},
	}}
	converter := NewSSEConverterFromSession(session, NewAnthropicFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	events, err := converter.Convert([]byte("ignored"), &state)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(events) == 0 || events[0].NativeEventType != "message_start" {
		t.Fatalf("expected first event message_start, got %#v", events)
	}
	if events[0].ID != "chatcmpl-1" {
		t.Fatalf("expected upstream id to be preserved, got %q", events[0].ID)
	}
	if state.Anthropic.MessageID != "chatcmpl-1" {
		t.Fatalf("expected state MessageID=chatcmpl-1, got %q", state.Anthropic.MessageID)
	}
}

func TestSSEConverter_AnthropicExpansion_SecondChunkSkipsMessageStart(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{TextDelta: "hi", OutputIndex: 0, Role: "assistant"},
		{TextDelta: " there", OutputIndex: 0},
	}}
	converter := NewSSEConverterFromSession(session, NewAnthropicFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	// First chunk
	if _, err := converter.Convert([]byte("ignored"), &state); err != nil {
		t.Fatal(err)
	}
	// Second chunk should only emit content_block_delta
	events, err := converter.Convert([]byte("ignored"), &state)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 event on subsequent text chunk, got %d", len(events))
	}
	if events[0].NativeEventType != "content_block_delta" {
		t.Errorf("expected content_block_delta on second chunk, got %s", events[0].NativeEventType)
	}
	if events[0].TextDelta != " there" {
		t.Errorf("expected TextDelta=\" there\", got %q", events[0].TextDelta)
	}
}

func TestSSEConverter_AnthropicExpansion_ParallelToolCalls(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{
			OutputIndex: 0,
			ToolCallDeltas: []model.ToolCallDelta{
				{Index: 0, ID: "call_a", Type: "function", Function: model.FunctionCallDelta{Name: "get_weather"}},
				{Index: 1, ID: "call_b", Type: "function", Function: model.FunctionCallDelta{Name: "get_news"}},
			},
		},
	}}
	converter := NewSSEConverterFromSession(session, NewAnthropicFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	events, err := converter.Convert([]byte("ignored"), &state)
	if err != nil {
		t.Fatal(err)
	}
	// Expect: message_start + content_block_start(tool_a) + content_block_start(tool_b)
	// (no deltas since Function.Arguments is empty for both)
	if len(events) != 3 {
		t.Fatalf("expected 3 events for parallel tool starts, got %d", len(events))
	}
	if events[0].NativeEventType != "message_start" {
		t.Errorf("event[0]: expected message_start, got %s", events[0].NativeEventType)
	}
	for i := 1; i < 3; i++ {
		if events[i].NativeEventType != "content_block_start" {
			t.Errorf("event[%d]: expected content_block_start, got %s", i, events[i].NativeEventType)
		}
		if events[i].ContentBlockType != "tool_use" {
			t.Errorf("event[%d]: expected tool_use block, got %s", i, events[i].ContentBlockType)
		}
	}
	// Indices must differ for parallel tools
	if events[1].OutputIndex == events[2].OutputIndex {
		t.Errorf("expected distinct output indices for parallel tools, both got %d", events[1].OutputIndex)
	}
	if len(state.Anthropic.OpenOrder) != 2 {
		t.Errorf("expected 2 open blocks tracked, got %d", len(state.Anthropic.OpenOrder))
	}
}

func TestSSEConverter_AnthropicExpansion_FinishEmitsBlockStopsAndMessageDelta(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{TextDelta: "hi", OutputIndex: 0, Role: "assistant"},
		{FinishReason: "stop", Usage: &model.StandardUsage{InputTokens: 10, OutputTokens: 5}},
	}}
	converter := NewSSEConverterFromSession(session, NewAnthropicFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	if _, err := converter.Convert([]byte("ignored"), &state); err != nil {
		t.Fatal(err)
	}
	events, err := converter.Convert([]byte("ignored"), &state)
	if err != nil {
		t.Fatal(err)
	}
	// Expect: content_block_stop (closing the open text block), message_delta
	if len(events) != 2 {
		t.Fatalf("expected 2 events on finish, got %d", len(events))
	}
	if events[0].NativeEventType != "content_block_stop" {
		t.Errorf("event[0]: expected content_block_stop, got %s", events[0].NativeEventType)
	}
	if events[1].NativeEventType != "message_delta" {
		t.Errorf("event[1]: expected message_delta, got %s", events[1].NativeEventType)
	}
	if !state.SawUsage {
		t.Error("expected SawUsage=true after finish event with usage")
	}
}

func TestSSEConverter_AnthropicExpansion_DoneEmitsMessageStop(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{Done: true},
	}}
	converter := NewSSEConverterFromSession(session, NewAnthropicFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	events, err := converter.Convert([]byte("ignored"), &state)
	if err != nil {
		t.Fatal(err)
	}
	// Expect: message_start (auto-injected), message_stop
	if len(events) != 2 {
		t.Fatalf("expected 2 events for [DONE], got %d", len(events))
	}
	if events[0].NativeEventType != "message_start" {
		t.Errorf("event[0]: expected message_start, got %s", events[0].NativeEventType)
	}
	if events[1].NativeEventType != "message_stop" {
		t.Errorf("event[1]: expected message_stop, got %s", events[1].NativeEventType)
	}
}

func TestSSEConverter_NilEventReturnsNil(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{nil}}
	converter := NewSSEConverterFromSession(session, NewOpenAIFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	events, err := converter.Convert([]byte("ignored"), &state)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if events != nil {
		t.Errorf("expected nil events when parser returns nil, got %d", len(events))
	}
}

func TestSSEConverter_OutputTextAccumulator(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{TextDelta: "hello"},
		{TextDelta: " "},
		{TextDelta: "world"},
	}}
	converter := NewSSEConverterFromSession(session, NewOpenAIFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	for range 3 {
		if _, err := converter.Convert([]byte("ignored"), &state); err != nil {
			t.Fatal(err)
		}
	}
	if state.OutputText.String() != "hello world" {
		t.Errorf("expected accumulated text 'hello world', got %q", state.OutputText.String())
	}
}

func TestSSEConverter_LastIDObjectModelTracking(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{ID: "chatcmpl-1", Object: "chat.completion.chunk", Model: "gpt-4o"},
		{TextDelta: "hi"},
	}}
	converter := NewSSEConverterFromSession(session, NewOpenAIFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	if _, err := converter.Convert([]byte("ignored"), &state); err != nil {
		t.Fatal(err)
	}
	if _, err := converter.Convert([]byte("ignored"), &state); err != nil {
		t.Fatal(err)
	}
	if state.LastID != "chatcmpl-1" {
		t.Errorf("expected LastID=chatcmpl-1, got %q", state.LastID)
	}
	if state.LastObject != "chat.completion.chunk" {
		t.Errorf("expected LastObject=chat.completion.chunk, got %q", state.LastObject)
	}
	if state.LastModel != "gpt-4o" {
		t.Errorf("expected LastModel=gpt-4o, got %q", state.LastModel)
	}
}

func TestSSEConverter_EnrichStreamUsageFromBaseline(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{
			NativeEventType: "message_delta",
			Usage:           &model.StandardUsage{OutputTokens: 50},
		},
	}}
	baseline := SSEUsageBaseline{InputTokens: 100, CacheHitTokens: 20}
	converter := NewSSEConverterFromSession(session, NewOpenAIFormatter(), baseline)
	state := converter.InitState()

	events, err := converter.Convert([]byte("ignored"), &state)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	u := events[0].Usage
	if u.InputTokens != 100 {
		t.Errorf("expected InputTokens enriched to 100, got %d", u.InputTokens)
	}
	if u.PromptTokens != 100 {
		t.Errorf("expected PromptTokens enriched to 100, got %d", u.PromptTokens)
	}
	if u.CacheHitTokens != 20 {
		t.Errorf("expected CacheHitTokens enriched to 20, got %d", u.CacheHitTokens)
	}
}

func TestSSEConverter_EnrichDoesNotApplyToMessageStart(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{
			NativeEventType: "message_start",
			Usage:           &model.StandardUsage{},
		},
	}}
	baseline := SSEUsageBaseline{InputTokens: 100}
	converter := NewSSEConverterFromSession(session, NewOpenAIFormatter(), baseline)
	state := converter.InitState()

	events, err := converter.Convert([]byte("ignored"), &state)
	if err != nil {
		t.Fatal(err)
	}
	if events[0].Usage.InputTokens != 0 {
		t.Errorf("expected baseline NOT applied to message_start, got %d", events[0].Usage.InputTokens)
	}
}

func TestSSEConverter_SyntheticFinalUsageEvent_NoBaselineReturnsNil(t *testing.T) {
	converter := NewSSEConverterFromSession(&fakeSession{}, NewOpenAIFormatter(), SSEUsageBaseline{})
	state := converter.InitState()
	if ev := converter.SyntheticFinalUsageEvent(&state, SSEUsageBaseline{}, "stop", "gpt-4o"); ev != nil {
		t.Errorf("expected nil when baseline empty, got %+v", ev)
	}
}

func TestSSEConverter_SyntheticFinalUsageEvent_WithBaseline(t *testing.T) {
	converter := NewSSEConverterFromSession(&fakeSession{}, NewOpenAIFormatter(), SSEUsageBaseline{})
	state := converter.InitState()
	state.LastID = "chatcmpl-x"

	baseline := SSEUsageBaseline{InputTokens: 50, CacheHitTokens: 10}
	ev := converter.SyntheticFinalUsageEvent(&state, baseline, "stop", "gpt-4o")
	if ev == nil {
		t.Fatal("expected synthetic event with baseline")
	}
	if ev.ID != "chatcmpl-x" {
		t.Errorf("expected ID=chatcmpl-x, got %q", ev.ID)
	}
	if ev.Model != "gpt-4o" {
		t.Errorf("expected Model fallback to upstream model, got %q", ev.Model)
	}
	if ev.FinishReason != "stop" {
		t.Errorf("expected FinishReason=stop, got %q", ev.FinishReason)
	}
	if ev.Usage == nil || ev.Usage.InputTokens != 50 {
		t.Errorf("expected baseline usage, got %+v", ev.Usage)
	}
}

// Verify that converter doesn't perform IO — only its return values should
// reflect any output.
func TestSSEConverter_NoIOSideEffects(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{TextDelta: "hi"},
	}}
	converter := NewSSEConverterFromSession(session, NewAnthropicFormatter(), SSEUsageBaseline{})
	state := converter.InitState()

	events, err := converter.Convert([]byte("does not matter"), &state)
	if err != nil {
		t.Fatal(err)
	}
	// Render events to verify the returned data is sufficient (no hidden I/O dependency).
	for _, ev := range events {
		bs, err := converter.Formatter().FormatEvent(ev)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(bs), "event:") && !strings.HasPrefix(string(bs), "data:") {
			t.Errorf("formatted event should start with 'event:' or 'data:', got %q", string(bs))
		}
	}
}

// task #97: DeepSeek-R1 上游发 delta.reasoning_content 流式增量，OpenAI adapter
// 已识别为 event.ReasoningDelta（adapter_openai_test.go 已覆盖）。这里 lock-in
// 三种入站协议下的"端到端"行为，避免 sse_converter 或 formatter 退化时悄悄丢字段。

// OpenAI 入站：reasoning_content 原样透出 delta.reasoning_content
func TestSSE_DeepSeekR1Reasoning_OpenAIInbound_Passthrough(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{ReasoningDelta: "let me think..."},
	}}
	converter := NewSSEConverterFromSession(session, NewOpenAIFormatter(), SSEUsageBaseline{})
	state := converter.InitState()
	events, err := converter.Convert([]byte("data: ..."), &state)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 {
		t.Fatal("expected at least one event")
	}
	body, err := converter.Formatter().FormatEvent(events[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"reasoning_content":"let me think..."`) {
		t.Errorf("OpenAI inbound should pass through reasoning_content, got %s", body)
	}
}

// Anthropic 入站：reasoning_content → thinking_delta（同语义跨协议翻译）
func TestSSE_DeepSeekR1Reasoning_AnthropicInbound_ThinkingDelta(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{ReasoningDelta: "deliberating..."},
	}}
	converter := NewSSEConverterFromSession(session, NewAnthropicFormatter(), SSEUsageBaseline{})
	state := converter.InitState()
	events, err := converter.Convert([]byte("data: ..."), &state)
	if err != nil {
		t.Fatal(err)
	}
	hasThinking := false
	for _, ev := range events {
		body, err := converter.Formatter().FormatEvent(ev)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), `thinking_delta`) && strings.Contains(string(body), `deliberating...`) {
			hasThinking = true
			break
		}
	}
	if !hasThinking {
		t.Errorf("Anthropic inbound expected thinking_delta event, got %d events", len(events))
	}
}

// Gemini 入站：thinking 内容 silent drop（Gemini 协议本身不公开 thinking 文本）。
// 不应触发 panic / error，下游 chunk 输出忽略 ReasoningDelta 即可。
func TestSSE_DeepSeekR1Reasoning_GeminiInbound_SilentDrop(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{ReasoningDelta: "private thoughts"},
	}}
	converter := NewSSEConverterFromSession(session, NewGeminiFormatter(), SSEUsageBaseline{})
	state := converter.InitState()
	events, err := converter.Convert([]byte("data: ..."), &state)
	if err != nil {
		t.Fatalf("Gemini inbound should not error on ReasoningDelta-only event: %v", err)
	}
	// thinking 内容不该出现在客户端响应里（Gemini 协议不公开）
	for _, ev := range events {
		body, err := converter.Formatter().FormatEvent(ev)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "private thoughts") {
			t.Errorf("Gemini inbound must not leak thinking content, got %s", body)
		}
	}
}

// task #99: Anthropic redacted_thinking 跨协议行为锁定。
//   - Anthropic 入站：原样回写 redacted_thinking block（含 data 加密 blob），
//     Anthropic 客户端 multi-turn thread continuity 必需。
//   - OpenAI 入站：silent drop（加密 blob 不应跨协议泄露）。
//   - Gemini 入站：silent drop。

// Anthropic 入站：data 字段必须保留并出现在 content_block_start payload 里
func TestSSE_RedactedThinking_AnthropicInbound_Preserved(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{
			NativeEventType:      "content_block_start",
			ContentBlockType:     "redacted_thinking",
			OutputIndex:          0,
			RedactedThinkingData: "EmwKAhgC_encrypted_blob",
		},
	}}
	converter := NewSSEConverterFromSession(session, NewAnthropicFormatter(), SSEUsageBaseline{})
	state := converter.InitState()
	events, err := converter.Convert([]byte("data: ..."), &state)
	if err != nil {
		t.Fatal(err)
	}
	preserved := false
	for _, ev := range events {
		body, err := converter.Formatter().FormatEvent(ev)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), `"type":"redacted_thinking"`) &&
			strings.Contains(string(body), `EmwKAhgC_encrypted_blob`) {
			preserved = true
			break
		}
	}
	if !preserved {
		t.Errorf("Anthropic outbound MUST preserve redacted_thinking + data for thread continuity")
	}
}

// OpenAI 入站：加密 blob 必须不出现在客户端响应里
func TestSSE_RedactedThinking_OpenAIInbound_NoLeak(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{
			NativeEventType:      "content_block_start",
			ContentBlockType:     "redacted_thinking",
			OutputIndex:          0,
			RedactedThinkingData: "secret_encrypted_data",
		},
	}}
	converter := NewSSEConverterFromSession(session, NewOpenAIFormatter(), SSEUsageBaseline{})
	state := converter.InitState()
	events, err := converter.Convert([]byte("data: ..."), &state)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		body, err := converter.Formatter().FormatEvent(ev)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "secret_encrypted_data") ||
			strings.Contains(string(body), "redacted_thinking") {
			t.Errorf("OpenAI inbound must not leak redacted_thinking content, got %s", body)
		}
	}
}

// Gemini 入站：同样 silent drop
func TestSSE_RedactedThinking_GeminiInbound_NoLeak(t *testing.T) {
	session := &fakeSession{events: []*model.StandardStreamEvent{
		{
			NativeEventType:      "content_block_start",
			ContentBlockType:     "redacted_thinking",
			OutputIndex:          0,
			RedactedThinkingData: "private_encrypted_blob",
		},
	}}
	converter := NewSSEConverterFromSession(session, NewGeminiFormatter(), SSEUsageBaseline{})
	state := converter.InitState()
	events, err := converter.Convert([]byte("data: ..."), &state)
	if err != nil {
		t.Fatalf("Gemini inbound should not error on redacted_thinking event: %v", err)
	}
	for _, ev := range events {
		body, err := converter.Formatter().FormatEvent(ev)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "private_encrypted_blob") ||
			strings.Contains(string(body), "redacted_thinking") {
			t.Errorf("Gemini inbound must not leak redacted_thinking content, got %s", body)
		}
	}
}
