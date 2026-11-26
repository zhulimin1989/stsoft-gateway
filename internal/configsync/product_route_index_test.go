package configsync

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestLoadAll_ProductPoliciesBuildsRouteIndex(t *testing.T) {
	redis := newMockHashRedis()
	seedProductRouteRuntime(redis)

	loader := NewConfigLoader(redis)
	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}

	if len(cfg.ProductPolicies) != 1 {
		t.Fatalf("ProductPolicies len=%d, want 1", len(cfg.ProductPolicies))
	}
	if cfg.ProductRouteIndex == nil {
		t.Fatal("ProductRouteIndex must be installed")
	}
	graph, ok := cfg.ProductRouteIndex.Get("prod_coding")
	if !ok {
		t.Fatalf("compiled graph for prod_coding missing: %+v", cfg.ProductRouteIndex)
	}
	if graph.PolicyRevision != 42 || graph.RouteGraphRevision != 42 {
		t.Fatalf("revision fields not carried: %+v", graph)
	}
	assignments := graph.AssignmentsForSubject("USER", "usr_1")
	if len(assignments) != 1 || assignments[0].ID != "asg_user_only" {
		t.Fatalf("USER assignment index mismatch: %+v", assignments)
	}
	group, ok := graph.Group("grp_primary")
	if !ok {
		t.Fatal("compiled group grp_primary missing")
	}
	if len(group.PrimaryMembers) != 2 {
		t.Fatalf("primary group members=%d, want 2", len(group.PrimaryMembers))
	}
	if group.PrimaryMembers[0].ProviderID != "pc_101" {
		t.Fatalf("provider_id must stay channelized pc_<product_channel_id>, got %+v", group.PrimaryMembers[0])
	}
}

func TestReloadProductPolicies_RejectsFutureSchemaVersion(t *testing.T) {
	redis := newMockHashRedis()
	seedProductRouteRuntime(redis)
	loader := NewConfigLoader(redis)
	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	before := cfg.ProductRouteIndex

	future := productRouteRuntimePolicyFixture()
	future.SchemaVersion = ProductRuntimePolicySchemaVersion + 1
	raw, _ := json.Marshal(future)
	redis.hset(KeyProductPolicies, future.ProductID, string(raw))

	err = loader.ReloadProductPolicies(context.Background(), cfg)
	if !errors.Is(err, ErrFutureSchemaVersion) {
		t.Fatalf("ReloadProductPolicies error=%v, want ErrFutureSchemaVersion", err)
	}
	if cfg.ProductRouteIndex != before {
		t.Fatal("future product policy schema must not replace last-good index")
	}
}

func TestReloadProductPolicies_InvalidReferenceKeepsLastGoodIndex(t *testing.T) {
	redis := newMockHashRedis()
	seedProductRouteRuntime(redis)
	loader := NewConfigLoader(redis)
	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	before := cfg.ProductRouteIndex

	next := productRouteRuntimePolicyFixture()
	next.RouteGraph.ProductChannels[0].ProviderID = "pc_missing"
	next.RouteGraph.Groups[0].Members[0].ProviderID = "pc_missing"
	raw, _ := json.Marshal(next)
	redis.hset(KeyProductPolicies, next.ProductID, string(raw))

	if err := loader.ReloadProductPolicies(context.Background(), cfg); err != nil {
		t.Fatalf("ReloadProductPolicies should keep last-good without aborting on bad references: %v", err)
	}
	graph, ok := cfg.ProductRouteIndex.Get("prod_coding")
	if !ok {
		t.Fatal("invalid route_graph reference with previous last-good must retain compiled product")
	}
	if beforeGraph, _ := before.Get("prod_coding"); graph != beforeGraph {
		t.Fatalf("retained graph=%+v, want previous graph=%+v", graph, beforeGraph)
	}
	if len(cfg.ProductRouteIndex.Rejections()) == 0 {
		t.Fatal("invalid route_graph reference must be recorded for audit")
	}
	if _, failClosed := cfg.ProductRouteIndex.ProductFailClosed("prod_coding"); failClosed {
		t.Fatal("product with previous last-good must not be marked fail-closed")
	}
}

