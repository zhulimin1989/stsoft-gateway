package observe

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// AUDIT [A][1] regression: inner emitter panics inside a drain worker must
// NOT crash the worker permanently. Before this fix, a panic in any
// inner.EmitXxx call killed the drain goroutine without ever calling
// wg.Done — and Close() then blocked forever on wg.Wait. Under shutdown
// + any transient sink failure (Kafka JSON marshal panic, Redis client
// panic), the gateway would wedge until SIGKILL.
//
// Contract: every drain function (drainUsage / drainRequests / drainOps /
// drainRawBody + their *Overflow variants) MUST recover from inner panics,
// log the failure, and keep iterating so the channel can drain and Close()
// can complete.
//
// Audit Phase 7B (2026-05-24): drainErrors / drainProcess removed alongside
// the ErrorEvent / ProcessEvent retirement.

type panickyEmitter struct {
	usageCalls   atomic.Int64
	requestCalls atomic.Int64
	opsCalls     atomic.Int64
	rawBodyCalls atomic.Int64
	// when set, panic on N-th call (1-indexed) of the corresponding method.
	// These are set ONCE before the drain workers start, so plain fields are
	// race-free for the per-Nth tests.
	panicOnUsageNth   int64
	panicOnRequestNth int64
	panicOnOpsNth     int64
	panicOnRawBodyNth int64
	// panicEveryRawBody makes EmitRawBody panic on every call. Atomic because
	// the sustained-panic test toggles "panic always" while drain workers are
	// concurrently calling EmitRawBody (the per-Nth int fields can't be
	// mutated mid-run without a data race).
	panicEveryRawBody atomic.Bool
}

func (e *panickyEmitter) EmitUsage(_ *model.UsageEvent) {
	n := e.usageCalls.Add(1)
	if e.panicOnUsageNth > 0 && n == e.panicOnUsageNth {
		panic("simulated usage emit panic")
	}
}

func (e *panickyEmitter) EmitRequest(_ *model.RequestEvent) {
	n := e.requestCalls.Add(1)
	if e.panicOnRequestNth > 0 && n == e.panicOnRequestNth {
		panic("simulated request emit panic")
	}
}

func (e *panickyEmitter) EmitOps(_ *model.OpsEvent) {
	n := e.opsCalls.Add(1)
	if e.panicOnOpsNth > 0 && n == e.panicOnOpsNth {
		panic("simulated ops emit panic")
	}
}

// EmitRawBody kept on the panicky stub so the standalone RawBodyEmitter
// panic recovery test (raw_body_emitter_panic_test.go) can share the same
// fixture. BufferedEmitter no longer carries raw body — this method is
// invoked only via the RawBodyEmitter's inner sink delegation.
func (e *panickyEmitter) EmitRawBody(_ *model.RawBodyEvent) {
	n := e.rawBodyCalls.Add(1)
	if e.panicEveryRawBody.Load() || (e.panicOnRawBodyNth > 0 && n == e.panicOnRawBodyNth) {
		panic("simulated raw_body emit panic")
	}
}

func closeWithTimeout(t *testing.T, b *BufferedEmitter, timeout time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		b.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatalf("Close() did not return within %v — drain worker likely died without recover", timeout)
	}
}

// PanicSkippedCount is the counter that exposes how many events were
// dropped because the inner sink panicked. Operators alert on its
// growth rate. Verify it increments on every recovered panic so the
// signal is reliable. 2026-05-24 Batch 1 review follow-up.
func TestBufferedEmitter_PanicSkippedCounterIncrementsOnInnerPanic(t *testing.T) {
	before := PanicSkippedCount()

	inner := &panickyEmitter{panicOnUsageNth: 1}
	b := NewBufferedEmitter(inner, 10)
	b.EmitUsage(&model.UsageEvent{RequestID: "r1"}) // panics
	b.EmitUsage(&model.UsageEvent{RequestID: "r2"}) // OK
	b.EmitUsage(&model.UsageEvent{RequestID: "r3"}) // OK
	closeWithTimeout(t, b, 2*time.Second)

	after := PanicSkippedCount()
	if delta := after - before; delta != 1 {
		t.Fatalf("expected PanicSkippedCount to increment by exactly 1 (one panic recovered), got delta=%d (before=%d after=%d)", delta, before, after)
	}
}

