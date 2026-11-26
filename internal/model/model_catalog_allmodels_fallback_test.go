package model

import (
	"testing"
)

// 2026-05-27 #70 reproducer, updated for Phase 3 (atomic snapshot).
//
// Original bug: ModelCatalog backed `models` with a TTLCache (1h TTL);
// any model untouched for 1h expired from the cache, so AllModels() (a
// bare Snapshot) went empty and /v1/models returned []. Phase 3 replaced
// the TTLCache with an immutable atomic snapshot that NEVER expires, so
// the TTL-expiry failure mode no longer exists.
//
// What survives: AllModels()'s "empty snapshot → consult fallback →
// repopulate" path, now exercised only when the snapshot is GENUINELY
// empty (startup before the first load, or Redis confirmed empty) rather
// than as a TTL-expiry artifact. These tests pin that contract using the
// public constructor — no direct access to the storage primitive.

func TestAllModels_EmptySnapshot_FallsBackThenRepopulates(t *testing.T) {
	c := NewModelCatalog() // empty snapshot, no fallback wired yet

	// Empty + no fallback → empty (non-nil), no panic.
	if got := c.AllModels(); len(got) != 0 {
		t.Fatalf("empty catalog without fallback must be empty, got %d", len(got))
	}

	// Wire the fallback (production wires this at startup from
	// configsync.MakeAllModelsFallback → LoadAll + BuildModelCatalog).
	c.SetAllModelsFallback(func() map[string][]ModelRoute {
		return map[string][]ModelRoute{
			"gpt-4o":            {{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "https://up"}},
			"claude-3-5-sonnet": {{ProviderID: "anthropic", UpstreamName: "claude-3-5-sonnet", BaseURL: "https://anthropic"}},
		}
	})

	// Empty snapshot + fallback wired → fallback fires, returns full set.
	got := c.AllModels()
	if len(got) != 2 {
		t.Fatalf("empty snapshot with fallback must return full set; got %d entries", len(got))
	}
	if _, ok := got["gpt-4o"]; !ok {
		t.Errorf("missing gpt-4o in fallback result; got %+v", got)
	}
	if _, ok := got["claude-3-5-sonnet"]; !ok {
		t.Errorf("missing claude-3-5-sonnet; got %+v", got)
	}

	// The fallback path repopulated the snapshot, so the next AllModels
	// hits memory without invoking the fallback again. Pin it by swapping
	// in a fallback that would fail the test if called.
	c.SetAllModelsFallback(func() map[string][]ModelRoute {
		t.Fatalf("fallback must NOT be invoked when the snapshot has entries from prior repopulation")
		return nil
	})
	if got := c.AllModels(); len(got) != 2 {
		t.Errorf("snapshot should still hold repopulated entries; got %d", len(got))
	}
}

// Returned map must be an independent copy — caller mutation must not
// corrupt the published immutable snapshot.
func TestAllModels_ReturnedMapIsCopy(t *testing.T) {
	c := NewModelCatalog()
	c.SwapModels(map[string][]ModelRoute{"gpt-4o": {{ProviderID: "openai"}}})

	got := c.AllModels()
	delete(got, "gpt-4o") // mutate the returned map

	if c.ModelCount() != 1 {
		t.Fatalf("mutating AllModels() result must not affect the catalog; count=%d", c.ModelCount())
	}
	if again := c.AllModels(); len(again) != 1 {
		t.Errorf("catalog snapshot corrupted by caller mutation; got %d", len(again))
	}
}

func TestAllModels_NoFallback_EmptyStaysEmpty(t *testing.T) {
	// Guard: when no fallback is wired (legacy / test fixtures), an empty
	// snapshot must degrade gracefully — return a non-nil empty map.
	c := NewModelCatalog()
	got := c.AllModels()
	if got == nil {
		t.Error("AllModels must never return nil (callers iterate); got nil")
	}
	if len(got) != 0 {
		t.Errorf("no fallback wired + empty snapshot → expected empty map, got %d", len(got))
	}
}

func TestAllModels_FallbackReturnsEmpty_DoesNotLoopOrPoison(t *testing.T) {
	// If the fallback itself returns nothing (e.g. Redis really has no
	// models), AllModels must return empty without re-invoking the
	// fallback recursively or caching the empty result in a way that
	// blocks future fallback attempts.
	c := NewModelCatalog()
	calls := 0
	c.SetAllModelsFallback(func() map[string][]ModelRoute {
		calls++
		return nil
	})
	got := c.AllModels()
	if got == nil {
		t.Error("AllModels must never return nil")
	}
	if len(got) != 0 {
		t.Errorf("empty fallback → empty result; got %d", len(got))
	}
	if calls != 1 {
		t.Errorf("fallback should be called exactly once per AllModels (no recursion); got %d calls", calls)
	}
}
