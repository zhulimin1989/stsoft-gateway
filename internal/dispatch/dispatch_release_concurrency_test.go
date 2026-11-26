package dispatch

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

// Bug#1 (2026-05-22) — PlatformLimiter slot leaks under client disconnect.
//
// server.go authAndDispatch ends with:
//   defer s.dispatcher.ReleaseConcurrency(r.Context(), rc)
//
// When the client disconnects (or the request deadline elapses) BEFORE
// the defer runs, r.Context() is already cancelled. Dispatcher.Release-
// Concurrency forwards that ctx directly to leaseLimiter.ReleaseWithLease,
// which hands it to redis.Eval. Eval errors out immediately on Cancelled
// ctx, the Lua DEL/DECR never runs, and the bumped count_key stays
// bumped. Under sustained perf-test traffic the platform-level
// count_key climbs monotonically and eventually wedges every request
// with ErrLocalRateLimited.
//
// Fix: derive an independent ctx with a short timeout for the release
// path (mirrors how Executor.releaseAttemptConcurrency already handles
// this — see executor.go:934-937).
//
// This file pins both invariants:
//   1. Release fires even when caller ctx is cancelled.
//   2. The ctx forwarded to ReleaseWithLease is NOT the cancelled caller
//      ctx — it must have a deadline of its own and not be in a
//      Cancelled state.

type recordingLeaseLimiter struct {
	mu        sync.Mutex
	releases  []recordedRelease
	acquires  int
	ttl       int
	acquireFn func(ctx context.Context, key, holder string, limit int) (int64, error)
}

type recordedRelease struct {
	ctxCancelled bool      // ctx.Err() != nil at time of call
	deadline     time.Time // ctx deadline if set
	hasDeadline  bool
	key          string
	holder       string
}

func (r *recordingLeaseLimiter) AcquireWithLease(ctx context.Context, key, holder string, limit int) (int64, error) {
	r.mu.Lock()
	r.acquires++
	r.mu.Unlock()
	if r.acquireFn != nil {
		return r.acquireFn(ctx, key, holder, limit)
	}
	return 1, nil
}

func (r *recordingLeaseLimiter) ReleaseWithLease(ctx context.Context, key, holder string) error {
	deadline, hasDeadline := ctx.Deadline()
	r.mu.Lock()
	r.releases = append(r.releases, recordedRelease{
		ctxCancelled: ctx.Err() != nil,
		deadline:     deadline,
		hasDeadline:  hasDeadline,
		key:          key,
		holder:       holder,
	})
	r.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}

func (r *recordingLeaseLimiter) RenewWithLease(_ context.Context, _, _ string) error {
	return nil
}

func (r *recordingLeaseLimiter) LeaseTTL() int {
	if r.ttl > 0 {
		return r.ttl
	}
	return 120
}

// Satisfy ConcurrencyLimiter base (rarely hit in lease mode).
func (r *recordingLeaseLimiter) Acquire(_ context.Context, _ string, _ int) (int64, error) {
	return 0, errors.New("plain Acquire should not be hit in lease mode")
}

func (r *recordingLeaseLimiter) Release(_ context.Context, _ string) error {
	return errors.New("plain Release should not be hit in lease mode")
}

func (r *recordingLeaseLimiter) snapshot() []recordedRelease {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]recordedRelease, len(r.releases))
	copy(out, r.releases)
	return out
}

var (
	_ engine.LeaseConcurrency    = (*recordingLeaseLimiter)(nil)
	_ engine.ConcurrencyLimiter  = (*recordingLeaseLimiter)(nil)
)

// Build a minimally-wired Dispatcher whose only live wire is the
// ccLimiter (the field the release path touches). Other fields can stay
// nil because ReleaseConcurrency doesn't read them.
func newReleaseTestDispatcher(cc engine.ConcurrencyLimiter) *Dispatcher {
	return &Dispatcher{ccLimiter: cc}
}

