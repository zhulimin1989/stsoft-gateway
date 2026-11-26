package response

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

// ResponsesFormatter renders an internal StandardResponse as an OpenAI
// Responses-API shaped envelope.
//
// This formatter is the Compatible/Emulated half of /v1/responses
// support (see model.ResponsesMode* doc): the inbound request was
// adapted into our generic StandardRequest, dispatched via the
// chat-completions / Anthropic / Gemini code path, and the resulting
// StandardResponse is now re-shaped into the Responses envelope here.
//
// Stateful native Responses features (server-managed conversation,
// response_id chaining, multi-turn tool state) are NOT supported by
// this formatter — they require ResponsesModeNativePassthrough.
type ResponsesFormatter struct{}

func NewResponsesFormatter() *ResponsesFormatter { return &ResponsesFormatter{} }

// sseFrameFromPayload marshals a Responses SSE payload and emits the
// `event: <type>\ndata: <json>\n\n` frame required by OpenAI Responses spec
// (M-8). Without the explicit event: header strict SDKs (openai-python ≥
// 1.40) treat all frames as generic data events and structured handlers
// (e.g. `on_text_delta`) never fire.
func sseFrameFromPayload(payload map[string]any) ([]byte, error) {
	eventName, _ := payload["type"].(string)
	frame, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if eventName == "" {
		// Spec-compliant fallback: omit event: line so the client treats
		// it as a default "message" event. Should be unreachable in
		// well-formed Responses frames.
		return fmt.Appendf(nil, "data: %s\n\n", frame), nil
	}
	return fmt.Appendf(nil, "event: %s\ndata: %s\n\n", eventName, frame), nil
}
func (f *ResponsesFormatter) Name() string        { return "responses" }
func (f *ResponsesFormatter) ContentType() string { return "application/json" }

type responsesAPIResponse struct {
	ID     string `json:"id"`
	Object string `json:"object"`
	// CreatedAt is the unix timestamp when this response was produced.
	// Real OpenAI Responses API always emits; SDKs (openai-python,
	// codex CLI, openclaw) declare it as required on their pydantic
	// model. Set by FormatResponse when unset. 2026-05-25 wire-shape fix.
	CreatedAt  int64                 `json:"created_at"`
	Model      string                `json:"model"`
	Status     string                `json:"status"`
	Output     []responsesOutputItem `json:"output"`
	OutputText string                `json:"output_text,omitempty"`
	Usage      responsesUsage        `json:"usage"`
}

type responsesOutputItem struct {
	ID        string                   `json:"id,omitempty"`
	Type      string                   `json:"type"`
	Status    string                   `json:"status,omitempty"`
	Role      string                   `json:"role,omitempty"`
	Content   []responsesOutputContent `json:"content,omitempty"`
	CallID    string                   `json:"call_id,omitempty"`
	Name      string                   `json:"name,omitempty"`
	Arguments string                   `json:"arguments,omitempty"`
	// PR-22BB: only emitted on type=reasoning. Carries the DeepSeek/o1-style
	// reasoning_content as a single summary_text part. Multi-part split is
	// YAGNI — upstream Chat responses deliver reasoning as one blob.
	Summary *[]responsesSummary `json:"summary,omitempty"`
}

type responsesOutputContent struct {
	Type        string `json:"type"`
	Text        string `json:"text,omitempty"`
	Annotations []any  `json:"annotations,omitempty"`
}

// responsesSummary is one entry inside a reasoning output item's summary array.
type responsesSummary struct {
	Type string `json:"type"` // "summary_text"
	Text string `json:"text"`
}

func responsesSummaryArray(parts ...responsesSummary) *[]responsesSummary {
	summary := make([]responsesSummary, 0, len(parts))
	summary = append(summary, parts...)
	return &summary
}

