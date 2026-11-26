package routing

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

var (
	ErrModelNotFound       = errors.New("model not found in catalog")
	ErrNoAvailableProvider = errors.New("no available provider")
)

// CandidateFilter removes unsuitable providers from the candidate list.
type CandidateFilter interface {
	Filter(routes []model.ModelRoute) []model.ModelRoute
	Name() string
}

// ModelSelector picks a provider from filtered candidates.
type ModelSelector interface {
	Select(ctx context.Context, routes []model.ModelRoute) *model.ModelRoute
	Name() string
}

// AliasedSelector is the optional extension a ModelSelector implements when
// it accepts more than one canonical name (e.g. "least_busy" and
// "least_busy_model"). RouteStrategyRegistry collects every alias at
// Register time so callers can resolve any of them with a direct map
// lookup — no switch list to keep in sync.
//
// Returning nil or an empty slice is equivalent to "no aliases beyond the
// canonical Name()".
type AliasedSelector interface {
	Aliases() []string
}

// KeySelector picks a key from available pool keys.
type KeySelector interface {
	Select(ctx context.Context, keys []model.PoolKey) *model.PoolKey
	Name() string
}

// PriorityModelSelector picks the route with the lowest priority number.
// Wire name: "priority".
type PriorityModelSelector struct{}

func (s *PriorityModelSelector) Name() string { return "priority" }

func (s *PriorityModelSelector) Aliases() []string { return nil }

func (s *PriorityModelSelector) Select(_ context.Context, routes []model.ModelRoute) *model.ModelRoute {
	if len(routes) == 0 {
		return nil
	}
	sorted := make([]model.ModelRoute, len(routes))
	copy(sorted, routes)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Priority < sorted[j].Priority })
	return &sorted[0]
}

// PriorityKeySelector picks the key with the lowest priority number.
// Wire name: "priority".
type PriorityKeySelector struct{}

func (s *PriorityKeySelector) Name() string { return "priority" }

func (s *PriorityKeySelector) Aliases() []string { return nil }

func (s *PriorityKeySelector) Select(_ context.Context, keys []model.PoolKey) *model.PoolKey {
	if len(keys) == 0 {
		return nil
	}
	sorted := make([]model.PoolKey, len(keys))
	copy(sorted, keys)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Priority < sorted[j].Priority })
	return &sorted[0]
}

// KeyCoolingChecker reports whether an upstream key is in its 429 cooling period.
// Implemented by runtime.KeyPoolState; used by DefaultPlanner to skip cooling keys.
type KeyCoolingChecker interface {
	IsKeyCooling(keyID string) bool
}

// KeyCoolingEvidenceProvider is an optional refinement of KeyCoolingChecker
// that explains WHEN cooling expires (cooldown_until + remaining_sec). Mirrors
// ScopedHealthEvidenceProvider; planner detects support via type assertion.
// Empty map when no local cooling record exists for this key.
type KeyCoolingEvidenceProvider interface {
	KeyCoolingEvidence(keyID string) map[string]any
}

// KeyCoolingRecorder records that a key received a 429 rate-limit response.
// Implemented by runtime.KeyPoolState; used by Executor to trigger cooling.
type KeyCoolingRecorder interface {
	RecordRateLimited(keyID string, cooldown time.Duration)
}

// LatencyRecorder records observed upstream latency for a route, feeding the
// LatencyModelSelector's EWMA. Implemented by *LatencyTracker.
type LatencyRecorder interface {
	Record(route model.ModelRoute, latency time.Duration)
}

