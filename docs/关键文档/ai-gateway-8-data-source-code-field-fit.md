# AI Gateway 8 类采集数据与现有代码字段匹配度分析

> 分析对象：`tokenplatform-gateway`、`tokenplatform-publisher`。  
> 分析目的：检查当前代码字段对“8 类采集数据”的覆盖情况，识别已具备能力、字段缺口和后续建设优先级。  
> 结论：当前代码已经具备较完整的 AI Gateway 观测事实层，但还没有完整具备 AI Gateway Intelligence 分析层。

---

## 1. 总体结论

从代码看，`tokenplatform-gateway` 已经比较完整地具备以下能力：

- 请求日志采集。
- Token 用量采集。
- Raw Body 四方向捕获。
- 转发链路记录。
- Provider 单请求维度的错误、延迟和 attempt 记录。
- 平台级 OpsEvent。

`tokenplatform-publisher` 主要提供控制面输入：

- KeyMeta。
- ScopeAttrs。
- GuardrailPolicy。
- RouteConfig。
- Provider / KeyPool 配置。
- KeyBalance 余额开关。

但是，当前还明显缺少：

- 完整账单金额字段。
- AI 内容语义分析字段。
- 安全语义分析字段。
- 用户画像与平台画像结果字段。

一句话总结：

```text
已有：RequestEvent / UsageEvent / RawBodyEvent / OpsEvent
缺少：BillingEvent / SecurityAnalysisEvent / BodyAnalysisResult / CustomerProfile
```

---

## 2. 总览匹配度

| 8 类采集数据 | 当前代码匹配度 | 主要来源 | 结论 |
|---|---:|---|---|
| 1. 请求日志 | **90%** | gateway `RequestEvent` | 已经很完整，customer_id 这类业务字段通过 `labels/scope_attrs` 承载 |
| 2. Token 用量 | **85%** | gateway `UsageEvent` | token 主字段完整，cache/reasoning/media 走 `TokenExtras`，金额类还没有 |
| 3. Body 内容 | **70%** | gateway `RawBodyEvent` + `StandardRequest` | 原始 Body 捕获能力强，但语义标签、摘要、意图分析还没有 |
| 4. 转发日志 | **85%** | gateway `RequestEvent.Decision/Attempts/Trace` | fallback、reroute、attempt、trace 很强，部分字段需聚合成指标 |
| 5. Provider 日志 | **75%** | gateway `Attempts` + `OpsEvent` + runtime health | 单请求 Provider 失败和延迟较完整，长期健康事件持久化还不够 |
| 6. 账单日志 | **35%** | gateway `UsageEvent` + publisher `KeyBalance` | 只有计费基础事实，缺 provider_cost / customer_charge / gross_profit / plan_id |
| 7. 安全日志 | **55%** | gateway `Guardrail/PolicyGate` + `ScrubSummary` + publisher security config | 有策略拦截和脱敏统计，但缺 PII / risk_labels / 安全分析结果 |
| 8. 分析结果 | **5%** | 暂无独立分析服务 | topic、intent、profile、ai_suitability_score 基本没有落地 |

匹配度热力图：

```text
请求日志        █████████░ 90%
Token 用量      ████████░░ 85%
Body 内容       ███████░░░ 70%
转发日志        ████████░░ 85%
Provider 日志   ███████░░░ 75%
账单日志        ███░░░░░░░ 35%
安全日志        █████░░░░░ 55%
分析结果        ░░░░░░░░░░ 5%
```

---

## 3. 代码中的核心事件与模型

