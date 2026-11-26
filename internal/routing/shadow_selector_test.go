package routing

import (
	"context"
	"sort"
	"sync"
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/model"
)

// healthMap is a static-fact mock for the RouteHealthChecker contract — tests
// pre-load it with a small set of unhealthy route identities and the selector
// drops them before reading the shadow.
type healthMap map[string]bool

func (h healthMap) IsRouteHealthy(r model.ModelRoute) bool {
	key := r.ProviderID + "|" + r.BaseURL + "|" + r.UpstreamName
	healthy, present := h[key]
	if !present {
		return true
	}
	return healthy
}

// staticOverride is a minimal OverrideLookup test fixture. It returns
// whatever was preloaded for a given (provider, upstream_model) tuple.
type staticOverride struct {
	hard map[string]model.ModelRoute // alias→pinned route
	soft map[string]bool             // alias→true if this alias should be filtered out (soft disable)
}

func (s *staticOverride) MatchHardOverride(_ string, candidates []model.ModelRoute) (model.ModelRoute, bool) {
	for _, c := range candidates {
		if pinned, ok := s.hard[c.ProviderID+"|"+c.UpstreamName]; ok {
			return pinned, true
		}
	}
	return model.ModelRoute{}, false
}
func (s *staticOverride) MatchSoftOverrideFilter(_ string, candidates []model.ModelRoute) []model.ModelRoute {
	out := make([]model.ModelRoute, 0, len(candidates))
	for _, c := range candidates {
		if s.soft[c.ProviderID+"|"+c.UpstreamName] {
			continue
		}
		out = append(out, c)
	}
	return out
}

// captureAudit is a minimal DecisionAuditEmitter that just records the
// last emission. T32 will route this into request_event.decision.
type captureAudit struct {
	mu    sync.Mutex // guards calls; the concurrent-Select test emits from many goroutines
	calls []auditCall
}

type auditCall struct {
	candidates []model.ModelRoute
	chosen     model.ModelRoute
	reasonCode string
	warmCold   map[string]string // scope key -> "warm"|"cold"
	p50ByScope map[string]int
}

func (c *captureAudit) Emit(_ context.Context, d DecisionAudit) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, auditCall{
		candidates: append([]model.ModelRoute(nil), d.Candidates...),
		chosen:     d.Chosen,
		reasonCode: d.ReasonCode,
		warmCold: func() map[string]string {
			out := map[string]string{}
			for k, v := range d.CandidateState {
				if v.Warm {
					out[k] = "warm"
				} else {
					out[k] = "cold"
				}
			}
			return out
		}(),
		p50ByScope: func() map[string]int {
			out := map[string]int{}
			for k, v := range d.CandidateState {
				out[k] = v.P50Ms
			}
			return out
		}(),
	})
}

func mkRouteFull(provider, baseURL, upstream string, priority int) model.ModelRoute {
	return model.ModelRoute{
		ProviderID:   provider,
		BaseURL:      baseURL,
		UpstreamName: upstream,
		Priority:     priority,
	}
}

func mkShadowWithEntries(t *testing.T, clk gwclock.Clock, entries map[Scope]ShadowEntry) *InMemoryClusterShadow {
	t.Helper()
	sh := NewInMemoryClusterShadow(300 * time.Second).WithClock(clk)
	sh.Replace(entries)
	return sh
}

