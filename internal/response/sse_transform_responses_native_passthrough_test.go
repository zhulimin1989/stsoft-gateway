package response

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

type namedFailingResponsesParser struct{}

func (p *namedFailingResponsesParser) Name() string { return "openai_responses" }

func (p *namedFailingResponsesParser) ParseEvent([]byte) (*model.StandardStreamEvent, error) {
	return nil, errors.New("legacy ParseEvent must not be used")
}

// Root-fix 2026-05-26 (codex "duplicate response" bug):
//
// When the upstream parser is OpenAIResponses (i.e. upstream is already
// speaking the real /v1/responses native SSE protocol) AND the outbound
// formatter is ResponsesFormatter (client is also /v1/responses), the
// formatter must NOT synthesize its own envelope. It would emit a SECOND
// `response.output_item.added` (with the placeholder id `msg_anon` when
// the upstream-derived event.ID is empty for output_text.delta frames),
// stacked on top of the real upstream item.added that was byte-forwarded
// by sse_transport for unknown frames. The client (codex CLI, openai-python
// >=1.40) then renders the same text twice — once per item.
//
// The fix degrades the transform layer to byte-passthrough in this
// native-on-native pair. Tests below pin the new behavior so it doesn't
// silently revert.

// TestResponsesFormatter_NativeUpstream_TextDelta_BytesPassthrough verifies
// that a real-shaped `response.output_text.delta` frame from the
// OpenAIResponses parser flows to the client verbatim, with NO synthesized
// envelope events and NO `msg_anon` placeholder item.
func TestResponsesFormatter_NativeUpstream_TextDelta_BytesPassthrough(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := chat.NewOpenAIResponses()
	formatter := NewResponsesFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	// Real-OpenAI-shaped output_text.delta frame. Note item_id is the real
	// upstream-issued msg_id (msg_06f00f15...) — codex CLI binds the delta
	// to this id which was already opened by an earlier output_item.added
	// frame (byte-forwarded because the parser returns nil for it; see
	// openai_responses.go default branch).
	chunk := "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","sequence_number":7,"item_id":"msg_06f00f15abc","output_index":0,"content_index":0,"delta":"Hi","logprobs":[]}` +
		"\n\n"

	n, err := tw.Write([]byte(chunk))
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if n != len(chunk) {
		t.Fatalf("Write returned n=%d, want %d", n, len(chunk))
	}

	body := rec.Body.String()
	if body != chunk {
		t.Fatalf("native-on-native must byte-passthrough.\n got: %q\nwant: %q", body, chunk)
	}

	// Defense-in-depth: even if someone refactors the equality check above,
	// these substring checks pin the "no fake msg_anon" / "no synthesized
	// opener" properties that are the actual bug-fix promise.
	if strings.Contains(body, "msg_anon") {
		t.Errorf("body must not contain msg_anon placeholder; body=%q", body)
	}
	if strings.Contains(body, "response.created") {
		t.Errorf("formatter must not synthesize response.created on native upstream; body=%q", body)
	}
	if strings.Contains(body, "response.in_progress") {
		t.Errorf("formatter must not synthesize response.in_progress on native upstream; body=%q", body)
	}
	if strings.Contains(body, "response.content_part.added") {
		t.Errorf("formatter must not synthesize response.content_part.added on native upstream; body=%q", body)
	}
}

// TestResponsesFormatter_NativeUpstream_Completed_SetsState verifies that a
// byte-passthrough `response.completed` frame still updates state so that
// the EOF safety-net InjectFinalCompletedIfNeeded does not double-emit a
// second completed envelope.
func TestResponsesFormatter_NativeUpstream_Completed_SetsState(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := chat.NewOpenAIResponses()
	formatter := NewResponsesFormatter()
	rc := &model.RequestContext{}
	tw := NewSSETransformWriter(rec, parser, formatter, rc)

	chunk := "event: response.completed\n" +
		`data: {"type":"response.completed","response":{"id":"resp_real_abc","object":"response","status":"completed","model":"gpt-4o","output":[],"usage":{"input_tokens":7,"output_tokens":4,"total_tokens":11}}}` +
		"\n\n"

	if _, err := tw.Write([]byte(chunk)); err != nil {
		t.Fatalf("Write: %v", err)
	}

	if !tw.state.Responses.CompletedSent {
		t.Fatalf("byte-passthrough of response.completed must set state.Responses.CompletedSent=true")
	}

	// Body should be the chunk itself (byte-passthrough), no synthesized
	// second completed envelope.
	if rec.Body.String() != chunk {
		t.Fatalf("native-on-native must byte-passthrough on completed.\n got: %q\nwant: %q", rec.Body.String(), chunk)
	}

	// EOF safety-net is now a no-op because CompletedSent is true.
	beforeLen := rec.Body.Len()
	if err := tw.InjectFinalCompletedIfNeeded(); err != nil {
		t.Fatalf("InjectFinalCompletedIfNeeded: %v", err)
	}
	if rec.Body.Len() != beforeLen {
		t.Fatalf("InjectFinalCompletedIfNeeded must be no-op after byte-passthrough completed; appended %d bytes",
			rec.Body.Len()-beforeLen)
	}
}

// TestResponsesFormatter_NativeUpstream_Failed_SetsState mirrors the
// CompletedSent guard for response.failed (terminal-error class) and
// response.incomplete (rare partial-output close).
func TestResponsesFormatter_NativeUpstream_Failed_SetsState(t *testing.T) {
	cases := []struct {
		name  string
		event string
	}{
		{"failed", "response.failed"},
		{"incomplete", "response.incomplete"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			parser := chat.NewOpenAIResponses()
			formatter := NewResponsesFormatter()
			rc := &model.RequestContext{}
			tw := NewSSETransformWriter(rec, parser, formatter, rc)

			chunk := "event: " + tc.event + "\n" +
				`data: {"type":"` + tc.event + `","response":{"id":"resp_real_x","status":"` + tc.name + `"}}` +
				"\n\n"

			if _, err := tw.Write([]byte(chunk)); err != nil {
				t.Fatalf("Write: %v", err)
			}
			if !tw.state.Responses.CompletedSent {
				t.Fatalf("%s frame must set CompletedSent=true", tc.event)
			}
		})
	}
}

// TestResponsesFormatter_NativeUpstream_Created_BytesPassthrough verifies
// the lifecycle-opening events (response.created / response.in_progress)
// also bypass synthesis. These do NOT carry text, so the existing
// `event.TextDelta != ""` guard would have skipped them — but they must
// still byte-pass so the client sees a consistent stream.
func TestResponsesFormatter_NativeUpstream_Created_BytesPassthrough(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := chat.NewOpenAIResponses()
	formatter := NewResponsesFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	chunk := "event: response.created\n" +
		`data: {"type":"response.created","response":{"id":"resp_real_abc","object":"response","status":"in_progress","model":"gpt-4o","output":[]}}` +
		"\n\n"

	if _, err := tw.Write([]byte(chunk)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if rec.Body.String() != chunk {
		t.Fatalf("response.created must byte-passthrough on native upstream.\n got: %q\nwant: %q",
			rec.Body.String(), chunk)
	}
}

func TestResponsesFormatter_NativeUpstream_UsesResponsesSession(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingResponsesParser{}
	formatter := NewResponsesFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	chunk := "event: response.created\n" +
		`data: {"type":"response.created","response":{"id":"resp_real_abc","object":"response","status":"in_progress","model":"gpt-4o","output":[]}}` +
		"\n\n"
	if _, err := tw.Write([]byte(chunk)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if rec.Body.String() != chunk {
		t.Fatalf("native responses session must preserve byte passthrough.\n got: %q\nwant: %q", rec.Body.String(), chunk)
	}
}

// TestResponsesFormatter_ChatUpstream_StillSynthesizesEnvelope is the
// regression guard for the non-native pair: when the upstream parser is
// chat-completions (NativeEventType empty on delta events), the formatter
// MUST still synthesize the full Responses envelope. Otherwise we'd break
// the Compatible-mode path (the original B-01 fix from 2026-05-23).
func TestResponsesFormatter_ChatUpstream_StillSynthesizesEnvelope(t *testing.T) {
	rec := httptest.NewRecorder()
	parser := &namedFailingSSEParser{name: "openai_chat"}
	formatter := NewResponsesFormatter()
	tw := NewSSETransformWriter(rec, parser, formatter, nil)

	chunk := `data: {"object":"chat.completion.chunk","id":"resp_compat","choices":[{"index":0,"delta":{"content":"hi"}}]}`
	if _, err := tw.Write([]byte(chunk)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	body := rec.Body.String()

	// Synthesis must still happen on the chat-upstream path.
	wantOrdered := []string{
		"event: response.created",
		"event: response.in_progress",
		"event: response.output_item.added",
		"event: response.content_part.added",
		"event: response.output_text.delta",
	}
	cursor := 0
	for _, want := range wantOrdered {
		idx := strings.Index(body[cursor:], want)
		if idx < 0 {
			t.Fatalf("chat-upstream path must still synthesize envelope; missing %q after cursor=%d.\nbody=%s",
				want, cursor, body)
		}
		cursor += idx + len(want)
	}
}
