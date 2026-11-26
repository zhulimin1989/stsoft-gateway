package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

func newOpenAICompatibleProviderGateway(logicalModel string, route model.ModelRoute, keys []model.PoolKey) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel(logicalModel, []model.ModelRoute{defaultRouteCapsIfEmpty(route)})

	pool := model.NewKeyPool()
	pool.SetProviderKeys(route.ProviderID, keys)

	profiles := providerprofile.NewRegistry()
	profiles.Register(providerprofile.OpenAICompatibleProfile(route.ProviderID))
	adapters := upstream.NewDefaultAdapterRegistry(profiles)
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

func TestE2E_ContextWindowExceededRejectedBeforeUpstream(t *testing.T) {
	var upstreamCalls int
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAICompatibleProviderGateway(
		"glm-5.3",
		model.ModelRoute{
			ProviderID:    "zhipu",
			UpstreamName:  "glm-5.3",
			BaseURL:       up.URL,
			AuthType:      "bearer",
			Priority:      1,
			MaxOutput:     128,
			ContextWindow: 100,
			Capabilities:  []string{"chat"},
		},
		[]model.PoolKey{{ID: "k-zhipu", ProviderID: "zhipu", Plaintext: "zhipu-secret", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	body := `{"model":"glm-5.3","messages":[{"role":"user","content":"` + strings.Repeat("context ", 300) + `"}],"max_tokens":16}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		payload, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 400 context rejection, got %d body=%s", resp.StatusCode, payload)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	errObj, _ := payload["error"].(map[string]any)
	if errObj["code"] != "context_length_exceeded" {
		t.Fatalf("expected context_length_exceeded, got %+v", errObj)
	}
	if upstreamCalls != 0 {
		t.Fatalf("context-overflow request must not reach supplier, calls=%d", upstreamCalls)
	}
}

func TestE2E_Kimi_MaxTokensOverMaxOutputRejectedBeforeUpstream(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	var upstreamCalls int
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-kimi", "kimi-k2.6", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "should not be called"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAICompatibleProviderGateway(
		"kimi-k2.6",
		model.ModelRoute{
			ProviderID:    "kimi",
			UpstreamName:  "kimi-k2.6",
			BaseURL:       up.URL,
			AuthType:      "bearer",
			Priority:      1,
			MaxOutput:     256000,
			ContextWindow: 262144,
			Capabilities:  []string{"chat", "tools", "json_mode"},
		},
		[]model.PoolKey{{ID: "k-kimi", ProviderID: "kimi", Plaintext: "kimi-secret", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	body := `{"model":"kimi-k2.6","messages":[{"role":"user","content":"hi"}],"max_tokens":262144}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for max_tokens over model max_output, got %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	errObj, _ := payload["error"].(map[string]any)
	if errObj["code"] != "invalid_param" {
		t.Fatalf("expected invalid_param, got %+v", errObj)
	}
	if errObj["param"] != "max_tokens" {
		t.Fatalf("expected param=max_tokens, got %+v", errObj)
	}
	if !strings.Contains(errObj["message"].(string), "256000") {
		t.Fatalf("expected message to mention max_output 256000, got %+v", errObj["message"])
	}
	if upstreamCalls != 0 {
		t.Fatalf("over-cap request must be rejected before upstream, calls=%d", upstreamCalls)
	}
}

func TestE2E_Kimi_MaxTokensOverMaxOutput_DefaultSameWireLetsUpstreamJudge(t *testing.T) {
	var upstreamCalls int
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-kimi-max", "kimi-k2.6", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "upstream judged"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAICompatibleProviderGateway(
		"kimi-k2.6",
		model.ModelRoute{
			ProviderID:   "kimi",
			UpstreamName: "kimi-k2.6",
			BaseURL:      up.URL,
			AuthType:     "bearer",
			Priority:     1,
			MaxOutput:    256000,
			// Keep context capacity above max_tokens so this test remains
			// scoped to same-wire MaxOutput behavior.
			ContextWindow: 524288,
			Capabilities:  []string{"chat"},
		},
		[]model.PoolKey{{ID: "k-kimi", ProviderID: "kimi", Plaintext: "kimi-secret", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	body := `{"model":"kimi-k2.6","messages":[{"role":"user","content":"hi"}],"max_tokens":262144}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200 from mock upstream, got %d body=%s", resp.StatusCode, b)
	}
	if upstreamCalls != 1 {
		t.Fatalf("upstream calls=%d, want 1", upstreamCalls)
	}
}

func TestE2E_Kimi_MaxTokensAtMaxOutputAllowed(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")

	var upstreamCalls int
	var gotBody map[string]any
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-kimi", "kimi-k2.6", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAICompatibleProviderGateway(
		"kimi-k2.6",
		model.ModelRoute{
			ProviderID:    "kimi",
			UpstreamName:  "kimi-k2.6",
			BaseURL:       up.URL,
			AuthType:      "bearer",
			Priority:      1,
			MaxOutput:     256000,
			ContextWindow: 262144,
			Capabilities:  []string{"chat", "tools", "json_mode"},
		},
		[]model.PoolKey{{ID: "k-kimi", ProviderID: "kimi", Plaintext: "kimi-secret", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	body := `{"model":"kimi-k2.6","messages":[{"role":"user","content":"hi"}],"max_tokens":256000}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 at max_output boundary, got %d", resp.StatusCode)
	}
	if upstreamCalls != 1 {
		t.Fatalf("expected one upstream call at boundary, got %d", upstreamCalls)
	}
	if gotBody["max_completion_tokens"] != float64(256000) {
		t.Fatalf("expected max_completion_tokens=256000 upstream, got body=%+v", gotBody)
	}
	if _, ok := gotBody["max_tokens"]; ok {
		t.Fatalf("OpenAI-compatible upstream must receive max_completion_tokens, not max_tokens: %+v", gotBody)
	}
}
