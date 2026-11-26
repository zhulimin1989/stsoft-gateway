package model

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/tokenplatform/gateway/internal/capabilityprofile"
)

// Storage model (Phase 3, 2026-05-27 hot-path snapshot §12/§13):
// the model→routes view is an IMMUTABLE map published behind an
// atomic.Pointer. Readers (Resolve / AllModels / ModelCount) Load the
// current map lock-free; writers (SwapModels / SwapRouting / Audit /
// InjectSingleModel) build a complete new map and Store it in one atomic
// op (copy-on-write, serialized by modelsMu). This eliminates the former
// Purge→Put window of the TTLCache implementation, during which a
// concurrent Resolve could miss and fall through to Redis.
//
// History: the prior backing store was a hashicorp expirable.LRU
// (cap=1000, TTL=0). TTL was already disabled (#70 2026-05-27) because
// the catalog is a MIRROR of Redis-resident data kept current by Pub/Sub
// model_catalog_* events + the 30s periodic refresh, not a perf cache
// that re-fetches on miss. The LRU cap (1000, vs ~50 production models)
// effectively never evicted. Dropping both for an atomic snapshot is
// therefore behavior-preserving on the hot path while making swaps
// race-free. The miss-fallback (Resolve) and all-models fallback
// (AllModels) survive only as startup / safety-net paths — see §12.

// ModelCatalog is the gateway's in-memory model directory. The model→routes
// view is an immutable map behind an atomic.Pointer (see "Storage model"
// above): reads are lock-free Loads, writes are copy-on-write Stores
// serialized by modelsMu, so a swap is atomic and never exposes a
// half-written / empty view to a concurrent Resolve.
//
// Thread-safe: model reads/writes use the atomic pointer + modelsMu;
// sync.RWMutex (mu) separately protects the auxiliary maps (AliasModels /
// FallbackModels / etc.) and the fallback/audit callback fields.
type ModelCatalog struct {
	mu sync.RWMutex
	// models holds the current immutable model→routes snapshot. Always
	// non-nil after NewModelCatalog. Read lock-free via loadModels();
	// replaced wholesale via storeModels() under modelsMu. Unexported so
	// the storage substitution can't be broken by accident from outside.
	models   atomic.Pointer[map[string][]ModelRoute]
	modelsMu sync.Mutex // serializes copy-on-write writers of `models`

	AliasModels          map[string]string      `json:"alias_models,omitempty"`    // model alias -> canonical model
	FallbackModels       map[string]string      `json:"fallback_models,omitempty"` // model → fallback model
	DefaultStrategies    map[string]string      `json:"default_strategies,omitempty"`
	DefaultRoutePolicies map[string]RoutePolicy `json:"default_route_policies,omitempty"`
	PlatformRoutePolicy  RoutePolicy            `json:"platform_route_policy,omitempty"`

	// missFallback is consulted by Resolve when the in-memory cache has no
	// entry for the requested model. The directive is "real miss is only
	// after Redis also said no" — wire this in configsync to perform the
	// per-model Redis HGET + write-back so subsequent Resolve calls hit
	// memory. nil = legacy behavior (in-memory only). Set via SetMissFallback.
	missFallback func(modelID string) []ModelRoute

	// auditFetcher returns the set of model IDs currently present in
	// Redis (HGETALL gw:routes is the canonical source). Used by Audit
	// to drop in-memory entries that Redis no longer has — converging on
	// state when a Pub/Sub delete event was missed. nil = audit no-op.
	// Set via SetAuditFetcher.
	auditFetcher func(ctx context.Context) (map[string]struct{}, error)

	// allModelsFallback is the enumeration counterpart to missFallback.
	// Post Phase 3 the snapshot is immutable and never expires, so this is
	// no longer about TTL expiry (#70's original cause). It now fires only
	// when AllModels() finds a GENUINELY empty snapshot — startup before
	// the first load completes, or Redis confirmed empty — to load the full
	// set from Redis and publish it so subsequent calls hit memory.
	//
	// Returns the full {modelID → routes} snapshot from Redis. nil = no
	// fallback wired (test fixtures); AllModels then returns an empty map.
	// Set via SetAllModelsFallback.
	allModelsFallback func() map[string][]ModelRoute
}

