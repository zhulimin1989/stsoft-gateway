package observe

import "github.com/tokenplatform/gateway/internal/model"

// CompositeEmitter joins a *BufferedEmitter (usage / request / ops billing &
// audit pipeline) and a *RawBodyEmitter (independent raw body capture
// subsystem) into one object that satisfies both EventEmitter and
// RawBodyCapturer, plus the optional RequestEventEmitter / OpsEventEmitter
// / RawBodyEventEmitter sub-interfaces.
//
// Callers in the request hot path hold a single observe.EventEmitter
// reference (existing wiring convention). When raw_body_capture.go performs
// `emitter.(RawBodyCapturer)`, it lands on the embedded raw-body subsystem
// and goes through the fast path (rawBodyPending → worker pool). All
// non-raw-body events flow through the BufferedEmitter pipeline unchanged.
//
// # Why composite over a single struct
//
// The two pipelines have fundamentally different load profiles
// (raw body produces hundreds-to-thousands of events per request vs one
// each for usage/request/ops). Embedding via struct fields preserves the
// independence of their channel capacities, drain worker counts, and
// failure-isolation semantics — neither can starve the other. See
// 2026-05-25-raw-body-100pct-capture-design.md §3.1 for the architecture
// rationale.
type CompositeEmitter struct {
	*BufferedEmitter
	rawBody *RawBodyEmitter
}

// Compile-time proof that *CompositeEmitter satisfies the contracts the
// production hot path depends on. RawBodyCapturer is the load-bearing one:
// raw_body_capture.go activates the raw-body fast path (Capture → worker pool
// → S3 upload) via emitter.(RawBodyCapturer). If this assertion ever regresses
// the gateway silently drops back to the legacy inline path — exactly the bug
// where the embedded *BufferedEmitter's void Close() shadowed the Close() error
// required by RawBodyCapturer, so no build ever caught the missing method.
var (
	_ EventEmitter    = (*CompositeEmitter)(nil)
	_ RawBodyCapturer = (*CompositeEmitter)(nil)
)

// NewCompositeEmitter joins two already-constructed subsystems. Both must
// be non-nil; the constructor does not synthesize defaults because the two
// inner pipelines may have different sinks (BufferedEmitter typically wraps
// a kafka usage/request/ops writer, RawBodyEmitter wraps the kafka raw_body
// writer, in production they point at the same KafkaEmitter but separately-
// configured topics).
func NewCompositeEmitter(buf *BufferedEmitter, rawBody *RawBodyEmitter) *CompositeEmitter {
	return &CompositeEmitter{BufferedEmitter: buf, rawBody: rawBody}
}

// Capture satisfies RawBodyCapturer — delegates to the raw body subsystem.
// raw_body_capture.go's public Emit* functions land here at runtime via
// the `emitter.(RawBodyCapturer)` type assertion.
func (c *CompositeEmitter) Capture(p *rawBodyPending) {
	if c == nil || c.rawBody == nil {
		return
	}
	c.rawBody.Capture(p)
}

// EmitRawBody satisfies the legacy RawBodyEventEmitter sub-interface used
// by direct-event callers (KafkaEmitter outbox replay, tests that build an
// event then emit). Forwards to the raw body subsystem's inner sink
// directly, bypassing the worker pool — the event has already been built
// (scrub/sha256/base64 already applied) so re-running it through the
// process pool would double-scrub.
func (c *CompositeEmitter) EmitRawBody(event *model.RawBodyEvent) {
	if c == nil || c.rawBody == nil || event == nil {
		return
	}
	EmitRawBodyEvent(c.rawBody.inner, event)
}

// Close shuts down both subsystems in order: usage/request/ops
// (*BufferedEmitter) first — its drain workers may still be flushing — then
// the raw body subsystem (which runs its own two-pool drain ordering). It
// returns the raw body subsystem's Close error (currently always nil; the
// signature is reserved for future flush-error surfacing).
//
// Close() error is the single shutdown entry point. Declaring it here
// deliberately shadows the void Close() promoted from the embedded
// *BufferedEmitter — and that shadow is the whole fix: it is what lets
// *CompositeEmitter satisfy RawBodyCapturer (which requires Close() error),
// so raw_body_capture.go's emitter.(RawBodyCapturer) succeeds and the raw-body
// fast path (Capture → worker pool → S3 upload) actually runs in production.
//
// Shutdown semantics are unchanged from the prior CloseAll: both subsystems
// are closed, in the same order. The one behavioural difference is a latent
// bug fix — cmd/gateway calls `defer emitter.Close()` on the concrete
// *CompositeEmitter, which previously bound to the promoted void Close() and
// closed ONLY the BufferedEmitter, silently leaking the RawBodyEmitter worker
// pools at shutdown. Now both drain, which is mandatory once the fast path is
// live (in-flight raw-body captures must be flushed before exit).
func (c *CompositeEmitter) Close() error {
	if c == nil {
		return nil
	}
	if c.BufferedEmitter != nil {
		c.BufferedEmitter.Close()
	}
	if c.rawBody != nil {
		return c.rawBody.Close()
	}
	return nil
}

// CloseAll is retained as a compatibility alias for the historical
// full-shutdown entry point. It delegates to Close(); behaviour (both
// subsystems closed, BufferedEmitter before raw body) is identical.
func (c *CompositeEmitter) CloseAll() {
	_ = c.Close()
}

// RawBody returns the inner raw body subsystem so wiring code can register
// drop counters / metrics against it independently. Returns nil if the
// composite was constructed without a raw body sink (test fixtures).
func (c *CompositeEmitter) RawBody() *RawBodyEmitter {
	if c == nil {
		return nil
	}
	return c.rawBody
}
