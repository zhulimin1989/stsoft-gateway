# Circuit Breaker 重设计规格说明

**日期**：2026-04-29  
**状态**：待实现  
**参考文档**：`docs/gateway-circuit-breaker-design-2026-04-29.md`

---

## 1. 背景与目标

### 1.1 当前问题（五项）

| # | 问题 | 影响 |
|---|------|------|
| 3.1 | 主熔断粒度过粗：以 `providerID` 为 CB key | 单 key/model/account 故障放大成整个 provider 不可用 |
| 3.2 | 失败统计也是 provider 级 | 任何局部错误累计到 provider 窗口 |
| 3.3 | Planner 只返回单一 `ErrNoAvailableProvider` | 无法区分 model未配置/CB开断/key冷却/路由无候选 |
| 3.4 | 状态同步链路不统一：`SetState()` 跳过 callback | `probeOpen()` 的 HalfOpen 转换不写 Redis / PubSub |
| 3.5 | 探活只验证 `base_url` GET 网络可达性 | 不等于模型服务层可用 |

### 1.2 目标

用一次改造解决全部五项问题，同时：
- 不改变对外 API 签名（`Dispatcher.Dispatch`、`HealthState.IsHealthy`）
- 不影响 auth/、response/、providerctl/、upstream/ 等非熔断链路
- 保持 Redis key 向后兼容

### 1.3 行业参照

LiteLLM 以 `Deployment`（= provider + api_base + api_key + model）为最小 cooldown 单元，用 TTL Cache 而非状态机，每次请求查 Redis。

本设计选择：
- **相同点**：主 CB 粒度对齐 `key-route`（等价于 LiteLLM Deployment）
- **优化点**：保留 Closed/Open/HalfOpen 状态机（优于 TTL，避免定期无效重试风暴）；热路径零 Redis（LiteLLM 每请求查 Redis）；加入分层自动聚合晋升（LiteLLM 无此机制）

---

## 2. 方案选择

三个候选方案：

| 方案 | 描述 | 问题 3.4 | 问题 3.5 | 代码量 |
|------|------|---------|---------|--------|
| A | 扩展现有 HealthState，key 改为 scope 字符串 | 打补丁 | 部分 | 中 |
| **B（选定）** | 新建 ScopedCB 聚合四层 CBTracker | 彻底解决 | 模型级探活 | 中大 |
| C | 补丁 + 晋升 goroutine | 未解决 | 未解决 | 小 |

**选定方案 B 的理由**：唯一能彻底解决 3.4 的方案（统一 `transition()` 出口）；关注点分离最清晰；每层可独立测试；热路径性能与现有设计相同（全内存，零 Redis）。

---

## 3. 核心概念

### 3.1 四层 Scope

| 层 | scope 前缀 | 组成字段 | Redis hash |
|----|-----------|---------|-----------|
| key-route | `kr` | `provider:account:key:base_url:upstream_model` | `gw:health:states:kr` |
| account-model | `am` | `provider:account:base_url:upstream_model` | `gw:health:states:am` |
| provider-model | `pm` | `provider:base_url:upstream_model` | `gw:health:states:pm` |
| provider-endpoint | `pe` | `provider:base_url` | `gw:health:states:pe` |
| provider（保留）| `p` | `provider` | `gw:health:states`（现有）|

所有字段来自现有 `AttemptPlan`，无需新增字段。

### 3.2 Scope Key 构造函数

```go
func keyRouteScope(p model.AttemptPlan) string {
    return "kr:" + p.ProviderID + ":" + p.AccountID + ":" + p.KeyID +
           ":" + p.BaseURL + ":" + p.UpstreamModel
}
func accountModelScope(p model.AttemptPlan) string {
    return "am:" + p.ProviderID + ":" + p.AccountID + ":" + p.BaseURL +
           ":" + p.UpstreamModel
}
func providerModelScope(p model.AttemptPlan) string {
    return "pm:" + p.ProviderID + ":" + p.BaseURL + ":" + p.UpstreamModel
}
func providerEndptScope(p model.AttemptPlan) string {
    return "pe:" + p.ProviderID + ":" + p.BaseURL
}
```

### 3.3 CBTracker 配置（各层不同）

