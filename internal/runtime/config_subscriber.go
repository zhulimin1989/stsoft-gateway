package runtime

import (
	"context"
	"encoding/json"
	"log/slog"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// UpdateMessage is the Pub/Sub message format for config updates.
type UpdateMessage struct {
	Type       string           `json:"type"` // model_update / model_delete / keypool_update / key_revoke / key_update / security_update / platform_update / tenant_update / tenant_revoke
	ModelID    string           `json:"model_id,omitempty"`
	ProductID  string           `json:"product_id,omitempty"`
	ProviderID string           `json:"provider_id,omitempty"`
	PoolField  string           `json:"pool_field,omitempty"` // {account_id}:{model_id}
	KeyHash    string           `json:"key_hash,omitempty"`
	TenantID   string           `json:"tenant_id,omitempty"`
	Revision   int64            `json:"revision,omitempty"`
	Revisions  map[string]int64 `json:"revisions,omitempty"`

	// Kind/Scope follow control-server spec 2026-05-11-provider-data-platform-design §9.4 / §10.3.
	// `{"kind":"override","scope":"<scope_key>"}` triggers OverrideCache reload.
	// Kept alongside `Type` so other domains can adopt the same shape without colliding.
	Kind  string `json:"kind,omitempty"`  // "override" (v1); future kinds extend here
	Scope string `json:"scope,omitempty"` // routing scope_key when kind=override
}

// ConfigSubscriber listens to Redis Pub/Sub and incrementally updates gateway runtime data.
// Design ref: 网关功能.md 八-3 配置热更新
// IPBlocklistUpdater is called when SecurityPolicy.BlockedIPs changes.
type IPBlocklistUpdater interface {
	UpdateBlocklist(ips []string)
}

// RevokedKeysUpdater is called when SecurityPolicy.RevokedKeys changes.
// Wired by cmd/gateway/wire_runtime.go to auth.RevokedKeysChecker so the
// SRE / user-namespace SADD path actually flips the gateway's admission
// view — without this hook the chain only saw the unmodified KeyMeta
// status, leaving disabled keys still admitted.
type RevokedKeysUpdater interface {
	UpdateRevokedSet(hashes []string)
}

type cacheInvalidator interface {
	InvalidateAll()
}

type ConfigSubscriber struct {
	redis        infra.RedisClient
	loader       *configsync.ConfigLoader
	gwConfig     *configsync.GatewayConfig
	catalog      *model.ModelCatalog
	keyPool      *model.KeyPool
	keyMetaStore *auth.RedisKeyMetaStore
	limitStore   cacheInvalidator
	ipBlocklist  IPBlocklistUpdater
	revokedKeys  RevokedKeysUpdater
	postLoadHook func(*configsync.GatewayConfig) error
	platformHook func(*configsync.PlatformConfig)
	keyPoolState *KeyPoolState
	scopedCB     *ScopedCB                   // routes scoped health updates to fine-grained CB
	overrideHook func(context.Context) error // routing override cache reload trigger
	// readinessRecheck is called after every successful commit (topology /
	// credential / platform / security) so the pod can self-heal from a
	// gateway-booted-before-Redis-was-seeded race: the startup MarkReady call
	// fails closed when catalog / keypool are empty; after the first round
	// of publisher writes arrives via Pub/Sub, this callback re-opens the
	// gate. nil = pre-wired test / dev callers that don't care about the
	// readiness gate at all.
	readinessRecheck func(*model.ModelCatalog, *model.KeyPool)
	applyMu          sync.Mutex
	revisions        configRevisions
	wg               sync.WaitGroup
	newTicker        func(time.Duration) configSubscriberTicker
	after            func(time.Duration) <-chan time.Time

	// providersMu guards reads of gwConfig.Providers from concurrent
	// reload writers. PR-22AN.2: commitTopology / commitFullSnapshot
	// updates gwConfig.Providers (via `*s.gwConfig = *cfg`) without
	// taking applyMu on the read path, so a Plan() call concurrent
	// with reload could race on the map header. This RWMutex makes the
	// providers map specifically safe to snapshot.
	providersMu sync.RWMutex

	// providerRegistry is the in-memory cache + miss-fallback + audit
	// path for provider lookups. NewConfigSubscriber initialises an
	// empty registry pre-seeded from gwConfig.Providers; wire layer
	// later calls SetProviderRegistry to swap in the production version
	// (with Redis fallback + auditor registration). Get() consults this
	// registry so the "real miss only after Redis also confirms absent"
	// rule applies on the provider hot path.
	providerRegistry *configsync.ProviderRegistry
}

type configSubscriberTicker interface {
	Chan() <-chan time.Time
	Stop()
}

type systemConfigSubscriberTicker struct {
	ticker *time.Ticker
}

func newSystemConfigSubscriberTicker(interval time.Duration) configSubscriberTicker {
	return &systemConfigSubscriberTicker{ticker: time.NewTicker(interval)}
}

func (t *systemConfigSubscriberTicker) Chan() <-chan time.Time {
	return t.ticker.C
}

func (t *systemConfigSubscriberTicker) Stop() {
	t.ticker.Stop()
}

type configDomain string

const (
	configDomainTopology   configDomain = "topology"
	configDomainCredential configDomain = "credential"
	configDomainPlatform   configDomain = "platform"
	configDomainSecurity   configDomain = "security"
)

type configRevisions struct {
	Topology   int64
	Credential int64
	Platform   int64
	Security   int64
}

func NewConfigSubscriber(
	redis infra.RedisClient,
	loader *configsync.ConfigLoader,
	gwConfig *configsync.GatewayConfig,
	catalog *model.ModelCatalog,
	keyPool *model.KeyPool,
	keyMetaStore *auth.RedisKeyMetaStore,
	ipBlocklist IPBlocklistUpdater,
) *ConfigSubscriber {
	// Default ProviderRegistry seeded from gwConfig.Providers. The wire
	// layer overrides via SetProviderRegistry to attach Redis fallback
	// and auditor wiring; tests skipping that step still get a working
	// registry that mirrors gwConfig.Providers.
	registry := configsync.NewProviderRegistry()
	if gwConfig != nil && gwConfig.Providers != nil {
		registry.SwapAll(gwConfig.Providers)
	}
	return &ConfigSubscriber{
		redis:            redis,
		loader:           loader,
		gwConfig:         gwConfig,
		catalog:          catalog,
		keyPool:          keyPool,
		keyMetaStore:     keyMetaStore,
		ipBlocklist:      ipBlocklist,
		providerRegistry: registry,
		newTicker:        newSystemConfigSubscriberTicker,
		after:            time.After,
	}
}

// SetProviderRegistry replaces the internal provider registry with one
// the wire layer has fully configured (Redis miss-fallback + auditor
// registration). The new registry is pre-seeded with the current
// gwConfig.Providers snapshot so the swap is transparent on the hot
// path. Safe to call after NewConfigSubscriber but before Run.
func (s *ConfigSubscriber) SetProviderRegistry(r *configsync.ProviderRegistry) {
	if s == nil || r == nil {
		return
	}
	s.providersMu.Lock()
	defer s.providersMu.Unlock()
	if s.gwConfig != nil && s.gwConfig.Providers != nil {
		r.SwapAll(s.gwConfig.Providers)
	}
	s.providerRegistry = r
}

// SetPostLoadHook registers a hook applied after config is loaded/reloaded and
// before runtime structures are rebuilt. Used by test harnesses to preserve
// mock provider overrides across refreshes.
func (s *ConfigSubscriber) SetPostLoadHook(hook func(*configsync.GatewayConfig) error) {
	s.postLoadHook = hook
}

func (s *ConfigSubscriber) SetKeyPoolState(kps *KeyPoolState) {
	s.keyPoolState = kps
}

func (s *ConfigSubscriber) SetLimitStore(store cacheInvalidator) {
	s.limitStore = store
}

func (s *ConfigSubscriber) SetPlatformHook(hook func(*configsync.PlatformConfig)) {
	s.platformHook = hook
}

// SetScopedCB wires in a ScopedCB for receiving scoped health state updates.
func (s *ConfigSubscriber) SetScopedCB(cb *ScopedCB) {
	s.scopedCB = cb
}

// SetRoutingOverrideHook registers a callback fired when a Pub/Sub message
// of the form {"kind":"override","scope":"<scope_key>"} arrives. The hook
// should HGETALL the override cache and swap the local snapshot. Wired by
// cmd/gateway/wire_runtime.go to routing.OverrideCache.Reload.
//
// The hook receives the same context as handleConfigUpdate (request-bound,
// cancelled when the subscriber stops); implementations should respect it.
func (s *ConfigSubscriber) SetRoutingOverrideHook(hook func(context.Context) error) {
	s.overrideHook = hook
}

// SetRevokedKeysUpdater wires in the auth.RevokedKeysChecker so security
// reloads can swap in the fresh hash set. Optional — when nil the gateway
// silently runs without revoked-key enforcement (pre-2026-05-16 behavior).
func (s *ConfigSubscriber) SetRevokedKeysUpdater(u RevokedKeysUpdater) {
	s.revokedKeys = u
}

// SetReadinessRecheck registers the readiness self-heal callback invoked
// after every successful commit. Wired by cmd/gateway/main.go to
// markReadyIfHealthy so a gateway that booted into a not-ready state
// (Redis seeded after gateway start) can flip the gate open as soon as
// the first publisher-driven hot reload lands.
func (s *ConfigSubscriber) SetReadinessRecheck(fn func(*model.ModelCatalog, *model.KeyPool)) {
	s.readinessRecheck = fn
}

// triggerReadinessRecheck is the internal point all commit paths funnel
// through. Safe on nil callback (pre-wired test paths skip the check).
func (s *ConfigSubscriber) triggerReadinessRecheck() {
	if s.readinessRecheck != nil {
		s.readinessRecheck(s.catalog, s.keyPool)
	}
}

// Start subscribes to both config and security channels, plus periodic full refresh.
// Non-blocking. Call Wait() to block until goroutines exit.
func (s *ConfigSubscriber) Start(ctx context.Context) {
	s.wg.Add(3)
	go s.runSubscriberWithRestart(ctx, "subscribeConfig", s.subscribeConfig)
	go s.runSubscriberWithRestart(ctx, "subscribeSecurity", s.subscribeSecurity)
	go s.runSubscriberWithRestart(ctx, "periodicRefresh", s.periodicRefresh)
	if s.scopedCB != nil {
		s.wg.Add(1)
		go s.runSubscriberWithRestart(ctx, "subscribeHealth", s.subscribeHealth)
	}
	if s.keyPoolState != nil {
		s.wg.Add(1)
		go s.runSubscriberWithRestart(ctx, "subscribeCooling", s.subscribeCooling)
	}
}

// 2026-05-24 audit [B][6]: subscriber goroutines used to terminate
// permanently on panic — recoverSubscriber caught the panic, logged it,
// and let wg.Done run. The dead subscriber stopped firing forever until
// the pod restarted. A single bad Pub/Sub message took keypool /
// security / health / cooling reload offline for the rest of the pod's
// lifetime; the 30s periodic refresh was the only fallback for the
// channels it covered, and `subscribeHealth` / `subscribeCooling` had
// no fallback at all.
//
// runSubscriberWithRestart wraps the subscriber loop in:
//
//   - panic recover via the existing recoverSubscriber logger
//   - bounded exponential backoff (subscriberBaseRestartDelay shifted
//     by restart count, capped at subscriberMaxRestartDelay)
//   - ctx-aware sleep so SIGTERM still cancels promptly during backoff
//   - SubscriberRestartCount() counter exposed for ops monitoring
//
// Clean exit (subscriber fn returns without panicking — e.g., ctx
// cancellation propagated through it) does NOT trigger restart. Only
// recovered panics do.
const (
	subscriberBaseRestartDelay = 100 * time.Millisecond
	subscriberMaxRestartDelay  = 5 * time.Minute
)

// subscriberRestartCount tracks the cumulative number of subscriber
// goroutine restarts triggered by recovered panics. Operators alert
// on a sustained non-zero growth rate — every restart signals a bug
// in the subscriber chain that should be investigated, even though
// the goroutine self-healed.
var subscriberRestartCount atomic.Int64

// SubscriberRestartCount returns the cumulative restart count.
func SubscriberRestartCount() int64 {
	return subscriberRestartCount.Load()
}

func (s *ConfigSubscriber) runSubscriberWithRestart(ctx context.Context, name string, fn func(context.Context)) {
	defer s.wg.Done()
	restarts := 0
	for {
		if ctx.Err() != nil {
			return
		}
		crashed := runSubscriberOnce(ctx, name, fn)
		if !crashed {
			return
		}
		restarts++
		subscriberRestartCount.Add(1)
		backoff := subscriberBackoffDuration(restarts)
		slog.Warn("config subscriber restarting after recovered panic",
			"subscriber", name,
			"restart_count", restarts,
			"backoff", backoff,
		)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return
		}
	}
}

