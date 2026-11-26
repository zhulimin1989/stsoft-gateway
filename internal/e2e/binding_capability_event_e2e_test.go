package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// TestE2E_RequestEvent_CarriesCapabilityAndContract is the endpoint-level proof
// for PR3.3 + PR3.4: a real request flowing through the ingress handler must
// populate rc.Capability / rc.RequestContract (handleViaDecoder, PR3.3) and
// surface them on the emitted RequestEvent (BuildRequestEvent, PR3.4). Package
// tests can't see rc; only an end-to-end request through the handler + emitter
// proves the wiring (per the repo's "new handler behavior needs an endpoint
// test" rule).
func TestE2E_RequestEvent_CarriesCapabilityAndContract(t *testing.T) {
	events := &reliabilityEventCapture{}
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "chatcmpl-cap",
			"object": "chat.completion",
			"model":  "gpt-5.4-upstream",
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAICompatibleProviderGatewayWithEmitter(
		"gpt-5.4",
		model.ModelRoute{ProviderID: "openai-compatible-cap", UpstreamName: "gpt-5.4-upstream", BaseURL: up.URL, AuthType: "bearer", Priority: 1, Capabilities: []string{"chat"}},
		[]model.PoolKey{{ID: "k-cap", ProviderID: "openai-compatible-cap", Plaintext: "cap-secret", Status: "enabled", Priority: 1}},
		events,
	))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, string(body))
	}

	ev := waitForRequestEvent(t, events)
	if ev.Request.Capability != "chat" {
		t.Errorf("RequestEvent.Request.Capability=%q, want chat", ev.Request.Capability)
	}
	if ev.Request.RequestContract != "chat_completions" {
		t.Errorf("RequestEvent.Request.RequestContract=%q, want chat_completions", ev.Request.RequestContract)
	}
}

func waitForRequestEvent(t *testing.T, events *reliabilityEventCapture) *model.RequestEvent {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if reqs := events.requestEvents(); len(reqs) > 0 {
			return reqs[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for request event")
	return nil
}
