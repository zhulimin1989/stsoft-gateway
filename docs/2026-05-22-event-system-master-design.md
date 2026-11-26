# Event System Master Design

> 状态：Canonical / Active
> 更新时间：2026-05-22
> 范围：gateway data plane event system
> 角色：当前 event 体系**唯一主设计文档 / 唯一优化依据**
>
> 本文定义：
> - 当前 event 体系现状
> - 当前 event 体系问题
> - 目标态四类事件模型
> - 字段归属规则
> - 发送链路规则
> - 旧事件退役与兼容策略
>
> 若其他文档与本文冲突，以本文为准。

---

## 1. 文档关系与权威性

本文档为事件系统的主设计。本节明示与所有相关文档的关系，确保跨人协作时权威性可追溯。

本文解决的问题：

1. 当前 event 体系到底有哪些事件
2. 每类事件的职责边界是什么
3. 当前代码真实落地情况是什么
4. 未来 event 优化应朝什么方向收敛
5. 新增字段时应该加到哪个 event
6. `ErrorEvent` / `ProcessEvent` 应如何退役

### 1.1 SUPERSEDED（本文档接管，原文档应同步加反向指针 "Superseded by 2026-05-22-event-system-master-design.md"）

| 原文档 | 接管范围 | 反向指针已加? |
| --- | --- | --- |
| `docs/网关企业级标准_数据体系与代码差距分析_2026-05-13.md` | 背景分析 / 历史动机 | ✓ |

> **注（2026-05-22）**：原本另外两份 SUPERSEDED 文档（`2026-05-14-gateway-event-overview.md` / `2026-05-22-event-system-audit-and-raw-body-rollout-plan.md`）已直接删除——内容完全由本文档接管，无独立保留价值。删除前已 retarget 3 处外部引用（control-server-integration-guide / upstream-connection-and-disconnect / publisher-gateway-deployment-checklist）到本文档。

### 1.2 CHILD-SPEC（子设计，本文档不重复其细节，仅做接口性引用）

| 子文档 | 角色 | 引用章节 | child 当前状态 |
| --- | --- | --- | --- |
| `docs/2026-05-21-raw-body-capture-design.md` | RawBodyEvent 落盘 / 脱敏 / 取回 API（**含 canonical struct 定义**） | §9 | ✓ **粒度（决策 1 折衷 C）+ 字段命名（决策 2 折衷 C）+ topic 名（`gw.raw_body`）2026-05-22 已对齐 master；child §3.1 struct 字段名同步改写。**§12 仍有 11 项运维 / 部署 决策点 ack（与 schema 无关，不阻塞消费端开发） |
| `docs/2026-05-22-usage-event-vendor-extras-gap-analysis-and-fix-plan.md` | vendor_extras / token_extras 分配 | §10 | Ready to implement |
| `docs/2026-05-21-usage-event-token-extraction-architecture.md` | token 提取分层 | §10 | — |
| `docs/2026-05-15-stream-lifecycle-and-exit-reason-design.md` | SSE exit_reason 枚举 | §6.3 | — |

### 1.3 REFERENCE-ONLY（本文档基于其约束，不改其内容）

| 参考文档 | 约束 |
| --- | --- |
| `docs/2026-05-14-gateway-event-reliability-and-dr-design.md` | Kafka / outbox / WAL 三层投递可靠性 |
| `docs/2026-05-20-capacity-bottlenecks.md` | 1 万→10 万用户量级 P0 瓶颈，事件量预算上限 |
| `docs/2026-05-21-schema-evolution-audit.md` | 现行 5 类 schema 兼容性 gap，本文档须给出 follow-up |
| `docs/关键文档/billing-usage-event-schema-2026-05-21.md` | 计费消费方落地依赖的 schema 契约 |

### 1.4 OBSOLETE（明确不实施，本文档不复活相关字段/概念）

| 已归档文档 | 归档原因 | 本文档对其字段的处理 |
| --- | --- | --- |
| `docs/2026-05-19-content-audit-event-design.md` | 偏离 gateway 职责（留存/RBAC/Tenant 属于业务面） | 本文档**不引入** TenantConfig / SubjectLabels / RBAC 分层 / right-to-erasure |

### 1.5 本文档范围（scope in / scope out）

**Scope in**：

- 事件类型清单与字段所有权
- 投递可靠性接口（BufferedEmitter / overflow / dual-emit 窗口）
- 退役 / supersede 时间线
- schema evolution 规则（对接 §1.3 的 audit follow-up）

**Scope out**：

- Kafka 拓扑 / outbox 表结构 / WAL 文件格式（child of 2026-05-14-reliability）
- 计费消费方的聚合 / 报表（下游消费方职责，gateway 不输出 pre-aggregated counters）
- 控制面 / publisher 的 schema 录入流程

### 1.6 反向指针操作

对每份 SUPERSEDED 文档，头部应加：

```markdown
> **状态：Superseded by [docs/2026-05-22-event-system-master-design.md](./2026-05-22-event-system-master-design.md)（2026-05-22）**
> 本文档保留作历史参考，字段定义以 master design 为准。
```

没有反向指针的 supersede 不算闭环。

---

## 2. 当前 event 体系现状

## 2.1 当前代码中存在的 5 类顶层事件

当前代码定义了 5 类顶层事件：

1. `RequestEvent`
2. `UsageEvent`
3. `ErrorEvent`
4. `ProcessEvent`
5. `OpsEvent`

模型位置：

- `RequestEvent` / `OpsEvent`：`internal/model/request_events.go`
- `UsageEvent` / `ProcessEvent` / `ErrorEvent`：`internal/model/events.go`

从设计意图看：

- `RequestEvent`：request 全量事实 / 审计总账
- `UsageEvent`：billing / usage / token 投影
- `ErrorEvent`：failure-only 投影
- `ProcessEvent`：request 生命周期内多阶段过程事件
- `OpsEvent`：无 request 的平台级事件

但从代码真实落地情况看：

- `RequestEvent`：最完整、最稳定
- `UsageEvent`：稳定使用
- `ErrorEvent`：稳定使用，但属于失败投影
- `ProcessEvent`：schema/builder/emitter 都在，但主链实际价值弱
- `OpsEvent`：保留必要性明确，但生产用例很少

---

## 2.2 当前 request 级事实的真实承载中心

当前 request 处理过程中，关键事实主要先进入 `RequestContext`，再由 `BuildRequestEvent(...)` 在请求结束时统一投影为 `RequestEvent`。

典型累积内容：

- decision steps
- attempts
- alerts
- failure fields
- trace
- request/result metadata

这意味着，从实现角度看：

- `RequestContext` 是 request 事实缓存中心
- `RequestEvent` 是 request 事实的最终投影中心

因此，当前代码已经天然偏向“request 级事实统一收口”。

---

## 2.3 当前 request 结束时的事件发送链路

当前 request 生命周期结束后，统一通过 terminal emit 发出终态事实。

当前主链行为：

1. `RequestEvent`
2. `UsageEvent`（仅在存在 usage fact 时）
3. `ErrorEvent`（仅失败时）

这条链路是当前 event 体系最稳定、最可信的一段。

---

## 2.4 当前 process / ops 的真实落地情况

### `ProcessEvent`

当前 `ProcessEvent` 理论上承担：

- `request_start`
- `stage_decision`
- `attempt`
- `request_end`

但现实中：

- 它的 schema 完整
- builder 完整
- emitter 通道完整
- 但 request 主链并没有形成“稳定、唯一、持续使用的 process 事件流”

同时，它的核心语义已经被 `RequestEvent` 吸收：

- `stage_decision` -> `RequestEvent.decision.steps`
- `attempt` -> `RequestEvent.decision.attempts`
- `request_end` -> `RequestEvent` 的结果、错误与 trace 字段

因此，`ProcessEvent` 在现实中属于“语义存在，但主事实地位已经被削弱”的模型。

### `OpsEvent`

当前 `OpsEvent` 的职责方向是对的：承载无 request 主体的平台级事件。

但当前真实生产用例非常少。明确存在的生产样例主要是：

- `kill_switch_change`

同时，一些明显的平台级信号并未统一进入 `OpsEvent`：

- 部分进入 `ErrorEvent`
- 部分只存在于 slog + metrics
- 部分只存在于历史文档规划

因此，`OpsEvent` 当前是“必要，但边界和落地还未完全收敛”的模型。

---

## 3. 当前 event 体系的核心问题

## 3.1 request 维度事实被重复建模

当前 request 维度事实被多套模型重复表达：

- `RequestEvent`
- `ErrorEvent`
- `ProcessEvent`

重复表现：

- 失败事实重复
- attempts 重复
- 过程步骤重复
- request 终态结果重复

这会导致：

- schema 演化成本高
- 字段新增时判断困难
- 消费方需要理解多套 request 模型
- 同一事实可能在不同 builder 间漂移

---

## 3.2 request 主模型不够唯一

当前 gateway 在 request 维度上没有完全做到“只有一个权威事实模型”。

虽然现实代码已经更偏向 `RequestEvent`，但系统表面上仍在维护：

- request 总账
- failure-only request 投影
- process-only request 投影

这与“单次 request 只有一个 canonical fact”不一致。

---

## 3.3 request 热路径存在多套表达

当前 request 内同一类事实可能同时去向：

- `RequestContext`
- `RequestEvent`
- `ErrorEvent`
- `ProcessEvent`
- `LogStep(...)`

这使得 request 级 event 系统不够干净，代码污染风险上升：

- 新增字段难判断归属
- 容易顺手再加一份镜像
- 热路径埋点策略不稳定

---

## 3.4 `UsageEvent` 与 `RequestEvent` 重叠偏大

`UsageEvent` 合理的保留理由是：

- billing / metering 不应消费全量 `RequestEvent`

但当前它除了计量字段外，还携带大量 request 生命周期镜像字段，导致：

- 与 `RequestEvent` 重叠偏大
- 容易被误用为第二套 request 事实源

---

## 3.5 平台级信号没有统一收口

当前平台级信号去向不统一：

- 有些进入 `OpsEvent`
- 有些进入 `ErrorEvent`
- 有些只在日志和指标中出现

这会造成：

- 平台事件边界不稳
- request 事件和平台事件混杂
- 运维告警与平台审计无法稳定依赖单一流

---

## 4. 最终目标事件体系

## 4.1 最终只保留 4 类主事件

目标态仅保留以下 4 类主事件：

1. `RequestEvent`
2. `UsageEvent`
3. `OpsEvent`
4. `RawBodyEvent`

说明：

- `RequestEvent`：唯一 request 真相源
- `UsageEvent`：billing / metering 投影
- `OpsEvent`：无 request 的平台事件
- `RawBodyEvent`：原始 request / response 内容流

退役：

- `ErrorEvent`
- `ProcessEvent`

---

## 4.2 四类事件的职责总表

| 事件 | 主语 | 目标 | 是否保留 |
|---|---|---|---|
| `RequestEvent` | 单次请求 | 单次请求完整事实 / 审计总账 / request canonical ledger | ✅ |
| `UsageEvent` | 单次请求的计量事实 | token / settlement / billing projection | ✅ |
| `OpsEvent` | 平台本身 | 平台动作 / 平台状态事件 | ✅ |
| `RawBodyEvent` | 内容捕获动作 | 原始 request / response 内容流 | ✅ |
| `ErrorEvent` | 历史失败投影 | request 失败专题投影 | ❌ 退役 |
| `ProcessEvent` | 历史过程投影 | request 过程专题投影 | ❌ 退役 |

---

## 5. 事件主语与职责边界

## 5.1 主语原则

任何 event 的归属必须先回答“主语是谁”。

- 主语是“这一次请求” -> `RequestEvent`
- 主语是“这次计量 / 扣费事实” -> `UsageEvent`
- 主语是“平台本身发生了什么” -> `OpsEvent`
- 主语是“捕获到了什么原始内容” -> `RawBodyEvent`

这是新增字段和新增事件设计时的第一判断原则。

---

## 5.2 单一真相源原则

对于 request 维度：

- gateway 内部只能有一个权威事实模型
- 这个模型就是 `RequestEvent`

任何 failure-only 视图、process-only 视图、alert-only 视图都不再是独立 request 主模型，只能是投影或专题消费视图。

---

## 5.3 大内容分流原则

原始 request / response 内容有以下特点：

- 体积大
- 敏感性高
- 投递链路不同
- 存储策略不同
- 生命周期治理不同

因此：

- 原始内容必须进入 `RawBodyEvent`
- `RequestEvent` 只保留 `raw_body_refs`
- 不允许把大 body 直接堆进 `RequestEvent`

---

## 6. `RequestEvent` 设计

## 6.1 角色定义

`RequestEvent` 是 gateway 对单次请求的唯一权威事实。

它回答的问题是：

