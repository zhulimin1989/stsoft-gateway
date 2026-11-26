package upstream

import (
	"io"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// URL must hit Anthropic's /v1/messages/count_tokens — same shape as
// the /v1/messages adapter but a different path. Sending count_tokens
// body to /v1/messages would trigger an actual generation call.
func TestBuildAnthropicCountTokensRequest_URL(t *testing.T) {
	plan := withAnthropicOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://api.anthropic.com",
		UpstreamModel: "claude-3-5-sonnet-20241022",
		APIKey:        "sk-ant-x",
	})
	plan.OutboundSpec.PathTemplate = "/messages/count_tokens"
	body := []byte(`{"model":"claude-3-5-sonnet","messages":[{"role":"user","content":"hi"}]}`)
	req, err := buildAnthropicCountTokensRequest(plan, body)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://api.anthropic.com/v1/messages/count_tokens"; req.URL.String() != want {
		t.Errorf("url = %q, want %q (must hit /v1/messages/count_tokens NOT /v1/messages)", req.URL.String(), want)
	}
}

// Body forwarded byte-for-byte. count_tokens upstream owns canonical
// token counting; gateway has no business mutating the body.
func TestBuildAnthropicCountTokensRequest_BodyVerbatim(t *testing.T) {
	plan := withAnthropicOutboundSpec(model.AttemptPlan{
		BaseURL: "https://api.anthropic.com", APIKey: "k",
	})
	plan.OutboundSpec.PathTemplate = "/messages/count_tokens"
	body := []byte(`{"model":"claude-3-5-sonnet","system":"you are helpful","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"x"}]}`)
	req, err := buildAnthropicCountTokensRequest(plan, body)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(req.Body)
	if string(got) != string(body) {
		t.Errorf("body modified: got %q, want verbatim %q", got, body)
	}
}

func TestBuildAnthropicCountTokensRequest_Headers(t *testing.T) {
	plan := withAnthropicOutboundSpec(model.AttemptPlan{
		BaseURL: "https://api.anthropic.com",
		APIKey:  "sk-test",
	})
	plan.OutboundSpec.PathTemplate = "/messages/count_tokens"
	req, err := buildAnthropicCountTokensRequest(plan, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("x-api-key"); got != "sk-test" {
		t.Errorf("x-api-key = %q", got)
	}
	if got := req.Header.Get("anthropic-version"); got != "2023-06-01" {
		t.Errorf("anthropic-version default = %q", got)
	}
	if req.Header.Get("anthropic-beta") != "" {
		t.Errorf("beta header should be empty by default")
	}
}

func TestBuildAnthropicCountTokensRequest_APIVersionAndBetaOverride(t *testing.T) {
	plan := withAnthropicOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://api.anthropic.com",
		APIKey:        "k",
		APIVersion:    "2024-10-22",
		AnthropicBeta: "prompt-caching-2024-07-31",
	})
	plan.OutboundSpec.PathTemplate = "/messages/count_tokens"
	req, err := buildAnthropicCountTokensRequest(plan, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := req.Header.Get("anthropic-version"), "2024-10-22"; got != want {
		t.Errorf("anthropic-version = %q, want %q", got, want)
	}
	if got, want := req.Header.Get("anthropic-beta"), "prompt-caching-2024-07-31"; got != want {
		t.Errorf("anthropic-beta = %q, want %q", got, want)
	}
}

func TestBuildAnthropicCountTokensRequest_UsesOutboundSpecPathQueryAndAuth(t *testing.T) {
	plan := withAnthropicOutboundSpec(model.AttemptPlan{
		BaseURL:    "https://proxy.example/gw",
		APIKey:     "bearer-key",
		APIVersion: "2024-10-22",
	})
	plan.OutboundSpec.PathPrefix = "/anthropic/{api_version}"
	plan.OutboundSpec.PathTemplate = "/tokens/count"
	plan.OutboundSpec.QueryTemplate = "trace_model={upstream_model}&api-version={api_version}"
	plan.OutboundSpec.AuthScheme = "bearer"
	plan.UpstreamModel = "claude-3-5-sonnet"

	req, err := buildAnthropicCountTokensRequest(plan, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := req.URL.String(), "https://proxy.example/gw/anthropic/2024-10-22/tokens/count?api-version=2024-10-22&trace_model=claude-3-5-sonnet"; got != want {
		t.Fatalf("url = %q, want %q", got, want)
	}
	if got, want := req.Header.Get("Authorization"), "Bearer bearer-key"; got != want {
		t.Fatalf("Authorization = %q, want %q", got, want)
	}
	if got := req.Header.Get("x-api-key"); got != "" {
		t.Fatalf("x-api-key should be empty under bearer auth, got %q", got)
	}
}
