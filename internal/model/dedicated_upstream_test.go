package model

import (
	"encoding/json"
	"testing"
	"time"
)

func TestKeyMetaUnmarshalJSON_AcceptsPublisher103DedicatedUpstreamEndpoints(t *testing.T) {
	raw := []byte(`{
		"schema_version": 2,
		"revision": 1700000000000001,
		"key_id": "client-key-dedicated-coding",
		"key_hash": "sha256:fixture-client-key-dedicated-coding",
		"alias": "coding-dedicated-client",
		"scope_attrs": {
			"tenant_id": "tenant_demo",
			"workspace_id": "workspace_coding",
			"usr.coding_plan_entitlement_id": "entitlement_demo_001"
		},
		"status": "active",
		"expires_at": 1893456000,
		"ip_whitelist": [],
		"enforce_model_whitelist": true,
		"allowed_models": [
			"glm-4.5"
		],
		"dedicated_upstream": {
			"upstream_key_id": "coding-plan-key-001",
			"provider_account_ref": "provider-account-zhipu-overseas-1",
			"ciphertext": "kms:projects/demo/locations/global/keyRings/ring/cryptoKeys/key:ciphertext",
			"ciphertext_version": 1,
			"ciphertext_sha256": "sha256:dedicated-ciphertext",
			"kms_key_id": "kms-key-coding",
			"status": "active",
			"expires_at": 1893456000,
			"updated_at": "2026-06-15T00:00:00Z",
			"fallback_allowed": false,
			"endpoints": [
				{
					"client_protocol": "anthropic",
					"provider_id": "glm-anthropic",
					"protocol_strategy": "passthrough"
				},
				{
					"client_protocol": "openai",
					"provider_id": "glm-openai",
					"protocol_strategy": "passthrough"
				}
			]
		},
		"max_tokens_per_call": 16384
	}`)

	var meta KeyMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if meta.DedicatedUpstream == nil {
		t.Fatal("DedicatedUpstream must be populated from publisher passthrough")
	}
	if got := meta.SchemaVersion; got != PolicySchemaVersion {
		t.Fatalf("schema_version = %d, want %d", got, PolicySchemaVersion)
	}
	if got := len(meta.DedicatedUpstream.Endpoints); got != 2 {
		t.Fatalf("endpoints len = %d, want 2", got)
	}
	if got := meta.DedicatedUpstream.Endpoints[0].ClientProtocol; got != "anthropic" {
		t.Fatalf("endpoints[0].client_protocol = %q, want anthropic", got)
	}
	if got := meta.DedicatedUpstream.Endpoints[0].ProviderID; got != "glm-anthropic" {
		t.Fatalf("endpoints[0].provider_id = %q, want glm-anthropic", got)
	}
	if got := meta.DedicatedUpstream.Endpoints[0].ProtocolStrategy; got != "passthrough" {
		t.Fatalf("endpoints[0].protocol_strategy = %q, want passthrough", got)
	}
	if got := meta.DedicatedUpstream.Endpoints[1].ClientProtocol; got != "openai" {
		t.Fatalf("endpoints[1].client_protocol = %q, want openai", got)
	}
	if got := meta.DedicatedUpstream.Endpoints[1].ProviderID; got != "glm-openai" {
		t.Fatalf("endpoints[1].provider_id = %q, want glm-openai", got)
	}
	if got := meta.DedicatedUpstream.Ciphertext; got != "kms:projects/demo/locations/global/keyRings/ring/cryptoKeys/key:ciphertext" {
		t.Fatalf("ciphertext = %q", got)
	}
	if got := meta.DedicatedUpstream.CiphertextVersion; got != 1 {
		t.Fatalf("ciphertext_version = %d, want 1", got)
	}
	if got := meta.DedicatedUpstream.UpdatedAt; got != "2026-06-15T00:00:00Z" {
		t.Fatalf("updated_at = %q, want publisher RFC3339 timestamp", got)
	}
	if got := meta.DedicatedUpstream.ProviderAccountRef; got != "provider-account-zhipu-overseas-1" {
		t.Fatalf("provider_account_ref = %q", got)
	}
	if meta.DedicatedUpstream.FallbackAllowed {
		t.Fatal("fallback_allowed must default false")
	}
}

