# Security P0 Checkers Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 实现四个 P0 风控 Checker：认证前 IP 限速、爆破检测+动态封禁、租户级 RPM/TPM、SSE 独立并发池。

**Architecture:**
- 四个 Checker 均遵循现有 `auth.AdmissionChecker` 接口（`Check(r, rc) error` + `Name() string`），注册到 `auth.Chain`。
- `AbuseDetector` 额外暴露 `RecordAuthFailure(ctx, ip)` 方法，由 `ingress.Server.authAndDispatch` 在 auth 链返回 401/403 后调用。
- `KeyMeta` 新增三个字段（`TenantRPMLimit`、`TenantTPMLimit`、`SSEConcurrency`），控制面通过 `configsync.BuildKeyMeta` 写入。

**Tech Stack:** Go 标准库，`engine.FixedWindowLimiter`（已有），`engine.ConcurrencyLimiter`（已有），`infra.RedisClient.Eval`（Lua 原子操作），`infra.RedisClient.Get/Set`。

---

## 文件结构

| 操作 | 文件 | 职责 |
|------|------|------|
| 修改 | `internal/model/keymeta.go` | 增加 TenantRPMLimit、TenantTPMLimit、SSEConcurrency |
| 修改 | `internal/configsync/keymeta_builder.go` | BuildKeyMeta 填写新字段 |
| 修改 | `internal/configsync/keymeta_builder_test.go` | 覆盖新字段 |
| 新建 | `internal/auth/preauth_limiter.go` | 认证前 IP 限速 Checker |
| 新建 | `internal/auth/preauth_limiter_test.go` | |
| 新建 | `internal/auth/abuse_detector.go` | 爆破检测 + 动态封禁（Check + RecordAuthFailure）|
| 新建 | `internal/auth/abuse_detector_test.go` | |
| 新建 | `internal/auth/tenant_limiter.go` | 租户级 RPM Checker + TPM Checker |
| 新建 | `internal/auth/tenant_limiter_test.go` | |
| 新建 | `internal/auth/stream_concurrency_checker.go` | SSE 独立并发池 Checker |
| 新建 | `internal/auth/stream_concurrency_checker_test.go` | |
| 修改 | `internal/ingress/server.go` | Server struct + authAndDispatch 调用 RecordAuthFailure |
| 修改 | `cmd/gateway/main.go` | 注册四个新 Checker |

---

## Task 1：KeyMeta 新增三个字段

**Files:**
- Modify: `internal/model/keymeta.go`
- Modify: `internal/configsync/keymeta_builder.go`
- Modify: `internal/configsync/keymeta_builder_test.go`

- [ ] **Step 1.1：修改 `internal/model/keymeta.go`**

在 `QuotaTotal` 字段之后加三行：

```go
type KeyMeta struct {
	KeyID         string   `json:"key_id"`
	TenantID      string   `json:"tenant_id"`
	TeamID        string   `json:"team_id,omitempty"`
	EntitlementID string   `json:"entitlement_id,omitempty"`
	Status        string   `json:"status"`
	ExpiresAt     int64    `json:"expires_at"`
	IPWhitelist   []string `json:"ip_whitelist"`
	AllowedModels []string `json:"allowed_models"`
	RPMLimit      int      `json:"rpm_limit"`
	TPMLimit      int      `json:"tpm_limit"`
	Concurrency   int      `json:"concurrency"`
	QuotaTotal    int64    `json:"quota_total"`
	TenantRPMLimit int     `json:"tenant_rpm_limit,omitempty"` // 0 = no tenant-level RPM limit
	TenantTPMLimit int     `json:"tenant_tpm_limit,omitempty"` // 0 = no tenant-level TPM limit
	SSEConcurrency int     `json:"sse_concurrency,omitempty"`  // 0 = no SSE-specific concurrency limit
	KeyHash       string   `json:"key_hash"`
}
```

- [ ] **Step 1.2：修改 `internal/configsync/keymeta_builder.go`**

在 `KeyMetaInput` 结构体加三个字段：

```go
type KeyMetaInput struct {
	KeyID         string
	TenantID      string
	TeamID        string
	EntitlementID string
	RawKey        string
	Status        string
	ExpiresAt     int64
	IPWhitelist   []string
	AllowedModels []string
	RPMLimit      int
	TPMLimit      int
	Concurrency   int
	QuotaTotal    int64
	TenantRPMLimit int
	TenantTPMLimit int
	SSEConcurrency int
}
```

在 `BuildKeyMeta` 的 return 语句加三行：

```go
return &model.KeyMeta{
	KeyID:          input.KeyID,
	TenantID:       input.TenantID,
	TeamID:         input.TeamID,
	EntitlementID:  input.EntitlementID,
	Status:         input.Status,
	ExpiresAt:      input.ExpiresAt,
	IPWhitelist:    input.IPWhitelist,
	AllowedModels:  input.AllowedModels,
	RPMLimit:       input.RPMLimit,
	TPMLimit:       input.TPMLimit,
	Concurrency:    input.Concurrency,
	QuotaTotal:     input.QuotaTotal,
	TenantRPMLimit: input.TenantRPMLimit,
	TenantTPMLimit: input.TenantTPMLimit,
	SSEConcurrency: input.SSEConcurrency,
	KeyHash:        hash,
}
```

- [ ] **Step 1.3：读取 `internal/configsync/keymeta_builder_test.go`，确认现有测试结构，追加测试**

在文件末尾追加：

```go
func TestBuildKeyMeta_NewFields(t *testing.T) {
	input := &KeyMetaInput{
		KeyID:          "k1",
		TenantID:       "t1",
		RawKey:         "sk-test",
		Status:         "active",
		TenantRPMLimit: 500,
		TenantTPMLimit: 50000,
		SSEConcurrency: 10,
	}
	meta := BuildKeyMeta(input, "secret")
	if meta.TenantRPMLimit != 500 {
		t.Errorf("expected TenantRPMLimit=500, got %d", meta.TenantRPMLimit)
	}
	if meta.TenantTPMLimit != 50000 {
		t.Errorf("expected TenantTPMLimit=50000, got %d", meta.TenantTPMLimit)
	}
	if meta.SSEConcurrency != 10 {
		t.Errorf("expected SSEConcurrency=10, got %d", meta.SSEConcurrency)
	}
}
```

