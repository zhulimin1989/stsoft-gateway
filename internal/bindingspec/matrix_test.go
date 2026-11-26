package bindingspec

import "testing"

type matrixKey struct {
	from, to, capability, contract string
}

// TestTranslationMatrixSelfConsistent asserts every matrix entry references
// only values that exist in the PR0a controlled enums, and that the routing
// key (from,to,capability,contract) is unique (the matrix must be a function,
// not ambiguous).
func TestTranslationMatrixSelfConsistent(t *testing.T) {
	seen := map[matrixKey]string{}
	for i, e := range DefaultTranslationMatrix() {
		if !IsInboundProtocol(e.From) {
			t.Errorf("entry[%d] From=%q not a registered inbound protocol", i, e.From)
		}
		if !IsOutboundProtocol(e.To) {
			t.Errorf("entry[%d] To=%q not a registered outbound protocol", i, e.To)
		}
		if !IsCapability(e.Capability) {
			t.Errorf("entry[%d] Capability=%q not a registered capability", i, e.Capability)
		}
		if !IsRequestContract(e.Contract) {
			t.Errorf("entry[%d] Contract=%q not a registered request contract", i, e.Contract)
		}
		if !IsTranslator(e.Translator) {
			t.Errorf("entry[%d] Translator=%q not a registered translator", i, e.Translator)
		}
		if !IsBridge(e.Bridge) {
			t.Errorf("entry[%d] Bridge=%q not a registered bridge", i, e.Bridge)
		}
		k := matrixKey{e.From, e.To, e.Capability, e.Contract}
		if prev, dup := seen[k]; dup {
			t.Errorf("entry[%d] duplicate routing key %+v (already maps to %q)", i, k, prev)
		}
		seen[k] = e.Translator
	}
}

// TestDefaultTranslationMatrix_GoldenSet locks the EXACT set of first-stage
// cross-protocol entries. TestTranslationMatrixSelfConsistent only checks each
// entry is well-formed and keys are unique — it would still pass if someone
// silently deleted or added an entry. This golden pins the membership so any
// add/remove is a conscious, reviewed change (§23.0 scope gate).
func TestDefaultTranslationMatrix_GoldenSet(t *testing.T) {
	want := map[matrixKey]string{
		{InboundAnthropic, OutboundOpenAI, CapabilityChat, ContractAnthropicMessages}: TranslatorStandardToOpenAI,
		{InboundResponses, OutboundOpenAI, CapabilityChat, ContractResponses}:         TranslatorResponsesToChat,
	}
	got := map[matrixKey]string{}
	for _, e := range DefaultTranslationMatrix() {
		got[matrixKey{e.From, e.To, e.Capability, e.Contract}] = e.Translator
	}
	if len(got) != len(want) {
		t.Fatalf("matrix size drifted: got %d entries, want %d", len(got), len(want))
	}
	for k, w := range want {
		if g, ok := got[k]; !ok || g != w {
			t.Errorf("matrix entry %+v: got %q (present=%v), want %q", k, g, ok, w)
		}
	}
}

func TestMatrix_OnlyWhitelistedBridges(t *testing.T) {
	want := map[string]struct{}{
		BridgeAnthropicToOpenAIChat: {},
		BridgeResponsesToChat:       {},
	}
	got := map[string]struct{}{}
	for _, entry := range DefaultTranslationMatrix() {
		got[entry.Bridge] = struct{}{}
		if _, ok := want[entry.Bridge]; !ok {
			t.Fatalf("unlisted bridge in matrix: %+v", entry)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("matrix bridge set size=%d, want %d: got=%v", len(got), len(want), got)
	}
}

func TestLookupTranslator(t *testing.T) {
	// Explicit bridge whitelist hits.
	if got, ok := LookupTranslator(InboundAnthropic, OutboundOpenAI, CapabilityChat, ContractAnthropicMessages); !ok || got != TranslatorStandardToOpenAI {
		t.Errorf("anthropic->openai bridge: got %q ok=%v, want %q true", got, ok, TranslatorStandardToOpenAI)
	}
	if got, ok := LookupTranslator(InboundResponses, OutboundOpenAI, CapabilityChat, ContractResponses); !ok || got != TranslatorResponsesToChat {
		t.Errorf("responses->chat bridge: got %q ok=%v, want %q true", got, ok, TranslatorResponsesToChat)
	}

	// Unlisted cross-protocol combinations must fail closed.
	cases := []struct {
		from, to, capability, contract string
	}{
		{InboundOpenAI, OutboundAnthropic, CapabilityChat, ContractChatCompletions},
		{InboundOpenAI, OutboundGemini, CapabilityChat, ContractChatCompletions},
		{InboundGemini, OutboundOpenAI, CapabilityChat, ContractGeminiGenerate},
		{InboundResponses, OutboundAnthropic, CapabilityChat, ContractResponses},
		{InboundResponses, OutboundGemini, CapabilityChat, ContractResponses},
		{InboundGLM, OutboundOpenAI, CapabilityChat, ContractChatCompletions},
	}
	for _, tc := range cases {
		if got, ok := LookupTranslator(tc.from, tc.to, tc.capability, tc.contract); ok {
			t.Errorf("%s->%s contract=%s should be absent from explicit bridge whitelist, got %q", tc.from, tc.to, tc.contract, got)
		}
	}
}