| 层 | window | failThreshold | minRequests | recoveryCount | openDuration | probeLimit |
|----|--------|--------------|-------------|--------------|-------------|------------|
| key-route | 10 | 5 | 5 | 3 | 30s | 1 |
| account-model | 20 | 8 | 8 | 3 | 60s | 2 |
| provider-model | 30 | 10 | 10 | 3 | 120s | 2 |
| provider-endpoint | 40 | 12 | 12 | 3 | 300s | 3 |

越上层阈值越高、恢复等待越长，防止粗粒度 CB 被轻易触发。

### 3.4 晋升阈值（默认值，可配置）

```yaml
circuit_breaker:
  promote_account_model_threshold: 2   # ≥N 个 key-route Open → account-model Open
  promote_provider_model_threshold: 2  # ≥N 个 account-model Open → provider-model Open
  promote_provider_endpt_threshold: 2  # ≥N 个 provider-model Open → provider-endpoint Open
```

阈值为 2 的理由：至少两个独立来源失败才有足够证据晋升，单一 key 或账号出问题不应波及上层。

---

## 4. 架构变更

### 4.1 请求热路径

```
请求
 └─ Planner.Plan()
      ├─ TagFilter.Filter(routes)
      ├─ ScopedHealthFilter.Filter(routes, keyPool)   ← 新增，替换 HealthFilter
      │    ├─ keyRoute.IsHealthy(kr_key)              ← 内存读
      │    ├─ accountModel.IsHealthy(am_key)          ← 内存读
      │    ├─ providerModel.IsHealthy(pm_key)         ← 内存读
      │    └─ providerEndpt.IsHealthy(pe_key)         ← 内存读
      └─ 返回 []AttemptPlan 或 *PlannerError{Reason}

 └─ Executor.TryPlans()
      ├─ ScopedCB.TryAcquireProbe(plan)
      ├─ transport.Do / Stream
      └─ ScopedCB.RecordResult(plan, result)          ← 内存写，仅状态转换时异步写 Redis
```

**热路径 Redis 访问次数：0**（与现有设计相同）

### 4.2 状态变更冷路径

```
ScopedCB.RecordResult → CBTracker.record → 状态转换
 └─ fireTransition(scope, key, old, new)
      ├─ redis.HSet("gw:health:states:"+scope, key, state)   ← 异步
      ├─ redis.Publish("gw:health:update", scope+":"+key+":"+state)
      └─ metrics.SetCircuitBreakerState(...)
```

### 4.3 跨节点同步

```
其他节点状态变更
 └─ PubSub "gw:health:update" → ConfigSubscriber.handleHealthUpdate(payload)
      └─ ScopedCB.SetStateFromRemote(scope, key, state)
           └─ CBTracker.SetStateFromRemote(key, state)
                └─ 仅更新内存，不触发 fireTransition（防循环）
```

---

## 5. 组件设计

### 5.1 `CBTracker`（新文件 `internal/runtime/cb_tracker.go`）

从 `HealthState` 提取 ring buffer + 状态机逻辑，泛化为通用 tracker。

**字段**

```go
type CBTracker struct {
    mu           sync.RWMutex
    entries      map[string]*cbEntry
    scope        string        // 所属层标签，用于 fireTransition
    window       int
    failThreshold int
    minRequests  int
    recoveryCount int
    openDuration time.Duration
    probeLimit   int
    onTransition func(scope, key string, old, new CircuitState)
}

type cbEntry struct {
    results      []bool
    index        int
    totalCount   int
    state        CircuitState
    lastChange   time.Time
    probeSuccess int
    activeProbes int
    quarantined  bool  // 401 导致的永久隔离
}
```

**公开方法**

| 方法 | 说明 |
|------|------|
| `RecordSuccess(key)` | 记录成功，可触发 Open→Closed |
| `RecordFailure(key)` | 记录失败，可触发 Closed→Open |
| `IsHealthy(key) bool` | 检查是否健康，Open→HalfOpen 的冷却转换在此发生 |
| `TryAcquireProbe(key) bool` | HalfOpen 时限制并发探测 |
| `ReleaseProbe(key)` | 释放探测槽位 |
| `SetStateFromRemote(key, state)` | 跨节点同步专用，不触发 fireTransition |
| `AdvanceToHalfOpen(key)` | 探活成功时调用，走 fireTransition |
| `forceOpen(key)` | 晋升时直接触发 Open，走 fireTransition |
| `quarantine(key)` | 401 永久隔离，IsHealthy 始终返回 false |
| `countOpen(prefix) int` | 统计前缀下 Open 状态的 entry 数（供晋升检查）|
| `OpenEntries() []string` | 返回所有 Open/HalfOpen 的 key（供 ModelProber）|

