# Provider 账户预算预防式管理设计

**Date**: 2026-05-12
**Status**: approved
**Supersedes**: `docs/网关余额校验与金额控制设计结论_2026-05-09.md` §13.3–§13.5（保留 §13.11.5）
**Related**:
- `docs/provider实时路由与控制面观测分层设计_2026-05-12.md`（视图分层：gateway 数据面 / CP 控制面边界）
- `docs/superpowers/specs/2026-05-12-cp-routing-feedback-loop-design.md`（OverrideCache、DecisionAudit、Region 已落地的反向通道）
- `docs/2026-05-09-gateway-billing-master.md`（key_spend / request_event cost 字段）

## 1. 问题陈述

`§13.3 error_class 三分法` + `§13.4 4 层识别` + `§13.5 disabled_balance_exhausted` 这套设计是**反应式**的：等上游 provider 返回"余额不足"错误，再去识别、归类、disable。这套思路有三个结构性问题：

1. **识别永远不准**：上游 provider 用 mis-coding（GLM 把余额不足装 429）、多语言错误文案、provider-specific 字段。Layer 4 关键字兜底只能覆盖 zh+en，业务接日韩欧洲 provider 时漏识别。
2. **错误已经发生**：每次"识别 + 处理"都是一次失败请求 + 占用 retry 配额 + 污染 latency 统计。
3. **跟既有架构边界矛盾**：`provider实时路由与控制面观测分层设计_2026-05-12.md` §3 已经把"分析 + 决策"明确放在 CP 控制面，gateway 只做数据面 + 实时路由。预算监控本质是分析任务，硬塞进 gateway 是越界。

**关键 insight**：余额不足不是随机故障，是**确定性事件**——key 的预付额 - 累计消耗 = 0 时必然触发。我们手里有每次调用的 `request_event.usage.cost`、`key_spend_state`、`gw:key_spend_state` Redis hash，所有数据齐备。问题不在"识别"，在"没把 cost 数据接到决策信号里"。

## 2. 设计原则

继承 `provider实时路由与控制面观测分层设计` §1.2 的边界：

- **Gateway = 数据面**：转发 + 事实采集（`request_event`）+ 应用 CP 下发的决策（`OverrideCache`）
- **Control-plane = 控制面**：消费事实 + 聚合分析 + 决策 + 反向下发
- **Redis 热数据**：只放协调状态（override / cooling），不放原始事实

预算监控完全套用这个边界：聚合 + 监控 + 决策在 CP，gateway 仅消费决策结果。

## 3. 数据流

```
gateway (data plane)                                 control-plane
─────────────────────                              ──────────────────────

  ① 每次请求结束                                       ④ 持续消费 request_event
    emit request_event ─────► Kafka ─────────────►   ProviderSpendAggregator
       (cost, tokens, scope,                          5min 窗口聚合
        provider_id, status)                          per provider_account 累计 spend
                                                       │
                                                       ▼
                                                      ProviderBudgetMonitor
                                                       ① budget_total - spend = remaining
                                                       ② Provider billing API 周期对账
                                                          (修正 spend 漂移)
                                                       ③ 阈值告警 (10% / 5% / 1%)
                                                       │
                                                       ▼
                                                      ProviderHealthMonitor
                                                       ① 5xx 率 / 429 模式 / 延迟分位
                                                       ② 综合 health 打分
                                                       │
                                                       ▼
                                                      OverrideAutoController
                                                       ① 决策：disable / 降权 / 告警
                                                       ② 写 Postgres provider_override
                                                       ③ 写 Redis gw:routing:overrides
                                                       ④ PUBLISH gw:config:update
                                                            kind=override
  ② 下次请求                                            │
    OverrideCache (T31 已落地) ◄──────────────────────┘
       ↓
    ShadowSelector 跳过 disabled scope ──────────────► ⑤ 永远不发生"余额不足"请求
```

## 4. 组件清单

### 4.1 Gateway 侧

**几乎没新增工作**——T31 / T32 已经铺好所有基础设施：

| 组件 | 状态 |
|---|---|
| `request_event` 发射（含 cost / scope / provider_id / region）| ✅ 已有 |
| `OverrideCache` 消费 `gw:routing:overrides` | ✅ T31 已实现 |
| `DecisionAudit` 写进 `request_event.decision.steps[]` | ✅ T32 已实现 |
| Pub/Sub `gw:config:update` `kind=override` 协议 | ✅ T31 已对接 |
| 三层 retry budget（`§13.11.5` 保留） | 🔄 待做（独立工作） |
| 错误识别 | ⬇️ 大幅简化（见 §6） |

### 4.2 Control-server 侧（新增）

| 组件 | 职责 | 数据源 |
|---|---|---|
| `ProviderSpendAggregator` | 5min 窗口聚合每个 `provider_account` 的累计 cost | `request_event` Kafka topic |
| `ProviderBudgetMonitor` | `budget_total - spend = remaining`；阈值告警；触发自动 disable | Postgres `provider_account` + aggregator 输出 |
| `ProviderBalanceSyncer`（可选）| 周期调 provider billing API 对账，纠正 spend 漂移 | Provider API（OpenAI/Anthropic 各自）|
| `ProviderHealthMonitor` | 聚合 5xx 率 / 429 模式 / 延迟分位 → 综合 health 打分 | aggregator + request_event |
| `OverrideAutoController` | monitor 决策 → 写 `provider_override` + Redis + Pub/Sub | DB writes + Redis HSET + PUBLISH |

