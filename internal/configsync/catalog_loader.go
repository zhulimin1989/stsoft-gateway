package configsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// GatewayConfig holds all runtime data loaded from Redis.
// 网关启动时一次性加载，运行时通过 Pub/Sub 增量更新。
type GatewayConfig struct {
	ModelCatalog      map[string]ModelCatalogEntry    // model_id → 模型元信息
	Routes            map[string]RouteConfig          // model_id → 路由配置
	Providers         map[string]ProviderInfo         // provider_id → Provider 信息
	KeyPools          map[string]KeyPoolConfig        // provider_id → Key 池
	Platform          *PlatformConfig                 // 平台全局配置
	ProductPolicies   map[string]ProductRuntimePolicy // product_id → product runtime policy
	ProductRouteIndex *ProductRouteIndex              // compiled route_graph snapshot
	Security          *SecurityPolicy                 // 安全策略
}

// ConfigLoader loads all gateway runtime data from Redis.
// 启动：4 HGETALL + 2 GET = 6 次 Redis 调用。
type ConfigLoader struct {
	redis           infra.RedisClient
	decryptor       infra.KMSDecryptor // nil = plaintext mode (no decryption)
	defaultPlatform *PlatformConfig    // fallback when Redis has no platform config
	// KMSRetry tracks keys whose KMS decryption failed during a load.
	// Exposed so the runtime layer can start its retry loop and wire
	// the OnRecover callback. nil = no retry tracking (plaintext mode).
	KMSRetry *KMSRetryTracker
	// errorEmitter is the optional ErrorEvent sink for the strict startup
	// path (BuildKeyPoolStrict). Runtime soft path emits via
	// KMSRetry.emitter. PR-22AD.
	errorEmitter OpsEventEmitter

	// keyHealthClearer (PR-22BA 2026-05-22) is the optional bridge that
	// lets ReloadKeyPool tell the runtime auth-health tracker to drop
	// stale auth_degraded markers when admin re-issues a PoolKey. nil
	// in tests / older deployments — behavior degrades to "wait out TTL".
	keyHealthClearer KeyHealthClearer

	// loadGroup coalesces concurrent Redis catalog / platform fetches in
	// this process (LiteLLM DualCache). No PostgreSQL; Redis only.
	loadGroup singleflight.Group
}

// SetErrorEmitter wires the OpsEvent emitter for KMS decrypt failures on
// both the strict startup path and the soft Pub/Sub reload path. (Method
// name retains the historical "Error" prefix for caller compatibility;
// the event type itself migrated from ErrorEvent → OpsEvent in audit
// Phase 7A, 2026-05-24.) Call once during startup after the observability
// stack is built; nil disables event emission (slog warnings still fire).
func (l *ConfigLoader) SetErrorEmitter(e OpsEventEmitter) {
	if l == nil {
		return
	}
	l.errorEmitter = e
	if l.KMSRetry != nil {
		l.KMSRetry.SetEmitter(e)
	}
}

// SetDefaultPlatform sets the platform config used when Redis has no data.
// Call before LoadAll; typically sourced from gateway.yaml.
func (l *ConfigLoader) SetDefaultPlatform(p *PlatformConfig) {
	l.defaultPlatform = p
}

// EmptyGatewayConfig returns a GatewayConfig with all maps initialised (non-nil).
// Used when Redis has no data yet so the gateway can start and receive data via Pub/Sub.
func EmptyGatewayConfig() *GatewayConfig {
	return &GatewayConfig{
		ModelCatalog:      make(map[string]ModelCatalogEntry),
		Routes:            make(map[string]RouteConfig),
		Providers:         make(map[string]ProviderInfo),
		KeyPools:          make(map[string]KeyPoolConfig),
		ProductPolicies:   make(map[string]ProductRuntimePolicy),
		ProductRouteIndex: EmptyProductRouteIndex(),
	}
}

func NewConfigLoader(redis infra.RedisClient, decryptor ...infra.KMSDecryptor) *ConfigLoader {
	cl := &ConfigLoader{redis: redis}
	if len(decryptor) > 0 {
		cl.decryptor = decryptor[0]
	}
	if cl.decryptor != nil {
		cl.KMSRetry = NewKMSRetryTracker(cl.decryptor)
	}
	return cl
}

