package configsync

import (
	"encoding/json"
	"testing"
)

// Phase 0 (2026-05-22) — KeyPoolEntry was the only configsync object
// lacking a per-entry Revision field. schema-evolution-audit P1-4
// flagged this as "stale-skip can't address per-key updates" — all
// sibling types (ModelCatalogEntry / RouteConfig / ProviderInfo /
// KeyPoolMeta / PlatformConfig) carry int64 Revision already.
//
// This file pins the contract:
//   1. Revision is present on the struct.
//   2. omitempty: zero value MUST NOT appear on the wire (forward-compat
//      so old publisher writes that don't set Revision still produce
//      the same wire bytes).
//   3. Round-trip stable: serialize → deserialize preserves the value.
//   4. Backward-compat read: old wire without revision field unmarshals
//      cleanly with Revision=0 (no error, no panic).
//
// Stale-skip behavior is a separate follow-up task — adding the field
// is a strict prerequisite. This test does NOT yet pin stale-skip
// semantics.

func TestKeyPoolEntry_Revision_FieldExists(t *testing.T) {
	e := KeyPoolEntry{Revision: 42}
	if e.Revision != 42 {
		t.Fatalf("Revision field not present or not assignable; got %d", e.Revision)
	}
}

func TestKeyPoolEntry_Revision_OmitemptyWhenZero(t *testing.T) {
	e := KeyPoolEntry{
		KeyID:    "k1",
		Priority: 1,
		Weight:   1,
		Status:   "enabled",
		// Revision intentionally left as zero value
	}
	bs, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(bs, &raw); err != nil {
		t.Fatalf("Unmarshal to map: %v", err)
	}
	if _, present := raw["revision"]; present {
		t.Errorf("zero Revision must be omitempty (forward-compat with old publisher); wire: %s", string(bs))
	}
}

func TestKeyPoolEntry_Revision_RoundTripStable(t *testing.T) {
	original := KeyPoolEntry{
		KeyID:    "k2",
		Alias:    "test",
		Priority: 5,
		Weight:   10,
		Status:   "enabled",
		Revision: 12345678,
	}
	bs, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var decoded KeyPoolEntry
	if err := json.Unmarshal(bs, &decoded); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if decoded.Revision != original.Revision {
		t.Errorf("Revision round-trip lost value; got %d want %d", decoded.Revision, original.Revision)
	}
}

func TestKeyPoolEntry_Revision_BackwardCompatRead(t *testing.T) {
	// Old publisher payload — no revision field at all. Must decode
	// cleanly with Revision=0; that's how the schema upgrade rolls out
	// (gateway upgrades first, then publisher starts writing the field).
	oldWire := `{
		"key_id": "k3",
		"alias": "legacy",
		"priority": 2,
		"weight": 1,
		"status": "enabled"
	}`
	var e KeyPoolEntry
	if err := json.Unmarshal([]byte(oldWire), &e); err != nil {
		t.Fatalf("backward-compat unmarshal failed: %v", err)
	}
	if e.KeyID != "k3" {
		t.Errorf("KeyID mismatch: got %q", e.KeyID)
	}
	if e.Revision != 0 {
		t.Errorf("missing-field decode should give zero value; got %d", e.Revision)
	}
}
