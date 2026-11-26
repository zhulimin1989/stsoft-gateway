package upstream

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func TestBuiltinProtocolBundles(t *testing.T) {
	got := BuiltinProtocolBundles()
	if len(got) != 8 {
		t.Fatalf("expected 8 builtin bundles, got %d", len(got))
	}
	keys := map[string]bool{}
	for _, item := range got {
		if item.Key == "" {
			t.Fatal("expected non-empty bundle key")
		}
		if item.Bundle.Request == nil || item.Bundle.Response == nil {
			t.Fatalf("expected request+response adapters for bundle %q", item.Key)
		}
		keys[item.Key] = true
	}
	for _, key := range []string{
		providerprofile.BundleOpenAI,
		providerprofile.BundleAzure,
		providerprofile.BundleDoubao,
		providerprofile.BundleAnthropic,
		providerprofile.BundleGemini,
		providerprofile.BundleGLM,
		providerprofile.BundleCohere,
		providerprofile.BundleOpenAIResponses,
	} {
		if !keys[key] {
			t.Fatalf("expected builtin bundle key %q", key)
		}
	}
}

func TestRegisterProtocolBundles(t *testing.T) {
	reg := NewAdapterRegistry()
	openai := chat.NewOpenAI()
	RegisterProtocolBundles(reg, NamedBundle{
		Key: providerprofile.BundleOpenAI,
		Bundle: ProtocolAdapterBundle{
			Request:  openai,
			Response: openai,
		},
	})
	if got := reg.GetRequestAdapter(providerprofile.BundleOpenAI); got == nil {
		t.Fatal("expected registered request adapter")
	}
}
