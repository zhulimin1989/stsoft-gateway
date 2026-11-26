package routing

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestProductRouteResolver_FailClosedMatrix(t *testing.T) {
	basePolicy := routingProductPolicyFixture("shadow")
	baseIndex := mustRoutingProductRouteIndex(t, basePolicy)
	baseRoutes := routingModelRoutes()

	tests := []struct {
		name       string
		rc         *model.RequestContext
		index      *configsync.ProductRouteIndex
		routes     []model.ModelRoute
		mutate     func(*configsync.ProductRuntimePolicy)
		wantMode   string
		wantCode   string
		wantReason string
	}{
		{
			name:       "product_id missing",
			rc:         &model.RequestContext{ClientCompat: "all"},
			index:      baseIndex,
			routes:     baseRoutes,
			wantMode:   ProductRouteModeNone,
			wantReason: "product_id_missing",
		},
		{
			name:       "policy absent",
			rc:         routingRouteGraphRC("missing_product", "usr_1", nil),
			index:      baseIndex,
			routes:     baseRoutes,
			wantMode:   ProductRouteModeNone,
			wantReason: "route_graph_absent",
		},
		{
			name: "policy absent but key requires product policy",
			rc: func() *model.RequestContext {
				rc := routingRouteGraphRC("missing_product", "usr_1", nil)
				rc.ScopeAttrs = map[string]string{"product_policy_required": "true"}
				return rc
			}(),
			index:      baseIndex,
			routes:     baseRoutes,
			wantMode:   ProductRouteModeEnforce,
			wantCode:   ProductRouteGraphAbsent,
			wantReason: ProductRouteGraphAbsent,
		},
		{
			name:       "assignment miss uses default target",
			rc:         routingRouteGraphRC("prod_coding", "usr_unknown", nil),
			index:      baseIndex,
			routes:     baseRoutes,
			wantMode:   ProductRouteModeShadow,
			wantReason: "default_target",
		},
		{
			name:   "assignment miss without default target fails closed",
			rc:     routingRouteGraphRC("prod_coding", "usr_unknown", nil),
			routes: baseRoutes,
			mutate: func(p *configsync.ProductRuntimePolicy) {
				p.RouteGraph.DefaultTarget = configsync.ProductRouteTarget{}
			},
			wantMode: ProductRouteModeShadow,
			wantCode: ProductRouteDefaultTargetMissing,
		},
		{
			name:   "testing channel blocked in enforce",
			rc:     routingRouteGraphRC("prod_coding", "usr_1", nil),
			routes: baseRoutes,
			mutate: func(p *configsync.ProductRuntimePolicy) {
				p.RouteGraphEnforcement = configsync.ProductRouteEnforcementEnforce
				p.RouteGraph.ProductChannels[1].Status = "testing"
			},
			wantMode: ProductRouteModeEnforce,
			wantCode: ProductRouteChannelTestingBlocked,
		},
		{
			name:   "model denied filters target to empty",
			rc:     routingRouteGraphRC("prod_coding", "usr_1", nil),
			routes: baseRoutes,
			mutate: func(p *configsync.ProductRuntimePolicy) {
				p.RouteGraph.ProductChannels[1].DeniedModels = []string{"kimi-k2.6"}
			},
			wantMode: ProductRouteModeShadow,
			wantCode: ProductRouteModelDenied,
		},
		{
			name:     "routeconfig intersection empty",
			rc:       routingRouteGraphRC("prod_coding", "usr_1", nil),
			index:    baseIndex,
			routes:   []model.ModelRoute{{ProviderID: "pc_other", UpstreamName: "kimi-k2.6"}},
			wantMode: ProductRouteModeShadow,
			wantCode: ProductRouteRouteConfigIntersectionEmpty,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			index := tt.index
			if index == nil {
				policy := routingProductPolicyFixture("shadow")
				if tt.mutate != nil {
					tt.mutate(&policy)
				}
				index = mustRoutingProductRouteIndex(t, policy)
			}
			decision := NewProductRouteResolver(index).Resolve(tt.rc, "kimi-k2.6", tt.routes)
			if decision.Mode != tt.wantMode {
				t.Fatalf("Mode=%q, want %q; decision=%+v", decision.Mode, tt.wantMode, decision)
			}
			if tt.wantReason != "" && decision.DecisionReason != tt.wantReason {
				t.Fatalf("DecisionReason=%q, want %q; decision=%+v", decision.DecisionReason, tt.wantReason, decision)
			}
			if tt.wantCode != "" {
				if decision.Error == nil || decision.Error.Code != tt.wantCode {
					t.Fatalf("Error=%+v, want code %q; decision=%+v", decision.Error, tt.wantCode, decision)
				}
			}
		})
	}
}

