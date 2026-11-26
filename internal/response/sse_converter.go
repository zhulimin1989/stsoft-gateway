package response

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/streamsession"
)

var ErrUnsupportedStreamParser = errors.New("unsupported stream parser session")

// SSEState carries per-stream state across Convert calls. Mutated in place by
// the converter. Callers create one via SSEConverter.InitState() and pass it
// into every Convert invocation for the same stream.
type SSEState struct {
	SawUsage bool
	// SawDone is set when the formatter has emitted a terminal frame
	// (`data: [DONE]` for OpenAI, `event: message_stop` for Anthropic)
	// — either because upstream produced one (parser surfaces it as
	// event.Done) or because InjectFinalDoneIfNeeded synthesised it on
	// stream close. Makes InjectFinalDoneIfNeeded idempotent so the
	// same frame is never written twice even when normal-finish and
	// EOF-fallback paths both fire.
	SawDone           bool
	LastID            string
	LastObject        string
	LastModel         string
	ClientID          string
	ClientModel       string
	OutputText        bytes.Buffer
	Anthropic         AnthropicSSEState
	Responses         ResponsesSSEState
	OpenAIToolCallIDs map[int]string
}

// ResponsesSSEState tracks tool_call accumulators when the outbound formatter
// is OpenAI Responses. Keyed by ToolCallDelta.Index so concurrent tool calls
// in one turn don't get串. ResponsesFormatter.FormatEventWithState mutates this.
type ResponsesSSEState struct {
	Tools map[int]*ResponsesToolCallAccum
	// Emulated is set by the SSE transform writer for ResponsesModeEmulated.
	// It enables PR-E's stricter chat-SSE -> Responses-SSE lifecycle synthesis
	// without widening native passthrough or legacy compatible behavior.
	Emulated bool
	// Reasoning accumulates streaming reasoning_content (DeepSeek / o1-style
	// thinking) so FormatEventWithState can emit response.reasoning_summary_
	// text.delta per chunk and response.reasoning_summary_text.done at
	// stream end. nil means no reasoning has been seen yet on this stream.
	// PR-22BB followup (Task #9, 2026-05-23): without this, the Compatible
	// path silently dropped the entire reasoning section on /v1/responses
	// streaming with Chat upstreams that emit reasoning_content.
	Reasoning *ResponsesReasoningAccum
	// B-01 (2026-05-23 P-76) — text-message lifecycle state. Real OpenAI
	// Responses SSE wires text output as a 9-event envelope:
	//   response.created → response.in_progress
	//   → response.output_item.added (type=message)
	//   → response.content_part.added (type=output_text)
	//   → response.output_text.delta × N
	//   → response.output_text.done → response.content_part.done →
	//     response.output_item.done → response.completed
	// Codex CLI / openai-python ≥1.40 strictly track active item; missing
	// item.added / content_part.added makes them drop text deltas with
	// `OutputTextDelta without active item`. These flags drive synthesis
	// of the missing envelope on first text delta and before completed.
	CreatedSent      bool         // response.created emitted?
	InProgressSent   bool         // response.in_progress emitted?
	MessageItemID    string       // id used in output_item.added (text msg); reused on .done
	MessageStarted   bool         // response.output_item.added (type=message) emitted?
	ContentPartAdded bool         // response.content_part.added (type=output_text) emitted?
	TextBuf          bytes.Buffer // accumulated text for output_text.done

	// MessageOutputIndex is the output_index assigned to the text message item
	// when it opens. Allocated from NextOutputIndex so it never collides with a
	// preceding reasoning / function_call item (real OpenAI Responses requires
	// each output item to carry a distinct, monotonically increasing index;
	// Codex / openai-python track the active item by output_index, so a
	// collision drops the message's deltas with `OutputTextDelta without active
	// item`).
	MessageOutputIndex int
	// NextOutputIndex is the monotonic allocator for output_index. Each output
	// item (reasoning, message, every function_call) draws the next value the
	// first time it opens, in stream order. See allocOutputIndex.
	NextOutputIndex int

	// CompletedSent is set after a `response.completed` frame has been
	// emitted (either inline when a usage event arrived, or at EOF via
	// PR-RM-C's ForceCompletedFrame). Idempotency guard so the EOF
	// fallback and the inline usage-driven path never double-emit.
	CompletedSent bool
}

