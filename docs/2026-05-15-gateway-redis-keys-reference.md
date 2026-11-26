# Gateway Redis Keys — 字段级参考

**Status**: Reference doc, kept in sync with code (`internal/configsync/redis_keys.go`,
`internal/model/*.go`, `tokenplatform-publisher/internal/types/dataplane.go`).
**Date**: 2026-05-15
**Related**: T44 / T46 / T50 / `docs/2026-05-15-redis-key-naming-spec.md`

每个 Redis key 给出：**用途 / Redis 形态 / Value 样例 / 字段表（含义 + 变更触发）**。

---

## A. 静态配置类

### A1. `gw:keymeta` — 用户 API key 的元数据

- **干什么**：客户端 raw API key → HMAC-SHA256 → hash 查这个 Hash 拿 KeyMeta
- **Redis 形态**：Hash，`field = key_hash`（64-hex），`value = KeyMeta JSON`
- **网关读路径**：`internal/auth/keymeta_store_redis.go::GetByHash`（LRU 5min + singleflight + 5s negative cache）
- **写方**：tokenplatform-publisher `PublishKey`

**字段表**（gateway `internal/model/keymeta.go::KeyMeta`）

| 字段 | 类型 | 含义 | 变更触发 |
|---|---|---|---|
| `schema_version` | int | KeyMeta JSON 的 schema 版本号，gateway 拒绝未知版本 | 升级 KeyMeta 结构时 |
| `revision` | int64 (unix µs) | 排序参考，control-server 每次重编译 KeyMeta 都更新 | KeyMeta 任一字段变化 |
| `key_id` | string (UUID) | key 的稳定身份，**secret rotate 也不变** | 创建 API key 时分配一次 |
| `key_hash` | string (64-hex) | HMAC-SHA256(rawKey, secret)，作为 Hash field 索引 | rawKey / HMAC secret 变化时（实际很少） |
| `alias` | string | 人类可读 label，日志显示用 | 运营改 key 别名时 |
| `scope_attrs` | map[string]string | 业务身份（`tenant_id`/`workspace_id`/`app_id`/自定义 attrs），event 透传 | API key 创建时绑定 |
| `status` | string | `active`/`suspended`/`revoked` | 运营改状态时；自动撤销时 |
| `expires_at` | int64 (unix sec) | 过期时间戳 | 创建/续期时设置 |
| `ip_whitelist` | []string | 允许调用的 IP/CIDR 列表，空表示不限 | 运营改白名单时 |
| `allowed_models` | []string | 允许的逻辑模型名，空表示不限 | 运营改模型权限时 |
| `policies` | []EffectivePolicy | RPM/TPM/CC/quota/budget 限流策略数组（含详细 runtime_keys） | quotas/policies/entitlements 表任一变化 |
| `allowance_bindings` | []{Scope,ScopeID,Period} | AllowanceChecker 要 MGET 的 `gw:allow:*` flag 列表 | 创建 binding / period 翻转时 |
| `max_tokens_per_call` | int64 | 单请求 token 数上限（防极端大请求） | 运营改 cap 时 |
| `guardrails` | GuardrailPolicy | 内容护栏（max_messages / max_output_tokens / allow_tools / allow_vision） | 运营改 guardrails 时 |
| `key_type` | string | `sub_key` 等类型标识（V2 字段） | 创建子 key 时 |
| `parent_key_id` | string | 主子 key 关系（V2） | 创建子 key 时 |

**EffectivePolicy 子字段**（每条 policy 内含 17 字段）