// LoadAll loads all 7 keys from Redis.
// Empty or missing data is not an error — the gateway starts with an empty catalog
// and receives data via Pub/Sub hot-reload once the control plane seeds Redis.
func (l *ConfigLoader) LoadAll(ctx context.Context) (*GatewayConfig, error) {
	cfg := &GatewayConfig{}
	var err error

	// 1. gw:model_catalog (HGETALL)
	cfg.ModelCatalog, err = loadHash(l.redis, ctx, KeyModelCatalog, decodeModelCatalogEntry)
	if err != nil {
		slog.Warn("model_catalog load failed, starting with empty catalog", "error", err)
		cfg.ModelCatalog = make(map[string]ModelCatalogEntry)
	}
	if len(cfg.ModelCatalog) == 0 {
		slog.Warn("model_catalog is empty — gateway will return 503 until data is seeded")
	} else {
		slog.Info("loaded model_catalog", "count", len(cfg.ModelCatalog))
	}

	// 2. gw:routes (HGETALL)
	cfg.Routes, err = loadHash(l.redis, ctx, KeyRoutes, decodeRouteConfig)
	if err != nil {
		slog.Warn("routes load failed", "error", err)
		cfg.Routes = make(map[string]RouteConfig)
	}
	slog.Info("loaded routes", "count", len(cfg.Routes))

	// 3. gw:providers (HGETALL)
	cfg.Providers, err = loadHash(l.redis, ctx, KeyProviders, decodeProviderInfoForLoad)
	if err != nil {
		slog.Warn("providers load failed", "error", err)
		cfg.Providers = make(map[string]ProviderInfo)
	}
	slog.Info("loaded providers", "count", len(cfg.Providers))

	// 4. gw:keypool:* (per-provider HASH) + gw:keypool_meta (pool meta).
	// Storage was split per publisher V2: each provider gets its own HASH
	// with one field per upstream key (so add/remove/disable of one key
	// never rewrites the whole pool). See redis_keys.go for the layout.
	cfg.KeyPools, err = l.loadAllKeyPools(ctx)
	if err != nil {
		slog.Warn("keypool load failed", "error", err)
		cfg.KeyPools = make(map[string]KeyPoolConfig)
	}
	slog.Info("loaded keypool", "count", len(cfg.KeyPools))

	// 5. gw:platform:config (GET) — per-field merge with yaml defaults.
	// #64 2026-05-26: prior behavior was "Redis GET succeeded → use Redis
	// verbatim", which let publisher-side sparse / bootstrap objects
	// (e.g. {"revision":9, all-zero scalars}) bury yaml defaults
	// completely. Now: parse Redis if present, then per-field resolve
	// against yaml defaults (and hardcoded last-resort) via
	// ResolvePlatformWithDefaults. See platform_merge.go.
	cfg.Platform, _ = l.loadPlatformWithMerge(ctx, "startup", false /* cold start: always produce config */)

	// 6. gw:product_policies (HGETALL) — product route_graph policies.
	if err := l.reloadProductPolicies(ctx, cfg, false); err != nil {
		slog.Warn("product_policies load failed, starting without product route index", "error", err)
		cfg.ProductPolicies = make(map[string]ProductRuntimePolicy)
		cfg.ProductRouteIndex = EmptyProductRouteIndex()
	}
	if cfg.ProductRouteIndex == nil {
		cfg.ProductRouteIndex = EmptyProductRouteIndex()
	}
	slog.Info("loaded product_policies",
		"count", len(cfg.ProductPolicies),
		"compiled_products", len(cfg.ProductRouteIndex.products),
	)

	// 7. SecurityPolicy — SMEMBERS gw:revoked_keys + SMEMBERS gw:ip_blocklist
	// (T44 切换：从 String JSON 改为 Set 双源，对齐 publisher 写入形态)
	if err := l.ReloadSecurity(ctx, cfg); err != nil {
		slog.Warn("security policy load failed, starting without", "error", err)
		cfg.Security = &SecurityPolicy{}
	}

	return cfg, nil
}

// BuildModelCatalog converts loaded config into gateway's ModelCatalog.
// 合并 model_catalog + routes + providers 生成网关运行时的 ModelCatalog。
func (l *ConfigLoader) BuildModelCatalog(cfg *GatewayConfig) *model.ModelCatalog {
	catalog := model.NewModelCatalog()
	defaultPolicies := make(map[string]model.RoutePolicy)

	for modelID, route := range cfg.Routes {
		// PR-22Z: model keys / alias targets must be bare names — drop
		// any catalog entry whose key or alias target carries a '/'.
		// Logged but skipped so a single bad row doesn't sink the load.
		if err := model.ValidateClientModelName(modelID); err != nil {
			slog.Warn("dropping catalog entry: model id has provider prefix",
				"model_id", modelID)
			continue
		}
		if route.AliasTarget != "" {
			if err := model.ValidateClientModelName(route.AliasTarget); err != nil {
				slog.Warn("dropping catalog alias: target has provider prefix",
					"model_id", modelID, "alias_target", route.AliasTarget)
				continue
			}
		}
		mc := cfg.ModelCatalog[modelID]
		var routes []model.ModelRoute
		if route.AliasTarget != "" && route.AliasTarget != modelID {
			catalog.AliasModels[modelID] = route.AliasTarget
		}
		for _, entry := range route.Providers {
			if entry.Status != "active" {
				continue
			}
			provider, ok := cfg.Providers[entry.ProviderID]
			if !ok || provider.Status != "active" {
				continue
			}
			routes = append(routes, model.ModelRoute{
				ProviderID:               entry.ProviderID,
				UpstreamName:             entry.UpstreamModel,
				BaseURL:                  provider.BaseURL,
				Priority:                 entry.Priority,
				Weight:                   entry.Weight,
				MaxOutput:                mc.MaxOutput,
				ContextWindow:            mc.ContextWindow,
				Capabilities:             routeEntryCapabilities(entry, mc),
				APIVersion:               entry.APIVersion,
				AnthropicBeta:            entry.AnthropicBeta,
				ComplianceTags:           model.NormalizeLowerStrings(entry.ComplianceTags),
				Compliance:               model.NormalizeCompliancePolicy(entry.Compliance),
				RequestParamPolicy:       mergeRequestParamPolicy(mc.RequestParamPolicy, entry.RequestParamPolicy),
				ProtocolStrategy:         entry.ProtocolStrategy,
				ProtocolStrategyOverride: cloneStringPtr(entry.ProtocolStrategyOverride),
				OwnedBy:                  mc.OwnedBy,
			})
		}
		if len(routes) > 0 || route.AliasTarget != "" {
			catalog.InjectSingleModel(modelID, routes)
		}

		// Populate fallback model mapping
		if route.FallbackModel != "" {
			catalog.FallbackModels[modelID] = route.FallbackModel
		}
		if route.ProviderStrategy != "" {
			catalog.DefaultStrategies[modelID] = route.ProviderStrategy
		}
		defaultPolicies[modelID] = route.DefaultPolicy.toModel()
	}
	platformPolicy := model.RoutePolicy{}
	if cfg != nil && cfg.Platform != nil {
		platformPolicy = cfg.Platform.DefaultRoutePolicy.toModel()
	}
	catalog.SetRoutePolicyDefaults(defaultPolicies, platformPolicy)

	return catalog
}

