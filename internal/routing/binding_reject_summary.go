package routing

import "sort"

// ProviderBindingRejectSummary is the per-provider RCA payload emitted by
// BindingResolver shadow/cutover paths. It keeps bounded, aggregated reason
// counts while preserving provider-local per-binding reasons for admindebug.
type ProviderBindingRejectSummary struct {
	ProviderID       string            `json:"provider_id"`
	Result           string            `json:"result"`
	Reason           string            `json:"reason,omitempty"`
	BindingReasons   map[string]string `json:"binding_reasons,omitempty"`
	ReasonCounts     map[string]int    `json:"reason_counts,omitempty"`
	RejectedBindings int               `json:"rejected_bindings,omitempty"`
}

func BindingCandidateNamesFromRejects(rejectReasons map[string]string) []string {
	if len(rejectReasons) == 0 {
		return nil
	}
	out := make([]string, 0, len(rejectReasons))
	for name := range rejectReasons {
		if name == "" {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

type BindingResolutionError struct {
	Cause   error
	Summary ProviderBindingRejectSummary
}

func (e *BindingResolutionError) Error() string {
	if e == nil || e.Cause == nil {
		return ""
	}
	return e.Cause.Error()
}

func (e *BindingResolutionError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func SummarizeProviderBindingRejects(providerID string, resolved ResolvedBinding, err error) ProviderBindingRejectSummary {
	result := "selected"
	reason := ""
	if err != nil {
		result = "reject"
		reason = bindingResolveErrorCode(err)
	}
	bindingReasons := cloneStringMap(resolved.RejectReasons)
	reasonCounts := map[string]int{}
	for _, r := range bindingReasons {
		if r == "" {
			continue
		}
		reasonCounts[r]++
	}
	if len(reasonCounts) == 0 {
		reasonCounts = nil
	}
	return ProviderBindingRejectSummary{
		ProviderID:       providerID,
		Result:           result,
		Reason:           reason,
		BindingReasons:   bindingReasons,
		ReasonCounts:     reasonCounts,
		RejectedBindings: len(bindingReasons),
	}
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
