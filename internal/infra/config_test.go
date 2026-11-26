package infra

import (
	"os"
	"strings"
	"testing"
)

func TestLoadConfig_ValidFile(t *testing.T) {
	// Production gateway.yaml has `auth.hmac_secret: "${HMAC_SECRET}"` and
	// LoadConfig refuses to start with an unresolved placeholder. Inject a
	// test value so the placeholder substitution succeeds.
	t.Setenv("HMAC_SECRET", "test-hmac-secret-fixture")
	cfg, err := LoadConfig("../../config/gateway.yaml")
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if cfg.Server.Port != 80 {
		t.Errorf("expected port 80, got %d", cfg.Server.Port)
	}
	if cfg.Limits.MaxBodySize != 10485760 {
		t.Errorf("expected max body size 10485760, got %d", cfg.Limits.MaxBodySize)
	}
	if cfg.RateLimitCooling.DefaultCooldownMs != 60000 {
		t.Errorf("expected rate_limit_cooling.default_cooldown_ms 60000, got %d", cfg.RateLimitCooling.DefaultCooldownMs)
	}
}

func TestRateLimitCoolingConfig_ApplyDefaults(t *testing.T) {
	for _, in := range []int64{0, -1} {
		c := RateLimitCoolingConfig{DefaultCooldownMs: in}
		c.ApplyDefaults()
		if c.DefaultCooldownMs != DefaultRateLimitCooldownMs {
			t.Fatalf("input %d: DefaultCooldownMs=%d, want %d", in, c.DefaultCooldownMs, DefaultRateLimitCooldownMs)
		}
	}
	c := RateLimitCoolingConfig{DefaultCooldownMs: 15000}
	c.ApplyDefaults()
	if c.DefaultCooldownMs != 15000 {
		t.Fatalf("explicit value overwritten: %d", c.DefaultCooldownMs)
	}
}

func TestEventsConfig_EffectiveRawBodyCaptureRequiresEventGate(t *testing.T) {
	if (EventsConfig{RawBodyCaptureEnabled: true}).EffectiveRawBodyCaptureEnabled() {
		t.Fatal("raw body capture must stay disabled unless raw_body_event_enabled is explicitly true")
	}
	if !(EventsConfig{RawBodyEventEnabled: true, RawBodyCaptureEnabled: true}).EffectiveRawBodyCaptureEnabled() {
		t.Fatal("raw body capture should enable only when both event and capture gates are true")
	}
}

// PR-3 (2026-05-25): env knob for inline cutoff. Valid positive integer
// wins over yaml; invalid / zero / negative is ignored (keeps yaml).
func TestLoadConfig_RawBodyInlineBytesEnvOverride(t *testing.T) {
	t.Setenv("HMAC_SECRET", "test-hmac-secret-fixture")

	cases := []struct {
		name string
		env  string
		want int
	}{
		{"override_to_8k", "8192", 8192},
		{"override_to_1k", "1024", 1024},
		{"empty_keeps_yaml_default", "", 0}, // yaml default is 0 ⇒ package default
		{"invalid_string_ignored", "not-a-number", 0},
		{"zero_ignored", "0", 0},
		{"negative_ignored", "-1", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env == "" {
				os.Unsetenv("GATEWAY_RAW_BODY_INLINE_BYTES")
			} else {
				t.Setenv("GATEWAY_RAW_BODY_INLINE_BYTES", tc.env)
			}
			cfg, err := LoadConfig("../../config/gateway.yaml")
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if got := cfg.Events.RawBodyInlineBytes; got != tc.want {
				t.Fatalf("env=%q → RawBodyInlineBytes = %d, want %d", tc.env, got, tc.want)
			}
		})
	}
}

func TestLoadConfig_EnvSubstitution(t *testing.T) {
	os.Setenv("TEST_SUB_VALUE", "test-value-123")
	defer os.Unsetenv("TEST_SUB_VALUE")

	f, _ := os.CreateTemp("", "envsub-*.yaml")
	// 2026-05-16: hmac_secret is now required at LoadConfig time.
	f.WriteString("auth:\n  hmac_secret: test-hmac-fixture\nupstream:\n  api_key: ${TEST_SUB_VALUE}\n")
	f.Close()
	defer os.Remove(f.Name())

	cfg, err := LoadConfig(f.Name())
	if err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	if cfg.Upstream.APIKey != "test-value-123" {
		t.Errorf("expected env substitution, got %s", cfg.Upstream.APIKey)
	}
}

