package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestE2E_OpenAIParams_StrictForwarding(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	var gotBody map[string]any
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode upstream body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-params", "gpt-5.4-upstream", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAICompatibleProviderGateway(
		"gpt-5.4",
		model.ModelRoute{
			ProviderID:    "openai",
			UpstreamName:  "gpt-5.4-upstream",
			BaseURL:       up.URL,
			AuthType:      "bearer",
			Priority:      1,
			MaxOutput:     128000,
			ContextWindow: 1050000,
			Capabilities:  []string{"chat", "tools", "reasoning"},
		},
		[]model.PoolKey{{ID: "k-openai", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	body := `{
		"model":"gpt-5.4",
		"messages":[{"role":"user","content":"hi"}],
		"max_tokens":2048,
		"seed":42,
		"temperature":0.2,
		"top_p":0.8,
		"frequency_penalty":0.1,
		"presence_penalty":0.2,
		"logit_bias":{"123":-1,"456":2},
		"metadata":{"tenant":"acme"},
		"tags":["internal"],
		"reasoning_effort":"high",
		"service_tier":"priority"
	}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var payload map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&payload)
		t.Fatalf("expected 200, got %d body=%+v", resp.StatusCode, payload)
	}

	assertJSONNumber(t, gotBody, "max_completion_tokens", 2048)
	if _, ok := gotBody["max_tokens"]; ok {
		t.Fatalf("max_tokens must be rewritten to max_completion_tokens, got %+v", gotBody)
	}
	assertJSONNumber(t, gotBody, "seed", 42)
	assertJSONNumber(t, gotBody, "temperature", 0.2)
	assertJSONNumber(t, gotBody, "top_p", 0.8)
	assertJSONNumber(t, gotBody, "frequency_penalty", 0.1)
	assertJSONNumber(t, gotBody, "presence_penalty", 0.2)
	if gotBody["reasoning_effort"] != "high" {
		t.Fatalf("expected reasoning_effort=high, got body=%+v", gotBody)
	}
	bias, ok := gotBody["logit_bias"].(map[string]any)
	if !ok || bias["123"] != float64(-1) || bias["456"] != float64(2) {
		t.Fatalf("expected logit_bias to be preserved, got body=%+v", gotBody)
	}
	for _, stripped := range []string{"metadata", "tags", "service_tier"} {
		if _, ok := gotBody[stripped]; ok {
			t.Fatalf("%s must not be forwarded upstream under current policy, got body=%+v", stripped, gotBody)
		}
	}
}

func assertJSONNumber(t *testing.T, body map[string]any, key string, want float64) {
	t.Helper()
	got, ok := body[key].(float64)
	if !ok || got != want {
		t.Fatalf("expected %s=%v, got body=%+v", key, want, body)
	}
}

func TestE2E_RequestParamPolicyRejectBlocksUpstreamCall(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	var upstreamCalls atomic.Int32
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-policy", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "should not be called"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newProviderChatGateway(
		"gpt-4o",
		model.ModelRoute{
			ProviderID:   "openai",
			UpstreamName: "gpt-4o",
			BaseURL:      up.URL,
			AuthType:     "bearer",
			Priority:     1,
			Capabilities: []string{"chat"},
			RequestParamPolicy: map[string]capabilityprofile.RequestParamPolicy{
				"n": {
					Category:         capabilityprofile.ParamPolicyCategoryGenerationCount,
					UpstreamBehavior: capabilityprofile.ParamPolicyUpstreamFixed,
					FixedValue:       "1",
					OnEqual:          capabilityprofile.ParamPolicyActionOmit,
					OnMismatch:       capabilityprofile.ParamPolicyActionReject,
				},
			},
		},
		[]model.PoolKey{{ID: "k-openai", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{
		"model":"gpt-4o",
		"messages":[{"role":"user","content":"hi"}],
		"n":2
	}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d body=%s", resp.StatusCode, body)
	}
	var payload struct {
		Error struct {
			Type  string `json:"type"`
			Code  string `json:"code"`
			Param string `json:"param"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode response: %v body=%s", err, body)
	}
	if payload.Error.Type != "invalid_request_error" || payload.Error.Code != "unsupported_param" || payload.Error.Param != "n" {
		t.Fatalf("unexpected error payload: %+v body=%s", payload, body)
	}
	if got := upstreamCalls.Load(); got != 0 {
		t.Fatalf("mock upstream calls = %d, want 0", got)
	}
}
