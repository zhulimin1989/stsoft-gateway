package routing

import (
	"context"

	"github.com/tokenplatform/gateway/internal/model"
)

type RuntimeRouteExplainer struct {
	catalog             *model.ModelCatalog
	keyPool             *model.KeyPool
	defaultStrategy     string
	policyResolver      RoutePolicyResolver
	modelSelector       ModelSelector
	keySelector         KeySelector
	strategies          *RouteStrategyRegistry
	keyStrategies       *KeyStrategyRegistry
	coolingChecker      KeyCoolingChecker
	scopedHealthChecker ScopedHealthChecker
	providers           ProviderSnapshot
}

type RuntimeRouteExplainerOptions struct {
	DefaultStrategy     string
	PolicyResolver      RoutePolicyResolver
	ModelSelector       ModelSelector
	KeySelector         KeySelector
	Strategies          *RouteStrategyRegistry
	KeyStrategies       *KeyStrategyRegistry
	CoolingChecker      KeyCoolingChecker
	ScopedHealthChecker ScopedHealthChecker
	Providers           ProviderSnapshot
}

func NewRuntimeRouteExplainer(catalog *model.ModelCatalog, keyPool *model.KeyPool, opts RuntimeRouteExplainerOptions) *RuntimeRouteExplainer {
	explainer := &RuntimeRouteExplainer{
		catalog:             catalog,
		keyPool:             keyPool,
		defaultStrategy:     opts.DefaultStrategy,
		policyResolver:      opts.PolicyResolver,
		modelSelector:       opts.ModelSelector,
		keySelector:         opts.KeySelector,
		strategies:          opts.Strategies,
		keyStrategies:       opts.KeyStrategies,
		coolingChecker:      opts.CoolingChecker,
		scopedHealthChecker: opts.ScopedHealthChecker,
		providers:           opts.Providers,
	}
	if explainer.policyResolver == nil {
		explainer.policyResolver = NewDefaultRoutePolicyResolver(opts.DefaultStrategy)
	}
	if explainer.modelSelector == nil {
		explainer.modelSelector = &PriorityModelSelector{}
	}
	if explainer.keySelector == nil {
		explainer.keySelector = &PriorityKeySelector{}
	}
	if explainer.strategies == nil {
		explainer.strategies = NewRouteStrategyRegistry(explainer.modelSelector)
	}
	if explainer.keyStrategies == nil {
		explainer.keyStrategies = NewKeyStrategyRegistry(explainer.keySelector)
	}
	if explainer.providers == nil {
		explainer.providers = EmptyProviderSnapshot()
	}
	return explainer
}

func (e *RuntimeRouteExplainer) Explain(ctx context.Context, rc *model.RequestContext) (*ExplainResult, error) {
	if e == nil || e.catalog == nil {
		return nil, &PlannerError{Reason: ReasonAllFiltered}
	}
	result, err := ExplainRoutingWithProviders(ctx, rc, e.catalog, e.providers, e.defaultStrategy)
	if err != nil {
		return nil, err
	}

	routes := e.catalog.Resolve(result.Model)
	if len(routes) == 0 {
		return result, nil
	}
	resolved := result.ResolvedPolicy
	if len(resolved.PreferredProviders) > 0 {
		routes = orderRoutesByProviderPreference(routes, resolved.PreferredProviders)
	}
	evalsByProvider := make(map[string][]*RouteEvaluation)
	for i := range result.Evaluations {
		eval := &result.Evaluations[i]
		evalsByProvider[eval.ProviderID] = append(evalsByProvider[eval.ProviderID], eval)
	}

	for _, route := range routes {
		candidates := evalsByProvider[route.ProviderID]
		if len(candidates) == 0 {
			continue
		}
		eval := candidates[0]
		evalsByProvider[route.ProviderID] = candidates[1:]
		runtimeEval := e.evaluateRoute(ctx, result.Model, route)
		eval.Runtime = runtimeEval
		if runtimeEval != nil {
			runtimeAccepted := runtimeEval.Accepted
			eval.RuntimeAccepted = &runtimeAccepted
			if eval.StaticAccepted {
				eval.Accepted = runtimeAccepted
				if !runtimeAccepted {
					eval.RejectStage = "runtime"
					eval.RejectReason = runtimeEval.RejectReason
					eval.RejectAttrs = cloneAttrs(runtimeEval.RejectAttrs)
				}
			}
		}
	}
	return result, nil
}

