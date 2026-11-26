package bindingspec

import "testing"

// TestArkVideoEnums_Registered guards that the ADR-0017 enum values — the ark
// wire protocol (inbound + outbound), the video_generation capability, and the
// ark_video_task_create request contract — are members of their canonical
// validity sets, so the gateway validator admits them instead of rejecting as
// unknown enum values.
func TestArkVideoEnums_Registered(t *testing.T) {
	if !IsInboundProtocol(InboundArk) {
		t.Fatalf("IsInboundProtocol(%q) = false, want true", InboundArk)
	}
	if !IsOutboundProtocol(OutboundArk) {
		t.Fatalf("IsOutboundProtocol(%q) = false, want true", OutboundArk)
	}
	if !IsCapability(CapabilityVideoGeneration) {
		t.Fatalf("IsCapability(%q) = false, want true", CapabilityVideoGeneration)
	}
	if !IsRequestContract(ContractArkVideoTaskCreate) {
		t.Fatalf("IsRequestContract(%q) = false, want true", ContractArkVideoTaskCreate)
	}
	if InboundArk != "ark" {
		t.Fatalf("InboundArk = %q, want %q", InboundArk, "ark")
	}
	if OutboundArk != "ark" {
		t.Fatalf("OutboundArk = %q, want %q", OutboundArk, "ark")
	}
	if CapabilityVideoGeneration != "video_generation" {
		t.Fatalf("CapabilityVideoGeneration = %q, want %q", CapabilityVideoGeneration, "video_generation")
	}
	if ContractArkVideoTaskCreate != "ark_video_task_create" {
		t.Fatalf("ContractArkVideoTaskCreate = %q, want %q", ContractArkVideoTaskCreate, "ark_video_task_create")
	}
}

// TestArkVideoTaskCreateEndpoint_SameWirePassthrough locks the ADR-0017
// geology: (ark, video_generation, ark_video_task_create) resolves to the Ark
// /contents/generations/tasks endpoint via PathTemplate, and the same-wire
// ark->ark zero-copy passthrough preconditions hold (mirrors the ADR-0013
// image_generation precedent).
func TestArkVideoTaskCreateEndpoint_SameWirePassthrough(t *testing.T) {
	gotPath, ok := PathTemplate(OutboundArk, CapabilityVideoGeneration, ContractArkVideoTaskCreate)
	if !ok {
		t.Fatalf("PathTemplate(ark, video_generation, ark_video_task_create): no template registered")
	}
	if want := "/contents/generations/tasks"; gotPath != want {
		t.Fatalf("PathTemplate(ark, video_generation, ark_video_task_create) = %q, want %q", gotPath, want)
	}

	// ark_video_task_create has no required query string (mirrors embeddings
	// and image_generations).
	if q, ok := QueryTemplate(OutboundArk, CapabilityVideoGeneration, ContractArkVideoTaskCreate); ok {
		t.Fatalf("QueryTemplate(ark, video_generation, ark_video_task_create) = %q, want none", q)
	}

	if !OutboundSupportsCapability(OutboundArk, CapabilityVideoGeneration) {
		t.Fatalf("OutboundSupportsCapability(ark, video_generation) = false, want true")
	}

	// Zero-copy passthrough preconditions for ark->ark video generation.
	if !SameWireProtocol(InboundArk, OutboundArk) {
		t.Fatalf("SameWireProtocol(ark, ark) = false, want true")
	}
	if !OutboundFastPathEligible(OutboundArk) {
		t.Fatalf("OutboundFastPathEligible(ark) = false, want true")
	}
}

// TestArkWireProfile_IndependentFamily guards that ark is its own wire family:
// it maps to itself and is NOT conflated with doubao_ark, the legacy
// vendor-named CHAT alias that collapses to the openai wire profile.
func TestArkWireProfile_IndependentFamily(t *testing.T) {
	if got := WireProfileForProtocol("ark"); got != OutboundArk {
		t.Fatalf("WireProfileForProtocol(\"ark\") = %q, want %q", got, OutboundArk)
	}
	if got := WireProfileForProtocol(OutboundDoubaoArk); got != OutboundOpenAI {
		t.Fatalf("WireProfileForProtocol(doubao_ark) = %q, want %q (legacy chat alias must stay openai)", got, OutboundOpenAI)
	}
	if SameWireProtocol(InboundArk, OutboundDoubaoArk) {
		t.Fatalf("SameWireProtocol(ark, doubao_ark) = true, want false (ark is not the doubao_ark chat alias)")
	}
	if SameWireProtocol(InboundOpenAI, OutboundArk) {
		t.Fatalf("SameWireProtocol(openai, ark) = true, want false")
	}
}

// TestArkVideoTaskPath_PathEscape guards that the poll/cancel suffix builder
// escapes task IDs, so a hostile ID cannot inject extra path segments.
func TestArkVideoTaskPath_PathEscape(t *testing.T) {
	if got, want := ArkVideoTaskPath("cgt-20260703-abc"), "/contents/generations/tasks/cgt-20260703-abc"; got != want {
		t.Fatalf("ArkVideoTaskPath(plain) = %q, want %q", got, want)
	}
	if got, want := ArkVideoTaskPath("cgt-x/y"), "/contents/generations/tasks/cgt-x%2Fy"; got != want {
		t.Fatalf("ArkVideoTaskPath(slash) = %q, want %q", got, want)
	}
	if got, want := ArkVideoTaskPath("../../admin"), "/contents/generations/tasks/..%2F..%2Fadmin"; got != want {
		t.Fatalf("ArkVideoTaskPath(traversal) = %q, want %q", got, want)
	}
}
