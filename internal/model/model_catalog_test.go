package model

import "testing"

func TestNewModelCatalog_Empty(t *testing.T) {
	c := NewModelCatalog()
	if c.ModelCount() != 0 {
		t.Error("expected empty catalog")
	}
}

func TestModelCatalog_Resolve_Found(t *testing.T) {
	c := NewModelCatalog()
	c.InjectSingleModel("gpt-4o", []ModelRoute{{ProviderID: "openai", UpstreamName: "gpt-4o-2024"}})
	routes := c.Resolve("gpt-4o")
	if len(routes) != 1 || routes[0].UpstreamName != "gpt-4o-2024" {
		t.Error("resolve failed")
	}
}

func TestModelCatalog_Resolve_NotFound(t *testing.T) {
	c := NewModelCatalog()
	if c.Resolve("nonexist") != nil {
		t.Error("expected nil")
	}
}

// Iteration 1 — Resolve must invoke the registered miss-fallback when the
// in-memory map has no entry, and return what the fallback returns. This is
// the foundation of the "memory miss → Redis fallback → real-miss verdict"
// rule from the architectural directive: we do not declare a model missing
// based on in-memory state alone.
func TestModelCatalog_Resolve_InvokesFallbackOnMiss(t *testing.T) {
	c := NewModelCatalog()
	calledFor := ""
	c.SetMissFallback(func(modelID string) []ModelRoute {
		calledFor = modelID
		return []ModelRoute{{ProviderID: "openai", UpstreamName: "fallback-result"}}
	})

	routes := c.Resolve("gpt-4o")

	if calledFor != "gpt-4o" {
		t.Errorf("expected fallback called with %q, got %q", "gpt-4o", calledFor)
	}
	if len(routes) != 1 || routes[0].UpstreamName != "fallback-result" {
		t.Errorf("expected fallback's result, got %+v", routes)
	}
}

// Regression net (not a new TDD iteration) — Resolve must NOT consult the
// fallback when the in-memory map already has the model. Locks the
// "fallback is the cache-miss path, not a wrap-around interceptor" invariant.
func TestModelCatalog_Resolve_DoesNotInvokeFallbackOnHit(t *testing.T) {
	c := NewModelCatalog()
	c.InjectSingleModel("gpt-4o", []ModelRoute{{ProviderID: "openai", UpstreamName: "memory-result"}})
	fallbackCalled := false
	c.SetMissFallback(func(modelID string) []ModelRoute {
		fallbackCalled = true
		return []ModelRoute{{ProviderID: "X", UpstreamName: "should-not-appear"}}
	})

	routes := c.Resolve("gpt-4o")

	if fallbackCalled {
		t.Error("fallback invoked on memory hit; it must only fire on miss")
	}
	if len(routes) != 1 || routes[0].UpstreamName != "memory-result" {
		t.Errorf("expected memory result, got %+v", routes)
	}
}

// Iteration 3a — InjectSingleModel writes a single model's routes into the
// in-memory map so a fallback path can avoid re-fetching the same model on
// every subsequent Resolve. The contract is "insert, don't replace whole map"
// — other models must be untouched. This is the write-back half of the
// memory-miss-→-Redis-fallback pattern.
func TestModelCatalog_InjectSingleModel_AddsRouteAndPreservesOthers(t *testing.T) {
	c := NewModelCatalog()
	c.InjectSingleModel("existing", []ModelRoute{{ProviderID: "openai", UpstreamName: "kept"}})

	c.InjectSingleModel("new-model", []ModelRoute{{ProviderID: "anthropic", UpstreamName: "fresh"}})

	if got := c.Resolve("new-model"); len(got) != 1 || got[0].UpstreamName != "fresh" {
		t.Errorf("expected injected model resolvable, got %+v", got)
	}
	if got := c.Resolve("existing"); len(got) != 1 || got[0].UpstreamName != "kept" {
		t.Errorf("pre-existing entry must survive injection, got %+v", got)
	}
}

func TestNewKeyPool_Empty(t *testing.T) {
	p := NewKeyPool()
	if p.ProviderKeys() == nil {
		t.Error("expected non-nil provider keys map")
	}
}

func TestKeyPool_GetKeys_Filtering(t *testing.T) {
	p := NewKeyPool()
	p.SetProviderKeys("openai", []PoolKey{
		{ID: "k1", Status: "enabled", IsCooling: false},
		{ID: "k2", Status: "enabled", IsCooling: true},
		{ID: "k3", Status: "disabled", IsCooling: false},
	})
	avail := p.GetKeys("openai")
	if len(avail) != 1 || avail[0].ID != "k1" {
		t.Errorf("expected only k1, got %v", avail)
	}
}

func TestKeyPool_GetKeys_EmptyProvider(t *testing.T) {
	p := NewKeyPool()
	avail := p.GetKeys("nonexist")
	if len(avail) != 0 {
		t.Error("expected empty for unknown provider")
	}
}
