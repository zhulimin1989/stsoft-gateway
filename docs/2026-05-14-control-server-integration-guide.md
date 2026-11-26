# control-server 集成网关完整指南（canonical）

> **本文档是网关配置策略的唯一权威来源**。
>
> 此前的 3 份分散文档（`control-server-policy-reference` / `gateway-decision-policies` / `gateway-request-lifecycle-decisions`）已合并入此处并删除。
>
> 内容编排："先全景 → 再字段 → 再决策 → 再细枚举"，按 16 节顺序串起。
>
> 包含范围：
> - 6 个 Redis 配置入口（control-server 必经 publisher 写入）
> - KeyMeta / EffectivePolicy / Route / Provider / KeyPool / Platform / Security 完整字段契约
> - 15 阶段请求生命周期 × 决策点
> - 所有策略枚举与默认值（B1-B10 + A13 已 reflect）
> - 错误码完整表
>
> 不包含：事件 schema（见 `2026-05-22-event-system-master-design.md` §18 字段所有权矩阵）、事件可靠性详细设计（见 `2026-05-14-gateway-event-reliability-and-dr-design.md`）。

---

## 0. 三句话讲清楚

1. **网关消费什么**：从 Redis 6 个 key（KeyMeta / Routes / Providers / KeyPool / Platform / Security + Override）读配置，根据请求执行**鉴权 + 路由 + 限流 + fallback + 计费事件**。
2. **谁写入 Redis**：**publisher 服务**（独立 HTTP API）是唯一写入者，control-server 通过 publisher API 改 Redis。
3. **网关返回什么**：3 类终结事件（RequestEvent / UsageEvent / ErrorEvent）+ 多类过程事件，billing 据此扣费。

---

## 1. 请求 15 阶段全景

```
客户端 → POST /v1/chat/completions
   │
   ├─[1] Ingress 接收（HTTP 解码）
   ├─[2] Body 大小检查（max_body_size）
   ├─[3] IP/Key 黑名单（SecurityPolicy）        ← 优先做，bad IP 不消耗合法配额
   ├─[4] AbuseDetector（auth-fail counter）     ← 同上
   ├─[5] Pre-auth IP 限流（per-IP 软限位）
   ├─[6] 平台限流（platform_rpm / platform_cc）
   ├─[7] 请求体解码（OpenAI / Anthropic / Gemini 协议自动识别）
   ├─[8] 鉴权链
   │      ├─ KeyValidator（hash 查 KeyMeta）
   │      ├─ StatusChecker（active/suspended/revoked）
   │      ├─ ExpiryChecker
   │      ├─ IPWhitelistChecker
   │      ├─ ModelPermissionChecker（allowed_models）
   │      ├─ GuardrailChecker（max_messages / max_output_tokens / tools / vision）
   │      ├─ IdempotencyChecker（X-Idempotency-Key 24h cache）
   │      ├─ PolicyResolver
   │      ├─ SingleCallCapChecker（max_tokens_per_call）
   │      ├─ AllowanceChecker（gw:allow:* flags）
   │      └─ UnifiedPolicyGate（quota / rate_limit / concurrency）
   ├─[9] Routing Planner
   │      ├─ Filter（CB / cooling / required_capabilities / compliance）
   │      ├─ Selector（fixed_order / weighted / latency_first / least_busy）
   │      └─ Plan list 生成（含 fallback chain L1/L2/L3）
   ├─[10] Provider Gate Chain（provider 并发 / account 并发 / CB probe）
   ├─[11] Executor 循环（多 attempt + retry + fallback + cooling）
   ├─[12] Response 处理（token 计量 + SSE 转换 + 披露过滤）
   └─[13] Settlement + 事件投递（RequestEvent / UsageEvent / ErrorEvent）
客户端 ← 响应
```

下面每个阶段对应的配置决策详见后续章节。

---

## 2. 6 个 Redis 配置入口（写入规约）

| # | Redis Key | 类型 | 写入 API（publisher）| 网关消费时机 |
|---|---------|------|---------------------|------------|
| 1 | `gw:keymeta` | Hash, field=key_hash | `PUT /portal/api/v1/keys` | 每请求 HGET（LRU 缓存）|
| 2 | `gw:model_catalog` | Hash, field=model_id | `PUT /ops/api/v1/models/{id}/catalog` | 启动 HGETALL + Pub/Sub |
| 3 | `gw:routes` | Hash, field=model_id | `PUT /ops/api/v1/models/{id}/route` | 同上 |
| 4 | `gw:providers` | Hash, field=provider_id | `PUT /ops/api/v1/providers/{id}` | 同上 |
| 5 | `gw:keypool` | Hash, field=`{account_id}:{model_id}` | `PUT /ops/api/v1/key-pools/{provider_id}` | 同上（KMS 解密）|
| 6 | `gw:platform:config` | String | `PUT /ops/api/v1/platform-config` | 启动 GET + Pub/Sub |
| 7 | `gw:security:policy` | String | `POST /sre/api/v1/blocked-ips` etc | 高优 Pub/Sub `gw:security:update`|
| 8 | `gw:routing:overrides` | Hash | `PUT /sre/api/v1/overrides` | Pub/Sub |

