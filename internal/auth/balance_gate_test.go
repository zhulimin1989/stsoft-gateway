package auth

import (
	"context"
	"errors"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// balanceGateRedis is a minimal stub for HGet-based access. Only the two
// methods BalanceGate touches (HGet + the noop fillers required by
// infra.RedisClient) carry real behaviour.
type balanceGateRedis struct {
	// hashes[key][field] = value. Missing field returns infra.ErrRedisNil.
	hashes map[string]map[string]string
	// hgetErr forces every HGet call to return this error (overrides hashes).
	hgetErr error
	// hgetCount counts HGet calls so cache-hit assertions are concrete.
	// P0-1 (2026-05-25): added to verify the LRU cache actually short-
	// circuits Redis traffic on repeat lookups.
	hgetCount atomic.Int64
}

func newBalanceRedis(balance, reason map[string]string) *balanceGateRedis {
	return &balanceGateRedis{
		hashes: map[string]map[string]string{
			balanceHashKey:       balance,
			balanceReasonHashKey: reason,
		},
	}
}

func (m *balanceGateRedis) HGet(_ context.Context, key, field string) (string, error) {
	m.hgetCount.Add(1)
	if m.hgetErr != nil {
		return "", m.hgetErr
	}
	if fields, ok := m.hashes[key]; ok {
		if v, ok := fields[field]; ok {
			return v, nil
		}
	}
	return "", infra.ErrRedisNil
}

// --- noop fillers (the chain only exercises HGet on this gate) ---

func (m *balanceGateRedis) Get(_ context.Context, _ string) (string, error) { return "", nil }
func (m *balanceGateRedis) Set(_ context.Context, _, _ string, _ int) error { return nil }
func (m *balanceGateRedis) Eval(_ context.Context, _ string, _ []string, _ ...any) (any, error) {
	return nil, nil
}
func (m *balanceGateRedis) Incr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (m *balanceGateRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) { return 0, nil }
func (m *balanceGateRedis) Decr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (m *balanceGateRedis) Ping(_ context.Context) error                               { return nil }
func (m *balanceGateRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *balanceGateRedis) HSet(_ context.Context, _, _, _ string) error { return nil }
func (m *balanceGateRedis) HDel(_ context.Context, _, _ string) error    { return nil }
func (m *balanceGateRedis) Del(_ context.Context, _ string) error        { return nil }
func (m *balanceGateRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return make(chan string), nil
}
func (m *balanceGateRedis) Publish(_ context.Context, _, _ string) error           { return nil }
func (m *balanceGateRedis) PTTL(_ context.Context, _ string) (int64, error)        { return -2, nil }
func (m *balanceGateRedis) Expire(_ context.Context, _ string, _ int) error        { return nil }
func (m *balanceGateRedis) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
func (m *balanceGateRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "", nil
}
func (m *balanceGateRedis) Close() error { return nil }

func newBalanceRC(keyID string) *model.RequestContext {
	rc := model.NewRequestContext(60000)
	rc.KeyID = keyID
	rc.Meta = &model.KeyMeta{KeyID: keyID, Status: model.KeyStatusActive}
	return rc
}

func TestBalanceGate_HasBalance_Admit(t *testing.T) {
	r := newBalanceRedis(map[string]string{"k1": "1"}, nil)
	g := NewBalanceGate(r)
	if err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1")); err != nil {
		t.Errorf("value=1 should admit, got %v", err)
	}
}

func TestBalanceGate_NoBalance_DenyWithReason(t *testing.T) {
	r := newBalanceRedis(
		map[string]string{"k1": "0"},
		map[string]string{"k1": "balance_depleted"},
	)
	g := NewBalanceGate(r)
	err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError, got %T (%v)", err, err)
	}
	if apiErr.Code != "balance_depleted" {
		t.Errorf("code: got %q want balance_depleted", apiErr.Code)
	}
	if apiErr.HTTPStatus != 402 {
		t.Errorf("HTTP status: got %d want 402", apiErr.HTTPStatus)
	}
	if apiErr.Metadata["key_id"] != "k1" {
		t.Errorf("metadata key_id: got %v", apiErr.Metadata["key_id"])
	}
}

