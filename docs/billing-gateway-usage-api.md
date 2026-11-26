# Billing API Reference

更新时间: 2026-05-13

本文档覆盖 billing 服务当前对外、对内和对 Publisher 的接口边界。Publisher 部分参考 `/Users/shineli/Desktop/2026-05-13-publisher-api-reference.md`，不修改发布方文档。

多产品用户管理上线后，`tenant_id` 的含义是账号 / workspace id，不再兼容 userId。Publisher/Gateway 联动变更见 [Publisher / Gateway Tenant Contract Change](./publisher-gateway-tenant-contract-change.md)。

## 1. 服务边界

Billing 是计费、余额、积分、订阅、订单、支付实例、用量计价策略的唯一执行方。调用方按安全域拆分:

| 调用方 | API 前缀 | 用途 |
| --- | --- | --- |
| user 前端 | user-server `/api/billing/*`, `/api/payment/*` | 用户查看套餐、余额、账单、下单、查订单；user-server 仅做 facade，实际请求转发到 billing |
| gateway | Kafka `gateway.usage_events` topic | 转发链路 UsageEvent v2 入账、最终扣费 |
| gateway fallback/local | `/api/internal/billing/usage/*` | 本地开发、灰度或 Kafka 不可用时的 HTTP 入账、报价、预授权、最终扣费 |
| admin | `/api/internal/billing/admin/*` | 运营管理产品、套餐、订单、余额、积分、策略、支付配置 |
| payment provider | `/api/payment/notify/*` | 微信、支付宝、Stripe 异步通知 |
| Publisher | 由 billing/admin 主动调用 `/billing/api/v1/key-balance/*` | 给转发平面同步 key 是否仍有额度 |

所有 JSON API 默认响应:

```json
{
  "code": 0,
  "message": "ok",
  "data": {}
}
```

## 2. 通用安全约定

- 用户侧接口使用登录态鉴权；公开接口只限套餐、产品、加量包列表和支付回调。生产链路中 user-server 只代理到内网 billing，不直接读写 billing 数据库。
- internal billing API 使用 `x-billing-internal-token: <BILLING_INTERNAL_TOKEN>`，未配置 token 时服务拒绝访问。
- internal API 生产环境只允许内网、VPC、专线、VPN、service mesh 或私有 LB 访问。
- 如果跨公网传输，必须使用 HTTPS，并建议叠加 mTLS、IP allowlist 或服务网格身份校验。
- `deduct` 必须使用稳定幂等键，超时重试不得生成新键。
- gateway 生产事件入口默认走 Kafka `gateway.usage_events` topic；billing 只订阅 `UsageEvent v2`。`RequestEvent` 仅用于 audit/debug join，不作为扣费权威。
- 支付回调必须使用原始 body 验签；微信、支付宝按通知 ID 做重放保护，Stripe 按签名头验签。
- 不在 Publisher、日志或文档中传明文上游 key。Publisher key-pool 默认下发 gateway 合约格式：本地模式为 `enc:local:<base64(nonce|ciphertext|tag)>`，AWS KMS 模式为 `enc:<base64(CiphertextBlob)>`；确需本地调试才可显式打开 `PUBLISHER_ALLOW_PLAINTEXT_UPSTREAM_KEYS=true`，生产环境会忽略该开关。

## 3. 用户 Billing API

Base URL: `USER_API_URL/api/billing`

