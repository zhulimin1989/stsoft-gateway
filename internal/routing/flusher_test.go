package routing

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
)

// flusherRedis is the minimal Redis mock the flusher needs: HSet + Expire.
// Other RedisClient methods panic if called — keeps the test contract tight.
type flusherRedis struct {
	mu      sync.Mutex
	hsets   []hsetCall
	expires []expireCall
	hsetErr error
}

type hsetCall struct {
	key, field, value string
}
type expireCall struct {
	key     string
	seconds int
}

func (m *flusherRedis) HSet(_ context.Context, key, field, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hsetErr != nil {
		return m.hsetErr
	}
	m.hsets = append(m.hsets, hsetCall{key, field, value})
	return nil
}
func (m *flusherRedis) Expire(_ context.Context, key string, seconds int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expires = append(m.expires, expireCall{key, seconds})
	return nil
}

// Unused methods — only the two above should be touched by Flusher.
func (m *flusherRedis) Eval(context.Context, string, []string, ...any) (any, error) {
	panic("Eval not expected")
}
func (m *flusherRedis) Get(context.Context, string) (string, error)          { panic("Get unused") }
func (m *flusherRedis) Set(context.Context, string, string, int) error       { panic("Set unused") }
func (m *flusherRedis) Incr(context.Context, string) (int64, error)          { panic("Incr unused") }
func (m *flusherRedis) IncrBy(context.Context, string, int64) (int64, error) { panic("IncrBy unused") }
func (m *flusherRedis) Decr(context.Context, string) (int64, error)          { panic("Decr unused") }
func (m *flusherRedis) Ping(context.Context) error                           { return nil }
func (m *flusherRedis) HGetAll(context.Context, string) (map[string]string, error) {
	panic("HGetAll unused")
}
func (m *flusherRedis) HGet(context.Context, string, string) (string, error) { panic("HGet unused") }
func (m *flusherRedis) HDel(context.Context, string, string) error           { panic("HDel unused") }
func (m *flusherRedis) Del(context.Context, string) error                    { panic("Del unused") }
func (m *flusherRedis) Subscribe(context.Context, string) (<-chan string, error) {
	panic("Subscribe unused")
}
func (m *flusherRedis) PTTL(context.Context, string) (int64, error)   { panic("PTTL unused") }
func (m *flusherRedis) Publish(context.Context, string, string) error { panic("Publish unused") }
func (m *flusherRedis) XAdd(context.Context, string, int64, map[string]string) (string, error) {
	panic("XAdd unused")
}
func (m *flusherRedis) Close() error { return nil }

func mkFlusher(store LatencyLocalStore, redis infra.RedisClient, aliasOf func(Scope) (string, bool)) *LatencyFlusher {
	return NewLatencyFlusher(store, redis, "cn-hz-a", "pod-A", aliasOf, 600*time.Second)
}

func TestFlusher_NoOpWhenStoreClean(t *testing.T) {
	r := &flusherRedis{}
	store := NewLatencyLocalStore()
	f := mkFlusher(store, r, func(s Scope) (string, bool) { return "gpt-4o", true })

	if err := f.Flush(context.Background()); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(r.hsets) != 0 {
		t.Fatalf("clean store should not produce HSet, got %d", len(r.hsets))
	}
	if len(r.expires) != 0 {
		t.Fatalf("clean store should not produce Expire, got %d", len(r.expires))
	}
}

func TestFlusher_WritesOneFieldPerScopeIntoAliasKey(t *testing.T) {
	r := &flusherRedis{}
	store := NewLatencyLocalStore()
	openai := Scope{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}
	anthropic := Scope{ProviderID: "anthropic", BaseURL: "https://y", UpstreamModel: "claude-3"}

	store.Record(openai, Sample{Class: SampleOK, LatencyMs: 150, TTFBMs: 80})
	store.Record(anthropic, Sample{Class: SampleOK, LatencyMs: 300, TTFBMs: 100})

	aliasOf := func(s Scope) (string, bool) {
		// Two routes share the same alias gpt-4o (a typical mapping).
		return "gpt-4o", true
	}
	f := mkFlusher(store, r, aliasOf)
	if err := f.Flush(context.Background()); err != nil {
		t.Fatalf("Flush err: %v", err)
	}
	if len(r.hsets) != 2 {
		t.Fatalf("HSet count = %d, want 2 (one per scope)", len(r.hsets))
	}
	// Both scopes flushed into the same per-alias key.
	wantKey := "gw:latency:cn-hz-a:gpt-4o"
	gotFields := map[string]bool{}
	for _, c := range r.hsets {
		if c.key != wantKey {
			t.Fatalf("hset key = %q, want %q", c.key, wantKey)
		}
		gotFields[c.field] = true
	}
	// Field format: pod_id|provider_id|base_url|upstream_model
	if !gotFields["pod-A|openai|https://x|gpt-4o"] {
		t.Fatalf("missing openai field; got %v", gotFields)
	}
	if !gotFields["pod-A|anthropic|https://y|claude-3"] {
		t.Fatalf("missing anthropic field; got %v", gotFields)
	}
	// Value must be valid LatencySummary JSON.
	var sum LatencySummary
	if err := json.Unmarshal([]byte(r.hsets[0].value), &sum); err != nil {
		t.Fatalf("HSet value not LatencySummary JSON: %v", err)
	}
	if sum.Region != "cn-hz-a" {
		t.Fatalf("flushed summary region = %q, want injected region", sum.Region)
	}
}

