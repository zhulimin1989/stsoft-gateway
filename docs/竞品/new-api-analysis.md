# new-api 配额与余额管理完整实现分析

## 1. 数据模型

### 1.1 实体层级关系

系统中的核心实体层级如下（从高到低）：

```
User（用户）
  ├── quota: int         ← 用户钱包余额（quota 单位）
  ├── used_quota: int    ← 已用配额（审计用，不影响可用量）
  ├── group: varchar(64) ← 所属分组（影响 group_ratio 倍率）
  └── tokens[]           ← 持有的 API 令牌

Token（API 令牌）
  ├── remain_quota: int  ← 令牌级别剩余额度
  ├── unlimited_quota: bool
  ├── group: varchar(64) ← 覆盖用户分组（若非空）
  └── model_limits: text ← 允许使用的模型白名单

Channel（上游渠道）
  ├── used_quota: int64  ← 该渠道累计消耗（监控用）
  ├── group: varchar(64) ← 渠道所属分组（路由匹配键）
  └── balance: float64   ← 上游账户真实余额（美元，仅用于展示）

Ability（路由能力表）
  ├── group: varchar(64)  ← 联合主键
  ├── model: varchar(255) ← 联合主键
  └── channel_id: int     ← 联合主键

UserSubscription（订阅实例）
  ├── amount_total: int64 ← 套餐总额度（quota 单位）
  ├── amount_used: int64  ← 已消耗额度
  └── next_reset_time     ← 周期重置时间点

SubscriptionPreConsumeRecord（订阅预扣幂等记录）
  └── request_id: uniqueIndex ← 幂等键，防重扣
```

文件引用：
- `model/user.go:23-55`：User 结构体
- `model/token.go:14-32`：Token 结构体
- `model/channel.go:22-59`：Channel 结构体
- `model/subscription.go:144-180`：SubscriptionPlan；`234-256`：UserSubscription

### 1.2 余额字段的存储方式与精度

**余额单位（quota）**：内部使用一种名为 "quota" 的统一计量单位，不是真实货币。

换算关系（`common/constants.go:41`）：

```go
var QuotaPerUnit = 500 * 1000.0  // $0.002 / 1K tokens → $1 = 500,000 quota
```

- 1 美元 = 500,000 quota
- 1 人民币 ≈ 68,493 quota（1 USD = 7.3 CNY，`ratio_setting/model_ratio.go:14-16`）
- 1K tokens × modelRatio × groupRatio = 消耗的 quota 数量

**精度处理**：
- `User.quota` / `Token.remain_quota`：`int`（Go 原生 32-bit 有符号整数）
- `Channel.used_quota`：`int64`（bigint）
- `UserSubscription.amount_total/amount_used`：`int64`
- 计算时使用 `github.com/shopspring/decimal` 进行高精度 decimal 运算，最终 `Round(0).IntPart()` 取整存回 int（`service/text_quota.go:276-290`）

**关键问题**：`User.quota` 用 `int` 存储，GORM 映射为数据库的 `int`（32-bit），理论上存在溢出风险（约 21 亿 quota = 约 $4,294 上限）。

---

## 2. 配额分配与限制策略

### 2.1 Token 级别的配额维度

`model/token.go:14-32`，Token 支持以下维度：

| 字段 | 类型 | 说明 |
|------|------|------|
| `remain_quota` | int | 可用额度上限 |
| `unlimited_quota` | bool | 是否无限额度 |
| `expired_time` | int64 | 过期时间戳（-1 = 永不过期） |
| `model_limits_enabled` | bool | 是否启用模型白名单 |
| `model_limits` | text | 允许调用的模型列表（逗号分隔） |
| `allow_ips` | text | IP 白名单（换行分隔） |
| `group` | varchar(64) | 覆盖用户所属分组 |
| `cross_group_retry` | bool | auto 分组下是否允许跨分组重试 |

