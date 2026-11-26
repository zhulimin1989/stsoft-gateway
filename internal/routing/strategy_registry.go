package routing

import (
	"context"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

// RouteStrategyRegistry resolves a strategy name to a concrete selector.
// This keeps strategy selection out of planner control flow.
type RouteStrategyRegistry struct {
	strategies map[string]ModelSelector
}

func NewRouteStrategyRegistry(selectors ...ModelSelector) *RouteStrategyRegistry {
	reg := &RouteStrategyRegistry{strategies: make(map[string]ModelSelector)}
	reg.Register(&PriorityModelSelector{})
	reg.Register(&WeightModelSelector{})
	reg.Register(&SliceOrderSelector{})
	for _, selector := range selectors {
		reg.Register(selector)
	}
	return reg
}

// Register adds selector under its canonical Name() and, if it implements
// AliasedSelector, under every alias too. Adding a new strategy with extra
// historical names is now a one-line Aliases() declaration on the selector
// — no edits to canonicalRoutingStrategy or any switch.
func (r *RouteStrategyRegistry) Register(selector ModelSelector) {
	if r == nil || selector == nil {
		return
	}
	r.strategies[normalizeStrategyName(selector.Name())] = selector
	if a, ok := selector.(AliasedSelector); ok {
		for _, alias := range a.Aliases() {
			alias = normalizeStrategyName(alias)
			if alias == "" {
				continue
			}
			r.strategies[alias] = selector
		}
	}
}

// Resolve returns the selector matching name (case-insensitive after
// trimming whitespace). Aliases registered by AliasedSelector implementers
// are honored automatically. Returns fallback when name is empty or
// unrecognized.
func (r *RouteStrategyRegistry) Resolve(name string, fallback ModelSelector) ModelSelector {
	canonical := canonicalRoutingStrategy(name)
	if canonical == "" {
		return fallback
	}
	if fallback != nil && canonicalRoutingStrategy(fallback.Name()) == canonical {
		return fallback
	}
	if r != nil {
		if selector, ok := r.strategies[canonical]; ok {
			return selector
		}
		// canonical is the human-friendly form ("least_busy") but the
		// selector may have registered itself under selector.Name()
		// ("least_busy_model"). Scan for that case too — covers selectors
		// whose Name() differs from the canonical without forcing each
		// site to know which is which.
		for _, sel := range r.strategies {
			if canonicalRoutingStrategy(sel.Name()) == canonical {
				return sel
			}
			if a, ok := sel.(AliasedSelector); ok {
				for _, alias := range a.Aliases() {
					if canonicalRoutingStrategy(alias) == canonical {
						return sel
					}
				}
			}
		}
	}
	return nil
}

// normalizeStrategyName lowercases and trims whitespace. Used internally
// by Register / Resolve when the value is already a canonical form (or
// when the caller does not want canonicalization).
func normalizeStrategyName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// canonicalRoutingStrategy normalizes a wire-level strategy name to its
// canonical form. With the wire naming aligned to the selector Name()
// values, this is a simple case-insensitive trim.
func canonicalRoutingStrategy(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func orderRoutesByProviderPreference(routes []model.ModelRoute, preferred []string) []model.ModelRoute {
	if len(routes) == 0 || len(preferred) == 0 {
		return routes
	}

	ordered := make([]model.ModelRoute, 0, len(routes))
	for _, providerID := range normalizeProviderList(preferred) {
		for _, route := range routes {
			if strings.EqualFold(route.ProviderID, providerID) {
				ordered = append(ordered, route)
			}
		}
	}
	return ordered
}

// SliceOrderSelector preserves the caller-supplied route order.
// Used for request-scoped provider ordering overrides.
type SliceOrderSelector struct{}

func (s *SliceOrderSelector) Name() string { return "preferred_order" }

func (s *SliceOrderSelector) Select(_ context.Context, routes []model.ModelRoute) *model.ModelRoute {
	if len(routes) == 0 {
		return nil
	}
	return &routes[0]
}
