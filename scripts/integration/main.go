// Package main provides a Redis seed + gateway integration test tool.
// Usage:
//
//	go run ./scripts/integration/ --seed          # seed Redis only
//	go run ./scripts/integration/ --test          # test gateway only
//	go run ./scripts/integration/ --all           # seed then test (default)
//	go run ./scripts/integration/ --url http://...  # override gateway URL
package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// ---------------------------------------------------------------------------
// Redis key constants (mirrors internal/configsync/redis_keys.go)
// ---------------------------------------------------------------------------

const (
	keyKeymeta        = "gw:keymeta"
	keyModelCatalog   = "gw:model_catalog"
	keyRoutes         = "gw:routes"
	keyProviders      = "gw:providers"
	keyKeyPool        = "gw:keypool"
	keyPlatformConfig = "gw:platform:config"
	keySecurityPolicy = "gw:security:policy"
)

// ---------------------------------------------------------------------------
// JSON data structures (mirrors internal/configsync/types.go)
// ---------------------------------------------------------------------------

type modelCatalogEntry struct {
	ModelID       string   `json:"model_id"`
	DisplayName   string   `json:"display_name"`
	Capabilities  []string `json:"capabilities"`
	ContextWindow int      `json:"context_window"`
	MaxOutput     int      `json:"max_output"`
	OwnedBy       string   `json:"owned_by"`
}

type routeConfig struct {
	ModelID          string       `json:"model_id"`
	Providers        []routeEntry `json:"providers"`
	FallbackModel    string       `json:"fallback_model"`
	ProviderStrategy string       `json:"provider_strategy"`
}

type routeEntry struct {
	ProviderID    string   `json:"provider_id"`
	UpstreamModel string   `json:"upstream_model"`
	Priority      int      `json:"priority"`
	Weight        int      `json:"weight"`
	Status        string   `json:"status"`
	APIVersion    string   `json:"api_version,omitempty"`
	Tags          []string `json:"tags,omitempty"`
}

type providerInfo struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	BaseURL  string `json:"base_url"`
	AuthType string `json:"auth_type"`
	Status   string `json:"status"`
}

type keyPoolConfig struct {
	AccountID string         `json:"account_id"`
	ModelID   string         `json:"model_id"`
	Strategy  string         `json:"strategy"`
	Keys      []keyPoolEntry `json:"keys"`
}

type keyPoolEntry struct {
	KeyID     string `json:"key_id"`
	Alias     string `json:"alias,omitempty"`
	Plaintext string `json:"plaintext"`
	Priority  int    `json:"priority"`
	Weight    int    `json:"weight"`
	RPMLimit  int    `json:"rpm_limit"`
	TPMLimit  int    `json:"tpm_limit"`
	Status    string `json:"status"`
}

type platformConfig struct {
	PlatformRPM       int     `json:"platform_rpm"`
	PlatformCC        int     `json:"platform_cc"`
	DefaultTimeout    int     `json:"default_timeout_ms"`
	StreamTimeout     int     `json:"stream_timeout_ms"`
	FirstTokenTimeout int     `json:"first_token_timeout_ms"`
	MaxBodySize       int     `json:"max_body_size"`
	DefaultProviderStrategy string  `json:"default_provider_strategy,omitempty"`
	DefaultMarkup     float64 `json:"default_markup,omitempty"`
}

type securityPolicy struct {
	RevokedKeys []string `json:"revoked_keys"`
	BlockedIPs  []string `json:"blocked_ips"`
	UpdatedAt   int64    `json:"updated_at"`
}

// keyMeta mirrors internal/model.KeyMeta
type keyMeta struct {
	KeyID         string   `json:"key_id"`
	TenantID      string   `json:"tenant_id"`
	WorkspaceID   string   `json:"workspace_id,omitempty"`
	Status        string   `json:"status"`
	ExpiresAt     int64    `json:"expires_at"`
	IPWhitelist   []string `json:"ip_whitelist"`
	AllowedModels []string `json:"allowed_models"`
	RPMLimit      int      `json:"rpm_limit"`
	TPMLimit      int      `json:"tpm_limit"`
	Concurrency   int      `json:"concurrency"`
	QuotaTotal    int64    `json:"quota_total"`
	KeyHash       string   `json:"key_hash"`
}