func rcWithLeases(holderID string, keys ...string) *model.RequestContext {
	rc := model.NewRequestContext(60000)
	rc.RequestID = holderID
	for _, k := range keys {
		rc.ConcurrencyLeases = append(rc.ConcurrencyLeases, model.ConcurrencyLease{
			Scope:    "platform",
			ScopeID:  "global",
			Metric:   "cc",
			CountKey: k,
			HolderID: holderID,
		})
	}
	return rc
}

// RED: when the caller ctx is already cancelled (the client-disconnect
// defer case), Dispatcher.ReleaseConcurrency must NOT propagate that
// cancellation to ReleaseWithLease — otherwise Redis Eval skips the
// DEL/DECR and the count_key leaks.
func TestReleaseConcurrency_CallerCtxCancelled_StillCallsReleaseWithFreshCtx(t *testing.T) {
	limiter := &recordingLeaseLimiter{}
	d := newReleaseTestDispatcher(limiter)
	rc := rcWithLeases("req-1", "gw2:cc:platform:global:cc:count")

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	d.ReleaseConcurrency(cancelledCtx, rc)

	calls := limiter.snapshot()
	if len(calls) != 1 {
		t.Fatalf("ReleaseWithLease must fire exactly once; got %d calls", len(calls))
	}
	got := calls[0]
	if got.ctxCancelled {
		t.Errorf("ctx propagated cancellation to ReleaseWithLease — Eval would fail and count_key would leak. Expected an independent (background-derived) ctx.")
	}
	if !got.hasDeadline {
		t.Errorf("expected the release ctx to have its own timeout (bounded release call); got no deadline")
	}
	if got.hasDeadline {
		// Should be a short bounded timeout, not the caller's. ~2s is the
		// pattern in executor.releaseAttemptConcurrency.
		until := time.Until(got.deadline)
		if until <= 0 || until > 30*time.Second {
			t.Errorf("release ctx deadline = %v from now; want a small positive bound (~2s)", until)
		}
	}
	if got.key != "gw2:cc:platform:global:cc:count" {
		t.Errorf("CountKey mismatch: got %q", got.key)
	}
	if got.holder != "req-1" {
		t.Errorf("HolderID mismatch: got %q", got.holder)
	}
}

// And the happy path: when caller ctx is fine, the release ctx still has
// its own bounded deadline (we don't accidentally borrow a 5-minute
// request ctx for what should be a 2s redis op).
func TestReleaseConcurrency_HealthyCtx_StillUsesIndependentBoundedCtx(t *testing.T) {
	limiter := &recordingLeaseLimiter{}
	d := newReleaseTestDispatcher(limiter)
	rc := rcWithLeases("req-2", "gw2:cc:platform:global:cc:count")

	// Caller has a long deadline; release should still bound itself.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	d.ReleaseConcurrency(ctx, rc)

	calls := limiter.snapshot()
	if len(calls) != 1 {
		t.Fatalf("ReleaseWithLease must fire once; got %d", len(calls))
	}
	got := calls[0]
	if !got.hasDeadline {
		t.Fatalf("release ctx must have its own deadline")
	}
	until := time.Until(got.deadline)
	if until <= 0 || until > 30*time.Second {
		t.Errorf("expected short bound (~2s) on release ctx; got %v from now", until)
	}
}

// Multi-lease release: each release call gets a fresh ctx (no shared
// cancellation across leases — one failing release must not abort the
// other DECRs).
func TestReleaseConcurrency_MultipleLeases_EachReleaseIndependent(t *testing.T) {
	limiter := &recordingLeaseLimiter{}
	d := newReleaseTestDispatcher(limiter)
	rc := rcWithLeases(
		"req-3",
		"gw2:cc:platform:global:cc:count",
		"gw2:cc:provider:openai:cc:count",
	)

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	d.ReleaseConcurrency(cancelledCtx, rc)

	calls := limiter.snapshot()
	if len(calls) != 2 {
		t.Fatalf("expected 2 release calls (one per lease); got %d", len(calls))
	}
	for i, c := range calls {
		if c.ctxCancelled {
			t.Errorf("release %d: ctx was cancelled; release should use independent ctx", i)
		}
		if !c.hasDeadline {
			t.Errorf("release %d: ctx has no deadline; expected bounded timeout", i)
		}
	}
}
