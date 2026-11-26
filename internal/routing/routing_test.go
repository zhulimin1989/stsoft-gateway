package routing

import (
	"context"
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestPriorityModelSelector_ByPriority(t *testing.T) {
	s := &PriorityModelSelector{}
	routes := []model.ModelRoute{
		{ProviderID: "b", Priority: 2},
		{ProviderID: "a", Priority: 1},
	}
	sel := s.Select(context.Background(), routes)
	if sel == nil || sel.ProviderID != "a" {
		t.Error("expected a")
	}
}

func TestPriorityModelSelector_Empty(t *testing.T) {
	s := &PriorityModelSelector{}
	if s.Select(context.Background(), nil) != nil {
		t.Error("expected nil")
	}
}

func TestPriorityKeySelector_ByPriority(t *testing.T) {
	s := &PriorityKeySelector{}
	keys := []model.PoolKey{
		{ID: "k2", Priority: 2},
		{ID: "k1", Priority: 1},
	}
	sel := s.Select(context.Background(), keys)
	if sel == nil || sel.ID != "k1" {
		t.Error("expected k1")
	}
}

func TestModelCatalog_Resolve(t *testing.T) {
	c := model.NewModelCatalog()
	c.InjectSingleModel("gpt-4o", []model.ModelRoute{{ProviderID: "openai", UpstreamName: "gpt-4o-2024-08-06"}})
	routes := c.Resolve("gpt-4o")
	if len(routes) != 1 || routes[0].UpstreamName != "gpt-4o-2024-08-06" {
		t.Error("resolve failed")
	}
}

func TestModelCatalog_ResolveNotFound(t *testing.T) {
	c := model.NewModelCatalog()
	if c.Resolve("nonexist") != nil {
		t.Error("expected nil")
	}
}

func TestKeyPool_SkipsCooling(t *testing.T) {
	p := model.NewKeyPool()
	p.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", Status: "enabled", IsCooling: true},
		{ID: "k2", Status: "enabled", IsCooling: false},
	})
	avail := p.GetKeys("openai")
	if len(avail) != 1 || avail[0].ID != "k2" {
		t.Error("expected only k2")
	}
}

func TestKeyPool_SkipsDisabled(t *testing.T) {
	p := model.NewKeyPool()
	p.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", Status: "disabled"},
		{ID: "k2", Status: "enabled"},
	})
	avail := p.GetKeys("openai")
	if len(avail) != 1 || avail[0].ID != "k2" {
		t.Error("expected only k2")
	}
}

func TestDefaultPlanner_BasicPlan(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://localhost", Priority: 1},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret", Status: "enabled", Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan, got %d", len(plans))
	}
	if plans[0].ProviderID != "openai" || plans[0].KeyID != "k1" {
		t.Error("wrong plan")
	}
}

func TestDefaultPlanner_PreservesMultipleRoutesWithinProvider(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://route-a", Priority: 1},
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://route-b", Priority: 2},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret", Status: "enabled", Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("expected 2 route-key plans, got %d: %+v", len(plans), plans)
	}
	if plans[0].BaseURL == plans[1].BaseURL {
		t.Fatalf("expected both provider routes to survive planning, got %+v", plans)
	}
}

func TestDefaultPlanner_ModelNotFound(t *testing.T) {
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	catalog := model.NewModelCatalog()
	pool := model.NewKeyPool()
	rc := &model.RequestContext{Model: "nonexist", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}

	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if !errors.Is(err, ErrModelNotFound) {
		t.Errorf("expected ErrModelNotFound, got %v", err)
	}
}

// mockCoolingChecker simulates a key pool state for tests.
type mockCoolingChecker struct {
	coolingKeys map[string]bool
}

func (m *mockCoolingChecker) IsKeyCooling(keyID string) bool {
	return m.coolingKeys[keyID]
}

type stubSessionAffinityLookup struct {
	aff      *SessionAffinity
	err      error
	getCalls int // for kill-switch tests — proves Get was (or was not) invoked
}

func (s *stubSessionAffinityLookup) Get(_ context.Context, _ string) (*SessionAffinity, error) {
	s.getCalls++
	return s.aff, s.err
}

func TestPlanner_SkipsCoolingKey(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://x", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "key-cooling", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
		{ID: "key-healthy", ProviderID: "openai", Plaintext: "s2", Status: "enabled", Priority: 2},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetCoolingChecker(&mockCoolingChecker{coolingKeys: map[string]bool{"key-cooling": true}})

	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, p := range plans {
		if p.KeyID == "key-cooling" {
			t.Errorf("plan should not include cooling key, but got KeyID=%s", p.KeyID)
		}
	}
	if len(plans) == 0 {
		t.Error("expected at least one plan with healthy key")
	}
}

func TestPlanner_AllKeysCooling_FailsOpen(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://x", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "key-a", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetCoolingChecker(&mockCoolingChecker{coolingKeys: map[string]bool{"key-a": true}})

	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil || len(plans) != 1 || plans[0].KeyID != "key-a" {
		t.Errorf("all keys cooling must fail open to key-a, got plans=%d err=%v", len(plans), err)
	}
}

func TestPlanner_NoCoolingChecker_AllKeysAvailable(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://x", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "key-a", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
		{ID: "key-b", ProviderID: "openai", Plaintext: "s2", Status: "enabled", Priority: 2},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	// No cooling checker registered

	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(plans) != 2 {
		t.Errorf("expected 2 plans, got %d", len(plans))
	}
}

