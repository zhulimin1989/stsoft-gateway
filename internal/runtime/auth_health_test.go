package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// --------------------------------------------------------------------------
// AuthHealth — 2026-05-22 PoolKey 运行时健康跟踪
//
// 生产 case: gpt-5.5 上游(sub2api 中转)把对应 PoolKey 吊销, gateway 不知道,
// 后续请求继续打 → 上游返 401 → 网关包成 502 → 客户端持续踩坑。
//
// 这个模块的核心责任:
//   - RecordFailure: 跟踪每把 PoolKey 的连续 401 次数, 到阈值 mark 降级
//   - 降级通过 Redis Hash 跨实例共享 (gw2:key_health:auth_degraded)
//   - IsDegraded: planner 用来跳过降级 key
//   - Clear: admin re-issue 时 configsync 调用清理
//   - 状态转变发 ErrorEvent (FailStage=runtime / ErrorType=key_health)
// --------------------------------------------------------------------------

// --- Test helpers ---

type fakeAuthHealthRedis struct {
	mu        sync.Mutex
	hash      map[string]string // single hash content
	hsetCalls int
	hdelCalls int
	hgetCalls int
	hsetErr   error
	hgetErr   error
	// AUDIT-7 race repro: optional hooks invoked BEFORE the corresponding
	// hash op modifies state. Tests use them to deterministically interleave
	// HSet (RecordFailure cross-threshold) and HDel (RecordSuccess on
	// previously-degraded key) so the reorder window is observable without
	// needing real Redis network jitter.
	beforeHSet func()
	beforeHDel func()
	// P2-2 (2026-05-25): hook fires inside HGetAll AFTER the hash snapshot
	// is captured but BEFORE returning to the caller. Lets tests inject a
	// Clear into the exact Refresh-vs-Clear race window so the clearGen
	// abort path is exercised deterministically.
	hgetAllHook func()
}

func newFakeRedis() *fakeAuthHealthRedis {
	return &fakeAuthHealthRedis{hash: map[string]string{}}
}

func (f *fakeAuthHealthRedis) HSet(_ context.Context, _, field, value string) error {
	// Hook fires BEFORE any state change so test can park here and let
	// another goroutine race in. Must not hold f.mu — caller hooks may
	// trigger HDel and we'd self-deadlock.
	f.mu.Lock()
	hook := f.beforeHSet
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hsetCalls++
	if f.hsetErr != nil {
		return f.hsetErr
	}
	f.hash[field] = value
	return nil
}

func (f *fakeAuthHealthRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	f.mu.Lock()
	f.hgetCalls++
	if f.hgetErr != nil {
		err := f.hgetErr
		f.mu.Unlock()
		return nil, err
	}
	out := make(map[string]string, len(f.hash))
	for k, v := range f.hash {
		out[k] = v
	}
	hook := f.hgetAllHook
	f.mu.Unlock()
	// P2-2: hook runs AFTER we built the snapshot but BEFORE returning,
	// so a caller-injected Clear lands in the exact race window the
	// clearGen abort is designed to detect. Must run without holding
	// f.mu — the hook is allowed to call back into other fakeRedis ops.
	if hook != nil {
		hook()
	}
	return out, nil
}

func (f *fakeAuthHealthRedis) HDel(_ context.Context, _, field string) error {
	f.mu.Lock()
	hook := f.beforeHDel
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hdelCalls++
	delete(f.hash, field)
	return nil
}

// Unused-but-required Redis methods (returning zero values). Auth-health
// only uses HSet/HGetAll/HDel.
func (f *fakeAuthHealthRedis) Eval(_ context.Context, _ string, _ []string, _ ...any) (any, error) {
	return nil, nil
}
func (f *fakeAuthHealthRedis) Get(_ context.Context, _ string) (string, error)       { return "", nil }
func (f *fakeAuthHealthRedis) Set(_ context.Context, _, _ string, _ int) error       { return nil }
func (f *fakeAuthHealthRedis) Incr(_ context.Context, _ string) (int64, error)       { return 0, nil }
func (f *fakeAuthHealthRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) {
	return 0, nil
}
func (f *fakeAuthHealthRedis) Decr(_ context.Context, _ string) (int64, error)              { return 0, nil }
func (f *fakeAuthHealthRedis) Ping(_ context.Context) error                                 { return nil }
func (f *fakeAuthHealthRedis) HGet(_ context.Context, _, _ string) (string, error)          { return "", nil }
func (f *fakeAuthHealthRedis) Del(_ context.Context, _ string) error                        { return nil }
func (f *fakeAuthHealthRedis) SMembers(_ context.Context, _ string) ([]string, error)       { return nil, nil }
func (f *fakeAuthHealthRedis) PTTL(_ context.Context, _ string) (int64, error)              { return -2, nil }
func (f *fakeAuthHealthRedis) Expire(_ context.Context, _ string, _ int) error              { return nil }
func (f *fakeAuthHealthRedis) Publish(_ context.Context, _, _ string) error                 { return nil }
func (f *fakeAuthHealthRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return make(chan string), nil
}
func (f *fakeAuthHealthRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "", nil
}
func (f *fakeAuthHealthRedis) Close() error { return nil }

