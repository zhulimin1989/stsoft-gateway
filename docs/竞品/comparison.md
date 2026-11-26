# LiteLLM vs new-api 配额余额管理对比 + tokenrouter 设计建议

> 两份独立分析报告：
> - `litellm-quota-analysis.md`
> - `new-api-quota-analysis.md`
>
> 本文是横向对比 + 给 tokenrouter 的取舍建议。

---

## TL;DR（一句话定位）

| 项目 | 定位 | 目标场景 |
|------|------|---------|
| **LiteLLM Proxy** | 企业级自托管 LLM 网关 | 内部多团队、多部门、多项目共用 LLM 预算的成本控制平台 |
| **new-api** | 面向 C 端的 LLM 转售/分发平台 | 给个人/小团队开 token 卖额度，带充值/订阅/兑换码 |

**核心差异**：LiteLLM 是"**预算控制**"，new-api 是"**钱包计费**"。前者管"花了多少不能超"，后者管"用户钱够不够、怎么充进来"。

---

## 1. 数据模型对比

| 维度 | LiteLLM | new-api |
|------|---------|---------|
| 实体层级 | Org → Team → User/Key → EndUser，加 Tag/Project 横切 | User → Token（两层，扁平） |
| 余额单位 | 美元 Float（直接金额） | quota（虚拟单位，1 USD = 500,000 quota） |
| 精度 | Float（PostgreSQL float8）| int / int64 + decimal 中间运算 |
| 共享预算策略 | `BudgetTable` 独立实体，多实体引用 | 无，每个 Token/User 独立字段 |
| 限速维度 | TPM/RPM 内嵌在每个层级（key/team/user/end_user/model） | 仅全局 rate-limiter，无 per-token RPM/TPM |
| 订阅 | 无 | 有完整订阅系统（SubscriptionPlan + UserSubscription） |

**关键观察**：
- LiteLLM 的多层 + Tag + 共享 Budget 是为企业多租户设计的，复杂度高
- new-api 的"User + Token 两层 + quota 虚拟单位"是为给散户卖 token 设计的，更简单直接
- new-api 用 int 存 quota 有 32-bit 溢出风险（约 $4,294 上限），是设计缺陷
- LiteLLM 用 Float 存美元，对极小金额（GPT-4 输入 token 单价 $2.5/1M）累加有微小精度漂移

---

## 2. 预扣机制对比（核心差异点）

| 维度 | LiteLLM Budget Reservation | new-api 预扣 + 信任旁路 |
|------|---------------------------|----------------------|
| 触发时机 | auth 阶段（pre-call） | controller/relay 主流程，auth 之后 |
| 预扣金额估算 | `estimate_request_max_cost()` 基于 model pricing；fallback 取最小剩余预算 | `(estimatedPromptTokens + maxTokens) × ratio` 或 `modelPrice × QuotaPerUnit × groupRatio` |
| 存储位置 | Redis counter（`async_increment_cache`） | DB（原子 UPDATE）+ Redis（HINCRBY） |
| 信任旁路 | 无 | 余额 > $10 等价时 `effectiveQuota=0`，跳过预扣，仅后结算 |
| 防超额方式 | Redis 原子 INCREMENT 自然防并发 | Redis HINCRBY + DB 原子 UPDATE |
| 失败处理 | `BudgetExceededError` → HTTP 429 | `ErrorCodeInsufficientUserQuota` → HTTP 403 |

**LiteLLM 的精彩处**：
- 预扣完全在 Redis 上，不写 DB，预扣对 DB 零压力
- `INCREMENT`（不是 SET）防止双 pod 冷启动时的 race condition：宁可 over-count（保守阻断）也不漏放
- 请求结束后 `reconcile_budget_reservation()` 把预扣调整为实际值

**new-api 的精彩处**：
- 信任旁路是非常实用的优化：高频小请求场景下（如 chat 应用每秒多次），对充值充足的用户跳过预扣写操作，大幅降 DB 压力。代价仅是"最多多扣一次请求的额度"——这个风险用户能接受
- 但前提是后结算一定会执行，否则会变成欠款。在崩溃场景下确实有这个风险

**取舍点**：
- LiteLLM 方式：DB 压力小，但完全依赖 Redis（Redis 挂了就裸奔）
- new-api 方式：DB 仍承担预扣压力，但 Redis 挂了还能 fallback 到 DB 原子 UPDATE

---

## 3. 后结算与并发安全对比

