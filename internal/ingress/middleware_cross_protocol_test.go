package ingress

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/observe"
)

// Audit #89: middleware-level failure paths (panic / overload / draining)
// were only tested on `/` with a string-contains assertion. The same code
// writes per-protocol error envelopes via WriteProtocolErrorForPath, but
// no test verified that /v1/messages, /v1/responses, /v1beta/... actually
// receive the correct envelope shape on these non-dispatch failures.
// Net effect: any path-inference regression in InferResponseContractFromPath
// (or a writer that defaulted to OpenAI flat for an unknown path) would
// only show up on chat — Anthropic / Gemini clients would silently get
// wrong-shape errors on panic/overload/draining.
//
// Also captures a co-discovered漏网: ReadinessMiddleware's inline draining
// APIError used Type="service_unavailable" — not in OpenAI canonical 5.
// Fixed alongside (now "server_error"), pinned by the assertions below.

// inboundPaths is the spread of inbound surfaces middleware can see.
// Each cell asserts the correct envelope shape after path inference.
type protoPath struct {
	name string
	path string
	// envShape is the renderer key — "openai_flat" / "anthropic" / "gemini"
	envShape string
}

var middlewareProtoPaths = []protoPath{
	{"chat", "/v1/chat/completions", "openai_flat"},
	{"responses", "/v1/responses", "openai_flat"},
	{"messages", "/v1/messages", "anthropic"},
	{"gemini", "/v1beta/models/gemini-1.5-pro:generateContent", "gemini"},
}

