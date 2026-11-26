package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-27: production CF 504 on long generations even though the
// gateway's own timeouts were healthy (first_token 30s / default 60s /
// stream 300s) and SSE keepalive (15s) was firing. Root cause: the
// client-facing SSE response headers lacked X-Accel-Buffering: no, so a
// buffering proxy hop between the gateway and Cloudflare (nginx /
// ingress controller) could hold the stream — token frames AND the 15s
// keepalive comments never reached CF, so CF saw no origin activity and
// 504'd at its 100s edge timeout. The gateway meanwhile streamed happily
// into the buffer and never tripped its own timeouts.
//
// X-Accel-Buffering: no is the standard signal nginx-family proxies and
// many ingress controllers honour to flush a stream through immediately
// instead of buffering. It belongs on every SSE response.

func TestStream_ClientHeaders_DisableProxyBuffering(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		fl := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		fl.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		fl.Flush()
	}))
	defer up.Close()

	transport := NewHTTPTransport(TransportOptions{TimeoutMs: 2000, StreamTimeoutMs: 2000}, NewDefaultAdapterRegistry(nil))
	w := httptest.NewRecorder()
	rc := &model.RequestContext{RequestID: "req-buffering", InboundProtocol: "openai"}
	rc.Std = &model.StandardRequest{
		Model: "gpt-4o", Stream: true,
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, UpstreamModel: "gpt-4o", APIKey: "test"})

	result := transport.Stream(context.Background(), plan, rc, w)
	if !result.Success {
		t.Fatalf("expected success, got %v", result.Error)
	}

	// The fix: SSE responses must disable downstream proxy buffering so
	// token frames + keepalive reach Cloudflare and reset its edge timer.
	if got := w.Header().Get("X-Accel-Buffering"); got != "no" {
		t.Errorf("SSE response must set X-Accel-Buffering: no to prevent intermediary buffering "+
			"(the production CF 504 root cause); got %q", got)
	}
	// Regression guard: the existing streaming headers must remain.
	if got := w.Header().Get("Content-Type"); got != "text/event-stream" {
		t.Errorf("Content-Type=%q want text/event-stream", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("Cache-Control=%q want no-cache", got)
	}
}
