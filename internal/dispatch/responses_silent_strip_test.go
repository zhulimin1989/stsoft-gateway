package dispatch

import (
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// /v1/responses → Compatible binding behavior:
//
//	stateful fields present  → 400 responses_native_required + decision step
//	no stateful fields       → pass, no decision step
//	Native binding (any std) → pass, no decision step
//
// The decision step records WHICH fields drove the rejection so SRE
// dashboards / RCA can answer "which clients are routing stateful
// Responses calls to non-Native bindings?". 2026-05-26: prior
// GATEWAY_RESPONSES_COMPATIBLE_STRICT env removed — reject is now the
// only behavior (silent strip was misleading clients into thinking
// server-side state resumed when it didn't).

func findRejectDecisionStep(rc *model.RequestContext) *model.RequestEventDecisionStep {
	for i := range rc.EventDecisionSteps {
		s := &rc.EventDecisionSteps[i]
		if s.Stage == "dispatch" &&
			s.Component == "responses_contract" &&
			s.StepCode == "compatible_stateful_rejected" {
			return s
		}
	}
	return nil
}

func TestEnforceResponsesContract_Compatible_StatefulFields_RejectsWithDecisionStep(t *testing.T) {
	storeTrue := true
	rc := &model.RequestContext{
		RequestID:        "req-1",
		ResponseContract: model.ResponseContractResponses,
		ResponsesMode:    model.ResponsesModeCompatible,
		Std: &model.StandardRequest{
			PreviousResponseID: "resp_abc",
			Store:              &storeTrue,
			Truncation:         "auto",
		},
	}
	plan := model.AttemptPlan{ResolvedApiType: "openai", ProviderID: "openai", ResponsesMode: model.ResponsesModeForApiType("openai")}

	err := enforceResponsesContract(rc, plan)
	if err == nil {
		t.Fatal("Compatible binding with stateful fields must 400 responses_native_required")
	}
	if err.Code != "responses_native_required" {
		t.Errorf("error code: got %q want responses_native_required", err.Code)
	}
	if err.HTTPStatus != 400 {
		t.Errorf("http status: got %d want 400", err.HTTPStatus)
	}

	step := findRejectDecisionStep(rc)
	if step == nil {
		t.Fatal("rejection must record decision step for RCA visibility")
	}
	if step.Result != "reject" {
		t.Errorf("step.Result: want reject, got %q", step.Result)
	}
	if step.Priority != model.EventPriorityCritical {
		t.Errorf("step.Priority: want critical, got %v", step.Priority)
	}
	dropped, ok := step.Attributes["rejected_fields"].([]string)
	if !ok {
		t.Fatalf("rejected_fields must be []string, got %T", step.Attributes["rejected_fields"])
	}
	want := []string{"previous_response_id", "store", "truncation"}
	if !reflect.DeepEqual(dropped, want) {
		t.Errorf("rejected_fields: want %v, got %v", want, dropped)
	}
	if step.Attributes["resolved_api_type"] != "openai" {
		t.Errorf("resolved_api_type: want openai, got %v", step.Attributes["resolved_api_type"])
	}
	if step.Attributes["provider_id"] != "openai" {
		t.Errorf("provider_id: want openai, got %v", step.Attributes["provider_id"])
	}
}

func TestEnforceResponsesContract_Compatible_NoStatefulFields_NoDecisionStep(t *testing.T) {
	rc := &model.RequestContext{
		RequestID:        "req-1",
		ResponseContract: model.ResponseContractResponses,
		ResponsesMode:    model.ResponsesModeCompatible,
		Std:              &model.StandardRequest{Model: "gpt-4o"},
	}
	plan := model.AttemptPlan{ResolvedApiType: "openai", ResponsesMode: model.ResponsesModeForApiType("openai")}

	if err := enforceResponsesContract(rc, plan); err != nil {
		t.Fatalf("stateless Compatible must pass; got %v", err)
	}
	if step := findRejectDecisionStep(rc); step != nil {
		t.Errorf("no decision step expected for stateless request; got %+v", step)
	}
}

func TestEnforceResponsesContract_Native_StatefulFields_NoDecisionStep(t *testing.T) {
	// Native binding passes stateful fields through to upstream
	// untouched — no rejection, no telemetry noise.
	rc := &model.RequestContext{
		RequestID:        "req-1",
		ResponseContract: model.ResponseContractResponses,
		ResponsesMode:    model.ResponsesModeCompatible, // decoder default
		Std: &model.StandardRequest{
			PreviousResponseID: "resp_abc",
			Reasoning:          &model.Reasoning{Effort: "high"},
		},
	}
	plan := model.AttemptPlan{ResolvedApiType: "openai_responses", ResponsesMode: model.ResponsesModeForApiType("openai_responses")}

	if err := enforceResponsesContract(rc, plan); err != nil {
		t.Fatalf("native binding accepts stateful fields; got %v", err)
	}
	if step := findRejectDecisionStep(rc); step != nil {
		t.Errorf("native binding should NOT emit decision step; got %+v", step)
	}
}

func TestEnforceResponsesContract_Compatible_PartialStateful_OnlyListsActualFields(t *testing.T) {
	// Only previous_response_id is set — rejected_fields must list
	// exactly that, not all three. Dashboards depend on this attribution.
	rc := &model.RequestContext{
		RequestID:        "req-1",
		ResponseContract: model.ResponseContractResponses,
		ResponsesMode:    model.ResponsesModeCompatible,
		Std: &model.StandardRequest{
			PreviousResponseID: "resp_abc",
		},
	}
	plan := model.AttemptPlan{ResolvedApiType: "openai", ResponsesMode: model.ResponsesModeForApiType("openai")}

	if err := enforceResponsesContract(rc, plan); err == nil {
		t.Fatal("Compatible with previous_response_id must 400")
	}
	step := findRejectDecisionStep(rc)
	if step == nil {
		t.Fatal("expected reject decision step")
	}
	dropped, _ := step.Attributes["rejected_fields"].([]string)
	want := []string{"previous_response_id"}
	if !reflect.DeepEqual(dropped, want) {
		t.Errorf("rejected_fields: want %v, got %v", want, dropped)
	}
}

// Reasoning is intentionally NOT a "stateful" field — reasoning_effort
// is supported by chat completions too, so Compatible bindings can honor
// it. A request carrying ONLY reasoning must pass through, no rejection.
func TestEnforceResponsesContract_Compatible_ReasoningOnly_Passes(t *testing.T) {
	rc := &model.RequestContext{
		RequestID:        "req-1",
		ResponseContract: model.ResponseContractResponses,
		ResponsesMode:    model.ResponsesModeCompatible,
		Std: &model.StandardRequest{
			Reasoning: &model.Reasoning{Effort: "high"},
		},
	}
	plan := model.AttemptPlan{ResolvedApiType: "openai", ResponsesMode: model.ResponsesModeForApiType("openai")}

	if err := enforceResponsesContract(rc, plan); err != nil {
		t.Errorf("reasoning_effort is honored by chat completions; Compatible must pass; got %v", err)
	}
	if step := findRejectDecisionStep(rc); step != nil {
		t.Errorf("reasoning-only must NOT emit reject step; got %+v", step)
	}
}