| 字段 | 类型 | 含义 | 变更触发 |
|---|---|---|---|
| `version` | int | policy schema 版本 | schema 升级 |
| `policy_id` | string | 唯一 ID | 创建时 |
| `policy_type` | string | `quota`/`budget`/`concurrency`/`rate_limit` | 创建时 |
| `control_semantic` | string | `hard_cutoff`/`settle_only`/`lease`/`window_reject`/`amount_reserve` | 创建时 |
| `subject_side` | string | `consumer`/`procurement`(provider 侧) | 创建时 |
| `metric` | string | `rpm`/`tpm`/`cc`/`amount_usd` | 创建时 |
| `scope` | string | `key`/`workspace`/`tenant`/`provider`/`provider_account`/`model` | 创建时 |
| `scope_id` | string | 该 scope 的具体 ID | 创建时 |
| `period_kind` | string | `minute`/`hour`/`day`/`month` | 创建时（仅 quota/budget） |
| `period_id` | string | 具体 period 实例（如 `202605`） | period 翻转时 |
| `window` | string | rate_limit 的窗口长度（如 `60s`） | 创建时 |
| `limit_value` | int64 | 限额数值 | 运营改额度时 |
| `unlimited` | bool | 不限标记（与 limit_value 互斥语义） | 运营改时 |
| `enforcement_mode` | string | `enforce`/`shadow` | 灰度上线时切换 |
| `conditions` | PolicyConditions | 条件过滤（models/providers/protocols/call_types/effective_from/effective_to） | 控制面编译时填 |
| `runtime_keys` | PolicyRuntimeKeys | Redis 计数器 key 模板（pending_key/settled_key/count_key/lease_key/meta_key） | 控制面编译时填 |
| `meta` | map[string]string | 自定义元数据 | 控制面写时填 |

---

### A2. `gw:model_catalog` — 模型元信息

- **干什么**：capability / context window / max output 检查；运营展示
- **形态**：Hash，`field = model_id`（如 `gpt-4o`），`value = ModelCatalogEntry JSON`

| 字段 | 类型 | 含义 | 变更触发 |
|---|---|---|---|
| `revision` | int64 | 单调递增水位 | 任一字段变化 |
| `model_id` | string | 逻辑模型 ID（如 `gpt-4o`） | 模型注册时 |
| `display_name` | string | UI 展示名（如 "GPT-4o"） | 运营改时 |
| `capabilities` | []string | 能力标签：`chat`/`vision`/`embeddings`/`reasoning` | 模型注册/能力升级时 |
| `context_window` | int | 最大上下文 token 数 | 模型升级时 |
| `max_output` | int | 最大输出 token 数 | 模型升级时 |
| `owned_by` | string | 所属 provider（展示用） | 模型注册时 |

---

### A3. `gw:routes` — 模型路由表

- **干什么**：逻辑模型 → 物理 provider 路由 + 权重 + fallback
- **形态**：Hash，`field = model_id`，`value = RouteConfig JSON`

| 字段 | 类型 | 含义 | 变更触发 |
|---|---|---|---|
| `revision` | int64 | 水位 | 任一字段变化 |
| `model_id` | string | 逻辑模型名 | 注册时 |
| `alias_target` | string | 等价别名（路由到另一逻辑模型，不算降级） | 运营加 alias |
| `providers` | []RouteEntry | 可用 provider 列表（见下表） | 运营改路由 |
| `fallback_model` | string | 跨模型降级目标（主模型全失败时切到这） | 运营配 fallback |
| `provider_strategy` | string | 选 provider 算法：`fixed_order`/`weighted`/`latency_first` | 运营改策略 |
| `default_policy` | RoutePolicyConfig | 路由级合规/能力策略（如必须 ZDR） | 运营改时 |

**RouteEntry 子字段**

| 字段 | 类型 | 含义 | 变更触发 |
|---|---|---|---|
| `provider_id` | string | provider ID | 配路由时 |
| `upstream_model` | string | 上游实际模型名（如 `gpt-4o-2024-08-06`） | 配路由时 |
| `priority` | int | fixed_order 选择优先级（低=优先） | 改优先级 |
| `weight` | int | weighted 算法权重 | 改权重 |
| `status` | string | `active`/`disabled` | 启停 provider 路由 |
| `api_version` | string | provider API 版本（如 `2024-02-01`） | 配版本时 |
| `adapter` | string | override 默认 adapter（如强制走 openai 协议解析） | 调试/特殊 provider |
| `tags` | []string | 标签（tag-based 路由用） | 运营加 tag |
| `compliance_tags` | []string | 合规标签（zdr/no_training 等） | 合规要求变化 |
| `compliance` | CompliancePolicy | region/ZDR/no_training 详细策略 | 合规要求变化 |

