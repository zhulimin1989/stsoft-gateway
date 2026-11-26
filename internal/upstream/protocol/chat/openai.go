// Package chat hosts the chat-capability protocol adapters. Each file is
// one wire-level protocol implementation (openai_chat / anthropic_messages /
// gemini_generate / cohere_v2_chat / ...) — a concrete struct implementing
// protocol.ChatAdapter.
//
// M1 platforming note: legacy structs in internal/upstream/adapter_*.go
// remain in place until PR-4 cuts the dispatcher over. New chat adapters
// added during M2/M3 should be written directly under this package and not
// duplicated in the legacy layer.
package chat

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerusage"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// OpenAI implements protocol.ChatAdapter, protocol.RawChatPassthrough, and
// protocol.MultiChat for the OpenAI chat completion protocol
// (POST {baseURL}/v1/chat/completions, Bearer auth, OpenAI SSE shape).
//
// Wire-level decisions:
//   - URL: `<baseURL>/v1/chat/completions` (joined defensively)
//   - Auth: `Authorization: Bearer <key>` by default; `x-api-key` header
//     supported when plan.AuthType == "x-api-key" (covers Azure-via-key and
//     a few clones that use OpenAI's body shape with a different header)
//   - Body: gateway-side convert.StandardToOpenAI handles parameter
//     reshaping and rename rules
//   - SSE: openai stream chunks may carry multiple choices in one frame
//     (n>1 / parallel outputs / parallel tool calls). MultiChat surfaces
//     per-choice events so downstream formatters preserve `output_index`.
type OpenAI struct{}

// NewOpenAI constructs the protocol adapter. The struct is stateless so
// callers may register a single instance globally and share it across
// goroutines.
func NewOpenAI() *OpenAI { return &OpenAI{} }

// compile-time assertions — surface mismatch as build errors rather than
// "missing method" panics at registration time.
var (
	_ protocol.ChatAdapter        = (*OpenAI)(nil)
	_ protocol.RawChatPassthrough = (*OpenAI)(nil)
	_ protocol.MultiChat          = (*OpenAI)(nil)
)

func (a *OpenAI) Name() string { return "openai_chat" }

func (a *OpenAI) BuildRequest(plan model.AttemptPlan, std *model.StandardRequest) (*http.Request, error) {
	body, err := translatedChatRequestBody(plan, std, bindingspec.TranslatorStandardToOpenAI)
	if err != nil {
		return nil, err
	}
	return a.BuildRequestRaw(plan, body)
}

func (a *OpenAI) BuildRequestRaw(plan model.AttemptPlan, body []byte) (*http.Request, error) {
	method, url := openAIRequestTarget(plan)
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	switch openAIAuthScheme(plan) {
	case "x-api-key":
		req.Header.Set("X-API-Key", plan.APIKey)
	default:
		req.Header.Set("Authorization", "Bearer "+plan.APIKey)
	}
	return req, nil
}

func openAIRequestTarget(plan model.AttemptPlan) (string, string) {
	return protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:       http.MethodPost,
		DefaultPathTemplate: "/v1/chat/completions",
	})
}

func openAIAuthScheme(plan model.AttemptPlan) string {
	if plan.OutboundSpec != nil && plan.OutboundSpec.AuthScheme != "" {
		return plan.OutboundSpec.AuthScheme
	}
	return plan.AuthType
}

