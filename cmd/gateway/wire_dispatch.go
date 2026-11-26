package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/runtime"
	"github.com/tokenplatform/gateway/internal/tokencount"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// buildProviderCodeMap snapshots provider UUID → code from the loaded
// providers Hash. Used for human-readable provider_name in error
// metadata (debug mode). Empty when no providers loaded yet.
func buildProviderCodeMap(providers map[string]configsync.ProviderInfo) map[string]string {
	out := make(map[string]string, len(providers))
	for id, p := range providers {
		if p.Code != "" {
			out[id] = p.Code
		}
	}
	return out
}

// Provider validation moved to provider_validate.go. The runtime now rejects
// missing/invalid protocol_bindings instead of silently re-routing providers.
//
// resolveProviderStrict returns the effective strict mode given the yaml
// override and the deployment environment. Production defaults to strict
// (fail-close on bad provider config); dev / staging default to non-strict
// so local rigs can still come up while showing invalid provider status.
//
// Environment resolution mirrors resolveEnv() — empty yaml + empty env
// defaults to "production", so a stripped-down production manifest still
// gets strict checking even without an explicit environment line.
func resolveProviderStrict(cfg *infra.Config) bool {
	if cfg.ProviderPrecheck.Strict != nil {
		return *cfg.ProviderPrecheck.Strict
	}
	return strings.EqualFold(resolveEnv(cfg), "production")
}

// cbLayerOverride translates a yaml CBLayerConfig into runtime.CBConfig. Zero
// fields are left zero so NewScopedCB falls back to the per-layer default.
func cbLayerOverride(cfg infra.CBLayerConfig) runtime.CBConfig {
	out := runtime.CBConfig{
		Window:        cfg.Window,
		FailThreshold: cfg.FailThreshold,
		MinRequests:   cfg.MinRequests,
		RecoveryCount: cfg.RecoveryCount,
		ProbeLimit:    cfg.ProbeLimit,
	}
	if cfg.OpenDurationMs > 0 {
		out.OpenDuration = time.Duration(cfg.OpenDurationMs) * time.Millisecond
	}
	if cfg.QuarantineDurationMs > 0 {
		out.QuarantineDuration = time.Duration(cfg.QuarantineDurationMs) * time.Millisecond
	}
	if cfg.MirrorTTLBaseMs > 0 {
		out.MirrorTTLBase = time.Duration(cfg.MirrorTTLBaseMs) * time.Millisecond
	}
	if cfg.MirrorTTLMaxMultiplier > 0 {
		out.MirrorTTLMaxMultiplier = cfg.MirrorTTLMaxMultiplier
	}
	return out
}

type dispatchState struct {
	keyPoolState     *runtime.KeyPoolState
	metricsRecorder  observe.MetricsRecorder
	providerCCLimits map[string]int
	scopedCB         *runtime.ScopedCB
	authHealth       *runtime.AuthHealth // PR-22BA: PoolKey 401 runtime degradation tracker
	transport        upstream.Transport
	adapters         *upstream.AdapterRegistry
	profiles         *providerprofile.Registry // shared with adapters via SetProviderProfiles; exposed for debug UI
	planner          *routing.DefaultPlanner
	providerGate     *providerctl.CombinedProviderGate
	dispatcher       *dispatch.Dispatcher
	overrideCache    *routing.OverrideCache      // nil when shadow mode != enforce
	killSwitches     *runtime.KillSwitchRegistry // nil = admin kill-switch endpoints disabled
	dedicatedCreds   *model.DedicatedCredentialCache
	productRouteGate bool
	// configPublisher emits the canonical Pub/Sub events publisher
	// would emit. Gateway itself isn't a publisher — the only consumer
	// is admindebug's provider hot-edit endpoint, where it lets
	// /admindebug/providers/{id}/api-types reuse the same reload path
	// production code follows. Nil = admindebug write disabled.
	configPublisher *configsync.ConfigPublisher
}