// ModelRoute represents one way to serve a logical model.
type ModelRoute struct {
	ProviderID    string   `json:"provider_id"`
	UpstreamName  string   `json:"upstream_name"`
	BaseURL       string   `json:"base_url"`
	AuthType      string   `json:"auth_type"`
	Priority      int      `json:"priority"`
	Weight        int      `json:"weight"`
	MaxOutput     int      `json:"max_output"`
	ContextWindow int      `json:"context_window,omitempty"`
	Capabilities  []string `json:"capabilities,omitempty"`
	CreatedAt     int64    `json:"created_at,omitempty"`
	APIVersion    string   `json:"api_version,omitempty"` // provider-specific API version override; empty = use adapter default
	AnthropicBeta string   `json:"anthropic_beta,omitempty"`
	// PR-22AB: ModelRoute.Adapter removed — see RouteEntry comment in configsync/types.go.
	Tags               []string                                        `json:"tags,omitempty"` // tags for tag-based routing (from RouteEntry.Tags)
	ComplianceTags     []string                                        `json:"compliance_tags,omitempty"`
	Compliance         CompliancePolicy                                `json:"compliance,omitempty"`
	RequestParamPolicy map[string]capabilityprofile.RequestParamPolicy `json:"request_param_policy,omitempty"`
	// ProtocolStrategy and ProtocolStrategyOverride are retired route-level
	// loss switches (ADR-0015 S1). They remain in the JSON contract so old
	// catalog snapshots still parse, but the gateway never consumes them:
	// binding selection is driven by the provider's protocol bindings and,
	// on the dedicated lane, by the endpoint's explicit channel (ADR-0014).
	ProtocolStrategy         string  `json:"protocol_strategy,omitempty"`
	ProtocolStrategyOverride *string `json:"protocol_strategy_override,omitempty"`
	// OwnedBy mirrors ModelCatalogEntry.OwnedBy — the ORIGINAL vendor of
	// the logical model (e.g. "anthropic" for Claude). Distinct from
	// ProviderID which is the routing target (could be a proxy / mirror).
	// /v1/models reports OwnedBy; falls back to ProviderID when publisher
	// did not populate it (older deploys / dev fixtures).
	OwnedBy string `json:"owned_by,omitempty"`
}

// keyPoolSnapshot is the immutable view published behind KeyPool.ptr.
// Writers build a complete new snapshot and atomically Store it; readers
// Load lock-free. A published snapshot is never mutated in place.
type keyPoolSnapshot struct {
	byProvider         map[string][]PoolKey // provider_id (or provider:model) → keys
	byProviderStrategy map[string]string    // per-pool selector strategy; "" = planner default
}

// KeyPool holds available upstream credentials indexed by provider, behind
// an atomic.Pointer immutable snapshot (Phase 4, hot-path snapshot §13):
// planner reads are lock-free and never observe a half-written swap; the
// selector receives defensive copies so it can't mutate the snapshot in
// place. The legacy per-account dimension was removed — design §5.3:
// PoolKey.AccountID no longer participates in routing. Thread-safe.
type KeyPool struct {
	ptr atomic.Pointer[keyPoolSnapshot]
}

func (p *KeyPool) load() *keyPoolSnapshot {
	if s := p.ptr.Load(); s != nil {
		return s
	}
	return &keyPoolSnapshot{}
}

// PoolKeyStatus enumerates the legal values of PoolKey.Status. Selectors
// only admit Status==PoolKeyStatusEnabled into request planning; anything
// else (disabled / decrypt_failed / auth_degraded) is excluded but kept
// in the snapshot so admindebug + ops can see the full picture, including
// why a key is out of rotation.
//
// PR-22BA (2026-05-22): PoolKeyStatusAuthDegraded added for runtime-detected
// upstream 401/403 failures — set ONLY by internal/runtime/auth_health when
// a PoolKey has produced enough consecutive 401s to be considered rejected
// by upstream. Never written to publisher; lives in Redis health mirror
// (gw2:key_health:auth_degraded:{key_id}) with TTL. Combined with admin-set
// Status via EffectiveStatusOf so admin intent stays distinguishable from
// gateway-observed runtime state.
const (
	PoolKeyStatusEnabled       = "enabled"
	PoolKeyStatusDisabled      = "disabled"
	PoolKeyStatusDecryptFailed = "decrypt_failed"
	PoolKeyStatusAuthDegraded  = "auth_degraded"
)

