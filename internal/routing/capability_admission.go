package routing

import (
	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/passthrough"
)

const (
	CapabilityDecisionAllow          = "allow"
	CapabilityDecisionLegacyFallback = "legacy_fallback"
	CapabilityDecisionReject         = "reject"

	RejectBindingFeatureNotSupported   = "binding_feature_not_supported"
	RejectBindingParamUnsupported      = "binding_param_unsupported"
	RejectParamValueNotSupported       = "param_value_not_supported"
	RejectFeatureCombination           = "feature_combination_not_supported"
	RejectCapabilityProfileInvalid     = "capability_profile_invalid"
	RejectAdapterFeatureNotImplemented = "adapter_feature_not_implemented"
	RejectBindingCapabilityRequired    = "binding_capability_contract_required"

	CapabilityReasonSameWirePassthrough = "same_wire_passthrough"
)

// BindingCapabilityDecision is the shadow decision for request semantics vs a
// resolved binding capability contract. It is diagnostic only until the
// planner enforces binding-aware admission.
type BindingCapabilityDecision struct {
	Decision           string
	Reason             string
	MissingFeature     string
	MissingParam       string
	InvalidParam       string
	InvalidValue       string
	InvalidCombination string
	BindingName        string
	UsedLegacy         bool
}

func DecideBindingCapability(req model.RequestRequirement, binding ProtocolBinding) BindingCapabilityDecision {
	decision := BindingCapabilityDecision{Decision: CapabilityDecisionAllow, BindingName: binding.Name}
	if passthrough.SameWireCapabilityAdmissionDisabled(req.InboundProtocol, binding.OutboundProtocol) {
		decision.Reason = CapabilityReasonSameWirePassthrough
		return decision
	}
	if !bindingHasCapabilityContract(binding) {
		if requirementNeedsCapabilityContract(req) {
			decision.Decision = CapabilityDecisionReject
			decision.Reason = RejectBindingCapabilityRequired
			if len(req.RequiredFeatures) > 0 {
				decision.MissingFeature = req.RequiredFeatures[0]
			}
			if len(req.RequiredParams) > 0 {
				decision.MissingParam = req.RequiredParams[0]
			}
		}
		return decision
	}
	effective, err := EffectiveBindingCapability(binding)
	if err != nil {
		decision.Decision = CapabilityDecisionReject
		decision.Reason = RejectCapabilityProfileInvalid
		return decision
	}
	features := setOf(effective.SupportedFeatures)
	params := setOf(effective.SupportedParams)
	for _, feature := range req.RequiredFeatures {
		if _, ok := features[feature]; !ok {
			decision.Decision = CapabilityDecisionReject
			decision.Reason = RejectBindingFeatureNotSupported
			decision.MissingFeature = feature
			return decision
		}
		// Adapter/Translator capability layer (design §7.4 / Task 6): the
		// binding may declare a feature, but the converter code that actually
		// transforms the body must implement it too. Server-side features
		// (mcp_tools / web_search) can't be done by a body-level translator —
		// reject explicitly rather than silently forwarding a request the
		// adapter will mangle.
		if !bindingspec.AdapterImplementsFeature(binding.TranslatorKey, feature) {
			decision.Decision = CapabilityDecisionReject
			decision.Reason = RejectAdapterFeatureNotImplemented
			decision.MissingFeature = feature
			return decision
		}
	}
	for _, param := range req.RequiredParams {
		if _, ok := params[param]; !ok {
			decision.Decision = CapabilityDecisionReject
			decision.Reason = RejectBindingParamUnsupported
			decision.MissingParam = param
			return decision
		}
	}
	for param, value := range req.ParamValues {
		allowed := effective.ParamConstraints[param]
		if len(allowed) == 0 || value == "" {
			continue
		}
		if !contains(allowed, value) {
			decision.Decision = CapabilityDecisionReject
			decision.Reason = RejectParamValueNotSupported
			decision.InvalidParam = param
			decision.InvalidValue = value
			return decision
		}
	}
	for feature, required := range req.FeatureConstraints {
		constraint := effective.FeatureConstraints[feature]
		if required == "required" && constraint == "false" {
			decision.Decision = CapabilityDecisionReject
			decision.Reason = RejectFeatureCombination
			decision.MissingFeature = feature
			return decision
		}
	}
	for i, constraint := range effective.CombinationConstraints {
		if !combinationWhenMatches(req, constraint.When) {
			continue
		}
		for field, expected := range constraint.Requires {
			if !requirementFieldMatches(req, field, expected) {
				decision.Decision = CapabilityDecisionReject
				decision.Reason = RejectFeatureCombination
				decision.InvalidCombination = combinationID(i, field, expected)
				decision.MissingParam = field
				return decision
			}
		}
		for field, forbidden := range constraint.Conflicts {
			if requirementFieldMatches(req, field, forbidden) {
				decision.Decision = CapabilityDecisionReject
				decision.Reason = RejectFeatureCombination
				decision.InvalidCombination = combinationID(i, field, forbidden)
				decision.InvalidParam = field
				decision.InvalidValue = forbidden
				return decision
			}
		}
	}
	return decision
}

