package e2e

// Fallback blind-spot e2e coverage — filling gaps identified in the
// fallback audit (2026-05-26):
//
//   1. SSE header / chunks already written → ShouldFallback returns
//      false (production-safety invariant: never retry after the client
//      has seen response bytes).
//   2. Stream-mid abort path (DisconnectStage=stream_mid) — same
//      invariant exercised after chunks, not just headers.
//   3. Anonymized mode (SetCrossProviderFallbackAllowed=false) — fallback
//      model expansion locks to the primary's provider; cross-provider
//      links are dropped.
//   4. M primary-provider × N fallback-model exhaustion chain — every
//      primary provider 502s, then cross-model fallback picks up.
//   5. NoRetry from upstream layer (e.g. missing adapter / build_request
//      failure) — executor returns immediately, never tries the next
//      key/provider.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

// =====================================================================
// Blind spot 1+2: SSE already streaming → never fallback
// =====================================================================

// Once the gateway has written ANY bytes back to the client (SSE headers
// or any data chunk), it cannot re-issue the request to another upstream
// — the client has committed to this response. The backup provider must
// NEVER be called even though the primary failed mid-stream.
//
// This invariant is what `UpstreamResult.ShouldFallback() returns false
// when r.Streamed` enforces.
func TestE2E_Fallback_SSEAlreadyStreaming_DoesNotInvokeBackup(t *testing.T) {
	cases := []struct {
		name   string
		writer func(w http.ResponseWriter)
	}{
		{
			"header written then connection drops",
			func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Cache-Control", "no-cache")
				w.WriteHeader(http.StatusOK)
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				// Drop without sending any data — the gateway has already
				// written headers + 200 to the client, so cannot retry.
			},
		},
		{
			"one chunk written then connection drops (stream_mid)",
			func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Cache-Control", "no-cache")
				w.WriteHeader(http.StatusOK)
				// Write a syntactically-valid SSE frame so the gateway
				// counts it as a real chunk, then bail.
				_, _ = w.Write([]byte("data: {\"id\":\"chatcmpl-x\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n"))
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var primaryCalls, backupCalls int32

			primary := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				atomic.AddInt32(&primaryCalls, 1)
				tc.writer(w)
			}))
			defer primary.Close()

			backup := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				atomic.AddInt32(&backupCalls, 1)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{
						map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "should-not-see-this"}},
					},
				})
			}))
			defer backup.Close()

			gateway := newIPv4TestServer(t, newCrossProviderGateway(primary.URL, backup.URL))
			defer gateway.Close()

			body := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
			resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatalf("gateway request failed: %v", err)
			}
			defer resp.Body.Close()
			// Drain so the connection finishes — we only care about the
			// invariant, not the partial bytes.
			_, _ = io.Copy(io.Discard, resp.Body)

			if got := atomic.LoadInt32(&primaryCalls); got != 1 {
				t.Errorf("primary call count: got %d want 1", got)
			}
			if got := atomic.LoadInt32(&backupCalls); got != 0 {
				t.Errorf("backup MUST NOT be called once primary has streamed; got %d backup calls", got)
			}
		})
	}
}

// =====================================================================
// Blind spot 3: Anonymized mode locks fallback to primary's provider
// =====================================================================

func newAnonymizedFallbackGateway(primaryURL string, fallbackOtherProviderURL string) http.Handler {
	catalog := model.NewModelCatalog()
	// gpt-4o lives on the primary provider only.
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: primaryURL, Priority: 1,
	}})
	// gpt-4o-mini (fallback model) lives ONLY on a different provider —
	// in transparent mode the planner would pick it up; anonymized mode
	// must drop it because it's not the primary's provider.
	catalog.InjectSingleModel("gpt-4o-mini", []model.ModelRoute{{
		ProviderID: "backup", UpstreamName: "gpt-4o-mini", BaseURL: fallbackOtherProviderURL, Priority: 1,
	}})
	catalog.FallbackModels["gpt-4o"] = "gpt-4o-mini"
	allow := true
	catalog.SetRoutePolicyDefaults(map[string]model.RoutePolicy{
		"gpt-4o": {AllowFallback: &allow},
	}, model.RoutePolicy{})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-1", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("backup", []model.PoolKey{{ID: "k2", ProviderID: "backup", Plaintext: "sk-2", Status: "enabled", Priority: 1}})

	adapters := upstream.NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	adapters.RegisterRequest("backup", chat.NewOpenAI())
	adapters.RegisterResponse("backup", chat.NewOpenAI())

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	planner.SetMaxFallbackDepth(1)
	// The kill switch under test: lock fallback expansion to primary's provider.
	planner.SetCrossProviderFallbackAllowed(false)

	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, nil, nil, adapters, nil)
	// Stay in anonymized mode — disclosure off so X-Provider isn't even leaked.
	dispatcher.SetDisclosurePolicy(configsync.DisclosurePolicy{Mode: "anonymous"})

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

