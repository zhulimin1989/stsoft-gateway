package observe

// EmitRecorder is a debug/triage facility added for admindebug UI inspection
// of event-emission outcomes. NOT a production feature — the whole file +
// the `notifyEmit(...)` call sites + the admindebug emit handlers + the UI
// tab are designed to be torn out cleanly:
//
//  1. rm internal/observe/emit_recorder.go
//  2. grep -rn 'notifyEmit\|EmitRecorder\|RecordEmit' internal/ cmd/ → delete every hit
//  3. rm internal/admindebug/handlers_emit.go
//  4. revert the new "Emitter" tab block in internal/admindebug/ui/index.html
//
// Everything in this file is gated behind a package-private atomic pointer —
// when no recorder is registered (`SetEmitRecorder` never called) the hook
// is a single `Load()`+nil-check, zero allocation on the hot path.

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/outbox"
)

// EmitResult labels the outcome of one emit attempt. Mirrors the slog
// taxonomy the KafkaEmitter already uses (ok / L1 fail → outbox / L2 fail
// → dropped) so the admindebug UI can show the same buckets operators
// see in dashboards.
type EmitResult string

const (
	// EmitResultOK — payload accepted by the inner emitter (Kafka write
	// returned no error, or LogEmitter unconditionally succeeds).
	EmitResultOK EmitResult = "ok"
	// EmitResultFailL2 — Kafka send failed and the outbox L2 fallback
	// also failed (or wasn't configured). Event was dropped.
	EmitResultFailL2 EmitResult = "fail_l2"
	// EmitResultFallbackOutbox — Kafka send failed but the outbox L2
	// accepted the payload; control-server's outbox replayer will pick
	// it up later. Not a data loss, but a degraded path worth surfacing.
	EmitResultFallbackOutbox EmitResult = "fallback_outbox"
	// EmitResultMarshalError — payload couldn't even be JSON-marshaled
	// (programming bug); no Kafka call attempted.
	EmitResultMarshalError EmitResult = "marshal_error"
)

// EmitRecord is one entry in the ring buffer. Fields kept primitive so
// MaskJSONInPlace can walk the JSON marshal of a slice of these without
// custom reflection.
type EmitRecord struct {
	Seq         uint64           `json:"seq"`
	Timestamp   time.Time        `json:"timestamp"`
	Kind        outbox.EventKind `json:"kind"`        // usage / error / process / request / ops
	Topic       string           `json:"topic"`       // Kafka topic OR "log" for LogEmitter
	RequestID   string           `json:"request_id"`  // empty for ops events without request_id
	Result      EmitResult       `json:"result"`
	ErrMsg      string           `json:"err_msg,omitempty"`
	PayloadSize int              `json:"payload_size"`
	// Payload is the JSON-marshaled event body. We store the bytes (not
	// the typed struct) so admindebug can serve them through
	// MaskJSONInPlace without knowing the struct shape per-kind.
	Payload json.RawMessage `json:"payload,omitempty"`
}

// EmitRecorder is the recording sink. Callers (KafkaEmitter / LogEmitter
// at end of each Emit method) push a record; admindebug reads via
// Snapshot / Counts.
type EmitRecorder interface {
	Record(rec EmitRecord)
	// Snapshot returns up to `limit` most recent records matching the
	// filter (empty string = no filter for that field). Order: newest
	// first. limit=0 means "all currently buffered".
	Snapshot(kind outbox.EventKind, result EmitResult, limit int) []EmitRecord
	// SnapshotFiltered is a richer variant for admindebug — same newest-
	// first walk but lets the caller add a request_id substring filter
	// (case-sensitive contains; empty = no filter). limit <= 0 returns
	// every match in the buffer (no upstream cap from the recorder side;
	// the buffer itself is fixed capacity per recorder construction).
	SnapshotFiltered(kind outbox.EventKind, result EmitResult, requestID string, limit int) []EmitRecord
	// Counts returns the per-(kind, result) totals observed since
	// process start. Keys are formatted "<kind>:<result>" so the UI can
	// render a flat table without joining.
	Counts() map[string]uint64
	// BufferedTotal is the number of records currently in the ring
	// buffer (≤ capacity). TotalSeen is the lifetime total (≥
	// BufferedTotal).
	BufferedTotal() int
	TotalSeen() uint64
}

// inMemoryEmitRecorder is a fixed-capacity ring buffer with per-bucket
// monotonic counters. All access serialised under mu; the buffer is sized
// for debug volumes (default 1000) so lock contention is irrelevant.
type inMemoryEmitRecorder struct {
	mu       sync.Mutex
	buf      []EmitRecord
	capacity int
	// next is the write index modulo capacity. nextSeq is the
	// monotonic record id (also exposed as TotalSeen).
	next    int
	full    bool
	nextSeq uint64
	// counts is keyed "<kind>:<result>". Lifetime totals, not bucketed by
	// time — UI computes deltas client-side if needed.
	counts map[string]uint64
}

