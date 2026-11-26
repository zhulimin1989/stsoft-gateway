# Fallback 策略矩阵设计 (2026-05-15)

> 任务编号：#78 P2 ANALYSIS — fallback 策略矩阵设计
> 目标读者：P1.1-1.4 实施工程师、CP 团队（负责下发 PolicyEvaluator / OverrideCache 信号）
> 输出物：本文档；不动代码。后续 P1.1-1.4 实施时按本文档查表落地。

---

## 0. 一句话总结

把 `UpstreamResult.ShouldFallback()` 这个二态布尔扩成一张**(错误类 × 流阶段) → (允许跳到哪些维度) × (用什么策略选下一个)** 的两段式查表，让 cost-aware / 合规 / 脱敏 / 健康四个因素能在同一张表里被组合决策；现有 RetryBudget 三轴保留为正交预算约束。

---

## 1. 业务诉求

商业模式：**通过路由到不同 provider 实现差价 + 用户无感**。三条硬约束 —

| 约束 | 含义 | 对 fallback 的要求 |
|---|---|---|
| **A 无感** | 客户端不应知道哪一家 provider 真正服务了它 | fallback 跨 provider 时，响应 schema / 字段命名 / model 字段必须一致；当 DisclosurePolicy 不允许暴露 provider 时，跨 provider fallback 必须能完整脱敏或被禁止 |
| **B ≥2 候选** | 每个请求至少有 2 个合规、健康、合预算的可路由选项 | Planner 生成 attempt list 后，必须有 ≥2 个候选；少于 2 个时降级到单 provider 但要发出 `route_thin` 信号给可观测面 |
| **C 兑现差价** | 真发生 fallback 时，下一跳应该是**便宜且健康**的，不是"随便挑一个" | 选择维度必须能引入 cost 排序；不能因为"换了一家"就把差价吃回去 |

这三条决定了下文每一步的判定。

---

## 2. 决策维度（六轴）

把"换下一个 attempt 是什么"拆成六个正交维度，每次 fallback 选择都是在六轴上各做一个判定：

| 轴 | 取值 | 数据源 |
|---|---|---|
| **D1 触发信号** | retry_same_key / retry_change_key / retry_change_account / retry_change_provider / retry_change_model / terminal | `UpstreamResult` + 错误分类 taxonomy（§3） |
| **D2 流阶段** | `pre_stream` / `stream_start` / `stream_mid` | `rc.DisconnectStage`（已有，见 `request_context.go:97`） |
| **D3 健康状态** | 4 层 ScopedCB (kr/am/pm/pe) 任一 Open → 该维度禁用 | `runtime/scoped_cb.go`（已 push-driven） |
| **D4 预算约束** | maxKeysPerProvider / maxProviders / totalWallTimeMs | `executor.go:228-282`（已有） |
| **D5 合规约束** | ComplianceTags / AllowFallback / ExposeProviderName | `RoutePolicy` 三层合并 + `DisclosurePolicy` |
| **D6 选择策略** | preferred_order / weighted / latency_first / **cost_first**（新增） | `RoutePolicy.DefaultStrategy` |

**D1 是触发条件**（要不要 fallback）；**D2-D5 是过滤器**（哪些候选可用）；**D6 是排序器**（在可用候选里选哪一个）。

---

## 3. 错误分类 taxonomy（前置必须）

> 现状：`UpstreamResult.ShouldFallback()` (`internal/model/attempt.go:65-84`) 只输出布尔，没有显式分类。这是 P1.2 错误 taxonomy 的核心交付物。

### 3.1 分类枚举

```go
// internal/model/error_class.go (待新增)
type ErrorClass int

const (
    ErrClassNone               ErrorClass = iota // 成功
    ErrClassTerminalClient                       // 4xx 客户端错误（不重试）
    ErrClassTerminalContent                      // 内容审核 block（不重试）
    ErrClassTerminalBudget                       // 预算耗尽（不重试，已扣预扣量）
    ErrClassTransientServer                      // 5xx 瞬态服务器错误（可重试，先同 key）
    ErrClassTransientNetwork                     // 网络/TLS/超时（可重试）
    ErrClassRateLimitKey                         // 429 该 key 限流（换 key）
    ErrClassRateLimitAccount                     // 429 该 account 限流（换 account）
    ErrClassRateLimitProvider                    // 429 整 provider 限流（换 provider）
    ErrClassAuthInvalidKey                       // 401 该 key 失效（换 key）
    ErrClassAuthAccountDisabled                  // 403 该 account 被封（换 account）
    ErrClassContextExceeded                      // context 超长（换大窗口模型/降级模型）
    ErrClassModelUnavailable                     // 该 model 在该 provider 不可用（换 provider 或换 model）
    ErrClassStreamMidAbort                       // 流中段断开（不可重试，详见 §4.4）
)
```

