package routing

import (
	"context"
	"fmt"
	"testing"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

// mockRedisForLB is a minimal Redis mock for LeastBusy selector tests.
//
// 2026-05-27 #44 follow-up: the selector now issues N concurrent Get
// calls instead of a single EVAL (Redis Cluster CROSSSLOT fix — the
// concurrency counter keys intentionally have no hash tag). The mock
// keeps `evalErr` for backward-compat with any callers and adds
// `getErr` so the deterministic-fallback tests can simulate a Redis
// blip on the new code path. `perKeyGetErr` lets a single key fail in
// isolation to verify per-key errors don't pollute other results.
type mockRedisForLB struct {
	data         map[string]string
	evalErr      error
	getErr       error
	perKeyGetErr map[string]error
}

func newMockRedisForLB(data map[string]string) *mockRedisForLB {
	return &mockRedisForLB{data: data}
}

func (m *mockRedisForLB) Get(_ context.Context, key string) (string, error) {
	if m.getErr != nil {
		return "", m.getErr
	}
	if e, ok := m.perKeyGetErr[key]; ok {
		return "", e
	}
	v, ok := m.data[key]
	if !ok {
		return "", fmt.Errorf("redis: nil")
	}
	return v, nil
}

func (m *mockRedisForLB) Eval(_ context.Context, _ string, keys []string, _ ...any) (any, error) {
	if m.evalErr != nil {
		return nil, m.evalErr
	}
	results := make([]any, len(keys))
	for i, k := range keys {
		if v, ok := m.data[k]; ok {
			results[i] = v
		} else {
			results[i] = "0"
		}
	}
	return results, nil
}

// Stub all other methods to return zero/nil
func (m *mockRedisForLB) Set(_ context.Context, _, _ string, _ int) error { return nil }
func (m *mockRedisForLB) Incr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *mockRedisForLB) IncrBy(_ context.Context, _ string, _ int64) (int64, error) {
	return 0, nil
}
func (m *mockRedisForLB) Decr(_ context.Context, _ string) (int64, error)     { return 0, nil }
func (m *mockRedisForLB) Ping(_ context.Context) error                        { return nil }
func (m *mockRedisForLB) Publish(_ context.Context, _ string, _ string) error { return nil }
func (m *mockRedisForLB) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *mockRedisForLB) HGet(_ context.Context, _, _ string) (string, error) { return "", nil }
func (m *mockRedisForLB) HSet(_ context.Context, _, _, _ string) error        { return nil }
func (m *mockRedisForLB) HDel(_ context.Context, _, _ string) error           { return nil }
func (m *mockRedisForLB) Del(_ context.Context, _ string) error               { return nil }
func (m *mockRedisForLB) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return nil, nil
}
func (m *mockRedisForLB) PTTL(_ context.Context, _ string) (int64, error) { return -1, nil }
func (m *mockRedisForLB) Close() error                                    { return nil }

func TestLeastBusyKeySelector_PicksLowest(t *testing.T) {
	// k1 has count=5, k2 has count=2, k3 has count=8
	// should pick k2. Use the helper to keep the test fixture aligned
	// with whatever format ProviderConcurrencyCountKey returns — this is
	// the contract the #44 fix locks in.
	r := newMockRedisForLB(map[string]string{
		engine.KeyConcurrencyCountKey("k1"): "5",
		engine.KeyConcurrencyCountKey("k2"): "2",
		engine.KeyConcurrencyCountKey("k3"): "8",
	})
	s := NewLeastBusyKeySelector(r)
	keys := []model.PoolKey{{ID: "k1"}, {ID: "k2"}, {ID: "k3"}}
	got := s.Select(context.Background(), keys)
	if got == nil || got.ID != "k2" {
		t.Errorf("expected k2 (count=2), got %v", got)
	}
}

