package model

// PolicyGateResult is the structured outcome emitted by UnifiedPolicyGate for
// this request. It captures which policy-control components actually ran and
// which one, if any, rejected the request.
type PolicyGateResult struct {
	Executed           bool                        `json:"executed,omitempty"`
	Decision           string                      `json:"decision,omitempty"`
	CheckedComponents  []string                    `json:"checked_components,omitempty"`
	FailedComponent    string                      `json:"failed_component,omitempty"`
	MatchedPolicyTotal int                         `json:"matched_policy_total,omitempty"`
	Components         []PolicyGateComponentResult `json:"components,omitempty"`
}

type PolicyGateComponentResult struct {
	Component        string   `json:"component"`
	Checker          string   `json:"checker,omitempty"`
	Decision         string   `json:"decision,omitempty"`
	PolicyIDs        []string `json:"policy_ids,omitempty"`
	LeaseDelta       int      `json:"lease_delta,omitempty"`
	ReservationDelta int      `json:"reservation_delta,omitempty"`
	MaxTokensBefore  int      `json:"max_tokens_before,omitempty"`
	MaxTokensAfter   int      `json:"max_tokens_after,omitempty"`
	EstimatedTotal   int      `json:"estimated_total,omitempty"`
}

func (r PolicyGateResult) Clone() *PolicyGateResult {
	if !r.Executed && r.Decision == "" && len(r.CheckedComponents) == 0 && r.FailedComponent == "" && r.MatchedPolicyTotal == 0 && len(r.Components) == 0 {
		return nil
	}
	out := r
	out.CheckedComponents = append([]string(nil), r.CheckedComponents...)
	if len(r.Components) > 0 {
		out.Components = make([]PolicyGateComponentResult, len(r.Components))
		copy(out.Components, r.Components)
		for i := range out.Components {
			out.Components[i].PolicyIDs = append([]string(nil), r.Components[i].PolicyIDs...)
		}
	}
	return &out
}