// EffectiveStatusOf combines the admin-set PoolKey.Status (publisher
// intent) with a gateway-observed runtimeStatus into the final
// "is this key usable" verdict. Admin intent dominates: a key marked
// disabled or decrypt_failed by publisher stays that way regardless of
// runtime observation — the more-informative admin reason should not be
// silently overwritten by a generic runtime label. Only Status==enabled
// keys can be further degraded by the runtime observation (typically
// auth_degraded after repeated upstream 401/403).
//
// runtimeStatus = "" means "no runtime concern"; otherwise it should be
// one of the PoolKeyStatus* values gateway sets at runtime (currently
// only PoolKeyStatusAuthDegraded).
func EffectiveStatusOf(adminStatus, runtimeStatus string) string {
	if adminStatus != PoolKeyStatusEnabled {
		return adminStatus
	}
	if runtimeStatus != "" {
		return runtimeStatus
	}
	return PoolKeyStatusEnabled
}

// PoolKey is a runtime representation of a provider credential.
type PoolKey struct {
	ID         string `json:"id"`
	Alias      string `json:"alias,omitempty"` // human-readable label; shown in logs instead of raw ID
	ProviderID string `json:"provider_id"`
	// ProviderAccountRef is a stable, non-secret control-plane identity for
	// statement reconciliation across credential rotation. Empty means the
	// control plane has not supplied one; never fall back to ID.
	ProviderAccountRef string `json:"provider_account_ref,omitempty"`
	Plaintext          string `json:"-"`
	Priority           int    `json:"priority"`
	Weight             int    `json:"weight"`
	Status             string `json:"status"`
	// StatusReason is operator-facing text explaining why Status != enabled.
	// Populated by configsync when a key fails KMS decrypt at startup or
	// runtime reload; surfaced via admindebug so ops doesn't have to grep
	// logs to know why a key is excluded from rotation. Never serialized
	// back to publisher — gateway is the sole writer of this field at
	// runtime.
	StatusReason string `json:"status_reason,omitempty"`
	IsCooling    bool   `json:"is_cooling"`
	RPMLimit     int    `json:"rpm_limit"`
	TPMLimit     int    `json:"tpm_limit"`
	// EnforceModelWhitelist + AllowedModels control which logical models
	// this upstream key may serve. Mirrors KeyMeta's two-state semantics
	// (false ⇒ unrestricted; true ⇒ AllowedModels is the strict allow
	// list). Populated by configsync.buildKeyPool from the matching
	// KeyPoolEntry fields; legacy data unmarshal as false → unchanged
	// behaviour.
	EnforceModelWhitelist bool     `json:"enforce_model_whitelist,omitempty"`
	AllowedModels         []string `json:"allowed_models,omitempty"`
}

// IsModelAllowed reports whether this upstream key may serve the given
// logical model. Two-state semantics, mirrors KeyMeta.IsModelAllowed:
//   - nil receiver ⇒ false (deny). Belt-and-braces; nil shouldn't reach
//     here under normal flow.
//   - EnforceModelWhitelist=false ⇒ true (no enforcement). AllowedModels
//     contents are ignored.
//   - EnforceModelWhitelist=true  ⇒ strict case-sensitive list check.
//     Empty AllowedModels under enforce=true denies all (publisher
//     contract: enforce=true ⇒ list non-empty; we deny defensively when
//     publisher violates it).
//
// IsEnabled reports admin intent ONLY: publisher said this key is
// in rotation. Decoupled from runtime readiness (KMS plaintext) so
// admindebug / metrics can distinguish "publisher disabled the key"
// from "key is on but KMS hasn't decrypted it yet".
//
// admin intent layer:
//   - enabled        → IsEnabled=true
//   - disabled       → IsEnabled=false  (publisher turned it off)
//   - decrypt_failed → IsEnabled=false  (publisher pushed broken cipher)
//   - auth_degraded  → IsEnabled=false  (gateway runtime marked dead)
func (k *PoolKey) IsEnabled() bool {
	return k != nil && k.Status == PoolKeyStatusEnabled
}