系统**没有** RPM / TPM 字段存在于 Token 上；速率限制通过 middleware 全局 Redis rate-limiter 实现，不是 token 级细粒度控制。

### 2.2 Group（分组）倍率

`setting/ratio_setting/group_ratio.go`：

- 每个分组有 `groupRatio`（默认 `default: 1, vip: 1, svip: 1`）
- 还有 `GroupGroupRatio`（User 所在分组 × 使用的渠道分组）的特殊倍率
- 这两个倍率共同决定最终计费系数

### 2.3 Token 创建时的额度分配

Token 创建时 `remain_quota` 直接由用户在创建时填写，系统**不从用户余额中预扣** Token 额度。Token 的 `remain_quota` 和 User 的 `quota` 是**两个独立的水位**，两者都要满足才能通过。

`model/token.go:209-219` 的 `ValidateUserToken` 校验：
1. Token 状态为 enabled
2. 未过期（`expired_time != -1 && expired_time < now`）
3. `unlimited_quota` 为 true 或 `remain_quota > 0`

### 2.4 Channel / 分组层面的配额

Channel 本身**没有** quota 限制字段，只有 `used_quota`（累计用量，监控用）。渠道层面的控制手段是：
- `status`（enabled/disabled/auto_disabled）
- `priority` + `weight`（影响路由选择）
- 通过 `Ability` 表控制某个 `group × model` 组合是否可用

---

## 3. 计费扣减核心逻辑

### 3.1 整体流程概述

```
[HTTP Request]
   ↓
middleware/auth.go: TokenAuth()          ← 验证 Token，写入 context
   ↓
middleware/distributor.go: Distribute()  ← 选择 Channel
   ↓
controller/relay.go: Relay()
   ├── relay/helper/price.go: ModelPriceHelper()    ← 计算预扣额度
   ├── service/billing.go: PreConsumeBilling()       ← 执行预扣
   ├── [relay 实际转发请求给上游]
   ├── service/text_quota.go: PostTextConsumeQuota() ← 后结算
   └── [失败时] BillingSession.Refund()              ← 退还预扣
```

### 3.2 预扣逻辑（Pre-Consume）

**入口**：`controller/relay.go:153-168`

```go
priceData, err := helper.ModelPriceHelper(c, relayInfo, tokens, meta)
// ...
if priceData.FreeModel {
    // 免费模型跳过预扣
} else {
    newAPIError = service.PreConsumeBilling(c, priceData.QuotaToPreConsume, relayInfo)
}
```

**预扣额度计算**（`relay/helper/price.go:67-163`）：

模式一：**ratio 模式**（非 UsePrice）
```
preConsumedTokens = max(estimatedPromptTokens, PreConsumedQuota=500) + maxTokens
preConsumedQuota = preConsumedTokens × modelRatio × groupRatio
```

模式二：**price 模式**（UsePrice，按次/按量）
```
preConsumedQuota = modelPrice × QuotaPerUnit × groupRatio
```

`QuotaPerUnit = 500,000`，`modelPrice` 是美元价格（如 gpt-4o 输入 $2.5/1M tokens → 2.5），故 1M tokens 费用 = 2.5 × 500,000 = 1,250,000 quota。

**信任额度旁路**（`service/billing_session.go:282-314`）：

若用户余额 > `trustQuota`（= 10 × QuotaPerUnit = 5,000,000）且 token 余额充足，则 `effectiveQuota = 0`，即**不实际预扣，直接信任**。这是防止高频小请求造成 DB 压力的优化。信任旁路**不适用于订阅计费**。

**预扣操作**（`service/billing_session.go:186-230`）：

1. 先预扣 Token 额度：`model.DecreaseTokenQuota()`
2. 再预扣资金来源（Wallet 或 Subscription）
3. 任一失败则回滚另一方

### 3.3 后结算逻辑（Post-Consume）

**入口**：`service/text_quota.go:322-479`，`PostTextConsumeQuota()`

**标准 text 配额计算**（`calculateTextQuotaSummary`，`159-309`）：

