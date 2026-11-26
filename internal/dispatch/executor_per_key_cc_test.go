package dispatch

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// PR-22AT: verify the executor wires per-key concurrency on top of
// provider-total concurrency.

func planForKey(provider, key string) model.AttemptPlan {
	return model.AttemptPlan{
		ProviderID:    provider,
		KeyID:         key,
		LogicalModel:  "gpt-4o",
		UpstreamModel: "gpt-4o",
		BaseURL:       "http://localhost",
		APIKey:        "secret",
	}
}

// With provider_total=6 and 3 distinct active keys, ceil(6/3)=2 → per-key
// cap=2 (above min floor). Executor must pass exactly that cap to the
// limiter on the per-key acquire call.
func TestExecutor_PerKeyCC_PassesEffectiveCap(t *testing.T) {
	transport := &stubTransport{}
	e := newTestExecutor(transport)
	limiter := &stubLeaseConcurrencyLimiter{}
	e.ccLimiter = limiter
	e.SetProviderCCLimits(map[string]int{"openai": 6})
	e.SetProviderCCMinPerKey(1)

	rc := model.NewRequestContext(60000)
	// Three distinct active keys for the same provider; transport succeeds
	// on the first plan so only one acquire round runs.
	plans := []model.AttemptPlan{
		planForKey("openai", "key-A"),
		planForKey("openai", "key-B"),
		planForKey("openai", "key-C"),
	}

	if r := e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder()); r == nil || !r.Success {
		t.Fatalf("expected success on first attempt")
	}

	if len(limiter.acquired) != 2 {
		t.Fatalf("expected 2 acquires (provider, provider_key), got %+v", limiter.acquired)
	}
	if limiter.acquired[0] != "gw2:cc:provider:openai:cc:count" || limiter.acquiredLimits[0] != 6 {
		t.Fatalf("expected provider-total acquire with limit=6, got %s limit=%d",
			limiter.acquired[0], limiter.acquiredLimits[0])
	}
	if limiter.acquired[1] != "gw2:cc:provider_key:openai:key-A:cc:count" {
		t.Fatalf("expected per-key acquire on key-A, got %s", limiter.acquired[1])
	}
	if limiter.acquiredLimits[1] != 2 {
		t.Fatalf("expected per-key cap=2 (ceil(6/3)), got %d", limiter.acquiredLimits[1])
	}
}

// With provider_total=3 and 5 distinct keys, ceil(3/5)=1 but min_per_key=2
// floors it to 2. Executor must enforce the floor.
func TestExecutor_PerKeyCC_AppliesMinFloor(t *testing.T) {
	transport := &stubTransport{}
	e := newTestExecutor(transport)
	limiter := &stubLeaseConcurrencyLimiter{}
	e.ccLimiter = limiter
	e.SetProviderCCLimits(map[string]int{"openai": 3})
	e.SetProviderCCMinPerKey(2)

	rc := model.NewRequestContext(60000)
	plans := []model.AttemptPlan{
		planForKey("openai", "k1"),
		planForKey("openai", "k2"),
		planForKey("openai", "k3"),
		planForKey("openai", "k4"),
		planForKey("openai", "k5"),
	}

	if r := e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder()); r == nil || !r.Success {
		t.Fatalf("expected success on first attempt")
	}
	if len(limiter.acquired) < 2 || limiter.acquired[1] != "gw2:cc:provider_key:openai:k1:cc:count" {
		t.Fatalf("expected per-key acquire on k1, got %+v", limiter.acquired)
	}
	if limiter.acquiredLimits[1] != 2 {
		t.Fatalf("expected per-key cap floored to min=2, got %d", limiter.acquiredLimits[1])
	}
}

// When the provider has no concurrency policy, the per-key path is
// skipped entirely: no provider_key Redis key is touched.
func TestExecutor_PerKeyCC_SkippedWhenProviderHasNoLimit(t *testing.T) {
	transport := &stubTransport{}
	e := newTestExecutor(transport)
	limiter := &stubLeaseConcurrencyLimiter{}
	e.ccLimiter = limiter
	// No provider limits configured.
	e.SetProviderCCMinPerKey(1)

	rc := model.NewRequestContext(60000)
	plans := []model.AttemptPlan{planForKey("openai", "key-A")}

	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	for _, k := range limiter.acquired {
		if k == "gw2:cc:provider_key:openai:key-A:cc:count" {
			t.Fatalf("per-key acquire must be skipped when provider has no policy; acquired=%+v", limiter.acquired)
		}
	}
}

