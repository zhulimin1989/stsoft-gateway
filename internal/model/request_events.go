package model

import "time"

const (
	RequestEventType    = "request"
	RequestEventVersion = "v1"
	OpsEventType        = "ops"
	OpsEventVersion     = "v1"

	// MinSupportedVersion floors for the Kafka header — see
	// EventMinSupportedVersionHeader doc in events.go for semantics.
	RequestEventMinSupportedVersion = RequestEventVersion
	OpsEventMinSupportedVersion     = OpsEventVersion
)

type RequestEvent struct {
	Version              string                `json:"version"`
	EventType            string                `json:"event_type"`
	EventID              string                `json:"event_id"`
	RequestID            string                `json:"request_id"`
	OccurredAt           time.Time             `json:"occurred_at"`
	Base                 RequestEventBase      `json:"base"`
	Request              RequestEventRequest   `json:"request"`
	Usage                RequestEventUsage     `json:"usage"`
	Error                *RequestEventError    `json:"error,omitempty"`
	Decision             RequestEventDecision  `json:"decision"`
	Alerts               []RequestEventAlert   `json:"alerts,omitempty"`
	Audit                RequestEventAudit     `json:"audit"`
	Trace                RequestEventTrace     `json:"trace"`
	RawBodyRefs          []RawBodyRef          `json:"raw_body_refs,omitempty"`
	FieldDispositionRefs []FieldDispositionRef `json:"field_disposition_refs,omitempty"`
	FieldDispositions    []FieldDisposition    `json:"field_dispositions,omitempty"`
}

type RequestEventBase struct {
	ClientRequestID string   `json:"client_request_id,omitempty"`
	KeyID           string   `json:"key_id,omitempty"`
	KeyType         string   `json:"key_type,omitempty"`
	ParentKeyID     string   `json:"parent_key_id,omitempty"`
	PolicyIDs       []string `json:"policy_ids,omitempty"`
	AppName         string   `json:"app_name,omitempty"`
	SessionID       string   `json:"session_id,omitempty"`
	EndUser         string   `json:"end_user,omitempty"`
	RequesterIP     string   `json:"requester_ip,omitempty"`
	UserAgent       string   `json:"user_agent,omitempty"`
	// Labels mirrors rc.ScopeAttrs at event-build time — same data-driven
	// business-object attribute map UsageEvent carries. Consumers reading
	// either event get the same view of "who this request belongs to"
	// without joining against KeyMeta.
	// Spec: docs/网关企业级标准_数据体系与代码差距分析_2026-05-13.md §6.4 / §10.3
	Labels map[string]string `json:"labels,omitempty"`
}

