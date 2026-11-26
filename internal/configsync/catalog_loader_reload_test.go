package configsync

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

// Test-Audit-Findings #41: ReloadModel / ReloadKeyPool / ReloadSecurity all
// have dedicated tests. ReloadProviders and ReloadPlatform — two of the
// most operationally impactful incremental reload paths — were uncovered.
// A regression that silently drops provider entries during a
// provider_update event, or that lets ReloadPlatform leave stale
// PlatformConfig in place, would not surface against the existing suite.

func TestReloadProviders_AddNewProvider(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())

	// Publisher adds a third provider — provider_update event would
	// invoke ReloadProviders to pick it up.
	p3, _ := json.Marshal(testOpenAIProvider("anthropic", "Anthropic", "https://api.anthropic.com"))
	redis.hset(KeyProviders, "anthropic", string(p3))

	if err := loader.ReloadProviders(context.Background(), cfg); err != nil {
		t.Fatalf("ReloadProviders: %v", err)
	}
	if _, ok := cfg.Providers["anthropic"]; !ok {
		t.Fatalf("expected new provider 'anthropic' picked up after reload, got %+v", cfg.Providers)
	}
	if cfg.Providers["anthropic"].BaseURL != "https://api.anthropic.com" {
		t.Fatalf("provider field mismatch: %+v", cfg.Providers["anthropic"])
	}
	// Pre-existing providers must survive the reload (it's a HGETALL — full
	// rebuild, but no deletion happened).
	if _, ok := cfg.Providers["openai"]; !ok {
		t.Fatal("openai provider must survive ReloadProviders")
	}
}

func TestReloadProviders_DeletedProvider_RemovedFromMap(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())

	// Publisher deletes deepseek (HDEL on gw:providers). Provider_delete
	// event triggers a full Providers reload.
	if err := redis.HDel(context.Background(), KeyProviders, "deepseek"); err != nil {
		t.Fatalf("HDel: %v", err)
	}

	if err := loader.ReloadProviders(context.Background(), cfg); err != nil {
		t.Fatalf("ReloadProviders: %v", err)
	}
	if _, ok := cfg.Providers["deepseek"]; ok {
		t.Fatal("deleted provider 'deepseek' should not survive ReloadProviders")
	}
	if _, ok := cfg.Providers["openai"]; !ok {
		t.Fatal("non-deleted providers must remain after partial-delete reload")
	}
}

func TestReloadProviders_UpdatedProvider_FieldChange(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())

	// Publisher updates openai's BaseURL (e.g. switching to a regional
	// proxy). ReloadProviders must rewrite the value, not append.
	updated, _ := json.Marshal(testOpenAIProvider("openai", "OpenAI", "https://eu.openai.com"))
	redis.hset(KeyProviders, "openai", string(updated))

	if err := loader.ReloadProviders(context.Background(), cfg); err != nil {
		t.Fatalf("ReloadProviders: %v", err)
	}
	if got := cfg.Providers["openai"].BaseURL; got != "https://eu.openai.com" {
		t.Fatalf("expected BaseURL rewrite to https://eu.openai.com, got %q", got)
	}
}

func TestReloadAllModels_RejectsFutureSchemaVersion(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())
	before := cfg.ModelCatalog["gpt-4o"]

	future, _ := json.Marshal(ModelCatalogEntry{
		ModelID:       "gpt-4o",
		SchemaVersion: ModelCatalogEntrySchemaVersion + 1,
		MaxOutput:     999999,
	})
	redis.hset(KeyModelCatalog, "gpt-4o", string(future))

	err := loader.ReloadAllModels(context.Background(), cfg)
	if !errors.Is(err, ErrFutureSchemaVersion) {
		t.Fatalf("ReloadAllModels error=%v, want ErrFutureSchemaVersion", err)
	}
	if got := cfg.ModelCatalog["gpt-4o"].MaxOutput; got != before.MaxOutput {
		t.Fatalf("future schema mutated ModelCatalog MaxOutput=%d, want unchanged %d", got, before.MaxOutput)
	}
}

func TestReloadModel_RejectsFutureSchemaVersion(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())
	before := cfg.ModelCatalog["gpt-4o"]

	future, _ := json.Marshal(ModelCatalogEntry{
		ModelID:       "gpt-4o",
		SchemaVersion: ModelCatalogEntrySchemaVersion + 1,
		MaxOutput:     999999,
	})
	redis.hset(KeyModelCatalog, "gpt-4o", string(future))

	err := loader.ReloadModel(context.Background(), cfg, "gpt-4o")
	if !errors.Is(err, ErrFutureSchemaVersion) {
		t.Fatalf("ReloadModel error=%v, want ErrFutureSchemaVersion", err)
	}
	if got := cfg.ModelCatalog["gpt-4o"].MaxOutput; got != before.MaxOutput {
		t.Fatalf("future schema mutated ModelCatalog MaxOutput=%d, want unchanged %d", got, before.MaxOutput)
	}
}