```
ratio = modelRatio × groupRatio

非 UsePrice 模式：
  promptQuota  = (baseTokens + cachedTokens×cacheRatio + imageTokens×imageRatio + cacheCreationTokens×cacheCreationRatio)
  completionQuota = completionTokens × completionRatio
  quota = (promptQuota + completionQuota) × ratio + toolCallSurcharge + audioInputQuota

UsePrice 模式：
  quota = modelPrice × QuotaPerUnit × groupRatio + toolCallSurcharge
```

所有中间运算使用 `shopspring/decimal`，最终 `Round(0).IntPart()` 转 int。

**结算（SettleBilling）**（`service/billing.go:34-78`）：

```
delta = actualQuota - preConsumedQuota
若 delta > 0：补扣 delta
若 delta < 0：退还 |delta|
若 delta == 0：无操作
```

最后通过 `BillingSession.Settle(actualQuota)` 原子处理资金来源和 Token 额度：先调整资金来源（`fundingSettled=true`），再调整 Token 额度。若资金已提交但 Token 调整失败，只记日志、不尝试退款（防止双重退款）。

### 3.4 流式响应的计费

**关键机制**：通过强制 `stream_options: {"include_usage": true}` 使上游在流结束时返回用量信息。`constant.ForceStreamOption = true`（`common/init.go:139`）。

流式响应计费在收到 `[DONE]` 或流结束后，从返回的 usage 字段中读取 `prompt_tokens` 和 `completion_tokens`，然后执行 `PostTextConsumeQuota()`，与非流式完全相同。

若上游不支持 `stream_options`，则在流结束时 `totalTokens == 0`，系统：
1. 计算 quota = 0（不扣费）
2. 将预扣额度全部退还
3. 在 log 中记录 "可能是上游超时" 的备注

### 3.5 多模态和特殊计费

#### 缓存命中（Prompt Cache）

`service/text_quota.go:234-257`：

- 未命中 cache：按 `modelRatio` 计费
- 命中 cache read（`CachedTokens`）：按 `cacheRatio × modelRatio × groupRatio`，对于大多数模型 `cacheRatio = 0.1`（10% 价格）
- 新建 cache（`CachedCreationTokens`）：按 `cacheCreationRatio × modelRatio × groupRatio`，Claude 5分钟 cache = 1.25x，1小时 cache = 2x

#### Function Calling / Tool Use

没有单独的 tool call token 倍率，但有工具**调用次数费**（surcharge）：
- `web_search_preview`：按调用次数 × 单次价格（`operation_setting.GetToolPriceForModel`）
- `file_search`：按调用次数 × 单次价格
- `gpt-image-1` 内联图片生成：按质量和尺寸定价

#### 图片输入

`imageTokens` 按 `imageRatio × modelRatio × groupRatio` 计费，从 `promptTokens` 的基础部分中扣除。

#### 音频输入/输出

独立的 `audioRatio` / `audioCompletionRatio` 计费（`service/quota.go:52-88`）。

### 3.6 分级表达式计费（Tiered Expr）

这是一个高级功能，允许为模型配置任意 CEL-like 表达式：

`pkg/billingexpr/expr.md`（设计文档）定义了变量体系：
- `p`：prompt tokens（自动排除单独计价的子类别）
- `c`：completion tokens
- `len`：总输入上下文长度（用于阶梯判断）
- `cr/cc/cc1h/img/ai/ao`：各子类别

示例表达式：
```
len <= 200000
  ? tier("standard", p * 3 + c * 15 + cr * 0.3 + cc * 3.75)
  : tier("long_context", p * 6 + c * 22.5 + cr * 0.6 + cc * 7.5)
```

表达式系数是**真实的 $/1M tokens 价格**（不是 quota 单位），系统在结算时自动乘以 `QuotaPerUnit` 和 `groupRatio`。

---

## 4. 并发安全

### 4.1 DB 层并发控制

**用户余额的并发写**：