- 谁发起了这次请求
- 请求了什么
- 实际走了什么 provider / model / key
- 系统如何决策
- 中间发生了哪些关键尝试
- 最终结果是什么
- 若失败，失败在哪里、为什么失败
- 这次请求的时间花在哪
- 若有原始内容捕获，对应引用在哪里

---

## 6.2 `RequestEvent` 最终应承载的结构

建议最终结构为：

- `base`
- `request`
- `outcome`
- `decision`
- `error`
- `alerts`
- `audit`
- `trace`
- `raw_body_refs`

说明：

- 当前 `RequestEvent.Usage` 在语义上更像 `outcome`
- 若进行 schema v2，建议正式改名为 `outcome`
- 若暂不做 schema bump，可先保留旧名字但按 outcome 语义使用

---

## 6.3 各子结构职责

### 6.3.0 现状已合规，本节巩固而非改造

以下已落地决策属于"现状已合规"，本文档**复述其原则**而非"改造目标"，避免实现方误读为新一轮 breaking：

- **BUG-16（2026-05-21）**：`RequestEventUsage` 已去除 `prompt_tokens / completion_tokens / total_tokens` 顶层字段，token 计量下沉到 `UsageEvent.token_extras / vendor_extras`（见 `internal/model/request_events.go:79-109`）
- **PolicyBindings（events.go:301-310）**：`Reserved int64 / Actual int64` 已 int64，符合金额纪律
- **Labels mirror（events.go:128）**：`Labels map[string]string` 是 `RequestContext.ScopeAttrs` 的事件侧镜像，gateway 不解释 key 语义
- **AccountID always-empty**：`PoolKey.AccountID` 自 2026-04 起永远为空，字段保留仅为 wire 兼容，不要复活 account 维度逻辑

下方各子结构字段表为现状描述；后续若做字段表 7-tuple 升级（见 review notes §A2 的 paste 块），需把上述四条标记体现到对应字段的"备注"列。

### `base`

承载请求归属与身份信息：

- `client_request_id`
- `key_id`
- `key_type`
- `parent_key_id`
- `policy_ids`
- `app_name`
- `session_id`
- `end_user`
- `requester_ip`
- `user_agent`
- `labels`

### `request`

承载请求属性和路由输入信息：

- `method`
- `api_path`
- `call_type`
- `inbound_protocol`
- `response_contract`
- `requested_model`
- `served_model`
- `provider_id`
- `upstream_model`
- `upstream_request_id`
- `upstream_key_id`
- `upstream_key_alias`
- `account_id`
- `body_size`
- `message_count`
- `max_tokens`
- `is_stream`
- `has_tool_calls`
- `has_vision`
- `model_parameters`
- `metadata`
- `tags`
- `idempotency_key`
- `is_idempotent_replay`
- `route_policy_*`

建议补齐：

- `resolved_api_type`
- `upstream_protocol`

### `outcome`

承载请求终态结果：

- `status`
- `status_code`
- `finish_reason`
- `disconnect_stage`
- `response_size_bytes`
- `quota_settlement`
- `policy_bindings`
- `started_at`
- `ended_at`
- `ttfb_ms`
- `auth_cache_hit`
- `upstream_retry_after_ms`

建议补齐：

- `exit_point`

注意：

- token 计量字段不应进入 `outcome`
- token 仍由 `UsageEvent` 承担主语义

### `decision`

承载决策过程与尝试链：

- `region`
- `routing_strategy`
- `routing_reason`
- `resolved_model`
- `model_resolution`
- `allow_fallback`
- `fallback_policy_source`
- `is_fallback`
- `fallback_count`
- `fallback_reason`
- `actual_model`
- `fallback_chain`
- `reroute_count`
- `reroute_chain`
- `plans_exhausted`
- `matrix_skipped_count`
- `cb_skipped_count`
- `policy_gate`
- `provider_gate`
- `matched_policies`
- `steps`
- `attempts`

### `error`

失败时承载唯一失败详情：

- `stage`
- `type`
- `code`
- `message`
- `panic_value`
- `stack_trace`
- `upstream_status_code`
- `upstream_retry_after_ms`
- `upstream_body`
- `disconnect_detected`
- `disconnect_reason`
- `reject_attrs`

不建议把已存在于 `decision.attempts[]` 的 last-attempt 诊断字段重复摊平。

### `alerts`

承载 request 级附属告警。

### `audit`

承载审计附属元数据，例如 provider response headers。

### `trace`

承载模块耗时拆分。

### `raw_body_refs`

承载 raw content 的引用信息，不承载大 body 本体。

---

## 6.4 `RequestEvent` 吸收哪些旧职责

### 从 `ErrorEvent` 吸收

- 失败详情
- 失败上下文
- 上游错误体
- fallback / reroute / exhaust 类失败相关上下文
- attempts 级失败链

### 从 `ProcessEvent` 吸收

- 阶段步骤事实
- 上游尝试事实
- request start / request end 语义
- 过程观测中的高价值结构化事实

---

## 6.5 `RequestEvent` 不应承载什么

以下内容不应进入 `RequestEvent`：

- token 计量明细主语义
- 大体积原始 body 正文
- 仅为实时采样流服务的字段
- 仅为降噪 / shedding 服务的字段
- 仅为 process topic 可读性而存在的扁平镜像字段

---

## 6.6 字段纪律：只放事实，不放派生（强制）

事件 schema 只承载**原始事实**（由代码某阶段一次性写入的值）；**派生字段**（由其他字段计算得出）一律不入 schema，由消费方按需计算。

### 6.6.1 禁止入 schema 的派生字段示例

| 派生字段 | 计算式 | 由谁算 |
| --- | --- | --- |
| `latency_total_ms` | `EndTime - StartTime` | 消费方 |
| `success` | `StatusCode < 400 && Error == nil` | 消费方 |
| `is_fast_path` | `ResponseTransformMode == "fast_path"` | 消费方 |
| `tokens_per_second` | `total_tokens / latency_ms * 1000` | 消费方 |

### 6.6.2 允许的派生字段例外

派生字段例外**必须在字段表"备注"列显式标注**。当前共 2 个允许的例外：

| 派生字段 | 出现于 | 理由 |
| --- | --- | --- |
| `ttfb_us`（首字节时间） | `UsageEvent` / `RequestEvent.outcome` | gateway 没有 `first_byte_time` 这个原始事实字段，只在 SSE transport 层拿到时点做差；若不写 ttfb_us，消费方无法重建 |
| `is_final` | `RawBodyEvent`（SSE per-frame 模式） | 技术上可从 `stream_end_reason != ""` 推导，但在末帧检索时高频使用（"找这条流的末帧"），保留为索引友好的布尔字段；2026-05-22 决策点 1 折衷方案 C 引入 |

新增派生字段例外**必须更新本表 + 字段所在事件的备注列**。

### 6.6.3 边界事实字段（看似派生其实是事实）

- `is_fallback` / `fallback_count`：由 executor 决策时写入，**不是**从其他字段算出
- `disconnect_stage`：由 SSE transport 在断连时点写入，**不是**事后推断
- `token_source`：由 response 层根据 vendor usage 块是否存在写入，**不是**从 token 值反推

---

## 7. `UsageEvent` 设计

## 7.1 角色定义

`UsageEvent` 是 billing / metering projection。

它存在的唯一核心理由是：

- billing / 对账 / 成本归集不应消费全量 `RequestEvent`

---

## 7.2 它应保留的核心职责

- `prompt_tokens`
- `completion_tokens`
- `total_tokens`
- `token_source`
- `estimated_total_tokens`
- `token_extras`
- `vendor_extras`
- `policy_bindings`
- `quota_settlement`

同时允许携带一部分最小 join convenience 字段，但这些字段不再构成 request 主语义。

---

## 7.3 它不再承担的职责

以下语义不再由 `UsageEvent` 担任主事实：

- request 完整真相
- request 失败真相
- request 过程真相
- request 路由过程细节
- request 原始内容引用主入口

---

## 7.4 `UsageEvent` 新增字段准入规则

任何新增到 `UsageEvent` 的字段，必须先回答：

- billing 是否真的需要这个字段？
- 若 billing 不需要，这个字段是否应该只放在 `RequestEvent`？

默认原则：

- billing 不用 -> 不进 `UsageEvent`
- 仅审计/排障使用 -> 优先进 `RequestEvent`

---

## 8. `OpsEvent` 设计

## 8.1 角色定义

`OpsEvent` 只用于表达：

- 无 request 主体的平台动作
- 无 request 主体的平台状态变化
- 需要结构化消费的高价值运维信号

---

## 8.2 白名单事件

建议 `OpsEvent` 严格限制为白名单：

- `kill_switch_change`
- `operation_mode_change`
- `config_sync_kms_decrypt_failed`
- `provider_keypool_degraded`

未来如确有必要，再增加：

- `outbox_worker_state_change`
- `event_sink_backpressure`

---

## 8.3 禁止进入 `OpsEvent` 的内容

以下内容禁止以 `OpsEvent` 上报：

- 某个 request 的 reject
- 某个 request 的 fallback
- 某个 request 的 attempt failure
- 某个 request 的 policy/provider gate
- 某个 request 的原始 request/response 内容

原因：

- 这些都属于 request-scoped 事实
- 应进入 `RequestEvent` 或 `RawBodyEvent`

---

## 8.4 `OpsEvent` 字段治理原则

`OpsEvent` 保留现有 envelope，但要求更严格：

- `event_type`：必须枚举化
- `source`：必须枚举化
- `operation`：必须枚举化
- `severity`：仅允许 `info` / `warn` / `error` / `critical`
- `message`：简短说明
- `attributes`：仅做结构化补充

禁止把 `OpsEvent` 当成“自由结构化日志”。

---

## 9. `RawBodyEvent` 设计

## 9.1 角色定义

`RawBodyEvent` 用于承载原始内容捕获结果，包括：

- `client_request`
- `upstream_request`
- `upstream_response`
- `client_response`

---

## 9.2 它负责什么

- 原始内容捕获元数据
- 原始内容大小
- 原始内容 hash
- 原始内容存储方式
- 原始内容存储位置
- 原始内容 skip / scrub 结果
- 与 request / attempt 的最小关联键

---

## 9.3 它不负责什么

- request 生命周期主账本
- token 计量事实
- 平台运维状态
- 路由决策主语义

这些都不应在 `RawBodyEvent` 中重复承载。

---

## 9.4 与 `RequestEvent` 的关系

- `RequestEvent` 是 canonical request ledger
- `RawBodyEvent` 是内容流
- `RequestEvent.raw_body_refs` 是主账本到内容流的引用桥梁

---

## 9.5 脱敏纪律（强制，违反即 P0）

`RawBodyEvent` 是事件系统**唯一**有可能携带未脱敏用户数据 / 凭据的事件类型。所有 raw body capture 路径必须经下面三道滤网，缺一道即视为 P0 bug。

### 9.5.1 Header denylist（完全删除，不入事件）

固定 denylist（case-insensitive）：

- `Authorization` / `Proxy-Authorization`
- `X-API-Key` / `Api-Key` / `X-Goog-Api-Key`
- `Cookie` / `Set-Cookie`
- `X-Forwarded-Authorization`
- 任何 vendor 自定义 auth header（由 `providerprofile.Profile.AuthHeaderNames()` 注册）

denylist 命中：字段值替换为常量 `"<redacted-by-gateway>"`，不保留长度信息。

### 9.5.2 Body secret regex（命中位置替换）

正则白名单（全部命中即替换）：

- `(sk|tk|rk)-[A-Za-z0-9]{20,}` — OpenAI / 自家网关 key 格式
- `Bearer\s+[A-Za-z0-9._-]{20,}` — JWT / opaque token
- `(?i)password\s*[:=]\s*["'][^"']+["']`
- `(?i)secret\s*[:=]\s*["'][^"']+["']`

命中位置替换为 `<redacted:reason=<rule-name>>`，保留 reason 便于审计。

### 9.5.3 业务字段排除（永不写入）

`RawBodyEvent` **不携带**以下业务面概念（见 [content-audit OBSOLETE 归档决策](./2026-05-19-content-audit-event-design.md)）：

- `TenantConfig` / `SubjectLabels` / RBAC 分层 / right-to-erasure 标记
- gateway 出**事实事件**（原始请求/响应），业务面留存/审计在下游消费方实现

### 9.5.4 关闭开关与默认值

- 默认值：`raw_body.enabled = false`（opt-in）
- 启用范围：仅 dev / staging，**禁止 prod 全量启用**（见 `docs/2026-05-20-capacity-bottlenecks.md`）
- prod 启用只允许两种形态：(a) 单 request 取回 API（by request_id）；(b) 抽样率 ≤ 0.1% 的 sampling

---

## 9.6 Gateway emit 契约（规范，in-scope）

本节定义 gateway 向下游投递 `RawBodyEvent` 的**事实接口**——schema、topic、保证、引用。下游消费方据此设计入库实现，但本文档**不规范消费方实现**（见 §9.7）。

