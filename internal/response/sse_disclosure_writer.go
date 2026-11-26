package response

import (
	"bytes"
	"net/http"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// SSEDisclosureWriter wraps an http.ResponseWriter and filters every
// SSE event written through it, applying FilterSSEChunkData to each
// `data: {...}` payload. Used to enforce DisclosurePolicy in the
// streaming path — the SSE transport pipes raw upstream chunks through
// `w.Write(event)`; wrapping w with this writer plugs the same
// system_fingerprint / model field leaks that the non-stream path
// closes via FilterJSONResponseBody.
//
// Each call to Write expects a complete SSE event chunk (the SSE
// transport at sse_transport.go writes one full event per call —
// `data: {...}\n\n` or a blank-line terminator). The wrapper does
// NOT buffer across calls; if a future change splits events across
// writes, that has to be revisited (or this can be replaced with a
// bytes.Buffer accumulator).
type SSEDisclosureWriter struct {
	http.ResponseWriter
	rc                    *model.RequestContext
	disclosure            configsync.ResolvedDisclosure
	rawBodyEmitter        observe.EventEmitter
	rawBodyCaptureEnabled bool
	rawFrameSeq           int64
	rawBodyStatusCode     int
}

// NewSSEDisclosureWriter wraps w. The wrapper is safe to nest: it
// only intercepts Write calls. Header/Flush/etc. delegate to the
// embedded ResponseWriter.
func NewSSEDisclosureWriter(w http.ResponseWriter, rc *model.RequestContext, d configsync.ResolvedDisclosure) *SSEDisclosureWriter {
	return &SSEDisclosureWriter{ResponseWriter: w, rc: rc, disclosure: d}
}

func (s *SSEDisclosureWriter) SetRawBodyCapture(emitter observe.EventEmitter, enabled bool) {
	s.rawBodyEmitter = emitter
	s.rawBodyCaptureEnabled = enabled
}

func (s *SSEDisclosureWriter) SetSSEStatusCode(statusCode int) {
	s.rawBodyStatusCode = statusCode
}

func (s *SSEDisclosureWriter) EmitRawBodyTerminal(streamEndReason string) {
	if s == nil || !s.rawBodyCaptureEnabled || s.rawBodyEmitter == nil || s.rc == nil {
		return
	}
	observe.EmitClientResponseSSETerminalRawBody(s.rawBodyEmitter, s.rc, s.rawBodyStatusCode, "text/event-stream", s.rawFrameSeq, streamEndReason)
	s.rawFrameSeq++
}

// Write filters the SSE chunk and forwards to the underlying writer.
// Returns the count of bytes the caller asked us to write (not the
// rewritten count) so callers' own bookkeeping doesn't drift.
func (s *SSEDisclosureWriter) Write(p []byte) (int, error) {
	out := s.rewriteForDisclosure(p)
	// 8.1: capture client_response ONLY after the frame is actually written
	// to the client. Emitting before Write would record a frame the client
	// never received when Write fails (slow/disconnected client), corrupting
	// any delivery-audit / billing-dispute use of client_response RawBodyEvent.
	if _, err := s.ResponseWriter.Write(out); err != nil {
		return 0, err
	}
	s.emitRawBody(s.clientResponsePayload(out))
	return len(p), nil
}

func (s *SSEDisclosureWriter) PrepareSSEEvent(p []byte) error {
	preparer, ok := s.ResponseWriter.(interface{ PrepareSSEEvent([]byte) error })
	if !ok {
		return nil
	}
	return preparer.PrepareSSEEvent(s.rewriteForDisclosure(p))
}

func (s *SSEDisclosureWriter) rewriteForDisclosure(p []byte) []byte {
	// Pass-through preset short-circuit: zero-allocation hot path.
	if s.disclosure.PassThroughSystemFingerprint && s.disclosure.ModelFieldStrategy == "echo_upstream" {
		return p
	}
	return rewriteSSEEvent(p, s.rc, s.disclosure)
}

func (s *SSEDisclosureWriter) emitRawBody(payload []byte) {
	if s == nil || !s.rawBodyCaptureEnabled || s.rawBodyEmitter == nil || s.rc == nil || len(payload) == 0 {
		return
	}
	isFinal, reason := clientSSEFrameFinal(payload, s.rc)
	observe.EmitClientResponseSSEFrameRawBody(s.rawBodyEmitter, s.rc, s.rawBodyStatusCode, "text/event-stream", payload, s.rawFrameSeq, isFinal, reason)
	s.rawFrameSeq++
}

func (s *SSEDisclosureWriter) clientResponsePayload(fallback []byte) []byte {
	if frameProvider, ok := s.ResponseWriter.(interface{ LastClientFrame() []byte }); ok {
		if frame := frameProvider.LastClientFrame(); len(frame) > 0 {
			return frame
		}
	}
	return fallback
}

// Flush forwards to the underlying writer's Flush if available so
// the SSE transport can keep streaming chunks immediately.
func (s *SSEDisclosureWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap exposes the inner writer so http.NewResponseController can
// walk down to the underlying *http.response and reach methods like
// SetWriteDeadline / Hijack / EnableFullDuplex.
//
// Without Unwrap, sse_transport.go's `ctl.SetWriteDeadline(time.Time{})`
// silently fails — server.WriteTimeout (default 300s in yaml) then
// kills SSE streams at the deadline regardless of the stream-timeout /
// stream-keep-alive logic in transport. Symptom: long streams cut at
// exactly the configured WriteTimeout boundary.
//
// Go 1.20+ contract: ResponseController.SetWriteDeadline walks the
// Unwrap chain until it finds a writer that implements the method.
func (s *SSEDisclosureWriter) Unwrap() http.ResponseWriter {
	return s.ResponseWriter
}

// InjectFinalUsageIfNeeded forwards to the inner writer when it implements the
// injector contract. Without this passthrough, HTTPTransport.Stream's type
// assertion on the outermost writer fails (since we embed http.ResponseWriter
// rather than the concrete type), and the synthetic final usage chunk never
// reaches the client.
func (s *SSEDisclosureWriter) InjectFinalUsageIfNeeded() error {
	if inj, ok := s.ResponseWriter.(interface{ InjectFinalUsageIfNeeded() error }); ok {
		return inj.InjectFinalUsageIfNeeded()
	}
	return nil
}

// InjectFinalCompletedIfNeeded is the PR-RM-C EOF safety-net forwarder.
// Same passthrough pattern as InjectFinalUsageIfNeeded above —
// HTTPTransport.Stream's type assertion on the outermost writer can't
// see the concrete SSETransformWriter through this embed, so the method
// must be re-exposed at this layer.
func (s *SSEDisclosureWriter) InjectFinalCompletedIfNeeded() error {
	if inj, ok := s.ResponseWriter.(interface{ InjectFinalCompletedIfNeeded() error }); ok {
		return inj.InjectFinalCompletedIfNeeded()
	}
	return nil
}

func clientSSEFrameFinal(event []byte, rc *model.RequestContext) (bool, string) {
	if bytes.Contains(event, []byte("[DONE]")) || bytes.Contains(event, []byte("event: message_stop")) || bytes.Contains(event, []byte(`"type":"message_stop"`)) {
		if rc != nil && rc.StreamEndReason != "" {
			return true, rc.StreamEndReason
		}
		return true, model.StreamEndNormal
	}
	return false, ""
}

// rewriteSSEEvent walks the bytes line-by-line, finds every `data: `
// line, runs FilterSSEChunkData on the payload, and emits the
// (possibly rewritten) event. Non-data lines (`event:`, `id:`,
// blank terminators, comments starting with `:`) pass through
// unchanged. We preserve original line endings to keep client
// parsers happy.
func rewriteSSEEvent(event []byte, rc *model.RequestContext, d configsync.ResolvedDisclosure) []byte {
	if len(event) == 0 {
		return event
	}
	// Quick check — if no `data:` substring at all, nothing to do.
	if !bytes.Contains(event, []byte("data:")) {
		return event
	}

	var out bytes.Buffer
	out.Grow(len(event))
	// Walk lines; preserve trailing \n on each. SSE uses \n separators
	// (per spec \r\n is also valid; we handle both by keeping the raw
	// line endings as-is).
	rest := event
	for len(rest) > 0 {
		// Find end of current line (inclusive of \n if present).
		nl := bytes.IndexByte(rest, '\n')
		var line []byte
		if nl < 0 {
			line = rest
			rest = nil
		} else {
			line = rest[:nl+1]
			rest = rest[nl+1:]
		}
		// Trim trailing \r\n / \n for prefix detection.
		body := line
		for len(body) > 0 && (body[len(body)-1] == '\n' || body[len(body)-1] == '\r') {
			body = body[:len(body)-1]
		}
		if bytes.HasPrefix(body, []byte("data:")) {
			// Strip the "data:" prefix (and optional single space).
			payload := body[len("data:"):]
			if len(payload) > 0 && payload[0] == ' ' {
				payload = payload[1:]
			}
			filtered := FilterSSEChunkData(payload, rc, d)
			out.WriteString("data: ")
			out.Write(filtered)
			// Preserve the line ending from the original.
			if nl >= 0 {
				lineEnd := line[len(body):]
				out.Write(lineEnd)
			}
			continue
		}
		out.Write(line)
	}
	return out.Bytes()
}
