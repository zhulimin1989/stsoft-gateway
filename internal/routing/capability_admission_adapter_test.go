package routing

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Adapter/Translator capability layer (design §7.4 / Task 6) — the 4th
// admission layer. A binding may declare a feature, but if the converter the
// binding routes through cannot transform it, admission must reject
// adapter_feature_not_implemented instead of silently forwarding.

func contractBinding(translator string, features, params []string) ProtocolBinding {
	return ProtocolBinding{
		Name:              "b",
		OutboundProtocol:  "openai",
		AuthScheme:        "bearer",
		TranslatorKey:     translator,
		Accepts:           []BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
		SupportedFeatures: features,
		SupportedParams:   params,
	}
}

func reqWith(features ...string) model.RequestRequirement {
	return model.RequestRequirement{RequiredFeatures: features}
}

func TestDecideBindingCapability_AdapterImplementsFeature_Allow(t *testing.T) {
	b := contractBinding("standard_to_openai", []string{"function_tools"}, []string{"tools"})
	got := DecideBindingCapability(reqWith("function_tools"), b)
	if got.Decision != CapabilityDecisionAllow {
		t.Fatalf("expected allow, got %+v", got)
	}
}

func TestDecideBindingCapability_AdapterMissingFeature_Reject(t *testing.T) {
	// Binding DECLARES mcp_tools, but no body-level translator can execute
	// server-side MCP — the adapter layer must reject.
	b := contractBinding("standard_to_openai", []string{"mcp_tools"}, nil)
	got := DecideBindingCapability(reqWith("mcp_tools"), b)
	if got.Decision != CapabilityDecisionReject || got.Reason != RejectAdapterFeatureNotImplemented {
		t.Fatalf("expected adapter_feature_not_implemented reject, got %+v", got)
	}
	if got.MissingFeature != "mcp_tools" {
		t.Fatalf("expected missing_feature=mcp_tools, got %q", got.MissingFeature)
	}
}

func TestDecideBindingCapability_AdapterMissingServerSideTools_Reject(t *testing.T) {
	b := contractBinding("standard_to_openai", []string{"server_side_tools"}, nil)
	got := DecideBindingCapability(reqWith("server_side_tools"), b)
	if got.Decision != CapabilityDecisionReject || got.Reason != RejectAdapterFeatureNotImplemented {
		t.Fatalf("expected adapter_feature_not_implemented reject, got %+v", got)
	}
	if got.MissingFeature != "server_side_tools" {
		t.Fatalf("expected missing_feature=server_side_tools, got %q", got.MissingFeature)
	}
}

func TestDecideBindingCapability_PassthroughAdapterPermissive(t *testing.T) {
	b := contractBinding("passthrough", []string{"function_tools"}, []string{"tools"})
	got := DecideBindingCapability(reqWith("function_tools"), b)
	if got.Decision != CapabilityDecisionAllow {
		t.Fatalf("passthrough must be adapter-permissive, got %+v", got)
	}
}
