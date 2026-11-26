package conformance

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/routing"
)

func TestCapabilityAdmissionFixtures(t *testing.T) {
	paths := []string{
		"testdata/admission_openai_tools_allowed.json",
		"testdata/admission_tool_choice_value_reject.json",
		"testdata/admission_stream_usage_requires_stream.json",
		"testdata/admission_minimax_reasoning_split_requires_thinking.json",
		"testdata/admission_translator_feature_reject.json",
		"testdata/admission_anthropic_parallel_tool_calls_requires_profile.json",
		"testdata/admission_minimax_m3_stream_only_allowed.json",
		"testdata/admission_minimax_m3_stream_options_reject.json",
		"testdata/admission_minimax_m3_response_format_reject.json",
		"testdata/admission_minimax_m3_streaming_tools_allowed.json",
		"testdata/admission_minimax_m3_reasoning_effort_reject.json",
		"testdata/admission_minimax_m27_stream_only_allowed.json",
		"testdata/admission_minimax_m27_stream_options_reject.json",
		"testdata/admission_minimax_m27_response_format_reject.json",
		"testdata/admission_minimax_m27_streaming_tools_allowed.json",
		"testdata/admission_minimax_m27_highspeed_streaming_tools_allowed.json",
		"testdata/admission_minimax_m27_reasoning_effort_reject.json",
		"testdata/admission_minimax_m25_tools_reject.json",
		"testdata/admission_minimax_m21_tools_reject.json",
		"testdata/admission_minimax_m2_tools_reject.json",
		"testdata/admission_kimi_tools_allowed.json",
		"testdata/admission_kimi_streaming_tools_allowed.json",
		"testdata/admission_glm_tools_allowed.json",
		"testdata/admission_glm_51_streaming_tools_allowed.json",
		"testdata/admission_glm_5_streaming_tools_allowed.json",
		"testdata/admission_glm_4x_streaming_tools_allowed.json",
		"testdata/admission_kimi_tools_requires_profile.json",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			fixture := loadFixtureForTest(t, path)
			decision := routing.DecideBindingCapability(
				fixture.Admission.Requirement,
				routingBindingFromFixture(fixture.Admission.Binding),
			)
			if decision.Decision != fixture.Admission.ExpectedDecision {
				t.Fatalf("decision=%+v, want decision %q", decision, fixture.Admission.ExpectedDecision)
			}
			if fixture.Admission.ExpectedReason != "" && decision.Reason != fixture.Admission.ExpectedReason {
				t.Fatalf("reason=%q, want %q; decision=%+v", decision.Reason, fixture.Admission.ExpectedReason, decision)
			}
			if fixture.Admission.ExpectedParam != "" && decision.MissingParam != fixture.Admission.ExpectedParam && decision.InvalidParam != fixture.Admission.ExpectedParam {
				t.Fatalf("param missing/invalid=(%q,%q), want %q; decision=%+v", decision.MissingParam, decision.InvalidParam, fixture.Admission.ExpectedParam, decision)
			}
			if fixture.Admission.ExpectedFeature != "" && decision.MissingFeature != fixture.Admission.ExpectedFeature {
				t.Fatalf("feature=%q, want %q; decision=%+v", decision.MissingFeature, fixture.Admission.ExpectedFeature, decision)
			}
		})
	}
}

func TestFixtureValidator_CoversCapabilityAdmissionFixtures(t *testing.T) {
	result := ValidateFixtureDir("testdata", ValidationOptions{
		RequireFixtures:   true,
		RequiredProviders: []string{"openai", "minimax", "moonshot", "zhipu"},
		RequiredScenarios: []string{"admission_allow", "admission_value_reject", "admission_combination_reject", "admission_translator_reject", "admission_param_reject", "admission_feature_reject"},
	})
	if len(result.Failures) != 0 {
		t.Fatalf("fixture validation failures: %v", result.Failures)
	}
}

func routingBindingFromFixture(binding AdmissionBinding) routing.ProtocolBinding {
	return routing.ProtocolBinding{
		Name:                   binding.Name,
		OutboundProtocol:       binding.OutboundProtocol,
		TranslatorKey:          binding.TranslatorKey,
		CapabilityProfiles:     binding.CapabilityProfiles,
		SupportedFeatures:      binding.SupportedFeatures,
		UnsupportedFeatures:    binding.UnsupportedFeatures,
		SupportedParams:        binding.SupportedParams,
		UnsupportedParams:      binding.UnsupportedParams,
		ParamConstraints:       binding.ParamConstraints,
		FeatureConstraints:     binding.FeatureConstraints,
		CombinationConstraints: binding.CombinationConstraints,
		RequestFields:          binding.RequestFields,
		ResponseFields:         binding.ResponseFields,
	}
}
