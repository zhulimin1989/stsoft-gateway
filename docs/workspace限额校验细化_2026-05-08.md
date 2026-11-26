# Workspace 限额校验细化（pre+post + 事实源 + Redis 变动）

更新时间：2026-05-08

> 结合 `docs/竞品/litellm-quota-analysis.md` 与 `docs/竞品/CLAUDE.md`（new-api 分析），把多级 workspace 限额校验的 4 个细节问题钉死：
> 1. 余额 > 0 就放行 vs 必须 > 预估金额
> 2. 是否做 pre + post 双阶段
> 3. 限额事实源是 DB 还是 Redis
> 4. Redis 限额变动的 4 个场景
>
> 配套：
> - `amount_usd端到端分析_2026-05-08.md`
> - `组织层级与主体边界设计_2026-05-08.md`
> - `配额变化生命周期参考_2026-05-08.md`

---

## 一、余额 > 0 还是必须 > 预估金额？

### 1.1 答：**必须 > 预估金额（pre-reserve）**，余额 > 0 不够

#### 1.1.1 为什么"余额 > 0 就放行"会出问题

```text
极端场景：余额 = 1 USD，单次请求估算 0.1 USD，并发 100 个请求

T0     100 个请求同时到达 → 全部读 Redis settled = 0
                          → 余额 1 USD > 0 全部放行
T0+0.5s 100 个请求依次扣实际成本
       → 真实花费 = 100 × 0.1 = 10 USD（超 10 倍）

结果：余额 −9 USD（透支），客户白嫖
```

**根因**：read-then-act 模式在并发下 race。LiteLLM 和 new-api 都踩过这个坑，所以才搞 pre-reserve。

#### 1.1.2 必须 > 预估的实现（已有）

`luaQuotaReserve`（`internal/auth/quota_helpers.go`）就是这个机制：

```lua
for i = 1, quota_count do
    local pending = redis.call('GET', pending_key)
    local settled = redis.call('GET', settled_key)
    local remaining = quota_total - pending - settled
    
    if input_tokens > remaining then
        return {0, ...}  -- 拒绝（含 pending 预占）
    end
    
    -- 通过：原子 INCRBY pending += reserve_amount
end
```

**关键**：每个 pending 已经把"将来要花的钱"挂上去，第二个并发请求看到的 remaining 已经扣过 pending，**自然 race-safe**。

### 1.2 LiteLLM / new-api 同源做法

| 系统 | 实现位置 | 备注 |
|---|---|---|
| LiteLLM | `budget_reservation.py:58-171` `reserve_budget_for_request()` | 估算 max cost → `async_increment_cache` 预扣 |
| new-api | `service/billing.go:PreConsumeBilling` | `preConsumedTokens = max(prompt, 500) + maxTokens` |
| 我们 | `quota_policy_evaluator.go` + `luaQuotaReserve` | 已实现，但当前 metric 是 `tokens_total`，amount_usd 待接通 |

### 1.3 trust quota bypass（new-api 的优化）

new-api 在 `service/billing_session.go:282-314` 做了"信任额度"优化：

```go
const trustQuota = 10 * QuotaPerUnit  // 余额 > 10 USD 时

if userQuota > trustQuota && tokenQuota > requestEstimate * 10 {
    effectiveQuota = 0  // 跳过预扣，直接放行
}
```

**逻辑**：余额远大于单次请求估算 10 倍时，跳过预扣（少一次 Redis 写）。最坏情况"超扣一笔请求的额度"，业务可接受。

**我们要不要做**：
- v1 不做：复杂度提升小、收益不大、不容易论证安全
- v2 看 RPS：如果单 key QPS > 100 且预扣是热点，再加

### 1.4 多级 workspace 限额的 pre-reserve

```text
admission 阶段：
  estimated_cost = input_tokens × input_rate + max_tokens × output_rate
  
  Lua 一次 eval N 条 reservation（key、ws_a、ws_root、tenant 父链全部）：
    for each policy_i:
      if pending_i + settled_i + estimated_cost > limit_i:
        return REJECT  ← 任一级超就全拒
    INCRBY pending_i += estimated_cost  (N 条)
    return PASS

→ 父链上余额最少的那级先撞墙；多级原子，无 race
```

---

## 二、我们要做 pre + post 吗？

### 2.1 答：**必须做**，且 token 路径已实现，amount_usd 沿用同一套

### 2.2 两阶段的明确分工