func requirementNeedsCapabilityContract(req model.RequestRequirement) bool {
	return len(req.RequiredFeatures) > 0 ||
		len(req.RequiredParams) > 0 ||
		len(req.ParamValues) > 0 ||
		len(req.FeatureConstraints) > 0
}

func bindingHasCapabilityContract(binding ProtocolBinding) bool {
	return len(binding.CapabilityProfiles) > 0 ||
		len(binding.SupportedFeatures) > 0 ||
		len(binding.UnsupportedFeatures) > 0 ||
		len(binding.SupportedParams) > 0 ||
		len(binding.UnsupportedParams) > 0 ||
		len(binding.ParamConstraints) > 0 ||
		len(binding.FeatureConstraints) > 0 ||
		len(binding.CombinationConstraints) > 0 ||
		len(binding.RequestFields) > 0 ||
		len(binding.ResponseFields) > 0
}

func EffectiveBindingCapability(binding ProtocolBinding) (capabilityprofile.EffectiveCapability, error) {
	return capabilityprofile.Merge(binding.CapabilityProfiles, capabilityprofile.Contract{
		SupportedFeatures:      binding.SupportedFeatures,
		UnsupportedFeatures:    binding.UnsupportedFeatures,
		SupportedParams:        binding.SupportedParams,
		UnsupportedParams:      binding.UnsupportedParams,
		ParamConstraints:       binding.ParamConstraints,
		FeatureConstraints:     binding.FeatureConstraints,
		CombinationConstraints: binding.CombinationConstraints,
		RequestParamPolicy:     binding.RequestParamPolicy,
		RequestFields:          binding.RequestFields,
		ResponseFields:         binding.ResponseFields,
	})
}

func combinationWhenMatches(req model.RequestRequirement, when map[string]string) bool {
	for field, expected := range when {
		if !requirementFieldMatches(req, field, expected) {
			return false
		}
	}
	return len(when) > 0
}

func requirementFieldMatches(req model.RequestRequirement, field, expected string) bool {
	if field == "" || expected == "" {
		return false
	}
	present := contains(req.RequiredParams, field)
	value := ""
	if req.ParamValues != nil {
		value = req.ParamValues[field]
	}
	switch expected {
	case "present":
		return present || value != ""
	case "absent":
		return !present && value == ""
	default:
		return value == expected
	}
}

func combinationID(index int, field, value string) string {
	return field + "=" + value
}

func setOf(items []string) map[string]struct{} {
	out := make(map[string]struct{}, len(items))
	for _, item := range items {
		if item != "" {
			out[item] = struct{}{}
		}
	}
	return out
}

func contains(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
