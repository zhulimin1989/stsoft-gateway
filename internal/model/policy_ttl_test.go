package model

import (
	"testing"
	"time"
)

func TestPolicyRetentionTTLSeconds_MonthlyIncludesGraceWindow(t *testing.T) {
	now := time.Date(2026, time.May, 9, 10, 30, 0, 0, time.UTC)
	policy := EffectivePolicy{PeriodKind: "monthly"}

	got := PolicyRetentionTTLSeconds(policy, now)
	want := int((time.Date(2026, time.June, 1, 0, 0, 0, 0, time.UTC).Sub(now) + 14*24*time.Hour).Seconds())
	if got != want {
		t.Fatalf("ttl seconds = %d, want %d", got, want)
	}
}

func TestPolicyRetentionTTLSeconds_YearlyDoesNotFallBackTo31Days(t *testing.T) {
	now := time.Date(2026, time.May, 9, 10, 0, 0, 0, time.UTC)
	policy := EffectivePolicy{PeriodKind: "yearly"}

	got := PolicyRetentionTTLSeconds(policy, now)
	minExpected := 200 * 24 * 3600
	if got <= minExpected {
		t.Fatalf("ttl seconds = %d, want > %d for yearly retention", got, minExpected)
	}
}

func TestPolicyRetentionTTLSeconds_LifetimePersists(t *testing.T) {
	policy := EffectivePolicy{PeriodKind: "lifetime"}
	if got := PolicyRetentionTTLSeconds(policy, time.Date(2026, time.May, 9, 0, 0, 0, 0, time.UTC)); got != 0 {
		t.Fatalf("ttl seconds = %d, want 0 for persist", got)
	}
}

func TestPolicyRetentionTTLSeconds_ContractUsesContractEndAt(t *testing.T) {
	now := time.Date(2026, time.May, 9, 12, 0, 0, 0, time.UTC)
	policy := EffectivePolicy{
		PeriodKind: "contract",
		Meta: map[string]string{
			"contract_id":     "ctr-1",
			"contract_end_at": "2026-12-31T00:00:00Z",
		},
	}

	got := PolicyRetentionTTLSeconds(policy, now)
	want := int((time.Date(2026, time.December, 31, 0, 0, 0, 0, time.UTC).Sub(now) + 14*24*time.Hour).Seconds())
	if got != want {
		t.Fatalf("ttl seconds = %d, want %d", got, want)
	}
}

func TestPolicyRetentionTTLSeconds_ContractWithoutEndPersists(t *testing.T) {
	policy := EffectivePolicy{
		PeriodKind: "contract",
		Meta: map[string]string{
			"contract_id": "ctr-1",
		},
	}

	if got := PolicyRetentionTTLSeconds(policy, time.Date(2026, time.May, 9, 0, 0, 0, 0, time.UTC)); got != 0 {
		t.Fatalf("ttl seconds = %d, want 0 when contract end is unknown", got)
	}
}

func TestPolicyRetentionTTLSeconds_UsesRolloverGraceOverride(t *testing.T) {
	now := time.Date(2026, time.May, 9, 12, 0, 0, 0, time.UTC)
	policy := EffectivePolicy{
		PeriodKind: "daily",
		Meta: map[string]string{
			"rollover_ttl_days": "30",
		},
	}

	got := PolicyRetentionTTLSeconds(policy, now)
	want := int((time.Date(2026, time.May, 10, 0, 0, 0, 0, time.UTC).Sub(now) + 30*24*time.Hour).Seconds())
	if got != want {
		t.Fatalf("ttl seconds = %d, want %d", got, want)
	}
}