func TestShadowSelector_HardOverrideBypassesCBAndShadow(t *testing.T) {
	clk := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	openai := mkRouteFull("openai", "https://x", "gpt-4o", 0)
	anthropic := mkRouteFull("anthropic", "https://y", "claude-3", 1)

	// CB says openai is Open. Shadow says anthropic is much faster.
	// But hard override pins openai — selector must return openai anyway
	// and emit an audit reason marked hard_override.
	health := healthMap{
		"openai|https://x|gpt-4o": false, // CB Open
	}
	override := &staticOverride{
		hard: map[string]model.ModelRoute{
			"openai|gpt-4o": openai,
		},
	}
	shadow := mkShadowWithEntries(t, clk, map[Scope]ShadowEntry{
		{ProviderID: "anthropic", BaseURL: "https://y", UpstreamModel: "claude-3"}: {
			P50Ms: 50, LastSeenUnixMs: clk.Now().UnixMilli(), BoundsVersion: 1,
		},
	})
	audit := &captureAudit{}
	sel := NewShadowSelector(shadow, health, override, audit, ShadowSelectorConfig{
		BufferRatio:         0.15,
		LatencySLOCeilingMs: 5000,
	})

	got := sel.Select(context.Background(), []model.ModelRoute{openai, anthropic})
	if got == nil {
		t.Fatal("selector returned nil despite hard override")
	}
	if got.ProviderID != "openai" {
		t.Fatalf("hard override should pin openai, got %s", got.ProviderID)
	}
	if len(audit.calls) != 1 || audit.calls[0].reasonCode != "hard_override" {
		t.Fatalf("audit reason = %q, want hard_override", lastReason(audit))
	}
}

func TestShadowSelector_SoftOverrideStillRespectsCB(t *testing.T) {
	clk := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	openai := mkRouteFull("openai", "https://x", "gpt-4o", 0)
	anthropic := mkRouteFull("anthropic", "https://y", "claude-3", 1)
	// Soft disable openai → it gets filtered. CB allows both.
	health := healthMap{}
	override := &staticOverride{
		soft: map[string]bool{"openai|gpt-4o": true},
	}
	shadow := mkShadowWithEntries(t, clk, map[Scope]ShadowEntry{
		{ProviderID: "anthropic", BaseURL: "https://y", UpstreamModel: "claude-3"}: {
			P50Ms: 100, LastSeenUnixMs: clk.Now().UnixMilli(), BoundsVersion: 1,
		},
	})
	audit := &captureAudit{}
	sel := NewShadowSelector(shadow, health, override, audit, ShadowSelectorConfig{BufferRatio: 0.15, LatencySLOCeilingMs: 5000})

	got := sel.Select(context.Background(), []model.ModelRoute{openai, anthropic})
	if got == nil || got.ProviderID != "anthropic" {
		t.Fatalf("soft override should filter openai, got %+v", got)
	}
}

func TestShadowSelector_AllColdFallsBackToStaticPriority(t *testing.T) {
	clk := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	openai := mkRouteFull("openai", "https://x", "gpt-4o", 5)
	anthropic := mkRouteFull("anthropic", "https://y", "claude-3", 1)

	// Shadow is empty — both candidates are cold.
	shadow := mkShadowWithEntries(t, clk, map[Scope]ShadowEntry{})
	audit := &captureAudit{}
	sel := NewShadowSelector(shadow, healthMap{}, &staticOverride{}, audit, ShadowSelectorConfig{BufferRatio: 0.15, LatencySLOCeilingMs: 5000})

	got := sel.Select(context.Background(), []model.ModelRoute{openai, anthropic})
	// Lower priority number wins in fixed_order: anthropic priority=1.
	if got == nil || got.ProviderID != "anthropic" {
		t.Fatalf("all-cold fallback should pick lowest priority, got %+v", got)
	}
	if audit.calls[0].reasonCode != "priority_fallback_all_cold" {
		t.Fatalf("audit reason = %q, want priority_fallback_all_cold", lastReason(audit))
	}
}