---

### A4. `gw:providers` — Provider 基础信息

- **形态**：Hash，`field = provider_id`，`value = ProviderInfo JSON`

| 字段 | 类型 | 含义 | 变更触发 |
|---|---|---|---|
| `revision` | int64 | 水位 | 任一字段变化 |
| `id` | string (UUID) | provider 内部 ID | provider 注册时 |
| `code` | string | 小写规范名（`openai`/`anthropic`/`zhipu`） | provider 注册时 |
| `api_type` | string | API 类型（`openai_compat`/`anthropic`/`gemini`），adapter 装配用 | 创建时 |
| `name` | string | 展示名 | 运营改时 |
| `base_url` | string | API 基础 URL | provider URL 变更（少见） |
| `auth_type` | string | `bearer`/`x-api-key`/`jwt`/`oauth` | 配置时 |
| `status` | string | `active`/`disabled` | 启停 provider |

---

### A5. `gw:keypool:{provider_id}` — 上游 API key 池

- **形态**：Hash per provider，`field = key_id`，`value = KeyPoolEntry JSON`

| 字段 | 类型 | 含义 | 变更触发 |
|---|---|---|---|
| `key_id` | string (UUID) | upstream key 稳定 ID | 添加 key 时 |
| `alias` | string | 人类标签（日志用） | 运营改 alias |
| `ciphertext` | string (base64) | KMS 加密后的 plaintext key | 添加/rotate key 时 |
| `allowed_models` | []string | 该 key 允许的模型白名单，空=不限 | 运营改时 |
| `priority` | int | fixed_priority 选择优先级 | 改 priority |
| `weight` | int | weighted 算法权重 | 改 weight |
| `rpm_limit` | int | 该 key 的 RPM 限额（上游 quota） | provider 调整 quota |
| `tpm_limit` | int | 该 key 的 TPM 限额 | 同上 |
| `status` | string | `enabled`/`disabled`/`cooling` | 启停 / cooling 自动写 |

---

### A6. `gw:keypool_meta` — pool 级元数据

- **形态**：Hash，`field = provider_id`，`value = KeyPoolMeta JSON`

| 字段 | 类型 | 含义 | 变更触发 |
|---|---|---|---|
| `revision` | int64 | 水位 | 任一字段变化 |
| `provider_id` | string | 所属 provider | 注册时 |
| `strategy` | string | `fixed_priority`/`weighted_capacity` | 运营改策略 |

---

### A7. `gw:platform:config` — 平台默认参数

- **形态**：String，`value = PlatformConfig JSON`（单个完整文档）

| 字段 | 类型 | 含义 | 变更触发 |
|---|---|---|---|
| `revision` | int64 | 水位 | 任一字段变化 |
| `platform_rpm` | int | 平台级整体 RPM 上限 | 运营改全局限流 |
| `platform_cc` | int | 平台级整体并发上限 | 同上 |
| `default_provider_strategy` | string | route 没显式配 strategy 时的默认值 | 运营改全局策略 |
| `default_keypool_strategy` | string | pool 没显式配时的默认值 | 同上 |
| `default_timeout_ms` | int | 非流式默认超时 | 运营改 SLA |
| `stream_timeout_ms` | int | SSE 流总超时 | 同上 |
| `first_token_timeout_ms` | int | TTFB 看门狗超时 | 同上 |
| `attempt_timeout_ms` | int | 单次 attempt 超时（0=用 default_timeout） | 同上 |
| `max_body_size` | int | 请求体最大字节 | 运营改 |
| `max_fallback_depth` | int | 模型 fallback 链最深步数 | 运营改 |
| `disclosure_policy` | DisclosurePolicy | 暴露给客户端的上游信息策略（mode + overrides） | 运营改披露策略 |
| `provider_budget_policies` | []EffectivePolicy | provider/account/model 级限流策略 | 运营改 provider 限流 |
| `auth` | AuthRuntimeConfig | 热更新的鉴权参数（pre_auth_ip_rpm/abuse_*/idempotency_ttl_sec） | 调防御参数时 |
| `retry_budget` | RetryBudgetConfig | 三层重试预算（max_keys_per_provider/max_providers/total_wall_time_ms） | 调重试策略 |
| `default_markup` | float64 | 计费 markup（×） | 运营改 markup |
| `default_route_policy` | RoutePolicyConfig | 全局路由级默认策略 | 运营改时 |

