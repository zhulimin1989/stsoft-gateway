package embed

import (
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestAzure_URLContainsDeploymentAndAPIVersion(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://r.openai.azure.com",
		UpstreamModel: "ada-002-deployment",
		APIKey:        "k",
		APIVersion:    "2024-10-21",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"t","model":"m"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "https://r.openai.azure.com/openai/deployments/ada-002-deployment/embeddings?api-version=2024-10-21"
	if req.URL.String() != want {
		t.Errorf("url =\n  %q\nwant\n  %q", req.URL.String(), want)
	}
}

func TestAzure_DefaultAPIVersion(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://r.openai.azure.com",
		UpstreamModel: "d",
		APIKey:        "k",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"t","model":"m"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(req.URL.String(), "api-version=2024-02-01") {
		t.Errorf("expected default api-version=2024-02-01, got %q", req.URL.String())
	}
}

func TestAzure_APIKeyHeader(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://r.openai.azure.com",
		UpstreamModel: "d",
		APIKey:        "az-secret",
		APIVersion:    "2024-02-01",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"t","model":"m"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("api-key"); got != "az-secret" {
		t.Errorf("api-key = %q", got)
	}
	if req.Header.Get("Authorization") != "" {
		t.Error("Authorization must be empty for Azure")
	}
}

func TestAzure_UsesOutboundSpec(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://r.openai.azure.com",
		UpstreamModel: "ada-002-deployment",
		APIKey:        "az-secret",
		APIVersion:    "2024-10-21",
		OutboundSpec: &model.OutboundSpec{
			Method:        "POST",
			PathPrefix:    "/openai/deployments/{upstream_model}",
			PathTemplate:  "/embeddings",
			QueryTemplate: "api-version={api_version}",
			AuthScheme:    "azure-key",
		},
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"t","model":"m"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "https://r.openai.azure.com/openai/deployments/ada-002-deployment/embeddings?api-version=2024-10-21"
	if req.URL.String() != want {
		t.Fatalf("url=%q, want %q", req.URL.String(), want)
	}
	if got := req.Header.Get("api-key"); got != "az-secret" {
		t.Fatalf("api-key=%q, want az-secret", got)
	}
}

func TestAzure_UsesOutboundSpecQueryTemplate(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://r.openai.azure.com",
		UpstreamModel: "ada-002-deployment",
		APIKey:        "az-secret",
		APIVersion:    "2024-10-21",
		OutboundSpec: &model.OutboundSpec{
			Method:        "POST",
			PathPrefix:    "/openai/deployments/{upstream_model}",
			PathTemplate:  "/embeddings",
			QueryTemplate: "api-version={api_version}&preview=true",
			AuthScheme:    "azure-key",
		},
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"t","model":"m"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "api-version=2024-10-21&preview=true"
	if req.URL.RawQuery != want {
		t.Fatalf("query=%q, want %q", req.URL.RawQuery, want)
	}
}

func TestAzure_NilOutboundSpecUsesLegacy(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://r.openai.azure.com",
		UpstreamModel: "legacy-deployment",
		APIKey:        "az-secret",
		APIVersion:    "2024-10-21",
	}
	req, err := a.BuildEmbeddingRequest(plan, []byte(`{"input":"t","model":"m"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "https://r.openai.azure.com/openai/deployments/legacy-deployment/embeddings?api-version=2024-10-21"
	if req.URL.String() != want {
		t.Fatalf("url=%q, want legacy URL %q", req.URL.String(), want)
	}
}

func TestAzure_Name(t *testing.T) {
	if got, want := NewAzure().Name(), "azure_openai_embed"; got != want {
		t.Errorf("Name() = %q, want %q", got, want)
	}
}
