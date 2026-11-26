package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	nethttppprof "net/http/pprof"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/debugsurface"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/jobid"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/refunddrain"
	"github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/runtime"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// registerAdminRoutes attaches every "internal" handler that historically
// lived on the separate admin port (metrics / pprof / kill_switches /
// routing shadow / test resets / admindebug) onto the supplied mux.
//
// Port-merge mode: callers pass the business port's mux so a single LB
// target group serves both business and admin paths. The trade-off —
// /metrics + /debug/pprof historically have no auth and now sit behind
// the public LB by default. Operators MUST configure LB path rules to
// keep these paths off the public listener, or add an IP allowlist on
// the LB, or run the gateway on a private subnet that the public LB
// can't reach.
func registerAdminRoutes(mux *http.ServeMux, cfg *infra.Config, env string, redis infra.RedisClient, loader *configsync.ConfigLoader, profiles *providerprofile.Registry, as authState, ds dispatchState, shadow shadowState) {
	// /metrics + /debug/pprof gated behind LoopbackOnly so the merged business
	// port doesn't leak Prometheus stats or pprof heap dumps (which can carry
	// in-flight raw keys). Behind a trusted reverse proxy set
	// GATEWAY_LOOPBACK_TRUST_FORWARDED=true to honor X-Forwarded-For.
	mux.Handle("/metrics", ingress.LoopbackOnly(promhttp.Handler()))

	// Kill-switch admin endpoints (A10). Auth via GATEWAY_ADMIN_SECRET
	// Bearer token. GET snapshot / POST per-switch flip; see
	// internal/runtime/kill_switch.go for the registered switch list.
	if ds.killSwitches != nil {
		ksHandler := newAdminKillSwitchHandler(ds.killSwitches)
		mux.Handle("/control/v1/kill_switches", ksHandler)
		mux.Handle("/control/v1/kill_switches/", ksHandler)
	}
	// pprof all gated through LoopbackOnly (same rationale as /metrics).
	mux.Handle("/debug/pprof/", ingress.LoopbackOnly(http.HandlerFunc(nethttppprof.Index)))
	mux.Handle("/debug/pprof/cmdline", ingress.LoopbackOnly(http.HandlerFunc(nethttppprof.Cmdline)))
	mux.Handle("/debug/pprof/profile", ingress.LoopbackOnly(http.HandlerFunc(nethttppprof.Profile)))
	mux.Handle("/debug/pprof/symbol", ingress.LoopbackOnly(http.HandlerFunc(nethttppprof.Symbol)))
	mux.Handle("/debug/pprof/trace", ingress.LoopbackOnly(http.HandlerFunc(nethttppprof.Trace)))
	// T31: latency shadow snapshot for control-server live view. Disabled
	// when GATEWAY_ADMIN_SECRET is unset (handler returns 503) so a missing
	// shared secret is visible instead of silently exposing data.
	adminSecret := os.Getenv("GATEWAY_ADMIN_SECRET")
	mux.Handle("/control/routing/shadow", routing.NewAdminShadowHandler(shadow.shadow, adminSecret, shadow.region))
	if adminSecret == "" {
		slog.Info("control routing shadow endpoint not exposed", "reason", "GATEWAY_ADMIN_SECRET not set")
	} else {
		slog.Info("control routing shadow endpoint exposed", "path", "/control/routing/shadow", "region", shadow.region)
	}
	if env == "ci" || cfg.Testing.Mock.Enabled {
		mux.HandleFunc("POST /test/reset-runtime", func(w http.ResponseWriter, r *http.Request) {
			ds.keyPoolState.Reset()
			if ds.scopedCB != nil {
				ds.scopedCB.Reset()
			}
			as.keyMetaStore.FlushLRU()
			w.WriteHeader(http.StatusNoContent)
		})
		mux.HandleFunc("POST /control/cb/reset", func(w http.ResponseWriter, r *http.Request) {
			if ds.scopedCB == nil {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			ds.scopedCB.Reset()
			w.WriteHeader(http.StatusNoContent)
		})
	}

	// Optional debug UI module. debugsurface is the only cmd/gateway edge to
	// /admindebug/* so the underlying module can be deleted later with a
	// one-package no-op replacement.
	debugsurface.RegisterRoutes(mux, buildDebugSurfaceDeps(redis, loader, profiles, adminSecret, ds.scopedCB, ds.configPublisher, as.keyMetaStore))
}

// buildDebugSurfaceDeps builds the optional debug dependency bag without
// leaking admindebug types into cmd/gateway.
func buildDebugSurfaceDeps(redis infra.RedisClient, loader *configsync.ConfigLoader, profiles *providerprofile.Registry, adminSecret string, scopedCB *runtime.ScopedCB, publisher *configsync.ConfigPublisher, keyMetaStore debugsurface.KeyMetaStoreSnapshot) *debugsurface.Deps {
	return &debugsurface.Deps{
		Redis:          redis,
		Loader:         loader,
		Profiles:       profiles,
		AdminToken:     adminSecret,
		AllowWrites:    debugsurface.AllowWritesEnabled(),
		PublisherPGDSN: os.Getenv("GATEWAY_DEBUG_PUBLISHER_PG_DSN"),
		PublisherURL:   os.Getenv("GATEWAY_DEBUG_PUBLISHER_URL"),
		PublisherToken: os.Getenv("GATEWAY_DEBUG_PUBLISHER_TOKEN"),
		ScopedCB:       scopedCB,
		Publisher:      publisher,
		NodeID:         resolveNodeID(),
		Region:         resolveRegion(),
		KeyMetaStore:   keyMetaStore,
	}
}

func buildHTTPServer(
	cfg *infra.Config,
	gwConfig *configsync.GatewayConfig,
	catalog *model.ModelCatalog,
	d *dispatch.Dispatcher,
	chain *auth.Chain,
	as authState,
	ds dispatchState,
	emitter observe.EventEmitter,
	providerResolver ingress.ProviderResolver,
	keyPool *model.KeyPool,
	redis infra.RedisClient,
	videoJobCodec *jobid.Codec,
) (*ingress.Server, *http.Server) {
	ingress.SetTrustedProxies(cfg.Server.TrustedProxies)

	defaultTimeout := gwConfig.Platform.DefaultTimeout
	if defaultTimeout <= 0 {
		defaultTimeout = 60000
	}
	streamTimeout := gwConfig.Platform.StreamTimeout
	if streamTimeout <= 0 {
		streamTimeout = 1800000
	}
	// 冷启动必须取到解析后的 max_client_timeout_ms：否则会先以 ingress 内置的
	// 600000 接流量（大于 nginx 的 300s ⇒ 客户端传 600000 时 nginx 先 504、
	// 网关连终态事件都来不及发）。流式总寿命走 StreamTimeout，不受此上限截断。
	maxClientTimeout := gwConfig.Platform.MaxClientTimeout
	if maxClientTimeout <= 0 {
		maxClientTimeout = configsync.HardcodedMaxClientTimeoutMs
	}
	srv := ingress.NewServer(cfg, d, chain, ingress.ServerOptions{
		Catalog:                    catalog,
		DefaultTimeoutMs:           defaultTimeout,
		StreamTimeoutMs:            streamTimeout,
		MaxClientTimeoutMs:         maxClientTimeout,
		AbuseDetector:              as.abuseDetector,
		Metrics:                    ds.metricsRecorder,
		Emitter:                    emitter,
		RawBodyCaptureEnabled:      cfg.Events.EffectiveRawBodyCaptureEnabled(),
		DedicatedCredentialCache:   ds.dedicatedCreds,
		ProviderResolver:           providerResolver,
		ProductRouteIndex:          gwConfig.ProductRouteIndex,
		ProductRouteEnforceEnabled: ds.productRouteGate,
		// G7 Phase B cold-start lane: seed the gate→product assertion index
		// from the startup-loaded platform config so the first requests see
		// assertions without waiting for a platform_update. Hot updates go
		// through PlatformApplier (wire_runtime.go). Absent field ⇒ nil ⇒
		// every gate unasserted (pre-G7 behavior).
		IngressAssertions: configsync.CompileIngressAssertions(gwConfig.Platform.IngressProductAssertions),
		// ADR-0017 video job pinned poll channel.
		VideoJobCodec:       videoJobCodec,
		VideoJobRedis:       redis,
		KeyPool:             keyPool,
		VideoUsageExtractor: response.ExtractArkVideoTaskUsage,
		RefundDrainGate:     refunddrain.New(redis),
	})

	idleTimeout := 120 * time.Second
	if cfg.Server.IdleTimeoutMs > 0 {
		idleTimeout = time.Duration(cfg.Server.IdleTimeoutMs) * time.Millisecond
	}
	maxHeaderBytes := 65536
	if cfg.Server.MaxHeaderBytes > 0 {
		maxHeaderBytes = cfg.Server.MaxHeaderBytes
	}
	// Slowloris defense: cap the per-connection header-read window. Without
	// this, a hostile client can keep a socket alive forever by sending
	// header bytes slowly — net/http's ReadTimeout covers the WHOLE request
	// including body, so legitimate slow uploads can't share the same cap.
	// Default 10s is well above any legitimate header roundtrip. GW-7.
	readHeaderTimeout := 10 * time.Second
	if cfg.Server.ReadHeaderTimeoutMs > 0 {
		readHeaderTimeout = time.Duration(cfg.Server.ReadHeaderTimeoutMs) * time.Millisecond
	}
	return srv, &http.Server{
		Addr:              cfg.Addr(),
		Handler:           srv.Handler(),
		ReadTimeout:       time.Duration(cfg.Server.ReadTimeoutMs) * time.Millisecond,
		ReadHeaderTimeout: readHeaderTimeout,
		WriteTimeout:      time.Duration(cfg.Server.WriteTimeoutMs) * time.Millisecond,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}

// runServers blocks on httpSrv.ListenAndServe(). The legacy separate
// admin server is gone — all routes share the business listener now.
func runServers(httpSrv *http.Server, rt runtimeState) {
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		sig := <-sigCh
		slog.Info("shutdown signal received", "signal", sig)
		gracefulShutdown(productionShutdownDeps(httpSrv, rt))
	}()

	fmt.Printf("gateway listening on %s\n", httpSrv.Addr)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fatal("server error: %v", err)
	}
}

