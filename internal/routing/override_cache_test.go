package routing

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/model"
)

// fakeOverrideLoader is a stand-in for the Redis client used by
// OverrideCache.Reload. Each entry in `state` is the JSON-encoded
// OverrideEntry keyed by Redis HASH field.
type fakeOverrideLoader struct {
	state map[string]string
	err   error
}

func (f *fakeOverrideLoader) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := make(map[string]string, len(f.state))
	for k, v := range f.state {
		out[k] = v
	}
	return out, nil
}

func mkPin(targetScope string, effectiveFrom int64, effectiveUntil *int64) string {
	entry := OverrideEntry{
		Action:         "pin",
		Param:          map[string]any{"target_scope": targetScope},
		EffectiveFrom:  effectiveFrom,
		EffectiveUntil: effectiveUntil,
	}
	b, _ := json.Marshal(entry)
	return string(b)
}

func mkDisable(effectiveFrom int64, effectiveUntil *int64) string {
	entry := OverrideEntry{
		Action:         "disable",
		EffectiveFrom:  effectiveFrom,
		EffectiveUntil: effectiveUntil,
	}
	b, _ := json.Marshal(entry)
	return string(b)
}

func mkRouteO(provider, baseURL, upstream string, priority int) model.ModelRoute {
	return model.ModelRoute{
		ProviderID:   provider,
		BaseURL:      baseURL,
		UpstreamName: upstream,
		Priority:     priority,
	}
}

// TestOverrideCache_ReloadBootstrapsFromRedis verifies first reload pulls
// all entries from Redis HGETALL and makes them visible to subsequent
// match calls.
func TestOverrideCache_ReloadBootstrapsFromRedis(t *testing.T) {
	loader := &fakeOverrideLoader{
		state: map[string]string{
			"openai|https://api.openai.com|gpt-4o": mkDisable(0, nil),
		},
	}
	clock := gwclock.NewFake(time.Unix(1_000_000, 0))
	cache := NewOverrideCache(loader, clock)
	if err := cache.Reload(context.Background()); err != nil {
		t.Fatalf("Reload: %v", err)
	}

	candidates := []model.ModelRoute{
		mkRouteO("openai", "https://api.openai.com", "gpt-4o", 0),
		mkRouteO("azure", "https://x.openai.azure.com", "gpt-4o", 1),
	}

	filtered := cache.MatchSoftOverrideFilter("gpt-4o", candidates)
	if len(filtered) != 1 {
		t.Fatalf("expected 1 candidate after disable filter, got %d", len(filtered))
	}
	if filtered[0].ProviderID != "azure" {
		t.Fatalf("expected azure to survive, got %q", filtered[0].ProviderID)
	}
}

// TestOverrideCache_PinRedirectsToTargetScope verifies a pin entry on a
// candidate scope returns the target route via MatchHardOverride.
func TestOverrideCache_PinRedirectsToTargetScope(t *testing.T) {
	loader := &fakeOverrideLoader{
		state: map[string]string{
			"openai|https://api.openai.com|gpt-4o": mkPin(
				"anthropic|https://api.anthropic.com|claude-3-5-sonnet",
				0, nil,
			),
		},
	}
	clock := gwclock.NewFake(time.Unix(1_000_000, 0))
	cache := NewOverrideCache(loader, clock)
	_ = cache.Reload(context.Background())

	candidates := []model.ModelRoute{
		mkRouteO("openai", "https://api.openai.com", "gpt-4o", 0),
		mkRouteO("anthropic", "https://api.anthropic.com", "claude-3-5-sonnet", 1),
	}
	chosen, ok := cache.MatchHardOverride("gpt-4o", candidates)
	if !ok {
		t.Fatal("expected hard override to fire")
	}
	if chosen.ProviderID != "anthropic" {
		t.Fatalf("expected anthropic, got %q", chosen.ProviderID)
	}
}

// TestOverrideCache_PinTargetMissingFromCandidatesReturnsFalse confirms a
// pin to a target that is NOT among current candidates is not promoted
// (otherwise we'd manufacture a route the planner never chose).
func TestOverrideCache_PinTargetMissingFromCandidatesReturnsFalse(t *testing.T) {
	loader := &fakeOverrideLoader{
		state: map[string]string{
			"openai|https://api.openai.com|gpt-4o": mkPin(
				"private|https://internal.example|gpt-4o", 0, nil,
			),
		},
	}
	clock := gwclock.NewFake(time.Unix(1_000_000, 0))
	cache := NewOverrideCache(loader, clock)
	_ = cache.Reload(context.Background())

	candidates := []model.ModelRoute{
		mkRouteO("openai", "https://api.openai.com", "gpt-4o", 0),
		mkRouteO("azure", "https://x.openai.azure.com", "gpt-4o", 1),
	}
	if _, ok := cache.MatchHardOverride("gpt-4o", candidates); ok {
		t.Fatal("expected no hard override when target absent from candidates")
	}
}

// TestOverrideCache_FutureEntryNotMatched: effective_from > now means the
// override hasn't kicked in yet.
func TestOverrideCache_FutureEntryNotMatched(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_000_000, 0))
	loader := &fakeOverrideLoader{
		state: map[string]string{
			"openai|https://api.openai.com|gpt-4o": mkDisable(2_000_000, nil),
		},
	}
	cache := NewOverrideCache(loader, clock)
	_ = cache.Reload(context.Background())

	candidates := []model.ModelRoute{
		mkRouteO("openai", "https://api.openai.com", "gpt-4o", 0),
	}
	if got := cache.MatchSoftOverrideFilter("gpt-4o", candidates); len(got) != 1 {
		t.Fatalf("expected entry to be inactive (future); got %d candidates filtered to %d", len(candidates), len(got))
	}
}