| 方法 | 路径 | 鉴权 | 说明 |
| --- | --- | --- | --- |
| `GET` | `/plans?productId=` | 公开 | 查询订阅套餐 |
| `GET` | `/products` | 公开 | 查询启用产品 |
| `GET` | `/bundles` | 公开 | 查询组合套餐 |
| `GET` | `/booster-packs?productId=` | 公开 | 查询加量包 |
| `GET` | `/balance` | 用户 | 查询余额，返回 `balanceCents`, `balanceUsd` |
| `GET` | `/current-subscription?productId=` | 用户 | 查询当前有效订阅 |
| `GET` | `/credits-summary` | 用户 | 查询积分摘要 |
| `GET` | `/credits?productId=` | 用户 | 查询双池积分余额 |
| `GET` | `/transactions?page=&pageSize=&productId=` | 用户 | 查询余额流水 |
| `GET` | `/credit-transactions?page=&pageSize=&productId=` | 用户 | 查询积分流水 |
| `GET` | `/daily-summary?startDate=&endDate=&apiKeyId=` | 用户 | 查询日账单汇总，可按 API Key 过滤 |
| `GET` | `/monthly-summary?year=` | 用户 | 查询月账单汇总 |
| `GET` | `/export?type=&startDate=&endDate=&year=` | 用户 | 导出 CSV，`type=daily/monthly/transactions` |

## 4. 用户 Payment API

Base URL: `USER_API_URL/api/payment`

| 方法 | 路径 | 鉴权 | 说明 |
| --- | --- | --- | --- |
| `POST` | `/create` | 用户 | 创建订单 |
| `GET` | `/orders` | 用户 | 查询当前用户订单 |
| `GET` | `/orders/:id` | 用户 | 查询订单详情 |
| `GET` | `/orders/:id/status` | 用户 | 轻量轮询支付状态 |
| `POST` | `/orders/:id/cancel` | 用户 | 取消未支付订单 |
| `POST` | `/notify/wechat` | 公开回调 | 微信支付 V3 通知，验签、解密、重放保护 |
| `POST` | `/notify/alipay` | 公开回调 | 支付宝 form 回调，验签、重放保护 |
| `POST` | `/notify/stripe` | 公开回调 | Stripe webhook，使用 `stripe-signature` 验签 |

`POST /create` 使用 `createOrderSchema`，常见字段包括 `orderType`、`planId`、`bundleId`、`boosterPackId`、`channel`、`currency`、`successUrl`、`cancelUrl`。Stripe 下单如果前端未传回跳地址，后端会基于 `origin`、`referer` 或 `x-forwarded-*` 自动补齐。

## 5. Gateway Usage API

生产推荐入口: Kafka `gateway.usage_events` topic。

HTTP fallback Base URL: `BILLING_SERVICE_URL/api/internal/billing/usage`

鉴权 Header:

```http
x-billing-internal-token: <BILLING_INTERNAL_TOKEN>
content-type: application/json
```

### 5.1 推荐事件流程

Gateway 如果已经产生 `UsageEvent v2`，生产应直接写 Kafka `gateway.usage_events`。Billing 只订阅 UsageEvent v2；RequestEvent 仅用于 audit/debug。HTTP fallback 只作为本地开发、灰度或 Kafka 不可用时的临时路径。

```mermaid
sequenceDiagram
  participant Client
  participant Gateway
  participant Billing
  participant Publisher
  participant Upstream

  Client->>Gateway: OpenAI-compatible request with API Key
  Gateway->>Upstream: forward request
  Upstream-->>Gateway: response + usage / error
  Gateway->>Billing: Kafka gateway.usage_events with UsageEvent v2
  Billing->>Billing: skip or map event to usage deduct
  Billing-->>Publisher: PUT /billing/api/v1/key-balance/{key_id}
  Gateway-->>Client: final response
```

Gateway Kafka UsageEvent 认证契约（v1）:

- 仅 `gateway.usage_events` 的 UsageEvent 携带 `x-billing-key-id`、`x-billing-timestamp`、`x-billing-signature`；Request/Ops/RawBody 事件不受影响。
- 签名输入为 `gateway-usage-hmac-v1\n<kid>\n<unix-seconds>\n<sha256hex(exact Kafka value bytes)>`，恰好四行且末尾无换行；签名值为 HMAC-SHA256 的 64 位小写 hex。
- live 消息继续携带 `gateway-event-min-supported-version`。outbox usage 重放保持 worker 传入的既有 key（当前为持久化行的 `request_id`）与实际 payload bytes，只按重放时刻补认证 headers；不尝试重建未持久化的 live tenant key，不伪造历史 version header，也不修改 outbox schema。
- Gateway 配置 `KAFKA_USAGE_HMAC_REQUIRED=true` 时，`KAFKA_USAGE_HMAC_KEY_ID` 或 `KAFKA_USAGE_HMAC_SECRET` 任一缺失都会启动失败。key id 必须匹配 `^[A-Za-z0-9._-]{1,64}$`；secret 必须为 32–4096 UTF-8 bytes，按配置精确字节使用，首尾空白会报错而不会被静默 trim。该 secret 必须独立于用户 API Key 的 `HMAC_SECRET` 和上游密钥加密的 `KMS_HMAC_SECRET`。

