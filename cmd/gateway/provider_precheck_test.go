package main

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/upstream"
)

func TestPrecheckProviderBundles_ProtocolBindingBundleOK(t *testing.T) {
	providers := map[string]configsync.ProviderInfo{"p": testGatewayProvider()}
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

func TestPrecheckProviderBundles_UnknownOutboundProtocolBundle(t *testing.T) {
	bad := testGatewayProvider(configsync.ProtocolBinding{
		Name:             "bad",
		OutboundProtocol: "not_registered",
		AuthScheme:       "bearer",
		Accepts:          []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
	})
	providers := map[string]configsync.ProviderInfo{"p": bad}
	validations := map[string]ProviderValidation{"p": {Status: validationStatusOK}}
	adapters := upstream.NewDefaultAdapterRegistry(providerprofile.NewRegistry())
	got, err := precheckProviderBundles(validations, providerprofile.NewRegistry(), providers, adapters, true)
	if err == nil {
		t.Fatal("strict precheck must fail when a provider resolves to an unknown bundle")
	}
	if got["p"].Status != validationStatusBundleNotRegistered {
		t.Fatalf("status=%s message=%s", got["p"].Status, got["p"].Message)
	}
}

func TestPrecheckProviderBundles_NonStrictFlagsUnknownOutboundProtocolBundle(t *testing.T) {
	bad := testGatewayProvider(configsync.ProtocolBinding{
		Name:             "bad",
		OutboundProtocol: "not_registered",
		AuthScheme:       "bearer",
		Accepts:          []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}},
	})
	providers := map[string]configsync.ProviderInfo{"p": bad}
	validations := map[string]ProviderValidation{"p": {Status: validationStatusOK}}
	adapters := upstream.NewDefaultAdapterRegistry(providerprofile.NewRegistry())
	got, err := precheckProviderBundles(validations, providerprofile.NewRegistry(), providers, adapters, false)
	if err != nil {
		t.Fatalf("non-strict precheck should not fail startup: %v", err)
	}
	if got["p"].Status != validationStatusBundleNotRegistered {
		t.Fatalf("status=%s message=%s", got["p"].Status, got["p"].Message)
	}
}

func TestPrecheckProviderBundles_RerankBindingRequiresRerankAdapter(t *testing.T) {
	provider := testGatewayProvider(configsync.ProtocolBinding{
		Name:             "cohere-rerank",
		OutboundProtocol: "cohere_v2",
		PathPrefix:       "/v2",
		AuthScheme:       "bearer",
		TranslatorKey:    "passthrough",
		Accepts:          []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"rerank"}, RequestContract: "rerank"}},
	})
	providers := map[string]configsync.ProviderInfo{"p": provider}
	validations := map[string]ProviderValidation{"p": {Status: validationStatusOK}}
	adapters := upstream.NewAdapterRegistry()
	adapters.RegisterProtocolBundle("cohere", upstream.ProtocolAdapterBundle{})

	got, err := precheckProviderBundles(validations, providerprofile.NewRegistry(), providers, adapters, true)
	if err == nil {
		t.Fatal("strict precheck must fail when a rerank binding has no rerank adapter")
	}
	if got["p"].Status != validationStatusBundleIncomplete {
		t.Fatalf("status=%s message=%s", got["p"].Status, got["p"].Message)
	}
}
