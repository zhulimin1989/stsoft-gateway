package embed

import (
	"encoding/json"
	"io"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestOpenAI_URL_AndAuth(t *testing.T) {
	a := NewOpenAI()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.openai.com",
		UpstreamModel: "text-embedding-3-small",
		APIKey:        "sk-x",
		AuthType:      "bearer",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"hi","model":"placeholder"}`))
	if err != nil {
		t.Fatalf("BuildEmbeddingRequest: %v", err)
	}
	if want := "https://api.openai.com/v1/embeddings"; req.URL.String() != want {
		t.Errorf("url = %q, want %q", req.URL.String(), want)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer sk-x" {
		t.Errorf("auth = %q, want Bearer sk-x", got)
	}
}

func TestOpenAI_XAPIKey(t *testing.T) {
	a := NewOpenAI()
	plan := model.AttemptPlan{
		BaseURL:  "https://api.example.com",
		APIKey:   "k",
		AuthType: "x-api-key",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"t","model":"m"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("X-API-Key"); got != "k" {
		t.Errorf("X-API-Key = %q", got)
	}
	if req.Header.Get("Authorization") != "" {
		t.Error("Authorization must be empty under x-api-key")
	}
}

func TestOpenAI_ModelFieldOverwritten(t *testing.T) {
	a := NewOpenAI()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.openai.com",
		UpstreamModel: "text-embedding-3-large",
		APIKey:        "k",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"model":"client-asked","input":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(req.Body)
	var got map[string]any
	_ = json.Unmarshal(body, &got)
	if got["model"] != "text-embedding-3-large" {
		t.Errorf("model = %v, want plan.UpstreamModel to win", got["model"])
	}
	if got["input"] != "hi" {
		t.Errorf("input lost: %v", got["input"])
	}
}

func TestOpenAI_UsesOutboundSpec(t *testing.T) {
	a := NewOpenAI()
	plan := model.AttemptPlan{
		BaseURL:       "https://proxy.example.com/root",
		UpstreamModel: "text-embedding-3-small",
		APIKey:        "sk-x",
		AuthType:      "bearer",
		OutboundSpec: &model.OutboundSpec{
			Method:       "POST",
			PathPrefix:   "/openai/v1",
			PathTemplate: "/embeddings",
			AuthScheme:   "x-api-key",
		},
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"hi","model":"placeholder"}`))
	if err != nil {
		t.Fatalf("BuildEmbeddingRequest: %v", err)
	}
	if want := "https://proxy.example.com/root/openai/v1/embeddings"; req.URL.String() != want {
		t.Fatalf("url=%q, want %q", req.URL.String(), want)
	}
	if got := req.Header.Get("X-API-Key"); got != "sk-x" {
		t.Fatalf("X-API-Key=%q, want sk-x", got)
	}
	if got := req.Header.Get("Authorization"); got != "" {
		t.Fatalf("Authorization should be empty, got %q", got)
	}
}

func TestOpenAI_NilOutboundSpecUsesLegacy(t *testing.T) {
	a := NewOpenAI()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.openai.com",
		UpstreamModel: "text-embedding-3-small",
		APIKey:        "sk-x",
		AuthType:      "bearer",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"hi","model":"placeholder"}`))
	if err != nil {
		t.Fatalf("BuildEmbeddingRequest: %v", err)
	}
	if want := "https://api.openai.com/v1/embeddings"; req.URL.String() != want {
		t.Fatalf("url=%q, want legacy URL %q", req.URL.String(), want)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer sk-x" {
		t.Fatalf("Authorization=%q, want Bearer sk-x", got)
	}
}

func TestOpenAI_Name(t *testing.T) {
	if got, want := NewOpenAI().Name(), "openai_embed"; got != want {
		t.Errorf("Name() = %q, want %q", got, want)
	}
}