### 9.6.1 Kafka topic 与 partition key

| 项 | 值 | 备注 |
| --- | --- | --- |
| topic | `gw.raw_body` | 与其他事件 topic 独立，便于消费方按需订阅 / 限流。**命名以 [raw-body-capture-design.md §13](./2026-05-21-raw-body-capture-design.md) 为准**——运维侧约定用 `gw.` 前缀 |
| partition key | `request_id`（client_request_id） | 保证同一 request 的 client_request / upstream_request / upstream_response / client_response 四类落同一 partition，消费方按 request_id 聚合 |
| partition 数量 | 由 Kafka 拓扑层决定（见 reliability doc） | gateway 不规定 |
| key serialization | UTF-8 string，request_id 必须 ≤ 128 字节 | 上限由 ingress decoder 保证 |

> **关于其他事件 topic 命名**：本文档 §11.5.2 列出的 `gateway.usage` / `gateway.request` / `gateway.error` / `gateway.ops` 等命名为本文档草拟，**未经运维侧 confirm**。最终命名以 [reliability-and-dr-design.md](./2026-05-14-gateway-event-reliability-and-dr-design.md) 或运维侧约定为准。raw_body 用 `gw.` 前缀已固化，是当前唯一对齐运维侧的 topic 名。

### 9.6.2 Event payload schema

> **粒度决策（2026-05-22 已定）：折衷 C —— 非 SSE per-request 聚合 / SSE per-frame**
>
> | 模式 | 触发条件 | 事件数 / request | 备注 |
> | --- | --- | --- | --- |
> | per-request 聚合 | 非 SSE 响应 + 4 类 capture_kind | 最多 4 个 | client_request / upstream_request / upstream_response / client_response 各一 |
> | per-frame | SSE 响应的 `upstream_response` + `client_response` | 100-1000+ | 每 SSE chunk 一个事件，按 `frame_seq` 单调 |
>
> SSE per-frame 模式新增 3 个字段（`frame_seq` / `is_final` / `stream_end_reason`，详见下表），用于消费方拼帧 + 流完整性诊断。
>
> **字段命名决策（2026-05-22 已定）：折衷 C —— master 命名为主体 + child 7 个消费方便利字段加入**：主体字段全部 snake_case + 准语义命名（`payload_storage` / `capture_kind` / `payload_inline` / 等）；额外加入 `method` / `path` / `url` / `status_code` / `provider_id` / `upstream_model` / `resolved_api_type` 7 个 omitempty 便利字段，让消费方分析 SQL 不必每次回 join `RequestEvent`。便利字段单事件 +200 B，与 payload 比可忽略。Child spec `§3.1` 已对应改写。

每条 `RawBodyEvent` 是一段 capture，payload 包含：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `event_id` | string (UUID v7) | 是 | event 全局唯一 id，消费方去重锚点 |
| `version` | string | 是 | 当前 `"v1"`（与其他事件 `version` 字段统一命名，禁止用 `schema_version`）；schema bump 走 §13.3 兼容规则 |
| `request_id` | string | 是 | 与 `RequestEvent.client_request_id` join key |
| `attempt_index` | int | 否 | upstream_* 类型时填，对应 `RequestEvent.decision.attempts[i]`；client_* 类型不填 |
| `capture_kind` | enum | 是 | `client_request` / `upstream_request` / `upstream_response` / `client_response` |
| `captured_at` | int64 (μs since epoch) | 是 | gateway 侧 capture 时点 |
| `payload_storage` | enum | 是 | `inline` / `external` —— inline 时 payload 在 event 内，external 时通过 `payload_uri` 取 |
| `payload_inline` | bytes (base64) | 条件 | `payload_storage=inline` 时必填，**单条上限 256 KB**（含 scrub 标记） |
| `payload_uri` | string | 条件 | `payload_storage=external` 时必填，形如 `s3://...` / `gs://...`，**gateway 不保证 URI 长期可达**（由消费方在 §9.7 reference 架构里负责存储） |
| `payload_size_bytes` | int64 | 是 | scrub **前**原始 size，便于消费方做容量统计 |
| `payload_sha256` | string (hex) | 是 | scrub **后**内容的 sha256，消费方去重 + 完整性校验 |
| `scrub_summary` | map | 是 | `{rule_name: hit_count}`，记录 §9.5.2 哪些 regex 命中过几次 |
| `headers` | map[string]string | 否 | capture 时的 HTTP headers，已经过 §9.5.1 denylist 过滤；保留为 `nil` 等价于"未捕获 headers"，不等于"无 headers" |
| `content_encoding` | string | 否 | 原始 `Content-Encoding`（如 `gzip`）；inline payload **已解压**，external payload 由消费方决定 |
| `content_type` | string | 否 | 原始 `Content-Type` |
| `truncated` | bool | 是 | 若原始 size > 256 KB 走 external，则 inline 字段为空 + truncated=true；同时 payload_uri 必填 |
| `frame_seq` | int | SSE per-frame 必填，非 SSE 不填 | SSE 流内帧顺序（从 0 开始，严格单调）。**只在 `upstream_response` / `client_response` 且 SSE 场景出现** |
| `is_final` | bool | SSE 末帧必填 true，非 SSE 隐含 true（可省略） | 标识"这是这次 capture_kind 的最后一个事件"。便于消费方 SQL `WHERE is_final = true` 拿末帧，比 `WHERE stream_end_reason IS NOT NULL` 索引友好。**派生字段例外**：本字段技术上可由 `stream_end_reason != ""` 推导，但保留为查询性能优化（见 §6.6.2 ttfb_us 同类例外） |
| `stream_end_reason` | enum | SSE 末帧必填，非 SSE 不填 | `done` / `disconnect` / `timeout` / `error` —— 流如何终止。中间帧 / 非 SSE 必须为空 |
| `method` | string | 否 | HTTP method，仅 request 侧 capture 填（`client_request` / `upstream_request`），response 侧不填。便利字段 |
| `path` | string | 否 | HTTP path，仅 request 侧 capture 填。便利字段 |
| `url` | string | 否 | 完整 URL（含 host），仅 `upstream_request` 填（让消费方知道实际打哪个 endpoint）。便利字段 |
| `status_code` | int | 否 | HTTP status，仅 response 侧 capture 填（`upstream_response` / `client_response`）。便利字段 |
| `provider_id` | string | 否 | 实际打的 provider（如 `openai` / `anthropic` / `gemini` / `zhipu`）。仅 `upstream_*` / `client_response` 填（routing 后已知）。便利字段 |
| `upstream_model` | string | 否 | 实际打的 upstream model（如 `gpt-4o` / `claude-3-7-sonnet`）。同上。便利字段 |
| `resolved_api_type` | string | 否 | binding api_type（如 `openai` / `glm` / `anthropic` / `openai_responses`），多 binding 场景区分。同上。便利字段 |

**便利字段说明**：上面 7 个 `method` / `path` / `url` / `status_code` / `provider_id` / `upstream_model` / `resolved_api_type` 是从 `RequestEvent` 拷贝的镜像字段（属于 §18.7 跨事件 mirror 字段范畴），目的是让消费方分析 SQL `WHERE provider_id = 'openai' AND status_code >= 500` 这类查询不必每次 join `RequestEvent`。redundancy 是有意为之，gateway emit 时一次性填好，**消费方禁止反过来从 `RawBodyEvent` 推断 `RequestEvent` 状态**（mirror 字段以 RequestEvent 为准）。

**禁止字段**（违反即 P0，参考 §9.5.3）：

- 任何 tenant / RBAC / SubjectLabels 字段
- 未脱敏的 Authorization / API key（必须经 §9.5.1 / 9.5.2 处理）
- 派生字段（如 `is_sensitive`、`content_summary`——这些由消费方计算）

### 9.6.3 投递保证

| 维度 | 保证 |
| --- | --- |
| **at-least-once** | gateway 保证不丢；消费方**必须按 `event_id` 去重** |
| **同 request_id 内顺序** | 同 partition 内（即同 request_id 内）按 `captured_at` 单调，但 **不严格** —— 网络重试可能乱序，消费方应按 `captured_at` 排序后再消费 |
| **SSE per-frame 顺序** | `frame_seq` 在 gateway 侧严格单调（从 0 开始）；消费方按 `(request_id, capture_kind, attempt_index, frame_seq)` 排序拼帧，**不依赖 captured_at**（避免乱序） |
| **流完整性诊断** | 消费方读末帧 `is_final=true` 即知流是否完整 emit；若末帧未到达（按 frame_seq 序列存在 gap 或缺末帧），消费方应据 `stream_end_reason` 或缺失现象判断 disconnect / drop |
| **跨 request 顺序** | **不保证**。两个 request 的 capture event 跨 partition 时序由 Kafka 决定 |
| **dual-emit 期** | 走 §12.5（参考事件系统主迁移流程） |

### 9.6.4 与 `RequestEvent.raw_body_refs` 的关系

`RawBodyEvent` 是大内容流，`RequestEvent.raw_body_refs` 是主账本里的**引用列表**。每条 raw_body_refs 元素 schema：

```json
{
  "capture_kind": "upstream_response",
  "attempt_index": 0,
  "event_id": "<uuid>",
  "payload_sha256": "<hex>",
  "payload_size_bytes": 123456,
  "truncated": false
}
```

**join 锚点**：消费方按 `RequestEvent.client_request_id + raw_body_refs[].event_id` 二级 join，不能只用 request_id（因为一个 request 可有 N 条 capture，attempt fallback 会产生多条 upstream_*）。

### 9.6.5 失败兜底

走 §11.5.3 同一张表：

| 失败模式 | 现行行为 |
| --- | --- |
| ring buffer 满 | `RawBodyEvent` 优先级**低于** ErrorEvent / OpsEvent；先 drop raw body，保留 RequestEvent 的 raw_body_refs 但标 `event_id=<dropped-by-overflow>` 让消费方可观测 |
| Kafka 不可达 | 走 reliability doc 的 outbox WAL；raw body 单条上限 256 KB inline，超过走 external `payload_uri` 不进 Kafka payload |
| external 存储不可达 | gateway 仍发 event，但 `payload_uri` 字段标 `failed:<reason>`；消费方据此报警 |

### 9.6.6 capacity 接口

gateway 对 `RawBodyEvent` 的发送频率必须遵守：

- prod 总抽样率 ≤ 0.1%（见 §9.5.4）
- **非 SSE 请求**：单 request_id 最多产生 4 条 capture event（四类 capture_kind 各一）
- **SSE 请求**：`client_request` / `upstream_request` 仍各 1 条；`upstream_response` / `client_response` 按 SSE 帧数 emit（典型 50-1000 帧/流）
- attempt fallback 时 upstream_* 可重复，按 `attempt_index` 区分；非 SSE 仍是 per-attempt 1 条，SSE 仍按帧

事件量估算（基于 §9.6.7.3 p95 修正）：

| 流量场景 | 事件数 / request | 带宽估算（1000 QPS × 0.1% 抽样） |
| --- | --- | --- |
| 非 SSE | 4 | ~200 KB/s |
| SSE（典型 long context） | 200-500（client_req + upstream_req + ~100-250 帧 upstream_resp + ~100-250 帧 client_resp） | ~800 KB/s（事件多但每帧小，单帧几百 B） |
| 混合（生产典型 60% SSE / 40% 非 SSE） | 加权 ~120-300 | **~600-900 KB/s 峰值** |

> **注**：详细分布与 p95 假设见 §9.6.7.3；生产 telemetry 接入后须重估。**SSE 比例越高，事件数越多但单事件越小**——总带宽和 per-request 聚合相近，但 PG / consumer 端行数差异巨大（见 §9.7.7）。

---

### 9.6.7 大请求专项 size 边界

本节填补 §9.6.2 / §9.6.6 中 size 维度的剩余洞。长 context 模型（Claude 200K / GPT-4 128K / Gemini 1M）下单次请求 prompt + response 可达 MB 级，朴素 inline / 平均估算路径会失真。

#### 9.6.7.1 三段式 size 处理（单 capture 独立决策）

| 单 capture 原始 size | 走向 | 是否完整保留 | event 字段表现 |
| --- | --- | --- | --- |
| 0 – 256 KB | inline | ✓ 完整 | `payload_inline=base64(body)`, `payload_uri=""`, `truncated=false` |
| 256 KB – 10 MB | external | ✓ 完整 | `payload_inline=nil`, `payload_uri="s3://..."`, `truncated=false` |
| > 10 MB | external + 截断 | ✗ 截断到 10 MB | `payload_inline=nil`, `payload_uri="s3://..."`, `truncated=true` |

**关键 invariants**：

