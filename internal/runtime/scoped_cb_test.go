package runtime

import (
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

func makePlan(provider, key, baseURL, upstreamModel string) model.AttemptPlan {
	return model.AttemptPlan{
		ProviderID:    provider,
		KeyID:         key,
		BaseURL:       baseURL,
		UpstreamModel: upstreamModel,
	}
}

func r5xx() *model.UpstreamResult { return &model.UpstreamResult{StatusCode: 500} }
func r401() *model.UpstreamResult { return &model.UpstreamResult{StatusCode: 401} }
func r400() *model.UpstreamResult { return &model.UpstreamResult{StatusCode: 400} }
func r200() *model.UpstreamResult { return &model.UpstreamResult{Success: true, StatusCode: 200} }
// r429/r403 helpers moved to scoped_cb_classify_test.go since the
// per-class scoping behaviour requires body / RetryAfter to be set.

func TestScopedCB_SuccessRecordsOnKeyRoute(t *testing.T) {
	cb := testScopedCB()
	plan := makePlan("openai", "k1", "https://api.openai.com", "gpt-4o")
	// Trip the CB, then record a success in HalfOpen and verify it progresses recovery
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan, r5xx())
	}
	cb.keyRoute.AdvanceToHalfOpen(KeyRouteScope(plan))
	cb.RecordResult(plan, r200())
	// probeSuccess incremented — CB is now in recovery path, not re-opened
	entry := cb.keyRoute.entries[KeyRouteScope(plan)]
	if entry == nil {
		t.Fatal("entry should exist after recording")
	}
	if entry.state == StateOpen {
		t.Fatal("state should not be Open after success in HalfOpen")
	}
}

func testScopedCB() *ScopedCB {
	return NewScopedCB(ScopedCBConfig{
		PromoteToProviderModel: 2,
		PromoteToProviderEndpt: 2,
	})
}

func TestScopedCB_5xxTripsKeyRoute(t *testing.T) {
	cb := testScopedCB()
	plan := makePlan("anthropic", "k1", "https://api.anthropic.com", "claude-3")
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan, r5xx())
	}
	if cb.keyRoute.IsHealthy(KeyRouteScope(plan)) {
		t.Fatal("key-route CB should be Open after 5×5xx")
	}
	// provider-model must NOT be promoted yet (only 1 key failed, threshold=2)
	if !cb.providerModel.IsHealthy(ProviderModelScope(plan)) {
		t.Fatal("provider-model must remain Closed when only 1 key-route is Open")
	}
}

func TestScopedCB_401Quarantines(t *testing.T) {
	cb := testScopedCB()
	plan := makePlan("openai", "k1", "https://api.openai.com", "gpt-4o")
	cb.RecordResult(plan, r401())
	if cb.keyRoute.IsHealthy(KeyRouteScope(plan)) {
		t.Fatal("key should be quarantined after 401")
	}
}

// TestScopedCB_Snapshot_OnlyNonHealthyEntries covers the admindebug
// CB tab feed: Closed entries should be excluded, but Open / HalfOpen
// / quarantined entries across all four layers must appear under
// the correct layer slice.
func TestScopedCB_Snapshot_OnlyNonHealthyEntries(t *testing.T) {
	cb := testScopedCB()
	healthy := makePlan("openai", "k_good", "https://api.openai.com", "gpt-4o")
	quarantined := makePlan("openai", "k_bad", "https://api.openai.com", "gpt-4o")
	tripped := makePlan("anthropic", "k1", "https://api.anthropic.com", "claude-3")

	// Healthy: success on keyRoute should not appear in snapshot.
	cb.RecordResult(healthy, r200())
	// Quarantined: 401 -> Quarantine(keyRoute).
	cb.RecordResult(quarantined, r401())
	// Tripped: 5×5xx -> keyRoute Open (RecordFailure path).
	for i := 0; i < 5; i++ {
		cb.RecordResult(tripped, r5xx())
	}
	// Also trip providerEndpoint directly so we exercise the pe layer.
	cb.providerEndpt.ForceOpen(ProviderEndptScope(tripped))

	snap := cb.Snapshot()

	if len(snap.KeyRoute) != 2 {
		t.Fatalf("expected 2 non-healthy keyRoute entries, got %d", len(snap.KeyRoute))
	}
	var sawQuarantined, sawOpen bool
	for _, e := range snap.KeyRoute {
		if e.Quarantined && e.State == "open" {
			sawQuarantined = true
		}
		if !e.Quarantined && e.State == "open" {
			sawOpen = true
		}
	}
	if !sawQuarantined {
		t.Fatal("expected one quarantined keyRoute entry in snapshot")
	}
	if !sawOpen {
		t.Fatal("expected one Open keyRoute entry (non-quarantined) in snapshot")
	}
	if len(snap.ProviderEndpt) != 1 {
		t.Fatalf("expected 1 providerEndpoint entry, got %d", len(snap.ProviderEndpt))
	}
}