// NewInMemoryEmitRecorder constructs an in-memory ring buffer recorder.
// capacity ≤ 0 falls back to 1000 (the "good enough for debug" default
// from the design discussion).
func NewInMemoryEmitRecorder(capacity int) *inMemoryEmitRecorder {
	if capacity <= 0 {
		capacity = 1000
	}
	return &inMemoryEmitRecorder{
		buf:      make([]EmitRecord, capacity),
		capacity: capacity,
		counts:   make(map[string]uint64),
	}
}

func (r *inMemoryEmitRecorder) Record(rec EmitRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextSeq++
	rec.Seq = r.nextSeq
	r.buf[r.next] = rec
	r.next = (r.next + 1) % r.capacity
	if r.next == 0 {
		r.full = true
	}
	r.counts[string(rec.Kind)+":"+string(rec.Result)]++
}

func (r *inMemoryEmitRecorder) Snapshot(kind outbox.EventKind, result EmitResult, limit int) []EmitRecord {
	return r.SnapshotFiltered(kind, result, "", limit)
}

func (r *inMemoryEmitRecorder) SnapshotFiltered(kind outbox.EventKind, result EmitResult, requestID string, limit int) []EmitRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.next
	if r.full {
		n = r.capacity
	}
	out := make([]EmitRecord, 0, n)
	// Walk newest-first by stepping back from (next-1) wrapping around.
	idx := r.next - 1
	if idx < 0 {
		idx += r.capacity
	}
	for i := 0; i < n; i++ {
		rec := r.buf[idx]
		idx--
		if idx < 0 {
			idx += r.capacity
		}
		if kind != "" && rec.Kind != kind {
			continue
		}
		if result != "" && rec.Result != result {
			continue
		}
		// request_id filter: case-sensitive substring contains. Most
		// operators paste either a full UUID or a prefix, both work.
		if requestID != "" && !strings.Contains(rec.RequestID, requestID) {
			continue
		}
		out = append(out, rec)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func (r *inMemoryEmitRecorder) Counts() map[string]uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]uint64, len(r.counts))
	for k, v := range r.counts {
		out[k] = v
	}
	return out
}

func (r *inMemoryEmitRecorder) BufferedTotal() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.full {
		return r.capacity
	}
	return r.next
}

func (r *inMemoryEmitRecorder) TotalSeen() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.nextSeq
}

// recorderHolder wraps the EmitRecorder interface so atomic.Value always
// sees the same concrete type across SetEmitRecorder calls (atomic.Value
// panics on type changes). The wrapper's `r` field carries nil when the
// recorder is disabled, so consumers just nil-check inner.
type recorderHolder struct{ r EmitRecorder }

// activeRecorder holds the registered recorder. atomic.Value so the hot
// path (notifyEmit) is wait-free. Always stores recorderHolder.
var activeRecorder atomic.Value // recorderHolder

// SetEmitRecorder registers the recorder; subsequent emits will record
// into it. Pass nil to disable. Safe to call at any time, but typically
// called once at startup from cmd/gateway/main.go.
func SetEmitRecorder(r EmitRecorder) {
	activeRecorder.Store(recorderHolder{r: r})
}

// CurrentEmitRecorder exposes the registered recorder for handlers that
// need to read its state (admindebug). Returns nil when none registered.
func CurrentEmitRecorder() EmitRecorder {
	v := activeRecorder.Load()
	if v == nil {
		return nil
	}
	h, ok := v.(recorderHolder)
	if !ok {
		return nil
	}
	return h.r
}

// notifyEmit is the hot-path hook the emitters call at the end of each
// Emit method. When no recorder is registered it's a single atomic load
// and nil-check, ~5ns; otherwise it shapes the record and calls Record.
//
// payload is the already-JSON-marshaled event bytes; we keep them
// verbatim (callers must not mutate after handing off).
func notifyEmit(kind outbox.EventKind, topic, requestID string, payload []byte, result EmitResult, emitErr error) {
	v := activeRecorder.Load()
	if v == nil {
		return
	}
	h, ok := v.(recorderHolder)
	if !ok || h.r == nil {
		return
	}
	r := h.r
	rec := EmitRecord{
		Timestamp:   time.Now().UTC(),
		Kind:        kind,
		Topic:       topic,
		RequestID:   requestID,
		Result:      result,
		PayloadSize: len(payload),
	}
	if emitErr != nil {
		rec.ErrMsg = emitErr.Error()
	}
	if len(payload) > 0 {
		// Copy bytes so a caller buffer-reuse doesn't mutate the
		// recorded snapshot. We accept the alloc — this path only
		// runs when the recorder is enabled, i.e. debug mode.
		dup := make([]byte, len(payload))
		copy(dup, payload)
		rec.Payload = dup
	}
	r.Record(rec)
}
