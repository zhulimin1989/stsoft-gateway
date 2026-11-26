package model

// EventPriority labels event severity for downstream alert routing.
// Retained after Phase 7B (2026-05-24) because OpsEvent + RequestEvent
// alerts still reference these levels — ProcessEvent retirement only
// removed the per-stage sampling use.
type EventPriority string

const (
	EventPriorityCritical EventPriority = "critical"
	EventPriorityNormal   EventPriority = "normal"
	EventPriorityDetail   EventPriority = "detail"
)

// Event envelope identifiers — the wire-schema version + event-type
// pair downstream consumers strict-validate before parsing structured
// fields. Added 2026-05-21 (audit doc P0-1) to close the
// `event_type_missing` gap billing's strict consumer reported.
//
// Versioning rules — see docs/event-schema-evolution.md for the
// authoritative spec (MINOR vs MAJOR criteria, the canonical→map
// dual-write requirement, version-bump checklist, and the per-event
// version log). Summary:
//   - MINOR = backward-compatible (add omitempty field / add map key /
//     canonical→map migration with one MINOR dual-write phase).
//   - MAJOR = breaking (remove/rename canonical field, change JSON type,
//     change semantics). UsageEvent jumped straight to v2 in 2026-05-21
//     (BUG-16) when 6 cache/reasoning/audio fields collapsed into
//     TokenExtras without the dual-write phase — v1 consumers now miss
//     those fields. Don't repeat that: ALWAYS run dual-write for
//     canonical→map migrations.
//
// Audit Phase 7B (2026-05-24): ErrorEventVersion / ProcessEventVersion
// removed — those event types retired. RequestEvent.Error + Decision +
// OpsEvent absorb the content.
const (
	UsageEventType    = "usage"
	UsageEventVersion = "v2"
)

// Usage evidence sources describe where the concrete counters in a
// UsageEvent came from. They intentionally do not encode customer billing
// policy. Evidence status may open an internal provider-reconciliation case,
// but MUST NOT by itself delay customer settlement, hold funds, or restrict an
// account. Pricing completeness is a downstream decision made from the
// projected counters and the applicable tariff.
const (
	UsageEvidenceSourceProviderTerminal = "provider_terminal"
	UsageEvidenceSourceProviderResponse = "provider_response"
	UsageEvidenceSourceGatewayEstimate  = "gateway_estimate"
	UsageEvidenceSourceGatewayObserved  = "gateway_observed"
	UsageEvidenceSourceUnknown          = "unknown"

	UsageEvidenceStatusComplete   = "complete"
	UsageEvidenceStatusPartial    = "partial"
	UsageEvidenceStatusMissing    = "missing"
	UsageEvidenceStatusInvalid    = "invalid"
	UsageEvidenceStatusUnverified = "unverified"
)

// UsageEvidence is the immutable provenance projection for one UsageEvent.
// It is always present on newly emitted v2 events. Historical events that do
// not carry usage_evidence MUST be interpreted as unknown/incomplete, never as
// complete provider evidence. This status describes audit quality, not whether
// the UsageEvent's numeric metering projection exists or may be customer-billed.
type UsageEvidence struct {
	Source            string   `json:"source"`
	Status            string   `json:"status"`
	Protocol          string   `json:"protocol"`
	TerminalFrameSeen bool     `json:"terminal_frame_seen"`
	DimensionsPresent []string `json:"dimensions_present"`
}

// EventMinSupportedVersionHeader is the Kafka message header carrying the
// minimum decoder version a consumer must implement to parse this event
// safely. Consumers compare their highest supported version against this
// floor and skip / dead-letter the message when the floor is above their
// capability. Without it, a producer pushing v3 to a v2 decoder silently
// crashes instead of degrading gracefully. Added 2026-05-24 per audit §7.
const EventMinSupportedVersionHeader = "gateway-event-min-supported-version"

// Per-event MinSupportedVersion floors. Bumped only when removing a
// canonical field or changing semantics in a way prior decoders cannot
// tolerate — MINOR additions do NOT raise the floor. Today each floor
// equals the current EventVersion since no event has shipped a
// forward-compat shim yet; the constants are surfaced so wire headers
// stay declarative rather than scattered string literals.
const (
	UsageEventMinSupportedVersion = UsageEventVersion
)

