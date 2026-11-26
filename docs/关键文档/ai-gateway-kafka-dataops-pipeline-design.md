# AI Gateway Kafka DataOps 流程设计

> 目的：说明当前 AI Gateway 已将数据写入 Kafka 后，还需要哪些改造，才能形成完整的“数据采集 -> 数据清洗 -> 数据分析 -> 数据展示”DataOps 流程。  
> 核心结论：Kafka 只是完成了数据采集入口和异步事件流，不等于完成分析系统。后续需要补清洗层、事实表、聚合表、分析服务、画像服务和 Dashboard。

---

## 1. 总体结论

当前将数据放入 Kafka 是正确的第一步，但还不够。

Kafka 解决的是：

- 事件异步化。
- 流量削峰。
- 解耦 gateway 热路径和下游分析。
- 支持多个消费者独立消费。
- 支持事件重放。

Kafka 不解决的是：

- 字段标准化。
- 数据清洗。
- 数据脱敏。
- 多事件 join。
- 聚合统计。
- 成本计算。
- 用户画像。
- 报表展示。
- 数据质量校验。
- 历史查询。

因此，完整 DataOps 流程应该是：

```text
Gateway / Publisher
    ↓
Kafka 原始事件层
    ↓
数据清洗层
    ↓
明细事实层
    ↓
聚合分析层
    ↓
画像 / 报告 / Dashboard
```

推荐边界：

```text
Gateway：只生产可信原始事实
Kafka：承接异步事件流
Cleaner：清洗、校验、标准化、去重
Analyzer：计算账单、Provider 健康、Body 语义、安全风险
Profile：生成用户画像和平台画像
Dashboard：展示给普通用户、客户管理员、平台运营、技术、财务
```

---

## 2. 推荐整体架构

建议按 5 层设计。

```text
┌────────────────────────────┐
│ 1. 采集层                   │
│ Gateway / Publisher         │
│ RequestEvent / UsageEvent   │
│ RawBodyEvent / OpsEvent      │
└──────────────┬─────────────┘
               ↓
┌────────────────────────────┐
│ 2. Kafka 原始事件层          │
│ raw.request_events          │
│ raw.usage_events            │
│ raw.raw_body_events         │
│ raw.ops_events              │
└──────────────┬─────────────┘
               ↓
┌────────────────────────────┐
│ 3. 清洗标准化层              │
│ schema 校验 / 脱敏 / enrich │
│ 去重 / join / 字段补齐       │
└──────────────┬─────────────┘
               ↓
┌────────────────────────────┐
│ 4. 分析建模层                │
│ 明细表 / 聚合表 / 画像表     │
│ billing / provider / body   │
└──────────────┬─────────────┘
               ↓
┌────────────────────────────┐
│ 5. 展示与运营层              │
│ Dashboard / Report / API    │
│ 告警 / 客户画像 / 运营建议   │
└────────────────────────────┘
```

---

## 3. 需要改造的总体方向

改造分两类：

1. **Gateway / Publisher 侧轻改造**：保证事件事实可信、字段稳定、主键完整、schema 可演进。
2. **Kafka 后处理链路重建设**：清洗、标准化、落库、聚合、分析、画像和展示。

原则：

> Gateway 主链路只负责产生“可信事实”，不要在热路径里做复杂分析。

Gateway 不应该直接做：

- 用户画像。
- 意图分析。
- 动机分析。
- 毛利分析。
- AI 合理性评分。
- 复杂安全语义识别。

Gateway 应该继续做：

- 记录请求事实。
- 记录 token。
- 记录 Body 引用。
- 记录转发链路。
- 记录错误。
- 记录 labels。
- 记录 trace。
- 记录事件版本。

---

## 4. Gateway / Publisher 侧需要做的改造

## 4.1 Kafka Topic 规范化

建议 Kafka topic 按事件类型拆开，不要全部放入一个 topic。

原始事件 topic：

```text
gateway.request_events.v1
gateway.usage_events.v2
gateway.raw_body_events.v1
gateway.ops_events.v1
```

清洗后 topic：

```text
clean.request_facts.v1
clean.usage_facts.v1
clean.body_refs.v1
clean.ops_facts.v1
```

分析后 topic：

```text
analytics.billing_facts.v1
analytics.provider_health.v1
analytics.body_analysis.v1
analytics.security_analysis.v1
analytics.customer_profile.v1
```

好处：

