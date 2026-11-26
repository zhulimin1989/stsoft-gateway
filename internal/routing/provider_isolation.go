package routing

import (
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// provider_isolation.go implements the G2 runtime bilateral fail-closed for
// dedicated provider isolation (tokenplatform-spec ADR-0001/0003, 2026-06-25
// revision). It is pure enforcement on top of the isolation fields G1 added to
// configsync.ProviderInfo (Visibility / CredentialSource / AllowedRouteKinds /
// OwnerScope, plus VisibilityPresent). No field definitions or decoding live
// here — only the consume-and-enforce decisions.
//
// Two lanes, symmetric fail-closed:
//   - Normal (product/model route) lane: drop providers that are dedicated_only
//     or internal, and drop providers whose owner_scope.product_id does not
//     match the request product context. Reason: provider_scope_violation.
//   - Dedicated lane: the resolved target provider must explicitly allow the
//     dedicated_route kind (and have a dedicated-permitting visibility) AND be
//     backed by credential_source == dedicated_upstream. Reason:
//     credential_mode_mismatch.
//
// Upgrade safety: a legacy provider published before the isolation fields
// existed normalizes (via G1) to visibility=product_route with
// VisibilityPresent=false and default route kinds. Such a provider passes the
// normal-lane check unchanged — we never treat a missing/zero value as
// "deny everything".

// providerVisibleToNormalRoute reports whether a provider may serve normal
// (non-dedicated) product/model-route traffic. dedicated_only and internal
// providers are excluded; everything else (including product_route and legacy
// providers normalized to product_route) is allowed.
func providerVisibleToNormalRoute(info configsync.ProviderInfo) bool {
	switch info.Visibility {
	case configsync.ProviderVisibilityDedicatedOnly, configsync.ProviderVisibilityInternal:
		return false
	default:
		// product_route, empty (explicitly-empty wire value), or any future
		// product-facing lane: visible. Legacy providers land here via G1's
		// product_route default.
		return true
	}
}

// providerOwnerScopeMatchesProduct enforces the coarse-grained owner_scope
// product_id check. Per ADR-0003 (2026-06-25) we deliberately do NOT do BYOK:
// only owner_scope.product_id is consulted; tenant_id and entitlement_id are
// skipped entirely (they are null on shared providers and must not narrow
// matching here). A nil owner_scope or empty product_id means "unscoped" and
// always matches.
func providerOwnerScopeMatchesProduct(info configsync.ProviderInfo, rc *model.RequestContext) bool {
	scope := info.OwnerScope
	if scope == nil || scope.ProductID == "" {
		return true
	}
	requestProduct := ""
	if rc != nil {
		requestProduct = rc.ProductID
	}
	// Coarse-grained containment: the request's product context must match the
	// provider's scoped product_id. With single-level product ids this is exact
	// equality; the comparison is centralized here so a hierarchy/containment
	// rule can be slotted in without touching the planner.
	return requestProduct == scope.ProductID
}

// providerAllowedForNormalRoute combines the two normal-lane gates.
func providerAllowedForNormalRoute(info configsync.ProviderInfo, rc *model.RequestContext) bool {
	return providerVisibleToNormalRoute(info) && providerOwnerScopeMatchesProduct(info, rc)
}

// providerAllowsDedicatedRoute reports whether a provider is validly configured
// to serve dedicated traffic: it must declare the dedicated_route kind in
// allowed_route_kinds and have a visibility that permits dedicated routing
// (dedicated_only). credential_source is checked separately so the planner can
// emit a precise reason for each failure mode.
func providerAllowsDedicatedRoute(info configsync.ProviderInfo) bool {
	if info.Visibility != configsync.ProviderVisibilityDedicatedOnly {
		return false
	}
	for _, kind := range info.AllowedRouteKinds {
		if kind == configsync.ProviderRouteKindDedicated {
			return true
		}
	}
	return false
}

// providerCredentialSourceIsDedicated reports whether the provider is backed by
// per-request dedicated upstream credentials (the only valid backing for a
// dedicated route).
func providerCredentialSourceIsDedicated(info configsync.ProviderInfo) bool {
	return info.CredentialSource == model.CredentialSourceDedicatedUpstream
}

// filterRoutesByProviderScope removes every route whose provider fails the
// normal-lane isolation gates. It returns the surviving routes plus the count
// that were dropped specifically for an isolation reason, so the caller can
// distinguish "isolation fail-closed" (provider_scope_violation) from an empty
// catalog. Routes whose provider is unknown to the snapshot are left untouched
// — provider existence is handled downstream (binding resolution), and treating
// an absent snapshot entry as a scope violation would misfire in tests/dev that
// don't install a full snapshot.
func (p *DefaultPlanner) filterRoutesByProviderScope(routes []model.ModelRoute, rc *model.RequestContext) (kept []model.ModelRoute, isolationDropped int) {
	if len(routes) == 0 {
		return routes, 0
	}
	snap := p.ProviderSnapshot()
	kept = make([]model.ModelRoute, 0, len(routes))
	for _, route := range routes {
		info, ok := snap.Get(route.ProviderID)
		if !ok {
			kept = append(kept, route)
			continue
		}
		if !providerAllowedForNormalRoute(info, rc) {
			isolationDropped++
			continue
		}
		kept = append(kept, route)
	}
	return kept, isolationDropped
}