### 5.2 `ScopedCB`（新文件 `internal/runtime/scoped_cb.go`）

**字段**

```go
type ScopedCB struct {
    keyRoute      *CBTracker
    accountModel  *CBTracker
    providerModel *CBTracker
    providerEndpt *CBTracker

    promoteToAccountModel  int
    promoteToProviderModel int
    promoteToProviderEndpt int
}
```

**公开方法**

| 方法 | 调用方 | 说明 |
|------|--------|------|
| `RecordResult(plan, result)` | Executor | 分类错误，写对应层，检查晋升 |
| `RecordProbeResult(target, outcome)` | ModelProber | 探活结果处理 |
| `TryAcquireProbe(plan) bool` | Executor | 基于 key-route 层的半开并发控制 |
| `IsHealthyForPlan(plan) bool` | ScopedHealthFilter | 检查四层，任一 false 则整体 false |
| `SetTransitionCallback(fn)` | wire_dispatch | 注入统一状态同步出口 |
| `SetStateFromRemote(scope, key, state)` | ConfigSubscriber | 跨节点同步路由到对应层 |

**错误分类**

```go
type errorClass int
const (
    errSuccess      errorClass = iota
    errAvailability            // 5xx / timeout / connect → key-route CB
    errPermission              // 403 / 404 → account-model CB
    errKeyInvalid              // 401 → key quarantine
    errRateLimit               // 429 → cooling（现有链路）
    errClientFault             // 400 / 其他 4xx → 不进任何 CB
)
```

**晋升逻辑（`maybePromote`）**

每次 key-route 记录失败后：
1. 统计同一 `am` 前缀下 Open 的 key-route 数量
2. 达到 `promoteToAccountModel` → `accountModel.forceOpen(am_key)`
3. 统计同一 `pm` 前缀下 Open 的 account-model 数量
4. 达到 `promoteToProviderModel` → `providerModel.forceOpen(pm_key)`
5. 统计同一 `pe` 前缀下 Open 的 provider-model 数量
6. 达到 `promoteToProviderEndpt` → `providerEndpt.forceOpen(pe_key)`

### 5.3 `ModelProber`（新文件 `internal/runtime/model_prober.go`）

取代 `HealthChecker.probeOpen()` 对 key-route / account-model 层的探活。
`HealthChecker` 保留，继续负责 provider-endpoint 层的网络连通性检测。

**分工**

| 组件 | 探活粒度 | 探活方式 | 触发条件 |
|------|---------|---------|---------|
| `HealthChecker` | provider-endpoint | `base_url GET` | provider-endpoint CB Open |
| `ModelProber` | key-route / account-model | 真实最小请求（1 token input，max_tokens=1）| key-route CB Open/HalfOpen |

**探活结果映射**

| HTTP 状态 | outcome | CB 动作 |
|-----------|---------|---------|
| 2xx | `probeSuccess` | `AdvanceRecovery`（推进 HalfOpen→Closed 计数）|
| 5xx | `probeServerError` | `ExtendOpen`（刷新 lastChange，延迟 HalfOpen）|
| 401 | `probeKeyInvalid` | `quarantine`（永久隔离）|
| 403 | `probePermDenied` | `accountModel.forceOpen`（权限问题归因上层）|
| 404 | `probeModelGone` | `providerModel.forceOpen`（模型不存在归因上层）|
| 429 | `probeRateLimited` | 不修改 CB（等 cooling 自然恢复）|
| 其他 | `probeUnknown` | 不修改 CB |

**约束**
- 同一 key-route 同时最多 1 个探活请求在飞（`sync.Map` 记录 in-flight）
- 探活使用供应商 key 本身，不走用户 quota 链路
- 可通过配置 `probe_enabled: false` 对指定 provider 关闭

### 5.4 `PlannerError`（修改 `internal/routing/planner.go`）