type responsesUsage struct {
	InputTokens           int `json:"input_tokens"`
	OutputTokens          int `json:"output_tokens"`
	TotalTokens           int `json:"total_tokens"`
	CacheHitTokens        int `json:"cache_hit_tokens,omitempty"`
	CacheWriteTokens      int `json:"cache_write_tokens,omitempty"`
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens,omitempty"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens,omitempty"`
	// InputTokensDetails / OutputTokensDetails have no omitempty —
	// modern Responses API always emits these nested objects (sub-keys
	// at 0 default). Auto-allocated by FormatResponse so the JSON output
	// is well-formed even when the upstream adapter didn't set them.
	// 2026-05-25 wire-shape conformance fix.
	InputTokensDetails  *responsesInputTokenDetails  `json:"input_tokens_details"`
	OutputTokensDetails *responsesOutputTokenDetails `json:"output_tokens_details"`
}

type responsesInputTokenDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

type responsesOutputTokenDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

func (f *ResponsesFormatter) FormatResponse(std *model.StandardResponse) ([]byte, error) {
	std.Usage.Normalize()

	// 2026-05-25 wire-shape conformance: created_at always emitted.
	createdAt := std.Created
	if createdAt == 0 {
		createdAt = nowUnix()
	}

	resp := responsesAPIResponse{
		ID:        std.ID,
		Object:    "response",
		CreatedAt: createdAt,
		Model:     std.Model,
		Status:    responsesStatusFromFinishReason(firstChoiceFinishReason(std)),
		Usage: responsesUsage{
			InputTokens:           std.Usage.InputTokens,
			OutputTokens:          std.Usage.OutputTokens,
			TotalTokens:           std.Usage.TotalTokens,
			CacheHitTokens:        std.Usage.CacheHitTokens,
			CacheWriteTokens:      std.Usage.CacheWriteTokens,
			PromptCacheHitTokens:  std.Usage.PromptCacheHitTokens,
			PromptCacheMissTokens: std.Usage.PromptCacheMissTokens,
		},
	}
	// 2026-05-25 wire-shape conformance: input_tokens_details and
	// output_tokens_details always present (sub-keys default 0).
	cachedTokens := 0
	if std.Usage.PromptTokensDetails != nil {
		cachedTokens = std.Usage.PromptTokensDetails.CachedTokens
	}
	resp.Usage.InputTokensDetails = &responsesInputTokenDetails{
		CachedTokens: cachedTokens,
	}
	reasoningTokens := 0
	if std.Usage.CompletionTokensDetails != nil {
		reasoningTokens = std.Usage.CompletionTokensDetails.ReasoningTokens
	}
	resp.Usage.OutputTokensDetails = &responsesOutputTokenDetails{
		ReasoningTokens: reasoningTokens,
	}

	for _, choice := range std.Choices {
		choiceStatus := responsesStatusFromFinishReason(choice.FinishReason)
		// PR-22BB: reasoning_content (DeepSeek / o1-style thinking) must
		// emit BEFORE function_call/message in the output array so codex CLI
		// and other Responses clients render the "thinking..." UI phase
		// correctly. The streaming half is handled by sse_converter +
		// ResponsesSSEState; this is the non-streaming counterpart.
		if choice.Message.ReasoningContent != "" {
			resp.Output = append(resp.Output, responsesOutputItem{
				ID:     std.ID + "_reasoning",
				Type:   "reasoning",
				Status: choiceStatus,
				Summary: responsesSummaryArray(responsesSummary{
					Type: "summary_text",
					Text: choice.Message.ReasoningContent,
				}),
			})
		}

		if len(choice.Message.ToolCalls) > 0 {
			for _, tc := range choice.Message.ToolCalls {
				resp.Output = append(resp.Output, responsesOutputItem{
					ID:        tc.ID,
					Type:      "function_call",
					Status:    choiceStatus,
					CallID:    tc.ID,
					Name:      tc.Function.Name,
					Arguments: tc.Function.Arguments,
				})
			}
		}

		text := extractTextContent(choice.Message.Content)
		if text != "" || len(choice.Message.ToolCalls) == 0 {
			resp.Output = append(resp.Output, responsesOutputItem{
				ID:     std.ID + "_msg",
				Type:   "message",
				Status: choiceStatus,
				Role:   "assistant",
				Content: []responsesOutputContent{{
					Type:        "output_text",
					Text:        text,
					Annotations: []any{},
				}},
			})
			if resp.OutputText == "" {
				resp.OutputText = text
			}
		}
	}

	if len(resp.Output) == 0 {
		resp.Output = []responsesOutputItem{{
			ID:     std.ID + "_msg",
			Type:   "message",
			Status: "completed",
			Role:   "assistant",
			Content: []responsesOutputContent{{
				Type:        "output_text",
				Text:        "",
				Annotations: []any{},
			}},
		}}
	}

	return json.Marshal(resp)
}

func firstChoiceFinishReason(std *model.StandardResponse) string {
	if std == nil || len(std.Choices) == 0 {
		return ""
	}
	return std.Choices[0].FinishReason
}

func responsesStatusFromFinishReason(reason string) string {
	switch reason {
	case "", "stop", "tool_calls", "function_call":
		return "completed"
	case "length", "content_filter", "refusal":
		return "incomplete"
	default:
		return "completed"
	}
}

func (f *ResponsesFormatter) FormatEvent(event *model.StandardStreamEvent) ([]byte, error) {
	// Stateless path — kept for callers that don't carry SSEState (single-event
	// rendering in tests). Stateful streaming uses FormatEventWithState below.
	return f.formatEventInner(event, nil)
}

// FormatEventWithState renders one streamed StandardStreamEvent into the OpenAI
// Responses SSE wire shape with cross-stream accumulator state. The state holds
// per-stream tool_call accumulators so partial-JSON arguments can be surfaced as
// response.function_call_arguments.delta and the closing response.completed
// can include the assembled function_call output items.
//
// task #107: Without this stateful path, cross-protocol streaming tool calls
// (any inbound + any upstream that emits tool_use mid-stream) silently dropped
// the function_call arguments — same shape as LiteLLM #25321.
func (f *ResponsesFormatter) FormatEventWithState(event *model.StandardStreamEvent, state *ResponsesSSEState) ([]byte, error) {
	return f.formatEventInner(event, state)
}

func (f *ResponsesFormatter) formatEventInner(event *model.StandardStreamEvent, state *ResponsesSSEState) ([]byte, error) {
	if event == nil || event.Done {
		return nil, nil
	}

	frames := make([][]byte, 0, 4)

	// B-01 (2026-05-23 P-76): synthesize lifecycle envelope-opening events
	// on first text delta when state is available. Stateless callers (those
	// using FormatEvent without state) keep the old minimal behavior to
	// avoid breaking non-Codex paths that don't need the full envelope.
	if state != nil && event.TextDelta != "" {
		openerFrames, err := f.maybeEmitTextOpeners(event, state)
		if err != nil {
			return nil, err
		}
		frames = append(frames, openerFrames...)
	}

	// Text deltas — accumulate into state buf for the eventual .done frame
	// when state is provided.
	if event.TextDelta != "" {
		if state != nil {
			state.TextBuf.WriteString(event.TextDelta)
		}
		// output_index must reference the message item's allocated index
		// (set by maybeEmitTextOpeners, which runs above on first text delta),
		// not event.OutputIndex (= upstream choice.Index, always 0). A preceding
		// reasoning item also lives at 0, so reusing 0 here makes Codex bind the
		// delta to the already-closed reasoning item → `OutputTextDelta without
		// active item`. Stateless callers keep event.OutputIndex (no opener ran).
		outputIndex := event.OutputIndex
		if state != nil {
			outputIndex = state.MessageOutputIndex
		}
		payload := map[string]any{
			"type":         "response.output_text.delta",
			"response_id":  event.ID,
			"output_index": outputIndex,
			"delta":        event.TextDelta,
		}
		// B-01 (2026-05-23 P-76): real OpenAI Responses wire includes
		// item_id + content_index on output_text.delta so clients can
		// look up the active item / content_part to bind the delta to.
		// Codex CLI logs `OutputTextDelta without active item` if these
		// are missing (item lookup falls back to "no active item"). When
		// state is provided we have a stable MessageItemID from the
		// opener; without state (stateless callers) we omit the fields
		// to keep backward compatibility with older clients.
		if state != nil && state.MessageItemID != "" {
			payload["item_id"] = state.MessageItemID
			payload["content_index"] = 0
		}
		sse, err := sseFrameFromPayload(payload)
		if err != nil {
			return nil, err
		}
		frames = append(frames, sse)
	}

	// Reasoning deltas (DeepSeek / o1-style reasoning_content). Task #9
	// (2026-05-23): without this branch the entire reasoning segment was
	// silently dropped on /v1/responses streaming with Chat upstreams that
	// emit reasoning_content. Without state we can't accumulate across
	// chunks (no place to remember "we already emitted output_item.added"),
	// so stateless callers fall through silently — same trade-off as
	// ToolCallDeltas above.
	if state != nil && event.ReasoningDelta != "" {
		reasoningFrames, err := f.handleReasoningDelta(event, state)
		if err != nil {
			return nil, err
		}
		frames = append(frames, reasoningFrames...)
	}

	// Tool call deltas — only handled when state is provided. Without state
	// there's no place to accumulate partial args across chunks, so callers
	// that take this branch must use FormatEventWithState.
	if state != nil && len(event.ToolCallDeltas) > 0 {
		toolFrames, err := f.handleToolDeltas(event, state)
		if err != nil {
			return nil, err
		}
		frames = append(frames, toolFrames...)
	}
	if state != nil && len(event.CompletedToolCalls) > 0 {
		completedToolFrames, err := f.applyCompletedToolCalls(event, state)
		if err != nil {
			return nil, err
		}
		frames = append(frames, completedToolFrames...)
	}
	if state != nil && len(event.InvalidToolCalls) > 0 {
		f.markInvalidToolCalls(event, state)
		failed, err := f.emitInvalidToolCallFrame(event)
		if err != nil {
			return nil, err
		}
		frames = append(frames, failed...)
		state.CompletedSent = true
	}
	if event.ErrorMessage != "" {
		failed, err := f.emitStreamErrorFrame(event)
		if err != nil {
			return nil, err
		}
		frames = append(frames, failed...)
		if state != nil {
			state.CompletedSent = true
		}
	}

	// Final usage frame (response.completed). Once tool accumulators exist in
	// state, fold them into the completed output[] as function_call items —
	// see #107.
	//
	// `!CompletedSent` idempotency guard: some upstreams (Kimi/Moonshot) emit
	// usage TWICE — once nested in the finish chunk's choices[0].usage and once
	// as a trailing top-level usage chunk — so this path can be entered twice
	// with usage-bearing events. Without the guard it emitted response.completed
	// (plus the whole closing envelope) twice. The inject / force / native
	// passthrough paths already guard on CompletedSent; this one was the gap.
	// Token accounting is unaffected (it lives on rc, not this SSE frame).
	if event.Usage != nil && event.Usage.HasValues() && (state == nil || !state.CompletedSent) {
		event.Usage.Normalize()
		// Emit reasoning_summary_text.done + output_item.done for the
		// accumulated reasoning section BEFORE the tool/completed frames,
		// matching the order codex CLI / sub2api wire expectations
		// (reasoning closes first, then tools, then response wraps up).
		// Task #9 (2026-05-23).
		if state != nil && state.Reasoning != nil && state.Reasoning.Started && !state.Reasoning.DoneSent {
			doneFrames, err := f.emitReasoningDoneFrames(state)
			if err != nil {
				return nil, err
			}
			frames = append(frames, doneFrames...)
		}
		// Emit function_call_arguments.done for each accumulated tool call,
		// then the response.completed envelope. Per OpenAI Responses spec the
		// .done frame finalizes the streamed args before the response wraps up.
		if state != nil && len(state.Tools) > 0 {
			doneFrames, err := f.emitToolDoneFrames(state)
			if err != nil {
				return nil, err
			}
			frames = append(frames, doneFrames...)
		}

		// B-01 (2026-05-23 P-76): close the text-message envelope BEFORE
		// response.completed. Real wire spec emits:
		//   output_text.done → content_part.done → output_item.done → completed
		// Skip if MessageStarted was never set (no text deltas in this stream).
		if state != nil && state.MessageStarted {
			doneFrames, err := f.emitTextDoneFrames(event, state)
			if err != nil {
				return nil, err
			}
			frames = append(frames, doneFrames...)
		}

		completed := f.buildCompleted(event, state)
		sse, err := sseFrameFromPayload(map[string]any{
			"type":     "response.completed",
			"response": completed,
		})
		if err != nil {
			return nil, err
		}
		frames = append(frames, sse)
		if state != nil {
			state.CompletedSent = true
		}
	}

	if len(frames) == 0 {
		return nil, nil
	}
	out := make([]byte, 0, len(frames[0])+64)
	for _, frame := range frames {
		out = append(out, frame...)
	}
	return out, nil
}