func TestBalanceGate_NoBalance_NoReason_GenericCode(t *testing.T) {
	// Writer set "0" but forgot the reason field → still deny, with a
	// recognisable generic code so operators can spot the writer bug.
	r := newBalanceRedis(map[string]string{"k1": "0"}, nil)
	g := NewBalanceGate(r)
	err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError, got %T", err)
	}
	if apiErr.Code != "balance_depleted" {
		t.Errorf("missing reason should fall back to balance_depleted, got %q", apiErr.Code)
	}
}

func TestBalanceGate_GarbageValue_TreatedAsDeny(t *testing.T) {
	// Anything that isn't exactly "1" denies — defensive against rogue
	// writers that emit "true"/"yes"/"".
	r := newBalanceRedis(map[string]string{"k1": "garbage"}, nil)
	g := NewBalanceGate(r)
	if err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1")); err == nil {
		t.Fatal("non-\"1\" value should deny, not admit")
	}
}

func TestBalanceGate_AbsentField_Admits(t *testing.T) {
	// V1 transition: publisher hasn't initialised this key (or it was
	// ops-created), so absence is treated as no opinion. Documented in the
	// gate's doc comment; flipping to deny is a deliberate V2 hardening.
	r := newBalanceRedis(map[string]string{}, nil)
	g := NewBalanceGate(r)
	if err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1")); err != nil {
		t.Errorf("absent field should admit, got %v", err)
	}
}

func TestBalanceGate_AbsentField_ConfigurableFailClosed(t *testing.T) {
	r := newBalanceRedis(map[string]string{}, nil)
	g := NewBalanceGate(r)
	g.SetMissingBalanceFailClosed(true)

	err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError, got %T (%v)", err, err)
	}
	if apiErr.Code != "balance_state_missing" {
		t.Fatalf("Code=%q, want balance_state_missing", apiErr.Code)
	}
}

func TestBalanceGate_RedisError_FailClosed(t *testing.T) {
	r := &balanceGateRedis{hgetErr: errors.New("redis down")}
	g := NewBalanceGate(r)
	err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
	if !errors.Is(err, model.ErrInternal) {
		t.Errorf("Redis error should fail-closed, got %v", err)
	}
}

func TestBalanceGate_MissingKeyID_FailClosed(t *testing.T) {
	g := NewBalanceGate(newBalanceRedis(nil, nil))
	rc := model.NewRequestContext(60000) // KeyID empty: chain mis-ordered
	err := g.Check(httptest.NewRequest("POST", "/", nil), rc)
	if !errors.Is(err, model.ErrInternal) {
		t.Errorf("missing KeyID should fail-closed, got %v", err)
	}
}

// --- P0-1 (2026-05-25): LRU cache for HGet result ---
//
// Audit finding: BalanceGate runs HGet on every admission, no local cache.
// At 10k RPS that is 10k HGet/s pounding the same Redis hot key —
// completely independent of the KeyMeta LRU (different hash, different
// gate). Cache cuts the steady-state hot-path RTT by one.
//
// Invariants the tests pin:
//   1. Repeated Check within TTL → 1 HGet to Redis (admit) / 2 HGet (deny,
//      fetches reason once and caches both).
//   2. Expired entry → re-fetch.
//   3. Deny ("0" / garbage / absent) all cached so repeated denied requests
//      from the same client don't hammer Redis either.
//   4. Redis errors are NOT cached — next request retries (fail-closed
//      semantics preserved, but transient blips don't poison the cache).
//   5. ttl=0 disables caching entirely (kill-switch for ops).

