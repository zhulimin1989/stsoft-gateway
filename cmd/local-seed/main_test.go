package main

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
)

func TestLocalSeedProviderProtocolBindingsValidate(t *testing.T) {
	provider := localSeedProvider("http://127.0.0.1:9999")
	if err := configsync.ValidateProviderProtocolBindingsRegistry(provider); err != nil {
		t.Fatalf("local seed provider protocol bindings should validate: %v", err)
	}
	for _, binding := range provider.ProtocolBindings {
		if binding.Name == "openai-embeddings" {
			continue
		}
		found := false
		for _, profile := range binding.CapabilityProfiles {
			if profile == "openai.chat_completions.full" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("binding %q missing openai.chat_completions.full (include_usage stays unknown)", binding.Name)
		}
	}
}
