package routing

import (
	"context"
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// --------------------------------------------------------------------------
// Planner auth-health filter — 2026-05-22 PoolKey runtime degradation
//
// Background: upstream (e.g. sub2api proxy) can revoke a PoolKey out of
// band. Gateway runtime detects this via repeated 401/403 from upstream
// (internal/runtime/auth_health). Planner must skip auth-degraded keys
// the same way it skips cooling / CB-open keys — otherwise repeated
// requests keep hitting the dead key.
//
// Mirrors the same hook point as scopedHealthChecker but uses a separate
// interface so AuthHealth (per-key 401 tracker) stays decoupled from
// ScopedCB (per-route/key 5xx tracker).
// --------------------------------------------------------------------------

// mockAuthHealthChecker returns degraded=true for any key ID in its set.
type mockAuthHealthChecker struct {
	degraded map[string]bool
}

func (m *mockAuthHealthChecker) IsDegraded(poolKeyID string) bool {
	return m.degraded[poolKeyID]
}

// D1: 3 keys, 1 degraded → planner emits 2 plans, skipping the dead one.
func TestDefaultPlanner_AuthHealth_SkipsDegradedKey(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-5.5", []model.ModelRoute{{
		ProviderID: "other", UpstreamName: "gpt-5.5", BaseURL: "http://up", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("other", []model.PoolKey{
		{ID: "k-alpha", ProviderID: "other", Plaintext: "x", Status: "enabled", Priority: 1},
		{ID: "k-beta", ProviderID: "other", Plaintext: "x", Status: "enabled", Priority: 1},
		{ID: "k-gamma", ProviderID: "other", Plaintext: "x", Status: "enabled", Priority: 1},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetAuthHealthChecker(&mockAuthHealthChecker{degraded: map[string]bool{"k-beta": true}})

	rc := &model.RequestContext{Model: "gpt-5.5", APIPath: "/v1/chat/completions", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("expected 2 plans (k-beta filtered), got %d", len(plans))
	}
	for _, p := range plans {
		if p.KeyID == "k-beta" {
			t.Errorf("k-beta is auth_degraded; must not appear in plans")
		}
	}
}

// D2: all keys degraded → no plans + structured error so dispatch can
// emit a precise fail_code instead of a generic "all_keys_cooling".
func TestDefaultPlanner_AuthHealth_AllDegraded_EmitsReasonKeyAuthDegraded(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-5.5", []model.ModelRoute{{
		ProviderID: "other", UpstreamName: "gpt-5.5", BaseURL: "http://up", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("other", []model.PoolKey{
		{ID: "k1", ProviderID: "other", Plaintext: "x", Status: "enabled"},
		{ID: "k2", ProviderID: "other", Plaintext: "x", Status: "enabled"},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	planner.SetAuthHealthChecker(&mockAuthHealthChecker{
		degraded: map[string]bool{"k1": true, "k2": true},
	})

	rc := &model.RequestContext{Model: "gpt-5.5", APIPath: "/v1/chat/completions", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err == nil {
		t.Fatal("expected error when all keys are auth_degraded")
	}
	var pe *PlannerError
	if !errors.As(err, &pe) {
		t.Fatalf("expected *PlannerError, got %T", err)
	}
	if pe.Reason != ReasonKeyAuthDegraded {
		t.Errorf("Reason: got %q want %q", pe.Reason, ReasonKeyAuthDegraded)
	}
}

// D3: nil checker (default state) — existing behavior unchanged
// regression guard for the back-compat path (executor/planner that
// hasn't wired SetAuthHealthChecker).
func TestDefaultPlanner_AuthHealth_NilCheckerBackcompat(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-5.5", []model.ModelRoute{{
		ProviderID: "other", UpstreamName: "gpt-5.5", BaseURL: "http://up", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("other", []model.PoolKey{
		{ID: "k1", ProviderID: "other", Plaintext: "x", Status: "enabled"},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	// Deliberately NOT calling SetAuthHealthChecker.

	rc := &model.RequestContext{Model: "gpt-5.5", APIPath: "/v1/chat/completions", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan with no checker, got %d", len(plans))
	}
}
