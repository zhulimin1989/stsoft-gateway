package providerusage

import (
	"fmt"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestDecodeOpenAIUsage_KimiTopLevelCachePreservesPresence(t *testing.T) {
	snapshot := DecodeOpenAIUsage([]byte(`{
		"prompt_tokens":8,
		"completion_tokens":2,
		"total_tokens":10,
		"cached_tokens":8
	}`), "openai", model.UsageEvidenceSourceProviderResponse)

	if snapshot == nil || !snapshot.IsCompleteAndValid() {
		t.Fatalf("snapshot=%+v, want complete", snapshot)
	}
	if snapshot.InputTokens != 8 || snapshot.OutputTokens != 2 || snapshot.TotalTokens != 10 ||
		snapshot.CacheReadInputTokens != 8 {
		t.Fatalf("snapshot values=%+v", snapshot)
	}
	want := []string{"input_tokens", "output_tokens", "cache_read_input_tokens"}
	if got := snapshot.DimensionsPresent(); !equalStrings(got, want) {
		t.Fatalf("dimensions=%v, want %v", got, want)
	}
	if got := snapshot.Hash(); !strings.HasPrefix(got, "sha256:") || len(got) != len("sha256:")+64 {
		t.Fatalf("hash=%q, want sha256:<64 hex>", got)
	}
}

func TestDecodeOpenAIUsage_NestedExplicitZeroCacheIsPresent(t *testing.T) {
	snapshot := DecodeOpenAIUsage([]byte(`{
		"prompt_tokens":0,
		"completion_tokens":0,
		"total_tokens":0,
		"prompt_tokens_details":{"cached_tokens":0}
	}`), "openai", model.UsageEvidenceSourceProviderResponse)

	if snapshot == nil || !snapshot.IsCompleteAndValid() || !snapshot.CacheReadInputTokensReported {
		t.Fatalf("snapshot=%+v, want authoritative explicit zero cache dimension", snapshot)
	}
	want := []string{"input_tokens", "output_tokens", "cache_read_input_tokens"}
	if got := snapshot.DimensionsPresent(); !equalStrings(got, want) {
		t.Fatalf("dimensions=%v, want %v", got, want)
	}
}

func TestDecodeOpenAIUsage_DeepSeekCacheReadPreservesValueAndExplicitZeroPresence(t *testing.T) {
	tests := []struct {
		name  string
		value int
	}{
		{name: "non-zero", value: 40},
		{name: "explicit zero", value: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := DecodeOpenAIUsage([]byte(fmt.Sprintf(`{
				"prompt_tokens":100,
				"completion_tokens":20,
				"total_tokens":120,
				"prompt_cache_hit_tokens":%d
			}`, tt.value)), "openai", model.UsageEvidenceSourceProviderResponse)

			if snapshot == nil || !snapshot.IsCompleteAndValid() ||
				!snapshot.CacheReadInputTokensReported || snapshot.CacheReadInputTokens != tt.value {
				t.Fatalf("snapshot=%+v, want DeepSeek cache-read value=%d present", snapshot, tt.value)
			}
			want := []string{"input_tokens", "output_tokens", "cache_read_input_tokens"}
			if got := snapshot.DimensionsPresent(); !equalStrings(got, want) {
				t.Fatalf("dimensions=%v, want %v", got, want)
			}
		})
	}
}

func TestDecodeOpenAIUsage_AcceptsInputOutputAliasesWithoutInventingCache(t *testing.T) {
	snapshot := DecodeOpenAIUsage([]byte(`{
		"input_tokens":12,
		"output_tokens":3,
		"total_tokens":15
	}`), "glm", model.UsageEvidenceSourceProviderResponse)

	if snapshot == nil || !snapshot.IsCompleteAndValid() || snapshot.InputTokens != 12 ||
		snapshot.OutputTokens != 3 || snapshot.TotalTokens != 15 {
		t.Fatalf("snapshot=%+v, want complete alias projection", snapshot)
	}
	if snapshot.CacheReadInputTokensReported {
		t.Fatalf("omitted cache dimension was invented: %+v", snapshot)
	}
	want := []string{"input_tokens", "output_tokens"}
	if got := snapshot.DimensionsPresent(); !equalStrings(got, want) {
		t.Fatalf("dimensions=%v, want %v", got, want)
	}
}