### 4.3 Control-frontend 侧（新增/扩展）

- Operator 录入 key 的 `budget_total`
- 查看每个 provider_account 的 `remaining`、近期 spend 速率
- 看到自动 disable 决策的审计 + 手动 override 入口
- 告警（≤ 10% / ≤ 5% / ≤ 1% 三档）

## 5. 数据模型扩展

### 5.1 Postgres `provider_account`

新增字段（与现有 `gateway_billing_master` 一致风格）：

```sql
ALTER TABLE provider_account ADD COLUMN budget_total NUMERIC(20,6);     -- 录入预付预算，USD
ALTER TABLE provider_account ADD COLUMN budget_currency TEXT DEFAULT 'USD';
ALTER TABLE provider_account ADD COLUMN budget_period TEXT;             -- prepaid / monthly / never_reset
ALTER TABLE provider_account ADD COLUMN budget_period_reset TIMESTAMPTZ; -- 下次重置时间（subscription 模式）
ALTER TABLE provider_account ADD COLUMN budget_source TEXT;             -- manual / provider_api / mixed
ALTER TABLE provider_account ADD COLUMN last_balance_sync_at TIMESTAMPTZ;
```

### 5.2 Postgres `provider_account_spend_state`（新表）

```sql
CREATE TABLE provider_account_spend_state (
    provider_account_id  UUID PRIMARY KEY REFERENCES provider_account(id),
    spend_cumulative_usd NUMERIC(20,6) NOT NULL DEFAULT 0,
    spend_window_start   TIMESTAMPTZ NOT NULL,
    last_event_offset    BIGINT,                     -- Kafka offset for replay safety
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);
```

### 5.3 Override entry — 复用现有 schema

`gw:routing:overrides` HASH 字段（已落地）：

```json
{
  "action": "disable",
  "param": {},
  "effective_from": <unix_ts>,
  "effective_until": null,
  "reason": "budget_exhausted_auto",
  "created_by": "system:budget_monitor",
  "created_at": <unix_ts>
}
```

CP 自动 disable 走与人工 override 相同的通道、相同的字段、相同的 Pub/Sub。`reason` 字段标记是 `budget_exhausted_auto` 还是其它来源，用于审计 / 区分。

## 6. Gateway 错误处理大幅简化

`§13.3 三分法` 缩减为两分：

| 新分类 | 触发 | 处理 |
|---|---|---|
| `transient_cooling` | 5xx / 网络超时 / 429（不再细分余额还是 rate limit）| 短期 cooling key + retry 下一把 |
| `passthrough` | 4xx（除 429）| 透传给 user，不动 key 状态 |

**删掉的**：
- ❌ `permanent_key_issue` 分类 → CP 通过 spend 监控 + 余额阈值主动 disable
- ❌ Layer 1 结构化字段识别（`insufficient_quota` / `permission_error` / `RESOURCE_EXHAUSTED`）→ CP 拿 request_event 自己分析
- ❌ Layer 3 provider profile 误码表 → 不需要识别"余额不足"
- ❌ Layer 4 多语言关键字兜底 → CP 处理多语言更合理（PG 全文搜索 / 离线训练分类器都比 hot path 适合）
- ❌ `disabled_balance_exhausted` 状态机 → 用 OverrideCache disable 替代

**保留的**：
- ✅ §13.11.5 三层 retry budget（`max_keys_per_provider` / `max_providers` / `total_wall_time`）—— 防 thundering herd / 单 provider 故障耗 retry 配额，跟余额无关。

## 7. 边界场景与缓解

### 7.1 新加的 key 没初始 budget

- CP `provider_account.budget_total` 为 NULL
- BudgetMonitor 跳过该 account（无 remaining 可算）
- 第一次请求若实际余额不足 → 上游返回错误 → gateway 当 `transient_cooling` 处理 → CP 收到 fact 模式后**学习**：连续 N 次相同错误 → 自动写 disable override
- 损失：N 次失败请求，由三层 retry budget（§13.11.5）兜住

### 7.2 cost 漂移（gateway 算的 cost ≠ provider 实际扣费）

- ProviderBalanceSyncer 周期（每小时）调 provider billing API
- 对比 spend_cumulative vs provider 真实 remaining
- 偏差 > 阈值（如 5%）→ 告警 + 用 provider API 值校准 spend_cumulative

### 7.3 带外消耗（同把 key 被 gateway 外部使用）

- gateway 算的 spend 偏低
- 同 §7.2 — 靠 ProviderBalanceSyncer 周期对账纠正

### 7.4 突发余额耗尽（一次大请求把余额一次扣空）

