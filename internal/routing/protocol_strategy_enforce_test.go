package routing

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestDefaultPlanner_ProtocolStrategyAllowsBridgeAfterProductLossSwitchRetired(t *testing.T) {
	tests := []struct {
		name          string
		productPolicy configsync.ProductRuntimePolicy
		override      *string
		legacyRoute   string
		wantReason    string
	}{
		{
			name:       "platform default no longer blocks high anthropic bridge",
			wantReason: protocolStrategyReasonBridgeHighLossAllowed,
		},
		{
			name:          "product auto high opt-in still allows high anthropic bridge",
			productPolicy: protocolProductPolicy("auto", true),
			wantReason:    protocolStrategyReasonBridgeHighLossAllowed,
		},
		{
			name:          "product passthrough_only no longer blocks configured bridge path",
			productPolicy: protocolProductPolicy("passthrough_only", false),
			wantReason:    protocolStrategyReasonBridgeHighLossAllowed,
		},
		{
			name:          "route passthrough_only override no longer blocks configured bridge path",
			productPolicy: protocolProductPolicy("auto", true),
			override:      stringPtr("passthrough_only"),
			wantReason:    protocolStrategyReasonBridgeHighLossAllowed,
		},
		{
			name:          "legacy invalid route override is parsed but no longer rejects",
			productPolicy: protocolProductPolicy("auto", true),
			override:      stringPtr("high"),
			wantReason:    protocolStrategyReasonBridgeHighLossAllowed,
		},
		{
			name:          "legacy route strategy passthrough only no longer drives business strategy",
			productPolicy: protocolProductPolicy("auto", true),
			legacyRoute:   "passthrough_only",
			wantReason:    protocolStrategyReasonBridgeHighLossAllowed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			catalog := model.NewModelCatalog()
			catalog.InjectSingleModel("glm-5.1", []model.ModelRoute{{
				ProviderID:               "glm-openai",
				UpstreamName:             "glm-5.1",
				BaseURL:                  "http://glm-openai",
				Priority:                 1,
				ProtocolStrategy:         tt.legacyRoute,
				ProtocolStrategyOverride: tt.override,
			}})
			pool := model.NewKeyPool()
			pool.SetProviderKeys("glm-openai", []model.PoolKey{{ID: "ko", ProviderID: "glm-openai", Plaintext: "sk-openai", Status: model.PoolKeyStatusEnabled}})

			planner := protocolStrategyPlanner()
			if tt.productPolicy.ProductID != "" {
				planner.SetProductRouteIndex(mustRoutingProductRouteIndex(t, tt.productPolicy))
			}
			rc := &model.RequestContext{
				KeyID:           "api-key-1",
				ProductID:       "prod_protocol",
				Model:           "glm-5.1",
				InboundProtocol: bindingspec.InboundAnthropic,
				Capability:      bindingspec.CapabilityChat,
				RequestContract: bindingspec.ContractAnthropicMessages,
				Meta:            &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive},
			}
			plans, err := planner.Plan(context.Background(), rc, catalog, pool)
			if err != nil {
				t.Fatalf("Plan: %v trace=%+v", err, rc.ProtocolStrategyTrace)
			}
			if len(plans) != 1 || plans[0].OutboundSpec == nil || plans[0].OutboundSpec.Bridge != bindingspec.BridgeAnthropicToOpenAIChat {
				t.Fatalf("plans=%+v, want one anthropic_to_openai bridge plan", plans)
			}
			if got := plans[0].ProtocolStrategyTrace.ReasonCode; got != tt.wantReason {
				t.Fatalf("plan reason=%q, want %q trace=%+v", got, tt.wantReason, plans[0].ProtocolStrategyTrace)
			}
		})
	}
}