// IsUsable reports whether the key is available for upstream dispatch
// RIGHT NOW — admin enabled AND plaintext is decoded. Why a separate
// method from IsEnabled:
//
//   - IsEnabled = "should we route to this key" (admin intent)
//   - IsUsable  = "can we actually dispatch right now" (runtime ready)
//
// A key can be admin-enabled but runtime-not-usable when KMS decryption
// is in flight or has transiently failed (plaintext empty for some
// reload cycles). Planner MUST filter on IsUsable, not IsEnabled —
// otherwise an empty Authorization header reaches the upstream, returns
// 401, trips CB / Quarantine. The CB ends up holding "evidence" about
// a problem whose root cause is gateway-side, not upstream-side.
//
// Reference incident 2026-05-25: CB stuck in Open for hours because
// (a) KMS decrypt failed → Plaintext empty, (b) planner picked the key
// anyway, (c) upstream returned 401 → Quarantine, (d) ModelProber tried
// to recover but skipped silently because Plaintext was empty.
// IsUsable() gating at planner time short-circuits the entire chain.
func (k *PoolKey) IsUsable() bool {
	return k.IsEnabled() && k.Plaintext != ""
}

// UnusableReason returns a short tag for slog / FilterReason attrs when
// IsUsable() is false. Empty when the key is usable. Granular so ops
// runbook can route "decrypt_failed" → KMS team and "admin_disabled"
// → publisher operator.
func (k *PoolKey) UnusableReason() string {
	if k == nil {
		return "nil_key"
	}
	switch k.Status {
	case PoolKeyStatusDisabled:
		return "admin_disabled"
	case PoolKeyStatusDecryptFailed:
		return "decrypt_failed"
	case PoolKeyStatusAuthDegraded:
		return "auth_degraded"
	}
	if k.Status != PoolKeyStatusEnabled {
		return "status_" + k.Status
	}
	if k.Plaintext == "" {
		return "plaintext_unavailable"
	}
	return ""
}

func (k *PoolKey) IsModelAllowed(logicalModel string) bool {
	if k == nil {
		return false
	}
	if !k.EnforceModelWhitelist {
		return true
	}
	return slices.Contains(k.AllowedModels, logicalModel)
}

func NewModelCatalog() *ModelCatalog {
	c := &ModelCatalog{
		AliasModels:          make(map[string]string),
		FallbackModels:       make(map[string]string),
		DefaultStrategies:    make(map[string]string),
		DefaultRoutePolicies: make(map[string]RoutePolicy),
	}
	empty := make(map[string][]ModelRoute)
	c.models.Store(&empty)
	return c
}

// loadModels returns the current immutable model→routes snapshot. The
// returned map MUST be treated as read-only: writers never mutate a
// published map in place (copy-on-write), so a Loaded map is safe to read
// concurrently without a lock. Never nil after NewModelCatalog.
func (c *ModelCatalog) loadModels() map[string][]ModelRoute {
	if p := c.models.Load(); p != nil {
		return *p
	}
	return nil
}

// storeModels publishes m as the new immutable snapshot. Callers that
// read-modify-write (InjectSingleModel / Audit) MUST hold modelsMu around
// the load→build→store sequence so concurrent writers can't lose updates;
// whole-replacement callers (SwapModels / SwapRouting) also take modelsMu
// for a single consistent writer discipline. m must not be mutated after
// being passed here.
func (c *ModelCatalog) storeModels(m map[string][]ModelRoute) {
	c.models.Store(&m)
}

func NewKeyPool() *KeyPool {
	p := &KeyPool{}
	p.ptr.Store(&keyPoolSnapshot{
		byProvider:         make(map[string][]PoolKey),
		byProviderStrategy: make(map[string]string),
	})
	return p
}

// Resolve looks up routes for a logical model name. Thread-safe.
//
// When the in-memory map has no entry and a miss-fallback is registered
// (typically wires through to a per-model Redis HGET in configsync), Resolve
// invokes the fallback OUTSIDE the read lock and returns whatever it produces.
// This implements the "real miss only after Redis also confirms absent" rule:
// in-memory absence alone never declares a model missing.
func (c *ModelCatalog) Resolve(logicalModel string) []ModelRoute {
	if routes, ok := c.loadModels()[logicalModel]; ok && len(routes) > 0 {
		return routes
	}

	c.mu.RLock()
	fallback := c.missFallback
	c.mu.RUnlock()

	if fallback != nil {
		return fallback(logicalModel)
	}
	return nil
}

// SetMissFallback installs a callback consulted by Resolve when the in-memory
// map has no entry. Pass nil to clear (returns to legacy in-memory-only
// behavior). Thread-safe; safe to swap at runtime.
func (c *ModelCatalog) SetMissFallback(fn func(modelID string) []ModelRoute) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.missFallback = fn
}

