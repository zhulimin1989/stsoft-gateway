package configsync

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func mustProviderJSON(t *testing.T, p ProviderInfo) string {
	t.Helper()
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal provider: %v", err)
	}
	return string(data)
}

func providerWithBridgePolicyRejectAndValidBinding(id string) ProviderInfo {
	valid := testOpenAIProvider(id, "Mixed", "https://api.mixed.example")
	invalidBridge := ProtocolBinding{
		Name:             "anthropic-to-openai-without-bridge",
		OutboundProtocol: "openai",
		PathPrefix:       "/v1",
		AuthScheme:       "bearer",
		TranslatorKey:    "standard_to_openai",
		Accepts: []BindingAccept{{
			Protocol:        "anthropic",
			Capabilities:    []string{"chat"},
			RequestContract: "anthropic_messages",
		}},
	}
	valid.ProtocolBindings = []ProtocolBinding{invalidBridge, valid.ProtocolBindings[0]}
	valid.DefaultProtocolBinding = invalidBridge.Name
	return valid
}

func providerWithOnlyBridgePolicyReject(id string) ProviderInfo {
	p := providerWithBridgePolicyRejectAndValidBinding(id)
	p.ProtocolBindings = p.ProtocolBindings[:1]
	p.DefaultProtocolBinding = p.ProtocolBindings[0].Name
	return p
}

// providerWithUnexpressibleBindingAndValidBinding reproduces the real-world
// publisher artifact from the ADR-0016 blast-radius experiment: an
// anthropic+passthrough binding pointed at the glm_coding endpoint. Every
// field is a known enum, but the binding can never execute.
//
// Prune-reason history: pre-G4 the reject fired as outbound_cannot_express
// ((glm_coding, chat, anthropic_messages) had no PathTemplate). G4 P1
// load normalization rewrites glm_coding→openai first, which makes the
// tuple expressible ((openai, chat, anthropic_messages) is the bridge
// landing row) — so the same artifact now prunes one gate later, as
// cross_protocol_bridge_required (anthropic→openai without an explicit
// bridge). The OUTCOME is identical: binding pruned, provider kept.
func providerWithUnexpressibleBindingAndValidBinding(id string) ProviderInfo {
	valid := testOpenAIProvider(id, "Mixed", "https://api.mixed.example")
	unexpressible := ProtocolBinding{
		Name:             "anthropic-passthrough-at-glm-coding",
		OutboundProtocol: "glm_coding",
		PathPrefix:       "/api/anthropic",
		AuthScheme:       "bearer",
		TranslatorKey:    "passthrough",
		Accepts: []BindingAccept{{
			Protocol:        "anthropic",
			Capabilities:    []string{"chat"},
			RequestContract: "anthropic_messages",
		}},
	}
	valid.ProtocolBindings = []ProtocolBinding{unexpressible, valid.ProtocolBindings[0]}
	valid.DefaultProtocolBinding = unexpressible.Name
	return valid
}

func TestLoadProviders_UnexpressibleBindingSkipsBindingNotProvider(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	redis.hset(KeyProviders, "glm-mixed", mustProviderJSON(t, providerWithUnexpressibleBindingAndValidBinding("glm-mixed")))
	loader := NewConfigLoader(redis)

	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	got, ok := cfg.Providers["glm-mixed"]
	if !ok {
		t.Fatal("provider with one unexpressible binding and one valid binding must remain loaded")
	}
	if len(got.ProtocolBindings) != 1 || got.ProtocolBindings[0].Name != "openai-chat" {
		t.Fatalf("loaded bindings=%+v, want only openai-chat", got.ProtocolBindings)
	}
	if got.DefaultProtocolBinding != "" {
		t.Fatalf("default_protocol_binding=%q, want cleared after referenced binding was pruned", got.DefaultProtocolBinding)
	}
}

func TestLoadSingleProvider_UnexpressibleBindingSkipsBindingNotProvider(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	redis.hset(KeyProviders, "glm-mixed", mustProviderJSON(t, providerWithUnexpressibleBindingAndValidBinding("glm-mixed")))
	loader := NewConfigLoader(redis)

	got, ok, err := loader.LoadSingleProvider(context.Background(), "glm-mixed")
	if err != nil {
		t.Fatalf("LoadSingleProvider: %v", err)
	}
	if !ok {
		t.Fatal("provider with a valid remaining binding must be returned")
	}
	if len(got.ProtocolBindings) != 1 || got.ProtocolBindings[0].Name != "openai-chat" {
		t.Fatalf("loaded bindings=%+v, want only openai-chat", got.ProtocolBindings)
	}
	if got.DefaultProtocolBinding != "" {
		t.Fatalf("default_protocol_binding=%q, want cleared after referenced binding was pruned", got.DefaultProtocolBinding)
	}
}

