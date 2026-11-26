package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// TestE2E_AnthropicCountTokens_Passthrough pins the protocol contract for
// POST /v1/messages/count_tokens:
//   - gateway must dispatch to the upstream /v1/messages/count_tokens path
//   - request body must remain Anthropic-shaped and pass through verbatim
//   - response body must be forwarded as-is instead of being reformatted into
//     chat completions / messages envelopes
func TestE2E_AnthropicCountTokens_Passthrough(t *testing.T) {
	var gotPath string
	var gotBody string
	var gotAPIKey string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAPIKey = r.Header.Get("x-api-key")
		bodyBytes, _ := io.ReadAll(r.Body)
		gotBody = string(bodyBytes)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"input_tokens": 17,
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","system":"You are helpful","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages/count_tokens", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1/messages/count_tokens" {
		t.Fatalf("expected upstream /v1/messages/count_tokens, got %q", gotPath)
	}
	if gotAPIKey != "anthropic-secret" {
		t.Fatalf("expected x-api-key auth header, got %q", gotAPIKey)
	}
	if gotBody != body {
		t.Fatalf("gateway modified count_tokens request body.\n got: %s\nwant: %s", gotBody, body)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if _, hasChoices := payload["choices"]; hasChoices {
		t.Fatalf("count_tokens response must not be chat-formatted, got %+v", payload)
	}
	if got := int(payload["input_tokens"].(float64)); got != 17 {
		t.Fatalf("input_tokens = %d, want 17", got)
	}
}

// TestE2E_Rerank_CohereV2 pins /v1/rerank as a first-class dispatched
// endpoint. The gateway accepts the Cohere-shaped canonical request, rewrites
// model to the upstream model, sends it to Cohere V2, then normalizes the
// upstream response back to the gateway-side rerank contract.
func TestE2E_Rerank_CohereV2(t *testing.T) {
	var gotPath string
	var gotAuth string
	var gotBody map[string]any

	events := &reliabilityEventCapture{}
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "rerank-123",
			"results": []any{
				map[string]any{
					"index":           1,
					"relevance_score": 0.91,
					"document":        map[string]any{"text": "osaka is rainy"},
				},
			},
			"meta": map[string]any{
				"api_version":  map[string]any{"version": "2"},
				"billed_units": map[string]any{"search_units": 1},
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newEmbeddingGatewayWithEmitter(
		"rerank-alias",
		model.ModelRoute{
			ProviderID:   "cohere",
			UpstreamName: "rerank-v3.5",
			BaseURL:      up.URL,
			AuthType:     "bearer",
			Priority:     1,
			Capabilities: []string{model.CapabilityRerank},
		},
		[]model.PoolKey{{ID: "k1", ProviderID: "cohere", Plaintext: "cohere-secret", Status: "enabled", Priority: 1}},
		testAdapterRegistry(),
		events,
	))
	defer gateway.Close()

	body := `{"model":"rerank-alias","query":"weather","documents":["tokyo is sunny","osaka is rainy"],"top_n":1,"return_documents":true}`
	resp, err := http.Post(gateway.URL+"/v1/rerank", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v2/rerank" {
		t.Fatalf("expected upstream /v2/rerank, got %q", gotPath)
	}
	if gotAuth != "Bearer cohere-secret" {
		t.Fatalf("expected Bearer auth upstream, got %q", gotAuth)
	}
	if gotBody["model"] != "rerank-v3.5" {
		t.Fatalf("expected upstream model substitution, got %+v", gotBody["model"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["id"] != "rerank-123" || payload["model"] != "rerank-alias" {
		t.Fatalf("unexpected rerank envelope: %+v", payload)
	}
	results, _ := payload["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("expected one rerank result, got %+v", payload)
	}
	first := results[0].(map[string]any)
	if first["index"].(float64) != 1 || first["relevance_score"].(float64) != 0.91 || first["document"] != "osaka is rainy" {
		t.Fatalf("unexpected rerank result: %+v", first)
	}
	usage := payload["usage"].(map[string]any)
	if usage["search_units"].(float64) != 1 {
		t.Fatalf("unexpected rerank usage: %+v", usage)
	}

	usageEvent := waitForUsageEvent(t, events)
	if got := usageEvent.TokenExtras["search_units"]; got != 1 {
		t.Fatalf("UsageEvent.TokenExtras[search_units]=%d, want 1; all=%+v", got, usageEvent.TokenExtras)
	}
	if usageEvent.TokenSource != "provider" {
		t.Fatalf("UsageEvent.TokenSource=%q, want provider", usageEvent.TokenSource)
	}
}

func TestE2E_AnthropicCountTokens_ErrorMatrix(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		retryAfter string
		upstream   string
		wantType   string
		wantCode   string
	}{
		{name: "bad_request", status: http.StatusBadRequest, upstream: `{"type":"error","error":{"type":"invalid_request_error","message":"bad input"}}`, wantType: "invalid_request_error", wantCode: "invalid_request"},
		{name: "rate_limit", status: http.StatusTooManyRequests, retryAfter: "7", upstream: `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`, wantType: "rate_limit_error", wantCode: "rpm_exceeded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if tt.retryAfter != "" {
					w.Header().Set("Retry-After", tt.retryAfter)
				}
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.upstream)
			}))
			defer up.Close()

			gateway := newIPv4TestServer(t, newAnthropicGateway(up.URL, []model.PoolKey{
				{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1},
			}))
			defer gateway.Close()

			resp, err := http.Post(gateway.URL+"/v1/messages/count_tokens", "application/json",
				strings.NewReader(`{"model":"claude-3-5-sonnet","messages":[{"role":"user","content":"hi"}]}`))
			if err != nil {
				t.Fatalf("gateway request failed: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tt.status {
				t.Fatalf("status: got %d want %d", resp.StatusCode, tt.status)
			}
			if tt.retryAfter != "" && resp.Header.Get("Retry-After") != tt.retryAfter {
				t.Fatalf("Retry-After: got %q want %q", resp.Header.Get("Retry-After"), tt.retryAfter)
			}

			var payload struct {
				Type  string `json:"type"`
				Error struct {
					Type string `json:"type"`
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if payload.Type != "error" || payload.Error.Type != tt.wantType || payload.Error.Code != tt.wantCode {
				t.Fatalf("unexpected envelope: %+v want type=%s code=%s", payload, tt.wantType, tt.wantCode)
			}
		})
	}
}

