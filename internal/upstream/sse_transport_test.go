package upstream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/streaming"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/tokencount"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

// --- first_token_timeout tests (2026-10-15 early-flush contract; supersedes B-07) ---

// 2026-10-15 early-flush contract (replaces the B-07 lazy-headers lock):
// the gateway commits 200 + SSE headers to the client as soon as the
// upstream answers 2xx and starts keepalive injection immediately, so a
// downstream ALB/CF idle timer cannot cut the connection during a long
// upstream TTFB. A first-token watchdog fire after that point can no
// longer synthesize a 504 envelope — the stream ends as a classified
// first_token_timeout truncation. The 504 envelope survives only for
// "upstream never produced a 2xx" (RoundTrip failure / 4xx-5xx).
//
// Lock: when upstream sends headers but stalls before any `data:` line,
// (a) ttfbTimer fires after FirstTokenTimeoutMs;
// (b) Stream returns a non-success UpstreamResult with StatusCode=200
//     (upstream's actual status), Streamed=true, NoRetry=true;
// (c) rc.StreamEndReason = first_token_timeout;
// (d) the client received NO data frames.
func TestStream_FirstTokenTimeout_AfterUpstream2xx_TruncatesCommittedStream(t *testing.T) {
	// Slow upstream: sends 200 + headers immediately, then sleeps long
	// past the gateway's first-token deadline.
	released := make(chan struct{})
	defer close(released)
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-released // hold until test tears down
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:     30000,
		FirstTokenTimeoutMs: 200, // tight: should fire ~200ms after request start
	}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(30000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		UpstreamModel: "gpt-4o",
		APIKey:        "test",
	})

	result := transport.Stream(context.Background(), plan, rc, w)

	if result.Success {
		t.Fatal("expected non-success result on first-token timeout")
	}
	if result.StatusCode != http.StatusOK || !result.Streamed {
		t.Errorf("expected StatusCode=200 + Streamed (committed stream truncated), got status=%d streamed=%v", result.StatusCode, result.Streamed)
	}
	if !result.NoRetry {
		t.Errorf("expected NoRetry on first-token timeout (upstream may be generating)")
	}
	if rc.StreamEndReason != model.StreamEndFirstTokenTimeout {
		t.Errorf("expected StreamEndReason=first_token_timeout, got %q", rc.StreamEndReason)
	}
	if w.Code != http.StatusOK {
		// Headers are committed at upstream 2xx — the recorder must have
		// seen WriteHeader(200).
		t.Errorf("expected headers committed (w.Code=200) at upstream 2xx, got w.Code=%d", w.Code)
	}
	if strings.Contains(w.Body.String(), "data:") {
		t.Errorf("expected no data frames when timing out before first frame, got %d bytes: %q",
			w.Body.Len(), w.Body.String())
	}
}

// AUDIT-6a (2026-05-24): both ctx.DeadlineExceeded (StreamTimeout) AND
// the ttfbFired flag can be set when an upstream stalls long enough.
// ttfbFired distinguishes first-token timeout from generic upstream
// unavailable. Post-2026-10-15 the outcome is a first_token_timeout
// truncation of the committed 200 stream (not a 504 envelope) — verify the
// ttfb classification still wins even when other cancel signals arrive
// afterwards. Catches the regression where someone might "simplify" by
// collapsing the switch into a ctx.Err()-only check.
func TestStream_TTFBFiresEvenWhenStreamTimeoutAlsoExpires_ClassifiedFirstTokenTimeout(t *testing.T) {
	released := make(chan struct{})
	defer close(released)
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-released // hold until test tears down
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	// StreamTimeout and FirstTokenTimeout both small — but ttfb is smaller
	// so it should fire first. After cancel(), ctx.Err() will also become
	// non-nil. The switch on ttfbFired must still win over the generic
	// 503 fallback.
	transport := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:     500,
		FirstTokenTimeoutMs: 100,
	}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(5000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model: "gpt-4o", Stream: true,
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, UpstreamModel: "gpt-4o", APIKey: "test"})

	result := transport.Stream(context.Background(), plan, rc, w)

	if result.Success {
		t.Fatal("expected non-success when ttfb + StreamTimeout both expire")
	}
	if result.StatusCode != http.StatusOK {
		t.Errorf("expected 200 truncation on committed stream (ttfb classification wins), got %d", result.StatusCode)
	}
	if rc.StreamEndReason != model.StreamEndFirstTokenTimeout {
		t.Errorf("expected StreamEndReason=first_token_timeout, got %q", rc.StreamEndReason)
	}
	// Verify the ttfb code is set on rc, not a generic deadline error.
	if rc.FailureCode != "first_token_timeout" && rc.FailureCode != "stream_connect_failed" {
		// stream_connect_failed is acceptable when ttfb cancel propagates
		// before Do() returns; either way it must be a 504-class outcome
		// not the legacy 502 upstream_unavailable.
		t.Errorf("expected first_token_timeout or stream_connect_failed (504-class), got FailureCode=%q", rc.FailureCode)
	}
}

// Negative: normal stream with first byte arriving fast must still produce
// the 200 + SSE headers in the existing way. Locks against B-07 regression
// where we'd accidentally suppress headers on the happy path too.
func TestStream_FirstTokenTimeout_HappyPath_HeadersStillWritten(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:     30000,
		FirstTokenTimeoutMs: 5000,
	}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(30000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model: "gpt-4o", Stream: true,
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, UpstreamModel: "gpt-4o", APIKey: "test"})

	result := transport.Stream(context.Background(), plan, rc, w)

	if !result.Success {
		t.Fatalf("expected success on happy path, got error: %v", result.Error)
	}
	if w.Code != 200 {
		t.Errorf("expected 200 written to client, got w.Code=%d", w.Code)
	}
	if !strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") {
		t.Errorf("expected Content-Type=text/event-stream, got %q", w.Header().Get("Content-Type"))
	}
	if !strings.Contains(w.Body.String(), `"content":"hi"`) {
		t.Errorf("expected body to contain text content, got: %s", w.Body.String())
	}
}

// PR-1 (2026-05-24, streaming split): wiring streaming.StreamSink into
// TransportOptions must NOT change the bytes a client sees on the
// existing happy path. NoOpSink is the default value and MUST be
// drop-in equivalent to "no sink at all". This test runs the same
// happy-path scenario as TestStream_FirstTokenTimeout_HappyPath_
// HeadersStillWritten, but with Sink: streaming.NoOpSink{} explicitly
// set, and asserts byte-identical wire output. Any future Sink-aware
// branch that breaks the off path will fail this.
func TestStream_PR1_ExplicitNoOpSink_ByteIdenticalToDefault(t *testing.T) {
	upHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	})
	up := testutil.NewIPv4Server(t, upHandler)
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())

	makeRC := func() (*model.RequestContext, model.AttemptPlan) {
		rc := model.NewRequestContext(30000)
		rc.Stream = true
		rc.Std = &model.StandardRequest{
			Model: "gpt-4o", Stream: true,
			Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		}
		plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, UpstreamModel: "gpt-4o", APIKey: "test"})
		return rc, plan
	}

	// Run A: default options (Sink nil / unset).
	transportA := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:     30000,
		FirstTokenTimeoutMs: 5000,
	}, adapters)
	wA := httptest.NewRecorder()
	rcA, planA := makeRC()
	resultA := transportA.Stream(context.Background(), planA, rcA, wA)

	// Run B: explicit NoOpSink.
	transportB := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:     30000,
		FirstTokenTimeoutMs: 5000,
		Sink:                streaming.NoOpSink{},
	}, adapters)
	wB := httptest.NewRecorder()
	rcB, planB := makeRC()
	resultB := transportB.Stream(context.Background(), planB, rcB, wB)

	// Both must succeed.
	if !resultA.Success || !resultB.Success {
		t.Fatalf("both runs must succeed: A=%+v B=%+v", resultA, resultB)
	}
	// Status code parity.
	if wA.Code != wB.Code {
		t.Errorf("status code mismatch: nil sink=%d, NoOp sink=%d", wA.Code, wB.Code)
	}
	// Content-Type header parity.
	if wA.Header().Get("Content-Type") != wB.Header().Get("Content-Type") {
		t.Errorf("Content-Type mismatch: nil=%q NoOp=%q",
			wA.Header().Get("Content-Type"), wB.Header().Get("Content-Type"))
	}
	// Body byte parity — the load-bearing assertion. Any future Sink
	// branch that mutates output breaks this.
	if wA.Body.String() != wB.Body.String() {
		t.Errorf("wire body mismatch between nil sink and NoOpSink:\nnil:\n%s\n\nNoOp:\n%s",
			wA.Body.String(), wB.Body.String())
	}
}