func TestDefaultPlanner_SessionAffinityUnavailableFailsClosed(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://x", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetSessionAffinity(&stubSessionAffinityLookup{
		aff: &SessionAffinity{ProviderID: "openai", KeyID: "missing-key"},
	})

	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		Hints:           model.RoutingHints{PreviousResponseID: "resp_123"},
	}
	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err == nil {
		t.Fatal("expected session affinity failure when bound key is unavailable")
	}
	pe, ok := err.(*PlannerError)
	if !ok {
		t.Fatalf("expected PlannerError, got %T", err)
	}
	if pe.Reason != ReasonSessionAffinityLost {
		t.Fatalf("expected ReasonSessionAffinityLost, got %v", pe.Reason)
	}
}

// Audit #69 PARTIAL: responses_affinity_enabled is a runtime kill-switch
// (PlatformConfig.ResponsesAffinityEnabled → SetSessionAffinityEnabled).
// platform_applier_test ALREADY verifies Apply() flips the planner flag.
// The MISSING coverage is at the planner-behavior level: when the flag
// is OFF, the affinity branch must be completely skipped — Lookup.Get
// is NOT called, previous_response_id is silently ignored, and routing
// returns primary plans unchanged.
//
// Without this test, a refactor that inverts !p.sessionAffinityDisabled.Load()
// or moves the gate check would silently re-enable affinity (ignoring the
// kill-switch) and no test would catch it until ops noticed mis-routed
// stateful Responses requests in production.
func TestDefaultPlanner_SessionAffinityKillSwitch_Off_IgnoresPreviousResponseID(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://x", Priority: 1},
		{ProviderID: "azure", UpstreamName: "gpt-4o", BaseURL: "http://y", Priority: 2},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("azure", []model.PoolKey{{ID: "k2", ProviderID: "azure", Plaintext: "s2", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	// Affinity binding points to a key that doesn't exist in the pool —
	// with the gate ON this would produce ReasonSessionAffinityLost. With
	// the kill-switch OFF, the lookup must not even be consulted.
	stub := &stubSessionAffinityLookup{
		aff: &SessionAffinity{ProviderID: "openai", KeyID: "missing-key"},
	}
	planner.SetSessionAffinity(stub)
	planner.SetSessionAffinityEnabled(false) // kill switch OFF

	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		Hints:           model.RoutingHints{PreviousResponseID: "resp_kill_switch_off"},
	}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("kill-switch OFF must ignore affinity; expected primary plans, got err=%v", err)
	}
	if len(plans) != 2 {
		t.Errorf("expected 2 unfiltered plans (both providers), got %d", len(plans))
	}
	if stub.getCalls != 0 {
		t.Errorf("SessionAffinity.Get must NOT be called when kill-switch is OFF; got %d calls", stub.getCalls)
	}
	if rc.RoutingReason == "session_affinity" {
		t.Errorf("RoutingReason must NOT be set to session_affinity when gate is off")
	}
}

// Round-trip: flipping the kill-switch back ON restores the original
// fails-closed behavior. Catches a regression where SetSessionAffinityEnabled
// (true) doesn't actually re-arm the gate (sticky-disabled bug).
func TestDefaultPlanner_SessionAffinityKillSwitch_ToggleBack_RestoresFailClosed(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://x", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	stub := &stubSessionAffinityLookup{
		aff: &SessionAffinity{ProviderID: "openai", KeyID: "missing-key"},
	}
	planner.SetSessionAffinity(stub)

	// Flip OFF then back ON — mirrors a publisher hot-flip toggle.
	planner.SetSessionAffinityEnabled(false)
	planner.SetSessionAffinityEnabled(true)

	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		Hints:           model.RoutingHints{PreviousResponseID: "resp_toggle_back"},
	}
	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	pe, ok := err.(*PlannerError)
	if !ok {
		t.Fatalf("expected PlannerError after re-enabling, got %T err=%v", err, err)
	}
	if pe.Reason != ReasonSessionAffinityLost {
		t.Fatalf("after toggle back ON, expected ReasonSessionAffinityLost; got %v", pe.Reason)
	}
	if stub.getCalls != 1 {
		t.Errorf("Get must be called exactly once after re-enable; got %d", stub.getCalls)
	}
}

func TestDefaultPlanner_PreferredProviderOrder(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://openai", Priority: 1},
		{ProviderID: "azure", UpstreamName: "gpt-4o", BaseURL: "http://azure", Priority: 2},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k-openai", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("azure", []model.PoolKey{{ID: "k-azure", ProviderID: "azure", Plaintext: "s2", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		RoutePolicy:     &model.RoutePolicy{PreferredProviders: []string{"azure", "openai"}},
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("expected 2 plans, got %d", len(plans))
	}
	if plans[0].ProviderID != "azure" || plans[1].ProviderID != "openai" {
		t.Fatalf("expected provider order azure -> openai, got %q -> %q", plans[0].ProviderID, plans[1].ProviderID)
	}
	if rc.RoutingStrategy != "preferred_order" || rc.RoutingReason != "request_header" {
		t.Fatalf("expected routing metadata to reflect request override, got strategy=%q reason=%q", rc.RoutingStrategy, rc.RoutingReason)
	}
}

