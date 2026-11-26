package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

func newAnthropicGatewayWithRoute(route model.ModelRoute, keys []model.PoolKey) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("claude-3-5-sonnet", []model.ModelRoute{defaultRouteCapsIfEmpty(route)})

	pool := model.NewKeyPool()
	pool.SetProviderKeys(route.ProviderID, keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	adapters := streamingAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, streamingFormatterRegistry())

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

func TestE2E_OpenAIInbound_Upstream429_OpenAIEnvelopeAndRetryAfter(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "2.5")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"message": "quota exhausted",
				"type":    "rate_limit_error",
				"code":    "quota_exceeded",
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "3" {
		t.Fatalf("Retry-After: got %q want 3", got)
	}

	var payload struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload.Error.Type != "rate_limit_error" {
		t.Fatalf("error.type: got %q want rate_limit_error", payload.Error.Type)
	}
	if payload.Error.Code != "rpm_exceeded" {
		t.Fatalf("error.code: got %q want rpm_exceeded", payload.Error.Code)
	}
	if payload.Error.Message == "" {
		t.Fatal("error.message must not be empty")
	}
}

func TestE2E_AnthropicInbound_Upstream429_AnthropicEnvelopeAndRetryAfter(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    "rate_limit_error",
				"message": "too many requests",
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json",
		strings.NewReader(`{"model":"claude-3-5-sonnet","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After: got %q want 2", got)
	}

	var payload struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload.Type != "error" {
		t.Fatalf("outer type: got %q want error", payload.Type)
	}
	if payload.Error.Type != "rate_limit_error" {
		t.Fatalf("error.type: got %q want rate_limit_error", payload.Error.Type)
	}
	if payload.Error.Code != "rpm_exceeded" {
		t.Fatalf("error.code: got %q want rpm_exceeded", payload.Error.Code)
	}
	if payload.Error.Message == "" {
		t.Fatal("error.message must not be empty")
	}
}

func TestE2E_GeminiInbound_Upstream400_GeminiEnvelope(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"code":    400,
				"status":  "INVALID_ARGUMENT",
				"message": "bad prompt",
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newGeminiGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1beta/models/gemini-1.5-pro:generateContent", "application/json",
		strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", resp.StatusCode)
	}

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
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if int(payload.Error.Code) != http.StatusBadRequest {
		t.Fatalf("error.code: got %v want 400", payload.Error.Code)
	}
	if payload.Error.Status != "INVALID_ARGUMENT" {
		t.Fatalf("error.status: got %q want INVALID_ARGUMENT", payload.Error.Status)
	}
	if payload.Error.Message == "" {
		t.Fatal("error.message must not be empty")
	}
	if len(payload.Error.Details) == 0 {
		t.Fatalf("error.details required")
	}
	if got := payload.Error.Details[0].Metadata["gateway_code"]; got != "invalid_request" {
		t.Fatalf("gateway_code: got %v want invalid_request", got)
	}
}

func TestE2E_AnthropicCountTokens_Upstream429_AnthropicEnvelopeAndRetryAfter(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "4")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"too many requests"}}`)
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

	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "4" {
		t.Fatalf("Retry-After: got %q want 4", got)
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
	if payload.Type != "error" {
		t.Fatalf("outer type: got %q want error", payload.Type)
	}
	if payload.Error.Type != "rate_limit_error" || payload.Error.Code != "rpm_exceeded" {
		t.Fatalf("unexpected anthropic count_tokens error envelope: %+v", payload)
	}
}

// Q5 review (2026-05-24): 4xx 失败请求完整观测链路 — pin that:
//   - RequestEvent emit with Error.Stage / Code / UpstreamStatusCode set
//   - 0 UsageEvent (no token-consumption fact on pre-streaming 4xx)
//   - 0 separately-emitted ErrorEvent (retired Phase 7B — failure detail
//     rides RequestEvent.Error, no parallel event)
//
// Without this end-to-end pin a regression that re-introduces ErrorEvent
// or drops the RequestEvent Error subtree would only show up at the
// integration / alerting layer, never in CI.
type protocolErrorE2EEventCapture struct {
	mu       sync.Mutex
	usage    []*model.UsageEvent
	requests []*model.RequestEvent
	ops      []*model.OpsEvent
	raw      []*model.RawBodyEvent
}

func (c *protocolErrorE2EEventCapture) EmitUsage(ev *model.UsageEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.usage = append(c.usage, ev)
}
func (c *protocolErrorE2EEventCapture) EmitRequest(ev *model.RequestEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, ev)
}
func (c *protocolErrorE2EEventCapture) EmitOps(ev *model.OpsEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ops = append(c.ops, ev)
}
func (c *protocolErrorE2EEventCapture) EmitRawBody(ev *model.RawBodyEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.raw = append(c.raw, ev)
}

var _ observe.EventEmitter = (*protocolErrorE2EEventCapture)(nil)

func newOpenAIGatewayWithEmitter(upstreamURL string, keys []model.PoolKey, emitter observe.EventEmitter) http.Handler {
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
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, emitter, nil, adapters, nil)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

func TestE2E_Upstream4xx_RequestEventCarriesError_NoOrphanEvents(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"message": "invalid api key",
				"type":    "invalid_request_error",
				"code":    "invalid_api_key",
			},
		})
	}))
	defer up.Close()

	cap := &protocolErrorE2EEventCapture{}
	gateway := newIPv4TestServer(t, newOpenAIGatewayWithEmitter(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1},
	}, cap))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	// Phase 7B contract: failure → RequestEvent (with Error filled),
	// no parallel ErrorEvent, no UsageEvent (no token-consumption fact).
	if len(cap.requests) != 1 {
		t.Fatalf("expected exactly 1 RequestEvent on 4xx failure, got %d", len(cap.requests))
	}
	if len(cap.usage) != 0 {
		t.Fatalf("expected 0 UsageEvent on pre-streaming 4xx (no token facts), got %d", len(cap.usage))
	}
	if len(cap.ops) != 0 {
		t.Errorf("expected 0 OpsEvent on per-request 4xx (request-scoped, not platform), got %d", len(cap.ops))
	}

	re := cap.requests[0]
	if re.Error == nil {
		t.Fatalf("RequestEvent.Error must be populated on failure; got nil. event=%+v", re)
	}
	if re.Error.Stage == "" {
		t.Errorf("RequestEvent.Error.Stage empty (want upstream stage marker)")
	}
	if re.Error.UpstreamStatusCode != http.StatusUnauthorized {
		t.Errorf("RequestEvent.Error.UpstreamStatusCode = %d, want 401", re.Error.UpstreamStatusCode)
	}
	if re.Usage.Status != "failure" {
		t.Errorf("RequestEvent.Usage.Status = %q, want failure", re.Usage.Status)
	}
	if re.Usage.StatusCode == 200 {
		t.Errorf("RequestEvent.Usage.StatusCode should reflect 4xx, got 200")
	}
}