// PR-2 (2026-05-24): with MemorySink wired as side-channel, the wire
// bytes the client sees MUST be byte-identical to the NoOpSink baseline.
// Side-channel must NOT mutate event bytes. This is the most important
// PR-2 invariant test — any future "sink writes also tee back to writer"
// regression fails here.
func TestSSETransport_WithMemorySink_BehaviorByteIdentical(t *testing.T) {
	upHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\" world\"}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":4,\"total_tokens\":7}}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	})
	up := testutil.NewIPv4Server(t, upHandler)
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())

	makeRC := func() (*model.RequestContext, model.AttemptPlan) {
		rc := model.NewRequestContext(30000)
		rc.Stream = true
		rc.Std = &model.StandardRequest{
			Model: "gpt-4o", Stream: true,
			Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		}
		plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, UpstreamModel: "gpt-4o", APIKey: "test"})
		return rc, plan
	}

	// Run A: baseline (NoOpSink).
	transportA := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:     30000,
		FirstTokenTimeoutMs: 5000,
		Sink:                streaming.NoOpSink{},
	}, adapters)
	wA := httptest.NewRecorder()
	rcA, planA := makeRC()
	resultA := transportA.Stream(context.Background(), planA, rcA, wA)

	// Run B: MemorySink wired.
	memSink := streaming.NewMemorySink(0) // default cap 10000
	transportB := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:     30000,
		FirstTokenTimeoutMs: 5000,
		Sink:                memSink,
	}, adapters)
	wB := httptest.NewRecorder()
	rcB, planB := makeRC()
	resultB := transportB.Stream(context.Background(), planB, rcB, wB)

	if !resultA.Success || !resultB.Success {
		t.Fatalf("both runs must succeed: A=%+v B=%+v", resultA, resultB)
	}
	// Byte parity — load-bearing.
	if wA.Body.String() != wB.Body.String() {
		t.Errorf("wire body mismatch (NoOp vs MemorySink):\nNoOp:\n%s\n\nMemSink:\n%s",
			wA.Body.String(), wB.Body.String())
	}
	if wA.Code != wB.Code {
		t.Errorf("status code mismatch: NoOp=%d MemSink=%d", wA.Code, wB.Code)
	}
	if wA.Header().Get("Content-Type") != wB.Header().Get("Content-Type") {
		t.Errorf("Content-Type mismatch: NoOp=%q MemSink=%q",
			wA.Header().Get("Content-Type"), wB.Header().Get("Content-Type"))
	}

	// Side-channel verification: MemorySink must have captured frames.
	// We don't pin the exact count (sse_transport may emit blank
	// separator lines etc.) — just verify SOMETHING was captured and
	// the captured bytes are a subset of what the client got.
	frames, _, _ := memSink.Snapshot()
	if len(frames) == 0 {
		t.Fatal("MemorySink captured zero frames; side-channel not wired")
	}
	// Concatenate captured frames and verify they appear in client bytes.
	var captured []byte
	for _, f := range frames {
		captured = append(captured, f.Body...)
	}
	if !strings.Contains(wB.Body.String(), "hello") {
		t.Fatal("client bytes missing 'hello' chunk")
	}
	if !strings.Contains(string(captured), "hello") {
		t.Errorf("MemorySink captured frames missing 'hello' chunk; got %q", captured)
	}
	if !strings.Contains(string(captured), "[DONE]") {
		t.Errorf("MemorySink missing [DONE] terminal frame; got %q", captured)
	}
}

// PR-2: UsageEvent fields (token counts / TTFB / disconnect_stage)
// must remain identical between NoOpSink baseline and MemorySink side-
// channel. Side-channel must not alter rc state — that would corrupt
// downstream UsageEvent emission.
func TestSSETransport_WithMemorySink_UsageEventIdentical(t *testing.T) {
	upHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"abc\"}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":22,\"total_tokens\":33}}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	})
	up := testutil.NewIPv4Server(t, upHandler)
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())

	runOnce := func(sink streaming.StreamSink) *model.RequestContext {
		transport := NewHTTPTransport(TransportOptions{
			StreamTimeoutMs: 30000, FirstTokenTimeoutMs: 5000,
			Sink: sink,
		}, adapters)
		w := httptest.NewRecorder()
		rc := model.NewRequestContext(30000)
		rc.Stream = true
		rc.Std = &model.StandardRequest{
			Model: "gpt-4o", Stream: true,
			Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		}
		plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, UpstreamModel: "gpt-4o", APIKey: "test"})
		transport.Stream(context.Background(), plan, rc, w)
		return rc
	}

	rcA := runOnce(streaming.NoOpSink{})
	rcB := runOnce(streaming.NewMemorySink(0))

	// Token counts must match upstream-reported values, identical across sinks.
	if rcA.InputTokens != rcB.InputTokens {
		t.Errorf("InputTokens: NoOp=%d MemSink=%d", rcA.InputTokens, rcB.InputTokens)
	}
	if rcA.OutputTokens != rcB.OutputTokens {
		t.Errorf("OutputTokens: NoOp=%d MemSink=%d", rcA.OutputTokens, rcB.OutputTokens)
	}
	if rcA.TotalTokens != rcB.TotalTokens {
		t.Errorf("TotalTokens: NoOp=%d MemSink=%d", rcA.TotalTokens, rcB.TotalTokens)
	}
	if rcA.TokenSource != rcB.TokenSource {
		t.Errorf("TokenSource: NoOp=%q MemSink=%q", rcA.TokenSource, rcB.TokenSource)
	}
	if rcA.FinishReason != rcB.FinishReason {
		t.Errorf("FinishReason: NoOp=%q MemSink=%q", rcA.FinishReason, rcB.FinishReason)
	}
	if rcA.StreamEndReason != rcB.StreamEndReason {
		t.Errorf("StreamEndReason: NoOp=%q MemSink=%q", rcA.StreamEndReason, rcB.StreamEndReason)
	}
	// Pin the actual values: upstream reported 11/22/33, both must reflect.
	if rcB.InputTokens != 11 || rcB.OutputTokens != 22 || rcB.TotalTokens != 33 {
		t.Errorf("MemSink run lost upstream usage: got %d/%d/%d want 11/22/33",
			rcB.InputTokens, rcB.OutputTokens, rcB.TotalTokens)
	}
}

// PR-2: sink panic MUST NOT break delivery (R13 side-channel safety).
// Inject a panicking sink and verify the client still receives all
// bytes that NoOpSink would have delivered.
func TestSSETransport_SinkPanic_DoesNotBreakDelivery(t *testing.T) {
	upHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	})
	up := testutil.NewIPv4Server(t, upHandler)
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs: 30000, FirstTokenTimeoutMs: 5000,
		Sink: panickingSink{},
	}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(30000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model: "gpt-4o", Stream: true,
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, UpstreamModel: "gpt-4o", APIKey: "test"})

	// Must not panic propagate to caller.
	result := transport.Stream(context.Background(), plan, rc, w)
	if !result.Success {
		t.Fatalf("delivery must succeed despite sink panic; got %+v", result)
	}
	// Client still got all bytes.
	if !strings.Contains(w.Body.String(), `"content":"ok"`) {
		t.Errorf("client missing content chunk despite sink panic: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "[DONE]") {
		t.Errorf("client missing [DONE]: %s", w.Body.String())
	}
}

