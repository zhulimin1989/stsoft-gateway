# 流生命周期状态机 + exit_reason 分类设计 (2026-05-15)

> 任务编号：#77 P2 ANALYSIS — 流生命周期状态机 + exit_reason 分类设计
> 关联：与 #78 fallback 矩阵的 D2 流阶段过滤、#75 HealthMirror 的 fact event schema、`docs/2026-05-14-upstream-connection-and-disconnect.md` 衔接
> 输出物：本文档；不动代码

---

## 0. 一句话总结

把现有 4 个独立字段（`DisconnectStage` / `StreamEndReason` / `FinishReason` / `TokenSource`）背后的**隐式状态机显式化**，并增加单一 `exit_reason` 分类字段供 cold path / audit 流统一查询，**不破坏现有写入路径**。

---

## 1. 为什么需要这个设计

### 1.1 现状字段散落，存在歧义

| 字段 | 语义 | 写入点 |
|---|---|---|
| `DisconnectStage` | **WHERE** — 断在哪 (before_upstream / stream_start / stream_mid) | sse_transport.go:295 + applyStreamedTokenFallback |
| `StreamEndReason` | **WHY (流)** — 流式为何结束 (normal_end / provider_error / transform_error / client_disconnect / usage_fallback) | 多处写 |
| `FinishReason` | **WHY (内容)** — 上游告诉我们 (stop / length / tool_calls / content_filter / error) | response/usage_extractor.go |
| `TokenSource` | **数据质量** — provider / estimated | sse_transport.go + usage_extractor |

四个字段语义重叠但不等价，分析时需要**手工组合判断**：
- "客户端断了" → `DisconnectStage=stream_mid + StreamEndReason=client_disconnect`
- "正常完成但 token 估算" → `StreamEndReason=normal_end + TokenSource=estimated + DisconnectStage=stream_mid（早期 bug，已修）`
- "上游 502" → `DisconnectStage=before_upstream + FinishReason=error + StreamEndReason 空（非流式）`

每次新需求都要写新组合判断，error-prone。

### 1.2 #78 fallback 矩阵需要明确的流阶段

[[fallback-strategy-matrix-design]] §4.4 已经定义：
- `pre_stream` / `stream_start` 允许 fallback
- `stream_mid` 强制 `StreamMidAbort` 不可重试

但当前判断要写 `if rc.DisconnectStage == "stream_mid" && rc.TTFBMs > 0` 之类的 ad-hoc 逻辑。需要一个**单一布尔/枚举的"当前生命周期状态"** 让矩阵代码可读。

### 1.3 #75 HealthMirror 的 fact event 也需要

[[health-mirror-design]] §3.1 `UpstreamHealthEvent` 字段需要包含 "导致 CB 转换的请求处于什么阶段"（pre-upstream 失败 vs 流中失败的健康影响不同）。当前没有干净接口表达。

---

## 2. 流生命周期状态机

### 2.1 状态定义

```
                          请求生命周期 8 个状态

  ┌─────────────┐
  │ 0. Created  │  ingress 接到 HTTP 请求
  └──────┬──────┘
         │
         ▼
  ┌──────────────────┐
  │ 1. PreAuthGated  │  IP / 黑名单 / 平台限流过了
  └──────┬───────────┘
         │
         ▼
  ┌─────────────┐
  │ 2. Authed   │  auth chain 全部 pass，KeyMeta 解析完
  └──────┬──────┘
         │
         ▼
  ┌─────────────┐
  │ 3. Routed   │  planner 选出 attempt plan list
  └──────┬──────┘
         │
         ▼   ┌─────── 重试循环 ────────┐
  ┌─────────────┐   ┌──────────────────────┐    │ 单次 attempt 失败可重入 │
  │ 4. Probing  │──▶│ 5. UpstreamHeadersIn │    │                          │
  │  (向上游    │   │  (收到 HTTP 头        │    └──────────────────────────┘
  │   建立连接) │   │   未发字节给客户端)   │
  └──────┬──────┘   └──────────┬───────────┘
         │ 失败                │
         ▼                     ▼
  ┌──────────────┐      ┌──────────────────────┐
  │ T1. Terminated│      │ 6. ClientHeadersSent │  WriteHeader 已落
  │  (上游连不上) │      └──────────┬───────────┘
  └──────────────┘                 │
                                   ▼
                          ┌──────────────────────┐
                          │ 7. StreamingBody     │  正在写 chunks
                          └──────────┬───────────┘
                                     │
                                     ▼
                          ┌──────────────────────┐
                          │ T2. Terminated       │
                          │  (正常完成 / 异常断) │
                          └──────────────────────┘

  非流式：6 → 7 几乎瞬时（Write 一次完成），但仍走同状态保持模型一致
```

