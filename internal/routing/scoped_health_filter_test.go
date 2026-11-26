package routing

import (
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// mockScopedChecker keys CB state by the SAME dimensions production
// ScopedCB uses (`internal/runtime/scoped_cb.go`):
//
//	route: provider + baseURL + upstreamModel
//	key:   provider + keyID + baseURL + upstreamModel
//
// Audit #103 finding: earlier versions of this mock dropped the BaseURL
// from the scope key. That made the test pass for "two routes share the
// same provider+model but different BaseURL" scenarios (mirror / region
// split) even when production crosstalk would have been wide open. We
// now mirror production's scope keys byte-for-byte so multi-endpoint
// isolation can be regression-tested.
type mockScopedChecker struct {
	routeHealthy map[string]bool
	keyHealthy   map[string]bool
}

func mockRouteScope(r model.ModelRoute) string {
	return r.ProviderID + ":" + r.BaseURL + ":" + r.UpstreamName
}

func mockKeyScope(r model.ModelRoute, k model.PoolKey) string {
	return r.ProviderID + ":" + k.ID + ":" + r.BaseURL + ":" + r.UpstreamName
}

func (m *mockScopedChecker) IsRouteHealthy(r model.ModelRoute) bool {
	return m.routeHealthy[mockRouteScope(r)]
}

func (m *mockScopedChecker) IsKeyHealthy(r model.ModelRoute, k model.PoolKey) bool {
	if m.keyHealthy == nil {
		return true
	}
	return m.keyHealthy[mockKeyScope(r, k)]
}

func makeScopedRoutes(providerIDs ...string) []model.ModelRoute {
	var rs []model.ModelRoute
	for _, id := range providerIDs {
		rs = append(rs, model.ModelRoute{ProviderID: id, UpstreamName: "m1"})
	}
	return rs
}

func TestScopedHealthFilter_AllHealthy(t *testing.T) {
	checker := &mockScopedChecker{
		routeHealthy: map[string]bool{"p1::m1": true, "p2::m1": true},
	}
	f := NewScopedHealthFilter(checker)
	got := f.Filter(makeScopedRoutes("p1", "p2"))
	if len(got) != 2 {
		t.Fatalf("expected 2 routes, got %d", len(got))
	}
}

func TestScopedHealthFilter_UnhealthyRouteRemoved(t *testing.T) {
	checker := &mockScopedChecker{
		routeHealthy: map[string]bool{"p1::m1": true, "p2::m1": false},
	}
	f := NewScopedHealthFilter(checker)
	got := f.Filter(makeScopedRoutes("p1", "p2"))
	if len(got) != 1 || got[0].ProviderID != "p1" {
		t.Fatalf("expected only p1, got %v", got)
	}
}

func TestScopedHealthFilter_EmptyWhenAllUnhealthy(t *testing.T) {
	checker := &mockScopedChecker{
		routeHealthy: map[string]bool{"p1::m1": false},
	}
	f := NewScopedHealthFilter(checker)
	got := f.Filter(makeScopedRoutes("p1"))
	if len(got) != 0 {
		t.Fatalf("expected empty, got %d", len(got))
	}
}

// Audit #103 regression: production ScopedCB keys CB state by
// provider+baseURL+upstreamModel. Two routes that share provider+model
// but live on different BaseURLs (mirror / region / proxy split) must
// be isolated — one going Open must NOT pull down the other.
//
// This test fails if mockScopedChecker drops BaseURL from its scope key
// (the original audit-#103 bug). It would silently pass while production
// crosstalk goes undetected.
func TestScopedHealthFilter_BaseURLIsolation_MirrorRouteSurvivesPrimaryOpen(t *testing.T) {
	primary := model.ModelRoute{ProviderID: "openai", BaseURL: "https://api.primary.openai.com", UpstreamName: "gpt-4o"}
	mirror := model.ModelRoute{ProviderID: "openai", BaseURL: "https://api.mirror.openai.com", UpstreamName: "gpt-4o"}

	checker := &mockScopedChecker{
		routeHealthy: map[string]bool{
			mockRouteScope(primary): false, // primary endpoint Open
			mockRouteScope(mirror):  true,  // mirror still healthy
		},
	}
	f := NewScopedHealthFilter(checker)
	got := f.Filter([]model.ModelRoute{primary, mirror})

	if len(got) != 1 {
		t.Fatalf("BaseURL isolation broken: expected 1 healthy route (mirror), got %d: %+v", len(got), got)
	}
	if got[0].BaseURL != mirror.BaseURL {
		t.Errorf("wrong route kept: want %q, got %q", mirror.BaseURL, got[0].BaseURL)
	}
}

// Audit #103 regression for the key-level scope: two keys under the same
// provider+upstreamModel but routed via DIFFERENT BaseURLs are distinct
// keyRoute CB entries — opening one must not silently mark the other
// as unhealthy.
func TestScopedHealthFilter_BaseURLIsolation_KeyLevel(t *testing.T) {
	routePrimary := model.ModelRoute{ProviderID: "openai", BaseURL: "https://primary", UpstreamName: "gpt-4o"}
	routeMirror := model.ModelRoute{ProviderID: "openai", BaseURL: "https://mirror", UpstreamName: "gpt-4o"}
	key := model.PoolKey{ID: "k1", ProviderID: "openai"}

	checker := &mockScopedChecker{
		routeHealthy: map[string]bool{
			mockRouteScope(routePrimary): true,
			mockRouteScope(routeMirror):  true,
		},
		keyHealthy: map[string]bool{
			mockKeyScope(routePrimary, key): false, // key-route on primary tripped
			mockKeyScope(routeMirror, key):  true,  // same key under mirror BaseURL still ok
		},
	}
	if checker.IsKeyHealthy(routePrimary, key) {
		t.Error("primary key-route should be unhealthy (just tripped)")
	}
	if !checker.IsKeyHealthy(routeMirror, key) {
		t.Error("mirror key-route MUST stay healthy when primary key-route trips — BaseURL is the isolation boundary")
	}
}

func TestScopedHealthFilter_Name(t *testing.T) {
	f := NewScopedHealthFilter(&mockScopedChecker{routeHealthy: map[string]bool{}})
	if f.Name() != "scoped_health_filter" {
		t.Fatalf("unexpected name: %s", f.Name())
	}
}

func TestPlannerError_Is_LegacyModelNotFound(t *testing.T) {
	err := &PlannerError{Reason: ReasonModelNotFound, Model: "gpt-4o"}
	if !errors.Is(err, ErrModelNotFound) {
		t.Fatal("PlannerError with ReasonModelNotFound must satisfy errors.Is(ErrModelNotFound)")
	}
}

func TestPlannerError_Is_LegacyNoAvailableProvider(t *testing.T) {
	for _, reason := range []FilterReason{
		ReasonAllKeysCooling, ReasonKeyRouteCBOpen, ReasonProviderModelCBOpen, ReasonAllFiltered,
	} {
		err := &PlannerError{Reason: reason, Model: "gpt-4o"}
		if !errors.Is(err, ErrNoAvailableProvider) {
			t.Fatalf("PlannerError with reason %s must satisfy errors.Is(ErrNoAvailableProvider)", reason)
		}
	}
}
