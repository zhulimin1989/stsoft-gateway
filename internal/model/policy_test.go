package model

import (
	"strings"
	"testing"
)

func TestEffectivePolicyValidate_AllowsLegacyTokenMetricAlias(t *testing.T) {
	policy := EffectivePolicy{
		Version:         PolicySchemaVersion,
		PolicyID:        "budget.key.k1.monthly",
		PolicyType:      "budget",
		ControlSemantic: "hard_cutoff",
		SubjectSide:     "user",
		Metric:          "tokens_total",
		Scope:           "key",
		ScopeID:         "k1",
		PeriodKind:      "monthly",
		LimitValue:      1000,
		RuntimeKeys: PolicyRuntimeKeys{
			Family:        "budget",
			PendingSuffix: "key:{scope_id}:tokens_total:{period_id}:pending",
			SettledSuffix: "key:{scope_id}:tokens_total:{period_id}:settled",
		},
	}

	if err := policy.Validate(); err != nil {
		t.Fatalf("expected legacy token metric alias to validate, got %v", err)
	}
}

func TestEffectivePolicyValidate_RequiresFamilyToMatchPolicyType(t *testing.T) {
	policy := EffectivePolicy{
		Version:         PolicySchemaVersion,
		PolicyID:        "rl.key.k1.rpm",
		PolicyType:      "rate_limit",
		ControlSemantic: "window_reject",
		SubjectSide:     "user",
		Metric:          "rpm",
		Scope:           "key",
		ScopeID:         "k1",
		Window:          "1m",
		LimitValue:      100,
		RuntimeKeys: PolicyRuntimeKeys{
			Family:      "budget",
			CountSuffix: "key:{scope_id}:rpm:1m:{window_id}",
		},
	}

	err := policy.Validate()
	if err == nil || !strings.Contains(err.Error(), "runtime_keys.family=rl") {
		t.Fatalf("expected family mismatch error, got %v", err)
	}
}

func TestEffectivePolicyValidate_RequiresContractIDForContractPeriod(t *testing.T) {
	policy := EffectivePolicy{
		Version:         PolicySchemaVersion,
		PolicyID:        "budget.key.k1.contract",
		PolicyType:      "budget",
		ControlSemantic: "hard_cutoff",
		SubjectSide:     "user",
		Metric:          "token",
		Scope:           "key",
		ScopeID:         "k1",
		PeriodKind:      "contract",
		LimitValue:      1000,
		RuntimeKeys: PolicyRuntimeKeys{
			Family:        "budget",
			PendingSuffix: "key:{scope_id}:token:{period_id}:pending",
			SettledSuffix: "key:{scope_id}:token:{period_id}:settled",
		},
	}

	err := policy.Validate()
	if err == nil || !strings.Contains(err.Error(), "contract_id") {
		t.Fatalf("expected contract_id error, got %v", err)
	}
}

func TestEffectivePolicyValidate_RequiresDegradeTarget(t *testing.T) {
	policy := EffectivePolicy{
		Version:         PolicySchemaVersion,
		PolicyID:        "budget.provider.openai.monthly",
		PolicyType:      "budget",
		ControlSemantic: "degrade",
		SubjectSide:     "platform",
		Metric:          "token",
		Scope:           "provider",
		ScopeID:         "openai",
		PeriodKind:      "monthly",
		LimitValue:      1000,
		EnforcementMode: "degrade",
		RuntimeKeys: PolicyRuntimeKeys{
			Family:        "budget",
			PendingSuffix: "provider:{scope_id}:token:{period_id}:pending",
			SettledSuffix: "provider:{scope_id}:token:{period_id}:settled",
		},
	}

	err := policy.Validate()
	if err == nil || !strings.Contains(err.Error(), "degrade_target") {
		t.Fatalf("expected degrade_target error, got %v", err)
	}
}

func TestEffectivePolicyValidate_RejectsPartialEffectiveWindow(t *testing.T) {
	policy := EffectivePolicy{
		Version:         PolicySchemaVersion,
		PolicyID:        "cc.key.k1",
		PolicyType:      "concurrency",
		ControlSemantic: "lease",
		SubjectSide:     "user",
		Metric:          "cc",
		Scope:           "key",
		ScopeID:         "k1",
		LimitValue:      2,
		RuntimeKeys: PolicyRuntimeKeys{
			Family:      "cc",
			CountSuffix: "key:{scope_id}:cc:count",
		},
		Conditions: PolicyConditions{
			EffectiveFrom: "2026-05-07T00:00:00Z",
		},
	}

	err := policy.Validate()
	if err == nil || !strings.Contains(err.Error(), "effective_from/effective_to") {
		t.Fatalf("expected effective window pair error, got %v", err)
	}
}

