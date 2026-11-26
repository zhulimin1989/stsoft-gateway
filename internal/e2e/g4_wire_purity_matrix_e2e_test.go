package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// ============================================================
// G4 P1 four-combination equivalence matrix
// (design/G4-wire-purity-migration.md Phase 1, risk R1/R2)
//
// {old redis payload shape, new redis payload shape}
//   × {old client URL /api/coding/paas/v4, new client URL /v1}
//
// Every cell must route through the REAL configsync load path
// (ValidateProviderProtocolBindingsRegistryForLoad — the same function
// LoadAll and the LoadSingleProvider miss-fallback use), select the SAME
// binding, execute on the SAME adapter bundle ("glm"), hit the SAME
// upstream URL root (/api/coding/paas/v4), carry the SAME bearer auth, and
// produce byte-identical upstream request bodies. This is the lock for
// "old-shape and new-shape data behave identically under one binary" (D2)
// and "the coding URL and /v1 keep working through the whole migration
// window" (R1).
// ============================================================

// g4OldShapeProviderJSON is the 2026-06-30 live redis shape of a GLM coding
// provider (design §4): vendor enums on both axes, compat_api_type present.
func g4OldShapeProviderJSON(baseURL string) string {
	return fmt.Sprintf(`{
		"id": "zhipu-coding",
		"name": "Zhipu GLM Coding",
		"base_url": %q,
		"status": "active",
		"default_protocol_binding": "glm-coding-chat",
		"protocol_bindings": [
			{
				"name": "glm-coding-chat",
				"priority": 10,
				"accepts": [
					{"protocol": "glm_coding", "capabilities": ["chat"], "request_contract": "chat_completions"},
					{"protocol": "openai", "capabilities": ["chat"], "request_contract": "chat_completions"}
				],
				"outbound_protocol": "glm_coding",
				"path_prefix": "/api/coding/paas/v4",
				"auth_scheme": "bearer",
				"translator": "standard_to_openai",
				"compat_api_type": "glm_coding",
				"capability_profiles": ["openai.chat_completions.full"]
			}
		]
	}`, baseURL)
}

// g4NewShapeProviderJSON is the post-P2 republished shape: pure openai
// dialect, compat_api_type retained as the bundle selector.
func g4NewShapeProviderJSON(baseURL string) string {
	return fmt.Sprintf(`{
		"id": "zhipu-coding",
		"name": "Zhipu GLM Coding",
		"base_url": %q,
		"status": "active",
		"default_protocol_binding": "glm-coding-chat",
		"protocol_bindings": [
			{
				"name": "glm-coding-chat",
				"priority": 10,
				"accepts": [
					{"protocol": "openai", "capabilities": ["chat"], "request_contract": "chat_completions"}
				],
				"outbound_protocol": "openai",
				"path_prefix": "/api/coding/paas/v4",
				"auth_scheme": "bearer",
				"translator": "standard_to_openai",
				"compat_api_type": "glm_coding",
				"capability_profiles": ["openai.chat_completions.full"]
			}
		]
	}`, baseURL)
}

// g4LoadProviderInfo pushes raw provider JSON through the production load
// pipeline: ProviderInfo.UnmarshalJSON + the load-time validator that now
// performs G4 D2 normalization.
func g4LoadProviderInfo(t *testing.T, raw string) configsync.ProviderInfo {
	t.Helper()
	var info configsync.ProviderInfo
	if err := json.Unmarshal([]byte(raw), &info); err != nil {
		t.Fatalf("unmarshal provider payload: %v", err)
	}
	info, skipped, err := configsync.ValidateProviderProtocolBindingsRegistryForLoad(info)
	if err != nil {
		t.Fatalf("load-validate provider payload: %v", err)
	}
	if skipped != 0 {
		t.Fatalf("load pruned %d bindings; the GLM coding line must survive load intact", skipped)
	}
	return info
}

type g4UpstreamCapture struct {
	mu   sync.Mutex
	path string
	auth string
	body []byte
}

