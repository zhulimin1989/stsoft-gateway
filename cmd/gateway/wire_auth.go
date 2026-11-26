package main

import (
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/runtime"
	"github.com/tokenplatform/gateway/internal/tokencount"
)

type authState struct {
	keyMetaStore       *auth.RedisKeyMetaStore
	limitStore         *runtime.RedisLimitStore
	concurrencyLimiter engine.ConcurrencyLimiter
	// platformCCLimiter is the node-local in-process counter used by
	// PlatformLimiter for the "protect THIS node" cap. It is NOT the same
	// limiter as concurrencyLimiter (which is Redis-backed and serves
	// per-key / per-route / per-sse scopes). Releases for platform-scoped
	// leases must go through this limiter; Dispatcher.ReleaseConcurrency
	// receives it via SetPlatformCCLimiter so it can route by lease.Scope.
	// Bug fix (2026-05-24): previously the platform lease was released via
	// the Redis limiter, which never touched the local counter — under
	// sustained load PlatformCC kept climbing and every request started
	// 429-ing with concurrency_exceeded.
	platformCCLimiter engine.ConcurrencyLimiter
	platformLimiter   *auth.PlatformLimiter
	ipBlocklist       *auth.IPBlocklistChecker
	revokedKeys       *auth.RevokedKeysChecker
	abuseDetector     *auth.AbuseDetector
	// Runtime-mutable auth defenses exposed for PlatformApplier to
	// hot-update via PlatformConfig.Auth on platform_update Pub/Sub.
	preAuthIPLimiter   *auth.PreAuthIPLimiter
	preAuthIPBucket    *engine.LocalTokenBucketLimiter
	idempotencyChecker *auth.IdempotencyChecker
	balanceGate        *auth.BalanceGate
}

