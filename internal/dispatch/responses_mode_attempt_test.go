package dispatch

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// PR-RM-A regression: enforceResponsesContract seeds rc.ResponsesMode
// from plan.ResponsesMode (not from an api_type → mode mapping it does
// itself). Pre-PR-RM-A the function maintained its own mapping in two
// places (one for the gate, one for rc.ResponsesMode), risking drift.
// Verify the function reads plan.ResponsesMode verbatim — the planner
// is the single source of truth (PR-RM-B).
func TestEnforceResponsesContract_SeedsModeFromPlan_NotApiType(t *testing.T) {
	tests := []struct {
		name        string
		planMode    string
		planApiType string
		wantRcMode  string
	}{
		{
			name:        "native_passthrough mode comes from plan",
			planMode:    model.ResponsesModeNativePassthrough,
			planApiType: "openai_responses",
			wantRcMode:  model.ResponsesModeNativePassthrough,
		},
		{
			name:        "compatible mode comes from plan",
			planMode:    model.ResponsesModeCompatible,
			planApiType: "openai",
			wantRcMode:  model.ResponsesModeCompatible,
		},
		{
			name:        "emulated mode comes from plan",
			planMode:    model.ResponsesModeEmulated,
			planApiType: "openai",
			wantRcMode:  model.ResponsesModeEmulated,
		},
		// Hypothetical: plan says Native but api_type is "openai" — the
		// function must trust the plan, not re-derive. (planner never
		// produces this combination; the test pins the contract.)
		{
			name:        "trusts plan.ResponsesMode verbatim — no re-derivation",
			planMode:    model.ResponsesModeNativePassthrough,
			planApiType: "openai", // would derive Compatible normally
			wantRcMode:  model.ResponsesModeNativePassthrough,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc := &model.RequestContext{
				RequestID:        "req-1",
				ResponseContract: model.ResponseContractResponses,
				Std:              &model.StandardRequest{Model: "gpt-4o"},
			}
			plan := model.AttemptPlan{
				ResolvedApiType: tt.planApiType,
				ResponsesMode:   tt.planMode,
			}
			if err := enforceResponsesContract(rc, plan); err != nil {
				t.Fatalf("stateless request must pass: %v", err)
			}
			if rc.ResponsesMode != tt.wantRcMode {
				t.Fatalf("rc.ResponsesMode = %q, want %q", rc.ResponsesMode, tt.wantRcMode)
			}
		})
	}
}

// PR-RM-A pin: enforceResponsesContract no longer derives mode from
// ResolvedApiType internally. If plan.ResponsesMode is empty (test
// fixture or pre-AN snapshot path), rc.ResponsesMode stays empty too —
// downstream consumers must check ResponseContract before reading mode.
func TestEnforceResponsesContract_EmptyPlanMode_LeavesRcModeEmpty(t *testing.T) {
	rc := &model.RequestContext{
		RequestID:        "req-2",
		ResponseContract: model.ResponseContractResponses,
		Std:              &model.StandardRequest{Model: "gpt-4o"},
	}
	plan := model.AttemptPlan{
		ResolvedApiType: "",
		ResponsesMode:   "", // unknown
	}
	if err := enforceResponsesContract(rc, plan); err != nil {
		t.Fatalf("empty-plan request must pass: %v", err)
	}
	if rc.ResponsesMode != "" {
		t.Fatalf("rc.ResponsesMode = %q, want empty (plan didn't say)", rc.ResponsesMode)
	}
}

func TestEnforceResponsesContract_EmulatedTreatsStoreAsGatewayOnly(t *testing.T) {
	store := true
	rc := &model.RequestContext{
		RequestID:        "req-emulated-store",
		ResponseContract: model.ResponseContractResponses,
		Std:              &model.StandardRequest{Model: "gpt-4o", Store: &store},
	}
	plan := model.AttemptPlan{
		ProviderID:      "openai-chat",
		ResolvedApiType: "openai",
		ResponsesMode:   model.ResponsesModeEmulated,
		OutboundSpec: &model.OutboundSpec{
			Bridge:        bindingspec.BridgeResponsesToChat,
			TranslatorKey: bindingspec.TranslatorResponsesToChat,
		},
	}

	err := enforceResponsesContract(rc, plan)
	if err != nil {
		t.Fatalf("emulated store request must pass as gateway-only, got %v", err)
	}
	if rc.ResponsesMode != model.ResponsesModeEmulated {
		t.Fatalf("rc.ResponsesMode = %q, want %q", rc.ResponsesMode, model.ResponsesModeEmulated)
	}
	if len(rc.EventDecisionSteps) != 0 {
		t.Fatalf("emulated store must not emit reject decision steps: %+v", rc.EventDecisionSteps)
	}
}

func TestEnforceResponsesContract_EmulatedStillRejectsReplayAndTruncation(t *testing.T) {
	rc := &model.RequestContext{
		RequestID:        "req-emulated-replay",
		ResponseContract: model.ResponseContractResponses,
		Std: &model.StandardRequest{
			Model:              "gpt-4o",
			PreviousResponseID: "resp_previous",
			Truncation:         "auto",
		},
	}
	plan := model.AttemptPlan{
		ProviderID:      "openai-chat",
		ResolvedApiType: "openai",
		ResponsesMode:   model.ResponsesModeEmulated,
		OutboundSpec: &model.OutboundSpec{
			Bridge:        bindingspec.BridgeResponsesToChat,
			TranslatorKey: bindingspec.TranslatorResponsesToChat,
		},
	}

	err := enforceResponsesContract(rc, plan)
	if err == nil {
		t.Fatalf("emulated previous_response_id/truncation must be rejected")
	}
	if err.Code != "responses_native_required" {
		t.Fatalf("error code = %q, want responses_native_required", err.Code)
	}
	if len(rc.EventDecisionSteps) != 1 {
		t.Fatalf("decision steps = %+v, want one rejection step", rc.EventDecisionSteps)
	}
	attrs := rc.EventDecisionSteps[0].Attributes
	if got := attrs["responses_mode"]; got != model.ResponsesModeEmulated {
		t.Fatalf("responses_mode attr = %v, want %q attrs=%+v", got, model.ResponsesModeEmulated, attrs)
	}
	rejected, ok := attrs["rejected_fields"].([]string)
	if !ok || len(rejected) != 2 || rejected[0] != "previous_response_id" || rejected[1] != "truncation" {
		t.Fatalf("rejected_fields=%+v, want previous_response_id/truncation", attrs["rejected_fields"])
	}
	if got := attrs["response_bridge"]; got != bindingspec.BridgeResponsesToChat {
		t.Fatalf("response_bridge attr = %v, want %q attrs=%+v", got, bindingspec.BridgeResponsesToChat, attrs)
	}
	if got := attrs["translator"]; got != bindingspec.TranslatorResponsesToChat {
		t.Fatalf("translator attr = %v, want %q attrs=%+v", got, bindingspec.TranslatorResponsesToChat, attrs)
	}
}
