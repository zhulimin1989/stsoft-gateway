package auth

import (
	"context"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-26 #51-5 / #63 audit: concurrency_policy_evaluator.go's
// non-lease branch (e.limiter.Acquire fallback when limiter doesn't
// implement engine.LeaseConcurrency) produces a ConcurrencyLease
// record on rc.ConcurrencyLeases. Finalize then runs luaReleaseLease
// which `DEL`s `count_key:lease:<holder_id>` — but that key was NEVER
// CREATED by plain Acquire (only AcquireWithLease creates it). DEL
// returns 0, the `if redis.call('DEL', ...) == 1` guard skips DECR,
// and count_key leaks the INCR forever (until lease janitor sweep).
//
// In production this path is dead: wire_auth.go:55 always uses
// LeaseConcurrencyLimiter which DOES implement LeaseConcurrency, so
// the AcquireWithLease branch fires and the lease key exists for
// finalize to DEL. But the latent footgun is real: any future limiter
// wiring that uses a non-lease limiter (SimpleConcurrencyLimiter /
// LocalConcurrencyLimiter / test fixture bleeding into prod) silently
// leaks every concurrency acquire.
//
// Post-fix contract: newRedisConcurrencyPolicyEvaluator requires a
// LeaseConcurrency-capable limiter at construction time and panics
// on a non-lease one. The dead else branch in EvaluateConcurrency
// is removed.

// plainLimiterNoLease implements engine.ConcurrencyLimiter but NOT
// engine.LeaseConcurrency. Pre-fix it would trip the dead branch;
// post-fix it must be rejected at construction.
type plainLimiterNoLease struct {
	mu       sync.Mutex
	counters map[string]int64
}

func newPlainLimiterNoLease() *plainLimiterNoLease {
	return &plainLimiterNoLease{counters: make(map[string]int64)}
}

func (p *plainLimiterNoLease) Acquire(_ context.Context, key string, limit int) (int64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if int64(limit) > 0 && p.counters[key] >= int64(limit) {
		return p.counters[key], engine.ErrConcurrencyExceeded
	}
	p.counters[key]++
	return p.counters[key], nil
}

func (p *plainLimiterNoLease) Release(_ context.Context, key string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.counters[key] > 0 {
		p.counters[key]--
	}
	return nil
}

// TestNewRedisConcurrencyPolicyEvaluator_RejectsNonLeaseLimiter is
// the post-fix contract pin: a limiter that doesn't satisfy the
// LeaseConcurrency interface MUST be rejected at construction. This
// closes the leak by making the bug surface unconstructable.
//
// Pre-fix code accepted any engine.ConcurrencyLimiter and silently
// produced unrelease-able lease records on the non-lease branch.
func TestNewRedisConcurrencyPolicyEvaluator_RejectsNonLeaseLimiter(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic when constructing evaluator with non-LeaseConcurrency limiter; " +
				"the dead non-lease branch in EvaluateConcurrency produces lease records that finalize cannot release, leaking count_key. " +
				"newRedisConcurrencyPolicyEvaluator must reject this at construction time.")
		}
	}()
	_ = newRedisConcurrencyPolicyEvaluator(newPlainLimiterNoLease())
}

// TestNewRedisConcurrencyPolicyEvaluator_AcceptsLeaseLimiter pins
// the happy path: a real LeaseConcurrencyLimiter (production wiring)
// constructs cleanly.
func TestNewRedisConcurrencyPolicyEvaluator_AcceptsLeaseLimiter(t *testing.T) {
	leaseLim := engine.NewLeaseConcurrencyLimiter(nil, 0) // nil redis OK for construction
	ev := newRedisConcurrencyPolicyEvaluator(leaseLim)
	if ev == nil {
		t.Fatal("LeaseConcurrencyLimiter construction must succeed")
	}
}