- [ ] **Step 1.4：运行测试确认通过**

```bash
go test ./internal/model/ ./internal/configsync/ -v -count=1
```

预期：PASS。

- [ ] **Step 1.5：Commit**

```bash
git add internal/model/keymeta.go internal/configsync/keymeta_builder.go internal/configsync/keymeta_builder_test.go
git commit -m "feat(model): add TenantRPMLimit, TenantTPMLimit, SSEConcurrency to KeyMeta"
```

---

## Task 2：认证前 IP 限速（PreAuthIPLimiter）

认证前按来源 IP 限速，防止未授权的高频扫 Key 请求。运行在 Chain 最前面，不需要任何身份信息。

**Files:**
- Create: `internal/auth/preauth_limiter.go`
- Create: `internal/auth/preauth_limiter_test.go`

- [ ] **Step 2.1：写失败测试**

创建 `internal/auth/preauth_limiter_test.go`：

```go
package auth

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestPreAuthIPLimiter_Allowed(t *testing.T) {
	c := NewPreAuthIPLimiter(&mockRateLimiter{allowed: true}, 60)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "1.2.3.4"

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil, got %v", err)
	}
}

func TestPreAuthIPLimiter_Exceeded(t *testing.T) {
	c := NewPreAuthIPLimiter(&mockRateLimiter{allowed: false}, 60)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "1.2.3.4"

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err == nil {
		t.Error("expected error when rate limited")
	}
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError, got %T", err)
	}
	if apiErr.HTTPStatus != 429 {
		t.Errorf("expected 429, got %d", apiErr.HTTPStatus)
	}
}

func TestPreAuthIPLimiter_ZeroLimit_NoCheck(t *testing.T) {
	c := NewPreAuthIPLimiter(&mockRateLimiter{allowed: false}, 0)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "1.2.3.4"

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil when limit=0, got %v", err)
	}
}

func TestPreAuthIPLimiter_EmptyIP_Skip(t *testing.T) {
	c := NewPreAuthIPLimiter(&mockRateLimiter{allowed: false}, 60)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = ""

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil for empty IP, got %v", err)
	}
}

func TestPreAuthIPLimiter_RedisError_FailOpen(t *testing.T) {
	c := NewPreAuthIPLimiter(&mockRateLimiter{err: errRedisDown}, 60)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "1.2.3.4"

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected fail-open, got %v", err)
	}
}

func TestPreAuthIPLimiter_Name(t *testing.T) {
	c := NewPreAuthIPLimiter(nil, 60)
	if c.Name() != "preauth_ip_limiter" {
		t.Errorf("expected preauth_ip_limiter, got %s", c.Name())
	}
}
```

- [ ] **Step 2.2：运行确认失败**

```bash
go test ./internal/auth/ -run TestPreAuthIPLimiter -v
```

预期：编译错误（NewPreAuthIPLimiter 未定义）。

- [ ] **Step 2.3：实现 `internal/auth/preauth_limiter.go`**

```go
package auth

import (
	"net/http"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

// PreAuthIPLimiter rate-limits requests by source IP before any key validation.
// Prevents unauthenticated high-frequency key scanning. Fail-open on Redis errors.
type PreAuthIPLimiter struct {
	limiter  engine.RateLimiter
	limit    int   // max requests per minute per IP; 0 = disabled
	windowMs int64 // rate window in ms, default 60000
}

// NewPreAuthIPLimiter creates an IP rate limiter. limit=0 disables it.
func NewPreAuthIPLimiter(limiter engine.RateLimiter, limit int) *PreAuthIPLimiter {
	return &PreAuthIPLimiter{limiter: limiter, limit: limit, windowMs: 60000}
}

func (c *PreAuthIPLimiter) Name() string { return "preauth_ip_limiter" }

func (c *PreAuthIPLimiter) Check(r *http.Request, rc *model.RequestContext) error {
	if c.limit <= 0 || c.limiter == nil {
		return nil
	}
	ip := rc.ClientIP
	if ip == "" {
		return nil
	}

	windowKey := engine.WindowKey("gw:abuse:ip_rpm", ip, c.windowMs)
	result, err := c.limiter.Allow(r.Context(), windowKey, c.limit)
	if err != nil {
		return nil // fail-open
	}
	if !result.Allowed {
		return &model.APIError{
			HTTPStatus: 429,
			Type:       "rate_limit_error",
			Code:       "ip_rate_limited",
			Message:    "Too many requests from this IP address",
		}
	}
	return nil
}
```

- [ ] **Step 2.4：运行测试确认通过**

```bash
go test ./internal/auth/ -run TestPreAuthIPLimiter -v
```

预期：全部 PASS。

- [ ] **Step 2.5：Commit**

```bash
git add internal/auth/preauth_limiter.go internal/auth/preauth_limiter_test.go
git commit -m "feat(auth): add PreAuthIPLimiter — per-IP rate limit before key validation"
```

---

## Task 3：爆破检测 + 动态封禁（AbuseDetector）

统计每个 IP 的 401/403 失败次数。5 分钟窗口内超过阈值（默认 20 次）自动写入 `gw:block:ip:{ip}`（TTL 1 小时）。`Check()` 方法检查动态封禁状态，注册到 Chain；`RecordAuthFailure()` 由 server.go 在 auth 失败后调用。

**Files:**
- Create: `internal/auth/abuse_detector.go`
- Create: `internal/auth/abuse_detector_test.go`
- Modify: `internal/ingress/server.go`

- [ ] **Step 3.1：写失败测试**

创建 `internal/auth/abuse_detector_test.go`：