func routeEntryCapabilities(entry RouteEntry, mc ModelCatalogEntry) []string {
	if caps := model.NormalizeCapabilities(entry.Capabilities); len(caps) > 0 {
		return caps
	}
	return model.NormalizeCapabilities(mc.Capabilities)
}

func decodeModelCatalogEntry(v string) (ModelCatalogEntry, error) {
	var e ModelCatalogEntry
	if err := json.Unmarshal([]byte(v), &e); err != nil {
		return e, err
	}
	return e, GuardSchemaVersion(e.SchemaVersion, ModelCatalogEntrySchemaVersion)
}

func decodeRouteConfig(v string) (RouteConfig, error) {
	var e RouteConfig
	if err := json.Unmarshal([]byte(v), &e); err != nil {
		return e, err
	}
	return e, GuardSchemaVersion(e.SchemaVersion, RouteConfigSchemaVersion)
}

func decodeProviderInfoForLoad(v string) (ProviderInfo, error) {
	var e ProviderInfo
	if err := json.Unmarshal([]byte(v), &e); err != nil {
		return e, err
	}
	if err := GuardProviderInfoSchemaVersion(e.SchemaVersion, ProviderInfoSchemaVersion); err != nil {
		return e, err
	}
	e, _, err := ValidateProviderProtocolBindingsRegistryForLoad(e)
	return e, err
}

func decodeProductRuntimePolicy(v string) (ProductRuntimePolicy, error) {
	var e ProductRuntimePolicy
	if err := json.Unmarshal([]byte(v), &e); err != nil {
		return e, err
	}
	if err := GuardSchemaVersion(e.SchemaVersion, ProductRuntimePolicySchemaVersion); err != nil {
		return e, err
	}
	if e.RouteGraph.SchemaVersion > ProductRouteGraphSchemaVersion {
		return e, fmt.Errorf("route_graph schema_version %d exceeds supported %d: %w", e.RouteGraph.SchemaVersion, ProductRouteGraphSchemaVersion, ErrFutureSchemaVersion)
	}
	return e, nil
}

// BuildKeyPool builds the in-memory KeyPool from the loaded gateway
// config. Per-key KMS decrypt failures DO NOT abort the build and DO NOT
// drop the key — instead the failing key is inserted with
// Status=PoolKeyStatusDecryptFailed + StatusReason=<err>, so:
//
//   - the planner / key selector auto-excludes it (filter is
//     `Status == "enabled"` in model_catalog.go:265)
//   - admindebug + ops can still see the key exists and why it's out
//     of rotation
//   - KMSRetry queues the ciphertext for periodic retry; on success
//     the retry path flips Status back to "enabled" (see kms_retry.go)
//
// Same logic for startup and Pub/Sub reload — gateway must never crash
// (or refuse to start) because of one bad ciphertext, since that pulls
// down healthy providers along with the broken one. Loud signal still
// fires via ErrorEvent + slog.Error + provider_keypool_degraded
// aggregate event when all of a provider's keys are unhealthy.
//
// Per publisher V2 cleanup: pool key is provider_id only — no
// account/model multi-dimension, no fallback indirection.
func (l *ConfigLoader) BuildKeyPool(cfg *GatewayConfig) *model.KeyPool {
	pool, _ := l.buildKeyPool(cfg)
	return pool
}

// BuildKeyPoolStrict is preserved as an alias so existing startup
// wiring keeps compiling. The "strict-fatal-on-decrypt-fail" behavior
// was retired 2026-05-20 (operational incident: one corrupt ciphertext
// took the entire gateway offline). Callers should migrate to
// BuildKeyPool; the (_, error) signature here always returns nil error.
//
// Deprecated: use BuildKeyPool. Retained only to avoid churning callers.
func (l *ConfigLoader) BuildKeyPoolStrict(cfg *GatewayConfig) (*model.KeyPool, error) {
	return l.buildKeyPool(cfg)
}