// TestOverrideCache_ExpiredEntryNotMatched: effective_until <= now means
// the override has expired.
func TestOverrideCache_ExpiredEntryNotMatched(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_000_000, 0))
	until := int64(999_000)
	loader := &fakeOverrideLoader{
		state: map[string]string{
			"openai|https://api.openai.com|gpt-4o": mkDisable(0, &until),
		},
	}
	cache := NewOverrideCache(loader, clock)
	_ = cache.Reload(context.Background())

	candidates := []model.ModelRoute{
		mkRouteO("openai", "https://api.openai.com", "gpt-4o", 0),
	}
	if got := cache.MatchSoftOverrideFilter("gpt-4o", candidates); len(got) != 1 {
		t.Fatalf("expected expired entry to be inactive; got filtered to %d", len(got))
	}
}

// TestOverrideCache_UnknownActionSkipped: unknown actions (e.g. future
// "weight_boost" before gateway supports it) must NOT cause panics and
// must NOT participate in matching.
func TestOverrideCache_UnknownActionSkipped(t *testing.T) {
	entry := OverrideEntry{Action: "weight_boost", EffectiveFrom: 0}
	raw, _ := json.Marshal(entry)
	loader := &fakeOverrideLoader{
		state: map[string]string{
			"openai|https://api.openai.com|gpt-4o": string(raw),
		},
	}
	cache := NewOverrideCache(loader, gwclock.NewFake(time.Unix(1_000_000, 0)))
	if err := cache.Reload(context.Background()); err != nil {
		t.Fatalf("Reload should not fail on unknown action: %v", err)
	}

	candidates := []model.ModelRoute{
		mkRouteO("openai", "https://api.openai.com", "gpt-4o", 0),
	}
	if got := cache.MatchSoftOverrideFilter("gpt-4o", candidates); len(got) != 1 {
		t.Fatalf("expected unknown action to be ignored; got %d", len(got))
	}
	if _, ok := cache.MatchHardOverride("gpt-4o", candidates); ok {
		t.Fatal("unknown action must not fire hard override")
	}
}

// TestOverrideCache_ReloadReplacesAtomically: second reload with different
// state replaces the first cleanly — previously matched entries no longer
// match after they're removed from Redis.
func TestOverrideCache_ReloadReplacesAtomically(t *testing.T) {
	loader := &fakeOverrideLoader{
		state: map[string]string{
			"openai|https://api.openai.com|gpt-4o": mkDisable(0, nil),
		},
	}
	cache := NewOverrideCache(loader, gwclock.NewFake(time.Unix(1_000_000, 0)))
	_ = cache.Reload(context.Background())

	// Operator removes the override.
	loader.state = map[string]string{}
	_ = cache.Reload(context.Background())

	candidates := []model.ModelRoute{
		mkRouteO("openai", "https://api.openai.com", "gpt-4o", 0),
	}
	if got := cache.MatchSoftOverrideFilter("gpt-4o", candidates); len(got) != 1 {
		t.Fatalf("expected reload to clear override; got filtered to %d", len(got))
	}
}

// TestOverrideCache_EmptyCacheNoMatch: zero-value cache behaves as if no
// overrides exist (selectors won't crash when wired before first reload).
func TestOverrideCache_EmptyCacheNoMatch(t *testing.T) {
	cache := NewOverrideCache(&fakeOverrideLoader{}, gwclock.NewFake(time.Unix(1_000_000, 0)))
	candidates := []model.ModelRoute{
		mkRouteO("openai", "https://api.openai.com", "gpt-4o", 0),
	}
	if got := cache.MatchSoftOverrideFilter("gpt-4o", candidates); len(got) != 1 {
		t.Fatalf("empty cache should not filter; got %d", len(got))
	}
	if _, ok := cache.MatchHardOverride("gpt-4o", candidates); ok {
		t.Fatal("empty cache should not match hard override")
	}
}

// TestOverrideCache_ClockAdvanceExpiresEntry: an entry that's active at
// t=0 becomes inactive at t=after-effective_until. Verifies the time
// boundary uses the injected clock (not wall time).
func TestOverrideCache_ClockAdvanceExpiresEntry(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_000_000, 0))
	until := int64(1_000_100)
	loader := &fakeOverrideLoader{
		state: map[string]string{
			"openai|https://api.openai.com|gpt-4o": mkDisable(0, &until),
		},
	}
	cache := NewOverrideCache(loader, clock)
	_ = cache.Reload(context.Background())

	candidates := []model.ModelRoute{
		mkRouteO("openai", "https://api.openai.com", "gpt-4o", 0),
	}
	if got := cache.MatchSoftOverrideFilter("gpt-4o", candidates); len(got) != 0 {
		t.Fatalf("expected entry active at t=1_000_000 to filter out candidate; got %d", len(got))
	}

	clock.Advance(101 * time.Second) // now > until
	if got := cache.MatchSoftOverrideFilter("gpt-4o", candidates); len(got) != 1 {
		t.Fatalf("expected entry to be expired after clock advance; got filtered to %d", len(got))
	}
}

func (f *fakeOverrideLoader) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
