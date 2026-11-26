package observe

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokenplatform/gateway/internal/model"
)

// recordingInnerEmitter captures every event flavor for end-to-end assertions
// on the RawBodyEmitter pipeline. Only EmitRawBody is exercised by this
// suite; the other methods exist to satisfy the EventEmitter contract.
//
// 2026-05-25: migrated from BufferedEmitter to RawBodyEmitter as part of the
// raw-body subsystem extraction (Move 1+2 of the 100% capture design).
type recordingInnerEmitter struct {
	mu       sync.Mutex
	rawBody  []*model.RawBodyEvent
	rawBlock chan struct{}
}

func (e *recordingInnerEmitter) EmitUsage(_ *model.UsageEvent) {}
func (e *recordingInnerEmitter) EmitOps(_ *model.OpsEvent)     {}
func (e *recordingInnerEmitter) EmitRawBody(event *model.RawBodyEvent) {
	if e.rawBlock != nil {
		<-e.rawBlock
	}
	e.mu.Lock()
	e.rawBody = append(e.rawBody, event)
	e.mu.Unlock()
}

func (e *recordingInnerEmitter) snapshot() []*model.RawBodyEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]*model.RawBodyEvent, len(e.rawBody))
	copy(out, e.rawBody)
	return out
}

// stubRawBodyStore wires PutRawBody to a configurable URI / error so the
// upload-side behavior under both success and failure can be asserted.
type stubRawBodyStore struct {
	uri       string
	err       error
	delay     time.Duration
	calls     atomic.Int64
	lastEvent atomic.Pointer[model.RawBodyEvent]
}

func (s *stubRawBodyStore) PutRawBody(ctx context.Context, event *model.RawBodyEvent, _ []byte) (string, error) {
	s.calls.Add(1)
	s.lastEvent.Store(event)
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	if s.err != nil {
		return "", s.err
	}
	return s.uri, nil
}

// newExternalPending builds a rawBodyPending that's guaranteed to take the
// external-storage path. Pads the payload to at least 8 bytes and sets
// InlineThreshold=4 so the `len(scrubbed) <= threshold` check fails and
// processOne routes through the upload pool. Mirrors what newDrainTestEvent
// did before the BufferedEmitter→RawBodyEmitter migration.
func newExternalPending(payload []byte) *rawBodyPending {
	const minLen = 8
	const threshold = 4
	buf := append([]byte(nil), payload...)
	if len(buf) < minLen {
		buf = append(buf, make([]byte, minLen-len(buf))...)
	}
	return &rawBodyPending{
		EventID:          uuid.New().String(),
		RequestID:        "req-drain",
		CaptureKind:      model.RawBodyCaptureClientResponse,
		CapturedAtMicros: time.Now().UnixMicro(),
		Payload:          buf,
		MediaKind:        "text",
		InlineThreshold:  threshold,
	}
}

// newInlinePending forces the inline path via a high threshold.
func newInlinePending(payload []byte) *rawBodyPending {
	return &rawBodyPending{
		EventID:          uuid.New().String(),
		RequestID:        "req-inline",
		CaptureKind:      model.RawBodyCaptureClientRequest,
		CapturedAtMicros: time.Now().UnixMicro(),
		Payload:          append([]byte(nil), payload...),
		MediaKind:        "text",
		InlineThreshold:  currentInlineThreshold(),
	}
}

func waitForCount(t *testing.T, inner *recordingInnerEmitter, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(inner.snapshot()) >= want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d events, got %d", want, len(inner.snapshot()))
}

