package runtime

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/model"
)

func limitConfigJSON(t *testing.T, cfg *model.LimitConfig) string {
	t.Helper()
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func TestLimitStore_Get_RedisHit_ParsesAndCaches(t *testing.T) {
	r := newMockTenantRedis()
	key := LimitConfigRedisKey("tenant", "t1", "amount_usd")
	r.set(key, limitConfigJSON(t, &model.LimitConfig{
		ScopeType:         "tenant",
		ScopeID:           "t1",
		Metric:            "amount_usd",
		HardLimitMicroUSD: 1000,
		ConfigRevision:    3,
	}))
	s := NewRedisLimitStore(r, 16, 30_000)

	got, err := s.Get("tenant", "t1", "amount_usd")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got == nil || got.ScopeID != "t1" || got.HardLimitMicroUSD != 1000 {
		t.Fatalf("bad limit config: %+v", got)
	}
	if _, err := s.Get("tenant", "t1", "amount_usd"); err != nil {
		t.Fatal(err)
	}
	if r.getCalls != 1 {
		t.Fatalf("expected 1 Redis GET with LRU cache, got %d", r.getCalls)
	}
}

func TestLimitStore_Get_NotFound_ReturnsNilNoError(t *testing.T) {
	s := NewRedisLimitStore(newMockTenantRedis(), 16, 30_000)
	got, err := s.Get("tenant", "missing", "amount_usd")
	if err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
	if got != nil {
		t.Fatalf("expected nil config, got %+v", got)
	}
}

func TestLimitStore_Get_TransportError_Propagates(t *testing.T) {
	r := newMockTenantRedis()
	r.getErr = errors.New("redis down")
	s := NewRedisLimitStore(r, 16, 30_000)
	if _, err := s.Get("tenant", "t1", "amount_usd"); err == nil {
		t.Fatal("expected transport error")
	}
}

func TestLimitStore_Invalidate_ForcesRefetch(t *testing.T) {
	r := newMockTenantRedis()
	key := LimitConfigRedisKey("tenant", "t1", "amount_usd")
	r.set(key, limitConfigJSON(t, &model.LimitConfig{
		ScopeType:         "tenant",
		ScopeID:           "t1",
		Metric:            "amount_usd",
		HardLimitMicroUSD: 1000,
	}))
	s := NewRedisLimitStore(r, 16, 30_000)

	if _, err := s.Get("tenant", "t1", "amount_usd"); err != nil {
		t.Fatal(err)
	}
	s.Invalidate("tenant", "t1", "amount_usd")
	if _, err := s.Get("tenant", "t1", "amount_usd"); err != nil {
		t.Fatal(err)
	}
	if r.getCalls != 2 {
		t.Fatalf("expected 2 Redis GET calls after invalidate, got %d", r.getCalls)
	}
}

func TestLimitStore_TTLExpiry_ForcesRefetch(t *testing.T) {
	r := newMockTenantRedis()
	key := LimitConfigRedisKey("tenant", "t1", "amount_usd")
	r.set(key, limitConfigJSON(t, &model.LimitConfig{
		ScopeType:         "tenant",
		ScopeID:           "t1",
		Metric:            "amount_usd",
		HardLimitMicroUSD: 1000,
	}))
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	s := NewRedisLimitStoreWithClock(r, 16, 5, clock)

	if _, err := s.Get("tenant", "t1", "amount_usd"); err != nil {
		t.Fatal(err)
	}
	clock.Advance(10 * time.Millisecond)
	if _, err := s.Get("tenant", "t1", "amount_usd"); err != nil {
		t.Fatal(err)
	}
	if r.getCalls != 2 {
		t.Fatalf("expected 2 Redis GET after TTL expiry, got %d", r.getCalls)
	}
}