```go
package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// mockRedis is a minimal in-memory Redis stub for testing AbuseDetector.
type mockRedis struct {
	mu   sync.Mutex
	data map[string]string
	ttls map[string]time.Time
	err  error // if non-nil, all calls return this error
}

func newMockRedis() *mockRedis {
	return &mockRedis{data: make(map[string]string), ttls: make(map[string]time.Time)}
}

func (m *mockRedis) Eval(_ context.Context, script string, keys []string, args ...any) (any, error) {
	if m.err != nil {
		return nil, m.err
	}
	// Minimal Lua emulation for luaRecordAuthFail:
	// INCR count_key, EXPIRE if new, SET ban_key if threshold reached.
	m.mu.Lock()
	defer m.mu.Unlock()

	countKey := keys[0]
	banKey := keys[1]
	winTTL := int64(300)
	threshold := int64(20)
	banTTL := int64(3600)
	if len(args) >= 3 {
		if v, ok := args[0].(int64); ok { winTTL = v }
		if v, ok := args[1].(int64); ok { threshold = v }
		if v, ok := args[2].(int64); ok { banTTL = v }
	}

	cur := int64(0)
	if s, ok := m.data[countKey]; ok {
		fmt.Sscanf(s, "%d", &cur)
	}
	cur++
	m.data[countKey] = fmt.Sprintf("%d", cur)
	if cur == 1 {
		m.ttls[countKey] = time.Now().Add(time.Duration(winTTL) * time.Second)
	}
	if cur >= threshold {
		m.data[banKey] = "1"
		m.ttls[banKey] = time.Now().Add(time.Duration(banTTL) * time.Second)
	}
	return cur, nil
}

func (m *mockRedis) Get(_ context.Context, key string) (string, error) {
	if m.err != nil {
		return "", m.err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[key]
	if !ok {
		return "", errors.New("redis: nil")
	}
	return v, nil
}

func (m *mockRedis) Set(_ context.Context, key, value string, _ int) error {
	if m.err != nil { return m.err }
	m.mu.Lock(); defer m.mu.Unlock()
	m.data[key] = value
	return nil
}
func (m *mockRedis) Incr(_ context.Context, key string) (int64, error) { return 0, nil }
func (m *mockRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) { return 0, nil }
func (m *mockRedis) Decr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *mockRedis) Ping(_ context.Context) error { return nil }
func (m *mockRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) { return nil, nil }
func (m *mockRedis) HGet(_ context.Context, _, _ string) (string, error) { return "", nil }
func (m *mockRedis) HSet(_ context.Context, _, _, _ string) error { return nil }
func (m *mockRedis) HDel(_ context.Context, _, _ string) error { return nil }
func (m *mockRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) { return nil, nil }
func (m *mockRedis) PTTL(_ context.Context, _ string) (int64, error) { return -1, nil }
func (m *mockRedis) Close() error { return nil }

func TestAbuseDetector_Check_NotBanned(t *testing.T) {
	r := newMockRedis()
	d := NewAbuseDetector(r, 20, 300, 3600)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "1.2.3.4"

	err := d.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil for non-banned IP, got %v", err)
	}
}

func TestAbuseDetector_Check_Banned(t *testing.T) {
	r := newMockRedis()
	r.data["gw:block:ip:1.2.3.4"] = "1"
	d := NewAbuseDetector(r, 20, 300, 3600)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "1.2.3.4"

	err := d.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err == nil {
		t.Error("expected error for banned IP")
	}
	apiErr, ok := err.(*model.APIError)
	if !ok || apiErr.HTTPStatus != 403 {
		t.Errorf("expected 403 APIError, got %v", err)
	}
}

func TestAbuseDetector_RecordAuthFailure_AutoBan(t *testing.T) {
	r := newMockRedis()
	d := NewAbuseDetector(r, 3, 300, 3600) // threshold=3 for fast test

	for i := 0; i < 3; i++ {
		d.RecordAuthFailure(context.Background(), "5.5.5.5")
	}

	banKey := "gw:block:ip:5.5.5.5"
	r.mu.Lock()
	_, banned := r.data[banKey]
	r.mu.Unlock()
	if !banned {
		t.Error("expected IP to be auto-banned after threshold failures")
	}
}

func TestAbuseDetector_RecordAuthFailure_BelowThreshold_NoBan(t *testing.T) {
	r := newMockRedis()
	d := NewAbuseDetector(r, 5, 300, 3600)

	d.RecordAuthFailure(context.Background(), "6.6.6.6")
	d.RecordAuthFailure(context.Background(), "6.6.6.6")

	banKey := "gw:block:ip:6.6.6.6"
	r.mu.Lock()
	_, banned := r.data[banKey]
	r.mu.Unlock()
	if banned {
		t.Error("should not ban before threshold")
	}
}

func TestAbuseDetector_Check_RedisError_FailOpen(t *testing.T) {
	r := &mockRedis{err: errors.New("redis down"), data: make(map[string]string), ttls: make(map[string]time.Time)}
	d := NewAbuseDetector(r, 20, 300, 3600)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "7.7.7.7"

	err := d.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected fail-open on Redis error, got %v", err)
	}
}

func TestAbuseDetector_EmptyIP_Skip(t *testing.T) {
	r := newMockRedis()
	d := NewAbuseDetector(r, 20, 300, 3600)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = ""

	err := d.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil for empty IP, got %v", err)
	}
}

func TestAbuseDetector_Name(t *testing.T) {
	d := NewAbuseDetector(nil, 20, 300, 3600)
	if d.Name() != "abuse_detector" {
		t.Errorf("expected abuse_detector, got %s", d.Name())
	}
}
```

- [ ] **Step 3.2：运行确认失败**

```bash
go test ./internal/auth/ -run TestAbuseDetector -v
```

预期：编译错误（NewAbuseDetector 未定义）。

- [ ] **Step 3.3：实现 `internal/auth/abuse_detector.go`**

