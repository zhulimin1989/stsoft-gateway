package observe

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// noopCapturer satisfies RawBodyCapturer but discards everything. Used by
// the hot path benchmark to isolate the cost of building rawBodyPending +
// channel send from any worker / sink cost.
type noopCapturer struct{}

func (noopCapturer) Capture(_ *rawBodyPending) {}
func (noopCapturer) Close() error              { return nil }
func (noopCapturer) EmitUsage(_ *model.UsageEvent) {}
func (noopCapturer) EmitOps(_ *model.OpsEvent)     {}

// BenchmarkEmitClientRequestRawBody_HotPath measures the producer-side cost
// of capturing a typical 5KB client request body through the fast path. SLO
// for raw body capture on the request handler goroutine: well below 1ms
// p99 (target ≪ 100μs per capture in normal CPU conditions). All scrub /
// sha256 / base64 / S3 / Kafka work runs off this path on the RawBodyEmitter
// worker pools.
//
// Run:  go test -run=^$ -bench=BenchmarkEmitClientRequestRawBody_HotPath -benchtime=2s ./internal/observe/
func BenchmarkEmitClientRequestRawBody_HotPath(b *testing.B) {
	cap := noopCapturer{}
	r, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://example/v1/chat/completions", nil)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Client-Request-ID", "client-bench")

	rc := &model.RequestContext{
		RequestID:       "req-bench",
		ClientRequestID: "client-bench",
		RawBody:         make([]byte, 5*1024),
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		EmitClientRequestRawBody(cap, rc, r)
		// AddRawBodyRef appends to rc.RawBodyRefs unboundedly across
		// iterations; truncate so the slice growth doesn't dominate
		// the measurement.
		if len(rc.RawBodyRefs) > 64 {
			rc.RawBodyRefs = rc.RawBodyRefs[:0]
		}
	}
}

// BenchmarkRawBodyEmitter_Capture isolates the channel send + drop accounting
// cost of RawBodyEmitter.Capture from rawBodyPending construction. The
// pending struct is pre-built; only the send path is timed.
func BenchmarkRawBodyEmitter_Capture(b *testing.B) {
	rb := NewRawBodyEmitter(RawBodyEmitterConfig{
		IngestCapacity: b.N + 16,
		ProcessWorkers: 1,
		UploadCapacity: 16,
		UploadWorkers:  1,
	})
	// Drain in background so the channel doesn't saturate during the
	// benchmark; the drain target is nil so no work is done.
	defer func() { _ = rb.Close() }()

	pending := &rawBodyPending{
		EventID:          "bench-event-id",
		RequestID:        "req-bench",
		ClientRequestID:  "client-bench",
		CaptureKind:      model.RawBodyCaptureClientRequest,
		CapturedAtMicros: time.Now().UnixMicro(),
		Payload:          make([]byte, 5*1024),
		InlineThreshold:  currentInlineThreshold(),
		MediaKind:        "text",
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rb.Capture(pending)
	}
}