func TestE2E_AnthropicCountTokens_Upstream401And5xx_AnthropicEnvelope(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		upstream string
		wantType string
		wantCode string
	}{
		{
			name:     "auth_error",
			status:   http.StatusUnauthorized,
			upstream: `{"type":"error","error":{"type":"authentication_error","message":"invalid api key"}}`,
			wantType: "authentication_error",
			wantCode: "authentication_error",
		},
		{
			name:     "server_error",
			status:   http.StatusInternalServerError,
			upstream: `{"type":"error","error":{"type":"api_error","message":"internal failure"}}`,
			wantType: "api_error",
			wantCode: "api_error",
		},
		{
			name:     "overloaded_error",
			status:   http.StatusServiceUnavailable,
			upstream: `{"type":"error","error":{"type":"overloaded_error","message":"overloaded"}}`,
			wantType: "overloaded_error",
			wantCode: "overloaded_error",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.upstream)
			}))
			defer up.Close()

			gateway := newIPv4TestServer(t, newAnthropicGateway(up.URL, []model.PoolKey{
				{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1},
			}))
			defer gateway.Close()

			resp, err := http.Post(gateway.URL+"/v1/messages/count_tokens", "application/json",
				strings.NewReader(`{"model":"claude-3-5-sonnet","messages":[{"role":"user","content":"hi"}]}`))
			if err != nil {
				t.Fatalf("gateway request failed: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tt.status {
				t.Fatalf("status: got %d want %d", resp.StatusCode, tt.status)
			}

			var payload struct {
				Type  string `json:"type"`
				Error struct {
					Type string `json:"type"`
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if payload.Type != "error" || payload.Error.Type != tt.wantType || payload.Error.Code != tt.wantCode {
				t.Fatalf("unexpected envelope: %+v want type=%s code=%s", payload, tt.wantType, tt.wantCode)
			}
		})
	}
}
