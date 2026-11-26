package testutil

import (
	"fmt"

	"github.com/tokenplatform/gateway/internal/model"
)

func NewKeyMetaWithPolicies(keyID string, policies ...model.EffectivePolicy) *model.KeyMeta {
	return &model.KeyMeta{
		SchemaVersion:     model.PolicySchemaVersion,
		KeyID:             keyID,
		Status:            model.KeyStatusActive,
		Policies: append([]model.EffectivePolicy(nil), policies...),
	}
}

func RateLimitPolicy(metric, scope, scopeID string, limit int64) model.EffectivePolicy {
	return model.EffectivePolicy{
		Version:         model.PolicySchemaVersion,
		PolicyID:        fmt.Sprintf("rl.%s.%s.%s", scope, scopeID, metric),
		PolicyType:      "rate_limit",
		ControlSemantic: "window_reject",
		SubjectSide:     "procurement",
		Metric:          metric,
		Scope:           scope,
		ScopeID:         scopeID,
		Window:          "1m",
		LimitValue:      limit,
		RuntimeKeys: model.PolicyRuntimeKeys{
			Family:      "rl",
			CountSuffix: fmt.Sprintf("%s:%s:%s:1m:{window_id}", scope, scopeID, metric),
		},
	}
}

func ConcurrencyPolicy(scope, scopeID string, limit int64) model.EffectivePolicy {
	return model.EffectivePolicy{
		Version:         model.PolicySchemaVersion,
		PolicyID:        fmt.Sprintf("cc.%s.%s", scope, scopeID),
		PolicyType:      "concurrency",
		ControlSemantic: "lease",
		SubjectSide:     "procurement",
		Metric:          "cc",
		Scope:           scope,
		ScopeID:         scopeID,
		LimitValue:      limit,
		RuntimeKeys: model.PolicyRuntimeKeys{
			Family:      "cc",
			CountSuffix: fmt.Sprintf("%s:%s:cc:count", scope, scopeID),
		},
	}
}

func BudgetPolicy(scope, scopeID string, limit int64) model.EffectivePolicy {
	return model.EffectivePolicy{
		Version:         model.PolicySchemaVersion,
		PolicyID:        fmt.Sprintf("budget.%s.%s.monthly", scope, scopeID),
		PolicyType:      "budget",
		ControlSemantic: "hard_cutoff",
		SubjectSide:     "platform",
		Metric:          "tokens_total",
		Scope:           scope,
		ScopeID:         scopeID,
		PeriodKind:      "monthly",
		LimitValue:      limit,
		RuntimeKeys: model.PolicyRuntimeKeys{
			Family:        "budget",
			PendingSuffix: fmt.Sprintf("%s:%s:tokens_total:{period_id}:pending", scope, scopeID),
			SettledSuffix: fmt.Sprintf("%s:%s:tokens_total:{period_id}:settled", scope, scopeID),
		},
	}
}

func ConcurrencyLease(countKey, holderID string) model.ConcurrencyLease {
	return model.ConcurrencyLease{
		CountKey: countKey,
		HolderID: holderID,
	}
}
