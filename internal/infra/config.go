package infra

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Event backend names accepted by EventsConfig.Backend / GATEWAY_EVENT_BACKEND.
const (
	EventBackendKafka        = "kafka"
	EventBackendRedisStreams = "redis_streams"

	EventReliabilityBillingRequired = "billing_required"
	EventReliabilityBestEffort      = "best_effort"
)

// Config holds all gateway configuration.
type Config struct {
	// Environment names the deployment tier — "dev" / "staging" /
	// "production" (default "production" when both yaml + env are empty).
	// Drives plaintext-keypool / mock-mode gates: production refuses
	// both; non-production permits them so local devs need zero extra
	// env to bring the gateway up against a fresh checkout.
	//
	// Resolution order (highest wins): GATEWAY_ENV env > this yaml field
	// > "production". Production deployments leave the yaml blank and
	// inject GATEWAY_ENV via deployment manifest; local devs set
	// environment: "dev" in gateway.local.yaml and need no env at all.
	Environment string `yaml:"environment"`

	// Region is the deployment region label written into the latency
	// shadow Redis keys. GATEWAY_REGION env wins over this yaml field;
	// see internal/routing/region.go and design doc §5.2.1.
	Region string `yaml:"region"`

	// LogLevel sets the slog level. Allowed values:
	// "debug" / "info" / "warn" / "error". Empty defaults to "debug"
	// so local + production cold-starts have full step-by-step lifecycle
	// logs out of the box — operators can raise it later via this
	// field once they're confident the chain is healthy.
	//
	// Resolution order (highest wins): LOG_LEVEL env > this yaml field >
	// "debug". Keep env-override so emergency dial-down doesn't need a
	// config-file roll.
	LogLevel string `yaml:"log_level"`

	Server           ServerConfig           `yaml:"server"`
	Redis            RedisConfig            `yaml:"redis"`
	Postgres         PostgresConfig         `yaml:"postgres"`
	Kafka            KafkaConfig            `yaml:"kafka"`
	Events           EventsConfig           `yaml:"events"`
	KMS              KMSConfig              `yaml:"kms"`
	DedicatedKMS     DedicatedKMSConfig     `yaml:"dedicated_kms"`
	Upstream         UpstreamConfig         `yaml:"upstream"`
	Limits           LimitsConfig           `yaml:"limits"`
	Auth             AuthConfig             `yaml:"auth"`
	Testing          TestingConfig          `yaml:"testing"`
	Platform         PlatformDefaultsConfig `yaml:"platform"`
	CircuitBreaker   CircuitBreakerConfig   `yaml:"circuit_breaker"`
	ProviderPrecheck ProviderPrecheckConfig `yaml:"provider_precheck"`
	ProviderCC       ProviderCCConfig       `yaml:"provider_cc"`
	RateLimitCooling RateLimitCoolingConfig `yaml:"rate_limit_cooling"`
}

// RateLimitCoolingConfig tunes how long a key stays cooling after an upstream
// 429. An upstream Retry-After always wins; DefaultCooldownMs only applies when
// the 429 carried none. Static deploy-time knob (yaml), not hot-reloaded.
type RateLimitCoolingConfig struct {
	DefaultCooldownMs int64 `yaml:"default_cooldown_ms"`
}

// DefaultRateLimitCooldownMs keeps the historical hard-coded 60s.
const DefaultRateLimitCooldownMs = 60_000

// ApplyDefaults fills zero/negative values with the historical default.
func (c *RateLimitCoolingConfig) ApplyDefaults() {
	if c.DefaultCooldownMs <= 0 {
		c.DefaultCooldownMs = DefaultRateLimitCooldownMs
	}
}

// ProviderCCConfig carries deploy-time tunables for provider concurrency
// fair-sharing (PR-22AT). The per-policy provider-total cap still flows
// from control-plane EffectivePolicy; only the per-key floor lives here
// because it is a global semantic knob, not a per-provider rate.
type ProviderCCConfig struct {
	// MinPerKey is the floor in the effective per-key cap formula
	// max(min_per_key, ceil(provider_total / N_active)). Guarantees each
	// active upstream key at least this many concurrent slots even when
	// the provider total can't divide evenly. Default 1 (every key gets
	// at least one slot); raise per deployment if you want a softer
	// fair-share semantic.
	MinPerKey int `yaml:"min_per_key"`
}

const DefaultProviderCCMinPerKey = 1

// ApplyDefaults fills zero-value fields with safe production defaults.
func (c *ProviderCCConfig) ApplyDefaults() {
	if c.MinPerKey <= 0 {
		c.MinPerKey = DefaultProviderCCMinPerKey
	}
}

// PostgresConfig holds the shared-with-publisher PG connection settings used
// by the L2 event outbox. Empty DSN ⇒ outbox disabled (dev / test mode);
// production wiring fail-closes if DSN is empty (see wire_observe.go).
//
// Pool sizing is conservative because the outbox is a low-QPS fallback:
// 99%+ of events land in Kafka L1, so the worker only needs a few
// connections to drain the rare backlog.
type PostgresConfig struct {
	// DSN is a postgres URI (postgres://user:pwd@host:5432/db?sslmode=...).
	// Typically injected via "${POSTGRES_DSN}" env interpolation.
	DSN string `yaml:"dsn"`
	// MaxConns caps the pool; default 8 (gateway has 2 active callers:
	// outbox writer on the hot fallback path, retry worker on the slow path).
	MaxConns int `yaml:"max_conns"`
	// MinConns keeps a warm baseline so the first failover hit doesn't
	// pay TCP+TLS setup latency. Default 2.
	MinConns int `yaml:"min_conns"`
	// ConnectTimeoutMs caps a single TCP+auth handshake; default 3000ms.
	ConnectTimeoutMs int `yaml:"connect_timeout_ms"`
	// MaxConnIdleSec recycles connections idle for this long. Default 300s.
	MaxConnIdleSec int `yaml:"max_conn_idle_sec"`
	// MaxConnLifetimeSec caps absolute connection age (defeats stale
	// server-side state, helps with rolling PG restarts). Default 1800s.
	MaxConnLifetimeSec int `yaml:"max_conn_lifetime_sec"`
	// HealthCheckIntervalMs is how often pgxpool pings idle conns.
	// Default 30000ms.
	HealthCheckIntervalMs int `yaml:"health_check_interval_ms"`
}