`model/user.go:910-933`，`DecreaseUserQuota`：

```go
DB.Model(&User{}).Where("id = ?", id).
    Update("quota", gorm.Expr("quota - ?", quota))
```

使用 MySQL/PostgreSQL 的**原子 UPDATE 语句**（`quota = quota - N`），不是先读后写，不需要显式行锁。这是正确的高并发写法。

**订阅预扣的并发控制**：

`model/subscription.go:970-1071`，`PreConsumeUserSubscription()`：

```go
tx.Set("gorm:query_option", "FOR UPDATE").
    Where("user_id = ? AND status = ? AND end_time > ?", userId, "active", now).
    Find(&subs)
```

使用 `SELECT ... FOR UPDATE` 行锁，在事务内锁定订阅记录，确保并发请求不会超扣。同时有 `SubscriptionPreConsumeRecord` 表以 `request_id` 为 unique key 实现幂等（`910-920`）。

**兑换码的并发控制**：

`model/redemption.go:129-150`，`Redeem()` 函数同样使用 `FOR UPDATE` 行锁在事务内完成兑换码状态变更和余额增加，防止同一兑换码被两个请求同时兑换。

### 4.2 Redis 缓存层

Redis 中存储两类配额数据：

**用户余额**（`model/user_cache.go`）：
- 存储在 Redis Hash `user:{id}` 中，`Quota` 字段
- `cacheIncrUserQuota` / `cacheDecrUserQuota`：使用 `HINCRBY`（原子操作）
- 读路径：先读 Redis，miss 则读 DB 并异步回填

**Token 余额**（`model/token_cache.go`）：
- 存储在 Redis Hash `token:{HMAC(key)}` 中，`RemainQuota` 字段
- `cacheIncrTokenQuota` / `cacheDecrTokenQuota`：使用 `HINCRBY`
- Key 用 HMAC 混淆，防止明文 API Key 暴露在 Redis 中

### 4.3 批量写入（Batch Update）

`model/utils.go:14-98`：

- `BatchUpdateEnabled` 开关（`BATCH_UPDATE_ENABLED` 环境变量，默认 false）
- 开启后，`DecreaseUserQuota`、`UpdateUserUsedQuotaAndRequestCount`、`UpdateChannelUsedQuota` 等不立即写 DB，而是 `addNewRecord()` 写入内存 map
- `InitBatchUpdater()` 启动后台 goroutine，每 `BatchUpdateInterval`（默认 5 秒）一次批量 flush

**注意**：批量写入时，Redis 的 HINCRBY 仍然**立即执行**，只有 DB 写被延迟。这意味着 Redis 是 source of truth，DB 存在 5 秒以内的滞后。

### 4.4 双写一致性分析

当前架构是 **Redis-first 写 + 异步 DB 回填**：

1. 扣减时：同时写 Redis（`HINCRBY`）+ 写 DB（或进 batch queue）
2. 读取时：优先读 Redis，miss 才读 DB

**潜在风险**：若 Redis 节点崩溃，内存中的 batch queue 数据丢失，会导致 Redis 余额与 DB 不一致（Redis 显示已扣减，DB 未更新）。重启后 Redis 会从 DB 读到更大的余额，造成多消费的错觉。

---

## 5. 超额行为

### 5.1 拒绝机制

**用户余额不足**（`service/billing_session.go:350-376`）：

```go
if userQuota <= 0 {
    return nil, types.NewErrorWithStatusCode(
        fmt.Errorf("用户额度不足"),
        types.ErrorCodeInsufficientUserQuota,
        http.StatusForbidden,
        ...)
}
if userQuota - preConsumedQuota < 0 {
    return nil, types.NewErrorWithStatusCode(
        fmt.Errorf("预扣费额度失败，用户剩余额度 %s，需要 %s"),
        types.ErrorCodeInsufficientUserQuota,
        http.StatusForbidden,
        ...)
}
```

系统**不允许欠款**，余额不足时直接返回 HTTP 403 Forbidden。