---

### A8. `gw:routing:overrides` — 路由覆盖

- **干什么**：运营手动 disable / pin 流量；OverrideAutoController 自动写
- **形态**：Hash，`field = "{provider_code}|{base_url}|{upstream_model}"`，`value = ProviderOverride JSON`

| 字段 | 类型 | 含义 | 变更触发 |
|---|---|---|---|
| `revision` | int64 | 水位 | 创建/修改 |
| `scope` | string | scope key（同 field） | 创建时 |
| `action` | string | `disable` / `pin` / 等 | 创建时 |
| `param` | json.RawMessage | action 参数（如 pin 的目标） | 创建时 |
| `effective_from` | int64 (unix sec) | 生效时间 | 创建时 |
| `effective_until` | int64 | 失效时间，控制面到期主动 DEL | 创建时 |
| `reason` | string | 人类可读原因（事故 ID 等） | 创建时 |
| `created_by` | string | 操作员 | 创建时 |
| `created_at` | int64 | 创建时间 | 创建时 |

---

### A9. `gw:revoked_keys` — 撤销 key 列表

- **形态**：Set，`member = key_hash`（64-hex）
- **变更触发**：API key `status = revoked` 时 SADD；key 真删除时 SREM

---

### A10. `gw:ip_blocklist` — IP 黑名单

- **形态**：Set，`member = IP / CIDR`（如 `10.1.2.3` 或 `10.1.2.0/24`）
- **变更触发**：运营加 IP / 安全自动扫描发现恶意 IP 时 SADD

---

### A11. `gw:config:rev:{topology|credential|platform|security}` — Pub/Sub 水位

- **形态**：String，`value = int64`（unix µs 或 commit serial）
- **变更触发**：publisher 提交对应域任一 key 时 `INCR`
- **gateway 用法**：
  - 30s ticker `GET` 比对本地水位；落后则全量 reload 该域
  - Pub/Sub 消息带 revision；`msg.rev <= local` 时 skip 防重

---

## B. 金额 / 准入 / 配额类

### B1. `gw:allow:{scope}:{scope_id}:{period}` — Boolean 准入门

- **形态**：String，`value = "1"`（允许）/ `"0"`（拒绝）
- **变更触发**：
  - **Bootstrap "1"**：KeyMetaCompiler 创建 binding 时（SETNX）
  - **FlipDeny "0"**：billing consumer 累计 cost ≥ limit 时
  - **FlipAllow "1"**：充值 / period 翻转 / 手工解封

### B2. `gw:allow_reason:{scope}:{scope_id}:{period}` — 拒因

- **形态**：String，`value = reason string`（`balance_depleted`/`key_spend_limit_exhausted`/`workspace_budget_exhausted`/`manual_freeze`）
- **变更触发**：与 #B1 同步——FlipDeny 时 SET，FlipAllow 时 DEL

---

### B3. `gw:key_spend_state` — 用量精确账本 *(control-plane only — gateway 不读)*

- **形态**：Hash，`field = key_id`，`value = KeySpendState JSON`
- **状态（T46 决议 2026-05-15）**：
  - 网关从不读这个 key（`RedisKeySpendStore` 是 dead branch，本次删除）。
  - 网关只看 boolean flag `gw:allow:{key_id}`（T54 SimpleAllowanceChecker）。
  - 详细账本由 billing consumer 自己读自己写，对 gateway 透明。
  - 列在这里仅作"知道有这张表存在"的 reference；后续 billing 重构可以自行迁移格式，不会影响 gateway。

