package dispatch

import (
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
)

func nowMillis() int64 { return time.Now().UnixMilli() }

// PostProcessPool runs eventually-consistent best-effort tasks (TPM correction,
// metrics, idempotency cache write) on a fixed worker pool with a bounded
// queue. This replaces the previous "every request spawns one goroutine"
// pattern, which had no upper bound on concurrency and could amplify any
// downstream slowdown (Redis stall, metrics backpressure) into runaway
// goroutine accumulation.
//
// Tasks submitted to a full queue are dropped — these are observability /
// idempotency hints, not correctness-critical paths. Drop counts are tracked
// for monitoring.
type PostProcessPool struct {
	queue       chan func()
	workers     int
	wg          sync.WaitGroup
	stopOnce    sync.Once
	stopped     atomic.Bool
	dropped     atomic.Int64
	dropLogTsMs atomic.Int64 // throttle for "queue full" warnings
}

// NewPostProcessPool starts `workers` goroutines draining `queueSize` slots.
// queueSize must be > 0; workers must be > 0.
func NewPostProcessPool(workers, queueSize int) *PostProcessPool {
	if workers < 1 {
		workers = 1
	}
	if queueSize < 1 {
		queueSize = 1
	}
	p := &PostProcessPool{
		queue:   make(chan func(), queueSize),
		workers: workers,
	}
	for i := 0; i < workers; i++ {
		p.wg.Add(1)
		go p.run()
	}
	return p
}

func (p *PostProcessPool) run() {
	defer p.wg.Done()
	for task := range p.queue {
		p.exec(task)
	}
}

func (p *PostProcessPool) exec(task func()) {
	defer func() {
		if err := recover(); err != nil {
			slog.Error("post_process_pool task panic",
				"panic_value", err,
				"stack_trace", string(debug.Stack()),
			)
		}
	}()
	task()
}

// Submit enqueues task. Returns false if the queue is full (task dropped) or
// the pool has been stopped. Callers should treat false as "best-effort path
// shed under load" — never as a request-blocking error.
//
// requestID is the gateway-internal correlation id; clientRequestID is the
// caller-supplied X-Client-Request-ID (empty when caller didn't send one).
// Both are stamped on the "queue full" overflow warning so an operator who
// only knows the caller-supplied id can still find the drop event.
func (p *PostProcessPool) Submit(task func(), requestID, clientRequestID, keyID string) bool {
	if p == nil || p.stopped.Load() {
		return false
	}
	select {
	case p.queue <- task:
		return true
	default:
		n := p.dropped.Add(1)
		// Throttle the warning so a sustained-overload burst doesn't make
		// the warn log itself part of the load.
		now := nowMillis()
		prev := p.dropLogTsMs.Load()
		if (n == 1 || n%1000 == 0) && now-prev >= 1000 {
			p.dropLogTsMs.Store(now)
			slog.Warn("post_process_pool queue full, task dropped",
				"request_id", requestID,
				"client_request_id", clientRequestID,
				"key_id", keyID,
				"queue_size", cap(p.queue),
				"workers", p.workers,
				"total_dropped", n)
		}
		return false
	}
}

// DroppedCount returns the cumulative number of tasks that overflowed the
// queue. Exported for monitoring / metrics integration.
func (p *PostProcessPool) DroppedCount() int64 {
	return p.dropped.Load()
}

// Stop signals workers to drain remaining tasks then exit. Safe to call
// multiple times.
func (p *PostProcessPool) Stop() {
	if p == nil {
		return
	}
	p.stopOnce.Do(func() {
		p.stopped.Store(true)
		close(p.queue)
	})
	p.wg.Wait()
}