// ---------------------------------------------------------------------------
// Provider / model definitions
// ---------------------------------------------------------------------------

type modelDef struct {
	ID       string   // logical model ID (used in routes / catalog)
	Upstream string   // upstream model name sent to provider
	Caps     []string // capabilities
	Ctx      int      // context window
	MaxOut   int      // max output tokens
}

type providerDef struct {
	ID       string
	Name     string
	BaseURL  string
	AuthType string
	EnvKey   string // env var holding the provider API key
	Models   []modelDef
}

var providerDefs = []providerDef{
	{
		ID: "openai", Name: "OpenAI",
		BaseURL: "https://api.openai.com", AuthType: "bearer",
		EnvKey: "OPENAI_API_KEY",
		Models: []modelDef{
			{ID: "gpt-4o-mini", Upstream: "gpt-4o-mini", Caps: []string{"chat", "vision"}, Ctx: 128000, MaxOut: 16384},
			{ID: "gpt-4o", Upstream: "gpt-4o", Caps: []string{"chat", "vision"}, Ctx: 128000, MaxOut: 16384},
			{ID: "text-embedding-3-small", Upstream: "text-embedding-3-small", Caps: []string{"embeddings"}, Ctx: 8191, MaxOut: 0},
		},
	},
	{
		ID: "deepseek", Name: "DeepSeek",
		BaseURL: "https://api.deepseek.com", AuthType: "bearer",
		EnvKey: "DEEPSEEK_API_KEY",
		Models: []modelDef{
			{ID: "deepseek-chat", Upstream: "deepseek-chat", Caps: []string{"chat"}, Ctx: 65536, MaxOut: 8192},
			{ID: "deepseek-reasoner", Upstream: "deepseek-reasoner", Caps: []string{"chat", "reasoning"}, Ctx: 65536, MaxOut: 8192},
		},
	},
	{
		ID: "anthropic", Name: "Anthropic",
		BaseURL: "https://api.anthropic.com", AuthType: "x-api-key",
		EnvKey: "ANTHROPIC_API_KEY",
		Models: []modelDef{
			{ID: "claude-haiku-4-5", Upstream: "claude-haiku-4-5-20251001", Caps: []string{"chat", "vision"}, Ctx: 200000, MaxOut: 8192},
			{ID: "claude-sonnet-4-5", Upstream: "claude-sonnet-4-5-20250929", Caps: []string{"chat", "vision", "reasoning"}, Ctx: 200000, MaxOut: 64000},
		},
	},
	{
		ID: "gemini", Name: "Google Gemini",
		BaseURL: "https://generativelanguage.googleapis.com", AuthType: "x-goog-api-key",
		EnvKey: "GEMINI_API_KEY",
		Models: []modelDef{
			{ID: "gemini-2.0-flash", Upstream: "gemini-2.0-flash", Caps: []string{"chat", "vision"}, Ctx: 1048576, MaxOut: 8192},
			{ID: "gemini-2.5-flash", Upstream: "gemini-2.5-flash", Caps: []string{"chat", "vision", "reasoning"}, Ctx: 1048576, MaxOut: 65535},
			{ID: "gemini-embedding-001", Upstream: "gemini-embedding-001", Caps: []string{"embeddings"}, Ctx: 2048, MaxOut: 0},
		},
	},
	{
		ID: "kimi", Name: "Moonshot Kimi",
		BaseURL: "https://api.moonshot.cn", AuthType: "bearer",
		EnvKey: "KIMI_API_KEY",
		Models: []modelDef{
			{ID: "moonshot-v1-8k", Upstream: "moonshot-v1-8k", Caps: []string{"chat"}, Ctx: 8192, MaxOut: 4096},
			{ID: "moonshot-v1-128k", Upstream: "moonshot-v1-128k", Caps: []string{"chat"}, Ctx: 131072, MaxOut: 4096},
			{ID: "kimi-latest", Upstream: "kimi-latest", Caps: []string{"chat", "vision"}, Ctx: 131072, MaxOut: 4096},
		},
	},
	{
		ID: "qwen", Name: "Alibaba Qwen",
		BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", AuthType: "bearer",
		EnvKey: "QWEN_API_KEY",
		Models: []modelDef{
			{ID: "qwen-turbo", Upstream: "qwen-turbo", Caps: []string{"chat"}, Ctx: 1000000, MaxOut: 8192},
			{ID: "qwen-plus", Upstream: "qwen-plus", Caps: []string{"chat"}, Ctx: 129024, MaxOut: 8192},
			{ID: "qwen3-max", Upstream: "qwen3-max", Caps: []string{"chat", "reasoning"}, Ctx: 258048, MaxOut: 8192},
		},
	},
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func computeHMAC(key, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(key))
	return hex.EncodeToString(mac.Sum(nil))
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		log.Fatalf("json.Marshal failed: %v", err)
	}
	return string(b)
}