---

### B4. `gw:rt:amount:{scope}:{scope_id}:{metric}:{period}` — 金额预扣账本

- **形态**：String，`value = AmountRuntimeState JSON`
- **写方**：gateway Lua 原子 check+reserve+finalize

| 字段 | 类型 | 含义 | 变更触发 |
|---|---|---|---|
| `scope_type` | string | scope 维度（`key`/`workspace`/`tenant`/...） | reserve 时填 |
| `scope_id` | string | scope 实例 ID | reserve 时填 |
| `metric` | string | `amount_usd` | reserve 时填 |
| `period_id` | string | period 实例（如 `202605`） | reserve 时填 |
| `pending_micro_usd` | int64 | 预扣中的金额 | reserve 时 +；finalize/rollback 时 - |
| `settled_micro_usd` | int64 | 已结算金额 | finalize 时 +actual |
| `runtime_revision` | int64 | 单调版本（Lua 防并发） | 每次写时 +1 |
| `state_epoch` | int64 | period 翻转 epoch | period 切换时 +1 |
| `updated_at_unix` | int64 | 最近更新时间 | 每次写时 |

---

### B5. `gw:cfg:limit:*` — 限额元数据缓存

- **形态**：取决于实现（runtime limit_store）；典型为 String/Hash
- **变更触发**：control-server 改 limits 表后写 + 网关 LRU 30s 过期

---

## C. 限流 / 计数类

### C1. `gw:rpm:key:{key_id}:{window}` — 固定窗口 RPM 计数器

- **形态**：counter String，`value = 整数`，Lua `PEXPIRE window_ms`
- **字段**：单一计数值（int），无结构
- **变更触发**：每请求准入时 Lua INCR；窗口到期自动归零

### C2. `gw:tpm:key:{key_id}:1m:{window}` — TPM 计数器

- 同 C1，但 INCRBY 增量是 token 数（input + output）
- **变更触发**：请求结束后从 usage extractor 拿到实际 token 数 INCRBY

### C3. `gw:cc:key:{key_id}:count` — Key 并发计数

- **形态**：counter String
- **变更触发**：请求 dispatch 前 INCR；请求结束 DECR；TTL 缺失（**T46 标注的泄漏风险**）

### C4. `gw:cc:key:{key_id}:lease:{req_id}` — 并发 Lease

- **形态**：String + TTL，`value = "1"`
- **变更触发**：dispatch 前 SET EX；请求结束 DEL；TTL 到期自动释放

### C5. `gw:cc:provider:{provider_id}:count` — Provider 并发计数

- 同 C3，但维度是 provider
- **变更触发**：dispatch 到某 provider 前 INCR；完成 DECR

---

## D. 滥用 / 冷却类

### D1. `gw:abuse:auth_fail:{ip}:{window}` — IP 鉴权失败计数

- **形态**：counter，Lua `PEXPIRE window_ms`
- **变更触发**：KeyValidator 失败时 INCR

### D2. `gw:block:ip:{ip}` — IP 自动封禁

- **形态**：String + TTL，`value = "1"`
- **变更触发**：abuse counter 超阈值时 SET EX；运营 emergency API 也可写

### D3. `gw:key_cooling:{key_id}` — 上游 key 短期冷却

- **形态**：String + TTL，`value = "1"`
- **变更触发**：上游 429/503 时 SET EX（TTL 来自 Retry-After 或默认 30s）

---

## E. 健康 / 熔断

### E1. `gw:health:state:{scope}:{key}` — 跨节点熔断状态(per-entry,带 TTL)

PR-22AS schema 重构:之前是 `gw:health:states:{scope}` HASH(field=scope_key, value=state)且**无 TTL**,导致幽灵 entry 永久占用。现在拆成每个 scope key 独立 String + per-entry TTL + 指数退避。

- **形态**：String，key 即 `gw:health:state:{scope}:{scope_key}`，`scope ∈ {kr, am, pm, pe}`
- **value**：`"open"` / `"half_open"`（Closed 直接 DEL key，不存 closed）