```go
package auth

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// AbuseDetector detects and blocks brute-force key scanning attempts.
//
// Two responsibilities:
//  1. Check() — runs in auth Chain: rejects IPs in the dynamic ban set.
//  2. RecordAuthFailure() — called after auth 401/403: increments failure counter
//     and auto-bans when threshold is exceeded within the window.
type AbuseDetector struct {
	redis     infra.RedisClient
	threshold int64 // failures in window before auto-ban; default 20
	windowSec int64 // failure counting window in seconds; default 300 (5 min)
	banTTLSec int64 // how long the ban lasts in seconds; default 3600 (1 hour)
}

// NewAbuseDetector creates an AbuseDetector. Pass nil redis to disable (fail-open).
func NewAbuseDetector(redis infra.RedisClient, threshold, windowSec, banTTLSec int64) *AbuseDetector {
	return &AbuseDetector{
		redis:     redis,
		threshold: threshold,
		windowSec: windowSec,
		banTTLSec: banTTLSec,
	}
}

func (d *AbuseDetector) Name() string { return "abuse_detector" }

// Check rejects requests from dynamically banned IPs.
// Runs in the auth Chain — fail-open on Redis errors.
func (d *AbuseDetector) Check(r *http.Request, rc *model.RequestContext) error {
	if d.redis == nil {
		return nil
	}
	ip := rc.ClientIP
	if ip == "" {
		return nil
	}

	banKey := fmt.Sprintf("gw:block:ip:%s", ip)
	val, err := d.redis.Get(r.Context(), banKey)
	if err != nil {
		return nil // key not found or Redis error → fail-open
	}
	if val != "" {
		return &model.APIError{
			HTTPStatus: 403,
			Type:       "auth_error",
			Code:       "ip_blocked",
			Message:    "Access denied",
		}
	}
	return nil
}

// luaRecordAuthFail atomically increments the failure counter, sets TTL on first
// increment, and writes the ban key when the threshold is reached.
const luaRecordAuthFail = `
local count_key = KEYS[1]
local ban_key   = KEYS[2]
local win_ttl   = tonumber(ARGV[1])
local threshold = tonumber(ARGV[2])
local ban_ttl   = tonumber(ARGV[3])

local count = redis.call('INCR', count_key)
if count == 1 then
    redis.call('EXPIRE', count_key, win_ttl)
end
if count >= threshold then
    redis.call('SET', ban_key, '1', 'EX', ban_ttl)
end
return count
`

// RecordAuthFailure increments the failure counter for ip and auto-bans when the
// threshold is reached. Called externally after the auth chain returns 401 or 403.
// Errors are logged and swallowed — this must never block the response path.
func (d *AbuseDetector) RecordAuthFailure(ctx context.Context, ip string) {
	if d.redis == nil || ip == "" {
		return
	}

	window := time.Now().Unix() / d.windowSec
	countKey := fmt.Sprintf("gw:abuse:auth_fail:%s:%d", ip, window)
	banKey := fmt.Sprintf("gw:block:ip:%s", ip)

	result, err := d.redis.Eval(ctx, luaRecordAuthFail,
		[]string{countKey, banKey},
		d.windowSec, d.threshold, d.banTTLSec,
	)
	if err != nil {
		return
	}

	var count int64
	switch v := result.(type) {
	case int64:
		count = v
	case int:
		count = int64(v)
	}
	if count >= d.threshold {
		slog.Warn("ip auto-banned after auth failures",
			"ip", ip,
			"failures", count,
			"window_sec", d.windowSec,
			"ban_ttl_sec", d.banTTLSec,
		)
	}
}
```

- [ ] **Step 3.4：运行测试确认通过**

```bash
go test ./internal/auth/ -run TestAbuseDetector -v
```

预期：全部 PASS。

- [ ] **Step 3.5：修改 `internal/ingress/server.go` — Server struct 和 authAndDispatch**

**读取文件，找到 `Server` struct（约第 31 行）**，在 `mux` 字段后加一行：

```go
type Server struct {
	cfg                *infra.Config
	dispatcher         Dispatcher
	authChain          *auth.Chain
	catalog            *model.ModelCatalog
	defaultTimeoutMs   int
	streamTimeoutMs    int
	maxClientTimeoutMs int
	mux                *http.ServeMux
	abuseDetector      *auth.AbuseDetector // optional; called after auth failures
}
```

**找到 `ServerOptions` struct**，加一个字段：

```go
type ServerOptions struct {
	Catalog            *model.ModelCatalog
	DefaultTimeoutMs   int
	StreamTimeoutMs    int
	MaxClientTimeoutMs int
	AbuseDetector      *auth.AbuseDetector
}
```

**找到 `NewServer` 函数**，在 opts 处理块里加：

```go
if len(opts) > 0 {
	// ... existing opts handling ...
	if opts[0].AbuseDetector != nil {
		s.abuseDetector = opts[0].AbuseDetector
	}
}
```

**找到 `authAndDispatch` 中 auth chain 错误处理块**（约第 258 行），在 `model.WriteError(w, ...)` 之前插入：

```go
if s.authChain != nil {
	authStart := time.Now()
	if err := s.authChain.Check(r, rc); err != nil {
		rc.Trace.AuthUs = time.Since(authStart).Microseconds()
		// Record auth failure for brute-force detection (fire-and-forget).
		if s.abuseDetector != nil {
			if apiErr, ok := err.(*model.APIError); ok {
				if apiErr.HTTPStatus == 401 || apiErr.HTTPStatus == 403 {
					s.abuseDetector.RecordAuthFailure(r.Context(), rc.ClientIP)
				}
			}
		}
		if apiErr, ok := err.(*model.APIError); ok {
			model.WriteError(w, apiErr)
		} else {
			model.WriteError(w, model.ErrInternal)
		}
		return
	}
	rc.Trace.AuthUs = time.Since(authStart).Microseconds()
}
```

- [ ] **Step 3.6：运行全量 auth + ingress 测试**

```bash
go build ./...
go test ./internal/auth/ ./internal/ingress/ -v -count=1 2>&1 | tail -20
```

