package routing

import (
	"context"
	"sort"

	"github.com/tokenplatform/gateway/internal/model"
)

// LatencyModelSelector picks the route with the lowest observed EWMA upstream
// latency. Routes without fresh latency data fall through to fixed-order
// (priority ascending) selection — this avoids starving newly-added routes
// before any traffic has flowed through them.
type LatencyModelSelector struct {
	tracker *LatencyTracker
}

// NewLatencyModelSelector creates a latency-based selector backed by tracker.
// A nil tracker degrades the selector to fixed_order semantics.
func NewLatencyModelSelector(tracker *LatencyTracker) *LatencyModelSelector {
	return &LatencyModelSelector{tracker: tracker}
}

func (s *LatencyModelSelector) Name() string { return "latency" }

func (s *LatencyModelSelector) Aliases() []string { return nil }

func (s *LatencyModelSelector) Select(_ context.Context, routes []model.ModelRoute) *model.ModelRoute {
	if len(routes) == 0 {
		return nil
	}
	if len(routes) == 1 || s.tracker == nil {
		return &routes[0]
	}

	// Partition into warm (have fresh latency) and cold (no data / stale).
	type scored struct {
		route model.ModelRoute
		ewma  int64
	}
	warm := make([]scored, 0, len(routes))
	cold := make([]model.ModelRoute, 0, len(routes))
	for _, r := range routes {
		if entry, ok := s.tracker.Get(r); ok {
			warm = append(warm, scored{route: r, ewma: entry.EWMAMicros})
		} else {
			cold = append(cold, r)
		}
	}

	if len(warm) == 0 {
		// All cold: fall back to priority order so deterministic selection
		// kicks in until samples accumulate.
		sort.SliceStable(cold, func(i, j int) bool { return cold[i].Priority < cold[j].Priority })
		return &cold[0]
	}

	// Pick the lowest-EWMA warm route. Stable order on ties (input order
	// already reflects priority because the planner pre-sorts).
	sort.SliceStable(warm, func(i, j int) bool { return warm[i].ewma < warm[j].ewma })
	return &warm[0].route
}