// fakeErrorEmitter (historical name) records the OpsEvents AuthHealth
// publishes on degrade/recover transitions. Audit Phase 7A (2026-05-24):
// runtime events migrated from ErrorEvent → OpsEvent. The struct keeps
// its original name to minimise test diff; only the captured type changed.
type fakeErrorEmitter struct {
	mu     sync.Mutex
	events []*model.OpsEvent
}

func (e *fakeErrorEmitter) EmitOps(evt *model.OpsEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, evt)
}

func (e *fakeErrorEmitter) snapshot() []*model.OpsEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	cp := make([]*model.OpsEvent, len(e.events))
	copy(cp, e.events)
	return cp
}

func testCfg() AuthHealthConfig {
	return AuthHealthConfig{
		FailureThreshold: 3,
		FailureWindowSec: 60,
		CoolingSec:       900,
	}
}

func newTestHealth(t *testing.T) (*AuthHealth, *fakeAuthHealthRedis, *fakeErrorEmitter) {
	t.Helper()
	r := newFakeRedis()
	em := &fakeErrorEmitter{}
	ah := NewAuthHealth(r, "test-node", em, testCfg())
	return ah, r, em
}

// --- A1: first failure, no degrade yet ---

func TestAuthHealth_A1_FirstFailureNotDegraded(t *testing.T) {
	ah, r, em := newTestHealth(t)
	ah.RecordFailure(context.Background(), "key-1", "prov-1", "req-1")

	if ah.IsDegraded("key-1") {
		t.Error("after 1 failure, must not be degraded")
	}
	if r.hsetCalls != 0 {
		t.Errorf("expected 0 HSet calls before threshold, got %d", r.hsetCalls)
	}
	if len(em.snapshot()) != 0 {
		t.Errorf("expected 0 ErrorEvents before threshold, got %d", len(em.snapshot()))
	}
}

// --- A2: cross threshold triggers degrade + Redis write + ErrorEvent ---

func TestAuthHealth_A2_ThresholdTriggersDegrade(t *testing.T) {
	ah, r, em := newTestHealth(t)
	ctx := context.Background()
	ah.RecordFailure(ctx, "key-2", "prov-2", "req-1")
	ah.RecordFailure(ctx, "key-2", "prov-2", "req-2")
	ah.RecordFailure(ctx, "key-2", "prov-2", "req-3") // crosses threshold=3

	if !ah.IsDegraded("key-2") {
		t.Fatal("key must be degraded after 3 failures")
	}
	if r.hsetCalls != 1 {
		t.Errorf("expected exactly 1 HSet on threshold crossing, got %d", r.hsetCalls)
	}
	events := em.snapshot()
	if len(events) != 1 {
		t.Fatalf("expected exactly 1 ErrorEvent, got %d", len(events))
	}
	e := events[0]
	if e.Operation != model.OpsOperationUpstreamKeyAuthDegraded {
		t.Errorf("Operation: got %q want %q", e.Operation, model.OpsOperationUpstreamKeyAuthDegraded)
	}
	if e.Attributes["pool_key_id"] != "key-2" {
		t.Errorf("Attributes[pool_key_id]: got %v want key-2", e.Attributes["pool_key_id"])
	}
	if e.Source != "runtime" {
		t.Errorf("Source: got %q want runtime", e.Source)
	}
	// Q4 review: pin Severity wire value via the constant (alerting rules
	// key on the exact string — typo or const rename without a value bump
	// would silently break the warn-level page).
	if e.Severity != model.OpsSeverityWarn {
		t.Errorf("Severity: got %q want %q", e.Severity, model.OpsSeverityWarn)
	}
	// Redis marker shape sanity
	r.mu.Lock()
	raw := r.hash["key-2"]
	r.mu.Unlock()
	var marker AuthDegradedMarker
	if err := json.Unmarshal([]byte(raw), &marker); err != nil {
		t.Fatalf("marker not valid JSON: %v\n%s", err, raw)
	}
	if marker.PoolKeyID != "key-2" {
		t.Errorf("marker.PoolKeyID: got %q", marker.PoolKeyID)
	}
	if marker.MarkedByNode != "test-node" {
		t.Errorf("marker.MarkedByNode: got %q", marker.MarkedByNode)
	}
	if marker.ConsecutiveCount != 3 {
		t.Errorf("marker.ConsecutiveCount: got %d", marker.ConsecutiveCount)
	}
	if marker.ExpiresAtNs <= marker.MarkedAtNs {
		t.Error("marker.ExpiresAtNs must be > MarkedAtNs")
	}
}

// --- A3: success resets counter (no degrade) ---

func TestAuthHealth_A3_SuccessResetsCounter(t *testing.T) {
	ah, r, _ := newTestHealth(t)
	ctx := context.Background()
	ah.RecordFailure(ctx, "key-3", "prov", "req-1")
	ah.RecordFailure(ctx, "key-3", "prov", "req-2")
	ah.RecordSuccess(ctx, "key-3")
	ah.RecordFailure(ctx, "key-3", "prov", "req-3")
	// 1 failure post-reset, NOT 3 → still not degraded
	if ah.IsDegraded("key-3") {
		t.Error("counter not reset by RecordSuccess")
	}
	if r.hsetCalls != 0 {
		t.Errorf("expected 0 HSet, got %d", r.hsetCalls)
	}
}

