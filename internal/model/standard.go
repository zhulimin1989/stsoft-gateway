package model

import "encoding/json"

const (
	ResponseContractChatCompletions = "chat_completions"
	ResponseContractResponses       = "responses"
	ResponseContractAnthropic       = "anthropic_messages"
	ResponseContractGemini          = "gemini_generate"
	ResponseContractEmbeddings      = "embeddings"
	ResponseContractRerank          = "rerank"
	ResponseContractImageGeneration = "image_generation"
	ResponseContractVideoTask       = "video_task"
	ResponseContractCountTokens     = "count_tokens"
)

// StreamEndReason classifies WHY a streamed (SSE) response ended.
// Set on RequestContext by upstream/sse_transport.go at every termination
// point so downstream observability / disclosure layers can answer "did
// the stream finish naturally, did the upstream error out, or did the
// client walk away?" without ambiguity.
//
// Earlier code conflated `DisconnectStage` (WHERE the disconnect happened
// — before-upstream / stream-start / stream-mid) with WHY the stream
// ended. Keep both: DisconnectStage continues to label the disconnect
// position for metering analytics; StreamEndReason labels the cause.
//
//	normal_end        — upstream emitted [DONE] (or equivalent terminal
//	                    signal) and the body finished cleanly. The default
//	                    success path.
//	provider_error    — upstream HTTP error or mid-stream parse failure
//	                    (sse_read_error). Streamed body is incomplete or
//	                    malformed.
//	transform_error   — gateway's response transform layer failed (cross-
//	                    protocol conversion errored, contract mismatch
//	                    surfaced post-transport). Currently emitted by
//	                    response/responder.go on 502 transform fallbacks.
//	client_disconnect — write to the client failed (slow reader / TCP
//	                    reset) or ctx was cancelled mid-stream.
//	usage_fallback    — annotation that overlays on any primary reason:
//	                    the stream ended without provider-emitted usage,
//	                    so token counts were estimated. Set in addition
//	                    to the primary reason. Look at TokenSource for
//	                    the corollary field.
const (
	StreamEndNormal           = "normal_end"
	StreamEndProviderError    = "provider_error"
	StreamEndTransformError   = "transform_error"
	StreamEndClientDisconnect = "client_disconnect"
	StreamEndUsageFallback    = "usage_fallback"
	// StreamEndTruncated — upstream closed the SSE connection cleanly
	// (io.EOF, no read error) WITHOUT first emitting its protocol-level
	// end-of-stream marker (OpenAI [DONE] / Anthropic message_stop /
	// Gemini finishReason / Cohere message-end / OpenAI Responses
	// response.completed). Distinct from StreamEndProviderError (which
	// covers explicit network/read errors) and StreamEndNormal (which
	// requires a terminal frame). M-7 C2 (2026-05-23). Detection lives
	// in ChatAdapter.IsTerminalFrame; classification feeds
	// rc.DisconnectStage="stream_mid" and ClassifyError →
	// ErrClassStreamMidAbort (CB no-op, no fallback retry).
	StreamEndTruncated = "truncated"
	// StreamEndFirstTokenTimeout — the upstream answered at the HTTP layer
	// (headers received, typically 200) but did not emit the first SSE frame
	// within FirstTokenTimeoutMs. Distinct from StreamEndProviderError (an
	// explicit read/network error) and from a connect failure (no HTTP
	// response at all): it marks "responded then stalled", which the
	// upstream_response terminal RawBodyEvent (frame_count=0) records so the
	// trail can tell the two apart. 8.2 (2026-06-03).
	StreamEndFirstTokenTimeout = "first_token_timeout"
	// StreamEndIdleTimeout — after the first business SSE frame, no further
	// business frames arrived within StreamIdleTimeoutMs. Distinct from
	// first_token_timeout (pre-first-byte) and from hard stream_timeout.
	StreamEndIdleTimeout = "idle_timeout"
	// StreamEndHardTimeout — the streaming hard fuse (StreamTimeoutMs) fired
	// while the attempt was still open. May be followed by a short-tail usage
	// drain before the upstream connection is cancelled.
	StreamEndHardTimeout = "stream_timeout"
	// StreamEndParkedAfterFinish — finish_reason/stop already observed, but the
	// upstream kept the connection open (heartbeats / silence) instead of
	// sending trailing usage + [DONE]. Mirrors Bifrost's post-finish parked
	// stream handling: treat as a clean end for the client, then estimate or
	// short-tail-drain for metering. See maximhq/bifrost#7108 / wait_for_usage.
	StreamEndParkedAfterFinish = "parked_after_finish"
	// StreamEndServerShutdown — inbound request ctx was cancelled because
	// this process is draining (SIGTERM / http.Server.Shutdown), not because
	// the client hung up. Distinct from StreamEndClientDisconnect so
	// publish-window cancels do not pollute client-gone metrics.
	StreamEndServerShutdown = "server_shutdown"
)

// UsageSemantic labels the outbound protocol family on UsageEvent.
// Token authority stays on TokenSource (provider vs estimated).
const (
	UsageSemanticOpenAIChat      = "openai_chat"
	UsageSemanticOpenAIResponses = "openai_responses"
	UsageSemanticAnthropic       = "anthropic"
	UsageSemanticGemini          = "gemini"
	UsageSemanticCohere          = "cohere_v2"
	UsageSemanticArk             = "ark"
)

