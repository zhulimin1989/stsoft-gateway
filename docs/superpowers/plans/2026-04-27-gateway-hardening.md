# Gateway Architecture Hardening Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 解决 5 条已确认问题：租户/平台限流 fail-close 配置、主动健康探测间隔过长、per-attempt 超时缺失、FallbackReason 观测字段缺失、main.go wiring 过长。

**Architecture:** 改动均为向后兼容的扩展——新增字段和构造函数，不删除旧接口。所有 Redis 错误路径从"静默 fail-open"改为"显式策略选择"。各 Task 独立，按顺序执行，每 Task 单独 commit。

**Tech Stack:** Go 1.25, `go test -race -count=1 ./...`, `golangci-lint run ./...`

---

## File Map

| 文件 | 变更类型 | 内容 |
|------|----------|------|
| `internal/engine/rate_limiter.go` | Modify | `Allow`/`AllowN` 透出 Redis 错误（不再静默吸收） |
| `internal/engine/rate_limiter_test.go` | Modify | 补充 Redis 错误返回测试 |
| `internal/auth/platform_limiter.go` | Modify | 新增 `rpmFailClosed bool` + `NewPlatformLimiterWithOptions` |
| `internal/auth/platform_limiter_test.go` | Modify | 新增 fail-closed Redis 错误测试 |
| `internal/auth/combined_rate_limiter.go` | Modify | 新增 `tenantLimitsFailClosed`、`rlEntry.failClosed`、`NewCombinedRateLimiterWithOptions` |
| `internal/auth/combined_rate_limiter_test.go` | Modify | 新增 tenant fail-closed 测试 |
| `internal/runtime/health_checker.go` | Modify | `defaultProbeInterval` 5min→30s，新增 `openProbeInterval` 10s Open 快速恢复 ticker |
| `internal/runtime/health_checker_test.go` | Modify | 验证新 interval 常量 |
| `internal/model/request_context.go` | Modify | 新增 `FallbackReason string`、`AttemptTimeoutMs int64` |
| `internal/dispatch/executor.go` | Modify | 新增 `attemptTimeoutMs int64`、per-attempt context deadline、记录 FallbackReason |
| `internal/dispatch/executor_test.go` | Modify/Create | per-attempt timeout 超时行为测试 |
| `internal/model/events.go` | Modify | `UsageEvent` 新增 `FallbackReason string` |
| `internal/response/event_builder.go` | Modify | `BuildUsageEvent` 填充 `FallbackReason` |
| `internal/response/event_builder_test.go` | Modify | 验证 FallbackReason 传递 |
| `cmd/gateway/wiring.go` | Create | `buildAuthChain`、`buildGateChain` 提取函数 |
| `cmd/gateway/main.go` | Modify | 调用 wiring 函数，传入新 fail-close 选项，传入 AttemptTimeoutMs |

---

## Task 1: 限流 fail-close 配置

**Files:**
- Modify: `internal/engine/rate_limiter.go`
- Modify: `internal/engine/rate_limiter_test.go`
- Modify: `internal/auth/platform_limiter.go`
- Modify: `internal/auth/platform_limiter_test.go` (create if missing)
- Modify: `internal/auth/combined_rate_limiter.go`
- Modify: `internal/auth/combined_rate_limiter_test.go`
- Modify: `cmd/gateway/main.go`

### 背景

`FixedWindowLimiter.Allow()` 当前在 Redis 错误时返回 `Allowed=true, err=nil`，调用方永远看不到错误。各 gate 文件里的 `if err != nil { return nil }` 是死代码。修复方向：让 `Allow()`/`AllowN()` 透出 Redis 错误，调用方显式选择 fail-open 还是 fail-close 策略。

---

- [ ] **Step 1: 写 FixedWindowLimiter Redis 错误暴露的失败测试**

在 `internal/engine/rate_limiter_test.go` 中，找到（或新增）测试验证 Redis 失败时 `Allow()` 返回非 nil error：

```go
func TestFixedWindowLimiter_RedisError_ReturnsError(t *testing.T) {
	r := &mockRedis{evalErr: errors.New("conn refused")}
	l := NewFixedWindowLimiter(r, 60000)
	result, err := l.Allow(context.Background(), "key", 100)
	if err == nil {
		t.Fatal("expected error when Redis fails, got nil")
	}
	if result.Allowed {
		t.Fatal("expected Allowed=false when Redis fails")
	}
}

func TestFixedWindowLimiterN_RedisError_ReturnsError(t *testing.T) {
	r := &mockRedis{evalErr: errors.New("conn refused")}
	l := NewFixedWindowLimiter(r, 60000)
	result, err := l.AllowN(context.Background(), "key", 100, 10)
	if err == nil {
		t.Fatal("expected error when Redis fails, got nil")
	}
	if result.Allowed {
		t.Fatal("expected Allowed=false when Redis fails")
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

```bash
cd D:/github/tokenplatform-gateway
go test ./internal/engine/... -run "TestFixedWindowLimiter_RedisError|TestFixedWindowLimiterN_RedisError" -v
```

Expected: FAIL（当前 Allow 返回 nil error）

- [ ] **Step 3: 修改 `internal/engine/rate_limiter.go`，透出 Redis 错误**

在 `Allow()` 中将：
```go
result, err := l.redis.Eval(ctx, luaRateLimit, []string{key}, limit, l.windowMs)
if err != nil {
	// Redis failure: fail-open (allow) per fault matrix
	return &RateLimitResult{Allowed: true, Limit: limit}, nil
}
```
改为：
```go
result, err := l.redis.Eval(ctx, luaRateLimit, []string{key}, limit, l.windowMs)
if err != nil {
	return &RateLimitResult{Allowed: false, Limit: limit}, err
}
```

在 `AllowN()` 中将：
```go
result, err := l.redis.Eval(ctx, luaRateLimitN, []string{key}, limit, l.windowMs, n)
if err != nil {
	return &RateLimitResult{Allowed: true, Limit: limit}, nil
}
```
改为：
```go
result, err := l.redis.Eval(ctx, luaRateLimitN, []string{key}, limit, l.windowMs, n)
if err != nil {
	return &RateLimitResult{Allowed: false, Limit: limit}, err
}
```

- [ ] **Step 4: 运行测试确认新测试通过，旧测试不崩溃**

```bash
go test ./internal/engine/... -v
```

Expected: 所有 engine 测试 PASS（各调用方已有 `if err != nil { return nil }` 保持 fail-open）

- [ ] **Step 5: 写 PlatformLimiter fail-closed 失败测试**

在 `internal/auth/platform_limiter_test.go` 中新增（文件如不存在则创建）：

```go
package auth

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// mockRateLimiterForPL is a minimal mock for PlatformLimiter tests.
type mockRateLimiterForPL struct {
	err     error
	allowed bool
}