// allocOutputIndex hands out the next output_index in stream order. Output
// items (reasoning, message, function_call) call this exactly once, when they
// first open, so each gets a distinct, monotonically increasing index matching
// the OpenAI Responses wire contract.
func (s *ResponsesSSEState) allocOutputIndex() int {
	idx := s.NextOutputIndex
	s.NextOutputIndex++
	return idx
}

// ResponsesReasoningAccum is the per-stream reasoning_content state. ItemID
// is the gateway-issued response.output_item.added id; TextBuf accumulates
// the reasoning text across chunks for the final response.reasoning_summary_
// text.done frame + the response.completed envelope's output[type=reasoning]
// item.
type ResponsesReasoningAccum struct {
	ItemID      string
	TextBuf     bytes.Buffer
	Started     bool // emitted response.output_item.added (type=reasoning)?
	DoneSent    bool // emitted response.reasoning_summary_text.done + output_item.done?
	OutputIndex int  // output_index allocated when this reasoning item opened
}

// ResponsesToolCallAccum is a single tool_use call's running state across
// streamed chunks. ItemID is the gateway-issued response.output_item id;
// ArgBuffer accumulates partial JSON until the call closes.
type ResponsesToolCallAccum struct {
	ItemID      string
	CallID      string
	Name        string
	ArgBuffer   bytes.Buffer
	Started     bool // emitted response.output_item.added?
	Done        bool // emitted response.function_call_arguments.done?
	Invalid     bool // invalid finalized tool call; do not emit done/completed item
	OutputIndex int  // output_index allocated when this function_call item opened
}

// AnthropicSSEState tracks open content blocks when expanding Standard events
// into Anthropic-format SSE messages.
type AnthropicSSEState struct {
	MessageStarted bool
	MessageID      string
	NextIndex      int
	Blocks         map[string]AnthropicBlockState
	OpenOrder      []string
}

// AnthropicBlockState records the index and type of an open content block.
type AnthropicBlockState struct {
	Index int
	Type  string
}

// SSEUsageBaseline holds values cached on the request context that are used to
// fill in missing usage fields on stream events.
type SSEUsageBaseline struct {
	InputTokens      int
	OutputTokens     int
	TotalTokens      int
	ReasoningTokens  int
	CacheHitTokens   int
	CacheMissTokens  int
	CacheWriteTokens int
	// TokenExtras carries the vendor-original wire keys
	// (cached_tokens / cache_read_input_tokens / thoughtsTokenCount /
	// gemini_modality_*_tokens / openai_accepted_prediction_tokens ...)
	// the upstream parser pushed to rc.TokenExtras during the stream.
	// SyntheticFinalUsageEvent forwards this to StandardUsage.TokenExtras
	// so the formatter (OpenAI / Anthropic / Gemini) can reverse-project
	// vendor extras into the client-facing usage block. Without this,
	// streaming SSE clients lose cache/reasoning/modality breakdowns even
	// though UsageEvent surfaces them — Phase 2 2026-05-21 fix.
	TokenExtras map[string]int64
}

// SSEConverter parses upstream SSE chunks and produces standard stream events
// in the client's expected protocol shape. It is independent of any
// http.ResponseWriter; callers wrap it with SSETransformWriter for IO.
//
// Convert is deterministic given (chunk, state, converter config). It does not
// perform IO. State mutations are confined to the *SSEState argument.
type SSEConverter struct {
	parser            SSEEventParser
	session           streamsession.StreamParserSession
	unsupportedParser string
	formatter         ResponseFormatter
	baseline          SSEUsageBaseline
}

