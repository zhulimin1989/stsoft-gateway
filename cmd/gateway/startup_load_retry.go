package main

import (
	"context"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/tokenplatform/gateway/internal/configsync"
)

// startupLoadRetryInterval is the wait between cold-start LoadAll attempts.
const startupLoadRetryInterval = 3 * time.Second

// startupLoadBudget is the total time the cold-start config load may spend
// retrying before giving up. Tunable via GATEWAY_STARTUP_LOAD_RETRY_SEC
// (default 60s; 0 disables retry → single attempt).
//
// Design ref: docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md
// §13 Phase 3 "Startup Redis 不可用容错" (LoadAll 同步重试 ~60s).
func startupLoadBudget() time.Duration {
	budget := 60 * time.Second
	if v := os.Getenv("GATEWAY_STARTUP_LOAD_RETRY_SEC"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			budget = time.Duration(n) * time.Second
		}
	}
	return budget
}

// loadAllWithStartupRetry runs the production cold-start full config load
// with the configured retry budget. Redis *connectivity* failures already
// fataled earlier (mustConnectRedis); this covers transient read errors /
// partial data while Redis settles right after boot, so a brief blip
// self-heals instead of crash-looping.
func loadAllWithStartupRetry(loader *configsync.ConfigLoader) (*configsync.GatewayConfig, error) {
	return retryStartupLoad(
		func() (*configsync.GatewayConfig, error) { return loader.LoadAll(context.Background()) },
		startupLoadBudget(),
		startupLoadRetryInterval,
		time.Now,
		time.Sleep,
	)
}

// retryStartupLoad is the testable core: it calls load() until it succeeds
// or the budget elapses, sleeping `interval` between attempts. now/sleep
// are injected so tests don't depend on the wall clock. On budget
// exhaustion it returns the last error (the caller decides terminal
// behavior — currently fatal).
func retryStartupLoad(
	load func() (*configsync.GatewayConfig, error),
	budget, interval time.Duration,
	now func() time.Time,
	sleep func(time.Duration),
) (*configsync.GatewayConfig, error) {
	deadline := now().Add(budget)
	attempt := 0
	for {
		attempt++
		cfg, err := load()
		if err == nil {
			if attempt > 1 {
				slog.Info("startup config load succeeded after retry",
					"attempt", attempt)
			}
			return cfg, nil
		}
		// Out of budget (or retry disabled) → surface the last error.
		if !now().Before(deadline) {
			return nil, err
		}
		slog.Warn("startup config load failed; retrying within budget",
			"attempt", attempt,
			"retry_in", interval.String(),
			"error", err)
		sleep(interval)
	}
}