// panickingSink panics on every AppendFrame. Used to verify the
// side-channel defer/recover protects main delivery (R13).
type panickingSink struct{}

func (panickingSink) AppendFrame(_ context.Context, _ streaming.FrameKind, _ []byte) (streaming.FrameEntry, error) {
	panic("simulated sink failure")
}
func (panickingSink) Finalize(_ context.Context, _ streaming.TerminalState, _ streaming.GenerationEndReason) error {
	return nil
}

// --- production stream parser usage tests ---

func TestSelectStreamParser_OpenAIUsage(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)
	selectStreamParser(bindingspec.OutboundOpenAI)(data, rc)
	if rc.InputTokens != 10 || rc.OutputTokens != 20 || rc.TotalTokens != 30 {
		t.Errorf("OpenAI: got input=%d output=%d total=%d, want 10/20/30", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

// TestSelectStreamParser_OpenAIChatCompletionsFinalChunk pins the OpenAI SSE
// final chunk with stream_options.include_usage=true. Wire shape: prompt_tokens
// / completion_tokens / total_tokens + prompt_tokens_details.cached_tokens.
// No top-level cache_hit_tokens (that's a gateway-internal canonical key).
// Source: platform.openai.com/docs/api-reference/chat — stream_options.
func TestSelectStreamParser_OpenAIChatCompletionsFinalChunk(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150,"prompt_tokens_details":{"cached_tokens":40}}}`)
	selectStreamParser(bindingspec.OutboundOpenAI)(data, rc)
	if rc.InputTokens != 100 || rc.OutputTokens != 50 || rc.TotalTokens != 150 {
		t.Fatalf("OpenAI: got input=%d output=%d total=%d, want 100/50/150", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if got := rc.TokenExtra("cached_tokens"); got != 40 {
		t.Fatalf("OpenAI: cached_tokens=%d, want 40", got)
	}
	if rc.TokenSource != "provider" {
		t.Fatalf("OpenAI: expected TokenSource=provider, got %q", rc.TokenSource)
	}
}

// TestSelectStreamParser_DeepSeekFinalChunk pins DeepSeek's OpenAI-compat
// extension: prompt_cache_hit_tokens / prompt_cache_miss_tokens at usage top level.
// Source: api-docs.deepseek.com — caching guide.
func TestSelectStreamParser_DeepSeekFinalChunk(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":30,"total_tokens":130,"prompt_cache_hit_tokens":70,"prompt_cache_miss_tokens":30}}`)
	selectStreamParser(bindingspec.OutboundOpenAI)(data, rc)
	if rc.InputTokens != 100 || rc.OutputTokens != 30 || rc.TotalTokens != 130 {
		t.Fatalf("DeepSeek: got input=%d output=%d total=%d, want 100/30/130", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if got := rc.TokenExtra("prompt_cache_miss_tokens"); got != 30 {
		t.Fatalf("DeepSeek: got prompt_cache_miss_tokens=%d, want 30 (pass-through)", got)
	}
	if got := rc.TokenExtra("prompt_cache_hit_tokens"); got != 70 {
		t.Fatalf("DeepSeek: got prompt_cache_hit_tokens=%d, want 70 (pass-through)", got)
	}
}

func TestSelectStreamParser_OpenAIZeroTotalNoEffect(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"choices":[],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`)
	selectStreamParser(bindingspec.OutboundOpenAI)(data, rc)
	if rc.TotalTokens != 0 {
		t.Errorf("expected no write for zero-total OpenAI usage")
	}
}

func TestSelectStreamParser_AnthropicMessageStartSetsInput(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"type":"message_start","message":{"id":"m1","usage":{"input_tokens":25,"cache_creation_input_tokens":4,"cache_read_input_tokens":6}}}`)
	selectStreamParser(bindingspec.OutboundAnthropic)(data, rc)
	// task #102: rc.InputTokens 滚动加合 = fresh(25) + cache_creation(4) + cache_read(6) = 35
	if rc.InputTokens != 35 {
		t.Errorf("Anthropic message_start: got InputTokens=%d, want 35 (rolled-up)", rc.InputTokens)
	}
	if got := rc.TokenExtra("cache_creation_input_tokens"); got != 4 {
		t.Errorf("Anthropic message_start: got cache_creation_input_tokens=%d, want 4", got)
	}
	if got := rc.TokenExtra("cache_read_input_tokens"); got != 6 {
		t.Errorf("Anthropic message_start: got cache_read_input_tokens=%d, want 6", got)
	}
	if rc.TotalTokens != 0 {
		t.Errorf("Anthropic message_start: TotalTokens should stay 0, got %d", rc.TotalTokens)
	}
	// P3-1 (2026-05-25): message_start MUST NOT set TokenSource. The
	// audit (C5) suspected this code path was setting TokenSource="provider"
	// before message_delta arrived, leaving stream-cut requests with a
	// provider-claim and an estimated output. Pin the actual semantics:
	// TokenSource stays empty until message_delta sets it (or the fallback
	// fires and sets "estimated").
	if rc.TokenSource != "" {
		t.Errorf("Anthropic message_start MUST NOT set TokenSource (waits for message_delta); got %q",
			rc.TokenSource)
	}
}

// When Anthropic message_start arrives (real input_tokens) but the stream is
// cut before message_delta, applyStreamedTokenFallback preserves input and
// estimates output. With only char counts (no retained text) the last-resort
// path is still token_source=estimated; with SSEOutputText it prefers
// estimated (byte/4).
func TestApplyStreamedTokenFallback_AfterMessageStart_MarksEstimated(t *testing.T) {
	rc := &model.RequestContext{
		InputTokens:    25, // provider-real from message_start
		SSEOutputChars: 400,
		BodySize:       100,
	}
	applyStreamedTokenFallback(rc)

	if rc.TokenSource != "estimated" {
		t.Errorf("after stream cut without text: TokenSource = %q, want \"estimated\"",
			rc.TokenSource)
	}
	if rc.InputTokens != 25 {
		t.Errorf("InputTokens should be preserved from message_start; got %d", rc.InputTokens)
	}
	if rc.OutputTokens != 100 { // 400 chars / 4
		t.Errorf("OutputTokens should be estimated from SSEOutputChars/4; got %d", rc.OutputTokens)
	}
	if rc.TotalTokens != 125 {
		t.Errorf("TotalTokens = %d, want 125 (25 real + 100 estimated)", rc.TotalTokens)
	}
	if rc.DisconnectStage != "stream_mid" {
		t.Errorf("DisconnectStage = %q, want stream_mid (SSEOutputChars>0)", rc.DisconnectStage)
	}
	if rc.InputTokenSource != "provider" {
		t.Errorf("InputTokenSource = %q, want provider (message_start input)", rc.InputTokenSource)
	}
}

func TestApplyStreamedTokenFallback_AnthropicCacheGrossKeepsProviderInput(t *testing.T) {
	// Cache hit: rc.InputTokens is gross (fresh+cache), snapshot.InputTokens
	// is fresh-only. The equality check against snapshot must not relabel
	// the prompt as estimated.
	rc := &model.RequestContext{
		InputTokens: 35,
		SSEOutputChars: 80,
		ProviderUsage: &model.ProviderUsageSnapshot{
			InputTokensReported: true,
			InputTokens:         25,
			PromptTokens:        35,
		},
	}
	applyStreamedTokenFallback(rc)
	if rc.InputTokens != 35 || rc.InputTokenSource != "provider" {
		t.Fatalf("cache-gross input tokens=%d source=%q, want 35/provider",
			rc.InputTokens, rc.InputTokenSource)
	}
}

