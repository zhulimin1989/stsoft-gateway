package response

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// errWriter is an http.ResponseWriter whose Write always fails — simulates a
// slow/disconnected client whose socket Write errors mid-stream.
type errWriter struct {
	header http.Header
}

func (e *errWriter) Header() http.Header {
	if e.header == nil {
		e.header = http.Header{}
	}
	return e.header
}
func (e *errWriter) Write([]byte) (int, error) { return 0, errors.New("client gone") }
func (e *errWriter) WriteHeader(int)           {}

// 8.1: client_response RawBodyEvent must be captured ONLY after the frame is
// actually written to the client. On a successful Write, exactly one event is
// emitted.
func TestSSEDisclosureWriter_RawBodyCapture_AfterWriteSuccess(t *testing.T) {
	emitter := &responseRawCaptureEmitter{}
	rc := &model.RequestContext{RequestID: "req-sse-write-ok"}
	writer := NewSSEDisclosureWriter(httptest.NewRecorder(), rc, configsync.AnonymizedDisclosure)
	writer.SetRawBodyCapture(emitter, true)
	writer.SetSSEStatusCode(http.StatusOK)

	input := []byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
	if _, err := writer.Write(input); err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	if len(emitter.rawBody) != 1 {
		t.Fatalf("expected exactly 1 client_response event after successful write, got %d", len(emitter.rawBody))
	}
	if emitter.rawBody[0].CaptureKind != model.RawBodyCaptureClientResponse {
		t.Fatalf("expected client_response capture, got %q", emitter.rawBody[0].CaptureKind)
	}
}

// 8.1: when the Write to the client fails, NO client_response RawBodyEvent may
// be emitted — the client never received the frame, so recording it would let
// delivery-audit / billing-dispute consumers believe content was delivered
// that was not.
func TestSSEDisclosureWriter_RawBodyCapture_NoClientEventOnWriteFailure(t *testing.T) {
	emitter := &responseRawCaptureEmitter{}
	rc := &model.RequestContext{RequestID: "req-sse-write-fail"}
	writer := NewSSEDisclosureWriter(&errWriter{}, rc, configsync.AnonymizedDisclosure)
	writer.SetRawBodyCapture(emitter, true)
	writer.SetSSEStatusCode(http.StatusOK)

	input := []byte("data: {\"choices\":[{\"delta\":{\"content\":\"never delivered\"}}]}\n\n")
	if _, err := writer.Write(input); err == nil {
		t.Fatalf("expected Write to surface the client error, got nil")
	}
	if len(emitter.rawBody) != 0 {
		t.Fatalf("write failed → no frame reached the client → must emit 0 client_response events, got %d: %+v",
			len(emitter.rawBody), emitter.rawBody)
	}
}

func TestSSEDisclosureWriter_RawBodyCapture_PostTransformClientBytes(t *testing.T) {
	emitter := &responseRawCaptureEmitter{}
	rc := &model.RequestContext{RequestID: "req-sse-post-transform"}
	rec := httptest.NewRecorder()
	transform := NewSSETransformWriter(rec, &namedFailingSSEParser{name: "openai_chat"}, NewAnthropicFormatter(), rc)
	writer := NewSSEDisclosureWriter(transform, rc, configsync.ResolvedDisclosure{
		PassThroughSystemFingerprint: true,
		ModelFieldStrategy:           "echo_upstream",
	})
	writer.SetRawBodyCapture(emitter, true)
	writer.SetSSEStatusCode(http.StatusOK)

	input := []byte(`data: {"object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"hello"}}]}`)
	if _, err := writer.Write(input); err != nil {
		t.Fatalf("write transformed SSE frame: %v", err)
	}
	if len(emitter.rawBody) != 1 {
		t.Fatalf("expected exactly 1 client_response event, got %d", len(emitter.rawBody))
	}
	payload, err := base64.StdEncoding.DecodeString(emitter.rawBody[0].PayloadInline)
	if err != nil {
		t.Fatalf("decode raw payload: %v", err)
	}
	if string(payload) != rec.Body.String() {
		t.Fatalf("client_response rawbody must match final client bytes\ncapture:\n%s\nsocket:\n%s", payload, rec.Body.String())
	}
	if !strings.Contains(string(payload), "event: message_start") {
		t.Fatalf("client_response rawbody must contain transformed Anthropic bytes, got %s", payload)
	}
	if strings.Contains(string(payload), `"choices"`) {
		t.Fatalf("client_response rawbody must not capture pre-transform OpenAI chunk, got %s", payload)
	}
}
