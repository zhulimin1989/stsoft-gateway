# UsageEvent V2 重设计 — 从"账单结果"到"扣款原始事实"

**日期**：2026-05-13
**状态**：historical design；当前终态以 `internal/observe/contracts/usage_event.schema.json` 和 `model.UsageEventVersion` 为准
**作者**：session-2026-05-13
**关联文档**：
- `2026-05-12-gateway-control-plane-contract.md`（V1 数控面契约，§三.2 事件流定义需要按本 spec 更新）
- `配额数据生命周期与治理_2026-05-06.md` §615（消费侧聚合需要 period/bucket 上下文）

---

## 一、问题陈述

现状（commit `57a590c` 时点）：

1. **UsageEvent / ErrorEvent / OpsEvent 不发**：builder 存在（`response/event_builder.go:43,163`、`observe/request_event_builder.go:163`），emit 接口存在（`observe/emitter.go:15`），但生产代码只有 `EmitRequestEvent` 真发——`dispatch/dispatch.go:561` 是唯一发射点。
2. **RequestEvent 曾短暂承担默认计费输入**：这是历史状态，当前终态已经降级为 audit/debug-only；billing 只消费 UsageEvent v2。
3. **UsageEvent V1 schema 错位**：`Spend / InputCost / OutputCost` 字段挂在结构体里（`model/events.go:146`）但 builder 不填（`event_builder.go:65`），消费侧读到 0 容易误解为"免费请求"。
4. **消费侧真正需要的字段反而缺**：`ReasoningTokens / CacheHitTokens / CacheWriteTokens / CacheMissTokens / CacheWriteTTL / EstimatedTotal / QuotaSettlement / PeriodID` 在 RequestContext / RequestEvent 都有，但 UsageEvent 没同步进去。
5. **路由事实没填**：UsageEvent 有 `Region / ActualModel / FallbackChain` 字段（`events.go:127-132`）但 `BuildUsageEvent` 不填（`event_builder.go:100`）。
6. **账期/扣款桶不清晰**：消费侧需要的 `billing_period / period_id / period_kind / policy_bindings` 没明确，导致每次写消费者都要重新猜分桶语义。

---

## 二、新责任划分

```
              gateway 负责                          consumer 负责
─────────────────────────────────────────────────────────────────────
  谁                BillingSubject              →   归属到 entitlement / 合同
  走哪条路          RoutingFact                 →   匹配 provider tariff
  消耗了什么        UsageFact (raw tokens)      →   按 tariff 算 cost
  哪个账期/桶       DeductionContext            →   ledger 入账
  请求形状          RequestShape                →   tariff dimension 匹配
  时间              Timing                      →   质量/SLO/告警
  提示（非权威）    Hints                       →   分支策略
```

**关键不变量**：
- gateway **不写** `spend / input_cost / output_cost` 这类 authoritative 金额字段
- gateway 的 estimated cost 只能以 `gateway_estimated_*_micros` 命名出现，明确是 hint
- 请求成功状态 (`status=success`) 不等价于"应当扣款"——区分 `is_idempotent_replay / disconnect_stage / token_source` 决定 consumer 的扣款分支

---

## 三、UsageEvent V2 schema