**Revision 水位**：每次写对应配置域，publisher 必须 INCR：
- `gw:config:rev:topology`（catalog + routes + providers）
- `gw:config:rev:credential`（keypool）
- `gw:config:rev:platform`
- `gw:config:rev:security`

---

## 3. KeyMeta 完整字段（gw:keymeta）

### 3.1 字段一览

| 字段 | 类型 | 必填 | 用途 |
|------|------|----|------|
| `schema_version` | int | 推荐 2 | schema 版本号 |
| `key_id` | string (UUID) | ✅ | 内部 UUID，事件 attribution 主键 |
| `key_hash` | string (64 hex) | ✅ | HMAC-SHA256(raw_key, GATEWAY_HMAC_SECRET)，与 Redis Hash field 一致 |
| `scope_attrs` | map<string,string> | ✅ | **业务身份单一来源**。必含 tenant_id / workspace_id / app_id |
| `key_type` | string | 选 | `master` / `scoped` |
| `parent_key_id` | string | 选 | scoped key 的父 key |
| `policy_ids` | []string | 选 | 命中策略 ID 清单（事件用）|

| `status` | string | ✅ | `active` / `suspended` / `revoked` |
| `expires_at` | int64 | ✅ | Unix 秒；0 = 永不过期 |
| `ip_whitelist` | []string (CIDR) | 选 | 空 = 不限 |
| `allowed_models` | []string | 选 | 空 = 全允许 |
| `policies` | []EffectivePolicy | 选 | **核心策略数组**，见 §4 |
| `allowance_bindings` | []AllowanceBinding | 选 | V1 boolean allow gate |
| `resource_bindings` | []ResourceBinding | 选 | V2 策略目标资源 |
| `guardrails` | GuardrailPolicy | 选 | 单次请求形状约束（见 §3.2）|
| `max_tokens_per_call` | int64 | 选 | 单次估算 token 总上限；0 = 不限 |
| `alias` | string | 选 | 人类可读 Key 别名 |

> **2026-05-14 删除字段**（B6 / B9）：`entitlement_id` / `tariff_version` / `model_prices` / `balance_low_water_micro_usd` / `max_cost_per_call_micro_usd` 已**硬删**。网关不再持有任何 cost / balance / tariff 快照——这是控制面的职责，网关 settle_only 策略只看 `limit_value > 0` 这一布尔判定。

### 3.2 GuardrailPolicy（单次请求结构约束）

```json
{
  "guardrails": {
    "max_messages": 100,
    "max_output_tokens": 4096,
    "allow_tools": true,
    "allow_vision": false
  }
}
```

| 字段 | 含义 / 触发 |
|------|---------|
| `max_messages` | chat 消息数 > 阈值 → 422 |
| `max_output_tokens` | 请求体 `max_tokens` 值 > 阈值 → 422 |
| `allow_tools` | false + 请求带 tools → 422 |
| `allow_vision` | false + 请求带图片 → 422 |

> **注**：字段名 `max_output_tokens` 是 B3 重命名后的**唯一**名字（语义"max_tokens 字段的最大允许值"）。旧名 `max_max_tokens` **已不再接受**——control-server **必须**写新名，否则该字段会被静默忽略（fallback 到 0 = 不限，guardrail 失效）。

### 3.3 KeyMeta 失败语义速查

| 网关行为 | 触发字段 |
|---------|--------|
| 401 invalid_key | KeyHash 不存在 / Security.revoked_keys 命中 |
| 401 key_suspended/revoked | status != active |
| 401 key_expired | expires_at 过期 |
| 403 ip_not_allowed | ip_whitelist 不匹配 |
| 403 model_not_allowed | allowed_models 不含 |
| 422 guardrail_violation | guardrails 任一限制超 |
| 429 + 各种 code | policies 命中拒绝（见 §4.5）|
| 402 insufficient_balance | amount_usd settle_only policy + limit ≤ 0 |

---

## 4. EffectivePolicy 契约（核心策略数组）

### 4.1 字段表

| 字段 | 类型 | 取值范围 |
|------|------|--------|
| `version` | int | 固定 = **2** |
| `policy_id` | string | 全局唯一 ID |
| `policy_type` | string | `quota` / `budget` / `concurrency` / `rate_limit` |
| `control_semantic` | string | 见 §4.2 矩阵 |
| `subject_side` | string | `user` / `procurement` / `platform` |
| `metric` | string | `token` / `tokens` / `tokens_total` / `request` / `amount_usd` / `rpm` / `tpm` / `cc` |
| `scope` | string | `key` / `app` / `tenant` / `workspace` / `provider` / `provider_account` / `model` |
| `scope_id` | string | 对应 scope 的实例 ID |
| `period_kind` | string | quota/budget 必填：`daily` / `monthly` / `yearly` / `lifetime` / `contract` |
| `period_id` | string | 周期实例（如 `"202605"`）|
| `window` | string | window_reject 必填（如 `"1m"`）|
| `limit_value` | int64 | 上限；amount_usd 单位 micro USD |
| `unlimited` | bool | 标 unlimited 后 limit_value 忽略 |
| `enforcement_mode` | string | `hard_reject` / `record_only` / `degrade` |
| `conditions` | PolicyConditions | models / providers / call_types / 时间窗 过滤 |
| `runtime_keys` | PolicyRuntimeKeys | 控制面预编译的 Redis key 路径 |
| `meta` | map<string,string> | 自由扩展（如 `degrade_target`）|

