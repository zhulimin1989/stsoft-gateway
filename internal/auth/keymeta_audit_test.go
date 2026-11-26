package auth

import (
	"context"
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// hscanMockRedis adds HSCAN support to the keymeta test mock so we can
// drive Audit reconciliation tests. Single-hash semantics: walks the
// hashes[key] map's field names in chunks, returning a cursor that is
// the next start index until exhausted (then 0).
type hscanMockRedis struct {
	*mockHashRedis
}

func (r *hscanMockRedis) HScan(_ context.Context, key string, cursor uint64, _ int64) ([]string, uint64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.hashes[key]
	if h == nil {
		return nil, 0, nil
	}
	out := make([]string, 0, len(h))
	for f := range h {
		out = append(out, f)
	}
	// Tests don't need real cursor pagination — return everything in one
	// pass and signal completion.
	return out, 0, nil
}

// Audit must drop LRU entries whose hash is no longer in Redis's
// gw:keymeta hash, while leaving entries that are still in Redis alive.
// This is the core converge-on-Pub/Sub-missed-revoke behaviour.
func TestRedisKeyMetaStore_Audit_DropsLocalEntriesAbsentFromRedis(t *testing.T) {
	base := newMockHashRedis()
	// Seed Redis with two hashes: "alive1", "alive2". Note: "stale1" is
	// in LRU below but NOT in Redis.
	seedKeyMeta(base, "alive1", &model.KeyMeta{KeyID: "k1", Status: "active"})
	seedKeyMeta(base, "alive2", &model.KeyMeta{KeyID: "k2", Status: "active"})
	redis := &hscanMockRedis{mockHashRedis: base}

	store := NewRedisKeyMetaStore(redis, 100, 300000)

	// Warm LRU with three entries: two alive + one stale.
	if _, err := store.GetByHash("alive1"); err != nil {
		t.Fatalf("warm alive1: %v", err)
	}
	if _, err := store.GetByHash("alive2"); err != nil {
		t.Fatalf("warm alive2: %v", err)
	}
	// Seed Redis with stale1 temporarily so LRU caches it.
	seedKeyMeta(base, "stale1", &model.KeyMeta{KeyID: "kstale", Status: "active"})
	if _, err := store.GetByHash("stale1"); err != nil {
		t.Fatalf("warm stale1: %v", err)
	}
	// Now "stale1" is in LRU. Remove it from Redis (simulating a missed
	// Pub/Sub revoke / delete event).
	base.mu.Lock()
	delete(base.hashes["gw:keymeta"], "stale1")
	base.mu.Unlock()

	if err := store.Audit(context.Background()); err != nil {
		t.Fatalf("Audit: %v", err)
	}

	// alive1, alive2 must still be in LRU (hit without Redis call).
	// stale1 must have been invalidated; next GetByHash forces Redis path,
	// which still has "alive1"/"alive2" but no "stale1", so returns nil
	// without re-caching (negative cache notwithstanding).
	if entry, ok := store.getFromLRU("alive1"); !ok || entry == nil {
		t.Error("alive1 must survive audit")
	}
	if entry, ok := store.getFromLRU("alive2"); !ok || entry == nil {
		t.Error("alive2 must survive audit")
	}
	if _, ok := store.getFromLRU("stale1"); ok {
		t.Error("stale1 must have been dropped by audit")
	}
}

// When the underlying redis client doesn't satisfy infra.HScanner (e.g.
// older test stubs), Audit must degrade to a no-op rather than panic or
// error. The cache stays intact.
func TestRedisKeyMetaStore_Audit_NoHScanner_IsNoOp(t *testing.T) {
	redis := newMockHashRedis() // does NOT implement HScan
	seedKeyMeta(redis, "h1", &model.KeyMeta{KeyID: "k1", Status: "active"})
	store := NewRedisKeyMetaStore(redis, 100, 300000)
	if _, err := store.GetByHash("h1"); err != nil {
		t.Fatalf("warm: %v", err)
	}

	if err := store.Audit(context.Background()); err != nil {
		t.Fatalf("Audit must not error when client lacks HScanner, got %v", err)
	}
	// Entry should still be in LRU since audit was a no-op.
	if entry, ok := store.getFromLRU("h1"); !ok || entry == nil {
		t.Error("h1 must be untouched by no-op audit")
	}
}

// Audit propagates HSCAN errors without modifying the cache. Same
// rationale as ModelCatalog/ProviderRegistry — Redis transport blips
// must not converted into mass cache invalidation.
type hscanErrRedis struct {
	*mockHashRedis
	err error
}

func (r *hscanErrRedis) HScan(_ context.Context, _ string, _ uint64, _ int64) ([]string, uint64, error) {
	return nil, 0, r.err
}

func TestRedisKeyMetaStore_Audit_HScanError_NoDeletes(t *testing.T) {
	base := newMockHashRedis()
	seedKeyMeta(base, "h1", &model.KeyMeta{KeyID: "k1", Status: "active"})
	boom := errors.New("redis: connection refused")
	redis := &hscanErrRedis{mockHashRedis: base, err: boom}
	store := NewRedisKeyMetaStore(redis, 100, 300000)
	if _, err := store.GetByHash("h1"); err != nil {
		t.Fatalf("warm: %v", err)
	}

	if err := store.Audit(context.Background()); err == nil {
		t.Fatal("expected HSCAN error to propagate")
	} else if !errors.Is(err, boom) {
		t.Errorf("expected wrapped %v, got %v", boom, err)
	}
	if entry, ok := store.getFromLRU("h1"); !ok || entry == nil {
		t.Error("h1 must survive a failed audit")
	}
}
