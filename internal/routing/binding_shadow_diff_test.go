package routing

import (
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestBuildBindingShadowDiff_NoMismatch(t *testing.T) {
	legacy := model.AttemptPlan{ProviderID: "zhipu", ResolvedApiType: "glm", BaseURL: "https://open.bigmodel.cn", AuthType: "bearer"}
	resolved := ResolvedBinding{Binding: validProtocolBinding()}
	diff, mismatch := BuildBindingShadowDiff("zhipu", legacy, resolved, nil)
	if mismatch {
		t.Fatalf("unexpected mismatch diff: %+v", diff)
	}
}

func TestBuildBindingShadowDiff_ResolvedAPITypeMismatch(t *testing.T) {
	legacy := model.AttemptPlan{ProviderID: "zhipu", ResolvedApiType: "openai", BaseURL: "https://open.bigmodel.cn", AuthType: "bearer"}
	resolved := ResolvedBinding{Binding: validProtocolBinding()}
	diff, mismatch := BuildBindingShadowDiff("zhipu", legacy, resolved, nil)
	if !mismatch || diff.DiffType != "resolved_api_type_diff" {
		t.Fatalf("expected resolved_api_type_diff, got mismatch=%v diff=%+v", mismatch, diff)
	}
	if diff.NewBinding != "openai-chat-to-glm" || diff.LegacyAPIType != "openai" {
		t.Fatalf("diff fields missing: %+v", diff)
	}
}

func TestBuildBindingShadowDiff_ResolverErrorMismatch(t *testing.T) {
	legacy := model.AttemptPlan{ProviderID: "zhipu", ResolvedApiType: "glm", BaseURL: "https://open.bigmodel.cn", AuthType: "bearer"}
	resolved := ResolvedBinding{RejectReasons: map[string]string{"glm": "protocol_denied"}}
	diff, mismatch := BuildBindingShadowDiff("zhipu", legacy, resolved, errors.New("binding_not_available"))
	if !mismatch || diff.DiffType != "binding_not_available" {
		t.Fatalf("expected binding_not_available, got mismatch=%v diff=%+v", mismatch, diff)
	}
	if diff.RejectSummary["glm"] != "protocol_denied" {
		t.Fatalf("reject summary missing: %+v", diff)
	}
}

func TestRecordBindingShadowDiff_AppendsTraceOnMismatch(t *testing.T) {
	rc := model.NewRequestContext(1000)
	defer model.ReleaseRequestContext(rc)
	legacy := model.AttemptPlan{ProviderID: "zhipu", ResolvedApiType: "openai", BaseURL: "https://open.bigmodel.cn", AuthType: "bearer"}
	resolved := ResolvedBinding{Binding: validProtocolBinding()}

	RecordBindingShadowDiff(rc, "zhipu", legacy, resolved, nil)
	if len(rc.EventDecisionSteps) != 1 {
		t.Fatalf("expected one decision step, got %d", len(rc.EventDecisionSteps))
	}
	step := rc.EventDecisionSteps[0]
	if step.Component != "binding_shadow_diff" || step.Result != "mismatch" || step.Detail != "resolved_api_type_diff" {
		t.Fatalf("unexpected step: %+v", step)
	}
	diff, ok := step.Attributes["binding_shadow_diff"].(map[string]any)
	if !ok {
		t.Fatalf("missing binding_shadow_diff: %#v", step.Attributes)
	}
	if diff["legacy_api_type"] != "openai" || diff["new_binding"] != "openai-chat-to-glm" {
		t.Fatalf("diff attrs mismatch: %#v", diff)
	}
}

func TestRecordBindingShadowDiff_NoTraceOnMatch(t *testing.T) {
	rc := model.NewRequestContext(1000)
	defer model.ReleaseRequestContext(rc)
	legacy := model.AttemptPlan{ProviderID: "zhipu", ResolvedApiType: "glm", BaseURL: "https://open.bigmodel.cn", AuthType: "bearer"}
	resolved := ResolvedBinding{Binding: validProtocolBinding()}

	RecordBindingShadowDiff(rc, "zhipu", legacy, resolved, nil)
	if len(rc.EventDecisionSteps) != 0 {
		t.Fatalf("match should not emit diff trace: %+v", rc.EventDecisionSteps)
	}
}
