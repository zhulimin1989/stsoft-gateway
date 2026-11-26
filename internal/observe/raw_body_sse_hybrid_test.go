package observe

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// sseHybridRecorder mirrors rawBodyUnitEmitter but is kept local to PR-2
// so a hand of legacy tests don't see the SSE Hybrid plumbing through their
// captures.
type sseHybridRecorder struct {
	raw []*model.RawBodyEvent
}

func (e *sseHybridRecorder) EmitUsage(_ *model.UsageEvent) {}
func (e *sseHybridRecorder) EmitOps(_ *model.OpsEvent)     {}
func (e *sseHybridRecorder) EmitRawBody(event *model.RawBodyEvent) {
	e.raw = append(e.raw, event)
}

// PR-2: SSECapture.AppendUpstream appends payload bytes + frame metadata,
// preserving start offset relative to the side buffer; Snapshot drains
// (subsequent reads of the side return empty) and returns a defensive copy.
func TestSSECapture_AppendUpstream_SnapshotDrainsAndPreservesOffsets(t *testing.T) {
	cap := model.NewSSECapture(0) // 10 MiB default

	cap.AppendUpstream(1, []byte("hello "), 100_000_000, false, "")
	cap.AppendUpstream(2, []byte("world"), 200_000_000, true, "normal")

	payload, frames, truncated := cap.SnapshotUpstream()
	if truncated {
		t.Fatalf("two short frames must not exceed cap")
	}
	if string(payload) != "hello world" {
		t.Fatalf("payload = %q, want %q", string(payload), "hello world")
	}
	if len(frames) != 2 {
		t.Fatalf("frame count = %d, want 2", len(frames))
	}
	if frames[0].OffsetByte != 0 || frames[0].SizeBytes != 6 {
		t.Fatalf("frame 0 offset/size = %d/%d, want 0/6", frames[0].OffsetByte, frames[0].SizeBytes)
	}
	if frames[1].OffsetByte != 6 || frames[1].SizeBytes != 5 {
		t.Fatalf("frame 1 offset/size = %d/%d, want 6/5", frames[1].OffsetByte, frames[1].SizeBytes)
	}
	if !frames[1].IsFinal || frames[1].StreamEndReason != "normal" {
		t.Fatalf("final frame metadata lost: %+v", frames[1])
	}

	// Snapshot drains — second call returns empty.
	p2, f2, _ := cap.SnapshotUpstream()
	if len(p2) != 0 || len(f2) != 0 {
		t.Fatalf("second SnapshotUpstream must drain, got payload=%q frames=%d", p2, len(f2))
	}
}

// PR-2: per-side cap. Appending past MaxBytes marks Truncated=true and stops
// writing bytes but still records frame metadata with the LOGICAL frame size
// (so consumers know how much was meant to be there).
func TestSSECapture_PerSideCap_TruncatesBytesKeepsLogicalSize(t *testing.T) {
	cap := model.NewSSECapture(8) // tiny cap to force truncation

	cap.AppendUpstream(1, []byte("12345"), 1, false, "")  // 5 bytes, fits
	cap.AppendUpstream(2, []byte("67890"), 2, false, "")  // 5 bytes, only 3 fit (8-5)
	cap.AppendUpstream(3, []byte("AAAAA"), 3, true, "x")  // entirely dropped

	payload, frames, truncated := cap.SnapshotUpstream()
	if !truncated {
		t.Fatalf("expected Truncated=true after exceeding 8B cap")
	}
	if string(payload) != "12345678" {
		t.Fatalf("payload should be the 8-byte prefix, got %q", string(payload))
	}
	if len(frames) != 3 {
		t.Fatalf("metadata frame count must stay 3 even when bytes drop, got %d", len(frames))
	}
	// All three frames record their LOGICAL size (5 bytes), not the truncated
	// physical bytes that landed in the buffer.
	for i, fm := range frames {
		if fm.SizeBytes != 5 {
			t.Fatalf("frame %d SizeBytes = %d, want 5 (logical size)", i, fm.SizeBytes)
		}
	}
}

// PR-2: client and upstream sides are independent. Appending to one must not
// alter the other; both can be drained separately.
func TestSSECapture_UpstreamAndClientAreIndependent(t *testing.T) {
	cap := model.NewSSECapture(0)
	cap.AppendUpstream(1, []byte("U1"), 1, false, "")
	cap.AppendClient(1, []byte("C1"), 1, false, "")
	cap.AppendUpstream(2, []byte("U2"), 2, true, "ok")

	up, ufr, _ := cap.SnapshotUpstream()
	if string(up) != "U1U2" || len(ufr) != 2 {
		t.Fatalf("upstream side mixed up: %q frames=%d", up, len(ufr))
	}
	cp, cfr, _ := cap.SnapshotClient()
	if string(cp) != "C1" || len(cfr) != 1 {
		t.Fatalf("client side mixed up: %q frames=%d", cp, len(cfr))
	}
}

