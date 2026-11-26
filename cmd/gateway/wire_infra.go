package main

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/diode"
	"go.uber.org/zap"
	"go.uber.org/zap/exp/zapslog"
	"go.uber.org/zap/zapcore"

	"github.com/tokenplatform/gateway/internal/cache"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/convert"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testingcfg"
)

// catalogAuditInterval is the base period for the model catalog auditor.
// 60 s strikes a balance between converging quickly on Pub/Sub-missed
// updates and not hammering Redis with HGETALL gw:routes every few seconds.
// catalogAuditJitter adds uniform [0, catalogAuditJitter) to each tick so
// a fleet of N gateway nodes diverges in audit timing over a handful of
// ticks rather than synchronising into a thundering herd.
const (
	catalogAuditInterval = 60 * time.Second
	catalogAuditJitter   = 10 * time.Second
)

// loggerHandles bundles the resources setupLogger creates so main.go can
// release them in the correct order on shutdown.
type loggerHandles struct {
	zap   *zap.Logger
	diode diode.Writer
	// level is the live AtomicLevel the zap core consults on every Write.
	// applyConfigLogLevel(cfg, h) flips it post-yaml-load so the configured
	// log_level takes effect without restarting the process. nil-safe — old
	// callers that didn't set it still work.
	level zap.AtomicLevel
}

// Close flushes the zap encoder buffer, then drains the diode ring buffer.
// Order matters: zap.Sync() must finish before the diode writer closes, or
// in-flight log bytes that hadn't reached the diode get truncated.
func (h *loggerHandles) Close() {
	if h == nil {
		return
	}
	if h.zap != nil {
		_ = h.zap.Sync()
	}
	_ = h.diode.Close()
}

// setupLogger wires the default slog handler. The pipeline is:
//
//	slog.Info(...)
//	  └─ slog.Logger → zapslog.Handler → zapcore.Core (with Sampling)
//	                                     └─ JSON encoder (zap, zero-alloc)
//	                                        └─ diode.Writer (lock-free MPSC ring buffer)
//	                                           └─ os.Stdout (background goroutine)
//
// Why these three layers stacked:
//   - zap encoder: production-grade zero-alloc JSON serialization.
//   - zap Sampler: caps repeated messages so an error storm can't drown the
//     pipeline. First 100/second pass; thereafter every 100th is kept. Critical
//     events still surface — operator alerts on rate, not on individual lines.
//   - diode: lock-free ring buffer that decouples Write syscall from the
//     caller goroutine. Saturation triggers the missed-callback (visible) and
//     drops oldest, never blocks the caller.
func setupLogger() *loggerHandles {
	// Boot-time default: "debug" so cold-start step logs are visible
	// out of the box. mustLoadConfig() runs after this and calls
	// applyConfigLogLevel(cfg, h) to adopt cfg.LogLevel from yaml.
	// LOG_LEVEL env keeps highest priority — operators can dial down
	// without a config-file roll.
	bootLevel := "debug"
	if v := os.Getenv("LOG_LEVEL"); v != "" {
		bootLevel = v
	}
	atomicLevel := zap.NewAtomicLevelAt(zapcoreLevel(parseLogLevel(bootLevel)))

	// Ring buffer size: tunable so high-QPS deployments can bump it without
	// rebuild. Poll interval 10ms is diode's recommended default for the
	// many-producer-one-consumer pattern.
	bufSize := 4096
	if v := os.Getenv("GATEWAY_LOG_BUFFER"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			bufSize = n
		}
	}
	dw := diode.NewWriter(os.Stdout, bufSize, 10*time.Millisecond, func(missed int) {
		// Drop notice itself bypasses the diode — write directly to stderr so
		// it can't be silently lost in the same congestion that triggered it.
		fmt.Fprintf(os.Stderr, "{\"level\":\"warn\",\"msg\":\"log diode dropped\",\"missed\":%d}\n", missed)
	})

	encCfg := zap.NewProductionEncoderConfig()
	encCfg.TimeKey = "time"
	encCfg.MessageKey = "msg"
	encCfg.LevelKey = "level"
	encCfg.EncodeTime = zapcore.RFC3339NanoTimeEncoder
	encCfg.EncodeLevel = zapcore.LowercaseLevelEncoder

	var encoder zapcore.Encoder
	logFormat := os.Getenv("LOG_FORMAT")
	if logFormat == "console" || logFormat == "text" {
		encoder = zapcore.NewConsoleEncoder(encCfg)
	} else {
		encoder = zapcore.NewJSONEncoder(encCfg)
	}

	core := zapcore.NewCore(encoder, zapcore.AddSync(io.Writer(dw)), atomicLevel)
	core = zapcore.NewSamplerWithOptions(core, time.Second, 100, 100)

	zapLogger := zap.New(core)
	inner := zapslog.NewHandler(zapLogger.Core())

	nodeID := os.Getenv("NODE_ID")
	if nodeID == "" {
		if h, err := os.Hostname(); err == nil {
			nodeID = h
		}
	}
	rootLogger := slog.New(inner).With(
		"service", "gateway",
		"node_id", nodeID,
		// logger initialised before yaml is parsed → env-only here.
		// resolveEnv (yaml+env) is used everywhere else.
		"env", getEnvOrDefault("GATEWAY_ENV", "production"),
	)
	slog.SetDefault(rootLogger)

	return &loggerHandles{zap: zapLogger, diode: dw, level: atomicLevel}
}