// SettlementReason explains the customer-settlement path taken for one request.
const (
	SettlementReasonFinalUsagePresent         = "final_usage_present"
	SettlementReasonClientGoneAfterChunks     = "client_gone_after_chunks"
	SettlementReasonServerShutdownAfterChunks = "server_shutdown_after_chunks"
	SettlementReasonUpstreamEOFMissingUsage   = "upstream_eof_missing_usage"
	SettlementReasonStreamEndedEstimated      = "stream_ended_estimated"
	SettlementReasonNoChunksNoUsage           = "no_chunks_no_usage"
	// SettlementReasonNonstreamFullBodyEstimated marks a non-streaming 200
	// whose complete body is in hand but upstream omitted usage: the local
	// estimate rests on the full request/response text (estimated_local),
	// materially more trustworthy than a stream-interrupted estimate. Billing
	// may settle it under a separate policy from stream-mid estimates.
	SettlementReasonNonstreamFullBodyEstimated = "nonstream_full_body_estimated"
)

// ResponsesMode disambiguates the two meanings of "we support /v1/responses"
// — the inbound endpoint accepting OpenAI Responses-API shaped requests
// does NOT imply byte-for-byte passthrough to an upstream Responses
// endpoint. The modes are mutually exclusive per attempt, driven by
// plan.ResponsesMode which is in turn derived from the resolved outbound
// binding/protocol facts.
//
//   - ResponsesModeCompatible — stateless Responses wire shape on top of
//     a non-Responses upstream without a named Responses bridge. The gateway
//     accepts an OpenAI Responses-shaped request, internally adapts it into
//     the unified StandardRequest, dispatches via the Chat-Completions /
//     Anthropic / Gemini code path, then formats the StandardResponse back
//     into a Responses-shaped reply.
//
//   - ResponsesModeEmulated — stateless Responses wire shape through the
//     explicit responses_to_chat bridge/translator. PR-1 keeps this
//     behaviourally identical to ResponsesModeCompatible; the separate value
//     is observability and future admission plumbing only.
//
//   - ResponsesModeNativePassthrough — true OpenAI Responses semantics.
//     Triggered when the outbound binding resolves to openai_responses. The
//     gateway forwards the body byte-for-byte to an upstream that speaks
//     OpenAI Responses natively, preserving previous_response_id chaining,
//     store, builtin tool execution, and the full SSE envelope shape
//     end-to-end. SSE transform layer additionally byte-passes upstream's
//     already-native response.* frames to avoid the formatter re-synthesizing
//     a second envelope on top (see sse_transform.go hasNativeResponsesEvent).
//
// Compatible rejects upstream state fields that chat-completions cannot
// honor. Emulated responses_to_chat admits store as a gateway-side hint,
// reasoning as chat-compatible effort, and builtin tools as lossy dropped
// fields, but still rejects replay and truncation:auto.
//
// Set on RequestContext by ingress decoder_responses.go (initial seed =
// Compatible) and refreshed per-attempt in executor.go from
// plan.ResponsesMode. Consumed by response formatter, responder, and dispatch
// contract enforcer to make path-dependent choices.
const (
	ResponsesModeCompatible        = "compatible"
	ResponsesModeEmulated          = "emulated"
	ResponsesModeNativePassthrough = "native_passthrough"
)

// ResponsesModeForApiType maps a resolved api_type to the Responses
// contract implied by api_type alone. Pure function — no rc/state
// side-effects. Bridge-aware planners derive ResponsesModeEmulated from the
// outbound binding/translator instead of this api_type-only helper.
//
//   - "openai_responses" → Native passthrough (the upstream itself
//     speaks Responses; gateway forwards bytes and trusts the upstream
//     to emit response.created → ... → response.completed)
//   - anything else      → Compatible (gateway synthesises the
//     Responses-shape envelope from the upstream's chat/anthropic/gemini
//     stream)
//
// Returns "" when apiType is empty — caller (planner without snapshot,
// test fixtures) should treat that as "not yet known" and not flip mode.
func ResponsesModeForApiType(apiType string) string {
	if apiType == "" {
		return ""
	}
	if apiType == "openai_responses" {
		return ResponsesModeNativePassthrough
	}
	return ResponsesModeCompatible
}

// ============================================================
// StandardRequest — 内部标准请求格式（与任何 Provider 无关）
// 接入层 decoder 负责将客户端请求解析为 StandardRequest
// 转发层 adapter 负责将 StandardRequest 转为 Provider 特定格式
// ============================================================

