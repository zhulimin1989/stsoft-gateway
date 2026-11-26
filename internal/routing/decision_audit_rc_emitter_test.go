package routing

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// TestRequestContextDecisionEmitter_AppendsStepWithAuditFacts verifies the
// emitter pulls the bound RequestContext from ctx and appends a step that
// carries the audit's reason code, chosen scope, candidate map, buffer set,
// and override match — the data control-server's Decision Audit view needs.
func TestRequestContextDecisionEmitter_AppendsStepWithAuditFacts(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-audit-1"

	ctx := model.WithRequestContext(context.Background(), rc)

	chosen := model.ModelRoute{ProviderID: "openai", BaseURL: "https://api.openai.com", UpstreamName: "gpt-4o"}
	other := model.ModelRoute{ProviderID: "azure", BaseURL: "https://az.openai.azure.com", UpstreamName: "gpt-4o"}
	audit := DecisionAudit{
		Candidates:       []model.ModelRoute{chosen, other},
		BufferCandidates: []model.ModelRoute{chosen, other},
		Chosen:           chosen,
		ReasonCode:       "auto_latency_buffer",
		OverrideMatch:    "",
		CandidateState: map[string]CandidateState{
			"openai|https://api.openai.com|gpt-4o": {
				Scope:   Scope{ProviderID: "openai", BaseURL: "https://api.openai.com", UpstreamModel: "gpt-4o"},
				Warm:    true,
				P50Ms:   850,
				P95Ms:   2100,
				CBState: "closed",
			},
			"azure|https://az.openai.azure.com|gpt-4o": {
				Scope:   Scope{ProviderID: "azure", BaseURL: "https://az.openai.azure.com", UpstreamModel: "gpt-4o"},
				Warm:    true,
				P50Ms:   920,
				P95Ms:   2400,
				CBState: "closed",
			},
		},
	}

	NewRequestContextDecisionEmitter().Emit(ctx, audit)

	if got := len(rc.EventDecisionSteps); got != 1 {
		t.Fatalf("expected 1 decision step, got %d", got)
	}
	step := rc.EventDecisionSteps[0]
	if step.Stage != "routing" || step.Component != "shadow_selector" {
		t.Fatalf("expected stage=routing component=shadow_selector, got stage=%q component=%q", step.Stage, step.Component)
	}
	if step.StepCode != "auto_latency_buffer" {
		t.Fatalf("expected step_code=auto_latency_buffer, got %q", step.StepCode)
	}
	if step.Detail != "openai|https://api.openai.com|gpt-4o" {
		t.Fatalf("expected detail to be chosen scope key, got %q", step.Detail)
	}
	if step.Attributes == nil {
		t.Fatal("expected step attributes to be populated")
	}

	bufferCandidates, ok := step.Attributes["buffer_candidates"].([]string)
	if !ok || len(bufferCandidates) != 2 {
		t.Fatalf("expected buffer_candidates with 2 entries, got %#v", step.Attributes["buffer_candidates"])
	}
	candidates, ok := step.Attributes["candidates"].(map[string]CandidateState)
	if !ok || len(candidates) != 2 {
		t.Fatalf("expected candidates map with 2 entries, got %#v", step.Attributes["candidates"])
	}
	if candidates["openai|https://api.openai.com|gpt-4o"].P50Ms != 850 {
		t.Fatalf("expected openai p50=850 in audit, got %#v", candidates["openai|https://api.openai.com|gpt-4o"])
	}
}

// TestRequestContextDecisionEmitter_NoContextRCIsNoOp confirms the emitter
// silently drops the audit when ctx has no RequestContext bound — selectors
// invoked outside the request hot path (admin, tests) must not panic.
func TestRequestContextDecisionEmitter_NoContextRCIsNoOp(t *testing.T) {
	emitter := NewRequestContextDecisionEmitter()
	emitter.Emit(context.Background(), DecisionAudit{ReasonCode: "no_candidates"})
	// No assertions — passes if no panic.
}