### 3.2 分类逻辑（决策树）

```
UpstreamResult.Streamed && DisconnectStage == stream_mid
  → ErrClassStreamMidAbort（无论 status，都不可重试）

UpstreamResult.NoRetry
  → ErrClassTerminalClient（本地构建错误）

StatusCode 401 + body 含 "invalid_api_key" | "incorrect_api_key"
  → ErrClassAuthInvalidKey
StatusCode 403 + body 含 "account_deactivated" | "organization_disabled"
  → ErrClassAuthAccountDisabled
StatusCode 401/403 默认
  → ErrClassAuthInvalidKey（保守：先换 key 试）

StatusCode 429 + Retry-After > 60s OR body 含 "organization rate limit"
  → ErrClassRateLimitAccount
StatusCode 429 + body 含 "provider quota" | "tpm exhausted globally"
  → ErrClassRateLimitProvider
StatusCode 429 默认
  → ErrClassRateLimitKey

IsContextLengthExceeded
  → ErrClassContextExceeded

StatusCode 404 + body 含 "model_not_found"
  → ErrClassModelUnavailable

StatusCode 400 + body 含 "content_policy" | "safety"
  → ErrClassTerminalContent

StatusCode 400/422
  → ErrClassTerminalClient

StatusCode 500/502/503/504
  → ErrClassTransientServer

Network error / TLS / timeout
  → ErrClassTransientNetwork

其余 5xx
  → ErrClassTransientServer
```

实现位置建议：`internal/dispatch/error_classify.go`，签名 `func ClassifyError(res *model.UpstreamResult, rc *model.RequestContext) model.ErrorClass`。在 `executor.go:574` 现有 ShouldFallback 分支前调用。

### 3.3 与现有 ShouldFallback 的兼容

不删 `ShouldFallback()`，改成基于 `ClassifyError` 的薄包装：

```go
func (r *UpstreamResult) ShouldFallback() bool {
    switch ClassifyError(r, nil) {
    case ErrClassNone, ErrClassTerminalClient, ErrClassTerminalContent,
         ErrClassTerminalBudget, ErrClassStreamMidAbort:
        return false
    default:
        return true
    }
}
```

调用现有 ShouldFallback 的地方先不动，矩阵接入时再替换。

---

## 4. 策略矩阵

### 4.1 主矩阵（错误类 × 允许的下一跳维度）

行 = `ErrorClass`，列 = 允许跳到的"下一个 attempt 维度"。✓ 表示矩阵允许；其他过滤器（健康/合规/预算）会进一步收紧。

| ErrorClass | 同 key 重试 | 换 key | 换 account | 换 provider | 换 model | 备注 |
|---|---|---|---|---|---|---|
| `Terminal*` | ✗ | ✗ | ✗ | ✗ | ✗ | 直接返回客户端 |
| `StreamMidAbort` | ✗ | ✗ | ✗ | ✗ | ✗ | 已经写过字节，无法回滚 |
| `TransientServer` | ✓ (≤1次) | ✓ | ✓ | ✓ | ✓ | 单 key 最多重试 1 次后扩散 |
| `TransientNetwork` | ✓ (≤1次) | ✓ | ✓ | ✓ | ✓ | 同上 |
| `RateLimitKey` | ✗ | ✓ | ✓ | ✓ | ✓ | 同 key 重试无意义 |
| `RateLimitAccount` | ✗ | ✗ | ✓ | ✓ | ✓ | 整 account 已限 |
| `RateLimitProvider` | ✗ | ✗ | ✗ | ✓ | ✓ | 整 provider 已限 |
| `AuthInvalidKey` | ✗ | ✓ | ✓ | ✓ | ✓ | key 失效 |
| `AuthAccountDisabled` | ✗ | ✗ | ✓ | ✓ | ✓ | account 失效 |
| `ContextExceeded` | ✗ | ✗ | ✗ | ✓⚠ | ✓ | 优先换大窗口 model；换 provider 仅在合规允许时 |
| `ModelUnavailable` | ✗ | ✗ | ✗ | ✓ | ✓ | 该 model 在该 provider 不可用 |

