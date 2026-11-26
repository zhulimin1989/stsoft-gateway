package e2e

// Audit follow-up to T61.6 #93+#97 enabling work: native protocol E2E
// surfaces (Anthropic /v1/messages, Gemini /v1beta/models/...:generateContent)
// historically hardcoded chain=nil in their helpers. This file adds
// WithChain variants + representative auth-reject tests covering:
//
//   - audit #78  Anthropic native E2E 绕过 auth/security
//   - audit #58  Gemini native E2E 绕过 auth/security
//   - audit #93  Gemini native E2E 全 happy-path + 绕 auth
//
// Same pattern as TestE2E_CrossProtocol_AuthChain_RejectsRevokedKey
// (committed 54fb30a): pre-seeded RevokedKeysChecker rejects via the
// real chain BEFORE dispatch. New WithChain helpers are alongside the
// originals so the bulk of happy-path tests keep their chain=nil
// fixtures unchanged.

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/auth/keyhash"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

func newOpenAIGatewayWithChain(upstreamURL string, keys []model.PoolKey, chain *auth.Chain) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: upstreamURL, Priority: 1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, chain)
	return srv.Handler()
}

// newAnthropicGatewayWithChain is the chain-aware sister of
// newAnthropicGateway (in streaming_e2e_test.go). Existing happy-path
// tests call newAnthropicGateway with chain=nil unchanged; failure-path
// tests use this variant. Adapter / formatter registries kept identical.
func newAnthropicGatewayWithChain(upstreamURL string, keys []model.PoolKey, chain *auth.Chain) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("claude-3-5-sonnet", []model.ModelRoute{{
		ProviderID: "anthropic", UpstreamName: "claude-3-5-sonnet", BaseURL: upstreamURL, AuthType: "x-api-key", Priority: 1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("anthropic", keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	adapters := streamingAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, streamingFormatterRegistry())

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, chain)
	return srv.Handler()
}

// newGeminiGatewayWithChain wraps newCrossProtocolGatewayWithChain
// (which already accepts a chain) with the gemini-native route setup
// mirroring newGeminiGateway.
func newGeminiGatewayWithChain(upstreamURL string, keys []model.PoolKey, chain *auth.Chain) http.Handler {
	return newCrossProtocolGatewayWithChain("gemini-1.5-pro", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      upstreamURL,
		AuthType:     "x-api-key",
		Priority:     1,
		Capabilities: e2eDefaultRouteCapabilities,
	}, keys, chain)
}

