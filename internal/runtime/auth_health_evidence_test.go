package runtime

import (
	"context"
	"testing"
)

// AuthHealth evidence must capture the consecutive_count + marked_at at
// the moment the marker is written, so planner skip can later explain
// "why key X is auth_degraded": it hit 3 consecutive 401/403 at time T.
// Without this, the 503 carries only "key_auth_degraded" with no clue.
func TestAuthHealth_AuthHealthEvidence_RecordedAtDegrade(t *testing.T) {
	ah, _, _ := newTestHealth(t)
	ctx := context.Background()

	pre := ah.AuthHealthEvidence("k-9")
	if pre["evidence_source"] != "auth_health_no_local_record" {
		t.Errorf("pre-degrade evidence_source = %v, want auth_health_no_local_record", pre["evidence_source"])
	}

	// Drive 3 consecutive failures (default FailureThreshold=3 in test
	// config) to push the key into degraded state.
	ah.RecordFailure(ctx, "k-9", "openrouter", "req-aa")
	ah.RecordFailure(ctx, "k-9", "openrouter", "req-bb")
	ah.RecordFailure(ctx, "k-9", "openrouter", "req-cc")

	if !ah.IsDegraded("k-9") {
		t.Fatal("expected key-9 to be degraded after threshold; test config mismatch?")
	}

	got := ah.AuthHealthEvidence("k-9")
	if got["evidence_source"] != "auth_health_last_degrade" {
		t.Errorf("evidence_source after degrade = %v, want auth_health_last_degrade", got["evidence_source"])
	}
	if got["auth_degraded_pool_key_id"] != "k-9" {
		t.Errorf("auth_degraded_pool_key_id = %v", got["auth_degraded_pool_key_id"])
	}
	if got["auth_degraded_provider_id"] != "openrouter" {
		t.Errorf("auth_degraded_provider_id = %v", got["auth_degraded_provider_id"])
	}
	if got["auth_degraded_last_request_id"] != "req-cc" {
		t.Errorf("auth_degraded_last_request_id = %v, want req-cc (the failure that crossed threshold)",
			got["auth_degraded_last_request_id"])
	}
	if cc, _ := got["auth_degraded_consecutive_count"].(int); cc < 3 {
		t.Errorf("auth_degraded_consecutive_count = %v, want >= 3", got["auth_degraded_consecutive_count"])
	}
	if _, ok := got["auth_degraded_marked_at"]; !ok {
		t.Error("auth_degraded_marked_at missing — operator can't tell when degrade fired")
	}
}
