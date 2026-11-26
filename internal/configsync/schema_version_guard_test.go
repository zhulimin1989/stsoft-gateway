package configsync

import (
	"encoding/json"
	"errors"
	"testing"
)

// Wave B (2026-05-22) — version guard on reader side.
//
// Background: gateway commit 362fe1e gave 7 configsync types a
// SchemaVersion field, and publisher commit e78d49e started filling
// it on the wire (current values all = 1 except KeyMeta=2). With user
// committing to a lockstep policy ("publisher 升 v2 网关也升 v2"), the
// reader doesn't need to support dual-version decoding — it just needs
// to refuse to silently misinterpret a future version it can't
// possibly understand.
//
// This file pins the guard:
//   - payload SchemaVersion ≤ supported  → accept (covers v0 historical
//     data + current version)
//   - payload SchemaVersion >  supported → strict domains reject + log warn
//     + skip entry; ProviderInfo additive future payloads accept after JSON
//     decode succeeds because optional fields must be forward-compatible.

func TestGuardSchemaVersion_AcceptsZeroAndCurrent(t *testing.T) {
	cases := []struct {
		payload, current int
	}{
		{0, 1}, // legacy v0 wire (publisher hasn't been upgraded yet)
		{0, 2},
		{1, 1}, // current
		{1, 2}, // legacy-but-known
		{2, 2},
	}
	for _, tc := range cases {
		if err := GuardSchemaVersion(tc.payload, tc.current); err != nil {
			t.Errorf("payload=%d current=%d: expected accept (nil), got %v",
				tc.payload, tc.current, err)
		}
	}
}

func TestGuardSchemaVersion_RejectsFutureForStrictDomains(t *testing.T) {
	cases := []struct {
		payload, current int
	}{
		{2, 1},
		{3, 1},
		{999, 1},
		{2, 1},
	}
	for _, tc := range cases {
		err := GuardSchemaVersion(tc.payload, tc.current)
		if err == nil {
			t.Errorf("payload=%d current=%d: expected reject, got nil", tc.payload, tc.current)
		}
		if !errors.Is(err, ErrFutureSchemaVersion) {
			t.Errorf("payload=%d current=%d: expected ErrFutureSchemaVersion sentinel, got %v",
				tc.payload, tc.current, err)
		}
	}
}

func TestGuardProviderInfoSchemaVersion_AcceptsAdditiveFuture(t *testing.T) {
	cases := []struct {
		payload, current int
	}{
		{2, 1},
		{3, 1},
		{999, 1},
	}
	for _, tc := range cases {
		if err := GuardProviderInfoSchemaVersion(tc.payload, tc.current); err != nil {
			t.Errorf("payload=%d current=%d: expected additive ProviderInfo future schema accept, got %v",
				tc.payload, tc.current, err)
		}
	}
}

// BuildModelCatalog level: future-version entry must be dropped so the
// gateway doesn't silently interpret unknown wire as v1. Other entries
// still load normally — degradation is per-entry, not whole-domain.
func TestBuildModelCatalog_FutureSchemaVersionEntry_Dropped(t *testing.T) {
	redis := newMockHashRedis()

	// One legitimate v1 entry
	good, _ := json.Marshal(ModelCatalogEntry{
		SchemaVersion: ModelCatalogEntrySchemaVersion,
		ModelID:       "gpt-4o",
		DisplayName:   "GPT-4o",
		ContextWindow: 128000,
	})
	redis.hset(KeyModelCatalog, "gpt-4o", string(good))

	// One entry from a future publisher — gateway should refuse to load it.
	future, _ := json.Marshal(ModelCatalogEntry{
		SchemaVersion: 999,
		ModelID:       "future-model",
		DisplayName:   "Future",
		ContextWindow: 256000,
	})
	redis.hset(KeyModelCatalog, "future-model", string(future))

	loader := NewConfigLoader(redis)
	cfg, err := loader.LoadAll(t.Context())
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}

	if _, ok := cfg.ModelCatalog["gpt-4o"]; !ok {
		t.Error("v1 entry should still load")
	}
	if _, ok := cfg.ModelCatalog["future-model"]; ok {
		t.Error("future-version entry must NOT load — gateway cannot interpret unknown schema")
	}
}
