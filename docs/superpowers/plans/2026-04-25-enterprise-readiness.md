# Enterprise Readiness Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 修复审计发现的 4 类企业级部署阻断/高优先级问题，使网关达到单节点上线标准，多节点部署熔断一致。

**Architecture:**
- Task 1 (KMS): 在 `internal/infra/kms.go` 补全 AWS SDK Decrypt 调用，无需新增文件。
- Task 2 (fail-closed): 在 `quota_admission.go` 和 `budget_checker.go` 中，仅对**有限制的 key/provider** 将 Redis 错误从放行改为拒绝。
- Task 3 (熔断共享): HealthState 引入 `StateChangeCallback`，main.go 注入写 Redis + Pub/Sub 的回调；ConfigSubscriber 订阅 `gw:health:update` 通道并调用 `healthState.SetState()`；启动时从 Redis 预加载 Open 状态。
- Task 4 (Prometheus): 扩展 `MetricsRecorder` 接口，增加 per-provider 请求/延迟/tokens 指标和熔断状态 gauge，在 executor + health_prober 打点。

**Tech Stack:** Go 1.25, `github.com/aws/aws-sdk-go-v2/config` + `github.com/aws/aws-sdk-go-v2/service/kms`（需 go get）, go-redis/v9 (已有), prometheus/client_golang (已有)

---

## 文件变更地图

| 文件 | 动作 | 说明 |
|------|------|------|
| `internal/infra/kms.go` | 修改 | 实现 AWSKMSDecryptor.Decrypt |
| `internal/infra/kms_test.go` | 新建 | KMS 单元测试（mock + 真实接口测试） |
| `internal/auth/quota_admission.go` | 修改 | Redis 错误 fail-closed（有 quota 时） |
| `internal/auth/quota_admission_test.go` | 修改 | 补 Redis 错误场景测试 |
| `internal/providerctl/budget_checker.go` | 修改 | Redis 错误 fail-closed（有 budget 时） |
| `internal/providerctl/budget_checker_test.go` | 修改 | 补 Redis 错误场景测试 |
| `internal/runtime/health_prober.go` | 修改 | 新增 StateChangeCallback 字段，状态变化时调用 |
| `internal/runtime/health_prober_test.go` | 新建/修改 | 测试 callback 被正确触发 |
| `internal/runtime/config_subscriber.go` | 修改 | 订阅 `gw:health:update`，启动时 SyncHealthState |
| `internal/observe/metrics.go` | 修改 | 扩展 MetricsRecorder 接口 + PrometheusRecorder 实现 |
| `internal/observe/metrics_test.go` | 修改 | 新接口方法的测试 |
| `internal/dispatch/executor.go` | 修改 | 每次 attempt 后打 provider 请求/延迟指标 |
| `cmd/gateway/main.go` | 修改 | 注入 KMS callback、HealthState callback、metrics 传入 executor |

---

## Task 1: 实现 AWS KMS Decrypt

**Files:**
- Modify: `internal/infra/kms.go`
- Create: `internal/infra/kms_test.go`

- [ ] **Step 1: 添加 AWS SDK 依赖**

```bash
cd D:/github/tokenplatform-gateway
go get github.com/aws/aws-sdk-go-v2/config@latest
go get github.com/aws/aws-sdk-go-v2/service/kms@latest
go mod tidy
```

Expected: go.mod 新增两行 `github.com/aws/aws-sdk-go-v2/...`，go.sum 更新。

- [ ] **Step 2: 写失败测试（PlaintextDecryptor 已有测试，补 AWSKMSDecryptor 接口覆盖）**

创建 `internal/infra/kms_test.go`：

```go
package infra

import (
	"context"
	"testing"
)

func TestPlaintextDecryptor_NoOp(t *testing.T) {
	d := &PlaintextDecryptor{}
	got, err := d.Decrypt(context.Background(), "my-secret")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "my-secret" {
		t.Errorf("expected passthrough, got %q", got)
	}
}

func TestDecryptKeyValue_PlaintextPrefix(t *testing.T) {
	d := &PlaintextDecryptor{}
	got, err := DecryptKeyValue(context.Background(), d, "enc:aGVsbG8=")
	// PlaintextDecryptor returns base64 as-is (no real decrypt)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// value is passed into PlaintextDecryptor which returns it unchanged
	if got != "aGVsbG8=" {
		t.Errorf("got %q, want base64 string", got)
	}
}

func TestDecryptKeyValue_NilDecryptor(t *testing.T) {
	got, err := DecryptKeyValue(context.Background(), nil, "enc:whatever")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "enc:whatever" {
		t.Errorf("expected raw passthrough, got %q", got)
	}
}

func TestDecryptKeyValue_NoPrefix(t *testing.T) {
	d := &PlaintextDecryptor{}
	got, err := DecryptKeyValue(context.Background(), d, "plaintext-key")
	if err != nil || got != "plaintext-key" {
		t.Errorf("no-prefix key should pass through unchanged, got %q, err=%v", got, err)
	}
}

func TestAWSKMSDecryptor_InvalidBase64(t *testing.T) {
	d := NewAWSKMSDecryptor("alias/test", "us-east-1")
	_, err := d.Decrypt(context.Background(), "not-valid-base64!!!")
	if err == nil {
		t.Fatal("expected error for invalid base64")
	}
}
```