// Plans without a KeyID (degenerate / synthetic) must not generate a
// provider_key counter — there's no key identity to enforce against.
func TestExecutor_PerKeyCC_NoKeyIDSkipsPerKey(t *testing.T) {
	transport := &stubTransport{}
	e := newTestExecutor(transport)
	limiter := &stubLeaseConcurrencyLimiter{}
	e.ccLimiter = limiter
	e.SetProviderCCLimits(map[string]int{"openai": 4})
	e.SetProviderCCMinPerKey(1)

	rc := model.NewRequestContext(60000)
	// No KeyID — exercise the empty-string short-circuit.
	plans := []model.AttemptPlan{{
		ProviderID:    "openai",
		LogicalModel:  "gpt-4o",
		UpstreamModel: "gpt-4o",
		BaseURL:       "http://localhost",
	}}

	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	for _, k := range limiter.acquired {
		if k == "gw2:cc:provider_key:openai::cc:count" {
			t.Fatalf("per-key acquire must be skipped when KeyID is empty; acquired=%+v", limiter.acquired)
		}
	}
}

// When the per-key cap is exhausted for key-A, executor must release the
// already-acquired provider-total slot and advance to key-B, where both
// acquires succeed and transport is finally invoked.
func TestExecutor_PerKeyCC_RejectFallsThroughAndReleasesProvider(t *testing.T) {
	transport := &stubTransport{}
	e := newTestExecutor(transport)
	limiter := &stubLeaseConcurrencyLimiter{
		failKeys: map[string]bool{
			"gw2:cc:provider_key:openai:key-A:cc:count": true,
		},
	}
	e.ccLimiter = limiter
	e.SetProviderCCLimits(map[string]int{"openai": 4})
	e.SetProviderCCMinPerKey(1)

	rc := model.NewRequestContext(60000)
	plans := []model.AttemptPlan{
		planForKey("openai", "key-A"),
		planForKey("openai", "key-B"),
	}

	result := e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())
	if result == nil || !result.Success {
		t.Fatalf("expected success on key-B after key-A per-key reject")
	}
	if transport.calls != 1 {
		t.Fatalf("expected transport called exactly once (key-B only), got %d", transport.calls)
	}

	wantAcquired := []string{
		"gw2:cc:provider:openai:cc:count",             // attempt 1: provider
		"gw2:cc:provider_key:openai:key-A:cc:count",   // attempt 1: per-key (rejects)
		"gw2:cc:provider:openai:cc:count",             // attempt 2: provider
		"gw2:cc:provider_key:openai:key-B:cc:count",   // attempt 2: per-key (passes)
	}
	if !sliceEq(limiter.acquired, wantAcquired) {
		t.Fatalf("acquired sequence mismatch: got %+v want %+v", limiter.acquired, wantAcquired)
	}

	// After per-key reject the provider-total slot must be released so
	// other requests / next plans can still claim it. Then on success the
	// final release is per_key, provider (account is empty so skipped).
	wantReleased := []string{
		"gw2:cc:provider:openai:cc:count",           // released after key-A per-key reject
		"gw2:cc:provider_key:openai:key-B:cc:count", // released after key-B success
		"gw2:cc:provider:openai:cc:count",           // released after key-B success
	}
	if !sliceEq(limiter.released, wantReleased) {
		t.Fatalf("released sequence mismatch: got %+v want %+v", limiter.released, wantReleased)
	}

	if rc.FallbackReason != "" {
		t.Fatalf("expected empty FallbackReason on eventual success, got %q", rc.FallbackReason)
	}
}

// countActiveKeysByProvider is the internal helper that feeds N_active.
// Validate distinct-key counting, empty filtering, and multi-provider
// split.
func TestCountActiveKeysByProvider(t *testing.T) {
	plans := []model.AttemptPlan{
		planForKey("openai", "k1"),
		planForKey("openai", "k1"), // duplicate KeyID counts once
		planForKey("openai", "k2"),
		planForKey("anthropic", "k1"),
		{ProviderID: "openai"},     // empty KeyID skipped
		{ProviderID: "", KeyID: "x"}, // empty ProviderID skipped
	}
	got := countActiveKeysByProvider(plans)
	if got["openai"] != 2 {
		t.Fatalf("expected 2 distinct openai keys, got %d", got["openai"])
	}
	if got["anthropic"] != 1 {
		t.Fatalf("expected 1 anthropic key, got %d", got["anthropic"])
	}
	if _, ok := got[""]; ok {
		t.Fatalf("empty provider must not appear in result")
	}
}

// Runtime snapshot must persist the min-per-key setting alongside the
// existing CC limits.
func TestExecutor_RuntimeSnapshotKeepsMinPerKey(t *testing.T) {
	e := newTestExecutor(&stubTransport{})
	e.SetProviderCCLimits(map[string]int{"openai": 4})
	e.SetProviderCCMinPerKey(3)

	rt := e.runtime()
	if rt.providerCCMinPerKey != 3 {
		t.Fatalf("expected providerCCMinPerKey=3 in runtime snapshot, got %d", rt.providerCCMinPerKey)
	}

	// Subsequent unrelated mutator must not lose the min setting.
	e.SetAttemptTimeoutMs(100)
	rt = e.runtime()
	if rt.providerCCMinPerKey != 3 {
		t.Fatalf("expected providerCCMinPerKey=3 retained after unrelated setter, got %d", rt.providerCCMinPerKey)
	}
}
