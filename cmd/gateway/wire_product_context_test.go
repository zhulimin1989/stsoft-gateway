package main

import "testing"

// GATEWAY_PRODUCT_CONTEXT_ENFORCE is the G7 global deploy gate (§5.1
// double-gate model, mirroring GATEWAY_PRODUCT_ROUTE_ENFORCE): default
// off, invalid values warn + stay off, "warn"/"shadow" style values are
// explicit offs.
func TestProductContextEnforceEnabledFromEnv(t *testing.T) {
	tests := []struct {
		name string
		env  string
		want bool
	}{
		{name: "unset defaults off", want: false},
		{name: "true enables", env: "true", want: true},
		{name: "one enables", env: "1", want: true},
		{name: "enforce enables", env: "enforce", want: true},
		{name: "false disables", env: "false", want: false},
		{name: "warn disables", env: "warn", want: false},
		{name: "shadow disables", env: "shadow", want: false},
		{name: "invalid disables", env: "definitely-not-bool", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			getenv := func(key string) string {
				if key != "GATEWAY_PRODUCT_CONTEXT_ENFORCE" {
					return ""
				}
				return tt.env
			}
			if got := productContextEnforceEnabledFromEnv(getenv); got != tt.want {
				t.Fatalf("productContextEnforceEnabledFromEnv(%q)=%v, want %v", tt.env, got, tt.want)
			}
		})
	}
}
