package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

// clientWriteRaceDetector fakes the client-side http.ResponseWriter the way
// production wires it: w itself implements InjectFinalUsageIfNeeded (the
// response.SSETransformWriter shape) and writes DIRECTLY to the inner writer —
// it has no knowledge of sse_transport.go's clientWriteMu. That is exactly the
// production bug surface: if the transport calls the injector without holding
// clientWriteMu, its writes race the keepalive goroutine's writes on the same
// ResponseWriter.
//
// Determinism strategy: keepalive frames block inside Write on a gate until
// either the injection write re-enters (race detected: hit=true) or the gate
// times out. With the bug, injection does not queue on the mutex, so it
// re-enters Write while keepalive is parked inside it → hit. With the fix,
// injection queues on clientWriteMu until keepalive's gate times out and
// releases the mutex → no re-entry → hit stays false.
type clientWriteRaceDetector struct {
	header  http.Header
	inWrite atomic.Bool
	hit     atomic.Bool
	gate    chan struct{}
	parked  chan struct{} // signals "a keepalive write is parked inside Write"
}

func newClientWriteRaceDetector() *clientWriteRaceDetector {
	return &clientWriteRaceDetector{
		header: http.Header{},
		gate:   make(chan struct{}, 1),
		parked: make(chan struct{}, 1),
	}
}

func (d *clientWriteRaceDetector) Header() http.Header { return d.header }
func (d *clientWriteRaceDetector) WriteHeader(int)     {}

func (d *clientWriteRaceDetector) Write(p []byte) (int, error) {
	if !d.inWrite.CompareAndSwap(false, true) {
		d.hit.Store(true)
		select {
		case d.gate <- struct{}{}:
		default:
		}
		d.inWrite.Store(false)
		return len(p), nil
	}
	if bytes.HasPrefix(p, []byte(": keepalive")) {
		select {
		case d.parked <- struct{}{}:
		default:
		}
		select {
		case <-d.gate:
		case <-time.After(800 * time.Millisecond):
		}
	}
	d.inWrite.Store(false)
	return len(p), nil
}

func (d *clientWriteRaceDetector) Flush() {
	if !d.inWrite.CompareAndSwap(false, true) {
		d.hit.Store(true)
		select {
		case d.gate <- struct{}{}:
		default:
		}
	}
	d.inWrite.Store(false)
}

// InjectFinalUsageIfNeeded mirrors response.SSETransformWriter: direct inner
// write, no transport lock (the lock lives in sse_transport.go's caller).
func (d *clientWriteRaceDetector) InjectFinalUsageIfNeeded() error {
	_, err := d.Write([]byte("data: {\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5}}\n\n"))
	if err == nil {
		d.Flush()
	}
	return err
}

// M1: the [DONE]-branch synthetic usage injection and the exit-path finalize /
// injection must hold clientWriteMu, or they race the keepalive goroutine's
// writes on the same http.ResponseWriter (undefined behavior; corrupts the
// client wire under load). Detector gate makes the race deterministic.
func TestStream_KeepaliveVsUsageInjection_NoConcurrentClientWrites(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	detector := newClientWriteRaceDetector()
	detectorParked := detector.parked
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprintf(w, "data: {\"id\":\"m1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		// Silence long enough for the keepalive loop to start injecting; the
		// parked signal then guarantees the [DONE] arrives while keepalive is
		// parked inside its gated Write holding clientWriteMu.
		time.Sleep(80 * time.Millisecond)
		select {
		case <-detectorParked:
		case <-time.After(2 * time.Second):
		}
		// No usage frame: the [DONE]-branch must synthesize one from the
		// streamed "hi" (fallback estimation), and that injection is the
		// write under test. No upstream frame is forwarded before [DONE], so
		// the main loop never queues on the gated mutex first.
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
		StreamTimeoutMs:               10000,
		FirstTokenTimeoutMs:           5000,
		StreamIdleTimeoutMs:           8000,
		StreamUsageDrainMs:            1000,
		StreamUsageDrainMaxConcurrent: 8,
		SSEKeepaliveIntervalMs:        40,
	}, adapters)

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

	start := time.Now()
	result := transport.Stream(context.Background(), plan, rc, detector)
	elapsed := time.Since(start)

	if detector.hit.Load() {
		t.Fatal("concurrent client writes detected: usage injection raced the keepalive goroutine (injector must hold clientWriteMu)")
	}
	if elapsed > 5*time.Second {
		t.Fatalf("stream took %v — test scaffolding should converge well under the hard fuse", elapsed)
	}
	if !result.Success {
		t.Fatalf("stream should succeed; err=%v end=%s", result.Error, rc.StreamEndReason)
	}
	if !rc.SSETerminalFrameSeen {
		t.Fatal("[DONE] must seal terminal frame")
	}
}