// StandardRequest is the provider-agnostic internal request format.
type StandardRequest struct {
	Model    string            `json:"model"`
	Messages []StandardMessage `json:"messages"`
	// MaxTokens 是网关内部统一的"output token 上限"语义。入口 decoder 同时识别
	// 客户端发来的 max_tokens 和 max_completion_tokens（task #94），优先后者，
	// 统一存到该字段；下游 convert 按上游协议输出对应字段名。
	MaxTokens int `json:"max_tokens,omitempty"`
	// MaxCompletionTokens 仅作为 wire 层中转字段：
	//   1) 入口反序列化：客户端发该字段时（OpenAI o1/o3 系列必需），decoder 读到后
	//      合并到 MaxTokens 并清零，避免下游 marshal 时同时输出两个字段被上游 422。
	//   2) convert/openai.go 出站：把 MaxTokens 搬到该字段，输出 max_completion_tokens
	//      （所有现代 OpenAI 模型接受、o1+ 必需；max_tokens 在新模型已 deprecated）。
	MaxCompletionTokens int             `json:"max_completion_tokens,omitempty"`
	Temperature         *float64        `json:"temperature,omitempty"`
	TopP                *float64        `json:"top_p,omitempty"`
	Stream              bool            `json:"stream,omitempty"`
	StreamOptions       json.RawMessage `json:"stream_options,omitempty"`
	Stop                StopSequences   `json:"stop,omitempty"`
	Tools               []StandardTool  `json:"tools,omitempty"`
	ToolChoice          json.RawMessage `json:"tool_choice,omitempty"`
	// ParallelToolCalls is the standard OpenAI Chat Completions flag; a client
	// sending false to force serial tool execution must not have it silently
	// dropped (it changes model behavior). Pointer so absence (nil) is
	// distinguishable from explicit false. Same-protocol OpenAI-family convert
	// passes it through via `out := *std`; Anthropic convert adapts false to
	// tool_choice.disable_parallel_tool_use=true when the selected binding
	// declares ParamParallelToolCalls support.
	ParallelToolCalls *bool           `json:"parallel_tool_calls,omitempty"`
	Seed              *int            `json:"seed,omitempty"`
	FrequencyPenalty  *float64        `json:"frequency_penalty,omitempty"`
	PresencePenalty   *float64        `json:"presence_penalty,omitempty"`
	User              string          `json:"user,omitempty"`
	ResponseFormat    json.RawMessage `json:"response_format,omitempty"`
	N                 *int            `json:"n,omitempty"`
	LogProbs          *bool           `json:"logprobs,omitempty"`
	TopLogProbs       *int            `json:"top_logprobs,omitempty"`
	// PromptCacheKey is the caller's OpenAI-style cache routing key. It is a
	// first-class field (not dropped as unknown) so the convert path keeps it:
	// OpenAI requests carrying max_tokens are rewritten via StandardToOpenAI,
	// and session-scoped prefix caches (Tencent TokenHub/ADP) only hit
	// precisely with it. Passthrough only — the gateway never sets it.
	// Anthropic/Gemini converters build their own wire structs, so it never
	// leaks to those upstreams.
	PromptCacheKey string `json:"prompt_cache_key,omitempty"`
	// Metadata / Tags are **user-supplied** fields that came from the inbound
	// request body. They belong to the user — NOT to the gateway. The decoder
	// copies them to RequestContext for observability (events / logs); the
	// convert layer's current policy is to strip them before forwarding
	// upstream (see convert/openai.go), but that's a forwarding-policy
	// decision driven by per-provider capability, not "platform-internal"
	// status. A future capability registry (task #22) will drive both this
	// strip and the fast-path eligibility test in upstream/fast_path.go.
	//
	// Gateway-internal annotations (if ever needed) must NOT live here —
	// they belong on RequestContext, never on the user's body shape.
	Metadata map[string]string `json:"metadata,omitempty"`
	Tags     []string          `json:"tags,omitempty"`

	// Sampling parameters (provider-specific)
	TopK      *int            `json:"top_k,omitempty"`      // Anthropic / Gemini: integer top-k sampling
	LogitBias json.RawMessage `json:"logit_bias,omitempty"` // OpenAI: map[token_id]bias

	// Safety / content filtering (provider-specific)
	SafetySettings json.RawMessage `json:"safety_settings,omitempty"` // Gemini: [{category, threshold}]

	// Gemini-specific structured-output fields (task #95)。Gemini decoder 会同时
	// 填充统一 ResponseFormat（用于跨协议路由/能力判断）并保留这两个原生字段，
	// convert/gemini 出站时优先直透原生字段，避免 schema 细节丢失。
	//   - GeminiResponseMimeType: 目标 MIME（"application/json" / "text/x.enum" 等）
	//   - GeminiResponseSchema:   JSON Schema raw blob，原样直透
	GeminiResponseMimeType string          `json:"gemini_response_mime_type,omitempty"`
	GeminiResponseSchema   json.RawMessage `json:"gemini_response_schema,omitempty"`

	// GeminiNativeTools 透传 Gemini 内置工具（googleSearchRetrieval / codeExecution
	// 等），这些工具不属于 functionDeclarations 范畴，跨协议没有等价对应物，因此
	// 仅在 Gemini→Gemini 路径上原样透传。decoder_gemini 解析时把非 function 部分
	// 提到这里；convert/gemini 出站时合并到 tools 数组。
	GeminiNativeTools json.RawMessage `json:"gemini_native_tools,omitempty"`

	// Reasoning is the gateway's unified, provider-agnostic reasoning
	// intent. New internal code should read this through ResolveReasoning()
	// — that helper folds the protocol-native fields below into the same
	// shape, so a single read handles every inbound permutation.
	Reasoning *Reasoning `json:"reasoning,omitempty"`

	// Protocol-native reasoning fields. These exist for two reasons:
	//   1. inbound parse target — each upstream protocol uses a different
	//      JSON shape, so the decoder writes whichever field matches the
	//      shape the client sent;
	//   2. outbound marshal target — convert/openai.go forwards the
	//      OpenAI-shaped wire format directly off StandardRequest.
	//
	// Because of (2) these fields cannot simply be deleted; they ARE the
	// wire format for their respective providers. New internal callers
	// should still read intent through ResolveReasoning() rather than
	// touching these directly.

	// ReasoningEffort is OpenAI's reasoning_effort wire field.
	// Deprecated: read through ResolveReasoning(); write via Reasoning.Effort.
	ReasoningEffort *string `json:"reasoning_effort,omitempty"`

	// Thinking is the Anthropic native thinking blob. Carries opaque
	// extension fields (e.g. interleaved_thinking) that the unified
	// Reasoning struct does NOT model — convert/anthropic.go preserves
	// this verbatim when no explicit Reasoning was set, exactly to keep
	// those extensions intact. Not deprecated for this reason.
	Thinking json.RawMessage `json:"thinking,omitempty"`

	// AnthropicRawTopLevelFields captures the original inbound Anthropic
	// top-level object fields for bridge admission checks. It is deliberately
	// not marshaled: same-wire raw passthrough keeps rc.RawBody, while explicit
	// cross-protocol bridges use this to fail closed on Anthropic-native
	// state/tool/agentic fields that StandardRequest does not model.
	AnthropicRawTopLevelFields map[string]json.RawMessage `json:"-"`

	// ThinkingBudget is Gemini's thinkingConfig.thinkingBudget wire field.
	// Deprecated: read through ResolveReasoning(); write via Reasoning.BudgetTokens.
	ThinkingBudget *int `json:"thinking_budget,omitempty"`

	// ReasoningSplit is used by OpenAI-compatible vendor extensions such as
	// MiniMax to request reasoning text/details on separate response fields.
	// It has no canonical OpenAI meaning, so outbound converters must preserve
	// it only when the selected binding explicitly declares the extension.
	ReasoningSplit *bool `json:"reasoning_split,omitempty"`

	// OpenAI Responses stateful fields (task #103). Only meaningful for the
	// /v1/responses entry point + OpenAI-compatible upstream that supports
	// stateful sessions. Decoded by decoder_responses.go; consumed by:
	//   - routing.Planner: PreviousResponseID drives session-affinity routing
	//     (collapses plan list to the deployment that served the prior turn,
	//     avoiding upstream invalid_encrypted_content errors).
	//   - convert/openai.go: passes all three back on the wire when the
	//     upstream is OpenAI Responses; silent-dropped for any other upstream
	//     (Anthropic / Gemini have no stateful equivalent).
	//   - dispatch/responder: on successful response, writes
	//     {response.id → plan(account, key, provider)} affinity mapping when
	//     Store == nil || *Store == true (default-on per OpenAI spec).
	PreviousResponseID string `json:"previous_response_id,omitempty"`
	Store              *bool  `json:"store,omitempty"`
	Truncation         string `json:"truncation,omitempty"`
}

