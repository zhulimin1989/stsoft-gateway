package providerusage

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

// ApplyVendorCacheUsageAliases ports new-api relay/channel/openai/usage.go
// applyUsagePostProcessing: several domestic / compatible providers publish
// cache-hit counters outside the OpenAI prompt_tokens_details.cached_tokens
// slot. Without this remap Billing never sees cache and charges full prompt.
//
// Idempotent: only fills cached_tokens when it is still zero.
func ApplyVendorCacheUsageAliases(rc *model.RequestContext, body []byte) {
	if rc == nil || rc.TokenExtra("cached_tokens") > 0 {
		return
	}
	provider := strings.ToLower(strings.TrimSpace(rc.ProviderID))
	if provider == "" {
		provider = strings.ToLower(strings.TrimSpace(rc.DedicatedProviderID))
	}

	// DeepSeek / generic: prompt_cache_hit_tokens already extracted as its own
	// extra — promote to cached_tokens for Billing's firstPositiveInt list.
	if hit := rc.TokenExtra("prompt_cache_hit_tokens"); hit > 0 {
		rc.SetTokenExtra("cached_tokens", hit)
		return
	}

	switch {
	case strings.Contains(provider, "moonshot") || strings.Contains(provider, "kimi"):
		if n, ok := extractMoonshotChoiceCachedTokens(body); ok && n > 0 {
			rc.SetTokenExtra("cached_tokens", int64(n))
		}
	case strings.Contains(provider, "zhipu") || strings.Contains(provider, "glm"):
		if n, ok := extractCachedTokensFromUsageBody(body); ok && n > 0 {
			rc.SetTokenExtra("cached_tokens", int64(n))
		}
	case strings.Contains(provider, "deepseek"):
		if n, ok := extractCachedTokensFromUsageBody(body); ok && n > 0 {
			rc.SetTokenExtra("cached_tokens", int64(n))
		}
	case strings.Contains(provider, "openai") || strings.Contains(provider, "llama"):
		if n, ok := extractLlamaCacheN(body); ok && n > 0 {
			rc.SetTokenExtra("cached_tokens", int64(n))
		}
	default:
		if n, ok := extractCachedTokensFromUsageBody(body); ok && n > 0 {
			rc.SetTokenExtra("cached_tokens", int64(n))
		}
	}
}

func extractCachedTokensFromUsageBody(body []byte) (int, bool) {
	if len(bytes.TrimSpace(body)) == 0 {
		return 0, false
	}
	var payload struct {
		Usage struct {
			PromptTokensDetails struct {
				CachedTokens *int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			InputTokensDetails *struct {
				CachedTokens *int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
			CachedTokens         *int `json:"cached_tokens"`
			PromptCacheHitTokens *int `json:"prompt_cache_hit_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return 0, false
	}
	u := payload.Usage
	if u.PromptTokensDetails.CachedTokens != nil {
		return *u.PromptTokensDetails.CachedTokens, true
	}
	if u.InputTokensDetails != nil && u.InputTokensDetails.CachedTokens != nil {
		return *u.InputTokensDetails.CachedTokens, true
	}
	if u.CachedTokens != nil {
		return *u.CachedTokens, true
	}
	if u.PromptCacheHitTokens != nil {
		return *u.PromptCacheHitTokens, true
	}
	return 0, false
}

func extractMoonshotChoiceCachedTokens(body []byte) (int, bool) {
	if len(bytes.TrimSpace(body)) == 0 {
		return 0, false
	}
	var payload struct {
		Choices []struct {
			Usage struct {
				CachedTokens *int `json:"cached_tokens"`
			} `json:"usage"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return 0, false
	}
	for _, c := range payload.Choices {
		if c.Usage.CachedTokens != nil && *c.Usage.CachedTokens > 0 {
			return *c.Usage.CachedTokens, true
		}
	}
	return 0, false
}

func extractLlamaCacheN(body []byte) (int, bool) {
	if len(bytes.TrimSpace(body)) == 0 {
		return 0, false
	}
	var payload struct {
		Timings struct {
			CachedTokens *int `json:"cache_n"`
		} `json:"timings"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return 0, false
	}
	if payload.Timings.CachedTokens == nil {
		return 0, false
	}
	return *payload.Timings.CachedTokens, true
}
