package routing

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestWeightModelSelector_SingleRoute(t *testing.T) {
	s := &WeightModelSelector{}
	routes := []model.ModelRoute{{ProviderID: "openai", Weight: 5}}
	got := s.Select(context.Background(), routes)
	if got == nil || got.ProviderID != "openai" {
		t.Error("expected openai route")
	}
}

func TestWeightModelSelector_Empty(t *testing.T) {
	s := &WeightModelSelector{}
	if got := s.Select(context.Background(), nil); got != nil {
		t.Error("expected nil for empty")
	}
}

func TestWeightModelSelector_ZeroWeightFallback(t *testing.T) {
	s := &WeightModelSelector{}
	routes := []model.ModelRoute{
		{ProviderID: "a", Weight: 0},
		{ProviderID: "b", Weight: 0},
	}
	// Should not panic; both treated as weight 1
	for i := 0; i < 20; i++ {
		got := s.Select(context.Background(), routes)
		if got == nil {
			t.Fatal("expected non-nil")
		}
	}
}

func TestWeightModelSelector_Skewed(t *testing.T) {
	s := &WeightModelSelector{}
	routes := []model.ModelRoute{
		{ProviderID: "heavy", Weight: 99},
		{ProviderID: "light", Weight: 1},
	}
	counts := map[string]int{}
	for i := 0; i < 1000; i++ {
		got := s.Select(context.Background(), routes)
		counts[got.ProviderID]++
	}
	// heavy should get ~990, light ~10. Generous tolerance.
	if counts["heavy"] < 900 {
		t.Errorf("expected heavy to dominate, got heavy=%d light=%d", counts["heavy"], counts["light"])
	}
}

func TestWeightKeySelector_SingleKey(t *testing.T) {
	s := &WeightKeySelector{}
	keys := []model.PoolKey{{ID: "k1", Weight: 3}}
	got := s.Select(context.Background(), keys)
	if got == nil || got.ID != "k1" {
		t.Error("expected k1")
	}
}

func TestWeightKeySelector_Empty(t *testing.T) {
	s := &WeightKeySelector{}
	if got := s.Select(context.Background(), nil); got != nil {
		t.Error("expected nil")
	}
}

func TestWeightSelector_Names(t *testing.T) {
	if (&WeightKeySelector{}).Name() != "weight" {
		t.Error("wrong name")
	}
	if (&WeightModelSelector{}).Name() != "weight" {
		t.Error("wrong name")
	}
}