func TestFlusher_ExpireSetPerAliasKey(t *testing.T) {
	r := &flusherRedis{}
	store := NewLatencyLocalStore()
	store.Record(Scope{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"},
		Sample{Class: SampleOK, LatencyMs: 100, TTFBMs: 50})
	store.Record(Scope{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "claude-3-sonnet"},
		Sample{Class: SampleOK, LatencyMs: 200, TTFBMs: 100})

	// Two routes map to different aliases.
	aliasOf := func(s Scope) (string, bool) {
		switch s.UpstreamModel {
		case "gpt-4o":
			return "gpt-4o", true
		case "claude-3-sonnet":
			return "claude-3", true
		}
		return "", false
	}
	f := mkFlusher(store, r, aliasOf)
	if err := f.Flush(context.Background()); err != nil {
		t.Fatalf("Flush err: %v", err)
	}
	gotExpiredKeys := map[string]int{}
	for _, e := range r.expires {
		gotExpiredKeys[e.key] = e.seconds
	}
	if v, ok := gotExpiredKeys["gw:latency:cn-hz-a:gpt-4o"]; !ok || v != 600 {
		t.Fatalf("expected EXPIRE on gpt-4o key with 600s, got %v", gotExpiredKeys)
	}
	if v, ok := gotExpiredKeys["gw:latency:cn-hz-a:claude-3"]; !ok || v != 600 {
		t.Fatalf("expected EXPIRE on claude-3 key with 600s, got %v", gotExpiredKeys)
	}
}

func TestFlusher_ResetDirtyAfterSuccess(t *testing.T) {
	r := &flusherRedis{}
	store := NewLatencyLocalStore()
	s := Scope{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}
	store.Record(s, Sample{Class: SampleOK, LatencyMs: 100, TTFBMs: 50})

	f := mkFlusher(store, r, func(Scope) (string, bool) { return "gpt-4o", true })
	if err := f.Flush(context.Background()); err != nil {
		t.Fatalf("Flush err: %v", err)
	}
	if dirty := store.SnapshotDirty(); len(dirty) != 0 {
		t.Fatalf("store should be clean after successful flush, got %d dirty", len(dirty))
	}
}

func TestFlusher_DoesNotResetWhenRedisFails(t *testing.T) {
	r := &flusherRedis{hsetErr: errors.New("simulated redis down")}
	store := NewLatencyLocalStore()
	s := Scope{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}
	store.Record(s, Sample{Class: SampleOK, LatencyMs: 100, TTFBMs: 50})

	f := mkFlusher(store, r, func(Scope) (string, bool) { return "gpt-4o", true })
	if err := f.Flush(context.Background()); err == nil {
		t.Fatal("Flush should bubble redis error")
	}
	// Critical: data must remain dirty so the next flush can retry.
	if dirty := store.SnapshotDirty(); len(dirty) != 1 {
		t.Fatalf("redis failure must NOT reset dirty state; got %d dirty (expected 1)", len(dirty))
	}
}

func TestFlusher_SkipsScopeWithoutAlias(t *testing.T) {
	r := &flusherRedis{}
	store := NewLatencyLocalStore()
	known := Scope{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}
	unknown := Scope{ProviderID: "mystery", BaseURL: "https://?", UpstreamModel: "??"}
	store.Record(known, Sample{Class: SampleOK, LatencyMs: 100, TTFBMs: 50})
	store.Record(unknown, Sample{Class: SampleOK, LatencyMs: 100, TTFBMs: 50})

	aliasOf := func(s Scope) (string, bool) {
		if s.ProviderID == "openai" {
			return "gpt-4o", true
		}
		return "", false
	}
	f := mkFlusher(store, r, aliasOf)
	if err := f.Flush(context.Background()); err != nil {
		t.Fatalf("Flush err: %v", err)
	}
	if len(r.hsets) != 1 {
		t.Fatalf("HSet count = %d, want 1 (only the scope with known alias)", len(r.hsets))
	}
}

func (m *flusherRedis) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
