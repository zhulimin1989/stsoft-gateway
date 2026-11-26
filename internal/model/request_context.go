package model

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// RequestContext carries data through the entire request lifecycle.
type RequestContext struct {
	// Identity
	RequestID       string
	ClientRequestID string
	// TraceID is the W3C trace_id segment extracted from the inbound
	// traceparent header (audit §7 #1). Surfaced on every event's
	// Labels["trace_id"] so external OTEL/Jaeger/Tempo systems can join
	// their distributed traces with gateway events. Empty when the caller
	// didn't send a traceparent (or sent a malformed one).
	TraceID string
	KeyID   string
	KeyHash string
	// ScopeAttrs carries the opaque business-dimension map the caller attached
	// to this key (tenant_id / workspace_id / app_id / region / cost_center /
	// usr.* / ops.* / ...). Gateway treats it as a freeform key/value map and
	// never assumes any specific dimension name exists.
	ScopeAttrs          map[string]string
	ProductID           string
	UserID              string
	SegmentIDs          []string
	ClientCompat        string
	ProductRouteTesting bool
	// GateAssertion is the first-layer product admission fact (G7 /
	// ADR-0010): the product assertion published for the ingress gate
	// (decoder URL pattern) this request entered. Stamped by ingress
	// from the atomic assertion index BEFORE the auth chain runs, so
	// auth.ProductContextChecker can compare it against the key-proved
	// product (rc.ProductID). nil == the gate is unasserted (no
	// published entry) → the checker passes unconditionally; a missing
	// first layer must never reject. Reset() replaces the whole struct,
	// so this pointer can never leak across pooled requests (pinned by
	// TestRequestContext_Reset_ClearsGateAssertion).
	GateAssertion   *GateAssertion
	KeyType         string
	ParentKeyID     string
	PolicyIDs       []string
	Meta            *KeyMeta
	MatchedPolicies PolicyMatchSet
	PolicyGate      PolicyGateResult
	ProviderGate    PolicyGateResult

	// HTTP client context (set by ingress decoder)
	ClientIP  string // real client IP (from X-Forwarded-For or RemoteAddr)
	UserAgent string // User-Agent header value
	APIPath   string // request URL path, e.g. "/v1/chat/completions"
	AppName   string // X-App-Name header
	SessionID string // X-Session-ID header
	CallType  string // chat / embedding / image / tts / stt / rerank
	// EndpointApiType is the api_type the matched inbound decoder declares it
	// serves. Written by ingress.handleViaDecoder from InboundDecoder.EndpointApiType().
	// Planner reads it as a set-membership probe against provider.ApiTypes —
	// no path/prefix matching at routing time. Empty when no decoder was
	// matched (probe / health endpoint / test fixture).
	EndpointApiType string

	// Derived request properties (set by decoder from Std)
	EndUser         string
	MessageCount    int
	HasToolCalls    bool
	HasVision       bool
	ModelParameters map[string]any
	// Image-generation request dimensions are preserved separately from the
	// same-wire RawBody so response metering can emit the requested facts
	// alongside the effective dimensions returned by the provider.
	RequestedImageCount   int
	RequestedImageSize    string
	RequestedImageQuality string

	// Business context (from request body)
	Metadata map[string]string
	Tags     []string
	// FieldDispositions records field-level evidence for non-preserve actions
	// across request adaptation and response processing.
	FieldDispositions []FieldDisposition
	// FieldDispositionRefs point to externalized full evidence payloads when
	// inline event size would be too large.
	FieldDispositionRefs []FieldDispositionRef

	// Request-time route controls
	RoutePolicy     *RoutePolicy
	RequestedModel  string // raw logical model requested by client
	ResolvedModel   string // primary logical model after alias/degrade resolution
	ModelResolution string // direct / alias / provider_prefix / quota_degrade
	AllowFallback   bool   // merged route policy result for cross-model fallback/degrade
	RoutingStrategy string
	RoutingReason   string
	FallbackPolicy  string // request_header / model_default / platform_default / default_deny

	// Auth metadata
	AuthCacheHit       string // "lru" / "redis" / "db"
	IsIdempotentReplay bool

	// Upstream execution (set by executor)
	UpstreamKeyID          string // PoolKey.ID — internal UUID, safe to log
	UpstreamKeyAlias       string // PoolKey.Alias — human-readable label, safe to log
	ProviderAccountRef     string // stable control-plane provider account identity; never inferred from key id
	CredentialSource       string
	DedicatedProviderID    string
	DedicatedUpstreamKeyID string
	DecryptCacheHit        bool
	DecryptError           string
	FallbackToPool         bool
	UpstreamStatus         int
	IsFallback             bool   // true iff success came from a fallback model (LogicalModel != Model)
	FallbackCount          int    // PR-22T.2: degrade count — number of distinct logical models attempted minus 1 (0 = primary only). NOT updated by reroute within the same model.
	FallbackReason         string // last failure cause before using fallback: "gate_rejected" / "upstream_5xx" / "upstream_429" / "attempt_timeout" / "primary_exhausted"
	// FallbackReasonChain mirrors FallbackReason as an ordered, append-only
	// per-attempt log. The scalar FallbackReason kept the "last failure" only,
	// which hid cascade failures (primary policy-rejected → secondary 429 →
	// tertiary 5xx surfaced as a single "upstream_5xx" with no trace of the
	// earlier transitions). Maintained via AppendFallbackReason; consecutive
	// duplicates are NOT coalesced — three identical entries means three
	// distinct failed attempts of the same kind. Audit [F][2] 2026-05-24.
	FallbackReasonChain []string
	ActualModel         string   // logical model that actually served the request; equals Model when no fallback
	FallbackChain       []string // PR-22T.2: degrade chain — ordered list of distinct logical models attempted, primary first. Sibling concept: RerouteChain (same-model key/provider hops).

	// PR-22T.2: reroute counters — distinguish "same model, different
	// key/provider" attempts from model-layer degrades. Audit context:
	// "fallback" was ambiguous; without this split, observability can't
	// tell "we cycled 5 keys on the primary model" from "we degraded
	// twice to cheaper models". Updated by TrackAttempt(); empty on
	// first attempt.
	RerouteCount int      // count of same-logical-model retries on a different provider:key
	RerouteChain []string // per-reroute "providerID:keyID" hops; one entry per RerouteCount increment

	// PR-22T.3: fallback exhaust + circuit-breaker amplification
	// observability. Set by the dispatch executor — let
	// observability answer "did we give up after trying everything?"
	// (PlansExhausted), "how many otherwise-eligible plans did the
	// recovery matrix cut off?" (MatrixSkippedCount), "how many did
	// the circuit breaker cut off?" (CBSkippedCount). All three are
	// emitted on UsageEvent + RequestEvent for ops dashboards.
	PlansExhausted     bool // true when TryPlans loop fell through without a success result
	MatrixSkippedCount int  // count of plans skipped by the T.1 recovery matrix
	CBSkippedCount     int  // count of plans skipped by ScopedCB probe rejection

	// Upstream response metadata (set by transport)
	UpstreamRequestID string // provider's own request ID
	// UpstreamCorrelationID is the gateway-owned id actually attached to the
	// selected outbound attempt. It is deliberately separate from
	// UpstreamRequestID: the latter is reserved for an identifier issued by the
	// provider and captured from its response.
	UpstreamCorrelationID   string
	UpstreamCorrelationMode string
	// UpstreamStarted means net/http reported that the complete request and
	// body were written without error. ResponseStarted means the first byte of
	// the provider response was observed. Together they preserve the ambiguity
	// needed to reconcile timeout/cancellation cases without claiming usage.
	UpstreamStarted         bool
	ResponseStarted         bool
	UpstreamRetryAfterMs    int64             // normalized Retry-After from provider response
	ProviderResponseHeaders map[string]string // selected provider response headers for diagnostics / emission
	TTFBMs                  int64             // time to first byte in milliseconds

	// Response quality (set by response layer)
	FinishReason      string // stop / length / tool_calls / content_filter / error
	ResponseSizeBytes int

	// ResponseID is the upstream-issued identifier for the response surfaced
	// to the client (chatcmpl-… for OpenAI, msg_… for Anthropic, etc.). For
	// the OpenAI /v1/responses contract this is also the value the client may
	// later send back as previous_response_id; the stateful affinity write-back
	// reads this field after a successful response to record the (provider,
	// account, key) that served the turn. task #103.
	ResponseID string

	// Metering quality
	DisconnectStage string // before_upstream / stream_start / stream_mid
	TokenSource     string // provider / estimated

	// Field-level token authority (2026-10-15). TokenSource is a single
	// worst-case label: any estimated field flattens the whole usage to
	// "estimated", which made Billing zero the deterministic prompt along
	// with the unverifiable completion ("input 连坐"). These two fields keep
	// per-field provenance so consumers can settle input independently.
	// Values:
	//   - "provider":        real value seen from upstream (Anthropic
	//                         message_start input/cache, Gemini cumulative
	//                         frames, terminal usage chunk).
	//   - "estimated_local": exact text in hand (full prompt / complete
	//                         non-stream body), family-weighted local count.
	//                         Text is precise; only tokenization is approximate.
	//   - "estimated":       partial-text estimate (stream-interrupted output).
	// Empty means "same as TokenSource" for legacy paths that never set them.
	InputTokenSource  string
	OutputTokenSource string

	// StreamEndReason classifies why a streamed response ended (see
	// model.StreamEnd* constants). Set by upstream/sse_transport.go at
	// every termination point and by response/responder.go for
	// transform-error paths. Always set for Streamed=true requests;
	// empty for non-streaming.
	StreamEndReason string

	// NativeFinishReason preserves the upstream provider's raw
	// terminal-state token before the response adapter normalizes it
	// into rc.FinishReason. Example: OpenAI emits "stop" / "length" /
	// "tool_calls" / "content_filter"; Anthropic emits "end_turn" /
	// "max_tokens" / "stop_sequence"; Gemini emits "STOP" / "MAX_TOKENS"
	// / "SAFETY". Different providers use overlapping but non-identical
	// terminology; keeping the native value lets ops debug provider-
	// specific behavior without losing the standardized FinishReason
	// the rest of the platform consumes.
	NativeFinishReason string

	// ResponseTransformMode labels which response code-path served this
	// request, useful when debugging output anomalies that depend on the
	// transform applied. Values:
	//   - "fast_path"         — zero-copy passthrough, no transform
	//   - "contract_patch"    — same-wire fast path with a lightweight
	//                            client-contract patch applied
	//   - "contract_patch_failed_raw_passthrough"
	//                          — patch failed; raw body was preserved
	//   - "adapter_transform" — adapter.ParseResponse → formatter pipeline
	//   - "passthrough"       — no adapter, raw body forwarded (success)
	//   - "passthrough_error" — upstream error body forwarded as-is
	//   - "transform_fallback"— transform failed, gateway returned 502
	ResponseTransformMode string
	// ResponsePatchedFields lists client-visible fields that the response
	// contract patcher added. Kept short and only populated when a patch
	// actually changes the body.
	ResponsePatchedFields []string
	// ResponseDroppedFields lists client-visible fields the gateway removed
	// on the response path. Today disclosure filtering is the primary user;
	// this remains empty unless a path explicitly records dropped fields.
	ResponseDroppedFields []string

	// UpstreamProtocol records the wire protocol the chosen upstream
	// adapter spoke (e.g., "openai_compat" / "azure_openai" /
	// "anthropic_messages" / "gemini_generate"). Set by the dispatch
	// executor when picking the adapter for the attempt. Exposed via
	// X-Gateway-Upstream-Protocol when DisclosurePolicy permits.
	UpstreamProtocol string

	// Timing
	StartTime             time.Time
	Deadline              time.Time
	ClientTimeoutOverride bool // valid X-Request-Timeout selected the request deadline

	// Request (standardized)
	Model       string
	Stream      bool
	MaxTokens   int
	BodySize    int
	Std         *StandardRequest // internal standard format (built by decoder)
	RawBody     []byte           // kept for passthrough scenarios only
	RawBodyRefs []RawBodyRef
	// RawBodyCaptureDecision is the compiled runtime policy the ingress layer
	// stamps once per request after decode success. Nil means "legacy default"
	// for direct unit tests or older call sites that haven't attached a policy;
	// the observe emitters treat nil as permissive for back-compat.
	RawBodyCaptureDecision RawBodyCaptureDecider
	// GeminiNativeParts marks Gemini request parts that the standard model
	// intentionally does not re-encode. Same-protocol raw passthrough may
	// carry them; forced convert paths must reject them explicitly.
	GeminiNativeParts GeminiNativeParts
	// FeatureInventory registers request features the decoder recognizes as
	// outside its mapping vocabulary instead of hard-rejecting them at
	// decode time (G6 ingress raw-first, design/G6-ingress-raw-first.md
	// §2.2). Consumed by responsesadmit (planner candidate admission),
	// enforceResponsesContract (dispatch final selection) and the transport
	// convert-fallback guard. Stored by value; Reset() replaces the whole
	// struct so marks can never leak across pooled requests (pinned by
	// TestRequestContext_Reset_ClearsFeatureInventory).
	FeatureInventory FeatureInventory
	// GeminiAltSSE records whether the inbound Gemini stream request carried
	// alt=sse. Gemini's stream endpoint changes response framing based on this
	// query flag, so same-protocol forwarding mirrors it exactly.
	GeminiAltSSE  bool
	EmbeddingBody []byte // raw embedding request body (for passthrough to upstream)
	// RerankRequest is set by decoder_rerank.go for /v1/rerank inbound.
	// Non-nil indicates the request is a rerank call (third capability
	// alongside chat and embed) — dispatch / transport layers check this
	// to take the rerank path instead of the chat/embed paths.
	RerankRequest *RerankRequest
	// CountTokensBody is the raw inbound body for Anthropic's
	// /v1/messages/count_tokens endpoint. Set by
	// decoder_anthropic_count_tokens.go. Non-empty signals transport to
	// skip the chat adapter path and forward the body verbatim to the
	// upstream's count_tokens URL (mirrors EmbeddingBody passthrough).
	CountTokensBody []byte
	Hints           RoutingHints // lightweight hints derived from rawBody at ingress

	// Inbound protocol (set by decoder, used by response formatter)
	InboundProtocol  string // "openai" / "responses" / "anthropic" / "gemini" / "glm"
	ResponseContract string // chat_completions / responses / anthropic_messages / gemini_generate / embeddings

	// --- Binding-based routing orthogonalisation (docs/2026-05-27-binding-
	// based-routing-redesign.md §5). PR3.1: fields added, NOT yet read by
	// dispatch. Decoders populate them in PR3.3; binding resolver consumes
	// them in a later PR. Legacy sentinels (EmbeddingBody / RerankRequest /
	// CountTokensBody / EndpointApiType) stay authoritative during migration.
	//
	// Capability is the coarse business capability of the request — one of
	// bindingspec.Capability* (chat / embeddings / rerank / count_tokens).
	// Orthogonal to RequestFeatures (which describe HOW a chat request is
	// shaped).
	Capability string
	// RequestContract is the inbound API contract — one of
	// bindingspec.Contract* (chat_completions / responses /
	// anthropic_messages / gemini_generate / embeddings / rerank /
	// anthropic_count_tokens). Distinct from ResponseContract, which governs
	// response formatting; RequestContract describes the inbound request.
	RequestContract string
	// RequestFeatures are lightweight decoder-extracted signals the binding
	// resolver uses for viability checks. Must hold only small flags, never
	// large request-body objects.
	RequestFeatures RequestFeatures
	// RequestRequirement is the normalized, log-safe semantic requirement
	// extracted from the inbound request. It is shadow data until routing
	// switches to binding-aware admission.
	RequestRequirement RequestRequirement

	// ResponsesMode disambiguates the two interpretations of /v1/responses
	// support (see model.ResponsesMode* constants for the full contract).
	// Set by ingress decoder_responses.go for /v1/responses inbound only;
	// empty for any other inbound protocol.
	//
	// Decoder seeds ResponsesModeCompatible; routing/executor refresh it
	// per attempt to Compatible, Emulated, or NativePassthrough.
	ResponsesMode string

	// RequiresUpstreamBodyRewrite is true when the request body cannot be
	// forwarded byte-for-byte to the upstream — the convert layer would
	// modify it (strip fields, rename, etc.). Set by ingress decoder during
	// parse. Consumed by upstream/fast_path.go to decide whether
	// zero-copy passthrough is safe.
	//
	// Decoder sets this true when any of:
	//   - request body carries user Metadata (current forwarding policy
	//     strips it pre-upstream; see convert/openai.go)
	//   - request body carries user Tags (same policy)
	//   - request body carries cross-protocol fields (Thinking / TopK /
	//     SafetySettings etc.) that the convert layer would strip
	//
	// Future task #22 (capability registry) will move this decision into
	// data-driven per-field policy lookup, removing the manual list.
	RequiresUpstreamBodyRewrite bool

	// Upstream (set by dispatch)
	UpstreamURL    string // base URL root (e.g. https://api.openai.com)
	UpstreamAPIKey string
	UpstreamModel  string
	ProviderID     string
	// UpstreamFullURL is the complete URL the transport actually POSTed
	// to, including the protocol-specific path
	// (e.g. https://api.openai.com/v1/chat/completions). Transport sets
	// this immediately before calling client.Do so error events have
	// the full target. Empty when failure happened pre-transport (auth /
	// planner reject) — callers fall back to UpstreamURL / ExecutedBaseURL.
	UpstreamFullURL string
	// AdapterOverride was removed. Bundle selection now comes from the
	// executed attempt's OutboundSpec; X-Gateway-Responses-Mode no longer
	// switches bundles.

	// PR-22AN.3: post-execution view filled by transport after the
	// outbound request is actually built. Distinct from the plan-time
	// Resolved* fields so events/log lines can show "what we actually
	// did" vs "what we planned to do". ExecutedBaseURL specifically
	// disambiguates same-provider multi-protocol attempts (Zhipu glm
	// vs glm_coding both share BaseURL but the path differs).
	ExecutedApiType          string
	ExecutedOutboundProtocol string
	ExecutedBridge           string
	ExecutedBaseURL          string
	// ExecutedAdapterBundle / ExecutedLegacyProtocol mirror the final
	// attempt's OutboundSpec.AdapterBundle / .LegacyProtocol (G4 P1, R9).
	// They surface as RequestEvent.Request.adapter_bundle / legacy_protocol
	// so dashboards keep a stable grouping key while the GLM coding line's
	// outbound protocol migrates from glm_coding to pure openai.
	ExecutedAdapterBundle  string
	ExecutedLegacyProtocol string
	ProtocolStrategyTrace  ProtocolStrategyTrace

	// Rate limit state (set during auth)
	RPMRemaining      int
	TPMRemaining      int
	ConcurrencyLeases []ConcurrencyLease

	// Idempotency (set during auth, written in response)
	IdempotencyKey      string // scoped Redis key for idempotency
	IdempotencyBodyHash string // SHA256[:16] of request body

	// Reservations (set during auth/providerctl, settled in response)
	BudgetReservations    []BudgetReservation
	RateLimitReservations []RateLimitReservation
	PolicyDecisions       []PolicyDecision

	// EstimatedTotal is the estimated total token usage written by the
	// rate-limit evaluator at admission time. The post-process TPM corrector
	// uses (TotalTokens - EstimatedTotal) to apply a delta against every
	// RateLimitReservation whose Metric == "tpm".
	EstimatedTotal int
	// EstimatedInputTokens is the admission-time prompt estimate used for
	// provider context-window filtering. It is intentionally separate from
	// EstimatedTotal: the latter is a TPM reservation heuristic that estimates
	// only part of the likely output and is not a safe context-capacity bound.
	EstimatedInputTokens int
	// EstimatedOutputBudget is the client-requested output ceiling used for
	// context admission. Zero means the client omitted an output ceiling; in
	// that case context admission checks the estimated input by itself rather
	// than inventing a provider default that is absent from runtime metadata.
	EstimatedOutputBudget int

	// Response (set after upstream returns)
	ResponseBody      []byte // cached for idempotency write-back
	UpstreamErrorBody string // raw error body from provider, stored for error_event emission
	StatusCode        int
	InputTokens       int
	OutputTokens      int
	TotalTokens       int
	// ProviderUsage is the request-level provider usage evidence shared by
	// streaming and non-streaming parsers. It stays independent from the final
	// token projection above so evidence hashes expose projection regressions.
	ProviderUsage *ProviderUsageSnapshot
	// SSETerminalUsage is the provider-reported terminal cumulative snapshot
	// captured before it is merged into the core token fields above. Keeping
	// this independent evidence until terminal event construction lets the
	// emitter detect a parser/downstream regression where a reported fresh
	// input value disappears from the actual UsageEvent projection.
	SSETerminalUsage *SSETerminalUsageSnapshot
	// SSETerminalFrameSeen distinguishes a normal Anthropic message_stop
	// without complete usage from a connection that ended before the logical
	// terminal frame. Both require fallback metering, but they page different
	// owners and must not be collapsed in reconciliation analytics.
	SSETerminalFrameSeen bool
	// SSEInvalidCoreUsageFields carries parser validity across Anthropic
	// message_start and one or more message_delta snapshots. Omitted fields
	// preserve the prior validity state; an explicit valid value clears it.
	// The concrete bit assignments are parser-internal.
	SSEInvalidCoreUsageFields uint8

	// Phase B #90 (2026-05-21): removed canonical cache / reasoning / audio
	// / cache_write_ttl int / string fields. All those values now live in
	// the TokenExtras / VendorExtras maps below — accessed via the
	// SetTokenExtra / TokenExtra / SetVendorExtra helpers. UsageEvent emit
	// path reads the maps directly; no canonical-to-map projection.

	// TokenExtras / VendorExtras carry vendor-specific breakdown fields that
	// the adapter pushes directly (vendor-raw key names, no gateway
	// normalization). Surface on UsageEvent.{TokenExtras,VendorExtras} maps
	// at emit time. BUG-16 schema refactor (2026-05-21).
	//   - TokenExtras:  int64 counts (cache TTL buckets, Predicted Outputs,
	//                   modality breakdown, web_search_requests, etc.,
	//                   plus canonical-named keys: cache_hit_tokens /
	//                   cache_write_tokens / cache_miss_tokens /
	//                   reasoning_tokens / audio_input_tokens /
	//                   audio_output_tokens)
	//   - VendorExtras: string metadata (service_tier, system_fingerprint,
	//                   model_version, stop_sequence) plus gateway-owned
	//                   requested/effective image dimension facts
	TokenExtras  map[string]int64
	VendorExtras map[string]string
	// Phase B #90 (2026-05-21): CacheWriteTTL canonical field removed.
	// The cache_control.ttl string from inbound request body is now stored
	// in rc.VendorExtras["cache_write_ttl"] via decoder.go SetVendorExtra.
	// Semantic unchanged: opaque pass-through, downstream consumer maps to
	// tariff_dimensions. Adding new TTL bucket = INSERT row, zero gateway
	// changes. Spec: docs/superpowers/specs/2026-05-10-cache-write-ttl-design.md.

	SSEOutputChars int // accumulated output text chars for fallback estimation (streaming only)
	// SSEToolCallCount is the deduplicated count of streamed tool calls seen
	// on OpenAI-wire streams (delta.tool_calls, keyed by choice/tool index).
	// new-api port (2026-10-15): the fallback output estimate adds 7 tokens
	// per call — arguments text is covered by SSEOutputText, this covers the
	// per-call framing (name/index fields) the text estimate cannot see.
	SSEToolCallCount int
	// SSESeenToolCalls dedupes streamed tool-call fragments: providers emit
	// one delta per argument fragment sharing the same index; only the first
	// fragment (carrying the name, or a new index) counts as a new call.
	SSESeenToolCalls map[string]struct{}
	// SSEOutputText holds a bounded copy of streamed assistant text (content +
	// reasoning/thinking) so truncated streams can byte/4-estimate from text
	// length (token_source=estimated) when provider usage is missing.
	// []byte so per-frame appends are amortized O(1) — the old string +=
	// concatenation re-copied the whole sample every frame (O(n²) total).
	SSEOutputText []byte

	// SSECapture is the PR-2 (2026-05-25) SSE Hybrid accumulator. Non-nil
	// for SSE requests when raw_body_sse_mode=hybrid. Every per-frame
	// emit appends here instead of emitting a per-frame RawBodyEvent;
	// at stream end the gateway emits ONE aggregate event per side
	// (upstream + client), plus N frame_ref events on failure paths
	// for per-frame timing reconstruction. See SSECapture doc for the
	// 500× volume reduction math vs the legacy per-frame mode.
	SSECapture *SSECapture

	// LifecycleState marks where in the 8-state lifecycle the request
	// currently sits. M1 (this commit): field exists but transitions are
	// not yet wired into the pipeline — DeriveExitReason uses it when
	// populated and falls back to the legacy FailureStage / DisconnectStage
	// derivation otherwise. M2 will add explicit setter calls at each
	// pipeline boundary.
	// Spec: docs/2026-05-15-stream-lifecycle-and-exit-reason-design.md §2
	LifecycleState LifecycleState

	// Trace
	Trace ModuleTrace

	// Event collection
	RequestMethod          string
	RequestQuotaSettlement string
	EventDecisionSteps     []RequestEventDecisionStep
	EventAttempts          []RequestEventAttempt
	EventAlerts            []RequestEventAlert
	FailureStage           string
	FailureType            string
	FailureCode            string
	FailureMessage         string
	FailureErrorSource     string
	FailureUpstreamStatus  int
	FailureDisconnect      bool
	FailureReason          string
	// BUG-10 (2026-05-21): structured pre-upstream rejection attrs.
	// Set by dispatch.handlePlannerError from PlannerError.Attrs +
	// the surrounding decision context (reason / filtered_by / model).
	// Builder copies into RequestEventError.RejectAttrs.
	FailureRejectAttrs  map[string]any
	PanicValue          string
	PanicStack          string
	RequestEventEmitted bool
}