| 模块 / 结构 | 当前作用 | 对应 8 类数据 |
|---|---|---|
| `RequestEvent` | 请求生命周期、路由、错误、trace、attempt | 请求日志、转发日志、Provider 日志、安全日志 |
| `UsageEvent` | token、模型、provider、key、labels、quota settlement | Token 用量、账单基础数据 |
| `RawBodyEvent` | 四方向 Body 捕获、脱敏、外部存储、SSE frame | Body 内容、安全日志 |
| `OpsEvent` | 平台级事件、provider key degraded/recovered、kill switch | Provider 日志、安全日志 |
| `RequestContext` | 请求全生命周期上下文 | 所有 gateway 事件的源头 |
| `StandardRequest` | 标准化请求体 | Body 内容、工具调用、参数分析 |
| `KeyMeta.ScopeAttrs` | 业务归因维度 | 请求日志、Usage、Billing |
| `GuardrailPolicy` | 内容 / 形态限制 | 安全日志 |
| `RouteConfig / RouteEntry` | 模型路由配置 | 转发日志、Provider 日志 |
| `KeyPool` | Provider key 池 | Provider 日志 |
| `KeyBalance` | 余额开关 | Billing 基础控制 |

---

## 4. 请求日志匹配度

### 4.1 文档期望字段

```text
request_id、customer_id、api_key、model、provider、timestamp
```

### 4.2 代码中已有字段

主要来源：

- `tokenplatform-gateway/internal/model/request_events.go`
- `tokenplatform-gateway/internal/observe/request_event_builder.go`
- `tokenplatform-gateway/internal/model/request_context.go`

| 文档字段 | 代码字段 | 匹配情况 |
|---|---|---|
| request_id | `RequestEvent.RequestID` / `UsageEvent.RequestID` | ✅ 已有 |
| customer_id | `RequestEvent.Base.Labels` / `UsageEvent.Labels` | ⚠️ 通过 `scope_attrs` 间接承载 |
| api_key | `KeyID` | ✅ 有内部 key id，不暴露原始 key |
| model | `RequestedModel` / `ServedModel` / `Model` | ✅ 已有 |
| provider | `ProviderID` / `Provider` | ✅ 已有 |
| timestamp | `OccurredAt` / `Ts` / `StartTime` / `EndTime` | ✅ 已有 |
| user_id | `EndUser` | ✅ 已有 |
| app_id | `Labels["app_id"]` 或 `AppName` | ⚠️ 有，但不是强 schema |
| session_id | `SessionID` | ✅ 已有 |
| client_ip | `RequesterIP` / `ClientIP` | ✅ 已有 |
| user_agent | `UserAgent` | ✅ 已有 |

### 4.3 匹配度判断

**90%**

请求日志是当前最完整的一类。

业务归因链路如下：

```text
customer_id / tenant_id / workspace_id / app_id
  -> publisher KeyMeta.ScopeAttrs
  -> gateway RequestContext.ScopeAttrs
  -> RequestEvent.Base.Labels
  -> UsageEvent.Labels
```

### 4.4 主要缺口

| 缺口 | 影响 |
|---|---|
| `customer_id` 没有独立顶层字段 | 下游 BI 需要约定 `labels.customer_id` 或 `labels.tenant_id` |
| `api_key` 只有 `key_id`，不会保留原始 key | 安全上合理，但文档不要写成原始 api_key |
| 业务维度依赖 publisher 传入 `scope_attrs` | 如果控制面没传，gateway 不会自己知道客户组织结构 |

---

## 5. Token 用量匹配度

### 5.1 文档期望字段

```text
prompt_tokens、completion_tokens、cached_tokens、reasoning_tokens
```

### 5.2 代码中已有字段

主要来源：

- `tokenplatform-gateway/internal/model/events.go`
- `tokenplatform-gateway/internal/observe/event_builders.go`
- `tokenplatform-gateway/internal/response/usage_extractor.go`

