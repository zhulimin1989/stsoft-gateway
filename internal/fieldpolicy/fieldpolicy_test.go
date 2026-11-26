package fieldpolicy

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestPolicyFor_KnownPairs(t *testing.T) {
	cases := []struct {
		provider Provider
		field    Field
		want     Policy
	}{
		// OpenAI
		{ProviderOpenAI, FieldMetadata, Drop},
		{ProviderOpenAI, FieldTags, Drop},
		{ProviderOpenAI, FieldReasoning, Adapt},
		{ProviderOpenAI, FieldResponsesStateful, Downgrade},
		{ProviderOpenAI, FieldGeminiNativeTools, Drop},
		{ProviderOpenAI, FieldSafetySettings, Drop},
		{ProviderOpenAI, FieldTopK, Drop},
		{ProviderOpenAI, FieldThinking, Drop},
		{ProviderOpenAI, FieldThinkingBudget, Drop},
		// Anthropic
		{ProviderAnthropic, FieldTopK, Preserve},
		{ProviderAnthropic, FieldThinking, Preserve},
		{ProviderAnthropic, FieldMetadata, Drop},
		{ProviderAnthropic, FieldGeminiNativeTools, Drop},
		// Gemini
		{ProviderGemini, FieldTopK, Preserve},
		{ProviderGemini, FieldThinkingBudget, Preserve},
		{ProviderGemini, FieldGeminiNativeTools, Preserve},
		{ProviderGemini, FieldSafetySettings, Preserve},
		{ProviderGemini, FieldThinking, Drop},
	}
	for _, c := range cases {
		got := PolicyFor(c.provider, c.field)
		if got != c.want {
			t.Errorf("PolicyFor(%s, %s) = %s, want %s", c.provider, c.field, got, c.want)
		}
	}
}

func TestPolicyFor_UnknownDefaultsToDrop(t *testing.T) {
	// Unknown provider
	if got := PolicyFor("doesnotexist", FieldMetadata); got != Drop {
		t.Errorf("unknown provider should default to Drop, got %s", got)
	}
	// Unknown field
	if got := PolicyFor(ProviderOpenAI, "fake_field"); got != Drop {
		t.Errorf("unknown field should default to Drop, got %s", got)
	}
}

// TestRegistryCoverage confirms every registered Provider × Field pair has
// an explicit policy entry. Catches new fields/providers that are added
// without updating the registry — would otherwise silently fall through
// to the Drop default and ship wrong behavior.
func TestRegistryCoverage(t *testing.T) {
	for _, p := range AllProviders() {
		m, ok := defaultPolicy[p]
		if !ok {
			t.Errorf("provider %s registered in AllProviders but has no policy map", p)
			continue
		}
		for _, f := range AllFields() {
			if _, ok := m[f]; !ok {
				t.Errorf("provider %s missing explicit policy for field %s", p, f)
			}
		}
	}
}

func TestPolicy_String(t *testing.T) {
	cases := []struct {
		p    Policy
		want string
	}{
		{Preserve, "preserve"},
		{Adapt, "adapt"},
		{Drop, "drop"},
		{Reject, "reject"},
		{Downgrade, "downgrade"},
	}
	for _, c := range cases {
		if got := c.p.String(); got != c.want {
			t.Errorf("%d.String() = %s, want %s", c.p, got, c.want)
		}
	}
}

func TestIsFieldSet_ResponsesStateful(t *testing.T) {
	t.Run("truncation counts as stateful", func(t *testing.T) {
		if !IsFieldSet(&model.StandardRequest{Truncation: "auto"}, FieldResponsesStateful) {
			t.Fatal("truncation must mark responses_stateful as present")
		}
	})

	t.Run("empty request stays false", func(t *testing.T) {
		if IsFieldSet(&model.StandardRequest{Model: "gpt-4o"}, FieldResponsesStateful) {
			t.Fatal("stateless request must not mark responses_stateful as present")
		}
	})
}
