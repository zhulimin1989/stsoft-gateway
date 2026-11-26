package response

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerusage"
	"github.com/tokenplatform/gateway/internal/tokencount"
)

// usageResponse 容忍 OpenAI / Anthropic / Gemini 三种 wire 形态：
//   - OpenAI / Anthropic 非流式：top-level "usage" 对象
//   - Anthropic 非流式 finish 信号：top-level "stop_reason" 字符串
//   - Gemini：top-level "usageMetadata" 对象 + candidates[].finishReason
type usageResponse struct {
	Usage   *usageData `json:"usage"`
	Choices []struct {
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	StopReason string `json:"stop_reason"` // Anthropic non-streaming: "end_turn", "max_tokens", etc.

	// Gemini generateContent / streamGenerateContent
	UsageMetadata *geminiUsage      `json:"usageMetadata,omitempty"`
	Candidates    []geminiCandidate `json:"candidates,omitempty"`
	// P0 #86 (2026-05-21): top-level vendor observability fields.
	ModelVersion      string `json:"modelVersion,omitempty"`
	SystemFingerprint string `json:"system_fingerprint,omitempty"`
	ServiceTier       string `json:"service_tier,omitempty"`
}

type usageData struct {
	// OpenAI / DeepSeek / Zhipu / Hunyuan etc. — OpenAI-compat top-level fields.
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`

	// DeepSeek OpenAI-compat: top-level cache breakdown (not nested in details).
	// Same field on the wire across DeepSeek / Zhipu / Kimi when they extend
	// OpenAI's usage block. Adapter path covers these via openai.go:93-96.
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens"`

	// Kimi/Moonshot quirk (BUG-16 2026-05-21): top-level `cached_tokens`,
	// not nested under prompt_tokens_details. Documented at
	// platform.moonshot.cn/docs/api/chat. Fallback after the OpenAI nested
	// path so OpenAI-canonical wins when both are present (shouldn't happen).
	CachedTokens int `json:"cached_tokens"`

	// OpenAI o-series + multimodal detail fields. Cached prompt tokens (90%
	// discounted) and audio input surface under prompt_tokens_details;
	// reasoning tokens (billed as completion) and audio output under
	// completion_tokens_details. BUG-12 (2026-05-21): audio_tokens added.
	// 2026-05-22: accepted/rejected_prediction_tokens added — OpenAI
	// Predicted Outputs feature, parity with sse_parsers.go
	// openAIStreamChunkUsage.
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
		AudioTokens  int `json:"audio_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *struct {
		ReasoningTokens          int `json:"reasoning_tokens"`
		AudioTokens              int `json:"audio_tokens"`
		AcceptedPredictionTokens int `json:"accepted_prediction_tokens"`
		RejectedPredictionTokens int `json:"rejected_prediction_tokens"`
	} `json:"completion_tokens_details,omitempty"`

	// Anthropic Messages API shape — same `usage` object, different field names.
	// Adapter path covers these via anthropic.go:79-84; fast path / passthrough
	// needs them too if Anthropic→Anthropic is same-wire.
	//
	// Per anthropic.go:102-110 semantic: input_tokens excludes cache_creation
	// and cache_read; the gateway sums all three for PromptTokens so the
	// downstream consumer sees "total input tokens that participated".
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	// Anthropic Claude 4+ vendor extras (2026-05-22). Parity with
	// sse_parsers.go anthropicChunkUsage + chat/anthropic.go ParseResponse.
	// These don't participate in InputTokens sum — cache_creation_input_tokens
	// already counts them at the parent level; ephemeral_5m/1h are a TTL
	// breakdown of that same total.
	CacheCreation *struct {
		Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
		Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation,omitempty"`
	ServerToolUse *struct {
		WebSearchRequests int `json:"web_search_requests"`
	} `json:"server_tool_use,omitempty"`
	ContainerUseInputTokens int    `json:"container_use_input_tokens,omitempty"`
	ServiceTier             string `json:"service_tier,omitempty"`
}

// knownUsageKeys lists every top-level usage-block key that apply() handles
// explicitly. Used by applyUnknownUsageKeys to skip already-processed fields
// when forwarding the rest into rc.TokenExtras / rc.VendorExtras as
// vendor-original passthrough (P1, 2026-05-22).
//
// 维护规则:apply() 每加一条显式字段处理,在此 set 加同名 key,否则会被
// unknown-pass 二次 push,跟显式处理的值冲突。
var knownUsageKeys = map[string]struct{}{
	// OpenAI-compat 基础 + 嵌套结构 root
	"prompt_tokens":             {},
	"completion_tokens":         {},
	"total_tokens":              {},
	"prompt_tokens_details":     {},
	"completion_tokens_details": {},
	// DeepSeek / Kimi top-level cache extras
	"prompt_cache_hit_tokens":  {},
	"prompt_cache_miss_tokens": {},
	"cached_tokens":            {},
	// Anthropic Messages API
	"input_tokens":                {},
	"output_tokens":               {},
	"cache_creation_input_tokens": {},
	"cache_read_input_tokens":     {},
	"cache_creation":              {},
	"server_tool_use":             {},
	"container_use_input_tokens":  {},
	"service_tier":                {},
}

// knownGeminiUsageMetadataKeys is the Gemini-path counterpart — every key
// applyGeminiVendorExtras + the inline Gemini handler in ExtractUsage know
// about. New Gemini fields outside this set get forwarded to TokenExtras /
// VendorExtras the same way as OpenAI vendor passthrough.
var knownGeminiUsageMetadataKeys = map[string]struct{}{
	"promptTokenCount":        {},
	"candidatesTokenCount":    {},
	"totalTokenCount":         {},
	"thoughtsTokenCount":      {},
	"cachedContentTokenCount": {},
	"toolUsePromptTokenCount": {},
	"promptTokensDetails":     {},
	"candidatesTokensDetails": {},
}

// unknownKeyMaxLen caps the length of vendor field names accepted into
// TokenExtras / VendorExtras. Defends against upstream returning
// excessively long opaque identifiers (debug ids, internal hashes) that
// would pollute the event without billing value. 50 chars is enough for
// any reasonable wire field name; current longest known is
// `anthropic_container_use_input_tokens` at 36.
const unknownKeyMaxLen = 50

// applyUnknownUsageKeys forwards every key in raw that is NOT in knownSet
// into rc.TokenExtras / rc.VendorExtras using its vendor-original name.
// Best-effort: parse failures and intentionally skipped fields are recorded
// as FieldDisposition evidence so forward-compat drops are observable.
//
// Forward-compat purpose: when a vendor adds a new usage field next
// month, gateway captures it immediately under its wire name without code
// changes; billing decides what to charge for the new key.
func applyUnknownUsageKeys(rc *model.RequestContext, raw map[string]json.RawMessage, knownSet map[string]struct{}, rootPath ...string) {
	if rc == nil || len(raw) == 0 {
		return
	}
	root := "$.usage"
	if len(rootPath) > 0 && strings.TrimSpace(rootPath[0]) != "" {
		root = strings.TrimSpace(rootPath[0])
	}
	for k, v := range raw {
		if _, known := knownSet[k]; known {
			continue
		}
		if len(k) == 0 || len(k) > unknownKeyMaxLen {
			recordResponseUnknownUsageDisposition(rc, root+".<oversized_key>", model.FieldActionUnknownUnmapped, "usage_vendor_extra_key_oversized", "")
			continue
		}
		// JSON null must be caught before the int64/string attempts below:
		// json.Unmarshal(`null`, &int64) and (`null`, &string) both succeed
		// as no-ops (n=0 / s=""), which would misclassify null as
		// non_positive / empty_string. null is an unmapped value, not a
		// zero — record it as unknown_unmapped.
		if strings.TrimSpace(string(v)) == "null" {
			recordResponseUnknownUsageDisposition(rc, root+"."+k, model.FieldActionUnknownUnmapped, "usage_vendor_extra_null", k)
			continue
		}
		// Try int64 first.
		var n int64
		if err := json.Unmarshal(v, &n); err == nil {
			if n > 0 {
				rc.SetTokenExtra(k, n)
				recordResponseVendorExtraDisposition(rc, root+"."+k, "usage_vendor_extra_preserve", k)
			} else {
				recordResponseUnknownUsageDisposition(rc, root+"."+k, model.FieldActionIgnored, "usage_vendor_extra_non_positive", k)
			}
			continue
		}
		// Then plain string.
		var s string
		if err := json.Unmarshal(v, &s); err == nil {
			if s != "" {
				rc.SetVendorExtra(k, s)
				recordResponseVendorExtraDisposition(rc, root+"."+k, "usage_vendor_extra_preserve", k)
			} else {
				recordResponseUnknownUsageDisposition(rc, root+"."+k, model.FieldActionIgnored, "usage_vendor_extra_empty_string", k)
			}
			continue
		}
		recordResponseUnknownUsageDisposition(rc, root+"."+k, model.FieldActionUnknownUnmapped, classifyUnknownUsageSkipReason(v), k)
	}
}

func classifyUnknownUsageSkipReason(v json.RawMessage) string {
	trimmed := strings.TrimSpace(string(v))
	switch {
	case trimmed == "null":
		return "usage_vendor_extra_null"
	case trimmed == "true" || trimmed == "false":
		return "usage_vendor_extra_bool"
	case strings.HasPrefix(trimmed, "{"):
		return "usage_vendor_extra_object"
	case strings.HasPrefix(trimmed, "["):
		return "usage_vendor_extra_array"
	default:
		return "usage_vendor_extra_unhandled_shape"
	}
}

// extractRawUsageMap pulls the raw `usage` block from a JSON body as a
// flat key → RawMessage map. Used by ExtractUsage to feed
// applyUnknownUsageKeys after the typed handler runs. Returns nil on
// parse failure or absent field — applyUnknownUsageKeys is a no-op then.
func extractRawUsageMap(body []byte) map[string]json.RawMessage {
	var wrap struct {
		Usage map[string]json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(body, &wrap); err != nil {
		return nil
	}
	return wrap.Usage
}

// extractRawUsageMetadataMap is the Gemini-shape counterpart of
// extractRawUsageMap (Gemini uses `usageMetadata` not `usage`).
func extractRawUsageMetadataMap(body []byte) map[string]json.RawMessage {
	var wrap struct {
		UsageMetadata map[string]json.RawMessage `json:"usageMetadata"`
	}
	if err := json.Unmarshal(body, &wrap); err != nil {
		return nil
	}
	return wrap.UsageMetadata
}

// hasAnyTokenCount reports whether the usage block carries at least one
// non-zero counter on any of the supported wire shapes. Used to decide
// "provider returned usage" vs "all-zero, fall back to tokenizer/byte
// estimator" (backlog #1 silent-fail guard).
func (u *usageData) hasAnyTokenCount() bool {
	if u == nil {
		return false
	}
	return u.PromptTokens > 0 || u.CompletionTokens > 0 || u.TotalTokens > 0 ||
		u.InputTokens > 0 || u.OutputTokens > 0 ||
		u.CacheCreationInputTokens > 0 || u.CacheReadInputTokens > 0
}

// apply writes the parsed wire fields into rc using the same semantics as the
// adapter path (openai.go ParseResponse + anthropic.go ParseResponse). Returns
// true if at least one input or output count was applied.
//
// Phase B #90 (2026-05-21):
//   - Cache/reasoning/audio fields go into rc.TokenExtras map via SetTokenExtra
//     (canonical keys: cache_hit_tokens / cache_write_tokens / cache_miss_tokens /
//     reasoning_tokens / audio_input_tokens / audio_output_tokens). Used to write
//     rc.{CacheHit,CacheWrite,CacheMiss,Reasoning,AudioInput,AudioOutput}Tokens
//     int fields (now removed).
//   - InputTokens / OutputTokens / TotalTokens fixed: only overwrite when the
//     new value is > 0, preserving cumulative SSE state when a later chunk
//     omits the field (Go json.Unmarshal decodes missing → 0, which would
//     have clobbered prior totals).
//   - Anthropic input-sum (input + cache_creation + cache_read) only fires
//     when rc.InputTokens is zero or current usage carries fresh InputTokens,
//     so a second SSE chunk with cumulative totals doesn't double-count.
func (u *usageData) apply(rc *model.RequestContext) bool {
	if u == nil || !u.hasAnyTokenCount() {
		return false
	}
	if u.PromptTokens > 0 || u.CompletionTokens > 0 || u.TotalTokens > 0 {
		// OpenAI-shape (or any vendor that fills prompt/completion/total).
		// Guard each assignment so a partial chunk doesn't zero out earlier
		// cumulative counters.
		if u.PromptTokens > 0 {
			rc.InputTokens = u.PromptTokens
		}
		if u.CompletionTokens > 0 {
			rc.OutputTokens = u.CompletionTokens
		}
		if u.TotalTokens > 0 {
			rc.TotalTokens = u.TotalTokens
		}
	} else if u.InputTokens > 0 || u.OutputTokens > 0 ||
		u.CacheCreationInputTokens > 0 || u.CacheReadInputTokens > 0 {
		// Anthropic shape: prompt fields not used; sum fresh + cache_creation
		// + cache_read for InputTokens. Only fires when at least one
		// Anthropic-side field is non-zero — keeps multi-chunk SSE safe
		// (later chunks with no Anthropic fields don't reset to 0).
		totalInput := u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
		if totalInput > 0 {
			rc.InputTokens = totalInput
		}
		if u.OutputTokens > 0 {
			rc.OutputTokens = u.OutputTokens
			rc.TotalTokens = totalInput + u.OutputTokens
		}
	}
	// Pass-through: each vendor's raw wire field name lands in token_extras
	// AS-IS (no normalization to a canonical key). Billing/analytics resolves
	// vendor → tariff dimension on its own. Pre-2026-05-21 behavior collapsed
	// these into 6 canonical keys (cache_hit_tokens / cache_write_tokens /
	// cache_miss_tokens / reasoning_tokens / audio_input_tokens /
	// audio_output_tokens); that mapping was retired because it required
	// gateway-side decisions about vendor equivalence (e.g. "is OpenAI's
	// reasoning_tokens the same dimension as Gemini's thoughtsTokenCount?")
	// which belong in the billing tariff, not the gateway.
	//
	// Naming convention: each key is the literal vendor wire field name. When
	// a field is nested (OpenAI prompt_tokens_details.cached_tokens) we keep
	// the leaf name. Cross-vendor collisions are intentional when semantics
	// align (OpenAI nested cached_tokens + Kimi top-level cached_tokens both
	// mean cache-hit; billing handles either source uniformly).
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		rc.SetTokenExtra("cached_tokens", int64(u.PromptTokensDetails.CachedTokens))
	}
	if u.CacheReadInputTokens > 0 {
		rc.SetTokenExtra("cache_read_input_tokens", int64(u.CacheReadInputTokens))
	}
	if u.PromptCacheHitTokens > 0 {
		rc.SetTokenExtra("prompt_cache_hit_tokens", int64(u.PromptCacheHitTokens))
	}
	if u.CachedTokens > 0 {
		// Kimi/Moonshot top-level cached_tokens. Same key as OpenAI's nested
		// prompt_tokens_details.cached_tokens — same semantic, single key.
		rc.SetTokenExtra("cached_tokens", int64(u.CachedTokens))
	}
	if u.CacheCreationInputTokens > 0 {
		rc.SetTokenExtra("cache_creation_input_tokens", int64(u.CacheCreationInputTokens))
	}
	if u.PromptCacheMissTokens > 0 {
		rc.SetTokenExtra("prompt_cache_miss_tokens", int64(u.PromptCacheMissTokens))
	}
	if u.CompletionTokensDetails != nil && u.CompletionTokensDetails.ReasoningTokens > 0 {
		rc.SetTokenExtra("reasoning_tokens", int64(u.CompletionTokensDetails.ReasoningTokens))
	}
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.AudioTokens > 0 {
		// OpenAI prompt_tokens_details.audio_tokens.
		rc.SetTokenExtra("prompt_audio_tokens", int64(u.PromptTokensDetails.AudioTokens))
	}
	if u.CompletionTokensDetails != nil && u.CompletionTokensDetails.AudioTokens > 0 {
		// OpenAI completion_tokens_details.audio_tokens.
		rc.SetTokenExtra("completion_audio_tokens", int64(u.CompletionTokensDetails.AudioTokens))
	}
	// OpenAI Predicted Outputs (2026-05-22). Parity with sse_parsers.go
	// openAIStreamChunkUsage + adapter ParseResponse.
	if u.CompletionTokensDetails != nil {
		if u.CompletionTokensDetails.AcceptedPredictionTokens > 0 {
			rc.SetTokenExtra("openai_accepted_prediction_tokens", int64(u.CompletionTokensDetails.AcceptedPredictionTokens))
		}
		if u.CompletionTokensDetails.RejectedPredictionTokens > 0 {
			rc.SetTokenExtra("openai_rejected_prediction_tokens", int64(u.CompletionTokensDetails.RejectedPredictionTokens))
		}
	}
	// Anthropic Claude 4+ vendor extras (2026-05-22). Parity with
	// sse_parsers.go pushAnthropicChunkExtras + chat/anthropic.go ParseResponse.
	// Wire keys preserved AS-IS with anthropic_ prefix where the leaf name
	// is generic (ephemeral_5m_input_tokens, web_search_requests etc.).
	if u.CacheCreation != nil {
		if u.CacheCreation.Ephemeral5mInputTokens > 0 {
			rc.SetTokenExtra("anthropic_ephemeral_5m_input_tokens", int64(u.CacheCreation.Ephemeral5mInputTokens))
		}
		if u.CacheCreation.Ephemeral1hInputTokens > 0 {
			rc.SetTokenExtra("anthropic_ephemeral_1h_input_tokens", int64(u.CacheCreation.Ephemeral1hInputTokens))
		}
	}
	if u.ServerToolUse != nil && u.ServerToolUse.WebSearchRequests > 0 {
		rc.SetTokenExtra("anthropic_web_search_requests", int64(u.ServerToolUse.WebSearchRequests))
	}
	if u.ContainerUseInputTokens > 0 {
		rc.SetTokenExtra("anthropic_container_use_input_tokens", int64(u.ContainerUseInputTokens))
	}
	if u.ServiceTier != "" {
		rc.SetVendorExtra("service_tier", u.ServiceTier)
		recordResponseVendorExtraDisposition(rc, "$.usage.service_tier", "usage_vendor_extra_preserve", "service_tier")
	}
	if rc.TotalTokens > 0 && rc.TokenSource == "" &&
		(rc.ProviderUsage == nil || rc.ProviderUsage.IsCompleteAndValid()) {
		rc.TokenSource = "provider"
		rc.MarkProviderFieldSources()
	}
	return true
}

// geminiUsage / geminiCandidate 类型在 formatter_gemini.go 已声明（含
// ThoughtsTokenCount 字段以支持 task #96 thinking token 计入）。这里直接
// 复用同一份定义，避免类型漂移。

// ExtractUsage parses the upstream response body for token usage.
// Design ref: 网关功能.md 六-1 响应 usage 提取
func ExtractUsage(body []byte, rc *model.RequestContext) {
	ExtractUsageWithOptions(body, rc, tokencount.BoundedOptions{})
}

func ExtractUsageWithOptions(body []byte, rc *model.RequestContext, opts tokencount.BoundedOptions) {
	// ADR-0013: image generation bills per produced image, not per token.
	// Branch here BEFORE any token extraction so the OpenAI Images response
	// shape ({"created":...,"data":[...]}) never falls into the token
	// byte/4 estimator below — that would invent fake InputTokens/OutputTokens
	// and double-charge the customer. We count data[] length into
	// rc.TokenExtras["image_count"] and leave the token counters at zero.
	if rc != nil && rc.Capability == model.CapabilityImageGeneration {
		extractImageUsage(body, rc)
		return
	}
	// ADR-0017: video generation is an async job — the create response is
	// {"id":"cgt-..."} with no tokens and no billable unit (billing settles
	// at the succeeded poll via ExtractArkVideoTaskUsage). Branch here for
	// the same reason as images: the body must never fall into the token
	// byte/4 estimator below.
	if rc != nil && rc.Capability == model.CapabilityVideoGeneration {
		extractVideoUsage(body, rc)
		return
	}
	// Anthropic has a presence-sensitive contract: missing input_tokens is
	// not the same fact as input_tokens:0. Route both same-wire and adapter
	// flows through the shared providerusage decoder before the legacy union
	// struct can collapse that distinction into Go zero values.
	if isAnthropicUsageProtocol(rc) {
		extractAnthropicUsageWithOptions(body, rc, opts)
		return
	}
	// OpenAI-compatible non-stream responses need the same presence-aware
	// provider fact on both the adapter-transform and raw fast paths. Decode it
	// before the legacy union struct below can collapse omitted counters and
	// explicit zero into the same Go value.
	if protocol, ok := openAICompatibleUsageProtocol(rc); ok {
		if snapshot := providerusage.DecodeOpenAIResponse(body, protocol, model.UsageEvidenceSourceProviderResponse); snapshot != nil {
			rc.ProviderUsage = snapshot.Clone()
		}
	}

	var resp usageResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return
	}
	applyTopLevelVendorExtras(rc, resp)

	// Extract finish_reason regardless of whether usage is present.
	// Also preserve the raw provider terminology in rc.NativeFinishReason
	// before applying any cross-provider normalization, so the diagnostic
	// header X-Gateway-Native-Finish-Reason can surface it without losing
	// information.
	if len(resp.Choices) > 0 && resp.Choices[0].FinishReason != "" {
		rc.FinishReason = resp.Choices[0].FinishReason
		if rc.NativeFinishReason == "" {
			rc.NativeFinishReason = resp.Choices[0].FinishReason
		}
		recordResponseFieldDisposition(rc, "$.choices[0].finish_reason", model.FieldActionExtracted, "finish_reason_extraction")
	}
	if resp.StopReason != "" && rc.FinishReason == "" {
		if rc.NativeFinishReason == "" {
			rc.NativeFinishReason = resp.StopReason
		}
		switch resp.StopReason {
		case "end_turn":
			rc.FinishReason = "stop"
		case "max_tokens":
			rc.FinishReason = "length"
		case "tool_use":
			rc.FinishReason = "tool_calls"
		default:
			rc.FinishReason = resp.StopReason
		}
		recordResponseFieldDisposition(rc, "$.stop_reason", model.FieldActionNormalized, "finish_reason_normalize")
	}
	// Gemini 用 candidates[].finishReason，值是 STOP / MAX_TOKENS / SAFETY 等
	if rc.FinishReason == "" && len(resp.Candidates) > 0 && resp.Candidates[0].FinishReason != "" {
		if rc.NativeFinishReason == "" {
			rc.NativeFinishReason = resp.Candidates[0].FinishReason
		}
		switch resp.Candidates[0].FinishReason {
		case "STOP":
			rc.FinishReason = "stop"
		case "MAX_TOKENS":
			rc.FinishReason = "length"
		case "SAFETY", "RECITATION":
			rc.FinishReason = "content_filter"
		default:
			rc.FinishReason = resp.Candidates[0].FinishReason
		}
		recordResponseFieldDisposition(rc, "$.candidates[0].finishReason", model.FieldActionNormalized, "finish_reason_normalize")
	}

	// Extract token usage — 优先 OpenAI/Anthropic usage 字段，其次 Gemini usageMetadata
	//
	// 仅当 usage 字段存在 **且** 至少一个 token 计数 > 0 时才采信 provider；上游
	// 历史路径仅在 usage 中存在任一非零 token 时才采信 provider，以避免把
	// 缺少 presence 证据的 Go 零值当成权威 NO_CHARGE。OpenAI-compatible 路径现在
	// 额外使用 ProviderUsageSnapshot：只有 provider 在 wire 上明确返回完整的
	// input/output 零值才会被采信；真正缺少 usage/presence 仍落到下面的
	// tokenizer/byte fallback（backlog #1）。
	//
	// BUG-11 (2026-05-21): apply() handles cache/reasoning breakdown fields
	// (cached_tokens / reasoning_tokens / cache_read_input_tokens /
	// cache_creation_input_tokens / prompt_cache_hit/miss_tokens) so the
	// fast path / passthrough emits the same UsageEvent shape as the adapter
	// path (responder.go applyUsageToRequestContext).
	usageApplied := resp.Usage.apply(rc)
	if applyCompleteOpenAIProviderUsage(rc) {
		usageApplied = true
	}
	if usageApplied {
		recordResponseFieldDisposition(rc, "$.usage", model.FieldActionExtracted, "usage_extraction")
		// P1 (2026-05-22) forward-compat: capture any unknown key in the
		// raw usage block under its vendor-original name. Lets new vendor
		// fields land in TokenExtras / VendorExtras without gateway code
		// changes.
		applyUnknownUsageKeys(rc, extractRawUsageMap(body), knownUsageKeys)
		// new-api applyUsagePostProcessing: Moonshot/DeepSeek/Zhipu/llama.cpp
		// cache aliases → cached_tokens for Billing firstPositiveInt.
		applyVendorCacheUsageAliases(rc, body)
		return
	}
	// task #96: Gemini 用 usageMetadata，字段名驼峰；2.5+ thinking 启用时
	// 多一项 thoughtsTokenCount。totalTokenCount 已含 thoughts；candidatesTokenCount
	// 不含。为对齐 OpenAI Reasoning 模型计费口径（completion 含 thinking），把
	// thoughts 加到 OutputTokens，同时单独记录到 ReasoningTokens 用于审计。
	// 同 OpenAI 路径：仅在 usageMetadata 有任一 > 0 时采信，否则落 fallback。
	if resp.UsageMetadata != nil &&
		(resp.UsageMetadata.PromptTokenCount > 0 || resp.UsageMetadata.CandidatesTokenCount > 0 || resp.UsageMetadata.TotalTokenCount > 0 || resp.UsageMetadata.ToolUsePromptTokenCount > 0) {
		applyGeminiUsageMetadata(rc, resp.UsageMetadata, resp.ModelVersion, body)
		recordResponseFieldDisposition(rc, "$.usageMetadata", model.FieldActionExtracted, "usage_extraction")
		return
	}

	// Provider 都没返 usage block —— 回退到 tokenizer 估算。passthrough 路径里
	// stdResp 不可用，但 body 还是 OpenAI shape，可以本地反序列化出 choice 文本
	// 喂给 tokenizer。无文本可拿时再退到 byte/4。
	stdResp := parseOpenAIShapeForFallback(body)
	ApplyTokenizerFallbackWithOptions(context.Background(), rc, rc.Std, stdResp, body, opts)
	recordResponseFieldDisposition(rc, "$.usage", model.FieldActionSynthesized, "usage_fallback")
}

