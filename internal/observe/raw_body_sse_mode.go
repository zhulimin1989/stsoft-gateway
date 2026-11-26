package observe

import "sync/atomic"

// Raw body SSE Hybrid mode (PR-2, 2026-05-25).
//
// In hybrid mode the gateway accumulates SSE frames into an in-rc
// buffer (model.SSECapture) and emits exactly ONE aggregate
// RawBodyEvent per side (upstream / client) at stream end. Failure
// streams (status >= 400 / disconnect / abnormal end_reason) ALSO
// emit N frame_ref events that reference (byte_offset, byte_length)
// into the aggregate object — preserves per-frame reconstruction on
// the failure path that needs it most.
//
// In per_frame (legacy) mode the gateway emits one RawBodyEvent per
// SSE frame on each side, the pre-PR-2 behaviour. Kept as an escape
// hatch for debug investigations and as a rollback target.
const (
	SSEModeHybrid   = "hybrid"
	SSEModePerFrame = "per_frame"
)

// DefaultSSEMode is what the package uses if nothing else has called
// SetSSEMode. hybrid is the production default — the legacy per_frame
// behaviour multiplied event volume by ~500× per SSE stream and was
// the primary blocker for 100% raw body capture.
const DefaultSSEMode = SSEModeHybrid

// DefaultSSEMaxBytesPerSide is the per-side memory cap for the SSE
// buffer (10 MiB). Total rc memory pressure under hybrid is bounded
// to 2 × this (upstream side + client side). At 100 concurrent SSE
// streams this gives 2 GiB worst case — fine on any production node.
const DefaultSSEMaxBytesPerSide = 10 * 1024 * 1024

var (
	sseMode      atomic.Value // string
	sseMaxBytes  atomic.Int64
	sseModeOnce  atomic.Bool // guards lazy init in defaultSSEMode/Bytes
)

func init() {
	sseMode.Store(DefaultSSEMode)
	sseMaxBytes.Store(int64(DefaultSSEMaxBytesPerSide))
}

// SetSSEMode installs the SSE Hybrid mode (per-process). Called from
// cmd/gateway/wire_observe at startup based on yaml
// events.raw_body_sse_mode / env GATEWAY_RAW_BODY_SSE_MODE.
// Unknown values silently fall back to hybrid — never panic at
// startup over a config typo; warn at the wire site instead.
func SetSSEMode(mode string) {
	switch mode {
	case SSEModeHybrid, SSEModePerFrame:
		sseMode.Store(mode)
	default:
		sseMode.Store(SSEModeHybrid)
	}
}

// currentSSEMode returns the live mode. Cheap atomic load.
func currentSSEMode() string {
	if v, ok := sseMode.Load().(string); ok {
		return v
	}
	return DefaultSSEMode
}

// SetSSEMaxBytesPerSide configures the per-side accumulator cap.
// 0 = no change (keeps default). Negative = no change.
func SetSSEMaxBytesPerSide(maxBytes int) {
	if maxBytes > 0 {
		sseMaxBytes.Store(int64(maxBytes))
	}
}

// currentSSEMaxBytesPerSide returns the live cap.
func currentSSEMaxBytesPerSide() int {
	v := sseMaxBytes.Load()
	if v <= 0 {
		return DefaultSSEMaxBytesPerSide
	}
	return int(v)
}

// IsSSEHybridEnabled is the public test used by sse_transport.go to
// decide whether to initialise rc.SSECapture at stream start.
func IsSSEHybridEnabled() bool {
	return currentSSEMode() == SSEModeHybrid
}
