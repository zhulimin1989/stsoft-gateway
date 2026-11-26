package observe

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/tokenplatform/gateway/internal/model"
)

// emitSSEHybridUpstream drains rc.SSECapture.Upstream and emits:
//   - exactly one aggregate event carrying the concatenated frame
//     payload (PayloadStorage = inline if ≤ threshold, else external
//     via the upload pool — same routing as any other large body)
//   - on failure paths, additionally one frame_ref event per frame
//     with (offset, length) into the aggregate object, plus the
//     aggregate's event_id so consumer joins ref → aggregate by id
//
// Failure is determined per the streamEndReason argument (passed
// through from the SSE transport's terminal exit) AND rc state.
// Normal streams (rc.StreamEndReason == model.StreamEndNormal, no
// disconnect, status < 400) emit aggregate only — 1 event/stream
// vs the pre-PR-2 per-frame N events/stream.
func emitSSEHybridUpstream(emitter EventEmitter, rc *model.RequestContext, statusCode int, headers http.Header, streamEndReason string) {
	payload, frames, truncated := rc.SSECapture.SnapshotUpstream()
	emitSSEHybridSide(
		emitter, rc,
		model.RawBodyCaptureUpstreamResponse,
		payload, frames, truncated,
		statusCode,
		headers.Get("Content-Type"),
		headers.Get("Content-Encoding"),
		safeRawBodyHeaders(headers),
		streamEndReason,
	)
}

// emitSSEHybridClient is the client-side counterpart. Same shape,
// different capture_kind and headers source (no upstream headers on
// the client side; content_type passes through directly).
func emitSSEHybridClient(emitter EventEmitter, rc *model.RequestContext, statusCode int, contentType string, streamEndReason string) {
	payload, frames, truncated := rc.SSECapture.SnapshotClient()
	emitSSEHybridSide(
		emitter, rc,
		model.RawBodyCaptureClientResponse,
		payload, frames, truncated,
		statusCode,
		contentType,
		"",
		nil,
		streamEndReason,
	)
}

func emitSSEHybridSide(
	emitter EventEmitter,
	rc *model.RequestContext,
	captureKind model.RawBodyCaptureKind,
	payload []byte,
	frames []model.SSEFrameMeta,
	truncated bool,
	statusCode int,
	contentType string,
	contentEncoding string,
	headers map[string]string,
	streamEndReason string,
) {
	if len(frames) == 0 && len(payload) == 0 {
		// Nothing to emit. Stream went terminal before any frame
		// landed (e.g. immediate disconnect, upstream 5xx before
		// first byte). Caller's pre-PR-2 path would have emitted a
		// payload-less terminal event — preserve that here so
		// disconnect-class events still appear on the wire.
		emitEmptyTerminalForHybrid(emitter, rc, captureKind, statusCode, contentType, contentEncoding, headers, streamEndReason)
		return
	}

	isFailure := isSSEFailure(rc, statusCode, streamEndReason)

	// ── aggregate event ──────────────────────────────────────────
	aggregateID := newEventID()
	aggregatePending := &rawBodyPending{
		EventID:          aggregateID,
		RequestID:        rc.RequestID,
		ClientRequestID:  rc.ClientRequestID,
		CaptureKind:      captureKind,
		AttemptIndex:     nextAttemptIndex(rc),
		CapturedAtMicros: time.Now().UnixMicro(),
		Payload:          payload, // already a defensive copy from SnapshotXxx
		Headers:          headers,
		ContentType:      contentType,
		ContentEncoding:  contentEncoding,
		StatusCode:       statusCode,
		ProviderID:       rc.ProviderID,
		UpstreamModel:    rc.UpstreamModel,
		ResolvedAPIType:  rc.ExecutedApiType,
		StreamEndReason:  streamEndReason,
		IsFinal:          true,
		MediaKind:        "text",
		InlineThreshold:  currentInlineThreshold(),
		KeyID:            rc.KeyID,
		Labels:           cloneScopeLabels(rc),
		FrameCount:       len(frames),
		Truncated:        truncated,
	}
	fillRawBodyPendingPolicyFields(rc, aggregatePending)
	if cap, ok := emitter.(RawBodyCapturer); ok {
		cap.Capture(aggregatePending)
	} else {
		// Test / log-only emitter — synthesize an event directly so
		// the legacy RawBodyEventEmitter path still receives the
		// aggregate. Won't go through the RawBodyEmitter worker pool
		// but the shape is identical.
		event := buildAggregateEventForLegacyEmitter(aggregatePending)
		EmitRawBodyEvent(emitter, event)
	}
	rc.AddRawBodyRef(model.RawBodyRef{
		EventID:          aggregateID,
		CaptureKind:      captureKind,
		AttemptIndex:     aggregatePending.AttemptIndex,
		PayloadSizeBytes: int64(len(payload)),
		IsFinal:          true,
		StreamEndReason:  streamEndReason,
	})

	if !isFailure {
		return
	}

	// ── frame_ref events (failure path) ──────────────────────────
	// Emit one per frame, metadata-only, referencing the aggregate
	// via AggregateEventID. PayloadStorage = external_ref so consumer
	// knows to range-get from the aggregate's PayloadURI.
	for _, fm := range frames {
		refPending := &rawBodyPending{
			EventID:          newEventID(),
			RequestID:        rc.RequestID,
			ClientRequestID:  rc.ClientRequestID,
			CaptureKind:      captureKind,
			AttemptIndex:     aggregatePending.AttemptIndex,
			CapturedAtMicros: fm.CapturedNs / 1000, // ns → µs
			FrameSeq:         fm.Seq,
			IsFinal:          fm.IsFinal,
			StreamEndReason:  fm.StreamEndReason,
			StatusCode:       statusCode,
			ProviderID:       rc.ProviderID,
			UpstreamModel:    rc.UpstreamModel,
			ResolvedAPIType:  rc.ExecutedApiType,
			MediaKind:        "text",
			InlineThreshold:  currentInlineThreshold(),
			KeyID:            rc.KeyID,
			Labels:           cloneScopeLabels(rc),
			// SSE Hybrid frame_ref-specific fields:
			IsSSEFrameRef:     true,
			AggregateEventID:  aggregateID,
			PayloadByteOffset: fm.OffsetByte,
			PayloadByteLength: fm.SizeBytes,
		}
		fillRawBodyPendingPolicyFields(rc, refPending)
		if cap, ok := emitter.(RawBodyCapturer); ok {
			cap.Capture(refPending)
		} else {
			event := buildFrameRefEventForLegacyEmitter(refPending)
			EmitRawBodyEvent(emitter, event)
		}
	}
}