func buildAuthChain(
	cfg *infra.Config,
	gwConfig *configsync.GatewayConfig,
	catalog *model.ModelCatalog,
	redis infra.RedisClient,
	emitter observe.EventEmitter,
) (*auth.Chain, authState) {
	// TTL extended from 5 min → 1 h (3_600_000 ms): keymeta entries
	// (issued API keys) change on a human / operator timescale, and the
	// auditor (cache.GlobalAuditor) reconciles drift every ~60 s by
	// HSCAN-ing gw:keymeta. Long TTL keeps the Redis HGet rate low
	// during normal operation; the audit path + per-key Pub/Sub
	// Invalidate cover revoke / delete propagation.
	keyMetaStore := auth.NewRedisKeyMetaStore(redis, 10000, 3600000)
	limitStore := runtime.NewRedisLimitStore(redis, 4096, 30_000)

	concurrencyLimiter := engine.NewLeaseConcurrencyLimiter(redis, 0)
	ipBlocklist := auth.NewIPBlocklistChecker()
	revokedKeys := auth.NewRevokedKeysChecker(cfg.Auth.HMACSecret)
	// Abuse-detector thresholds sourced from cfg.Auth (yaml + ApplyDefaults).
	// Historical hard-coded literals 20/300/3600 are now the AuthConfig
	// defaults — see internal/infra/config.go.
	abuseDetector := auth.NewAbuseDetector(
		redis,
		int64(cfg.Auth.AbuseFailThreshold),
		int64(cfg.Auth.AbuseWindowSec),
		int64(cfg.Auth.AbuseBanTTLSec),
	)

	chain := auth.NewChain()

	// IP / Key blacklist runs FIRST so known-bad traffic never reaches
	// the rate-limit counters. The cheap path (O(1) local set / single
	// Redis HGET with LRU) makes this safe — bad IPs do not consume the
	// pre-auth IP bucket or the platform RPM/CC budget that legitimate
	// users need.
	if gwConfig.Security != nil && len(gwConfig.Security.BlockedIPs) > 0 {
		ipBlocklist.UpdateBlocklist(gwConfig.Security.BlockedIPs)
		slog.Info("IP blocklist loaded", "count", len(gwConfig.Security.BlockedIPs))
	}
	if gwConfig.Security != nil && len(gwConfig.Security.RevokedKeys) > 0 {
		revokedKeys.UpdateRevokedSet(gwConfig.Security.RevokedKeys)
		slog.Info("revoked keys loaded", "count", len(gwConfig.Security.RevokedKeys))
	}
	chain.Register(ipBlocklist)
	chain.Register(revokedKeys)
	chain.Register(abuseDetector)

	// Pre-auth IP rate limit + platform RPM/CC run AFTER blacklist so they
	// only count traffic that has at least passed the abuse filter.
	// Window / RPM both yaml-driven (cfg.Auth.*) — the historical 60/5min
	// literals are still the safe defaults when yaml leaves them at zero.
	preAuthLimiter := engine.NewLocalTokenBucketLimiter(
		int64(cfg.Auth.PreAuthIPWindowMs),
		5*time.Minute, // idle-map GC, separate from the rate window
	)
	preAuthIPLimiter := auth.NewPreAuthIPLimiter(preAuthLimiter, cfg.Auth.PreAuthIPRPM)
	// 2026-05-25: 从主链路下线 PreAuthIPLimiter（ip_rate_limited 误伤共享出口 IP）。
	// 实例仍保留以兼容 platform_applier 的 SetLimit 热更新引用；恢复时取消下行注释即可。
	// chain.Register(preAuthIPLimiter)

	// T53: PlatformLimiter is the "protect THIS node from burst" gate. It MUST
	// be node-local — a Redis-shared counter for platform_rpm/cc makes the cap
	// "cluster total", which doesn't shield a single pod from a flood. Switched
	// from FixedWindowLimiter+LeaseConcurrencyLimiter (Redis-backed) to
	// LocalTokenBucket + LocalConcurrencyLimiter; cluster-level fairness is
	// not the goal here (per-key Redis limiters cover that elsewhere).
	platformRPMLimiter := engine.NewLocalTokenBucketLimiter(60000, 5*time.Minute)
	platformCCLimiter := engine.NewLocalConcurrencyLimiter()
	platformLimiter := auth.NewPlatformLimiterWithOptions(platformRPMLimiter, platformCCLimiter, gwConfig.Platform.PlatformRPM, gwConfig.Platform.PlatformCC, true)
	chain.Register(platformLimiter)
	if gwConfig.Platform.PlatformRPM > 0 || gwConfig.Platform.PlatformCC > 0 {
		slog.Info("platform limiter enabled", "rpm", gwConfig.Platform.PlatformRPM, "cc", gwConfig.Platform.PlatformCC)
	}
	chain.Register(auth.NewKeyValidator(cfg.Auth.HMACSecret, keyMetaStore))
	chain.Register(auth.NewStatusChecker())
	chain.Register(auth.NewExpiryChecker())
	// 2026-05-26: IPWhitelistChecker 暂停接入。生产部署在 AWS ALB 后面,
	// 网关 yaml 没有配 server.trusted_proxies(probe report M-27),导致
	// RealIP() 拿到的是 ALB 内网 IP 而不是用户真实公网 IP — 客户配在
	// KeyMeta.IPWhitelist 里的 IP 永远匹配不上,silent 401。在 ALB
	// trusted_proxies / 部署文档 / 启动 fail-fast 这三条不齐之前,
	// 把这个 checker 从 chain 上摘掉防止误伤。
	//
	// KeyMeta.IPWhitelist 字段保留(publisher 还在推、客户端还能配),
	// checker 类型本身 (internal/auth/ip_whitelist.go) 也保留;以后修
	// 完 trusted_proxies 链路再决定是否原样恢复(uncomment 这行就回来),
	// 或者重做 checker 加 "trusted_proxies 空就 skip + warn-log" 之类
	// 防呆。同步去掉 wire_auth_test 里 "ip_whitelist" 的 chain order
	// 断言。
	// chain.Register(auth.NewIPWhitelistChecker())
	//
	// G7 ProductContext admission (ADR-0010/0011): gate↔key product
	// consistency. Position is contractual — after the 401-class identity
	// checkers, BEFORE ModelPermissionChecker: a PAYG key hitting a
	// coding-only gate must get product_context_mismatch, not whatever the
	// model whitelist happens to say (ADR-0011 step ③ before step ④).
	// Phase A: no assertion data is published and the env gate defaults
	// off → every request records outcome=unasserted and passes.
	chain.Register(auth.NewProductContextChecker(productContextEnforceEnabledFromEnv(os.Getenv)))
	chain.Register(auth.NewModelPermissionChecker(catalog))
	chain.Register(auth.NewGuardrailChecker())
	idempotencyChecker := auth.NewIdempotencyCheckerWithTTL(redis, cfg.Auth.IdempotencyTTLSec)
	chain.Register(idempotencyChecker)
	// TenantBucketChecker removed (publisher V2 spec §23.1 — tenant-level
	// fairness moved out of gateway). Workspace/tenant-level rate limiting
	// is now expressed via EffectivePolicy entries in KeyMeta.Policies and
	// evaluated by UnifiedPolicyGate uniformly.
	//
	// PolicyResolver runs once before UnifiedPolicyGate so MatchedPolicies is
	// resolved exactly once per request and downstream evaluators / observe
	// hooks all see a consistent view.
	chain.Register(auth.NewPolicyResolver())
	// SingleCallCapChecker: token-denominated single-call ceiling. Runs in O(1)
	// without Redis; cheap pre-filter against blast-radius mega-requests.
	// Spec: docs/2026-05-12-gateway-control-plane-contract.md §一 原则 3 + A.3 N-4
	chain.Register(auth.NewSingleCallCapChecker())
	// BalanceGate: V2 admission gate aligned with publisher V2 spec unit
	// #2 KeyBalance. Single HGET against gw:key_balance Hash field=key_id;
	// "1" admits, "0" denies (reason from gw:key_balance_reason). Replaces
	// the legacy AllowanceChecker (multi-binding gw:allow:* MGET) so that
	// publisher.SetKeyBalance writes take effect on the very next request
	// without any control-server intermediary. Field absence is a hard deny
	// outside local/dev/CI; rollout must backfill before this build is deployed.
	// Spec: docs/2026-05-13-publisher-interface-spec.md §2.2 unit 2.
	//
	// P0-1 (2026-05-25): opt-in LRU cache. Set
	// GATEWAY_BALANCE_GATE_CACHE_TTL_MS > 0 to enable; default 0 keeps
	// the original "publisher writes → next request reads" contract that
	// E2E test TestBuildAuthChain_BalanceGate_E2E pins. Recommended
	// value 1000 (1s) only after the gw:admission:update Publisher contract
	// and reconnect/full-purge alerts are verified in the target environment.
	// The cache invalidation path is wired and unit-tested; default-off lets
	// operators turn it on intentionally after production validation.
	balanceGate := buildBalanceGate(cfg, redis)
	chain.Register(balanceGate)
	policyRegistry := auth.DefaultPolicyEvaluatorRegistry(redis, emitter, concurrencyLimiter)
	chain.Register(auth.NewUnifiedPolicyGate(policyRegistry, emitter, tokencount.BoundedOptions{
		MaxBytes:   cfg.Limits.MaxEstimateInputBytes,
		ChunkBytes: cfg.Limits.EstimateChunkBytes,
	}))
	slog.Info("auth chain initialized", "checkers", chain.Len())

	return chain, authState{
		keyMetaStore:       keyMetaStore,
		limitStore:         limitStore,
		concurrencyLimiter: concurrencyLimiter,
		platformCCLimiter:  platformCCLimiter,
		platformLimiter:    platformLimiter,
		ipBlocklist:        ipBlocklist,
		revokedKeys:        revokedKeys,
		abuseDetector:      abuseDetector,
		preAuthIPLimiter:   preAuthIPLimiter,
		preAuthIPBucket:    preAuthLimiter,
		idempotencyChecker: idempotencyChecker,
		balanceGate:        balanceGate,
	}
}