// maybeEmitTextOpeners emits the lifecycle envelope events that real OpenAI
// Responses SSE wires before any output_text.delta (B-01, P-76):
//
//	response.created (once per stream)
//	response.in_progress (once per stream)
//	response.output_item.added (type=message) — once per message item
//	response.content_part.added (type=output_text) — once per content part
//
// All state flags are one-shot per stream. Codex CLI / openai-python ≥1.40
// require these to be present in order before any output_text.delta —
// otherwise the deltas are dropped with "OutputTextDelta without active item".
func (f *ResponsesFormatter) maybeEmitTextOpeners(event *model.StandardStreamEvent, state *ResponsesSSEState) ([][]byte, error) {
	if state == nil {
		return nil, nil
	}
	frames, err := f.maybeEmitResponseOpeners(event, state)
	if err != nil {
		return nil, err
	}
	// Close any open reasoning item BEFORE opening the message item. Real
	// OpenAI Responses fully finalizes the reasoning item (reasoning_summary_
	// text.done + output_item.done) before emitting the message's
	// output_item.added. Codex 0.141's active-item state machine logs
	// `OutputTextDelta without active item` when the message's text deltas
	// arrive while the reasoning item is still open (openai/codex#16801 — the
	// stream state machine is brittle when an item's deltas arrive while a
	// different item is still active). emitReasoningDoneFrames is idempotent
	// (DoneSent guard), so the later usage-path call becomes a no-op.
	if state.Reasoning != nil && state.Reasoning.Started && !state.Reasoning.DoneSent {
		doneFrames, derr := f.emitReasoningDoneFrames(state)
		if derr != nil {
			return nil, derr
		}
		frames = append(frames, doneFrames...)
	}
	if !state.MessageStarted {
		state.MessageItemID = "msg_" + event.ID
		if event.ID == "" {
			state.MessageItemID = "msg_anon"
		}
		// Allocate this message item's output_index in stream order (after any
		// preceding reasoning / function_call item) instead of reusing
		// event.OutputIndex (= choice.Index, always 0). Reused everywhere this
		// message item is referenced: content_part / output_text deltas + done.
		state.MessageOutputIndex = state.allocOutputIndex()
		sse, err := sseFrameFromPayload(map[string]any{
			"type":         "response.output_item.added",
			"output_index": state.MessageOutputIndex,
			"item": responsesOutputItem{
				ID:      state.MessageItemID,
				Type:    "message",
				Status:  "in_progress",
				Role:    "assistant",
				Content: []responsesOutputContent{},
			},
		})
		if err != nil {
			return nil, err
		}
		frames = append(frames, sse)
		state.MessageStarted = true
	}
	if !state.ContentPartAdded {
		sse, err := sseFrameFromPayload(map[string]any{
			"type":          "response.content_part.added",
			"item_id":       state.MessageItemID,
			"output_index":  state.MessageOutputIndex,
			"content_index": 0,
			"part": responsesOutputContent{
				Type: "output_text",
				Text: "",
			},
		})
		if err != nil {
			return nil, err
		}
		frames = append(frames, sse)
		state.ContentPartAdded = true
	}
	return frames, nil
}