// PR-2: SetSSEMode hybrid + IsSSEHybridEnabled is the public on/off used by
// sse_transport to decide whether to initialise rc.SSECapture.
func TestSetSSEMode_HybridEnabled(t *testing.T) {
	prev := currentSSEMode()
	t.Cleanup(func() { SetSSEMode(prev) })

	SetSSEMode(SSEModeHybrid)
	if !IsSSEHybridEnabled() {
		t.Fatalf("hybrid must be enabled after SetSSEMode(hybrid)")
	}

	SetSSEMode(SSEModePerFrame)
	if IsSSEHybridEnabled() {
		t.Fatalf("hybrid must be disabled after SetSSEMode(per_frame)")
	}

	// Unknown values fall back to hybrid — never panic at startup over a typo.
	SetSSEMode("garbage")
	if !IsSSEHybridEnabled() {
		t.Fatalf("unknown mode should fall back to hybrid (current=%q)", currentSSEMode())
	}
}

// PR-2: isSSEFailure determines whether the failure-mode N×frame_ref tail
// gets emitted. All abnormal stream-end conditions must trip it.
func TestIsSSEFailure_AllAbnormalConditions(t *testing.T) {
	type tc struct {
		name       string
		statusCode int
		rc         *model.RequestContext
		reason     string
		want       bool
	}
	tests := []tc{
		{"5xx_upstream", 503, &model.RequestContext{}, "normal_end", true},
		{"4xx_400", 400, &model.RequestContext{}, "normal_end", true},
		{"empty_reason_unknown", 200, &model.RequestContext{}, "", true},
		{"abnormal_stream_end_reason", 200, &model.RequestContext{StreamEndReason: "upstream_5xx"}, "upstream_5xx", true},
		// DisconnectStage is set by applyStreamedTokenFallback on EVERY
		// stream (success too) for token-estimation analytics; it must
		// NOT trip isSSEFailure on its own.
		{"healthy_stream_with_disconnect_stage", 200, &model.RequestContext{StreamEndReason: model.StreamEndNormal, DisconnectStage: "stream_mid"}, model.StreamEndNormal, false},
		{"healthy_stream", 200, &model.RequestContext{StreamEndReason: model.StreamEndNormal}, model.StreamEndNormal, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := isSSEFailure(tc.rc, tc.statusCode, tc.reason)
			if got != tc.want {
				t.Fatalf("isSSEFailure(status=%d reason=%q) = %v, want %v", tc.statusCode, tc.reason, got, tc.want)
			}
		})
	}
}

// PR-2 happy path: hybrid mode with healthy stream end emits EXACTLY ONE
// aggregate event per side (vs N per-frame events under legacy mode). The
// 500× volume reduction is the whole point of PR-2.
func TestEmitSSEHybridUpstream_NormalStreamEmitsOnlyAggregate(t *testing.T) {
	recorder := &sseHybridRecorder{}
	rc := &model.RequestContext{
		RequestID:       "req-hybrid-normal",
		StreamEndReason: model.StreamEndNormal,
		SSECapture:      model.NewSSECapture(0),
	}
	// Simulate 5 SSE frames captured during the stream.
	for i := int64(1); i <= 5; i++ {
		rc.SSECapture.AppendUpstream(i, []byte("data:chunk\n\n"), i*1_000_000, i == 5, "")
	}

	headers := http.Header{}
	headers.Set("Content-Type", "text/event-stream")
	emitSSEHybridUpstream(recorder, rc, 200, headers, model.StreamEndNormal)

	if len(recorder.raw) != 1 {
		t.Fatalf("normal stream must emit exactly 1 aggregate event, got %d", len(recorder.raw))
	}
	ev := recorder.raw[0]
	if ev.CaptureKind != model.RawBodyCaptureUpstreamResponse {
		t.Fatalf("aggregate capture_kind = %q, want upstream_response", ev.CaptureKind)
	}
	if ev.FrameCount != 5 {
		t.Fatalf("aggregate FrameCount = %d, want 5", ev.FrameCount)
	}
	if ev.PayloadStorage != model.RawBodyStorageInline {
		t.Fatalf("small aggregate should go inline, got %q", ev.PayloadStorage)
	}
	if !ev.IsFinal {
		t.Fatalf("aggregate must carry IsFinal=true")
	}
	// rc.RawBodyRefs should hold one ref for the aggregate.
	if len(rc.RawBodyRefs) != 1 || rc.RawBodyRefs[0].EventID != ev.EventID {
		t.Fatalf("expected single aggregate ref, got %+v", rc.RawBodyRefs)
	}
}

