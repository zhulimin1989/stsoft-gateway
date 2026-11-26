package model

import "testing"

// TestClassifyRequestLength_DefaultThresholds locks the default classification
// table. These thresholds (2048 / 16384) are the publicly documented defaults
// — if they ever change, this test catches it and the doc + deployment
// checklist must be updated in the same PR.
func TestClassifyRequestLength_DefaultThresholds(t *testing.T) {
	cases := []struct {
		name      string
		maxTokens int
		want      RequestLengthClass
	}{
		{"unset_treated_as_short", 0, LengthClassShort},
		{"one_token", 1, LengthClassShort},
		{"at_short_boundary", 2048, LengthClassShort},
		{"just_above_short_is_normal", 2049, LengthClassNormal},
		{"middle_of_normal", 8192, LengthClassNormal},
		{"at_long_boundary_is_still_normal", 16384, LengthClassNormal},
		{"just_above_long_threshold_is_long", 16385, LengthClassLong},
		{"big_report_is_long", 64000, LengthClassLong},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyRequestLength(tc.maxTokens, LengthThresholds{})
			if got != tc.want {
				t.Errorf("ClassifyRequestLength(%d) = %q; want %q", tc.maxTokens, got, tc.want)
			}
		})
	}
}

// TestClassifyRequestLength_CustomThresholds confirms operator-tuned
// thresholds override defaults end-to-end.
func TestClassifyRequestLength_CustomThresholds(t *testing.T) {
	custom := LengthThresholds{ShortMaxTokens: 512, LongMinTokens: 4096}
	if got := ClassifyRequestLength(512, custom); got != LengthClassShort {
		t.Errorf("at custom short boundary: got %q want short", got)
	}
	if got := ClassifyRequestLength(513, custom); got != LengthClassNormal {
		t.Errorf("just above custom short: got %q want normal", got)
	}
	if got := ClassifyRequestLength(4097, custom); got != LengthClassLong {
		t.Errorf("just above custom long: got %q want long", got)
	}
}

// TestLengthThresholds_Resolve_FillsDefaults ensures the zero-value
// LengthThresholds is safe to pass and yields the documented defaults.
// Defends against accidental dependency on non-zero caller initialization.
func TestLengthThresholds_Resolve_FillsDefaults(t *testing.T) {
	r := LengthThresholds{}.Resolve()
	if r.ShortMaxTokens != 2048 {
		t.Errorf("default ShortMaxTokens = %d; want 2048", r.ShortMaxTokens)
	}
	if r.LongMinTokens != 16384 {
		t.Errorf("default LongMinTokens = %d; want 16384", r.LongMinTokens)
	}
}

// TestLengthThresholds_Resolve_NegativeFallsBackToDefault treats negatives
// like zero — the parser should never emit them but if a typo'd publisher
// config lands here, fail safe to defaults rather than miscategorize every
// request.
func TestLengthThresholds_Resolve_NegativeFallsBackToDefault(t *testing.T) {
	r := LengthThresholds{ShortMaxTokens: -1, LongMinTokens: -10}.Resolve()
	if r.ShortMaxTokens != 2048 || r.LongMinTokens != 16384 {
		t.Errorf("negative thresholds should fall back to defaults; got %+v", r)
	}
}