func getEnv(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultVal
}

func getEnvInt(key string, defaultVal int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return defaultVal
}

func getEnvInt64(key string, defaultVal int64) int64 {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n
		}
	}
	return defaultVal
}

func envBool(key string) bool {
	if v := os.Getenv(key); v != "" {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "y", "on":
			return true
		}
	}
	return false
}

func mockSeedEnabled() bool {
	return envBool("GATEWAY_SEED_MOCK_PROVIDERS") || envBool("GATEWAY_MOCK_ENABLED")
}

func providerSeedKey(p providerDef) (string, bool) {
	if apiKey := os.Getenv(p.EnvKey); apiKey != "" {
		return apiKey, true
	}
	if !mockSeedEnabled() {
		return "", false
	}
	return "mock-" + p.ID + "-key", true
}

// ---------------------------------------------------------------------------
// Counters for summary
// ---------------------------------------------------------------------------

var (
	passed int
	failed int
)

func printOK(format string, args ...any) {
	fmt.Printf("[OK]   "+format+"\n", args...)
	passed++
}

func printFAIL(format string, args ...any) {
	fmt.Printf("[FAIL] "+format+"\n", args...)
	failed++
}

func printINFO(format string, args ...any) {
	fmt.Printf("[INFO] "+format+"\n", args...)
}

func printSKIP(format string, args ...any) {
	fmt.Printf("[SKIP] "+format+"\n", args...)
}

// ---------------------------------------------------------------------------
// Seed logic
// ---------------------------------------------------------------------------

