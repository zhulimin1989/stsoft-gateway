// Command local-seed writes a minimal gateway config into Redis suitable
// for local single-binary reproduction of SDK-vs-gateway issues. Pairs
// with scripts/local/repro/ scripts to bring up gateway + mockllm + run
// real SDK/CLI-shaped requests (claude, codex, embeddings) against
// the gateway in ~5 minutes.
//
// Not a replacement for tokenplatform-gateway-conformance/setup/seed_redis.py
// (which seeds the full multi-vendor matrix). This seeder is purpose-built
// for fast bug repro: ONE provider (mockllm), chat + embedding models, ONE tenant key.
package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/redis/go-redis/v9"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

func main() {
	redisAddr := flag.String("redis", envOr("REDIS_ADDR", "127.0.0.1:6379"), "redis address")
	hmacSecret := flag.String("hmac", envOr("GATEWAY_HMAC_SECRET", "your-hmac-secret-change-me"), "HMAC secret matching gateway config")
	upstreamURL := flag.String("upstream", envOr("REPRO_UPSTREAM_URL", "http://127.0.0.1:9999"), "mockllm/upstream URL")
	apiKey := flag.String("api-key", envOr("REPRO_API_KEY", "tk-test-001"), "client tenant API key (plaintext, gets HMAC'd into gw:keymeta)")
	// withRateLimit attaches an example rate-limit Policies array to the
	// seeded KeyMeta. Default off because the local-seed audience is
	// SDK-vs-gateway bug repro (claude / codex CLIs) where rate limiting
	// would interfere with what's actually being tested. Operators who
	// want to exercise the RPM/TPM admission path should pass
	// `-with-rate-limit` and observe the 429 / tpm_exceeded behavior
	// described in cmd/gateway/wire_auth_ratelimit_test.go.
	withRateLimit := flag.Bool("with-rate-limit", false, "attach example RPM=60 / TPM=200000 policies to the seeded KeyMeta")
	flag.Parse()

	ctx := context.Background()
	rdb := redis.NewClient(&redis.Options{Addr: *redisAddr})
	defer rdb.Close()
	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Fatalf("redis ping: %v (is redis running at %s?)", err, *redisAddr)
	}

	// 1. Provider — single mockllm-pointed OpenAI-compatible provider.
	// Each inbound CLI/API surface gets an explicit binding; do not rely on
	// default_protocol_binding to cross protocols.
	provider := localSeedProvider(*upstreamURL)
	must(rdb.HSet(ctx, configsync.KeyProviders, "openai", mustJSON(provider)).Err())

	// 2. Model catalog — chat entries cover Anthropic, OpenAI, and Responses
	//    inbound test paths; the embedding entry covers Dify-style
	//    OpenAI-compatible embeddings calls.
	models := []configsync.ModelCatalogEntry{
		{ModelID: "claude-opus-4-7", DisplayName: "Claude Opus 4.7", Capabilities: []string{"chat"}, ContextWindow: 200000, MaxOutput: 4096, OwnedBy: "anthropic"},
		{ModelID: "gpt-4o", DisplayName: "GPT-4o", Capabilities: []string{"chat"}, ContextWindow: 128000, MaxOutput: 4096, OwnedBy: "openai"},
		{ModelID: "text-embedding-3-small", DisplayName: "Text Embedding 3 Small", Capabilities: []string{"embeddings"}, ContextWindow: 8192, OwnedBy: "openai"},
	}
	for _, m := range models {
		must(rdb.HSet(ctx, configsync.KeyModelCatalog, m.ModelID, mustJSON(m)).Err())
	}

	// 3. Routes — both models route to the openai/mockllm provider.
	//    claude-opus-4-7 → upstream_model=gpt-4o forces the
	//    Anthropic→OpenAI translation path (which is where the
	//    today's Claude Code crash lived).
	routes := []configsync.RouteConfig{
		{
			ModelID:          "claude-opus-4-7",
			Providers:        []configsync.RouteEntry{{ProviderID: "openai", UpstreamModel: "gpt-4o", Priority: 1, Status: "active"}},
			ProviderStrategy: "priority",
		},
		{
			ModelID:          "gpt-4o",
			Providers:        []configsync.RouteEntry{{ProviderID: "openai", UpstreamModel: "gpt-4o", Priority: 1, Status: "active"}},
			ProviderStrategy: "priority",
		},
		{
			ModelID:          "text-embedding-3-small",
			Providers:        []configsync.RouteEntry{{ProviderID: "openai", UpstreamModel: "text-embedding-3-small", Priority: 1, Status: "active"}},
			ProviderStrategy: "priority",
		},
	}
	for _, r := range routes {
		must(rdb.HSet(ctx, configsync.KeyRoutes, r.ModelID, mustJSON(r)).Err())
	}

	// 4. KeyPool — one upstream key. Ciphertext format "{plaintext:...}"
	//    is the local-dev passthrough recognized by gateway.local.yaml's
	//    dev environment (no real KMS). mockllm accepts any bearer.
	entry := configsync.KeyPoolEntry{
		KeyID:      "mock-key-1",
		Alias:      "mockllm",
		Ciphertext: "{plaintext:dev-mockllm-key}",
		Priority:   1,
		Status:     "enabled",
	}
	must(rdb.HSet(ctx, configsync.KeyPoolKey("openai"), "mock-key-1", mustJSON(entry)).Err())

	// 5. KeyPool meta.
	meta := configsync.KeyPoolMeta{
		ProviderID: "openai",
		Strategy:   "priority",
	}
	must(rdb.HSet(ctx, configsync.KeyKeyPoolMeta, "openai", mustJSON(meta)).Err())

	// 6. KeyMeta — HMAC the client API key and store the tenant metadata
	//    under that hash. This is the same shape the production gateway
	//    expects.
	//
	//    NOTE: Policies is deliberately left nil here. The local-seed
	//    audience is SDK-vs-gateway bug repro (claude / codex CLIs hitting
	//    the gateway) where any RPM/TPM throttling would interfere with
	//    what's actually being tested. Operators who DO want to exercise
	//    the rate-limit admission path should pass `-with-rate-limit`,
	//    which attaches the example_policies block below. Without that
	//    flag, the seeded key admits unlimited traffic — by design, not
	//    a bug. See cmd/gateway/wire_auth_ratelimit_test.go for the
	//    full set of failure modes this skip avoids.
	h := hmac.New(sha256.New, []byte(*hmacSecret))
	h.Write([]byte(*apiKey))
	keyHash := hex.EncodeToString(h.Sum(nil))

	keymeta := model.KeyMeta{
		KeyID:         "key-test-001",
		Status:        "active",
		SchemaVersion: model.PolicySchemaVersion,
		ScopeAttrs:    map[string]string{"tenant_id": "tenant-test-001"},
	}
	if *withRateLimit {
		keymeta.Policies = examplePoliciesForLocalDev("key-test-001")
	}
	must(rdb.HSet(ctx, configsync.KeyKeymeta, keyHash, mustJSON(keymeta)).Err())

	// 7. Bump revision keys + publish update notification so a running
	//    gateway picks up the seed immediately. Gateway also re-loads on
	//    startup, so this is mostly relevant when seeding while gateway
	//    is already up.
	must(rdb.Set(ctx, configsync.KeyTopologyRevision, "1", 0).Err())
	must(rdb.Set(ctx, configsync.KeyCredentialRevision, "1", 0).Err())
	must(rdb.Publish(ctx, configsync.ChannelConfigUpdate, "topology").Err())
	must(rdb.Publish(ctx, configsync.ChannelConfigUpdate, "credential").Err())

	fmt.Println("✓ seeded")
	fmt.Println()
	fmt.Println("client env for talking to gateway:")
	fmt.Printf("  ANTHROPIC_BASE_URL=http://127.0.0.1:8082\n")
	fmt.Printf("  ANTHROPIC_API_KEY=%s\n", *apiKey)
	fmt.Printf("  ANTHROPIC_MODEL=claude-opus-4-7\n")
	fmt.Println()
	fmt.Printf("  OPENAI_BASE_URL=http://127.0.0.1:8082/v1\n")
	fmt.Printf("  OPENAI_API_KEY=%s\n", *apiKey)
	fmt.Printf("  OPENAI_EMBEDDING_MODEL=text-embedding-3-small\n")
	fmt.Println()
	fmt.Printf("upstream (mockllm): %s\n", *upstreamURL)
	fmt.Printf("HMAC secret:        %s (set GATEWAY_HMAC_SECRET to match)\n", *hmacSecret)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func localSeedProvider(upstreamURL string) configsync.ProviderInfo {
	return configsync.ProviderInfo{
		ID:      "openai",
		Name:    "OpenAI (mockllm)",
		BaseURL: upstreamURL,
		ProtocolBindings: []configsync.ProtocolBinding{
			{
				Name:               "openai-chat",
				OutboundProtocol:   "openai",
				PathPrefix:         "/openai/v1",
				AuthScheme:         "bearer",
				TranslatorKey:      "passthrough",
				CapabilityProfiles: []string{"openai.chat_completions.full"},
				Accepts: []configsync.BindingAccept{{
					Protocol:        "openai",
					Capabilities:    []string{"chat"},
					RequestContract: "chat_completions",
				}},
			},
			{
				Name:               "anthropic-messages-to-openai",
				OutboundProtocol:   "openai",
				PathPrefix:         "/openai/v1",
				AuthScheme:         "bearer",
				TranslatorKey:      "standard_to_openai",
				Bridge:             bindingspec.BridgeAnthropicToOpenAIChat,
				CapabilityProfiles: []string{"openai.chat_completions.full"},
				Accepts: []configsync.BindingAccept{{
					Protocol:        "anthropic",
					Capabilities:    []string{"chat"},
					RequestContract: "anthropic_messages",
				}},
			},
			{
				Name:               "responses-to-openai-chat",
				OutboundProtocol:   "openai",
				PathPrefix:         "/openai/v1",
				AuthScheme:         "bearer",
				TranslatorKey:      "responses_to_chat_synthesis",
				Bridge:             bindingspec.BridgeResponsesToChat,
				CapabilityProfiles: []string{"openai.chat_completions.full"},
				Accepts: []configsync.BindingAccept{{
					Protocol:        "responses",
					Capabilities:    []string{"chat"},
					RequestContract: "responses",
				}},
			},
			{
				Name:             "openai-embeddings",
				OutboundProtocol: "openai",
				PathPrefix:       "/openai/v1",
				AuthScheme:       "bearer",
				TranslatorKey:    "passthrough",
				Accepts: []configsync.BindingAccept{{
					Protocol:        "openai",
					Capabilities:    []string{"embeddings"},
					RequestContract: "embeddings",
				}},
			},
		},
		Status: "active",
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		log.Fatal(err)
	}
	return b
}