- `payload_size_bytes` 字段（见 §9.6.2）**始终记录 scrub/truncate 前的真实原始 size**，与 `truncated` 字段配合让消费方知道"真实大小是多少 / 实际拿到多少"
- 同 request 4 类 capture 独立判断 inline/external/truncated，不聚合 — prompt 大但 response 小（或反之）的真实分布需要独立处理
- **为何 10 MB 上限**：Claude 200K context prompt ≈ 1 MB，长 response 流式累积 ~2-3 MB，10 MB 给 3x headroom 同时不让单条 capture 吃满 Kafka topic 月度配额。> 10 MB 的请求通常偏离正常 chat 用法，截断不损失合理诊断价值

#### 9.6.7.2 Event 总 size 上限（对接 Kafka 单 message 1 MB 默认上限）

`payload_inline` 256 KB 是 **payload 自身上限**，event total size 还要叠加：

| 部分 | 典型 size |
| --- | --- |
| payload_inline (上限) | 256 KB |
| headers（经 §9.5.1 denylist 后保留） | ≤ 4 KB |
| scrub_summary + 元数据 | < 1 KB |
| **event total 软上限** | **~512 KB**（留 2x headroom 给 Kafka 1 MB 默认 message 上限） |

实现侧 invariant：event total > 512 KB 时强制走 external，即使 `payload_inline` 本身 < 256 KB（罕见，几乎不触发）。

#### 9.6.7.3 容量预算修正（按 p95 而非 mean）

§9.6.6 的 ~50 KB 平均估算来自经验值，**非生产 telemetry**。生产真实分布预计：

| 场景 | p50 | p95 | p99 |
| --- | --- | --- | --- |
| 简单 chat (≤ 1k tokens prompt) | ~5 KB | ~20 KB | ~50 KB |
| 长 context (10k+ tokens) | ~50 KB | ~200 KB | ~1 MB |
| 长 response (流式 8k+ output) | ~30 KB | ~150 KB | ~800 KB |

**容量上限应按 p95 而非 mean 估算**：1000 QPS × 0.1% 抽样 × 4 capture × ~200 KB (p95 混合) ≈ **800 KB/s 峰值带宽预算**，约 §9.6.6 朴素估算的 4x。

正式 telemetry 接入前，**该数字 (~800 KB/s) 为权威预算上限**；接入后按真实分布替换。

#### 9.6.7.4 抽样歧视风险与缓解

朴素 0.1% 全局抽样让大请求与小请求按相同概率命中，但单次命中容量消耗差 100x（5 KB vs 1 MB）。可选缓解方案：

| 方案 | 策略 | 实施复杂度 | 何时启用 |
| --- | --- | --- | --- |
| **A**（默认） | size > 1 MB 的 capture 额外降抽样率 10x（命中后再 dice 0.1，即整体 0.01%） | 低 | 默认 ship |
| **B** | size-weighted sampling — 命中概率反比于 size，等价于按字节量均匀分布 | 中（需配额跟踪 + 状态） | 若 A 仍导致 p99 占带宽 > 50% |
| **C** | size > 10 MB deterministic skip，不计入抽样池 | 已在 §9.6.7.1 强制截断 | 总是生效 |

**当前默认走 A + C 组合**。切到 B 由 `docs/2026-05-20-capacity-bottlenecks.md` 监测信号触发，不在本文档决定。

#### 9.6.7.5 主请求性能 invariant（强制 P0）

raw body capture 是 **best-effort，绝对不阻塞主请求**：

- capture **必须**由独立 goroutine 异步执行；从 `RequestContext` 持有的 buffer reference 拷贝后处理，不在请求关键路径上同步序列化 / 上传
- capture goroutine 的失败 / panic / OOM **不允许**传播到主 request 链
- ring buffer 满时直接 drop（§9.6.5），**禁止**对主请求 backpressure
- capture 路径任何 sync I/O（external 对象存储上传）走独立的 timeout + circuit breaker，与主请求 / Kafka producer 资源池分离

违反此 invariant = P0 bug（gateway 不可因 observability 路径降级核心 SLO）。

#### 9.6.7.6 Schema bump 的 size 影响

`RawBodyEvent` 是新事件，**无 dual-emit 期**（没有 v0 退役要兼容）。但 schema v1 → v2 时按 §12.5 走 dual-emit：

- dual-emit 期 raw body 事件量翻倍，**带宽预算同步翻倍**（§9.6.7.3 的 ~800 KB/s → ~1.6 MB/s）
- v2 bump 前需先评估实际容量水位能否吃下翻倍；不能则切到 §9.6.7.4 方案 B 后再 bump

### 9.6.7.7 多媒体支持与适配评估

本节回答："网关后续支持图片 / 音频 / 视频接口后，RawBodyEvent 采集 / 发送 / 存储方案是否撑得住"。

#### 9.6.7.7.1 当前网关入站最大请求体 = 10 MB（硬上限）

| 项 | 当前值 | 来源 |
| --- | --- | --- |
| `Platform.MaxBodySize` | **10485760 字节 (10 MB)** | `config/gateway.yaml:97`, `internal/infra/config.go:302/501` |
| 强制点 | `http.MaxBytesReader` | `internal/ingress/middleware.go:75` (`BodySizeMiddleware`, `server.go:332`) |
| 是否动态可调 | ✓ | `Platform.MaxBodySize` 走 publisher 推送热更新（`runtime/config_subscriber.go`） |

**§9.6.7.1 external cap 10 MB 与此对齐**。任意时刻 external cap **必须 ≥ `Platform.MaxBodySize`**，否则合法请求会被 RawBody capture 截断造成不完整数据。这是 invariant，必须在 publisher 上调 MaxBodySize 时同步上调 external cap。

#### 9.6.7.7.2 当前各模态的协议支持与适配状态

按"入站协议 / decoder / capability / convert / RawBody 是否覆盖"五维评估：

| 模态 | 入站 endpoint | 已实施? | Capability 声明 | RawBody 是否覆盖 | 备注 |
| --- | --- | --- | --- | --- | --- |
| 文本 chat | `/v1/chat/completions` `/v1/messages` `/v1beta/models/.../generateContent` | ✓ | `CapabilityChat` | ✓ 完整 | p50 ~5 KB |
| 视觉（图片输入） | 同上（在 chat body 内嵌 `image_url` / `source.data` / `inline_data`） | ✓ | `CapabilityVision`（`internal/model/capability.go:11`） | ✓ 但**受 10 MB 限**（单图 base64 ~3-30 MB，多图叠加易爆） | `HasVision` 字段已识别（`request_context.go` / events）；路由 `policy_filter.go:340` 已会按 vision capability 选 provider |
| 图片生成（response 含图） | `/v1/images/generations` 等 | **✗ 未实施** | (无声明) | N/A | image gen endpoint 未在 ingress / decoder_registry 注册 |
| 音频转录 | `/v1/audio/transcriptions` (Whisper) | **✗ 未实施** | (无声明) | N/A | 入站 multipart/form-data 处理路径未实施 |
| 音频 TTS | `/v1/audio/speech` | **✗ 未实施** | (无声明) | N/A | binary response 处理路径未实施 |
| Reranker | `/v1/rerank` | **△ 路由注册但 dispatch 未打通** | (路由层识别) | N/A（rerank body 体量小，与多媒体无关） | 见独立 wiring gap 文档 |
| 视频理解 | Gemini 2.0 video input | **✗ 未实施** | (无声明) | N/A | 单视频可达 100+ MB，远超 10 MB MaxBodySize |
| Streaming response（SSE） | 所有 chat endpoint | ✓ | — | ✓（按 attempt 累积 capture，见 §9.6.3 顺序保证） | SSE 累积 response 体量可达 MB 级（长 output） |

**结论**：当前网关支持的多媒体只有 vision 一种,且已经被 10 MB 上限卡住(多图 vision 场景实际不可用,客户端必须自己缩图)。其他多媒体协议（image gen / audio / video）**都没实施**,因此 RawBody 当前不需要为它们设计。

#### 9.6.7.7.3 vision 场景下 RawBody 当前承受能力

| 场景 | 估算 size | RawBody 当前能覆盖? |
| --- | --- | --- |
| 单图 vision（512×512 PNG，base64） | ~1-3 MB | ✓ 走 external |
| 单图 vision（1024×1024 PNG，base64） | ~5-10 MB | ⚠️ 接近 10 MB 上限 |
| 多图 vision（4 张 1024×1024） | ~20-40 MB | ✗ 超 MaxBodySize，请求本身被拒 |
| Streaming response 累积（长 output） | ~0.5-5 MB | ✓ 走 external（按 chunk 累积后 capture） |

实际上 vision 多图场景在网关层就被拒了,所以 RawBody 不需要承担超 10 MB 的负担。如果未来 MaxBodySize 上调,RawBody external cap 必须同步上调,见 §9.6.7.7.4 ratchet path。

#### 9.6.7.7.4 多媒体协议上线的 ratchet path

未来支持 image gen / Whisper / Gemini video 需按依赖顺序 ratchet,**乱序会导致 RawBody 截断或 Kafka 容量爆**:

| Step | 行动 | 触发条件 | Owner |
| --- | --- | --- | --- |
| 1 | 评估目标协议的真实 size 分布,定 `MaxBodySize` 新值 | 接到新协议需求 | platform 团队 |
| 2 | publisher 把 `PlatformConfig.MaxBodySize` 推到新值 | Step 1 完成 | publisher |
| 3 | **同时**把 §9.6.7.1 external cap ≥ 新 MaxBodySize（默认 2x headroom） | 与 Step 2 同 PR | gateway |
| 4 | 重估 §9.6.7.3 容量预算（QPS × 抽样 × 新 size × 4 capture） | Step 3 完成 | gateway + 消费方 |
| 5 | 重估抽样率：若新 size 超 1 MB，强制走 §9.6.7.4 方案 A 或 B；若超 50 MB，方案 B 必选 | Step 4 完成 | gateway |
| 6 | Kafka topic `gw.raw_body` partition / retention 重估 | Step 4 完成 | 消费方运维 |
| 7 | 对象存储桶预算重估，必要时上调 S3 lifecycle policy 阈值 | Step 4 完成 | 消费方运维 |
| 8 | 视频专项（> 50 MB）：考虑 file-handle 模式 — gateway 不在 RawBodyEvent payload 里带视频体，只带 URL + 元信息；视频体走独立 video storage pipeline | 仅 video 协议 | gateway + 消费方（**当前 §9.6 不支持**，需要专项设计） |

#### 9.6.7.7.5 多媒体在 §9.6.2 schema 中的新增字段

为了让消费方能按媒体类型分桶 / 索引 / 应用不同压缩策略,§9.6.2 schema 表新增两个字段:

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `media_kind` | enum | 是 | `text` / `image` / `audio` / `video` / `mixed` —— gateway 在 capture 时根据 `content_type` + 入站 capability 判定。`mixed` 表示同一 request 内含多模态（如 vision chat=text+image） |
| `media_parts` | int | 否 | multipart 时部件数；text 时省略；`mixed` 时填总部件数（如 vision 4 图填 4） |

`media_kind=video` 时:gateway 在 RawBody emit 路径直接 reject(写 OpsEvent `raw_body_video_unsupported`),不入 RawBodyEvent,直到 §9.6.7.7.4 Step 8 完成。

---

## 9.7 消费方存储方案（规范）

> **范围**：本节是 gateway + 消费方两端**共同承认的存储规范**（用户 2026-05-22 决策从 reference-only 上调为 spec-level，因消费方也是自家团队）。覆盖：对象存储 / 元数据库 / Ingest Worker / TTL / 归档 / 监控；**不覆盖**：取回 API 实现（§9.7.9 注明 scope out）、数据分析 / 报表（业务面，scope out）。
>
> 不同于 §9.5-§9.6（gateway 单方面规范），本节是 **cross-repo contract**。修改本节须 gateway / 消费方两边 reviewer 同时通过。

### 9.7.1 存储架构

```
   Kafka: gw.raw_body  ────▶  Ingest Worker (consumer 仓 binary)
                                          │
                          ┌───────────────┴───────────────┐
                          │                               │
                          ▼                               ▼
              ┌────────────────────┐         ┌─────────────────────┐
              │  S3 (Object Store) │         │  PostgreSQL (Meta)  │
              │                    │         │                     │
              │ inline body 不进   │         │ raw_body_events 表  │
              │ S3,只写 PG BYTEA  │         │ (见 §9.7.4 schema)  │
              │ external body 写   │         │                     │
              │ S3,PG 只存 URI    │         │ 去重 PK = event_id  │
              │                    │         │ 索引见 §9.7.5       │
              │ SSE-KMS 加密       │         │ 月分区 + TTL drop   │
              │ gzip text 类       │         │                     │
              │ lifecycle 见 9.7.6 │         │                     │
              └────────────────────┘         └─────────────────────┘
```

**关键路径决策**：

- **inline payload 落 PG BYTEA，不进 S3**：避免每条 raw body 都两次 IO（S3 PUT + PG INSERT）；small payload 直接落 PG 性能更好
- **external payload 落 S3，PG 只存 URI**：大对象走对象存储，PG 元数据轻量
- **单事务**：Ingest worker 写 PG 元数据是 single transaction；S3 PUT 在事务前完成（external 路径）