// openAIResponseShape is the union of fields we read from a non-streaming
// OpenAI chat completion. system_fingerprint / service_tier are
// first-class on StandardResponse since 2026-05-26 (wire-shape conformance
// fix); ParseResponse lifts them to the typed StandardResponse fields and
// also keeps the VendorExtras line for billing/observability consumers
// that index by the raw vendor key.
//
// Choices intentionally uses model.StandardChoice (not a local mirror) so
// json.Unmarshal naturally fills StandardMessage.Refusal — the model
// gained that field in the same conformance pass.
type openAIResponseShape struct {
	ID                string                 `json:"id"`
	Object            string                 `json:"object"`
	Model             string                 `json:"model"`
	Choices           []model.StandardChoice `json:"choices"`
	SystemFingerprint string                 `json:"system_fingerprint,omitempty"` // P0 #86: observability
	ServiceTier       string                 `json:"service_tier,omitempty"`       // P0 #86: pricing tier
	Usage             struct {
		PromptTokens          int `json:"prompt_tokens"`
		CompletionTokens      int `json:"completion_tokens"`
		TotalTokens           int `json:"total_tokens"`
		InputTokens           int `json:"input_tokens"`
		OutputTokens          int `json:"output_tokens"`
		CacheHitTokens        int `json:"cache_hit_tokens"`
		CacheWriteTokens      int `json:"cache_write_tokens"`
		PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens"`
		PromptCacheMissTokens int `json:"prompt_cache_miss_tokens"`
		CachedTokens          int `json:"cached_tokens"`
		PromptTokensDetails   *struct {
			CachedTokens int `json:"cached_tokens"`
			AudioTokens  int `json:"audio_tokens"`
		} `json:"prompt_tokens_details"`
		CompletionTokensDetails *struct {
			ReasoningTokens int `json:"reasoning_tokens"`
			AudioTokens     int `json:"audio_tokens"`
			// P0 #86 (2026-05-21): Predicted Outputs feature. accepted
			// counts in input price (already in prompt_tokens); rejected
			// is wasted but still billed at input rate. Missing them
			// silently undercounts cost.
			AcceptedPredictionTokens int `json:"accepted_prediction_tokens"`
			RejectedPredictionTokens int `json:"rejected_prediction_tokens"`
		} `json:"completion_tokens_details"`
	} `json:"usage"`
	InputSensitive      *bool           `json:"input_sensitive,omitempty"`
	InputSensitiveType  *int            `json:"input_sensitive_type,omitempty"`
	OutputSensitive     *bool           `json:"output_sensitive,omitempty"`
	OutputSensitiveType *int            `json:"output_sensitive_type,omitempty"`
	BaseResp            json.RawMessage `json:"base_resp,omitempty"`
}

