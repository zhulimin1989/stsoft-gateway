package routing

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Test-Audit-Findings #16: SetCrossProviderFallbackAllowed(false) is the
// anti-fingerprinting kill-switch for cross-provider degradation. The
// existing runtime test only proves the runtime snapshot stores the flag.
// What was missing: a planner-level behavior test that actually shows
// fallback plans get restricted to the primary provider in anonymized
// mode.
//
// Setup:
//   - logical model "gpt-4o" routed via openai
//   - "gpt-4o" → fallback "gpt-4o-mini"
//   - "gpt-4o-mini" routed via BOTH backup (different provider) AND openai
//     (same provider as primary)
//   - SetCrossProviderFallbackAllowed(false)
// Expected: only openai's gpt-4o-mini plan survives the fallback expansion;
// backup's is filtered out per the anonymized-mode rule. Without the
// rule, the customer would see provider style change between attempts
// (anti-fingerprinting violation).

func TestDefaultPlanner_AnonymizedMode_FiltersCrossProviderFallback(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://oai", Priority: 1},
	})
	catalog.InjectSingleModel("gpt-4o-mini", []model.ModelRoute{
		// Same provider as primary — must survive.
		{ProviderID: "openai", UpstreamName: "gpt-4o-mini-via-openai", BaseURL: "http://oai", Priority: 1},
		// Different provider — must be filtered out in anonymized mode.
		{ProviderID: "backup", UpstreamName: "gpt-4o-mini", BaseURL: "http://backup", Priority: 1},
	})
	catalog.FallbackModels["gpt-4o"] = "gpt-4o-mini"

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k-oai", ProviderID: "openai", Plaintext: "x", Status: "enabled", Priority: 1},
	})
	pool.SetProviderKeys("backup", []model.PoolKey{
		{ID: "k-backup", ProviderID: "backup", Plaintext: "y", Status: "enabled", Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetMaxFallbackDepth(1)
	planner.SetCrossProviderFallbackAllowed(false)

	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	allow := true
	rc.RoutePolicy = &model.RoutePolicy{AllowFallback: &allow}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("plan error: %v", err)
	}

	// Two plans expected: primary openai gpt-4o + fallback openai gpt-4o-mini.
	// The backup gpt-4o-mini plan must NOT appear.
	for _, p := range plans {
		if p.ProviderID == "backup" {
			t.Fatalf("backup plan leaked into fallback chain under anonymized mode: %+v", p)
		}
	}
	sawFallback := false
	for _, p := range plans {
		if p.LogicalModel == "gpt-4o-mini" {
			sawFallback = true
			if p.ProviderID != "openai" {
				t.Fatalf("expected fallback plan to be on primary's provider openai, got %s", p.ProviderID)
			}
		}
	}
	if !sawFallback {
		t.Fatalf("expected at least one fallback plan after filtering, got plans=%+v", plans)
	}
}

// Counterpart: when cross-provider fallback IS allowed (debug /
// transparent disclosure), the backup provider's same-wire plan must come
// through.
func TestDefaultPlanner_TransparentMode_KeepsCrossProviderFallback(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://oai", Priority: 1},
	})
	catalog.InjectSingleModel("gpt-4o-mini", []model.ModelRoute{
		{ProviderID: "backup", UpstreamName: "gpt-4o-mini", BaseURL: "http://backup", Priority: 1},
	})
	catalog.FallbackModels["gpt-4o"] = "gpt-4o-mini"

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k-oai", ProviderID: "openai", Plaintext: "x", Status: "enabled", Priority: 1},
	})
	pool.SetProviderKeys("backup", []model.PoolKey{
		{ID: "k-backup", ProviderID: "backup", Plaintext: "y", Status: "enabled", Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetMaxFallbackDepth(1)
	planner.SetCrossProviderFallbackAllowed(true)

	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	allow := true
	rc.RoutePolicy = &model.RoutePolicy{AllowFallback: &allow}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("plan error: %v", err)
	}

	sawBackup := false
	for _, p := range plans {
		if p.ProviderID == "backup" && p.LogicalModel == "gpt-4o-mini" {
			sawBackup = true
		}
	}
	if !sawBackup {
		t.Fatalf("transparent mode must retain cross-provider fallback plan, got plans=%+v", plans)
	}
}
