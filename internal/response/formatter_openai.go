package response

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// OpenAIFormatter formats StandardResponse as OpenAI Chat Completions format.
// This is mostly passthrough since our StandardResponse is OpenAI-based.
type OpenAIFormatter struct{}

func NewOpenAIFormatter() *OpenAIFormatter     { return &OpenAIFormatter{} }
func (f *OpenAIFormatter) Name() string        { return "openai" }
func (f *OpenAIFormatter) ContentType() string { return "application/json" }

// nowUnix is a seam for tests to inject a deterministic Created timestamp.
var nowUnix = func() int64 { return time.Now().Unix() }

// jsonNullRawMessage is the canonical "null" raw message used as the
// default for choice.Logprobs when an adapter didn't supply one.
// OpenAI spec emits `logprobs: null` when logprobs weren't requested;
// nil RawMessage marshals as null, but we keep this explicit for
// readability at the call site.
var jsonNullRawMessage = json.RawMessage("null")

// applyOpenAIWireDefaults fills in the always-present-key fields that
// OpenAI Chat Completions spec requires but adapters may not have set.
// Called by FormatResponse so all OpenAI wire output meets the contract
// even when the upstream adapter only filled the substantive fields.
// 2026-05-25 wire-shape conformance fix.
func applyOpenAIWireDefaults(std *model.StandardResponse) {
	if std == nil {
		return
	}
	if std.Object == "" {
		std.Object = "chat.completion"
	}
	if std.Created == 0 {
		std.Created = nowUnix()
	}
	for i := range std.Choices {
		if std.Choices[i].Logprobs == nil {
			std.Choices[i].Logprobs = jsonNullRawMessage
		}
		// Tool-use-only assistant message: real OpenAI emits content:null,
		// not absent. StandardMessage.Content has no omitempty (model
		// fix), but the field may still be nil RawMessage if the
		// adapter set tool_calls and nothing else. nil RawMessage
		// marshals as null automatically.
		//
		// Refusal: GPT-5+ emits `refusal: null` when the assistant did
		// not refuse, `refusal: "..."` when it did. Adapters only set
		// this field when upstream actually refused; the null default
		// applied here keeps the key always present so SDK
		// ChatCompletionMessage.refusal access does not break.
		// 2026-05-26 wire-shape conformance fix.
		if std.Choices[i].Message.Refusal == nil {
			std.Choices[i].Message.Refusal = jsonNullRawMessage
		}
	}
	// usage.prompt_tokens_details / completion_tokens_details: modern
	// OpenAI always emits these nested objects. Auto-allocate when nil
	// so the JSON output carries `{cached_tokens:0}` / `{reasoning_tokens:0}`
	// instead of `null`.
	if std.Usage.PromptTokensDetails == nil {
		std.Usage.PromptTokensDetails = &model.StandardPromptTokenDetails{}
	}
	if std.Usage.CompletionTokensDetails == nil {
		std.Usage.CompletionTokensDetails = &model.StandardCompletionTokenDetails{}
	}
}

func (f *OpenAIFormatter) FormatResponse(std *model.StandardResponse) ([]byte, error) {
	if std != nil {
		std.Usage.Normalize()
		applyOpenAIWireDefaults(std)
	}
	return json.Marshal(std)
}

// openAIChunkUsageWire is the strict OpenAI-compat SSE usage wire shape.
// Replaces a previous `Usage *model.StandardUsage` direct-marshal that
// leaked gateway-internal canonical fields (cache_hit_tokens etc) and
// Anthropic field names (input_tokens / output_tokens) onto OpenAI
// client streams. Field set is OpenAI Chat Completions spec + the
// DeepSeek/Kimi/Zhipu top-level cache extensions OpenAI-compat clients
// commonly handle.
type openAIChunkUsageWire struct {
	PromptTokens          int `json:"prompt_tokens"`
	CompletionTokens      int `json:"completion_tokens"`
	TotalTokens           int `json:"total_tokens"`
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens,omitempty"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens,omitempty"`
	CachedTokens          int `json:"cached_tokens,omitempty"` // Kimi top-level (conditional per Kimi spec)
	// 2026-05-25 conformance: prompt_tokens_details / completion_tokens_details
	// MUST always emit per OpenAI streaming spec ("All requests, including
	// those with fewer than 1024 tokens, will display a cached_tokens field
	// of the usage.prompt_tokens_details..."). The non-streaming path
	// (model.StandardUsage) already does this; this is the streaming
	// counterpart.
	PromptTokensDetails     *openAIPromptTokensDetailsWire     `json:"prompt_tokens_details"`
	CompletionTokensDetails *openAICompletionTokensDetailsWire `json:"completion_tokens_details"`
}

// Sub-objects: leaf keys also drop omitempty so cached_tokens=0 / reasoning_tokens=0
// stay visible. Other vendor-specific extras (audio_tokens, predictions) keep
// omitempty — they're OpenAI extensions, not always-on per the spec.
type openAIPromptTokensDetailsWire struct {
	CachedTokens int `json:"cached_tokens"`
	AudioTokens  int `json:"audio_tokens,omitempty"`
}

type openAICompletionTokensDetailsWire struct {
	ReasoningTokens          int `json:"reasoning_tokens"`
	AudioTokens              int `json:"audio_tokens,omitempty"`
	AcceptedPredictionTokens int `json:"accepted_prediction_tokens,omitempty"`
	RejectedPredictionTokens int `json:"rejected_prediction_tokens,omitempty"`
}

type openAIChunkToolCallWire struct {
	Index    int    `json:"index"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function,omitempty"`
}

