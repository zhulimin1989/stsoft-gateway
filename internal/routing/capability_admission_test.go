package routing

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestDecideBindingCapability_DynamicProviderToolsAllowed(t *testing.T) {
	binding := validProtocolBinding()
	binding.CapabilityProfiles = []string{"openai.chat_completions.tools"}
	req := model.RequestRequirement{
		RequiredFeatures: []string{model.RequestFeatureFunctionTools},
		RequiredParams:   []string{model.RequestParamTools, model.RequestParamToolChoice},
		ParamValues:      map[string]string{model.RequestParamToolChoice: "auto"},
	}
	decision := DecideBindingCapability(req, binding)
	if decision.Decision != CapabilityDecisionAllow {
		t.Fatalf("decision = %+v, want allow", decision)
	}
}

func TestDecideBindingCapability_MissingParam(t *testing.T) {
	binding := validProtocolBinding()
	binding.CapabilityProfiles = []string{"openai.chat_completions.base"}
	req := model.RequestRequirement{RequiredParams: []string{model.RequestParamTools}}
	decision := DecideBindingCapability(req, binding)
	if decision.Decision != CapabilityDecisionReject || decision.Reason != RejectBindingParamUnsupported || decision.MissingParam != model.RequestParamTools {
		t.Fatalf("decision = %+v", decision)
	}
}

func TestDecideBindingCapability_SameWireDefaultSkipsSemanticAdmission(t *testing.T) {
	binding := validProtocolBinding()
	binding.OutboundProtocol = "openai"
	binding.CapabilityProfiles = []string{"openai.chat_completions.base"}
	req := model.RequestRequirement{
		InboundProtocol:  "openai",
		RequiredParams:   []string{model.RequestParamTools},
		RequiredFeatures: []string{model.RequestFeatureFunctionTools},
	}
	decision := DecideBindingCapability(req, binding)
	if decision.Decision != CapabilityDecisionAllow || decision.Reason != CapabilityReasonSameWirePassthrough {
		t.Fatalf("decision = %+v, want same-wire allow", decision)
	}
}

func TestDecideBindingCapability_SameWireEnforceRestoresSemanticAdmission(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	binding := validProtocolBinding()
	binding.OutboundProtocol = "openai"
	binding.CapabilityProfiles = []string{"openai.chat_completions.base"}
	req := model.RequestRequirement{
		InboundProtocol:  "openai",
		RequiredParams:   []string{model.RequestParamTools},
		RequiredFeatures: []string{model.RequestFeatureFunctionTools},
	}
	decision := DecideBindingCapability(req, binding)
	if decision.Decision != CapabilityDecisionReject {
		t.Fatalf("decision = %+v, want reject under enforce", decision)
	}
}

func TestDecideBindingCapability_ParamValueUnsupported(t *testing.T) {
	binding := validProtocolBinding()
	binding.CapabilityProfiles = []string{"openai.chat_completions.tools"}
	binding.ParamConstraints = map[string][]string{model.RequestParamToolChoice: {"auto", "none"}}
	req := model.RequestRequirement{
		RequiredFeatures: []string{model.RequestFeatureFunctionTools},
		RequiredParams:   []string{model.RequestParamToolChoice},
		ParamValues:      map[string]string{model.RequestParamToolChoice: "required"},
	}
	decision := DecideBindingCapability(req, binding)
	if decision.Decision != CapabilityDecisionReject || decision.Reason != RejectParamValueNotSupported {
		t.Fatalf("decision = %+v", decision)
	}
}

func TestDecideBindingCapability_StreamToolsUnsupported(t *testing.T) {
	binding := validProtocolBinding()
	binding.CapabilityProfiles = []string{"openai.chat_completions.tools"}
	binding.SupportedFeatures = []string{model.RequestFeatureStreamingTools}
	binding.FeatureConstraints = map[string]string{model.RequestFeatureStreamingTools: "false"}
	req := model.RequestRequirement{
		RequiredFeatures:   []string{model.RequestFeatureFunctionTools, model.RequestFeatureStreamingTools},
		FeatureConstraints: map[string]string{model.RequestFeatureStreamingTools: "required"},
	}
	decision := DecideBindingCapability(req, binding)
	if decision.Decision != CapabilityDecisionReject || decision.Reason != RejectFeatureCombination {
		t.Fatalf("decision = %+v", decision)
	}
}