// ModuleTrace records per-layer timing in microseconds.
// Design ref: 网关功能清单 #52 — ModuleTrace 收集
type ModuleTrace struct {
	IngressUs     int64 `json:"ingress_us,omitempty"`      // protocol parse
	AuthUs        int64 `json:"auth_us,omitempty"`         // auth chain
	RoutingUs     int64 `json:"routing_us,omitempty"`      // planner.Plan
	FlowControlUs int64 `json:"flow_control_us,omitempty"` // gate checks
	AdaptUs       int64 `json:"adapt_us,omitempty"`        // adapter.BuildRequest
	ForwardUs     int64 `json:"forward_us,omitempty"`      // HTTP round-trip
	ResponseUs    int64 `json:"response_us,omitempty"`     // response processing
	DispatchUs    int64 `json:"dispatch_us,omitempty"`     // total dispatch (③-⑥)
}

// PolicyMatchSet stores the request-scoped, runtime-materialized policy slices
// that were actually matched for this request during auth. They are cached on
// the RequestContext so later stages observe the same policy set even if the
// RequestContext accumulates more fields (for example ProviderID after routing).
type PolicyMatchSet struct {
	Resolved    bool
	RateLimit   []EffectivePolicy
	Concurrency []EffectivePolicy
}

// RawBodyCaptureDecider is the per-request runtime policy contract used by
// the observe emitters. It lives in model to avoid an import cycle between
// ingress/request_context and observe/raw_body_capture_policy.
type RawBodyCaptureDecider interface {
	ShouldCapture(kind RawBodyCaptureKind, rc *RequestContext, path string, status int) bool
	GuaranteedCapture(kind RawBodyCaptureKind, rc *RequestContext, path string, status int) bool
	CapturePolicyID() string
	RetentionClass() string
	TenantLabelKey() string
}

