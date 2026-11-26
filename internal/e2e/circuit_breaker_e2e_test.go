package e2e

import (
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/runtime"
)

func cbPlan(provider, _ string, key, baseURL, upstreamModel string) model.AttemptPlan {
	return model.AttemptPlan{
		ProviderID:    provider,
		KeyID:         key,
		BaseURL:       baseURL,
		UpstreamModel: upstreamModel,
	}
}

func fail5xx() *model.UpstreamResult { return &model.UpstreamResult{StatusCode: 500} }
func succeed() *model.UpstreamResult { return &model.UpstreamResult{Success: true, StatusCode: 200} }

func cbRoute(provider, baseURL, upstreamName string) model.ModelRoute {
	return model.ModelRoute{
		ProviderID:   provider,
		BaseURL:      baseURL,
		UpstreamName: upstreamName,
	}
}

func cbKey(keyID, _ string) model.PoolKey {
	return model.PoolKey{ID: keyID}
}

// Scenario A: single key failure does not affect sibling keys under same provider.
func TestCB_ScenarioA_SingleKeyFailureIsolated(t *testing.T) {
	cb := runtime.NewScopedCB(runtime.ScopedCBConfig{
		PromoteToProviderModel: 2,
		PromoteToProviderEndpt: 2,
	})

	plan1 := cbPlan("anthropic", "acc1", "k1", "https://api.anthropic.com", "claude-3-5-sonnet")
	plan2 := cbPlan("anthropic", "acc1", "k2", "https://api.anthropic.com", "claude-3-5-sonnet")
	route := cbRoute("anthropic", "https://api.anthropic.com", "claude-3-5-sonnet")

	_ = plan2 // plan2 is used implicitly via cbKey("k2", "acc1") below

	// Trip k1's key-route CB
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan1, fail5xx())
	}

	// k1 should be unhealthy
	if cb.IsKeyHealthy(route, cbKey("k1", "acc1")) {
		t.Fatal("k1 should be unhealthy after 5 failures")
	}

	// k2 should remain healthy (different key-route scope)
	if !cb.IsKeyHealthy(route, cbKey("k2", "acc1")) {
		t.Fatal("k2 must remain healthy — single key failure must not affect siblings")
	}

	// provider-model should remain healthy (only 1 key-route open, threshold=2)
	if !cb.IsRouteHealthy(route) {
		t.Fatal("route should remain healthy — only 1 key-route open, promoteToProviderModel=2 not triggered")
	}
}

// Scenario B: two sibling keys failing under the same (provider, model)
// promotes to provider-model, making the route unhealthy.
// PR-22AU+AW+AY: promotion goes keyRoute → providerModel directly (the
// accountModel intermediate tier was retired).
func TestCB_ScenarioB_PromotionToProviderModelBlocksRoute(t *testing.T) {
	cb := runtime.NewScopedCB(runtime.ScopedCBConfig{
		PromoteToProviderModel: 2,
		PromoteToProviderEndpt: 2,
	})

	route := cbRoute("anthropic", "https://api.anthropic.com", "claude-3-5-sonnet")

	// Fail two distinct keys under the same provider+model → providerModel promotes.
	for _, keyID := range []string{"k1", "k2"} {
		for i := 0; i < 5; i++ {
			cb.RecordResult(cbPlan("anthropic", "acc1", keyID, "https://api.anthropic.com", "claude-3-5-sonnet"), fail5xx())
		}
	}

	if cb.IsRouteHealthy(route) {
		t.Fatal("route should be unhealthy: provider-model CB should be Open after 2 key-routes opened under same (provider, model)")
	}
}

// Scenario C: CB recovers after openDuration elapses and successes are recorded.
func TestCB_ScenarioC_Recovery(t *testing.T) {
	// Use very short openDuration for test speed
	krCfg := runtime.CBConfig{
		Window:        10,
		FailThreshold: 5,
		MinRequests:   5,
		RecoveryCount: 2,
		OpenDuration:  80 * time.Millisecond,
		ProbeLimit:    1,
	}
	cb := runtime.NewScopedCB(runtime.ScopedCBConfig{
		PromoteToProviderModel: 10, // high threshold: no promotion during this test
		KeyRoute:               krCfg,
	})

	plan := cbPlan("openai", "acc1", "k1", "https://api.openai.com", "gpt-4o")
	route := cbRoute("openai", "https://api.openai.com", "gpt-4o")
	key := cbKey("k1", "acc1")

	// Trip the CB
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan, fail5xx())
	}
	if cb.IsKeyHealthy(route, key) {
		t.Fatal("key should be unhealthy after 5 failures")
	}

	// Wait for openDuration → CB transitions to HalfOpen
	time.Sleep(100 * time.Millisecond)

	// Now IsKeyHealthy should return true (HalfOpen allows probes)
	if !cb.IsKeyHealthy(route, key) {
		t.Fatal("key should be in HalfOpen after openDuration elapsed")
	}

	// Record recoveryCount successes
	for i := 0; i < 2; i++ {
		if cb.TryAcquireProbe(plan) {
			cb.RecordResult(plan, succeed())
		}
	}

	// CB should now be Closed
	if !cb.IsKeyHealthy(route, key) {
		t.Fatal("key should be healthy after recovery")
	}
}