```text
══════════════════ Phase 1：admission 预扣（pre）══════════════════
  入口：UnifiedPolicyGate.runQuota
  操作：Lua 原子 INCRBY pending += estimated_cost (N 级 policy)
  目的：占住"我可能要花的钱"，防并发超扣
  失败处理：任一级超 → 全拒 + 0 pending 增量

══════════════════ Phase 2：上游调用 ════════════════════════════
  正常 / 错误 / 流式断连 都进 finalize

══════════════════ Phase 3：finalize 结算（post）═════════════════
  入口：dispatch.finalizer.Finalize
  操作：Lua 原子（一次 eval 完成所有）
    for each reservation:
      if 成功:
        DECRBY pending -= estimated   ← 把预占还回
        INCRBY settled += actual      ← 真实值入账
      if 失败:
        DECRBY pending -= estimated   ← rollback
  ledger 持久化备份（finalize_pending_ledger），janitor 兜底
```

### 2.3 amount_usd 的特殊性

token 维度已通，amount_usd 只是**单位换 nanos + 估算公式不同**：

| 维度 | tokens_total | amount_usd |
|---|---|---|
| estimated 公式 | `input + max_tokens` | `input × input_rate_nanos + max_tokens × output_rate_nanos` |
| Lua 脚本 | `luaQuotaReserve` 不变 | 同 |
| reservation 单位 | int64（个数） | int64（nanos）|
| settle delta | actual_tokens vs estimated_tokens | actual_cost_nanos vs estimated_cost_nanos |
| 价格漂移容忍 | 不需要 | 需要：reservation 上锚定 PricingVersion |

**结论**：amount_usd 走同一套 pre + post 框架，加一个 cost calculator 就够，**不需要重新设计**。

### 2.4 与竞品对照

| 系统 | pre（预扣） | post（结算） | 单位 |
|---|---|---|---|
| LiteLLM | `reserve_budget_for_request` Redis INCRBY | `update_database` 异步刷 DB + `increment_spend_counters` 同步 await Redis | USD float |
| new-api | `PreConsumeBilling` Token+Wallet 同时预扣 | `PostTextConsumeQuota` 调 delta，多退少补 | quota int |
| 我们 | `luaQuotaReserve` 多 policy 一次原子 | `luaRequestFinalize` 多 policy 一次原子 | int64 (nanos / token) |

我们的优势在 **N 级 policy 一次 Lua 原子**——LiteLLM 是每级单独 Redis 操作（多次 round-trip），new-api 是 DB FOR UPDATE 锁（高并发瓶颈）。

---

## 三、限额事实源：DB 还是缓存？

### 3.1 答：**双数据源、职责分离、不互相覆盖**

不要陷入"一定要选一个"。**配置真值在 DB，运行时计数真值在 Redis，历史审计真值在 DB 明细表**——三件事，三个真值源。

### 3.2 数据职责矩阵

| 数据类型 | 真值源 | 副本/缓存 | 谁写 | 谁读 | 一致性 |
|---|---|---|---|---|---|
| **限额配置（limit_value）** | control-server PG `policies` 表 | gateway Redis `gw:keymeta` 的 `Policies[i].LimitValue` | control-server publish | gateway admission | publish 后秒级最终一致（PubSub） |
| **运行时实时 pending** | gateway Redis `gw2:quota:...:pending` | 无（Redis 即真值） | gateway Lua | gateway Lua | 强一致（Lua 原子） |
| **运行时实时 settled** | gateway Redis `gw2:quota:...:settled` | 无（Redis 即真值） | gateway Lua | gateway Lua / 控制面对账 | 强一致 |
| **历史账明细** | control-server PG `spend_records` | 无 | Worker 消费 Kafka | 报表 / 对账 | UsageEvent 异步入库（< 5s） |
| **历史账聚合** | control-server PG `spend_period` | 无 | Worker upsert | 报表 / dashboard | 同上 |
| **充值流水** | control-server PG `recharge_records` | 无 | 财务 API | 财务报表 / 审计 | 强一致（事务）|

### 3.3 关键决策（vs 竞品）

| 设计点 | LiteLLM | new-api | 我们的选择 | 理由 |
|---|---|---|---|---|
| 实时余额真值 | Redis（DualCache） | DB（原子 UPDATE） | **Redis** | DB 高并发瓶颈；Lua 原子是关键 |
| 配置真值 | DB | DB | **DB（control-server PG）** | 配置永久持久 |
| 历史账 | SpendLogs | Log | **spend_records** | 同上，跨服务真值 |
| 跨 pod 共享 | DualCache (Redis + 内存) | Redis HINCRBY | **纯 Redis（无内存副本）** | 内存副本会引入 cache invalidation 复杂度，KISS |

