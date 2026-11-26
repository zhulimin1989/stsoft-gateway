package routing

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPeriodicWorker_StopBeforeStartIsSafe(t *testing.T) {
	w := NewPeriodicWorker("test", 100, 5*time.Second, func(context.Context) error { return nil })
	w.Stop() // no panic, no deadlock
}

func TestPeriodicWorker_StopBeforeFirstTickReturnsImmediately(t *testing.T) {
	var calls int32
	w := NewPeriodicWorker("test", 100, 1*time.Hour, func(context.Context) error {
		atomic.AddInt32(&calls, 1)
		return nil
	})
	w.Start(context.Background())
	w.Stop()
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatalf("worker fired before its long interval, got %d calls", calls)
	}
}

func TestPeriodicWorker_StartRunsTickFn(t *testing.T) {
	var (
		mu    sync.Mutex
		count int
		done  = make(chan struct{}, 1)
	)
	w := NewPeriodicWorker("test", 100, 5*time.Millisecond, func(context.Context) error {
		mu.Lock()
		count++
		c := count
		mu.Unlock()
		if c == 1 {
			// signal the test once we've seen one tick
			select {
			case done <- struct{}{}:
			default:
			}
		}
		return nil
	})
	w.Start(context.Background())
	defer w.Stop()
	select {
	case <-done:
		// success
	case <-time.After(time.Second):
		t.Fatal("worker did not fire within 1s")
	}
}

func TestPeriodicWorker_NameAndPriority(t *testing.T) {
	w := NewPeriodicWorker("flusher", 42, time.Second, func(context.Context) error { return nil })
	if w.Name() != "flusher" {
		t.Fatalf("Name = %q, want flusher", w.Name())
	}
	if w.StopPriority() != 42 {
		t.Fatalf("StopPriority = %d, want 42", w.StopPriority())
	}
}

func TestPeriodicWorker_StopIdempotent(t *testing.T) {
	w := NewPeriodicWorker("test", 0, time.Second, func(context.Context) error { return nil })
	w.Start(context.Background())
	w.Stop()
	w.Stop() // must not panic or deadlock
}
