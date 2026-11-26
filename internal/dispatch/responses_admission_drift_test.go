package dispatch

import (
	"context"
	"fmt"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/routing"
)

func TestResponsesAdmission_PlannerAndDispatchStayInSync(t *testing.T) {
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

	truncationValues := []string{"", "disabled", "auto"}
	caseCount := 0
	for mask := 0; mask < 32; mask++ {
		for _, truncation := range truncationValues {
			caseCount++
			tc := responsesAdmissionMatrixCase{
				store:      mask&1 != 0,
				reasoning:  mask&2 != 0,
				prev:       mask&4 != 0,
				builtin:    mask&8 != 0,
				vision:     mask&16 != 0,
				truncation: truncation,
			}
			t.Run(tc.name(), func(t *testing.T) {
				plannerRC := tc.requestContext()
				plans, err := planner.Plan(context.Background(), plannerRC, catalog, pool)
				plannerRejected := err != nil
				if plannerRejected {
					gotReason := plannerRC.ProtocolStrategyTrace.ReasonCode
					if gotReason != model.ProtocolStrategyReasonResponsesStatefulRequiresNative &&
						gotReason != model.ProtocolStrategyReasonUnsupportedResponsesFeature {
						t.Fatalf("planner rejected with reason %q, want responses admission reason; err=%v trace=%+v", gotReason, err, plannerRC.ProtocolStrategyTrace)
					}
				} else if len(plans) != 1 {
					t.Fatalf("planner returned %d plans, want 1", len(plans))
				}

				dispatchRC := tc.requestContext()
				dispatchErr := enforceResponsesContract(dispatchRC, responsesToChatAttemptPlanForTest())
				dispatchRejected := dispatchErr != nil

				wantRejected := tc.prev || tc.truncation == "auto"
				if plannerRejected != wantRejected {
					t.Fatalf("plannerRejected=%v, want %v trace=%+v err=%v", plannerRejected, wantRejected, plannerRC.ProtocolStrategyTrace, err)
				}
				if dispatchRejected != wantRejected {
					t.Fatalf("dispatchRejected=%v, want %v err=%v steps=%+v", dispatchRejected, wantRejected, dispatchErr, dispatchRC.EventDecisionSteps)
				}
				if plannerRejected != dispatchRejected {
					t.Fatalf("plannerRejected=%v dispatchRejected=%v", plannerRejected, dispatchRejected)
				}
			})
		}
	}
	t.Logf("planner/dispatch admission matrix covered %d cases; truncation values=%v", caseCount, truncationValues)
}

type responsesAdmissionMatrixCase struct {
	store      bool
	reasoning  bool
	prev       bool
	builtin    bool
	vision     bool
	truncation string
}

func (tc responsesAdmissionMatrixCase) name() string {
	return fmt.Sprintf("store=%t_reasoning=%t_prev=%t_truncation=%s_builtin=%t_vision=%t",
		tc.store, tc.reasoning, tc.prev, tc.truncation, tc.builtin, tc.vision)
}

func (tc responsesAdmissionMatrixCase) requestContext() *model.RequestContext {
	std := &model.StandardRequest{Model: "gpt-4o"}
	rc := &model.RequestContext{
		KeyID:            "api-key-1",
		Model:            "gpt-4o",
		InboundProtocol:  bindingspec.InboundResponses,
		ResponseContract: model.ResponseContractResponses,
		Capability:       bindingspec.CapabilityChat,
		RequestContract:  bindingspec.ContractResponses,
		Meta:             &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive},
		Std:              std,
	}
	if tc.store {
		store := false
		std.Store = &store
	}
	if tc.reasoning {
		std.Reasoning = &model.Reasoning{Effort: "medium"}
		rc.RequestFeatures.Reasoning = true
	}
	if tc.prev {
		std.PreviousResponseID = "resp_prev"
		rc.Hints.PreviousResponseID = "resp_prev"
	}
	if tc.truncation != "" {
		std.Truncation = tc.truncation
	}
	if tc.store || tc.prev || tc.truncation != "" {
		rc.RequestFeatures.ResponsesStateful = true
	}
	if tc.builtin {
		rc.Hints.BuiltinTools = []string{"web_search_preview"}
	}
	if tc.vision {
		rc.HasVision = true
		rc.RequestFeatures.HasVision = true
	}
	return rc
}

func responsesAdmissionPlannerForTest() *routing.DefaultPlanner {
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{
		"openai-chat": {
			ID: "openai-chat", Status: "active", ProviderProfile: "openai_compatible", OwnedBy: "openai",
			ProtocolBindings: []configsync.ProtocolBinding{{
				Name: "responses-to-chat", Priority: 100, OutboundProtocol: bindingspec.OutboundOpenAI, AuthScheme: "bearer", TranslatorKey: bindingspec.TranslatorResponsesToChat, Bridge: bindingspec.BridgeResponsesToChat,
				CapabilityProfiles: []string{"openai.chat_completions.full"},
				Accepts:            []configsync.BindingAccept{{Protocol: bindingspec.InboundResponses, Capabilities: []string{bindingspec.CapabilityChat}, RequestContract: bindingspec.ContractResponses}},
			}},
		},
	})
	return planner
}

func responsesToChatAttemptPlanForTest() model.AttemptPlan {
	return model.AttemptPlan{
		ProviderID:      "openai-chat",
		ResolvedApiType: "openai",
		ResponsesMode:   model.ResponsesModeEmulated,
		OutboundSpec: &model.OutboundSpec{
			Bridge:        bindingspec.BridgeResponsesToChat,
			TranslatorKey: bindingspec.TranslatorResponsesToChat,
		},
	}
}