func TestCompileProductRouteIndex_ProviderEntitlementProviderMayHaveNoKeyPool(t *testing.T) {
	cfg := singleProviderProductRouteConfig(model.CredentialSourceProviderEntitlement)

	idx, err := CompileProductRouteIndex(cfg)
	if err != nil {
		t.Fatalf("CompileProductRouteIndex: %v", err)
	}
	if _, ok := idx.Get("prod_coding"); !ok {
		t.Fatalf("provider_entitlement provider without keypool must compile; rejections=%+v", idx.Rejections())
	}

	cfg = singleProviderProductRouteConfig("")
	idx, err = CompileProductRouteIndex(cfg)
	if err != nil {
		t.Fatalf("CompileProductRouteIndex ordinary provider: %v", err)
	}
	if _, ok := idx.Get("prod_coding"); ok {
		t.Fatal("ordinary provider without keypool must not compile route_graph")
	}
	if len(idx.Rejections()) == 0 || !strings.Contains(idx.Rejections()[0].Detail, `missing from keypool`) {
		t.Fatalf("ordinary provider missing keypool must be audited, rejections=%+v", idx.Rejections())
	}
}

func TestBuildProductRouteIndex_IsolatesRejectedPolicyFromValidProduct(t *testing.T) {
	cfg := productRouteIsolationGatewayConfig()
	payg := isolatedProductPolicy("prod_payg", "pc_payg", ProductRouteEnforcementEnforce, true)
	resale := isolatedProductPolicy("codingplan-resale", "pc_missing", ProductRouteEnforcementEnforce, true)

	idx, err := buildProductRouteIndex(cfg, map[string]ProductRuntimePolicy{
		payg.ProductID:   payg,
		resale.ProductID: resale,
	}, EmptyProductRouteIndex())
	if err != nil {
		t.Fatalf("buildProductRouteIndex: %v", err)
	}

	paygGraph, ok := idx.Get("prod_payg")
	if !ok {
		t.Fatalf("valid PAYG enforce policy must compile despite resale rejection; rejections=%+v", idx.Rejections())
	}
	if paygGraph.Enforcement != ProductRouteEnforcementEnforce {
		t.Fatalf("PAYG enforcement=%q, want enforce", paygGraph.Enforcement)
	}
	if _, ok := idx.Get("codingplan-resale"); ok {
		t.Fatal("rejected product without last-good must not compile a graph")
	}
	rej, ok := idx.ProductFailClosed("codingplan-resale")
	if !ok {
		t.Fatalf("bad enforce product without last-good must be marked fail-closed; rejections=%+v", idx.Rejections())
	}
	if rej.BadProviderID != "pc_missing" {
		t.Fatalf("BadProviderID=%q, want pc_missing; rejection=%+v", rej.BadProviderID, rej)
	}
	if len(idx.Rejections()) != 1 || idx.Rejections()[0].ProductID != "codingplan-resale" {
		t.Fatalf("rejections=%+v, want one per-product resale rejection", idx.Rejections())
	}
}

func TestBuildProductRouteIndex_RejectedProductKeepsOnlyItsLastGood(t *testing.T) {
	cfg := productRouteIsolationGatewayConfig()
	previousPolicy := isolatedProductPolicy("codingplan-resale", "pc_resale", ProductRouteEnforcementEnforce, true)
	previous, err := buildProductRouteIndex(cfg, map[string]ProductRuntimePolicy{
		previousPolicy.ProductID: previousPolicy,
	}, EmptyProductRouteIndex())
	if err != nil {
		t.Fatalf("previous buildProductRouteIndex: %v", err)
	}
	beforeGraph, ok := previous.Get("codingplan-resale")
	if !ok {
		t.Fatal("previous last-good graph missing")
	}

	nextPolicy := isolatedProductPolicy("codingplan-resale", "pc_missing", ProductRouteEnforcementEnforce, true)
	next, err := buildProductRouteIndex(cfg, map[string]ProductRuntimePolicy{
		nextPolicy.ProductID: nextPolicy,
	}, previous)
	if err != nil {
		t.Fatalf("next buildProductRouteIndex: %v", err)
	}

	afterGraph, ok := next.Get("codingplan-resale")
	if !ok {
		t.Fatal("rejected product with previous last-good must retain that product")
	}
	if afterGraph != beforeGraph {
		t.Fatalf("after graph=%+v, want previous graph=%+v", afterGraph, beforeGraph)
	}
	if _, failClosed := next.ProductFailClosed("codingplan-resale"); failClosed {
		t.Fatal("last-good retention must not also mark product fail-closed")
	}
	if rejections := next.Rejections(); len(rejections) != 1 || rejections[0].ProductID != "codingplan-resale" {
		t.Fatalf("rejections=%+v, want one per-product rejection", rejections)
	}
}

