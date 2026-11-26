package routing

import (
	"context"
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// TestPlanner_IsEnabledFilter_BasicMix locks the core layer-separation
// behavior introduced 2026-05-25 (commit 2af3888): keys whose admin
// status != enabled MUST be filtered at planner time, NOT during
// upstream dispatch where they'd pollute CB / cooling / auth_health
// state with gateway-internal config failures.
//
// Without this filter, an admin-disabled / decrypt_failed key with
// empty Plaintext gets dispatched, returns 401 from upstream,
// CB Quarantine fires, and ModelProber can't recover (no plaintext
// to probe with) — the user-reported "key stuck in admindebug" bug.
func TestPlanner_IsEnabledFilter_BasicMix(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      "http://x",
		Priority:     1,
	}})

	pool := model.NewKeyPool()
	pool.SwapKeys(
		map[string][]model.PoolKey{
			"openai": {
				{ID: "good", ProviderID: "openai", Plaintext: "sk-ok", Status: "enabled", Priority: 1},
				{ID: "disabled-admin", ProviderID: "openai", Plaintext: "sk-d", Status: "disabled", Priority: 1},
				{ID: "decrypt-failed", ProviderID: "openai", Plaintext: "", Status: "decrypt_failed", Priority: 1},
				{ID: "auth-degraded", ProviderID: "openai", Plaintext: "sk-a", Status: "auth_degraded", Priority: 1},
			},
		},
	)

	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("expected plans when one key is usable, got err: %v", err)
	}
	if len(plans) == 0 {
		t.Fatal("expected at least one plan")
	}
	for _, p := range plans {
		if p.KeyID != "good" {
			t.Errorf("planner picked KeyID=%s; only 'good' is admin-enabled — unusable keys leaked past IsEnabled filter", p.KeyID)
		}
	}
}

// All-unusable provider — planner must return PlannerError with
// Reason=ReasonKeyUnusable and Attrs carrying the runbook-actionable
// unusable_reason (decrypt_failed / admin_disabled / auth_degraded).
// This is the wire-shape contract that dispatch.go's switch relies on
// to render HTTP 503 code=key_unusable with Metadata.unusable_reason
// instead of the opaque "provider_circuit_open".
func TestPlanner_IsEnabledFilter_AllUnusable_AttrsActionable(t *testing.T) {
	cases := []struct {
		name       string
		status     string
		wantReason string
	}{
		{"all_decrypt_failed", "decrypt_failed", "decrypt_failed"},
		{"all_disabled", "disabled", "admin_disabled"},
		{"all_auth_degraded", "auth_degraded", "auth_degraded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			catalog := model.NewModelCatalog()
			catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
				ProviderID:   "openai",
				UpstreamName: "gpt-4o",
				BaseURL:      "http://x",
				Priority:     1,
			}})
			pool := model.NewKeyPool()
			pool.SwapKeys(
				map[string][]model.PoolKey{
					"openai": {
						{ID: "k1", ProviderID: "openai", Plaintext: "", Status: tc.status, Priority: 1, Alias: "alias-1"},
						{ID: "k2", ProviderID: "openai", Plaintext: "", Status: tc.status, Priority: 1},
					},
				},
			)
			planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
			installProtocolBindingTestSnapshot(planner)
			rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
			_, err := planner.Plan(context.Background(), rc, catalog, pool)
			if err == nil {
				t.Fatal("expected PlannerError when all keys unusable, got nil — IsEnabled filter must reject this provider")
			}
			var pe *PlannerError
			if !errors.As(err, &pe) {
				t.Fatalf("expected *PlannerError, got %T: %v", err, err)
			}
			if pe.Reason != ReasonKeyUnusable {
				t.Errorf("expected Reason=ReasonKeyUnusable, got %s", pe.Reason)
			}
			if got, _ := pe.Attrs["unusable_reason"].(string); got != tc.wantReason {
				t.Errorf("Attrs.unusable_reason = %q, want %q (dispatch.go renders this to the client as Metadata.unusable_reason)", got, tc.wantReason)
			}
			if got, _ := pe.Attrs["key_status"].(string); got != tc.status {
				t.Errorf("Attrs.key_status = %q, want %q", got, tc.status)
			}
		})
	}
}

