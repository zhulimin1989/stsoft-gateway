# /portal/tmpconfig 字段到 DB / Redis / Gateway 映射

更新时间：2026-05-06

这份文档用于把当前临时采购侧配置页 `/portal/tmpconfig` 串起来：

```text
portal/tmpconfig 表单
  -> control-server /portal/api/v1/tmpconfig/sync
  -> PostgreSQL 结构化落库
  -> Redis 编译产物发布
  -> gateway 启动 / 热加载消费
```

对应代码入口：

- 前端页面：`tokenplatform-control-frontend/app/(main)/tmpconfig/page.tsx`
- 后端接口：`tokenplatform-control-server/api/portal/tmpconfig.go`
- 后端服务：`tokenplatform-control-server/internal/tmpconfig/service.go`
- Redis 发布：`tokenplatform-control-server/internal/publisher/redis_publisher.go`
- 网关消费：`tokenplatform-gateway/internal/configsync/catalog_loader.go`
- 网关 Redis Key 定义：`tokenplatform-gateway/internal/configsync/redis_keys.go`
- 网关三侧分层总览：`tokenplatform-gateway/docs/网关数据分层与三侧梳理_2026-05-06.md`

---

## 1. 让 gateway 跑起来，最小必须配哪些

如果目标只是先打通“控制面 -> Redis -> gateway 转发”的闭环，最小必需数据是这 5 组：

1. `Provider`
   - 至少要有一个上游供应商。
   - 决定 `base_url`、`api_style/auth_type`、状态。

2. `Provider Account + Credential`
   - 至少要有一个账号和一把可用 key。
   - 决定 `gw:keypool` 里有哪些上游 key 可被 gateway 选中。

3. `Logical Model`
   - 至少要有一个对外模型名。
   - 决定 `gw:model_catalog` 的逻辑模型合同。

4. `Route`
   - 至少要把一个逻辑模型映射到一个 provider/account/upstream_model。
   - 决定 `gw:routes` 的真正转发目标。

5. `Platform Config`
   - 不是绝对必须全填，但建议补上平台默认超时、限额和模型限制。
   - 决定 `gw:platform:config`。

如果没有 `Route`，gateway 虽然能加载模型目录，但无法把请求路由到采购侧实例。
如果没有 `Credential`，gateway 虽然能知道该走哪个 provider/account，但没有上游 key 可发请求。

---

## 2. 发布链路总览

`tmpconfig.Sync()` 做了两件事：

1. 先把页面内容写入 DB
   - `providers`
   - `provider_accounts`
   - `provider_credentials`
   - `supplier_entitlements`
   - `logical_models`
   - `routing_policies`
   - `fallback_policies`
   - `upstream_routes`
   - `platform_configs`

2. 再把 DB 中对应数据编译并发布到 Redis
   - `gw:providers`
   - `gw:model_catalog`
   - `gw:routes`
   - `gw:keypool`
   - `gw:platform:config`
   - 以及 revision / pubsub 通知：
     - `gw:config:rev:topology`
     - `gw:config:rev:credential`
     - `gw:config:rev:platform`
     - `gw:config:update`

发布锁也会持久写入 DB：

- `platform_configs.config_key = gateway_runtime_tmpconfig_publish_state`

一旦 `published=true`，后续再次调用 `/portal/api/v1/tmpconfig/sync` 会直接返回冲突错误。

---

## 3. 字段映射清单

下面按页面分区梳理“表单字段 -> DB -> Redis -> gateway 用途”。

### 3.1 Provider

| 页面字段 | DB 落点 | Redis 产物 | Gateway 用途 | 说明 |
|---|---|---|---|---|
| `provider_code` | `providers.provider_code` | 不直接进入 Redis 值 | 仅作为控制面内查找和路由引用辅助键 | route 表单里可用它反查 provider_id |
| `display_name` | `providers.display_name` | `gw:providers[{provider_id}].name` | 展示、日志、运行时 provider 元信息 | 会发布到 `ProviderInfo.Name` |
| `api_style` | `providers.api_style` | `gw:providers[{provider_id}].auth_type` | gateway 读取 provider 基础信息 | 当前代码把 `api_style` 直接塞进 `auth_type`，语义上更接近“协议/适配风格”而不是严格认证类型 |
| `base_url` | `providers.base_url` | `gw:providers[{provider_id}].base_url` | 上游地址 | 转发时会用到 |
| `status` | `providers.status` | `gw:providers[{provider_id}].status` | provider 是否可用 | `active/disabled` |