| 文档字段 | 代码字段 | 匹配情况 |
|---|---|---|
| prompt_tokens | `UsageEvent.PromptTokens` | ✅ 已有 |
| completion_tokens | `UsageEvent.CompletionTokens` | ✅ 已有 |
| total_tokens | `UsageEvent.TotalTokens` | ✅ 已有 |
| cached_tokens | `UsageEvent.TokenExtras["cache_hit_tokens"]` 等 | ✅ 有，但在 map 中 |
| reasoning_tokens | `UsageEvent.TokenExtras["reasoning_tokens"]` 或 provider 原生 key | ✅ 有，但在 map 中 |
| token_source | `UsageEvent.TokenSource` | ✅ 已有 |
| estimated_total | `UsageEvent.EstimatedTotal` | ✅ 已有 |
| model | `UsageEvent.Model` | ✅ 已有 |
| provider | `UsageEvent.Provider` | ✅ 已有 |
| upstream_model | `UsageEvent.UpstreamModel` | ✅ 已有 |
| native token extras | `TokenExtras` / `VendorExtras` | ✅ 已有 |
| start_time / end_time | `StartTime` / `EndTime` | ✅ 已有 |

### 5.3 匹配度判断

**85%**

Token 用量基础较完整。`TokenExtras` 可以承载：

- cache token。
- reasoning token。
- audio token。
- modality token。
- Gemini / Anthropic / OpenAI 各类 vendor 原生 token。

### 5.4 主要缺口

| 缺口 | 影响 |
|---|---|
| `cached_tokens`、`reasoning_tokens` 没有独立顶层字段 | 下游消费要理解 `TokenExtras` key 约定 |
| 没有 `cache_saved_cost` | 只能知道省了多少 token，不知道省了多少钱 |
| 没有 `billable_prompt_tokens` / `billable_completion_tokens` | usage 和 billing 还没完全分离 |
| 没有 provider 原生 token 的统一命名层 | OpenRouter 风格的 native token 查询体验还不够直接 |

---

## 6. Body 内容匹配度

### 6.1 文档期望字段

```text
system、user、assistant、tool_calls、response body
```

### 6.2 代码中已有字段

主要来源：

- `tokenplatform-gateway/internal/model/raw_body_event.go`
- `tokenplatform-gateway/internal/model/standard.go`
- `tokenplatform-gateway/internal/observe/raw_body_capture.go`
- `tokenplatform-gateway/internal/upstream/transport.go`
- `tokenplatform-gateway/internal/upstream/sse_transport.go`

| 文档字段 | 代码字段 | 匹配情况 |
|---|---|---|
| system | `StandardRequest.Messages` 或 RawBody | ✅ 可解析 / 可捕获 |
| user | `StandardRequest.Messages` 或 RawBody | ✅ 可解析 / 可捕获 |
| assistant | response RawBody / stream frame | ✅ 可捕获 |
| tool_calls | `StandardRequest.Tools` / `HasToolCalls` / RawBody | ✅ 有 |
| response body | `RawBodyEvent` | ✅ 有 |
| client_request | `RawBodyCaptureClientRequest` | ✅ 有 |
| upstream_request | `RawBodyCaptureUpstreamRequest` | ✅ 有 |
| upstream_response | `RawBodyCaptureUpstreamResponse` | ✅ 有 |
| client_response | `RawBodyCaptureClientResponse` | ✅ 有 |
| scrub_summary | `RawBodyEvent.ScrubSummary` | ✅ 有 |
| payload sha256 | `PayloadSHA256` | ✅ 有 |
| external storage | `PayloadURI` / `PayloadStorage` | ✅ 有 |
| SSE frame | `FrameSeq` / `FrameCount` / `AggregateEventID` | ✅ 有 |

### 6.3 匹配度判断

**70%**

Body 原始采集能力较强，已经支持四方向捕获：

```text
client_request
upstream_request
upstream_response
client_response
```

但“任务分类、动机分析、风险识别”属于后续 AI 分析层。目前代码主要做到采集、脱敏、存储、引用，还没有做到语义理解。

### 6.4 主要缺口

