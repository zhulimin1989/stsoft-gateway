# 网关事件契约 — Billing 对接说明（2026-05-14，2026-05-16 校对）

> 本文档面向 **billing / cost 计算开发人员**，列出 billing 从网关拿到哪些事件、每个字段什么含义、什么时候发、什么情况下应该 / 不应该计费。
>
> JSON Schema 真值位于 `gateway/internal/observe/contracts/*.schema.json`，由 `schema_contract_test` 强制 lockstep。本文档是字段语义解释，schema 文件是机器契约。
>
> **2026-05-16 校对修订**：逐字段对齐 `internal/model/events.go` + `internal/model/request_events.go` 当前代码，补全 §2.7 / §3 / §4 缺失字段。详见文末 §10 修订记录。

---

## 0. TL;DR — Billing 只需要订阅一个事件

**`UsageEvent v2`**（`gateway.usage_events`）是 billing 计费/对账的**唯一权威入口**。gateway 只产出 token、settlement、provider、model、labels 等原始计量事实；cost 由 billing 消费侧按 UsageEvent v2 + tariff 表计算。

附加可选订阅：
- `RequestEvent` — audit/debug-only，请求生命周期、路由决策、attempt、trace、field disposition 等排障事实；不作为计费权威。
- `RawBodyEvent` — 原始/脱敏 body 捕获，供审计与故障复盘使用。

不需要订阅：
- `OpsEvent` — 运营事件（provider 健康变化等）

---

## 1. 投递契约

### 1.1 传输

| 项 | 当前 (v0.1) | 后续 |
|---|---|---|
| 通道 | 结构化日志（`slog` JSON）| Kafka topic（已实现 KafkaEmitter，部署侧切换）|
| 编码 | UTF-8 JSON | 同 |
| topic 命名 | log key = `usage_event` / `error_event` / `request_event` / `gateway_event` / `ops_event` | Kafka topic = 同名 |
| 一次请求事件数 | 1×UsageEvent + 1×RequestEvent + 0..N×RawBodyEvent / OpsEvent | UsageEvent 是 billing 权威；RequestEvent 是 audit/debug |

### 1.2 投递保证

`UsageEvent` / `RequestEvent` / `RawBodyEvent` / `OpsEvent` 在 `BufferedEmitter` ring buffer 满时按各自策略进入 overflow / fallback 路径。billing 只以 `UsageEvent v2` 为权威输入。

### 1.3 幂等

同一 `request_id` 只会产生**一组**终结事件。`rc.RequestEventEmitted` flag 保证：
- 多次调用 `EmitTerminalFacts()` 只发一次
- 任何失败路径（ingress decode 失败 / auth 失败 / dispatch 失败 / upstream 失败 / 成功）都走同一入口

### 1.4 三事件关联

| 字段 | 一致性 |
|------|--------|
| `request_id` | UsageEvent / RequestEvent / RawBodyEvent 共享 join key；billing 以 UsageEvent 去重计费，必要时按 `request_id` 查 RequestEvent 排障 |
| 时间戳 | RequestEvent 用 `occurred_at`（time，含时区）；UsageEvent 用 `ts`（Unix 纳秒）|
| 失败时 | UsageEvent.status / status_code / token_source 是计费输入；RequestEvent.Error 只是失败诊断 |

---

## 2. RequestEvent — audit/debug-only 请求事实

每请求恒发 1 条，成功失败均发。版本固定 `"v1"`。它用于 SRE、审计、路由解释和问题复盘，不承担 billing 权威计费输入。

### 2.1 顶层结构

```
RequestEvent {
  version, event_type, event_id, request_id, occurred_at,
  base:    { 身份与归属 },
  request: { 请求属性 },
  usage:   { 请求生命周期结果 }, ← 不含 token 计费权威
  error:   { 失败细节 } | null, ← 仅失败时非空
  decision:{ 路由决策 },
  alerts:  [告警],
  audit:   { 审计原始 },
  trace:   { 模块耗时 }
}
```

### 2.2 `base` — 身份与归属（audit/debug join）