Kafka consumer 配置:

| 环境变量 | 默认值 | 说明 |
| --- | --- | --- |
| `BILLING_USAGE_KAFKA_ENABLED` | `false` | 设为 `true` 后 billing 启动 Kafka consumer |
| `BILLING_USAGE_KAFKA_BROKERS` | 空 | MSK `bootstrapBrokerStringVpcConnectivitySaslScram`，逗号分隔 |
| `BILLING_USAGE_KAFKA_TOPICS` | `gateway.usage_events` | 订阅 topic，生产建议只订 gateway UsageEvent v2 |
| `BILLING_USAGE_KAFKA_GROUP_ID` | `billing-ledger-v1` | billing 独立 consumer group，不与其他服务共用 |
| `BILLING_USAGE_KAFKA_CLIENT_ID` | `ruidong-billing` | Kafka client id |
| `BILLING_USAGE_KAFKA_CONCURRENCY` | `3` | 分区并发消费数 |
| `BILLING_USAGE_KAFKA_SECURITY_PROTOCOL` | `SASL_SSL` | MSK multi-VPC private connectivity 要求使用 `SASL_SSL` |
| `BILLING_USAGE_KAFKA_SSL` | `true` | Kafka TLS，生产不要关闭 |
| `BILLING_USAGE_KAFKA_USERNAME` / `BILLING_USAGE_KAFKA_PASSWORD` | 空 | MSK SCRAM 凭据，由部署系统或 Secret Manager 注入 |
| `BILLING_USAGE_KAFKA_SASL_MECHANISM` | `scram-sha-512` | 对应 MSK `SCRAM-SHA-512` |
| `BILLING_USAGE_KAFKA_CONNECTION_TIMEOUT_MS` | `10000` | Kafka 连接超时 |
| `BILLING_USAGE_KAFKA_REQUEST_TIMEOUT_MS` | `30000` | Kafka 请求超时 |
| `BILLING_USAGE_KAFKA_RETRIES` | `8` | Kafka 客户端重试次数 |

Consumer 运行语义:

- billing 显式设置 `autoCommit=false`，不会在拉到消息后自动提交 offset。
- `GatewayRequestEventBillingService.process()` 返回成功后，billing 才提交 `topic/partition/offset+1`。
- 处理失败、入账失败、解析失败时不提交 offset，Kafka 会重新投递。
- 本地入账使用 `request_id` / `gateway:request:{request_id}` 做幂等，允许重复投递但不能重复扣费。

HTTP fallback 事件入口:

```http
POST /api/internal/billing/usage/events/request
x-billing-internal-token: <BILLING_INTERNAL_TOKEN>
content-type: application/json
```

Billing 处理规则:

- 使用 `base.key_id` 作为 `apiKeyId`，它必须等于 admin 本地 `ApiKey.id`。
- 优先使用 `request.upstream_model` 作为计费模型；fallback 场景使用最终成功 attempt 对应的实际上游模型。
- `usage.input_tokens` 映射为输入 token；`usage.output_tokens + usage.reasoning_tokens` 映射为输出 token；`usage.cache_hit_tokens` 和 `usage.cache_write_tokens` 映射为 cache read/write token。
- 幂等键固定为 `gateway:request:{request_id}`，同一请求重试不会重复扣费。
- `request.is_idempotent_replay=true`、`error.stage=ingress/auth`、`error.type=quota_exceeded/rate_limited/internal`、`quota_settlement=pending` 或零用量会跳过扣费。
- `usage.status=success` 正常扣费；`usage.status=failure` 且 `token_source=provider` 时，说明已经拿到供应商 usage，也会按实际 token 入账。
- **SSE 异常 token 可信度判断**（2026-05-24 起）：UsageEvent 不再携带 `disconnect_stage` 字段。billing 若需要区分"完整成功的 token 计数"和"SSE 中断 fallback 估算的 token 计数"，按 `request_id` join `RequestEvent.usage.disconnect_stage`（值 `stream_start` / `stream_mid` 表示估算 token，可信度低）。组合 `token_source` + `disconnect_stage` 决定是否走对账。
- 事件扣费成功后会写入 `token_usage`，用于 API Key 花费、用户账单和 Publisher key-balance 刷新。
- 每条事件都会写入 `gateway_billing_events` 审计表，状态为 `RECEIVED`、`DEDUCTED`、`SKIPPED` 或 `FAILED`，admin 可以按 requestId、key、用户、产品、模型和状态查询。
- RequestEvent 属于上游调用后的事实结算。PAYG 余额场景会允许最终扣成负数，避免 gateway 已经产生上游成本但 billing 因余额竞态丢账；是否允许继续请求仍由 Publisher key-balance / gateway gate 控制。

成功响应:

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "action": "deducted",
    "requestId": "req-2026-05-14-abc123",
    "billing": {
      "success": true,
      "allowed": true,
      "unit": "BALANCE"
    },
    "mapped": {
      "apiKeyId": "key_123",
      "modelName": "gpt-4o-2024-08-06",
      "inputTokens": 1200,
      "outputTokens": 800,
      "cachedInputTokens": 400,
      "cacheWriteInputTokens": 0,
      "totalTokens": 2000
    }
  }
}
```

跳过响应:

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "action": "skipped",
    "requestId": "req-2026-05-14-def456",
    "reason": "auth_error"
  }
}
```

### 5.2 兼容命令式流程

`/quote`、`/authorize`、`/deduct` 保留给还没有接入 RequestEvent 的调用方。新 gateway 不应再把 RequestEvent 拆散后自己拼老接口，应该直接调 `/events/request`。

```mermaid
sequenceDiagram
  participant Client
  participant Gateway
  participant Billing
  participant Publisher
  participant Upstream

  Client->>Gateway: OpenAI-compatible request with API Key
  Gateway->>Billing: POST /quote
  Billing-->>Gateway: price quote
  Gateway->>Billing: POST /authorize
  Billing-->>Gateway: allowed / denied
  Gateway->>Upstream: forward request
  Upstream-->>Gateway: response + token usage
  Gateway->>Billing: POST /deduct with apiKeyId and idempotencyKey
  Billing-->>Gateway: committed usage charge
  Billing-->>Publisher: PUT /billing/api/v1/key-balance/{key_id}
  Gateway-->>Client: final response
```

建议:

- 非流式请求: 转发前调用 `authorize`，拿到上游实际 usage 后调用 `deduct`。
- 流式请求: 转发前用 `max_tokens` 或产品默认上限做 `authorize` 预校验，流结束后用实际 token 调 `deduct`。
- 如果 `authorize.allowed=false`，gateway 直接拒绝请求，不再转发上游。
- 如果 `deduct` 网络超时，gateway 必须使用同一个 `idempotencyKey` 重试。

### 5.3 请求字段