// --- A4: success-reset isolation ---

func TestAuthHealth_A4_SuccessResetThenAccumulate(t *testing.T) {
	ah, _, _ := newTestHealth(t)
	ctx := context.Background()
	ah.RecordFailure(ctx, "key-4", "prov", "req-1")
	ah.RecordFailure(ctx, "key-4", "prov", "req-2")
	ah.RecordSuccess(ctx, "key-4")
	ah.RecordFailure(ctx, "key-4", "prov", "req-3")
	ah.RecordFailure(ctx, "key-4", "prov", "req-4")
	// Only 2 post-reset, threshold is 3 — must not degrade
	if ah.IsDegraded("key-4") {
		t.Error("must not degrade with 2 failures after reset")
	}
}

// --- A5: concurrent failures on same key produce single degrade ---

func TestAuthHealth_A5_ConcurrentSameKey(t *testing.T) {
	ah, r, em := newTestHealth(t)
	ctx := context.Background()

	var wg sync.WaitGroup
	const n = 100
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ah.RecordFailure(ctx, "key-5", "prov", fmt.Sprintf("req-%d", i))
		}(i)
	}
	wg.Wait()

	if !ah.IsDegraded("key-5") {
		t.Error("expected degraded after 100 concurrent failures")
	}
	// One degrade transition = one Redis write + one ErrorEvent (de-dup)
	if r.hsetCalls != 1 {
		t.Errorf("expected exactly 1 HSet (de-dup), got %d", r.hsetCalls)
	}
	if got := len(em.snapshot()); got != 1 {
		t.Errorf("expected exactly 1 ErrorEvent (de-dup), got %d", got)
	}
}

// --- A6: concurrent failures on different keys don't interfere ---

func TestAuthHealth_A6_ConcurrentDifferentKeys(t *testing.T) {
	ah, _, _ := newTestHealth(t)
	ctx := context.Background()

	var wg sync.WaitGroup
	for k := 0; k < 5; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			id := fmt.Sprintf("key-%d", k)
			ah.RecordFailure(ctx, id, "prov", "r1")
			ah.RecordFailure(ctx, id, "prov", "r2")
		}(k)
	}
	wg.Wait()

	for k := 0; k < 5; k++ {
		id := fmt.Sprintf("key-%d", k)
		if ah.IsDegraded(id) {
			t.Errorf("%s should not be degraded with 2 failures", id)
		}
	}
}

// --- A7: IsDegraded after degrade reads memory only ---

func TestAuthHealth_A7_IsDegradedReadsMemoryOnly(t *testing.T) {
	ah, r, _ := newTestHealth(t)
	ctx := context.Background()
	ah.RecordFailure(ctx, "key-7", "prov", "r1")
	ah.RecordFailure(ctx, "key-7", "prov", "r2")
	ah.RecordFailure(ctx, "key-7", "prov", "r3") // degrade

	hgetBefore := r.hgetCalls
	for i := 0; i < 100; i++ {
		ah.IsDegraded("key-7")
		ah.IsDegraded("key-nonexistent")
	}
	if r.hgetCalls != hgetBefore {
		t.Errorf("IsDegraded touched Redis (got %d new HGetAll calls)", r.hgetCalls-hgetBefore)
	}
}

// --- A8: RefreshSnapshot pulls from Redis ---

func TestAuthHealth_A8_RefreshPullsFromRedis(t *testing.T) {
	ah, r, _ := newTestHealth(t)
	// Simulate another gateway instance writing to Redis directly
	now := time.Now().UnixNano()
	marker := AuthDegradedMarker{
		PoolKeyID:        "key-from-peer",
		MarkedAtNs:       now,
		ExpiresAtNs:      now + int64(time.Hour),
		MarkedByNode:     "peer-node",
		ConsecutiveCount: 3,
	}
	bs, _ := json.Marshal(marker)
	r.mu.Lock()
	r.hash["key-from-peer"] = string(bs)
	r.mu.Unlock()

	if ah.IsDegraded("key-from-peer") {
		t.Fatal("before refresh, peer's mark must not be visible")
	}
	if err := ah.RefreshSnapshot(context.Background()); err != nil {
		t.Fatalf("RefreshSnapshot: %v", err)
	}
	if !ah.IsDegraded("key-from-peer") {
		t.Error("after refresh, peer's mark must be visible")
	}
}

// --- A9: TTL expired entry dropped on refresh ---

func TestAuthHealth_A9_ExpiredEntryDroppedOnRefresh(t *testing.T) {
	ah, r, _ := newTestHealth(t)
	now := time.Now().UnixNano()
	// expires_at < now → expired
	expired := AuthDegradedMarker{
		PoolKeyID:   "key-expired",
		MarkedAtNs:  now - int64(time.Hour),
		ExpiresAtNs: now - int64(time.Minute),
	}
	bs, _ := json.Marshal(expired)
	r.mu.Lock()
	r.hash["key-expired"] = string(bs)
	r.mu.Unlock()

	if err := ah.RefreshSnapshot(context.Background()); err != nil {
		t.Fatalf("RefreshSnapshot: %v", err)
	}
	if ah.IsDegraded("key-expired") {
		t.Error("expired entry must be excluded from snapshot")
	}
	// Housekeeping: should HDel
	r.mu.Lock()
	_, stillExists := r.hash["key-expired"]
	r.mu.Unlock()
	if stillExists {
		t.Error("expected expired entry to be HDel'd from Redis as housekeeping")
	}
}