// InjectSingleModel inserts (or replaces) one model's routes. Intended as
// the write-back hook from a miss-fallback callback: once Redis confirms
// the model exists, store the resolved routes so subsequent Resolve calls
// hit memory. Copy-on-write: clones the current snapshot, sets the one
// entry, and atomically publishes the new map. All other entries are
// preserved. Thread-safe (serialized by modelsMu).
func (c *ModelCatalog) InjectSingleModel(modelID string, routes []ModelRoute) {
	c.modelsMu.Lock()
	defer c.modelsMu.Unlock()
	cur := c.loadModels()
	next := make(map[string][]ModelRoute, len(cur)+1)
	for k, v := range cur {
		next[k] = v
	}
	next[modelID] = routes
	c.storeModels(next)
}

// AllModels returns a snapshot of every currently-resident, unexpired
// model→routes mapping. The returned map is a fresh copy — caller can
// mutate freely without affecting the catalog. Models that have already
// aged out of the cache are NOT in the snapshot; callers that need a
// guaranteed-complete view should consult Redis directly.
//
// Used by /v1/models listing, admindebug, and config diff utilities.
func (c *ModelCatalog) AllModels() map[string][]ModelRoute {
	cur := c.loadModels()
	if len(cur) > 0 {
		// Fresh copy — caller may mutate freely; the published snapshot
		// must stay immutable.
		out := make(map[string][]ModelRoute, len(cur))
		for k, v := range cur {
			out[k] = v
		}
		return out
	}
	// Snapshot is genuinely empty (startup before first load, or Redis
	// confirmed empty). Post Phase 3 this is no longer a TTL-expiry
	// artifact — with an immutable atomic snapshot entries never age out.
	// The all-models fallback survives only as the startup / safety-net
	// path: when empty AND a fallback is wired, load the full set from
	// Redis and publish it so subsequent calls hit memory.
	c.mu.RLock()
	fb := c.allModelsFallback
	c.mu.RUnlock()
	if fb == nil {
		// Always return a non-nil map so callers can iterate safely.
		return map[string][]ModelRoute{}
	}
	full := fb()
	if len(full) == 0 {
		return map[string][]ModelRoute{}
	}
	// Publish a clone so the map we hand back to the caller stays
	// independent of the immutable snapshot.
	c.modelsMu.Lock()
	stored := make(map[string][]ModelRoute, len(full))
	for k, v := range full {
		stored[k] = v
	}
	c.storeModels(stored)
	c.modelsMu.Unlock()
	return full
}

// SetAllModelsFallback wires the Redis-backed full-set fallback consumed
// by AllModels() when the cache is empty. Mirrors SetMissFallback but
// for enumeration paths (/v1/models, admindebug catalog listings, etc.).
// Safe to call concurrently with AllModels — the field is read under the
// catalog's RLock. Production wires this once at startup from
// configsync.MakeAllModelsFallback. #70 2026-05-27.
func (c *ModelCatalog) SetAllModelsFallback(fb func() map[string][]ModelRoute) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.allModelsFallback = fb
}

// ModelCount returns the number of model entries currently in the cache.
// Used by readiness probes and startup logs. Like AllModels, this counts
// only unexpired entries — a value of 0 right after startup means the
// startup load hasn't populated yet, NOT that Redis has no models.
func (c *ModelCatalog) ModelCount() int {
	return len(c.loadModels())
}

// GetAliasTarget returns the canonical model for the given alias. Thread-safe.
func (c *ModelCatalog) GetAliasTarget(model string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.AliasModels[model]
}

// ResolveAlias follows alias mappings until it reaches a canonical model.
// Returns (model, false) when no alias mapping exists or when a cycle is
// detected, so callers can fail closed on invalid alias configuration.
func (c *ModelCatalog) ResolveAlias(model string) (string, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if model == "" {
		return "", false
	}
	start := model
	current := model
	visited := map[string]struct{}{}
	for {
		if _, seen := visited[current]; seen {
			return start, false
		}
		visited[current] = struct{}{}

		next := c.AliasModels[current]
		if next == "" || next == current {
			return current, current != start
		}
		current = next
	}
}

// GetFallbackModel returns the fallback model for the given model. Thread-safe.
func (c *ModelCatalog) GetFallbackModel(model string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.FallbackModels[model]
}

// GetDefaultStrategy returns the default routing strategy for the given model.
func (c *ModelCatalog) GetDefaultStrategy(model string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.DefaultStrategies[model]
}

