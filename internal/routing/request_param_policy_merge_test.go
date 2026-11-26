package routing

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestOutboundSpecWithRouteParamPolicy_OverlaysBindingPolicy(t *testing.T) {
	spec := &model.OutboundSpec{
		BindingName: "kimi-openai-chat",
		RequestParamPolicy: map[string]capabilityprofile.RequestParamPolicy{
			"temperature": {
				Category:         capabilityprofile.ParamPolicyCategorySampling,
				UpstreamBehavior: capabilityprofile.ParamPolicyUpstreamFixed,
				FixedValue:       "1",
				OnMismatch:       capabilityprofile.ParamPolicyActionOmitWithWarning,
			},
		},
	}
	routePolicy := map[string]capabilityprofile.RequestParamPolicy{
		"temperature": {
			Category:         capabilityprofile.ParamPolicyCategorySampling,
			UpstreamBehavior: capabilityprofile.ParamPolicyUpstreamFixed,
			FixedValue:       "0.8",
			OnMismatch:       capabilityprofile.ParamPolicyActionNormalizeWithWarning,
		},
		"top_p": {
			Category:         capabilityprofile.ParamPolicyCategorySampling,
			UpstreamBehavior: capabilityprofile.ParamPolicyUpstreamFixed,
			FixedValue:       "0.95",
			OnMismatch:       capabilityprofile.ParamPolicyActionOmitWithWarning,
		},
	}

	got := outboundSpecWithRouteParamPolicy(spec, routePolicy)
	if got == spec {
		t.Fatal("expected cloned OutboundSpec when route policy overlays")
	}
	if got.RequestParamPolicy["temperature"].FixedValue != "0.8" {
		t.Fatalf("route policy must override binding policy, got %+v", got.RequestParamPolicy["temperature"])
	}
	if got.RequestParamPolicy["top_p"].FixedValue != "0.95" {
		t.Fatalf("route policy missing from merged spec: %+v", got.RequestParamPolicy)
	}
	if spec.RequestParamPolicy["temperature"].FixedValue != "1" {
		t.Fatalf("original spec was mutated: %+v", spec.RequestParamPolicy["temperature"])
	}
}
