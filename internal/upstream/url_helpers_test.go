package upstream

import "testing"

func TestJoinAPIPath(t *testing.T) {
	tests := []struct {
		name   string
		base   string
		suffix string
		want   string
	}{
		{
			name:   "origin only base, no overlap",
			base:   "https://api.example.com",
			suffix: "/v1/chat/completions",
			want:   "https://api.example.com/v1/chat/completions",
		},
		{
			name:   "trailing slash stripped",
			base:   "https://api.example.com/",
			suffix: "/v1/chat/completions",
			want:   "https://api.example.com/v1/chat/completions",
		},
		{
			name:   "full suffix already present",
			base:   "https://api.example.com/v1/chat/completions",
			suffix: "/v1/chat/completions",
			want:   "https://api.example.com/v1/chat/completions",
		},
		{
			name:   "leading prefix already present (the GLM case)",
			base:   "https://open.bigmodel.cn/api/paas/v4",
			suffix: "/api/paas/v4/chat/completions",
			want:   "https://open.bigmodel.cn/api/paas/v4/chat/completions",
		},
		{
			name:   "single trailing segment overlap",
			base:   "https://api.example.com/api",
			suffix: "/api/paas/v4/chat/completions",
			want:   "https://api.example.com/api/paas/v4/chat/completions",
		},
		{
			name:   "proxy prefix preserved when no overlap",
			base:   "https://my-proxy.com/llm-gateway",
			suffix: "/v1/chat/completions",
			want:   "https://my-proxy.com/llm-gateway/v1/chat/completions",
		},
		{
			name:   "trailing slash + full overlap",
			base:   "https://api.example.com/v1/chat/completions/",
			suffix: "/v1/chat/completions",
			want:   "https://api.example.com/v1/chat/completions",
		},
		{
			name:   "suffix without leading slash",
			base:   "https://api.example.com",
			suffix: "v1/chat/completions",
			want:   "https://api.example.com/v1/chat/completions",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := joinAPIPath(tt.base, tt.suffix); got != tt.want {
				t.Errorf("joinAPIPath(%q, %q) = %q, want %q", tt.base, tt.suffix, got, tt.want)
			}
		})
	}
}

func TestStripBaseSuffix(t *testing.T) {
	tests := []struct {
		name   string
		base   string
		suffix string
		want   string
	}{
		{"suffix present", "https://x.openai.azure.com/openai", "/openai", "https://x.openai.azure.com"},
		{"suffix absent", "https://x.openai.azure.com", "/openai", "https://x.openai.azure.com"},
		{"trailing slash + suffix", "https://x.openai.azure.com/openai/", "/openai", "https://x.openai.azure.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := stripBaseSuffix(tt.base, tt.suffix); got != tt.want {
				t.Errorf("stripBaseSuffix(%q, %q) = %q, want %q", tt.base, tt.suffix, got, tt.want)
			}
		})
	}
}