### 4.2 policy_type × control_semantic 矩阵（强约束）

| policy_type | 允许的 control_semantic |
|-------------|----------------------|
| `quota` | `hard_cutoff` / `accumulate_record` / `degrade` / `settle_only` |
| `budget` | `hard_cutoff` / `accumulate_record` / `degrade` |
| `concurrency` | `lease`（必须 metric=cc）|
| `rate_limit` | `window_reject`（必须 window 非空）/ `degrade` |

**违反矩阵 → 网关启动校验失败，整条 KeyMeta 拒绝加载**。

### 4.3 control_semantic 含义

| 值 | 含义 |
|----|------|
| `hard_cutoff` | 累计达上限即拒绝（429/402）|
| `accumulate_record` | 累计但不拒绝（影子用量记录）|
| `degrade` | 触发降级（必须 `meta.degrade_target` 非空）|
| `settle_only` | 仅按事后结算判定（amount_usd 余额场景）|
| `lease` | 并发租约 |
| `window_reject` | 滑窗超限拒绝 |

### 4.4 enforcement_mode

| 值 | 含义 |
|----|------|
| `hard_reject` / `block` / `""` | 超限直接拒绝（默认）|
| `record_only` / `cap` | 仅记录用量，不拒绝（影子 / 灰度）|
| `degrade` | 触发降级（必须 `meta.degrade_target` 非空）|

### 4.5 命中错误码速查

| 命中条件 | HTTP | error.code |
|---------|------|----------|
| `rate_limit` rpm 超 | 429 | `rpm_exceeded` |
| `rate_limit` tpm 超 | 429 | `tpm_exceeded` |
| `quota` hard_cutoff | 429 | `quota_exceeded` |
| `quota` settle_only + limit≤0 | 402 | `insufficient_balance` |
| `budget` hard_cutoff | 429 | `budget_exceeded` |
| `concurrency` lease 满 | 429 | `concurrency_exceeded` |
| tenant 级 rate_limit | 429 | `tenant_rate_limit_exceeded` |

### 4.6 PolicyConditions 过滤

```json
"conditions": {
  "models": ["gpt-4o", "claude-3-5-sonnet"],
  "providers": ["openai"],
  "call_types": ["chat"],
  "effective_from": "2026-01-01T00:00:00Z",
  "effective_to":   "2026-12-31T23:59:59Z"
}
```

`effective_from` 和 `effective_to` **必须成对**出现。

### 4.7 RuntimeKeys（控制面预编译 Redis 路径）

```json
"runtime_keys": {
  "family": "quota",
  "pending_key": "gw:q:k:abc:tokens:202605:pending",
  "settled_key": "gw:q:k:abc:tokens:202605:settled"
}
```

校验：quota / budget 非 settle_only 时，`pending_key` / `settled_key`（或 suffix 形式）**至少一组非空**，否则拒绝加载。

---

## 5. 模型 / 路由 / 上游 Key 池

### 5.1 ModelCatalog（gw:model_catalog）

```json
{
  "model_id": "gpt-4o",
  "display_name": "GPT-4o",
  "capabilities": ["chat", "tool_calls", "vision"],
  "context_window": 128000,
  "max_output": 4096,
  "owned_by": "openai"
}
```

`capabilities` 取值：`chat` / `tool_calls` / `vision` / `embeddings` / `reasoning`。可扩展。

### 5.2 RouteConfig（gw:routes）

```json
{
  "model_id": "gpt-4o",
  "alias_target": "",
  "providers": [
    {
      "provider_id": "openai",
      "upstream_model": "gpt-4o-2024-08-06",
      "priority": 1,
      "weight": 70,
      "status": "active",
      "compliance": {"region": "us", "no_training": true},
      "compliance_tags": ["soc2"]
    },
    {
      "provider_id": "azure",
      "upstream_model": "gpt-4o-eastus",
      "priority": 2,
      "weight": 30,
      "status": "active"
    }
  ],
  "fallback_model": "gpt-4o-mini",
  "default_strategy": "weighted",
  "default_policy": {
    "preferred_providers": ["openai"],
    "allow_fallback": true,
    "required_capabilities": ["tool_calls"]
  }
}
```

`status` 枚举：`active` / `disabled`（disabled 直接剔除候选）。

### 5.3 ProviderInfo（gw:providers）

