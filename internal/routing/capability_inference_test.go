package routing

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestBuildRequestRequirement_ResponseFormatFeatures(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		wantFeature string
		wantValue   string
	}{
		{"empty/unset", "", "", ""},
		{"null literal", "null", "", ""},
		{"type=text", `{"type":"text"}`, "", ""},
		{"type=json_object", `{"type":"json_object"}`, model.RequestFeatureJSONMode, "json_object"},
		{"type=json_schema", `{"type":"json_schema","json_schema":{"name":"X"}}`, model.RequestFeatureJSONSchema, "json_schema"},
		{"unknown type", `{"type":"banana"}`, "", ""},
		{"malformed shape", `"not-an-object"`, "", ""},
		{"missing type field", `{}`, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc := &model.RequestContext{
				Std: &model.StandardRequest{},
			}
			if tc.raw != "" {
				rc.Std.ResponseFormat = json.RawMessage(tc.raw)
			}
			req := model.BuildRequestRequirement(rc)
			if tc.wantFeature == "" {
				if containsString(req.RequiredFeatures, model.RequestFeatureJSONMode) || containsString(req.RequiredFeatures, model.RequestFeatureJSONSchema) {
					t.Fatalf("BuildRequestRequirement(%q) features = %v, want no JSON capability feature", tc.raw, req.RequiredFeatures)
				}
				return
			}
			if !containsString(req.RequiredFeatures, tc.wantFeature) {
				t.Fatalf("BuildRequestRequirement(%q) features = %v, want %q", tc.raw, req.RequiredFeatures, tc.wantFeature)
			}
			if got := req.ParamValues[model.RequestParamResponseFormat]; got != tc.wantValue {
				t.Fatalf("response_format param value = %q, want %q", got, tc.wantValue)
			}
		})
	}
}

func TestDefaultPlanner_StreamPlusTools_DoesNotConsultRouteCapabilities(t *testing.T) {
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
		Plaintext:  "s",
		Status:     "enabled",
		Priority:   1,
	}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		Stream:          true,
		Std: &model.StandardRequest{
			Model:    "gpt-4o",
			Messages: []model.StandardMessage{{Role: "user"}},
			Stream:   true,
			Tools:    []model.StandardTool{{Type: "function", Function: model.ToolFunction{Name: "f"}}},
		},
	}

	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("stream+tools should pass through without route capability admission: %v", err)
	}
	if len(plans) == 0 {
		t.Fatal("expected at least one plan")
	}
	if plans[0].ProviderID != "openai" {
		t.Fatalf("expected openai route, got %q", plans[0].ProviderID)
	}
}