```go
type UsageEvent struct {
    // ── Identity ──────────────────────────────────────────────────
    EventID        string    `json:"event_id"`              // UUID, idempotent dedup
    RequestID      string    `json:"request_id"`            // 同请求关联
    Ts             int64     `json:"ts"`                    // Unix nanos
    SchemaVersion  int       `json:"schema_version"`        // = 2

    // ── BillingSubject — 归属 ─────────────────────────────────────
    TenantID          string             `json:"tenant_id"`
    WorkspaceID       string             `json:"workspace_id,omitempty"`
    AppID             string             `json:"app_id,omitempty"`
    KeyID             string             `json:"key_id"`
    KeyType           string             `json:"key_type,omitempty"`
    ParentKeyID       string             `json:"parent_key_id,omitempty"`
    EntitlementID     string             `json:"entitlement_id,omitempty"`
    EndUser           string             `json:"end_user,omitempty"`
    Labels            map[string]string  `json:"labels,omitempty"`            // rc.ScopeAttrs
    AllowanceBindings []AllowanceBinding `json:"allowance_bindings,omitempty"` // gw:allow:* lookup

    // ── RoutingFact — 实际走了哪条供给路径 ─────────────────────────
    RequestedModel    string   `json:"requested_model,omitempty"`     // 客户端原值
    ResolvedModel     string   `json:"resolved_model,omitempty"`      // alias/prefix 归一后
    ActualModel       string   `json:"actual_model,omitempty"`        // fallback 后最终服务的逻辑模型
    Provider          string   `json:"provider"`                      // canonical provider code
    UpstreamModel     string   `json:"upstream_model,omitempty"`
    ProviderAccountID string   `json:"provider_account_id,omitempty"` // ← 新增（事件里之前只有 AccountID 模糊）
    UpstreamKeyID     string   `json:"upstream_key_id,omitempty"`
    UpstreamKeyAlias  string   `json:"upstream_key_alias,omitempty"`
    Region            string   `json:"region,omitempty"`              // ← 之前定义了不填
    IsFallback        bool     `json:"is_fallback,omitempty"`
    FallbackCount     int      `json:"fallback_count,omitempty"`
    FallbackReason    string   `json:"fallback_reason,omitempty"`
    FallbackChain     []string `json:"fallback_chain,omitempty"`      // ← 之前定义了不填
    RoutingStrategy   string   `json:"routing_strategy,omitempty"`

    // ── UsageFact — 消耗了什么 ─────────────────────────────────────
    Status              string `json:"status"`                    // success / failure
    StatusCode          int    `json:"status_code"`
    FinishReason        string `json:"finish_reason,omitempty"`
    DisconnectStage    string `json:"disconnect_stage,omitempty"`
    TokenSource        string `json:"token_source"`               // provider / estimated
    PromptTokens       int    `json:"prompt_tokens"`
    CompletionTokens   int    `json:"completion_tokens"`
    TotalTokens        int    `json:"total_tokens"`
    ReasoningTokens    int    `json:"reasoning_tokens,omitempty"`   // ← P0 新增
    CacheHitTokens     int    `json:"cache_hit_tokens,omitempty"`   // ← P0 新增
    CacheWriteTokens   int    `json:"cache_write_tokens,omitempty"` // ← P0 新增
    CacheMissTokens    int    `json:"cache_miss_tokens,omitempty"`  // ← P0 新增
    CacheWriteTTL      string `json:"cache_write_ttl,omitempty"`    // ← P0 新增（opaque pass-through）
    EstimatedTotal     int    `json:"estimated_total_tokens,omitempty"` // ← P0 新增
    ResponseSizeBytes  int    `json:"response_size_bytes,omitempty"`
    IsStream           bool   `json:"is_stream"`

    // ── DeductionContext — 该扣到哪个账期/桶 ───────────────────────
    PeriodKind        string                   `json:"period_kind,omitempty"`     // day / month / lifetime
    PeriodID          string                   `json:"period_id,omitempty"`       // e.g. "202605"
    QuotaReserved     int                      `json:"quota_reserved,omitempty"`
    QuotaSettlement   string                   `json:"quota_settlement,omitempty"`// settled / pending / skipped
    PolicyBindings    []PolicyBindingFact      `json:"policy_bindings,omitempty"` // ← P1 新增

    // ── RequestShape — 帮助 consumer 选 tariff ────────────────────
    CallType        string         `json:"call_type"`                 // chat/embedding/image
    InboundProtocol string         `json:"inbound_protocol"`          // openai/anthropic/gemini/...
    APIPath         string         `json:"api_path"`
    MessageCount    int            `json:"message_count,omitempty"`
    HasToolCalls    bool           `json:"has_tool_calls,omitempty"`
    HasVision       bool           `json:"has_vision,omitempty"`
    ModelParameters map[string]any `json:"model_parameters,omitempty"`

    // ── Timing ────────────────────────────────────────────────────
    StartTime int64 `json:"start_time"` // Unix nanos
    EndTime   int64 `json:"end_time"`
    LatencyMs int64 `json:"latency_ms"`
    TTFBMs    int64 `json:"ttfb_ms,omitempty"`

    // ── Hints — 非权威，仅供 consumer 决策分支参考 ─────────────────
    IsIdempotentReplay bool   `json:"is_idempotent_replay,omitempty"`
    ChargeHint         string `json:"charge_hint,omitempty"` // normal / replay / pre_upstream_reject / partial_usage
    // gateway 估算金额 — 明示非权威，命名带 _hint 后缀
    GatewayEstimatedCostMicros int64 `json:"gateway_estimated_cost_micros_hint,omitempty"` // ← P2

    // ── Auth & 来源 ───────────────────────────────────────────────
    AuthCacheHit  string `json:"auth_cache_hit,omitempty"`
    RequesterIP   string `json:"requester_ip,omitempty"`
    UserAgent     string `json:"user_agent,omitempty"`
    AppName       string `json:"app_name,omitempty"`
    SessionID     string `json:"session_id,omitempty"`

    // ── Upstream correlation ──────────────────────────────────────
    UpstreamRequestID string `json:"upstream_request_id,omitempty"`
}

type PolicyBindingFact struct {
    PolicyID  string `json:"policy_id"`
    Scope     string `json:"scope"`     // tenant / workspace / key
    ScopeID   string `json:"scope_id"`
    Metric    string `json:"metric"`    // cost / tokens / requests
    PeriodID  string `json:"period_id,omitempty"`
}
```