```json
{
  "id": "openai",
  "code": "openai",
  "name": "OpenAI",
  "base_url": "https://api.openai.com",
  "auth_type": "bearer",
  "status": "active"
}
```

`auth_type` 枚举：`bearer` / `x-api-key` / `jwt` / `oauth`。

### 5.4 KeyPoolConfig（gw:keypool）

```json
{
  "provider_id": "openai",
  "account_id": "openai-org1",
  "model_id": "gpt-4o",
  "strategy": "weighted_capacity",
  "keys": [
    {
      "key_id": "poolkey-uuid-1",
      "alias": "openai-prod-1",
      "plaintext": "enc:base64-KMS-ciphertext",
      "priority": 1,
      "weight": 50,
      "rpm_limit": 600,
      "tpm_limit": 200000,
      "status": "enabled"
    }
  ]
}
```

`strategy` 枚举：
- `fixed_priority` — 严格按 priority
- `weighted_capacity` — priority 内按 weight 加权

`KeyPoolEntry.status` 枚举：`enabled` / `disabled` / `cooling`。

`plaintext` 格式：
- `enc:<base64 AWS KMS ciphertext>` — AWS KMS 加密
- `enc:local:<base64(nonce||ciphertext||tag)>` — Local KMS（HKDF + AES-256-GCM）
- 无 `enc:` 前缀 — 明文（仅 dev 模式接受）

### 5.5 当前支持的 provider_id

| ID | 协议 |
|----|------|
| `openai` / `deepseek` / `kimi` / `doubao` / `hunyuan` / `qwen` | OpenAI 兼容 |
| `azure` | Azure OpenAI（特殊 URL + api-key header）|
| `zhipu` | OpenAI 兼容 Body + JWT HS256 |
| `anthropic` | Anthropic Messages API |
| `gemini` | Gemini generateContent API |

新增 provider **需要网关代码改 adapter**，不只是配 ProviderInfo。

---

## 6. PlatformConfig（gw:platform:config）

完整字段，**bold 字段是 2026-05-14 改动的安全默认**：

```json
{
  "platform_rpm": 10000,
  "platform_cc": 500,
  "max_body_size": 10485760,
  "default_timeout_ms": 60000,
  "stream_timeout_ms": 300000,
  "first_token_timeout_ms": 30000,
  "attempt_timeout_ms": 20000,                    // ← B 默认 0→20000
  "default_strategy": "weighted",                 // ← B 默认 fixed_order→weighted
  "max_fallback_depth": 2,                        // ← B 默认 0→2
  "retry_budget": {
    "max_keys_per_provider": 2,                   // ← B4 全 0 时 fallback
    "max_providers": 3,
    "total_wall_time_ms": 5000
  },
  "default_route_policy": {
    "allow_fallback": true                        // ← B 默认 false→true
  },
  "disclosure_policy": {
    "mode": "anonymized"
  }
}
```

字段意义详见 §9 决策策略详解。

---

## 7. SecurityPolicy + RoutingOverride

### 7.1 SecurityPolicy（gw:security:policy，高优 Pub/Sub）

```json
{
  "revoked_keys": ["sha256-hex-1"],
  "blocked_ips":  ["192.0.2.1", "10.0.0.0/8"],
  "updated_at":   1715693400
}
```

- `revoked_keys` 命中 → 401（在鉴权链最前 §1[3] 阶段）
- `blocked_ips` 命中 → 403（同上）

### 7.2 RoutingOverride（gw:routing:overrides）

SRE 运维临时覆盖某 provider/route 配置，不动 ModelCatalog/Routes 主配置。详见 publisher SRE API。

---

## 8. 请求级 RoutePolicy 覆盖

客户端 Header `X-Route-Policy: <JSON>` 可单请求覆盖默认策略：

```json
{
  "preferred_providers": ["azure", "openai"],
  "allow_fallback": true,
  "max_attempts": 3,
  "strategy": "latency_first",
  "required_capabilities": ["vision"],
  "compliance": {"region": "eu", "no_training": true}
}
```

**合并优先级**：请求 Header > Route.default_policy > Platform.default_route_policy。

---

## 9. 决策策略详解（重点章节）

### 9.1 Provider 选择策略

**场景**：一个 logical model 映射到多个 provider 路由（openai / azure / 其他备份），决定"先试谁"。

**字段**：`default_strategy`（PlatformConfig / RouteConfig / 请求级三层覆盖）

| 值 | 行为 |
|----|------|
| `fixed_order` | 严格按 `RouteEntry.priority` 升序选第一个健康 route |
| `weighted` | **默认值**（B 改）— 同 priority 内按 weight 加权随机 |
| `latency_first` | 按 EWMA p95 latency 升序 |
| `least_busy` | 当前 inflight 数最低的优先 |

### 9.2 Key 选择策略

**场景**：选定 provider 后，该 provider 多个 key 选哪个。

**字段**：`KeyPoolConfig.strategy`

| 值 | 行为 |
|----|------|
| `fixed_priority` | 严格按 KeyPoolEntry.priority |
| `weighted_capacity` | priority 内按 weight 加权 |

