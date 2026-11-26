package routing

import (
	"context"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// G3a + G3c: the gateway must consume an EXPLICIT responses_to_chat bridge
// binding (one whose provider data already declares Bridge=responses_to_chat
// plus a responses-inbound Accepts entry) through the ordinary binding
// resolver. Post-G3c there is NO runtime synthesis fallback at all: these
// tests lock in that the explicit path is matched, §10 admission still
// applies, protocol_strategy does not wrongly reject it, AND a chat-only
// provider (no explicit bridge) now FAILS a responses inbound request instead
// of being auto-bridged.

// explicitResponsesToChatBinding declares the bridge in provider data.
func explicitResponsesToChatBinding() configsync.ProtocolBinding {
	return configsync.ProtocolBinding{
		Name:               "explicit-responses-to-chat",
		Priority:           100,
		OutboundProtocol:   bindingspec.OutboundOpenAI,
		PathPrefix:         "/v1",
		AuthScheme:         "bearer",
		TranslatorKey:      bindingspec.TranslatorResponsesToChat,
		Bridge:             bindingspec.BridgeResponsesToChat,
		CapabilityProfiles: []string{"openai.chat_completions.full"},
		Accepts: []configsync.BindingAccept{{
			Protocol:        bindingspec.InboundResponses,
			Capabilities:    []string{bindingspec.CapabilityChat},
			RequestContract: bindingspec.ContractResponses,
		}},
	}
}

func explicitBridgePlanner(t *testing.T, bindings []configsync.ProtocolBinding) (*DefaultPlanner, *model.ModelCatalog, *model.KeyPool) {
	t.Helper()
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai-chat",
		UpstreamName: "gpt-4o",
		BaseURL:      "http://openai-chat",
		Priority:     1,
		Capabilities: []string{"chat"},
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai-chat", []model.PoolKey{{ID: "ko", ProviderID: "openai-chat", Plaintext: "sk-openai", Status: model.PoolKeyStatusEnabled}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"openai-chat": {
			ID:               "openai-chat",
			Status:           "active",
			ProviderProfile:  "openai_compatible",
			OwnedBy:          "openai",
			ProtocolBindings: bindings,
		},
	})
	return planner, catalog, pool
}

func responsesRC() *model.RequestContext {
	return &model.RequestContext{
		KeyID:            "api-key-1",
		Model:            "gpt-4o",
		InboundProtocol:  bindingspec.InboundResponses,
		ResponseContract: model.ResponseContractResponses,
		Capability:       bindingspec.CapabilityChat,
		RequestContract:  bindingspec.ContractResponses,
		APIPath:          "/v1/responses",
		Meta:             &model.KeyMeta{KeyID: "api-key-1", Status: model.KeyStatusActive},
	}
}

// 1. Explicit responses_to_chat bridge binding + /v1/responses inbound →
// resolved to a Bridge==BridgeResponsesToChat plan through the ordinary
// resolver. An explicitly-declared bridge keeps its own name (the now-removed
// synthesis fallback used to suffix the source binding with
// ":responses_to_chat"), which is how we prove the normal path matched.
func TestPlanner_ExplicitResponsesToChatBinding_MatchedWithoutSynthesis(t *testing.T) {
	planner, catalog, pool := explicitBridgePlanner(t, []configsync.ProtocolBinding{explicitResponsesToChatBinding()})

	rc := responsesRC()
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plans) != 1 || plans[0].OutboundSpec == nil {
		t.Fatalf("plans=%+v, want one plan with outbound spec", plans)
	}
	spec := plans[0].OutboundSpec
	if spec.Bridge != bindingspec.BridgeResponsesToChat {
		t.Fatalf("bridge=%q, want %q", spec.Bridge, bindingspec.BridgeResponsesToChat)
	}
	if spec.TranslatorKey != bindingspec.TranslatorResponsesToChat {
		t.Fatalf("translator=%q, want %q", spec.TranslatorKey, bindingspec.TranslatorResponsesToChat)
	}
	if spec.PathTemplate != "/chat/completions" {
		t.Fatalf("path_template=%q, want /chat/completions", spec.PathTemplate)
	}
	// Proves the explicit binding was matched directly: the removed synthesis
	// fallback used to append ":responses_to_chat" to the source binding name.
	if spec.BindingName != "explicit-responses-to-chat" {
		t.Fatalf("binding_name=%q, want explicit binding name (synthesis would suffix it)", spec.BindingName)
	}
	if strings.HasSuffix(spec.BindingName, ":"+bindingspec.BridgeResponsesToChat) {
		t.Fatalf("binding_name=%q looks synthesized; explicit binding must match the ordinary resolver", spec.BindingName)
	}
	if plans[0].ResponsesMode != model.ResponsesModeEmulated {
		t.Fatalf("ResponsesMode=%q, want %q", plans[0].ResponsesMode, model.ResponsesModeEmulated)
	}
	if got := plans[0].ProtocolStrategyTrace.ReasonCode; got != protocolStrategyReasonBridgeLowLoss {
		t.Fatalf("protocol_strategy reason=%q, want %q (explicit low-loss bridge must not be rejected) trace=%+v", got, protocolStrategyReasonBridgeLowLoss, plans[0].ProtocolStrategyTrace)
	}
}