**Token 余额耗尽**（`model/token.go:209-219`）：

在 `ValidateUserToken()` 阶段，若 `!token.UnlimitedQuota && token.RemainQuota <= 0`，返回 `ErrTokenInvalid`，HTTP 401 Unauthorized，并将 Token 状态更新为 `exhausted`。

**HTTP 响应格式**：

```json
{
  "error": {
    "message": "用户额度不足，请联系管理员...",
    "type": "insufficient_user_quota",
    "code": "insufficient_user_quota"
  }
}
```

---

## 6. 充值 / 补额 / 兑换

### 6.1 管理员手工充值

管理员通过 API 直接调用 `IncreaseUserQuota()`（`model/user.go:885-908`），写 `quota + N`。

### 6.2 兑换码（Redemption Code）

`model/redemption.go:115-160`，`Redeem()` 函数：

1. 事务内 `SELECT ... FOR UPDATE` 锁定兑换码行
2. 校验状态（enabled）和过期时间
3. 原子更新用户 quota：`quota + redemption.Quota`
4. 标记兑换码为 used

兑换码支持：`Quota`（额度）、`Count`（可兑换次数，目前代码中未在数据库字段体现）、`ExpiredTime`（过期时间）。

### 6.3 支付集成（TopUp）

`model/topup.go`，支持的支付渠道：
- **Stripe**：Webhook 回调 `Recharge()` 函数（`107-158`），事务内 `FOR UPDATE` 锁定订单 + `quota += money × QuotaPerUnit`
- **EPay（彩虹易支付）**：同样模式，支持支付宝/微信
- **Creem**：SaaS 支付

所有支付均通过事务 + 行锁 `FOR UPDATE` 保证幂等性。

### 6.4 订阅套餐（Subscription）

`model/subscription.go`，这是一个完整的订阅系统：

**SubscriptionPlan**（套餐模板）：
- `total_amount`：套餐总 quota 额度（0 = 无限）
- `duration_unit/value`：有效期（year/month/day/hour/custom）
- `quota_reset_period`：周期重置（daily/weekly/monthly/custom/never）
- `upgrade_group`：购买后升级到指定分组
- `stripe_price_id / creem_product_id`：对应支付网关的 price ID

**UserSubscription**（用户订阅实例）：
- `amount_total`：从 plan 快照的总额度
- `amount_used`：已消耗额度
- `next_reset_time`：下次重置时间
- `status`：active / expired / cancelled

**周期重置**：`ResetDueSubscriptions()` 被定时任务调用，到期时将 `amount_used` 重置为 0。

**计费优先级**：`service/billing_session.go:400-434`，支持 4 种偏好：
- `subscription_first`（默认）：有有效订阅则用订阅，否则用钱包
- `wallet_first`：钱包余额用完再用订阅
- `subscription_only` / `wallet_only`：强制单一方式

---

## 7. 审计 / 日志 / 对账

### 7.1 消费日志（Log 表）

`model/log.go:18-40`，每次请求记录一条 Log：

| 字段 | 说明 |
|------|------|
| `user_id` | 用户 ID |
| `created_at` | 时间戳（bigint） |
| `type` | 1=充值, 2=消费, 3=管理操作, 4=系统, 5=错误, 6=退款 |
| `quota` | 本次消耗的 quota 值 |
| `prompt_tokens` | 输入 token 数 |
| `completion_tokens` | 输出 token 数 |
| `model_name` | 模型名 |
| `channel_id` | 使用的渠道 ID |
| `token_id / token_name` | 使用的令牌 |
| `use_time` | 请求耗时（秒） |
| `is_stream` | 是否流式 |
| `group` | 使用的分组 |
| `request_id` | 请求唯一 ID（varchar(64)，支持幂等查询） |
| `other` | JSON blob，包含 admin_info（IP、节点）、倍率信息等 |

日志支持**读写分离**：`LOG_DB` 可配置为独立数据库（`LOG_SQL_DSN` 环境变量），避免日志写入压力影响主库。

