package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// ============================================================
// Disclosure-mode error message sanitization e2e
//
// commit 16f5138 wired SanitizeErrorMessage into WriteProtocolError.
// Anonymized mode (default for resale customers) must NOT let
// "upstream" / "provider" / "vendor" leak into the JSON body the
// client receives. Transparent / debug mode must pass through
// engineer-readable messages verbatim for SRE / debug clients.
//
// These tests stand up a real gateway pointed at a mock upstream that
// always returns 503 — the gateway translates that into
// ErrUpstreamUnavailable internally; the disclosure layer decides
// what the customer's JSON says.
// ============================================================

func newDisclosureErrorGateway(upstreamURL string, mode string, keys []model.PoolKey) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: upstreamURL, Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 2000, StreamTimeoutMs: 2000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, respkg.NewDefaultFormatterRegistry())
	dispatcher.SetDisclosurePolicy(configsync.DisclosurePolicy{Mode: mode})

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

// 503 from upstream every time. Body content is irrelevant — gateway
// will collapse it into ErrUpstreamUnavailable after retry exhaustion.
func always503Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"backend down","type":"server_error"}}`))
	})
}

func chatRequestBody() string {
	return `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
}

// =====================================================================
// Scenario 1 — Anonymized (resale default)
// =====================================================================

// Anonymized: client sees "Service temporarily unavailable",
// Code/Type/HTTPStatus preserved so client-side switch logic still
// works. No "upstream"/"provider"/"vendor" anywhere in the body.
func TestE2E_DisclosureAnonymized_SanitizesUpstreamMessage(t *testing.T) {
	up := newIPv4TestServer(t, always503Handler())
	defer up.Close()

	gateway := newIPv4TestServer(t, newDisclosureErrorGateway(up.URL, "anonymized",
		[]model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-test", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(chatRequestBody()))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode < 500 {
		t.Fatalf("expected 5xx, got %d body=%s", resp.StatusCode, body)
	}

	var got struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode body: %v\nbody=%s", err, body)
	}

	// Message must NOT carry resale-leaking words.
	low := strings.ToLower(got.Error.Message)
	if strings.Contains(low, "upstream") || strings.Contains(low, "provider") || strings.Contains(low, "vendor") {
		t.Errorf("anonymized message leaks supply-chain word: %q", got.Error.Message)
	}
	// Message should be the safe-default phrasing for upstream_* family.
	if !strings.Contains(low, "service") && !strings.Contains(low, "unavailable") && !strings.Contains(low, "error") {
		t.Errorf("anonymized message expected service-flavored phrasing; got %q", got.Error.Message)
	}

	// Code / Type stay stable — client-side switch contract.
	if got.Error.Code == "" {
		t.Error("Code must be preserved across sanitization")
	}
	if got.Error.Type == "" {
		t.Error("Type must be preserved across sanitization")
	}
}

// =====================================================================
// Scenario 2 — Transparent (passthrough mode for engineering / debug clients)
// =====================================================================

// Transparent: pass-through verbatim. The engineer-readable
// "Upstream provider is unavailable" text MUST show up so SRE /
// debug consumers see the real cause.
func TestE2E_DisclosureTransparent_PassesUpstreamMessageVerbatim(t *testing.T) {
	up := newIPv4TestServer(t, always503Handler())
	defer up.Close()

	gateway := newIPv4TestServer(t, newDisclosureErrorGateway(up.URL, "transparent",
		[]model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-test", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(chatRequestBody()))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode < 500 {
		t.Fatalf("expected 5xx, got %d body=%s", resp.StatusCode, body)
	}

	var got struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode body: %v\nbody=%s", err, body)
	}

	// Transparent mode must let the engineering message through.
	// Any of the canonical upstream_* family wordings is fine.
	low := strings.ToLower(got.Error.Message)
	if !strings.Contains(low, "upstream") && !strings.Contains(low, "provider") {
		t.Errorf("transparent mode must preserve engineer-readable wording; got %q", got.Error.Message)
	}
}

// =====================================================================
// Scenario 3 — Debug mode (same wire behaviour as transparent for errors)
// =====================================================================