func TestBuildProductRouteIndex_RejectedShadowPolicySkipsWithoutFailClosed(t *testing.T) {
	cfg := productRouteIsolationGatewayConfig()
	shadow := isolatedProductPolicy("codingplan-resale", "pc_missing", ProductRouteEnforcementShadow, false)

	idx, err := buildProductRouteIndex(cfg, map[string]ProductRuntimePolicy{
		shadow.ProductID: shadow,
	}, EmptyProductRouteIndex())
	if err != nil {
		t.Fatalf("buildProductRouteIndex: %v", err)
	}

	if _, ok := idx.Get("codingplan-resale"); ok {
		t.Fatal("bad shadow product without last-good must be skipped")
	}
	if _, failClosed := idx.ProductFailClosed("codingplan-resale"); failClosed {
		t.Fatal("bad shadow product without last-good must not be marked fail-closed")
	}
	if rejections := idx.Rejections(); len(rejections) != 1 || rejections[0].ProductID != "codingplan-resale" {
		t.Fatalf("rejections=%+v, want one per-product rejection", rejections)
	}
}

func singleProviderProductRouteConfig(credentialSource string) *GatewayConfig {
	provider := ProviderInfo{
		ID:               "pc_101",
		Status:           "active",
		CredentialSource: credentialSource,
	}
	return &GatewayConfig{
		Providers: map[string]ProviderInfo{"pc_101": provider},
		Routes: map[string]RouteConfig{
			"kimi-k2.6": {
				ModelID: "kimi-k2.6",
				Providers: []RouteEntry{
					{ProviderID: "pc_101", UpstreamModel: "kimi-k2.6", Priority: 1, Status: "active"},
				},
			},
		},
		KeyPools: map[string]KeyPoolConfig{},
		ProductPolicies: map[string]ProductRuntimePolicy{
			"prod_coding": singleProviderProductPolicy("pc_101"),
		},
	}
}

func productRouteIsolationGatewayConfig() *GatewayConfig {
	providers := map[string]ProviderInfo{}
	routes := map[string]RouteConfig{}
	keyPools := map[string]KeyPoolConfig{}
	for _, providerID := range []string{"pc_payg", "pc_resale"} {
		providers[providerID] = ProviderInfo{ID: providerID, Status: "active"}
		routes["model_"+providerID] = RouteConfig{
			ModelID: "model_" + providerID,
			Providers: []RouteEntry{{
				ProviderID:    providerID,
				UpstreamModel: "model_" + providerID,
				Priority:      1,
				Weight:        100,
				Status:        "active",
				Capabilities:  []string{"chat"},
			}},
		}
		keyPools[providerID] = KeyPoolConfig{Meta: KeyPoolMeta{ProviderID: providerID}}
	}
	return &GatewayConfig{
		Providers: providers,
		Routes:    routes,
		KeyPools:  keyPools,
		Platform:  &PlatformConfig{},
	}
}

func isolatedProductPolicy(productID, providerID, enforcement string, required bool) ProductRuntimePolicy {
	return ProductRuntimePolicy{
		SchemaVersion:         ProductRuntimePolicySchemaVersion,
		Revision:              77,
		ProductID:             productID,
		Status:                "active",
		RouteGraphRequired:    required,
		RouteGraphEnforcement: enforcement,
		RouteGraph: ProductRouteGraph{
			SchemaVersion: ProductRouteGraphSchemaVersion,
			DefaultTarget: ProductRouteTarget{TargetType: ProductRouteTargetProductChannel, TargetID: providerID},
			ProductChannels: []ProductRouteChannel{{
				ID:            providerID,
				ChannelID:     "ch_" + providerID,
				ProviderID:    providerID,
				AllowedModels: []string{"model_" + providerID},
				Priority:      1,
				Weight:        100,
				Status:        "active",
			}},
		},
	}
}

func singleProviderProductPolicy(providerID string) ProductRuntimePolicy {
	return ProductRuntimePolicy{
		SchemaVersion:         ProductRuntimePolicySchemaVersion,
		Revision:              1,
		ProductID:             "prod_coding",
		Status:                "active",
		RouteGraphRequired:    true,
		RouteGraphEnforcement: "shadow",
		RouteGraph: ProductRouteGraph{
			SchemaVersion: ProductRouteGraphSchemaVersion,
			DefaultTarget: ProductRouteTarget{TargetType: ProductRouteTargetProductChannel, TargetID: providerID},
			ProductChannels: []ProductRouteChannel{
				{ID: providerID, ChannelID: "kimi-main", ProviderID: providerID, AllowedModels: []string{"kimi-k2.6"}, Priority: 1, Weight: 100, Status: "active"},
			},
		},
	}
}

