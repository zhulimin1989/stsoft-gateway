package routing

import (
	"context"
	"fmt"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// makeRoutes builds a slice of ModelRoutes where each element's Tags comes from
// the corresponding entry in tagSets. A nil entry means no tags.
func makeRoutes(tagSets ...[]string) []model.ModelRoute {
	var result []model.ModelRoute
	for i, tags := range tagSets {
		result = append(result, model.ModelRoute{
			ProviderID: fmt.Sprintf("p%d", i),
			Tags:       tags,
		})
	}
	return result
}

func TestTagFilter_EmptyRoutes(t *testing.T) {
	f := NewTagFilter([]string{"prod"})
	if got := f.Filter(nil); len(got) != 0 {
		t.Errorf("expected empty, got %d routes", len(got))
	}
}

// No request tags → return untagged routes and routes tagged "default".
func TestTagFilter_NoRequestTags_ReturnsUntaggedAndDefault(t *testing.T) {
	f := NewTagFilter(nil)
	r := makeRoutes(nil, []string{"prod"}, []string{"default"})
	got := f.Filter(r)
	// Should return routes[0] (untagged) and routes[2] (default).
	if len(got) != 2 {
		t.Errorf("expected 2 routes, got %d: %v", len(got), got)
	}
	// Verify the right ones came through.
	for _, route := range got {
		if route.ProviderID == "p1" {
			t.Errorf("prod-tagged route should have been excluded")
		}
	}
}

// No request tags, all routes are tag-restricted with no "default" → fail-open.
func TestTagFilter_NoRequestTags_FailOpen_WhenAllTagged(t *testing.T) {
	f := NewTagFilter(nil)
	r := makeRoutes([]string{"prod"}, []string{"staging"})
	got := f.Filter(r)
	if len(got) != 2 {
		t.Errorf("expected fail-open (2 routes), got %d", len(got))
	}
}

// Request tag matches one route; untagged route is also included.
func TestTagFilter_RequestTagMatch_IncludesUntagged(t *testing.T) {
	f := NewTagFilter([]string{"prod"})
	r := makeRoutes([]string{"prod"}, []string{"staging"}, nil)
	got := f.Filter(r)
	// routes[0] (prod match) + routes[2] (untagged) = 2
	if len(got) != 2 {
		t.Errorf("expected 2 (prod match + untagged), got %d: %v", len(got), got)
	}
	for _, route := range got {
		if route.ProviderID == "p1" {
			t.Errorf("staging-tagged route should have been excluded")
		}
	}
}

// Request tags match via OR logic (any tag matches).
func TestTagFilter_ORLogic(t *testing.T) {
	f := NewTagFilter([]string{"prod", "eu"})
	r := makeRoutes([]string{"staging"}, []string{"eu", "us"}, []string{"prod"})
	got := f.Filter(r)
	// routes[1] matches "eu", routes[2] matches "prod" → 2 routes
	if len(got) != 2 {
		t.Errorf("expected 2, got %d: %v", len(got), got)
	}
	for _, route := range got {
		if route.ProviderID == "p0" {
			t.Errorf("staging-only route should have been excluded")
		}
	}
}

// No match and no untagged routes → fall back to "default"-tagged routes.
func TestTagFilter_NoMatch_FallsToDefault(t *testing.T) {
	f := NewTagFilter([]string{"unknown"})
	r := makeRoutes([]string{"prod"}, []string{"default"})
	got := f.Filter(r)
	if len(got) != 1 {
		t.Errorf("expected 1 default route, got %d: %v", len(got), got)
	}
	if got[0].ProviderID != "p1" {
		t.Errorf("expected p1 (default), got %s", got[0].ProviderID)
	}
}

// No match and no default → fail-open, return all routes.
func TestTagFilter_FailOpen_NoMatchNoDefault(t *testing.T) {
	f := NewTagFilter([]string{"unknown"})
	r := makeRoutes([]string{"prod"}, []string{"staging"})
	got := f.Filter(r)
	if len(got) != 2 {
		t.Errorf("expected fail-open (2 routes), got %d", len(got))
	}
}

// A route tagged "default" is included both in the defaults list AND matched when
// a request explicitly carries the "default" tag.
func TestTagFilter_ExplicitDefaultTag_MatchesDirectly(t *testing.T) {
	f := NewTagFilter([]string{"default"})
	r := makeRoutes([]string{"prod"}, []string{"default"})
	got := f.Filter(r)
	// routes[1] matches "default" directly
	if len(got) != 1 || got[0].ProviderID != "p1" {
		t.Errorf("expected only default route, got %v", got)
	}
}

// Planner integration: EnableTagFilter wires per-request TagFilter before other filters.
func TestDefaultPlanner_EnableTagFilter_FiltersRoutes(t *testing.T) {
	ms := &PriorityModelSelector{}
	ks := &PriorityKeySelector{}
	planner := NewDefaultPlanner(ms, ks)
	installProtocolBindingTestSnapshot(planner)
	planner.EnableTagFilter()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", Tags: []string{"prod"}, Priority: 1, UpstreamName: "gpt-4o"},
		{ProviderID: "azure", Tags: []string{"staging"}, Priority: 2, UpstreamName: "gpt-4o"},
	})
	keyPool := model.NewKeyPool()
	keyPool.SwapKeys(
		map[string][]model.PoolKey{
			"openai": {{ID: "k1", ProviderID: "openai", Status: "enabled", Priority: 1}},
			"azure":  {{ID: "k2", ProviderID: "azure", Status: "enabled", Priority: 1}},
		},
	)

	rc := &model.RequestContext{
		Model:           "gpt-4o",
		InboundProtocol: "openai",
		Capability:      "chat",
		RequestContract: "chat_completions",
		Tags:            []string{"prod"},
	}
	plans, err := planner.Plan(context.Background(), rc, catalog, keyPool)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Only the "prod"-tagged openai route should appear.
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan, got %d: %v", len(plans), plans)
	}
	if plans[0].ProviderID != "openai" {
		t.Errorf("expected openai, got %s", plans[0].ProviderID)
	}
}