func (l *ConfigLoader) buildKeyPool(cfg *GatewayConfig) (*model.KeyPool, error) {
	pool := model.NewKeyPool()

	byProvider := make(map[string][]model.PoolKey)
	byProviderStrategy := make(map[string]string)

	for providerID, kpc := range cfg.KeyPools {
		// T58: ProviderInfo.KeyStrategy is the new canonical home for the
		// pool selector strategy. Fall back to legacy KeyPoolMeta.Strategy
		// during the transition window so a publisher that hasn't migrated
		// yet still works. Once publisher V3 stops writing keypool_meta
		// entirely, this fallback (and the KeyPoolMeta struct) can go.
		strategy := ""
		if provider, ok := cfg.Providers[providerID]; ok && provider.KeyStrategy != "" {
			strategy = provider.KeyStrategy
		} else if kpc.Meta.Strategy != "" {
			strategy = kpc.Meta.Strategy
		}
		if strategy != "" {
			byProviderStrategy[providerID] = strategy
		}
		// Per-provider failure tracking — drives the aggregate
		// provider_keypool_degraded event when 100% of enabled keys for
		// this provider fail KMS decrypt. enabledCount counts the keys
		// that entered the decrypt branch; failedKeyIDs/Aliases collect
		// the ones that didn't survive.
		enabledCount := 0
		var failedKeyIDs []string
		var failedAliases []string
		for _, entry := range kpc.Entries {
			if entry.Status != "enabled" {
				continue
			}
			enabledCount++
			plaintext := entry.Plaintext
			runtimeStatus := entry.Status
			runtimeStatusReason := ""
			providerAccountRef := entry.ProviderAccountRef
			if !model.IsValidProviderAccountRef(providerAccountRef) ||
				keyPoolProviderAccountRefConflicts(entry, plaintext) {
				// Treat untrusted config as a routing admission failure. Never
				// project the raw value: historical writers could otherwise put
				// an API key or BaseURL into UsageEvent.provider_account_ref.
				slog.Error("invalid provider_account_ref; key disabled",
					"provider_id", providerID,
					"key_id", entry.KeyID)
				runtimeStatus = model.PoolKeyStatusDisabled
				runtimeStatusReason = "invalid provider_account_ref"
				providerAccountRef = ""
				plaintext = ""
			} else if plaintext == "" && entry.Ciphertext != "" && l.decryptor != nil {
				decrypted, err := infra.DecryptKeyValue(context.Background(), l.decryptor, entry.Ciphertext)
				if err != nil {
					RecordDecryptResult(false)
					meta := DecryptFailureMeta{
						KeyID:      entry.KeyID,
						ProviderID: providerID,
						Alias:      entry.Alias,
						Ciphertext: entry.Ciphertext,
					}
					// 2026-05-20 incident: strict-fatal startup was retired.
					// Both startup and Pub/Sub reload now keep the gateway
					// up — the failing key is inserted with
					// PoolKeyStatusDecryptFailed so admindebug + planner
					// see it correctly (planner auto-excludes via
					// Status==enabled filter). KMSRetry queues for periodic
					// retry; on success the retry path flips Status back
					// to enabled. Dev/test fixtures may leave KMSRetry nil
					// — fall back to a direct emit so the failure is never
					// silent. Exactly one emission per failure regardless
					// of which branch runs.
					if l.KMSRetry != nil {
						l.KMSRetry.Submit(entry.KeyID, providerID, entry.Alias, entry.Ciphertext, err)
					} else {
						EmitDecryptFailure(l.errorEmitter, meta, err)
					}
					queueSize := 0
					if l.KMSRetry != nil {
						queueSize = l.KMSRetry.Size()
					}
					// 2026-05-20: log the FULL ciphertext alongside the prefix.
					// Encrypted blob is useless without the AES key; ops needs
					// the full bytes to byte-compare against publisher-side
					// storage and re-encrypt locally with the candidate
					// KMS_HMAC_SECRET to validate the decrypt-failure root
					// cause without a second round-trip. Threat model: even
					// if logs leak, attacker still needs the shared secret
					// to derive the AES-256-GCM key.
					slog.Error("KMS decrypt failed; key inserted as decrypt_failed (excluded from rotation, queued for retry)",
						"key_id", entry.KeyID,
						"provider_id", providerID,
						"alias", entry.Alias,
						"ciphertext_len", len(entry.Ciphertext),
						"ciphertext_prefix", ciphertextPrefix(entry.Ciphertext),
						"ciphertext", entry.Ciphertext,
						"queue_size", queueSize,
						"error", err)
					failedKeyIDs = append(failedKeyIDs, entry.KeyID)
					failedAliases = append(failedAliases, entry.Alias)
					// Mark the key visibly broken but keep it in the pool —
					// admindebug shows it, planner skips it, retry path
					// can heal it later.
					runtimeStatus = model.PoolKeyStatusDecryptFailed
					runtimeStatusReason = err.Error()
					plaintext = ""
				} else {
					RecordDecryptResult(true)
					if l.KMSRetry != nil {
						l.KMSRetry.Remove(entry.KeyID)
					}
					plaintext = decrypted
				}
			}
			if runtimeStatus == model.PoolKeyStatusEnabled && providerAccountRef != "" &&
				model.ProviderAccountRefMatchesSecret(providerAccountRef, plaintext) {
				// The plaintext may only become available after KMS decrypt, so
				// repeat the credential-conflict guard before the key is admitted.
				slog.Error("invalid provider_account_ref; key disabled",
					"provider_id", providerID,
					"key_id", entry.KeyID)
				runtimeStatus = model.PoolKeyStatusDisabled
				runtimeStatusReason = "invalid provider_account_ref"
				providerAccountRef = ""
				plaintext = ""
			}
			pk := model.PoolKey{
				ID:                 entry.KeyID,
				Alias:              entry.Alias,
				ProviderID:         providerID,
				ProviderAccountRef: providerAccountRef,
				Plaintext:          plaintext,
				Priority:           entry.Priority,
				Weight:             entry.Weight,
				Status:             runtimeStatus,
				StatusReason:       runtimeStatusReason,
				RPMLimit:           entry.RPMLimit,
				TPMLimit:           entry.TPMLimit,
				// Carry the per-key model whitelist through to the
				// planner. KeyPoolEntry has had these fields for a
				// while but PoolKey previously dropped them — incident
				// 2026-05-20 — so publisher-side allow-lists silently
				// no-op'd at the routing layer.
				EnforceModelWhitelist: entry.EnforceModelWhitelist,
				AllowedModels:         append([]string(nil), entry.AllowedModels...),
			}
			byProvider[providerID] = append(byProvider[providerID], pk)
		}
		// Aggregate signal: if every enabled key for this provider
		// failed decrypt, the provider is unavailable on this node.
		// Only fire when enabledCount > 0 (skip providers whose admin
		// disabled every entry — that's a config choice, not a
		// degradation).
		if enabledCount > 0 && len(failedKeyIDs) == enabledCount {
			EmitProviderKeypoolDegraded(l.errorEmitter, ProviderKeypoolDegradation{
				ProviderID:    providerID,
				FailedCount:   len(failedKeyIDs),
				TotalCount:    enabledCount,
				FailedKeyIDs:  failedKeyIDs,
				FailedAliases: failedAliases,
			})
			slog.Error("provider keypool fully degraded (all KMS decrypts failed)",
				"provider_id", providerID,
				"failed_count", len(failedKeyIDs),
				"total_count", enabledCount,
				"failed_key_ids", failedKeyIDs,
				"failed_aliases", failedAliases)
		}
	}

	pool.SwapAllWithStrategy(byProvider, byProviderStrategy)
	return pool, nil
}