func (f *ResponsesFormatter) maybeEmitResponseOpeners(event *model.StandardStreamEvent, state *ResponsesSSEState) ([][]byte, error) {
	if state == nil {
		return nil, nil
	}
	var frames [][]byte
	if !state.CreatedSent {
		respObj := map[string]any{
			"id":     event.ID,
			"object": "response",
			"model":  event.Model,
			"status": "in_progress",
			"output": []any{},
		}
		sse, err := sseFrameFromPayload(map[string]any{
			"type":     "response.created",
			"response": respObj,
		})
		if err != nil {
			return nil, err
		}
		frames = append(frames, sse)
		state.CreatedSent = true
	}
	if !state.InProgressSent {
		respObj := map[string]any{
			"id":     event.ID,
			"object": "response",
			"model":  event.Model,
			"status": "in_progress",
			"output": []any{},
		}
		sse, err := sseFrameFromPayload(map[string]any{
			"type":     "response.in_progress",
			"response": respObj,
		})
		if err != nil {
			return nil, err
		}
		frames = append(frames, sse)
		state.InProgressSent = true
	}
	return frames, nil
}

// emitTextDoneFrames closes the text-message envelope opened by
// maybeEmitTextOpeners. Emits the matching .done lifecycle frames before
// response.completed (B-01):
//
//	response.output_text.done → response.content_part.done → response.output_item.done
func (f *ResponsesFormatter) emitTextDoneFrames(event *model.StandardStreamEvent, state *ResponsesSSEState) ([][]byte, error) {
	if state == nil || !state.MessageStarted {
		return nil, nil
	}
	finalText := state.TextBuf.String()
	var frames [][]byte
	sse, err := sseFrameFromPayload(map[string]any{
		"type":          "response.output_text.done",
		"item_id":       state.MessageItemID,
		"output_index":  state.MessageOutputIndex,
		"content_index": 0,
		"text":          finalText,
	})
	if err != nil {
		return nil, err
	}
	frames = append(frames, sse)

	sse, err = sseFrameFromPayload(map[string]any{
		"type":          "response.content_part.done",
		"item_id":       state.MessageItemID,
		"output_index":  state.MessageOutputIndex,
		"content_index": 0,
		"part": responsesOutputContent{
			Type: "output_text",
			Text: finalText,
		},
	})
	if err != nil {
		return nil, err
	}
	frames = append(frames, sse)

	sse, err = sseFrameFromPayload(map[string]any{
		"type":         "response.output_item.done",
		"output_index": state.MessageOutputIndex,
		"item": responsesOutputItem{
			ID:     state.MessageItemID,
			Type:   "message",
			Status: "completed",
			Role:   "assistant",
			Content: []responsesOutputContent{{
				Type: "output_text",
				Text: finalText,
			}},
		},
	})
	if err != nil {
		return nil, err
	}
	frames = append(frames, sse)

	return frames, nil
}

