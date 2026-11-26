package observe

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// captureEmitter is a thread-safe test double that records received events.
//
// Audit Phase 7B (2026-05-24): ErrorEvent / ProcessEvent retired.
type captureEmitter struct {
	mu            sync.Mutex
	usageEvents   []*model.UsageEvent
	requestEvents []*model.RequestEvent
}

func (e *captureEmitter) EmitUsage(event *model.UsageEvent) {
	e.mu.Lock()
	e.usageEvents = append(e.usageEvents, event)
	e.mu.Unlock()
}

func (e *captureEmitter) EmitOps(_ *model.OpsEvent) {}

func (e *captureEmitter) EmitRequest(event *model.RequestEvent) {
	e.mu.Lock()
	e.requestEvents = append(e.requestEvents, event)
	e.mu.Unlock()
}

func (e *captureEmitter) requestCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.requestEvents)
}

func (e *captureEmitter) usageCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.usageEvents)
}

func TestLogEmitter_DoesNotPanic(t *testing.T) {
	e := NewLogEmitter()
	e.EmitUsage(&model.UsageEvent{RequestID: "test-1"})
	e.EmitOps(&model.OpsEvent{EventID: "test-2"})
}

func TestBufferedEmitter_DeliversUsage(t *testing.T) {
	inner := &captureEmitter{}
	b := NewBufferedEmitter(inner, 100)

	b.EmitUsage(&model.UsageEvent{RequestID: "r1"})
	b.EmitUsage(&model.UsageEvent{RequestID: "r2"})
	b.EmitUsage(&model.UsageEvent{RequestID: "r3"})
	b.Close() // wait for goroutines to drain

	if inner.usageCount() != 3 {
		t.Errorf("expected 3 usage events, got %d", inner.usageCount())
	}
	inner.mu.Lock()
	defer inner.mu.Unlock()
	if inner.usageEvents[0].RequestID != "r1" {
		t.Errorf("expected r1, got %s", inner.usageEvents[0].RequestID)
	}
}

type blockingUsageEmitter struct {
	started chan struct{}
	release chan struct{}
}

func (e *blockingUsageEmitter) EmitUsage(*model.UsageEvent) {
	close(e.started)
	<-e.release
}

func (e *blockingUsageEmitter) EmitOps(*model.OpsEvent) {}

func TestBufferedEmitter_SynchronousUsageWaitsForDurableSink(t *testing.T) {
	inner := &blockingUsageEmitter{started: make(chan struct{}), release: make(chan struct{})}
	b := NewBufferedEmitterFull(BufferedEmitterConfig{
		Inner:            inner,
		Capacity:         1,
		SynchronousUsage: true,
	})

	done := make(chan struct{})
	go func() {
		b.EmitUsage(&model.UsageEvent{RequestID: "req-durable"})
		close(done)
	}()

	select {
	case <-inner.started:
	case <-time.After(time.Second):
		t.Fatal("inner sink was not called")
	}
	select {
	case <-done:
		t.Fatal("EmitUsage returned before the sink completed")
	default:
	}
	close(inner.release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("EmitUsage did not return after the sink completed")
	}
	b.Close()
}

// Design ref: 测试用例 5.4.3 缓冲区满时不阻塞
func TestBufferedEmitter_BufferFull_Drops(t *testing.T) {
	inner := &captureEmitter{}
	b := NewBufferedEmitter(inner, 1)

	// Fill the buffer (capacity=1, goroutine might not have drained yet).
	// Send multiple — at least one should be delivered.
	for i := 0; i < 10; i++ {
		b.EmitUsage(&model.UsageEvent{RequestID: "overflow"})
	}
	b.Close()

	// Key assertion: it didn't block and at least one event arrived.
	if inner.usageCount() == 0 {
		t.Error("expected at least 1 event delivered")
	}
}

// F5 (audit) — renamed from _CloseIdempotent. Close() is NOT idempotent
// in this implementation (second close panics on already-closed channel,
// which is documented Go behavior). The contract is single-call during
// graceful shutdown; this test verifies that single call does not panic
// and writers got drained.
func TestBufferedEmitter_CloseSingleCall_DrainsAndDoesNotPanic(t *testing.T) {
	inner := &captureEmitter{}
	b := NewBufferedEmitter(inner, 10)
	b.EmitUsage(&model.UsageEvent{RequestID: "r1"})
	b.Close()
	if inner.usageCount() != 1 {
		t.Errorf("expected EmitUsage to drain to inner before Close returns, got count=%d", inner.usageCount())
	}
}

