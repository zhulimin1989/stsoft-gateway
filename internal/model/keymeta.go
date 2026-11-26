package model

import (
	"encoding/json"
	"slices"
)

// KeyMeta holds all gateway-side knowledge about an API key.
// Loaded from cache (LRU / Redis / PG) during authentication.
//
// Business identity (tenant / workspace / app / ancestor) lives in
// ScopeAttrs only — the legacy typed top-level fields were removed per
// publisher V2 spec §23.2. Business-identity attrs (tenant / workspace /
// app) are observability-only: every event copies them verbatim; the auth
// chain populates RequestContext.TenantID / WorkspaceID / AppID
// convenience fields by reading ScopeAttrs[K] once at admission time so
// downstream observers don't repeat the map lookup. Operational flags
// carried in ScopeAttrs ARE consumed, however: product_policy_required
// gates product-route admission. Control-plane has already flattened any
// policy hierarchy into Policies entries.
// KeyMeta 2026-05-15 cleanup (T52):
//   - revision: publisher writes it but gateway never read it; struct
//     doesn't declare it so json unmarshal auto-drops the field.
//   - key_hash: removed. The Redis Hash field IS the key_hash; carrying
//     it again inside the value is redundant. Defense-in-depth
//     ConstantTimeCompare was removed from KeyValidator (HGET against a
//     hash key doesn't leak per-byte timing the way memcmp would).
//   - key_type / parent_key_id: removed. Were only ever copied to
//     RequestContext and emitted in events; no admission gate consumed
//     them. RC fields retained for event-schema back-compat (events
//     just get empty values).
//   - policy_ids: removed. Publisher never wrote it; meta.PolicyIDs was
//     always empty; rc.PolicyIDs is now meant to be populated at runtime
//     by UnifiedPolicyGate from matched policies (not from meta).
//   - allowance_bindings: removed 2026-05-18 (PR-22E). Was the V1
//     multi-dimensional admission contract (one Redis gw:allow:* flag
//     per (scope, scope_id, period) binding); replaced by BalanceGate
//     reading gw:key_balance Hash per-key. Publisher may still write
//     this JSON field for back-compat — json.Unmarshal ignores it.
type KeyMeta struct {
	SchemaVersion int               `json:"schema_version,omitempty"`
	KeyID         string            `json:"key_id"`
	Alias         string            `json:"alias,omitempty"`
	ScopeAttrs    map[string]string `json:"scope_attrs,omitempty"`
	Status        string            `json:"status"`
	ExpiresAt     int64             `json:"expires_at"`
	IPWhitelist   []string          `json:"ip_whitelist"`
	// EnforceModelWhitelist toggles whether AllowedModels is consulted.
	//
	// 2026-05-16 (B 方案): introduced to remove the legacy "empty list =
	// allow all" counter-intuitive default. Backwards-compat: legacy data
	// without this field unmarshals as false (Go zero value), which
	// preserves the old "skip check" behaviour when AllowedModels is empty.
	//
	// false ⇒ ModelPermissionChecker short-circuits (no whitelist enforcement).
	// true  ⇒ AllowedModels is the strict whitelist (publisher enforces
	//          list non-empty when caller sets enforce=true).
	EnforceModelWhitelist bool              `json:"enforce_model_whitelist,omitempty"`
	AllowedModels         []string          `json:"allowed_models"`
	Policies              []EffectivePolicy `json:"policies,omitempty"`
	ResourceBindings      []ResourceBinding `json:"resource_bindings,omitempty"`
	Guardrails            *GuardrailPolicy  `json:"guardrails,omitempty"`
	// DedicatedUpstream carries a per-API-key upstream credential projected by
	// publisher. Gateway treats it as a fail-closed credential binding, not as
	// a KeyPool entry: planner never decrypts it, and executor only decrypts
	// lazily immediately before dispatch.
	DedicatedUpstream *DedicatedUpstreamCredential `json:"dedicated_upstream,omitempty"`
	// MaxTokensPerCall is the upper bound on the estimated token usage of a
	// single request (rc.MaxTokens at admission time). Gateway-side, token-
	// denominated single-call ceiling that does NOT require tariff lookup or
	// money math — implements the "防极端单次" safety net described in
	// docs/2026-05-12-gateway-control-plane-contract.md §一 原则 3.
	// Zero or absent ⇒ no cap (skip the check).
	MaxTokensPerCall int64 `json:"max_tokens_per_call,omitempty"`
}

// UnmarshalJSON accepts both the new `policies` field and the legacy
// `effective_policies` field during the contract cutover.
func (m *KeyMeta) UnmarshalJSON(data []byte) error {
	type keyMetaAlias KeyMeta
	aux := struct {
		*keyMetaAlias
		LegacyPolicies []EffectivePolicy `json:"effective_policies,omitempty"`
	}{
		keyMetaAlias: (*keyMetaAlias)(m),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if len(m.Policies) == 0 && len(aux.LegacyPolicies) > 0 {
		m.Policies = append([]EffectivePolicy(nil), aux.LegacyPolicies...)
	}
	return nil
}

// IsModelAllowed reports whether the supplied logical model is permitted for
// this key.
//
// BUG-14 (2026-05-21): populated AllowedModels is now authoritative even
// when EnforceModelWhitelist=false. The prior semantic ("toggle gates
// enforcement, list is noise unless toggle=true") diverged from the
// /v1/models listing handler (ingress/server.go:357 filters whenever
// list is non-empty), which gave users a false sense of restriction
// while POST /v1/chat/completions silently bypassed it. This is a
// fail-safe: gateway interprets populated data conservatively.
//
// Truth table:
//   - empty list + Enforce=false  ⇒ ALLOW ALL  (legacy/no restriction)
//   - empty list + Enforce=true   ⇒ DENY ALL   (explicit deny semantic)
//   - non-empty list (any toggle) ⇒ strict case-sensitive whitelist match
//
// Publisher should still set Enforce=true when populating the list;
// this gateway change is defense-in-depth against publisher misconfig.
func (m *KeyMeta) IsModelAllowed(logicalModel string) bool {
	if m == nil {
		return false
	}
	if !m.EnforceModelWhitelist && len(m.AllowedModels) == 0 {
		return true
	}
	return slices.Contains(m.AllowedModels, logicalModel)
}

// Key status constants.
const (
	KeyStatusActive    = "active"
	KeyStatusSuspended = "suspended"
	KeyStatusRevoked   = "revoked"
)

// AttrScopeIDs returns all distinct, non-empty ScopeAttrs values for the
// supplied attr key, plus extra explicit ones the caller wants to include.
// Used by the auth chain when a policy is scoped at workspace level: the
// gateway treats each non-empty ScopeAttrs[scope] as a runtime key dimension
// without itself knowing what "workspace" semantically means.
//
// The "ancestor" concept is no longer carried as a separate field — the
// control-plane already expanded any hierarchy into multiple Policies
// entries with concrete ScopeIDs (publisher V2 spec §23.2 / §2.2.1).
func (m *KeyMeta) AttrScopeIDs(attrKey string) []string {
	if m == nil {
		return nil
	}
	v := m.ScopeAttrs[attrKey]
	if v == "" {
		return nil
	}
	return []string{v}
}
