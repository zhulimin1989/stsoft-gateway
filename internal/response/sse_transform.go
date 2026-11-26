package response

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

// cloneTokenExtras returns a defensive copy of an int64 map (nil-safe).
// Used to ferry rc.TokenExtras into SSEUsageBaseline without sharing
// the rc map by reference (concurrent reads during stream).
func cloneTokenExtras(src map[string]int64) map[string]int64 {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]int64, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// maxN returns the largest of the provided int64 values; 0 when all zero.
// Used by SSEUsageBaseline to merge multi-vendor wire keys for the
// same semantic (e.g. OpenAI's cached_tokens / Anthropic's
// cache_read_input_tokens / Gemini's cachedContentTokenCount all
// denote cache-hit; client-facing SSE chunk reports the one that's set).
func maxN(values ...int64) int64 {
	var m int64
	for _, v := range values {
		if v > m {
			m = v
		}
	}
	return m
}

// SSEEventParser parses a raw SSE event block into the internal stream event model.
// Implemented by upstream.ResponseAdapter.
type SSEEventParser interface {
	ParseEvent(event []byte) (*model.StandardStreamEvent, error)
}

// SSEMultiEventParser is the optional extension SSEEventParser implementations
// declare when one SSE chunk can legitimately fan out to multiple internal
// events. OpenAI multi-choice (n>1 / parallel outputs / parallel tool calls)
// is the canonical case: a single `data:` line carries an array of choices
// that the wire protocol surfaces as parallel output streams indexed by
// `output_index`. Adapters that implement this take precedence over
// ParseEvent — see SSEConverter.Convert.
//
// Spec: GW-6.
type SSEMultiEventParser interface {
	ParseEvents(event []byte) ([]*model.StandardStreamEvent, error)
}

// SSETransformWriter is the IO wrapper that streams SSE chunks to the client.
// All conversion logic lives in SSEConverter; this type only handles the
// http.ResponseWriter contract and serializes converter output via the
// configured ResponseFormatter.
type SSETransformWriter struct {
	inner            http.ResponseWriter
	flusher          http.Flusher
	converter        *SSEConverter
	state            SSEState
	rc               *model.RequestContext
	transformAllowed bool
	allowRawFallback bool
	rejectReason     string
	pending          *preparedSSEWrite
	lastClientFrame  []byte
}

type preparedSSEWrite struct {
	input       []byte
	output      []byte
	passthrough bool
}

// NewSSETransformWriter creates a transformer. The caller is responsible for
// checking that inner supports http.Flusher (Transport already checks this).
func NewSSETransformWriter(inner http.ResponseWriter, parser SSEEventParser, formatter ResponseFormatter, rc *model.RequestContext) *SSETransformWriter {
	return NewSSETransformWriterWithPolicy(inner, parser, formatter, rc, ResponseTransformPolicy{})
}

func NewSSETransformWriterWithPolicy(inner http.ResponseWriter, parser SSEEventParser, formatter ResponseFormatter, rc *model.RequestContext, policy ResponseTransformPolicy) *SSETransformWriter {
	f, _ := inner.(http.Flusher)
	baseline := SSEUsageBaseline{}
	if rc != nil {
		// Phase B #90 (2026-05-21): cache/reasoning 从 rc.TokenExtras map 读.
		baseline = SSEUsageBaseline{
			InputTokens:  rc.InputTokens,
			OutputTokens: rc.OutputTokens,
			TotalTokens:  rc.TotalTokens,
			// Phase 2 (2026-05-21): canonical keys retired on rc.TokenExtras.
			// Read vendor wire keys directly. For client-facing SSE usage
			// chunk, fall back across vendors for the same semantic
			// (cache-hit / cache-write / cache-miss / reasoning) so cross-
			// protocol streams render an OpenAI-shape usage block to
			// non-OpenAI upstreams' clients. This is the ONLY place where
			// gateway intentionally cross-vendor-aliases — same client
			// SDK compat reason as formatter_gemini reverse-writes.
			ReasoningTokens: int(maxN(rc.TokenExtra("reasoning_tokens"), rc.TokenExtra("thoughtsTokenCount"))),
			CacheHitTokens: int(maxN(
				rc.TokenExtra("cached_tokens"),
				rc.TokenExtra("cache_read_input_tokens"),
				rc.TokenExtra("prompt_cache_hit_tokens"),
				rc.TokenExtra("cachedContentTokenCount"),
			)),
			CacheMissTokens:  int(rc.TokenExtra("prompt_cache_miss_tokens")),
			CacheWriteTokens: int(rc.TokenExtra("cache_creation_input_tokens")),
			TokenExtras:      cloneTokenExtras(rc.TokenExtras),
		}
	}
	conv := NewSSEConverter(parser, formatter, baseline)
	state := conv.InitState()
	if rc != nil && rc.ResponseContract == model.ResponseContractResponses && rc.ResponsesMode == model.ResponsesModeEmulated {
		state.Responses.Emulated = true
	}
	transformAllowed, allowRawFallback, rejectReason := normalizeSSETransformPolicy(policy)
	return &SSETransformWriter{
		inner:            inner,
		flusher:          f,
		converter:        conv,
		state:            state,
		rc:               rc,
		transformAllowed: transformAllowed,
		allowRawFallback: allowRawFallback,
		rejectReason:     rejectReason,
	}
}