func (m *mockRateLimiterForPL) Allow(_ context.Context, _ string, _ int) (*engine.RateLimitResult, error) {
	if m.err != nil {
		return &engine.RateLimitResult{Allowed: false}, m.err
	}
	return &engine.RateLimitResult{Allowed: m.allowed}, nil
}

func (m *mockRateLimiterForPL) AllowN(_ context.Context, _ string, _ int, _ int) (*engine.RateLimitResult, error) {
	if m.err != nil {
		return &engine.RateLimitResult{Allowed: false}, m.err
	}
	return &engine.RateLimitResult{Allowed: m.allowed}, nil
}

func TestPlatformLimiter_RPM_RedisError_FailOpen(t *testing.T) {
	rl := &mockRateLimiterForPL{err: errors.New("redis down"), allowed: false}
	p := NewPlatformLimiter(rl, nil, 1000, 0)
	rc := model.NewRequestContext(60000)
	err := p.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("fail-open: expected nil, got %v", err)
	}
}

func TestPlatformLimiter_RPM_RedisError_FailClosed(t *testing.T) {
	rl := &mockRateLimiterForPL{err: errors.New("redis down"), allowed: false}
	p := NewPlatformLimiterWithOptions(rl, nil, 1000, 0, true)
	rc := model.NewRequestContext(60000)
	err := p.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err == nil {
		t.Error("fail-closed: expected error when Redis fails")
	}
}
```

注意：`engine.RateLimitResult` 在 mock 中需要 import `github.com/tokenplatform/gateway/internal/engine`。将该 import 加入文件头。

- [ ] **Step 6: 运行测试确认 FailClosed 测试失败**

```bash
go test ./internal/auth/... -run "TestPlatformLimiter" -v
```

Expected: `TestPlatformLimiter_RPM_RedisError_FailClosed` FAIL（当前无 `NewPlatformLimiterWithOptions`）

- [ ] **Step 7: 修改 `internal/auth/platform_limiter.go`，加 `rpmFailClosed` 和新构造函数**

将文件替换为：

```go
package auth

