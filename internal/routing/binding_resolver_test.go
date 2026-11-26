package routing

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
)

func validProtocolBinding() ProtocolBinding {
	return ProtocolBinding{
		Name:             "openai-chat-to-glm",
		Priority:         100,
		OutboundProtocol: "glm",
		PathPrefix:       "/api/paas/v4",
		AuthScheme:       "bearer",
		TranslatorKey:    "standard_to_openai",
		CompatAPIType:    "glm",
		Accepts: []BindingAccept{{
			Protocol:        "openai",
			Capabilities:    []string{"chat"},
			RequestContract: "chat_completions",
		}},
	}
}

func TestBuildBindingIndex_ValidatesAndIndexesByName(t *testing.T) {
	binding := validProtocolBinding()
	idx, err := BuildBindingIndex([]ProtocolBinding{binding})
	if err != nil {
		t.Fatalf("BuildBindingIndex: %v", err)
	}
	if len(idx.All) != 1 {
		t.Fatalf("All size=%d, want 1", len(idx.All))
	}
	got, ok := idx.ByName["openai-chat-to-glm"]
	if !ok {
		t.Fatalf("binding missing from ByName: %#v", idx.ByName)
	}
	if got.OutboundProtocol != "glm" || got.CompatAPIType != "glm" {
		t.Fatalf("indexed binding drifted: %+v", got)
	}
}

func TestBuildBindingIndex_RejectsDuplicateName(t *testing.T) {
	binding := validProtocolBinding()
	_, err := BuildBindingIndex([]ProtocolBinding{binding, binding})
	if err == nil {
		t.Fatal("expected duplicate name error")
	}
}

func TestBuildBindingIndex_RejectsInvalidShape(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ProtocolBinding)
	}{
		{"empty name", func(b *ProtocolBinding) { b.Name = "" }},
		{"empty accepts", func(b *ProtocolBinding) { b.Accepts = nil }},
		{"unknown inbound", func(b *ProtocolBinding) { b.Accepts[0].Protocol = "typo" }},
		{"empty capabilities", func(b *ProtocolBinding) { b.Accepts[0].Capabilities = nil }},
		{"unknown capability", func(b *ProtocolBinding) { b.Accepts[0].Capabilities = []string{"embed"} }},
		{"unknown contract", func(b *ProtocolBinding) { b.Accepts[0].RequestContract = "chat" }},
		{"unknown outbound", func(b *ProtocolBinding) { b.OutboundProtocol = "zhipu" }},
		{"unknown auth", func(b *ProtocolBinding) { b.AuthScheme = "api-key" }},
		{"unknown translator", func(b *ProtocolBinding) { b.TranslatorKey = "magic" }},
		{"unknown compat api type", func(b *ProtocolBinding) { b.CompatAPIType = "glm_typo" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binding := validProtocolBinding()
			tc.mutate(&binding)
			if _, err := BuildBindingIndex([]ProtocolBinding{binding}); err == nil {
				t.Fatalf("expected validation error")
			}
		})
	}
}

func TestBindingIndexResolve_NoBinding(t *testing.T) {
	idx, err := BuildBindingIndex([]ProtocolBinding{validProtocolBinding()})
	if err != nil {
		t.Fatalf("BuildBindingIndex: %v", err)
	}
	_, err = idx.Resolve(BindingResolveInput{InboundProtocol: "anthropic", Capability: "chat", RequestContract: "anthropic_messages", LogicalModel: "glm-4"})
	if err == nil || err.Error() != "binding_not_available" {
		t.Fatalf("expected binding_not_available, got %v", err)
	}
}