| 字段 | 类型 | audit/debug 用途 |
|------|------|------------|
| `client_request_id` | string | 客户端自传请求 ID，对账客户端日志用 |
| `key_id` | string | Key 内部 UUID，用于排查请求归属 |
| `key_type` | string | master / scoped 等，用于排查鉴权主体 |
| `parent_key_id` | string | scoped key 的父 key（链路聚合用）|
| `policy_ids` | []string | 命中的策略 ID 列表 |
| `app_name` | string | `X-App-Name` Header 透传 |
| `session_id` | string | `X-Session-ID` Header 透传，会话维度报表用 |
| `end_user` | string | 请求体 `user` 字段，end-user 维度报表用 |
| `requester_ip` | string | 客户端 IP |
| `user_agent` | string | SDK 标识 |
| **`labels`** | map[string]string | `rc.ScopeAttrs` 镜像，排障/报表 join 维度；billing 的权威维度以 UsageEvent.labels 为准 |

> ⚠️ billing 维度以 `UsageEvent.labels` 为准。RequestEvent 的 labels 只用于 join、排障和审计。
>
> 网关侧 `RequestContext` 的 `TenantID` / `WorkspaceID` / `AppID` 硬字段也已删除（commit 看 internal/model/request_context.go）；只保留 `ScopeAttrs map[string]string` 这一个 freeform 入口。新业务维度（region、cost_center 等）也走 labels，无需再改 schema。

### 2.3 `request` — 请求属性

| 字段 | 类型 | audit/debug 用途 |
|------|------|------------|
| `method`, `api_path` | string | 路径维度报表 |
| `call_type` | string | `chat` / `embedding` / `image` / `tts` — **计费类型主分类** |
| `inbound_protocol` | string | `openai` / `anthropic` / `gemini` / `responses` / `glm` — 协议维度报表 |
| `response_contract` | string | 返回格式声明 |
| `requested_model` | string | 用户传入的原始模型名（可能含别名 / 不带 provider 前缀）|
| `served_model` | string | 网关解析后的逻辑模型名 |
| `provider_id` | string | 实际供应商 ID（openai / anthropic / azure / ...），用于排障 |
| `upstream_model` | string | 上游真实模型名（供应商空间），用于排障 |
| `upstream_request_id` | string | 供应商自有请求 ID — 对账 / 退款查证 |
| `upstream_key_id` | string | PoolKey 内部 UUID（**非 APIKey 明文**），上游 Key 粒度成本归集 |
| `upstream_key_alias` | string | PoolKey 人类可读标签 |
| `account_id` | string | 上游账户 ID（多账户分摊用）|
| `body_size` | int | 请求体大小（字节）|
| `message_count` | int | chat 消息条数 |
| `max_tokens` | int | 入参 `max_tokens` 声明值（用于估算）|
| `is_stream` | bool | 是否流式（影响 token 准确性，见 §5.2）|
| `has_tool_calls` / `has_vision` | bool | 内容类型 |
| `model_parameters` | map[string]any | 推理参数 |
| `metadata` | map[string]string | **用户自定义维度**（成本中心、环境、功能等）— 业务报表必读 |
| `tags` | []string | 用户结构化标签数组 |
| `idempotency_key` | string | 幂等键 |
| `is_idempotent_replay` | bool | true 时表示返回的是缓存响应 |
| `route_policy_*` | mixed | 路由策略快照（strategy / providers / attempts / fallback / capabilities / params / compliance_tags）|

### 2.4 `usage` — 请求生命周期结果（不含 token 计费）

| 字段 | 类型 | audit/debug 含义 |
|------|------|------------|
| `status` | string | `"success"` / `"failure"` |
| `status_code` | int | HTTP 状态码 |
| `finish_reason` | string | `stop` / `length` / `tool_calls` / `content_filter` / `error` |
| `disconnect_stage` | string | `before_upstream` / `stream_start` / `stream_mid` — 排障时定位断流阶段 |
| `response_size_bytes` | int | 响应体大小 |
| `response_path` | string | 响应路径标识 |
| `patched_fields` / `dropped_fields` | []string | 转换/适配过程中的字段处置摘要 |
| `ttfb_ms` | int64 | 首字节时间 |
| `started_at` / `ended_at` | int64 (Unix ns) | 请求起止时间戳 |

> ⚠️ **没有 cost 字段**。RequestEvent 和 UsageEvent 都**不**包含网关算出的费用。cost 由 billing 消费侧按 `UsageEvent v2` 的 token / provider / model / labels / settlement 字段与 tariff 表计算。