// NewRequestContext creates a new context with generated ID and deadline.
func NewRequestContext(timeoutMs int) *RequestContext {
	rc := rcPool.Get().(*RequestContext)
	rc.Reset(timeoutMs)
	return rc
}

// ReleaseRequestContext returns rc to the pool. Call once all goroutines
// that hold a reference to rc have finished (including postProcess).
func ReleaseRequestContext(rc *RequestContext) {
	rcPool.Put(rc)
}

var rcPool = sync.Pool{New: func() any { return &RequestContext{} }}

// Reset clears all fields and re-initialises the RequestContext for a new request.
func (rc *RequestContext) Reset(timeoutMs int) {
	now := time.Now()
	*rc = RequestContext{
		RequestID: uuid.New().String(),
		StartTime: now,
		Deadline:  now.Add(time.Duration(timeoutMs) * time.Millisecond),
	}
}

// GateAssertion modes (G7 / ADR-0010 first layer). An absent / empty Mode
// is treated as warn — fail-open by default; enforce must always be an
// explicit, deliberate publish (risk R4: assertion data landing before
// keymeta backfill must observe, not reject).
const (
	GateAssertionModeWarn    = "warn"
	GateAssertionModeEnforce = "enforce"
)

// GateAssertion is a per-gate product assertion: "this ingress gate serves
// these products". Pattern is the decoder's static registration pattern
// (e.g. "POST /api/coding/paas/v4/chat/completions" — the exact string
// handed to ServeMux, never a runtime-parsed path). Products is the SET of
// product_ids allowed through the gate — shared gates like /v1/messages
// legitimately carry several products (risk R2: collapsing a shared gate
// to a single product would 403 whole classes of legal traffic). Mode
// selects warn (observe only) vs enforce (403 on mismatch, still subject
// to the global GATEWAY_PRODUCT_CONTEXT_ENFORCE deploy gate).
//
// Consumers must treat the struct as immutable after stamping.
type GateAssertion struct {
	Pattern  string
	Products []string
	Mode     string
}