func keyPoolProviderAccountRefConflicts(entry KeyPoolEntry, plaintext string) bool {
	ref := entry.ProviderAccountRef
	if ref == "" {
		return false
	}
	return ref == entry.KeyID || ref == entry.Ciphertext || ref == plaintext
}

// --- 增量更新方法 ---

// EnumerateRouteModelIDs returns the set of model IDs currently present
// in gw:routes. Used by ModelCatalog.Audit to detect cache entries Redis
// no longer has — Audit drops every cache key that isn't in this set,
// converging on Redis when a Pub/Sub delete event was missed.
//
// HGETALL is acceptable here even on the audit hot path: gw:routes is
// small (under a few hundred entries for the worst real deployment) and
// the auditor runs every ~60 s, not per-request.
//
// Returns (nil, err) on transport error so the caller can distinguish
// "Redis says empty" (and should not converge by deletion) from "Redis
// says these IDs". An empty map with nil error is "Redis truly empty".
func (l *ConfigLoader) EnumerateRouteModelIDs(ctx context.Context) (map[string]struct{}, error) {
	raw, err := l.redis.HGetAll(ctx, KeyRoutes)
	if err != nil {
		return nil, fmt.Errorf("HGETALL %s: %w", KeyRoutes, err)
	}
	out := make(map[string]struct{}, len(raw))
	for k := range raw {
		out[k] = struct{}{}
	}
	return out, nil
}

// ReloadAllModels rebuilds the ModelCatalog + Routes maps from scratch via
// HGETALL on gw:model_catalog and gw:routes. Used when a bulk topology
// event lacks a single model_id to invalidate (model_catalog_update_bulk
// / model_route_update_bulk).
func (l *ConfigLoader) ReloadAllModels(ctx context.Context, cfg *GatewayConfig) error {
	type snapshot struct {
		catalog map[string]ModelCatalogEntry
		routes  map[string]RouteConfig
	}
	v, err, _ := l.loadGroup.Do("reload-all-models", func() (any, error) {
		loadCtx, cancel := detachedRedisCtx(ctx, fallbackTimeout)
		defer cancel()
		catalog, err := loadHashFailOnFutureSchema(l.redis, loadCtx, KeyModelCatalog, decodeModelCatalogEntry)
		if err != nil {
			return nil, fmt.Errorf("HGETALL %s: %w", KeyModelCatalog, err)
		}
		routes, err := loadHashFailOnFutureSchema(l.redis, loadCtx, KeyRoutes, decodeRouteConfig)
		if err != nil {
			return nil, fmt.Errorf("HGETALL %s: %w", KeyRoutes, err)
		}
		return snapshot{catalog: catalog, routes: routes}, nil
	})
	if err != nil {
		return err
	}
	got := v.(snapshot)
	cfg.ModelCatalog = got.catalog
	cfg.Routes = got.routes
	slog.Info("all models reloaded", "catalog_count", len(got.catalog), "routes_count", len(got.routes))
	return nil
}

// ReloadProviders rebuilds the Providers map via HGETALL on gw:providers.
// Triggered by provider_update / provider_delete events — provider info
// changes (BaseURL / ApiType / Status / KeyStrategy) ripple into every
// route that references that provider, so callers should follow with a
// BuildModelCatalog pass via applyPostLoadHook.
func (l *ConfigLoader) ReloadProviders(ctx context.Context, cfg *GatewayConfig) error {
	providers, err := loadHashFailOnFutureSchema(l.redis, ctx, KeyProviders, decodeProviderInfoForLoad)
	if err != nil {
		return fmt.Errorf("HGETALL %s: %w", KeyProviders, err)
	}
	cfg.Providers = providers
	slog.Info("providers reloaded", "count", len(providers))
	return nil
}