type RequestEventRequest struct {
	Method           string `json:"method,omitempty"`
	APIPath          string `json:"api_path,omitempty"`
	CallType         string `json:"call_type,omitempty"`
	InboundProtocol  string `json:"inbound_protocol,omitempty"`
	ResponseContract string `json:"response_contract,omitempty"`
	// Capability / RequestContract: binding-routing orthogonalised dimensions
	// (PR3.4). Capability is the coarse business capability (chat / embeddings
	// / rerank / count_tokens); RequestContract is the inbound API contract
	// (chat_completions / responses / anthropic_messages / gemini_generate /
	// ...). Let analytics slice traffic by capability across providers/protocols
	// without re-deriving from APIPath/sentinels. Empty on legacy/synthesized
	// events. See internal/bindingspec for the value sets.
	Capability      string `json:"capability,omitempty"`
	RequestContract string `json:"request_contract,omitempty"`
	RequestedModel  string `json:"requested_model,omitempty"`
	ServedModel     string `json:"served_model,omitempty"`
	ProviderID      string `json:"provider_id,omitempty"`
	UpstreamModel   string `json:"upstream_model,omitempty"`
	// UpstreamProtocol records the wire protocol the chosen upstream
	// speaks ("openai" / "anthropic" / "gemini" / "glm" / ...). Mirrors
	// rc.UpstreamProtocol; lets RequestEvent answer "which protocol family
	// handled this request" without joining UsageEvent. Audit Phase 3
	// (2026-05-24) — also the承接面 for ErrorEvent A-class retirement.
	UpstreamProtocol string `json:"upstream_protocol,omitempty"`
	// ResolvedApiType is the api_type the planner picked for this attempt
	// chain (e.g. "openai" / "glm" / "anthropic" / "openai_responses").
	// Mirrors rc.ExecutedApiType. For multi-binding providers (Zhipu serving
	// glm/glm_coding/anthropic-compat behind one ProviderID), slice cost
	// attribution and analytics by this field instead of ProviderID alone.
	ResolvedApiType string `json:"resolved_api_type,omitempty"`
	// AdapterBundle names the upstream adapter bundle that executed the
	// final attempt (mirrors OutboundSpec.AdapterBundle, e.g. "glm" for the
	// GLM coding line once its outbound protocol turns pure "openai").
	// LegacyProtocol records the ORIGINAL vendor protocol value when binding
	// load normalized one (bindingspec.CanonicalProtocol), preserving the
	// pre-G4 grouping key for dashboards during the migration window.
	// G4 R9 (design/G4-wire-purity-migration.md §7 commit 4): both are
	// unpopulated today — Phase 1 wires them; omitempty keeps current
	// payloads byte-identical until then.
	AdapterBundle     string `json:"adapter_bundle,omitempty"`
	LegacyProtocol    string `json:"legacy_protocol,omitempty"`
	UpstreamRequestID string `json:"upstream_request_id,omitempty"`
	UpstreamKeyID     string `json:"upstream_key_id,omitempty"`
	UpstreamKeyAlias  string `json:"upstream_key_alias,omitempty"`
	CredentialSource  string `json:"credential_source,omitempty"`
	// DedicatedProviderID identifies the provider bound by KeyMeta.dedicated_upstream.
	// It is separate from ProviderID so operators can distinguish the
	// credential binding fact from ordinary route selection fields.
	DedicatedProviderID string `json:"dedicated_provider_id,omitempty"`
	DecryptCacheHit     *bool  `json:"decrypt_cache_hit,omitempty"`
	DecryptError        string `json:"decrypt_error,omitempty"`
	FallbackToPool      *bool  `json:"fallback_to_pool,omitempty"`
	UpstreamStatus      int    `json:"upstream_status,omitempty"`
	BodySize            int    `json:"body_size,omitempty"`
	MessageCount        int    `json:"message_count,omitempty"`
	MaxTokens           int    `json:"max_tokens,omitempty"`
	// LengthClass (P2-2, 2026-05-25): RequestLengthClass derived from
	// MaxTokens via ClassifyRequestLength. Surfaces traffic distribution
	// so operators can decide if length-aware routing pools are worth
	// the implementation cost; "short" / "normal" / "long". Empty when
	// the gateway didn't classify (legacy events / synthesized events).
	LengthClass                     string             `json:"length_class,omitempty"`
	IsStream                        bool               `json:"is_stream,omitempty"`
	HasToolCalls                    bool               `json:"has_tool_calls,omitempty"`
	HasVision                       bool               `json:"has_vision,omitempty"`
	ModelParameters                 map[string]any     `json:"model_parameters,omitempty"`
	RequestRequirement              RequestRequirement `json:"request_requirement,omitempty"`
	Metadata                        map[string]string  `json:"metadata,omitempty"`
	Tags                            []string           `json:"tags,omitempty"`
	IdempotencyKey                  string             `json:"idempotency_key,omitempty"`
	IsIdempotentReplay              bool               `json:"is_idempotent_replay,omitempty"`
	RoutePolicyStrategy             string             `json:"route_policy_strategy,omitempty"`
	RoutePolicyProviders            []string           `json:"route_policy_providers,omitempty"`
	RoutePolicyAttempts             int                `json:"route_policy_attempts,omitempty"`
	RoutePolicyAllowFallback        *bool              `json:"route_policy_allow_fallback,omitempty"`
	RoutePolicyRequiredCapabilities []string           `json:"route_policy_required_capabilities,omitempty"`
	RoutePolicyRequiredParams       []string           `json:"route_policy_required_params,omitempty"`
	RoutePolicyComplianceTags       []string           `json:"route_policy_compliance_tags,omitempty"`
}

// RequestEventUsage carries request-LIFECYCLE facts (status / finish_reason /
// disconnect / response size / timing).
//
// Field ownership (audit Phase 4, 2026-05-24):
//   - Token counts → UsageEvent only (BUG-16, 2026-05-21).
//   - Settlement (QuotaSettlement / PolicyBindings) → UsageEvent only (§10.3).
//   - AuthCacheHit → audit metadata, attach to RawBodyEvent.Headers if needed.
//   - UpstreamRetryAfterMs → RequestEventError only (internal double-write removed).
//
// Maintenance rule: NO token fields in this struct.
type RequestEventUsage struct {
	Status            string   `json:"status"`
	StatusCode        int      `json:"status_code,omitempty"`
	FinishReason      string   `json:"finish_reason,omitempty"`
	DisconnectStage   string   `json:"disconnect_stage,omitempty"`
	ResponseSizeBytes int      `json:"response_size_bytes,omitempty"`
	ResponsePath      string   `json:"response_path,omitempty"`
	PatchedFields     []string `json:"patched_fields,omitempty"`
	DroppedFields     []string `json:"dropped_fields,omitempty"`
	// TTFBMs — see UsageEvent comment: kept as a delta because we don't
	// record a first_byte_time fact. Total latency is derivable from
	// EndedAt - StartedAt and is intentionally not surfaced here.
	TTFBMs    int64 `json:"ttfb_ms,omitempty"`
	StartedAt int64 `json:"started_at,omitempty"`
	EndedAt   int64 `json:"ended_at,omitempty"`
}

