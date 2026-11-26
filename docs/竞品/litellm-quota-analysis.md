# LiteLLM Proxy — 配额与余额管理深度分析报告

## 1. 数据模型

### 实体层级与关系

LiteLLM 的实体层级从外到内为：

```
Organization (组织)
  └── Team (团队)
        ├── User (内部用户) via TeamMembership
        └── VerificationToken (Virtual Key 虚拟密钥)
              └── EndUser (终端用户，通过 user 参数传入)
```

此外还有两个独立维度：
- `BudgetTable`：可被 Org / Team / Key / EndUser / Tag / TeamMembership 共享引用的预算对象
- `Project`：位于 Team 和 Key 之间，可选层级，用于用例管理

### 核心表结构（schema.prisma）

**LiteLLM_BudgetTable**（`schema.prisma:12-34`）
```prisma
model LiteLLM_BudgetTable {
  budget_id       String   @id @default(uuid())
  max_budget      Float?
  soft_budget     Float?
  tpm_limit       BigInt?
  rpm_limit       BigInt?
  model_max_budget Json?
  budget_duration String?     // 例如 "1d", "7d", "30d", "1mo"
  budget_reset_at DateTime?
  ...
}
```

**LiteLLM_VerificationToken（Virtual Key）**（`schema.prisma:365-424`）
- `spend Float @default(0.0)` — 累计花费
- `max_budget Float?` — 预算上限
- `soft_budget` — 软预算（仅告警，不阻断）
- `budget_duration String?` — 重置周期
- `budget_reset_at DateTime?` — 下次重置时间
- `model_spend Json @default("{}")` — 按模型分类的花费
- `model_max_budget Json @default("{}")` — 按模型分类的上限
- `budget_limits Json?` — 多窗口预算（企业功能）

**LiteLLM_TeamTable**（`schema.prisma:117-156`）
- 同样有 `spend`, `max_budget`, `soft_budget`, `tpm_limit`, `rpm_limit`, `budget_duration`, `budget_reset_at`

**LiteLLM_UserTable**（`schema.prisma:233-267`）
- 同样有 `spend`, `max_budget`, `tpm_limit`, `rpm_limit`, `budget_duration`, `budget_reset_at`

**LiteLLM_SpendLogs**（`schema.prisma:552-589`）
- 每个请求写一条记录，包含 `spend`, `prompt_tokens`, `completion_tokens`, `model`, `api_key`, `team_id`, `end_user`, `startTime`, `endTime`

**DailySpend 系列表**（`schema.prisma:679-862`）
- `LiteLLM_DailyUserSpend`, `LiteLLM_DailyTeamSpend`, `LiteLLM_DailyEndUserSpend`, `LiteLLM_DailyOrgSpend`, `LiteLLM_DailyAgentSpend`, `LiteLLM_DailyTagSpend`
- 按 `(entity_id, date, api_key, model, custom_llm_provider)` 聚合，存储 BigInt tokens 和 Float spend
- 设计用于 dashboard 展示，比从 SpendLogs 全量 sum 快得多

**精度处理**：所有 `spend` 字段均为 `Float`（PostgreSQL double precision），而非 Decimal。理论上存在精度损失，但对货币计算而言 float64 的精度（~15-16 位有效数字）在大多数场景已经足够。

---

## 2. 预算分配 / 限制策略

### 多层预算叠加

**每个请求的 auth 检查路径**（`auth_checks.py:456-708`，函数 `common_checks`）按以下顺序检查，任何一层超限都会立即 reject：

```
1. Team blocked check
2. Team model access check
3. Team member model scope check
4. Project checks (blocked, model access, budget)
5. Team max_budget check       ← _team_max_budget_check
6. Team multi-window budget    ← _team_multi_budget_check
7. Key multi-window budget     ← _virtual_key_multi_budget_check
8. Team soft_budget alert
9. Organization max_budget check
10. Tag max_budget check
11. User personal budget check (仅非 team key)
12. Team member budget check
13. End user budget check
14. Global proxy budget check
```

每层都是独立检查，最先触发的那层 raise 异常。没有"哪层最严就以哪层为准"的合并逻辑——而是**所有层都必须通过**。