### 9.7.2 Ingest Worker

| 项 | 规范 |
| --- | --- |
| 语言 | Go（与 gateway 同栈，复用 schema struct from `internal/model`） |
| 部署 | 与 gateway 同 region 同 VPC（降 Kafka egress 成本 + RTT） |
| 实例数 | 按 Kafka partition 数等比；partition 数 ≥ 实例数 × 2（留 rebalance 空间） |
| 并发 | 每 partition 单消费者（保 partition 内顺序）；整体水平扩展靠 partition 数 |

主流程（伪代码）：

```go
for msg := range kafka.Consume("gw.raw_body") {
    event := decode(msg.Value)

    // 1. 去重(查 PG;命中即跳过)
    if exists, _ := pg.QueryRow("SELECT 1 FROM raw_body_events WHERE event_id = $1", event.EventID); exists {
        msg.Ack()
        continue
    }

    // 2. SHA256 二次校验(防 Kafka payload 损坏)
    if event.PayloadStorage == "external" {
        body := s3.Download(event.PayloadURI)
        if sha256(body) != event.PayloadSHA256 {
            ops.Emit("raw_body_sha256_mismatch", event.EventID)  // 不入库,等 alert
            msg.Ack()  // ack 防止无限重试
            continue
        }
    }

    // 3. 写 PG 元数据(single transaction)
    pg.Exec("INSERT INTO raw_body_events (...) VALUES (...)", event)

    msg.Ack()
}
```

失败 retry：Kafka offset 不前推，无限重试 + 指数 backoff；3 次重试后进 DLQ（`gw.raw_body.dlq` topic），走 OpsEvent 报警。

### 9.7.3 对象存储（S3）规范

| 项 | 值 |
| --- | --- |
| Bucket 命名 | `gw-raw-body-{env}` (env = prod / staging / dev) |
| Object key | `{yyyy}/{mm}/{dd}/{request_id}/{capture_kind}-{attempt_index}-{sha256[:8]}{ext}` |
| 压缩 | `media_kind=text` → gzip；其他媒体类型 → 原样（已压缩格式如 JPEG / PNG / MP3 等） |
| 加密 | SSE-KMS（每 env 独立 KMS key） |
| 访问权限 | Ingest Worker IRSA write-only；取回 API 服务 IRSA read-only |
| Bucket policy | 禁止 public ACL；禁止跨账户访问 |
| 跨 region 灾备 | Standard 类对象开 Cross-Region Replication（至少 1 副本） |

### 9.7.4 PostgreSQL 元数据 schema

```sql
CREATE TABLE raw_body_events (
    -- 主键 / 去重
    event_id            UUID PRIMARY KEY,             -- 来自 §9.6.2

    -- 业务 join key
    request_id          VARCHAR(128) NOT NULL,
    capture_kind        VARCHAR(32)  NOT NULL,        -- client_request / upstream_request / upstream_response / client_response
    attempt_index       INT,                          -- upstream_* 时非空
    captured_at         TIMESTAMPTZ  NOT NULL,

    -- payload location
    payload_storage     VARCHAR(16)  NOT NULL,        -- "inline" / "external"
    payload_inline      BYTEA,                        -- inline 时非空, external 时 NULL
    payload_uri         TEXT,                         -- external 时非空
    payload_size_bytes  BIGINT       NOT NULL,        -- 原始 size (truncate 前)
    payload_sha256      CHAR(64)     NOT NULL,        -- hex, 256 bit
    truncated           BOOLEAN      NOT NULL DEFAULT FALSE,

    -- 媒体 + 元数据 (§9.6.7.7.5)
    media_kind          VARCHAR(16)  NOT NULL DEFAULT 'text',  -- text / image / audio / video / mixed
    media_parts         INT          NOT NULL DEFAULT 1,
    content_type        VARCHAR(128),
    content_encoding    VARCHAR(32),
    headers             JSONB,
    scrub_summary       JSONB        NOT NULL DEFAULT '{}'::jsonb,

    -- SSE per-frame 字段 (§9.6.2 / 决策 1 折衷 C)
    frame_seq           INT,                                 -- SSE per-frame 才填,非 SSE NULL
    is_final            BOOLEAN      NOT NULL DEFAULT TRUE,  -- SSE 末帧 = true / 中间帧 = false / 非 SSE = true
    stream_end_reason   VARCHAR(16),                         -- done / disconnect / timeout / error,只末帧非空

    -- 消费方便利字段 (§9.6.2 / 决策 2 折衷 C,RequestEvent mirror,免 join)
    method              VARCHAR(8),                          -- HTTP method,仅 request 侧 capture 填
    path                TEXT,                                -- HTTP path,仅 request 侧填
    url                 TEXT,                                -- 完整 URL,仅 upstream_request 填
    status_code         INT,                                 -- HTTP status,仅 response 侧填
    provider_id         VARCHAR(64),                         -- openai / anthropic / gemini / ...
    upstream_model      VARCHAR(128),
    resolved_api_type   VARCHAR(32),                         -- openai / glm / anthropic / openai_responses

    -- ingest 元数据
    ingested_at         TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    version             VARCHAR(8)   NOT NULL DEFAULT 'v1'  -- 与 events.go 其他事件 version 字段统一
) PARTITION BY RANGE (captured_at);

-- 每月一个分区,name 模式 raw_body_events_YYYYMM
CREATE TABLE raw_body_events_202605 PARTITION OF raw_body_events
  FOR VALUES FROM ('2026-05-01') TO ('2026-06-01');

CREATE TABLE raw_body_events_202606 PARTITION OF raw_body_events
  FOR VALUES FROM ('2026-06-01') TO ('2026-07-01');
-- ... 后续月份预创建,避免 ingest worker 撞分区缺失
```

### 9.7.5 索引（查询模式驱动）

| 索引 | 列 | 查询用途 |
| --- | --- | --- |
| PK | `event_id` | 去重 + 取回 (by event_id) |
| `idx_request_id_captured_at` | `(request_id, captured_at DESC)` | 取回 by request_id，按时间倒序拿四类 capture |
| `idx_captured_at` | `captured_at` | TTL 扫描 / 分区 prune（自动由 PG 利用分区键完成，索引兜底） |
| `idx_sha256` | `payload_sha256` | 完整性二次校验 + 跨 event 去重（**不强制 UNIQUE**，避免 ingest 阻塞，定期跑 dedup 报告） |
| `idx_capture_kind_captured_at` | `(capture_kind, captured_at DESC)` | 按 capture 类型分桶（可选，看后续分析需求） |

**不建索引的列**：`media_kind` / `truncated` / `content_type`（基数低，bitmap scan 即可）。

### 9.7.6 Lifecycle / 归档 / TTL

**PG 元数据**：

- 保留 **90 天**（可调，跟随业务合规要求）
- 每月用 `DETACH PARTITION` + `DROP TABLE` 处理过期分区，避免 row-by-row DELETE 引发的 VACUUM 压力
- 合规右遗忘（如 GDPR）：走单 request_id `DELETE WHERE request_id = $1`（走 `idx_request_id_captured_at`），后置物理删 S3 对象（异步 SQS 队列）

**S3 对象 lifecycle policy**（消费方 IaC 模板）：

| 阶段 | 类别 | 进入时间 | 备注 |
| --- | --- | --- | --- |
| Standard | hot | 0-7 天 | 实时读取场景 |
| Standard-IA | warm | 7-30 天 | 取回延迟略增 |
| Glacier Instant Retrieval | cold | 30-90 天 | 排障回溯 |
| Glacier Deep Archive | archive | 90-365 天 | 合规留存 |
| 永久删除 | — | > 365 天 | PG 分区同步删除 |

**PG 分区删除 → S3 同步删除**：走异步 SQS，延迟 ≤ 1 天即可（消费方实现）。

### 9.7.7 容量预估

基于 §9.6.7.3 的 ~800 KB/s 峰值带宽：

| 项 | 估算 |
| --- | --- |
| PG 元数据 row size（不含 inline） | ~500 B |
| PG 单日峰值 row 数 | 1000 QPS × 0.1% 抽样 × 4 capture × 86400 s ≈ **346 K rows/day** |
| PG 元数据 storage（不含 inline） | 346 K × 500 B ≈ **170 MB/day** |
| PG **inline payload** storage（若 25% inline，各 ~16 KB） | 346 K × 25% × 16 KB ≈ **1.4 GB/day** |
| S3 storage（external 75%，平均 ~200 KB p95） | 346 K × 75% × 200 KB ≈ **52 GB/day** |
| **90 天总量** | PG: ~140 GB（元数据 ~15 GB + inline ~125 GB）；S3: ~5 TB（Standard + IA）；Glacier 比例视生命周期 |

> **容量优化建议**：基于此预估，**§9.6.7.1 的 inline 上限 256 KB 偏大**——若 25% payload 走 inline 平均 16 KB，PG 90 天 ~125 GB 是可接受的；但若 inline 平均 256 KB，PG 90 天 ~2 TB 会撑爆。
>
> **强烈建议**：对消费方场景把 §9.6.7.1 的 inline 上限**从 256 KB 收紧到 16 KB**，把绝大多数 payload 推到 S3。这是 §9.6.7.1 通用规范上的**消费方场景特化调整**，gateway 应同步把 `inline_cap` 改为配置项。

### 9.7.8 监控信号（必须发，缺一即 ingest 不达 SLO）

Ingest Worker 必须发以下 OpsEvent / Prometheus metric：

| 信号 | 阈值 | 严重度 | 备注 |
| --- | --- | --- | --- |
| Kafka consumer lag > 1 min | 持续 5 min | warn | 容量预警 |
| Kafka consumer lag > 10 min | 持续 5 min | critical | 入库已经积压 |
| S3 download fail rate > 1% | 持续 5 min | critical | 网络 / IAM 异常 |
| **SHA256 mismatch rate > 0.01%** | 任意 | **critical** | **数据完整性 — 不能延误** |
| PG 写入 latency p99 > 100 ms | 持续 5 min | warn | DB 容量预警 |
| PG 分区即将满（剩 < 7 天 partition unconfigured） | 任意 | warn | 防 ingest 撞缺失分区 |
| DLQ topic 消息数 > 0 | 任意 | warn | 失败重试已转 DLQ |

### 9.7.9 取回 API（scope out）

取回 / 分析 / 报表设计**不在本规范范围**（用户 2026-05-22 决策："另说，先把数据存下去"）。

消费方仓库需另开 doc 设计取回 / 分析 / 排障 / 客户争议回溯 API。本规范只保证两点：

1. **数据完整可被 retrieve**：event_id 唯一，sha256 校验过，S3 + PG 一致
2. **基础索引就绪**：§9.7.5 的索引让 by-request_id 和 by-event_id 的取回查询不需要全表扫描

后续取回 API 应**只依赖** §9.7.4 的 schema + §9.7.5 的索引，不需要再补任何 gateway 侧改动。

### 9.7.10 与 gateway 边界的反向约束

消费方实现时若发现需要 gateway 额外字段，应走以下路径，**不要绕过**：

1. 在消费方仓库提 issue 说明 "gateway 现行 schema 缺什么字段、做什么决策需要它"
2. 经 gateway side review 后，按 §1.2 CHILD-SPEC 流程在 child doc 里加字段说明
3. 走 §12 dual-emit 窗口 ratchet 上线
4. **禁止**消费方从其他事件流（如 RequestEvent）反推 raw body 字段——这等于复活"消费方反推 gateway 内部状态"反模式

---

## 10. 字段归属规则

## 10.1 总规则

新增字段必须先判断主语，再判断消费需求。

判断顺序：

1. 它是在描述 request 吗？
2. 它是在描述 billing / token / settlement 吗？
3. 它是在描述平台状态吗？
4. 它是在描述大内容捕获吗？

---

## 10.2 必须进入 `RequestEvent` 的字段类型

以下字段类型默认必须优先进入 `RequestEvent`：

- 请求归属信息
- 请求属性
- 路由结果
- fallback / reroute / exhaustion
- 上游尝试链
- request 失败详情
- request 级 alert
- trace
- raw body refs

---

## 10.3 只能进入 `UsageEvent` 的字段类型

以下字段类型默认只应进入 `UsageEvent`：

- token 计量主字段
- token source
- vendor token breakdown
- vendor usage metadata
- settlement 对 billing 真正需要的字段

---

## 10.4 只能进入 `OpsEvent` 的字段类型

以下字段类型默认只应进入 `OpsEvent`：

- kill switch 切换
- platform mode 切换
- config sync 平台故障
- provider 整体降级
- 后台 worker 状态变化
- sink/backpressure 平台信号

---

## 10.5 只能进入 `RawBodyEvent` 的字段类型

以下字段类型默认只应进入 `RawBodyEvent`：