| 维度 | LiteLLM | new-api |
|------|---------|---------|
| Hot path 写 DB | 异步 enqueue 内存队列 | 同步原子 UPDATE（除非开 batch_update） |
| 批量刷盘 | APScheduler 每 ~10s flush | Goroutine 每 5s flush（仅 batch_update 模式下） |
| Redis 角色 | 实时 budget enforcement 的 source of truth，DB 是定期快照 | DB 是 source of truth，Redis 是读缓存 |
| 行锁 | 依赖 PostgreSQL 行锁（`UPDATE ... INCREMENT`） | 钱包：原子 UPDATE 无锁；订阅：`SELECT FOR UPDATE` 行锁 |
| 跨 pod 一致性 | Redis counter + 可选 Redis Buffer 模式（用 PodLockManager 选 leader） | 各 pod 独立写 Redis HINCRBY + DB |
| 崩溃数据丢失 | Redis Buffer 模式下：LPOP 后 commit 前崩溃→丢数据 | batch_update 模式下：内存 map 在 flush 前崩溃→丢数据 |

**两者都用了"内存聚合 + 定期 flush"模式**，差别在 LiteLLM 把 Redis 用得更激进（实时计数权威），new-api 把 DB 用得更激进（实时事务权威）。

**两者都没有 WAL，崩溃就丢数据**。这是性能 vs 可靠性的取舍。

**两者都有的坑**：SpendLog/消费日志写入 ≠ 余额扣减（不是同一事务），存在不一致可能。

---

## 4. 流式响应处理对比

| 维度 | LiteLLM | new-api |
|------|---------|---------|
| Token 数获取 | 收集所有 chunks 后 SDK 自己计算/读 usage | 强制注入 `stream_options: {"include_usage": true}`，从上游返回的 usage 读 |
| 计费时机 | stream 结束后 `async_log_success_event` | stream 结束后 `PostTextConsumeQuota` |
| 上游不返 usage 的兜底 | SDK 内部 token counter 估算 | quota=0 不计费，全额退还预扣，记 log 备注 |

**new-api 的做法更准但更脆弱**：依赖上游 API 必须支持 `stream_options.include_usage`，部分上游/老版本不支持时直接放弃计费。

**LiteLLM 更稳健但可能不准**：自己估算 token 数，不会让请求免费，但精度依赖 tokenizer 本地实现。

---

## 5. 多模态计费对比

| 计费类型 | LiteLLM | new-api |
|---------|---------|---------|
| Prompt cache | Anthropic `cache_read_input_tokens` + `cache_creation_input_tokens` 单独定价 | `cacheRatio` (默认 0.1) + `cacheCreationRatio` (1.25/2x) |
| Function/Tool | 按 token 计入 prompt/completion | 工具调用次数费（surcharge）：web_search、file_search 等 |
| Image input | `image_cost` 字段 | `imageRatio × modelRatio × groupRatio` |
| Audio | TranscriptionUsageObjectTransformation 按秒 | 独立 audioRatio / audioCompletionRatio |
| 表达式计费 | 无（model_max_budget Json 仅简单分模型上限） | **`pkg/billingexpr` CEL-like 表达式引擎**，支持阶梯/条件计费 |
| 价格表存储 | `model_prices_and_context_window.json`（代码内置） | DB 配置 + UI 可改，admin 可写表达式 |

**new-api 表达式计费是亮点**：可以精确对标各家提供商的复杂定价（如 Claude 长 context 阶梯价、缓存分时定价），且 BillingSnapshot 在请求开始时冻结快照，避免结算时价格变更导致的不一致。这是 LiteLLM 没有的能力。

---

## 6. 充值/补额能力对比

| 能力 | LiteLLM | new-api |
|------|---------|---------|
| 管理员手工调整 | `PUT /key/update`, `/team/update` | `IncreaseUserQuota()` API |
| 周期性预算重置 | `ResetBudgetJob` + `budget_duration` + `budget_reset_at` 字段 | 订阅有，钱包没有 |
| 兑换码 | 无 | 有，FOR UPDATE 事务防双兑 |
| 第三方支付 | 无 | Stripe / EPay（彩虹易支付）/ Creem |
| 订阅套餐 | 无 | 完整订阅系统 + 周期重置 + 升级分组 |
| 计费来源切换 | 无 | 4 种偏好：subscription_first / wallet_first / 单一限定 |

**这是定位差异最大的地方**。LiteLLM 把"充值"假设是外部账务系统的事（自托管网关）；new-api 把支付/订阅/兑换码做进来了，本身就是个 SaaS 业务系统。

---

## 7. 审计日志对比