func (c *g4UpstreamCapture) snapshot() (string, string, []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.path, c.auth, append([]byte(nil), c.body...)
}

// newG4CodingGateway assembles the standard e2e gateway around a
// load-normalized provider snapshot. upstreamModel controls the route's
// rename behavior: equal to the logical model → zero-copy eligible;
// different → convert path (adapter BuildRequest).
func newG4CodingGateway(upstreamURL, upstreamModel string, info configsync.ProviderInfo, emitter *e2eCaptureEmitter) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4.7", []model.ModelRoute{{
		ProviderID:   "zhipu-coding",
		UpstreamName: upstreamModel,
		BaseURL:      upstreamURL,
		Priority:     1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("zhipu-coding", []model.PoolKey{{
		ID: "k1", ProviderID: "zhipu-coding", Plaintext: "test-coding-key", Status: "enabled", Priority: 1,
	}})
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{"zhipu-coding": info})
	gates := providerctl.NewGateChain()
	adapters := upstream.NewDefaultAdapterRegistry(nil)
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, emitter, nil, adapters, multiBindingFormatters())
	opts := ingress.ServerOptions{}
	if emitter != nil {
		opts.Emitter = emitter
	}
	return ingress.NewServer(testGatewayConfig(), dispatcher, nil, opts).Handler()
}

func g4ChatUpstream(t *testing.T, capture *g4UpstreamCapture) *ipv4TestServer {
	t.Helper()
	return newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		capture.mu.Lock()
		capture.path = r.URL.Path
		capture.auth = r.Header.Get("Authorization")
		capture.body = body
		capture.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-g4",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 3, "completion_tokens": 1, "total_tokens": 4},
		})
	}))
}

var g4MatrixCells = []struct {
	name               string
	payload            func(string) string
	url                string
	wantLegacyProtocol string
}{
	{"old_payload_old_url", g4OldShapeProviderJSON, "/api/coding/paas/v4/chat/completions", "glm_coding"},
	{"old_payload_new_url", g4OldShapeProviderJSON, "/v1/chat/completions", "glm_coding"},
	{"new_payload_old_url", g4NewShapeProviderJSON, "/api/coding/paas/v4/chat/completions", ""},
	{"new_payload_new_url", g4NewShapeProviderJSON, "/v1/chat/completions", ""},
}