func TestE2E_Fallback_AnonymizedMode_LocksToPrimaryProvider(t *testing.T) {
	var primaryCalls, otherCalls int32

	primary := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&primaryCalls, 1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"primary down"}}`))
	}))
	defer primary.Close()

	other := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&otherCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "should-not-see-cross-provider-leak"}},
			},
			"usage": map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	defer other.Close()

	gateway := newIPv4TestServer(t, newAnonymizedFallbackGateway(primary.URL, other.URL))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode == http.StatusOK {
		t.Fatalf("anonymized mode must NOT cross providers on fallback; got 200 (leak)")
	}
	if got := atomic.LoadInt32(&primaryCalls); got != 1 {
		t.Errorf("primary call count: got %d want 1", got)
	}
	if got := atomic.LoadInt32(&otherCalls); got != 0 {
		t.Errorf("cross-provider fallback MUST be dropped in anonymized mode; got %d other-provider calls", got)
	}
}

// =====================================================================
// Blind spot 4: M primary providers × N fallback models chain
// =====================================================================

// Realistic supply-chain failure: gpt-4o is bound to TWO upstream providers,
// both 502 simultaneously (e.g. shared infra incident). With AllowFallback
// enabled and a fallback_model configured, the planner must walk both
// primary-model providers first, then cross to the fallback model's
// provider. This was previously tested only with 1 primary + 1 fallback;
// the M×N case wasn't exercised end-to-end.
func newTwoProviderModelFallbackGateway(primaryAURL, primaryBURL, fallbackURL string) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai_a", UpstreamName: "gpt-4o", BaseURL: primaryAURL, Priority: 1},
		{ProviderID: "openai_b", UpstreamName: "gpt-4o", BaseURL: primaryBURL, Priority: 2},
	})
	catalog.InjectSingleModel("gpt-4o-mini", []model.ModelRoute{
		{ProviderID: "openai_c", UpstreamName: "gpt-4o-mini", BaseURL: fallbackURL, Priority: 1},
	})
	catalog.FallbackModels["gpt-4o"] = "gpt-4o-mini"
	allow := true
	catalog.SetRoutePolicyDefaults(map[string]model.RoutePolicy{
		"gpt-4o": {AllowFallback: &allow},
	}, model.RoutePolicy{})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai_a", []model.PoolKey{{ID: "ka", ProviderID: "openai_a", Plaintext: "sk-a", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("openai_b", []model.PoolKey{{ID: "kb", ProviderID: "openai_b", Plaintext: "sk-b", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("openai_c", []model.PoolKey{{ID: "kc", ProviderID: "openai_c", Plaintext: "sk-c", Status: "enabled", Priority: 1}})

	adapters := upstream.NewAdapterRegistry()
	openai := chat.NewOpenAI()
	adapters.RegisterRequest("openai", openai)
	adapters.RegisterResponse("openai", openai)
	for _, pid := range []string{"openai_a", "openai_b", "openai_c"} {
		adapters.RegisterRequest(pid, chat.NewOpenAI())
		adapters.RegisterResponse(pid, chat.NewOpenAI())
	}

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	planner.SetMaxFallbackDepth(1)
	planner.SetCrossProviderFallbackAllowed(true)

	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, nil, nil, adapters, nil)
	dispatcher.SetDisclosurePolicy(configsync.DisclosurePolicy{Mode: "debug"})

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

func TestE2E_Fallback_TwoPrimaryProvidersExhausted_ThenCrossModelSucceeds(t *testing.T) {
	var aCalls, bCalls, cCalls int32

	primaryA := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&aCalls, 1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"A down"}}`))
	}))
	defer primaryA.Close()

	primaryB := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&bCalls, 1)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"B down"}}`))
	}))
	defer primaryB.Close()

	fallbackC := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&cCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "rescued by fallback model"}},
			},
			"usage": map[string]int{"prompt_tokens": 4, "completion_tokens": 5, "total_tokens": 9},
		})
	}))
	defer fallbackC.Close()

	gateway := newIPv4TestServer(t, newTwoProviderModelFallbackGateway(primaryA.URL, primaryB.URL, fallbackC.URL))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	start := time.Now()
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	elapsed := time.Since(start)
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after exhausting both primary providers and falling back to alt model; got %d body=%s",
			resp.StatusCode, respBytes)
	}
	// No backoff sleep between fallback attempts in the hot path —
	// three attempts on a local mock should land well under 300ms.
	// Pre-2026-05-26 behavior was ~1.7s for this chain (500ms after
	// A, 1000ms after B). If this fails, executor reintroduced
	// backoff sleep between (provider, key) plans.
	if elapsed > 300*time.Millisecond {
		t.Errorf("fallback chain across 3 attempts must not block on backoff sleep; elapsed=%s", elapsed)
	}
	if got := atomic.LoadInt32(&aCalls); got != 1 {
		t.Errorf("primary A call count: got %d want 1", got)
	}
	if got := atomic.LoadInt32(&bCalls); got != 1 {
		t.Errorf("primary B call count: got %d want 1", got)
	}
	if got := atomic.LoadInt32(&cCalls); got != 1 {
		t.Errorf("fallback-model provider call count: got %d want 1", got)
	}
	if !strings.Contains(string(respBytes), "rescued by fallback model") {
		t.Errorf("response body should come from the fallback-model upstream; got %s", respBytes)
	}
}

// =====================================================================
// Blind spot 5: NoRetry from upstream layer halts the loop
// =====================================================================

// When the upstream transport layer returns NoRetry=true (missing adapter,
// build_request failure, KMS plaintext gap, etc.), executor must NOT walk
// to the next plan — the failure is local to the gateway and retrying
// won't help. Without this invariant, a misconfigured provider would
// burn the entire plan list on the same gateway-side error.
//
// Trigger: register the openai adapter only for the secondary provider's
// ID, leaving the primary's ProviderID without an adapter. transport.go's
// ResolveRequestAdapterForPlan returns nil → NoRetry=true / 503. The
// next plan (with a real adapter) must NOT be invoked.
func newMissingAdapterGateway(realUpstreamURL string) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "no_adapter_provider", UpstreamName: "gpt-4o", BaseURL: realUpstreamURL, Priority: 1},
		{ProviderID: "has_adapter_provider", UpstreamName: "gpt-4o", BaseURL: realUpstreamURL, Priority: 2},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("no_adapter_provider", []model.PoolKey{{ID: "kna", ProviderID: "no_adapter_provider", Plaintext: "sk-na", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("has_adapter_provider", []model.PoolKey{{ID: "kha", ProviderID: "has_adapter_provider", Plaintext: "sk-ha", Status: "enabled", Priority: 1}})

	// Empty registry (NewAdapterRegistry, not NewDefaultAdapterRegistry)
	// then register an adapter only for the SECOND provider — the first
	// will hit transport.go's "no adapter" path and produce NoRetry=true.
	adapters := upstream.NewAdapterRegistry()
	adapters.RegisterRequest("has_adapter_provider", chat.NewOpenAI())
	adapters.RegisterResponse("has_adapter_provider", chat.NewOpenAI())

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, nil, nil, adapters, nil)
	dispatcher.SetDisclosurePolicy(configsync.DisclosurePolicy{Mode: "debug"})

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

// =====================================================================
// Regression: dead sleep when the last plan fails
// =====================================================================

// executor.go:850's backoff guard was `attempts < maxAttempts` — a global
// retry-budget check, NOT a "still have plans" check, despite the
// comment claiming "skip if this was the last plan". Result: a request
// with a single plan that 5xx'd would sleep ~500ms in the backoff timer
// AFTER the for-loop had nothing left to iterate to, and only THEN
// return 502 to the client. P99 hit for any 1-plan failure path.
//
// This test pins the fix: 1-plan + 5xx must surface the error fast
// (no dead backoff sleep at the end).
func TestE2E_Fallback_SinglePlanFails_NoDeadBackoffSleep(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"boom"}}`))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "sk-1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	start := time.Now()
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	elapsed := time.Since(start)
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	// Mock upstream + dispatch overhead is < 100ms on any reasonable host.
	// The pre-fix bug caused +500ms backoff sleep with nothing to retry.
	// Threshold 300ms gives ~3x headroom over expected mock latency without
	// letting a regression hide. If this fails, executor.go's backoff
	// guard is sleeping when the plans list is already exhausted.
	if elapsed > 300*time.Millisecond {
		t.Errorf("single-plan 5xx must return fast; elapsed=%s (>300ms suggests dead backoff sleep regression)", elapsed)
	}
	if resp.StatusCode == http.StatusOK {
		t.Errorf("upstream 500 must surface as error to client; got 200")
	}
}

func TestE2E_Fallback_NoRetryFromTransport_DoesNotInvokeSecondPlan(t *testing.T) {
	var upstreamCalls int32

	// One shared upstream — if executor were to incorrectly retry the
	// second plan, this would receive a real HTTP request and the count
	// would be 1. The assertion is that NoRetry stops the loop, so the
	// count stays at 0 even though the second plan has a working adapter.
	upstream := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&upstreamCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "should-not-see-this"}},
			},
		})
	}))
	defer upstream.Close()

	gateway := newIPv4TestServer(t, newMissingAdapterGateway(upstream.URL))
	defer gateway.Close()

	// Use a per-test client with a short timeout so a leak (executor
	// looping forever) surfaces as a test failure rather than a hang.
	client := &http.Client{Timeout: 3 * time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gateway.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("gateway request: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	// First plan's adapter is missing → NoRetry=true → executor returns
	// 503 immediately. Should NOT retry the second plan.
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("NoRetry must halt the loop; got 200 (executor incorrectly retried second plan): body=%s", body)
	}
	if got := atomic.LoadInt32(&upstreamCalls); got != 0 {
		t.Errorf("upstream MUST NOT be invoked once first plan returns NoRetry; got %d calls", got)
	}
}
