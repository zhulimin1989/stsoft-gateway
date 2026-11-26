package routing

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestDefaultPlanner_RouteCapabilitiesNoLongerRejectRequestFeatures(t *testing.T) {
	cases := []struct {
		name string
		rc   *model.RequestContext
	}{
		{
			name: "tools",
			rc: &model.RequestContext{
				Model:           "gpt-4o",
				InboundProtocol: "openai",
				Capability:      "chat",
				RequestContract: "chat_completions",
				Std: &model.StandardRequest{
					Model:      "gpt-4o",
					Messages:   []model.StandardMessage{{Role: "user"}},
					Tools:      []model.StandardTool{{Type: "function", Function: model.ToolFunction{Name: "f"}}},
					ToolChoice: json.RawMessage(`"auto"`),
				},
			},
		},
		{
			name: "vision",
			rc: &model.RequestContext{
				Model:           "gpt-4o",
				InboundProtocol: "openai",
				Capability:      "chat",
				RequestContract: "chat_completions",
				HasVision:       true,
				Std: &model.StandardRequest{
					Model:    "gpt-4o",
					Messages: []model.StandardMessage{{Role: "user"}},
				},
			},
		},
		{
			name: "json_mode",
			rc: &model.RequestContext{
				Model:           "gpt-4o",
				InboundProtocol: "openai",
				Capability:      "chat",
				RequestContract: "chat_completions",
				Std: &model.StandardRequest{
					Model:          "gpt-4o",
					Messages:       []model.StandardMessage{{Role: "user"}},
					ResponseFormat: json.RawMessage(`{"type":"json_object"}`),
				},
			},
		},
		{
			name: "reasoning",
			rc: &model.RequestContext{
				Model:           "gpt-4o",
				InboundProtocol: "openai",
				Capability:      "chat",
				RequestContract: "chat_completions",
				Std: &model.StandardRequest{
					Model:     "gpt-4o",
					Messages:  []model.StandardMessage{{Role: "user"}},
					Reasoning: &model.Reasoning{Effort: "high"},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			catalog := model.NewModelCatalog()
			catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
				ProviderID:   "openai",
				UpstreamName: "gpt-4o",
				BaseURL:      "http://openai",
				Priority:     1,
				Capabilities: []string{"chat"},
			}})
			pool := model.NewKeyPool()
			pool.SetProviderKeys("openai", []model.PoolKey{{
				ID:         "k1",
				ProviderID: "openai",
				Plaintext:  "sk-test",
				Status:     "enabled",
				Priority:   1,
			}})
			planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
			installProtocolBindingTestSnapshot(planner)

			plans, err := planner.Plan(context.Background(), tc.rc, catalog, pool)
			if err != nil {
				t.Fatalf("route capabilities must not reject %s request: %v", tc.name, err)
			}
			if len(plans) != 1 || plans[0].ProviderID != "openai" {
				t.Fatalf("expected openai plan, got %+v", plans)
			}
		})
	}
}

func TestDefaultPlanner_EmptyRouteCapabilitiesStillPassThroughFeatureRequests(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      "http://openai",
		Priority:     1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-test", Status: "enabled", Priority: 1}})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		Std: &model.StandardRequest{
			Model:    "gpt-4o",
			Messages: []model.StandardMessage{{Role: "user"}},
			Tools:    []model.StandardTool{{Type: "function", Function: model.ToolFunction{Name: "f"}}},
		},
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("empty route capabilities must no longer fail closed for tools: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected one plan, got %+v", plans)
	}
}
