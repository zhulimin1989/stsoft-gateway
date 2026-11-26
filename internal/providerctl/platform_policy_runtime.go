package providerctl

import (
	"strconv"
	"strings"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

func resolveProviderRateLimitPolicies(policies []model.EffectivePolicy, plan model.AttemptPlan, rc *model.RequestContext, now time.Time) []model.EffectivePolicy {
	if len(policies) == 0 {
		return nil
	}
	var out []model.EffectivePolicy
	for _, policy := range policies {
		if policy.PolicyType != "rate_limit" || policy.Unlimited || policy.LimitValue <= 0 {
			continue
		}
		metric := normalizeProviderRateLimitMetric(policy.Metric)
		if metric != "rpm" && metric != "tpm" {
			continue
		}
		if !matchesProviderScopedPolicy(policy, plan, rc, now) {
			continue
		}
		resolved := materializeProviderRateLimitPolicy(policy, metric, now)
		if resolved.RuntimeKeys.CountKey == "" {
			continue
		}
		out = append(out, resolved)
	}
	return out
}

func providerConcurrencyLimitsFromPolicies(policies []model.EffectivePolicy) map[string]int {
	if len(policies) == 0 {
		return nil
	}
	out := make(map[string]int)
	for _, policy := range policies {
		if policy.PolicyType != "concurrency" || policy.ControlSemantic != "lease" || policy.Scope != "provider" || policy.Metric != "cc" || policy.LimitValue <= 0 {
			continue
		}
		limit := int(policy.LimitValue)
		if current, ok := out[policy.ScopeID]; ok && current > 0 && current < limit {
			continue
		}
		out[policy.ScopeID] = limit
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func matchesProviderScopedPolicy(policy model.EffectivePolicy, plan model.AttemptPlan, rc *model.RequestContext, now time.Time) bool {
	switch policy.Scope {
	case "provider":
		if policy.ScopeID != plan.ProviderID {
			return false
		}
	default:
		// PR-22AU+AW+AY: provider_account scope retired with the rest of
		// the account dimension.
		// PR-22AV: model scope retired for rate-limit policies — upstream
		// RPM/TPM is enforced at upstream_key + provider; SKU-level caps
		// belong in budget policies, not rate-limit.
		// Any rate-limit policy still published with another scope by the
		// control plane is silently dropped at the gateway.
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

func materializeProviderRateLimitPolicy(policy model.EffectivePolicy, metric string, now time.Time) model.EffectivePolicy {
	out := policy
	out.Metric = metric
	window := strings.TrimSpace(out.Window)
	if window == "" {
		window = "1m"
		out.Window = window
	}
	duration := parseProviderWindowDuration(window)
	if duration <= 0 {
		duration = time.Minute
	}
	windowID := strconv.FormatInt(now.UTC().Unix()/int64(duration.Seconds()), 10)
	out.RuntimeKeys = materializeProviderRateLimitRuntimeKeys(out.RuntimeKeys, map[string]string{
		"scope":     out.Scope,
		"scope_id":  out.ScopeID,
		"metric":    metric,
		"window":    window,
		"window_id": windowID,
	})
	return out
}

func materializeProviderRateLimitRuntimeKeys(keys model.PolicyRuntimeKeys, replacements map[string]string) model.PolicyRuntimeKeys {
	out := keys
	if out.CountKey == "" {
		out.CountKey = buildBudgetRuntimeKey(out.Family, out.CountSuffix, replacements)
	}
	return out
}

func normalizeProviderRateLimitMetric(metric string) string {
	switch strings.ToLower(strings.TrimSpace(metric)) {
	case "request", "requests", "requests_total", "rpm":
		return "rpm"
	case "token", "tokens", "tokens_total", "tpm":
		return "tpm"
	default:
		return strings.ToLower(strings.TrimSpace(metric))
	}
}

func parseProviderWindowDuration(window string) time.Duration {
	window = strings.TrimSpace(strings.ToLower(window))
	switch window {
	case "1m", "60s":
		return time.Minute
	case "5m", "300s":
		return 5 * time.Minute
	case "15m", "900s":
		return 15 * time.Minute
	case "1h", "60m", "3600s":
		return time.Hour
	case "24h", "1d", "1440m", "86400s":
		return 24 * time.Hour
	default:
		d, err := time.ParseDuration(window)
		if err != nil {
			return 0
		}
		return d
	}
}
