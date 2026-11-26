package upstream

import (
	"strings"
	"testing"
)

func TestRedactErrorBody_EmptyAndOversize(t *testing.T) {
	if got := redactErrorBody(nil, 0); got != "<empty>" {
		t.Fatalf("nil body: %q", got)
	}
	huge := make([]byte, 10*1024)
	for i := range huge {
		huge[i] = 'x'
	}
	got := redactErrorBody(huge, 8*1024)
	if !strings.HasPrefix(got, "<oversize body, ") {
		t.Fatalf("oversize body summary unexpected: %q", got)
	}
	if strings.Contains(got, "xxxx") {
		t.Fatalf("oversize summary leaked raw bytes")
	}
}

func TestRedactErrorBody_OpenAIErrorOnlyShapeNotPrompt(t *testing.T) {
	// Real-world: OpenAI errors echo the prompt under "message" — must NOT
	// land in the summary.
	body := []byte(`{
		"error": {
			"message": "Your prompt was: 'leak this secret tool result xyz'. The model declined.",
			"type": "invalid_request_error",
			"param": "messages",
			"code": "context_length_exceeded"
		}
	}`)
	got := redactErrorBody(body, 0)
	if strings.Contains(got, "leak this secret") || strings.Contains(got, "xyz") {
		t.Fatalf("redaction leaked prompt text: %q", got)
	}
	if !strings.Contains(got, "error_type=invalid_request_error") {
		t.Fatalf("expected structural error_type, got %q", got)
	}
	if !strings.Contains(got, "error_code=context_length_exceeded") {
		t.Fatalf("expected error_code, got %q", got)
	}
	if !strings.Contains(got, "message_len=") {
		t.Fatalf("expected message_len, got %q", got)
	}
}

func TestRedactErrorBody_AnthropicShape(t *testing.T) {
	body := []byte(`{"type":"error","error":{"type":"overloaded_error","message":"Anthropic is temporarily overloaded — your prompt was: ..."}}`)
	got := redactErrorBody(body, 0)
	if strings.Contains(got, "prompt was") {
		t.Fatalf("redaction leaked Anthropic prompt: %q", got)
	}
	if !strings.Contains(got, "error_type=overloaded_error") {
		t.Fatalf("expected Anthropic error_type, got %q", got)
	}
}

func TestRedactErrorBody_NonJSONFallbackIsLengthOnly(t *testing.T) {
	body := []byte(`<html><body>Internal Server Error: prompt was 'secret'</body></html>`)
	got := redactErrorBody(body, 0)
	if strings.Contains(got, "secret") || strings.Contains(got, "<html>") {
		t.Fatalf("non-json redaction leaked content: %q", got)
	}
	if !strings.HasPrefix(got, "<non-json, ") {
		t.Fatalf("expected non-json summary, got %q", got)
	}
}
