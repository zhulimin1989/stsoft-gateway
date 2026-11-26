package upstream

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/providerprofile"
)

func TestNewDefaultAdapterRegistry_ResolvesBuiltinProviderProfiles(t *testing.T) {
	profiles := providerprofile.NewRegistry()
	profiles.Register(providerprofile.Profile{
		ID:               "deepseek",
		UpstreamProtocol: "openai",
		AdapterBundle:    "openai",
	})
	profiles.Register(providerprofile.Profile{
		ID:               "azure-cn",
		UpstreamProtocol: "openai",
		AdapterBundle:    "azure",
	})

	reg := NewDefaultAdapterRegistry(profiles)

	// M1 PR-4 swap: chat.OpenAI now serves both halves of the openai bundle
	// — its Name() is the unified protocol id "openai_chat" instead of
	// the legacy "_request" / "_response" suffix split.
	if got := reg.ResolveRequestAdapter("deepseek"); got == nil || got.Name() != "openai_chat" {
		t.Fatalf("expected openai_chat request adapter for deepseek, got %#v", got)
	}
	if got := reg.ResolveRequestAdapter("azure-cn"); got == nil || got.Name() != "azure_openai_chat" {
		t.Fatalf("expected azure_openai_chat request adapter, got %#v", got)
	}
	if got := reg.ResolveResponseAdapter("deepseek"); got == nil || got.Name() != "openai_chat" {
		t.Fatalf("expected openai_chat response adapter for deepseek, got %#v", got)
	}
}

// PR-22AE: AdapterOverride removed entirely — bundle selection is now
// derived from provider.api_type via profile registry. The previous
// "override wins over profile" test is gone with that mechanism; an
// unknown provider with no profile falls back to providerID as a
// best-effort bundle key (and lookup fails loudly if no bundle is
// registered under that name).
func TestRegisterBuiltinProtocolBundles_UnknownProviderReturnsNil(t *testing.T) {
	reg := NewDefaultAdapterRegistry(providerprofile.NewRegistry())

	if got := reg.ResolveRequestAdapter("ignored-provider"); got != nil {
		t.Fatalf("unknown provider must yield nil request adapter, got %#v", got)
	}
	if got := reg.ResolveResponseAdapter("ignored-provider"); got != nil {
		t.Fatalf("unknown provider must yield nil response adapter, got %#v", got)
	}
}

func TestNewDefaultAdapterRegistry_ResolvesAllPlannedBuiltinProviders(t *testing.T) {
	// Provider adapter resolution is now data-driven: register one
	// profile per provider using the api_type ProfileBuilder, mirroring
	// what cmd/gateway/wire_dispatch.go does at config-load time.
	profiles := providerprofile.NewRegistry()
	// M1 PR-4 swap: "openai" / "anthropic" Name() values are the unified
	// protocol identifiers ("openai_chat", "anthropic_messages") instead
	// of the legacy "_request" / "_response" split.
	tests := []struct {
		provider     string
		apiType      string
		wantRequest  string
		wantResponse string
	}{
		{provider: "deepseek", apiType: "openai", wantRequest: "openai_chat", wantResponse: "openai_chat"},
		{provider: "kimi", apiType: "openai", wantRequest: "openai_chat", wantResponse: "openai_chat"},
		{provider: "hunyuan", apiType: "openai", wantRequest: "openai_chat", wantResponse: "openai_chat"},
		{provider: "qwen", apiType: "openai", wantRequest: "openai_chat", wantResponse: "openai_chat"},
		{provider: "doubao", apiType: "doubao", wantRequest: "doubao_ark_chat", wantResponse: "doubao_ark_chat"},
		{provider: "azure", apiType: "azure", wantRequest: "azure_openai_chat", wantResponse: "azure_openai_chat"},
		{provider: "anthropic", apiType: "anthropic", wantRequest: "anthropic_messages", wantResponse: "anthropic_messages"},
		{provider: "gemini", apiType: "gemini", wantRequest: "gemini_generate", wantResponse: "gemini_generate"},
		{provider: "zhipu", apiType: "glm", wantRequest: "zhipu_v4_chat", wantResponse: "zhipu_v4_chat"},
	}
	for _, tt := range tests {
		builder, ok := providerprofile.GetProfileBuilder(tt.apiType)
		if !ok {
			t.Fatalf("no ProfileBuilder for api_type=%q", tt.apiType)
		}
		profiles.Register(builder(tt.provider))
	}

	reg := NewDefaultAdapterRegistry(profiles)
	for _, tt := range tests {
		if got := reg.ResolveRequestAdapter(tt.provider); got == nil || got.Name() != tt.wantRequest {
			t.Fatalf("%s request adapter = %#v, want %q", tt.provider, got, tt.wantRequest)
		}
		if got := reg.ResolveResponseAdapter(tt.provider); got == nil || got.Name() != tt.wantResponse {
			t.Fatalf("%s response adapter = %#v, want %q", tt.provider, got, tt.wantResponse)
		}
	}
}