func TestValidateProviderProtocolBindingsRegistryForLoad_AllUnexpressiblePrunedReturnsProviderError(t *testing.T) {
	p := providerWithUnexpressibleBindingAndValidBinding("all-unexpressible")
	p.ProtocolBindings = p.ProtocolBindings[:1]
	p.DefaultProtocolBinding = p.ProtocolBindings[0].Name

	_, skipped, err := ValidateProviderProtocolBindingsRegistryForLoad(p)
	if err == nil {
		t.Fatal("expected provider-level error when every binding is pruned")
	}
	if skipped != 1 {
		t.Fatalf("skipped=%d, want 1", skipped)
	}
	msg := err.Error()
	// cross_protocol_bridge_required (not outbound_cannot_express) since G4
	// P1 — see the providerWithUnexpressibleBindingAndValidBinding comment.
	// The outbound_cannot_express tier itself stays locked by
	// TestValidateProviderProtocolBindingsRegistryForLoad_NonChatUnexpressiblePrunesBindingOnly.
	for _, want := range []string{"all-unexpressible", "anthropic-passthrough-at-glm-coding", "cross_protocol_bridge_required"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q must contain %q", msg, want)
		}
	}
}

// A non-chat unexpressible tuple proves the prune fires on the PathTemplate
// miss itself, not via bridge policy (BridgeRejectReason is silent for
// capability != chat with no bridge declared).
func TestValidateProviderProtocolBindingsRegistryForLoad_NonChatUnexpressiblePrunesBindingOnly(t *testing.T) {
	p := testOpenAIProvider("glm-count", "GLM", "https://api.glm.example")
	unexpressible := ProtocolBinding{
		Name:             "glm-count-tokens",
		OutboundProtocol: "glm",
		PathPrefix:       "/v1",
		AuthScheme:       "bearer",
		TranslatorKey:    "passthrough",
		Accepts: []BindingAccept{{
			Protocol:        "anthropic",
			Capabilities:    []string{"count_tokens"},
			RequestContract: "anthropic_count_tokens",
		}},
	}
	p.ProtocolBindings = append([]ProtocolBinding{unexpressible}, p.ProtocolBindings...)

	got, skipped, err := ValidateProviderProtocolBindingsRegistryForLoad(p)
	if err != nil {
		t.Fatalf("ValidateProviderProtocolBindingsRegistryForLoad: %v", err)
	}
	if skipped != 1 {
		t.Fatalf("skipped=%d, want 1", skipped)
	}
	if len(got.ProtocolBindings) != 1 || got.ProtocolBindings[0].Name != "openai-chat" {
		t.Fatalf("loaded bindings=%+v, want only openai-chat", got.ProtocolBindings)
	}
	if got.DefaultProtocolBinding != "openai-chat" {
		t.Fatalf("default_protocol_binding=%q, want openai-chat kept (pruned binding was not the default)", got.DefaultProtocolBinding)
	}
}

func TestLoadProviders_BridgePolicyFailureSkipsBindingNotProvider(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	redis.hset(KeyProviders, "mixed", mustProviderJSON(t, providerWithBridgePolicyRejectAndValidBinding("mixed")))
	loader := NewConfigLoader(redis)

	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	got, ok := cfg.Providers["mixed"]
	if !ok {
		t.Fatal("provider with one bridge-policy-invalid binding and one valid binding must remain loaded")
	}
	if len(got.ProtocolBindings) != 1 || got.ProtocolBindings[0].Name != "openai-chat" {
		t.Fatalf("loaded bindings=%+v, want only openai-chat", got.ProtocolBindings)
	}
	if got.DefaultProtocolBinding != "" {
		t.Fatalf("default_protocol_binding=%q, want cleared after referenced binding was skipped", got.DefaultProtocolBinding)
	}
}

func TestValidateProviderProtocolBindingsRegistryForLoad_AllBindingsPrunedReturnsProviderError(t *testing.T) {
	p := providerWithOnlyBridgePolicyReject("all-pruned")

	_, skipped, err := ValidateProviderProtocolBindingsRegistryForLoad(p)
	if err == nil {
		t.Fatal("expected provider-level error when bridge policy prunes every binding")
	}
	if skipped != 1 {
		t.Fatalf("skipped=%d, want 1", skipped)
	}
	msg := err.Error()
	for _, want := range []string{"all-pruned", "anthropic-to-openai-without-bridge", "cross_protocol_bridge_required"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q must contain %q", msg, want)
		}
	}
}