const ProductRouteMaxSegmentIDs = 32

// ExtractProductRouteScope materializes the route_graph dimensions from
// KeyMeta.ScopeAttrs after authentication. The request body EndUser is
// deliberately ignored; user_id here must be publisher/billing supplied.
func (rc *RequestContext) ExtractProductRouteScope() error {
	if rc == nil {
		return nil
	}
	rc.ProductID = strings.TrimSpace(rc.ScopeAttrs["product_id"])
	rc.UserID = strings.TrimSpace(rc.ScopeAttrs["user_id"])
	rc.ClientCompat = strings.TrimSpace(rc.ScopeAttrs["client_compat"])
	if rc.ClientCompat == "" {
		rc.ClientCompat = "all"
	}
	rc.ProductRouteTesting = strings.EqualFold(strings.TrimSpace(rc.ScopeAttrs["ops.route_graph_testing"]), "true")

	segments, err := parseProductRouteSegmentIDs(rc.ScopeAttrs["segment_ids"])
	if err != nil {
		return err
	}
	rc.SegmentIDs = segments
	return nil
}

func parseProductRouteSegmentIDs(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > ProductRouteMaxSegmentIDs {
		return nil, fmt.Errorf("segment_ids count %d exceeds max %d", len(parts), ProductRouteMaxSegmentIDs)
	}
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			return nil, fmt.Errorf("segment_ids contains empty segment")
		}
		for _, r := range part {
			if !productRouteSegmentRuneOK(r) {
				return nil, fmt.Errorf("segment_id %q contains unsupported character %q", part, r)
			}
		}
		out = append(out, part)
	}
	return out, nil
}