const (
	DefaultPostgresMaxConns              = 8
	DefaultPostgresMinConns              = 2
	DefaultPostgresConnectTimeoutMs      = 3000
	DefaultPostgresMaxConnIdleSec        = 300
	DefaultPostgresMaxConnLifetimeSec    = 1800
	DefaultPostgresHealthCheckIntervalMs = 30000
)

// ApplyDefaults fills zero-value fields with safe production defaults.
func (c *PostgresConfig) ApplyDefaults() {
	if c.MaxConns == 0 {
		c.MaxConns = DefaultPostgresMaxConns
	}
	if c.MinConns == 0 {
		c.MinConns = DefaultPostgresMinConns
	}
	if c.ConnectTimeoutMs == 0 {
		c.ConnectTimeoutMs = DefaultPostgresConnectTimeoutMs
	}
	if c.MaxConnIdleSec == 0 {
		c.MaxConnIdleSec = DefaultPostgresMaxConnIdleSec
	}
	if c.MaxConnLifetimeSec == 0 {
		c.MaxConnLifetimeSec = DefaultPostgresMaxConnLifetimeSec
	}
	if c.HealthCheckIntervalMs == 0 {
		c.HealthCheckIntervalMs = DefaultPostgresHealthCheckIntervalMs
	}
}

// AuthConfig holds tunable parameters for the auth chain's IP / abuse /
// idempotency layers. All fields used to be hard-coded constants; they are
// promoted here so different deployments (with / without front WAF, etc.)
// can tune the defenses without recompile. Zero values keep the historical
// hard-coded defaults so unset yaml stays backward-compatible.
type AuthConfig struct {
	// PreAuthIPRPM is the per-IP request budget enforced BEFORE the key is
	// validated. Token-bucket implemented in-process (per-pod), so this is
	// a soft floor — the real DDoS defense should live in a front WAF.
	// Default 60 / 5min. Set to 0 to disable.
	PreAuthIPRPM      int `yaml:"pre_auth_ip_rpm"`
	PreAuthIPWindowMs int `yaml:"pre_auth_ip_window_ms"`

	// AbuseFailThreshold is the count of 401/403 failures per AbuseWindowSec
	// per IP that triggers an auto-ban for AbuseBanTTLSec. Default 20/300/3600.
	AbuseFailThreshold int `yaml:"abuse_fail_threshold"`
	AbuseWindowSec     int `yaml:"abuse_window_sec"`
	AbuseBanTTLSec     int `yaml:"abuse_ban_ttl_sec"`

	// IdempotencyTTLSec is how long a successful idempotent response is
	// retained for replay on retry. Default 86400 (24h). Industry consensus
	// (Stripe / OpenAI default).
	IdempotencyTTLSec int `yaml:"idempotency_ttl_sec"`

	// HMACSecret is the shared HMAC-SHA256 secret used by KeyValidator to
	// hash incoming user API keys before Redis KeyMeta lookup. MUST match
	// the value control-server hashes with — both sides share the same
	// secret, neither knows the raw user keys after issuance.
	//
	// Sourced from yaml `auth.hmac_secret` with `${ENV}` interpolation, so
	// the cleartext secret can be injected at deploy time via the
	// HMAC_SECRET env var without committing it. Empty value at startup
	// is a hard error (LoadConfig fails) so a missing env var can't
	// silently demote the digest.
	//
	// 2026-05-16: restored after a temporary revert.
	HMACSecret string `yaml:"hmac_secret"`
}

// AuthDefaults are the historical hard-coded constants promoted here for
// reference. They are applied at runtime when AuthConfig fields are zero.
const (
	DefaultPreAuthIPRPM      = 60
	DefaultPreAuthIPWindowMs = 300000 // 5 min
	DefaultAbuseFailThresh   = 20
	DefaultAbuseWindowSec    = 300   // 5 min
	DefaultAbuseBanTTLSec    = 3600  // 1 h
	DefaultIdempotencyTTLSec = 86400 // 24 h
)

// ApplyDefaults fills zero-value fields with safe production defaults.
// Called by LoadConfig after yaml parse so downstream wiring sees fully
// resolved values.
func (c *AuthConfig) ApplyDefaults() {
	if c.PreAuthIPRPM == 0 {
		c.PreAuthIPRPM = DefaultPreAuthIPRPM
	}
	if c.PreAuthIPWindowMs == 0 {
		c.PreAuthIPWindowMs = DefaultPreAuthIPWindowMs
	}
	if c.AbuseFailThreshold == 0 {
		c.AbuseFailThreshold = DefaultAbuseFailThresh
	}
	if c.AbuseWindowSec == 0 {
		c.AbuseWindowSec = DefaultAbuseWindowSec
	}
	if c.AbuseBanTTLSec == 0 {
		c.AbuseBanTTLSec = DefaultAbuseBanTTLSec
	}
	if c.IdempotencyTTLSec == 0 {
		c.IdempotencyTTLSec = DefaultIdempotencyTTLSec
	}
}

// CircuitBreakerConfig overrides the four ScopedCB layer thresholds. Any
// ProviderPrecheckConfig controls startup-time validation of provider api_type.
// PR-22R.1: invalid providers (empty / unknown api_type) are no longer
// silently re-routed to openai-compatible — they're rejected from the
// profile registry. Strict decides whether the gateway fails to start on
// any rejection (production default) or continues with reduced provider
// pool (dev default).
//
// Tri-state Strict (nil pointer) means "derive from environment":
//   - Environment == "production" → strict=true (fail-close)
//   - Environment == "dev" / "staging" / empty → strict=false (warn + skip)
//
// Set Strict explicitly in yaml to override the env-derived default —
// useful for staging deployments that want the production behaviour.
type ProviderPrecheckConfig struct {
	Strict *bool `yaml:"strict,omitempty"`
}