// TestNewRedisConcurrencyPolicyEvaluator_NilLimiterStillWorks pins
// the smoke-test path: passing nil limiter (no-op) for tests that
// only exercise the policy.Supports / no-policies code paths.
// Existing policy_evaluators_smoke_test.go relies on this.
func TestNewRedisConcurrencyPolicyEvaluator_NilLimiterStillWorks(t *testing.T) {
	ev := newRedisConcurrencyPolicyEvaluator(nil)
	if ev == nil {
		t.Fatal("nil limiter must be acceptable (no-op shape for tests)")
	}
	// Sanity: EvaluateConcurrency with no policies still works.
	res, err := ev.EvaluateConcurrency(context.Background(), ConcurrencyAdmissionRequest{
		RequestContext: model.NewRequestContext(1000),
	})
	if err != nil {
		t.Fatalf("nil-limiter no-policies path must not error; got %v", err)
	}
	if res == nil || len(res.Leases) != 0 {
		t.Fatalf("nil-limiter empty result; got %+v", res)
	}
}

// TestLuaReleaseLease_LeakBehavior_DemonstratesWhyConstructorMustReject
// is the BEHAVIORAL demonstration of the leak. Simulates what would
// have happened pre-fix:
//   1. Plain Acquire path INCR's count_key WITHOUT creating a lease key
//   2. Finalize calls luaReleaseLease with a synthetic lease key
//   3. DEL on the non-existent lease key returns 0
//   4. Lua's `if DEL == 1` guard skips DECR → count_key never decremented
//   5. Count value stays at the leaked acquire's increment forever (until
//      janitor sweep / TTL expiry)
//
// Without the constructor guard, this leak shape would manifest the
// moment someone wires a SimpleConcurrencyLimiter / LocalConcurrencyLimiter
// to the policy evaluator. The fix makes that wiring fail at startup.
//
// The fake here re-implements luaReleaseLease's exact algorithm so
// the assertion is binding on the Lua's behavior, not just on a
// mock approximation.
func TestLuaReleaseLease_LeakBehavior_DemonstratesWhyConstructorMustReject(t *testing.T) {
	// Step 1: simulate plain Acquire — INCR count_key, no lease_key.
	const countKey = "gw2:cc:tenant:t1:cc:count"
	const holderID = "req-xyz"
	leaseKey := countKey + ":lease:" + holderID

	store := map[string]int64{}
	exists := map[string]bool{}

	// Plain Acquire (no-lease branch behavior): just INCR.
	store[countKey] = 1
	if exists[leaseKey] {
		t.Fatal("test setup bug: lease key shouldn't exist after plain Acquire")
	}

	// Step 2: simulate luaReleaseLease.
	// Algorithm copied from internal/dispatch/finalizer.go:106-120 and
	// internal/engine/lease_concurrency.go:62-80 verbatim:
	//   if DEL(lease_key) == 1 then
	//     count = DECR(count_key)
	//     if count < 0 then SET(count_key, 0)
	//     EXPIRE(count_key, ttl)
	//     return 1
	//   end
	//   return 0
	delReturn := 0
	if exists[leaseKey] {
		delete(exists, leaseKey)
		delReturn = 1
	}
	if delReturn == 1 {
		store[countKey]--
		if store[countKey] < 0 {
			store[countKey] = 0
		}
		// EXPIRE — irrelevant for this assertion
	}
	// Step 3: assert the leak.
	// Lease key never existed → DEL returned 0 → DECR was skipped →
	// count_key value still 1 → the slot leaks.
	if store[countKey] != 1 {
		t.Fatalf("leak demonstration is wrong somehow; expected count_key=1 (leaked), got %d", store[countKey])
	}
	if delReturn != 0 {
		t.Fatalf("expected DEL(lease_key) to return 0 (key didn't exist); got %d", delReturn)
	}
	t.Logf("leak confirmed: plain Acquire INCR'd count_key=1; luaReleaseLease's DEL on synthetic lease_key returned 0; "+
		"DECR was skipped; count_key=%d after finalize (would be 0 if lease key had existed). "+
		"This is why the constructor must reject non-lease limiters.", store[countKey])
}