func TestShadowSelector_CeilingExcludesSlowCandidate(t *testing.T) {
	clk := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	fast := mkRouteFull("openai", "https://x", "gpt-4o", 0)
	slow := mkRouteFull("anthropic", "https://y", "claude-3", 1)
	// Both warm but slow p50 = 7000ms exceeds 5000ms ceiling.
	shadow := mkShadowWithEntries(t, clk, map[Scope]ShadowEntry{
		{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}: {
			P50Ms: 150, LastSeenUnixMs: clk.Now().UnixMilli(), BoundsVersion: 1,
		},
		{ProviderID: "anthropic", BaseURL: "https://y", UpstreamModel: "claude-3"}: {
			P50Ms: 7000, LastSeenUnixMs: clk.Now().UnixMilli(), BoundsVersion: 1,
		},
	})
	sel := NewShadowSelector(shadow, healthMap{}, &staticOverride{}, &captureAudit{}, ShadowSelectorConfig{
		BufferRatio: 0.50, LatencySLOCeilingMs: 5000,
	})

	got := sel.Select(context.Background(), []model.ModelRoute{fast, slow})
	if got == nil || got.ProviderID != "openai" {
		t.Fatalf("slow candidate above ceiling must be excluded, got %+v", got)
	}
}

func TestShadowSelector_BufferRandomSpreadsTraffic(t *testing.T) {
	clk := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	a := mkRouteFull("openai", "https://x", "gpt-4o", 0)
	b := mkRouteFull("azure", "https://y", "gpt-4o", 1)
	// Both warm, p50 differs by 10% — within a 15% buffer both are eligible.
	shadow := mkShadowWithEntries(t, clk, map[Scope]ShadowEntry{
		{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}: {
			P50Ms: 100, LastSeenUnixMs: clk.Now().UnixMilli(), BoundsVersion: 1,
		},
		{ProviderID: "azure", BaseURL: "https://y", UpstreamModel: "gpt-4o"}: {
			P50Ms: 110, LastSeenUnixMs: clk.Now().UnixMilli(), BoundsVersion: 1,
		},
	})
	sel := NewShadowSelector(shadow, healthMap{}, &staticOverride{}, &captureAudit{}, ShadowSelectorConfig{
		BufferRatio:         0.15,
		LatencySLOCeilingMs: 5000,
		Rng:                 deterministicRng(1234),
	})

	counts := map[string]int{}
	for i := 0; i < 200; i++ {
		got := sel.Select(context.Background(), []model.ModelRoute{a, b})
		counts[got.ProviderID]++
	}
	if counts["openai"] == 0 || counts["azure"] == 0 {
		t.Fatalf("buffer random should split traffic; got %v", counts)
	}
	// Neither side should monopolize traffic — both should land within
	// 20%-80% of 200 samples.
	for k, v := range counts {
		if v < 40 || v > 160 {
			t.Fatalf("provider %s share = %d/200, want within [40,160] for 50/50 split", k, v)
		}
	}
}

func TestShadowSelector_OutsideBufferIsExcluded(t *testing.T) {
	clk := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	a := mkRouteFull("openai", "https://x", "gpt-4o", 0)
	b := mkRouteFull("azure", "https://y", "gpt-4o", 1)
	// p50 diff is 100% — far outside any sane buffer_ratio.
	shadow := mkShadowWithEntries(t, clk, map[Scope]ShadowEntry{
		{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}: {
			P50Ms: 100, LastSeenUnixMs: clk.Now().UnixMilli(), BoundsVersion: 1,
		},
		{ProviderID: "azure", BaseURL: "https://y", UpstreamModel: "gpt-4o"}: {
			P50Ms: 500, LastSeenUnixMs: clk.Now().UnixMilli(), BoundsVersion: 1,
		},
	})
	sel := NewShadowSelector(shadow, healthMap{}, &staticOverride{}, &captureAudit{}, ShadowSelectorConfig{
		BufferRatio: 0.15, LatencySLOCeilingMs: 5000, Rng: deterministicRng(1234),
	})

	for i := 0; i < 50; i++ {
		got := sel.Select(context.Background(), []model.ModelRoute{a, b})
		if got == nil || got.ProviderID != "openai" {
			t.Fatalf("provider far above buffer must be excluded; got %+v on iter %d", got, i)
		}
	}
}