// buildBalanceGate returns the BalanceGate variant the operator opted
// into. GATEWAY_BALANCE_GATE_CACHE_TTL_MS=0 (default) keeps the original
// uncached gate which preserves "publisher writes → next request reads"
// semantics that wire_auth_test pins as a contract. Any positive value
// enables an LRU cache with that TTL (10k entries; see
// internal/auth/balance_gate.go BalanceGate.Invalidate for the pub/sub
// wiring hook). P0-1 (2026-05-25).
func buildBalanceGate(cfg *infra.Config, redis infra.RedisClient) *auth.BalanceGate {
	ttlMs := envInt("GATEWAY_BALANCE_GATE_CACHE_TTL_MS", 0)
	var gate *auth.BalanceGate
	if ttlMs <= 0 {
		gate = auth.NewBalanceGate(redis)
	} else {
		slog.Info("balance gate cache enabled",
			"cache_ttl_ms", ttlMs,
			"freshness", "gw:admission:update invalidation plus TTL fallback",
		)
		gate = auth.NewBalanceGateWithCache(redis, 10000, time.Duration(ttlMs)*time.Millisecond)
	}
	missingFailClosed := balanceMissingFailClosedEnabledFromEnv(os.Getenv, resolveEnv(cfg))
	gate.SetMissingBalanceFailClosed(missingFailClosed)
	slog.Info("balance gate missing-state policy configured", "fail_closed", missingFailClosed)
	return gate
}

