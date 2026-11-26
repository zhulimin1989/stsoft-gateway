package upstream

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

type rawBodyCaptureEmitter struct {
	usage   []*model.UsageEvent
	rawBody []*model.RawBodyEvent
}

func (e *rawBodyCaptureEmitter) EmitUsage(event *model.UsageEvent) { e.usage = append(e.usage, event) }
func (e *rawBodyCaptureEmitter) EmitOps(_ *model.OpsEvent)         {}
func (e *rawBodyCaptureEmitter) EmitRawBody(event *model.RawBodyEvent) {
	e.rawBody = append(e.rawBody, event)
}

func TestDo_RawBodyCapture_UpstreamRequestAndResponse(t *testing.T) {
	up := mockUpstream(t)
	defer up.Close()

	emitter := &rawBodyCaptureEmitter{}
	tr := newTestTransport(TransportOptions{
		TimeoutMs:             5000,
		RawBodyCaptureEnabled: true,
		Emitter:               emitter,
	})
	rc := testRC()
	rc.RequestID = "req-upstream-raw"
	rc.ProviderID = "openai"
	rc.UpstreamModel = "gpt-4o"
	rc.ExecutedApiType = "openai"

	result := tr.Do(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "k",
		UpstreamModel: "gpt-4o",
	}), rc)
	if !result.Success {
		t.Fatalf("expected success, got status=%d err=%v", result.StatusCode, result.Error)
	}
	if len(emitter.rawBody) != 2 {
		t.Fatalf("expected upstream request+response raw events, got %d", len(emitter.rawBody))
	}
	reqEvent := emitter.rawBody[0]
	if reqEvent.CaptureKind != model.RawBodyCaptureUpstreamRequest || reqEvent.AttemptIndex != 1 {
		t.Fatalf("unexpected request capture: %+v", reqEvent)
	}
	respEvent := emitter.rawBody[1]
	if respEvent.CaptureKind != model.RawBodyCaptureUpstreamResponse || respEvent.StatusCode != 200 || respEvent.AttemptIndex != 1 {
		t.Fatalf("unexpected response capture: %+v", respEvent)
	}
	if len(rc.RawBodyRefs) != 2 {
		t.Fatalf("expected 2 raw body refs on rc, got %d", len(rc.RawBodyRefs))
	}
	if rc.RawBodyRefs[0].EventID != reqEvent.EventID || rc.RawBodyRefs[1].EventID != respEvent.EventID {
		t.Fatalf("raw refs do not point at events: refs=%+v events=%+v/%+v", rc.RawBodyRefs, reqEvent, respEvent)
	}
}

func TestStream_RawBodyCapture_UpstreamSSEFrames(t *testing.T) {
	up := mockSSEUpstream(t)
	defer up.Close()

	emitter := &rawBodyCaptureEmitter{}
	tr := newTestTransport(TransportOptions{
		StreamTimeoutMs:       5000,
		RawBodyCaptureEnabled: true,
		Emitter:               emitter,
	})
	rc := testRC()
	rc.RequestID = "req-upstream-sse-raw"
	rc.Stream = true
	rc.ProviderID = "openai"
	rc.UpstreamModel = "gpt-4o"
	rc.ExecutedApiType = "openai"
	rc.Std.Stream = true

	result := tr.Stream(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "k",
		UpstreamModel: "gpt-4o",
	}), rc, httptest.NewRecorder())
	if !result.Success {
		t.Fatalf("expected success, got status=%d err=%v", result.StatusCode, result.Error)
	}
	// PR-2 hybrid mode (default): healthy SSE stream emits exactly one
	// aggregate upstream_response event for the whole stream, plus the
	// upstream_request event. No per-frame events, no failure frame_refs.
	if len(emitter.rawBody) != 2 {
		t.Fatalf("expected upstream request + 1 aggregate SSE event, got %d", len(emitter.rawBody))
	}
	if emitter.rawBody[0].CaptureKind != model.RawBodyCaptureUpstreamRequest {
		t.Fatalf("first event should capture upstream request, got %+v", emitter.rawBody[0])
	}
	agg := emitter.rawBody[1]
	if agg.CaptureKind != model.RawBodyCaptureUpstreamResponse {
		t.Fatalf("second event should be aggregate upstream_response, got %+v", agg)
	}
	if agg.FrameCount != 4 {
		t.Fatalf("aggregate FrameCount = %d, want 4 (one per SSE frame)", agg.FrameCount)
	}
	if !agg.IsFinal || agg.StreamEndReason != model.StreamEndNormal {
		t.Fatalf("aggregate SSE event not marked normal final: %+v", agg)
	}
	// rc.RawBodyRefs holds one ref per emitted event.
	if len(rc.RawBodyRefs) != len(emitter.rawBody) {
		t.Fatalf("expected refs for every emitted raw event, refs=%d events=%d", len(rc.RawBodyRefs), len(emitter.rawBody))
	}
	if rc.RawBodyRefs[len(rc.RawBodyRefs)-1].EventID != agg.EventID || !rc.RawBodyRefs[len(rc.RawBodyRefs)-1].IsFinal {
		t.Fatalf("aggregate ref does not point at aggregate event: ref=%+v event=%+v", rc.RawBodyRefs[len(rc.RawBodyRefs)-1], agg)
	}
}