func TestE2E_DisclosureDebug_PassesUpstreamMessageVerbatim(t *testing.T) {
	up := newIPv4TestServer(t, always503Handler())
	defer up.Close()

	gateway := newIPv4TestServer(t, newDisclosureErrorGateway(up.URL, "debug",
		[]model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-test", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(chatRequestBody()))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	low := strings.ToLower(string(body))
	if !strings.Contains(low, "upstream") && !strings.Contains(low, "provider") {
		t.Errorf("debug mode must preserve engineer-readable wording; got body=%s", body)
	}
}

// =====================================================================
// Scenario 4 — Disclosure-policy hot-swap mid-process
//
// Same gateway instance, flip Mode at runtime → next response uses
// the new wording. Confirms Responder.SetDisclosure feeds the package-
// level activeDisclosure (error_sanitize.go's atomic.Pointer) under
// the hood; no listener restart required.
// =====================================================================

func TestE2E_DisclosureHotSwap_NextRequestUsesNewMode(t *testing.T) {
	up := newIPv4TestServer(t, always503Handler())
	defer up.Close()

	// Build the dispatcher directly so we can flip mode on it later.
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-test", Status: "enabled", Priority: 1}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 2000, StreamTimeoutMs: 2000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, nil, nil, adapters, respkg.NewDefaultFormatterRegistry())
	dispatcher.SetDisclosurePolicy(configsync.DisclosurePolicy{Mode: "anonymized"})

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	gateway := newIPv4TestServer(t, srv.Handler())
	defer gateway.Close()

	// Helper: only Message field matters for disclosure. Code/Type
	// are stable contracts (here "server_error" / "upstream_unavailable")
	// preserved across all modes — must NOT match them when checking for
	// leaks.
	extractMessage := func(body []byte) string {
		var got struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &got)
		return strings.ToLower(got.Error.Message)
	}

	// First call — anonymized, Message must NOT carry leaky words.
	resp1, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(chatRequestBody()))
	if err != nil {
		t.Fatalf("call 1: %v", err)
	}
	body1, _ := io.ReadAll(resp1.Body)
	resp1.Body.Close()
	msg1 := extractMessage(body1)
	if strings.Contains(msg1, "upstream") || strings.Contains(msg1, "provider") {
		t.Errorf("call 1 (anonymized) message leaks; body=%s", body1)
	}

	// Flip mode → transparent. Next response Message lets engineer wording through.
	dispatcher.SetDisclosurePolicy(configsync.DisclosurePolicy{Mode: "transparent"})

	resp2, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(chatRequestBody()))
	if err != nil {
		t.Fatalf("call 2: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	msg2 := extractMessage(body2)
	if !strings.Contains(msg2, "upstream") && !strings.Contains(msg2, "provider") {
		t.Errorf("call 2 (transparent) must surface engineer wording in message; body=%s", body2)
	}

	// Flip back to anonymized — third call's Message scrubbed again.
	dispatcher.SetDisclosurePolicy(configsync.DisclosurePolicy{Mode: "anonymized"})

	resp3, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(chatRequestBody()))
	if err != nil {
		t.Fatalf("call 3: %v", err)
	}
	body3, _ := io.ReadAll(resp3.Body)
	resp3.Body.Close()
	msg3 := extractMessage(body3)
	if strings.Contains(msg3, "upstream") || strings.Contains(msg3, "provider") {
		t.Errorf("call 3 (anonymized again) message must scrub; body=%s", body3)
	}
}

// =====================================================================
// Scenario 5 — Stable Code across modes
//
// Code is the documented contract clients switch on. Mode change
// must NEVER change Code/Type/HTTPStatus, only Message. Pin this so
// future sanitize-helper edits can't accidentally regress.
// =====================================================================