func buildDispatcher(
	cfg *infra.Config,
	gwConfig *configsync.GatewayConfig,
	redis infra.RedisClient,
	loader *configsync.ConfigLoader,
	catalog *model.ModelCatalog,
	keyPool *model.KeyPool,
	emitter observe.EventEmitter,
	as authState,
	shadow shadowState,
	dedicatedDecryptor model.DedicatedCredentialDecryptor,
) (*dispatch.Dispatcher, dispatchState) {
	// ---- Routing planner ----
	planner := routing.NewDefaultPlanner(
		&routing.PriorityModelSelector{},
		&routing.PriorityKeySelector{},
	)
	planner.SetPolicyResolver(routing.NewDefaultRoutePolicyResolver(gwConfig.Platform.DefaultProviderStrategy))
	planner.SetProductRouteIndex(gwConfig.ProductRouteIndex)
	productRouteGate := productRouteEnforceEnabledFromEnv(os.Getenv)
	planner.SetProductRouteEnforceEnabled(productRouteGate)
	slog.Info("product route enforce gate configured",
		"enabled", productRouteGate,
		"envvar", "GATEWAY_PRODUCT_ROUTE_ENFORCE")
	planner.RegisterStrategy(routing.NewLeastBusyModelSelector(redis))
	latencyTracker := routing.NewLatencyTracker()
	planner.RegisterStrategy(routing.NewLatencyModelSelector(latencyTracker))
	// Key-side selection strategies. KeyPoolConfig.Strategy resolves through this
	// registry; empty/unknown strategy falls back to PriorityKeySelector
	// (the default KeySelector passed to NewDefaultPlanner above).
	planner.RegisterKeyStrategy(&routing.WeightKeySelector{})
	planner.RegisterKeyStrategy(routing.NewLeastBusyKeySelector(redis))
	if gwConfig.Platform.MaxFallbackDepth > 0 {
		planner.SetMaxFallbackDepth(gwConfig.Platform.MaxFallbackDepth)
		slog.Info("model fallback chain enabled", "max_depth", gwConfig.Platform.MaxFallbackDepth)
	}
	{
		// Lock cross-provider fallback at startup based on the loaded
		// disclosure mode. anonymized → cross-provider disallowed.
		// transparent / debug / unset → allowed (default behavior).
		startupResolved := gwConfig.Platform.DisclosurePolicy.Resolve()
		planner.SetCrossProviderFallbackAllowed(startupResolved.ExposeProviderName)
	}

	// ---- Provider gates ----
	gates := providerctl.NewGateChain()
	budgetPolicies := gwConfig.Platform.ProviderBudgetPolicies
	if err := model.ValidateEffectivePolicies(budgetPolicies); err != nil {
		slog.Error("invalid provider budget policies ignored", "error", err)
		budgetPolicies = nil
	}
	combinedProviderGate := providerctl.NewCombinedProviderGate(redis, budgetPolicies)
	gates.Register(combinedProviderGate)
	if len(budgetPolicies) > 0 {
		slog.Info("combined provider gate enabled",
			"budget_policies", len(budgetPolicies),
		)
	}

	providerCCLimits := parseProviderCCPolicyLimits(budgetPolicies)
	if len(providerCCLimits) > 0 {
		slog.Info("provider concurrency limit enabled", "providers", len(providerCCLimits))
	}

	// ---- Adapters & formatters ----
	// Build a fresh registry shell and validate the protocol_bindings-only
	// provider contract before wiring adapters.
	profiles := providerprofile.NewRegistry()
	strict := resolveProviderStrict(cfg)
	validations, err := validateAndRegisterProviderProfiles(profiles, gwConfig.Providers, strict)
	if err != nil {
		// Strict mode: at least one provider has missing/invalid
		// protocol_bindings. Fail-close before listener so misconfig is visible.
		// To bypass in dev/staging, set provider_precheck.strict: false.
		panic(fmt.Errorf("provider precheck failed at startup: %w", err))
	}
	adapters := upstream.NewDefaultAdapterRegistry(profiles)
	adapters.SetProviderProfiles(profiles)
	// Continue the chain — for each provider whose binding schema validated,
	// check that the resolved bundle is registered AND complete (Request +
	// Response non-nil). Old adapters.ValidateProviderProfiles(nil) is now
	// redundant; precheckProviderBundles does the same check per-provider
	// with structured validation results carried alongside R.1's output.
	validations, err = precheckProviderBundles(validations, profiles, gwConfig.Providers, adapters, strict)
	if err != nil {
		panic(fmt.Errorf("provider precheck failed at bundle stage: %w", err))
	}
	_ = validations // R.4 follow-up: surface to admindebug /state/providers
	slog.Info("adapter registry initialized", "providers", len(providerprofile.List()), "bundles", 6)

	formatters := response.NewDefaultFormatterRegistry()

	// ---- Transport ----
	transportOpts := upstream.TransportOptions{
		TimeoutMs:           gwConfig.Platform.DefaultTimeout,
		StreamTimeoutMs:     gwConfig.Platform.StreamTimeout,
		FirstTokenTimeoutMs: gwConfig.Platform.FirstTokenTimeout,
		StreamIdleTimeoutMs: gwConfig.Platform.StreamIdleTimeoutMs,
		StreamUsageDrainMs:  gwConfig.Platform.StreamUsageDrainMs,
		StreamUsageDrainMaxConcurrent: gwConfig.Platform.StreamUsageDrainMaxConcurrent,
		// B1: per-provider TTFB override (gateway-local, from yaml
		// upstream.provider_first_token_timeout_ms). Not Redis-driven.
		ProviderFirstTokenTimeoutMs: cfg.Upstream.ProviderFirstTokenTimeoutMs,
		// Per-provider mid-stream idle override (gateway-local).
		ProviderStreamIdleTimeoutMs: cfg.Upstream.ProviderStreamIdleTimeoutMs,
		// P0-1 (2026-05-25): SSE keepalive cadence — anti-ALB-idle measure.
		// 0 falls back to TransportOptions default (15s) inside normalize.
		SSEKeepaliveIntervalMs: gwConfig.Platform.SSEKeepaliveIntervalMs,
		RawBodyCaptureEnabled:  cfg.Events.EffectiveRawBodyCaptureEnabled(),
		Emitter:                emitter,
		// BUG-10: yaml upstream.max_response_bytes flows here. Zero falls
		// back to TransportOptions's normalized default (50 MiB).
		MaxResponseBytes:             cfg.Upstream.MaxResponseBytes,
		UpstreamErrorBodyLogCapBytes: cfg.Upstream.ErrorBodyLogCapBytes,
	}
	if transportOpts.TimeoutMs == 0 {
		transportOpts.TimeoutMs = 60000
	}
	if transportOpts.StreamTimeoutMs == 0 {
		transportOpts.StreamTimeoutMs = 1800000
	}
	// Dispatch fast path (same-protocol zero-copy) is always active; eligibility
	// is decided per-request by the data-driven CanZeroCopyPassthrough gate.
	// The former GATEWAY_DISPATCH_FAST_PATH global kill-switch was retired.
	slog.Info("dispatch fast path active (per-request data-driven eligibility)")
	// P0-1 (2026-05-25): surface the SSE keepalive cadence at startup so
	// operators can spot misconfiguration (e.g. 0 = disabled) without
	// having to dump TransportOptions. After NewHTTPTransport runs, the
	// option has been through normalizeTransportOptions which applies the
	// 15s default and clamps negatives to 0.
	transport := upstream.NewHTTPTransport(transportOpts, adapters)
	warnOrphanProviderTimeoutOverrides(cfg.Upstream.ProviderFirstTokenTimeoutMs, cfg.Upstream.ProviderStreamIdleTimeoutMs, gwConfig.Providers)
	if effectiveKA := transport.CurrentOptions().SSEKeepaliveIntervalMs; effectiveKA > 0 {
		slog.Info("SSE keepalive frame injection active",
			"interval_ms", effectiveKA,
			"recommendation", "must be < smallest intermediate idle timer (ALB default 60s)",
		)
	} else {
		slog.Warn("SSE keepalive disabled — long streams behind ALB/NAT will be cut at idle timer",
			"set_via", "platform.sse_keepalive_interval_ms (publisher PlatformConfig)",
		)
	}

	// ---- ScopedCB (three-layer circuit breaker: keyRoute → providerModel → providerEndpt) ----
	// PR-22AU+AW+AY: accountModel tier removed; promotion now jumps straight
	// from keyRoute to providerModel.
	scopedCB := runtime.NewScopedCB(runtime.ScopedCBConfig{
		PromoteToProviderModel: 2,
		PromoteToProviderEndpt: 2,
		KeyRoute:               cbLayerOverride(cfg.CircuitBreaker.KeyRoute),
		ProviderModel:          cbLayerOverride(cfg.CircuitBreaker.ProviderModel),
		ProviderEndpt:          cbLayerOverride(cfg.CircuitBreaker.ProviderEndpt),
	})
	// PR-22AS: schema change — per-key Redis SET (with TTL) instead of
	// a single hash. Each scope-key gets its own
	//   gw:health:state:{scope}:{key}  SET EX <effective_ttl>
	// so dead entries auto-expire while active ones get refreshed on every
	// transition. ttl is provided by the tracker (exponential backoff —
	// see runtime.CBConfig.MirrorTTLBase). newState=Closed → ttl=0 → DEL.
	scopedCB.SetTransitionCallback(func(scope, key string, old, new runtime.CircuitState, ttl time.Duration) {
		bgCtx := context.Background()
		mirrorKey := "gw:health:state:" + scope + ":" + key
		switch new {
		case runtime.StateOpen, runtime.StateHalfOpen:
			seconds := int(ttl.Seconds())
			if seconds < 1 {
				seconds = 1 // SET EX 0 means no expiry — clamp to 1s as safety
			}
			_ = redis.Set(bgCtx, mirrorKey, new.String(), seconds)
		case runtime.StateClosed:
			_ = redis.Del(bgCtx, mirrorKey)
		}
		_ = redis.Publish(bgCtx, "gw:health:update",
			scope+":"+key+":"+new.String())
		// Audit trail at the moment of transition. Without this, only
		// "key_route_cb_open" appears later when planner skips the key —
		// the trigger event itself (which upstream failure crossed the
		// threshold) is invisible. LastFailure has been recorded by
		// applyClassWithResult just before this callback fires.
		snap, hasSnap := scopedCB.LastFailure(scope, key)
		args := []any{
			"scope", scope,
			"scope_key", key,
			"old_state", old.String(),
			"new_state", new.String(),
			"ttl_sec", int(ttl.Seconds()),
		}
		if hasSnap {
			args = append(args,
				"request_id", snap.RequestID,
				"client_request_id", snap.ClientRequestID,
				"last_upstream_status", snap.UpstreamStatus,
				"last_upstream_err", snap.UpstreamErr,
				"last_error_class", snap.ErrorClass,
				"last_normalized_code", snap.NormalizedCode,
				"last_provider_id", snap.ProviderID,
				"last_key_id", snap.KeyID,
				"last_model", snap.Model,
				"last_at", snap.At.UTC().Format(time.RFC3339Nano),
			)
		}
		// Only log the failing transition (→Open). HalfOpen/Closed are
		// the recovery path — normal operation flowing back. The Redis
		// mirror SET/DEL + Publish above already broadcasts those
		// events to anyone subscribed; no need to spam stderr too.
		if new == runtime.StateOpen {
			slog.Warn("cb_transition_open", args...)
		}
	})

	// ScopedHealthFilter checks provider-model and provider-endpoint CB scopes.
	scopedFilter := routing.NewScopedHealthFilter(scopedCB)
	planner.RegisterFilter(scopedFilter)
	planner.SetScopedHealthChecker(scopedCB)
	keyPoolState := runtime.NewKeyPoolState(redis)
	planner.SetCoolingChecker(keyPoolState)

	// PR-22BA 2026-05-22: runtime PoolKey 401-degradation tracker. When
	// upstream returns 401/403 enough times in a row for a key, the
	// tracker writes a shared Redis marker so all gateway instances
	// skip the dead key. Production case: gpt-5.5 sub2api token_invalidated.
	authHealthCfg := runtime.AuthHealthConfig{
		FailureThreshold: gwConfig.Platform.AuthHealth.FailureThreshold,
		FailureWindowSec: gwConfig.Platform.AuthHealth.FailureWindowSec,
		CoolingSec:       gwConfig.Platform.AuthHealth.CoolingSec,
	}
	nodeID := getEnvOrDefault("NODE_ID", "")
	if nodeID == "" {
		if h, err := os.Hostname(); err == nil {
			nodeID = h
		}
	}
	authHealth := runtime.NewAuthHealth(redis, nodeID, emitter, authHealthCfg)
	planner.SetAuthHealthChecker(authHealth)
	loader.SetKeyHealthClearer(authHealth)
	slog.Info("auth_health tracker installed",
		"node_id", nodeID,
		"failure_threshold", authHealthCfg.FailureThreshold,
		"failure_window_sec", authHealthCfg.FailureWindowSec,
		"cooling_sec", authHealthCfg.CoolingSec)

	// T31: under enforce, replace the legacy EWMA latency selector with the
	// ClusterShadow-driven ShadowSelector. Observe/off keep the EWMA path so
	// rollback is just an env-var change.
	var overrideCache *routing.OverrideCache
	if shadow.mode == routing.ShadowModeEnforce && shadow.shadow != nil {
		// OverrideCache reads gw:routing:overrides. Bootstrap pull is
		// best-effort: failures log a warning but don't abort startup —
		// the periodic refresh (wired in wire_runtime.go) recovers when
		// Redis comes back. An empty cache is a safe no-op.
		overrideCache = routing.NewOverrideCache(redis, gwclock.System{})
		bootstrapCtx, cancel := context.WithTimeout(context.Background(), shadowBootstrapTimeout)
		if err := overrideCache.Reload(bootstrapCtx); err != nil {
			slog.Warn("override cache bootstrap failed; selector starts empty",
				"error", err.Error())
		}
		cancel()

		planner.RegisterStrategy(routing.NewShadowSelector(
			shadow.shadow,
			scopedCB,
			overrideCache,
			routing.NewRequestContextDecisionEmitter(),
			routing.ShadowSelectorConfig{
				BufferRatio:         0.15,
				LatencySLOCeilingMs: 5000,
			},
		))
		slog.Info("latency selector cut over to ClusterShadow",
			"region", shadow.region, "buffer_ratio", 0.15, "ceiling_ms", 5000)
	}

	// ---- Dispatcher ----
	d := dispatch.NewDispatcher(planner, gates, transport, catalog, keyPool, emitter, as.concurrencyLimiter, adapters, formatters)
	// Platform-scope leases live in the node-local CC limiter, not Redis.
	// Without this wiring, ReleaseConcurrency would route platform releases
	// through the Redis lease limiter and the in-memory counter would leak
	// until every request 429'd (2026-05-23 production incident).
	d.SetPlatformCCLimiter(as.platformCCLimiter)
	d.SetTPMCorrector(response.NewTPMCorrector(redis))
	if gwConfig.Platform.AttemptTimeoutMs > 0 {
		d.SetAttemptTimeoutMs(int64(gwConfig.Platform.AttemptTimeoutMs))
	}
	d.SetIdempotencyRedis(redis)
	dedicatedCache := model.NewDedicatedCredentialCache(dedicatedDecryptor, model.DedicatedCredentialCacheOptions{
		TTL:         10 * time.Minute,
		NegativeTTL: 10 * time.Second,
		MaxEntries:  50000,
	})
	d.SetDedicatedCredentialCache(dedicatedCache)
	d.SetCoolingRecorder(keyPoolState)
	d.SetLatencyRecorder(latencyTracker)
	// T31: feed the latency shadow LocalStore in observe / enforce modes.
	// Off mode wires a noop store + nil aliases so the recorder skips work
	// without a nil check at the executor.
	if shadow.localStore != nil {
		var aliasReg *routing.AliasRegistry
		if shadow.mode != routing.ShadowModeOff {
			aliasReg = shadow.aliases
		}
		d.SetShadowSampleRecorder(routing.NewShadowSampleRecorder(shadow.localStore, aliasReg))
	}
	d.SetRequestFinalizer(dispatch.NewRedisRequestFinalizer(redis))
	// DisclosurePolicy owns X-Gateway-Actual-Model emission alongside other
	// provider-leakage controls. Empty Mode falls back to anonymized.
	d.SetDisclosurePolicy(gwConfig.Platform.DisclosurePolicy)
	slog.Info("disclosure policy installed", "mode", gwConfig.Platform.DisclosurePolicy.Mode)
	d.SetProviderCodes(buildProviderCodeMap(gwConfig.Providers))
	if len(providerCCLimits) > 0 {
		d.SetProviderCCLimits(providerCCLimits)
	}
	// PR-22AT: per-key fair-share floor (yaml only; not control-plane).
	d.SetProviderCCMinPerKey(cfg.ProviderCC.MinPerKey)
	// Key cooling after a 429 without Retry-After (yaml only; not control-plane).
	d.SetRateLimitDefaultCooldown(time.Duration(cfg.RateLimitCooling.DefaultCooldownMs) * time.Millisecond)

	metricsRecorder := observe.NewPrometheusRecorder()
	d.SetMetrics(metricsRecorder)
	d.SetScopedCB(scopedCB)
	d.SetAuthHealth(authHealth)

	// Bounded post-process worker pool replaces "every request spawns one
	// goroutine" pattern. Workers handle TPM correction / metrics /
	// idempotency cache writes. Queue full → task dropped (best-effort
	// observability/idempotency hints, never request-blocking).
	postProcessPool := dispatch.NewPostProcessPool(8, 1024)
	d.SetPostProcessPool(postProcessPool)
	// Expose pool-overflow drops to Prometheus. Sustained nonzero rate
	// indicates the pool is undersized for the current QPS or a downstream
	// dependency (Redis idempotency cache, TPM corrector) is stalled.
	observe.RegisterDroppedCounter(
		"gw_post_process_pool_dropped_total",
		"Cumulative count of post-process tasks dropped due to bounded queue overflow.",
		"post_process_pool",
		postProcessPool,
	)

	// Response fast path is always on; per-response eligibility gates it.
	d.SetResponseFastPath(true)
	d.SetRawBodyCapture(cfg.Events.EffectiveRawBodyCaptureEnabled())
	d.SetEstimateOptions(tokencount.BoundedOptions{
		MaxBytes:   cfg.Limits.MaxEstimateInputBytes,
		ChunkBytes: cfg.Limits.EstimateChunkBytes,
	})

	// Kill-switch registry (A10). One per process; backing storage is
	// Redis hash gw:kill_switches (best-effort) + in-process atomic. The
	// admin endpoint that flips switches lives in admin_kill_switch.go.
	killSwitches := runtime.NewKillSwitchRegistry(redis)
	syncCtx, syncCancel := context.WithTimeout(context.Background(), 2*time.Second)
	killSwitches.SyncFromRedis(syncCtx)
	syncCancel()
	killSwitches.RegisterEmitter(emitter)

	// Connection pool warm-up: kick off in the background so we don't delay
	// the listener coming up if a provider is slow / unreachable. First real
	// request to an already-warmed bucket skips TCP + TLS + HTTP/2 handshake
	// (~100–500ms on cross-region routes).
	go runStartupPrewarm(transport, gwConfig.Providers)

	return d, dispatchState{
		keyPoolState:     keyPoolState,
		metricsRecorder:  metricsRecorder,
		providerCCLimits: providerCCLimits,
		scopedCB:         scopedCB,
		authHealth:       authHealth,
		transport:        transport,
		adapters:         adapters,
		profiles:         profiles,
		planner:          planner,
		providerGate:     combinedProviderGate,
		dispatcher:       d,
		overrideCache:    overrideCache,
		killSwitches:     killSwitches,
		dedicatedCreds:   dedicatedCache,
		productRouteGate: productRouteGate,
		configPublisher:  configsync.NewConfigPublisher(redis),
	}
}

