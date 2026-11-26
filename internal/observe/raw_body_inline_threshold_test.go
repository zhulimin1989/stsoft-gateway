package observe

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// PR-3 (2026-05-25): inline cutoff is configurable. Default is 4 KiB so
// 100% capture doesn't bloat Kafka with multi-KiB payloads. Verify the
// default, the setter, the no-op-on-zero guard, and the per-pending
// snapshot semantics (pending captures the threshold at Capture time so
// a mid-flight reconfigure doesn't shift its storage class).
func TestRawBodyInlineThreshold_DefaultIsFourKiB(t *testing.T) {
	saved := currentInlineThreshold()
	defer SetRawBodyInlineThreshold(saved)

	// Reset to package default for the assertion (other tests may have
	// installed a different value via SetRawBodyInlineThreshold).
	SetRawBodyInlineThreshold(DefaultRawBodyInlineBytes)
	if got := currentInlineThreshold(); got != DefaultRawBodyInlineBytes {
		t.Fatalf("currentInlineThreshold() = %d, want DefaultRawBodyInlineBytes = %d", got, DefaultRawBodyInlineBytes)
	}
	if DefaultRawBodyInlineBytes != 4*1024 {
		t.Fatalf("DefaultRawBodyInlineBytes drift = %d, want 4096 (4 KiB)", DefaultRawBodyInlineBytes)
	}
}

func TestRawBodyInlineThreshold_SetterUpdatesValue(t *testing.T) {
	saved := currentInlineThreshold()
	defer SetRawBodyInlineThreshold(saved)

	SetRawBodyInlineThreshold(8192)
	if got := currentInlineThreshold(); got != 8192 {
		t.Fatalf("after SetRawBodyInlineThreshold(8192), got = %d", got)
	}
	SetRawBodyInlineThreshold(64)
	if got := currentInlineThreshold(); got != 64 {
		t.Fatalf("after SetRawBodyInlineThreshold(64), got = %d", got)
	}
}

func TestRawBodyInlineThreshold_ZeroAndNegativeAreNoop(t *testing.T) {
	saved := currentInlineThreshold()
	defer SetRawBodyInlineThreshold(saved)

	SetRawBodyInlineThreshold(2048)
	SetRawBodyInlineThreshold(0)
	if got := currentInlineThreshold(); got != 2048 {
		t.Fatalf("SetRawBodyInlineThreshold(0) overwrote value: got = %d, want 2048", got)
	}
	SetRawBodyInlineThreshold(-1)
	if got := currentInlineThreshold(); got != 2048 {
		t.Fatalf("SetRawBodyInlineThreshold(-1) overwrote value: got = %d, want 2048", got)
	}
}

// Pin the per-request snapshot:newPending captures the threshold at
// Capture time. A reconfigure between newPending and the worker's
// processing of that pending MUST NOT shift the in-flight event's
// storage class — otherwise hot reload becomes a hidden source of
// "why is this event suddenly external when it should be inline".
func TestRawBodyInlineThreshold_PendingSnapshotsAtCaptureTime(t *testing.T) {
	saved := currentInlineThreshold()
	defer SetRawBodyInlineThreshold(saved)

	SetRawBodyInlineThreshold(1024)
	rc := &model.RequestContext{RequestID: "req-threshold", RawBody: []byte("small")}
	recorder := &rawBodyCaptureRecorder{}
	EmitClientRequestRawBody(recorder, rc, nil)
	if len(recorder.captured) != 1 {
		t.Fatalf("expected one capture, got %d", len(recorder.captured))
	}
	p := recorder.captured[0]
	if p.InlineThreshold != 1024 {
		t.Fatalf("pending captured threshold = %d, want 1024", p.InlineThreshold)
	}

	// Reconfigure mid-flight — pending must not change.
	SetRawBodyInlineThreshold(64)
	if p.InlineThreshold != 1024 {
		t.Fatalf("pending threshold drifted after reconfigure: got %d, want 1024", p.InlineThreshold)
	}
}