// Audit #78: Anthropic native /v1/messages E2E previously chain=nil. After
// T61.6 helper landed this is fillable. The test proves:
//   - revoked token via Authorization Bearer OR x-api-key hits the chain
//   - upstream is NEVER reached (chain rejects pre-dispatch)
//   - envelope is Anthropic-shape with code=key_revoked +
//     type=authentication_error
func TestE2E_AnthropicNative_AuthChain_RejectsRevokedKey(t *testing.T) {
	const (
		secret       = "test-anthropic-native-hmac"
		revokedToken = "tk-anth-revoked"
	)

	var upstreamCalls int
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	checker := auth.NewRevokedKeysChecker(secret)
	checker.UpdateRevokedSet([]string{keyhash.Compute(revokedToken, secret)})
	chain := auth.NewChain()
	chain.Register(checker)

	gateway := newIPv4TestServer(t, newAnthropicGatewayWithChain(up.URL,
		[]model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "ant-test", Status: "enabled", Priority: 1}},
		chain))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`

	// Anthropic clients commonly use x-api-key. Verify the chain picks
	// it up via the shared ExtractAPIKey path.
	req1, _ := http.NewRequest(http.MethodPost, gateway.URL+"/v1/messages", strings.NewReader(body))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("x-api-key", revokedToken)
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp1.Body.Close()
	if resp1.StatusCode != http.StatusUnauthorized {
		t.Fatalf("x-api-key revoked path must 401; got %d", resp1.StatusCode)
	}
	body1, _ := io.ReadAll(resp1.Body)
	assertAnthropicKeyRevokedEnvelope(t, body1, "x-api-key")

	// Same revoked token via Authorization Bearer must also hit the
	// chain (same shared ExtractAPIKey extractor).
	req2, _ := http.NewRequest(http.MethodPost, gateway.URL+"/v1/messages", strings.NewReader(body))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer "+revokedToken)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("Authorization Bearer revoked path must 401; got %d", resp2.StatusCode)
	}

	if upstreamCalls != 0 {
		t.Errorf("upstream MUST NOT be reached on chain reject; got %d calls", upstreamCalls)
	}
}

func TestE2E_OpenAINative_AuthChain_RejectsRevokedKey(t *testing.T) {
	const (
		secret       = "test-openai-native-hmac"
		revokedToken = "tk-openai-revoked"
	)

	var upstreamCalls int
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	checker := auth.NewRevokedKeysChecker(secret)
	checker.UpdateRevokedSet([]string{keyhash.Compute(revokedToken, secret)})
	chain := auth.NewChain()
	chain.Register(checker)

	gateway := newIPv4TestServer(t, newOpenAIGatewayWithChain(up.URL,
		[]model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-test", Status: "enabled", Priority: 1}},
		chain))
	defer gateway.Close()

	req, _ := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+revokedToken)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token via native OpenAI path must 401; got %d", resp.StatusCode)
	}
	if upstreamCalls != 0 {
		t.Errorf("upstream MUST NOT be reached on chain reject; got %d calls", upstreamCalls)
	}

	var payload struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode openai envelope: %v", err)
	}
	if payload.Error.Type != "authentication_error" {
		t.Errorf("error.type: got %q want authentication_error", payload.Error.Type)
	}
	if payload.Error.Code != "key_revoked" {
		t.Errorf("error.code: got %q want key_revoked", payload.Error.Code)
	}
	if payload.Error.Message == "" {
		t.Error("error.message must not be empty")
	}
}

// Audit #58 + #93: Gemini /v1beta/models/...:generateContent native E2E
// previously chain=nil. Verifies x-goog-api-key + ?key= both hit the
// chain, envelope is Gemini-shape, upstream not reached.
func TestE2E_GeminiNative_AuthChain_RejectsRevokedKey(t *testing.T) {
	const (
		secret       = "test-gemini-native-hmac"
		revokedToken = "tk-gem-revoked"
	)

	var upstreamCalls int
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	checker := auth.NewRevokedKeysChecker(secret)
	checker.UpdateRevokedSet([]string{keyhash.Compute(revokedToken, secret)})
	chain := auth.NewChain()
	chain.Register(checker)

	gateway := newIPv4TestServer(t, newGeminiGatewayWithChain(up.URL,
		[]model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gem-test", Status: "enabled", Priority: 1}},
		chain))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`

	// x-goog-api-key path
	req1, _ := http.NewRequest(http.MethodPost,
		gateway.URL+"/v1beta/models/gemini-1.5-pro:generateContent",
		strings.NewReader(body))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("x-goog-api-key", revokedToken)
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp1.Body.Close()
	if resp1.StatusCode != http.StatusUnauthorized {
		t.Fatalf("x-goog-api-key revoked path must 401; got %d", resp1.StatusCode)
	}
	body1, _ := io.ReadAll(resp1.Body)
	assertGeminiKeyRevokedEnvelope(t, body1, "x-goog-api-key")

	// ?key= query param path (legacy Google SDK style)
	req2, _ := http.NewRequest(http.MethodPost,
		gateway.URL+"/v1beta/models/gemini-1.5-pro:generateContent?key="+revokedToken,
		strings.NewReader(body))
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("?key= revoked path must 401; got %d", resp2.StatusCode)
	}

	if upstreamCalls != 0 {
		t.Errorf("upstream MUST NOT be reached on chain reject; got %d calls", upstreamCalls)
	}
}

func assertAnthropicKeyRevokedEnvelope(t *testing.T, body []byte, via string) {
	t.Helper()
	var payload struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("[%s] decode anthropic envelope: %v body=%s", via, err, body)
	}
	if payload.Type != "error" {
		t.Errorf("[%s] anthropic outer type=%q want \"error\"", via, payload.Type)
	}
	if payload.Error.Code != "key_revoked" {
		t.Errorf("[%s] error.code: got %q want key_revoked", via, payload.Error.Code)
	}
	if payload.Error.Type != "authentication_error" {
		t.Errorf("[%s] error.type: got %q want authentication_error", via, payload.Error.Type)
	}
}

func assertGeminiKeyRevokedEnvelope(t *testing.T, body []byte, via string) {
	t.Helper()
	var payload struct {
		Error struct {
			Code    float64 `json:"code"`
			Status  string  `json:"status"`
			Details []struct {
				Metadata map[string]any `json:"metadata"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("[%s] decode gemini envelope: %v body=%s", via, err, body)
	}
	if int(payload.Error.Code) != http.StatusUnauthorized {
		t.Errorf("[%s] gemini error.code: got %v want 401", via, payload.Error.Code)
	}
	if payload.Error.Status != "UNAUTHENTICATED" {
		t.Errorf("[%s] gemini status: got %q want UNAUTHENTICATED", via, payload.Error.Status)
	}
	if len(payload.Error.Details) == 0 {
		t.Fatalf("[%s] gemini details required; body=%s", via, body)
	}
	meta := payload.Error.Details[0].Metadata
	if meta["gateway_code"] != "key_revoked" {
		t.Errorf("[%s] gateway_code: got %v want key_revoked", via, meta["gateway_code"])
	}
	if meta["gateway_type"] != "authentication_error" {
		t.Errorf("[%s] gateway_type: got %v want authentication_error", via, meta["gateway_type"])
	}
}
