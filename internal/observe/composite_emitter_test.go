package observe

import (
	"bytes"
	"net/http"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// compositeInnerRecorder is a production-shaped inner sink: it implements
// EventEmitter + RawBodyEventEmitter so a real *RawBodyEmitter worker can
// forward built events to it, exactly like *KafkaEmitter / *LogEmitter do in
// production wiring (cmd/gateway/wire_observe.go:wrapAndRegisterEmitterFull).
type compositeInnerRecorder struct {
	mu  sync.Mutex
	raw []*model.RawBodyEvent
}

func (r *compositeInnerRecorder) EmitUsage(*model.UsageEvent) {}
func (r *compositeInnerRecorder) EmitOps(*model.OpsEvent)     {}
func (r *compositeInnerRecorder) EmitRawBody(e *model.RawBodyEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.raw = append(r.raw, e)
}

func (r *compositeInnerRecorder) events() []*model.RawBodyEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*model.RawBodyEvent, len(r.raw))
	copy(out, r.raw)
	return out
}

// newProductionShapedComposite builds the exact composite shape that
// cmd/gateway/wire_observe.go constructs in production: a *BufferedEmitter
// (usage/request/ops pipeline) joined with a real *RawBodyEmitter (worker
// pools live), both forwarding to the same downstream sink.
func newProductionShapedComposite(inner EventEmitter) *CompositeEmitter {
	be := NewBufferedEmitter(inner, 128)
	rb := NewRawBodyEmitter(RawBodyEmitterConfig{
		Inner:          inner,
		IngestCapacity: 128,
		ProcessWorkers: 1,
		UploadCapacity: 128,
		UploadWorkers:  1,
	})
	return NewCompositeEmitter(be, rb)
}

// TestCompositeEmitter_SatisfiesRawBodyCapturer is the direct regression test
// for the production bug. *CompositeEmitter is the emitter type held on the
// request hot path (cmd/gateway wiring), and raw_body_capture.go activates the
// fast path (Capture → worker pool → S3 upload) ONLY when the runtime emitter
// satisfies RawBodyCapturer. Before the fix the sole Close method promoted to
// *CompositeEmitter was the *void* Close() from the embedded *BufferedEmitter,
// while RawBodyCapturer requires Close() error — signature mismatch — so every
// emitter.(RawBodyCapturer) comma-ok in raw_body_capture.go was false and all
// captures silently fell to the legacy inline path.
func TestCompositeEmitter_SatisfiesRawBodyCapturer(t *testing.T) {
	inner := &compositeInnerRecorder{}
	ce := newProductionShapedComposite(inner)
	defer ce.CloseAll()

	if _, ok := interface{}(ce).(RawBodyCapturer); !ok {
		t.Fatal("*CompositeEmitter must satisfy observe.RawBodyCapturer so the raw-body fast path activates in production; it does not — the embedded *BufferedEmitter's void Close() shadows the required Close() error")
	}
}

// TestCompositeEmitter_EmitRoutesThroughFastPath proves the public Emit*RawBody
// helpers take the Capture (fast) branch — not the legacy inline branch — when
// handed the production composite. The two branches leave a distinct, fully
// synchronous fingerprint on rc.RawBodyRefs, written before the helper returns:
//
//   - fast path  (addRefFromPending):   PayloadSHA256 == "" (worker hashes later)
//   - legacy path (rawBodyRefFromEvent): PayloadSHA256 populated inline
//
// An 8 KiB body (> the 4 KiB inline threshold) also pins external storage.
func TestCompositeEmitter_EmitRoutesThroughFastPath(t *testing.T) {
	inner := &compositeInnerRecorder{}
	ce := newProductionShapedComposite(inner)

	body := bytes.Repeat([]byte("x"), 8*1024) // > 4 KiB inline threshold
	rc := &model.RequestContext{RequestID: "req-fastpath-client", RawBody: body}
	req, err := http.NewRequest(http.MethodPost, "https://example.test/v1/chat/completions", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}

	EmitClientRequestRawBody(ce, rc, req)

	if len(rc.RawBodyRefs) != 1 {
		t.Fatalf("expected exactly one raw body ref, got %d", len(rc.RawBodyRefs))
	}
	ref := rc.RawBodyRefs[0]
	if ref.PayloadSHA256 != "" {
		t.Fatalf("fast path (Capture) defers SHA256 to the worker, leaving rc ref SHA256 empty; got %q — the legacy inline path ran, i.e. the composite was NOT recognised as a RawBodyCapturer", ref.PayloadSHA256)
	}
	if ref.PayloadStorage != model.RawBodyStorageExternal {
		t.Fatalf("8KiB body maps to external storage, got %q", ref.PayloadStorage)
	}

	// Upstream-request variant follows the same fast-path contract.
	rcUp := &model.RequestContext{RequestID: "req-fastpath-upstream"}
	EmitUpstreamRequestRawBody(ce, rcUp, req, body)
	if len(rcUp.RawBodyRefs) != 1 {
		t.Fatalf("upstream: expected one raw body ref, got %d", len(rcUp.RawBodyRefs))
	}
	if sha := rcUp.RawBodyRefs[0].PayloadSHA256; sha != "" {
		t.Fatalf("upstream fast path must leave ref SHA256 empty, got %q (legacy path ran)", sha)
	}

	// Drain the worker pools and confirm the captured events were actually
	// forwarded end-to-end to the downstream sink — the fast path is not just
	// enqueued, it completes.
	ce.CloseAll()
	if got := len(inner.events()); got != 2 {
		t.Fatalf("expected 2 forwarded raw body events after drain, got %d", got)
	}
}