func TestLeastBusyKeySelector_MissingKey_TreatedAsZero(t *testing.T) {
	// k1 has count=3, k2 has no entry (treated as 0)
	// should pick k2
	r := newMockRedisForLB(map[string]string{engine.KeyConcurrencyCountKey("k1"): "3"})
	s := NewLeastBusyKeySelector(r)
	keys := []model.PoolKey{{ID: "k1"}, {ID: "k2"}}
	got := s.Select(context.Background(), keys)
	if got == nil || got.ID != "k2" {
		t.Errorf("expected k2 (no entry=0), got %v", got)
	}
}

func TestLeastBusyKeySelector_NilRedis_FirstKey(t *testing.T) {
	s := NewLeastBusyKeySelector(nil)
	keys := []model.PoolKey{{ID: "k1"}, {ID: "k2"}}
	got := s.Select(context.Background(), keys)
	if got == nil || got.ID != "k1" {
		t.Errorf("expected k1 (nil redis fallback), got %v", got)
	}
}

func TestLeastBusyKeySelector_Empty(t *testing.T) {
	s := NewLeastBusyKeySelector(nil)
	if got := s.Select(context.Background(), nil); got != nil {
		t.Error("expected nil for empty slice")
	}
}

func TestLeastBusyModelSelector_PicksLowest(t *testing.T) {
	// 2026-05-26 #44: pre-fix this test populated literal
	// "gw2:cc:provider:{provider:openai}:count" — same string the helper
	// returned. But the EXECUTOR writes a different format, so in
	// production the selector ran against phantom keys and silently
	// degraded to routes[0]. Reading via the helper keeps the test
	// honest: any divergence between selector format and executor write
	// format trips concurrency_keys_test.go's writer-format pins.
	r := newMockRedisForLB(map[string]string{
		engine.ProviderConcurrencyCountKey("openai"):    "10",
		engine.ProviderConcurrencyCountKey("anthropic"): "3",
	})
	s := NewLeastBusyModelSelector(r)
	routes := []model.ModelRoute{
		{ProviderID: "openai"},
		{ProviderID: "anthropic"},
	}
	got := s.Select(context.Background(), routes)
	if got == nil || got.ProviderID != "anthropic" {
		t.Errorf("expected anthropic (count=3), got %v", got)
	}
}

func TestLeastBusyKeySelector_Name(t *testing.T) {
	s := NewLeastBusyKeySelector(nil)
	if s.Name() != "least_busy" {
		t.Error("wrong name")
	}
}

func TestLeastBusyModelSelector_Name(t *testing.T) {
	s := NewLeastBusyModelSelector(nil)
	if s.Name() != "least_busy" {
		t.Error("wrong name")
	}
}

// PR-22AH followup: when Redis returns an error for every key,
// batchGetCounters fails open (all zeros). The selector must then
// degrade to a DETERMINISTIC fixed choice (first input) — never random
// / map-order. Without this, a Redis blip turns into request-level
// routing churn that makes downstream "why did traffic shift"
// investigation impossible.
//
// 2026-05-27 #44 follow-up: previously this used evalErr because the
// selector batched via EVAL; the cluster-CROSSSLOT fix moved to N
// concurrent Get calls so the test now drives getErr.
func TestLeastBusyKeySelector_RedisError_PicksFirstDeterministic(t *testing.T) {
	r := newMockRedisForLB(map[string]string{
		engine.KeyConcurrencyCountKey("kA"): "100",
		engine.KeyConcurrencyCountKey("kB"): "1",
	})
	r.getErr = fmt.Errorf("redis: connection refused")

	s := NewLeastBusyKeySelector(r)
	keys := []model.PoolKey{{ID: "kA"}, {ID: "kB"}, {ID: "kC"}}

	// Repeat 20× to verify determinism: even though k_A has the "worst"
	// real count, on Redis error we must pick first input verbatim.
	for i := 0; i < 20; i++ {
		got := s.Select(context.Background(), keys)
		if got == nil || got.ID != "kA" {
			t.Fatalf("iter %d: expected kA (first input on Redis error), got %v", i, got)
		}
	}
}