// NewSSEConverter builds a converter. parser and formatter are required;
// baseline supplies fallback usage values when upstream events omit them.
func NewSSEConverter(parser SSEEventParser, formatter ResponseFormatter, baseline SSEUsageBaseline) *SSEConverter {
	session, unsupported := newStreamParserSession(parser)
	return &SSEConverter{
		parser:            parser,
		session:           session,
		unsupportedParser: unsupported,
		formatter:         formatter,
		baseline:          baseline,
	}
}

// NewSSEConverterFromSession is a test/adapter seam for callers that already
// hold a stateful stream parser. Production construction must go through
// NewSSEConverter so named protocol adapters fail closed when no session is
// registered.
func NewSSEConverterFromSession(session streamsession.StreamParserSession, formatter ResponseFormatter, baseline SSEUsageBaseline) *SSEConverter {
	return &SSEConverter{
		session:   session,
		formatter: formatter,
		baseline:  baseline,
	}
}

// Formatter exposes the configured formatter so the IO wrapper can serialize
// the events Convert returns.
func (c *SSEConverter) Formatter() ResponseFormatter {
	return c.formatter
}

// InitState returns a fresh state suitable for a new stream.
func (c *SSEConverter) InitState() SSEState {
	return SSEState{
		Anthropic: AnthropicSSEState{Blocks: make(map[string]AnthropicBlockState)},
	}
}

// Convert parses one upstream SSE chunk and returns the events to emit
// downstream, along with the updated state. nil events with nil error means
// the chunk should be passed through unchanged (parser did not recognize it).
//
// When the parser implements SSEMultiEventParser (e.g. OpenAI for n>1
// multi-choice chunks), Convert iterates the returned slice and stitches
// state updates across the whole batch. The anthropic-formatter expansion
// at the tail runs per event so each choice still goes through the right
// content-block bookkeeping.
func (c *SSEConverter) Convert(chunk []byte, state *SSEState) ([]*model.StandardStreamEvent, error) {
	events, err := c.parseChunk(chunk)
	if err != nil || len(events) == 0 {
		return nil, err
	}
	return c.processStreamEvents(events, state), nil
}

// Finalize flushes parser-session terminal events for normal upstream EOF.
// It is idempotent at the session layer; sessions that already saw a protocol
// terminator return no events.
func (c *SSEConverter) Finalize(state *SSEState) ([]*model.StandardStreamEvent, error) {
	if c == nil || c.session == nil {
		return nil, nil
	}
	events, err := c.session.Finalize()
	if err != nil || len(events) == 0 {
		return nil, err
	}
	return c.processStreamEvents(standardEventsToStreamEvents(events), state), nil
}

// FinalizeOnError flushes parser-session terminal events for upstream read or
// transform errors. It keeps any completed/invalid tool lifecycle state that
// was accumulated before the error and appends an error event when supported.
func (c *SSEConverter) FinalizeOnError(cause error, state *SSEState) ([]*model.StandardStreamEvent, error) {
	if c == nil || c.session == nil {
		return nil, nil
	}
	events, err := c.session.FinalizeOnError(cause)
	if err != nil || len(events) == 0 {
		return nil, err
	}
	return c.processStreamEvents(standardEventsToStreamEvents(events), state), nil
}

func (c *SSEConverter) processStreamEvents(events []*model.StandardStreamEvent, state *SSEState) []*model.StandardStreamEvent {
	out := make([]*model.StandardStreamEvent, 0, len(events))
	for _, event := range events {
		if event == nil {
			continue
		}
		if len(event.CompletedToolCalls) > 0 || len(event.InvalidToolCalls) > 0 || event.ErrorMessage != "" || event.Done {
			if event.ID == "" {
				event.ID = state.LastID
			}
			if event.Object == "" {
				event.Object = state.LastObject
			}
			if event.Model == "" {
				event.Model = state.LastModel
			}
		}
		c.enrichStreamUsage(event, state)
		if shouldNormalizeStreamUsage(event) && event.Usage != nil && event.Usage.HasValues() {
			event.Usage.Normalize()
		}
		if shouldMarkSawUsage(event) {
			state.SawUsage = true
		}
		if event.Done {
			// Upstream emitted a real terminator (OpenAI [DONE] /
			// Anthropic message_stop). Mark SawDone so the EOF-path
			// InjectFinalDoneIfNeeded does not double-write.
			state.SawDone = true
		}
		if event.TextDelta != "" {
			state.OutputText.WriteString(event.TextDelta)
		}
		if event.ID != "" {
			state.LastID = event.ID
		}
		if event.Object != "" {
			state.LastObject = event.Object
		}
		if event.Model != "" {
			state.LastModel = event.Model
		}
		if event.Usage != nil || event.FinishReason != "" {
			if event.OutputText == "" {
				event.OutputText = state.OutputText.String()
			}
		}
		if c.formatter != nil && c.formatter.Name() == "anthropic" {
			out = append(out, expandAnthropicEvents(event, &state.Anthropic)...)
		} else {
			out = append(out, event)
		}
	}
	return out
}

