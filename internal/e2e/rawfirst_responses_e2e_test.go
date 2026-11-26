package e2e

import (
	"encoding/json"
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
// G6 ingress raw-first — R1 regression locks (design §3 Phase R1 验收 /
// §2.5 #5). Behavior matrix pinned here:
//
//   mode=legacy_reject (default): unknown item → decode-time 400,
//     byte-compatible with pre-G6 (lock ①).
//   mode=shadow: identical 400; divergence metric counts the would-admit
//     (metric asserted at decoder unit level) (lock ④).
//   mode=raw_first:
//     native binding      → 200, upstream receives the client bytes
//                           verbatim (lock ②a).
//     bridge-only binding → deterministic 4xx with the SAME code/param/
//                           message as the legacy decode reject (lock ②b).
//     bridge + native mix → planner候选级 rejection swaps the request to
//                           the native binding; client sees 200 (lock ②c).
//   convert fallback + non-empty inventory → reject (lock ③, pinned at
//     transport unit level: feature_inventory_convert_guard_test.go).
// ============================================================

const rawFirstEnv = "GATEWAY_INGRESS_RAWFIRST_RESPONSES"

const rawFirstE2EBody = `{"model":"gpt-4o","input":[` +
	`{"type":"message","role":"user","content":"search the docs"},` +
	`{"type":"web_search_call","id":"ws_1","status":"completed"}` +
	`]}`

type rawFirstErrorEnvelope struct {
	Error struct {
		Type    string `json:"type"`
		Code    string `json:"code"`
		Param   string `json:"param"`
		Message string `json:"message"`
	} `json:"error"`
}

// Commit C wording (错误文案归位): one shared constructor feeds decode-time,
// planner-error-mapping, final-selection, and convert-guard rejects — the
// e2e envelope must carry the same bytes regardless of which path fired.
const rawFirstWantMessage = `unsupported_responses_item_type: Responses input item type "web_search_call" is not yet supported by gateway request parsing, and the responses_to_chat bridge cannot map it`

func assertRawFirstItemRejectBody(t *testing.T, body []byte) rawFirstErrorEnvelope {
	t.Helper()
	var envelope rawFirstErrorEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode error envelope: %v body=%s", err, body)
	}
	if envelope.Error.Type != "invalid_request_error" {
		t.Fatalf("error.type=%q, want invalid_request_error; body=%s", envelope.Error.Type, body)
	}
	if envelope.Error.Code != "unsupported_responses_item_type" {
		t.Fatalf("error.code=%q, want unsupported_responses_item_type; body=%s", envelope.Error.Code, body)
	}
	if envelope.Error.Param != "input[1].type" {
		t.Fatalf("error.param=%q, want input[1].type; body=%s", envelope.Error.Param, body)
	}
	if !strings.Contains(envelope.Error.Message, rawFirstWantMessage) {
		t.Fatalf("error.message drifted:\n got: %q\nwant substring: %q", envelope.Error.Message, rawFirstWantMessage)
	}
	return envelope
}

// newRawFirstGateway builds a gateway whose providers carry the given
// binding sets ("openai" → responses_to_chat bridge; "openai_responses" →
// native passthrough). Mirrors newCrossProtocolGateway's chain==nil wiring
// (high-loss product policy so bridge candidates are admissible).
func newRawFirstGateway(modelID string, providerBindings map[string][]string, routes []model.ModelRoute, keys []model.PoolKey) http.Handler {
	catalog := model.NewModelCatalog()
	capped := make([]model.ModelRoute, 0, len(routes))
	for _, r := range routes {
		capped = append(capped, defaultRouteCapsIfEmpty(r))
	}
	catalog.InjectSingleModel(modelID, capped)

	pool := model.NewKeyPool()
	for _, k := range keys {
		pool.SetProviderKeys(k.ProviderID, append(pool.ProviderKeys()[k.ProviderID], k))
	}

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	snapshot := routing.MapProviderSnapshot{}
	for providerID, bindings := range providerBindings {
		snapshot[providerID] = configsync.ProviderInfo{
			ID:               providerID,
			Status:           "active",
			ProtocolBindings: e2eProtocolBindings(bindings),
		}
	}
	planner.SetProviderSnapshot(snapshot)
	policy := e2eHighLossProductPolicy()
	planner.SetProductRouteIndex(e2eProtocolStrategyProductRouteIndex(policy))
	chain := e2eProtocolStrategyAuthChain(policy.ProductID)

	gates := providerctl.NewGateChain()
	adapters := crossProtocolAdapters()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, crossProtocolFormatters())

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, chain)
	return e2eProtocolStrategyAuthorizeHandler(srv.Handler())
}