func normalizeSSETransformPolicy(policy ResponseTransformPolicy) (bool, bool, string) {
	if strings.TrimSpace(policy.InboundProtocol) == "" || strings.TrimSpace(policy.OutboundProtocol) == "" {
		return true, true, ""
	}
	if reason := policy.RejectReason(); reason != "" {
		return false, false, reason
	}
	return true, policy.AllowsRawFallback(), ""
}

// Header delegates to the inner writer.
func (w *SSETransformWriter) Header() http.Header {
	return w.inner.Header()
}

// WriteHeader delegates to the inner writer.
func (w *SSETransformWriter) WriteHeader(statusCode int) {
	w.inner.WriteHeader(statusCode)
}

// PrepareSSEEvent validates and converts a complete SSE event before the
// transport commits client SSE headers. Write will reuse the prepared output
// for the same event, avoiding a second parser pass.
func (w *SSETransformWriter) PrepareSSEEvent(p []byte) error {
	prepared, err := w.prepareSSEWrite(p)
	if err != nil {
		return err
	}
	w.pending = prepared
	return nil
}

// Write intercepts complete SSE event blocks. When the parser recognizes the
// event, it converts upstream → standard event(s) → formatter → client format.
// Same-wire unknown blocks and parse failures preserve the legacy raw
// passthrough behavior; explicit bridge paths fail closed.
func (w *SSETransformWriter) Write(p []byte) (int, error) {
	if w.pending != nil {
		if bytes.Equal(w.pending.input, p) {
			pending := w.pending
			w.pending = nil
			return w.writePreparedSSE(p, pending)
		}
		w.pending = nil
	}
	prepared, err := w.prepareSSEWrite(p)
	if err != nil {
		return len(p), err
	}
	return w.writePreparedSSE(p, prepared)
}