// parseChunk uses StreamParserSession as the parser of record. The old
// stateless ParseEvent / ParseEvents fallback is intentionally gone: a named
// production parser without a registered session is a release-time bug and
// must fail closed instead of byte-passthroughing an incompatible stream.
func (c *SSEConverter) parseChunk(chunk []byte) ([]*model.StandardStreamEvent, error) {
	if c.session != nil {
		events, err := c.session.Feed(chunk)
		if err != nil || len(events) == 0 {
			return nil, err
		}
		return standardEventsToStreamEvents(events), nil
	}
	if c.unsupportedParser != "" {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedStreamParser, c.unsupportedParser)
	}
	return nil, fmt.Errorf("%w: unnamed", ErrUnsupportedStreamParser)
}

type namedSSEParser interface {
	Name() string
}

func newStreamParserSession(parser SSEEventParser) (streamsession.StreamParserSession, string) {
	named, ok := parser.(namedSSEParser)
	if !ok || named == nil {
		return nil, ""
	}
	name := named.Name()
	switch name {
	case "openai_chat", "azure_openai_chat", "doubao_ark_chat", "zhipu_v4_chat":
		return streamsession.NewOpenAIChatSSESession(), ""
	case "anthropic_messages":
		return streamsession.NewAnthropicMessagesSSESession(), ""
	case "gemini_generate":
		return streamsession.NewGeminiGenerateSSESession(), ""
	case "openai_responses":
		return streamsession.NewOpenAIResponsesSSESession(), ""
	default:
		return nil, name
	}
}

func standardEventsToStreamEvents(events []model.StandardEvent) []*model.StandardStreamEvent {
	out := make([]*model.StandardStreamEvent, 0, len(events))
	for _, event := range events {
		base := &model.StandardStreamEvent{
			ID:                   event.ID,
			Object:               event.Object,
			Model:                event.Model,
			OutputIndex:          event.OutputIndex,
			NativeEventType:      event.NativeEventType,
			ContentBlockType:     event.ContentBlockType,
			RedactedThinkingData: event.RedactedThinkingData,
			SignatureDelta:       event.SignatureDelta,
			Usage:                event.Usage,
			ErrorMessage:         event.ErrorMessage,
			ErrorCode:            event.ErrorCode,
		}
		switch event.Type {
		case "":
			if event.NativeEventType != "" || event.ID != "" || event.Object != "" || event.Model != "" {
				out = append(out, base)
			}
		case model.StandardEventText:
			base.TextDelta = event.TextDelta
			out = append(out, base)
		case model.StandardEventReasoning:
			base.ReasoningDelta = event.ReasoningDelta
			out = append(out, base)
		case model.StandardEventTool:
			base.ToolCallDeltas = append([]model.ToolCallDelta(nil), event.ToolCallDeltas...)
			base.CompletedToolCalls = append([]model.ToolCall(nil), event.CompletedToolCalls...)
			base.InvalidToolCalls = append([]model.InvalidToolCall(nil), event.InvalidToolCalls...)
			if len(base.ToolCallDeltas) > 0 || len(base.CompletedToolCalls) > 0 || len(base.InvalidToolCalls) > 0 {
				out = append(out, base)
			}
		case model.StandardEventError:
			if base.ErrorMessage == "" {
				base.ErrorMessage = "upstream stream error"
			}
			if base.ErrorCode == "" {
				base.ErrorCode = "stream_error"
			}
			out = append(out, base)
		case model.StandardEventUsage:
			base.Usage = event.Usage
			base.FinishReason = event.FinishReason
			out = append(out, base)
		case model.StandardEventTurnDone:
			if event.FinishReason != "" {
				finish := *base
				finish.FinishReason = event.FinishReason
				if event.NativeEventType == "gemini.finish" {
					finish.NativeEventType = ""
				}
				out = append(out, &finish)
				if event.NativeEventType == "gemini.finish" {
					done := *base
					done.FinishReason = ""
					done.NativeEventType = ""
					done.Done = true
					out = append(out, &done)
				}
				continue
			}
			done := *base
			done.Done = true
			out = append(out, &done)
		}
	}
	return out
}

