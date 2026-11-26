package routing

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// goldenFixture mirrors the cross-repo contract published in
// testdata/shadow_merge_golden.json. control-server must use the same
// structure for its merge tests; any change here is a cross-repo bump.
type goldenFixture struct {
	Name            string                 `json:"name"`
	BoundsVersion   int                    `json:"bounds_version"`
	OverflowUpperMs int                    `json:"overflow_upper_ms"`
	Supported       []int                  `json:"supported_bounds_versions"`
	Summaries       []LatencySummary       `json:"summaries"`
	Expected        map[string]ShadowEntry `json:"expected"`
}

func TestShadowMergeGoldenFixture(t *testing.T) {
	path := filepath.Join("testdata", "shadow_merge_golden.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fx goldenFixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}

	got := BuildClusterShadow(fx.Summaries, fx.Supported, fx.OverflowUpperMs)

	if len(got) != len(fx.Expected) {
		t.Fatalf("scope count mismatch: got %d, want %d", len(got), len(fx.Expected))
	}
	for scopeKey, want := range fx.Expected {
		scope := decodeScopeKey(t, scopeKey)
		actual, ok := got[scope]
		if !ok {
			t.Fatalf("expected scope %q missing from shadow", scopeKey)
		}
		if actual.P50Ms != want.P50Ms {
			t.Errorf("[%s] p50 = %d, want %d", scopeKey, actual.P50Ms, want.P50Ms)
		}
		if actual.P95Ms != want.P95Ms {
			t.Errorf("[%s] p95 = %d, want %d", scopeKey, actual.P95Ms, want.P95Ms)
		}
		if actual.TTFBP50Ms != want.TTFBP50Ms {
			t.Errorf("[%s] ttfb_p50 = %d, want %d", scopeKey, actual.TTFBP50Ms, want.TTFBP50Ms)
		}
		if actual.MeanMs != want.MeanMs {
			t.Errorf("[%s] mean = %d, want %d", scopeKey, actual.MeanMs, want.MeanMs)
		}
		if absDelta(actual.FailureRate, want.FailureRate) > 1e-6 {
			t.Errorf("[%s] failure_rate = %f, want %f", scopeKey, actual.FailureRate, want.FailureRate)
		}
		if actual.LastSeenUnixMs != want.LastSeenUnixMs {
			t.Errorf("[%s] last_seen = %d, want %d", scopeKey, actual.LastSeenUnixMs, want.LastSeenUnixMs)
		}
		if actual.BoundsVersion != want.BoundsVersion {
			t.Errorf("[%s] bounds_version = %d, want %d", scopeKey, actual.BoundsVersion, want.BoundsVersion)
		}
	}
}

// decodeScopeKey parses "provider|baseURL|upstream" as used in the fixture.
func decodeScopeKey(t *testing.T, key string) Scope {
	t.Helper()
	parts := splitN(key, "|", 3)
	if len(parts) != 3 {
		t.Fatalf("malformed scope key %q (want provider|baseURL|upstream)", key)
	}
	return Scope{ProviderID: parts[0], BaseURL: parts[1], UpstreamModel: parts[2]}
}

func splitN(s, sep string, n int) []string {
	out := []string{}
	start := 0
	count := 1
	for i := 0; i+len(sep) <= len(s); i++ {
		if count >= n {
			break
		}
		if s[i:i+len(sep)] == sep {
			out = append(out, s[start:i])
			start = i + len(sep)
			count++
			i += len(sep) - 1
		}
	}
	out = append(out, s[start:])
	return out
}

func absDelta(a, b float64) float64 {
	if a > b {
		return a - b
	}
	return b - a
}
