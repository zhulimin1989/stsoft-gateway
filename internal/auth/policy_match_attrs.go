package auth

import "github.com/tokenplatform/gateway/internal/model"

func withMatchedPolicyAttrs(rc *model.RequestContext, attrs map[string]any) map[string]any {
	if rc == nil {
		return attrs
	}
	summary := rc.MatchedPolicies.Summary()
	if summary == nil {
		return attrs
	}
	if attrs == nil {
		attrs = make(map[string]any, 6)
	}
	attrs["matched_policy_total"] = summary.TotalCount
	attrs["matched_policy_ids"] = append([]string(nil), summary.AllPolicyIDs...)
	attrs["matched_rate_limit_policy_ids"] = append([]string(nil), summary.RateLimitPolicyIDs...)
	attrs["matched_concurrency_policy_ids"] = append([]string(nil), summary.ConcurrencyPolicyIDs...)
	return attrs
}
