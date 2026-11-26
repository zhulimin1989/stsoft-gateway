package dispatch

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/runtime"
)

// AUDIT-6b (2026-05-24): existing tests cover panic-releases-probe and
// panic-releases-CC-slots in isolation. Real production failures involve
// BOTH being held when transport panics — the recover() defer at
// executor.go:288 must release both via separate code paths. Coverage gap
// audit §3.4 calls for the composite scenario.

// 1. Both ScopedCB probe lease AND provider CC slot acquired before
//    transport.Do panics. The recover() must release both, not just one.
func TestExecutor_PanicWithBothProbeAndCCLeases_AllReleased(t *testing.T) {
	e := newTestExecutor(panickingTransport{})
	e.minDeadlineMs = 0

	// Wire CC limiter spy.
	limiter := &stubLeaseConcurrencyLimiter{}
	e.ccLimiter = limiter
	e.SetProviderCCLimits(map[string]int{"openai": 2})
	e.SetProviderCCMinPerKey(1)

	// Wire ScopedCB and set keyRoute to HalfOpen so probe acquire fires.
	tight := runtime.CBConfig{
		Window: 5, FailThreshold: 1, MinRequests: 1,
		RecoveryCount: 1, OpenDuration: time.Second, ProbeLimit: 1,
	}
	cb := runtime.NewScopedCB(runtime.ScopedCBConfig{
		KeyRoute:               tight,
		ProviderModel:          tight,
		ProviderEndpt:          tight,
		PromoteToProviderModel: 10,
		PromoteToProviderEndpt: 10,
	})
	e.SetScopedCB(cb)

	rc := model.NewRequestContext(60000)
	plan := model.AttemptPlan{
		ProviderID:    "openai",
		KeyID:         "key-combined",
		LogicalModel:  "gpt-4o",
		UpstreamModel: "gpt-4o",
		BaseURL:       "http://localhost",
	}

	// Half-open: TryAcquireProbes will return a real lease that must be released.
	cb.SetStateFromRemote("kr", runtime.KeyRouteScope(plan), runtime.StateHalfOpen)

	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected the panicking transport to re-panic out of TryPlans")
		}
		// Panic value preservation — recover must not swallow the original
		// panic value or rewrite it.
		if s, ok := r.(string); !ok || s != "simulated upstream client panic" {
			t.Errorf("panic value altered: got %v (%T), want %q", r, r, "simulated upstream client panic")
		}

		// Verify CC slots all released (provider + per-key both).
		if len(limiter.acquired) == 0 {
			t.Fatalf("acquire was never called; test setup broken (provider cc limits / per-key cap)")
		}
		if len(limiter.released) != len(limiter.acquired) {
			t.Errorf("CC slot leak: acquired=%v released=%v", limiter.acquired, limiter.released)
		}

		// Verify probe lease also released (probe slot available again).
		lease, ok := cb.TryAcquireProbes(plan)
		if !ok {
			t.Fatal("probe slot leaked — half-open lease was NOT released by panic recover")
		}
		lease.Release(cb, plan)
	}()

	e.TryPlans(context.Background(), []model.AttemptPlan{plan}, rc, httptest.NewRecorder())
	t.Fatal("unreachable — panicking transport must propagate")
}

// 2. Panic with NO probe lease (CB closed) — recover() must skip the
//    activeLease release path safely (nil check) and only release CC slots.
//    Catches a regression where the defer always tries lease.Release(...)
//    even when activeLease==nil.
func TestExecutor_PanicWithoutProbeLease_OnlyCCReleased_NoNilDeref(t *testing.T) {
	e := newTestExecutor(panickingTransport{})
	e.minDeadlineMs = 0

	limiter := &stubLeaseConcurrencyLimiter{}
	e.ccLimiter = limiter
	e.SetProviderCCLimits(map[string]int{"openai": 2})
	e.SetProviderCCMinPerKey(1)

	// ScopedCB stays in Closed state — probe never acquired.
	closed := runtime.CBConfig{
		Window: 5, FailThreshold: 100, MinRequests: 1,
		RecoveryCount: 1, OpenDuration: time.Second, ProbeLimit: 1,
	}
	cb := runtime.NewScopedCB(runtime.ScopedCBConfig{
		KeyRoute: closed, ProviderModel: closed, ProviderEndpt: closed,
		PromoteToProviderModel: 10, PromoteToProviderEndpt: 10,
	})
	e.SetScopedCB(cb)

	rc := model.NewRequestContext(60000)
	plan := model.AttemptPlan{
		ProviderID:    "openai",
		KeyID:         "key-no-probe",
		LogicalModel:  "gpt-4o",
		UpstreamModel: "gpt-4o",
		BaseURL:       "http://localhost",
	}

	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected the panicking transport to re-panic out of TryPlans")
		}
		// No probe lease was held — but CC slots were acquired and must
		// still be released by the same defer.
		if len(limiter.acquired) == 0 {
			t.Fatalf("acquire was never called; test setup broken")
		}
		if len(limiter.released) != len(limiter.acquired) {
			t.Errorf("CC slot leak: acquired=%v released=%v", limiter.acquired, limiter.released)
		}
	}()

	e.TryPlans(context.Background(), []model.AttemptPlan{plan}, rc, httptest.NewRecorder())
	t.Fatal("unreachable")
}