`quote`、`authorize`、`deduct` 的公共字段:

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `apiKeyId` | string | gateway 必填 | 本次请求使用的 API Key ID。billing 用它解析用户、产品、预算并刷新 Publisher `key-balance` |
| `userId` | string | 兼容字段 | 无 `apiKeyId` 的老调用可传；gateway 不应依赖它作为计费依据 |
| `tenantId` | string | fallback 必填 | 无 `apiKeyId` 时必须传真实账号 / workspace id；billing 会校验用户成员关系 |
| `email` | string | 兼容字段 | 无 `apiKeyId` 和 `userId` 时可用 email 解析用户 |
| `productId` | string | 兼容字段 | 无 `apiKeyId` 或 API Key 未绑定产品时可传 |
| `productSlug` | string | 兼容字段 | 无 `apiKeyId` 或 API Key 未绑定产品时可传 |
| `modelName` | string | 是 | 模型名，必须与 billing 模型定价表一致 |
| `inputTokens` | number | 否 | 输入 token，默认 `0` |
| `outputTokens` | number | 否 | 输出 token，默认 `0` |
| `cachedInputTokens` | number | 否 | cache read token，默认 `0` |
| `cacheWriteInputTokens` | number | 否 | cache write token，默认 `0` |
| `billingUnit` | `AUTO` \| `BALANCE` \| `CREDITS` | 否 | 默认 `AUTO`。PAYG 走余额，订阅产品走积分 |

`deduct` 额外字段:

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `source` | string | 是 | 来源，建议 `gateway:<region>:<provider>:<model>` |
| `idempotencyKey` | string | 是 | 幂等键，建议 `requestId:model:final` |
| `requestId` | string | 否 | gateway 或上游请求 ID |

当 `apiKeyId` 存在时，billing 只信本地 `ApiKey` 记录解析 `tenantId/userId/productId/productSlug`。gateway 即使传了这些字段，也不作为权威计费依据；如果事件 `tenantId` 与本地 API Key 绑定不一致，billing 会按本地绑定扣费并记录 mismatch 审计原因。

### 5.4 POST /quote

计算基础价格和折扣后价格，不检查余额，不扣费。

```bash
curl -X POST "$BILLING_SERVICE_URL/api/internal/billing/usage/quote" \
  -H "content-type: application/json" \
  -H "x-billing-internal-token: $BILLING_INTERNAL_TOKEN" \
  -d '{
    "apiKeyId": "key_123",
    "modelName": "claude-haiku-4-5-20251001",
    "inputTokens": 1000,
    "outputTokens": 500,
    "billingUnit": "BALANCE"
  }'
```

余额计费响应:

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "unit": "BALANCE",
    "userId": "user_123",
    "productId": "product_id",
    "productSlug": "PAYG",
    "modelName": "claude-haiku-4-5-20251001",
    "baseCostUsd": "0.0035",
    "effectiveCostUsd": "0.0028",
    "amountCents": 0,
    "policy": {
      "id": "policy_id",
      "scope": "USER",
      "modelName": null,
      "priceMultiplier": "0.8",
      "creditMultiplier": null,
      "priority": 100
    }
  }
}
```

积分计费响应会返回 `subscriptionId`、`planId`、`baseCreditCost`、`creditCost`。

### 5.5 POST /authorize

校验余额、积分或授信额度，不扣费。

成功响应:

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "allowed": true,
    "quote": {
      "unit": "BALANCE",
      "effectiveCostUsd": "0.0035"
    },
    "balanceCents": 1200,
    "projectedBalanceCents": 1199,
    "creditLimitCents": 0
  }
}
```

常见拒绝:

| `reason` | 含义 | gateway 行为 |
| --- | --- | --- |
| `user_required` | 没有可解析用户 | 返回未授权或配置错误 |
| `insufficient_balance` | 余额不足 | 返回额度不足 |
| `insufficient_credits` | 积分不足 | 返回额度不足 |

### 5.6 POST /deduct

提交实际用量并扣费。该接口内部会再次执行 `authorize`，可以单独作为最终提交接口使用。

```bash
curl -X POST "$BILLING_SERVICE_URL/api/internal/billing/usage/deduct" \
  -H "content-type: application/json" \
  -H "x-billing-internal-token: $BILLING_INTERNAL_TOKEN" \
  -d '{
    "apiKeyId": "key_123",
    "modelName": "claude-haiku-4-5-20251001",
    "inputTokens": 1000,
    "outputTokens": 500,
    "billingUnit": "BALANCE",
    "source": "gateway:us-east-1:anthropic:claude-haiku-4-5-20251001",
    "requestId": "gw_req_abc",
    "idempotencyKey": "gw_req_abc:final"
  }'
```