func TestApplyStreamedTokenFallback_WithSSEOutputText_MarksEstimated(t *testing.T) {
	text := "hello world from truncated stream output text"
	rc := &model.RequestContext{
		Model:          "gpt-4o",
		InputTokens:    25,
		SSEOutputText:  []byte(text),
		SSEOutputChars: utf8.RuneCountInString(text),
		BodySize:       100,
	}
	applyStreamedTokenFallback(rc)
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, want estimated (byte/4)", rc.TokenSource)
	}
	if rc.InputTokens != 25 {
		t.Fatalf("InputTokens=%d, want preserved 25", rc.InputTokens)
	}
	wantOut := len(text) / 4
	if wantOut < 1 {
		wantOut = 1
	}
	if rc.OutputTokens != wantOut || rc.TotalTokens != rc.InputTokens+rc.OutputTokens {
		t.Fatalf("tokens in=%d out=%d total=%d, want out=%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens, wantOut)
	}
	if rc.DisconnectStage != "stream_mid" {
		t.Fatalf("DisconnectStage=%q, want stream_mid", rc.DisconnectStage)
	}
}

// new-api port (2026-10-15): streamed tool-call fragments dedupe into one
// call each (choice index + tool index + name); argument continuation frames
// with the same index and empty name must not inflate the count.
func TestParseOpenAIStreamChunk_ToolCallFragmentsCountedOnce(t *testing.T) {
	rc := &model.RequestContext{Model: "gpt-4o"}
	frames := []string{
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"get_weather","arguments":"{\"ci"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"","arguments":"ty\":\"SF\"}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"name":"search","arguments":"{}"}}]}}]}`,
		// Replayed first fragment after the argument continued — still one call.
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"get_weather","arguments":""}}]}}]}`,
	}
	for _, f := range frames {
		parseOpenAIStreamChunk([]byte(f), rc)
	}
	if rc.SSEToolCallCount != 2 {
		t.Fatalf("SSEToolCallCount=%d, want 2 (get_weather + search; fragments dedupe)", rc.SSEToolCallCount)
	}
}

// new-api port (2026-10-15): the fallback output estimate adds 7 tokens per
// streamed tool call — the arguments text is inside SSEOutputText already,
// the +7 covers per-call framing (name/index) the text estimate cannot see.
func TestApplyStreamedTokenFallback_ToolCallOverheadAdded(t *testing.T) {
	text := "hello world from truncated stream output text"
	rc := &model.RequestContext{
		Model:            "gpt-4o",
		InputTokens:      25,
		SSEOutputText:    []byte(text),
		SSEOutputChars:   utf8.RuneCountInString(text),
		SSEToolCallCount: 3,
		BodySize:         100,
	}
	applyStreamedTokenFallback(rc)

	base := tokencount.EstimateSampled("gpt-4o", text, rc.SSEOutputChars)
	if floor := tokencount.ByteEstimate(len(text)); floor > base {
		base = floor
	}
	wantOut := base + 3*7
	if rc.OutputTokens != wantOut {
		t.Fatalf("OutputTokens=%d, want %d (text estimate %d + 3 tool calls × 7)", rc.OutputTokens, wantOut, base)
	}
}

// M3: the retained streamed-text sample is capped at 64KiB per request so a
// fleet of long SSE streams cannot pin 256KiB×concurrency on pod memory, and
// the O(len) string concatenation cost stays bounded (≈16× fewer copied
// bytes at the cap).
func TestAppendSSEOutputText_CapSixtyFourKiB(t *testing.T) {
	rc := &model.RequestContext{}
	appendSSEOutputText(rc, strings.Repeat("x", 100*1024))
	if len(rc.SSEOutputText) > 64*1024 {
		t.Fatalf("SSEOutputText retained %d bytes; want <= 64KiB cap", len(rc.SSEOutputText))
	}
	if !utf8.Valid(rc.SSEOutputText) {
		t.Fatal("truncated sample must stay valid UTF-8")
	}
}

// M3: when the retained text sample hit its cap but the stream ran longer,
// the byte/4 estimate must use the FULL rune count rather than the truncated
// sample length — otherwise multi-hundred-KiB outputs settle at 16K tokens.
func TestApplyStreamedTokenFallback_TruncatedSampleUsesFullCharCount(t *testing.T) {
	rc := &model.RequestContext{
		InputTokens:    25,
		SSEOutputText:  []byte(strings.Repeat("x", 64*1024)), // capped sample
		SSEOutputChars: 200000,                               // full stream, ASCII
	}
	applyStreamedTokenFallback(rc)
	if want := 200000 / 4; rc.OutputTokens != want {
		t.Fatalf("OutputTokens=%d, want %d (full chars/4, not truncated-sample byte/4)", rc.OutputTokens, want)
	}
}

// task #102: message_delta 携带的 cache 字段不应破坏 fresh 部分。模拟 message_start
// 已经把 InputTokens 滚动加合（35 = fresh 25 + cache 4 + cache 6），
// 此时 message_delta 又重复发了一次 cache（与 message_start 一致），
// production parser 应该反推出 fresh=25，再用 message_delta 的 cache 重新加合。
func TestSelectStreamParser_AnthropicMessageDeltaPreservesFresh(t *testing.T) {
	rc := &model.RequestContext{}
	parser := selectStreamParser(bindingspec.OutboundAnthropic)
	parser([]byte(`{"type":"message_start","message":{"usage":{"input_tokens":25,"cache_creation_input_tokens":4,"cache_read_input_tokens":6}}}`), rc)
	data := []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":40,"cache_creation_input_tokens":4,"cache_read_input_tokens":6}}`)
	parser(data, rc)
	if rc.OutputTokens != 40 {
		t.Errorf("Anthropic message_delta: got OutputTokens=%d, want 40", rc.OutputTokens)
	}
	if rc.InputTokens != 35 {
		t.Errorf("Anthropic message_delta: got InputTokens=%d, want 35 (preserved rollup)", rc.InputTokens)
	}
	if rc.TotalTokens != 75 {
		t.Errorf("Anthropic message_delta: got TotalTokens=%d, want 75 (35+40)", rc.TotalTokens)
	}
	if rc.TokenSource != "provider" {
		t.Errorf("Anthropic message_delta: TokenSource=%q, want 'provider'", rc.TokenSource)
	}
}

func TestSelectStreamParser_AnthropicIsolatedDeltaWithoutInputPresenceStaysIncomplete(t *testing.T) {
	rc := &model.RequestContext{InputTokens: 25}
	data := []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":40}}`)
	selectStreamParser(bindingspec.OutboundAnthropic)(data, rc)
	if rc.OutputTokens != 40 {
		t.Errorf("Anthropic message_delta: got OutputTokens=%d, want 40", rc.OutputTokens)
	}
	if rc.TotalTokens != 0 || rc.TokenSource != "" {
		t.Errorf("Anthropic message_delta without input presence: total=%d source=%q, want incomplete", rc.TotalTokens, rc.TokenSource)
	}
	if rc.ProviderUsage == nil || rc.ProviderUsage.InputTokensReported || rc.ProviderUsage.ProviderUsageComplete {
		t.Fatalf("Anthropic isolated delta snapshot=%+v, want missing input presence", rc.ProviderUsage)
	}
}