// GeminiNativeParts captures Gemini-native content parts that require
// same-protocol raw passthrough because the standard request model does not
// preserve their payloads during conversion.
type GeminiNativeParts struct {
	RequiresPassthrough bool
	Types               []string
}

// Reasoning is the gateway's provider-agnostic reasoning/thinking spec.
// Each upstream protocol expresses this slightly differently:
//
//   - OpenAI Chat Completions: reasoning_effort = "minimal"|"low"|"medium"|"high"
//   - OpenAI Responses:        reasoning = {"effort": "..."}
//   - Anthropic:               thinking = {"type":"enabled","budget_tokens":N}
//   - Gemini:                  thinkingConfig.thinkingBudget = N
//
// Callers fill whichever field they have semantically — Effort or
// BudgetTokens or both — and the convert layer maps to the right
// upstream shape, deriving the missing dimension when needed.
type Reasoning struct {
	// Effort is a coarse-grained level. Recognised values: "minimal",
	// "low", "medium", "high". OpenAI consumes this directly; other
	// providers convert it to a token budget.
	Effort string `json:"effort,omitempty"`
	// BudgetTokens caps how many tokens the model may spend reasoning
	// before producing the final answer. Anthropic and Gemini consume
	// this directly; OpenAI converts it to an Effort level.
	BudgetTokens int `json:"budget_tokens,omitempty"`
}

// ResolveReasoning returns the request's unified reasoning intent, merging
// Reasoning with the legacy provider-specific fields. Returns nil when no
// reasoning intent is expressed at all.
//
// Precedence:
//   - Reasoning.Effort beats ReasoningEffort
//   - Reasoning.BudgetTokens beats ThinkingBudget beats Thinking.budget_tokens
//
// Legacy values fill in any dimension the new struct left zero, so a
// client that only sets ReasoningEffort still gets a usable Reasoning out.
func (r *StandardRequest) ResolveReasoning() *Reasoning {
	if r == nil {
		return nil
	}
	out := Reasoning{}
	if r.Reasoning != nil {
		out = *r.Reasoning
	}
	if out.Effort == "" && r.ReasoningEffort != nil && *r.ReasoningEffort != "" {
		out.Effort = *r.ReasoningEffort
	}
	if out.BudgetTokens == 0 && r.ThinkingBudget != nil && *r.ThinkingBudget > 0 {
		out.BudgetTokens = *r.ThinkingBudget
	}
	if out.BudgetTokens == 0 {
		out.BudgetTokens = parseAnthropicThinkingBudget(r.Thinking)
	}
	if out.Effort == "" && out.BudgetTokens == 0 {
		return nil
	}
	return &out
}

