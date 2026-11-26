package routing

import (
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
)

func TestNoopClusterShadow_GetReturnsNotFound(t *testing.T) {
	cs := NoopClusterShadow{}
	s := mkScope("openai", "https://x", "gpt-4o")
	if _, ok := cs.Get(s); ok {
		t.Fatal("noop shadow must never report a hit")
	}
}

func TestNoopClusterShadow_AllScopesEmpty(t *testing.T) {
	cs := NoopClusterShadow{}
	if got := cs.AllScopes(); len(got) != 0 {
		t.Fatalf("AllScopes empty want, got %v", got)
	}
}

func TestInMemoryClusterShadow_GetSetRoundtrip(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	cs := NewInMemoryClusterShadow(60 * time.Second).WithClock(clock)

	s := mkScope("openai", "https://x", "gpt-4o")
	cs.Replace(map[Scope]ShadowEntry{
		s: {
			P50Ms:          120,
			P95Ms:          400,
			TTFBP50Ms:      80,
			MeanMs:         150,
			FailureRate:    0.02,
			LastSeenUnixMs: clock.Now().UnixMilli(),
			BoundsVersion:  BoundsVersionV1,
		},
	})

	got, ok := cs.Get(s)
	if !ok {
		t.Fatal("Get expected to return ok after Replace")
	}
	if got.P50Ms != 120 || got.P95Ms != 400 {
		t.Fatalf("entry roundtrip mismatch: %+v", got)
	}
	if !got.Fresh {
		t.Fatal("entry with last_seen=now must report Fresh")
	}
}

func TestInMemoryClusterShadow_FreshFalseAfterTTL(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	cs := NewInMemoryClusterShadow(60 * time.Second).WithClock(clock)

	s := mkScope("openai", "https://x", "gpt-4o")
	cs.Replace(map[Scope]ShadowEntry{
		s: {LastSeenUnixMs: clock.Now().UnixMilli(), BoundsVersion: BoundsVersionV1},
	})

	clock.Advance(61 * time.Second)
	got, ok := cs.Get(s)
	if !ok {
		t.Fatal("Get must still return ok past TTL (caller decides what to do with stale)")
	}
	if got.Fresh {
		t.Fatal("entry past freshness TTL must not report Fresh")
	}
}

func TestInMemoryClusterShadow_ReplaceOverwritesPreviousScopes(t *testing.T) {
	cs := NewInMemoryClusterShadow(60 * time.Second)

	a := mkScope("openai", "https://x", "gpt-4o")
	b := mkScope("openai", "https://x", "gpt-4o-mini")

	cs.Replace(map[Scope]ShadowEntry{a: {P50Ms: 100, BoundsVersion: BoundsVersionV1}})
	cs.Replace(map[Scope]ShadowEntry{b: {P50Ms: 200, BoundsVersion: BoundsVersionV1}})

	// After the second Replace, scope a should be gone (Replace = full swap,
	// not merge) — puller pushes a complete snapshot each cycle, and merge
	// happens upstream.
	if _, ok := cs.Get(a); ok {
		t.Fatal("Replace must fully swap scope set; old scope a should be evicted")
	}
	got, ok := cs.Get(b)
	if !ok || got.P50Ms != 200 {
		t.Fatalf("scope b not present after second Replace: ok=%v entry=%+v", ok, got)
	}
}

func TestInMemoryClusterShadow_AllScopesReportsCurrentSet(t *testing.T) {
	cs := NewInMemoryClusterShadow(60 * time.Second)
	a := mkScope("openai", "https://x", "gpt-4o")
	b := mkScope("anthropic", "https://y", "claude-3")
	cs.Replace(map[Scope]ShadowEntry{
		a: {BoundsVersion: BoundsVersionV1},
		b: {BoundsVersion: BoundsVersionV1},
	})
	got := cs.AllScopes()
	if len(got) != 2 {
		t.Fatalf("AllScopes len = %d, want 2", len(got))
	}
}

func TestInMemoryClusterShadow_GetMissingReturnsNotOk(t *testing.T) {
	cs := NewInMemoryClusterShadow(60 * time.Second)
	if _, ok := cs.Get(mkScope("nope", "nope", "nope")); ok {
		t.Fatal("Get on missing scope must return ok=false")
	}
}