### 2.5 Billing fields live on UsageEvent v2

`quota_settlement`、`policy_bindings`、token counts、provider、model、labels
等计费输入都以 UsageEvent v2 为准。RequestEvent 可以帮助解释一次请求为什么走到某个
provider/model，但不能反向推导扣费事实。

### 2.6 `error` — 失败时填充

```json
{
  "stage":       "ingress" | "auth" | "dispatch" | "upstream",
  "type":        "timeout" | "rate_limited" | "quota_exceeded" | "upstream_error" | "internal",
  "code":        "标准错误码",
  "message":    "...",
  "panic_value":"...",          // panic 时
  "stack_trace":"...",          // panic 时
  "upstream_status_code": int,
  "upstream_retry_after_ms": int64,
  "upstream_body": "...",       // 上游原始错误体（截断至 512 字节）
  "disconnect_detected": bool,
  "disconnect_reason":   "...",
  "policy_gate":   {...},       // 策略拒绝时
  "provider_gate": {...},       // 供应商 gate 拒绝时
  "matched_policies": {...}
}
```

排障关注：
- `stage="ingress"` / `stage="auth"` 通常是客户端或鉴权侧拒绝
- `stage="upstream"` + `type="upstream_error"` 指向上游失败
- `type="quota_exceeded"` 指向准入/配额拒绝；billing 是否扣费仍只看 UsageEvent v2

### 2.7 `decision` — 路由决策（audit/debug 归因）

| 字段 | 类型 | audit/debug 用途 |
|------|------|------------|
| `region` | string | 地域维度报表 |
| `routing_strategy`, `routing_reason` | string | 路由策略归因 |
| `resolved_model`, `model_resolution` | string | 模型名解析路径（别名 / fallback / 直选）|
| `allow_fallback` | bool | 本次请求是否允许跨模型 fallback（合并后的策略结果）|
| `fallback_policy_source` | string | `request_header` / `model_default` / `platform_default` / `default_deny`，标注 `allow_fallback` 来源 |
| `is_fallback`, `fallback_count`, `fallback_reason` | bool/int/string | fallback 标识：解释上游模型为什么可能与 `requested_model` 不一致 |
| `actual_model` | string | 最终服务的逻辑模型（无 fallback 时 = `requested_model`）|
| `fallback_chain` | []string | 尝试过的逻辑模型有序列表（primary first）|
| `policy_gate` / `provider_gate` | *PolicyGateResult | gate 评估结果（成功路径也填，反映命中策略 + 结果）|
| `matched_policies` | *PolicyMatchSummary | 命中的策略集合摘要（quota / rate_limit / concurrency 三组计数）|
| `steps` | []RequestEventDecisionStep | 决策点流水（stage / component / step_code / result / detail / priority / recorded_at / attributes）|
| `attempts` | []RequestEventAttempt | 上游尝试明细数组（每次 attempt 含 `provider_id` / `upstream_model` / `upstream_key_id` / `latency_ms` / `ttfb_ms` / `status_code` / `end_reason` / `should_fallback`）|

> ⚠️ billing 查表仍以 UsageEvent v2 的 provider / upstream_model / labels / settlement 为准。RequestEvent.decision 只解释路由原因。

### 2.8 其它子段

- `alerts` — 请求过程中告警，billing 一般忽略
- `audit.provider_response_headers` — 合规审计原始数据
- `trace.*_us` — 各模块耗时（微秒），SRE 用，billing 不读

---

## 3. UsageEvent v2 — billing 唯一权威事件

billing 必须订阅 `gateway.usage_events`，并以 `(event_type="usage", version="v2")` 路由 decoder。所有计量字段在 UsageEvent 上，RequestEvent 不再承载 token 计费事实。

| UsageEvent 字段 | 含义 |
|----------------|------|
| `prompt_tokens` / `completion_tokens` / `total_tokens` | token 用量 |
| `token_source` / `estimated_total_tokens` | 用量可信度与估算兜底 |
| `token_extras` / `vendor_extras` | vendor-specific 计量与元数据 |
| `quota_settlement` / `policy_bindings` | 结算投影 |
| `provider` / `upstream_model` / `resolved_api_type` | 实际上游与协议维度 |
| `labels` / `metadata` / `tags` | 业务归属与报表维度 |

