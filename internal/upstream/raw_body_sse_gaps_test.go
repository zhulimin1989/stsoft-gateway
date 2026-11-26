package upstream

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
)

// 8.2: when the upstream answers HTTP (200 + SSE headers) but stalls before
// the first frame, the first-token watchdog truncates the committed stream
// (2026-10-15 early-flush contract: headers are committed at upstream 2xx,
// so no 504 envelope can be synthesized — the client sees a 200 stream cut
// short with StreamEndReason=first_token_timeout). The RawBodyEvent trail
// must still carry an upstream_response terminal with frame_count=0 so an
// operator can tell "upstream responded then stalled" apart from "never
// connected". StatusCode records the upstream's actual HTTP status (200).
func TestStream_RawBodyCapture_FirstTokenTimeout_EmitsEmptyUpstreamTerminal(t *testing.T) {
	released := make(chan struct{})
	defer close(released)
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-released // hold past the first-token deadline
	}))
	defer up.Close()

	emitter := &rawBodyCaptureEmitter{}
	tr := newTestTransport(TransportOptions{
		StreamTimeoutMs:       30000,
		FirstTokenTimeoutMs:   150, // fire well before teardown
		RawBodyCaptureEnabled: true,
		Emitter:               emitter,
	})
	rc := model.NewRequestContext(30000)
	rc.RequestID = "req-sse-ttfb-raw"
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}

	result := tr.Stream(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		UpstreamModel: "gpt-4o",
		APIKey:        "k",
	}), rc, httptest.NewRecorder())

	if result.Success || result.StatusCode != http.StatusOK || !result.Streamed {
		t.Fatalf("expected non-success 200+Streamed (committed stream truncated), got success=%v status=%d streamed=%v", result.Success, result.StatusCode, result.Streamed)
	}

	var terminal *model.RawBodyEvent
	sawUpstreamRequest := false
	for _, ev := range emitter.rawBody {
		switch ev.CaptureKind {
		case model.RawBodyCaptureUpstreamRequest:
			sawUpstreamRequest = true
		case model.RawBodyCaptureUpstreamResponse:
			terminal = ev
		}
	}
	if !sawUpstreamRequest {
		t.Fatalf("expected an upstream_request event, got %+v", emitter.rawBody)
	}
	if terminal == nil {
		t.Fatalf("first-token timeout must emit an upstream_response terminal, got %+v", emitter.rawBody)
	}
	if terminal.FrameCount != 0 {
		t.Errorf("terminal FrameCount = %d, want 0 (no frame ever arrived)", terminal.FrameCount)
	}
	if !terminal.IsFinal {
		t.Errorf("terminal must be IsFinal")
	}
	if terminal.StreamEndReason != model.StreamEndFirstTokenTimeout {
		t.Errorf("terminal StreamEndReason = %q, want %q", terminal.StreamEndReason, model.StreamEndFirstTokenTimeout)
	}
	if terminal.StatusCode != 200 {
		t.Errorf("terminal StatusCode = %d, want 200 (upstream HTTP status, not the client-facing 504)", terminal.StatusCode)
	}
}

// 8.3: an SSE-requested call whose upstream answers HTTP 4xx/5xx returns a
// plain error envelope (never enters the frame loop). The synchronous Do()
// path captures this as upstream_response; the SSE path must too, or the two
// diverge. Mirrors TestDo_RawBodyCapture for the streaming case.
func TestStream_RawBodyCapture_UpstreamHTTPError_EmitsUpstreamResponseBody(t *testing.T) {
	const errBody = `{"error":{"type":"rate_limit_error","message":"slow down"}}`
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(errBody))
	}))
	defer up.Close()

	emitter := &rawBodyCaptureEmitter{}
	tr := newTestTransport(TransportOptions{
		StreamTimeoutMs:       5000,
		FirstTokenTimeoutMs:   5000,
		RawBodyCaptureEnabled: true,
		Emitter:               emitter,
	})
	rc := model.NewRequestContext(5000)
	rc.RequestID = "req-sse-http-error-raw"
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}

	result := tr.Stream(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		UpstreamModel: "gpt-4o",
		APIKey:        "k",
	}), rc, httptest.NewRecorder())

	if result.Success || result.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected non-success 429, got success=%v status=%d", result.Success, result.StatusCode)
	}

	var resp *model.RawBodyEvent
	for _, ev := range emitter.rawBody {
		if ev.CaptureKind == model.RawBodyCaptureUpstreamResponse {
			resp = ev
		}
	}
	if resp == nil {
		t.Fatalf("SSE upstream HTTP error must emit an upstream_response RawBodyEvent (parity with non-SSE Do), got %+v", emitter.rawBody)
	}
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("upstream_response StatusCode = %d, want 429", resp.StatusCode)
	}
	if resp.PayloadSizeBytes != int64(len(errBody)) {
		t.Errorf("upstream_response PayloadSizeBytes = %d, want %d (the error body)", resp.PayloadSizeBytes, len(errBody))
	}
}