func TestBalanceGate_Cache_AdmitHitsAvoidsRedis(t *testing.T) {
	r := newBalanceRedis(map[string]string{"k1": "1"}, nil)
	g := NewBalanceGateWithCache(r, 100, 30*time.Second)

	for i := 0; i < 5; i++ {
		if err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1")); err != nil {
			t.Fatalf("admit should succeed, got %v", err)
		}
	}
	if got := r.hgetCount.Load(); got != 1 {
		t.Errorf("expected 1 HGet across 5 admits (cache hits should suppress 4), got %d", got)
	}
}

func TestBalanceGate_Cache_DenyAlsoCached(t *testing.T) {
	r := newBalanceRedis(
		map[string]string{"k1": "0"},
		map[string]string{"k1": "balance_depleted"},
	)
	g := NewBalanceGateWithCache(r, 100, 30*time.Second)

	// First call: 2 HGets (balance + reason).
	// Subsequent: 0 HGets (both cached).
	for i := 0; i < 5; i++ {
		err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
		if err == nil {
			t.Fatalf("call %d should deny", i)
		}
		apiErr, ok := err.(*model.APIError)
		if !ok || apiErr.Code != "balance_depleted" {
			t.Fatalf("call %d: expected balance_depleted, got %v", i, err)
		}
	}
	if got := r.hgetCount.Load(); got != 2 {
		t.Errorf("expected 2 HGet across 5 denials (balance+reason first, then cached), got %d", got)
	}
}

func TestBalanceGate_Cache_AbsentAlsoCached(t *testing.T) {
	// V1 transition path: balance hash field absent → admit. Must still be
	// cached so an unprovisioned key doesn't generate 10k HGet/s.
	r := newBalanceRedis(map[string]string{}, nil)
	g := NewBalanceGateWithCache(r, 100, 30*time.Second)

	for i := 0; i < 5; i++ {
		if err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1")); err != nil {
			t.Fatalf("absent should admit, got %v", err)
		}
	}
	if got := r.hgetCount.Load(); got != 1 {
		t.Errorf("expected 1 HGet across 5 absent-admits, got %d", got)
	}
}

func TestBalanceGate_Cache_ExpiredEntryRefetches(t *testing.T) {
	r := newBalanceRedis(map[string]string{"k1": "1"}, nil)
	// Injectable clock so we don't sleep in tests.
	var fakeNow time.Time
	g := NewBalanceGateWithCache(r, 100, 30*time.Second)
	g.now = func() time.Time { return fakeNow }
	fakeNow = time.Unix(1000, 0)

	_ = g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
	if got := r.hgetCount.Load(); got != 1 {
		t.Fatalf("first call: expected 1 HGet, got %d", got)
	}

	// Still in TTL — second call must be cached.
	fakeNow = time.Unix(1029, 0)
	_ = g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
	if got := r.hgetCount.Load(); got != 1 {
		t.Errorf("within TTL: expected 1 HGet (cached), got %d", got)
	}

	// Now beyond TTL — must refetch.
	fakeNow = time.Unix(1031, 0)
	_ = g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
	if got := r.hgetCount.Load(); got != 2 {
		t.Errorf("past TTL: expected 2 HGet, got %d", got)
	}
}

func TestBalanceGate_Cache_RedisErrorNotCached(t *testing.T) {
	// Redis blips MUST NOT pollute the cache — otherwise a single transient
	// failure would lock that key into "ErrInternal" for the whole TTL even
	// after Redis recovers.
	r := &balanceGateRedis{hgetErr: errors.New("redis down")}
	g := NewBalanceGateWithCache(r, 100, 30*time.Second)

	for i := 0; i < 3; i++ {
		err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
		if !errors.Is(err, model.ErrInternal) {
			t.Fatalf("call %d: expected ErrInternal, got %v", i, err)
		}
	}
	if got := r.hgetCount.Load(); got != 3 {
		t.Errorf("Redis-error path must NOT cache; expected 3 HGet, got %d", got)
	}
}