// TestScopedCB_Unquarantine_DispatchesByScopeLabel covers the
// admin-debug escape hatch wiring: a single Unquarantine(scope, key)
// call must reach the correct tracker layer.
func TestScopedCB_Unquarantine_DispatchesByScopeLabel(t *testing.T) {
	cb := testScopedCB()
	plan := makePlan("openai", "k1", "https://api.openai.com", "gpt-4o")

	// Quarantine keyRoute then unquarantine via the scope label.
	cb.RecordResult(plan, r401())
	if cb.keyRoute.IsHealthy(KeyRouteScope(plan)) {
		t.Fatal("key should be quarantined after 401")
	}
	if !cb.Unquarantine("kr", KeyRouteScope(plan)) {
		t.Fatal("Unquarantine(kr, ...) should return true")
	}
	if !cb.keyRoute.IsHealthy(KeyRouteScope(plan)) {
		t.Fatal("keyRoute should be healthy after unquarantine")
	}

	// Quarantine providerModel directly and clear via "pm" label.
	pmKey := ProviderModelScope(plan)
	cb.providerModel.Quarantine(pmKey)
	if cb.providerModel.IsHealthy(pmKey) {
		t.Fatal("providerModel must be unhealthy after direct quarantine")
	}
	if !cb.Unquarantine("pm", pmKey) {
		t.Fatal("Unquarantine(pm, ...) should return true")
	}
	if !cb.providerModel.IsHealthy(pmKey) {
		t.Fatal("providerModel should be healthy after unquarantine")
	}

	// Unknown scope returns false.
	if cb.Unquarantine("xx", "anything") {
		t.Fatal("Unquarantine with unknown scope must return false")
	}
}

// 429/403 behaviour is exercised in detail by scoped_cb_classify_test.go;
// the older "429 is no-op" / "403 trips key-route" assertions matched the
// pre-ErrorClass mapping and are deliberately replaced there.

func TestScopedCB_400DoesNotTouchCB(t *testing.T) {
	cb := testScopedCB()
	plan := makePlan("openai", "k1", "https://api.openai.com", "gpt-4o")
	for i := 0; i < 10; i++ {
		cb.RecordResult(plan, r400())
	}
	if !cb.keyRoute.IsHealthy(KeyRouteScope(plan)) {
		t.Fatal("400 must not affect CB")
	}
}

// PR-22AU+AW+AY: promotion now jumps keyRoute → providerModel directly
// (the accountModel intermediate tier was retired). Threshold is
// PromoteToProviderModel = 2 by default.
func TestScopedCB_PromotionToProviderModel(t *testing.T) {
	cb := testScopedCB()
	plan1 := makePlan("anthropic", "k1", "https://api.anthropic.com", "claude-3")
	plan2 := makePlan("anthropic", "k2", "https://api.anthropic.com", "claude-3")
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan1, r5xx())
	}
	// Only 1 key-route Open — no promotion yet.
	if !cb.providerModel.IsHealthy(ProviderModelScope(plan1)) {
		t.Fatal("must not promote after only 1 key-route Open")
	}
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan2, r5xx())
	}
	// Now 2 key-routes Open under the same (provider, base, upstream model) —
	// providerModel should trip.
	if cb.providerModel.IsHealthy(ProviderModelScope(plan1)) {
		t.Fatal("provider-model should be Open after 2 key-route failures under same (provider, model)")
	}
}

// Promotion stays scoped to a single (provider, base_url, upstream_model).
// Failures on a different model under the same provider must not trip an
// unrelated providerModel.
func TestScopedCB_PromotionDoesNotCrossModels(t *testing.T) {
	cb := testScopedCB()
	plan1 := makePlan("anthropic", "k1", "https://api.anthropic.com", "claude-3")
	plan2 := makePlan("anthropic", "k2", "https://api.anthropic.com", "claude-haiku")
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan1, r5xx())
		cb.RecordResult(plan2, r5xx())
	}
	// Each (provider, model) cohort has only one key-route Open, so neither
	// providerModel scope should trip.
	if !cb.providerModel.IsHealthy(ProviderModelScope(plan1)) {
		t.Fatal("claude-3 provider-model must stay Closed (only 1 kr under it)")
	}
	if !cb.providerModel.IsHealthy(ProviderModelScope(plan2)) {
		t.Fatal("claude-haiku provider-model must stay Closed (only 1 kr under it)")
	}
}

func TestScopedCB_TransitionCallbackFiredOnPromotion(t *testing.T) {
	cb := testScopedCB()
	var scopes []string
	cb.SetTransitionCallback(func(scope, key string, old, new CircuitState, _ time.Duration) {
		scopes = append(scopes, scope+":"+new.String())
	})
	plan1 := makePlan("anthropic", "k1", "https://api.anthropic.com", "claude-3")
	plan2 := makePlan("anthropic", "k2", "https://api.anthropic.com", "claude-3")
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan1, r5xx())
		cb.RecordResult(plan2, r5xx())
	}
	found := map[string]bool{}
	for _, s := range scopes {
		found[s] = true
	}
	if !found["kr:open"] {
		t.Fatalf("expected kr:open transition, got: %v", scopes)
	}
	if !found["pm:open"] {
		t.Fatalf("expected pm:open transition after promotion, got: %v", scopes)
	}
}

