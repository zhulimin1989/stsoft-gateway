package observe

import (
	"testing"
	"time"
)

// Inner emitter panic in the RawBodyEmitter forward step MUST be recovered
// so the worker keeps draining and Close() can complete. Mirrors the
// pre-extraction BufferedEmitter drainRawBody panic recovery contract.
func TestRawBodyEmitter_RecoversFromInnerPanic(t *testing.T) {
	inner := &panickyEmitter{panicOnRawBodyNth: 1}
	rb := newDrainTestEmitter(inner, nil)
	defer func() {
		closed := make(chan struct{})
		go func() {
			_ = rb.Close()
			close(closed)
		}()
		select {
		case <-closed:
		case <-time.After(2 * time.Second):
			t.Fatalf("Close did not return within 2s — worker likely died without recover")
		}
	}()

	// First Capture panics inside inner.EmitRawBody; subsequent captures
	// must still land.
	rb.Capture(newInlinePending([]byte("p1")))
	rb.Capture(newInlinePending([]byte("p2")))
	rb.Capture(newInlinePending([]byte("p3")))

	// Allow process + forward to drain.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if inner.rawBodyCalls.Load() >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := inner.rawBodyCalls.Load(); got != 3 {
		t.Fatalf("expected RawBodyEmitter forward to keep delivering after panic; got %d/3 EmitRawBody calls", got)
	}
}

// Even with sustained panics on every event, workers must keep iterating
// and Close must still complete. Guards against the "worker dies after
// first panic, subsequent captures fill the queue with no consumer" failure
// mode.
func TestRawBodyEmitter_SustainedPanicsKeepWorkersAlive(t *testing.T) {
	inner := &panickyEmitter{}
	inner.panicEveryRawBody.Store(true) // every forward panics (race-free toggle)
	rb := newDrainTestEmitter(inner, nil, func(c *RawBodyEmitterConfig) {
		c.ProcessWorkers = 2
		c.IngestCapacity = 8
	})

	const total = 10
	for i := 0; i < total; i++ {
		rb.Capture(newInlinePending([]byte("p")))
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if inner.rawBodyCalls.Load() >= total {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	closed := make(chan struct{})
	go func() {
		_ = rb.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatalf("Close hung after sustained panics — workers died without wg.Done")
	}
}