func TestLoadProviders_AllBindingsPrunedSkipsProvider(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	redis.hset(KeyProviders, "all-pruned", mustProviderJSON(t, providerWithOnlyBridgePolicyReject("all-pruned")))
	loader := NewConfigLoader(redis)

	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	if _, ok := cfg.Providers["all-pruned"]; ok {
		t.Fatalf("provider with only bridge-policy-invalid bindings must be skipped: %+v", cfg.Providers["all-pruned"])
	}
	if _, ok := cfg.Providers["openai"]; !ok {
		t.Fatal("healthy provider must remain loaded when sibling provider is pruned")
	}
}

func TestLoadProviders_BridgeTranslatorMismatchSkipsBindingNotProvider(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	p := providerWithBridgePolicyRejectAndValidBinding("mixed-translator")
	p.ProtocolBindings[0].Bridge = "anthropic_to_openai_chat"
	p.ProtocolBindings[0].TranslatorKey = "passthrough"
	redis.hset(KeyProviders, "mixed-translator", mustProviderJSON(t, p))
	loader := NewConfigLoader(redis)

	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	got, ok := cfg.Providers["mixed-translator"]
	if !ok {
		t.Fatal("provider with bridge/translator mismatch on one binding must remain loaded")
	}
	if len(got.ProtocolBindings) != 1 || got.ProtocolBindings[0].Name != "openai-chat" {
		t.Fatalf("loaded bindings=%+v, want only openai-chat", got.ProtocolBindings)
	}
	if got.DefaultProtocolBinding != "" {
		t.Fatalf("default_protocol_binding=%q, want cleared after referenced binding was skipped", got.DefaultProtocolBinding)
	}
}

func TestLoadProviders_StructuralFailureStillSkipsProvider(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	p := providerWithBridgePolicyRejectAndValidBinding("bad-structure")
	p.ProtocolBindings[0].OutboundProtocol = "not_a_protocol"
	redis.hset(KeyProviders, "bad-structure", mustProviderJSON(t, p))
	loader := NewConfigLoader(redis)

	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	if _, ok := cfg.Providers["bad-structure"]; ok {
		t.Fatalf("provider with structural protocol_bindings failure must still be skipped: %+v", cfg.Providers["bad-structure"])
	}
}

func TestLoadSingleProvider_AllBindingsPrunedReturnsNotFound(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	redis.hset(KeyProviders, "all-pruned", mustProviderJSON(t, providerWithOnlyBridgePolicyReject("all-pruned")))
	loader := NewConfigLoader(redis)

	got, ok, err := loader.LoadSingleProvider(context.Background(), "all-pruned")
	if err != nil {
		t.Fatalf("LoadSingleProvider should treat all-pruned provider as unavailable, not transport-failed: %v", err)
	}
	if ok {
		t.Fatalf("all-pruned provider must not be returned: %+v", got)
	}
}

func TestLoadSingleProvider_BridgePolicyFailureSkipsBindingNotProvider(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	redis.hset(KeyProviders, "mixed", mustProviderJSON(t, providerWithBridgePolicyRejectAndValidBinding("mixed")))
	loader := NewConfigLoader(redis)

	got, ok, err := loader.LoadSingleProvider(context.Background(), "mixed")
	if err != nil {
		t.Fatalf("LoadSingleProvider: %v", err)
	}
	if !ok {
		t.Fatal("provider with a valid remaining binding must be returned")
	}
	if len(got.ProtocolBindings) != 1 || got.ProtocolBindings[0].Name != "openai-chat" {
		t.Fatalf("loaded bindings=%+v, want only openai-chat", got.ProtocolBindings)
	}
	if got.DefaultProtocolBinding != "" {
		t.Fatalf("default_protocol_binding=%q, want cleared after referenced binding was skipped", got.DefaultProtocolBinding)
	}
}

func TestLoadSingleProvider_StructuralFailureStillRejectsProvider(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	p := providerWithBridgePolicyRejectAndValidBinding("bad-structure")
	p.ProtocolBindings[0].OutboundProtocol = "not_a_protocol"
	redis.hset(KeyProviders, "bad-structure", mustProviderJSON(t, p))
	loader := NewConfigLoader(redis)

	_, ok, err := loader.LoadSingleProvider(context.Background(), "bad-structure")
	if err == nil {
		t.Fatal("expected structural protocol_bindings failure")
	}
	if ok {
		t.Fatal("structurally invalid provider must not be returned")
	}
}
