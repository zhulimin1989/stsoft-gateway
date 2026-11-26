package observe

import (
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// rawBodyCaptureRecorder satisfies both EventEmitter and RawBodyCapturer so
// production fast-path tests can use it as a real composite-style sink.
type rawBodyCaptureRecorder struct {
	captured []*rawBodyPending
}

func (r *rawBodyCaptureRecorder) EmitUsage(_ *model.UsageEvent) {}
func (r *rawBodyCaptureRecorder) EmitOps(_ *model.OpsEvent)     {}
func (r *rawBodyCaptureRecorder) Capture(p *rawBodyPending) {
	r.captured = append(r.captured, p)
}
func (r *rawBodyCaptureRecorder) Close() error { return nil }

// 2026-05-25 schema RFC: RawBodyEvent gains KeyID + Labels so consumer-side
// "by key" / "by business dimension" export & delete queries don't need a
// race-prone JOIN against RequestEvent. Pin propagation rc → pending → event.
func TestRawBodyCapture_PropagatesKeyIDAndLabels(t *testing.T) {
	recorder := &rawBodyCaptureRecorder{}
	rc := &model.RequestContext{
		RequestID:       "req-attr",
		ClientRequestID: "client-attr",
		KeyID:           "key-uuid-9001",
		ScopeAttrs: map[string]string{
			"tenant_id":    "tenant-a",
			"workspace_id": "ws-7",
			"cost_center":  "cc-42",
		},
		RawBody: []byte(`{"hello":"world"}`),
	}

	EmitClientRequestRawBody(recorder, rc, nil)

	if len(recorder.captured) != 1 {
		t.Fatalf("expected one capture, got %d", len(recorder.captured))
	}
	p := recorder.captured[0]
	if p.KeyID != "key-uuid-9001" {
		t.Fatalf("KeyID = %q, want %q", p.KeyID, "key-uuid-9001")
	}
	if got := p.Labels["tenant_id"]; got != "tenant-a" {
		t.Fatalf("Labels[tenant_id] = %q, want tenant-a", got)
	}
	if got := p.Labels["workspace_id"]; got != "ws-7" {
		t.Fatalf("Labels[workspace_id] = %q, want ws-7", got)
	}
	if got := p.Labels["cost_center"]; got != "cc-42" {
		t.Fatalf("Labels[cost_center] = %q, want cc-42", got)
	}
	if len(p.Labels) != 3 {
		t.Fatalf("Labels copied extra keys: %+v", p.Labels)
	}
}

// Pin the worker step too — pending → event hand-off MUST forward both
// fields, otherwise downstream consumers see them empty even though the
// hot path captured them correctly.
func TestRawBodyEmitter_BuildsEventWithKeyIDAndLabels(t *testing.T) {
	rb := NewRawBodyEmitter(RawBodyEmitterConfig{
		IngestCapacity: 4,
		ProcessWorkers: 1,
		UploadCapacity: 4,
		UploadWorkers:  1,
	})
	defer rb.Close() //nolint:errcheck

	pending := &rawBodyPending{
		EventID:          "evt-attr",
		RequestID:        "req-attr",
		ClientRequestID:  "client-attr",
		CaptureKind:      model.RawBodyCaptureUpstreamResponse,
		CapturedAtMicros: time.Now().UnixMicro(),
		Payload:          []byte(`{"ok":true}`),
		MediaKind:        "text",
		InlineThreshold:  currentInlineThreshold(),
		KeyID:            "key-uuid-2002",
		Labels:           map[string]string{"tenant_id": "t-b", "region": "us-east-1"},
	}

	event := rb.buildEventFromPending(pending)
	if event == nil {
		t.Fatal("expected non-nil event from buildEventFromPending")
	}
	if event.KeyID != "key-uuid-2002" {
		t.Fatalf("event.KeyID = %q, want key-uuid-2002", event.KeyID)
	}
	if event.Labels["tenant_id"] != "t-b" {
		t.Fatalf("event.Labels[tenant_id] = %q, want t-b", event.Labels["tenant_id"])
	}
	if event.Labels["region"] != "us-east-1" {
		t.Fatalf("event.Labels[region] = %q, want us-east-1", event.Labels["region"])
	}
}

// Nil ScopeAttrs / empty KeyID stay empty on the event — verify no panic
// and no zero-key noise inserted by the cloneScopeLabels helper.
func TestRawBodyCapture_EmptyScopeAttrsProducesNoLabels(t *testing.T) {
	recorder := &rawBodyCaptureRecorder{}
	rc := &model.RequestContext{
		RequestID: "req-bare",
		// KeyID intentionally empty
		// ScopeAttrs intentionally nil
		RawBody: []byte("x"),
	}

	EmitClientRequestRawBody(recorder, rc, nil)

	if len(recorder.captured) != 1 {
		t.Fatalf("expected one capture, got %d", len(recorder.captured))
	}
	p := recorder.captured[0]
	if p.KeyID != "" {
		t.Fatalf("expected empty KeyID, got %q", p.KeyID)
	}
	if len(p.Labels) != 0 {
		t.Fatalf("expected no Labels with nil ScopeAttrs, got %+v", p.Labels)
	}
}