余额扣费成功:

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "success": true,
    "allowed": true,
    "unit": "BALANCE",
    "quote": {
      "unit": "BALANCE",
      "effectiveCostUsd": "0.0035"
    },
    "balanceCentsAfter": 1199,
    "balanceUsdAfter": 11.9965
  }
}
```

积分扣费成功:

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "success": true,
    "allowed": true,
    "unit": "CREDITS",
    "quote": {
      "unit": "CREDITS",
      "creditCost": 15
    },
    "quotaCreditsAfter": 985,
    "bonusCreditsAfter": 0,
    "grantCreditsAfter": 0,
    "totalCreditsAfter": 985
  }
}
```

幂等语义:

- 首次成功扣费后，billing 保存 `idempotencyKey` 和响应。
- 重试同一 `idempotencyKey` 返回同一响应，不重复扣费。
- 如果同一幂等键正在处理中，会返回 `success=false, reason=idempotency_in_progress`，gateway 应短暂等待后用相同键重试。

## 6. Admin Billing API

Base URL: `BILLING_SERVICE_URL/api/internal/billing/admin`

鉴权同样使用 `x-billing-internal-token`，同时由 admin 侧权限控制 `RequireAdminPermission` 约束具体操作。

| 分组 | 方法和路径 | 说明 |
| --- | --- | --- |
| 订单 | `GET /orders`, `GET /orders/:id`, `POST /orders/:id/cancel`, `POST /orders/:id/retry`, `POST /orders/:id/refund` | 订单查询、取消、重试、退款 |
| 运营统计 | `GET /stats`, `GET /revenue`, `GET /revenue/overview?days=`, `GET /finance-reports?month=`, `GET /transactions` | 仪表盘、收入、财务报表、流水 |
| 订阅 | `GET /subscriptions` | 用户订阅列表 |
| 套餐 | `GET /plans`, `GET /plans/:id`, `POST /plans`, `POST /plans/:id` | 套餐列表、详情、创建、更新 |
| 套餐价格 | `GET /plans/:id/prices`, `PUT /plans/:id/prices/:currency`, `DELETE /plans/:id/prices/:currency` | 多币种价格管理 |
| 组合套餐 | `GET /bundles`, `GET /bundles/:id`, `POST /bundles`, `PUT /bundles/:id`, `DELETE /bundles/:id` | bundle SKU 管理 |
| 产品 | `GET /products`, `POST /products`, `PUT /products/:id`, `DELETE /products/:id` | 产品管理，支持 `SUBSCRIPTION`、`PAY_AS_YOU_GO`、`CODING_PLAN` |
| 加量包 | `GET /booster-packs`, `POST /booster-packs`, `PUT /booster-packs/:id`, `DELETE /booster-packs/:id` | booster pack 管理 |
| 用户余额 | `GET /users/:id/balance`, `POST /users/:id/adjust-balance` | 查询和调额 |
| 用户积分 | `GET /users/:id/credit-overview`, `POST /users/:id/grant-credits`, `POST /users/:id/ensure-default-free-plan` | 积分概览、赠送积分、兜底 Free 套餐 |
| 支付实例 | `GET /payment-instances`, `POST /payment-instances`, `PUT /payment-instances/:id`, `DELETE /payment-instances/:id` | 支付渠道实例配置，敏感字段加密存储、响应脱敏 |
| PAYG 模型定价 | `GET /payg-model-pricing?productId=`, `PUT /payg-model-pricing`, `DELETE /payg-model-pricing?productId=&modelName=` | 产品级模型价格覆盖 |
| usage 调试 | `POST /usage/quote`, `POST /usage/authorize`, `POST /usage/deduct` | admin 内部调试同 gateway usage 逻辑 |
| Gateway 事件审计 | `GET /gateway-events`, `GET /gateway-events/:requestId`, `POST /gateway-events/:requestId/retry` | 查询 RequestEvent 入账状态、原始事件、扣费结果和失败重试 |
| 用量策略 | `GET /usage-policies?productId=`, `POST /usage-policies`, `PUT /usage-policies/:id`, `DELETE /usage-policies/:id` | 用户、分群、全局折扣和计价策略 |

