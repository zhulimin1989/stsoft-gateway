package runtime

import (
	"log/slog"
	"sort"
	"sync"
	"time"
)

// BackgroundWorker is the contract for any long-lived goroutine the
// gateway needs to coordinate during shutdown. Implementations are
// expected to start themselves on construction (or via their own Start
// method) and only need to expose enough surface for orderly stop.
//
// Stop must be safe to call exactly once during shutdown. It should
// return when the worker has fully drained — the manager schedules
// it inside a deadline-bounded select so a hung Stop will be reported
// rather than blocking the rest of the shutdown sequence.
type BackgroundWorker interface {
	// Name identifies the worker in logs and diagnostics.
	Name() string

	// Stop performs a graceful shutdown. Implementations should respect
	// any context cancellation that was already issued by the caller.
	Stop()

	// StopPriority controls the order in which workers are stopped:
	// smaller numbers stop first. Use it to express dependency edges
	// (e.g. drain producers before consumers, dependent services before
	// shared infrastructure).
	StopPriority() int
}

// WorkerManager keeps a registry of BackgroundWorkers and shuts them
// down in priority order. It does NOT start workers — callers continue
// to use each worker's native Start API. The manager only owns shutdown
// orchestration.
//
// This avoids the prior pattern where main.go's defer block hand-rolled
// the stop sequence: adding a new worker (e.g. the future PG calibration
// worker) is now a single Register call.
type WorkerManager struct {
	mu      sync.Mutex
	workers []BackgroundWorker
}

// NewWorkerManager returns an empty manager.
func NewWorkerManager() *WorkerManager {
	return &WorkerManager{}
}

// Register adds a worker. Nil workers are silently ignored so callers
// can register conditionally without branching at every call site.
func (m *WorkerManager) Register(w BackgroundWorker) *WorkerManager {
	if w == nil {
		return m
	}
	m.mu.Lock()
	m.workers = append(m.workers, w)
	m.mu.Unlock()
	return m
}

// Names returns the registered workers in registration order. Useful
// for diagnostics and tests.
func (m *WorkerManager) Names() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.workers))
	for i, w := range m.workers {
		out[i] = w.Name()
	}
	return out
}

// Stop runs Stop on every worker in StopPriority-ascending order.
// Each worker gets perWorkerTimeout to complete; if it does not, the
// manager logs a warning and moves on so a single hung worker does not
// block the entire shutdown.
//
// totalTimeout caps the whole sequence — once the deadline passes the
// manager skips remaining workers (logging which ones were abandoned).
// A zero or negative totalTimeout disables the global cap; a zero
// perWorkerTimeout disables the per-worker cap.
func (m *WorkerManager) Stop(totalTimeout, perWorkerTimeout time.Duration) {
	m.mu.Lock()
	sorted := make([]BackgroundWorker, len(m.workers))
	copy(sorted, m.workers)
	m.mu.Unlock()

	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].StopPriority() < sorted[j].StopPriority()
	})

	var deadline time.Time
	if totalTimeout > 0 {
		deadline = time.Now().Add(totalTimeout)
	}

	for _, w := range sorted {
		if !deadline.IsZero() && time.Now().After(deadline) {
			slog.Warn("worker manager total timeout exceeded, skipping remaining stops",
				"abandoned", w.Name())
			return
		}
		stopWorkerWithTimeout(w, perWorkerTimeout)
	}
}

func stopWorkerWithTimeout(w BackgroundWorker, perWorkerTimeout time.Duration) {
	start := time.Now()
	if perWorkerTimeout <= 0 {
		w.Stop()
		slog.Info("worker stopped", "name", w.Name(), "elapsed", time.Since(start).String())
		return
	}
	done := make(chan struct{})
	go func() {
		w.Stop()
		close(done)
	}()
	select {
	case <-done:
		slog.Info("worker stopped", "name", w.Name(), "elapsed", time.Since(start).String())
	case <-time.After(perWorkerTimeout):
		slog.Warn("worker stop timeout, continuing anyway",
			"name", w.Name(), "timeout", perWorkerTimeout.String())
	}
}

// FuncWorker is a thin adapter that turns any existing type with a
// stop/wait method into a BackgroundWorker. Use this to enroll legacy
// workers (ConfigSubscriber.Wait, LeaseJanitor.Stop, etc.) in a
// WorkerManager without modifying their source.
type FuncWorker struct {
	name     string
	priority int
	stop     func()
}

// NewFuncWorker constructs a FuncWorker. stop must be non-nil; nil
// stops would skip the worker silently which masks shutdown bugs.
func NewFuncWorker(name string, priority int, stop func()) *FuncWorker {
	if stop == nil {
		stop = func() {}
	}
	return &FuncWorker{name: name, priority: priority, stop: stop}
}

func (f *FuncWorker) Name() string     { return f.name }
func (f *FuncWorker) StopPriority() int { return f.priority }
func (f *FuncWorker) Stop()             { f.stop() }
