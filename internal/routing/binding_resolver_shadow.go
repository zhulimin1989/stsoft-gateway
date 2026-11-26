package routing

import (
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

func RecordBindingResolverShadow(rc *model.RequestContext, providerID string, input BindingResolveInput, resolved ResolvedBinding, err error) {
	result := "selected"
	detail := "binding_selected"
	metricResult := "match"
	if err != nil {
		result = "reject"
		detail = bindingResolveErrorCode(err)
		metricResult = "reject"
	}
	observe.RecordBindingShadow(providerID, metricResult, "", false)

	attrs := map[string]any{
		"selected_provider":  providerID,
		"inbound_protocol":   input.InboundProtocol,
		"capability":         input.Capability,
		"request_contract":   input.RequestContract,
		"logical_model":      input.LogicalModel,
		"reject_reasons":     resolved.RejectReasons,
		"binding_candidates": bindingCandidateNames(resolved),
		"outbound_protocol":  resolved.Binding.OutboundProtocol,
		"path_prefix":        resolved.Binding.PathPrefix,
		"auth_scheme":        resolved.Binding.AuthScheme,
		"translator_key":     resolved.Binding.TranslatorKey,
		"resolved_api_type":  resolved.Binding.CompatAPIType,
	}
	if resolved.Binding.Name != "" {
		attrs["selected_binding"] = resolved.Binding.Name
	}
	observe.RecordBindingDecisionTrace(rc, "binding_resolver_shadow", result, detail, attrs)
}

func bindingResolveErrorCode(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	switch {
	case strings.Contains(s, "ambiguous_binding"):
		return "ambiguous_binding"
	case strings.Contains(s, "binding_not_available"):
		return "binding_not_available"
	default:
		return "binding_resolver_error"
	}
}

func bindingCandidateNames(resolved ResolvedBinding) []string {
	if resolved.Binding.Name == "" {
		return BindingCandidateNamesFromRejects(resolved.RejectReasons)
	}
	return []string{resolved.Binding.Name}
}
