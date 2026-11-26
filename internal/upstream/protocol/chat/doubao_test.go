package chat

import (
	"encoding/json"
	"io"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// The whole point of this adapter is the URL fork. Pinning that is the
// single most important assertion — Doubao's /api/v3/chat/completions is
// non-negotiable, /v1/chat/completions on the Ark endpoint 404s.
func TestDoubao_BuildRequest_URLIsArkV3(t *testing.T) {
	a := NewDoubao()
	plan := model.AttemptPlan{
		BaseURL:       "https://ark.cn-beijing.volces.com",
		UpstreamModel: "doubao-pro-32k",
		APIKey:        "vk-test",
	}
	std := &model.StandardRequest{
		Model:    "doubao-pro-32k",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if want := "https://ark.cn-beijing.volces.com/api/v3/chat/completions"; req.URL.String() != want {
		t.Errorf("url = %q, want %q (Doubao Ark lives under /api/v3/, NOT /v1/)", req.URL.String(), want)
	}
}

// Doubao Bearer-only — even when the plan's AuthType says x-api-key,
// Doubao's wire contract is Bearer. The legacy adapter was Bearer-hardcoded;
// preserve that.
func TestDoubao_BuildRequest_BearerHardcoded(t *testing.T) {
	a := NewDoubao()
	plan := model.AttemptPlan{
		BaseURL:  "https://ark.cn-beijing.volces.com",
		APIKey:   "vk-secret",
		AuthType: "x-api-key", // intentional: misconfigured plan
	}
	std := &model.StandardRequest{Model: "doubao", Messages: []model.StandardMessage{}}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if got, want := req.Header.Get("Authorization"), "Bearer vk-secret"; got != want {
		t.Errorf("Authorization = %q, want %q (Doubao is Bearer-only on the wire)", got, want)
	}
	if req.Header.Get("X-API-Key") != "" {
		t.Errorf("X-API-Key should be empty; Doubao adapter must not honour x-api-key plan override")
	}
}

func TestDoubao_BuildRequest_UpstreamModelSubstituted(t *testing.T) {
	a := NewDoubao()
	plan := model.AttemptPlan{
		BaseURL:       "https://ark.cn-beijing.volces.com",
		UpstreamModel: "doubao-pro-256k",
		APIKey:        "k",
	}
	std := &model.StandardRequest{
		Model:    "client-asked-for-this",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	body, _ := io.ReadAll(req.Body)
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("body unmarshal: %v", err)
	}
	if decoded["model"] != "doubao-pro-256k" {
		t.Errorf("body.model = %v, want doubao-pro-256k (UpstreamModel wins)", decoded["model"])
	}
}

func TestDoubao_BuildRequest_UsesOutboundSpec(t *testing.T) {
	a := NewDoubao()
	plan := model.AttemptPlan{
		BaseURL:       "https://ark.cn-beijing.volces.com",
		UpstreamModel: "doubao-pro-32k",
		APIKey:        "vk-secret",
		AuthType:      "x-api-key",
		OutboundSpec: &model.OutboundSpec{
			Method:       "POST",
			PathPrefix:   "/api/v3",
			PathTemplate: "/chat/completions",
			AuthScheme:   "bearer",
		},
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{
		Model:    "doubao-pro-32k",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if want := "https://ark.cn-beijing.volces.com/api/v3/chat/completions"; req.URL.String() != want {
		t.Fatalf("url=%q, want %q", req.URL.String(), want)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer vk-secret" {
		t.Fatalf("Authorization=%q, want Bearer vk-secret", got)
	}
	if got := req.Header.Get("X-API-Key"); got != "" {
		t.Fatalf("X-API-Key must stay empty for Doubao, got %q", got)
	}
}

func TestDoubao_BuildRequest_NilOutboundSpecUsesLegacy(t *testing.T) {
	a := NewDoubao()
	plan := model.AttemptPlan{
		BaseURL:       "https://ark.cn-beijing.volces.com",
		UpstreamModel: "doubao-pro-32k",
		APIKey:        "vk-secret",
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{
		Model:    "doubao-pro-32k",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if want := "https://ark.cn-beijing.volces.com/api/v3/chat/completions"; req.URL.String() != want {
		t.Fatalf("url=%q, want legacy URL %q", req.URL.String(), want)
	}
}

func TestDoubao_BuildRequest_OutboundSpecSlashNormalization(t *testing.T) {
	a := NewDoubao()
	plan := model.AttemptPlan{
		BaseURL:       "https://ark.cn-beijing.volces.com/api/",
		UpstreamModel: "doubao-pro-32k",
		APIKey:        "vk-secret",
		OutboundSpec: &model.OutboundSpec{
			PathPrefix:   "/api/v3/",
			PathTemplate: "/chat/completions",
		},
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{
		Model:    "doubao-pro-32k",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if want := "https://ark.cn-beijing.volces.com/api/v3/chat/completions"; req.URL.String() != want {
		t.Fatalf("url=%q, want normalized %q", req.URL.String(), want)
	}
}

func TestDoubao_BuildRequestRaw_PassesBytesThrough(t *testing.T) {
	a := NewDoubao()
	plan := model.AttemptPlan{
		BaseURL: "https://ark.cn-beijing.volces.com",
		APIKey:  "k",
	}
	rawBody := []byte(`{"model":"doubao","messages":[]}`)
	req, err := a.BuildRequestRaw(plan, rawBody)
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	got, _ := io.ReadAll(req.Body)
	if string(got) != string(rawBody) {
		t.Errorf("body modified: got %q, want %q", got, rawBody)
	}
}

func TestDoubao_Name(t *testing.T) {
	if got, want := NewDoubao().Name(), "doubao_ark_chat"; got != want {
		t.Errorf("Name() = %q, want %q", got, want)
	}
}

// Doubao reuses OpenAI's response parsing via embedding. Smoke-test that
// the delegation path works — promoted ParseResponse method must hit the
// OpenAI implementation, not return zero.
func TestDoubao_ParseResponse_DelegatesToOpenAI(t *testing.T) {
	a := NewDoubao()
	body := []byte(`{
		"id":"doubao-1","object":"chat.completion","model":"doubao-pro-32k",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
		"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}
	}`)
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if resp.ID != "doubao-1" || resp.Usage.PromptTokens != 10 || resp.Usage.CompletionTokens != 2 {
		t.Errorf("delegate parse wrong: %+v / usage=%+v", resp, resp.Usage)
	}
}

func TestDoubao_ParseSSEEvent_DelegatesToOpenAI(t *testing.T) {
	a := NewDoubao()
	line := []byte(`data: {"id":"d1","object":"chat.completion.chunk","model":"doubao","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":""}]}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatalf("ParseSSEEvent: %v", err)
	}
	if ev == nil || ev.TextDelta != "hi" {
		t.Errorf("delegate SSE parse wrong: %+v", ev)
	}
}
