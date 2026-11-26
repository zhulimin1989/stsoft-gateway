package ingress

import (
	"sort"
	"testing"

	"github.com/tokenplatform/gateway/internal/providerprofile"
)

// TestDecoderRegistry_EndpointApiTypeMapping pins the canonical
// endpoint→api_type table. Every inbound endpoint registered in
// DefaultDecoderRegistry must declare a non-empty EndpointApiType that
// resolves to a real api_type in providerprofile. Without this, a typo
// or new decoder forgetting to set EndpointApiType silently lands traffic
// on ApiTypes[0] fallback in planner.resolveBinding — the exact bug
// class the prefix-matching → set-membership refactor was meant to kill.
func TestDecoderRegistry_EndpointApiTypeMapping(t *testing.T) {
	want := map[string]string{
		"POST /v1/chat/completions":                 "openai",
		"POST /v1/responses":                        "openai_responses",
		"POST /v1/messages":                         "anthropic",
		"POST /v1/messages/count_tokens":            "anthropic",
		"POST /v1beta/models/":                      "gemini",
		"POST /v1/embeddings":                       "openai",
		"POST /v1/rerank":                           "openai",
		"POST /v1/images/generations":               "openai",
		"POST /api/v3/contents/generations/tasks":   "ark",
		"POST /api/paas/v4/chat/completions":        "glm",
		"POST /api/coding/paas/v4/chat/completions": "glm_coding",
		"POST /api/paas/v4/embeddings":              "glm",
	}

	r := DefaultDecoderRegistry()
	got := make(map[string]string)
	r.Each(func(d InboundDecoder) {
		got[d.Pattern()] = d.EndpointApiType()
	})

	if len(got) != len(want) {
		gotPats := make([]string, 0, len(got))
		for p := range got {
			gotPats = append(gotPats, p)
		}
		sort.Strings(gotPats)
		t.Fatalf("decoder count mismatch: got %d (%v), want %d", len(got), gotPats, len(want))
	}
	for pattern, wantApiType := range want {
		if got[pattern] != wantApiType {
			t.Errorf("pattern %q: EndpointApiType got %q, want %q", pattern, got[pattern], wantApiType)
		}
	}
}

// TestDecoderRegistry_EndpointApiTypes_AllRegisteredInProviderprofile
// guards against a decoder declaring an api_type the providerprofile
// registry doesn't know — planner.resolveBinding would happily set
// plan.ResolvedApiType to a name no downstream adapter recognizes.
func TestDecoderRegistry_EndpointApiTypes_AllRegisteredInProviderprofile(t *testing.T) {
	r := DefaultDecoderRegistry()
	r.Each(func(d InboundDecoder) {
		apiType := d.EndpointApiType()
		if apiType == "" {
			t.Errorf("decoder %q has empty EndpointApiType — every endpoint must map to an api_type",
				d.Pattern())
			return
		}
		if _, ok := providerprofile.ResolveAPITypeSpec(apiType); !ok {
			t.Errorf("decoder %q declares EndpointApiType=%q but providerprofile has no builder for it",
				d.Pattern(), apiType)
		}
	})
}