type openAIChunkDeltaWire struct {
	Role             string                    `json:"role,omitempty"`
	Content          string                    `json:"content,omitempty"`
	ReasoningContent string                    `json:"reasoning_content,omitempty"`
	ToolCalls        []openAIChunkToolCallWire `json:"tool_calls,omitempty"`
}

type openAIChunkChoiceWire struct {
	Index        int                  `json:"index"`
	Delta        openAIChunkDeltaWire `json:"delta"`
	FinishReason string               `json:"finish_reason,omitempty"`
}

// buildOpenAIChunkUsageWire projects StandardUsage into the strict
// OpenAI-compat wire shape. Reads TokenExtras vendor-original keys
// (Phase 2 pass-through) directly so cross-protocol upstream cache
// values land in the right OpenAI nested slot for the client SDK.
func buildOpenAIChunkUsageWire(u *model.StandardUsage) *openAIChunkUsageWire {
	if u == nil {
		return nil
	}
	out := &openAIChunkUsageWire{
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
		TotalTokens:      u.TotalTokens,
	}
	if u.PromptTokens == 0 && u.InputTokens > 0 {
		out.PromptTokens = u.InputTokens
	}
	if u.CompletionTokens == 0 && u.OutputTokens > 0 {
		out.CompletionTokens = u.OutputTokens
	}
	if out.TotalTokens == 0 && (out.PromptTokens > 0 || out.CompletionTokens > 0) {
		out.TotalTokens = out.PromptTokens + out.CompletionTokens
	}
	// Read vendor extras (Phase 2 pass-through keys) for the nested
	// details OpenAI-spec exposes. Anthropic upstream cache_read /
	// cache_creation land here via the cached_tokens slot — OpenAI
	// clients have no slot for cache_write, so cache_creation is
	// surfaced only on UsageEvent.token_extras, not in the SSE chunk.
	extras := u.TokenExtras
	cached := extrasFirst(extras, "cached_tokens", "cache_read_input_tokens", "prompt_cache_hit_tokens", "cachedContentTokenCount")
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		cached = int64(u.PromptTokensDetails.CachedTokens)
	}
	promptAudio := extrasFirst(extras, "prompt_audio_tokens")
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.AudioTokens > 0 {
		promptAudio = int64(u.PromptTokensDetails.AudioTokens)
	}
	// Always emit prompt_tokens_details per OpenAI streaming spec — even when
	// cached_tokens and audio_tokens are both 0. Clients indexing
	// resp.usage.prompt_tokens_details.cached_tokens rely on the path
	// existing. This pairs with the non-streaming applyOpenAIWireDefaults
	// path which auto-allocates the same struct.
	out.PromptTokensDetails = &openAIPromptTokensDetailsWire{
		CachedTokens: int(cached),
		AudioTokens:  int(promptAudio),
	}
	reasoning := extrasFirst(extras, "reasoning_tokens", "thoughtsTokenCount")
	if u.CompletionTokensDetails != nil && u.CompletionTokensDetails.ReasoningTokens > 0 {
		reasoning = int64(u.CompletionTokensDetails.ReasoningTokens)
	}
	completionAudio := extrasFirst(extras, "completion_audio_tokens")
	if u.CompletionTokensDetails != nil && u.CompletionTokensDetails.AudioTokens > 0 {
		completionAudio = int64(u.CompletionTokensDetails.AudioTokens)
	}
	accepted := extrasFirst(extras, "openai_accepted_prediction_tokens")
	rejected := extrasFirst(extras, "openai_rejected_prediction_tokens")
	// Always emit completion_tokens_details per OpenAI streaming spec — even
	// when all sub-keys are 0. Matches the non-streaming behavior.
	out.CompletionTokensDetails = &openAICompletionTokensDetailsWire{
		ReasoningTokens:          int(reasoning),
		AudioTokens:              int(completionAudio),
		AcceptedPredictionTokens: int(accepted),
		RejectedPredictionTokens: int(rejected),
	}
	// Top-level DeepSeek/Kimi/Zhipu extensions — OpenAI-compat SDKs in the
	// wild surface these even though they aren't in the official OpenAI
	// spec. Pass-through when set so DeepSeek/Kimi clients keep working.
	if v := extras["prompt_cache_hit_tokens"]; v > 0 {
		out.PromptCacheHitTokens = int(v)
	}
	if v := extras["prompt_cache_miss_tokens"]; v > 0 {
		out.PromptCacheMissTokens = int(v)
	}
	// Kimi top-level cached_tokens — only emit if NOT already surfaced via
	// prompt_tokens_details.cached_tokens (avoid duplicating the same
	// number under two field names).
	if cached == 0 {
		if v := extras["cached_tokens"]; v > 0 {
			out.CachedTokens = int(v)
		}
	}
	return out
}