`auth_checks.py:456-490`：
```python
async def common_checks(
    request_body: dict,
    team_object: Optional[LiteLLM_TeamTable],
    user_object: Optional[LiteLLM_UserTable],
    end_user_object: Optional[LiteLLM_EndUserTable],
    global_proxy_spend: Optional[float],
    ...
```

Virtual Key 自身的预算检查在 `user_api_key_auth.py` 中（认证流）调用 `_virtual_key_max_budget_check`（`auth_checks.py:3231-3287`）。

### budget_duration 周期重置

**实现机制：惰性检查 + 定时任务（hybrid）**

- 字段 `budget_reset_at` 存储下次重置时间
- 定时任务 `ResetBudgetJob.reset_budget()` 由 APScheduler 定期调用，默认间隔在 `proxy_budget_rescheduler_min_time` 到 `proxy_budget_rescheduler_max_time` 之间随机选取（`proxy_server.py:6882-6897`）
- 重置任务查找所有 `budget_reset_at < now()` 的 key/team/user/budget 记录，将 `spend` 归零，更新 `budget_reset_at = now + duration`

`proxy_server.py:6882-6897`：
```python
if general_settings.get("disable_reset_budget", False) is False:
    budget_reset_job = ResetBudgetJob(
        proxy_logging_obj=proxy_logging_obj,
        prisma_client=prisma_client,
    )
    scheduler.add_job(
        budget_reset_job.reset_budget,
        "interval",
        seconds=budget_interval,
        id="reset_budget_job",
    )
```

重置时，`spend` 字段在 DB 里 `UPDATE ... SET spend=0.0`，同时 Redis 中的 spend counter 被失效（invalidate）以强制下次从 DB 重新 seed。

### soft_budget vs max_budget

- `max_budget`：硬限制，触达后请求被 reject（HTTP 429）
- `soft_budget`：软限制，触达后只发告警（Slack/Email），不 block 请求

`auth_checks.py:3327-3363`（`_virtual_key_soft_budget_check`）：检测到 `spend >= soft_budget` 时 fire 一个 `asyncio.create_task` 异步发告警，不 raise 异常。

此外还有 `max_budget_alert_emails`：当 spend 达到 max_budget 的 80% 时发预警邮件（`auth_checks.py:3412-3480`，阈值由 `EMAIL_BUDGET_ALERT_MAX_SPEND_ALERT_PERCENTAGE` 常量控制）。

### TPM / RPM 限速系统

TPM/RPM 是**完全独立于 budget 的另一套系统**，实现在 `parallel_request_limiter.py`（`_PROXY_MaxParallelRequestsHandler`）。

关键特征：
- **纯 Redis/内存计数**，不写 DB
- 计数键格式：`{api_key}::{YYYY-MM-DD-HH-MM}::request_count`，60 秒 TTL
- 每次请求 pre-call hook 批量读取所有维度（key / model_per_key / user / team / end_user），一次 `async_batch_get_cache` 拿到全部（`parallel_request_limiter.py:245-277`）
- 超限时返回 HTTP 429，带 `retry-after` header

`parallel_request_limiter.py:84-110`：
```python
elif (
    int(current["current_requests"]) < max_parallel_requests
    and current["current_tpm"] < tpm_limit
    and current["current_rpm"] < rpm_limit
):
    new_val = {
        "current_requests": current["current_requests"] + 1,
        "current_tpm": current["current_tpm"],
        "current_rpm": current["current_rpm"] + 1,
    }
```

TPM 的 update（completion 后）通过 `async_post_call_success_hook` 在响应返回后增量更新，非阻塞。

---

## 3. 计费扣减核心逻辑（时序）

### 整体架构：预扣 + 后扣 并存

LiteLLM 有两套并行的计费机制：

1. **Budget Reservation（预扣）**：在 auth 时尝试估算最大 cost 并预扣 Redis counter，防止并发超额
2. **实际扣费（后扣）**：请求完成后，根据真实 token 数异步写 DB

### 详细执行流程

**Phase 1：Pre-auth（认证前）**
- `user_api_key_auth()` 解析 API key，验证 token，加载 key/team/user/end_user 对象（带缓存）

**Phase 2：Auth checks（同步，阻塞请求）**
- `common_checks()` 检查所有层级的 budget（`auth_checks.py:456`）
- `_virtual_key_max_budget_check()` 读 Redis spend counter，与 `max_budget` 比较（`auth_checks.py:3231`）