func seedProductRouteRuntime(redis *mockHashRedis) {
	// Isolate this fixture from seedAll because route_graph tests need the
	// channelized provider_id invariant across providers, routes, and keypools.
	modelEntry, _ := json.Marshal(ModelCatalogEntry{
		ModelID:       "kimi-k2.6",
		Capabilities:  []string{"chat"},
		ContextWindow: 128000,
		MaxOutput:     8192,
		OwnedBy:       "kimi",
	})
	redis.hset(KeyModelCatalog, "kimi-k2.6", string(modelEntry))

	route, _ := json.Marshal(RouteConfig{
		ModelID: "kimi-k2.6",
		Providers: []RouteEntry{
			{ProviderID: "pc_101", UpstreamModel: "kimi-k2.6", Priority: 1, Weight: 100, Status: "active"},
			{ProviderID: "pc_102", UpstreamModel: "kimi-k2.6", Priority: 2, Weight: 50, Status: "active"},
			{ProviderID: "pc_default", UpstreamModel: "kimi-k2.6", Priority: 3, Weight: 10, Status: "active"},
		},
		ProviderStrategy: "priority",
	})
	redis.hset(KeyRoutes, "kimi-k2.6", string(route))

	for _, providerID := range []string{"pc_101", "pc_102", "pc_default"} {
		provider, _ := json.Marshal(testOpenAIProvider(providerID, providerID, "https://"+providerID+".example"))
		redis.hset(KeyProviders, providerID, string(provider))
		meta, _ := json.Marshal(KeyPoolMeta{ProviderID: providerID, Strategy: "priority"})
		redis.hset(KeyKeyPoolMeta, providerID, string(meta))
		key, _ := json.Marshal(KeyPoolEntry{KeyID: providerID + "_key", Plaintext: "sk-test", Priority: 1, Status: "enabled"})
		redis.hset(KeyPoolKey(providerID), providerID+"_key", string(key))
	}

	policy := productRouteRuntimePolicyFixture()
	raw, _ := json.Marshal(policy)
	redis.hset(KeyProductPolicies, policy.ProductID, string(raw))
}

func productRouteRuntimePolicyFixture() ProductRuntimePolicy {
	return ProductRuntimePolicy{
		SchemaVersion:         ProductRuntimePolicySchemaVersion,
		Revision:              42,
		ProductID:             "prod_coding",
		Status:                "active",
		RouteGraphRequired:    true,
		RouteGraphEnforcement: "shadow",
		RouteGraph: ProductRouteGraph{
			SchemaVersion: ProductRouteGraphSchemaVersion,
			DefaultTarget: ProductRouteTarget{TargetType: ProductRouteTargetProductChannel, TargetID: "pc_default"},
			Groups: []ProductRouteGroup{{
				ID:       "grp_primary",
				Code:     "primary",
				Status:   "active",
				Strategy: ProductRouteStrategyPriorityFailover,
				Members: []ProductRouteGroupMember{
					{ProductChannelID: "pc_101", ChannelID: "kimi-main", ProviderID: "pc_101", Priority: 1, Weight: 100, Role: ProductRouteMemberRolePrimary, MaxRPM: 500, MaxTPM: 100000},
					{ProductChannelID: "pc_102", ChannelID: "kimi-backup", ProviderID: "pc_102", Priority: 2, Weight: 50, Role: ProductRouteMemberRolePrimary},
					{ProductChannelID: "pc_102", ChannelID: "kimi-shadow", ProviderID: "pc_102", Priority: 99, Weight: 1, Role: ProductRouteMemberRoleShadow},
				},
			}},
			ProductChannels: []ProductRouteChannel{
				{ID: "pc_101", ChannelID: "kimi-main", ProviderID: "pc_101", AllowedModels: []string{"kimi-k2.6"}, Priority: 1, Weight: 100, MaxRPM: 500, MaxTPM: 100000, Status: "active"},
				{ID: "pc_102", ChannelID: "kimi-backup", ProviderID: "pc_102", AllowedModels: []string{"kimi-k2.6"}, Priority: 2, Weight: 50, Status: "active"},
				{ID: "pc_default", ChannelID: "kimi-default", ProviderID: "pc_default", AllowedModels: []string{"kimi-k2.6"}, Priority: 3, Weight: 10, Status: "active"},
			},
			Assignments: []ProductRouteAssignment{
				{ID: "asg_user_only", ProductID: "prod_coding", SubjectType: ProductRouteSubjectUser, SubjectID: "usr_1", ModelPattern: "kimi-*", ClientCompatibility: "all", TargetType: ProductRouteTargetGroup, TargetID: "grp_primary", Mode: ProductRouteAssignmentOnly, Priority: 20},
				{ID: "asg_segment_prefer", ProductID: "prod_coding", SubjectType: ProductRouteSubjectUserSegment, SubjectID: "seg_vip", ModelPattern: "*", TargetType: ProductRouteTargetProductChannel, TargetID: "pc_102", Mode: ProductRouteAssignmentPrefer, Priority: 10},
			},
		},
	}
}
