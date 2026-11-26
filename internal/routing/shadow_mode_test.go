package routing

import "testing"

func TestParseShadowMode_AcceptsOffObserveEnforce(t *testing.T) {
	cases := []struct {
		in   string
		want ShadowMode
	}{
		{"", ShadowModeOff},
		{"off", ShadowModeOff},
		{"OFF", ShadowModeOff},
		{"observe", ShadowModeObserve},
		{"Observe", ShadowModeObserve},
		{"enforce", ShadowModeEnforce},
		{"ENFORCE", ShadowModeEnforce},
	}
	for _, tc := range cases {
		got, err := ParseShadowMode(tc.in)
		if err != nil {
			t.Fatalf("ParseShadowMode(%q) unexpected err: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("ParseShadowMode(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestParseShadowMode_RejectsUnknown(t *testing.T) {
	bogus := []string{"on", "true", "shadow", "1", "auto"}
	for _, in := range bogus {
		if _, err := ParseShadowMode(in); err == nil {
			t.Fatalf("ParseShadowMode(%q) expected error, got nil", in)
		}
	}
}

func TestShadowMode_String(t *testing.T) {
	if ShadowModeOff.String() != "off" {
		t.Fatalf("off.String() = %q", ShadowModeOff.String())
	}
	if ShadowModeObserve.String() != "observe" {
		t.Fatalf("observe.String() = %q", ShadowModeObserve.String())
	}
	if ShadowModeEnforce.String() != "enforce" {
		t.Fatalf("enforce.String() = %q", ShadowModeEnforce.String())
	}
}
