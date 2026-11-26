package routing

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestOutboundSpecShadowDiff_NoDiffForExpectedPlan(t *testing.T) {
	plan := model.AttemptPlan{
		ProviderID:      "zhipu",
		BaseURL:         "https://open.bigmodel.cn",
		ResolvedBaseURL: "https://open.bigmodel.cn",
		ResolvedApiType: "glm_coding",
		AuthType:        "bearer",
		UpstreamModel:   "glm-4",
		OutboundSpec:    &model.OutboundSpec{BindingName: "legacy_api_type:glm_coding", OutboundProtocol: "glm", PathPrefix: "/api/coding/paas/v4", AuthScheme: "bearer"},
	}
	if diff := outboundSpecShadowDiff(plan); len(diff) != 0 {
		t.Fatalf("unexpected diff: %#v", diff)
	}
}

func TestOutboundSpecShadowDiff_DetectsAuthMismatch(t *testing.T) {
	plan := model.AttemptPlan{
		ProviderID:      "anthropic",
		BaseURL:         "https://api.anthropic.com",
		ResolvedApiType: "anthropic",
		AuthType:        "bearer",
		OutboundSpec:    &model.OutboundSpec{BindingName: "legacy_api_type:anthropic", OutboundProtocol: "anthropic", AuthScheme: "x-api-key"},
	}
	diff := outboundSpecShadowDiff(plan)
	if diff["diff_type"] != "auth_scheme" {
		t.Fatalf("diff_type=%q, want auth_scheme (diff=%#v)", diff["diff_type"], diff)
	}
	if diff["legacy_auth"] != "bearer" || diff["new_auth"] != "x-api-key" {
		t.Fatalf("auth fields missing: %#v", diff)
	}
}

func TestOutboundSpecShadowDiff_DetectsPrefixFoldedIntoBaseURL(t *testing.T) {
	plan := model.AttemptPlan{
		ProviderID:      "zhipu",
		BaseURL:         "https://open.bigmodel.cn/api/paas/v4",
		ResolvedApiType: "glm",
		AuthType:        "bearer",
		OutboundSpec:    &model.OutboundSpec{BindingName: "legacy_api_type:glm", OutboundProtocol: "glm", PathPrefix: "/api/paas/v4", AuthScheme: "bearer"},
	}
	diff := outboundSpecShadowDiff(plan)
	if diff["diff_type"] != "path_prefix" {
		t.Fatalf("diff_type=%q, want path_prefix (diff=%#v)", diff["diff_type"], diff)
	}
}

func TestRecordOutboundSpecShadowDiff_AppendsDecisionStepOnMismatch(t *testing.T) {
	rc := model.NewRequestContext(1000)
	defer model.ReleaseRequestContext(rc)
	plan := model.AttemptPlan{
		ProviderID:      "zhipu",
		KeyID:           "key-safe",
		BaseURL:         "https://open.bigmodel.cn/api/paas/v4",
		ResolvedApiType: "glm",
		AuthType:        "bearer",
		OutboundSpec:    &model.OutboundSpec{BindingName: "legacy_api_type:glm", OutboundProtocol: "glm", PathPrefix: "/api/paas/v4", AuthScheme: "bearer"},
	}

	recordOutboundSpecShadowDiff(rc, plan)
	if len(rc.EventDecisionSteps) != 1 {
		t.Fatalf("expected one decision step, got %d", len(rc.EventDecisionSteps))
	}
	step := rc.EventDecisionSteps[0]
	if step.Component != "outbound_spec_shadow" || step.Result != "mismatch" || step.Detail != "path_prefix" {
		t.Fatalf("unexpected step: %+v", step)
	}
	diff, ok := step.Attributes["outbound_spec_shadow_diff"].(map[string]any)
	if !ok {
		t.Fatalf("missing outbound_spec_shadow_diff: %#v", step.Attributes)
	}
	if diff["new_path_prefix"] != "/api/paas/v4" || diff["legacy_base_url"] != "https://open.bigmodel.cn/api/paas/v4" {
		t.Fatalf("unexpected diff attrs: %#v", diff)
	}
}