// UsageEvent is the billing / metering projection emitted after each request.
//
// Field ownership (audit Phase 5, 2026-05-24): only fields that billing
// or cost-attribution consumers actually need. Routing decisions, failure
// details, module trace, audit metadata all live on RequestEvent (join by
// request_id). Adding fields here requires a documented billing consumer.
//
// Spec: docs/2026-05-22-event-system-master-design.md §7 / §10.3
// Design: docs/2026-05-24-event-field-audit.md §2
type UsageEvent struct {
	// ── Event envelope ──────────────────────────────────────
	// EventType / Version are the strict validation key the consumer
	// dispatches on before parsing structured fields. Both required on
	// the wire (no omitempty).
	EventType string `json:"event_type"`
	Version   string `json:"version"`

	// ── Event identity ──────────────────────────────────────
	EventID   string `json:"event_id"`
	RequestID string `json:"request_id"`
	Ts        int64  `json:"ts"` // Unix nanoseconds

	// ── Attribution ─────────────────────────────────────────
	KeyID    string  `json:"key_id"`
	APIKeyID *string `json:"api_key_id"` // nil only when no authenticated API-key ID is available

	// UsageEvent v2 compatibility tombstones. Playground internal-service
	// attribution was retired, so new events leave these empty; keep the wire
	// fields until the v2 contract itself is retired.
	VirtualKeyID string `json:"virtual_key_id,omitempty"`
	AuthType     string `json:"auth_type,omitempty"`
	Source       string `json:"source,omitempty"`
	Service      string `json:"service,omitempty"`
	UserID       string `json:"user_id,omitempty"`
	TenantID     string `json:"tenant_id,omitempty"`
	EndUser      string `json:"end_user,omitempty"` // end-user-attributed billing

	// ── Business context ────────────────────────────────────
	Metadata map[string]string `json:"metadata,omitempty"` // user-passed KV tags
	Tags     []string          `json:"tags,omitempty"`     // structured tag array

	// ── Scope labels ────────────────────────────────────────
	// Mirror of rc.ScopeAttrs (publisher-supplied business dimensions:
	// tenant_id / workspace_id / app_id / region / usr.* / ops.* / ...)
	// PLUS rc.TraceID surfaced under "trace_id" for distributed-trace
	// join with external OTEL / Tempo / Jaeger systems.
	Labels map[string]string `json:"labels,omitempty"`

	// ── Billing dimensions ──────────────────────────────────
	CallType        string `json:"call_type"` // chat / embedding / image_generation / tts — drives the price table family
	Model           string `json:"model"`
	Provider        string `json:"provider"`
	UpstreamModel   string `json:"upstream_model"`
	ResolvedApiType string `json:"resolved_api_type,omitempty"` // multi-binding cost attribution
	HasVision       bool   `json:"has_vision,omitempty"`        // some providers price vision tokens differently

	// ── Token metering (§10.3 core) ─────────────────────────
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	// TokenSource ∈ {"provider", "estimated", "estimated_tokenizer"(legacy),
	// "image_count", "video_task"}.
	//   - "provider":            counts projected from an upstream usage block.
	//                            UsageEvidence independently describes wire
	//                            presence/audit quality; a partial verdict does
	//                            not erase the projected numeric facts. Conservative
	//                            non-monotonic clamps still retain this source and
	//                            open an internal reconciliation case.
	//   - "estimated":           bytes/4 when upstream omitted usage. NOT safe to
	//                            bill customers; Billing keeps CUSTOMER_PROTECTIVE_ZERO
	//                            / gateway quota rolls back on stream_mid estimated.
	//   - "estimated_tokenizer": legacy label from the removed tiktoken path;
	//                            gateway no longer emits it (OpenAI BPE does not
	//                            cover Chinese / non-OpenAI models). Readers may
	//                            still see it on historical events.
	//   - "image_count":         ADR-0013 image generation — metered per produced
	//                            image (TokenExtras["image_count"]), token counts 0.
	//   - "video_task":          ADR-0017 video job events — observational, token
	//                            counts 0; billing settles at the succeeded poll
	//                            (video_count etc. extras from the job subsystem).
	TokenSource string `json:"token_source"`
	// InputTokenSource / OutputTokenSource carry field-level provenance
	// (2026-10-15): TokenSource is the worst-case label, so a stream-
	// interrupted estimate flattens to "estimated" even when the prompt side
	// is deterministic. Values per field: "provider" (seen from upstream),
	// "estimated_local" (exact full text in hand — request prompt or complete
	// non-stream body — family-weighted local count), "estimated" (partial
	// text / raw-byte estimate). Empty means "same as token_source". Billing
	// may settle input independently under partial_settled_estimated_output.
	InputTokenSource  string `json:"input_token_source,omitempty"`
	OutputTokenSource string `json:"output_token_source,omitempty"`
	// EstimatedTotal is the admission-time estimate (prompt_tokens + max_tokens
	// or similar). Fallback when provider usage is unavailable.
	EstimatedTotal int `json:"estimated_total_tokens,omitempty"`
	// TokenExtras carries ALL vendor-specific token counts: cache (hit/write/
	// miss/TTL buckets), reasoning, audio, OpenAI Predicted Outputs, Gemini
	// modality breakdown, Anthropic web_search/code_exec counts. Gateway does
	// NOT normalize field names — passes through with vendor-prefixed keys.
	TokenExtras map[string]int64 `json:"token_extras,omitempty"`
	// VendorExtras carries string-valued vendor metadata (service_tier,
	// system_fingerprint, model_version, stop_sequence, cache_write_ttl) and
	// gateway-owned requested/effective image dimension facts.
	VendorExtras map[string]string `json:"vendor_extras,omitempty"`

	// ── Settlement (§10.3 core) ─────────────────────────────
	// QuotaSettlement = "settled" / "rollback" / "pending" / "skipped" /
	// "skipped_due_to_failure". Per-policy bindings live on RequestEvent
	// for audit; UsageEvent only carries the aggregate verdict.
	QuotaSettlement string `json:"quota_settlement,omitempty"`
	// UsageSemantic is the outbound protocol family that produced the
	// usage numbers (openai_chat / openai_responses / anthropic / gemini / …).
	// Orthogonal to TokenSource: a Doubao or DeepSeek stream is still
	// openai_chat even when token_source=estimated. Event-only; not a PG column.
	UsageSemantic string `json:"usage_semantic,omitempty"`
	// SettlementReason explains why customer settlement used provider
	// usage, rolled back, or had nothing to charge. Event-only; not a PG column.
	// Values: final_usage_present / client_gone_after_chunks /
	// server_shutdown_after_chunks / upstream_eof_missing_usage /
	// stream_ended_estimated / no_chunks_no_usage.
	SettlementReason string `json:"settlement_reason,omitempty"`

	// ── Charge decision ─────────────────────────────────────
	Status             string `json:"status"`      // "success" / "failure"
	StatusCode         int    `json:"status_code"` // gateway HTTP status returned to client
	IsIdempotentReplay bool   `json:"is_idempotent_replay,omitempty"`

	// ── Reconciliation ──────────────────────────────────────
	UpstreamRequestID  string `json:"upstream_request_id,omitempty"`  // provider's HTTP request correlation ID
	UpstreamResponseID string `json:"upstream_response_id,omitempty"` // provider's generated response/message object ID
	// Gateway correlation is an additive reconciliation handle, not a provider
	// request id. UpstreamStarted is only true after net/http confirms the full
	// request write; ResponseStarted is true after the first response byte.
	UpstreamCorrelationID   string `json:"upstream_correlation_id,omitempty"`
	UpstreamCorrelationMode string `json:"upstream_correlation_mode,omitempty"`
	UpstreamStarted         bool   `json:"upstream_started,omitempty"`
	ResponseStarted         bool   `json:"response_started,omitempty"`
	// ProviderCredentialRef is an internal opaque credential/key identifier,
	// never the credential secret. It lets provider statement importers select
	// the correct upstream account without exposing API-key material.
	ProviderCredentialRef string `json:"provider_credential_ref,omitempty"`
	// ProviderAccountRef is the stable control-plane account identifier used
	// to reconcile provider statements across credential rotations. It must
	// never be synthesized from an API key, URL, request id, or credential id.
	ProviderAccountRef string `json:"provider_account_ref,omitempty" jsonschema_pattern:"^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$"`
	// ProducerBuildSHA is injected at image build time. ProviderUsageHash is a
	// correlation fingerprint derived from the independent request-local
	// provider snapshot, never from this final event projection. It is not an
	// ENFORCE-grade proof until Billing receives a canonical snapshot and can
	// recompute the same hash independently.
	ProducerBuildSHA  string `json:"producer_build_sha,omitempty" jsonschema_pattern:"^[0-9a-f]{40}$"`
	ProviderUsageHash string `json:"provider_usage_hash,omitempty" jsonschema_pattern:"^sha256:[0-9a-f]{64}$"`
	StreamEndReason   string `json:"stream_end_reason,omitempty"`
	// Optional-on-schema pointers preserve UsageEvent v2 MINOR compatibility
	// for historical producers. BuildUsageEvent always writes both fields on
	// new events (including an explicit false reconciliation verdict).
	// ProviderReconciliationRequired is an internal provider-evidence signal;
	// it is deliberately orthogonal to customer settlement and must not alone
	// create a balance hold, pending exposure, or account restriction.
	UsageEvidence                  *UsageEvidence `json:"usage_evidence,omitempty"`
	ProviderReconciliationRequired *bool          `json:"provider_reconciliation_required,omitempty"`
	// IsStream 让下游可以**判定**而不是**推断**请求是否流式。
	//
	// 为什么不能用 stream_end_reason 是否为空来推断：rc 级赋值分散在 12 处
	// （executor.go 重试时会主动清空、responder.go、sse_transport.go 十处），
	// "出口必非空"依赖 sse_transport 出口的那个兜底 + 所有早退路径都不带正 output，
	// 是一个每次改动都要重新审计的推断。显式布尔一次性消掉它。
	//
	// 形态与上面两个字段一致（指针 + omitempty）：这是 UsageEvent v2 的 MINOR
	// 兼容形态 —— 新增**无 omitempty 的必填字段**按 docs/event-schema-evolution.md
	// 属 MAJOR。BuildUsageEvent 恒写非 nil 指针，所以新事件即使为 false 也一定
	// 序列化该键（omitempty 对指针只看 nil）；历史事件仍允许缺失。
	//
	// ⚠️ 下游语义：缺失 ≠ false。缺失表示"旧 producer 产的事件，流式性未知"，
	// 消费方必须把它与显式 false 区分对待。
	IsStream *bool `json:"is_stream,omitempty"`

	// ── Billing time bounds ─────────────────────────────────
	// Total latency derivable from EndTime - StartTime; not stored.
	StartTime int64 `json:"start_time"` // Unix nanoseconds
	EndTime   int64 `json:"end_time"`

	// ── Extension container ─────────────────────────────────
	// Attributes is the open extension map. Prefer a structured field
	// when one applies; this exists for one-off experiments / debug-mode
	// values without needing a schema bump.
	Attributes map[string]any `json:"attributes,omitempty"`
}