func isAnthropicUsageProtocol(rc *model.RequestContext) bool {
	if rc == nil {
		return false
	}
	return rc.ExecutedOutboundProtocol == bindingspec.OutboundAnthropic ||
		(rc.ExecutedOutboundProtocol == "" && rc.UpstreamProtocol == bindingspec.OutboundAnthropic)
}

func openAICompatibleUsageProtocol(rc *model.RequestContext) (string, bool) {
	if rc == nil {
		return "", false
	}
	protocol := rc.ExecutedOutboundProtocol
	if protocol == "" {
		protocol = rc.UpstreamProtocol
	}
	// Evidence describes the wire contract, not the vendor-named routing alias.
	// Normalizing here keeps same-wire fast/passthrough evidence identical to
	// the OpenAI adapter path for glm/doubao/azure compatible protocols.
	wireProfile := bindingspec.WireProfileForProtocol(protocol)
	return wireProfile, wireProfile == bindingspec.OutboundOpenAI
}

// applyCompleteOpenAIProviderUsage makes the independently validated snapshot
// authoritative for the final metering projection. In particular, an
// explicitly reported 0/0 result is a provider NO_CHARGE fact and must not
// fall through to tokenizer estimation merely because StandardUsage uses ints.
func applyCompleteOpenAIProviderUsage(rc *model.RequestContext) bool {
	if rc == nil || rc.ProviderUsage == nil || !rc.ProviderUsage.IsCompleteAndValid() ||
		bindingspec.WireProfileForProtocol(rc.ProviderUsage.OutboundProtocol) != bindingspec.OutboundOpenAI {
		return false
	}
	rc.InputTokens = rc.ProviderUsage.InputTokens
	rc.OutputTokens = rc.ProviderUsage.OutputTokens
	rc.TotalTokens = rc.ProviderUsage.TotalTokens
	rc.TokenSource = "provider"
	rc.MarkProviderFieldSources()
	return true
}