func TestSelectStreamParser_GeminiUsage(t *testing.T) {
	rc := &model.RequestContext{}
	// finishReason makes this the terminal chunk; only terminal
	// usageMetadata mints provider authority (mid-chunk cumulative
	// totals stay non-authoritative).
	data := []byte(`{"candidates":[{"content":{"parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":12,"totalTokenCount":20}}`)
	selectStreamParser(bindingspec.OutboundGemini)(data, rc)
	if rc.InputTokens != 8 || rc.OutputTokens != 12 || rc.TotalTokens != 20 {
		t.Errorf("Gemini: got input=%d output=%d total=%d, want 8/12/20", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

func TestSelectStreamParser_GeminiZeroTotalNoEffect(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"usageMetadata":{"promptTokenCount":0,"candidatesTokenCount":0,"totalTokenCount":0}}`)
	selectStreamParser(bindingspec.OutboundGemini)(data, rc)
	if rc.TotalTokens != 0 {
		t.Errorf("expected no write for zero Gemini usageMetadata")
	}
}

func TestSelectStreamParser_OpenAINoUsageNoEffect(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"choices":[{"delta":{"content":"hello"}}]}`)
	selectStreamParser(bindingspec.OutboundOpenAI)(data, rc)
	if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 {
		t.Errorf("expected no change for chunk without usage")
	}
}

func TestReadSSEEvent_ReadsWholeBlock(t *testing.T) {
	reader := bufio.NewReader(strings.NewReader("event: message_start\ndata: {\"type\":\"message_start\"}\n\n"))
	event, err := readSSEEvent(reader, 0) // cap disabled
	if err != nil {
		t.Fatalf("readSSEEvent failed: %v", err)
	}
	if string(event) != "event: message_start\ndata: {\"type\":\"message_start\"}\n\n" {
		t.Fatalf("unexpected event block: %q", string(event))
	}
	_, err = readSSEEvent(reader, 0)
	if err != io.EOF {
		t.Fatalf("expected EOF after event, got %v", err)
	}
}

func TestExtractSSEDataPayload_Multiline(t *testing.T) {
	event := []byte("event: message_delta\ndata: {\"hello\":\ndata: \"world\"}\n\n")
	payload, ok := extractSSEDataPayload(event)
	if !ok {
		t.Fatal("expected payload")
	}
	if string(payload) != "{\"hello\":\n\"world\"}" {
		t.Fatalf("unexpected payload: %q", string(payload))
	}
}

// --- deltaTextLen tests ---

func TestDeltaTextLen_OpenAI(t *testing.T) {
	data := []byte(`{"choices":[{"delta":{"content":"hello"}}]}`)
	n := deltaTextLen(data)
	if n != 5 {
		t.Errorf("expected 5 chars for 'hello', got %d", n)
	}
}

func TestDeltaTextLen_OpenAI_ReasoningContent(t *testing.T) {
	data := []byte(`{"choices":[{"delta":{"reasoning_content":"step"}}]}`)
	n := deltaTextLen(data)
	if n != 4 {
		t.Errorf("expected 4 chars for reasoning_content, got %d", n)
	}
}

func TestDeltaTextLen_OpenAI_Empty(t *testing.T) {
	data := []byte(`{"choices":[{"delta":{"content":""}}]}`)
	if deltaTextLen(data) != 0 {
		t.Error("expected 0 for empty content")
	}
}

func TestDeltaTextLen_Anthropic(t *testing.T) {
	data := []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"world"}}`)
	n := deltaTextLen(data)
	if n != 5 {
		t.Errorf("expected 5 chars for 'world', got %d", n)
	}
}

func TestDeltaTextLen_Anthropic_Thinking(t *testing.T) {
	data := []byte(`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"ponder"}}`)
	n := deltaTextLen(data)
	if n != 6 {
		t.Errorf("expected 6 chars for thinking delta, got %d", n)
	}
}

func TestDeltaTextLen_Gemini(t *testing.T) {
	data := []byte(`{"candidates":[{"content":{"parts":[{"text":"hi there"}],"role":"model"}}]}`)
	n := deltaTextLen(data)
	if n != 8 {
		t.Errorf("expected 8 chars for 'hi there', got %d", n)
	}
}

func TestDeltaTextLen_Chinese(t *testing.T) {
	data := []byte(`{"choices":[{"delta":{"content":"你好世界"}}]}`)
	n := deltaTextLen(data)
	if n != 4 {
		t.Errorf("expected 4 Chinese chars (runes), got %d", n)
	}
}

func TestDeltaTextLen_NoContent(t *testing.T) {
	data := []byte(`{"type":"message_start","message":{"usage":{"input_tokens":25}}}`)
	if deltaTextLen(data) != 0 {
		t.Error("expected 0 for event without text content")
	}
}

// --- Additional production parser tests ---

func TestSelectStreamParser_AnthropicTwoEventSequence(t *testing.T) {
	rc := &model.RequestContext{}
	parser := selectStreamParser(bindingspec.OutboundAnthropic)
	parser([]byte(`{"type":"message_start","message":{"usage":{"input_tokens":25}}}`), rc)
	parser([]byte(`{"type":"message_delta","usage":{"output_tokens":40}}`), rc)
	if rc.InputTokens != 25 || rc.OutputTokens != 40 || rc.TotalTokens != 65 {
		t.Errorf("two-event sequence: got %d/%d/%d, want 25/40/65",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

// --- Additional deltaTextLen tests ---

func TestDeltaTextLen_OpenAI_MultipleChoices(t *testing.T) {
	data := []byte(`{"choices":[{"delta":{"content":"hi"}},{"delta":{"content":"!"}}]}`)
	n := deltaTextLen(data)
	if n != 3 { // "hi" (2) + "!" (1)
		t.Errorf("expected 3 chars for two choices, got %d", n)
	}
}

func TestDeltaTextLen_Gemini_MultipleParts(t *testing.T) {
	data := []byte(`{"candidates":[{"content":{"parts":[{"text":"foo"},{"text":"bar"}]}}]}`)
	n := deltaTextLen(data)
	if n != 6 { // "foo" (3) + "bar" (3)
		t.Errorf("expected 6 chars for two parts, got %d", n)
	}
}

// --- Stream char-count fallback integration tests ---

// TestStream_CharCountFallback_WhenNoUsage verifies that SSEOutputChars is accumulated
// and TotalTokens is estimated from chars when the provider doesn't return usage.
func TestStream_CharCountFallback_WhenNoUsage(t *testing.T) {
	// Upstream returns OpenAI-format SSE chunks with content but NO usage field
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		// Each chunk has "hello" = 5 chars; 3 chunks = 15 chars total
		for range 3 {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
			flusher.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{StreamTimeoutMs: 5000}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(5000)
	rc.Stream = true
	rc.BodySize = 40 // simulate body size → InputTokens = 40/4 = 10
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}

	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		UpstreamModel: "gpt-4o",
		APIKey:        "test",
	})

	result := transport.Stream(context.Background(), plan, rc, w)

	if !result.Success {
		t.Fatalf("expected success, got error: %v", result.Error)
	}
	// 3 chunks × 5 chars = 15 SSEOutputChars → OutputTokens = 15/4 = 3 (min 1)
	if rc.OutputTokens == 0 {
		t.Error("expected OutputTokens estimated from SSEOutputChars fallback, got 0")
	}
	if rc.TotalTokens == 0 {
		t.Error("expected TotalTokens set by fallback, got 0")
	}
}

func TestStream_AnthropicEventBlocks_PreserveFinishReason(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude\",\"usage\":{\"input_tokens\":12}}}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterRequest("anthropic", chat.NewAnthropic())
	adapters.RegisterResponse("anthropic", chat.NewAnthropic())
	transport := NewHTTPTransport(TransportOptions{StreamTimeoutMs: 5000}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(5000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model:    "claude",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}

	plan := withAnthropicOutboundSpec(model.AttemptPlan{
		ProviderID:    "anthropic",
		BaseURL:       up.URL,
		UpstreamModel: "claude",
		APIKey:        "test",
	})

	result := transport.Stream(context.Background(), plan, rc, w)
	if !result.Success {
		t.Fatalf("expected success, got %v", result.Error)
	}
	if rc.FinishReason != "stop" {
		t.Fatalf("expected finish reason stop, got %q", rc.FinishReason)
	}
	if rc.InputTokens != 12 || rc.OutputTokens != 4 || rc.TotalTokens != 16 {
		t.Fatalf("expected provider usage 12/4/16, got %d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if !bytes.Contains(w.Body.Bytes(), []byte("message_stop")) {
		t.Fatalf("expected full anthropic event block passthrough, got %q", w.Body.String())
	}
}

func TestStream_AnthropicEventOnlyMessageStopAlertsMissingTerminalUsage(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("upstream response writer does not implement http.Flusher")
			return
		}
		if _, err := io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":12}}}\n\n"); err != nil {
			t.Errorf("write message_start: %v", err)
			return
		}
		flusher.Flush()
		if _, err := io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n"); err != nil {
			t.Errorf("write content_block_delta: %v", err)
			return
		}
		flusher.Flush()
		if _, err := io.WriteString(w, "event: message_stop\n\n"); err != nil {
			t.Errorf("write message_stop: %v", err)
			return
		}
		flusher.Flush()
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("anthropic", chat.NewAnthropic())
	adapters.RegisterResponse("anthropic", chat.NewAnthropic())
	transport := NewHTTPTransport(TransportOptions{StreamTimeoutMs: 5000}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(5000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model:    "claude",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	plan := withAnthropicOutboundSpec(model.AttemptPlan{
		ProviderID:    "anthropic",
		BaseURL:       up.URL,
		UpstreamModel: "claude",
		APIKey:        "test",
	})

	result := transport.Stream(context.Background(), plan, rc, w)
	if !result.Success {
		t.Fatalf("expected success, got %v", result.Error)
	}
	if !rc.SSETerminalFrameSeen {
		t.Fatal("event-only message_stop must mark the logical Anthropic terminal frame")
	}
	if !hasSSEUsageAlert(rc, "total_tokens", "terminal_usage_missing") {
		t.Fatalf("EventAlerts=%+v, normal message_stop without terminal usage must be critical missing usage", rc.EventAlerts)
	}
	if hasSSEUsageAlert(rc, "total_tokens", "terminal_usage_disconnected") {
		t.Fatalf("EventAlerts=%+v, a received message_stop must not be classified as disconnected", rc.EventAlerts)
	}
}

// TestApplyStreamedTokenFallback_NoOutputChars tests scenario B:
// LLM accepted the request but no body content was received (e.g. context cancelled
// during blocking scanner.Scan()). Input must be estimated from BodySize; output = 0.
func TestApplyStreamedTokenFallback_NoOutputChars(t *testing.T) {
	rc := &model.RequestContext{BodySize: 80}
	applyStreamedTokenFallback(rc)

	if rc.InputTokens == 0 {
		t.Error("expected InputTokens estimated from BodySize")
	}
	if rc.OutputTokens != 0 {
		t.Errorf("expected OutputTokens=0 when SSEOutputChars=0, got %d", rc.OutputTokens)
	}
	if rc.TotalTokens != rc.InputTokens {
		t.Errorf("expected TotalTokens == InputTokens, got total=%d input=%d", rc.TotalTokens, rc.InputTokens)
	}
}

// TestApplyStreamedTokenFallback_WithOutputChars tests scenario C:
// Partial content received before disconnect — both input and output estimated.
func TestApplyStreamedTokenFallback_WithOutputChars(t *testing.T) {
	rc := &model.RequestContext{
		BodySize:       80,
		SSEOutputChars: 20, // 20 chars → OutputTokens = 20/4 = 5
	}
	applyStreamedTokenFallback(rc)

	if rc.OutputTokens == 0 {
		t.Error("expected OutputTokens estimated from SSEOutputChars")
	}
	if rc.InputTokens == 0 {
		t.Error("expected InputTokens estimated from BodySize")
	}
	if rc.TotalTokens != rc.InputTokens+rc.OutputTokens {
		t.Errorf("expected TotalTokens = %d+%d, got %d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

// TestApplyStreamedTokenFallback_RealTokensNotOverwritten verifies that real usage
// (already set by provider) is never overwritten by the fallback.
func TestApplyStreamedTokenFallback_RealTokensNotOverwritten(t *testing.T) {
	rc := &model.RequestContext{
		InputTokens:    10,
		OutputTokens:   20,
		TotalTokens:    30,
		SSEOutputChars: 999, // would produce a different estimate
	}
	applyStreamedTokenFallback(rc)

	if rc.TotalTokens != 30 || rc.InputTokens != 10 || rc.OutputTokens != 20 {
		t.Errorf("real tokens must not be overwritten: got %d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

// TestApplyStreamedTokenFallback_AnthropicPartialStream: message_start received
// (InputTokens set) but message_delta not yet received (OutputTokens=0, TotalTokens=0).
// Partial content chunks were received (SSEOutputChars>0). Should estimate output.
func TestApplyStreamedTokenFallback_AnthropicPartialStream(t *testing.T) {
	rc := &model.RequestContext{
		InputTokens:    25, // set by message_start
		SSEOutputChars: 40, // content_block_delta chunks accumulated
	}
	applyStreamedTokenFallback(rc)

	if rc.OutputTokens == 0 {
		t.Error("expected OutputTokens estimated from SSEOutputChars")
	}
	if rc.InputTokens != 25 {
		t.Error("InputTokens from message_start must not be overwritten")
	}
	if rc.TotalTokens != 25+rc.OutputTokens {
		t.Errorf("TotalTokens mismatch: want %d, got %d", 25+rc.OutputTokens, rc.TotalTokens)
	}
}

// TestApplyStreamedTokenFallback_InputFromStdMessages verifies that when Std.Messages
// is available, input tokens are estimated from message content bytes (not BodySize).
func TestApplyStreamedTokenFallback_InputFromStdMessages(t *testing.T) {
	rc := &model.RequestContext{
		Std: &model.StandardRequest{
			Messages: []model.StandardMessage{
				{Role: "user", Content: json.RawMessage(`"hello world"`)}, // 13 bytes → 3 tokens
			},
		},
		// BodySize intentionally 0 — must use Std path, not BodySize path
	}
	applyStreamedTokenFallback(rc)

	if rc.InputTokens == 0 {
		t.Error("expected InputTokens estimated from Std.Messages, got 0")
	}
	if rc.TotalTokens != rc.InputTokens {
		t.Errorf("expected TotalTokens == InputTokens (no output), got total=%d input=%d", rc.TotalTokens, rc.InputTokens)
	}
	if rc.OutputTokens != 0 {
		t.Errorf("expected OutputTokens=0 (SSEOutputChars=0), got %d", rc.OutputTokens)
	}
}

// TestStream_Disconnect_MidStream_ChargesPartialOutput verifies that when a write
// to the client fails mid-stream, the already-accumulated output chars are settled.
func TestStream_Disconnect_MidStream_ChargesPartialOutput(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for range 4 {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
			flusher.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{StreamTimeoutMs: 5000}, adapters)

	// failWriter fails the write after receiving N data lines
	fw := &failAfterNWriter{inner: httptest.NewRecorder(), failAfter: 2}
	rc := model.NewRequestContext(5000)
	rc.Stream = true
	rc.BodySize = 40
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID: "openai", BaseURL: up.URL, UpstreamModel: "gpt-4o", APIKey: "test",
	})

	transport.Stream(context.Background(), plan, rc, fw)

	if rc.OutputTokens == 0 {
		t.Error("scenario C: expected partial output tokens estimated from accumulated SSEOutputChars")
	}
	if rc.TotalTokens == 0 {
		t.Error("scenario C: expected TotalTokens > 0 for billing")
	}
}

// failAfterNWriter returns an error on Write after N successful writes.
type failAfterNWriter struct {
	inner     http.ResponseWriter
	failAfter int
	count     int
}

func (w *failAfterNWriter) Header() http.Header  { return w.inner.Header() }
func (w *failAfterNWriter) WriteHeader(code int) { w.inner.WriteHeader(code) }
func (w *failAfterNWriter) Flush() {
	if f, ok := w.inner.(http.Flusher); ok {
		f.Flush()
	}
}
func (w *failAfterNWriter) Write(p []byte) (int, error) {
	w.count++
	if w.count > w.failAfter {
		return 0, fmt.Errorf("client disconnected")
	}
	return w.inner.Write(p)
}

// Task 4 tests

func TestSelectStreamParser_OpenAISetsTokenSourceProvider(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)
	selectStreamParser(bindingspec.OutboundOpenAI)(data, rc)
	if rc.TokenSource != "provider" {
		t.Errorf("expected TokenSource=provider after real usage, got %q", rc.TokenSource)
	}
}

func TestSelectStreamParser_GeminiSetsTokenSourceProvider(t *testing.T) {
	rc := &model.RequestContext{}
	// Terminal frame: usage + finishReason on the same chunk.
	data := []byte(`{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":12,"totalTokenCount":20}}`)
	selectStreamParser(bindingspec.OutboundGemini)(data, rc)
	if rc.TokenSource != "provider" {
		t.Errorf("expected TokenSource=provider after Gemini usage, got %q", rc.TokenSource)
	}
}