// handleReasoningDelta emits the per-chunk Responses streaming events for
// the reasoning section: response.output_item.added (type=reasoning) on
// first sighting + response.reasoning_summary_text.delta on every chunk
// that carries non-empty ReasoningDelta. Mirrors handleToolDeltas's
// "Started flag + first-time output_item.added" pattern.
//
// output_index is allocated from state.NextOutputIndex when the reasoning item
// first opens — normally 0, since the Responses spec emits reasoning as the
// first item in the output array, before message/function_call items. The
// allocator (not a hardcoded 0) guarantees the message/function_call items that
// follow get distinct indices instead of colliding at 0.
func (f *ResponsesFormatter) handleReasoningDelta(event *model.StandardStreamEvent, state *ResponsesSSEState) ([][]byte, error) {
	if state.Reasoning == nil {
		itemID := "rs_" + event.ID
		if event.ID == "" {
			itemID = "rs_anon"
		}
		// Reasoning is the first output item to open on a thinking stream, so it
		// allocates its output_index here (normally 0). Stored on the accum and
		// reused for the delta + done frames so the index stays stable and the
		// message / function_call items that follow get distinct indices.
		state.Reasoning = &ResponsesReasoningAccum{ItemID: itemID, OutputIndex: state.allocOutputIndex()}
	}
	var frames [][]byte
	if !state.Reasoning.Started {
		openerFrames, err := f.maybeEmitResponseOpeners(event, state)
		if err != nil {
			return nil, err
		}
		frames = append(frames, openerFrames...)
		sse, err := sseFrameFromPayload(map[string]any{
			"type":         "response.output_item.added",
			"output_index": state.Reasoning.OutputIndex,
			"item": responsesOutputItem{
				ID:      state.Reasoning.ItemID,
				Type:    "reasoning",
				Status:  "in_progress",
				Summary: responsesSummaryArray(),
			},
		})
		if err != nil {
			return nil, err
		}
		frames = append(frames, sse)
		state.Reasoning.Started = true
	}
	state.Reasoning.TextBuf.WriteString(event.ReasoningDelta)
	sse, err := sseFrameFromPayload(map[string]any{
		"type":          "response.reasoning_summary_text.delta",
		"item_id":       state.Reasoning.ItemID,
		"output_index":  state.Reasoning.OutputIndex,
		"summary_index": 0,
		"delta":         event.ReasoningDelta,
	})
	if err != nil {
		return nil, err
	}
	frames = append(frames, sse)
	return frames, nil
}

// emitReasoningDoneFrames sends the closing pair for an accumulated reasoning
// section: response.reasoning_summary_text.done (carrying the assembled
// text) followed by response.output_item.done (status=completed). Idempotent:
// marks DoneSent so repeated calls don't double-fire.
func (f *ResponsesFormatter) emitReasoningDoneFrames(state *ResponsesSSEState) ([][]byte, error) {
	if state == nil || state.Reasoning == nil || !state.Reasoning.Started || state.Reasoning.DoneSent {
		return nil, nil
	}
	text := state.Reasoning.TextBuf.String()
	var frames [][]byte
	doneText, err := sseFrameFromPayload(map[string]any{
		"type":          "response.reasoning_summary_text.done",
		"item_id":       state.Reasoning.ItemID,
		"output_index":  state.Reasoning.OutputIndex,
		"summary_index": 0,
		"text":          text,
	})
	if err != nil {
		return nil, err
	}
	frames = append(frames, doneText)
	doneItem, err := sseFrameFromPayload(map[string]any{
		"type":         "response.output_item.done",
		"output_index": state.Reasoning.OutputIndex,
		"item": responsesOutputItem{
			ID:     state.Reasoning.ItemID,
			Type:   "reasoning",
			Status: "completed",
			Summary: responsesSummaryArray(responsesSummary{
				Type: "summary_text",
				Text: text,
			}),
		},
	})
	if err != nil {
		return nil, err
	}
	frames = append(frames, doneItem)
	state.Reasoning.DoneSent = true
	return frames, nil
}

// handleToolDeltas emits the per-chunk Responses streaming events for tool
// calls: response.output_item.added on first sighting + response.function_call_
// arguments.delta on every chunk that carries non-empty Arguments.
func (f *ResponsesFormatter) handleToolDeltas(event *model.StandardStreamEvent, state *ResponsesSSEState) ([][]byte, error) {
	if state.Tools == nil {
		state.Tools = make(map[int]*ResponsesToolCallAccum)
	}
	var frames [][]byte
	for _, td := range event.ToolCallDeltas {
		acc, ok := state.Tools[td.Index]
		if !ok {
			// Allocate a global output_index at creation (in stream order, after
			// any reasoning / earlier tool item) rather than reusing td.Index
			// (the upstream tool slot, 0-based) which would collide with a
			// reasoning item at 0. Set before any added/delta frame references it.
			acc = &ResponsesToolCallAccum{OutputIndex: state.allocOutputIndex()}
			state.Tools[td.Index] = acc
		}
		// Capture metadata from whichever delta carries it (first chunk usually).
		if td.ID != "" && acc.CallID == "" {
			acc.CallID = td.ID
			acc.ItemID = "fc_" + td.ID
		}
		if td.Function.Name != "" && acc.Name == "" {
			acc.Name = td.Function.Name
		}

		// Emit response.output_item.added once per accumulator the first time
		// we see enough metadata to identify the call (CallID + Name).
		if !acc.Started && acc.CallID != "" && acc.Name != "" {
			if state.Emulated {
				openerFrames, err := f.maybeEmitResponseOpeners(event, state)
				if err != nil {
					return nil, err
				}
				frames = append(frames, openerFrames...)
			}
			// Close any open reasoning item before opening this function_call
			// item, matching OpenAI's "finalize reasoning, then open next item"
			// lifecycle (see maybeEmitTextOpeners / openai/codex#16801).
			if state.Reasoning != nil && state.Reasoning.Started && !state.Reasoning.DoneSent {
				doneFrames, derr := f.emitReasoningDoneFrames(state)
				if derr != nil {
					return nil, derr
				}
				frames = append(frames, doneFrames...)
			}
			sse, err := sseFrameFromPayload(map[string]any{
				"type":         "response.output_item.added",
				"output_index": acc.OutputIndex,
				"item": responsesOutputItem{
					ID:        acc.ItemID,
					Type:      "function_call",
					Status:    "in_progress",
					CallID:    acc.CallID,
					Name:      acc.Name,
					Arguments: "",
				},
			})
			if err != nil {
				return nil, err
			}
			frames = append(frames, sse)
			acc.Started = true
		}

		// Stream the args delta if present.
		if td.Function.Arguments != "" {
			acc.ArgBuffer.WriteString(td.Function.Arguments)
			sse, err := sseFrameFromPayload(map[string]any{
				"type":         "response.function_call_arguments.delta",
				"item_id":      acc.ItemID,
				"output_index": acc.OutputIndex,
				"delta":        td.Function.Arguments,
			})
			if err != nil {
				return nil, err
			}
			frames = append(frames, sse)
		}
	}
	return frames, nil
}

