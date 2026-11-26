package bindingspec

import "testing"

func TestRuntimePathTemplates_NoUnlistedCrossProtocolTemplates(t *testing.T) {
	allowedCrossProtocol := map[runtimeKey]string{
		{outboundProtocol: OutboundOpenAI, capability: CapabilityChat, contract: ContractAnthropicMessages}: BridgeAnthropicToOpenAIChat,
		{outboundProtocol: OutboundOpenAI, capability: CapabilityChat, contract: ContractResponses}:         BridgeResponsesToChat,
	}

	for _, endpoint := range RegisteredRuntimeEndpoints() {
		if endpoint.Capability != CapabilityChat {
			continue
		}
		inbound, ok := inboundProtocolForRequestContract(endpoint.RequestContract)
		if !ok {
			continue
		}
		if SameWireProtocol(inbound, endpoint.OutboundProtocol) {
			continue
		}

		key := runtimeKey{
			outboundProtocol: endpoint.OutboundProtocol,
			capability:       endpoint.Capability,
			contract:         endpoint.RequestContract,
		}
		bridge, ok := allowedCrossProtocol[key]
		if !ok {
			t.Fatalf("unlisted cross-protocol runtime endpoint: outbound=%s capability=%s contract=%s path=%s", endpoint.OutboundProtocol, endpoint.Capability, endpoint.RequestContract, endpoint.PathTemplate)
		}
		if reason := BridgeRejectReason(bridge, inbound, endpoint.OutboundProtocol, endpoint.Capability, endpoint.RequestContract); reason != "" {
			t.Fatalf("allowed runtime endpoint rejected by bridge policy: bridge=%s outbound=%s contract=%s reason=%s", bridge, endpoint.OutboundProtocol, endpoint.RequestContract, reason)
		}
	}
}

// TestImageGenerationEndpoint_OpenAIPassthrough locks the ADR-0013 geology:
// the new image_generation capability + image_generations contract resolve to
// the OpenAI /images/generations endpoint via PathTemplate, and the same-wire
// openai->openai zero-copy passthrough preconditions still hold for it.
func TestImageGenerationEndpoint_OpenAIPassthrough(t *testing.T) {
	gotPath, ok := PathTemplate(OutboundOpenAI, CapabilityImageGeneration, ContractImageGenerations)
	if !ok {
		t.Fatalf("PathTemplate(openai, image_generation, image_generations): no template registered")
	}
	if want := "/images/generations"; gotPath != want {
		t.Fatalf("PathTemplate(openai, image_generation, image_generations) = %q, want %q", gotPath, want)
	}

	// image_generations has no required query string (mirrors embeddings).
	if q, ok := QueryTemplate(OutboundOpenAI, CapabilityImageGeneration, ContractImageGenerations); ok {
		t.Fatalf("QueryTemplate(openai, image_generation, image_generations) = %q, want none", q)
	}

	// The outbound protocol must advertise the capability at the
	// capability level (contract-independent supports check).
	if !OutboundSupportsCapability(OutboundOpenAI, CapabilityImageGeneration) {
		t.Fatalf("OutboundSupportsCapability(openai, image_generation) = false, want true")
	}

	// Zero-copy passthrough preconditions for openai->openai image gen.
	if !SameWireProtocol(InboundOpenAI, OutboundOpenAI) {
		t.Fatalf("SameWireProtocol(openai, openai) = false, want true")
	}
	if !OutboundFastPathEligible(OutboundOpenAI) {
		t.Fatalf("OutboundFastPathEligible(openai) = false, want true")
	}
}

// TestImageGenerationEnums_Registered guards that the new capability and
// contract are members of their respective canonical validity sets, so the
// gateway validator admits them instead of rejecting as unknown enum values.
func TestImageGenerationEnums_Registered(t *testing.T) {
	if !IsCapability(CapabilityImageGeneration) {
		t.Fatalf("IsCapability(%q) = false, want true", CapabilityImageGeneration)
	}
	if !IsRequestContract(ContractImageGenerations) {
		t.Fatalf("IsRequestContract(%q) = false, want true", ContractImageGenerations)
	}
	if CapabilityImageGeneration != "image_generation" {
		t.Fatalf("CapabilityImageGeneration = %q, want %q", CapabilityImageGeneration, "image_generation")
	}
	if ContractImageGenerations != "image_generations" {
		t.Fatalf("ContractImageGenerations = %q, want %q", ContractImageGenerations, "image_generations")
	}
}

func inboundProtocolForRequestContract(contract string) (string, bool) {
	switch contract {
	case ContractChatCompletions:
		return InboundOpenAI, true
	case ContractAnthropicMessages:
		return InboundAnthropic, true
	case ContractGeminiGenerate:
		return InboundGemini, true
	case ContractResponses:
		return InboundResponses, true
	default:
		return "", false
	}
}