func productRouteSegmentRuneOK(r rune) bool {
	return (r >= 'a' && r <= 'z') ||
		(r >= 'A' && r <= 'Z') ||
		(r >= '0' && r <= '9') ||
		r == '.' || r == '_' || r == ':' || r == '-'
}

// TokenExtra returns rc.TokenExtras[key] safely (0 when rc / map nil).
// Phase B #90 (2026-05-21) — helper for migration from canonical fields
// (rc.CacheHitTokens etc.) to map-based access.
func (rc *RequestContext) TokenExtra(key string) int64 {
	if rc == nil || rc.TokenExtras == nil {
		return 0
	}
	return rc.TokenExtras[key]
}

// SetTokenExtra assigns rc.TokenExtras[key]=value, lazily allocating the
// map and deleting the entry when value is 0 (keeps the emit-side map
// compact). Phase B #90 (2026-05-21).
func (rc *RequestContext) SetTokenExtra(key string, value int64) {
	if rc == nil {
		return
	}
	if value == 0 {
		if rc.TokenExtras != nil {
			delete(rc.TokenExtras, key)
		}
		return
	}
	if rc.TokenExtras == nil {
		rc.TokenExtras = make(map[string]int64, 8)
	}
	rc.TokenExtras[key] = value
}

// AddTokenExtra accumulates value onto rc.TokenExtras[key] (for SSE
// accumulators that increment per chunk). Negative results clamp to 0.
// Phase B #90 (2026-05-21).
func (rc *RequestContext) AddTokenExtra(key string, delta int64) {
	if rc == nil || delta == 0 {
		return
	}
	if rc.TokenExtras == nil {
		rc.TokenExtras = make(map[string]int64, 8)
	}
	v := rc.TokenExtras[key] + delta
	if v <= 0 {
		delete(rc.TokenExtras, key)
		return
	}
	rc.TokenExtras[key] = v
}

