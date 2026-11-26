package embed

import (
	"encoding/json"
	"io"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// The whole point of this adapter is the URL fix. Pinning the URL test
// case is the single most important assertion — if this regresses we're
// back to the production bug where Doubao embed 404'd.
func TestDoubaoArk_BuildEmbeddingRequest_URLIsArkV3(t *testing.T) {
	a := NewDoubaoArk()
	plan := model.AttemptPlan{
		BaseURL:       "https://ark.cn-beijing.volces.com",
		UpstreamModel: "doubao-embedding-text-240715",
		APIKey:        "vk-x",
		AuthType:      "bearer",
	}
	rawBody := []byte(`{"model":"placeholder","input":"hello"}`)
	req, err := a.BuildEmbeddingRequest(plan, rawBody)
	if err != nil {
		t.Fatalf("BuildEmbeddingRequest: %v", err)
	}
	if want := "https://ark.cn-beijing.volces.com/api/v3/embeddings"; req.URL.String() != want {
		t.Errorf("url = %q, want %q (P0-2 fix — Doubao embeddings live under /api/v3/, NOT /v1/)", req.URL.String(), want)
	}
}

func TestDoubaoArk_BuildEmbeddingRequest_PatchesModelField(t *testing.T) {
	a := NewDoubaoArk()
	plan := model.AttemptPlan{
		BaseURL:       "https://ark.cn-beijing.volces.com",
		UpstreamModel: "doubao-embedding-text-240715",
		APIKey:        "vk-x",
		AuthType:      "bearer",
	}
	rawBody := []byte(`{"model":"client-shorthand","input":"hello"}`)
	req, err := a.BuildEmbeddingRequest(plan, rawBody)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	body, _ := io.ReadAll(req.Body)
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("body unmarshal: %v", err)
	}
	if got["model"] != "doubao-embedding-text-240715" {
		t.Errorf("model = %v, want doubao-embedding-text-240715 (plan.UpstreamModel must overwrite body)", got["model"])
	}
	if got["input"] != "hello" {
		t.Errorf("input lost in body translation: %v", got["input"])
	}
}

func TestDoubaoArk_BuildEmbeddingRequest_BearerAuth(t *testing.T) {
	a := NewDoubaoArk()
	plan := model.AttemptPlan{
		BaseURL:  "https://ark.cn-beijing.volces.com",
		APIKey:   "vk-secret",
		AuthType: "bearer",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"model":"x","input":"t"}`))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if got, want := req.Header.Get("Authorization"), "Bearer vk-secret"; got != want {
		t.Errorf("auth header = %q, want %q", got, want)
	}
	if req.Header.Get("X-API-Key") != "" {
		t.Errorf("X-API-Key should be empty under bearer auth")
	}
}

func TestDoubaoArk_BuildEmbeddingRequest_XAPIKeyAuth(t *testing.T) {
	a := NewDoubaoArk()
	plan := model.AttemptPlan{
		BaseURL:  "https://proxy.example.com",
		APIKey:   "k",
		AuthType: "x-api-key",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"model":"x","input":"t"}`))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if got := req.Header.Get("X-API-Key"); got != "k" {
		t.Errorf("X-API-Key = %q", got)
	}
	if req.Header.Get("Authorization") != "" {
		t.Errorf("Authorization should be empty under x-api-key auth")
	}
}

func TestDoubaoArk_BuildEmbeddingRequest_UsesOutboundSpec(t *testing.T) {
	a := NewDoubaoArk()
	plan := model.AttemptPlan{
		BaseURL:       "https://ark.cn-beijing.volces.com",
		UpstreamModel: "doubao-embedding-text-240715",
		APIKey:        "vk-x",
		AuthType:      "bearer",
		OutboundSpec: &model.OutboundSpec{
			Method:       "POST",
			PathPrefix:   "/api/v3",
			PathTemplate: "/embeddings",
			AuthScheme:   "bearer",
		},
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"model":"placeholder","input":"hello"}`))
	if err != nil {
		t.Fatalf("BuildEmbeddingRequest: %v", err)
	}
	if want := "https://ark.cn-beijing.volces.com/api/v3/embeddings"; req.URL.String() != want {
		t.Fatalf("url=%q, want %q", req.URL.String(), want)
	}
}

func TestDoubaoArk_BuildEmbeddingRequest_NilOutboundSpecUsesLegacy(t *testing.T) {
	a := NewDoubaoArk()
	plan := model.AttemptPlan{
		BaseURL:       "https://ark.cn-beijing.volces.com",
		UpstreamModel: "doubao-embedding-text-240715",
		APIKey:        "vk-x",
		AuthType:      "bearer",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"model":"placeholder","input":"hello"}`))
	if err != nil {
		t.Fatalf("BuildEmbeddingRequest: %v", err)
	}
	if want := "https://ark.cn-beijing.volces.com/api/v3/embeddings"; req.URL.String() != want {
		t.Fatalf("url=%q, want legacy URL %q", req.URL.String(), want)
	}
}

// joinURL dedup: if a user configures BaseURL with the full embed path
// (as some operators do for clarity), the adapter still produces a clean
// URL with no doubled segments.
func TestDoubaoArk_BuildEmbeddingRequest_DedupesBaseURLOverlap(t *testing.T) {
	a := NewDoubaoArk()
	plan := model.AttemptPlan{
		BaseURL:  "https://ark.cn-beijing.volces.com/api/v3/embeddings",
		APIKey:   "k",
		AuthType: "bearer",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"model":"x","input":"t"}`))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if want := "https://ark.cn-beijing.volces.com/api/v3/embeddings"; req.URL.String() != want {
		t.Errorf("url = %q, want %q (overlap should dedupe)", req.URL.String(), want)
	}
}
