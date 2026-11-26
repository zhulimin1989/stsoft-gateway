package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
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

// Full runtime slice for the unresolved production case:
// client -> Gateway -> provider accepts complete request -> provider never
// returns a usage frame -> Gateway first-token timeout -> serialized UsageEvent
// reconciliation anchor. This inspects the real outbound HTTP headers and the
// actual event object emitted by the ingress/dispatch terminal path.
func TestE2E_StreamFirstTokenTimeout_EmitsSearchableReconciliationAnchor(t *testing.T) {
	type upstreamRequest struct {
		gatewayID string
		userAgent string
	}
	received := make(chan upstreamRequest, 1)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		received <- upstreamRequest{
			gatewayID: r.Header.Get("X-Gateway-Request-ID"),
			userAgent: r.Header.Get("User-Agent"),
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("test upstream response writer does not support flushing")
			return
		}
		flusher.Flush()
		<-r.Context().Done() // accepted request; deliberately no first SSE data frame
	}))
	defer up.Close()

	emitter := &e2eCaptureEmitter{}
	gateway := newIPv4TestServer(t, newCorrelationTimeoutGateway(up.URL, emitter))
	defer gateway.Close()

	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(
		`{"model":"deepseek-v4-flash","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("gateway request: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	// 2026-10-15 early-flush contract: the upstream answered 2xx, so the
	// gateway committed 200 + SSE headers to the client before the
	// first-token watchdog fired — no 504 envelope can be synthesized.
	// The client sees a 200 stream truncated with zero data frames.
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("gateway status=%d body=%s, want committed 200 stream", resp.StatusCode, body)
	}
	if strings.Contains(string(body), "data:") {
		t.Fatalf("first-token timeout must truncate before any data frame, body=%s", body)
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && len(emitter.usage) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if len(emitter.usage) != 1 || len(emitter.request) != 1 {
		t.Fatalf("UsageEvents=%d RequestEvents=%d, want 1/1", len(emitter.usage), len(emitter.request))
	}
	event := emitter.usage[0]
	foundAnchorAlert := false
	for _, alert := range emitter.request[0].Alerts {
		if alert.Code == "provider_reconciliation_anchor" && alert.Severity == "critical" {
			foundAnchorAlert = true
		}
	}
	if !foundAnchorAlert {
		t.Fatalf("RequestEvent alerts=%+v, want critical reconciliation anchor", emitter.request[0].Alerts)
	}
	gotUpstream := <-received
	if gotUpstream.gatewayID != event.RequestID ||
		gotUpstream.userAgent != "tokenplatform-gateway request_id/"+event.RequestID {
		t.Fatalf("actual upstream correlation header=%q user-agent=%q event_request_id=%q",
			gotUpstream.gatewayID, gotUpstream.userAgent, event.RequestID)
	}
	if event.UpstreamRequestID != "" {
		t.Fatalf("provider-issued upstream_request_id was invented: %q", event.UpstreamRequestID)
	}
	if event.UpstreamCorrelationID != event.RequestID ||
		event.UpstreamCorrelationMode != model.RequestCorrelationGatewayHeaderAndUserAgent {
		t.Fatalf("event correlation=%q/%q", event.UpstreamCorrelationID, event.UpstreamCorrelationMode)
	}
	if !event.UpstreamStarted || !event.ResponseStarted {
		t.Fatalf("event lifecycle=%v/%v, want request-written/response-headers-seen",
			event.UpstreamStarted, event.ResponseStarted)
	}
	if event.TokenSource != "estimated" || event.CompletionTokens != 0 || event.TotalTokens <= 0 {
		t.Fatalf("event must retain only the non-authoritative fallback estimate: %+v", event)
	}
	if event.ProviderAccountRef != "tokenhub-main-account" ||
		event.ProviderReconciliationRequired == nil || !*event.ProviderReconciliationRequired ||
		event.UsageEvidence == nil || event.UsageEvidence.Status != model.UsageEvidenceStatusMissing {
		t.Fatalf("event provider/evidence=%q %+v reconciliation=%v",
			event.ProviderAccountRef, event.UsageEvidence, event.ProviderReconciliationRequired)
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		// 2026-10-15 early-flush contract: a truncated committed stream is
		// disconnect-class (same labeling as mid-stream idle/hard timeout):
		// status mirrors the committed HTTP 200, and the machine-searchable
		// failure anchor is stream_end_reason + the reconciliation fields.
		`"status":"success"`,
		`"status_code":200`,
		`"stream_end_reason":"first_token_timeout"`,
		`"upstream_started":true`,
		`"response_started":true`,
		`"provider_reconciliation_required":true`,
	} {
		if !strings.Contains(string(raw), field) {
			t.Fatalf("actual UsageEvent missing %s: %s", field, raw)
		}
	}
	t.Logf("actual reconciliation UsageEvent: %s", raw)
}

func newCorrelationTimeoutGateway(upstreamURL string, emitter *e2eCaptureEmitter) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("deepseek-v4-flash", []model.ModelRoute{{
		ProviderID:   "deepseek",
		UpstreamName: "deepseek-v4-flash",
		BaseURL:      upstreamURL,
		Priority:     1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("deepseek", []model.PoolKey{{
		ID: "tokenhub-key-1", ProviderID: "deepseek", ProviderAccountRef: "tokenhub-main-account",
		Plaintext: "secret", Status: "enabled", Priority: 1,
	}})

	bindings := e2eProtocolBindings([]string{"openai"})
	for i := range bindings {
		bindings[i].RequestCorrelationMode = model.RequestCorrelationGatewayHeaderAndUserAgent
	}
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{
		"deepseek": configsync.ProviderInfo{
			ID:                     "deepseek",
			BaseURL:                upstreamURL,
			Status:                 "active",
			ProviderAccountRef:     "tokenhub-main-account",
			ProtocolBindings:       bindings,
			DefaultProtocolBinding: bindings[0].Name,
		},
	})

	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{
		TimeoutMs: 5000, StreamTimeoutMs: 5000, FirstTokenTimeoutMs: 150,
	}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, emitter, nil, adapters, nil)
	var eventSink observe.EventEmitter = emitter
	return ingress.NewServer(testGatewayConfig(), dispatcher, nil, ingress.ServerOptions{Emitter: eventSink}).Handler()
}
