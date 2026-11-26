package routing

import (
	"context"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"
)

// TickFn is the unit of work a PeriodicWorker performs on each tick.
// Errors are logged but do not stop the worker — flusher / puller want
// to keep retrying on transient Redis failures.
type TickFn func(ctx context.Context) error

// PeriodicWorker runs a TickFn on a fixed interval until Stop is called.
// Designed to satisfy runtime.BackgroundWorker so it can be registered
// with the project's existing WorkerManager (see cmd/gateway/wire_runtime.go).
type PeriodicWorker struct {
	name     string
	priority int
	interval time.Duration
	tick     TickFn

	mu       sync.Mutex
	started  bool
	stopped  bool
	stopCh   chan struct{}
	doneCh   chan struct{}
	cancel   context.CancelFunc
}

// NewPeriodicWorker constructs a worker. The TickFn runs on tick intervals
// starting one interval after Start (the worker does NOT fire at t=0; the
// bootstrap pull is the caller's responsibility).
func NewPeriodicWorker(name string, priority int, interval time.Duration, fn TickFn) *PeriodicWorker {
	return &PeriodicWorker{
		name:     name,
		priority: priority,
		interval: interval,
		tick:     fn,
	}
}

// Start spawns the background goroutine. Subsequent Start calls are no-ops
// so callers can safely re-invoke during wiring.
func (w *PeriodicWorker) Start(parent context.Context) {
	w.mu.Lock()
	if w.started || w.stopped {
		w.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	w.cancel = cancel
	w.stopCh = make(chan struct{})
	w.doneCh = make(chan struct{})
	w.started = true
	w.mu.Unlock()

	go func() {
		defer close(w.doneCh)
		ticker := time.NewTicker(w.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-w.stopCh:
				return
			case <-ticker.C:
				w.runTickSafely(ctx)
			}
		}
	}()
}

// runTickSafely invokes the user-supplied tick function while recovering
// any panic so the worker goroutine survives and the next tick runs.
//
// 2026-05-24 audit [A][2]: without this guard, a single nil-deref in the
// tick body silently killed the worker goroutine; config_subscriber /
// periodic_refresh / janitor workers stopped updating, and the gateway
// silently degraded onto stale data. Recovery here is the same defense
// pattern as observe.recoverDrainPanic and dispatch.post_process_pool.exec.
func (w *PeriodicWorker) runTickSafely(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("periodic worker tick panic recovered; worker continues",
				"name", w.name,
				"panic_value", r,
				"stack_trace", string(debug.Stack()),
			)
		}
	}()
	if err := w.tick(ctx); err != nil {
		slog.Warn("periodic worker tick error",
			"name", w.name, "error", err.Error())
	}
}

// Stop signals the goroutine to exit and waits for it. Safe to call
// multiple times; safe to call before Start.
func (w *PeriodicWorker) Stop() {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return
	}
	w.stopped = true
	if !w.started {
		w.mu.Unlock()
		return
	}
	if w.cancel != nil {
		w.cancel()
	}
	if w.stopCh != nil {
		close(w.stopCh)
	}
	doneCh := w.doneCh
	w.mu.Unlock()
	if doneCh != nil {
		<-doneCh
	}
}

// Name returns the worker name for diagnostics. Satisfies the
// runtime.BackgroundWorker contract.
func (w *PeriodicWorker) Name() string { return w.name }

// StopPriority returns the shutdown priority. Satisfies
// runtime.BackgroundWorker. Lower = stopped earlier.
func (w *PeriodicWorker) StopPriority() int { return w.priority }