func TestStream_RawBodyCapture_EmitsTerminalOnClientDisconnect(t *testing.T) {
	up := mockSSEUpstream(t)
	defer up.Close()

	emitter := &rawBodyCaptureEmitter{}
	tr := newTestTransport(TransportOptions{
		StreamTimeoutMs:       5000,
		RawBodyCaptureEnabled: true,
		Emitter:               emitter,
	})
	rc := testRC()
	rc.RequestID = "req-upstream-sse-disconnect-raw"
	rc.Stream = true
	rc.Std.Stream = true

	result := tr.Stream(context.Background(), withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		APIKey:        "k",
		UpstreamModel: "gpt-4o",
	}), rc, &failAfterNWriter{inner: httptest.NewRecorder(), failAfter: 1})
	if result.Success {
		t.Fatalf("expected stream failure after client disconnect, got %+v", result)
	}
	// PR-2 hybrid mode: disconnect is a failure path → emitter sees
	// upstream_request + 1 aggregate (upstream_response, IsFinal=true) +
	// N frame_ref events (one per frame captured before the disconnect).
	// Frame_refs always trail the aggregate because emitSSEHybridSide
	// emits aggregate first then drains frames.
	if len(emitter.rawBody) < 3 {
		t.Fatalf("expected upstream_request + aggregate + ≥1 frame_ref, got %d", len(emitter.rawBody))
	}
	// First event: upstream_request.
	if emitter.rawBody[0].CaptureKind != model.RawBodyCaptureUpstreamRequest {
		t.Fatalf("first event should capture upstream request, got %+v", emitter.rawBody[0])
	}
	// Find the aggregate (IsFinal=true, not external_ref).
	var aggregate *model.RawBodyEvent
	frameRefs := 0
	for _, ev := range emitter.rawBody[1:] {
		if ev.PayloadStorage == model.RawBodyStorageExternalRef {
			frameRefs++
			continue
		}
		if ev.CaptureKind == model.RawBodyCaptureUpstreamResponse && ev.IsFinal {
			aggregate = ev
		}
	}
	if aggregate == nil {
		t.Fatalf("expected one aggregate upstream_response with IsFinal=true, got events=%+v", emitter.rawBody)
	}
	if aggregate.StreamEndReason != model.StreamEndClientDisconnect {
		t.Fatalf("aggregate StreamEndReason = %q, want client_disconnect", aggregate.StreamEndReason)
	}
	if frameRefs == 0 {
		t.Fatalf("failure path must emit at least one frame_ref, got 0")
	}
	if rc.RawBodyRefs[len(rc.RawBodyRefs)-1].EventID != aggregate.EventID || !rc.RawBodyRefs[len(rc.RawBodyRefs)-1].IsFinal {
		t.Fatalf("aggregate ref does not point at aggregate event: ref=%+v event=%+v", rc.RawBodyRefs[len(rc.RawBodyRefs)-1], aggregate)
	}
}
