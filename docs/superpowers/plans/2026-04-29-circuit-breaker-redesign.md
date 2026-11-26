# Circuit Breaker Redesign Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace provider-level circuit breaker with four-scope ScopedCB (key-route → account-model → provider-model → provider-endpoint), fix distributed state sync, improve planner diagnostics, and add model-level health probing.

**Architecture:** New `CBTracker` (generic ring-buffer state machine) underpins `ScopedCB` which aggregates four scope levels with automatic promotion. All local state transitions fire through a single `onTransition` callback that syncs Redis + PubSub. `ScopedHealthFilter` replaces `HealthFilter` in the planner pipeline. `ModelProber` probes Open key-routes with real minimal requests instead of base-URL GETs.

**Tech Stack:** Go 1.25, `sync.RWMutex`, `go-redis/v9`, existing `upstream.Transport`, `upstream.AdapterRegistry`, `model.AttemptPlan`, `model.ModelRoute`, `model.PoolKey`.

---

## File Map

| Action | File | Responsibility |
|--------|------|---------------|
| Create | `internal/runtime/cb_tracker.go` | Generic ring-buffer + state machine, scope-agnostic |
| Create | `internal/runtime/cb_tracker_test.go` | Unit tests for CBTracker |
| Create | `internal/runtime/scoped_cb.go` | Four-layer aggregation, error classification, promotion logic |
| Create | `internal/runtime/scoped_cb_test.go` | Unit tests for ScopedCB |
| Create | `internal/runtime/model_prober.go` | Model-level active health probing |
| Create | `internal/runtime/model_prober_test.go` | Unit tests for ModelProber |
| Create | `internal/routing/errors.go` | FilterReason + PlannerError types |
| Modify | `internal/routing/interfaces.go` | ScopedHealthChecker interface + ScopedHealthFilter |
| Modify | `internal/runtime/health_prober.go` | SetState→SetStateFromRemote alias; probeOpen fix |
| Modify | `internal/routing/planner.go` | Integrate ScopedHealthChecker; return PlannerError |
| Modify | `internal/dispatch/executor.go` | Add scopedCB field; replace RecordSuccess/Failure calls |
| Modify | `internal/dispatch/dispatch.go` | Add handlePlannerError; errors.As on plan error |
| Modify | `internal/runtime/config_subscriber.go` | Support new scope:key:state PubSub format |
| Modify | `cmd/gateway/wire_dispatch.go` | Wire ScopedCB, ScopedHealthFilter, ModelProber |
| Create | `internal/e2e/circuit_breaker_e2e_test.go` | E2E: scenario A/B/C |

---

## Task 1: CBTracker — generic circuit-breaker state machine

**Files:**
- Create: `internal/runtime/cb_tracker.go`
- Create: `internal/runtime/cb_tracker_test.go`

- [ ] **Step 1.1 — Write failing tests**

```go
// internal/runtime/cb_tracker_test.go
package runtime

import (
	"testing"
	"time"
)

func newTestTracker(window, failThreshold, recoveryCount int, openDuration time.Duration) *CBTracker {
	return NewCBTracker("test", CBConfig{
		Window:        window,
		FailThreshold: failThreshold,
		MinRequests:   failThreshold,
		RecoveryCount: recoveryCount,
		OpenDuration:  openDuration,
		ProbeLimit:    1,
	})
}

func TestCBTracker_ClosedToOpen(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 30*time.Second)
	for i := 0; i < 5; i++ {
		tr.RecordFailure("k1")
	}
	if tr.IsHealthy("k1") {
		t.Fatal("expected CB open after 5 failures")
	}
}

func TestCBTracker_MinRequestsProtection(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 30*time.Second)
	for i := 0; i < 4; i++ {
		tr.RecordFailure("k1")
	}
	if !tr.IsHealthy("k1") {
		t.Fatal("CB must not open before minRequests reached")
	}
}

func TestCBTracker_OpenToHalfOpen(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 50*time.Millisecond)
	for i := 0; i < 5; i++ {
		tr.RecordFailure("k1")
	}
	time.Sleep(60 * time.Millisecond)
	if !tr.IsHealthy("k1") {
		t.Fatal("CB should transition to HalfOpen after openDuration")
	}
}

func TestCBTracker_HalfOpenToClosedOnRecovery(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 50*time.Millisecond)
	for i := 0; i < 5; i++ {
		tr.RecordFailure("k1")
	}
	time.Sleep(60 * time.Millisecond)
	tr.IsHealthy("k1") // trigger HalfOpen transition
	for i := 0; i < 3; i++ {
		tr.TryAcquireProbe("k1")
		tr.RecordSuccess("k1")
	}
	if !tr.IsHealthy("k1") {
		t.Fatal("CB should be Closed after recoveryCount successes")
	}
}

func TestCBTracker_HalfOpenToOpenOnProbeFail(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 50*time.Millisecond)
	for i := 0; i < 5; i++ {
		tr.RecordFailure("k1")
	}
	time.Sleep(60 * time.Millisecond)
	tr.IsHealthy("k1")
	tr.TryAcquireProbe("k1")
	tr.RecordFailure("k1")
	if tr.IsHealthy("k1") {
		t.Fatal("CB should re-open after probe failure")
	}
}

func TestCBTracker_ProbeLimitEnforced(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 50*time.Millisecond)
	for i := 0; i < 5; i++ {
		tr.RecordFailure("k1")
	}
	time.Sleep(60 * time.Millisecond)
	tr.IsHealthy("k1")
	ok1 := tr.TryAcquireProbe("k1")
	ok2 := tr.TryAcquireProbe("k1")
	if !ok1 {
		t.Fatal("first probe must succeed")
	}
	if ok2 {
		t.Fatal("second probe must fail when probeLimit=1")
	}
}

func TestCBTracker_SetStateFromRemoteNoCallback(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 30*time.Second)
	var called bool
	tr.SetTransitionFunc(func(scope, key string, old, new CircuitState) { called = true })
	tr.SetStateFromRemote("k1", StateOpen)
	if called {
		t.Fatal("SetStateFromRemote must not trigger transition callback")
	}
	if tr.IsHealthy("k1") {
		t.Fatal("key should be Open after SetStateFromRemote")
	}
}

func TestCBTracker_AdvanceToHalfOpenFiresCallback(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 30*time.Second)
	tr.ForceOpen("k1")
	var fired bool
	tr.SetTransitionFunc(func(scope, key string, old, new CircuitState) {
		if new == StateHalfOpen {
			fired = true
		}
	})
	tr.AdvanceToHalfOpen("k1")
	if !fired {
		t.Fatal("AdvanceToHalfOpen should fire transition callback")
	}
}

func TestCBTracker_QuarantineIsPermanent(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 10*time.Millisecond)
	tr.Quarantine("k1")
	time.Sleep(20 * time.Millisecond)
	if tr.IsHealthy("k1") {
		t.Fatal("quarantined key must always be unhealthy")
	}
}

func TestCBTracker_CountOpenWithPrefix(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 30*time.Second)
	tr.ForceOpen("prefix:a:1")
	tr.ForceOpen("prefix:a:2")
	tr.ForceOpen("prefix:b:1")
	if got := tr.CountOpen("prefix:a:"); got != 2 {
		t.Fatalf("expected 2, got %d", got)
	}
}
```

- [ ] **Step 1.2 — Run, confirm compilation failure**

```bash
cd D:/github/tokenplatform-gateway
go test ./internal/runtime/... 2>&1 | head -20
```
Expected: `undefined: CBTracker`, `undefined: NewCBTracker`, etc.

- [ ] **Step 1.3 — Implement CBTracker**

