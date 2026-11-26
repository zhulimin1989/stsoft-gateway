package response

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

type responseRawCaptureEmitter struct {
	rawBody []*model.RawBodyEvent
}

func (e *responseRawCaptureEmitter) EmitUsage(_ *model.UsageEvent) {}
func (e *responseRawCaptureEmitter) EmitOps(_ *model.OpsEvent)     {}
func (e *responseRawCaptureEmitter) EmitRawBody(event *model.RawBodyEvent) {
	e.rawBody = append(e.rawBody, event)
}

func TestSSEDisclosureWriter_RawBodyCapture_ClientResponseAfterDisclosure(t *testing.T) {
	emitter := &responseRawCaptureEmitter{}
	rc := &model.RequestContext{
		RequestID:      "req-sse-client-raw",
		RequestedModel: "logical-model",
	}
	rr := httptest.NewRecorder()
	writer := NewSSEDisclosureWriter(rr, rc, configsync.AnonymizedDisclosure)
	writer.SetRawBodyCapture(emitter, true)
	writer.SetSSEStatusCode(http.StatusOK)

	input := []byte("data: {\"model\":\"upstream-model\",\"system_fingerprint\":\"fp_secret\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
	if n, err := writer.Write(input); err != nil || n != len(input) {
		t.Fatalf("Write got n=%d err=%v, want n=%d nil", n, err, len(input))
	}
	if len(emitter.rawBody) != 1 {
		t.Fatalf("expected one client_response raw body event, got %d", len(emitter.rawBody))
	}
	ev := emitter.rawBody[0]
	if ev.CaptureKind != model.RawBodyCaptureClientResponse || ev.FrameSeq != 0 {
		t.Fatalf("unexpected raw event: %+v", ev)
	}
	if ev.StatusCode != http.StatusOK {
		t.Fatalf("expected status code on client_response raw body, got %+v", ev)
	}
	payload, err := base64.StdEncoding.DecodeString(ev.PayloadInline)
	if err != nil {
		t.Fatalf("decode raw payload: %v", err)
	}
	if strings.Contains(string(payload), "system_fingerprint") || strings.Contains(string(payload), "fp_secret") {
		t.Fatalf("captured client_response must be post-disclosure, got %q", payload)
	}
	if !strings.Contains(string(payload), `"model":"logical-model"`) {
		t.Fatalf("captured client_response should contain logical model rewrite, got %q", payload)
	}
	if len(rc.RawBodyRefs) != 1 || rc.RawBodyRefs[0].EventID != ev.EventID {
		t.Fatalf("raw ref does not point at emitted event: refs=%+v event=%+v", rc.RawBodyRefs, ev)
	}
}

func TestResponderWriteResult_RawBodyCapture_ClientResponse(t *testing.T) {
	emitter := &responseRawCaptureEmitter{}
	responder := NewResponder(nil, nil)
	responder.SetRawBodyCapture(emitter, true)
	rc := &model.RequestContext{RequestID: "req-client-raw", ProviderID: "openai", UpstreamModel: "gpt-4o", ExecutedApiType: "openai"}
	result := &model.UpstreamResult{Success: true, StatusCode: http.StatusOK, Body: []byte(`{"id":"x","choices":[]}`)}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)
	if len(emitter.rawBody) != 1 {
		t.Fatalf("expected one client_response raw event, got %d", len(emitter.rawBody))
	}
	if emitter.rawBody[0].CaptureKind != model.RawBodyCaptureClientResponse || emitter.rawBody[0].StatusCode != http.StatusOK {
		t.Fatalf("unexpected raw event: %+v", emitter.rawBody[0])
	}
	if len(rc.RawBodyRefs) != 1 || rc.RawBodyRefs[0].EventID != emitter.rawBody[0].EventID {
		t.Fatalf("raw refs do not point at emitted event: refs=%+v event=%+v", rc.RawBodyRefs, emitter.rawBody[0])
	}
}