- [ ] **Step 3: 运行测试，确认除 `TestAWSKMSDecryptor_InvalidBase64` 外全部通过（kms 未实现时 base64 测试已经应该 pass，因为只测 base64 解码这一步）**

```bash
cd D:/github/tokenplatform-gateway && go test ./internal/infra/... -run TestPlaintext -v
```

Expected: PASS（PlaintextDecryptor 测试通过）

- [ ] **Step 4: 实现 AWSKMSDecryptor.Decrypt**

替换 `internal/infra/kms.go` 中的 TODO 块：

```go
package infra

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	awskms "github.com/aws/aws-sdk-go-v2/service/kms"
)

// KMSDecryptor decrypts ciphertext using a key management service.
type KMSDecryptor interface {
	Decrypt(ctx context.Context, ciphertext string) (string, error)
}

// PlaintextDecryptor is a no-op decryptor for local development.
type PlaintextDecryptor struct{}

func (d *PlaintextDecryptor) Decrypt(_ context.Context, ciphertext string) (string, error) {
	return ciphertext, nil
}

// AWSKMSDecryptor decrypts using AWS KMS.
type AWSKMSDecryptor struct {
	keyID  string
	region string
}

func NewAWSKMSDecryptor(keyID, region string) *AWSKMSDecryptor {
	return &AWSKMSDecryptor{keyID: keyID, region: region}
}

func (d *AWSKMSDecryptor) Decrypt(ctx context.Context, ciphertext string) (string, error) {
	ciphertextBytes, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", fmt.Errorf("kms: invalid base64 ciphertext: %w", err)
	}

	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(d.region))
	if err != nil {
		return "", fmt.Errorf("kms: failed to load AWS config: %w", err)
	}

	client := awskms.NewFromConfig(cfg)
	output, err := client.Decrypt(ctx, &awskms.DecryptInput{
		CiphertextBlob: ciphertextBytes,
		KeyId:          aws.String(d.keyID),
	})
	if err != nil {
		return "", fmt.Errorf("kms: decrypt failed (key=%s): %w", d.keyID, err)
	}

	return string(output.Plaintext), nil
}

// DecryptKeyValue decrypts a key value from Redis.
// "enc:{base64}" = encrypted; otherwise plaintext (backward compatible).
func DecryptKeyValue(ctx context.Context, decryptor KMSDecryptor, value string) (string, error) {
	if decryptor == nil {
		return value, nil
	}
	if strings.HasPrefix(value, "enc:") {
		return decryptor.Decrypt(ctx, strings.TrimPrefix(value, "enc:"))
	}
	return value, nil
}
```

- [ ] **Step 5: 运行所有 infra 测试**

```bash
cd D:/github/tokenplatform-gateway && go test ./internal/infra/... -v
```

Expected: 所有测试通过（AWS KMS 调用测试不在单元测试范围，集成测试通过环境变量触发）。

- [ ] **Step 6: build 验证**

```bash
cd D:/github/tokenplatform-gateway && go build ./...
```

Expected: 无编译错误。

- [ ] **Step 7: Commit**

```bash
git add internal/infra/kms.go internal/infra/kms_test.go go.mod go.sum
git commit -m "feat(kms): implement AWS KMS Decrypt via aws-sdk-go-v2"
```

---

## Task 2: 配额 + 预算 fail-closed

**Files:**
- Modify: `internal/auth/quota_admission.go`
- Modify: `internal/auth/quota_admission_test.go`
- Modify: `internal/providerctl/budget_checker.go`
- Modify: `internal/providerctl/budget_checker_test.go`

原则：**有限制 → fail-closed**（Redis 不通时拒绝）；**无限制 → fail-open**（skip 就好）。

