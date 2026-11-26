package dispatch

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/convert"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/routing"
)

func TestResponsesAdmission_CodexShapeBuiltinToolsAdmitAndDropToEightFunctions(t *testing.T) {
	rc := decodeCodexResponsesReplay(t)

	planner := responsesAdmissionPlannerForTest()
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai-chat",
		UpstreamName: "gpt-4o",
		BaseURL:      "http://openai-chat",
		Priority:     1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai-chat", []model.PoolKey{{ID: "ko", ProviderID: "openai-chat", Plaintext: "sk-openai", Status: model.PoolKeyStatusEnabled}})

	plans, err := planner.Plan(t.Context(), rc, catalog, pool)
	if err != nil {
		if plannerErr, ok := err.(*routing.PlannerError); ok {
			t.Fatalf("planner must admit Codex-shaped builtin-tool replay: %v attrs=%+v trace=%+v requirement=%+v", err, plannerErr.Attrs, rc.ProtocolStrategyTrace, rc.RequestRequirement)
		}
		t.Fatalf("planner must admit Codex-shaped builtin-tool replay: %v trace=%+v", err, rc.ProtocolStrategyTrace)
	}
	if len(plans) != 1 || plans[0].OutboundSpec == nil || plans[0].OutboundSpec.Bridge != bindingspec.BridgeResponsesToChat {
		t.Fatalf("plans=%+v, want one responses_to_chat bridge plan", plans)
	}
	if got := rc.ProtocolStrategyTrace.ReasonCode; got != model.ProtocolStrategyReasonBridgeLowLoss {
		t.Fatalf("planner reason=%q, want %q trace=%+v", got, model.ProtocolStrategyReasonBridgeLowLoss, rc.ProtocolStrategyTrace)
	}

	if err := enforceResponsesContract(rc, plans[0]); err != nil {
		t.Fatalf("dispatch gate must admit Codex-shaped builtin-tool replay: %v steps=%+v", err, rc.EventDecisionSteps)
	}

	body, err := convert.ResponsesToOpenAIChat(rc.Std, convert.Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("ResponsesToOpenAIChat: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode translated body: %v body=%s", err, body)
	}
	tools, ok := got["tools"].([]any)
	if !ok {
		t.Fatalf("translated body missing tools array: %s", body)
	}
	if len(tools) != 8 {
		t.Fatalf("translated tools len=%d, want 8 function tools body=%s", len(tools), body)
	}
	for i, rawTool := range tools {
		tool, ok := rawTool.(map[string]any)
		if !ok {
			t.Fatalf("tool[%d] not object: %#v", i, rawTool)
		}
		if tool["type"] != "function" {
			t.Fatalf("tool[%d].type=%v, want function body=%s", i, tool["type"], body)
		}
	}
	for _, forbidden := range []string{"namespace", "web_search"} {
		if strings.Contains(string(body), `"`+forbidden+`"`) {
			t.Fatalf("translated body must drop builtin tool type %q: %s", forbidden, body)
		}
	}
	t.Logf("codex replay admitted: planner_reason=%s builtin=%v translated_function_tools=%d", rc.ProtocolStrategyTrace.ReasonCode, rc.Hints.BuiltinTools, len(tools))
}

func decodeCodexResponsesReplay(t *testing.T) *model.RequestContext {
	t.Helper()
	body := `{
		"model":"gpt-4o",
		"input":"hello",
		"stream":true,
		"store":false,
		"parallel_tool_calls":false,
		"include":["reasoning.encrypted_content"],
		"reasoning":{"effort":"medium"},
		"tools":[
			{"type":"namespace","name":"multi_agent_v1","description":"coordinate agents"},
			{"type":"web_search","search_context_size":"low"},
			{"type":"function","name":"apply_patch","parameters":{"type":"object","properties":{"patch":{"type":"string"}},"required":["patch"]}},
			{"type":"function","name":"shell","parameters":{"type":"object","properties":{"cmd":{"type":"string"}},"required":["cmd"]}},
			{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}},
			{"type":"function","name":"write_file","parameters":{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"]}},
			{"type":"function","name":"list_files","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}},
			{"type":"function","name":"search","parameters":{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}},
			{"type":"function","name":"update_plan","parameters":{"type":"object","properties":{"plan":{"type":"array"}},"required":["plan"]}},
			{"type":"function","name":"view_image","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}
		]
	}`
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	rc, err := ingress.DecodeResponsesRequest(r)
	if err != nil {
		t.Fatalf("DecodeResponsesRequest: %v", err)
	}
	if got, want := rc.Hints.BuiltinTools, []string{"namespace", "web_search"}; !reflectDeepEqualStrings(got, want) {
		t.Fatalf("BuiltinTools=%v, want %v", got, want)
	}
	if len(rc.Std.Tools) != 10 {
		t.Fatalf("decoded tools len=%d, want 10", len(rc.Std.Tools))
	}
	rc.KeyID = "api-key-1"
	rc.Model = rc.Std.Model
	rc.InboundProtocol = bindingspec.InboundResponses
	rc.ResponseContract = model.ResponseContractResponses
	rc.Meta = &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive}
	rc.Capability = bindingspec.CapabilityChat
	rc.RequestContract = bindingspec.ContractResponses
	rc.RequestRequirement = model.RequestRequirement{}
	return rc
}

func reflectDeepEqualStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
