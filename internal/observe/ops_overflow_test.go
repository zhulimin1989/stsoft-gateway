package observe

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-24 — OpsEvent secondary overflow ring.
//
// Before this change, BufferedEmitter.EmitOps would silently drop on
// primary-ring saturation. OpsEvent carries alert-grade signals
// (operation_mode_change, upstream_key_auth_degraded, kms_decrypt_retry),
// so drops there meant the alert pipeline missed real state transitions.
// These tests pin the new contract: primary saturation reroutes to a
// secondary ring; only double-saturation hits the synchronous fallback.

// blockingOpsSink wraps an inner emitter and gates EmitOps on a release
// channel. Used to force primary ring saturation in tests without races.
type blockingOpsSink struct {
	mu       sync.Mutex
	received []*model.OpsEvent
	release  chan struct{}
	calls    atomic.Int64
}

func (s *blockingOpsSink) EmitUsage(_ *model.UsageEvent) {}
func (s *blockingOpsSink) EmitOps(event *model.OpsEvent) {
	s.calls.Add(1)
	if s.release != nil {
		<-s.release
	}
	s.mu.Lock()
	s.received = append(s.received, event)
	s.mu.Unlock()
}

func (s *blockingOpsSink) snapshot() []*model.OpsEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*model.OpsEvent, len(s.received))
	copy(out, s.received)
	return out
}

func TestBufferedEmitter_OpsOverflowReroutes_NotDropped(t *testing.T) {
	sink := &blockingOpsSink{release: make(chan struct{})}
	// capacity=1 so the primary ring fills on the first non-drained event;
	// overflow capacity = 2 (capacity*2) by the constructor.
	be := NewBufferedEmitter(sink, 1)

	// Submit 4 events. With drain blocked:
	//   1st: lands in opsCh (capacity=1, drained synchronously into sink which blocks)
	//   2nd: opsCh primary still has the event after 1st was pulled; or full
	//   3rd+4th: reroute to overflow
	// All 4 must be observed by the sink eventually (after release).
	for i := 0; i < 4; i++ {
		be.EmitOps(&model.OpsEvent{EventID: "ops-" + string(rune('a'+i))})
		// Tiny pause to let goroutines proceed predictably.
		time.Sleep(2 * time.Millisecond)
	}

	// Release the blocked sink — both drain (primary) and drainOpsOverflow
	// (secondary) will now flush.
	close(sink.release)

	// Wait for all 4 to surface.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(sink.snapshot()) >= 4 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	got := sink.snapshot()
	if len(got) != 4 {
		t.Fatalf("expected all 4 ops events to land at sink (primary+overflow rerouting), got %d", len(got))
	}
	be.Close()
}

// nonBlockingOpsSink is a pure recording sink.
type nonBlockingOpsSink struct {
	mu       sync.Mutex
	received []*model.OpsEvent
}

func (s *nonBlockingOpsSink) EmitUsage(_ *model.UsageEvent) {}
func (s *nonBlockingOpsSink) EmitOps(event *model.OpsEvent) {
	s.mu.Lock()
	s.received = append(s.received, event)
	s.mu.Unlock()
}

func (s *nonBlockingOpsSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.received)
}

func TestBufferedEmitter_OpsHappyPath_NoDropCounter(t *testing.T) {
	sink := &nonBlockingOpsSink{}
	be := NewBufferedEmitter(sink, 100)
	defer be.Close()

	for i := 0; i < 50; i++ {
		be.EmitOps(&model.OpsEvent{EventID: "ops-happy"})
	}
	// Give drain a moment to catch up.
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if sink.count() >= 50 {
			break
		}
		time.Sleep(1 * time.Millisecond)
	}
	if sink.count() != 50 {
		t.Fatalf("happy path: expected 50 ops events at sink, got %d", sink.count())
	}
	if be.DroppedCount() != 0 {
		t.Fatalf("happy path must not increment drop counter, got %d", be.DroppedCount())
	}
}

// Verify the overflow chan exists and Close drains it without panicking.
func TestBufferedEmitter_OpsOverflowChCloses(t *testing.T) {
	sink := &nonBlockingOpsSink{}
	be := NewBufferedEmitter(sink, 1)

	for i := 0; i < 10; i++ {
		be.EmitOps(&model.OpsEvent{EventID: "ops-close"})
	}
	be.Close() // must not panic; both primary and overflow drain
}