---

## 四、字段优先级

| 优先级 | 字段 | 现状 | 必要性理由 |
|---|---|---|---|
| **P0** | reasoning_tokens | rc 有，UsageEvent 缺 | thinking-token 计费拼图 |
| **P0** | cache_hit_tokens / cache_write_tokens / cache_miss_tokens | rc 有，UsageEvent 缺 | cache 类成本分档 |
| **P0** | cache_write_ttl | rc 有，UsageEvent 缺 | Anthropic 1h cache TTL 价差档关键输入 |
| **P0** | estimated_total_tokens | rc 有，UsageEvent 缺 | 失败/中断请求的兜底计量 |
| **P0** | period_id / period_kind | 不存在 | 消费侧入账期决策 |
| **P0** | quota_settlement | rc 有，UsageEvent 缺 | settled/pending/skipped 三态决定 ledger 行为 |
| **P0** | actual_model | UsageEvent 定义了不填 | fallback 后真实计费模型 |
| **P0** | fallback_chain | UsageEvent 定义了不填 | 还原供给路径 |
| **P0** | region | UsageEvent 定义了不填 | 多区采购成本 |
| **P0** | provider_account_id | 不在 UsageEvent | 供应商账号粒度对账 |
| **P1** | policy_bindings[] | 不存在 | tariff_dimensions / 桶映射 |
| **P1** | charge_hint | 不存在 | replay / pre_upstream_reject 等扣款分支 |
| **P2** | gateway_estimated_cost_micros_hint | 不存在 | 仅作为对账参考，不当真值 |
| **删/标 deprecated** | spend / input_cost / output_cost | 字段在但未填 | 误导：网关不算钱 |

---

## 五、RequestEvent 命运

不删，不动。RequestEvent 仍然是网关内部 / SRE 可见的"深度可观测"事件：
- `decision.steps[]` / `attempts[]` / `alerts[]` 留在 RequestEvent
- 流量尖峰时 RequestEvent 可以采样/降级，UsageEvent 必须全量

终态两个事件并存：
- **UsageEvent V2** → billing / reporting consumer 消费，是计费唯一权威
- **RequestEvent** → reporting only consumer（可选）/ SRE dashboard / decision audit，audit/debug-only

未来如果 RequestEvent 与 UsageEvent V2 字段重叠过多，可以考虑 RequestEvent 只承载差量（decision/attempt/alert/trace）。

---

## 六、消费侧判定链（gateway 不参与）

