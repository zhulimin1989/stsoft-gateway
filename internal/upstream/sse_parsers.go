package upstream

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerusage"
)

// maxSSEOutputTextBytes caps retained streamed text used for tokenizer
// fallback after truncation. 64KiB bounds the per-request pod memory in
// a multi-stream fleet; beyond the cap the byte/4 fallback switches to the
// untruncated SSEOutputChars count (applyStreamedTokenFallback), so
// estimation accuracy does not depend on the sample size.
const maxSSEOutputTextBytes = 64 * 1024

// appendSSEOutputText appends streamed assistant text for later byte/4
// fallback. Comment/ping frames never call this — only business deltas.
// The []byte append is amortized O(1) per frame (the old string +=
// re-copied the whole retained sample on every chunk — O(n²) per request).
func appendSSEOutputText(rc *model.RequestContext, pieces ...string) {
	if rc == nil {
		return
	}
	for _, p := range pieces {
		if p == "" {
			continue
		}
		remaining := maxSSEOutputTextBytes - len(rc.SSEOutputText)
		if remaining <= 0 {
			return
		}
		if len(p) > remaining {
			// Keep a valid UTF-8 prefix so estimation does not see a torn rune.
			p = p[:remaining]
			for len(p) > 0 && !utf8.ValidString(p) {
				p = p[:len(p)-1]
			}
			if p == "" {
				return
			}
		}
		rc.SSEOutputText = append(rc.SSEOutputText, p...)
	}
}

// noteSSEToolCall records one streamed tool/function call for the +7
// framing surcharge. Name/id is the identity; argument text is counted
// separately via SSEOutputText.
func noteSSEToolCall(rc *model.RequestContext, key string) {
	if rc == nil || key == "" {
		return
	}
	if rc.SSESeenToolCalls == nil {
		rc.SSESeenToolCalls = make(map[string]struct{}, 4)
	}
	if _, seen := rc.SSESeenToolCalls[key]; seen {
		return
	}
	rc.SSESeenToolCalls[key] = struct{}{}
	rc.SSEToolCallCount++
}

// streamChunkParser parses one SSE data payload, populates rc's usage and
// finish_reason fields where present, and returns the rune count of any
// text/content delta in the chunk for SSEOutputChars accumulation.
//
// Replaces the previous "try multiple json.Unmarshal calls + multiple
// bytes.Contains scans" hot-loop pattern with one provider-specific
// Unmarshal that captures all fields the gateway cares about. See
// docs/网关高性能Review_2026-05-08.md §3 for the motivation.
type streamChunkParser func(data []byte, rc *model.RequestContext) int

// selectStreamParser returns the parser for the given upstream protocol.
// Unknown protocol falls back to a multi-protocol best-effort parser
// matching legacy behavior — slower per chunk but tolerant of new
// providers being added without code changes.
func selectStreamParser(upstreamProtocol string) streamChunkParser {
	switch upstreamProtocol {
	case bindingspec.OutboundAnthropic:
		return parseAnthropicStreamChunk
	case bindingspec.OutboundGemini:
		return parseGeminiStreamChunk
	case bindingspec.OutboundOpenAI:
		return parseOpenAIStreamChunk
	case bindingspec.OutboundGLM, bindingspec.OutboundGLMCoding:
		// Zhipu GLM / GLM-coding share the OpenAI wire shape; route to
		// the same parser directly so SSE doesn't pay the 3x Unmarshal
		// cost of parseFallbackStreamChunk (Anthropic try → Gemini try
		// → OpenAI match) on every chunk.
		return parseOpenAIStreamChunk
	case bindingspec.OutboundOpenAIResponses:
		return parseOpenAIResponsesStreamChunk
	default:
		return parseFallbackStreamChunk
	}
}

