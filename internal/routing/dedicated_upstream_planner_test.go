package routing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

type panicKeySelector struct{}

func (panicKeySelector) Name() string { return "panic" }

func (panicKeySelector) Select(context.Context, []model.PoolKey) *model.PoolKey {
	panic("dedicated planner lane must not call KeySelector")
}

func validDedicatedCredentialForTest(endpoints ...model.DedicatedUpstreamEndpoint) *model.DedicatedUpstreamCredential {
	if len(endpoints) == 0 {
		endpoints = []model.DedicatedUpstreamEndpoint{
			{ClientProtocol: "openai", ProviderID: "zhipu", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
		}
	}
	return &model.DedicatedUpstreamCredential{
		UpstreamKeyID:          "uk-1",
		ProviderAccountRef:     "provider-account-zhipu-overseas-1",
		Ciphertext:             "kms:local:cipher",
		CiphertextVersion:      1,
		CiphertextSHA256:       "sha256:cipher",
		KMSKeyID:               "kms-key-coding",
		Status:                 model.DedicatedUpstreamStatusActive,
		ExpiresAt:              time.Now().Add(time.Hour).Unix(),
		UpdatedAt:              "2026-06-15T00:00:00Z",
		FallbackAllowed:        false,
		FallbackAllowedPresent: true,
		Endpoints:              endpoints,
	}
}

func TestDefaultPlanner_DedicatedUpstreamBuildsSinglePlanWithoutKeyPool(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "shared-pool-provider", UpstreamName: "should-not-use", BaseURL: "http://pool", Priority: 1},
		{ProviderID: "glm-openai", UpstreamName: "glm-4.5", BaseURL: "http://dedicated-openai", Priority: 9},
		{ProviderID: "glm-anthropic", UpstreamName: "glm-4.5", BaseURL: "http://dedicated-anthropic", Priority: 8},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("shared-pool-provider", []model.PoolKey{
		{ID: "pool-key", ProviderID: "shared-pool-provider", Plaintext: "pool-secret", Status: model.PoolKeyStatusEnabled, Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"shared-pool-provider": {ID: "shared-pool-provider", Status: "active", ProtocolBindings: testProtocolBindings("openai")},
		"glm-openai":           dedicatedTargetProvider("glm-openai", "http://dedicated-openai", "openai_compatible", "openai"),
		"glm-anthropic":        dedicatedTargetProvider("glm-anthropic", "http://dedicated-anthropic", "anthropic_native", "anthropic"),
	})

	rc := &model.RequestContext{
		KeyID:           "api-key-1",
		Model:           "glm-4.5",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		Meta: &model.KeyMeta{
			KeyID:  "api-key-1",
			Status: model.KeyStatusActive,
			DedicatedUpstream: validDedicatedCredentialForTest(
				model.DedicatedUpstreamEndpoint{ClientProtocol: "anthropic", ProviderID: "glm-anthropic", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
				model.DedicatedUpstreamEndpoint{ClientProtocol: "openai", ProviderID: "glm-openai", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
			),
		},
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("dedicated path must produce exactly one plan, got %d: %+v", len(plans), plans)
	}
	plan := plans[0]
	if plan.ProviderID != "glm-openai" || plan.BaseURL != "http://dedicated-openai" || plan.UpstreamModel != "glm-4.5" {
		t.Fatalf("dedicated plan used wrong provider route: %+v", plan)
	}
	if plan.CredentialSource != model.CredentialSourceDedicatedUpstream {
		t.Fatalf("CredentialSource = %q", plan.CredentialSource)
	}
	if plan.APIKey != "" {
		t.Fatalf("planner must not put plaintext in dedicated plan, got %q", plan.APIKey)
	}
	if !plan.SkipQuota || !plan.SkipProviderRateLimit {
		t.Fatalf("dedicated plan must skip quota/provider rate gates: %+v", plan)
	}
	if plan.DedicatedUpstream == nil {
		t.Fatal("dedicated credential metadata missing from plan")
	}
	if plan.KeyID != "uk-1" {
		t.Fatalf("KeyID = %q, want upstream key id uk-1", plan.KeyID)
	}
	if plan.ProviderAccountRef != "provider-account-zhipu-overseas-1" {
		t.Fatalf("ProviderAccountRef = %q, want dedicated credential account ref", plan.ProviderAccountRef)
	}
}

func TestDefaultPlanner_DedicatedUpstreamPassesThroughModelWhenCatalogRouteBelongsToAnotherProvider(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-5-turbo", []model.ModelRoute{
		{ProviderID: "shared-glm", UpstreamName: "glm-5-turbo", BaseURL: "http://shared-glm", Priority: 1},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("shared-glm", []model.PoolKey{
		{ID: "pool-key", ProviderID: "shared-glm", Plaintext: "pool-secret", Status: model.PoolKeyStatusEnabled},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"shared-glm": {ID: "shared-glm", Status: "active", BaseURL: "http://shared-glm", ProtocolBindings: testProtocolBindings("openai")},
		"glm-openai": dedicatedTargetProvider("glm-openai", "http://dedicated-openai", "openai_compatible", "openai"),
	})
	rc := dedicatedPlannerRC("glm-5-turbo", &model.KeyMeta{
		KeyID:  "api-key-1",
		Status: model.KeyStatusActive,
		DedicatedUpstream: validDedicatedCredentialForTest(
			model.DedicatedUpstreamEndpoint{ClientProtocol: "openai", ProviderID: "glm-openai", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
		),
	})

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("dedicated path must produce exactly one plan, got %d: %+v", len(plans), plans)
	}
	plan := plans[0]
	if plan.ProviderID != "glm-openai" || plan.BaseURL != "http://dedicated-openai" {
		t.Fatalf("dedicated plan must use endpoint provider, got %+v", plan)
	}
	if plan.UpstreamModel != "glm-5-turbo" || plan.LogicalModel != "glm-5-turbo" {
		t.Fatalf("dedicated plan must pass through client model, got logical=%q upstream=%q", plan.LogicalModel, plan.UpstreamModel)
	}
	if plan.CredentialSource != model.CredentialSourceDedicatedUpstream || !plan.SkipQuota || !plan.SkipProviderRateLimit {
		t.Fatalf("dedicated invariants missing: %+v", plan)
	}
}

func TestDefaultPlanner_DedicatedUpstreamPassesThroughModelAbsentFromCatalog(t *testing.T) {
	catalog := model.NewModelCatalog()
	pool := model.NewKeyPool()
	pool.SetProviderKeys("shared-glm", []model.PoolKey{
		{ID: "pool-key", ProviderID: "shared-glm", Plaintext: "pool-secret", Status: model.PoolKeyStatusEnabled},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-openai": dedicatedTargetProvider("glm-openai", "http://dedicated-openai", "openai_compatible", "openai"),
	})
	rc := dedicatedPlannerRC("glm-not-in-platform-catalog", &model.KeyMeta{
		KeyID:  "api-key-1",
		Status: model.KeyStatusActive,
		DedicatedUpstream: validDedicatedCredentialForTest(
			model.DedicatedUpstreamEndpoint{ClientProtocol: "openai", ProviderID: "glm-openai", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
		),
	})

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("dedicated path must produce exactly one plan, got %d: %+v", len(plans), plans)
	}
	if got := plans[0].UpstreamModel; got != "glm-not-in-platform-catalog" {
		t.Fatalf("UpstreamModel = %q, want client model passthrough", got)
	}
}

func TestDefaultPlanner_DedicatedUpstreamAllowedModelsRejectsDisallowedModel(t *testing.T) {
	catalog := model.NewModelCatalog()
	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-openai": dedicatedTargetProvider("glm-openai", "http://dedicated-openai", "openai_compatible", "openai"),
	})
	rc := dedicatedPlannerRC("glm-5-turbo", &model.KeyMeta{
		KeyID:         "api-key-1",
		Status:        model.KeyStatusActive,
		AllowedModels: []string{"glm-4.5"},
		DedicatedUpstream: validDedicatedCredentialForTest(
			model.DedicatedUpstreamEndpoint{ClientProtocol: "openai", ProviderID: "glm-openai", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
		),
	})

	_, err := planner.Plan(context.Background(), rc, catalog, model.NewKeyPool())
	if err == nil {
		t.Fatal("disallowed dedicated model must fail closed")
	}
	var pe *PlannerError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PlannerError, got %T", err)
	}
	if pe.Reason != ReasonModelNotAllowed {
		t.Fatalf("Reason = %q, want %q", pe.Reason, ReasonModelNotAllowed)
	}
}

func TestDefaultPlanner_DedicatedUpstreamSelectsEndpointByClientProtocol(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "glm-openai", UpstreamName: "glm-4.5", BaseURL: "http://dedicated-openai", Priority: 1},
		{ProviderID: "glm-anthropic", UpstreamName: "glm-4.5", BaseURL: "http://dedicated-anthropic", Priority: 1},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-openai":    dedicatedTargetProvider("glm-openai", "http://dedicated-openai", "openai_compatible", "openai"),
		"glm-anthropic": dedicatedTargetProvider("glm-anthropic", "http://dedicated-anthropic", "anthropic_native", "anthropic"),
	})

	cred := validDedicatedCredentialForTest(
		model.DedicatedUpstreamEndpoint{ClientProtocol: "anthropic", ProviderID: "glm-anthropic", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
		model.DedicatedUpstreamEndpoint{ClientProtocol: "openai", ProviderID: "glm-openai", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
	)

	rc := &model.RequestContext{
		KeyID:           "api-key-1",
		Model:           "glm-4.5",
		InboundProtocol: "anthropic",
		Capability:      "chat",
		RequestContract: "anthropic_messages",
		Meta:            &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive, DedicatedUpstream: cred},
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, model.NewKeyPool())
	if err != nil {
		t.Fatalf("Plan anthropic: %v", err)
	}
	if got := plans[0].ProviderID; got != "glm-anthropic" {
		t.Fatalf("anthropic client provider = %q, want glm-anthropic", got)
	}
	if plans[0].OutboundSpec == nil || plans[0].OutboundSpec.Bridge != "" || plans[0].OutboundSpec.OutboundProtocol != "anthropic" {
		t.Fatalf("anthropic dedicated plan must be native passthrough: %+v", plans[0].OutboundSpec)
	}

	rc.InboundProtocol = "openai"
	rc.RequestContract = "chat_completions"
	plans, err = planner.Plan(context.Background(), rc, catalog, model.NewKeyPool())
	if err != nil {
		t.Fatalf("Plan openai: %v", err)
	}
	if got := plans[0].ProviderID; got != "glm-openai" {
		t.Fatalf("openai client provider = %q, want glm-openai", got)
	}
	if plans[0].OutboundSpec == nil || plans[0].OutboundSpec.Bridge != "" || plans[0].OutboundSpec.OutboundProtocol != "openai" {
		t.Fatalf("openai dedicated plan must be native passthrough: %+v", plans[0].OutboundSpec)
	}
}