// zero-valued field falls back to the runtime default in scoped_cb.go. Used
// in dev to shorten the 30s/60s/120s/300s open durations so iteration is not
// blocked after injecting upstream failures.
type CircuitBreakerConfig struct {
	KeyRoute CBLayerConfig `yaml:"key_route"`
	// PR-22AU+AW+AY: AccountModel layer was retired; promotion now jumps
	// key_route → provider_model directly. yaml fragments still carrying
	// an `account_model:` block are silently ignored.
	ProviderModel CBLayerConfig `yaml:"provider_model"`
	ProviderEndpt CBLayerConfig `yaml:"provider_endpoint"`
}

// CBLayerConfig is the per-layer circuit-breaker tuning surface. Field names
// mirror runtime.CBConfig, but every field is optional; zero values keep the
// hard-coded default for that layer.
type CBLayerConfig struct {
	Window         int `yaml:"window"`
	FailThreshold  int `yaml:"fail_threshold"`
	MinRequests    int `yaml:"min_requests"`
	RecoveryCount  int `yaml:"recovery_count"`
	OpenDurationMs int `yaml:"open_duration_ms"`
	ProbeLimit     int `yaml:"probe_limit"`
	// QuarantineDurationMs caps how long an entry stays quarantined after an
	// auth-class failure (401, account disabled). PR-22AP: zero falls back to
	// the 30s in-code default so a transient upstream auth blip doesn't
	// permanently kill a key. Set higher (e.g. 86400000) to keep truly
	// revoked keys locked for longer between probe attempts.
	QuarantineDurationMs int `yaml:"quarantine_duration_ms"`
	// MirrorTTLBaseMs is the Redis-mirror per-key base TTL.  PR-22AS: the
	// gw:health:state:{scope}:{key} Redis key gets SET EX with effective
	// TTL = MirrorTTLBaseMs * 2^(consecutive_opens-1), capped at
	// MirrorTTLMaxMultiplier.  Zero falls back to per-layer in-code defaults
	// (60s/120s/300s/600s for kr/am/pm/pe).
	MirrorTTLBaseMs int `yaml:"mirror_ttl_base_ms"`
	// MirrorTTLMaxMultiplier caps the exponential-backoff multiplier so a
	// permanently-down upstream's mirror TTL doesn't grow unbounded. Zero
	// means use the in-code default (32x at keyRoute, decreasing per layer).
	MirrorTTLMaxMultiplier int `yaml:"mirror_ttl_max_multiplier"`
}

// EventsConfig selects the gateway-event emit backend. Set Backend="kafka"
// (default, production) or "redis_streams" (local dev / MVP without Kafka).
// Stream max-len approximately bounds Redis memory when using redis_streams;
// 0 means unbounded. YAML defaults are overridden by env GATEWAY_EVENT_BACKEND
// if set.
type EventsConfig struct {
	Backend               string               `yaml:"backend"`
	ReliabilityMode       string               `yaml:"reliability_mode"`
	StreamsMaxLen         int64                `yaml:"streams_max_len"`
	RawBodyEventEnabled   bool                 `yaml:"raw_body_event_enabled"`
	RawBodyCaptureEnabled bool                 `yaml:"raw_body_capture_enabled"`
	RawBodyCapturePolicy  RawBodyCapturePolicy `yaml:"raw_body_capture_policy"`
	// RawBodyInlineBytes is the maximum scrubbed payload size that may be
	// encoded inline (base64 in the Kafka message body). Anything larger
	// gets uploaded to external storage (S3/file) with only the URI on
	// the wire. 0 → package default (see observe.DefaultRawBodyInlineBytes,
	// 4 KB). Lowered from 256 KB → 4 KB at PR-3 (2026-05-25) so 100%
	// raw body capture doesn't bloat the Kafka topic with multi-KB
	// payloads — Kafka is for low-latency metadata,bulk content stays
	// on object storage. Tunable for test environments via env
	// GATEWAY_RAW_BODY_INLINE_BYTES.
	RawBodyInlineBytes int `yaml:"raw_body_inline_bytes"`
	// RawBodySSEMode (PR-2, 2026-05-25). "hybrid" (default) buffers
	// SSE frames per-rc and emits ONE aggregate RawBodyEvent per side
	// at stream terminal; failure streams ALSO emit N frame_ref events
	// referencing (offset, length) into the aggregate so per-frame
	// timing forensics is preserved on the path that needs it.
	// "per_frame" is the pre-PR-2 legacy: 1 RawBodyEvent per SSE
	// frame on each side — 500× more events on the wire. Kept as an
	// escape hatch for debug / rollback. Unknown values fall back to
	// hybrid (defensive: typo in yaml shouldn't sink an SSE deploy).
	RawBodySSEMode            string             `yaml:"raw_body_sse_mode"`
	RawBodySSEMaxBytesPerSide int                `yaml:"raw_body_sse_max_bytes_per_side"`
	RawBodyExternalDir        string             `yaml:"raw_body_external_dir"`
	RawBodyExternalS3         RawBodyS3Config    `yaml:"raw_body_external_s3"`
	RawBodyDrain              RawBodyDrainConfig `yaml:"raw_body_drain"`
}

func (c EventsConfig) EffectiveRawBodyCaptureEnabled() bool {
	return c.RawBodyEventEnabled && c.RawBodyCaptureEnabled
}

// ApplyDefaults fills the raw-body capture policy defaults without changing
// the top-level enable gates. The global gate still lives in
// EffectiveRawBodyCaptureEnabled(); this method only prepares the policy
// compiler inputs when that gate is later opened.
func (c *EventsConfig) ApplyDefaults() {
	if c == nil {
		return
	}
	c.RawBodyCapturePolicy.ApplyDefaults()
}