func (w *SSETransformWriter) prepareSSEWrite(p []byte) (*preparedSSEWrite, error) {
	if !w.transformAllowed {
		return nil, newSSETransformError(w.rejectReason, nil)
	}
	if _, ok := w.converter.Formatter().(*AnthropicFormatter); ok && isNativeAnthropicSSEFrame(p) {
		return &preparedSSEWrite{input: bytes.Clone(p), passthrough: true}, nil
	}
	events, err := w.converter.Convert(p, &w.state)
	if err != nil {
		if errors.Is(err, ErrUnsupportedStreamParser) {
			return nil, newSSETransformError("unsupported_stream_parser", err)
		}
		if !w.allowRawFallback {
			return nil, newSSETransformError("stream_parse_failed", err)
		}
		return &preparedSSEWrite{input: bytes.Clone(p), passthrough: true}, nil
	}
	if events == nil {
		if !w.allowRawFallback && !isSSEControlFrame(p) {
			return nil, newSSETransformError("stream_frame_unrecognized", nil)
		}
		return &preparedSSEWrite{input: bytes.Clone(p), passthrough: true}, nil
	}

	// task #103: capture upstream response id (first non-empty event.ID wins)
	// so dispatch.maybeWriteResponseAffinity can persist the affinity after
	// the stream completes. SSEState already tracks LastID for synthetic
	// usage events; we mirror that into rc here.
	if w.rc != nil && w.rc.ResponseID == "" && w.state.LastID != "" {
		w.rc.ResponseID = w.state.LastID
	}

	// 2026-05-26 root-fix (codex "duplicate response" bug):
	// Native-on-native pair degrades to byte-passthrough. When the upstream
	// parser is OpenAIResponses (events carry NativeEventType prefix
	// "response.*") AND the outbound formatter is ResponsesFormatter,
	// re-synthesizing the envelope produces a duplicate message item (with
	// the placeholder id `msg_anon` because output_text.delta frames have
	// no response.id on the wire), stacked on top of the byte-forwarded
	// real upstream item.added. Codex CLI / openai-python >=1.40 then
	// render the same text twice.
	//
	// This is the same nativity-detection principle expandAnthropicEvents
	// already uses (line 324: `if event.NativeEventType != ""` → forward
	// as-is). Defense-in-depth against routing slips: even if dispatch
	// fails to pick fast-path Native Passthrough for a request that should
	// have gone there, this guard prevents the double-envelope bug.
	if _, ok := w.converter.Formatter().(*ResponsesFormatter); ok && hasNativeResponsesEvent(events) {
		syncNativeResponsesPassthroughState(events, &w.state.Responses)
		return &preparedSSEWrite{input: bytes.Clone(p), passthrough: true}, nil
	}

	w.recordStreamFieldDispositions(events)

	output, fallback := w.formatEvents(events)
	if fallback {
		if !w.allowRawFallback {
			return nil, newSSETransformError("stream_format_failed", nil)
		}
		return &preparedSSEWrite{input: bytes.Clone(p), passthrough: true}, nil
	}
	return &preparedSSEWrite{input: bytes.Clone(p), output: bytes.Clone(output.Bytes())}, nil
}

func (w *SSETransformWriter) writePreparedSSE(p []byte, prepared *preparedSSEWrite) (int, error) {
	w.lastClientFrame = nil
	if prepared == nil {
		return len(p), nil
	}
	if prepared.passthrough {
		if _, err := w.inner.Write(p); err != nil {
			return len(p), err
		}
		w.lastClientFrame = bytes.Clone(p)
		return len(p), nil
	}
	if len(prepared.output) == 0 {
		return len(p), nil
	}
	if _, err := w.inner.Write(prepared.output); err != nil {
		return len(p), err
	}
	w.lastClientFrame = bytes.Clone(prepared.output)
	return len(p), nil
}

// LastClientFrame exposes the bytes this writer most recently put on the
// underlying client socket. SSEDisclosureWriter uses it for client_response
// rawbody capture when transform sits inside disclosure.
func (w *SSETransformWriter) LastClientFrame() []byte {
	if w == nil || len(w.lastClientFrame) == 0 {
		return nil
	}
	return bytes.Clone(w.lastClientFrame)
}

func newSSETransformError(reason string, cause error) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "stream_transform_failed"
	}
	if cause != nil {
		return fmt.Errorf("%s: %s: %w", model.ErrResponseTransformFailed.Code, reason, cause)
	}
	return fmt.Errorf("%s: %s", model.ErrResponseTransformFailed.Code, reason)
}

func isSSEControlFrame(p []byte) bool {
	trimmed := strings.TrimSpace(string(p))
	return trimmed == "" || strings.HasPrefix(trimmed, ":")
}

// Flush delegates to the inner writer's Flusher.
func (w *SSETransformWriter) Flush() {
	if w.flusher != nil {
		w.flusher.Flush()
	}
}

// Unwrap exposes the inner http.ResponseWriter so
// http.NewResponseController can walk down to the actual *http.response
// for SetWriteDeadline / Hijack / EnableFullDuplex calls. Without
// Unwrap, sse_transport.go's deadline-cancel call silently fails and
// long SSE streams get killed at the global server.WriteTimeout
// boundary (~300s in production yaml).
func (w *SSETransformWriter) Unwrap() http.ResponseWriter {
	return w.inner
}