### 7.2 用量统计报表

`model/log.go:435-488`，`SumUsedQuota()` 支持按时间范围、模型名、用户名、令牌名、渠道、分组等多维度聚合：
- 总消耗 quota
- RPM（最近 60 秒请求数）
- TPM（最近 60 秒 tokens 数）

### 7.3 数据导出（QuotaData）

`common/constants.go:47`，`DataExportEnabled` 开关，启用后每次消费还会写入 `QuotaData` 表（`model/log.go:248-252`，`LogQuotaData()`），用于独立的用量趋势分析。

### 7.4 对账可追溯性

- 每条充值有 `trade_no`（unique index）
- 每条订阅预扣有 `request_id`（unique index）
- TopUp 和 SubscriptionOrder 都有 `status` 字段（pending → success/expired）
- 管理员操作通过 `RecordLogWithAdminInfo()` 将 IP、节点名、版本等写入 `other.admin_info`

---

## 8. 设计评价

### 8.1 三个精彩之处

**1. BillingSession + FundingSource 分层抽象**

`service/billing_session.go` + `service/funding_source.go` 这对设计非常精巧：将"钱从哪来"（FundingSource：Wallet or Subscription）与"计费生命周期"（BillingSession：preConsume → Settle/Refund）分离。同一套计费 session 代码支持两种资金来源，且通过接口隔离不产生耦合。订阅计费还加了 `SubscriptionPreConsumeRecord` 幂等表，防止网络重试导致双扣。这个架构对扩展新的计费来源（如积分、代金券）非常友好。

**2. 信任额度旁路（Trust Quota Bypass）**

`service/billing_session.go:282-314`，对余额充足（> 10 USD 等价额度）的用户，预扣阶段 `effectiveQuota = 0`，跳过 DB 写操作，仅在后结算时一次性扣减。这显著降低了高频请求对数据库的写压力，同时因为后结算一定会执行，不存在欠款风险（最多允许一次请求的额度）。

**3. Tiered Expression Billing 系统**

`pkg/billingexpr/` 包实现了完整的表达式计费引擎。Admin 可以为任意模型配置 CEL-like 表达式（如"输入 token 数 ≤ 200K 时用 A 价，超过用 B 价"），支持缓存/图片/音频子类别的精确定价、时间维度折扣、请求头参数条件等。表达式在保存时编译验证，在运行时从 BillingSnapshot（请求开始时冻结的快照）中读取，避免"结算时价格规则已变更"的问题。这一设计让系统可以准确对标各家提供商的实际价格结构，而不需要硬编码。

### 8.2 三个主要坑或局限

**1. `User.quota` 使用 `int` 类型存在溢出风险**

`model/user.go:39`：`Quota int`，GORM 映射到数据库 `type:int`（MySQL/PostgreSQL 的 32-bit integer，最大约 21.4 亿）。而 `QuotaPerUnit = 500,000`，意味着用户余额上限约为 $4,294。对于企业大客户或高充值金额场景，这是一个实际的上限。`Channel.used_quota` 已经用了 `int64`，但 `User.quota` 和 `Token.remain_quota` 都没有。

**2. Redis 与 DB 双写一致性依赖批量刷新时序**

`model/utils.go:42-50`，`addNewRecord()` 在内存 map 中聚合增量，每 5 秒批量写 DB。若进程在批量写之前崩溃，Redis 中已扣减的额度不会同步到 DB，重启后 DB 余额高于真实余额，用户可以多消费。虽然有 Redis 作为主要防线，但 Redis 也可能因持久化策略（AOF/RDB 间隔）丢失最近几秒的增量。此处缺乏明确的崩溃恢复机制。

**3. 订阅预扣使用 SELECT FOR UPDATE 全表扫描风险**