// assertProtocolErrorEnvelope verifies the response body matches the
// expected protocol-specific envelope and carries the supplied code +
// canonical Type. Reusable across recover / overload / draining tests.
func assertProtocolErrorEnvelope(t *testing.T, shape string, body []byte, wantCode, wantType string) {
	t.Helper()
	switch shape {
	case "openai_flat":
		var env struct {
			Error struct {
				Code, Type, Message string
			} `json:"error"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			t.Fatalf("openai_flat: decode envelope: %v body=%s", err, body)
		}
		if env.Error.Code != wantCode {
			t.Errorf("openai_flat code: got %q want %q", env.Error.Code, wantCode)
		}
		if env.Error.Type != wantType {
			t.Errorf("openai_flat type: got %q want %q", env.Error.Type, wantType)
		}
	case "anthropic":
		var env struct {
			Type  string `json:"type"`
			Error struct {
				Code, Type, Message string
			} `json:"error"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			t.Fatalf("anthropic: decode envelope: %v body=%s", err, body)
		}
		if env.Type != "error" {
			t.Errorf("anthropic outer type=%q want \"error\"", env.Type)
		}
		if env.Error.Code != wantCode {
			t.Errorf("anthropic code: got %q want %q", env.Error.Code, wantCode)
		}
	case "gemini":
		var env struct {
			Error struct {
				Code    float64 `json:"code"`
				Status  string  `json:"status"`
				Details []struct {
					Metadata map[string]any `json:"metadata"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(body, &env); err != nil {
			t.Fatalf("gemini: decode envelope: %v body=%s", err, body)
		}
		if len(env.Error.Details) == 0 {
			t.Fatalf("gemini details required: %s", body)
		}
		if env.Error.Details[0].Metadata["gateway_code"] != wantCode {
			t.Errorf("gemini gateway_code: got %v want %q", env.Error.Details[0].Metadata["gateway_code"], wantCode)
		}
		if env.Error.Details[0].Metadata["gateway_type"] != wantType {
			t.Errorf("gemini gateway_type: got %v want %q", env.Error.Details[0].Metadata["gateway_type"], wantType)
		}
	default:
		t.Fatalf("unknown shape %q", shape)
	}
}

// RecoverMiddleware panic → ErrInternal envelope per protocol.
func TestRecoverMiddleware_PanicProducesPerProtocolEnvelope(t *testing.T) {
	panicHandler := http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		panic("simulated handler panic")
	})
	wrapped := RecoverMiddleware(panicHandler)

	for _, p := range middlewareProtoPaths {
		t.Run(p.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, p.path, strings.NewReader(`{}`))
			w := httptest.NewRecorder()
			wrapped.ServeHTTP(w, req)

			if w.Code != http.StatusInternalServerError {
				t.Fatalf("panic must yield 500; got %d body=%s", w.Code, w.Body.String())
			}
			assertProtocolErrorEnvelope(t, p.envShape, w.Body.Bytes(), "internal_error", "server_error")
		})
	}
}

// MaxConnectionsMiddleware overflow → ErrLocalRateLimited envelope per protocol.
func TestMaxConnectionsMiddleware_OverloadProducesPerProtocolEnvelope(t *testing.T) {
	innerCalls := 0
	var mu sync.Mutex
	inner := http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		innerCalls++
		mu.Unlock()
	})
	// maxConns=0 → every request overflows on entry (current=1 > maxConns=0).
	wrapped := MaxConnectionsMiddleware(0, observe.NewNoopRecorder())(inner)

	for _, p := range middlewareProtoPaths {
		t.Run(p.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, p.path, strings.NewReader(`{}`))
			w := httptest.NewRecorder()
			wrapped.ServeHTTP(w, req)

			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("overload must yield 503; got %d body=%s", w.Code, w.Body.String())
			}
			assertProtocolErrorEnvelope(t, p.envShape, w.Body.Bytes(), "overloaded", "server_error")
		})
	}
	if innerCalls != 0 {
		t.Errorf("inner handler must NOT be reached when maxConns=0; got %d calls", innerCalls)
	}
}

// ReadinessMiddleware draining → custom APIError envelope per protocol,
// plus Retry-After: 10 header (ALB drain signal).
func TestReadinessMiddleware_DrainingProducesPerProtocolEnvelope(t *testing.T) {
	// Force the gate closed for the duration of these subtests.
	prev := ReadinessGate.Load()
	ReadinessGate.Store(false)
	t.Cleanup(func() { ReadinessGate.Store(prev) })

	inner := http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("ReadinessMiddleware MUST short-circuit when not ready; inner reached")
	})
	wrapped := ReadinessMiddleware(inner)

	for _, p := range middlewareProtoPaths {
		t.Run(p.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, p.path, strings.NewReader(`{}`))
			w := httptest.NewRecorder()
			wrapped.ServeHTTP(w, req)

			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("draining must yield 503; got %d body=%s", w.Code, w.Body.String())
			}
			if got := w.Header().Get("Retry-After"); got != "10" {
				t.Errorf("Retry-After: got %q want \"10\"", got)
			}
			// Audit Type漏网 fix: pre-cleanup was "service_unavailable"
			// (non-canonical); now "server_error" + Code="draining".
			assertProtocolErrorEnvelope(t, p.envShape, w.Body.Bytes(), "draining", "server_error")
		})
	}
}

// Probe paths bypass ReadinessMiddleware even when draining — kept
// alongside so a future "always 503 on drain" regression catches both.
func TestReadinessMiddleware_ProbePathsBypassDraining(t *testing.T) {
	prev := ReadinessGate.Load()
	ReadinessGate.Store(false)
	t.Cleanup(func() { ReadinessGate.Store(prev) })

	innerCalled := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		innerCalled = true
		w.WriteHeader(http.StatusOK)
	})
	wrapped := ReadinessMiddleware(inner)

	for _, probe := range []string{"/live", "/ready", "/health"} {
		t.Run(probe, func(t *testing.T) {
			innerCalled = false
			req := httptest.NewRequest(http.MethodGet, probe, nil)
			w := httptest.NewRecorder()
			wrapped.ServeHTTP(w, req)
			if !innerCalled {
				t.Errorf("probe path %s MUST reach inner handler when draining", probe)
			}
			if w.Code != http.StatusOK {
				t.Errorf("probe path %s: got %d want 200", probe, w.Code)
			}
		})
	}
}