func seedRedis(ctx context.Context, rdb *redis.Client, testKey, hmacSecret string) {
	// Collect active providers (real API key or mock-mode synthetic key)
	var active []providerDef
	for _, p := range providerDefs {
		if _, ok := providerSeedKey(p); ok {
			active = append(active, p)
		}
	}

	// 1. Platform config
	pc := platformConfig{
		PlatformRPM:       10000,
		PlatformCC:        500,
		DefaultTimeout:    60000,
		StreamTimeout:     300000,
		FirstTokenTimeout: 30000,
		MaxBodySize:       10485760,
	}
	if err := rdb.Set(ctx, keyPlatformConfig, mustJSON(pc), 0).Err(); err != nil {
		printFAIL("Platform config: %v", err)
	} else {
		printOK("Platform config")
	}

	// 2. Security policy (empty)
	sp := securityPolicy{
		RevokedKeys: []string{},
		BlockedIPs:  []string{},
		UpdatedAt:   time.Now().Unix(),
	}
	if err := rdb.Set(ctx, keySecurityPolicy, mustJSON(sp), 0).Err(); err != nil {
		printFAIL("Security policy: %v", err)
	} else {
		printOK("Security policy")
	}

	// 3. Gateway test key meta
	testKeyID := getEnv("GATEWAY_TEST_KEY_ID", "integration-test-key")
	km := keyMeta{
		KeyID:         testKeyID,
		TenantID:      "test-tenant",
		Status:        "active",
		ExpiresAt:     0,
		RPMLimit:      getEnvInt("GATEWAY_TEST_RPM_LIMIT", 1000),
		TPMLimit:      getEnvInt("GATEWAY_TEST_TPM_LIMIT", 500000),
		Concurrency:   getEnvInt("GATEWAY_TEST_CONCURRENCY", 50),
		QuotaTotal:    getEnvInt64("GATEWAY_TEST_QUOTA_TOTAL", 0),
		IPWhitelist:   []string{},
		AllowedModels: []string{},
		KeyHash:       computeHMAC(testKey, hmacSecret),
	}
	hash := computeHMAC(testKey, hmacSecret)
	if err := rdb.HSet(ctx, keyKeymeta, hash, mustJSON(km)).Err(); err != nil {
		printFAIL("Gateway test key (%s): %v", testKey, err)
	} else {
		printOK("Gateway test key (%s -> %s)", testKeyID, testKey)
	}

	// 4–7. Per-provider data
	for _, p := range providerDefs {
		apiKey, ok := providerSeedKey(p)
		if !ok {
			printSKIP("Provider %s (%s not set)", p.ID, p.EnvKey)
			continue
		}

		// Provider info
		pi := providerInfo{
			ID:       p.ID,
			Name:     p.Name,
			BaseURL:  p.BaseURL,
			AuthType: p.AuthType,
			Status:   "active",
		}
		if err := rdb.HSet(ctx, keyProviders, p.ID, mustJSON(pi)).Err(); err != nil {
			printFAIL("Provider info %s: %v", p.ID, err)
			continue
		}

		accountID := p.ID + "-test-account"

		for _, m := range p.Models {
			// Model catalog
			ce := modelCatalogEntry{
				ModelID:       m.ID,
				DisplayName:   m.ID,
				Capabilities:  m.Caps,
				ContextWindow: m.Ctx,
				MaxOutput:     m.MaxOut,
				OwnedBy:       p.ID,
			}
			if err := rdb.HSet(ctx, keyModelCatalog, m.ID, mustJSON(ce)).Err(); err != nil {
				printFAIL("Model catalog %s/%s: %v", p.ID, m.ID, err)
				continue
			}

			// Route config
			rc := routeConfig{
				ModelID: m.ID,
				Providers: []routeEntry{
					{
						ProviderID:    p.ID,
						UpstreamModel: m.Upstream,
						Priority:      1,
						Weight:        100,
						Status:        "active",
					},
				},
				ProviderStrategy: "fixed_order",
			}
			if err := rdb.HSet(ctx, keyRoutes, m.ID, mustJSON(rc)).Err(); err != nil {
				printFAIL("Route config %s/%s: %v", p.ID, m.ID, err)
				continue
			}

			// Key pool: field = "{accountID}:{modelID}"
			poolField := accountID + ":" + m.ID
			kpc := keyPoolConfig{
				AccountID: accountID,
				ModelID:   m.ID,
				Strategy:  "fixed_priority",
				Keys: []keyPoolEntry{
					{
						KeyID:     p.ID + "-key-001",
						Alias:     p.Name + " Key-1",
						Plaintext: apiKey,
						Priority:  1,
						Weight:    100,
						RPMLimit:  0,
						TPMLimit:  0,
						Status:    "enabled",
					},
				},
			}
			if err := rdb.HSet(ctx, keyKeyPool, poolField, mustJSON(kpc)).Err(); err != nil {
				printFAIL("Key pool %s: %v", poolField, err)
				continue
			}
		}

		printOK("Provider: %s (%d models)", p.ID, len(p.Models))
	}

	if len(active) == 0 {
		printINFO("No provider API keys set — seeded platform config and test key only")
	}
}

// ---------------------------------------------------------------------------
// Test logic
// ---------------------------------------------------------------------------

type testCase struct {
	name   string
	method string
	path   string
	body   any
}

// hasCapability returns whether a model has the given capability.
func hasCapability(m modelDef, cap string) bool {
	for _, c := range m.Caps {
		if c == cap {
			return true
		}
	}
	return false
}

// cheapestChatModel returns the first chat model for a provider (index 0).
func cheapestChatModel(p providerDef) (modelDef, bool) {
	for _, m := range p.Models {
		if hasCapability(m, "chat") {
			return m, true
		}
	}
	return modelDef{}, false
}

// cheapestEmbeddingModel returns the first embeddings model for a provider.
func cheapestEmbeddingModel(p providerDef) (modelDef, bool) {
	for _, m := range p.Models {
		if hasCapability(m, "embeddings") {
			return m, true
		}
	}
	return modelDef{}, false
}

func doRequest(client *http.Client, gatewayURL, apiKey, method, path string, body any) (int, []byte, error) {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("marshal body: %w", err)
		}
		bodyReader = bytes.NewReader(b)
	}

	req, err := http.NewRequest(method, gatewayURL+path, bodyReader)
	if err != nil {
		return 0, nil, fmt.Errorf("new request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("do request: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("read body: %w", err)
	}
	return resp.StatusCode, respBody, nil
}