- [ ] **Step 1: 写失败测试 — quota fail-closed**

在 `internal/auth/quota_admission_test.go` 末尾追加：

```go
// TestQuotaAdmission_RedisError_FailClosed verifies that when Redis is unavailable
// and the key has a quota limit, the request is rejected (not admitted).
func TestQuotaAdmission_RedisError_FailClosed(t *testing.T) {
	redis := &mockQuotaRedis{err: fmt.Errorf("connection refused")}
	checker := NewQuotaAdmissionCheckerWithEmitter(redis, nil)

	rc := model.NewRequestContext(60000)
	rc.KeyID = "k1"
	rc.Meta = &model.KeyMeta{KeyID: "k1", QuotaTotal: 100000}

	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	err := checker.Check(r, rc)
	if err == nil {
		t.Fatal("expected error when Redis unavailable and quota is set, got nil (fail-open)")
	}
}

// TestQuotaAdmission_RedisError_NoQuota_FailOpen verifies that when there is no
// quota limit on the key, Redis errors still pass through (fail-open is safe).
func TestQuotaAdmission_RedisError_NoQuota_FailOpen(t *testing.T) {
	redis := &mockQuotaRedis{err: fmt.Errorf("connection refused")}
	checker := NewQuotaAdmissionCheckerWithEmitter(redis, nil)

	rc := model.NewRequestContext(60000)
	rc.KeyID = "k1"
	rc.Meta = &model.KeyMeta{KeyID: "k1", QuotaTotal: 0} // no quota limit

	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	err := checker.Check(r, rc)
	if err != nil {
		t.Fatalf("expected nil when no quota limit, got: %v", err)
	}
}
```

需要在测试文件顶部确认已有 `mockQuotaRedis` 或补充。查看现有测试文件，确认已有 `mockQuotaRedis{err: ...}` 结构。若无则在同文件添加：

```go
type mockQuotaRedis struct {
    result any
    err    error
}

func (m *mockQuotaRedis) Eval(_ context.Context, _ string, _ []string, _ ...any) (any, error) {
    return m.result, m.err
}
```

- [ ] **Step 2: 运行测试，确认失败**

```bash
cd D:/github/tokenplatform-gateway && go test ./internal/auth/... -run TestQuotaAdmission_RedisError -v
```

Expected: `FAIL — expected error when Redis unavailable and quota is set, got nil`

- [ ] **Step 3: 修改 quota_admission.go**

将 `Check` 方法中的 Redis 错误处理从：
```go
if err != nil {
    slog.Warn("quota admission Lua error, fail-open", ...)
    return nil
}

values, ok := result.([]any)
if !ok || len(values) < 3 {
    slog.Warn("quota admission unexpected result", ...)
    return nil
}
```

改为：
```go
if err != nil {
    // fail-closed: Redis unavailable for a key with a hard quota limit is unsafe to admit.
    slog.Warn("quota admission Lua error, fail-closed", "request_id", rc.RequestID, "error", err)
    return model.ErrQuotaExceeded
}

values, ok := result.([]any)
if !ok || len(values) < 3 {
    slog.Warn("quota admission unexpected result, fail-closed", "request_id", rc.RequestID)
    return model.ErrQuotaExceeded
}
```

- [ ] **Step 4: 运行测试，确认通过**

```bash
cd D:/github/tokenplatform-gateway && go test ./internal/auth/... -run TestQuotaAdmission -v
```

Expected: 全部 PASS。

- [ ] **Step 5: 写失败测试 — budget fail-closed**

在 `internal/providerctl/budget_checker_test.go` 末尾追加：

```go
// TestBudgetGate_RedisError_WithLimit_FailClosed verifies that Redis errors
// are treated as over-budget when a limit is configured.
func TestBudgetGate_RedisError_WithLimit_FailClosed(t *testing.T) {
    redis := &mockRedisGetter{err: fmt.Errorf("connection refused")}
    gate := NewBudgetGate(redis, 0.8, map[string]int64{"openai": 1000000})

    err := gate.Check(context.Background(), model.AttemptPlan{ProviderID: "openai"}, nil)
    if err == nil {
        t.Fatal("expected ErrOverBudget when Redis unavailable and budget is set, got nil")
    }
    if !errors.Is(err, ErrOverBudget) {
        t.Errorf("expected ErrOverBudget, got: %v", err)
    }
}

// TestBudgetGate_RedisError_NoLimit_FailOpen verifies that Redis errors
// do not block when no budget limit is configured for the provider.
func TestBudgetGate_RedisError_NoLimit_FailOpen(t *testing.T) {
    redis := &mockRedisGetter{err: fmt.Errorf("connection refused")}
    gate := NewBudgetGate(redis, 0.8, map[string]int64{}) // no limits

    err := gate.Check(context.Background(), model.AttemptPlan{ProviderID: "openai"}, nil)
    if err != nil {
        t.Errorf("expected nil when no budget limit, got: %v", err)
    }
}
```