```go
type FilterReason string

const (
    ReasonModelNotFound       FilterReason = "model_not_found"
    ReasonNoKeys              FilterReason = "no_keys_configured"
    ReasonAllKeysCooling      FilterReason = "all_keys_cooling"
    ReasonKeyRouteCBOpen      FilterReason = "key_route_cb_open"
    ReasonAccountModelCBOpen  FilterReason = "account_model_cb_open"
    ReasonProviderModelCBOpen FilterReason = "provider_model_cb_open"
    ReasonProviderEndptCBOpen FilterReason = "provider_endpoint_cb_open"
    ReasonTagNoMatch          FilterReason = "tag_no_match"
    ReasonAllFiltered         FilterReason = "all_candidates_filtered"
)

type PlannerError struct {
    Reason     FilterReason
    Model      string
    FilteredBy string
    Detail     string
}
```

`ErrNoAvailableProvider` 和 `ErrModelNotFound` 保留为 sentinel，`errors.Is` 向后兼容。  
Planner 实际返回 `*PlannerError`，dispatch 用 `errors.As` 解包。

### 5.5 过滤器顺序（§7.3 推荐顺序）

```
① TagFilter
② ScopedHealthFilter（检查四层 CB）
③ key cooling 检查（Planner 内层循环）
```

`ScopedHealthFilter` 实现 `CandidateFilter` 接口，`Filter()` 签名不变，keyPool 在构造时注入：

```go
func NewScopedHealthFilter(cb *ScopedCB, keyPool *model.KeyPool) *ScopedHealthFilter
```

---

## 6. 状态同步

### 6.1 本地发起的转换（走 fireTransition）

所有本地状态变化出口：`record()`、`forceOpen()`、`quarantine()`、`AdvanceToHalfOpen()`

```
fireTransition(scope, key, old, new)
  → onTransition(scope, key, old, new)
       → redis.HSet("gw:health:states:"+scope, key, stateStr)
       → redis.Publish("gw:health:update", scope+":"+key+":"+stateStr)
       → metrics.SetCircuitBreakerState(...)  // 仅 pe / p 层
```

### 6.2 跨节点同步（不走 fireTransition，防循环）

```
redis PubSub "gw:health:update"
  → ConfigSubscriber.handleHealthUpdate(payload)
       → ScopedCB.SetStateFromRemote(scope, key, state)
            → CBTracker.SetStateFromRemote(key, state)  // 仅更新内存
```

### 6.3 PubSub 消息格式

| 格式 | 示例 | 说明 |
|------|------|------|
| 旧格式（兼容）| `anthropic:open` | provider 全局，走现有 HealthState |
| 新格式 | `kr:anthropic:acc1:k1:...:open` | `scope:key:state` |

`handleHealthUpdate` 按是否含三段解析路由，旧格式走 `handleLegacyHealthUpdate`。

### 6.4 Redis Key 命名

| scope | hash key | 含义 |
|-------|---------|------|
| `kr` | `gw:health:states:kr` | key-route 级开断 |
| `am` | `gw:health:states:am` | account-model 级开断 |
| `pm` | `gw:health:states:pm` | provider-model 级开断 |
| `pe` | `gw:health:states:pe` | provider-endpoint 级开断 |
| `p` | `gw:health:states` | provider 全局（现有，不变）|

---

## 7. 错误响应映射

| FilterReason | HTTP 状态 | error_code |
|-------------|----------|-----------|
| `model_not_found` | 404 | `model_not_found` |
| `no_keys_configured` | 500 | `no_keys_configured` |
| `all_keys_cooling` | 503 | `keys_rate_limited` |
| `key_route_cb_open` | 503 | `provider_circuit_open` |
| `account_model_cb_open` | 503 | `provider_circuit_open` |
| `provider_model_cb_open` | 503 | `provider_circuit_open` |
| `provider_endpoint_cb_open` | 503 | `provider_circuit_open` |
| `tag_no_match` | 503 | `no_available_provider` |
| `all_candidates_filtered` | 503 | `no_available_provider` |

`provider_circuit_open` 的响应体额外包含 `reason` 字段（具体 FilterReason），供排障定位。

---

## 8. 文件改动清单

### 新增文件（3 个，~580 行）

| 文件 | 行数（估）| 内容 |
|------|----------|------|
| `internal/runtime/cb_tracker.go` | ~180 | 通用 ring buffer + 状态机 |
| `internal/runtime/scoped_cb.go` | ~250 | 四层聚合 + 晋升逻辑 + 错误分类 |
| `internal/runtime/model_prober.go` | ~150 | 模型级探活 |

### 修改文件（7 个，净变更 ~220 行）

