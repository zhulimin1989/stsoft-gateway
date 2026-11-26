package dispatch

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-23 production incident — PlatformCC counter never decremented.
//
// auth.PlatformLimiter acquires through a node-local *engine.LocalConcurrencyLimiter
// (see cmd/gateway/wire_auth.go:91). It appends a Scope="platform" lease to
// rc.ConcurrencyLeases. The dispatcher's ReleaseConcurrency was iterating
// those leases and releasing them through d.ccLimiter — which is the
// Redis-backed *engine.LeaseConcurrencyLimiter (cmd/gateway/wire_auth.go:41).
//
// Result: Redis got phantom DECRs on a key that didn't exist there, while
// the actual in-memory counter (the one PlatformLimiter.Check reads) never
// decreased. Under sustained traffic the local counter climbed monotonically
// and every request started returning 429 concurrency_exceeded — masking
// 401 invalid_api_key / 422 capability_not_supported / 501 rerank_unwired
// in the SDK compat suite.
//
// The fix is dispatcher-side: ReleaseConcurrency routes platform-scope
// leases to a separately-injected platformCCLimiter. These tests pin the
// invariant.

// TestReleaseConcurrency_PlatformLeaseGoesToPlatformLimiter verifies that
// a Scope="platform" lease is released via SetPlatformCCLimiter target,
// not via the dispatcher's main ccLimiter.
func TestReleaseConcurrency_PlatformLeaseGoesToPlatformLimiter(t *testing.T) {
	mainLimiter := &recordingLeaseLimiter{}
	platformLimiter := engine.NewLocalConcurrencyLimiter()

	const countKey = "gw2:cc:platform:global:cc:count"
	// Seed the local platform counter so we can detect a real DECR.
	if _, err := platformLimiter.Acquire(context.Background(), countKey, 100); err != nil {
		t.Fatalf("seed Acquire: %v", err)
	}
	if got := platformLimiter.Current(countKey); got != 1 {
		t.Fatalf("seed: Current=%d, want 1", got)
	}

	d := &Dispatcher{ccLimiter: mainLimiter, platformCCLimiter: platformLimiter}
	rc := &model.RequestContext{
		RequestID: "req-platform-release",
		ConcurrencyLeases: []model.ConcurrencyLease{{
			Scope:    "platform",
			ScopeID:  "global",
			Metric:   "cc",
			CountKey: countKey,
			HolderID: "req-platform-release",
		}},
	}

	d.ReleaseConcurrency(context.Background(), rc)

	// Platform limiter must have been decremented (the bug was: it wasn't).
	if got := platformLimiter.Current(countKey); got != 0 {
		t.Fatalf("platform Current=%d after release, want 0 — bug not fixed", got)
	}
	// The main (Redis) limiter must NOT have been touched for platform leases.
	mainLimiter.mu.Lock()
	releases := append([]recordedRelease(nil), mainLimiter.releases...)
	mainLimiter.mu.Unlock()
	if len(releases) != 0 {
		t.Fatalf("main ccLimiter received %d releases for platform-scope lease (must be 0): %+v", len(releases), releases)
	}
	if len(rc.ConcurrencyLeases) != 0 {
		t.Fatalf("rc.ConcurrencyLeases not cleared after release: %+v", rc.ConcurrencyLeases)
	}
}

