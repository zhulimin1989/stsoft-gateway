package model

import "time"

// AttemptPlan describes one attempt to forward a request to an upstream provider.
// Produced by routing/, consumed by providerctl/ and upstream/.
type AttemptPlan struct {
	ProviderID             string
	KeyID                  string
	KeyAlias               string // human-readable alias for this key (safe to log; empty = use KeyID)
	ProviderAccountRef     string // stable provider account identity from control plane; may be empty
	BaseURL                string
	APIKey                 string // plaintext (from KeyPool, never logged)
	LogicalModel           string // platform-side model name (e.g., "gpt-4o") — for model-level rate limiting
	UpstreamModel          string // upstream provider model name (e.g., "gpt-4o-2024-08-06")
	AuthType               string // bearer / x-api-key
	CredentialSource       string
	DedicatedProviderID    string
	DedicatedUpstreamKeyID string
	DedicatedUpstream      *DedicatedUpstreamCredential
	SkipQuota              bool
	SkipProviderRateLimit  bool
	MaxOutput              int
	ContextWindow          int
	Priority               int
	RPMLimit               int    // upstream key RPM limit (0 = no limit)
	TPMLimit               int    // upstream key TPM limit (0 = no limit)
	APIVersion             string // provider-specific API version override; empty = use adapter default
	// Stream carries the decoded streaming intent for raw passthrough adapters
	// whose target URL action depends on streaming rather than a body field.
	Stream bool
	// GeminiAltSSE mirrors the inbound Gemini stream query parameter `alt=sse`.
	// It is consulted only by Gemini adapters when Stream is true.
	GeminiAltSSE bool
	// AdapterOverride was removed. Adapter bundle selection now comes from
	// the planner-stamped OutboundSpec instead of route/provider overrides.
	// AnthropicBeta carries the anthropic-beta header value (comma-separated when
	// multiple), e.g. "prompt-caching-2024-07-31,extended-cache-ttl-2025-04-11".
	// Set by control-plane per route to opt into Anthropic Messages API extensions
	// (prompt cache / computer use / PDF / 128k output / interleaved thinking 等)。
	// Empty = no header, upstream falls back to non-beta behaviour. task #98.
	AnthropicBeta string
	// ClientAnthropicBeta carries the anthropic-beta header value the inbound
	// client sent on /v1/messages (BUG-5). Set by routing.Planner from
	// rc.VendorExtras["client_anthropic_beta"] which the Anthropic decoder
	// populates. The Anthropic adapter unions it with the platform-forced
	// AnthropicBeta (above) so the final outbound header carries both
	// platform-mandated flags (always) and client-requested flags
	// (additive only — the union semantics prevent clients from removing
	// platform-forced beta features). Cross-protocol attempts (OpenAI in →
	// Anthropic up) leave this field empty because non-Anthropic decoders
	// don't read the anthropic-beta header.
	ClientAnthropicBeta string
	// IsFallback indicates this plan targets a logical model that is a
	// fallback for the originally-requested model. Set by routing.Planner
	// when expanding ModelCatalog.FallbackModels into the plan list.
	// Executor uses this to set rc.IsFallback on success and to track
	// FallbackChain transitions; observability emits actual_model and
	// fallback_chain accordingly.
	IsFallback bool

	// ----- resolved execution view -----
	// ResolvedApiType is retained for historical events/tests only. Runtime
	// routing must not use it as a protocol selector; use OutboundSpec.
	ResolvedApiType string
	// ResolvedBaseURL is retained for historical events/tests only.
	// Circuit-breaker and routing scope keys intentionally use BaseURL.
	ResolvedBaseURL string
	// OutboundSpec is the immutable planner-time description of how this
	// attempt will be sent upstream. Transport, adapter and response code use
	// this instead of inferring from provider_id or api_type. Keeping BaseURL
	// unchanged is the CB scope-key invariant.
	OutboundSpec *OutboundSpec
	// ProtocolStrategyTrace is the protocol-strategy decision for this
	// concrete binding. Executor copies it onto RequestContext when this plan
	// is attempted so RequestEvent reflects executed behavior.
	ProtocolStrategyTrace ProtocolStrategyTrace

	// ResponsesMode is the Responses-API contract this attempt runs under.
	// Derived from OutboundSpec at plan construction time. Per-attempt
	// accuracy matters because a single
	// /v1/responses request can fall back across providers with different
	// api_types — plan 0 may need Native passthrough (provider speaks
	// openai_responses) while plan 1 needs Emulated synthesis (provider
	// only speaks chat through responses_to_chat). Pre-PR-RM-B,
	// rc.ResponsesMode was set once from
	// plans[0] and stayed sticky across attempts, causing protocol-shape
	// mixing on fallback (sniff_log 20260526T1044*: two envelope sets
	// merged into one stream, missing terminal response.completed).
	//
	// Empty string means "not Responses-contract" — the inbound was
	// /v1/chat/completions or /v1/messages, this field is irrelevant.
	ResponsesMode string

	// EmitGatewayRequestID is retained for direct legacy callers/tests. New
	// planner-produced attempts use OutboundSpec.RequestCorrelationMode, which
	// is resolved from the selected ProtocolBinding and also supports a
	// provider audit-log User-Agent marker.
	//
	// Note the header name is intentionally `X-Gateway-Request-ID` (NOT the
	// generic `X-Request-ID`) to avoid collisions with the client's own
	// X-Request-ID, the upstream's own X-Request-ID, and tracing-system ids.
	EmitGatewayRequestID bool
}