### 2.2 8 个状态语义

| 状态 | 含义 | 数据完整性 | 可 fallback？ |
|---|---|---|---|
| `0. Created` | HTTP req 解析完成，未做任何决策 | — | N/A |
| `1. PreAuthGated` | IP/abuse/rpm 过 | — | N/A |
| `2. Authed` | KeyMeta + RoutePolicy 解析完成 | — | N/A |
| `3. Routed` | 有 attempt plan list | — | N/A |
| `4. Probing` | 向上游建 TCP/TLS/发请求体 | 还未写客户端 | **✓ 可** |
| `5. UpstreamHeadersIn` | 收到 200 OK header，未发任何字节给客户端 | 还未写客户端 | **✓ 可**（DisclosureWriter 已支持 first chunk 前换 plan）|
| `6. ClientHeadersSent` | WriteHeader 已调用 | 客户端已收到 status line | ⚠ 仅同 schema 内可换（非流式响应已写头不可逆）|
| `7. StreamingBody` | 至少一个 SSE chunk 已写出 | 客户端已收到部分字节 | **✗ 禁止**（#78 §4.2 强制 StreamMidAbort）|
| `T1/T2. Terminated` | 终态 | 由 exit_reason 决定 | N/A |

### 2.3 状态与现有字段映射

| 状态 | DisconnectStage | StreamEndReason | FinishReason | TokenSource |
|---|---|---|---|---|
| 4 失败 | `before_upstream` | — | `error` | — |
| 5 失败（流式） | `stream_start` | `provider_error` 或 `client_disconnect` | — | (estimated if 估算) |
| 5 失败（非流式） | `before_upstream` | — | `error` | — |
| 6 失败 | `stream_start` | 流式同 5，非流式 `transform_error` | — | — |
| 7 失败 | `stream_mid` | `client_disconnect` / `provider_error` | — | (estimated 因为 usage 帧未到) |
| 7 正常完 | — | `normal_end` | `stop` / `length` / `tool_calls` / `content_filter` | `provider` 或 `estimated` |

这张表是现状字段的**显式投影**，不引入新写入。后续新代码用状态机 API，老代码读字段也能算出状态。

---

## 3. exit_reason 分类（单一对外字段）

### 3.1 设计原则

- **单值**：一个请求一个 `exit_reason`，事件查询无歧义
- **分层**：大类 → 子类，便于聚合（"所有 timeout"、"所有客户端拒绝"）
- **正交于 HTTP status code**：status code 是 wire 协议层，exit_reason 是业务/数据流层
- **覆盖完备**：每个 Terminated 路径必映射到唯一 exit_reason

### 3.2 枚举表（11 大类 / 25 个子类）

| 大类 | 子类 | 终态前状态 | 含义 |
|---|---|---|---|
| **`completed_*`** | `completed_normal` | 7 | 流正常 [DONE]，FinishReason=stop |
| | `completed_length` | 7 | 流正常完，但被 max_tokens 截断 |
| | `completed_tool_calls` | 7 | 完，输出是 tool_use |
| | `completed_content_filter` | 7 | 完，但内容过滤命中 |
| **`rejected_*`** (admission) | `rejected_blocklist` | 1 | IP/Key 黑名单 |
| | `rejected_rate_limit` | 1 / 2 | 平台/Key/Policy 限流 |
| | `rejected_auth_invalid` | 2 | KeyMeta 找不到/失效 |
| | `rejected_permission` | 2 | model_permission / ip_whitelist / guardrail |
| | `rejected_quota` | 2 | quota gate 拒绝 |
| | `rejected_no_route` | 3 | planner 找不到可用 plan |
| | `rejected_dispatch_budget` | 4 | RetryBudget 三轴耗尽且无成功 |
| **`upstream_*`** (上游错) | `upstream_5xx` | 4 / 5 | 5xx，已重试预算耗尽 |
| | `upstream_4xx` | 4 / 5 | 4xx 真客户端错（400/422 等）|
| | `upstream_429` | 4 / 5 | 限流耗尽 |
| | `upstream_auth` | 4 / 5 | 401/403 全 fleet 拒绝 |
| | `upstream_timeout` | 4 / 5 | first_token / stream / attempt timeout |
| | `upstream_network` | 4 | 连不上 / TLS / DNS |
| | `upstream_context_exceeded` | 4 / 5 | context_length_exceeded，无 fallback 可达 |
| | `upstream_content_filter` | 4 / 5 | 上游内容审核 block（非完成）|
| **`stream_*`** (流中) | `stream_mid_provider_abort` | 7 | 流中上游断 |
| | `stream_mid_client_abort` | 7 | 流中客户端断 |
| | `stream_mid_transform_error` | 7 | 流中 transform 错（罕见）|
| **`gateway_*`** (自家挂) | `gateway_transform_error` | 6 | 响应 transform 失败 |
| | `gateway_internal_error` | any | panic / 内部 unrecoverable |
| | `gateway_deadline_exhausted` | any | 总 deadline 到 |