// RequestEventError carries request failure facts.
//
// Field ownership (audit Phase 4, 2026-05-24): gate results (PolicyGate /
// ProviderGate / MatchedPolicies) live only on Decision now — Error no
// longer mirrors them. Inspect Decision when triaging a request that
// failed at the policy / provider gate.
type RequestEventError struct {
	Stage                string `json:"stage,omitempty"`
	ErrorSource          string `json:"error_source,omitempty"`
	Type                 string `json:"type,omitempty"`
	Code                 string `json:"code,omitempty"`
	Message              string `json:"message,omitempty"`
	PanicValue           string `json:"panic_value,omitempty"`
	StackTrace           string `json:"stack_trace,omitempty"`
	UpstreamStatusCode   int    `json:"upstream_status_code,omitempty"`
	UpstreamRetryAfterMs int64  `json:"upstream_retry_after_ms,omitempty"`
	UpstreamBody         string `json:"upstream_body,omitempty"`
	DisconnectDetected   bool   `json:"disconnect_detected,omitempty"`
	DisconnectReason     string `json:"disconnect_reason,omitempty"`
	// BUG-10 (2026-05-21): structured pre-upstream rejection details.
	// Populated when the planner / policy filter / candidate filter rejected
	// every route before any upstream attempt. Keys depend on the filter:
	//   missing_capability   — capability the request inferred/required but
	//                          no remaining route declared
	//   route_capabilities   — what the rejected route DID declare (for
	//                          comparison)
	//   missing_param        — request parameter no route accepts
	//   filtered_by          — which filter stage decided "all out"
	//   reason               — FilterReason enum value
	//   requested_model      — to disambiguate alias resolution
	// Lets operators search request_id in admindebug events tab and
	// immediately see why each candidate was filtered, instead of digging
	// across separate ProcessEvent rows.
	RejectAttrs map[string]any `json:"reject_attrs,omitempty"`
}

type RequestEventDecision struct {
	Region                          string `json:"region,omitempty"`
	RoutingStrategy                 string `json:"routing_strategy,omitempty"`
	RoutingReason                   string `json:"routing_reason,omitempty"`
	EffectiveProtocolStrategy       string `json:"effective_protocol_strategy,omitempty"`
	EffectiveProtocolStrategySource string `json:"effective_protocol_strategy_source,omitempty"`
	EffectiveMaxAllowedLoss         string `json:"effective_max_allowed_loss,omitempty"`
	Bridge                          string `json:"bridge,omitempty"`
	BridgeLossyTier                 string `json:"bridge_lossy_tier,omitempty"`
	Degraded                        bool   `json:"degraded,omitempty"`
	DegradationSource               string `json:"degradation_source,omitempty"`
	ReasonCode                      string `json:"reason_code,omitempty"`
	ResolvedModel                   string `json:"resolved_model,omitempty"`
	ModelResolution                 string `json:"model_resolution,omitempty"`
	AllowFallback                   bool   `json:"allow_fallback,omitempty"`
	FallbackPolicySource            string `json:"fallback_policy_source,omitempty"`
	IsFallback                      bool   `json:"is_fallback,omitempty"`
	FallbackCount                   int    `json:"fallback_count,omitempty"`
	FallbackReason                  string `json:"fallback_reason,omitempty"`
	// FallbackReasonChain is the ordered per-attempt failure-cause log.
	// Sibling to scalar FallbackReason (which captures only the last
	// reason). Lets ops dashboards distinguish "single 5xx" from
	// "3-step cascade: gate_rejected → upstream_429 → upstream_5xx"
	// for fallback RCA. omitempty keeps payload minimal when no
	// fallback happened. Audit [F][2] 2026-05-24.
	FallbackReasonChain []string `json:"fallback_reason_chain,omitempty"`
	ActualModel         string   `json:"actual_model,omitempty"`   // logical model that served the request
	FallbackChain       []string `json:"fallback_chain,omitempty"` // ordered logical models attempted (primary first)
	// PR-22T.2: reroute dimension — same logical model, different
	// provider/key hops. Sibling to FallbackCount/FallbackChain; lets
	// consumers separate "cycled keys on primary model" from
	// "degraded to cheaper model".
	RerouteCount int      `json:"reroute_count,omitempty"`
	RerouteChain []string `json:"reroute_chain,omitempty"` // per-hop "providerID:keyID" strings
	// PR-22T.3: fallback exhaust + gating-layer amplification.
	PlansExhausted     bool                       `json:"plans_exhausted,omitempty"`
	MatrixSkippedCount int                        `json:"matrix_skipped_count,omitempty"`
	CBSkippedCount     int                        `json:"cb_skipped_count,omitempty"`
	PolicyGate         *PolicyGateResult          `json:"policy_gate,omitempty"`
	ProviderGate       *PolicyGateResult          `json:"provider_gate,omitempty"`
	MatchedPolicies    *PolicyMatchSummary        `json:"matched_policies,omitempty"`
	Steps              []RequestEventDecisionStep `json:"steps,omitempty"`
	Attempts           []RequestEventAttempt      `json:"attempts,omitempty"`
}