// InjectFinalUsageIfNeeded emits a synthetic final usage chunk before the
// terminal [DONE]/message_stop frame when upstream did not provide one.
// rc counters are read live at this point — they may have been updated by
// token-counting middleware while the stream was running.
func (w *SSETransformWriter) InjectFinalUsageIfNeeded() error {
	if w == nil || w.state.SawUsage || w.state.SawDone || w.rc == nil {
		return nil
	}
	baseline := SSEUsageBaseline{
		InputTokens:  w.rc.InputTokens,
		OutputTokens: w.rc.OutputTokens,
		TotalTokens:  w.rc.TotalTokens,
		// Phase 2 (2026-05-21): same vendor-key fallback set as
		// NewSSETransformWriter. canonical keys retired.
		ReasoningTokens: int(maxN(w.rc.TokenExtra("reasoning_tokens"), w.rc.TokenExtra("thoughtsTokenCount"))),
		CacheHitTokens: int(maxN(
			w.rc.TokenExtra("cached_tokens"),
			w.rc.TokenExtra("cache_read_input_tokens"),
			w.rc.TokenExtra("prompt_cache_hit_tokens"),
			w.rc.TokenExtra("cachedContentTokenCount"),
		)),
		CacheMissTokens:  int(w.rc.TokenExtra("prompt_cache_miss_tokens")),
		CacheWriteTokens: int(w.rc.TokenExtra("cache_creation_input_tokens")),
		TokenExtras:      cloneTokenExtras(w.rc.TokenExtras),
	}
	event := w.converter.SyntheticFinalUsageEvent(&w.state, baseline, w.rc.FinishReason, w.rc.UpstreamModel)
	if event == nil {
		return nil
	}
	events := w.converter.FinalEvents(&w.state, event)
	w.state.SawUsage = true
	recordResponseStreamDisposition(w.rc, "$.usage", model.FieldActionSynthesized, "sse_usage_fallback")

	output, fallback := w.formatEvents(events)
	if fallback || output.Len() == 0 {
		return nil
	}
	if _, err := w.inner.Write(output.Bytes()); err != nil {
		return err
	}
	if w.flusher != nil {
		w.flusher.Flush()
	}
	return nil
}

// FinalizeSSEStream flushes parser-session terminal events on normal upstream
// EOF. This preserves completed/invalid tool lifecycle events even when the
// upstream closes without a protocol terminator such as OpenAI's [DONE].
func (w *SSETransformWriter) FinalizeSSEStream() error {
	if w == nil || w.converter == nil {
		return nil
	}
	events, err := w.converter.Finalize(&w.state)
	return w.writeFinalizedStreamEvents(events, err)
}

// FinalizeSSEStreamOnError flushes parser-session terminal events on upstream
// read/transform errors so accumulated tool state and an explicit error marker
// can reach clients before the stream is torn down.
func (w *SSETransformWriter) FinalizeSSEStreamOnError(cause error) error {
	if w == nil || w.converter == nil {
		return nil
	}
	events, err := w.converter.FinalizeOnError(cause, &w.state)
	return w.writeFinalizedStreamEvents(events, err)
}

func (w *SSETransformWriter) writeFinalizedStreamEvents(events []*model.StandardStreamEvent, err error) error {
	if err != nil || len(events) == 0 {
		return err
	}
	w.recordStreamFieldDispositions(events)
	output, fallback := w.formatEvents(events)
	if fallback || output.Len() == 0 {
		return nil
	}
	if _, err := w.inner.Write(output.Bytes()); err != nil {
		return err
	}
	if w.flusher != nil {
		w.flusher.Flush()
	}
	return nil
}