// applyConfigLogLevel re-sets the live slog level after yaml is loaded.
// LOG_LEVEL env keeps priority (already applied at boot); when the env
// is absent and cfg.LogLevel is set, the configured value wins. Default
// stays "debug" so unset deployments get full lifecycle logs.
func applyConfigLogLevel(cfg *infra.Config, h *loggerHandles) {
	if h == nil {
		return
	}
	// Env already won at boot — don't second-guess it here.
	if os.Getenv("LOG_LEVEL") != "" {
		return
	}
	if cfg == nil || cfg.LogLevel == "" {
		return
	}
	resolved := parseLogLevel(cfg.LogLevel)
	h.level.SetLevel(zapcoreLevel(resolved))
	slog.Info("log level applied from yaml", "log_level", cfg.LogLevel)
}

func zapcoreLevel(l slog.Level) zapcore.Level {
	switch {
	case l <= slog.LevelDebug:
		return zapcore.DebugLevel
	case l <= slog.LevelInfo:
		return zapcore.InfoLevel
	case l <= slog.LevelWarn:
		return zapcore.WarnLevel
	default:
		return zapcore.ErrorLevel
	}
}

func mustLoadConfig() *infra.Config {
	cfgPath := "config/gateway.yaml"
	if p := os.Getenv("GATEWAY_CONFIG"); p != "" {
		cfgPath = p
	}
	cfg, err := infra.LoadConfig(cfgPath)
	if err != nil {
		fatal("failed to load config: %v", err)
	}
	return cfg
}

func mustConnectRedis(cfg *infra.Config) infra.RedisClient {
	slog.Info("redis connecting", "addr", cfg.Redis.Addr, "cluster", cfg.Redis.Cluster)
	client, err := infra.NewGoRedisClient(cfg.Redis)
	if err != nil {
		fatal("redis connect failed: %v", err)
	}
	slog.Info("redis connected", "addr", cfg.Redis.Addr)
	return client
}