**Phase 3：Budget Reservation（pre-call，同步）**
- `reserve_budget_for_request()` 调用（`budget_reservation.py:58`）
- 估算本次请求最大 cost（通过 model pricing 或取最小剩余预算）
- 原子 `async_increment_cache` 在 Redis 中增加预扣金额
- 超限则立即 raise `BudgetExceededError`

`budget_reservation.py:93-104`：
```python
reservation_cost = estimate_request_max_cost(
    request_body=request_body,
    route=route,
    llm_router=llm_router,
)
if reservation_cost is None:
    reservation_cost = await _get_smallest_remaining_budget(...)
```

**Phase 4：LLM 调用（异步）**

**Phase 5：Post-call cost callback（请求完成后，异步非阻塞）**
- `_PROXY_track_cost_callback` / `update_database()` 触发（`db_spend_update_writer.py:96`）
- 调用 `get_logging_payload()` 构建 SpendLogsPayload（`spend_tracking_utils.py:229`）
- `_insert_spend_log_to_db()`：将 SpendLog 追加到内存队列 `prisma_client.spend_log_transactions`（`db_spend_update_writer.py:718-740`）
- `asyncio.create_task(_batch_database_updates(...))` 异步调用：依次 enqueue key/user/team/org/tag/agent 的 spend update 到 `SpendUpdateQueue`（`db_spend_update_writer.py:171`）
- `increment_spend_counters()` 在 Redis 中更新 spend counter（`proxy_server.py:1930`），**await 执行**（同步于回调），确保下次请求的 auth check 看到最新值
- Budget reservation 通过 `reconcile_budget_reservation()` 将预扣值调整为实际 cost

**Phase 6：定时刷盘（background job）**
- APScheduler 每 `proxy_batch_write_at`（默认约 10s）触发 `update_spend`
- `DBSpendUpdateWriter.db_update_spend_transaction_handler()` 将内存队列中的 aggregated updates 以 Prisma batch 事务写入 DB（`db_spend_update_writer.py:742`）
- SpendLogs 由 `_monitor_spend_logs_queue` 后台协程监控队列大小，满足阈值时触发写入（`proxy_server.py:6932`）

### 流式响应处理

流式情况下，completion tokens 只有在 stream 结束时才能确定。LiteLLM 在 `async_data_generator()` 收集所有 chunks，stream 结束后 `completion_start_time` 取首个 chunk 的时间。`response_cost` 在 `async_log_success_event()` 中计算，此时 usage 已完整。

**关键：流式响应的计费在 stream 结束后才发生，期间 budget counter 不实时更新。**

### 模型定价

定价存储在 `litellm/model_prices_and_context_window.json`（SDK 侧）。每个 provider 有独立的 `cost_per_token` 实现：
- `litellm/llms/openai/cost_calculation.py` — OpenAI
- `litellm/llms/anthropic/cost_calculation.py` — Anthropic（含 cache read/write 定价）
- `litellm/llms/bedrock/cost_calculation.py` — Bedrock
- 等等

`cost_calculator.py` 是总入口，根据 `call_type` dispatch 到对应 provider 计算器（`cost_calculator.py:1`起）。

特殊计费支持：
- **Prompt cache**：Anthropic `cache_read_input_tokens` 和 `cache_creation_input_tokens` 有单独价格（`DailySpend` 表单独存储这两个字段）
- **Function calling**：按 token 计入 prompt/completion
- **Image input**：通过 `image_cost` 字段
- **Audio**：transcription 通过 `TranscriptionUsageObjectTransformation` 处理，按秒计费

---

## 4. 并发安全

### Redis spend counter 架构（核心！）

LiteLLM 最重要的并发安全机制是 `spend_counter_cache`（DualCache，In-memory + Redis），在 `proxy_server.py` 中初始化。

**设计哲学**：DB `spend` 字段只是一个定期刷新的快照，**实时 budget enforcement 完全依赖 Redis counter**。

`proxy_server.py:2181-2230`（`_init_and_increment_spend_counter`）：
```python
async def _init_and_increment_spend_counter(
    counter_key: str,
    source_cache_key: Union[str, List[str]],
    increment: float,
):
    """
    On first access per pod:
    1. Check spend_counter_cache (in-memory -> Redis via DualCache)
    2. If not found, reseed from the DB via SpendCounterReseed.coalesced.
       Falls back to cached object's .spend only if prisma unavailable.
    3. Seed counter via async_increment_cache (not async_set_cache) to avoid a
       check-then-set race: if two pods cold-start simultaneously, both may see
       the counter as absent and seed it. Using increment means worst case is
       over-counting (conservative) rather than under-counting.
    """
```

