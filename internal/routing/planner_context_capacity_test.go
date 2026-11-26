package routing

import (
	"context"
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

func contextAdmissionRC(inputTokens, outputBudget int) *model.RequestContext {
	return &model.RequestContext{
		Model:                 "glm-5.3",
		InboundProtocol:       "openai",
		Capability:            "chat",
		RequestContract:       "chat_completions",
		APIPath:               "/v1/chat/completions",
		MaxTokens:             outputBudget,
		EstimatedInputTokens:  inputTokens,
		EstimatedOutputBudget: outputBudget,
	}
}

func installContextAdmissionProviders(p *DefaultPlanner) {
	p.SetProviderSnapshot(MapProviderSnapshot{
		"zhipu-official": configsync.ProviderInfo{ID: "zhipu-official", ProtocolBindings: testProtocolBindings("openai")},
		"reseller":       configsync.ProviderInfo{ID: "reseller", ProtocolBindings: testProtocolBindings("openai")},
	})
}

func TestPlanner_ContextCapacity_OversizedRequestRejectedBeforePlan(t *testing.T) {
	cat := buildCatalog("glm-5.3", model.ModelRoute{
		ProviderID:    "zhipu-official",
		UpstreamName:  "glm-5.3",
		BaseURL:       "https://open.bigmodel.cn",
		Priority:      1,
		ContextWindow: 1_000_000,
		MaxOutput:     131_072,
	})
	p := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installContextAdmissionProviders(p)

	plans, err := p.Plan(context.Background(), contextAdmissionRC(1_583_803, 2_048), cat, poolWithKey("zhipu-official"))
	if len(plans) != 0 {
		t.Fatalf("oversized request produced %d upstream plans, want 0", len(plans))
	}
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *model.APIError, got %T: %v", err, err)
	}
	if apiErr.HTTPStatus != 400 || apiErr.Code != "context_length_exceeded" {
		t.Fatalf("error = status %d code %q, want 400 context_length_exceeded", apiErr.HTTPStatus, apiErr.Code)
	}
	if apiErr.Param != "messages" {
		t.Fatalf("param = %q, want messages for input-only overflow", apiErr.Param)
	}
}

func TestPlanner_ContextCapacity_FiltersOnlyInsufficientProviderRoute(t *testing.T) {
	cat := buildCatalog("glm-5.3",
		model.ModelRoute{
			ProviderID: "reseller", UpstreamName: "glm-5.3",
			BaseURL: "https://reseller.example", Priority: 1, ContextWindow: 200_000,
		},
		model.ModelRoute{
			ProviderID: "zhipu-official", UpstreamName: "glm-5.3",
			BaseURL: "https://open.bigmodel.cn", Priority: 2, ContextWindow: 1_000_000,
		},
	)
	pool := model.NewKeyPool()
	pool.SwapKeys(map[string][]model.PoolKey{
		"reseller":       {{ID: "k-reseller", Plaintext: "k", Status: model.PoolKeyStatusEnabled}},
		"zhipu-official": {{ID: "k-official", Plaintext: "k", Status: model.PoolKeyStatusEnabled}},
	})
	p := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installContextAdmissionProviders(p)

	plans, err := p.Plan(context.Background(), contextAdmissionRC(500_000, 4_096), cat, pool)
	if err != nil {
		t.Fatalf("expected capable route to survive, got %v", err)
	}
	if len(plans) != 1 || plans[0].ProviderID != "zhipu-official" {
		t.Fatalf("plans = %+v, want only zhipu-official", plans)
	}
	if plans[0].ContextWindow != 1_000_000 {
		t.Fatalf("plan context window = %d, want 1000000", plans[0].ContextWindow)
	}
}

func TestPlanner_ContextCapacity_ExactBoundaryAllowed(t *testing.T) {
	cat := buildCatalog("glm-5.3", model.ModelRoute{
		ProviderID: "zhipu-official", UpstreamName: "glm-5.3",
		BaseURL: "https://open.bigmodel.cn", Priority: 1, ContextWindow: 1_000_000,
	})
	p := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installContextAdmissionProviders(p)

	plans, err := p.Plan(context.Background(), contextAdmissionRC(900_000, 100_000), cat, poolWithKey("zhipu-official"))
	if err != nil || len(plans) != 1 {
		t.Fatalf("exact context boundary must pass: plans=%d err=%v", len(plans), err)
	}
}

func TestPlanner_ContextCapacity_MissingMetadataTemporarilyAllowsAndRecords(t *testing.T) {
	cat := buildCatalog("glm-5.3", model.ModelRoute{
		ProviderID: "zhipu-official", UpstreamName: "glm-5.3",
		BaseURL: "https://open.bigmodel.cn", Priority: 1, ContextWindow: 0,
	})
	p := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installContextAdmissionProviders(p)
	rc := contextAdmissionRC(1_583_803, 2_048)

	plans, err := p.Plan(context.Background(), rc, cat, poolWithKey("zhipu-official"))
	if err != nil || len(plans) != 1 {
		t.Fatalf("missing metadata must temporarily allow: plans=%d err=%v", len(plans), err)
	}
	found := false
	for _, step := range rc.EventDecisionSteps {
		if step.Component == "model_context_metadata" {
			found = true
			if step.Result != "pass" || step.Attributes["decision_basis"] != "missing_metadata_fail_open" {
				t.Fatalf("unexpected missing-metadata decision: %+v", step)
			}
		}
	}
	if !found {
		t.Fatal("missing context metadata was allowed without an observable decision step")
	}
}

func TestPlanner_ContextCapacity_OutputBudgetOverflowPointsToMaxTokens(t *testing.T) {
	cat := buildCatalog("glm-5.3", model.ModelRoute{
		ProviderID: "zhipu-official", UpstreamName: "glm-5.3",
		BaseURL: "https://open.bigmodel.cn", Priority: 1, ContextWindow: 1_000_000,
	})
	p := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installContextAdmissionProviders(p)

	_, err := p.Plan(context.Background(), contextAdmissionRC(950_000, 100_000), cat, poolWithKey("zhipu-official"))
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) || apiErr.Param != "max_tokens" {
		t.Fatalf("expected max_tokens context error, got %T %+v", err, err)
	}
}
