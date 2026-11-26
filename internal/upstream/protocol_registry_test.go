package upstream

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func TestProtocolRegistryRegisterAndGet(t *testing.T) {
	reg := NewProtocolRegistry()
	openai := chat.NewOpenAI()
	bundle := ProtocolAdapterBundle{
		Request:  openai,
		Response: openai,
	}
	reg.Register("openai", bundle)

	got, ok := reg.Get("openai")
	if !ok {
		t.Fatal("expected bundle")
	}
	if got.Request != bundle.Request || got.Response != bundle.Response {
		t.Fatal("bundle mismatch")
	}
}

func TestAdapterRegistryResolveViaProviderProfile(t *testing.T) {
	profiles := providerprofile.NewRegistry()
	profiles.Register(providerprofile.OpenAICompatibleProfile("deepseek"))

	reg := NewAdapterRegistry()
	reg.SetProviderProfiles(profiles)
	openai := chat.NewOpenAI()
	reg.RegisterProtocolBundle("openai", ProtocolAdapterBundle{
		Request:  openai,
		Response: openai,
	})

	if got := reg.ResolveRequestAdapter("deepseek"); got != openai {
		t.Fatalf("ResolveRequestAdapter()=%T, want %T", got, openai)
	}
	if got := reg.ResolveResponseAdapter("deepseek"); got != openai {
		t.Fatalf("ResolveResponseAdapter()=%T, want %T", got, openai)
	}
}

func TestAdapterRegistryProviderProfilesRequireExplicitRefresh(t *testing.T) {
	profiles := providerprofile.NewRegistry()
	profiles.Register(providerprofile.OpenAICompatibleProfile("openai"))

	reg := NewDefaultAdapterRegistry(profiles)
	if binding := reg.ResolveBinding("provider-uuid"); binding.ProfileFound {
		t.Fatalf("unexpected profile before alias refresh: %+v", binding)
	}

	if ok := profiles.RegisterAlias("provider-uuid", "openai"); !ok {
		t.Fatal("expected alias registration to succeed")
	}
	if binding := reg.ResolveBinding("provider-uuid"); binding.ProfileFound {
		t.Fatalf("snapshot should stay unchanged until SetProviderProfiles, got %+v", binding)
	}

	reg.SetProviderProfiles(profiles)
	binding := reg.ResolveBinding("provider-uuid")
	if !binding.ProfileFound {
		t.Fatalf("expected alias to be visible after refresh, got %+v", binding)
	}
	if binding.BundleKey != providerprofile.BundleOpenAI {
		t.Fatalf("bundle key = %q, want %q", binding.BundleKey, providerprofile.BundleOpenAI)
	}
}

func TestAdapterRegistryValidateProviderProfiles(t *testing.T) {
	profiles := providerprofile.NewRegistry()
	profiles.Register(providerprofile.OpenAICompatibleProfile("deepseek"))
	profiles.Register(providerprofile.OpenAICompatibleProfileWithBundle("azure-cn", providerprofile.BundleAzure, providerprofile.AuthXAPIKey))

	reg := NewDefaultAdapterRegistry(profiles)
	if err := reg.ValidateProviderProfiles(nil); err != nil {
		t.Fatalf("expected profiles to validate, got %v", err)
	}
}

func TestAdapterRegistryValidateProviderProfiles_MissingBundle(t *testing.T) {
	profiles := providerprofile.NewRegistry()
	profiles.Register(providerprofile.OpenAICompatibleProfileWithBundle("custom", "missing-bundle", providerprofile.AuthBearer))

	reg := NewDefaultAdapterRegistry(profiles)
	if err := reg.ValidateProviderProfiles(nil); err == nil {
		t.Fatal("expected validation failure for missing bundle")
	}
}

// PR-22AE: ResolveBinding is now uniquely determined by provider.api_type
// via profile registry — no override mechanism. The previous "override
// wins over profile" path is gone.
func TestAdapterRegistryResolveBinding(t *testing.T) {
	profiles := providerprofile.NewRegistry()
	profiles.Register(providerprofile.OpenAICompatibleProfile("deepseek"))
	profiles.Register(providerprofile.OpenAICompatibleProfileWithBundle("azure-cn", providerprofile.BundleAzure, providerprofile.AuthXAPIKey))

	reg := NewDefaultAdapterRegistry(profiles)

	binding := reg.ResolveBinding("deepseek")
	if !binding.ProfileFound {
		t.Fatal("expected deepseek profile to be found")
	}
	if binding.BundleKey != providerprofile.BundleOpenAI {
		t.Fatalf("expected openai bundle, got %q", binding.BundleKey)
	}
	if binding.UpstreamProtocol != providerprofile.ProtocolOpenAI {
		t.Fatalf("expected openai protocol, got %q", binding.UpstreamProtocol)
	}
	if binding.ProfileProtocol != providerprofile.ProtocolOpenAI {
		t.Fatalf("expected openai profile protocol, got %q", binding.ProfileProtocol)
	}

	// azure-cn is OpenAI-compatible profile but with Azure bundle key —
	// the bundle (azure) wins, derived entirely from the profile.
	azureBinding := reg.ResolveBinding("azure-cn")
	if azureBinding.BundleKey != providerprofile.BundleAzure {
		t.Fatalf("expected azure bundle from profile, got %q", azureBinding.BundleKey)
	}
}
