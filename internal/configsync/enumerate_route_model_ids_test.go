package configsync

import (
	"context"
	"errors"
	"testing"
)

// EnumerateRouteModelIDs returns the set of model IDs currently in
// gw:routes — the canonical "what models exist" source used by
// ModelCatalog.Audit to detect cache entries Redis no longer has.
//
// seedAll puts gpt-4o and deepseek-chat into gw:routes; this verifies
// both come back and nothing else.
func TestEnumerateRouteModelIDs_Found(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)

	ids, err := loader.EnumerateRouteModelIDs(context.Background())
	if err != nil {
		t.Fatalf("EnumerateRouteModelIDs: %v", err)
	}
	want := map[string]struct{}{"gpt-4o": {}, "deepseek-chat": {}}
	if len(ids) != len(want) {
		t.Fatalf("expected %d IDs, got %d (%+v)", len(want), len(ids), ids)
	}
	for k := range want {
		if _, ok := ids[k]; !ok {
			t.Errorf("missing expected model id %q", k)
		}
	}
}

// hgetallErrRedis fakes a temporarily-broken upstream by returning a
// non-nil error from HGetAll. The contract: EnumerateRouteModelIDs must
// NOT swallow this into "no models" — auditor reading a swallowed error
// as "Redis says empty" would drop the entire cache.
type hgetallErrRedis struct {
	*mockHashRedis
	err error
}

func (r *hgetallErrRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, r.err
}

// Transport error propagates — same rationale as LoadSingleModel: a
// Redis blip must not be silently treated as "no models exist" or the
// auditor would drop the entire cache.
func TestEnumerateRouteModelIDs_TransportError(t *testing.T) {
	base := newMockHashRedis()
	seedAll(base)
	boom := errors.New("redis: connection refused")
	redis := &hgetallErrRedis{mockHashRedis: base, err: boom}
	loader := NewConfigLoader(redis)

	ids, err := loader.EnumerateRouteModelIDs(context.Background())
	if err == nil {
		t.Fatal("expected transport error to propagate, got nil")
	}
	if !errors.Is(err, boom) {
		t.Errorf("expected wrapped %v, got %v", boom, err)
	}
	if ids != nil {
		t.Errorf("expected nil ids on transport error, got %+v", ids)
	}
}