func TestProductRouteResolver_ProductPolicyRequiredBypassesEnforceGate(t *testing.T) {
	index := mustRoutingProductRouteIndex(t, routingProductPolicyFixture("shadow"))
	rc := routingRouteGraphRC("missing_product", "usr_1", nil)
	rc.ScopeAttrs = map[string]string{"product_policy_required": "true"}

	decision := NewProductRouteResolver(index).Resolve(rc, "kimi-k2.6", routingModelRoutes())
	shadowed := ApplyProductRouteEnforceGate(decision, false)

	if shadowed.Mode != ProductRouteModeEnforce {
		t.Fatalf("Mode=%q, want enforce; decision=%+v", shadowed.Mode, shadowed)
	}
	if shadowed.Error == nil || shadowed.Error.Code != ProductRouteGraphAbsent {
		t.Fatalf("Error=%+v, want code %q; decision=%+v", shadowed.Error, ProductRouteGraphAbsent, shadowed)
	}
}

func TestDefaultPlanner_ProductRouteShadowDoesNotChangePlansButAuditsDiff(t *testing.T) {
	policy := routingProductPolicyFixture("shadow")
	index := mustRoutingProductRouteIndex(t, policy)
	catalog, keyPool := routingCatalogAndKeyPool()

	rc := routingRouteGraphRC("prod_coding", "usr_1", nil)
	rc.Model = "kimi-k2.6"
	rc.InboundProtocol = "openai"
	rc.Capability = "chat"
	rc.RequestContract = "chat_completions"
	ctx := model.WithRequestContext(context.Background(), rc)

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(routingProviderSnapshot())
	planner.SetProductRouteIndex(index)

	plans, err := planner.Plan(ctx, rc, catalog, keyPool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	got := planProviderIDs(plans)
	want := []string{"pc_101", "pc_102", "pc_default"}
	if !stringSlicesEqual(got, want) {
		t.Fatalf("shadow must not change legacy plan order: got %v want %v", got, want)
	}
	step := findProductRouteStep(rc)
	if step == nil {
		t.Fatalf("expected product route audit step, got %+v", rc.EventDecisionSteps)
	}
	if step.Result != "shadow" {
		t.Fatalf("audit result=%q, want shadow", step.Result)
	}
	diff, _ := step.Attributes["chosen_vs_current_diff"].(map[string]any)
	if diff["route_graph_first_provider"] != "pc_102" || diff["current_first_provider"] != "pc_101" {
		t.Fatalf("unexpected chosen-vs-current diff: %+v", diff)
	}
}

func TestDefaultPlanner_ProductRouteEnforceGateDefaultsShadow(t *testing.T) {
	policy := routingProductPolicyFixture(configsync.ProductRouteEnforcementEnforce)
	index := mustRoutingProductRouteIndex(t, policy)
	catalog, keyPool := routingCatalogAndKeyPool()

	rc := routingRouteGraphRC("prod_coding", "usr_1", nil)
	rc.Model = "kimi-k2.6"
	rc.InboundProtocol = "openai"
	rc.Capability = "chat"
	rc.RequestContract = "chat_completions"

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(routingProviderSnapshot())
	planner.SetProductRouteIndex(index)

	plans, err := planner.Plan(model.WithRequestContext(context.Background(), rc), rc, catalog, keyPool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if got, want := planProviderIDs(plans), []string{"pc_101", "pc_102", "pc_default"}; !stringSlicesEqual(got, want) {
		t.Fatalf("default enforce gate must keep legacy plan order: got %v want %v", got, want)
	}
	step := findProductRouteStep(rc)
	if step == nil {
		t.Fatalf("expected product route audit step, got %+v", rc.EventDecisionSteps)
	}
	if step.Result != ProductRouteModeShadow {
		t.Fatalf("audit result=%q, want shadow when enforce gate is disabled", step.Result)
	}
}

func TestDefaultPlanner_ProductRouteEnforceOnlyFiltersRoutes(t *testing.T) {
	policy := routingProductPolicyFixture(configsync.ProductRouteEnforcementEnforce)
	index := mustRoutingProductRouteIndex(t, policy)
	catalog, keyPool := routingCatalogAndKeyPool()

	rc := routingRouteGraphRC("prod_coding", "usr_1", nil)
	rc.Model = "kimi-k2.6"
	rc.InboundProtocol = "openai"
	rc.Capability = "chat"
	rc.RequestContract = "chat_completions"

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(routingProviderSnapshot())
	planner.SetProductRouteIndex(index)
	planner.SetProductRouteEnforceEnabled(true)

	plans, err := planner.Plan(model.WithRequestContext(context.Background(), rc), rc, catalog, keyPool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if got, want := planProviderIDs(plans), []string{"pc_102"}; !stringSlicesEqual(got, want) {
		t.Fatalf("enforce ONLY plan providers=%v, want %v", got, want)
	}
}

func TestDefaultPlanner_ProductRouteEnforceBlocksRemovedChannel(t *testing.T) {
	cfg := routingRouteGraphModelsGatewayConfig(configsync.ProductRouteEnforcementEnforce)
	index, err := configsync.CompileProductRouteIndex(cfg)
	if err != nil {
		t.Fatalf("CompileProductRouteIndex: %v", err)
	}
	catalog := configsync.NewConfigLoader(nil).BuildModelCatalog(cfg)
	keyPool := routingRouteGraphModelsKeyPool()

	rc := routingRouteGraphRC("prod_route", "user_route", nil)
	rc.Model = "gpt-removed"
	rc.InboundProtocol = "openai"
	rc.Capability = "chat"
	rc.RequestContract = "chat_completions"

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(routingRouteGraphModelsProviderSnapshot())
	planner.SetProductRouteIndex(index)
	planner.SetProductRouteEnforceEnabled(true)

	plans, err := planner.Plan(model.WithRequestContext(context.Background(), rc), rc, catalog, keyPool)
	if err == nil {
		t.Fatalf("Plan returned %d plans for removed-channel model; want product route reject: %+v", len(plans), plans)
	}
	pe, ok := err.(*PlannerError)
	if !ok {
		t.Fatalf("err=%T %v, want *PlannerError", err, err)
	}
	if pe.Reason != ReasonProductRouteFailClosed {
		t.Fatalf("Reason=%q, want %q; attrs=%+v", pe.Reason, ReasonProductRouteFailClosed, pe.Attrs)
	}
	if got := pe.Attrs["error_code"]; got != ProductRouteModelNotAllowed {
		t.Fatalf("error_code=%v, want %s; attrs=%+v", got, ProductRouteModelNotAllowed, pe.Attrs)
	}
}

func TestProductRouteResolver_RejectedEnforcePolicyFailsClosedThroughGate(t *testing.T) {
	index := mustRejectedRoutingProductRouteIndex(t)
	decision := NewProductRouteResolver(index).Resolve(routingRouteGraphRC("prod_coding", "usr_1", nil), "kimi-k2.6", routingModelRoutes())

	if decision.Mode != ProductRouteModeEnforce {
		t.Fatalf("Mode=%q, want enforce; decision=%+v", decision.Mode, decision)
	}
	if decision.DecisionReason != ProductRoutePolicyRejected {
		t.Fatalf("DecisionReason=%q, want %q; decision=%+v", decision.DecisionReason, ProductRoutePolicyRejected, decision)
	}
	if decision.Error == nil || decision.Error.Code != ProductRoutePolicyRejected {
		t.Fatalf("Error=%+v, want code %q; decision=%+v", decision.Error, ProductRoutePolicyRejected, decision)
	}

	shadowed := ApplyProductRouteEnforceGate(decision, false)
	if shadowed.Mode != ProductRouteModeShadow {
		t.Fatalf("gate-off Mode=%q, want shadow; decision=%+v", shadowed.Mode, shadowed)
	}
	if shadowed.DecisionReason != ProductRouteEnforceGateShadowed {
		t.Fatalf("gate-off reason=%q, want %q; decision=%+v", shadowed.DecisionReason, ProductRouteEnforceGateShadowed, shadowed)
	}
	if shadowed.Error == nil || shadowed.Error.Code != ProductRoutePolicyRejected {
		t.Fatalf("gate-off must retain audit error; decision=%+v", shadowed)
	}
}

func TestDefaultPlanner_RejectedEnforcePolicyObeysProductRouteGate(t *testing.T) {
	index := mustRejectedRoutingProductRouteIndex(t)
	catalog, keyPool := routingCatalogAndKeyPool()

	rc := routingRouteGraphRC("prod_coding", "usr_1", nil)
	rc.Model = "kimi-k2.6"
	rc.InboundProtocol = "openai"
	rc.Capability = "chat"
	rc.RequestContract = "chat_completions"

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(routingProviderSnapshot())
	planner.SetProductRouteIndex(index)

	plans, err := planner.Plan(model.WithRequestContext(context.Background(), rc), rc, catalog, keyPool)
	if err != nil {
		t.Fatalf("gate-off Plan: %v", err)
	}
	if got, want := planProviderIDs(plans), []string{"pc_101", "pc_102", "pc_default"}; !stringSlicesEqual(got, want) {
		t.Fatalf("gate-off plans=%v, want legacy providers %v", got, want)
	}
	step := findProductRouteStep(rc)
	if step == nil {
		t.Fatalf("expected product route audit step, got %+v", rc.EventDecisionSteps)
	}
	if step.Result != ProductRouteModeShadow {
		t.Fatalf("gate-off audit result=%q, want shadow", step.Result)
	}

	rc = routingRouteGraphRC("prod_coding", "usr_1", nil)
	rc.Model = "kimi-k2.6"
	rc.InboundProtocol = "openai"
	rc.Capability = "chat"
	rc.RequestContract = "chat_completions"
	planner.SetProductRouteEnforceEnabled(true)

	plans, err = planner.Plan(model.WithRequestContext(context.Background(), rc), rc, catalog, keyPool)
	if err == nil {
		t.Fatalf("gate-on Plan returned %d plans, want product route fail-closed", len(plans))
	}
	pe, ok := err.(*PlannerError)
	if !ok {
		t.Fatalf("err=%T %v, want *PlannerError", err, err)
	}
	if pe.Reason != ReasonProductRouteFailClosed {
		t.Fatalf("Reason=%q, want %q; attrs=%+v", pe.Reason, ReasonProductRouteFailClosed, pe.Attrs)
	}
	if got := pe.Attrs["error_code"]; got != ProductRoutePolicyRejected {
		t.Fatalf("error_code=%v, want %s; attrs=%+v", got, ProductRoutePolicyRejected, pe.Attrs)
	}
}

func TestDefaultPlanner_ProductRouteEnforceAllowsRouteGraphModel(t *testing.T) {
	cfg := routingRouteGraphModelsGatewayConfig(configsync.ProductRouteEnforcementEnforce)
	index, err := configsync.CompileProductRouteIndex(cfg)
	if err != nil {
		t.Fatalf("CompileProductRouteIndex: %v", err)
	}
	catalog := configsync.NewConfigLoader(nil).BuildModelCatalog(cfg)
	keyPool := routingRouteGraphModelsKeyPool()

	rc := routingRouteGraphRC("prod_route", "user_route", nil)
	rc.Model = "gpt-allowed"
	rc.InboundProtocol = "openai"
	rc.Capability = "chat"
	rc.RequestContract = "chat_completions"

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(routingRouteGraphModelsProviderSnapshot())
	planner.SetProductRouteIndex(index)
	planner.SetProductRouteEnforceEnabled(true)

	plans, err := planner.Plan(model.WithRequestContext(context.Background(), rc), rc, catalog, keyPool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if got, want := planProviderIDs(plans), []string{"pc_allowed"}; !stringSlicesEqual(got, want) {
		t.Fatalf("route_graph model providers=%v, want %v", got, want)
	}
}

func TestDefaultPlanner_ProductRouteEnforcePreferAppendsDefault(t *testing.T) {
	policy := routingProductPolicyFixture(configsync.ProductRouteEnforcementEnforce)
	policy.RouteGraph.Assignments[0].Mode = configsync.ProductRouteAssignmentPrefer
	index := mustRoutingProductRouteIndex(t, policy)
	catalog, keyPool := routingCatalogAndKeyPool()

	rc := routingRouteGraphRC("prod_coding", "usr_1", nil)
	rc.Model = "kimi-k2.6"
	rc.InboundProtocol = "openai"
	rc.Capability = "chat"
	rc.RequestContract = "chat_completions"

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(routingProviderSnapshot())
	planner.SetProductRouteIndex(index)
	planner.SetProductRouteEnforceEnabled(true)

	plans, err := planner.Plan(model.WithRequestContext(context.Background(), rc), rc, catalog, keyPool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if got, want := planProviderIDs(plans), []string{"pc_102", "pc_default"}; !stringSlicesEqual(got, want) {
		t.Fatalf("enforce PREFER plan providers=%v, want %v", got, want)
	}
}

func routingProductPolicyFixture(enforcement string) configsync.ProductRuntimePolicy {
	if enforcement == "" {
		enforcement = configsync.ProductRouteEnforcementShadow
	}
	return configsync.ProductRuntimePolicy{
		SchemaVersion:         configsync.ProductRuntimePolicySchemaVersion,
		Revision:              1001,
		ProductID:             "prod_coding",
		Status:                "active",
		RouteGraphRequired:    true,
		RouteGraphEnforcement: enforcement,
		RouteGraph: configsync.ProductRouteGraph{
			SchemaVersion: configsync.ProductRouteGraphSchemaVersion,
			DefaultTarget: configsync.ProductRouteTarget{TargetType: configsync.ProductRouteTargetProductChannel, TargetID: "pc_default"},
			Groups: []configsync.ProductRouteGroup{{
				ID:       "grp_primary",
				Status:   "active",
				Strategy: configsync.ProductRouteStrategyPriorityFailover,
				Members: []configsync.ProductRouteGroupMember{
					{ProductChannelID: "pc_102", ChannelID: "kimi-main", ProviderID: "pc_102", Priority: 1, Weight: 100, Role: configsync.ProductRouteMemberRolePrimary},
				},
			}},
			ProductChannels: []configsync.ProductRouteChannel{
				{ID: "pc_101", ChannelID: "legacy-main", ProviderID: "pc_101", AllowedModels: []string{"kimi-k2.6"}, Priority: 1, Weight: 100, Status: "active"},
				{ID: "pc_102", ChannelID: "routegraph-main", ProviderID: "pc_102", AllowedModels: []string{"kimi-k2.6"}, Priority: 1, Weight: 100, Status: "active"},
				{ID: "pc_default", ChannelID: "default", ProviderID: "pc_default", AllowedModels: []string{"kimi-k2.6"}, Priority: 9, Weight: 10, Status: "active"},
			},
			Assignments: []configsync.ProductRouteAssignment{{
				ID:                  "asg_user",
				ProductID:           "prod_coding",
				SubjectType:         configsync.ProductRouteSubjectUser,
				SubjectID:           "usr_1",
				ModelPattern:        "kimi-*",
				ClientCompatibility: "all",
				TargetType:          configsync.ProductRouteTargetGroup,
				TargetID:            "grp_primary",
				Mode:                configsync.ProductRouteAssignmentOnly,
				Priority:            10,
			}},
		},
	}
}

func mustRoutingProductRouteIndex(t *testing.T, policies ...configsync.ProductRuntimePolicy) *configsync.ProductRouteIndex {
	t.Helper()
	cfg := routingGatewayConfig(policies...)
	index, err := configsync.CompileProductRouteIndex(cfg)
	if err != nil {
		t.Fatalf("CompileProductRouteIndex: %v", err)
	}
	if len(index.Rejections()) > 0 {
		t.Fatalf("unexpected route index rejections: %+v", index.Rejections())
	}
	return index
}

func mustRejectedRoutingProductRouteIndex(t *testing.T) *configsync.ProductRouteIndex {
	t.Helper()
	policy := routingProductPolicyFixture(configsync.ProductRouteEnforcementEnforce)
	policy.RouteGraph.ProductChannels[1].ProviderID = "pc_missing"

	cfg := routingGatewayConfig(policy)
	index, err := configsync.CompileProductRouteIndex(cfg)
	if err != nil {
		t.Fatalf("CompileProductRouteIndex: %v", err)
	}
	if _, ok := index.ProductFailClosed("prod_coding"); !ok {
		t.Fatalf("prod_coding must be marked fail-closed; rejections=%+v", index.Rejections())
	}
	return index
}

func routingGatewayConfig(policies ...configsync.ProductRuntimePolicy) *configsync.GatewayConfig {
	policyMap := make(map[string]configsync.ProductRuntimePolicy, len(policies))
	for _, policy := range policies {
		policyMap[policy.ProductID] = policy
	}
	return &configsync.GatewayConfig{
		ModelCatalog: map[string]configsync.ModelCatalogEntry{
			"kimi-k2.6": {ModelID: "kimi-k2.6", Capabilities: []string{"chat"}, MaxOutput: 8192},
		},
		Routes: map[string]configsync.RouteConfig{
			"kimi-k2.6": {ModelID: "kimi-k2.6", Providers: []configsync.RouteEntry{
				{ProviderID: "pc_101", UpstreamModel: "kimi-k2.6", Priority: 1, Weight: 100, Status: "active"},
				{ProviderID: "pc_102", UpstreamModel: "kimi-k2.6", Priority: 2, Weight: 100, Status: "active"},
				{ProviderID: "pc_default", UpstreamModel: "kimi-k2.6", Priority: 3, Weight: 10, Status: "active"},
			}},
		},
		Providers: map[string]configsync.ProviderInfo{
			"pc_101":     {ID: "pc_101", BaseURL: "https://pc101.example", Status: "active"},
			"pc_102":     {ID: "pc_102", BaseURL: "https://pc102.example", Status: "active"},
			"pc_default": {ID: "pc_default", BaseURL: "https://default.example", Status: "active"},
		},
		KeyPools: map[string]configsync.KeyPoolConfig{
			"pc_101":     {Meta: configsync.KeyPoolMeta{ProviderID: "pc_101"}},
			"pc_102":     {Meta: configsync.KeyPoolMeta{ProviderID: "pc_102"}},
			"pc_default": {Meta: configsync.KeyPoolMeta{ProviderID: "pc_default"}},
		},
		Platform:        &configsync.PlatformConfig{},
		ProductPolicies: policyMap,
	}
}

func routingCatalogAndKeyPool() (*model.ModelCatalog, *model.KeyPool) {
	cfg := routingGatewayConfig()
	catalog := configsync.NewConfigLoader(nil).BuildModelCatalog(cfg)
	keyPool := model.NewKeyPool()
	for _, providerID := range []string{"pc_101", "pc_102", "pc_default"} {
		keyPool.SetProviderKeys(providerID, []model.PoolKey{{
			ID:         providerID + "_key",
			ProviderID: providerID,
			Plaintext:  "sk-test",
			Status:     model.PoolKeyStatusEnabled,
			Priority:   1,
		}})
	}
	return catalog, keyPool
}

func routingModelRoutes() []model.ModelRoute {
	catalog, _ := routingCatalogAndKeyPool()
	return catalog.Resolve("kimi-k2.6")
}

func routingProviderSnapshot() MapProviderSnapshot {
	bindings := testProtocolBindings("openai")
	return MapProviderSnapshot{
		"pc_101":     {ID: "pc_101", ProtocolBindings: bindings},
		"pc_102":     {ID: "pc_102", ProtocolBindings: bindings},
		"pc_default": {ID: "pc_default", ProtocolBindings: bindings},
	}
}

func routingRouteGraphModelsGatewayConfig(enforcement string) *configsync.GatewayConfig {
	return &configsync.GatewayConfig{
		ModelCatalog: map[string]configsync.ModelCatalogEntry{
			"gpt-allowed": {ModelID: "gpt-allowed", Capabilities: []string{"chat"}, MaxOutput: 4096},
			"gpt-removed": {ModelID: "gpt-removed", Capabilities: []string{"chat"}, MaxOutput: 4096},
		},
		Routes: map[string]configsync.RouteConfig{
			"gpt-allowed": {ModelID: "gpt-allowed", Providers: []configsync.RouteEntry{
				{ProviderID: "pc_allowed", UpstreamModel: "gpt-allowed", Priority: 1, Weight: 100, Status: "active"},
			}},
			"gpt-removed": {ModelID: "gpt-removed", Providers: []configsync.RouteEntry{
				{ProviderID: "pc_removed", UpstreamModel: "gpt-removed", Priority: 1, Weight: 100, Status: "active"},
			}},
		},
		Providers: map[string]configsync.ProviderInfo{
			"pc_allowed": {ID: "pc_allowed", BaseURL: "https://allowed.example", Status: "active"},
			"pc_removed": {ID: "pc_removed", BaseURL: "https://removed.example", Status: "active"},
		},
		KeyPools: map[string]configsync.KeyPoolConfig{
			"pc_allowed": {Meta: configsync.KeyPoolMeta{ProviderID: "pc_allowed"}},
			"pc_removed": {Meta: configsync.KeyPoolMeta{ProviderID: "pc_removed"}},
		},
		Platform: &configsync.PlatformConfig{},
		ProductPolicies: map[string]configsync.ProductRuntimePolicy{
			"prod_route": {
				SchemaVersion:         configsync.ProductRuntimePolicySchemaVersion,
				ProductID:             "prod_route",
				Status:                "active",
				Revision:              2001,
				RouteGraphRequired:    true,
				RouteGraphEnforcement: enforcement,
				RouteGraph: configsync.ProductRouteGraph{
					SchemaVersion: configsync.ProductRouteGraphSchemaVersion,
					DefaultTarget: configsync.ProductRouteTarget{
						TargetType: configsync.ProductRouteTargetProductChannel,
						TargetID:   "pc_allowed",
					},
					ProductChannels: []configsync.ProductRouteChannel{
						{
							ID:            "pc_allowed",
							ChannelID:     "ch_allowed",
							ProviderID:    "pc_allowed",
							Status:        "active",
							AllowedModels: []string{"gpt-allowed"},
							Priority:      1,
							Weight:        100,
						},
					},
					Assignments: []configsync.ProductRouteAssignment{{
						ID:           "assign-user",
						ProductID:    "prod_route",
						SubjectType:  configsync.ProductRouteSubjectUser,
						SubjectID:    "user_route",
						ModelPattern: "*",
						TargetType:   configsync.ProductRouteTargetProductChannel,
						TargetID:     "pc_allowed",
						Mode:         configsync.ProductRouteAssignmentOnly,
						Priority:     1,
					}},
				},
			},
		},
	}
}

func routingRouteGraphModelsKeyPool() *model.KeyPool {
	keyPool := model.NewKeyPool()
	for _, providerID := range []string{"pc_allowed", "pc_removed"} {
		keyPool.SetProviderKeys(providerID, []model.PoolKey{{
			ID:         providerID + "_key",
			ProviderID: providerID,
			Plaintext:  "sk-test",
			Status:     model.PoolKeyStatusEnabled,
			Priority:   1,
		}})
	}
	return keyPool
}

func routingRouteGraphModelsProviderSnapshot() MapProviderSnapshot {
	bindings := testProtocolBindings("openai")
	return MapProviderSnapshot{
		"pc_allowed": {ID: "pc_allowed", ProtocolBindings: bindings},
		"pc_removed": {ID: "pc_removed", ProtocolBindings: bindings},
	}
}

func routingRouteGraphRC(productID, userID string, segments []string) *model.RequestContext {
	return &model.RequestContext{
		ProductID:    productID,
		UserID:       userID,
		SegmentIDs:   segments,
		ClientCompat: "all",
	}
}

func planProviderIDs(plans []model.AttemptPlan) []string {
	out := make([]string, 0, len(plans))
	for _, plan := range plans {
		out = append(out, plan.ProviderID)
	}
	return out
}

func findProductRouteStep(rc *model.RequestContext) *model.RequestEventDecisionStep {
	for i := range rc.EventDecisionSteps {
		if rc.EventDecisionSteps[i].Component == "product_route_resolver" {
			return &rc.EventDecisionSteps[i]
		}
	}
	return nil
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