func (f *ResponsesFormatter) applyCompletedToolCalls(event *model.StandardStreamEvent, state *ResponsesSSEState) ([][]byte, error) {
	if state == nil || len(event.CompletedToolCalls) == 0 {
		return nil, nil
	}
	if state.Tools == nil {
		state.Tools = make(map[int]*ResponsesToolCallAccum)
	}
	var frames [][]byte
	for _, call := range event.CompletedToolCalls {
		idx, acc := findResponsesToolAccum(state, call.ID)
		if acc == nil {
			idx = nextResponsesToolIndex(state)
			acc = &ResponsesToolCallAccum{OutputIndex: state.allocOutputIndex()}
			state.Tools[idx] = acc
		}
		previousArgs := acc.ArgBuffer.String()
		if acc.CallID == "" {
			acc.CallID = call.ID
		}
		if acc.ItemID == "" && acc.CallID != "" {
			acc.ItemID = "fc_" + acc.CallID
		}
		if acc.Name == "" {
			acc.Name = call.Function.Name
		}
		if state.Emulated && !acc.Started && acc.CallID != "" && acc.Name != "" {
			openerFrames, err := f.maybeEmitResponseOpeners(event, state)
			if err != nil {
				return nil, err
			}
			frames = append(frames, openerFrames...)
			// Close any open reasoning item before opening this function_call
			// item (see maybeEmitTextOpeners / openai/codex#16801).
			if state.Reasoning != nil && state.Reasoning.Started && !state.Reasoning.DoneSent {
				doneFrames, derr := f.emitReasoningDoneFrames(state)
				if derr != nil {
					return nil, derr
				}
				frames = append(frames, doneFrames...)
			}
			sse, err := sseFrameFromPayload(map[string]any{
				"type":         "response.output_item.added",
				"output_index": acc.OutputIndex,
				"item": responsesOutputItem{
					ID:        acc.ItemID,
					Type:      "function_call",
					Status:    "in_progress",
					CallID:    acc.CallID,
					Name:      acc.Name,
					Arguments: "",
				},
			})
			if err != nil {
				return nil, err
			}
			frames = append(frames, sse)
			acc.Started = true
		}

		finalArgs := call.Function.Arguments
		remainingArgs := remainingToolArguments(previousArgs, finalArgs)
		if state.Emulated && remainingArgs != "" && acc.ItemID != "" {
			acc.ArgBuffer.WriteString(remainingArgs)
			sse, err := sseFrameFromPayload(map[string]any{
				"type":         "response.function_call_arguments.delta",
				"item_id":      acc.ItemID,
				"output_index": acc.OutputIndex,
				"delta":        remainingArgs,
			})
			if err != nil {
				return nil, err
			}
			frames = append(frames, sse)
			continue
		}
		if acc.ArgBuffer.Len() == 0 && finalArgs != "" {
			acc.ArgBuffer.WriteString(finalArgs)
		}
	}
	return frames, nil
}

func remainingToolArguments(previousArgs, finalArgs string) string {
	if finalArgs == "" {
		return ""
	}
	if previousArgs == "" {
		return finalArgs
	}
	if strings.HasPrefix(finalArgs, previousArgs) {
		return finalArgs[len(previousArgs):]
	}
	return ""
}

func (f *ResponsesFormatter) markInvalidToolCalls(event *model.StandardStreamEvent, state *ResponsesSSEState) {
	if state == nil || len(event.InvalidToolCalls) == 0 {
		return
	}
	if state.Tools == nil {
		state.Tools = make(map[int]*ResponsesToolCallAccum)
	}
	for _, invalid := range event.InvalidToolCalls {
		idx := invalid.Index
		acc := state.Tools[idx]
		if acc == nil {
			acc = &ResponsesToolCallAccum{}
			state.Tools[idx] = acc
		}
		if acc.CallID == "" {
			acc.CallID = invalid.ID
		}
		if acc.ItemID == "" && acc.CallID != "" {
			acc.ItemID = "fc_" + acc.CallID
		}
		if acc.Name == "" {
			acc.Name = invalid.Name
		}
		if acc.ArgBuffer.Len() == 0 && invalid.Arguments != "" {
			acc.ArgBuffer.WriteString(invalid.Arguments)
		}
		acc.Invalid = true
		acc.Done = true
	}
}

func (f *ResponsesFormatter) emitInvalidToolCallFrame(event *model.StandardStreamEvent) ([][]byte, error) {
	details := make([]map[string]any, 0, len(event.InvalidToolCalls))
	for _, invalid := range event.InvalidToolCalls {
		details = append(details, map[string]any{
			"index":     invalid.Index,
			"call_id":   invalid.ID,
			"name":      invalid.Name,
			"arguments": invalid.Arguments,
			"reason":    invalid.Reason,
		})
	}
	responseID := event.ID
	if responseID == "" {
		responseID = "resp_stream_error"
	}
	payload := map[string]any{
		"type": "response.failed",
		"response": map[string]any{
			"id":     responseID,
			"object": "response",
			"model":  event.Model,
			"status": "failed",
			"output": []any{},
			"error": map[string]any{
				"code":    "invalid_tool_call",
				"message": "streamed tool call could not be finalized",
				"details": details,
			},
		},
	}
	sse, err := sseFrameFromPayload(payload)
	if err != nil {
		return nil, err
	}
	return [][]byte{sse}, nil
}

func (f *ResponsesFormatter) emitStreamErrorFrame(event *model.StandardStreamEvent) ([][]byte, error) {
	responseID := event.ID
	if responseID == "" {
		responseID = "resp_stream_error"
	}
	code := event.ErrorCode
	if code == "" {
		code = "stream_error"
	}
	payload := map[string]any{
		"type": "response.failed",
		"response": map[string]any{
			"id":     responseID,
			"object": "response",
			"model":  event.Model,
			"status": "failed",
			"output": []any{},
			"error": map[string]any{
				"code":    code,
				"message": event.ErrorMessage,
			},
		},
	}
	sse, err := sseFrameFromPayload(payload)
	if err != nil {
		return nil, err
	}
	return [][]byte{sse}, nil
}

