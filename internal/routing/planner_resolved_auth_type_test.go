package routing

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestPlanner_AuthType_FromProtocolBinding(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("claude-3-5-sonnet", []model.ModelRoute{{ProviderID: "anthropic", UpstreamName: "claude", BaseURL: "https://api.anthropic.com", AuthType: "bearer", Priority: 1}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("anthropic", []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "x", Status: "enabled", Priority: 1}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetProviderSnapshot(MapProviderSnapshot{"anthropic": {ID: "anthropic", BaseURL: "https://api.anthropic.com", ProtocolBindings: testProtocolBindings("anthropic")}})

	rc := &model.RequestContext{Model: "claude-3-5-sonnet", InboundProtocol: "anthropic", Capability: "chat", RequestContract: "anthropic_messages"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if plans[0].AuthType != "x-api-key" {
		t.Fatalf("expected AuthType=x-api-key from protocol binding, got %q", plans[0].AuthType)
	}
}
