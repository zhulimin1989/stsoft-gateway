package configsync

import (
	"encoding/json"
	"testing"
)

// Wave A (2026-05-22) — every gateway-read config domain must carry a
// SchemaVersion field so future schema changes can be version-routed by
// reader code (cf. event-system-master-design.md §13.3.3 forward-compat
// pattern, currently event-side only). Without this field readers have
// no way to detect which schema variant a Redis payload belongs to and
// fall back gracefully across rolling upgrades.
//
// KeyMeta already has SchemaVersion (currently 2 via PolicySchemaVersion).
// The other seven configsync types lacked it — this file pins the
// contract that they all do now.
//
// Each domain:
//   1. Field exists, assignable
//   2. omitempty: zero stays off the wire (backward-compat: old
//      publisher writes that don't set SchemaVersion produce identical
//      wire bytes)
//   3. Round-trip preserves the value
//   4. Old wire (no schema_version field) decodes cleanly with
//      SchemaVersion = 0 — readers can then interpret 0 as "v0
//      historical" and apply forward-compat defaults

func TestConfigDomain_SchemaVersionConstants(t *testing.T) {
	cases := []struct {
		name   string
		actual int
	}{
		{"ModelCatalogEntry", ModelCatalogEntrySchemaVersion},
		{"RouteConfig", RouteConfigSchemaVersion},
		{"ProviderInfo", ProviderInfoSchemaVersion},
		{"KeyPoolMeta", KeyPoolMetaSchemaVersion},
		{"KeyPoolEntry", KeyPoolEntrySchemaVersion},
		{"PlatformConfig", PlatformConfigSchemaVersion},
		{"SecurityPolicy", SecurityPolicySchemaVersion},
	}
	for _, tc := range cases {
		if tc.actual < 1 {
			t.Errorf("%s SchemaVersion const must be >= 1; got %d", tc.name, tc.actual)
		}
	}
}

func TestModelCatalogEntry_SchemaVersion(t *testing.T) {
	checkSchemaVersionContract(t, "ModelCatalogEntry",
		func(v int) any { return ModelCatalogEntry{ModelID: "m", SchemaVersion: v} },
		func(b []byte) (int, error) {
			var e ModelCatalogEntry
			if err := json.Unmarshal(b, &e); err != nil {
				return 0, err
			}
			return e.SchemaVersion, nil
		},
		`{"model_id":"m","display_name":"X","context_window":4096}`,
	)
}

func TestRouteConfig_SchemaVersion(t *testing.T) {
	checkSchemaVersionContract(t, "RouteConfig",
		func(v int) any { return RouteConfig{ModelID: "m", SchemaVersion: v} },
		func(b []byte) (int, error) {
			var e RouteConfig
			if err := json.Unmarshal(b, &e); err != nil {
				return 0, err
			}
			return e.SchemaVersion, nil
		},
		`{"model_id":"m","providers":[]}`,
	)
}

func TestProviderInfo_SchemaVersion(t *testing.T) {
	checkSchemaVersionContract(t, "ProviderInfo",
		func(v int) any { return ProviderInfo{ID: "p", SchemaVersion: v} },
		func(b []byte) (int, error) {
			var e ProviderInfo
			if err := json.Unmarshal(b, &e); err != nil {
				return 0, err
			}
			return e.SchemaVersion, nil
		},
		`{"id":"p","protocol_bindings":[{"name":"openai-chat","accepts":[{"protocol":"openai","capabilities":["chat"],"request_contract":"chat_completions"}],"outbound_protocol":"openai","auth_scheme":"bearer"}]}`,
	)
}

func TestKeyPoolMeta_SchemaVersion(t *testing.T) {
	checkSchemaVersionContract(t, "KeyPoolMeta",
		func(v int) any { return KeyPoolMeta{ProviderID: "p", SchemaVersion: v} },
		func(b []byte) (int, error) {
			var e KeyPoolMeta
			if err := json.Unmarshal(b, &e); err != nil {
				return 0, err
			}
			return e.SchemaVersion, nil
		},
		`{"provider_id":"p","strategy":"priority"}`,
	)
}

