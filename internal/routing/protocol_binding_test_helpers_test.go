package routing

import "github.com/tokenplatform/gateway/internal/configsync"

func testProtocolBindings(names ...string) []configsync.ProtocolBinding {
	out := make([]configsync.ProtocolBinding, 0, len(names))
	for _, name := range names {
		out = append(out, testProtocolBinding(name))
	}
	return out
}

// explicitGLMResponsesToChatBinding is the EXPLICIT responses_to_chat bridge
// binding that the producer (publisher, per ADR-0012) emits for a GLM
// responses-serving provider. Post-G3c the gateway no longer synthesizes this
// bridge at runtime, so responses-inbound GLM routing relies on this binding
// being declared in provider data. Pairs with the chat-only "glm" binding.
func explicitGLMResponsesToChatBinding() configsync.ProtocolBinding {
	return configsync.ProtocolBinding{
		Name:               "glm-responses-to-chat",
		Priority:           100,
		OutboundProtocol:   "glm",
		PathPrefix:         "/api/paas/v4",
		AuthScheme:         "bearer",
		TranslatorKey:      "responses_to_chat_synthesis",
		Bridge:             "responses_to_chat",
		CapabilityProfiles: []string{"openai.chat_completions.full"},
		Accepts: []configsync.BindingAccept{{
			Protocol:        "responses",
			Capabilities:    []string{"chat"},
			RequestContract: "responses",
		}},
	}
}

func testProtocolBinding(name string) configsync.ProtocolBinding {
	switch name {
	case "anthropic":
		return configsync.ProtocolBinding{Name: "anthropic-messages", OutboundProtocol: "anthropic", PathPrefix: "/v1", AuthScheme: "x-api-key", TranslatorKey: "passthrough", Accepts: []configsync.BindingAccept{{Protocol: "anthropic", Capabilities: []string{"chat"}, RequestContract: "anthropic_messages"}}, CapabilityProfiles: []string{"openai.chat_completions.base"}}
	case "openai_to_anthropic":
		return configsync.ProtocolBinding{Name: "openai-chat-to-anthropic", OutboundProtocol: "anthropic", PathPrefix: "/v1", AuthScheme: "x-api-key", TranslatorKey: "standard_to_anthropic", Accepts: []configsync.BindingAccept{{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}}, CapabilityProfiles: []string{"openai.chat_completions.base"}, UnsupportedParams: []string{"presence_penalty"}}
	case "openai_responses":
		return configsync.ProtocolBinding{Name: "openai-responses", OutboundProtocol: "openai_responses", PathPrefix: "/v1", AuthScheme: "bearer", TranslatorKey: "passthrough", Accepts: []configsync.BindingAccept{
			{Protocol: "responses", Capabilities: []string{"chat"}, RequestContract: "responses"},
			{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "responses"},
		}, CapabilityProfiles: []string{"openai.chat_completions.full"}}
	case "glm":
		return configsync.ProtocolBinding{Name: "glm-chat", OutboundProtocol: "glm", PathPrefix: "/api/paas/v4", AuthScheme: "bearer", TranslatorKey: "passthrough", Accepts: []configsync.BindingAccept{{Protocol: "glm", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}, {Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}}, CapabilityProfiles: []string{"openai.chat_completions.full"}}
	case "glm_coding":
		return configsync.ProtocolBinding{Name: "glm-coding-chat", OutboundProtocol: "glm_coding", PathPrefix: "/api/coding/paas/v4", AuthScheme: "bearer", TranslatorKey: "passthrough", Accepts: []configsync.BindingAccept{{Protocol: "glm_coding", Capabilities: []string{"chat"}, RequestContract: "chat_completions"}}, CapabilityProfiles: []string{"openai.chat_completions.base"}}
	default:
		return configsync.ProtocolBinding{Name: name + "-chat", OutboundProtocol: "openai", PathPrefix: "/v1", AuthScheme: "bearer", TranslatorKey: "passthrough", Accepts: []configsync.BindingAccept{
			{Protocol: "openai", Capabilities: []string{"chat"}, RequestContract: "chat_completions"},
		}, CapabilityProfiles: []string{"openai.chat_completions.full"}}
	}
}
