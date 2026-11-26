package providerusage

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestApplyVendorCacheUsageAliases_DeepSeekPromptCacheHit(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.ProviderID = "deepseek"
	rc.SetTokenExtra("prompt_cache_hit_tokens", 70)
	ApplyVendorCacheUsageAliases(rc, nil)
	if got := rc.TokenExtra("cached_tokens"); got != 70 {
		t.Fatalf("cached_tokens=%d, want 70", got)
	}
}

func TestApplyVendorCacheUsageAliases_MoonshotChoiceUsage(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.ProviderID = "moonshot"
	body := []byte(`{"choices":[{"usage":{"cached_tokens":111}}],"usage":{"prompt_tokens":200,"completion_tokens":10,"total_tokens":210}}`)
	ApplyVendorCacheUsageAliases(rc, body)
	if got := rc.TokenExtra("cached_tokens"); got != 111 {
		t.Fatalf("cached_tokens=%d, want 111", got)
	}
}

func TestApplyVendorCacheUsageAliases_IdempotentWhenCachedPresent(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.ProviderID = "kimi"
	rc.SetTokenExtra("cached_tokens", 40)
	rc.SetTokenExtra("prompt_cache_hit_tokens", 99)
	ApplyVendorCacheUsageAliases(rc, nil)
	if got := rc.TokenExtra("cached_tokens"); got != 40 {
		t.Fatalf("cached_tokens=%d, want 40 (unchanged)", got)
	}
}
