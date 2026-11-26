package routing

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestPlanner_DefersInboundProtocolGateToProtocolBinding(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("claude", []model.ModelRoute{{ProviderID: "custom_anthropic", UpstreamName: "claude", BaseURL: "https://custom.test", Priority: 1}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("custom_anthropic", []model.PoolKey{{ID: "k1", ProviderID: "custom_anthropic", Plaintext: "x", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{"custom_anthropic": {
		ID:      "custom_anthropic",
		BaseURL: "https://custom.test",
		ProtocolBindings: []configsync.ProtocolBinding{{
			Name:             "anthropic-messages",
			OutboundProtocol: "anthropic",
			PathPrefix:       "/v1",
			AuthScheme:       "x-api-key",
			TranslatorKey:    "passthrough",
			Accepts:          []configsync.BindingAccept{{Protocol: "anthropic", Capabilities: []string{"chat"}, RequestContract: "anthropic_messages"}},
		}},
	}})

	rc := &model.RequestContext{Model: "claude", InboundProtocol: "anthropic", Capability: "chat", RequestContract: "anthropic_messages"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("plan should defer high-risk inbound protocol to binding resolver: %v", err)
	}
	if got := plans[0].OutboundSpec.BindingName; got != "anthropic-messages" {
		t.Fatalf("binding=%q, want anthropic-messages", got)
	}
}

func TestPlanner_UnknownProviderWithoutBindingStillFailsHighRiskInbound(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("claude", []model.ModelRoute{{ProviderID: "custom_anthropic", UpstreamName: "claude", BaseURL: "https://custom.test", Priority: 1}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("custom_anthropic", []model.PoolKey{{ID: "k1", ProviderID: "custom_anthropic", Plaintext: "x", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{"custom_anthropic": {ID: "custom_anthropic", BaseURL: "https://custom.test"}})

	rc := &model.RequestContext{Model: "claude", InboundProtocol: "anthropic", Capability: "chat", RequestContract: "anthropic_messages"}
	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err == nil {
		t.Fatal("expected high-risk inbound protocol to fail without protocol_bindings")
	}
	if pe, ok := err.(*PlannerError); !ok || pe.Reason != ReasonProtocolNotSupported {
		t.Fatalf("err=%v, want ReasonProtocolNotSupported", err)
	}
}
