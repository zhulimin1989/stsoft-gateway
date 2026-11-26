package model

import (
	"bytes"
	"sync"
)

// SSECapture is the per-request SSE Hybrid accumulation buffer (PR-2,
// 2026-05-25). When present on a RequestContext, every Emit*SSEFrame*
// call APPENDS to the relevant side (Upstream / Client) instead of
// emitting a per-frame RawBodyEvent. At stream end, one aggregate
// event is emitted carrying all frame payloads concatenated; if the
// stream ended in a failure state, N frame_ref events follow with
// (offset, length) into the aggregate for per-frame timing reconstruction.
//
// # Why two sides
//
// Upstream and client SSE frames diverge in real deployments:
//   - keepalive frames injected by gateway only land on client side
//   - usage-injection final chunks added by gateway only on client side
//   - disclosure filter strips upstream-only metadata
//
// So Upstream captures what the gateway RECEIVED, Client captures what
// the gateway SENT. Two aggregate events per stream (one per
// capture_kind) preserves both views without conflating.
//
// # Memory bound
//
// Total bytes captured (Upstream.buf + Client.buf) is capped at
// maxBytes (default 10 MiB). Beyond the cap, Append marks Truncated
// and silently drops bytes. The frame metadata array still records
// the frame's logical size for offset accounting, but the payload
// slice in the aggregate event is the truncated prefix. Consumer sees
// Truncated=true on the aggregate event.
//
// Without this cap a 200K-token reasoning stream would balloon rc
// memory by ~1 MiB; 100 concurrent such streams = 100 MiB rc retention.
// 10 MiB per stream × 100 = 1 GiB worst case, still bounded.
type SSECapture struct {
	Upstream SSESideBuffer
	Client   SSESideBuffer
	// MaxBytes is the per-side cap. Both Upstream and Client get up
	// to MaxBytes each. Zero defaults to 10 MiB in NewSSECapture.
	MaxBytes int

	mu sync.Mutex
}

// SSESideBuffer holds one side (upstream / client) of an SSE stream:
// the concatenated frame payload + per-frame metadata for reconstruct.
type SSESideBuffer struct {
	Buf       bytes.Buffer
	Frames    []SSEFrameMeta
	Truncated bool
}

// SSEFrameMeta records where in Buf each frame's payload starts and how
// many bytes it occupies, plus the frame_seq / is_final / captured_ns
// fields the consumer needs to reconstruct per-frame timing on the
// failure path.
type SSEFrameMeta struct {
	Seq        int64
	OffsetByte int64
	SizeBytes  int64
	CapturedNs int64
	IsFinal    bool
	// StreamEndReason is only set on the final / terminal frame;
	// empty otherwise.
	StreamEndReason string
}

// NewSSECapture constructs a capture with the given per-side byte cap.
// 0 → default 10 MiB.
func NewSSECapture(maxBytes int) *SSECapture {
	if maxBytes <= 0 {
		maxBytes = 10 * 1024 * 1024
	}
	return &SSECapture{MaxBytes: maxBytes}
}

// AppendUpstream / AppendClient record a frame's payload on the
// respective side. Both are safe to call concurrently — the mutex
// is at the SSECapture level (rare contention since upstream-read and
// client-write fan out to separate code paths but may race on
// keepalive injection / final-chunk emit on the client side).
//
// Returns the offset the frame was placed at; SizeBytes is implicit
// from len(payload). When the side is already Truncated, the bytes
// are dropped but metadata is still recorded with the LOGICAL size
// so consumers know how much was meant to be there.
func (c *SSECapture) AppendUpstream(seq int64, payload []byte, capturedNs int64, isFinal bool, streamEndReason string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	appendSide(&c.Upstream, c.MaxBytes, seq, payload, capturedNs, isFinal, streamEndReason)
}

func (c *SSECapture) AppendClient(seq int64, payload []byte, capturedNs int64, isFinal bool, streamEndReason string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	appendSide(&c.Client, c.MaxBytes, seq, payload, capturedNs, isFinal, streamEndReason)
}

func appendSide(side *SSESideBuffer, maxBytes int, seq int64, payload []byte, capturedNs int64, isFinal bool, streamEndReason string) {
	logicalSize := int64(len(payload))
	startOffset := int64(side.Buf.Len())

	if side.Truncated {
		// already over cap — keep metadata, drop bytes
		side.Frames = append(side.Frames, SSEFrameMeta{
			Seq:             seq,
			OffsetByte:      startOffset,
			SizeBytes:       logicalSize,
			CapturedNs:      capturedNs,
			IsFinal:         isFinal,
			StreamEndReason: streamEndReason,
		})
		return
	}

	available := maxBytes - side.Buf.Len()
	if available <= 0 {
		side.Truncated = true
		side.Frames = append(side.Frames, SSEFrameMeta{
			Seq:             seq,
			OffsetByte:      startOffset,
			SizeBytes:       logicalSize,
			CapturedNs:      capturedNs,
			IsFinal:         isFinal,
			StreamEndReason: streamEndReason,
		})
		return
	}

	writeLen := len(payload)
	if int64(writeLen) > int64(available) {
		writeLen = available
		side.Truncated = true
	}
	if writeLen > 0 {
		side.Buf.Write(payload[:writeLen])
	}
	side.Frames = append(side.Frames, SSEFrameMeta{
		Seq:             seq,
		OffsetByte:      startOffset,
		SizeBytes:       logicalSize, // record LOGICAL size even on truncate
		CapturedNs:      capturedNs,
		IsFinal:         isFinal,
		StreamEndReason: streamEndReason,
	})
}

// SnapshotUpstream / SnapshotClient return a defensive copy of the
// accumulated bytes + frame metadata for emit. The original capture is
// drained — subsequent Append calls go into an empty buffer (so a
// second EmitTerminal accidentally invoked won't double-emit the same
// frames).
func (c *SSECapture) SnapshotUpstream() ([]byte, []SSEFrameMeta, bool) {
	if c == nil {
		return nil, nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return drainSide(&c.Upstream)
}

func (c *SSECapture) SnapshotClient() ([]byte, []SSEFrameMeta, bool) {
	if c == nil {
		return nil, nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return drainSide(&c.Client)
}

func drainSide(side *SSESideBuffer) ([]byte, []SSEFrameMeta, bool) {
	payload := append([]byte(nil), side.Buf.Bytes()...)
	frames := append([]SSEFrameMeta(nil), side.Frames...)
	truncated := side.Truncated
	side.Buf.Reset()
	side.Frames = nil
	side.Truncated = false
	return payload, frames, truncated
}
