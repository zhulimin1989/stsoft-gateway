package configsync

import (
	"encoding/json"
	"fmt"

	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/model"
)

// ModelCatalogEntry is stored per model in gw:model_catalog Hash.
// 模型元信息，与路由无关。
type ModelCatalogEntry struct {
	// SchemaVersion lets readers route to the correct decoder during
	// rolling upgrades. Current emit = ModelCatalogEntrySchemaVersion.
	// Old wire without this field decodes as 0 ("v0 historical" lane).
	SchemaVersion int `json:"schema_version,omitempty"`
	// Revision 与 publisher ModelCatalogEntry 对称（无 omitempty，publisher
	// 端永远发非零值，2026-05-16 起若调用方传 0 由 publisher 自动补微秒时间戳）。
	// 用于 admindebug 对账与未来的细粒度 stale-skip。
	Revision           int64                                           `json:"revision,omitempty"`
	ModelID            string                                          `json:"model_id"`       // 逻辑模型 ID
	DisplayName        string                                          `json:"display_name"`   // 展示名
	Capabilities       []string                                        `json:"capabilities"`   // chat / vision / embeddings / reasoning
	ContextWindow      int                                             `json:"context_window"` // 最大上下文
	MaxOutput          int                                             `json:"max_output"`     // 最大输出
	RequestParamPolicy map[string]capabilityprofile.RequestParamPolicy `json:"request_param_policy,omitempty"`
	OwnedBy            string                                          `json:"owned_by"` // 所属 Provider（展示用）
}

// RouteConfig is stored per model in gw:routes Hash.
// 该模型的路由配置：走哪些 Provider、怎么选。
//
// JSON wire 字段名与 publisher RouteConfig 严格一致（publisher
// internal/types/dataplane.go）；任何字段名漂移都会让 publisher 写入的
// 配置在 gateway 反序列化时静默丢失。strategy 字段历史上叫 default_strategy，
// 2026-05-15 起统一为 provider_strategy（T41）。
type RouteConfig struct {
	// SchemaVersion lets readers route to the correct decoder during
	// rolling upgrades. Current emit = RouteConfigSchemaVersion. Old wire
	// without this field decodes as 0 ("v0 historical" lane).
	SchemaVersion int `json:"schema_version,omitempty"`
	// Revision 与 publisher RouteConfig 对称，omitempty 是为了让历史 payload
	// (没 revision 字段的 legacy 数据)解析不出错；publisher 端永远写非零值。
	Revision         int64             `json:"revision,omitempty"`
	ModelID          string            `json:"model_id"`
	AliasTarget      string            `json:"alias_target,omitempty"`      // 等价模型映射（不算降级）
	Providers        []RouteEntry      `json:"providers"`                   // 可用 Provider 列表
	FallbackModel    string            `json:"fallback_model"`              // 跨模型降级目标
	ProviderStrategy string            `json:"provider_strategy,omitempty"` // fixed_order / weight / latency
	DefaultPolicy    RoutePolicyConfig `json:"default_policy,omitempty"`
}

// RouteEntry is one provider option for a model.
type RouteEntry struct {
	ProviderID    string `json:"provider_id"`
	UpstreamModel string `json:"upstream_model"` // 上游实际模型名
	Priority      int    `json:"priority"`
	Weight        int    `json:"weight"`
	Status        string `json:"status"`                // active / disabled
	APIVersion    string `json:"api_version,omitempty"` // e.g. "2024-02-01"; empty = use provider default
	// AnthropicBeta opts the route into Anthropic's beta header contract,
	// e.g. "prompt-caching-2024-07-31". Stored on the route because the
	// same provider account may serve mixed beta/non-beta model routes.
	AnthropicBeta string `json:"anthropic_beta,omitempty"`
	// RouteEntry.Adapter removed — over-engineered per-route bundle override.
	// Protocol selection is now expressed through provider protocol_bindings and
	// the planner-stamped OutboundSpec, not route-level adapter hints.
	// T60: RouteEntry.Tags removed — was meant for tag-based routing but
	// never wired into any selector. Reintroduce when an ABAC routing
	// concrete requirement appears.
	// Capabilities optionally overrides model_catalog capabilities for this
	// provider route. Empty keeps legacy catalog-level capability behavior.
	Capabilities             []string                                        `json:"capabilities,omitempty"`
	ComplianceTags           []string                                        `json:"compliance_tags,omitempty"`
	Compliance               model.CompliancePolicy                          `json:"compliance,omitempty"`
	RequestParamPolicy       map[string]capabilityprofile.RequestParamPolicy `json:"request_param_policy,omitempty"`
	ProtocolStrategy         string                                          `json:"protocol_strategy,omitempty"`
	ProtocolStrategyOverride *string                                         `json:"protocol_strategy_override,omitempty"`
}