func TestScopedCB_SetStateFromRemoteRoutesToCorrectTracker(t *testing.T) {
	cb := testScopedCB()
	cb.SetStateFromRemote("kr", "kr:anthropic:acc1:k1:url:model", StateOpen)
	if cb.keyRoute.IsHealthy("kr:anthropic:acc1:k1:url:model") {
		t.Fatal("key-route should be Open after SetStateFromRemote")
	}
	cb.SetStateFromRemote("pm", "pm:anthropic:url:model", StateOpen)
	if cb.providerModel.IsHealthy("pm:anthropic:url:model") {
		t.Fatal("provider-model should be Open after SetStateFromRemote")
	}
}

func TestScopedCB_IsRouteHealthy(t *testing.T) {
	cb := testScopedCB()
	route := model.ModelRoute{
		ProviderID:   "openai",
		BaseURL:      "https://api.openai.com",
		UpstreamName: "gpt-4o",
	}
	if !cb.IsRouteHealthy(route) {
		t.Fatal("fresh route should be healthy")
	}
	pmKey := "pm:" + route.ProviderID + ":" + route.BaseURL + ":" + route.UpstreamName
	cb.providerModel.ForceOpen(pmKey)
	if cb.IsRouteHealthy(route) {
		t.Fatal("route should be unhealthy when provider-model CB is Open")
	}
}

func TestScopedCB_IsKeyHealthy(t *testing.T) {
	cb := testScopedCB()
	route := model.ModelRoute{
		ProviderID:   "openai",
		BaseURL:      "https://api.openai.com",
		UpstreamName: "gpt-4o",
	}
	key := model.PoolKey{ID: "k1"}
	if !cb.IsKeyHealthy(route, key) {
		t.Fatal("fresh key should be healthy")
	}
	plan := makePlan(route.ProviderID, key.ID, route.BaseURL, route.UpstreamName)
	cb.keyRoute.ForceOpen(KeyRouteScope(plan))
	if cb.IsKeyHealthy(route, key) {
		t.Fatal("key should be unhealthy when key-route CB is Open")
	}
}

func TestScopedCB_HandleResult_ReopensHalfOpenProviderScopes(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{
		KeyRoute:      CBConfig{Window: 5, FailThreshold: 5, MinRequests: 5, RecoveryCount: 1, OpenDuration: time.Second, ProbeLimit: 1},
		ProviderModel: CBConfig{Window: 5, FailThreshold: 5, MinRequests: 5, RecoveryCount: 1, OpenDuration: time.Second, ProbeLimit: 1},
		ProviderEndpt: CBConfig{Window: 5, FailThreshold: 5, MinRequests: 5, RecoveryCount: 1, OpenDuration: time.Second, ProbeLimit: 1},
	})
	plan := makePlan("openai", "k1", "https://api.openai.com", "gpt-4o")

	cb.SetStateFromRemote("pm", ProviderModelScope(plan), StateHalfOpen)
	cb.SetStateFromRemote("pe", ProviderEndptScope(plan), StateHalfOpen)

	lease, ok := cb.TryAcquireProbes(plan)
	if !ok || lease == nil {
		t.Fatal("expected half-open provider probes to be acquired")
	}

	cb.HandleResult(plan, r5xx(), lease)

	if cb.providerModel.State(ProviderModelScope(plan)) != StateOpen {
		t.Fatal("provider-model half-open probe failure should reopen the breaker")
	}
	if cb.providerEndpt.State(ProviderEndptScope(plan)) != StateOpen {
		t.Fatal("provider-endpoint half-open probe failure should reopen the breaker")
	}
}

func TestScopedCB_HandleResult_ClosesHalfOpenProviderScopesOnSuccess(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{
		KeyRoute:      CBConfig{Window: 5, FailThreshold: 5, MinRequests: 5, RecoveryCount: 1, OpenDuration: time.Second, ProbeLimit: 1},
		ProviderModel: CBConfig{Window: 5, FailThreshold: 5, MinRequests: 5, RecoveryCount: 1, OpenDuration: time.Second, ProbeLimit: 1},
		ProviderEndpt: CBConfig{Window: 5, FailThreshold: 5, MinRequests: 5, RecoveryCount: 1, OpenDuration: time.Second, ProbeLimit: 1},
	})
	plan := makePlan("openai", "k1", "https://api.openai.com", "gpt-4o")

	cb.SetStateFromRemote("pm", ProviderModelScope(plan), StateHalfOpen)
	cb.SetStateFromRemote("pe", ProviderEndptScope(plan), StateHalfOpen)

	lease, ok := cb.TryAcquireProbes(plan)
	if !ok || lease == nil {
		t.Fatal("expected half-open provider probes to be acquired")
	}

	cb.HandleResult(plan, r200(), lease)

	if cb.providerModel.State(ProviderModelScope(plan)) != StateClosed {
		t.Fatal("provider-model half-open probe success should close the breaker when RecoveryCount=1")
	}
	if cb.providerEndpt.State(ProviderEndptScope(plan)) != StateClosed {
		t.Fatal("provider-endpoint half-open probe success should close the breaker when RecoveryCount=1")
	}
}
