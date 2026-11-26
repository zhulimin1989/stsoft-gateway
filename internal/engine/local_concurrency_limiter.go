package engine

import (
	"context"
	"sync"
)

// LocalConcurrencyLimiter is a node-local in-memory concurrency cap.
//
// Unlike SimpleConcurrencyLimiter (Redis INCR/DECR, cluster-shared count),
// this implementation tracks in-flight count per-key in process memory.
// It exists to back the "protect THIS node from burst" use case at the
// platform admission gate — sharing a counter across nodes makes
// platform_cc=1000 mean "1000 concurrent across the cluster", which is
// nearly useless for shielding a single pod from a flood. Local count
// makes the cap mean "1000 concurrent on this pod".
//
// Trade-off: cluster-level fairness is lost. A 10-pod deployment with
// node_cc=1000 lets 10000 total in flight, vs a Redis-shared 1000.
// That is fine for the protection use case (the goal is "each pod
// stays alive"); use Redis-backed limiters for fairness goals (per-key
// CC across the cluster).
//
// Concurrency: a single Mutex guards the counts map. A request's
// Acquire+Release pair is two short critical sections, so contention is
// limited by request rate not request duration. Sharding would help at
// extreme QPS; not needed at v1 scale.
type LocalConcurrencyLimiter struct {
	mu     sync.Mutex
	counts map[string]int64
}

// NewLocalConcurrencyLimiter constructs a new node-local concurrency
// limiter with an empty counts map.
func NewLocalConcurrencyLimiter() *LocalConcurrencyLimiter {
	return &LocalConcurrencyLimiter{counts: make(map[string]int64)}
}

// Acquire atomically checks the in-process count for key, denies and
// returns ErrConcurrencyExceeded when the count is already at limit, or
// otherwise increments and returns the new count. A non-positive limit
// short-circuits to allow (consistent with SimpleConcurrencyLimiter).
//
// The ctx is accepted to satisfy the ConcurrencyLimiter interface but
// is not consulted — local mutex acquisition is nanosecond-scale and
// any caller-side deadline is enforced at a higher layer.
func (l *LocalConcurrencyLimiter) Acquire(_ context.Context, key string, limit int) (int64, error) {
	if limit <= 0 {
		return 0, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	cur := l.counts[key]
	if cur >= int64(limit) {
		return cur, ErrConcurrencyExceeded
	}
	cur++
	l.counts[key] = cur
	return cur, nil
}

// Release decrements the count for key. Releasing below zero is a
// no-op: it would indicate a double-release bug, but silently flooring
// at zero avoids cascading negative counts that could mask other
// problems. Returns nil; callers expecting an error are tolerated.
func (l *LocalConcurrencyLimiter) Release(_ context.Context, key string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if cnt, ok := l.counts[key]; ok && cnt > 0 {
		l.counts[key] = cnt - 1
	}
	return nil
}

// Current returns the current count for the key (test/observability).
// Returns 0 if the key is not tracked.
func (l *LocalConcurrencyLimiter) Current(key string) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.counts[key]
}