- [ ] **Step 6: 运行测试，确认失败**

```bash
cd D:/github/tokenplatform-gateway && go test ./internal/providerctl/... -run TestBudgetGate_RedisError -v
```

Expected: `FAIL — expected ErrOverBudget when Redis unavailable and budget is set, got nil`

- [ ] **Step 7: 修改 budget_checker.go**

将 `Check` 方法中的 Redis 错误处理从：
```go
usedStr, err := g.redis.Get(ctx, key)
if err != nil {
    return nil // fail-open
}
```

改为：
```go
usedStr, err := g.redis.Get(ctx, key)
if err != nil {
    // fail-closed: Redis unavailable for a provider with a budget limit.
    slog.Warn("budget gate Redis error, fail-closed", "provider", plan.ProviderID, "error", err)
    return fmt.Errorf("%w: redis unavailable", ErrOverBudget)
}
```

- [ ] **Step 8: 运行所有 providerctl 测试**

```bash
cd D:/github/tokenplatform-gateway && go test ./internal/providerctl/... -v
```

Expected: 全部 PASS。

- [ ] **Step 9: Commit**

```bash
git add internal/auth/quota_admission.go internal/auth/quota_admission_test.go \
        internal/providerctl/budget_checker.go internal/providerctl/budget_checker_test.go
git commit -m "fix(governance): quota and budget fail-closed on Redis error when limits are configured"
```

---

## Task 3: 熔断状态 Redis 共享（多节点一致）

**Files:**
- Modify: `internal/runtime/health_prober.go` — 增加 StateChangeCallback
- Create: `internal/runtime/health_prober_test.go` 中增加 callback 触发测试
- Modify: `internal/runtime/config_subscriber.go` — 订阅 `gw:health:update`，启动时同步
- Modify: `cmd/gateway/main.go` — 注入回调

设计：
- HealthState 的 `record()` 在状态变化时调用可选的 `onStateChange(providerID, newState)` 回调。
- main.go 注入的回调做两件事：① `SET gw:health:open:{id} 1 EX 300`（Open 时）或 `DEL gw:health:open:{id}`（Closed 时）；② `PUBLISH gw:health:update "{id}:{state}"`。
- ConfigSubscriber 新增 `subscribeHealth(ctx)` goroutine，收到消息后调用 `healthState.SetState(id, state)`。
- 启动时 ConfigSubscriber 调用 `SyncHealthFromRedis(ctx)`，扫描 `gw:health:open:*` 并预置 StateOpen。

- [ ] **Step 1: 在 HealthState 增加 StateChangeCallback 并写测试**

先在 `health_prober_test.go` 中（或新建 `internal/runtime/health_state_callback_test.go`）加测试：

```go
package runtime

import (
    "testing"
)

func TestHealthState_CallbackFiredOnStateChange(t *testing.T) {
    var gotProvider string
    var gotState CircuitState

    hs := NewHealthState(nil, 3, 2, 1)
    hs.SetStateChangeCallback(func(providerID string, state CircuitState) {
        gotProvider = providerID
        gotState = state
    })

    // Record 2 failures to trip Open (failThreshold=2 with window=3)
    hs.RecordFailure("openai")
    hs.RecordFailure("openai")

    if gotProvider != "openai" {
        t.Fatalf("expected callback for openai, got %q", gotProvider)
    }
    if gotState != StateOpen {
        t.Fatalf("expected StateOpen callback, got %v", gotState)
    }
}

func TestHealthState_CallbackNotFiredWhenStateUnchanged(t *testing.T) {
    callCount := 0
    hs := NewHealthState(nil, 3, 2, 1)
    hs.SetStateChangeCallback(func(_ string, _ CircuitState) {
        callCount++
    })

    // One failure — not enough to trip (threshold=2)
    hs.RecordFailure("openai")

    if callCount != 0 {
        t.Fatalf("expected 0 callbacks for sub-threshold failure, got %d", callCount)
    }
}
```

- [ ] **Step 2: 运行测试，确认失败**

```bash
cd D:/github/tokenplatform-gateway && go test ./internal/runtime/... -run TestHealthState_Callback -v
```