Redis 发布方式：

- Hash：`gw:providers`
- field：`provider_id(UUID)`
- value：`ProviderInfo JSON`

---

### 3.2 Provider Account

| 页面字段 | DB 落点 | Redis 产物 | Gateway 用途 | 说明 |
|---|---|---|---|---|
| `account_name` | `provider_accounts.account_name` | 不单独发布；最终体现在 `gw:keypool` field 解析链路中 | 作为采购账号标识 | route 页面用它反查 `provider_account_id` |
| `account_type` | `provider_accounts.account_type` | 无 | 当前 gateway 不直接消费 | 先留作采购侧管理信息 |
| `settlement_currency` | `provider_accounts.settlement_currency` | 无 | 当前 gateway 不直接消费 | 财务/采购信息 |
| `billing_cycle` | `provider_accounts.billing_cycle` | 无 | 当前 gateway 不直接消费 | 财务/采购信息 |
| `status` | `provider_accounts.status` | 间接影响编译结果 | 影响 entitlement 聚合等后续逻辑 | 账号状态本身不单独出现在 Redis payload 中 |

说明：

- `provider_account_id` 才是最终写进 route/keypool 的真实引用。
- 表单里的 `provider_account_name` 主要是为了让人更容易填。

---

### 3.3 Credential / Key Pool

| 页面字段 | DB 落点 | Redis 产物 | Gateway 用途 | 说明 |
|---|---|---|---|---|
| `plaintext` | 加密后写入 `provider_credentials.ciphertext` | `gw:keypool[*].keys[].plaintext` | 上游真实 key | 发布时会经 KMS 格式化后下发给 gateway |
| `masked_value` | `provider_credentials.masked_value` | `gw:keypool[*].keys[].alias` | 日志/展示 | 通常由明文自动脱敏生成 |
| `credential_type` | `provider_credentials.credential_type` | 无 | 当前 tmpconfig 闭环下 gateway 不直接消费 | 先落库，未进入 keypool payload |
| `upstream_rpm_limit` | `provider_credentials.upstream_rpm_limit` | `gw:keypool[*].keys[].rpm_limit` | 上游 key RPM 限流 | 若为 0，可回退到 entitlement 的 `rpm_granted` |
| `upstream_tpm_limit` | `provider_credentials.upstream_tpm_limit` | `gw:keypool[*].keys[].tpm_limit` | 上游 key TPM 限流 | 若为 0，可回退到 entitlement 的 `tpm_granted` |
| `upstream_concurrency_limit` | `provider_credentials.upstream_concurrency_limit` | 无 | 当前 gateway 未从 keypool 使用该字段 | 已落库，尚未编译到 Redis |
| `scheduling_weight` | `provider_credentials.scheduling_config.weight` | `gw:keypool[*].keys[].weight` | key 选择权重 | 0 时默认 1 |
| `scheduling_priority` | `provider_credentials.scheduling_config.priority` | `gw:keypool[*].keys[].priority` | key 选择优先级 | 数字越小越优先由上层策略决定 |
| `status` | `provider_credentials.status` | `gw:keypool[*].keys[].status` | key 是否可选 | 只有 `enabled` 的 credential 会被编译进 keypool |

Redis 发布方式：

- Hash：`gw:keypool`
- field：`{provider_account_id}:{logical_model_name}`
- value：`KeyPoolConfig JSON`

关键点：

- 一个 account × model 会生成一个 keypool field。
- 同一个 account 下的多把 key 会展开为 `keys[]`。
- 没有 key 时，route 虽然存在，但 gateway 没有可用上游凭证。

---

### 3.4 Entitlement / 采购额度

