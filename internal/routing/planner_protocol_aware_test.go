package routing

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestDefaultPlanner_ProtocolAwareMultiEndpointPrefersNativePassthrough(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "glm-openai", UpstreamName: "glm-4.5", BaseURL: "http://glm-openai", Priority: 1},
		{ProviderID: "glm-anthropic", UpstreamName: "glm-4.5", BaseURL: "http://glm-anthropic", Priority: 1},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("glm-openai", []model.PoolKey{{ID: "ko", ProviderID: "glm-openai", Plaintext: "sk-openai", Status: model.PoolKeyStatusEnabled}})
	pool.SetProviderKeys("glm-anthropic", []model.PoolKey{{ID: "ka", ProviderID: "glm-anthropic", Plaintext: "sk-anthropic", Status: model.PoolKeyStatusEnabled}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-openai": {
			ID:              "glm-openai",
			Status:          "active",
			ProviderProfile: "openai_compatible",
			OwnedBy:         "zhipu",
			ProtocolBindings: []configsync.ProtocolBinding{
				{Name: "openai-chat", Priority: 100, OutboundProtocol: "openai", AuthScheme: "bearer", TranslatorKey: "passthrough", Accepts: []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}}},
				{Name: "anthropic-to-openai", Priority: 10, OutboundProtocol: "openai", AuthScheme: "bearer", TranslatorKey: "standard_to_openai", Bridge: "anthropic_to_openai_chat", Accepts: []configsync.BindingAccept{{Protocol: "anthropic", Capabilities: []string{"chat"}, RequestContract: "anthropic_messages"}}},
			},
		},
		"glm-anthropic": {
			ID:              "glm-anthropic",
			Status:          "active",
			ProviderProfile: "anthropic_native",
			OwnedBy:         "zhipu",
			ProtocolBindings: []configsync.ProtocolBinding{
				{Name: "anthropic-messages", Priority: 100, OutboundProtocol: "anthropic", AuthScheme: "x-api-key", TranslatorKey: "passthrough", Accepts: []configsync.BindingAccept{{Protocol: "anthropic", Capabilities: []string{"chat"}, RequestContract: "anthropic_messages"}}},
			},
		},
	})

	anthropicRC := &model.RequestContext{KeyID: "api-key-1", Model: "glm-4.5", InboundProtocol: "anthropic", Capability: "chat", RequestContract: "anthropic_messages", Meta: &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive}}
	plans, err := planner.Plan(context.Background(), anthropicRC, catalog, pool)
	if err != nil {
		t.Fatalf("Plan anthropic: %v", err)
	}
	if got := plans[0].ProviderID; got != "glm-anthropic" {
		t.Fatalf("anthropic client first provider = %q, want glm-anthropic; plans=%+v", got, plans)
	}
	if plans[0].OutboundSpec == nil || plans[0].OutboundSpec.Bridge != "" || plans[0].OutboundSpec.OutboundProtocol != "anthropic" {
		t.Fatalf("anthropic client should use native passthrough plan: %+v", plans[0].OutboundSpec)
	}

	openaiRC := &model.RequestContext{KeyID: "api-key-1", Model: "glm-4.5", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", Meta: &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive}}
	plans, err = planner.Plan(context.Background(), openaiRC, catalog, pool)
	if err != nil {
		t.Fatalf("Plan openai: %v", err)
	}
	if got := plans[0].ProviderID; got != "glm-openai" {
		t.Fatalf("openai client first provider = %q, want glm-openai; plans=%+v", got, plans)
	}
	if plans[0].OutboundSpec == nil || plans[0].OutboundSpec.Bridge != "" || plans[0].OutboundSpec.OutboundProtocol != "openai" {
		t.Fatalf("openai client should use native passthrough plan: %+v", plans[0].OutboundSpec)
	}
}

func TestDefaultPlanner_RoutePassthroughOnlyNoLongerBlocksConfiguredBridge(t *testing.T) {
	override := "passthrough_only"
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.5", []model.ModelRoute{
		{ProviderID: "glm-openai", UpstreamName: "glm-4.5", BaseURL: "http://glm-openai", Priority: 1, ProtocolStrategyOverride: &override},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("glm-openai", []model.PoolKey{{ID: "ko", ProviderID: "glm-openai", Plaintext: "sk-openai", Status: model.PoolKeyStatusEnabled}})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-openai": {
			ID:              "glm-openai",
			Status:          "active",
			ProviderProfile: "openai_compatible",
			OwnedBy:         "zhipu",
			ProtocolBindings: []configsync.ProtocolBinding{
				{Name: "anthropic-to-openai", Priority: 100, OutboundProtocol: "openai", AuthScheme: "bearer", TranslatorKey: "standard_to_openai", Bridge: "anthropic_to_openai_chat", Accepts: []configsync.BindingAccept{{Protocol: "anthropic", Capabilities: []string{"chat"}, RequestContract: "anthropic_messages"}}},
			},
		},
	})

	rc := &model.RequestContext{KeyID: "api-key-1", Model: "glm-4.5", InboundProtocol: "anthropic", Capability: "chat", RequestContract: "anthropic_messages", Meta: &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive}}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("route passthrough_only is a retired loss switch and must not block the configured bridge: %v trace=%+v", err, rc.ProtocolStrategyTrace)
	}
	if len(plans) != 1 || plans[0].OutboundSpec == nil || plans[0].OutboundSpec.Bridge != "anthropic_to_openai_chat" {
		t.Fatalf("plans=%+v, want configured anthropic_to_openai_chat bridge", plans)
	}
}