func (a *OpenAI) ParseResponse(body []byte) (*model.StandardResponse, error) {
	var resp openAIResponseShape
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}
	providerSnapshot := providerusage.DecodeOpenAIResponse(
		body,
		bindingspec.OutboundOpenAI,
		model.UsageEvidenceSourceProviderResponse,
	)
	stdResp := &model.StandardResponse{
		ID:      resp.ID,
		Object:  resp.Object,
		Model:   resp.Model,
		Choices: resp.Choices,
		Usage: model.StandardUsage{
			PromptTokens:          resp.Usage.PromptTokens,
			CompletionTokens:      resp.Usage.CompletionTokens,
			TotalTokens:           resp.Usage.TotalTokens,
			InputTokens:           resp.Usage.InputTokens,
			OutputTokens:          resp.Usage.OutputTokens,
			CacheHitTokens:        resp.Usage.CacheHitTokens,
			CacheWriteTokens:      resp.Usage.CacheWriteTokens,
			PromptCacheHitTokens:  resp.Usage.PromptCacheHitTokens,
			PromptCacheMissTokens: resp.Usage.PromptCacheMissTokens,
			ProviderUsage:         providerSnapshot,
		},
	}
	// A valid provider snapshot is the canonical numeric projection. This also
	// handles compatible responses that use input_tokens/output_tokens rather
	// than prompt_tokens/completion_tokens, and preserves an authoritative
	// explicit all-zero usage fact for applyUsageToRequestContext.
	if providerSnapshot != nil && providerSnapshot.IsCompleteAndValid() {
		stdResp.Usage.PromptTokens = providerSnapshot.PromptTokens
		stdResp.Usage.CompletionTokens = providerSnapshot.OutputTokens
		stdResp.Usage.TotalTokens = providerSnapshot.TotalTokens
		stdResp.Usage.InputTokens = providerSnapshot.InputTokens
		stdResp.Usage.OutputTokens = providerSnapshot.OutputTokens
	}
	// 2026-05-26 wire-shape conformance: lift system_fingerprint /
	// service_tier from upstream raw body into first-class
	// StandardResponse fields so the OpenAI formatter surfaces them on
	// the client wire body. The VendorExtras line below keeps the same
	// values under their raw vendor keys for billing/observability that
	// indexes by vendor-original name. Both paths coexist on purpose.
	if resp.SystemFingerprint != "" {
		fp := resp.SystemFingerprint
		stdResp.SystemFingerprint = &fp
	}
	if resp.ServiceTier != "" {
		tier := resp.ServiceTier
		stdResp.ServiceTier = &tier
	}
	if resp.Usage.PromptTokensDetails != nil {
		stdResp.Usage.PromptTokensDetails = &model.StandardPromptTokenDetails{
			CachedTokens: resp.Usage.PromptTokensDetails.CachedTokens,
			AudioTokens:  resp.Usage.PromptTokensDetails.AudioTokens,
		}
	}
	if resp.Usage.CompletionTokensDetails != nil {
		stdResp.Usage.CompletionTokensDetails = &model.StandardCompletionTokenDetails{
			ReasoningTokens: resp.Usage.CompletionTokensDetails.ReasoningTokens,
			AudioTokens:     resp.Usage.CompletionTokensDetails.AudioTokens,
		}
	}
	// Push every observed token-field with its VENDOR-ORIGINAL wire key into
	// TokenExtras. Phase 2 (2026-05-21): the gateway no longer collapses
	// vendor-named fields into canonical keys (cache_hit_tokens etc) —
	// downstream billing/analytics consumes the raw vendor names so its
	// tariff table is the single source of "what this provider charges
	// for cache hit / reasoning / audio". Same convention used by the
	// fast-path ExtractUsage (usage_extractor.go) post-Phase 1, and by
	// the Gemini adapter post-bug-fix.
	extras := map[string]int64{}
	if resp.Usage.CachedTokens > 0 {
		// Kimi/Moonshot reports cache hits at usage.cached_tokens while
		// prompt_tokens already includes those cached tokens. Preserve the
		// breakdown without changing PromptTokens so billing can subtract the
		// cache-hit portion exactly once when pricing regular input.
		extras["cached_tokens"] = int64(resp.Usage.CachedTokens)
	}
	if resp.Usage.PromptTokensDetails != nil {
		if resp.Usage.PromptTokensDetails.CachedTokens > 0 {
			// Prefer the canonical OpenAI nested field if an upstream sends both.
			extras["cached_tokens"] = int64(resp.Usage.PromptTokensDetails.CachedTokens)
		}
	}
	if resp.Usage.PromptCacheHitTokens > 0 {
		extras["prompt_cache_hit_tokens"] = int64(resp.Usage.PromptCacheHitTokens)
	}
	if resp.Usage.PromptCacheMissTokens > 0 {
		extras["prompt_cache_miss_tokens"] = int64(resp.Usage.PromptCacheMissTokens)
	}
	if resp.Usage.CompletionTokensDetails != nil {
		if resp.Usage.CompletionTokensDetails.ReasoningTokens > 0 {
			extras["reasoning_tokens"] = int64(resp.Usage.CompletionTokensDetails.ReasoningTokens)
		}
		if resp.Usage.CompletionTokensDetails.AudioTokens > 0 {
			extras["completion_audio_tokens"] = int64(resp.Usage.CompletionTokensDetails.AudioTokens)
		}
		if resp.Usage.CompletionTokensDetails.AcceptedPredictionTokens > 0 {
			extras["openai_accepted_prediction_tokens"] = int64(resp.Usage.CompletionTokensDetails.AcceptedPredictionTokens)
		}
		if resp.Usage.CompletionTokensDetails.RejectedPredictionTokens > 0 {
			extras["openai_rejected_prediction_tokens"] = int64(resp.Usage.CompletionTokensDetails.RejectedPredictionTokens)
		}
	}
	if resp.Usage.PromptTokensDetails != nil && resp.Usage.PromptTokensDetails.AudioTokens > 0 {
		extras["prompt_audio_tokens"] = int64(resp.Usage.PromptTokensDetails.AudioTokens)
	}
	if len(extras) > 0 {
		stdResp.Usage.TokenExtras = extras
	}
	vendorExtras := map[string]string{}
	if resp.ServiceTier != "" {
		vendorExtras["service_tier"] = resp.ServiceTier
	}
	if resp.SystemFingerprint != "" {
		vendorExtras["system_fingerprint"] = resp.SystemFingerprint
	}
	if len(vendorExtras) > 0 {
		stdResp.Usage.VendorExtras = vendorExtras
	}
	applyOpenAICompatVendorResponseExtras(stdResp, resp)
	stdResp.Usage.Normalize()
	return stdResp, nil
}

