package embed

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestGemini_URL_AndHeaders(t *testing.T) {
	a := NewGemini()
	plan := model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com",
		UpstreamModel: "text-embedding-004",
		APIKey:        "ai-x",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"model":"client","input":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "https://generativelanguage.googleapis.com/v1beta/models/text-embedding-004:embedContent"
	if req.URL.String() != want {
		t.Errorf("url = %q, want %q", req.URL.String(), want)
	}
	if got := req.Header.Get("x-goog-api-key"); got != "ai-x" {
		t.Errorf("api key header = %q", got)
	}
}

func TestGemini_UsesOutboundSpec(t *testing.T) {
	a := NewGemini()
	plan := model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com",
		UpstreamModel: "text-embedding-004",
		APIKey:        "ai-x",
		APIVersion:    "v1",
		OutboundSpec: &model.OutboundSpec{
			Method:       "POST",
			PathPrefix:   "/{api_version}",
			PathTemplate: "/models/{upstream_model}:embedContent",
			AuthScheme:   "google-key",
		},
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"model":"client","input":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "https://generativelanguage.googleapis.com/v1/models/text-embedding-004:embedContent"
	if req.URL.String() != want {
		t.Fatalf("url=%q, want %q", req.URL.String(), want)
	}
	if got := req.Header.Get("x-goog-api-key"); got != "ai-x" {
		t.Fatalf("x-goog-api-key=%q, want ai-x", got)
	}
}

func TestGemini_NilOutboundSpecUsesLegacy(t *testing.T) {
	a := NewGemini()
	plan := model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com",
		UpstreamModel: "text-embedding-004",
		APIKey:        "ai-x",
		APIVersion:    "v1",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"model":"client","input":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "https://generativelanguage.googleapis.com/v1/models/text-embedding-004:embedContent"
	if req.URL.String() != want {
		t.Fatalf("url=%q, want legacy URL %q", req.URL.String(), want)
	}
}

// Gemini body shape is its own format — `content.parts[].text`, not
// OpenAI's `input`. The translation is the whole point of this adapter.
func TestGemini_BodyTranslatedToGeminiShape(t *testing.T) {
	a := NewGemini()
	plan := model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com",
		UpstreamModel: "text-embedding-004",
		APIKey:        "k",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"model":"client","input":"hello world"}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(req.Body)
	var got map[string]any
	_ = json.Unmarshal(body, &got)

	// model field carries "models/" prefix in the body (the URL uses
	// the raw model name without prefix).
	if got["model"] != "models/text-embedding-004" {
		t.Errorf("body.model = %v, want models/text-embedding-004", got["model"])
	}
	content, _ := got["content"].(map[string]any)
	if content == nil {
		t.Fatalf("content missing")
	}
	parts, _ := content["parts"].([]any)
	if len(parts) != 1 {
		t.Fatalf("parts = %d", len(parts))
	}
	part := parts[0].(map[string]any)
	if part["text"] != "hello world" {
		t.Errorf("part.text = %v, want hello world", part["text"])
	}
}

// Single-input-only — batch arrays must be rejected, not silently
// truncated. Returning 200 with one embedding when client sent 10 would
// be the worst kind of data-loss bug.
func TestGemini_BatchInputRejected(t *testing.T) {
	a := NewGemini()
	plan := model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com",
		UpstreamModel: "text-embedding-004",
		APIKey:        "k",
	}
	_, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":["a","b","c"],"model":"m"}`))
	if err == nil {
		t.Fatal("batch input must be rejected, got nil err")
	}
	if !strings.Contains(err.Error(), "single input") {
		t.Errorf("err = %v, want single-input guidance", err)
	}
}

// Gemini's response shape diverges from OpenAI; this is the unique
// EmbeddingResponseTranslator path that remaps for client compat.
func TestGemini_ParseEmbeddingResponse_TranslatesToOpenAI(t *testing.T) {
	a := NewGemini()
	geminiBody := []byte(`{"embedding":{"values":[0.1,0.2,0.3,0.4]}}`)
	out, err := a.ParseEmbeddingResponse(geminiBody, "text-embedding-004")
	if err != nil {
		t.Fatal(err)
	}
	var got model.StandardEmbeddingResponse
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.Object != "list" {
		t.Errorf("object = %q, want list", got.Object)
	}
	if len(got.Data) != 1 {
		t.Fatalf("data items = %d, want 1", len(got.Data))
	}
	if len(got.Data[0].Embedding) != 4 || got.Data[0].Embedding[0] != 0.1 {
		t.Errorf("embedding values wrong: %+v", got.Data[0].Embedding)
	}
	if got.Model != "text-embedding-004" {
		t.Errorf("model echoed wrong: %q", got.Model)
	}
}

func TestGemini_Name(t *testing.T) {
	if got, want := NewGemini().Name(), "gemini_embed"; got != want {
		t.Errorf("Name() = %q, want %q", got, want)
	}
}