// EffectiveBaseURL is the URL value log/event sites should show. Scope-keyed
// callsites (scopedCB / latency recorder / sample recorder) intentionally keep
// using BaseURL; binding path prefixes live in OutboundSpec and must not be
// folded into CB bucket identity.
func (p AttemptPlan) EffectiveBaseURL() string {
	if p.ResolvedBaseURL != "" {
		return p.ResolvedBaseURL
	}
	return p.BaseURL
}

// UpstreamResult is the structured result of an upstream call.
// Returned by Transport, consumed by dispatch for fallback decisions.
type UpstreamResult struct {
	Success                 bool
	StatusCode              int
	Body                    []byte // non-streaming only; nil for SSE
	Headers                 map[string]string
	Error                   error
	Latency                 time.Duration
	Streamed                bool  // true if SSE response was already written to client
	IsContextLengthExceeded bool  // true when upstream rejected due to context length
	RetryAfterMs            int64 // milliseconds from upstream Retry-After header (429 only); 0 = not set
	NoRetry                 bool  // true when error is local (e.g., adapter BuildRequest failed) — not retryable

	// Normalized is the structured per-bundle error breakdown. Populated
	// by transport via response.Normalize(bundle, status, headers, body)
	// when a body is available. Nil when normalization wasn't run (early
	// returns from transport, e.g. transport-level errors before HTTP
	// response). ClassifyError prefers Normalized.Class over the legacy
	// keyword-based logic; the latter remains as fallback when Normalized
	// is nil so existing call sites that synthesise UpstreamResult
	// without going through transport keep working.
	Normalized *NormalizedError
}

// ShouldFallback returns true if this result warrants trying another provider/key.
func (r *UpstreamResult) ShouldFallback() bool {
	if r.Success {
		return false
	}
	if r.Streamed {
		return false // already wrote chunks to client, can't undo
	}
	// Local build/config errors (e.g., invalid key format) are not transient — don't retry.
	if r.NoRetry {
		return false
	}
	// Context length exceeded → try a longer-context model/key via fallback routing
	if r.IsContextLengthExceeded {
		return true
	}
	// Upstream 5xx / 429 → transient, fallback.
	// Upstream 401 / 403 → this PoolKey is rejected by upstream (revoked /
	// geo-blocked / billing failure / org disabled). Cycling to another
	// PoolKey for the same logical model may succeed — see ErrClassAuthInvalidKey.
	// Client-side 401 is rejected by the auth chain before reaching dispatch,
	// so a 401 in UpstreamResult always means "upstream rejected our key",
	// never "client's API key was bad". Paired with internal/runtime/auth_health
	// runtime PoolKey degradation so we don't keep cycling a dead key.
	// Other 4xx (400 / 404 / 422 ...) stay terminal — different key won't help.
	return r.StatusCode >= 500 || r.StatusCode == 429 ||
		r.StatusCode == 401 || r.StatusCode == 403
}
