package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

type terminalThenErrorBody struct {
	reader *bytes.Reader
	err    error
}

func (b *terminalThenErrorBody) Read(p []byte) (int, error) {
	if b.reader.Len() > 0 {
		return b.reader.Read(p)
	}
	return 0, b.err
}

func (b *terminalThenErrorBody) Close() error { return nil }

type terminalCancelRoundTripper func(*http.Request) (*http.Response, error)

func (f terminalCancelRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestStream_ContextCanceledAfterForwardedDoneRemainsSuccess(t *testing.T) {
	for _, finishReason := range []string{"stop", "tool_calls"} {
		t.Run(finishReason, func(t *testing.T) {
			wire := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"" + finishReason + "\"}]}\n\n" +
				"data: [DONE]\n\n"
			transport, plan, rc := newTerminalCancelTransport(t, wire)
			w := httptest.NewRecorder()

			result := transport.Stream(context.Background(), plan, rc, w)

			if !result.Success || result.Error != nil {
				t.Fatalf("terminal stream became failure: result=%+v", result)
			}
			if rc.StreamEndReason != model.StreamEndNormal || rc.FinishReason != finishReason {
				t.Fatalf("end=%q finish=%q, want normal_end/%s", rc.StreamEndReason, rc.FinishReason, finishReason)
			}
			if rc.FailureCode != "" || rc.FailureDisconnect {
				t.Fatalf("terminal stream retained failure: code=%q disconnect=%v reason=%q",
					rc.FailureCode, rc.FailureDisconnect, rc.FailureReason)
			}
			if !bytes.Contains(w.Body.Bytes(), []byte("data: [DONE]")) {
				t.Fatalf("terminal frame was not forwarded to client: %q", w.Body.String())
			}
		})
	}
}

func TestStream_ContextCanceledBeforeProtocolTerminalRemainsFailure(t *testing.T) {
	wire := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"},\"finish_reason\":null}]}\n\n"
	transport, plan, rc := newTerminalCancelTransport(t, wire)

	result := transport.Stream(context.Background(), plan, rc, httptest.NewRecorder())

	if result.Success {
		t.Fatal("pre-terminal context cancellation must remain a failure")
	}
	if rc.FailureCode != "sse_read_error" || !rc.FailureDisconnect {
		t.Fatalf("failure code=%q disconnect=%v, want sse_read_error disconnect", rc.FailureCode, rc.FailureDisconnect)
	}
	if rc.StreamEndReason != model.StreamEndProviderError {
		t.Fatalf("end reason=%q, want provider_error", rc.StreamEndReason)
	}
}

func TestStream_InboundCancelDuringReadIsClientDisconnect(t *testing.T) {
	wire := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n"
	enteredSecond := make(chan struct{})
	release := make(chan error, 1)
	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{StreamTimeoutMs: 5000}, adapters)
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		BaseURL:       "http://openai.test",
		UpstreamModel: "gpt-4o",
		APIKey:        "test",
	})
	clients := transport.clientSetForPlan(plan)
	clients.streamClient.Transport = terminalCancelRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: &twoPhaseSSEBody{
				first: []byte(wire),
				second: func() error {
					close(enteredSecond)
					return <-release
				},
			},
		}, nil
	})
	rc := model.NewRequestContext(5000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.Stream = true
	rc.InboundProtocol = "openai"
	rc.RequestContract = "chat_completions"
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	rc.RawBody = []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	rc.BodySize = len(rc.RawBody)

	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-enteredSecond
		cancel()
		release <- context.Canceled
	}()

	result := transport.Stream(parent, plan, rc, httptest.NewRecorder())
	if result.Success {
		t.Fatal("inbound cancel during read must fail the attempt")
	}
	if rc.StreamEndReason != model.StreamEndClientDisconnect {
		t.Fatalf("end reason=%q, want client_disconnect (not provider_error)", rc.StreamEndReason)
	}
	if rc.FailureCode != "sse_client_cancelled" {
		t.Fatalf("failure code=%q, want sse_client_cancelled", rc.FailureCode)
	}
}

func TestStream_InboundCancelDuringReadRequiresReadCanceled(t *testing.T) {
	wire := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n"
	enteredSecond := make(chan struct{})
	release := make(chan error, 1)
	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{StreamTimeoutMs: 5000}, adapters)
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID: "openai", BaseURL: "http://openai.test", UpstreamModel: "gpt-4o", APIKey: "test",
	})
	clients := transport.clientSetForPlan(plan)
	clients.streamClient.Transport = terminalCancelRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: &twoPhaseSSEBody{
				first: []byte(wire),
				second: func() error {
					close(enteredSecond)
					return <-release
				},
			},
		}, nil
	})
	rc := model.NewRequestContext(5000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.Stream = true
	rc.InboundProtocol = "openai"
	rc.RequestContract = "chat_completions"
	rc.Std = &model.StandardRequest{
		Model: "gpt-4o", Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}}, Stream: true,
	}
	rc.RawBody = []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	rc.BodySize = len(rc.RawBody)

	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-enteredSecond
		cancel()
		release <- io.ErrUnexpectedEOF
	}()

	result := transport.Stream(parent, plan, rc, httptest.NewRecorder())
	if result.Success {
		t.Fatal("upstream RST during inbound cancel must still fail")
	}
	if rc.StreamEndReason == model.StreamEndClientDisconnect || rc.FailureCode == "sse_client_cancelled" {
		t.Fatalf("provider RST misclassified as client cancel: end=%q code=%q", rc.StreamEndReason, rc.FailureCode)
	}
}