**关键设计**：
- Counter 初始化用 `INCREMENT`（而非 SET），双 pod 冷启动时宁可 over-count（保守阻断）也不 under-count（漏放）
- Budget checks 读 Redis counter（`get_current_spend()`，`proxy_server.py:1887`），fallback 到 DB
- `increment_spend_counters()` 是 `async def` 并被 `await`，确保 counter 在下次 auth 前已更新

### Redis 事务缓冲（高并发场景）

`general_settings.use_redis_transaction_buffer=True` 时启用 v2 模式（`db_spend_update_writer.py:765-916`）：

1. 每个 pod 将 spend update 推到 Redis List（`redis_update_buffer.py`，用 `RPUSH`）
2. 竞争一把 `PodLockManager` 分布式锁（基于 `LiteLLM_CronJob` 表的 pod-level leader election）
3. 获取锁的 pod 用 `LPOP pipeline` 拉取 Redis 中所有待写更新，聚合后批量写 DB
4. 释放锁

注意：**此模式下如果获取锁的 pod 在 commit 之前崩溃，从 Redis 中 pop 出但未写 DB 的数据会丢失**。代码注释也明确说明了这点（`db_spend_update_writer.py:907-912`）。

### 无 Redis 模式（中低并发）

内存 `SpendUpdateQueue`（asyncio.Queue），每次请求后 enqueue，定时任务 flush：
- `_commit_spend_updates_to_db()` 用 Prisma 的 `batch_()` + `update_many(where=..., data={"spend": {"increment": response_cost}})` 执行 DB 增量更新（`db_spend_update_writer.py:1102-1260`）
- 用 Prisma 事务（`async with prisma_client.db.tx()`）保证原子性，有 60s timeout 和最多 3 次重试（指数退避）

**锁机制**：DB 层面依赖 PostgreSQL 行锁（`UPDATE ... WHERE token = ?` 的原子 increment）。**没有显式乐观锁或应用层锁**。

---

## 5. 超额行为

超限时抛出 `litellm.BudgetExceededError`，最终在 FastAPI 层转换为 HTTP 响应。

`auth_checks.py:3283-3287`：
```python
if spend >= valid_token.max_budget:
    raise litellm.BudgetExceededError(
        current_cost=spend,
        max_budget=valid_token.max_budget,
    )
```

HTTP 响应格式：
- **Status Code**: 429 Too Many Requests（对于大多数 budget/rate limit 异常）
- 某些情况下 BudgetExceededError 映射为 400

`max_budget_limiter.py:65-66`（`_PROXY_MaxBudgetLimiter.async_pre_call_hook`）：
```python
if curr_spend >= max_budget:
    raise HTTPException(status_code=429, detail="Max budget limit reached.")
```

错误体格式（ProxyException）：
```json
{
  "error": {
    "message": "ExceededBudget: Key=xxx over budget. Spend=0.05, Budget=0.04",
    "type": "None",
    "param": "None",
    "code": 429
  }
}
```

**不允许超出**：没有任何"允许超出一定范围"的机制。Budget 是硬上限。唯一例外是 soft_budget，它仅告警不阻断。

---

## 6. 充值 / 补额

LiteLLM 是自托管网关，没有充值概念。管理员通过以下方式调整预算：

**Key 级别**：`PUT /key/update` 调用 `update_key_fn()`，直接修改 DB 的 `max_budget` 字段，同时更新 Redis 缓存（`_cache_key_object`）。

**Team 级别**：`POST /team/update` 类似。

**重置 spend**：管理员可以通过 `POST /key/update` 将 `spend` 置为 0（如果该字段允许更新），或者等待 `budget_duration` 周期到达自动重置。也可以直接操作 DB（没有专门的 `/budget/reset` endpoint）。

**周期性重置（budget_duration）**：
- `ResetBudgetJob.reset_budget()` 定时扫描，找到 `budget_reset_at < now()` 的实体
- 执行 `UPDATE ... SET spend=0.0, budget_reset_at=now+duration`
- 同时失效 Redis counter（调用 `_invalidate_spend_counter`），强制下次请求重新 seed

