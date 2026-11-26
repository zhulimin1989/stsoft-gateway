package capabilityprofile

const (
	ParamPolicyCategorySampling        = "sampling"
	ParamPolicyCategoryGenerationCount = "generation_count"
	ParamPolicyCategorySemantic        = "semantic"
	ParamPolicyCategoryContent         = "content"
	ParamPolicyCategoryObservability   = "observability"

	ParamPolicyUpstreamFixed = "fixed"
	ParamPolicyUpstreamEnum  = "enum"

	ParamPolicyActionPreserve             = "preserve"
	ParamPolicyActionOmit                 = "omit"
	ParamPolicyActionOmitWithWarning      = "omit_with_warning"
	ParamPolicyActionNormalize            = "normalize"
	ParamPolicyActionNormalizeWithWarning = "normalize_with_warning"
	ParamPolicyActionReject               = "reject"
)

// RequestParamPolicy describes model/binding-scoped client parameter
// compatibility rules, e.g. Kimi K2.6 fixed sampling params.
type RequestParamPolicy struct {
	Category         string   `json:"category,omitempty"`
	UpstreamBehavior string   `json:"upstream_behavior,omitempty"`
	FixedValue       string   `json:"fixed_value,omitempty"`
	AllowedValues    []string `json:"allowed_values,omitempty"`
	OnEqual          string   `json:"on_equal,omitempty"`
	OnMismatch       string   `json:"on_mismatch,omitempty"`
}

func IsParamPolicyAction(action string) bool {
	switch action {
	case "",
		ParamPolicyActionPreserve,
		ParamPolicyActionOmit,
		ParamPolicyActionOmitWithWarning,
		ParamPolicyActionNormalize,
		ParamPolicyActionNormalizeWithWarning,
		ParamPolicyActionReject:
		return true
	default:
		return false
	}
}

func RegisteredParamPolicyActions() []string {
	return []string{
		ParamPolicyActionPreserve,
		ParamPolicyActionOmit,
		ParamPolicyActionOmitWithWarning,
		ParamPolicyActionNormalize,
		ParamPolicyActionNormalizeWithWarning,
		ParamPolicyActionReject,
	}
}

func IsParamPolicyCategory(category string) bool {
	switch category {
	case "",
		ParamPolicyCategorySampling,
		ParamPolicyCategoryGenerationCount,
		ParamPolicyCategorySemantic,
		ParamPolicyCategoryContent,
		ParamPolicyCategoryObservability:
		return true
	default:
		return false
	}
}

func RegisteredParamPolicyCategories() []string {
	return []string{
		ParamPolicyCategorySampling,
		ParamPolicyCategoryGenerationCount,
		ParamPolicyCategorySemantic,
		ParamPolicyCategoryContent,
		ParamPolicyCategoryObservability,
	}
}

func IsParamPolicyUpstreamBehavior(behavior string) bool {
	switch behavior {
	case "", ParamPolicyUpstreamFixed, ParamPolicyUpstreamEnum:
		return true
	default:
		return false
	}
}

func RegisteredParamPolicyUpstreamBehaviors() []string {
	return []string{
		ParamPolicyUpstreamFixed,
		ParamPolicyUpstreamEnum,
	}
}