func TestShadowSelector_CBOpenRoutesAreFiltered(t *testing.T) {
	clk := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	openai := mkRouteFull("openai", "https://x", "gpt-4o", 0)
	anthropic := mkRouteFull("anthropic", "https://y", "claude-3", 1)
	health := healthMap{"openai|https://x|gpt-4o": false}
	shadow := mkShadowWithEntries(t, clk, map[Scope]ShadowEntry{
		{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}: {
			P50Ms: 50, LastSeenUnixMs: clk.Now().UnixMilli(), BoundsVersion: 1,
		},
		{ProviderID: "anthropic", BaseURL: "https://y", UpstreamModel: "claude-3"}: {
			P50Ms: 200, LastSeenUnixMs: clk.Now().UnixMilli(), BoundsVersion: 1,
		},
	})
	sel := NewShadowSelector(shadow, health, &staticOverride{}, &captureAudit{}, ShadowSelectorConfig{
		BufferRatio: 0.15, LatencySLOCeilingMs: 5000,
	})

	got := sel.Select(context.Background(), []model.ModelRoute{openai, anthropic})
	if got == nil || got.ProviderID != "anthropic" {
		t.Fatalf("CB-Open openai must be filtered, got %+v", got)
	}
}

func TestShadowSelector_NoSurvivingCandidatesReturnsNil(t *testing.T) {
	clk := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	a := mkRouteFull("openai", "https://x", "gpt-4o", 0)
	health := healthMap{"openai|https://x|gpt-4o": false} // CB Open
	shadow := mkShadowWithEntries(t, clk, map[Scope]ShadowEntry{})
	sel := NewShadowSelector(shadow, health, &staticOverride{}, &captureAudit{}, ShadowSelectorConfig{
		BufferRatio: 0.15, LatencySLOCeilingMs: 5000,
	})

	got := sel.Select(context.Background(), []model.ModelRoute{a})
	if got != nil {
		t.Fatalf("all-filtered should return nil, got %+v", got)
	}
}

func TestShadowSelector_NameAndAliases(t *testing.T) {
	sel := NewShadowSelector(nil, healthMap{}, &staticOverride{}, &captureAudit{}, ShadowSelectorConfig{})
	if sel.Name() != "latency" {
		t.Fatalf("Name = %q, want %q (must reuse `latency` so existing strategy registry resolves to ShadowSelector when active)", sel.Name(), "latency")
	}
	aliases := sel.Aliases()
	sort.Strings(aliases)
	wantAliases := []string{"latency_first", "latency_model"}
	if len(aliases) != len(wantAliases) {
		t.Fatalf("aliases = %v, want %v", aliases, wantAliases)
	}
	for i := range wantAliases {
		if aliases[i] != wantAliases[i] {
			t.Fatalf("alias[%d] = %q, want %q", i, aliases[i], wantAliases[i])
		}
	}
}

// ---- helpers ----

func lastReason(c *captureAudit) string {
	if len(c.calls) == 0 {
		return ""
	}
	return c.calls[len(c.calls)-1].reasonCode
}

// deterministicRng returns a stateful xorshift RngFunc that's stable across
// test runs. Pointer receiver so successive Intn calls advance the seed.
func deterministicRng(seed int64) *DeterministicRng {
	if seed == 0 {
		seed = 1
	}
	return &DeterministicRng{seed: seed}
}

// DeterministicRng implements RngFunc.Intn via a small xorshift64. Avoids
// pulling math/rand into the test surface and proves the selector accepts
// any rng implementation.
type DeterministicRng struct {
	seed int64
}

func (d *DeterministicRng) Intn(n int) int {
	d.seed ^= d.seed << 13
	d.seed ^= d.seed >> 7
	d.seed ^= d.seed << 17
	v := d.seed
	if v < 0 {
		v = -v
	}
	return int(v % int64(n))
}