- request body 原文
- upstream request body 原文
- upstream response body 原文
- client response body 原文
- scrub 后原始内容 payload

---

## 10.6 明确禁止重复镜像的字段

以下字段默认禁止因为“消费方便”而继续多处镜像：

- request 失败原因同时新增到多个 request 事件
- attempts 同时维护在多个 request 主事件
- 过程步骤同时维护在多个 request 主事件
- last-attempt 诊断字段在 error 顶层和 attempts[] 双写扩张

原则：

- 优先统一在 `RequestEvent` 中表达
- 确需投影时，只在消费链或兼容层做

---

## 11. 发送链路设计

## 11.1 request 热路径原则

request 热路径只做事实记录，不做多套 request 事件散发。

允许的动作：

- 记录 decision
- 记录 attempt
- 记录 alert
- 记录 trace
- 记录 raw body ref 元数据

这些事实统一进入 `RequestContext`。

---

## 11.2 request 结束时的发送原则

request 结束时，只发：

1. `RequestEvent`
2. `UsageEvent`（存在 usage fact 时）

不再由 request 主链直接维护：

- `ErrorEvent`
- `ProcessEvent`

---

## 11.3 平台后台路径原则

后台路径、平台控制面、运维状态机等无 request 主体流程，独立发：

- `OpsEvent`

---

## 11.4 raw capture 路径原则

原始内容采集路径独立发：

- `RawBodyEvent`

并将引用同步累积为：

- `RequestEvent.raw_body_refs`

---

## 11.5 投递可靠性（对接 2026-05-14-reliability）

本文档不重新定义可靠性架构，只声明**事件 schema 与可靠性层的接口**。详细 Kafka 拓扑 / outbox / WAL 见 [docs/2026-05-14-gateway-event-reliability-and-dr-design.md](./2026-05-14-gateway-event-reliability-and-dr-design.md)。

### 11.5.1 本地内存层（已实现）

- `internal/observe/emitter.go::BufferedEmitter` ring buffer + 异步 goroutine
- buffer 满时 fallback 到 `inner.EmitUsage()` 同步写，**数据不丢**
- `DroppedCount()` 暴露溢出计数；**critical event（ErrorEvent / OpsEvent）走独立 overflow channel**（commit 6028754），不与 UsageEvent 抢容量
- 后台任务（janitor / prober）走 leader election（commit 43bcb5d），避免多实例重复发事件

### 11.5.2 Kafka 层（child of reliability doc）

本文档对 Kafka 层的要求：

- 每类事件独立 topic（`gateway.usage` / `gateway.request` / `gateway.error` / `gateway.ops` / `gw.raw_body`）
- schema 字段新增遵循 `omitempty` 规则（见 §13 schema evolution），消费方按 best-effort 解析
- 删字段必须经 §12 退役流程（deprecated_in → removed_in 跨 2 个 release）

### 11.5.3 失败模式与 SLO

| 失败模式 | 现行兜底 | 数据丢失风险 | SLO 目标 |
| --- | --- | --- | --- |
| ring buffer 满 | sync write fallback | 无 | drop 率 < 0.01% |
| Kafka 不可达 | outbox WAL（reliability doc） | 无（回放） | RTO < 5min |
| outbox 磁盘满 | 退化为 critical-only 模式 | 非 critical 事件丢失 | 容量预警 < 80% |
| 消费方挂掉 | Kafka 保留窗口 | 无（回放窗口内） | 保留期 ≥ 7 天 |

---

## 12. 迁移方案

## 12.1 Phase 1：冻结 `ErrorEvent` / `ProcessEvent`

目标：

- 停止历史模型继续扩张

动作：

- 停止为 `ErrorEvent` 新增 request 事实字段
- 停止为 `ProcessEvent` 新增 request 过程字段
- 所有新增 request 字段只优先进入 `RequestEvent`
- 所有新增平台字段只优先进入 `OpsEvent`

---

## 12.2 Phase 2：补齐 `RequestEvent`

目标：

- 让 `RequestEvent` 足以完全承担 request canonical fact

建议补齐：

- `raw_body_refs`
- `outcome.exit_point`
- `request.resolved_api_type`
- `request.upstream_protocol`

---

## 12.3 Phase 3：收敛主链发送

目标：

- request 主链只保留最少、最稳定的事件输出

终态：

- 必发 `RequestEvent`
- 按 usage fact 发 `UsageEvent`
- 不再主链直接发 `ErrorEvent`
- 不再主链维护独立 `ProcessEvent`

---

## 12.4 Phase 4A：无外部依赖时直接退役

若确认当前不存在外部 consumer 依赖以下旧流：

- `error_events`
- `process_events`

则不需要引入双写或兼容窗口，可以直接退役旧模型。

直接退役的含义是：

- 停止 request 主链发送 `ErrorEvent`
- 删除 `ProcessEvent` 主链语义
- 删除对应 schema / builder / topic 主链生产
- 删除 emitter routing 中对应的 request 主链分支

适用条件：

- `RequestEvent` 已补齐承担旧职责所需字段
- 控制面、告警、报表、离线任务没有继续依赖旧 topic/schema
- 仓库内测试契约已同步切到 `RequestEvent`

---

## 12.5 Phase 4B：存在外部依赖时兼容迁移

若仍有消费者依赖：

- `error_events`
- `process_events`

则迁移期内允许保留兼容流，但这些兼容流必须被定义为：

- 从 `RequestEvent` 派生的兼容视图

而不是 gateway 内继续维护第二套 request 主事实模型。

兼容迁移期的目标不是长期双写，而是：

- 给旧 consumer 一个迁移窗口
- 避免 request 主链继续扩张旧模型
- 确保所有新字段只进入 `RequestEvent`

---

## 12.6 Phase 5：删除兼容层并完成退役

在存在兼容迁移的情况下，最终删除：

- `ErrorEvent` schema / builder / topic 主链生产
- `ProcessEvent` schema / builder / topic 主链生产
- 对应 emitter routing 中的主链 request 语义
- 兼容派生流本身

删除前提：

- 兼容期完成
- 主模型已补齐
- 依赖方迁移完成
- 文档与测试契约不再将旧模型视为正式主事件

---

## 13. 兼容策略

## 13.1 `error_events` 兼容策略

- 迁移期允许保留
- 但必须明确其来源是 `RequestEvent.error` 投影
- 不再作为 request 真相源

## 13.2 `process_events` 兼容策略

- 迁移期允许保留
- 但必须明确其来源是 `RequestEvent.decision.steps` / `decision.attempts` 投影
- 不再作为 request 真相源

## 13.3 schema 演进兼容规则（对外接口契约，强制）

事件 schema 是**对外接口**——任何字段级改动都会影响所有下游消费方（计费 / 监控 / raw body 入库 / 分析）。本节明文化字段级改动的兼容规则，**违反即视为破坏对外契约**。

### 13.3.1 版本号语义

每个事件类型有独立的 `version` 字段（`"v1"` / `"v2"` 字符串），分 MAJOR / MINOR 两类 bump：

- **MINOR bump**（`v1` → `v1.1` 或就地不 bump）：纯添加 `omitempty` 字段、添加新 map key、添加新 enum 值——old consumer 反序列化时只需忽略未知字段即可，**不需要切版本**
- **MAJOR bump**（`v1` → `v2`）：rename / 类型变更 / 删字段 / 改语义 / 删 enum 值——old consumer 解析会出错，**必须 dual-emit + 消费方迁移信号**

各事件当前版本：

| 事件 | 当前 version | 起始原因 |
| --- | --- | --- |
| `UsageEvent` | `v2` | BUG-16（2026-05-21）collapse 6 个 cache/reasoning/audio 字段进 `token_extras`，无 dual-emit → 直接 MAJOR bump |
| `RequestEvent` | `v1` | 无 wire-breaking 变更 |
| `ErrorEvent` | `v1` | 同上（即将退役，不再 bump） |
| `ProcessEvent` | `v1` | 同上（即将退役，不再 bump） |
| `OpsEvent` | `v1` | 同上 |
| `RawBodyEvent` | `v1` | 新事件，未实施 |

### 13.3.2 字段级改动分类与兼容动作

| 改动类型 | 是否破坏 old consumer | version bump | 兼容动作 |
| --- | --- | --- | --- |
| 新增 `omitempty` 字段 | ✗ 不破坏（old consumer 忽略未知字段） | MINOR / 无 bump | 直接合入；新增字段必须 `omitempty`；写入 §18 字段所有权矩阵 |
| 新增**必填**字段 | ✓ 破坏（old emitter 不写时 new consumer 报错 / new emitter 写时 old consumer 看不见） | **MAJOR** | dual-emit 期 ≥ 14 天；旧版本继续不带新字段、新版本带；消费方按 version 路由 |
| Rename 字段（同语义） | ✓ 破坏 | **MAJOR** | dual-emit 两个名字同时写，consumer 切 version 后停旧名 |
| 字段类型变更（如 int → int64 / string → enum） | ✓ 破坏 | **MAJOR** | dual-emit；新版本以新类型，老版本保留旧类型 |
| 删除字段 | ✓ 破坏 | **MAJOR**（含 deprecate-then-remove 流程） | Step 1: 字段表标 `deprecated_in: vX`；Step 2: ≥ 14 天后 MAJOR bump 删字段；Step 3: 字段表标 `removed_in: vY` |
| 改字段语义（值含义变） | ✓ 破坏（最危险） | **MAJOR** | dual-emit；同时 rename 字段名避免歧义；强烈建议加新字段而不是改老字段语义 |
| 新增 enum 值 | △ 半破坏（严格匹配的 consumer 会报错） | MINOR | consumer 解析侧必须 **`default` 落回 string** 接受未知值；emitter 加新值前在 release notes / Kafka topic 广播 |
| 删除 enum 值 | ✓ 破坏 | **MAJOR**（含 deprecate 流程） | 同删除字段 |
| 改 enum 值含义 | ✓ 破坏 | **MAJOR**（同改字段语义） | dual-emit + rename |
| Map key 命名规范变更 | ✓ 破坏 | **MAJOR** | dual-emit |
| `omitempty` 行为变更（必填变可选 / 可选变必填） | △ 视方向 | MINOR（变可选）/ MAJOR（变必填） | 必填→可选无破坏；可选→必填走 MAJOR |

### 13.3.3 Forward-compat 消费方义务

所有消费方代码**必须遵守**：

1. **不开 `DisallowUnknownFields`**：JSON decoder 必须接受未知字段（forward compat 保护新增字段）。Go 用 `json.NewDecoder(r).Decode(&v)` 默认就是宽松；不要主动调 `.DisallowUnknownFields()`
2. **enum 严格匹配 → 落 string**：解析侧若用 `switch` 严格匹配 enum，必须有 `default` 分支落回字符串透传；不能 panic
3. **按 `(event_type, version)` 双键路由 decoder**：每个 `(event_type, version)` 应对应独立 decoder（如 `UsageEventV2Decoder` / `RawBodyEventV1Decoder`），旧版本 decoder 保留兼容期
4. **schema_version / version 字段读取必须**：消费方解析前必须先 strict-validate `version` 字段；缺 `version` 字段视为 v0 历史数据，按 forward-compat 默认值降级处理

### 13.3.4 跨仓 schema 漂移防护

- gateway 仓:`internal/model/events.go` / `request_events.go` / `raw_body_event.go` 的 struct 是 source of truth；新增 / 删除 / rename 字段须同步更新 **本文档 §18 字段所有权矩阵**
- publisher / billing 消费方仓:CI 加 `schema_compatibility_test.go`，按当前 gateway export 的 schema fixture 跑测试；schema fixture 不一致 → CI 拒绝
- breaking change 触发条件:gateway 仓 PR 在变更 `events.go` 中已有字段（rename/类型变/删）时，PR review 必须列消费方仓库 issue 链接 + dual-emit 时间窗口

### 13.3.5 当前已知的 pending 高风险变更（监控点）

下面变更已规划但**未执行**，执行时必须严格按 §13.3.2 走：