- 原始数据和清洗数据分开。
- 清洗失败不会污染原始事件。
- 分析服务可以独立迭代。
- 方便重放 Kafka 做历史回算。

---

## 4.2 每个事件必须有稳定主键

后续必须保证以下字段稳定存在：

| 字段 | 用途 |
|---|---|
| `request_id` | 贯穿 RequestEvent / UsageEvent / RawBodyEvent 的 join key |
| `event_id` | 单事件去重 |
| `event_type` | 消费者分发 |
| `version` | schema 演进 |
| `occurred_at` / `ts` | 时间窗口统计 |
| `labels.tenant_id` | 租户归属 |
| `labels.workspace_id` | 工作区归属 |
| `labels.app_id` | 应用归属 |
| `key_id` | API Key 归属 |
| `end_user` | 终端用户归属 |

如果这些字段有时为空，下游清洗和分析会很困难。

---

## 4.3 ScopeAttrs / Labels 标准化

当前业务身份通过：

```text
ScopeAttrs -> Labels
```

透传。这种方式灵活，但如果不治理，容易出现 BI 口径混乱。

建议定义推荐标准 key：

```text
tenant_id
customer_id
workspace_id
app_id
department_id
cost_center
region
environment
business_line
```

建议命名规则：

```text
系统推荐字段：tenant_id / workspace_id / app_id / cost_center
业务自定义字段：usr.xxx
运营自定义字段：ops.xxx
```

避免下游同时出现：

```text
tenant_id
tenant
org_id
customer
customer_id
company_id
```

---

## 4.4 RawBody 存储策略

RawBody 不建议简单全量进入 Kafka。

推荐策略：

```text
Kafka 里放 RawBodyEvent 元数据
大 payload 放 S3 / MinIO / 文件存储
Kafka 里只放 payload_uri / sha256 / scrub_summary
```

当前代码中已有相关字段：

```text
PayloadStorage
PayloadInline
PayloadURI
PayloadSHA256
ScrubSummary
```

建议进一步明确：

- 默认只存脱敏后 payload。
- 大内容走对象存储。
- 敏感租户可以关闭 RawBody。
- Body 分析服务只读脱敏内容。
- 原文查看必须审计。

---

## 4.5 账单金额不要放在 Gateway 热路径计算

当前 gateway 的 `UsageEvent` 有 token 事实，但没有金额事实。

推荐方案是：

```text
UsageEvent
  + price_table
  + provider_cost_table
  + customer_plan
  -> BillingFact
```

也就是由下游 billing consumer 计算金额。

不建议 Gateway 直接计算金额，原因：

- gateway 不应该依赖复杂价格表。
- 套餐、折扣、汇率、成本版本逻辑复杂。
- 价格变更不应影响 gateway 发布。
- 历史账单需要可重算。
- 账单逻辑应该集中在 billing service。

建议新增下游事件或事实表：

```text
BillingFact
```

字段：

```text
request_id
tenant_id
workspace_id
app_id
key_id
model
provider
prompt_tokens
completion_tokens
total_tokens
billable_prompt_tokens
billable_completion_tokens
provider_cost
customer_charge
gross_profit
gross_margin
plan_id
price_version
cost_version
currency
calculated_at
```

---

## 5. DataOps 第一步：数据采集

当前已经有基础采集。

采集层包括：

```text
Gateway -> Kafka
Publisher -> Redis / 配置 / Kafka 或日志
RawBody -> Kafka + 对象存储
```

建议采集层输出 4 类原始事件：

| 原始事件 | 内容 | 对应 8 类数据 |
|---|---|---|
| `RequestEvent` | 请求、转发、错误、trace、attempt | 请求日志、转发日志、Provider 日志 |
| `UsageEvent` | token、model、provider、labels、settlement | Token 用量、账单基础 |
| `RawBodyEvent` | 请求 / 响应 Body 引用、脱敏信息 | Body 内容、安全日志 |
| `OpsEvent` | 平台级事件、健康降级、恢复、kill switch | Provider 日志、安全日志 |

采集层目标不是分析，而是确保：

- 不丢。
- 不重。
- 可重放。
- 可追踪。
- 可审计。

---

## 6. DataOps 第二步：数据清洗

Kafka 后面需要一个清洗服务，可以叫：

```text
gateway-data-cleaner
```

或者：

```text
event-normalizer
```

它消费 raw topic，输出 clean topic 或直接落库。

---

## 6.1 Schema 校验

