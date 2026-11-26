package ingress

import "testing"

// Spec ref: docs/superpowers/specs/2026-05-10-cache-write-ttl-design.md §五

func TestExtractStringField(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		key    string
		maxLen int
		want   string
	}{
		{"basic", `{"ttl":"1h"}`, "ttl", 32, "1h"},
		{"with-space-after-colon", `{"ttl": "1h"}`, "ttl", 32, "1h"},
		{"with-tab-after-colon", "{\"ttl\":\t\"5m\"}", "ttl", 32, "5m"},
		{"with-newline-after-colon", "{\"ttl\":\n  \"5m\"}", "ttl", 32, "5m"},
		{"missing-key", `{"foo":"bar"}`, "ttl", 32, ""},
		{"non-string-value-number", `{"ttl":3600}`, "ttl", 32, ""},
		{"non-string-value-null", `{"ttl":null}`, "ttl", 32, ""},
		{"value-too-long", `{"ttl":"this-is-a-very-very-long-string-that-exceeds-32-chars"}`, "ttl", 32, ""},
		{"trailing-space-preserved", `{"ttl":"1h "}`, "ttl", 32, "1h "},
		{"unknown-value-passes-through", `{"ttl":"30s"}`, "ttl", 32, "30s"},
		{"unknown-value-7h", `{"ttl":"7h"}`, "ttl", 32, "7h"},
		{"empty-value", `{"ttl":""}`, "ttl", 32, ""},
		{"missing-colon", `{"ttl" "1h"}`, "ttl", 32, ""},
		{"first-occurrence-wins", `{"ttl":"1h","other":{"ttl":"5m"}}`, "ttl", 32, "1h"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := extractStringField([]byte(c.body), c.key, c.maxLen)
			if got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestDetectCacheWriteTTL(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		// T-1: 1h literal pass-through
		{"explicit-1h",
			`{"system":[{"type":"text","text":"x","cache_control":{"type":"ephemeral","ttl":"1h"}}]}`,
			"1h"},
		// T-2: 5m literal pass-through (no longer fabricated)
		{"explicit-5m",
			`{"system":[{"type":"text","text":"x","cache_control":{"type":"ephemeral","ttl":"5m"}}]}`,
			"5m"},
		// T-3: unknown value 30s pass-through (旧实现 bug: 误判 5m)
		{"unknown-30s-passes-through",
			`{"system":[{"type":"text","text":"x","cache_control":{"type":"ephemeral","ttl":"30s"}}]}`,
			"30s"},
		// T-4: cache_control present but no ttl — 旧实现 bug: 虚构 5m
		{"cache-control-without-ttl",
			`{"system":[{"type":"text","text":"x","cache_control":{"type":"ephemeral"}}]}`,
			""},
		// T-5: no cache_control at all
		{"no-cache-control",
			`{"messages":[{"role":"user","content":"hi"}]}`,
			""},
		// T-6: trailing space preserved (opaque)
		{"trailing-space-preserved",
			`{"system":[{"cache_control":{"ttl":"1h "}}]}`,
			"1h "},
		// T-7: non-string ttl is ignored
		{"non-string-ttl-number",
			`{"system":[{"cache_control":{"ttl":3600}}]}`,
			""},
		// T-8: multiple ttl occurrences — first wins
		{"first-occurrence-wins",
			`{"system":[{"cache_control":{"ttl":"1h"}},{"cache_control":{"ttl":"5m"}}]}`,
			"1h"},
		// 反向回归：上游永远不会发的值，确认旧 byte-scan 5m 兜底已被拔除
		{"reverse-regression-7h",
			`{"system":[{"cache_control":{"ttl":"7h"}}]}`,
			"7h"},
		// empty body
		{"empty-body", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := detectCacheWriteTTL([]byte(c.body))
			if got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}