Expected: FAIL — `SetStateChangeCallback undefined`

- [ ] **Step 3: 在 HealthState 中添加 callback 字段和方法**

在 `internal/runtime/health_prober.go` 的 `HealthState` struct 中添加字段：

```go
type HealthState struct {
    mu        sync.RWMutex
    providers map[string]*providerHealth
    emitter   observe.EventEmitter
    window        int
    failThreshold int
    minRequests   int
    recoveryCount int
    openDuration  time.Duration

    onStateChange func(providerID string, state CircuitState) // optional; called on transition
}
```

添加 setter 方法（在 `NewHealthState` 之后）：

```go
// SetStateChangeCallback registers a function called on every circuit state transition.
// The callback runs while the HealthState mutex is held — keep it non-blocking.
func (h *HealthState) SetStateChangeCallback(cb func(providerID string, state CircuitState)) {
    h.mu.Lock()
    defer h.mu.Unlock()
    h.onStateChange = cb
}
```

在 `record()` 函数中，找到 `if oldState != ph.state && h.emitter != nil { ... }` 之后追加：

```go
if oldState != ph.state && h.onStateChange != nil {
    h.onStateChange(providerID, ph.state)
}
```

- [ ] **Step 4: 运行测试，确认通过**

```bash
cd D:/github/tokenplatform-gateway && go test ./internal/runtime/... -run TestHealthState_Callback -v
```

Expected: PASS

- [ ] **Step 5: 在 ConfigSubscriber 中添加 health 订阅和启动同步**

在 `internal/runtime/config_subscriber.go` 中：

1. 在 `ConfigSubscriber` struct 添加 `healthState` 字段：

```go
type ConfigSubscriber struct {
    redis        infra.RedisClient
    loader       *configsync.ConfigLoader
    gwConfig     *configsync.GatewayConfig
    catalog      *model.ModelCatalog
    keyPool      *model.KeyPool
    keyMetaStore *auth.RedisKeyMetaStore
    ipBlocklist  IPBlocklistUpdater
    healthState  *HealthState // optional; nil disables health sync
    postLoadHook func(*configsync.GatewayConfig) error
    wg           sync.WaitGroup
}
```

2. 在 `NewConfigSubscriber` 中保持签名不变；添加新方法：

```go
// SetHealthState enables cross-node circuit breaker synchronisation.
func (s *ConfigSubscriber) SetHealthState(hs *HealthState) {
    s.healthState = hs
}
```

3. 在 `Start()` 中，当 healthState 非 nil 时启动 health 订阅 goroutine：

```go
func (s *ConfigSubscriber) Start(ctx context.Context) {
    s.wg.Add(3)
    go func() { defer s.wg.Done(); s.subscribeConfig(ctx) }()
    go func() { defer s.wg.Done(); s.subscribeSecurity(ctx) }()
    go func() { defer s.wg.Done(); s.periodicRefresh(ctx) }()
    if s.healthState != nil {
        s.wg.Add(1)
        go func() { defer s.wg.Done(); s.subscribeHealth(ctx) }()
    }
}
```

4. 添加 `subscribeHealth` 方法（复用已有的 subscribe 模板）：

```go
const channelHealthUpdate = "gw:health:update"

func (s *ConfigSubscriber) subscribeHealth(ctx context.Context) {
    const maxBackoff = 60 * time.Second
    backoff := time.Second
    for {
        if ctx.Err() != nil {
            return
        }
        ch, err := s.redis.Subscribe(ctx, channelHealthUpdate)
        if err != nil {
            select {
            case <-ctx.Done():
                return
            case <-time.After(backoff):
            }
            if backoff < maxBackoff {
                backoff *= 2
            }
            continue
        }
        backoff = time.Second
        disconnected := false
        for !disconnected {
            select {
            case <-ctx.Done():
                return
            case payload, ok := <-ch:
                if !ok {
                    disconnected = true
                } else {
                    s.handleHealthUpdate(payload)
                }
            }
        }
    }
}

// handleHealthUpdate parses "{providerID}:{state}" and updates local HealthState.
func (s *ConfigSubscriber) handleHealthUpdate(payload string) {
    idx := strings.LastIndex(payload, ":")
    if idx < 0 {
        return
    }
    providerID := payload[:idx]
    stateStr := payload[idx+1:]
    var state CircuitState
    switch stateStr {
    case "open":
        state = StateOpen
    case "half-open":
        state = StateHalfOpen
    case "closed":
        state = StateClosed
    default:
        return
    }
    s.healthState.SetState(providerID, state)
}
```

