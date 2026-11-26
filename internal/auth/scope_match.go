package auth

import "github.com/tokenplatform/gateway/internal/model"

// MatchScope reports whether the given scope tuple (scopeType, scopeID) matches
// the request context. Implements ADR-1 of the gateway atomicity decision
// record (2026-05-12-gateway-atomicity-decision-record.md): scope decisions
// must be data-driven via ScopeAttrs rather than hardcoded switch cases on
// business object names.
//
// Rules:
//   - scopeType == "key": match against rc.KeyID
//   - otherwise: match against rc.ScopeAttrs[scopeType]
//   - empty stored value is treated as "scope not declared" → matches (backward
//     compatible with policies referencing scopes the keymeta does not yet
//     carry; V1 phase tolerance during double-write period)
//
// Spec: docs/2026-05-12-gateway-amount-enforcement-three-dimensional-design.md
// V1: this function is shipped but not yet wired to existing decision paths
// (quota_policy_runtime.go, amount_policy.go). V2: callers switch over.
//
// "Empty matches" is a backward-compat affordance, NOT a security guarantee.
// Operators must monitor coverage of ScopeAttrs (≥ 99.9% for 7 days) before
// V2 enables data-driven decisions.
func MatchScope(rc *model.RequestContext, scopeType, scopeID string) bool {
	if rc == nil {
		return false
	}
	if scopeType == "key" {
		return rc.KeyID == scopeID
	}
	v := rc.ScopeAttrs[scopeType]
	if v == "" {
		// Scope not declared on this request's keymeta — treat as match to
		// preserve V1 double-write tolerance. V2/V3 hardens this once
		// coverage is verified.
		return true
	}
	return v == scopeID
}