// Convert-path matrix: the logical model renames (glm-4.7 → glm-4.7-air) so
// the request goes through adapter BuildRequest — the path that carries the
// zhipu thinking swap. Every cell must show identical adapter selection,
// URL, auth, injection, and event stamping. This cell shape also proves the
// R2 fix directly: before fast-path vendor keying moved to the bundle, the
// post-normalization (openai, openai) pair would have raw-alias-patched and
// silently skipped the reasoning_effort→thinking swap.
func TestG4Matrix_ConvertPath_ThinkingInjectionAndEvents(t *testing.T) {
	clientBody := `{"model":"glm-4.7","messages":[{"role":"user","content":"think hard"}],"reasoning_effort":"high"}`
	var upstreamBodies []string

	for _, cell := range g4MatrixCells {
		t.Run(cell.name, func(t *testing.T) {
			capture := &g4UpstreamCapture{}
			up := g4ChatUpstream(t, capture)
			defer up.Close()

			emitter := &e2eCaptureEmitter{}
			info := g4LoadProviderInfo(t, cell.payload(up.URL))
			gateway := newIPv4TestServer(t, newG4CodingGateway(up.URL, "glm-4.7-air", info, emitter))
			defer gateway.Close()

			resp, err := http.Post(gateway.URL+cell.url, "application/json", strings.NewReader(clientBody))
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, b)
			}

			path, auth, body := capture.snapshot()
			if path != "/api/coding/paas/v4/chat/completions" {
				t.Fatalf("upstream path=%q, want /api/coding/paas/v4/chat/completions", path)
			}
			if auth != "Bearer test-coding-key" {
				t.Fatalf("upstream auth=%q, want Bearer test-coding-key", auth)
			}
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatalf("unmarshal upstream body: %v (body=%s)", err, body)
			}
			if string(payload["model"]) != `"glm-4.7-air"` {
				t.Fatalf("upstream model=%s, want glm-4.7-air (convert path)", payload["model"])
			}
			if string(payload["thinking"]) != `{"type":"enabled"}` {
				t.Fatalf("thinking=%s, want {\"type\":\"enabled\"} — zhipu bundle adaptation lost (R2); body=%s", payload["thinking"], body)
			}
			if _, present := payload["reasoning_effort"]; present {
				t.Fatalf("reasoning_effort must be swapped out on the GLM wire; body=%s", body)
			}
			upstreamBodies = append(upstreamBodies, string(body))

			// Event stamping (R9): attempt + request events carry the bundle
			// and, for the old payload shape, the pre-normalization value.
			if len(emitter.request) == 0 {
				t.Fatal("expected a request event")
			}
			event := emitter.request[len(emitter.request)-1]
			attempts := event.Decision.Attempts
			if len(attempts) == 0 {
				t.Fatal("expected attempts on the request event")
			}
			if got, _ := attempts[0].Attributes["binding_name"].(string); got != "glm-coding-chat" {
				t.Fatalf("binding_name=%q, want glm-coding-chat", got)
			}
			if attempts[0].AdapterBundle != "glm" {
				t.Fatalf("attempt adapter_bundle=%q, want glm", attempts[0].AdapterBundle)
			}
			if attempts[0].LegacyProtocol != cell.wantLegacyProtocol {
				t.Fatalf("attempt legacy_protocol=%q, want %q", attempts[0].LegacyProtocol, cell.wantLegacyProtocol)
			}
			if event.Request.AdapterBundle != "glm" {
				t.Fatalf("request event adapter_bundle=%q, want glm", event.Request.AdapterBundle)
			}
			if event.Request.LegacyProtocol != cell.wantLegacyProtocol {
				t.Fatalf("request event legacy_protocol=%q, want %q", event.Request.LegacyProtocol, cell.wantLegacyProtocol)
			}
			if event.Request.UpstreamProtocol != "openai" {
				t.Fatalf("request event upstream_protocol=%q, want openai (normalized)", event.Request.UpstreamProtocol)
			}
		})
	}

	for i := 1; i < len(upstreamBodies); i++ {
		if upstreamBodies[i] != upstreamBodies[0] {
			t.Fatalf("upstream bodies diverge across matrix cells:\ncell0=%s\ncell%d=%s",
				upstreamBodies[0], i, upstreamBodies[i])
		}
	}
}

// Zero-copy matrix: logical model == upstream model, body carries
// max_tokens. Pre-G4 the coding line (outbound=glm_coding) zero-copied this
// body untouched — max_tokens included, because the OpenAI-family
// max_tokens→max_completion_tokens trigger never keyed to the vendor value.
// Post-normalization the trigger keys off the adapter bundle ("glm"), so
// the byte-identical forward must survive in every cell.
func TestG4Matrix_ZeroCopy_MaxTokensBodyForwardedByteIdentical(t *testing.T) {
	clientBody := `{"model":"glm-4.7","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`

	for _, cell := range g4MatrixCells {
		t.Run(cell.name, func(t *testing.T) {
			capture := &g4UpstreamCapture{}
			up := g4ChatUpstream(t, capture)
			defer up.Close()

			info := g4LoadProviderInfo(t, cell.payload(up.URL))
			gateway := newIPv4TestServer(t, newG4CodingGateway(up.URL, "glm-4.7", info, nil))
			defer gateway.Close()

			resp, err := http.Post(gateway.URL+cell.url, "application/json", strings.NewReader(clientBody))
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, b)
			}

			path, _, body := capture.snapshot()
			if path != "/api/coding/paas/v4/chat/completions" {
				t.Fatalf("upstream path=%q, want /api/coding/paas/v4/chat/completions", path)
			}
			if string(body) != clientBody {
				t.Fatalf("zero-copy must forward the raw body byte-identical (max_tokens intact):\nsent=%s\ngot =%s", clientBody, body)
			}
		})
	}
}