| 缺口 | 影响 |
|---|---|
| 没有 `request_summary` | 不能直接用于运营看板 |
| 没有 `response_summary` | 不能直接做内容摘要报告 |
| 没有 `topic` | 不能做主题分布 |
| 没有 `intent` | 不能做意图分析 |
| 没有 `task_type` | 不能判断客服 / 代码 / 摘要 / Agent |
| 没有 `motivation` | 不能做动机分析 |
| 没有 `quality_score` | 不能评估回答质量 |
| 没有 `ai_suitability_score` | 不能判断是否适合用 AI |
| 没有结构化 `risk_labels` | 只有脱敏统计和 guardrail 结果，不是完整风险标签 |

---

## 7. 转发日志匹配度

### 7.1 文档期望字段

```text
route_strategy、fallback_from、fallback_to、retry_count
```

### 7.2 代码中已有字段

主要来源：

- `tokenplatform-gateway/internal/model/request_events.go`
- `tokenplatform-gateway/internal/model/request_context.go`
- `tokenplatform-gateway/internal/observe/request_event_builder.go`
- `tokenplatform-gateway/internal/model/attempt.go`

| 文档字段 | 代码字段 | 匹配情况 |
|---|---|---|
| route_strategy | `Decision.RoutingStrategy` / `RoutePolicyStrategy` | ✅ 已有 |
| routing_reason | `Decision.RoutingReason` | ✅ 已有 |
| fallback_count | `Decision.FallbackCount` | ✅ 已有 |
| fallback_reason | `Decision.FallbackReason` | ✅ 已有 |
| fallback_reason_chain | `Decision.FallbackReasonChain` | ✅ 已有，强项 |
| fallback_chain | `Decision.FallbackChain` | ✅ 已有，强项 |
| reroute_count | `Decision.RerouteCount` | ✅ 已有 |
| reroute_chain | `Decision.RerouteChain` | ✅ 已有，强项 |
| attempts | `Decision.Attempts[]` | ✅ 已有 |
| retry_count | 可由 `Attempts` 聚合 | ⚠️ 没有顶层字段 |
| latency | `Attempt.LatencyMs` / `Trace` | ✅ 已有 |
| ttfb | `Attempt.TTFBMs` / `Usage.TTFBMs` | ✅ 已有 |
| error_class | `Attempt.ErrorClass` | ✅ 已有 |
| provider_code | `Attempt.ProviderCode` | ✅ 已有 |
| gateway trace | `RequestEvent.Trace` | ✅ 已有，强项 |

### 7.3 匹配度判断

**85%**

转发日志是当前代码最有差异化的部分之一，尤其是：

- `FallbackReasonChain`。
- `FallbackChain`。
- `RerouteChain`。
- `Attempts[]`。
- `ModuleTrace`。

### 7.4 主要缺口

| 缺口 | 影响 |
|---|---|
| 没有直接的 `fallback_from` / `fallback_to` 顶层字段 | 需要从 `FallbackChain` 推导 |
| 没有直接的 `retry_count` 顶层字段 | 需要从 `Attempts` 计算 |
| 没有直接的 `latency_gateway_ms` / `latency_provider_ms` | 有 trace，但还需要计算层 |
| 没有平台价值聚合指标 | 如 fallback 挽救率、缓存节省率、重试收益 |

---

## 8. Provider 日志匹配度

### 8.1 文档期望字段

```text
provider_status、latency、error_code、rate_limit
```

### 8.2 代码中已有字段

主要来源：

- `tokenplatform-gateway/internal/model/request_events.go`
- `tokenplatform-gateway/internal/model/attempt.go`
- `tokenplatform-gateway/internal/runtime/auth_health.go`
- `tokenplatform-gateway/internal/runtime/scoped_cb.go`
- `tokenplatform-gateway/internal/model/request_events.go` 中的 `OpsEvent`
- `tokenplatform-publisher/internal/types/dataplane.go` 中的 Provider / Route / KeyPool 配置