5. 添加 `SyncHealthFromRedis` 方法，在 `Start()` 之前由 main.go 调用：

```go
// SyncHealthFromRedis reads all gw:health:open:* keys and marks those providers Open.
// Call once before Start() so new nodes pick up existing circuit-breaker state.
func (s *ConfigSubscriber) SyncHealthFromRedis(ctx context.Context) {
    if s.healthState == nil || s.redis == nil {
        return
    }
    keys, err := s.redis.Keys(ctx, "gw:health:open:*")
    if err != nil {
        slog.Warn("health sync: failed to scan Redis keys", "error", err)
        return
    }
    for _, key := range keys {
        // key format: "gw:health:open:{providerID}"
        providerID := strings.TrimPrefix(key, "gw:health:open:")
        if providerID != "" {
            s.healthState.SetState(providerID, StateOpen)
            slog.Info("health sync: restored Open state from Redis", "provider", providerID)
        }
    }
}
```

6. 在 config_subscriber.go 顶部 import 中补充 `"strings"` （若未有）。

- [ ] **Step 6: 在 HealthState 中添加 SetState 方法**

在 `internal/runtime/health_prober.go` 中添加：

```go
// SetState forcibly sets a provider's circuit state (used for cross-node sync from Redis).
// Does not trigger the onStateChange callback to avoid re-publishing to Redis.
func (h *HealthState) SetState(providerID string, state CircuitState) {
    h.mu.Lock()
    defer h.mu.Unlock()
    ph := h.getOrCreate(providerID)
    ph.state = state
    if state == StateOpen {
        ph.openedAt = time.Now()
    }
}
```

- [ ] **Step 7: 在 main.go 中注入 callback 并调用 SyncHealthFromRedis**

在 `cmd/gateway/main.go` 中，找到创建 `healthState` 的位置（当前大约 `healthState := runtime.NewHealthState(...)`），在其后添加：

```go
// Wire circuit breaker state to Redis for cross-node consistency.
healthState.SetStateChangeCallback(func(providerID string, state CircuitState) {
    bgCtx := context.Background()
    redisKey := "gw:health:open:" + providerID
    switch state {
    case runtime.StateOpen:
        _ = redisClient.Set(bgCtx, redisKey, "1", 5*60*1000) // 5 min TTL
    case runtime.StateClosed, runtime.StateHalfOpen:
        _ = redisClient.Del(bgCtx, redisKey)
    }
    _ = redisClient.Publish(bgCtx, "gw:health:update", providerID+":"+state.String())
})
```

在创建 subscriber 后、调用 `subscriber.Start()` 前，添加：

```go
subscriber.SetHealthState(healthState)
subscriber.SyncHealthFromRedis(ctx)
```

注意：`redisClient.Set` 的第 4 参数是 TTL（毫秒）。检查 `infra.RedisClient` 接口的 `Set` 签名——当前签名为 `Set(ctx, key, value, ttlSeconds int)`，调整为 `5*60`（300 秒）。

- [ ] **Step 8: 检查 infra.RedisClient 是否有 Keys 和 Del 方法，必要时补充**

```bash
grep -n "func.*Keys\|func.*Del\b" D:/github/tokenplatform-gateway/internal/infra/redis*.go
```

若无，在 `infra.RedisClient` 接口和 `GoRedisClient` 实现中分别添加：

```go
// 接口中
Keys(ctx context.Context, pattern string) ([]string, error)
Del(ctx context.Context, keys ...string) error
Publish(ctx context.Context, channel, message string) error

// GoRedisClient 实现中
func (c *GoRedisClient) Keys(ctx context.Context, pattern string) ([]string, error) {
    return c.client.Keys(ctx, pattern).Result()
}
func (c *GoRedisClient) Del(ctx context.Context, keys ...string) error {
    return c.client.Del(ctx, keys...).Err()
}
func (c *GoRedisClient) Publish(ctx context.Context, channel, message string) error {
    return c.client.Publish(ctx, channel, message).Err()
}
```

- [ ] **Step 9: 运行所有测试**

```bash
cd D:/github/tokenplatform-gateway && go test ./internal/runtime/... ./cmd/... -v 2>&1 | tail -30
```

Expected: 全部 PASS（mock 中需补齐新方法的空实现）。

- [ ] **Step 10: Commit**