预期：全部 PASS，编译无错误。

- [ ] **Step 3.7：Commit**

```bash
git add internal/auth/abuse_detector.go internal/auth/abuse_detector_test.go internal/ingress/server.go
git commit -m "feat(auth): add AbuseDetector — auth-failure counting + auto-ban + dynamic block check"
```

---

## Task 4：租户级 RPM + TPM 限速（TenantLimiter）

按 TenantID 聚合限速：同一租户下所有 Key 共享同一个 RPM/TPM 窗口计数器。限额从 KeyMeta.TenantRPMLimit / TenantTPMLimit 读取（由控制面预计算写入）。

**Files:**
- Create: `internal/auth/tenant_limiter.go`
- Create: `internal/auth/tenant_limiter_test.go`

- [ ] **Step 4.1：写失败测试**

创建 `internal/auth/tenant_limiter_test.go`：

```go
package auth

import (
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestTenantRPMChecker_Allowed(t *testing.T) {
	c := NewTenantRPMChecker(&mockRateLimiter{allowed: true})
	rc := model.NewRequestContext(60000)
	rc.TenantID = "tenant-1"
	rc.Meta = &model.KeyMeta{TenantRPMLimit: 1000}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil, got %v", err)
	}
}

func TestTenantRPMChecker_Exceeded(t *testing.T) {
	c := NewTenantRPMChecker(&mockRateLimiter{allowed: false})
	rc := model.NewRequestContext(60000)
	rc.TenantID = "tenant-1"
	rc.Meta = &model.KeyMeta{TenantRPMLimit: 1000}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != model.ErrRateLimited {
		t.Errorf("expected ErrRateLimited, got %v", err)
	}
}

func TestTenantRPMChecker_ZeroLimit_Skip(t *testing.T) {
	c := NewTenantRPMChecker(&mockRateLimiter{allowed: false})
	rc := model.NewRequestContext(60000)
	rc.TenantID = "tenant-1"
	rc.Meta = &model.KeyMeta{TenantRPMLimit: 0}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil for zero limit, got %v", err)
	}
}

func TestTenantRPMChecker_RedisError_FailOpen(t *testing.T) {
	c := NewTenantRPMChecker(&mockRateLimiter{err: errRedisDown})
	rc := model.NewRequestContext(60000)
	rc.TenantID = "tenant-1"
	rc.Meta = &model.KeyMeta{TenantRPMLimit: 100}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected fail-open, got %v", err)
	}
}

func TestTenantRPMChecker_NilMeta_Skip(t *testing.T) {
	c := NewTenantRPMChecker(&mockRateLimiter{allowed: false})
	rc := model.NewRequestContext(60000)
	rc.TenantID = "tenant-1"
	rc.Meta = nil

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil for nil meta, got %v", err)
	}
}

func TestTenantRPMChecker_Name(t *testing.T) {
	c := NewTenantRPMChecker(nil)
	if c.Name() != "tenant_rpm_checker" {
		t.Errorf("expected tenant_rpm_checker, got %s", c.Name())
	}
}

func TestTenantTPMChecker_Allowed(t *testing.T) {
	c := NewTenantTPMChecker(&mockRateLimiter{allowed: true})
	rc := model.NewRequestContext(60000)
	rc.TenantID = "tenant-1"
	rc.Meta = &model.KeyMeta{TenantTPMLimit: 50000}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil, got %v", err)
	}
}

func TestTenantTPMChecker_Exceeded(t *testing.T) {
	c := NewTenantTPMChecker(&mockRateLimiter{allowed: false})
	rc := model.NewRequestContext(60000)
	rc.TenantID = "tenant-1"
	rc.Meta = &model.KeyMeta{TenantTPMLimit: 50000}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err == nil {
		t.Error("expected error when TPM exceeded")
	}
}

func TestTenantTPMChecker_Name(t *testing.T) {
	c := NewTenantTPMChecker(nil)
	if c.Name() != "tenant_tpm_checker" {
		t.Errorf("expected tenant_tpm_checker, got %s", c.Name())
	}
}
```

- [ ] **Step 4.2：运行确认失败**

```bash
go test ./internal/auth/ -run TestTenantRPMChecker -v
```

预期：编译错误（NewTenantRPMChecker 未定义）。

- [ ] **Step 4.3：实现 `internal/auth/tenant_limiter.go`**

```go
package auth

import (
	"net/http"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

// TenantRPMChecker enforces tenant-level aggregate RPM limits.
// All keys belonging to the same tenant share one Redis counter.
// Limit comes from KeyMeta.TenantRPMLimit (pre-computed by control plane).
type TenantRPMChecker struct {
	limiter  engine.RateLimiter
	windowMs int64
}

// NewTenantRPMChecker creates a tenant RPM checker.
func NewTenantRPMChecker(limiter engine.RateLimiter) *TenantRPMChecker {
	return &TenantRPMChecker{limiter: limiter, windowMs: 60000}
}

func (c *TenantRPMChecker) Name() string { return "tenant_rpm_checker" }

func (c *TenantRPMChecker) Check(r *http.Request, rc *model.RequestContext) error {
	if rc.Meta == nil || rc.Meta.TenantRPMLimit <= 0 {
		return nil
	}

	windowKey := engine.WindowKey("gw:rpm:tenant", rc.TenantID, c.windowMs)
	result, err := c.limiter.Allow(r.Context(), windowKey, rc.Meta.TenantRPMLimit)
	if err != nil {
		return nil // fail-open
	}
	if !result.Allowed {
		return model.ErrRateLimited
	}
	return nil
}

// TenantTPMChecker enforces tenant-level aggregate TPM limits.
// Uses estimated token count (same approach as per-key TPMChecker).
type TenantTPMChecker struct {
	limiter  engine.RateLimiter
	windowMs int64
}

// NewTenantTPMChecker creates a tenant TPM checker.
func NewTenantTPMChecker(limiter engine.RateLimiter) *TenantTPMChecker {
	return &TenantTPMChecker{limiter: limiter, windowMs: 60000}
}

func (c *TenantTPMChecker) Name() string { return "tenant_tpm_checker" }

func (c *TenantTPMChecker) Check(r *http.Request, rc *model.RequestContext) error {
	if rc.Meta == nil || rc.Meta.TenantTPMLimit <= 0 {
		return nil
	}

	estimated := rc.EstimatedTotal
	if estimated <= 0 {
		estimated = 1
	}

	windowKey := engine.WindowKey("gw:tpm:tenant", rc.TenantID, c.windowMs)
	result, err := c.limiter.AllowN(r.Context(), windowKey, rc.Meta.TenantTPMLimit, estimated)
	if err != nil {
		return nil // fail-open
	}
	if !result.Allowed {
		return model.ErrRateLimited
	}
	return nil
}
```

