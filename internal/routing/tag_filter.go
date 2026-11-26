package routing

import "github.com/tokenplatform/gateway/internal/model"

// TagFilter filters routes by matching request tags against route-configured tags.
//
// Matching rules:
//   - A route with no tags configured accepts ANY request (including untagged).
//   - A route tagged "default" accepts requests with no tags (acts as fallback).
//   - A route with tags accepts a request if ANY request tag matches ANY route tag (OR logic).
//   - If ALL routes have tags but NONE match the request, routes with "default" tag are returned.
//   - If no routes match at all, the original list is returned (fail-open).
//
// TagFilter is created per-request (holding the request's tags) and satisfies
// CandidateFilter; the planner constructs it in Plan() via NewTagFilter(rc.Tags).
type TagFilter struct {
	tags []string
}

// NewTagFilter creates a TagFilter for the given request tags.
func NewTagFilter(tags []string) *TagFilter {
	return &TagFilter{tags: tags}
}

func (f *TagFilter) Name() string { return "tag_filter" }

// Filter implements CandidateFilter. It returns the subset of routes that match
// the request's tags according to the rules documented on TagFilter.
func (f *TagFilter) Filter(routes []model.ModelRoute) []model.ModelRoute {
	if len(routes) == 0 {
		return routes
	}

	// If request has no tags, return routes with no tag requirement or "default" tag.
	if len(f.tags) == 0 {
		var result []model.ModelRoute
		for _, r := range routes {
			if len(r.Tags) == 0 || hasTag(r.Tags, "default") {
				result = append(result, r)
			}
		}
		if len(result) > 0 {
			return result
		}
		return routes // fail-open: all routes are tag-restricted, none are "default"
	}

	// Request has tags: collect matching routes and "default" routes separately.
	var matched []model.ModelRoute
	var defaults []model.ModelRoute
	for _, r := range routes {
		if len(r.Tags) == 0 {
			// Untagged route accepts all requests.
			matched = append(matched, r)
			continue
		}
		if hasTag(r.Tags, "default") {
			defaults = append(defaults, r)
		}
		for _, reqTag := range f.tags {
			if hasTag(r.Tags, reqTag) {
				matched = append(matched, r)
				break
			}
		}
	}

	if len(matched) > 0 {
		return matched
	}
	if len(defaults) > 0 {
		return defaults
	}
	return routes // fail-open: no match and no default
}

// hasTag reports whether target appears in tags.
func hasTag(tags []string, target string) bool {
	for _, t := range tags {
		if t == target {
			return true
		}
	}
	return false
}
