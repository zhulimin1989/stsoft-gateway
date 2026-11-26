package routing

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestRecordResolvedAPITypeMissGuard_AppendsDecisionStepOnMiss(t *testing.T) {
	rc := model.NewRequestContext(1000)
	defer model.ReleaseRequestContext(rc)
	plan := model.AttemptPlan{ProviderID: "zhipu", KeyID: "key-safe", ResolvedApiType: "glm_typo"}

	recordResolvedAPITypeMissGuard(rc, plan)
	if len(rc.EventDecisionSteps) != 1 {
		t.Fatalf("expected one decision step, got %d", len(rc.EventDecisionSteps))
	}
	step := rc.EventDecisionSteps[0]
	if step.Component != "resolved_api_type_guard" || step.Result != "miss" || step.Detail != "resolved_api_type_spec_miss" {
		t.Fatalf("unexpected step: %+v", step)
	}
	if step.Attributes["resolved_api_type"] != "glm_typo" || step.Attributes["resolved_api_type_spec_miss"] != true {
		t.Fatalf("missing miss attrs: %#v", step.Attributes)
	}
}

func TestRecordResolvedAPITypeMissGuard_NoStepForRegisteredAPIType(t *testing.T) {
	rc := model.NewRequestContext(1000)
	defer model.ReleaseRequestContext(rc)
	plan := model.AttemptPlan{ProviderID: "zhipu", KeyID: "key-safe", ResolvedApiType: "glm"}

	recordResolvedAPITypeMissGuard(rc, plan)
	if len(rc.EventDecisionSteps) != 0 {
		t.Fatalf("registered api_type should not emit miss step: %+v", rc.EventDecisionSteps)
	}
}
