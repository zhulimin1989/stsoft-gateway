package e2e

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
	"gopkg.in/yaml.v3"
)

func TestE2E_RawBodyEvent_ClientUpstreamResponseRefs(t *testing.T) {
	events := &reliabilityEventCapture{}
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-raw", "gpt-4o", []any{
			map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"},
		}, map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newRawBodyCaptureGateway(up.URL, events))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"api_key=should_be_redacted"}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-secret-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	rawEvents := waitForRawEvents(t, events, 4)
	byKind := map[model.RawBodyCaptureKind][]*model.RawBodyEvent{}
	for _, ev := range rawEvents {
		byKind[ev.CaptureKind] = append(byKind[ev.CaptureKind], ev)
		if ev.PayloadStorage != model.RawBodyStorageInline {
			t.Fatalf("small payloads should be inline in this test, got %+v", ev)
		}
		if _, ok := ev.Headers["Authorization"]; ok {
			t.Fatalf("authorization header must be scrubbed from raw body event: %+v", ev.Headers)
		}
	}
	for _, kind := range []model.RawBodyCaptureKind{model.RawBodyCaptureClientRequest, model.RawBodyCaptureUpstreamRequest, model.RawBodyCaptureUpstreamResponse, model.RawBodyCaptureClientResponse} {
		if len(byKind[kind]) == 0 {
			t.Fatalf("missing raw body event kind %s; got=%+v", kind, byKind)
		}
	}

	clientReqPayload := decodeRawPayload(t, byKind[model.RawBodyCaptureClientRequest][0])
	if strings.Contains(clientReqPayload, "should_be_redacted") || !strings.Contains(clientReqPayload, "[REDACTED]") {
		t.Fatalf("client request raw body was not scrubbed: %s", clientReqPayload)
	}

	requestEvents := waitForRequestEvents(t, events, 1)
	if len(requestEvents[0].RawBodyRefs) < 4 {
		t.Fatalf("RequestEvent should carry all raw body refs, got %+v", requestEvents[0].RawBodyRefs)
	}
}

func TestE2E_RawBodyEvent_PolicyOff_StillEmitsRequestEvent(t *testing.T) {
	events := &reliabilityEventCapture{}
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-raw", "gpt-4o", []any{
			map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"},
		}, map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}))
	}))
	defer up.Close()

	var policy infra.RawBodyCapturePolicy
	if err := yaml.Unmarshal([]byte(`
capture_client_request: false
capture_upstream_request: false
capture_upstream_response: false
capture_client_response: false
sample_rate_permille: 1000
capture_success: true
capture_failures: true
`), &policy); err != nil {
		t.Fatalf("unmarshal raw body policy: %v", err)
	}
	gateway := newIPv4TestServer(t, newRawBodyCaptureGatewayWithPolicy(up.URL, events, policy))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"api_key=should_be_redacted"}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-secret-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	requestEvents := waitForRequestEvents(t, events, 1)
	if len(requestEvents) != 1 {
		t.Fatalf("expected one RequestEvent, got %d", len(requestEvents))
	}
	if len(requestEvents[0].RawBodyRefs) != 0 {
		t.Fatalf("policy-off request should not carry raw body refs, got %+v", requestEvents[0].RawBodyRefs)
	}
	if len(events.raw) != 0 {
		t.Fatalf("policy-off request should not emit raw body events, got %+v", events.raw)
	}
}

func newRawBodyCaptureGateway(upstreamURL string, events *reliabilityEventCapture) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: upstreamURL, AuthType: "bearer", Priority: 1, Capabilities: e2eDefaultRouteCapabilities}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k-raw", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}})
	profiles := providerprofile.NewRegistry()
	profiles.Register(providerprofile.OpenAICompatibleProfile("openai"))
	adapters := upstream.NewDefaultAdapterRegistry(profiles)
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000, RawBodyCaptureEnabled: true, Emitter: events}, adapters)
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, events, nil, adapters, nil)
	dispatcher.SetRawBodyCapture(true)
	cfg := testGatewayConfig()
	cfg.Events.RawBodyEventEnabled = true
	cfg.Events.RawBodyCaptureEnabled = true
	srv := ingress.NewServer(cfg, dispatcher, nil, ingress.ServerOptions{Emitter: events, RawBodyCaptureEnabled: true})
	return srv.Handler()
}

func newRawBodyCaptureGatewayWithPolicy(upstreamURL string, events *reliabilityEventCapture, policy infra.RawBodyCapturePolicy) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: upstreamURL, AuthType: "bearer", Priority: 1, Capabilities: e2eDefaultRouteCapabilities}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k-raw", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}})
	profiles := providerprofile.NewRegistry()
	profiles.Register(providerprofile.OpenAICompatibleProfile("openai"))
	adapters := upstream.NewDefaultAdapterRegistry(profiles)
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000, RawBodyCaptureEnabled: true, Emitter: events}, adapters)
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, events, nil, adapters, nil)
	dispatcher.SetRawBodyCapture(true)
	cfg := testGatewayConfig()
	cfg.Events.RawBodyEventEnabled = true
	cfg.Events.RawBodyCaptureEnabled = true
	cfg.Events.RawBodyCapturePolicy = policy
	srv := ingress.NewServer(cfg, dispatcher, nil, ingress.ServerOptions{Emitter: events, RawBodyCaptureEnabled: true})
	return srv.Handler()
}

func waitForRawEvents(t *testing.T, events *reliabilityEventCapture, min int) []*model.RawBodyEvent {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		events.mu.Lock()
		if len(events.raw) >= min {
			out := append([]*model.RawBodyEvent(nil), events.raw...)
			events.mu.Unlock()
			return out
		}
		events.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d raw body events", min)
	return nil
}

func waitForRequestEvents(t *testing.T, events *reliabilityEventCapture, min int) []*model.RequestEvent {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		events.mu.Lock()
		if len(events.requests) >= min {
			out := append([]*model.RequestEvent(nil), events.requests...)
			events.mu.Unlock()
			return out
		}
		events.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d request events", min)
	return nil
}

func decodeRawPayload(t *testing.T, ev *model.RawBodyEvent) string {
	t.Helper()
	payload, err := base64.StdEncoding.DecodeString(ev.PayloadInline)
	if err != nil {
		t.Fatalf("decode raw payload: %v", err)
	}
	return string(payload)
}