func applyOpenAICompatVendorResponseExtras(stdResp *model.StandardResponse, resp openAIResponseShape) {
	if stdResp == nil {
		return
	}
	if stdResp.Usage.VendorExtras == nil {
		stdResp.Usage.VendorExtras = map[string]string{}
	}
	addBoolVendorExtra(stdResp.Usage.VendorExtras, "input_sensitive", resp.InputSensitive)
	addIntVendorExtra(stdResp.Usage.VendorExtras, "input_sensitive_type", resp.InputSensitiveType)
	addBoolVendorExtra(stdResp.Usage.VendorExtras, "output_sensitive", resp.OutputSensitive)
	addIntVendorExtra(stdResp.Usage.VendorExtras, "output_sensitive_type", resp.OutputSensitiveType)
	if len(resp.BaseResp) > 0 && string(resp.BaseResp) != "null" {
		stdResp.Usage.VendorExtras["base_resp"] = string(resp.BaseResp)
	}
	if len(stdResp.Usage.VendorExtras) == 0 {
		stdResp.Usage.VendorExtras = nil
	}
}

func addBoolVendorExtra(out map[string]string, key string, value *bool) {
	if value != nil {
		out[key] = strconv.FormatBool(*value)
	}
}

func addIntVendorExtra(out map[string]string, key string, value *int) {
	if value != nil {
		out[key] = strconv.Itoa(*value)
	}
}

// openAIStreamPayload is the per-chunk SSE JSON shape. Kept separate from
// openAIResponseShape because the streaming variant uses `delta` rather
// than `message` and SSE chunks may have an empty `choices` array (a
// usage-only chunk at the end of the stream — OpenAI's pattern).
type openAIStreamPayload struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Model   string `json:"model"`
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Role             string `json:"role"`
			Content          string `json:"content"`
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
	Usage *openAIStreamUsageWire `json:"usage"`
}