func postRawFirstResponses(t *testing.T, gatewayURL string) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Post(gatewayURL+"/v1/responses", "application/json", strings.NewReader(rawFirstE2EBody))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp, body
}

func rawFirstResponsesUpstream(t *testing.T, label string, gotBody *string, gotPath *string, mu *sync.Mutex) *ipv4TestServer {
	t.Helper()
	return newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		*gotBody = string(raw)
		*gotPath = r.URL.Path
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_` + label + `","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":3,"output_tokens":1,"total_tokens":4}}`))
	}))
}

// Lock ①: default mode (env unset) — unknown item rejects at decode time
// with the exact legacy error surface.
func TestE2E_RawFirst_DefaultLegacyReject_UnknownItem400(t *testing.T) {
	t.Setenv(rawFirstEnv, "")
	gateway := newIPv4TestServer(t, newRawFirstGateway("gpt-4o",
		map[string][]string{"openai": {"openai"}},
		[]model.ModelRoute{{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://127.0.0.1:1", Priority: 1}},
		[]model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-1", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	resp, body := postRawFirstResponses(t, gateway.URL)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400; body=%s", resp.StatusCode, body)
	}
	assertRawFirstItemRejectBody(t, body)
}

// Lock ④: shadow mode behavior == legacy (the divergence metric increment
// is pinned at the decoder unit level).
func TestE2E_RawFirst_ShadowMode_UnknownItem400(t *testing.T) {
	t.Setenv(rawFirstEnv, "shadow")
	gateway := newIPv4TestServer(t, newRawFirstGateway("gpt-4o",
		map[string][]string{"openai": {"openai"}},
		[]model.ModelRoute{{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://127.0.0.1:1", Priority: 1}},
		[]model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-1", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	resp, body := postRawFirstResponses(t, gateway.URL)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400; body=%s", resp.StatusCode, body)
	}
	assertRawFirstItemRejectBody(t, body)
}

// Lock ②a: raw_first + native openai_responses binding — 200, and the
// upstream receives the client's bytes verbatim (zero-copy passthrough).
func TestE2E_RawFirst_NativeBinding_UnknownItemPassesThroughVerbatim(t *testing.T) {
	t.Setenv(rawFirstEnv, "raw_first")
	var mu sync.Mutex
	var gotBody, gotPath string
	up := rawFirstResponsesUpstream(t, "native", &gotBody, &gotPath, &mu)
	defer up.Close()

	gateway := newIPv4TestServer(t, newRawFirstGateway("gpt-4o",
		map[string][]string{"openai-native": {"openai_responses"}},
		[]model.ModelRoute{{ProviderID: "openai-native", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1}},
		[]model.PoolKey{{ID: "kn", ProviderID: "openai-native", Plaintext: "sk-native", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	resp, body := postRawFirstResponses(t, gateway.URL)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200; body=%s", resp.StatusCode, body)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotBody != rawFirstE2EBody {
		t.Fatalf("upstream body must be byte-identical to client body:\n got: %s\nwant: %s", gotBody, rawFirstE2EBody)
	}
	if gotPath != "/v1/responses" {
		t.Fatalf("upstream path=%q, want /v1/responses", gotPath)
	}
}

// Lock ②b: raw_first + bridge-only product — deterministic 4xx with the
// SAME code/param/message as the legacy decode-time reject (R5: the code
// moves from decode 400 to post-planner 4xx without changing bytes).
func TestE2E_RawFirst_BridgeOnly_UnknownItemDeterministic4xxSameCode(t *testing.T) {
	t.Setenv(rawFirstEnv, "raw_first")
	var mu sync.Mutex
	var gotBody, gotPath string
	up := rawFirstResponsesUpstream(t, "bridge", &gotBody, &gotPath, &mu)
	defer up.Close()

	gateway := newIPv4TestServer(t, newRawFirstGateway("gpt-4o",
		map[string][]string{"openai": {"openai"}},
		[]model.ModelRoute{{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1}},
		[]model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-1", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	resp, body := postRawFirstResponses(t, gateway.URL)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400; body=%s", resp.StatusCode, body)
	}
	assertRawFirstItemRejectBody(t, body)
	mu.Lock()
	defer mu.Unlock()
	if gotBody != "" {
		t.Fatalf("upstream must never be contacted, got body=%s path=%s", gotBody, gotPath)
	}
}

// Lock ②c: raw_first + bridge (higher priority) + native mix — the planner
// candidate-level rejection swaps the request onto the native binding
// instead of failing; the client sees 200 via the native upstream.
func TestE2E_RawFirst_BridgePlusNative_SwapsToNative(t *testing.T) {
	t.Setenv(rawFirstEnv, "raw_first")
	var mu sync.Mutex
	var bridgeBody, bridgePath, nativeBody, nativePath string
	bridgeUp := rawFirstResponsesUpstream(t, "bridge", &bridgeBody, &bridgePath, &mu)
	defer bridgeUp.Close()
	nativeUp := rawFirstResponsesUpstream(t, "native", &nativeBody, &nativePath, &mu)
	defer nativeUp.Close()

	gateway := newIPv4TestServer(t, newRawFirstGateway("gpt-4o",
		map[string][]string{
			"openai":        {"openai"},
			"openai-native": {"openai_responses"},
		},
		[]model.ModelRoute{
			{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: bridgeUp.URL, Priority: 1},
			{ProviderID: "openai-native", UpstreamName: "gpt-4o", BaseURL: nativeUp.URL, Priority: 2},
		},
		[]model.PoolKey{
			{ID: "kb", ProviderID: "openai", Plaintext: "sk-bridge", Status: "enabled", Priority: 1},
			{ID: "kn", ProviderID: "openai-native", Plaintext: "sk-native", Status: "enabled", Priority: 1},
		}))
	defer gateway.Close()

	resp, body := postRawFirstResponses(t, gateway.URL)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200 via native swap; body=%s", resp.StatusCode, body)
	}
	mu.Lock()
	defer mu.Unlock()
	if bridgeBody != "" {
		t.Fatalf("bridge upstream must not be contacted, got %s", bridgeBody)
	}
	if nativeBody != rawFirstE2EBody {
		t.Fatalf("native upstream body mismatch:\n got: %s\nwant: %s", nativeBody, rawFirstE2EBody)
	}
	if nativePath != "/v1/responses" {
		t.Fatalf("native upstream path=%q, want /v1/responses", nativePath)
	}
}

// Default-mode e2e sanity: a fully-mapped request behaves identically in
// all three modes (the switch only ever touches unknown-item handling).
func TestE2E_RawFirst_MappedInput_AllModesIdentical(t *testing.T) {
	for _, mode := range []string{"", "shadow", "raw_first"} {
		t.Run("mode="+mode, func(t *testing.T) {
			t.Setenv(rawFirstEnv, mode)
			var mu sync.Mutex
			var gotBody, gotPath string
			up := rawFirstResponsesUpstream(t, "plain", &gotBody, &gotPath, &mu)
			defer up.Close()
			gateway := newIPv4TestServer(t, newRawFirstGateway("gpt-4o",
				map[string][]string{"openai-native": {"openai_responses"}},
				[]model.ModelRoute{{ProviderID: "openai-native", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1}},
				[]model.PoolKey{{ID: "kn", ProviderID: "openai-native", Plaintext: "sk-native", Status: "enabled", Priority: 1}}))
			defer gateway.Close()

			body := `{"model":"gpt-4o","input":[{"type":"message","role":"user","content":"hi"}]}`
			resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			respBody, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d, want 200; body=%s", resp.StatusCode, respBody)
			}
			mu.Lock()
			if gotBody != body {
				t.Fatalf("upstream body mismatch: got %s want %s", gotBody, body)
			}
			mu.Unlock()
		})
	}
}