func mustLoadRuntimeConfig(cfg *infra.Config, redis infra.RedisClient) (
	*configsync.GatewayConfig, *configsync.ConfigLoader, *model.ModelCatalog, *model.KeyPool, string,
	*configsync.ProviderRegistry, *cache.GlobalAuditor, model.DedicatedCredentialDecryptor,
) {
	// Vendor-apikey decryption — env-driven implicit selection (2026-05-16):
	//   KMS_KEY_ID 非空 → AWS KMS
	//   KMS_KEY_ID 空 + kms.hmac_secret(or KMS_HMAC_SECRET) 非空 → HMAC-SHA256
	//   两个都空 → 启动 fatal (除非 GATEWAY_ALLOW_PLAINTEXT_KEYS=true)
	//
	// 跨 VPC 部署留空 KMS_KEY_ID 即降级 HMAC；恢复 AWS KMS 时把 ID set 上即可，
	// hmac_secret 自动被忽略（KMS 优先级更高）。
	var kmsDecryptor infra.KMSDecryptor
	env := resolveEnv(cfg)
	allowPlaintext := os.Getenv("GATEWAY_ALLOW_PLAINTEXT_KEYS") == "true"

	// Mode resolution: KMS_MODE env is the explicit selector (kms / local /
	// plaintext). When KMS_MODE is unset, falls back to legacy auto-detection
	// (yaml.KMS.KeyID / KMS_KEY_ID env / KMS_HMAC_SECRET env). See
	// wire_infra_kms.go for the full priority table and the production bug
	// (2026-05-22) that motivated the explicit mode design.
	resolution, resolveErr := resolveKMSConfig(
		cfg.KMS.KeyID,
		cfg.KMS.Region,
		cfg.KMS.HMACSecret,
		os.Getenv,
	)
	if resolveErr != nil {
		fatal("KMS config resolution failed: %v", resolveErr)
	}

	switch resolution.Mode {
	case "kms":
		var err error
		kmsDecryptor, err = infra.NewAWSKMSDecryptor(resolution.AWSKeyID, resolution.AWSRegion)
		if err != nil {
			fatal("failed to initialise AWS KMS decryptor: %v", err)
		}
		slog.Info("vendor apikey decryption: AWS KMS",
			"key_id", resolution.AWSKeyID,
			"region", resolution.AWSRegion,
			"source", resolution.SourceLog)

	case "local":
		var err error
		kmsDecryptor, err = infra.NewLocalKMSDecryptor(resolution.LocalSecret)
		if err != nil {
			fatal("failed to initialise HMAC-SHA256 decryptor: %v", err)
		}
		slog.Info("vendor apikey decryption: HMAC-SHA256 (HKDF + AES-256-GCM)",
			"env", env, "source", resolution.SourceLog)

	case "plaintext":
		if env == "production" && !allowPlaintext {
			fatal("vendor apikey decryption not configured: set KMS_MODE=kms + KMS_ARN (AWS) " +
				"or KMS_MODE=local + KMS_HMAC_SECRET (HMAC-SHA256). " +
				"Dev bypass: GATEWAY_ALLOW_PLAINTEXT_KEYS=true.")
		}
		slog.Warn("vendor apikey decryption: PLAINTEXT (DEV ONLY)",
			"resolved_env", env,
			"allow_plaintext", allowPlaintext,
			"source", resolution.SourceLog)
	}
	dedicatedDecryptor := buildDedicatedCredentialDecryptor(kmsDecryptor, resolution, cfg, env)

	// Apply the gateway-local convert-layer override for the Anthropic
	// fallback max_tokens (see DefaultTransitionalAnthropicMaxTokens for the
	// trade-off). Deliberately yaml-only — not synced from control-plane.
	convert.SetTransitionalAnthropicMaxTokens(cfg.Platform.AnthropicFallbackMaxOutputTokens)

	loader := configsync.NewConfigLoader(redis, kmsDecryptor)
	loader.SetDefaultPlatform(&configsync.PlatformConfig{
		PlatformRPM:             cfg.Platform.PlatformRPM,
		PlatformCC:              cfg.Platform.PlatformCC,
		DefaultProviderStrategy: cfg.Platform.DefaultStrategy,
		// T57: DefaultMarkup removed — gateway doesn't compute prices.
		DefaultTimeout:                cfg.Platform.DefaultTimeoutMs,
		StreamTimeout:                 cfg.Platform.StreamTimeoutMs,
		MaxClientTimeout:              configsync.HardcodedMaxClientTimeoutMs,
		FirstTokenTimeout:             cfg.Platform.FirstTokenTimeoutMs,
		StreamIdleTimeoutMs:           cfg.Platform.StreamIdleTimeoutMs,
		StreamUsageDrainMs:            cfg.Platform.StreamUsageDrainMs,
		StreamUsageDrainMaxConcurrent: cfg.Platform.StreamUsageDrainMaxConcurrent,
		AttemptTimeoutMs:              cfg.Platform.AttemptTimeoutMs,
		MaxBodySize:                   cfg.Platform.MaxBodySize,
		// Mirror yaml auth into the default Platform so dump / inspect
		// endpoints see the values that are actually running. The
		// limiters themselves get yaml values directly in
		// buildAuthChain; this mirror exists so the wire-level
		// snapshot doesn't lie when Redis has no platform_config yet.
		Auth: configsync.AuthRuntimeConfig{
			PreAuthIPRPM:       cfg.Auth.PreAuthIPRPM,
			PreAuthIPWindowMs:  cfg.Auth.PreAuthIPWindowMs,
			AbuseFailThreshold: cfg.Auth.AbuseFailThreshold,
			AbuseWindowSec:     cfg.Auth.AbuseWindowSec,
			AbuseBanTTLSec:     cfg.Auth.AbuseBanTTLSec,
			IdempotencyTTLSec:  cfg.Auth.IdempotencyTTLSec,
		},
	})
	// Cold-start full load with a bounded retry budget (Phase 3.3): a
	// transient Redis read blip right after boot self-heals instead of
	// crash-looping. Redis connectivity already fataled at mustConnectRedis,
	// so reaching here with a persistent error means data is genuinely
	// missing/corrupt after the budget — we still fail-fast then, because
	// serving an empty config 404s every request and would bill at zero
	// pricing; crashing visibly lets the orchestrator restart us rather
	// than silently coming up degraded. (Switching the terminal behavior to
	// "stay up + not-ready + self-heal via periodic refresh" is a separate
	// decision; see QA doc.)
	gwConfig, err := loadAllWithStartupRetry(loader)
	if err != nil {
		fatalWithFields("failed to load gateway config from redis on startup",
			"error", err,
			"budget", startupLoadBudget().String(),
			"hint", "redis read failing / KMS misconfigured / data corrupt after retry budget — gateway cannot serve traffic with empty config")
	}

	if err := testingcfg.ApplyMockOverrides(cfg, gwConfig, env); err != nil {
		fatal("apply mock overrides failed: %v", err)
	}

	catalog := loader.BuildModelCatalog(gwConfig)
	// Memory-miss fallback to Redis (architectural directive: in-memory
	// absence alone never declares a model missing — only after Redis
	// also confirms absent does the gateway return model_not_found).
	// Without this hook, any Pub/Sub-update message dropped on the floor
	// between control-plane and gateway turns into a permanent 404 for
	// the affected model until the next periodic refresh / restart.
	catalog.SetMissFallback(configsync.MakeModelCatalogFallback(loader, catalog))
	// #70 2026-05-27: enumeration-path fallback. AllModels() (used by
	// /v1/models and audit / admindebug listings) needs a Redis fallback
	// for the same reason Resolve() does — the TTLCache backing
	// ModelCatalog can expire entries after 1h on a stable config when
	// no Pub/Sub model_catalog_update event arrives to refresh them.
	// Without this hook, /v1/models silently returns [] one hour into
	// the process; with it, an empty snapshot triggers LoadAll +
	// BuildModelCatalog and repopulates the cache.
	catalog.SetAllModelsFallback(configsync.MakeAllModelsFallback(loader, catalog))
	// Audit hook — let ModelCatalog drop entries that Redis no longer has.
	// Pairs with the miss-fallback above:
	//   - add events missed: lazy-loaded on next Resolve via miss-fallback,
	//   - delete events missed: dropped on next audit tick by this hook,
	//   - update events missed: TTL expiry + miss-fallback re-fetches.
	catalog.SetAuditFetcher(loader.EnumerateRouteModelIDs)

	// ProviderRegistry — bounded TTL cache + Redis miss-fallback + audit
	// for provider info. Caching is on the HOT lookup path
	// (ConfigSubscriber.Get → planner). Audit drops entries Redis no
	// longer has, converging when a Pub/Sub delete event is missed.
	// Sibling of ModelCatalog under the same GlobalAuditor.
	// GATEWAY_PROVIDER_CACHE_TTL: gray-switch to restore a positive provider
	// cache TTL without a redeploy. Empty/unset/invalid → default 0 (never
	// expire; invalidation via Pub/Sub delete event + GlobalAuditor). The
	// default 0 mirrors ModelCatalog and removes hot-path Redis miss-fallback
	// on TTL expiry. Design ref: 2026-05-27-hot-path...snapshot-design.md §13 Phase 1.
	providerCacheTTL := time.Duration(0)
	if v := os.Getenv("GATEWAY_PROVIDER_CACHE_TTL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			providerCacheTTL = d
			slog.Info("provider cache TTL overridden via env",
				"GATEWAY_PROVIDER_CACHE_TTL", v, "ttl", d.String())
		} else {
			slog.Warn("invalid GATEWAY_PROVIDER_CACHE_TTL ignored; using default (never expire)",
				"value", v, "error", err)
		}
	}
	providerRegistry := configsync.NewProviderRegistryWithTTL(providerCacheTTL)
	providerRegistry.SwapAll(gwConfig.Providers)
	providerRegistry.SetMissFallback(configsync.MakeProviderRegistryFallback(loader, providerRegistry))
	providerRegistry.SetAuditFetcher(loader.EnumerateProviderIDs)

	// One auditor for the whole process. Caches register themselves and
	// the auditor walks the membership on every tick. Single goroutine +
	// re-randomized jitter prevents the fleet from herding Redis on the
	// audit cadence. The auditor is returned to main.go; it owns the
	// process-lifetime context that drives Start.
	cacheAuditor := cache.NewGlobalAuditor(catalogAuditInterval, catalogAuditJitter)
	cacheAuditor.Register(catalog)
	cacheAuditor.Register(providerRegistry)
	// 2026-05-20 incident retirement: startup-time strict KMS was fatal-
	// on-any-failure, which meant one corrupt ciphertext (typically a
	// publisher-side secret rotation lag) took down the whole gateway,
	// including all healthy providers. New behavior:
	//   - failing keys are inserted with Status=decrypt_failed +
	//     StatusReason=err so admindebug + selector see them
	//   - planner skips them via the existing Status==enabled filter
	//   - KMSRetry queues for periodic retry; success flips the key
	//     back to enabled at runtime
	// Loud signal still fires via ErrorEvent + provider_keypool_degraded
	// aggregate when 100% of a provider's keys fail decrypt.
	keyPool := loader.BuildKeyPool(gwConfig)
	decryptFailedCount := 0
	for _, keys := range keyPool.ProviderKeys() {
		for _, k := range keys {
			if k.Status == model.PoolKeyStatusDecryptFailed {
				decryptFailedCount++
			}
		}
	}
	if decryptFailedCount > 0 {
		slog.Error("startup completed with KMS decrypt failures — affected keys are excluded from rotation and queued for retry",
			"decrypt_failed_count", decryptFailedCount,
			"hint", "check publisher KMS_HMAC_SECRET matches gateway; admindebug provider tab shows per-key status_reason")
	}
	slog.Info("gateway config loaded", "models", catalog.ModelCount(), "key_pools", keyPool.ProviderCount(), "decrypt_failed_keys", decryptFailedCount)
	return gwConfig, loader, catalog, keyPool, env, providerRegistry, cacheAuditor, dedicatedDecryptor
}