func newDrainTestEmitter(inner EventEmitter, store RawBodyStore, opts ...func(*RawBodyEmitterConfig)) *RawBodyEmitter {
	cfg := RawBodyEmitterConfig{
		Inner:          inner,
		Store:          store,
		IngestCapacity: 16,
		ProcessWorkers: 1,
		UploadCapacity: 16,
		UploadWorkers:  1,
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	return NewRawBodyEmitter(cfg)
}

func TestRawBodyEmitter_UploadsBeforeForward_Success(t *testing.T) {
	inner := &recordingInnerEmitter{}
	store := &stubRawBodyStore{uri: "s3://bucket/key.raw"}
	rb := newDrainTestEmitter(inner, store)
	defer rb.Close() //nolint:errcheck

	rb.Capture(newExternalPending([]byte("payload-bytes")))

	waitForCount(t, inner, 1)
	got := inner.snapshot()[0]
	if got.PayloadURI != "s3://bucket/key.raw" {
		t.Fatalf("PayloadURI = %q, want store-returned URI", got.PayloadURI)
	}
	if len(got.PendingPayload) != 0 {
		t.Fatalf("PendingPayload must be cleared after upload, got %d bytes", len(got.PendingPayload))
	}
	if store.calls.Load() != 1 {
		t.Fatalf("PutRawBody invoked %d times, want 1", store.calls.Load())
	}
}

// failed URIs MUST be a small, stable reason set — they enter the wire-format
// event stream and are read by ops/billing as low-cardinality labels. Raw
// err.Error() text would leak paths/creds and blow up downstream metric labels.
func TestRawBodyEmitter_StampsStableReasonOnStoreError(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		wantURI string
	}{
		{name: "access_denied", err: errors.New("AccessDenied: not allowed for arn:aws:..."), wantURI: "failed:s3_access_denied"},
		{name: "forbidden", err: errors.New("403 Forbidden"), wantURI: "failed:s3_access_denied"},
		{name: "checksum_mismatch", err: errors.New("BadDigest: checksum mismatch"), wantURI: "failed:upload_checksum_mismatch"},
		{name: "generic_failure", err: errors.New("connection reset by peer"), wantURI: "failed:s3_put_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inner := &recordingInnerEmitter{}
			store := &stubRawBodyStore{err: tc.err}
			rb := newDrainTestEmitter(inner, store)
			defer rb.Close() //nolint:errcheck

			rb.Capture(newExternalPending([]byte("payload")))

			waitForCount(t, inner, 1)
			got := inner.snapshot()[0]
			if got.PayloadURI != tc.wantURI {
				t.Fatalf("PayloadURI = %q, want %q", got.PayloadURI, tc.wantURI)
			}
			if len(got.PendingPayload) != 0 {
				t.Fatalf("PendingPayload must be cleared even on store error")
			}
		})
	}
}

func TestRawBodyEmitter_StampsFailedURIWhenStoreUnwired(t *testing.T) {
	inner := &recordingInnerEmitter{}
	rb := newDrainTestEmitter(inner, nil)
	defer rb.Close() //nolint:errcheck

	rb.Capture(newExternalPending([]byte("payload")))

	waitForCount(t, inner, 1)
	got := inner.snapshot()[0]
	if got.PayloadURI != "failed:external_storage_unwired" {
		t.Fatalf("PayloadURI = %q, want failed:external_storage_unwired", got.PayloadURI)
	}
}

func TestRawBodyEmitter_SkipsUploadForInlineEvents(t *testing.T) {
	inner := &recordingInnerEmitter{}
	store := &stubRawBodyStore{uri: "s3://should-not-call"}
	rb := newDrainTestEmitter(inner, store)
	defer rb.Close() //nolint:errcheck

	rb.Capture(newInlinePending([]byte("hello")))

	waitForCount(t, inner, 1)
	if store.calls.Load() != 0 {
		t.Fatalf("inline events must not trigger PutRawBody, got %d calls", store.calls.Load())
	}
	got := inner.snapshot()[0]
	if got.PayloadStorage != model.RawBodyStorageInline {
		t.Fatalf("expected inline storage, got %q", got.PayloadStorage)
	}
	if got.PayloadInline == "" {
		t.Fatal("PayloadInline must be populated for inline path")
	}
}