// runSubscriberOnce runs fn in a panic-protected scope and returns
// whether a panic was recovered. Extracted so the restart loop can stay
// linear (no nested deferred-bool tricks).
func runSubscriberOnce(ctx context.Context, name string, fn func(context.Context)) (crashed bool) {
	defer func() {
		if r := recover(); r != nil {
			crashed = true
			slog.Error("config subscriber goroutine panic recovered",
				"subscriber", name,
				"panic_value", r,
				"stack", string(debug.Stack()),
			)
		}
	}()
	fn(ctx)
	return false
}

func subscriberBackoffDuration(restarts int) time.Duration {
	if restarts <= 0 {
		return subscriberBaseRestartDelay
	}
	shift := restarts - 1
	if shift > 12 {
		// Cap shift so the bit-shift doesn't overflow Duration. 12 puts
		// the raw value at ~400s which is already above the cap below.
		shift = 12
	}
	d := subscriberBaseRestartDelay << uint(shift)
	if d > subscriberMaxRestartDelay {
		d = subscriberMaxRestartDelay
	}
	return d
}

// recoverSubscriber is kept for backwards compatibility with any test
// fixture that calls it directly. New code paths route through
// runSubscriberWithRestart instead.
func recoverSubscriber(name string) {
	r := recover()
	if r == nil {
		return
	}
	slog.Error("config subscriber goroutine panic recovered; goroutine exiting (gateway process continues)",
		"subscriber", name,
		"panic_value", r,
		"stack", string(debug.Stack()),
	)
}