import (
	"net/http"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

// PlatformLimiter enforces platform-wide QPS and concurrency limits.
// Runs before KeyValidator — no identity needed, protects the entire gateway.
type PlatformLimiter struct {
	rateLimiter   engine.RateLimiter
	ccLimiter     engine.ConcurrencyLimiter
	rpmLimit      int
	ccLimit       int
	rpmFailClosed bool // true = Redis errors reject (fail-closed) instead of allow (fail-open)
}

// NewPlatformLimiter creates a platform limiter with fail-open Redis error handling.
func NewPlatformLimiter(rateLimiter engine.RateLimiter, ccLimiter engine.ConcurrencyLimiter, rpmLimit, ccLimit int) *PlatformLimiter {
	return NewPlatformLimiterWithOptions(rateLimiter, ccLimiter, rpmLimit, ccLimit, false)
}

// NewPlatformLimiterWithOptions creates a platform limiter with configurable fail policy.
// rpmFailClosed=true: Redis errors on RPM check → reject (fail-closed, recommended for production).
func NewPlatformLimiterWithOptions(rateLimiter engine.RateLimiter, ccLimiter engine.ConcurrencyLimiter, rpmLimit, ccLimit int, rpmFailClosed bool) *PlatformLimiter {
	return &PlatformLimiter{
		rateLimiter:   rateLimiter,
		ccLimiter:     ccLimiter,
		rpmLimit:      rpmLimit,
		ccLimit:       ccLimit,
		rpmFailClosed: rpmFailClosed,
	}
}

func (p *PlatformLimiter) Name() string { return "platform_limiter" }

func (p *PlatformLimiter) Check(r *http.Request, rc *model.RequestContext) error {
	if p.rateLimiter != nil && p.rpmLimit > 0 {
		windowKey := engine.WindowKey("gw:platform:rpm", "global", 60000)
		result, err := p.rateLimiter.Allow(r.Context(), windowKey, p.rpmLimit)
		if err != nil {
			if p.rpmFailClosed {
				return model.ErrLocalRateLimited
			}
			return nil // fail-open
		}
		if !result.Allowed {
			return model.ErrLocalRateLimited
		}
	}

	if p.ccLimiter != nil && p.ccLimit > 0 {
		_, err := p.ccLimiter.Acquire(r.Context(), "gw:platform:cc", p.ccLimit)
		if err != nil {
			return model.ErrLocalRateLimited
		}
		rc.PlatformCCAcquired = true
	}

	return nil
}
```

- [ ] **Step 8: 运行测试确认 PlatformLimiter 测试通过**

```bash
go test ./internal/auth/... -run "TestPlatformLimiter" -v
```

Expected: 所有 PASS

- [ ] **Step 9: 写 CombinedRateLimiter tenant fail-close 失败测试**

在 `internal/auth/combined_rate_limiter_test.go` 中追加：

```go
func TestCombinedRateLimiter_TenantRPM_RedisError_FailClosed(t *testing.T) {
	r := &mockRedisForCRL{counters: make(map[string]int64), evalErr: errors.New("redis down")}
	c := NewCombinedRateLimiterWithOptions(r, true)
	rc := model.NewRequestContext(60000)
	rc.KeyID = "k1"
	rc.TenantID = "t1"
	rc.Meta = &model.KeyMeta{TenantRPMLimit: 500}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err == nil {
		t.Error("expected error for tenant fail-closed when Redis down")
	}
}

func TestCombinedRateLimiter_KeyRPM_RedisError_StillFailOpen(t *testing.T) {
	// Key-level limits remain fail-open even with tenantLimitsFailClosed=true
	r := &mockRedisForCRL{counters: make(map[string]int64), evalErr: errors.New("redis down")}
	c := NewCombinedRateLimiterWithOptions(r, true)
	rc := model.NewRequestContext(60000)
	rc.KeyID = "k1"
	rc.Meta = &model.KeyMeta{RPMLimit: 100} // no tenant limits

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("key-level limits are fail-open: expected nil, got %v", err)
	}
}
```

- [ ] **Step 10: 运行测试确认新测试失败**

```bash
go test ./internal/auth/... -run "TestCombinedRateLimiter_Tenant.*Fail|TestCombinedRateLimiter_KeyRPM.*FailOpen" -v
```

Expected: FAIL（`NewCombinedRateLimiterWithOptions` 不存在）

- [ ] **Step 11: 修改 `internal/auth/combined_rate_limiter.go`，加 tenant fail-close**

1. 在 `rlEntry` struct 中加 `failClosed bool`：

```go
type rlEntry struct {
	key        string
	limit      int
	incr       int
	ttlMs      int64
	name       string
	failClosed bool // if true, Redis errors cause rejection for this entry
}
```

2. 在 `CombinedRateLimiter` struct 中加 `tenantLimitsFailClosed bool`：

```go
type CombinedRateLimiter struct {
	redis                  infra.RedisClient
	windowMs               int64
	tenantLimitsFailClosed bool
}
```

3. 新增构造函数（保留旧的）：

```go
// NewCombinedRateLimiterWithOptions creates a limiter with configurable fail policy.
// tenantFailClosed=true: tenant RPM/TPM limits fail-closed on Redis errors.
func NewCombinedRateLimiterWithOptions(redis infra.RedisClient, tenantFailClosed bool) *CombinedRateLimiter {
	return &CombinedRateLimiter{redis: redis, windowMs: 60000, tenantLimitsFailClosed: tenantFailClosed}
}
```

4. 修改 `Check()` 错误处理，将：

```go
if err != nil {
    return nil // fail-open: Redis error → allow request
}
```

改为：

```go
if err != nil {
    for _, e := range entries {
        if e.failClosed {
            slog.Warn("rate limit Redis error, fail-closed",
                "checker", e.name, "request_id", rc.RequestID)
            return combinedRateLimitError(e.name)
        }
    }
    return nil // all entries are fail-open
}
```

5. 修改 `buildEntries()` 中 tenant RPM 和 tenant TPM 条目，加 `failClosed: c.tenantLimitsFailClosed`：

```go
// ── Tenant-level RPM ─────────────────────────────────────────────────────
if rc.Meta.TenantRPMLimit > 0 && rc.TenantID != "" {
    entries = append(entries, rlEntry{
        key:        "gw:rpm:tenant:" + rc.TenantID + ":" + windowKey,
        limit:      rc.Meta.TenantRPMLimit, incr: 1, ttlMs: c.windowMs, name: "tenant_rpm",
        failClosed: c.tenantLimitsFailClosed,
    })
}