// --- A10: Clear removes Redis + memory ---

func TestAuthHealth_A10_ClearRemovesAllState(t *testing.T) {
	ah, r, _ := newTestHealth(t)
	ctx := context.Background()
	ah.RecordFailure(ctx, "key-10", "prov", "r1")
	ah.RecordFailure(ctx, "key-10", "prov", "r2")
	ah.RecordFailure(ctx, "key-10", "prov", "r3")
	if !ah.IsDegraded("key-10") {
		t.Fatal("setup: should be degraded")
	}

	ah.Clear(ctx, "key-10")
	if ah.IsDegraded("key-10") {
		t.Error("after Clear, must not be degraded")
	}
	r.mu.Lock()
	_, exists := r.hash["key-10"]
	r.mu.Unlock()
	if exists {
		t.Error("after Clear, Redis hash field must be deleted")
	}

	// Counter also reset — 3 NEW failures required to re-degrade
	ah.RecordFailure(ctx, "key-10", "prov", "r4")
	ah.RecordFailure(ctx, "key-10", "prov", "r5")
	if ah.IsDegraded("key-10") {
		t.Error("counter must be reset by Clear (2 failures shouldn't trip threshold=3)")
	}
}

// --- A11: state transition active→degraded fires ErrorEvent ---
// (covered by A2 — verified ErrorCode + 1 emit)

// --- A12: state transition degraded→active fires ErrorEvent ---

func TestAuthHealth_A12_RecoveryEmitsErrorEvent(t *testing.T) {
	ah, r, em := newTestHealth(t)
	ctx := context.Background()
	ah.RecordFailure(ctx, "key-12", "prov", "r1")
	ah.RecordFailure(ctx, "key-12", "prov", "r2")
	ah.RecordFailure(ctx, "key-12", "prov", "r3")
	// degrade fired

	ah.RecordSuccess(ctx, "key-12")
	if ah.IsDegraded("key-12") {
		t.Fatal("post-success: must not be degraded")
	}
	r.mu.Lock()
	_, exists := r.hash["key-12"]
	r.mu.Unlock()
	if exists {
		t.Error("post-recovery: Redis marker must be HDel'd")
	}

	events := em.snapshot()
	if len(events) != 2 {
		t.Fatalf("expected 2 OpsEvents (degrade + recover), got %d", len(events))
	}
	if events[0].Operation != model.OpsOperationUpstreamKeyAuthDegraded {
		t.Errorf("first event must be degraded; got %q", events[0].Operation)
	}
	if events[1].Operation != model.OpsOperationUpstreamKeyRecovered {
		t.Errorf("second event must be recovered; got %q", events[1].Operation)
	}
	// F1 (review): degrade and recover OpsEvents must both carry ProviderID
	// so the alerting / on-call dashboard can correlate them as one PoolKey's
	// state-transition cycle. Previously the recovery path emitted with
	// ProviderID="" because the snapshot didn't carry it.
	if events[0].ProviderID != "prov" {
		t.Errorf("degraded ProviderID lost: %q", events[0].ProviderID)
	}
	if events[1].ProviderID != "prov" {
		t.Errorf("recovery ProviderID lost: %q (asymmetric with degrade)", events[1].ProviderID)
	}
	// Q4 review: Severity contract — degraded is warn-level (someone should
	// see it), recovered is info-level (heal signal, no page).
	if events[0].Severity != model.OpsSeverityWarn {
		t.Errorf("degraded Severity: got %q want %q", events[0].Severity, model.OpsSeverityWarn)
	}
	if events[1].Severity != model.OpsSeverityInfo {
		t.Errorf("recovery Severity: got %q want %q", events[1].Severity, model.OpsSeverityInfo)
	}
}

// --- A13: Redis HSet failure → memory retains, no panic ---

func TestAuthHealth_A13_RedisHSetFailureGraceful(t *testing.T) {
	ah, r, em := newTestHealth(t)
	r.mu.Lock()
	r.hsetErr = errors.New("redis disconnected")
	r.mu.Unlock()
	ctx := context.Background()

	ah.RecordFailure(ctx, "key-13", "prov", "r1")
	ah.RecordFailure(ctx, "key-13", "prov", "r2")
	ah.RecordFailure(ctx, "key-13", "prov", "r3")

	// Memory state must still be degraded — local instance protected even
	// when cross-instance sync (Redis) failed.
	if !ah.IsDegraded("key-13") {
		t.Error("memory must retain degraded state even when Redis fails")
	}
	// ErrorEvent still emitted so monitoring/admin see the signal
	if got := len(em.snapshot()); got != 1 {
		t.Errorf("ErrorEvent must still emit on Redis failure; got %d", got)
	}
}

// --- A14: Redis HGetAll failure on Refresh → keeps stale, returns error ---