func TestApplyStreamedTokenFallback_SetsTokenSource_Estimated(t *testing.T) {
	rc := &model.RequestContext{BodySize: 80}
	applyStreamedTokenFallback(rc)
	if rc.TokenSource != "estimated" {
		t.Errorf("expected TokenSource=estimated from fallback, got %q", rc.TokenSource)
	}
}

func TestApplyStreamedTokenFallback_SetsDisconnectStage_StreamStart_WhenNoChars(t *testing.T) {
	rc := &model.RequestContext{BodySize: 80, SSEOutputChars: 0}
	applyStreamedTokenFallback(rc)
	if rc.DisconnectStage != "stream_start" {
		t.Errorf("expected DisconnectStage=stream_start when SSEOutputChars=0, got %q", rc.DisconnectStage)
	}
}

func TestApplyStreamedTokenFallback_SetsDisconnectStage_StreamMid_WhenCharsExist(t *testing.T) {
	rc := &model.RequestContext{BodySize: 80, SSEOutputChars: 50}
	applyStreamedTokenFallback(rc)
	if rc.DisconnectStage != "stream_mid" {
		t.Errorf("expected DisconnectStage=stream_mid when SSEOutputChars>0, got %q", rc.DisconnectStage)
	}
}

func TestApplyStreamedTokenFallback_DoesNotOverwrite_ExistingTokenSource(t *testing.T) {
	rc := &model.RequestContext{TotalTokens: 30, TokenSource: "provider"}
	applyStreamedTokenFallback(rc)
	// TotalTokens > 0 → guard fires → TokenSource not changed
	if rc.TokenSource != "provider" {
		t.Errorf("expected TokenSource=provider preserved, got %q", rc.TokenSource)
	}
}

