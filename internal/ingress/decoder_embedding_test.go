package ingress

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeEmbeddingRequest_Valid(t *testing.T) {
	body := `{"model": "text-embedding-3-small", "input": "hello world"}`
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, rawBody, err := DecodeEmbeddingRequest(r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Model != "text-embedding-3-small" {
		t.Errorf("expected model=text-embedding-3-small, got %s", rc.Model)
	}
	if rc.InboundProtocol != "openai" {
		t.Errorf("expected InboundProtocol=openai, got %s", rc.InboundProtocol)
	}
	if len(rawBody) == 0 {
		t.Error("expected non-empty raw body")
	}
}

func TestDecodeEmbeddingRequest_ArrayInput(t *testing.T) {
	body := `{"model": "text-embedding-3-small", "input": ["hello", "world"]}`
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, _, err := DecodeEmbeddingRequest(r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Model != "text-embedding-3-small" {
		t.Errorf("expected model=text-embedding-3-small, got %s", rc.Model)
	}
}

func TestDecodeEmbeddingRequest_MissingModel(t *testing.T) {
	body := `{"input": "hello"}`
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	_, _, err := DecodeEmbeddingRequest(r)
	if err == nil {
		t.Error("expected error for missing model")
	}
}

func TestDecodeEmbeddingRequest_MissingInput(t *testing.T) {
	body := `{"model": "text-embedding-3-small"}`
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	_, _, err := DecodeEmbeddingRequest(r)
	if err == nil {
		t.Error("expected error for missing input")
	}
}

func TestDecodeEmbeddingRequest_InvalidJSON(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader("{invalid"))
	r.Header.Set("Content-Type", "application/json")

	_, _, err := DecodeEmbeddingRequest(r)
	if err == nil {
		t.Error("expected error for invalid JSON")
	}
}

// M-59 (probe-105 mid-flight finding, 2026-05-23): explicit `null` for
// `input` slipped past the missing-input gate because json.RawMessage
// captures the literal 4-byte "null" and len() != 0. The request then
// reached routing and tripped 503. Per OpenAI spec input is required;
// null is semantically equivalent to absent and must 400 missing_input
// (or invalid_param) at the decoder boundary, not 503 downstream.
func TestDecodeEmbeddingRequest_NullInput_Rejected(t *testing.T) {
	body := `{"model": "text-embedding-3-small", "input": null}`
	r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	_, _, err := DecodeEmbeddingRequest(r)
	if err == nil {
		t.Fatalf("expected error for input:null, got nil")
	}
	apiErr, ok := err.(interface {
		Error() string
	})
	if !ok {
		t.Fatalf("expected APIError-like error, got %T", err)
	}
	// Surface the actual code so future drifts (e.g. flipping to 400
	// invalid_param) still pass — only "fell through to 503" is the
	// regression we're locking against. The message must mention input.
	if !strings.Contains(apiErr.Error(), "input") {
		t.Errorf("error should mention `input`, got: %s", apiErr.Error())
	}
}

// Companion: shape validation. OpenAI's input accepts string,
// array-of-strings, or array-of-token-id-arrays. A JSON object body
// is invalid; a literal JSON `true` is invalid. The decoder used to
// accept anything non-empty because it didn't peek at the JSON type.
// Lock the boundary so the routing layer never gets a bogus rc.
func TestDecodeEmbeddingRequest_NonStringNonArrayInput_Rejected(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"object_input", `{"model": "text-embedding-3-small", "input": {"oops": 1}}`},
		{"bool_input", `{"model": "text-embedding-3-small", "input": true}`},
		{"number_input", `{"model": "text-embedding-3-small", "input": 3.14}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/v1/embeddings", strings.NewReader(c.body))
			r.Header.Set("Content-Type", "application/json")
			_, _, err := DecodeEmbeddingRequest(r)
			if err == nil {
				t.Fatalf("expected error for input shape %q, got nil", c.name)
			}
		})
	}
}
