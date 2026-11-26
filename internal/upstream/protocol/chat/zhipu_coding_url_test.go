package chat

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/capabilityspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-27 #69 reproducer: a multi-binding Zhipu provider declaring
// ApiTypes=["glm","glm_coding"] resolved the api_type correctly in the
// planner (plan.ResolvedApiType="glm_coding") but the adapter hardcoded
// the outbound path "/api/paas/v4/chat/completions" — so glm_coding
// requests hit the std GLM URL instead of the coding endpoint
// "/api/coding/paas/v4/chat/completions". The binding was cosmetic.
//
// Post-fix contract: the outbound path is derived from the api_type's
// Profile.OutboundPathPrefix, so glm vs glm_coding actually diverge on
// the wire. Legacy single-binding callers (empty ResolvedApiType) keep
// the std GLM path.

func TestZhipu_BuildRequestRaw_GLMCoding_UsesCodingPath(t *testing.T) {
	a := &Zhipu{}
	plan := model.AttemptPlan{
		ProviderID:      "zhipu",
		UpstreamModel:   "glm-4",
		BaseURL:         "https://open.bigmodel.cn",
		APIKey:          "id.secret",
		ResolvedApiType: "glm_coding",
	}
	req, err := a.BuildRequestRaw(plan, []byte(`{"model":"glm-4","messages":[]}`))
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	got := req.URL.String()
	if !strings.Contains(got, "/api/coding/paas/v4/chat/completions") {
		t.Errorf("glm_coding must hit the coding endpoint; got %q", got)
	}
}

func TestZhipu_BuildRequestRaw_StdGLM_UsesStdPath(t *testing.T) {
	a := &Zhipu{}
	for _, apiType := range []string{"glm", ""} { // "" = legacy / probe path
		plan := model.AttemptPlan{
			ProviderID:      "zhipu",
			UpstreamModel:   "glm-4",
			BaseURL:         "https://open.bigmodel.cn",
			APIKey:          "id.secret",
			ResolvedApiType: apiType,
		}
		req, err := a.BuildRequestRaw(plan, []byte(`{"model":"glm-4","messages":[]}`))
		if err != nil {
			t.Fatalf("BuildRequestRaw(api_type=%q): %v", apiType, err)
		}
		got := req.URL.String()
		if !strings.Contains(got, "/api/paas/v4/chat/completions") {
			t.Errorf("api_type=%q must hit std GLM endpoint; got %q", apiType, got)
		}
		if strings.Contains(got, "/api/coding/") {
			t.Errorf("api_type=%q must NOT hit coding endpoint; got %q", apiType, got)
		}
	}
}

func TestZhipu_BuildRequestRaw_UsesOutboundSpec(t *testing.T) {
	a := &Zhipu{}
	plan := model.AttemptPlan{
		ProviderID:    "zhipu",
		UpstreamModel: "glm-4",
		BaseURL:       "https://open.bigmodel.cn",
		APIKey:        "plain-token",
		OutboundSpec: &model.OutboundSpec{
			Method:       "POST",
			PathPrefix:   "/api/coding/paas/v4",
			PathTemplate: "/chat/completions",
			AuthScheme:   "jwt-or-bearer",
		},
	}
	req, err := a.BuildRequestRaw(plan, []byte(`{"model":"glm-4","messages":[]}`))
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	if want := "https://open.bigmodel.cn/api/coding/paas/v4/chat/completions"; req.URL.String() != want {
		t.Fatalf("url=%s, want %s", req.URL.String(), want)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer plain-token" {
		t.Fatalf("Authorization=%q, want Bearer plain-token", got)
	}
}

func TestZhipu_BuildRequestRaw_NilOutboundSpecUsesLegacy(t *testing.T) {
	a := &Zhipu{}
	plan := model.AttemptPlan{
		ProviderID:      "zhipu",
		UpstreamModel:   "glm-4",
		BaseURL:         "https://open.bigmodel.cn",
		APIKey:          "plain-token",
		ResolvedApiType: "glm",
	}
	req, err := a.BuildRequestRaw(plan, []byte(`{"model":"glm-4","messages":[]}`))
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	if want := "https://open.bigmodel.cn/api/paas/v4/chat/completions"; req.URL.String() != want {
		t.Fatalf("url=%s, want legacy URL %s", req.URL.String(), want)
	}
}