scope_key 形态：
- `kr`：`kr:{provider}:{account_id}:{key_id}:{base_url}:{model}`（key-route 层）
- `am`：`am:{provider}:{account_id}:{base_url}:{model}`（account-model 层，account 已遗弃）
- `pm`：`pm:{provider}:{base_url}:{model}`（provider-model 层）
- `pe`：`pe:{provider}:{base_url}`（provider-endpoint 层）

**TTL 指数退避**（PR-22AS）:
- 每个 entry 维护 in-memory `consecutiveOpens` 计数
- TTL = `mirror_ttl_base_ms * 2^(consecutiveOpens - 1)`,封顶 `mirror_ttl_max_multiplier`
- yaml 默认: base 60s / 120s / 300s / 600s 四层递增; multiplier cap 32/32/16/8
- 第 1 次 Open → 60s,第 2 次 → 120s,...,触顶后稳定
- HalfOpen → Closed 恢复: `consecutiveOpens = 0` + Redis DEL,下次失败重新从 base TTL 起算
- 节点重启 → in-memory counter 清零(接受 trade-off); Redis key 仍按既有 TTL 自然过期

**变更触发**（gateway ScopedCB 转移回调写入）：
- closed → open：SET EX `effective_ttl`,window 内错误率超 FailThreshold
- open → half_open：OpenDuration 计时器到,SET EX(刷新 TTL)
- half_open → closed：probe 成功 RecoveryCount 次 → DEL key
- half_open → open：probe 失败,SET EX(consecutiveOpens++ → 更长 TTL)

每次状态转移除 SET/DEL 外,继续 PUBLISH `gw:health:update`(payload `"scope:key:state"`)广播到其他节点。

**跨节点同步**(`internal/runtime/config_subscriber.go syncHealthSnapshot`):
- 启动期 SCAN `gw:health:state:{scope}:*` 全量拉,用 SetStateFromRemote 同步到本地 ScopedCB
- pubsub event 增量同步: `handleHealthUpdate` 解析 payload → 本地 SetStateFromRemote

**legacy 迁移**(PR-22AS): 启动时 `gw:health:states:*`(旧 HSET schema)被一次性 UNLINK 清理(`cmd/gateway/main.go`); 失败不阻塞启动(best-effort,新代码不读这些 key)。

---

### E2. `gw:kill_switches` — 紧急运营开关

- **形态**：Hash，`field = switch name`，`value = "1"`/`"0"`

12 个预定义开关（来自 `internal/runtime/kill_switch.go`）：
- `kafka_bypass` — 事件改走 redis_streams
- `outbox_pause` — 暂停 outbox worker
- 等（完整列表见代码）

**变更触发**：任意 gateway 节点 admin API Set；HSet + emit OpsEvent 审计

---

## F. 请求级状态

### F1. `gw2:idempotent:{tenant}:{key_id}:{method}:{path}:{idem}` — 幂等键

- **形态**：String + TTL（默认 24h）
- **value 状态机**：
  - `"processing:{body_hash}"` — 正在处理（防并发）
  - `"done:{body_hash}:{response_body}"` — 已完成，重试时直接回放

**变更触发**：
- 请求进入时 Lua SET NX `"processing:..."`
- 响应完成后 Lua CAS `"processing:..."` → `"done:..."`
- TTL 到期自动 DEL

---

### F2. `gw2:req:finalize:pending:{request_id}` — finalize 待结算账本

- **形态**：典型为 Hash 或 String JSON（gateway `dispatch/finalizer.go`）
- **value = finalizePendingLedger JSON**