// fullAuditEvery is how many 30s ticks pass between forced full reloads.
// 10 ticks ≈ 5 min. The other 9 ticks do the cheap revision-first probe
// and skip LoadAll when nothing changed. The forced tick is the safe-mode
// backstop that converges drift revision comparison can miss (cross-
// publisher revision reordering, design doc §2.2) — it must NOT be removed
// without a publisher single-writer guarantee (strict mode, out of scope).
const fullAuditEvery = 10

// periodicRefresh probes config every 30s. In steady state it does only a
// cheap per-domain revision GET and skips the full LoadAll HGETALL when no
// domain advanced (revision-first, Phase 2). Every fullAuditEvery-th tick
// forces a full reload as the missed-update / reordering backstop.
// Design ref: 网关功能清单 #63 + 2026-05-27 hot-path snapshot §13 Phase 2.
func (s *ConfigSubscriber) periodicRefresh(ctx context.Context) {
	ticker := s.newTicker(30 * time.Second)
	defer ticker.Stop()

	tick := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.Chan():
			tick++
			force := tick%fullAuditEvery == 0
			if err := s.refreshAll(ctx, force); err != nil {
				slog.Warn("periodic config refresh failed", "error", err, "force", force)
				continue
			}
		}
	}
}

// Wait blocks until both subscriber goroutines exit.
func (s *ConfigSubscriber) Wait() {
	s.wg.Wait()
}

func (s *ConfigSubscriber) waitBackoff(ctx context.Context, backoff time.Duration) bool {
	after := time.After
	if s != nil && s.after != nil {
		after = s.after
	}
	select {
	case <-ctx.Done():
		return false
	case <-after(backoff):
		return true
	}
}

func (s *ConfigSubscriber) subscribeLoop(
	ctx context.Context,
	channel string,
	onConnect func(context.Context) error,
	handle func(string),
) {
	const maxBackoff = 60 * time.Second
	backoff := time.Second

	for {
		if ctx.Err() != nil {
			return
		}

		ch, err := s.redis.Subscribe(ctx, channel)
		if err != nil {
			slog.Error("failed to subscribe channel, will retry",
				"channel", channel,
				"backoff", backoff,
				"error", err,
			)
			if !s.waitBackoff(ctx, backoff) {
				return
			}
			if backoff < maxBackoff {
				backoff *= 2
			}
			continue
		}

		backoff = time.Second // reset on successful connect
		slog.Info("subscribed to channel", "channel", channel)
		if onConnect != nil {
			if err := onConnect(ctx); err != nil {
				slog.Warn("channel connect hook failed", "channel", channel, "error", err)
			}
		}

		disconnected := false
		for !disconnected {
			select {
			case <-ctx.Done():
				return
			case payload, ok := <-ch:
				if !ok {
					slog.Warn("channel closed, reconnecting", "channel", channel)
					disconnected = true
				} else {
					handle(payload)
				}
			}
		}
	}
}

func (s *ConfigSubscriber) subscribeConfig(ctx context.Context) {
	s.subscribeLoop(
		ctx,
		configsync.ChannelConfigUpdate,
		nil,
		func(payload string) { s.handleConfigUpdate(ctx, payload) },
	)
}

func (s *ConfigSubscriber) subscribeSecurity(ctx context.Context) {
	s.subscribeLoop(
		ctx,
		configsync.ChannelSecurityUpdate,
		nil,
		func(payload string) { s.handleSecurityUpdate(ctx, payload) },
	)
}