```go
// internal/runtime/cb_tracker.go
package runtime

import (
	"log/slog"
	"strings"
	"sync"
	"time"
)

// CBConfig configures a CBTracker instance.
type CBConfig struct {
	Window        int
	FailThreshold int
	MinRequests   int
	RecoveryCount int
	OpenDuration  time.Duration
	ProbeLimit    int
}

// CBTracker is a generic circuit breaker keyed by arbitrary string scope keys.
// It implements the same Closed→Open→HalfOpen→Closed state machine as HealthState,
// but scope-agnostic: works for key-route, account-model, provider-model, etc.
type CBTracker struct {
	mu           sync.RWMutex
	entries      map[string]*cbEntry
	scope        string // label used in transition callbacks and logs
	cfg          CBConfig
	onTransition func(scope, key string, old, new CircuitState)
}

type cbEntry struct {
	results      []bool
	index        int
	totalCount   int
	state        CircuitState
	lastChange   time.Time
	probeSuccess int
	activeProbes int
	quarantined  bool
}

// NewCBTracker creates a circuit breaker tracker for the given scope label.
func NewCBTracker(scope string, cfg CBConfig) *CBTracker {
	return &CBTracker{
		entries: make(map[string]*cbEntry),
		scope:   scope,
		cfg:     cfg,
	}
}

// SetTransitionFunc registers a callback fired on every local state transition.
// The callback must not acquire the tracker's mutex.
func (t *CBTracker) SetTransitionFunc(fn func(scope, key string, old, new CircuitState)) {
	t.mu.Lock()
	t.onTransition = fn
	t.mu.Unlock()
}

func (t *CBTracker) RecordSuccess(key string) { t.record(key, true) }
func (t *CBTracker) RecordFailure(key string) { t.record(key, false) }

func (t *CBTracker) record(key string, success bool) {
	t.mu.Lock()
	e := t.getOrCreate(key)
	if e.quarantined {
		t.mu.Unlock()
		return
	}
	oldState := e.state
	if e.activeProbes > 0 {
		e.activeProbes--
	}
	e.results[e.index%t.cfg.Window] = success
	e.index++
	if e.totalCount < t.cfg.Window {
		e.totalCount++
	}
	switch e.state {
	case StateClosed:
		if e.totalCount >= t.cfg.MinRequests && t.countFailures(e) >= t.cfg.FailThreshold {
			e.state = StateOpen
			e.lastChange = time.Now()
			e.probeSuccess = 0
			e.activeProbes = 0
			slog.Warn("circuit breaker open", "scope", t.scope, "key", key)
		}
	case StateHalfOpen:
		if success {
			e.probeSuccess++
			if e.probeSuccess >= t.cfg.RecoveryCount {
				e.state = StateClosed
				e.lastChange = time.Now()
				e.probeSuccess = 0
				for i := range e.results {
					e.results[i] = true
				}
				e.totalCount = 0
				slog.Info("circuit breaker closed (recovered)", "scope", t.scope, "key", key)
			}
		} else {
			e.state = StateOpen
			e.lastChange = time.Now()
			e.probeSuccess = 0
			e.activeProbes = 0
			slog.Warn("circuit breaker open (probe failed)", "scope", t.scope, "key", key)
		}
	case StateOpen:
		// ignore — requests should not reach here while Open
	}
	newState := e.state
	fn := t.onTransition
	t.mu.Unlock()
	if oldState != newState && fn != nil {
		fn(t.scope, key, oldState, newState)
	}
}

// IsHealthy returns false when the key is Open. Triggers Open→HalfOpen when
// openDuration has elapsed, firing the transition callback.
func (t *CBTracker) IsHealthy(key string) bool {
	t.mu.Lock()
	e, ok := t.entries[key]
	if !ok {
		t.mu.Unlock()
		return true
	}
	if e.quarantined {
		t.mu.Unlock()
		return false
	}
	switch e.state {
	case StateClosed, StateHalfOpen:
		t.mu.Unlock()
		return true
	case StateOpen:
		if time.Since(e.lastChange) >= t.cfg.OpenDuration {
			e.state = StateHalfOpen
			e.lastChange = time.Now()
			e.probeSuccess = 0
			e.activeProbes = 0
			fn := t.onTransition
			t.mu.Unlock()
			slog.Info("circuit breaker half-open (cooldown elapsed)", "scope", t.scope, "key", key)
			if fn != nil {
				fn(t.scope, key, StateOpen, StateHalfOpen)
			}
			return true
		}
		t.mu.Unlock()
		return false
	default:
		t.mu.Unlock()
		return true
	}
}

// TryAcquireProbe returns true if a probe request is allowed to proceed.
func (t *CBTracker) TryAcquireProbe(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.getOrCreate(key)
	switch e.state {
	case StateClosed:
		return true
	case StateOpen:
		return false
	case StateHalfOpen:
		limit := t.cfg.ProbeLimit
		if limit <= 0 {
			limit = 1
		}
		if e.activeProbes >= limit {
			return false
		}
		e.activeProbes++
		return true
	default:
		return true
	}
}

// ReleaseProbe releases a probe slot without recording a result.
func (t *CBTracker) ReleaseProbe(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e, ok := t.entries[key]; ok && e.activeProbes > 0 {
		e.activeProbes--
	}
}

// SetStateFromRemote sets state from a cross-node sync event.
// Does NOT fire onTransition to avoid re-publishing to Redis in a loop.
func (t *CBTracker) SetStateFromRemote(key string, state CircuitState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.getOrCreate(key)
	e.state = state
	e.activeProbes = 0
	e.probeSuccess = 0
	if state == StateOpen {
		e.lastChange = time.Now()
	}
}

// AdvanceToHalfOpen transitions an Open key to HalfOpen and fires onTransition.
// Called by ModelProber / HealthChecker when an active probe succeeds.
func (t *CBTracker) AdvanceToHalfOpen(key string) {
	t.mu.Lock()
	e := t.getOrCreate(key)
	if e.state != StateOpen {
		t.mu.Unlock()
		return
	}
	e.state = StateHalfOpen
	e.lastChange = time.Now()
	e.probeSuccess = 0
	e.activeProbes = 0
	fn := t.onTransition
	t.mu.Unlock()
	slog.Info("circuit breaker advancing to half-open (probe success)", "scope", t.scope, "key", key)
	if fn != nil {
		fn(t.scope, key, StateOpen, StateHalfOpen)
	}
}

// ForceOpen immediately opens the CB, firing onTransition.
// Used for hierarchical promotion when a parent scope threshold is reached.
func (t *CBTracker) ForceOpen(key string) {
	t.mu.Lock()
	e := t.getOrCreate(key)
	if e.state == StateOpen {
		t.mu.Unlock()
		return
	}
	old := e.state
	e.state = StateOpen
	e.lastChange = time.Now()
	fn := t.onTransition
	t.mu.Unlock()
	slog.Warn("circuit breaker force-opened (promotion)", "scope", t.scope, "key", key)
	if fn != nil {
		fn(t.scope, key, old, StateOpen)
	}
}

// Quarantine permanently blocks a key (e.g., 401 auth failure).
// The key will not self-recover; must be re-enabled via the control plane.
func (t *CBTracker) Quarantine(key string) {
	t.mu.Lock()
	e := t.getOrCreate(key)
	old := e.state
	e.quarantined = true
	e.state = StateOpen
	fn := t.onTransition
	t.mu.Unlock()
	slog.Warn("circuit breaker quarantined (auth failure)", "scope", t.scope, "key", key)
	if fn != nil {
		fn(t.scope, key, old, StateOpen)
	}
}

// CountOpen counts entries whose keys start with prefix and are in Open state.
func (t *CBTracker) CountOpen(prefix string) int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	n := 0
	for k, e := range t.entries {
		if e.state == StateOpen && strings.HasPrefix(k, prefix) {
			n++
		}
	}
	return n
}

// OpenKeys returns all keys currently in Open or HalfOpen state.
func (t *CBTracker) OpenKeys() []string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var keys []string
	for k, e := range t.entries {
		if e.state == StateOpen || e.state == StateHalfOpen {
			keys = append(keys, k)
		}
	}
	return keys
}

func (t *CBTracker) getOrCreate(key string) *cbEntry {
	if e, ok := t.entries[key]; ok {
		return e
	}
	e := &cbEntry{results: make([]bool, t.cfg.Window), state: StateClosed}
	for i := range e.results {
		e.results[i] = true
	}
	t.entries[key] = e
	return e
}

func (t *CBTracker) countFailures(e *cbEntry) int {
	n := 0
	for i := 0; i < e.totalCount && i < t.cfg.Window; i++ {
		if !e.results[i] {
			n++
		}
	}
	return n
}
```

- [ ] **Step 1.4 — Run tests, confirm pass**

```bash
go test ./internal/runtime/... -run TestCBTracker -v -count=1
```
Expected: all `TestCBTracker_*` PASS.

- [ ] **Step 1.5 — Commit**

```bash
git add internal/runtime/cb_tracker.go internal/runtime/cb_tracker_test.go
git commit -m "feat(runtime): add CBTracker — generic scope-key circuit breaker state machine"
```

---

## Task 2: ScopedCB — four-layer aggregation + error classification + promotion

**Files:**
- Create: `internal/runtime/scoped_cb.go`
- Create: `internal/runtime/scoped_cb_test.go`

- [ ] **Step 2.1 — Write failing tests**

```go
// internal/runtime/scoped_cb_test.go
package runtime

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func makePlan(provider, account, key, baseURL, upstreamModel string) model.AttemptPlan {
	return model.AttemptPlan{
		ProviderID:    provider,
		AccountID:     account,
		KeyID:         key,
		BaseURL:       baseURL,
		UpstreamModel: upstreamModel,
	}
}

func r5xx() *model.UpstreamResult  { return &model.UpstreamResult{StatusCode: 500} }
func r401() *model.UpstreamResult  { return &model.UpstreamResult{StatusCode: 401} }
func r429() *model.UpstreamResult  { return &model.UpstreamResult{StatusCode: 429} }
func r403() *model.UpstreamResult  { return &model.UpstreamResult{StatusCode: 403} }
func r400() *model.UpstreamResult  { return &model.UpstreamResult{StatusCode: 400} }
func r200() *model.UpstreamResult  { return &model.UpstreamResult{Success: true, StatusCode: 200} }

func testScopedCB() *ScopedCB {
	return NewScopedCB(ScopedCBConfig{
		PromoteToAccountModel:  2,
		PromoteToProviderModel: 2,
		PromoteToProviderEndpt: 2,
	})
}

func TestScopedCB_5xxTripsKeyRoute(t *testing.T) {
	cb := testScopedCB()
	plan := makePlan("anthropic", "acc1", "k1", "https://api.anthropic.com", "claude-3")
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan, r5xx())
	}
	if cb.keyRoute.IsHealthy(KeyRouteScope(plan)) {
		t.Fatal("key-route CB should be Open after 5×5xx")
	}
	// account-model must NOT be promoted yet (only 1 key failed)
	if !cb.accountModel.IsHealthy(AccountModelScope(plan)) {
		t.Fatal("account-model must remain Closed when only 1 key-route is Open")
	}
}

func TestScopedCB_401Quarantines(t *testing.T) {
	cb := testScopedCB()
	plan := makePlan("openai", "acc1", "k1", "https://api.openai.com", "gpt-4o")
	cb.RecordResult(plan, r401())
	if cb.keyRoute.IsHealthy(KeyRouteScope(plan)) {
		t.Fatal("key should be quarantined after 401")
	}
}

func TestScopedCB_429DoesNotTouchCB(t *testing.T) {
	cb := testScopedCB()
	plan := makePlan("openai", "acc1", "k1", "https://api.openai.com", "gpt-4o")
	cb.RecordResult(plan, r429())
	if !cb.keyRoute.IsHealthy(KeyRouteScope(plan)) {
		t.Fatal("429 must not affect CB")
	}
}

func TestScopedCB_403WritesAccountModel(t *testing.T) {
	cb := testScopedCB()
	plan := makePlan("openai", "acc1", "k1", "https://api.openai.com", "gpt-4o")
	for i := 0; i < 8; i++ {
		cb.RecordResult(plan, r403())
	}
	if cb.accountModel.IsHealthy(AccountModelScope(plan)) {
		t.Fatal("account-model CB should Open after repeated 403s")
	}
	if !cb.keyRoute.IsHealthy(KeyRouteScope(plan)) {
		t.Fatal("key-route CB must not be affected by 403")
	}
}

func TestScopedCB_400DoesNotTouchCB(t *testing.T) {
	cb := testScopedCB()
	plan := makePlan("openai", "acc1", "k1", "https://api.openai.com", "gpt-4o")
	for i := 0; i < 10; i++ {
		cb.RecordResult(plan, r400())
	}
	if !cb.keyRoute.IsHealthy(KeyRouteScope(plan)) {
		t.Fatal("400 must not affect CB")
	}
}

func TestScopedCB_PromotionToAccountModel(t *testing.T) {
	cb := testScopedCB() // promoteToAccountModel=2
	plan1 := makePlan("anthropic", "acc1", "k1", "https://api.anthropic.com", "claude-3")
	plan2 := makePlan("anthropic", "acc1", "k2", "https://api.anthropic.com", "claude-3")
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan1, r5xx())
	}
	// only 1 key-route Open — no promotion yet
	if !cb.accountModel.IsHealthy(AccountModelScope(plan1)) {
		t.Fatal("must not promote after only 1 key-route Open")
	}
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan2, r5xx())
	}
	// now 2 key-routes Open — promotion should trigger
	if cb.accountModel.IsHealthy(AccountModelScope(plan1)) {
		t.Fatal("account-model should be Open after 2 key-route failures")
	}
}

func TestScopedCB_PromotionDoesNotAffectOtherAccounts(t *testing.T) {
	cb := testScopedCB()
	plan1 := makePlan("anthropic", "acc1", "k1", "https://api.anthropic.com", "claude-3")
	plan2 := makePlan("anthropic", "acc1", "k2", "https://api.anthropic.com", "claude-3")
	plan3 := makePlan("anthropic", "acc2", "k3", "https://api.anthropic.com", "claude-3")
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan1, r5xx())
		cb.RecordResult(plan2, r5xx())
	}
	if cb.accountModel.IsHealthy(AccountModelScope(plan1)) {
		t.Fatal("acc1 account-model should be Open")
	}
	if !cb.accountModel.IsHealthy(AccountModelScope(plan3)) {
		t.Fatal("acc2 account-model must not be affected")
	}
}

func TestScopedCB_TransitionCallbackFiredOnPromotion(t *testing.T) {
	cb := testScopedCB()
	var scopes []string
	cb.SetTransitionCallback(func(scope, key string, old, new CircuitState) {
		scopes = append(scopes, scope+":"+new.String())
	})
	plan1 := makePlan("anthropic", "acc1", "k1", "https://api.anthropic.com", "claude-3")
	plan2 := makePlan("anthropic", "acc1", "k2", "https://api.anthropic.com", "claude-3")
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan1, r5xx())
		cb.RecordResult(plan2, r5xx())
	}
	found := map[string]bool{}
	for _, s := range scopes {
		found[s] = true
	}
	if !found["kr:open"] {
		t.Fatal("expected kr:open transition")
	}
	if !found["am:open"] {
		t.Fatal("expected am:open transition after promotion")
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
	// Open the provider-model scope
	cb.providerModel.ForceOpen(ProviderModelScope(route))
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
	key := model.PoolKey{ID: "k1", AccountID: "acc1"}
	if !cb.IsKeyHealthy(route, key) {
		t.Fatal("fresh key should be healthy")
	}
	plan := makePlan(route.ProviderID, key.AccountID, key.ID, route.BaseURL, route.UpstreamName)
	cb.keyRoute.ForceOpen(KeyRouteScope(plan))
	if cb.IsKeyHealthy(route, key) {
		t.Fatal("key should be unhealthy when key-route CB is Open")
	}
}
```

