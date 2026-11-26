package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

func newOpenAICompatibleProviderGatewayWithEmitter(logicalModel string, route model.ModelRoute, keys []model.PoolKey, emitter observe.EventEmitter) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel(logicalModel, []model.ModelRoute{route})

	pool := model.NewKeyPool()
	pool.SetProviderKeys(route.ProviderID, keys)

	profiles := providerprofile.NewRegistry()
	profiles.Register(providerprofile.OpenAICompatibleProfile(route.ProviderID))
	adapters := upstream.NewDefaultAdapterRegistry(profiles)
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, emitter, nil, adapters, nil)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil, ingress.ServerOptions{Emitter: emitter})
	return srv.Handler()
}

func TestE2E_UsageExtras_TokenBreakdown(t *testing.T) {
	events := &reliabilityEventCapture{}
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":                 "chatcmpl-usage-extras",
			"object":             "chat.completion",
			"model":              "gpt-5.4-upstream",
			"system_fingerprint": "fp_usage_123",
			"service_tier":       "priority",
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{
				"prompt_tokens":     100,
				"completion_tokens": 50,
				"total_tokens":      150,
				"prompt_tokens_details": map[string]any{
					"cached_tokens": 30,
					"audio_tokens":  7,
				},
				"completion_tokens_details": map[string]any{
					"reasoning_tokens":           20,
					"audio_tokens":               9,
					"accepted_prediction_tokens": 8,
					"rejected_prediction_tokens": 3,
				},
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAICompatibleProviderGatewayWithEmitter(
		"gpt-5.4",
		model.ModelRoute{ProviderID: "openai-compatible-usage", UpstreamName: "gpt-5.4-upstream", BaseURL: up.URL, AuthType: "bearer", Priority: 1, Capabilities: []string{"chat"}},
		[]model.PoolKey{{ID: "k-usage", ProviderID: "openai-compatible-usage", Plaintext: "usage-secret", Status: "enabled", Priority: 1}},
		events,
	))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, string(body))
	}

	usage := waitForUsageEvent(t, events)
	if usage.PromptTokens != 100 || usage.CompletionTokens != 50 || usage.TotalTokens != 150 {
		t.Fatalf("core usage lost: %+v", usage)
	}
	wantExtras := map[string]int64{
		"cached_tokens":                     30,
		"prompt_audio_tokens":               7,
		"reasoning_tokens":                  20,
		"completion_audio_tokens":           9,
		"openai_accepted_prediction_tokens": 8,
		"openai_rejected_prediction_tokens": 3,
	}
	for key, want := range wantExtras {
		if got := usage.TokenExtras[key]; got != want {
			t.Fatalf("TokenExtras[%s]=%d, want %d; all=%+v", key, got, want, usage.TokenExtras)
		}
	}
	if got := usage.VendorExtras["service_tier"]; got != "priority" {
		t.Fatalf("VendorExtras[service_tier]=%q, want priority; all=%+v", got, usage.VendorExtras)
	}
	if got := usage.VendorExtras["system_fingerprint"]; got != "fp_usage_123" {
		t.Fatalf("VendorExtras[system_fingerprint]=%q, want fp_usage_123; all=%+v", got, usage.VendorExtras)
	}
}

func waitForUsageEvent(t *testing.T, events *reliabilityEventCapture) *model.UsageEvent {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		events.mu.Lock()
		if len(events.usage) > 0 {
			ev := events.usage[0]
			events.mu.Unlock()
			return ev
		}
		events.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for usage event")
	return nil
}
