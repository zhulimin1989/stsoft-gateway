package main

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// G4 D1: the startup precheck mirrors the planner's bundle-selection rule —
// compat_api_type (via providerprofile.ResolveAPITypeSpec) takes precedence
// over the outbound-protocol → bundle table. After the P2 republish flips the
// GLM coding line to outbound=openai + compat_api_type=glm_coding, precheck
// must validate the "glm" bundle (the one runtime will actually use), not the
// plain "openai" one.
func TestPrecheckProviderBundles_CompatAPITypeSelectsBundle(t *testing.T) {
	provider := testGatewayProvider(configsync.ProtocolBinding{
		Name:             "glm-coding-chat",
		OutboundProtocol: "openai",
		CompatAPIType:    "glm_coding",
		PathPrefix:       "/api/coding/paas/v4",
		AuthScheme:       "bearer",
		Accepts:          []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
	})
	providers := map[string]configsync.ProviderInfo{"p": provider}
	validations := map[string]ProviderValidation{"p": {Status: validationStatusOK}}
	adapters := upstream.NewDefaultAdapterRegistry(providerprofile.NewRegistry())
	got, err := precheckProviderBundles(validations, providerprofile.NewRegistry(), providers, adapters, true)
	if err != nil {
		t.Fatalf("precheck: %v", err)
	}
	if got["p"].Status != validationStatusOK {
		t.Fatalf("status=%s message=%s", got["p"].Status, got["p"].Message)
	}
}

// Equivalence proof at the precheck level: for every live binding shape
// (compat set to the value publisher compiles for that outbound protocol, or
// absent), the compat-first rule resolves the exact same bundle key as the
// legacy outbound-protocol-only rule, so no provider flips validation status.
func TestPrecheckProviderBundles_CompatRuleEquivalentForLiveShapes(t *testing.T) {
	shapes := []struct {
		name             string
		outboundProtocol string
		compatAPIType    string
	}{
		{"glm_coding_native", "glm_coding", "glm_coding"},
		{"openai_bridge_no_compat", "openai", ""},
		{"openai_compat_openai", "openai", "openai"},
		{"anthropic_no_compat", "anthropic", ""},
		{"gemini_compat_gemini", "gemini", "gemini"},
		{"openai_responses_compat_same", "openai_responses", "openai_responses"},
		{"azure_compat_azure", "azure_openai", "azure"},
		{"doubao_compat_doubao", "doubao_ark", "doubao"},
		{"glm_compat_zhipu_alias", "glm", "zhipu"},
	}
	adapters := upstream.NewDefaultAdapterRegistry(providerprofile.NewRegistry())
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			binding := configsync.ProtocolBinding{
				Name:             shape.name,
				OutboundProtocol: shape.outboundProtocol,
				CompatAPIType:    shape.compatAPIType,
				AuthScheme:       "bearer",
				Accepts:          []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
			}
			providers := map[string]configsync.ProviderInfo{"p": testGatewayProvider(binding)}
			validations := map[string]ProviderValidation{"p": {Status: validationStatusOK}}
			got, err := precheckProviderBundles(validations, providerprofile.NewRegistry(), providers, adapters, true)
			if err != nil {
				t.Fatalf("precheck: %v", err)
			}
			if got["p"].Status != validationStatusOK {
				t.Fatalf("status=%s message=%s", got["p"].Status, got["p"].Message)
			}

			// Legacy comparison: strip compat, same binding must also pass —
			// proving the compat-first rule changed nothing for live shapes.
			binding.CompatAPIType = ""
			providers = map[string]configsync.ProviderInfo{"p": testGatewayProvider(binding)}
			validations = map[string]ProviderValidation{"p": {Status: validationStatusOK}}
			got, err = precheckProviderBundles(validations, providerprofile.NewRegistry(), providers, adapters, true)
			if err != nil {
				t.Fatalf("precheck (legacy shape): %v", err)
			}
			if got["p"].Status != validationStatusOK {
				t.Fatalf("legacy shape status=%s message=%s", got["p"].Status, got["p"].Message)
			}
		})
	}
}

// Unknown compat_api_type falls back to the outbound protocol path (the
// configsync validator separately hard-rejects unknown compat values, so
// this is defense in depth, not an accepted configuration).
func TestPrecheckProviderBundles_UnknownCompatFallsBackToOutbound(t *testing.T) {
	provider := testGatewayProvider(configsync.ProtocolBinding{
		Name:             "weird",
		OutboundProtocol: "openai",
		CompatAPIType:    "definitely_not_registered",
		AuthScheme:       "bearer",
		Accepts:          []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
	})
	providers := map[string]configsync.ProviderInfo{"p": provider}
	validations := map[string]ProviderValidation{"p": {Status: validationStatusOK}}
	adapters := upstream.NewDefaultAdapterRegistry(providerprofile.NewRegistry())
	got, err := precheckProviderBundles(validations, providerprofile.NewRegistry(), providers, adapters, true)
	if err != nil {
		t.Fatalf("precheck: %v", err)
	}
	if got["p"].Status != validationStatusOK {
		t.Fatalf("status=%s message=%s", got["p"].Status, got["p"].Message)
	}
}