### 4.2 流阶段过滤（D2）

| 流阶段 | 行为 |
|---|---|
| `pre_stream`（HTTP 头未发送） | 应用主矩阵全部 ✓ |
| `stream_start`（HTTP 头已发送但还没 first byte） | 同 pre_stream — 此时 Response 头允许更换（v0.2 起 SSEDisclosureWriter 已支持） |
| `stream_mid`（已发送过 SSE chunk） | 强制 `StreamMidAbort`，全部禁用，立即终止并发送 `error` 事件 |

实现约束：`stream_start` 阶段的 fallback 要求 SSEDisclosureWriter 在 first chunk 写出前不调用 `WriteHeader`。当前实现已经合规（见 `internal/response/sse_disclosure_writer.go`）。

### 4.3 合规过滤（D5）

| 信号 | 作用 | 行为 |
|---|---|---|
| `RoutePolicy.AllowFallback = false` | 客户端显式禁止 fallback | 矩阵所有列降级为 ✗（等同 Terminal） |
| `RoutePolicy.ComplianceTags` 不匹配候选 | 合规标签不一致 | 该候选从下一跳集合剔除 |
| `DisclosurePolicy.ExposeProviderName = false` | 匿名模式 | 跨 provider 候选必须 schema 完全兼容（同 Adapter 类型且未启用 provider-specific 字段）；不满足 → 剔除 |
| `RoutePolicy.PreferredProviders` | 客户端偏好 | 不剔除其他候选，但在排序时 preferred 加权 |

### 4.4 流阶段断连特殊说明

`StreamMidAbort` 不可重试是**正确**的（已经写过的字节无法撤销，客户端会看到 partial content）。fallback 矩阵不要尝试"接续上文重试" —— 这是 P3+ 的"流接续"特性，不在本设计范围。

但 `stream_start` 阶段超时（SSE 长时间不 first byte）应该被分类为 `TransientNetwork` 而非 `StreamMidAbort` —— 此时还未对客户端发字节。判定依据：`rc.DisconnectStage == "stream_start"` 且 `rc.TTFBMs == 0`。

---

## 5. 矩阵触发条件

### 5.1 进入矩阵查表的前置

1. `ClassifyError(res, rc)` 返回非 `ErrClassNone` 和非 `ErrClass*Terminal*`
2. `rc.RoutePolicy.AllowFallback != false`
3. `executor.RetryBudget` 三轴均未耗尽
4. `rc.RemainingMs() >= minDeadlineMs`（已存在，见 `executor.go:283`）

任一不满足 → 跳过矩阵，直接走 terminal 路径。

### 5.2 矩阵查表后的二次过滤

矩阵返回"允许跳到哪些维度"后，对候选 attempt list 应用过滤链：

```
candidates := planner 已生成的 plans 列表
filtered := candidates
  |> filter_by_allowed_dimension(matrix_cell)   // 矩阵 ✓ 列
  |> filter_by_compliance(rc.RoutePolicy)        // §4.3
  |> filter_by_health(scopedCB)                  // 4 层 CB Open 剔除
  |> filter_by_budget(retryBudget)               // 三轴剩余预算
  |> filter_by_disclosure(rc.DisclosurePolicy)   // 匿名模式 schema 一致性
```

最终如果 `len(filtered) == 0`：返回 `terminal`，向客户端返回最后一次 attempt 的脱敏错误。

### 5.3 信号优先级冲突

若同时触发多个信号（典型例：5xx + budget 耗尽），按**严格度高的胜出**：
- `Terminal` > `Budget exhausted` > `Allow=false` > 矩阵 ✓ 列

实现：上述过滤链是短路求值，任一环节返回空集即停止。

---

## 6. 单元格选择算法（D6）

矩阵 + 过滤链给出"允许的候选集合"后，**怎么从中选下一个** 由 D6 排序策略决定。

### 6.1 现有策略

| Strategy | 排序键 | 现状 |
|---|---|---|
| `fixed_order` | 按 RouteEntry.Priority 升序 | ✓ 已实现 |
| `weighted` | 按 RouteEntry.Weight 加权随机 | ✓ 已实现 |
| `latency_first` | 按 ScopedCB 暴露的最近 p95 延迟升序 | ✓ 已实现 |

### 6.2 新增：`cost_first`（P1.4 核心）

排序键：每个候选 attempt 的**有效单位成本** `effective_cost_per_million_input + effective_cost_per_million_output`。

