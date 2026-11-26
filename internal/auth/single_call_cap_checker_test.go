package auth

import (
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestSingleCallCapChecker_Name(t *testing.T) {
	if got := NewSingleCallCapChecker().Name(); got != "single_call_cap" {
		t.Fatalf("Name=%q, want single_call_cap", got)
	}
}

func TestSingleCallCapChecker_NilContextPasses(t *testing.T) {
	c := NewSingleCallCapChecker()
	if err := c.Check(httptest.NewRequest("POST", "/", nil), nil); err != nil {
		t.Fatalf("nil rc should pass, got %v", err)
	}
}

func TestSingleCallCapChecker_NilMetaPasses(t *testing.T) {
	c := NewSingleCallCapChecker()
	rc := model.NewRequestContext(60000)
	rc.MaxTokens = 8000
	if err := c.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Fatalf("nil Meta should pass, got %v", err)
	}
}

func TestSingleCallCapChecker_NoCapConfigured(t *testing.T) {
	c := NewSingleCallCapChecker()
	rc := model.NewRequestContext(60000)
	rc.MaxTokens = 8000
	rc.Meta = &model.KeyMeta{MaxTokensPerCall: 0}
	if err := c.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Fatalf("zero cap should pass, got %v", err)
	}
}

func TestSingleCallCapChecker_UnderCapPasses(t *testing.T) {
	c := NewSingleCallCapChecker()
	rc := model.NewRequestContext(60000)
	rc.MaxTokens = 4000
	rc.Meta = &model.KeyMeta{MaxTokensPerCall: 8000}
	if err := c.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Fatalf("under cap should pass, got %v", err)
	}
}

func TestSingleCallCapChecker_OverCapRejects(t *testing.T) {
	c := NewSingleCallCapChecker()
	rc := model.NewRequestContext(60000)
	rc.MaxTokens = 9000
	rc.Meta = &model.KeyMeta{MaxTokensPerCall: 8000}
	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err == nil {
		t.Fatalf("over cap should reject")
	}
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *APIError, got %T", err)
	}
	if apiErr.HTTPStatus != 413 {
		t.Fatalf("expected 413, got %d", apiErr.HTTPStatus)
	}
	if apiErr.Code != "single_call_too_large" {
		t.Fatalf("expected Code=single_call_too_large, got %q", apiErr.Code)
	}
	if apiErr.Metadata["max_tokens_per_call"] != int64(8000) {
		t.Fatalf("metadata wrong: %v", apiErr.Metadata)
	}
}

func TestSingleCallCapChecker_NoMaxTokensInRequest(t *testing.T) {
	// Some protocols allow callers not to specify max_tokens. Without one we
	// can't preemptively cap; allowance_check + the rest of the chain still
	// applies.
	c := NewSingleCallCapChecker()
	rc := model.NewRequestContext(60000)
	rc.MaxTokens = 0 // not declared
	rc.Meta = &model.KeyMeta{MaxTokensPerCall: 1000}
	if err := c.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Fatalf("missing rc.MaxTokens should not block, got %v", err)
	}
}