func (s *ConfigSubscriber) handleConfigUpdate(ctx context.Context, payload string) {
	var msg UpdateMessage
	if err := json.Unmarshal([]byte(payload), &msg); err != nil {
		slog.Warn("invalid config update message", "payload", payload, "error", err)
		return
	}

	// Audit trail entry for every pub/sub event. Includes every dimension
	// that may be set on the message so an operator can see exactly what
	// payload arrived — no need to reach for Redis MONITOR.
	slog.Info("config update received",
		"type", msg.Type,
		"kind", msg.Kind,
		"model", msg.ModelID,
		"product_id", msg.ProductID,
		"provider_id", msg.ProviderID,
		"pool_field", msg.PoolField,
		"key_hash", msg.KeyHash,
		"scope", msg.Scope,
		"revision", msg.Revision,
	)

	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	// Kind-routed messages (control-server spec 2026-05-11 §10.3). Mutually
	// exclusive with Type-routed messages; check Kind first.
	if msg.Kind == "override" {
		if s.overrideHook == nil {
			slog.Debug("override update received but no hook wired", "scope", msg.Scope)
			return
		}
		if err := s.overrideHook(ctx); err != nil {
			slog.Error("override cache reload failed", "scope", msg.Scope, "error", err)
		}
		return
	}

	switch msg.Type {
	case "model_update", "model_delete",
		// Publisher (2026-05-14+) splits the old "model" change into four
		// narrower types — catalog vs route, update vs delete. They all
		// route to the same handler here because gateway's ReloadModel
		// always reloads both catalog and route for one model_id.
		"model_catalog_update", "model_catalog_delete",
		"model_route_update", "model_route_delete":
		revision, ok := s.resolveMessageRevisionLocked(ctx, configDomainTopology, msg)
		if !ok {
			return
		}
		nextCfg := cloneGatewayConfig(s.gwConfig)
		// Reload model catalog entry + route
		if err := s.loader.ReloadModel(ctx, nextCfg, msg.ModelID); err != nil {
			slog.Error("reload model failed", "model", msg.ModelID, "error", err)
			return
		}
		if err := s.applyPostLoadHook(nextCfg); err != nil {
			slog.Error("post-load hook failed after model reload", "model", msg.ModelID, "error", err)
			return
		}
		s.commitTopology(nextCfg, revision)

	case "model_catalog_update_bulk", "model_route_update_bulk":
		// Bulk variants without a single model_id — refresh the entire
		// topology domain (catalog + routes + providers) instead of
		// per-entry reload.
		revision, ok := s.resolveMessageRevisionLocked(ctx, configDomainTopology, msg)
		if !ok {
			return
		}
		nextCfg := cloneGatewayConfig(s.gwConfig)
		if err := s.loader.ReloadAllModels(ctx, nextCfg); err != nil {
			slog.Error("reload all models (bulk) failed", "error", err)
			return
		}
		if err := s.applyPostLoadHook(nextCfg); err != nil {
			slog.Error("post-load hook failed after bulk model reload", "error", err)
			return
		}
		s.commitTopology(nextCfg, revision)

	case "provider_update", "provider_delete":
		// Provider info changes ripple into route resolution (BaseURL /
		// AuthType / Status / KeyStrategy). ReloadAllModels rebuilds the
		// catalog from the updated provider hash.
		revision, ok := s.resolveMessageRevisionLocked(ctx, configDomainTopology, msg)
		if !ok {
			return
		}
		nextCfg := cloneGatewayConfig(s.gwConfig)
		if err := s.loader.ReloadProviders(ctx, nextCfg); err != nil {
			slog.Error("reload providers failed", "error", err)
			return
		}
		if err := s.applyPostLoadHook(nextCfg); err != nil {
			slog.Error("post-load hook failed after provider reload", "error", err)
			return
		}
		s.commitTopology(nextCfg, revision)

	case "keypool_update",
		"keypool_replace", "keypool_replace_bulk",
		"keypool_entry_update", "keypool_entry_update_bulk",
		"keypool_entry_delete", "keypool_entry_delete_bulk",
		"keypool_delete":
		// All keypool-domain messages route to the same handler: reload the
		// affected provider's full pool (HGETALL gw:keypool:{provider_id} +
		// HGet gw:keypool_meta). For bulk variants without ProviderID we
		// fall through and rely on periodic full refresh — the bulk publish
		// is best-effort hot-path acceleration, not the source of truth.
		revision, ok := s.resolveMessageRevisionLocked(ctx, configDomainCredential, msg)
		if !ok {
			return
		}
		providerID := msg.ProviderID
		if providerID == "" {
			providerID = msg.PoolField // backwards-compat with V1 publishers
		}
		if providerID == "" {
			// Bulk message without provider — defer to periodic full refresh.
			s.revisions.set(configDomainCredential, revision)
			return
		}
		nextCfg := cloneGatewayConfig(s.gwConfig)
		if err := s.loader.ReloadKeyPool(ctx, nextCfg, providerID); err != nil {
			slog.Error("reload keypool failed", "provider_id", providerID, "error", err)
			return
		}
		if err := s.applyPostLoadHook(nextCfg); err != nil {
			slog.Error("post-load hook failed after keypool reload", "provider_id", providerID, "error", err)
			return
		}
		s.commitCredential(nextCfg, revision)

	case "key_revoke":
		// Immediately invalidate from LRU cache (P0 priority)
		if s.keyMetaStore != nil && msg.KeyHash != "" {
			s.keyMetaStore.Invalidate(msg.KeyHash)
			slog.Info("key invalidated from LRU", "hash_prefix", truncate(msg.KeyHash, 8))
		}

	case "key_update", "key_update_bulk":
		// Invalidate LRU so next request fetches fresh data from Redis.
		// Bulk variant has no key_hash on the envelope — fall back to
		// blowing the entire LRU. Cheap at low cardinality, conservative.
		if s.keyMetaStore != nil {
			if msg.KeyHash != "" {
				s.keyMetaStore.Invalidate(msg.KeyHash)
			} else {
				s.keyMetaStore.InvalidateAll()
			}
		}
		if s.limitStore != nil {
			s.limitStore.InvalidateAll()
		}

	case "key_delete", "key_delete_bulk":
		// Publisher deletes the gw:keymeta hash field. Mirror it on the
		// LRU side to make sure the next request misses cache and hits
		// Redis (which will return ErrRedisNil, surface as auth 401).
		if s.keyMetaStore != nil {
			if msg.KeyHash != "" {
				s.keyMetaStore.Invalidate(msg.KeyHash)
			} else {
				s.keyMetaStore.InvalidateAll()
			}
		}

	case "tenant_update":
		// Tenant projection is no longer materialized in the gateway data
		// plane (publisher V2 spec §23.1). The control-plane is responsible
		// for translating tenant-level changes into Policies / Allowance
		// updates that we already invalidate via limit/keymeta/security
		// channels. Inbound tenant_update messages now only trigger a
		// best-effort limit cache invalidation as a defensive
		// fallback for older publishers that haven't migrated yet.
		if s.limitStore != nil {
			s.limitStore.InvalidateAll()
		}

	case "product_policy_update", "product_policy_delete",
		"product_policy_update_bulk", "product_policy_delete_bulk":
		revision, ok := s.resolveMessageRevisionLocked(ctx, configDomainPlatform, msg)
		if !ok {
			return
		}
		nextCfg := cloneGatewayConfig(s.gwConfig)
		if err := s.loader.ReloadProductPolicies(ctx, nextCfg); err != nil {
			slog.Error("reload product policies failed", "product_id", msg.ProductID, "error", err)
			return
		}
		if err := s.applyPostLoadHook(nextCfg); err != nil {
			slog.Error("post-load hook failed after product policy reload", "product_id", msg.ProductID, "error", err)
			return
		}
		s.commitPlatform(nextCfg, revision)

	case "platform_update":
		revision, ok := s.resolveMessageRevisionLocked(ctx, configDomainPlatform, msg)
		if !ok {
			return
		}
		nextCfg := cloneGatewayConfig(s.gwConfig)
		// Reload platform config (NOT security — that was a copy-paste bug)
		if err := s.loader.ReloadPlatform(ctx, nextCfg); err != nil {
			slog.Error("reload platform config failed", "error", err)
			return
		}
		if s.limitStore != nil {
			s.limitStore.InvalidateAll()
		}
		s.commitPlatform(nextCfg, revision)

	case "full_reload":
		if len(msg.Revisions) > 0 {
			next := configRevisionsFromMap(msg.Revisions)
			if s.shouldSkipRefresh(next) {
				slog.Info("skip stale full reload",
					"message_revisions", next,
					"local_revisions", s.revisions,
				)
				return
			}
		}
		// Full reload of all runtime config (providers, models, routes, keypool, platform).
		// Published by devui/control-plane after bulk changes (e.g. provider endpoint edit)
		// so the gateway picks them up without a process restart.
		if err := s.refreshAllLocked(ctx); err != nil {
			slog.Error("full reload failed", "error", err)
			return
		}
		slog.Info("full config reload completed")

	default:
		slog.Warn("unknown config update type", "type", msg.Type)
	}
}

// refreshAll runs a full reload under the apply lock. force=false enables
// the Phase 2 revision-first short-circuit (skip the expensive LoadAll when
// no domain advanced past the local view); force=true always reloads —
// used by the periodic full-audit cadence and the full_reload event.
func (s *ConfigSubscriber) refreshAll(ctx context.Context, force bool) error {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	return s.refreshAllLockedMode(ctx, force)
}

// refreshAllLocked forces a full reload (force=true). Kept as the entry
// point for the full_reload Pub/Sub event, which must rebuild regardless
// of revision.
func (s *ConfigSubscriber) refreshAllLocked(ctx context.Context) error {
	return s.refreshAllLockedMode(ctx, true)
}

// refreshAllLockedMode is the core reload. The caller must hold applyMu.
//
// Phase 2 (revision-first, safe mode): when force=false we read the cheap
// per-domain revisions FIRST and, if none advanced past our local view,
// return WITHOUT the full LoadAll HGETALL. This is what cuts steady-state
// background Redis traffic ~90%. force=true skips the short-circuit so the
// periodic full-audit cadence and full_reload still reconcile drift that
// revision comparison alone can miss (cross-publisher revision reordering,
// see design doc §2.2). We deliberately do NOT enter strict mode (deleting
// the full audit) — that would require a publisher single-writer/lease.
func (s *ConfigSubscriber) refreshAllLockedMode(ctx context.Context, force bool) error {
	const maxAttempts = 3
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		before, err := s.loadConfigRevisions(ctx)
		if err != nil {
			return err
		}
		// Revision-first short-circuit: nothing advanced → skip LoadAll.
		if !force && s.shouldSkipRefresh(before) {
			return nil
		}
		newCfg, err := s.loader.LoadAll(ctx)
		if err != nil {
			return err
		}
		after, err := s.loadConfigRevisions(ctx)
		if err != nil {
			return err
		}
		if before != after {
			slog.Warn("config refresh observed revision drift; retrying",
				"attempt", attempt,
				"before", before,
				"after", after,
			)
			continue
		}
		if err := s.applyPostLoadHook(newCfg); err != nil {
			return err
		}
		// force=true (full_reload / full-audit backstop) must COMMIT even
		// when the revision is unchanged — that is exactly how it converges
		// drift that revision comparison alone misses. Only the non-forced
		// path may skip the commit on an unchanged revision.
		if !force && s.shouldSkipRefresh(after) {
			return nil
		}
		s.commitFullSnapshot(newCfg, after)
		return nil
	}
	return context.DeadlineExceeded
}