// PR-2 failure path: when the stream ended abnormally we ALSO emit one
// frame_ref event per frame (metadata-only, no payload bytes), so failure
// forensics can reconstruct per-frame timing without paying the per-frame
// volume cost in healthy streams.
func TestEmitSSEHybridUpstream_FailureStreamEmitsAggregatePlusFrameRefs(t *testing.T) {
	recorder := &sseHybridRecorder{}
	rc := &model.RequestContext{
		RequestID:       "req-hybrid-failure",
		StreamEndReason: "upstream_disconnect",
		SSECapture:      model.NewSSECapture(0),
	}
	const frameCount = 3
	for i := int64(1); i <= frameCount; i++ {
		rc.SSECapture.AppendUpstream(i, []byte("chunk"), i*1_000_000, i == frameCount, "upstream_disconnect")
	}

	emitSSEHybridUpstream(recorder, rc, 502, http.Header{}, "upstream_disconnect")

	// Expect 1 aggregate + 3 frame_refs = 4 events.
	if len(recorder.raw) != 1+frameCount {
		t.Fatalf("failure stream must emit 1 aggregate + %d frame_refs, got %d events", frameCount, len(recorder.raw))
	}
	agg := recorder.raw[0]
	if agg.FrameCount != frameCount {
		t.Fatalf("aggregate FrameCount = %d, want %d", agg.FrameCount, frameCount)
	}
	if agg.PayloadStorage == model.RawBodyStorageExternalRef {
		t.Fatalf("aggregate must carry payload, not external_ref")
	}

	for i, ref := range recorder.raw[1:] {
		if ref.PayloadStorage != model.RawBodyStorageExternalRef {
			t.Fatalf("frame_ref[%d] storage = %q, want external_ref", i, ref.PayloadStorage)
		}
		if ref.AggregateEventID != agg.EventID {
			t.Fatalf("frame_ref[%d] AggregateEventID = %q, want %q", i, ref.AggregateEventID, agg.EventID)
		}
		if ref.PayloadInline != "" {
			t.Fatalf("frame_ref[%d] must not carry payload_inline (got %d bytes)", i, len(ref.PayloadInline))
		}
		if ref.PayloadByteLength != int64(len("chunk")) {
			t.Fatalf("frame_ref[%d] PayloadByteLength = %d, want %d", i, ref.PayloadByteLength, len("chunk"))
		}
		expectOffset := int64(i) * int64(len("chunk"))
		if ref.PayloadByteOffset != expectOffset {
			t.Fatalf("frame_ref[%d] PayloadByteOffset = %d, want %d", i, ref.PayloadByteOffset, expectOffset)
		}
		if ref.FrameSeq != int64(i+1) {
			t.Fatalf("frame_ref[%d] FrameSeq = %d, want %d", i, ref.FrameSeq, i+1)
		}
	}
}

// PR-2: SSECapture buffer truncation propagates to the aggregate event's
// Truncated flag so consumers see a payload-prefix marker.
func TestEmitSSEHybridUpstream_TruncatedFlagPropagatesToAggregate(t *testing.T) {
	recorder := &sseHybridRecorder{}
	rc := &model.RequestContext{
		RequestID:       "req-hybrid-trunc",
		StreamEndReason: model.StreamEndNormal,
		SSECapture:      model.NewSSECapture(8),
	}
	// Two 5-byte frames against an 8-byte cap → second frame truncates.
	rc.SSECapture.AppendUpstream(1, []byte("12345"), 1, false, "")
	rc.SSECapture.AppendUpstream(2, []byte("67890"), 2, true, "")

	emitSSEHybridUpstream(recorder, rc, 200, http.Header{}, model.StreamEndNormal)

	if len(recorder.raw) != 1 {
		t.Fatalf("normal stream must still emit only 1 aggregate, got %d", len(recorder.raw))
	}
	ev := recorder.raw[0]
	if !ev.Truncated {
		t.Fatalf("aggregate must carry Truncated=true when SSECapture hit the cap")
	}
}

