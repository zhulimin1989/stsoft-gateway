package upstream

import "strings"

// joinAPIPath appends pathSuffix to baseURL, deduping any overlap so that
// configuring BaseURL with the full official endpoint (e.g.
// "https://open.bigmodel.cn/api/paas/v4") does not produce a doubled path
// when the adapter appends "/api/paas/v4/chat/completions".
//
// Algorithm:
//  1. Strip trailing slash from baseURL.
//  2. From the longest suffix of pathSuffix down to a single segment, check
//     whether baseURL already ends with that prefix. The first match is
//     stripped off baseURL before appending pathSuffix in full.
//
// Examples:
//
//	joinAPIPath("https://api.x.com",                "/v1/chat/completions")
//	  → "https://api.x.com/v1/chat/completions"
//	joinAPIPath("https://api.x.com/v1/chat/completions", "/v1/chat/completions")
//	  → "https://api.x.com/v1/chat/completions"
//	joinAPIPath("https://api.x.com/v1",             "/v1/chat/completions")
//	  → "https://api.x.com/v1/chat/completions"
//	joinAPIPath("https://my-proxy.com/llm-gw",      "/v1/chat/completions")
//	  → "https://my-proxy.com/llm-gw/v1/chat/completions"   (proxy prefix preserved)
func joinAPIPath(baseURL, pathSuffix string) string {
	base := strings.TrimRight(baseURL, "/")
	suffix := pathSuffix
	if !strings.HasPrefix(suffix, "/") {
		suffix = "/" + suffix
	}

	segments := strings.Split(strings.TrimPrefix(suffix, "/"), "/")
	for i := len(segments); i > 0; i-- {
		prefix := "/" + strings.Join(segments[:i], "/")
		if cut, ok := strings.CutSuffix(base, prefix); ok {
			base = cut
			break
		}
	}
	return base + suffix
}

// stripBaseSuffix removes a known prefix from the end of baseURL if present.
// Used by adapters whose URL contains variable segments (e.g. Azure embeds
// the deployment ID in the path) that prevent joinAPIPath from working.
//
// Example:
//
//	stripBaseSuffix("https://x.openai.azure.com/openai", "/openai")
//	  → "https://x.openai.azure.com"
//	stripBaseSuffix("https://x.openai.azure.com",        "/openai")
//	  → "https://x.openai.azure.com"
func stripBaseSuffix(baseURL, suffix string) string {
	base := strings.TrimRight(baseURL, "/")
	if cut, ok := strings.CutSuffix(base, suffix); ok {
		base = cut
	}
	return base
}