// TestBufferedEmitter_RequestEventOverflowFallback_NoDataLoss covers the
// V1 EV-4 fix: RequestEvent is the canonical billing/audit/observability
// event after the A-consolidation decision, so dropping one on buffer
// overflow loses settled-cost facts. Sync fallback must keep every event.
func TestBufferedEmitter_RequestEventOverflowFallback_NoDataLoss(t *testing.T) {
	inner := &captureEmitter{}
	b := NewBufferedEmitter(inner, 2)

	for i := 0; i < 10; i++ {
		b.EmitRequest(&model.RequestEvent{RequestID: fmt.Sprintf("req-%d", i)})
	}
	b.Close()

	if got := inner.requestCount(); got != 10 {
		t.Errorf("expected 10 request events (no data loss), got %d", got)
	}
}

// TestBufferedEmitter_OverflowFallback_NoDataLoss verifies that when the buffer
// is full, events are NOT dropped — they fall back to synchronous delivery.
func TestBufferedEmitter_OverflowFallback_NoDataLoss(t *testing.T) {
	inner := &captureEmitter{}
	b := NewBufferedEmitter(inner, 2)

	// Send 10 events — some via channel, some via synchronous overflow fallback.
	// Both paths call inner.EmitUsage, so all 10 must arrive.
	for i := 0; i < 10; i++ {
		b.EmitUsage(&model.UsageEvent{RequestID: fmt.Sprintf("req-%d", i)})
	}
	b.Close() // drains channel and waits for goroutines

	if got := inner.usageCount(); got != 10 {
		t.Errorf("expected 10 events received (no data loss), got %d", got)
	}
}

// TestBufferedEmitter_DroppedCount_TracksOverflows verifies that DroppedCount
// accurately tracks how many events were sent via the synchronous overflow path.
//
// Strategy: use a switchableEmitter whose first call blocks the drain goroutine.
// While the goroutine is blocked and the channel is empty, we send 5 more events:
// the first goes to the channel (cap=1), the next 4 overflow synchronously.
// The overflow calls are NOT blocked (switchable only blocks the first call).
func TestBufferedEmitter_DroppedCount_TracksOverflows(t *testing.T) {
	sw := newSwitchableEmitter()
	b := NewBufferedEmitter(sw, 1)

	// Prime: send one event so the drain goroutine dequeues it and blocks inside EmitUsage.
	b.EmitUsage(&model.UsageEvent{RequestID: "prime"})
	sw.waitUntilFirstCallBlocked() // goroutine is now stuck inside EmitUsage

	// Channel is empty, drain goroutine is blocked.
	// Send 5: first goes to channel (cap=1), next 4 overflow synchronously (fast path).
	for i := 0; i < 5; i++ {
		b.EmitUsage(&model.UsageEvent{RequestID: fmt.Sprintf("req-%d", i)})
	}

	if got := b.DroppedCount(); got != 4 {
		t.Errorf("expected DroppedCount=4, got %d", got)
	}

	sw.unblockAll()
	b.Close()
}

func TestBufferedEmitter_UsageOverflowAsyncDrainAndClose(t *testing.T) {
	inner := newBlockingCriticalEmitter()
	b := NewBufferedEmitter(inner, 1)

	b.EmitUsage(&model.UsageEvent{RequestID: "prime-1"})
	inner.waitUsageBlocked()
	b.EmitUsage(&model.UsageEvent{RequestID: "prime-2"}) // occupies primary slot

	start := time.Now()
	b.EmitUsage(&model.UsageEvent{RequestID: "overflow-1"})
	b.EmitUsage(&model.UsageEvent{RequestID: "overflow-2"})
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("expected async overflow reroute, emit blocked for %v", elapsed)
	}

	done := make(chan struct{})
	go func() {
		b.Close()
		close(done)
	}()

	select {
	case <-done:
		t.Fatal("Close should wait for blocked usage drain to finish")
	case <-time.After(20 * time.Millisecond):
	}

	inner.unblockUsage()

	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("Close did not finish after usage drain unblocked")
	}

	if got := inner.usageCount(); got != 4 {
		t.Fatalf("expected all 4 usage events delivered, got %d", got)
	}
}