| 文档字段 | 代码字段 | 匹配情况 |
|---|---|---|
| provider | `ProviderID` | ✅ 已有 |
| upstream_model | `UpstreamModel` | ✅ 已有 |
| upstream_key_id | `UpstreamKeyID` | ✅ 已有 |
| upstream_key_alias | `UpstreamKeyAlias` | ✅ 已有 |
| latency | `Attempt.LatencyMs` / `Trace.ForwardUs` | ✅ 已有 |
| ttfb | `Attempt.TTFBMs` | ✅ 已有 |
| error_code | `ProviderCode` / `ErrorClass` / `ErrorScope` / `ProviderType` | ✅ 已有 |
| rate_limit | 429 / `RetryAfterMs` / `ErrorClass` | ✅ 部分已有 |
| provider_status | RouteEntry / KeyPool status | ⚠️ 配置态有，运行态弱 |
| health event | `OpsEvent` 中 key degraded / recovered | ⚠️ 有事件，但不是完整 Provider 健康时序模型 |
| circuit breaker | `CBSkippedCount` / scoped CB runtime | ⚠️ 有运行态，但持久化分析有限 |

### 8.3 匹配度判断

**75%**

单请求维度的 Provider 行为比较完整：

- 哪个 Provider。
- 哪个 upstream model。
- 哪个 key。
- 延迟多少。
- 是否失败。
- 失败类型。
- 是否 retry / fallback。

但长期 Provider 健康分析还不够产品化。

### 8.4 主要缺口

| 缺口 | 影响 |
|---|---|
| `provider_status` 不是稳定的事件字段 | 无法直接做 Provider 状态时间线 |
| 健康检查结果缺少持久化明细 | 难做按时间维度的健康分析 |
| 没有 Provider 级 SLA 聚合表 | 需要离线计算 |
| 没有 Provider 成本字段 | Provider 健康和商业成本还没打通 |
| rate_limit 主要靠错误码 / RetryAfter 推断 | 缺少标准化 `rate_limit_hit` 字段 |

---

## 9. 账单日志匹配度

### 9.1 文档期望字段

```text
provider_cost、customer_charge、gross_profit、plan_id
```

### 9.2 代码中已有字段

主要来源：

- `tokenplatform-gateway/internal/model/events.go`
- `tokenplatform-gateway/internal/observe/event_builders.go`
- `tokenplatform-publisher/internal/api/billing_handlers.go`
- `tokenplatform-publisher/internal/publisher/impl.go`
- `tokenplatform-gateway/internal/auth/balance_gate.go`

| 文档字段 | 代码字段 | 匹配情况 |
|---|---|---|
| billable tokens | `UsageEvent.PromptTokens` / `CompletionTokens` / `TotalTokens` | ✅ 基础有 |
| model | `UsageEvent.Model` | ✅ 有 |
| provider | `UsageEvent.Provider` | ✅ 有 |
| upstream_model | `UsageEvent.UpstreamModel` | ✅ 有 |
| token_source | `UsageEvent.TokenSource` | ✅ 有 |
| quota_settlement | `UsageEvent.QuotaSettlement` | ✅ 有 |
| key balance | publisher `SetKeyBalance` / gateway `BalanceGate` | ✅ 有余额开关 |
| provider_cost | 无 | ❌ 缺失 |
| customer_charge | 无 | ❌ 缺失 |
| gross_profit | 无 | ❌ 缺失 |
| gross_margin | 无 | ❌ 缺失 |
| plan_id | 无明确字段 | ❌ 缺失 |
| price_version | 无 | ❌ 缺失 |
| billing_account_id | 无 | ❌ 缺失 |

### 9.3 匹配度判断

**35%**

当前代码具备的是“计费用事实”和“余额准入控制”，不是完整账单日志。

现在可以回答：

```text
这个请求用了多少 token
用了哪个模型
走了哪个 provider
是否成功
是否完成 quota settlement
这个 key 当前有没有余额
```

但还不能直接回答：

```text
这个请求供应商成本多少钱
客户应收多少钱
平台毛利多少钱
属于哪个套餐
使用哪个价格版本
这个客户是否亏损
```

### 9.4 主要缺口