### 3.3 与现有字段的派生关系

```go
// internal/model/exit_reason.go (待新增)
func DeriveExitReason(rc *RequestContext) string {
    // 终态枚举 — 优先级从上往下
    if rc.PanicTriggered {
        return "gateway_internal_error"
    }
    if rc.DeadlineExhausted {
        return "gateway_deadline_exhausted"
    }
    // ... (按 lifecycle state + DisconnectStage + StreamEndReason + 错误信号联合判定)
}
```

### 3.4 与 #78 ErrorClass 的关系

| #78 ErrorClass (HTTP/网络层) | #77 exit_reason (业务/数据流层) |
|---|---|
| `ErrClassTransientServer` | `upstream_5xx`（如果 fallback 也耗尽）|
| `ErrClassRateLimitKey/Account/Provider` | `upstream_429` |
| `ErrClassAuthInvalidKey/AccountDisabled` | `upstream_auth` |
| `ErrClassContextExceeded` | `upstream_context_exceeded` |
| `ErrClassTerminalClient` | `upstream_4xx` |
| `ErrClassTerminalContent` | `upstream_content_filter` |
| `ErrClassStreamMidAbort` | `stream_mid_provider_abort` 或 `stream_mid_client_abort` |
| `ErrClassNone` | `completed_*` |

ErrorClass 是**单次 attempt** 的判定（驱动 fallback 决策）；exit_reason 是**整个请求** 的判定（驱动审计 / 计费 / 报表）。两者并存不冲突。

---

## 4. 与现有代码的对齐

### 4.1 改动点

| 文件 | 改动 | 优先级 |
|---|---|---|
| `internal/model/lifecycle_state.go`（新增）| 8 个 LifecycleState 常量 + RequestContext.LifecycleState 字段 | M1 |
| `internal/model/exit_reason.go`（新增）| ExitReason 枚举 + DeriveExitReason 派生函数 | M1 |
| `internal/model/request_context.go` | 加 `LifecycleState` 字段，加 setter（强制只能正向转换）| M1 |
| `internal/ingress/server.go` + auth chain + planner + executor + sse_transport + finalizer | 在各转换点调用 setter（仅新代码用；老逻辑读字段保持不变）| M2 |
| `internal/observe/event_builders.go` | UsageEvent / ErrorEvent / RequestEvent 加 `exit_reason` 字段 | M1 |
| `internal/observe/contracts/*.schema.json` | schema 锁更新（控制面同步消费）| M1 |
| `internal/dispatch/finalizer.go:368` | 现有 `quotaSettlementMode` switch 在 M2 后可用 exit_reason 替换（保留兼容期）| M3 |

### 4.2 保持不动

- 现有 4 个字段全部保留（兼容期可能跨多个版本）
- 写入它们的代码路径不动
- ExitReason 仅作为**派生字段**接入观测层，不主导决策

### 4.3 验证策略

每个 Terminated 路径必须落到唯一 exit_reason。M1 单测覆盖：
```go
for _, scenario := range allKnownScenarios {
    rc := simulateScenario(scenario)
    er := DeriveExitReason(rc)
    require.NotEmpty(t, er)
    require.True(t, knownExitReasons[er])
}
```

---

## 5. 与四流模型 (v1.2 spec) 的对齐