// ReloadModel reloads a single model's catalog entry + route (2 HGET).
func (l *ConfigLoader) ReloadModel(ctx context.Context, cfg *GatewayConfig, modelID string) error {
	catalogLoaded := false
	routeLoaded := false

	// Reload catalog entry
	catJSON, err := l.redis.HGet(ctx, KeyModelCatalog, modelID)
	if err != nil {
		delete(cfg.ModelCatalog, modelID)
		level := slog.LevelError
		event := "gateway_reload_model_catalog_failed"
		if isRedisNilErr(err) {
			level = slog.LevelWarn
			event = "gateway_reload_model_catalog_miss"
		}
		slog.Log(ctx, level, "gateway reload model catalog unavailable",
			"event", event,
			"model_id", modelID,
			"redis_key", KeyModelCatalog,
			"error", err,
		)
	} else {
		entry, err := decodeModelCatalogEntry(catJSON)
		if err != nil {
			if errors.Is(err, ErrFutureSchemaVersion) {
				return fmt.Errorf("HGET %s[%s]: %w", KeyModelCatalog, modelID, err)
			}
			delete(cfg.ModelCatalog, modelID)
			slog.ErrorContext(ctx, "gateway reload model catalog parse failed",
				"event", "gateway_reload_model_catalog_parse_failed",
				"model_id", modelID,
				"redis_key", KeyModelCatalog,
				"payload_len", len(catJSON),
				"error", err,
			)
		} else {
			cfg.ModelCatalog[modelID] = entry
			catalogLoaded = true
			slog.InfoContext(ctx, "gateway reload model catalog loaded",
				"event", "gateway_reload_model_catalog_loaded",
				"model_id", modelID,
				"redis_key", KeyModelCatalog,
				"revision", entry.Revision,
			)
		}
	}

	// Reload route
	routeJSON, err := l.redis.HGet(ctx, KeyRoutes, modelID)
	if err != nil {
		delete(cfg.Routes, modelID)
		level := slog.LevelError
		event := "gateway_reload_model_route_failed"
		if isRedisNilErr(err) {
			level = slog.LevelWarn
			event = "gateway_reload_model_route_miss"
		}
		slog.Log(ctx, level, "gateway reload model route unavailable",
			"event", event,
			"model_id", modelID,
			"redis_key", KeyRoutes,
			"error", err,
		)
	} else {
		route, err := decodeRouteConfig(routeJSON)
		if err != nil {
			if errors.Is(err, ErrFutureSchemaVersion) {
				return fmt.Errorf("HGET %s[%s]: %w", KeyRoutes, modelID, err)
			}
			delete(cfg.Routes, modelID)
			slog.ErrorContext(ctx, "gateway reload model route parse failed",
				"event", "gateway_reload_model_route_parse_failed",
				"model_id", modelID,
				"redis_key", KeyRoutes,
				"payload_len", len(routeJSON),
				"error", err,
			)
		} else {
			cfg.Routes[modelID] = route
			routeLoaded = true
			slog.InfoContext(ctx, "gateway reload model route loaded",
				"event", "gateway_reload_model_route_loaded",
				"model_id", modelID,
				"redis_key", KeyRoutes,
				"provider_ids", routeProviderIDs(route.Providers),
				"provider_count", len(route.Providers),
				"provider_strategy", route.ProviderStrategy,
				"revision", route.Revision,
			)
		}
	}

	slog.InfoContext(ctx, "model reloaded",
		"event", "gateway_reload_model_complete",
		"model_id", modelID,
		"catalog_loaded", catalogLoaded,
		"route_loaded", routeLoaded,
	)
	return nil
}

func routeProviderIDs(entries []RouteEntry) []string {
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.ProviderID)
	}
	return ids
}

// ReloadKeyPool reloads one provider's full pool from Redis:
//
//	HGETALL gw:keypool:{provider_id}   → all entries
//	HGet    gw:keypool_meta {provider_id} → pool meta (Strategy + Revision)
//
// Called on every keypool_* PubSub message — gateway always pulls the
// full latest snapshot for the affected provider, so per-entry / per-pool
// publisher messages converge to the same handler.
func (l *ConfigLoader) ReloadKeyPool(ctx context.Context, cfg *GatewayConfig, providerID string) error {
	entries, errEntries := l.redis.HGetAll(ctx, KeyPoolKey(providerID))
	metaJSON, errMeta := l.redis.HGet(ctx, KeyKeyPoolMeta, providerID)

	if (errEntries != nil || len(entries) == 0) && errMeta != nil {
		delete(cfg.KeyPools, providerID)
		slog.Info("keypool removed", "provider_id", providerID)
		return nil
	}

	kpc := KeyPoolConfig{}
	if errMeta == nil {
		if err := json.Unmarshal([]byte(metaJSON), &kpc.Meta); err != nil {
			return fmt.Errorf("parse keypool_meta %s: %w", providerID, err)
		}
		if err := GuardSchemaVersion(kpc.Meta.SchemaVersion, KeyPoolMetaSchemaVersion); err != nil {
			slog.Warn("keypool_meta schema version too new, dropping pool",
				"provider_id", providerID, "error", err)
			delete(cfg.KeyPools, providerID)
			return nil
		}
	}
	if kpc.Meta.ProviderID == "" {
		kpc.Meta.ProviderID = providerID
	}
	if errEntries == nil {
		kpc.Entries = make([]KeyPoolEntry, 0, len(entries))
		for keyID, raw := range entries {
			var entry KeyPoolEntry
			if err := json.Unmarshal([]byte(raw), &entry); err != nil {
				slog.Warn("parse keypool entry failed, skipping",
					"provider_id", providerID, "key_id", keyID, "error", err)
				continue
			}
			if err := GuardSchemaVersion(entry.SchemaVersion, KeyPoolEntrySchemaVersion); err != nil {
				slog.Warn("keypool entry schema version too new, skipping",
					"provider_id", providerID, "key_id", keyID, "error", err)
				continue
			}
			if entry.KeyID == "" {
				entry.KeyID = keyID
			}
			kpc.Entries = append(kpc.Entries, entry)
		}
	}
	// PR-22BA 2026-05-22: detect ciphertext rotation for existing KeyIDs
	// BEFORE overwriting the cached snapshot. Any rotated key gets its
	// runtime auth_degraded marker dropped so the freshly-issued
	// credential isn't held back by stale 15-min cooling. nil-safe.
	if oldKPC, ok := cfg.KeyPools[providerID]; ok {
		emitCiphertextRotationClears(ctx, l.keyHealthClearer, oldKPC.Entries, kpc.Entries)
	}
	cfg.KeyPools[providerID] = kpc
	slog.Info("keypool reloaded", "provider_id", providerID, "entries", len(kpc.Entries))
	return nil
}

// ReloadProductPolicies rebuilds the product route_graph index from the
// complete gw:product_policies hash. A bad reference keeps the last-good
// index; a future schema aborts so callers do not accidentally downgrade
// unknown wire semantics.
func (l *ConfigLoader) ReloadProductPolicies(ctx context.Context, cfg *GatewayConfig) error {
	return l.reloadProductPolicies(ctx, cfg, true)
}