### 9.3 三层 fallback 升级决策（重要）

**逻辑**：planner 一次性生成扁平 plan 列表 `[L1 各 key, L2 各 provider, L3 fallback model 的各 plan]`，executor 顺序试。

#### Level 1 — key 失败试下一个 key（自动）

| 项 | 内容 |
|----|------|
| 触发 | 上一个 key 5xx/429 |
| 不触发 | 上一个 key 401/403/400/422 |
| 何时升 L2 | 同 provider 试满 `retry_budget.max_keys_per_provider`（默认 2）|

#### Level 1 → Level 2 — 同 logical model 换 provider

| 项 | 内容 |
|----|------|
| 默认 | 自动会切（plan 列表自然过渡）|
| 限制 1 | `crossProviderFallbackAllowed`（**由 disclosure_policy 决定**）|
| 限制 2 | `retry_budget.max_providers`（默认 3）|

**陷阱**：disclosure_policy.mode=`anonymized` 时**强制锁同 provider**。要同时匿名 + Level 2 fallback → 用 `custom` mode。

#### Level 2 → Level 3 — 换 logical model

| 项 | 内容 |
|----|------|
| 触发 | 所有 provider 的所有 key 都失败 |
| **关键开关** | `RoutePolicy.allow_fallback`（**默认 true** B 改）|
| 链式深度 | `max_fallback_depth`（**默认 2** B 改）|
| 链定义 | RouteConfig.fallback_model |
| 模型权限 | 切到的 model 必须在 `KeyMeta.allowed_models` 里 |

#### 触发 fallback 的错误

| 上游 status | 是否 fallback |
|-----------|------------|
| 200 | — 成功 |
| 401 | ❌ key 失效 + quarantine 永久剔除 |
| 403 / 404 / 400 / 422 | ❌ 用户错误 |
| 429 | ✅ 限流 + cooling |
| 5xx | ✅ 上游故障 |
| timeout / 网络错 | ✅ |

**已知 gap**：429 不细分"频率超限"vs"账户余额耗尽"。智谱场景下账户余额耗尽会让 L1 试光同账户其他 key（注定全失败）。需要 provider-specific error classifier。

### 9.4 熔断（ScopedCB 4 层）

跨请求的健康度跟踪：连续失败到阈值 → 该资源被标 Open，planner filter 剔除。

| 层 | 标识 | 默认 Open 时长 |
|----|------|------------|
| Key-Route | kr | 30s |
| Account-Model | am | 60s |
| Provider-Model | pm | 120s |
| Provider-Endpoint | pe | 300s |

**自动升级**：子层 2 个 Open 升级到父层（PromoteTo* 全 2）。

**跨节点同步**：transition 时写 `gw:health:states:{scope}` Hash + Pub/Sub `gw:health:update`。

**429 当前不计入 CB**（cooling 路径处理）；401 直接 quarantine。

### 9.5 冷却（key cooling）

| 触发 | 行为 |
|------|------|
| 上游 429 + `Retry-After: N` | 该 key cooling N 秒，planner 期间剔除 |
| 上游 429 无 Retry-After | 默认 30s |

不可配。

### 9.6 限流（4 层独立）

| 层 | 字段 | 默认 | 触发 |
|----|------|------|------|
| 平台级 | `platform_rpm` / `platform_cc` | 10000 / 500 | 429 `platform_*_exceeded` |
| Pre-auth IP | `auth.pre_auth_ip_rpm` / `auth.pre_auth_ip_window_ms` | 60 / 300000ms | 429（鉴权前）|
| Abuse 自动 ban | `auth.abuse_*` | 20 失败/5min → ban 1h | 403 |
| 用户级 | `KeyMeta.policies[]` rate_limit/concurrency/quota | 无 | 见 §4.5 |
| Provider 级 | `KeyPoolEntry.rpm_limit/tpm_limit` | 0=不限 | 429 |

### 9.7 超时（5 个独立）

| 字段 | 默认 | 适用 |
|------|------|------|
| `default_timeout_ms` | 60000 | 非流式请求总 |
| `stream_timeout_ms` | 300000 | 流式请求总 |
| `first_token_timeout_ms` | 30000 | 流式首字节 |
| `attempt_timeout_ms` | **20000**（B 改）| 单次 upstream attempt |
| `retry_budget.total_wall_time_ms` | 5000 | 重试总耗时 |

### 9.8 失败开放策略（Redis 挂时）

| Redis 操作 | 失败时 |
|---------|------|
| 限流 Lua | **fail-open**（放行）+ 指标 |
| 幂等检查 | fail-open（当作新请求）|
| Abuse 计数 | fail-open |
| KeyMeta 拉取 | LRU 兜底 + 启动 snapshot |
| 鉴权 cache | LRU + 不 fail-open |

**原则**：限流类 fail-open，安全类 fail-closed。

### 9.9 披露策略（DisclosurePolicy）

控制响应中暴露多少 provider 内部信息。

