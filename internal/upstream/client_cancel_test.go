package upstream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/streamtrack"
)

type waitForRequestCancellationRoundTripper struct {
	started chan<- struct{}
}

func (rt waitForRequestCancellationRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	close(rt.started)
	<-req.Context().Done()
	return nil, req.Context().Err()
}

func TestTransport_ClientCancellationBeforeResponseIs499(t *testing.T) {
	for _, tc := range []struct {
		name string
		do   func(*HTTPTransport, context.Context, model.AttemptPlan, *model.RequestContext) *model.UpstreamResult
	}{
		{
			name: "non_stream",
			do: func(tr *HTTPTransport, ctx context.Context, plan model.AttemptPlan, rc *model.RequestContext) *model.UpstreamResult {
				return tr.Do(ctx, plan, rc)
			},
		},
		{
			name: "stream_before_headers",
			do: func(tr *HTTPTransport, ctx context.Context, plan model.AttemptPlan, rc *model.RequestContext) *model.UpstreamResult {
				rc.Std.Stream = true
				return tr.Stream(ctx, plan, rc, httptest.NewRecorder())
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTestTransport(TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000})
			plan := withOpenAIOutboundSpec(model.AttemptPlan{
				ProviderID:    "openai",
				BaseURL:       "http://provider.test",
				APIKey:        "test-key",
				UpstreamModel: "gpt-4o",
			})
			started := make(chan struct{})
			clients := tr.clientSetForPlan(plan)
			clients.doClient.Transport = waitForRequestCancellationRoundTripper{started: started}
			clients.streamClient.Transport = waitForRequestCancellationRoundTripper{started: started}

			ctx, cancel := context.WithCancel(context.Background())
			resultCh := make(chan *model.UpstreamResult, 1)
			rc := testRC()
			go func() { resultCh <- tc.do(tr, ctx, plan, rc) }()
			<-started
			cancel()
			result := <-resultCh

			if result.StatusCode != 499 {
				t.Fatalf("status=%d, want 499 client closed request", result.StatusCode)
			}
			if !errors.Is(result.Error, context.Canceled) {
				t.Fatalf("transport error=%v, want original context.Canceled", result.Error)
			}
			if !result.NoRetry || result.ShouldFallback() {
				t.Fatalf("client cancellation must be terminal: no_retry=%v fallback=%v", result.NoRetry, result.ShouldFallback())
			}
			if rc.FailureStage != "client" || rc.FailureType != "client_error" || rc.FailureCode != "client_cancelled" {
				t.Fatalf("failure=%s/%s/%s, want client/client_error/client_cancelled",
					rc.FailureStage, rc.FailureType, rc.FailureCode)
			}
			if !strings.Contains(rc.FailureMessage, context.Canceled.Error()) || rc.FailureErrorSource != "client" {
				t.Fatalf("message/source=%q/%q, want original transport cancellation/client", rc.FailureMessage, rc.FailureErrorSource)
			}
		})
	}
}

func TestTransport_InternalChildCancellationIsNotClient499(t *testing.T) {
	tr := newTestTransport(TransportOptions{StreamTimeoutMs: 5000})
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai",
		KeyID:         "internal-cancel-key",
		BaseURL:       "http://provider.test",
		APIKey:        "test-key",
		UpstreamModel: "gpt-4o",
	})
	started := make(chan struct{})
	tr.clientSetForPlan(plan).streamClient.Transport = waitForRequestCancellationRoundTripper{started: started}
	rc := testRC()
	rc.Std.Stream = true

	resultCh := make(chan *model.UpstreamResult, 1)
	go func() { resultCh <- tr.Stream(context.Background(), plan, rc, httptest.NewRecorder()) }()
	<-started
	if got := streamtrack.Default().Drain(plan.KeyID); got != 1 {
		t.Fatal("stream was not registered for internal cancellation")
	}
	result := <-resultCh

	if result.StatusCode == 499 || rc.FailureCode == "client_cancelled" {
		t.Fatalf("internal stream cancellation was misclassified as downstream client cancellation: result=%+v failure=%s", result, rc.FailureCode)
	}
}