// RawBodyCapturePolicy configures the runtime raw-body capture decision layer.
// The top-level raw-body enable gates still control whether the policy runs at
// all; this struct only shapes the per-request admit/deny decision beneath that
// total gate.
type RawBodyCapturePolicy struct {
	CaptureClientRequest      bool     `yaml:"capture_client_request"`
	CaptureUpstreamRequest    bool     `yaml:"capture_upstream_request"`
	CaptureUpstreamResponse   bool     `yaml:"capture_upstream_response"`
	CaptureClientResponse     bool     `yaml:"capture_client_response"`
	SampleRatePermille        int      `yaml:"sample_rate_permille"`
	CaptureSuccess            bool     `yaml:"capture_success"`
	CaptureFailures           bool     `yaml:"capture_failures"`
	CaptureErrorsOnly         bool     `yaml:"capture_errors_only"`
	IncludePaths              []string `yaml:"include_paths"`
	ExcludePaths              []string `yaml:"exclude_paths"`
	TenantLabelKey            string   `yaml:"tenant_label_key"`
	TenantAllowlist           []string `yaml:"tenant_allowlist"`
	TenantDenylist            []string `yaml:"tenant_denylist"`
	GuaranteedCaptureTenants  []string `yaml:"guaranteed_capture_tenants"`
	GuaranteedCaptureProducts []string `yaml:"guaranteed_capture_products"`
	RetentionClass            string   `yaml:"retention_class"`

	captureClientRequestSet    bool
	captureUpstreamRequestSet  bool
	captureUpstreamResponseSet bool
	captureClientResponseSet   bool
	sampleRateSet              bool
	captureSuccessSet          bool
	captureFailuresSet         bool
	captureErrorsOnlySet       bool
	retentionClassSet          bool
}

func (c *RawBodyCapturePolicy) UnmarshalYAML(value *yaml.Node) error {
	type rawBodyCapturePolicyAlias RawBodyCapturePolicy
	var aux struct {
		rawBodyCapturePolicyAlias `yaml:",inline"`
	}
	if err := value.Decode(&aux); err != nil {
		return err
	}
	*c = RawBodyCapturePolicy(aux.rawBodyCapturePolicyAlias)
	for i := 0; i+1 < len(value.Content); i += 2 {
		key := value.Content[i].Value
		switch key {
		case "capture_client_request":
			c.captureClientRequestSet = true
		case "capture_upstream_request":
			c.captureUpstreamRequestSet = true
		case "capture_upstream_response":
			c.captureUpstreamResponseSet = true
		case "capture_client_response":
			c.captureClientResponseSet = true
		case "sample_rate_permille":
			c.sampleRateSet = true
		case "capture_success":
			c.captureSuccessSet = true
		case "capture_failures":
			c.captureFailuresSet = true
		case "capture_errors_only":
			c.captureErrorsOnlySet = true
		case "retention_class":
			c.retentionClassSet = true
		}
	}
	return nil
}

// ApplyDefaults keeps the policy in the "all open" state unless an operator
// explicitly narrows it. This lets the total gate remain the only switch that
// can turn raw-body capture fully off.
func (c *RawBodyCapturePolicy) ApplyDefaults() {
	if c == nil {
		return
	}
	if !c.captureClientRequestSet {
		c.CaptureClientRequest = true
	}
	if !c.captureUpstreamRequestSet {
		c.CaptureUpstreamRequest = true
	}
	if !c.captureUpstreamResponseSet {
		c.CaptureUpstreamResponse = true
	}
	if !c.captureClientResponseSet {
		c.CaptureClientResponse = true
	}
	if !c.sampleRateSet {
		c.SampleRatePermille = 1000
	}
	if !c.captureSuccessSet && !c.captureFailuresSet && !c.captureErrorsOnlySet {
		c.CaptureSuccess = true
		c.CaptureFailures = true
	}
	if !c.retentionClassSet && c.RetentionClass == "" {
		c.RetentionClass = "hot_30d"
	}
}

// RawBodyS3Config configures S3 as the external storage backend for >256KB
// raw-body payloads. When Bucket is non-empty, the gateway uses S3 (not the
// local file store) regardless of RawBodyExternalDir. SSEMode/KMSKeyID apply
// per-upload. Empty bucket = S3 disabled; fall back to file store if dir set.
type RawBodyS3Config struct {
	Bucket   string `yaml:"bucket"`
	Region   string `yaml:"region"`
	Prefix   string `yaml:"prefix"`
	SSEMode  string `yaml:"sse_mode"` // "", "AES256", or "aws:kms"
	KMSKeyID string `yaml:"kms_key_id"`
}

// RawBodyDrainConfig tunes the BufferedEmitter drain worker pool that
// performs the deferred S3/file uploads + Kafka forwards for raw-body events.
type RawBodyDrainConfig struct {
	Workers    int `yaml:"workers"`        // default 1 (file) / 4 (S3)
	PutTimeout int `yaml:"put_timeout_ms"` // per-upload deadline in ms; 0 = unbounded
}

// PlatformDefaultsConfig holds platform-level defaults used when Redis has no platform config.
// These values are sourced from gateway.yaml and passed to ConfigLoader.SetDefaultPlatform.
type PlatformDefaultsConfig struct {
	PlatformRPM     int    `yaml:"platform_rpm"`
	PlatformCC      int    `yaml:"platform_cc"`
	DefaultStrategy string `yaml:"default_strategy"`
	// T57: DefaultMarkup removed from cold-start yaml. Gateway does not
	// compute prices; billing math lives in control-server.
	DefaultTimeoutMs    int `yaml:"default_timeout_ms"`
	StreamTimeoutMs     int `yaml:"stream_timeout_ms"`
	FirstTokenTimeoutMs int `yaml:"first_token_timeout_ms"`
	// StreamIdleTimeoutMs caps silence after the first token (default 300000).
	// Bifrost-aligned: comment keepalives reset until finish_reason. Negative
	// disables. Hot-reloadable via PlatformConfig when published.
	StreamIdleTimeoutMs int `yaml:"stream_idle_timeout_ms"`
	// StreamUsageDrainMs short-tail buffered usage drain after idle/hard cut
	// (default 5000). Negative disables.
	StreamUsageDrainMs int `yaml:"stream_usage_drain_ms"`
	// StreamUsageDrainMaxConcurrent process-wide drain semaphore (default 64).
	StreamUsageDrainMaxConcurrent int `yaml:"stream_usage_drain_max_concurrent"`
	AttemptTimeoutMs              int `yaml:"attempt_timeout_ms"`
	MaxBodySize                   int `yaml:"max_body_size"`

	// AnthropicFallbackMaxOutputTokens is the cap the gateway fills in when
	// a cross-protocol request (OpenAI/Gemini → Anthropic) does NOT carry
	// max_tokens AND the resolved upstream model's ModelCatalog.MaxOutput
	// is also unknown. Anthropic's Messages API requires max_tokens, so a
	// value must be filled — picking too low truncates long outputs, too
	// high inflates the quota pre-reserve (OpenRouter "budget trap"). 8192
	// is the transitional middle ground. Per-model max_output (when
	// available via ModelCatalog) caps this further; see convert/anthropic.go.
	// Cold-start default lives in yaml; runtime override via control-plane
	// is deliberately NOT wired so this stays a deploy-time knob.
	AnthropicFallbackMaxOutputTokens int `yaml:"anthropic_fallback_max_output_tokens"`

	// MaxFallbackDepth caps how many model-layer fallback hops the planner
	// will follow when expanding ModelCatalog.FallbackModels. 0 disables
	// cross-model fallback entirely (the most conservative). Production
	// default is 2 so a primary failure can degrade to one or two cheaper
	// alternatives before giving up.
	MaxFallbackDepth int `yaml:"max_fallback_depth"`

	// RetryBudget gives executor explicit attempt / time budgets. Used by
	// PlatformApplier.Apply at startup + hot reload. Zero values fall back
	// to configsync.DefaultRetryBudget* (2 / 3 / 5000ms).
	RetryBudget RetryBudgetDefaults `yaml:"retry_budget"`

	// DefaultRoutePolicy is the platform-level fallback for RoutePolicy
	// fields not explicitly set on a request or route. Most importantly
	// it controls AllowFallback (default-deny historically; B8 flips to
	// true).
	DefaultRoutePolicy DefaultRoutePolicyConfig `yaml:"default_route_policy"`

	// DisclosurePolicyMode chooses the platform's default disclosure mode
	// when none is set in Redis platform config. "anonymized" (default)
	// hides upstream provider details from end-user responses; "debug"
	// exposes everything; "transparent" / "custom" are intermediate. See
	// configsync/disclosure.go for the full matrix.
	DisclosurePolicyMode string `yaml:"disclosure_policy_mode"`
}