数据来源（按优先级）：
1. `ModelCatalog.Pricing[providerID][modelID]`（CP 下发，含 input/output token 单价 + cache 单价）— 优先
2. `OverrideCache` 临时覆盖（短期价格变动）
3. 缺失数据 → 该候选在 cost_first 模式下**排到末尾**（不剔除，因为 fallback 的 fail-safe 比 cost 更重要）

排序公式（简化版）：
```
score(candidate) = α * cost_score + β * latency_score + γ * health_score
其中 α=0.7, β=0.2, γ=0.1（platform default，CP 可下发覆盖）
cost_score = normalize(cost_per_million) 反向（越便宜越大）
latency_score = normalize(latest_p95_ms) 反向
health_score = 1 if all 4 CB layers Closed else 0.5
```

排序权重做成可配置（`PlatformConfig.FallbackSelectorWeights`），冷启 yaml + CP 下发热更新。**不在本次实施范围**，先用固定 α=1, β=0, γ=0 跑通 cost_first 主线，权重组合放 P1.4 之后。

### 6.3 退化策略

| 触发 | 行为 |
|---|---|
| `cost_first` + 所有候选 pricing 缺失 | 退化为 `fixed_order` |
| `cost_first` + 单一候选 | 跳过排序 |
| `RoutePolicy.PreferredProviders` 非空 | preferred 候选优先（即使 cost 高）— 客户端意愿 > 平台优化 |

---

## 7. 与现有代码的对齐

### 7.1 改动点

| 文件 | 改动 | 优先级 |
|---|---|---|
| `internal/model/error_class.go`（新增） | 枚举 + ClassifyError 函数 | P1.2 必做 |
| `internal/dispatch/error_classify.go`（新增） | 错误分类纯函数 | P1.2 必做 |
| `internal/dispatch/fallback_matrix.go`（新增） | 矩阵静态表 + LookupCell(class) → AllowedDimensions | P1.3 必做 |
| `internal/dispatch/executor.go:574-616` | `ShouldFallback()` 分支替换为 `ClassifyError + matrix.Lookup` | P1.3 必做 |
| `internal/routing/selector.go`（已有） | 新增 `CostFirstSelector` | P1.4 必做 |
| `internal/routing/planner.go:185` | AttemptPlan 增加 `EffectiveCostPerMillion` 字段 | P1.4 必做 |
| `internal/model/catalog.go`（已有） | ModelCatalog 增加 Pricing map | P1.4 必做 |
| `internal/dispatch/executor.go:238` | RetryBudget 检查保留不动 | — |

### 7.2 保持不动

- `RetryBudget` 三轴：已经实现得很好，是矩阵的正交预算约束。
- ScopedCB 4 层 push-driven：作为 D3 健康过滤器接入即可。
- DisclosurePolicy 已有的脱敏链路：作为 D5 合规过滤器接入即可。
- Planner 的跨模型 fallback 链展开（`planner.go:285-371`）：作为候选生成阶段，矩阵只在 attempt 失败后做"从候选集里挑下一个"。

---

## 8. 实施路线（4 个 milestone）

> 这是给 P1.1-1.4 实施工程师的执行清单。每个 milestone 独立可测可发。

### M1：错误 taxonomy 落地（P1.2 主体）
- 新增 ErrorClass 枚举 + ClassifyError 函数
- 现有 ShouldFallback 改为基于 ClassifyError 的薄包装（行为不变）
- UsageEvent 增加 `error_class` 字段
- 单测：每个分类分支至少 1 个用例
- 不改 fallback 决策；纯观测增强

### M2：fallback 矩阵静态表上线（P1.3 主体）
- 新增 `fallback_matrix.go`，矩阵编译期常量
- Executor 在选择下一个 plan 前，先 `matrix.Lookup(errClass)` 拿到允许维度
- 用 `filter_by_allowed_dimension` 过滤 plans 列表
- 单测：矩阵每一行至少 1 个 e2e 场景
- 行为变化：跨 provider fallback 从"5xx/429 一概允许"收紧为"按分类"。**有兼容风险**，需要 staged rollout（一个 PlatformConfig flag `fallback_matrix_enabled` 默认 off，上线后逐 region 打开）

### M3：cost_first selector（P1.4 主体）
- ModelCatalog 增加 Pricing map（CP 已下发渠道）
- 新增 `routing/cost_first_selector.go`
- AttemptPlan 增加 EffectiveCostPerMillion 字段
- DefaultStrategy 支持 `"cost_first"` 字面量
- 单测：3 个 provider 不同价格，cost_first 选最便宜
- e2e：mock 三个 provider，验证 fallback 链按 cost 排序