func (c *ModelCatalog) GetDefaultRoutePolicy(model string) RoutePolicy {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.DefaultRoutePolicies[model]
}

func (c *ModelCatalog) GetPlatformRoutePolicy() RoutePolicy {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.PlatformRoutePolicy
}

// SwapModels replaces the model-routes view in one shot. ATOMIC with
// respect to concurrent Resolve: a complete new map is built and published
// with a single atomic Store, so a concurrent reader sees either the whole
// old view or the whole new one — never a half-written / empty view. This
// removed the former Purge→Put window. The input map is cloned so later
// caller mutation cannot affect the published snapshot.
func (c *ModelCatalog) SwapModels(newModels map[string][]ModelRoute) {
	next := make(map[string][]ModelRoute, len(newModels))
	for k, v := range newModels {
		next[k] = v
	}
	c.modelsMu.Lock()
	c.storeModels(next)
	c.modelsMu.Unlock()
}

// Swap atomically replaces the model routes and fallback model mapping together.
func (c *ModelCatalog) Swap(newModels map[string][]ModelRoute, fallbackModels map[string]string, defaultStrategies ...map[string]string) {
	c.SwapRouting(newModels, nil, fallbackModels, defaultStrategies...)
}

// SwapRouting replaces model routes, alias mappings, fallback mappings,
// and default strategies together. The routes map is published with a
// single atomic Store (no Purge→Put window); the auxiliary maps
// (AliasModels / FallbackModels / DefaultStrategies) are swapped under the
// catalog's mutex. The two structures are not jointly atomic, but each is
// individually consistent — strictly better than the prior implementation
// and acceptable per design §5.6 (cross-structure version skew is the
// existing, accepted behavior; request-level pinning is Phase 5).
func (c *ModelCatalog) SwapRouting(newModels map[string][]ModelRoute, aliasModels map[string]string, fallbackModels map[string]string, defaultStrategies ...map[string]string) {
	next := make(map[string][]ModelRoute, len(newModels))
	for k, v := range newModels {
		next[k] = v
	}
	c.modelsMu.Lock()
	c.storeModels(next)
	c.modelsMu.Unlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	if aliasModels != nil {
		c.AliasModels = aliasModels
	} else {
		c.AliasModels = make(map[string]string)
	}
	c.FallbackModels = fallbackModels
	if len(defaultStrategies) > 0 && defaultStrategies[0] != nil {
		c.DefaultStrategies = defaultStrategies[0]
	} else {
		c.DefaultStrategies = make(map[string]string)
	}
	c.DefaultRoutePolicies = make(map[string]RoutePolicy)
	c.PlatformRoutePolicy = RoutePolicy{}
}

// --- Auditable ------------------------------------------------------------

// Name identifies this catalog in audit logs and metrics.
// Implements cache.Auditable.
func (c *ModelCatalog) Name() string { return "model_catalog" }

// Audit reconciles the cache's resident model IDs against Redis. Any
// model ID present in the cache but absent from the auditFetcher's
// result is dropped — converging on state when a Pub/Sub delete event
// was missed. Audit does NOT actively populate the cache: missing
// entries are lazy-loaded by the miss-fallback on the next Resolve.
//
// Returns nil when no audit source is configured (SetAuditFetcher never
// called); errors only when the fetcher itself fails. Implements
// cache.Auditable.
func (c *ModelCatalog) Audit(ctx context.Context) error {
	c.mu.RLock()
	fetcher := c.auditFetcher
	c.mu.RUnlock()
	if fetcher == nil {
		return nil
	}

	redisIDs, err := fetcher(ctx)
	if err != nil {
		return err
	}

	// Copy-on-write: build the surviving set, publish only if something was
	// dropped. fetcher ran without any lock held; the COW happens under
	// modelsMu so it can't race a concurrent Swap/Inject.
	c.modelsMu.Lock()
	defer c.modelsMu.Unlock()
	cur := c.loadModels()
	var removed []string
	next := make(map[string][]ModelRoute, len(cur))
	for modelID, routes := range cur {
		if _, exists := redisIDs[modelID]; exists {
			next[modelID] = routes
		} else {
			removed = append(removed, modelID)
		}
	}
	if len(removed) > 0 {
		c.storeModels(next)
		slog.Info("model_catalog audit: dropped stale entries Redis no longer has",
			"count", len(removed),
			"model_ids", removed,
			"hint", "Pub/Sub delete event likely missed; snapshot converged via periodic audit")
	}
	return nil
}