### 3.4 为什么不让 control-server 做实时余额真值

**因为热路径不能跨服务调用**。

```text
若 control-server 做实时真值：
  请求 → gateway → 网络调 control-server → control-server SELECT FOR UPDATE → 网络回 → gateway 转发上游
                  ↑ 单点，~5ms 延迟
                  ↑ control-server 故障 = 全网关挂
                  ↑ 高并发下 control-server 是瓶颈

若 Redis 做实时真值：
  请求 → gateway → Redis Lua eval ~0.5ms → gateway 转发上游
                  ↑ Redis 集群可分片
                  ↑ control-server 故障不影响调用
```

LiteLLM / new-api 都把 Redis 当实时真值——**这是行业事实标准**。

---

## 四、Redis 中限额的扣减与变动（4 个场景）

### 场景 A：请求消费扣减（已实现）

```text
admission：
  Lua: INCRBY gw2:quota:user:tenant:t1:amount_usd:202605:pending += 500_000_000 nanos (= $0.50 估算)
  
finalize：
  Lua: DECRBY pending -= 500_000_000
       INCRBY settled += 450_000_000 (实际 $0.45)
```

✅ 已通，amount_usd 沿用。

### 场景 B：用户侧充值

```text
[客户端] POST /portal/api/v1/tenants/t1/recharge { amount_usd: 1000 }
        ↓
[control-server]
  事务：
    1. INSERT INTO recharge_records (id, tenant_id, amount_usd, payment_id, status, ...)
    2. SELECT * FROM policies WHERE subject=tenant, scope_id=t1, metric=amount_usd, period=monthly
       - 不存在 → 创建一条
       - 存在 → version+1，旧版 superseded
    3. UPDATE policies SET limit_value = limit_value + 1000 × 10^9 nanos
    4. compile + write Redis gw:keymeta + bump revision
    5. PUBLISH gw:config:update {type: "tenant_recharge", tenant_id: "t1"}
        ↓
[gateway]
  ConfigSubscriber 收到 PubSub
  失效 LRU 中的 KeyMeta（涉及 t1 下所有 key）
  下次请求重读 → 看到新 limit_value
        ↓
[Redis 端]
  ★ pending / settled 不动！只是 Policies[i].LimitValue 变大
  下次 admission：remaining = new_limit - pending - settled，自然恢复余额
```

**关键**：充值**不重置 settled**（settled 是历史已花的，不能动）；**只加 limit**。客户视角看就是"余额恢复"。

#### Redis key 操作清单

```text
HSET gw:keymeta {key_hash} = JSON({
    ...
    Policies: [
      { ..., limit_value: 1100_000_000_000 (新值，含 100 USD 充值) }
    ]
})

PUBLISH gw:config:update {"type": "key_update", "key_hash": ...}

★ 不动 gw2:quota:...:pending
★ 不动 gw2:quota:...:settled
```

### 场景 C：采购侧充值（厂商续费）

```text
平台和 OpenAI 续了一份新合同 +1M USD
        ↓
[运营] POST /admin/policies
        { subject_side=procurement, scope=provider, scope_id=openai,
          metric=amount_usd, period=monthly,
          limit_value: existing + 1_000_000 × 10^9 }
        ↓
[control-server] compile platform_policies → publish
        ↓
[gateway] 重编受影响 KeyMeta（procurement 视角的 platform policy 编进每个 key 的 KeyMeta）
        ↓
[Redis 端]
  ★ pending / settled 不动！只是 procurement 视角的 LimitValue 变大
```

操作和场景 B 几乎一致，只是 subject_side 不同。

### 场景 D：到期自动重置（最关键的差异点）

#### 我们的方案：自然过期（不主动清）

```text
2026-05 月：
  Redis key: gw2:quota:user:tenant:t1:amount_usd:202605:settled = 8_500_000_000_000 ($8.5)
  Redis key: gw2:quota:user:tenant:t1:amount_usd:202605:pending = 0
  
2026-06-01 00:00 跨月：
  ★ 不需要任何主动操作 ★
  
  下一笔请求 → PolicyResolver 计算 period_id：
    computePeriodID(period_kind="monthly", now) = "202606"
  Lua key 自动变：gw2:quota:...:202606:pending / settled
  这是新 key，从 0 开始
  
  旧 key gw2:quota:...:202605:* 被 TTL（默认 31 天）自然清掉

→ 不需要扫表 / 不需要 cron / 不需要 PubSub
```