---

## 7. 审计 / 日志 / 对账

### SpendLogs：每请求一条记录

每个非缓存请求都在 `_insert_spend_log_to_db()` 写一条 SpendLog（`db_spend_update_writer.py:718`）。SpendLog 先进内存队列，再由后台任务批量写入 `LiteLLM_SpendLogs` 表。

`disable_spend_logs=True` 时跳过 SpendLog 写入，但 Key/User/Team spend 字段仍然更新（`db_spend_update_writer.py:160-168`）。

### DailySpend 聚合表

`LiteLLM_DailyUserSpend` 等表用于 dashboard 展示，通过 `upsert` + `increment` 更新。`@@unique` 约束保证每 `(entity, date, api_key, model, provider)` 组合只有一行，通过 `update_many` ON CONFLICT DO UPDATE SET ... INCREMENT 聚合。

### 一致性问题（已知坑）

`LiteLLM_VerificationToken.spend`（累计值）是由定时刷盘批量 `UPDATE ... SET spend = spend + delta` 实现的。理论上，`sum(LiteLLM_SpendLogs.spend WHERE api_key=?)` 应等于 `LiteLLM_VerificationToken.spend`，但由于：

1. 写 SpendLog 和写 spend increment 是两个独立操作（非事务）
2. 异步刷盘有延迟
3. 崩溃可能导致 SpendLog 写了但 spend 没更新，或反之

**代码里没有对账（reconciliation）机制**。`spend` 字段是近似值，真实花费需要从 SpendLogs 求和。

### 性能

SpendLog 写入通过内存队列 + 后台批量 `create_many` 实现，`skip_duplicates=True` 防重复。每批最多 1000 条（`BATCH_SIZE=1000`），最多 `MAX_LOGS_PER_INTERVAL=10000` 条/周期（`proxy_server.py:4921`）。

---

## 8. 设计评价

### 最精彩的 3 个设计点

**1. Redis Spend Counter 与 Budget Reservation 的双保险机制**

相比简单的"读 DB spend 字段 → 比较 → 写 DB"，LiteLLM 实现了：
- 读 Redis counter（低延迟，跨 pod 共享）
- 预扣 reservation（防止并发超额：100 个并发请求同时读到 spend=0，如果直接读 DB 则全部通过，预扣后只有第一个通过）
- 实际 cost 后异步调整 counter

这套机制在高并发下有效防止了 budget 超额，同时 DB 压力大幅降低。

`proxy_server.py:1930-1978`（`increment_spend_counters` + `budget_reservation.py:58-171`）是整个系统最核心的并发安全逻辑。

**2. 多层次、统一的 Budget 表（BudgetTable 设计）**

`LiteLLM_BudgetTable` 作为独立实体，可被 Org/Team/Key/EndUser/Tag 共享引用。这意味着可以：
- 给多个 key 设置相同的预算策略（改一处，全部生效）
- 为 tag 设置预算（按业务场景/环境分隔）

这比每个实体都内嵌 max_budget 字段灵活很多，团队预算层级 + 个人成员预算形成了真正的多租户控制平面。

**3. asyncio.Queue + APScheduler 的批量写入架构**

每次请求后，spend update 先进内存 asyncio.Queue，定时任务批量 flush 到 DB。这将 N 个请求的 N 次 DB 写变成 1 次批量事务，极大减少了 DB 压力和连接池消耗。结合 Redis buffer 模式（v2），多 pod 场景下进一步减少了 DB 死锁风险（已知问题文档中明确提及 1K RPS+ 会死锁）。

`db_spend_update_writer.py:6-7` 注释：
```
1. Writing spend increments to either in memory list of transactions or to redis
2. Reading increments from redis or in memory list of transactions and committing them to db
```

### 最大的 3 个坑

**1. Redis Crash 下的数据丢失（use_redis_transaction_buffer 模式）**

在 Redis buffer 模式（`use_redis_transaction_buffer=True`）下，数据流向为：
```
内存队列 → RPUSH 到 Redis List → 竞争锁 → LPOP 出来 → 写 DB
```
LPOP 之后、写 DB 之前若 pod 崩溃，这批数据丢失。代码注释明确说了这个风险（`db_spend_update_writer.py:907`）：
```
Data already popped from Redis may be lost.
```
没有 WAL 或 retry 机制，不是 at-least-once。