// openAIStreamUsageWire — see toStandardUsage. Vendor-preserve SSE chunk
// usage struct (Phase 2 2026-05-21). Replaces direct *model.StandardUsage
// unmarshal which dropped vendor extension fields with no canonical
// counterpart (accepted/rejected_prediction_tokens).
type openAIStreamUsageWire struct {
	PromptTokens          int `json:"prompt_tokens"`
	CompletionTokens      int `json:"completion_tokens"`
	TotalTokens           int `json:"total_tokens"`
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens"`
	CachedTokens          int `json:"cached_tokens"`
	PromptTokensDetails   *struct {
		CachedTokens int `json:"cached_tokens"`
		AudioTokens  int `json:"audio_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *struct {
		ReasoningTokens          int `json:"reasoning_tokens"`
		AudioTokens              int `json:"audio_tokens"`
		AcceptedPredictionTokens int `json:"accepted_prediction_tokens"`
		RejectedPredictionTokens int `json:"rejected_prediction_tokens"`
	} `json:"completion_tokens_details,omitempty"`
}

func (u *openAIStreamUsageWire) toStandardUsage() *model.StandardUsage {
	if u == nil {
		return nil
	}
	out := &model.StandardUsage{
		PromptTokens:          u.PromptTokens,
		CompletionTokens:      u.CompletionTokens,
		TotalTokens:           u.TotalTokens,
		PromptCacheHitTokens:  u.PromptCacheHitTokens,
		PromptCacheMissTokens: u.PromptCacheMissTokens,
	}
	if u.PromptTokensDetails != nil {
		out.PromptTokensDetails = &model.StandardPromptTokenDetails{
			CachedTokens: u.PromptTokensDetails.CachedTokens,
			AudioTokens:  u.PromptTokensDetails.AudioTokens,
		}
	}
	if u.CompletionTokensDetails != nil {
		out.CompletionTokensDetails = &model.StandardCompletionTokenDetails{
			ReasoningTokens: u.CompletionTokensDetails.ReasoningTokens,
			AudioTokens:     u.CompletionTokensDetails.AudioTokens,
		}
	}
	extras := map[string]int64{}
	if u.PromptTokensDetails != nil {
		if u.PromptTokensDetails.CachedTokens > 0 {
			extras["cached_tokens"] = int64(u.PromptTokensDetails.CachedTokens)
		}
		if u.PromptTokensDetails.AudioTokens > 0 {
			extras["prompt_audio_tokens"] = int64(u.PromptTokensDetails.AudioTokens)
		}
	}
	if u.CachedTokens > 0 {
		extras["cached_tokens"] = int64(u.CachedTokens)
	}
	if u.PromptCacheHitTokens > 0 {
		extras["prompt_cache_hit_tokens"] = int64(u.PromptCacheHitTokens)
	}
	if u.PromptCacheMissTokens > 0 {
		extras["prompt_cache_miss_tokens"] = int64(u.PromptCacheMissTokens)
	}
	if u.CompletionTokensDetails != nil {
		if u.CompletionTokensDetails.ReasoningTokens > 0 {
			extras["reasoning_tokens"] = int64(u.CompletionTokensDetails.ReasoningTokens)
		}
		if u.CompletionTokensDetails.AudioTokens > 0 {
			extras["completion_audio_tokens"] = int64(u.CompletionTokensDetails.AudioTokens)
		}
		if u.CompletionTokensDetails.AcceptedPredictionTokens > 0 {
			extras["openai_accepted_prediction_tokens"] = int64(u.CompletionTokensDetails.AcceptedPredictionTokens)
		}
		if u.CompletionTokensDetails.RejectedPredictionTokens > 0 {
			extras["openai_rejected_prediction_tokens"] = int64(u.CompletionTokensDetails.RejectedPredictionTokens)
		}
	}
	if len(extras) > 0 {
		out.TokenExtras = extras
	}
	return out
}

// extractStreamPayload peels the `data: ...` line out of an SSE event
// block and unmarshals the JSON. Recognised sentinels:
//   - empty payload → not recognised (caller passes line through)
//   - `[DONE]` → recognised, returns done=true
//   - non-JSON noise → returns the unmarshal error
//
// recognised=false on success means "this is not an openai data-event"
// (e.g. an `event:` line by itself, a comment, etc.) and the upstream
// passthrough should write the bytes verbatim.
func extractStreamPayload(line []byte) (payload openAIStreamPayload, done, recognised bool, err error) {
	raw, ok := protocol.SSEDataPayload(line)
	if !ok {
		return payload, false, false, nil
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return payload, false, false, nil
	}
	if trimmed == "[DONE]" {
		return payload, true, true, nil
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return payload, false, false, err
	}
	return payload, false, true, nil
}

// eventFromChoice projects a single OpenAI choice into the gateway's
// internal StandardStreamEvent shape. chunk-level fields (ID/Object/Model)
// are copied so each event is self-contained downstream; the formatter
// otherwise has to thread the parent payload through.
//
// Usage attachment is gated on attachUsage so a multi-choice chunk's usage
// object lands on choice[0] only — otherwise the downstream usage
// accumulator (SSEState.Usage) would double-count.
func eventFromChoice(p openAIStreamPayload, idx int, attachUsage bool) *model.StandardStreamEvent {
	choice := p.Choices[idx]
	event := &model.StandardStreamEvent{
		ID:             p.ID,
		Object:         p.Object,
		Model:          p.Model,
		OutputIndex:    choice.Index,
		Role:           choice.Delta.Role,
		TextDelta:      choice.Delta.Content,
		ReasoningDelta: choice.Delta.ReasoningContent,
		FinishReason:   choice.FinishReason,
	}
	if attachUsage && p.Usage != nil {
		event.Usage = p.Usage.toStandardUsage()
		if event.Usage != nil {
			event.Usage.Normalize()
		}
	}
	if len(choice.Delta.ToolCalls) > 0 {
		event.ToolCallDeltas = make([]model.ToolCallDelta, 0, len(choice.Delta.ToolCalls))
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
	}
	return event
}

// ParseSSEEvent — singular event path used by adapters/formatters that
// don't care about fan-out. For multi-choice OpenAI streams the call
// site SHOULD prefer ParseSSEEvents (MultiChat interface); using this
// method on a multi-choice chunk silently drops choices[1..N-1].
func (a *OpenAI) ParseSSEEvent(line []byte) (*model.StandardStreamEvent, error) {
	p, done, ok, err := extractStreamPayload(line)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	if done {
		return &model.StandardStreamEvent{Done: true}, nil
	}
	if len(p.Choices) == 0 {
		ev := &model.StandardStreamEvent{ID: p.ID, Object: p.Object, Model: p.Model}
		if p.Usage != nil {
			ev.Usage = p.Usage.toStandardUsage()
			if ev.Usage != nil {
				ev.Usage.Normalize()
			}
		}
		return ev, nil
	}
	return eventFromChoice(p, 0, true), nil
}

// IsTerminalFrame returns true for OpenAI's logical-end-of-stream marker:
// the `data: [DONE]` sentinel that closes every spec-compliant
// chat-completions stream. Uses SSEDataPayload + exact-match comparison
// (cheaper than full ParseSSEEvent for the hot SSE loop). M-7 C1.
func (a *OpenAI) IsTerminalFrame(event []byte) bool {
	data, ok := protocol.SSEDataPayload(event)
	if !ok {
		return false
	}
	return bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]"))
}

// ParseEvent is a transitional alias for ParseSSEEvent matching the
// legacy upstream.ResponseAdapter interface. Lets us register chat.OpenAI
// in the legacy bundle template without dispatch-layer code changes.
// To be removed in a follow-up cleanup PR once dispatch consumes
// protocol.ChatAdapter directly.
func (a *OpenAI) ParseEvent(line []byte) (*model.StandardStreamEvent, error) {
	return a.ParseSSEEvent(line)
}

// ParseEvents is the legacy-name alias for ParseSSEEvents, matching the
// legacy response.SSEMultiEventParser interface. See ParseEvent for the
// removal plan.
func (a *OpenAI) ParseEvents(line []byte) ([]*model.StandardStreamEvent, error) {
	return a.ParseSSEEvents(line)
}

// ParseSSEEvents — fan-out for the n>1 / parallel-tool-call case. The
// SSEConverter prefers this over ParseSSEEvent via interface assertion
// (mirrors response.SSEMultiEventParser).
//
// Spec: GW-6.
func (a *OpenAI) ParseSSEEvents(line []byte) ([]*model.StandardStreamEvent, error) {
	p, done, ok, err := extractStreamPayload(line)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	if done {
		return []*model.StandardStreamEvent{{Done: true}}, nil
	}
	if len(p.Choices) == 0 {
		ev := &model.StandardStreamEvent{ID: p.ID, Object: p.Object, Model: p.Model}
		if p.Usage != nil {
			ev.Usage = p.Usage.toStandardUsage()
			if ev.Usage != nil {
				ev.Usage.Normalize()
			}
		}
		return []*model.StandardStreamEvent{ev}, nil
	}
	out := make([]*model.StandardStreamEvent, 0, len(p.Choices))
	for i := range p.Choices {
		out = append(out, eventFromChoice(p, i, i == 0))
	}
	return out, nil
}
