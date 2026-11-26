package streaming

import (
	"context"
	"sync"
	"time"
)

// memorySinkDefaultCap is the fixed ring-buffer capacity. design v3
// PR-2 says "~10000" — that's roughly:
//   - chat completion: ~500-2000 chunks per response
//   - reasoning (o1/o1-pro): ~3000-8000 chunks per response
//   - Anthropic streams: similar to chat
// 10000 covers the long-tail with margin. When exceeded, oldest
// frames are dropped (FIFO) — this is in-process diagnostic state,
// NOT durable storage, and PR-3 doesn't surface it to clients.
const memorySinkDefaultCap = 10000

// MemorySink is an in-process ring buffer sink. PR-2 wires it as a
// SIDE-CHANNEL: every client-facing frame ALSO lands here so tests
// (and dev-mode diagnostics) can introspect the stream without going
// near Redis. PR-3 keeps it as a fallback for the off path; PR-4
// replaces it with RedisSink on full / result_only paths.
//
// What MemorySink is NOT (P1-7 — explicit in v3):
//   - NOT suitable for production resume. Process restart = state lost.
//   - NOT cross-instance. ALB-routed reconnects don't find it.
//   - NOT a Kafka emitter. Frames are stream-process state, not facts.
//
// Concurrency: AppendFrame is safe to call from one writer (generation
// goroutine in PR-3); Snapshot is safe for any reader. Multiple
// concurrent writers are NOT supported — the sse_transport hot path
// only has one goroutine doing AppendFrame per request.
type MemorySink struct {
	mu       sync.RWMutex
	cap      int
	buf      []FrameEntry // ring; len == cap once full
	head     int          // index of next write slot
	full     bool         // wrapped at least once
	seq      int64        // monotonic frame number, never decreases
	finalize onceCAS
	terminal *TerminalState
	genEnd   GenerationEndReason
}

// NewMemorySink creates a MemorySink with the given capacity. cap <= 0
// uses memorySinkDefaultCap.
func NewMemorySink(cap int) *MemorySink {
	if cap <= 0 {
		cap = memorySinkDefaultCap
	}
	return &MemorySink{
		cap: cap,
		buf: make([]FrameEntry, 0, cap),
	}
}

// AppendFrame records one frame. Returns the FrameEntry with allocated
// Seq (1-based, monotonic). On capacity overflow the oldest frame is
// dropped (FIFO) — MemorySink is not a durable store.
//
// Hot-path contract: this MUST NOT block on anything (no Redis, no
// I/O). Holds the write lock for the duration of one slice write.
func (s *MemorySink) AppendFrame(_ context.Context, kind FrameKind, body []byte) (FrameEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	// Defensive copy: caller may reuse the body buffer (e.g. bufio's
	// internal slice). Without copy, snapshot would race with the
	// next chunk write.
	bodyCopy := make([]byte, len(body))
	copy(bodyCopy, body)
	entry := FrameEntry{
		Seq:       s.seq,
		Kind:      kind,
		Body:      bodyCopy,
		CreatedAt: time.Now(),
	}
	if len(s.buf) < s.cap {
		s.buf = append(s.buf, entry)
		s.head = len(s.buf) % s.cap
		return entry, nil
	}
	// Ring overflow — overwrite at head.
	s.buf[s.head] = entry
	s.head = (s.head + 1) % s.cap
	s.full = true
	return entry, nil
}

// Finalize captures the terminal state and locks the latch. Idempotent
// via onceCAS — a second Finalize call is a no-op (it returns nil).
// Panics inside the closure roll back the latch so a retry can run.
func (s *MemorySink) Finalize(_ context.Context, terminal TerminalState, genEnd GenerationEndReason) error {
	s.finalize.Do(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		t := terminal
		s.terminal = &t
		s.genEnd = genEnd
	})
	return nil
}

// Snapshot returns the frames in seq order (oldest first) and the
// terminal state. Safe to call concurrently with AppendFrame.
//
// When the ring has wrapped, only the most-recent cap frames are
// returned; earlier frames are gone. The returned slice is owned by
// the caller; modifying it doesn't affect the sink.
func (s *MemorySink) Snapshot() (frames []FrameEntry, terminal *TerminalState, genEnd GenerationEndReason) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.full {
		out := make([]FrameEntry, len(s.buf))
		copy(out, s.buf)
		return out, copyTerminal(s.terminal), s.genEnd
	}
	// Wrapped: oldest is at s.head, newest is at s.head-1 (mod cap).
	out := make([]FrameEntry, s.cap)
	copy(out, s.buf[s.head:])
	copy(out[s.cap-s.head:], s.buf[:s.head])
	return out, copyTerminal(s.terminal), s.genEnd
}

// FrameCount returns the number of frames currently in the buffer.
// Cheaper than Snapshot when you only need the count.
func (s *MemorySink) FrameCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.full {
		return s.cap
	}
	return len(s.buf)
}

// SeqHigh returns the highest Seq ever assigned (>= FrameCount once
// the ring has wrapped). Diagnostic: lets tests verify "frames N
// through cap were dropped" by comparing SeqHigh - FrameCount.
func (s *MemorySink) SeqHigh() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.seq
}

// Finalized reports whether Finalize has run successfully. Diagnostic.
func (s *MemorySink) Finalized() bool {
	return s.finalize.Done()
}

func copyTerminal(t *TerminalState) *TerminalState {
	if t == nil {
		return nil
	}
	out := *t
	if t.UsageJSON != nil {
		out.UsageJSON = make([]byte, len(t.UsageJSON))
		copy(out.UsageJSON, t.UsageJSON)
	}
	return &out
}