func TestDefaultPlanner_ModelDefaultStrategyRecorded(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://openai", Priority: 1},
	})
	catalog.DefaultStrategies["gpt-4o"] = "priority"
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k-openai", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&WeightModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan, got %d", len(plans))
	}
	if rc.RoutingStrategy != "priority" || rc.RoutingReason != "model_default" {
		t.Fatalf("expected priority/model_default, got strategy=%q reason=%q", rc.RoutingStrategy, rc.RoutingReason)
	}
}

func TestDefaultRoutePolicyResolver_RequestStrategyOverridesModelDefault(t *testing.T) {
	resolver := NewDefaultRoutePolicyResolver()
	catalog := model.NewModelCatalog()
	catalog.DefaultStrategies["gpt-4o"] = "priority"
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		RoutePolicy:     &model.RoutePolicy{Strategy: "weight"},
	}

	resolved := resolver.Resolve(rc, catalog, "least_busy")
	if resolved.Strategy != "weight" || resolved.RoutingReason != "request_header" {
		t.Fatalf("expected weight/request_header, got strategy=%q reason=%q", resolved.Strategy, resolved.RoutingReason)
	}
}

func TestDefaultRoutePolicyResolver_PreferredProvidersWins(t *testing.T) {
	resolver := NewDefaultRoutePolicyResolver()
	catalog := model.NewModelCatalog()
	catalog.DefaultStrategies["gpt-4o"] = "weight"
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		RoutePolicy: &model.RoutePolicy{
			PreferredProviders: []string{"azure", "openai", "azure"},
			Strategy:           "fixed_order",
		},
	}

	resolved := resolver.Resolve(rc, catalog, "least_busy")
	if resolved.Strategy != "preferred_order" {
		t.Fatalf("expected preferred_order, got %q", resolved.Strategy)
	}
	if len(resolved.PreferredProviders) != 2 || resolved.PreferredProviders[0] != "azure" || resolved.PreferredProviders[1] != "openai" {
		t.Fatalf("unexpected preferred providers: %v", resolved.PreferredProviders)
	}
}

func TestDefaultRoutePolicyResolver_NormalizesRequirementLists(t *testing.T) {
	resolver := NewDefaultRoutePolicyResolver()
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		RoutePolicy: &model.RoutePolicy{
			RequiredCapabilities: []string{" Vision ", "tools", "vision"},
			RequiredParams:       []string{" Response_Format ", "top_k"},
			ComplianceTags:       []string{" ZDR ", "region:us", "zdr"},
		},
	}

	resolved := resolver.Resolve(rc, model.NewModelCatalog(), "priority")
	if len(resolved.RequiredCapabilities) != 2 || resolved.RequiredCapabilities[0] != "vision" || resolved.RequiredCapabilities[1] != "tools" {
		t.Fatalf("unexpected required capabilities: %v", resolved.RequiredCapabilities)
	}
	if len(resolved.RequiredParams) != 2 || resolved.RequiredParams[0] != "response_format" || resolved.RequiredParams[1] != "top_k" {
		t.Fatalf("unexpected required params: %v", resolved.RequiredParams)
	}
	if len(resolved.ComplianceTags) != 2 || resolved.ComplianceTags[0] != "zdr" || resolved.ComplianceTags[1] != "region:us" {
		t.Fatalf("unexpected compliance tags: %v", resolved.ComplianceTags)
	}
}

func TestDefaultRoutePolicyResolver_MergesPlatformModelAndRequestConstraints(t *testing.T) {
	resolver := NewDefaultRoutePolicyResolver()
	catalog := model.NewModelCatalog()
	catalog.SetRoutePolicyDefaults(
		map[string]model.RoutePolicy{
			"gpt-4o": {
				RequiredCapabilities: []string{"vision"},
				ComplianceTags:       []string{"region:us"},
			},
		},
		model.RoutePolicy{
			RequiredParams: []string{"response_format"},
			ComplianceTags: []string{"zdr"},
		},
	)
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		RoutePolicy: &model.RoutePolicy{
			RequiredCapabilities: []string{"tools"},
			RequiredParams:       []string{"top_k"},
		},
	}

	resolved := resolver.Resolve(rc, catalog, "fixed_order")
	if len(resolved.RequiredCapabilities) != 2 {
		t.Fatalf("expected merged required capabilities, got %v", resolved.RequiredCapabilities)
	}
	if len(resolved.RequiredParams) != 2 {
		t.Fatalf("expected merged required params, got %v", resolved.RequiredParams)
	}
	if len(resolved.ComplianceTags) != 2 {
		t.Fatalf("expected merged compliance tags, got %v", resolved.ComplianceTags)
	}
}

func TestDefaultRoutePolicyResolver_DefaultDeniesFallback(t *testing.T) {
	resolver := NewDefaultRoutePolicyResolver()
	resolved := resolver.Resolve(&model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}, model.NewModelCatalog(), "fixed_order")
	if resolved.AllowFallback {
		t.Fatalf("expected fallback denied by default, got %+v", resolved)
	}
	if resolved.FallbackPolicySource != "default_deny" {
		t.Fatalf("expected default_deny source, got %q", resolved.FallbackPolicySource)
	}
}