// Race window: status=enabled but Plaintext is empty (KMS reload mid-flight).
// planner's IsEnabled() check passes — this is intentional, see commit 2af3888
// comment. The downstream safety net is HTTPTransport.Do (commit 032f131)
// which catches empty APIKey before sending an empty-Authorization request
// upstream, preventing CB pollution. This test locks the planner half of
// that contract so a future refactor doesn't accidentally make planner
// strict (which would break unit tests that don't set Plaintext) AND
// doesn't accidentally make planner loose (which would let admin-disabled
// keys through).
func TestPlanner_IsEnabledFilter_EnabledButEmptyPlaintext_PassesPlanner(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      "http://x",
		Priority:     1,
	}})
	pool := model.NewKeyPool()
	pool.SwapKeys(
		map[string][]model.PoolKey{
			"openai": {
				{ID: "race", ProviderID: "openai", Plaintext: "", Status: "enabled", Priority: 1},
			},
		},
	)
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)
	rc := &model.RequestContext{Model: "gpt-4o", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("planner should accept enabled-but-empty-plaintext keys (transport safety net handles it downstream); got: %v", err)
	}
	if len(plans) == 0 || plans[0].KeyID != "race" {
		t.Fatalf("expected the race key to be planned, got plans=%+v", plans)
	}
	// Downstream contract: APIKey passed through from k.Plaintext, must be empty here.
	if plans[0].APIKey != "" {
		t.Errorf("plan.APIKey = %q, want empty (race-case fixture); transport safety net relies on this", plans[0].APIKey)
	}
}

// IsEnabled() / IsUsable() / UnusableReason() unit-level contract — locks
// the model layer's helpers that the planner relies on.
func TestPoolKey_IsEnabled_IsUsable_UnusableReason(t *testing.T) {
	cases := []struct {
		name        string
		status      string
		plaintext   string
		wantEnabled bool
		wantUsable  bool
		wantReason  string
	}{
		{"enabled with plaintext", "enabled", "sk-x", true, true, ""},
		{"enabled empty plaintext (KMS race)", "enabled", "", true, false, "plaintext_unavailable"},
		{"admin disabled", "disabled", "sk-x", false, false, "admin_disabled"},
		{"decrypt_failed", "decrypt_failed", "", false, false, "decrypt_failed"},
		{"auth_degraded runtime", "auth_degraded", "sk-x", false, false, "auth_degraded"},
		{"unknown status", "weird", "sk-x", false, false, "status_weird"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			k := &model.PoolKey{Status: tc.status, Plaintext: tc.plaintext}
			if got := k.IsEnabled(); got != tc.wantEnabled {
				t.Errorf("IsEnabled() = %v, want %v", got, tc.wantEnabled)
			}
			if got := k.IsUsable(); got != tc.wantUsable {
				t.Errorf("IsUsable() = %v, want %v", got, tc.wantUsable)
			}
			if got := k.UnusableReason(); got != tc.wantReason {
				t.Errorf("UnusableReason() = %q, want %q", got, tc.wantReason)
			}
		})
	}
}

// Nil receiver safety — defensive code paths.
func TestPoolKey_IsEnabled_NilSafe(t *testing.T) {
	var k *model.PoolKey
	if k.IsEnabled() {
		t.Error("nil PoolKey must report IsEnabled=false")
	}
	if k.IsUsable() {
		t.Error("nil PoolKey must report IsUsable=false")
	}
	if r := k.UnusableReason(); r != "nil_key" {
		t.Errorf("nil PoolKey UnusableReason()=%q, want nil_key", r)
	}
}
