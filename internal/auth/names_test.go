package auth

import "testing"

// Cover all Name() methods that were showing 0% coverage.
func TestAllCheckerNames(t *testing.T) {
	tests := []struct {
		checker  AdmissionChecker
		expected string
	}{
		{NewStatusChecker(), "status_checker"},
		{&ExpiryChecker{}, "expiry_checker"},
		{NewIPWhitelistChecker(), "ip_whitelist"},
		{NewModelPermissionChecker(), "model_permission"},
		{NewUnifiedPolicyGate(nil, nil), "unified_policy_gate"},
	}

	for _, tt := range tests {
		if tt.checker.Name() != tt.expected {
			t.Errorf("expected %s, got %s", tt.expected, tt.checker.Name())
		}
	}
}