// RetryBudgetDefaults mirrors configsync.RetryBudgetConfig as the yaml
// surface so operators can configure budgets without touching the runtime
// struct.
type RetryBudgetDefaults struct {
	MaxKeysPerProvider int   `yaml:"max_keys_per_provider"`
	MaxProviders       int   `yaml:"max_providers"`
	TotalWallTimeMs    int64 `yaml:"total_wall_time_ms"`
}

// DefaultRoutePolicyConfig is the platform-level RoutePolicy fallback.
// Currently exposes only the high-impact AllowFallback flag; other fields
// can be added incrementally without breaking existing yaml.
type DefaultRoutePolicyConfig struct {
	// AllowFallback toggles whether the planner expands fallback_model
	// chains by default. Historically default-deny (false); B8 flips the
	// default to true so a token-forwarding platform's "users do not see
	// provider" promise actually survives upstream outages.
	AllowFallback *bool `yaml:"allow_fallback"`
}

// RedisConfig holds Redis connection settings.
type RedisConfig struct {
	Addr     string `yaml:"addr"`
	Password string `yaml:"password"`
	DB       int    `yaml:"db"`
	Cluster  bool   `yaml:"cluster"`
	// CallTimeoutMs caps the deadline applied to every short-lived
	// Redis call (Get/Set/Eval/H*/Incr/...). Default 200ms — the
	// hot-path SLO knob so a slow Redis bails out fast and §A7
	// fail-open logic can kick in. Set to -1 to disable (only network
	// timeouts below remain).
	CallTimeoutMs int `yaml:"call_timeout_ms"`
	// DialTimeoutMs caps TCP/TLS handshake on a new connection.
	// Default 2000ms.
	DialTimeoutMs int `yaml:"dial_timeout_ms"`
	// ReadTimeoutMs caps socket read on an established connection.
	// Default 500ms. Catches stuck Redis (server hang on hot key).
	ReadTimeoutMs int `yaml:"read_timeout_ms"`
	// WriteTimeoutMs caps socket write. Default 500ms.
	WriteTimeoutMs int `yaml:"write_timeout_ms"`
	// PoolSize 是单个 Redis 节点的连接池上限(cluster 模式下按 per-node 生效)。
	// 默认 200。go-redis 自带默认 10×GOMAXPROCS,4 核机只有 40,
	// 网关从 100→10万用户量级时会成为隐藏 hardcap;到 1 万 QPS 量级
	// 应调到 400~800,密集 SSE 场景再上探。
	PoolSize int `yaml:"pool_size"`
	// MinIdleConns 是预热并保持的空闲连接下限,避免冷启动/突发流量打满
	// 时全部走新建连接路径(TCP+TLS 握手 + Auth)。默认 40,通常设
	// PoolSize 的 ~20%。 <= 0 走默认。
	MinIdleConns int `yaml:"min_idle_conns"`
	// PoolTimeoutMs 是等待空闲连接的最大时间(连接池全满时)。默认
	// 4000ms。设小一点能在 Redis 抖动时让请求快速失败、触发 §A7
	// fail-open,而不是排队堆积;但比 ReadTimeout+1s 更小没意义
	// (go-redis 内部下限)。
	PoolTimeoutMs int `yaml:"pool_timeout_ms"`
	// ConnMaxLifetimeMs 单连接最长存活时间,过期后池子重建。默认
	// 1800000ms(30min)。主要防 ElastiCache/Sentinel 后端漂移时
	// 旧连接挂在已迁移的节点上,定期回收强制重连后端选举结果。
	// 设 0 关闭(连接永不主动回收,只靠 ConnMaxIdleTime/网络错误)。
	ConnMaxLifetimeMs int `yaml:"conn_max_lifetime_ms"`
}