// SetVendorExtra assigns rc.VendorExtras[key]=value, lazily allocating
// and deleting on empty. Phase B #90 (2026-05-21).
func (rc *RequestContext) SetVendorExtra(key, value string) {
	if rc == nil {
		return
	}
	if value == "" {
		if rc.VendorExtras != nil {
			delete(rc.VendorExtras, key)
		}
		return
	}
	if rc.VendorExtras == nil {
		rc.VendorExtras = make(map[string]string, 4)
	}
	rc.VendorExtras[key] = value
}

// AppendFallbackReason sets FallbackReason (scalar) and appends to
// FallbackReasonChain. Empty reason is a no-op: callers that want to
// clear the scalar on first-attempt success keep assigning ""
// directly — the chain is append-only and reset only via Reset().
// Nil receiver is tolerated to match other helper conventions.
// Audit [F][2] 2026-05-24.
func (rc *RequestContext) AppendFallbackReason(reason string) {
	if rc == nil || reason == "" {
		return
	}
	rc.FallbackReason = reason
	rc.FallbackReasonChain = append(rc.FallbackReasonChain, reason)
}

// RemainingMs returns milliseconds until deadline.
func (rc *RequestContext) RemainingMs() int64 {
	return time.Until(rc.Deadline).Milliseconds()
}

