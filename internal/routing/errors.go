// internal/routing/errors.go
package routing

import "fmt"

// FilterReason identifies why the planner found no available candidate.
type FilterReason string

const (
	ReasonModelNotFound                  FilterReason = "model_not_found"
	ReasonNoKeys                         FilterReason = "no_keys_configured"
	ReasonAllKeysCooling                 FilterReason = "all_keys_cooling"
	ReasonKeyRouteCBOpen                 FilterReason = "key_route_cb_open"
	ReasonProviderModelCBOpen            FilterReason = "provider_model_cb_open"
	ReasonSessionAffinityLost            FilterReason = "session_affinity_unavailable"
	ReasonTagNoMatch                     FilterReason = "tag_no_match"
	ReasonCapabilityNoMatch              FilterReason = "capability_no_match"
	ReasonComplianceNoMatch              FilterReason = "compliance_no_match"
	ReasonParamNotSupported              FilterReason = "param_not_supported"
	ReasonProtocolNotSupported           FilterReason = "protocol_not_supported"
	ReasonAllFiltered                    FilterReason = "all_candidates_filtered"
	ReasonProductRouteFailClosed         FilterReason = "product_route_fail_closed"
	ReasonModelNotAllowed                FilterReason = "model_not_allowed"
	ReasonDedicatedCredentialUnavailable FilterReason = "dedicated_credential_unavailable"
	ReasonDedicatedEndpointMissing       FilterReason = "dedicated_endpoint_missing"
	// ReasonKeyModelNotAllowed fires when every candidate key for a
	// route has EnforceModelWhitelist=true and the requested logical
	// model is not in their AllowedModels list. Distinct from
	// ReasonNoKeys (no keys configured) and ReasonAllKeysCooling
	// (keys exist but rate-limited): the keys exist + are healthy,
	// they're just not licensed by the upstream contract to serve
	// this model.
	ReasonKeyModelNotAllowed FilterReason = "key_model_not_allowed"
	// ReasonKeyAuthDegraded fires when every candidate key for a route
	// has been runtime-flagged auth_degraded by internal/runtime/auth_health
	// (repeated upstream 401/403 → key marked dead in Redis cross-instance).
	// PR-22BA 2026-05-22 — distinct from ReasonAllKeysCooling (429 cooling)
	// and ReasonKeyRouteCBOpen (5xx CB) so dispatch can emit a precise
	// fail_code (upstream_auth_failed vs upstream_unavailable).
	ReasonKeyAuthDegraded FilterReason = "key_auth_degraded"
	// ReasonKeyUnusable fires when every candidate key for a route is
	// admin-disabled or has empty plaintext (KMS decrypt failure /
	// runtime auth_degraded admin marker / decrypt_failed). 2026-05-25:
	// distinct from CB-open because the root cause is gateway-side
	// (admin config / KMS) rather than upstream availability — sending
	// these into CB pollutes the upstream-health state machine and
	// makes recovery require manual intervention (see audit doc). The
	// planner skips them BEFORE cooling/CB checks so CB never sees
	// requests dispatched with empty Authorization.
	ReasonKeyUnusable FilterReason = "key_unusable"
	// ReasonProviderScopeViolation fires on the NORMAL (non-dedicated) routing
	// lane when every candidate provider is filtered out by provider isolation:
	// either visibility ∈ {dedicated_only, internal} (so it must never serve
	// product/model-route traffic) or owner_scope.product_id does not match the
	// request's product context. Distinct from ReasonAllFiltered so operators
	// can tell an isolation fail-closed apart from a capability/compliance miss.
	// G2 (ADR-0001/0003) — runtime bilateral fail-closed for dedicated isolation.
	ReasonProviderScopeViolation FilterReason = "provider_scope_violation"
	// ReasonCredentialModeMismatch fires on the DEDICATED routing lane when the
	// resolved target provider is not validly configured for dedicated traffic:
	// its allowed_route_kinds omits dedicated_route / visibility does not permit
	// dedicated, or its credential_source != dedicated_upstream. Fail-closed: a
	// dedicated request must never borrow a keypool-backed or product-route
	// provider. G2 (ADR-0001/0003).
	ReasonCredentialModeMismatch FilterReason = "credential_mode_mismatch"
)

// PlannerError carries a structured reason for plan failure.
// It satisfies errors.Is against the legacy ErrModelNotFound and ErrNoAvailableProvider sentinels.
type PlannerError struct {
	Reason     FilterReason
	Model      string
	FilteredBy string // name of the filter that eliminated the last candidate
	Attrs      map[string]any
}

func (e *PlannerError) Error() string {
	return fmt.Sprintf("planner: %s (model=%s)", e.Reason, e.Model)
}

// Is makes PlannerError satisfy errors.Is for backward compatibility with legacy sentinels.
func (e *PlannerError) Is(target error) bool {
	if target == ErrModelNotFound && e.Reason == ReasonModelNotFound {
		return true
	}
	if target == ErrNoAvailableProvider && e.Reason != ReasonModelNotFound {
		return true
	}
	return false
}
