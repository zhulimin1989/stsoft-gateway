package routing

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

type fixedResolver struct {
	strategy string
}

func (r fixedResolver) Resolve(_ *model.RequestContext, _ *model.ModelCatalog, _ string) ResolvedRoutePolicy {
	return ResolvedRoutePolicy{
		Strategy:             r.strategy,
		RoutingReason:        "test",
		FallbackPolicySource: "test",
	}
}

func TestDefaultPlanner_RuntimeSettersSwapSnapshot(t *testing.T) {
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &WeightKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	initial := planner.runtime()

	planner.SetPolicyResolver(fixedResolver{strategy: "fixed_priority"})
	planner.SetMaxFallbackDepth(3)
	planner.SetCrossProviderFallbackAllowed(false)

	rt := planner.runtime()
	if rt == initial {
		t.Fatal("expected planner runtime snapshot to be replaced")
	}
	if rt.maxFallbackDepth != 3 {
		t.Fatalf("expected max fallback depth 3, got %d", rt.maxFallbackDepth)
	}
	if rt.crossProviderFallbackAllowed {
		t.Fatal("expected cross-provider fallback to be disabled")
	}

	resolved := rt.policyResolver.Resolve(&model.RequestContext{}, model.NewModelCatalog(), "fixed_order")
	if resolved.Strategy != "fixed_priority" {
		t.Fatalf("expected updated resolver strategy, got %q", resolved.Strategy)
	}

	if initial.maxFallbackDepth != 0 {
		t.Fatalf("expected original snapshot to stay immutable, got %d", initial.maxFallbackDepth)
	}
	if !initial.crossProviderFallbackAllowed {
		t.Fatal("expected original snapshot to keep default cross-provider fallback")
	}
}

func TestDefaultPlanner_PlanUsesRuntimeSnapshotResolver(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.SwapRouting(map[string][]model.ModelRoute{
		"gpt-4o": {{
			ProviderID:   "openai",
			UpstreamName: "gpt-4o",
			BaseURL:      "https://api.openai.com",
			AuthType:     "bearer",
			Priority:     1,
		}},
	}, nil, nil, nil)
	keyPool := model.NewKeyPool()
	keyPool.SetProviderKeys("openai", []model.PoolKey{{
		ID:        "k1",
		Plaintext: "sk-test",
		Status:    "enabled",
	}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &WeightKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetPolicyResolver(fixedResolver{strategy: "priority"})

	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o"
	rc.InboundProtocol = "openai"
	rc.Capability = "chat"
	rc.RequestContract = "chat_completions"
	plans, err := planner.Plan(context.Background(), rc, catalog, keyPool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected one plan, got %d", len(plans))
	}
	if rc.RoutingStrategy != "priority" {
		t.Fatalf("expected routing strategy from runtime resolver, got %q", rc.RoutingStrategy)
	}
}
