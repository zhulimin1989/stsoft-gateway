package streaming

import "context"

// StreamSink is the abstract drain for a streaming session's frames and
// terminal state. The hot generation loop calls AppendFrame on every
// chunk and Finalize exactly once on termination — both must be safe
// to call even when persistence is off (NoOpSink returns nil).
//
// Implementations:
//   - NoOpSink (this file)            — used when PersistenceLevel == off
//   - MemorySink (PR-2)               — in-process ring buffer; tests / dev
//   - RedisSink (PR-4)                — Lua INCR+XADD+HINCRBY+EXPIRE
//
// Contract:
//   - AppendFrame is called per upstream chunk by the generation
//     goroutine, exclusively (no concurrent AppendFrame on the same
//     sink). PR-4's Lua script enforces sequence integrity even if a
//     future change races this.
//   - Finalize is called exactly once. The CAS guard lives in the
//     generation goroutine — sinks don't need to dedupe. R13: use
//     atomic.Bool CAS + panic-recover, NOT sync.Once (Once can't retry
//     after a panic, and finalizer panic is recoverable, not fatal).
//   - Returning an error from AppendFrame/Finalize signals the caller
//     to surface a sink_failed GenerationEndReason. PR-3 doesn't
//     exercise this — NoOpSink can never fail.
type StreamSink interface {
	// AppendFrame records one frame. seq is allocated by the sink (Lua
	// INCR for Redis; counter for Memory; ignored for NoOp) — the
	// caller MUST use the returned FrameEntry.Seq to emit `id: <seq>`
	// SSE prelude so client Last-Event-ID resume works.
	AppendFrame(ctx context.Context, kind FrameKind, body []byte) (FrameEntry, error)

	// Finalize publishes the terminal state. Must be safe to call after
	// the upstream has been closed. The reason fields are advisory; the
	// session_state in meta is the authoritative end-of-life marker.
	Finalize(ctx context.Context, terminal TerminalState, genEnd GenerationEndReason) error
}

// NoOpSink is the default zero-config sink. Returns empty FrameEntry +
// nil error from AppendFrame; nil from Finalize. Useful for:
//
//  1. Legacy `off` persistence requests where no Redis state is needed.
//  2. Tests that don't care about sink semantics but need a non-nil sink.
//  3. Default value when TransportOptions.Sink isn't wired (PR-1
//     guarantees the Stream() call site can dereference without nil
//     checks).
//
// The zero value is usable: var s NoOpSink; s.AppendFrame(...).
type NoOpSink struct{}

// AppendFrame returns a zero FrameEntry — Seq=0, empty body. Callers
// using NoOpSink must NOT rely on Seq being unique or sequential; the
// off path doesn't emit `id:` preludes either.
func (NoOpSink) AppendFrame(_ context.Context, _ FrameKind, _ []byte) (FrameEntry, error) {
	return FrameEntry{}, nil
}

// Finalize is a no-op. Generation goroutine finalize CAS still runs
// (UsageEvent, quota settle, lease release) — only the sink-specific
// persist step is skipped.
func (NoOpSink) Finalize(_ context.Context, _ TerminalState, _ GenerationEndReason) error {
	return nil
}