func TestBufferedEmitter_DrainUsageRecoversFromInnerPanic(t *testing.T) {
	inner := &panickyEmitter{panicOnUsageNth: 1}
	b := NewBufferedEmitter(inner, 10)

	b.EmitUsage(&model.UsageEvent{RequestID: "r1"}) // panics inside drainUsage
	b.EmitUsage(&model.UsageEvent{RequestID: "r2"}) // must still be processed
	b.EmitUsage(&model.UsageEvent{RequestID: "r3"}) // and this too
	time.Sleep(20 * time.Millisecond)               // let drain catch up

	if got := inner.usageCalls.Load(); got != 3 {
		t.Fatalf("expected drainUsage to keep processing after panic; got %d EmitUsage calls", got)
	}
	closeWithTimeout(t, b, 2*time.Second)
}

func TestBufferedEmitter_DrainRequestsRecoversFromInnerPanic(t *testing.T) {
	inner := &panickyEmitter{panicOnRequestNth: 1}
	b := NewBufferedEmitter(inner, 10)

	b.EmitRequest(&model.RequestEvent{RequestID: "r1"})
	b.EmitRequest(&model.RequestEvent{RequestID: "r2"})
	time.Sleep(20 * time.Millisecond)

	if got := inner.requestCalls.Load(); got != 2 {
		t.Fatalf("expected drainRequests to keep processing after panic; got %d EmitRequest calls", got)
	}
	closeWithTimeout(t, b, 2*time.Second)
}

func TestBufferedEmitter_DrainOpsRecoversFromInnerPanic(t *testing.T) {
	inner := &panickyEmitter{panicOnOpsNth: 1}
	b := NewBufferedEmitter(inner, 10)

	b.EmitOps(&model.OpsEvent{EventID: "op-1"})
	b.EmitOps(&model.OpsEvent{EventID: "op-2"})
	time.Sleep(20 * time.Millisecond)

	if got := inner.opsCalls.Load(); got != 2 {
		t.Fatalf("expected drainOps to keep processing after panic; got %d EmitOps calls", got)
	}
	closeWithTimeout(t, b, 2*time.Second)
}

// raw body panic recovery moved to raw_body_emitter_panic_test.go after
// the BufferedEmitter → RawBodyEmitter extraction (2026-05-25).

// Overflow paths: usage / request all reroute to the secondary queue when
// the primary fills. The drain worker for the secondary queue must also
// recover from inner panics; otherwise Close hangs the same way and
// overflow-buffered events are lost.
//
// Implementation note: BufferedEmitter primary capacity = N, secondary
// overflow capacity = 2*N. Sending exactly N+k events (k <= 2*N) lands
// k events in the overflow chan that the drainUsageOverflow worker must
// process. Sending more triggers the sync fallback path (also tested
// elsewhere). To target the overflow DRAIN specifically, we use
// capacity 4 and send 6 events: the last 2 go through the overflow chan.
func TestBufferedEmitter_DrainUsageOverflowRecoversFromInnerPanic(t *testing.T) {
	inner := &panickyEmitter{panicOnUsageNth: 1}
	// capacity 4 → overflow ring cap = 8. Send 6 events: at least 2 must
	// route through usageOverflowCh to exercise drainUsageOverflow.
	b := NewBufferedEmitter(inner, 4)

	for i := 0; i < 6; i++ {
		b.EmitUsage(&model.UsageEvent{RequestID: "r"})
	}
	time.Sleep(50 * time.Millisecond)
	closeWithTimeout(t, b, 2*time.Second)

	if got := inner.usageCalls.Load(); got < 5 {
		t.Fatalf("expected drainUsage + drainUsageOverflow to deliver at least 5/6 events after panic; got %d", got)
	}
}

// Sync-fallback path: when BOTH primary AND secondary ring saturate,
// enqueueXxxOverflow synchronously calls emitXxxOverflow in the
// producer goroutine. An inner-emitter panic at that point used to
// propagate up and crash the producer (typically the dispatch.postProcess
// defer chain). The fix wraps that sync call in recoverDrainPanic too.
// This test verifies the producer goroutine survives.
func TestBufferedEmitter_UsageOverflowSyncFallback_RecoversFromInnerPanic(t *testing.T) {
	inner := &panickyEmitter{panicOnUsageNth: 1}
	// capacity 1 → overflow cap = 2. Send 10 events; once both rings
	// saturate, additional EmitUsage calls hit the sync fallback.
	b := NewBufferedEmitter(inner, 1)
	defer closeWithTimeout(t, b, 2*time.Second)

	// Without the sync-fallback recover, this loop would crash the
	// goroutine running it. Run it inside the test goroutine: if EmitUsage
	// re-raises the panic, the test framework will fail with a panic.
	for i := 0; i < 50; i++ {
		b.EmitUsage(&model.UsageEvent{RequestID: "r"})
	}
}
