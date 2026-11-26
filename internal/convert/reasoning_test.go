package convert

import "testing"

func TestEffortToBudget(t *testing.T) {
	cases := map[string]int{
		"":         0,
		"unknown":  0,
		"minimal":  1024,
		"low":      4096,
		"MEDIUM":   8192, // case-insensitive
		"  high  ": 16384,
	}
	for in, want := range cases {
		if got := EffortToBudget(in); got != want {
			t.Errorf("EffortToBudget(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestBudgetToEffort(t *testing.T) {
	cases := []struct {
		budget int
		want   string
	}{
		{-100, ""},
		{0, ""},
		{1, ReasoningEffortMinimal},
		{2047, ReasoningEffortMinimal},
		{2048, ReasoningEffortLow},
		{6143, ReasoningEffortLow},
		{6144, ReasoningEffortMedium},
		{12287, ReasoningEffortMedium},
		{12288, ReasoningEffortHigh},
		{99999, ReasoningEffortHigh},
	}
	for _, c := range cases {
		if got := BudgetToEffort(c.budget); got != c.want {
			t.Errorf("BudgetToEffort(%d) = %q, want %q", c.budget, got, c.want)
		}
	}
}
