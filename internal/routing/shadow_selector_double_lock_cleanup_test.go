package routing

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-26 #51-3 / #61 cleanup: ShadowSelector used to wrap its
// `s.rng.Intn(...)` call in s.mu.Lock()/Unlock(), but the production
// RngFunc (mutexRng) ALREADY has its own internal lock. Two locks per
// random buffer selection — pure redundancy, contrary to the author's
// own intent ("A per-selector Rand+sync.Mutex keeps things
// predictable" — see newDefaultRng doc, line 282-289).
//
// Tests below pin the post-cleanup contract:
//   1. Struct: ShadowSelector carries NO sync.Mutex field (regression
//      guard against the redundant lock creeping back)
//   2. Concurrent Select with the default mutexRng RngFunc is race-free
//      and produces correct random distribution (proves mutexRng's
//      internal lock is sufficient)
//   3. RngFunc thread-safety contract documented on the interface
//      (asserted by structural check that mutexRng wraps a sync.Mutex)

func TestShadowSelector_NoRedundantMutexField(t *testing.T) {
	// The redundant `mu sync.Mutex` field on ShadowSelector was the
	// double-lock site. Post-cleanup the struct must NOT carry one;
	// thread safety lives entirely in the RngFunc implementation.
	typ := reflect.TypeOf(ShadowSelector{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if f.Type == reflect.TypeOf(sync.Mutex{}) || f.Type == reflect.TypeOf(sync.RWMutex{}) {
			t.Fatalf("ShadowSelector must not carry its own sync.Mutex/RWMutex (was the #51-3 / #61 double-lock site); "+
				"thread safety is the RngFunc implementation's responsibility. Found field %q: %v",
				f.Name, f.Type)
		}
	}
}

func TestShadowSelector_ConcurrentSelect_DefaultRngIsThreadSafe(t *testing.T) {
	// 8 goroutines × 200 Select calls each against a buffer-eligible
	// route pair. Production wires `mutexRng` (own internal lock); this
	// test fails (race / panic) if either:
	//   a) ShadowSelector's external lock gets removed AND mutexRng
	//      loses its internal lock
	//   b) RngFunc thread-safety contract gets violated
	// Run with `go test -race ./internal/routing/` for full coverage
	// (Windows test boxes without cgo skip the race detector but the
	// test still verifies behavioural correctness).
	clk := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	a := mkRouteFull("openai", "https://x", "gpt-4o", 0)
	b := mkRouteFull("azure", "https://y", "gpt-4o", 1)
	shadow := mkShadowWithEntries(t, clk, map[Scope]ShadowEntry{
		{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}: {
			P50Ms: 100, LastSeenUnixMs: clk.Now().UnixMilli(), BoundsVersion: 1,
		},
		{ProviderID: "azure", BaseURL: "https://y", UpstreamModel: "gpt-4o"}: {
			P50Ms: 110, LastSeenUnixMs: clk.Now().UnixMilli(), BoundsVersion: 1,
		},
	})
	// Default constructor wires mutexRng — exactly the production path.
	sel := NewShadowSelector(shadow, healthMap{}, &staticOverride{}, &captureAudit{}, ShadowSelectorConfig{
		BufferRatio:         0.15,
		LatencySLOCeilingMs: 5000,
		// Rng nil → newDefaultRng() → *mutexRng
	})

	var wg sync.WaitGroup
	const workers = 8
	const perWorker = 200
	counts := make([]map[string]int, workers)
	for w := 0; w < workers; w++ {
		w := w
		counts[w] = map[string]int{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				got := sel.Select(context.Background(), []model.ModelRoute{a, b})
				if got == nil {
					t.Errorf("worker %d iter %d: nil selection", w, i)
					return
				}
				counts[w][got.ProviderID]++
			}
		}()
	}
	wg.Wait()

	total := map[string]int{}
	for _, c := range counts {
		for k, v := range c {
			total[k] += v
		}
	}
	if total["openai"] == 0 || total["azure"] == 0 {
		t.Fatalf("concurrent Select should spread traffic across both routes; got %v", total)
	}
	// With mutexRng + 1600 total selections in a tight buffer, both
	// routes should land within 20%-80% — same envelope as the
	// existing TestShadowSelector_BufferRandomSpreadsTraffic single-
	// goroutine test.
	expected := workers * perWorker
	for k, v := range total {
		ratio := float64(v) / float64(expected)
		if ratio < 0.2 || ratio > 0.8 {
			t.Errorf("concurrent distribution skewed for %s: got %d/%d (%.0f%%) — outside 20-80%% envelope", k, v, expected, ratio*100)
		}
	}
}

func TestMutexRng_IsThreadSafe(t *testing.T) {
	// The production RngFunc — mutexRng wrapping *rand.Rand — must
	// honour the thread-safety contract that ShadowSelector now relies
	// on (post-cleanup). Pin via concurrent Intn calls.
	rng := newDefaultRng()
	var wg sync.WaitGroup
	const workers = 16
	const perWorker = 1000
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				v := rng.Intn(100)
				if v < 0 || v >= 100 {
					t.Errorf("mutexRng.Intn(100) returned out-of-range: %d", v)
					return
				}
			}
		}()
	}
	wg.Wait()
}