// balanceMissingFailClosedEnabledFromEnv permits compatibility admission only
// in explicit local/dev/CI environments. Real deployments fail closed even if
// an obsolete manifest still sets false: atomic Publisher activation and the
// Billing bootstrap must run before the new Gateway build is rolled out.
func balanceMissingFailClosedEnabledFromEnv(getenv func(string) string, environment string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	raw := strings.TrimSpace(getenv("GATEWAY_BALANCE_MISSING_FAIL_CLOSED"))
	local := isLocalDevelopmentEnvironment(environment)
	if raw == "" {
		return !local
	}
	switch strings.ToLower(raw) {
	case "1", "true", "t", "yes", "y", "on", "enforce", "enabled":
		return true
	case "0", "false", "f", "no", "n", "off", "warn", "shadow", "disabled":
		if local {
			return false
		}
		slog.Warn("GATEWAY_BALANCE_MISSING_FAIL_CLOSED=false ignored outside local/dev/CI; missing balance stays fail-closed",
			"environment", environment)
		return true
	default:
		slog.Warn("invalid GATEWAY_BALANCE_MISSING_FAIL_CLOSED ignored",
			"value", raw, "environment", environment, "fail_closed", !local)
		return !local
	}
}

// productContextEnforceEnabledFromEnv resolves the G7 global deploy gate
// GATEWAY_PRODUCT_CONTEXT_ENFORCE (双闸 model §5.1 — second gate next to
// the per-gate assertion mode; both must be open before any 403 fires).
// Mirrors productRouteEnforceEnabledFromEnv (wire_dispatch.go): default
// off, invalid values warn and stay off. "warn" / "shadow" are accepted
// as explicit offs so an operator writing the observation-mode word gets
// observation mode.
func productContextEnforceEnabledFromEnv(getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	raw := strings.TrimSpace(getenv("GATEWAY_PRODUCT_CONTEXT_ENFORCE"))
	if raw == "" {
		return false
	}
	switch strings.ToLower(raw) {
	case "1", "true", "t", "yes", "y", "on", "enforce", "enabled":
		return true
	case "0", "false", "f", "no", "n", "off", "warn", "shadow", "disabled":
		return false
	default:
		slog.Warn("invalid GATEWAY_PRODUCT_CONTEXT_ENFORCE ignored; product context enforce gate remains disabled", "value", raw)
		return false
	}
}

// envInt parses a non-negative integer from the named env var, falling
// back to defaultVal on empty / unparseable / negative input. Local to
// wire_auth so we don't add a new package-wide helper just for one knob.
func envInt(name string, defaultVal int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return defaultVal
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return defaultVal
	}
	return n
}
