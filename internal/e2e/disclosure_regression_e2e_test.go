package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// TestE2E_XModelID_CrossProvider_NeverLeaksUpstreamWireName guards
// against the P0.1 leak where X-Model-ID got the upstream wire model
// string (e.g. "claude-3-5-sonnet-20240620") instead of the logical
// model the client requested (e.g. "gpt-4o"). Anonymized mode promise
// is "客户端永远看不出谁服务的" — the wire model name encodes the
// provider in nearly every case.
//
// Setup: OpenAI client requesting gpt-4o → gateway routes to Anthropic
// upstream → upstream returns its own wire model name in the response
// body. The gateway response X-Model-ID header MUST be the logical
// "gpt-4o", NOT the upstream's "claude-..." string.
func TestE2E_XModelID_CrossProvider_NeverLeaksUpstreamWireName(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Anthropic-shaped response (cross-protocol scenario): model
		// field carries the wire name. The body is for transform/format
		// flow; what we ultimately assert is the X-Model-ID header.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "msg_1",
			"type":    "message",
			"model":   "claude-3-5-sonnet-20240620",
			"role":    "assistant",
			"content": []any{map[string]any{"type": "text", "text": "hi"}},
			"usage":   map[string]int{"input_tokens": 1, "output_tokens": 1},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	modelHeader := resp.Header.Get("X-Model-ID")
	if modelHeader == "" {
		t.Fatalf("X-Model-ID empty — should be logical model %q", "gpt-4o")
	}
	if strings.Contains(modelHeader, "claude") || strings.Contains(modelHeader, "20240620") {
		t.Fatalf("REGRESSION: X-Model-ID leaked upstream wire model %q — anonymized mode broken", modelHeader)
	}
	// Should be the logical model (or at least something not provider-identifying).
	if modelHeader != "gpt-4o" {
		t.Errorf("X-Model-ID = %q, want gpt-4o (logical)", modelHeader)
	}

	// X-Upstream-Request-ID must not appear in anonymized mode (the
	// default for newCrossProtocolGateway). Even an opaque ID can
	// fingerprint the provider (Anthropic "req_011CSW..." vs OpenAI
	// "req_abc..."), so it stays gated behind ExposeProviderName.
	if got := resp.Header.Get("X-Upstream-Request-ID"); got != "" {
		t.Errorf("REGRESSION: X-Upstream-Request-ID leaked %q in anonymized mode", got)
	}
}