// isSSEFailure decides whether the failure-path N×frame_ref tail gets
// emitted alongside the aggregate. We DO NOT key off rc.DisconnectStage —
// applyStreamedTokenFallback in sse_transport.go writes it
// ("stream_start" / "stream_mid") on every stream regardless of outcome
// for token-estimation analytics. The authoritative signals are:
//   - HTTP status code >= 400
//   - empty stream_end_reason (unclassified — treat as failure for safety)
//   - rc.StreamEndReason set to any non-normal classification
//     (client_disconnect / provider_error / truncated / ...)
func isSSEFailure(rc *model.RequestContext, statusCode int, streamEndReason string) bool {
	if statusCode >= 400 {
		return true
	}
	if streamEndReason == "" {
		return true
	}
	if rc.StreamEndReason != "" && rc.StreamEndReason != model.StreamEndNormal {
		return true
	}
	return false
}

func newEventID() string {
	id, err := uuid.NewV7()
	if err != nil {
		id = uuid.New()
	}
	return id.String()
}

func emitEmptyTerminalForHybrid(emitter EventEmitter, rc *model.RequestContext, captureKind model.RawBodyCaptureKind, statusCode int, contentType string, contentEncoding string, headers map[string]string, streamEndReason string) {
	p := &rawBodyPending{
		EventID:          newEventID(),
		RequestID:        rc.RequestID,
		ClientRequestID:  rc.ClientRequestID,
		CaptureKind:      captureKind,
		AttemptIndex:     nextAttemptIndex(rc),
		CapturedAtMicros: time.Now().UnixMicro(),
		StatusCode:       statusCode,
		ContentType:      contentType,
		ContentEncoding:  contentEncoding,
		Headers:          headers,
		ProviderID:       rc.ProviderID,
		UpstreamModel:    rc.UpstreamModel,
		ResolvedAPIType:  rc.ExecutedApiType,
		StreamEndReason:  streamEndReason,
		IsFinal:          true,
		MediaKind:        "text",
		InlineThreshold:  currentInlineThreshold(),
		KeyID:            rc.KeyID,
		Labels:           cloneScopeLabels(rc),
		FrameCount:       0,
	}
	fillRawBodyPendingPolicyFields(rc, p)
	if cap, ok := emitter.(RawBodyCapturer); ok {
		cap.Capture(p)
		return
	}
	event := buildAggregateEventForLegacyEmitter(p)
	EmitRawBodyEvent(emitter, event)
}