// parseOpenAIStreamChunk handles OpenAI-compatible chunks
//
//	{"choices":[{"delta":{"content":"...","reasoning_content":"..."},"finish_reason":"..."}],
//	 "usage":{...}}
//
// The outer unmarshal retains usage as raw JSON. Ordinary content chunks still
// require only one unmarshal; the terminal usage chunk is decoded a second
// time so providerusage.DecodeOpenAIUsage is the single presence/validation
// path shared by streaming and non-streaming responses.
func parseOpenAIStreamChunk(data []byte, rc *model.RequestContext) int {
	// [DONE] seals the attempt's usage evidence. Ignore replayed or malformed
	// provider frames after the protocol terminator so billing inputs cannot
	// change after the stream has been declared complete.
	if rc == nil || rc.SSETerminalFrameSeen {
		return 0
	}
	var chunk struct {
		Choices []struct {
			Delta struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				ToolCalls        []struct {
					// Index identifies the tool call across argument fragments;
					// some providers omit it on follow-up fragments.
					Index    int `json:"index"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(data, &chunk); err != nil {
		return 0
	}
	textLen := 0
	for ci, c := range chunk.Choices {
		textLen += utf8.RuneCountInString(c.Delta.Content)
		textLen += utf8.RuneCountInString(c.Delta.ReasoningContent)
		appendSSEOutputText(rc, c.Delta.Content, c.Delta.ReasoningContent)
		for _, tc := range c.Delta.ToolCalls {
			// Arguments only in the text sample — name is covered by the
			// +7 ToolCallOverhead framing, same split as new-api.
			textLen += utf8.RuneCountInString(tc.Function.Arguments)
			appendSSEOutputText(rc, tc.Function.Arguments)
			// new-api port (2026-10-15, observeStreamChoices): only fragments
			// carrying a name count as tool calls — argument continuation
			// frames repeat the index with an empty name and are skipped.
			// (choice, index, name) then dedupes providers that replay the
			// name fragment.
			name := strings.TrimSpace(tc.Function.Name)
			if name == "" {
				continue
			}
			noteSSEToolCall(rc, fmt.Sprintf("%d\x00%d\x00%s", ci, tc.Index, name))
		}
		if rc.FinishReason == "" && c.FinishReason != "" && c.FinishReason != "null" {
			rc.FinishReason = c.FinishReason
		}
	}

	rawUsage := bytes.TrimSpace(chunk.Usage)
	if len(rawUsage) > 0 && !bytes.Equal(rawUsage, []byte("null")) {
		// OpenAI-compatible usage objects are terminal cumulative snapshots,
		// not deltas. Every non-null snapshot atomically replaces the complete
		// TokenExtras projection owned by this parser.
		clearOpenAIStreamUsageExtras(rc)
		applyOpenAIStreamUsage(rc, rawUsage)
		if rc.TokenSource == "provider" {
			projectOpenAIStreamUsageExtras(rc, rawUsage)
		}
	}

	return textLen
}

func clearOpenAIStreamUsageExtras(rc *model.RequestContext) {
	for _, key := range []string{
		"cached_tokens",
		"prompt_cache_hit_tokens",
		"prompt_cache_miss_tokens",
		"cache_read_input_tokens",
		"prompt_audio_tokens",
		"reasoning_tokens",
		"completion_audio_tokens",
		"openai_accepted_prediction_tokens",
		"openai_rejected_prediction_tokens",
	} {
		rc.SetTokenExtra(key, 0)
	}
}

// projectOpenAIStreamUsageExtras decodes known wire fields independently. An
// invalid unrelated extension must not erase a valid cache alias from the same
// usage object, and this projection must never invent a spelling absent on the
// wire. ProviderUsageSnapshot remains the authority for normalized values and
// presence validation.
func projectOpenAIStreamUsageExtras(rc *model.RequestContext, rawUsage json.RawMessage) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rawUsage, &fields); err != nil || fields == nil {
		return
	}
	projectOpenAIStreamTokenExtra(rc, fields, "cached_tokens", "cached_tokens")
	projectOpenAIStreamTokenExtra(rc, fields, "prompt_cache_hit_tokens", "prompt_cache_hit_tokens")
	projectOpenAIStreamTokenExtra(rc, fields, "prompt_cache_miss_tokens", "prompt_cache_miss_tokens")

	var promptDetails map[string]json.RawMessage
	if raw, ok := fields["prompt_tokens_details"]; ok {
		_ = json.Unmarshal(raw, &promptDetails)
	}
	projectOpenAIStreamTokenExtra(rc, promptDetails, "cached_tokens", "cached_tokens")
	projectOpenAIStreamTokenExtra(rc, promptDetails, "audio_tokens", "prompt_audio_tokens")

	var completionDetails map[string]json.RawMessage
	if raw, ok := fields["completion_tokens_details"]; ok {
		_ = json.Unmarshal(raw, &completionDetails)
	}
	projectOpenAIStreamTokenExtra(rc, completionDetails, "reasoning_tokens", "reasoning_tokens")
	projectOpenAIStreamTokenExtra(rc, completionDetails, "audio_tokens", "completion_audio_tokens")
	projectOpenAIStreamTokenExtra(
		rc,
		completionDetails,
		"accepted_prediction_tokens",
		"openai_accepted_prediction_tokens",
	)
	projectOpenAIStreamTokenExtra(
		rc,
		completionDetails,
		"rejected_prediction_tokens",
		"openai_rejected_prediction_tokens",
	)
}

func projectOpenAIStreamTokenExtra(
	rc *model.RequestContext,
	fields map[string]json.RawMessage,
	wireKey, eventKey string,
) {
	raw, ok := fields[wireKey]
	if !ok {
		return
	}
	var value int64
	if err := json.Unmarshal(raw, &value); err != nil || value <= 0 ||
		value > providerusage.MaxJSONSafeInteger {
		return
	}
	rc.SetTokenExtra(eventKey, value)
}

// applyOpenAIStreamUsage captures a presence-aware provider snapshot before
// projecting values onto RequestContext. Only a complete, non-negative,
// JSON-safe and internally consistent usage object is provider authority.
// Invalid/partial objects remain independently inspectable evidence while
// leaving TotalTokens at zero so applyStreamedTokenFallback can estimate.
func applyOpenAIStreamUsage(rc *model.RequestContext, rawUsage json.RawMessage) {
	if rc == nil || len(rawUsage) == 0 {
		return
	}

	snapshot := providerusage.DecodeOpenAIUsage(
		rawUsage,
		openAIUsageProtocol(rc),
		model.UsageEvidenceSourceProviderTerminal,
	)
	snapshot.TerminalUsageObserved = true
	snapshot.TerminalOutputTokensReported = snapshot.OutputTokensReported

	requiredUsageMissing := !snapshot.InputTokensReported || !snapshot.OutputTokensReported || !snapshot.TotalTokensReported
	if snapshot.InvalidReason == "" && requiredUsageMissing {
		// Streaming OpenAI usage is authoritative only when the provider sends
		// the complete terminal triplet. DecodeOpenAIUsage may derive total for
		// non-streaming compatibility, but SSE keeps the stricter wire contract
		// so a truncated usage frame cannot become settlement authority.
		snapshot.InvalidReason = "required_usage_dimension_missing"
		snapshot.ProviderUsageComplete = false
	}

	if requiredUsageMissing {
		observe.RecordSSEUsageMergeAnomaly(rc, "total_tokens", "terminal_usage_partial",
			snapshot.TotalTokens, snapshot.TotalTokens, 0)
	} else if snapshot.InvalidReason != "" {
		reason := "invalid_value"
		if strings.Contains(snapshot.InvalidReason, "mismatch") || strings.Contains(snapshot.InvalidReason, "disagree") {
			reason = "merge_mismatch"
		}
		observe.RecordSSEUsageMergeAnomaly(rc, "total_tokens", reason,
			snapshot.TotalTokens, snapshot.TotalTokens, 0)
	} else if !snapshot.ProviderUsageComplete {
		observe.RecordSSEUsageMergeAnomaly(rc, "total_tokens", "terminal_usage_partial",
			snapshot.TotalTokens, snapshot.TotalTokens, 0)
	}

	rc.ProviderUsage = snapshot
	rc.SSETerminalUsage = snapshot
	if !snapshot.IsCompleteAndValid() {
		rc.TotalTokens = 0
		rc.TokenSource = ""
		return
	}
	rc.InputTokens = snapshot.PromptTokens
	rc.OutputTokens = snapshot.OutputTokens
	rc.TotalTokens = snapshot.TotalTokens
	rc.TokenSource = "provider"
	rc.MarkProviderFieldSources()
}

func openAIUsageProtocol(rc *model.RequestContext) string {
	if rc != nil {
		if rc.ExecutedOutboundProtocol != "" {
			return rc.ExecutedOutboundProtocol
		}
		if rc.UpstreamProtocol != "" {
			return rc.UpstreamProtocol
		}
	}
	return bindingspec.OutboundOpenAI
}

// applyFlatProviderUsageSnapshot records Gemini / Responses (and similar)
// cumulative usage that arrives as flat counters without going through
// DecodeOpenAIUsage. Without a ProviderUsageComplete snapshot,
// acceptDrainedProviderUsage always rejects and strip downgrades real
// provider numbers to estimated (H1).
//
// terminal=false marks a mid-stream cumulative observation (e.g. a vendor
// shipping running totals on every chunk): the snapshot is retained as
// drain/finalize evidence but is NOT authoritative — ProviderUsageComplete
// stays false and rc counters / TokenSource are untouched, so a truncated
// stream cannot settle on an under-counted intermediate value as provider
// truth (silent under-billing — the eofSeal undercount alert is gone).
func applyFlatProviderUsageSnapshot(rc *model.RequestContext, protocol string, input, output, total int, terminal bool) {
	if rc == nil {
		return
	}
	if total < 0 || input < 0 || output < 0 {
		return
	}
	if total == 0 && input == 0 && output == 0 {
		return
	}
	if total == 0 {
		sum, ok := checkedTokenSum(input, output)
		if !ok {
			return
		}
		total = sum
	}
	source := model.UsageEvidenceSourceProviderTerminal
	if !terminal {
		source = model.UsageEvidenceSourceGatewayObserved
	}
	snap := &model.ProviderUsageSnapshot{
		OutboundProtocol:             protocol,
		Source:                       source,
		ProviderUsageComplete:        terminal,
		InputTokens:                  input,
		OutputTokens:                 output,
		PromptTokens:                 input,
		TotalTokens:                  total,
		TotalTokensReported:          true,
		TerminalUsageObserved:        terminal,
		TerminalOutputTokensReported: terminal,
		InputTokensReported:          true,
		OutputTokensReported:         true,
	}
	rc.ProviderUsage = snap
	rc.SSETerminalUsage = snap
	if !terminal {
		return
	}
	rc.InputTokens = input
	rc.OutputTokens = output
	rc.TotalTokens = total
	rc.TokenSource = "provider"
	rc.MarkProviderFieldSources()
}

// anthropicChunkUsage is the inner usage block shared by message_start
// (under .message.usage) and message_delta (top-level .usage) events.
type anthropicChunkUsage struct {
	// Anthropic message_delta usage fields are cumulative snapshots and
	// nullable. Pointers preserve the wire-level distinction between an
	// omitted field (keep the previous snapshot value) and an explicit zero
	// (replace it with zero). Plain ints collapse both cases to zero and were
	// the root cause of GLM-5.2 terminal input_tokens being discarded.
	InputTokens              *int `json:"input_tokens"`
	OutputTokens             *int `json:"output_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
	// Phase A2 (2026-05-21): Anthropic Claude 4+ SSE vendor extras
	// (cache TTL bucket / server tool use / container exec / pricing tier).
	// Mirror of non-streaming ParseResponse vendor extras at
	// chat/anthropic.go:80-100 + adapter ParseSSEEvent.
	CacheCreation *struct {
		Ephemeral5mInputTokens *int `json:"ephemeral_5m_input_tokens"`
		Ephemeral1hInputTokens *int `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation,omitempty"`
	ServerToolUse *struct {
		WebSearchRequests *int `json:"web_search_requests"`
	} `json:"server_tool_use,omitempty"`
	ContainerUseInputTokens *int    `json:"container_use_input_tokens"`
	ServiceTier             *string `json:"service_tier"`
}

const (
	anthropicInvalidInput uint8 = 1 << iota
	anthropicInvalidOutput
	anthropicInvalidCacheCreation
	anthropicInvalidCacheRead
	anthropicInvalidAggregate
)

// pushAnthropicChunkExtras writes Anthropic vendor extras from one
// anthropicChunkUsage occurrence onto rc.TokenExtras / rc.VendorExtras
// using vendor-original wire keys. Shared by message_start /
// message_delta handlers below.
func pushAnthropicChunkExtras(rc *model.RequestContext, u anthropicChunkUsage) {
	if u.CacheCreation != nil {
		applyAnthropicTokenExtra(rc, "anthropic_ephemeral_5m_input_tokens", "ephemeral_5m_input_tokens",
			u.CacheCreation.Ephemeral5mInputTokens)
		applyAnthropicTokenExtra(rc, "anthropic_ephemeral_1h_input_tokens", "ephemeral_1h_input_tokens",
			u.CacheCreation.Ephemeral1hInputTokens)
	}
	if u.ServerToolUse != nil {
		applyAnthropicTokenExtra(rc, "anthropic_web_search_requests", "web_search_requests",
			u.ServerToolUse.WebSearchRequests)
	}
	applyAnthropicTokenExtra(rc, "anthropic_container_use_input_tokens", "container_use_input_tokens",
		u.ContainerUseInputTokens)
	if u.ServiceTier != nil {
		rc.SetVendorExtra("service_tier", *u.ServiceTier)
	}
}

func applyAnthropicTokenExtra(rc *model.RequestContext, key, field string, value *int) {
	if value == nil {
		return
	}
	previous := int(rc.TokenExtra(key))
	if *value < 0 {
		observe.RecordSSEUsageMergeAnomaly(rc, field, "invalid_value", previous, *value, previous)
		return
	}
	rc.SetTokenExtra(key, int64(*value))
}

// parseAnthropicStreamChunk handles Anthropic SSE event types in one struct:
//
//	message_start:        {"type":"message_start","message":{"usage":{...}}}
//	content_block_delta:  {"type":"content_block_delta","delta":{"type":"text_delta","text":"...","thinking":"..."}}
//	message_delta:        {"type":"message_delta","delta":{"stop_reason":"..."},"usage":{...}}
//
// One Unmarshal covers all three; the .Type field discriminates which
// fields are populated. Behavior matches the original
// legacy monolithic usage / deltaTextLen / extractFinishReason helpers but
// without their three separate Unmarshal passes.
func parseAnthropicStreamChunk(data []byte, rc *model.RequestContext) int {
	var chunk struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message *struct {
			ID    string              `json:"id"`
			Usage anthropicChunkUsage `json:"usage"`
		} `json:"message"`
		ContentBlock *struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"content_block"`
		Delta struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			Thinking    string `json:"thinking"`
			PartialJSON string `json:"partial_json"`
			StopReason  string `json:"stop_reason"`
		} `json:"delta"`
		Usage *anthropicChunkUsage `json:"usage"`
	}
	if err := json.Unmarshal(data, &chunk); err != nil {
		return 0
	}
	// message_stop seals the request-level provider snapshot. Replayed or
	// out-of-order frames after the protocol terminal marker must not mutate
	// billing evidence or its deterministic hash. Kafka/Billing idempotency
	// continues to use the existing request/event/outbox identities.
	if rc.SSETerminalFrameSeen {
		return 0
	}

	textLen := utf8.RuneCountInString(chunk.Delta.Text) + utf8.RuneCountInString(chunk.Delta.Thinking)
	appendSSEOutputText(rc, chunk.Delta.Text, chunk.Delta.Thinking)
	if chunk.Delta.PartialJSON != "" {
		textLen += utf8.RuneCountInString(chunk.Delta.PartialJSON)
		appendSSEOutputText(rc, chunk.Delta.PartialJSON)
	}

	switch chunk.Type {
	case "content_block_start":
		if chunk.ContentBlock != nil && chunk.ContentBlock.Type == "tool_use" {
			name := strings.TrimSpace(chunk.ContentBlock.Name)
			if name == "" {
				name = strings.TrimSpace(chunk.ContentBlock.ID)
			}
			if name != "" {
				noteSSEToolCall(rc, fmt.Sprintf("anthropic\x00%d\x00%s", chunk.Index, name))
			}
		}
	case "message_start":
		if chunk.Message != nil {
			// message.id identifies the generated response object. It is not the
			// HTTP request correlation ID returned in Anthropic-Request-Id, so
			// retain it on the dedicated response identity field.
			if rc.ResponseID == "" && chunk.Message.ID != "" {
				rc.ResponseID = chunk.Message.ID
			}
			mergeAnthropicUsageSnapshot(rc, chunk.Message.Usage, false, "")
		}
	case "message_delta":
		if chunk.Usage != nil {
			mergeAnthropicUsageSnapshot(rc, *chunk.Usage, true, chunk.Delta.StopReason)
		}
		if rc.FinishReason == "" && chunk.Delta.StopReason != "" {
			// Stop_reason → OpenAI finish_reason mapping. Mirrors
			// protocol/chat/anthropic.go's mapAnthropicStopReason; kept
			// local because sse_parsers.go is its own self-contained
			// fast-path parser layer (not going through chat adapters).
			rc.FinishReason = mapAnthropicStopReasonLocal(chunk.Delta.StopReason)
			// Preserve the raw provider terminology for diagnostic side-channel
			// (X-Gateway-Native-Finish-Reason); the normalized form above keeps
			// flowing to events / clients unchanged.
			if rc.NativeFinishReason == "" {
				rc.NativeFinishReason = chunk.Delta.StopReason
			}
		}
	case "message_stop":
		rc.SSETerminalFrameSeen = true
		recordAnthropicTerminalUsageCompleteness(rc)
	}
	return textLen
}

// mergeAnthropicUsageSnapshot applies one cumulative Anthropic usage snapshot.
// Only fields present on the wire replace previous values. Explicit zero is
// authoritative when cumulative prompt/output totals remain monotonic; a
// regressing aggregate is alerted and the last safe snapshot is preserved.
// This distinction is required for both Zhipu's terminal full snapshot and
// standard Anthropic terminal frames that contain output only.
func mergeAnthropicUsageSnapshot(
	rc *model.RequestContext,
	usage anthropicChunkUsage,
	terminal bool,
	stopReason string,
) {
	previousTerminalUsage := rc.ProviderUsage
	if previousTerminalUsage == nil {
		previousTerminalUsage = rc.SSETerminalUsage
	}
	providerUsageClamped := previousTerminalUsage != nil && previousTerminalUsage.ProviderUsageClamped
	invalidCoreFields := mergeAnthropicInvalidCoreFields(rc.SSEInvalidCoreUsageFields, usage)
	previousCacheRead := int(rc.TokenExtra("cache_read_input_tokens"))
	previousCacheCreate := int(rc.TokenExtra("cache_creation_input_tokens"))
	previousFreshInput := max(rc.InputTokens-previousCacheRead-previousCacheCreate, 0)
	previousOutput := rc.OutputTokens

	freshInput := mergeAnthropicTokenField(rc, "input_tokens", previousFreshInput, usage.InputTokens)
	cacheRead := mergeAnthropicTokenField(rc, "cache_read_input_tokens", previousCacheRead, usage.CacheReadInputTokens)
	cacheCreate := mergeAnthropicTokenField(rc, "cache_creation_input_tokens", previousCacheCreate, usage.CacheCreationInputTokens)
	output := mergeAnthropicTokenField(rc, "output_tokens", previousOutput, usage.OutputTokens)

	grossInput, inputOK := checkedTokenSum(freshInput, cacheRead, cacheCreate)
	total, totalOK := checkedTokenSum(grossInput, output)
	if anthropicUsageHasUnsafeCoreInteger(usage) {
		inputOK = false
		totalOK = false
	}
	hasExplicitFullCoreSnapshot := usage.InputTokens != nil && usage.OutputTokens != nil &&
		usage.CacheReadInputTokens != nil && usage.CacheCreationInputTokens != nil
	if inputOK && totalOK && hasExplicitFullCoreSnapshot &&
		invalidCoreFields&^anthropicInvalidAggregate == 0 {
		// A previous aggregate overflow is poisoned across omitted fields. It
		// becomes trustworthy again only when a later frame explicitly replaces
		// every core dimension and that cumulative sum is valid.
		invalidCoreFields &^= anthropicInvalidAggregate
	}
	if !inputOK || !totalOK {
		invalidCoreFields |= anthropicInvalidAggregate
		previousTotal, ok := checkedTokenSum(rc.InputTokens, previousOutput)
		if !ok {
			previousTotal = 0
		}
		observe.RecordSSEUsageMergeAnomaly(rc, "total_tokens", "invalid_value",
			previousTotal, math.MaxInt, previousTotal)
		freshInput = previousFreshInput
		cacheRead = previousCacheRead
		cacheCreate = previousCacheCreate
		output = previousOutput
		grossInput = rc.InputTokens
		total = previousTotal
	}
	rc.SSEInvalidCoreUsageFields = invalidCoreFields
	candidateTotalsValid := inputOK && totalOK && invalidCoreFields == 0
	if previousTerminalUsage != nil && inputOK && grossInput < rc.InputTokens {
		// Cumulative usage may move tokens between fresh/cache buckets, but
		// aggregate prompt usage cannot shrink. Preserve the last safe input
		// breakdown so an anomalous terminal frame never reduces billing.
		observe.RecordSSEUsageMergeAnomaly(rc, "prompt_tokens", "non_monotonic",
			rc.InputTokens, grossInput, rc.InputTokens)
		freshInput = previousFreshInput
		cacheRead = previousCacheRead
		cacheCreate = previousCacheCreate
		grossInput = rc.InputTokens
		providerUsageClamped = true
	}
	if previousTerminalUsage != nil && output < previousOutput {
		observe.RecordSSEUsageMergeAnomaly(rc, "output_tokens", "non_monotonic",
			previousOutput, output, previousOutput)
		output = previousOutput
		providerUsageClamped = true
	}
	if terminal {
		// The monotonic safeguards may replace candidate values. Recompute the
		// total from the effective safe snapshot before quota/billing sees it.
		total, totalOK = checkedTokenSum(grossInput, output)
		if !totalOK {
			if invalidCoreFields&anthropicInvalidAggregate == 0 {
				observe.RecordSSEUsageMergeAnomaly(rc, "total_tokens", "invalid_value",
					rc.TotalTokens, math.MaxInt, rc.TotalTokens)
			}
			invalidCoreFields |= anthropicInvalidAggregate
			rc.SSEInvalidCoreUsageFields = invalidCoreFields
			candidateTotalsValid = false
		}
	}
	rc.SetTokenExtra("cache_read_input_tokens", int64(cacheRead))
	rc.SetTokenExtra("cache_creation_input_tokens", int64(cacheCreate))
	// Anthropic permits more than one message_delta. Treat an explicitly
	// reported, valid output from any earlier terminal delta as part of the
	// cumulative snapshot even if that earlier frame was not complete yet.
	previousTerminalOutputValid := previousTerminalUsage != nil &&
		previousTerminalUsage.TerminalOutputTokensReported &&
		previousTerminalUsage.InvalidCoreUsageFields&anthropicInvalidOutput == 0 &&
		previousTerminalUsage.OutputTokens >= 0
	reportedTerminalOutputValid := usage.OutputTokens != nil && *usage.OutputTokens >= 0
	// Zhipu reports the authoritative zero output in message_start when an
	// oversized prompt is rejected, then omits output_tokens from the terminal
	// delta. Promote only that explicit zero when no output content was observed.
	contextWindowZeroOutputFinal := terminal &&
		stopReason == "model_context_window_exceeded" &&
		usage.OutputTokens == nil &&
		rc.SSEOutputChars == 0 &&
		previousTerminalUsage != nil &&
		previousTerminalUsage.OutputTokensReported &&
		previousTerminalUsage.OutputTokens == 0 &&
		previousTerminalUsage.InvalidCoreUsageFields&anthropicInvalidOutput == 0 &&
		output == 0
	terminalUsageObserved := terminal || (previousTerminalUsage != nil && previousTerminalUsage.TerminalUsageObserved)
	terminalOutputReported := (terminal && reportedTerminalOutputValid) || previousTerminalOutputValid ||
		contextWindowZeroOutputFinal
	inputReported := usage.InputTokens != nil
	outputReported := usage.OutputTokens != nil
	cacheReadReported := usage.CacheReadInputTokens != nil
	cacheCreationReported := usage.CacheCreationInputTokens != nil
	if previousTerminalUsage != nil {
		inputReported = inputReported || previousTerminalUsage.InputTokensReported
		outputReported = outputReported || previousTerminalUsage.OutputTokensReported
		cacheReadReported = cacheReadReported || previousTerminalUsage.CacheReadInputTokensReported
		cacheCreationReported = cacheCreationReported || previousTerminalUsage.CacheCreationInputTokensReported
	}
	// Zhipu's message_start may carry input_tokens=0 as a placeholder. A
	// positive merged input is numerically useful even if one cache presence
	// bit is omitted (the evidence projector will mark that partial), but a
	// zero input is authoritative only when the terminal/request-level
	// snapshot explicitly covers all input buckets. This preserves fallback
	// for partial zero placeholders while accepting a four-dimensional
	// explicit all-zero NO_CHARGE fact.
	zeroInputAuthoritative := cacheReadReported && cacheCreationReported
	providerUsageComplete := candidateTotalsValid && totalOK && terminalUsageObserved && terminalOutputReported &&
		inputReported && (grossInput > 0 || zeroInputAuthoritative)
	// Capture every cumulative frame into one request-level snapshot. Values
	// follow authoritative overwrite semantics while presence is the union of
	// message_start and message_delta; frames are never added together.
	snapshot := &model.ProviderUsageSnapshot{
		OutboundProtocol:                 bindingspec.OutboundAnthropic,
		Source:                           model.UsageEvidenceSourceProviderTerminal,
		ProviderUsageComplete:            providerUsageComplete,
		ProviderUsageClamped:             providerUsageClamped,
		InvalidCoreUsageFields:           invalidCoreFields,
		InputTokens:                      freshInput,
		OutputTokens:                     output,
		CacheReadInputTokens:             cacheRead,
		CacheCreationInputTokens:         cacheCreate,
		PromptTokens:                     grossInput,
		TotalTokens:                      total,
		TerminalUsageObserved:            terminalUsageObserved,
		TerminalOutputTokensReported:     terminalOutputReported,
		InputTokensReported:              inputReported,
		OutputTokensReported:             outputReported,
		CacheReadInputTokensReported:     cacheReadReported,
		CacheCreationInputTokensReported: cacheCreationReported,
	}
	mergeAnthropicPricedSnapshotExtras(snapshot, previousTerminalUsage, usage)
	if invalidCoreFields != 0 {
		snapshot.InvalidReason = "invalid_or_unsafe_usage_dimension"
	} else if providerUsageClamped {
		snapshot.InvalidReason = "non_monotonic_usage_snapshot"
	} else if snapshot.InvalidReason != "" {
		snapshot.ProviderUsageComplete = false
	}
	rc.ProviderUsage = snapshot
	rc.SSETerminalUsage = snapshot

	pushAnthropicChunkExtras(rc, usage)
	rc.InputTokens = grossInput
	rc.OutputTokens = output
	if !terminal {
		return
	}
	if providerUsageComplete {
		rc.TotalTokens = total
		rc.TokenSource = "provider"
		rc.MarkProviderFieldSources()
		return
	}
	// An invalid or numerically incomplete terminal snapshot is not complete
	// provider truth. Keep TotalTokens at zero so the stream fallback can
	// estimate the missing side and label the result estimated. Explicit
	// provider all-zero is handled above as a complete NO_CHARGE fact.
	rc.TotalTokens = 0
	rc.TokenSource = ""
}

func anthropicUsageHasUnsafeCoreInteger(usage anthropicChunkUsage) bool {
	values := []*int{usage.InputTokens, usage.OutputTokens, usage.CacheReadInputTokens, usage.CacheCreationInputTokens}
	for _, value := range values {
		if value != nil && int64(*value) > providerusage.MaxJSONSafeInteger {
			return true
		}
	}
	return false
}

func mergeAnthropicPricedSnapshotExtras(snapshot, previous *model.ProviderUsageSnapshot, usage anthropicChunkUsage) {
	if snapshot == nil {
		return
	}
	if previous != nil {
		previousClone := previous.Clone()
		snapshot.PricedTokenExtras = previousClone.PricedTokenExtras
		snapshot.PricedStringExtras = previousClone.PricedStringExtras
		if previous.InvalidReason == "invalid_or_unsafe_priced_usage_dimension" {
			snapshot.InvalidReason = previous.InvalidReason
		}
	}
	applyToken := func(key string, value *int) {
		if value == nil {
			return
		}
		if *value < 0 || int64(*value) > providerusage.MaxJSONSafeInteger {
			snapshot.InvalidReason = "invalid_or_unsafe_priced_usage_dimension"
			return
		}
		if snapshot.PricedTokenExtras == nil {
			snapshot.PricedTokenExtras = make(map[string]int, 4)
		}
		snapshot.PricedTokenExtras[key] = *value
	}
	if usage.CacheCreation != nil {
		applyToken("anthropic_ephemeral_5m_input_tokens", usage.CacheCreation.Ephemeral5mInputTokens)
		applyToken("anthropic_ephemeral_1h_input_tokens", usage.CacheCreation.Ephemeral1hInputTokens)
	}
	if usage.ServerToolUse != nil {
		applyToken("anthropic_web_search_requests", usage.ServerToolUse.WebSearchRequests)
	}
	applyToken("anthropic_container_use_input_tokens", usage.ContainerUseInputTokens)
	if usage.ServiceTier != nil {
		if snapshot.PricedStringExtras == nil {
			snapshot.PricedStringExtras = make(map[string]string, 1)
		}
		snapshot.PricedStringExtras["service_tier"] = *usage.ServiceTier
	}
}

func mergeAnthropicInvalidCoreFields(
	previous uint8,
	usage anthropicChunkUsage,
) uint8 {
	invalid := previous
	invalid = updateAnthropicInvalidField(invalid, anthropicInvalidInput, usage.InputTokens)
	invalid = updateAnthropicInvalidField(invalid, anthropicInvalidOutput, usage.OutputTokens)
	invalid = updateAnthropicInvalidField(invalid, anthropicInvalidCacheCreation, usage.CacheCreationInputTokens)
	return updateAnthropicInvalidField(invalid, anthropicInvalidCacheRead, usage.CacheReadInputTokens)
}

func updateAnthropicInvalidField(invalid, field uint8, value *int) uint8 {
	if value == nil {
		return invalid
	}
	if *value < 0 || int64(*value) > providerusage.MaxJSONSafeInteger {
		return invalid | field
	}
	return invalid &^ field
}

func mergeAnthropicTokenField(
	rc *model.RequestContext,
	field string,
	previous int,
	reported *int,
) int {
	if reported == nil {
		return previous
	}
	if *reported < 0 {
		observe.RecordSSEUsageMergeAnomaly(rc, field, "invalid_value", previous, *reported, previous)
		return previous
	}
	if int64(*reported) > providerusage.MaxJSONSafeInteger {
		observe.RecordSSEUsageMergeAnomaly(rc, field, "unsafe_integer", previous, *reported, previous)
		return previous
	}
	return *reported
}

func recordAnthropicTerminalUsageCompleteness(rc *model.RequestContext) {
	if rc == nil {
		return
	}
	if rc.SSETerminalUsage == nil || !rc.SSETerminalUsage.TerminalUsageObserved {
		observe.RecordSSEUsageMergeAnomaly(rc, "total_tokens", "terminal_usage_missing",
			rc.TotalTokens, 0, rc.TotalTokens)
		return
	}
	if !rc.SSETerminalUsage.ProviderUsageComplete {
		observe.RecordSSEUsageMergeAnomaly(rc, "total_tokens", "terminal_usage_partial",
			rc.TotalTokens, rc.TotalTokens, rc.TotalTokens)
	}
}

func checkedTokenSum(values ...int) (int, bool) {
	total := 0
	for _, value := range values {
		if value < 0 || int64(value) > providerusage.MaxJSONSafeInteger-int64(total) {
			return 0, false
		}
		total += value
	}
	return total, true
}

// parseGeminiStreamChunk handles Gemini chunks
//
//	{"candidates":[{"content":{"parts":[{"text":"..."}]},"finishReason":"..."}],
//	 "usageMetadata":{...}}
//
// One Unmarshal extracts text + finishReason + usage simultaneously.
func parseGeminiStreamChunk(data []byte, rc *model.RequestContext) int {
	var chunk struct {
		UsageMetadata *struct {
			PromptTokenCount     int `json:"promptTokenCount"`
			CandidatesTokenCount int `json:"candidatesTokenCount"`
			TotalTokenCount      int `json:"totalTokenCount"`
			// Phase 2 (2026-05-21): extension fields (same set the adapter
			// ParseResponse handles post-bug-fix). camelCase keys preserved
			// on the wire as the Gemini wire convention.
			ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
			CachedContentTokenCount int `json:"cachedContentTokenCount"`
			ToolUsePromptTokenCount int `json:"toolUsePromptTokenCount"`
			PromptTokensDetails     []struct {
				Modality   string `json:"modality"`
				TokenCount int    `json:"tokenCount"`
			} `json:"promptTokensDetails"`
			CandidatesTokensDetails []struct {
				Modality   string `json:"modality"`
				TokenCount int    `json:"tokenCount"`
			} `json:"candidatesTokensDetails"`
		} `json:"usageMetadata"`
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text         string `json:"text"`
					FunctionCall *struct {
						Name string          `json:"name"`
						Args json.RawMessage `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(data, &chunk); err != nil {
		return 0
	}

	textLen := 0
	for _, c := range chunk.Candidates {
		hasFunctionCall := false
		for _, p := range c.Content.Parts {
			textLen += utf8.RuneCountInString(p.Text)
			appendSSEOutputText(rc, p.Text)
			if p.FunctionCall != nil {
				hasFunctionCall = true
				if len(p.FunctionCall.Args) > 0 {
					args := string(p.FunctionCall.Args)
					textLen += utf8.RuneCountInString(args)
					appendSSEOutputText(rc, args)
				}
				if name := strings.TrimSpace(p.FunctionCall.Name); name != "" {
					noteSSEToolCall(rc, "gemini\x00"+name)
				}
			}
		}
		if rc.FinishReason == "" && c.FinishReason != "" {
			// Mirrors protocol/chat/gemini.go's mapGeminiFinishReason
			// (see sse_parsers.go mapAnthropicStopReasonLocal note).
			rc.FinishReason = mapGeminiFinishReasonLocal(c.FinishReason, hasFunctionCall)
			if rc.NativeFinishReason == "" {
				rc.NativeFinishReason = c.FinishReason
			}
		}
	}

	// Only a finishReason-bearing chunk's usageMetadata is the terminal
	// snapshot (streamGenerateContent contract). Mid-chunk running totals
	// stay observations, never authority — a truncated stream must fall
	// back to estimation instead of settling on an under-counted
	// intermediate value.
	if chunk.UsageMetadata != nil && chunk.UsageMetadata.TotalTokenCount > 0 && rc.FinishReason != "" {
		// new-api UsageFromGeminiMetadata: fold tool-use into prompt and
		// thoughts into completion so prompt+completion == totalTokenCount.
		input, output := providerusage.NormalizeGeminiTokenCounts(
			chunk.UsageMetadata.PromptTokenCount,
			chunk.UsageMetadata.ToolUsePromptTokenCount,
			chunk.UsageMetadata.CandidatesTokenCount,
			chunk.UsageMetadata.ThoughtsTokenCount,
		)
		applyFlatProviderUsageSnapshot(rc, bindingspec.OutboundGemini,
			input,
			output,
			chunk.UsageMetadata.TotalTokenCount,
			true,
		)
		// Phase 2 (2026-05-21): push Gemini wire extension fields with
		// vendor-original camelCase keys (matches gemini.go::ParseResponse
		// and usage_extractor.go non-streaming Gemini path).
		if chunk.UsageMetadata.ThoughtsTokenCount > 0 {
			rc.SetTokenExtra("thoughtsTokenCount", int64(chunk.UsageMetadata.ThoughtsTokenCount))
		}
		if chunk.UsageMetadata.CachedContentTokenCount > 0 {
			rc.SetTokenExtra("cachedContentTokenCount", int64(chunk.UsageMetadata.CachedContentTokenCount))
		}
		if chunk.UsageMetadata.ToolUsePromptTokenCount > 0 {
			rc.SetTokenExtra("toolUsePromptTokenCount", int64(chunk.UsageMetadata.ToolUsePromptTokenCount))
			rc.SetTokenExtra("gemini_tool_use_prompt_token_count", int64(chunk.UsageMetadata.ToolUsePromptTokenCount))
		}
		for _, d := range chunk.UsageMetadata.PromptTokensDetails {
			if d.TokenCount > 0 && d.Modality != "" {
				rc.SetTokenExtra("gemini_modality_"+strings.ToLower(d.Modality)+"_tokens", int64(d.TokenCount))
			}
		}
		for _, d := range chunk.UsageMetadata.CandidatesTokensDetails {
			if d.TokenCount > 0 && d.Modality != "" {
				rc.SetTokenExtra("gemini_candidate_modality_"+strings.ToLower(d.Modality)+"_tokens", int64(d.TokenCount))
			}
		}
	}
	return textLen
}

// parseFallbackStreamChunk replicates the legacy behavior: try each
// protocol-specific parser in turn and return the first one that yields
// any signal. Used when the upstream protocol is unknown (custom adapter
// for a new provider).
//
// Each parser is best-effort silent on inputs it doesn't recognize, so
// running all three is safe — at the cost of doing 3 Unmarshal attempts
// per chunk on this fallback path. Performance-aware paths should set the
// adapter's UpstreamProtocol so selectStreamParser picks the right one.
func parseFallbackStreamChunk(data []byte, rc *model.RequestContext) int {
	if l := parseAnthropicStreamChunk(data, rc); l > 0 {
		return l
	}
	if l := parseGeminiStreamChunk(data, rc); l > 0 {
		return l
	}
	return parseOpenAIStreamChunk(data, rc)
}

// parseOpenAIResponsesStreamChunk handles OpenAI's stateful /v1/responses
// SSE wire shape. Events arrive as typed envelopes:
//
//	{"type":"response.created","response":{...}}
//	{"type":"response.in_progress","response":{...}}
//	{"type":"response.output_text.delta","item_id":"...","content_index":N,"delta":"text"}
//	{"type":"response.completed","response":{"id":"...","status":"completed","usage":{"input_tokens":N,"output_tokens":N,"total_tokens":N,"input_tokens_details":{"cached_tokens":N},"output_tokens_details":{"reasoning_tokens":N}}}}
//	{"type":"response.failed","response":{"status":"failed","error":{...}}}
//
// Mirrors chat/openai_responses.go::ParseSSEEvent but writes into
// rc.RequestContext directly (no StandardStreamEvent allocation) since
// this is the observability fast path called per chunk on the SSE
// transport hot loop. Field-set parity with non-streaming ParseResponse
// (chat/openai_responses.go:155-187).
//
// G6 (2026-05-22): before this parser existed selectStreamParser fell
// through to parseFallbackStreamChunk which never matched the Responses
// envelope, so Native /v1/responses streaming produced zero token facts
// → broken UsageEvent billing.
func parseOpenAIResponsesStreamChunk(data []byte, rc *model.RequestContext) int {
	var f struct {
		Type   string `json:"type"`
		Delta  string `json:"delta,omitempty"`
		ItemID string `json:"item_id,omitempty"`
		Item   *struct {
			ID   string `json:"id"`
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"item,omitempty"`
		Response *struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Model  string `json:"model"`
			Usage  *struct {
				InputTokens        int `json:"input_tokens"`
				OutputTokens       int `json:"output_tokens"`
				TotalTokens        int `json:"total_tokens"`
				InputTokensDetails *struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"input_tokens_details,omitempty"`
				OutputTokensDetails *struct {
					ReasoningTokens int `json:"reasoning_tokens"`
				} `json:"output_tokens_details,omitempty"`
			} `json:"usage,omitempty"`
		} `json:"response,omitempty"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return 0
	}

	switch f.Type {
	case "response.output_text.delta":
		// The hot signal for SSEOutputChars / SSEOutputText accumulation.
		appendSSEOutputText(rc, f.Delta)
		return utf8.RuneCountInString(f.Delta)

	case "response.output_item.added":
		if f.Item != nil && f.Item.Type == "function_call" {
			key := strings.TrimSpace(f.Item.ID)
			if key == "" {
				key = strings.TrimSpace(f.Item.Name)
			}
			noteSSEToolCall(rc, "responses\x00"+key)
		}
		return 0

	case "response.function_call_arguments.delta":
		// Tool-call argument deltas are billable output but were previously
		// omitted from SSEOutputText (M2), zeroing tokenizer fallback.
		appendSSEOutputText(rc, f.Delta)
		if id := strings.TrimSpace(f.ItemID); id != "" {
			noteSSEToolCall(rc, "responses\x00"+id)
		}
		return utf8.RuneCountInString(f.Delta)

	case "response.created", "response.in_progress":
		// Lifecycle envelope. Capture response.id so session affinity
		// write-back has a value even if the stream is cut before
		// response.completed arrives. Do NOT touch tokens.
		if f.Response != nil && rc.ResponseID == "" {
			rc.ResponseID = f.Response.ID
		}
		return 0

	case "response.completed":
		if f.Response == nil {
			return 0
		}
		if rc.ResponseID == "" {
			rc.ResponseID = f.Response.ID
		}
		// Map status → OpenAI Chat finish_reason vocabulary; preserve
		// native for the diagnostic header side-channel.
		if rc.FinishReason == "" {
			rc.FinishReason = mapResponsesStatusLocal(f.Response.Status)
		}
		if rc.NativeFinishReason == "" && f.Response.Status != "" {
			rc.NativeFinishReason = f.Response.Status
		}
		if f.Response.Usage == nil {
			return 0
		}
		u := f.Response.Usage
		if u.TotalTokens > 0 || u.InputTokens > 0 || u.OutputTokens > 0 {
			// Responses usage only arrives on response.completed (finishReason
			// set above); the gate keeps the terminal contract enforced even if a
			// vendor ever shipped usage on an in-progress frame.
			applyFlatProviderUsageSnapshot(rc, bindingspec.OutboundOpenAIResponses,
				u.InputTokens, u.OutputTokens, u.TotalTokens,
				rc.FinishReason != "")
			if u.InputTokensDetails != nil && u.InputTokensDetails.CachedTokens > 0 {
				rc.SetTokenExtra("cached_tokens", int64(u.InputTokensDetails.CachedTokens))
			}
			if u.OutputTokensDetails != nil && u.OutputTokensDetails.ReasoningTokens > 0 {
				rc.SetTokenExtra("reasoning_tokens", int64(u.OutputTokensDetails.ReasoningTokens))
			}
		}
		return 0

	case "response.failed":
		if rc.FinishReason == "" {
			rc.FinishReason = "error"
		}
		if f.Response != nil && rc.ResponseID == "" {
			rc.ResponseID = f.Response.ID
		}
		return 0

	default:
		// Forward-compatible silence — future event kinds (image
		// generation, refusal etc.) don't crash the stream loop.
		return 0
	}
}

// mapResponsesStatusLocal mirrors chat/openai_responses.go::mapResponsesStatus.
// Local duplicate to keep sse_parsers.go free of chat-package import (same
// rationale as mapAnthropicStopReasonLocal below).
func mapResponsesStatusLocal(status string) string {
	switch status {
	case "completed":
		return "stop"
	case "incomplete":
		return "length"
	case "failed", "cancelled":
		return "error"
	case "in_progress", "":
		return ""
	default:
		return status
	}
}

// mapAnthropicStopReasonLocal / mapGeminiFinishReasonLocal mirror the
// per-protocol helpers in protocol/chat/{anthropic,gemini}.go. They are
// kept here as package-private duplicates so sse_parsers.go (the fast-
// path stream usage extractor) doesn't have to import the chat package —
// avoids a circular dep when upstream → upstream/protocol/chat would
// need to dual-direction.
func mapAnthropicStopReasonLocal(reason string) string {
	switch reason {
	case "end_turn":
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	default:
		return reason
	}
}

func mapGeminiFinishReasonLocal(reason string, hasFunctionCall bool) string {
	if hasFunctionCall && reason == "STOP" {
		return "tool_calls"
	}
	switch reason {
	case "STOP":
		return "stop"
	case "MAX_TOKENS":
		return "length"
	case "FUNCTION_CALL":
		return "tool_calls"
	case "MALFORMED_FUNCTION_CALL":
		return "malformed_function_call"
	default:
		return reason
	}
}
