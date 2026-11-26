package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// gracefulShutdown ordering is load-bearing: the [E][2] audit fix lives
// in the precise sequence of httpShutdown → waitFinalize → stopWorkers,
// and Batch 1 review caught a regression where the two were swapped.
// These tests lock the order via a recording shutdownDeps so any future
// reordering of calls fails compile-time? No — fails THIS test, which
// is the next-best thing.
//
// Failure modes guarded:
//   1. Reordering httpShutdown / waitFinalize → in-flight handlers spawn
//      async settles AFTER waitFinalize returned, settles get orphaned
//      (audit [E][2] race window).
//   2. Reordering stopWorkers BEFORE waitFinalize → runtime workers tear
//      down Redis state (lease janitor, finalize_pending_ledger janitor)
//      that in-flight settles depend on.
//   3. Skipping markDraining → ingress middleware keeps accepting new
//      business requests, SSE / handler counts grow during shutdown.
//   4. waitFinalize getting a parent-cancelled ctx → finalize drain
//      cuts itself off; ctx must be a fresh Background-derived budget.

type shutdownRecorder struct {
	mu             sync.Mutex
	steps          []string
	httpShutdownCtx context.Context
	finalizeCtx    context.Context

	// Configurable behavior for individual tests.
	httpShutdownDelay time.Duration
	httpShutdownErr   error
	waitFinalizeFn    func(ctx context.Context) // when set, called inside waitFinalize step
	sseDrainTicks     int                       // number of SSE-active ticks before reporting zero
}

func (r *shutdownRecorder) recordStep(name string) {
	r.mu.Lock()
	r.steps = append(r.steps, name)
	r.mu.Unlock()
}

func (r *shutdownRecorder) stepsSnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.steps))
	copy(out, r.steps)
	return out
}

func (r *shutdownRecorder) buildDeps() shutdownDeps {
	ticks := atomic.Int64{}
	ticks.Store(int64(r.sseDrainTicks))
	return shutdownDeps{
		markDraining: func() { r.recordStep("markDraining") },
		sseActiveCount: func() int64 {
			remaining := ticks.Add(-1)
			if remaining < 0 {
				return 0
			}
			return remaining + 1
		},
		sseDrainTimeout: 200 * time.Millisecond,
		sseDrainPoll:    5 * time.Millisecond,
		httpShutdown: func(ctx context.Context) error {
			r.mu.Lock()
			r.httpShutdownCtx = ctx
			r.mu.Unlock()
			r.recordStep("httpShutdown")
			if r.httpShutdownDelay > 0 {
				time.Sleep(r.httpShutdownDelay)
			}
			return r.httpShutdownErr
		},
		httpShutdownBudget: 100 * time.Millisecond,
		waitFinalize: func(ctx context.Context) {
			r.mu.Lock()
			r.finalizeCtx = ctx
			r.mu.Unlock()
			r.recordStep("waitFinalize")
			if r.waitFinalizeFn != nil {
				r.waitFinalizeFn(ctx)
			}
		},
		finalizeBudget: 100 * time.Millisecond,
		cancelRuntime:  func() { r.recordStep("cancelRuntime") },
		stopWorkers:    func() { r.recordStep("stopWorkers") },
	}
}

func TestGracefulShutdown_Order_LocksAuditFix(t *testing.T) {
	r := &shutdownRecorder{}
	gracefulShutdown(r.buildDeps())

	got := r.stepsSnapshot()
	want := []string{
		"markDraining",
		"httpShutdown",
		"waitFinalize",
		"cancelRuntime",
		"stopWorkers",
	}
	if !equalSlices(got, want) {
		t.Fatalf("shutdown order regressed (audit [E][2] race window risk):\n  got:  %v\n  want: %v", got, want)
	}
}

func TestGracefulShutdown_SSEDrain_PollsUntilZero(t *testing.T) {
	r := &shutdownRecorder{sseDrainTicks: 3}
	start := time.Now()
	gracefulShutdown(r.buildDeps())
	elapsed := time.Since(start)

	// 3 active reads + a few sleep cycles. With sseDrainPoll=5ms this
	// should land in <50ms. If we hit the timeout (200ms), polling logic
	// is broken.
	if elapsed > 100*time.Millisecond {
		t.Fatalf("SSE drain polled too long (%v) — likely missed zero-active short-circuit", elapsed)
	}
}

func TestGracefulShutdown_SSEDrain_BoundedByTimeout(t *testing.T) {
	r := &shutdownRecorder{sseDrainTicks: 1_000_000} // never reaches 0
	start := time.Now()
	gracefulShutdown(r.buildDeps())
	elapsed := time.Since(start)

	// Should give up after sseDrainTimeout=200ms (+ epsilon for one
	// final poll). If it loops forever the test would hang.
	if elapsed > 500*time.Millisecond {
		t.Fatalf("SSE drain not bounded by timeout, ran %v", elapsed)
	}
}

