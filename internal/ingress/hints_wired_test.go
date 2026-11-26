package ingress

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestDecodeCompletionRequest_PopulatesHints proves the OpenAI decoder fills
// rc.Hints alongside the legacy rc.Std fields.
func TestDecodeCompletionRequest_PopulatesHints(t *testing.T) {
	body := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"x"}}]}`
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))

	rc, err := DecodeCompletionRequest(r)
	if err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if rc.Hints.Model != "gpt-4o" {
		t.Errorf("Hints.Model = %q, want gpt-4o", rc.Hints.Model)
	}
	if !rc.Hints.Stream {
		t.Error("Hints.Stream should be true")
	}
	if rc.Hints.MsgCount != 1 {
		t.Errorf("Hints.MsgCount = %d, want 1", rc.Hints.MsgCount)
	}
	if !rc.Hints.HasTools {
		t.Error("Hints.HasTools should be true")
	}
}

// TestDecodeAnthropicRequest_PopulatesHints proves the Anthropic decoder fills
// rc.Hints.
func TestDecodeAnthropicRequest_PopulatesHints(t *testing.T) {
	body := `{"model":"claude-3-5-sonnet","max_tokens":1024,"messages":[{"role":"user","content":"hi"}]}`
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))

	rc, err := DecodeAnthropicRequest(r)
	if err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if rc.Hints.Model != "claude-3-5-sonnet" {
		t.Errorf("Hints.Model = %q, want claude-3-5-sonnet", rc.Hints.Model)
	}
	if rc.Hints.MsgCount != 1 {
		t.Errorf("Hints.MsgCount = %d, want 1", rc.Hints.MsgCount)
	}
}

// TestDecodeGeminiRequest_PopulatesHintsWithURLModel proves that the Gemini
// decoder uses the URL-supplied model name in rc.Hints (since Gemini does
// not carry the model in the body).
func TestDecodeGeminiRequest_PopulatesHintsWithURLModel(t *testing.T) {
	body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	r := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:generateContent", strings.NewReader(body))

	rc, err := DecodeGeminiRequest(r, "gemini-2.5-pro")
	if err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if rc.Hints.Model != "gemini-2.5-pro" {
		t.Errorf("Hints.Model = %q, want gemini-2.5-pro (from URL)", rc.Hints.Model)
	}
	if rc.Hints.MsgCount != 1 {
		t.Errorf("Hints.MsgCount = %d, want 1", rc.Hints.MsgCount)
	}
}
