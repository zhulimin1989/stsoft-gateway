# 网关金额管控三维抽象设计（Scope / Metric / ControlSemantic）

> ⚠️ **部分章节已被 superseded**（2026-05-13 更新）
>
> 后续讨论确立了 "网关零计费" 的更强原则（详见 `./2026-05-12-gateway-control-plane-contract.md` 原则 3），其中：
>
> - **§三 MetricEvaluator 接口**、**§四 EnforcementStrategy 二态**、**§五 Lua 跨 binding 原子** —— **整章作废**。FormEvaluator / EnforcementStrategy / 多 binding Lua 不在网关侧实现，全部下沉到 control-server `internal/billing/`。
> - 网关侧 V1 落地仅保留 boolean allowance gate (`internal/auth/allowance_check.go`)，详见 contract A.3 N-1。
> - **§一 / §二 Scope opaque 维度** —— 仍有效，与 contract 原则 1 一致。
>
> 本文档保留作为"为什么放弃 FormEvaluator 在网关侧"的设计演进档案。**当前真值以 `gateway-control-plane-contract.md` 为准。**

---

**日期**：2026-05-12
**状态**：partially superseded (2026-05-13)
**作者**：session-2026-05-12
**关联文档**：
- `./2026-05-12-gateway-control-plane-contract.md`（**当前真值**，5 条原则契约，本文档冲突部分以此为准）
- `tokenplatform-control-server/docs/superpowers/specs/2026-05-12-gateway-atomicity-decision-record.md`（父 ADR，本文档扩展其 ADR-1 的 ScopeAttrs 抽象到金额管控领域）
- `tokenplatform-control-server/docs/superpowers/specs/2026-05-12-risk-control-framework-design.md`（R1-R5 风控框架，本文档落实其中"R5 资金安全"的网关侧执行设计）
- `./2026-05-12-pricing-data-pipeline-design.md`（配套姊妹文档：价格数据 L1→L5 全链路、PG schema 等；本文档与之 §L5 段也已 superseded）

---

## 一、问题

网关在做金额类管控（配额 / 预算 / 余额扣减）时，目前代码里 `if scope == "tenant"` 与 `if metric == "cost"` 与 `if mode == "pre-reserve"` 三类分支混在一起，每加一种新需求都要改多处。

本文档识别其为**三个正交维度**，分别给出抽象方式与接口契约，目标是让调用方一份通用代码、所有变化点通过数据驱动（binding）和注册（registry）扩展。

---

## 二、三个正交维度

每次"对一个请求做金额管控"由一个三元属性的 binding 决定：

| 维度 | 决定什么 | 网关角色 | 取值集合 |
|---|---|---|---|
| ① **Scope** | 对谁的额度（tenant / workspace / key / end_user / ...） | **完全 opaque** —— 字符串透传 | 无限可扩展 |
| ② **Metric** | 额度的计量单位（cost / tokens / requests / ...） | **必须 know**（每种 metric 计算公式不同） | 有限，开放扩展 |
| ③ **ControlSemantic** | 怎么管控（预占式+修正 / 事后扣减） | **必须 know**（控制流不同） | **二态闭合**（`hard_cutoff` / `settle_only`，不允许新增） |

三维通过一个元组在控制面下发：

```go
type AmountBinding struct {
    Scope           string  // ① "tenant" / "workspace" / "key" / ...
    ScopeID         string  // ① 控制面预解析的具体 ID（不在网关运行时解析）
    Metric          string  // ② "cost" / "tokens" / ...
    ControlSemantic string  // ③ "hard_cutoff" / "settle_only"
    Period          string  // 时间窗口标识（"202605" / "20260512" / ...）
}
```

`ScopeID` 由控制面在 keymeta 编译期从 `scope_attrs` 解析好，网关运行时直接读 binding 字段，**不做 `ScopeAttrs[scope_type] → scope_id` 的反查**。`ScopeAttrs` 仅用于 policy 谓词 `MatchScope`（父 ADR-1）和 event labels。

---

## 三、维度 ② 抽象：MetricEvaluator

