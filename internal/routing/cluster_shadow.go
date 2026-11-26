package routing

import (
	"sync"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
)

// ShadowEntry is the per-scope projection produced by buildClusterShadow
// (design doc §7.2.C). Selector reads these via ClusterShadow.Get; the puller
// publishes them via Replace.
type ShadowEntry struct {
	P50Ms          int
	P95Ms          int
	TTFBP50Ms      int
	MeanMs         int
	FailureRate    float64
	LastSeenUnixMs int64
	BoundsVersion  int
	// Fresh is computed at read time against shadow_freshness_ttl; callers
	// must not set it on Replace — InMemoryClusterShadow recomputes it.
	Fresh bool
}

// ClusterShadow is the selector-facing read view over the per-region merged
// latency shadow. The interface is intentionally small: per-scope lookup +
// scope enumeration. Selector code MUST NOT mutate; Replace is implemented
// only on concrete types and lives on the writer side.
type ClusterShadow interface {
	Get(scope Scope) (ShadowEntry, bool)
	AllScopes() []Scope
}

// NoopClusterShadow is the default implementation when shadow mode is `off`.
// Get always reports no-data so selector falls back to fixed_order semantics.
type NoopClusterShadow struct{}

func (NoopClusterShadow) Get(Scope) (ShadowEntry, bool) { return ShadowEntry{}, false }
func (NoopClusterShadow) AllScopes() []Scope            { return nil }

// InMemoryClusterShadow is the live, puller-owned implementation. Replace
// fully swaps the scope set per cycle — the puller produces a complete
// snapshot each tick, so partial-update semantics would only confuse
// callers. Fresh is recomputed against the entry's last_seen at read time.
type InMemoryClusterShadow struct {
	mu       sync.RWMutex
	entries  map[Scope]ShadowEntry
	freshTTL time.Duration
	clock    gwclock.Clock
}

// NewInMemoryClusterShadow builds an empty shadow. freshTTL governs when an
// entry's Fresh flag flips to false. Pass NewInMemoryClusterShadow(0) to
// disable freshness gating (everything reported Fresh=true).
func NewInMemoryClusterShadow(freshTTL time.Duration) *InMemoryClusterShadow {
	return &InMemoryClusterShadow{
		entries:  make(map[Scope]ShadowEntry),
		freshTTL: freshTTL,
		clock:    gwclock.System{},
	}
}

// WithClock replaces the clock for deterministic tests. Returns the receiver
// so callers can chain.
func (s *InMemoryClusterShadow) WithClock(c gwclock.Clock) *InMemoryClusterShadow {
	if c == nil {
		c = gwclock.System{}
	}
	s.clock = c
	return s
}

// Replace atomically swaps the entire scope set. Old scopes not in the new
// map are dropped — see test TestInMemoryClusterShadow_ReplaceOverwrites.
func (s *InMemoryClusterShadow) Replace(next map[Scope]ShadowEntry) {
	copied := make(map[Scope]ShadowEntry, len(next))
	for scope, entry := range next {
		// Strip the caller-provided Fresh value; it's computed at Get time
		// against the live clock + freshTTL.
		entry.Fresh = false
		copied[scope] = entry
	}
	s.mu.Lock()
	s.entries = copied
	s.mu.Unlock()
}

func (s *InMemoryClusterShadow) Get(scope Scope) (ShadowEntry, bool) {
	s.mu.RLock()
	entry, ok := s.entries[scope]
	s.mu.RUnlock()
	if !ok {
		return ShadowEntry{}, false
	}
	entry.Fresh = s.isFresh(entry.LastSeenUnixMs)
	return entry, true
}

func (s *InMemoryClusterShadow) AllScopes() []Scope {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Scope, 0, len(s.entries))
	for scope := range s.entries {
		out = append(out, scope)
	}
	return out
}

func (s *InMemoryClusterShadow) isFresh(lastSeenMs int64) bool {
	if s.freshTTL <= 0 {
		return true
	}
	now := s.clock.Now().UnixMilli()
	return now-lastSeenMs <= s.freshTTL.Milliseconds()
}