// Stream+tools convert cell: tool_stream=true is the second zhipu body
// adaptation the bundle must keep injecting for old-shape data. (The new
// shape is already locked adapter-level by the P0 conformance fixtures.)
func TestG4Matrix_OldPayload_StreamToolsInjectsToolStream(t *testing.T) {
	clientBody := `{"model":"glm-4.7","stream":true,"messages":[{"role":"user","content":"call a tool"}],` +
		`"tools":[{"type":"function","function":{"name":"run_tests","parameters":{"type":"object"}}}]}`

	for _, url := range []string{"/api/coding/paas/v4/chat/completions", "/v1/chat/completions"} {
		t.Run(strings.ReplaceAll(strings.TrimPrefix(url, "/"), "/", "_"), func(t *testing.T) {
			capture := &g4UpstreamCapture{}
			up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				capture.mu.Lock()
				capture.path = r.URL.Path
				capture.body = body
				capture.mu.Unlock()
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
				flusher.Flush()
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				flusher.Flush()
			}))
			defer up.Close()

			info := g4LoadProviderInfo(t, g4OldShapeProviderJSON(up.URL))
			gateway := newIPv4TestServer(t, newG4CodingGateway(up.URL, "glm-4.7-air", info, nil))
			defer gateway.Close()

			resp, err := http.Post(gateway.URL+url, "application/json", strings.NewReader(clientBody))
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer resp.Body.Close()
			streamed, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, streamed)
			}
			if !strings.Contains(string(streamed), "data: [DONE]") {
				t.Fatalf("SSE roundtrip broken: %s", streamed)
			}

			_, _, body := capture.snapshot()
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatalf("unmarshal upstream body: %v (body=%s)", err, body)
			}
			if string(payload["tool_stream"]) != "true" {
				t.Fatalf("tool_stream=%s, want true (zhipu stream+tools adaptation); body=%s", payload["tool_stream"], body)
			}
		})
	}
}

// Probe regression guard (2026-06-30 no_adapter incident class): the
// default_protocol_binding probe spec for an OLD-shape GLM coding provider
// must come out of the same load-normalized snapshot with the glm bundle
// stamped — a probe that fell back to an unstamped/openai-bundle spec would
// fail to revive the provider after a circuit-breaker trip.
func TestG4Probe_OldShapeDefaultBindingStampsGLMBundle(t *testing.T) {
	info := g4LoadProviderInfo(t, g4OldShapeProviderJSON("https://open.bigmodel.cn"))
	resolver := routing.NewDefaultOutboundSpecResolver(routing.MapProviderSnapshot{"zhipu-coding": info})

	spec, err := resolver.Resolve("zhipu-coding", "glm-4.7")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if spec.AdapterBundle != "glm" {
		t.Fatalf("probe AdapterBundle=%q, want glm; spec=%+v", spec.AdapterBundle, spec)
	}
	if spec.OutboundProtocol != "openai" {
		t.Fatalf("probe OutboundProtocol=%q, want openai (normalized)", spec.OutboundProtocol)
	}
	if spec.LegacyProtocol != "glm_coding" {
		t.Fatalf("probe LegacyProtocol=%q, want glm_coding", spec.LegacyProtocol)
	}
	if spec.PathPrefix != "/api/coding/paas/v4" || spec.AuthScheme != "bearer" {
		t.Fatalf("probe URL/auth facts mutated: %+v", spec)
	}
	// The probe's adapter resolution must land on a real registered bundle.
	registry := upstream.NewDefaultAdapterRegistry(nil)
	adapter := registry.ResolveRequestAdapterForPlan(model.AttemptPlan{OutboundSpec: spec})
	if adapter == nil {
		t.Fatal("probe spec resolved no adapter (no_adapter incident class)")
	}
	if adapter.Name() != "zhipu_v4_chat" {
		t.Fatalf("probe adapter=%q, want zhipu_v4_chat", adapter.Name())
	}
}
