package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/tokenplatform/gateway/internal/configsync"
	dispatchpkg "github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/outbox"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/runtime"
	"github.com/tokenplatform/gateway/internal/testingcfg"
)

type runtimeState struct {
	subscriber          *runtime.ConfigSubscriber
	admissionSubscriber *runtime.AdmissionSubscriber
	modelProber         *runtime.ModelProber // nil when ScopedCB or transport is not wired
	leaseJanitor        *runtime.LeaseJanitor
	finalizeJanitor     *dispatchpkg.FinalizePendingLedgerJanitor
	cancel              context.CancelFunc

	// workerMgr orchestrates ordered shutdown of all background workers.
	// New background workers (e.g. the planned PG calibration worker)
	// register here rather than adding bespoke fields above and matching
	// defer blocks in wire_server.go.
	workerMgr *runtime.WorkerManager

	// dispatcher is held so the SIGTERM path can call WaitFinalize before
	// httpSrv.Shutdown — flushes in-flight async settle goroutines so
	// quota / concurrency releases land in Redis instead of getting cut
	// off at process exit. 2026-05-24 audit [E][2].
	dispatcher *dispatchpkg.Dispatcher
}

func startRuntimeServices(
	cfg *infra.Config,
	gwConfig *configsync.GatewayConfig,
	redis infra.RedisClient,
	loader *configsync.ConfigLoader,
	catalog *model.ModelCatalog,
	keyPool *model.KeyPool,
	providerRegistry *configsync.ProviderRegistry,
	env string,
	as authState,
	ds dispatchState,
	ingressServer *ingress.Server,
	shadow shadowState,
	outboxWorker *outbox.Worker,
	kafkaEmitter *observe.KafkaEmitter,
) runtimeState {
	subCtx, subCancel := context.WithCancel(context.Background())

	subscriber := runtime.NewConfigSubscriber(
		redis, loader, gwConfig, catalog, keyPool, as.keyMetaStore, as.ipBlocklist,
	)
	// Swap in the production-wired ProviderRegistry (Redis miss-fallback
	// + auditor registration done in wire_infra). After this point,
	// ConfigSubscriber.Get routes through the registry, so the hot
	// provider lookup path observes the cache-fallback-audit triad.
	if providerRegistry != nil {
		subscriber.SetProviderRegistry(providerRegistry)
	}
	// PR-22AN.4: planner uses ConfigSubscriber as its ProviderSnapshot
	// source so binding resolution at plan time reads from the latest
	// committed providers map (rebuilt on every provider_update event).
	if ds.planner != nil {
		ds.planner.SetProviderSnapshot(subscriber)
	}
	subscriber.SetPostLoadHook(func(next *configsync.GatewayConfig) error {
		if err := testingcfg.ApplyMockOverrides(cfg, next, env); err != nil {
			return err
		}
		if ds.planner != nil {
			ds.planner.SetProductRouteIndex(next.ProductRouteIndex)
		}
		if ingressServer != nil {
			ingressServer.SetProductRouteIndex(next.ProductRouteIndex)
		}
		// Rebuild the profile registry from the new providers snapshot so
		// added / removed / api_type-changed providers all reflect on
		// adapter resolution without a gateway restart. Reset() inside
		// validateAndRegisterProviderProfiles drops every stale alias
		// before inserting the new set. Reload uses strict=false: a bad
		// provider push from control-plane must NOT crash the running
		// gateway — bad providers are rejected from the registry while
		// healthy ones keep serving. Per-provider validation results are
		// already logged at WARN inside the function; admindebug will
		// surface them per R.2 follow-up.
		profiles := providerprofile.NewRegistry()
		_, _ = validateAndRegisterProviderProfiles(profiles, next.Providers, false)
		if ds.adapters != nil {
			ds.adapters.SetProviderProfiles(profiles)
		}
		// Also refresh the responder's provider name lookup — debug-mode
		// metadata.provider_name shows the human code (openai/zhipu) and
		// it should track new providers immediately.
		if ds.dispatcher != nil {
			ds.dispatcher.SetProviderCodes(buildProviderCodeMap(next.Providers))
		}
		return nil
	})
	subscriber.SetKeyPoolState(ds.keyPoolState)

	subscriber.SetLimitStore(as.limitStore)
	subscriber.SetScopedCB(ds.scopedCB)
	// Routing override Pub/Sub hook. Fires on {"kind":"override","scope":"..."}
	// messages — the cache HGETALLs the override hash and swaps its snapshot.
	// nil cache (shadow mode != enforce) means no-op; safe to skip wiring.
	if ds.overrideCache != nil {
		subscriber.SetRoutingOverrideHook(ds.overrideCache.Reload)
	}
	var transportUpdater transportTimeoutUpdater
	if updater, ok := ds.transport.(transportTimeoutUpdater); ok {
		transportUpdater = updater
	}
	subscriber.SetPlatformHook(PlatformApplier{
		planner:         ds.planner,
		providerGate:    ds.providerGate,
		dispatcher:      ds.dispatcher,
		transport:       transportUpdater,
		platformLimiter: as.platformLimiter,
		ingressServer:   ingressServer,
		// G7 Phase B: platform_update hot lane feeds the compiled
		// ingress_product_assertions index to the ingress server.
		ingressAssertions: ingressServer,
		preAuthIPLimiter:  as.preAuthIPLimiter,
		preAuthIPWindow:   as.preAuthIPBucket,
		abuseDetector:     as.abuseDetector,
		idempotency:       as.idempotencyChecker,
		kafkaEmitter:      kafkaEmitter,
		authHealth:        ds.authHealth,
	}.Apply)
	subscriber.SetReadinessRecheck(markReadyIfHealthy)
	subscriber.SetRevokedKeysUpdater(as.revokedKeys)
	subscriber.Start(subCtx)
	slog.Info("config subscriber started")

	// Admission freshness is deliberately isolated from ConfigSubscriber:
	// Publisher commits versioned key admission state to Redis, then emits a
	// small invalidation hint on gw:admission:update. The same BalanceGate
	// instance registered in the auth chain is injected here.
	admissionSubscriber := runtime.NewAdmissionSubscriber(redis, as.balanceGate)
	admissionSubscriber.Start(subCtx)
	slog.Info("admission subscriber started", "channel", runtime.ChannelAdmissionUpdate)

	leaseJanitor := runtime.NewLeaseJanitorWithRedis(redis, 0)
	leaseJanitor.Start(subCtx)
	slog.Info("lease janitor started")

	finalizeJanitor := dispatchpkg.NewFinalizePendingLedgerJanitorWithRedis(redis, 0)
	finalizeJanitor.Start(subCtx)
	slog.Info("finalize pending ledger janitor started")

	// ModelProber: actively probes Open key-routes with real minimal requests.
	// Replaces the legacy provider-level HealthChecker.
	var modelProber *runtime.ModelProber
	if ds.scopedCB != nil && ds.transport != nil {
		keyPoolFn := func(providerID, modelHint string) []model.PoolKey {
			return keyPool.GetKeys(providerID, modelHint)
		}
		modelProber = runtime.NewModelProber(
			ds.scopedCB,
			ds.transport,
			keyPoolFn,
			routing.NewDefaultOutboundSpecResolver(subscriber).Resolve,
			redis,
		)
		modelProber.Start(subCtx)
		slog.Info("model prober started")
	}

	// PR-22BA 2026-05-22: auth_health snapshot refresh loop. Pulls the
	// shared Redis hash gw2:key_health:auth_degraded into this instance's
	// in-memory snapshot every CacheRefreshSec so peers' degrade marks
	// land on the planner's skip list within the freshness budget.
	// Default 30s when PlatformConfig.AuthHealth.CacheRefreshSec is zero.
	if ds.authHealth != nil {
		refreshSec := gwConfig.Platform.AuthHealth.CacheRefreshSec
		if refreshSec <= 0 {
			refreshSec = configsync.DefaultAuthHealthCacheRefreshSec
		}
		go ds.authHealth.RunRefreshLoop(subCtx, time.Duration(refreshSec)*time.Second)
		slog.Info("auth_health refresh loop started", "interval_sec", refreshSec)
	}

	// Register every background worker into the WorkerManager. Priority
	// numbers preserve the legacy shutdown order in wire_server.go
	// (subscriber → prober → janitors) so this refactor changes
	// orchestration but not observable behavior.
	mgr := runtime.NewWorkerManager()
	mgr.Register(runtime.NewFuncWorker("config_subscriber", 10, subscriber.Wait))
	mgr.Register(runtime.NewFuncWorker("admission_subscriber", 11, admissionSubscriber.Wait))
	if modelProber != nil {
		mgr.Register(runtime.NewFuncWorker("model_prober", 20, modelProber.Wait))
	}
	mgr.Register(runtime.NewFuncWorker("lease_janitor", 30, leaseJanitor.Stop))
	mgr.Register(runtime.NewFuncWorker("finalize_janitor", 40, finalizeJanitor.Stop))

	if outboxWorker != nil {
		outboxWorker.Start(subCtx)
		mgr.Register(runtime.NewFuncWorker("outbox_worker", 50, outboxWorker.Stop))
		slog.Info("outbox retry worker started")
	}

	// Latency shadow workers — only run when shadow mode != off. Started
	// here so they share the lifecycle ctx and shutdown ordering with the
	// rest of the runtime workers. Stop priorities pull them in before the
	// shared janitors so flushes don't race shutdown of dependent stores.
	if shadow.flusherWorker != nil {
		shadow.flusherWorker.Start(subCtx)
		mgr.Register(shadow.flusherWorker)
		slog.Info("latency flusher started", "interval", shadowFlushInterval.String(), "region", shadow.region)
	}
	if shadow.pullerWorker != nil {
		shadow.pullerWorker.Start(subCtx)
		mgr.Register(shadow.pullerWorker)
		slog.Info("latency puller started", "interval", shadowPullInterval.String(), "region", shadow.region)
	}

	// OverrideCache 30s refresh safety net (catches Pub/Sub miss). Pub/Sub
	// is the primary path; this ticker just guarantees stale ≤ 30s.
	if ds.overrideCache != nil {
		overrideRefresh := routing.NewPeriodicWorker(
			"override_refresh", overrideRefreshStopPriority, overrideRefreshInterval,
			ds.overrideCache.Reload,
		)
		overrideRefresh.Start(subCtx)
		mgr.Register(overrideRefresh)
		slog.Info("override cache refresh ticker started", "interval", overrideRefreshInterval.String())
	}

	return runtimeState{
		subscriber:          subscriber,
		admissionSubscriber: admissionSubscriber,
		modelProber:         modelProber,
		leaseJanitor:        leaseJanitor,
		finalizeJanitor:     finalizeJanitor,
		cancel:              subCancel,
		workerMgr:           mgr,
		dispatcher:          ds.dispatcher,
	}
}