// SetAuditFetcher installs the Redis-side enumeration callback used by
// Audit. Typically wired in configsync to HGETALL gw:routes and return
// the set of model IDs. Thread-safe; safe to swap at runtime.
func (c *ModelCatalog) SetAuditFetcher(fn func(ctx context.Context) (map[string]struct{}, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.auditFetcher = fn
}

// --- JSON ---------------------------------------------------------------

// modelCatalogJSON is the wire shape used by MarshalJSON. Mirrors the
// pre-cache layout so admindebug / config diff consumers that decode the
// payload (or pretty-print it) keep working unchanged.
type modelCatalogJSON struct {
	Models               map[string][]ModelRoute `json:"models"`
	AliasModels          map[string]string       `json:"alias_models,omitempty"`
	FallbackModels       map[string]string       `json:"fallback_models,omitempty"`
	DefaultStrategies    map[string]string       `json:"default_strategies,omitempty"`
	DefaultRoutePolicies map[string]RoutePolicy  `json:"default_route_policies,omitempty"`
	PlatformRoutePolicy  RoutePolicy             `json:"platform_route_policy,omitempty"`
}

// MarshalJSON exposes the catalog as the same shape it used to have when
// Models was a plain exported map. The "models" payload is a Snapshot of
// the cache — only unexpired entries. See AllModels for the same caveat.
func (c *ModelCatalog) MarshalJSON() ([]byte, error) {
	// models is loaded lock-free (immutable snapshot, safe to read
	// concurrently); the aux maps need the RLock.
	models := c.loadModels()
	c.mu.RLock()
	defer c.mu.RUnlock()
	return json.Marshal(modelCatalogJSON{
		Models:               models,
		AliasModels:          c.AliasModels,
		FallbackModels:       c.FallbackModels,
		DefaultStrategies:    c.DefaultStrategies,
		DefaultRoutePolicies: c.DefaultRoutePolicies,
		PlatformRoutePolicy:  c.PlatformRoutePolicy,
	})
}

func (c *ModelCatalog) SetRoutePolicyDefaults(modelPolicies map[string]RoutePolicy, platformPolicy RoutePolicy) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if modelPolicies == nil {
		c.DefaultRoutePolicies = make(map[string]RoutePolicy)
	} else {
		c.DefaultRoutePolicies = modelPolicies
	}
	c.PlatformRoutePolicy = platformPolicy
}

// GetKeys returns available keys for a provider+model combination. Thread-safe.
// Uses byProviderModel for precise matching, falls back to byProvider if no model-specific keys.
func (p *KeyPool) GetKeys(providerID string, modelHints ...string) []PoolKey {
	snap := p.load()

	var keys []PoolKey
	// Try precise provider:model lookup first, then provider-only.
	if len(modelHints) > 0 && modelHints[0] != "" {
		keys = snap.byProvider[providerID+":"+modelHints[0]]
	}
	if len(keys) == 0 {
		keys = snap.byProvider[providerID]
	}

	var available []PoolKey
	for i := range keys {
		k := keys[i]
		if (&k).IsEnabled() && !k.IsCooling {
			available = append(available, k)
		}
	}
	return available
}

// GetKeysWithStrategy returns ALL keys for the provider (no Status / cooling
// pre-filter), plus the configured key-selection strategy. The caller
// (planner / runtime_explain) is responsible for filtering on status,
// cooling, CB health, auth_health etc. — keeping the filter logic in one
// place gives the planner full observability into rejection reasons (it
// can distinguish "no keys configured" from "all keys decrypt_failed" /
// "all keys cooling" / "all keys CB-open" — pre-2af3888 GetKeysWithStrategy
// pre-filtered Status, so planner saw 0 keys and reported "no_keys_configured"
// even for KMS / admin issues).
//
// Empty strategy = "no override; planner falls back to its default key selector".
func (p *KeyPool) GetKeysWithStrategy(providerID string, modelHints ...string) ([]PoolKey, string) {
	snap := p.load()

	var keys []PoolKey
	var strategy string

	if len(modelHints) > 0 && modelHints[0] != "" {
		ck := providerID + ":" + modelHints[0]
		keys = snap.byProvider[ck]
		strategy = snap.byProviderStrategy[ck]
	}

	if len(keys) == 0 {
		keys = snap.byProvider[providerID]
		if strategy == "" {
			strategy = snap.byProviderStrategy[providerID]
		}
	}

	// Return a defensive copy so caller mutations don't leak into the
	// immutable snapshot (selectors must not mutate in place).
	out := make([]PoolKey, len(keys))
	copy(out, keys)
	return out, strategy
}

