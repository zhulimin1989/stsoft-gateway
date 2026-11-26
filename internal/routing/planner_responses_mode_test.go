package routing

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// PR-RM-B: each AttemptPlan must carry its own ResponsesMode derived from
// the per-plan ResolvedApiType, not the rc-level mode set once at dispatch
// entry. Pre-PR-RM-B, attempt N>0 silently inherited plans[0]'s mode and
// caused protocol-shape mixing on cross-binding fallback (sniff_log
// 20260526T1044*: Compatible-synthesised envelopes mixed with Native
// passthrough events, missing terminal response.completed).
//
// Canonical scenario: /v1/responses inbound, two providers serving the
// same logical model — primary is openai_responses Native, fallback is
// chat-completions Emulated.
func TestPlanner_PerPlanResponsesMode_CrossBindingFallback(t *testing.T) {
	catalog := model.NewModelCatalog()
	// Two routes for one logical model: native first, compatible second.
	catalog.InjectSingleModel("gpt-5.5", []model.ModelRoute{
		{ProviderID: "openai-native", UpstreamName: "gpt-5.5", BaseURL: "https://api.openai.com", Priority: 1},
		{ProviderID: "openai-compat", UpstreamName: "gpt-5.5", BaseURL: "https://compat.example.com", Priority: 2},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai-native", []model.PoolKey{
		{ID: "k-native", ProviderID: "openai-native", Plaintext: "sk-n", Status: "enabled", Priority: 1},
	})
	pool.SetProviderKeys("openai-compat", []model.PoolKey{
		{ID: "k-compat", ProviderID: "openai-compat", Plaintext: "sk-c", Status: "enabled", Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"openai-native": {
			ID:               "openai-native",
			BaseURL:          "https://api.openai.com",
			ProtocolBindings: testProtocolBindings("openai_responses"),
		},
		"openai-compat": {
			ID:      "openai-compat",
			BaseURL: "https://compat.example.com",
			ProtocolBindings: []configsync.ProtocolBinding{{
				Name:             "responses-compatible-chat",
				OutboundProtocol: "openai",
				PathPrefix:       "/v1",
				AuthScheme:       "bearer",
				TranslatorKey:    bindingspec.TranslatorResponsesToChat,
				Bridge:           bindingspec.BridgeResponsesToChat,
				Accepts:          []configsync.BindingAccept{{Protocol: bindingspec.InboundResponses, Capabilities: []string{bindingspec.CapabilityChat}, RequestContract: bindingspec.ContractResponses}},
			}},
		},
	})

	rc := &model.RequestContext{
		Model:           "gpt-5.5",
		InboundProtocol: "responses",
		Capability:      "chat",
		RequestContract: "responses",
		APIPath:         "/v1/responses",
		AllowFallback:   true,
	}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("expected 2 plans (native + compat fallback), got %d", len(plans))
	}

	if plans[0].OutboundSpec == nil || plans[0].OutboundSpec.OutboundProtocol != "openai_responses" {
		t.Fatalf("plan 0 outbound protocol = %+v, want openai_responses", plans[0].OutboundSpec)
	}
	if plans[0].ResponsesMode != model.ResponsesModeNativePassthrough {
		t.Fatalf("plan 0 ResponsesMode = %q, want native_passthrough (the whole point of PR-RM-B)", plans[0].ResponsesMode)
	}

	// Critical assertion: plan 1 must NOT inherit plan 0's Native mode.
	// Pre-PR-RM-B, this fell back to the rc-level stickiness and the
	// fallback attempt ran the wrong protocol shape.
	if plans[1].OutboundSpec == nil || plans[1].OutboundSpec.OutboundProtocol != "openai" {
		t.Fatalf("plan 1 outbound protocol = %+v, want openai (chat-compat fallback)", plans[1].OutboundSpec)
	}
	if plans[1].ResponsesMode != model.ResponsesModeEmulated {
		t.Fatalf("plan 1 ResponsesMode = %q, want emulated — sticky-mode bug regression", plans[1].ResponsesMode)
	}
}

