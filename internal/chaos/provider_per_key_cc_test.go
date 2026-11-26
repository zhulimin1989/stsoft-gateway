package chaos

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// PR-22AT: When the per-key concurrency slot for key A is exhausted but
// the provider-total budget still has room, the dispatcher must skip
// key A and serve the request from a sibling healthy key B.
//
// Setup: provider_total=10, 2 active keys, min_per_key=2 →
// effective_per_key_cap = ceil(10/2) = 5. We pre-saturate k1's per-key
// counter to 5 via direct limiter Acquire (simulating 5 in-flight
// requests against k1), then send one new request and verify it lands
// on k2.
func TestChaos_PerKeyCC_DeflectsSaturatedKeyToHealthySibling(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{},
			"usage":   map[string]int{"total_tokens": 8},
		})
	}))
	defer up.Close()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
		{ID: "k2", ProviderID: "openai", Plaintext: "s2", Status: "enabled", Priority: 2},
	})

	limiter := engine.NewLocalConcurrencyLimiter()
	// Pre-saturate k1's per-key counter. cap = ceil(10/2) = 5; floor min=2.
	const k1Key = "gw2:cc:provider_key:openai:k1:cc:count"
	const k2Key = "gw2:cc:provider_key:openai:k2:cc:count"
	for i := 0; i < 5; i++ {
		if _, err := limiter.Acquire(context.Background(), k1Key, 5); err != nil {
			t.Fatalf("pre-saturate k1 slot %d: %v", i, err)
		}
	}

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installChaosProviderSnapshot(planner)
	adapters := chaosAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	d := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, nil, limiter, adapters, nil)
	d.SetProviderCCLimits(map[string]int{"openai": 10})
	d.SetProviderCCMinPerKey(2)

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rc := chaosRC()

	d.Dispatch(w, r, rc)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 with k2 fallback after k1 per-key saturation, got %d body=%s",
			w.Code, w.Body.String())
	}
	// k1 must still be at 5 (we never added an in-flight slot for it).
	if got := limiter.Current(k1Key); got != 5 {
		t.Fatalf("k1 per-key counter should remain pre-saturated at 5, got %d", got)
	}
	// k2 must have been used + released, ending at 0.
	if got := limiter.Current(k2Key); got != 0 {
		t.Fatalf("k2 per-key counter should be released to 0, got %d", got)
	}
	if rc.UpstreamKeyID != "k2" {
		t.Fatalf("expected request to land on k2 after k1 per-key reject, got upstream_key_id=%q", rc.UpstreamKeyID)
	}
}

// PR-22AT: pre-saturating both keys to their per-key cap (and exhausting
// the provider-total budget at the same time) must result in an error
// response — there's no healthy slot to deflect to.
func TestChaos_PerKeyCC_AllKeysSaturatedFailsCleanly(t *testing.T) {
	var calls int32
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
		{ID: "k2", ProviderID: "openai", Plaintext: "s2", Status: "enabled", Priority: 2},
	})

	limiter := engine.NewLocalConcurrencyLimiter()
	// Saturate both per-key counters at their cap of 5 each.
	for _, k := range []string{
		"gw2:cc:provider_key:openai:k1:cc:count",
		"gw2:cc:provider_key:openai:k2:cc:count",
	} {
		for i := 0; i < 5; i++ {
			if _, err := limiter.Acquire(context.Background(), k, 5); err != nil {
				t.Fatalf("pre-saturate %s slot %d: %v", k, i, err)
			}
		}
	}

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installChaosProviderSnapshot(planner)
	adapters := chaosAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	d := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, nil, limiter, adapters, nil)
	d.SetProviderCCLimits(map[string]int{"openai": 10})
	d.SetProviderCCMinPerKey(2)

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rc := chaosRC()

	d.Dispatch(w, r, rc)

	if w.Code == http.StatusOK {
		t.Fatalf("expected non-200 when every key is saturated, got %d body=%s", w.Code, w.Body.String())
	}
	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("upstream must not be hit when all per-key slots saturated, got %d calls", got)
	}
}
