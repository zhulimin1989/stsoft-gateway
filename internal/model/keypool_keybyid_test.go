package model

import "testing"

func TestKeyPool_KeyByID(t *testing.T) {
	pool := &KeyPool{}
	pool.SwapKeys(map[string][]PoolKey{
		"ark": {
			{ID: "uk-1", ProviderID: "ark", Plaintext: "pt-1", Status: PoolKeyStatusEnabled},
			{ID: "uk-2", ProviderID: "ark", Plaintext: "pt-2", Status: PoolKeyStatusEnabled, IsCooling: true},
		},
		"ark:seedance-pro": {
			{ID: "uk-model", ProviderID: "ark", Plaintext: "pt-m", Status: PoolKeyStatusEnabled},
		},
		"other": {
			{ID: "uk-other", ProviderID: "other", Plaintext: "pt-o", Status: PoolKeyStatusEnabled},
		},
	})

	if k, ok := pool.KeyByID("ark", "uk-1"); !ok || k.Plaintext != "pt-1" {
		t.Fatalf("KeyByID(ark, uk-1) = %+v, %v", k, ok)
	}
	// Cooling keys still resolve — pinned poll of an existing upstream task
	// must not be blocked by routing-time cooling.
	if k, ok := pool.KeyByID("ark", "uk-2"); !ok || k.Plaintext != "pt-2" {
		t.Fatalf("KeyByID(ark, uk-2 cooling) = %+v, %v", k, ok)
	}
	// provider:model bucket keys resolve via the provider prefix.
	if k, ok := pool.KeyByID("ark", "uk-model"); !ok || k.Plaintext != "pt-m" {
		t.Fatalf("KeyByID(ark, uk-model) = %+v, %v", k, ok)
	}
	// Another provider's key must NOT resolve under ark.
	if _, ok := pool.KeyByID("ark", "uk-other"); ok {
		t.Fatal("KeyByID(ark, uk-other) resolved a foreign provider's key")
	}
	if _, ok := pool.KeyByID("ark", "uk-missing"); ok {
		t.Fatal("KeyByID(ark, uk-missing) = ok, want false")
	}
	if _, ok := pool.KeyByID("", "uk-1"); ok {
		t.Fatal("KeyByID(empty provider) = ok, want false")
	}
	var nilPool *KeyPool
	if _, ok := nilPool.KeyByID("ark", "uk-1"); ok {
		t.Fatal("nil pool KeyByID = ok, want false")
	}
}