#### 对比：LiteLLM / new-api 的"主动重置"

| 系统 | 重置机制 | 缺陷 |
|---|---|---|
| LiteLLM | `ResetBudgetJob` cron 扫表 `WHERE budget_reset_at < now()` UPDATE spend=0 + invalidate Redis | 跨实体扫表 IO；周期切换瞬间多 pod 可能重复扫；spend=0 操作不是原子（与新请求 race） |
| new-api | `ResetDueSubscriptions` cron + `next_reset_time` 字段 | 同上 |
| **我们** | **period_id 烧进 Redis key 模板，自然新 period 新 key** | **0 维护成本** |

#### 这是为什么之前设计 `runtime_keys.PendingSuffix` 模板带 `{period_id}`

```text
runtime_keys.PendingSuffix = "user:tenant:{scope_id}:{metric}:{period_id}:pending"
                                                          ↑
gateway PolicyResolver 在 admission 时填进当前 period_id
                                                          ↑
2026-05 月 admission → "user:tenant:t1:amount_usd:202605:pending"
2026-06 月 admission → "user:tenant:t1:amount_usd:202606:pending"
                                              ↑
                                              ↑ 自然不同 key
```

#### lifetime period 的特殊处理

monthly / daily 自然过期；但 lifetime period（永久额度）不切换 period_id：

```text
period_id = "lifetime"
key: gw2:quota:user:tenant:t1:amount_usd:lifetime:settled
```

**充值操作**：
- 标准充值（场景 B）：limit_value 加值；settled 不动
- 重置操作（特殊，需 admin 手动）：DEL key + 重写 limit
  - 用于"客户欠费清零、套餐重新开始"等场景

#### contract period（合同期）

```text
period_id = "contract:{contract_id}"
key: gw2:quota:procurement:provider:openai:amount_usd:contract:c2026_001:settled
```

合同到期 = `contract_id` 切换 = 新 key 自然开始。

#### 月度跨周期窗口（边界 0:00）

跨月瞬间会有 1 秒以下的极小窗口：

```text
2026-05-31 23:59:59.500 → admission，period_id="202605"
                          INCRBY pending in 202605 key
2026-06-01 00:00:00.001 → upstream 完成
                          finalize，period_id 重新计算 = "202606"
                          ✗ DECRBY pending in 202606 (但 202605 才有 pending)
                          ✗ 偏差！
```

**避坑**：reservation 上锚定 admission 时的 period_id，finalize 用同一个：

```go
type QuotaReservation struct {
    ...
    PendingKey   string  // ← 完整 key（含 period_id）已物化
    SettledKey   string  // ← 同上
    ...
}
```

我们已经这么做了（`materializeRuntimeKeys` 在 admission 时实例化），✅ 无 bug。

---

## 五、与竞品的完整对照

| 设计点 | LiteLLM | new-api | 我们的方案 |
|---|---|---|---|
| 单次请求并发安全 | Redis Lua INCREMENT 防 race | DB 原子 UPDATE | **Lua N 级原子 reserve（更优）** |
| pre+post 双阶段 | ✅ budget_reservation + post-call cost | ✅ PreConsumeBilling + PostTextConsumeQuota | ✅ luaQuotaReserve + luaRequestFinalize |
| 估算公式 | model pricing × estimated tokens | `(prompt + max_tokens) × ratio` | input × rate + max × rate（USD）|
| 事实源（实时） | Redis（DualCache） | Redis HINCRBY + DB 双写 | **Redis 单一权威** |
| 事实源（配置） | DB | DB | **control-server PG** |
| 事实源（历史） | SpendLogs | Log | **spend_records** |
| 充值机制 | `PUT /key/update` 改 max_budget | TopUp 写 quota | **publish EffectivePolicy 加 limit_value** |
| 周期重置 | Cron `ResetBudgetJob` 扫表 + UPDATE spend=0 | Cron `ResetDueSubscriptions` | **period_id 烧 key，自然过期** ★ |
| 信任旁路 | ❌ 没有 | ✅ trustQuota = 10 USD 跳过预扣 | v1 不做，v2 视 QPS 加 |
| 多级父子链 | 7~11 级串行查 | 单层 Token + Wallet 双扣 | **多级 Lua 一次原子** ★ |
| 价格变更对历史 | 不锚定（重算用最新价） | 不锚定 | **PricingVersion 锚定 reservation** ★ |
| 跨 pod 一致性 | Redis-first 读 | Redis-first 读 + DB 兜底 | **Redis 唯一真值，无内存副本** |
| 崩溃恢复 | 无 WAL（数据丢失风险） | 5s 批量刷盘窗口期数据丢失 | **finalize_pending_ledger 持久化 + janitor 兜底** ★ |

