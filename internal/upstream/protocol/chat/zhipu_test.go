package chat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestZhipu_BuildRequest_URLIsPaasV4(t *testing.T) {
	a := NewZhipu()
	std := &model.StandardRequest{
		Model:    "glm-4",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	plan := model.AttemptPlan{
		BaseURL:       "https://open.bigmodel.cn",
		UpstreamModel: "glm-4",
		APIKey:        "id.secret",
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://open.bigmodel.cn/api/paas/v4/chat/completions"; req.URL.String() != want {
		t.Errorf("url = %q, want %q", req.URL.String(), want)
	}
}

// P1-4: id.secret format → JWT generated; resulting token has 3 parts.
func TestZhipu_JWTAuthForDottedKey(t *testing.T) {
	a := NewZhipu()
	std := &model.StandardRequest{Model: "glm-4", Messages: []model.StandardMessage{}}
	plan := model.AttemptPlan{
		BaseURL: "https://open.bigmodel.cn",
		APIKey:  "myid.mysecret",
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	auth := req.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		t.Fatalf("auth = %q, want Bearer prefix", auth)
	}
	token := strings.TrimPrefix(auth, "Bearer ")
	if got := len(strings.Split(token, ".")); got != 3 {
		t.Errorf("JWT parts = %d, want 3", got)
	}
}

// P1-4: keys without exactly one '.' pass through as Bearer.
func TestZhipu_BearerForNonDottedKey(t *testing.T) {
	a := NewZhipu()
	std := &model.StandardRequest{Model: "glm-4", Messages: []model.StandardMessage{}}
	plan := model.AttemptPlan{
		BaseURL: "https://open.bigmodel.cn",
		APIKey:  "plain-bearer-no-dot",
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("Bearer-mode should succeed: %v", err)
	}
	if got, want := req.Header.Get("Authorization"), "Bearer plain-bearer-no-dot"; got != want {
		t.Errorf("auth = %q, want %q", got, want)
	}
}

// P1-4: pre-issued JWT (two dots) passes through, NOT re-signed.
func TestZhipu_BearerForMultiDotKey(t *testing.T) {
	a := NewZhipu()
	std := &model.StandardRequest{Model: "glm-4", Messages: []model.StandardMessage{}}
	preIssued := "eyJhbGciOiJIUzI1NiJ9.eyJhcGlfa2V5IjoieCJ9.signaturepart"
	plan := model.AttemptPlan{
		BaseURL: "https://open.bigmodel.cn",
		APIKey:  preIssued,
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := req.Header.Get("Authorization"), "Bearer "+preIssued; got != want {
		t.Errorf("auth = %q, want pass-through", got)
	}
}

func TestZhipu_Name(t *testing.T) {
	if got, want := NewZhipu().Name(), "zhipu_v4_chat"; got != want {
		t.Errorf("Name() = %q, want %q", got, want)
	}
}

// P1-3: when std.Reasoning is set, body must carry Zhipu's `thinking`
// field, NOT OpenAI's `reasoning_effort`. This is the wire-level
// divergence Zhipu V4 (GLM-4.7+) requires.
func TestZhipu_BuildRequest_NativeThinkingFromReasoning(t *testing.T) {
	a := NewZhipu()
	std := &model.StandardRequest{
		Model:     "glm-4.7",
		Messages:  []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Reasoning: &model.Reasoning{Effort: "high"},
	}
	plan := model.AttemptPlan{
		BaseURL:       "https://open.bigmodel.cn",
		UpstreamModel: "glm-4.7",
		APIKey:        "id.secret",
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, req.ContentLength)
	if req.Body != nil {
		_, _ = req.Body.Read(body)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("body unmarshal: %v", err)
	}
	if _, has := got["reasoning_effort"]; has {
		t.Errorf("reasoning_effort should be stripped from Zhipu body, got: %v", got["reasoning_effort"])
	}
	thinking, ok := got["thinking"].(map[string]any)
	if !ok {
		t.Fatalf("body.thinking must be an object, got %T: %v", got["thinking"], got["thinking"])
	}
	if thinking["type"] != "enabled" {
		t.Errorf("thinking.type = %v, want enabled", thinking["type"])
	}
}

// No reasoning intent → no thinking field. Old GLM models that don't
// understand `thinking` keep seeing a clean OpenAI body.
func TestZhipu_BuildRequest_NoReasoning_NoThinkingField(t *testing.T) {
	a := NewZhipu()
	std := &model.StandardRequest{
		Model:    "glm-4",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	plan := model.AttemptPlan{
		BaseURL:       "https://open.bigmodel.cn",
		UpstreamModel: "glm-4",
		APIKey:        "id.secret",
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, req.ContentLength)
	if req.Body != nil {
		_, _ = req.Body.Read(body)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if _, has := got["thinking"]; has {
		t.Errorf("thinking field must be absent when no reasoning intent, got: %v", got["thinking"])
	}
}

// Reasoning expressed via BudgetTokens (no Effort) still triggers
// thinking enable — gateway's unified intent layer abstracts the
// per-provider expression difference.
func TestZhipu_BuildRequest_BudgetTokensAlsoEnablesThinking(t *testing.T) {
	a := NewZhipu()
	std := &model.StandardRequest{
		Model:     "glm-4.7",
		Messages:  []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Reasoning: &model.Reasoning{BudgetTokens: 8192},
	}
	plan := model.AttemptPlan{
		BaseURL:       "https://open.bigmodel.cn",
		UpstreamModel: "glm-4.7",
		APIKey:        "id.secret",
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, req.ContentLength)
	if req.Body != nil {
		_, _ = req.Body.Read(body)
	}
	var got map[string]any
	_ = json.Unmarshal(body, &got)
	if got["thinking"] == nil {
		t.Errorf("thinking must be enabled even when intent expressed via BudgetTokens")
	}
}

// Smoke: response delegation via embedded *OpenAI works.
func TestZhipu_ParseResponse_DelegatesToOpenAI(t *testing.T) {
	a := NewZhipu()
	body := []byte(`{
		"id":"glm-1","object":"chat.completion","model":"glm-4",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
		"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}
	}`)
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.ID != "glm-1" || resp.Usage.TotalTokens != 4 {
		t.Errorf("delegate parse wrong: %+v", resp)
	}
}
