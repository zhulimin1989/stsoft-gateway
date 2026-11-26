package routing

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestPlanner_FillsOutboundSpec_FromProtocolBinding(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "https://api.openai.com", Priority: 1}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "x", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetProviderSnapshot(MapProviderSnapshot{"openai": {ID: "openai", BaseURL: "https://api.openai.com", ProtocolBindings: testProtocolBindings("openai")}})

	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan, got %d", len(plans))
	}
	spec := plans[0].OutboundSpec
	if spec == nil {
		t.Fatal("OutboundSpec must be populated")
	}
	if plans[0].ResolvedApiType != "" {
		t.Fatalf("ResolvedApiType must stay empty on protocol-bindings path, got %q", plans[0].ResolvedApiType)
	}
	if spec.OutboundProtocol != "openai" || spec.PathPrefix != "/v1" || spec.PathTemplate != "/chat/completions" || spec.AuthScheme != "bearer" {
		t.Fatalf("unexpected OutboundSpec: %+v", spec)
	}
}

func TestPlanner_FillsOutboundSpec_DefaultQueryTemplate(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{ProviderID: "azure", UpstreamName: "deploy", BaseURL: "https://r.openai.azure.com", Priority: 1}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("azure", []model.PoolKey{{ID: "k1", ProviderID: "azure", Plaintext: "x", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{"azure": {ID: "azure", BaseURL: "https://r.openai.azure.com", ProtocolBindings: []configsync.ProtocolBinding{{
		Name:             "azure-chat",
		OutboundProtocol: "azure_openai",
		PathPrefix:       "/openai/deployments/{upstream_model}",
		AuthScheme:       "azure-key",
		TranslatorKey:    "standard_to_openai",
		Accepts:          []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
	}}}})

	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if got := plans[0].OutboundSpec.QueryTemplate; got != "api-version={api_version}" {
		t.Fatalf("QueryTemplate=%q, want default azure api-version template", got)
	}
}

func TestPlanner_RejectsProviderWithoutMatchingProtocolBinding(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "https://api.openai.com", Priority: 1}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "x", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetProviderSnapshot(MapProviderSnapshot{"openai": {ID: "openai", BaseURL: "https://api.openai.com", ProtocolBindings: testProtocolBindings("anthropic")}})

	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err == nil {
		t.Fatal("expected binding mismatch to fail closed")
	}
}