func TestZhipu_BuildRequestRaw_OutboundSpecSlashNormalization(t *testing.T) {
	a := &Zhipu{}
	plan := model.AttemptPlan{
		ProviderID:    "zhipu",
		UpstreamModel: "glm-4",
		BaseURL:       "https://open.bigmodel.cn/api/coding/",
		APIKey:        "plain-token",
		OutboundSpec: &model.OutboundSpec{
			PathPrefix:   "/api/coding/paas/v4/",
			PathTemplate: "/chat/completions",
		},
	}
	req, err := a.BuildRequestRaw(plan, []byte(`{"model":"glm-4","messages":[]}`))
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	if want := "https://open.bigmodel.cn/api/coding/paas/v4/chat/completions"; req.URL.String() != want {
		t.Fatalf("url=%s, want normalized %s", req.URL.String(), want)
	}
}

func TestZhipu_BuildRequestRaw_OutboundSpecEmptyPathPrefixUsesProfileDefault(t *testing.T) {
	a := &Zhipu{}
	plan := model.AttemptPlan{
		ProviderID:      "zhipu",
		UpstreamModel:   "glm-4",
		BaseURL:         "https://open.bigmodel.cn",
		APIKey:          "plain-token",
		ResolvedApiType: "glm",
		OutboundSpec: &model.OutboundSpec{
			PathTemplate: "/chat/completions",
			AuthScheme:   bindingspec.AuthBearer,
		},
	}
	req, err := a.BuildRequestRaw(plan, []byte(`{"model":"glm-4","messages":[]}`))
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	if want := "https://open.bigmodel.cn/api/paas/v4/chat/completions"; req.URL.String() != want {
		t.Fatalf("url=%s, want profile fallback URL %s", req.URL.String(), want)
	}
}

func TestZhipu_BuildRequestRaw_OutboundSpecEmptyPathPrefixUsesResolvedCodingProfile(t *testing.T) {
	a := &Zhipu{}
	plan := model.AttemptPlan{
		ProviderID:      "zhipu",
		UpstreamModel:   "glm-4",
		BaseURL:         "https://open.bigmodel.cn",
		APIKey:          "plain-token",
		ResolvedApiType: "glm_coding",
		OutboundSpec: &model.OutboundSpec{
			PathTemplate: "/chat/completions",
			AuthScheme:   bindingspec.AuthBearer,
		},
	}
	req, err := a.BuildRequestRaw(plan, []byte(`{"model":"glm-4","messages":[]}`))
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	if want := "https://open.bigmodel.cn/api/coding/paas/v4/chat/completions"; req.URL.String() != want {
		t.Fatalf("url=%s, want coding profile fallback URL %s", req.URL.String(), want)
	}
}

func TestZhipu_BuildRequestRaw_ExplicitBearerDoesNotUseDottedKeyHeuristic(t *testing.T) {
	a := &Zhipu{}
	plan := model.AttemptPlan{
		ProviderID:    "zhipu",
		UpstreamModel: "glm-4",
		BaseURL:       "https://open.bigmodel.cn",
		APIKey:        "id.secret",
		OutboundSpec: &model.OutboundSpec{
			PathPrefix:   "/api/paas/v4",
			PathTemplate: "/chat/completions",
			AuthScheme:   bindingspec.AuthBearer,
		},
	}
	req, err := a.BuildRequestRaw(plan, []byte(`{"model":"glm-4","messages":[]}`))
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	if got, want := req.Header.Get("Authorization"), "Bearer id.secret"; got != want {
		t.Fatalf("Authorization=%q, want %q", got, want)
	}
}

func TestZhipu_BuildRequestRaw_ExplicitJWTOrBearerSignsDottedKey(t *testing.T) {
	a := &Zhipu{}
	plan := model.AttemptPlan{
		ProviderID:    "zhipu",
		UpstreamModel: "glm-4",
		BaseURL:       "https://open.bigmodel.cn",
		APIKey:        "id.secret",
		OutboundSpec: &model.OutboundSpec{
			PathPrefix:   "/api/paas/v4",
			PathTemplate: "/chat/completions",
			AuthScheme:   bindingspec.AuthJWTOrBearer,
		},
	}
	req, err := a.BuildRequestRaw(plan, []byte(`{"model":"glm-4","messages":[]}`))
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	auth := req.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		t.Fatalf("Authorization=%q, want Bearer token", auth)
	}
	token := strings.TrimPrefix(auth, "Bearer ")
	if got := len(strings.Split(token, ".")); got != 3 {
		t.Fatalf("JWT parts=%d, want 3; token=%q", got, token)
	}
}