### M4：合规 / 脱敏过滤接入（P1.3 收尾）
- 把 DisclosurePolicy.ExposeProviderName 的过滤逻辑从"Planner 阶段静态过滤"细化为"运行时按错误类动态过滤"（当前 planner.go:302 是静态过滤，匿名模式锁定 primaryProvider）
- ComplianceTags 过滤接入矩阵的过滤链
- 单测：匿名模式 + 跨 provider 候选 schema 不一致 → 候选被剔除

---

## 9. 风险与缓解

| 风险 | 影响 | 缓解 |
|---|---|---|
| **错误分类误判** | 把 Terminal 当 Transient → 浪费 budget；把 Transient 当 Terminal → 客户端拿到 5xx 没 fallback | 分类逻辑加 shadow mode（先观测一周再切流），UsageEvent 同时记 `error_class_observed` 和 `error_class_legacy_bool` 对比 |
| **跨 provider schema 漂移** | 匿名模式下 fallback 后客户端看到字段差异 | M4 的合规过滤器强制 schema 一致；运行时白名单（哪些字段允许 fallback 间差异）放在 ModelCatalog |
| **cost 数据时效** | CP 下发延迟，gateway 用旧价做决策 | Pricing 数据走 Pub/Sub + 30s 兜底刷新（同 OverrideCache 模式）；UsageEvent 记录 `cost_data_age_ms` 用于审计 |
| **矩阵复杂度爆炸** | (errClass=11) × (流阶段=3) × (合规组合) × (健康组合) | 矩阵静态表只承载 (errClass × 维度)；流阶段 / 合规 / 健康通过过滤链而非矩阵承载 |
| **客户端意外行为变化** | M2 上线后某些场景的 fallback 范围收紧 | PlatformConfig flag staged rollout；UsageEvent 同时记新旧矩阵决策对比 |
| **CP 未下发权重 → cost_first 退化** | 退化路径走 fixed_order，但客户预期 cost-aware | 退化时 emit `selector_fallback_to_fixed_order` decision event，CP 侧告警 |

---

## 10. 不在本设计范围

以下事项是相邻问题，但不在本设计的交付范围。开 P2 ANALYSIS 单独评估：

- **流接续 / 断点续传**：`stream_mid` 后接续上文重试。需要客户端 SDK 配合，P3+。
- **跨 provider 字段映射 schema 注册中心**：当前匿名模式下"哪些字段可以跨 provider"是隐式约定，应该有显式 schema validator。
- **Fallback decision 的链式可观测**：每个 attempt 的 fallback 决策应该聚合成一条 `fallback_chain` 事件，包括每跳的 errClass / decision_basis / 用时。M2 实施时建议同步加。
- **熔断后的恢复策略**：ScopedCB Open → HalfOpen → Closed 的恢复探测当前 push-driven，但探测请求的"代价"未纳入 cost 计算。

---

## 11. 验收准则

本设计文档可以认为"落地完成"当：
- M1-M4 全部上线
- UsageEvent 增加 `error_class`、`fallback_decision_chain` 字段
- 一份 cost_first 的 e2e 测试：3 provider mock，价格分别 $0.5/$1/$2 per million，请求触发 fallback 时按价格升序尝试
- DisclosurePolicy 匿名模式下，跨 provider fallback 不泄漏 provider 信息（脱敏审计已有覆盖，复用即可）
- 一份 staged rollout 报告：观测一周新旧矩阵 fallback 行为差异，没有客户投诉

---

## 12. 参考

- `internal/model/attempt.go:65-84` — 现有 ShouldFallback 实现
- `internal/dispatch/executor.go:219-656` — retry loop + RetryBudget 三轴
- `internal/routing/planner.go:185-374` — Planner + 跨模型 fallback 链
- `internal/routing/policy_resolver.go` — RoutePolicy 三层合并
- `docs/2026-05-12-provider-budget-prevention-design.md` — RetryBudget 三轴规范
- `docs/2026-05-14-upstream-connection-and-disconnect.md` — 流阶段与断连定义
- `docs/gateway-circuit-breaker-design-2026-04-29.md` — 4 层 ScopedCB 设计
- `docs/2026-05-12-gateway-control-plane-contract.md` — CP 下发契约（Pricing / OverrideCache）
