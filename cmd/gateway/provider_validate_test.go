package main

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/providerprofile"
)

func testGatewayProvider(bindings ...configsync.ProtocolBinding) configsync.ProviderInfo {
	if len(bindings) == 0 {
		bindings = []configsync.ProtocolBinding{{
			Name:             "openai-chat",
			OutboundProtocol: "openai",
			AuthScheme:       "bearer",
			TranslatorKey:    "passthrough",
			Accepts: []configsync.BindingAccept{{
				Protocol:        "openai",
				Capabilities:    []string{"chat"},
				RequestContract: "chat_completions",
			}},
		}}
	}
	return configsync.ProviderInfo{ID: "p", Status: "active", ProtocolBindings: bindings, DefaultProtocolBinding: bindings[0].Name}
}

func TestValidateAndRegisterProviderProfiles_ProtocolBindingsOK(t *testing.T) {
	profiles := providerprofile.NewRegistry()
	providers := map[string]configsync.ProviderInfo{"p": testGatewayProvider()}
	got, err := validateAndRegisterProviderProfiles(profiles, providers, true)
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if got["p"].Status != validationStatusOK {
		t.Fatalf("status=%s message=%s", got["p"].Status, got["p"].Message)
	}
}

func TestValidateAndRegisterProviderProfiles_MissingProtocolBindings(t *testing.T) {
	profiles := providerprofile.NewRegistry()
	providers := map[string]configsync.ProviderInfo{"p": {ID: "p", Status: "active"}}
	got, err := validateAndRegisterProviderProfiles(profiles, providers, true)
	if err == nil {
		t.Fatal("strict validation must fail when a provider is missing protocol_bindings")
	}
	if got["p"].Status != validationStatusMissingProtocolBindings {
		t.Fatalf("status=%s message=%s", got["p"].Status, got["p"].Message)
	}
}

func TestValidateAndRegisterProviderProfiles_NonStrictSkipsInvalidProvider(t *testing.T) {
	profiles := providerprofile.NewRegistry()
	providers := map[string]configsync.ProviderInfo{"p": {ID: "p", Status: "active"}}
	got, err := validateAndRegisterProviderProfiles(profiles, providers, false)
	if err != nil {
		t.Fatalf("non-strict validation should not fail startup: %v", err)
	}
	if got["p"].Status != validationStatusMissingProtocolBindings {
		t.Fatalf("status=%s message=%s", got["p"].Status, got["p"].Message)
	}
}

// F4 / design §14: a provider whose bindings overlap without a unique winner
// must be warn-skipped (not enter the routable set), surfaced as
// invalid_protocol_bindings rather than failing the specific request at
// runtime.
func TestValidateAndRegisterProviderProfiles_AmbiguousProtocolBindings(t *testing.T) {
	profiles := providerprofile.NewRegistry()
	a := configsync.ProtocolBinding{
		Name: "a", Priority: 100, OutboundProtocol: "openai", AuthScheme: "bearer", TranslatorKey: "passthrough",
		Accepts: []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
	}
	b := a
	b.Name = "b"
	b.OutboundProtocol = "glm"
	prov := testGatewayProvider(a, b)
	got, err := validateAndRegisterProviderProfiles(profiles, map[string]configsync.ProviderInfo{"p": prov}, true)
	if err == nil {
		t.Fatal("strict validation must fail for ambiguous protocol_bindings")
	}
	if got["p"].Status != validationStatusInvalidProtocolBindings {
		t.Fatalf("ambiguous provider must be skipped invalid; status=%s message=%s", got["p"].Status, got["p"].Message)
	}
}

func TestValidateAndRegisterProviderProfiles_InvalidProtocolBindings(t *testing.T) {
	profiles := providerprofile.NewRegistry()
	bad := testGatewayProvider()
	bad.ProtocolBindings[0].OutboundProtocol = "unknown"
	providers := map[string]configsync.ProviderInfo{"p": bad}
	got, err := validateAndRegisterProviderProfiles(profiles, providers, true)
	if err == nil {
		t.Fatal("strict validation must fail for invalid protocol_bindings")
	}
	if got["p"].Status != validationStatusInvalidProtocolBindings {
		t.Fatalf("status=%s message=%s", got["p"].Status, got["p"].Message)
	}
}

func TestStartupStrict_PrunedProviderDoesNotPanic(t *testing.T) {
	valid := testGatewayProvider()
	invalid := testGatewayProvider(configsync.ProtocolBinding{
		Name:             "anthropic-to-openai-without-bridge",
		OutboundProtocol: "openai",
		AuthScheme:       "bearer",
		TranslatorKey:    "standard_to_openai",
		Accepts: []configsync.BindingAccept{{
			Protocol:        "anthropic",
			Capabilities:    []string{"chat"},
			RequestContract: "anthropic_messages",
		}},
	})

	providers := map[string]configsync.ProviderInfo{"valid": valid}
	if loaded, _, err := configsync.ValidateProviderProtocolBindingsRegistryForLoad(invalid); err == nil {
		providers["invalid"] = loaded
	}

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("strict startup validation must not panic when a pruned provider is skipped before registration: %v", r)
		}
	}()
	got, err := validateAndRegisterProviderProfiles(providerprofile.NewRegistry(), providers, true)
	if err != nil {
		t.Fatalf("strict startup validation should accept remaining healthy providers: %v", err)
	}
	if got["valid"].Status != validationStatusOK {
		t.Fatalf("valid provider status=%s message=%s", got["valid"].Status, got["valid"].Message)
	}
	if _, ok := got["invalid"]; ok {
		t.Fatalf("all-pruned provider must not reach strict startup validation: %+v", got["invalid"])
	}
}
