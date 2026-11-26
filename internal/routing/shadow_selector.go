package routing

import (
	"context"
	"math/rand"
	"sort"
	"sync"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// RouteHealthChecker tells the selector whether a route is healthy at the
// route level (CB Closed / HalfOpen). Implemented by *runtime.ScopedCB via
// IsRouteHealthy(r).
type RouteHealthChecker interface {
	IsRouteHealthy(r model.ModelRoute) bool
}

// OverrideLookup supplies override decisions. Implementations consult an
// override cache backed by Redis `gw:routing:overrides`.
//
//   - MatchHardOverride: if any candidate has a hard pin in effect, return
//     that pinned route and ok=true. The selector bypasses CB / shadow.
//   - MatchSoftOverrideFilter: returns the candidate list with soft-disabled
//     entries removed. CB and shadow still apply on the remainder.
type OverrideLookup interface {
	MatchHardOverride(modelAlias string, candidates []model.ModelRoute) (model.ModelRoute, bool)
	MatchSoftOverrideFilter(modelAlias string, candidates []model.ModelRoute) []model.ModelRoute
}

// NoopOverrideLookup is the default when the override cache hasn't been
// wired yet (T31a → T31b). All routes pass through unchanged.
type NoopOverrideLookup struct{}

func (NoopOverrideLookup) MatchHardOverride(string, []model.ModelRoute) (model.ModelRoute, bool) {
	return model.ModelRoute{}, false
}
func (NoopOverrideLookup) MatchSoftOverrideFilter(_ string, c []model.ModelRoute) []model.ModelRoute {
	return c
}

// RngFunc abstracts integer randomness so tests can swap in a deterministic
// stream. Production wires *rand.Rand via the default constructor.
//
// Thread-safety contract: implementations MUST be safe for concurrent
// Intn calls. ShadowSelector relies on the RngFunc for serialisation
// rather than guarding callers with its own mutex (that was the #51-3
// / #61 double-lock site — author's original intent was always
// per-RngFunc locking, see newDefaultRng comment). Production uses
// mutexRng which wraps *rand.Rand under sync.Mutex. Tests that
// construct a non-thread-safe RngFunc MUST avoid concurrent Select
// calls on the resulting selector.
type RngFunc interface {
	Intn(n int) int
}

// ShadowSelectorConfig captures the tunable knobs documented in §6.3.2.
type ShadowSelectorConfig struct {
	// BufferRatio is the fraction above best_p50 within which other warm
	// candidates are eligible for random selection. 0.15 = ±15% of best.
	// Zero falls back to 0.15 to keep behavior sane when callers forget
	// to set it.
	BufferRatio float64

	// LatencySLOCeilingMs excludes any candidate whose p50 exceeds it,
	// even if it's within BufferRatio. Zero means no ceiling.
	LatencySLOCeilingMs int

	// Rng is the random source for buffer selection. Nil falls back to a
	// process-wide *rand.Rand seeded once at construction.
	Rng RngFunc
}

// shadowSelectorAliasResolver lets the selector know which model_alias
// owns the current request. The selector forwards this to the override
// lookup. Wired in T31 by the planner; tests pass "" and rely on test
// overrides that ignore alias.
type shadowSelectorAliasResolver interface {
	CurrentAlias(ctx context.Context) string
}

type contextKey int

const aliasContextKey contextKey = 1

// WithModelAlias attaches the resolved logical model name to the context so
// the selector can pass it to the override lookup without changing the
// ModelSelector interface signature.
func WithModelAlias(ctx context.Context, alias string) context.Context {
	return context.WithValue(ctx, aliasContextKey, alias)
}

// AliasFromContext extracts the alias deposited by WithModelAlias. Empty
// string when not set.
func AliasFromContext(ctx context.Context) string {
	v, _ := ctx.Value(aliasContextKey).(string)
	return v
}

// ShadowSelector implements §6.3.3 selector pseudocode on top of
// ClusterShadow + RouteHealthChecker + OverrideLookup. It satisfies the
// existing ModelSelector / AliasedSelector contract so it can drop into
// the planner registry under the "latency" strategy name.
type ShadowSelector struct {
	shadow   ClusterShadow
	health   RouteHealthChecker
	override OverrideLookup
	audit    DecisionAuditEmitter
	cfg      ShadowSelectorConfig

	// rng is the random source for buffer-eligible selection. Must be
	// thread-safe per the RngFunc contract — ShadowSelector itself
	// does NOT serialise calls (pre-cleanup it did, which double-
	// locked against mutexRng's own internal lock; see #51-3 / #61).
	rng RngFunc
}

// NewShadowSelector returns a configured selector. health may be nil
// (treated as "everything healthy"); override / audit are required.
func NewShadowSelector(shadow ClusterShadow, health RouteHealthChecker, override OverrideLookup, audit DecisionAuditEmitter, cfg ShadowSelectorConfig) *ShadowSelector {
	if cfg.BufferRatio <= 0 {
		cfg.BufferRatio = 0.15
	}
	if override == nil {
		override = NoopOverrideLookup{}
	}
	if audit == nil {
		audit = NoopDecisionAuditEmitter{}
	}
	rng := cfg.Rng
	if rng == nil {
		rng = newDefaultRng()
	}
	return &ShadowSelector{
		shadow:   shadow,
		health:   health,
		override: override,
		audit:    audit,
		cfg:      cfg,
		rng:      rng,
	}
}

// Name claims the "latency" strategy slot — the existing planner registry
// looks up strategies by string, and ShadowSelector replaces the legacy
// LatencyModelSelector when shadow mode is enforce.
func (s *ShadowSelector) Name() string { return "latency" }

// Aliases matches the legacy LatencyModelSelector so older RouteConfigs
// continue to resolve to this implementation after cutover.
func (s *ShadowSelector) Aliases() []string {
	return []string{"latency_first", "latency_model"}
}

// Select runs the §6.3.3 pseudocode. Returns nil when no candidate survives
// filtering — the planner is expected to surface this as a no-route error.
func (s *ShadowSelector) Select(ctx context.Context, routes []model.ModelRoute) *model.ModelRoute {
	if len(routes) == 0 {
		return nil
	}
	alias := AliasFromContext(ctx)
	audit := DecisionAudit{
		Candidates:     routes,
		CandidateState: map[string]CandidateState{},
	}

	// Step 2a: hard override. Bypasses CB / shadow entirely.
	if pinned, ok := s.override.MatchHardOverride(alias, routes); ok {
		audit.Chosen = pinned
		audit.ReasonCode = "hard_override"
		audit.OverrideMatch = ScopeKey(Scope{ProviderID: pinned.ProviderID, BaseURL: pinned.BaseURL, UpstreamModel: pinned.UpstreamName})
		s.emit(ctx, audit, routes)
		return &pinned
	}

	// Step 2b: soft override filter — CB / shadow still apply on remainder.
	candidates := s.override.MatchSoftOverrideFilter(alias, routes)
	if len(candidates) == 0 {
		audit.ReasonCode = "no_candidates"
		s.emit(ctx, audit, routes)
		return nil
	}

	// Step 3: route-level CB filter.
	if s.health != nil {
		filtered := make([]model.ModelRoute, 0, len(candidates))
		for _, r := range candidates {
			if s.health.IsRouteHealthy(r) {
				filtered = append(filtered, r)
			}
		}
		candidates = filtered
	}
	if len(candidates) == 0 {
		audit.ReasonCode = "no_candidates"
		s.emit(ctx, audit, routes)
		return nil
	}

	// Step 5–6: read ClusterShadow and partition warm/cold.
	type scored struct {
		route model.ModelRoute
		entry ShadowEntry
	}
	warm := make([]scored, 0, len(candidates))
	cold := make([]model.ModelRoute, 0, len(candidates))
	for _, r := range candidates {
		scope := Scope{ProviderID: r.ProviderID, BaseURL: r.BaseURL, UpstreamModel: r.UpstreamName}
		state := CandidateState{Scope: scope}
		if s.shadow != nil {
			if e, ok := s.shadow.Get(scope); ok {
				state.P50Ms = e.P50Ms
				state.P95Ms = e.P95Ms
				if e.Fresh {
					state.Warm = true
					warm = append(warm, scored{route: r, entry: e})
				} else {
					cold = append(cold, r)
				}
			} else {
				cold = append(cold, r)
			}
		} else {
			cold = append(cold, r)
		}
		audit.CandidateState[ScopeKey(scope)] = state
	}

	// Step 6 fallback: every candidate is cold → static priority.
	if len(warm) == 0 {
		sort.SliceStable(cold, func(i, j int) bool { return cold[i].Priority < cold[j].Priority })
		chosen := cold[0]
		audit.Chosen = chosen
		audit.ReasonCode = "priority_fallback_all_cold"
		s.emit(ctx, audit, routes)
		return &chosen
	}

	// Step 7: warm sort by p50 ascending, priority as tiebreaker.
	sort.SliceStable(warm, func(i, j int) bool {
		if warm[i].entry.P50Ms != warm[j].entry.P50Ms {
			return warm[i].entry.P50Ms < warm[j].entry.P50Ms
		}
		return warm[i].route.Priority < warm[j].route.Priority
	})
	best := warm[0].entry.P50Ms
	bufferMax := int(float64(best) * (1.0 + s.cfg.BufferRatio))

	// Step 8–9: apply ceiling and buffer to build eligible random pool.
	eligible := make([]model.ModelRoute, 0, len(warm))
	for _, item := range warm {
		if s.cfg.LatencySLOCeilingMs > 0 && item.entry.P50Ms > s.cfg.LatencySLOCeilingMs {
			continue
		}
		if item.entry.P50Ms <= bufferMax {
			eligible = append(eligible, item.route)
		}
	}

	if len(eligible) > 0 {
		var idx int
		if len(eligible) == 1 {
			idx = 0
		} else {
			// RngFunc carries its own thread-safety guarantee (mutexRng
			// in production); no external lock — see #51-3 / #61.
			idx = s.rng.Intn(len(eligible))
		}
		chosen := eligible[idx]
		audit.Chosen = chosen
		audit.BufferCandidates = eligible
		audit.ReasonCode = "auto_latency_buffer"
		s.emit(ctx, audit, routes)
		return &chosen
	}

	// Step 9 fallback: every warm candidate exceeded the ceiling. Return
	// the lowest-p50 warm anyway — capping is meant to bias, not crash.
	chosen := warm[0].route
	audit.Chosen = chosen
	audit.ReasonCode = "auto_latency_best_only"
	s.emit(ctx, audit, routes)
	return &chosen
}

func (s *ShadowSelector) emit(ctx context.Context, a DecisionAudit, _ []model.ModelRoute) {
	if s.audit == nil {
		return
	}
	s.audit.Emit(ctx, a)
}

// newDefaultRng returns a *rand.Rand seeded once at construction. The
// global rand.Intn would also work, but locking against rand's internal
// state mutex shows up under contention. A per-selector Rand+sync.Mutex
// keeps things predictable.
func newDefaultRng() RngFunc {
	src := rand.NewSource(time.Now().UnixNano())
	return &mutexRng{r: rand.New(src)}
}

type mutexRng struct {
	mu sync.Mutex
	r  *rand.Rand
}

func (m *mutexRng) Intn(n int) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.r.Intn(n)
}