func (s *ConfigSubscriber) applyPostLoadHook(cfg *configsync.GatewayConfig) error {
	if s.postLoadHook == nil {
		return nil
	}
	return s.postLoadHook(cfg)
}

func (s *ConfigSubscriber) resolveMessageRevisionLocked(ctx context.Context, domain configDomain, msg UpdateMessage) (int64, bool) {
	revision := msg.Revision
	if revision <= 0 {
		var err error
		revision, err = s.loadRevisionForDomain(ctx, domain)
		if err != nil {
			slog.Error("load revision failed", "domain", domain, "type", msg.Type, "error", err)
			return 0, false
		}
	}
	if revision > 0 && revision <= s.revisions.get(domain) {
		slog.Info("skip stale config update",
			"domain", domain,
			"type", msg.Type,
			"message_revision", revision,
			"local_revision", s.revisions.get(domain),
		)
		return revision, false
	}
	return revision, true
}

func (s *ConfigSubscriber) loadConfigRevisions(ctx context.Context) (configRevisions, error) {
	topology, err := s.loadRevisionForDomain(ctx, configDomainTopology)
	if err != nil {
		return configRevisions{}, err
	}
	credential, err := s.loadRevisionForDomain(ctx, configDomainCredential)
	if err != nil {
		return configRevisions{}, err
	}
	platform, err := s.loadRevisionForDomain(ctx, configDomainPlatform)
	if err != nil {
		return configRevisions{}, err
	}
	security, err := s.loadRevisionForDomain(ctx, configDomainSecurity)
	if err != nil {
		return configRevisions{}, err
	}
	return configRevisions{
		Topology:   topology,
		Credential: credential,
		Platform:   platform,
		Security:   security,
	}, nil
}

func (s *ConfigSubscriber) loadRevisionForDomain(ctx context.Context, domain configDomain) (int64, error) {
	key := revisionRedisKey(domain)
	// Cheap revision-probe GET. Counted so we can compare it against the
	// (eliminated) full HGETALL volume once Phase 2 revision-first lands.
	observe.RecordRedisOp(observe.RedisOpConfigRevision)
	raw, err := s.redis.Get(ctx, key)
	if err != nil {
		if err == infra.ErrRedisNil || strings.Contains(err.Error(), infra.ErrRedisNil.Error()) {
			return 0, nil
		}
		return 0, err
	}
	if strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	revision, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0, err
	}
	return revision, nil
}

func revisionRedisKey(domain configDomain) string {
	switch domain {
	case configDomainTopology:
		return configsync.KeyTopologyRevision
	case configDomainCredential:
		return configsync.KeyCredentialRevision
	case configDomainPlatform:
		return configsync.KeyPlatformRevision
	case configDomainSecurity:
		return configsync.KeySecurityRevision
	default:
		return ""
	}
}

func (r configRevisions) get(domain configDomain) int64 {
	switch domain {
	case configDomainTopology:
		return r.Topology
	case configDomainCredential:
		return r.Credential
	case configDomainPlatform:
		return r.Platform
	case configDomainSecurity:
		return r.Security
	default:
		return 0
	}
}

func (r *configRevisions) set(domain configDomain, revision int64) {
	switch domain {
	case configDomainTopology:
		r.Topology = revision
	case configDomainCredential:
		r.Credential = revision
	case configDomainPlatform:
		r.Platform = revision
	case configDomainSecurity:
		r.Security = revision
	}
}

func configRevisionsFromMap(values map[string]int64) configRevisions {
	return configRevisions{
		Topology:   values[string(configDomainTopology)],
		Credential: values[string(configDomainCredential)],
		Platform:   values[string(configDomainPlatform)],
		Security:   values[string(configDomainSecurity)],
	}
}

func (s *ConfigSubscriber) shouldSkipRefresh(next configRevisions) bool {
	if next == (configRevisions{}) {
		return false
	}
	return next.Topology <= s.revisions.Topology &&
		next.Credential <= s.revisions.Credential &&
		next.Platform <= s.revisions.Platform &&
		next.Security <= s.revisions.Security
}

func (s *ConfigSubscriber) commitTopology(cfg *configsync.GatewayConfig, revision int64) {
	newCatalog := s.loader.BuildModelCatalog(cfg)
	s.catalog.SwapRouting(newCatalog.AllModels(), newCatalog.AliasModels, newCatalog.FallbackModels, newCatalog.DefaultStrategies)
	s.catalog.SetRoutePolicyDefaults(newCatalog.DefaultRoutePolicies, newCatalog.PlatformRoutePolicy)
	// PR-22AN.2: providers map is read by Get() under providersMu;
	// commit must hold the write lock so concurrent ProviderSnapshot
	// reads don't race the map-header swap on `*s.gwConfig = *cfg`.
	// Capture the previous maps BEFORE the swap so we can compute id-set
	// diffs for the post-swap log line. Maps are reference types; *s.gwConfig
	// = *cfg below replaces the GatewayConfig struct's map headers, but
	// the underlying maps these locals point at are untouched.
	prevProvidersMap := s.gwConfig.Providers
	prevModelsMap := s.gwConfig.ModelCatalog
	prevRoutesMap := s.gwConfig.Routes
	prevProviders := len(prevProvidersMap)
	prevModels := len(prevModelsMap)
	prevRoutes := len(prevRoutesMap)
	s.providersMu.Lock()
	*s.gwConfig = *cfg
	if s.providerRegistry != nil && s.gwConfig.Providers != nil {
		s.providerRegistry.SwapAll(s.gwConfig.Providers)
	}
	s.providersMu.Unlock()
	if revision > 0 {
		s.revisions.set(configDomainTopology, revision)
	}
	s.triggerReadinessRecheck()
	// Memory swap succeeded — surface what landed + the size delta + the
	// id-set diff so operators can answer "did this reload actually change
	// anything, and exactly which entity moved" without diffing Redis manually.
	providersAdded, providersRemoved := diffMapKeys(prevProvidersMap, cfg.Providers)
	modelsAdded, modelsRemoved := diffMapKeys(prevModelsMap, cfg.ModelCatalog)
	routesAdded, routesRemoved := diffMapKeys(prevRoutesMap, cfg.Routes)
	slog.Info("topology snapshot swapped",
		"revision", revision,
		"providers", len(cfg.Providers),
		"providers_prev", prevProviders,
		"providers_added", providersAdded,
		"providers_removed", providersRemoved,
		"models", len(cfg.ModelCatalog),
		"models_prev", prevModels,
		"models_added", modelsAdded,
		"models_removed", modelsRemoved,
		"routes", len(cfg.Routes),
		"routes_prev", prevRoutes,
		"routes_added", routesAdded,
		"routes_removed", routesRemoved,
		"provider_ids", configsyncProviderIDs(cfg.Providers),
	)
}