```bash
git add internal/runtime/health_prober.go internal/runtime/config_subscriber.go \
        internal/infra/redis*.go cmd/gateway/main.go
git commit -m "feat(ha): circuit breaker state shared via Redis pub/sub for multi-node consistency"
```

---

## Task 4: Prometheus 指标扩展

**Files:**
- Modify: `internal/observe/metrics.go` — 扩展接口 + 实现
- Modify: `internal/observe/metrics_test.go`
- Modify: `internal/dispatch/executor.go` — per-attempt 打点
- Modify: `internal/runtime/health_prober.go` — 熔断状态 gauge

目标新增指标：
- `gw_provider_requests_total{provider, status}` — 每次 attempt 后计数
- `gw_provider_latency_seconds{provider}` — 每次 attempt 延迟
- `gw_provider_tokens_total{provider, type}` — input/output tokens（postProcess 异步）
- `gw_circuit_breaker_state{provider}` — 0=closed, 1=half-open, 2=open

- [ ] **Step 1: 写测试（新接口方法被 PrometheusRecorder 正确实现）**

在 `internal/observe/metrics_test.go` 末尾追加：

```go
func TestPrometheusRecorder_ProviderMetrics_NoError(t *testing.T) {
    // PrometheusRecorder uses default registry — just verify no panic.
    r := &PrometheusRecorder{}
    // skip if fields are nil (recorder created without NewPrometheusRecorder)
    // this test only validates NoopRecorder won't panic
    nr := NewNoopRecorder()
    nr.RecordProviderRequest("openai", "2xx", 0.05)
    nr.RecordTokenUsage("openai", 100, 200)
    nr.SetCircuitBreakerState("openai", 0)
}
```

- [ ] **Step 2: 运行测试，确认失败**

```bash
cd D:/github/tokenplatform-gateway && go test ./internal/observe/... -run TestPrometheusRecorder_ProviderMetrics -v
```

Expected: FAIL — `RecordProviderRequest undefined`

- [ ] **Step 3: 扩展 MetricsRecorder 接口**

在 `internal/observe/metrics.go` 中，在接口定义里追加：

```go
type MetricsRecorder interface {
    RecordRequest(path, statusClass string, durationSeconds float64)
    IncInflight()
    DecInflight()
    IncSSEActive()
    DecSSEActive()
    // Per-provider metrics
    RecordProviderRequest(provider, statusClass string, latencySeconds float64)
    RecordTokenUsage(provider string, inputTokens, outputTokens int)
    SetCircuitBreakerState(provider string, state int) // 0=closed 1=half-open 2=open
}
```

- [ ] **Step 4: 在 PrometheusRecorder 中添加新字段和注册**

在 `PrometheusRecorder` struct 中追加：

```go
type PrometheusRecorder struct {
    requestsTotal          *prometheus.CounterVec
    requestDurationSeconds *prometheus.HistogramVec
    inflightRequests       prometheus.Gauge
    sseActiveConnections   prometheus.Gauge
    // per-provider
    providerRequestsTotal  *prometheus.CounterVec
    providerLatency        *prometheus.HistogramVec
    providerTokensTotal    *prometheus.CounterVec
    circuitBreakerState    *prometheus.GaugeVec
}
```

在 `NewPrometheusRecorder()` 中追加注册：

```go
providerRequestsTotal: promauto.NewCounterVec(prometheus.CounterOpts{
    Name: "gw_provider_requests_total",
    Help: "Requests dispatched to upstream providers by provider and status class.",
}, []string{"provider", "status_class"}),
providerLatency: promauto.NewHistogramVec(prometheus.HistogramOpts{
    Name:    "gw_provider_latency_seconds",
    Help:    "Round-trip latency to upstream provider.",
    Buckets: []float64{.05, .1, .25, .5, 1, 2, 5, 10, 30, 60},
}, []string{"provider"}),
providerTokensTotal: promauto.NewCounterVec(prometheus.CounterOpts{
    Name: "gw_provider_tokens_total",
    Help: "Tokens consumed by upstream provider (input and output).",
}, []string{"provider", "type"}),
circuitBreakerState: promauto.NewGaugeVec(prometheus.GaugeOpts{
    Name: "gw_circuit_breaker_state",
    Help: "Circuit breaker state per provider: 0=closed 1=half-open 2=open.",
}, []string{"provider"}),
```

实现新方法：

