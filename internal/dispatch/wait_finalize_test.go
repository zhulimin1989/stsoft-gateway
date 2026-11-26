package dispatch

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// AUDIT [E][2] regression: graceful shutdown must call WaitFinalize so
// async settle goroutines complete before the Redis client is torn down.
// Without this, every rolling deploy lost 5-10% of requests whose
// Finalize fired asynchronously and was mid-Eval at SIGTERM.

type recordingFinalizerWaiter struct {
	waitCalls atomic.Int64
	waitDelay time.Duration
}

func (f *recordingFinalizerWaiter) Finalize(_ context.Context, _ *model.RequestContext) string {
	return "skipped"
}

// Wait blocks for waitDelay (simulating an in-flight async settle).
func (f *recordingFinalizerWaiter) Wait(ctx context.Context) {
	f.waitCalls.Add(1)
	if f.waitDelay > 0 {
		select {
		case <-time.After(f.waitDelay):
		case <-ctx.Done():
		}
	}
}

func TestDispatcher_WaitFinalize_NilDispatcher_NoPanic(t *testing.T) {
	var d *Dispatcher
	d.WaitFinalize(context.Background()) // must not panic
}

func TestDispatcher_WaitFinalize_NoFinalizer_NoOp(t *testing.T) {
	d := &Dispatcher{} // no finalizer set
	d.WaitFinalize(context.Background())
}

func TestDispatcher_WaitFinalize_StubFinalizerWithoutWait_NoOp(t *testing.T) {
	// stubRequestFinalizer (from dispatch_test.go) implements Finalize but
	// NOT Wait. WaitFinalize should silently skip via the type assertion.
	d := &Dispatcher{}
	d.SetRequestFinalizer(&stubRequestFinalizer{})
	d.WaitFinalize(context.Background())
}

func TestDispatcher_WaitFinalize_DelegatesToFinalizer(t *testing.T) {
	d := &Dispatcher{}
	f := &recordingFinalizerWaiter{}
	d.finalizer = f // direct assign — the recordingFinalizerWaiter type implements both Finalize + Wait
	d.WaitFinalize(context.Background())

	if got := f.waitCalls.Load(); got != 1 {
		t.Fatalf("expected Wait to be called once, got %d", got)
	}
}

func TestDispatcher_WaitFinalize_HonorsContextCancel(t *testing.T) {
	d := &Dispatcher{}
	f := &recordingFinalizerWaiter{waitDelay: 5 * time.Second}
	d.finalizer = f

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	d.WaitFinalize(ctx)
	elapsed := time.Since(start)

	if elapsed > 500*time.Millisecond {
		t.Fatalf("WaitFinalize should return when ctx times out; took %v", elapsed)
	}
	if got := f.waitCalls.Load(); got != 1 {
		t.Fatalf("expected Wait to be called once, got %d", got)
	}
}