// LengthRoutingConfig carries the publisher-owned thresholds for the
// gateway's RequestLengthClass classification (P2-2, 2026-05-25). Phase 1
// only feeds RequestEvent observability; phase 2 will gate per-class
// transport pool selection.
//
// Wire-name convention: `*_max_tokens` denotes "the inclusive upper bound
// of <class>"; `*_min_tokens` denotes "the exclusive lower bound of
// <class>" (the strict cut-point above which a request belongs to that
// class). Mirrors the LengthThresholds doc.
type LengthRoutingConfig struct {
	// ShortMaxTokens: <= → short. Zero → default 2048.
	ShortMaxTokens int `json:"short_max_tokens,omitempty"`
	// LongMinTokens: > → long. Zero → default 16384.
	LongMinTokens int `json:"long_min_tokens,omitempty"`
}

// ToModelThresholds converts the wire-side config into the model-package
// LengthThresholds value used at classification time.
func (c LengthRoutingConfig) ToModelThresholds() model.LengthThresholds {
	return model.LengthThresholds{
		ShortMaxTokens: c.ShortMaxTokens,
		LongMinTokens:  c.LongMinTokens,
	}
}

type RoutePolicyConfig struct {
	PreferredProviders   []string               `json:"preferred_providers,omitempty"`
	AllowFallback        *bool                  `json:"allow_fallback,omitempty"`
	RequiredCapabilities []string               `json:"required_capabilities,omitempty"`
	RequiredParams       []string               `json:"required_params,omitempty"`
	ComplianceTags       []string               `json:"compliance_tags,omitempty"`
	Compliance           model.CompliancePolicy `json:"compliance,omitempty"`
}

func (c RoutePolicyConfig) toModel() model.RoutePolicy {
	return model.RoutePolicy{
		PreferredProviders:   model.NormalizeLowerStrings(c.PreferredProviders),
		AllowFallback:        cloneBoolPtr(c.AllowFallback),
		RequiredCapabilities: model.NormalizeCapabilities(c.RequiredCapabilities),
		RequiredParams:       model.NormalizeLowerStrings(c.RequiredParams),
		ComplianceTags:       model.NormalizeLowerStrings(c.ComplianceTags),
		Compliance:           model.NormalizeCompliancePolicy(c.Compliance),
	}
}

func cloneBoolPtr(v *bool) *bool {
	if v == nil {
		return nil
	}
	copied := *v
	return &copied
}

func cloneStringPtr(v *string) *string {
	if v == nil {
		return nil
	}
	copied := *v
	return &copied
}

const (
	ProviderVisibilityProductRoute  = "product_route"
	ProviderVisibilityDedicatedOnly = "dedicated_only"
	ProviderVisibilityInternal      = "internal"

	ProviderRouteKindDedicated = "dedicated_route"
	ProviderRouteKindModel     = "model_route"
	ProviderRouteKindProduct   = "product_route"
)

type OwnerScope struct {
	TenantID      string `json:"tenant_id,omitempty"`
	ProductID     string `json:"product_id,omitempty"`
	EntitlementID string `json:"entitlement_id,omitempty"`
}

// ProviderInfo is stored per provider in gw:providers Hash.
type ProviderInfo struct {
	// SchemaVersion lets readers route to the correct decoder during
	// rolling upgrades. Current emit = ProviderInfoSchemaVersion. Old
	// wire without this field decodes as 0 ("v0 historical" lane,
	// where the legacy `api_type` shim activates).
	SchemaVersion int `json:"schema_version,omitempty"`
	// Revision 与 publisher ProviderInfo 对称。publisher 端永远写非零值
	// (调用方传 0 由 publisher 自动补微秒时间戳，见 publisher
	// internal/publisher/impl.go PublishProvider)。
	// 历史上 gateway 端 struct 漏掉了这个字段，导致 admindebug UI 看不到
	// provider 版本号，且无法对账 publisher 写入版本与 gateway 内存版本。
	// 2026-05-18 补上。
	Revision int64  `json:"revision,omitempty"`
	ID       string `json:"id"`
	// ProtocolBindings is the provider protocol-routing contract consumed by
	// planner/runtime. It is required in production provider payloads.
	ProtocolBindings []ProtocolBinding `json:"protocol_bindings,omitempty"`
	// DefaultProtocolBinding is retained as a named default reference. Runtime
	// routing still requires explicit accepts matches; this must not be used as
	// an implicit cross-protocol fallback.
	DefaultProtocolBinding string `json:"default_protocol_binding,omitempty"`
	// Code is legacy display-only metadata that historically also drove
	// adapter resolution; that responsibility has moved to ApiType. The
	// field stays in the wire schema for cross-repo compatibility but
	// the gateway no longer reads it for adapter selection.
	Code    string `json:"code,omitempty"`
	Name    string `json:"name"`
	BaseURL string `json:"base_url"`
	// ProviderAccountRef is authoritative only for the
	// provider_entitlement credential lane. Ordinary keypool attempts source
	// the account ref from KeyPoolEntry instead.
	ProviderAccountRef string `json:"provider_account_ref,omitempty"`
	// ProviderProfile and OwnedBy are endpoint identity facts from publisher
	// contracts. ProtocolBindings remain the routing contract; planner uses
	// these only to group same-vendor multi-endpoint candidates.
	ProviderProfile string `json:"provider_profile,omitempty"`
	OwnedBy         string `json:"owned_by,omitempty"`
	// AuthType removed 2026-05-20 (PR-22AN api_types migration cleanup).
	// Auth header pattern is uniquely determined by each api_type's
	// providerprofile.Profile.DefaultAuthType — no wire-level storage
	// required. Publishers that still send `auth_type` will have it
	// silently ignored on Unmarshal (Go json default).
	Status string `json:"status"` // active / disabled
	// Visibility is the provider isolation lane. Missing legacy payloads
	// normalize to product_route; an explicitly empty value stays empty and is
	// distinguishable through VisibilityPresent for future enforcement.
	Visibility        string `json:"visibility,omitempty"`
	VisibilityPresent bool   `json:"-"`
	// CredentialSource declares whether this provider is backed by the shared
	// KeyPool or by per-user provider entitlements. provider_entitlement
	// providers may intentionally have no keypool; ordinary providers still
	// require one.
	CredentialSource string `json:"credential_source,omitempty"`
	// AllowedRouteKinds declares which route classes may reference this
	// provider. Missing/null legacy payloads derive a default from visibility;
	// an explicitly empty JSON array remains an empty non-nil slice.
	AllowedRouteKinds []string    `json:"allowed_route_kinds,omitempty"`
	OwnerScope        *OwnerScope `json:"owner_scope,omitempty"`

	// KeyStrategy decides how the provider's key pool selects a key per
	// request. T58 (2026-05-15) folded the standalone gw:keypool_meta Hash
	// into this field so all provider-level config lives in one place.
	// Allowed values match KeySelector.Name() in internal/routing:
	// "priority" / "weight". Empty falls back to the planner default key
	// selector. T56 (2026-05-17) unified the public name on "weight" —
	// historical "weighted" / "weighted_capacity" / "fixed_priority"
	// payloads no longer resolve to a registered selector and silently
	// degrade to the default; control-server must publish the new names.
	//
	// During the T58 transition period the gateway still reads
	// KeyPoolMeta.Strategy as a fallback when this field is empty;
	// publishers should migrate to writing this field directly.
	KeyStrategy string `json:"key_strategy,omitempty"`
}