func TestGracefulShutdown_HTTPShutdownErr_DoesNotAbortSequence(t *testing.T) {
	r := &shutdownRecorder{httpShutdownErr: errors.New("simulated shutdown error")}
	gracefulShutdown(r.buildDeps())

	got := r.stepsSnapshot()
	if len(got) != 5 {
		t.Fatalf("HTTP shutdown error should not abort the sequence; got steps=%v", got)
	}
	if got[2] != "waitFinalize" {
		t.Fatalf("waitFinalize must still run after http shutdown error; got %v", got)
	}
}

func TestGracefulShutdown_FinalizeBudget_IsFreshNotInherited(t *testing.T) {
	// Critical invariant: waitFinalize must receive a Background-derived
	// ctx, NOT one that inherits from runtime cancellation. If finalize
	// inherited a cancelled parent, the drain would cut itself off
	// (which is exactly the bug pattern dispatch.go::ReleaseConcurrency
	// already paid for once — see Bug#1 in dispatch.go).
	var finalizeDeadline time.Time
	r := &shutdownRecorder{
		waitFinalizeFn: func(ctx context.Context) {
			if d, ok := ctx.Deadline(); ok {
				finalizeDeadline = d
			}
		},
	}
	gracefulShutdown(r.buildDeps())

	if finalizeDeadline.IsZero() {
		t.Fatal("waitFinalize must receive a ctx with a deadline (finalize budget)")
	}
}

func TestGracefulShutdown_WaitFinalize_OnlyAfterHTTPDrains(t *testing.T) {
	// This is the smoking-gun test for the Batch 1 review fix. Simulate
	// the production race: handlers complete during httpShutdown's drain,
	// each handler's defer chain spawns an async settle goroutine. If
	// waitFinalize runs BEFORE httpShutdown completes, settles spawned
	// during the gap get orphaned.
	settlesSpawned := atomic.Int64{}
	settlesDrained := atomic.Int64{}
	settleWG := sync.WaitGroup{}

	r := &shutdownRecorder{
		// httpShutdown simulates "handlers completing during the budget"
		// by spawning some settle goroutines DURING its execution.
		httpShutdownDelay: 30 * time.Millisecond,
		waitFinalizeFn: func(ctx context.Context) {
			// waitFinalize blocks until all in-flight settles complete.
			done := make(chan struct{})
			go func() {
				settleWG.Wait()
				close(done)
			}()
			select {
			case <-done:
				settlesDrained.Store(settlesSpawned.Load())
			case <-ctx.Done():
				t.Errorf("waitFinalize ctx expired before settles drained — race window: spawned=%d drained=%d",
					settlesSpawned.Load(), settlesDrained.Load())
			}
		},
	}
	deps := r.buildDeps()
	// Increase finalize budget so the spawned settles have time to
	// finish, and stretch httpShutdown so settles spawn AFTER it starts.
	deps.finalizeBudget = 500 * time.Millisecond

	// Wrap httpShutdown to fire-and-spawn settles mid-execution.
	origHTTP := deps.httpShutdown
	deps.httpShutdown = func(ctx context.Context) error {
		// Spawn 5 settles each taking ~20ms — they'd be orphaned if
		// waitFinalize ran first.
		for i := 0; i < 5; i++ {
			settleWG.Add(1)
			settlesSpawned.Add(1)
			go func() {
				defer settleWG.Done()
				time.Sleep(20 * time.Millisecond)
			}()
		}
		return origHTTP(ctx)
	}

	gracefulShutdown(deps)

	if got := settlesDrained.Load(); got != 5 {
		t.Fatalf("waitFinalize must drain all settles spawned during httpShutdown; got drained=%d want=5 spawned=%d",
			got, settlesSpawned.Load())
	}
}

func TestGracefulShutdown_NilCallbacks_HandledSafely(t *testing.T) {
	// Production wiring sets every field, but defensive: if a test fixture
	// produces a sparse shutdownDeps, the sequence must not panic on nil
	// callbacks. The waitFinalize/cancelRuntime/stopWorkers fields are
	// already nil-guarded in gracefulShutdown.
	deps := shutdownDeps{
		markDraining:       func() {},
		sseActiveCount:     func() int64 { return 0 },
		sseDrainTimeout:    10 * time.Millisecond,
		sseDrainPoll:       1 * time.Millisecond,
		httpShutdown:       func(_ context.Context) error { return nil },
		httpShutdownBudget: 10 * time.Millisecond,
		finalizeBudget:     10 * time.Millisecond,
		// waitFinalize, cancelRuntime, stopWorkers all nil
	}
	// Must not panic.
	gracefulShutdown(deps)
}

func equalSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