| 页面字段 | DB 落点 | Redis 产物 | Gateway 用途 | 说明 |
|---|---|---|---|---|
| `purchase_type` | `supplier_entitlements.purchase_type` | 无 | 当前 gateway 不直接消费 | 采购属性 |
| `quota_metric` | `supplier_entitlements.quota_metric` | 无 | 当前 gateway 不直接消费 | 采购属性 |
| `quota_amount` | `supplier_entitlements.quota_amount` | 间接可形成 `provider_budgets` | 平台侧 provider budget | 在通用 compiler 路径里可用于按 provider 汇总预算；tmpconfig 当前页也可直接手填 `provider_budgets` |
| `rpm_granted` | `supplier_entitlements.rpm_granted` | 可能回填到 `gw:keypool[*].keys[].rpm_limit` | 上游 key RPM 默认值 | credential 自己没填时使用 |
| `tpm_granted` | `supplier_entitlements.tpm_granted` | 可能回填到 `gw:keypool[*].keys[].tpm_limit` | 上游 key TPM 默认值 | credential 自己没填时使用 |
| `status` | `supplier_entitlements.status` | 间接影响编译 | 仅 active entitlement 会被使用 | 非 active 不参与编译 |

说明：

- 采购额度本身不会单独生成一个 Redis key。
- 它更多是给 keypool 默认限额和 platform/provider budget 提供来源。

---

### 3.5 Logical Model

| 页面字段 | DB 落点 | Redis 产物 | Gateway 用途 | 说明 |
|---|---|---|---|---|
| `model_name` | `logical_models.model_name` | `gw:model_catalog[{model_name}].model_id`；`gw:routes[{model_name}]` 的 field 也用它 | 对外逻辑模型名 | 这是路由入口键，最关键 |
| `display_name` | `logical_models.display_name` | `gw:model_catalog[*].display_name` | 展示和元信息 | - |
| `category` | `logical_models.category` | `gw:model_catalog[*].owned_by` | 当前代码里被映射到 `owned_by` | 这是当前实现的一个“借位映射”，不是严格语义上的 owner |
| `capabilities` | `logical_models.capabilities[]` | `gw:model_catalog[*].capabilities[]` | 路由能力过滤、协议能力感知 | 如 `chat`、`vision`、`reasoning` |
| `context_window` | `logical_models.context_window` | `gw:model_catalog[*].context_window` | 请求限制/模型元信息 | - |
| `max_output_tokens` | `logical_models.max_output_tokens` | `gw:model_catalog[*].max_output` | 请求限制/模型元信息 | - |
| `status` | `logical_models.status` | 无 | 当前 Redis payload 不带该字段 | 先落库 |
| `is_public` | `logical_models.is_public` | 无 | 当前 Redis payload 不带该字段 | 先落库 |

Redis 发布方式：

- Hash：`gw:model_catalog`
- field：`logical_model_name`
- value：`ModelCatalogEntry JSON`

---

### 3.6 Routing Policy / Fallback

| 页面字段 | DB 落点 | Redis 产物 | Gateway 用途 | 说明 |
|---|---|---|---|---|
| `routing_policy.is_default` | `routing_policies.is_default` | 无 | 当前 route payload 不使用 | 先落库 |
| `routing_policy.strategy_type` | `routing_policies.strategy_type` | `gw:routes[*].default_strategy` | 路由策略 | 这是当前真正生效的 routing_policy 字段 |
| `routing_policy.strategy_config` | `routing_policies.strategy_config` | 无 | 当前未编译进 Redis | 已落库但 gateway 暂不消费 |
| `routing_policy.status` | `routing_policies.status` | 无 | 当前未编译进 Redis | 已落库 |
| `fallback_model` | `fallback_policies.target_logical_model_id` | `gw:routes[*].fallback_model` | 模型降级链路 | 最终 Redis 写的是目标模型名，不是 UUID |

说明：

- 当前 tmpconfig 闭环里，routing policy 真正进入 gateway 的只有 `strategy_type`。
- `strategy_config` 虽然前端支持 JSON 结构，但还没有编译进 `gw:routes`。

---

### 3.7 Route

