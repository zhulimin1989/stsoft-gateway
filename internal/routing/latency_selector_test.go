package routing

import (
	"context"
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestLatencySelector_PicksLowestEWMA(t *testing.T) {
	tr := NewLatencyTracker()
	a := model.ModelRoute{ProviderID: "a", BaseURL: "http://a", UpstreamName: "gpt-4o", Priority: 1}
	b := model.ModelRoute{ProviderID: "b", BaseURL: "http://b", UpstreamName: "gpt-4o", Priority: 2}

	tr.Record(a, 500*time.Millisecond)
	tr.Record(b, 100*time.Millisecond)

	sel := NewLatencyModelSelector(tr)
	got := sel.Select(context.Background(), []model.ModelRoute{a, b})
	if got == nil || got.ProviderID != "b" {
		t.Fatalf("expected b (lower latency), got %+v", got)
	}
}

func TestLatencySelector_AllColdFallsBackToPriority(t *testing.T) {
	tr := NewLatencyTracker()
	hi := model.ModelRoute{ProviderID: "hi", BaseURL: "http://hi", UpstreamName: "gpt-4o", Priority: 5}
	lo := model.ModelRoute{ProviderID: "lo", BaseURL: "http://lo", UpstreamName: "gpt-4o", Priority: 1}

	sel := NewLatencyModelSelector(tr)
	got := sel.Select(context.Background(), []model.ModelRoute{hi, lo})
	if got == nil || got.ProviderID != "lo" {
		t.Fatalf("expected lower-priority route lo on cold start, got %+v", got)
	}
}

func TestLatencySelector_WarmRoutePreferredOverCold(t *testing.T) {
	tr := NewLatencyTracker()
	warm := model.ModelRoute{ProviderID: "warm", BaseURL: "http://w", UpstreamName: "gpt-4o", Priority: 9}
	cold := model.ModelRoute{ProviderID: "cold", BaseURL: "http://c", UpstreamName: "gpt-4o", Priority: 1}

	tr.Record(warm, 50*time.Millisecond)

	sel := NewLatencyModelSelector(tr)
	got := sel.Select(context.Background(), []model.ModelRoute{warm, cold})
	if got == nil || got.ProviderID != "warm" {
		t.Fatalf("warm route with measured latency must beat cold candidates, got %+v", got)
	}
}

func TestLatencySelector_StaleEntryTreatedAsCold(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := NewLatencyTrackerWithClock(clock)
	tr.freshTTL = 10 * time.Millisecond
	stale := model.ModelRoute{ProviderID: "stale", BaseURL: "http://s", UpstreamName: "gpt-4o", Priority: 9}
	fresh := model.ModelRoute{ProviderID: "fresh", BaseURL: "http://f", UpstreamName: "gpt-4o", Priority: 1}

	tr.Record(stale, 10*time.Millisecond) // very fast but stale
	clock.Advance(20 * time.Millisecond)

	sel := NewLatencyModelSelector(tr)
	got := sel.Select(context.Background(), []model.ModelRoute{stale, fresh})
	if got == nil || got.ProviderID != "fresh" {
		t.Fatalf("expected fresh-but-cold route picked by priority over stale entry, got %+v", got)
	}
}

func TestLatencySelector_NilTrackerReturnsFirst(t *testing.T) {
	sel := NewLatencyModelSelector(nil)
	routes := []model.ModelRoute{
		{ProviderID: "a", Priority: 1},
		{ProviderID: "b", Priority: 2},
	}
	got := sel.Select(context.Background(), routes)
	if got == nil || got.ProviderID != "a" {
		t.Fatalf("nil tracker should return first route, got %+v", got)
	}
}

func TestLatencySelector_EmptyRoutes(t *testing.T) {
	sel := NewLatencyModelSelector(NewLatencyTracker())
	if got := sel.Select(context.Background(), nil); got != nil {
		t.Fatalf("expected nil for empty routes, got %+v", got)
	}
}

func TestLatencySelector_Name(t *testing.T) {
	if (&LatencyModelSelector{}).Name() != "latency" {
		t.Fatal("selector name should be \"latency\"")
	}
}

func TestLatencyStrategy_Canonical(t *testing.T) {
	for _, in := range []string{"latency", "LATENCY", "  latency  "} {
		if got := canonicalRoutingStrategy(in); got != "latency" {
			t.Errorf("canonicalRoutingStrategy(%q) = %q; want \"latency\"", in, got)
		}
	}
}