// buildAggregateEventForLegacyEmitter is the tiny synthesizer used
// when the emitter doesn't satisfy RawBodyCapturer (test fakes /
// LogEmitter). The hot-path production path goes through
// RawBodyEmitter.Capture which builds the event in the worker via
// buildEventFromPending; this synthesizer mirrors that logic without
// needing a RequestContext (rc has already been read into p on the hot
// path).
func buildAggregateEventForLegacyEmitter(p *rawBodyPending) *model.RawBodyEvent {
	scrubbed, scrubSummary := scrubRawBody(p.Payload)
	truncated := p.Truncated
	if len(scrubbed) > rawBodyExternalCapBytes {
		scrubbed = scrubbed[:rawBodyExternalCapBytes]
		truncated = true
	}
	sum := sha256.Sum256(scrubbed)
	mediaKind := p.MediaKind
	if mediaKind == "" {
		mediaKind = "text"
	}
	event := &model.RawBodyEvent{
		Version:          model.RawBodyEventVersion,
		EventType:        model.RawBodyEventType,
		EventID:          p.EventID,
		RequestID:        p.RequestID,
		ClientRequestID:  p.ClientRequestID,
		CapturedAt:       p.CapturedAtMicros,
		AttemptIndex:     p.AttemptIndex,
		CaptureKind:      p.CaptureKind,
		PayloadSizeBytes: int64(len(p.Payload)),
		PayloadSHA256:    hex.EncodeToString(sum[:]),
		ScrubSummary:     scrubSummary,
		Truncated:        truncated,
		FrameSeq:         p.FrameSeq,
		IsFinal:          p.IsFinal,
		StreamEndReason:  p.StreamEndReason,
		Method:           p.Method,
		Path:             p.Path,
		URL:              p.URL,
		StatusCode:       p.StatusCode,
		ProviderID:       p.ProviderID,
		UpstreamModel:    p.UpstreamModel,
		ResolvedAPIType:  p.ResolvedAPIType,
		ContentType:      p.ContentType,
		ContentEncoding:  p.ContentEncoding,
		Headers:          p.Headers,
		MediaKind:        mediaKind,
		KeyID:            p.KeyID,
		Labels:           p.Labels,
		FrameCount:       p.FrameCount,
	}
	recordRawBodyPayload(p.CaptureKind, model.RawBodyStorageInline, len(scrubbed))
	event.CapturePolicyID = p.CapturePolicyID
	event.RetentionClass = p.RetentionClass
	event.TenantHash = p.TenantHash
	threshold := p.InlineThreshold
	if threshold <= 0 {
		threshold = currentInlineThreshold()
	}
	if len(scrubbed) <= threshold {
		event.PayloadStorage = model.RawBodyStorageInline
		event.PayloadInline = base64.StdEncoding.EncodeToString(scrubbed)
		return event
	}
	event.PayloadStorage = model.RawBodyStorageExternal
	event.PendingPayload = scrubbed
	recordRawBodyPayload(p.CaptureKind, model.RawBodyStorageExternal, len(scrubbed))
	return event
}

// buildSSEFrameRefEvent is the worker-side build path for frame_ref
// events. No payload bytes, no scrub / hash / upload — pure metadata
// pointing back to the aggregate. Skipping the heavy work also keeps
// the worker pool from saturating on a failure-mode stream that emits
// 500 frame_ref events back-to-back.
func buildSSEFrameRefEvent(p *rawBodyPending) *model.RawBodyEvent {
	return &model.RawBodyEvent{
		Version:           model.RawBodyEventVersion,
		EventType:         model.RawBodyEventType,
		EventID:           p.EventID,
		RequestID:         p.RequestID,
		ClientRequestID:   p.ClientRequestID,
		CapturedAt:        p.CapturedAtMicros,
		AttemptIndex:      p.AttemptIndex,
		CaptureKind:       p.CaptureKind,
		PayloadStorage:    model.RawBodyStorageExternalRef,
		FrameSeq:          p.FrameSeq,
		IsFinal:           p.IsFinal,
		StreamEndReason:   p.StreamEndReason,
		StatusCode:        p.StatusCode,
		ProviderID:        p.ProviderID,
		UpstreamModel:     p.UpstreamModel,
		ResolvedAPIType:   p.ResolvedAPIType,
		MediaKind:         p.MediaKind,
		KeyID:             p.KeyID,
		Labels:            p.Labels,
		AggregateEventID:  p.AggregateEventID,
		PayloadByteOffset: p.PayloadByteOffset,
		PayloadByteLength: p.PayloadByteLength,
		CapturePolicyID:   p.CapturePolicyID,
		RetentionClass:    p.RetentionClass,
		TenantHash:        p.TenantHash,
	}
}

func buildFrameRefEventForLegacyEmitter(p *rawBodyPending) *model.RawBodyEvent {
	return &model.RawBodyEvent{
		Version:           model.RawBodyEventVersion,
		EventType:         model.RawBodyEventType,
		EventID:           p.EventID,
		RequestID:         p.RequestID,
		ClientRequestID:   p.ClientRequestID,
		CapturedAt:        p.CapturedAtMicros,
		AttemptIndex:      p.AttemptIndex,
		CaptureKind:       p.CaptureKind,
		PayloadStorage:    model.RawBodyStorageExternalRef,
		FrameSeq:          p.FrameSeq,
		IsFinal:           p.IsFinal,
		StreamEndReason:   p.StreamEndReason,
		StatusCode:        p.StatusCode,
		ProviderID:        p.ProviderID,
		UpstreamModel:     p.UpstreamModel,
		ResolvedAPIType:   p.ResolvedAPIType,
		MediaKind:         p.MediaKind,
		KeyID:             p.KeyID,
		Labels:            p.Labels,
		AggregateEventID:  p.AggregateEventID,
		PayloadByteOffset: p.PayloadByteOffset,
		PayloadByteLength: p.PayloadByteLength,
		CapturePolicyID:   p.CapturePolicyID,
		RetentionClass:    p.RetentionClass,
		TenantHash:        p.TenantHash,
	}
}