// extrasFirst returns the first positive int64 in extras for any of the
// supplied keys, else 0. Used to pick across vendor aliases when the
// strict OpenAI wire only has one slot for a given semantic.
func extrasFirst(extras map[string]int64, keys ...string) int64 {
	for _, k := range keys {
		if v, ok := extras[k]; ok && v > 0 {
			return v
		}
	}
	return 0
}

func (f *OpenAIFormatter) FormatEvent(event *model.StandardStreamEvent) ([]byte, error) {
	if event == nil {
		return nil, nil
	}
	if event.Done {
		return []byte("data: [DONE]\n\n"), nil
	}
	if event.ErrorMessage != "" {
		code := event.ErrorCode
		if code == "" {
			code = "stream_error"
		}
		data, err := json.Marshal(map[string]any{
			"error": map[string]any{
				"message": event.ErrorMessage,
				"code":    code,
			},
		})
		if err != nil {
			return nil, err
		}
		return []byte(fmt.Sprintf("data: %s\n\n", data)), nil
	}
	if len(event.InvalidToolCalls) > 0 {
		data, err := json.Marshal(map[string]any{
			"error": map[string]any{
				"message": "streamed tool call could not be finalized",
				"code":    "invalid_tool_call",
				"details": event.InvalidToolCalls,
			},
		})
		if err != nil {
			return nil, err
		}
		return []byte(fmt.Sprintf("data: %s\n\n", data)), nil
	}
	if event.Usage == nil &&
		event.TextDelta == "" &&
		event.ReasoningDelta == "" &&
		len(event.ToolCallDeltas) == 0 &&
		event.FinishReason == "" &&
		event.Role == "" {
		return nil, nil
	}
	payload := struct {
		ID      string                   `json:"id,omitempty"`
		Object  string                   `json:"object,omitempty"`
		Model   string                   `json:"model,omitempty"`
		Choices *[]openAIChunkChoiceWire `json:"choices,omitempty"`
		Usage   *openAIChunkUsageWire    `json:"usage,omitempty"`
	}{
		ID:     event.ID,
		Object: event.Object,
		Model:  event.Model,
		Usage:  buildOpenAIChunkUsageWire(event.Usage),
	}
	if payload.Object == "" {
		payload.Object = "chat.completion.chunk"
	}
	if event.TextDelta != "" || event.ReasoningDelta != "" || len(event.ToolCallDeltas) > 0 || event.FinishReason != "" || event.Role != "" {
		choice := openAIChunkChoiceWire{
			Index:        event.OutputIndex,
			FinishReason: event.FinishReason,
		}
		choice.Delta.Role = event.Role
		choice.Delta.Content = event.TextDelta
		choice.Delta.ReasoningContent = event.ReasoningDelta
		for _, tc := range event.ToolCallDeltas {
			out := openAIChunkToolCallWire{
				Index: tc.Index,
				ID:    tc.ID,
				Type:  tc.Type,
			}
			out.Function.Name = tc.Function.Name
			out.Function.Arguments = tc.Function.Arguments
			choice.Delta.ToolCalls = append(choice.Delta.ToolCalls, out)
		}
		choices := []openAIChunkChoiceWire{choice}
		payload.Choices = &choices
	} else if payload.Usage != nil {
		// OpenAI include_usage terminal frames keep an explicit empty choices array.
		choices := make([]openAIChunkChoiceWire, 0)
		payload.Choices = &choices
	}
	// Normalize is implicit in buildOpenAIChunkUsageWire (it pulls
	// prompt/completion/total from input/output alias when needed).
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return []byte(fmt.Sprintf("data: %s\n\n", data)), nil
}