- [ ] **Step 2.2 — Run, confirm compilation failure**

```bash
go test ./internal/runtime/... -run TestScopedCB 2>&1 | head -10
```
Expected: `undefined: ScopedCB`, `undefined: NewScopedCB`, etc.

- [ ] **Step 2.3 — Implement ScopedCB**

```go
// internal/runtime/scoped_cb.go
package runtime

import (
	"errors"
	"net"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// Default CBConfig per scope layer.
var (
	defaultKeyRouteCfg = CBConfig{
		Window: 10, FailThreshold: 5, MinRequests: 5,
		RecoveryCount: 3, OpenDuration: 30 * time.Second, ProbeLimit: 1,
	}
	defaultAccountModelCfg = CBConfig{
		Window: 20, FailThreshold: 8, MinRequests: 8,
		RecoveryCount: 3, OpenDuration: 60 * time.Second, ProbeLimit: 2,
	}
	defaultProviderModelCfg = CBConfig{
		Window: 30, FailThreshold: 10, MinRequests: 10,
		RecoveryCount: 3, OpenDuration: 120 * time.Second, ProbeLimit: 2,
	}
	defaultProviderEndptCfg = CBConfig{
		Window: 40, FailThreshold: 12, MinRequests: 12,
		RecoveryCount: 3, OpenDuration: 300 * time.Second, ProbeLimit: 3,
	}
)

// ScopedCBConfig holds promotion thresholds and optional per-layer overrides.
type ScopedCBConfig struct {
	PromoteToAccountModel  int // open key-routes under same account-model → promote
	PromoteToProviderModel int // open account-models under same provider-model → promote
	PromoteToProviderEndpt int // open provider-models under same provider-endpoint → promote

	// Optional per-layer config overrides (zero value = use defaults above)
	KeyRoute     CBConfig
	AccountModel CBConfig
	ProviderModel CBConfig
	ProviderEndpt CBConfig
}

// ScopedCB aggregates four CBTracker layers with automatic upward promotion.
type ScopedCB struct {
	keyRoute      *CBTracker
	accountModel  *CBTracker
	providerModel *CBTracker
	providerEndpt *CBTracker
	cfg           ScopedCBConfig
}

// NewScopedCB creates a ScopedCB with four layers configured from cfg.
func NewScopedCB(cfg ScopedCBConfig) *ScopedCB {
	krCfg := cfg.KeyRoute
	if krCfg.Window == 0 {
		krCfg = defaultKeyRouteCfg
	}
	amCfg := cfg.AccountModel
	if amCfg.Window == 0 {
		amCfg = defaultAccountModelCfg
	}
	pmCfg := cfg.ProviderModel
	if pmCfg.Window == 0 {
		pmCfg = defaultProviderModelCfg
	}
	peCfg := cfg.ProviderEndpt
	if peCfg.Window == 0 {
		peCfg = defaultProviderEndptCfg
	}
	return &ScopedCB{
		keyRoute:      NewCBTracker("kr", krCfg),
		accountModel:  NewCBTracker("am", amCfg),
		providerModel: NewCBTracker("pm", pmCfg),
		providerEndpt: NewCBTracker("pe", peCfg),
		cfg:           cfg,
	}
}

// SetTransitionCallback registers a callback fired on every local state transition
// across all four layers. Wire this to Redis + PubSub in wire_dispatch.go.
func (cb *ScopedCB) SetTransitionCallback(fn func(scope, key string, old, new CircuitState)) {
	cb.keyRoute.SetTransitionFunc(fn)
	cb.accountModel.SetTransitionFunc(fn)
	cb.providerModel.SetTransitionFunc(fn)
	cb.providerEndpt.SetTransitionFunc(fn)
}

// RecordResult classifies the upstream result and records it in the appropriate CB layer(s).
func (cb *ScopedCB) RecordResult(plan model.AttemptPlan, result *model.UpstreamResult) {
	class := classifyError(result)
	switch class {
	case errSuccess:
		cb.keyRoute.RecordSuccess(KeyRouteScope(plan))
	case errAvailability:
		cb.keyRoute.RecordFailure(KeyRouteScope(plan))
		cb.maybePromote(plan)
	case errPermission:
		cb.accountModel.RecordFailure(AccountModelScope(plan))
		cb.maybePromoteAboveAccountModel(plan)
	case errKeyInvalid:
		cb.keyRoute.Quarantine(KeyRouteScope(plan))
	case errRateLimit, errClientFault:
		// 429 → cooling chain (caller handles); 400/other 4xx → not a CB signal
	}
}

// TryAcquireProbe checks whether a probe request for this plan may proceed (HalfOpen gate).
func (cb *ScopedCB) TryAcquireProbe(plan model.AttemptPlan) bool {
	return cb.keyRoute.TryAcquireProbe(KeyRouteScope(plan))
}

// ReleaseProbe releases a key-route probe slot.
func (cb *ScopedCB) ReleaseProbe(plan model.AttemptPlan) {
	cb.keyRoute.ReleaseProbe(KeyRouteScope(plan))
}

// IsRouteHealthy returns false if the provider-model or provider-endpoint layer is Open.
// Called by ScopedHealthFilter.Filter() — operates on ModelRoute without needing a key.
func (cb *ScopedCB) IsRouteHealthy(r model.ModelRoute) bool {
	return cb.providerModel.IsHealthy(ProviderModelScope(r)) &&
		cb.providerEndpt.IsHealthy(ProviderEndptScope(r))
}

// IsKeyHealthy returns false if the key-route or account-model layer is Open.
// Called by DefaultPlanner's key-selection loop.
func (cb *ScopedCB) IsKeyHealthy(r model.ModelRoute, k model.PoolKey) bool {
	plan := planFromRouteKey(r, k)
	return cb.keyRoute.IsHealthy(KeyRouteScope(plan)) &&
		cb.accountModel.IsHealthy(AccountModelScope(plan))
}

// SetStateFromRemote routes a cross-node sync event to the correct tracker layer.
func (cb *ScopedCB) SetStateFromRemote(scope, key string, state CircuitState) {
	switch scope {
	case "kr":
		cb.keyRoute.SetStateFromRemote(key, state)
	case "am":
		cb.accountModel.SetStateFromRemote(key, state)
	case "pm":
		cb.providerModel.SetStateFromRemote(key, state)
	case "pe":
		cb.providerEndpt.SetStateFromRemote(key, state)
	}
}

// --- Scope key constructors ---

// KeyRouteScope builds the key-route scope key from an AttemptPlan.
func KeyRouteScope(p model.AttemptPlan) string {
	return "kr:" + p.ProviderID + ":" + p.AccountID + ":" + p.KeyID +
		":" + p.BaseURL + ":" + p.UpstreamModel
}

// AccountModelScope builds the account-model scope key from an AttemptPlan.
func AccountModelScope(p model.AttemptPlan) string {
	return "am:" + p.ProviderID + ":" + p.AccountID + ":" + p.BaseURL + ":" + p.UpstreamModel
}

// ProviderModelScope builds the provider-model scope key from an AttemptPlan.
func ProviderModelScope(p model.AttemptPlan) string {
	return "pm:" + p.ProviderID + ":" + p.BaseURL + ":" + p.UpstreamModel
}

// ProviderEndptScope builds the provider-endpoint scope key from an AttemptPlan.
func ProviderEndptScope(p model.AttemptPlan) string {
	return "pe:" + p.ProviderID + ":" + p.BaseURL
}

// ProviderModelScope from a ModelRoute (used by ScopedHealthFilter).
func ProviderModelScopeRoute(r model.ModelRoute) string {
	return "pm:" + r.ProviderID + ":" + r.BaseURL + ":" + r.UpstreamName
}

// ProviderEndptScope from a ModelRoute (used by ScopedHealthFilter).
func ProviderEndptScopeRoute(r model.ModelRoute) string {
	return "pe:" + r.ProviderID + ":" + r.BaseURL
}

func planFromRouteKey(r model.ModelRoute, k model.PoolKey) model.AttemptPlan {
	return model.AttemptPlan{
		ProviderID:    r.ProviderID,
		AccountID:     k.AccountID,
		KeyID:         k.ID,
		BaseURL:       r.BaseURL,
		UpstreamModel: r.UpstreamName,
	}
}

// IsRouteHealthy overload using ModelRoute (internal helper)
func (cb *ScopedCB) isRouteHealthyByScope(pmKey, peKey string) bool {
	return cb.providerModel.IsHealthy(pmKey) && cb.providerEndpt.IsHealthy(peKey)
}

// --- Error classification ---

type errorClass int

const (
	errSuccess      errorClass = iota
	errAvailability            // 5xx / timeout / connect error → key-route CB
	errPermission              // 403 / 404 → account-model CB
	errKeyInvalid              // 401 → permanent quarantine
	errRateLimit               // 429 → cooling chain (caller handles)
	errClientFault             // 400 / other 4xx → not a CB signal
)

func classifyError(r *model.UpstreamResult) errorClass {
	if r.Success {
		return errSuccess
	}
	switch r.StatusCode {
	case 401:
		return errKeyInvalid
	case 429:
		return errRateLimit
	case 403, 404:
		return errPermission
	}
	if r.StatusCode >= 500 {
		return errAvailability
	}
	if r.Error != nil && isNetworkError(r.Error) {
		return errAvailability
	}
	return errClientFault
}

func isNetworkError(err error) bool {
	var netErr *net.OpError
	if errors.As(err, &netErr) {
		return true
	}
	// context deadline/timeout
	if errors.Is(err, errors.New("context deadline exceeded")) {
		return true
	}
	return false
}

// --- Promotion logic ---

func (cb *ScopedCB) maybePromote(plan model.AttemptPlan) {
	if cb.cfg.PromoteToAccountModel > 0 {
		amPrefix := "kr:" + plan.ProviderID + ":" + plan.AccountID + ":" // key-routes under same account-model
		_ = amPrefix                                                       // CountOpen uses HasPrefix
		amOpenCount := cb.keyRoute.CountOpen("kr:" + plan.ProviderID + ":" + plan.AccountID + ":")
		if amOpenCount >= cb.cfg.PromoteToAccountModel {
			cb.accountModel.ForceOpen(AccountModelScope(plan))
			cb.maybePromoteAboveAccountModel(plan)
		}
	}
}

func (cb *ScopedCB) maybePromoteAboveAccountModel(plan model.AttemptPlan) {
	if cb.cfg.PromoteToProviderModel > 0 {
		pmOpenCount := cb.accountModel.CountOpen("am:" + plan.ProviderID + ":")
		if pmOpenCount >= cb.cfg.PromoteToProviderModel {
			cb.providerModel.ForceOpen(ProviderModelScope(plan))
			cb.maybePromoteAboveProviderModel(plan)
		}
	}
}

func (cb *ScopedCB) maybePromoteAboveProviderModel(plan model.AttemptPlan) {
	if cb.cfg.PromoteToProviderEndpt > 0 {
		peOpenCount := cb.providerModel.CountOpen("pm:" + plan.ProviderID + ":")
		if peOpenCount >= cb.cfg.PromoteToProviderEndpt {
			cb.providerEndpt.ForceOpen(ProviderEndptScope(plan))
		}
	}
}
```