type RequestEventDecisionStep struct {
	Stage      string         `json:"stage"`
	Component  string         `json:"component"`
	StepCode   string         `json:"step_code,omitempty"`
	Result     string         `json:"result"`
	Detail     string         `json:"detail,omitempty"`
	Priority   EventPriority  `json:"priority,omitempty"`
	RecordedAt int64          `json:"recorded_at"`
	Attributes map[string]any `json:"attributes,omitempty"`
}

type RequestEventAttempt struct {
	AttemptIndex     int    `json:"attempt_index"`
	ProviderID       string `json:"provider_id,omitempty"`
	UpstreamModel    string `json:"upstream_model,omitempty"`
	UpstreamKeyID    string `json:"upstream_key_id,omitempty"`
	UpstreamKeyAlias string `json:"upstream_key_alias,omitempty"`
	// F3 (review 2026-05-24): per-attempt resolved api_type. Multi-binding
	// providers (Zhipu serving glm / glm_coding / anthropic-compat behind
	// one ProviderID) can fall back across bindings — without this field,
	// only the final-attempt ResolvedApiType is visible at RequestEvent
	// top level, hiding which binding each failed attempt actually used.
	// Upstream protocol is derivable: providerprofile.ResolveAPITypeSpec(
	// resolved_api_type).UpstreamProtocol.
	ResolvedApiType string `json:"resolved_api_type,omitempty"`
	// AdapterBundle / LegacyProtocol: per-attempt siblings of the
	// RequestEventRequest fields (multi-binding providers can fall back
	// across bindings mid-request, so the final-attempt values at the top
	// level don't describe every hop). G4 R9 — unpopulated today, wired at
	// Phase 1, omitempty keeps current payloads byte-identical.
	AdapterBundle  string `json:"adapter_bundle,omitempty"`
	LegacyProtocol string `json:"legacy_protocol,omitempty"`
	// PR-22AE: AdapterOverride event field removed (mechanism deleted).
	Priority                int               `json:"priority,omitempty"`
	Status                  string            `json:"status,omitempty"`
	StatusCode              int               `json:"status_code,omitempty"`
	EndReason               string            `json:"end_reason,omitempty"`
	RetryAfterMs            int64             `json:"retry_after_ms,omitempty"`
	LatencyMs               int64             `json:"latency_ms,omitempty"`
	TTFBMs                  int64             `json:"ttfb_ms,omitempty"`
	ShouldFallback          bool              `json:"should_fallback,omitempty"`
	Streamed                bool              `json:"streamed,omitempty"`
	UpstreamRequestID       string            `json:"upstream_request_id,omitempty"`
	UpstreamResponseID      string            `json:"upstream_response_id,omitempty"`
	UpstreamCorrelationID   string            `json:"upstream_correlation_id,omitempty"`
	UpstreamCorrelationMode string            `json:"upstream_correlation_mode,omitempty"`
	UpstreamStarted         bool              `json:"upstream_started,omitempty"`
	ResponseStarted         bool              `json:"response_started,omitempty"`
	ProviderResponseHeaders map[string]string `json:"provider_response_headers,omitempty"`
	// PR-22S.4: per-attempt structured classification, populated from
	// UpstreamResult.Normalized when present. Empty on success / when
	// normalizer didn't run (transport error before HTTP response).
	// Lets ops group failures by class + raw upstream code without
	// re-running normalizer on the back end.
	ErrorClass   string `json:"error_class,omitempty"`
	ErrorScope   string `json:"error_scope,omitempty"`
	ProviderCode string `json:"provider_code,omitempty"`
	ProviderType string `json:"provider_type,omitempty"`
	// PR-22AA: failure-only diagnostic fields. On a failed upstream
	// attempt operators want to answer "is the URL right? is the key
	// right?" immediately. URL goes in raw (base URL has no secrets in
	// platform configs); API key is fingerprinted via MaskAPIKey.
	// Empty on success and when the source field was empty.
	UpstreamURL          string         `json:"upstream_url,omitempty"`
	UpstreamAPIKeyMasked string         `json:"upstream_api_key_masked,omitempty"`
	RecordedAt           int64          `json:"recorded_at"`
	Attributes           map[string]any `json:"attributes,omitempty"`
}