func must(err error) {
	if err != nil {
		log.Fatalf("redis: %v", err)
	}
}

// examplePoliciesForLocalDev returns the rate-limit policy set the
// `-with-rate-limit` flag attaches to the seeded KeyMeta. Values picked
// to be visible without being annoying:
//   - RPM=60 (1 req/sec sustained) — easy to hit by hammering curl in a
//     for-loop, watch the second-window 429 land
//   - TPM=200000 (~100 default Chat Completions requests) — well above
//     the 4096 suspicious-low threshold so the warn doesn't fire
//
// Both target Scope="key" with the seeded KeyID so subject matching
// succeeds. CountSuffix uses the standard {scope_id}/{window}/{window_id}
// placeholder set documented in internal/auth/quota_policy_runtime.go.
func examplePoliciesForLocalDev(keyID string) []model.EffectivePolicy {
	return []model.EffectivePolicy{
		{
			Version:         model.PolicySchemaVersion,
			PolicyID:        "local-seed.rpm.key." + keyID,
			PolicyType:      "rate_limit",
			ControlSemantic: "window_reject",
			SubjectSide:     "user",
			Metric:          "rpm",
			Scope:           "key",
			ScopeID:         keyID,
			Window:          "60s",
			LimitValue:      60,
			RuntimeKeys: model.PolicyRuntimeKeys{
				Family:      "rl",
				CountSuffix: "key:{scope_id}:rpm:{window}:{window_id}",
			},
		},
		{
			Version:         model.PolicySchemaVersion,
			PolicyID:        "local-seed.tpm.key." + keyID,
			PolicyType:      "rate_limit",
			ControlSemantic: "window_reject",
			SubjectSide:     "user",
			Metric:          "tpm",
			Scope:           "key",
			ScopeID:         keyID,
			Window:          "60s",
			LimitValue:      200000,
			RuntimeKeys: model.PolicyRuntimeKeys{
				Family:      "rl",
				CountSuffix: "key:{scope_id}:tpm:{window}:{window_id}",
			},
		},
	}
}
