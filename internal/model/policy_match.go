package model

// PolicyMatchSummary is the normalized, event-friendly view of the policy
// slices matched for a request. It deliberately stores only identifiers and
// counts so downstream analytics can join on policy ids without carrying the
// full runtime contract payload.
type PolicyMatchSummary struct {
	Resolved             bool     `json:"resolved,omitempty"`
	TotalCount           int      `json:"total_count,omitempty"`
	AllPolicyIDs         []string `json:"all_policy_ids,omitempty"`
	RateLimitCount       int      `json:"rate_limit_count,omitempty"`
	RateLimitPolicyIDs   []string `json:"rate_limit_policy_ids,omitempty"`
	ConcurrencyCount     int      `json:"concurrency_count,omitempty"`
	ConcurrencyPolicyIDs []string `json:"concurrency_policy_ids,omitempty"`
}

// Summary converts the cached matched policies into an event-friendly summary.
func (s PolicyMatchSet) Summary() *PolicyMatchSummary {
	if !s.Resolved {
		return nil
	}
	summary := &PolicyMatchSummary{
		Resolved:             true,
		RateLimitPolicyIDs:   policyIDsFromSlice(s.RateLimit),
		ConcurrencyPolicyIDs: policyIDsFromSlice(s.Concurrency),
	}
	summary.RateLimitCount = len(summary.RateLimitPolicyIDs)
	summary.ConcurrencyCount = len(summary.ConcurrencyPolicyIDs)
	summary.AllPolicyIDs = append(summary.AllPolicyIDs, summary.RateLimitPolicyIDs...)
	summary.AllPolicyIDs = append(summary.AllPolicyIDs, summary.ConcurrencyPolicyIDs...)
	summary.TotalCount = len(summary.AllPolicyIDs)
	return summary
}

func policyIDsFromSlice(policies []EffectivePolicy) []string {
	if len(policies) == 0 {
		return nil
	}
	ids := make([]string, 0, len(policies))
	for _, policy := range policies {
		if policy.PolicyID != "" {
			ids = append(ids, policy.PolicyID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return ids
}
