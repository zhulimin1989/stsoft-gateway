package chaos

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/runtime"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func chaosAdapterRegistry() *upstream.AdapterRegistry {
	reg := upstream.NewAdapterRegistry()
	openai := chat.NewOpenAI()
	reg.RegisterRequest("openai", openai)
	reg.RegisterResponse("openai", openai)
	return reg
}

func chaosDispatcher(upstreamURL string) (*dispatch.Dispatcher, *runtime.KeyPoolState) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: upstreamURL, Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
		{ID: "k2", ProviderID: "openai", Plaintext: "s2", Status: "enabled", Priority: 2},
	})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installChaosProviderSnapshot(planner)
	gates := providerctl.NewGateChain()
	adapters := chaosAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	d := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)
	cooling := runtime.NewKeyPoolState(nil)
	d.SetCoolingRecorder(cooling)
	return d, cooling
}

func chaosRC() *model.RequestContext {
	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o"
	rc.InboundProtocol = "openai"
	rc.Capability = "chat"
	rc.RequestContract = "chat_completions"
	rc.Std = &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}
	return rc
}

// Chaos coverage for flaky upstream behavior.
func TestChaos_ProviderIntermittent500s(t *testing.T) {
	var calls int32
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callNum := atomic.AddInt32(&calls, 1)
		if callNum == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{}, "usage": map[string]int{"total_tokens": 8}})
	}))
	defer up.Close()

	d, _ := chaosDispatcher(up.URL)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rc := chaosRC()

	d.Dispatch(w, r, rc)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 after intermittent 500 fallback, got %d", w.Code)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("expected two upstream attempts, got %d", got)
	}
	// Same-model key retry: IsFallback / FallbackCount stay 0/false (those
	// only mark cross-model fallback). The fact that the retry happened is
	// captured by rc.UpstreamKeyID being the second key in the pool.
	if rc.UpstreamKeyID != "k2" {
		t.Fatalf("expected key retry to land on k2, got upstream_key_id=%q", rc.UpstreamKeyID)
	}
}

func TestChaos_ProviderIntermittent429s(t *testing.T) {
	var calls int32
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callNum := atomic.AddInt32(&calls, 1)
		if callNum == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error":{"message":"rate limited"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{}, "usage": map[string]int{"total_tokens": 8}})
	}))
	defer up.Close()

	d, cooling := chaosDispatcher(up.URL)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rc := chaosRC()

	d.Dispatch(w, r, rc)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 after intermittent 429 fallback, got %d", w.Code)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("expected two upstream attempts, got %d", got)
	}
	if !cooling.IsKeyCooling("k1") {
		t.Fatal("expected first key to be marked cooling after 429")
	}
}

func TestChaos_MalformedSSEThenRecovery(t *testing.T) {
	var calls int32
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		fmt.Fprint(w, "data: {malformed-json}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	d, _ := chaosDispatcher(up.URL)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rc := chaosRC()
	rc.Stream = true
	rc.BodySize = 40
	rc.Std.Stream = true

	d.Dispatch(w, r, rc)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for recovered SSE stream, got %d", w.Code)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("expected single upstream stream attempt, got %d", got)
	}

	body := w.Body.String()
	if !strings.Contains(body, "data: {malformed-json}") {
		t.Fatalf("expected malformed chunk to pass through, got %q", body)
	}
	if !strings.Contains(body, "\"hello\"") {
		t.Fatalf("expected valid chunk after malformed data to be delivered, got %q", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("expected stream to complete with [DONE], got %q", body)
	}
	if rc.TotalTokens == 0 {
		t.Fatal("expected streamed token fallback to preserve usage accounting")
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("expected estimated token source after usage-less stream, got %q", rc.TokenSource)
	}
}