- [ ] **Step 2.4 — Fix ProviderModelScope / ProviderEndptScope name collision**

`ProviderModelScope` is defined twice (once for `AttemptPlan`, once for `ModelRoute`). Consolidate:

```go
// Replace the two separate definitions with:

// ProviderModelScope builds the provider-model scope key.
// Accepts AttemptPlan for executor path, ModelRoute for filter path.
func ProviderModelScope(p model.AttemptPlan) string {
	return "pm:" + p.ProviderID + ":" + p.BaseURL + ":" + p.UpstreamModel
}

func ProviderEndptScope(p model.AttemptPlan) string {
	return "pe:" + p.ProviderID + ":" + p.BaseURL
}

// IsRouteHealthy uses ModelRoute fields directly — no separate scope functions needed.
func (cb *ScopedCB) IsRouteHealthy(r model.ModelRoute) bool {
	pmKey := "pm:" + r.ProviderID + ":" + r.BaseURL + ":" + r.UpstreamName
	peKey := "pe:" + r.ProviderID + ":" + r.BaseURL
	return cb.providerModel.IsHealthy(pmKey) && cb.providerEndpt.IsHealthy(peKey)
}
```

Remove `ProviderModelScopeRoute` and `ProviderEndptScopeRoute` helper functions and the unused `isRouteHealthyByScope` method from the file.

- [ ] **Step 2.5 — Fix isNetworkError context check**

```go
// Replace the broken errors.Is check:
func isNetworkError(err error) bool {
	var netErr *net.OpError
	if errors.As(err, &netErr) {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded)
}
```

Add `"context"` to the import block.

- [ ] **Step 2.6 — Run tests, confirm pass**

```bash
go test ./internal/runtime/... -run TestScopedCB -v -count=1
```
Expected: all `TestScopedCB_*` PASS.

- [ ] **Step 2.7 — Commit**

```bash
git add internal/runtime/scoped_cb.go internal/runtime/scoped_cb_test.go
git commit -m "feat(runtime): add ScopedCB — four-layer circuit breaker with automatic promotion"
```

---

## Task 3: Fix HealthState — SetStateFromRemote + probeOpen correction

**Files:**
- Modify: `internal/runtime/health_prober.go`
- Modify: `internal/runtime/health_checker.go`

This task fixes problem 3.4: `probeOpen()` called `SetState()` which skipped the `onStateChange` callback, so HalfOpen transitions from active probing were not written to Redis or published via PubSub.

- [ ] **Step 3.1 — Add SetStateFromRemote to HealthState (keep SetState as alias)**

In `internal/runtime/health_prober.go`, add after the existing `SetState` method:

```go
// SetStateFromRemote is the canonical cross-node sync entry point.
// It does the same as SetState: forcibly overrides state without triggering onStateChange.
func (h *HealthState) SetStateFromRemote(providerID string, state CircuitState) {
	h.SetState(providerID, state)
}
```

- [ ] **Step 3.2 — Fix probeOpen in health_checker.go**

Locate the success branch in `probeOpen()` (around line 129):

```go
// Before (bypasses callback, skips Redis/PubSub):
hc.healthState.SetState(p.ProviderID, StateHalfOpen)

// After (fires onStateChange → writes Redis + publishes PubSub):
hc.healthState.RecordSuccess(p.ProviderID)
```

`RecordSuccess` in `StateOpen` currently does nothing (StateOpen branch ignores records). We need it to check the cooldown and advance to HalfOpen. Add this to the `StateOpen` case in `HealthState.record()`:

```go
case StateOpen:
	// If a passive probe succeeded and cooldown has elapsed, advance to HalfOpen.
	// This allows probeOpen() to drive recovery via the normal callback path.
	if success && time.Since(ph.lastChange) >= h.openDuration {
		ph.state = StateHalfOpen
		ph.lastChange = time.Now()
		ph.probeSuccesses = 0
		ph.activeProbes = 0
		slog.Info("circuit breaker HALF-OPEN (probe-driven)", "provider_id", providerID)
	}
```

This is the minimal change that fixes 3.4 without restructuring HealthState internals.

- [ ] **Step 3.3 — Run existing runtime tests**

```bash
go test ./internal/runtime/... -count=1 -race
```
Expected: all existing tests PASS (no regression).

- [ ] **Step 3.4 — Commit**

```bash
git add internal/runtime/health_prober.go internal/runtime/health_checker.go
git commit -m "fix(runtime): probeOpen now fires onStateChange via RecordSuccess; add SetStateFromRemote alias"
```

---

## Task 4: Routing layer — PlannerError + ScopedHealthChecker + ScopedHealthFilter

**Files:**
- Create: `internal/routing/errors.go`
- Modify: `internal/routing/interfaces.go`
- Create: `internal/routing/scoped_health_filter_test.go`

- [ ] **Step 4.1 — Create errors.go with PlannerError**

```go
// internal/routing/errors.go
package routing

import "fmt"

// FilterReason identifies why the planner found no available candidate.
type FilterReason string

const (
	ReasonModelNotFound       FilterReason = "model_not_found"
	ReasonNoKeys              FilterReason = "no_keys_configured"
	ReasonAllKeysCooling      FilterReason = "all_keys_cooling"
	ReasonKeyRouteCBOpen      FilterReason = "key_route_cb_open"
	ReasonAccountModelCBOpen  FilterReason = "account_model_cb_open"
	ReasonProviderModelCBOpen FilterReason = "provider_model_cb_open"
	ReasonProviderEndptCBOpen FilterReason = "provider_endpoint_cb_open"
	ReasonTagNoMatch          FilterReason = "tag_no_match"
	ReasonAllFiltered         FilterReason = "all_candidates_filtered"
)

// PlannerError carries a structured reason for plan failure.
// It satisfies errors.Is against the legacy ErrModelNotFound and ErrNoAvailableProvider sentinels.
type PlannerError struct {
	Reason     FilterReason
	Model      string
	FilteredBy string // name of the filter that eliminated the last candidate
}

func (e *PlannerError) Error() string {
	return fmt.Sprintf("planner: %s (model=%s)", e.Reason, e.Model)
}

func (e *PlannerError) Is(target error) bool {
	if target == ErrModelNotFound && e.Reason == ReasonModelNotFound {
		return true
	}
	if target == ErrNoAvailableProvider {
		return true
	}
	return false
}
```

- [ ] **Step 4.2 — Add ScopedHealthChecker interface + ScopedHealthFilter to interfaces.go**

Append to `internal/routing/interfaces.go`:

```go
// ScopedHealthChecker checks route-level and key-level circuit breaker health.
// Implemented by runtime.ScopedCB; defined here to avoid a routing→runtime import cycle.
type ScopedHealthChecker interface {
	// IsRouteHealthy checks provider-model and provider-endpoint scopes.
	IsRouteHealthy(route model.ModelRoute) bool
	// IsKeyHealthy checks key-route and account-model scopes.
	IsKeyHealthy(route model.ModelRoute, key model.PoolKey) bool
}

// ScopedHealthFilter is a CandidateFilter backed by ScopedHealthChecker.
// It removes routes whose provider-model or provider-endpoint CB is Open.
// Key-level checks (key-route, account-model) happen inside DefaultPlanner.Plan().
type ScopedHealthFilter struct {
	checker ScopedHealthChecker
}

// NewScopedHealthFilter creates a filter backed by the given ScopedHealthChecker.
func NewScopedHealthFilter(checker ScopedHealthChecker) *ScopedHealthFilter {
	return &ScopedHealthFilter{checker: checker}
}

func (f *ScopedHealthFilter) Name() string { return "scoped_health_filter" }

func (f *ScopedHealthFilter) Filter(routes []model.ModelRoute) []model.ModelRoute {
	var result []model.ModelRoute
	for _, r := range routes {
		if f.checker.IsRouteHealthy(r) {
			result = append(result, r)
		}
	}
	return result
}
```

- [ ] **Step 4.3 — Write ScopedHealthFilter tests**