func testGateway(gatewayURL, apiKey string) {
	client := &http.Client{Timeout: 120 * time.Second}

	// 1. Health check
	status, _, err := doRequest(client, gatewayURL, apiKey, "GET", "/health", nil)
	if err != nil {
		printFAIL("GET /health: %v", err)
	} else if status != 200 {
		printFAIL("GET /health: expected 200, got %d", status)
	} else {
		printOK("GET /health (200)")
	}

	// 2. GET /v1/models
	status, body, err := doRequest(client, gatewayURL, apiKey, "GET", "/v1/models", nil)
	if err != nil {
		printFAIL("GET /v1/models: %v", err)
	} else if status != 200 {
		printFAIL("GET /v1/models: expected 200, got %d — %s", status, truncate(body, 200))
	} else {
		var resp struct {
			Data []json.RawMessage `json:"data"`
		}
		if jsonErr := json.Unmarshal(body, &resp); jsonErr != nil {
			printFAIL("GET /v1/models: cannot parse response: %v", jsonErr)
		} else {
			printOK("GET /v1/models (200, %d models)", len(resp.Data))
		}
	}

	// 3. Per-provider tests
	for _, p := range providerDefs {
		if os.Getenv(p.EnvKey) == "" {
			continue
		}

		switch p.ID {
		case "anthropic":
			// Anthropic-format test via /v1/messages
			testAnthropicFormat(client, gatewayURL, apiKey, p)
		case "gemini":
			// Gemini-format test via /v1beta/models/...
			testGeminiFormat(client, gatewayURL, apiKey, p)
		default:
			// OpenAI-format test via /v1/chat/completions
			testOpenAIFormat(client, gatewayURL, apiKey, p)
		}

		// Embeddings test if provider has an embedding model
		if em, ok := cheapestEmbeddingModel(p); ok {
			testEmbeddings(client, gatewayURL, apiKey, p, em)
		}
	}
}

func testOpenAIFormat(client *http.Client, gatewayURL, apiKey string, p providerDef) {
	m, ok := cheapestChatModel(p)
	if !ok {
		return
	}
	reqBody := map[string]any{
		"model": m.ID,
		"messages": []map[string]string{
			{"role": "user", "content": "Reply with just: OK"},
		},
		"max_tokens": 20,
	}
	status, body, err := doRequest(client, gatewayURL, apiKey, "POST", "/v1/chat/completions", reqBody)
	if err != nil {
		printFAIL("POST /v1/chat/completions (%s, openai format): %v", m.ID, err)
	} else if status != 200 {
		printFAIL("POST /v1/chat/completions (%s, openai format): expected 200, got %d — %s", m.ID, status, truncate(body, 200))
	} else {
		printOK("POST /v1/chat/completions (%s, openai format) (200)", m.ID)
	}
}

func testAnthropicFormat(client *http.Client, gatewayURL, apiKey string, p providerDef) {
	reqBody := map[string]any{
		"model": "claude-haiku-4-5",
		"messages": []map[string]string{
			{"role": "user", "content": "Reply with just: OK"},
		},
		"max_tokens": 20,
	}
	status, body, err := doRequest(client, gatewayURL, apiKey, "POST", "/v1/messages", reqBody)
	if err != nil {
		printFAIL("POST /v1/messages (claude-haiku-4-5, anthropic format): %v", err)
	} else if status != 200 {
		printFAIL("POST /v1/messages (claude-haiku-4-5, anthropic format): expected 200, got %d — %s", status, truncate(body, 200))
	} else {
		printOK("POST /v1/messages (claude-haiku-4-5, anthropic format) (200)")
	}
}

func testGeminiFormat(client *http.Client, gatewayURL, apiKey string, p providerDef) {
	reqBody := map[string]any{
		"contents": []map[string]any{
			{
				"role": "user",
				"parts": []map[string]string{
					{"text": "Reply with just: OK"},
				},
			},
		},
		"generationConfig": map[string]any{
			"maxOutputTokens": 20,
		},
	}
	path := "/v1beta/models/gemini-2.0-flash:generateContent"
	status, body, err := doRequest(client, gatewayURL, apiKey, "POST", path, reqBody)
	if err != nil {
		printFAIL("POST %s (gemini format): %v", path, err)
	} else if status != 200 {
		printFAIL("POST %s (gemini format): expected 200, got %d — %s", path, status, truncate(body, 200))
	} else {
		printOK("POST %s (gemini format) (200)", path)
	}
}

