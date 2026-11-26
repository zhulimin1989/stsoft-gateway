package providerctl

import (
	"strings"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

func resolveBudgetPolicies(policies []model.EffectivePolicy, plan model.AttemptPlan, rc *model.RequestContext) []model.EffectivePolicy {
	if len(policies) == 0 {
		return nil
	}
	now := time.Now().UTC()
	var out []model.EffectivePolicy
	for _, policy := range policies {
		if policy.PolicyType != "budget" || policy.Unlimited || policy.LimitValue <= 0 {
			continue
		}
		if !matchesBudgetPolicy(policy, plan, rc, now) {
			continue
		}
		resolved := materializeBudgetPolicy(policy, now)
		if resolved.RuntimeKeys.SettledKey == "" {
			continue
		}
		out = append(out, resolved)
	}
	return out
}

func matchesBudgetPolicy(policy model.EffectivePolicy, plan model.AttemptPlan, rc *model.RequestContext, now time.Time) bool {
	switch normalizeBudgetMetric(policy.Metric) {
	case "tokens_total":
	default:
		return false
	}

	switch policy.Scope {
	case "provider":
		if policy.ScopeID != plan.ProviderID {
			return false
		}
	case "model":
		if policy.ScopeID != plan.LogicalModel && policy.ScopeID != plan.UpstreamModel {
			return false
		}
	default:
		// PR-22AU+AW+AY: provider_account scope no longer participates;
		// any policy still published with that scope by the control plane
		// is silently dropped at the gateway.
		return false
	}

	if len(policy.Conditions.Providers) > 0 && !containsCI(policy.Conditions.Providers, plan.ProviderID) {
		return false
	}
	if len(policy.Conditions.Models) > 0 {
		modelID := plan.LogicalModel
		if modelID == "" {
			modelID = plan.UpstreamModel
		}
		if !containsCI(policy.Conditions.Models, modelID) {
			return false
		}
	}
	if !withinEffectiveTime(now, policy.Conditions.EffectiveFrom, policy.Conditions.EffectiveTo) {
		return false
	}
	if rc != nil && len(policy.Conditions.CallTypes) > 0 && !containsCI(policy.Conditions.CallTypes, rc.CallType) {
		return false
	}
	return true
}

func materializeBudgetPolicy(policy model.EffectivePolicy, now time.Time) model.EffectivePolicy {
	out := policy
	out.Metric = normalizeBudgetMetric(out.Metric)
	if strings.TrimSpace(out.PeriodID) == "" {
		out.PeriodID = computeBudgetPeriodID(out, now)
	}
	out.RuntimeKeys = materializeBudgetRuntimeKeys(out.RuntimeKeys, map[string]string{
		"scope":     out.Scope,
		"scope_id":  out.ScopeID,
		"metric":    out.Metric,
		"period_id": out.PeriodID,
	})
	return out
}

func materializeBudgetRuntimeKeys(keys model.PolicyRuntimeKeys, replacements map[string]string) model.PolicyRuntimeKeys {
	out := keys
	if out.PendingKey == "" {
		out.PendingKey = buildBudgetRuntimeKey(out.Family, out.PendingSuffix, replacements)
	}
	if out.SettledKey == "" {
		out.SettledKey = buildBudgetRuntimeKey(out.Family, out.SettledSuffix, replacements)
	}
	if out.MetaKey == "" {
		out.MetaKey = buildBudgetRuntimeKey(out.Family, out.MetaSuffix, replacements)
	}
	return out
}

func buildBudgetRuntimeKey(family, suffix string, replacements map[string]string) string {
	suffix = strings.TrimSpace(suffix)
	if suffix == "" {
		return ""
	}
	if strings.HasPrefix(suffix, "gw2:") {
		return suffix
	}
	for key, value := range replacements {
		suffix = strings.ReplaceAll(suffix, "{"+key+"}", value)
	}
	if strings.Contains(suffix, "{") {
		return ""
	}
	if family == "" {
		return suffix
	}
	return "gw2:" + family + ":" + strings.TrimPrefix(suffix, ":")
}

func computeBudgetPeriodID(policy model.EffectivePolicy, now time.Time) string {
	switch strings.ToLower(strings.TrimSpace(policy.PeriodKind)) {
	case "", "default":
		return ""
	case "daily":
		return now.Format("2006-01-02")
	case "monthly", "calendar_month":
		return now.Format("2006-01")
	case "yearly", "calendar_year":
		return now.Format("2006")
	case "lifetime":
		return "lifetime"
	case "contract":
		contractID := strings.TrimSpace(policy.Meta["contract_id"])
		if contractID == "" {
			return ""
		}
		return "contract:" + contractID
	default:
		return ""
	}
}

func normalizeBudgetMetric(metric string) string {
	switch strings.ToLower(strings.TrimSpace(metric)) {
	case "token", "tokens", "tokens_total":
		return "tokens_total"
	default:
		return metric
	}
}

func containsCI(items []string, target string) bool {
	target = strings.ToLower(strings.TrimSpace(target))
	for _, item := range items {
		if strings.ToLower(strings.TrimSpace(item)) == target {
			return true
		}
	}
	return false
}

func withinEffectiveTime(now time.Time, from, to string) bool {
	if strings.TrimSpace(from) == "" && strings.TrimSpace(to) == "" {
		return true
	}
	start, err := time.Parse(time.RFC3339, from)
	if err != nil {
		return false
	}
	end, err := time.Parse(time.RFC3339, to)
	if err != nil {
		return false
	}
	return !now.Before(start) && !now.After(end)
}