`model/subscription.go:1007-1015`，`PreConsumeUserSubscription()` 对 `user_subscriptions` 表执行 `FOR UPDATE`，条件是 `user_id = ? AND status = ? AND end_time > ?`。当用户同时发起大量并发请求时，所有请求都会串行等待同一用户的行锁，形成队列。对于高并发用户，这会造成明显的 P99 延迟上升。相比之下，钱包计费使用原子 `UPDATE quota = quota - N`，没有锁等待问题。

### 8.3 新项目必须改进的地方

1. **quota 字段改用 `int64` / `bigint`**：`User.quota`、`Token.remain_quota` 全部升级，避免 32-bit 溢出。在新项目中从一开始就用 int64，不然后续迁移有数据库 schema 变更代价。

2. **精确的 Redis-DB 一致性保障**：批量写模式虽然高效，但缺乏 WAL（Write-Ahead Log）保护。改进方案：Redis 使用 AOF `always` 持久化（写每条命令都 fsync），或改用 "DB 事务先写，Redis 后更新" 模式（DB 是 source of truth，Redis 是读缓存，用 Lua 脚本实现原子性）。

3. **订阅计费高并发优化**：用 Redis atomic `DECRBY` + Lua 脚本实现订阅额度的并发扣减，DB 行只做最终一致性同步，消除行锁瓶颈。参考钱包的原子 UPDATE 模式，订阅同样应该避免 `SELECT FOR UPDATE`。

4. **Token 级别的 RPM/TPM 限制**：当前 Rate Limit 仅是全局的，没有 Token 级别的细粒度速率控制。新项目应在 Token 上添加 `rpm_limit` / `tpm_limit` 字段，配合 Redis 的 sliding window counter 实现。

---

## 核心文件索引

| 文件 | 关键内容 |
|------|---------|
| `model/user.go` | User 结构体、quota CRUD、IncreaseUserQuota、DecreaseUserQuota |
| `model/token.go` | Token 结构体、ValidateUserToken、quota CRUD |
| `model/utils.go` | BatchUpdate 机制（addNewRecord、batchUpdate） |
| `model/user_cache.go` | Redis 用户缓存、HINCRBY 原子操作 |
| `model/token_cache.go` | Redis Token 缓存 |
| `model/subscription.go` | 订阅系统全部逻辑（PreConsumeUserSubscription、周期重置等） |
| `model/redemption.go` | 兑换码逻辑（FOR UPDATE 事务） |
| `model/topup.go` | 充值逻辑（Stripe/EPay） |
| `model/log.go` | Log 结构体、RecordConsumeLog、SumUsedQuota |
| `controller/relay.go` | 请求主流程（预扣→转发→后结算→失败退款） |
| `middleware/auth.go` | TokenAuth 中间件（token 校验、写入 context） |
| `relay/helper/price.go` | ModelPriceHelper（预扣额度计算） |
| `service/billing.go` | PreConsumeBilling、SettleBilling 入口 |
| `service/billing_session.go` | BillingSession（preConsume/Settle/Refund/Reserve/信任旁路） |
| `service/funding_source.go` | WalletFunding、SubscriptionFunding 实现 |
| `service/quota.go` | PreConsumeTokenQuota、PostConsumeQuota（旧路径兼容） |
| `service/text_quota.go` | PostTextConsumeQuota、calculateTextQuotaSummary（核心计费公式） |
| `service/tiered_settle.go` | TryTieredSettle（表达式计费结算） |
| `pkg/billingexpr/expr.md` | Tiered Expression Billing 完整设计文档 |
| `setting/ratio_setting/model_ratio.go` | 模型倍率表、GetModelRatio、GetCompletionRatio |
| `setting/ratio_setting/group_ratio.go` | 分组倍率、GroupGroupRatio |
| `common/constants.go` | QuotaPerUnit、PreConsumedQuota、BatchUpdateEnabled 等全局常量 |
| `relay/common/relay_info.go` | RelayInfo 结构体（承载整个请求生命周期的计费状态） |
| `relay/common/billing.go` | BillingSettler 接口定义 |