func TestDedicatedUpstreamValidateRejectsUnsafeProviderAccountRef(t *testing.T) {
	tests := []struct {
		name string
		ref  func(*DedicatedUpstreamCredential) string
	}{
		{name: "invalid syntax", ref: func(*DedicatedUpstreamCredential) string { return "https://provider.example/v1" }},
		{name: "upstream key id", ref: func(c *DedicatedUpstreamCredential) string { return c.UpstreamKeyID }},
		{name: "ciphertext", ref: func(c *DedicatedUpstreamCredential) string { return c.Ciphertext }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cred := dedicatedCredentialWithStrategy(DedicatedProtocolStrategyPassthrough)
			cred.ProviderAccountRef = tt.ref(cred)
			if err := cred.Validate(time.Now()); err == nil {
				t.Fatal("unsafe provider_account_ref must fail dedicated credential validation")
			}
		})
	}
}

func TestKeyMetaUnmarshalJSON_OldKeyMetaRemainsOrdinary(t *testing.T) {
	raw := []byte(`{"schema_version":2,"key_id":"api-key-1","status":"active"}`)
	var meta KeyMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if meta.DedicatedUpstream != nil {
		t.Fatalf("legacy key_meta must not synthesize dedicated upstream: %+v", meta.DedicatedUpstream)
	}
}

func dedicatedCredentialWithStrategy(strategy string) *DedicatedUpstreamCredential {
	return &DedicatedUpstreamCredential{
		UpstreamKeyID:          "uk-1",
		Ciphertext:             "kms:local:cipher",
		CiphertextVersion:      1,
		CiphertextSHA256:       "sha256:cipher",
		KMSKeyID:               "kms-key",
		Status:                 DedicatedUpstreamStatusActive,
		ExpiresAt:              time.Now().Add(time.Hour).Unix(),
		UpdatedAt:              "2026-06-28T00:00:00Z",
		FallbackAllowedPresent: true,
		Endpoints: []DedicatedUpstreamEndpoint{{
			ClientProtocol:   "openai",
			ProviderID:       "pc_openai",
			ProtocolStrategy: strategy,
		}},
	}
}

func TestDedicatedUpstreamValidate_AcceptsExplicitChannelStrategies(t *testing.T) {
	tests := []string{
		DedicatedProtocolStrategyPassthrough,
		DedicatedProtocolStrategyResponsesToChat,
		DedicatedProtocolStrategyAnthropicToChat,
	}

	for _, strategy := range tests {
		t.Run(strategy, func(t *testing.T) {
			if err := dedicatedCredentialWithStrategy(strategy).Validate(time.Now()); err != nil {
				t.Fatalf("Validate strategy %q: %v", strategy, err)
			}
		})
	}
}

// ADR-0014 legacy retirement: "auto" / "passthrough_only" were migration-era
// values. Production keymeta was verified (2026-06-30, gw:keymeta direct scan)
// to carry only the three explicit channels, so the gateway fails closed on
// legacy, empty, and unknown values instead of guessing a default.
func TestDedicatedUpstreamValidate_RejectsLegacyEmptyAndUnknownStrategies(t *testing.T) {
	tests := []struct {
		name     string
		strategy string
	}{
		{name: "legacy auto", strategy: "auto"},
		{name: "legacy passthrough_only", strategy: "passthrough_only"},
		{name: "empty", strategy: ""},
		{name: "unknown", strategy: "bogus"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := dedicatedCredentialWithStrategy(tt.strategy).Validate(time.Now())
			if err == nil {
				t.Fatalf("Validate must fail closed for protocol_strategy %q", tt.strategy)
			}
		})
	}
}

// EndpointForClientProtocol must return the stored endpoint verbatim — the
// old behaviour synthesized "auto" for empty strategies, which masked
// misconfigured keymeta from the fail-closed Validate path.
func TestEndpointForClientProtocol_DoesNotSynthesizeDefaultStrategy(t *testing.T) {
	cred := dedicatedCredentialWithStrategy("")
	endpoint, ok := cred.EndpointForClientProtocol("openai")
	if !ok {
		t.Fatal("endpoint lookup failed")
	}
	if endpoint.ProtocolStrategy != "" {
		t.Fatalf("protocol_strategy = %q, want empty (no synthesized default)", endpoint.ProtocolStrategy)
	}
}
