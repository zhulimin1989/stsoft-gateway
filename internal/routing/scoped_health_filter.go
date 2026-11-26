package routing

import "github.com/tokenplatform/gateway/internal/model"

// ScopedHealthChecker checks route-level and key-level circuit breaker health.
// Implemented by runtime.ScopedCB; defined here to avoid a routing→runtime import cycle.
type ScopedHealthChecker interface {
	// IsRouteHealthy checks provider-model and provider-endpoint CB scopes.
	// Called by ScopedHealthFilter.Filter() — operates on a ModelRoute without needing a key.
	IsRouteHealthy(route model.ModelRoute) bool
	// IsKeyHealthy checks key-route and account-model CB scopes.
	// Called by DefaultPlanner's key-selection loop.
	IsKeyHealthy(route model.ModelRoute, key model.PoolKey) bool
}

// ScopedHealthEvidenceProvider is an optional refinement of
// ScopedHealthChecker that explains WHY a key was deemed unhealthy.
// Returned map carries cb_last_upstream_status / cb_last_upstream_err /
// cb_last_error_class / cb_last_failure_age_sec etc. — populated by the
// CB layer that observed the failure (runtime.ScopedCB). Empty map (not
// nil) when no local snapshot exists (e.g. cross-instance Redis mirror
// trip — the OTHER instance recorded evidence; grep all instance logs).
//
// Planner detects support via type assertion so legacy / mock checkers
// without evidence don't have to implement it.
type ScopedHealthEvidenceProvider interface {
	KeyHealthEvidence(route model.ModelRoute, key model.PoolKey) map[string]any
}

// ScopedHealthFilter is a CandidateFilter backed by a ScopedHealthChecker.
// It removes routes whose provider-model or provider-endpoint CB is Open.
// Key-level checks (key-route, account-model scopes) happen inside DefaultPlanner.Plan().
type ScopedHealthFilter struct {
	checker ScopedHealthChecker
}

// NewScopedHealthFilter creates a ScopedHealthFilter backed by the given ScopedHealthChecker.
func NewScopedHealthFilter(checker ScopedHealthChecker) *ScopedHealthFilter {
	return &ScopedHealthFilter{checker: checker}
}

func (f *ScopedHealthFilter) Name() string { return "scoped_health_filter" }

func (f *ScopedHealthFilter) Filter(routes []model.ModelRoute) []model.ModelRoute {
	var result []model.ModelRoute
	for _, r := range routes {
		if f.checker.IsRouteHealthy(r) {
			result = append(result, r)
		}
	}
	return result
}