func testEmbeddings(client *http.Client, gatewayURL, apiKey string, p providerDef, m modelDef) {
	reqBody := map[string]any{
		"model": m.ID,
		"input": "Hello world",
	}
	status, body, err := doRequest(client, gatewayURL, apiKey, "POST", "/v1/embeddings", reqBody)
	if err != nil {
		printFAIL("POST /v1/embeddings (%s): %v", m.ID, err)
	} else if status != 200 {
		printFAIL("POST /v1/embeddings (%s): expected 200, got %d — %s", m.ID, status, truncate(body, 200))
	} else {
		printOK("POST /v1/embeddings (%s) (200)", m.ID)
	}
}

func truncate(b []byte, n int) string {
	s := strings.TrimSpace(string(b))
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// ---------------------------------------------------------------------------
// main
// ---------------------------------------------------------------------------

// cleanupRedis removes all data written by seedRedis.
func cleanupRedis(ctx context.Context, rdb *redis.Client, testKey, hmacSecret string) {
	// Remove platform config and security policy
	rdb.Del(ctx, keyPlatformConfig)
	rdb.Del(ctx, keySecurityPolicy)

	// Remove gateway test key meta
	hash := computeHMAC(testKey, hmacSecret)
	rdb.HDel(ctx, keyKeymeta, hash)

	// Remove per-provider entries
	for _, p := range providerDefs {
		if os.Getenv(p.EnvKey) == "" {
			continue
		}
		accountID := p.ID + "-test-account"
		rdb.HDel(ctx, keyProviders, p.ID)
		for _, m := range p.Models {
			rdb.HDel(ctx, keyModelCatalog, m.ID)
			rdb.HDel(ctx, keyRoutes, m.ID)
			rdb.HDel(ctx, keyKeyPool, accountID+":"+m.ID)
		}
	}
	printOK("Redis test data cleaned")
}

func main() {
	var (
		modeAll     = flag.Bool("all", false, "seed Redis then test gateway (default if no flag given)")
		modeSeed    = flag.Bool("seed", false, "seed Redis only")
		modeTest    = flag.Bool("test", false, "test gateway only")
		modeCleanup = flag.Bool("cleanup", false, "remove seeded test data from Redis")
		urlFlag     = flag.String("url", "", "gateway URL (overrides GATEWAY_URL env var)")
	)
	flag.Parse()

	// Default to --all if nothing specified
	if !*modeAll && !*modeSeed && !*modeTest && !*modeCleanup {
		*modeAll = true
	}

	redisAddr := getEnv("REDIS_ADDR", "localhost:6379")
	gatewayURL := getEnv("GATEWAY_URL", "http://localhost:8080")
	if *urlFlag != "" {
		gatewayURL = *urlFlag
	}
	hmacSecret := getEnv("GATEWAY_HMAC_SECRET", "default-hmac-secret-change-in-production")
	testKey := getEnv("GATEWAY_TEST_KEY", "tk-test-001")

	ctx := context.Background()

	// Redis client (needed for seed and cleanup)
	var rdb *redis.Client
	if *modeAll || *modeSeed || *modeCleanup {
		rdb = redis.NewClient(&redis.Options{Addr: redisAddr})
		defer rdb.Close()
		if err := rdb.Ping(ctx).Err(); err != nil {
			log.Fatalf("Cannot connect to Redis at %s: %v", redisAddr, err)
		}
	}

	if *modeAll || *modeSeed {
		fmt.Printf("\n=== Seeding Redis at %s ===\n", redisAddr)
		seedRedis(ctx, rdb, testKey, hmacSecret)
	}

	if *modeAll || *modeTest {
		fmt.Printf("\n=== Testing gateway at %s ===\n", gatewayURL)
		testGateway(gatewayURL, testKey)
	}

	if *modeCleanup {
		fmt.Printf("\n=== Cleaning Redis at %s ===\n", redisAddr)
		cleanupRedis(ctx, rdb, testKey, hmacSecret)
	}

	if *modeSeed || *modeAll || *modeTest {
		fmt.Printf("\n=== Summary: %d passed, %d failed ===\n\n", passed, failed)
		if failed > 0 {
			os.Exit(1)
		}
	}
}
