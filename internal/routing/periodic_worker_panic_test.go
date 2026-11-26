package routing

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// AUDIT [A][2] regression. Before 2026-05-24 the PeriodicWorker invoked
// w.tick(ctx) directly inside the ticker loop. A panic in the tick body
// killed the goroutine with NO recovery — config_subscriber, periodic
// refresh, latency flusher etc. would silently stop firing. Operators
// only noticed via stale catalog / route data symptoms hours later.
//
// Contract: tick MUST NOT take down the worker. Recovered panic + slog
// + the loop keeps running so the next tick fires.

func TestPeriodicWorker_TickPanic_WorkerSurvives(t *testing.T) {
	var (
		tickCalls   atomic.Int64
		panicedOnce atomic.Bool
	)

	tick := func(_ context.Context) error {
		n := tickCalls.Add(1)
		if n == 1 {
			panicedOnce.Store(true)
			panic("simulated tick panic")
		}
		return nil
	}
	w := NewPeriodicWorker("test_panic_worker", 0, 5*time.Millisecond, tick)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	defer w.Stop()

	// Wait until at least 3 ticks have fired — the first panics, the next
	// two prove the worker recovered and continued.
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if tickCalls.Load() >= 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	if !panicedOnce.Load() {
		t.Fatal("first tick was supposed to panic, but didn't run")
	}
	if got := tickCalls.Load(); got < 3 {
		t.Fatalf("worker did not survive panic; only got %d tick calls (expected >= 3)", got)
	}
}

func TestPeriodicWorker_TickError_NotPanic_AlsoSurvives(t *testing.T) {
	// Sanity: ordinary errors (non-panic) have always been logged + skipped.
	// Verify the behavior didn't regress when we wrapped tick in recover.
	var tickCalls atomic.Int64
	tick := func(_ context.Context) error {
		tickCalls.Add(1)
		return errors.New("simulated transient error")
	}
	w := NewPeriodicWorker("test_err_worker", 0, 5*time.Millisecond, tick)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	defer w.Stop()

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if tickCalls.Load() >= 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := tickCalls.Load(); got < 3 {
		t.Fatalf("worker should keep firing on errors; got %d calls", got)
	}
}

func TestPeriodicWorker_TickPanic_StopStillCleanlyJoins(t *testing.T) {
	// After a recovered panic, Stop() must still complete — i.e. close(stopCh)
	// → doneCh closes → Stop returns. If recover were misplaced (caught at
	// goroutine level instead of per-tick) the goroutine could exit before
	// doneCh is signaled and Stop would hang.
	tick := func(_ context.Context) error {
		panic("always panics")
	}
	w := NewPeriodicWorker("test_stop_after_panic", 0, 5*time.Millisecond, tick)
	w.Start(context.Background())
	time.Sleep(30 * time.Millisecond) // let a few ticks fire and recover

	done := make(chan struct{})
	go func() {
		w.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("Stop() did not return after recovered panics — worker / signaling broken")
	}
}