> ⚠️ **本章 SUPERSEDED**（2026-05-13）：MetricEvaluator / CostEvaluator 不在网关侧实现，下沉到 control-server `internal/billing/cost/`。
> 网关侧仅做 boolean allow gate（`internal/auth/allowance_check.go`），不算 token / 不算金额。
> 详见 `./2026-05-12-gateway-control-plane-contract.md` 原则 3 + 附录 A.3。
>
> 本节内容保留作为历史设计参考。

不同 metric 算"本次请求消耗多少"的公式不同 → 抽成接口 + 注册表。

```go
type MetricEvaluator interface {
    // Estimate: pre-call 上限估算（用于 hard_cutoff 预占）
    Estimate(req *StandardRequest, tariff *ModelTariff) int64

    // Actual: post-call 实际消耗（从 upstream usage 字段算）
    Actual(req *StandardRequest, resp *Response, tariff *ModelTariff) int64
}

// 注册表（compile-time fixed）
var MetricEvaluators = map[string]MetricEvaluator{
    "cost":     &CostEvaluator{},     // tokens × tariff
    "tokens":   &TokenEvaluator{},    // input + output
    "requests": &RequestEvaluator{},  // 恒为 1
}
```

参考实现：

| Evaluator | Estimate | Actual |
|---|---|---|
| **CostEvaluator** | `prompt_tok × in_price + max_tok × out_price` | `usage.in_tok × in_price + usage.out_tok × out_price + cache_read/write 单价项` |
| **TokenEvaluator** | `prompt_tok + max_tok` | `usage.in_tok + usage.out_tok` |
| **RequestEvaluator** | `1` | `1` |

**关键不变量**：一旦 evaluator 算出 int64，所有下游代码（状态机、Lua、Redis）**完全不区分这个数代表什么物理量**。state 的 Redis schema 是 metric-agnostic：

```
Key:    gw:rt:amount:{scope}:{scope_id}:{metric}:{period}
Hash:   remaining (int64), pending_reserved (int64), settled_used (int64)
```

加新 metric（如 `image_count`）= 实现一个 evaluator + 注册表加一行，不改 state schema、不改 Lua、不改调度路径。

---

## 四、维度 ③ 抽象：EnforcementStrategy

> ⚠️ **本章 SUPERSEDED**（2026-05-13）：网关只用 `SettleOnlyStrategy` 一种语义（实际是 boolean gate + 异步 settle，不在网关里写 Lua reserve/settle）。HardCutoffStrategy / 多模式 strategy 注册全部移到 control-server billing。
> 详见 `./2026-05-12-gateway-control-plane-contract.md` 原则 3。本节保留作历史参考。


预占式 / 事后扣减两种控制语义，抽象成同一接口的两实现：

```go
type EnforcementStrategy interface {
    Pre (b AmountBinding, estimated int64) error               // 调上游之前
    Post(b AmountBinding, estimated int64, actual int64) error // 调上游之后（含失败/超时分支）
}
```

| 实现 | `Pre` | `Post` | 适用场景 |
|---|---|---|---|
| **HardCutoffStrategy**（预占式 + 修正） | Lua atomic：`if remaining >= estimated then remaining -= estimated; pending_reserved += estimated; else REJECT` | Lua atomic：`pending_reserved -= estimated; settled_used += actual; remaining += (estimated - actual)` | 严格预算控制，余额不足必须拒绝（付费 Key 配额、企业月度预算） |
| **SettleOnlyStrategy**（事后扣减） | **no-op** | Lua atomic：`settled_used += actual; remaining -= actual`，允许扣到负 | 软统计/事后归账，不阻塞请求（必须配合"三道护栏"出告警，详见父规范） |

`control_semantic` 二态闭合 —— 不允许 `loose` / `warn` 等中间态，参见 `feedback_control_semantic.md` 约束。

**调用方代码完全统一**，无 strategy 分支：