| 页面字段 | DB 落点 | Redis 产物 | Gateway 用途 | 说明 |
|---|---|---|---|---|
| `provider_code` | 不直接落最终列；用于反查 `provider_id` | 最终写成 `gw:routes[*].providers[].provider_id` | 指向具体 provider | 表单友好字段 |
| `provider_account_name` | 不直接落最终列；用于反查 `provider_account_id` | 最终写成 `gw:routes[*].providers[].account_id` | 指向具体采购账号 | 表单友好字段 |
| `upstream_model_name` | `upstream_routes.upstream_model_name` | `gw:routes[*].providers[].upstream_model` | 决定真正调用哪个上游模型 | 这是采购侧最关键字段之一 |
| `routing_priority` | `upstream_routes.routing_priority` | `gw:routes[*].providers[].priority` | 固定顺序 / 优先级策略 | - |
| `routing_weight` | `upstream_routes.routing_weight` | `gw:routes[*].providers[].weight` | 加权路由 | 当前编译时会转成 `int`，小数部分会丢失 |
| `status` | `upstream_routes.status` | `gw:routes[*].providers[].status` | route 是否可用 | `active/disabled/draining` 等 |
| `api_version` | `upstream_routes.api_version` | `gw:routes[*].providers[].api_version` | 上游 API 版本覆盖 | 例如 Azure/OpenAI 版本号 |
| `adapter` | `upstream_routes.adapter` | `gw:routes[*].providers[].adapter` | 强制指定适配器 | 如 `openai` / `anthropic` / `gemini` / `zhipu` |

Redis 发布方式：

- Hash：`gw:routes`
- field：`logical_model_name`
- value：`RouteConfig JSON`

关键点：

- route 决定“一个逻辑模型最终打到哪个采购实例”。
- route 本身不带明文 key，key 需要另一个 `gw:keypool` field 配合。

---

### 3.8 Platform Config

| 页面字段 | DB 落点 | Redis 产物 | Gateway 用途 | 说明 |
|---|---|---|---|---|
| `platform_rpm` | `platform_configs[gateway_runtime_tmpconfig].config_value.platform_rpm` | `gw:platform:config.platform_rpm` | 平台总 RPM 限流 | - |
| `platform_cc` | 同上 | `gw:platform:config.platform_cc` | 平台总并发限制 | - |
| `default_strategy` | 同上 | `gw:platform:config.default_strategy` | 默认路由策略 | 空值会补成 `fixed_order` |
| `default_markup` | 同上 | `gw:platform:config.default_markup` | 平台默认加价 | 当前 gateway 主要是配置透传 |
| `default_timeout_ms` | 同上 | `gw:platform:config.default_timeout_ms` | 默认请求超时 | - |
| `stream_timeout_ms` | 同上 | `gw:platform:config.stream_timeout_ms` | 流式超时 | - |
| `first_token_timeout_ms` | 同上 | `gw:platform:config.first_token_timeout_ms` | 首 token 超时 | - |
| `attempt_timeout_ms` | 同上 | `gw:platform:config.attempt_timeout_ms` | 单次 attempt 超时 | - |
| `max_body_size` | 同上 | `gw:platform:config.max_body_size` | 请求体大小限制 | - |
| `model_limits` | 同上 | `gw:platform:config.model_limits` | 每模型限额/限流等扩展配置 | JSON 透传 |
| `provider_budgets` | 同上 | `gw:platform:config.provider_budgets` | 每 provider 预算约束 | 在 tmpconfig 发布链路中是页面 JSON 直发 Redis，不走聚合重算 |

Redis 发布方式：

- String：`gw:platform:config`
- value：`PlatformConfig JSON`

---

### 3.9 Publish State / 发布锁

| 页面字段 / 状态 | DB 落点 | Redis 产物 | Gateway 用途 | 说明 |
|---|---|---|---|---|
| `publish_state.status` | `platform_configs[gateway_runtime_tmpconfig_publish_state]` | 无 | gateway 不消费 | 只给控制面自己做发布锁 |
| `publish_state.published` | 同上 | 无 | gateway 不消费 | `true` 后禁止再次发布 |
| `publish_state.published_at` | 同上 | 无 | gateway 不消费 | 审计信息 |
| `publish_state.published_by` | 同上 | 无 | gateway 不消费 | 审计信息 |