func TestAuthHealth_A14_RefreshFailureKeepsStale(t *testing.T) {
	ah, r, _ := newTestHealth(t)
	ctx := context.Background()
	// Pre-populate via local degrade
	ah.RecordFailure(ctx, "key-14", "prov", "r1")
	ah.RecordFailure(ctx, "key-14", "prov", "r2")
	ah.RecordFailure(ctx, "key-14", "prov", "r3")
	if !ah.IsDegraded("key-14") {
		t.Fatal("setup: should be degraded")
	}

	// Make subsequent HGetAll fail
	r.mu.Lock()
	r.hgetErr = errors.New("redis read failure")
	r.mu.Unlock()

	err := ah.RefreshSnapshot(ctx)
	if err == nil {
		t.Fatal("expected error from RefreshSnapshot when Redis HGetAll fails")
	}
	// Stale snapshot survives — local-instance correctness on Redis blip
	if !ah.IsDegraded("key-14") {
		t.Error("stale snapshot must remain visible on Redis read failure")
	}
}

// --- Additional: config hot reload via SetConfig ---

func TestAuthHealth_SetConfig_HotReload(t *testing.T) {
	ah, _, _ := newTestHealth(t)
	ctx := context.Background()
	// Tighten threshold to 1 — single failure should now degrade
	ah.SetConfig(AuthHealthConfig{
		FailureThreshold: 1,
		FailureWindowSec: 60,
		CoolingSec:       900,
	})
	ah.RecordFailure(ctx, "key-hr", "prov", "r1")
	if !ah.IsDegraded("key-hr") {
		t.Error("after SetConfig(threshold=1), single failure must degrade")
	}
}

// --- Additional: failure window expires resets counter ---

func TestAuthHealth_FailureWindow_ExpiryResets(t *testing.T) {
	ah, _, _ := newTestHealth(t)
	// Inject a clock so we control time
	var clockNs atomic.Int64
	clockNs.Store(time.Now().UnixNano())
	ah.clock = func() time.Time { return time.Unix(0, clockNs.Load()) }
	ctx := context.Background()

	ah.RecordFailure(ctx, "key-w", "prov", "r1")
	ah.RecordFailure(ctx, "key-w", "prov", "r2")
	// Advance past window (60s default + 1s)
	clockNs.Add(int64(61 * time.Second))
	ah.RecordFailure(ctx, "key-w", "prov", "r3")
	ah.RecordFailure(ctx, "key-w", "prov", "r4")
	// Counter restarted at the 3rd failure (window-expiry reset). Only 2
	// failures in the new window. threshold=3 ⇒ not degraded.
	if ah.IsDegraded("key-w") {
		t.Error("expected counter to reset on window expiry")
	}
}

// AUDIT-7 (2026-05-24): RecordFailure/RecordSuccess Redis-reorder race fix.
//
// Production scenario without the fix:
//  1. Upstream returns 401 burst on key K (sub2api revoked the key).
//  2. RecordFailure crosses threshold → in-memory snapshot[K]=true,
//     then HSet to Redis hash. Once snapshot is updated, the goroutine
//     releases snapshotMu before HSet completes.
//  3. RecordSuccess fires concurrently; it sees wasDegraded=true,
//     removes K from snapshot, releases snapshotMu, then HDel from Redis.
//  4. At the network layer, HSet and HDel can commit in EITHER order
//     (multiple Redis connections in the pool). Result: Redis state can
//     contradict in-memory state for up to one RefreshSnapshot window.
//
// Fix: per-poolKeyID serialisation lock held across the snapshot mutation
// AND the Redis write. Tests below assert the fix is in effect by
// parking RecordFailure inside HSet and verifying that a concurrent
// RecordSuccess is BLOCKED (cannot HDel before HSet returns) — the
// behaviour required for Redis to match in-memory state.