// SyntheticFinalUsageEvent constructs a final usage event from the supplied
// baseline when upstream did not emit one. Returns nil if usage has no
// values. The baseline argument lets callers read live counters at injection
// time (e.g. from RequestContext) rather than at converter construction.
func (c *SSEConverter) SyntheticFinalUsageEvent(state *SSEState, baseline SSEUsageBaseline, finishReason, upstreamModel string) *model.StandardStreamEvent {
	usage := model.StandardUsage{
		InputTokens:           baseline.InputTokens,
		OutputTokens:          baseline.OutputTokens,
		TotalTokens:           baseline.TotalTokens,
		ReasoningTokens:       baseline.ReasoningTokens,
		CacheHitTokens:        baseline.CacheHitTokens,
		CacheWriteTokens:      baseline.CacheWriteTokens,
		PromptCacheHitTokens:  baseline.CacheHitTokens,
		PromptCacheMissTokens: baseline.CacheMissTokens,
		TokenExtras:           baseline.TokenExtras,
	}
	usage.Normalize()
	if !usage.HasValues() {
		return nil
	}
	event := &model.StandardStreamEvent{
		ID:           state.LastID,
		Object:       state.LastObject,
		Model:        state.LastModel,
		Usage:        &usage,
		OutputText:   state.OutputText.String(),
		FinishReason: finishReason,
	}
	if event.Object == "" {
		event.Object = "chat.completion.chunk"
	}
	if event.Model == "" && upstreamModel != "" {
		event.Model = upstreamModel
	}
	return event
}

// FinalEvents prepares the events emitted by SyntheticFinalUsageEvent for the
// configured formatter, applying Anthropic expansion when needed.
func (c *SSEConverter) FinalEvents(state *SSEState, event *model.StandardStreamEvent) []*model.StandardStreamEvent {
	if event == nil {
		return nil
	}
	if c.formatter != nil && c.formatter.Name() == "anthropic" {
		return expandAnthropicEvents(event, &state.Anthropic)
	}
	return []*model.StandardStreamEvent{event}
}

func (c *SSEConverter) enrichStreamUsage(event *model.StandardStreamEvent, state *SSEState) {
	if c == nil || event == nil || event.Usage == nil {
		return
	}
	if event.NativeEventType != "message_delta" {
		return
	}
	if event.Usage.InputTokens == 0 && c.baseline.InputTokens > 0 {
		event.Usage.InputTokens = c.baseline.InputTokens
	}
	if event.Usage.PromptTokens == 0 && c.baseline.InputTokens > 0 {
		event.Usage.PromptTokens = c.baseline.InputTokens
	}
	if event.Usage.CacheHitTokens == 0 && c.baseline.CacheHitTokens > 0 {
		event.Usage.CacheHitTokens = c.baseline.CacheHitTokens
	}
	if event.Usage.CacheWriteTokens == 0 && c.baseline.CacheWriteTokens > 0 {
		event.Usage.CacheWriteTokens = c.baseline.CacheWriteTokens
	}
	if event.Usage.PromptCacheHitTokens == 0 && c.baseline.CacheHitTokens > 0 {
		event.Usage.PromptCacheHitTokens = c.baseline.CacheHitTokens
	}
	if event.Usage.PromptCacheMissTokens == 0 && c.baseline.CacheMissTokens > 0 {
		event.Usage.PromptCacheMissTokens = c.baseline.CacheMissTokens
	}
	_ = state
}