每条事件进来先校验：

```text
event_type
version
event_id
request_id
timestamp
required fields
```

不合格的进入 dead letter topic：

```text
dlq.gateway_events
```

典型异常：

- `event_type` 为空。
- `version` 不支持。
- `request_id` 为空。
- `timestamp` 非法。
- JSON 解析失败。
- 字段类型错误。

---

## 6.2 去重

Kafka 可能重复投递，所以要按：

```text
event_id
```

去重。

对于 request 级别，也可以按：

```text
request_id + event_type
```

保证幂等写入。

落库时建议增加唯一约束：

```sql
unique(event_id)
unique(request_id, event_type)
```

具体要看事件是否是一请求一个事件。

---

## 6.3 时间标准化

统一生成：

```text
event_time
ingest_time
process_time
```

| 时间 | 含义 |
|---|---|
| `event_time` | 请求真实发生时间 |
| `ingest_time` | Kafka 消费到的时间 |
| `process_time` | 清洗完成时间 |

后续统计应该按 `event_time`，不是按消费时间。

---

## 6.4 Labels 标准化

把以下字段从 `labels` 中抽成顶层分析字段：

```text
labels.tenant_id
labels.workspace_id
labels.app_id
labels.cost_center
```

清洗后表里直接有：

```text
tenant_id
workspace_id
app_id
cost_center
region
environment
```

不要让 BI 每次都解析 map。

---

## 6.5 字段补齐和派生

清洗层可以补充以下字段：

```text
latency_ms = ended_at - started_at
gateway_overhead_ms = dispatch_us - forward_us
provider_latency_ms = forward_us / 1000
retry_count = len(attempts) - 1
fallback_from = fallback_chain[0]
fallback_to = fallback_chain[-1]
has_fallback = fallback_count > 0
has_reroute = reroute_count > 0
```

这些不需要都塞回 gateway，可以在清洗层派生。

---

## 6.6 RawBody 脱敏和引用清洗

RawBody 清洗分两步：

```text
RawBodyEvent
  -> PII scrub / policy check
  -> BodyAnalysis input
```

建议清洗后生成：

```text
clean_body_refs
```

字段：

```text
request_id
capture_kind
payload_storage
payload_uri
payload_sha256
payload_size_bytes
scrub_summary
has_pii
pii_types
truncated
content_type
```

注意：不要把原始 Body 直接放进通用分析表。

---

## 7. DataOps 第三步：数据分析

分析层建议拆成多个消费服务，不建议一个大服务全包。

---

## 7.1 Usage 分析服务

消费：

```text
clean.usage_facts
clean.request_facts
```

产出：

```text
analytics_usage_hourly
analytics_usage_daily
```

指标：

```text
request_count
success_count
failure_count
prompt_tokens
completion_tokens
total_tokens
cached_tokens
reasoning_tokens
avg_tokens_per_request
high_token_request_count
estimated_token_ratio
```

聚合维度：

```text
tenant_id
workspace_id
app_id
key_id
end_user
model
provider
hour/day
```

---

## 7.2 Billing 分析服务

消费：

```text
clean.usage_facts
price_table
provider_cost_table
customer_plan
```

产出：

```text
billing_facts
billing_daily
margin_daily
```

核心逻辑：

```text
token 用量
  -> 匹配 provider cost table
  -> 计算 provider_cost
  -> 匹配 customer price table / plan
  -> 计算 customer_charge
  -> 计算 gross_profit / gross_margin
```

输出字段：

```text
request_id
provider_cost
customer_charge
gross_profit
gross_margin
price_version
cost_version
plan_id
currency
```

这是 P0 优先级。

---

## 7.3 Provider 健康分析服务

消费：

```text
clean.request_facts
clean.ops_facts
```

产出：

```text
provider_health_minutely
provider_health_hourly
provider_sla_daily
```

指标：

```text
provider_success_rate
provider_error_rate
provider_timeout_rate
provider_429_rate
provider_5xx_rate
p50_latency
p95_latency
p99_latency
avg_ttfb
fallback_count
reroute_count
cb_skipped_count
degraded_event_count
recovered_event_count
```

聚合维度：

```text
provider
upstream_model
resolved_api_type
region
time_window
```

---

## 7.4 Body / 安全分析服务

消费：

```text
clean.body_refs
RawBody object storage
clean.request_facts
```

产出：

```text
body_analysis_result
security_analysis_result
```

Body 分析字段：