func TestAuthHealth_AUDIT7_ConcurrentSuccessBlocksUntilFailureHSetReturns(t *testing.T) {
	ah, r, _ := newTestHealth(t)
	ctx := context.Background()

	// Park the threshold-crossing HSet.
	hsetEntered := make(chan struct{})
	hsetRelease := make(chan struct{})
	r.mu.Lock()
	r.beforeHSet = func() {
		select {
		case <-hsetEntered:
		default:
			close(hsetEntered)
		}
		<-hsetRelease
	}
	r.mu.Unlock()

	// A: 3 RecordFailures, 3rd parks in HSet (holding per-key lock).
	doneA := make(chan struct{})
	go func() {
		defer close(doneA)
		ah.RecordFailure(ctx, "key-race", "prov", "rA-1")
		ah.RecordFailure(ctx, "key-race", "prov", "rA-2")
		ah.RecordFailure(ctx, "key-race", "prov", "rA-3")
	}()

	select {
	case <-hsetEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("RecordFailure did not reach HSet within 2s — test setup broken")
	}

	// B: RecordSuccess on the same key. With the fix, B must BLOCK on
	// the per-key lock until A releases. Without the fix, B's HDel
	// would race ahead and either reach Redis before or after A's HSet
	// depending on network jitter.
	doneB := make(chan struct{})
	go func() {
		defer close(doneB)
		ah.RecordSuccess(ctx, "key-race")
	}()

	// Give B plenty of time to enter the keyLock contention. If the
	// fix is in place, B is stuck and r.hdelCalls stays 0.
	time.Sleep(100 * time.Millisecond)

	r.mu.Lock()
	hdelBeforeRelease := r.hdelCalls
	r.mu.Unlock()
	if hdelBeforeRelease != 0 {
		t.Fatalf("RACE: RecordSuccess HDel'd while RecordFailure HSet was still in-flight (hdelCalls=%d) — per-key serialisation broken", hdelBeforeRelease)
	}

	// Release A's HSet. A finishes; B then acquires the per-key lock
	// and proceeds with its HDel.
	close(hsetRelease)
	<-doneA
	select {
	case <-doneB:
	case <-time.After(2 * time.Second):
		t.Fatal("RecordSuccess did not finish within 2s after RecordFailure released — possible deadlock")
	}

	// Final state: Redis matches in-memory (snapshot clean, hash clean).
	if ah.IsDegraded("key-race") {
		t.Fatal("local snapshot must be clean after RecordSuccess, but IsDegraded=true")
	}
	r.mu.Lock()
	_, redisStillDegraded := r.hash["key-race"]
	hsetCount := r.hsetCalls
	hdelCount := r.hdelCalls
	r.mu.Unlock()
	if redisStillDegraded {
		t.Fatal("Redis must NOT have the degraded marker after RecordSuccess — but it does")
	}
	// Exactly one HSet (the threshold cross) and one HDel (the success).
	if hsetCount != 1 || hdelCount != 1 {
		t.Fatalf("expected exactly 1 HSet + 1 HDel, got hset=%d hdel=%d", hsetCount, hdelCount)
	}
}

// Symmetric direction: park RecordSuccess inside HDel, verify a
// concurrent threshold-crossing RecordFailure blocks until HDel returns.
func TestAuthHealth_AUDIT7_ConcurrentFailureBlocksUntilSuccessHDelReturns(t *testing.T) {
	ah, r, _ := newTestHealth(t)
	ctx := context.Background()

	// Pre-degrade so RecordSuccess has something to HDel.
	ah.RecordFailure(ctx, "key-race2", "prov", "r1")
	ah.RecordFailure(ctx, "key-race2", "prov", "r2")
	ah.RecordFailure(ctx, "key-race2", "prov", "r3")
	if !ah.IsDegraded("key-race2") {
		t.Fatal("setup: key must be degraded after 3 failures")
	}
	r.mu.Lock()
	r.hsetCalls = 0
	r.hdelCalls = 0
	hdelEntered := make(chan struct{})
	hdelRelease := make(chan struct{})
	r.beforeHDel = func() {
		select {
		case <-hdelEntered:
		default:
			close(hdelEntered)
		}
		<-hdelRelease
	}
	r.mu.Unlock()

	// B: RecordSuccess → parks in HDel (holding per-key lock).
	doneB := make(chan struct{})
	go func() {
		defer close(doneB)
		ah.RecordSuccess(ctx, "key-race2")
	}()

	select {
	case <-hdelEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("RecordSuccess did not reach HDel within 2s")
	}

	// A: 3 RecordFailures concurrently. They must BLOCK until B
	// releases (because B's RecordSuccess already deleted the counter,
	// A would re-cross threshold and HSet — but per-key lock prevents
	// HSet from committing while B's HDel is still in-flight).
	doneA := make(chan struct{})
	go func() {
		defer close(doneA)
		ah.RecordFailure(ctx, "key-race2", "prov", "rA-1")
		ah.RecordFailure(ctx, "key-race2", "prov", "rA-2")
		ah.RecordFailure(ctx, "key-race2", "prov", "rA-3")
	}()

	time.Sleep(100 * time.Millisecond)

	r.mu.Lock()
	hsetBeforeRelease := r.hsetCalls
	r.mu.Unlock()
	if hsetBeforeRelease != 0 {
		t.Fatalf("RACE: RecordFailure HSet'd while RecordSuccess HDel was still in-flight (hsetCalls=%d) — per-key serialisation broken", hsetBeforeRelease)
	}

	close(hdelRelease)
	<-doneB
	select {
	case <-doneA:
	case <-time.After(2 * time.Second):
		t.Fatal("RecordFailure did not finish within 2s after RecordSuccess released — possible deadlock")
	}

	// Final state: A's RecordFailures crossed threshold last (B's
	// RecordSuccess ran first, deleted counter, then A started fresh
	// and hit 3). So both snapshot and Redis should show degraded.
	if !ah.IsDegraded("key-race2") {
		t.Fatal("local snapshot must say degraded after A's RecordFailure crossed threshold last")
	}
	r.mu.Lock()
	_, redisHasMarker := r.hash["key-race2"]
	r.mu.Unlock()
	if !redisHasMarker {
		t.Fatal("Redis must have the degraded marker (A's HSet committed last) — but doesn't")
	}
}