func TestDefaultRoutePolicyResolver_RequestAllowFallbackOverridesModelDefault(t *testing.T) {
	resolver := NewDefaultRoutePolicyResolver()
	modelAllow := false
	requestAllow := true
	catalog := model.NewModelCatalog()
	catalog.SetRoutePolicyDefaults(
		map[string]model.RoutePolicy{
			"gpt-4o": {AllowFallback: &modelAllow},
		},
		model.RoutePolicy{},
	)
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		RoutePolicy:     &model.RoutePolicy{AllowFallback: &requestAllow},
	}

	resolved := resolver.Resolve(rc, catalog, "fixed_order")
	if !resolved.AllowFallback {
		t.Fatalf("expected request policy to enable fallback, got %+v", resolved)
	}
	if resolved.FallbackPolicySource != "request_header" {
		t.Fatalf("expected request_header source, got %q", resolved.FallbackPolicySource)
	}
}

func TestDefaultPlanner_FiltersUnsupportedRequestParams(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "anthropic", UpstreamName: "claude-3-5-sonnet", BaseURL: "http://anthropic", Priority: 1},
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://openai", Priority: 2},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("anthropic", []model.PoolKey{{ID: "k-anthropic", ProviderID: "anthropic", Plaintext: "s1", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k-openai", ProviderID: "openai", Plaintext: "s2", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	temp := 0.1
	rc := &model.RequestContext{
		Model: "gpt-4o",
		Std: &model.StandardRequest{
			Model:           "gpt-4o",
			Messages:        []model.StandardMessage{{Role: "user"}},
			PresencePenalty: &temp,
		},
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(plans) == 0 || plans[0].ProviderID != "openai" {
		t.Fatalf("expected openai selected after filtering anthropic, got %+v", plans)
	}
}

func TestDefaultPlanner_FiltersByComplianceTags(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://openai", Priority: 1, ComplianceTags: []string{"region:eu"}},
		{ProviderID: "azure", UpstreamName: "gpt-4o", BaseURL: "http://azure", Priority: 2, ComplianceTags: []string{"zdr", "region:us"}},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k-openai", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("azure", []model.PoolKey{{ID: "k-azure", ProviderID: "azure", Plaintext: "s2", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		RoutePolicy: &model.RoutePolicy{
			ComplianceTags: []string{"zdr", "region:us"},
		},
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(plans) == 0 || plans[0].ProviderID != "azure" {
		t.Fatalf("expected azure selected by compliance tags, got %+v", plans)
	}
}

func TestDefaultPlanner_FiltersByStructuredCompliance(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://openai", Priority: 1, Compliance: model.CompliancePolicy{Region: "eu"}},
		{ProviderID: "azure", UpstreamName: "gpt-4o", BaseURL: "http://azure", Priority: 2, Compliance: model.CompliancePolicy{Region: "us", ZeroDataRetention: boolPtr(true)}},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k-openai", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("azure", []model.PoolKey{{ID: "k-azure", ProviderID: "azure", Plaintext: "s2", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		RoutePolicy: &model.RoutePolicy{
			Compliance: model.CompliancePolicy{Region: "us", ZeroDataRetention: boolPtr(true)},
		},
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(plans) == 0 || plans[0].ProviderID != "azure" {
		t.Fatalf("expected azure selected by structured compliance, got %+v", plans)
	}
}