type RequestEventAlert struct {
	Stage      string         `json:"stage,omitempty"`
	Type       string         `json:"type"`
	Code       string         `json:"code,omitempty"`
	Severity   string         `json:"severity,omitempty"`
	Message    string         `json:"message,omitempty"`
	RecordedAt int64          `json:"recorded_at"`
	Attributes map[string]any `json:"attributes,omitempty"`
}

type RequestEventAudit struct {
	ProviderResponseHeaders map[string]string `json:"provider_response_headers,omitempty"`
}

type RequestEventTrace struct {
	IngressUs     int64 `json:"ingress_us,omitempty"`
	AuthUs        int64 `json:"auth_us,omitempty"`
	RoutingUs     int64 `json:"routing_us,omitempty"`
	FlowControlUs int64 `json:"flow_control_us,omitempty"`
	AdaptUs       int64 `json:"adapt_us,omitempty"`
	ForwardUs     int64 `json:"forward_us,omitempty"`
	ResponseUs    int64 `json:"response_us,omitempty"`
	DispatchUs    int64 `json:"dispatch_us,omitempty"`
}

// OpsEvent reports platform-level facts whose subject is the gateway itself,
// NOT a single request (master design §8.1). The Operation enum is
// allow-listed below; new entries require master-design sign-off.
//
// Audit Phase 6 (2026-05-24): RequestID field removed — platform subject
// shouldn't expose a per-request key. Callers that have a request_id for
// weak correlation must put it under Attributes["request_id"].
type OpsEvent struct {
	Version    string            `json:"version"`
	EventType  string            `json:"event_type"`
	EventID    string            `json:"event_id"`
	OccurredAt time.Time         `json:"occurred_at"`
	Source     string            `json:"source,omitempty"`
	Operation  string            `json:"operation,omitempty"`
	Severity   string            `json:"severity,omitempty"`
	Message    string            `json:"message,omitempty"`
	ProviderID string            `json:"provider_id,omitempty"`
	Labels     map[string]string `json:"labels,omitempty"`
	Attributes map[string]any    `json:"attributes,omitempty"`
}

// OpsEvent.Operation allow-list. Adding a new value requires master-design
// sign-off (§8.2) and an entry here. Existing whitelist entries:
//
//   - kill_switch_change          kill switch toggled platform-wide
//   - operation_mode_change       platform mode (normal/degraded/disaster)
//   - config_sync_kms_decrypt_failed   single-key KMS decrypt failure
//   - provider_keypool_degraded   every enabled key in a provider failed KMS
//   - upstream_key_auth_degraded  per-key 401/403 threshold crossed
//   - upstream_key_recovered      degraded key flipped back to healthy
//
// The last four are platform-scoped ErrorEvent values (audit Phase 7
// 2026-05-24); when runtime/configsync emit them via OpsEvent, the
// equivalent ErrorEvent paths can retire.
const (
	OpsOperationKillSwitchChange        = "kill_switch_change"
	OpsOperationOperationModeChange     = "operation_mode_change"
	OpsOperationKMSDecryptFailed        = "kms_decrypt_failed"
	OpsOperationProviderKeypoolDegraded = "provider_keypool_degraded"
	OpsOperationUpstreamKeyAuthDegraded = "upstream_key_auth_degraded"
	OpsOperationUpstreamKeyRecovered    = "upstream_key_recovered"
)

// OpsEvent.Severity allow-list. Downstream alerting rules key on these
// exact strings — drift = silent alert miss. Use constants; raw strings
// in emit sites should be flagged in code review. F4 review (2026-05-24).
const (
	OpsSeverityInfo     = "info"
	OpsSeverityWarn     = "warn"
	OpsSeverityError    = "error"
	OpsSeverityCritical = "critical"
)