// Distinct keys must NOT serialise — the per-key lock is per-key, not
// global. Catches a regression where someone accidentally uses a single
// mutex for all keys.
func TestAuthHealth_AUDIT7_DifferentKeysDoNotSerialise(t *testing.T) {
	ah, r, _ := newTestHealth(t)
	ctx := context.Background()

	// Park HSet on key-A only by checking field inside the hook would
	// require the fake to surface the field; simpler approach: just
	// park ALL HSets and have two goroutines drive two different keys,
	// then assert BOTH reached the parked state (proves they ran in
	// parallel, not serialised behind one another).
	parkA := make(chan struct{})
	parkB := make(chan struct{})
	bothParked := make(chan struct{})
	var inFlight atomic.Int32

	r.mu.Lock()
	r.beforeHSet = func() {
		n := inFlight.Add(1)
		if n == 2 {
			close(bothParked)
		}
		// Each goroutine parks until ITS release fires. We can't tell
		// which key triggered this callback from the fake, so we
		// release both at the same time below.
		select {
		case <-parkA:
		case <-parkB:
		}
	}
	r.mu.Unlock()

	go func() {
		ah.RecordFailure(ctx, "key-A", "prov", "rA1")
		ah.RecordFailure(ctx, "key-A", "prov", "rA2")
		ah.RecordFailure(ctx, "key-A", "prov", "rA3") // crosses → HSet → parks
	}()
	go func() {
		ah.RecordFailure(ctx, "key-B", "prov", "rB1")
		ah.RecordFailure(ctx, "key-B", "prov", "rB2")
		ah.RecordFailure(ctx, "key-B", "prov", "rB3") // crosses → HSet → parks
	}()

	select {
	case <-bothParked:
		// Both reached HSet concurrently — per-key isolation works.
	case <-time.After(2 * time.Second):
		t.Fatal("only one goroutine reached HSet within 2s — different keys are being serialised")
	}
	close(parkA)
	close(parkB)
}

// --- P2-1 (2026-05-25): RecordSuccess fast-path ---
//
// Audit finding: RecordSuccess used to acquire keyLock + countersMu +
// snapshotMu on every successful upstream call — including the >99% case
// where the key has never had a failure (no counter, not degraded).
// Three lock acquires at 10k+ RPS = wasted work.
//
// The fix adds a lock-free `hasState` sync.Map indicator. Tests below pin:
//   1. Never-seen key → no slow-path work (no Redis HDel, no event)
//   2. Previously-failed-then-recovered key → second RecordSuccess
//      fast-paths (hasState got deleted by the first slow-path entry)
//   3. Degraded key → slow-path still runs HDel + recovery event
//   4. Clear deletes hasState so post-Clear RecordSuccess fast-paths

func TestAuthHealth_RecordSuccess_FastPath_NeverSeenKey(t *testing.T) {
	r := newFakeRedis()
	emit := &fakeErrorEmitter{}
	ah := NewAuthHealth(r, "node-1", emit, AuthHealthConfig{
		FailureThreshold: 3, FailureWindowSec: 60, CoolingSec: 60,
	})

	for i := 0; i < 100; i++ {
		ah.RecordSuccess(context.Background(), "fresh-key-never-failed")
	}

	if r.hdelCalls != 0 {
		t.Errorf("RecordSuccess on never-seen key MUST NOT hit Redis HDel; got %d calls", r.hdelCalls)
	}
	if got := len(emit.snapshot()); got != 0 {
		t.Errorf("RecordSuccess on never-seen key MUST NOT emit events; got %d", got)
	}
}

func TestAuthHealth_RecordSuccess_FastPath_AfterRecovery(t *testing.T) {
	// Once a key recovers (slow-path deletes hasState), subsequent
	// successes on that same key must fast-path.
	r := newFakeRedis()
	emit := &fakeErrorEmitter{}
	ah := NewAuthHealth(r, "node-1", emit, AuthHealthConfig{
		FailureThreshold: 1, FailureWindowSec: 60, CoolingSec: 60,
	})

	// Mark degraded.
	ah.RecordFailure(context.Background(), "k1", "prov", "req-fail")
	if r.hsetCalls != 1 {
		t.Fatalf("setup: expected 1 HSet for degrade, got %d", r.hsetCalls)
	}

	// Recovery — slow path, HDel + recovery event.
	ah.RecordSuccess(context.Background(), "k1")
	if r.hdelCalls != 1 {
		t.Fatalf("recovery: expected 1 HDel, got %d", r.hdelCalls)
	}

	hdelBefore := r.hdelCalls
	eventsBefore := len(emit.snapshot())
	// Further successes on the now-clean key: fast-path, no Redis traffic.
	for i := 0; i < 50; i++ {
		ah.RecordSuccess(context.Background(), "k1")
	}
	if r.hdelCalls != hdelBefore {
		t.Errorf("after recovery, additional successes MUST fast-path; got %d HDel (was %d)",
			r.hdelCalls, hdelBefore)
	}
	if len(emit.snapshot()) != eventsBefore {
		t.Errorf("after recovery, no further events expected; got %d (was %d)",
			len(emit.snapshot()), eventsBefore)
	}
}