func TestReloadProviders_AcceptsAdditiveFutureProviderSchemaVersion(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())

	payload := `{
		"schema_version":999,
		"id":"openai",
		"name":"OpenAI",
		"base_url":"https://future.invalid",
		"status":"active",
		"visibility":"dedicated_only",
		"credential_source":"dedicated_upstream",
		"allowed_route_kinds":["dedicated_route"],
		"owner_scope":{"product_id":"prod_coding"},
		"unknown_optional_future_field":{"ignored":true},
		"protocol_bindings":[{
			"name":"openai-chat",
			"outbound_protocol":"openai",
			"auth_scheme":"bearer",
			"translator":"passthrough",
			"accepts":[{"protocol":"openai","capabilities":["chat"],"request_contract":"chat_completions"}]
		}],
		"default_protocol_binding":"openai-chat"
	}`
	redis.hset(KeyProviders, "openai", payload)

	if err := loader.ReloadProviders(context.Background(), cfg); err != nil {
		t.Fatalf("ReloadProviders: %v", err)
	}
	got := cfg.Providers["openai"]
	if got.BaseURL != "https://future.invalid" {
		t.Fatalf("future additive provider not loaded: BaseURL=%q", got.BaseURL)
	}
	if got.Visibility != "dedicated_only" || !got.VisibilityPresent {
		t.Fatalf("visibility not parsed: provider=%+v", got)
	}
	if got.CredentialSource != "dedicated_upstream" {
		t.Fatalf("CredentialSource=%q, want dedicated_upstream", got.CredentialSource)
	}
	if !reflect.DeepEqual(got.AllowedRouteKinds, []string{"dedicated_route"}) {
		t.Fatalf("AllowedRouteKinds=%v, want [dedicated_route]", got.AllowedRouteKinds)
	}
	if got.OwnerScope == nil || got.OwnerScope.ProductID != "prod_coding" {
		t.Fatalf("OwnerScope=%+v, want product_id prod_coding", got.OwnerScope)
	}
}

func TestReloadProviders_LegacyProviderDefaultsIsolationFields(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())

	if err := loader.ReloadProviders(context.Background(), cfg); err != nil {
		t.Fatalf("ReloadProviders: %v", err)
	}
	got := cfg.Providers["openai"]
	if got.VisibilityPresent {
		t.Fatal("VisibilityPresent=true, want false for legacy provider without visibility")
	}
	if got.Visibility != "product_route" {
		t.Fatalf("Visibility=%q, want product_route default", got.Visibility)
	}
	if !reflect.DeepEqual(got.AllowedRouteKinds, []string{"model_route", "product_route"}) {
		t.Fatalf("AllowedRouteKinds=%v, want default model/product route kinds", got.AllowedRouteKinds)
	}
	if got.OwnerScope != nil {
		t.Fatalf("OwnerScope=%+v, want nil default", got.OwnerScope)
	}
}

func TestReloadPlatform_PicksUpNewConfig(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())

	// Publisher rewrites the platform config string. ReloadPlatform
	// must swap cfg.Platform with the new value — even when fields
	// change semantics (e.g. lowered RPM).
	newPlatform, _ := json.Marshal(PlatformConfig{
		PlatformRPM:    99999,
		PlatformCC:     1234,
		DefaultTimeout: 12345,
		StreamTimeout:  67890,
		MaxBodySize:    4096,
	})
	redis.sset(KeyPlatformConfig, string(newPlatform))

	if err := loader.ReloadPlatform(context.Background(), cfg); err != nil {
		t.Fatalf("ReloadPlatform: %v", err)
	}
	if cfg.Platform.PlatformRPM != 99999 || cfg.Platform.PlatformCC != 1234 {
		t.Fatalf("ReloadPlatform did not swap config: %+v", cfg.Platform)
	}
	if cfg.Platform.DefaultTimeout != 12345 {
		t.Fatalf("DefaultTimeout not updated: %d", cfg.Platform.DefaultTimeout)
	}
}

func TestReloadPlatform_AbsentKey_RetainsExistingConfig(t *testing.T) {
	// platform_update events arrive even when the key was transiently
	// missing (loadString returns nil, no err). Verify the reload doesn't
	// nil-out the in-memory config — operators rely on the gateway
	// running on the last-known-good Platform until publisher restores
	// the key.
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())
	originalRPM := cfg.Platform.PlatformRPM

	// Drop the platform key from Redis.
	redis.mu.Lock()
	delete(redis.data, KeyPlatformConfig)
	redis.mu.Unlock()

	if err := loader.ReloadPlatform(context.Background(), cfg); err != nil {
		// Tolerated: implementations may either error or no-op. Either way
		// the in-memory config should not be silently nil-ed.
		_ = err
	}
	if cfg.Platform == nil || cfg.Platform.PlatformRPM != originalRPM {
		t.Fatalf("ReloadPlatform must not wipe in-memory config on missing key; got Platform=%+v", cfg.Platform)
	}
}
