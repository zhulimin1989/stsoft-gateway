package e2e

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

type clientCancelEventCapture struct {
	requests chan *model.RequestEvent
}

func (c *clientCancelEventCapture) EmitUsage(_ *model.UsageEvent) {}
func (c *clientCancelEventCapture) EmitOps(_ *model.OpsEvent)     {}
func (c *clientCancelEventCapture) EmitRequest(event *model.RequestEvent) {
	c.requests <- event
}

type clientCancelMetricsCapture struct {
	mu              sync.Mutex
	requestClasses  []string
	providerClasses []string
}

func (m *clientCancelMetricsCapture) RecordRequest(_ string, statusClass string, _ float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requestClasses = append(m.requestClasses, statusClass)
}
func (m *clientCancelMetricsCapture) IncInflight()  {}
func (m *clientCancelMetricsCapture) DecInflight()  {}
func (m *clientCancelMetricsCapture) IncSSEActive() {}
func (m *clientCancelMetricsCapture) DecSSEActive() {}
func (m *clientCancelMetricsCapture) RecordProviderRequest(_ string, statusClass string, _ float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.providerClasses = append(m.providerClasses, statusClass)
}
func (m *clientCancelMetricsCapture) RecordTokenUsage(_ string, _, _ int)    {}
func (m *clientCancelMetricsCapture) SetCircuitBreakerState(_ string, _ int) {}
func (m *clientCancelMetricsCapture) RecordSSEDisconnect(_, _ string)        {}

func (m *clientCancelMetricsCapture) snapshot() ([]string, []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.requestClasses...), append([]string(nil), m.providerClasses...)
}

var _ observe.EventEmitter = (*clientCancelEventCapture)(nil)
var _ observe.MetricsRecorder = (*clientCancelMetricsCapture)(nil)

func TestE2E_ClaudeClientCancelsBeforeZAIResponse_Emits499WithoutProviderError(t *testing.T) {
	upstreamStarted := make(chan struct{})
	up := newIPv4TestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(upstreamStarted)
		<-r.Context().Done()
	}))
	defer up.Close()

	events := &clientCancelEventCapture{requests: make(chan *model.RequestEvent, 1)}
	metrics := &clientCancelMetricsCapture{}
	gateway := newIPv4TestServer(t, newZAIAnthropicGatewayWithMetrics(up.URL, events, metrics))
	defer gateway.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gateway.URL+"/v1/messages", strings.NewReader(
		`{"model":"glm-5.2","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "claude-cli/2.1.185")
	clientDone := make(chan error, 1)
	go func() {
		resp, requestErr := http.DefaultClient.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		clientDone <- requestErr
	}()

	select {
	case <-upstreamStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("Gateway did not send the realistic request upstream")
	}
	cancel()
	if err := <-clientDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("Claude-side request error=%v, want context.Canceled", err)
	}

	var event *model.RequestEvent
	select {
	case event = <-events.requests:
	case <-time.After(2 * time.Second):
		t.Fatal("Gateway did not emit a RequestEvent after client cancellation")
	}
	if event.Usage.StatusCode != 499 || event.Error == nil {
		t.Fatalf("actual RequestEvent status/error=%d/%+v, want 499 with error", event.Usage.StatusCode, event.Error)
	}
	if event.Error.Stage != "client" || event.Error.ErrorSource != "client" ||
		event.Error.Type != "client_error" || event.Error.Code != "client_cancelled" ||
		!strings.Contains(event.Error.Message, context.Canceled.Error()) {
		t.Fatalf("actual cancellation error=%+v", event.Error)
	}
	if event.Error.UpstreamStatusCode != 0 || event.Request.UpstreamStatus != 0 ||
		event.Request.UpstreamRequestID != "" || event.Usage.TTFBMs != 0 || event.Usage.ResponseSizeBytes != 0 {
		t.Fatalf("Gateway invented upstream response evidence: request=%+v usage=%+v error=%+v",
			event.Request, event.Usage, event.Error)
	}
	if len(event.Decision.Attempts) != 1 || event.Decision.Attempts[0].StatusCode != 0 ||
		event.Decision.Attempts[0].EndReason != "client_cancelled" || event.Decision.Attempts[0].ResponseStarted {
		t.Fatalf("actual attempts=%+v, want one pre-response client_cancelled attempt", event.Decision.Attempts)
	}
	if event.Decision.FallbackReason != "" || len(event.Decision.FallbackReasonChain) != 0 {
		t.Fatalf("client cancellation must not fallback: reason=%q chain=%v",
			event.Decision.FallbackReason, event.Decision.FallbackReasonChain)
	}

	deadline := time.Now().Add(time.Second)
	for {
		requestClasses, providerClasses := metrics.snapshot()
		if len(requestClasses) > 0 {
			if len(requestClasses) != 1 || requestClasses[0] != "4xx" {
				t.Fatalf("gateway request metric classes=%v, want [4xx]", requestClasses)
			}
			if len(providerClasses) != 0 {
				t.Fatalf("provider metric classes=%v, want none for downstream cancellation", providerClasses)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Gateway request metric was not recorded")
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Logf("actual cancellation RequestEvent: status=%d stage=%s source=%s code=%s message=%q upstream_status=%d upstream_request_id=%q ttfb_ms=%d response_bytes=%d attempt_end=%s fallback=%q",
		event.Usage.StatusCode, event.Error.Stage, event.Error.ErrorSource, event.Error.Code,
		event.Error.Message, event.Request.UpstreamStatus, event.Request.UpstreamRequestID,
		event.Usage.TTFBMs, event.Usage.ResponseSizeBytes, event.Decision.Attempts[0].EndReason,
		event.Decision.FallbackReason)
}

func newZAIAnthropicGatewayWithMetrics(upstreamURL string, emitter observe.EventEmitter, metrics observe.MetricsRecorder) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-5.2", []model.ModelRoute{{
		ProviderID: "zai", UpstreamName: "glm-5.2", BaseURL: upstreamURL, AuthType: "x-api-key", Priority: 1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("zai", []model.PoolKey{{
		ID: "zai-key-1", ProviderID: "zai", Plaintext: "secret", Status: "enabled", Priority: 1,
	}})
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{
		"zai": configsync.ProviderInfo{
			ID: "zai", BaseURL: upstreamURL, Status: "active",
			ProtocolBindings: e2eProtocolBindings([]string{"anthropic"}),
		},
	})
	adapters := streamingAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, emitter, nil, adapters, streamingFormatterRegistry())
	dispatcher.SetMetrics(metrics)
	return ingress.NewServer(testGatewayConfig(), dispatcher, nil, ingress.ServerOptions{Emitter: emitter, Metrics: metrics}).Handler()
}
