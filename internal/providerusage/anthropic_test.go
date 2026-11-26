package providerusage

import (
	"fmt"
	"math"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestDecodeAnthropicUsage_PreservesExplicitZeroPresence(t *testing.T) {
	snapshot := DecodeAnthropicUsage([]byte(`{
		"input_tokens":250,
		"output_tokens":165,
		"cache_read_input_tokens":140352,
		"cache_creation_input_tokens":0
	}`), model.UsageEvidenceSourceProviderResponse)

	if snapshot == nil || !snapshot.ProviderUsageComplete {
		t.Fatalf("snapshot=%+v, want complete", snapshot)
	}
	wantDimensions := []string{
		"input_tokens",
		"output_tokens",
		"cache_read_input_tokens",
		"cache_creation_input_tokens",
	}
	if got := snapshot.DimensionsPresent(); !equalStrings(got, wantDimensions) {
		t.Fatalf("dimensions=%v, want %v", got, wantDimensions)
	}
	if snapshot.PromptTokens != 140602 || snapshot.TotalTokens != 140767 {
		t.Fatalf("prompt/total=%d/%d, want 140602/140767", snapshot.PromptTokens, snapshot.TotalTokens)
	}
	if got := snapshot.Hash(); len(got) != len("sha256:")+64 || got[:7] != "sha256:" {
		t.Fatalf("hash=%q, want sha256:<64 hex>", got)
	}
}

func TestDecodeAnthropicUsage_MissingInputIsPartialNotExplicitZero(t *testing.T) {
	snapshot := DecodeAnthropicUsage([]byte(`{
		"output_tokens":10,
		"cache_read_input_tokens":0,
		"cache_creation_input_tokens":0
	}`), model.UsageEvidenceSourceProviderResponse)

	if snapshot == nil || snapshot.ProviderUsageComplete || snapshot.InvalidReason != "" {
		t.Fatalf("snapshot=%+v, want valid partial evidence", snapshot)
	}
	if snapshot.InputTokensReported {
		t.Fatal("missing input_tokens must not be reported present")
	}
	if got := snapshot.DimensionsPresent(); equalStrings(got, []string{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"}) {
		t.Fatalf("missing input was invented in dimensions: %v", got)
	}
}

func TestDecodeAnthropicResponse_MissingUsageHasNoProviderSnapshot(t *testing.T) {
	if snapshot := DecodeAnthropicResponse([]byte(`{"id":"msg-no-usage"}`), model.UsageEvidenceSourceProviderResponse); snapshot != nil {
		t.Fatalf("snapshot=%+v, omitted usage must remain missing rather than invalid", snapshot)
	}
}

func TestDecodeAnthropicUsage_RejectsInvalidNumbersAndArithmetic(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"negative", `{"input_tokens":-1,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`},
		{"fraction", `{"input_tokens":1.5,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`},
		{"integer_overflow", `{"input_tokens":9223372036854775808,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`},
		{"json_safe_integer_overflow", `{"input_tokens":9007199254740992,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`},
		{"sum_overflow", `{"input_tokens":` + maxIntJSON() + `,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`},
		{"derived_json_safe_overflow", `{"input_tokens":9007199254740991,"output_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`},
		{"total_mismatch", `{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":3,"cache_creation_input_tokens":4,"total_tokens":99}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := DecodeAnthropicUsage([]byte(tt.body), model.UsageEvidenceSourceProviderResponse)
			if snapshot == nil || snapshot.InvalidReason == "" || snapshot.ProviderUsageComplete {
				t.Fatalf("snapshot=%+v, want invalid incomplete", snapshot)
			}
		})
	}
}

func TestProviderUsageHash_IsDeterministicAndDistinguishesOmittedFromZero(t *testing.T) {
	explicitZero := DecodeAnthropicUsage([]byte(`{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`), model.UsageEvidenceSourceProviderResponse)
	reordered := DecodeAnthropicUsage([]byte(`{"cache_creation_input_tokens":0,"output_tokens":2,"input_tokens":1,"cache_read_input_tokens":0}`), model.UsageEvidenceSourceProviderResponse)
	omitted := DecodeAnthropicUsage([]byte(`{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":0}`), model.UsageEvidenceSourceProviderResponse)

	firstHash := explicitZero.Hash()
	secondHash := explicitZero.Hash()
	reorderedHash := reordered.Hash()
	if firstHash != secondHash || firstHash != reorderedHash {
		t.Fatalf("hash must be deterministic and independent of JSON key order: %q %q", firstHash, reorderedHash)
	}
	if explicitZero.Hash() == omitted.Hash() {
		t.Fatalf("omitted cache creation collided with explicit zero: %q", explicitZero.Hash())
	}
}

func TestProviderUsageHash_CoversKnownPricedExtras(t *testing.T) {
	base := `{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"server_tool_use":{"web_search_requests":%d}}`
	one := DecodeAnthropicUsage([]byte(fmt.Sprintf(base, 1)), model.UsageEvidenceSourceProviderResponse)
	two := DecodeAnthropicUsage([]byte(fmt.Sprintf(base, 2)), model.UsageEvidenceSourceProviderResponse)
	if one.Hash() == two.Hash() {
		t.Fatalf("priced web_search_requests projection is outside evidence hash: %q", one.Hash())
	}
}

func maxIntJSON() string {
	if math.MaxInt == math.MaxInt64 {
		return "9223372036854775807"
	}
	return "2147483647"
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
