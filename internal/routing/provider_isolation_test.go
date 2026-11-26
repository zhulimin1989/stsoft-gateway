package routing

import (
	"context"
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// providerInfoWithIsolation builds a ProviderInfo with isolation fields
// already normalized as G1's UnmarshalJSON would produce (VisibilityPresent
// set true, AllowedRouteKinds populated). Tests that want to simulate a
// legacy provider missing the fields should use legacyProviderInfo instead.
func providerInfoWithIsolation(id, visibility, credSource string, routeKinds []string, scope *configsync.OwnerScope) configsync.ProviderInfo {
	return configsync.ProviderInfo{
		ID:                id,
		Status:            "active",
		Visibility:        visibility,
		VisibilityPresent: true,
		CredentialSource:  credSource,
		AllowedRouteKinds: routeKinds,
		OwnerScope:        scope,
		ProtocolBindings:  testProtocolBindings("openai"),
	}
}

// legacyProviderInfo simulates a stored provider published before the G1
// isolation fields existed: visibility absent → normalized to product_route
// with VisibilityPresent=false, default route kinds.
func legacyProviderInfo(id string) configsync.ProviderInfo {
	return configsync.ProviderInfo{
		ID:                id,
		Status:            "active",
		Visibility:        configsync.ProviderVisibilityProductRoute,
		VisibilityPresent: false,
		AllowedRouteKinds: []string{configsync.ProviderRouteKindModel, configsync.ProviderRouteKindProduct},
		ProtocolBindings:  testProtocolBindings("openai"),
	}
}

// dedicatedTargetProvider builds a ProviderInfo configured as a valid
// dedicated-route target: visibility=dedicated_only, credential_source=
// dedicated_upstream, allowed_route_kinds=[dedicated_route]. Used by dedicated
// planner tests whose providers are genuine dedicated endpoints (they predate
// the G2 isolation fields and previously omitted them).
func dedicatedTargetProvider(id, baseURL, profile, bindingProtocol string) configsync.ProviderInfo {
	return configsync.ProviderInfo{
		ID:                id,
		Status:            "active",
		BaseURL:           baseURL,
		ProviderProfile:   profile,
		OwnedBy:           "zhipu",
		Visibility:        configsync.ProviderVisibilityDedicatedOnly,
		VisibilityPresent: true,
		CredentialSource:  model.CredentialSourceDedicatedUpstream,
		AllowedRouteKinds: []string{configsync.ProviderRouteKindDedicated},
		ProtocolBindings:  testProtocolBindings(bindingProtocol),
	}
}

func normalPlannerRC(modelID, productID string, scopeAttrs map[string]string) *model.RequestContext {
	rc := &model.RequestContext{
		KeyID:           "api-key-1",
		Model:           modelID,
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		ProductID:       productID,
		ScopeAttrs:      scopeAttrs,
		Meta:            &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive},
	}
	return rc
}

// --- Case ①: normal key request hitting a dedicated_only provider is dropped ---

func TestDefaultPlanner_NormalRouteDropsDedicatedOnlyProvider(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "dedicated-only-prov", UpstreamName: "glm-4.5", BaseURL: "http://dedicated", Priority: 9},
		{ProviderID: "shared-prov", UpstreamName: "glm-4.5", BaseURL: "http://shared", Priority: 1},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("dedicated-only-prov", []model.PoolKey{
		{ID: "k-ded", ProviderID: "dedicated-only-prov", Plaintext: "x", Status: model.PoolKeyStatusEnabled, Priority: 9},
	})
	pool.SetProviderKeys("shared-prov", []model.PoolKey{
		{ID: "k-shared", ProviderID: "shared-prov", Plaintext: "y", Status: model.PoolKeyStatusEnabled, Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"dedicated-only-prov": providerInfoWithIsolation("dedicated-only-prov", configsync.ProviderVisibilityDedicatedOnly, model.CredentialSourceDedicatedUpstream, []string{configsync.ProviderRouteKindDedicated}, nil),
		"shared-prov":         providerInfoWithIsolation("shared-prov", configsync.ProviderVisibilityProductRoute, model.CredentialSourceKeyPool, []string{configsync.ProviderRouteKindModel, configsync.ProviderRouteKindProduct}, nil),
	})

	rc := normalPlannerRC("glm-4.5", "", nil)
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	for _, plan := range plans {
		if plan.ProviderID == "dedicated-only-prov" {
			t.Fatalf("normal traffic must not reach dedicated_only provider, got plan %+v", plan)
		}
	}
	if len(plans) == 0 || plans[0].ProviderID != "shared-prov" {
		t.Fatalf("expected fallthrough to shared-prov, got %+v", plans)
	}
}