// InjectFinalCompletedIfNeeded is the PR-RM-C EOF safety-net for
// Compatible-mode /v1/responses streams. When the inline usage-driven
// path (FormatEventWithState seeing event.Usage) AND InjectFinalUsage
// (synthetic usage from rc counters) BOTH failed to produce a terminal
// `response.completed` frame, the stream would EOF with the client still
// waiting for the lifecycle close. sniff_log 20260526T1044*.log captured
// Codex retrying 4× on this exact failure mode.
//
// Trigger conditions:
//   - formatter is ResponsesFormatter (Compatible mode active);
//     non-Responses streams skip this entirely
//   - state.CompletedSent is false (idempotency guard)
//
// Failure-tolerant: this is a best-effort flush. A write error returns
// to the caller (sse_transport drops it on the EOF path); we never block
// the response close on a slow client.
func (w *SSETransformWriter) InjectFinalCompletedIfNeeded() error {
	if w == nil || w.rc == nil {
		return nil
	}
	rf, ok := w.converter.Formatter().(*ResponsesFormatter)
	if !ok {
		return nil
	}
	if w.state.Responses.CompletedSent {
		return nil
	}
	// Try to surface whatever token data we have on rc, falling back to
	// nil if everything is zero. Codex doesn't strictly require usage in
	// the closing frame; the wire-shape correctness is what unblocks it.
	var usage *responsesUsage
	if w.rc.InputTokens > 0 || w.rc.OutputTokens > 0 || w.rc.TotalTokens > 0 {
		usage = &responsesUsage{
			InputTokens:  w.rc.InputTokens,
			OutputTokens: w.rc.OutputTokens,
			TotalTokens:  w.rc.TotalTokens,
		}
	}
	responseID := w.rc.ResponseID
	if responseID == "" {
		responseID = w.state.LastID
	}
	model := w.rc.UpstreamModel
	if model == "" {
		model = w.state.LastModel
	}
	out, err := rf.ForceCompletedFrame(&w.state.Responses, responseID, model, usage)
	if err != nil {
		return err
	}
	if len(out) == 0 {
		return nil
	}
	if _, err := w.inner.Write(out); err != nil {
		return err
	}
	if w.flusher != nil {
		w.flusher.Flush()
	}
	return nil
}

// formatEvents serializes the standard events using the formatter. If any
// FormatEvent call errors, the second return is true to signal the IO layer
// to fall back to passthrough on the original bytes.
//
// task #107: ResponsesFormatter is special-cased to receive the per-stream
// SSEState so it can accumulate tool_call partial JSON across chunks and emit
// response.output_item.added / function_call_arguments.delta /
// function_call_arguments.done frames in the right order. Other formatters
// stay stateless.
func (w *SSETransformWriter) formatEvents(events []*model.StandardStreamEvent) (bytes.Buffer, bool) {
	var output bytes.Buffer
	formatter := w.converter.Formatter()

	if rf, ok := formatter.(*ResponsesFormatter); ok {
		for _, event := range events {
			formatted, err := rf.FormatEventWithState(event, &w.state.Responses)
			if err != nil {
				return output, true
			}
			if len(formatted) == 0 {
				continue
			}
			output.Write(formatted)
		}
		return output, false
	}

	for _, event := range events {
		w.prepareOpenAIClientEvent(event)
		formatted, err := formatter.FormatEvent(event)
		if err != nil {
			return output, true
		}
		if len(formatted) == 0 {
			continue
		}
		output.Write(formatted)
	}
	return output, false
}

func (w *SSETransformWriter) prepareOpenAIClientEvent(event *model.StandardStreamEvent) {
	if w == nil || event == nil || event.Done || w.converter == nil || w.converter.Formatter() == nil {
		return
	}
	if w.converter.Formatter().Name() != "openai" {
		return
	}
	if w.state.ClientID == "" {
		switch {
		case event.ID != "":
			w.state.ClientID = event.ID
		case w.state.LastID != "":
			w.state.ClientID = w.state.LastID
		case w.rc != nil && w.rc.ResponseID != "":
			w.state.ClientID = w.rc.ResponseID
		default:
			w.state.ClientID = syntheticOpenAIStreamID(w.rc)
		}
	}
	event.ID = w.state.ClientID

	if w.state.ClientModel == "" {
		switch {
		case event.Model != "":
			w.state.ClientModel = event.Model
		case w.state.LastModel != "":
			w.state.ClientModel = w.state.LastModel
		case w.rc != nil && w.rc.UpstreamModel != "":
			w.state.ClientModel = w.rc.UpstreamModel
		case w.rc != nil && w.rc.Model != "":
			w.state.ClientModel = w.rc.Model
		}
	}
	if w.state.ClientModel != "" {
		event.Model = w.state.ClientModel
	}
	w.prepareOpenAIToolCallDeltas(event)
}