| 文件 | 改动内容 |
|------|---------|
| `internal/runtime/health_prober.go` | HealthState 内部改用 CBTracker；SetState 改名 SetStateFromRemote；probeOpen 改用 AdvanceToHalfOpen |
| `internal/runtime/config_subscriber.go` | handleHealthUpdate 支持新旧 PubSub 消息格式 |
| `internal/routing/interfaces.go` | 新增 ScopedHealthFilter；HealthFilter 保留 |
| `internal/dispatch/executor.go` | 新增 scopedCB 字段；RecordResult 替换三处分散调用 |
| `internal/routing/planner.go` | 返回 PlannerError；过滤循环加诊断追踪 |
| `internal/dispatch/dispatch.go` | handlePlannerError 替换简单 err 判断 |
| `cmd/gateway/wire_dispatch.go` | 接线 ScopedCB + ScopedHealthFilter + ModelProber |

### 不动的文件

`auth/`、`response/`、`providerctl/`、`upstream/`、`configsync/`、`ingress/`

---

## 9. 接口兼容性

| 接口 / Key | 变化 |
|-----------|------|
| `Dispatcher.Dispatch()` | 不变 |
| `HealthState.IsHealthy(providerID)` | 不变（内部改用 CBTracker）|
| `HealthState.SetState()` | 保留 deprecated alias，指向 SetStateFromRemote |
| `CandidateFilter.Filter([]ModelRoute) []ModelRoute` | 签名不变 |
| `KeyPool.GetKeys()` | 不变 |
| Redis `gw:health:states` | 不变，新增四个并列 hash |
| PubSub `gw:health:update` | 向后兼容旧格式 |

---

## 10. 测试计划

### 测试文件

| 文件 | 覆盖内容 |
|------|---------|
| `internal/runtime/cb_tracker_test.go` | 状态机转换、probeLimit、SetStateFromRemote 不触发 callback |
| `internal/runtime/scoped_cb_test.go` | 错误分类路由、晋升触发、晋升不误伤其他维度、transition callback 内容 |
| `internal/routing/scoped_health_filter_test.go` | 四层过滤行为、HalfOpen 放行、FilterReason 追踪 |
| `internal/routing/planner_test.go`（补充）| 每种 FilterReason 的 HTTP 响应码和 error_code |
| `internal/dispatch/executor_test.go`（补充）| 5xx 只熔断当前 key-route、401 quarantine、429 不影响 CB |
| `internal/runtime/config_subscriber_test.go`（补充）| 新旧格式兼容、SetStateFromRemote 不触发 callback |
| `internal/runtime/model_prober_test.go` | 各 probeOutcome 对应的 CB 动作；只探活 Open/HalfOpen |
| `internal/e2e/circuit_breaker_e2e_test.go` | 场景 A/B/C（见下）|

### 三个关键 E2E 场景

**场景 A — 单 key 失败不影响同 provider 其他 key**
- 前置：anthropic → 2 key（k1、k2）
- 步骤：k1 连续 5×500 → k1 的 key-route Open
- 期望：新请求用 k2 成功；k2 key-route 仍 Closed

**场景 B — 晋升到 provider-model 后所有请求 503**
- 前置：anthropic / claude-3-5-sonnet → acc1/acc2，各 2 个 key
- 步骤：acc1 的 2 key 各 5×500 → acc1 account-model Open；acc2 同理 → provider-model Open
- 期望：503，`error_code=provider_circuit_open`，`reason=provider_model_cb_open`

**场景 C — CB 恢复后流量正常**
- 步骤：触发 key-route Open → 等 openDuration → HalfOpen → recoveryCount 次成功
- 期望：key-route CB = Closed；后续请求正常转发

---

## 11. 性能说明

| 维度 | 当前 | 方案 B | 差异 |
|------|------|--------|------|
| 热路径 Redis 访问 | 0 次/请求 | 0 次/请求 | 无变化 |
| 热路径内存读（IsHealthy）| 1 次/请求 | 4 次/请求 | +3 次 map lookup，纳秒级 |
| 热路径内存写（RecordResult）| 1 次/请求 | 1-4 次/请求 | 仅晋升时写上层，通常 1 次 |
| Redis 写 | 状态转换时，异步 | 状态转换时，异步，最多 4 次 | 低频，不影响 p99 |
| PubSub Publish | 状态转换时 1 次 | 状态转换时最多 4 次 | 低频，异步 |

相比 LiteLLM（每请求 Redis batch mget），本设计热路径性能更优。