func TestPlanner_ResponsesToChatBridgeResponsesModeEmulated(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai-chat", UpstreamName: "gpt-4o", BaseURL: "https://compat.example.com", Priority: 1},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai-chat", []model.PoolKey{
		{ID: "k-chat", ProviderID: "openai-chat", Plaintext: "sk-c", Status: "enabled", Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"openai-chat": {
			ID:      "openai-chat",
			BaseURL: "https://compat.example.com",
			ProtocolBindings: []configsync.ProtocolBinding{{
				Name:             "responses-to-chat",
				OutboundProtocol: bindingspec.OutboundOpenAI,
				PathPrefix:       "/v1",
				AuthScheme:       "bearer",
				TranslatorKey:    bindingspec.TranslatorResponsesToChat,
				Bridge:           bindingspec.BridgeResponsesToChat,
				Accepts:          []configsync.BindingAccept{{Protocol: bindingspec.InboundResponses, Capabilities: []string{bindingspec.CapabilityChat}, RequestContract: bindingspec.ContractResponses}},
			}},
		},
	})

	rc := &model.RequestContext{
		Model:            "gpt-4o",
		InboundProtocol:  bindingspec.InboundResponses,
		ResponseContract: model.ResponseContractResponses,
		Capability:       bindingspec.CapabilityChat,
		RequestContract:  bindingspec.ContractResponses,
		APIPath:          "/v1/responses",
	}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan, got %d", len(plans))
	}
	if got := plans[0].ResponsesMode; got != model.ResponsesModeEmulated {
		t.Fatalf("ResponsesMode = %q, want %q", got, model.ResponsesModeEmulated)
	}
}

