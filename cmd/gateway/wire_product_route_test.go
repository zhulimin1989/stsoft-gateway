package main

import "testing"

func TestProductRouteEnforceEnabledFromEnv(t *testing.T) {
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
		{name: "shadow disables", env: "shadow", want: false},
		{name: "invalid disables", env: "definitely-not-bool", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			getenv := func(key string) string {
				if key != "GATEWAY_PRODUCT_ROUTE_ENFORCE" {
					return ""
				}
				return tt.env
			}
			if got := productRouteEnforceEnabledFromEnv(getenv); got != tt.want {
				t.Fatalf("productRouteEnforceEnabledFromEnv(%q)=%v, want %v", tt.env, got, tt.want)
			}
		})
	}
}
