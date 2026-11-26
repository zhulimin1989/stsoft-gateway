package responsesadmit

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// G6 commit B: the admission vocabulary extends to decoder FeatureInventory
// marks. Bridge/compatible candidates carrying an item the bridge cannot map
// are rejected at the planner candidate level (PlannerReasonCode → the
// planner can swap to a native candidate); passthrough candidates never
// reach Decide (planner allows spec.Bridge=="" before admission runs), so
// no test here feeds items to a passthrough decision path.

func unknownItemMark() model.FeatureMark {
	return model.FeatureMark{
		Kind:  model.FeatureKindResponsesItem,
		Value: "web_search_call",
		Path:  "$.input[2]",
	}
}

func TestDecide_UnknownItem_BridgeRejected(t *testing.T) {
	decision := Decide(Input{
		Bridge: bindingspec.BridgeResponsesToChat,
		Items:  []model.FeatureMark{unknownItemMark()},
	})
	if decision.Admitted() {
		t.Fatalf("bridge candidate with unknown item must not be admitted: %+v", decision)
	}
	if len(decision.UnsupportedItems) != 1 || decision.UnsupportedItems[0].Value != "web_search_call" {
		t.Fatalf("UnsupportedItems=%+v, want the web_search_call mark", decision.UnsupportedItems)
	}
	if got := decision.PlannerReasonCode(); got != model.ProtocolStrategyReasonUnsupportedResponsesItem {
		t.Fatalf("PlannerReasonCode=%q, want %q", got, model.ProtocolStrategyReasonUnsupportedResponsesItem)
	}
}

func TestDecide_UnknownItem_CompatibleRejected(t *testing.T) {
	decision := Decide(Input{
		Bridge: "",
		Items:  []model.FeatureMark{unknownItemMark()},
	})
	if decision.Admitted() {
		t.Fatalf("compatible candidate with unknown item must not be admitted: %+v", decision)
	}
	if got := decision.PlannerReasonCode(); got != model.ProtocolStrategyReasonUnsupportedResponsesItem {
		t.Fatalf("PlannerReasonCode=%q, want %q", got, model.ProtocolStrategyReasonUnsupportedResponsesItem)
	}
}

// Single-source-of-truth pin: if the bridge ever learns to map an item type,
// admission automatically admits it — the vocabulary is consumed from the
// bridge export, not hand-copied here.
func TestDecide_BridgeSupportedItemAdmitted(t *testing.T) {
	decision := Decide(Input{
		Bridge: bindingspec.BridgeResponsesToChat,
		Items: []model.FeatureMark{{
			Kind:  model.FeatureKindResponsesItem,
			Value: "reasoning", // in responseschat.SupportedItemTypes()
			Path:  "$.input[0]",
		}},
	})
	if len(decision.UnsupportedItems) != 0 {
		t.Fatalf("bridge-supported item type must not be flagged: %+v", decision.UnsupportedItems)
	}
	if !decision.Admitted() {
		t.Fatalf("expected admit, got %+v", decision)
	}
}

// Precedence: unknown items reject with their own reason code even when
// stateful fields are also present — mirrors the legacy ordering where the
// decode-time item reject fired before any stateful-field check.
func TestPlannerReasonCode_ItemsWinOverStatefulFields(t *testing.T) {
	decision := Decide(Input{
		Bridge:             bindingspec.BridgeResponsesToChat,
		PreviousResponseID: true,
		Items:              []model.FeatureMark{unknownItemMark()},
	})
	if got := decision.PlannerReasonCode(); got != model.ProtocolStrategyReasonUnsupportedResponsesItem {
		t.Fatalf("PlannerReasonCode=%q, want %q", got, model.ProtocolStrategyReasonUnsupportedResponsesItem)
	}
}

// R8: the two hand-copied responsesAdmissionInputFromContext functions
// (routing + dispatch) merge into this single constructor. Field-for-field
// behavior of both former copies is pinned here.
func TestInputFromContext_MirrorsRequestContext(t *testing.T) {
	storeVal := true
	rc := &model.RequestContext{
		HasVision: true,
		Std: &model.StandardRequest{
			PreviousResponseID: "resp_1",
			Store:              &storeVal,
			Truncation:         "auto",
		},
	}
	rc.Hints.BuiltinTools = []string{"web_search_preview"}
	rc.RequestFeatures.Reasoning = true
	rc.FeatureInventory.Add(unknownItemMark())
	rc.FeatureInventory.Add(model.FeatureMark{Kind: "gemini_part", Value: "executableCode", Path: "contents[0]"})

	input := InputFromContext(rc, bindingspec.BridgeResponsesToChat)
	if input.Bridge != bindingspec.BridgeResponsesToChat {
		t.Fatalf("Bridge=%q", input.Bridge)
	}
	if !input.BuiltinTools || !input.Vision || !input.Reasoning {
		t.Fatalf("hint-derived flags lost: %+v", input)
	}
	if !input.PreviousResponseID || !input.Store || input.Truncation != "auto" {
		t.Fatalf("std-derived fields lost: %+v", input)
	}
	if len(input.Items) != 1 || input.Items[0].Value != "web_search_call" {
		t.Fatalf("Items must carry only responses_item marks: %+v", input.Items)
	}
}

func TestInputFromContext_NilSafe(t *testing.T) {
	input := InputFromContext(nil, bindingspec.BridgeResponsesToChat)
	if input.Bridge != bindingspec.BridgeResponsesToChat || len(input.Items) != 0 {
		t.Fatalf("nil rc must yield bridge-only input: %+v", input)
	}

	rc := &model.RequestContext{}
	rc.Hints.PreviousResponseID = "resp_2"
	input = InputFromContext(rc, "")
	if !input.PreviousResponseID {
		t.Fatalf("hints-only previous_response_id lost (nil Std): %+v", input)
	}
	if input.Store || input.Truncation != "" {
		t.Fatalf("nil Std must not populate std fields: %+v", input)
	}
}
