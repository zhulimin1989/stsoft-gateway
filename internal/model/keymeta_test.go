package model

import (
	"encoding/json"
	"testing"
)

func TestKeyMetaUnmarshalJSON_AcceptsLegacyEffectivePolicies(t *testing.T) {
	// workspace_id / workspace_ancestors were removed from KeyMeta in
	// publisher V2 spec §23.2 — unknown JSON fields just ignore on decode.
	raw := []byte(`{
		"schema_version": 2,
		"key_id": "key-1",
		"scope_attrs": {"workspace_id": "ws-1"},
		"status": "active",
		"resource_bindings": [
			{
				"binding_id": "tenant-balance",
				"scope_type": "tenant",
				"scope_id": "tenant-1",
				"metric": "amount_usd"
			}
		],
		"effective_policies": [
			{
				"version": 2,
				"policy_id": "quota.key.key-1",
				"policy_type": "quota",
				"control_semantic": "hard_cutoff",
				"subject_side": "user",
				"metric": "token",
				"scope": "key",
				"scope_id": "key-1",
				"period_kind": "monthly",
				"runtime_keys": {
					"family": "quota",
					"pending_suffix": "key:{scope_id}:token:{period_id}:pending",
					"settled_suffix": "key:{scope_id}:token:{period_id}:settled"
				}
			}
		]
	}`)

	var meta KeyMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("unmarshal legacy keymeta: %v", err)
	}
	if len(meta.Policies) != 1 {
		t.Fatalf("expected 1 policy, got %d", len(meta.Policies))
	}
	if meta.Policies[0].PolicyID != "quota.key.key-1" {
		t.Fatalf("expected migrated policy id, got %q", meta.Policies[0].PolicyID)
	}
	if meta.ScopeAttrs["workspace_id"] != "ws-1" {
		t.Fatalf("expected scope_attrs.workspace_id=ws-1, got %v", meta.ScopeAttrs)
	}
	if len(meta.ResourceBindings) != 1 || meta.ResourceBindings[0].ScopeID != "tenant-1" {
		t.Fatalf("expected resource bindings to unmarshal, got %+v", meta.ResourceBindings)
	}
}

// BUG-14 (2026-05-21): IsModelAllowed semantic flip — populated list is
// authoritative even when EnforceModelWhitelist=false. Aligns with
// /v1/models listing handler which already filters whenever the list is
// non-empty. See auth/model_permission_test.go for the dispatch-path
// surface; this is the underlying helper used by both paths.
func TestKeyMeta_IsModelAllowed_PopulatedListEnforcesWithoutToggle(t *testing.T) {
	m := &KeyMeta{
		AllowedModels: []string{"gpt-4o"},
		// EnforceModelWhitelist intentionally false (publisher misconfig shape).
	}
	if m.IsModelAllowed("claude-sonnet") {
		t.Fatal("populated list must deny non-listed model even with Enforce=false")
	}
	if !m.IsModelAllowed("gpt-4o") {
		t.Fatal("populated list must allow listed model")
	}
}

func TestKeyMeta_IsModelAllowed_EmptyListAllowsAll(t *testing.T) {
	// Legacy data: no list, no toggle → no restriction (allow all).
	m := &KeyMeta{}
	if !m.IsModelAllowed("anything") {
		t.Fatal("empty list + Enforce=false must allow anything (legacy compat)")
	}
}

func TestKeyMeta_IsModelAllowed_EmptyListEnforceTrueDeniesAll(t *testing.T) {
	// Publisher misconfig: toggle on, list empty → deny all (explicit deny).
	m := &KeyMeta{EnforceModelWhitelist: true}
	if m.IsModelAllowed("gpt-4o") {
		t.Fatal("empty list + Enforce=true must deny everything (explicit deny semantic)")
	}
}

func TestKeyMetaAttrScopeIDs(t *testing.T) {
	meta := &KeyMeta{
		ScopeAttrs: map[string]string{
			"workspace_id": "ws-project",
		},
	}
	got := meta.AttrScopeIDs("workspace_id")
	if len(got) != 1 || got[0] != "ws-project" {
		t.Fatalf("expected single workspace id, got %v", got)
	}
	if meta.AttrScopeIDs("tenant_id") != nil {
		t.Fatal("expected nil for undeclared attr")
	}
	var nilMeta *KeyMeta
	if nilMeta.AttrScopeIDs("workspace_id") != nil {
		t.Fatal("expected nil for nil meta")
	}
}
