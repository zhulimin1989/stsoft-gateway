package upstream

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestRecordRequestParamPolicyDispositions_RecordsOmitEvidenceAndForcesRewrite(t *testing.T) {
	temperature := 0.7
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		Std:             &model.StandardRequest{Temperature: &temperature},
	}
	plan := model.AttemptPlan{
		ProviderID: "moonshot",
		OutboundSpec: &model.OutboundSpec{
			BindingName:      "kimi-openai-chat",
			OutboundProtocol: "openai",
			RequestParamPolicy: map[string]capabilityprofile.RequestParamPolicy{
				"temperature": {
					Category:         capabilityprofile.ParamPolicyCategorySampling,
					UpstreamBehavior: capabilityprofile.ParamPolicyUpstreamFixed,
					FixedValue:       "1",
					OnEqual:          capabilityprofile.ParamPolicyActionOmit,
					OnMismatch:       capabilityprofile.ParamPolicyActionOmitWithWarning,
				},
			},
		},
	}

	recordRequestParamPolicyDispositions(rc, plan)

	if !rc.RequiresUpstreamBodyRewrite {
		t.Fatal("request param policy action must force standard convert path")
	}
	if len(rc.FieldDispositions) != 1 {
		t.Fatalf("FieldDispositions len=%d, want 1", len(rc.FieldDispositions))
	}
	got := rc.FieldDispositions[0]
	if got.FieldPath != "$.temperature" || got.Action != model.FieldActionOmitted || got.Param != "temperature" {
		t.Fatalf("unexpected disposition: %+v", got)
	}
	if got.BindingName != "kimi-openai-chat" || got.ProviderID != "moonshot" || got.ProtocolTo != "openai" {
		t.Fatalf("missing routing evidence: %+v", got)
	}
	if got.ClientValue != "0.7" || got.UpstreamValue != "" || got.PolicyRef != "request_param_policy.temperature" {
		t.Fatalf("missing value/policy evidence: %+v", got)
	}
	if got.RawBodyKind != "client_request" {
		t.Fatalf("missing raw body correlation kind: %+v", got)
	}
}

func TestRecordRequestParamPolicyDispositions_CompatibilityDisabledRecordsRejectEvidenceForWarningAction(t *testing.T) {
	temperature := 0.7
	disabled := false
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		Std:             &model.StandardRequest{Temperature: &temperature},
	}
	plan := model.AttemptPlan{
		ProviderID: "moonshot",
		OutboundSpec: &model.OutboundSpec{
			BindingName:       "kimi-openai-chat",
			OutboundProtocol:  "openai",
			CompatibilityMode: &capabilityprofile.CompatibilityMode{OpenAIClientDefaults: &disabled},
			RequestParamPolicy: map[string]capabilityprofile.RequestParamPolicy{
				"temperature": fixedSamplingPolicyForEvidenceTest("1"),
			},
		},
	}

	recordRequestParamPolicyDispositions(rc, plan)

	if rc.RequiresUpstreamBodyRewrite {
		t.Fatal("warning compatibility action must not force rewrite when mode is disabled")
	}
	if len(rc.FieldDispositions) != 1 {
		t.Fatalf("FieldDispositions len=%d, want 1", len(rc.FieldDispositions))
	}
	got := rc.FieldDispositions[0]
	if got.Action != model.FieldActionRejected || got.Reason != "request_param_policy_compatibility_disabled" {
		t.Fatalf("unexpected reject evidence: %+v", got)
	}
	if got.ClientValue != "0.7" || got.UpstreamValue != "0.7" {
		t.Fatalf("reject evidence must preserve client/upstream value context: %+v", got)
	}
}

func TestRecordRequestParamPolicyDispositions_RejectActionRecordsEvidenceWithoutRewrite(t *testing.T) {
	n := 2
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		Std:             &model.StandardRequest{N: &n},
	}
	plan := model.AttemptPlan{
		ProviderID: "moonshot",
		OutboundSpec: &model.OutboundSpec{
			BindingName:      "kimi-openai-chat",
			OutboundProtocol: "openai",
			RequestParamPolicy: map[string]capabilityprofile.RequestParamPolicy{
				"n": {
					Category:         capabilityprofile.ParamPolicyCategoryGenerationCount,
					UpstreamBehavior: capabilityprofile.ParamPolicyUpstreamFixed,
					FixedValue:       "1",
					OnEqual:          capabilityprofile.ParamPolicyActionOmit,
					OnMismatch:       capabilityprofile.ParamPolicyActionReject,
				},
			},
		},
	}

	recordRequestParamPolicyDispositions(rc, plan)

	if rc.RequiresUpstreamBodyRewrite {
		t.Fatal("reject action must not mark request as rewriteable")
	}
	if len(rc.FieldDispositions) != 1 {
		t.Fatalf("FieldDispositions len=%d, want 1", len(rc.FieldDispositions))
	}
	got := rc.FieldDispositions[0]
	if got.FieldPath != "$.n" || got.Action != model.FieldActionRejected || got.Reason != "request_param_policy" {
		t.Fatalf("unexpected reject evidence: %+v", got)
	}
}

func fixedSamplingPolicyForEvidenceTest(fixed string) capabilityprofile.RequestParamPolicy {
	return capabilityprofile.RequestParamPolicy{
		Category:         capabilityprofile.ParamPolicyCategorySampling,
		UpstreamBehavior: capabilityprofile.ParamPolicyUpstreamFixed,
		FixedValue:       fixed,
		OnEqual:          capabilityprofile.ParamPolicyActionOmit,
		OnMismatch:       capabilityprofile.ParamPolicyActionOmitWithWarning,
	}
}