func TestDecodeOpenAIUsage_MissingCoreFieldIsPartialNotExplicitZero(t *testing.T) {
	snapshot := DecodeOpenAIUsage([]byte(`{
		"completion_tokens":2,
		"total_tokens":2,
		"cached_tokens":0
	}`), "openai", model.UsageEvidenceSourceProviderResponse)

	if snapshot == nil || snapshot.ProviderUsageComplete || snapshot.InvalidReason != "" {
		t.Fatalf("snapshot=%+v, want valid partial evidence", snapshot)
	}
	if snapshot.InputTokensReported {
		t.Fatal("missing prompt/input counter must not be reported present")
	}
}

func TestDecodeOpenAIUsage_RejectsConflictsAndUnsafeValues(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"input_alias_conflict", `{"prompt_tokens":5,"input_tokens":6,"completion_tokens":1,"total_tokens":6}`},
		{"output_alias_conflict", `{"prompt_tokens":5,"completion_tokens":1,"output_tokens":2,"total_tokens":6}`},
		{"cache_alias_conflict", `{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6,"cached_tokens":2,"prompt_tokens_details":{"cached_tokens":3}}`},
		{"deepseek_nested_cache_alias_conflict", `{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6,"prompt_cache_hit_tokens":2,"prompt_tokens_details":{"cached_tokens":3}}`},
		{"deepseek_top_level_cache_alias_conflict", `{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6,"prompt_cache_hit_tokens":2,"cached_tokens":3}`},
		{"negative", `{"prompt_tokens":-1,"completion_tokens":1,"total_tokens":0}`},
		{"unsafe", `{"prompt_tokens":9007199254740992,"completion_tokens":0,"total_tokens":9007199254740992}`},
		{"total_mismatch", `{"prompt_tokens":5,"completion_tokens":1,"total_tokens":7}`},
		{"cache_exceeds_input", `{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6,"cached_tokens":6}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := DecodeOpenAIUsage([]byte(tt.body), "openai", model.UsageEvidenceSourceProviderResponse)
			if snapshot == nil || snapshot.InvalidReason == "" || snapshot.ProviderUsageComplete {
				t.Fatalf("snapshot=%+v, want invalid incomplete evidence", snapshot)
			}
		})
	}
}

func TestDecodeOpenAIUsage_AcceptsAgreeingCacheReadAliases(t *testing.T) {
	snapshot := DecodeOpenAIUsage([]byte(`{
		"prompt_tokens":5,
		"completion_tokens":1,
		"total_tokens":6,
		"cached_tokens":2,
		"prompt_cache_hit_tokens":2,
		"prompt_tokens_details":{"cached_tokens":2}
	}`), "openai", model.UsageEvidenceSourceProviderResponse)

	if snapshot == nil || !snapshot.IsCompleteAndValid() ||
		!snapshot.CacheReadInputTokensReported || snapshot.CacheReadInputTokens != 2 {
		t.Fatalf("snapshot=%+v, want one authoritative cache-read fact", snapshot)
	}
}

func TestDecodeOpenAIUsage_HashIsOrderIndependentAndPresenceSensitive(t *testing.T) {
	withZero := DecodeOpenAIUsage([]byte(`{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3,"cached_tokens":0}`), "openai", model.UsageEvidenceSourceProviderResponse)
	reordered := DecodeOpenAIUsage([]byte(`{"cached_tokens":0,"total_tokens":3,"completion_tokens":2,"prompt_tokens":1}`), "openai", model.UsageEvidenceSourceProviderResponse)
	omitted := DecodeOpenAIUsage([]byte(`{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}`), "openai", model.UsageEvidenceSourceProviderResponse)

	if withZero.Hash() != reordered.Hash() {
		t.Fatalf("hash depends on JSON key order: %q vs %q", withZero.Hash(), reordered.Hash())
	}
	if withZero.Hash() == omitted.Hash() {
		t.Fatalf("explicit zero cache collided with omitted cache: %q", withZero.Hash())
	}
}
