package auth

import (
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestGuardrailChecker_AllowsWhenNoPolicy(t *testing.T) {
	checker := NewGuardrailChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{}

	if err := checker.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Fatalf("expected nil, got %v", err)
	}
}

func TestGuardrailChecker_RejectsMessageCount(t *testing.T) {
	checker := NewGuardrailChecker()
	rc := model.NewRequestContext(60000)
	rc.MessageCount = 4
	rc.Meta = &model.KeyMeta{Guardrails: &model.GuardrailPolicy{MaxMessages: 3}}

	err := checker.Check(httptest.NewRequest("POST", "/", nil), rc)
	apiErr, ok := err.(*model.APIError)
	if !ok || apiErr.Code != "guardrail_message_count_exceeded" {
		t.Fatalf("expected message guardrail error, got %v", err)
	}
}

func TestGuardrailChecker_RejectsMaxTokens(t *testing.T) {
	checker := NewGuardrailChecker()
	rc := model.NewRequestContext(60000)
	rc.MaxTokens = 4096
	rc.Meta = &model.KeyMeta{Guardrails: &model.GuardrailPolicy{MaxOutputTokens: 2048}}

	err := checker.Check(httptest.NewRequest("POST", "/", nil), rc)
	apiErr, ok := err.(*model.APIError)
	if !ok || apiErr.Code != "guardrail_max_tokens_exceeded" {
		t.Fatalf("expected max_tokens guardrail error, got %v", err)
	}
}

func TestGuardrailChecker_RejectsTools(t *testing.T) {
	allowTools := false
	checker := NewGuardrailChecker()
	rc := model.NewRequestContext(60000)
	rc.HasToolCalls = true
	rc.Meta = &model.KeyMeta{Guardrails: &model.GuardrailPolicy{AllowTools: &allowTools}}

	err := checker.Check(httptest.NewRequest("POST", "/", nil), rc)
	apiErr, ok := err.(*model.APIError)
	if !ok || apiErr.Code != "guardrail_tools_not_allowed" {
		t.Fatalf("expected tool guardrail error, got %v", err)
	}
}

func TestGuardrailChecker_RejectsVision(t *testing.T) {
	allowVision := false
	checker := NewGuardrailChecker()
	rc := model.NewRequestContext(60000)
	rc.HasVision = true
	rc.Meta = &model.KeyMeta{Guardrails: &model.GuardrailPolicy{AllowVision: &allowVision}}

	err := checker.Check(httptest.NewRequest("POST", "/", nil), rc)
	apiErr, ok := err.(*model.APIError)
	if !ok || apiErr.Code != "guardrail_vision_not_allowed" {
		t.Fatalf("expected vision guardrail error, got %v", err)
	}
}
