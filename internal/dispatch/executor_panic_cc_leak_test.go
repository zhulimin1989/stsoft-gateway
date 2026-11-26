package dispatch

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Bug#2 (2026-05-22) — Executor panic path leaks provider concurrency slots.
//
// PR-22Y added a function-level defer recover() in TryPlans
// (executor.go:268-277) that releases the ScopedCB half-open probe
// lease on panic. That covers the probe slot but the same code path
// also holds the per-attempt provider CC slots that were acquired at
// executor.go:505 (provider total) and :530 (per-key fair share). If
// any code between acquire and release (transport.Do / Stream, body
// normalization, metrics, latency recorder, authHealth, scopedCB
// HandleResult) panics, only the probe lease gets cleaned up — the
// provider/provider-key CC counters stay incremented forever.
//
// Under sustained traffic this drips the provider-total counter upward,
// the planner starts skipping plans with "provider_concurrency" reason,
// fallback flips into a runaway, and eventually every request to the
// affected provider gets 429.
//
// Fix: stash the acquired CC keys + holder alongside activeLease so the
// recover() can release them before re-panicking. Use a background-derived
// ctx (releaseAttemptConcurrency already does this internally; the
// fix just needs to call it from the recover branch).

func TestExecutor_PanicMidAttempt_ReleasesProviderCCSlots(t *testing.T) {
	transport := panickingTransport{}
	e := newTestExecutor(transport)
	e.minDeadlineMs = 0

	// Stub limiter so we can observe acquire/release pairs.
	limiter := &stubLeaseConcurrencyLimiter{}
	e.ccLimiter = limiter
	e.SetProviderCCLimits(map[string]int{"openai": 2})
	e.SetProviderCCMinPerKey(1) // forces per-key fair-share acquire on top of provider total

	rc := model.NewRequestContext(60000)
	plan := model.AttemptPlan{
		ProviderID:    "openai",
		KeyID:         "key-alpha",
		LogicalModel:  "gpt-4o",
		UpstreamModel: "gpt-4o",
		BaseURL:       "http://localhost",
	}

	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected the panicking transport to re-panic out of TryPlans")
		}

		// Both keys MUST have been released by the recover().
		// Without the fix: acquired=[provider, provider_key]; released=[].
		if len(limiter.acquired) == 0 {
			t.Fatalf("acquire was never called; test setup broken (provider cc limits / per-key cap)")
		}
		if len(limiter.released) != len(limiter.acquired) {
			t.Errorf("CC slot leak: acquired=%v released=%v (panic recover must release every CC slot it acquired)",
				limiter.acquired, limiter.released)
		}
		// Counter invariant: each acquired key appears exactly the same
		// number of times in released (order doesn't matter for release
		// correctness — Lua DECR is per-key idempotent on the count_key).
		acqCount := map[string]int{}
		for _, k := range limiter.acquired {
			acqCount[k]++
		}
		relCount := map[string]int{}
		for _, k := range limiter.released {
			relCount[k]++
		}
		for k, want := range acqCount {
			if relCount[k] != want {
				t.Errorf("key %q: acquired %d times, released %d times", k, want, relCount[k])
			}
		}
	}()

	e.TryPlans(context.Background(), []model.AttemptPlan{plan}, rc, httptest.NewRecorder())
	t.Fatal("unreachable — panicking transport must propagate")
}