func TestDefaultPlanner_ProtocolStrategyResponsesToChatAdmittedSubset(t *testing.T) {
	tests := []struct {
		name       string
		mutateRC   func(*model.RequestContext)
		wantPlan   bool
		wantReason string
	}{
		{
			name:       "stateless text is admitted low loss",
			wantPlan:   true,
			wantReason: protocolStrategyReasonBridgeLowLoss,
		},
		{
			name: "store false is admitted as gateway-side hint",
			mutateRC: func(rc *model.RequestContext) {
				store := false
				rc.Std = &model.StandardRequest{Store: &store}
				rc.RequestFeatures.ResponsesStateful = true
			},
			wantPlan:   true,
			wantReason: protocolStrategyReasonBridgeLowLoss,
		},
		{
			name: "store true is admitted as gateway-side hint",
			mutateRC: func(rc *model.RequestContext) {
				store := true
				rc.Std = &model.StandardRequest{Store: &store}
				rc.RequestFeatures.ResponsesStateful = true
			},
			wantPlan:   true,
			wantReason: protocolStrategyReasonBridgeLowLoss,
		},
		{
			name: "reasoning is admitted as chat-compatible effort",
			mutateRC: func(rc *model.RequestContext) {
				rc.Std = &model.StandardRequest{Reasoning: &model.Reasoning{Effort: "medium"}}
				rc.RequestFeatures.Reasoning = true
			},
			wantPlan:   true,
			wantReason: protocolStrategyReasonBridgeLowLoss,
		},
		{
			name: "previous response id requires native",
			mutateRC: func(rc *model.RequestContext) {
				rc.Std = &model.StandardRequest{PreviousResponseID: "resp_prev"}
				rc.Hints.PreviousResponseID = "resp_prev"
				rc.RequestFeatures.ResponsesStateful = true
			},
			wantPlan:   false,
			wantReason: protocolStrategyReasonResponsesStatefulRequiresNative,
		},
		{
			name: "truncation auto requires native",
			mutateRC: func(rc *model.RequestContext) {
				rc.Std = &model.StandardRequest{Truncation: "auto"}
				rc.RequestFeatures.ResponsesStateful = true
			},
			wantPlan:   false,
			wantReason: protocolStrategyReasonResponsesStatefulRequiresNative,
		},
		{
			name: "truncation disabled admitted as no-op",
			mutateRC: func(rc *model.RequestContext) {
				rc.Std = &model.StandardRequest{Truncation: "disabled"}
				rc.RequestFeatures.ResponsesStateful = true
			},
			wantPlan:   true,
			wantReason: protocolStrategyReasonBridgeLowLoss,
		},
		{
			name: "builtin tools admitted on responses to chat bridge",
			mutateRC: func(rc *model.RequestContext) {
				rc.Hints.BuiltinTools = []string{"web_search_preview"}
			},
			wantPlan:   true,
			wantReason: protocolStrategyReasonBridgeLowLoss,
		},
		{
			name: "vision is not a responses admission hard reject",
			mutateRC: func(rc *model.RequestContext) {
				rc.HasVision = true
				rc.RequestFeatures.HasVision = true
			},
			wantPlan:   true,
			wantReason: protocolStrategyReasonBridgeLowLoss,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			catalog := model.NewModelCatalog()
			catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
				ProviderID:   "openai-chat",
				UpstreamName: "gpt-4o",
				BaseURL:      "http://openai-chat",
				Priority:     1,
			}})
			pool := model.NewKeyPool()
			pool.SetProviderKeys("openai-chat", []model.PoolKey{{ID: "ko", ProviderID: "openai-chat", Plaintext: "sk-openai", Status: model.PoolKeyStatusEnabled}})
			planner := protocolStrategyPlanner()
			rc := &model.RequestContext{
				KeyID:            "api-key-1",
				Model:            "gpt-4o",
				InboundProtocol:  bindingspec.InboundResponses,
				ResponseContract: model.ResponseContractResponses,
				Capability:       bindingspec.CapabilityChat,
				RequestContract:  bindingspec.ContractResponses,
				Meta:             &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive},
			}
			if tt.mutateRC != nil {
				tt.mutateRC(rc)
			}
			plans, err := planner.Plan(context.Background(), rc, catalog, pool)
			if tt.wantPlan {
				if err != nil {
					t.Fatalf("Plan: %v", err)
				}
				if len(plans) != 1 || plans[0].OutboundSpec == nil || plans[0].OutboundSpec.Bridge != bindingspec.BridgeResponsesToChat {
					t.Fatalf("plans=%+v, want one responses_to_chat bridge plan", plans)
				}
				if got := plans[0].ProtocolStrategyTrace.BridgeLossyTier; got != bindingspec.LossyTierLow {
					t.Fatalf("lossy_tier=%q, want low trace=%+v", got, plans[0].ProtocolStrategyTrace)
				}
				step := findProtocolStrategyStep(rc)
				if step == nil {
					t.Fatalf("missing protocol_strategy decision step; got %+v", rc.EventDecisionSteps)
				}
				if got := step.Attributes["responses_mode"]; got != model.ResponsesModeEmulated {
					t.Fatalf("decision responses_mode=%v, want %q attrs=%+v", got, model.ResponsesModeEmulated, step.Attributes)
				}
				if got := step.Attributes["response_bridge"]; got != bindingspec.BridgeResponsesToChat {
					t.Fatalf("decision response_bridge=%v, want %q attrs=%+v", got, bindingspec.BridgeResponsesToChat, step.Attributes)
				}
				if got := step.Attributes["translator"]; got != bindingspec.TranslatorResponsesToChat {
					t.Fatalf("decision translator=%v, want %q attrs=%+v", got, bindingspec.TranslatorResponsesToChat, step.Attributes)
				}
				return
			}
			if err == nil {
				t.Fatalf("Plan succeeded, want rejection: %+v", plans)
			}
			if got := rc.ProtocolStrategyTrace.ReasonCode; got != tt.wantReason {
				t.Fatalf("reason=%q, want %q trace=%+v", got, tt.wantReason, rc.ProtocolStrategyTrace)
			}
		})
	}
}

func findProtocolStrategyStep(rc *model.RequestContext) *model.RequestEventDecisionStep {
	for i := len(rc.EventDecisionSteps) - 1; i >= 0; i-- {
		step := &rc.EventDecisionSteps[i]
		if step.Stage == "routing" && step.Component == "protocol_strategy" {
			return step
		}
	}
	return nil
}

func protocolStrategyPlanner() *DefaultPlanner {
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-openai": {
			ID: "glm-openai", Status: "active", ProviderProfile: "openai_compatible", OwnedBy: "zhipu",
			ProtocolBindings: []configsync.ProtocolBinding{{
				Name: "anthropic-to-openai", Priority: 100, OutboundProtocol: bindingspec.OutboundOpenAI, AuthScheme: "bearer", TranslatorKey: bindingspec.TranslatorStandardToOpenAI, Bridge: bindingspec.BridgeAnthropicToOpenAIChat,
				Accepts: []configsync.BindingAccept{{Protocol: bindingspec.InboundAnthropic, Capabilities: []string{bindingspec.CapabilityChat}, RequestContract: bindingspec.ContractAnthropicMessages}},
			}},
		},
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

func protocolProductPolicy(strategy string, allowHigh bool) configsync.ProductRuntimePolicy {
	return configsync.ProductRuntimePolicy{
		SchemaVersion:                   configsync.ProductRuntimePolicySchemaVersion,
		Revision:                        1,
		ProductID:                       "prod_protocol",
		Status:                          "active",
		ProtocolStrategy:                strategy,
		AllowHighLossBridgeWhenNoNative: allowHigh,
	}
}

func stringPtr(v string) *string {
	return &v
}