```go
// internal/routing/scoped_health_filter_test.go
package routing

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

type mockScopedChecker struct {
	routeHealthy map[string]bool
	keyHealthy   map[string]bool
}

func (m *mockScopedChecker) IsRouteHealthy(r model.ModelRoute) bool {
	return m.routeHealthy[r.ProviderID+":"+r.UpstreamName]
}
func (m *mockScopedChecker) IsKeyHealthy(r model.ModelRoute, k model.PoolKey) bool {
	return m.keyHealthy[r.ProviderID+":"+k.ID]
}

func routes(ids ...string) []model.ModelRoute {
	var rs []model.ModelRoute
	for _, id := range ids {
		rs = append(rs, model.ModelRoute{ProviderID: id, UpstreamName: "m1"})
	}
	return rs
}

func TestScopedHealthFilter_AllHealthy(t *testing.T) {
	checker := &mockScopedChecker{
		routeHealthy: map[string]bool{"p1:m1": true, "p2:m1": true},
	}
	f := NewScopedHealthFilter(checker)
	got := f.Filter(routes("p1", "p2"))
	if len(got) != 2 {
		t.Fatalf("expected 2 routes, got %d", len(got))
	}
}

func TestScopedHealthFilter_UnhealthyRouteRemoved(t *testing.T) {
	checker := &mockScopedChecker{
		routeHealthy: map[string]bool{"p1:m1": true, "p2:m1": false},
	}
	f := NewScopedHealthFilter(checker)
	got := f.Filter(routes("p1", "p2"))
	if len(got) != 1 || got[0].ProviderID != "p1" {
		t.Fatalf("expected only p1, got %v", got)
	}
}

func TestScopedHealthFilter_EmptyWhenAllUnhealthy(t *testing.T) {
	checker := &mockScopedChecker{
		routeHealthy: map[string]bool{"p1:m1": false},
	}
	f := NewScopedHealthFilter(checker)
	got := f.Filter(routes("p1"))
	if len(got) != 0 {
		t.Fatalf("expected empty, got %d", len(got))
	}
}
```

- [ ] **Step 4.4 — Run tests**

```bash
go test ./internal/routing/... -count=1
```
Expected: PASS.

- [ ] **Step 4.5 — Commit**

```bash
git add internal/routing/errors.go internal/routing/interfaces.go internal/routing/scoped_health_filter_test.go
git commit -m "feat(routing): add PlannerError, ScopedHealthChecker interface, ScopedHealthFilter"
```

---

## Task 5: Planner refactor — ScopedHealthChecker integration + PlannerError

**Files:**
- Modify: `internal/routing/planner.go`

- [ ] **Step 5.1 — Add scopedHealthChecker field and setter**

In `DefaultPlanner` struct, add:

```go
type DefaultPlanner struct {
	filters            []CandidateFilter
	modelSelector      ModelSelector
	keySelector        KeySelector
	strategies         *RouteStrategyRegistry
	policyResolver     RoutePolicyResolver
	coolingChecker     KeyCoolingChecker
	enableTagFilter    bool
	scopedHealthChecker ScopedHealthChecker // optional: key-level CB check
}

// SetScopedHealthChecker wires in a ScopedHealthChecker for key-level CB checks.
func (p *DefaultPlanner) SetScopedHealthChecker(c ScopedHealthChecker) {
	p.scopedHealthChecker = c
}
```

- [ ] **Step 5.2 — Update Plan() to return PlannerError and do key-level CB checks**

Replace the current `Plan()` method body. Key changes are marked with `// CHANGED`:

```go
func (p *DefaultPlanner) Plan(ctx context.Context, rc *model.RequestContext, catalog *model.ModelCatalog, keyPool *model.KeyPool) ([]model.AttemptPlan, error) {
	routes := catalog.Resolve(rc.Model)
	if len(routes) == 0 {
		return nil, &PlannerError{Reason: ReasonModelNotFound, Model: rc.Model} // CHANGED
	}

	resolved := ResolvedRoutePolicy{
		Strategy:      canonicalRoutingStrategy(p.modelSelector.Name()),
		RoutingReason: "planner_default",
	}
	if p.policyResolver != nil {
		resolved = p.policyResolver.Resolve(rc, catalog, p.modelSelector.Name())
	}
	if len(resolved.PreferredProviders) > 0 {
		routes = orderRoutesByProviderPreference(routes, resolved.PreferredProviders)
	}

	selector := p.modelSelector
	if strategySelector := p.strategies.Resolve(resolved.Strategy, p.modelSelector); strategySelector != nil {
		selector = strategySelector
	} else {
		resolved.Strategy = canonicalRoutingStrategy(selector.Name())
		resolved.RoutingReason = "planner_default"
	}
	rc.RoutingStrategy = resolved.Strategy
	rc.RoutingReason = resolved.RoutingReason
	if rc.RoutingStrategy == "" {
		rc.RoutingStrategy = canonicalRoutingStrategy(selector.Name())
	}

	// Apply route-level filters (TagFilter, ScopedHealthFilter checks pm+pe).
	filters := p.filters
	if p.enableTagFilter {
		filters = append([]CandidateFilter{NewTagFilter(rc.Tags)}, filters...)
	}
	filtered := routes
	var lastFilterName string                         // CHANGED
	for _, f := range filters {
		prev := len(filtered)
		filtered = f.Filter(filtered)
		if len(filtered) == 0 && prev > 0 {
			lastFilterName = f.Name()                // CHANGED
			break
		}
	}
	if len(filtered) == 0 {
		reason := plannerReasonFromFilter(lastFilterName) // CHANGED
		return nil, &PlannerError{Reason: reason, Model: rc.Model, FilteredBy: lastFilterName}
	}

	// Build attempt plans: for each provider, pair with best available key.
	var plans []model.AttemptPlan
	used := make(map[string]bool)
	var lastKeyRejectedReason FilterReason // CHANGED

	for len(filtered) > 0 {
		route := selector.Select(ctx, filtered)
		if route == nil {
			break
		}

		keys := keyPool.GetKeys(route.ProviderID, rc.Model)
		var remaining []model.PoolKey
		for _, k := range keys {
			if p.coolingChecker != nil && p.coolingChecker.IsKeyCooling(k.ID) {
				lastKeyRejectedReason = ReasonAllKeysCooling // CHANGED
				continue
			}
			// CHANGED: key-level CB check (key-route + account-model scopes)
			if p.scopedHealthChecker != nil && !p.scopedHealthChecker.IsKeyHealthy(*route, k) {
				lastKeyRejectedReason = ReasonKeyRouteCBOpen
				continue
			}
			remaining = append(remaining, k)
		}

		for len(remaining) > 0 {
			selected := p.keySelector.Select(ctx, remaining)
			if selected == nil {
				break
			}
			comboKey := route.ProviderID + ":" + selected.ID
			if !used[comboKey] {
				used[comboKey] = true
				plans = append(plans, model.AttemptPlan{
					ProviderID:      route.ProviderID,
					AccountID:       selected.AccountID,
					KeyID:           selected.ID,
					KeyAlias:        selected.Alias,
					BaseURL:         route.BaseURL,
					APIKey:          selected.Plaintext,
					LogicalModel:    rc.Model,
					UpstreamModel:   route.UpstreamName,
					AuthType:        route.AuthType,
					MaxOutput:       route.MaxOutput,
					Priority:        route.Priority,
					RPMLimit:        selected.RPMLimit,
					TPMLimit:        selected.TPMLimit,
					APIVersion:      route.APIVersion,
					AdapterOverride: route.Adapter,
				})
			}
			var next []model.PoolKey
			for _, k := range remaining {
				if k.ID != selected.ID {
					next = append(next, k)
				}
			}
			remaining = next
		}

		filtered = removeProvider(filtered, route.ProviderID)
	}

	if len(plans) == 0 {
		reason := lastKeyRejectedReason    // CHANGED
		if reason == "" {
			reason = ReasonAllFiltered
		}
		return nil, &PlannerError{Reason: reason, Model: rc.Model}
	}
	return plans, nil
}

// plannerReasonFromFilter maps a filter name to a FilterReason.
func plannerReasonFromFilter(filterName string) FilterReason {
	switch filterName {
	case "tag_filter":
		return ReasonTagNoMatch
	case "scoped_health_filter":
		return ReasonProviderModelCBOpen // conservative: might also be pe, but pm is more common
	case "health_filter":
		return ReasonProviderModelCBOpen
	default:
		return ReasonAllFiltered
	}
}
```

- [ ] **Step 5.3 — Run planner tests**

```bash
go test ./internal/routing/... -count=1 -race
```
Expected: PASS (existing tests use `errors.Is(err, ErrModelNotFound)` / `errors.Is(err, ErrNoAvailableProvider)` which still work via `PlannerError.Is`).

- [ ] **Step 5.4 — Commit**

```bash
git add internal/routing/planner.go
git commit -m "feat(routing): planner returns PlannerError with FilterReason; integrates ScopedHealthChecker for key-level CB"
```

---

## Task 6: Executor refactor — use ScopedCB for result recording

**Files:**
- Modify: `internal/dispatch/executor.go`

- [ ] **Step 6.1 — Add scopedCB field and setter**

In the `Executor` struct, add:

```go
type Executor struct {
	// ... existing fields unchanged ...
	scopedCB *runtime.ScopedCB // optional: replaces direct healthState calls when set
}

// SetScopedCB wires in a ScopedCB for fine-grained per-scope circuit breaking.
func (e *Executor) SetScopedCB(cb *runtime.ScopedCB) {
	e.scopedCB = cb
}
```

- [ ] **Step 6.2 — Replace RecordSuccess/RecordFailure/TryAcquireProbe calls**

Find the probe acquisition block (around line 172) and the health recording block (around line 236). Replace both sections:

```go
// --- Probe acquisition (replace existing healthState.TryAcquireProbe block) ---
probeAcquired := false
if e.scopedCB != nil {
	if !e.scopedCB.TryAcquireProbe(plan) {
		if providerCCKey != "" {
			e.ccLimiter.Release(ctx, providerCCKey)
		}
		slog.Info("half-open probe limit reached, skipping plan",
			"provider", plan.ProviderID, "key", plan.KeyID, "request_id", rc.RequestID)
		rc.FallbackReason = "circuit_breaker_probe_limited"
		e.emitDecision(rc, "flow_control", "circuit_breaker_probe", "reject", "detail",
			model.EventPriorityCritical, map[string]any{
				"provider": plan.ProviderID, "upstream_key_id": plan.KeyID,
				"decision_basis": "probe_limit_reached",
			})
		continue
	}
	probeAcquired = true
} else if e.healthState != nil {
	// fallback: provider-level probe gate (legacy path when scopedCB not wired)
	if !e.healthState.TryAcquireProbe(plan.ProviderID) {
		if providerCCKey != "" {
			e.ccLimiter.Release(ctx, providerCCKey)
		}
		rc.FallbackReason = "circuit_breaker_probe_limited"
		continue
	}
	probeAcquired = true
}
```

```go
// --- Health recording (replace existing healthState.RecordSuccess/Failure block) ---
if e.scopedCB != nil {
	e.scopedCB.RecordResult(plan, result)
} else if e.healthState != nil {
	// legacy path
	if result.Success {
		e.healthState.RecordSuccess(plan.ProviderID)
	} else if result.ShouldFallback() && result.StatusCode != 429 {
		e.healthState.RecordFailure(plan.ProviderID)
	} else if probeAcquired {
		e.healthState.ReleaseProbe(plan.ProviderID)
	}
}
```