func TestDefaultPlanner_NormalRouteFailsClosedWhenOnlyDedicatedOnlyRemains(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "dedicated-only-prov", UpstreamName: "glm-4.5", BaseURL: "http://dedicated", Priority: 1},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("dedicated-only-prov", []model.PoolKey{
		{ID: "k-ded", ProviderID: "dedicated-only-prov", Plaintext: "x", Status: model.PoolKeyStatusEnabled},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"dedicated-only-prov": providerInfoWithIsolation("dedicated-only-prov", configsync.ProviderVisibilityDedicatedOnly, model.CredentialSourceDedicatedUpstream, []string{configsync.ProviderRouteKindDedicated}, nil),
	})

	rc := normalPlannerRC("glm-4.5", "", nil)
	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err == nil {
		t.Fatal("normal traffic with only dedicated_only providers must fail closed")
	}
	var pe *PlannerError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PlannerError, got %T", err)
	}
	if pe.Reason != ReasonProviderScopeViolation {
		t.Fatalf("Reason = %q, want %q", pe.Reason, ReasonProviderScopeViolation)
	}
}

func TestDefaultPlanner_NormalRouteDropsInternalProvider(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "internal-prov", UpstreamName: "glm-4.5", BaseURL: "http://internal", Priority: 9},
		{ProviderID: "shared-prov", UpstreamName: "glm-4.5", BaseURL: "http://shared", Priority: 1},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("internal-prov", []model.PoolKey{
		{ID: "k-int", ProviderID: "internal-prov", Plaintext: "x", Status: model.PoolKeyStatusEnabled, Priority: 9},
	})
	pool.SetProviderKeys("shared-prov", []model.PoolKey{
		{ID: "k-shared", ProviderID: "shared-prov", Plaintext: "y", Status: model.PoolKeyStatusEnabled, Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"internal-prov": providerInfoWithIsolation("internal-prov", configsync.ProviderVisibilityInternal, model.CredentialSourceKeyPool, nil, nil),
		"shared-prov":   providerInfoWithIsolation("shared-prov", configsync.ProviderVisibilityProductRoute, model.CredentialSourceKeyPool, []string{configsync.ProviderRouteKindModel, configsync.ProviderRouteKindProduct}, nil),
	})

	rc := normalPlannerRC("glm-4.5", "", nil)
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	for _, plan := range plans {
		if plan.ProviderID == "internal-prov" {
			t.Fatalf("normal traffic must not reach internal provider, got %+v", plan)
		}
	}
}

// --- Case ③: owner_scope.product_id mismatch is rejected; tenant_id ignored ---

func TestDefaultPlanner_NormalRouteOwnerScopeProductMismatchRejected(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "scoped-prov", UpstreamName: "glm-4.5", BaseURL: "http://scoped", Priority: 1},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("scoped-prov", []model.PoolKey{
		{ID: "k", ProviderID: "scoped-prov", Plaintext: "x", Status: model.PoolKeyStatusEnabled},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	// Provider scoped to product "prod-A". owner_scope.tenant_id set but must be
	// ignored (no BYOK). Request carries product "prod-B" → reject.
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"scoped-prov": providerInfoWithIsolation("scoped-prov", configsync.ProviderVisibilityProductRoute, model.CredentialSourceKeyPool,
			[]string{configsync.ProviderRouteKindModel, configsync.ProviderRouteKindProduct},
			&configsync.OwnerScope{ProductID: "prod-A", TenantID: "tenant-X"}),
	})

	rc := normalPlannerRC("glm-4.5", "prod-B", map[string]string{"product_id": "prod-B", "tenant_id": "tenant-X"})
	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err == nil {
		t.Fatal("owner_scope product_id mismatch must fail closed")
	}
	var pe *PlannerError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PlannerError, got %T", err)
	}
	if pe.Reason != ReasonProviderScopeViolation {
		t.Fatalf("Reason = %q, want %q", pe.Reason, ReasonProviderScopeViolation)
	}
}

func TestDefaultPlanner_NormalRouteOwnerScopeProductMatchAllowed(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "scoped-prov", UpstreamName: "glm-4.5", BaseURL: "http://scoped", Priority: 1},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("scoped-prov", []model.PoolKey{
		{ID: "k", ProviderID: "scoped-prov", Plaintext: "x", Status: model.PoolKeyStatusEnabled},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	// Provider scoped to product "prod-A" with a tenant_id that does NOT match
	// the request's tenant. Because tenant_id is skipped (no BYOK), the matching
	// product_id alone must allow routing.
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"scoped-prov": providerInfoWithIsolation("scoped-prov", configsync.ProviderVisibilityProductRoute, model.CredentialSourceKeyPool,
			[]string{configsync.ProviderRouteKindModel, configsync.ProviderRouteKindProduct},
			&configsync.OwnerScope{ProductID: "prod-A", TenantID: "tenant-OWNER", EntitlementID: "ent-OWNER"}),
	})

	rc := normalPlannerRC("glm-4.5", "prod-A", map[string]string{"product_id": "prod-A", "tenant_id": "tenant-DIFFERENT"})
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("matching product_id (tenant ignored) must route: %v", err)
	}
	if len(plans) == 0 || plans[0].ProviderID != "scoped-prov" {
		t.Fatalf("expected scoped-prov, got %+v", plans)
	}
}