func TestExtractFinishReason_OpenAI_Stop(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"choices":[{"delta":{},"finish_reason":"stop","index":0}]}`)
	extractFinishReason(data, rc)
	if rc.FinishReason != "stop" {
		t.Errorf("expected FinishReason=stop, got %q", rc.FinishReason)
	}
}

func TestExtractFinishReason_OpenAI_Length(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"choices":[{"delta":{},"finish_reason":"length","index":0}]}`)
	extractFinishReason(data, rc)
	if rc.FinishReason != "length" {
		t.Errorf("expected FinishReason=length, got %q", rc.FinishReason)
	}
}

func TestExtractFinishReason_Anthropic_EndTurn(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":40}}`)
	extractFinishReason(data, rc)
	if rc.FinishReason != "stop" {
		t.Errorf("expected FinishReason=stop for Anthropic end_turn, got %q", rc.FinishReason)
	}
}

func TestExtractFinishReason_Anthropic_MaxTokens(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"type":"message_delta","delta":{"stop_reason":"max_tokens"}}`)
	extractFinishReason(data, rc)
	if rc.FinishReason != "length" {
		t.Errorf("expected FinishReason=length for Anthropic max_tokens, got %q", rc.FinishReason)
	}
}

func TestExtractFinishReason_Gemini_ToolCallStop(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"get_weather","args":{"city":"NYC"}}}]},"finishReason":"STOP"}]}`)
	extractFinishReason(data, rc)
	if rc.FinishReason != "tool_calls" {
		t.Errorf("expected FinishReason=tool_calls for Gemini STOP+functionCall, got %q", rc.FinishReason)
	}
}

func TestExtractFinishReason_Gemini_MalformedFunctionCall(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL"}]}`)
	extractFinishReason(data, rc)
	if rc.FinishReason != "malformed_function_call" {
		t.Errorf("expected FinishReason=malformed_function_call, got %q", rc.FinishReason)
	}
}

func TestExtractFinishReason_NullReason_NoEffect(t *testing.T) {
	rc := &model.RequestContext{}
	data := []byte(`{"choices":[{"delta":{"content":"hello"},"finish_reason":null}]}`)
	extractFinishReason(data, rc)
	if rc.FinishReason != "" {
		t.Errorf("expected FinishReason empty for null finish_reason, got %q", rc.FinishReason)
	}
}

func TestExtractFinishReason_DoesNotOverwrite(t *testing.T) {
	rc := &model.RequestContext{FinishReason: "stop"}
	data := []byte(`{"choices":[{"delta":{},"finish_reason":"length"}]}`)
	extractFinishReason(data, rc)
	if rc.FinishReason != "stop" {
		t.Errorf("expected existing FinishReason=stop preserved, got %q", rc.FinishReason)
	}
}

// TestStream_Upstream4xx_ReturnsBodyNotEmpty verifies that when upstream returns
// HTTP 4xx during SSE setup, the error body is captured (not discarded).
func TestStream_Upstream4xx_ReturnsBodyNotEmpty(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(429)
		w.Write([]byte(`{"error":{"message":"rate limit exceeded","type":"rate_limit_error"}}`))
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{StreamTimeoutMs: 5000}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(5000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		UpstreamModel: "gpt-4o",
		APIKey:        "test",
	})

	result := transport.Stream(context.Background(), plan, rc, w)

	if result.StatusCode != 429 {
		t.Errorf("expected StatusCode=429, got %d", result.StatusCode)
	}
	if len(result.Body) == 0 {
		t.Error("expected error body to be populated when upstream returns 4xx")
	}
	if result.Success {
		t.Error("expected Success=false for 4xx")
	}
}

// TestStream_CharCountFallback_NotFiredWhenUsagePresent verifies fallback doesn't
// overwrite real usage data returned by the provider.
func TestStream_CharCountFallback_NotFiredWhenUsagePresent(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		flusher.Flush()
		// Final chunk with real usage
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{StreamTimeoutMs: 5000}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(5000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}

	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		UpstreamModel: "gpt-4o",
		APIKey:        "test",
	})

	result := transport.Stream(context.Background(), plan, rc, w)

	if !result.Success {
		t.Fatalf("expected success, got error: %v", result.Error)
	}
	// Real usage must be preserved — not overwritten by fallback
	if rc.TotalTokens != 15 {
		t.Errorf("expected TotalTokens=15 from real usage, got %d", rc.TotalTokens)
	}
	if rc.InputTokens != 10 || rc.OutputTokens != 5 {
		t.Errorf("expected Input=10 Output=5, got Input=%d Output=%d", rc.InputTokens, rc.OutputTokens)
	}
}

// --- P0-1 (2026-05-25): SSE keepalive frame injection ---
//
// Long-running streams traverse ALB / NAT / reverse-proxy chains whose idle
// timers commonly default to 60s. When upstream is "thinking" (no token flow
// for tens of seconds), ALB sends RST and the client-facing stream dies.
//
// The fix is the SSE-protocol convention: send `: keepalive\n\n` comment
// frames periodically. Comments don't show up as data events but DO traverse
// the wire, resetting every intermediate device's idle timer. Anthropic and
// OpenAI both do this on their own SSE endpoints.
//
// The gateway must inject these comments DURING upstream silence — not as a
// fixed cadence regardless of activity. When real frames flow, the timer
// resets naturally and no keepalive is needed.

