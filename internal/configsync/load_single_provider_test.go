package configsync

import (
	"context"
	"errors"
	"testing"
)

// LoadSingleProvider HGETs gw:providers/<providerID> and returns the
// parsed ProviderInfo. Used as the Redis half of ProviderRegistry's
// miss-fallback.
func TestLoadSingleProvider_Found(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)

	info, ok, err := loader.LoadSingleProvider(context.Background(), "openai")
	if err != nil {
		t.Fatalf("LoadSingleProvider: %v", err)
	}
	if !ok {
		t.Fatal("expected found, got false")
	}
	if info.BaseURL != "https://api.openai.com" {
		t.Errorf("BaseURL: want %q, got %q", "https://api.openai.com", info.BaseURL)
	}
}

func TestLoadSingleProvider_NotInRedis_ReturnsFalse(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)

	_, ok, err := loader.LoadSingleProvider(context.Background(), "no-such-provider")
	if err != nil {
		t.Fatalf("expected (zero, false, nil) on confirmed absence, got err=%v", err)
	}
	if ok {
		t.Fatal("expected ok=false on confirmed absence")
	}
}

// Transport error: must NOT be conflated with "absent".
type provHGetErrRedis struct {
	*mockHashRedis
	err error
}

func (r *provHGetErrRedis) HGet(_ context.Context, _, _ string) (string, error) {
	return "", r.err
}

func TestLoadSingleProvider_TransportError_PropagatesErr(t *testing.T) {
	base := newMockHashRedis()
	seedAll(base)
	boom := errors.New("redis: connection refused")
	redis := &provHGetErrRedis{mockHashRedis: base, err: boom}
	loader := NewConfigLoader(redis)

	_, ok, err := loader.LoadSingleProvider(context.Background(), "openai")
	if err == nil {
		t.Fatal("expected transport error to propagate, got nil")
	}
	if !errors.Is(err, boom) {
		t.Errorf("expected wrapped %v, got %v", boom, err)
	}
	if ok {
		t.Error("ok must be false on transport error")
	}
}

// EnumerateProviderIDs returns the set of provider IDs in gw:providers,
// used by ProviderRegistry.Audit.
func TestEnumerateProviderIDs_Found(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)

	ids, err := loader.EnumerateProviderIDs(context.Background())
	if err != nil {
		t.Fatalf("EnumerateProviderIDs: %v", err)
	}
	want := map[string]struct{}{"openai": {}, "deepseek": {}}
	if len(ids) != len(want) {
		t.Fatalf("expected %d IDs, got %d (%+v)", len(want), len(ids), ids)
	}
	for k := range want {
		if _, ok := ids[k]; !ok {
			t.Errorf("missing %q", k)
		}
	}
}

// End-to-end wire: ProviderRegistry + MakeProviderRegistryFallback +
// LoadSingleProvider. Cache empty → Resolve → fallback → write back →
// repeat Resolve hits memory.
func TestMakeProviderRegistryFallback_EndToEnd(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	registry := NewProviderRegistry()
	registry.SetMissFallback(MakeProviderRegistryFallback(loader, registry))

	info, ok := registry.Resolve("openai")
	if !ok {
		t.Fatal("expected fallback to find openai")
	}
	if info.BaseURL != "https://api.openai.com" {
		t.Errorf("expected BaseURL from Redis, got %q", info.BaseURL)
	}
	// Write-back proof: second Resolve hits memory without re-calling fallback.
	registry.SetMissFallback(func(string) (ProviderInfo, bool) {
		t.Error("second Resolve must NOT call fallback (write-back failed)")
		return ProviderInfo{}, false
	})
	again, ok := registry.Resolve("openai")
	if !ok || again.BaseURL != "https://api.openai.com" {
		t.Errorf("memory hit failed: %+v ok=%v", again, ok)
	}
}
