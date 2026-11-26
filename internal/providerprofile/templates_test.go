package providerprofile

import "testing"

func TestOpenAICompatibleProfileTemplates(t *testing.T) {
	profile := OpenAICompatibleProfile("deepseek")
	if profile.UpstreamProtocol != ProtocolOpenAI {
		t.Fatalf("expected openai protocol, got %q", profile.UpstreamProtocol)
	}
	if profile.BundleKey() != BundleOpenAI {
		t.Fatalf("expected openai bundle, got %q", profile.BundleKey())
	}
	if profile.DefaultAuthType != AuthBearer {
		t.Fatalf("expected bearer auth, got %q", profile.DefaultAuthType)
	}

	azure := OpenAICompatibleProfileWithBundle("azure", BundleAzure, AuthXAPIKey)
	if azure.BundleKey() != BundleAzure {
		t.Fatalf("expected azure bundle, got %q", azure.BundleKey())
	}
	if azure.DefaultAuthType != AuthXAPIKey {
		t.Fatalf("expected x-api-key auth, got %q", azure.DefaultAuthType)
	}
}

func TestDirectProtocolProfile(t *testing.T) {
	profile := DirectProtocolProfile("gemini", ProtocolGemini, AuthXAPIKey)
	if profile.UpstreamProtocol != ProtocolGemini {
		t.Fatalf("expected gemini protocol, got %q", profile.UpstreamProtocol)
	}
	if profile.BundleKey() != ProtocolGemini {
		t.Fatalf("expected bundle to follow protocol, got %q", profile.BundleKey())
	}
}