// ProviderKeys returns the provider→keys view of the current snapshot as a
// shallow copy (fresh top-level map; key slices shared with the snapshot,
// matching SwapModels' publish discipline). Copying — instead of handing out
// the snapshot's internal map — makes the immutability guarantee structural
// rather than a "callers must not write" convention: a misbehaving caller can
// no longer pollute the published snapshot or race concurrent readers. The
// only call site is startup wiring, so the copy is not on the hot path.
func (p *KeyPool) ProviderKeys() map[string][]PoolKey {
	cur := p.load().byProvider
	out := make(map[string][]PoolKey, len(cur))
	for k, v := range cur {
		out[k] = v
	}
	return out
}

// ProviderCount returns the number of providers that currently have a key
// pool. Nil-safe so readiness checks can call it on a possibly-nil pool.
func (p *KeyPool) ProviderCount() int {
	if p == nil {
		return 0
	}
	return len(p.load().byProvider)
}

// SetProviderKeys copy-on-write upserts one provider's keys, preserving all
// other providers. Replaces direct writes to the former exported Keys field
// (pool.Keys["p"] = ks → pool.SetProviderKeys("p", ks)). Publishes a new
// immutable snapshot atomically.
func (p *KeyPool) SetProviderKeys(providerID string, keys []PoolKey) {
	cur := p.load()
	nextKeys := make(map[string][]PoolKey, len(cur.byProvider)+1)
	for k, v := range cur.byProvider {
		nextKeys[k] = v
	}
	nextKeys[providerID] = keys
	strat := make(map[string]string, len(cur.byProviderStrategy))
	for k, v := range cur.byProviderStrategy {
		strat[k] = v
	}
	p.ptr.Store(&keyPoolSnapshot{byProvider: nextKeys, byProviderStrategy: strat})
}

// SwapKeys replaces the provider→keys view in one atomic publish (legacy /
// test entry point). Strategy map is reset to empty.
func (p *KeyPool) SwapKeys(newKeys map[string][]PoolKey) {
	p.SwapAllWithStrategy(newKeys, nil)
}

// SwapAllWithStrategy atomically publishes a new snapshot (provider keys +
// per-pool strategy) with a single Store — no swap window. A nil map is
// treated as empty.
//
// The top-level maps are CLONED before publish (same discipline as
// ModelCatalog.SwapModels): the published snapshot must never alias a map the
// caller retains, otherwise a later caller-side mutation races concurrent
// snapshot readers. Key slices are shared by reference — loaders rebuild
// slices rather than mutating them in place, and GetKeysWithStrategy hands
// readers a defensive copy.
func (p *KeyPool) SwapAllWithStrategy(byProvider map[string][]PoolKey, byProviderStrategy map[string]string) {
	nextKeys := make(map[string][]PoolKey, len(byProvider))
	for k, v := range byProvider {
		nextKeys[k] = v
	}
	nextStrat := make(map[string]string, len(byProviderStrategy))
	for k, v := range byProviderStrategy {
		nextStrat[k] = v
	}
	p.ptr.Store(&keyPoolSnapshot{
		byProvider:         nextKeys,
		byProviderStrategy: nextStrat,
	})
}

// SwapFrom atomically replaces this pool with a snapshot cloned from other.
func (p *KeyPool) SwapFrom(other *KeyPool) {
	if other == nil {
		p.SwapAllWithStrategy(make(map[string][]PoolKey), make(map[string]string))
		return
	}
	o := other.load()
	p.SwapAllWithStrategy(clonePoolKeyMap(o.byProvider), cloneStringMap(o.byProviderStrategy))
}

func cloneStringMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return make(map[string]string)
	}
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func clonePoolKeyMap(src map[string][]PoolKey) map[string][]PoolKey {
	if len(src) == 0 {
		return make(map[string][]PoolKey)
	}
	dst := make(map[string][]PoolKey, len(src))
	for key, values := range src {
		if len(values) == 0 {
			dst[key] = nil
			continue
		}
		copied := make([]PoolKey, len(values))
		copy(copied, values)
		dst[key] = copied
	}
	return dst
}