func (e *RuntimeRouteExplainer) evaluateRoute(ctx context.Context, logicalModel string, route model.ModelRoute) *RuntimeRouteEvaluation {
	out := &RuntimeRouteEvaluation{Accepted: true}
	if e.scopedHealthChecker != nil {
		healthy := e.scopedHealthChecker.IsRouteHealthy(route)
		out.RouteHealthy = &healthy
		if !healthy && out.RejectReason == "" {
			out.Accepted = false
			out.RejectReason = ReasonProviderModelCBOpen
			out.RejectAttrs = map[string]any{
				"provider_id": route.ProviderID,
				"scope":       "route",
			}
		}
	}
	if e.keyPool == nil {
		return out
	}

	keys, poolStrategy := e.keyPool.GetKeysWithStrategy(route.ProviderID, logicalModel)
	out.KeysFound = len(keys)
	out.KeyStrategy = poolStrategy
	if len(keys) == 0 {
		if out.RejectReason == "" {
			out.Accepted = false
			out.RejectReason = ReasonNoKeys
			out.RejectAttrs = map[string]any{
				"provider_id": route.ProviderID,
			}
		}
		return out
	}

	eligible := make([]model.PoolKey, 0, len(keys))
	var cooledCount int
	var unhealthyCount int
	var unusableCount int
	for _, key := range keys {
		keyEval := KeyEvaluation{
			KeyID:    key.ID,
			Alias:    key.Alias,
			Priority: key.Priority,
			Weight:   key.Weight,
			Accepted: true,
		}
		// 2026-05-25: GetKeysWithStrategy no longer pre-filters Status —
		// explain must do it here, mirroring planner's IsEnabled check.
		// Without this, admindebug shows disabled / decrypt_failed keys
		// as eligible, misleading ops about routing capacity.
		if !(&key).IsEnabled() {
			keyEval.Accepted = false
			keyEval.RejectReason = ReasonKeyUnusable
			unusableCount++
		} else if e.coolingChecker != nil && e.coolingChecker.IsKeyCooling(key.ID) {
			keyEval.Cooling = true
			keyEval.Accepted = false
			keyEval.RejectReason = ReasonAllKeysCooling
			cooledCount++
		} else if e.scopedHealthChecker != nil {
			healthy := e.scopedHealthChecker.IsKeyHealthy(route, key)
			keyEval.Healthy = &healthy
			if !healthy {
				keyEval.Accepted = false
				keyEval.RejectReason = ReasonKeyRouteCBOpen
				unhealthyCount++
			}
		}
		if keyEval.Accepted {
			eligible = append(eligible, key)
		}
		out.Keys = append(out.Keys, keyEval)
	}

	out.KeysAccepted = len(eligible)
	out.SelectedKeyIDs = e.orderedKeyIDs(ctx, eligible, poolStrategy)
	if out.RejectReason != "" {
		return out
	}
	if len(eligible) > 0 {
		return out
	}
	out.Accepted = false
	switch {
	case cooledCount == len(keys):
		out.RejectReason = ReasonAllKeysCooling
	case unhealthyCount == len(keys):
		out.RejectReason = ReasonKeyRouteCBOpen
	default:
		out.RejectReason = ReasonAllFiltered
	}
	out.RejectAttrs = map[string]any{
		"provider_id":    route.ProviderID,
		"keys_found":     len(keys),
		"keys_accepted":  len(eligible),
		"keys_cooled":    cooledCount,
		"keys_unhealthy": unhealthyCount,
	}
	return out
}

func (e *RuntimeRouteExplainer) orderedKeyIDs(ctx context.Context, keys []model.PoolKey, poolStrategy string) []string {
	if len(keys) == 0 || e.keySelector == nil {
		return nil
	}
	selector := e.keySelector
	if e.keyStrategies != nil {
		selector = e.keyStrategies.Resolve(poolStrategy, e.keySelector)
	}
	remaining := append([]model.PoolKey(nil), keys...)
	seen := make(map[string]struct{}, len(keys))
	ordered := make([]string, 0, len(keys))
	for len(remaining) > 0 {
		selected := selector.Select(ctx, remaining)
		if selected == nil {
			break
		}
		if _, ok := seen[selected.ID]; !ok {
			ordered = append(ordered, selected.ID)
			seen[selected.ID] = struct{}{}
		}
		var next []model.PoolKey
		for _, key := range remaining {
			if key.ID != selected.ID {
				next = append(next, key)
			}
		}
		remaining = next
	}
	return ordered
}

func cloneAttrs(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
