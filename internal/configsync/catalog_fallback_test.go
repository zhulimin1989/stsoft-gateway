package configsync

import (
	"context"
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Iteration 3b — MakeModelCatalogFallback returns a callback that:
//  1. calls LoadSingleModel(ctx, modelID),
//  2. writes the returned routes back to the supplied catalog so subsequent
//     Resolve calls hit memory (no repeated fallback),
//  3. returns the routes to the caller (ModelCatalog.Resolve).
//
// This wires the in-memory ↔ Redis halves into the single function shape
// that ModelCatalog.SetMissFallback expects, removing all knowledge of
// Redis from the model package.
func TestMakeModelCatalogFallback_LoadsAndWritesBack(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	catalog := model.NewModelCatalog()

	fallback := MakeModelCatalogFallback(loader, catalog)

	routes := fallback("gpt-4o")
	if len(routes) != 1 || routes[0].UpstreamName != "gpt-4o-2024-08-06" {
		t.Fatalf("expected gpt-4o loaded via fallback, got %+v", routes)
	}

	// Write-back proof: catalog.Resolve now finds the model without
	// consulting the fallback (which would re-fetch).
	again := catalog.Resolve("gpt-4o")
	if len(again) != 1 || again[0].UpstreamName != "gpt-4o-2024-08-06" {
		t.Errorf("expected gpt-4o present in catalog after fallback wrote back, got %+v", again)
	}
}

// On a confirmed Redis miss (model truly absent), the callback returns nil
// and MUST NOT write any spurious entry to the catalog. A bug here would
// poison the cache with empty slices and starve later legitimate writes.
func TestMakeModelCatalogFallback_ConfirmedAbsence_NoWriteBack(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	catalog := model.NewModelCatalog()

	fallback := MakeModelCatalogFallback(loader, catalog)

	routes := fallback("no-such-model")
	if routes != nil {
		t.Errorf("expected nil for confirmed absent model, got %+v", routes)
	}
	if got := catalog.AllModels()["no-such-model"]; got != nil {
		t.Errorf("absent model must not be written back, got %+v", got)
	}
}

// On a Redis transport error, the callback returns nil (treating the
// request as a soft miss) but MUST NOT write back. The miss is transient
// — caching a nil slice would convert temporary infra trouble into a
// hard 404 until the next reload. Distinct from the "confirmed absence"
// case by absence of any catalog mutation either way; tested here for
// the transport error variant specifically.
type errOnHGetRedis struct {
	*mockHashRedis
	err error
}

func (r *errOnHGetRedis) HGet(_ context.Context, _, _ string) (string, error) {
	return "", r.err
}

// Iteration 3c — end-to-end wiring regression. Locks the canonical wire
// pattern used in production startup (cmd/gateway/wire_infra.go):
//
//	catalog.SetMissFallback(MakeModelCatalogFallback(loader, catalog))
//
// If a future refactor changes the factory signature, breaks the SetMissFallback
// contract, or otherwise decouples the pieces, this end-to-end Resolve goes
// red and pinpoints the seam.
func TestModelCatalog_Resolve_ResolvesViaFallbackEndToEnd(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	catalog := model.NewModelCatalog()

	// The wire pattern — one line.
	catalog.SetMissFallback(MakeModelCatalogFallback(loader, catalog))

	routes := catalog.Resolve("gpt-4o")
	if len(routes) != 1 || routes[0].UpstreamName != "gpt-4o-2024-08-06" {
		t.Fatalf("Resolve via fallback wiring failed: %+v", routes)
	}
	// Second Resolve hits memory thanks to write-back.
	again := catalog.Resolve("gpt-4o")
	if len(again) != 1 {
		t.Errorf("repeat Resolve must hit memory after fallback wrote back, got %+v", again)
	}
}

func TestMakeModelCatalogFallback_TransportError_NoWriteBack(t *testing.T) {
	base := newMockHashRedis()
	seedAll(base)
	redis := &errOnHGetRedis{mockHashRedis: base, err: errors.New("redis: connection refused")}
	loader := NewConfigLoader(redis)
	catalog := model.NewModelCatalog()

	fallback := MakeModelCatalogFallback(loader, catalog)

	routes := fallback("gpt-4o")
	if routes != nil {
		t.Errorf("expected nil on transport error (treated as soft miss), got %+v", routes)
	}
	if got := catalog.AllModels()["gpt-4o"]; got != nil {
		t.Errorf("transport error must not write back to catalog, got %+v", got)
	}
}
