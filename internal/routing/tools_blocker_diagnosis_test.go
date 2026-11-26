package routing

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// Diagnosis for "kimi/glm tools don't work". Tools support is no longer
// admitted from route.Capabilities. Same-wire requests are planned by protocol
// binding and the upstream decides whether the model supports the feature.
func kimiToolsPlanner(t *testing.T, routeCaps []string) (*DefaultPlanner, *model.RequestContext, *model.ModelCatalog, *model.KeyPool) {
	t.Helper()
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"kimi": {ID: "kimi", BaseURL: "http://kimi.local", ProtocolBindings: []configsync.ProtocolBinding{{
			Name:               "kimi-openai-chat",
			OutboundProtocol:   "openai",
			AuthScheme:         "bearer",
			TranslatorKey:      "passthrough",
			Accepts:            []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
			CapabilityProfiles: []string{"openai.chat_completions.tools"},
		}}},
	})
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("kimi-k2", []model.ModelRoute{{
		ProviderID: "kimi", UpstreamName: "kimi-k2", BaseURL: "http://kimi.local", Priority: 1, Capabilities: routeCaps,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("kimi", []model.PoolKey{{ID: "k1", ProviderID: "kimi", Status: "enabled", Plaintext: "sk-x", Priority: 1}})

	std := &model.StandardRequest{Model: "kimi-k2", Tools: []model.StandardTool{{Type: "function", Function: model.ToolFunction{Name: "f"}}}, ToolChoice: json.RawMessage(`"auto"`)}
	rc := &model.RequestContext{Model: "kimi-k2", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", HasToolCalls: true, Std: std}
	rc.RequestRequirement = model.BuildRequestRequirement(rc)
	return planner, rc, catalog, pool
}

func TestToolsBlocker_RouteWithoutToolsCapability_DefaultSameWirePassthrough(t *testing.T) {
	planner, rc, catalog, pool := kimiToolsPlanner(t, []string{"chat"}) // route does NOT declare tools
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("same-wire tools request must defer capability judgment to upstream, got: %v", err)
	}
	if len(plans) == 0 {
		t.Fatal("expected same-wire attempt plan despite route missing tools capability")
	}
}

func TestToolsBlocker_RouteWithoutToolsCapability_EnforceStillIgnoresRouteCapability(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	planner, rc, catalog, pool := kimiToolsPlanner(t, []string{"chat"}) // route does NOT declare tools
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("route capability must not reject even with binding admission enforce: %v", err)
	}
	if len(plans) == 0 {
		t.Fatal("expected attempt plan despite route missing tools capability")
	}
}

func TestToolsBlocker_RouteWithToolsCapability_Admitted(t *testing.T) {
	planner, rc, catalog, pool := kimiToolsPlanner(t, []string{"chat", "tools"}) // route declares tools
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("route capability metadata must not block tools passthrough, got: %v", err)
	}
	if len(plans) == 0 {
		t.Fatal("expected an attempt plan")
	}
}

func TestToolsBlocker_GLMRouteWithToolsCapability_Admitted(t *testing.T) {
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"zhipu": {ID: "zhipu", BaseURL: "http://glm.local", ProtocolBindings: []configsync.ProtocolBinding{{
			Name:               "openai-chat-to-glm",
			OutboundProtocol:   "glm",
			AuthScheme:         "bearer",
			TranslatorKey:      "passthrough",
			Accepts:            []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
			CapabilityProfiles: []string{"openai.chat_completions.tools"},
		}}},
	})
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-5", []model.ModelRoute{{
		ProviderID: "zhipu", UpstreamName: "glm-5", BaseURL: "http://glm.local", Priority: 1, Capabilities: []string{"chat", "tools"},
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("zhipu", []model.PoolKey{{ID: "k1", ProviderID: "zhipu", Status: "enabled", Plaintext: "sk-x", Priority: 1}})
	std := &model.StandardRequest{Model: "glm-5", Tools: []model.StandardTool{{Type: "function", Function: model.ToolFunction{Name: "f"}}}, ToolChoice: json.RawMessage(`"auto"`)}
	rc := &model.RequestContext{Model: "glm-5", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", HasToolCalls: true, Std: std}
	rc.RequestRequirement = model.BuildRequestRequirement(rc)
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("GLM route declaring tools must admit tools request, got: %v", err)
	}
	if len(plans) == 0 {
		t.Fatal("expected GLM tools plan")
	}
}