// ── Tenant-level TPM ─────────────────────────────────────────────────────
if rc.Meta.TenantTPMLimit > 0 && estimated > 0 && rc.TenantID != "" {
    entries = append(entries, rlEntry{
        key:        "gw:tpm:tenant:" + rc.TenantID + ":" + windowKey,
        limit:      rc.Meta.TenantTPMLimit, incr: estimated, ttlMs: c.windowMs, name: "tenant_tpm",
        failClosed: c.tenantLimitsFailClosed,
    })
}
```

- [ ] **Step 12: 运行全量测试**

```bash
go test ./internal/auth/... ./internal/engine/... -v
```

Expected: 所有 PASS

- [ ] **Step 13: 修改 `cmd/gateway/main.go` 传入 fail-close 选项**

找到 `main.go` 中以下两行并修改：

将：
```go
authChain.Register(auth.NewPlatformLimiter(platformRPMLimiter, concurrencyLimiter, gwConfig.Platform.PlatformRPM, gwConfig.Platform.PlatformCC))
```
改为：
```go
authChain.Register(auth.NewPlatformLimiterWithOptions(platformRPMLimiter, concurrencyLimiter, gwConfig.Platform.PlatformRPM, gwConfig.Platform.PlatformCC, true))
```

将：
```go
authChain.Register(auth.NewCombinedRateLimiter(redisClient))
```
改为：
```go
authChain.Register(auth.NewCombinedRateLimiterWithOptions(redisClient, true))
```

- [ ] **Step 14: 编译验证**

```bash
go build ./cmd/gateway/...
```

Expected: 无错误

- [ ] **Step 15: 运行全量测试**

```bash
go test -race -count=1 ./...
```

Expected: PASS

- [ ] **Step 16: Commit**

```bash
git add internal/engine/rate_limiter.go internal/engine/rate_limiter_test.go \
        internal/auth/platform_limiter.go internal/auth/platform_limiter_test.go \
        internal/auth/combined_rate_limiter.go internal/auth/combined_rate_limiter_test.go \
        cmd/gateway/main.go
git commit -m "feat(governance): fail-close option for platform RPM and tenant rate limits

- FixedWindowLimiter.Allow/AllowN now propagates Redis errors instead of
  silently returning Allowed=true; callers keep their existing error handling
- PlatformLimiter: NewPlatformLimiterWithOptions(rpmFailClosed=true)
- CombinedRateLimiter: NewCombinedRateLimiterWithOptions(tenantFailClosed=true)
  marks tenant_rpm/tenant_tpm entries fail-closed; key-level limits stay fail-open
- Production wiring uses fail-closed for both"
```

---

## Task 2: 主动健康探测间隔优化

**Files:**
- Modify: `internal/runtime/health_checker.go`
- Modify: `internal/runtime/health_checker_test.go`

### 背景

`defaultProbeInterval = 5 * time.Minute` 导致 provider 恢复后最慢需要 5 分钟才能被探测到重新加入路由。改为：常规探测 30s，Open 状态下额外启动 10s 快速恢复 ticker，加速 Circuit → Half-Open 转换被感知。

---

- [ ] **Step 1: 写新间隔常量失败测试**

在 `internal/runtime/health_checker_test.go` 追加：

```go
func TestHealthChecker_DefaultInterval_Is30s(t *testing.T) {
	hs := NewHealthState(nil, 10, 5, 3)
	hc := NewHealthChecker(hs, 0)
	if hc.interval != 30*time.Second {
		t.Errorf("expected default interval 30s, got %v", hc.interval)
	}
}

