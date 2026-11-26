package configsync

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Publisher schema fixtures locked at 2026-05-15 (T41). The gateway must
// remain wire-compatible with publisher's RouteConfig / PlatformConfig
// JSON output:
//
//	github.com/tokenplatform/tokenplatform-publisher/internal/types/dataplane.go
//
// If publisher renames a field, this test breaks BEFORE the broken
// payload ever lands in Redis. If gateway renames a field's JSON tag
// without updating publisher, this also breaks first — making the field
// alignment problem loud at CI time instead of silent at runtime.
//
// Each test pins a real JSON payload by hand (no struct→marshal→unmarshal
// round-trip) so any side-channel field-name drift surfaces here.

func TestPublisherSchema_RouteConfig_ProviderStrategyField(t *testing.T) {
	payload := []byte(`{
		"revision": 1700000000000000,
		"model_id": "gpt-4o",
		"providers": [
			{"provider_id": "openai", "upstream_model": "gpt-4o", "priority": 1, "weight": 100, "status": "active"}
		],
		"fallback_model": "gpt-4o-mini",
		"provider_strategy": "weight"
	}`)

	var rc RouteConfig
	if err := json.Unmarshal(payload, &rc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if rc.ProviderStrategy != "weight" {
		t.Errorf("ProviderStrategy: got %q want %q — publisher writes "+
			"`provider_strategy`; gateway tag drifted?", rc.ProviderStrategy, "weight")
	}
	if rc.ModelID != "gpt-4o" {
		t.Errorf("model_id round-trip failed: %q", rc.ModelID)
	}
	if rc.FallbackModel != "gpt-4o-mini" {
		t.Errorf("fallback_model round-trip failed: %q", rc.FallbackModel)
	}
	if len(rc.Providers) != 1 || rc.Providers[0].ProviderID != "openai" {
		t.Errorf("providers round-trip failed: %+v", rc.Providers)
	}
}

func TestPublisherSchema_RouteEntry_CapabilitiesField(t *testing.T) {
	payload := []byte(`{
		"model_id": "gpt-4o",
		"providers": [
			{
				"provider_id": "openai",
				"upstream_model": "gpt-4o",
				"priority": 1,
				"weight": 100,
				"status": "active",
				"capabilities": ["chat", "tools"]
			}
		]
	}`)

	var rc RouteConfig
	if err := json.Unmarshal(payload, &rc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(rc.Providers) != 1 {
		t.Fatalf("providers round-trip failed: %+v", rc.Providers)
	}
	want := []string{"chat", "tools"}
	if !reflect.DeepEqual(rc.Providers[0].Capabilities, want) {
		t.Errorf("Capabilities: got %+v want %+v — publisher tag `capabilities` drifted?",
			rc.Providers[0].Capabilities, want)
	}
}

func TestPublisherSchema_PlatformConfig_DefaultProviderStrategyField(t *testing.T) {
	payload := []byte(`{
		"revision": 1700000000000000,
		"platform_rpm": 10000,
		"platform_cc": 500,
		"default_provider_strategy": "latency_first",
		"default_timeout_ms": 60000,
		"stream_timeout_ms": 300000,
		"first_token_timeout_ms": 30000,
		"attempt_timeout_ms": 0,
		"max_body_size": 10485760,
		"max_fallback_depth": 3
	}`)

	var pc PlatformConfig
	if err := json.Unmarshal(payload, &pc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if pc.DefaultProviderStrategy != "latency_first" {
		t.Errorf("DefaultProviderStrategy: got %q want %q — publisher writes "+
			"`default_provider_strategy`; gateway tag drifted?", pc.DefaultProviderStrategy, "latency_first")
	}
	if pc.PlatformRPM != 10000 {
		t.Errorf("platform_rpm round-trip failed: %d", pc.PlatformRPM)
	}
	if pc.MaxFallbackDepth != 3 {
		t.Errorf("max_fallback_depth round-trip failed: %d", pc.MaxFallbackDepth)
	}
}

// T42: publisher now writes provider_budget_policies / auth / retry_budget
// alongside the existing PlatformConfig fields. The gateway has had these
// fields for a while; this test pins the wire schema so the bridge stays
// loud-on-drift instead of silently dropping the published values.
func TestPublisherSchema_PlatformConfig_ProviderBudgetPoliciesField(t *testing.T) {
	payload := []byte(`{
		"platform_rpm": 1,
		"default_provider_strategy": "weight",
		"provider_budget_policies": [
			{
				"version": 2,
				"policy_id": "rate.provider.openai.rpm",
				"policy_type": "rate",
				"control_semantic": "hard_cutoff",
				"metric": "rpm",
				"scope": "provider",
				"scope_id": "openai",
				"period_kind": "minute",
				"window": "60s",
				"limit_value": 6000
			},
			{
				"version": 2,
				"policy_id": "cc.provider_account.acct-a.lease",
				"policy_type": "concurrency",
				"control_semantic": "lease",
				"metric": "cc",
				"scope": "provider_account",
				"scope_id": "acct-a",
				"limit_value": 10
			}
		]
	}`)

	var pc PlatformConfig
	if err := json.Unmarshal(payload, &pc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(pc.ProviderBudgetPolicies) != 2 {
		t.Fatalf("ProviderBudgetPolicies: got %d entries want 2 — "+
			"publisher tag `provider_budget_policies` drifted?", len(pc.ProviderBudgetPolicies))
	}
	if pc.ProviderBudgetPolicies[0].PolicyType != "rate" ||
		pc.ProviderBudgetPolicies[0].Metric != "rpm" ||
		pc.ProviderBudgetPolicies[0].LimitValue != 6000 {
		t.Errorf("first policy round-trip failed: %+v", pc.ProviderBudgetPolicies[0])
	}
	if pc.ProviderBudgetPolicies[1].Scope != "provider_account" ||
		pc.ProviderBudgetPolicies[1].ScopeID != "acct-a" {
		t.Errorf("second policy round-trip failed: %+v", pc.ProviderBudgetPolicies[1])
	}
}

func TestPublisherSchema_PlatformConfig_AuthRuntimeConfigField(t *testing.T) {
	payload := []byte(`{
		"platform_rpm": 1,
		"default_provider_strategy": "weight",
		"auth": {
			"pre_auth_ip_rpm": 120,
			"pre_auth_ip_window_ms": 30000,
			"abuse_fail_threshold": 30,
			"abuse_window_sec": 600,
			"abuse_ban_ttl_sec": 7200,
			"idempotency_ttl_sec": 86400
		}
	}`)

	var pc PlatformConfig
	if err := json.Unmarshal(payload, &pc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if pc.Auth.IsZero() {
		t.Fatal("Auth round-tripped as zero — publisher tag `auth` drifted?")
	}
	if pc.Auth.PreAuthIPRPM != 120 {
		t.Errorf("pre_auth_ip_rpm: got %d want 120", pc.Auth.PreAuthIPRPM)
	}
	if pc.Auth.AbuseFailThreshold != 30 {
		t.Errorf("abuse_fail_threshold: got %d want 30", pc.Auth.AbuseFailThreshold)
	}
	if pc.Auth.IdempotencyTTLSec != 86400 {
		t.Errorf("idempotency_ttl_sec: got %d want 86400", pc.Auth.IdempotencyTTLSec)
	}
}

// T58: ProviderInfo.KeyStrategy folds the keypool_meta strategy into the
// provider record itself, so all provider-level config lives in one place.
// Test pins the wire tag so a publisher cutting over from
// gw:keypool_meta to writing key_strategy on the provider stays decode-
// compatible.
func TestPublisherSchema_ProviderInfo_KeyStrategyField(t *testing.T) {
	payload := []byte(`{
		"id": "openai",
		"code": "openai",
		"name": "OpenAI",
		"base_url": "https://api.openai.com",
		"auth_type": "bearer",
		"status": "active",
		"key_strategy": "weight"
	}`)

	var info ProviderInfo
	if err := json.Unmarshal(payload, &info); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if info.KeyStrategy != "weight" {
		t.Errorf("KeyStrategy: got %q want %q — publisher tag drifted?",
			info.KeyStrategy, "weight")
	}
}

// 2026-05-18 (PR-22E) removed TestPublisherSchema_KeyMeta_AllowanceBindings.
// Field is gone from the gateway side; publisher may still publish it for
// back-compat but json.Unmarshal silently ignores unknown fields. The
// BalanceGate (gw:key_balance Hash) is now the only admission contract.

// Publisher 2026-05-16 (B 方案): KeyMeta.EnforceModelWhitelist is a new
// bool toggling whether ModelPermissionChecker consults AllowedModels.
// JSON tag must match `enforce_model_whitelist`; drift makes the gateway
// silently fall back to "enforce=false" for keys that should be enforcing,
// which is a permission-leak rather than a permission-failure (worse).
func TestPublisherSchema_KeyMeta_EnforceModelWhitelist(t *testing.T) {
	payload := []byte(`{
		"key_id": "k_001",
		"key_hash": "deadbeef",
		"status": "active",
		"enforce_model_whitelist": true,
		"allowed_models": ["gpt-4o", "claude-opus-4-7"]
	}`)
	var km model.KeyMeta
	if err := json.Unmarshal(payload, &km); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !km.EnforceModelWhitelist {
		t.Fatalf("EnforceModelWhitelist: got false want true — publisher tag " +
			"`enforce_model_whitelist` drifted? gateway will silently allow all models.")
	}
	if len(km.AllowedModels) != 2 || km.AllowedModels[0] != "gpt-4o" {
		t.Errorf("AllowedModels round-trip failed: %+v", km.AllowedModels)
	}
	// Legacy data (no field) must unmarshal as false (Go zero value).
	legacy := []byte(`{"key_id":"k_002","status":"active","allowed_models":[]}`)
	var km2 model.KeyMeta
	if err := json.Unmarshal(legacy, &km2); err != nil {
		t.Fatalf("legacy unmarshal: %v", err)
	}
	if km2.EnforceModelWhitelist {
		t.Error("legacy data without enforce field must default to false (Go zero value)")
	}
}

// Publisher 2026-05-16 alignment pass: KeyMeta now carries
// ResourceBindings (the flattened static execution contract). The
// gateway reads it via auth/policy_contract.go's binding.Validate loop;
// json tag drift makes the policy evaluator silently miss bindings.
func TestPublisherSchema_KeyMeta_ResourceBindings(t *testing.T) {
	payload := []byte(`{
		"key_id": "k_001",
		"status": "active",
		"resource_bindings": [
			{
				"binding_id": "b1",
				"scope_type": "workspace",
				"scope_id": "ws_engineering",
				"metric": "amount_usd",
				"unit_kind": "micro",
				"state_semantic": "settle_only",
				"reservation_mode": "rolling",
				"period_kind": "month",
				"source_policy_id": "p.workspace.budget",
				"lineage_role": "primary"
			}
		]
	}`)

	var km model.KeyMeta
	if err := json.Unmarshal(payload, &km); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(km.ResourceBindings) != 1 {
		t.Fatalf("ResourceBindings: got %d want 1 — publisher tag `resource_bindings` drifted? "+
			"policy evaluator would skip the binding silently.", len(km.ResourceBindings))
	}
	b := km.ResourceBindings[0]
	if b.ScopeType != "workspace" || b.ScopeID != "ws_engineering" ||
		b.Metric != "amount_usd" || b.PeriodKind != "month" {
		t.Errorf("ResourceBinding round-trip failed: %+v", b)
	}
}

// Publisher 2026-05-16 alignment: gateway T59 added ResponsesAffinityEnabled
// (*bool, pointer-type to distinguish absent from false). Publisher now
// emits it; if the json tag drifts the Responses-API session pinning gate
// silently reverts to the on-by-default code path.
func TestPublisherSchema_PlatformConfig_ResponsesAffinityEnabled(t *testing.T) {
	t.Run("explicit_false", func(t *testing.T) {
		payload := []byte(`{
			"platform_rpm": 1,
			"default_provider_strategy": "weight",
			"responses_affinity_enabled": false
		}`)
		var pc PlatformConfig
		if err := json.Unmarshal(payload, &pc); err != nil {
			t.Fatal(err)
		}
		if pc.ResponsesAffinityEnabled == nil {
			t.Fatal("expected non-nil pointer for explicit false — publisher tag drifted?")
		}
		if *pc.ResponsesAffinityEnabled {
			t.Errorf("expected false, got true")
		}
		if pc.ResponsesAffinityOn() {
			t.Errorf("ResponsesAffinityOn helper returned true for explicit false")
		}
	})
	t.Run("absent_defaults_on", func(t *testing.T) {
		payload := []byte(`{"platform_rpm":1,"default_provider_strategy":"weight"}`)
		var pc PlatformConfig
		if err := json.Unmarshal(payload, &pc); err != nil {
			t.Fatal(err)
		}
		if pc.ResponsesAffinityEnabled != nil {
			t.Errorf("expected nil pointer for absent field, got %v", pc.ResponsesAffinityEnabled)
		}
		if !pc.ResponsesAffinityOn() {
			t.Errorf("absent field must resolve to ON by default")
		}
	})
}

// Publisher 2026-05-16 alignment: gateway has RoutePolicyConfig.AllowFallback
// at both per-route and platform-default level. Publisher now writes both
// shapes.
func TestPublisherSchema_RoutePolicyConfig_AllowFallback(t *testing.T) {
	t.Run("per_route_policy", func(t *testing.T) {
		payload := []byte(`{
			"model_id": "gpt-4o",
			"providers": [],
			"default_policy": {
				"preferred_providers": ["openai"],
				"allow_fallback": false
			}
		}`)
		var rc RouteConfig
		if err := json.Unmarshal(payload, &rc); err != nil {
			t.Fatal(err)
		}
		if rc.DefaultPolicy.AllowFallback == nil {
			t.Fatal("DefaultPolicy.AllowFallback nil — publisher tag drifted?")
		}
		if *rc.DefaultPolicy.AllowFallback {
			t.Errorf("expected false")
		}
	})
	t.Run("platform_default", func(t *testing.T) {
		payload := []byte(`{
			"platform_rpm": 1,
			"default_provider_strategy": "weight",
			"default_route_policy": {"allow_fallback": true}
		}`)
		var pc PlatformConfig
		if err := json.Unmarshal(payload, &pc); err != nil {
			t.Fatal(err)
		}
		if pc.DefaultRoutePolicy.AllowFallback == nil {
			t.Fatal("DefaultRoutePolicy.AllowFallback nil — publisher tag drifted?")
		}
		if !*pc.DefaultRoutePolicy.AllowFallback {
			t.Errorf("expected true")
		}
	})
}

// Publisher 2026-05-16 alignment: gateway T58/T60 — RouteConfig.AliasTarget
// marks alias models (handled by the planner as equivalence pointers).
// ModelCatalogEntry.OwnedBy now propagates through to ModelRoute for the
// /v1/models original-vendor field.
func TestPublisherSchema_RouteConfig_AliasTarget(t *testing.T) {
	payload := []byte(`{
		"model_id": "gpt-4o-latest",
		"alias_target": "gpt-4o",
		"providers": []
	}`)
	var rc RouteConfig
	if err := json.Unmarshal(payload, &rc); err != nil {
		t.Fatal(err)
	}
	if rc.AliasTarget != "gpt-4o" {
		t.Errorf("AliasTarget: got %q want gpt-4o — publisher tag drifted?", rc.AliasTarget)
	}
}

func TestPublisherSchema_PlatformConfig_RetryBudgetField(t *testing.T) {
	payload := []byte(`{
		"platform_rpm": 1,
		"default_provider_strategy": "weight",
		"retry_budget": {
			"max_keys_per_provider": 2,
			"max_providers": 3,
			"total_wall_time_ms": 5000
		}
	}`)

	var pc PlatformConfig
	if err := json.Unmarshal(payload, &pc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if pc.RetryBudget.MaxKeysPerProvider != 2 ||
		pc.RetryBudget.MaxProviders != 3 ||
		pc.RetryBudget.TotalWallTimeMs != 5000 {
		t.Errorf("retry_budget round-trip failed: %+v — publisher tag `retry_budget` drifted?",
			pc.RetryBudget)
	}
}

// PlatformConfig.Operational selects which ScopeAttrs key gateway uses
// for the 3 operational subsystems (idempotency isolation / Kafka event
// partitioning / full-detail event filtering). JSON tag drift would let
// publisher write `idempotency_attr` while gateway looks for a different
// name, silently falling back to the "tenant_id" default — making the
// caller's reconfiguration look like it just doesn't work.
func TestPublisherSchema_PlatformConfig_OperationalAttrs(t *testing.T) {
	payload := []byte(`{
		"platform_rpm": 1,
		"default_provider_strategy": "weight",
		"operational": {
			"idempotency_attr": "workspace_id",
			"kafka_partition_attr": "region_id",
			"full_detail_attr": "tenant_id"
		}
	}`)

	var pc PlatformConfig
	if err := json.Unmarshal(payload, &pc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if pc.Operational.IdempotencyAttr != "workspace_id" {
		t.Errorf("idempotency_attr: got %q want %q — publisher tag drifted?",
			pc.Operational.IdempotencyAttr, "workspace_id")
	}
	if pc.Operational.KafkaPartitionAttr != "region_id" {
		t.Errorf("kafka_partition_attr: got %q want %q — publisher tag drifted?",
			pc.Operational.KafkaPartitionAttr, "region_id")
	}
	if pc.Operational.FullDetailAttr != "tenant_id" {
		t.Errorf("full_detail_attr: got %q want %q — publisher tag drifted?",
			pc.Operational.FullDetailAttr, "tenant_id")
	}

	t.Run("absent_falls_back_to_tenant_id", func(t *testing.T) {
		empty := []byte(`{"platform_rpm":1,"default_provider_strategy":"weight"}`)
		var pc PlatformConfig
		if err := json.Unmarshal(empty, &pc); err != nil {
			t.Fatal(err)
		}
		if got := pc.Operational.IdempotencyAttrOrDefault(); got != "tenant_id" {
			t.Errorf("IdempotencyAttrOrDefault on empty: got %q want tenant_id", got)
		}
		if got := pc.Operational.KafkaPartitionAttrOrDefault(); got != "tenant_id" {
			t.Errorf("KafkaPartitionAttrOrDefault on empty: got %q want tenant_id", got)
		}
		if got := pc.Operational.FullDetailAttrOrDefault(); got != "tenant_id" {
			t.Errorf("FullDetailAttrOrDefault on empty: got %q want tenant_id", got)
		}
	})
}

// Legacy `default_strategy` JSON tag (gateway pre-T41) must NOT decode
// into the renamed fields anymore — otherwise old publisher binaries
// could keep writing `default_strategy` and gateway would silently
// accept it as DefaultProviderStrategy, masking the schema-drift bug
// this T41 commit is supposed to surface.
func TestPublisherSchema_LegacyDefaultStrategy_DoesNotDecode(t *testing.T) {
	t.Run("RouteConfig", func(t *testing.T) {
		payload := []byte(`{"model_id":"x","providers":[],"default_strategy":"weight"}`)
		var rc RouteConfig
		if err := json.Unmarshal(payload, &rc); err != nil {
			t.Fatal(err)
		}
		if rc.ProviderStrategy != "" {
			t.Errorf("legacy `default_strategy` should NOT populate ProviderStrategy "+
				"(would mask publisher↔gateway drift), got %q", rc.ProviderStrategy)
		}
	})
	t.Run("PlatformConfig", func(t *testing.T) {
		payload := []byte(`{"platform_rpm":1,"default_strategy":"latency_first"}`)
		var pc PlatformConfig
		if err := json.Unmarshal(payload, &pc); err != nil {
			t.Fatal(err)
		}
		if pc.DefaultProviderStrategy != "" {
			t.Errorf("legacy `default_strategy` should NOT populate DefaultProviderStrategy "+
				"(would mask publisher↔gateway drift), got %q", pc.DefaultProviderStrategy)
		}
	})
}
