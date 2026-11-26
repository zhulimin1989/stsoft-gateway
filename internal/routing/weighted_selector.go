package routing

import (
	"context"
	"math/rand"

	"github.com/tokenplatform/gateway/internal/model"
)

// WeightModelSelector picks a route by weighted random selection.
// Routes with Weight=0 are treated as Weight=1 (equal weight).
// Falls back to uniform random if all weights are zero.
// Wire name: "weight".
type WeightModelSelector struct{}

func (s *WeightModelSelector) Name() string { return "weight" }

func (s *WeightModelSelector) Aliases() []string { return nil }

func (s *WeightModelSelector) Select(_ context.Context, routes []model.ModelRoute) *model.ModelRoute {
	if len(routes) == 0 {
		return nil
	}
	// Build weight slice; 0 treated as 1
	weights := make([]int, len(routes))
	total := 0
	for i, r := range routes {
		w := r.Weight
		if w <= 0 {
			w = 1
		}
		weights[i] = w
		total += w
	}
	pick := rand.Intn(total)
	cum := 0
	for i, w := range weights {
		cum += w
		if pick < cum {
			return &routes[i]
		}
	}
	return &routes[len(routes)-1]
}

// WeightKeySelector picks a pool key by weighted random selection.
// Keys with Weight=0 are treated as Weight=1.
// Wire name: "weight".
type WeightKeySelector struct{}

func (s *WeightKeySelector) Name() string { return "weight" }

func (s *WeightKeySelector) Aliases() []string { return nil }

func (s *WeightKeySelector) Select(_ context.Context, keys []model.PoolKey) *model.PoolKey {
	if len(keys) == 0 {
		return nil
	}
	weights := make([]int, len(keys))
	total := 0
	for i, k := range keys {
		w := k.Weight
		if w <= 0 {
			w = 1
		}
		weights[i] = w
		total += w
	}
	pick := rand.Intn(total)
	cum := 0
	for i, w := range weights {
		cum += w
		if pick < cum {
			return &keys[i]
		}
	}
	return &keys[len(keys)-1]
}