// shutdownDeps captures every external interaction the graceful-shutdown
// sequence has, behind interfaces so the order can be unit-tested without
// spinning up a real HTTP server / dispatcher / worker manager. Each field
// MUST be set in production wiring (see productionShutdownDeps).
type shutdownDeps struct {
	markDraining       func()
	sseActiveCount     func() int64
	sseDrainTimeout    time.Duration
	sseDrainPoll       time.Duration
	waitUsageDrain     func(ctx context.Context) // short-tail usage drains; no-op when nil
	httpShutdown       func(ctx context.Context) error
	httpShutdownBudget time.Duration
	waitFinalize       func(ctx context.Context) // no-op when dispatcher is nil
	finalizeBudget     time.Duration
	cancelRuntime      func()
	stopWorkers        func() // joins WorkerManager; no-op when nil
}

func productionShutdownDeps(httpSrv *http.Server, rt runtimeState) shutdownDeps {
	return shutdownDeps{
		markDraining:       ingress.MarkDraining,
		sseActiveCount:     ingress.ConnectionMetrics.SSEActiveCount,
		sseDrainTimeout:    60 * time.Second,
		sseDrainPoll:       500 * time.Millisecond,
		waitUsageDrain:     upstream.WaitStreamUsageDrains,
		httpShutdown:       httpSrv.Shutdown,
		httpShutdownBudget: 30 * time.Second,
		waitFinalize: func(ctx context.Context) {
			if rt.dispatcher != nil {
				rt.dispatcher.WaitFinalize(ctx)
			}
		},
		finalizeBudget: 20 * time.Second,
		cancelRuntime:  rt.cancel,
		stopWorkers: func() {
			if rt.workerMgr != nil {
				rt.workerMgr.Stop(30*time.Second, 10*time.Second)
			}
		},
	}
}