func TestDecideBindingCapability_StreamUsageRequiresStream(t *testing.T) {
	binding := validProtocolBinding()
	binding.CapabilityProfiles = []string{"openai.chat_completions.streaming_usage"}
	req := model.RequestRequirement{
		RequiredFeatures: []string{model.RequestFeatureStreamingUsage},
		RequiredParams:   []string{model.RequestParamStreamOptions},
		ParamValues: map[string]string{
			"stream_options.include_usage": "true",
			model.RequestParamStream:       "false",
		},
	}
	decision := DecideBindingCapability(req, binding)
	if decision.Decision != CapabilityDecisionReject || decision.Reason != RejectFeatureCombination {
		t.Fatalf("decision = %+v, want stream usage combination reject", decision)
	}
	if decision.MissingParam != model.RequestParamStream {
		t.Fatalf("MissingParam = %q, want stream", decision.MissingParam)
	}
}

func TestDecideBindingCapability_StreamUsageWithStreamAllowed(t *testing.T) {
	binding := validProtocolBinding()
	binding.CapabilityProfiles = []string{"openai.chat_completions.streaming_usage"}
	req := model.RequestRequirement{
		RequiredFeatures: []string{model.RequestFeatureStreamingUsage},
		RequiredParams:   []string{model.RequestParamStreamOptions},
		ParamValues: map[string]string{
			"stream_options.include_usage": "true",
			model.RequestParamStream:       "true",
		},
	}
	decision := DecideBindingCapability(req, binding)
	if decision.Decision != CapabilityDecisionAllow {
		t.Fatalf("decision = %+v, want allow", decision)
	}
}

func TestDecideBindingCapability_ReasoningSplitRequiresThinking(t *testing.T) {
	binding := validProtocolBinding()
	binding.CapabilityProfiles = []string{"minimax.openai_chat.thinking"}
	req := model.RequestRequirement{
		RequiredFeatures: []string{"reasoning", "reasoning_split"},
		RequiredParams:   []string{model.RequestParamReasoningSplit},
		ParamValues: map[string]string{
			model.RequestParamReasoningSplit: "true",
		},
	}
	decision := DecideBindingCapability(req, binding)
	if decision.Decision != CapabilityDecisionReject || decision.Reason != RejectFeatureCombination {
		t.Fatalf("decision = %+v, want reasoning_split combination reject", decision)
	}
	if decision.MissingParam != model.RequestParamThinking {
		t.Fatalf("MissingParam = %q, want thinking", decision.MissingParam)
	}
}

func TestDecideBindingCapability_NoContractRejectsSemanticRequirement(t *testing.T) {
	decision := DecideBindingCapability(model.RequestRequirement{RequiredParams: []string{model.RequestParamTools}}, validProtocolBinding())
	if decision.Decision != CapabilityDecisionReject || decision.Reason != RejectBindingCapabilityRequired || decision.UsedLegacy {
		t.Fatalf("decision = %+v, want explicit contract-required reject", decision)
	}
}

func TestDecideBindingCapability_NoContractAllowsPlainChat(t *testing.T) {
	decision := DecideBindingCapability(model.RequestRequirement{}, validProtocolBinding())
	if decision.Decision != CapabilityDecisionAllow || decision.UsedLegacy {
		t.Fatalf("decision = %+v, want allow without legacy", decision)
	}
}

func TestBindingCapabilityMissingPrefersPreciseEvidence(t *testing.T) {
	tests := []struct {
		name     string
		decision BindingCapabilityDecision
		want     string
	}{
		{
			name:     "missing feature",
			decision: BindingCapabilityDecision{MissingFeature: model.RequestFeatureFunctionTools, MissingParam: model.RequestParamTools},
			want:     model.RequestFeatureFunctionTools,
		},
		{
			name:     "missing param",
			decision: BindingCapabilityDecision{MissingParam: model.RequestParamToolChoice},
			want:     model.RequestParamToolChoice,
		},
		{
			name:     "invalid param",
			decision: BindingCapabilityDecision{InvalidParam: model.RequestParamReasoningEffort},
			want:     model.RequestParamReasoningEffort,
		},
		{
			name:     "invalid combination",
			decision: BindingCapabilityDecision{InvalidCombination: "combination[0].stream"},
			want:     "combination[0].stream",
		},
		{
			name:     "fallback capability",
			decision: BindingCapabilityDecision{},
			want:     "chat",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := bindingCapabilityMissing(tt.decision, "chat"); got != tt.want {
				t.Fatalf("bindingCapabilityMissing() = %q, want %q", got, tt.want)
			}
		})
	}
}