func TestResponderWriteResult_RawBodyCapture_UpstreamErrorClientResponse(t *testing.T) {
	emitter := &responseRawCaptureEmitter{}
	responder := NewResponder(nil, nil)
	responder.SetRawBodyCapture(emitter, true)
	rc := &model.RequestContext{
		RequestID:        "req-client-error-raw",
		ResponseContract: model.ResponseContractChatCompletions,
		ProviderID:       "openai",
	}
	result := &model.UpstreamResult{
		Success:    false,
		StatusCode: http.StatusTooManyRequests,
		Body:       []byte(`{"error":{"message":"upstream quota","type":"rate_limit_error","code":"rate_limit_exceeded"}}`),
	}

	rr := httptest.NewRecorder()
	responder.WriteResult(rr, rc, result)

	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("status: got %d want 429 body=%s", rr.Code, rr.Body.String())
	}
	if len(emitter.rawBody) != 1 {
		t.Fatalf("expected one client_response raw event, got %d", len(emitter.rawBody))
	}
	ev := emitter.rawBody[0]
	if ev.CaptureKind != model.RawBodyCaptureClientResponse || ev.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("unexpected raw event: %+v", ev)
	}
	payload, err := base64.StdEncoding.DecodeString(ev.PayloadInline)
	if err != nil {
		t.Fatalf("decode raw payload: %v", err)
	}
	if string(payload) != rr.Body.String() {
		t.Fatalf("captured body must equal client-visible body\ncaptured=%s\nclient=%s", payload, rr.Body.String())
	}
	if rc.ResponseSizeBytes != len(rr.Body.Bytes()) {
		t.Fatalf("response size must match client-visible body: got %d want %d", rc.ResponseSizeBytes, len(rr.Body.Bytes()))
	}
	if len(rc.RawBodyRefs) != 1 || rc.RawBodyRefs[0].EventID != ev.EventID {
		t.Fatalf("raw refs do not point at emitted event: refs=%+v event=%+v", rc.RawBodyRefs, ev)
	}
}

func TestResponderWriteError_RawBodyCapture_ClientResponse(t *testing.T) {
	emitter := &responseRawCaptureEmitter{}
	responder := NewResponder(nil, nil)
	responder.SetRawBodyCapture(emitter, true)
	rc := &model.RequestContext{
		RequestID:        "req-local-error-raw",
		ResponseContract: model.ResponseContractChatCompletions,
	}

	rr := httptest.NewRecorder()
	responder.WriteError(rr, rc, model.ErrModelNotFound.WithRequestID(rc.RequestID), "routing")

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d want 400 body=%s", rr.Code, rr.Body.String())
	}
	if len(emitter.rawBody) != 1 {
		t.Fatalf("expected one client_response raw event, got %d", len(emitter.rawBody))
	}
	ev := emitter.rawBody[0]
	if ev.CaptureKind != model.RawBodyCaptureClientResponse || ev.StatusCode != http.StatusBadRequest {
		t.Fatalf("unexpected raw event: %+v", ev)
	}
	payload, err := base64.StdEncoding.DecodeString(ev.PayloadInline)
	if err != nil {
		t.Fatalf("decode raw payload: %v", err)
	}
	if string(payload) != rr.Body.String() {
		t.Fatalf("captured body must equal client-visible body\ncaptured=%s\nclient=%s", payload, rr.Body.String())
	}
	if rc.ResponseSizeBytes != len(rr.Body.Bytes()) {
		t.Fatalf("response size must match client-visible body: got %d want %d", rc.ResponseSizeBytes, len(rr.Body.Bytes()))
	}
	if len(rc.RawBodyRefs) != 1 || rc.RawBodyRefs[0].EventID != ev.EventID {
		t.Fatalf("raw refs do not point at emitted event: refs=%+v event=%+v", rc.RawBodyRefs, ev)
	}
}

func TestSSEDisclosureWriter_RawBodyCapture_TerminalMarker(t *testing.T) {
	emitter := &responseRawCaptureEmitter{}
	rc := &model.RequestContext{RequestID: "req-sse-terminal"}
	writer := NewSSEDisclosureWriter(httptest.NewRecorder(), rc, configsync.ResolvedDisclosure{PassThroughSystemFingerprint: true, ModelFieldStrategy: "echo_upstream"})
	writer.SetRawBodyCapture(emitter, true)
	writer.SetSSEStatusCode(http.StatusOK)

	writer.EmitRawBodyTerminal(model.StreamEndClientDisconnect)

	if len(emitter.rawBody) != 1 {
		t.Fatalf("expected one terminal raw body event, got %d", len(emitter.rawBody))
	}
	ev := emitter.rawBody[0]
	if !ev.IsFinal || ev.StreamEndReason != model.StreamEndClientDisconnect || ev.StatusCode != http.StatusOK {
		t.Fatalf("unexpected terminal event: %+v", ev)
	}
	if ev.PayloadStorage != model.RawBodyStorageInline || ev.PayloadInline != "" {
		t.Fatalf("terminal marker should be empty inline payload: %+v", ev)
	}
}