func (w *SSETransformWriter) prepareOpenAIToolCallDeltas(event *model.StandardStreamEvent) {
	if w == nil || event == nil || len(event.ToolCallDeltas) == 0 {
		return
	}
	if w.state.OpenAIToolCallIDs == nil {
		w.state.OpenAIToolCallIDs = make(map[int]string)
	}
	for i := range event.ToolCallDeltas {
		tc := &event.ToolCallDeltas[i]
		firstLike := tc.Type != "" || tc.Function.Name != ""
		if tc.ID != "" {
			if w.state.OpenAIToolCallIDs[tc.Index] == "" {
				w.state.OpenAIToolCallIDs[tc.Index] = tc.ID
			}
			if firstLike {
				tc.ID = w.state.OpenAIToolCallIDs[tc.Index]
			}
			continue
		}
		if !firstLike {
			continue
		}
		id := w.state.OpenAIToolCallIDs[tc.Index]
		if id == "" {
			id = syntheticOpenAIToolCallID(w.state.ClientID, tc.Index)
			w.state.OpenAIToolCallIDs[tc.Index] = id
		}
		tc.ID = id
		if tc.Type == "" {
			tc.Type = "function"
		}
	}
}

func syntheticOpenAIStreamID(rc *model.RequestContext) string {
	if rc != nil {
		if rc.RequestID != "" {
			return "chatcmpl-gw-" + rc.RequestID
		}
		if rc.ClientRequestID != "" {
			return "chatcmpl-gw-" + rc.ClientRequestID
		}
	}
	return "chatcmpl-gw"
}

func syntheticOpenAIToolCallID(streamID string, index int) string {
	if streamID == "" {
		streamID = "stream"
	}
	return fmt.Sprintf("call_gw_%s_%d", streamID, index)
}

func shouldNormalizeStreamUsage(event *model.StandardStreamEvent) bool {
	if event == nil || event.Usage == nil || !event.Usage.HasValues() {
		return false
	}
	return event.NativeEventType != "message_start"
}

func shouldMarkSawUsage(event *model.StandardStreamEvent) bool {
	if event == nil || event.Usage == nil || !event.Usage.HasValues() {
		return false
	}
	switch event.NativeEventType {
	case "message_start":
		return false
	case "message_delta":
		return true
	}
	return event.Usage.TotalTokens > 0 ||
		event.Usage.OutputTokens > 0 ||
		event.Usage.CompletionTokens > 0 ||
		event.Usage.CacheHitTokens > 0 ||
		event.Usage.CacheWriteTokens > 0 ||
		event.Usage.PromptCacheHitTokens > 0 ||
		event.Usage.PromptCacheMissTokens > 0
}

func (w *SSETransformWriter) recordStreamFieldDispositions(events []*model.StandardStreamEvent) {
	if w == nil || w.rc == nil {
		return
	}
	for _, event := range events {
		if event == nil {
			continue
		}
		if event.TextDelta != "" {
			recordResponseStreamDisposition(w.rc, "$.choices[].delta.content", model.FieldActionExtracted, "sse_text_extraction")
		}
		if event.ReasoningDelta != "" {
			recordResponseStreamDisposition(w.rc, "$.choices[].delta.reasoning_content", model.FieldActionExtracted, "sse_reasoning_extraction")
		}
		if len(event.ToolCallDeltas) > 0 {
			recordResponseStreamDisposition(w.rc, "$.choices[].delta.tool_calls", model.FieldActionExtracted, "sse_tool_extraction")
		}
		if event.Usage != nil && event.Usage.HasValues() {
			recordResponseStreamDisposition(w.rc, "$.usage", model.FieldActionExtracted, "sse_usage_extraction")
		}
		if event.FinishReason != "" {
			recordResponseStreamDisposition(w.rc, "$.choices[].finish_reason", model.FieldActionExtracted, "sse_finish_reason_extraction")
		}
	}
}