- [ ] **Step 6.3 — Run executor tests**

```bash
go test ./internal/dispatch/... -count=1 -race
```
Expected: PASS (existing tests use healthState directly; scopedCB is nil so legacy path runs).

- [ ] **Step 6.4 — Commit**

```bash
git add internal/dispatch/executor.go
git commit -m "feat(dispatch): executor records CB results via ScopedCB when wired; keeps legacy healthState fallback"
```

---

## Task 7: Dispatch refactor — handlePlannerError

**Files:**
- Modify: `internal/dispatch/dispatch.go`

- [ ] **Step 7.1 — Add handlePlannerError and update Dispatch()**

Add the following method to `Dispatcher`:

```go
func (d *Dispatcher) handlePlannerError(w http.ResponseWriter, rc *model.RequestContext, pe *routing.PlannerError) {
	d.emitDecision(rc, "routing", "planner", "reject", "detail", model.EventPriorityCritical, map[string]any{
		"reason":      string(pe.Reason),
		"filtered_by": pe.FilteredBy,
		"model":       pe.Model,
	})
	switch pe.Reason {
	case routing.ReasonModelNotFound:
		d.responder.WriteError(w, rc, model.ErrModelNotFound.WithRequestID(rc.RequestID))
	case routing.ReasonAllKeysCooling:
		d.responder.WriteError(w, rc, &model.APIError{
			HTTPStatus: http.StatusServiceUnavailable,
			Type:       "gateway_error",
			Code:       "keys_rate_limited",
			Message:    "All keys for this model are currently rate-limited, please retry later",
			RequestID:  rc.RequestID,
		})
	case routing.ReasonNoKeys:
		d.responder.WriteError(w, rc, &model.APIError{
			HTTPStatus: http.StatusInternalServerError,
			Type:       "gateway_error",
			Code:       "no_keys_configured",
			Message:    "No upstream keys configured for model: " + pe.Model,
			RequestID:  rc.RequestID,
		})
	case routing.ReasonKeyRouteCBOpen,
		routing.ReasonAccountModelCBOpen,
		routing.ReasonProviderModelCBOpen,
		routing.ReasonProviderEndptCBOpen:
		d.responder.WriteError(w, rc, &model.APIError{
			HTTPStatus: http.StatusServiceUnavailable,
			Type:       "gateway_error",
			Code:       "provider_circuit_open",
			Message:    "Provider temporarily unavailable (" + string(pe.Reason) + ")",
			RequestID:  rc.RequestID,
		})
	default:
		d.responder.WriteError(w, rc, &model.APIError{
			HTTPStatus: http.StatusServiceUnavailable,
			Type:       "gateway_error",
			Code:       "no_available_provider",
			Message:    "No available provider for model: " + pe.Model,
			RequestID:  rc.RequestID,
		})
	}
}
```

In `Dispatch()`, replace the existing plan error handling block:

```go
// Replace:
//   if err == routing.ErrModelNotFound { ... } else { ... }
// With:
plans, err := d.planner.Plan(r.Context(), rc, d.catalog, d.keyPool)
if err != nil {
	var pe *routing.PlannerError
	if errors.As(err, &pe) {
		d.handlePlannerError(w, rc, pe)
	} else {
		d.emitDecision(rc, "routing", "planner", "reject", "detail", model.EventPriorityCritical,
			map[string]any{"requested_model": rc.Model, "error_message": err.Error()})
		d.responder.WriteError(w, rc, model.ErrUpstreamUnavailable.WithRequestID(rc.RequestID))
	}
	return
}
```

Add `"errors"` to the import block if not already present.

- [ ] **Step 7.2 — Run dispatch tests**

```bash
go test ./internal/dispatch/... -count=1 -race
```
Expected: PASS.

- [ ] **Step 7.3 — Commit**

```bash
git add internal/dispatch/dispatch.go
git commit -m "feat(dispatch): handlePlannerError maps FilterReason to structured HTTP error responses"
```

---

## Task 8: ConfigSubscriber — support new scope:key:state PubSub format

**Files:**
- Modify: `internal/runtime/config_subscriber.go`

- [ ] **Step 8.1 — Update handleHealthUpdate**

Locate `handleHealthUpdate` (~line 431). Replace it:

```go
func (s *ConfigSubscriber) handleHealthUpdate(payload string) {
	// New format: "scope:key:state" e.g. "kr:anthropic:acc1:k1:url:model:open"
	// Old format: "providerID:state" e.g. "anthropic:open"
	// Distinguish by checking if the first segment is a known scope prefix.
	firstColon := strings.Index(payload, ":")
	if firstColon < 0 {
		return
	}
	prefix := payload[:firstColon]
	switch prefix {
	case "kr", "am", "pm", "pe":
		s.handleScopedHealthUpdate(prefix, payload[firstColon+1:])
	default:
		s.handleLegacyHealthUpdate(payload)
	}
}

func (s *ConfigSubscriber) handleScopedHealthUpdate(scope, rest string) {
	// rest = "key:state" where key may contain colons
	lastColon := strings.LastIndex(rest, ":")
	if lastColon < 0 {
		return
	}
	key := rest[:lastColon]
	stateStr := rest[lastColon+1:]
	state, ok := parseCircuitState(stateStr)
	if !ok {
		slog.Warn("health update: unknown state", "scope", scope, "state", stateStr)
		return
	}
	if s.scopedCB != nil {
		s.scopedCB.SetStateFromRemote(scope, scope+":"+key, state)
	}
	slog.Debug("health update: applied scoped state", "scope", scope, "key", key, "state", stateStr)
}

func (s *ConfigSubscriber) handleLegacyHealthUpdate(payload string) {
	idx := strings.LastIndex(payload, ":")
	if idx < 0 {
		return
	}
	providerID := payload[:idx]
	stateStr := payload[idx+1:]
	state, ok := parseCircuitState(stateStr)
	if !ok {
		slog.Warn("health update: unknown state", "payload", payload)
		return
	}
	s.healthState.SetStateFromRemote(providerID, state)
	slog.Debug("health update: applied legacy provider state", "provider", providerID, "state", stateStr)
}

func parseCircuitState(s string) (CircuitState, bool) {
	switch s {
	case "open":
		return StateOpen, true
	case "half_open":
		return StateHalfOpen, true
	case "closed":
		return StateClosed, true
	default:
		return StateClosed, false
	}
}
```

- [ ] **Step 8.2 — Add scopedCB field to ConfigSubscriber**

In `ConfigSubscriber` struct, add:

```go
type ConfigSubscriber struct {
	// ... existing fields ...
	scopedCB    *ScopedCB // optional: set via SetScopedCB
}

func (s *ConfigSubscriber) SetScopedCB(cb *ScopedCB) {
	s.scopedCB = cb
}
```

- [ ] **Step 8.3 — Write backward-compat test**

```go
// In internal/runtime/config_subscriber_test.go (add to existing file):

func TestHandleHealthUpdate_LegacyFormat(t *testing.T) {
	hs := NewHealthState(nil, 10, 5, 3)
	s := &ConfigSubscriber{healthState: hs}
	s.handleHealthUpdate("anthropic:open")
	if hs.IsHealthy("anthropic") {
		t.Fatal("anthropic should be Open after legacy update")
	}
}

func TestHandleHealthUpdate_NewFormat(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	s := &ConfigSubscriber{scopedCB: cb}
	s.handleHealthUpdate("kr:anthropic:acc1:k1:url:model:open")
	if cb.keyRoute.IsHealthy("kr:anthropic:acc1:k1:url:model") {
		t.Fatal("key-route should be Open after new-format update")
	}
}

func TestHandleHealthUpdate_NewFormatNoCallback(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	var fired bool
	cb.SetTransitionCallback(func(scope, key string, old, new CircuitState) { fired = true })
	s := &ConfigSubscriber{scopedCB: cb}
	s.handleHealthUpdate("kr:anthropic:acc1:k1:url:model:open")
	if fired {
		t.Fatal("cross-node sync must not fire transition callback")
	}
}
```

- [ ] **Step 8.4 — Run tests**

```bash
go test ./internal/runtime/... -count=1 -race
```
Expected: PASS.

- [ ] **Step 8.5 — Commit**

```bash
git add internal/runtime/config_subscriber.go
git commit -m "feat(runtime): ConfigSubscriber handles scope:key:state PubSub format with legacy fallback"
```

---

## Task 9: ModelProber — model-level active health probing

**Files:**
- Create: `internal/runtime/model_prober.go`
- Create: `internal/runtime/model_prober_test.go`

- [ ] **Step 9.1 — Write failing test**

```go
// internal/runtime/model_prober_test.go
package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// mockProbeTransport returns a fixed result for all calls.
type mockProbeTransport struct {
	result *model.UpstreamResult
}

func (m *mockProbeTransport) Do(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	return m.result
}
func (m *mockProbeTransport) Stream(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return m.result
}

func TestModelProber_SuccessAdvancesRecovery(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	plan := makePlan("anthropic", "acc1", "k1", "https://api.anthropic.com", "claude-3")
	cb.keyRoute.ForceOpen(KeyRouteScope(plan))

	transport := &mockProbeTransport{result: &model.UpstreamResult{Success: true, StatusCode: 200}}
	prober := NewModelProber(cb, transport, nil)
	prober.probeOne(context.Background(), ProbeTarget{
		ProviderID:    plan.ProviderID,
		AccountID:     plan.AccountID,
		KeyID:         plan.KeyID,
		KeyPlaintext:  "sk-test",
		BaseURL:       plan.BaseURL,
		UpstreamModel: plan.UpstreamModel,
		AdapterKey:    plan.ProviderID,
	})

	entry := cb.keyRoute.entries[KeyRouteScope(plan)]
	if entry == nil || entry.probeSuccess < 1 {
		t.Fatal("successful probe should increment probeSuccess counter")
	}
}

func TestModelProber_ServerErrorKeepsOpen(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	plan := makePlan("openai", "acc1", "k1", "https://api.openai.com", "gpt-4o")
	cb.keyRoute.ForceOpen(KeyRouteScope(plan))

	transport := &mockProbeTransport{result: &model.UpstreamResult{StatusCode: 500}}
	prober := NewModelProber(cb, transport, nil)
	prober.probeOne(context.Background(), ProbeTarget{
		ProviderID:    plan.ProviderID,
		AccountID:     plan.AccountID,
		KeyID:         plan.KeyID,
		KeyPlaintext:  "sk-test",
		BaseURL:       plan.BaseURL,
		UpstreamModel: plan.UpstreamModel,
	})

	if cb.keyRoute.IsHealthy(KeyRouteScope(plan)) {
		t.Fatal("5xx probe should keep CB Open")
	}
}

func TestModelProber_401QuarantinesKey(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	plan := makePlan("openai", "acc1", "k1", "https://api.openai.com", "gpt-4o")
	cb.keyRoute.ForceOpen(KeyRouteScope(plan))

	transport := &mockProbeTransport{result: &model.UpstreamResult{StatusCode: 401}}
	prober := NewModelProber(cb, transport, nil)
	prober.probeOne(context.Background(), ProbeTarget{
		ProviderID:    plan.ProviderID,
		AccountID:     plan.AccountID,
		KeyID:         plan.KeyID,
		KeyPlaintext:  "sk-test",
		BaseURL:       plan.BaseURL,
		UpstreamModel: plan.UpstreamModel,
	})

	entry := cb.keyRoute.entries[KeyRouteScope(plan)]
	if entry == nil || !entry.quarantined {
		t.Fatal("401 probe response should quarantine the key")
	}
}

func TestModelProber_OnlyProbesOpenKeys(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	called := 0
	transport := &mockProbeTransport{result: &model.UpstreamResult{Success: true, StatusCode: 200}}
	prober := NewModelProber(cb, transport, nil)

	// No Open keys → no probes
	targets := prober.buildTargets(cb, nil)
	if len(targets) != 0 {
		t.Fatalf("expected 0 targets when no keys are Open, got %d", len(targets))
	}
	_ = called
}
```