func TestLoadConfig_FileNotFound(t *testing.T) {
	_, err := LoadConfig("nonexist.yaml")
	if err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestLoadConfig_InvalidYAML(t *testing.T) {
	// Write a temp file with invalid YAML
	f, _ := os.CreateTemp("", "bad-*.yaml")
	f.WriteString("{{not valid yaml")
	f.Close()
	defer os.Remove(f.Name())

	_, err := LoadConfig(f.Name())
	if err == nil {
		t.Fatal("expected error for invalid YAML")
	}
}

func TestLoadConfig_DefaultPort(t *testing.T) {
	f, _ := os.CreateTemp("", "noport-*.yaml")
	f.WriteString("auth:\n  hmac_secret: test-hmac-fixture\nupstream:\n  base_url: http://localhost\n")
	f.Close()
	defer os.Remove(f.Name())

	cfg, err := LoadConfig(f.Name())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.Port != 80 {
		t.Errorf("expected default port 80, got %d", cfg.Server.Port)
	}
}

func TestLoadConfig_ServerAndLimitsDefaults(t *testing.T) {
	f, _ := os.CreateTemp("", "server-limits-defaults-*.yaml")
	f.WriteString("auth:\n  hmac_secret: test-hmac-fixture\n")
	f.Close()
	defer os.Remove(f.Name())

	cfg, err := LoadConfig(f.Name())
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Server.ReadTimeoutMs != DefaultServerReadTimeoutMs ||
		cfg.Server.ReadHeaderTimeoutMs != DefaultServerReadHeaderTimeoutMs ||
		cfg.Server.WriteTimeoutMs != DefaultServerWriteTimeoutMs ||
		cfg.Server.IdleTimeoutMs != DefaultServerIdleTimeoutMs ||
		cfg.Server.MaxHeaderBytes != DefaultServerMaxHeaderBytes ||
		cfg.Server.AdminPort != DefaultServerAdminPort {
		t.Fatalf("server defaults not applied: %+v", cfg.Server)
	}
	if cfg.Limits.MaxBodySize != DefaultMaxBodySize || cfg.Limits.LocalQPS != DefaultLocalQPS {
		t.Fatalf("limits defaults not applied: %+v", cfg.Limits)
	}
}

// TestAuthConfig_ApplyDefaults verifies that omitting auth fields in yaml
// causes the production-safe defaults to be applied at LoadConfig time. The
// historical hard-coded constants (PreAuthIPRPM=60, Idempotency=24h, etc)
// must remain the silent fallback so existing deployments don't change
// behaviour.
func TestAuthConfig_ApplyDefaults(t *testing.T) {
	cases := []struct {
		name   string
		yaml   string
		assert func(t *testing.T, c AuthConfig)
	}{
		{
			name: "empty auth section uses all defaults",
			yaml: "server:\n  port: 8080\nauth:\n  hmac_secret: test-hmac-fixture\n",
			assert: func(t *testing.T, c AuthConfig) {
				if c.PreAuthIPRPM != DefaultPreAuthIPRPM {
					t.Errorf("PreAuthIPRPM: got %d want %d", c.PreAuthIPRPM, DefaultPreAuthIPRPM)
				}
				if c.PreAuthIPWindowMs != DefaultPreAuthIPWindowMs {
					t.Errorf("PreAuthIPWindowMs: got %d want %d", c.PreAuthIPWindowMs, DefaultPreAuthIPWindowMs)
				}
				if c.AbuseFailThreshold != DefaultAbuseFailThresh {
					t.Errorf("AbuseFailThreshold: got %d want %d", c.AbuseFailThreshold, DefaultAbuseFailThresh)
				}
				if c.AbuseWindowSec != DefaultAbuseWindowSec {
					t.Errorf("AbuseWindowSec: got %d want %d", c.AbuseWindowSec, DefaultAbuseWindowSec)
				}
				if c.AbuseBanTTLSec != DefaultAbuseBanTTLSec {
					t.Errorf("AbuseBanTTLSec: got %d want %d", c.AbuseBanTTLSec, DefaultAbuseBanTTLSec)
				}
				if c.IdempotencyTTLSec != DefaultIdempotencyTTLSec {
					t.Errorf("IdempotencyTTLSec: got %d want %d", c.IdempotencyTTLSec, DefaultIdempotencyTTLSec)
				}
			},
		},
		{
			name: "explicit values pass through unchanged",
			yaml: `
auth:
  hmac_secret: test-hmac-fixture
  pre_auth_ip_rpm: 120
  pre_auth_ip_window_ms: 60000
  abuse_fail_threshold: 50
  abuse_window_sec: 600
  abuse_ban_ttl_sec: 7200
  idempotency_ttl_sec: 3600
`,
			assert: func(t *testing.T, c AuthConfig) {
				if c.PreAuthIPRPM != 120 || c.PreAuthIPWindowMs != 60000 ||
					c.AbuseFailThreshold != 50 || c.AbuseWindowSec != 600 ||
					c.AbuseBanTTLSec != 7200 || c.IdempotencyTTLSec != 3600 {
					t.Errorf("explicit values mutated: %+v", c)
				}
			},
		},
		{
			name: "partial override fills missing fields with defaults",
			yaml: `
auth:
  hmac_secret: test-hmac-fixture
  pre_auth_ip_rpm: 600
`,
			assert: func(t *testing.T, c AuthConfig) {
				if c.PreAuthIPRPM != 600 {
					t.Errorf("PreAuthIPRPM: got %d want 600", c.PreAuthIPRPM)
				}
				if c.PreAuthIPWindowMs != DefaultPreAuthIPWindowMs {
					t.Errorf("PreAuthIPWindowMs default not applied: %d", c.PreAuthIPWindowMs)
				}
				if c.IdempotencyTTLSec != DefaultIdempotencyTTLSec {
					t.Errorf("IdempotencyTTLSec default not applied: %d", c.IdempotencyTTLSec)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := os.CreateTemp("", "authcfg-*.yaml")
			f.WriteString(tc.yaml)
			f.Close()
			defer os.Remove(f.Name())

			cfg, err := LoadConfig(f.Name())
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			tc.assert(t, cfg.Auth)
		})
	}
}

// PR-22AT: ProviderCC defaults must fill in MinPerKey when the yaml
// block is missing or explicitly zero, so the per-key fair-share floor
// is always at least 1 regardless of operator omission.
func TestProviderCCConfig_ApplyDefaults(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want int
	}{
		{
			name: "no provider_cc block falls back to default",
			yaml: "server:\n  port: 8080\nauth:\n  hmac_secret: x\n",
			want: DefaultProviderCCMinPerKey,
		},
		{
			name: "explicit zero is normalised to default",
			yaml: "server:\n  port: 8080\nauth:\n  hmac_secret: x\nprovider_cc:\n  min_per_key: 0\n",
			want: DefaultProviderCCMinPerKey,
		},
		{
			name: "explicit value passes through",
			yaml: "server:\n  port: 8080\nauth:\n  hmac_secret: x\nprovider_cc:\n  min_per_key: 3\n",
			want: 3,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := os.CreateTemp("", "providerccfg-*.yaml")
			f.WriteString(tc.yaml)
			f.Close()
			defer os.Remove(f.Name())

			cfg, err := LoadConfig(f.Name())
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if cfg.ProviderCC.MinPerKey != tc.want {
				t.Fatalf("ProviderCC.MinPerKey: got %d want %d", cfg.ProviderCC.MinPerKey, tc.want)
			}
		})
	}
}