// emitToolDoneFrames emits one response.function_call_arguments.done frame per
// accumulated tool call, in stable index order. Idempotent: marks acc.Done so
// repeated emit calls don't double-fire.
func (f *ResponsesFormatter) emitToolDoneFrames(state *ResponsesSSEState) ([][]byte, error) {
	if state == nil || len(state.Tools) == 0 {
		return nil, nil
	}
	indices := make([]int, 0, len(state.Tools))
	for idx := range state.Tools {
		indices = append(indices, idx)
	}
	for i := 1; i < len(indices); i++ {
		for j := i; j > 0 && indices[j-1] > indices[j]; j-- {
			indices[j-1], indices[j] = indices[j], indices[j-1]
		}
	}
	var frames [][]byte
	for _, idx := range indices {
		acc := state.Tools[idx]
		if acc == nil || acc.Done || acc.Invalid || acc.CallID == "" || acc.Name == "" {
			continue
		}
		sse, err := sseFrameFromPayload(map[string]any{
			"type":         "response.function_call_arguments.done",
			"item_id":      acc.ItemID,
			"output_index": acc.OutputIndex,
			"arguments":    acc.ArgBuffer.String(),
		})
		if err != nil {
			return nil, err
		}
		frames = append(frames, sse)
		if state.Emulated {
			sse, err = sseFrameFromPayload(map[string]any{
				"type":         "response.output_item.done",
				"output_index": acc.OutputIndex,
				"item": responsesOutputItem{
					ID:        acc.ItemID,
					Type:      "function_call",
					Status:    "completed",
					CallID:    acc.CallID,
					Name:      acc.Name,
					Arguments: acc.ArgBuffer.String(),
				},
			})
			if err != nil {
				return nil, err
			}
			frames = append(frames, sse)
		}
		acc.Done = true
	}
	return frames, nil
}

func appendCompletedToolOutputItems(output []responsesOutputItem, state *ResponsesSSEState) []responsesOutputItem {
	if state == nil || len(state.Tools) == 0 {
		return output
	}
	indices := make([]int, 0, len(state.Tools))
	for idx := range state.Tools {
		indices = append(indices, idx)
	}
	for i := 1; i < len(indices); i++ {
		for j := i; j > 0 && indices[j-1] > indices[j]; j-- {
			indices[j-1], indices[j] = indices[j], indices[j-1]
		}
	}
	for _, idx := range indices {
		acc := state.Tools[idx]
		if acc == nil || acc.Invalid || acc.CallID == "" || acc.Name == "" {
			continue
		}
		output = append(output, responsesOutputItem{
			ID:        acc.ItemID,
			Type:      "function_call",
			Status:    "completed",
			CallID:    acc.CallID,
			Name:      acc.Name,
			Arguments: acc.ArgBuffer.String(),
		})
	}
	return output
}

func findResponsesToolAccum(state *ResponsesSSEState, callID string) (int, *ResponsesToolCallAccum) {
	if state == nil || len(state.Tools) == 0 || callID == "" {
		return 0, nil
	}
	for idx, acc := range state.Tools {
		if acc != nil && acc.CallID == callID {
			return idx, acc
		}
	}
	return 0, nil
}

func nextResponsesToolIndex(state *ResponsesSSEState) int {
	next := 0
	if state == nil {
		return next
	}
	for idx := range state.Tools {
		if idx >= next {
			next = idx + 1
		}
	}
	return next
}

// buildCompleted assembles the response.completed payload, including any
// accumulated tool_call function_call output items.
func (f *ResponsesFormatter) buildCompleted(event *model.StandardStreamEvent, state *ResponsesSSEState) responsesAPIResponse {
	completed := responsesAPIResponse{
		ID:         event.ID,
		Object:     "response",
		Model:      event.Model,
		Status:     "completed",
		OutputText: event.OutputText,
		Usage: responsesUsage{
			InputTokens:           event.Usage.InputTokens,
			OutputTokens:          event.Usage.OutputTokens,
			TotalTokens:           event.Usage.TotalTokens,
			CacheHitTokens:        event.Usage.CacheHitTokens,
			CacheWriteTokens:      event.Usage.CacheWriteTokens,
			PromptCacheHitTokens:  event.Usage.PromptCacheHitTokens,
			PromptCacheMissTokens: event.Usage.PromptCacheMissTokens,
		},
	}
	if event.Usage.PromptTokensDetails != nil && event.Usage.PromptTokensDetails.CachedTokens > 0 {
		completed.Usage.InputTokensDetails = &responsesInputTokenDetails{
			CachedTokens: event.Usage.PromptTokensDetails.CachedTokens,
		}
	}
	if event.Usage.CompletionTokensDetails != nil {
		completed.Usage.OutputTokensDetails = &responsesOutputTokenDetails{
			ReasoningTokens: event.Usage.CompletionTokensDetails.ReasoningTokens,
		}
	}

	// Emit accumulated reasoning item first (before function_call / message),
	// matching the non-streaming FormatResponse output order and codex CLI
	// rendering expectations (reasoning shown in "thinking..." UI phase).
	// Task #9 (2026-05-23).
	if state != nil && state.Reasoning != nil && state.Reasoning.Started {
		completed.Output = append(completed.Output, responsesOutputItem{
			ID:     state.Reasoning.ItemID,
			Type:   "reasoning",
			Status: "completed",
			Summary: responsesSummaryArray(responsesSummary{
				Type: "summary_text",
				Text: state.Reasoning.TextBuf.String(),
			}),
		})
	}

	// Emit accumulated function_call items first, in index order. Multi tool
	// calls in one turn are rare but supported.
	completed.Output = appendCompletedToolOutputItems(completed.Output, state)

	// Always include the message item if there's any output text. When the
	// turn is purely a tool_call (no text), we still emit a placeholder
	// message item to keep the response.completed shape stable for clients
	// that index output[0].
	if event.OutputText != "" || len(completed.Output) == 0 {
		messageItemID := event.ID + "_msg"
		if state != nil && state.MessageItemID != "" {
			messageItemID = state.MessageItemID
		}
		completed.Output = append(completed.Output, responsesOutputItem{
			ID:     messageItemID,
			Type:   "message",
			Status: "completed",
			Role:   "assistant",
			Content: []responsesOutputContent{{
				Type:        "output_text",
				Text:        event.OutputText,
				Annotations: []any{},
			}},
		})
	}
	return completed
}

