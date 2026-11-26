package dispatch

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// ============================================================
// G6 commit B: dispatch final-selection enforcement for decoder-registered
// unknown Responses items (design/G6-ingress-raw-first.md §2.4).
//
//   - native passthrough final selection: inventory never rejects (body
//     semantics belong to the upstream).
//   - bridge/compatible final selection with a mark the bridge cannot map:
//     deterministic 4xx reusing the LEGACY decode-time error bytes
//     (code unsupported_responses_item_type, param input[N].type).
//   - mixed candidates: native is preferred so the request can还路 instead
//     of failing on a bridge plans[0].
// ============================================================

func rcWithUnknownItemMark() *model.RequestContext {
	rc := &model.RequestContext{
		Model:            "gpt-4o",
		ResponseContract: model.ResponseContractResponses,
		Std:              &model.StandardRequest{Model: "gpt-4o"},
	}
	rc.FeatureInventory.Add(model.FeatureMark{
		Kind:  model.FeatureKindResponsesItem,
		Value: "web_search_call",
		Path:  "$.input[2]",
	})
	return rc
}

func TestEnforceResponsesContract_UnknownItem_BridgePlanDeterministic4xx(t *testing.T) {
	rc := rcWithUnknownItemMark()
	err := enforceResponsesContract(rc, responsesToChatAttemptPlanForTest())
	if err == nil {
		t.Fatal("bridge final selection with unknown item mark must reject")
	}
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err type=%T, want *model.APIError", err)
	}
	if apiErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("HTTPStatus=%d, want 400", apiErr.HTTPStatus)
	}
	if apiErr.Code != "unsupported_responses_item_type" {
		t.Fatalf("Code=%q, want unsupported_responses_item_type (legacy decode-time code reused)", apiErr.Code)
	}
	if apiErr.Param != "input[2].type" {
		t.Fatalf("Param=%q, want input[2].type (from mark Path)", apiErr.Param)
	}
	// Commit C wording — same bytes as the shared constructor (four-path
	// consistency lock; the decode-time reject asserts the identical string).
	wantMsg := `unsupported_responses_item_type: Responses input item type "web_search_call" is not yet supported by gateway request parsing, and the responses_to_chat bridge cannot map it`
	if apiErr.Message != wantMsg {
		t.Fatalf("Message drifted from commit C bytes:\n got: %q\nwant: %q", apiErr.Message, wantMsg)
	}

	foundCritical := false
	for _, step := range rc.EventDecisionSteps {
		if step.Component == "responses_contract" && step.Result == "reject" && step.Priority == model.EventPriorityCritical {
			foundCritical = true
		}
	}
	if !foundCritical {
		t.Fatalf("expected a Critical responses_contract reject decision step, got %+v", rc.EventDecisionSteps)
	}
}

func TestEnforceResponsesContract_UnknownItem_NativePlanAdmits(t *testing.T) {
	rc := rcWithUnknownItemMark()
	plan := model.AttemptPlan{
		ProviderID:      "openai-native",
		ResolvedApiType: "openai_responses",
		ResponsesMode:   model.ResponsesModeNativePassthrough,
	}
	if err := enforceResponsesContract(rc, plan); err != nil {
		t.Fatalf("native passthrough must not reject on inventory: %v", err)
	}
}

func TestPreferNativeForStatefulResponses_UnknownItemPrefersNative(t *testing.T) {
	rc := rcWithUnknownItemMark()
	plans := []model.AttemptPlan{
		{ProviderID: "compat", ResponsesMode: model.ResponsesModeEmulated},
		{ProviderID: "native", ResponsesMode: model.ResponsesModeNativePassthrough},
	}
	got := preferNativeForStatefulResponses(rc, plans)
	if len(got) != 1 || got[0].ProviderID != "native" {
		t.Fatalf("expected native-only plan list, got %+v", got)
	}
}

// Regression guard: without marks (and without stateful fields / builtin
// tools) the plan list passes through untouched — the trigger extension
// must not disturb plain requests.
func TestPreferNativeForStatefulResponses_NoMarksUnchanged(t *testing.T) {
	rc := &model.RequestContext{Std: &model.StandardRequest{Model: "gpt-4o"}}
	plans := []model.AttemptPlan{
		{ProviderID: "compat", ResponsesMode: model.ResponsesModeEmulated},
		{ProviderID: "native", ResponsesMode: model.ResponsesModeNativePassthrough},
	}
	got := preferNativeForStatefulResponses(rc, plans)
	if len(got) != 2 {
		t.Fatalf("plain request plan list must be unchanged, got %+v", got)
	}
}

// L1/L2 sync for the items vocabulary — planner candidate rejection uses
// the same responsesadmit decision, and the trace carries the dedicated
// reason code so the planner can换路 to native candidates.
func TestResponsesAdmission_UnknownItem_PlannerAndDispatchStayInSync(t *testing.T) {
	planner := responsesAdmissionPlannerForTest()
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai-chat",
		UpstreamName: "gpt-4o",
		BaseURL:      "http://openai-chat",
		Priority:     1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai-chat", []model.PoolKey{{ID: "ko", ProviderID: "openai-chat", Plaintext: "sk-openai", Status: model.PoolKeyStatusEnabled}})

	plannerRC := rcWithUnknownItemMark()
	plannerRC.KeyID = "api-key-1"
	plannerRC.InboundProtocol = "responses"
	plannerRC.Capability = "chat"
	plannerRC.RequestContract = "responses"
	plannerRC.Meta = &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive}

	plans, err := planner.Plan(context.Background(), plannerRC, catalog, pool)
	if err == nil {
		t.Fatalf("bridge-only planner must reject unknown-item request, got %d plans", len(plans))
	}
	if got := plannerRC.ProtocolStrategyTrace.ReasonCode; got != model.ProtocolStrategyReasonUnsupportedResponsesItem {
		t.Fatalf("planner trace reason=%q, want %q (err=%v)", got, model.ProtocolStrategyReasonUnsupportedResponsesItem, err)
	}

	dispatchRC := rcWithUnknownItemMark()
	if dispatchErr := enforceResponsesContract(dispatchRC, responsesToChatAttemptPlanForTest()); dispatchErr == nil {
		t.Fatal("dispatch must stay in sync with planner rejection")
	}
}