// expandAnthropicEvents takes a single standard event and produces the sequence
// of Anthropic SSE events that represent it (message_start, content_block_*,
// message_delta, message_stop). The provided AnthropicSSEState is mutated to
// track open blocks across calls.
func expandAnthropicEvents(event *model.StandardStreamEvent, state *AnthropicSSEState) []*model.StandardStreamEvent {
	if event == nil {
		return nil
	}
	if event.NativeEventType != "" {
		return []*model.StandardStreamEvent{event}
	}

	var out []*model.StandardStreamEvent
	ensureAnthropicMessageStart(&out, event, state)

	if event.TextDelta != "" {
		idx := ensureAnthropicBlock(&out, fmt.Sprintf("text:%d", event.OutputIndex), "text", event, state)
		out = append(out, cloneStreamEvent(event, func(dst *model.StandardStreamEvent) {
			dst.NativeEventType = "content_block_delta"
			dst.ContentBlockType = "text"
			dst.OutputIndex = idx
			dst.ToolCallDeltas = nil
			dst.ReasoningDelta = ""
		}))
	}

	if event.ReasoningDelta != "" {
		idx := ensureAnthropicBlock(&out, fmt.Sprintf("thinking:%d", event.OutputIndex), "thinking", event, state)
		out = append(out, cloneStreamEvent(event, func(dst *model.StandardStreamEvent) {
			dst.NativeEventType = "content_block_delta"
			dst.ContentBlockType = "thinking"
			dst.OutputIndex = idx
			dst.TextDelta = ""
			dst.ToolCallDeltas = nil
		}))
	}

	for _, tc := range event.ToolCallDeltas {
		// 2026-05-25: 严格用 Index dedup。OpenAI-format 上游对同一个 tool_call
		// 只在首帧发 id+name，续帧只发 arguments（Index 相同、ID 为空）。原先
		// 用 "tool:"+ID 当 key 会让续帧落到 "tool_index:N" 这个完全不同的桶,
		// 给同一个工具开了第二个 content_block_start（且没 id 没 name），
		// 后续所有 input_json_delta 全挂到第二个块上。Claude CLI wrap 时
		// `block.id.slice(0,24)` 在 undefined 上炸出 H.slice 崩溃。回归用例：
		// TestSSEConverter_AnthropicExpansion_ToolUseContinuationChunkSameBlock
		key := fmt.Sprintf("tool_index:%d", tc.Index)
		idx := ensureAnthropicToolBlock(&out, key, event, tc, state)
		if tc.Function.Arguments != "" {
			out = append(out, cloneStreamEvent(event, func(dst *model.StandardStreamEvent) {
				dst.NativeEventType = "content_block_delta"
				dst.ContentBlockType = "tool_use"
				dst.OutputIndex = idx
				dst.TextDelta = ""
				dst.ReasoningDelta = ""
				dst.ToolCallDeltas = []model.ToolCallDelta{tc}
			}))
		}
	}

	if event.Usage != nil || event.FinishReason != "" {
		out = append(out, closeAnthropicBlocks(event, state)...)
		out = append(out, cloneStreamEvent(event, func(dst *model.StandardStreamEvent) {
			dst.NativeEventType = "message_delta"
			dst.ContentBlockType = ""
			dst.TextDelta = ""
			dst.ReasoningDelta = ""
			dst.ToolCallDeltas = nil
		}))
	}

	if event.Done {
		out = append(out, closeAnthropicBlocks(event, state)...)
		out = append(out, cloneStreamEvent(event, func(dst *model.StandardStreamEvent) {
			dst.NativeEventType = "message_stop"
			dst.ContentBlockType = ""
			dst.TextDelta = ""
			dst.ReasoningDelta = ""
			dst.ToolCallDeltas = nil
		}))
	}

	if len(out) == 0 {
		return []*model.StandardStreamEvent{event}
	}
	return out
}

