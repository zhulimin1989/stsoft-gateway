package model

import (
	"sync"
	"sync/atomic"
	"testing"
)

// Phase 3 headline guarantee: SwapModels/SwapRouting publish the new view
// with a single atomic Store, so a concurrent Resolve never observes the
// half-written / empty view that the old Purge→Put TTLCache exposed. With
// no miss-fallback wired, a caught empty window would surface as Resolve
// returning nil for a model that is present in every swapped-in map.
//
// Run under -race: also asserts there is no data race between readers
// (lock-free Load) and writers (copy-on-write Store under modelsMu).
func TestSwapModels_AtomicNoEmptyWindow(t *testing.T) {
	c := NewModelCatalog()
	full := map[string][]ModelRoute{
		"m1": {{ProviderID: "p", UpstreamName: "m1"}},
		"m2": {{ProviderID: "p", UpstreamName: "m2"}},
	}
	c.SwapModels(full)

	var misses int64
	stop := make(chan struct{})
	var writerWg, readersWg sync.WaitGroup

	// Writer: churn the snapshot continuously until told to stop.
	writerWg.Add(1)
	go func() {
		defer writerWg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				c.SwapModels(full)
			}
		}
	}()

	// Readers: "m1" must resolve on every single lookup — any miss means a
	// reader caught a non-atomic window.
	const readers = 4
	const iters = 20000
	for r := 0; r < readers; r++ {
		readersWg.Add(1)
		go func() {
			defer readersWg.Done()
			for i := 0; i < iters; i++ {
				if len(c.Resolve("m1")) == 0 {
					atomic.AddInt64(&misses, 1)
				}
			}
		}()
	}

	readersWg.Wait() // readers run their bounded loop while the writer churns
	close(stop)      // now stop the writer
	writerWg.Wait()

	if misses != 0 {
		t.Fatalf("atomic swap violated: Resolve(m1) missed %d times during concurrent SwapModels", misses)
	}
}

// Phase 4 headline guarantee for KeyPool: SwapKeys/SwapAllWithStrategy
// publish via a single atomic Store, so a concurrent GetKeysWithStrategy
// never observes a half-written / empty pool. Run under -race.
func TestKeyPool_AtomicSwap_NoEmptyWindow(t *testing.T) {
	p := NewKeyPool()
	full := map[string][]PoolKey{
		"openai": {{ID: "k1", ProviderID: "openai", Status: PoolKeyStatusEnabled}},
	}
	p.SwapKeys(full)

	var misses int64
	stop := make(chan struct{})
	var writerWg, readersWg sync.WaitGroup

	writerWg.Add(1)
	go func() {
		defer writerWg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				p.SwapKeys(full)
			}
		}
	}()

	const readers, iters = 4, 20000
	for r := 0; r < readers; r++ {
		readersWg.Add(1)
		go func() {
			defer readersWg.Done()
			for i := 0; i < iters; i++ {
				if keys, _ := p.GetKeysWithStrategy("openai"); len(keys) == 0 {
					atomic.AddInt64(&misses, 1)
				}
			}
		}()
	}

	readersWg.Wait()
	close(stop)
	writerWg.Wait()

	if misses != 0 {
		t.Fatalf("atomic swap violated: GetKeysWithStrategy(openai) missed %d times during concurrent SwapKeys", misses)
	}
}

// SetProviderKeys is copy-on-write: upserts one provider and preserves all
// others (the property the 136-site test migration relies on).
func TestKeyPool_SetProviderKeys_PreservesOthers(t *testing.T) {
	p := NewKeyPool()
	p.SetProviderKeys("a", []PoolKey{{ID: "ka", ProviderID: "a", Status: PoolKeyStatusEnabled}})
	p.SetProviderKeys("b", []PoolKey{{ID: "kb", ProviderID: "b", Status: PoolKeyStatusEnabled}})

	if p.ProviderCount() != 2 {
		t.Fatalf("want 2 providers after incremental SetProviderKeys, got %d", p.ProviderCount())
	}
	if len(p.GetKeys("a")) != 1 || len(p.GetKeys("b")) != 1 {
		t.Errorf("both providers must survive incremental upsert; a=%d b=%d", len(p.GetKeys("a")), len(p.GetKeys("b")))
	}
}

// InjectSingleModel is copy-on-write: it must add exactly one entry and
// preserve all existing entries, with no data race against concurrent
// readers (run under -race).
func TestInjectSingleModel_CopyOnWritePreservesOthers(t *testing.T) {
	c := NewModelCatalog()
	c.SwapModels(map[string][]ModelRoute{
		"keep1": {{ProviderID: "p"}},
		"keep2": {{ProviderID: "p"}},
	})

	c.InjectSingleModel("added", []ModelRoute{{ProviderID: "p", UpstreamName: "added"}})

	if c.ModelCount() != 3 {
		t.Fatalf("want 3 models after inject, got %d", c.ModelCount())
	}
	for _, id := range []string{"keep1", "keep2", "added"} {
		if len(c.Resolve(id)) == 0 {
			t.Errorf("model %q missing after InjectSingleModel", id)
		}
	}
}

// Review fix F1 (2026-06-02): the published snapshot must be STRUCTURALLY
// isolated from maps the caller retains — not isolated by convention. A
// caller mutating its input map after SwapAllWithStrategy, or writing into
// the map returned by ProviderKeys, must not affect the published snapshot.
func TestKeyPool_SwapAllWithStrategy_IsolatedFromCallerMutation(t *testing.T) {
	p := NewKeyPool()
	in := map[string][]PoolKey{"prov": {{ID: "k1", ProviderID: "prov"}}}
	strat := map[string]string{"prov": "priority"}
	p.SwapAllWithStrategy(in, strat)

	// Caller keeps mutating its maps AFTER publish.
	in["evil"] = []PoolKey{{ID: "evil"}}
	delete(in, "prov")
	strat["prov"] = "weight"

	keys, strategy := p.GetKeysWithStrategy("prov")
	if len(keys) != 1 || keys[0].ID != "k1" {
		t.Fatalf("snapshot polluted by caller mutation: keys=%+v", keys)
	}
	if strategy != "priority" {
		t.Fatalf("strategy polluted by caller mutation: %q", strategy)
	}
	if got, _ := p.GetKeysWithStrategy("evil"); len(got) != 0 {
		t.Fatalf("caller-added provider leaked into snapshot: %+v", got)
	}
}

func TestKeyPool_ProviderKeys_ReturnsCopyNotSnapshotMap(t *testing.T) {
	p := NewKeyPool()
	p.SwapAllWithStrategy(map[string][]PoolKey{"prov": {{ID: "k1", ProviderID: "prov"}}}, nil)

	view := p.ProviderKeys()
	view["injected"] = []PoolKey{{ID: "bad"}}
	delete(view, "prov")

	if got, _ := p.GetKeysWithStrategy("prov"); len(got) != 1 {
		t.Fatalf("snapshot lost provider after caller wrote to ProviderKeys() view: %+v", got)
	}
	if got, _ := p.GetKeysWithStrategy("injected"); len(got) != 0 {
		t.Fatalf("caller write to ProviderKeys() view leaked into snapshot: %+v", got)
	}
}
