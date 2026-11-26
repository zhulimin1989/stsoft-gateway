package bindingspec

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// TestCapabilityValuesLockedToRoutingLayer guards against value drift: if the
// routing layer (model.Capability*) ever changes these strings, binding↔route
// capability checks would silently diverge. count_tokens has no routing-layer
// equivalent and is asserted as a literal.
func TestCapabilityValuesLockedToRoutingLayer(t *testing.T) {
	if CapabilityChat != model.CapabilityChat {
		t.Errorf("CapabilityChat=%q drifted from model.CapabilityChat=%q", CapabilityChat, model.CapabilityChat)
	}
	if CapabilityEmbeddings != model.CapabilityEmbeddings {
		t.Errorf("CapabilityEmbeddings=%q drifted from model.CapabilityEmbeddings=%q", CapabilityEmbeddings, model.CapabilityEmbeddings)
	}
	if CapabilityRerank != model.CapabilityRerank {
		t.Errorf("CapabilityRerank=%q drifted from model.CapabilityRerank=%q", CapabilityRerank, model.CapabilityRerank)
	}
	if CapabilityCountTokens != "count_tokens" {
		t.Errorf("CapabilityCountTokens=%q want count_tokens", CapabilityCountTokens)
	}
}

// TestValidators locks the canonical enum membership. The "invalid" lists
// encode the four naming inconsistencies resolved during PR0 review — these
// MUST stay rejected so downstream code/admin can't reintroduce the drift:
//   - "openai_responses" is an outbound api_type, not an inbound protocol.
//   - "embed" / "embedding" are not the coarse capability ("embeddings" is).
//   - "gemini_generate_content" is not a contract ("gemini_generate" is).
//   - "anthropic-x-api-key" / "azure-api-key" are §21.4.1 variants we did NOT
//     pick (§10 naming won).
//   - "standard_chat" / "anthropic_to_standard_chat" are §21.4.1 translator
//     variants we did NOT pick (§9 directional naming won).
func TestValidators(t *testing.T) {
	cases := []struct {
		name  string
		fn    func(string) bool
		valid []string
		bad   []string
	}{
		{
			name:  "inbound_protocol",
			fn:    IsInboundProtocol,
			valid: []string{"openai", "responses", "anthropic", "gemini", "glm", "glm_coding"},
			bad:   []string{"openai_responses", "", "OpenAI", "doubao"},
		},
		{
			name:  "capability",
			fn:    IsCapability,
			valid: []string{"chat", "embeddings", "rerank", "count_tokens"},
			bad:   []string{"embed", "embedding", "", "vision", "stream"},
		},
		{
			name:  "request_contract",
			fn:    IsRequestContract,
			valid: []string{"chat_completions", "responses", "anthropic_messages", "anthropic_count_tokens", "gemini_generate", "embeddings", "rerank"},
			bad:   []string{"gemini_generate_content", "", "chat"},
		},
		{
			name:  "outbound_protocol",
			fn:    IsOutboundProtocol,
			valid: []string{"openai", "openai_responses", "anthropic", "gemini", "glm", "glm_coding", "doubao_ark", "azure_openai", "cohere_v2"},
			bad:   []string{"responses", "", "azure", "doubao"},
		},
		{
			name:  "auth_scheme",
			fn:    IsAuthScheme,
			valid: []string{"bearer", "x-api-key", "azure-key", "google-key", "jwt-or-bearer"},
			bad:   []string{"anthropic-x-api-key", "azure-api-key", "google-api-key", ""},
		},
		{
			name:  "translator",
			fn:    IsTranslator,
			valid: []string{"passthrough", "standard_to_openai", "standard_to_anthropic", "standard_to_gemini", "standard_to_openai_responses", "responses_to_chat_synthesis"},
			bad:   []string{"standard_chat", "anthropic_to_standard_chat", "glm_to_standard_chat", ""},
		},
	}
	for _, c := range cases {
		for _, v := range c.valid {
			if !c.fn(v) {
				t.Errorf("%s: %q should be valid", c.name, v)
			}
		}
		for _, b := range c.bad {
			if c.fn(b) {
				t.Errorf("%s: %q should be rejected", c.name, b)
			}
		}
	}
}

func TestTranslatorEnum_IncludesOpenAIResponsesTranslator(t *testing.T) {
	if TranslatorStandardToOpenAIResponses != "standard_to_openai_responses" {
		t.Fatalf("TranslatorStandardToOpenAIResponses=%q", TranslatorStandardToOpenAIResponses)
	}
	if !IsTranslator(TranslatorStandardToOpenAIResponses) {
		t.Fatalf("IsTranslator(%q)=false, want true", TranslatorStandardToOpenAIResponses)
	}
}

func TestBindingSpec_RegisteredBridgeKinds(t *testing.T) {
	want := []string{BridgeAnthropicToOpenAIChat, BridgeResponsesToChat}
	got := RegisteredBridges()
	if len(got) != len(want) {
		t.Fatalf("RegisteredBridges size=%d, want %d: %v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("RegisteredBridges[%d]=%q, want %q; got=%v", i, got[i], w, got)
		}
		if !IsBridge(w) {
			t.Fatalf("IsBridge(%q)=false, want true", w)
		}
	}
	for _, bad := range []string{"", "openai_to_anthropic_chat", "responses_to_anthropic"} {
		if IsBridge(bad) {
			t.Fatalf("IsBridge(%q)=true, want false", bad)
		}
	}
}