func TestStream_InboundCancelDuringShutdownIsServerShutdown(t *testing.T) {
	model.MarkGatewayDraining()
	t.Cleanup(model.MarkGatewayReady)

	wire := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n"
	enteredSecond := make(chan struct{})
	release := make(chan error, 1)
	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{StreamTimeoutMs: 5000}, adapters)
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID: "openai", BaseURL: "http://openai.test", UpstreamModel: "gpt-4o", APIKey: "test",
	})
	clients := transport.clientSetForPlan(plan)
	clients.streamClient.Transport = terminalCancelRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: &twoPhaseSSEBody{
				first: []byte(wire),
				second: func() error {
					close(enteredSecond)
					return <-release
				},
			},
		}, nil
	})
	rc := model.NewRequestContext(5000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.Stream = true
	rc.InboundProtocol = "openai"
	rc.RequestContract = "chat_completions"
	rc.Std = &model.StandardRequest{
		Model: "gpt-4o", Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}}, Stream: true,
	}
	rc.RawBody = []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	rc.BodySize = len(rc.RawBody)

	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-enteredSecond
		cancel()
		release <- context.Canceled
	}()

	_ = transport.Stream(parent, plan, rc, httptest.NewRecorder())
	if rc.StreamEndReason != model.StreamEndServerShutdown {
		t.Fatalf("end reason=%q, want server_shutdown", rc.StreamEndReason)
	}
	if rc.FailureCode != "sse_server_shutdown" {
		t.Fatalf("failure code=%q, want sse_server_shutdown", rc.FailureCode)
	}
}

// Client abort after the first content event must still parse a trailing
// usage+[DONE] already sitting in bufio (same TCP read as leftover). The
// previous path discarded the already-read event on ctx.Done() and then
// only scanned an empty buffer, so metering fell back to estimated.
func TestStream_ClientAbort_ParsesUsageAlreadyBuffered(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	content := "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n"
	usage := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7,\"total_tokens\":18}}\n\n"
	done := "data: [DONE]\n\n"
	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{
		StreamTimeoutMs:               5000,
		StreamIdleTimeoutMs:           30000,
		StreamUsageDrainMs:            1000,
		StreamUsageDrainMaxConcurrent: 8,
	}, adapters)
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID: "openai", BaseURL: "http://openai.test", UpstreamModel: "gpt-4o", APIKey: "test",
	})
	clients := transport.clientSetForPlan(plan)
	clients.streamClient.Transport = terminalCancelRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       &twoPhaseSSEBody{first: []byte(content + usage + done)},
		}, nil
	})
	rc := model.NewRequestContext(5000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.Stream = true
	rc.InboundProtocol = "openai"
	rc.RequestContract = "chat_completions"
	rc.Std = &model.StandardRequest{
		Model: "gpt-4o", Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}}, Stream: true,
	}
	rc.RawBody = []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	rc.BodySize = len(rc.RawBody)

	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	rec := httptest.NewRecorder()
	w := &cancelAfterFirstWrite{ResponseWriter: rec, Flusher: rec, cancel: cancel}

	result := transport.Stream(parent, plan, rc, w)
	if result.Success {
		t.Fatal("client abort must still fail the attempt")
	}
	if rc.StreamEndReason != model.StreamEndClientDisconnect {
		t.Fatalf("end reason=%q, want client_disconnect", rc.StreamEndReason)
	}
	if rc.TokenSource != "provider" || rc.TotalTokens != 18 {
		t.Fatalf("want provider total=18 from buffered trailing usage; got source=%q in=%d out=%d total=%d",
			rc.TokenSource, rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

type cancelAfterFirstWrite struct {
	http.ResponseWriter
	http.Flusher
	cancel context.CancelFunc
	once   sync.Once
}

func (w *cancelAfterFirstWrite) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.once.Do(func() {
		if w.cancel != nil {
			w.cancel()
		}
	})
	return n, err
}

type twoPhaseSSEBody struct {
	first   []byte
	rest    []byte
	offset  int
	restOff int
	second  func() error
	didWait bool
}

func (b *twoPhaseSSEBody) Read(p []byte) (int, error) {
	if b.offset < len(b.first) {
		n := copy(p, b.first[b.offset:])
		b.offset += n
		return n, nil
	}
	if !b.didWait {
		b.didWait = true
		if b.second != nil {
			if err := b.second(); err != nil {
				return 0, err
			}
		}
	}
	if b.restOff < len(b.rest) {
		n := copy(p, b.rest[b.restOff:])
		b.restOff += n
		return n, nil
	}
	return 0, io.EOF
}

func (b *twoPhaseSSEBody) Close() error { return nil }

func newTerminalCancelTransport(t *testing.T, wire string) (*HTTPTransport, model.AttemptPlan, *model.RequestContext) {
	t.Helper()
	adapters := NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := NewHTTPTransport(TransportOptions{StreamTimeoutMs: 5000}, adapters)
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "deepseek",
		BaseURL:       "http://deepseek.test",
		UpstreamModel: "deepseek-chat",
		APIKey:        "test",
	})
	clients := transport.clientSetForPlan(plan)
	clients.streamClient.Transport = terminalCancelRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: &terminalThenErrorBody{
				reader: bytes.NewReader([]byte(wire)),
				err:    context.Canceled,
			},
		}, nil
	})

	rc := model.NewRequestContext(5000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.Stream = true
	rc.InboundProtocol = "openai"
	rc.RequestContract = "chat_completions"
	rc.Std = &model.StandardRequest{
		Model:    "deepseek-chat",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	rc.RawBody = []byte(`{"model":"deepseek-chat","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	rc.BodySize = len(rc.RawBody)
	return transport, plan, rc
}

var _ io.ReadCloser = (*terminalThenErrorBody)(nil)
var _ http.RoundTripper = terminalCancelRoundTripper(nil)