| 缺口 | 优先级 | 原因 |
|---|---|---|
| `provider_cost` | P0 | 没有成本就无法做毛利 |
| `customer_charge` | P0 | 没有应收就无法做账单 |
| `gross_profit` | P0 | 平台经营分析无法成立 |
| `gross_margin` | P0 | 无法识别亏损客户 |
| `plan_id` | P1 | 无法按套餐分析 |
| `price_version` | P1 | 历史账单不可复算 |
| `billing_account_id` | P1 | 企业账单归属不清 |
| `currency` | P1 | 多币种不可扩展 |

---

## 10. 安全日志匹配度

### 10.1 文档期望字段

```text
risk_labels、pii_detected、policy_result、guardrail_result
```

### 10.2 代码中已有字段

主要来源：

- `tokenplatform-gateway/internal/auth/guardrail_checker.go`
- `tokenplatform-gateway/internal/auth/unified_policy_gate.go`
- `tokenplatform-gateway/internal/model/request_events.go`
- `tokenplatform-gateway/internal/model/raw_body_event.go`
- `tokenplatform-publisher/internal/types/dataplane.go`
- `tokenplatform-publisher/internal/publisher/impl.go` security 相关能力

| 文档字段 | 代码字段 | 匹配情况 |
|---|---|---|
| policy_result | `Decision.PolicyGate` / `ProviderGate` | ✅ 已有 |
| matched_policies | `Decision.MatchedPolicies` | ✅ 已有 |
| guardrail_result | guardrail reject code / `FailureRejectAttrs` | ⚠️ 有结果，但没有独立 guardrail_result 字段 |
| max_messages | `GuardrailPolicy.MaxMessages` | ✅ 有 |
| max_output_tokens | `GuardrailPolicy.MaxOutputTokens` | ✅ 有 |
| allow_tools | `GuardrailPolicy.AllowTools` | ✅ 有 |
| allow_vision | `GuardrailPolicy.AllowVision` | ✅ 有 |
| pii_detected | `RawBodyEvent.ScrubSummary` 可间接表达 | ⚠️ 不是标准字段 |
| risk_labels | 无 | ❌ 缺失 |
| prompt injection | 无结构化字段 | ❌ 缺失 |
| abuse / 滥用标签 | 部分 IP / revoked key 机制 | ⚠️ 不完整 |
| audit log | `OpsEvent` / request event / publisher access log | ⚠️ 分散存在 |

### 10.3 匹配度判断

**55%**

安全日志目前主要是“策略拦截 + guardrail + 脱敏统计”，还不是完整的“AI 安全风险分析”。

已有能力偏规则型：

- key 是否可用。
- IP 是否允许。
- 模型是否允许。
- 是否超过 max messages。
- 是否超过 max output tokens。
- 是否允许 tool。
- 是否允许 vision。
- 是否命中 rate limit / concurrency。
- 是否通过 policy gate。

缺的是内容语义型安全：

- PII 类型。
- prompt injection。
- 密钥泄露。
- 越权请求。
- 医疗 / 法律 / 财务高风险。
- jailbreak。
- tool abuse。
- data exfiltration。

### 10.4 主要缺口

| 缺口 | 影响 |
|---|---|
| 没有标准 `risk_labels` | 无法做风险画像 |
| 没有标准 `pii_detected` | 只能从 `ScrubSummary` 间接判断 |
| 没有 `pii_types` | 不知道是手机号、邮箱、身份证还是 key |
| 没有 `prompt_injection_detected` | 无法做 LLM 安全分析 |
| 没有 `guardrail_result` 独立结构 | 只能从 error / decision attrs 推断 |
| 没有安全分析服务 | 无法对 Body 做语义风险识别 |

---

## 11. 分析结果匹配度

### 11.1 文档期望字段

```text
topic、intent、profile、ai_suitability_score
```

### 11.2 代码中已有字段

目前 gateway / publisher 中基本没有独立分析结果模型。

暂未看到类似下面的结构化字段：