func TestKeyPoolEntry_SchemaVersion(t *testing.T) {
	checkSchemaVersionContract(t, "KeyPoolEntry",
		func(v int) any { return KeyPoolEntry{KeyID: "k", SchemaVersion: v} },
		func(b []byte) (int, error) {
			var e KeyPoolEntry
			if err := json.Unmarshal(b, &e); err != nil {
				return 0, err
			}
			return e.SchemaVersion, nil
		},
		`{"key_id":"k","priority":1,"status":"enabled"}`,
	)
}

func TestPlatformConfig_SchemaVersion(t *testing.T) {
	checkSchemaVersionContract(t, "PlatformConfig",
		func(v int) any { return PlatformConfig{PlatformRPM: 100, SchemaVersion: v} },
		func(b []byte) (int, error) {
			var e PlatformConfig
			if err := json.Unmarshal(b, &e); err != nil {
				return 0, err
			}
			return e.SchemaVersion, nil
		},
		`{"platform_rpm":100,"platform_cc":50}`,
	)
}

func TestSecurityPolicy_SchemaVersion(t *testing.T) {
	checkSchemaVersionContract(t, "SecurityPolicy",
		func(v int) any {
			return SecurityPolicy{RevokedKeys: []string{}, BlockedIPs: []string{}, SchemaVersion: v}
		},
		func(b []byte) (int, error) {
			var e SecurityPolicy
			if err := json.Unmarshal(b, &e); err != nil {
				return 0, err
			}
			return e.SchemaVersion, nil
		},
		`{"revoked_keys":[],"blocked_ips":[],"updated_at":0}`,
	)
}

// SecurityPolicy was the one domain that lacked BOTH SchemaVersion and
// Revision — adding Revision in the same pass so it can participate in
// the same upgrade-order matrix as every other config domain.
func TestSecurityPolicy_HasRevision(t *testing.T) {
	p := SecurityPolicy{Revision: 7}
	if p.Revision != 7 {
		t.Fatalf("Revision field not assignable on SecurityPolicy")
	}
	bs, err := json.Marshal(SecurityPolicy{RevokedKeys: []string{}, BlockedIPs: []string{}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(bs, &raw); err != nil {
		t.Fatalf("unmarshal map: %v", err)
	}
	if _, present := raw["revision"]; present {
		t.Errorf("zero Revision must be omitempty on SecurityPolicy; wire: %s", string(bs))
	}
}

// checkSchemaVersionContract pins the 4-part contract per domain.
//
//	build(v):    construct an instance with SchemaVersion = v
//	decodeVer:   round-trip decoder returning the SchemaVersion field
//	oldWire:     a JSON payload missing the schema_version key (old
//	             publisher behavior)
func checkSchemaVersionContract(
	t *testing.T,
	domain string,
	build func(int) any,
	decodeVer func([]byte) (int, error),
	oldWire string,
) {
	t.Helper()

	// (1) Field is present and assignable — type checks compile-time.
	zero := build(0)

	// (2) omitempty: zero value must NOT appear on wire.
	bsZero, err := json.Marshal(zero)
	if err != nil {
		t.Fatalf("%s marshal zero: %v", domain, err)
	}
	var raw map[string]any
	if err := json.Unmarshal(bsZero, &raw); err != nil {
		t.Fatalf("%s unmarshal map: %v", domain, err)
	}
	if _, present := raw["schema_version"]; present {
		t.Errorf("%s: zero SchemaVersion must be omitempty; wire: %s", domain, string(bsZero))
	}

	// (3) Round-trip preserves a non-zero value.
	bsOne, err := json.Marshal(build(7))
	if err != nil {
		t.Fatalf("%s marshal 7: %v", domain, err)
	}
	got, err := decodeVer(bsOne)
	if err != nil {
		t.Fatalf("%s round-trip decode: %v", domain, err)
	}
	if got != 7 {
		t.Errorf("%s round-trip lost SchemaVersion; got %d want 7", domain, got)
	}

	// (4) Old wire without schema_version decodes cleanly to zero.
	got0, err := decodeVer([]byte(oldWire))
	if err != nil {
		t.Errorf("%s old-wire decode failed (backward-compat broken): %v", domain, err)
	}
	if got0 != 0 {
		t.Errorf("%s old wire should give SchemaVersion=0 (v0 historical); got %d", domain, got0)
	}
}