func TestE2E_DisclosureModes_CodeAndTypeStableAcrossModes(t *testing.T) {
	up := newIPv4TestServer(t, always503Handler())
	defer up.Close()

	codes := map[string]string{}
	types := map[string]string{}
	statuses := map[string]int{}

	for _, mode := range []string{"anonymized", "transparent", "debug"} {
		gateway := newIPv4TestServer(t, newDisclosureErrorGateway(up.URL, mode,
			[]model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-test", Status: "enabled", Priority: 1}},
		))

		resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(chatRequestBody()))
		if err != nil {
			gateway.Close()
			t.Fatalf("mode=%s: %v", mode, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		gateway.Close()

		var got struct {
			Error struct {
				Code string `json:"code"`
				Type string `json:"type"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &got)

		codes[mode] = got.Error.Code
		types[mode] = got.Error.Type
		statuses[mode] = resp.StatusCode
	}

	// All three modes must agree on Code, Type, HTTPStatus.
	if codes["anonymized"] != codes["transparent"] || codes["transparent"] != codes["debug"] {
		t.Errorf("Code differs across modes: %v", codes)
	}
	if types["anonymized"] != types["transparent"] || types["transparent"] != types["debug"] {
		t.Errorf("Type differs across modes: %v", types)
	}
	if statuses["anonymized"] != statuses["transparent"] || statuses["transparent"] != statuses["debug"] {
		t.Errorf("HTTPStatus differs across modes: %v", statuses)
	}
}

// =====================================================================
// PARTIAL #98 backfill — Anthropic + Gemini inbound envelopes
//
// SanitizeErrorMessage runs in WriteProtocolError BEFORE the envelope
// writer (writeAnthropicError / writeGeminiError) — so the same
// anonymized message must end up scrubbed regardless of which protocol-
// specific envelope shape the client receives. Earlier disclosure E2E
// scenarios only exercised the OpenAI flat envelope; if the resale-
// mode contract is to hold, the protocol-specific envelopes must NOT
// leak "upstream"/"provider"/"vendor" either.
//
// These tests use the existing dispatcher pipeline + DisclosurePolicy
// but route through /v1/messages (Anthropic) and /v1beta/.../generateContent
// (Gemini) inbound paths. Same always-503 upstream, same expectation
// (anonymized message scrubbed, Code stable across modes).
// =====================================================================

// newDisclosureAnthropicGateway: same as newDisclosureErrorGateway but
// inbound is /v1/messages so the response goes through writeAnthropicError.
func newDisclosureAnthropicGateway(upstreamURL string, mode string, keys []model.PoolKey) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("claude-3-5-sonnet", []model.ModelRoute{{
		ProviderID: "anthropic", UpstreamName: "claude-3-5-sonnet", BaseURL: upstreamURL, AuthType: "x-api-key", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("anthropic", keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 2000, StreamTimeoutMs: 2000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, respkg.NewDefaultFormatterRegistry())
	dispatcher.SetDisclosurePolicy(configsync.DisclosurePolicy{Mode: mode})

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

// newDisclosureGeminiGateway: same shape, /v1beta/models/...:generateContent
// inbound → writeGeminiError envelope.
func newDisclosureGeminiGateway(upstreamURL string, mode string, keys []model.PoolKey) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gemini-1.5-pro", []model.ModelRoute{{
		ProviderID: "gemini", UpstreamName: "gemini-1.5-pro", BaseURL: upstreamURL, AuthType: "x-goog-api-key", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("gemini", keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 2000, StreamTimeoutMs: 2000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, respkg.NewDefaultFormatterRegistry())
	dispatcher.SetDisclosurePolicy(configsync.DisclosurePolicy{Mode: mode})

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

func TestE2E_DisclosureAnonymized_AnthropicEnvelope_SanitizesMessage(t *testing.T) {
	up := newIPv4TestServer(t, always503Handler())
	defer up.Close()

	gateway := newIPv4TestServer(t, newDisclosureAnthropicGateway(up.URL, "anonymized",
		[]model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "ant-test", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json",
		strings.NewReader(`{"model":"claude-3-5-sonnet","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	var payload struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode anthropic envelope: %v body=%s", err, body)
	}
	if payload.Type != "error" {
		t.Errorf("anthropic outer type=%q want \"error\"", payload.Type)
	}
	if payload.Error.Code != "upstream_unavailable" {
		t.Errorf("Code (stable contract): got %q want upstream_unavailable", payload.Error.Code)
	}
	// Gateway exhausts plans on upstream 503 and emits ErrUpstreamUnavailable
	// which is HTTP 502 — mapAnthropicErrorType for 502 → "api_error"
	// (only 503 lands on "overloaded_error").
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("HTTP status: got %d want 502 (gateway promotes upstream-exhaust to 502)", resp.StatusCode)
	}
	if payload.Error.Type != "api_error" {
		t.Errorf("anthropic type for 502: got %q want api_error", payload.Error.Type)
	}
	assertNoUpstreamWords(t, payload.Error.Message, "anonymized anthropic")
}

func TestE2E_DisclosureAnonymized_GeminiEnvelope_SanitizesMessage(t *testing.T) {
	up := newIPv4TestServer(t, always503Handler())
	defer up.Close()

	gateway := newIPv4TestServer(t, newDisclosureGeminiGateway(up.URL, "anonymized",
		[]model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gem-test", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1beta/models/gemini-1.5-pro:generateContent", "application/json",
		strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	var payload struct {
		Error struct {
			Code    float64 `json:"code"`
			Message string  `json:"message"`
			Status  string  `json:"status"`
			Details []struct {
				Metadata map[string]any `json:"metadata"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode gemini envelope: %v body=%s", err, body)
	}
	// Same reasoning as Anthropic: gateway promotes upstream-exhaust to
	// 502; mapGeminiErrorStatus(502) → "INTERNAL" (default ≥500 branch).
	if int(payload.Error.Code) != http.StatusBadGateway {
		t.Errorf("gemini error.code: got %v want 502 (gateway promotes upstream-exhaust to 502)", payload.Error.Code)
	}
	if payload.Error.Status != "INTERNAL" {
		t.Errorf("gemini error.status: got %q want INTERNAL", payload.Error.Status)
	}
	// Gateway internal code lives in details metadata — must stay
	// upstream_unavailable for client routing logic.
	if len(payload.Error.Details) == 0 {
		t.Fatalf("gemini details required: %s", body)
	}
	if code, _ := payload.Error.Details[0].Metadata["gateway_code"].(string); code != "upstream_unavailable" {
		t.Errorf("gateway_code in details: got %q want upstream_unavailable", code)
	}
	assertNoUpstreamWords(t, payload.Error.Message, "anonymized gemini")
}

// Differentiator: transparent mode passes engineer-readable text through
// on Anthropic envelope — proves the disclosure layer is exercising
// the envelope writer, not just text matching by coincidence.
func TestE2E_DisclosureTransparent_AnthropicEnvelope_PassesVerbatim(t *testing.T) {
	up := newIPv4TestServer(t, always503Handler())
	defer up.Close()

	gateway := newIPv4TestServer(t, newDisclosureAnthropicGateway(up.URL, "transparent",
		[]model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "ant-test", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json",
		strings.NewReader(`{"model":"claude-3-5-sonnet","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var payload struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &payload)
	// Transparent must carry the engineer-readable Message verbatim —
	// i.e. NOT scrubbed. The canonical ErrUpstreamUnavailable message
	// contains "Upstream" so we use that as the positive signal.
	if !strings.Contains(strings.ToLower(payload.Error.Message), "upstream") {
		t.Errorf("transparent must pass verbatim message containing 'upstream'; got %q", payload.Error.Message)
	}
}

// assertNoUpstreamWords scans a string for the architecture-leak words
// (upstream/provider/vendor) and fails if any appear. Case-insensitive.
// Used to enforce the resale-mode contract on every protocol envelope.
func assertNoUpstreamWords(t *testing.T, msg, ctx string) {
	t.Helper()
	low := strings.ToLower(msg)
	for _, leak := range []string{"upstream", "provider", "vendor"} {
		if strings.Contains(low, leak) {
			t.Errorf("%s message leaks %q: %q", ctx, leak, msg)
		}
	}
	if msg == "" {
		t.Errorf("%s message is empty (sanitize should produce a generic message, not empty)", ctx)
	}
}