**注意**：`TenantTPMChecker` 使用 `rc.EstimatedTotal`，该字段由 `TPMChecker` 在 Check 时写入。确保 `TenantTPMChecker` 注册在 `TPMChecker` 之后（main.go 中保证）。

- [ ] **Step 4.4：运行测试确认通过**

```bash
go test ./internal/auth/ -run "TestTenantRPMChecker|TestTenantTPMChecker" -v
```

预期：全部 PASS。

- [ ] **Step 4.5：Commit**

```bash
git add internal/auth/tenant_limiter.go internal/auth/tenant_limiter_test.go
git commit -m "feat(auth): add TenantRPMChecker and TenantTPMChecker — tenant-level aggregate rate limiting"
```

---

## Task 5：SSE 独立并发池（StreamConcurrencyChecker）

只对 `rc.Stream == true` 的请求执行，使用独立 Redis key（`gw:cc:sse:key:{kid}`），防止长连接耗尽通用并发配额。限额来自 `KeyMeta.SSEConcurrency`。

**Files:**
- Create: `internal/auth/stream_concurrency_checker.go`
- Create: `internal/auth/stream_concurrency_checker_test.go`

- [ ] **Step 5.1：写失败测试**

创建 `internal/auth/stream_concurrency_checker_test.go`：

```go
package auth

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

// mockCCLimiter implements engine.ConcurrencyLimiter for testing.
type mockCCLimiter struct {
	acquireErr error
}

func (m *mockCCLimiter) Acquire(_ context.Context, _ string, _ int) (bool, error) {
	if m.acquireErr != nil {
		return false, m.acquireErr
	}
	if m.acquireErr == engine.ErrConcurrencyExceeded {
		return false, engine.ErrConcurrencyExceeded
	}
	return true, nil
}
func (m *mockCCLimiter) Release(_ context.Context, _ string) error { return nil }

func TestStreamConcurrencyChecker_NonStream_Skip(t *testing.T) {
	c := NewStreamConcurrencyChecker(&mockCCLimiter{})
	rc := model.NewRequestContext(60000)
	rc.Stream = false
	rc.Meta = &model.KeyMeta{SSEConcurrency: 5}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil for non-stream request, got %v", err)
	}
}

func TestStreamConcurrencyChecker_Stream_Allowed(t *testing.T) {
	c := NewStreamConcurrencyChecker(&mockCCLimiter{})
	rc := model.NewRequestContext(60000)
	rc.Stream = true
	rc.KeyID = "k1"
	rc.Meta = &model.KeyMeta{SSEConcurrency: 5}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil when slot available, got %v", err)
	}
	if !rc.SSECCAcquired {
		t.Error("expected SSECCAcquired=true after successful acquire")
	}
}

func TestStreamConcurrencyChecker_Stream_Exceeded(t *testing.T) {
	c := NewStreamConcurrencyChecker(&mockCCLimiter{acquireErr: engine.ErrConcurrencyExceeded})
	rc := model.NewRequestContext(60000)
	rc.Stream = true
	rc.KeyID = "k1"
	rc.Meta = &model.KeyMeta{SSEConcurrency: 5}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err == nil {
		t.Error("expected error when SSE concurrency exceeded")
	}
	if rc.SSECCAcquired {
		t.Error("expected SSECCAcquired=false when slot not acquired")
	}
}

func TestStreamConcurrencyChecker_ZeroLimit_Skip(t *testing.T) {
	c := NewStreamConcurrencyChecker(&mockCCLimiter{acquireErr: engine.ErrConcurrencyExceeded})
	rc := model.NewRequestContext(60000)
	rc.Stream = true
	rc.KeyID = "k1"
	rc.Meta = &model.KeyMeta{SSEConcurrency: 0}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil for zero SSE limit, got %v", err)
	}
}

func TestStreamConcurrencyChecker_NilMeta_Skip(t *testing.T) {
	c := NewStreamConcurrencyChecker(&mockCCLimiter{})
	rc := model.NewRequestContext(60000)
	rc.Stream = true
	rc.Meta = nil

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil for nil meta, got %v", err)
	}
}

func TestStreamConcurrencyChecker_RedisError_FailOpen(t *testing.T) {
	c := NewStreamConcurrencyChecker(&mockCCLimiter{acquireErr: errRedisDown})
	rc := model.NewRequestContext(60000)
	rc.Stream = true
	rc.KeyID = "k1"
	rc.Meta = &model.KeyMeta{SSEConcurrency: 5}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected fail-open on Redis error, got %v", err)
	}
}

func TestStreamConcurrencyChecker_Name(t *testing.T) {
	c := NewStreamConcurrencyChecker(nil)
	if c.Name() != "stream_concurrency_checker" {
		t.Errorf("expected stream_concurrency_checker, got %s", c.Name())
	}
}
```

**注意**：`rc.SSECCAcquired` 是一个新字段，需要在 `model.RequestContext` 中添加（下一步处理）。

- [ ] **Step 5.2：在 RequestContext 增加 SSECCAcquired 字段**