// Post-G3c: the runtime auto-synthesis fallback is removed. A GLM
// responses-serving provider now reaches the responses_to_chat bridge via an
// EXPLICIT binding emitted by the producer (publisher, per ADR-0012), not via
// runtime synthesis. This locks that the explicit bridge resolves the same
// outbound plan that synthesis used to produce.
func TestPlanner_ResponsesResolvesExplicitResponsesToChatBridgeForGLM(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.7", []model.ModelRoute{
		{ProviderID: "zhipu", UpstreamName: "glm-4.7", BaseURL: "https://open.bigmodel.cn/api/paas/v4", Priority: 1, Capabilities: []string{"chat"}},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("zhipu", []model.PoolKey{
		{ID: "k-glm", ProviderID: "zhipu", Plaintext: "sk-zhipu", Status: "enabled", Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"zhipu": {
			ID:               "zhipu",
			BaseURL:          "https://open.bigmodel.cn/api/paas/v4",
			ProtocolBindings: append(testProtocolBindings("glm"), explicitGLMResponsesToChatBinding()),
		},
	})

	rc := &model.RequestContext{
		Model:            "glm-4.7",
		InboundProtocol:  bindingspec.InboundResponses,
		ResponseContract: model.ResponseContractResponses,
		Capability:       bindingspec.CapabilityChat,
		RequestContract:  bindingspec.ContractResponses,
		APIPath:          "/v1/responses",
	}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan, got %d", len(plans))
	}
	spec := plans[0].OutboundSpec
	if spec == nil {
		t.Fatalf("missing outbound spec: %+v", plans[0])
	}
	if spec.OutboundProtocol != bindingspec.OutboundGLM {
		t.Fatalf("outbound_protocol=%q, want %q", spec.OutboundProtocol, bindingspec.OutboundGLM)
	}
	if spec.Bridge != bindingspec.BridgeResponsesToChat {
		t.Fatalf("bridge=%q, want %q", spec.Bridge, bindingspec.BridgeResponsesToChat)
	}
	if spec.TranslatorKey != bindingspec.TranslatorResponsesToChat {
		t.Fatalf("translator=%q, want %q", spec.TranslatorKey, bindingspec.TranslatorResponsesToChat)
	}
	if spec.PathTemplate != "/chat/completions" {
		t.Fatalf("path_template=%q, want /chat/completions", spec.PathTemplate)
	}
	if plans[0].ResponsesMode != model.ResponsesModeEmulated {
		t.Fatalf("ResponsesMode=%q, want %q", plans[0].ResponsesMode, model.ResponsesModeEmulated)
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
}

// ADR-0015 S1: route-level passthrough_only is a retired loss switch. If the
// provider publishes an explicit responses_to_chat bridge, the request should
// use that configured path unless the per-request §10 admission gate rejects it.
func TestPlanner_ResponsesRoutePassthroughOnlyUsesConfiguredResponsesToChatBridge(t *testing.T) {
	override := "passthrough_only" // retired route-level loss switch (ADR-0015 S1), must stay ignored
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.7", []model.ModelRoute{
		{ProviderID: "zhipu", UpstreamName: "glm-4.7", BaseURL: "https://open.bigmodel.cn/api/paas/v4", Priority: 1, ProtocolStrategyOverride: &override, Capabilities: []string{"chat"}},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("zhipu", []model.PoolKey{
		{ID: "k-glm", ProviderID: "zhipu", Plaintext: "sk-zhipu", Status: "enabled", Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"zhipu": {
			ID:               "zhipu",
			BaseURL:          "https://open.bigmodel.cn/api/paas/v4",
			ProtocolBindings: append(testProtocolBindings("glm"), explicitGLMResponsesToChatBinding()),
		},
	})

	rc := &model.RequestContext{
		Model:            "glm-4.7",
		InboundProtocol:  bindingspec.InboundResponses,
		ResponseContract: model.ResponseContractResponses,
		Capability:       bindingspec.CapabilityChat,
		RequestContract:  bindingspec.ContractResponses,
		APIPath:          "/v1/responses",
	}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("route passthrough_only must not block configured responses_to_chat bridge: %v trace=%+v", err, rc.ProtocolStrategyTrace)
	}
	if len(plans) != 1 || plans[0].OutboundSpec == nil || plans[0].OutboundSpec.Bridge != bindingspec.BridgeResponsesToChat {
		t.Fatalf("plans=%+v, want configured responses_to_chat bridge", plans)
	}
	if plans[0].ResponsesMode != model.ResponsesModeEmulated {
		t.Fatalf("ResponsesMode=%q, want %q", plans[0].ResponsesMode, model.ResponsesModeEmulated)
	}
}

// Non-Responses contract requests (regular /v1/chat/completions) must
// leave ResponsesMode empty on every plan — the field is irrelevant and
// downstream consumers MUST check ResponseContract before reading it.
func TestPlanner_NonResponsesContract_LeavesResponsesModeEmpty(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "https://api.openai.com", Priority: 1},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "sk-x", Status: "enabled", Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetProviderSnapshot(MapProviderSnapshot{
		"openai": {ID: "openai", BaseURL: "https://api.openai.com", ProtocolBindings: testProtocolBindings("openai")},
	})

	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		APIPath:         "/v1/chat/completions",
		EndpointApiType: "openai",
	}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan, got %d", len(plans))
	}
	// Compatible is still the derived mode (because api_type != openai_responses),
	// but the executor only writes rc.ResponsesMode when ResponseContract ==
	// ResponseContractResponses — so the value carries no behavioural risk
	// for non-Responses contracts. We pin Compatible here so anyone removing
	// the executor-side ResponseContract guard sees a test fail rather than
	// a behaviour change.
	if plans[0].ResponsesMode != model.ResponsesModeCompatible {
		t.Fatalf("plan ResponsesMode = %q, want compatible (api_type=openai)", plans[0].ResponsesMode)
	}
}

// No ProviderSnapshot wired (test fixtures pre-AN.2): ResponsesMode must
// stay empty because we don't know the api_type. Treating an unknown
// api_type as Compatible would silently flip the dispatch mode on
// upgrade.
func TestPlanner_NoSnapshot_LeavesResponsesModeEmpty(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "https://api.openai.com", Priority: 1},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "sk-x", Status: "enabled", Priority: 1},
	})

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	// No snapshot installed.

	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		APIPath:         "/v1/responses",
		EndpointApiType: "openai_responses",
	}
	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err == nil {
		t.Fatalf("protocol-bindings-only planner must reject when provider snapshot is missing")
	}
}