```
1. event_id 去重
2. tenant_id / workspace_id / app_id / key_id / labels / entitlement_id / allowance_bindings
   → 查"用户侧归属"
3. provider / upstream_model / provider_account_id / region / cache_write_ttl
   → 查"采购侧定价"（model_tariffs + model_tariff_rules）
4. prompt_tokens / completion_tokens / reasoning_tokens / cache_* tokens
   → 按 tariff 算 cost (nano-USD)
5. period_kind + period_id + policy_bindings[]
   → 决定落到哪个账期 / 哪个 quota bucket
6. is_idempotent_replay / status / disconnect_stage / token_source / charge_hint
   → 扣款策略分支：
     - replay → 跳过扣款
     - pre_upstream_reject → 跳过 token 扣款，可能扣 request count
     - disconnect_stage=stream_mid + token_source=estimated → 谨慎扣款
     - normal → 走正常路径
```

---

## 七、Migration

### 7.1 Gateway 侧改动

1. `internal/model/events.go`：
   - UsageEvent 加 P0/P1/P2 字段
   - `Spend / InputCost / OutputCost` 加 deprecated 注释，保留字段（兼容）但不再填
   - `SchemaVersion=2` 常量
2. `internal/response/event_builder.go`：
   - `BuildUsageEvent` 填齐 P0/P1 字段（从 rc + rc.Meta）
   - 新建 `inferChargeHint(rc)` 工具函数
3. `internal/dispatch/dispatch.go::postProcess`：
   - 增加 `observe.EmitUsageEvent(...)` 调用，与 EmitRequestEvent 并列
   - 失败请求（status=failure）继续发 UsageEvent V2（不再单发 ErrorEvent）

### 7.2 Billing 消费侧改动

1. 消费方从 `internal/observe/contracts/usage_event.schema.json` 同步 schema。
2. 消费方以 `(event_type="usage", version="v2")` 路由 decoder。
3. billing 按 UsageEvent V2 的 token / provider / model / labels / settlement 字段与 tariff 表计算 cost。
4. RequestEvent 只允许作为 audit/debug join，不作为扣费或 ledger 入账权威。

### 7.3 Contract 更新

`docs/2026-05-12-gateway-control-plane-contract.md` §三.2 更新：
- `gateway.usage_events` 流：消费侧 billing + reporting（之前已写）；schema 引用本 spec V2
- `gateway.error_events` / `gateway.health_events` 标 deprecated
- `gateway.request_events` 加入流定义：消费侧 reporting + SRE（深度可观测）

---

## 八、不变量

| ID | 不变量 | 验收 |
|---|---|---|
| INV-U1 | gateway 代码不出现 spend / input_cost / output_cost 的写入 | grep `(InputCost\|OutputCost\|Spend)\s*=` 在 `internal/response/` 0 命中 |
| INV-U2 | UsageEvent V2 不含 `currency` / `tariff` / `nano` / `micro` 字段 | grep schema |
| INV-U3 | 所有 P0 字段必填（已知值不为零时） | builder unit test |
| INV-U4 | UsageEvent + RequestEvent 共用同一 EventID 不允许（独立去重） | 两个 builder 独立 uuid.New() |
| INV-U5 | UsageEvent.charge_hint ∈ {normal, replay, pre_upstream_reject, partial_usage} | enum 校验 |
| INV-U6 | UsageEvent.SchemaVersion == 2 | 常量 |

---

## 九、Out of Scope（本期不做）

- DLQ / poison message handling（gatewayevents 已有 poison.go）
- 历史 UsageEvent V1 schema 兼容反序列化（V1 没真用过，不存在历史数据）
- 控制面的 cost 计算逻辑（属于 tariff-multi-tier 工作）

---

## 十、Open Questions

1. `charge_hint = pre_upstream_reject` 与 `status=failure` 的关系：失败请求是不是都 → pre_upstream_reject？建议：只有上游连接前就拒（auth/quota/routing reject）算 pre_upstream_reject；上游已发起的失败照样发 UsageEvent，由 consumer 看 disconnect_stage / token_source 决定。
2. `gateway_estimated_cost_micros_hint` 是否真的有人用？如果只是 P2 摆设，建议直接不加，保持 schema 干净。
3. UsageEvent.AppName / SessionID / RequesterIP / UserAgent 等"软元数据"——消费侧 reporting 需要，但跟 billing 无关。是否拆到一个嵌套 `client_context` 字段？或者保留扁平？倾向保留扁平（嵌套结构会让消费侧 SDK 麻烦）。