func (s *ConfigSubscriber) commitCredential(cfg *configsync.GatewayConfig, revision int64) {
	newPool := s.loader.BuildKeyPool(cfg)
	s.keyPool.SwapFrom(newPool)
	prevPoolsMap := s.gwConfig.KeyPools
	prevPools := len(prevPoolsMap)
	s.providersMu.Lock()
	*s.gwConfig = *cfg
	if s.providerRegistry != nil && s.gwConfig.Providers != nil {
		s.providerRegistry.SwapAll(s.gwConfig.Providers)
	}
	s.providersMu.Unlock()
	if revision > 0 {
		s.revisions.set(configDomainCredential, revision)
	}
	s.triggerReadinessRecheck()
	poolsAdded, poolsRemoved := diffMapKeys(prevPoolsMap, cfg.KeyPools)
	slog.Info("credential snapshot swapped",
		"revision", revision,
		"pools", len(cfg.KeyPools),
		"pools_prev", prevPools,
		"pools_added", poolsAdded,
		"pools_removed", poolsRemoved,
		"total_entries", totalKeyPoolEntries(cfg.KeyPools),
	)
}

func (s *ConfigSubscriber) commitPlatform(cfg *configsync.GatewayConfig, revision int64) {
	newCatalog := s.loader.BuildModelCatalog(cfg)
	s.catalog.SetRoutePolicyDefaults(newCatalog.DefaultRoutePolicies, newCatalog.PlatformRoutePolicy)
	s.providersMu.Lock()
	*s.gwConfig = *cfg
	if s.providerRegistry != nil && s.gwConfig.Providers != nil {
		s.providerRegistry.SwapAll(s.gwConfig.Providers)
	}
	s.providersMu.Unlock()
	s.applyPlatformHook(cfg.Platform)
	if revision > 0 {
		s.revisions.set(configDomainPlatform, revision)
	}
	s.triggerReadinessRecheck()
	slog.Info("platform snapshot swapped",
		"revision", revision,
		"platform_present", cfg.Platform != nil,
	)
}