func TestBindingIndexResolve_SingleMatch(t *testing.T) {
	idx, err := BuildBindingIndex([]ProtocolBinding{validProtocolBinding()})
	if err != nil {
		t.Fatalf("BuildBindingIndex: %v", err)
	}
	got, err := idx.Resolve(BindingResolveInput{InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", LogicalModel: "glm-4"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.Binding.Name != "openai-chat-to-glm" || got.ExplicitDefault {
		t.Fatalf("unexpected result: %+v", got)
	}
}

func TestBindingIndexResolve_PriorityWins(t *testing.T) {
	low := validProtocolBinding()
	low.Name = "low"
	low.Priority = 10
	high := validProtocolBinding()
	high.Name = "high"
	high.Priority = 20
	idx, err := BuildBindingIndex([]ProtocolBinding{low, high})
	if err != nil {
		t.Fatalf("BuildBindingIndex: %v", err)
	}
	got, err := idx.Resolve(BindingResolveInput{InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", LogicalModel: "glm-4"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.Binding.Name != "high" || !got.MultipleMatched {
		t.Fatalf("priority winner mismatch: %+v", got)
	}
}

func TestBindingIndexResolve_ModelSpecificWinsAtSamePriority(t *testing.T) {
	wildcard := validProtocolBinding()
	wildcard.Name = "wildcard"
	modelSpecific := validProtocolBinding()
	modelSpecific.Name = "model-specific"
	modelSpecific.Accepts[0].Models = []string{"glm-4"}
	idx, err := BuildBindingIndex([]ProtocolBinding{wildcard, modelSpecific})
	if err != nil {
		t.Fatalf("BuildBindingIndex: %v", err)
	}
	got, err := idx.Resolve(BindingResolveInput{InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", LogicalModel: "glm-4"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.Binding.Name != "model-specific" {
		t.Fatalf("model-specific should win, got %+v", got)
	}
}

func TestBindingIndexResolve_PolicyDenyAndAllow(t *testing.T) {
	glm := validProtocolBinding()
	glm.Name = "glm"
	openai := validProtocolBinding()
	openai.Name = "openai"
	openai.Priority = 90
	openai.OutboundProtocol = "openai"
	openai.CompatAPIType = "openai"
	idx, err := BuildBindingIndex([]ProtocolBinding{glm, openai})
	if err != nil {
		t.Fatalf("BuildBindingIndex: %v", err)
	}
	got, err := idx.Resolve(BindingResolveInput{
		InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", LogicalModel: "glm-4",
		Policy: &BindingPolicy{DeniedOutboundProtocols: map[string]bool{"glm": true}},
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.Binding.Name != "openai" || got.RejectReasons["glm"] != "protocol_denied" {
		t.Fatalf("policy deny not applied: %+v", got)
	}
	_, err = idx.Resolve(BindingResolveInput{
		InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", LogicalModel: "glm-4",
		Policy: &BindingPolicy{AllowedOutboundProtocols: map[string]bool{"anthropic": true}},
	})
	if err == nil {
		t.Fatal("expected binding_not_available when allow-list excludes all candidates")
	}
}

func TestBindingIndexResolve_PolicyPreferenceWinsBelowPriority(t *testing.T) {
	preferred := validProtocolBinding()
	preferred.Name = "preferred"
	other := validProtocolBinding()
	other.Name = "other"
	idx, err := BuildBindingIndex([]ProtocolBinding{other, preferred})
	if err != nil {
		t.Fatalf("BuildBindingIndex: %v", err)
	}
	got, err := idx.Resolve(BindingResolveInput{
		InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", LogicalModel: "glm-4",
		Policy: &BindingPolicy{PreferredBindings: map[string]int{"preferred": 10}},
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.Binding.Name != "preferred" || got.PolicyPreference != 10 {
		t.Fatalf("policy preference not applied: %+v", got)
	}
}

func TestBindingIndexResolve_DefaultBindingDoesNotBypassAccepts(t *testing.T) {
	binding := validProtocolBinding()
	idx, err := BuildBindingIndex([]ProtocolBinding{binding})
	if err != nil {
		t.Fatalf("BuildBindingIndex: %v", err)
	}
	got, err := idx.Resolve(BindingResolveInput{InboundProtocol: "anthropic", Capability: "chat", RequestContract: "anthropic_messages", LogicalModel: "glm-4", DefaultBinding: binding.Name})
	if err == nil || err.Error() != "binding_not_available" {
		t.Fatalf("expected binding_not_available, got result=%+v err=%v", got, err)
	}
	if got.Binding.Name != "" || got.ExplicitDefault {
		t.Fatalf("default binding must not be selected without explicit accepts: %+v", got)
	}
	if got.RejectReasons[binding.Name] != "binding_not_matched" {
		t.Fatalf("expected direct reject reason to be preserved, got %#v", got.RejectReasons)
	}
}

func TestBindingIndexResolve_AmbiguousSameRank(t *testing.T) {
	a := validProtocolBinding()
	a.Name = "a"
	b := validProtocolBinding()
	b.Name = "b"
	idx, err := BuildBindingIndex([]ProtocolBinding{a, b})
	if err != nil {
		t.Fatalf("BuildBindingIndex: %v", err)
	}
	_, err = idx.Resolve(BindingResolveInput{InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", LogicalModel: "glm-4"})
	if err == nil || err.Error() != "ambiguous_binding" {
		t.Fatalf("expected ambiguous_binding, got %v", err)
	}
}

// F2: a binding whose outbound_protocol cannot express the requested
// (capability, request_contract) must be rejected PER-BINDING with
// capability_not_supported — not silently selected and then exploded into a
// whole-provider failure downstream. Mirrors design §7.2 / §15.4.
func countTokensBinding(name, outbound, auth string) ProtocolBinding {
	return ProtocolBinding{
		Name:             name,
		Priority:         100,
		OutboundProtocol: outbound,
		AuthScheme:       auth,
		TranslatorKey:    "passthrough",
		Accepts: []BindingAccept{{
			Protocol:        "anthropic",
			Capabilities:    []string{"count_tokens"},
			RequestContract: "anthropic_count_tokens",
		}},
	}
}

func TestBindingIndexResolve_CapabilityNotSupportedByOutbound(t *testing.T) {
	// glm has no count_tokens path template → the single matching binding is
	// rejected and the provider has no usable binding.
	glm := countTokensBinding("glm-count", "glm", "bearer")
	idx, err := BuildBindingIndex([]ProtocolBinding{glm})
	if err != nil {
		t.Fatalf("BuildBindingIndex: %v", err)
	}
	input := BindingResolveInput{InboundProtocol: "anthropic", Capability: "count_tokens", RequestContract: "anthropic_count_tokens", LogicalModel: "claude-3-5-sonnet"}
	resolved, err := idx.Resolve(input)
	if err == nil || err.Error() != "binding_not_available" {
		t.Fatalf("expected binding_not_available, got %v", err)
	}
	if resolved.RejectReasons["glm-count"] != "capability_not_supported" {
		t.Fatalf("expected capability_not_supported reject reason, got %#v", resolved.RejectReasons)
	}
}

func TestBindingIndexResolve_CapabilityNotSupportedFallsToSiblingBinding(t *testing.T) {
	// Higher-priority glm binding accepts count_tokens but its outbound can't
	// express it; a lower-priority anthropic binding can. The resolver must
	// reject glm per-binding and select anthropic — not reject the whole
	// provider, and not pick the unusable glm binding.
	glm := countTokensBinding("glm-count", "glm", "bearer")
	glm.Priority = 200
	anth := countTokensBinding("anthropic-count", "anthropic", "x-api-key")
	anth.Priority = 100
	idx, err := BuildBindingIndex([]ProtocolBinding{glm, anth})
	if err != nil {
		t.Fatalf("BuildBindingIndex: %v", err)
	}
	input := BindingResolveInput{InboundProtocol: "anthropic", Capability: "count_tokens", RequestContract: "anthropic_count_tokens", LogicalModel: "claude-3-5-sonnet"}
	resolved, err := idx.Resolve(input)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.Binding.Name != "anthropic-count" {
		t.Fatalf("expected fallthrough to anthropic-count, got %+v", resolved)
	}
	if resolved.RejectReasons["glm-count"] != "capability_not_supported" {
		t.Fatalf("expected glm-count rejected capability_not_supported, got %#v", resolved.RejectReasons)
	}
}

func TestBindingIndexResolveCandidates_ReturnsSortedCandidatesAndRejectReasons(t *testing.T) {
	low := validProtocolBinding()
	low.Name = "low"
	low.Priority = 1
	high := validProtocolBinding()
	high.Name = "high"
	high.Priority = 2
	miss := validProtocolBinding()
	miss.Name = "miss"
	miss.Accepts[0].Models = []string{"other-model"}
	idx, err := BuildBindingIndex([]ProtocolBinding{low, miss, high})
	if err != nil {
		t.Fatalf("BuildBindingIndex: %v", err)
	}
	candidates, rejects := idx.ResolveCandidates(BindingResolveInput{InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", LogicalModel: "glm-4"})
	if len(candidates) != 2 || candidates[0].Name != "high" || candidates[1].Name != "low" {
		t.Fatalf("unexpected sorted candidates: %+v", candidates)
	}
	if rejects["miss"] != "binding_not_matched" {
		t.Fatalf("missing reject reason: %#v", rejects)
	}
}

func bridgeResolverBinding(name, inbound, contract, outbound, translator, bridge string) ProtocolBinding {
	return ProtocolBinding{
		Name:             name,
		Priority:         100,
		OutboundProtocol: outbound,
		AuthScheme:       bindingspec.AuthBearer,
		TranslatorKey:    translator,
		Bridge:           bridge,
		Accepts: []BindingAccept{{
			Protocol:        inbound,
			Capabilities:    []string{bindingspec.CapabilityChat},
			RequestContract: contract,
		}},
	}
}

func resolveBridgeBinding(t *testing.T, b ProtocolBinding, input BindingResolveInput) (ResolvedBinding, error) {
	t.Helper()
	idx, err := BuildBindingIndex([]ProtocolBinding{b})
	if err != nil {
		t.Fatalf("BuildBindingIndex: %v", err)
	}
	return idx.Resolve(input)
}

func TestBindingResolver_CrossProtocolWithoutBridgeRejected(t *testing.T) {
	b := bridgeResolverBinding("anthropic-openai", bindingspec.InboundAnthropic, bindingspec.ContractAnthropicMessages, bindingspec.OutboundOpenAI, bindingspec.TranslatorStandardToOpenAI, "")
	resolved, err := resolveBridgeBinding(t, b, BindingResolveInput{
		InboundProtocol: bindingspec.InboundAnthropic,
		Capability:      bindingspec.CapabilityChat,
		RequestContract: bindingspec.ContractAnthropicMessages,
		LogicalModel:    "claude-3-5-sonnet",
	})
	if err == nil || err.Error() != "binding_not_available" {
		t.Fatalf("expected binding_not_available, got resolved=%+v err=%v", resolved, err)
	}
	if got := resolved.RejectReasons[b.Name]; got != "cross_protocol_bridge_required" {
		t.Fatalf("reject reason=%q, want cross_protocol_bridge_required; all=%#v", got, resolved.RejectReasons)
	}
}

func TestBindingResolver_WhitelistedAnthropicToOpenAIBridgeResolves(t *testing.T) {
	b := bridgeResolverBinding("anthropic-openai", bindingspec.InboundAnthropic, bindingspec.ContractAnthropicMessages, bindingspec.OutboundOpenAI, bindingspec.TranslatorStandardToOpenAI, bindingspec.BridgeAnthropicToOpenAIChat)
	resolved, err := resolveBridgeBinding(t, b, BindingResolveInput{
		InboundProtocol: bindingspec.InboundAnthropic,
		Capability:      bindingspec.CapabilityChat,
		RequestContract: bindingspec.ContractAnthropicMessages,
		LogicalModel:    "claude-3-5-sonnet",
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.Binding.Name != b.Name {
		t.Fatalf("selected binding=%q, want %q", resolved.Binding.Name, b.Name)
	}
}

func TestBindingResolver_WhitelistedResponsesToChatBridgeResolves(t *testing.T) {
	b := bridgeResolverBinding("responses-openai-chat", bindingspec.InboundResponses, bindingspec.ContractResponses, bindingspec.OutboundOpenAI, bindingspec.TranslatorResponsesToChat, bindingspec.BridgeResponsesToChat)
	resolved, err := resolveBridgeBinding(t, b, BindingResolveInput{
		InboundProtocol: bindingspec.InboundResponses,
		Capability:      bindingspec.CapabilityChat,
		RequestContract: bindingspec.ContractResponses,
		LogicalModel:    "gpt-5.5",
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.Binding.Name != b.Name {
		t.Fatalf("selected binding=%q, want %q", resolved.Binding.Name, b.Name)
	}
}

func TestBindingResolver_OpenAIToAnthropicRejected(t *testing.T) {
	b := bridgeResolverBinding("openai-anthropic", bindingspec.InboundOpenAI, bindingspec.ContractChatCompletions, bindingspec.OutboundAnthropic, bindingspec.TranslatorStandardToAnthropic, "")
	resolved, err := resolveBridgeBinding(t, b, BindingResolveInput{
		InboundProtocol: bindingspec.InboundOpenAI,
		Capability:      bindingspec.CapabilityChat,
		RequestContract: bindingspec.ContractChatCompletions,
		LogicalModel:    "gpt-4o",
	})
	if err == nil || err.Error() != "binding_not_available" {
		t.Fatalf("expected binding_not_available, got resolved=%+v err=%v", resolved, err)
	}
	if got := resolved.RejectReasons[b.Name]; got != "cross_protocol_bridge_required" {
		t.Fatalf("reject reason=%q, want cross_protocol_bridge_required; all=%#v", got, resolved.RejectReasons)
	}
}

func TestBindingResolver_OpenAIToGeminiRejected(t *testing.T) {
	b := bridgeResolverBinding("openai-gemini", bindingspec.InboundOpenAI, bindingspec.ContractChatCompletions, bindingspec.OutboundGemini, bindingspec.TranslatorStandardToGemini, "")
	resolved, err := resolveBridgeBinding(t, b, BindingResolveInput{
		InboundProtocol: bindingspec.InboundOpenAI,
		Capability:      bindingspec.CapabilityChat,
		RequestContract: bindingspec.ContractChatCompletions,
		LogicalModel:    "gpt-4o",
	})
	if err == nil || err.Error() != "binding_not_available" {
		t.Fatalf("expected binding_not_available, got resolved=%+v err=%v", resolved, err)
	}
	if got := resolved.RejectReasons[b.Name]; got != "cross_protocol_bridge_required" {
		t.Fatalf("reject reason=%q, want cross_protocol_bridge_required; all=%#v", got, resolved.RejectReasons)
	}
}

func TestBindingResolver_GeminiToOpenAIRejected(t *testing.T) {
	b := bridgeResolverBinding("gemini-openai", bindingspec.InboundGemini, bindingspec.ContractGeminiGenerate, bindingspec.OutboundOpenAI, bindingspec.TranslatorStandardToOpenAI, "")
	resolved, err := resolveBridgeBinding(t, b, BindingResolveInput{
		InboundProtocol: bindingspec.InboundGemini,
		Capability:      bindingspec.CapabilityChat,
		RequestContract: bindingspec.ContractGeminiGenerate,
		LogicalModel:    "gemini-2.5-pro",
	})
	if err == nil || err.Error() != "binding_not_available" {
		t.Fatalf("expected binding_not_available, got resolved=%+v err=%v", resolved, err)
	}
	if got := resolved.RejectReasons[b.Name]; got != "cross_protocol_bridge_required" {
		t.Fatalf("reject reason=%q, want cross_protocol_bridge_required; all=%#v", got, resolved.RejectReasons)
	}
}

func TestSameWireOpenAIChatFamilyAllowedWithoutBridge(t *testing.T) {
	for _, outbound := range []string{
		bindingspec.OutboundOpenAI,
		bindingspec.OutboundAzureOpenAI,
		bindingspec.OutboundDoubaoArk,
		bindingspec.OutboundGLM,
		bindingspec.OutboundGLMCoding,
	} {
		t.Run(outbound, func(t *testing.T) {
			b := bridgeResolverBinding("openai-"+outbound, bindingspec.InboundOpenAI, bindingspec.ContractChatCompletions, outbound, bindingspec.TranslatorStandardToOpenAI, "")
			resolved, err := resolveBridgeBinding(t, b, BindingResolveInput{
				InboundProtocol: bindingspec.InboundOpenAI,
				Capability:      bindingspec.CapabilityChat,
				RequestContract: bindingspec.ContractChatCompletions,
				LogicalModel:    "gpt-4o",
			})
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if resolved.Binding.OutboundProtocol != outbound {
				t.Fatalf("OutboundProtocol=%q, want %q", resolved.Binding.OutboundProtocol, outbound)
			}
		})
	}
}
