package upstream

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

// 2026-05-26 #48: cross-provider retry must NOT fire when the request
// body was likely flushed to the upstream — the upstream may have
// already started generating + decremented its quota, and retrying
// to a different provider would double-execute the customer's turn.
//
// Pre-fix transport.go returned UpstreamResult{NoRetry: false, ...}
// for EVERY net error, including connection-reset-after-body-sent /
// EOF mid-response / generic post-flush failures. Executor would
// dutifully fall back to the next provider and re-send.
//
// Fix: when the underlying error is NOT a known connection-phase
// error (DNS / dial / TLS handshake / refused), UpstreamResult.NoRetry
// is forced true so ShouldFallback() returns false.

// TestTransport_PostBodyEOF_ForcesNoRetry stands up a server that
// accepts the request, then forcibly closes the TCP connection
// without sending a response. The error reaches transport.Do as a
// post-write read error → must classify NoRetry=true.
func TestTransport_PostBodyEOF_ForcesNoRetry(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Hijack the connection and close it so the client sees an
		// EOF / connection reset AFTER having flushed the request body.
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Fatal("test server doesn't support Hijack")
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Fatalf("hijack: %v", err)
		}
		_ = conn.Close()
	}))
	defer up.Close()

	reg := NewAdapterRegistry()
	reg.RegisterRequest("openai", chat.NewOpenAI())
	reg.RegisterResponse("openai", chat.NewOpenAI())
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 5000}, reg)

	rc := model.NewRequestContext(5000)
	rc.InboundProtocol = "openai"
	rc.Hints = model.RoutingHints{Model: "gpt-4o"}
	rc.Std = &model.StandardRequest{Model: "gpt-4o"}
	rc.RawBody = []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)

	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "k",
		AuthType:      "bearer",
		UpstreamModel: "gpt-4o",
	})

	result := tr.Do(context.Background(), plan, rc)
	if result.Success {
		t.Fatal("expected failure (server closed connection)")
	}
	if !result.NoRetry {
		t.Fatalf("post-body EOF must force NoRetry=true to prevent cross-provider double-execute; got NoRetry=%v err=%v",
			result.NoRetry, result.Error)
	}
	if result.ShouldFallback() {
		t.Fatal("ShouldFallback() must be false when NoRetry is set (idempotency guard)")
	}
}

// TestTransport_DialPhase_AllowsFallback verifies the OTHER side of
// the contract: when the error is a known connection-phase failure
// (here: pointing at an unreachable port that refuses connections),
// NoRetry stays false so the executor CAN fall back to a different
// provider — the request body never reached any upstream.
func TestTransport_DialPhase_AllowsFallback(t *testing.T) {
	// Bind to an ephemeral port then immediately close → port unbound,
	// any subsequent connect attempt gets ECONNREFUSED on Linux/macOS
	// or WSAECONNREFUSED on Windows. Both errors.Is(syscall.ECONNREFUSED)
	// or the "connection refused" string fallback.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close() // free the port

	reg := NewAdapterRegistry()
	reg.RegisterRequest("openai", chat.NewOpenAI())
	reg.RegisterResponse("openai", chat.NewOpenAI())
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 2000}, reg)

	rc := model.NewRequestContext(2000)
	rc.InboundProtocol = "openai"
	rc.Hints = model.RoutingHints{Model: "gpt-4o"}
	rc.Std = &model.StandardRequest{Model: "gpt-4o"}
	rc.RawBody = []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)

	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       "http://" + addr,
		APIKey:        "k",
		AuthType:      "bearer",
		UpstreamModel: "gpt-4o",
	})

	result := tr.Do(context.Background(), plan, rc)
	if result.Success {
		t.Fatal("expected dial failure on closed port")
	}
	if result.NoRetry {
		t.Fatalf("dial-phase failure (connection refused / DNS) must allow cross-provider fallback; got NoRetry=true err=%v",
			result.Error)
	}
	// ShouldFallback should be true so the executor moves to next plan.
	if !result.ShouldFallback() {
		t.Fatalf("dial-phase 503 should permit fallback; ShouldFallback=false err=%v", result.Error)
	}
}

// TestTransport_NotImplementedForBody_StillReturnsResult is a thin
// sanity test: a SUCCESSFUL upstream response (no error) leaves
// NoRetry at the adapter-default (false) — the #48 wiring only fires
// on the error path. Regression guard so a future refactor doesn't
// accidentally make every Do() return NoRetry=true.
func TestTransport_SuccessPath_NoRetryStaysFalse(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"x","choices":[{"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer up.Close()

	reg := NewAdapterRegistry()
	reg.RegisterRequest("openai", chat.NewOpenAI())
	reg.RegisterResponse("openai", chat.NewOpenAI())
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 5000}, reg)

	rc := model.NewRequestContext(5000)
	rc.InboundProtocol = "openai"
	rc.Hints = model.RoutingHints{Model: "gpt-4o"}
	rc.Std = &model.StandardRequest{Model: "gpt-4o"}
	rc.RawBody = []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)

	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "k",
		AuthType:      "bearer",
		UpstreamModel: "gpt-4o",
	})
	result := tr.Do(context.Background(), plan, rc)
	if !result.Success {
		t.Fatalf("happy path must succeed; got err=%v", result.Error)
	}
	if result.NoRetry {
		t.Errorf("successful response must NOT carry NoRetry (would block legit fallbacks on downstream issues)")
	}
}