// gracefulShutdown runs the SIGTERM-triggered shutdown sequence. Order
// MUST be:
//
//  1. markDraining           — refuse new business requests via the
//     readiness gate; the ingress middleware
//     returns 503 for non-probe paths.
//  2. SSE drain wait         — let in-flight SSE streams finish; bounded
//     by sseDrainTimeout.
//  3. httpSrv.Shutdown       — drain in-flight non-SSE handlers. Each
//     handler's defer chain calls
//     dispatch.postProcess → Dispatcher.Finalize
//     which spawns the async settle goroutine
//     BEFORE the handler returns. So when
//     Shutdown returns, every settle has been
//     spawned and asyncWG counts them all.
//  4. WaitFinalize           — drains the spawned settle goroutines.
//     Reordering steps 3 and 4 leaves a race
//     window where handlers finishing during
//     step 3 spawn settles after step 4 already
//     returned (2026-05-24 audit [E][2] + Batch 1
//     review).
//  5. cancelRuntime          — signals background workers via shared ctx.
//  6. stopWorkers            — joins background workers in priority order;
//     runs LAST so workers tearing down
//     Redis-backed structures (lease janitor,
//     finalize_pending_ledger janitor) don't
//     pull state out from under in-flight
//     settles that were drained in step 4.
//
// Tests in cmd/gateway/shutdown_test.go assert this exact order via a
// recording shutdownDeps. Any reorder regresses the wire-layer race
// window the audit identified.
func gracefulShutdown(deps shutdownDeps) {
	deps.markDraining()
	slog.Info("readiness gate closed, waiting for SSE drain")

	drainDeadline := time.Now().Add(deps.sseDrainTimeout)
	for time.Now().Before(drainDeadline) {
		active := deps.sseActiveCount()
		if active == 0 {
			break
		}
		slog.Info("SSE drain in progress", "sse_active", active)
		time.Sleep(deps.sseDrainPoll)
	}
	slog.Info("SSE drain complete", "remaining_sse", deps.sseActiveCount())

	if deps.waitUsageDrain != nil {
		usageDrainCtx, usageDrainCancel := context.WithTimeout(context.Background(), 15*time.Second)
		deps.waitUsageDrain(usageDrainCtx)
		usageDrainCancel()
		slog.Info("stream usage drain wait complete")
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), deps.httpShutdownBudget)
	if err := deps.httpShutdown(shutdownCtx); err != nil {
		slog.Warn("http server shutdown error", "error", err)
	}
	shutdownCancel()
	slog.Info("http server stopped")

	if deps.waitFinalize != nil {
		finalizeCtx, finalizeCancel := context.WithTimeout(context.Background(), deps.finalizeBudget)
		deps.waitFinalize(finalizeCtx)
		finalizeCancel()
		slog.Info("async finalize drain complete")
	}

	if deps.cancelRuntime != nil {
		deps.cancelRuntime()
	}
	if deps.stopWorkers != nil {
		deps.stopWorkers()
	}
}
