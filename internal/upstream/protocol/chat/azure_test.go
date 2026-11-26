package chat

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Azure URL embeds the deployment id in the path AND requires the
// api-version query string. Both must end up in the request exactly.
func TestAzure_BuildRequest_URLContainsDeploymentAndAPIVersion(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://myresource.openai.azure.com",
		UpstreamModel: "gpt-4o-deployment-1",
		APIKey:        "az-key",
		APIVersion:    "2024-10-21",
	}
	std := &model.StandardRequest{Model: "gpt-4o", Messages: []model.StandardMessage{}}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	want := "https://myresource.openai.azure.com/openai/deployments/gpt-4o-deployment-1/chat/completions?api-version=2024-10-21"
	if req.URL.String() != want {
		t.Errorf("url =\n  %q\nwant\n  %q", req.URL.String(), want)
	}
}

func TestAzure_BuildRequest_DefaultAPIVersionWhenEmpty(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://r.openai.azure.com",
		UpstreamModel: "d1",
		APIKey:        "k",
		// APIVersion empty — adapter defaults to 2024-02-01
	}
	std := &model.StandardRequest{Model: "x", Messages: []model.StandardMessage{}}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(req.URL.String(), "api-version=2024-02-01") {
		t.Errorf("url = %q, want default api-version=2024-02-01", req.URL.String())
	}
}

// If BaseURL already includes "/openai" (some operators write it for
// clarity), the adapter must NOT produce a doubled "/openai/openai/"
// path. StripBaseSuffix normalises.
func TestAzure_BuildRequest_BaseURLWithOpenAISuffixDeduped(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://r.openai.azure.com/openai",
		UpstreamModel: "d1",
		APIKey:        "k",
		APIVersion:    "2024-02-01",
	}
	std := &model.StandardRequest{Model: "x", Messages: []model.StandardMessage{}}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(req.URL.String(), "/openai/openai/") {
		t.Errorf("url has duplicated /openai segments: %q", req.URL.String())
	}
}

// Azure uses `api-key` header, NOT `Authorization`. This MUST be exact:
// putting the key in Authorization yields 401 with no useful error.
func TestAzure_BuildRequest_APIKeyHeader(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://r.openai.azure.com",
		UpstreamModel: "d1",
		APIKey:        "az-secret",
		APIVersion:    "2024-02-01",
	}
	std := &model.StandardRequest{Model: "x", Messages: []model.StandardMessage{}}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := req.Header.Get("api-key"), "az-secret"; got != want {
		t.Errorf("api-key = %q, want %q", got, want)
	}
	if req.Header.Get("Authorization") != "" {
		t.Errorf("Authorization must be empty for Azure (got %q)", req.Header.Get("Authorization"))
	}
}

func TestAzure_BuildRequest_UsesOutboundSpec(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://myresource.openai.azure.com",
		UpstreamModel: "gpt-4o-deployment-1",
		APIKey:        "az-secret",
		APIVersion:    "2024-10-21",
		OutboundSpec: &model.OutboundSpec{
			Method:        "POST",
			PathPrefix:    "/openai/deployments/{upstream_model}",
			PathTemplate:  "/chat/completions",
			QueryTemplate: "api-version={api_version}",
			AuthScheme:    "azure-key",
		},
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{Model: "gpt-4o", Messages: []model.StandardMessage{}})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	want := "https://myresource.openai.azure.com/openai/deployments/gpt-4o-deployment-1/chat/completions?api-version=2024-10-21"
	if req.URL.String() != want {
		t.Fatalf("url=%q, want %q", req.URL.String(), want)
	}
	if got := req.Header.Get("api-key"); got != "az-secret" {
		t.Fatalf("api-key=%q, want az-secret", got)
	}
	if got := req.Header.Get("Authorization"); got != "" {
		t.Fatalf("Authorization must be empty for Azure, got %q", got)
	}
}

func TestAzure_BuildRequest_UsesOutboundSpecQueryTemplate(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://myresource.openai.azure.com",
		UpstreamModel: "gpt-4o-deployment-1",
		APIKey:        "az-secret",
		APIVersion:    "2024-10-21",
		OutboundSpec: &model.OutboundSpec{
			Method:        "POST",
			PathPrefix:    "/openai/deployments/{upstream_model}",
			PathTemplate:  "/chat/completions",
			QueryTemplate: "api-version={api_version}&preview=true",
			AuthScheme:    "azure-key",
		},
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{Model: "gpt-4o", Messages: []model.StandardMessage{}})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	want := "api-version=2024-10-21&preview=true"
	if req.URL.RawQuery != want {
		t.Fatalf("query=%q, want %q", req.URL.RawQuery, want)
	}
}

func TestAzure_BuildRequest_NilOutboundSpecUsesLegacy(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://myresource.openai.azure.com",
		UpstreamModel: "legacy-deployment",
		APIKey:        "az-secret",
		APIVersion:    "2024-10-21",
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{Model: "gpt-4o", Messages: []model.StandardMessage{}})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	want := "https://myresource.openai.azure.com/openai/deployments/legacy-deployment/chat/completions?api-version=2024-10-21"
	if req.URL.String() != want {
		t.Fatalf("url=%q, want legacy URL %q", req.URL.String(), want)
	}
}

func TestAzure_BuildRequest_OutboundSpecSlashNormalization(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://myresource.openai.azure.com/openai/",
		UpstreamModel: "d1",
		APIKey:        "az-secret",
		APIVersion:    "2024-10-21",
		OutboundSpec: &model.OutboundSpec{
			PathPrefix:   "/openai/deployments/{upstream_model}/",
			PathTemplate: "/chat/completions",
		},
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{Model: "gpt-4o", Messages: []model.StandardMessage{}})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	want := "https://myresource.openai.azure.com/openai/deployments/d1/chat/completions?api-version=2024-10-21"
	if req.URL.String() != want {
		t.Fatalf("url=%q, want normalized %q", req.URL.String(), want)
	}
}

// max_completion_tokens (o1-series naming) must be remapped to max_tokens
// because Azure silently ignores the modern name and clamps to a small
// default.
func TestAzure_BuildRequest_RemapsMaxCompletionTokens(t *testing.T) {
	a := NewAzure()
	plan := model.AttemptPlan{
		BaseURL:       "https://r.openai.azure.com",
		UpstreamModel: "d1",
		APIKey:        "k",
		APIVersion:    "2024-02-01",
	}
	std := &model.StandardRequest{
		Model:               "x",
		Messages:            []model.StandardMessage{},
		MaxCompletionTokens: 8192,
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(req.Body)
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, present := decoded["max_completion_tokens"]; present {
		t.Errorf("max_completion_tokens must be stripped from body, got %v", decoded["max_completion_tokens"])
	}
	if got, want := decoded["max_tokens"], float64(8192); got != want {
		t.Errorf("max_tokens = %v, want %v (remapped from max_completion_tokens)", got, want)
	}
}

func TestAzure_Name(t *testing.T) {
	if got, want := NewAzure().Name(), "azure_openai_chat"; got != want {
		t.Errorf("Name() = %q, want %q", got, want)
	}
}

// Smoke: response delegation via embedded *OpenAI works (Azure response is
// byte-for-byte OpenAI shape).
func TestAzure_ParseResponse_DelegatesToOpenAI(t *testing.T) {
	a := NewAzure()
	body := []byte(`{
		"id":"az-1","object":"chat.completion","model":"gpt-4o",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
		"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}
	}`)
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ID != "az-1" || resp.Usage.TotalTokens != 6 {
		t.Errorf("delegate parse wrong: %+v", resp)
	}
}