- 不太可能（单次 LLM 请求一般 < $1，预付通常 ≥ $10）
- 即使发生，CP 收到 fact → 30s 内通过 Pub/Sub 下发 disable
- 后续请求被 OverrideCache 兜住

### 7.5 紧急 disable（< 30s 延迟）

- BudgetMonitor 监测到 `remaining < 1%` → 立即触发 OverrideAutoController
- 写 override → PUBLISH `gw:config:update` `kind=override`
- gateway OverrideCache 收到 Pub/Sub → 失效本地缓存 → 下次请求重读
- 端到端延迟 ≤ 2s（Pub/Sub round-trip + cache 失效）

### 7.6 多 provider 同时余额耗尽

- 不同 provider_account 独立 disable
- 各 scope 独立写 override entry
- 三层 retry budget 仍可在 disable scope 间切换

## 8. 实施分期

| Phase | 范围 | 仓库 | 依赖 |
|---|---|---|---|
| **P0** | Postgres schema 扩展（provider_account budget 字段 + provider_account_spend_state 表 + migration）| control-server | — |
| **P1** | ProviderSpendAggregator：消费 request_event Kafka topic，聚合到 spend_state | control-server | P0 + CP Kafka consumer（T33 一部分）|
| **P2** | ProviderBudgetMonitor：阈值告警；触发 OverrideAutoController | control-server | P1 |
| **P3** | OverrideAutoController：写 Postgres + Redis + Pub/Sub（复用现有 override 通道）| control-server | P2 + T34（人工 override 通道）|
| **P4** | ProviderBalanceSyncer：provider billing API 周期对账（OpenAI / Anthropic 优先）| control-server | P1 |
| **P5** | ProviderHealthMonitor：综合健康打分（5xx / 429 / 延迟）| control-server | P1 |
| **P6** | Frontend：budget 录入、remaining 看板、自动 disable 审计 | control-frontend | P0-P3 |

**Gateway 侧无新 phase**——T31 / T32 已落地的能力直接复用。

### 8.1 与 T33 / T34 的关系

T33（control-server provider read model）和 T34（override 闭环）是本 spec 的**基础设施**：

- T33 的 Kafka consumer / read model 是 P1 的前提
- T34 的 override 写入路径是 P3 的前提

本 spec 的 P1-P3 是在 T33 / T34 之上加 BudgetMonitor 这一层"分析 + 自动决策"逻辑。**OverrideAutoController 走的就是 T34 的写入路径**，只是写入方是系统而非操作员。

## 9. 与 §13 章节映射

| 原 §13 章节 | 命运 | 替代方案 |
|---|---|---|
| §13.0 概览：3 种场景 | ⚠️ 部分保留 | 三种场景的"现状 vs 应对"语义在；具体处理路径全部走 OverrideAutoController |
| §13.3 error_class 三分法 | ❌ 删除 | gateway 仅做 transient_cooling vs passthrough |
| §13.4 4 层识别 | ❌ 删除 | CP 拿 request_event 分析，不在 gateway hot path |
| §13.5 `disabled_balance_exhausted` 状态 | ❌ 删除 | OverrideCache disable action 替代 |
| §13.11.5 三层 retry budget | ✅ 保留 | 防 thundering herd / 单 provider 故障，跟余额无关 |
| §13.11.6 gap v1/v1.5 拆分 | ⚠️ 重写 | gap A/B/C 大部分被本 spec 取代，重写 gap 表 |

## 10. 验收标准

- CP 5min 内聚合所有 gateway pod 的 spend 到 `provider_account_spend_state`
- BudgetMonitor 在 `remaining < 10%` 时触发告警，`< 1%` 时触发自动 disable
- 自动 disable 端到端延迟（fact 到达 → gateway OverrideCache 应用）≤ 2s
- Gateway 在 disable 后**不再发起**对该 scope 的请求（验证：日志 + 监控）
- 紧急情况下（手动 SRE 干预）通过 OverrideAPI 写入的 override 跟自动 disable **走同一通道**，体感一致

## 11. 不做的事（YAGNI）

- ❌ 实时 cost 累加（每请求立即同步到 Redis）——5min 聚合够用，节省 hot path RTT
- ❌ Per-tenant budget 监控（这是用户侧 amount_usd，跟本 spec 的 provider-side budget 是两件事）
- ❌ ML 错误分类器（"识别"语义已经被预防机制吃掉，不需要 ML）
- ❌ 跨 region budget 共享（先按 region 独立监控；跨 region 视图作为单独 spec）

## 12. 待决子问题（实施时定）

1. **CP 反向同步 spend 到 gateway 的 key_spend_state 是否需要？**——v1 不需要（gateway 不再做 budget 决策）；如果 hot path 想做"预算预检 reject"，再开
2. **Provider billing API 频率**：OpenAI 一小时一次足够；Anthropic 是否有公开 API 待调研
3. **告警阈值**：10% / 5% / 1% 是建议值，具体值由 SRE 调
4. **budget_total 是否支持自动从 provider 同步初始值**：v1 仅手动录入；OpenAI 有 `/dashboard/billing/credit_grants`（已废弃）；待评估