// PR-2: an SSE that ended before producing any frame still emits a
// payload-less terminal event so disconnect-class events appear on the wire.
func TestEmitSSEHybridUpstream_NoFramesProducesEmptyTerminal(t *testing.T) {
	recorder := &sseHybridRecorder{}
	rc := &model.RequestContext{
		RequestID:  "req-hybrid-empty",
		SSECapture: model.NewSSECapture(0),
	}
	emitSSEHybridUpstream(recorder, rc, 504, http.Header{}, "upstream_timeout")

	if len(recorder.raw) != 1 {
		t.Fatalf("empty SSE must still emit 1 terminal event, got %d", len(recorder.raw))
	}
	ev := recorder.raw[0]
	if ev.FrameCount != 0 {
		t.Fatalf("empty terminal FrameCount = %d, want 0", ev.FrameCount)
	}
	if !ev.IsFinal {
		t.Fatalf("empty terminal must carry IsFinal=true")
	}
	if ev.StatusCode != 504 {
		t.Fatalf("status code must propagate: got %d", ev.StatusCode)
	}
}

// PR-2: client-side terminal works the same. Pin separately because
// EmitClientResponseSSETerminalRawBody routes through a different helper
// (emitSSEHybridClient) with no upstream headers.
func TestEmitSSEHybridClient_NormalStreamEmitsOnlyAggregate(t *testing.T) {
	recorder := &sseHybridRecorder{}
	rc := &model.RequestContext{
		RequestID:       "req-hybrid-client",
		StreamEndReason: model.StreamEndNormal,
		SSECapture:      model.NewSSECapture(0),
	}
	rc.SSECapture.AppendClient(1, []byte("client-chunk-1"), 1, false, "")
	rc.SSECapture.AppendClient(2, []byte("client-chunk-2"), 2, true, "")

	emitSSEHybridClient(recorder, rc, 200, "text/event-stream", model.StreamEndNormal)

	if len(recorder.raw) != 1 {
		t.Fatalf("client normal stream must emit exactly 1 aggregate, got %d", len(recorder.raw))
	}
	ev := recorder.raw[0]
	if ev.CaptureKind != model.RawBodyCaptureClientResponse {
		t.Fatalf("client capture_kind = %q, want client_response", ev.CaptureKind)
	}
	if ev.FrameCount != 2 {
		t.Fatalf("client FrameCount = %d, want 2", ev.FrameCount)
	}
}

// PR-2: hybrid path forwards KeyID + Labels onto the aggregate, same as
// non-SSE captures. Regression-pin for the schema RFC §13.3.5.
func TestEmitSSEHybridUpstream_ForwardsKeyIDAndLabels(t *testing.T) {
	recorder := &sseHybridRecorder{}
	rc := &model.RequestContext{
		RequestID:       "req-hybrid-attrs",
		KeyID:           "key-uuid-hyb",
		ScopeAttrs:      map[string]string{"tenant_id": "ten-9", "region": "ap-1"},
		StreamEndReason: model.StreamEndNormal,
		SSECapture:      model.NewSSECapture(0),
	}
	rc.SSECapture.AppendUpstream(1, []byte("p"), 1, true, "")

	emitSSEHybridUpstream(recorder, rc, 200, http.Header{}, model.StreamEndNormal)

	if len(recorder.raw) != 1 {
		t.Fatalf("expected 1 event, got %d", len(recorder.raw))
	}
	ev := recorder.raw[0]
	if ev.KeyID != "key-uuid-hyb" {
		t.Fatalf("aggregate KeyID = %q, want key-uuid-hyb", ev.KeyID)
	}
	if ev.Labels["tenant_id"] != "ten-9" || ev.Labels["region"] != "ap-1" {
		t.Fatalf("aggregate Labels lost dimensions: %+v", ev.Labels)
	}
}

// PR-2: when the inline threshold is small, the aggregate routes to external
// storage rather than inlining. The frame_refs always use external_ref
// regardless. Pin the storage-class boundary.
func TestEmitSSEHybridUpstream_LargeAggregateUsesExternalStorage(t *testing.T) {
	recorder := &sseHybridRecorder{}
	prev := currentInlineThreshold()
	SetRawBodyInlineThreshold(16)
	t.Cleanup(func() { SetRawBodyInlineThreshold(prev) })

	rc := &model.RequestContext{
		RequestID:       "req-hybrid-external",
		StreamEndReason: model.StreamEndNormal,
		SSECapture:      model.NewSSECapture(0),
	}
	rc.SSECapture.AppendUpstream(1, []byte(strings.Repeat("X", 64)), 1, true, "")

	emitSSEHybridUpstream(recorder, rc, 200, http.Header{}, model.StreamEndNormal)

	if len(recorder.raw) != 1 {
		t.Fatalf("expected 1 aggregate event, got %d", len(recorder.raw))
	}
	ev := recorder.raw[0]
	if ev.PayloadStorage != model.RawBodyStorageExternal {
		t.Fatalf("large aggregate must use external storage, got %q", ev.PayloadStorage)
	}
	if ev.PayloadInline != "" {
		t.Fatalf("external aggregate must not carry payload_inline (got %d bytes)", len(ev.PayloadInline))
	}
}