func TestRuntimeRouteExplainer_ReportsRuntimeState(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://openai", Priority: 1, Capabilities: []string{"chat", "vision"}},
		{ProviderID: "azure", UpstreamName: "gpt-4o", BaseURL: "http://azure", Priority: 2, Capabilities: []string{"chat", "vision"}},
		{ProviderID: "anthropic", UpstreamName: "claude-3-5-sonnet", BaseURL: "http://anthropic", Priority: 3, Capabilities: []string{"chat"}},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k-openai-cooling", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
		{ID: "k-openai-ready", ProviderID: "openai", Plaintext: "s2", Status: "enabled", Priority: 2},
	})
	pool.SetProviderKeys("azure", []model.PoolKey{
		{ID: "k-azure", ProviderID: "azure", Plaintext: "s3", Status: "enabled", Priority: 1},
	})
	pool.SetProviderKeys("anthropic", []model.PoolKey{
		{ID: "k-anthropic", ProviderID: "anthropic", Plaintext: "s4", Status: "enabled", Priority: 1},
	})

	explainer := NewRuntimeRouteExplainer(catalog, pool, RuntimeRouteExplainerOptions{
		DefaultStrategy: "fixed_order",
		ModelSelector:   &PriorityModelSelector{},
		KeySelector:     &PriorityKeySelector{},
		Providers:       MapProviderSnapshot{"openai": {ID: "openai", ProtocolBindings: testProtocolBindings("openai")}, "azure": {ID: "azure", ProtocolBindings: testProtocolBindings("openai")}, "anthropic": {ID: "anthropic", ProtocolBindings: testProtocolBindings("anthropic", "openai_to_anthropic")}},
		CoolingChecker:  &mockCoolingChecker{coolingKeys: map[string]bool{"k-openai-cooling": true}},
		ScopedHealthChecker: &mockScopedChecker{
			// scope = provider + baseURL + upstreamModel
			routeHealthy: map[string]bool{
				"openai:http://openai:gpt-4o":                  true,
				"azure:http://azure:gpt-4o":                    false, // azure provider-model is Open
				"anthropic:http://anthropic:claude-3-5-sonnet": true,
			},
			// scope = provider + keyID + baseURL + upstreamModel
			keyHealthy: map[string]bool{
				"openai:k-openai-cooling:http://openai:gpt-4o":             true,
				"openai:k-openai-ready:http://openai:gpt-4o":               true,
				"azure:k-azure:http://azure:gpt-4o":                        true,
				"anthropic:k-anthropic:http://anthropic:claude-3-5-sonnet": false,
			},
		},
	})

	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		Std: &model.StandardRequest{
			Model: "gpt-4o",
		},
		RoutePolicy: &model.RoutePolicy{
			RequiredCapabilities: []string{"vision"},
		},
	}

	result, err := explainer.Explain(context.Background(), rc)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Evaluations) != 3 {
		t.Fatalf("expected 3 evaluations, got %d", len(result.Evaluations))
	}

	openaiEval := result.Evaluations[0]
	if !openaiEval.Accepted || openaiEval.Runtime == nil {
		t.Fatalf("expected openai accepted with runtime info, got %+v", openaiEval)
	}
	if openaiEval.Runtime.KeysFound != 2 || openaiEval.Runtime.KeysAccepted != 1 {
		t.Fatalf("unexpected openai key counts: %+v", openaiEval.Runtime)
	}
	if len(openaiEval.Runtime.SelectedKeyIDs) != 1 || openaiEval.Runtime.SelectedKeyIDs[0] != "k-openai-ready" {
		t.Fatalf("unexpected openai selected keys: %+v", openaiEval.Runtime.SelectedKeyIDs)
	}
	if !openaiEval.Runtime.Keys[0].Cooling || openaiEval.Runtime.Keys[0].Accepted {
		t.Fatalf("expected first openai key marked cooling, got %+v", openaiEval.Runtime.Keys[0])
	}

	azureEval := result.Evaluations[1]
	if azureEval.Accepted {
		t.Fatalf("expected azure rejected by provider health, got %+v", azureEval)
	}
	if azureEval.RejectStage != "runtime" || azureEval.RejectReason != ReasonProviderModelCBOpen {
		t.Fatalf("unexpected azure rejection: %+v", azureEval)
	}

	anthropicEval := result.Evaluations[2]
	if !anthropicEval.StaticAccepted {
		t.Fatalf("route capabilities must not statically reject anthropic, got %+v", anthropicEval)
	}
	if anthropicEval.RejectStage != "runtime" || anthropicEval.RejectReason != ReasonKeyRouteCBOpen {
		t.Fatalf("unexpected anthropic rejection: %+v", anthropicEval)
	}
}

func boolPtr(v bool) *bool { return &v }

func TestDefaultPlanner_DoesNotFilterByExplicitCapabilities(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://openai", Priority: 1, Capabilities: []string{"chat"}},
		{ProviderID: "azure", UpstreamName: "gpt-4o", BaseURL: "http://azure", Priority: 2, Capabilities: []string{"chat", "function_calling", "vision"}},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k-openai", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("azure", []model.PoolKey{{ID: "k-azure", ProviderID: "azure", Plaintext: "s2", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		RoutePolicy: &model.RoutePolicy{
			RequiredCapabilities: []string{"tools", "vision"},
		},
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(plans) == 0 || plans[0].ProviderID != "openai" {
		t.Fatalf("required capabilities must not filter route.Capabilities; expected priority openai, got %+v", plans)
	}
}

