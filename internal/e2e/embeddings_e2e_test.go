package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

func newEmbeddingGateway(logicalModel string, route model.ModelRoute, keys []model.PoolKey, adapters *upstream.AdapterRegistry) http.Handler {
	return newEmbeddingGatewayWithEmitter(logicalModel, route, keys, adapters, nil)
}

func newEmbeddingGatewayWithEmitter(logicalModel string, route model.ModelRoute, keys []model.PoolKey, adapters *upstream.AdapterRegistry, emitter observe.EventEmitter) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel(logicalModel, []model.ModelRoute{route})

	pool := model.NewKeyPool()
	pool.SetProviderKeys(route.ProviderID, keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, emitter, nil, adapters, nil)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil, ingress.ServerOptions{Emitter: emitter})
	return srv.Handler()
}

// Embeddings E2E coverage.
func TestE2E_Embeddings_OpenAICompat(t *testing.T) {
	var gotPath string
	var gotAuth string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"data": []any{
				map[string]any{"object": "embedding", "embedding": []float64{0.1, 0.2, 0.3}, "index": 0},
			},
			"model": "text-embedding-3-large",
			"usage": map[string]int{"prompt_tokens": 4, "total_tokens": 4},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newEmbeddingGateway(
		"text-embedding-3-small",
		model.ModelRoute{
			ProviderID:   "openai",
			UpstreamName: "text-embedding-3-large",
			BaseURL:      up.URL,
			AuthType:     "bearer",
			Priority:     1,
		},
		[]model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1}},
		testAdapterRegistry(),
	))
	defer gateway.Close()

	body := `{"model":"text-embedding-3-small","input":"hello world"}`
	resp, err := http.Post(gateway.URL+"/v1/embeddings", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("embedding request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1/embeddings" {
		t.Fatalf("expected upstream embeddings path, got %q", gotPath)
	}
	if gotAuth != "Bearer secret-1" {
		t.Fatalf("expected Bearer auth upstream, got %q", gotAuth)
	}
	if gotBody["model"] != "text-embedding-3-large" {
		t.Fatalf("expected upstream model substitution, got %+v", gotBody["model"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	data, _ := payload["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("expected 1 embedding item, got %+v", payload)
	}
}

func TestE2E_Embeddings_Gemini(t *testing.T) {
	var gotPath string
	var gotAPIKey string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAPIKey = r.Header.Get("x-goog-api-key")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"embedding": map[string]any{
				"values": []float64{0.11, 0.22, 0.33},
			},
		})
	}))
	defer up.Close()

	adapters := upstream.NewAdapterRegistry()
	gateway := newIPv4TestServer(t, newEmbeddingGateway(
		"text-embedding-3-small",
		model.ModelRoute{
			ProviderID:   "gemini",
			UpstreamName: "gemini-embedding-001",
			BaseURL:      up.URL,
			AuthType:     "x-api-key",
			Priority:     1,
		},
		[]model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}},
		adapters,
	))
	defer gateway.Close()

	body := `{"model":"text-embedding-3-small","input":"hello world"}`
	resp, err := http.Post(gateway.URL+"/v1/embeddings", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("embedding request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1beta/models/gemini-embedding-001:embedContent" {
		t.Fatalf("expected Gemini embedContent path, got %q", gotPath)
	}
	if gotAPIKey != "gemini-secret" {
		t.Fatalf("expected x-goog-api-key upstream, got %q", gotAPIKey)
	}
	if gotBody["model"] != "models/gemini-embedding-001" {
		t.Fatalf("expected Gemini body model with models/ prefix, got %+v", gotBody["model"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["object"] != "list" {
		t.Fatalf("expected converted OpenAI embedding response, got %+v", payload)
	}
	data, _ := payload["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("expected one converted embedding item, got %+v", payload)
	}
}

func TestE2E_Embeddings_Gemini_BatchRejected(t *testing.T) {
	var upstreamCalls int

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	adapters := upstream.NewAdapterRegistry()
	gateway := newIPv4TestServer(t, newEmbeddingGateway(
		"text-embedding-3-small",
		model.ModelRoute{
			ProviderID:   "gemini",
			UpstreamName: "gemini-embedding-001",
			BaseURL:      up.URL,
			AuthType:     "x-api-key",
			Priority:     1,
		},
		[]model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}},
		adapters,
	))
	defer gateway.Close()

	body := `{"model":"text-embedding-3-small","input":["hello","world"]}`
	resp, err := http.Post(gateway.URL+"/v1/embeddings", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("embedding request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", resp.StatusCode)
	}
	if upstreamCalls != 0 {
		t.Fatalf("batch reject must happen before upstream call, got %d upstream calls", upstreamCalls)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	errObj, _ := payload["error"].(map[string]any)
	if errObj["type"] != "invalid_request_error" {
		t.Fatalf("expected invalid_request_error, got %+v", errObj)
	}
	if errObj["code"] != "invalid_param" {
		t.Fatalf("expected invalid_param code, got %+v", errObj)
	}
	if errObj["param"] != "input" {
		t.Fatalf("expected param=input, got %+v", errObj)
	}
	msg, _ := errObj["message"].(string)
	if !strings.Contains(msg, "single input") {
		t.Fatalf("expected stable single-input guidance, got %+v", errObj)
	}
}

func TestE2E_Embeddings_Azure(t *testing.T) {
	var gotPath string
	var gotAPIKey string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		gotAPIKey = r.Header.Get("api-key")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"data": []any{
				map[string]any{"object": "embedding", "embedding": []float64{0.5, 0.6}, "index": 0},
			},
			"model": "embed-deploy",
			"usage": map[string]int{"prompt_tokens": 3, "total_tokens": 3},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newEmbeddingGateway(
		"text-embedding-3-small",
		model.ModelRoute{
			ProviderID:   "azure",
			UpstreamName: "embed-deploy",
			BaseURL:      up.URL,
			AuthType:     "x-api-key",
			APIVersion:   "2025-01-01-preview",
			Priority:     1,
		},
		[]model.PoolKey{{ID: "k1", ProviderID: "azure", Plaintext: "azure-secret", Status: "enabled", Priority: 1}},
		testAdapterRegistry(),
	))
	defer gateway.Close()

	body := `{"model":"text-embedding-3-small","input":"hello world"}`
	resp, err := http.Post(gateway.URL+"/v1/embeddings", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("embedding request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/openai/deployments/embed-deploy/embeddings?api-version=2025-01-01-preview" {
		t.Fatalf("expected Azure embeddings path, got %q", gotPath)
	}
	if gotAPIKey != "azure-secret" {
		t.Fatalf("expected api-key upstream, got %q", gotAPIKey)
	}
	if gotBody["model"] != "embed-deploy" {
		t.Fatalf("expected Azure upstream model substitution, got %+v", gotBody["model"])
	}
}

func TestE2E_Embeddings_Doubao(t *testing.T) {
	var gotPath string
	var gotAuth string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"data": []any{
				map[string]any{"object": "embedding", "embedding": []float64{0.9, 0.8, 0.7}, "index": 0},
			},
			"model": "doubao-embedding-text-240715",
			"usage": map[string]int{"prompt_tokens": 3, "total_tokens": 3},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newEmbeddingGateway(
		"text-embedding-3-small",
		model.ModelRoute{
			ProviderID:   "doubao",
			UpstreamName: "doubao-embedding-text-240715",
			BaseURL:      up.URL,
			AuthType:     "bearer",
			Priority:     1,
		},
		[]model.PoolKey{{ID: "k1", ProviderID: "doubao", Plaintext: "doubao-secret", Status: "enabled", Priority: 1}},
		testAdapterRegistry(),
	))
	defer gateway.Close()

	body := `{"model":"text-embedding-3-small","input":"hello doubao"}`
	resp, err := http.Post(gateway.URL+"/v1/embeddings", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("embedding request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/api/v3/embeddings" {
		t.Fatalf("expected Doubao embeddings path /api/v3/embeddings, got %q", gotPath)
	}
	if gotAuth != "Bearer doubao-secret" {
		t.Fatalf("expected Bearer auth upstream, got %q", gotAuth)
	}
	if gotBody["model"] != "doubao-embedding-text-240715" {
		t.Fatalf("expected Doubao upstream model substitution, got %+v", gotBody["model"])
	}
	if gotBody["input"] != "hello doubao" {
		t.Fatalf("expected input passthrough, got %+v", gotBody["input"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["object"] != "list" {
		t.Fatalf("expected OpenAI-compatible list response, got %+v", payload)
	}
	data, _ := payload["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("expected one embedding item, got %+v", payload)
	}
}

func TestE2E_Embeddings_UnsupportedProvider(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newEmbeddingGateway(
		"text-embedding-3-small",
		model.ModelRoute{
			ProviderID:   "unsupported",
			UpstreamName: "text-embedding-3-small",
			BaseURL:      up.URL,
			AuthType:     "bearer",
			Priority:     1,
		},
		[]model.PoolKey{{ID: "k1", ProviderID: "unsupported", Plaintext: "unsupported-secret", Status: "enabled", Priority: 1}},
		upstream.NewAdapterRegistry(),
	))
	defer gateway.Close()

	body := `{"model":"text-embedding-3-small","input":"hello world"}`
	resp, err := http.Post(gateway.URL+"/v1/embeddings", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("embedding request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", resp.StatusCode)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	errObj := payload["error"].(map[string]any)
	// Type 已对齐 OpenAI canonical(server_error);Code 保留 upstream_error
	// 给运维做细粒度分类。
	if errObj["type"] != "server_error" || errObj["code"] != "upstream_error" {
		t.Fatalf("expected standardized upstream error, got %+v", errObj)
	}
}