| 变更 | 类型 | 当前状态 | 必须的兼容动作 |
| --- | --- | --- | --- |
| `RequestEvent.Usage` → `Outcome` rename（§C1） | rename 字段（同语义） | pending design decision | MAJOR bump（v1 → v2），dual-emit 至少 14 天 |
| `RequestEvent.Trace` 8 个 `*_us` flat → `timings map[string]int64` | rename + 类型变 | pending design decision | MAJOR bump，dual-emit 至少 14 天 |
| 退役 `ErrorEvent` / `ProcessEvent` | 删除整个事件 | §12.4A/4B/6 流程已就绪 | 按 §12.4A 无外部依赖直接退役 / §12.4B 兼容迁移；MAJOR 不适用（事件本身删而非字段删） |
| `RawBodyEvent` 字段命名（决策 2 折衷 C） | rename + 字段集变更 | **2026-05-22 已定 + child §3.1 struct 改写完成** | 因为是新事件未实施，实施前定版即可，无需 dual-emit |
| `RawBodyEvent` 新增 `frame_seq` / `is_final` / `stream_end_reason`（决策 1 折衷 C） | 新增 omitempty 字段 | **2026-05-22 已并入 schema + child §3.1 改写** | 无 dual-emit 需要（事件未上线，无 old consumer）；上线后任何字段调整须按 §13.3.2 |
| `RawBodyEvent` 7 个消费方便利字段（决策 2 折衷 C：`method`/`path`/`url`/`status_code`/`provider_id`/`upstream_model`/`resolved_api_type`） | 新增 omitempty 字段 | **2026-05-22 已并入 schema + PG 列 + child §3.1** | RequestEvent mirror，跟 §18.7 mirror 表纪律对齐；消费方禁止反向推断 RequestEvent 状态 |
| `RawBodyEvent` 新增 `key_id` + `labels`（2026-05-25） | 新增 omitempty 字段 | **2026-05-25 gateway HEAD=584226a 已上线 + schema 合约同步 regen** | 解决消费方 by-key 导出 / GDPR 删除时跨 topic JOIN RequestEvent 的时序竞态（两 topic 独立 buffer，RawBody 可能先到 consumer 而 RequestEvent 还在路上，JOIN miss → 漏删合规失败）。`key_id` 是 gateway 自有概念（rc.KeyID 内部 UUID，非 raw key），显式标量便于消费方 `WHERE key_id = X` + bloom filter；`labels` 通过 cloneScopeLabels(rc) 镜像 rc.ScopeAttrs 整 map，gateway 不读任何具体维度名（tenant_id / workspace_id / org_id 等均为消费方约定）。Additive omitempty 无 dual-emit 需要，旧 consumer 自动忽略，新 consumer 接旧事件该字段为空。消费方 schema 同步（rawbody-consumer 仓 PR-CONS-RB-1）独立可上，部署顺序建议 consumer 先 gateway 后 |
| `RawBodyEvent` SSE Hybrid 新增 `frame_count` + `payload_byte_offset` + `payload_byte_length` + `aggregate_event_id` + `payload_storage="external_ref"` 枚举值（PR-2，2026-05-25） | 新增 omitempty 字段 + 新枚举值 | **gateway 本次 commit 已上线 + schema 合约同步 regen** | 把 SSE 流量从 N 个/帧 RawBodyEvent 折叠成 1 个 aggregate（正常流）/ 1 aggregate + N frame_ref（失败流），量级降 ~500×。Aggregate 携 `frame_count` + 完整 payload；frame_ref 仅元数据，通过 `aggregate_event_id` 联回 aggregate，`payload_byte_offset` + `payload_byte_length` 指向 aggregate S3 对象的字节段。新 `payload_storage="external_ref"` 枚举值标记 frame_ref 行为，旧 consumer 不认识该值时应当当 `external` 兜底但不读 payload。消费方 schema 同步（rawbody-consumer 仓 PR-CONS-RB-2，跟上）独立可上 |

---

## 14. 改造清单

## 14.1 文档层

- 本文设为唯一主设计文档
- 其他 event 文档降级为历史/专项参考
- 所有 event 优化需求评审时，以本文判断字段归属

## 14.2 代码层

- 补齐 `RequestEvent` 缺口字段
- 收敛 request 主链到 `RequestEvent` + `UsageEvent`
- 将无 request 平台故障迁入 `OpsEvent`
- 将 raw content 引入 `RawBodyEvent` + `RequestEvent.raw_body_refs`

## 14.3 消费层

- 推动告警 / SLO / 失败诊断从 `RequestEvent` 派生 failure view
- 推动过程观测从 `RequestEvent` 派生 process view
- billing 继续消费 `UsageEvent`
- 平台运维消费 `OpsEvent`
- 内容分析消费 `RawBodyEvent`

---

## 15. 最终原则

以下原则必须长期有效：

1. `RequestEvent` 是 gateway 对单次请求的唯一权威事实
2. `UsageEvent` 是 billing / metering projection，不是第二套 request 主模型
3. `OpsEvent` 只承载无 request 的平台级事件
4. `RawBodyEvent` 只承载原始 request / response 内容流
5. gateway 不再长期维护独立的 request 级 `ErrorEvent` 与 `ProcessEvent`
6. 新增字段必须先判断主语，再判断消费需求
7. request 热路径优先聚合事实，发送链路优先收敛主模型

---

## 16. 文档状态与优先级

本文优先级最高。完整的文档关系（SUPERSEDES / CHILD-SPEC / REFERENCE-ONLY / OBSOLETE）见 §1.1-§1.4，§17 给出可视化版本。

---

## 17. 文档拓扑图

本节是 §1.1-§1.4 的可视化版本，展示本文档与相关文档的关系结构。

```
                              master design (本文)
                              ┌─────────────────────────┐
                              │ 2026-05-22-event-system │
                              │ -master-design.md       │
                              └────────────┬────────────┘
                                           │
   ┌───────────────────────────┬───────────┴────────────┬─────────────────────────────┐
   │                           │                        │                             │
   │ SUPERSEDES (§1.1)         │ CHILD-SPEC (§1.2)      │ REFERENCE-ONLY (§1.3)       │ OBSOLETE (§1.4)
   │ ─────────────             │ ─────────────          │ ───────────────             │ ──────────────
   │ • 数据体系差距分析         │ • raw-body-capture-    │ • reliability-and-dr        │ ✗ content-audit-event-design
   │   (2026-05-13)            │   design (§9)           │ • capacity-bottlenecks      │   (2026-05-21 归档，scope 越界)
   │                           │ • vendor-extras-gap-   │ • schema-evolution-audit    │
   │ (原 gateway-event-        │   analysis-and-fix-    │ • billing-usage-event-      │
   │  overview / rollout-plan  │   plan (§10)            │   schema (跨仓 contract)    │
   │  已删除,内容完全接管)      │ • token-extraction-    │                             │
   │                           │   architecture (§10)   │                             │
   │                           │ • stream-lifecycle-    │                             │
   │                           │   and-exit-reason-     │                             │
   │                           │   design (§6.3)        │                             │
```

**关系语义**：

- **SUPERSEDES**：本文档接管原文档，原文档头部应加反向指针（见 §1.6）。**反向指针未加 = supersede 不闭环**
- **CHILD-SPEC**：本文档不重复 child 文档的细节，引用其章节作为子设计
- **REFERENCE-ONLY**：本文档基于其约束，不改其内容
- **OBSOLETE**：明确不实施，本文档不复活其字段/概念

---

## 18. 字段所有权矩阵

每字段必须能定位：**属于哪个事件、由代码哪个阶段写入、所属包**。这是 master 的核心交付物——任一字段不在矩阵中即视为未授权字段，long-term CI 应据此拒收。

> **范围**：本节列出 high-signal 字段（每事件 ~15-25 行）；完整 wire schema 见 `internal/model/events.go` 和 `internal/model/request_events.go`。新增字段时必须同步更新本矩阵。

### 18.1 `RequestEvent`（request_events.go:10-24）

| 字段 | 子结构 | 写入阶段 | 代码位置 | 类型 | 单位 | 必填 | 备注 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `client_request_id` | base | Ingress Decoder | request_events.go:27 | string | — | 否 | join 锚点（→ RawBodyEvent / UsageEvent） |
| `key_id` | base | Auth Chain | request_events.go:28 | string | — | 否 | tk-* 的 HMAC hash 后 id |
| `parent_key_id` | base | Auth Chain | request_events.go:30 | string | — | 否 | 子 key → 父 key 链 |
| `policy_ids` | base | Auth Chain | request_events.go:31 | []string | — | 否 | 命中的限流/配额 policy 列表 |
| `app_name` / `session_id` / `end_user` | base | Ingress Decoder | request_events.go:32-34 | string | — | 否 | header / body 透传 |
| `requester_ip` / `user_agent` | base | Ingress Decoder | request_events.go:35-36 | string | — | 否 | HTTP 入站事实 |
| `labels` | base | Build-time mirror | request_events.go:42 | map[string]string | — | 否 | rc.ScopeAttrs mirror，gateway 不解释 key 语义 |
| `api_path` / `call_type` / `inbound_protocol` | request | Ingress Decoder | request_events.go:47-49 | string | — | 否 | 入站请求事实 |
| `response_contract` | request | Ingress Decoder | request_events.go:50 | string | — | 否 | "chat_completions" / "messages" / etc. |
| `requested_model` / `served_model` | request | Ingress Decoder / Planner | request_events.go:51-52 | string | — | 否 | served = 路由解析后实际打的 model |
| `provider_id` / `upstream_model` | request | Executor | request_events.go:53-54 | string | — | 否 | 实际选中的 provider/model |
| `upstream_key_id` / `upstream_key_alias` | request | Executor | request_events.go:56-57 | string | — | 否 | PoolKey.ID（**非** API key 明文） |
| `account_id` | request | Executor | request_events.go:58 | string | — | 否 | **always-empty**（PoolKey.AccountID 自 2026-04 起永远为空），保留仅为 wire 兼容 |
| `idempotency_key` / `is_idempotent_replay` | request | Auth Chain | request_events.go:68-69 | string / bool | — | 否 | 幂等键 + 重放标记 |
| `route_policy_*`（6 字段） | request | Routing Planner | request_events.go:70-76 | mix | — | 否 | 路由策略（strategy / providers / attempts / allow_fallback / required_capabilities / required_params / compliance_tags） |
| `status` / `status_code` | usage→outcome | Response | request_events.go:88-89 | string / int | — | 是 | 终态结果 |
| `finish_reason` / `disconnect_stage` | usage→outcome | Response / SSE Transport | request_events.go:90-91 | string | — | 否 | stop/length/tool_calls/content_filter；before_upstream/stream_start/stream_mid |
| `response_size_bytes` | usage→outcome | Response | request_events.go:92 | int | byte | 否 | 整段 response 字节数 |
| `quota_settlement` | usage→outcome | Quota | request_events.go:93 | string | — | 否 | settle / rollback / pending / skipped |
| `policy_bindings` | usage→outcome | Quota | request_events.go:100 | []PolicyBindingFact | — | 否 | Reserved int / Actual int64（已符合金额纪律） |
| `ttfb_ms` | usage→outcome | SSE Transport | request_events.go:104 | int64 | μs* | 否 | **唯一允许的派生字段**（见 §6.6.2） |
| `started_at` / `ended_at` | usage→outcome | request lifecycle | request_events.go:105-106 | int64 | unix ns | 是 | total latency = ended_at - started_at（消费方派生） |
| `auth_cache_hit` | usage→outcome | Auth Chain | request_events.go:107 | string | — | 否 | lru / redis / db |
| `upstream_retry_after_ms` | usage→outcome | Transport | request_events.go:108 | int64 | ms | 否 | 上游 Retry-After 头透传 |
| `error.stage` / `type` / `code` / `message` | error | Failure handlers | request_events.go:112-115 | string | — | 否 | 失败时 |
| `error.panic_value` / `stack_trace` | error | Recover middleware | request_events.go:116-117 | string | — | 否 | panic 时 |
| `error.upstream_status_code` / `upstream_body` | error | Transport | request_events.go:118, 120 | int / string | — | 否 | upstream_body 截断 512 字节 |
| `error.reject_attrs` | error | Planner / Filter | request_events.go:140 | map[string]any | — | 否 | BUG-10 pre-upstream 拒因（missing_capability / route_capabilities / filtered_by / reason） |
| `decision.region` | decision | Planner | request_events.go:144 | string | — | 否 | 多 region 部署 |
| `decision.routing_strategy` / `routing_reason` | decision | Planner | request_events.go:145-146 | string | — | 否 | weight / sticky / failover；命中原因 |
| `decision.is_fallback` / `fallback_count` / `fallback_chain` | decision | Executor | request_events.go:151-155 | bool / int / []string | — | 否 | model-layer 降级链 |
| `decision.reroute_count` / `reroute_chain` | decision | Executor | request_events.go:160-161 | int / []string | — | 否 | provider/key 维度 hop（同 model）|
| `decision.plans_exhausted` / `matrix_skipped_count` / `cb_skipped_count` | decision | Planner / CB | request_events.go:163-165 | bool / int / int | — | 否 | fallback 耗尽 + 网关层 amplification |
| `decision.policy_gate` / `provider_gate` / `matched_policies` | decision | Auth / Provider Gate | request_events.go:166-168 | *struct | — | 否 | gate 命中详情 |
| `decision.attempts` | decision | Executor (per attempt) | request_events.go:170 | []RequestEventAttempt | — | 否 | 每次 upstream 尝试的完整记录 |
| `audit.provider_response_headers` | audit | Transport | request_events.go:233 | map[string]string | — | 否 | **薄壳警告**（仅 1 字段，待 §B2 正交性论证） |
| `trace.{ingress,auth,routing,flow_control,adapt,forward,response,dispatch}_us` | trace | per-stage timing | request_events.go:237-244 | int64 | μs | 否 | 8 个 *_us flat field，待 §B2 决定是否合并为 `timings map[string]int64` |
| `alerts[].{stage,type,code,severity,message}` | alerts | per-stage emit | request_events.go:222-230 | string | — | 否 | request-scope 告警 |