// TestStream_SSEKeepalive_InjectedDuringIdleUpstream pins the core behaviour:
// upstream emits one frame then sleeps for several keepalive intervals before
// closing. The client output must contain `: keepalive` comment frames
// covering that gap. Without this the ALB would have cut the connection.
func TestStream_SSEKeepalive_InjectedDuringIdleUpstream(t *testing.T) {
	t.Parallel()
	const idleMs = 350
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher := w.(http.Flusher)
		// First frame establishes the stream + lazy headers write.
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		flusher.Flush()
		// Idle period — keepalive goroutine must fill the gap.
		time.Sleep(time.Duration(idleMs) * time.Millisecond)
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:        5000,
		FirstTokenTimeoutMs:    1000,
		SSEKeepaliveIntervalMs: 80, // tight: 4-5 keepalives across the 350ms idle
	}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(5000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model: "gpt-4o", Stream: true,
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, UpstreamModel: "gpt-4o", APIKey: "test"})

	result := transport.Stream(context.Background(), plan, rc, w)

	if !result.Success {
		t.Fatalf("expected success, got error: %v", result.Error)
	}
	body := w.Body.String()
	if !strings.Contains(body, ": keepalive") {
		t.Fatalf("expected at least one `: keepalive` comment frame in idle gap; body was:\n%s", body)
	}
	// Real frames must still be there.
	if !strings.Contains(body, `"content":"hi"`) {
		t.Errorf("real content frame missing from output: %s", body)
	}
	if !strings.Contains(body, "[DONE]") {
		t.Errorf("[DONE] terminator missing from output: %s", body)
	}
	// Order check: keepalive must appear AFTER the first real frame and BEFORE [DONE].
	firstFrameIdx := strings.Index(body, `"content":"hi"`)
	keepaliveIdx := strings.Index(body, ": keepalive")
	doneIdx := strings.Index(body, "[DONE]")
	if !(firstFrameIdx < keepaliveIdx && keepaliveIdx < doneIdx) {
		t.Errorf("expected order firstFrame < keepalive < [DONE]; got indexes %d / %d / %d",
			firstFrameIdx, keepaliveIdx, doneIdx)
	}
}

// TestStream_SSEKeepalive_NotInjectedWithActiveUpstream confirms keepalives
// don't pile up on top of active streams. When upstream emits frames more
// often than the keepalive interval, no `: keepalive` should appear —
// otherwise we'd waste bandwidth and confuse downstream protocol parsers
// that might choke on comment lines.
func TestStream_SSEKeepalive_NotInjectedWithActiveUpstream(t *testing.T) {
	t.Parallel()
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher := w.(http.Flusher)
		// Send a frame every 30ms for 300ms — well below the 200ms keepalive interval.
		for i := 0; i < 10; i++ {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x%d\"}}]}\n\n", i)
			flusher.Flush()
			time.Sleep(30 * time.Millisecond)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:        5000,
		FirstTokenTimeoutMs:    1000,
		SSEKeepaliveIntervalMs: 200, // generous — real frames must keep resetting it
	}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(5000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model: "gpt-4o", Stream: true,
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, UpstreamModel: "gpt-4o", APIKey: "test"})

	result := transport.Stream(context.Background(), plan, rc, w)

	if !result.Success {
		t.Fatalf("expected success, got error: %v", result.Error)
	}
	body := w.Body.String()
	if strings.Contains(body, ": keepalive") {
		t.Errorf("did not expect keepalive frames during active upstream; body was:\n%s", body)
	}
}

// TestStream_SSEKeepalive_DisabledWhenIntervalZero is the kill-switch test.
// Operators who don't want this feature (or run against an intermediary
// that misparses comment lines) set SSEKeepaliveIntervalMs=0 and the
// keepalive goroutine must never start.
func TestStream_SSEKeepalive_DisabledWhenIntervalZero(t *testing.T) {
	t.Parallel()
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		flusher.Flush()
		// Idle 300ms — would normally trigger keepalive injection if enabled.
		time.Sleep(300 * time.Millisecond)
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:        5000,
		FirstTokenTimeoutMs:    1000,
		SSEKeepaliveIntervalMs: -1, // -1 = explicit disable; normalizer clamps to 0
	}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(5000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model: "gpt-4o", Stream: true,
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, UpstreamModel: "gpt-4o", APIKey: "test"})

	result := transport.Stream(context.Background(), plan, rc, w)

	if !result.Success {
		t.Fatalf("expected success, got error: %v", result.Error)
	}
	body := w.Body.String()
	if strings.Contains(body, ": keepalive") {
		t.Errorf("expected no keepalive frames when interval=0; body was:\n%s", body)
	}
}

// TestStream_SSEKeepalive_InjectedDuringTTFBWait is the 2026-10-15
// early-flush lock (inverse of the retired B-07 contract): headers are
// committed the moment the upstream answers 2xx, and the keepalive
// goroutine starts immediately — `: keepalive` comments during the TTFB
// wait are exactly what keeps downstream ALB/CF idle timers from cutting
// the client connection while the upstream is still thinking.
//
// Lock: upstream sends 200 + headers but never any data; before the ttfb
// watchdog fires, the client MUST already see keepalive comment frames on
// the committed 200 stream.
func TestStream_SSEKeepalive_InjectedDuringTTFBWait(t *testing.T) {
	t.Parallel()
	released := make(chan struct{})
	defer close(released)
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-released
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:        30000,
		FirstTokenTimeoutMs:    150,
		SSEKeepaliveIntervalMs: 50, // tight, would fire many times if started prematurely
	}, adapters)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(30000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model: "gpt-4o", Stream: true,
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, UpstreamModel: "gpt-4o", APIKey: "test"})

	result := transport.Stream(context.Background(), plan, rc, w)

	if result.Success {
		t.Fatal("expected ttfb timeout failure")
	}
	if result.StatusCode != http.StatusOK || !result.Streamed {
		t.Errorf("expected 200 + Streamed (committed stream truncated), got status=%d streamed=%v", result.StatusCode, result.Streamed)
	}
	// Critical assertion: keepalive comment frames ARE on the wire during
	// the TTFB wait — that is the anti-ALB-idle mechanism.
	if !strings.Contains(w.Body.String(), ": keepalive") {
		t.Errorf("expected keepalive frames injected during TTFB wait; got %d bytes: %q",
			w.Body.Len(), w.Body.String())
	}
	if strings.Contains(w.Body.String(), "data:") {
		t.Errorf("expected no data frames; got %q", w.Body.String())
	}
	if w.Code != http.StatusOK {
		t.Errorf("expected headers committed at upstream 2xx; got w.Code=%d", w.Code)
	}
}

// failingClientWriter rejects every Write so Stream takes the write-error
// return path while the upstream connection (and its bufio) stays alive.
type failingClientWriter struct {
	h http.Header
}

func (f *failingClientWriter) Header() http.Header       { return f.h }
func (f *failingClientWriter) WriteHeader(int)           {}
func (f *failingClientWriter) Write([]byte) (int, error) { return 0, errors.New("client gone") }
func (f *failingClientWriter) Flush()                    {}

// P1-b: a client write failure must still drain buffered upstream frames so
// usage + [DONE] already in flight can seal provider authority before
// finalize runs. Without the drain on this path the request is downgraded to
// an estimate even though the provider's real usage arrived.
func TestStream_WriteErrorDrainsBufferedDone_SealsProviderAuthority(t *testing.T) {
	frames := "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
		"data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7,\"total_tokens\":18}}\n\n" +
		"data: [DONE]\n\n"
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		fmt.Fprint(w, frames)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done() // hold the connection open; Stream tears it down
	}))
	defer up.Close()

	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:     10000,
		FirstTokenTimeoutMs: 3000,
		StreamUsageDrainMs:  2000,
	}, adapters)

	w := &failingClientWriter{h: http.Header{}}
	rc := model.NewRequestContext(15000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		UpstreamModel: "gpt-4o",
		APIKey:        "test",
	})

	result := transport.Stream(context.Background(), plan, rc, w)

	if result.Success {
		t.Fatal("write error must fail the result")
	}
	if rc.TokenSource != "provider" || rc.TotalTokens != 18 {
		t.Fatalf("buffered usage must seal provider authority on write error: source=%q total=%d in=%d out=%d",
			rc.TokenSource, rc.TotalTokens, rc.InputTokens, rc.OutputTokens)
	}
	if !rc.SSETerminalFrameSeen {
		t.Fatal("buffered [DONE] must be drained to seal authority")
	}
}