```go
func (r *PrometheusRecorder) RecordProviderRequest(provider, statusClass string, latencySeconds float64) {
    r.providerRequestsTotal.WithLabelValues(provider, statusClass).Inc()
    r.providerLatency.WithLabelValues(provider).Observe(latencySeconds)
}
func (r *PrometheusRecorder) RecordTokenUsage(provider string, inputTokens, outputTokens int) {
    r.providerTokensTotal.WithLabelValues(provider, "input").Add(float64(inputTokens))
    r.providerTokensTotal.WithLabelValues(provider, "output").Add(float64(outputTokens))
}
func (r *PrometheusRecorder) SetCircuitBreakerState(provider string, state int) {
    r.circuitBreakerState.WithLabelValues(provider).Set(float64(state))
}
```

在 `NoopRecorder` 中实现空方法：

```go
func (r *NoopRecorder) RecordProviderRequest(_, _ string, _ float64) {}
func (r *NoopRecorder) RecordTokenUsage(_ string, _, _ int)           {}
func (r *NoopRecorder) SetCircuitBreakerState(_ string, _ int)        {}
```

- [ ] **Step 5: 运行观测层测试**

```bash
cd D:/github/tokenplatform-gateway && go test ./internal/observe/... -v
```

Expected: PASS

- [ ] **Step 6: 在 executor.go 中打 per-attempt 指标**

`internal/dispatch/executor.go` 中，`TryPlans()` 每次 attempt 有 result 后，在 `continue` / `break` 之前调用：

首先确认 executor 有 `metrics observe.MetricsRecorder` 字段（若无则添加并在构造函数注入）。

在 `transport.Do()`/`transport.Stream()` 返回后，添加：

```go
statusClass := "5xx"
if result.StatusCode >= 200 && result.StatusCode < 300 {
    statusClass = "2xx"
} else if result.StatusCode >= 400 && result.StatusCode < 500 {
    statusClass = "4xx"
}
if e.metrics != nil {
    e.metrics.RecordProviderRequest(plan.ProviderID, statusClass, result.Latency.Seconds())
}
```

- [ ] **Step 7: 在 health_prober.go 中打 circuit breaker state gauge**

在 `record()` 函数中，状态变化时（已有 `if oldState != ph.state`）追加指标更新：

```go
if oldState != ph.state {
    // existing: emit event, call callback
    // new: update Prometheus gauge
    if h.metrics != nil {
        h.metrics.SetCircuitBreakerState(providerID, int(ph.state))
    }
}
```

同样需要给 HealthState 添加 `metrics observe.MetricsRecorder` 字段并在构造函数或 setter 中注入。

添加 setter：

```go
func (h *HealthState) SetMetrics(m observe.MetricsRecorder) {
    h.mu.Lock()
    defer h.mu.Unlock()
    h.metrics = m
}
```

在 `cmd/gateway/main.go` 中注入：`healthState.SetMetrics(metricsRecorder)`

- [ ] **Step 8: 在 postProcess 中打 token 指标**

`internal/dispatch/dispatch.go` 的 `postProcess` 异步 goroutine 中，`totalTokens > 0` 时追加：

```go
if d.metrics != nil && totalTokens > 0 && providerID != "" {
    d.metrics.RecordTokenUsage(providerID, rc.InputTokens, rc.OutputTokens)
}
```

（Dispatcher 需要有 `metrics` 字段，与 executor 同步注入）

- [ ] **Step 9: 运行全量测试**

```bash
cd D:/github/tokenplatform-gateway && go test ./... 2>&1 | grep -E "FAIL|ok"
```

Expected: 所有包 `ok`，无 `FAIL`。

- [ ] **Step 10: Commit**

```bash
git add internal/observe/metrics.go internal/observe/metrics_test.go \
        internal/dispatch/executor.go internal/dispatch/dispatch.go \
        internal/runtime/health_prober.go cmd/gateway/main.go
git commit -m "feat(metrics): add per-provider request/latency/token and circuit-breaker-state Prometheus metrics"
```

---

## 自查清单

| 审计问题 | 对应 Task | 覆盖？ |
|---------|---------|-------|
| KMS 空壳 | Task 1 | ✅ |
| 配额 fail-open | Task 2 | ✅ |
| 预算 fail-open | Task 2 | ✅ |
| Auth 头 4 种格式 | 已实现，无需修改 | N/A |
| 熔断本地视角 | Task 3 | ✅ |
| Prometheus 指标不足 | Task 4 | ✅ |
| pprof / 健康端点 | 已存在，无需修改 | N/A |
| 分布式 tracing | 路线图，不在本次范围 | — |
| 多地域 | 路线图，不在本次范围 | — |

每个 Task 独立可测试，可按顺序执行或并行执行（Task 3、4 之间无依赖）。