func TestDefaultPlanner_CustomProviderWithBindingRemainsRoutable(t *testing.T) {
	// Test intent: provider_id is not a capability fact. A custom provider
	// remains routable when its protocol_binding covers the request. Route
	// Capabilities are catalog/observability data and no longer participate in
	// request capability admission.
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{
			ProviderID:   "backup",
			UpstreamName: "gpt-4o",
			BaseURL:      "http://backup",
			Priority:     1,
			Capabilities: []string{"chat"},
		},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("backup", []model.PoolKey{{ID: "k-backup", ProviderID: "backup", Plaintext: "s1", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{
		Model: "gpt-4o",
		Std: &model.StandardRequest{
			Model:    "gpt-4o",
			Messages: []model.StandardMessage{{Role: "user"}},
		},
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(plans) != 1 || plans[0].ProviderID != "backup" {
		t.Fatalf("expected backup route preserved for unknown provider caps, got %+v", plans)
	}
}

func TestRouteStrategyRegistry_ResolveCustomSelector(t *testing.T) {
	registry := NewRouteStrategyRegistry(&LeastBusyModelSelector{})
	selector := registry.Resolve("least_busy", &PriorityModelSelector{})
	if selector == nil || canonicalRoutingStrategy(selector.Name()) != "least_busy" {
		t.Fatalf("expected least_busy selector, got %#v", selector)
	}
}

func TestRouteStrategyRegistry_WireNames(t *testing.T) {
	reg := NewRouteStrategyRegistry()
	fallback := &PriorityModelSelector{}

	cases := []struct {
		input    string
		wantName string
	}{
		{"priority", "priority"},
		{"PRIORITY", "priority"},
		{"weight", "weight"},
		{"  weight  ", "weight"},
	}
	for _, tc := range cases {
		got := reg.Resolve(tc.input, fallback)
		if got == nil {
			t.Fatalf("Resolve(%q) returned nil", tc.input)
		}
		if got.Name() != tc.wantName {
			t.Errorf("Resolve(%q) = %s; want %s", tc.input, got.Name(), tc.wantName)
		}
	}
}

func TestDefaultRoutePolicyResolver_PlatformDefaultUsed(t *testing.T) {
	resolver := NewDefaultRoutePolicyResolver("least_busy")
	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}

	resolved := resolver.Resolve(rc, model.NewModelCatalog(), "priority")
	if resolved.Strategy != "least_busy" || resolved.RoutingReason != "platform_default" {
		t.Fatalf("expected least_busy/platform_default, got strategy=%q reason=%q", resolved.Strategy, resolved.RoutingReason)
	}
}

// TestPlanner_ModelSpecificKeyPoolSelected verifies that when model-specific key
// pools are configured, the planner selects keys for the correct model, not
// keys from a different model's pool.
func TestPlanner_ModelSpecificKeyPoolSelected(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o-2024-08-06", // upstream name differs from logical name
		BaseURL:      "http://x",
		Priority:     1,
	}})

	pool := model.NewKeyPool()
	// Populate byProvider via SwapKeys so composite key lookup works
	pool.SwapKeys(
		map[string][]model.PoolKey{
			// Key only for gpt-4o (logical model name as index key)
			"openai:gpt-4o": {
				{
					ID:         "model-specific-key",
					ProviderID: "openai",
					Plaintext:  "secret-gpt4o",
					Status:     "enabled",
					Priority:   1,
				},
			},
			// Different key at provider level (should NOT be selected when model-specific exists)
			"openai": {
				{
					ID:         "provider-level-key",
					ProviderID: "openai",
					Plaintext:  "secret-provider",
					Status:     "enabled",
					Priority:   1,
				},
			},
		},
	)

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(plans) == 0 {
		t.Fatal("expected at least one plan")
	}
	// The model-specific key should be selected, NOT the provider-level key
	if plans[0].KeyID != "model-specific-key" {
		t.Errorf("expected model-specific-key, got %s (model-level key pool not working)", plans[0].KeyID)
	}
}

// ---------------------------------------------------------------------------
// Fallback chain expansion (catalog.FallbackModels)
// ---------------------------------------------------------------------------

func newFallbackTestCatalog() *model.ModelCatalog {
	c := model.NewModelCatalog()
	c.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://primary", Priority: 1},
	})
	c.InjectSingleModel("gpt-4o-mini", []model.ModelRoute{
		{ProviderID: "backup", UpstreamName: "gpt-4o-mini", BaseURL: "http://fallback", Priority: 1},
	})
	c.InjectSingleModel("claude-haiku", []model.ModelRoute{
		{ProviderID: "provider-fallback", UpstreamName: "claude-3-5-haiku", BaseURL: "http://fallback-2", Priority: 1},
	})
	c.FallbackModels["gpt-4o"] = "gpt-4o-mini"
	c.FallbackModels["gpt-4o-mini"] = "claude-haiku"
	return c
}

func newFallbackTestPool() *model.KeyPool {
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "kp", ProviderID: "openai", Plaintext: "s", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("backup", []model.PoolKey{{ID: "kb", ProviderID: "backup", Plaintext: "s", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("provider-fallback", []model.PoolKey{{ID: "ka", ProviderID: "provider-fallback", Plaintext: "s", Status: "enabled", Priority: 1}})
	return pool
}

func enableFallback(policy *model.RoutePolicy) *model.RoutePolicy {
	enabled := true
	if policy == nil {
		return &model.RoutePolicy{AllowFallback: &enabled}
	}
	policy.AllowFallback = &enabled
	return policy
}

// MaxFallbackDepth=0 (the default) keeps the planner blind to fallback
// configuration; only primary plans are produced.
func TestDefaultPlanner_FallbackDisabledByDefault(t *testing.T) {
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}

	plans, err := planner.Plan(context.Background(), rc, newFallbackTestCatalog(), newFallbackTestPool())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected only primary plan when fallback disabled, got %d plans: %+v", len(plans), plans)
	}
	if plans[0].LogicalModel != "gpt-4o" || plans[0].IsFallback {
		t.Errorf("expected non-fallback primary plan, got %+v", plans[0])
	}
}

// With depth=1, planner appends the immediate fallback model's plans.
func TestDefaultPlanner_Fallback_Depth1AddsOneModel(t *testing.T) {
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetMaxFallbackDepth(1)
	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", RoutePolicy: enableFallback(nil)}

	plans, err := planner.Plan(context.Background(), rc, newFallbackTestCatalog(), newFallbackTestPool())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("expected primary + 1 fallback = 2 plans, got %d: %+v", len(plans), plans)
	}
	if plans[0].LogicalModel != "gpt-4o" || plans[0].IsFallback {
		t.Errorf("plan[0] should be non-fallback primary, got %+v", plans[0])
	}
	if plans[1].LogicalModel != "gpt-4o-mini" || !plans[1].IsFallback {
		t.Errorf("plan[1] should be fallback gpt-4o-mini, got %+v", plans[1])
	}
}