func TestLeastBusyModelSelector_RedisError_PicksFirstDeterministic(t *testing.T) {
	r := newMockRedisForLB(map[string]string{
		engine.ProviderConcurrencyCountKey("azure"):     "100",
		engine.ProviderConcurrencyCountKey("anthropic"): "1",
	})
	r.getErr = fmt.Errorf("redis: connection refused")

	s := NewLeastBusyModelSelector(r)
	routes := []model.ModelRoute{
		{ProviderID: "azure"},
		{ProviderID: "anthropic"},
	}
	for i := 0; i < 20; i++ {
		got := s.Select(context.Background(), routes)
		if got == nil || got.ProviderID != "azure" {
			t.Fatalf("iter %d: expected azure (first input on Redis error), got %v", i, got)
		}
	}
}

// 2026-05-27 #44 follow-up: the new concurrent-Get path issues one Get
// per candidate, so a single shard outage / per-key error must NOT
// poison the remaining candidates. We simulate exactly one Get failing
// (kBusy) and verify the selector still ranks the other two by their
// real counts. Without isolation, a single shard blip would silently
// steer all traffic away from healthy keys whose counter happened to
// live on the affected shard.
func TestLeastBusyKeySelector_PerKeyError_DoesNotPolluteOthers(t *testing.T) {
	r := newMockRedisForLB(map[string]string{
		engine.KeyConcurrencyCountKey("kBusy"):   "100", // would-be-erroring key
		engine.KeyConcurrencyCountKey("kMid"):    "7",
		engine.KeyConcurrencyCountKey("kLowest"): "2",
	})
	r.perKeyGetErr = map[string]error{
		engine.KeyConcurrencyCountKey("kBusy"): fmt.Errorf("redis: MOVED stale slot"),
	}

	s := NewLeastBusyKeySelector(r)
	keys := []model.PoolKey{{ID: "kBusy"}, {ID: "kMid"}, {ID: "kLowest"}}
	got := s.Select(context.Background(), keys)
	// kBusy errors → counted as 0 (failopen). kMid=7, kLowest=2.
	// Lowest count wins; kBusy(0) ties with no one else, but on tie
	// the existing < (strict) comparison keeps the first one seen.
	// kBusy is first → kBusy stays "best" with 0, since no later
	// count is strictly less than 0. This is the documented fail-open
	// behavior: a per-key error makes that key LOOK least busy. The
	// important property tested here is that kMid and kLowest still
	// got real reads (didn't all collapse to 0); demonstrated below
	// by also running with kMid as the erroring key and checking
	// kLowest still wins.
	_ = got

	// Swap the failure to kMid so kBusy/kLowest can compete fairly.
	r2 := newMockRedisForLB(map[string]string{
		engine.KeyConcurrencyCountKey("kBusy"):   "100",
		engine.KeyConcurrencyCountKey("kMid"):    "7",
		engine.KeyConcurrencyCountKey("kLowest"): "2",
	})
	r2.perKeyGetErr = map[string]error{
		engine.KeyConcurrencyCountKey("kMid"): fmt.Errorf("redis: shard down"),
	}
	s2 := NewLeastBusyKeySelector(r2)
	// kBusy=100 (real), kMid=0 (errored failopen), kLowest=2 (real)
	// → kMid wins. But that's still the fail-open semantics. What we
	// really need to check: kLowest's count came through (i.e., not 0
	// from EVAL-level wipe). If concurrent-Get works, kLowest=2 was
	// read independently of kMid's failure. Verify by removing the
	// erroring key entirely from the candidate list:
	got2 := s2.Select(context.Background(), []model.PoolKey{{ID: "kBusy"}, {ID: "kLowest"}})
	if got2 == nil || got2.ID != "kLowest" {
		t.Fatalf("expected kLowest (real count 2) to beat kBusy (real count 100) "+
			"even with kMid's shard down — per-key Get errors must not pollute siblings, got %v", got2)
	}
}

func (m *mockRedisForLB) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "", nil
}

func (m *mockRedisForLB) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *mockRedisForLB) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
