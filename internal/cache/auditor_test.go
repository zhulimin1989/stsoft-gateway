package cache

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// stubAuditable counts Audit invocations. Buffered "fired" channel sized
// to absorb several ticks without blocking the auditor goroutine if the
// test happens to wait briefly.
type stubAuditable struct {
	name  string
	calls atomic.Int32
	fired chan struct{}
}

func newStub(name string) *stubAuditable {
	return &stubAuditable{name: name, fired: make(chan struct{}, 16)}
}

func (s *stubAuditable) Name() string { return s.name }
func (s *stubAuditable) Audit(_ context.Context) error {
	s.calls.Add(1)
	select {
	case s.fired <- struct{}{}:
	default:
	}
	return nil
}

// Iteration 3 — GlobalAuditor runs a single goroutine that periodically
// invokes Audit on every registered Auditable. This is the "one timer
// for everything" rule: each cache subsystem does NOT own a goroutine,
// the auditor does, and it walks the membership on each tick.
//
// First behavior: register one Auditable, start the auditor, observe at
// least one Audit call within the expected window (base + max jitter).
// Verifies the goroutine starts, the ticker fires, and registration is
// honored. ctx-cancel-driven shutdown is exercised by the test scope.
func TestGlobalAuditor_FiresAuditOnRegistered(t *testing.T) {
	auditor := NewGlobalAuditor(50*time.Millisecond, 10*time.Millisecond)
	stub := newStub("stub1")
	auditor.Register(stub)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	go auditor.Start(ctx)

	select {
	case <-stub.fired:
		// success
	case <-time.After(200 * time.Millisecond):
		t.Fatalf("expected stub.Audit to fire within 200ms (base 50ms + jitter ≤ 10ms); calls=%d",
			stub.calls.Load())
	}
}

// Iteration 3 (continued) — all registered Auditables fire on the same
// tick. Locks the "single timer drives ALL members" invariant: a
// regression that accidentally split per-member goroutines back out
// would still pass the single-member test above.
func TestGlobalAuditor_FiresAllRegistered(t *testing.T) {
	auditor := NewGlobalAuditor(50*time.Millisecond, 10*time.Millisecond)
	a := newStub("a")
	b := newStub("b")
	auditor.Register(a)
	auditor.Register(b)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	go auditor.Start(ctx)

	for _, s := range []*stubAuditable{a, b} {
		select {
		case <-s.fired:
		case <-time.After(200 * time.Millisecond):
			t.Fatalf("expected %s.Audit to fire within 200ms; calls=%d", s.name, s.calls.Load())
		}
	}
}

// Iteration 3 (continued) — successive ticks must NOT use a fixed
// interval; the auditor re-randomizes jitter every tick so multi-node
// fleets don't herd Redis. Verifies by sampling 5 inter-tick intervals
// against the configured base and checking that not all of them are
// identical (which would be the regression — constant interval = herd).
func TestGlobalAuditor_TickIntervalReRandomizes(t *testing.T) {
	auditor := NewGlobalAuditor(20*time.Millisecond, 20*time.Millisecond)
	stub := newStub("jitter")
	auditor.Register(stub)

	timestamps := make(chan time.Time, 8)
	stub.fired = make(chan struct{}, 16) // unused but keeps the API contract
	// We can't easily re-route the stub's fire path, so instead measure
	// via a recording wrapper.
	wrap := &timestamping{stub: stub, ts: timestamps}
	auditor = NewGlobalAuditor(20*time.Millisecond, 20*time.Millisecond)
	auditor.Register(wrap)

	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	go auditor.Start(ctx)

	var samples []time.Time
	for len(samples) < 6 {
		select {
		case t0 := <-timestamps:
			samples = append(samples, t0)
		case <-ctx.Done():
			t.Fatalf("only got %d samples before timeout", len(samples))
		}
	}
	// Compute 5 intervals between the 6 samples.
	intervals := make([]time.Duration, 0, 5)
	for i := 1; i < len(samples); i++ {
		intervals = append(intervals, samples[i].Sub(samples[i-1]))
	}
	first := intervals[0]
	allEqual := true
	for _, d := range intervals[1:] {
		// "Equal" with a 1ms slop — scheduler latency makes exact
		// equality impossible even for a fixed-interval ticker. If a
		// fixed-interval regression exists, intervals will cluster
		// within sub-millisecond noise. The jittered design produces
		// > 5ms spread across 5 samples on (base=20ms, jitter≤20ms).
		if d < first-time.Millisecond || d > first+time.Millisecond {
			allEqual = false
			break
		}
	}
	if allEqual {
		t.Errorf("interval samples cluster too tightly (looks fixed-interval), got %+v", intervals)
	}
}

// timestampingAuditable wraps stubAuditable to capture the wall-clock at
// each Audit call. Used by TestGlobalAuditor_TickIntervalReRandomizes
// to measure inter-tick spacing.
type timestamping struct {
	stub *stubAuditable
	ts   chan time.Time
}

func (w *timestamping) Name() string { return w.stub.Name() }
func (w *timestamping) Audit(ctx context.Context) error {
	w.ts <- time.Now()
	return w.stub.Audit(ctx)
}
