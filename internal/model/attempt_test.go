package model

import "testing"

func TestAttemptPlan_EffectiveBaseURL(t *testing.T) {
	tests := []struct {
		name     string
		plan     AttemptPlan
		expected string
	}{
		{
			name:     "resolved set wins",
			plan:     AttemptPlan{BaseURL: "https://api.example.com", ResolvedBaseURL: "https://api.example.com/coding"},
			expected: "https://api.example.com/coding",
		},
		{
			name:     "resolved empty falls back to base",
			plan:     AttemptPlan{BaseURL: "https://api.example.com", ResolvedBaseURL: ""},
			expected: "https://api.example.com",
		},
		{
			name:     "both empty returns empty",
			plan:     AttemptPlan{},
			expected: "",
		},
		{
			name:     "only resolved set returns resolved",
			plan:     AttemptPlan{ResolvedBaseURL: "https://only-resolved"},
			expected: "https://only-resolved",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.plan.EffectiveBaseURL(); got != tt.expected {
				t.Errorf("EffectiveBaseURL() = %q, want %q", got, tt.expected)
			}
		})
	}
}