func TestBufferedEmitter_RequestOverflowAsyncDrainAndClose(t *testing.T) {
	inner := newBlockingCriticalEmitter()
	b := NewBufferedEmitter(inner, 1)

	b.EmitRequest(&model.RequestEvent{RequestID: "prime-1"})
	inner.waitRequestBlocked()
	b.EmitRequest(&model.RequestEvent{RequestID: "prime-2"})

	start := time.Now()
	b.EmitRequest(&model.RequestEvent{RequestID: "overflow-1"})
	b.EmitRequest(&model.RequestEvent{RequestID: "overflow-2"})
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("expected async overflow reroute, emit blocked for %v", elapsed)
	}

	done := make(chan struct{})
	go func() {
		b.Close()
		close(done)
	}()

	select {
	case <-done:
		t.Fatal("Close should wait for blocked request drain to finish")
	case <-time.After(20 * time.Millisecond):
	}

	inner.unblockRequest()

	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("Close did not finish after request drain unblocked")
	}

	if got := inner.requestCount(); got != 4 {
		t.Fatalf("expected all 4 request events delivered, got %d", got)
	}
}

// switchableEmitter blocks only its first EmitUsage call (simulating a slow drain
// goroutine) and processes all subsequent calls immediately.
type switchableEmitter struct {
	isBlocked chan struct{} // closed when first call enters and is blocking
	unblock   chan struct{} // closed to release the first blocked call
	once      sync.Once     // ensures isBlocked is closed exactly once
}

func newSwitchableEmitter() *switchableEmitter {
	return &switchableEmitter{
		isBlocked: make(chan struct{}),
		unblock:   make(chan struct{}),
	}
}

// waitUntilFirstCallBlocked waits until the first EmitUsage call is inside and blocking.
func (s *switchableEmitter) waitUntilFirstCallBlocked() { <-s.isBlocked }

// unblockAll releases the first blocked call.
func (s *switchableEmitter) unblockAll() {
	select {
	case <-s.unblock:
		// already closed
	default:
		close(s.unblock)
	}
}

func (s *switchableEmitter) EmitUsage(e *model.UsageEvent) {
	// Only the very first call blocks; all subsequent calls return immediately.
	blocked := false
	s.once.Do(func() {
		blocked = true
		close(s.isBlocked) // signal that we are now blocking
	})
	if blocked {
		<-s.unblock
	}
}

func (s *switchableEmitter) EmitOps(_ *model.OpsEvent) {}

type blockingCriticalEmitter struct {
	mu sync.Mutex

	usageSeen   int
	requestSeen int

	usageBlocked   chan struct{}
	usageUnblock   chan struct{}
	requestBlocked chan struct{}
	requestUnblock chan struct{}

	usageOnce   sync.Once
	requestOnce sync.Once
}

func newBlockingCriticalEmitter() *blockingCriticalEmitter {
	return &blockingCriticalEmitter{
		usageBlocked:   make(chan struct{}),
		usageUnblock:   make(chan struct{}),
		requestBlocked: make(chan struct{}),
		requestUnblock: make(chan struct{}),
	}
}

func (e *blockingCriticalEmitter) EmitUsage(_ *model.UsageEvent) {
	e.mu.Lock()
	e.usageSeen++
	e.mu.Unlock()

	blocked := false
	e.usageOnce.Do(func() {
		blocked = true
		close(e.usageBlocked)
	})
	if blocked {
		<-e.usageUnblock
	}
}

func (e *blockingCriticalEmitter) EmitOps(_ *model.OpsEvent) {}

func (e *blockingCriticalEmitter) EmitRequest(_ *model.RequestEvent) {
	e.mu.Lock()
	e.requestSeen++
	e.mu.Unlock()

	blocked := false
	e.requestOnce.Do(func() {
		blocked = true
		close(e.requestBlocked)
	})
	if blocked {
		<-e.requestUnblock
	}
}

func (e *blockingCriticalEmitter) usageCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.usageSeen
}

func (e *blockingCriticalEmitter) requestCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.requestSeen
}

func (e *blockingCriticalEmitter) waitUsageBlocked()   { <-e.usageBlocked }
func (e *blockingCriticalEmitter) waitRequestBlocked() { <-e.requestBlocked }

func (e *blockingCriticalEmitter) unblockUsage() {
	select {
	case <-e.usageUnblock:
	default:
		close(e.usageUnblock)
	}
}

func (e *blockingCriticalEmitter) unblockRequest() {
	select {
	case <-e.requestUnblock:
	default:
		close(e.requestUnblock)
	}
}