读取 `internal/model/request_context.go`，找到 `UserCCAcquired` 和 `PlatformCCAcquired` 字段，在其后加一行：

```go
UserCCAcquired     bool // true if gw:cc:key slot was acquired
PlatformCCAcquired bool // true if gw:platform:cc slot was acquired
SSECCAcquired      bool // true if gw:cc:sse:key slot was acquired
```

- [ ] **Step 5.3：运行确认失败**

```bash
go test ./internal/auth/ -run TestStreamConcurrencyChecker -v
```

预期：编译错误（NewStreamConcurrencyChecker 未定义）。

- [ ] **Step 5.4：实现 `internal/auth/stream_concurrency_checker.go`**

```go
package auth

import (
	"fmt"
	"net/http"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

// StreamConcurrencyChecker enforces a dedicated concurrency pool for SSE streaming requests.
// Only activates when rc.Stream == true. Uses a separate Redis key from the regular
// concurrency checker so SSE long-connections cannot exhaust the general request quota.
type StreamConcurrencyChecker struct {
	limiter engine.ConcurrencyLimiter
}

// NewStreamConcurrencyChecker creates an SSE concurrency checker.
func NewStreamConcurrencyChecker(limiter engine.ConcurrencyLimiter) *StreamConcurrencyChecker {
	return &StreamConcurrencyChecker{limiter: limiter}
}

func (c *StreamConcurrencyChecker) Name() string { return "stream_concurrency_checker" }

func (c *StreamConcurrencyChecker) Check(r *http.Request, rc *model.RequestContext) error {
	if !rc.Stream {
		return nil // only applies to SSE requests
	}
	if rc.Meta == nil || rc.Meta.SSEConcurrency <= 0 {
		return nil
	}

	key := fmt.Sprintf("gw:cc:sse:key:%s", rc.KeyID)
	_, err := c.limiter.Acquire(r.Context(), key, rc.Meta.SSEConcurrency)
	if err == engine.ErrConcurrencyExceeded {
		return model.ErrConcurrencyExceeded
	}
	if err != nil {
		return nil // fail-open — other Redis errors
	}

	rc.SSECCAcquired = true
	return nil
}
```

- [ ] **Step 5.5：在 dispatch/dispatcher.go 的 ReleaseConcurrency 中释放 SSE 槽位**

读取 `internal/dispatch/dispatch.go`（或 `executor.go`），找到 `ReleaseConcurrency` 方法，在现有释放逻辑后追加：

```go
// Release SSE concurrency slot (if acquired by StreamConcurrencyChecker).
if rc.SSECCAcquired {
    sseKey := fmt.Sprintf("gw:cc:sse:key:%s", rc.KeyID)
    concurrencyLimiter.Release(ctx, sseKey)
    rc.SSECCAcquired = false
}
```

**说明**：此处需要读 dispatch 文件确认 ReleaseConcurrency 的实现位置，将上述代码插入合适位置。

- [ ] **Step 5.6：运行测试确认通过**

```bash
go test ./internal/auth/ -run TestStreamConcurrencyChecker -v
go build ./...
```

预期：全部 PASS，编译无错误。

- [ ] **Step 5.7：Commit**

```bash
git add internal/auth/stream_concurrency_checker.go internal/auth/stream_concurrency_checker_test.go internal/model/request_context.go
git commit -m "feat(auth): add StreamConcurrencyChecker — SSE dedicated concurrency pool separate from regular requests"
```

---

## Task 6：注册所有新 Checker 到 main.go + 全量验证

**Files:**
- Modify: `cmd/gateway/main.go`

- [ ] **Step 6.1：读取 main.go，找到 auth chain 组装区域（约第 75–120 行）**

当前 Chain 注册顺序为：
1. PlatformLimiter（如配置）
2. IPBlocklistChecker
3. KeyValidator
4. StatusChecker → ExpiryChecker → IPWhitelistChecker → ModelPermissionChecker
5. RPMChecker → TPMChecker → ConcurrencyChecker → QuotaAdmissionChecker → IdempotencyChecker

- [ ] **Step 6.2：更新 main.go — 注册 4 个新 Checker**

在 `authChain` 相关代码中，按以下最终顺序重排注册（完整替换 authChain 注册块）：