func recordResponseStreamDisposition(rc *model.RequestContext, fieldPath, action, reason string) {
	if rc == nil {
		return
	}
	for i := range rc.FieldDispositions {
		d := rc.FieldDispositions[i]
		if d.Direction == model.FieldDirectionResponse &&
			d.FieldPath == fieldPath &&
			d.Action == action &&
			d.Reason == reason &&
			d.SourceStage == "upstream_response" &&
			d.TargetStage == "standard_stream_event" {
			return
		}
	}
	rc.RecordFieldDisposition(model.FieldDisposition{
		Direction:    model.FieldDirectionResponse,
		FieldPath:    fieldPath,
		Action:       action,
		Reason:       reason,
		SourceStage:  "upstream_response",
		TargetStage:  "standard_stream_event",
		ProtocolFrom: rc.EndpointApiType,
		ProtocolTo:   rc.InboundProtocol,
		ProviderID:   rc.ProviderID,
		RawBodyKind:  "upstream_response",
	})
}

// hasNativeResponsesEvent reports whether any event in the batch was produced
// by the OpenAIResponses upstream parser (NativeEventType is set with the
// "response." prefix). Used to switch the writer into byte-passthrough mode
// when both upstream and downstream are already speaking native /v1/responses.
func hasNativeResponsesEvent(events []*model.StandardStreamEvent) bool {
	for _, ev := range events {
		if ev == nil {
			continue
		}
		if strings.HasPrefix(ev.NativeEventType, "response.") {
			return true
		}
	}
	return false
}

// isNativeAnthropicSSEFrame reports whether the raw upstream frame already is
// an Anthropic Messages SSE lifecycle frame. Check the bytes before conversion:
// after Anthropic expansion, cross-protocol synthetic events have the same
// NativeEventType names and must still be formatted rather than bypassed.
func isNativeAnthropicSSEFrame(frame []byte) bool {
	for _, line := range bytes.Split(frame, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if bytes.HasPrefix(line, []byte("event:")) {
			if isAnthropicEventName(strings.TrimSpace(string(line[len("event:"):]))) {
				return true
			}
			continue
		}
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(line[len("data:"):])
		if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
			continue
		}
		var typed struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(payload, &typed) == nil && isAnthropicEventName(typed.Type) {
			return true
		}
	}
	return false
}

func isAnthropicEventName(name string) bool {
	switch name {
	case "message_start", "content_block_start", "content_block_delta",
		"content_block_stop", "message_delta", "message_stop", "ping", "error":
		return true
	default:
		return false
	}
}

// syncNativeResponsesPassthroughState updates ResponsesSSEState bookkeeping
// when upstream's terminal frames byte-pass through the formatter. Without
// this, InjectFinalCompletedIfNeeded would treat CompletedSent as false and
// synthesize a second response.completed frame after the stream ended,
// re-creating a flavor of the original double-envelope bug.
func syncNativeResponsesPassthroughState(events []*model.StandardStreamEvent, rs *ResponsesSSEState) {
	for _, ev := range events {
		if ev == nil {
			continue
		}
		switch ev.NativeEventType {
		case "response.completed", "response.failed", "response.incomplete":
			rs.CompletedSent = true
		}
	}
}

func cloneStreamEvent(src *model.StandardStreamEvent, mutate func(*model.StandardStreamEvent)) *model.StandardStreamEvent {
	if src == nil {
		return nil
	}
	dst := *src
	if src.ToolCallDeltas != nil {
		dst.ToolCallDeltas = append([]model.ToolCallDelta(nil), src.ToolCallDeltas...)
	}
	if src.CompletedToolCalls != nil {
		dst.CompletedToolCalls = append([]model.ToolCall(nil), src.CompletedToolCalls...)
	}
	if src.InvalidToolCalls != nil {
		dst.InvalidToolCalls = append([]model.InvalidToolCall(nil), src.InvalidToolCalls...)
	}
	if src.Usage != nil {
		usageCopy := *src.Usage
		dst.Usage = &usageCopy
	}
	if mutate != nil {
		mutate(&dst)
	}
	return &dst
}