// ForceCompletedFrame synthesises a terminal `response.completed` SSE
// frame independent of whether upstream produced a usage block. Used by
// PR-RM-C as the EOF safety-net for Compatible mode: when neither the
// inline usage-driven path (FormatEventWithState) nor InjectFinalUsage
// produced a completed frame, the gateway still must terminate the
// stream with `response.completed` or Codex / openai-python ≥1.40 will
// treat the stream as unterminated and retry the same turn.
//
// Pre-PR-RM-C behaviour: gateway silently emitted EOF without the
// terminal frame, sniff_log 20260526T1044*.log → Codex retried 4 times,
// each retry appended the partial response to input, finally cancelled.
//
// State updates:
//   - Closes any open text-message envelope (output_text.done →
//     content_part.done → output_item.done) so the wire stays well-formed.
//   - Marks state.CompletedSent so the inline-usage path can skip
//     re-emitting if it arrives later (defensive — race already impossible
//     since FormatEventWithState only runs from drain goroutine).
//
// usage param: pass non-nil when you DO have token data (e.g. estimated
// fallback). Pass nil to emit usage:{} — better than no frame at all.
func (f *ResponsesFormatter) ForceCompletedFrame(state *ResponsesSSEState, responseID, model string, usage *responsesUsage) ([]byte, error) {
	if state == nil || state.CompletedSent {
		return nil, nil
	}
	var frames [][]byte

	if state.Reasoning != nil && state.Reasoning.Started && !state.Reasoning.DoneSent {
		doneFrames, err := f.emitReasoningDoneFrames(state)
		if err != nil {
			return nil, err
		}
		frames = append(frames, doneFrames...)
	}
	if len(state.Tools) > 0 {
		doneFrames, err := f.emitToolDoneFrames(state)
		if err != nil {
			return nil, err
		}
		frames = append(frames, doneFrames...)
	}

	// Close any half-open text-message envelope. Real OpenAI wire emits
	// output_text.done → content_part.done → output_item.done BEFORE
	// response.completed; honour the order so SDKs that strictly track
	// item lifecycle (codex CLI, openai-python>=1.40) don't trip.
	if state.MessageStarted && state.MessageItemID != "" {
		text := state.TextBuf.String()
		sse, err := sseFrameFromPayload(map[string]any{
			"type":          "response.output_text.done",
			"item_id":       state.MessageItemID,
			"content_index": 0,
			"text":          text,
		})
		if err != nil {
			return nil, err
		}
		frames = append(frames, sse)

		sse, err = sseFrameFromPayload(map[string]any{
			"type":          "response.content_part.done",
			"item_id":       state.MessageItemID,
			"output_index":  state.MessageOutputIndex,
			"content_index": 0,
			"part": responsesOutputContent{
				Type:        "output_text",
				Text:        text,
				Annotations: []any{},
			},
		})
		if err != nil {
			return nil, err
		}
		frames = append(frames, sse)

		sse, err = sseFrameFromPayload(map[string]any{
			"type":         "response.output_item.done",
			"output_index": state.MessageOutputIndex,
			"item": responsesOutputItem{
				ID:     state.MessageItemID,
				Type:   "message",
				Status: "completed",
				Role:   "assistant",
				Content: []responsesOutputContent{{
					Type:        "output_text",
					Text:        text,
					Annotations: []any{},
				}},
			},
		})
		if err != nil {
			return nil, err
		}
		frames = append(frames, sse)
	}

	// Build the response.completed envelope. Usage may be zero/empty —
	// the whole point of this fallback is "we don't have usage but we
	// MUST terminate". status="completed" so downstream treats it as a
	// successful turn for routing/billing dedupe purposes; if upstream
	// actually failed mid-stream, sse_transport's earlier paths already
	// emitted disconnect-class telemetry.
	completed := responsesAPIResponse{
		ID:         responseID,
		Object:     "response",
		Model:      model,
		Status:     "completed",
		OutputText: state.TextBuf.String(),
	}
	if usage != nil {
		completed.Usage = *usage
	}
	if state.Reasoning != nil && state.Reasoning.Started {
		completed.Output = append(completed.Output, responsesOutputItem{
			ID:     state.Reasoning.ItemID,
			Type:   "reasoning",
			Status: "completed",
			Summary: responsesSummaryArray(responsesSummary{
				Type: "summary_text",
				Text: state.Reasoning.TextBuf.String(),
			}),
		})
	}
	completed.Output = appendCompletedToolOutputItems(completed.Output, state)
	// Include a placeholder message item when text opened, or when there is no
	// other output so output[0] stays valid for clients that index it without
	// checking length.
	if state.MessageItemID != "" {
		completed.Output = append(completed.Output, responsesOutputItem{
			ID:     state.MessageItemID,
			Type:   "message",
			Status: "completed",
			Role:   "assistant",
			Content: []responsesOutputContent{{
				Type:        "output_text",
				Text:        state.TextBuf.String(),
				Annotations: []any{},
			}},
		})
	} else if len(completed.Output) == 0 {
		completed.Output = []responsesOutputItem{{
			ID:     responseID + "_msg",
			Type:   "message",
			Status: "completed",
			Role:   "assistant",
			Content: []responsesOutputContent{{
				Type:        "output_text",
				Text:        "",
				Annotations: []any{},
			}},
		}}
	}
	sse, err := sseFrameFromPayload(map[string]any{
		"type":     "response.completed",
		"response": completed,
	})
	if err != nil {
		return nil, err
	}
	frames = append(frames, sse)

	state.CompletedSent = true
	out := make([]byte, 0, 256)
	for _, frame := range frames {
		out = append(out, frame...)
	}
	return out, nil
}