func buildDedicatedCredentialDecryptor(kmsDecryptor infra.KMSDecryptor, resolution kmsResolution, cfg *infra.Config, env string) model.DedicatedCredentialDecryptor {
	settings, err := resolveDedicatedKMSConfig(cfg, env, os.Getenv)
	if err != nil {
		fatal("dedicated KMS config resolution failed: %v", err)
	}
	opts := model.DedicatedEnvelopeDecryptorOptions{}
	switch settings.Provider {
	case "aws":
		decryptor := kmsDecryptor
		if resolution.Mode != "kms" || settings.AWSKeyID != resolution.AWSKeyID || settings.AWSRegion != resolution.AWSRegion {
			var err error
			decryptor, err = infra.NewAWSKMSDecryptor(settings.AWSKeyID, settings.AWSRegion)
			if err != nil {
				fatal("failed to initialise dedicated AWS KMS decryptor: %v", err)
			}
		}
		opts.AWS = decryptor
		opts.AllowAWS = true
		slog.Info("dedicated credential decryption: AWS KMS", "key_id", settings.AWSKeyID, "region", settings.AWSRegion, "source", settings.SourceLog)
	case "alicloud":
		decryptor, err := infra.NewAliCloudKMSDecryptor(infra.AliCloudKMSConfig{
			KeyID:           settings.AliCloudKeyID,
			Region:          settings.AliCloudRegion,
			Endpoint:        settings.AliCloudEndpoint,
			AccessKeyID:     settings.AliCloudAccessKeyID,
			AccessKeySecret: settings.AliCloudAccessKeySecret,
			SecurityToken:   settings.AliCloudSecurityToken,
		})
		if err != nil {
			fatal("failed to initialise dedicated AliCloud KMS decryptor: %v", err)
		}
		opts.AliCloud = decryptor
		opts.AllowAliCloud = true
		slog.Info("dedicated credential decryption: AliCloud KMS", "key_id", settings.AliCloudKeyID, "region", settings.AliCloudRegion, "source", settings.SourceLog)
	case "local":
		decryptor, err := infra.NewLocalKMSDecryptor(settings.LocalSecret)
		if err != nil {
			fatal("failed to initialise dedicated local KMS decryptor: %v", err)
		}
		opts.Local = decryptor
		opts.AllowLocal = true
		slog.Info("dedicated credential decryption: local KMS", "source", settings.SourceLog)
	default:
		fatal("unsupported dedicated KMS provider %q", settings.Provider)
	}
	return model.NewDedicatedEnvelopeDecryptor(opts)
}