// PolicyBindingFact is the consumer-side projection of one QuotaReservation.
// It tells billing where to deduct the request's usage: the (scope, scope_id,
// metric, period_id) triple plus the policy that produced the reservation
// and its per-policy settlement state.
//
// Names mirror QuotaReservation but the type is intentionally a slim
// flat struct: no Lua key paths, no usage-percent fields — the consumer
// shouldn't need to understand gateway's hot-path Redis key conventions
// to do its job.
type PolicyBindingFact struct {
	PolicyID   string `json:"policy_id"`
	Scope      string `json:"scope"`
	ScopeID    string `json:"scope_id,omitempty"`
	Metric     string `json:"metric,omitempty"`
	PeriodID   string `json:"period_id,omitempty"`
	Reserved   int    `json:"reserved,omitempty"`
	Actual     int64  `json:"actual,omitempty"`
	Settlement string `json:"settlement,omitempty"` // settle / rollback / pending / skipped
}

// Audit Phase 7B (2026-05-24): ErrorEvent type retired entirely.
// Failure detail rides RequestEvent.Error + Decision.Attempts[]; platform-
// scoped failures (auth_health / kms_retry) emit OpsEvent instead. The
// PoolKey runtime auth-degradation constants previously here
// (FailStageRuntime / ErrorTypeKeyHealth / ErrorCodeKeyAuthDegraded /
// ErrorCodeKeyRecovered) were ErrorEvent field values — now expressed via
// OpsEvent.Operation constants in OpsEvent's own definition file.