| 流 | LifecycleState 用途 | ExitReason 用途 |
|---|---|---|
| **热路径** | fallback 矩阵 D2 流阶段过滤（替代 DisconnectStage 字符串比对）| — (不上热路径) |
| **冷路径** | 不直接 emit，作为 UsageEvent 上 `lifecycle_state` 字段 | UsageEvent / RequestEvent 顶层字段 `exit_reason`，control-server 直接 SQL 聚合 |
| **控制流** | — | — |
| **审计流** | 决策事件链可附 LifecycleState 让"在哪个状态被拒绝"清晰 | 每条审计事件携带 exit_reason，用于"为什么这个请求终结"归因 |

---

## 6. 实施分阶段

### M1：纯数据模型 + 派生函数
- 新增 lifecycle_state.go + exit_reason.go
- RequestContext 加字段
- DeriveExitReason 函数 + 全场景单测
- UsageEvent schema 加 `exit_reason` + `lifecycle_state` 字段（可空，向后兼容）
- **不动写入路径**：所有 exit_reason 都是 finalize 时从现有字段派生
- control-server 已能 SQL 查询这两个字段

### M2：写入路径接入 LifecycleState setter
- 各路径关键节点调用 `rc.SetLifecycleState(...)`
- setter 强制只能正向转换（防回退误用）
- ErrorEvent / RequestEvent 携带状态终值
- 替代 #78 矩阵代码里 `DisconnectStage` 字符串比对

### M3：清理派生层（可选）
- 当 ExitReason 在所有代码路径稳定后，把 finalizer.go:368 的 `quotaSettlementMode` 改成基于 ExitReason 派生
- 旧字段保留（兼容外部消费者），但 gateway 内部决策只看 ExitReason

---

## 7. 风险与缓解

| 风险 | 影响 | 缓解 |
|---|---|---|
| **ExitReason 派生函数遗漏场景** | 某些终态 exit_reason 是空字符串 | M1 单测覆盖所有已知 scenario；fallback 派生路径："unknown_<lifecycle_state>"，并 metric 告警 |
| **LifecycleState 强转换约束误改** | 漏调 setter / 错序调用导致请求卡在旧状态 | Setter 内部 sanity-check：非法转换 slog.Warn + metric，但不 panic（避免数据面崩溃）|
| **schema 演化破坏 control-server 消费** | 新增字段，老消费者解析失败 | UsageEvent JSON 加 `omitempty`；schema_contract_test 锁字段全集 |
| **运营人员混淆 ErrorClass 和 ExitReason** | 报表/SQL 写错聚合 | §3.4 文档明确二者层级；UsageEvent 同时输出两者方便对照 |
| **现有 4 字段长期保留维护负担** | 双轨持续 | M3 后给 ExitReason 设 1 个版本的兼容期，下一大版本删旧字段 |

---

## 8. 不在本设计范围

- **流断点续传**：客户端基于 last-event-id 重连后接续上文。需 SDK 配合，P3+。
- **跨 attempt 链的状态聚合**：多次 attempt 后给客户端展示"经历了哪些尝试" — UsageEvent 已有 `fallback_chain`，本设计不重复定义。
- **客户端断 vs 客户端 timeout 区分**：当前 `client_disconnect` 笼统覆盖。区分需要在 ResponseController 加超时检测，留待后续。

---

## 9. 验收准则

- 每条 UsageEvent / RequestEvent 都有非空 exit_reason
- control-server SQL `SELECT exit_reason, count(*) FROM usage_events GROUP BY exit_reason` 出可读结果
- #78 fallback 矩阵代码里所有 `DisconnectStage == "stream_mid"` 比对改成 `LifecycleState >= LifecycleStreamingBody`
- 1 周内 unknown_* 出现次数 = 0（说明派生覆盖完整）

---

## 10. 参考

- `internal/model/request_context.go:75-130` — 现有 4 字段定义
- `internal/model/standard.go:13-47` — StreamEndReason 注释（已部分说明 WHERE/WHY 分层）
- `internal/upstream/sse_transport.go:287-330` — applyStreamedTokenFallback 写入 DisconnectStage
- `internal/dispatch/finalizer.go:368-380` — quotaSettlementMode 现有 switch
- `docs/2026-05-14-upstream-connection-and-disconnect.md` — 上游连接 + 断流 4 场景
- `docs/2026-05-15-fallback-strategy-matrix-design.md` (#78) — D2 流阶段过滤消费方
- `docs/2026-05-15-health-mirror-design.md` (#75) — UpstreamHealthEvent 字段消费方
