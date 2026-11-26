package routing

import "github.com/tokenplatform/gateway/internal/configsync"

func installProtocolBindingTestSnapshot(p *DefaultPlanner) {
	if p == nil {
		return
	}
	providers := MapProviderSnapshot{}
	for _, id := range []string{
		"openai", "openai-primary", "openai-backup", "openai-compat", "openai-native", "openai-us", "openai-eu",
		"backup", "primary", "p", "p1", "p2", "p3", "x", "a", "b", "any", "other", "mystery",
		"anthropic", "zhipu", "azure", "cold", "fresh", "stale", "warm", "heavy", "light", "hi", "lo",
		"provider-a", "provider-b", "provider-c", "provider-fallback", "prov-a", "prov-b",
		"provider1", "provider2", "provider-1", "provider-2", "provider-3",
	} {
		bindings := testProtocolBindings("openai")
		switch id {
		case "anthropic":
			bindings = testProtocolBindings("anthropic", "openai_to_anthropic")
		case "zhipu":
			bindings = testProtocolBindings("glm", "glm_coding")
		case "openai-native":
			bindings = testProtocolBindings("openai_responses")
		case "openai-compat":
			bindings = testProtocolBindings("openai")
		}
		providers[id] = configsync.ProviderInfo{ID: id, ProtocolBindings: bindings}
	}
	p.SetProviderSnapshot(providers)
}