func TestConfig_Addr(t *testing.T) {
	cfg := &Config{Server: ServerConfig{Port: 9090}}
	if cfg.Addr() != ":9090" {
		t.Errorf("expected :9090, got %s", cfg.Addr())
	}
}

func TestConfig_Addr_Default(t *testing.T) {
	cfg := &Config{Server: ServerConfig{Port: 80}}
	if cfg.Addr() != ":80" {
		t.Errorf("expected :80, got %s", cfg.Addr())
	}
}

func TestLoadConfig_EnvNotSet_ResolvesToEmpty(t *testing.T) {
	os.Unsetenv("TEST_SUB_VALUE")

	f, _ := os.CreateTemp("", "envplaceholder-*.yaml")
	f.WriteString("auth:\n  hmac_secret: test-hmac-fixture\nupstream:\n  api_key: ${TEST_SUB_VALUE}\n")
	f.Close()
	defer os.Remove(f.Name())

	cfg, err := LoadConfig(f.Name())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Unset env vars resolve to empty string so callers (redis without
	// AUTH, kms without KMS_KEY_ID, etc.) don't see the literal "${VAR}".
	if cfg.Upstream.APIKey != "" {
		t.Errorf("expected empty resolution, got %q", cfg.Upstream.APIKey)
	}
}

func TestLoadConfig_AdminPort(t *testing.T) {
	const yamlContent = `
server:
  port: 80
  admin_port: 9090
redis:
  addr: "localhost:6379"
auth:
  hmac_secret: test-hmac-fixture
`
	f, _ := os.CreateTemp("", "cfg-*.yaml")
	f.WriteString(yamlContent)
	f.Close()
	defer os.Remove(f.Name())

	cfg, err := LoadConfig(f.Name())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Server.AdminPort != 9090 {
		t.Errorf("expected AdminPort=9090, got %d", cfg.Server.AdminPort)
	}
}

func TestLoadConfig_InfrastructureFields(t *testing.T) {
	const yamlContent = `
auth:
  hmac_secret: test-hmac-fixture
redis:
  addr: "primary.redis:6379"
  cluster: false
kafka:
  brokers: "broker-1:9098,broker-2:9098"
  usage_topic: "usage.topic"
  request_topic: "request.topic"
  usage_hmac_required: true
  usage_hmac_key_id: "usage-key-a"
  usage_hmac_secret: "0123456789abcdef0123456789abcdef"
  batch_size: 200
  batch_ms: 25
  async: true
kms:
  key_id: "arn:aws:kms:us-east-1:123456789012:key/test"
  region: "us-east-1"
`
	f, _ := os.CreateTemp("", "infra-*.yaml")
	f.WriteString(yamlContent)
	f.Close()
	defer os.Remove(f.Name())

	cfg, err := LoadConfig(f.Name())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Redis.Addr != "primary.redis:6379" {
		t.Fatalf("expected Redis.Addr to be parsed, got %q", cfg.Redis.Addr)
	}
	if cfg.Kafka.Brokers != "broker-1:9098,broker-2:9098" {
		t.Fatalf("expected Kafka.Brokers CSV, got %q", cfg.Kafka.Brokers)
	}
	if cfg.Kafka.UsageTopic != "usage.topic" || cfg.Kafka.RequestTopic != "request.topic" {
		t.Fatalf("expected Kafka topics to be parsed, got %#v", cfg.Kafka)
	}
	if !cfg.Kafka.UsageHMACRequired || cfg.Kafka.UsageHMACKeyID != "usage-key-a" || cfg.Kafka.UsageHMACSecret != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("expected Kafka Usage HMAC config to be parsed, got %#v", cfg.Kafka)
	}
	if cfg.KMS.KeyID == "" || cfg.KMS.Region != "us-east-1" {
		t.Fatalf("expected KMS config to be parsed, got %#v", cfg.KMS)
	}
}

