package routing

import (
	"context"
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Audit #106 regression: ReasonNoKeys MUST be emitted when the planner
// has candidate routes after filtering but the keypool has zero keys
// for those providers. Previously this collapsed to ReasonAllFiltered,
// which made operators chase phantom filter issues instead of seeing
// "you forgot to add an upstream API key".

// CENTRAL bug scenario: model is registered, route is healthy, but
// admin hasn't added any keys to the provider's pool yet.
func TestPlanner_EmptyKeyPool_EmitsReasonNoKeys(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      "https://api.openai.com",
		Priority:     1,
	}})

	pool := model.NewKeyPool()
	// Deliberately NO keys added for "openai" provider.

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{Model: "gpt-4o", APIPath: "/v1/chat/completions", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}

	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err == nil {
		t.Fatal("expected error when keypool is empty")
	}
	var pe *PlannerError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PlannerError, got %T: %v", err, err)
	}
	if pe.Reason != ReasonNoKeys {
		t.Errorf("Reason: got %q want %q (no_keys_configured) — audit #106 regression",
			pe.Reason, ReasonNoKeys)
	}
}

// Differentiator: cooling/CB-filtered keys must still emit
// ReasonAllKeysCooling / ReasonKeyRouteCBOpen, NOT ReasonNoKeys.
type alwaysCoolingChecker struct{}

func (alwaysCoolingChecker) IsKeyCooling(string) bool { return true }
func (alwaysCoolingChecker) WasCooled(string) bool    { return true }

type coolingEvidenceChecker map[string]int

func (c coolingEvidenceChecker) IsKeyCooling(keyID string) bool { return c[keyID] > 0 }
func (c coolingEvidenceChecker) KeyCoolingEvidence(keyID string) map[string]any {
	return map[string]any{
		"evidence_source":       "test",
		"cooling_key_id":        keyID,
		"cooling_remaining_sec": c[keyID],
	}
}

// When the only blocker is 429 cooling there is no sibling to steer to, so
// the planner sends the request anyway and lets the upstream decide (its own
// 200 or 429) instead of rejecting locally for the whole cooling window.
func TestPlanner_AllKeysCooling_FailsOpenToCoolingKey(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "https://api.openai.com", Priority: 1,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "x", Status: "enabled", Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetCoolingChecker(alwaysCoolingChecker{})

	rc := &model.RequestContext{Model: "gpt-4o", APIPath: "/v1/chat/completions", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("all-cooling must fail open, got error %v", err)
	}
	if len(plans) != 1 || plans[0].KeyID != "k1" {
		t.Fatalf("plans=%+v, want the single cooling key k1", plans)
	}
}

// A non-cooling sibling still wins: fail-open only kicks in when nothing
// else is left, so cooling keeps steering traffic away from a throttled key.
func TestPlanner_SomeKeysCooling_PrefersNonCoolingKey(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "https://api.openai.com", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "hot", ProviderID: "openai", Plaintext: "x", Status: "enabled", Priority: 1},
		{ID: "cold", ProviderID: "openai", Plaintext: "y", Status: "enabled", Priority: 2},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetCoolingChecker(coolingEvidenceChecker{"hot": 30})
	rc := &model.RequestContext{Model: "gpt-4o", APIPath: "/v1/chat/completions", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	for _, plan := range plans {
		if plan.KeyID == "hot" {
			t.Fatalf("cooling key must not be planned while a sibling is available: %+v", plans)
		}
	}
	if len(plans) == 0 || plans[0].KeyID != "cold" {
		t.Fatalf("plans=%+v, want non-cooling key cold", plans)
	}
}

// The cooling-respecting pass still reports why it found nothing and the
// earliest recovery window; that is what drives the fail-open decision.
func TestPlanner_CoolingPass_ReportsReasonAndEarliestRetryAfter(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "https://api.openai.com", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "slow", ProviderID: "openai", Plaintext: "x", Status: "enabled", Priority: 1},
		{ID: "soon", ProviderID: "openai", Plaintext: "y", Status: "enabled", Priority: 2},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetCoolingChecker(coolingEvidenceChecker{"slow": 47, "soon": 12})
	rc := &model.RequestContext{Model: "gpt-4o", APIPath: "/v1/chat/completions", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}

	_, err := planner.buildPlansForModelOpts(planner.runtime(), context.Background(), rc, catalog, pool, "gpt-4o", "", false, make(bindingIndexCache), false, false)
	var pe *PlannerError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PlannerError, got %T: %v", err, err)
	}
	if pe.Reason != ReasonAllKeysCooling {
		t.Fatalf("Reason=%q, want %q", pe.Reason, ReasonAllKeysCooling)
	}
	if got := pe.Attrs["retry_after_sec"]; got != 12 {
		t.Fatalf("retry_after_sec = %v, want earliest cooling expiry 12", got)
	}
}

// Multi-provider: at least one provider has keys → ReasonNoKeys not
// applicable. Tests that totalKeysAcrossRoutes accumulates across all
// routes, not just the first.
func TestPlanner_PartialKeyConfig_DoesNotEmitNoKeys(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "https://a.example", Priority: 1},
		{ProviderID: "backup", UpstreamName: "gpt-4o", BaseURL: "https://b.example", Priority: 2},
	})
	pool := model.NewKeyPool()
	// Only the backup provider has a key — openai pool empty.
	pool.SetProviderKeys("backup", []model.PoolKey{
		{ID: "k1", ProviderID: "backup", Plaintext: "x", Status: "enabled", Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{Model: "gpt-4o", APIPath: "/v1/chat/completions", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("partial config must succeed: %v", err)
	}
	if len(plans) != 1 || plans[0].ProviderID != "backup" {
		t.Errorf("must produce 1 plan via backup; got %+v", plans)
	}
}
