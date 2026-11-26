package e2e

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// G6 (2026-05-22) end-to-end: client streams /v1/responses → gateway Native
// passthrough → upstream returns OpenAI Responses Native SSE envelope set
// (response.created / response.output_text.delta / response.completed) →
// gateway must emit UsageEvent populated with the provider-truthful
// input_tokens / output_tokens / total_tokens lifted out of the
// response.completed envelope's response.usage block.
//
// Before G6, selectStreamParser had no case for ProtocolOpenAIResponses,
// fell through to parseFallbackStreamChunk, and none of the three fallback
// parsers (Anthropic / Gemini / OpenAI) understood the Responses envelope
// shape. Result: zero token facts on rc, UsageEvent skipped via
// hasUsageFact filter, billing pipeline blind. This e2e pins the full
// happy-path round trip so a future regression there resurfaces.
func TestE2E_ResponsesNativeStreaming_EmitsUsageEventWithProviderTokens(t *testing.T) {
	upstreamSSE := strings.Join([]string{
		`event: response.created`,
		`data: {"type":"response.created","sequence_number":1,"response":{"id":"resp_e2e_abc","object":"response","status":"in_progress","model":"gpt-4o-2024-08-06"}}`,
		``,
		`event: response.in_progress`,
		`data: {"type":"response.in_progress","sequence_number":2,"response":{"id":"resp_e2e_abc","status":"in_progress","model":"gpt-4o-2024-08-06"}}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_1","content_index":0,"delta":"Hello"}`,
		``,
		`event: response.output_text.delta`,
		`data: {"type":"response.output_text.delta","sequence_number":4,"item_id":"msg_1","content_index":0,"delta":" world"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","sequence_number":5,"response":{"id":"resp_e2e_abc","status":"completed","model":"gpt-4o-2024-08-06","usage":{"input_tokens":15,"output_tokens":7,"total_tokens":22,"input_tokens_details":{"cached_tokens":3},"output_tokens_details":{"reasoning_tokens":2}}}}`,
		``,
		`data: [DONE]`,
		``,
		``,
	}, "\n")

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, upstreamSSE)
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer up.Close()

	emitter := &e2eCaptureEmitter{}
	gateway := newIPv4TestServer(t, newResponsesGatewayWithEmitter(up.URL,
		[]string{"openai_responses"},
		[]model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-test", Status: "enabled", Priority: 1}},
		emitter,
	))
	defer gateway.Close()

	body := `{"model":"gpt-4o","stream":true,"input":"hi"}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, respBytes)
	}
	// Sanity — the SSE bytes flowed through (Native passthrough).
	if !strings.Contains(string(respBytes), "response.completed") {
		t.Fatalf("expected pass-through SSE bytes to contain response.completed; got %q", respBytes)
	}

	// postProcess emits terminal facts on a defer; give the goroutine a
	// chance to flush. e2eCaptureEmitter is synchronous so once we observe
	// at least one usage event we're done. Bounded poll (50ms cap) keeps
	// the test fast even on cold CI.
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) && len(emitter.usage) == 0 {
		time.Sleep(5 * time.Millisecond)
	}

	if len(emitter.usage) != 1 {
		t.Fatalf("expected exactly 1 UsageEvent, got %d (request events: %d)", len(emitter.usage), len(emitter.request))
	}
	u := emitter.usage[0]

	if u.PromptTokens != 15 {
		t.Errorf("PromptTokens=%d, want 15 (from response.completed usage.input_tokens)", u.PromptTokens)
	}
	if u.CompletionTokens != 7 {
		t.Errorf("CompletionTokens=%d, want 7 (from usage.output_tokens)", u.CompletionTokens)
	}
	if u.TotalTokens != 22 {
		t.Errorf("TotalTokens=%d, want 22", u.TotalTokens)
	}
	if u.TokenSource != "provider" {
		t.Errorf("TokenSource=%q, want provider (we got a real usage block, not an estimate)", u.TokenSource)
	}
	if u.Status != "success" {
		t.Errorf("Status=%q, want success", u.Status)
	}
	if got := u.TokenExtras["cached_tokens"]; got != 3 {
		t.Errorf("TokenExtras[cached_tokens]=%d, want 3", got)
	}
	if got := u.TokenExtras["reasoning_tokens"]; got != 2 {
		t.Errorf("TokenExtras[reasoning_tokens]=%d, want 2", got)
	}
	// FinishReason / DisconnectStage moved off UsageEvent in Phase 5
	// (2026-05-24); the equivalent assertions belong to a RequestEvent
	// stream test. Token-source sanity remains here:
	if u.TokenSource != "provider" {
		t.Errorf("TokenSource=%q, want provider (provider-truthful stream)", u.TokenSource)
	}
}

// newResponsesGatewayWithEmitter is the emitter-instrumented twin of
// newResponsesGateway (defined in multi_binding_e2e_test.go). Local to
// this file because no other Responses-Native e2e currently needs the
// capture seam.
func newResponsesGatewayWithEmitter(upstreamURL string, apiTypes []string, keys []model.PoolKey, emitter *e2eCaptureEmitter) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      upstreamURL,
		Priority:     1,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{
		"openai": {
			ID:               "openai",
			BaseURL:          upstreamURL,
			ProtocolBindings: e2eProtocolBindings(apiTypes),
		},
	})
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	var eventSink observe.EventEmitter
	if emitter != nil {
		eventSink = emitter
	}
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, eventSink, nil, adapters, nil)

	opts := ingress.ServerOptions{}
	if emitter != nil {
		opts.Emitter = emitter
	}
	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil, opts)
	return srv.Handler()
}