| 维度 | LiteLLM | new-api |
|------|---------|---------|
| 每请求日志 | `LiteLLM_SpendLogs`（可禁用） | `Log` 表（type=2 消费） |
| 聚合视图 | `LiteLLM_DailyXxxSpend` 6 张表（按 entity/date/api_key/model/provider） | `SumUsedQuota` 实时聚合查询 |
| 读写分离 | 无显式支持 | 支持 `LOG_DB` / `LOG_SQL_DSN` 独立日志库 |
| 幂等键 | request_id 支持 | request_id（unique index）+ 订阅预扣记录表 |
| 与 spend 字段一致性 | 不保证（非事务） | 不保证（非事务） |

**LiteLLM 的 6 张 Daily 聚合表**适合做 dashboard，性能好，但写入开销大。new-api 用实时 SUM 查询，简单但 dashboard 慢。

---

## 8. 给 tokenrouter 的设计建议

> ⚠️ 以下建议假设 tokenrouter 是"**面向开发者/团队的 LLM 网关，提供 API key + 余额 + 用量**"。如果你的定位不一样请告诉我，建议会变。

### 8.1 必须借鉴的（两边共识 + 我认为是正确的设计）

✅ **预扣 + 后结算的两阶段计费**
- 防止"请求中途余额耗尽但请求已经发出去"的局面
- 预扣按估算最大值（保守），结算按实际值，差额补/退
- 两边都这么做，已经是行业标准

✅ **异步批量写 DB**
- Hot path 上每个请求 1 次 DB INSERT/UPDATE 的方案在中等并发下就会爆
- 用内存队列 + 定时刷盘，至少减少一个量级的 DB 压力

✅ **请求级幂等键（request_id unique index）**
- 网络重试、客户端重发不会双扣
- 这个设计成本极低，收益巨大

✅ **多模态/缓存的细分计费**
- 不要简单"prompt + completion"，否则 Anthropic prompt cache 用户会觉得你乱扣（实际只该按 10% 价计）
- 至少要支持 cache_read / cache_creation / image / audio 的独立倍率

### 8.2 推荐采用的（基于 tokenrouter 的预期定位）

🎯 **用美元（USD）/ Decimal 存余额，不用虚拟 quota 单位**
- new-api 的 quota 单位让用户糊涂："1 quota 是多少钱？"
- 直接用 `Decimal(12, 8)` 存美元（精确到亿分之一美元，足够 LLM 计费精度），UI 也直接展示
- LiteLLM 用 Float 是历史包袱，新项目用 PostgreSQL `numeric` / Go `decimal.Decimal` 直接到位

🎯 **数据模型先做"3 层"够用：User → Project/Team → Key**
- 不要一开始就 LiteLLM 的 5+ 层（Org/Team/User/Key/EndUser/Tag），太重
- 也不要 new-api 的 2 层，扩展性差
- 3 层覆盖 95% 场景：个人用户单 key、团队多 key、企业多团队多 key
- 每层都有自己的 budget 字段（`max_budget`, `spend`, `budget_duration`），独立 enforce

🎯 **借鉴 LiteLLM 的 BudgetTable 共享预算思想**
- 但**不要一开始就实现**，而是设计上预留：把 `budget_id` 字段加到 Key 表，但短期内每个 key 独立 budget，未来可以引用同一个 BudgetTable 实现"共享池"
- 设计预留 vs 实现复杂功能是两回事

🎯 **采用 new-api 的"信任额度旁路"思想**
- 余额充足的用户预扣阶段跳过 DB 写
- 阈值设个保守值（比如 $5 或 100 倍单次平均请求 cost）
- 在低端付费用户场景效果显著

🎯 **流式响应：双策略**
- 优先注入 `stream_options.include_usage`（new-api 方式，准）
- 上游不支持时用本地 tokenizer 估算（LiteLLM 方式，稳）
- 不要像 new-api 那样直接放弃计费，那是漏洞

🎯 **强制 Token 级 RPM/TPM**
- new-api 没有，是设计缺陷（用户开个 token 给野生 client 用，瞬间打爆你的上游）
- LiteLLM 实现得很好（Redis sliding window，独立于 budget 系统）
- 这个必须有

### 8.3 建议跳过的（两边都做了但对你不必要）

⏸️ **LiteLLM 的 Redis Buffer 双写模式**
- 太复杂，崩溃数据丢失风险大，调试痛苦
- tokenrouter 早期单进程或几个 pod，简单的"内存队列 + 定时 flush + DB 行级原子 UPDATE"够用
- 等 QPS 到 1K+ 再考虑 Redis Buffer

⏸️ **LiteLLM 的 6 张 DailySpend 聚合表**
- 写入开销巨大（每个请求要 upsert 多张表）
- 早期用 SpendLogs 实时聚合 + 物化视图（PostgreSQL 支持）就够了
- 后期真有性能问题再引入

