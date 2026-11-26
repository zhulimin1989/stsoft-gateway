package upstream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

// Idle mid-stream must keep the upstream body alive long enough for a
// bounded network drain to recover trailing usage+[DONE] (S6). Previously
// idle cancelled the request ctx immediately, so in-flight usage was lost
// and metering fell back to estimated (byte/4).
func TestStream_IdleTimeout_NetworkDrainRecoversTrailingUsage(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprintf(w, "data: {\"id\":\"s6\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		// Longer than idle (150ms), shorter than drain budget (2s).
		time.Sleep(400 * time.Millisecond)
		_, _ = fmt.Fprintf(w, "data: {\"id\":\"s6\",\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":22,\"total_tokens\":33}}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = fmt.Fprintf(w, "data: {\"id\":\"s6\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = fmt.Fprintf(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:               30000,
		FirstTokenTimeoutMs:           5000,
		StreamIdleTimeoutMs:           150,
		StreamUsageDrainMs:            2000,
		StreamUsageDrainMaxConcurrent: 8,
	}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(30000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		UpstreamModel: "gpt-4o",
		APIKey:        "test",
	})

	start := time.Now()
	result := transport.Stream(context.Background(), plan, rc, w)
	elapsed := time.Since(start)

	if !result.Success && result.Error != nil && rc.TokenSource != "provider" {
		// Stream may report non-success on idle path depending on classification;
		// metering is what this test locks.
		t.Logf("result success=%v status=%d err=%v end=%s", result.Success, result.StatusCode, result.Error, rc.StreamEndReason)
	}
	if rc.TokenSource != "provider" || rc.InputTokens != 11 || rc.OutputTokens != 22 || rc.TotalTokens != 33 {
		t.Fatalf("want provider 11/22/33 after idle network drain; got source=%q tokens=%d/%d/%d end=%s elapsed=%v body=%q",
			rc.TokenSource, rc.InputTokens, rc.OutputTokens, rc.TotalTokens, rc.StreamEndReason, elapsed, w.Body.String())
	}
	if !rc.SSETerminalFrameSeen {
		t.Fatal("drain must seal SSETerminalFrameSeen from trailing [DONE]")
	}
	// Must not hang near/past a multi-second wall beyond idle+drain.
	if elapsed > 5*time.Second {
		t.Fatalf("stream took %v — exceeds idle+drain budget (pod hang risk)", elapsed)
	}
}

// M1: metering-only after idle must not hang when the upstream stays silent.
// Exit is solely the delayed cancel timer (drainMs); lock that Stream returns
// within idle+drain and falls back to estimated (byte/4).
func TestStream_IdleTimeout_SilentUpstream_UnblocksWithEstimated(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprintf(w, "data: {\"id\":\"m1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		// No further frames — hold the connection open until gateway cancels.
		<-r.Context().Done()
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:               30000,
		FirstTokenTimeoutMs:           5000,
		StreamIdleTimeoutMs:           150,
		StreamUsageDrainMs:            2000,
		StreamUsageDrainMaxConcurrent: 8,
	}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(30000)
	rc.Stream = true
	rc.BodySize = 40
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		UpstreamModel: "gpt-4o",
		APIKey:        "test",
	})

	start := time.Now()
	_ = transport.Stream(context.Background(), plan, rc, w)
	elapsed := time.Since(start)

	if elapsed > 3*time.Second {
		t.Fatalf("silent-after-idle hung %v — want unblock within idle(150ms)+drain(2s) (<3s)", elapsed)
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, want estimated after silent idle (no trailing usage)", rc.TokenSource)
	}
	if rc.StreamEndReason != model.StreamEndIdleTimeout {
		t.Fatalf("StreamEndReason=%q, want %q", rc.StreamEndReason, model.StreamEndIdleTimeout)
	}
	if rc.TotalTokens <= 0 {
		t.Fatalf("TotalTokens=%d, want byte/4 estimate > 0", rc.TotalTokens)
	}
}