// --- Case ④: legacy provider missing isolation fields still routes ---

func TestDefaultPlanner_NormalRouteLegacyProviderNotMisfiltered(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "legacy-prov", UpstreamName: "glm-4.5", BaseURL: "http://legacy", Priority: 1},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("legacy-prov", []model.PoolKey{
		{ID: "k", ProviderID: "legacy-prov", Plaintext: "x", Status: model.PoolKeyStatusEnabled},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"legacy-prov": legacyProviderInfo("legacy-prov"),
	})

	rc := normalPlannerRC("glm-4.5", "any-product", map[string]string{"product_id": "any-product"})
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("legacy provider must still route normal traffic, got: %v", err)
	}
	if len(plans) == 0 || plans[0].ProviderID != "legacy-prov" {
		t.Fatalf("expected legacy-prov, got %+v", plans)
	}
}

// --- Case ②: dedicated key routed to a provider whose credential_source is
// not dedicated_upstream → credential_mode_mismatch ---

func TestDefaultPlanner_DedicatedRouteRejectsNonDedicatedCredentialSource(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "glm-openai", UpstreamName: "glm-4.5", BaseURL: "http://dedicated-openai", Priority: 1},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	// Provider is dedicated_only + allows dedicated_route, but its
	// credential_source is keypool, not dedicated_upstream → mismatch.
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-openai": providerInfoWithIsolation("glm-openai", configsync.ProviderVisibilityDedicatedOnly, model.CredentialSourceKeyPool,
			[]string{configsync.ProviderRouteKindDedicated}, nil),
	})
	rc := dedicatedPlannerRC("glm-4.5", &model.KeyMeta{
		KeyID:  "api-key-1",
		Status: model.KeyStatusActive,
		DedicatedUpstream: validDedicatedCredentialForTest(
			model.DedicatedUpstreamEndpoint{ClientProtocol: "openai", ProviderID: "glm-openai", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
		),
	})

	_, err := planner.Plan(context.Background(), rc, catalog, model.NewKeyPool())
	if err == nil {
		t.Fatal("dedicated route to keypool-backed provider must fail closed")
	}
	var pe *PlannerError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PlannerError, got %T", err)
	}
	if pe.Reason != ReasonCredentialModeMismatch {
		t.Fatalf("Reason = %q, want %q", pe.Reason, ReasonCredentialModeMismatch)
	}
}

func TestDefaultPlanner_DedicatedRouteRejectsProviderNotAllowingDedicatedRouteKind(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "glm-openai", UpstreamName: "glm-4.5", BaseURL: "http://dedicated-openai", Priority: 1},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	// credential_source is dedicated_upstream but allowed_route_kinds does NOT
	// include dedicated_route, and visibility is product_route → reject.
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-openai": providerInfoWithIsolation("glm-openai", configsync.ProviderVisibilityProductRoute, model.CredentialSourceDedicatedUpstream,
			[]string{configsync.ProviderRouteKindModel, configsync.ProviderRouteKindProduct}, nil),
	})
	rc := dedicatedPlannerRC("glm-4.5", &model.KeyMeta{
		KeyID:  "api-key-1",
		Status: model.KeyStatusActive,
		DedicatedUpstream: validDedicatedCredentialForTest(
			model.DedicatedUpstreamEndpoint{ClientProtocol: "openai", ProviderID: "glm-openai", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
		),
	})

	_, err := planner.Plan(context.Background(), rc, catalog, model.NewKeyPool())
	if err == nil {
		t.Fatal("dedicated route to provider not allowing dedicated_route must fail closed")
	}
	var pe *PlannerError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PlannerError, got %T", err)
	}
	if pe.Reason != ReasonCredentialModeMismatch {
		t.Fatalf("Reason = %q, want %q", pe.Reason, ReasonCredentialModeMismatch)
	}
}

func TestDefaultPlanner_DedicatedRouteAllowsProperlyIsolatedProvider(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "glm-openai", UpstreamName: "glm-4.5", BaseURL: "http://dedicated-openai", Priority: 1},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-openai": providerInfoWithIsolation("glm-openai", configsync.ProviderVisibilityDedicatedOnly, model.CredentialSourceDedicatedUpstream,
			[]string{configsync.ProviderRouteKindDedicated}, nil),
	})
	rc := dedicatedPlannerRC("glm-4.5", &model.KeyMeta{
		KeyID:  "api-key-1",
		Status: model.KeyStatusActive,
		DedicatedUpstream: validDedicatedCredentialForTest(
			model.DedicatedUpstreamEndpoint{ClientProtocol: "openai", ProviderID: "glm-openai", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
		),
	})

	plans, err := planner.Plan(context.Background(), rc, catalog, model.NewKeyPool())
	if err != nil {
		t.Fatalf("properly isolated dedicated provider must route: %v", err)
	}
	if len(plans) != 1 || plans[0].ProviderID != "glm-openai" {
		t.Fatalf("expected single glm-openai plan, got %+v", plans)
	}
}