⏸️ **new-api 的兑换码 / 订阅系统 / 第三方支付**
- 这是 to C SaaS 的功能，tokenrouter 如果 target 是开发者/企业，应该走 Stripe Subscriptions 标准流程，不要自己造轮子
- 直接接 Stripe Checkout + Webhook，让 Stripe 管订阅状态

⏸️ **new-api 的表达式计费引擎**
- 这是亮点但也是过度工程
- 99% 模型可以用"prompt_ratio + completion_ratio + cache_ratio + cache_creation_ratio + image_ratio + audio_ratio"覆盖
- 真要做阶梯定价的时候，用代码硬编码 if/else 比 CEL 表达式更可维护

### 8.4 必须避免的坑（两边踩过的）

❌ **不要用 32-bit int 存余额** — new-api 的 `User.quota int` 上限 $4,294
- 用 `Decimal` 或 `int64`（如果用整数最小单位）

❌ **不要让 SpendLog 和 spend 字段处于不同事务** — 两个项目都有这个问题，导致对账永远对不上
- tokenrouter 应该：spend 字段累加 + SpendLog INSERT 放在同一个 DB 事务里，哪怕牺牲一点 hot path 性能也值
- 或者：放弃 spend 字段做"总计"角色，每次查询 SpendLogs 实时聚合（小流量项目可行）

❌ **不要 SELECT FOR UPDATE 扣余额** — new-api 订阅扣减的方式
- 用原子 UPDATE：`UPDATE balances SET spend = spend + ? WHERE user_id = ? AND spend + ? <= max_budget`（条件原子）
- 受影响行数 0 时表示超限，应用层 reject

❌ **不要假设 Redis 永远在** — 两个项目都把 Redis 当作热路径核心
- 必须有"Redis 挂了 fallback 到 DB"的明确路径
- 哪怕 fallback 模式下性能下降 10x，也不能直接 503

### 8.5 tokenrouter 推荐的最简方案（MVP）

```
数据模型（3 层）：
  User { id, email, max_budget, spend, budget_duration, budget_reset_at }
  Project { id, user_id, name, max_budget, spend, budget_duration, budget_reset_at }
  Key { id, project_id, hashed_key, max_budget, spend, rpm_limit, tpm_limit, model_whitelist }

每次请求：
  1. Auth: 校验 key、读 key/project/user 缓存（Redis with DB fallback）
  2. Pre-check: 检查 3 层 budget（Redis 实时 spend），任一超限 reject 429
  3. RPM/TPM check: Redis sliding window
  4. 预扣（信任旁路）:
     - 若 user.balance > $5：跳过预扣写
     - 否则原子 UPDATE 3 层 spend
  5. 转发到上游
  6. 结算:
     - 计算实际 cost（含 cache/image/audio 细分倍率）
     - 同事务内：写 SpendLog + UPDATE 3 层 spend（补差或退还）
     - Redis 同步 INCRBY

崩溃恢复：
  - 启动时跑一次 reconciliation：sum(SpendLogs) vs spend 字段，差异告警

后台任务：
  - 每分钟一次 budget_reset_at 检查（重置周期预算）
  - 每天一次对账（SpendLogs 求和 vs spend 字段）
```

**这个方案：**
- 比 new-api 简单（去掉了订阅/兑换码/虚拟单位/批量写）
- 比 LiteLLM 简单（去掉了 Tag/Org/EndUser/DailySpend/Redis Buffer）
- 但保留了所有正确的核心：3 层预算、预扣后结算、信任旁路、原子 UPDATE 防超额、SpendLog 事务一致、Redis 缓存可降级、Token 级 RPM/TPM

---

## 9. 你需要决策的几个问题

我只能根据通用网关定位推荐。以下问题需要你拍板，会影响设计方向：

1. **target 用户**：开发者/团队/企业（→ 借鉴 LiteLLM 多层级）vs 散户/小用户（→ 借鉴 new-api 钱包+订阅）
2. **付费方式**：Stripe Subscriptions（推荐，简单）vs 自建充值系统（new-api 那套）vs 都不要（自托管，外部对接计费）
3. **多租户深度**：要 Org 层吗？大客户买你产品后想给自己内部分多个团队/项目用，需要这层；个人开发者用不上
4. **是否要 EndUser 层**：你的 API 用户是不是要给他们的终端用户做计费分析（比如某个 chat app 想看每个用户花多少）。LiteLLM 有，new-api 没有
5. **价格表谁维护**：你写死代码 vs admin 在 UI 改 vs 用户自定义（new-api 表达式引擎方向）

回答这几个，我可以再细化设计建议。