```go
// ---- 4. Auth chain ----
keyMetaStore := auth.NewRedisKeyMetaStore(redisClient, 10000, 300000)
hmacSecret := os.Getenv("GATEWAY_HMAC_SECRET")
if hmacSecret == "" {
	hmacSecret = "default-hmac-secret-change-in-production"
	slog.Warn("using default HMAC secret, set GATEWAY_HMAC_SECRET in production")
}

rateLimiter := engine.NewFixedWindowLimiter(redisClient, 60000)
concurrencyLimiter := engine.NewSimpleConcurrencyLimiter(redisClient)

authChain := auth.NewChain()

// ① 认证前 IP 限速（最靠前，无需身份）
preAuthIPLimit := gwConfig.Platform.PreAuthIPRPM
if preAuthIPLimit <= 0 {
	preAuthIPLimit = 60 // default: 60 req/min per IP
}
preAuthLimiter := engine.NewFixedWindowLimiter(redisClient, 60000)
authChain.Register(auth.NewPreAuthIPLimiter(preAuthLimiter, preAuthIPLimit))

// ② 平台总限速（在 IP 限速之后）
if gwConfig.Platform.PlatformRPM > 0 || gwConfig.Platform.PlatformCC > 0 {
	platformRPMLimiter := engine.NewFixedWindowLimiter(redisClient, 60000)
	authChain.Register(auth.NewPlatformLimiter(platformRPMLimiter, concurrencyLimiter, gwConfig.Platform.PlatformRPM, gwConfig.Platform.PlatformCC))
	slog.Info("platform limiter enabled", "rpm", gwConfig.Platform.PlatformRPM, "cc", gwConfig.Platform.PlatformCC)
}

// ③ 静态 IP 黑名单
ipBlocklist := auth.NewIPBlocklistChecker()
if gwConfig.Security != nil && len(gwConfig.Security.BlockedIPs) > 0 {
	ipBlocklist.UpdateBlocklist(gwConfig.Security.BlockedIPs)
	slog.Info("IP blocklist loaded", "count", len(gwConfig.Security.BlockedIPs))
}
authChain.Register(ipBlocklist)

// ④ 动态 IP 封禁检查（abuse detector — 查 Redis 动态 ban key）
abuseDetector := auth.NewAbuseDetector(redisClient, 20, 300, 3600)
authChain.Register(abuseDetector)

// ⑤ Key 验证及后续身份相关 Checker
authChain.Register(auth.NewKeyValidator(hmacSecret, keyMetaStore))
authChain.Register(auth.NewStatusChecker())
authChain.Register(auth.NewExpiryChecker())
authChain.Register(auth.NewIPWhitelistChecker())
authChain.Register(auth.NewModelPermissionChecker())

// ⑥ Key 级限速
authChain.Register(auth.NewRPMChecker(rateLimiter))

// ⑦ Tenant 级聚合 RPM
tenantRPMLimiter := engine.NewFixedWindowLimiter(redisClient, 60000)
authChain.Register(auth.NewTenantRPMChecker(tenantRPMLimiter))

// ⑧ Key 级 TPM
tpmLimiter := engine.NewFixedWindowLimiter(redisClient, 60000)
authChain.Register(auth.NewTPMChecker(tpmLimiter))

// ⑨ Tenant 级聚合 TPM（EstimatedTotal 由 TPMChecker 写入，需在其之后）
tenantTPMLimiter := engine.NewFixedWindowLimiter(redisClient, 60000)
authChain.Register(auth.NewTenantTPMChecker(tenantTPMLimiter))

// ⑩ Key 级并发
authChain.Register(auth.NewConcurrencyChecker(concurrencyLimiter))

// ⑪ SSE 独立并发池（仅 stream 请求）
authChain.Register(auth.NewStreamConcurrencyChecker(concurrencyLimiter))

// ⑫ 配额 + 幂等
authChain.Register(auth.NewQuotaAdmissionChecker(redisClient))
authChain.Register(auth.NewIdempotencyChecker(redisClient))

slog.Info("auth chain initialized", "checkers", authChain.Len())
```

- [ ] **Step 6.3：在 `NewServer` 调用处传入 abuseDetector**

找到 main.go 中 `ingress.NewServer(...)` 的调用，将 `ServerOptions` 更新为：

```go
srv := ingress.NewServer(cfg, dispatcher, authChain, ingress.ServerOptions{
	Catalog:          catalog,
	DefaultTimeoutMs: defaultTimeout,
	AbuseDetector:    abuseDetector,
})
```

- [ ] **Step 6.4：处理 PlatformConfig.PreAuthIPRPM 字段**

读取 `internal/configsync/types.go`，找到 `PlatformConfig` struct，加一个字段：

```go
PreAuthIPRPM int `json:"preauth_ip_rpm,omitempty"` // per-IP RPM before auth, 0 = use default (60)
```

若 `types.go` 不包含 `PlatformConfig`，则在 main.go 中直接用固定默认值 `60`（不依赖配置），移除 `gwConfig.Platform.PreAuthIPRPM` 的引用，改为：

```go
const defaultPreAuthIPRPM = 60
authChain.Register(auth.NewPreAuthIPLimiter(preAuthLimiter, defaultPreAuthIPRPM))
```

- [ ] **Step 6.5：编译验证**

```bash
go build ./cmd/gateway/
```

预期：无编译错误。

- [ ] **Step 6.6：运行全量测试**

```bash
go test ./... -count=1 2>&1 | grep -E "ok|FAIL"
```

预期：全部 13 个包 PASS。

- [ ] **Step 6.7：Commit**

```bash
git add cmd/gateway/main.go internal/configsync/types.go
git commit -m "feat(main): register P0 security checkers — preauth IP limiter, abuse detector, tenant RPM/TPM, SSE concurrency"
```

---

## Self-Review

### Spec 覆盖检查

| 行动清单 P0 项 | 任务覆盖 |
|--------------|---------|
| 认证前 IP 限速 (`preauth_limiter.go`) | Task 2 |
| 爆破检测+动态封禁 (`abuse_detector.go`) | Task 3 |
| 租户级 RPM/TPM (`tenant_limiter.go`) | Task 4 |
| SSE 独立并发池 (`stream_concurrency_checker.go`) | Task 5 |
| 全部注册到 main.go | Task 6 |

### 类型/方法名一致性

| 定义 | 使用位置 |
|------|---------|
| `auth.NewPreAuthIPLimiter(limiter, limit)` | Task 6 main.go |
| `auth.NewAbuseDetector(redis, threshold, windowSec, banTTLSec)` | Task 6 main.go + server.go |
| `abuseDetector.RecordAuthFailure(ctx, ip)` | Task 3 server.go |
| `auth.NewTenantRPMChecker(limiter)` | Task 6 main.go |
| `auth.NewTenantTPMChecker(limiter)` | Task 6 main.go |
| `auth.NewStreamConcurrencyChecker(limiter)` | Task 6 main.go |
| `rc.SSECCAcquired bool` | Task 5 checker + Task 5 dispatcher release |
| `rc.Meta.TenantRPMLimit` | Task 4 checker |
| `rc.Meta.TenantTPMLimit` | Task 4 checker |
| `rc.Meta.SSEConcurrency` | Task 5 checker |

### Placeholder 扫描

无 TBD/TODO/类似 placeholder，所有 step 均含完整代码。

### 注意事项

- Task 5 Step 5.5（ReleaseConcurrency 释放 SSE 槽位）需要读取 dispatch 文件后确认正确插入位置，是该计划中唯一需要根据实际文件内容判断的步骤。
- Task 6 Step 6.4（PreAuthIPRPM 配置字段）需根据 `configsync/types.go` 实际内容决定是否加字段，或直接用默认值。