```text
request_id
request_summary
response_summary
topic
intent
task_type
business_scenario
motivation
duplicate_group_id
quality_score
ai_suitability_score
```

安全分析字段：

```text
request_id
risk_labels
risk_score
pii_detected
pii_types
prompt_injection_detected
jailbreak_detected
secret_leak_detected
tool_abuse_detected
evidence_refs
```

这一步必须异步做，不要放在 gateway 主链路。

---

## 7.5 用户画像 / 客户画像服务

消费：

```text
usage_daily
billing_daily
provider_sla_daily
body_analysis_result
security_analysis_result
```

产出：

```text
customer_profile_snapshot
user_profile_snapshot
customer_weekly_report
```

画像字段：

```text
tenant_id
profile_period
usage_stage
customer_profile_type
cost_sensitivity
quality_sensitivity
latency_sensitivity
risk_level
growth_potential
churn_risk
main_use_cases
recommended_actions
evidence_request_ids
```

画像不要强求实时，建议每日或每周生成。

---

## 8. DataOps 第四步：数据存储

Kafka 不是查询库，所以需要落地到不同存储。

| 数据类型 | 推荐存储 | 原因 |
|---|---|---|
| 原始事件 | Kafka + 对象存储 | 可重放、可追溯 |
| 明细事实 | ClickHouse | 高吞吐、适合时序聚合 |
| 聚合指标 | ClickHouse / PostgreSQL | Dashboard 查询快 |
| 画像结果 | PostgreSQL | 结构化、更新频率低 |
| RawBody 大 payload | S3 / MinIO | 成本低、可权限控制 |
| 配置 / 价格表 | PostgreSQL | 需要事务和版本 |
| 审计日志 | ClickHouse / PostgreSQL | 可查询、可留存 |

如果已有 ClickHouse，推荐形态：

```text
Kafka raw events
  -> cleaner
  -> ClickHouse fact tables
  -> materialized views / daily aggregates
  -> Dashboard API
```

---

## 9. 推荐表设计

## 9.1 明细事实表

```text
fact_requests
fact_usage
fact_raw_body_refs
fact_ops
```

## 9.2 分析结果表

```text
fact_billing
fact_body_analysis
fact_security_analysis
```

## 9.3 聚合表

```text
agg_usage_hourly
agg_usage_daily
agg_provider_health_hourly
agg_billing_daily
agg_customer_value_daily
```

## 9.4 画像表

```text
customer_profile_snapshot
user_profile_snapshot
customer_report_snapshot
```

---

## 10. 数据展示设计

建议不要一开始做一个大而全平台，而是拆成 5 个 Dashboard。

---

## 10.1 平台总览 Dashboard

面向：平台管理层 / 平台运营。

展示：

```text
总请求数
成功率
总 token
总收入
总成本
总毛利
活跃客户数
高风险客户数
Provider 健康排行
成本异常客户
```

---

## 10.2 客户画像 Dashboard

面向：平台运营 / 客户成功。

展示：

```text
客户使用阶段
客户主要使用场景
增长潜力
流失风险
成本敏感度
质量敏感度
风险等级
套餐升级建议
推荐运营动作
```

---

## 10.3 Usage Dashboard

面向：客户管理员 / 平台运营。

展示：

```text
token 趋势
请求趋势
模型分布
应用排行
API Key 排行
用户排行
高 token 请求
缓存节省
```

---

## 10.4 Provider Dashboard

面向：技术 / SRE。

展示：

```text
Provider 成功率
Provider 错误率
P95 / P99 延迟
TTFB
fallback 挽救率
reroute 次数
429 / 5xx / timeout 分布
key degraded / recovered
```

---

## 10.5 Billing Dashboard

面向：财务 / 商务。

展示：

```text
客户应收
Provider 成本
毛利
毛利率
亏损客户
高成本模型
套餐用量
折扣效果
价格优化建议
```

---

## 11. 实施路线图

建议不要一次性做完，分 4 个阶段。

---

## 11.1 阶段 1：Kafka 事件落成事实表

目标：

```text
Kafka -> Cleaner -> ClickHouse facts
```

要做：

- 消费 `RequestEvent`。
- 消费 `UsageEvent`。
- 消费 `RawBodyEvent`。
- 消费 `OpsEvent`。
- schema 校验。
- 去重。
- labels 标准化。
- 落 ClickHouse 明细表。
- 建基础查询 API。

产出：