type ProtocolBinding struct {
	Name             string          `json:"name"`
	Priority         int             `json:"priority,omitempty"`
	Accepts          []BindingAccept `json:"accepts,omitempty"`
	OutboundProtocol string          `json:"outbound_protocol,omitempty"`
	PathPrefix       string          `json:"path_prefix,omitempty"`
	QueryTemplate    string          `json:"query_template,omitempty"`
	AuthScheme       string          `json:"auth_scheme,omitempty"`
	TranslatorKey    string          `json:"translator,omitempty"`
	// Bridge is the explicit cross-protocol bridge whitelist entry for this
	// binding. Supported values are exported by ProtocolBindingsContract.bridges.
	Bridge                 string                                          `json:"bridge,omitempty"`
	CompatAPIType          string                                          `json:"compat_api_type,omitempty"`
	CapabilityProfiles     []string                                        `json:"capability_profiles,omitempty"`
	SupportedFeatures      []string                                        `json:"supported_features,omitempty"`
	UnsupportedFeatures    []string                                        `json:"unsupported_features,omitempty"`
	SupportedParams        []string                                        `json:"supported_params,omitempty"`
	UnsupportedParams      []string                                        `json:"unsupported_params,omitempty"`
	ParamConstraints       map[string][]string                             `json:"param_constraints,omitempty"`
	FeatureConstraints     map[string]string                               `json:"feature_constraints,omitempty"`
	CombinationConstraints []capabilityprofile.CombinationConstraint       `json:"combination_constraints,omitempty"`
	RequestParamPolicy     map[string]capabilityprofile.RequestParamPolicy `json:"request_param_policy,omitempty"`
	CompatibilityMode      *capabilityprofile.CompatibilityMode            `json:"compatibility_mode,omitempty"`
	FieldDisposition       *FieldDispositionConfig                         `json:"field_disposition,omitempty"`
	// RequestCorrelationMode is a controlled, binding-scoped outbound audit
	// policy. Provider/model facts belong in published configuration rather
	// than provider-id branches in transport.
	RequestCorrelationMode string `json:"request_correlation_mode,omitempty"`

	// LegacyOutboundProtocol records the ORIGINAL vendor outbound protocol
	// value (glm / glm_coding / doubao_ark / azure_openai) when load-time
	// normalization rewrote OutboundProtocol to its pure wire dialect
	// (G4 D2, design/G4-wire-purity-migration.md §3.0). It is NOT part of
	// the wire schema (publishers never send it — json:"-"): the gateway
	// stamps it in normalizeLegacyVendorBinding so
	//   1. the planner can keep the vendor adapter bundle selected when
	//      compat_api_type is absent (D1 second preference), and
	//   2. attempt/request events can carry legacy_protocol for dashboard
	//      re-keying during the migration window (R9).
	// Empty for payloads that were already pure.
	LegacyOutboundProtocol string `json:"-"`
}

type FieldDispositionConfig struct {
	Request  map[string]string `json:"request,omitempty"`
	Response map[string]string `json:"response,omitempty"`
}