```go
// pre-call 阶段
estimates := map[AmountBinding]int64{}
for _, b := range keymeta.AmountBindings {
    ev  := MetricEvaluators[b.Metric]
    str := EnforcementStrategies[b.ControlSemantic]
    estimates[b] = ev.Estimate(req, tariff)
    if err := str.Pre(b, estimates[b]); err != nil {
        return rejectWith(b, err)        // hard_cutoff 余额不足走此路径；settle_only 永不走
    }
}

// 调上游
resp, err := forward(req)

// post-call 阶段（不管成功/失败都必须走，含 SSE 中断、上游 5xx、客户端断连）
for _, b := range keymeta.AmountBindings {
    ev  := MetricEvaluators[b.Metric]
    str := EnforcementStrategies[b.ControlSemantic]
    actual := ev.Actual(req, resp, tariff)
    str.Post(b, estimates[b], actual)
}
```

---

## 五、多 scope 跨 binding 原子性（Lua 两阶段）

> ⚠️ **本章 SUPERSEDED**（2026-05-13）：网关不再做 Lua reserve+settle，跨 binding 原子性是 **control-server billing/consumer** 在内部 ledger 上保证的（PG 事务包多 binding 扣减）。网关侧只 MGET allow flags 做 AND。
> 详见 `./2026-05-12-gateway-control-plane-contract.md` 原则 4 + INV-C11。本节保留作历史参考。


当一个 Key 绑定多条 binding（例：key + workspace + tenant 三层），它们必须**一锤子原子**：

```lua
-- KEYS    = N 个 binding 对应的 state hash key
-- ARGV[1..N] = 每条 binding 的 estimated（按 KEYS 顺序）
-- ARGV[N+1] = request_id（用于幂等）

local n = #KEYS

-- Phase 1: 全部预校验（只读，不修改）
for i = 1, n do
  local remaining = tonumber(redis.call('HGET', KEYS[i], 'remaining') or 0)
  local est       = tonumber(ARGV[i])
  if remaining < est then
    return {0, i, remaining, est}   -- 任一失败立即返回，0 副作用
  end
end

-- Phase 2: 全部预扣（已确保 phase 1 全过）
for i = 1, n do
  local est = tonumber(ARGV[i])
  redis.call('HINCRBY', KEYS[i], 'remaining',        -est)
  redis.call('HINCRBY', KEYS[i], 'pending_reserved', est)
end

return {1, 0, 0, 0}
```

**HardCutoffStrategy 把 N 条 binding 的 `Pre` 合并成单次 EVAL**，settle 同理。SettleOnlyStrategy 没有 phase 1，所有 binding 的 deduct 也合并成单 EVAL。

> 不允许在 Go 代码里循环调用单 binding 的 Lua —— 这会破坏跨 binding 原子性，出现"key 扣了 tenant 没扣"漂账。

---

## 六、走查示例

**配置**：
- Key `k_001` 剩 $50（`50_000_000` micro）
- Tenant `T1` 剩 $1（`1_000_000` micro）
- 两条 binding 都是 `hard_cutoff` + `cost`

**请求估算**：500 prompt × $0.15/M + 8000 max × $0.60/M = `4_875_000` micro ≈ $4.875

**Phase 1**：
```
i=1 (key,    k_001, cost):  remaining=50_000_000  >= 4_875_000  ✅
i=2 (tenant, T1,    cost):  remaining=1_000_000   <  4_875_000  ❌
return {0, 2, 1_000_000, 4_875_000}
```

**Phase 2 不执行**。Key 上余额 0 变动。

**响应**：
```http
HTTP/1.1 402 Payment Required
{
  "error":           "insufficient_quota",
  "failed_scope":    "tenant",
  "failed_scope_id": "T1",
  "metric":          "cost",
  "remaining":       1000000,
  "required":        4875000
}
```

发 ErrorEvent，不调上游。

---

## 七、与父 ADR-1 的关系

| 父 ADR-1 解决 | 本文档新增 |
|---|---|
| Scope 维度 opaque（`ScopeAttrs` + `MatchScope`） | Metric 维度（`MetricEvaluator` 接口 + 注册表） |
| 网关代码不识别"tenant"等业务名词 | ControlSemantic 维度（`EnforcementStrategy` 二态实现） |
| 仅 schema / code 层 | 完整数据面调用路径 + Lua 原子性 |

完整调用栈：