- [ ] **Step 9.2 — Implement ModelProber**

```go
// internal/runtime/model_prober.go
package runtime

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// ProbeTarget describes a single key-route to probe.
type ProbeTarget struct {
	ProviderID    string
	AccountID     string
	KeyID         string
	KeyPlaintext  string // decrypted key, from KeyPool
	BaseURL       string
	UpstreamModel string
	AdapterKey    string // adapter to use; defaults to ProviderID
}

// probeTransport is the subset of upstream.Transport used by ModelProber.
type probeTransport interface {
	Do(ctx context.Context, plan model.AttemptPlan, rc *model.RequestContext) *model.UpstreamResult
}

// ModelProber actively probes Open key-routes using real minimal requests.
// It supplements HealthChecker (which only checks base-URL connectivity).
type ModelProber struct {
	scopedCB  *ScopedCB
	transport probeTransport
	keyPool   model.KeyPoolReader // optional: used to refresh plaintext keys

	interval     time.Duration
	probeTimeout time.Duration

	inFlight sync.Map // KeyRouteScope → struct{}: prevents concurrent probes per key
	wg       sync.WaitGroup
}

// model.KeyPoolReader is a minimal interface for fetching keys.
// Defined here to avoid importing a specific implementation.
type KeyPoolReaderFunc func(providerID string, modelHint string) []model.PoolKey

// NewModelProber creates a ModelProber. transport must not be nil.
// keyPool may be nil (probe targets will use KeyPlaintext set directly on ProbeTarget).
func NewModelProber(cb *ScopedCB, transport probeTransport, keyPool model.KeyPoolReader) *ModelProber {
	return &ModelProber{
		scopedCB:     cb,
		transport:    transport,
		keyPool:      keyPool,
		interval:     10 * time.Second,
		probeTimeout: 5 * time.Second,
	}
}

// Start launches the background probing goroutine.
func (p *ModelProber) Start(ctx context.Context) {
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		ticker := time.NewTicker(p.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				p.probeAll(ctx)
			}
		}
	}()
}

// Wait blocks until the background goroutine exits.
func (p *ModelProber) Wait() { p.wg.Wait() }

func (p *ModelProber) probeAll(ctx context.Context) {
	targets := p.buildTargets(p.scopedCB, p.keyPool)
	for _, target := range targets {
		t := target
		go func() {
			probeCtx, cancel := context.WithTimeout(ctx, p.probeTimeout)
			defer cancel()
			p.probeOne(probeCtx, t)
		}()
	}
}

// buildTargets returns probe targets for all Open/HalfOpen key-route entries.
// It is exported so tests can call it directly.
func (p *ModelProber) buildTargets(cb *ScopedCB, keyPool model.KeyPoolReader) []ProbeTarget {
	openKeys := cb.keyRoute.OpenKeys()
	var targets []ProbeTarget
	for _, scopeKey := range openKeys {
		if _, already := p.inFlight.Load(scopeKey); already {
			continue
		}
		target, ok := parseKeyRouteScope(scopeKey)
		if !ok {
			continue
		}
		if keyPool != nil {
			keys := keyPool(target.ProviderID, target.UpstreamModel)
			for _, k := range keys {
				if k.ID == target.KeyID && k.Plaintext != "" {
					target.KeyPlaintext = k.Plaintext
					break
				}
			}
		}
		if target.KeyPlaintext == "" {
			continue // can't probe without a key
		}
		targets = append(targets, target)
	}
	return targets
}

// probeOne sends a single minimal probe request and records the result.
func (p *ModelProber) probeOne(ctx context.Context, target ProbeTarget) {
	scopeKey := "kr:" + target.ProviderID + ":" + target.AccountID + ":" +
		target.KeyID + ":" + target.BaseURL + ":" + target.UpstreamModel

	if _, loaded := p.inFlight.LoadOrStore(scopeKey, struct{}{}); loaded {
		return // another goroutine is already probing this key
	}
	defer p.inFlight.Delete(scopeKey)

	adapterKey := target.AdapterKey
	if adapterKey == "" {
		adapterKey = target.ProviderID
	}
	plan := model.AttemptPlan{
		ProviderID:      target.ProviderID,
		AccountID:       target.AccountID,
		KeyID:           target.KeyID,
		BaseURL:         target.BaseURL,
		APIKey:          target.KeyPlaintext,
		UpstreamModel:   target.UpstreamModel,
		AdapterOverride: adapterKey,
		MaxOutput:       1,
	}
	rc := &model.RequestContext{
		RequestID: "probe-" + target.KeyID,
		Model:     target.UpstreamModel,
		Stream:    false,
	}
	result := p.transport.Do(ctx, plan, rc)
	if result == nil {
		return
	}

	plan2 := model.AttemptPlan{
		ProviderID:    target.ProviderID,
		AccountID:     target.AccountID,
		KeyID:         target.KeyID,
		BaseURL:       target.BaseURL,
		UpstreamModel: target.UpstreamModel,
	}

	switch {
	case result.Success:
		p.scopedCB.keyRoute.RecordSuccess(scopeKey)
		slog.Info("model probe success", "provider", target.ProviderID, "key", target.KeyID)
	case result.StatusCode == 401:
		p.scopedCB.keyRoute.Quarantine(scopeKey)
		slog.Warn("model probe: key quarantined (401)", "provider", target.ProviderID, "key", target.KeyID)
	case result.StatusCode == 403:
		p.scopedCB.accountModel.ForceOpen(AccountModelScope(plan2))
	case result.StatusCode == 404:
		p.scopedCB.providerModel.ForceOpen(ProviderModelScope(plan2))
	case result.StatusCode == 429:
		// cooling — do not modify CB
	case result.StatusCode >= 500:
		// provider still down — refresh lastChange to delay HalfOpen
		p.scopedCB.keyRoute.SetStateFromRemote(scopeKey, StateOpen)
		slog.Debug("model probe: provider still down", "provider", target.ProviderID, "key", target.KeyID, "status", result.StatusCode)
	}
}

// parseKeyRouteScope extracts ProbeTarget fields from a key-route scope key.
// Format: "kr:providerID:accountID:keyID:baseURL:upstreamModel"
func parseKeyRouteScope(key string) (ProbeTarget, bool) {
	// Strip "kr:" prefix
	if len(key) < 3 || key[:3] != "kr:" {
		return ProbeTarget{}, false
	}
	rest := key[3:]
	// Fields: providerID:accountID:keyID:baseURL:upstreamModel
	// Split on ":" — but baseURL contains "://" so we split on all colons and reassemble.
	parts := splitN(rest, ":", 5)
	if len(parts) < 5 {
		return ProbeTarget{}, false
	}
	return ProbeTarget{
		ProviderID:    parts[0],
		AccountID:     parts[1],
		KeyID:         parts[2],
		BaseURL:       parts[3],
		UpstreamModel: parts[4],
	}, true
}

func splitN(s, sep string, n int) []string {
	var parts []string
	for i := 0; i < n-1; i++ {
		idx := strings.Index(s, sep)
		if idx < 0 {
			break
		}
		parts = append(parts, s[:idx])
		s = s[idx+len(sep):]
	}
	parts = append(parts, s)
	return parts
}
```

Add `"strings"` to imports.

Note: `model.KeyPoolReader` needs to be defined. Add to `internal/model/model_catalog.go`:

```go
// KeyPoolReader is a minimal interface for fetching keys by provider and model.
// Used by ModelProber to avoid a direct dependency on *KeyPool.
type KeyPoolReader func(providerID string, modelHint string) []PoolKey
```

- [ ] **Step 9.3 — Fix mockProbeTransport test compile error**

Add `"net/http"` import to `model_prober_test.go`. The `Stream` method on `mockProbeTransport` references `http.ResponseWriter`:

```go
import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)
```

- [ ] **Step 9.4 — Run tests**

```bash
go test ./internal/runtime/... -run TestModelProber -v -count=1
```
Expected: all `TestModelProber_*` PASS.

- [ ] **Step 9.5 — Commit**

```bash
git add internal/runtime/model_prober.go internal/runtime/model_prober_test.go internal/model/model_catalog.go
git commit -m "feat(runtime): add ModelProber — model-level active health probing for Open key-routes"
```

---

## Task 10: Wire up — wire_dispatch.go + run full test suite

**Files:**
- Modify: `cmd/gateway/wire_dispatch.go`

- [ ] **Step 10.1 — Construct ScopedCB with transition callback**

In `buildDispatcher()`, after the existing `healthState` construction, add:

```go
// ---- ScopedCB (fine-grained four-layer circuit breaker) ----
scopedCB := runtime.NewScopedCB(runtime.ScopedCBConfig{
	PromoteToAccountModel:  2,
	PromoteToProviderModel: 2,
	PromoteToProviderEndpt: 2,
})
scopedCB.SetTransitionCallback(func(scope, key string, old, new runtime.CircuitState) {
	bgCtx := context.Background()
	redisHashKey := "gw:health:states:" + scope
	switch new {
	case runtime.StateOpen:
		_ = redis.HSet(bgCtx, redisHashKey, key, "open")
	case runtime.StateHalfOpen:
		_ = redis.HSet(bgCtx, redisHashKey, key, "half_open")
	case runtime.StateClosed:
		_ = redis.HDel(bgCtx, redisHashKey, key)
	}
	_ = redis.Publish(bgCtx, "gw:health:update",
		scope+":"+key+":"+new.String())
})
```

- [ ] **Step 10.2 — Replace HealthFilter with ScopedHealthFilter**

Replace:

```go
healthFilter := routing.NewHealthFilterWithProvider(healthState)
planner.RegisterFilter(healthFilter)
```