// diffMapKeys reports keys that appear only in next (added) and only in
// prev (removed). Both lists are sorted; if either exceeds the elision
// cap, the tail is replaced with a "+N more" sentinel so a fleet-wide
// reload doesn't blast a 50KB log line. Nil maps are treated as empty.
//
// Value changes for a key present in both sides are NOT detected here —
// the size counts and the per-message audit log (line 502) already
// surface "something about this entity changed", and computing a deep
// field-by-field diff for every reload would be expensive without a
// clear operator payoff.
func diffMapKeys[V any](prev, next map[string]V) (added, removed []string) {
	const max = 32
	for k := range next {
		if _, ok := prev[k]; !ok {
			added = append(added, k)
		}
	}
	for k := range prev {
		if _, ok := next[k]; !ok {
			removed = append(removed, k)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	if len(added) > max {
		extra := len(added) - max
		added = append(added[:max:max], "+"+itoa(extra)+" more")
	}
	if len(removed) > max {
		extra := len(removed) - max
		removed = append(removed[:max:max], "+"+itoa(extra)+" more")
	}
	return added, removed
}

// configsyncProviderIDs returns the sorted list of provider_ids in the
// snapshot — bounded by len(providers) so a fleet with hundreds of
// providers doesn't blast the log. Caps at 32 names; remainder elided
// to "+N more" so operators see "the set" without 5KB log lines.
func configsyncProviderIDs(providers map[string]configsync.ProviderInfo) []string {
	if len(providers) == 0 {
		return nil
	}
	const max = 32
	out := make([]string, 0, len(providers))
	for id := range providers {
		out = append(out, id)
	}
	sort.Strings(out)
	if len(out) > max {
		out = append(out[:max], "+"+itoa(len(providers)-max)+" more")
	}
	return out
}

func totalKeyPoolEntries(pools map[string]configsync.KeyPoolConfig) int {
	n := 0
	for _, p := range pools {
		n += len(p.Entries)
	}
	return n
}

func itoa(n int) string {
	return strconv.Itoa(n)
}

func (s *ConfigSubscriber) commitSecurity(cfg *configsync.GatewayConfig, revision int64) {
	oldIPs := []string(nil)
	oldRevoked := []string(nil)
	if s.gwConfig.Security != nil {
		oldIPs = append([]string(nil), s.gwConfig.Security.BlockedIPs...)
		oldRevoked = append([]string(nil), s.gwConfig.Security.RevokedKeys...)
	}
	s.providersMu.Lock()
	*s.gwConfig = *cfg
	if s.providerRegistry != nil && s.gwConfig.Providers != nil {
		s.providerRegistry.SwapAll(s.gwConfig.Providers)
	}
	s.providersMu.Unlock()
	if s.ipBlocklist != nil && cfg.Security != nil && !stringSliceEqual(cfg.Security.BlockedIPs, oldIPs) {
		s.ipBlocklist.UpdateBlocklist(cfg.Security.BlockedIPs)
		slog.Info("IP blocklist refreshed", "count", len(cfg.Security.BlockedIPs))
	}
	if s.revokedKeys != nil && cfg.Security != nil && !stringSliceEqual(cfg.Security.RevokedKeys, oldRevoked) {
		s.revokedKeys.UpdateRevokedSet(cfg.Security.RevokedKeys)
		slog.Info("revoked keys refreshed", "count", len(cfg.Security.RevokedKeys))
	}
	if revision > 0 {
		s.revisions.set(configDomainSecurity, revision)
	}
	s.triggerReadinessRecheck()
}

func (s *ConfigSubscriber) commitFullSnapshot(cfg *configsync.GatewayConfig, revisions configRevisions) {
	oldIPs := []string(nil)
	if s.gwConfig.Security != nil {
		oldIPs = append([]string(nil), s.gwConfig.Security.BlockedIPs...)
	}

	newCatalog := s.loader.BuildModelCatalog(cfg)
	newKeyPool := s.loader.BuildKeyPool(cfg)
	s.catalog.SwapRouting(newCatalog.AllModels(), newCatalog.AliasModels, newCatalog.FallbackModels, newCatalog.DefaultStrategies)
	s.catalog.SetRoutePolicyDefaults(newCatalog.DefaultRoutePolicies, newCatalog.PlatformRoutePolicy)
	s.keyPool.SwapFrom(newKeyPool)
	// PR-22AN.2: same lock semantics as commitTopology — gwConfig
	// header swap concurrent with ProviderSnapshot.Get() must not race.
	s.providersMu.Lock()
	*s.gwConfig = *cfg
	if s.providerRegistry != nil && s.gwConfig.Providers != nil {
		s.providerRegistry.SwapAll(s.gwConfig.Providers)
	}
	s.providersMu.Unlock()
	s.applyPlatformHook(cfg.Platform)

	if s.keyMetaStore != nil {
		s.keyMetaStore.FlushLRU()
	}
	if s.limitStore != nil {
		s.limitStore.InvalidateAll()
	}

	if s.ipBlocklist != nil && cfg.Security != nil && !stringSliceEqual(cfg.Security.BlockedIPs, oldIPs) {
		s.ipBlocklist.UpdateBlocklist(cfg.Security.BlockedIPs)
		slog.Debug("periodic refresh: IP blocklist updated", "count", len(cfg.Security.BlockedIPs))
	}
	if s.revokedKeys != nil && cfg.Security != nil {
		s.revokedKeys.UpdateRevokedSet(cfg.Security.RevokedKeys)
	}

	s.revisions = revisions
	slog.Debug("periodic config refresh completed",
		"models", s.catalog.ModelCount(),
		"key_pools", s.keyPool.ProviderCount(),
		"revisions", revisions,
	)
	s.triggerReadinessRecheck()
}

func cloneGatewayConfig(src *configsync.GatewayConfig) *configsync.GatewayConfig {
	if src == nil {
		return configsync.EmptyGatewayConfig()
	}
	dst := &configsync.GatewayConfig{
		ModelCatalog:      make(map[string]configsync.ModelCatalogEntry, len(src.ModelCatalog)),
		Routes:            make(map[string]configsync.RouteConfig, len(src.Routes)),
		Providers:         make(map[string]configsync.ProviderInfo, len(src.Providers)),
		KeyPools:          make(map[string]configsync.KeyPoolConfig, len(src.KeyPools)),
		ProductPolicies:   make(map[string]configsync.ProductRuntimePolicy, len(src.ProductPolicies)),
		ProductRouteIndex: src.ProductRouteIndex,
	}
	for k, v := range src.ModelCatalog {
		dst.ModelCatalog[k] = v
	}
	for k, v := range src.Routes {
		cp := v
		if len(v.Providers) > 0 {
			cp.Providers = append([]configsync.RouteEntry(nil), v.Providers...)
		}
		if len(v.DefaultPolicy.PreferredProviders) > 0 {
			cp.DefaultPolicy.PreferredProviders = append([]string(nil), v.DefaultPolicy.PreferredProviders...)
		}
		if len(v.DefaultPolicy.RequiredCapabilities) > 0 {
			cp.DefaultPolicy.RequiredCapabilities = append([]string(nil), v.DefaultPolicy.RequiredCapabilities...)
		}
		if len(v.DefaultPolicy.RequiredParams) > 0 {
			cp.DefaultPolicy.RequiredParams = append([]string(nil), v.DefaultPolicy.RequiredParams...)
		}
		if len(v.DefaultPolicy.ComplianceTags) > 0 {
			cp.DefaultPolicy.ComplianceTags = append([]string(nil), v.DefaultPolicy.ComplianceTags...)
		}
		dst.Routes[k] = cp
	}
	for k, v := range src.Providers {
		dst.Providers[k] = v
	}
	for k, v := range src.KeyPools {
		cp := v
		if len(v.Entries) > 0 {
			cp.Entries = append([]configsync.KeyPoolEntry(nil), v.Entries...)
		}
		dst.KeyPools[k] = cp
	}
	for k, v := range src.ProductPolicies {
		dst.ProductPolicies[k] = v
	}
	if src.Platform != nil {
		platformCopy := *src.Platform
		if len(src.Platform.ProviderBudgetPolicies) > 0 {
			platformCopy.ProviderBudgetPolicies = append([]model.EffectivePolicy(nil), src.Platform.ProviderBudgetPolicies...)
		}
		dst.Platform = &platformCopy
	}
	if src.Security != nil {
		securityCopy := *src.Security
		if len(src.Security.RevokedKeys) > 0 {
			securityCopy.RevokedKeys = append([]string(nil), src.Security.RevokedKeys...)
		}
		if len(src.Security.BlockedIPs) > 0 {
			securityCopy.BlockedIPs = append([]string(nil), src.Security.BlockedIPs...)
		}
		dst.Security = &securityCopy
	}
	if dst.Platform == nil {
		dst.Platform = &configsync.PlatformConfig{}
	}
	if dst.Security == nil {
		dst.Security = &configsync.SecurityPolicy{}
	}
	return dst
}

func (s *ConfigSubscriber) applyPlatformHook(cfg *configsync.PlatformConfig) {
	if s.platformHook == nil || cfg == nil {
		return
	}
	s.platformHook(cfg)
}

func (s *ConfigSubscriber) handleSecurityUpdate(ctx context.Context, payload string) {
	var msg UpdateMessage
	if err := json.Unmarshal([]byte(payload), &msg); err != nil {
		slog.Warn("invalid security update message", "error", err)
		return
	}

	slog.Warn("security update received (P0)", "type", msg.Type)

	s.applyMu.Lock()
	defer s.applyMu.Unlock()

	switch msg.Type {
	case "key_revoke":
		// P0: immediate Key revocation
		if s.keyMetaStore != nil && msg.KeyHash != "" {
			s.keyMetaStore.Invalidate(msg.KeyHash)
			slog.Warn("P0: key revoked and invalidated", "hash_prefix", truncate(msg.KeyHash, 8))
		}

	case "tenant_revoke":
		// Tenant projection removed from gateway data plane (publisher V2
		// spec §23.1). Tenant-suspension propagation now uses per-key
		// reflection: control plane writes `gw:revoked_keys` SADD for each
		// affected key, which surfaces via the regular key_revoke / security_update
		// channels. No-op here for backward compat with older publishers.
		slog.Debug("tenant_revoke ignored (Tenant projection removed; per-key revoke takes over)",
			"tenant_id", msg.TenantID)

	case "security_update",
		// Publisher (2026-05-14+) emits fine-grained security events instead
		// of a single security_update — one type per mutation. All route to
		// the same handler: reload the full SecurityPolicy Set (gw:revoked_keys
		// + gw:ip_blocklist) since SMEMBERS is cheap relative to per-event
		// diff bookkeeping. Same revision watermark gates everything.
		"revoked_key_added", "revoked_key_removed",
		"revoked_keys_added_bulk", "revoked_keys_removed_bulk",
		"revoked_keys_replaced",
		"blocked_ip_added", "blocked_ip_removed",
		"blocked_ips_added_bulk", "blocked_ips_removed_bulk",
		"blocked_ips_replaced":
		revision, ok := s.resolveMessageRevisionLocked(ctx, configDomainSecurity, msg)
		if !ok {
			return
		}
		nextCfg := cloneGatewayConfig(s.gwConfig)
		// Reload full security policy
		if err := s.loader.ReloadSecurity(ctx, nextCfg); err != nil {
			slog.Error("reload security policy failed", "error", err)
			return
		}
		s.commitSecurity(nextCfg, revision)
		// Revoked-key updates change the effective key lifecycle state. Single-key
		// events can invalidate precisely; bulk/replace/generic events do not carry
		// every key_hash, so flush the LRU rather than leaving stale active/suspended
		// KeyMeta around after the Redis snapshot has changed.
		if s.keyMetaStore != nil && securityUpdateTouchesKeyLifecycle(msg.Type) {
			if msg.KeyHash != "" {
				s.keyMetaStore.Invalidate(msg.KeyHash)
			} else {
				s.keyMetaStore.InvalidateAll()
			}
		}

	default:
		slog.Warn("unknown security update type", "type", msg.Type)
	}
}

func securityUpdateTouchesKeyLifecycle(updateType string) bool {
	switch updateType {
	case "security_update",
		"revoked_key_added", "revoked_key_removed",
		"revoked_keys_added_bulk", "revoked_keys_removed_bulk",
		"revoked_keys_replaced":
		return true
	default:
		return false
	}
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

const channelHealthUpdate = "gw:health:update"

// subscribeHealth listens to circuit-breaker state change broadcasts from other nodes.
// Uses the same retry/backoff pattern as subscribeConfig.
func (s *ConfigSubscriber) subscribeHealth(ctx context.Context) {
	s.subscribeLoop(
		ctx,
		channelHealthUpdate,
		s.syncHealthSnapshot,
		s.handleHealthUpdate,
	)
}

// PR-22AU+AW+AY: the accountModel ("am") scope was retired; SCAN no
// longer iterates it. Stale Redis keys at gw:health:state:am:* are
// cleaned up by the startup migration in cmd/gateway/main.go.
var healthScopes = []string{"kr", "pm", "pe"}

func (s *ConfigSubscriber) syncHealthSnapshot(ctx context.Context) error {
	if s.redis == nil || s.scopedCB == nil {
		return nil
	}
	// PR-22AS: schema is now per-key SET (gw:health:state:{scope}:{key}) with
	// per-entry TTL — was: a single HSET (gw:health:states:{scope}) with no
	// TTL. Snapshot must SCAN by prefix and GET each match. Old-format hash
	// keys (gw:health:states:*) get cleared by startup migration; if leftover
	// they're simply ignored (their pattern doesn't match the new prefix).
	scanner, ok := s.redis.(interface {
		Scan(ctx context.Context, cursor uint64, pattern string, count int64) ([]string, uint64, error)
	})
	if !ok {
		// Test mocks may not implement Scan — degrade to no-op silently.
		// Production *GoRedisClient implements it via the KeyScanner interface.
		return nil
	}
	for _, scope := range healthScopes {
		pattern := "gw:health:state:" + scope + ":*"
		prefix := "gw:health:state:" + scope + ":"
		baseline := make(map[string]struct{})
		var cursor uint64
		for {
			keys, next, err := scanner.Scan(ctx, cursor, pattern, 256)
			if err != nil {
				return err
			}
			for _, fullKey := range keys {
				stateStr, gerr := s.redis.Get(ctx, fullKey)
				if gerr != nil || stateStr == "" {
					continue
				}
				state, parseOK := parseCircuitStateStr(stateStr)
				if !parseOK {
					slog.Warn("health snapshot: unknown state", "scope", scope, "full_key", fullKey, "state", stateStr)
					continue
				}
				// strip "gw:health:state:{scope}:" prefix to recover the
				// scope-key the in-memory tracker expects.
				scopeKey := strings.TrimPrefix(fullKey, prefix)
				scopedKey := scopedHealthKey(scope, scopeKey)
				baseline[scopedKey] = struct{}{}
				s.scopedCB.ApplyTrackedRemoteState(scope, scopedKey, state)
			}
			if next == 0 {
				break
			}
			cursor = next
		}
		s.scopedCB.ClearMissingTrackedRemoteStates(scope, baseline)
	}
	return nil
}

func (s *ConfigSubscriber) handleHealthUpdate(payload string) {
	// Payload format: "scope:key:state" where scope ∈ {kr, am, pm, pe}.
	firstColon := strings.Index(payload, ":")
	if firstColon < 0 {
		return
	}
	scope := payload[:firstColon]
	switch scope {
	case "kr", "pm", "pe":
		s.handleScopedHealthUpdate(scope, payload[firstColon+1:])
	case "am":
		// PR-22AU+AW+AY: account-model scope retired; ignore late
		// pub/sub messages from peers still on an older build.
	default:
		slog.Warn("health update: unknown scope", "payload", payload)
	}
}

func (s *ConfigSubscriber) handleScopedHealthUpdate(scope, rest string) {
	// rest = "key:state" where key may contain colons
	lastColon := strings.LastIndex(rest, ":")
	if lastColon < 0 {
		return
	}
	key := rest[:lastColon]
	stateStr := rest[lastColon+1:]
	state, ok := parseCircuitStateStr(stateStr)
	if !ok {
		slog.Warn("health update: unknown state", "scope", scope, "state", stateStr)
		return
	}
	if s.scopedCB != nil {
		s.scopedCB.ApplyTrackedRemoteState(scope, scopedHealthKey(scope, key), state)
	}
	slog.Debug("health update: applied scoped state", "scope", scope, "key", key, "state", stateStr)
}

func scopedHealthKey(scope, key string) string {
	if strings.HasPrefix(key, scope+":") {
		return key
	}
	return scope + ":" + key
}

func parseCircuitStateStr(s string) (CircuitState, bool) {
	switch s {
	case "open":
		return StateOpen, true
	case "half_open":
		return StateHalfOpen, true
	case "closed":
		return StateClosed, true
	default:
		return StateClosed, false
	}
}

// subscribeCooling listens to 429 cooling broadcasts from other nodes.
func (s *ConfigSubscriber) subscribeCooling(ctx context.Context) {
	s.subscribeLoop(
		ctx,
		channelKeyCoolingUpdate,
		nil,
		s.handleCoolingUpdate,
	)
}

func (s *ConfigSubscriber) handleCoolingUpdate(payload string) {
	if s.keyPoolState == nil {
		return
	}
	idx := strings.LastIndex(payload, ":")
	if idx < 0 {
		return
	}
	keyID := payload[:idx]
	ttlMs, err := strconv.ParseInt(payload[idx+1:], 10, 64)
	if err != nil || ttlMs <= 0 {
		slog.Warn("cooling update: invalid payload", "payload", payload)
		return
	}
	s.keyPoolState.ApplyRemoteCooling(keyID, time.Duration(ttlMs)*time.Millisecond)
}

// stringSliceEqual reports whether a and b contain the same elements in the same order.
func stringSliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Get implements routing.ProviderSnapshot by returning the
// ProviderInfo for providerID from the currently committed gateway
// config. PR-22AN.2: planner consults this to read ApiTypes (and the
// soon-to-be-added ResolvedBundleKey etc) without taking a hard
// dependency on configsync internals or running an in-request Redis
// HGETALL. Read under providersMu.RLock so concurrent reload writers
// (commitTopology / commitFullSnapshot) don't race on the map header.
//
// Returned ProviderInfo is a value copy; the inner ApiTypes slice
// header is shared, which is safe because publisher-written slices are
// only re-built on reload (never mutated in place by the gateway).
func (s *ConfigSubscriber) Get(providerID string) (configsync.ProviderInfo, bool) {
	if s == nil {
		return configsync.ProviderInfo{}, false
	}
	s.providersMu.RLock()
	reg := s.providerRegistry
	s.providersMu.RUnlock()
	if reg != nil {
		if info, ok := reg.Resolve(providerID); ok {
			return info, true
		}
		// Registry miss with no Redis miss-fallback wired (typical
		// test setup, or registry hasn't been re-seeded after a
		// direct gwConfig.Providers mutation). Fall through to the
		// legacy map so callers that wrote to gwConfig.Providers
		// directly still observe their write. Production wire path
		// installs a miss-fallback that hits Redis, so this fall-
		// through serves only the test-helper / drift-recovery case.
	}
	s.providersMu.RLock()
	defer s.providersMu.RUnlock()
	if s.gwConfig == nil || s.gwConfig.Providers == nil {
		return configsync.ProviderInfo{}, false
	}
	p, ok := s.gwConfig.Providers[providerID]
	return p, ok
}