```
keymeta.AmountBindings  →  per binding:
    │
    ├─ MetricEvaluators[b.Metric]            →  int64 (estimated / actual)
    │      (CostEvaluator / TokenEvaluator / ...)
    │
    └─ EnforcementStrategies[b.ControlSemantic]
           │
           ├─ HardCutoffStrategy
           │     Pre:  Lua atomic reserve (跨 N 条 binding)
           │     Post: Lua atomic settle  (跨 N 条 binding)
           │
           └─ SettleOnlyStrategy
                 Pre:  no-op
                 Post: Lua atomic deduct (跨 N 条 binding)

        ↓
Redis state（metric-agnostic int64）:
    gw:rt:amount:{scope}:{scope_id}:{metric}:{period}
        remaining, pending_reserved, settled_used
```

`{scope}` `{scope_id}` 来自 control-plane 预解析的 binding 字段，网关运行时**不**做 ScopeAttrs 反查。

---

## 八、扩展性矩阵

| 改动需求 | 网关代码 | 控制面 |
|---|---|---|
| 新增 Scope 类型（`project` / `department` / `end_user_tenant`） | **0 改动** | keymeta 编译输出新 binding |
| 新增 Metric（`image_count` / `audio_seconds` / ...） | 加 1 个 evaluator 实现 + 注册表加一行 | 新 binding 用新 metric 字符串 |
| 新增 ControlSemantic | **不允许**（二态闭合） | — |
| 改 reserve / settle Lua 算法 | 改对应 strategy 内部 Lua | 无 |

---

## 九、不变量

| ID | 不变量 | 验收 |
|---|---|---|
| INV-A | 调用方代码无 `b.Scope == "..."` 分支 | `grep -nE 'b\.Scope\s*==\s*"' internal/auth/ internal/dispatch/ --include='*.go'` 仅 strategy 实现内部命中 |
| INV-B | 调用方代码无 `b.Metric == "..."` 分支 | 同上 |
| INV-C | 调用方代码无 `b.ControlSemantic == "..."` 分支 | 同上（dispatch 通过 registry，不通过 if） |
| INV-D | Redis state schema metric-agnostic | `gw:rt:amount:*` HASH 仅含 `remaining` / `pending_reserved` / `settled_used` 三字段，不含 metric-specific 字段 |
| INV-E | 多 binding 跨 state 操作原子 | strategy 的 `Pre` / `Post` 单 EVAL 完成，不允许 Go 侧循环调用 |
| INV-F | binding 字段在控制面预解析 | 网关运行时无 `rc.ScopeAttrs[b.Scope]` 反查 ScopeID 的代码 |

---

## 十、与既有代码的差距

| 现状 | 目标 |
|---|---|
| `internal/auth/quota_policy_runtime.go` 内嵌 scope/metric 分支 | strategy + evaluator + opaque binding |
| AmountEvaluator 仅 cost 一种（隐式硬编码） | 注册表形式，加 evaluator 即接入 |
| pre-reserve 与 post-deduct 控制流可能分散在多处 | 统一接口 `Pre`/`Post`，调用方一份代码 |
| 多 state 操作疑似多次 Lua 调用 | 单 EVAL 跨多 KEYS，两 phase 原子 |
| binding 列表来源 | 仍由 keymeta 携带，控制面 CP-1 任务输出 |

具体改造点和迁移阶段（V1→V3）见父 ADR `docs/superpowers/specs/2026-05-12-gateway-atomicity-decision-record.md`。本文档锁定**目标态**，不重复写迁移计划。

---

## 附：术语对照

| 术语 | 实现 |
|---|---|
| 预占式 + 修正 | `HardCutoffStrategy`：调上游前 reserve estimated；调用后 settle delta |
| 事后扣减 | `SettleOnlyStrategy`：调用后直接 deduct actual，允许扣到负（配合护栏 alert） |
| 三道护栏 | `settle_only` 模式的安全机制，详见 `feedback_control_semantic.md` |
| binding | `AmountBinding` 元组（Scope, ScopeID, Metric, ControlSemantic, Period） |
| state | Redis 上一条 binding 的运行时实例（remaining / pending_reserved / settled_used） |
| metric-agnostic | 状态机 / Lua / Redis schema 不感知 metric 物理意义，统一按 int64 处理 |