With:

```go
scopedFilter := routing.NewScopedHealthFilter(scopedCB)
planner.RegisterFilter(scopedFilter)
planner.SetScopedHealthChecker(scopedCB)
// Keep provider-level healthFilter as a second-pass fallback
healthFilter := routing.NewHealthFilterWithProvider(healthState)
planner.RegisterFilter(healthFilter)
```

- [ ] **Step 10.3 — Wire scopedCB into Executor and ConfigSubscriber**

After the dispatcher is constructed:

```go
d.executor.SetScopedCB(scopedCB)
```

In `buildRuntime` (or wherever `ConfigSubscriber` is constructed), pass `scopedCB`:

```go
// Find where ConfigSubscriber is wired in wire_runtime.go and add:
subscriber.SetScopedCB(scopedCB)
```

Return `scopedCB` from `buildDispatcher` as part of `dispatchState`:

```go
type dispatchState struct {
	healthState      *runtime.HealthState
	keyPoolState     *runtime.KeyPoolState
	metricsRecorder  observe.MetricsRecorder
	providerCCLimits map[string]int
	scopedCB         *runtime.ScopedCB  // NEW
}

// In return statement:
return d, dispatchState{
	healthState:      healthState,
	keyPoolState:     keyPoolState,
	metricsRecorder:  metricsRecorder,
	providerCCLimits: providerCCLimits,
	scopedCB:         scopedCB,           // NEW
}
```

- [ ] **Step 10.4 — Start ModelProber in wire_runtime.go**

Find where `HealthChecker` is started. After that block, add:

```go
// ModelProber: probes Open key-routes with real minimal requests.
keyPoolFn := runtime.KeyPoolReader(func(providerID, modelHint string) []model.PoolKey {
	return keyPool.GetKeys(providerID, modelHint)
})
modelProber := runtime.NewModelProber(ds.scopedCB, transport, keyPoolFn)
go modelProber.Start(ctx)
```

- [ ] **Step 10.5 — Build to verify no compilation errors**

```bash
cd D:/github/tokenplatform-gateway
make build 2>&1
```
Expected: `go build` succeeds, binary written to `bin/gateway`.

- [ ] **Step 10.6 — Run full test suite**

```bash
make test 2>&1
```
Expected: all tests PASS, no race conditions.

- [ ] **Step 10.7 — Commit**

```bash
git add cmd/gateway/wire_dispatch.go cmd/gateway/wire_runtime.go
git commit -m "feat(wire): wire ScopedCB, ScopedHealthFilter, ModelProber into gateway startup"
```

---

## Task 11: E2E circuit breaker tests

**Files:**
- Create: `internal/e2e/circuit_breaker_e2e_test.go`

- [ ] **Step 11.1 — Write E2E tests**

```go
// internal/e2e/circuit_breaker_e2e_test.go
package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/runtime"
)

// Scenario A: single key failure does not affect other keys under the same provider.
func TestCB_ScenarioA_SingleKeyFailureIsolated(t *testing.T) {
	cb := runtime.NewScopedCB(runtime.ScopedCBConfig{
		PromoteToAccountModel: 2, PromoteToProviderModel: 2, PromoteToProviderEndpt: 2,
	})

	plan1 := model.AttemptPlan{
		ProviderID: "anthropic", AccountID: "acc1", KeyID: "k1",
		BaseURL: "https://api.anthropic.com", UpstreamModel: "claude-3",
	}
	plan2 := model.AttemptPlan{
		ProviderID: "anthropic", AccountID: "acc1", KeyID: "k2",
		BaseURL: "https://api.anthropic.com", UpstreamModel: "claude-3",
	}

	// Fail k1 enough to open its key-route CB
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan1, &model.UpstreamResult{StatusCode: 500})
	}

	// k1's key-route should be Open
	if cb.IsKeyHealthy(model.ModelRoute{
		ProviderID: "anthropic", BaseURL: "https://api.anthropic.com", UpstreamName: "claude-3",
	}, model.PoolKey{ID: "k1", AccountID: "acc1"}) {
		t.Fatal("k1 should be unhealthy after 5 failures")
	}

	// k2's key-route should remain Closed (unaffected)
	if !cb.IsKeyHealthy(model.ModelRoute{
		ProviderID: "anthropic", BaseURL: "https://api.anthropic.com", UpstreamName: "claude-3",
	}, model.PoolKey{ID: "k2", AccountID: "acc1"}) {
		t.Fatal("k2 should still be healthy — single key failure must not affect siblings")
	}
}

// Scenario B: two accounts both fail → provider-model CB opens → all requests rejected.
func TestCB_ScenarioB_PromotionToProviderModel(t *testing.T) {
	cb := runtime.NewScopedCB(runtime.ScopedCBConfig{
		PromoteToAccountModel: 2, PromoteToProviderModel: 2, PromoteToProviderEndpt: 2,
	})

	route := model.ModelRoute{
		ProviderID: "anthropic", BaseURL: "https://api.anthropic.com", UpstreamName: "claude-3",
	}

	// Fail acc1/k1 and acc1/k2 → account-model for acc1 opens
	for _, keyID := range []string{"k1", "k2"} {
		for i := 0; i < 5; i++ {
			cb.RecordResult(model.AttemptPlan{
				ProviderID: "anthropic", AccountID: "acc1", KeyID: keyID,
				BaseURL: "https://api.anthropic.com", UpstreamModel: "claude-3",
			}, &model.UpstreamResult{StatusCode: 500})
		}
	}
	// Fail acc2/k3 and acc2/k4 → account-model for acc2 opens → provider-model opens
	for _, keyID := range []string{"k3", "k4"} {
		for i := 0; i < 5; i++ {
			cb.RecordResult(model.AttemptPlan{
				ProviderID: "anthropic", AccountID: "acc2", KeyID: keyID,
				BaseURL: "https://api.anthropic.com", UpstreamModel: "claude-3",
			}, &model.UpstreamResult{StatusCode: 500})
		}
	}

	// provider-model CB should now be Open → route should be unhealthy
	if cb.IsRouteHealthy(route) {
		t.Fatal("route should be unhealthy: provider-model CB should be Open after both accounts failed")
	}
}

// Scenario C: after openDuration, CB recovers via successful requests.
func TestCB_ScenarioC_Recovery(t *testing.T) {
	// Use very short openDuration for test speed
	cfg := runtime.ScopedCBConfig{PromoteToAccountModel: 5} // high threshold so no promotion
	cb := runtime.NewScopedCB(cfg)

	// Override key-route config to use short openDuration
	kr := runtime.NewCBTracker("kr", runtime.CBConfig{
		Window: 10, FailThreshold: 5, MinRequests: 5,
		RecoveryCount: 2, OpenDuration: 80 * time.Millisecond, ProbeLimit: 1,
	})
	cb.SetKeyRouteTracker(kr) // see note below

	plan := model.AttemptPlan{
		ProviderID: "openai", AccountID: "acc1", KeyID: "k1",
		BaseURL: "https://api.openai.com", UpstreamModel: "gpt-4o",
	}

	// Trip CB
	for i := 0; i < 5; i++ {
		cb.RecordResult(plan, &model.UpstreamResult{StatusCode: 500})
	}
	if cb.IsKeyHealthy(model.ModelRoute{ProviderID: "openai", BaseURL: "https://api.openai.com", UpstreamName: "gpt-4o"},
		model.PoolKey{ID: "k1", AccountID: "acc1"}) {
		t.Fatal("key should be unhealthy after 5 failures")
	}

	// Wait for openDuration to pass → CB goes HalfOpen
	time.Sleep(100 * time.Millisecond)

	// Record recoveryCount successes
	for i := 0; i < 2; i++ {
		cb.keyRoute.TryAcquireProbe(runtime.KeyRouteScope(plan))
		cb.RecordResult(plan, &model.UpstreamResult{Success: true, StatusCode: 200})
	}

	// CB should now be Closed
	if !cb.IsKeyHealthy(model.ModelRoute{ProviderID: "openai", BaseURL: "https://api.openai.com", UpstreamName: "gpt-4o"},
		model.PoolKey{ID: "k1", AccountID: "acc1"}) {
		t.Fatal("key should be healthy after recovery")
	}
}
```

Note: `SetKeyRouteTracker` needs to be added to `ScopedCB` for testability:

```go
// SetKeyRouteTracker replaces the key-route CBTracker. Used in tests only.
func (cb *ScopedCB) SetKeyRouteTracker(t *CBTracker) {
	cb.keyRoute = t
}
```

- [ ] **Step 11.2 — Run E2E tests**

```bash
go test ./internal/e2e/... -run TestCB_ -v -count=1
```
Expected: all three scenario tests PASS.

- [ ] **Step 11.3 — Run full test suite one final time**

```bash
make test 2>&1
```
Expected: all tests PASS, zero races.

- [ ] **Step 11.4 — Final commit**

```bash
git add internal/e2e/circuit_breaker_e2e_test.go internal/runtime/scoped_cb.go
git commit -m "test(e2e): add circuit breaker scenario tests A/B/C"
```

---

## Self-Review

**Spec coverage check:**

| Spec section | Covered by |
|-------------|-----------|
| 3.1/3.2 — CB granularity | Tasks 1, 2 (CBTracker + ScopedCB) |
| 3.3 — Planner diagnostics | Tasks 4, 5, 7 (PlannerError + dispatch mapping) |
| 3.4 — State sync | Task 3 (HealthState fix) + Task 8 (ConfigSubscriber) + Task 2 (fireTransition) |
| 3.5 — Probe quality | Task 9 (ModelProber) |
| §5.3 transition callback Redis | Task 10 (wire_dispatch) |
| §8 test plan | Tasks 1-2 (unit), 11 (E2E) |
| Backward compat | HealthState.SetState alias (Task 3), legacy PubSub format (Task 8) |

**Type consistency check:**
- `KeyRouteScope(plan AttemptPlan) string` — used in Tasks 2, 6, 9, 11 ✓
- `AccountModelScope(plan AttemptPlan) string` — consistent ✓
- `ScopedCBConfig.PromoteToAccountModel int` — consistent across Tasks 2, 10, 11 ✓
- `CBTracker.ForceOpen(key string)` — used in Tasks 2, 9, 11 ✓
- `CBTracker.Quarantine(key string)` — used in Tasks 2, 9 ✓
- `ScopedHealthChecker` interface (Task 4) implemented by `*ScopedCB` (Task 2): `IsRouteHealthy` + `IsKeyHealthy` ✓
- `PlannerError.Is()` satisfies `errors.Is(err, ErrNoAvailableProvider)` ✓

**Placeholder scan:** No TBD/TODO found. All code steps are complete.

**One gap addressed:** `SetKeyRouteTracker` added to `ScopedCB` in Task 11 Step 11.1 — needed for scenario C test. This is a test-only method so acceptable.