func (l *ConfigLoader) reloadProductPolicies(ctx context.Context, cfg *GatewayConfig, failOnFutureSchema bool) error {
	if cfg == nil {
		return fmt.Errorf("gateway config is nil")
	}
	var (
		policies map[string]ProductRuntimePolicy
		err      error
	)
	if failOnFutureSchema {
		policies, err = loadHashFailOnFutureSchema(l.redis, ctx, KeyProductPolicies, decodeProductRuntimePolicy)
	} else {
		policies, err = loadHash(l.redis, ctx, KeyProductPolicies, decodeProductRuntimePolicy)
	}
	if err != nil {
		return fmt.Errorf("HGETALL %s: %w", KeyProductPolicies, err)
	}
	previous := cfg.ProductRouteIndex
	if previous == nil {
		previous = EmptyProductRouteIndex()
	}
	next, err := buildProductRouteIndex(cfg, policies, previous)
	if err != nil {
		return err
	}
	if next == previous {
		if len(next.Rejections()) > 0 {
			rejections := next.Rejections()
			last := rejections[len(rejections)-1]
			slog.WarnContext(ctx, "product route snapshot rejected; keeping last-good index",
				"event", "product_route_snapshot_rejected",
				"product_id", last.ProductID,
				"reason", last.Reason,
				"detail", last.Detail,
				"bad_provider_id", last.BadProviderID,
				"revision", last.Revision,
				"fail_closed", last.FailClosed,
			)
		}
		return nil
	}
	cfg.ProductPolicies = policies
	cfg.ProductRouteIndex = next
	for _, rej := range next.Rejections() {
		slog.WarnContext(ctx, "product route policy rejected during index reload",
			"event", "product_route_snapshot_rejected",
			"product_id", rej.ProductID,
			"reason", rej.Reason,
			"detail", rej.Detail,
			"bad_provider_id", rej.BadProviderID,
			"revision", rej.Revision,
			"fail_closed", rej.FailClosed,
		)
	}
	slog.InfoContext(ctx, "product route index reloaded",
		"event", "product_route_index_reloaded",
		"policies", len(policies),
		"compiled_products", len(next.products),
		"rejections", len(next.Rejections()),
		"revision", next.Revision(),
		"snapshot_epoch", next.SnapshotEpoch(),
	)
	return nil
}

// loadAllKeyPools fetches every provider's pool at startup. Uses
// gw:keypool_meta as the provider enumeration source (one HGETALL), then
// HGETALLs each gw:keypool:{provider_id}. Tolerates a provider with meta
// but no entries (and vice versa).
func (l *ConfigLoader) loadAllKeyPools(ctx context.Context) (map[string]KeyPoolConfig, error) {
	metaMap, err := l.redis.HGetAll(ctx, KeyKeyPoolMeta)
	if err != nil {
		return nil, fmt.Errorf("HGETALL %s: %w", KeyKeyPoolMeta, err)
	}
	pools := make(map[string]KeyPoolConfig, len(metaMap))
	for providerID, metaJSON := range metaMap {
		var meta KeyPoolMeta
		if err := json.Unmarshal([]byte(metaJSON), &meta); err != nil {
			slog.Warn("parse keypool_meta failed, skipping",
				"provider_id", providerID, "error", err)
			continue
		}
		if err := GuardSchemaVersion(meta.SchemaVersion, KeyPoolMetaSchemaVersion); err != nil {
			slog.Warn("keypool_meta schema version too new, skipping pool",
				"provider_id", providerID, "error", err)
			continue
		}
		if meta.ProviderID == "" {
			meta.ProviderID = providerID
		}
		entriesMap, err := l.redis.HGetAll(ctx, KeyPoolKey(providerID))
		if err != nil {
			slog.Warn("HGETALL keypool failed",
				"provider_id", providerID, "error", err)
			continue
		}
		entries := make([]KeyPoolEntry, 0, len(entriesMap))
		for keyID, raw := range entriesMap {
			var e KeyPoolEntry
			if err := json.Unmarshal([]byte(raw), &e); err != nil {
				slog.Warn("parse keypool entry failed, skipping",
					"provider_id", providerID, "key_id", keyID, "error", err)
				continue
			}
			if err := GuardSchemaVersion(e.SchemaVersion, KeyPoolEntrySchemaVersion); err != nil {
				slog.Warn("keypool entry schema version too new, skipping",
					"provider_id", providerID, "key_id", keyID, "error", err)
				continue
			}
			if e.KeyID == "" {
				e.KeyID = keyID
			}
			entries = append(entries, e)
		}
		pools[providerID] = KeyPoolConfig{Meta: meta, Entries: entries}
	}
	return pools, nil
}

// ReloadPlatform reloads platform config (1 GET).
//
// #64 2026-05-26: now runs the same per-field merge against yaml
// defaults as the cold-start path, so Pub/Sub-pushed sparse objects
// don't blanket-suppress yaml-sourced fields.
//
// Reload differs from cold-start on one axis: when the Redis key
// has gone missing on a reload, we KEEP the last-known-good
// in-memory config rather than blasting it with defaults. Operators
// rely on the gateway running on the previous Platform until
// publisher restores the key (TestReloadPlatform_AbsentKey_RetainsExistingConfig).
func (l *ConfigLoader) ReloadPlatform(ctx context.Context, cfg *GatewayConfig) error {
	type result struct {
		platform *PlatformConfig
		keep     bool
	}
	v, err, _ := l.loadGroup.Do("reload-platform", func() (any, error) {
		loadCtx, cancel := detachedRedisCtx(ctx, fallbackTimeout)
		defer cancel()
		platform, ok := l.loadPlatformWithMerge(loadCtx, "reload", true /* keepOnAbsent */)
		return result{platform: platform, keep: !ok}, nil
	})
	if err != nil {
		return err
	}
	got := v.(result)
	if got.keep {
		return nil
	}
	cfg.Platform = got.platform
	return nil
}