func TestAuthHealth_RecordSuccess_SlowPath_StillRecoversDegraded(t *testing.T) {
	// Fast-path must not regress the recovery semantics — when hasState is
	// set (degraded), slow path runs HDel + recovery event.
	r := newFakeRedis()
	emit := &fakeErrorEmitter{}
	ah := NewAuthHealth(r, "node-1", emit, AuthHealthConfig{
		FailureThreshold: 2, FailureWindowSec: 60, CoolingSec: 60,
	})

	ah.RecordFailure(context.Background(), "k2", "prov", "f1")
	ah.RecordFailure(context.Background(), "k2", "prov", "f2") // crosses → HSet
	ah.RecordSuccess(context.Background(), "k2")               // half-open success → HDel + emit

	if r.hsetCalls != 1 {
		t.Errorf("expected 1 HSet (degrade), got %d", r.hsetCalls)
	}
	if r.hdelCalls != 1 {
		t.Errorf("expected 1 HDel (recovery), got %d", r.hdelCalls)
	}
	if len(emit.snapshot()) != 2 {
		t.Errorf("expected 2 events (degrade + recover), got %d", len(emit.snapshot()))
	}
}

// P2-2 (2026-05-25): Clear-vs-Refresh ordering. Pre-fix race had
// RefreshSnapshot's HGetAll capture a marker, then Clear ran and HDel'd
// Redis, then RefreshSnapshot's snapshot-swap installed the captured
// (stale) marker — resurrecting it for ~30-60s. Generation-counter
// abort is the fix.
//
// fakeAuthHealthRedis.hgetAllHook lets us wedge the race deterministically:
// HGetAll captures the data, hook fires Clear (bumping clearGen), Refresh
// then re-reads clearGen at swap time → mismatch → abort.
func TestAuthHealth_Refresh_AbortsWhenClearMidFlight(t *testing.T) {
	r := newFakeRedis()
	// Seed Redis with a degraded marker for k1.
	marker := AuthDegradedMarker{
		PoolKeyID:   "k1",
		ProviderID:  "prov",
		MarkedAtNs:  1000,
		ExpiresAtNs: 9_000_000_000_000_000_000, // year ~2255
	}
	bs, _ := json.Marshal(marker)
	r.hash["k1"] = string(bs)

	emit := &fakeErrorEmitter{}
	ah := NewAuthHealth(r, "node-1", emit, AuthHealthConfig{
		FailureThreshold: 3, FailureWindowSec: 60, CoolingSec: 60,
	})

	// Wire the hook so HGetAll's caller (Refresh) sees the marker, but
	// before Refresh swaps the snapshot we call Clear — which bumps
	// clearGen and HDels Redis. Refresh's clearGen re-check must catch
	// the mismatch and abort the swap.
	r.mu.Lock()
	r.hgetAllHook = func() {
		ah.Clear(context.Background(), "k1")
	}
	r.mu.Unlock()

	if err := ah.RefreshSnapshot(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	if ah.IsDegraded("k1") {
		t.Error("after Clear-during-Refresh race, k1 must NOT appear degraded; marker resurrected (P2-2 regression)")
	}
}

// TestAuthHealth_Refresh_NormalPath_NoAbort ensures the gen-check doesn't
// always-abort — when no Clear runs mid-refresh, the swap proceeds and
// IsDegraded reflects the fresh snapshot. Guards against a future bug
// where Clear bumps clearGen but Refresh's check is left always-mismatching.
func TestAuthHealth_Refresh_NormalPath_NoAbort(t *testing.T) {
	r := newFakeRedis()
	marker := AuthDegradedMarker{
		PoolKeyID:   "k1",
		ProviderID:  "prov",
		MarkedAtNs:  1000,
		ExpiresAtNs: 9_000_000_000_000_000_000,
	}
	bs, _ := json.Marshal(marker)
	r.hash["k1"] = string(bs)

	ah := NewAuthHealth(r, "node-1", &fakeErrorEmitter{}, AuthHealthConfig{
		FailureThreshold: 3, FailureWindowSec: 60, CoolingSec: 60,
	})

	if err := ah.RefreshSnapshot(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if !ah.IsDegraded("k1") {
		t.Error("Refresh should have installed the k1 marker; IsDegraded=false")
	}
}

func TestAuthHealth_Clear_DropsHasState(t *testing.T) {
	// After Clear, the key should fast-path even though it previously had
	// a counter / snapshot. Verifies hasState is reset in Clear.
	r := newFakeRedis()
	emit := &fakeErrorEmitter{}
	ah := NewAuthHealth(r, "node-1", emit, AuthHealthConfig{
		FailureThreshold: 3, FailureWindowSec: 60, CoolingSec: 60,
	})

	ah.RecordFailure(context.Background(), "k3", "prov", "f") // counter only, no degrade
	hdelBefore := r.hdelCalls
	ah.Clear(context.Background(), "k3")
	if r.hdelCalls != hdelBefore+1 {
		t.Errorf("Clear should HDel even for non-degraded keys; got %d (was %d)",
			r.hdelCalls, hdelBefore)
	}

	// Now RecordSuccess on k3 must fast-path.
	hdelAfterClear := r.hdelCalls
	for i := 0; i < 10; i++ {
		ah.RecordSuccess(context.Background(), "k3")
	}
	if r.hdelCalls != hdelAfterClear {
		t.Errorf("after Clear, RecordSuccess must fast-path; got %d HDel (was %d)",
			r.hdelCalls, hdelAfterClear)
	}
}