type BindingAccept struct {
	Protocol        string   `json:"protocol,omitempty"`
	Capabilities    []string `json:"capabilities,omitempty"`
	RequestContract string   `json:"request_contract,omitempty"`
	Models          []string `json:"models,omitempty"`
}

// UnmarshalJSON enforces the protocol_bindings-only runtime contract. Legacy
// api_type/api_types payloads are rejected instead of being promoted into a
// request-time fallback.
func (p *ProviderInfo) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if _, ok := raw["api_type"]; ok {
		return fmt.Errorf("provider api_type is not accepted; use protocol_bindings")
	}
	if _, ok := raw["api_types"]; ok {
		return fmt.Errorf("provider api_types is not accepted; use protocol_bindings")
	}
	type alias ProviderInfo
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	normalized := ProviderInfo(decoded)
	if !model.IsValidProviderAccountRef(normalized.ProviderAccountRef) {
		return fmt.Errorf("provider_account_ref has invalid opaque identifier syntax")
	}
	if normalized.ProviderAccountRef != "" &&
		(normalized.ProviderAccountRef == normalized.ID || normalized.ProviderAccountRef == normalized.BaseURL) {
		return fmt.Errorf("provider_account_ref conflicts with provider identity")
	}
	normalizeProviderInfoIsolation(&normalized, raw)
	*p = normalized
	return nil
}

func (p ProviderInfo) MarshalJSON() ([]byte, error) {
	type alias ProviderInfo
	out := alias(p)
	if !p.VisibilityPresent &&
		p.Visibility == ProviderVisibilityProductRoute &&
		providerRouteKindsEqual(p.AllowedRouteKinds, defaultProviderRouteKinds(ProviderVisibilityProductRoute)) {
		out.Visibility = ""
		out.AllowedRouteKinds = nil
	}
	return json.Marshal(out)
}

func normalizeProviderInfoIsolation(p *ProviderInfo, raw map[string]json.RawMessage) {
	_, visibilityPresent := raw["visibility"]
	p.VisibilityPresent = visibilityPresent
	if !visibilityPresent {
		p.Visibility = ProviderVisibilityProductRoute
	}
	if p.AllowedRouteKinds == nil {
		p.AllowedRouteKinds = defaultProviderRouteKinds(p.Visibility)
	}
}

func defaultProviderRouteKinds(visibility string) []string {
	switch visibility {
	case ProviderVisibilityProductRoute:
		return []string{ProviderRouteKindModel, ProviderRouteKindProduct}
	case ProviderVisibilityDedicatedOnly:
		return []string{ProviderRouteKindDedicated}
	default:
		return nil
	}
}

