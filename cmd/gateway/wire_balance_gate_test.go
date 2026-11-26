package main

import "testing"

func TestBalanceMissingFailClosedEnabledFromEnv(t *testing.T) {
	tests := []struct {
		name  string
		env   string
		value string
		want  bool
	}{
		{"production defaults closed", "production", "", true},
		{"test defaults closed", "test", "", true},
		{"uat cannot disable", "uat", "false", true},
		{"production cannot shadow", "production", "shadow", true},
		{"dev defaults open", "dev", "", false},
		{"local explicit false", "local", "false", false},
		{"dev explicit true", "dev", "true", true},
		{"ci explicit enforce", "ci", "enforce", true},
		{"invalid production remains closed", "production", "unexpected", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			getenv := func(name string) string {
				if name != "GATEWAY_BALANCE_MISSING_FAIL_CLOSED" {
					t.Fatalf("unexpected env lookup %q", name)
				}
				return tt.value
			}
			if got := balanceMissingFailClosedEnabledFromEnv(getenv, tt.env); got != tt.want {
				t.Fatalf("value %q => %t, want %t", tt.value, got, tt.want)
			}
		})
	}
}