// loadPlatformWithMerge does the GET → parse → per-field merge dance
// shared between cold-start (LoadAll step 5) and the Pub/Sub reload
// path (ReloadPlatform).
//
// keepOnAbsent semantics:
//   - false (cold start): Redis nil ⇒ merge from absent state (defaults applied).
//     Always returns (cfg, true).
//   - true (reload): Redis nil ⇒ return (nil, false). Caller keeps the
//     existing in-memory config. Real GET error still merges (so a flaky
//     Redis doesn't permanently leave us on stale data).
//
// Returns a non-nil PlatformConfig + true in all other modes:
//   - Redis JSON parse error  → defaults (or hardcoded), with warn log
//   - Schema version mismatch → still merge (Redis structure usable)
//
// The merge log is emitted at INFO once per call so operators can see
// in admindebug / kubectl logs which fields ended up on which source.
func (l *ConfigLoader) loadPlatformWithMerge(ctx context.Context, phase string, keepOnAbsent bool) (*PlatformConfig, bool) {
	raw, err := l.redis.Get(ctx, KeyPlatformConfig)
	var redisCfg PlatformConfig
	var rawBytes []byte
	switch {
	case err == nil:
		rawBytes = []byte(raw)
		if jerr := json.Unmarshal(rawBytes, &redisCfg); jerr != nil {
			slog.Warn("platform config JSON parse failed, treating as absent and using defaults",
				"phase", phase, "error", jerr)
			rawBytes = nil
			redisCfg = PlatformConfig{}
		} else if gerr := GuardSchemaVersion(redisCfg.SchemaVersion, PlatformConfigSchemaVersion); gerr != nil {
			slog.Warn("platform config schema version mismatch but merging anyway",
				"phase", phase, "got", redisCfg.SchemaVersion, "want", PlatformConfigSchemaVersion, "error", gerr)
		}
	case errors.Is(err, infra.ErrRedisNil):
		if keepOnAbsent {
			slog.Info("platform config key absent on reload; keeping existing in-memory config", "phase", phase)
			return nil, false
		}
		slog.Info("platform config not in Redis yet, applying defaults", "phase", phase)
	default:
		// Real Redis error (timeout, disconnect, transient failure). On
		// reload we preserve the last-known-good in-memory config rather
		// than blast it with defaults — same reason as ErrRedisNil above.
		// On cold start there's no last-known-good to preserve so we
		// continue to defaults.
		if keepOnAbsent {
			slog.Warn("platform config reload failed; keeping existing in-memory config", "phase", phase, "error", err)
			return nil, false
		}
		slog.Warn("platform config load failed, applying defaults", "phase", phase, "error", err)
	}

	resolved, resolutions := ResolvePlatformWithDefaults(&redisCfg, rawBytes, l.defaultPlatform)
	LogPlatformResolutions(resolutions)
	slog.Info("platform config resolved", "phase", phase)
	return resolved, true
}

// ReloadSecurity reloads security policy from two Redis Sets.
//
// Publisher (since V2 — 2026-05-13) writes:
//
//	gw:revoked_keys   Set, members = key_hash (64-hex)
//	gw:ip_blocklist   Set, members = IP / CIDR
//
// Failures on individual SMEMBERS keep the other key's data so a transient
// outage on one Set doesn't blow away both lists. UpdatedAt is filled in
// with the current reload time so downstream observers (e.g. metrics) keep
// the field non-zero — the wire format no longer carries a publisher-side
// timestamp.
func (l *ConfigLoader) ReloadSecurity(ctx context.Context, cfg *GatewayConfig) error {
	policy := &SecurityPolicy{UpdatedAt: time.Now().Unix()}

	revoked, errRevoked := l.redis.SMembers(ctx, KeyRevokedKeys)
	if errRevoked == nil {
		policy.RevokedKeys = revoked
	}

	blocked, errBlocked := l.redis.SMembers(ctx, KeyIPBlocklist)
	if errBlocked == nil {
		policy.BlockedIPs = blocked
	}

	if errRevoked != nil && errBlocked != nil {
		return fmt.Errorf("security reload: revoked=%w blocked=%v", errRevoked, errBlocked)
	}

	cfg.Security = policy
	slog.Info("security policy reloaded",
		"revoked_keys", len(policy.RevokedKeys),
		"blocked_ips", len(policy.BlockedIPs))
	return nil
}

// --- 内部 helper ---

func loadHash[T any](redis infra.RedisClient, ctx context.Context, key string, parse func(string) (T, error)) (map[string]T, error) {
	return loadHashWithSchemaPolicy(redis, ctx, key, parse, false)
}

func loadHashFailOnFutureSchema[T any](redis infra.RedisClient, ctx context.Context, key string, parse func(string) (T, error)) (map[string]T, error) {
	return loadHashWithSchemaPolicy(redis, ctx, key, parse, true)
}

func loadHashWithSchemaPolicy[T any](redis infra.RedisClient, ctx context.Context, key string, parse func(string) (T, error), failOnFutureSchema bool) (map[string]T, error) {
	data, err := redis.HGetAll(ctx, key)
	if err != nil {
		return nil, err
	}

	rejected := 0
	result := make(map[string]T, len(data))
	for field, value := range data {
		item, err := parse(value)
		if err != nil {
			if failOnFutureSchema && errors.Is(err, ErrFutureSchemaVersion) {
				return nil, err
			}
			rejected++
			slog.Warn("skip invalid entry", "key", key, "field", field, "error", err)
			continue
		}
		result[field] = item
	}
	// Single summary log per load so operators see "校验通过 N 条 / 拒
	// M 条" without grep'ing per-field Warn lines. Only emits when
	// something was rejected — clean loads stay silent here (the
	// per-section reload log already says "loaded count=N").
	if rejected > 0 {
		slog.Warn("hash load completed with invalid entries",
			"key", key, "accepted", len(result), "rejected", rejected)
	}
	return result, nil
}