★ 标 = 我们比两个竞品都好的地方。

---

## 六、Redis 限额变动的实施清单

### 6.1 control-server 充值 / 调额 API

```http
POST /portal/api/v1/tenants/{tid}/recharge
  Body: { amount_usd: float, payment_method, payment_id, note }
  ↓
事务：
  1. recharge_records INSERT
  2. policies UPDATE limit_value += amount × 10^9 nanos (period+subject 命中行)
  3. compiled_policy_snapshots INSERT 新版本
  4. policy_publish_records INSERT
  5. publisher.WriteKeyMeta + Publish PubSub
  ↓
返回 { recharge_id, new_limit_value }
```

### 6.2 control-server 限额调整 API（admin）

```http
PATCH /admin/policies/{policy_id}
  Body: { limit_value, effective_from }
  ↓
（用于客服调额、合同变更、套餐升级降级）
```

### 6.3 control-server 周期重置（lifetime 等特殊场景）

```http
POST /admin/policies/{policy_id}/reset_settled
  ↓
仅用于 period_kind=lifetime 的 policy 手工归零
对 monthly/daily 等周期类，**禁用此 API**（自然过期 + 充值机制覆盖）
  ↓
gateway 收到特殊 PubSub message：
  PUBLISH gw:config:update { type: "policy_settled_reset", runtime_key: "gw2:quota:..." }
  ↓
gateway 收到后 DEL 对应 Redis key
```

### 6.4 gateway 端配套

| 操作 | 是否要改 |
|---|---|
| Lua 脚本 | **不改**（pending/settled 操作单位无关） |
| KeyMeta 重编 | 已有机制（PubSub → ConfigSubscriber） |
| 周期跨切 | **不改**（period_id 已动态计算） |
| `policy_settled_reset` 处理 | **新增 PubSub 消息类型** |
| 价格变更感知 | **新增 PriceStore 订阅 `gw:pricing:update`**（amount_usd 配套） |

---

## 七、几个易混淆点澄清

### 7.1 充值后客户的 pending 怎么办

不动。pending 是"未结算的运行中请求占用"，与 limit 解耦：

```text
充值前：limit=100, pending=5, settled=98 → remaining = -3（已超额）
充值时：limit += 200 → limit=300, pending=5, settled=98 → remaining = 197（恢复）
finalize 这 5 块运行中请求：pending=0, settled=98+5=103, remaining=197
```

✅ 自然合理。

### 7.2 父子限同时变更怎么办

充值 tenant 1000 USD：tenant 限 + 1000；workspace / key 限不动。
充值 workspace 100 USD：workspace 限 + 100；tenant / key 限不动。

每级独立 limit，独立 settled，独立 pending。互不干扰。

### 7.3 充值与对账的关系

充值不影响对账。对账比的是 `redis settled` vs `pg sum(spend_records)`，这两个都是"已花的钱"，与 limit 无关。

### 7.4 价格变更后老 pending 怎么算

`reservation.PricingVersion` 锚定 admission 时的版本。finalize 时按 reservation 上的 version 查价：

```text
T0   pricing v=12 → admission reserve estimated = 500M nanos (用 v=12 算)
T1   pricing v=13 (调价) publish
T2   finalize → 查 reservation.PricingVersion=12 → 用 v=12 价算 actual
                ↑ 对账一致
```

---

## 八、一句话定论

> **多级 workspace 限额校验 = pre-reserve 必须 > 预估金额（不是余额>0）+ pre+post 双阶段 + Redis 是运行时唯一真值（DB 是配置和历史真值）+ 充值改 limit 不动 settled + 周期靠 period_id 自然过期**。
>
> 这套设计在并发安全、跨 pod 一致性、崩溃恢复、N 级原子上**全维度优于 LiteLLM 和 new-api**。
>
> 实施成本几乎为 0：amount_usd 的 pre+post 沿用现有 token quota 路径；Redis 限额变动的 4 个场景 3 个完全不需要改 gateway 代码（只改 control-server publish 行为），只 1 个（lifetime reset）需要新增一种 PubSub 消息类型。
