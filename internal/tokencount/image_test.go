package tokencount

import "testing"

// Golden values ported from new-api tokenkit/image_test.go (measured against
// upstream usage on 2026-10-07). Our ImageTokens keeps the same math; only
// the Family enum differs (zhipu walks the unknown-family 520 branch).
func TestImageTokensMatchUpstreamUsage(t *testing.T) {
	for _, tc := range []struct {
		model  string
		w, h   int
		detail string
		want   int
	}{
		// gpt-5.6: auto means original; high scales the shortest side to 768.
		{"gpt-5.6-luna", 200, 200, "", 59},
		{"gpt-5.6-luna", 1000, 1000, "", 1229},
		{"gpt-5.6-luna", 1000, 1000, "high", 692},
		{"gpt-5.6-luna", 1000, 1000, "low", 308},
		{"gpt-5.6-luna", 2048, 2048, "", 4916},
		{"gpt-5.6-luna", 3840, 2160, "", 9793},
		{"gpt-5.6-luna", 600, 3000, "", 2144},
		{"gpt-5.6-luna", 8000, 500, "", 4801},
		// gpt-5.5 original is limited to 6000px and 10,000 patches.
		{"gpt-5.5", 8000, 500, "", 2708},
		{"gpt-5.5", 3840, 2160, "", 9793},
		{"gpt-5.5", 2048, 2048, "high", 692},
		// gpt-6-astra high fits within 2048, then applies a 2,500-patch budget.
		{"gpt-6-astra", 1024, 1024, "high", 1229},
		{"gpt-6-astra", 2048, 2048, "high", 3001},
		{"gpt-6-astra", 3840, 2160, "high", 2765},
		{"gpt-6-astra", 2048, 2048, "", 4916},
		// Tile-based models follow the documented formula.
		{"gpt-4o", 1000, 1000, "", 85 + 170*4},
		{"gpt-4o", 1000, 1000, "low", 85},
		{"gpt-5.1", 200, 200, "high", 70 + 140},
		// Claude: ceil(w/28) x ceil(h/28) after the tier resize, plus framing.
		{"claude-haiku-4-5", 200, 200, "", 68},
		{"claude-haiku-4-5", 1000, 1000, "", 1300},
		{"claude-haiku-4-5", 1092, 1092, "", 1525},
		{"claude-haiku-4-5", 2000, 1500, "", 1568},
		{"claude-haiku-4-5", 3840, 2160, "", 1564},
		{"claude-sonnet-5", 200, 200, "", 67},
		{"claude-sonnet-5", 1000, 1000, "", 1299},
		{"claude-sonnet-5", 3840, 2160, "", 4787},
		// Gemini 2.x tiles.
		{"gemini-2.5-flash", 384, 384, "", 258},
		{"gemini-2.5-flash", 385, 385, "", 1290},
		{"gemini-2.5-flash", 1536, 768, "", 1806},
		{"gemini-2.5-flash", 2000, 2000, "", 2580},
		{"gemini-2.5-flash", 2500, 2500, "", 3354},
		// Gemini 3 bills by media resolution; an OpenAI detail level is not one.
		{"gemini-3.7-flash", 1000, 1000, "", 1120},
		{"gemini-3.7-flash", 1000, 1000, "MEDIA_RESOLUTION_LOW", 280},
		{"gemini-3.7-flash", 1000, 1000, "media_resolution_medium", 560},
		{"gemini-3.7-flash", 1004, 1000, "MEDIA_RESOLUTION_ULTRA_HIGH", 2240},
		{"gemini-3.7-flash", 1000, 1000, "low", 1120},
		// Unknown sizes assume 1024x1024 — the gateway's default path (it never
		// decodes image payloads on the metering path).
		{"gpt-5.6-sol", 0, 0, "", 1229},
		{"claude-opus-4-7", 0, 0, "", 37*37 + 3},
		{"gemini-2.5-flash", -1, 0, "", 1290},
		{"deepseek-v4", 1000, 1000, "", 520},
		{"glm-5.3", 0, 0, "", 520},
	} {
		got := ImageTokens(tc.model, Image{Width: tc.w, Height: tc.h, Detail: tc.detail})
		if got != tc.want {
			t.Errorf("ImageTokens(%q, %dx%d, detail=%q) = %d, want %d",
				tc.model, tc.w, tc.h, tc.detail, got, tc.want)
		}
	}
}

// Image dimensions come from client-supplied data; the cost stays bounded.
func TestImageTokensBoundForgedSizes(t *testing.T) {
	const huge = 1 << 30
	for _, tc := range []struct {
		model string
		want  int
	}{
		{"gpt-5.6-sol", 36001},
		{"claude-sonnet-4-6", 39*39 + 4},
		{"claude-opus-5-5", 69*69 + 3},
		{"gemini-2.5-pro", 13 * 258},
	} {
		if got := ImageTokens(tc.model, Image{Width: huge, Height: huge}); got != tc.want {
			t.Errorf("ImageTokens(%q, huge) = %d, want %d", tc.model, got, tc.want)
		}
	}
}

func TestModelVersion(t *testing.T) {
	for _, tc := range []struct {
		model, prefix string
		major, minor  int
		ok            bool
	}{
		{"claude-opus-4-7", "claude-", 4, 7, true},
		{"claude-3-5-sonnet", "claude-", 3, 5, true},
		{"claude-sonnet-5", "claude-", 5, 0, true},
		{"claude-opus-20250929", "claude-", 0, 0, false},
		{"gemini-3.7-flash", "gemini-", 3, 7, true},
		{"gemini-2.5-flash", "gemini-", 2, 5, true},
		{"gpt-5.6-luna", "gpt-", 5, 6, true},
		{"deepseek-v4", "gpt-", 0, 0, false},
	} {
		major, minor, ok := modelVersion(tc.model, tc.prefix)
		if major != tc.major || minor != tc.minor || ok != tc.ok {
			t.Errorf("modelVersion(%q, %q) = %d,%d,%v; want %d,%d,%v",
				tc.model, tc.prefix, major, minor, ok, tc.major, tc.minor, tc.ok)
		}
	}
}
