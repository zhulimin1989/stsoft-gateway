package routing

import (
	"sync"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
)

// LatencyLocalStore is the per-pod write buffer for latency samples. Flusher
// snapshots dirty scopes, pushes to Redis, then resets — see design doc
// §6.1.A and §7.2.E.
type LatencyLocalStore interface {
	Record(scope Scope, sample Sample)
	SnapshotDirty() map[Scope]LatencySummary
	ResetDirty(scopes []Scope)
}

// scopeState holds the in-progress bucket counters for one scope.
type scopeState struct {
	totalBucketCounts        []int64
	ttfbBucketCounts         []int64
	okCount                  int64
	timeoutCount             int64
	providerFailCount        int64
	clientFailCount          int64
	streamMidDisconnectCount int64
	okLatencySumUs           int64
	lastSeenUnixMs           int64
	dirty                    bool
}

func newScopeState(bucketCount int) *scopeState {
	return &scopeState{
		totalBucketCounts: make([]int64, bucketCount),
		ttfbBucketCounts:  make([]int64, bucketCount),
	}
}

// inMemoryLocalStore is a thread-safe accumulator backed by a single mutex.
// Sharding by scope can replace this if Record contention shows up in
// profiling; for v1 a single lock keeps the implementation auditable.
type inMemoryLocalStore struct {
	mu     sync.Mutex
	scopes map[Scope]*scopeState
	bounds []int
	clock  gwclock.Clock
}

// NewLatencyLocalStore returns an in-memory local store using v1 bounds and
// the real wall clock. Use NewLatencyLocalStoreWithClock for deterministic
// tests.
func NewLatencyLocalStore() LatencyLocalStore {
	return NewLatencyLocalStoreWithClock(gwclock.System{})
}

// NewLatencyLocalStoreWithClock injects a clock; nil falls back to the real
// wall clock so callers don't accidentally produce zero timestamps.
func NewLatencyLocalStoreWithClock(c gwclock.Clock) LatencyLocalStore {
	if c == nil {
		c = gwclock.System{}
	}
	return &inMemoryLocalStore{
		scopes: make(map[Scope]*scopeState),
		bounds: BucketBoundsV1Ms(),
		clock:  c,
	}
}

func (s *inMemoryLocalStore) Record(scope Scope, sample Sample) {
	s.mu.Lock()
	defer s.mu.Unlock()

	state, ok := s.scopes[scope]
	if !ok {
		state = newScopeState(len(s.bounds) + 1)
		s.scopes[scope] = state
	}

	switch sample.Class {
	case SampleOK:
		idx := BucketIndexForMs(s.bounds, sample.LatencyMs)
		state.totalBucketCounts[idx]++
		state.okCount++
		state.okLatencySumUs += sample.LatencyMs * 1000
		if sample.TTFBMs > 0 {
			tidx := BucketIndexForMs(s.bounds, sample.TTFBMs)
			state.ttfbBucketCounts[tidx]++
		}
	case SampleTimeout:
		state.timeoutCount++
	case SampleProviderFail:
		state.providerFailCount++
		if sample.TTFBMs > 0 {
			tidx := BucketIndexForMs(s.bounds, sample.TTFBMs)
			state.ttfbBucketCounts[tidx]++
		}
	case SampleClientFail:
		state.clientFailCount++
	case SampleStreamStartDisconnect:
		// Per §6.7, stream_start folds into provider_fail counter and produces
		// no usable TTFB / total.
		state.providerFailCount++
	case SampleStreamMidDisconnect:
		state.streamMidDisconnectCount++
		if sample.TTFBMs > 0 {
			tidx := BucketIndexForMs(s.bounds, sample.TTFBMs)
			state.ttfbBucketCounts[tidx]++
		}
	}

	state.lastSeenUnixMs = s.clock.Now().UnixMilli()
	state.dirty = true
}

func (s *inMemoryLocalStore) SnapshotDirty() map[Scope]LatencySummary {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make(map[Scope]LatencySummary, len(s.scopes))
	for scope, state := range s.scopes {
		if !state.dirty {
			continue
		}
		out[scope] = s.toSummaryLocked(scope, state)
	}
	return out
}

func (s *inMemoryLocalStore) ResetDirty(scopes []Scope) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, scope := range scopes {
		state, ok := s.scopes[scope]
		if !ok {
			continue
		}
		// Zero the counters but keep the scope key so subsequent Records hit
		// the same map slot. dirty=false because the flusher just published
		// these values.
		for i := range state.totalBucketCounts {
			state.totalBucketCounts[i] = 0
		}
		for i := range state.ttfbBucketCounts {
			state.ttfbBucketCounts[i] = 0
		}
		state.okCount = 0
		state.timeoutCount = 0
		state.providerFailCount = 0
		state.clientFailCount = 0
		state.streamMidDisconnectCount = 0
		state.okLatencySumUs = 0
		state.dirty = false
	}
}

// toSummaryLocked builds a defensive copy of the scope state. Callers may
// mutate the returned summary without affecting the store — slices are fresh.
// Must be called with s.mu held.
func (s *inMemoryLocalStore) toSummaryLocked(scope Scope, state *scopeState) LatencySummary {
	totalCopy := make([]int64, len(state.totalBucketCounts))
	copy(totalCopy, state.totalBucketCounts)
	ttfbCopy := make([]int64, len(state.ttfbBucketCounts))
	copy(ttfbCopy, state.ttfbBucketCounts)
	boundsCopy := make([]int, len(s.bounds))
	copy(boundsCopy, s.bounds)

	return LatencySummary{
		Version:                  LatencySummaryVersion,
		BoundsVersion:            BoundsVersionV1,
		ProviderID:               scope.ProviderID,
		BaseURL:                  scope.BaseURL,
		UpstreamModel:            scope.UpstreamModel,
		BucketBoundsMs:           boundsCopy,
		TotalBucketCounts:        totalCopy,
		TTFBBucketCounts:         ttfbCopy,
		OKCount:                  state.okCount,
		TimeoutCount:             state.timeoutCount,
		ProviderFailCount:        state.providerFailCount,
		ClientFailCount:          state.clientFailCount,
		StreamMidDisconnectCount: state.streamMidDisconnectCount,
		OKLatencySumUs:           state.okLatencySumUs,
		LastSeenUnixMs:           state.lastSeenUnixMs,
	}
}