**2. spend 字段与 SpendLogs 的非事务一致性**

`_insert_spend_log_to_db()` 和 `_update_key_db()` / `_update_user_db()` 是分开的异步操作。如果进程在写完 SpendLog 但尚未 flush key spend increment 前崩溃，SpendLogs 里有记录但 key.spend 没更新。反之，如果 SpendLog 写失败（DB 错误）但 spend increment 成功，则 key 被多扣但无对应日志。

没有跨表事务保证，`disable_spend_logs=True` 时 spend 字段照样更新，所以 SpendLogs 和 spend 字段设计上就不是严格一致的。

**3. Float 精度导致的边界行为**

所有 spend 字段使用 `Float`（PostgreSQL float8），对极小金额（如 $0.000001/token 的 GPT-4）的大量请求，浮点累加误差可能积累。每批 `UPDATE SET spend = spend + delta` 操作实际上是 float64 加法，在 budget 边界处（如 spend=$0.04999999 vs max_budget=$0.05）行为可能不一致。

这对生产系统影响较小，但在测试精确 budget 场景时会遇到。

### 哪些复杂性是必要的，哪些可以砍

**必要的复杂性**：
- Redis counter（跨 pod 共享实时 spend）：在分布式部署下不可省略
- 多层 budget 体系（Key/Team/Org/User/EndUser/Tag）：对企业多租户场景的核心价值
- BudgetTable 的引用式设计（共享预算策略）：比冗余字段更灵活
- 批量异步写 DB：高 QPS 下必须

**可以砍的复杂性（对简单项目）**：
- `LiteLLM_DailyXxxSpend` 系列 6 张聚合表：如果 dashboard 查 SpendLogs 可以接受，这些可以省掉（节省大量写入开销）
- Budget Reservation 机制：对低并发场景，直接读 DB spend 字段够用了
- `use_redis_transaction_buffer` 双写模式：低并发只需内存队列 + 定时刷盘
- `PodLockManager`（基于 DB 的分布式锁）：如果 Redis 本身提供 SETNX，不需要额外在 DB 里存 CronJob 记录
- Agent/Tag/Project 层级：如果不需要这些维度的预算追踪，可以省去对应的 Daily 表

---

## 关键文件索引

| 文件 | 作用 |
|------|------|
| `/litellm/schema.prisma` | 所有数据表定义，核心阅读入口 |
| `/litellm/litellm/proxy/auth/auth_checks.py` | 请求预算检查逻辑（multi-layer checks，`common_checks`） |
| `/litellm/litellm/proxy/auth/user_api_key_auth.py` | 认证主入口，调用 auth_checks |
| `/litellm/litellm/proxy/spend_tracking/budget_reservation.py` | Budget 预扣机制（防并发超额核心） |
| `/litellm/litellm/proxy/db/db_spend_update_writer.py` | 后扣写 DB 的核心模块，包含内存队列和 Redis buffer |
| `/litellm/litellm/proxy/db/db_transaction_queue/spend_update_queue.py` | 内存聚合队列 |
| `/litellm/litellm/proxy/db/db_transaction_queue/redis_update_buffer.py` | Redis buffer 写入 |
| `/litellm/litellm/proxy/proxy_server.py` | 主入口，含 `increment_spend_counters`, `get_current_spend`, `_init_and_increment_spend_counter` |
| `/litellm/litellm/proxy/hooks/parallel_request_limiter.py` | TPM/RPM 限速（与 budget 分离的独立系统） |
| `/litellm/litellm/proxy/hooks/max_budget_limiter.py` | Pre-call budget hook |
| `/litellm/litellm/proxy/spend_tracking/spend_tracking_utils.py` | SpendLog payload 构建 |
| `/litellm/litellm/proxy/utils.py` | PrismaClient，`ProxyUpdateSpend`，`ResetBudgetJob` 参考，`ProxyLogging.budget_alerts` |
| `/litellm/litellm/cost_calculator.py` | 模型计费计算核心，dispatch 到各 provider |
| `/litellm/litellm/proxy/management_endpoints/key_management_endpoints.py` | `/key/generate`, `/key/update` 端点 |