// parseAnthropicThinkingBudget pulls budget_tokens out of an Anthropic-shaped
// {"type":"enabled","budget_tokens":N} blob. Returns 0 for empty / malformed /
// disabled input. Single source of truth for parsing this shape — every
// caller should funnel through here so we never re-implement the schema check.
func parseAnthropicThinkingBudget(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var t struct {
		Type         string `json:"type"`
		BudgetTokens int    `json:"budget_tokens"`
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return 0
	}
	if t.Type != "enabled" || t.BudgetTokens <= 0 {
		return 0
	}
	return t.BudgetTokens
}

// StandardMessage is the provider-agnostic message format.
type StandardMessage struct {
	Role string `json:"role"` // system / user / assistant / tool
	// Content has no omitempty — OpenAI Chat Completions spec emits
	// `content: null` for tool-use-only assistant messages, not absent.
	// SDKs index `message.content` directly; absence breaks them.
	// 2026-05-25 wire-shape conformance fix.
	Content json.RawMessage `json:"content"`
	// Refusal has no omitempty — same reasoning as Content. GPT-5+ emits
	// `refusal: null` when the assistant did not refuse, and `refusal:
	// "..."` when it did. The Python openai SDK's ChatCompletionMessage
	// declares refusal as a first-class Optional attribute since 1.40+, so
	// absence is observably different from null. json.RawMessage carries
	// either a JSON string ("I cannot...") or `null`. Set by adapters
	// (openai.go) when upstream supplied a refusal; the formatter补 null
	// when nil so the key is always present. 2026-05-26 wire-shape fix.
	Refusal          json.RawMessage `json:"refusal"`
	Name             string          `json:"name,omitempty"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
	// ReasoningDetails preserves OpenAI-compatible vendor reasoning detail
	// payloads (for example MiniMax reasoning_split output). It is raw because
	// vendors use different schemas; formatters pass it through only when set.
	ReasoningDetails json.RawMessage `json:"reasoning_details,omitempty"`
	// AnthropicContentBlocks preserves native Anthropic non-streaming content
	// blocks (thinking / redacted_thinking / signature-bearing blocks) for
	// Anthropic->Anthropic fidelity. json:"-" prevents these protocol-native
	// internals from leaking into OpenAI/Gemini wire bodies.
	AnthropicContentBlocks []AnthropicContentBlock `json:"-"`
	ToolCalls              []ToolCall              `json:"tool_calls,omitempty"`   // assistant messages
	ToolCallID             string                  `json:"tool_call_id,omitempty"` // tool messages
}

// AnthropicContentBlock is the subset of native Anthropic message content that
// must survive a non-streaming parse/format round-trip.
type AnthropicContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	Data      string          `json:"data,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
}

// ContentPart represents a single part of a multi-modal message content.
type ContentPart struct {
	Type     string          `json:"type"` // "text", "image_url", or "video_url"
	Text     string          `json:"text,omitempty"`
	ImageURL *ImageURLDetail `json:"image_url,omitempty"`
	VideoURL *VideoURLDetail `json:"video_url,omitempty"`
}

// ImageURLDetail holds the image URL or base64 data for vision requests.
type ImageURLDetail struct {
	URL    string `json:"url"`              // "data:image/jpeg;base64,..." or https://...
	Detail string `json:"detail,omitempty"` // "auto", "low", "high"
}

// VideoURLDetail holds the video URL or base64 data for video-understanding requests.
type VideoURLDetail struct {
	URL    string `json:"url"`              // "data:video/mp4;base64,..." or https://...
	Detail string `json:"detail,omitempty"` // provider-specific detail hint
}

// ToolCall represents a tool invocation by the model.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"` // "function"
	Function FunctionCall `json:"function"`
}

// FunctionCall holds function name and arguments.
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // JSON string
}

// ToolCallDelta represents an incremental tool call update in streaming mode.
type ToolCallDelta struct {
	Index    int               `json:"index"`
	ID       string            `json:"id,omitempty"`
	Type     string            `json:"type,omitempty"`
	Function FunctionCallDelta `json:"function,omitempty"`
}

// FunctionCallDelta holds incremental function call fields for a stream chunk.
type FunctionCallDelta struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

// StandardTool defines a tool available to the model.
//
// Two shapes are supported via the same type:
//
//  1. Function tool (the most common case across all upstream protocols):
//     Type = "function" with Function struct populated. Raw stays empty.
//     MarshalJSON emits the standard {type, function} object.
//
//  2. Server-side / built-in tool (web_search, custom, code_interpreter,
//     file_search, web_search_preview, etc.) — a class of tools that
//     OpenAI's Responses API supports natively but Chat Completions /
//     Anthropic / Gemini cannot execute. For these, Type is set and Raw
//     holds the COMPLETE original wire JSON for the tool. MarshalJSON
//     emits Raw verbatim so Native passthrough preserves the full wire
//     shape (including any fields the gateway doesn't model — e.g.
//     web_search.search_context_size, file_search.vector_store_ids).
//
// Decoder responsibility (post-2026-05-26): preserve EVERY tool the
// client sent — function tools via Function, others via Raw — and do
// not make routing-aware drop decisions. Convert layer (see
// convert/openai.go, convert/anthropic.go, convert/gemini.go) is the
// place that drops non-function tools when the picked upstream binding
// truly cannot honor them, and that's also where the "dropped tools"
// warn fires. Native passthrough (api_type=openai_responses) byte-level
// forwards rc.RawBody and never touches std.Tools.
type StandardTool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
	// AnthropicCacheControl records Anthropic tool-level cache_control hints
	// from /v1/messages ingress. Explicit bridges may strip it with a
	// FieldDisposition record when treating it as a cache-only hint; it is
	// intentionally not marshaled by StandardTool so it never leaks to
	// OpenAI/Gemini wire shapes.
	AnthropicCacheControl json.RawMessage `json:"-"`
	// Raw, when non-empty, is emitted as the entire tool JSON by
	// MarshalJSON, overriding Function. Decoders populate Raw for
	// tool types they cannot lossily decode into Function (everything
	// outside type="function").
	Raw json.RawMessage `json:"-"`
}

