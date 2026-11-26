package configsync

import (
	"context"
	"errors"
	"testing"
)

// Iteration 2 — LoadSingleModel performs the 3-hash compound lookup
// (gw:model_catalog + gw:routes + gw:providers) scoped to one model_id and
// returns []model.ModelRoute. This is the Redis-side half of the "memory
// miss → Redis fallback → real-miss verdict" rule: Resolve in-memory miss
// triggers this, this confirms presence/absence on the Redis side.
//
// Found path: every active RouteEntry contributes one ModelRoute carrying
// the merged provider info (BaseURL from gw:providers, UpstreamName from
// the RouteEntry, ProviderID linking the two).
func TestLoadSingleModel_Found(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)

	routes, err := loader.LoadSingleModel(context.Background(), "gpt-4o")
	if err != nil {
		t.Fatalf("LoadSingleModel error: %v", err)
	}
	if len(routes) != 1 {
		t.Fatalf("expected 1 route for gpt-4o, got %d: %+v", len(routes), routes)
	}
	r := routes[0]
	if r.ProviderID != "openai" {
		t.Errorf("ProviderID: want %q, got %q", "openai", r.ProviderID)
	}
	if r.UpstreamName != "gpt-4o-2024-08-06" {
		t.Errorf("UpstreamName (from gw:routes RouteEntry): want %q, got %q",
			"gpt-4o-2024-08-06", r.UpstreamName)
	}
	if r.BaseURL != "https://api.openai.com" {
		t.Errorf("BaseURL (from gw:providers, the cross-hash merge proof): want %q, got %q",
			"https://api.openai.com", r.BaseURL)
	}
}

// Regression: real miss vs transport error. The whole point of LoadSingleModel
// is to give the caller (ModelCatalog.SetMissFallback wrapper) a way to
// distinguish "Redis confirmed this model doesn't exist" from "Redis is
// broken right now". Conflating the two would let one stale Redis tick
// turn into permanent client-visible 404s.
func TestLoadSingleModel_NotInRedis_ReturnsNilNil(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)

	routes, err := loader.LoadSingleModel(context.Background(), "no-such-model")
	if err != nil {
		t.Fatalf("expected (nil, nil) on confirmed absence, got err=%v", err)
	}
	if routes != nil {
		t.Fatalf("expected nil routes on confirmed absence, got %+v", routes)
	}
}

// transportErrRedis fakes a temporarily-broken upstream by returning a non-nil
// error from HGet that is NOT the canonical infra.ErrRedisNil. The contract:
// LoadSingleModel must NOT swallow this into "real miss" — the caller has to
// be able to tell apart "absent" (nil,nil) from "infra trouble" (nil,err).
type transportErrRedis struct {
	*mockHashRedis
	err error
}

func (r *transportErrRedis) HGet(ctx context.Context, key, field string) (string, error) {
	return "", r.err
}

func TestLoadSingleModel_TransportError_PropagatesErr(t *testing.T) {
	base := newMockHashRedis()
	seedAll(base)
	boom := errors.New("redis: connection refused")
	redis := &transportErrRedis{mockHashRedis: base, err: boom}
	loader := NewConfigLoader(redis)

	routes, err := loader.LoadSingleModel(context.Background(), "gpt-4o")
	if err == nil {
		t.Fatal("expected transport error to propagate, got nil")
	}
	if routes != nil {
		t.Fatalf("expected nil routes on transport error, got %+v", routes)
	}
	if !errors.Is(err, boom) {
		t.Errorf("expected wrapped %v, got %v", boom, err)
	}
}