func TestHealthChecker_OpenProbeInterval_Is10s(t *testing.T) {
	hs := NewHealthState(nil, 10, 5, 3)
	hc := NewHealthChecker(hs, 0)
	if hc.openProbeInterval != 10*time.Second {
		t.Errorf("expected openProbeInterval 10s, got %v", hc.openProbeInterval)
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

```bash
go test ./internal/runtime/... -run "TestHealthChecker_DefaultInterval_Is30s|TestHealthChecker_OpenProbeInterval" -v
```

Expected: FAIL（`openProbeInterval` 字段不存在，默认值仍是 5min）

- [ ] **Step 3: 修改 `internal/runtime/health_checker.go`**

将常量改为：
```go
const (
	defaultProbeInterval    = 30 * time.Second
	defaultOpenProbeInterval = 10 * time.Second
	defaultProbeTimeout     = 5 * time.Second
)
```

在 `HealthChecker` struct 中加 `openProbeInterval time.Duration`：
```go
type HealthChecker struct {
	healthState       *HealthState
	providers         []ProviderEndpoint
	interval          time.Duration
	openProbeInterval time.Duration
	httpClient        *http.Client
	mu                sync.RWMutex
	wg                sync.WaitGroup
}
```

修改 `NewHealthChecker`：
```go
func NewHealthChecker(hs *HealthState, interval time.Duration) *HealthChecker {
	if interval <= 0 {
		interval = defaultProbeInterval
	}
	return &HealthChecker{
		healthState:       hs,
		interval:          interval,
		openProbeInterval: defaultOpenProbeInterval,
		httpClient: &http.Client{
			Timeout: defaultProbeTimeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}
```

修改 `Start()` 增加 Open 快速恢复 ticker：
```go
func (hc *HealthChecker) Start(ctx context.Context) {
	hc.wg.Add(1)
	go func() {
		defer hc.wg.Done()
		ticker := time.NewTicker(hc.interval)
		openTicker := time.NewTicker(hc.openProbeInterval)
		defer ticker.Stop()
		defer openTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				hc.probeAll(ctx)
			case <-openTicker.C:
				hc.probeOpen(ctx)
			}
		}
	}()
}
```

新增 `probeOpen()` 方法（仅探测当前 Open 状态的 provider）：
```go
// probeOpen probes only providers currently in Open circuit state.
// Called on a faster ticker to speed up recovery detection.
func (hc *HealthChecker) probeOpen(ctx context.Context) {
	hc.mu.RLock()
	providers := make([]ProviderEndpoint, len(hc.providers))
	copy(providers, hc.providers)
	hc.mu.RUnlock()

	for _, p := range providers {
		if hc.healthState.IsHealthy(p.ProviderID) {
			continue // closed or half-open — skip fast probe
		}
		if err := hc.probe(ctx, p); err != nil {
			slog.Debug("open provider probe failed", "provider", p.ProviderID, "error", err)
			hc.healthState.RecordFailure(p.ProviderID)
		} else {
			slog.Info("open provider probe succeeded, recording success",
				"provider", p.ProviderID)
			hc.healthState.RecordSuccess(p.ProviderID)
		}
	}
}
```

- [ ] **Step 4: 运行测试**

```bash
go test ./internal/runtime/... -v
```

Expected: 全部 PASS

- [ ] **Step 5: Commit**

```bash
git add internal/runtime/health_checker.go internal/runtime/health_checker_test.go
git commit -m "perf(health): reduce probe interval 5min→30s, add 10s fast-recovery ticker for Open providers"
```

---

## Task 3: Per-attempt 超时 + FallbackReason 字段

**Files:**
- Modify: `internal/model/request_context.go`
- Modify: `internal/dispatch/executor.go`
- Modify: `internal/configsync/types.go`
- Modify: `cmd/gateway/main.go`

### 背景

当前 `executor.TryPlans()` 用同一个 `ctx`（绑定请求总 deadline）发起每次 attempt。若 attempt 1 慢 provider 占用了 28s，attempt 2 只剩 2s，基本注定失败。通过 per-attempt context + `AttemptTimeoutMs` 配置，给每次 attempt 独立的时间预算。同时添加 `FallbackReason` 字段记录为什么触发了 fallback。

---

- [ ] **Step 1: 在 `internal/model/request_context.go` 添加 FallbackReason 字段**

在 `RequestContext` struct 中，在 `IsFallback bool` 下方加：

```go
FallbackReason string // last failure cause: "gate_rejected" / "upstream_5xx" / "upstream_429" / "attempt_timeout"
```

- [ ] **Step 2: 在 `internal/configsync/types.go` 的 PlatformConfig 添加 AttemptTimeoutMs**

在 `PlatformConfig` struct 中，在 `FirstTokenTimeout int` 下方加：

```go
AttemptTimeoutMs int `json:"attempt_timeout_ms"` // per-attempt deadline in ms; 0 = no per-attempt limit (uses total deadline)
```

- [ ] **Step 3: 写 per-attempt timeout 失败测试**

在 `internal/dispatch/executor_test.go` 中（文件如不存在则创建），追加：

```go
package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// slowTransport simulates an upstream that takes longer than the per-attempt timeout.
type slowTransport struct {
	delay time.Duration
}

func (s *slowTransport) Do(ctx context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	select {
	case <-time.After(s.delay):
		return &model.UpstreamResult{Success: true, StatusCode: 200}
	case <-ctx.Done():
		return &model.UpstreamResult{Success: false, StatusCode: 503, Error: ctx.Err()}
	}
}

func (s *slowTransport) Stream(ctx context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return s.Do(ctx, model.AttemptPlan{}, nil)
}

func TestExecutor_AttemptTimeout_CancelsSingleAttempt(t *testing.T) {
	transport := &slowTransport{delay: 500 * time.Millisecond}
	e := NewExecutor(providerctl.NewGateChain(), transport, nil,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.SetAttemptTimeoutMs(100) // 100ms per attempt, transport takes 500ms

	rc := model.NewRequestContext(5000) // 5s total deadline
	plans := []model.AttemptPlan{{ProviderID: "test", BaseURL: "http://test"}}
	w := httptest.NewRecorder()

	start := time.Now()
	result := e.TryPlans(context.Background(), plans, rc, w)
	elapsed := time.Since(start)

	if elapsed > 300*time.Millisecond {
		t.Errorf("attempt should have been cancelled at 100ms, took %v", elapsed)
	}
	if result != nil && result.Success {
		t.Error("expected nil/failure result when attempt times out")
	}
}

func TestExecutor_FallbackReason_SetOnUpstream5xx(t *testing.T) {
	transport := &upstream.StaticResultTransport{Result: &model.UpstreamResult{
		Success:    false,
		StatusCode: 503,
	}}
	e := NewExecutor(providerctl.NewGateChain(), transport, nil,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{
		{ProviderID: "p1", BaseURL: "http://p1"},
	}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if rc.FallbackReason != "upstream_5xx" {
		t.Errorf("expected FallbackReason=upstream_5xx, got %q", rc.FallbackReason)
	}
}
```

注意：`upstream.StaticResultTransport` 在下一步中创建。

- [ ] **Step 4: 在 `internal/upstream` 新增测试辅助 StaticResultTransport**

在 `internal/upstream/transport_test.go` 或新文件 `internal/upstream/static_transport.go` 中：

```go
package upstream

import (
	"context"
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
)

// StaticResultTransport always returns the given result. Used in tests.
type StaticResultTransport struct {
	Result *model.UpstreamResult
}

func (t *StaticResultTransport) Do(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	return t.Result
}

func (t *StaticResultTransport) Stream(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return t.Result
}
```

- [ ] **Step 5: 运行测试确认失败**

```bash
go test ./internal/dispatch/... -run "TestExecutor_Attempt|TestExecutor_Fallback" -v
```

Expected: FAIL（`SetAttemptTimeoutMs` 不存在，`StaticResultTransport` 待创建）

- [ ] **Step 6: 修改 `internal/dispatch/executor.go`，加 attemptTimeoutMs 和 FallbackReason 记录**

1. 在 `Executor` struct 中加：
```go
attemptTimeoutMs int64 // per-attempt deadline in ms; 0 = use request ctx as-is
```

2. 在 `NewExecutor` 返回语句中保持 `attemptTimeoutMs: 0`（默认禁用）。

3. 添加 setter：
```go
// SetAttemptTimeoutMs sets the per-attempt context deadline.
// Each attempt gets a fresh context with this timeout, capped by the request deadline.
func (e *Executor) SetAttemptTimeoutMs(ms int64) {
	e.attemptTimeoutMs = ms
}
```

4. 在 `TryPlans()` 的 `for _, plan := range plans` 循环中，在 gate check 之后、transport 调用之前，加 per-attempt context：

```go
// Per-attempt context: cap attempt duration independently of total request deadline.
attemptCtx := ctx
var attemptCancel context.CancelFunc
if e.attemptTimeoutMs > 0 {
	attemptCtx, attemptCancel = context.WithTimeout(ctx, time.Duration(e.attemptTimeoutMs)*time.Millisecond)
}
```

5. 将 transport 调用改为使用 `attemptCtx`：

```go
var result *model.UpstreamResult
if rc.Stream {
	streamWriter := e.wrapStreamWriter(w, plan.ProviderID, rc.InboundProtocol)
	result = e.transport.Stream(attemptCtx, plan, rc, streamWriter)
} else {
	result = e.transport.Do(attemptCtx, plan, rc)
}
if attemptCancel != nil {
	attemptCancel()
}
```

6. 在 transport 调用后，在 `if !result.Success` 分支中记录 FallbackReason（当前代码在 `if result.Success` 返回后，继续走失败路径）。在 `lastResult = result` 这行之前加：

```go
// Record why this attempt failed (used by FallbackReason in UsageEvent).
if result.StatusCode == 429 {
	rc.FallbackReason = "upstream_429"
} else if result.StatusCode >= 500 {
	rc.FallbackReason = "upstream_5xx"
} else if attemptCtx.Err() != nil {
	rc.FallbackReason = "attempt_timeout"
}
```

也在 gate reject 的 `continue` 前加：

```go
if rc.FallbackReason == "" {
	rc.FallbackReason = "gate_rejected"
}
```

7. 在成功返回时清除（如果是第一次 attempt 就成功，不算 fallback）：

```go
if result.Success {
	rc.IsFallback = attempts > 1
	rc.FallbackCount = attempts - 1
	if attempts == 1 {
		rc.FallbackReason = "" // first attempt succeeded, no fallback reason
	}
	return result
}
```

- [ ] **Step 7: 修改 `cmd/gateway/main.go` 传入 AttemptTimeoutMs**

找到 `dispatcher` 初始化处，在 `dispatcher.SetTPMCorrector(...)` 之后添加：

```go
if gwConfig.Platform.AttemptTimeoutMs > 0 {
	dispatcher.SetAttemptTimeoutMs(gwConfig.Platform.AttemptTimeoutMs)
}
```

并在 `Dispatcher` 上添加转发方法（见下一步）。

- [ ] **Step 8: 在 `internal/dispatch/dispatch.go` 添加 SetAttemptTimeoutMs 转发**

在 `SetMetrics` 方法下方加：

```go
// SetAttemptTimeoutMs propagates the per-attempt timeout to the executor.
func (d *Dispatcher) SetAttemptTimeoutMs(ms int64) {
	d.executor.SetAttemptTimeoutMs(ms)
}
```

- [ ] **Step 9: 运行全量测试**

```bash
go test -race -count=1 ./...
```

Expected: PASS

- [ ] **Step 10: Commit**

```bash
git add internal/model/request_context.go \
        internal/configsync/types.go \
        internal/dispatch/executor.go \
        internal/dispatch/dispatch.go \
        internal/upstream/static_transport.go \
        internal/dispatch/executor_test.go \
        cmd/gateway/main.go
git commit -m "feat(dispatch): per-attempt timeout context + FallbackReason field

- PlatformConfig.AttemptTimeoutMs: per-attempt deadline (0 = disabled)
- Executor.SetAttemptTimeoutMs: wraps each attempt in context.WithTimeout
- rc.FallbackReason: records last failure cause for UsageEvent
  (gate_rejected / upstream_5xx / upstream_429 / attempt_timeout)"
```

---

## Task 4: UsageEvent FallbackReason 字段

**Files:**
- Modify: `internal/model/events.go`
- Modify: `internal/response/event_builder.go`
- Modify: `internal/response/event_builder_test.go` (create if missing)

---

- [ ] **Step 1: 写 FallbackReason 传递的失败测试**

在 `internal/response/event_builder_test.go` 中追加（文件如不存在则创建）：

```go
package response

import (
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestBuildUsageEvent_FallbackReason_Propagated(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.StartTime = time.Now()
	rc.ProviderID = "openai"
	rc.IsFallback = true
	rc.FallbackCount = 1
	rc.FallbackReason = "upstream_5xx"
	rc.StatusCode = 200

	event := BuildUsageEvent(rc)

	if event.FallbackReason != "upstream_5xx" {
		t.Errorf("expected FallbackReason=upstream_5xx, got %q", event.FallbackReason)
	}
}

func TestBuildUsageEvent_NoFallback_EmptyReason(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.StartTime = time.Now()
	rc.ProviderID = "openai"
	rc.IsFallback = false
	rc.FallbackReason = ""
	rc.StatusCode = 200

	event := BuildUsageEvent(rc)

	if event.FallbackReason != "" {
		t.Errorf("expected empty FallbackReason, got %q", event.FallbackReason)
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

```bash
go test ./internal/response/... -run "TestBuildUsageEvent_FallbackReason" -v
```

Expected: FAIL（`UsageEvent.FallbackReason` 字段不存在）

- [ ] **Step 3: 在 `internal/model/events.go` 添加 FallbackReason**

在 `UsageEvent` 的 `FallbackCount int` 字段后面加：

```go
FallbackReason  string `json:"fallback_reason,omitempty"`  // gate_rejected / upstream_5xx / upstream_429 / attempt_timeout
```

- [ ] **Step 4: 在 `internal/response/event_builder.go` 的 BuildUsageEvent 填充字段**

在 `IsFallback:    rc.IsFallback,` 行下方加：

```go
FallbackCount:   rc.FallbackCount,
FallbackReason:  rc.FallbackReason,
```

注意：确认原有 `FallbackCount: rc.FallbackCount,` 行是否已存在，如存在则只需添加 `FallbackReason` 一行。

- [ ] **Step 5: 运行测试**

```bash
go test ./internal/response/... ./internal/model/... -v
```

Expected: 全部 PASS

- [ ] **Step 6: Commit**

```bash
git add internal/model/events.go internal/response/event_builder.go internal/response/event_builder_test.go
git commit -m "feat(observe): add FallbackReason to UsageEvent for fallback diagnostics"
```

---

## Task 5: cmd/gateway wiring 提取

**Files:**
- Create: `cmd/gateway/wiring.go`
- Modify: `cmd/gateway/main.go`

### 背景

`main.go` 当前 568 行，初始化逻辑与启动逻辑混在一起。将 auth chain 和 gate chain 的构建提取为独立函数，同时在 main() 中以注释明确标注主链路各阶段的职责边界。

---

- [ ] **Step 1: 创建 `cmd/gateway/wiring.go`，提取 buildAuthChain**

```go
package main

import (
	"log/slog"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/observe"
)

// buildAuthChain constructs the admission chain in execution order:
//
//	PreAuthIPLimiter → PlatformLimiter → IPBlocklist → AbuseDetector →
//	KeyValidator → StatusChecker → ExpiryChecker → IPWhitelistChecker →
//	ModelPermissionChecker → CombinedRateLimiter → IdempotencyChecker →
//	QuotaAdmissionChecker
//
// Phase rule: checkers that don't require key identity run before KeyValidator.
func buildAuthChain(
	redisClient infra.RedisClient,
	keyMetaStore auth.KeyMetaStore,
	hmacSecret string,
	gwConfig *configsync.GatewayConfig,
	concurrencyLimiter engine.ConcurrencyLimiter,
	emitter observe.EventEmitter,
) (*auth.Chain, *auth.IPBlocklistChecker, *auth.AbuseDetector) {
	chain := auth.NewChain()

	// ── Pre-identity (no key lookup needed) ───────────────────────────────
	preAuthLimiter := engine.NewFixedWindowLimiter(redisClient, 60000)
	chain.Register(auth.NewPreAuthIPLimiter(preAuthLimiter, 60))

	if gwConfig.Platform.PlatformRPM > 0 || gwConfig.Platform.PlatformCC > 0 {
		platformRPMLimiter := engine.NewFixedWindowLimiter(redisClient, 60000)
		chain.Register(auth.NewPlatformLimiterWithOptions(
			platformRPMLimiter, concurrencyLimiter,
			gwConfig.Platform.PlatformRPM, gwConfig.Platform.PlatformCC,
			true, // rpmFailClosed: platform total RPM is a hard limit
		))
		slog.Info("platform limiter enabled",
			"rpm", gwConfig.Platform.PlatformRPM,
			"cc", gwConfig.Platform.PlatformCC)
	}

	ipBlocklist := auth.NewIPBlocklistChecker()
	if gwConfig.Security != nil && len(gwConfig.Security.BlockedIPs) > 0 {
		ipBlocklist.UpdateBlocklist(gwConfig.Security.BlockedIPs)
		slog.Info("IP blocklist loaded", "count", len(gwConfig.Security.BlockedIPs))
	}
	chain.Register(ipBlocklist)

	abuseDetector := auth.NewAbuseDetector(redisClient, 20, 300, 3600)
	chain.Register(abuseDetector)

	// ── Post-identity (requires key lookup) ───────────────────────────────
	chain.Register(auth.NewKeyValidator(hmacSecret, keyMetaStore))
	chain.Register(auth.NewStatusChecker())
	chain.Register(auth.NewExpiryChecker())
	chain.Register(auth.NewIPWhitelistChecker())
	chain.Register(auth.NewModelPermissionChecker())
	chain.Register(auth.NewCombinedRateLimiterWithOptions(redisClient, true))
	chain.Register(auth.NewIdempotencyChecker(redisClient))
	chain.Register(auth.NewQuotaAdmissionCheckerWithEmitter(redisClient, emitter))

	slog.Info("auth chain initialized", "checkers", chain.Len())
	return chain, ipBlocklist, abuseDetector
}
```

- [ ] **Step 2: 创建 buildGateChain 函数（追加到 wiring.go）**

```go
// buildGateChain constructs the provider-side flow control chain:
//
//	BudgetGate (optional) → ModelRPMGate (optional) → UpstreamKeyRPMGate →
//	ModelTPMGate (optional) → UpstreamKeyTPMGate → ProviderConcurrencyGate (optional)
func buildGateChain(
	redisClient infra.RedisClient,
	gwConfig *configsync.GatewayConfig,
) (*providerctl.GateChain, map[string]int) {
	gates := providerctl.NewGateChain()

	budgetLimits := parseBudgetLimits(gwConfig.Platform.ProviderBudgets)
	if len(budgetLimits) > 0 {
		gates.Register(providerctl.NewBudgetGate(redisClient, 0.8, budgetLimits))
		slog.Info("budget gate enabled", "providers", len(budgetLimits))
	}

	modelRPMLimits := parseModelRPMLimits(gwConfig.Platform.ModelLimits)
	if len(modelRPMLimits) > 0 {
		modelRPMLimiter := engine.NewFixedWindowLimiter(redisClient, 60000)
		gates.Register(providerctl.NewModelRPMGate(modelRPMLimiter, modelRPMLimits))
		slog.Info("model RPM gate enabled", "models", len(modelRPMLimits))
	}

	upstreamKeyRPMLimiter := engine.NewFixedWindowLimiter(redisClient, 60000)
	gates.Register(providerctl.NewUpstreamKeyRPMGate(upstreamKeyRPMLimiter))

	modelTPMLimits := parseModelTPMLimits(gwConfig.Platform.ModelLimits)
	if len(modelTPMLimits) > 0 {
		modelTPMLimiter := engine.NewFixedWindowLimiter(redisClient, 60000)
		gates.Register(providerctl.NewModelTPMGate(modelTPMLimiter, modelTPMLimits))
		slog.Info("model TPM gate enabled", "models", len(modelTPMLimits))
	}

	upstreamKeyTPMLimiter := engine.NewFixedWindowLimiter(redisClient, 60000)
	gates.Register(providerctl.NewUpstreamKeyTPMGate(upstreamKeyTPMLimiter))

	providerCCLimits := parseProviderCCLimits(gwConfig.Platform.ModelLimits)
	if len(providerCCLimits) > 0 {
		gates.Register(providerctl.NewProviderConcurrencyGate(redisClient, providerCCLimits))
		slog.Info("provider concurrency gate enabled", "providers", len(providerCCLimits))
	}

	return gates, providerCCLimits
}
```

注意：`wiring.go` 需要加 `providerctl` import：`"github.com/tokenplatform/gateway/internal/providerctl"`

- [ ] **Step 3: 修改 `cmd/gateway/main.go` 使用 wiring 函数**

找到 `main()` 中 `// ---- 4. Auth chain ----` 到 `// ---- 5. Routing ----` 之间的块，替换为：

```go
// ---- 4. Auth chain ----
// Phase ordering: pre-identity checks (IP/platform/blocklist/abuse) before key lookup;
// rate control after key identity is established; quota admission last (most expensive).
keyMetaStore := auth.NewRedisKeyMetaStore(redisClient, 10000, 300000)
hmacSecret := os.Getenv("GATEWAY_HMAC_SECRET")
if hmacSecret == "" {
	hmacSecret = "default-hmac-secret-change-in-production"
	slog.Warn("using default HMAC secret, set GATEWAY_HMAC_SECRET in production")
}
concurrencyLimiter := engine.NewSimpleConcurrencyLimiter(redisClient)
authChain, ipBlocklist, abuseDetector := buildAuthChain(
	redisClient, keyMetaStore, hmacSecret, gwConfig, concurrencyLimiter, emitter,
)
```

找到 `// ---- 6. Provider control ----` 到 `// ---- 7. Adapter registry` 之间的块，替换为：

```go
// ---- 6. Provider control ----
// Gate ordering: budget (financial) → model RPM/TPM (platform QoS) →
// upstream key RPM/TPM (vendor limits) → provider concurrency (isolation).
gates, providerCCLimits := buildGateChain(redisClient, gwConfig)
```

- [ ] **Step 4: 编译**

```bash
go build ./cmd/gateway/...
```

Expected: 无错误

- [ ] **Step 5: 运行全量测试**

```bash
go test -race -count=1 ./...
```

Expected: PASS

- [ ] **Step 6: Commit**

```bash
git add cmd/gateway/wiring.go cmd/gateway/main.go
git commit -m "refactor(gateway): extract buildAuthChain/buildGateChain to wiring.go

main.go: document phase ordering in inline comments, delegate chain
construction to dedicated builder functions, reducing main() by ~80 lines"
```

---

## 完成后检查清单

- [ ] `go test -race -count=1 ./...` 全绿
- [ ] `go build ./cmd/gateway/...` 无报错
- [ ] `golangci-lint run ./...` 无新 lint 错误
- [ ] 5 条 P0/P1 问题已全部对应 commit

| 问题 | Task | 已解决 |
|------|------|--------|
| P0.2 tenant/平台限流 fail-open | Task 1 | ✓ |
| P0.4 主动探测 5min 过长 | Task 2 | ✓ |
| P1.2 per-attempt 超时缺失 | Task 3 | ✓ |
| P1.4 FallbackReason 观测字段 | Task 3+4 | ✓ |
| P0.5 main.go 职责混乱 | Task 5 | ✓ |