| `mode` | 含义 |
|------|------|
| `anonymized`（默认）| 仅暴露 logical model；隐藏 provider/account/upstream_status/actual_model。**强制锁同 provider fallback** |
| `debug` | 全量暴露 |
| `transparent` | 部分暴露 |
| `custom` | 按 `overrides` 字段细控 |

### 9.10 合规策略（CompliancePolicy）

双向声明：Route 侧声明"我提供什么"，Request 侧声明"我需要什么"，filter 不匹配则剔除。

| 字段 | 含义 |
|------|------|
| `compliance.region` | `us` / `eu` / `cn` / `sg` / `apac` / ""（不限）|
| `compliance.zero_data_retention` | bool，要求 ZDR |
| `compliance.no_training` | bool，要求 vendor 不用客户数据训练 |
| `compliance_tags[]` | 自由标签（`hipaa` / `soc2` / `fedramp` 等）|

业务场景：
- GDPR 客户 → region=eu + no_training
- HIPAA 医疗 → ZDR + no_training + tag=hipaa
- SOC2 → tag=soc2

### 9.11 事件投递可靠性（L1 Kafka → L2 PG outbox）

**A13（2026-05-14）落地**。事件投递两层兜底，control-server 不直接配，但需理解链路以便对账：

```
EmitTerminalFacts（Request / Usage / Error）
    │
    ├─ L1 Kafka 同步 ack (acks=all, 200ms timeout)
    │      ↓ 成功 → 计费消费者读 Kafka topic 扣费
    │      ↓ 失败 / 超时
    │
    ├─ L2 PG outbox（gw_event_outbox 表，shared 实例）
    │      ↓ 写入成功 → 后台 worker 重投 Kafka
    │      ↓ 写入失败（PG 也挂）
    │
    └─ 日志 WARN + Prometheus `gw_outbox_insert_failed_total{reason}` ↑ → PAGE
       （事件丢失。L1+L2 都挂的双重故障兜底）
```

**worker 退避表**（design §2.2）：1s → 5s → 30s → 1m → 2m → 5m → 10m → 20m → 30m × 4 → 总窗 ≈ 2h → 转 `dead_letter` 状态 + PAGE。

**operator 控制点**（不是 control-server 配的）：
| 配置 | 位置 | 默认 |
|------|------|------|
| PG DSN | `gateway.yaml: postgres.dsn` 或 `$POSTGRES_DSN` | 空 = 关闭 L2 |
| PG 连接池 | `postgres.max_conns / min_conns` | 8 / 2 |
| `outbox/pause` kill switch | admin API | 关 |
| `outbox/replay` kill switch | admin API | 关 |
| `kafka/bypass` kill switch | admin API | 关（未接，占位）|

**control-server 该知道的事**：
- billing 消费者按 `request_id` dedup（事件可能迟到几分钟到几小时，但绝不重复扣费）
- `dead_letter` 行需要 SRE 手动处理（事故 runbook，不是控制面接口）
- 不要假设 UsageEvent 一定准时到达——计费侧应有 reconciliation cron 补差异

### 9.12 流式断开计费策略（pass-through 风格）

**问题**：客户端在 SSE 流中途断开（或主动 abort）时，网关是否对 partial output 计费？

**策略**：**pass-through 透传**——只对**可验证关联到上游 usage** 的 token 数计费。无法验证的全部 rollback。具体规则：

| 流式终结状态 | TokenSource | 处理 | 理由 |
|------------|------------|------|------|
| 正常结束，provider 返 usage | `provider` | **settle**（按 usage 精确值）| 标准路径，与非流式一致 |
| 正常结束，provider 没返 usage | `estimated_tokenizer` | **settle**（tokenizer 估算）| 精度足够（与 non-streaming 回退一致）|
| `stream_mid` 断开 + 上游已发 usage 帧 | `provider` | **settle**（partial usage 实算）| 与 OpenRouter "cancellation-supporting providers stop billing" 一致 |
| `stream_mid` 断开 + 仅有 bytes/4 估算 | `estimated` | **rollback**（不计费）| bytes/4 太粗，客户不认先收后补 |
| `stream_start` 断开（headers + 0 chunks）| any | **rollback** | 客户端连首字节都没看到，记 0 |

**与三家做法对比**：

| 平台 | 客户端断流时的计费策略 |
|------|---------------------|
| LiteLLM | 一律不计费（callback 不触发）|
| new-api | 强制 `stream_options.include_usage`；上游不给 usage → 全额退预扣 |
| OpenRouter | 透传上游：支持 cancel 的 provider 按实际 token 计费；不支持的全额计费 |
| **我们（D 方案）** | **能验证 = 计费，不能验证 = 不计费**（介于 LiteLLM 和 OpenRouter 之间）|

**和 OpenRouter 的差别**：他们对"上游不支持 cancel，继续生成 + 继续计费"的情况照样向客户收钱。我们这条不做——这种 case 占比极低，被薅羊毛的风险用 input_tokens 兜住即可（上游仍向我们收 input 部分的钱，我们承担）。如果生产观测到滥用再加。