```text
topic
intent
task_type
business_scenario
motivation
profile
ai_suitability_score
quality_score
churn_risk
growth_potential
customer_profile_type
```

### 11.3 匹配度判断

**5%**

当前代码提供的是“原始事实层”：

```text
RequestEvent
UsageEvent
RawBodyEvent
OpsEvent
```

但还没有“智能分析结果层”：

```text
BodyAnalysisResult
UserProfile
CustomerProfile
AISuitabilityScore
RiskAnalysisResult
PlatformValueReport
```

### 11.4 主要缺口

| 缺口 | 影响 |
|---|---|
| 没有 topic / intent | 无法做业务场景分析 |
| 没有 task_type | 无法区分客服、代码、摘要、Agent |
| 没有 profile | 无法形成用户画像 |
| 没有 ai_suitability_score | 无法判断是否合理使用 AI |
| 没有 quality_score | 无法做响应质量分析 |
| 没有 churn_risk / growth_potential | 无法服务运营动作 |
| 没有分析结果存储表 / event | 无法沉淀画像结果 |

---

## 12. 已经比较强的部分

当前代码已经强在以下方面。

### 12.1 请求事实完整

已有：

- request_id。
- key_id。
- labels。
- model。
- provider。
- status。
- latency。
- error。

### 12.2 Token metering 完整

已有：

- prompt tokens。
- completion tokens。
- total tokens。
- token_source。
- token_extras。
- vendor_extras。

### 12.3 转发链路很强

已有：

- fallback chain。
- fallback reason chain。
- reroute chain。
- attempts。
- trace。

### 12.4 RawBody 捕获设计比较完整

已有：

- client request。
- upstream request。
- upstream response。
- client response。
- scrub summary。
- external storage。
- SSE hybrid。

---

## 13. 当前最弱的部分

### 13.1 Billing 金额字段

缺少：

- provider_cost。
- customer_charge。
- gross_profit。
- gross_margin。

### 13.2 AI 语义分析字段

缺少：

- topic。
- intent。
- task_type。
- motivation。
- ai_suitability_score。

### 13.3 安全语义字段

缺少：

- risk_labels。
- pii_detected 标准字段。
- prompt_injection_detected。
- content risk 分类。

---

## 14. 建设优先级建议

## 14.1 P0：先补 Billing 金额闭环

建议新增或下游派生：

```text
provider_cost
customer_charge
gross_profit
gross_margin
price_version
cost_version
billing_account_id
plan_id
currency
```

原因：这是当前 8 类数据里匹配度最低、但商业价值最高的一类。

---

## 14.2 P1：补安全分析结构化字段

建议新增分析结果或安全事件字段：

```text
risk_labels
pii_detected
pii_types
prompt_injection_detected
guardrail_result
policy_result
risk_score
risk_evidence_ref
```

注意：这些不一定要进入 gateway 热路径，可以异步从 `RawBodyEvent` 分析后生成。

---

## 14.3 P2：补 Body 语义分析结果

建议异步生成：

```text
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

这部分不要放进 gateway 主链路，适合单独做 `analysis-service`。

---

## 14.4 P3：补用户画像结果

建议独立存储：

```text
customer_profile_type
usage_stage
cost_sensitivity
quality_sensitivity
latency_sensitivity
risk_level
growth_potential
churn_risk
recommended_actions
evidence_request_ids
```

这个应该从 Usage + Body + Provider + Billing 综合生成。

---

## 15. 最终判断

如果按文档里的 8 个采集数据类别来对代码做匹配：

```text
gateway 已经覆盖：请求日志、Token 用量、Body 内容、转发日志、Provider 日志的大部分原始事实。
publisher 已经覆盖：业务身份、路由配置、Guardrail 配置、余额开关这些控制面输入。
当前明显缺失：账单金额、AI 语义分析、安全语义分析、用户画像结果。
```

最准确的评价是：

> 当前代码已经具备“AI Gateway 观测事实层”，但还没有完整具备“AI Gateway Intelligence 分析层”。