// Clean upstream EOF after a complete usage frame (no [DONE]) must keep
// provider authority — OpenAI-compatible proxies sometimes omit the
// terminator and close the body instead (S4).
func TestStream_BodyExhausted_CompleteUsageWithoutDONE_KeepsProvider(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprintf(w, "data: {\"id\":\"s4\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"}}]}\n\n")
		_, _ = fmt.Fprintf(w, "data: {\"id\":\"s4\",\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":8,\"total_tokens\":15}}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		// EOF — no [DONE]
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:     10000,
		FirstTokenTimeoutMs: 5000,
		StreamIdleTimeoutMs: 5000,
		StreamUsageDrainMs:  1000,
	}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(10000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		UpstreamModel: "gpt-4o",
		APIKey:        "test",
	})

	_ = transport.Stream(context.Background(), plan, rc, w)
	if rc.TokenSource != "provider" || rc.TotalTokens != 15 {
		t.Fatalf("want provider total=15 on usage+EOF; got source=%q in=%d out=%d total=%d terminal=%v",
			rc.TokenSource, rc.InputTokens, rc.OutputTokens, rc.TotalTokens, rc.SSETerminalFrameSeen)
	}
	if !rc.SSETerminalFrameSeen {
		t.Fatal("bodyExhausted must seal SSETerminalFrameSeen for complete OpenAI usage")
	}
}

// nprod customer gap: disconnect while the upstream has already emitted
// the trailing usage frame. Client abort must not cancel the upstream
// request context, otherwise net/http drops the in-flight body and drain
// cannot recover provider usage for normal settlement.
func TestStream_ClientAbort_NetworkDrainRecoversTrailingUsage(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprintf(w, "data: {\"id\":\"nprod\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		// Longer than the client-abort trigger, shorter than drain (2s).
		time.Sleep(250 * time.Millisecond)
		_, _ = fmt.Fprintf(w, "data: {\"id\":\"nprod\",\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":22,\"total_tokens\":33}}\n\n")
		_, _ = fmt.Fprintf(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:               30000,
		FirstTokenTimeoutMs:           5000,
		StreamIdleTimeoutMs:           30000,
		StreamUsageDrainMs:            2000,
		StreamUsageDrainMaxConcurrent: 8,
	}, adapters)

	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := httptest.NewRecorder()
	w := &cancelAfterFirstFlush{ResponseWriter: rec, Flusher: rec, cancel: cancel}
	rc := model.NewRequestContext(30000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		UpstreamModel: "gpt-4o",
		APIKey:        "test",
	})

	start := time.Now()
	result := transport.Stream(parent, plan, rc, w)
	elapsed := time.Since(start)

	if result.Success {
		t.Fatal("client abort must still fail the attempt")
	}
	if rc.StreamEndReason != model.StreamEndClientDisconnect {
		t.Fatalf("end reason=%q, want client_disconnect", rc.StreamEndReason)
	}
	if rc.FailureCode != "sse_client_cancelled" {
		t.Fatalf("failure code=%q, want sse_client_cancelled", rc.FailureCode)
	}
	if rc.TokenSource != "provider" || rc.InputTokens != 11 || rc.OutputTokens != 22 || rc.TotalTokens != 33 {
		t.Fatalf("want provider 11/22/33 after abort-with-trailing-usage; got source=%q in=%d out=%d total=%d terminal=%v",
			rc.TokenSource, rc.InputTokens, rc.OutputTokens, rc.TotalTokens, rc.SSETerminalFrameSeen)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("stream took %v — exceeds abort+drain budget", elapsed)
	}
}

type cancelAfterFirstFlush struct {
	http.ResponseWriter
	http.Flusher
	cancel context.CancelFunc
	once   sync.Once
}

func (w *cancelAfterFirstFlush) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.once.Do(func() {
		if w.cancel != nil {
			w.cancel()
		}
	})
	return n, err
}

func TestShortTailDrainBeforeCancel_AlwaysCancels(t *testing.T) {
	resizeStreamUsageDrainSem(4)
	cancelled := false
	cancel := func() { cancelled = true }
	reader := bufioReaderFromString("")
	rc := &model.RequestContext{RequestID: "cancel-check", SSEOutputChars: 1, TTFBMs: 1}
	opts := normalizeTransportOptions(TransportOptions{StreamUsageDrainMs: 50, StreamUsageDrainMaxConcurrent: 4})
	shortTailDrainBeforeCancel(&streamConnHolder{}, cancel, reader, func([]byte, *model.RequestContext) int { return 0 },
		rc, opts, new(bool), new(bool), nil, "openai", true)
	if !cancelled {
		t.Fatal("shortTailDrainBeforeCancel must always invoke cancel (K8s conn leak guard)")
	}
}

func bufioReaderFromString(s string) *bufio.Reader {
	return bufio.NewReader(bytes.NewReader([]byte(s)))
}