func TestZhipu_BuildRequest_StreamingToolsInjectsToolStream(t *testing.T) {
	a := NewZhipu()
	std := &model.StandardRequest{
		Model:    "glm-4.5",
		Stream:   true,
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"use the tool"`)}},
		Tools: []model.StandardTool{{
			Type: "function",
			Function: model.ToolFunction{
				Name:       "calculate",
				Parameters: json.RawMessage(`{"type":"object"}`),
			},
		}},
	}
	plan := model.AttemptPlan{
		ProviderID:    "zhipu",
		UpstreamModel: "glm-4.5",
		BaseURL:       "https://open.bigmodel.cn",
		APIKey:        "plain-token",
		OutboundSpec: &model.OutboundSpec{
			PathPrefix:    "/api/paas/v4",
			PathTemplate:  "/chat/completions",
			AuthScheme:    bindingspec.AuthBearer,
			TranslatorKey: bindingspec.TranslatorStandardToOpenAI,
		},
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	body := readZhipuRequestJSONBody(t, req)
	if got := body["tool_stream"]; got == nil || string(got) != "true" {
		t.Fatalf("tool_stream=%s, want true; body=%v", got, body)
	}
}

func TestZhipu_BuildRequestRaw_StreamingToolsInjectsToolStream(t *testing.T) {
	a := &Zhipu{}
	plan := model.AttemptPlan{
		ProviderID:    "zhipu",
		UpstreamModel: "glm-4.5",
		BaseURL:       "https://open.bigmodel.cn",
		APIKey:        "plain-token",
		OutboundSpec: &model.OutboundSpec{
			PathPrefix:   "/api/paas/v4",
			PathTemplate: "/chat/completions",
			AuthScheme:   bindingspec.AuthBearer,
		},
	}
	req, err := a.BuildRequestRaw(plan, []byte(`{"model":"glm-4.5","stream":true,"tools":[{"type":"function","function":{"name":"calculate"}}],"messages":[]}`))
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	body := readZhipuRequestJSONBody(t, req)
	if got := body["tool_stream"]; got == nil || string(got) != "true" {
		t.Fatalf("tool_stream=%s, want true; body=%v", got, body)
	}
}

func TestZhipu_BuildRequest_BindingAdaptThinkingInjectsDisabledWhenClientDidNotRequestReasoning(t *testing.T) {
	a := NewZhipu()
	std := &model.StandardRequest{
		Model:    "glm-4.5",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	plan := model.AttemptPlan{
		ProviderID:    "zhipu",
		UpstreamModel: "glm-4.5",
		BaseURL:       "https://open.bigmodel.cn",
		APIKey:        "plain-token",
		OutboundSpec: &model.OutboundSpec{
			PathPrefix:    "/api/paas/v4",
			PathTemplate:  "/chat/completions",
			AuthScheme:    bindingspec.AuthBearer,
			TranslatorKey: bindingspec.TranslatorStandardToOpenAI,
			RequestFieldDisposition: map[string]string{
				capabilityspec.ParamThinking: capabilityprofile.FieldActionAdapt,
			},
		},
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	body := readZhipuRequestJSONBody(t, req)
	var thinking struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(body["thinking"], &thinking); err != nil {
		t.Fatalf("thinking unmarshal: %v; body=%v", err, body)
	}
	if thinking.Type != "disabled" {
		t.Fatalf("thinking.type=%q, want disabled; body=%v", thinking.Type, body)
	}
}

func readZhipuRequestJSONBody(t *testing.T, req *http.Request) map[string]json.RawMessage {
	t.Helper()
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("read request body: %v", err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(body, &object); err != nil {
		t.Fatalf("unmarshal request body: %v; raw=%s", err, body)
	}
	return object
}