**UsageEvent 顶层多出的字段**（RequestEvent 没有对应的，平铺设计）：
- `has_logged_content` (bool) — 标识本次请求是否触发内容日志记录（隐私 / 合规审计开关）
- 8 个模块耗时字段 `ingress_us` / `auth_us` / `routing_us` / `flow_control_us` / `adapt_us` / `forward_us` / `response_us` / `dispatch_us` — UsageEvent 平铺在顶层，RequestEvent 包在 `trace` 子段下
- `attributes` (map[string]any) — 顶层开放扩展位（§6 描述）

**计费只读 UsageEvent v2**：RequestEvent 可以按 `request_id` join 做 audit/debug，但不能作为扣费、cost 计算或 ledger 入账权威。

---

## 4. Legacy ErrorEvent note

ErrorEvent / ProcessEvent 已从事件契约中退役，失败诊断统一看 RequestEvent.Error / RequestEvent.Decision。

billing **不应该**订 ErrorEvent；计费只读 UsageEvent v2。

字段：
| 字段 | 类型 | 含义 |
|------|------|------|
| `event_id`, `request_id`, `ts` | string/string/int64 | 标识（`request_id` 与 RequestEvent / UsageEvent 一致；`ts` Unix 纳秒）|
| `key_id`, `model` | string | Key 内部 UUID + 模型名 |
| `requester_ip`, `user_agent`, `app_name`, `api_path` | string | 归因维度（与 UsageEvent 镜像，便于 join）|
| `fail_stage`, `error_type`, `error_code`, `message` | string | 失败信息（`fail_stage`: ingress/auth/dispatch/upstream；`error_type`: timeout/rate_limited/quota_exceeded/upstream_error/internal）|
| `policy_gate`, `provider_gate`, `matched_policies` | *PolicyGateResult/*PolicyMatchSummary | gate 拒绝时的结构化结果 |
| `status_code` | int | HTTP 状态码 |
| `upstream_body` | string | 上游原始错误体（截断 512 字节）|
| `labels` | map[string]string | `rc.ScopeAttrs` 镜像 |
| `attributes` | map[string]any | 顶层开放扩展位（§6 描述；与 UsageEvent.attributes 同语义）|

---

## 5. 计费关键场景速查

### 5.1 `quota_settlement` 值域语义

| 值 | 触发场景 | billing 动作 |
|---|---------|-------------|
| `settled` | 请求成功 + 配额结算完成 | 按 `policy_bindings[].actual` 扣减 |
| `rollback` | 请求失败 + 已预扣 | 按 `policy_bindings[].reserved` 回滚 |
| `pending` | 异步结算未完成（极少）| 不处理，等下次状态推送 |
| `skipped` | 无配额策略命中 | 不扣 |
| `skipped_due_to_failure` | 失败导致所有 settlement skip | 不扣，可能需要根据 stage 决定是否计费 |

### 5.2 Token 准确性等级

| `token_source` | `disconnect_stage` | 准确性 | billing 建议 |
|----------------|--------------------|--------|-------------|
| `provider` | `""` | 精确 | 直接按 `total_tokens` 算 |
| `provider` | `stream_mid` | 精确（提前断但 usage 已收到）| 直接按 `total_tokens` |
| `estimated` | `stream_start` | 低准确性（极早断连）| 可选 fallback 到 `estimated_total_tokens` 或直接不计费（看政策）|
| `estimated` | `stream_mid` | 中等（中途断 + 无 usage）| `estimated_total_tokens` 或按 SSE 输出字符估算 |

### 5.3 不应计费的情况

| 条件 | 来源字段 |
|------|---------|
| 幂等回放 | `request.is_idempotent_replay = true` |
| ingress 解码失败 | `error.stage = "ingress"` |
| auth 失败（401 / 403）| `error.stage = "auth"` + `status_code in [401, 403]` |
| 配额超限拒绝 | `error.type = "quota_exceeded"`（且 `quota_settlement = "rollback"`）|
| 限流拒绝 | `error.type = "rate_limited"` |
| 网关内部错误（500）| `error.type = "internal"`（视政策，一般退款）|

### 5.4 应正常计费的情况

| 条件 | 来源字段 |
|------|---------|
| 上游成功返回 | `status_code = 200` + `usage.status = "success"` |
| 上游部分返回后失败 | `usage.status = "failure"` + `usage.token_source = "provider"`（已收到 usage 字段）|
| fallback 成功 | `decision.is_fallback = true` + `status_code = 200`（按 fallback 后的 provider/upstream_model 查 tariff）|

---

## 6. `attributes` 扩展容器（2026-05-14 加）

UsageEvent 和 ErrorEvent 各新增一个顶层 `attributes: map[string]any` 字段：

```json
{
  "attributes": { "any_key": any_value }
}
```

当前**未启用**（builder 不填充）。预留用途：
- 后续临时调试字段（不愿意改 schema）
- 实验性维度试点
- 一次性观测 hint

billing 解析时**容忍存在 + 容忍不存在** 即可，无需立即支持。schema 已加 `additionalProperties: false`，所以这个字段是显式声明的扩展位（不是任意字段）。

---

## 7. 示例 JSON

### 8.1 成功请求的 RequestEvent

```json
{
  "version": "v1",
  "event_type": "request_event",
  "event_id": "01HXYZAB...",
  "request_id": "req-2026-05-14-abc123",
  "occurred_at": "2026-05-14T08:30:15.234567Z",
  "base": {
    "key_id": "key-uuid-...",
    "app_name": "support-bot",
    "session_id": "sess-xyz",
    "end_user": "user-12345",
    "requester_ip": "10.20.30.40",
    "user_agent": "openai-python/1.30.0",
    "labels": {
      "tenant_id": "tenant-acme",
      "workspace_id": "ws-prod",
      "app_id": "app-chatbot",
      "cost_center": "CC-001"
    },
    "allowance_bindings": [
      {"scope": "tenant", "scope_id": "tenant-acme", "period": "202605"}
    ],
    "policy_ids": ["policy-rpm", "policy-monthly-quota"]
  },
  "request": {
    "method": "POST",
    "api_path": "/v1/chat/completions",
    "call_type": "chat",
    "inbound_protocol": "openai",
    "requested_model": "gpt-4o",
    "served_model": "gpt-4o",
    "provider_id": "openai",
    "upstream_model": "gpt-4o-2024-08-06",
    "upstream_request_id": "chatcmpl-9X...",
    "upstream_key_id": "poolkey-uuid-...",
    "upstream_key_alias": "openai-prod-1",
    "account_id": "acc-openai-001",
    "body_size": 2048,
    "message_count": 5,
    "is_stream": false,
    "model_parameters": {"temperature": 0.7},
    "metadata": {"env": "prod", "feature": "answer-gen"},
    "tags": ["v2"]
  },
  "usage": {
    "status": "success",
    "status_code": 200,
    "input_tokens": 1200,
    "output_tokens": 800,
    "total_tokens": 2000,
    "cache_hit_tokens": 400,
    "cache_miss_tokens": 800,
    "cache_write_tokens": 0,
    "token_source": "provider",
    "finish_reason": "stop",
    "quota_reserved": 2500,
    "quota_settlement": "settled",
    "policy_bindings": [
      {
        "policy_id": "policy-monthly-quota",
        "scope": "tenant",
        "scope_id": "tenant-acme",
        "metric": "token",
        "period_id": "202605",
        "reserved": 2500,
        "actual": 2000,
        "settlement": "settled"
      }
    ],
    "started_at": 1747212615234567000,
    "ended_at":   1747212616789012000,
    "ttfb_ms": 320
  },
  "error": null,
  "decision": {
    "region": "ap-east-1",
    "routing_strategy": "weighted",
    "is_fallback": false,
    "actual_model": "gpt-4o",
    "fallback_chain": ["gpt-4o"],
    "attempts": [
      {
        "attempt_index": 0,
        "provider_id": "openai",
        "upstream_model": "gpt-4o-2024-08-06",
        "upstream_key_id": "poolkey-uuid-...",
        "status_code": 200,
        "latency_ms": 1554,
        "ttfb_ms": 320,
        "should_fallback": false,
        "streamed": false
      }
    ]
  },
  "trace": {
    "ingress_us": 1200,
    "auth_us": 850,
    "routing_us": 320,
    "dispatch_us": 1554000
  }
}
```

### 8.2 失败请求（quota_exceeded）的 RequestEvent

```json
{
  "version": "v1",
  "event_type": "request_event",
  "request_id": "req-2026-05-14-def456",
  "occurred_at": "2026-05-14T08:31:00Z",
  "base": { /* 同上 */ },
  "request": { /* 同上 */ },
  "usage": {
    "status": "failure",
    "status_code": 429,
    "input_tokens": 0,
    "output_tokens": 0,
    "total_tokens": 0,
    "quota_reserved": 0,
    "quota_settlement": "rollback",
    "policy_bindings": [
      {
        "policy_id": "policy-monthly-quota",
        "scope": "tenant",
        "scope_id": "tenant-acme",
        "metric": "token",
        "period_id": "202605",
        "reserved": 2500,
        "actual": 0,
        "settlement": "rollback"
      }
    ]
  },
  "error": {
    "stage": "auth",
    "type": "quota_exceeded",
    "code": "QUOTA_EXCEEDED",
    "message": "monthly token quota exhausted",
    "matched_policies": {
      "resolved": true,
      "quota_count": 1,
      "quota_policy_ids": ["policy-monthly-quota"]
    }
  },
  "decision": { "region": "ap-east-1" }
}
```

### 8.3 fallback 成功的 RequestEvent

```json
{
  "request": { "requested_model": "gpt-4o", "provider_id": "azure", "upstream_model": "gpt-4o-azure" },
  "usage":   { "status": "success", "total_tokens": 1500, "token_source": "provider", "quota_settlement": "settled" },
  "decision": {
    "is_fallback": true,
    "fallback_count": 1,
    "fallback_reason": "primary upstream 503",
    "actual_model": "gpt-4o",
    "fallback_chain": ["gpt-4o", "gpt-4o"],
    "attempts": [
      { "attempt_index": 0, "provider_id": "openai", "status_code": 503, "should_fallback": true },
      { "attempt_index": 1, "provider_id": "azure",  "status_code": 200, "latency_ms": 1820 }
    ]
  }
}
```

> ⚠️ billing tariff 查表用 `request.provider_id = azure` + `request.upstream_model = gpt-4o-azure`（最后 attempt 的成功上游），**不是** `requested_model`。

---

## 8. FAQ

**Q1: 我看到一条 RequestEvent 和一条 UsageEvent，要扣两次吗？**
不要。billing 只处理 UsageEvent v2；RequestEvent 是 audit/debug 辅助事件。

**Q2: 同一个 request_id 出现两次 RequestEvent，怎么办？**
不会。`rc.RequestEventEmitted` flag 保证每请求只发一组终结事件，可以放心当幂等键用。

**Q3: 我能用 `event_id` 做幂等吗？**
可以。每条事件的 `event_id` 是 UUID，全局唯一。但更推荐用 `request_id` —— 跨事件 join 一致。

**Q4: `cache_write_ttl="1h"`、`"2h"`、`"5m"` 这些我要枚举吗？**
**不要**。直接拿字面值查 `model_tariff_dimensions` 表。新增 TTL 桶是 INSERT 一行 tariff，billing 代码不动。

**Q5: 网络断流时（`disconnect_stage="stream_mid"`）我收到的 `total_tokens` 准吗？**
看 `token_source`。`provider` = 准（已收到上游 usage 帧）；`estimated` = 估算（按输出字符 / 4）。后者需要 billing 政策决定怎么处理。

**Q6: 如何区分 fallback 后的扣减对象？**
看 `request.provider_id` + `request.upstream_model`（顶层字段已经是实际成交上游）。同时 `decision.is_fallback=true` 是个 flag，可以在报表里单独维度。

**Q7: 我想加一个新维度（比如 `region`），需要改 schema 吗？**
通常不需要。发布侧把业务维度写入 runtime config / request scope labels，gateway 自动镜像到 `UsageEvent.labels` 和 `RequestEvent.base.labels`。billing 读 `UsageEvent.labels["region"]` 即可。

**Q8: 我用 Go 反序列化，schema 文件在哪？**
`gateway/internal/observe/contracts/*.schema.json`。这些文件由 gateway 拥有，消费方从该目录同步，靠 `schema_contract_test` 强制 lockstep。

---

## 9. 联系 & 变更通知

- 字段变更（增删改）**必须**先动 `model/events.go` + `request_events.go` 让 `schema_contract_test` 失败 → `GATEWAY_UPDATE_SCHEMAS=1` 刷新 → 同 PR 更新 gateway-owned schema
- billing 侧若发现字段语义文档与实际不符，先以 schema 文件 + struct 注释为权威，再开 issue 校准本文档

---

## 10. 修订记录

### 2026-05-16（第二轮）— ❗ tenant_id / workspace_id / app_id 顶层字段已删

代码侧 commit 把 `RequestContext.TenantID` / `WorkspaceID` / `AppID` 硬字段 + 对应 event 顶层字段（含 UsageEvent / ErrorEvent / RequestEventBase）+ schema 文件中的 properties 全部删除。所有业务维度只保留 `ScopeAttrs map[string]string` 一个入口，事件侧只通过 `labels` 暴露。

| 文档修订位置 | 改动 |
|---|---|
| §2.2 base 表 | 删除 `tenant_id` / `workspace_id` / `app_id` 三行；改写 `labels` 描述为"业务维度的唯一来源"；新增警告框说明这是 breaking change |
| §3 UsageEvent 差异表 | 同步（顶层 attribution 也删了三字段，平铺只剩 key_id / requester_ip 等）|
| §4 ErrorEvent 字段表 | 删除 `tenant_id` / `workspace_id` 两行，保留 `key_id` / `model` |
| §7 示例 JSON 成功请求 | base 顶层去掉三字段，labels map 内保留 |

**Billing 侧必须改动的代码模式**：
```diff
- tenant := event.base.tenant_id
+ tenant := event.base.labels["tenant_id"]
- workspace := event.base.workspace_id
+ workspace := event.base.labels["workspace_id"]
```

如果 billing 代码当前已经走 labels（按 2026-05-14 原文档建议），那么这次重构对 billing 完全透明。

### 2026-05-16（第一轮）— 与当前代码完全对齐

逐字段对比 `internal/model/events.go`（UsageEvent / ErrorEvent）与 `internal/model/request_events.go`（RequestEvent + 子结构）当前实现，补全以下缺失项：

| 修订位置 | 类型 | 详情 |
|---|---|---|
| §2.7 `decision` | 🆕 补 4 字段 | `allow_fallback`（bool）、`fallback_policy_source`（string）、`policy_gate` / `provider_gate` / `matched_policies`（gate 结果，成功路径也填）、`steps`（决策点流水）|
| §2.7 `decision` | 类型补全 | 给每个字段加类型列（之前缺）|
| §3 UsageEvent vs RequestEvent | 🆕 补差异 | `has_logged_content`、8 个模块耗时字段（UsageEvent 平铺，RequestEvent 在 `trace` 子段下）、`attributes` 在 UsageEvent 顶层 |
| §4 ErrorEvent | 🆕 补 1 字段 | `attributes`（与 UsageEvent.attributes 同语义；§6 已有总体说明，这里在表格里补全便于检索）|
| §4 ErrorEvent | 类型补全 | 给每个字段加类型列（之前缺）|

**未变化项**：§2.1 顶层 13 字段、§2.2 base 15 字段（含 labels / allowance_bindings）、§2.4 usage 23 字段、§2.5 policy_bindings 7 字段、§2.6 error、§2.8 alerts / audit / trace、§6 attributes 总体说明 — 全部与当前代码完全一致。

**待后续修订**（不在本次范围）：commit `f361fff`（#81 P1.2 错误 taxonomy 数据模型骨架）在 `model` 包内已引入 `ErrorClass` / `ExitReason` / `LifecycleState` 三个枚举类型，**但还没集成到 event struct**。等 #81 follow-up 把这三个字段加到 UsageEvent / RequestEvent.Usage / ErrorEvent 之后，需要在 §2.4 / §3 / §4 各增 3 行：
- `error_class` (string，11 值) — 单 attempt 失败分类
- `exit_reason` (string，25 值) — 整请求终态分类
- `lifecycle_state` (string，8 值) — 生命周期状态机当前值

参考文档：
- `docs/2026-05-15-fallback-strategy-matrix-design.md` §3（ErrorClass 取值表）
- `docs/2026-05-15-stream-lifecycle-and-exit-reason-design.md` §2/§3（LifecycleState + ExitReason 取值表）
