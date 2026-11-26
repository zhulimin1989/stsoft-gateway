package routing

import (
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestBuildRequestRequirement_DetectsUnifiedReasoning(t *testing.T) {
	rc := &model.RequestContext{Std: &model.StandardRequest{
		Reasoning: &model.Reasoning{Effort: "high"},
	}}
	req := model.BuildRequestRequirement(rc)
	if !containsString(req.RequiredFeatures, model.RequestFeatureReasoning) {
		t.Fatalf("BuildRequestRequirement must detect unified Reasoning struct, got %+v", req)
	}
}

func TestBuildRequestRequirement_DetectsLegacyReasoningEffort(t *testing.T) {
	effort := "low"
	rc := &model.RequestContext{Std: &model.StandardRequest{ReasoningEffort: &effort}}
	req := model.BuildRequestRequirement(rc)
	if !containsString(req.RequiredFeatures, model.RequestFeatureReasoning) {
		t.Fatalf("BuildRequestRequirement must detect legacy ReasoningEffort, got %+v", req)
	}
	if got := req.ParamValues[model.RequestParamReasoningEffort]; got != "low" {
		t.Fatalf("reasoning_effort param value = %q, want low", got)
	}
}

func TestBuildRequestRequirement_DetectsAnthropicThinking(t *testing.T) {
	rc := &model.RequestContext{Std: &model.StandardRequest{
		Thinking: json.RawMessage(`{"type":"enabled","budget_tokens":2048}`),
	}}
	req := model.BuildRequestRequirement(rc)
	if !containsString(req.RequiredFeatures, model.RequestFeatureReasoning) {
		t.Fatalf("BuildRequestRequirement must detect Anthropic thinking blob, got %+v", req)
	}
	if got := req.ParamValues[model.RequestParamThinking]; got != "present" {
		t.Fatalf("thinking param value = %q, want present", got)
	}
}

func TestBuildRequestRequirement_DetectsGeminiThinkingBudget(t *testing.T) {
	budget := 4096
	rc := &model.RequestContext{Std: &model.StandardRequest{ThinkingBudget: &budget}}
	req := model.BuildRequestRequirement(rc)
	if !containsString(req.RequiredFeatures, model.RequestFeatureReasoning) {
		t.Fatalf("BuildRequestRequirement must detect Gemini ThinkingBudget, got %+v", req)
	}
}

func TestBuildRequestRequirement_DisabledThinkingStillMarksThinkingParam(t *testing.T) {
	rc := &model.RequestContext{Std: &model.StandardRequest{
		Thinking: json.RawMessage(`{"type":"disabled"}`),
	}}
	req := model.BuildRequestRequirement(rc)
	if !containsString(req.RequiredFeatures, model.RequestFeatureReasoning) {
		t.Fatalf("raw thinking presence must stay visible to binding policy, got %+v", req)
	}
	if got := req.ParamValues[model.RequestParamThinking]; got != "present" {
		t.Fatalf("thinking param value = %q, want present", got)
	}
}

func TestBuildRequestRequirement_ReasoningNilGuards(t *testing.T) {
	if req := model.BuildRequestRequirement(nil); containsString(req.RequiredFeatures, model.RequestFeatureReasoning) {
		t.Fatalf("nil rc must not add reasoning feature: %+v", req)
	}
	if req := model.BuildRequestRequirement(&model.RequestContext{}); containsString(req.RequiredFeatures, model.RequestFeatureReasoning) {
		t.Fatalf("rc with nil Std must not add reasoning feature: %+v", req)
	}
	if req := model.BuildRequestRequirement(&model.RequestContext{Std: &model.StandardRequest{}}); containsString(req.RequiredFeatures, model.RequestFeatureReasoning) {
		t.Fatalf("empty Std must not add reasoning feature: %+v", req)
	}
}