func extractAnthropicUsageWithOptions(body []byte, rc *model.RequestContext, opts tokencount.BoundedOptions) {
	var envelope struct {
		StopReason string          `json:"stop_reason"`
		Usage      json.RawMessage `json:"usage"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		rc.ProviderUsage = providerusage.DecodeAnthropicResponse(body, model.UsageEvidenceSourceProviderResponse)
		ApplyTokenizerFallbackWithOptions(context.Background(), rc, rc.Std, nil, body, opts)
		return
	}
	if envelope.StopReason != "" {
		if rc.NativeFinishReason == "" {
			rc.NativeFinishReason = envelope.StopReason
		}
		switch envelope.StopReason {
		case "end_turn":
			rc.FinishReason = "stop"
		case "max_tokens":
			rc.FinishReason = "length"
		case "tool_use":
			rc.FinishReason = "tool_calls"
		default:
			rc.FinishReason = envelope.StopReason
		}
		recordResponseFieldDisposition(rc, "$.stop_reason", model.FieldActionNormalized, "finish_reason_normalize")
	}

	snapshot := providerusage.DecodeAnthropicResponse(body, model.UsageEvidenceSourceProviderResponse)
	if snapshot != nil {
		rc.ProviderUsage = snapshot.Clone()
	}
	applyAnthropicFastPathExtras(envelope.Usage, rc)
	if snapshot != nil && snapshot.InvalidReason == "" &&
		(snapshot.InputTokensReported || snapshot.OutputTokensReported ||
			snapshot.CacheReadInputTokensReported || snapshot.CacheCreationInputTokensReported) {
		rc.InputTokens = snapshot.PromptTokens
		rc.OutputTokens = snapshot.OutputTokens
		rc.TotalTokens = snapshot.TotalTokens
		if snapshot.ProviderUsageComplete {
			rc.TokenSource = "provider"
			rc.MarkProviderFieldSources()
		}
		recordResponseFieldDisposition(rc, "$.usage", model.FieldActionExtracted, "usage_extraction")
		applyUnknownUsageKeys(rc, extractRawUsageMap(body), knownUsageKeys)
		return
	}

	stdResp := &model.StandardResponse{}
	for _, block := range envelope.Content {
		if block.Type == "text" && block.Text != "" {
			encodedText, _ := json.Marshal(block.Text)
			stdResp.Choices = append(stdResp.Choices, model.StandardChoice{Message: model.StandardMessage{Content: encodedText}})
		}
	}
	ApplyTokenizerFallbackWithOptions(context.Background(), rc, rc.Std, stdResp, body, opts)
	recordResponseFieldDisposition(rc, "$.usage", model.FieldActionSynthesized, "usage_fallback")
}

func applyAnthropicFastPathExtras(raw json.RawMessage, rc *model.RequestContext) {
	if len(raw) == 0 || rc == nil {
		return
	}
	var extras struct {
		CacheCreation *struct {
			Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
			Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
		} `json:"cache_creation"`
		ServerToolUse *struct {
			WebSearchRequests int `json:"web_search_requests"`
		} `json:"server_tool_use"`
		ContainerUseInputTokens int    `json:"container_use_input_tokens"`
		ServiceTier             string `json:"service_tier"`
	}
	if err := json.Unmarshal(raw, &extras); err == nil {
		if extras.CacheCreation != nil {
			rc.SetTokenExtra("anthropic_ephemeral_5m_input_tokens", int64(extras.CacheCreation.Ephemeral5mInputTokens))
			rc.SetTokenExtra("anthropic_ephemeral_1h_input_tokens", int64(extras.CacheCreation.Ephemeral1hInputTokens))
		}
		if extras.ServerToolUse != nil {
			rc.SetTokenExtra("anthropic_web_search_requests", int64(extras.ServerToolUse.WebSearchRequests))
		}
		rc.SetTokenExtra("anthropic_container_use_input_tokens", int64(extras.ContainerUseInputTokens))
		rc.SetVendorExtra("service_tier", extras.ServiceTier)
	}
	if rc.ProviderUsage != nil {
		rc.SetTokenExtra("cache_read_input_tokens", int64(rc.ProviderUsage.CacheReadInputTokens))
		rc.SetTokenExtra("cache_creation_input_tokens", int64(rc.ProviderUsage.CacheCreationInputTokens))
	}
}

// extractImageUsage implements ADR-0013 per-image billing for the
// image_generation capability. OpenAI Images responses look like
// {"created":...,"data":[{"b64_json":"..."}|{"url":"..."}],"usage":{...}}.
// The billable unit is the number of images produced = len(data). The count
// lands in rc.TokenExtras["image_count"] (UsageEvent schema unchanged), while
// requested/effective image dimensions land in VendorExtras. TokenSource is
// set to "image_count" so the consumer knows this event is metered by image
// count, not tokens.
//
// Deliberately leaves InputTokens/OutputTokens/TotalTokens at zero: image
// events must not be byte/4-estimated as tokens, and the count must not be
// mistaken for a token total. On an unparseable / data-less body we fall back
// to 1 image (a 2xx image response produced at least one image; under-charging
// to 0 would be a free ride).
func extractImageUsage(body []byte, rc *model.RequestContext) {
	if rc == nil {
		return
	}
	n := 1
	effectiveSize := ""
	var resp struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err == nil && len(resp.Data) > 0 {
		n = len(resp.Data)
		for _, rawImage := range resp.Data {
			var image struct {
				Size string `json:"size"`
			}
			if err := json.Unmarshal(rawImage, &image); err == nil && image.Size != "" {
				effectiveSize = image.Size
				break
			}
		}
	}
	rc.SetTokenExtra("image_count", int64(n))
	rc.SetVendorExtra("requested_size", rc.RequestedImageSize)
	rc.SetVendorExtra("requested_quality", rc.RequestedImageQuality)
	rc.SetVendorExtra("effective_size", effectiveSize)
	rc.TokenSource = "image_count"
	recordResponseFieldDisposition(rc, "$.data", model.FieldActionExtracted, "image_count_extraction")
}

// parseOpenAIShapeForFallback decodes just enough of an OpenAI-shape response
// body to feed the tokenizer fallback. Returns nil on parse failure so the
// caller drops into byte/4. Best-effort, never errors.
func parseOpenAIShapeForFallback(body []byte) *model.StandardResponse {
	if len(body) == 0 {
		return nil
	}
	var r model.StandardResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return nil
	}
	return &r
}

// ApplyByteEstimateFallback estimates token counts from raw byte size when no
// upstream usage data is available (or all-zero, which we treat as missing).
// Used by both the passthrough path (ExtractUsage) and the adapter path
// (responder.go applyUsageToRequestContext) to ensure backlog #1's silent-fail
// regression cannot reappear via either route.
//
// Same guard as before: if a previous code path (SSE fallback, etc.) already
// populated rc.TotalTokens, we leave it alone.
func ApplyByteEstimateFallback(rc *model.RequestContext, body []byte) {
	if rc == nil {
		return
	}
	if rc.TotalTokens > 0 {
		return
	}
	// output tokens: prefer ResponseSizeBytes (set by responder.go); fall back
	// to raw body length as a last resort.
	outBytes := rc.ResponseSizeBytes
	if outBytes == 0 {
		outBytes = len(body)
	}
	rc.OutputTokens = outBytes / 4
	if rc.OutputTokens < 1 {
		rc.OutputTokens = 1
	}
	// input tokens: request body size is set by ingress/server.go.
	rc.InputTokens = rc.BodySize / 4
	if rc.InputTokens < 1 {
		rc.InputTokens = 1
	}
	rc.TotalTokens = rc.InputTokens + rc.OutputTokens
	rc.TokenSource = "estimated"
	if rc.InputTokenSource == "" {
		rc.InputTokenSource = "estimated"
	}
	if rc.OutputTokenSource == "" {
		rc.OutputTokenSource = "estimated"
	}
}

// ApplyTokenizerFallback estimates prompt + completion tokens with the
// family-weighted local estimator (text in hand) or byte/4 (raw bytes only).
// Name retained for call-site compatibility; tiktoken was removed because
// OpenAI BPE tables do not support Chinese / non-OpenAI model families.
//
// Falls through to ApplyByteEstimateFallback if no usable text is available
// (e.g. binary embeddings request) — the invariant is "rc.TotalTokens must be
// > 0 after this call so the consumer does not silent-skip deduction".
//
// TokenSource is always "estimated". Field-level sources are finer: text
// counted from complete request/response bodies is estimated_local; raw
// byte-size floors are estimated.
func ApplyTokenizerFallback(rc *model.RequestContext, std *model.StandardRequest, stdResp *model.StandardResponse, body []byte) {
	ApplyTokenizerFallbackWithOptions(context.Background(), rc, std, stdResp, body, tokencount.BoundedOptions{})
}

func ApplyTokenizerFallbackWithOptions(ctx context.Context, rc *model.RequestContext, std *model.StandardRequest, stdResp *model.StandardResponse, body []byte, opts tokencount.BoundedOptions) {
	if rc == nil {
		return
	}
	if rc.TotalTokens > 0 {
		return
	}

	estModel := rc.Model
	if estModel == "" && std != nil {
		estModel = std.Model
	}

	inText := concatRequestText(std)
	outText := concatResponseText(stdResp)
	images := tokencount.RequestImageTokens(estModel, std)
	// Vision: never use BodySize as the text-side fallback — the body is
	// mostly base64 and would stack on top of RequestImageTokens.
	inFallbackBytes := rc.BodySize
	if images > 0 {
		inFallbackBytes = 0
	}

	inTokens, inSource := estimateFallbackTextTokens(ctx, estModel, inText, inFallbackBytes, opts)
	outBytes := rc.ResponseSizeBytes
	if outBytes == 0 {
		outBytes = len(body)
	}
	outTokens, outSource := estimateFallbackTextTokens(ctx, estModel, outText, outBytes, opts)

	// Structural overhead (new-api token_counter.go port, 2026-10-15):
	// request-side ChatML framing + per-image pricing; response-side 7 tokens
	// per tool call (arguments text is inside outText already, this is the
	// per-call framing the text estimate cannot see).
	if inTokens > 0 || images > 0 {
		inTokens += tokencount.StructureOverload(estModel, std)
		inTokens += images
		if inSource == "" {
			inSource = "estimated_local"
		}
	}
	outToolCalls := countResponseToolCalls(stdResp)
	if outTokens > 0 {
		outTokens += tokencount.ToolCallOverhead(outToolCalls)
	} else if outToolCalls > 0 {
		outTokens = tokencount.ToolCallOverhead(outToolCalls)
		outSource = "estimated"
	}

	if inTokens == 0 && outTokens == 0 {
		ApplyByteEstimateFallback(rc, body)
		return
	}
	if inTokens == 0 && images == 0 {
		inTokens = tokencount.ByteEstimate(rc.BodySize)
		inSource = "estimated"
	}
	if outTokens == 0 {
		outTokens = tokencount.ByteEstimate(outBytes)
		outSource = "estimated"
	}
	// A provider-reported prompt must not be overwritten by the local
	// count — that is the non-stream half of the 连坐. Only fill missing
	// sides.
	if rc.InputTokens > 0 {
		inTokens = rc.InputTokens
		if rc.InputTokenSource != "" {
			inSource = rc.InputTokenSource
		} else {
			inSource = "provider"
		}
	}
	rc.InputTokens = inTokens
	rc.OutputTokens = outTokens
	rc.TotalTokens = inTokens + outTokens
	rc.TokenSource = "estimated"
	rc.InputTokenSource = inSource
	rc.OutputTokenSource = outSource
}

// estimateFallbackTextTokens counts exact text with the family-weighted
// estimator (estimated_local), bounded to opts.MaxBytes of sampling with a
// full-body byte/4 floor so huge payloads stay conservative; a raw byte-size
// floor is plain estimated.
func estimateFallbackTextTokens(ctx context.Context, estModel, text string, fallbackBytes int, opts tokencount.BoundedOptions) (int, string) {
	if text != "" {
		res := tokencount.Shared().CountTextBounded(ctx, estModel, text, opts.MaxBytes, opts.ChunkBytes)
		if res.Err != nil {
			// ctx cancelled mid-estimate: byte/4 floor only, not local-exact.
			return tokencount.ConservativeEstimate(res), "estimated"
		}
		return tokencount.ConservativeEstimate(res), "estimated_local"
	}
	if fallbackBytes > 0 {
		return tokencount.ByteEstimate(fallbackBytes), "estimated"
	}
	return 0, ""
}

// concatRequestText flattens tokenizable request text plus tool schemas into
// one string for fallback estimation. Tool definitions are prompt material for
// upstream chat models and can dominate token cost on agentic requests.
func concatRequestText(std *model.StandardRequest) string {
	return tokencount.StandardRequestText(std)
}

// countResponseToolCalls counts tool calls on a non-stream response for the
// per-call output framing overhead.
func countResponseToolCalls(stdResp *model.StandardResponse) int {
	if stdResp == nil {
		return 0
	}
	n := 0
	for _, ch := range stdResp.Choices {
		n += len(ch.Message.ToolCalls)
	}
	return n
}

// concatResponseText flattens a StandardResponse's choice messages into a
// single text string for tokenization. Same handling as concatRequestText for
// string vs structured content shapes.
func concatResponseText(stdResp *model.StandardResponse) string {
	if stdResp == nil || len(stdResp.Choices) == 0 {
		return ""
	}
	var b strings.Builder
	for _, ch := range stdResp.Choices {
		b.WriteString(tokencount.StandardMessageContentText(ch.Message.Content))
	}
	return b.String()
}

func applyTopLevelVendorExtras(rc *model.RequestContext, resp usageResponse) {
	if rc == nil {
		return
	}
	if resp.ServiceTier != "" {
		rc.SetVendorExtra("service_tier", resp.ServiceTier)
		recordResponseVendorExtraDisposition(rc, "$.service_tier", "top_level_vendor_extra_preserve", "service_tier")
	}
	if resp.SystemFingerprint != "" {
		rc.SetVendorExtra("system_fingerprint", resp.SystemFingerprint)
		recordResponseVendorExtraDisposition(rc, "$.system_fingerprint", "top_level_vendor_extra_preserve", "system_fingerprint")
	}
}

// ExtractUsageFromSSELine extracts usage from a single SSE data line.
// In streaming, usage appears in the last chunk before [DONE].
//
// 三种形态都支持：
//   - OpenAI 风格："data: {...,\"usage\":{prompt_tokens,...}}"（stream_options.include_usage 启用）
//   - Anthropic 风格 message_delta event：".usage" 嵌在 message_delta 里
//   - Gemini streamGenerateContent：".usageMetadata" 在最后一个 chunk
func ExtractUsageFromSSELine(line []byte, rc *model.RequestContext) {
	// SSE line format: data: {"choices":[...],"usage":{...}}
	if len(line) < 6 {
		return
	}
	// Strip "data: " prefix
	jsonData := line
	if len(line) > 6 && string(line[:6]) == "data: " {
		jsonData = line[6:]
	}

	var resp usageResponse
	if err := json.Unmarshal(jsonData, &resp); err != nil {
		return
	}
	// BUG-11 (2026-05-21): mirror ExtractUsage's apply() so SSE final chunks
	// also surface the cache/reasoning breakdown for UsageEvent.
	if resp.Usage.apply(rc) {
		recordResponseFieldDisposition(rc, "$.usage", model.FieldActionExtracted, "usage_extraction_sse")
		// P1 (2026-05-22) forward-compat: unknown keys in SSE final chunk
		// usage block — same vendor-original passthrough as non-stream.
		applyUnknownUsageKeys(rc, extractRawUsageMap(jsonData), knownUsageKeys)
		applyVendorCacheUsageAliases(rc, jsonData)
		return
	}
	if resp.UsageMetadata != nil {
		applyGeminiUsageMetadata(rc, resp.UsageMetadata, resp.ModelVersion, jsonData)
		if resp.UsageMetadata.PromptTokenCount > 0 || resp.UsageMetadata.CandidatesTokenCount > 0 || resp.UsageMetadata.TotalTokenCount > 0 || resp.UsageMetadata.ToolUsePromptTokenCount > 0 {
			recordResponseFieldDisposition(rc, "$.usageMetadata", model.FieldActionExtracted, "usage_extraction_sse")
		}
	}
}

func recordResponseFieldDisposition(rc *model.RequestContext, fieldPath, action, reason string) {
	if rc == nil {
		return
	}
	rc.RecordFieldDisposition(model.FieldDisposition{
		Direction:    model.FieldDirectionResponse,
		FieldPath:    fieldPath,
		Action:       action,
		Reason:       reason,
		SourceStage:  "upstream_response",
		TargetStage:  "request_context",
		ProtocolFrom: rc.EndpointApiType,
		ProtocolTo:   rc.InboundProtocol,
		ProviderID:   rc.ProviderID,
		RawBodyKind:  "upstream_response",
	})
}

func recordResponseVendorExtraDisposition(rc *model.RequestContext, fieldPath, reason string, internalKey ...string) {
	if rc == nil {
		return
	}
	param := ""
	if len(internalKey) > 0 {
		param = strings.TrimSpace(internalKey[0])
	}
	for i := range rc.FieldDispositions {
		d := rc.FieldDispositions[i]
		if d.Direction == model.FieldDirectionResponse &&
			d.FieldPath == fieldPath &&
			d.Action == model.FieldActionPreserved &&
			d.Reason == reason {
			return
		}
	}
	rc.RecordFieldDisposition(model.FieldDisposition{
		Direction:    model.FieldDirectionResponse,
		FieldPath:    fieldPath,
		Action:       model.FieldActionPreserved,
		Reason:       reason,
		SourceStage:  "upstream_response",
		TargetStage:  "request_context",
		ProtocolFrom: rc.EndpointApiType,
		ProtocolTo:   rc.InboundProtocol,
		ProviderID:   rc.ProviderID,
		Feature:      "vendor_extra",
		Param:        param,
		RawBodyKind:  "upstream_response",
	})
}

func recordResponseUnknownUsageDisposition(rc *model.RequestContext, fieldPath, action, reason, internalKey string) {
	if rc == nil {
		return
	}
	for i := range rc.FieldDispositions {
		d := rc.FieldDispositions[i]
		if d.Direction == model.FieldDirectionResponse &&
			d.FieldPath == fieldPath &&
			d.Action == action &&
			d.Reason == reason {
			return
		}
	}
	rc.RecordFieldDisposition(model.FieldDisposition{
		Direction:    model.FieldDirectionResponse,
		FieldPath:    fieldPath,
		Action:       action,
		Reason:       reason,
		SourceStage:  "upstream_response",
		TargetStage:  "request_context",
		ProtocolFrom: rc.EndpointApiType,
		ProtocolTo:   rc.InboundProtocol,
		ProviderID:   rc.ProviderID,
		Feature:      "usage_vendor_extra",
		Param:        internalKey,
		RawBodyKind:  "upstream_response",
	})
}

// applyGeminiUsageMetadata writes Gemini usageMetadata onto rc using new-api
// settlement math (tool-use prompt folded into InputTokens; thoughts folded
// into OutputTokens) so prompt+completion equals provider totalTokenCount.
func applyGeminiUsageMetadata(rc *model.RequestContext, um *geminiUsage, modelVersion string, body []byte) {
	if rc == nil || um == nil {
		return
	}
	input, output := providerusage.NormalizeGeminiTokenCounts(
		um.PromptTokenCount,
		um.ToolUsePromptTokenCount,
		um.CandidatesTokenCount,
		um.ThoughtsTokenCount,
	)
	// Phase B #90: only overwrite when the normalized side is non-zero so a
	// partial chunk cannot wipe an earlier cumulative snapshot.
	if input > 0 {
		rc.InputTokens = input
	}
	if output > 0 {
		rc.OutputTokens = output
	}
	if um.ThoughtsTokenCount > 0 {
		rc.SetTokenExtra("thoughtsTokenCount", int64(um.ThoughtsTokenCount))
	}
	if um.TotalTokenCount > 0 {
		rc.TotalTokens = um.TotalTokenCount
	} else if rc.TotalTokens == 0 && rc.InputTokens+rc.OutputTokens > 0 {
		rc.TotalTokens = rc.InputTokens + rc.OutputTokens
	}
	if um.CachedContentTokenCount > 0 {
		rc.SetTokenExtra("cachedContentTokenCount", int64(um.CachedContentTokenCount))
	}
	applyGeminiVendorExtras(rc, um, modelVersion)
	applyUnknownUsageKeys(rc, extractRawUsageMetadataMap(body), knownGeminiUsageMetadataKeys, "$.usageMetadata")
	if rc.TotalTokens > 0 && rc.TokenSource == "" {
		rc.TokenSource = "provider"
		rc.MarkProviderFieldSources()
	}
}

// applyGeminiVendorExtras flattens Gemini's modality detail arrays into
// rc.TokenExtras with vendor-prefixed keys (gemini_modality_<modality>_tokens)
// and pushes toolUsePromptTokenCount + modelVersion. Empty / zero values
// don't pollute the maps. P0 #86 (2026-05-21).
func applyGeminiVendorExtras(rc *model.RequestContext, um *geminiUsage, modelVersion string) {
	if rc == nil || um == nil {
		return
	}
	ensureMaps := func() {
		if rc.TokenExtras == nil {
			rc.TokenExtras = make(map[string]int64, 8)
		}
	}
	for _, d := range um.PromptTokensDetails {
		if d.TokenCount == 0 {
			continue
		}
		modality := strings.ToLower(strings.TrimSpace(d.Modality))
		if modality == "" {
			continue
		}
		ensureMaps()
		key := "gemini_modality_" + modality + "_tokens"
		rc.TokenExtras[key] = int64(d.TokenCount)
		recordResponseVendorExtraDisposition(rc, "$.usageMetadata.promptTokensDetails[].tokenCount", "usage_vendor_extra_preserve", key)
	}
	for _, d := range um.CandidatesTokensDetails {
		if d.TokenCount == 0 {
			continue
		}
		modality := strings.ToLower(strings.TrimSpace(d.Modality))
		if modality == "" {
			continue
		}
		ensureMaps()
		key := "gemini_candidate_modality_" + modality + "_tokens"
		rc.TokenExtras[key] = int64(d.TokenCount)
		recordResponseVendorExtraDisposition(rc, "$.usageMetadata.candidatesTokensDetails[].tokenCount", "usage_vendor_extra_preserve", key)
	}
	if um.ToolUsePromptTokenCount > 0 {
		ensureMaps()
		// Wire camelCase + legacy snake key — Billing / audit may look up either.
		rc.TokenExtras["toolUsePromptTokenCount"] = int64(um.ToolUsePromptTokenCount)
		key := "gemini_tool_use_prompt_token_count"
		rc.TokenExtras[key] = int64(um.ToolUsePromptTokenCount)
		recordResponseVendorExtraDisposition(rc, "$.usageMetadata.toolUsePromptTokenCount", "usage_vendor_extra_preserve", key)
	}
	if modelVersion != "" {
		if rc.VendorExtras == nil {
			rc.VendorExtras = make(map[string]string, 2)
		}
		rc.VendorExtras["model_version"] = modelVersion
		recordResponseVendorExtraDisposition(rc, "$.modelVersion", "usage_vendor_extra_preserve", "model_version")
	}
}