// UnmarshalJSON preserves non-function tool payloads losslessly. Function
// tools are decoded into the structured Function field; every other typed
// tool keeps the original wire JSON in Raw so routing/conversion can make a
// capability-aware decision later.
func (t *StandardTool) UnmarshalJSON(data []byte) error {
	var head struct {
		Type         string          `json:"type"`
		Function     *ToolFunction   `json:"function,omitempty"`
		CacheControl json.RawMessage `json:"cache_control,omitempty"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	t.Type = head.Type
	t.Function = ToolFunction{}
	t.AnthropicCacheControl = nil
	t.Raw = nil
	if head.Type == "function" {
		if head.Function != nil {
			t.Function = *head.Function
		}
		t.AnthropicCacheControl = append(json.RawMessage(nil), head.CacheControl...)
		return nil
	}
	if head.Type != "" {
		t.Raw = append(json.RawMessage(nil), data...)
	}
	return nil
}

// MarshalJSON emits Raw verbatim when non-empty so server-side tool
// types pass through Native passthrough / openai_responses convert
// without being silently downcast to a function shape. For ordinary
// function tools, Raw is empty and the standard {type, function}
// projection is used.
func (t StandardTool) MarshalJSON() ([]byte, error) {
	if len(t.Raw) > 0 {
		return t.Raw, nil
	}
	return json.Marshal(struct {
		Type     string       `json:"type"`
		Function ToolFunction `json:"function"`
	}{Type: t.Type, Function: t.Function})
}

// IsFunction reports whether this tool is a plain function tool that
// Compatible-mode adapters (Chat Completions / Anthropic / Gemini) can
// emit. Non-function tools must be filtered at convert time by adapters
// targeting those protocols.
func (t StandardTool) IsFunction() bool {
	return t.Type == "function" && len(t.Raw) == 0
}

// ToolFunction describes a callable function.
type ToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"` // JSON Schema
}

// ============================================================
// StandardResponse — 内部标准响应格式
// 转发层 adapter 负责将 Provider 响应解析为 StandardResponse
// 响应层负责将 StandardResponse 格式化为客户端期望的格式
// ============================================================

// StandardResponse is the provider-agnostic internal response format.
type StandardResponse struct {
	ID     string `json:"id"`
	Object string `json:"object"` // "chat.completion"
	// Created is the Unix timestamp when this response was produced.
	// Required field per OpenAI Chat Completions spec; the Python openai
	// SDK declares it as `int` (non-Optional) on its ChatCompletion model.
	// Set by the formatter when unset by the adapter. 2026-05-25 wire-shape
	// conformance fix.
	Created int64            `json:"created"`
	Model   string           `json:"model"`
	Choices []StandardChoice `json:"choices"`
	Usage   StandardUsage    `json:"usage"`
	// SystemFingerprint / ServiceTier are OpenAI Chat Completions top-level
	// fields. *string so nil marshals to JSON `null` — SDKs read these keys
	// unconditionally (seed-determinism debug, pricing-tier dashboards), so
	// the key must always be present. Adapters lift them from upstream raw
	// body; cross-protocol transforms (Anthropic→OpenAI client) leave them
	// nil and wire emits null. 2026-05-26 wire-shape conformance fix.
	SystemFingerprint *string `json:"system_fingerprint"`
	ServiceTier       *string `json:"service_tier"`
}

// StandardChoice is one completion choice.
type StandardChoice struct {
	Index        int             `json:"index"`
	Message      StandardMessage `json:"message"`
	FinishReason string          `json:"finish_reason"` // stop / length / tool_calls
	// Logprobs has no omitempty — OpenAI spec emits `logprobs: null` when
	// logprobs weren't requested. SDK reads choice.logprobs and expects
	// the key to exist. RawMessage so adapters can pass through any
	// logprobs payload upstream supplied without nesting model changes.
	// 2026-05-25 wire-shape conformance fix.
	Logprobs json.RawMessage `json:"logprobs"`
}

// StandardUsage holds token usage info.
type StandardUsage struct {
	PromptTokens          int `json:"prompt_tokens"`
	CompletionTokens      int `json:"completion_tokens"`
	TotalTokens           int `json:"total_tokens"`
	InputTokens           int `json:"input_tokens,omitempty"`
	OutputTokens          int `json:"output_tokens,omitempty"`
	ReasoningTokens       int `json:"reasoning_tokens,omitempty"`
	CacheHitTokens        int `json:"cache_hit_tokens,omitempty"`
	CacheWriteTokens      int `json:"cache_write_tokens,omitempty"`
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens,omitempty"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens,omitempty"`
	// PromptTokensDetails / CompletionTokensDetails have no omitempty —
	// modern OpenAI API always emits these nested objects (with sub-keys
	// at 0 when not relevant). Auto-allocated in OpenAIFormatter.FormatResponse.
	// 2026-05-25 wire-shape conformance fix.
	PromptTokensDetails     *StandardPromptTokenDetails     `json:"prompt_tokens_details"`
	CompletionTokensDetails *StandardCompletionTokenDetails `json:"completion_tokens_details"`
	// TokenExtras / VendorExtras carry vendor-specific fields adapter
	// ParseResponse pushes with vendor-raw key names (no normalization).
	// Responder copies these to rc.TokenExtras / rc.VendorExtras which
	// then surface on UsageEvent. P0 #86 vendor field audit (2026-05-21).
	TokenExtras  map[string]int64  `json:"-"`
	VendorExtras map[string]string `json:"-"`
	// ProviderUsage carries the independently decoded provider evidence from
	// an adapter into the shared response application path. It is never
	// serialized to clients.
	ProviderUsage *ProviderUsageSnapshot `json:"-"`
}

// StandardPromptTokenDetails holds input-side token breakdowns.
// CachedTokens has no omitempty — OpenAI emits this nested object with
// `cached_tokens: 0` on every response (modern API). 2026-05-25 fix.
type StandardPromptTokenDetails struct {
	CachedTokens        int `json:"cached_tokens"`
	CacheCreationTokens int `json:"cache_creation_tokens,omitempty"`
	AudioTokens         int `json:"audio_tokens,omitempty"`
}

// StandardCompletionTokenDetails holds output-side token breakdowns.
// ReasoningTokens has no omitempty — same rationale as above. 2026-05-25 fix.
type StandardCompletionTokenDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
	AudioTokens     int `json:"audio_tokens,omitempty"`
}

// HasValues reports whether the usage carries any token or cache breakdown data.
func (u *StandardUsage) HasValues() bool {
	if u == nil {
		return false
	}
	return u.PromptTokens > 0 ||
		u.CompletionTokens > 0 ||
		u.TotalTokens > 0 ||
		u.InputTokens > 0 ||
		u.OutputTokens > 0 ||
		u.ReasoningTokens > 0 ||
		u.CacheHitTokens > 0 ||
		u.CacheWriteTokens > 0 ||
		u.PromptCacheHitTokens > 0 ||
		u.PromptCacheMissTokens > 0 ||
		(u.PromptTokensDetails != nil && (u.PromptTokensDetails.CachedTokens > 0 || u.PromptTokensDetails.CacheCreationTokens > 0)) ||
		(u.CompletionTokensDetails != nil && u.CompletionTokensDetails.ReasoningTokens > 0)
}

// Normalize fills common aliases so downstream formatters can emit a richer usage
// schema while preserving backwards compatibility with prompt/completion fields.
func (u *StandardUsage) Normalize() {
	if u == nil {
		return
	}
	if u.InputTokens == 0 {
		u.InputTokens = u.PromptTokens
	}
	if u.OutputTokens == 0 {
		u.OutputTokens = u.CompletionTokens
	}
	if u.PromptTokens == 0 {
		u.PromptTokens = u.InputTokens
	}
	if u.CompletionTokens == 0 {
		u.CompletionTokens = u.OutputTokens
	}
	if u.TotalTokens == 0 && (u.InputTokens > 0 || u.OutputTokens > 0) {
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}

	if u.CacheHitTokens == 0 {
		switch {
		case u.PromptCacheHitTokens > 0:
			u.CacheHitTokens = u.PromptCacheHitTokens
		case u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0:
			u.CacheHitTokens = u.PromptTokensDetails.CachedTokens
		}
	}
	if u.PromptCacheHitTokens == 0 {
		u.PromptCacheHitTokens = u.CacheHitTokens
	}
	// Populate prompt_tokens_details from flat cache fields.
	if u.CacheHitTokens > 0 || u.CacheWriteTokens > 0 {
		if u.PromptTokensDetails == nil {
			u.PromptTokensDetails = &StandardPromptTokenDetails{}
		}
		if u.PromptTokensDetails.CachedTokens == 0 && u.CacheHitTokens > 0 {
			u.PromptTokensDetails.CachedTokens = u.CacheHitTokens
		}
		if u.PromptTokensDetails.CacheCreationTokens == 0 && u.CacheWriteTokens > 0 {
			u.PromptTokensDetails.CacheCreationTokens = u.CacheWriteTokens
		}
	}

	// Populate completion_tokens_details from flat reasoning field.
	if u.ReasoningTokens > 0 {
		if u.CompletionTokensDetails == nil {
			u.CompletionTokensDetails = &StandardCompletionTokenDetails{}
		}
		if u.CompletionTokensDetails.ReasoningTokens == 0 {
			u.CompletionTokensDetails.ReasoningTokens = u.ReasoningTokens
		}
	}
	// Reverse: populate flat field from details if set directly by provider.
	if u.ReasoningTokens == 0 && u.CompletionTokensDetails != nil && u.CompletionTokensDetails.ReasoningTokens > 0 {
		u.ReasoningTokens = u.CompletionTokensDetails.ReasoningTokens
	}
}

// ============================================================
// StandardEmbeddingRequest / StandardEmbeddingResponse
// ============================================================

// StandardEmbeddingRequest is the internal format for embedding requests.
type StandardEmbeddingRequest struct {
	Model          string          `json:"model"`
	Input          json.RawMessage `json:"input"`                     // string, []string, or []int
	EncodingFormat string          `json:"encoding_format,omitempty"` // "float" or "base64"
	Dimensions     *int            `json:"dimensions,omitempty"`
	User           string          `json:"user,omitempty"`
}

// StandardEmbeddingResponse is the internal format for embedding responses.
type StandardEmbeddingResponse struct {
	Object string                 `json:"object"` // "list"
	Data   []StandardEmbedding    `json:"data"`
	Model  string                 `json:"model"`
	Usage  StandardEmbeddingUsage `json:"usage"`
}

// StandardEmbedding is one embedding vector.
type StandardEmbedding struct {
	Object    string    `json:"object"` // "embedding"
	Embedding []float64 `json:"embedding"`
	Index     int       `json:"index"`
}

// StandardEmbeddingUsage holds token usage for embedding requests.
type StandardEmbeddingUsage struct {
	PromptTokens int `json:"prompt_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

// ============================================================
// Rerank
// ============================================================

// RerankRequest is the gateway-side canonical rerank input. Modeled after
// Cohere V2's /v2/rerank shape (the de-facto rerank wire format in 2026),
// which Jina / Voyage / DashScope mostly mirror with minor field renames.
//
// Inbound at gateway: POST /v1/rerank (the OpenAI namespace doesn't define
// a rerank endpoint — gateway adopts the Cohere shape as canonical).
type RerankRequest struct {
	Model           string   `json:"model"`
	Query           string   `json:"query"`
	Documents       []string `json:"documents"`
	TopN            *int     `json:"top_n,omitempty"`
	MaxTokensPerDoc *int     `json:"max_tokens_per_doc,omitempty"`
	// ReturnDocuments echoes the input documents into the response for
	// clients that don't want to re-index by `index` themselves. Cohere
	// supports this verbatim; other providers translate to their own flag
	// or drop it.
	ReturnDocuments *bool `json:"return_documents,omitempty"`
}

// RerankResponse is the gateway-side canonical rerank output. Results
// are sorted by relevance_score DESC (the upstream's responsibility).
type RerankResponse struct {
	ID      string         `json:"id,omitempty"`
	Model   string         `json:"model,omitempty"`
	Results []RerankResult `json:"results"`
	Usage   RerankUsage    `json:"usage,omitempty"`
}

// RerankResult is one entry of the sorted result list.
type RerankResult struct {
	// Index is the document's original position in the input array.
	Index int `json:"index"`
	// RelevanceScore is in [0, 1] — 1 = highly relevant.
	RelevanceScore float64 `json:"relevance_score"`
	// Document is the original document text (only populated when the
	// client set return_documents=true).
	Document string `json:"document,omitempty"`
}

// RerankUsage tracks rerank billing units. Cohere bills "search_units"
// which is documents × queries; other providers use a tokens-based
// model. Gateway carries both and reconciles at the cost layer.
type RerankUsage struct {
	SearchUnits  int `json:"search_units,omitempty"`
	PromptTokens int `json:"prompt_tokens,omitempty"`
	TotalTokens  int `json:"total_tokens,omitempty"`
}

// StandardStreamEvent is the provider-agnostic internal stream event model.
// It is intentionally richer than a chat-completion chunk so multiple client
// contracts (chat completions, responses, anthropic, gemini) can be rendered
// from the same event stream.
type StandardStreamEvent struct {
	ID                 string            `json:"id,omitempty"`
	Object             string            `json:"object,omitempty"`
	Model              string            `json:"model,omitempty"`
	NativeEventType    string            `json:"native_event_type,omitempty"`
	ContentBlockType   string            `json:"content_block_type,omitempty"`
	OutputIndex        int               `json:"output_index,omitempty"`
	Role               string            `json:"role,omitempty"`
	TextDelta          string            `json:"text_delta,omitempty"`
	ReasoningDelta     string            `json:"reasoning_delta,omitempty"`
	ToolCallDeltas     []ToolCallDelta   `json:"tool_call_deltas,omitempty"`
	CompletedToolCalls []ToolCall        `json:"completed_tool_calls,omitempty"`
	InvalidToolCalls   []InvalidToolCall `json:"invalid_tool_calls,omitempty"`
	OutputText         string            `json:"output_text,omitempty"`
	FinishReason       string            `json:"finish_reason,omitempty"`
	Usage              *StandardUsage    `json:"usage,omitempty"`
	ErrorMessage       string            `json:"error_message,omitempty"`
	ErrorCode          string            `json:"error_code,omitempty"`
	// RedactedThinkingData 是 Anthropic redacted_thinking block 的 data 字段
	// （加密 thinking blob，base64）。仅在 Anthropic→Anthropic 路径上原样透传以
	// 维持 multi-turn thread continuity；OpenAI / Gemini 入站时由 formatter
	// silent drop（加密 blob 跨协议无意义且不应泄露）。task #99。
	RedactedThinkingData string `json:"redacted_thinking_data,omitempty"`
	// SignatureDelta carries Anthropic extended-thinking signature_delta
	// payload — a cryptographic signature over the thinking block that
	// Anthropic REQUIRES on multi-turn echo-back of the thinking block.
	// Lost-signature → next turn's request gets rejected by upstream.
	// Same survival policy as RedactedThinkingData: Anthropic→Anthropic
	// passes it through; OpenAI / Gemini formatters silent-drop because
	// those clients don't understand the field anyway and can't echo it
	// back. M-63 (2026-05-23).
	SignatureDelta string `json:"signature_delta,omitempty"`
	Done           bool   `json:"-"`
}
