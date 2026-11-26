package providerctl

import "testing"

func TestComputeEffectivePerKeyCap(t *testing.T) {
	cases := []struct {
		name      string
		total     int
		nActive   int
		minPerKey int
		want      int
	}{
		{"equal_split_even", 4, 2, 1, 2},
		{"equal_split_ceil", 5, 2, 1, 3},
		{"min_floor_kicks_in", 3, 5, 2, 2},
		{"min_floor_at_one", 1, 3, 1, 1},
		{"large_total", 10, 3, 1, 4},
		{"no_limit_when_total_zero", 0, 2, 1, 0},
		{"no_limit_when_total_negative", -1, 2, 1, 0},
		{"degenerate_zero_active_returns_total", 5, 0, 1, 5},
		{"min_per_key_zero_treated_as_one", 4, 2, 0, 2},
		{"single_key_gets_all", 8, 1, 1, 8},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ComputeEffectivePerKeyCap(tc.total, tc.nActive, tc.minPerKey)
			if got != tc.want {
				t.Fatalf("ComputeEffectivePerKeyCap(total=%d, n=%d, min=%d) = %d, want %d",
					tc.total, tc.nActive, tc.minPerKey, got, tc.want)
			}
		})
	}
}