func productRouteEnforceEnabledFromEnv(getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	raw := strings.TrimSpace(getenv("GATEWAY_PRODUCT_ROUTE_ENFORCE"))
	if raw == "" {
		return false
	}
	switch strings.ToLower(raw) {
	case "1", "true", "t", "yes", "y", "on", "enforce", "enabled":
		return true
	case "0", "false", "f", "no", "n", "off", "shadow", "disabled":
		return false
	default:
		slog.Warn("invalid GATEWAY_PRODUCT_ROUTE_ENFORCE ignored; route_graph enforce gate remains disabled", "value", raw)
		return false
	}
}

// warnOrphanProviderTimeoutOverrides guards the per-provider TTFB / idle
// override maps against silent key mismatch (2026-10-15): the maps are keyed
// by AttemptPlan.ProviderID, and a typo'd or stale key simply never matches
// — no error, no effect (the N1 silent-misconfiguration class). At startup
// every configured key is checked against the loaded provider set (hash key
// or legacy Code); unknown keys log a warn so the mistake surfaces in boot
// logs instead of silently doing nothing in production.
func warnOrphanProviderTimeoutOverrides(ttfb, idle map[string]int, providers map[string]configsync.ProviderInfo) {
	known := make(map[string]struct{}, len(providers)*2)
	for id, p := range providers {
		known[id] = struct{}{}
		if p.Code != "" {
			known[p.Code] = struct{}{}
		}
	}
	check := func(kind string, overrides map[string]int) {
		for key, value := range overrides {
			if value <= 0 {
				slog.Warn("provider timeout override has non-positive value and will be ignored",
					"kind", kind, "provider_id", key, "timeout_ms", value)
				continue
			}
			if _, ok := known[key]; !ok {
				slog.Warn("provider timeout override key matches no loaded provider; override is silently inert",
					"kind", kind, "provider_id", key, "timeout_ms", value,
					"hint", "key must equal the control-plane provider ID used as AttemptPlan.ProviderID")
			}
		}
	}
	check("provider_first_token_timeout_ms", ttfb)
	check("provider_stream_idle_timeout_ms", idle)
}

