package admindebug

// Tests for handleStateKeyMetaDiff: the memory↔Redis diff view that lets
// operators see which keymeta hashes are cached locally, which are only in
// Redis, and which are present in both. See handlers_state_keymeta_diff.go
// for the handler. Uses the adminTestRedis mock + a local KeyMetaStore stub
// so we don't depend on the real auth.RedisKeyMetaStore wiring.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"
)

// fakeKeyMetaStore implements KeyMetaStoreSnapshot for tests.
type fakeKeyMetaStore struct {
	keys []string
}

func (f *fakeKeyMetaStore) Keys() []string {
	// Return a copy so tests cannot accidentally mutate via the return value.
	out := make([]string, len(f.keys))
	copy(out, f.keys)
	return out
}

func decodeStringSlice(t *testing.T, v any, field string) []string {
	t.Helper()
	raw, ok := v.([]any)
	if !ok {
		t.Fatalf("%s: not a JSON array: %T (%v)", field, v, v)
	}
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		s, ok := x.(string)
		if !ok {
			t.Fatalf("%s: element not a string: %T (%v)", field, x, x)
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func TestHandleStateKeyMetaDiff_Empty(t *testing.T) {
	redis := newAdminTestRedis()
	m := newAdminModule(redis)
	m.deps.KeyMetaStore = &fakeKeyMetaStore{keys: nil}

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/keymeta_diff", nil)
	m.handleStateKeyMetaDiff(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200; body=%s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body parse: %v", err)
	}
	if resp["memory_count"] != float64(0) || resp["redis_count"] != float64(0) || resp["both_count"] != float64(0) {
		t.Errorf("counts: got memory=%v redis=%v both=%v; all should be 0",
			resp["memory_count"], resp["redis_count"], resp["both_count"])
	}
	for _, field := range []string{"memory_only", "redis_only", "both"} {
		got := decodeStringSlice(t, resp[field], field)
		if len(got) != 0 {
			t.Errorf("%s should be empty, got %v", field, got)
		}
	}
}

func TestHandleStateKeyMetaDiff_BothPopulated(t *testing.T) {
	redis := newAdminTestRedis()
	// hash B and C in Redis
	redis.putHash("gw:keymeta", "hashB", `{"key_id":"kB"}`)
	redis.putHash("gw:keymeta", "hashC", `{"key_id":"kC"}`)
	m := newAdminModule(redis)
	// hash A and C in memory cache (C is the "both" overlap)
	m.deps.KeyMetaStore = &fakeKeyMetaStore{keys: []string{"hashA", "hashC"}}

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/keymeta_diff", nil)
	m.handleStateKeyMetaDiff(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200; body=%s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body parse: %v", err)
	}

	memOnly := decodeStringSlice(t, resp["memory_only"], "memory_only")
	redisOnly := decodeStringSlice(t, resp["redis_only"], "redis_only")
	both := decodeStringSlice(t, resp["both"], "both")

	if len(memOnly) != 1 || memOnly[0] != "hashA" {
		t.Errorf("memory_only: got %v want [hashA]", memOnly)
	}
	if len(redisOnly) != 1 || redisOnly[0] != "hashB" {
		t.Errorf("redis_only: got %v want [hashB]", redisOnly)
	}
	if len(both) != 1 || both[0] != "hashC" {
		t.Errorf("both: got %v want [hashC]", both)
	}
	if resp["memory_count"] != float64(1) {
		t.Errorf("memory_count: got %v want 1", resp["memory_count"])
	}
	if resp["redis_count"] != float64(1) {
		t.Errorf("redis_count: got %v want 1", resp["redis_count"])
	}
	if resp["both_count"] != float64(1) {
		t.Errorf("both_count: got %v want 1", resp["both_count"])
	}
}

func TestHandleStateKeyMetaDiff_NoStore(t *testing.T) {
	// KeyMetaStore=nil — graceful: memory side is empty, every Redis key is
	// surfaced as redis_only. Operator can still see the Redis-side state
	// even when the gateway wiring hasn't exposed the in-memory snapshot
	// (e.g. legacy build, or testing the endpoint in isolation).
	redis := newAdminTestRedis()
	redis.putHash("gw:keymeta", "hashX", `{"key_id":"kX"}`)
	redis.putHash("gw:keymeta", "hashY", `{"key_id":"kY"}`)
	m := newAdminModule(redis)
	m.deps.KeyMetaStore = nil

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/keymeta_diff", nil)
	m.handleStateKeyMetaDiff(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200; body=%s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body parse: %v", err)
	}
	memOnly := decodeStringSlice(t, resp["memory_only"], "memory_only")
	redisOnly := decodeStringSlice(t, resp["redis_only"], "redis_only")
	both := decodeStringSlice(t, resp["both"], "both")
	if len(memOnly) != 0 {
		t.Errorf("memory_only should be empty when KeyMetaStore is nil, got %v", memOnly)
	}
	if len(both) != 0 {
		t.Errorf("both should be empty when KeyMetaStore is nil, got %v", both)
	}
	want := []string{"hashX", "hashY"}
	if len(redisOnly) != len(want) || redisOnly[0] != want[0] || redisOnly[1] != want[1] {
		t.Errorf("redis_only: got %v want %v", redisOnly, want)
	}
	if resp["redis_count"] != float64(2) {
		t.Errorf("redis_count: got %v want 2", resp["redis_count"])
	}
}

func TestHandleStateKeyMetaDiff_AuthRequired(t *testing.T) {
	// Mount the auth wrapper via RegisterRoutes-style invocation. The
	// simplest way is to call m.auth(m.handleStateKeyMetaDiff) directly,
	// matching the route registration pattern in module.go.
	redis := newAdminTestRedis()
	m := newAdminModule(redis)
	m.deps.AdminToken = "secret"
	m.deps.KeyMetaStore = &fakeKeyMetaStore{}

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/keymeta_diff", nil)
	// No Authorization header / no ?token= — auth wrapper must reject.
	m.auth(m.handleStateKeyMetaDiff)(w, r)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status: got %d want 401; body=%s", w.Code, w.Body.String())
	}
}