// Depth=2 walks two steps in the chain.
func TestDefaultPlanner_Fallback_Depth2AddsTwoModels(t *testing.T) {
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetMaxFallbackDepth(2)
	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", RoutePolicy: enableFallback(nil)}

	plans, err := planner.Plan(context.Background(), rc, newFallbackTestCatalog(), newFallbackTestPool())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(plans) != 3 {
		t.Fatalf("expected primary + 2 fallbacks = 3 plans, got %d", len(plans))
	}
	logicals := []string{plans[0].LogicalModel, plans[1].LogicalModel, plans[2].LogicalModel}
	want := []string{"gpt-4o", "gpt-4o-mini", "claude-haiku"}
	for i, w := range want {
		if logicals[i] != w {
			t.Errorf("plan[%d] logical_model = %q, want %q", i, logicals[i], w)
		}
	}
	if plans[0].IsFallback || !plans[1].IsFallback || !plans[2].IsFallback {
		t.Errorf("expected first non-fallback, rest fallback; got [%v %v %v]",
			plans[0].IsFallback, plans[1].IsFallback, plans[2].IsFallback)
	}
}

// AllowedModels on KeyMeta gates fallback expansion: a fallback target the
// key isn't allowed to use must be skipped without aborting the chain.
func TestDefaultPlanner_Fallback_RespectsAllowedModels(t *testing.T) {
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetMaxFallbackDepth(2)
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		RoutePolicy:     enableFallback(nil),
		Meta: &model.KeyMeta{
			EnforceModelWhitelist: true,                               // 2026-05-16 (B 方案): list 仅在 enforce=true 时生效
			AllowedModels:         []string{"gpt-4o", "claude-haiku"}, // skip gpt-4o-mini
		},
	}

	plans, err := planner.Plan(context.Background(), rc, newFallbackTestCatalog(), newFallbackTestPool())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	// Chain walk: gpt-4o (allowed) -> gpt-4o-mini (skipped) -> chain ends
	// because we stop walking as soon as a hop's link target is not allowed.
	// Actually our impl continues the walk: skipped models do not increment
	// the visit, but we still advance `current` to keep traversing — verify
	// what we expect here.
	logicals := make([]string, len(plans))
	for i, p := range plans {
		logicals[i] = p.LogicalModel
	}
	for _, p := range plans {
		if p.LogicalModel == "gpt-4o-mini" {
			t.Errorf("gpt-4o-mini should be skipped (not in AllowedModels), got plans: %v", logicals)
		}
	}
	// Must contain the primary at minimum.
	if len(plans) == 0 || plans[0].LogicalModel != "gpt-4o" {
		t.Fatalf("expected primary gpt-4o present, got %v", logicals)
	}
}

// Cycle detection: a chain that loops back to a visited model stops.
func TestDefaultPlanner_Fallback_CycleDetection(t *testing.T) {
	c := newFallbackTestCatalog()
	c.FallbackModels["claude-haiku"] = "gpt-4o" // creates a cycle
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetMaxFallbackDepth(10) // generous depth to prove cycle stops it
	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", RoutePolicy: enableFallback(nil)}

	plans, err := planner.Plan(context.Background(), rc, c, newFallbackTestPool())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	// gpt-4o, gpt-4o-mini, claude-haiku — cycle prevents revisiting gpt-4o.
	if len(plans) != 3 {
		t.Errorf("expected 3 plans (cycle detected), got %d: %+v", len(plans), plans)
	}
}

// rc.RoutePolicy.AllowFallback=false (X-Route-Allow-Fallback: false)
// short-circuits the chain expansion regardless of MaxFallbackDepth.
// Used by callers who want strict per-request fallback opt-out without
// disabling the platform-wide setting.
func TestDefaultPlanner_Fallback_RoutePolicyAllowFallbackFalse(t *testing.T) {
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetMaxFallbackDepth(2) // platform allows up to depth 2
	disabled := false
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		RoutePolicy:     &model.RoutePolicy{AllowFallback: &disabled},
	}

	plans, err := planner.Plan(context.Background(), rc, newFallbackTestCatalog(), newFallbackTestPool())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected only primary plan when AllowFallback=false, got %d plans: %+v", len(plans), plans)
	}
	if plans[0].LogicalModel != "gpt-4o" || plans[0].IsFallback {
		t.Errorf("expected non-fallback primary plan, got %+v", plans[0])
	}
}

// AllowFallback=true is the default — explicitly setting it behaves the same.
func TestDefaultPlanner_Fallback_RoutePolicyAllowFallbackTrue(t *testing.T) {
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetMaxFallbackDepth(1)
	enabled := true
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		RoutePolicy:     &model.RoutePolicy{AllowFallback: &enabled},
	}

	plans, err := planner.Plan(context.Background(), rc, newFallbackTestCatalog(), newFallbackTestPool())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(plans) != 2 {
		t.Errorf("expected primary + 1 fallback when AllowFallback=true, got %d plans", len(plans))
	}
}