// runStartupPrewarm dials every loaded provider's host through the shared
// HTTPTransport so the per-bucket HTTP/2 idle pool is populated before real
// traffic arrives. Disabled providers are skipped. Per-target failures are
// expected (e.g. firewall, key not yet pushed) and only logged at warn —
// they must never block startup.
func runStartupPrewarm(transport *upstream.HTTPTransport, providers map[string]configsync.ProviderInfo) {
	if transport == nil || len(providers) == 0 {
		return
	}
	targets := make([]upstream.PrewarmTarget, 0, len(providers))
	for id, p := range providers {
		if p.Status == "disabled" || p.BaseURL == "" {
			continue
		}
		key := p.Code
		if key == "" {
			key = id
		}
		targets = append(targets, upstream.PrewarmTarget{ProviderID: key, BaseURL: p.BaseURL})
	}
	if len(targets) == 0 {
		return
	}

	pw := upstream.NewPrewarmer(transport, 2*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := pw.Warm(ctx, targets)
	if res.Failed > 0 {
		failedKeys := make([]string, 0, len(res.Errors))
		for k := range res.Errors {
			failedKeys = append(failedKeys, k)
		}
		slog.Warn("connection prewarm partial failure",
			"ok", res.OK, "failed", res.Failed, "total", res.Total,
			"failed_buckets", failedKeys, "elapsed_ms", res.Elapsed.Milliseconds())
		return
	}
	slog.Info("connection prewarm done",
		"ok", res.OK, "total", res.Total, "elapsed_ms", res.Elapsed.Milliseconds())
}