func TestRawBodyEmitter_AppliesPutTimeout(t *testing.T) {
	inner := &recordingInnerEmitter{}
	// Store sleeps 200ms; upload timeout 30ms ⇒ ctx.Err() should fire.
	store := &stubRawBodyStore{uri: "s3://b/k", delay: 200 * time.Millisecond}
	rb := newDrainTestEmitter(inner, store, func(c *RawBodyEmitterConfig) {
		c.PutTimeout = 30 * time.Millisecond
	})
	defer rb.Close() //nolint:errcheck

	rb.Capture(newExternalPending([]byte("payload")))

	waitForCount(t, inner, 1)
	got := inner.snapshot()[0]
	if got.PayloadURI != "failed:s3_put_timeout" {
		t.Fatalf("PayloadURI = %q, want failed:s3_put_timeout", got.PayloadURI)
	}
}

// Regression guard: even with a slow store, Capture on the producer
// goroutine must return promptly (it just enqueues onto ingestCh). The
// 200ms upload happens off-path on the upload worker. SLO < 1ms hot path,
// generous 30ms bound to absorb GC / scheduler noise on CI.
func TestRawBodyEmitter_CapturePathStaysFast_NetworkAtUploadOnly(t *testing.T) {
	inner := &recordingInnerEmitter{}
	store := &stubRawBodyStore{uri: "s3://b/k", delay: 200 * time.Millisecond}
	rb := newDrainTestEmitter(inner, store)
	defer rb.Close() //nolint:errcheck

	start := time.Now()
	rb.Capture(newExternalPending([]byte("payload")))
	elapsed := time.Since(start)
	if elapsed > 30*time.Millisecond {
		t.Fatalf("Capture blocked %v with slow store — producer must not wait for upload", elapsed)
	}
}

func TestRawBodyEmitter_UploadParallelism(t *testing.T) {
	// With 4 upload workers and a 50ms upload latency, 8 events should
	// complete in roughly 2× the per-call duration (≈100ms), not 8×
	// (400ms). Generous bound to keep this test resilient on slow CI.
	inner := &recordingInnerEmitter{}
	store := &stubRawBodyStore{uri: "s3://b/k", delay: 50 * time.Millisecond}
	rb := newDrainTestEmitter(inner, store, func(c *RawBodyEmitterConfig) {
		c.IngestCapacity = 32
		c.ProcessWorkers = 4
		c.UploadCapacity = 32
		c.UploadWorkers = 4
	})
	defer rb.Close() //nolint:errcheck

	const n = 8
	for i := 0; i < n; i++ {
		rb.Capture(newExternalPending([]byte("p")))
	}
	start := time.Now()
	waitForCount(t, inner, n)
	elapsed := time.Since(start)
	if elapsed > 250*time.Millisecond {
		t.Fatalf("4 workers × 50ms × 8 jobs should finish ≤250ms, got %v", elapsed)
	}
	if store.calls.Load() != int64(n) {
		t.Fatalf("store calls = %d, want %d", store.calls.Load(), n)
	}
}

// IngestCapacity overflow — non-blocking drop with metric.
// Mirrors the prior BufferedEmitter overflow behaviour. Subsequent ingest
// after Close must also drop without panicking.
func TestRawBodyEmitter_DropsOnIngestQueueFull(t *testing.T) {
	inner := &recordingInnerEmitter{rawBlock: make(chan struct{})}
	store := &stubRawBodyStore{uri: "s3://b/k"}
	// Capacity 2, 1 worker that blocks forever in EmitRawBody (rawBlock).
	rb := newDrainTestEmitter(inner, store, func(c *RawBodyEmitterConfig) {
		c.IngestCapacity = 2
		c.ProcessWorkers = 1
		c.UploadCapacity = 2
		c.UploadWorkers = 1
	})
	defer func() {
		close(inner.rawBlock)
		_ = rb.Close()
	}()

	// Fill ingest queue past capacity. With 1 process worker stuck (sleeping
	// on rawBlock indirectly via forward → EmitRawBody), and capacity 2,
	// after a few calls the queue saturates and subsequent calls drop.
	for i := 0; i < 50; i++ {
		rb.Capture(newExternalPending([]byte("p")))
	}
	if got := rb.DroppedCount(); got == 0 {
		t.Fatalf("expected at least one drop under saturation, got 0")
	}
}