**实现**：`internal/dispatch/finalizer.go` `quotaSettlementMode()`。事件中 `disconnect_stage` + `token_source` 字段（已埋点）记录决策依据，对账侧可以独立审计。

---

## 10. 默认值与本次变更速查

### 10.1 速查表

| 决策点 | 默认 | 配置位置 |
|--------|------|---------|
| Provider 选择 | **weighted** | RouteConfig / Platform / Header |
| Key 选择 | fixed_priority | KeyPool |
| Model fallback 总开关 | **true** | RoutePolicy 三层 |
| Model fallback 深度 | **2** | Platform |
| 单 provider 试几个 key | **2** | retry_budget.max_keys_per_provider |
| 整请求试几个 provider | **3** | retry_budget.max_providers |
| 整请求重试总耗时 | **5000ms** | retry_budget.total_wall_time_ms |
| 单 attempt 超时 | **20000ms** | attempt_timeout_ms |
| 非流式总超时 | 60000ms | default_timeout_ms |
| 流式总超时 | 300000ms | stream_timeout_ms |
| 流式首字节超时 | 30000ms | first_token_timeout_ms |
| 平台 RPM | 10000 | platform_rpm |
| 平台并发 | 500 | platform_cc |
| Pre-auth IP | 60 / 5min | auth.pre_auth_ip_rpm + window_ms |
| Abuse 自动 ban | 20 失败/5min → ban 1h | auth.abuse_* |
| Idempotency TTL | 24h | auth.idempotency_ttl_sec |
| 披露模式 | anonymized | disclosure_policy.mode |

### 10.2 2026-05-14 晚间会话变更

| 改动 | 原因 | commit |
|------|------|--------|
| auth chain 顺序：blocklist/abuse 前置 | 防 bad IP 消耗合法配额 | B1 `a6d0463` |
| auth.* 全部代码常量 → yaml + ApplyDefaults | "都应该可配 + 安全默认" | B2 `4954dd9` |
| `max_max_tokens` → `max_output_tokens` | 字段名见文知意（**旧名 2026-05-14 删除，硬切**）| B3 `6a8c64b` |
| retry_budget 全零 fallback (2/3/5000ms) | 防重试不收敛 | B4 `957ba69` |
| LocalKMSDecryptor（HKDF + AES-GCM）| KMS 兜底（无 AWS KMS 时）| B5 `5612543` |
| yaml 全量配置项 + 安全默认值（attempt_timeout=20s / strategy=weighted / max_fallback_depth=2 / allow_fallback=true）| 所有 knob 显式可见 | `f8f3036` |
| `KeyMeta.entitlement_id` **硬删** | 审计-only 字段无业务消费者 | B6 `5179398` |
| `balance_guardrails` + concurrency 余额预判 **删除** | 余额逻辑迁回控制面 | B7 `5ff2738` |
| `amount_reserve` 子系统 **整套删除**（evaluator / executor / ledger / state）| 网关不算 cost / amount | B8 `b81b982` |
| `KeyMeta.{tariff_version,model_prices,balance_low_water_micro_usd,max_cost_per_call_micro_usd}` + `internal/cost` + `internal/runtime/tariff_store` **全删** | 同上 — 控制面是 cost 唯一来源 | B9 `42b8a32` |
| `RouteEntry.account_id` **硬删** | 仅 legacy fallback 使用，PoolKey.AccountID 才是运行时身份 | B10 `c6ed034` |
| **L2 PG outbox + retry worker（A13 W1-W3）**：Kafka 写失败 → INSERT PG → 后台 worker 重投 → 12 次后 dead_letter | 事件不丢（财务底线）| A13 `e1e5a51` / `23558c3` / `58059d1` |

---

## 11. 校验规则（启动时网关做什么）

| 校验 | 失败行为 |
|------|--------|
| `EffectivePolicy.Validate()` 整套约束 | 整条 KeyMeta 拒绝加载 |
| `policy.version != 2` | 单条 policy 拒绝，KeyMeta 其余正常 |
| `enforcement_mode=degrade` 但 `meta.degrade_target` 空 | 同上 |
| `period_kind=contract` 但 `meta.contract_id` 空 | 同上 |
| KMS 解密失败 | 单条 key 跳过 + KMS retry queue（A11）|

**重要**：control-server **不能依赖**网关兜底 schema 错误。建议把 gateway 的 `internal/model/policy.go` 作为 shared module 引用，在 control-server 写入前自己跑 Validate。

---

## 12. 错误码完整表（网关对外）