\* `ttfb_ms` 字段名带 `ms` 后缀但实际类型 int64 单位是 μs（见 events.go:260-264 历史 BUG）；新代码应避免该歧义。

### 18.2 `UsageEvent`（events.go:89-290）

| 字段 | 写入阶段 | 代码位置 | 类型 | 单位 | 必填 | 备注 |
| --- | --- | --- | --- | --- | --- | --- |
| `event_type` / `version` | Build-time | events.go:101-102 | string | — | **是**（无 omitempty） | "usage" / "v2"（BUG-16 起 v2）|
| `event_id` / `request_id` / `ts` | Build-time | events.go:105-107 | string / int64 | unix ns | 是 | |
| `key_id` / `parent_key_id` / `policy_ids` | Auth Chain | events.go:110-113 | string / []string | — | 否 | 与 RequestEvent.base 同源 |
| `labels` | Build-time mirror | events.go:128 | map[string]string | — | 否 | rc.ScopeAttrs mirror |
| `model` / `provider` / `upstream_model` | Planner / Executor | events.go:137-139 | string | — | 是 | |
| `upstream_key_id` / `account_id` | Executor | events.go:140-142 | string | — | 否 | account_id always-empty |
| `resolved_api_type` | Planner | events.go:150 | string | — | 否 | 多 binding 场景，标 "openai"/"glm"/"anthropic"（PR-22AN.15）|
| `prompt_tokens` / `completion_tokens` / `total_tokens` | Response | events.go:187-189 | int | token | 是 | canonical 计量字段 |
| `token_source` | Response | events.go:190 | string | — | 是 | "provider" / "estimated" |
| `token_extras` | Response | events.go:205 | map[string]int64 | token | 否 | BUG-16 (2026-05-21) 收纳 cache/reasoning/audio 等 vendor 特有 token；按 resolved_api_type 索引 |
| `vendor_extras` | Response | events.go:210 | map[string]string | — | 否 | service_tier / system_fingerprint / model_version 等字符串元数据 |
| `policy_bindings` | Quota | events.go:220 | []PolicyBindingFact | — | 否 | 与 RequestEvent.outcome 同一来源 |
| `quota_settlement` | Quota | events.go:224 | string | — | 否 | 同上 |
| `exit_point` | Build-time | events.go:243 | string | — | 否 | "<stage>.<code>"（auth.invalid_api_key / upstream.success / etc.）|
| `fail_stage` / `fail_code` / `fail_type` | Failure handlers | events.go:247-249 | string | — | 否 | rc 失败追踪 mirror |
| `start_time` / `end_time` | request lifecycle | events.go:258-259 | int64 | unix ns | 是 | total latency 派生由消费方算 |
| `ttfb_ms` | SSE Transport | events.go:264 | int64 | μs* | 否 | 见 §6.6.2 唯一例外 |
| `ingress_us` ... `dispatch_us`（8 个） | per-stage | events.go:273-280 | int64 | μs | 否 | 与 RequestEvent.trace 重复（**B2 待决议**：UsageEvent 是否需要 trace？） |

### 18.3 `ErrorEvent`（events.go:312-382，**待退役**）

| 字段 | 写入阶段 | 代码位置 | 备注 |
| --- | --- | --- | --- |
| `version`（"v1"）| Build-time | events.go:318 | 不会再 bump |
| `fail_stage` / `error_type` / `error_code` / `message` | Failure handlers | events.go:330-333 | 与 RequestEvent.error 重复，**§12 dual-emit 退役后只读 RequestEvent.error** |
| `status_code` / `upstream_body` | Transport | events.go:339-340 | upstream_body 截断 512 字节 |
| `attempts` | Executor | events.go:368 | 与 RequestEvent.decision.attempts 重复 |
| `labels` / `attributes` | Build-time | events.go:375-381 | mirror，退役后由 RequestEvent.base.labels 替代 |

> **所有字段标记 `deprecated_in: 2026-05-22`，`removed_in: TBD`**——`removed_in` 取决于走 §12.4A（无外部依赖即直接退役）还是 §12.4B（有外部依赖走兼容迁移），完成 §12.6 删除后定。新代码**不要**新增字段到 ErrorEvent。

### 18.4 `ProcessEvent`（events.go:42-87，**待退役**）

| 字段 | 备注 |
| --- | --- |
| `step_code` / `attempt_index` / `decision_component` / `decision_result` | 已被 RequestEvent.decision.steps 和 RequestEvent.decision.attempts 吸收 |
| 其他 30+ 字段 | RequestEvent.{base, request, decision} 全部覆盖 |

> 同 §18.3，所有字段 `deprecated_in: 2026-05-22`，**不要**新增字段。

### 18.5 `OpsEvent`（request_events.go:247-260）

| 字段 | 写入阶段 | 代码位置 | 备注 |
| --- | --- | --- | --- |
| `version`（"v1"）| Build-time | request_events.go:248 | |
| `event_type` | Build-time | request_events.go:249 | 必须在 §8.2 白名单内 |
| `source` / `operation` / `severity` | Caller | request_events.go:252-254 | 全部枚举化（§8.4） |
| `message` | Caller | request_events.go:255 | 简短，不做自由结构化日志 |
| `request_id` | Caller (optional) | request_events.go:257 | 罕见：平台事件偶尔有 request 上下文时才填 |
| `labels` / `attributes` | Build-time | request_events.go:258-259 | mirror + 扩展 |

### 18.6 `RawBodyEvent`（schema 已定 2026-05-22，**实施待启动**；详见 §9.6.2 + child `docs/2026-05-21-raw-body-capture-design.md §3.1`）

详见 §9.6.2 schema 表（14 字段），实施前为虚位字段表。

### 18.7 跨事件 mirror 字段（必须保持同步）

下列字段在多个事件中都出现，所有产生这些字段的代码路径**必须保证同源**（同一 rc 字段 mirror）：

| 字段 | 出现于 | 同源字段 |
| --- | --- | --- |
| `labels` | RequestEvent.base, UsageEvent, ErrorEvent | rc.ScopeAttrs |
| `policy_bindings` | RequestEvent.usage→outcome, UsageEvent | rc.QuotaReservations |
| `quota_settlement` | RequestEvent.usage→outcome, UsageEvent | rc.QuotaSettlement |
| `ttfb_ms` | RequestEvent.usage→outcome, UsageEvent | rc.TTFBMs |
| `account_id` | RequestEvent.request, UsageEvent, RequestEventAttempt | PoolKey.AccountID（always-empty） |
| `attempts` | RequestEvent.decision.attempts, ErrorEvent.attempts | rc.EventAttempts |
| `fail_stage` / `fail_code` / `fail_type` | RequestEvent.error, UsageEvent | rc 失败追踪 |

新代码**禁止**在事件中复制 rc 字段而绕过这张表——所有 mirror 必须从同一 rc 字段拷贝。

---

## 19. 现状 vs 目标态 diff

| 字段 / 概念 | 现状（2026-05-22 main） | 目标态（本文档） | 差异性质 | 迁移步骤 |
| --- | --- | --- | --- | --- |
| `RequestEvent.Usage` struct 命名 | 字段名 `Usage`（request_events.go:18, 87） | rename → `Outcome` | rename only | §C1：dual-emit JSON 字段名，wire 兼容期 ≥ 14 天 |
| `RequestEventUsage` token 字段 | 已去除 token 字段（BUG-16 完成，request_events.go:79-83 注释明确）| 保持现状 | doc-only（巩固） | §6.3.0 已声明现状合规 |
| `ErrorEvent` 顶层事件 | 存在，events.go:312-382 | 退役，仅保留 `RequestEvent.error` | retire | 先做 §12.1 冻结 + §12.2 补齐 RequestEvent；然后 §12.4A（无外部依赖即直接退役）或 §12.4B（有依赖走兼容迁移，需跨仓消费方切换信号）；最后 §12.6 删除 |
| `ProcessEvent` 顶层事件 | 存在，events.go:42-87 | 退役 | retire | 同上 |
| `RawBodyEvent` | **schema 已定 2026-05-22**（master §9.6.2 + child §3.1 对齐）；实施未启动 | 新增事件 | new event | 实施按 child §11 工时表（7 天），无 dual-emit 需求 |
| 各事件 `version` 字段 | UsageEvent="v2"(BUG-16 收 token_extras), RequestEvent="v1", ErrorEvent="v1"(不再 bump,即将退役), ProcessEvent="v1"(同), OpsEvent="v1", RawBodyEvent="v1"(未实施) | 全部保留;新增事件遵循 §13.3.1 命名(`version` 不准用 `schema_version`)+ §13.3.2 兼容动作矩阵 | doc-only | 已合规;字段级变更须严格走 §13.3 |
| `account_id` always-empty 标注 | events.go:142 / request_events.go:58 / RequestEventAttempt 均无显式 always-empty 注释 | 在 wire schema 注释 + 字段表标 always-empty | doc-only | 加 godoc 注释 + §18 矩阵已标 |
| `PolicyBindings` | events.go:220 + request_events.go:100 都已实现，`Reserved int / Actual int64` 已 int64 | 保持现状 | doc-only（巩固） | §6.3.0 已声明 |
| `Labels` mirror | events.go:128 + request_events.go:42 都已实现，注释明确 mirror rc.ScopeAttrs | 保持现状 | doc-only（巩固） | §18.7 mirror 表已列 |
| `ttfb_ms` 派生字段例外 | events.go:260-264 已有 "documented exception" 注释；request_events.go:101-103 已有 "kept as a delta" 注释 | 在 schema 文档显式标注 | doc-only | §6.6.2 已声明，例外说明已就位 |
| `audit` 子结构（薄壳） | `RequestEventAudit{ProviderResponseHeaders}` 1 字段，request_events.go:232-234 | 论证正交性（§B2），否则合并到 `outcome` 或保留待 raw_body_refs 进入再判 | 设计决策 pending | §B2 待决 |
| `alerts` 子结构 | `RequestEventAlert` struct 存在，request_events.go:222-230 | 同 audit | 设计决策 pending | §B2 待决 |
| `trace` 8 个 *_us flat field | RequestEvent.Trace 8 个独立字段 + UsageEvent 8 个独立字段双份 | 合并为 `timings map[string]int64`（key=stage 名）| refactor | breaking change，需 §B1 dual-emit + 消费方迁移 |
| `request.resolved_api_type` | UsageEvent.ResolvedApiType:150 已有，但 **RequestEventRequest 没有** | 加入 RequestEventRequest | new field | omitempty 加字段，无 wire breaking |
| `request.upstream_protocol` | 两边都没有 | 加入 RequestEventRequest | new field | omitempty 加字段 |
| `outcome.exit_point` | UsageEvent.ExitPoint:243 已有，但 **RequestEventUsage 没有** | 加入 RequestEventUsage（→ Outcome） | new field | omitempty 加字段 |
| `outcome.fail_stage/fail_code/fail_type` | UsageEvent.FailStage/Code/Type:247-249 已有，**RequestEventUsage 没有** | 加入 RequestEventUsage（→ Outcome） | new field | omitempty 加字段 |
| `raw_body_refs` 字段 | **未在 RequestEvent struct 中** | 加入 RequestEvent | new field | child-spec 实现时同步加 |
| `RequestEventError.PolicyGate / ProviderGate / MatchedPolicies` | request_events.go:123-125 已实现 | 保持现状 | doc-only | §6.3 字段列表应补全 |

**列优先级**：
- **new field** / **rename only**：低风险，按 omitempty 规则加，无消费方切换
- **retire**：高风险，需要 §B1 4-step dual-emit + 跨仓消费方切换信号
- **refactor**：中风险，breaking change，需 dual-emit
- **doc-only**：纯文档/注释，无 wire 变化
- **设计决策 pending**：需要 §B2 论证后才能定动作

**迁移依赖图**：

```
  RequestEventUsage rename → Outcome  (rename only, 独立)
                │
                ├──→ outcome.exit_point/fail_*  (new field, 依赖 rename 完成)
                │
                └──→ outcome.audit/alerts/trace 子结构合并 (依赖 §B2 论证)

  ErrorEvent 退役  ───→ 消费方切换  ───→ 跨仓 SLO 验证 ≥ 7 天  ───→ 字段清理
        │                                                              │
        └──→ ProcessEvent 退役 (并行)  ─────────────────────────────────┘

  RawBodyEvent 新增  ───→ child-spec 实现  ───→ RequestEvent.raw_body_refs 加字段
```
