package model

import "testing"

// Q4 review (2026-05-24): OpsEvent.Operation and Severity values are
// downstream alerting / dashboard keys — silent string drift ("warn" →
// "warning", "kms_decrypt_failed" → "kms_decryption_failed") fails the
// alerting rule open. Golden tests pin the wire values so a rename of
// the Go constant without an explicit value change shows up as a fail.
//
// Adding a new severity / operation here is fine; CHANGING an existing
// value should require an explicit acknowledgement that downstream
// alerting rules need re-keying.

func TestOpsSeverityConstants_GoldenWireValues(t *testing.T) {
	cases := map[string]string{
		"info":     OpsSeverityInfo,
		"warn":     OpsSeverityWarn,
		"error":    OpsSeverityError,
		"critical": OpsSeverityCritical,
	}
	for want, got := range cases {
		if got != want {
			t.Errorf("OpsSeverity constant drift: got %q, want %q", got, want)
		}
	}
}

func TestOpsOperationConstants_GoldenWireValues(t *testing.T) {
	cases := map[string]string{
		"kill_switch_change":         OpsOperationKillSwitchChange,
		"operation_mode_change":      OpsOperationOperationModeChange,
		"kms_decrypt_failed":         OpsOperationKMSDecryptFailed,
		"provider_keypool_degraded":  OpsOperationProviderKeypoolDegraded,
		"upstream_key_auth_degraded": OpsOperationUpstreamKeyAuthDegraded,
		"upstream_key_recovered":     OpsOperationUpstreamKeyRecovered,
	}
	for want, got := range cases {
		if got != want {
			t.Errorf("OpsOperation constant drift: got %q, want %q", got, want)
		}
	}
}