func TestBalanceGate_Cache_TTLZeroDisables(t *testing.T) {
	r := newBalanceRedis(map[string]string{"k1": "1"}, nil)
	g := NewBalanceGateWithCache(r, 100, 0) // ttl=0 → no caching

	for i := 0; i < 5; i++ {
		_ = g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
	}
	if got := r.hgetCount.Load(); got != 5 {
		t.Errorf("ttl=0 disable: expected 5 HGet across 5 calls, got %d", got)
	}
}

func TestBalanceGate_Cache_DistinctKeysCachedIndependently(t *testing.T) {
	r := newBalanceRedis(map[string]string{
		"k1": "1",
		"k2": "0",
	}, map[string]string{"k2": "depleted"})
	g := NewBalanceGateWithCache(r, 100, 30*time.Second)

	if err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1")); err != nil {
		t.Fatal("k1 should admit")
	}
	if err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k2")); err == nil {
		t.Fatal("k2 should deny")
	}
	// Repeats:
	if err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1")); err != nil {
		t.Error("k1 repeat should hit cache + admit")
	}
	if err := g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k2")); err == nil {
		t.Error("k2 repeat should hit cache + deny")
	}
	// k1 = 1 HGet, k2 = 2 HGet (balance + reason). Total = 3.
	if got := r.hgetCount.Load(); got != 3 {
		t.Errorf("two distinct keys, each cached: expected 3 HGet, got %d", got)
	}
}

func TestNewBalanceGate_DefaultCacheDisabled(t *testing.T) {
	// Default constructor leaves caching OFF to preserve the original
	// "publisher writes → next request reads" contract documented in the
	// gate's doc comment. cmd/gateway opts into caching via
	// NewBalanceGateWithCache; this test pins the default semantics so a
	// future "make cache default-on" refactor surfaces as a test diff
	// next to the documented contract.
	r := newBalanceRedis(map[string]string{"k1": "1"}, nil)
	g := NewBalanceGate(r)

	for i := 0; i < 3; i++ {
		_ = g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
	}
	if got := r.hgetCount.Load(); got != 3 {
		t.Errorf("default NewBalanceGate must NOT cache; expected 3 HGet across 3 calls, got %d", got)
	}
}

func TestBalanceGate_Invalidate_ForcesRefetch(t *testing.T) {
	// Invalidate() is the hook for publisher pub/sub wiring — when
	// admin flips a key, the gateway subscriber calls Invalidate(keyID)
	// and the very next Check goes back to Redis instead of serving
	// stale "1" from cache.
	r := newBalanceRedis(map[string]string{"k1": "1"}, nil)
	g := NewBalanceGateWithCache(r, 100, 30*time.Second)

	_ = g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
	_ = g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
	if got := r.hgetCount.Load(); got != 1 {
		t.Fatalf("expected 1 HGet (second call cached), got %d", got)
	}

	g.Invalidate("k1")
	_ = g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
	if got := r.hgetCount.Load(); got != 2 {
		t.Errorf("after Invalidate: expected 2 HGet (cache evicted), got %d", got)
	}
}

func TestBalanceGate_Invalidate_NoCacheNoOp(t *testing.T) {
	// Default (uncached) gate must tolerate Invalidate calls — production
	// pub/sub wiring will broadcast invalidation regardless of whether
	// each individual gate is caching.
	r := newBalanceRedis(map[string]string{}, nil)
	g := NewBalanceGate(r)
	g.Invalidate("k1") // must not panic
}

func TestBalanceGate_InvalidateAll_ForcesEveryKeyToRefetch(t *testing.T) {
	r := newBalanceRedis(
		map[string]string{"k1": "1", "k2": "1"},
		nil,
	)
	g := NewBalanceGateWithCache(r, 100, 30*time.Second)

	_ = g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
	_ = g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k2"))
	if got := r.hgetCount.Load(); got != 2 {
		t.Fatalf("warm cache HGet count=%d, want 2", got)
	}

	g.InvalidateAll()
	_ = g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k1"))
	_ = g.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC("k2"))
	if got := r.hgetCount.Load(); got != 4 {
		t.Fatalf("after InvalidateAll HGet count=%d, want 4", got)
	}
}