这块是持久态发布锁，符合“发布过就不能再次发布”的要求。

---

## 4. Redis 产物和 gateway 消费关系

tmpconfig 当前页最终会影响 gateway 的 5 类核心运行数据：

| Redis Key | 由 tmpconfig 哪部分生成 | gateway 如何使用 |
|---|---|---|
| `gw:providers` | Provider | 提供上游 endpoint / provider 基础信息 |
| `gw:model_catalog` | Logical Model | 提供逻辑模型合同、能力、窗口、输出上限 |
| `gw:routes` | Route + RoutingPolicy + Fallback | 决定模型如何选采购实例 |
| `gw:keypool` | Credential + Entitlement + Account/Model 绑定 | 决定具体使用哪把上游 key |
| `gw:platform:config` | Platform Config | 提供平台级限额、默认策略、超时、预算 |

gateway 启动或热更时会从这些 key 加载：

- `internal/configsync/catalog_loader.go`
- `internal/runtime/config_subscriber.go`

---

## 5. 当前实现里几个要注意的点

### 5.1 已经闭环的

- Provider -> `gw:providers`
- Model -> `gw:model_catalog`
- Route -> `gw:routes`
- Credential -> `gw:keypool`
- Platform Config -> `gw:platform:config`
- 发布锁 -> DB 持久态

### 5.2 已落库但还没真正进 gateway 运行时的字段

- `provider_accounts.account_type`
- `provider_accounts.settlement_currency`
- `provider_accounts.billing_cycle`
- `provider_credentials.credential_type`
- `provider_credentials.upstream_concurrency_limit`
- `routing_policies.is_default`
- `routing_policies.strategy_config`
- `routing_policies.status`
- `logical_models.status`
- `logical_models.is_public`
- `supplier_entitlements.purchase_type`
- `supplier_entitlements.quota_metric`

这些字段现在主要是“采购侧/平台侧管理信息”或“为后续扩展预留”。

### 5.3 当前实现里的几个语义偏差

1. `provider.api_style -> gw:providers.auth_type`
   - 现在代码直接把 `api_style` 填到了 `ProviderInfo.AuthType`。
   - 如果后面要严格区分“认证方式”和“协议适配方式”，建议拆字段。

2. `logical_models.category -> gw:model_catalog.owned_by`
   - 当前 `owned_by` 实际装的是 `category`。
   - 如果后面要表达真正 owner/provider，建议单独修正编译逻辑。

3. `routing_weight` 是 `float64`，但发布到 gateway 时会转 `int`
   - 小数权重会丢失。
   - 当前页面最好按整数使用。

4. `provider_budgets` 在 tmpconfig 路径里是“页面 JSON 直发”
   - 和通用 compiler 里“从 entitlement 聚合 provider budget”的路径不一样。
   - 如果后续要统一规则，需要二选一：手填优先 or 自动聚合优先。

---

## 6. 建议的使用口径

当前 `/portal/tmpconfig` 更适合定义成：

- 一个“采购侧最小闭环引导页”
- 目标是尽快把 provider / account / key / model / route / platform 这几块补齐
- 先服务于 gateway 启动和联调
- 不追求覆盖全部控制面领域语义

建议你后续在产品口径上把字段分两层：

1. `运行时必需字段`
   - 一定会进入 Redis，并被 gateway 消费
   - 应该优先做成下拉、模板化、必填校验

2. `采购管理字段`
   - 先落库，不一定进入 gateway
   - 可以后续再逐步提升到正式采购侧页面

如果要继续往前收敛，下一步最值得补的是：

- 把“运行时必需字段”和“仅管理字段”在页面上直接分组标注
- 给 `strategy_config`、`credential_type`、`upstream_concurrency_limit` 补上“当前仅落库未生效”的提示
- 再补一版“页面字段 -> Redis 示例 JSON”文档，方便联调和验收
