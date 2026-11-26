package model

import "testing"

func TestEnforcementMode_Normalized(t *testing.T) {
	tests := []struct {
		name string
		in   EnforcementMode
		want EnforcementMode
	}{
		{name: "block", in: EnforcementModeBlock, want: EnforcementModeBlock},
		{name: "cap", in: EnforcementModeCap, want: EnforcementModeCap},
		{name: "mixed case", in: EnforcementMode(" Block "), want: EnforcementModeBlock},
		{name: "unknown fails closed", in: EnforcementMode("other"), want: EnforcementModeBlock},
		{name: "empty fails closed", in: EnforcementMode(""), want: EnforcementModeBlock},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.in.Normalized(); got != tc.want {
				t.Fatalf("Normalized() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEnforcementMode_Classifiers(t *testing.T) {
	if !EnforcementMode("block").IsBlock() {
		t.Fatal("expected block mode to classify as block")
	}
	if EnforcementMode("cap").IsBlock() {
		t.Fatal("expected cap mode not to classify as block")
	}
	if !EnforcementMode("cap").IsCap() {
		t.Fatal("expected cap mode to classify as cap")
	}
	if EnforcementMode("unknown").WireValue() != "block" {
		t.Fatalf("expected unknown wire value to fail closed to block, got %q", EnforcementMode("unknown").WireValue())
	}
}
