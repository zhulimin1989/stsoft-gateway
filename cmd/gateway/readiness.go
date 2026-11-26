package main

import (
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
)

// markReadyIfHealthy opens the readiness gate IFF the loaded runtime
// snapshot is non-trivial enough to serve traffic. Definition of
// "non-trivial":
//
//   - len(catalog.Models) > 0 — at least one model definition,
//     otherwise every /v1/chat/completions returns MODEL_NOT_FOUND.
//   - len(keyPool.Keys) > 0 — at least one upstream pool key,
//     otherwise no upstream call can succeed.
//
// If either is empty the gate stays closed; the startup watchdog will
// kill the pod after the configured budget so k8s reschedules.
//
// Spec: docs/2026-05-14-gateway-event-reliability-and-dr-design.md §4
func markReadyIfHealthy(catalog *model.ModelCatalog, keyPool *model.KeyPool) {
	if catalog == nil || catalog.ModelCount() == 0 {
		// Only log "stays CLOSED" once. After first successful open the
		// hot-reload path keeps calling this; emitting a warn on every
		// reload that happens to clear catalog briefly would spam logs.
		if !ingress.IsReady() {
			slog.Warn("readiness gate stays CLOSED: catalog empty",
				"catalog_models", 0)
		}
		return
	}
	if keyPool == nil || keyPool.ProviderCount() == 0 {
		if !ingress.IsReady() {
			slog.Warn("readiness gate stays CLOSED: keypool empty",
				"keypool_keys", 0)
		}
		return
	}
	wasReady := ingress.ReadinessGate.Load()
	ingress.MarkReady()
	if !wasReady {
		// First time crossing the threshold — log it. Subsequent calls
		// are idempotent no-ops on the gate itself, so don't log again.
		slog.Info("readiness gate OPEN",
			"catalog_models", catalog.ModelCount(),
			"keypool_keys", keyPool.ProviderCount())
	}
}

// startupWatchdog periodically warns when the readiness gate stays
// closed past a budget. The gate stays closed when ModelCatalog or
// KeyPool is empty — typical first-deploy state: Redis is reachable but
// control-server hasn't seeded data yet.
//
// The watchdog only emits warns — never fatal. Two reasons:
//
//  1. K8s readiness probe already keeps traffic away from a not-ready
//     pod; auto-killing on empty config used to mask first-deploy
//     chicken-and-egg (Redis truly empty → gateway suicides →
//     control-server still hasn't pushed → loop). Operators see the
//     periodic warn and investigate.
//  2. Real misconfiguration failures (KMS decrypt, Redis unreachable,
//     etc.) now fail fast at mustLoadRuntimeConfig (strict path) —
//     by the time we reach startupWatchdog the gateway is up; "still
//     not ready" can only mean empty seeded config, which is a control
//     plane / operator issue, not a gateway-self-heal problem.
//
// Tunable:
//
//   - GATEWAY_STARTUP_TIMEOUT_SEC (default 60s): first warn delay.
//     Subsequent warns repeat at the same interval.
func startupWatchdog() {
	timeoutSec := 60
	if v := os.Getenv("GATEWAY_STARTUP_TIMEOUT_SEC"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			timeoutSec = n
		}
	}
	budget := time.Duration(timeoutSec) * time.Second

	ticker := time.NewTicker(budget)
	defer ticker.Stop()

	for range ticker.C {
		if ingress.IsReady() {
			return
		}
		slog.Warn("readiness gate still closed",
			"after", budget.String(),
			"hint", "control plane has not seeded ModelCatalog / KeyPool yet; pod stays not-ready until first config push")
	}
}