// KafkaConfig holds Kafka/MSK connection settings.
// Brokers is a comma-separated CSV (e.g. "broker-1:9098,broker-2:9098"),
// typically injected via "${KAFKA_BROKERS}" YAML interpolation.
//
// Mode is the single switch for "跨 VPC 安全连接 vs 同 VPC 裸连"
// (2026-05-16). Switching modes is a config-only change; reverting is also
// config-only. Both paths share all other settings.
//
//   - "plaintext" (default): bare TCP, no SASL, no TLS. Same as historical
//     behaviour; fine for local dev and same-VPC clusters without auth.
//   - "secure": SASL_SSL + SCRAM-SHA-512 + TLS. Required for Amazon MSK
//     multi-VPC private connectivity and any production cluster with auth.
type KafkaConfig struct {
	Mode    string `yaml:"mode"` // "plaintext" (default) | "secure"
	Brokers string `yaml:"brokers"`
	// Audit Phase 7B (2026-05-24): error_topic / process_topic removed —
	// ErrorEvent / ProcessEvent retired entirely.
	UsageTopic   string `yaml:"usage_topic"`
	RequestTopic string `yaml:"request_topic"`
	OpsTopic     string `yaml:"ops_topic"`
	RawBodyTopic string `yaml:"raw_body_topic"`
	// UsageEvent application authentication is independent from Kafka's
	// network transport mode. Production deploys should set Required=true and
	// inject a dedicated key id + secret through the corresponding env-backed
	// yaml fields.
	UsageHMACRequired bool   `yaml:"usage_hmac_required"`
	UsageHMACKeyID    string `yaml:"usage_hmac_key_id"`
	UsageHMACSecret   string `yaml:"usage_hmac_secret"`
	BatchSize         int    `yaml:"batch_size"`
	BatchMs           int    `yaml:"batch_ms"`
	Async             bool   `yaml:"async"`
	// Username / Password are SCRAM credentials. Read only when Mode="secure".
	// Source them via ${ENV} interpolation in yaml so the cleartext password
	// never lands in version control. Ignored when Mode != "secure".
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// KMSConfig holds vendor-apikey decryption settings. Two modes (mirrors the
// terminology used for the user-key hashing layer, so operators see the
// same vocabulary across the two security planes):
//
//  1. AWS KMS — set KeyID (or KMS_KEY_ID env) + Region. Strongest;
//     IAM-isolated. Production default when AWS KMS reachable.
//
//  2. HMAC-SHA256 (shared secret) — set HMACSecret (or KMS_HMAC_SECRET
//     env). Gateway derives an AES-256 key via HKDF-SHA256 from the
//     secret and decrypts `enc:local:<base64>` payloads with AES-GCM.
//     Used when AWS KMS is unreachable (跨 VPC) or for dev / migration.
//     The same secret MUST be configured on control-server's side.
//
// Empty for both ⇒ plaintext fallback. Production fail-closes unless
// GATEWAY_ALLOW_PLAINTEXT_KEYS=true. See wire_infra.go selection logic.
//
// 2026-05-16 renamed: LocalSecretProd / LocalSecretTest collapsed into
// a single HMACSecret field. Per-env split was redundant once env-var
// injection became the standard (deployment system picks the value).
type KMSConfig struct {
	// KeyID, when non-empty (yaml or KMS_KEY_ID env), selects AWS KMS as
	// the apikey decryptor. Production default when AWS KMS is reachable.
	KeyID  string `yaml:"key_id"`
	Region string `yaml:"region"`
	// HMACSecret, when non-empty AND KeyID is empty, selects the HMAC-SHA256
	// shared-secret path (HKDF-SHA256 → AES-256-GCM). Inject via the
	// KMS_HMAC_SECRET env var so the cleartext value never lands in
	// version control. Must match control-server's `kms.hmac_secret`
	// byte-for-byte, otherwise apikey ciphertext won't decrypt.
	//
	// Selection (2026-05-16):
	//   KeyID non-empty   ⇒ AWS KMS
	//   KeyID empty + HMACSecret non-empty ⇒ HMAC-SHA256
	//   both empty        ⇒ startup fatal (unless GATEWAY_ALLOW_PLAINTEXT_KEYS=true)
	HMACSecret string `yaml:"hmac_secret"`
}

// DedicatedKMSConfig selects only the user-dedicated upstream credential
// decryptor. This is intentionally separate from KMSConfig, which still
// controls the ordinary shared keypool decryptor.
type DedicatedKMSConfig struct {
	Provider        string `yaml:"provider"`
	KeyID           string `yaml:"key_id"`
	Region          string `yaml:"region"`
	Endpoint        string `yaml:"endpoint"`
	AccessKeyID     string `yaml:"access_key_id"`
	AccessKeySecret string `yaml:"access_key_secret"`
	SecurityToken   string `yaml:"security_token"`
	HMACSecret      string `yaml:"hmac_secret"`
}

// ServerConfig holds HTTP server settings.
type ServerConfig struct {
	Port          int `yaml:"port"`
	ReadTimeoutMs int `yaml:"read_timeout_ms"`
	// ReadHeaderTimeoutMs caps the time a single client is allowed to send
	// its request headers — the Slowloris defense. Without this, a hostile
	// client can hold a connection open indefinitely by dribbling header
	// bytes a few at a time. Default 10000 (10s) is well above any
	// legitimate header-roundtrip even on bad networks while keeping a
	// single attacker socket from monopolising a worker. Zero ⇒ use
	// http.Server's default (no header-specific cap), use the explicit
	// default unless this is intentional.
	ReadHeaderTimeoutMs int      `yaml:"read_header_timeout_ms"`
	WriteTimeoutMs      int      `yaml:"write_timeout_ms"`
	IdleTimeoutMs       int      `yaml:"idle_timeout_ms"`  // Keep-Alive idle timeout, default 120000
	MaxHeaderBytes      int      `yaml:"max_header_bytes"` // max request header size, default 65536
	AdminPort           int      `yaml:"admin_port"`       // internal metrics/pprof port, default 8081
	TrustedProxies      []string `yaml:"trusted_proxies"`
}

const (
	DefaultServerPort                = 80
	DefaultServerReadTimeoutMs       = 60_000
	DefaultServerReadHeaderTimeoutMs = 10_000
	DefaultServerWriteTimeoutMs      = 300_000
	DefaultServerIdleTimeoutMs       = 120_000
	DefaultServerMaxHeaderBytes      = 65_536
	DefaultServerAdminPort           = 8081
	DefaultMaxBodySize               = 10 * 1024 * 1024
	DefaultMaxEstimateInputBytes     = 64 * 1024
	DefaultEstimateChunkBytes        = 4 * 1024
	DefaultLocalQPS                  = 1000
)

// ApplyDefaults fills unset server fields with the production defaults listed
// in config/gateway.yaml. Gateway treats zero as "not configured" for these
// fields; callers cannot use zero to disable HTTP timeouts.
func (c *ServerConfig) ApplyDefaults() {
	if c == nil {
		return
	}
	if c.Port == 0 {
		c.Port = DefaultServerPort
	}
	if c.ReadTimeoutMs <= 0 {
		c.ReadTimeoutMs = DefaultServerReadTimeoutMs
	}
	if c.ReadHeaderTimeoutMs <= 0 {
		c.ReadHeaderTimeoutMs = DefaultServerReadHeaderTimeoutMs
	}
	if c.WriteTimeoutMs <= 0 {
		c.WriteTimeoutMs = DefaultServerWriteTimeoutMs
	}
	if c.IdleTimeoutMs <= 0 {
		c.IdleTimeoutMs = DefaultServerIdleTimeoutMs
	}
	if c.MaxHeaderBytes <= 0 {
		c.MaxHeaderBytes = DefaultServerMaxHeaderBytes
	}
	if c.AdminPort == 0 {
		c.AdminPort = DefaultServerAdminPort
	}
}

// UpstreamConfig holds upstream provider settings.
type UpstreamConfig struct {
	BaseURL             string `yaml:"base_url"`
	APIKey              string `yaml:"api_key"`
	TimeoutMs           int    `yaml:"timeout_ms"`
	StreamTimeoutMs     int    `yaml:"stream_timeout_ms"`
	FirstTokenTimeoutMs int    `yaml:"first_token_timeout_ms"`
	// ProviderFirstTokenTimeoutMs overrides first_token_timeout_ms per upstream
	// provider_id (e.g. zhipu-glm-958c11ad: 60000). A positive entry wins over
	// the global first-token timeout for that provider's streaming requests;
	// absent/<=0 falls back to the global value. Gateway-local knob — not part
	// of the Redis-driven PlatformConfig.
	ProviderFirstTokenTimeoutMs map[string]int `yaml:"provider_first_token_timeout_ms"`
	// ProviderStreamIdleTimeoutMs overrides platform/global stream idle
	// timeout per provider_id. Gateway-local; not Redis-driven.
	ProviderStreamIdleTimeoutMs map[string]int `yaml:"provider_stream_idle_timeout_ms"`
	// MaxResponseBytes caps the size of a non-streaming upstream response
	// body. Streams are unaffected (they pipe through). Default 50 MiB
	// (DefaultUpstreamMaxResponseBytes); set to a negative value to
	// disable explicitly (benchmarks only — production should keep the
	// cap). See BUG-10 / probe-064.
	MaxResponseBytes int `yaml:"max_response_bytes"`

	// ErrorBodyLogCapBytes bounds how many bytes of an upstream 4xx/5xx
	// response are inspected to build the redacted structural log summary.
	// The raw body never lands in slog. 0 ⇒ code default (64 KiB).
	// Negative ⇒ unlimited inspection (not recommended on a hot path).
	ErrorBodyLogCapBytes int `yaml:"error_body_log_cap_bytes"`
}

// DefaultUpstreamMaxResponseBytes is the cold-start cap for non-streaming
// upstream response bodies. Mirrors upstream/transport.go's internal default.
const DefaultUpstreamMaxResponseBytes = 52_428_800 // 50 MiB

// LimitsConfig holds rate limiting and size settings.
type LimitsConfig struct {
	MaxBodySize           int `yaml:"max_body_size"`
	MaxEstimateInputBytes int `yaml:"max_estimate_input_bytes"`
	EstimateChunkBytes    int `yaml:"estimate_chunk_bytes"`
	LocalQPS              int `yaml:"local_qps"`
}

// ApplyDefaults fills unset request-limit fields with production defaults.
func (c *LimitsConfig) ApplyDefaults() {
	if c == nil {
		return
	}
	if c.MaxBodySize <= 0 {
		c.MaxBodySize = DefaultMaxBodySize
	}
	if c.MaxEstimateInputBytes <= 0 {
		c.MaxEstimateInputBytes = DefaultMaxEstimateInputBytes
	}
	if c.EstimateChunkBytes <= 0 {
		c.EstimateChunkBytes = DefaultEstimateChunkBytes
	}
	if c.LocalQPS <= 0 {
		c.LocalQPS = DefaultLocalQPS
	}
}

// TestingConfig holds non-production test harness settings.
type TestingConfig struct {
	Mock MockConfig `yaml:"mock"`
}

// MockConfig controls provider routing to local mock servers.
type MockConfig struct {
	Enabled      bool                          `yaml:"enabled"`
	Mode         string                        `yaml:"mode"`
	ForbidInProd bool                          `yaml:"forbid_in_prod"`
	Providers    map[string]MockProviderConfig `yaml:"providers"`
}

// MockProviderConfig overrides a provider's base URL when mock mode is enabled.
type MockProviderConfig struct {
	Enabled bool   `yaml:"enabled"`
	BaseURL string `yaml:"base_url"`
}

var envRegex = regexp.MustCompile(`\$\{(\w+)\}`)
var kafkaUsageHMACKeyIDRegex = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

const kafkaUsageHMACSecretMaxBytes = 4096

// LoadConfig reads and parses a YAML config file with env substitution.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	// Unset env vars resolve to empty string (not the literal "${VAR}").
	// Fields whose empty value is unsafe (e.g. auth.hmac_secret) carry
	// their own post-load validation below.
	expanded := envRegex.ReplaceAllStringFunc(string(data), func(match string) string {
		key := envRegex.FindStringSubmatch(match)[1]
		return os.Getenv(key)
	})

	var cfg Config
	if err := yaml.Unmarshal([]byte(expanded), &cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}

	if cfg.Kafka.UsageHMACRequired && (cfg.Kafka.UsageHMACKeyID == "" || cfg.Kafka.UsageHMACSecret == "") {
		return nil, fmt.Errorf("kafka.usage_hmac_required=true requires KAFKA_USAGE_HMAC_KEY_ID and KAFKA_USAGE_HMAC_SECRET")
	}
	if (cfg.Kafka.UsageHMACKeyID == "") != (cfg.Kafka.UsageHMACSecret == "") {
		return nil, fmt.Errorf("KAFKA_USAGE_HMAC_KEY_ID and KAFKA_USAGE_HMAC_SECRET must be configured together")
	}
	if cfg.Kafka.UsageHMACKeyID != "" && !kafkaUsageHMACKeyIDRegex.MatchString(cfg.Kafka.UsageHMACKeyID) {
		return nil, fmt.Errorf("KAFKA_USAGE_HMAC_KEY_ID must match ^[A-Za-z0-9._-]{1,64}$")
	}
	if cfg.Kafka.UsageHMACSecret != strings.TrimSpace(cfg.Kafka.UsageHMACSecret) {
		return nil, fmt.Errorf("KAFKA_USAGE_HMAC_SECRET must not contain leading or trailing whitespace")
	}
	if !utf8.ValidString(cfg.Kafka.UsageHMACSecret) {
		return nil, fmt.Errorf("KAFKA_USAGE_HMAC_SECRET must be valid UTF-8")
	}
	if cfg.Kafka.UsageHMACSecret != "" && len([]byte(cfg.Kafka.UsageHMACSecret)) < 32 {
		return nil, fmt.Errorf("KAFKA_USAGE_HMAC_SECRET must be at least 32 bytes")
	}
	if len([]byte(cfg.Kafka.UsageHMACSecret)) > kafkaUsageHMACSecretMaxBytes {
		return nil, fmt.Errorf("KAFKA_USAGE_HMAC_SECRET must not exceed 4096 bytes")
	}

	// HMAC secret is required. Empty value (yaml unset OR ${HMAC_SECRET}
	// env unresolved) would crash the keyhash package — fail loud now
	// rather than emit useless hashes that match nothing.
	hmacSecret := strings.TrimSpace(cfg.Auth.HMACSecret)
	if hmacSecret == "" {
		return nil, fmt.Errorf("auth.hmac_secret is required (set HMAC_SECRET env var or fill yaml directly); " +
			"must match the value configured in control-server")
	}
	cfg.Auth.HMACSecret = hmacSecret

	// Auth chain knobs: fill in safe defaults for any unset yaml field so
	// downstream wiring sees fully resolved values. This is the "everything
	// configurable, with safe defaults" promise — operators see all knobs
	// in the yaml; missing fields silently fall back to the production
	// defaults (DefaultPreAuthIPRPM etc).
	cfg.Server.ApplyDefaults()
	cfg.Limits.ApplyDefaults()
	cfg.Auth.ApplyDefaults()
	cfg.Postgres.ApplyDefaults()
	cfg.ProviderCC.ApplyDefaults()
	cfg.RateLimitCooling.ApplyDefaults()
	cfg.Events.ApplyDefaults()

	// Events backend: env override > yaml > default kafka.
	if v := os.Getenv("GATEWAY_EVENT_BACKEND"); v != "" {
		cfg.Events.Backend = v
	}
	if cfg.Events.Backend == "" {
		cfg.Events.Backend = EventBackendKafka
	}
	switch cfg.Events.Backend {
	case EventBackendKafka, EventBackendRedisStreams:
		// ok
	default:
		return nil, fmt.Errorf("invalid events.backend %q: must be %q or %q",
			cfg.Events.Backend, EventBackendKafka, EventBackendRedisStreams)
	}
	if v := strings.TrimSpace(os.Getenv("GATEWAY_EVENT_RELIABILITY_MODE")); v != "" {
		cfg.Events.ReliabilityMode = v
	}
	if cfg.Events.ReliabilityMode != "" {
		switch cfg.Events.ReliabilityMode {
		case EventReliabilityBillingRequired, EventReliabilityBestEffort:
			// Deployment-aware defaulting and the durable contract are checked by
			// cmd/gateway after GATEWAY_ENV has been resolved.
		default:
			return nil, fmt.Errorf("invalid events.reliability_mode %q: must be %q or %q",
				cfg.Events.ReliabilityMode, EventReliabilityBillingRequired, EventReliabilityBestEffort)
		}
	}
	if cfg.Events.StreamsMaxLen == 0 {
		cfg.Events.StreamsMaxLen = 10000 // ~10K entries per stream by default
	}
	if v := os.Getenv("GATEWAY_RAW_BODY_CAPTURE_ENABLED"); v != "" {
		cfg.Events.RawBodyCaptureEnabled = strings.EqualFold(v, "true") || v == "1" || strings.EqualFold(v, "yes")
	}
	if v := os.Getenv("GATEWAY_RAW_BODY_EVENT_ENABLED"); v != "" {
		cfg.Events.RawBodyEventEnabled = strings.EqualFold(v, "true") || v == "1" || strings.EqualFold(v, "yes")
	}
	if v := os.Getenv("GATEWAY_RAW_BODY_EXTERNAL_DIR"); v != "" {
		cfg.Events.RawBodyExternalDir = v
	}
	if v := os.Getenv("GATEWAY_RAW_BODY_INLINE_BYTES"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Events.RawBodyInlineBytes = n
		}
	}
	if v := os.Getenv("GATEWAY_RAW_BODY_SSE_MODE"); v != "" {
		cfg.Events.RawBodySSEMode = v
	}
	if v := os.Getenv("GATEWAY_RAW_BODY_SSE_MAX_BYTES_PER_SIDE"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.Events.RawBodySSEMaxBytesPerSide = n
		}
	}
	if v := os.Getenv("GATEWAY_RAW_BODY_S3_BUCKET"); v != "" {
		cfg.Events.RawBodyExternalS3.Bucket = v
	}
	if v := os.Getenv("GATEWAY_RAW_BODY_S3_REGION"); v != "" {
		cfg.Events.RawBodyExternalS3.Region = v
	}
	if v := os.Getenv("GATEWAY_RAW_BODY_S3_PREFIX"); v != "" {
		cfg.Events.RawBodyExternalS3.Prefix = v
	}
	if v := os.Getenv("GATEWAY_RAW_BODY_S3_SSE_MODE"); v != "" {
		cfg.Events.RawBodyExternalS3.SSEMode = v
	}
	if v := os.Getenv("GATEWAY_RAW_BODY_S3_KMS_KEY_ID"); v != "" {
		cfg.Events.RawBodyExternalS3.KMSKeyID = v
	}

	return &cfg, nil
}

// Addr returns the server listen address.
func (c *Config) Addr() string {
	return ":" + strconv.Itoa(c.Server.Port)
}