type dedicatedKMSResolution struct {
	Provider  string
	SourceLog string

	AWSKeyID  string
	AWSRegion string

	AliCloudKeyID           string
	AliCloudRegion          string
	AliCloudEndpoint        string
	AliCloudAccessKeyID     string
	AliCloudAccessKeySecret string
	AliCloudSecurityToken   string

	LocalSecret string
}

func resolveDedicatedKMSConfig(cfg *infra.Config, env string, getenv func(string) string) (dedicatedKMSResolution, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	yamlCfg := infra.DedicatedKMSConfig{}
	if cfg != nil {
		yamlCfg = cfg.DedicatedKMS
	}
	provider := firstDedicatedConfig(getenv, "KMS_PROVIDER")
	source := "env:KMS_PROVIDER"
	if provider == "" {
		provider = strings.TrimSpace(yamlCfg.Provider)
		source = "yaml:dedicated_kms.provider"
	}
	if provider == "" {
		if strings.EqualFold(env, "production") {
			provider = "aws"
			source = "default:production=aws"
		} else {
			provider = "local"
			source = "default:non-production=local"
		}
	}
	provider = strings.ToLower(strings.TrimSpace(provider))
	r := dedicatedKMSResolution{Provider: provider, SourceLog: source}
	switch provider {
	case "aws":
		r.AWSKeyID = firstDedicatedConfig(getenv,
			"DEDICATED_KMS_KEY_ID",
			"DEDICATED_UPSTREAM_KMS_KEY_ID",
			"KMS_ARN",
			"KMS_KEY_ID",
		)
		if r.AWSKeyID == "" {
			r.AWSKeyID = strings.TrimSpace(yamlCfg.KeyID)
		}
		r.AWSRegion = firstDedicatedConfig(getenv, "DEDICATED_KMS_REGION", "DEDICATED_UPSTREAM_KMS_REGION", "KMS_REGION", "AWS_REGION")
		if r.AWSRegion == "" {
			r.AWSRegion = strings.TrimSpace(yamlCfg.Region)
		}
		if r.AWSRegion == "" {
			r.AWSRegion = "us-east-1"
		}
		if r.AWSKeyID == "" {
			return r, fmt.Errorf("KMS_PROVIDER=aws requires DEDICATED_KMS_KEY_ID or KMS_ARN")
		}
	case "alicloud":
		r.AliCloudKeyID = firstDedicatedConfig(getenv, "ALICLOUD_KMS_KEY_ID", "DEDICATED_KMS_KEY_ID", "DEDICATED_UPSTREAM_KMS_KEY_ID")
		if r.AliCloudKeyID == "" {
			r.AliCloudKeyID = strings.TrimSpace(yamlCfg.KeyID)
		}
		r.AliCloudRegion = firstDedicatedConfig(getenv, "ALICLOUD_KMS_REGION", "DEDICATED_KMS_REGION", "DEDICATED_UPSTREAM_KMS_REGION")
		if r.AliCloudRegion == "" {
			r.AliCloudRegion = strings.TrimSpace(yamlCfg.Region)
		}
		r.AliCloudEndpoint = firstDedicatedConfig(getenv, "ALICLOUD_KMS_ENDPOINT", "DEDICATED_KMS_ENDPOINT")
		if r.AliCloudEndpoint == "" {
			r.AliCloudEndpoint = strings.TrimSpace(yamlCfg.Endpoint)
		}
		r.AliCloudAccessKeyID = firstDedicatedConfig(getenv, "ALICLOUD_ACCESS_KEY_ID", "ALIBABA_CLOUD_ACCESS_KEY_ID")
		if r.AliCloudAccessKeyID == "" {
			r.AliCloudAccessKeyID = strings.TrimSpace(yamlCfg.AccessKeyID)
		}
		r.AliCloudAccessKeySecret = firstDedicatedConfig(getenv, "ALICLOUD_ACCESS_KEY_SECRET", "ALIBABA_CLOUD_ACCESS_KEY_SECRET")
		if r.AliCloudAccessKeySecret == "" {
			r.AliCloudAccessKeySecret = strings.TrimSpace(yamlCfg.AccessKeySecret)
		}
		r.AliCloudSecurityToken = firstDedicatedConfig(getenv, "ALICLOUD_SECURITY_TOKEN", "ALIBABA_CLOUD_SECURITY_TOKEN")
		if r.AliCloudSecurityToken == "" {
			r.AliCloudSecurityToken = strings.TrimSpace(yamlCfg.SecurityToken)
		}
		if r.AliCloudKeyID == "" {
			return r, fmt.Errorf("KMS_PROVIDER=alicloud requires ALICLOUD_KMS_KEY_ID or DEDICATED_KMS_KEY_ID")
		}
		if r.AliCloudRegion == "" {
			return r, fmt.Errorf("KMS_PROVIDER=alicloud requires ALICLOUD_KMS_REGION or DEDICATED_KMS_REGION")
		}
		if r.AliCloudAccessKeyID == "" || r.AliCloudAccessKeySecret == "" {
			return r, fmt.Errorf("KMS_PROVIDER=alicloud requires ALICLOUD_ACCESS_KEY_ID and ALICLOUD_ACCESS_KEY_SECRET")
		}
	case "local":
		if strings.EqualFold(env, "production") {
			return r, fmt.Errorf("KMS_PROVIDER=local is not allowed in production")
		}
		r.LocalSecret = firstDedicatedConfig(getenv, "DEDICATED_KMS_HMAC_SECRET", "KMS_HMAC_SECRET")
		if r.LocalSecret == "" {
			r.LocalSecret = strings.TrimSpace(yamlCfg.HMACSecret)
		}
		if r.LocalSecret == "" && cfg != nil {
			r.LocalSecret = strings.TrimSpace(cfg.KMS.HMACSecret)
		}
		if r.LocalSecret == "" {
			return r, fmt.Errorf("KMS_PROVIDER=local requires DEDICATED_KMS_HMAC_SECRET or KMS_HMAC_SECRET")
		}
	default:
		return r, fmt.Errorf("unknown KMS_PROVIDER value %q; valid values: aws / alicloud / local", provider)
	}
	return r, nil
}

func firstDedicatedConfig(getenv func(string) string, keys ...string) string {
	for _, key := range keys {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
	}
	return ""
}
