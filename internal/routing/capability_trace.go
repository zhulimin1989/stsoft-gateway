package routing

import (
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

func recordBindingCapabilityShadow(rc *model.RequestContext, providerID string, binding ProtocolBinding, decision BindingCapabilityDecision) {
	if rc == nil {
		return
	}
	observe.RecordBindingDecisionTrace(rc, "binding_capability_shadow", decision.Decision, decision.Reason, map[string]any{
		"selected_provider":   providerID,
		"selected_binding":    binding.Name,
		"outbound_protocol":   binding.OutboundProtocol,
		"request_requirement": requestRequirementTrace(rc.RequestRequirement),
		"capability_decision": capabilityDecisionTrace(decision),
	})
}

func requestRequirementTrace(req model.RequestRequirement) map[string]any {
	return map[string]any{
		"task":                req.Task,
		"inbound_protocol":    req.InboundProtocol,
		"request_contract":    req.RequestContract,
		"output_contract":     req.OutputContract,
		"required_features":   req.RequiredFeatures,
		"required_params":     req.RequiredParams,
		"param_values":        req.ParamValues,
		"feature_constraints": req.FeatureConstraints,
	}
}

func capabilityDecisionTrace(decision BindingCapabilityDecision) map[string]any {
	return map[string]any{
		"decision":        decision.Decision,
		"reason":          decision.Reason,
		"missing_feature": decision.MissingFeature,
		"missing_param":   decision.MissingParam,
		"invalid_param":   decision.InvalidParam,
		"invalid_value":   decision.InvalidValue,
		"binding_name":    decision.BindingName,
		"used_legacy":     decision.UsedLegacy,
	}
}
