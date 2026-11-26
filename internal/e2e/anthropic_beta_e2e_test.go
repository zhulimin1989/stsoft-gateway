package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestE2E_AnthropicInbound_BetaHeaderAndAPIVersion(t *testing.T) {
	var gotVersion string
	var gotBeta string
	var gotPath string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotVersion = r.Header.Get("anthropic-version")
		gotBeta = r.Header.Get("anthropic-beta")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_1",
			"type":  "message",
			"model": "claude-3-5-sonnet-20241022",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": "ok"},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 3, "output_tokens": 4},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGatewayWithRoute(model.ModelRoute{
		ProviderID:    "anthropic",
		UpstreamName:  "claude-3-5-sonnet-20241022",
		BaseURL:       up.URL,
		AuthType:      "x-api-key",
		Priority:      1,
		APIVersion:    "2024-10-22",
		AnthropicBeta: "prompt-caching-2024-07-31,extended-cache-ttl-2025-04-11",
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json",
		strings.NewReader(`{"model":"claude-3-5-sonnet","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("expected /v1/messages upstream, got %q", gotPath)
	}
	if gotVersion != "2024-10-22" {
		t.Fatalf("anthropic-version: got %q want 2024-10-22", gotVersion)
	}
	if gotBeta != "prompt-caching-2024-07-31,extended-cache-ttl-2025-04-11" {
		t.Fatalf("anthropic-beta: got %q", gotBeta)
	}
}

func TestE2E_AnthropicCountTokens_BetaHeaderAndAPIVersion(t *testing.T) {
	var gotVersion string
	var gotBeta string
	var gotPath string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotVersion = r.Header.Get("anthropic-version")
		gotBeta = r.Header.Get("anthropic-beta")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"input_tokens": 11})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGatewayWithRoute(model.ModelRoute{
		ProviderID:    "anthropic",
		UpstreamName:  "claude-3-5-sonnet-20241022",
		BaseURL:       up.URL,
		AuthType:      "x-api-key",
		Priority:      1,
		APIVersion:    "2024-10-22",
		AnthropicBeta: "prompt-caching-2024-07-31",
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/messages/count_tokens", "application/json",
		strings.NewReader(`{"model":"claude-3-5-sonnet","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1/messages/count_tokens" {
		t.Fatalf("expected /v1/messages/count_tokens upstream, got %q", gotPath)
	}
	if gotVersion != "2024-10-22" {
		t.Fatalf("anthropic-version: got %q want 2024-10-22", gotVersion)
	}
	if gotBeta != "prompt-caching-2024-07-31" {
		t.Fatalf("anthropic-beta: got %q want prompt-caching-2024-07-31", gotBeta)
	}
}

func TestE2E_AnthropicInboundRenamePreservesNativeMixedContent(t *testing.T) {
	var gotBody []byte

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotBody, err = io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read upstream body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_1",
			"type":  "message",
			"model": "claude-3-5-sonnet-20241022",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": "ok"},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 3, "output_tokens": 4},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGatewayWithRoute(model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet-20241022",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	reqBody := `{
		"model":"claude-3-5-sonnet",
		"max_tokens":16,
		"messages":[{
			"role":"assistant",
			"content":[
				{"type":"text","text":"look"},
				{
					"type":"image",
					"source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="},
					"cache_control":{"type":"ephemeral"}
				},
				{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}}
			]
		}]
	}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, body)
	}
	if len(gotBody) == 0 {
		t.Fatal("upstream did not receive a body")
	}

	var upstream struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string           `json:"role"`
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(gotBody, &upstream); err != nil {
		t.Fatalf("decode upstream body: %v body=%s", err, gotBody)
	}
	if upstream.Model != "claude-3-5-sonnet-20241022" {
		t.Fatalf("upstream model = %q, want renamed model", upstream.Model)
	}
	if len(upstream.Messages) != 1 || len(upstream.Messages[0].Content) != 3 {
		t.Fatalf("unexpected upstream messages: %+v body=%s", upstream.Messages, gotBody)
	}
	image := upstream.Messages[0].Content[1]
	if image["type"] != "image" {
		t.Fatalf("image block was not preserved: %+v body=%s", image, gotBody)
	}
	if _, ok := image["image_url"]; ok {
		t.Fatalf("image block was rewritten to image_url: %+v body=%s", image, gotBody)
	}
	if cc, _ := image["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
		t.Fatalf("cache_control lost from image block: %+v body=%s", image, gotBody)
	}
	toolUse := upstream.Messages[0].Content[2]
	if toolUse["type"] != "tool_use" || toolUse["id"] != "toolu_1" || toolUse["name"] != "get_weather" {
		t.Fatalf("tool_use block not preserved: %+v body=%s", toolUse, gotBody)
	}
}
