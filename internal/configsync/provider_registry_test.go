package configsync

import (
	"context"
	"errors"
	"testing"
)

// Iteration 1 — ProviderRegistry holds the in-memory view of provider info,
// backed by a bounded TTL cache. Mirrors model.ModelCatalog's pattern:
// Resolve consults the cache; on miss, an injected callback re-fetches
// from Redis. In-memory absence alone never declares a provider missing.
func TestProviderRegistry_Resolve_HitReturnsValue(t *testing.T) {
	r := NewProviderRegistry()
	r.InjectSingleProvider("openai", ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active"})

	got, ok := r.Resolve("openai")
	if !ok {
		t.Fatal("expected hit, got miss")
	}
	if got.BaseURL != "https://api.openai.com" {
		t.Errorf("BaseURL: want %q, got %q", "https://api.openai.com", got.BaseURL)
	}
}

func TestProviderRegistry_Resolve_MissReturnsFalse(t *testing.T) {
	r := NewProviderRegistry()
	if _, ok := r.Resolve("unknown"); ok {
		t.Error("expected miss, got hit")
	}
}

// Iteration 2 — Resolve invokes the registered miss-fallback when the cache
// has no entry, and returns what the fallback produces. Foundation of the
// "memory miss → Redis fallback → real-miss verdict" rule.
func TestProviderRegistry_Resolve_InvokesFallbackOnMiss(t *testing.T) {
	r := NewProviderRegistry()
	calledFor := ""
	r.SetMissFallback(func(providerID string) (ProviderInfo, bool) {
		calledFor = providerID
		return ProviderInfo{ID: providerID, BaseURL: "https://from-fallback"}, true
	})

	got, ok := r.Resolve("openai")
	if !ok {
		t.Fatal("expected fallback hit, got miss")
	}
	if calledFor != "openai" {
		t.Errorf("fallback called with %q, expected %q", calledFor, "openai")
	}
	if got.BaseURL != "https://from-fallback" {
		t.Errorf("expected fallback's BaseURL, got %q", got.BaseURL)
	}
}

// Regression — Resolve must NOT consult fallback when the cache already
// has the provider.
func TestProviderRegistry_Resolve_DoesNotInvokeFallbackOnHit(t *testing.T) {
	r := NewProviderRegistry()
	r.InjectSingleProvider("openai", ProviderInfo{ID: "openai", BaseURL: "from-memory"})
	called := false
	r.SetMissFallback(func(id string) (ProviderInfo, bool) {
		called = true
		return ProviderInfo{BaseURL: "from-fallback"}, true
	})

	got, _ := r.Resolve("openai")
	if called {
		t.Error("fallback invoked on memory hit; it must only fire on miss")
	}
	if got.BaseURL != "from-memory" {
		t.Errorf("expected memory hit, got %q", got.BaseURL)
	}
}

// Iteration 3 — Audit drops entries Redis no longer has. Symmetric to
// ModelCatalog.Audit.
func TestProviderRegistry_Audit_DropsStaleEntries(t *testing.T) {
	r := NewProviderRegistry()
	r.InjectSingleProvider("openai", ProviderInfo{ID: "openai"})
	r.InjectSingleProvider("deepseek", ProviderInfo{ID: "deepseek"})
	r.InjectSingleProvider("stale", ProviderInfo{ID: "stale"}) // Redis no longer has this

	r.SetAuditFetcher(func(_ context.Context) (map[string]struct{}, error) {
		return map[string]struct{}{"openai": {}, "deepseek": {}}, nil
	})

	if err := r.Audit(context.Background()); err != nil {
		t.Fatalf("audit error: %v", err)
	}

	if _, ok := r.Resolve("stale"); ok {
		t.Error("expected stale entry to be dropped by audit")
	}
	if _, ok := r.Resolve("openai"); !ok {
		t.Error("openai must survive audit")
	}
}

// Phase 1 (2026-05-27 hot-path snapshot §13) — the default registry uses
// TTL=0 (never expire). Injected entries stay resident and Resolve serves
// them from memory without ever consulting the miss-fallback; invalidation
// is the auditor's job (see TestProviderRegistry_Audit_DropsStaleEntries),
// not time expiry. This is the behavior that removes the hot-path Redis
// miss-fallback spike on TTL expiry.
func TestProviderRegistry_DefaultTTLZero_EntryStaysResident(t *testing.T) {
	r := NewProviderRegistry()
	fallbackCalls := 0
	r.SetMissFallback(func(id string) (ProviderInfo, bool) {
		fallbackCalls++
		return ProviderInfo{}, false
	})
	r.InjectSingleProvider("openai", ProviderInfo{ID: "openai", BaseURL: "resident"})

	// A never-expire cache must serve every one of these from memory.
	for i := 0; i < 100; i++ {
		got, ok := r.Resolve("openai")
		if !ok || got.BaseURL != "resident" {
			t.Fatalf("iter %d: expected resident memory hit, got ok=%v val=%q", i, ok, got.BaseURL)
		}
	}
	if fallbackCalls != 0 {
		t.Errorf("never-expire cache must not hit fallback for a resident entry; got %d calls", fallbackCalls)
	}
}

// NewProviderRegistryWithTTL backs the GATEWAY_PROVIDER_CACHE_TTL gray
// switch. A negative TTL is clamped to never-expire (treated as 0) and
// still produces a working registry.
func TestProviderRegistry_WithTTL_NegativeClampedToNeverExpire(t *testing.T) {
	r := NewProviderRegistryWithTTL(-1)
	r.InjectSingleProvider("x", ProviderInfo{ID: "x", BaseURL: "ok"})
	if got, ok := r.Resolve("x"); !ok || got.BaseURL != "ok" {
		t.Fatalf("negative TTL must construct a working (never-expire) registry; got ok=%v val=%q", ok, got.BaseURL)
	}
}

// Audit must NOT drop entries when fetcher errors (transport blip should
// not poison cache).
func TestProviderRegistry_Audit_TransportError_NoDeletes(t *testing.T) {
	r := NewProviderRegistry()
	r.InjectSingleProvider("openai", ProviderInfo{ID: "openai"})

	boom := errors.New("redis: connection refused")
	r.SetAuditFetcher(func(_ context.Context) (map[string]struct{}, error) {
		return nil, boom
	})

	err := r.Audit(context.Background())
	if !errors.Is(err, boom) {
		t.Errorf("expected wrapped %v, got %v", boom, err)
	}
	if _, ok := r.Resolve("openai"); !ok {
		t.Error("entries must survive a failed audit")
	}
}
