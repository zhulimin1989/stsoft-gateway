package runtime

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeWorker struct {
	name     string
	priority int
	stopped  atomic.Int32
	delay    time.Duration
}

func (f *fakeWorker) Name() string     { return f.name }
func (f *fakeWorker) StopPriority() int { return f.priority }
func (f *fakeWorker) Stop() {
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	f.stopped.Add(1)
}

// TestWorkerManager_StopOrdering verifies that workers are stopped in
// ascending StopPriority order regardless of registration order.
// Smaller priority = stopped earlier (drain producers before consumers).
func TestWorkerManager_StopOrdering(t *testing.T) {
	var (
		mu    sync.Mutex
		order []string
	)
	record := func(name string) func() {
		return func() {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
		}
	}

	mgr := NewWorkerManager()
	// Register in reverse priority order to make sure registration
	// order is irrelevant.
	mgr.Register(NewFuncWorker("subscriber", 90, record("subscriber")))
	mgr.Register(NewFuncWorker("janitor", 30, record("janitor")))
	mgr.Register(NewFuncWorker("prober", 10, record("prober")))

	mgr.Stop(5*time.Second, 1*time.Second)

	expected := []string{"prober", "janitor", "subscriber"}
	if len(order) != len(expected) {
		t.Fatalf("expected %d stops, got %d (%v)", len(expected), len(order), order)
	}
	for i, want := range expected {
		if order[i] != want {
			t.Errorf("stop[%d] = %s, want %s (full order: %v)", i, order[i], want, order)
		}
	}
}

// TestWorkerManager_PerWorkerTimeout verifies that a worker exceeding
// the per-worker timeout does not block subsequent workers from being
// stopped. Without this guarantee a single hung worker would freeze
// the whole shutdown sequence.
func TestWorkerManager_PerWorkerTimeout(t *testing.T) {
	slow := &fakeWorker{name: "slow", priority: 10, delay: 200 * time.Millisecond}
	fast := &fakeWorker{name: "fast", priority: 20}

	mgr := NewWorkerManager()
	mgr.Register(slow).Register(fast)

	start := time.Now()
	mgr.Stop(1*time.Second, 50*time.Millisecond)
	elapsed := time.Since(start)

	// fast must have been stopped despite slow exceeding its timeout.
	if fast.stopped.Load() != 1 {
		t.Errorf("fast worker should have been stopped, got count=%d", fast.stopped.Load())
	}
	// total elapsed should be bounded near the per-worker timeout, not
	// the slow worker's actual delay.
	if elapsed > 180*time.Millisecond {
		t.Errorf("total Stop took %v, expected < 180ms (per-worker timeout should have unblocked fast)", elapsed)
	}
}

// TestWorkerManager_NilWorkerIgnored ensures conditional registration
// (e.g. modelProber that may be nil when transport is missing) works
// without crashing or polluting Names().
func TestWorkerManager_NilWorkerIgnored(t *testing.T) {
	real := &fakeWorker{name: "real", priority: 10}
	mgr := NewWorkerManager().Register(nil).Register(real)
	if names := mgr.Names(); len(names) != 1 || names[0] != "real" {
		t.Fatalf("nil worker should be ignored, got Names=%v", names)
	}
	mgr.Stop(time.Second, time.Second)
	if real.stopped.Load() != 1 {
		t.Errorf("real worker not stopped, count=%d", real.stopped.Load())
	}
}

// TestWorkerManager_StableOrderForEqualPriority ensures that two workers
// with the same priority preserve registration order — important when
// callers register related workers (e.g. multiple janitors at priority
// 30) and want predictable shutdown sequence.
func TestWorkerManager_StableOrderForEqualPriority(t *testing.T) {
	var order []string
	mu := sync.Mutex{}
	record := func(name string) func() {
		return func() {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
		}
	}
	mgr := NewWorkerManager()
	mgr.Register(NewFuncWorker("a", 10, record("a")))
	mgr.Register(NewFuncWorker("b", 10, record("b")))
	mgr.Register(NewFuncWorker("c", 10, record("c")))
	mgr.Stop(time.Second, time.Second)
	expected := []string{"a", "b", "c"}
	for i := range expected {
		if order[i] != expected[i] {
			t.Errorf("stable order broken: got %v, want %v", order, expected)
			break
		}
	}
}
