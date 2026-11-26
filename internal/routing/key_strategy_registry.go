package routing

import "strings"

// KeyStrategyRegistry resolves a key-selection strategy name to a concrete
// KeySelector. Mirrors RouteStrategyRegistry: register selectors at wire time,
// resolve at request time using the strategy attached to each KeyPool entry.
//
// Resolve always returns a non-nil selector when fallback is non-nil — unknown
// or empty strategy names degrade to the planner's default key selector
// (typically PriorityKeySelector). Unknown names do not error so a fresh
// control-plane field roll-out cannot break in-flight gateways.
type KeyStrategyRegistry struct {
	strategies map[string]KeySelector
}

// NewKeyStrategyRegistry constructs a registry pre-populated with the
// always-available zero-dependency selectors. Callers add stateful selectors
// (e.g. LeastBusyKeySelector with a Redis client) via Register.
func NewKeyStrategyRegistry(selectors ...KeySelector) *KeyStrategyRegistry {
	reg := &KeyStrategyRegistry{strategies: make(map[string]KeySelector)}
	reg.Register(&PriorityKeySelector{})
	reg.Register(&WeightKeySelector{})
	for _, selector := range selectors {
		reg.Register(selector)
	}
	return reg
}

// Register adds selector under its canonical Name() and, if it implements
// AliasedSelector (the same structural interface used by ModelSelector), under
// every alias too.
func (r *KeyStrategyRegistry) Register(selector KeySelector) {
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

// Resolve returns the selector matching name. Returns fallback when name is
// empty, unrecognized, or the registry itself is nil — never returns nil if
// fallback is non-nil.
func (r *KeyStrategyRegistry) Resolve(name string, fallback KeySelector) KeySelector {
	canonical := canonicalKeyStrategy(name)
	if canonical == "" {
		return fallback
	}
	if fallback != nil && canonicalKeyStrategy(fallback.Name()) == canonical {
		return fallback
	}
	if r != nil {
		if selector, ok := r.strategies[canonical]; ok {
			return selector
		}
		// Mirror RouteStrategyRegistry.Resolve: a selector may have been
		// registered under selector.Name() (e.g. "weight_key") while the
		// caller is asking by alias ("weight"). Scan to cover that.
		for _, sel := range r.strategies {
			if canonicalKeyStrategy(sel.Name()) == canonical {
				return sel
			}
			if a, ok := sel.(AliasedSelector); ok {
				for _, alias := range a.Aliases() {
					if canonicalKeyStrategy(alias) == canonical {
						return sel
					}
				}
			}
		}
	}
	return fallback
}

// canonicalKeyStrategy normalizes the human-friendly forms accepted on
// KeyPoolConfig.Strategy. The mapping must stay in sync with Aliases()
// declared on each KeySelector implementation — see the matching unit tests.
func canonicalKeyStrategy(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}