| HTTP | error.type | error.code | 触发 |
|------|----------|----------|------|
| 401 | auth_error | `invalid_key` | KeyMeta 不存在 |
| 401 | auth_error | `key_revoked` | Security.revoked_keys |
| 401 | auth_error | `key_expired` | expires_at 过期 |
| 401 | auth_error | `key_suspended` | status=suspended |
| 403 | auth_error | `ip_not_allowed` | KeyMeta.ip_whitelist 不匹配 |
| 403 | auth_error | `ip_blocked` | Security.blocked_ips |
| 403 | auth_error | `model_not_allowed` | KeyMeta.allowed_models 不含 |
| 422 | invalid_request_error | `guardrail_violation` | Guardrails 超限 |
| 422 | invalid_request_error | `context_length_exceeded` | 上游 400 含 context length |
| 429 | rate_limit_error | `platform_rpm_exceeded` | platform_rpm |
| 429 | rate_limit_error | `platform_cc_exceeded` | platform_cc |
| 429 | rate_limit_error | `rpm_exceeded` | rate_limit policy rpm |
| 429 | rate_limit_error | `tpm_exceeded` | rate_limit policy tpm |
| 429 | rate_limit_error | `quota_exceeded` | quota hard_cutoff |
| 429 | rate_limit_error | `concurrency_exceeded` | concurrency lease 满 |
| 429 | rate_limit_error | `tenant_rate_limit_exceeded` | tenant 级 |
| 402 | billing_error | `insufficient_balance` | settle_only + limit≤0 |
| 500 | gateway_error | `internal_error` | 内部异常 |
| 503 | service_unavailable | `draining` | readiness 关闭中 |

---

## 13. 写入路径 → publisher API 速查

| 配置域 | publisher API |
|--------|------------|
| KeyMeta | `PUT /portal/api/v1/keys`, bulk |
| Revoked keys | `POST /portal/api/v1/revoked-keys` |
| Key balance | `PUT /billing/api/v1/key-balance/{key_id}` |
| Provider | `PUT /ops/api/v1/providers/{provider_id}` |
| ModelCatalog | `PUT /ops/api/v1/models/{id}/catalog` |
| Routes | `PUT /ops/api/v1/models/{id}/route` |
| KeyPool | `PUT /ops/api/v1/key-pools/{provider_id}` |
| PlatformConfig | `PUT /ops/api/v1/platform-config` |
| Blocked IPs | `POST /sre/api/v1/blocked-ips` |
| Routing override | `PUT /sre/api/v1/overrides` |

详见 `tokenplatform-publisher/docs/api-reference.md`。

---

## 14. 调试 / 验证清单

| 验证项 | 方法 |
|--------|------|
| KeyMeta 已加载 | `GET /v1/models` 带 Bearer Key（看 allowed_models 生效）|
| Provider 健康 | Prom 指标 `gw_scoped_cb_state{scope="pe"}` |
| KMS 健康 | Prom 指标 `gw_kms_decrypt_total{result}` / `gw_kms_skipped_keys_total` |
| Routes 生效 | RequestEvent.decision.attempts[].provider_id 是否符合预期 |
| Policy 生效 | RequestEvent.usage.policy_bindings[] 是否含预期 policy_id |
| Revision 水位 | `GET gw:config:rev:topology` 与 PG 比对 |
| 智谱场景为何没切走 | 拉 request_id 看 attempts 长度（=1 → L1+L2+L3 都没配；>1 但都同账户 → L2/L3 没配）|

---

## 15. control-server 必须遵守的 10 条约束

1. **必经 publisher** — 禁止直写 `gw:*` Redis
2. **ScopeAttrs 是业务身份单一来源** — 不要再写顶层 tenant_id/workspace_id
3. **KMS 加密** — vendor key 写入 `KeyPoolConfig.keys[].plaintext` 必须 `enc:` 前缀
4. **EffectivePolicy.Validate()** — 控制面写入前自己校验
5. **Revision 单调递增** — 每次写对应域 INCR
6. **删除前清下游** — 删 provider 检查 routes 引用
7. **degrade 模式必填 meta.degrade_target**
8. **AllowanceBinding 与 Policy 配合写入** — 写 KeyMeta.allowance_bindings 时对应 `gw:allow:*` flag 也要写
9. **DisclosurePolicy 生产用 `anonymized`** — debug 会暴露内部 provider
10. **不要修改 `policy.version` 字段** — 固定 = 2

---

## 16. 关联文档

本指南覆盖配置策略全集。配套阅读：

| 文档 | 范围 |
|------|------|
| `2026-05-22-event-system-master-design.md` | 事件体系主设计（Request / Usage / Ops / RawBody;ErrorEvent / ProcessEvent 待退役）|
| `2026-05-14-event-schema-for-billing.md` | billing 消费事件契约 |
| `2026-05-14-gateway-event-reliability-and-dr-design.md` | 事件可靠性 + 灾备设计（L1 Kafka / L2 PG outbox）|
| `2026-05-14-gateway-enterprise-readiness-assessment.md` | 企业级评估（gap 分析）|
| `2026-05-14-upstream-connection-and-disconnect.md` | 上游连接管理 + 断流处理 |
| `tokenplatform-publisher/docs/api-reference.md` | Publisher 写入 API 详细合约 |
| `tokenplatform-publisher/docs/interface-spec.md` | 10 个原子操作语义 |
| `docs/2026-05-12-gateway-control-plane-contract.md` | 历史控制面契约（演进背景，参考用）|
