package dispatch

import (
	"sync/atomic"
	"testing"
	"time"
)

// AUDIT [C][1] regression. The post_process_pool's `exec` already has
// recover() (added in earlier work), but no test verified the contract:
// a panicking task must NOT take down the worker, and SIBLING tasks
// queued after the panic must still execute.
//
// Without this regression test, a refactor could remove the recover
// (or the per-task wrapper) and the bug would only show up in production
// — TPM correction, idempotency cache writes, and metrics would silently
// stop firing the first time a downstream Redis call panicked.

func TestPostProcessPool_TaskPanic_WorkerSurvives(t *testing.T) {
	const queueSize = 8
	pool := NewPostProcessPool(1, queueSize) // single worker for determinism
	defer pool.Stop()

	var (
		panickedRan  atomic.Int64
		survivorsRan atomic.Int64
		done         = make(chan struct{}, 10)
	)

	// Task 1: panic.
	pool.Submit(func() {
		panickedRan.Add(1)
		panic("simulated task panic")
	}, "req-panic", "client-panic", "")

	// Tasks 2..6: must still run.
	for i := 0; i < 5; i++ {
		pool.Submit(func() {
			survivorsRan.Add(1)
			done <- struct{}{}
		}, "req-survivor", "", "")
	}

	// Wait for all 5 survivor tasks to land.
	timeout := time.After(2 * time.Second)
	for got := int64(0); got < 5; got = survivorsRan.Load() {
		select {
		case <-done:
		case <-timeout:
			t.Fatalf("worker did not survive panic; ran %d/5 survivors (panicked=%d)",
				survivorsRan.Load(), panickedRan.Load())
		}
	}
	if panickedRan.Load() != 1 {
		t.Fatalf("expected panicked task to run once, got %d", panickedRan.Load())
	}
	if survivorsRan.Load() != 5 {
		t.Fatalf("expected 5 survivor tasks to run, got %d", survivorsRan.Load())
	}
}

func TestPostProcessPool_RepeatedPanics_PoolStaysHealthy(t *testing.T) {
	// Even with sustained panics (every task panics), the pool's drop
	// counter should not increment from worker death — only from queue
	// saturation. This guards against the failure mode where the worker
	// silently dies after the first panic and subsequent Submits drop
	// because the queue fills with no consumer.
	pool := NewPostProcessPool(2, 4)
	defer pool.Stop()

	const totalTasks = 20
	var ran atomic.Int64
	for i := 0; i < totalTasks; i++ {
		pool.Submit(func() {
			ran.Add(1)
			panic("always panics")
		}, "req-keep-panicking", "", "")
		// small pause so the queue drains between submits and we don't
		// see queue-saturation drops dominating the test.
		time.Sleep(2 * time.Millisecond)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ran.Load() >= totalTasks {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := ran.Load(); got != totalTasks {
		t.Fatalf("workers should keep processing after panics; ran %d/%d. DroppedCount=%d",
			got, totalTasks, pool.DroppedCount())
	}
}

func TestPostProcessPool_Stop_AfterRepeatedPanics_Joins(t *testing.T) {
	// Stop() must still join cleanly even if every task panicked. If
	// recover were missing, workers would die without close(p.wg.Done)
	// and Stop's wg.Wait would hang.
	pool := NewPostProcessPool(2, 4)
	for i := 0; i < 5; i++ {
		pool.Submit(func() {
			panic("die")
		}, "req", "", "")
	}
	time.Sleep(30 * time.Millisecond) // let tasks land

	done := make(chan struct{})
	go func() {
		pool.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop() hung after recovered panics — worker may have died without wg.Done")
	}
}
