package runtime

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// AUDIT [B][6] regression. Subscriber goroutines used to die permanently
// on the first recovered panic — recoverSubscriber logged and returned,
// wg.Done ran, and the goroutine was gone for the rest of the pod's
// lifetime. The fix wraps each subscriber in runSubscriberWithRestart
// with bounded exponential backoff so the loop self-heals.

func resetSubscriberRestartCount() { subscriberRestartCount.Store(0) }

// fakeSubscriber implements the (context.Context) function shape that
// ConfigSubscriber's spawn helpers use, so we can hand it to
// runSubscriberWithRestart directly.
type fakeSubscriber struct {
	mu          sync.Mutex
	calls       atomic.Int64
	panicNTimes int
	loopFn      func(ctx context.Context)
}

func (f *fakeSubscriber) run(ctx context.Context) {
	n := f.calls.Add(1)
	if int(n) <= f.panicNTimes {
		panic("simulated subscriber panic")
	}
	if f.loopFn != nil {
		f.loopFn(ctx)
		return
	}
	// Default: block until ctx cancels so the loop demonstrates a
	// clean exit path (no restart) — restart count must not increment.
	<-ctx.Done()
}

func TestRunSubscriberWithRestart_SinglePanic_AutoRestartsAndCompletes(t *testing.T) {
	resetSubscriberRestartCount()
	fs := &fakeSubscriber{panicNTimes: 1}
	s := &ConfigSubscriber{}
	s.wg.Add(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go s.runSubscriberWithRestart(ctx, "test_single_panic", fs.run)

	// Wait until at least 2 calls (panic + recovered restart) happened.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if fs.calls.Load() >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := fs.calls.Load(); got < 2 {
		t.Fatalf("expected ≥2 calls (panic + restart), got %d", got)
	}
	if got := SubscriberRestartCount(); got != 1 {
		t.Fatalf("SubscriberRestartCount = %d, want 1", got)
	}

	cancel()
	if waitWithTimeout(&s.wg, 2*time.Second) {
		t.Fatal("runSubscriberWithRestart did not exit after ctx cancel")
	}
}

func TestRunSubscriberWithRestart_RepeatedPanics_BackoffGrows(t *testing.T) {
	resetSubscriberRestartCount()
	fs := &fakeSubscriber{panicNTimes: 4} // 4 panics, then ctx.Done()
	s := &ConfigSubscriber{}
	s.wg.Add(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go s.runSubscriberWithRestart(ctx, "test_repeated_panics", fs.run)

	// Wait for at least 4 calls (4 panics consumed).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if fs.calls.Load() >= 4 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := fs.calls.Load(); got < 4 {
		t.Fatalf("expected ≥4 calls under repeated panics, got %d (restart count=%d)",
			got, SubscriberRestartCount())
	}
	if got := SubscriberRestartCount(); got < 3 {
		t.Fatalf("SubscriberRestartCount should grow with each panic, got %d", got)
	}

	cancel()
	if waitWithTimeout(&s.wg, 2*time.Second) {
		t.Fatal("runSubscriberWithRestart did not exit after ctx cancel")
	}
}

func TestRunSubscriberWithRestart_CleanExit_NoRestart(t *testing.T) {
	resetSubscriberRestartCount()
	exited := make(chan struct{})
	fn := func(_ context.Context) {
		close(exited)
		// Return normally — no panic, no ctx wait. The wrapper must
		// NOT loop / restart on clean return.
	}
	s := &ConfigSubscriber{}
	s.wg.Add(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go s.runSubscriberWithRestart(ctx, "test_clean_exit", fn)

	select {
	case <-exited:
	case <-time.After(1 * time.Second):
		t.Fatal("subscriber fn did not run")
	}

	// Give the wrapper a moment to potentially-restart (bug); it shouldn't.
	time.Sleep(50 * time.Millisecond)
	if got := SubscriberRestartCount(); got != 0 {
		t.Fatalf("clean exit must not trigger restart, got count=%d", got)
	}
	if waitWithTimeout(&s.wg, 2*time.Second) {
		t.Fatal("wrapper should have exited after fn returned cleanly")
	}
}

func TestRunSubscriberWithRestart_CtxCancelDuringBackoff_ExitsCleanly(t *testing.T) {
	resetSubscriberRestartCount()
	fs := &fakeSubscriber{panicNTimes: 1}
	s := &ConfigSubscriber{}
	s.wg.Add(1)
	ctx, cancel := context.WithCancel(context.Background())

	go s.runSubscriberWithRestart(ctx, "test_ctx_during_backoff", fs.run)

	// Wait until the first panic was consumed (calls == 1).
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if fs.calls.Load() >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Cancel during the backoff sleep — wrapper must observe ctx.Done()
	// and exit instead of waiting out the full backoff window.
	cancel()
	if waitWithTimeout(&s.wg, 500*time.Millisecond) {
		t.Fatal("wrapper did not honor ctx cancel during backoff sleep")
	}
}

func TestSubscriberBackoffDuration_CapsAtMax(t *testing.T) {
	// Sanity: exponential bit-shift can't outpace the cap.
	for restarts := 1; restarts < 50; restarts++ {
		got := subscriberBackoffDuration(restarts)
		if got > subscriberMaxRestartDelay {
			t.Fatalf("restarts=%d got=%v > max=%v", restarts, got, subscriberMaxRestartDelay)
		}
	}
}

func TestSubscriberBackoffDuration_GrowsThenSaturates(t *testing.T) {
	d1 := subscriberBackoffDuration(1)
	d2 := subscriberBackoffDuration(2)
	d3 := subscriberBackoffDuration(3)
	if !(d1 < d2 && d2 < d3) {
		t.Fatalf("backoff should grow with restarts: d1=%v d2=%v d3=%v", d1, d2, d3)
	}
	// At very high restart count we should saturate at the cap.
	if subscriberBackoffDuration(40) != subscriberMaxRestartDelay {
		t.Fatal("backoff did not saturate at max")
	}
}

func waitWithTimeout(wg *sync.WaitGroup, timeout time.Duration) (timedOut bool) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return false
	case <-time.After(timeout):
		return true
	}
}