func ensureAnthropicMessageStart(out *[]*model.StandardStreamEvent, src *model.StandardStreamEvent, state *AnthropicSSEState) {
	if state.MessageStarted {
		return
	}
	state.MessageStarted = true
	if state.MessageID == "" {
		state.MessageID = anthropicMessageID(src.ID)
	}
	*out = append(*out, cloneStreamEvent(src, func(dst *model.StandardStreamEvent) {
		dst.NativeEventType = "message_start"
		dst.ID = state.MessageID
		dst.ContentBlockType = ""
		dst.TextDelta = ""
		dst.ReasoningDelta = ""
		dst.ToolCallDeltas = nil
		dst.Done = false
		if dst.Role == "" {
			dst.Role = "assistant"
		}
	}))
}

func ensureAnthropicBlock(out *[]*model.StandardStreamEvent, key, blockType string, src *model.StandardStreamEvent, state *AnthropicSSEState) int {
	if state.Blocks == nil {
		state.Blocks = make(map[string]AnthropicBlockState)
	}
	if existing, ok := state.Blocks[key]; ok {
		return existing.Index
	}
	index := state.NextIndex
	state.NextIndex++
	state.Blocks[key] = AnthropicBlockState{Index: index, Type: blockType}
	state.OpenOrder = append(state.OpenOrder, key)
	*out = append(*out, cloneStreamEvent(src, func(dst *model.StandardStreamEvent) {
		dst.NativeEventType = "content_block_start"
		dst.ContentBlockType = blockType
		dst.OutputIndex = index
		dst.TextDelta = ""
		dst.ReasoningDelta = ""
		dst.Done = false
		dst.ToolCallDeltas = nil
	}))
	return index
}

func ensureAnthropicToolBlock(out *[]*model.StandardStreamEvent, key string, src *model.StandardStreamEvent, tc model.ToolCallDelta, state *AnthropicSSEState) int {
	if state.Blocks == nil {
		state.Blocks = make(map[string]AnthropicBlockState)
	}
	if existing, ok := state.Blocks[key]; ok {
		return existing.Index
	}
	index := state.NextIndex
	state.NextIndex++
	state.Blocks[key] = AnthropicBlockState{Index: index, Type: "tool_use"}
	state.OpenOrder = append(state.OpenOrder, key)
	*out = append(*out, cloneStreamEvent(src, func(dst *model.StandardStreamEvent) {
		dst.NativeEventType = "content_block_start"
		dst.ContentBlockType = "tool_use"
		dst.OutputIndex = index
		dst.TextDelta = ""
		dst.ReasoningDelta = ""
		dst.Done = false
		dst.ToolCallDeltas = []model.ToolCallDelta{{
			Index: tc.Index,
			ID:    tc.ID,
			Type:  tc.Type,
			Function: model.FunctionCallDelta{
				Name: tc.Function.Name,
			},
		}}
	}))
	return index
}

func closeAnthropicBlocks(src *model.StandardStreamEvent, state *AnthropicSSEState) []*model.StandardStreamEvent {
	if len(state.OpenOrder) == 0 {
		return nil
	}
	var out []*model.StandardStreamEvent
	for _, key := range state.OpenOrder {
		block, ok := state.Blocks[key]
		if !ok {
			continue
		}
		out = append(out, cloneStreamEvent(src, func(dst *model.StandardStreamEvent) {
			dst.NativeEventType = "content_block_stop"
			dst.ContentBlockType = block.Type
			dst.OutputIndex = block.Index
			dst.TextDelta = ""
			dst.ReasoningDelta = ""
			dst.ToolCallDeltas = nil
			dst.Done = false
		}))
		delete(state.Blocks, key)
	}
	state.OpenOrder = nil
	return out
}