```text
fact_requests
fact_usage
fact_raw_body_refs
fact_ops
```

这是基础，没有这一层后续都不好做。

---

## 11.2 阶段 2：Usage + Provider 分析

目标：

```text
基础观测 Dashboard 可用
```

要做：

- usage hourly / daily 聚合。
- provider health 聚合。
- fallback / reroute / retry 聚合。
- latency P50 / P95 / P99。
- cache token 节省量。
- 错误分布。

产出：

```text
agg_usage_daily
agg_provider_health_hourly
```

这一步能快速证明平台价值。

---

## 11.3 阶段 3：Billing 金额闭环

目标：

```text
能算钱、能看毛利
```

要做：

- 建价格表。
- 建 provider cost table。
- 建 customer plan table。
- 消费 usage facts。
- 生成 billing facts。
- 聚合客户账单和毛利。

产出：

```text
fact_billing
agg_billing_daily
agg_margin_daily
```

这是商业闭环，优先级很高。

---

## 11.4 阶段 4：Body 分析 + 用户画像

目标：

```text
从 Observability 系统升级为 Intelligence 系统
```

要做：

- RawBody 脱敏读取。
- request / response summary。
- topic / intent / task_type。
- risk_labels。
- AI suitability score。
- customer profile。
- weekly report。

产出：

```text
fact_body_analysis
fact_security_analysis
customer_profile_snapshot
customer_weekly_report
```

这一步最有差异化，但也最需要谨慎处理合规。

---

## 12. 当前最需要改造的点

如果只看最关键的，优先做以下 8 件事：

```text
1. 明确 Kafka topic 规范
2. 建 schema 校验和 DLQ
3. 建 event_id / request_id 去重机制
4. 把 labels 标准化成 tenant_id / workspace_id / app_id 等分析字段
5. 落 ClickHouse 明细事实表
6. 先做 Usage + Provider 聚合
7. 补 BillingFact，完成 provider_cost / customer_charge / gross_profit
8. 再做 BodyAnalysis / CustomerProfile
```

---

## 13. 是否需要改 Gateway 代码

需要，但不多。

Gateway 侧建议只做小改造：

| 改造 | 是否必要 | 说明 |
|---|---|---|
| Kafka topic 规范化 | 必要 | 不同事件分 topic |
| event schema 版本治理 | 必要 | 已有 version，但要形成消费约束 |
| labels key 规范 | 必要 | tenant_id / app_id 等必须稳定 |
| RawBody 开关和脱敏策略 | 必要 | 合规要求 |
| Billing 金额在 gateway 计算 | 不建议 | 放下游 billing service |
| Body AI 分析在 gateway 做 | 不建议 | 放异步 analysis service |
| 用户画像在 gateway 做 | 不建议 | 放离线 / 准实时分析层 |
| Provider 健康事件持久化 | 建议 | 便于长期 SLA 分析 |

---

## 14. 最推荐的落地形态

最终建议架构：

```text
Gateway
  -> Kafka raw topics
      -> Data Cleaner / Normalizer
          -> ClickHouse fact tables
          -> DLQ
      -> Billing Calculator
          -> BillingFact
      -> Provider Health Aggregator
          -> Provider SLA tables
      -> Body Analysis Worker
          -> BodyAnalysis / SecurityAnalysis
      -> Profile Generator
          -> CustomerProfile / Reports
      -> Dashboard API
          -> Portal / Ops Console
```

---

## 15. 最小可行版本建议

如果要做最小可行版本，建议先做：

```text
RequestEvent + UsageEvent + RequestEvent.Decision
  -> ClickHouse
  -> Usage Dashboard + Provider Dashboard + BillingFact
```

暂缓：

```text
RawBody 深度分析
用户画像
动机分析
AI 合理性评分
自动运营建议
```

原因：

- Usage 和 Provider 分析最快能证明平台价值。
- BillingFact 是商业闭环必须项。
- Body 分析和用户画像价值高，但合规和准确性要求更高，适合第二阶段。

---

## 16. 最终判断

你现在把数据放 Kafka 是正确的第一步，但 Kafka 后面必须补：

```text
清洗层
事实表
聚合表
分析服务
画像服务
展示 API
Dashboard
```

不要把所有分析都塞回 gateway。

最终目标应该是：

```text
Gateway 产事实
Kafka 承接流
Cleaner 做标准化
Analyzer 做业务分析
Profile 做画像
Dashboard 做展示和运营动作
```