// TestReleaseConcurrency_MixedScopes_RoutedSeparately verifies that when
// both platform-scope and key-scope leases are present, each goes to the
// right limiter and neither limiter sees the wrong one.
func TestReleaseConcurrency_MixedScopes_RoutedSeparately(t *testing.T) {
	mainLimiter := &recordingLeaseLimiter{}
	platformLimiter := engine.NewLocalConcurrencyLimiter()

	const platformKey = "gw2:cc:platform:global:cc:count"
	const keyScopeKey = "gw2:cc:key:k1:count"
	if _, err := platformLimiter.Acquire(context.Background(), platformKey, 100); err != nil {
		t.Fatalf("seed: %v", err)
	}

	d := &Dispatcher{ccLimiter: mainLimiter, platformCCLimiter: platformLimiter}
	rc := &model.RequestContext{
		RequestID: "req-mixed",
		ConcurrencyLeases: []model.ConcurrencyLease{
			{Scope: "platform", ScopeID: "global", Metric: "cc", CountKey: platformKey, HolderID: "req-mixed"},
			{Scope: "key", ScopeID: "k1", Metric: "cc", CountKey: keyScopeKey, HolderID: "req-mixed"},
		},
	}

	d.ReleaseConcurrency(context.Background(), rc)

	if got := platformLimiter.Current(platformKey); got != 0 {
		t.Fatalf("platform counter not decremented: Current=%d", got)
	}
	mainLimiter.mu.Lock()
	releases := append([]recordedRelease(nil), mainLimiter.releases...)
	mainLimiter.mu.Unlock()
	if len(releases) != 1 {
		t.Fatalf("main ccLimiter must see exactly 1 (key-scope) release, got %d: %+v", len(releases), releases)
	}
	if releases[0].key != keyScopeKey {
		t.Fatalf("main ccLimiter received wrong key %q (want %q) — platform lease leaked into Redis path", releases[0].key, keyScopeKey)
	}
}

// TestReleaseConcurrency_AcquireReleaseLoop_NoLeakOver100Iterations
// regression-guards the original symptom: even after 100 acquire+release
// cycles, the platform counter must return to 0. With the old code, the
// counter climbed to 100 (one leak per request) and the 101st acquire
// against a cap of 100 would 429.
func TestReleaseConcurrency_AcquireReleaseLoop_NoLeakOver100Iterations(t *testing.T) {
	platformLimiter := engine.NewLocalConcurrencyLimiter()
	d := &Dispatcher{
		ccLimiter:         &recordingLeaseLimiter{},
		platformCCLimiter: platformLimiter,
	}

	const countKey = "gw2:cc:platform:global:cc:count"
	const cap = 5 // tiny cap surfaces leaks quickly
	const iterations = 100

	for i := 0; i < iterations; i++ {
		if _, err := platformLimiter.Acquire(context.Background(), countKey, cap); err != nil {
			t.Fatalf("iteration %d: Acquire returned %v — counter leaked above cap %d (Current=%d)",
				i, err, cap, platformLimiter.Current(countKey))
		}
		rc := &model.RequestContext{
			RequestID: "req",
			ConcurrencyLeases: []model.ConcurrencyLease{{
				Scope: "platform", CountKey: countKey, HolderID: "req",
			}},
		}
		d.ReleaseConcurrency(context.Background(), rc)
	}
	if got := platformLimiter.Current(countKey); got != 0 {
		t.Fatalf("after %d acquire/release cycles, platform Current=%d (must be 0)", iterations, got)
	}
}

// TestReleaseConcurrency_PlatformLeaseWithoutLimiterFallsThroughGracefully
// covers the test-fixture path where SetPlatformCCLimiter was never called.
// The platform lease should be silently dropped (legacy behaviour) rather
// than crashing.
func TestReleaseConcurrency_PlatformLeaseWithoutLimiterFallsThroughGracefully(t *testing.T) {
	mainLimiter := &recordingLeaseLimiter{}
	d := &Dispatcher{ccLimiter: mainLimiter} // platformCCLimiter intentionally nil

	rc := &model.RequestContext{
		ConcurrencyLeases: []model.ConcurrencyLease{{
			Scope: "platform", CountKey: "gw2:cc:platform:global:cc:count", HolderID: "req",
		}},
	}
	// Must not panic.
	d.ReleaseConcurrency(context.Background(), rc)

	// In the fallback path the lease falls through to the main limiter
	// (legacy behaviour — kept so test fixtures don't fail noisily).
	mainLimiter.mu.Lock()
	defer mainLimiter.mu.Unlock()
	if len(mainLimiter.releases) != 1 {
		t.Fatalf("expected fallback release on main ccLimiter, got %d", len(mainLimiter.releases))
	}
}
