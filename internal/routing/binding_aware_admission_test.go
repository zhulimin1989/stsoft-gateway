package routing

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// Binding-aware admission. These tests pin the MiniMax-class fix: a
// runtime-declared OpenAI-compatible provider must be admitted for a tools
// request when its binding capability contract declares tools support — and
// rejected (with a layered reason) when the contract does not.

func toolsRequestContext() *model.RequestContext {
	std := &model.StandardRequest{
		Model:      "minimax-m3",
		Tools:      []model.StandardTool{{Type: "function"}},
		ToolChoice: json.RawMessage(`"auto"`),
	}
	rc := &model.RequestContext{
		Model:           "minimax-m3",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		HasToolCalls:    true,
		Std:             std,
	}
	rc.RequestRequirement = model.BuildRequestRequirement(rc)
	return rc
}

func minimaxPlanner(t *testing.T, binding configsync.ProtocolBinding) (*DefaultPlanner, *model.ModelCatalog, *model.KeyPool) {
	t.Helper()
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"minimax": {ID: "minimax", BaseURL: "http://minimax.local", ProtocolBindings: []configsync.ProtocolBinding{binding}},
	})
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("minimax-m3", []model.ModelRoute{{
		ProviderID:   "minimax",
		UpstreamName: "minimax-m3",
		BaseURL:      "http://minimax.local",
		Priority:     1,
		Capabilities: []string{"chat", "tools", "reasoning"},
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("minimax", []model.PoolKey{{ID: "k1", ProviderID: "minimax", Status: "enabled", Plaintext: "sk-x", Priority: 1}})
	return planner, catalog, pool
}

func TestBindingAwareAdmission_DynamicProviderWithToolsContract_Admitted(t *testing.T) {
	// The provider id is irrelevant: a capability contract declaring tools is
	// sufficient to admit the request.
	binding := configsync.ProtocolBinding{
		Name:              "minimax-openai-chat",
		OutboundProtocol:  "openai",
		AuthScheme:        "bearer",
		TranslatorKey:     "passthrough",
		Accepts:           []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
		SupportedFeatures: []string{"function_tools"},
		SupportedParams:   []string{"tools", "tool_choice"},
		ParamConstraints:  map[string][]string{"tool_choice": {"auto", "none"}},
	}
	planner, catalog, pool := minimaxPlanner(t, binding)
	plans, err := planner.Plan(context.Background(), toolsRequestContext(), catalog, pool)
	if err != nil {
		t.Fatalf("dynamic provider with tools contract must be admitted, got error: %v", err)
	}
	if len(plans) == 0 {
		t.Fatal("expected at least one attempt plan for tools-capable binding")
	}
	if plans[0].ProviderID != "minimax" {
		t.Fatalf("expected minimax plan, got %q", plans[0].ProviderID)
	}
}

func TestBindingAwareAdmission_DynamicProviderWithoutToolsContract_DefaultSameWirePassthrough(t *testing.T) {
	// Same dynamic provider, but its contract does NOT declare function_tools.
	// In the same-wire passthrough lane, the gateway no longer pre-judges that
	// semantic contract; the upstream decides whether tools are supported.
	binding := configsync.ProtocolBinding{
		Name:             "minimax-openai-chat",
		OutboundProtocol: "openai",
		AuthScheme:       "bearer",
		TranslatorKey:    "passthrough",
		Accepts:          []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
		// Contract present (so the provider is "deferred") but tools NOT supported.
		SupportedParams: []string{"response_format"},
	}
	planner, catalog, pool := minimaxPlanner(t, binding)
	plans, err := planner.Plan(context.Background(), toolsRequestContext(), catalog, pool)
	if err != nil {
		t.Fatalf("same-wire binding without tools contract must pass through, got: %v", err)
	}
	if len(plans) == 0 {
		t.Fatal("expected same-wire attempt plan")
	}
}

func TestBindingAwareAdmission_DynamicProviderWithoutToolsContract_EnforceRestoresReject(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	binding := configsync.ProtocolBinding{
		Name:             "minimax-openai-chat",
		OutboundProtocol: "openai",
		AuthScheme:       "bearer",
		TranslatorKey:    "passthrough",
		Accepts:          []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
		SupportedParams:  []string{"response_format"},
	}
	planner, catalog, pool := minimaxPlanner(t, binding)
	_, err := planner.Plan(context.Background(), toolsRequestContext(), catalog, pool)
	if err == nil {
		t.Fatal("binding without tools contract must reject when same-wire admission is enforced")
	}
	pe, ok := err.(*PlannerError)
	if !ok {
		t.Fatalf("expected *PlannerError, got %T: %v", err, err)
	}
	src, _ := pe.Attrs["reject_source"].(string)
	if src != RejectBindingFeatureNotSupported && src != RejectBindingParamUnsupported {
		t.Fatalf("expected layered binding capability reject_source, got %q (attrs=%#v)", src, pe.Attrs)
	}
}

func TestBindingAwareAdmission_MiniMaxExtensionProfile_AdmitsThinkingAndStampsFieldPolicy(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	reasoningSplit := true
	std := &model.StandardRequest{
		Model:          "minimax-m3",
		Messages:       []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Thinking:       json.RawMessage(`{"type":"adaptive"}`),
		ReasoningSplit: &reasoningSplit,
	}
	rc := &model.RequestContext{
		Model:           "minimax-m3",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		Std:             std,
	}
	rc.RequestRequirement = model.BuildRequestRequirement(rc)
	binding := configsync.ProtocolBinding{
		Name:               "minimax-openai-chat",
		OutboundProtocol:   "openai",
		AuthScheme:         "bearer",
		TranslatorKey:      "standard_to_openai",
		Accepts:            []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
		CapabilityProfiles: []string{"openai.chat_completions.base", "minimax.openai_chat.thinking", "minimax.openai_chat.response_extensions"},
	}
	planner, catalog, pool := minimaxPlanner(t, binding)
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		if pe, ok := err.(*PlannerError); ok {
			t.Fatalf("minimax extension profile must admit thinking request: %v attrs=%v", err, pe.Attrs)
		}
		t.Fatalf("minimax extension profile must admit thinking request: %v", err)
	}
	if len(plans) == 0 || plans[0].OutboundSpec == nil {
		t.Fatal("expected plan with OutboundSpec")
	}
	if got := plans[0].OutboundSpec.RequestFieldDisposition["thinking"]; got != "preserve" {
		t.Fatalf("RequestFieldDisposition[thinking]=%q, want preserve", got)
	}
	if got := plans[0].OutboundSpec.ResponseFieldDisposition["reasoning_details"]; got != "preserve_vendor_extra" {
		t.Fatalf("ResponseFieldDisposition[reasoning_details]=%q, want preserve_vendor_extra", got)
	}
}