| 字段 | 类型 | 含义 | 变更触发 |
|---|---|---|---|
| `request_id` | string | 请求 ID | 写入时 |
| `quota_action` | string | `settle`/`rollback` | 请求结束判定 |
| `quota_settlement` | string | 结算策略 | 请求结束判定 |
| `total_tokens` | int | 实际用量 | usage extractor 提供 |
| `finalize_ttl_seconds` | int | finalize 操作 TTL | 配置注入 |
| `quota_reservations` | []QuotaReservation | 准入时的配额预扣记录 | 准入时填 |
| `concurrency_leases` | []ConcurrencyLease | 准入时的并发 lease 记录 | 准入时填 |
| `budget_winner` | int | provider 侧预算中标者索引 | dispatch 决定 |
| `budget_reservations` | []BudgetReservation | provider budget 预扣 | 准入时填 |

**变更触发**：请求快完成时 gateway 写入这个 ledger（防 crash 丢账）；janitor 扫到也读

---

### F3. `gw2:req:finalized:{request_id}` — finalize 幂等标记

- **形态**：String + TTL（动态参数）
- **value**：`"settle"` / `"rollback"` / 任意标记
- **变更触发**：finalize 操作完成后 Lua SET（防止 janitor 重试）

---

### F4. `gw:responses:owner:{response_id}` — Responses API 粘性

- **形态**：String + TTL（30d），`value = ResponseAffinity JSON`

| 字段 | 类型 | 含义 | 变更触发 |
|---|---|---|---|
| `provider_id` | string | 第一次 call 实际命中的 provider | response 创建时 |
| `account_id` | string | provider 账户 ID | 同上 |
| `key_id` | string | 上游 key ID | 同上 |
| `upstream_model` | string | 实际上游模型名 | 同上 |

**变更触发**：Responses API 第一次成功生成 response 时 SET EX 30d；同 response_id 后续调用读这条决定路由

---

## 调用方视角：4 条关键链路

### 链路 1：control-server 写 KeyMeta 全流程

控制面创建 / 修改 API key 时，数据从 PG 编译成 KeyMeta JSON 经 publisher 落到 gateway Redis。

```mermaid
sequenceDiagram
    participant Portal as Portal Frontend
    participant CS as control-server
    participant PG as PostgreSQL
    participant Pub as tokenplatform-publisher
    participant Redis as Gateway Redis
    participant GW as Gateway pod
    Portal->>CS: POST /portal/api/v1/keys (create key)
    CS->>PG: INSERT api_keys, allowance_bindings
    CS->>CS: KeyMetaCompiler.CompileKeyMeta(api_key_id)
    Note over CS: 联表 tenants × workspaces × quotas × policies × allowance_bindings
    CS->>Pub: POST /publish/key-meta (HTTP, bearer auth)
    Note over Pub: outbox row 持久化 (PG)
    Pub->>Pub: replay worker drains outbox
    Pub->>Redis: HSET gw:keymeta {key_hash} {KeyMeta JSON}
    Pub->>Redis: INCR gw:config_rev:credential
    Pub->>Redis: PUBLISH gw:config_update {"type":"key_update", "key_hash":"...", "revision":N}
    Redis-->>GW: pub/sub message
    GW->>GW: keyMetaStore.Invalidate(key_hash)
    Note over GW: 下次 GetByHash 走 Redis 拿到最新
```

### 链路 2：客户端 Idempotency-Key 防重

同一个 idem key 在 24h TTL 内只执行一次，重试时直接回放结果。

```mermaid
sequenceDiagram
    participant Client
    participant GW as Gateway
    participant Redis
    participant UP as Upstream provider
    Client->>GW: POST /v1/chat/completions<br/>Idempotency-Key: idem-xyz
    GW->>Redis: Lua EVAL idempotency_check
    Note over Redis: SET gw2:idempotent:{...} "processing:body_hash"<br/>NX EX 86400
    alt 首次进入
        Redis-->>GW: ok
        GW->>UP: forward request
        UP-->>GW: response
        GW->>Redis: SET gw2:idempotent:{...} "done:body_hash:response_body" EX 86400
        GW-->>Client: 200 response
    else 客户端重试 (网络断了)
        Client->>GW: POST same idem key
        GW->>Redis: Lua EVAL
        Redis-->>GW: "done:body_hash:response_body"
        GW-->>Client: 200 cached response (不打上游)
    else 并发同 idem
        Client->>GW: POST same idem (与首次并发)
        GW->>Redis: Lua EVAL
        Redis-->>GW: "processing:body_hash"
        GW-->>Client: 409 conflict (or 等首次完成 → 回放)
    end
```

