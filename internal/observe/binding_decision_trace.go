package observe

import "github.com/tokenplatform/gateway/internal/model"

// RecordBindingDecisionTrace appends a binding-routing DecisionTrace step to
// RequestEvent.Decision.Steps. It is the PR2 skeleton used by later shadow
// work; it never changes routing behavior and only records allow-listed,
// redacted attributes.
func RecordBindingDecisionTrace(rc *model.RequestContext, component, result, detail string, attrs map[string]any) {
	if rc == nil {
		return
	}
	if component == "" {
		component = "binding_resolver"
	}
	RecordDecision(rc, "routing", component, result, detail, model.EventPriorityDetail, sanitizeBindingTraceAttrs(attrs))
}

var bindingTraceAllowedAttrs = map[string]struct{}{
	"request_id":                         {},
	"logical_model":                      {},
	"requested_model":                    {},
	"inbound_protocol":                   {},
	"endpoint_api_type":                  {},
	"capability":                         {},
	"request_contract":                   {},
	"request_features":                   {},
	"request_requirement":                {},
	"capability_decision":                {},
	"legacy_capability_decision":         {},
	"capability_shadow_diff":             {},
	"route_candidates":                   {},
	"provider_candidates":                {},
	"binding_candidates":                 {},
	"key_candidates":                     {},
	"selected_provider":                  {},
	"selected_binding":                   {},
	"selected_key_id":                    {},
	"resolved_api_type":                  {},
	"resolved_api_type_spec_miss":        {},
	"outbound_protocol":                  {},
	"path_prefix":                        {},
	"auth_scheme":                        {},
	"translator_key":                     {},
	"adapter_key":                        {},
	"cb_scope_key_legacy":                {},
	"cb_scope_key_new":                   {},
	"reject_reasons":                     {},
	"fallback_reason_chain":              {},
	"binding_shadow_diff":                {},
	"outbound_spec_shadow_diff":          {},
	"effective_protocol_strategy":        {},
	"effective_protocol_strategy_source": {},
	"effective_max_allowed_loss":         {},
	"bridge":                             {},
	"responses_mode":                     {},
	"response_bridge":                    {},
	"translator":                         {},
	"bridge_lossy_tier":                  {},
	"degraded":                           {},
	"degradation_source":                 {},
	"reason_code":                        {},
}

var bindingShadowDiffAllowedAttrs = map[string]struct{}{
	"provider_id":     {},
	"legacy_api_type": {},
	"new_binding":     {},
	"legacy_base_url": {},
	"new_base_url":    {},
	"new_path_prefix": {},
	"legacy_auth":     {},
	"new_auth":        {},
	"diff_type":       {},
	"accepted":        {},
}

func sanitizeBindingTraceAttrs(attrs map[string]any) map[string]any {
	if len(attrs) == 0 {
		return nil
	}
	out := make(map[string]any, len(attrs))
	for k, v := range attrs {
		if _, ok := bindingTraceAllowedAttrs[k]; !ok {
			continue
		}
		if k == "binding_shadow_diff" {
			if diff := sanitizeBindingShadowDiff(v); len(diff) > 0 {
				out[k] = diff
			}
			continue
		}
		if k == "outbound_spec_shadow_diff" {
			if diff := sanitizeBindingShadowDiff(v); len(diff) > 0 {
				out[k] = diff
			}
			continue
		}
		if safe, ok := safeTraceValue(v); ok {
			out[k] = safe
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeBindingShadowDiff(value any) map[string]any {
	m, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if _, ok := bindingShadowDiffAllowedAttrs[k]; !ok {
			continue
		}
		if safe, ok := safeTraceValue(v); ok {
			out[k] = safe
		}
	}
	return out
}

func safeTraceValue(value any) (any, bool) {
	switch v := value.(type) {
	case nil:
		return nil, false
	case string:
		return v, true
	case bool:
		return v, true
	case int:
		return v, true
	case int64:
		return v, true
	case float64:
		return v, true
	case []string:
		return append([]string(nil), v...), true
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			if safe, ok := safeTraceValue(item); ok {
				out = append(out, safe)
			}
		}
		return out, true
	case map[string]string:
		out := make(map[string]string, len(v))
		for key, val := range v {
			out[key] = val
		}
		return out, true
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, val := range v {
			if safe, ok := safeTraceValue(val); ok {
				out[key] = safe
			}
		}
		return out, true
	default:
		return nil, false
	}
}
