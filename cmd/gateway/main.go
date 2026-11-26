package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	// automaxprocs auto-aligns GOMAXPROCS with the container's cgroup CPU
	// quota at process startup. Without this, Go reads runtime.NumCPU()
	// from the HOST kernel — a container limited to 2 CPUs on a 32-core
	// host runs with GOMAXPROCS=32, fragmenting work across 16x more P
	// slots than there is actual CPU. Under load: heavy scheduler
	// thrashing, GC contention, and trivially-cheap handlers like /health
	// missing their k8s livenessProbe deadline (the "healthy on paper,
	// hung in practice" symptom 2026-05-25 surfaced under perf testing).
	//
	// Side-effect-only import: the package's init() reads /proc/self/cgroup
	// and sets GOMAXPROCS via runtime.GOMAXPROCS. Revert path is "delete
	// this line + go mod tidy" — no other code references it.
	_ "go.uber.org/automaxprocs"

	gwmigrations "github.com/tokenplatform/gateway/db/migrations"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dbinit"
	"github.com/tokenplatform/gateway/internal/debugsurface"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/outbox"
)

func main() {
	if handled, err := writeProducerBuildSHA(os.Args[1:], os.Stdout); handled {
		if err != nil {
			fmt.Fprintf(os.Stderr, "gateway build identity: %v\n", err)
			os.Exit(2)
		}
		return
	}

	logHandles := setupLogger()
	// Defer first so it runs last — other defers' goodbye logs flush
	// through zap → diode → stdout before the pipeline tears down.
	defer logHandles.Close()

	// Disable core dumps on Linux so a SIGSEGV / panic doesn't dump
	// plaintext upstream API keys to disk. No-op on Darwin / Windows.
	disableCoreDump()

	cfg := mustLoadConfig()
	applyConfigLogLevel(cfg, logHandles)
	if err := validateEventReliability(cfg); err != nil {
		fatal("invalid event reliability configuration: %v", err)
	}
	if err := validateProducerBuild(cfg); err != nil {
		fatal("invalid producer build identity: %v", err)
	}

	redis := mustConnectRedis(cfg)
	defer redis.Close()

	// One-shot "reset to clean slate" — clears every gw:* key (truth
	// AND runtime state) before runtime config load. Gated behind env
	// so prod restarts don't accidentally wipe live data. Typical use:
	// initial deployment / staging reset; after first successful start
	// remove the env from the task definition.
	//
	// Fail-fast on any failure: the operator set this env intentionally;
	// if we can't honor it (wrong redis client type, Redis times out,
	// SCAN/UNLINK errors), the gateway must NOT start up "looking
	// healthy" — that would lead the operator to think cleanup happened
	// when it didn't. Better to fatal so the deploy fails visibly.
	if os.Getenv("GATEWAY_FLUSH_ON_START") == "true" {
		gc, ok := redis.(*infra.GoRedisClient)
		if !ok {
			fatal("GATEWAY_FLUSH_ON_START set but redis client is %T, not *GoRedisClient — cannot honour flush", redis)
		}
		// Bounded budget: a pathological keyset shouldn't pin the
		// gateway in a startup-time SCAN loop. 60s covers ~10M keys
		// at typical SCAN throughput on Redis.
		flushCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		n, err := gc.UnlinkAllWithPrefix(flushCtx, "gw:", 512)
		cancel()
		if err != nil {
			fatal("flush on start failed: %v (partial_removed=%d prefix=gw:)", err, n)
		}
		slog.Info("flush on start complete", "prefix", "gw:", "removed", n)
	}

	// PR-22AS migration: clean legacy gw:health:states:* hash keys.
	// The new schema is per-key SET at gw:health:state:{scope}:{key} (singular
	// "state", no 's'), so the old plural-form hash keys are dead data after
	// this PR. Best-effort: failure does not block startup since the old
	// hash, even if it lingers, is never read by the new syncHealthSnapshot
	// (different key prefix). Logged so operators can verify cleanup.
	if gc, ok := redis.(*infra.GoRedisClient); ok {
		migCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		n, err := gc.UnlinkAllWithPrefix(migCtx, "gw:health:states:", 256)
		cancel()
		if err != nil {
			slog.Warn("PR-22AS migration: cleanup of legacy gw:health:states:* failed",
				"error", err, "partial_removed", n)
		} else if n > 0 {
			slog.Info("PR-22AS migration: cleaned legacy health mirror hash",
				"prefix", "gw:health:states:", "removed", n)
		}

		// PR-22AU+AW+AY migration: the accountModel ("am") CB layer was
		// retired. Old per-key SET keys at gw:health:state:am:* never get
		// rewritten by the new build — without UNLINK they sit until TTL
		// expiry (which can be up to ~64 minutes at the old layer's
		// MirrorTTLBase * MaxMultiplier). Cheaper to clean them at boot.
		migCtx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
		n, err = gc.UnlinkAllWithPrefix(migCtx, "gw:health:state:am:", 256)
		cancel()
		if err != nil {
			slog.Warn("PR-22AU migration: cleanup of legacy gw:health:state:am:* failed",
				"error", err, "partial_removed", n)
		} else if n > 0 {
			slog.Info("PR-22AU migration: cleaned legacy accountModel mirror keys",
				"prefix", "gw:health:state:am:", "removed", n)
		}
	}

	shadow, err := buildShadowState(cfg, redis)
	if err != nil {
		fatal("latency shadow init: %v", err)
	}
	// Stamp region into emitted RequestEvents. Set BEFORE any request can
	// be handled so all events carry the value (cf. observe/region.go for
	// the no-sync rationale).
	observe.SetProcessRegion(shadow.region)
	_ = shadow // T30: workers built; T31 wires the recorder and starts them.

	gwConfig, loader, catalog, keyPool, env, providerRegistry, cacheAuditor, dedicatedDecryptor := mustLoadRuntimeConfig(cfg, redis)

	// Process-lifetime context for the global cache auditor. Cancelled
	// on shutdown so the audit goroutine returns cleanly. Defer is safe
	// here — main blocks in runServers → httpSrv.ListenAndServe() and
	// only returns after graceful shutdown completes, by which point the
	// auditor goroutine has done its work.
	cacheAuditCtx, cacheAuditCancel := context.WithCancel(context.Background())
	defer cacheAuditCancel()
	go cacheAuditor.Start(cacheAuditCtx)

	// Start the KMS retry loop. If a key fails to decrypt during config
	// load it stays in loader.KMSRetry; this goroutine retries each
	// queued entry every 30s. When KMS recovers, the key gets unblocked
	// without waiting for a Pub/Sub config reload.
	if loader.KMSRetry != nil {
		kmsRetryCtx, kmsRetryCancel := context.WithCancel(context.Background())
		defer kmsRetryCancel()
		// On recovery, kick the config_subscriber path to merge the key.
		// Currently no per-key partial-reload hook exists; the recovered
		// key surfaces on the next full reload (Pub/Sub event) — the
		// metric tells SRE it happened.
		loader.KMSRetry.OnRecover = func(e configsync.KMSRetryEntry) {
			// Hook reserved for runtime-side partial reload (future).
			// For now slog.Info inside the tracker carries the news.
		}
		go loader.KMSRetry.Run(kmsRetryCtx, 0)
	}

	// L2 outbox bootstrap. Empty DSN keeps the gateway in L1-only mode
	// (dev/test); a populated DSN triggers CREATE DATABASE + schema
	// migration before any outbox write can happen. Both steps are
	// idempotent against an already-current cluster.
	if dsn := cfg.Postgres.DSN; dsn != "" {
		bootCtx := context.Background()
		slog.Info("postgres ensure database")
		if err := dbinit.EnsureDatabase(bootCtx, dsn); err != nil {
			fatal("ensure database: %v", err)
		}
		slog.Info("postgres apply migrations")
		if err := dbinit.Migrate(bootCtx, dsn, gwmigrations.FS); err != nil {
			fatal("apply migrations: %v", err)
		}
		slog.Info("postgres migrations applied")
	}

	pgClient, outboxWriter := connectOutbox(context.Background(), cfg)
	if pgClient != nil {
		defer pgClient.Close()
	}
	if billingReliabilityRequired(cfg) {
		probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := outbox.ProbeWritable(probeCtx, pgClient)
		cancel()
		if err != nil {
			fatal("postgres outbox write probe failed: %v", err)
		}
	}

	emitter, kafkaEmitter := mustBuildEmitter(cfg, redis, outboxWriter)
	defer emitter.Close()
	if billingReliabilityRequired(cfg) {
		ingress.ConfigureBillingOutlet(true, true)
		kafkaEmitter.SetUsageDurabilityObserver(func(healthy bool) {
			if healthy {
				ingress.MarkBillingOutletAvailable()
				return
			}
			ingress.MarkBillingOutletUnavailable()
			slog.Error("billing outlet unavailable: Kafka write and PostgreSQL outbox insert both failed; rejecting new business requests")
		})
		recoveryCtx, recoveryCancel := context.WithCancel(context.Background())
		defer recoveryCancel()
		go recoverBillingOutlet(recoveryCtx, pgClient, 5*time.Second)
	} else {
		ingress.ConfigureBillingOutlet(false, true)
	}

	// PR-22AD: wire the ErrorEvent emitter into the config loader so
	// KMS decrypt failures emit a structured event for control-server /
	// alert pipelines. Done AFTER emitter exists; the startup-strict
	// path that failed before this point uses a nil-safe EmitDecryptFailure
	// helper that no-ops cleanly.
	loader.SetErrorEmitter(emitter)

	// Optional debug UI event recorder. No-op unless GATEWAY_DEBUG_UI=true.
	debugsurface.InstallEmitRecorderFromEnv()

	// All infra dependencies (redis + postgres + kafka) are reachable;
	// app-layer assembly (auth chain / dispatcher / HTTP) starts next.
	slog.Info("infrastructure ready",
		"redis", true,
		"postgres", pgClient != nil,
		"kafka", kafkaEmitter != nil,
	)

	authChain, as := buildAuthChain(cfg, gwConfig, catalog, redis, emitter)
	dispatcher, ds := buildDispatcher(cfg, gwConfig, redis, loader, catalog, keyPool, emitter, as, shadow, dedicatedDecryptor)
	// ADR-0017: one codec instance serves both video job lanes — the ingress
	// pinned poll route (verify) and the dispatcher/responder create-response
	// id wrapping (mint). nil (unconfigured) fail-closes both lanes.
	videoJobCodec := buildVideoJobIDCodec()
	dispatcher.SetVideoJobCodec(videoJobCodec)
	ingressSrv, httpSrv := buildHTTPServer(cfg, gwConfig, catalog, dispatcher, authChain, as, ds, emitter, providerRegistry, keyPool, redis, videoJobCodec)

	// Single-port deployment: all admin/debug/metrics/pprof routes mount
	// on the same business HTTP mux. No separate admin listener — one
	// ALB target group is enough.
	//
	// Surface on business port now includes:
	//   /v1/*  /health  /live  /ready                (business + probes)
	//   /metrics                                     (Prometheus scrape)
	//   /debug/pprof/*                               (Go pprof)
	//   /control/v1/kill_switches[/...]              (SRE kill switch)
	//   /control/routing/shadow                      (control-server pull)
	//   /admindebug/*                                (debug UI + JSON API,
	//                                                 gated by GATEWAY_DEBUG_UI)
	//
	// LB caveat: /metrics + /debug/pprof have no built-in auth. Operators
	// MUST keep these paths off the public LB via path rules / WAF /
	// IP allowlists. /control/* and /admindebug/* carry their own Bearer
	// auth via GATEWAY_ADMIN_SECRET.
	registerAdminRoutes(ingressSrv.Mux(), cfg, env, redis, loader, ds.profiles, as, ds, shadow)

	// Outbox retry worker. Only wired when the full L2 chain is healthy
	// (PG client + Kafka emitter both present). The kill-switch hook
	// reads ds.killSwitches lock-free so flipping outbox/pause via the
	// admin endpoint skips the next sweep without restarting the worker.
	var outboxWorker *outbox.Worker
	if pgClient != nil && kafkaEmitter != nil {
		replayer := observe.NewKafkaReplayer(kafkaEmitter)
		killSwitches := ds.killSwitches
		outboxWorker = outbox.NewWorker(pgClient, replayer, outbox.WorkerConfig{
			Paused: func() bool {
				if killSwitches == nil {
					return false
				}
				return killSwitches.IsEnabled("outbox/pause")
			},
		})
	}

	rt := startRuntimeServices(cfg, gwConfig, redis, loader, catalog, keyPool, providerRegistry, env, as, ds, ingressSrv, shadow, outboxWorker, kafkaEmitter)

	// Open the readiness gate now that everything is wired and config is
	// loaded (catalog + keypool non-empty checked inside markReadyIfHealthy).
	// New pods will not enter LB rotation until this point — see
	// internal/ingress/metrics.go ReadinessGate doc for rationale.
	markReadyIfHealthy(catalog, keyPool)

	// Startup watchdog: if the readiness gate hasn't opened within the budget,
	// the pod is likely waiting on empty config that never seeds. It WARNS
	// periodically — it does NOT self-terminate: the readiness gate already
	// keeps the pod out of LB rotation, and the usual cause is a control-plane
	// / operator seeding issue a restart cannot fix. See startupWatchdog doc
	// in readiness.go.
	go startupWatchdog()

	_ = ingress.IsReady // keep ingress import alive even if other refs change later

	runServers(httpSrv, rt)
}