func (rc *RequestContext) AddDecisionStep(stage, component, stepCode, result, detail string, priority EventPriority, attrs map[string]any) {
	if rc == nil {
		return
	}
	rc.EventDecisionSteps = append(rc.EventDecisionSteps, RequestEventDecisionStep{
		Stage:      stage,
		Component:  component,
		StepCode:   stepCode,
		Result:     result,
		Detail:     detail,
		Priority:   priority,
		RecordedAt: time.Now().UnixNano(),
		Attributes: cloneAnyMap(attrs),
	})
}

func (rc *RequestContext) AddAttempt(plan AttemptPlan, attemptIndex int, result *UpstreamResult, endReason string) {
	if rc == nil {
		return
	}
	attempt := RequestEventAttempt{
		AttemptIndex:     attemptIndex,
		ProviderID:       plan.ProviderID,
		UpstreamModel:    plan.UpstreamModel,
		UpstreamKeyID:    plan.KeyID,
		UpstreamKeyAlias: plan.KeyAlias,
		// F3: promote ResolvedApiType to a typed field so consumers can
		// answer "which binding did attempt N use" without parsing the
		// Attributes map. Attributes copy retained for back-compat / debug.
		ResolvedApiType: plan.ResolvedApiType,
		// G4 P1 (R9): per-attempt adapter bundle + pre-normalization vendor
		// protocol. Multi-binding providers can fall back across bindings
		// mid-request, so the request-level fields alone can't describe
		// every hop.
		AdapterBundle:  outboundSpecField(plan.OutboundSpec, "adapter_bundle"),
		LegacyProtocol: outboundSpecField(plan.OutboundSpec, "legacy_protocol"),
		Priority:       plan.Priority,
		EndReason:      endReason,
		TTFBMs:         rc.TTFBMs,
		RecordedAt:     time.Now().UnixNano(),
		Attributes: map[string]any{
			"logical_model":      plan.LogicalModel,
			"resolved_api_type":  plan.ResolvedApiType,
			"binding_name":       outboundSpecField(plan.OutboundSpec, "binding_name"),
			"outbound_protocol":  outboundSpecField(plan.OutboundSpec, "outbound_protocol"),
			"outbound_path_root": outboundSpecField(plan.OutboundSpec, "path_prefix"),
		},
	}
	if result != nil {
		if result.Success {
			attempt.Status = "success"
		} else {
			attempt.Status = "failure"
		}
		if IsClientCancellationResult(result) {
			// The 499 lives on RequestEvent.Usage as the downstream-facing
			// Gateway status. This per-attempt field represents upstream HTTP
			// evidence, and no provider response exists on client cancellation.
			attempt.StatusCode = 0
		} else {
			attempt.StatusCode = result.StatusCode
		}
		attempt.RetryAfterMs = result.RetryAfterMs
		attempt.LatencyMs = result.Latency.Milliseconds()
		attempt.ShouldFallback = result.ShouldFallback()
		attempt.Streamed = result.Streamed
		// PR-22S.4: lift the per-bundle structured classification onto
		// the attempt record so consumers don't have to re-normalize.
		// Only carries data on failures (Success=true means "no error to
		// classify" — defend against an upstream that left Normalized
		// non-nil despite Success).
		if !result.Success && result.Normalized != nil {
			attempt.ErrorClass = string(result.Normalized.Class)
			attempt.ErrorScope = string(result.Normalized.Scope)
			attempt.ProviderCode = result.Normalized.ProviderCode
			attempt.ProviderType = result.Normalized.ProviderType
		}
		// PR-22AA: on failure, expose the upstream URL + a masked API
		// key fingerprint so operators can answer "is the URL right?
		// is the key right?" without grepping configs or hitting KMS.
		// Empty fields when source plan didn't carry them.
		if !result.Success {
			attempt.UpstreamURL = plan.EffectiveBaseURL()
			attempt.UpstreamAPIKeyMasked = MaskAPIKey(plan.APIKey)
		}
	}
	if rc.UpstreamRequestID != "" {
		attempt.UpstreamRequestID = rc.UpstreamRequestID
	}
	attempt.UpstreamCorrelationID = rc.UpstreamCorrelationID
	attempt.UpstreamCorrelationMode = rc.UpstreamCorrelationMode
	attempt.UpstreamStarted = rc.UpstreamStarted
	attempt.ResponseStarted = rc.ResponseStarted
	if rc.ResponseID != "" {
		attempt.UpstreamResponseID = rc.ResponseID
	}
	if len(rc.ProviderResponseHeaders) > 0 {
		attempt.ProviderResponseHeaders = cloneStringMap(rc.ProviderResponseHeaders)
	}
	if rc.FallbackReason != "" {
		attempt.Attributes["fallback_reason"] = rc.FallbackReason
	}
	rc.EventAttempts = append(rc.EventAttempts, attempt)
}

// ResetUpstreamAttemptIdentity clears response identity and timing owned by the
// previous real upstream call. Executor calls it immediately before the next
// transport invocation, after the previous attempt has been copied into
// EventAttempts. Without this boundary a fallback response that omits one
// identifier can silently inherit it from the failed provider and poison
// reconciliation; stale TTFB/Retry-After would similarly mislabel the attempt.
// MarkProviderFieldSources stamps per-side provenance when the request
// already carries provider-authoritative totals. Empty field sources
// inherit TokenSource; setting them here keeps field-level settlement
// from treating a provider prompt as estimated.
func (rc *RequestContext) MarkProviderFieldSources() {
	if rc == nil || rc.TokenSource != "provider" {
		return
	}
	if rc.InputTokenSource == "" {
		rc.InputTokenSource = "provider"
	}
	if rc.OutputTokenSource == "" {
		rc.OutputTokenSource = "provider"
	}
}

func (rc *RequestContext) ResetUpstreamAttemptIdentity() {
	if rc == nil {
		return
	}
	rc.UpstreamRequestID = ""
	rc.UpstreamCorrelationID = ""
	rc.UpstreamCorrelationMode = ""
	rc.UpstreamStarted = false
	rc.ResponseStarted = false
	rc.ResponseID = ""
	rc.ProviderResponseHeaders = nil
	rc.TTFBMs = 0
	rc.UpstreamRetryAfterMs = 0
}