func TestDefaultPlanner_DedicatedAnthropicPreservesBindingPathPrefixForUpstreamURL(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.7", []model.ModelRoute{
		{ProviderID: "glm-anthropic", UpstreamName: "glm-4.7", BaseURL: "https://open.bigmodel.cn", Priority: 1},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-anthropic": {
			ID:                "glm-anthropic",
			Status:            "active",
			BaseURL:           "https://open.bigmodel.cn",
			ProviderProfile:   "anthropic_native",
			OwnedBy:           "zhipu",
			Visibility:        configsync.ProviderVisibilityDedicatedOnly,
			VisibilityPresent: true,
			CredentialSource:  model.CredentialSourceDedicatedUpstream,
			AllowedRouteKinds: []string{configsync.ProviderRouteKindDedicated},
			ProtocolBindings: []configsync.ProtocolBinding{{
				Name:             "glm-anthropic-messages",
				OutboundProtocol: "anthropic",
				PathPrefix:       "/api/anthropic/v1",
				AuthScheme:       "x-api-key",
				TranslatorKey:    "passthrough",
				Accepts: []configsync.BindingAccept{{
					Protocol:        "anthropic",
					Capabilities:    []string{"chat"},
					RequestContract: "anthropic_messages",
				}},
			}},
		},
	})
	rc := &model.RequestContext{
		KeyID:           "api-key-1",
		Model:           "glm-4.7",
		InboundProtocol: "anthropic",
		Capability:      "chat",
		RequestContract: "anthropic_messages",
		Meta: &model.KeyMeta{
			KeyID:  "api-key-1",
			Status: model.KeyStatusActive,
			DedicatedUpstream: validDedicatedCredentialForTest(
				model.DedicatedUpstreamEndpoint{ClientProtocol: "anthropic", ProviderID: "glm-anthropic", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
			),
		},
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, model.NewKeyPool())
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("plans len=%d, want 1", len(plans))
	}
	plan := plans[0]
	if plan.OutboundSpec == nil {
		t.Fatal("missing OutboundSpec")
	}
	if got := plan.OutboundSpec.PathPrefix; got != "/api/anthropic/v1" {
		t.Fatalf("PathPrefix=%q, want /api/anthropic/v1", got)
	}
	req, err := chat.NewAnthropic().BuildRequestRaw(plan, []byte(`{"model":"glm-4.7","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	if want := "https://open.bigmodel.cn/api/anthropic/v1/messages"; req.URL.String() != want {
		t.Fatalf("upstream URL=%s, want %s", req.URL.String(), want)
	}
}

func TestDefaultPlanner_DedicatedUpstreamMissingEndpointFailsClosed(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "glm-openai", UpstreamName: "glm-4.5", BaseURL: "http://dedicated-openai", Priority: 1},
		{ProviderID: "shared-pool-provider", UpstreamName: "glm-4.5", BaseURL: "http://pool", Priority: 2},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("shared-pool-provider", []model.PoolKey{
		{ID: "pool-key", ProviderID: "shared-pool-provider", Plaintext: "pool-secret", Status: model.PoolKeyStatusEnabled},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-openai":           {ID: "glm-openai", Status: "active", BaseURL: "http://dedicated-openai", ProtocolBindings: testProtocolBindings("openai")},
		"shared-pool-provider": {ID: "shared-pool-provider", Status: "active", ProtocolBindings: testProtocolBindings("openai_responses")},
	})

	rc := &model.RequestContext{
		KeyID:           "api-key-1",
		Model:           "glm-4.5",
		InboundProtocol: "responses",
		Capability:      "chat",
		RequestContract: "responses",
		Meta: &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive, DedicatedUpstream: validDedicatedCredentialForTest(
			model.DedicatedUpstreamEndpoint{ClientProtocol: "openai", ProviderID: "glm-openai", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
		)},
	}

	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err == nil {
		t.Fatal("unbound dedicated client protocol must fail closed")
	}
	var pe *PlannerError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PlannerError, got %T", err)
	}
	if pe.Reason != ReasonDedicatedEndpointMissing {
		t.Fatalf("Reason = %q, want %q", pe.Reason, ReasonDedicatedEndpointMissing)
	}
	if pe.Attrs["fallback_to_pool"] != false {
		t.Fatalf("dedicated endpoint miss must not fall back to pool: %+v", pe.Attrs)
	}
}

func TestDefaultPlanner_DedicatedUpstreamFailsClosedWhenProviderInactive(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "zhipu", UpstreamName: "glm-4.5", BaseURL: "http://dedicated", Priority: 1},
		{ProviderID: "pool-provider", UpstreamName: "glm-4.5", BaseURL: "http://pool", Priority: 2},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("pool-provider", []model.PoolKey{
		{ID: "pool-key", ProviderID: "pool-provider", Plaintext: "pool-secret", Status: model.PoolKeyStatusEnabled},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"zhipu":         {ID: "zhipu", Status: "inactive", BaseURL: "http://dedicated", ProtocolBindings: testProtocolBindings("openai")},
		"pool-provider": {ID: "pool-provider", Status: "active", ProtocolBindings: testProtocolBindings("openai")},
	})

	rc := &model.RequestContext{
		KeyID:           "api-key-1",
		Model:           "glm-4.5",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		Meta: &model.KeyMeta{
			KeyID: "api-key-1",
			DedicatedUpstream: validDedicatedCredentialForTest(
				model.DedicatedUpstreamEndpoint{ClientProtocol: "openai", ProviderID: "zhipu", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
			),
		},
	}

	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err == nil {
		t.Fatal("inactive dedicated provider must fail closed")
	}
	var pe *PlannerError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PlannerError, got %T", err)
	}
	if pe.Reason != ReasonDedicatedCredentialUnavailable {
		t.Fatalf("Reason = %q, want %q", pe.Reason, ReasonDedicatedCredentialUnavailable)
	}
	if pe.Attrs["fallback_to_pool"] != false {
		t.Fatalf("dedicated failure must declare fallback_to_pool=false, attrs=%+v", pe.Attrs)
	}
}

func TestDefaultPlanner_DedicatedUpstreamFailsClosedWhenCredentialInvalid(t *testing.T) {
	tests := []struct {
		name string
		cred *model.DedicatedUpstreamCredential
	}{
		{
			name: "missing_ciphertext_sha256",
			cred: func() *model.DedicatedUpstreamCredential {
				cred := validDedicatedCredentialForTest()
				cred.CiphertextSHA256 = ""
				return cred
			}(),
		},
		{
			name: "expired",
			cred: func() *model.DedicatedUpstreamCredential {
				cred := validDedicatedCredentialForTest()
				cred.ExpiresAt = time.Now().Add(-time.Minute).Unix()
				return cred
			}(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			catalog := model.NewModelCatalog()
			catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
				{ProviderID: "zhipu", UpstreamName: "glm-4.5", BaseURL: "http://dedicated", Priority: 1},
				{ProviderID: "pool-provider", UpstreamName: "glm-4.5", BaseURL: "http://pool", Priority: 2},
			})
			pool := model.NewKeyPool()
			pool.SetProviderKeys("pool-provider", []model.PoolKey{
				{ID: "pool-key", ProviderID: "pool-provider", Plaintext: "pool-secret", Status: model.PoolKeyStatusEnabled},
			})

			planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
			planner.SetProviderSnapshot(MapProviderSnapshot{
				"zhipu":         {ID: "zhipu", Status: "active", BaseURL: "http://dedicated", ProtocolBindings: testProtocolBindings("openai")},
				"pool-provider": {ID: "pool-provider", Status: "active", ProtocolBindings: testProtocolBindings("openai")},
			})

			rc := &model.RequestContext{
				KeyID:           "api-key-1",
				Model:           "glm-4.5",
				InboundProtocol: "openai",
				Capability:      "chat",
				RequestContract: "chat_completions",
				Meta: &model.KeyMeta{
					KeyID:             "api-key-1",
					DedicatedUpstream: tt.cred,
				},
			}

			_, err := planner.Plan(context.Background(), rc, catalog, pool)
			if err == nil {
				t.Fatal("invalid dedicated credential must fail closed")
			}
			var pe *PlannerError
			if !errors.As(err, &pe) {
				t.Fatalf("expected PlannerError, got %T", err)
			}
			if pe.Reason != ReasonDedicatedCredentialUnavailable {
				t.Fatalf("Reason = %q, want %q", pe.Reason, ReasonDedicatedCredentialUnavailable)
			}
			if pe.Attrs["fallback_to_pool"] != false {
				t.Fatalf("dedicated failure must declare fallback_to_pool=false, attrs=%+v", pe.Attrs)
			}
		})
	}
}

func dedicatedPlannerRC(modelID string, meta *model.KeyMeta) *model.RequestContext {
	return &model.RequestContext{
		KeyID:           meta.KeyID,
		Model:           modelID,
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		Meta:            meta,
	}
}

func TestDefaultPlanner_ProviderEntitlementProviderDoesNotRequireKeyPool(t *testing.T) {
	providers := map[string]configsync.ProviderInfo{
		"zhipu": {ID: "zhipu", Status: "active", CredentialSource: model.CredentialSourceProviderEntitlement, ProtocolBindings: testProtocolBindings("openai")},
	}
	keyPools := map[string][]model.PoolKey{}

	err := configsync.ValidateProviderKeyPools(providers, keyPools)
	if err != nil {
		t.Fatalf("provider_entitlement provider should not require keypool: %v", err)
	}
}

func TestDefaultPlanner_DedicatedExplicitResponsesToChatPinsDeclaredBridge(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.7", []model.ModelRoute{
		{ProviderID: "glm-openai", UpstreamName: "glm-4.7", BaseURL: "http://dedicated-openai", Priority: 1},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-openai": {
			ID: "glm-openai", Status: "active", BaseURL: "http://dedicated-openai",
			Visibility:        configsync.ProviderVisibilityDedicatedOnly,
			VisibilityPresent: true,
			CredentialSource:  model.CredentialSourceDedicatedUpstream,
			AllowedRouteKinds: []string{configsync.ProviderRouteKindDedicated},
			ProtocolBindings: []configsync.ProtocolBinding{
				testProtocolBinding("openai"),
				responsesToChatBindingForDedicatedTest(),
			},
		},
	})
	rc := &model.RequestContext{
		KeyID:            "api-key-1",
		Model:            "glm-4.7",
		InboundProtocol:  bindingspec.InboundResponses,
		ResponseContract: model.ResponseContractResponses,
		Capability:       bindingspec.CapabilityChat,
		RequestContract:  bindingspec.ContractResponses,
		Meta: &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive, DedicatedUpstream: validDedicatedCredentialForTest(
			model.DedicatedUpstreamEndpoint{ClientProtocol: bindingspec.InboundResponses, ProviderID: "glm-openai", ProtocolStrategy: model.DedicatedProtocolStrategyResponsesToChat},
		)},
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, model.NewKeyPool())
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("dedicated explicit responses_to_chat must produce one plan, got %d: %+v", len(plans), plans)
	}
	spec := plans[0].OutboundSpec
	if spec == nil || spec.BindingName != "responses-to-openai-chat" || spec.Bridge != bindingspec.BridgeResponsesToChat {
		t.Fatalf("explicit responses_to_chat must select declared bridge binding, got %+v", spec)
	}
	if plans[0].ResponsesMode != model.ResponsesModeEmulated {
		t.Fatalf("ResponsesMode=%q, want %q", plans[0].ResponsesMode, model.ResponsesModeEmulated)
	}
	if got := plans[0].ProtocolStrategyTrace.ReasonCode; got != model.ProtocolStrategyReasonBridgeLowLoss {
		t.Fatalf("protocol strategy reason=%q, want %q trace=%+v", got, model.ProtocolStrategyReasonBridgeLowLoss, plans[0].ProtocolStrategyTrace)
	}
}

func TestDefaultPlanner_DedicatedExplicitAnthropicToChatAllowsDeclaredBridgeAfterLossGateRemoval(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("deepseek-chat", []model.ModelRoute{
		{ProviderID: "deepseek-openai", UpstreamName: "deepseek-chat", BaseURL: "http://deepseek-openai", Priority: 1},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	native := testProtocolBinding("anthropic")
	native.Priority = 100
	bridge := anthropicToChatBindingForDedicatedTest()
	bridge.Priority = 1
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"deepseek-openai": {
			ID: "deepseek-openai", Status: "active", BaseURL: "http://deepseek-openai",
			Visibility:        configsync.ProviderVisibilityDedicatedOnly,
			VisibilityPresent: true,
			CredentialSource:  model.CredentialSourceDedicatedUpstream,
			AllowedRouteKinds: []string{configsync.ProviderRouteKindDedicated},
			ProtocolBindings:  []configsync.ProtocolBinding{native, bridge},
		},
	})
	rc := &model.RequestContext{
		KeyID:           "api-key-1",
		Model:           "deepseek-chat",
		InboundProtocol: bindingspec.InboundAnthropic,
		Capability:      bindingspec.CapabilityChat,
		RequestContract: bindingspec.ContractAnthropicMessages,
		Meta: &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive, DedicatedUpstream: validDedicatedCredentialForTest(
			model.DedicatedUpstreamEndpoint{ClientProtocol: bindingspec.InboundAnthropic, ProviderID: "deepseek-openai", ProtocolStrategy: model.DedicatedProtocolStrategyAnthropicToChat},
		)},
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, model.NewKeyPool())
	if err != nil {
		t.Fatalf("explicit anthropic_to_chat should be allowed after product loss gate removal: %v trace=%+v", err, rc.ProtocolStrategyTrace)
	}
	if len(plans) != 1 || plans[0].OutboundSpec == nil || plans[0].OutboundSpec.Bridge != bindingspec.BridgeAnthropicToOpenAIChat {
		t.Fatalf("plans=%+v, want pinned anthropic_to_chat bridge", plans)
	}
	if got := rc.ProtocolStrategyTrace.Bridge; got != bindingspec.BridgeAnthropicToOpenAIChat {
		t.Fatalf("trace bridge=%q, want %q trace=%+v", got, bindingspec.BridgeAnthropicToOpenAIChat, rc.ProtocolStrategyTrace)
	}
	if got := rc.ProtocolStrategyTrace.ReasonCode; got != model.ProtocolStrategyReasonBridgeHighLossAllowed {
		t.Fatalf("reason=%q, want %q trace=%+v", got, model.ProtocolStrategyReasonBridgeHighLossAllowed, rc.ProtocolStrategyTrace)
	}
}

func TestDefaultPlanner_DedicatedExplicitPassthroughRejectsWhenNativeMissing(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.7", []model.ModelRoute{
		{ProviderID: "glm-openai", UpstreamName: "glm-4.7", BaseURL: "http://dedicated-openai", Priority: 1},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-openai": {
			ID: "glm-openai", Status: "active", BaseURL: "http://dedicated-openai",
			Visibility:        configsync.ProviderVisibilityDedicatedOnly,
			VisibilityPresent: true,
			CredentialSource:  model.CredentialSourceDedicatedUpstream,
			AllowedRouteKinds: []string{configsync.ProviderRouteKindDedicated},
			ProtocolBindings:  []configsync.ProtocolBinding{responsesToChatBindingForDedicatedTest()},
		},
	})
	rc := &model.RequestContext{
		KeyID:            "api-key-1",
		Model:            "glm-4.7",
		InboundProtocol:  bindingspec.InboundResponses,
		ResponseContract: model.ResponseContractResponses,
		Capability:       bindingspec.CapabilityChat,
		RequestContract:  bindingspec.ContractResponses,
		Meta: &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive, DedicatedUpstream: validDedicatedCredentialForTest(
			model.DedicatedUpstreamEndpoint{ClientProtocol: bindingspec.InboundResponses, ProviderID: "glm-openai", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
		)},
	}

	_, err := planner.Plan(context.Background(), rc, catalog, model.NewKeyPool())
	if err == nil {
		t.Fatal("explicit passthrough without native binding must fail closed")
	}
	var pe *PlannerError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PlannerError, got %T", err)
	}
	if pe.Reason != ReasonDedicatedEndpointMissing {
		t.Fatalf("Reason=%q, want %q attrs=%+v", pe.Reason, ReasonDedicatedEndpointMissing, pe.Attrs)
	}
	if pe.Attrs["binding_error"] != model.ProtocolStrategyReasonPassthroughOnlyNativeEndpointMiss {
		t.Fatalf("binding_error=%v, want %q attrs=%+v", pe.Attrs["binding_error"], model.ProtocolStrategyReasonPassthroughOnlyNativeEndpointMiss, pe.Attrs)
	}
}

func TestDefaultPlanner_DedicatedExplicitBridgeRejectsWhenDeclaredBridgeMissing(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.7", []model.ModelRoute{
		{ProviderID: "glm-openai", UpstreamName: "glm-4.7", BaseURL: "http://dedicated-openai", Priority: 1},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-openai": {
			ID: "glm-openai", Status: "active", BaseURL: "http://dedicated-openai",
			Visibility:        configsync.ProviderVisibilityDedicatedOnly,
			VisibilityPresent: true,
			CredentialSource:  model.CredentialSourceDedicatedUpstream,
			AllowedRouteKinds: []string{configsync.ProviderRouteKindDedicated},
			ProtocolBindings:  testProtocolBindings("openai"),
		},
	})
	rc := &model.RequestContext{
		KeyID:            "api-key-1",
		Model:            "glm-4.7",
		InboundProtocol:  bindingspec.InboundResponses,
		ResponseContract: model.ResponseContractResponses,
		Capability:       bindingspec.CapabilityChat,
		RequestContract:  bindingspec.ContractResponses,
		Meta: &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive, DedicatedUpstream: validDedicatedCredentialForTest(
			model.DedicatedUpstreamEndpoint{ClientProtocol: bindingspec.InboundResponses, ProviderID: "glm-openai", ProtocolStrategy: model.DedicatedProtocolStrategyResponsesToChat},
		)},
	}

	_, err := planner.Plan(context.Background(), rc, catalog, model.NewKeyPool())
	if err == nil {
		t.Fatal("explicit responses_to_chat without declared bridge binding must fail closed")
	}
	var pe *PlannerError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PlannerError, got %T", err)
	}
	if pe.Reason != ReasonDedicatedCredentialUnavailable {
		t.Fatalf("Reason=%q, want %q attrs=%+v", pe.Reason, ReasonDedicatedCredentialUnavailable, pe.Attrs)
	}
	// Provider serves openai chat only; no binding accepts the responses inbound
	// at all → the declared responses_to_chat channel is "inbound_unserved"
	// (the GLM-503-class case: producer never published the responses channel).
	if pe.Attrs["binding_error"] != "explicit_channel_binding_missing: responses_to_chat (inbound_unserved)" {
		t.Fatalf("binding_error=%v, want inbound_unserved detail attrs=%+v", pe.Attrs["binding_error"], pe.Attrs)
	}
}

// declared_bridge_absent: a binding accepts the inbound, but none carries the
// channel's declared bridge — e.g. an anthropic-native provider mistakenly
// configured with the anthropic_to_chat channel. Distinct from inbound_unserved
// so operators can tell "channel never published" from "wrong channel on a
// provider that does serve this inbound natively".
func TestDefaultPlanner_DedicatedExplicitChannelClassifiesDeclaredBridgeAbsent(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.7", []model.ModelRoute{
		{ProviderID: "glm-anthropic", UpstreamName: "glm-4.7", BaseURL: "http://dedicated-anthropic", Priority: 1},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-anthropic": {
			ID: "glm-anthropic", Status: "active", BaseURL: "http://dedicated-anthropic",
			Visibility:        configsync.ProviderVisibilityDedicatedOnly,
			VisibilityPresent: true,
			CredentialSource:  model.CredentialSourceDedicatedUpstream,
			AllowedRouteKinds: []string{configsync.ProviderRouteKindDedicated},
			ProtocolBindings:  []configsync.ProtocolBinding{testProtocolBinding("anthropic")},
		},
	})
	rc := &model.RequestContext{
		KeyID:           "api-key-1",
		Model:           "glm-4.7",
		InboundProtocol: "anthropic",
		Capability:      bindingspec.CapabilityChat,
		RequestContract: "anthropic_messages",
		Meta: &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive, DedicatedUpstream: validDedicatedCredentialForTest(
			model.DedicatedUpstreamEndpoint{ClientProtocol: "anthropic", ProviderID: "glm-anthropic", ProtocolStrategy: model.DedicatedProtocolStrategyAnthropicToChat},
		)},
	}

	_, err := planner.Plan(context.Background(), rc, catalog, model.NewKeyPool())
	if err == nil {
		t.Fatal("anthropic_to_chat channel on a native-only anthropic provider must fail closed")
	}
	var pe *PlannerError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PlannerError, got %T", err)
	}
	if pe.Attrs["binding_error"] != "explicit_channel_binding_missing: anthropic_to_chat (declared_bridge_absent)" {
		t.Fatalf("binding_error=%v, want declared_bridge_absent detail attrs=%+v", pe.Attrs["binding_error"], pe.Attrs)
	}
}

// ADR-0014 legacy retirement: "auto" / "passthrough_only" were migration-era
// endpoint strategies. Production keymeta was verified (2026-06-30, direct
// gw:keymeta scan: 72 endpoints = {passthrough:48, responses_to_chat:24}) to
// carry only explicit channels, so legacy and empty values now fail closed at
// credential validation instead of silently picking a resolution mode.
func TestDefaultPlanner_DedicatedLegacyStrategiesFailClosed(t *testing.T) {
	dedicatedSnapshot := func(bindings []configsync.ProtocolBinding) MapProviderSnapshot {
		return MapProviderSnapshot{
			"glm-openai": {
				ID: "glm-openai", Status: "active", BaseURL: "http://dedicated-openai",
				Visibility:        configsync.ProviderVisibilityDedicatedOnly,
				VisibilityPresent: true,
				CredentialSource:  model.CredentialSourceDedicatedUpstream,
				AllowedRouteKinds: []string{configsync.ProviderRouteKindDedicated},
				ProtocolBindings:  bindings,
			},
		}
	}
	newRC := func(strategy string) *model.RequestContext {
		return &model.RequestContext{
			KeyID:            "api-key-1",
			Model:            "glm-4.7",
			InboundProtocol:  bindingspec.InboundResponses,
			ResponseContract: model.ResponseContractResponses,
			Capability:       bindingspec.CapabilityChat,
			RequestContract:  bindingspec.ContractResponses,
			Meta: &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive, DedicatedUpstream: validDedicatedCredentialForTest(
				model.DedicatedUpstreamEndpoint{ClientProtocol: bindingspec.InboundResponses, ProviderID: "glm-openai", ProtocolStrategy: strategy},
			)},
		}
	}
	newCatalog := func() *model.ModelCatalog {
		catalog := model.NewModelCatalog()
		catalog.InjectSingleModel("glm-4.7", []model.ModelRoute{
			{ProviderID: "glm-openai", UpstreamName: "glm-4.7", BaseURL: "http://dedicated-openai", Priority: 1},
		})
		return catalog
	}

	for _, strategy := range []string{"auto", "passthrough_only", ""} {
		name := strategy
		if name == "" {
			name = "empty"
		}
		t.Run(name+" fails closed at credential validation", func(t *testing.T) {
			planner := NewDefaultPlanner(&PriorityModelSelector{}, panicKeySelector{})
			planner.SetProviderSnapshot(dedicatedSnapshot([]configsync.ProtocolBinding{
				testProtocolBinding("openai"),
				responsesToChatBindingForDedicatedTest(),
			}))
			_, err := planner.Plan(context.Background(), newRC(strategy), newCatalog(), model.NewKeyPool())
			if err == nil {
				t.Fatalf("legacy protocol_strategy %q must fail closed", strategy)
			}
			var pe *PlannerError
			if !errors.As(err, &pe) {
				t.Fatalf("expected PlannerError, got %T", err)
			}
			if pe.Reason != ReasonDedicatedCredentialUnavailable {
				t.Fatalf("Reason=%q, want %q attrs=%+v", pe.Reason, ReasonDedicatedCredentialUnavailable, pe.Attrs)
			}
			if pe.Attrs["credential_error"] == nil || pe.Attrs["credential_error"] == "" {
				t.Fatalf("credential_error attr must carry the validation failure, attrs=%+v", pe.Attrs)
			}
		})
	}
}

func responsesToChatBindingForDedicatedTest() configsync.ProtocolBinding {
	return configsync.ProtocolBinding{
		Name:             "responses-to-openai-chat",
		Priority:         100,
		OutboundProtocol: bindingspec.OutboundOpenAI,
		PathPrefix:       "/v1",
		AuthScheme:       bindingspec.AuthBearer,
		TranslatorKey:    bindingspec.TranslatorResponsesToChat,
		Bridge:           bindingspec.BridgeResponsesToChat,
		CapabilityProfiles: []string{
			"openai.chat_completions.full",
		},
		Accepts: []configsync.BindingAccept{{
			Protocol:        bindingspec.InboundResponses,
			Capabilities:    []string{bindingspec.CapabilityChat},
			RequestContract: bindingspec.ContractResponses,
		}},
	}
}

func anthropicToChatBindingForDedicatedTest() configsync.ProtocolBinding {
	return configsync.ProtocolBinding{
		Name:             "anthropic-to-openai-chat",
		Priority:         100,
		OutboundProtocol: bindingspec.OutboundOpenAI,
		PathPrefix:       "/v1",
		AuthScheme:       bindingspec.AuthBearer,
		TranslatorKey:    bindingspec.TranslatorStandardToOpenAI,
		Bridge:           bindingspec.BridgeAnthropicToOpenAIChat,
		CapabilityProfiles: []string{
			"openai.chat_completions.full",
		},
		Accepts: []configsync.BindingAccept{{
			Protocol:        bindingspec.InboundAnthropic,
			Capabilities:    []string{bindingspec.CapabilityChat},
			RequestContract: bindingspec.ContractAnthropicMessages,
		}},
	}
}

func TestDedicatedExplicitChannelStrategy_DoesNotBumpRuntimeSchemaVersions(t *testing.T) {
	if got := model.PolicySchemaVersion; got != 2 {
		t.Fatalf("PolicySchemaVersion=%d, want 2", got)
	}
	if got := configsync.ProviderInfoSchemaVersion; got != 1 {
		t.Fatalf("ProviderInfoSchemaVersion=%d, want 1", got)
	}
	if got := configsync.ProductRuntimePolicySchemaVersion; got != 1 {
		t.Fatalf("ProductRuntimePolicySchemaVersion=%d, want 1", got)
	}
}
