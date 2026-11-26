package routing

import (
	"sync"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/model"
)

const (
	defaultLatencyAlpha    = 0.7             // EWMA weight for prior samples; new samples get (1-alpha)
	defaultLatencyFreshTTL = 5 * time.Minute // entries older than this are treated as cold
	maxLatencyEntries      = 4096            // soft cap to prevent unbounded growth
)

// LatencyEntry is a snapshot of an EWMA estimate for one route.
type LatencyEntry struct {
	EWMAMicros int64     // exponentially-weighted moving average, microseconds
	LastSeen   time.Time // wall-clock time of the last sample
	Samples    int64     // total samples observed (for warm-up detection)
}

// LatencyTracker records observed upstream latency per route and exposes the
// running EWMA for selectors.
//
// Scope key: provider_id|base_url|upstream_model. This matches ScopedCB's
// provider-model layer so latency tracking and circuit-breaker decisions
// align on the same routing identity.
type LatencyTracker struct {
	mu       sync.RWMutex
	entries  map[string]*LatencyEntry
	alpha    float64
	freshTTL time.Duration
	maxSize  int
	clock    gwclock.Clock
}

// NewLatencyTracker returns a tracker with default α=0.7 and 5-min freshness TTL.
func NewLatencyTracker() *LatencyTracker {
	return NewLatencyTrackerWithClock(gwclock.System{})
}

// NewLatencyTrackerWithClock returns a tracker with an injected clock.
// Nil falls back to the real wall clock.
func NewLatencyTrackerWithClock(clock gwclock.Clock) *LatencyTracker {
	if clock == nil {
		clock = gwclock.System{}
	}
	return &LatencyTracker{
		entries:  make(map[string]*LatencyEntry),
		alpha:    defaultLatencyAlpha,
		freshTTL: defaultLatencyFreshTTL,
		maxSize:  maxLatencyEntries,
		clock:    clock,
	}
}

// Record updates the EWMA for the given route with a new latency sample.
// Negative or zero latency is ignored.
func (t *LatencyTracker) Record(route model.ModelRoute, latency time.Duration) {
	if t == nil || latency <= 0 {
		return
	}
	sampleUs := latency.Microseconds()
	scope := latencyScope(route)

	t.mu.Lock()
	defer t.mu.Unlock()

	entry, ok := t.entries[scope]
	if !ok {
		// Soft cap: if we exceed the bound, drop the oldest entry. Cardinality
		// in practice is providers × models, well under maxSize.
		if len(t.entries) >= t.maxSize {
			t.evictOldestLocked()
		}
		t.entries[scope] = &LatencyEntry{
			EWMAMicros: sampleUs,
			LastSeen:   t.clock.Now(),
			Samples:    1,
		}
		return
	}
	// EWMA: new = α·old + (1-α)·sample
	entry.EWMAMicros = int64(t.alpha*float64(entry.EWMAMicros) + (1-t.alpha)*float64(sampleUs))
	entry.LastSeen = t.clock.Now()
	entry.Samples++
}

// Get returns the EWMA for a route. The bool is false if no fresh data exists.
func (t *LatencyTracker) Get(route model.ModelRoute) (LatencyEntry, bool) {
	if t == nil {
		return LatencyEntry{}, false
	}
	scope := latencyScope(route)

	t.mu.RLock()
	entry, ok := t.entries[scope]
	t.mu.RUnlock()
	if !ok {
		return LatencyEntry{}, false
	}
	if t.clock.Since(entry.LastSeen) > t.freshTTL {
		return *entry, false
	}
	return *entry, true
}

// Reset clears all latency data — used by the CI test-reset endpoint.
func (t *LatencyTracker) Reset() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.entries = make(map[string]*LatencyEntry)
	t.mu.Unlock()
}

func (t *LatencyTracker) evictOldestLocked() {
	var oldestKey string
	var oldestSeen time.Time
	for k, e := range t.entries {
		if oldestKey == "" || e.LastSeen.Before(oldestSeen) {
			oldestKey = k
			oldestSeen = e.LastSeen
		}
	}
	if oldestKey != "" {
		delete(t.entries, oldestKey)
	}
}

func latencyScope(route model.ModelRoute) string {
	return route.ProviderID + "|" + route.BaseURL + "|" + route.UpstreamName
}