Gateway 事件审计查询参数:

| 字段 | 说明 |
| --- | --- |
| `page`, `pageSize` | 分页，`pageSize` 最大 100 |
| `status` | `RECEIVED` / `DEDUCTED` / `SKIPPED` / `FAILED` |
| `requestId` | 模糊匹配 gateway request id |
| `apiKeyId`, `userId`, `productId`, `modelName` | 精确或模型名模糊过滤 |

Admin API 透出相同能力:

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `GET` | `/api/admin/gateway-billing-events` | 运营查询 gateway 事件入账列表 |
| `GET` | `/api/admin/gateway-billing-events/:requestId` | 查看原始事件、映射字段、扣费响应、错误原因 |
| `POST` | `/api/admin/gateway-billing-events/:requestId/retry` | 用原始 `raw_event` 重新执行入账，幂等键不变，不会重复扣已成功事件 |

## 7. Publisher 联动

Publisher 文档中的三类接口已由代码统一封装:

| 业务事件 | Publisher API | 本地触发点 |
| --- | --- | --- |
| API Key 创建、更新、启停 | `PUT /portal/api/v1/keys` | `ApiKeyService`、`AdminService` |
| API Key 删除、吊销 | `POST /portal/api/v1/revoked-keys`, `DELETE /portal/api/v1/keys/{key_hash}`, `DELETE /billing/api/v1/key-balance/{key_id}` | `ApiKeyService`、`AdminService` |
| 余额、充值、扣费、订阅变化 | `PUT /billing/api/v1/key-balance/{key_id}` | `BillingService`、`UsageBillingStrategyService`、`RdclawService` |
| Channel、Model、Route 变化 | `/ops/api/v1/providers/*`, `/ops/api/v1/models/*`, `/ops/api/v1/key-pools/*` | `ChannelService`、`ChannelAdminService` |

身份映射:

| 本地字段 | Publisher 字段 | 说明 |
| --- | --- | --- |
| `ApiKey.id` | `key_id` | Publisher key-balance 的 `{key_id}`，gateway usage API 中传 `apiKeyId` |
| `ApiKey.keyHash` | `key_hash` | Publisher Portal KeyMeta 和 revoked key 使用 |
| `ApiKey.tenantId` | `scope_attrs.tenant_id` | 真实账号 / workspace id，作为租户维度限流和策略作用域 |
| `ApiKey.userId` | `scope_attrs.user_id` | 创建人或操作者，仅用于审计 |
| `ApiKey.productId` | `scope_attrs.usr.product_id` | 产品维度策略 |
| `Product.slug` | `scope_attrs.usr.product_slug` | 产品 slug 维度策略 |

`key-balance` 请求体:

```json
{
  "has_balance": true,
  "revision": 1780000000000000
}
```

无额度时:

```json
{
  "has_balance": false,
  "reason": "balance_depleted",
  "revision": 1780000000000001
}
```

`reason` 映射:

| reason | 本地含义 |
| --- | --- |
| `balance_depleted` | 账号钱包余额小于等于 0 |
| `key_spend_limit_exhausted` | API Key 自身预算耗尽 |
| `workspace_budget_exhausted` | 预留给 workspace 预算，本地当前未启用 |

联动规则:

- gateway 调 `/usage/quote`、`/usage/authorize`、`/usage/deduct` 时应传 `apiKeyId`。billing 使用本地 API Key 记录解析用户、产品、预算；扣费完成、扣费失败或幂等重放后，都会异步刷新该 key 的 Publisher `key-balance`。
- billing 如果当前库中找不到 `apiKeyId`，usage 链路不会误删 Publisher key-balance。真正删除只由 API Key 删除、吊销事件触发。
- 账号充值、管理员调额、余额缓存更新、订阅激活等账号级变更，会刷新该账号本地可见的 active API Key。
- Publisher 调用失败会写入 `publisher_sync_jobs`，后台 worker 按幂等键自动重试；不会阻塞主业务链路。生产必须监控 `FAILED` 且 `attempts >= maxAttempts` 的任务。
- admin 后台提供 `Publisher 同步任务` 页面，可查询失败任务、手动重试、按 `all/api_keys/key_balances/ops` 全量重推当前状态。

## 8. Publisher Client 配置

| 环境变量 | 说明 |
| --- | --- |
| `PUBLISHER_BASE_URL` | Publisher 服务根地址。不配置时 Publisher 同步为 no-op |
| `PUBLISHER_ENABLED=false` | 显式关闭 Publisher 同步 |
| `PUBLISHER_TOKEN` | 默认 token |
| `PUBLISHER_PORTAL_TOKEN` | Portal namespace token |
| `PUBLISHER_BILLING_TOKEN` | Billing namespace token |
| `PUBLISHER_OPS_TOKEN` | Ops namespace token |
| `PUBLISHER_SRE_TOKEN` | SRE namespace token |
| `PUBLISHER_TIMEOUT_MS` | Publisher 请求超时，默认 5000ms |
| `PUBLISHER_*_SERVICE_NAME` | 覆盖 `X-Service-Name` |
| `PUBLISHER_SYNC_WORKER_ENABLED=false` | 关闭 Publisher outbox 重试 worker |
| `PUBLISHER_SYNC_WORKER_INTERVAL_MS` | outbox 扫描间隔，默认 15000ms |
| `PUBLISHER_SYNC_WORKER_BATCH_SIZE` | 单次扫描处理条数，默认 20 |

Client 行为:

- 所有写请求自动带 `Authorization: Bearer <token>`、`X-Service-Name`、`X-Request-ID`、`Idempotency-Key`。
- 幂等键基于 namespace、method、path、body 生成；重复事件不会重复生效。
- `revision` 使用单调递增的 Unix microseconds，满足 Publisher 对版本覆盖的要求。
- Publisher 只接受 `202 Accepted` 成功响应；非 202 或错误 envelope 会转为 `PublisherClientError`，同步入口会落库等待重试。
- 未配置 `PUBLISHER_BASE_URL` 或 token 时，Publisher 同步为 no-op，不产生 outbox 任务。
- Channel 上游 key 新增/更新时，admin 默认用 `KMS_HMAC_SECRET` 按 gateway local KMS 合约加密，直接存储并下发 `enc:local:<base64(nonce|ciphertext|tag)>`；未配置 `KMS_HMAC_SECRET` 时兼容回退到 `ENCRYPTION_KEY`。
- AWS KMS 模式存储并下发 `enc:<base64(CiphertextBlob)>`；Publisher 只透传 `enc:` 密文，gateway 按自身 KMS 配置解密。

## 9. Gateway 接入要求

- gateway 必须先完成 API Key 鉴权，解析出 `apiKeyId`。
- `apiKeyId` 必须使用 admin 创建 API Key 时的 `ApiKey.id`，不能使用明文 key 或 key hash。
- gateway 事件中的 `tenant_id` 必须是真实账号 / workspace id；不能继续用 userId 填充。
- gateway 不需要理解用户、产品、套餐或折扣；billing 会根据 `apiKeyId` 在本地解析这些计费上下文。
- `idempotencyKey` 必须与一次最终扣费绑定，推荐包含 gateway request id。
- 必须记录 billing 返回的 `quote.policy`，用于排查用户折扣、分群折扣、全局折扣命中情况。
- 不能因为 `amountCents` 为 `0` 就跳过扣费。billing 内部使用高精度 USD 字段，小额请求可能低于 1 美分。
- `deduct.success=false` 时，gateway 不得本地补扣；只能提示额度不足、重试相同幂等键，或进入人工对账队列。