// A missing fallback model in the catalog skips rather than aborts; the
// chain stops at that point but the primary plans are returned.
func TestDefaultPlanner_Fallback_MissingFallbackModelSkipped(t *testing.T) {
	c := model.NewModelCatalog()
	c.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://x", Priority: 1},
	})
	c.FallbackModels["gpt-4o"] = "ghost-model" // not in catalog
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k", ProviderID: "openai", Plaintext: "s", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetMaxFallbackDepth(1)
	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", RoutePolicy: enableFallback(nil)}

	plans, err := planner.Plan(context.Background(), rc, c, pool)
	if err != nil {
		t.Fatalf("expected primary to succeed even if fallback missing, got err=%v", err)
	}
	if len(plans) != 1 || plans[0].LogicalModel != "gpt-4o" {
		t.Errorf("expected only primary plan, got %+v", plans)
	}
}

func TestDefaultPlanner_ResolvesAliasBeforePlanning(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://primary", Priority: 1},
	})
	catalog.AliasModels["gpt-4o-latest"] = "gpt-4o"
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k", ProviderID: "openai", Plaintext: "s", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{Model: "gpt-4o-latest", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(plans) != 1 || plans[0].LogicalModel != "gpt-4o" {
		t.Fatalf("expected alias to resolve to gpt-4o, got %+v", plans)
	}
	if rc.Model != "gpt-4o-latest" {
		t.Fatalf("expected rc.Model to remain requested alias, got %q", rc.Model)
	}
	if rc.ResolvedModel != "gpt-4o" || rc.ModelResolution != "alias" {
		t.Fatalf("expected alias resolution metadata, got resolved=%q reason=%q", rc.ResolvedModel, rc.ModelResolution)
	}
}

// PR-22Z: provider-prefixed model names ("openai/gpt-4o") are rejected
// at ingress before reaching the planner. If a prefixed name somehow
// arrives here, the planner's bare-name resolution path does NOT split
// it — the lookup fails with model_not_found, which is the correct
// fail-safe (the matching ingress chain already returned 400 to the
// client). This test pins that behavior so the legacy splitting path
// doesn't accidentally come back.
func TestDefaultPlanner_ProviderPrefixedModel_NotSplit_FailsLookup(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://openai", Priority: 1},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "ko", ProviderID: "openai", Plaintext: "so", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{Model: "openai/gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}

	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err == nil {
		t.Fatal("planner must NOT split provider/model — expected lookup failure")
	}
}

func TestDefaultPlanner_UnprefixedModelUsesCatalogDefaultOrdering(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://openai", Priority: 1},
		{ProviderID: "azure", UpstreamName: "gpt-4o", BaseURL: "http://azure", Priority: 2},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "ko", ProviderID: "openai", Plaintext: "so", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("azure", []model.PoolKey{{ID: "ka", ProviderID: "azure", Plaintext: "sa", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(plans) < 2 {
		t.Fatalf("expected both provider plans for unprefixed model, got %+v", plans)
	}
	if plans[0].ProviderID != "openai" || plans[0].LogicalModel != "gpt-4o" {
		t.Fatalf("expected catalog default ordering to prefer openai first, got %+v", plans[0])
	}
	if rc.ResolvedModel != "gpt-4o" || rc.ModelResolution != "direct" {
		t.Fatalf("expected direct metadata for unprefixed model, got resolved=%q resolution=%q", rc.ResolvedModel, rc.ModelResolution)
	}
}

// PR-22Z removed: TestDefaultPlanner_ProviderPrefixedAliasResolvesCanonicalModel
// PR-22Z removed: TestDefaultPlanner_ProviderPrefixedLegacyCatalogKeyStillWorks
// Both verified the now-gone provider_prefix resolution path. Catalogs no
// longer accept '/' in model keys (rejected at configsync load), and
// ingress no longer accepts '/' in client-supplied model names.

func TestDefaultPlanner_DegradeTargetRequiresExplicitFallbackOptIn(t *testing.T) {
	catalog := newFallbackTestCatalog()
	pool := newFallbackTestPool()
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		Hints:           model.RoutingHints{DegradeTarget: "gpt-4o-mini"},
		Meta:            &model.KeyMeta{AllowedModels: []string{"gpt-4o", "gpt-4o-mini"}},
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(plans) == 0 || plans[0].LogicalModel != "gpt-4o" {
		t.Fatalf("expected primary model to remain gpt-4o, got %+v", plans)
	}
	if rc.ResolvedModel != "gpt-4o" || rc.ModelResolution != "direct" {
		t.Fatalf("expected direct routing metadata, got resolved=%q reason=%q", rc.ResolvedModel, rc.ModelResolution)
	}
}

func TestDefaultPlanner_DegradeTargetAllowedWhenFallbackEnabled(t *testing.T) {
	catalog := newFallbackTestCatalog()
	pool := newFallbackTestPool()
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		RoutePolicy:     enableFallback(nil),
		Hints:           model.RoutingHints{DegradeTarget: "gpt-4o-mini"},
		Meta:            &model.KeyMeta{AllowedModels: []string{"gpt-4o", "gpt-4o-mini"}},
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(plans) == 0 || plans[0].LogicalModel != "gpt-4o-mini" {
		t.Fatalf("expected degraded primary model gpt-4o-mini, got %+v", plans)
	}
	if rc.Model != "gpt-4o" {
		t.Fatalf("expected rc.Model to remain requested model, got %q", rc.Model)
	}
	if rc.ResolvedModel != "gpt-4o-mini" || rc.ModelResolution != "quota_degrade" {
		t.Fatalf("expected quota degrade metadata, got resolved=%q reason=%q", rc.ResolvedModel, rc.ModelResolution)
	}
}