func TestLoadConfig_UsageHMACFailFast(t *testing.T) {
	tests := []struct {
		name      string
		kafkaYAML string
		wantErr   string
	}{
		{
			name:      "optional empty remains unsigned",
			kafkaYAML: "usage_hmac_required: false",
		},
		{
			name: "required complete",
			kafkaYAML: `usage_hmac_required: true
  usage_hmac_key_id: usage-key-a
  usage_hmac_secret: 0123456789abcdef0123456789abcdef`,
		},
		{
			name:      "required missing both",
			kafkaYAML: "usage_hmac_required: true",
			wantErr:   "KAFKA_USAGE_HMAC_KEY_ID",
		},
		{
			name: "required missing secret",
			kafkaYAML: `usage_hmac_required: true
  usage_hmac_key_id: usage-key-a`,
			wantErr: "KAFKA_USAGE_HMAC_SECRET",
		},
		{
			name:      "optional partial is rejected",
			kafkaYAML: "usage_hmac_key_id: usage-key-a",
			wantErr:   "must be configured together",
		},
		{
			name: "key id grammar is enforced",
			kafkaYAML: `usage_hmac_key_id: "bad key"
  usage_hmac_secret: 0123456789abcdef0123456789abcdef`,
			wantErr: "must match",
		},
		{
			name: "short secret is rejected",
			kafkaYAML: `usage_hmac_key_id: usage-key-a
  usage_hmac_secret: short-secret`,
			wantErr: "at least 32 bytes",
		},
		{
			name:      "4096-byte secret is accepted",
			kafkaYAML: "usage_hmac_key_id: usage-key-a\n  usage_hmac_secret: " + strings.Repeat("s", 4096),
		},
		{
			name:      "secret longer than 4096 bytes is rejected",
			kafkaYAML: "usage_hmac_key_id: usage-key-a\n  usage_hmac_secret: " + strings.Repeat("s", 4097),
			wantErr:   "must not exceed 4096 bytes",
		},
		{
			name: "secret whitespace is rejected instead of trimmed",
			kafkaYAML: `usage_hmac_key_id: usage-key-a
  usage_hmac_secret: " 0123456789abcdef0123456789abcdef"`,
			wantErr: "leading or trailing whitespace",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, err := os.CreateTemp("", "usage-hmac-config-*.yaml")
			if err != nil {
				t.Fatalf("CreateTemp: %v", err)
			}
			defer os.Remove(file.Name())
			content := "auth:\n  hmac_secret: test-hmac-fixture\nkafka:\n  " + tt.kafkaYAML + "\n"
			if _, err := file.WriteString(content); err != nil {
				t.Fatalf("WriteString: %v", err)
			}
			if err := file.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}

			_, err = LoadConfig(file.Name())
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("LoadConfig: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("LoadConfig error = %v, want substring %q", err, tt.wantErr)
			}
		})
	}
}