func providerRouteKindsEqual(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func (p ProviderInfo) HasProtocolBindings() bool {
	return len(p.ProtocolBindings) > 0
}

// KeyPoolMeta is the pool-level metadata for one provider, stored once
// per provider in gw:keypool_meta Hash (field=provider_id). Per-key data
// lives in gw:keypool:{provider_id} keyed by key_id — see KeyPoolEntry.
// Account/model dimensions removed (publisher V2 cleanup).
type KeyPoolMeta struct {
	// SchemaVersion lets readers route to the correct decoder during
	// rolling upgrades. Current emit = KeyPoolMetaSchemaVersion. Old wire
	// without this field decodes as 0 ("v0 historical" lane).
	SchemaVersion int    `json:"schema_version,omitempty"`
	Revision      int64  `json:"revision,omitempty"`
	ProviderID    string `json:"provider_id"`
	Strategy      string `json:"strategy"` // priority / weight (T56 — matches KeySelector.Name())
}

// KeyPoolEntry is one upstream key in a provider's pool. Stored as one
// field in gw:keypool:{provider_id} (field=KeyID, value=this JSON).
type KeyPoolEntry struct {
	// SchemaVersion lets readers route to the correct decoder during
	// rolling upgrades. Current emit = KeyPoolEntrySchemaVersion. Old
	// wire without this field decodes as 0 ("v0 historical" lane).
	SchemaVersion         int      `json:"schema_version,omitempty"`
	KeyID                 string   `json:"key_id"`
	Alias                 string   `json:"alias,omitempty"` // human-readable label shown in logs/events; optional
	ProviderAccountRef    string   `json:"provider_account_ref,omitempty"`
	Plaintext             string   `json:"-"` // populated post-decrypt; never on wire
	Ciphertext            string   `json:"ciphertext,omitempty"`
	EnforceModelWhitelist bool     `json:"enforce_model_whitelist,omitempty"` // 2026-05-16 (B 方案):true 才检查 AllowedModels
	AllowedModels         []string `json:"allowed_models,omitempty"`          // model whitelist; only consulted when EnforceModelWhitelist=true
	Priority              int      `json:"priority"`
	Weight                int      `json:"weight"`
	RPMLimit              int      `json:"rpm_limit"`
	TPMLimit              int      `json:"tpm_limit"`
	Status                string   `json:"status"` // enabled / disabled / cooling
	// Revision tracks per-entry write generation, aligned with the
	// Revision field already present on sibling types (ModelCatalogEntry,
	// RouteConfig, ProviderInfo, KeyPoolMeta, PlatformConfig). Filled by
	// publisher on every PublishKeyPoolEntry write; used by admindebug
	// and (future work, schema-evolution-audit P1-4) per-entry stale-skip
	// during HGETALL reloads.
	//
	// omitempty so old publisher writes (pre-2026-05-22 schema) keep
	// producing identical wire bytes — backward-compat with the rollout
	// "gateway first, publisher later" order.
	Revision int64 `json:"revision,omitempty"`
}

// KeyPoolConfig bundles meta + entries; the read-side assembled view of
// a provider's pool. Loaded by HGETALL gw:keypool:{provider_id} + HGet
// gw:keypool_meta {provider_id}, never persisted as a single Redis value.
type KeyPoolConfig struct {
	Meta    KeyPoolMeta    `json:"meta"`
	Entries []KeyPoolEntry `json:"entries"`
}

// PlatformConfig is stored as gw:platform:config String.
//
// JSON wire 字段名与 publisher PlatformConfig 严格一致（publisher
// internal/types/dataplane.go）。strategy 字段历史上叫 default_strategy，
// 2026-05-15 起统一为 default_provider_strategy（T41）。
type PlatformConfig struct {
	// SchemaVersion lets readers route to the correct decoder during
	// rolling upgrades. Current emit = PlatformConfigSchemaVersion. Old
	// wire without this field decodes as 0 ("v0 historical" lane).
	SchemaVersion int `json:"schema_version,omitempty"`
	// Revision 与 publisher PlatformConfig 对称（publisher 端永远写非零值）。
	// 2026-05-18 补上，此前漏掉导致 admindebug 看不到 platform config 版本号。
	Revision                int64             `json:"revision,omitempty"`
	PlatformRPM             int               `json:"platform_rpm"`
	PlatformCC              int               `json:"platform_cc"`
	DefaultProviderStrategy string            `json:"default_provider_strategy"`
	DefaultRoutePolicy      RoutePolicyConfig `json:"default_route_policy,omitempty"`
	// T57: DefaultMarkup removed — gateway doesn't compute prices.
	// Markup math lives in control-server's billing service.
	DefaultTimeout    int `json:"default_timeout_ms"`
	StreamTimeout     int `json:"stream_timeout_ms"`
	FirstTokenTimeout int `json:"first_token_timeout_ms"`
	// StreamIdleTimeoutMs caps silence after the first token (Bifrost
	// IdleTimeoutReader: comment keepalives reset until finish_reason).
	// Default 300000 (300s). Negative disables. Distinct from FirstTokenTimeout
	// (pre-first-byte) and StreamTimeout (hard fuse).
	StreamIdleTimeoutMs int `json:"stream_idle_timeout_ms,omitempty"`
	// StreamUsageDrainMs is the short-tail buffered usage drain budget
	// after idle/hard cut. Default 5000. Negative disables.
	StreamUsageDrainMs int `json:"stream_usage_drain_ms,omitempty"`
	// StreamUsageDrainMaxConcurrent caps concurrent short-tail drains.
	// Default 64. Negative disables the drain semaphore (skips all drains).
	StreamUsageDrainMaxConcurrent int `json:"stream_usage_drain_max_concurrent,omitempty"`
	// MaxClientTimeout 是客户端 X-Request-Timeout 头值的服务端硬上限（毫秒）。
	//
	// 只约束非流式：合法头值直接决定 deadline，上限只由本值兜住。内置 240000
	// 低于 ingress/nginx 300s，避免 nginx 先 504、网关发不出终态计费事件。
	// 流式天花板是 StreamTimeout（1800s），不受本字段截断。远程只能向下收紧。
	MaxClientTimeout int `json:"max_client_timeout_ms"`
	// LengthRouting controls how the gateway classifies requests by
	// declared output length (max_tokens) for length-aware routing
	// (P2-2, 2026-05-25). Phase 1 (current): observability only — the
	// computed class lands on RequestEvent.request.length_class so
	// operators can see traffic distribution. Phase 2 will gate
	// per-class timeout / concurrency pools. Zero values resolve to
	// LengthThresholds defaults (2048 / 16384).
	LengthRouting LengthRoutingConfig `json:"length_routing,omitempty"`
	// SSEKeepaliveIntervalMs sets the cadence of SSE comment frames
	// (": keepalive\n\n") the gateway injects on the client connection
	// during upstream silence (P0-1, 2026-05-25). Required for long
	// streams behind ALB / NAT / reverse proxies whose default idle
	// timer is 60s — without keepalive injection a thinking upstream
	// causes mid-stream RST. Default 15000 (15s); negative disables.
	// Must be strictly less than the smallest intermediate idle timer.
	SSEKeepaliveIntervalMs int `json:"sse_keepalive_interval_ms,omitempty"`
	AttemptTimeoutMs       int `json:"attempt_timeout_ms"` // per-attempt deadline in ms; 0 = no per-attempt limit
	MaxBodySize            int `json:"max_body_size"`
	// T48 2026-05-16: ModelLimits json.RawMessage deleted — was legacy
	// per-model budget storage, fully superseded by ProviderBudgetPolicies.
	// Publisher already stopped writing the field; deleting the gateway
	// unmarshal hook stops legacy payloads from silently clogging the
	// PlatformConfig copy path.
	// Historical field name kept for wire compatibility; may contain any
	// provider-side published EffectivePolicy, not just budgets.
	ProviderBudgetPolicies []model.EffectivePolicy `json:"provider_budget_policies,omitempty"`

	// MaxFallbackDepth caps how far the routing planner walks the
	// ModelCatalog.FallbackModels chain after the primary model's plans
	// are exhausted. 0 disables fallback entirely; 1 means try primary
	// then one fallback model; 2 means up to two fallback models, etc.
	// Cycle detection is independent — the chain stops on a revisited model.
	MaxFallbackDepth int `json:"max_fallback_depth"`

	// RetryBudget configures the executor's three-tier retry budget that
	// replaces the legacy one-dimensional maxAttempts. Zero fields disable
	// that axis; an all-zero RetryBudget keeps legacy maxAttempts=3
	// behavior (backward compat). See spec
	// docs/superpowers/specs/2026-05-12-provider-budget-prevention-design.md §6
	// and dispatch.Executor.SetRetryBudget.
	RetryBudget RetryBudgetConfig `json:"retry_budget,omitempty"`

	// T48 2026-05-16: ExposeActualModelHeader bool deleted — fully replaced
	// by DisclosurePolicy.Mode. Legacy true→Mode=debug lift was supposed to
	// happen at the control plane (compiler / tmpconfig loader) before
	// payloads land in Redis, so by the time gateway reads PlatformConfig
	// the field was already redundant. The deprecated setter pair
	// (Dispatcher / Responder SetExposeActualModelHeader) also removed —
	// they had no callers.

	// DisclosurePolicy controls how much upstream-provider information
	// leaks into customer-facing API responses. See disclosure.go for
	// preset values ("anonymized" | "debug" | "transparent") and how
	// Resolve() flattens the policy into per-field booleans.
	DisclosurePolicy DisclosurePolicy `json:"disclosure_policy,omitempty"`

	// Auth carries the runtime-tunable subset of pre-key-validation
	// defenses (PreAuth IP, AbuseDetector, IdempotencyChecker). Sourced
	// from infra.AuthConfig at cold start so yaml stays the bootstrap
	// fallback; subsequent platform_update Pub/Sub messages can shift
	// these values without restart, applied via PlatformApplier on the
	// matching limiter / detector / checker SetXxx methods.
	//
	// Zero-valued fields fall back to in-code production defaults
	// (DefaultPreAuthIPRPM = 60, DefaultAbuseFailThresh = 20, etc. —
	// see auth_runtime.go).
	Auth AuthRuntimeConfig `json:"auth,omitempty"`

	// AuthHealth drives the gateway-side runtime PoolKey degradation tracker
	// (internal/runtime/auth_health). When upstream returns enough 401/403s
	// for a PoolKey, gateway marks it auth_degraded in Redis with TTL so the
	// planner skips it across instances. Zero-valued = use in-code defaults.
	// PR-22BA 2026-05-22 — adds out-of-band visibility for keys that admin
	// thinks are healthy but upstream has revoked.
	AuthHealth AuthHealthConfig `json:"auth_health,omitempty"`

	// ResponsesAffinityEnabled gates the OpenAI Responses API stateful
	// session pinning (gw:responses:owner:{response_id}). When false,
	// the planner ignores any stored affinity and routes Responses calls
	// like any other model invocation — the upstream will then reject
	// with `invalid_encrypted_content` if `previous_response_id` is set,
	// so this flag should normally stay true in production. Off is for
	// emergency disable / testing only.
	//
	// nil ⇒ true (default-on). Pointer type lets a publisher omit the
	// field without flipping the gate off.
	ResponsesAffinityEnabled *bool `json:"responses_affinity_enabled,omitempty"`

	// Operational selects which ScopeAttrs dimension gateway uses for
	// operational scaffolding (event partitioning, idempotency isolation,
	// full-detail event filtering). All three default to "tenant_id" so
	// existing deployments don't need to migrate; production teams running
	// region-sharded or workspace-isolated topologies can re-aim these
	// without code changes.
	Operational OperationalAttrs `json:"operational,omitempty"`

	// IngressProductAssertions is the G7 / ADR-0010 first admission layer:
	// per-gate product assertions published into gw:platform:config (design
	// G7-product-context-admission.md §4). Publisher-owned, Redis-only
	// passthrough — yaml defaults never supply it. Absent field decodes to
	// nil, which compiles to an empty index = every gate unasserted =
	// pre-G7 behavior (forward compatible with old payloads). Consumed by
	// CompileIngressAssertions → ingress.Server.SetIngressAssertions on
	// both the cold-start and platform_update hot-reload lanes.
	IngressProductAssertions []IngressProductAssertion `json:"ingress_product_assertions,omitempty"`
}

// IngressProductAssertion is one published gate→products assertion entry.
// JSON field names ARE the wire contract shared with publisher
// internal/types.IngressProductAssertion — publisher pins the exact bytes
// in its ingress_assertion_wire_test.go and the golden fixture
// platform_config.g7_ingress_assertions.json.
type IngressProductAssertion struct {
	// Pattern is a gateway decoder static registration pattern, e.g.
	// "POST /v1/messages". Unknown patterns are inert (never matched by
	// stampGateAssertion), so gateway doesn't validate membership here.
	Pattern string `json:"pattern"`
	// AllowedProducts is the SET of product_ids the gate serves — shared
	// gates legitimately carry several products (risk R2).
	AllowedProducts []string `json:"allowed_products"`
	// Mode is "warn" | "enforce". Empty (field omitted) and unknown values
	// normalize to warn at the Phase A checker — fail-open by default;
	// enforce must always be explicit.
	Mode string `json:"mode,omitempty"`
}

// OperationalAttrs configures gateway's operational ScopeAttrs lookups.
// Each field is a ScopeAttrs key name — gateway treats the corresponding
// rc.ScopeAttrs[<key>] value as the partition / isolation / matching id
// for that subsystem. Empty fields fall back to "tenant_id" at lookup.
type OperationalAttrs struct {
	// IdempotencyAttr is the ScopeAttrs key whose value is included in the
	// idempotency scope prefix. Two requests with identical
	// `Idempotency-Key` headers but different values of this attribute are
	// treated as separate requests.
	IdempotencyAttr string `json:"idempotency_attr,omitempty"`

	// KafkaPartitionAttr is the ScopeAttrs key whose value is used as the
	// partition key when publishing events to Kafka. Events with the same
	// value of this attribute land on the same partition for consumer
	// ordering stability.
	KafkaPartitionAttr string `json:"kafka_partition_attr,omitempty"`

	// FullDetailAttr is the ScopeAttrs key matched against the configured
	// FullDetailTenants allowlist for full-detail process_event emission.
	// (Name kept generic so the same allowlist can target any dimension —
	// "tenant", "workspace", "region", etc.)
	FullDetailAttr string `json:"full_detail_attr,omitempty"`
}

// IdempotencyAttrOrDefault returns IdempotencyAttr or "tenant_id" if empty.
func (o OperationalAttrs) IdempotencyAttrOrDefault() string {
	if o.IdempotencyAttr == "" {
		return "tenant_id"
	}
	return o.IdempotencyAttr
}

// KafkaPartitionAttrOrDefault returns KafkaPartitionAttr or "tenant_id".
func (o OperationalAttrs) KafkaPartitionAttrOrDefault() string {
	if o.KafkaPartitionAttr == "" {
		return "tenant_id"
	}
	return o.KafkaPartitionAttr
}

// FullDetailAttrOrDefault returns FullDetailAttr or "tenant_id".
func (o OperationalAttrs) FullDetailAttrOrDefault() string {
	if o.FullDetailAttr == "" {
		return "tenant_id"
	}
	return o.FullDetailAttr
}

// ResponsesAffinityOn returns the resolved value of
// ResponsesAffinityEnabled, treating nil and absent as true.
func (c *PlatformConfig) ResponsesAffinityOn() bool {
	if c == nil || c.ResponsesAffinityEnabled == nil {
		return true
	}
	return *c.ResponsesAffinityEnabled
}

// AuthRuntimeConfig mirrors the runtime-tunable subset of infra.AuthConfig.
// Stored on PlatformConfig so control-server can hot-update these values
// without a gateway restart. Field names match the yaml schema for
// cold-start mirroring convenience.
type AuthRuntimeConfig struct {
	PreAuthIPRPM       int `json:"pre_auth_ip_rpm,omitempty"`
	PreAuthIPWindowMs  int `json:"pre_auth_ip_window_ms,omitempty"`
	AbuseFailThreshold int `json:"abuse_fail_threshold,omitempty"`
	AbuseWindowSec     int `json:"abuse_window_sec,omitempty"`
	AbuseBanTTLSec     int `json:"abuse_ban_ttl_sec,omitempty"`
	IdempotencyTTLSec  int `json:"idempotency_ttl_sec,omitempty"`
}

// IsZero reports whether the runtime config carries no overrides at
// all. PlatformApplier uses this to skip the SetXxx calls when Redis
// hasn't set any auth.* field (the cold-start yaml values continue
// to apply unmodified).
func (c AuthRuntimeConfig) IsZero() bool {
	return c == (AuthRuntimeConfig{})
}

// AuthHealthConfig drives internal/runtime/auth_health — the runtime
// PoolKey degradation tracker that flags upstream-rejected keys (HTTP
// 401/403 burst) so the planner can skip them. 2026-05-22.
//
// Zero-valued fields fall back to gateway in-code defaults so legacy
// deployments can upgrade without setting any auth_health field:
//   - FailureThreshold = 3 (consecutive 401s within FailureWindowSec)
//   - FailureWindowSec = 60 (sliding window for the counter)
//   - CoolingSec       = 900 (15 min TTL on Redis auth_degraded marker)
//   - CacheRefreshSec  = 30  (each gateway pulls degraded keys every N sec)
//
// Hot-reloadable via PlatformConfig Pub/Sub. Field names mirror yaml
// schema for cold-start convenience.
type AuthHealthConfig struct {
	FailureThreshold int `json:"failure_threshold,omitempty"`
	FailureWindowSec int `json:"failure_window_sec,omitempty"`
	CoolingSec       int `json:"cooling_sec,omitempty"`
	CacheRefreshSec  int `json:"cache_refresh_sec,omitempty"`
}

// IsZero reports whether the config carries no overrides. Applier uses
// this to leave the in-code defaults intact when publisher omits the
// auth_health block entirely.
func (c AuthHealthConfig) IsZero() bool {
	return c == (AuthHealthConfig{})
}

// Default values for AuthHealthConfig — kept in one place so cmd/gateway
// and any test fixture see the same numbers without re-deriving from yaml.
// See AuthHealthConfig doc for the rationale on each value.
const (
	DefaultAuthHealthFailureThreshold = 3
	DefaultAuthHealthFailureWindowSec = 60
	DefaultAuthHealthCoolingSec       = 900
	DefaultAuthHealthCacheRefreshSec  = 30
)

// RetryBudgetConfig captures the three independent retry-budget axes
// surfaced via PlatformConfig. The executor enforces them; CP writes
// values consistent with the prevention spec — typical production:
// max_keys_per_provider=1~2, max_providers=3, total_wall_time_ms=5000.
type RetryBudgetConfig struct {
	MaxKeysPerProvider int   `json:"max_keys_per_provider,omitempty"`
	MaxProviders       int   `json:"max_providers,omitempty"`
	TotalWallTimeMs    int64 `json:"total_wall_time_ms,omitempty"`
}

// Default retry budget values (B4 safety net). These apply only when
// PlatformConfig.RetryBudget has all three axes set to zero — i.e. the
// caller did not configure retry_budget at all. If ANY axis is non-zero,
// the user is treated as having configured retry_budget explicitly and
// every zero on other axes is preserved as "unlimited for that axis".
//
// Rationale: unconfigured retry_budget = unbounded retry tail. A single
// slow upstream can drag every request to the global timeout, exhausting
// concurrency. Production-safe defaults bound the blast radius without
// blocking operators who explicitly want "unlimited" on a particular axis.
const (
	DefaultRetryBudgetMaxKeysPerProvider = 2
	DefaultRetryBudgetMaxProviders       = 3
	DefaultRetryBudgetTotalWallTimeMs    = 5000
)

// ApplyDefaults applies the safety-net defaults documented above. Returns
// true when defaults were applied (all three axes were zero on entry),
// false when the caller had configured retry_budget explicitly. Callers
// can use the return value to log the choice (e.g. "applied safe defaults
// because PlatformConfig had no retry_budget").
func (c *RetryBudgetConfig) ApplyDefaults() bool {
	if c == nil {
		return false
	}
	if c.MaxKeysPerProvider != 0 || c.MaxProviders != 0 || c.TotalWallTimeMs != 0 {
		return false
	}
	c.MaxKeysPerProvider = DefaultRetryBudgetMaxKeysPerProvider
	c.MaxProviders = DefaultRetryBudgetMaxProviders
	c.TotalWallTimeMs = DefaultRetryBudgetTotalWallTimeMs
	return true
}

// DisclosurePolicy is the platform-level disclosure mode. JSON tags
// match control-server's dataplane.DisclosurePolicy so the policy
// round-trips lossless via Redis.
type DisclosurePolicy struct {
	Mode      string               `json:"mode,omitempty"`
	Overrides *DisclosureOverrides `json:"overrides,omitempty"`
}

// DisclosureOverrides is per-field control surface for Mode="custom"
// (reserved for future use; preset modes ignore this).
type DisclosureOverrides struct {
	ExposeProviderName           *bool  `json:"expose_provider_name,omitempty"`
	ExposeUpstreamStatus         *bool  `json:"expose_upstream_status,omitempty"`
	ExposeUpstreamRawBody        *bool  `json:"expose_upstream_raw_body,omitempty"`
	ExposeActualModel            *bool  `json:"expose_actual_model,omitempty"`
	PassThroughSystemFingerprint *bool  `json:"passthrough_system_fingerprint,omitempty"`
	ModelFieldStrategy           string `json:"model_field_strategy,omitempty"`
}

// SecurityPolicy is stored as gw:security:policy String.
// 通过高优 Pub/Sub 通道推送。
type SecurityPolicy struct {
	// SchemaVersion lets readers route to the correct decoder during
	// rolling upgrades. Current emit = SecurityPolicySchemaVersion. Old
	// wire without this field decodes as 0 ("v0 historical" lane).
	SchemaVersion int `json:"schema_version,omitempty"`
	// Revision per-write generation, aligned with sibling config domains.
	// Wave A (2026-05-22): SecurityPolicy was the one domain lacking both
	// SchemaVersion and Revision; added together so it participates in
	// the same upgrade-order matrix as every other config domain.
	Revision    int64    `json:"revision,omitempty"`
	RevokedKeys []string `json:"revoked_keys"` // key_hash list
	BlockedIPs  []string `json:"blocked_ips"`  // IP / CIDR list
	UpdatedAt   int64    `json:"updated_at"`   // Unix timestamp
}