// FinalizeLastAttemptIdentity patches response-layer identity onto the most
// recent real upstream attempt. Non-streaming adapters parse response IDs only
// after Executor has recorded the successful attempt, so a deferred finalizer
// in Responder closes that ordering gap without mutating older attempts.
func (rc *RequestContext) FinalizeLastAttemptIdentity() {
	if rc == nil || len(rc.EventAttempts) == 0 {
		return
	}
	attempt := &rc.EventAttempts[len(rc.EventAttempts)-1]
	if rc.UpstreamRequestID != "" {
		attempt.UpstreamRequestID = rc.UpstreamRequestID
	}
	attempt.UpstreamCorrelationID = rc.UpstreamCorrelationID
	attempt.UpstreamCorrelationMode = rc.UpstreamCorrelationMode
	attempt.UpstreamStarted = rc.UpstreamStarted
	attempt.ResponseStarted = rc.ResponseStarted
	if rc.ResponseID != "" {
		attempt.UpstreamResponseID = rc.ResponseID
	}
	if len(rc.ProviderResponseHeaders) > 0 {
		attempt.ProviderResponseHeaders = cloneStringMap(rc.ProviderResponseHeaders)
	}
}

func outboundSpecField(spec *OutboundSpec, field string) string {
	if spec == nil {
		return ""
	}
	switch field {
	case "binding_name":
		return spec.BindingName
	case "outbound_protocol":
		return spec.OutboundProtocol
	case "path_prefix":
		return spec.PathPrefix
	case "adapter_bundle":
		return spec.AdapterBundle
	case "legacy_protocol":
		return spec.LegacyProtocol
	default:
		return ""
	}
}

func (rc *RequestContext) AddAlert(stage, typ, code, severity, message string, attrs map[string]any) {
	if rc == nil {
		return
	}
	rc.EventAlerts = append(rc.EventAlerts, RequestEventAlert{
		Stage:      stage,
		Type:       typ,
		Code:       code,
		Severity:   severity,
		Message:    message,
		RecordedAt: time.Now().UnixNano(),
		Attributes: cloneAnyMap(attrs),
	})
}

func (rc *RequestContext) AddRawBodyRef(ref RawBodyRef) {
	if rc == nil || ref.EventID == "" {
		return
	}
	rc.RawBodyRefs = append(rc.RawBodyRefs, ref)
}

func (rc *RequestContext) MarkFailure(stage, typ, code, message string, statusCode int) {
	if rc == nil {
		return
	}
	if stage != "" {
		rc.FailureStage = stage
	}
	if typ != "" {
		rc.FailureType = typ
	}
	if code != "" {
		rc.FailureCode = code
	}
	if message != "" {
		rc.FailureMessage = message
	}
	if stage == "client" {
		// A downstream 499 is not an upstream HTTP status. Clear any prior
		// attempt's value so the terminal event cannot present it as provider
		// response evidence.
		rc.FailureUpstreamStatus = 0
	} else if statusCode > 0 {
		rc.FailureUpstreamStatus = statusCode
	}
	rc.FailureErrorSource = classifyFailureErrorSource(stage, statusCode)
	// Single observability收口 for ~36 fail-decision call sites across
	// ingress / auth / routing / dispatch / executor / response /
	// upstream / sse_transport. Without this the only place fail_code +
	// fail_stage reach slog is the request_end log at handler exit —
	// too late if a long-running SSE crashes mid-stream, and missing the
	// stage-specific rc-context (provider / upstream_key / requested_model)
	// that triage actually needs at the moment of the decision.
	//
	// Message field intentionally NOT logged: callers pass raw err.Error()
	// / apiErr.Message / upstream response body fragments which may carry
	// paths, internal IDs, or content snippets — code + type + statusCode
	// already identify the failure class without leaking content.
	//
	// rc-context fields read at decision time: ProviderID / UpstreamModel /
	// UpstreamKeyID may be empty for early-stage failures (ingress / auth)
	// — slog omits empty values implicitly via the omitempty-friendly slog
	// keyvalue list, so noise stays bounded.
	slog.Warn("request rejected",
		"request_id", rc.RequestID,
		"client_request_id", rc.ClientRequestID,
		"key_id", rc.KeyID,
		"stage", stage,
		"type", typ,
		"code", code,
		"status", statusCode,
		"requested_model", rc.Model,
		"provider_id", rc.ProviderID,
		"upstream_model", rc.UpstreamModel,
		"upstream_key_id", rc.UpstreamKeyID,
	)
}

func (rc *RequestContext) MarkDisconnect(reason string) {
	if rc == nil {
		return
	}
	rc.FailureDisconnect = true
	if reason != "" {
		rc.FailureReason = reason
	}
}

func (rc *RequestContext) MarkPanic(v any, stack string) {
	if rc == nil {
		return
	}
	rc.PanicValue = fmt.Sprint(v)
	rc.PanicStack = stack
	rc.MarkFailure("panic", "panic", "panic", rc.PanicValue, 500)
}

func (rc *RequestContext) ClearFailure() {
	if rc == nil {
		return
	}
	rc.FailureStage = ""
	rc.FailureType = ""
	rc.FailureCode = ""
	rc.FailureMessage = ""
	rc.FailureErrorSource = ""
	rc.FailureUpstreamStatus = 0
	rc.FailureDisconnect = false
	rc.FailureReason = ""
}

func classifyFailureErrorSource(stage string, statusCode int) string {
	switch stage {
	case "client":
		return "client"
	case "upstream", "response":
		if statusCode > 0 {
			return "upstream"
		}
	case "ingress", "auth", "admission", "routing", "flow_control":
		return "gateway_admission"
	case "dispatch", "panic":
		return "gateway"
	}
	return ""
}

func cloneAnyMap(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