// 2. Post-G3c: runtime auto-synthesis is removed. A provider with ONLY a
// chat-completions binding (no explicit responses_to_chat bridge) + a
// /v1/responses inbound request must FAIL to resolve — the gateway no longer
// fabricates a bridge at runtime. The producer (publisher, per ADR-0012) is
// responsible for emitting an explicit bridge binding for any
// responses-serving provider. This locks that the auto fallback is gone.
func TestPlanner_ChatOnlyBinding_NoSynthesisForResponsesInbound(t *testing.T) {
	chatOnly := configsync.ProtocolBinding{
		Name:               "openai-chat-only",
		Priority:           100,
		OutboundProtocol:   bindingspec.OutboundOpenAI,
		PathPrefix:         "/v1",
		AuthScheme:         "bearer",
		TranslatorKey:      bindingspec.TranslatorPassthrough,
		CapabilityProfiles: []string{"openai.chat_completions.full"},
		Accepts: []configsync.BindingAccept{{
			Protocol:        bindingspec.InboundOpenAI,
			Capabilities:    []string{bindingspec.CapabilityChat},
			RequestContract: bindingspec.ContractChatCompletions,
		}},
	}
	planner, catalog, pool := explicitBridgePlanner(t, []configsync.ProtocolBinding{chatOnly})

	rc := responsesRC()
	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err == nil {
		t.Fatal("chat-only provider must NOT resolve a responses inbound request post-G3c (no runtime synthesis)")
	}
}

// 3. Explicit bridge binding carrying an unsupported responses feature → §10
// admission (responsesAdmittedSubsetRejectReason) must still fail-closed.
// Proves §10 is not bypassed for explicit bridges.
func TestPlanner_ExplicitResponsesToChatBinding_Section10FailClosed(t *testing.T) {
	planner, catalog, pool := explicitBridgePlanner(t, []configsync.ProtocolBinding{explicitResponsesToChatBinding()})

	rc := responsesRC()
	// previous_response_id requires native responses — §10 must reject the
	// lossy bridge even though the binding is explicit.
	rc.Std = &model.StandardRequest{PreviousResponseID: "resp_prev"}
	rc.Hints.PreviousResponseID = "resp_prev"
	rc.RequestFeatures.ResponsesStateful = true

	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err == nil {
		t.Fatal("explicit bridge with previous_response_id must be rejected by §10 admission")
	}
	if got := rc.ProtocolStrategyTrace.ReasonCode; got != protocolStrategyReasonResponsesStatefulRequiresNative {
		t.Fatalf("reason=%q, want %q (§10 fail-closed) trace=%+v err=%v", got, protocolStrategyReasonResponsesStatefulRequiresNative, rc.ProtocolStrategyTrace, err)
	}
}

// 4. Anthropic inbound + explicit anthropic_to_openai_chat bridge binding →
// resolved to that bridge through the ordinary resolver. ADR-0015 retires the
// product-level loss budget, so a configured bridge path is admitted without a
// product high-loss opt-in; only per-request feature gates remain.
func TestPlanner_ExplicitAnthropicToOpenAIBinding_Matched(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-5.1", []model.ModelRoute{{
		ProviderID:   "glm-openai",
		UpstreamName: "glm-5.1",
		BaseURL:      "http://glm-openai",
		Priority:     1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("glm-openai", []model.PoolKey{{ID: "ko", ProviderID: "glm-openai", Plaintext: "sk-openai", Status: model.PoolKeyStatusEnabled}})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"glm-openai": {
			ID: "glm-openai", Status: "active", ProviderProfile: "openai_compatible", OwnedBy: "zhipu",
			ProtocolBindings: []configsync.ProtocolBinding{{
				Name:             "explicit-anthropic-to-openai",
				Priority:         100,
				OutboundProtocol: bindingspec.OutboundOpenAI,
				AuthScheme:       "bearer",
				TranslatorKey:    bindingspec.TranslatorStandardToOpenAI,
				Bridge:           bindingspec.BridgeAnthropicToOpenAIChat,
				Accepts: []configsync.BindingAccept{{
					Protocol:        bindingspec.InboundAnthropic,
					Capabilities:    []string{bindingspec.CapabilityChat},
					RequestContract: bindingspec.ContractAnthropicMessages,
				}},
			}},
		},
	})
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
		t.Fatalf("Plan: %v", err)
	}
	if len(plans) != 1 || plans[0].OutboundSpec == nil {
		t.Fatalf("plans=%+v, want one plan", plans)
	}
	spec := plans[0].OutboundSpec
	if spec.Bridge != bindingspec.BridgeAnthropicToOpenAIChat {
		t.Fatalf("bridge=%q, want %q", spec.Bridge, bindingspec.BridgeAnthropicToOpenAIChat)
	}
	if spec.BindingName != "explicit-anthropic-to-openai" {
		t.Fatalf("binding_name=%q, want explicit binding name (anthropic bridge has no synthesis path)", spec.BindingName)
	}
	if got := plans[0].ProtocolStrategyTrace.ReasonCode; got != protocolStrategyReasonBridgeHighLossAllowed {
		t.Fatalf("protocol_strategy reason=%q, want %q trace=%+v", got, protocolStrategyReasonBridgeHighLossAllowed, plans[0].ProtocolStrategyTrace)
	}
}