### 链路 3：billing 翻 `gw:allow:*` flag（金额耗尽时拒绝）

网关只读 boolean，billing consumer 累计 cost 后异步翻 flag。

```mermaid
sequenceDiagram
    participant GW as Gateway
    participant Kafka
    participant Billing as control-server billing consumer
    participant Redis
    GW->>GW: 请求完成，构建 UsageEvent
    GW->>Kafka: produce gateway.usage_events
    Kafka-->>Billing: consume UsageEvent (含 key_id / cost_micro_usd / scope_attrs)
    Billing->>Billing: PG 累计 spend = used_value + cost
    alt 累计 < limit
        Billing->>Redis: HSET gw:key_spend_state {key_id} {updated JSON}
        Note over Redis: gw:allow:{key_id} 仍是 "1"
    else 累计 >= limit (首次耗尽)
        Billing->>Redis: SET gw:allow:{key_id} "0:balance_depleted"
        Billing->>Redis: SET gw:allow_reason:{key_id} "balance_depleted"
        Billing->>Redis: PUBLISH gw:allow:changes envelope
        Note over GW: 下一个请求 admission 时<br/>AllowanceChecker Lua MGET 拿到 "0"<br/>→ 拒绝 + 回 reason
    end
    Note over Billing: 充值事件 / period 翻篇时反向 FlipAllow:<br/>SET gw:allow:{key_id} "1" + DEL reason
```

### 链路 4：OpenAI Responses API stateful 粘性

```mermaid
sequenceDiagram
    participant Client
    participant GW as Gateway
    participant Redis
    participant UP_A as Provider A
    participant UP_B as Provider B
    Client->>GW: POST /v1/responses {"model":"gpt-4o","input":"hi"}
    GW->>GW: Planner 选 provider (无 previous_response_id → 正常路由)
    GW->>UP_A: forward
    UP_A-->>GW: {"id":"resp_abc", ...}
    GW->>Redis: SET gw:responses:owner:resp_abc<br/>{"provider_id":"openai","key_id":"k1","upstream_model":"gpt-4o"} EX 30d
    GW-->>Client: response with id=resp_abc
    Note over Client: 用户继续对话<br/>带上 previous_response_id=resp_abc
    Client->>GW: POST /v1/responses {"model":"gpt-4o","input":"continue","previous_response_id":"resp_abc"}
    GW->>Redis: GET gw:responses:owner:resp_abc
    Redis-->>GW: {"provider_id":"openai","key_id":"k1",...}
    alt platform.responses_affinity_enabled=true (默认)
        GW->>GW: Planner 强制路由到 (openai, k1, gpt-4o)
        Note over GW: 即使 UP_A 限流 / latency 高,仍强制粘性<br/>(否则上游返回 invalid_encrypted_content)
        GW->>UP_A: forward, server 识别 prev resp 继续 session
        UP_A-->>GW: 200 with new resp_id
    else platform.responses_affinity_enabled=false (T59 emergency disable)
        GW->>GW: Planner 走正常路由 (可能命中 UP_B)
        GW->>UP_B: forward
        UP_B-->>GW: 400 invalid_encrypted_content (粘性破坏)
    end
```

---

## 附录：常见字段类型说明

| 类型 | 单位 / 示例 |
|---|---|
| `int64 (unix µs)` | 1715820000123456 |
| `int64 (unix sec)` | 1715820000 |
| `int64 (micro-USD)` | 1000000 = $1.00 |
| `int64 (nano-USD)` | 1000000000 = $1.00（单价用） |
| `string (UUID)` | 8a02f3a0-1fa7-... |
| `string (64-hex)` | 8a02f3a01fa7...（HMAC-SHA256） |
| `string (RFC3339)` | 2026-05-15T08:00:00Z |
