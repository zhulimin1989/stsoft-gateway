# 网关计费链路：现状 / 设计 / 实施 一站式文档

- **日期**：2026-05-09
- **作者**：g-veritas（与 Claude 协作）
- **状态**：评审中
- **范围**：把网关计费链路从"token 配额"升级到"amount_usd 全维度 + 钱包扣费 + 异常自愈"
- **跨仓库**：`tokenplatform-gateway` + `tokenplatform-control-server` + `tokenplatform-control-frontend`
- **强相关文档**：
  - `tokenplatform-gateway/docs/组织层级与主体边界设计_2026-05-08.md`（**单一真相源**：Tenant/Workspace/Key/EndUser/Platform 五个抽象的最终模型）
  - `tokenplatform-gateway/docs/amount_usd端到端分析_2026-05-08.md`

---

## 0. 文档导航

本文分三大部分，硬分层，互不混淆：

| Part | 职责 | 何时读 |
|---|---|---|
| **I 现状（事实）** | 今天网关代码 / Redis / Lua / KeyMeta 实际是什么样 | 想了解从哪开始 / 评估改动影响范围 |
| **II 设计（决策）** | 应该是什么样、为什么这么选 | 想了解到哪去 / 跨仓库设计对齐 |
| **III 实施（执行）** | 怎么从现状改到目标态、Phase 划分、代码、灰度、回滚 | 准备实施 / 评估工作量 / 落地排期 |

**按角色推荐路径**：
- 网关开发者：Part I §I.3-I.6 → Part III §III.3-III.4（V2 Lua）→ Part III §III.7（Phase 5 gateway 改动）
- 控制面开发者：Part I §I.2-I.3 → Part II §II.6（生命周期）→ Part III §III.5（reconcile）+ §III.7（Phase 5 server）
- 前端开发者：Part II §II.2（业务模型）→ Part III §III.7（Phase 5 frontend）
- 架构 reviewer：Part II 全文 + Part III §III.2（Phase 划分）+ §III.8（灰度回滚）
- 运维 / SRE：Part I §I.6 → Part III §III.6（manual rebuild）+ §III.8.3（监控埋点）
- 项目经理：Part III §III.2 + §III.9（工作量估算）

---

# Part I — 现状（事实）

> 本部分回答："**今天网关计费链路代码到底是怎么写的、Redis 里到底有什么、谁写谁读、有哪些已知隐患**"。**只讲事实**，不含设计提案。

## I.1 范围

聚焦网关计费链路涉及的：
1. Redis 数据全清单（配置层 / 通信层 / 运行时层 / 边缘层）
2. 网关计费链路代码地图（admission / routing / finalize / calc）
3. 当前 KeyMeta 字段 + Lua 接口契约
4. 已知现状隐患（不修复，仅描述）

## I.2 Redis 数据全清单（按写者归类）

### I.2.1 配置层（**control-server 单写、网关只读**）

| Key | 类型 | 内容 | 大小预估 | TTL |
|---|---|---|---|---|
| `gw:keymeta` | HASH | `{key_hash → KeyMeta JSON}` | ★ 大：百万级 field | 无 |
| `gw:tenants` | HASH | `{tenant_id → Tenant JSON}` | 中：千~万 | 无 |
| `gw:routes` | HASH | `{model_id → RouteConfig}` | 小：百级 | 无 |
| `gw:keypool` | HASH | `{provider:account:model → KeyPoolEntry}` | 中：千级 | 无 |
| `gw:providers` | HASH | `{provider_id → ProviderInfo}` | 小：十级 | 无 |
| `gw:model_catalog` | HASH | `{model_id → ModelEntry}` | 小：百级 | 无 |
| `gw:platform:config` | STRING | PlatformConfig JSON | 小 | 无 |
| `gw:security:policy` | STRING | SecurityPolicy JSON（撤销列表/IP 黑名单） | 小 | 无 |
| `gw:config:rev:{topology\|credential\|platform\|security}` | STRING | 单调递增 revision | 小 | 无 |

写入方：`tokenplatform-control-server/internal/publisher/redis_publisher.go`，全部 `SET ttl=0` 或 `HSET`（无 TTL）。

### I.2.2 通信层（PubSub）

| 通道 | 发送方 | 订阅方 | 用途 |
|---|---|---|---|
| `gw:config:update` | control-server | gateway | 配置变更（key_update / tenant_update / model_update / keypool_update / platform_update / full_reload） |
| `gw:security:update` | control-server | gateway | P0：紧急熔断 / IP 拉黑 / tenant_revoke |
| `gw:key_cooling:update` | **gateway**（见 §I.2.4） | gateway 跨节点 | 上游 key 短期降权同步 |

### I.2.3 运行时层（**网关 Lua 单写、控制面只读对账**）

| Key 模板 | 类型 | 操作 | TTL |
|---|---|---|---|
| `gw2:quota:{scope}:{id}:{metric}:{period_id}:pending` | STRING（int64） | INCRBY / DECRBY（Lua） | 31d 硬编码 |
| `gw2:quota:{scope}:{id}:{metric}:{period_id}:settled` | STRING | INCRBY（Lua） | 31d 硬编码 |
| `gw2:quota:{scope}:{id}:{metric}:{period_id}:last_event` | STRING | SET（Lua） | 31d |
| `gw2:budget:{scope}:{id}:{metric}:{period_id}:pending/settled` | STRING | INCRBY / DECRBY（采购侧） | 31d |
| `gw2:cc:{scope}:{id}:{metric}:count` | STRING | INCR / DECR | 无 / 大 TTL |
| `gw2:cc:{scope}:{id}:{metric}:lease:{holder_id}` | STRING | SET / DEL | lease_ttl（默认 120s） |
| `gw2:rl:{scope}:{id}:{metric}:{window}:{window_id}` | STRING | INCRBY | 60s 窗口 |
| `gw2:req:finalize:pending:{request_id}` | STRING | SET / DEL（finalize ledger） | 31d |
| `gw2:req:finalize:index` | HASH | HSET / HDEL | 无 |
| `gw2:req:finalized:{request_id}` | STRING | SET（幂等标记） | 31d |
| `gw2:idempotent:{tenant}:{key}:{method}:{path}:{idem_key}` | STRING | SET / GET / DEL | 24h |
| `gw2:abuse:ip_rpm:{ip}` | STRING | INCR | 60s |
| `gw2:tenant_bucket:{tenant_id}` | HASH | Lua 操作 token bucket | 24h |

### I.2.4 边缘层（网关写、需跨节点共享）

| Key | 类型 | 写者 | 读者 | TTL | 出处 |
|---|---|---|---|---|---|
| `gw:health:states:{scope}` | HASH | **gateway**（ScopedCB 熔断状态机）| gateway 跨节点 | 各 entry 自带 TTL | `cmd/gateway/wire_dispatch.go:137` |
| `gw:key_cooling:{key_id}` | STRING | **gateway**（KeyPoolState） | gateway 跨节点 | 由调用方 cooldown 决定 | `internal/runtime/keypool_state.go:67-88` |

**这一类容易被错归到配置层**：虽然 key 名以 `gw:` 开头（看起来像配置），但实际是 gateway 自己写、用 Redis + pub/sub 做"网关之间的弱一致协调"。读取时本地有缓存、远端 fallback。

## I.3 网关计费链路代码地图

### I.3.1 Admission 阶段（auth chain）

入口：`cmd/gateway/wire_auth.go`

按 chain 顺序：

| # | 维度 | 代码位置 | 说明 |
|---|---|---|---|
| 1 | key hash 存在 | `internal/auth/key_validator.go:39` | SHA256 hash 查 `gw:keymeta` |
| 2 | status (active/suspended/revoked) | `internal/auth/status_checker.go:17` | 看 KeyMeta.Status |
| 3 | 过期时间 ExpiresAt | `internal/auth/expiry_checker.go:22` | 看 KeyMeta.ExpiresAt |
| 4 | 模型白名单 AllowedModels | `internal/auth/model_permission.go:17` | 看 KeyMeta.AllowedModels |
| 5 | IP 白名单 (CIDR) | `internal/auth/ip_whitelist.go:20` | 看 KeyMeta.IPWhitelist |
| 6 | Guardrails (max_msg/max_tokens/tools/vision) | `internal/auth/guardrail_checker.go:17` | 看 KeyMeta.Guardrails |
| 7 | RPM/QPS 限速 | `internal/auth/rate_limit_policy_evaluator.go:26` | EVAL `luaCombinedRateLimit` |
| 8 | 并发 CC | `internal/auth/concurrency_policy_evaluator.go` | INCR + lease |
| 9 | Quota（token 容量 reserve-then-settle） | `internal/auth/quota_policy_evaluator.go:88`（EVAL）+ `quota_helpers.go:27`（Lua） | metric=token 时走此路径 |
| 10 | 平台级 RPM/CC | `wire_auth.go:49` | 全局限制 |

**当前 admission 已有 "amount_usd" 维度，但语义是分层处理的**：
- tenant 余额：gateway 在 `internal/auth/quota_policy_evaluator.go` 中按 `amount_usd + settle_only + scope=tenant` 做只读 admit/reject（`limit_value <= 0` 直接 402 `INSUFFICIENT_BALANCE`）
- key spend：gateway 通过 `gw:key_spend_state` 读取 runtime snapshot，按剩余额度做只读 reject / pass
- 真正的钱包扣减与 key spend 累计不在 gateway admission，也不在 gateway finalize，而是在 control-server 成功事件消费链路里做事后结算。

### I.3.2 Routing 阶段（plan 后查采购侧 budget）

入口：`internal/providerctl/combined_gate.go:95` `CombinedProviderGate.Check()`

```go
// 一次 Lua eval 同时检查：
//   - 采购侧 budget（amount_usd）：mode="budget"，pending+settled+incr ≤ limit
//   - provider RPM/TPM：mode="reserve"
//   - provider_account RPM/TPM
//   - model RPM/TPM
//   - upstream_key RPM/TPM
result, err := g.redis.Eval(ctx, luaCombinedProviderGate, nil, args...)
```

**为什么不放 admission**：采购侧 scope = `provider / provider_account / model`，admission 时路由 plan 还未选定（一个请求可能多个 candidate provider），scope_id 未知，必须 plan 后才能定。

### I.3.3 Finalize 阶段

入口：`internal/dispatch/finalizer.go`

- finalize Lua（`finalizer.go:12-100`）原子地：
  - quota settle/rollback：DECRBY pending、INCRBY settled
  - concurrency lease 释放
  - budget settle/rollback
- 幂等键 `gw2:req:finalized:{req_id}` 31d TTL 防重复 settle
- finalize ledger `gw2:req:finalize:pending:{req_id}` 持久化未结清请求

### I.3.4 Calc 阶段（cost / spend 计算）

`internal/response/event_builder.go:12-120` 的 `BuildUsageEvent` **仍然不计算金额**：
- `UsageEvent.Spend / InputCost / OutputCost` 字段定义仍在，但 gateway 侧当前依旧**不赋值**
- 网关继续发送 token 计数与 key spend snapshot（PromptTokens / CompletionTokens / TotalTokens / CacheHitTokens / CacheWriteTokens / CacheMissTokens / KeySpend*）
- **当前终态**：billing 消费 `gateway.usage_events` 的 UsageEvent v2 后，基于 tariff 表做 cost 计算、余额扣减和 key spend runtime state 更新。

### I.3.5 settle_only 模式当前行为

`settle_only` 的当前实现需要区分 **gateway 本地 finalize** 与 **系统整体扣账闭环**：
- gateway admission：`settle_only` 仍然是**只校验不 reserve**
- gateway finalize / janitor：对 `amount_usd` reservation 仍然**不做 settled 写入**，并显式过滤
- billing：成功请求的 UsageEvent v2 消费后，负责**事后扣减 tenant 余额**，并更新 **per-key spend runtime state**

因此：
- 如果问题表述是"gateway 本地 finalize 不结算 amount_usd"，这件事**仍然为真**
- 如果问题表述是"系统没有 settle_only 的真实扣账闭环"，这件事**已经不成立**

## I.4 当前 KeyMeta 字段（实际 struct）

`internal/model/keymeta.go:10-28` 的 KeyMeta：

```go
type KeyMeta struct {
    SchemaVersion     int               `json:"schema_version,omitempty"`
    KeyID             string            `json:"key_id"`
    WorkspaceID       string            `json:"workspace_id"`
    TenantID          string            `json:"tenant_id,omitempty"`
    AppID             string            `json:"app_id,omitempty"`
    KeyType           string            `json:"key_type,omitempty"`
    ParentKeyID       string            `json:"parent_key_id,omitempty"`
    PolicyIDs         []string          `json:"policy_ids,omitempty"`
    EntitlementID     string            `json:"entitlement_id,omitempty"`
    Status            string            `json:"status"`
    ExpiresAt         int64             `json:"expires_at"`
    IPWhitelist       []string          `json:"ip_whitelist"`
    AllowedModels     []string          `json:"allowed_models"`
    Policies          []EffectivePolicy `json:"policies,omitempty"`
    Guardrails        *GuardrailPolicy  `json:"guardrails,omitempty"`
    KeyHash           string            `json:"key_hash"`
    Alias             string            `json:"alias,omitempty"`
}
```

**当前不存在的字段**（任何引用这些的设计都是"目标态"不是"现状"）：
- ❌ `ModelPrices`（每模型 6 维 nano-USD/token 单价表）
- ❌ `WorkspaceAncestors`（祖先 workspace 列表）
- ❌ `BalanceLowWaterMicroUSD`（余额低水位线）
- ❌ `MaxCostPerCallMicroUSD`（单次最大成本）

KeyMeta 在 Redis 中的存储形态：`HSET gw:keymeta {key_hash} {JSON}`（一个 Hash 多 field），**不是** `gw:keymeta:{key_hash}` 独立 key。代码出处 `internal/auth/keymeta_store_redis.go:15/50`。

`Policies []EffectivePolicy` 当前已不再只有 token / rate / concurrency：
- control-server `internal/compiler/keymeta.go` 已会把 **tenant 余额** 编成 `amount_usd + settle_only + scope=tenant` policy
- 同时会把 **key spend_limit_usd** 编成 `amount_usd + settle_only + scope=key` policy
- gateway `internal/auth/quota_policy_evaluator.go` 也已识别这两类 amount_usd policy：tenant 余额按只读 reject/pass，key spend 结合 runtime state 判定

## I.5 当前 Lua 接口契约

### I.5.1 `luaQuotaReserve`（`internal/auth/quota_helpers.go:27-104`）

```
KEYS = [pending_1, settled_1, pending_2, settled_2, ...]   ← 2 KEYS per policy
ARGV[1] = quota_count
ARGV[2] = input_tokens (estimated)
ARGV[3] = max_tokens (requested or default reserve cap)
ARGV[4] = model_max_output
ARGV[5..] = [limit_value_1, mode_1, limit_value_2, mode_2, ...]   ← 2 ARGV per policy

返回：{status, capped_max, reserve_amount, quota_count, hard_quota_count,
       pending_after_1, settled_before_1, ...}
```

**TTL 处理**（`quota_helpers.go:90-94`）：

```lua
local ttl = 2678400   -- 31 天硬编码
for i = 1, quota_count do
    redis.call('INCRBY', policy[i].pending_key, reserve_amount)
    if redis.call('TTL', policy[i].pending_key) < 0 then
        redis.call('EXPIRE', policy[i].pending_key, ttl)
    end
    if redis.call('TTL', policy[i].settled_key) < 0 then
        redis.call('EXPIRE', policy[i].settled_key, ttl)
    end
    ...
end
```

**只在键无 TTL 时设置一次**，之后 INCRBY 不刷新。31 天后必死，不论 period_kind。

### I.5.2 finalize Lua（`internal/dispatch/finalizer.go:12-100`）

合并 quota settle + concurrency lease 释放 + budget settle，幂等键 `gw2:req:finalized:{req_id}` 31d。

## I.6 已知现状隐患

### I.6.1 `finalize_janitor` 用 `HGetAll` 扫 finalize index

代码：`internal/dispatch/finalize_janitor.go:72`

```go
index, err := j.redis.HGetAll(ctx, j.indexKey)  // gw2:req:finalize:index
```

| 场景 | index 大小 | HGetAll 影响 |
|---|---|---|
| 正常稳态 | < 1000 | 几 ms，可接受 |
| 网关短暂卡死后恢复 | 万级 | 几十 ms，可接受 |
| 集群级故障导致 finalize 大量积压 | 百万级 | **数秒阻塞 Redis 主线程，影响所有客户** |

**正常运行无害，但故障态会放大**。

### I.6.2 31d 硬编码 TTL 与 period_kind 不匹配

代码：`internal/auth/quota_helpers.go:90-94`

| period_kind | 业务期 | 31d TTL 命运 |
|---|---|---|
| `daily` | 1d | 远 < 31d，OK ✅ |
| `monthly` | ~30d | 临界（31 天月）⚠ |
| `yearly` | 365d | **每月静默重置** ❌ |
| `lifetime` | 永久 | **每月静默重置** ❌ |
| `contract` > 31d | 视合约 | **可能每月重置** ❌ |

INCRBY 不刷新 TTL（Redis 设计）；Lua 只在 TTL<0 时 EXPIRE 一次（首次创建时）。**热 key 与冷 key 同样 31 天必死**。

### I.6.3 settle_only 当前 finalize 无扣账

如 §I.3.5 所述，**gateway 自己** 仍不会在 finalize/janitor 阶段对 `amount_usd` 做 settled INCRBY。

但余额场景当前已经改成 **control-server 成功事件后事后扣账**，所以"系统没有 amount_usd settle_only 扣账实现"这一结论已经过时。

真正仍然存在的 gap 变成：如果目标是把 **tenant / workspace / key / platform** 统一收敛到 gateway 侧单次 Lua settle，那么这整段实现今天依然不存在。

### I.6.4 网关不算成本

如 §I.3.4，UsageEvent.Spend / InputCost / OutputCost 字段从不赋值。任何 gateway admission 阶段的"按余额钳 max_tokens"，或者想把 `amount_usd` 结算前移到 gateway，都仍需要先在网关引入定价表 + 计算逻辑。

## I.7 采购侧余额检查在哪（容易找错）

不在 admission，在 ProviderGate（`internal/providerctl/combined_gate.go:95`）。

```text
auth chain（admission）── 查用户侧 quota（key/workspace/tenant，metric=token）
       ↓
Planner.Plan(rc, catalog, keyPool)
       ↓
[AttemptPlan 列表，每个含 (provider_id, account_id, upstream_model, key_id)]
       ↓
对每个 plan 顺序尝试：
  ProviderGate.Check(plan, rc) ── 查采购侧 budget + RPM/TPM
       ↓
  失败 → 切下一个 plan（fallback）
  全失败 → 503 over_budget / 502 fallback_exhausted
       ↓
转发上游
       ↓
finalize：Lua 统一结算 token quota + procurement budget
  ├─ user 侧 token quota：pending → settled
  ├─ user 侧 amount_usd：gateway 不结算，走 control-server 成功事件后事后扣账
  └─ procurement 侧 budget：pending → settled
```

## I.8 现状一句话

网关计费链路当前已经不是"只有 token 配额 + 采购侧 budget"：
- gateway admission 已支持 `amount_usd` 的两类过渡语义（tenant balance read-only、key spend runtime read-only）
- billing 消费侧负责成功请求后的 **金额计算 + tenant 余额扣减 + key spend runtime state 更新**

但**仍有以下核心缺口**：
1. gateway 侧仍不产出金额字段（`UsageEvent.Spend / InputCost / OutputCost` 为空）
2. KeyMeta 仍没有单价表 / ancestor 链 / 余额低水位等 richer 金额治理字段
3. gateway 本地 finalize 仍不结算 `amount_usd`；当前系统采用的是 billing 消费 UsageEvent v2 后事后扣账路径，而不是统一 gateway Lua settle
4. 长 period（lifetime/yearly/long-contract）的 quota/budget 计数器仍有 **31 天 TTL 静默归零** 风险
5. `finalize_janitor` 在故障积压时仍会 `HGetAll` 扫全量 index，可能放大 Redis 风险
6. billing 当前 cost 计算仍主要是 **input/output 两维**，尚未真正落成文档目标里的 full amount_usd 多维计费

---

# Part II — 设计（决策）

> 本部分回答："**应该是什么样、为什么这么选**"。**只讲目标态**，不含 Phase / 不含具体代码。

## II.1 目标与范围

让网关具备"租户余额耗尽 → 拒绝调用 → 充值后恢复"的端到端能力，并把这条链路的真实金额持久化到控制面，使前端 `/balance` 页能显示真实数据。

**实现路径**：amount_usd 走统一 policy chain，单次 Lua eval 处理 N 级父链（key + workspace ancestors + tenant + platform + procurement）。

**非目标**：本文不解决多模态计费、不重构 quota 模块、不引入新的存储后端。

## II.2 业务模型

### II.2.1 三个抽象 + 一个横向 + 一个视角

按组织层级文档：

| 概念 | 角色 | 数量级 |
|---|---|---|
| Tenant | 商务边界（合同 / 账单 / KMS 隔离 / 合规） | 数百~万 |
| Workspace | 组织自由度（递归 ≤5 层，预算分配 / 权限 / 统计维度） | 千~十万 |
| Key | 调用凭证（IP 白名单 / 模型权限 / 限流） | 万~百万 |
| EndUser | 请求级标签（不入树、不挂 budget） | 单 Key 下百万 |
| Platform | 平台运营视角（subject_side） | 1 个 |

### II.2.2 钱包主体与限额配置

- **钱包主体 = Tenant**：唯一的"真钱"持有者；充值、扣费、对账都对 tenant_id
- **限额配置 = 任意层级 Workspace**：是计数器而非子钱包；`Σ active workspace caps within tenant ≤ tenant_balance`
- **Default workspace = 普通 root**：`is_default=TRUE, kind="root"`，policy 按需挂，没挂就是无限额（与组织层级文档一致）

### II.2.3 三个 subject_side 平行视角

```
user         ← 客户视角：这一笔花的是客户的钱（沿 key → ws ancestors → tenant 链）
procurement  ← 平台采购视角：这一笔对厂商付了多少（plan 后查 provider/account/model）
platform     ← 平台运营视角：保护性兜底 / 紧急熔断 / 合同上限
```

amount_usd policy 可挂在三个视角下任意 scope 上，**单笔请求 admission 时多视角 policy 同时命中**。

## II.3 数据架构

### II.3.1 缓存四桶分类

| 桶 | 特征 | 是否 L1 缓存 | 例子 |
|---|---|---|---|
| 1 配置类 | control publisher 单写、低频改、有 pub/sub | ✅ | KeyMeta、Tenant、Routes、KeyPool、Policies |
| 2 状态类 | 多 gateway 写、读写 1:1 | ❌ 必须 Lua 实时 | settled、pending、rpm/tpm 窗口、cc 计数 |
| 3 混合实体 | 静态部分 + 动态部分混合 | 拆分：静态进 1、动态进 2 | tenant 余额 = limit_value（桶 1）+ settled（桶 2） |
| 4 边缘协调 | gateway 写、跨节点弱一致 | 短 TTL + pub/sub | 熔断态、key cooling |

**反模式**：把动态值（balance、settled）烘焙进静态视图（KeyMeta） → fanout 量级失控。

**正模式**：静态/动态分开存储，通过 ID 引用关联。

### II.3.2 KeyMeta 的角色

KeyMeta 是 **per-key 静态视图**，应只持：
- 身份（key_id, tenant_id, workspace_id, ancestors）
- 静态约束（status, expires_at, ip_whitelist, allowed_models, guardrails）
- **指针**到独立可寻址的 policy/price 库

```
gw:keymeta {key_hash} = {
  ...身份 + 静态约束...,
  PolicyRefs: ["bal:t1", "ws:a:cap", "key:k1:cap", "platform:default"],
  ModelRefs:  ["gpt-5", "claude-4.6"]
}

gw:policy:{policy_id} = { LimitValue, PeriodKind, ControlSemantic, Scope, ... }
gw:model_price:{model_id} = { Input, Output, CacheRead, CacheWrite5m, CacheWrite1h, Reasoning }
```

**收益**：充值 / 调价 / 改 cap / 紧急熔断 不再需要重编 KeyMeta。fanout 从 N keys 降到 1 key。

### II.3.3 Fanout 行为按桶推论

| 业务事件 | 影响桶 | publish 次数 | 失效目标 |
|---|---|---|---|
| 创建 / 撤销 / 改归属 key | 桶 1（KeyMeta） | 1 | 单 KeyMeta entry |
| 改 IP 白名单 | 桶 1（KeyMeta） | 1 | 单 KeyMeta entry |
| **充值** | 桶 3 静态部分 → 桶 1（Policy 库） | 1 | 单 policy entry |
| **调价** | 桶 3 静态部分 → 桶 1（ModelPrice 库） | 1 | 单 model_price entry |
| **改 workspace cap** | 桶 1（Policy 库） | 1 | 单 policy entry |
| **平台兜底改 / 紧急熔断** | 桶 1（Policy 库） | 1 | 单 policy entry（**关键**：blast radius 不再是全平台 keys） |
| 调用（settle） | 桶 2（计数器） | 0（无 publish；网关 Lua 自己原子写）| — |

### II.3.4 Redis 集群约束

桶 2 计数器要在单 Lua eval 内做 N 级父链原子操作，集群下要求所有 KEYS 同 slot：

```
gw2:quota:{tenant_id}:bal:settled:{period}        ← hash tag {tenant_id}
gw2:quota:{tenant_id}:ws:a:cap:settled:{period}
gw2:quota:{tenant_id}:ws:root:cap:settled:{period}
gw2:quota:{tenant_id}:key:k1:cap:settled:{period}
```

跨 tenant 的 platform 级 policy 用 hash tag `{platform}`，单独走一次 Lua eval。

## II.4 单价与 Token 类型

### II.4.1 7 个核心 token 维度

| Token 类型 | 来源 | 计费规则 |
|---|---|---|
| `input_tokens`（不含 cache） | provider | × InputPrice |
| `output_tokens` | provider | × OutputPrice |
| `cache_hit_tokens` | provider | × CacheReadPrice（典型 input × 0.1） |
| `cache_write_5m_tokens` | Anthropic | × CacheWrite5mPrice（典型 input × 1.25） |
| `cache_write_1h_tokens` | Anthropic | × CacheWrite1hPrice（典型 input × 2.0） |
| `cache_miss_tokens` | provider | 与 input 同价（已含 input） |
| `reasoning_tokens` | OpenAI o-series / Gemini | × ReasoningPrice（通常 = output） |

多模态 token（audio_input/output、image_input、video_input）先预留字段、Phase 1 不实现。

### II.4.2 单位约定

| 用途 | 类型 | 单位 |
|---|---|---|
| 余额、限额、单次 cost、累计消耗 | `int64` | **micro-USD**（10⁻⁶ USD） |
| 单价（per token） | `int64` | **nano-USD**（10⁻⁹ USD） per token |
| DB 列 | `BIGINT` | 同 |
| 对前端 JSON | `string` | "0.001234" USD（避开 JS 53-bit 精度坑） |

最便宜模型（Gemini Flash $0.075/1M = 75 nano-USD/token）用 nano-USD 整数干净。计算公式：

```
cost_micro_usd = round_half_up(tokens × price_nano_usd_per_token / 1000)
```

### II.4.3 实际成本计算公式

```
real_cost_micro_usd = round_half_up(
    input_tokens          × InputPrice           +
    cache_hit_tokens      × CacheReadPrice       +
    cache_write_5m_tokens × CacheWrite5mPrice    +
    cache_write_1h_tokens × CacheWrite1hPrice    +
    output_tokens         × OutputPrice          +
    reasoning_tokens      × ReasoningPrice
) / 1000
```

### II.4.4 单价数据下发路径

通过 `gw:model_price:{model_id}` 库（桶 1）。control-server 维护、KeyMeta.ModelRefs 指向。调价 → 改单 key → 1 条 publish 全平台失效。

## II.5 计费语义

### II.5.1 settle_only vs hard_cutoff

| 语义 | Admission | Settle |
|---|---|---|
| `hard_cutoff`（reserve-then-settle） | 检 `pending+settled+est ≤ limit`；若过则 INCRBY pending est | gateway finalize：DECRBY pending est；INCRBY settled actual |
| `settle_only`（推荐 tenant 余额用） | 仅检 `settled + est_max_safe ≤ limit`，不写 | 当前实现：gateway finalize 不结算；control-server 成功事件消费后按实际金额事后扣账 |

### II.5.2 各 amount_usd policy 的语义选择

| Policy | 推荐控制语义 | 理由 |
|---|---|---|
| **Tenant 余额** scope=tenant | `settle_only` | 真钱、limit_value 来自外部充值；reserve 估值不准（cache 让真实成本可低至上界 1/10）；行业惯例（Anthropic Console、OpenAI Usage 均 post-settle） |
| **Workspace 限额** scope=workspace（任意层级） | `hard_cutoff` | 配置值；估算可控；与既有 token quota 同构 |
| **Key 单 key 限额** scope=key | `hard_cutoff` | 同上 |
| **Platform 兜底** subject_side=platform | `hard_cutoff` | 紧急熔断硬上限 |
| **Procurement 上游合同** subject_side=procurement | `hard_cutoff` | 合同硬上限 |

### II.5.3 三道护栏（settle_only 配套）

settle_only 没有 reserve，并发可能轻微透支。三道护栏把最坏透支钉死：

#### 护栏 1：低水位线 low_water_mark
- 默认 $0.50（500_000 micro-USD）
- balance < low_water → 拒绝 `INSUFFICIENT_BALANCE`
- 配置位置：PlatformConfig 全局 + KeyMeta tenant 级覆盖

#### 护栏 2：动态降 CC
```
effective_cc = min(configured_cc, balance_micro_usd / max_cost_per_call_micro_usd)
```
- balance=$1, max_cost=$0.10 → effective_cc 自动降到 10
- balance ≤ low_water → effective_cc=0
- **数学等价于 reserve 的并发保护**：worst_overdraft ≤ effective_cc × max_cost ≤ balance

#### 护栏 3：max_tokens 强制下钳
- 复用现 `guardrail_checker.go:MaxMaxTokens`
- 余额接近临界时 `max_tokens ← (balance - safety) / output_price`
- 防止"剩 $0.10 用 max_tokens=8192 触发 $0.50 扣款"

### II.5.4 最坏透支推导

```
worst_overdraft 
  = effective_cc × max_cost_per_call
  ≤ (balance / max_cost_per_call) × max_cost_per_call
  = balance
  ≤ low_water_mark
  = $0.50
```

## II.6 数据生命周期与恢复

> 当前代码 31d 硬编码 TTL bug 见 §I.6.2。本节讲目标态。

### II.6.1 period_kind 感知 TTL

按 EffectivePolicy.PeriodKind 选 TTL：

| period_kind | TTL（秒） | 等效 |
|---|---|---|
| `daily` | 604800 | 7 天 grace |
| `monthly` | 3888000 | 45 天（覆盖最长月 + 半月 grace） |
| `yearly` | 34560000 | 400 天 |
| `lifetime` | -1 | **PERSIST** |
| `contract`（已知 end） | (end - now) + 30d | 合约结束 + 30 天 |
| `contract`（未知 end） | -1 | PERSIST |
| 默认 | 3888000 | 45 天 |

**这是治根方案**——从 TTL 设置阶段消除"TTL < 业务期"错配。

### II.6.2 lazy on-miss + ledger_sum 镜像 CAS 恢复

§II.6.1 解决 TTL 触发的过期，但 Redis 自身仍可能丢数据（FLUSHDB、未持久化重启、内存淘汰）。需要从 DB 反向恢复。

**核心思想**：control-server 把 DB ledger SUM 镜像到 Redis 一个独立 key；gateway 在检测到 settled 缺失时**就近读镜像 + 原地 CAS 修复**——同一笔请求修好，无 503。

#### 数据流

```
[Server: reconcile job, 每 5 min]
  for each active long-period policy:
    db_sum = SUM usage_ledgers
             WHERE policy_id=? AND period_id=?
             AND   settled_at < now() - 10min   ← Kafka lag 处理
    SET gw:ledger_sum:{policy_id}:{period_id} = db_sum

[Gateway admission Lua]
  if EXISTS settled_key == 0 then
      if 该 period 应有数据（period_id < now - safety_window）then
          ledger_sum = GET gw:ledger_sum:{...}
          if ledger_sum == nil then
              return LEDGER_SUM_UNAVAILABLE   ← fail-closed
          end
          # CAS 合并：用差值不覆盖
          current = GET settled_key (可能 0 或被并发 INCRBY 过)
          missing = ledger_sum - current
          if missing > 0 then INCRBY settled_key missing end
      else
          settled = 0   ← 新周期合法
      end
  end
```

#### CAS 合并的并发正确性

不用 `SET = ledger_sum`（会覆盖并发 INCRBY），用 INCRBY 差值：

```
T0  settled_key 不存在
T1  请求 A INCRBY 50_000 → settled = 50_000  (in-flight)
T2  恢复 Lua：current = 50_000, ledger_sum = 30_000_000
              missing = 30_000_000 - 50_000 = 29_950_000
              INCRBY 29_950_000 → settled = 30_000_000 ✓
T3  请求 B INCRBY 30_000 → settled = 30_030_000 ✓ 不丢
```

INCRBY 原子且天然幂等，**不需要 SETNX 锁**。

#### 为什么不让网关直查 DB

| 维度 | 网关直查 DB | 预计算镜像 + 网关原地 CAS |
|---|---|---|
| 网关连接拓扑 | 多一套 DB 连接池；每实例 5-20 连接 | 仅访问 Redis（不变） |
| Schema 耦合 | 网关需懂 usage_ledgers schema | Redis 只读一个 int64 |
| Kafka lag 感知 | 网关需要订阅 lag 信号 | server 内部处理 cutoff |
| 故障域 | Redis + DB 双故障域 | 仅依赖 Redis |
| 复用 | 网关重建一套 ledger 算法 | 复用 server 现有 ledger 读取 |

正确分工：**server 算正确值（ledger_sum 镜像），gateway 应用值（CAS 修复）**，通过 Redis 一个独立 key 解耦。

### II.6.3 reconcile 双职责（写镜像 + 漂移观测）

同一个 reconcile job 一举两得：

```
[Server reconcile job, 每 5-15 min]
  for each active policy:
    db_sum = SUM ledger WHERE settled_at < now - 10min
    
    # 任务 1：写镜像（§II.6.2 用）
    SET gw:ledger_sum:{policy}:{period} = db_sum
    
    # 任务 2：观测漂移
    redis_settled = GET gw:quota:{policy}:settled:{period}
    diff = redis_settled - db_sum
    metrics.Record(policy, diff)
    if abs(diff) > threshold(policy):
        alert(policy, diff, redis_settled, db_sum)
```

**告警阈值**：amount_usd + scope=tenant（钱包）→ $1；scope=workspace/key → $5；token 计数 → 1000 tokens。

reconcile **不写 settled**——观测和镜像维护职责清晰分离。

### II.6.4 灾难恢复（manual rebuild）

灾难场景（Redis FLUSHDB / 整片不可用）由运维触发：

```
POST /admin/billing/rebuild-redis
  ↓
分布式锁 + 检查 Kafka lag < 阈值
  ↓
按 policy 强同步 SET gw:ledger_sum:{policy}:{period} = db_sum
                SET gw:quota:{policy}:settled:{period} = db_sum  (dry_run=false)
                按 period_kind 应用 TTL/PERSIST
  ↓
释放锁
```

**何时用**：Redis 整体故障后冷启动、reconcile 持续告警确认是 Redis 异常、测试环境造数据后清理。

**何时不用**：周期跑（与并发 INCRBY 冲突）、单 policy 微小漂移（让 reconcile 告警 + 人工分析）。

### II.6.5 四道防线总览

```
治根：§II.6.1 period_kind TTL          ──┐
                                          ├─→ 正常路径 99.99% 不丢
观测+镜像：§II.6.3 reconcile             ──┘   

恢复：§II.6.2 lazy on-miss CAS           ──→ Redis 异常丢失自愈

急救：§II.6.4 manual rebuild             ──→ 双重故障 / 大火应急
```

## II.7 一致性策略

### II.7.1 6 种状态变更的多键一致性

| # | 场景 | DB 写 | Redis 写 | 一致性方式 |
|---|---|---|---|---|
| 1 | 租户充值 | UPDATE customer_balances + INSERT customer_order_records | SET gw:policy:bal:{t}.limit_value（**仅 1 key**） | DB 先写 → publish → 网关 LRU 失效；reconcile 兜底 |
| 2 | 设/改 workspace 限额 | UPSERT control_capabilities（事务内 FOR UPDATE 校验 Σ ≤ tenant_balance）| SET gw:policy:ws:{w}.limit_value | 同上 |
| 3 | 网关 settle（amount_usd policies 命中 N 条） | 无（异步） | 单 Lua eval 原子 INCRBY settled N 条 + 必要时 DECRBY pending | 单 Lua（多键原子） |
| 4 | Server 消费 Kafka usage event 落 DB | DB tx：INSERT 三件 ledgers + UPDATE customer_balances | 不回写（网关 Lua 已扣 settled） | 单 DB tx；req_id 唯一约束去重 |
| 5 | Period rollover | 周期归档 job | period_id 切换天然新 key 从 0 起，旧 key TTL 自动失效 | 无显式同步 |
| 6 | 紧急熔断（Platform 兜底） | UPSERT control_capabilities（subject_side=platform）| SET gw:policy:platform:emergency.limit_value=0 | 同 #2 |

### II.7.2 关键不变量

- **DB 是真账本**，永远比 Redis 慢但准
- **Redis 是缓存**，可能比 DB 少（Redis 故障期未及落库），不可能多
- **充值流向**：DB 先写 customer_balances → server 写 gw:policy:bal:{t} → publish 失效本地 LRU
- **扣费流向**：网关 Lua 先扣 settled → Kafka event → server 异步落 DB ledgers + customer_balances
- **Reconcile job**：周期对比 Redis 累计 vs DB ledger 累计，超阈值告警，**不自动修正**

### II.7.3 故障场景

| 场景 | 行为 | 恢复 |
|---|---|---|
| Redis 故障 → 恢复 | 网关请求全失败 | Redis 重启后从 DB rebuild Redis |
| Kafka 重投 event | usage_ledgers req_id 唯一约束阻止重复 | DB 层去重 |
| 网关 crash 在 settle 之前 | 余额未扣，但请求其实已发上游 | 上游响应丢失 = 用户免费一次；监控告警，运维补账 |
| Server 写 DB 失败但 Redis 已扣 | 短期 Redis settled > DB ledger 累计 | Kafka 消费器 retry；最终一致 |
| 充值后 KeyMeta/Policy 重编失败 | Redis 持旧 limit | reconcile 周期 SET = 从 DB 重算，告警运维 |
| Redis settled 异常丢失 | next 请求触发 lazy on-miss CAS（§II.6.2） | 同一笔请求自愈，0 延迟 |
| settled + ledger_sum 双重故障 | Lua 返 LEDGER_SUM_UNAVAILABLE → 503 | 异步触发 server 立即 reconcile，重试即恢复 |

## II.8 风险与待解问题

| 风险 | 缓解 |
|---|---|
| 单价表与 provider 实际定价偏差 | 上线前对每个 model 做"已知 prompt → 已知 cost"对账测试 |
| 多模态调用计费偏差 | Phase 1 文本模型为主；多模态 fallback 到 input/output 单价，UI 标注"实验性计费" |
| reasoning_tokens 估算 vs 真实 | max_output × 经验系数兜底；监控 reasoning_tokens / output_tokens 比例 |
| 充值后 KeyMeta fanout 延迟 | publish invalidate 立即生效；P99 < 1s；超阈值告警 |
| Platform-level policy 误用 | 运营手册 + UI 二次确认 |
| settle_only 与 hard_cutoff 在并发下表现差异 | 单测覆盖；线上 tenant 余额走 settle_only，限额走 hard_cutoff |

### 待解问题

- [ ] model_tariffs 多档费率种子数据来源（运营提供首批支持模型清单）
- [ ] 充值汇率（USD ↔ CNY）由谁定（前端硬编码 vs 后端配置）
- [ ] reconcile job 频率（5min？1h？）
- [ ] Phase 1 e2e 验证是否需要临时 admin "重编 KeyMeta / 重写 ledger_sum" endpoint
- [ ] platform-level policy 误用防护：UI 二次确认 vs 多人审批
- [ ] amount_usd 单元统一为 USD（与现 customer_balances 默认 CNY 冲突）

## II.9 一句话设计总结

**网关计费链路目标态**：tenant 是钱包主体，amount_usd 走统一 policy chain（user / procurement / platform 三视角），单次 Lua eval 处理 N 级父链。tenant 级 settle_only + 三道护栏，workspace 及以下用 hard_cutoff。KeyMeta 拆为静态视图 + 独立 policy 库 + 独立 model_price 库，把高频变更的 fanout 量级从 N keys 降到 1 key。数据生命周期靠 period_kind 感知 TTL（lifetime PERSIST）+ lazy on-miss CAS 自愈 + reconcile 兜底 + manual rebuild 急救四道防线。

---

# Part III — 实施（执行）

> 本部分回答："**怎么从现状改到目标态、按什么次序、改哪些文件、怎么测、怎么灰度、怎么回滚**"。

## III.1 总览

这份实施分期里有一部分目标，**在当前代码里已经先行落地**，因此这里需要按"已完成 / 未完成"重新看：

**当前代码已完成的核心动作**：
- control-server 已把 tenant balance 编进 KeyMeta 的 `amount_usd + settle_only + scope=tenant` policy
- control-server 已把 key `spend_limit_usd` 编进 KeyMeta，并维护 `gw:key_spend_state` runtime snapshot
- control-server 已在成功请求事件消费后执行 **金额计算 + `customer_balances` 扣减 + `api_key_spend_states` 更新**
- `customer_balances` tenant 主键迁移、`model_tariffs`、`supplier_costs`、`api_key_spend_states` 等基础 schema 已存在

**当前仍未完成、文档判断依然有效的动作**：

| 改动 | 涉及仓库 | 当前状态 |
|---|---|---|
| period_kind 感知 TTL（修 31d 硬编码 bug） | gateway | **未完成** |
| ledger_sum 镜像 + lazy on-miss CAS 恢复 | gateway + control-server | **未完成** |
| reconcile job（写镜像 + 漂移观测） | control-server | **未完成** |
| manual rebuild endpoint | control-server | **未完成** |
| KeyMeta 加 ModelPrices/WorkspaceAncestors/BalanceLowWater/MaxCostPerCall 字段 | gateway model + control-server compiler | **未完成** |
| 三道护栏（low_water + 动态降 CC + max_tokens 钳制） | gateway | **未完成** |
| 网关 cost 计算（UsageEvent.Spend 真赋值） | gateway | **未完成** |
| 前端 `/balance` 接真接口 + workspace cap UI | frontend | **未完成** |

**表述已过时的动作**：
- "amount_usd settle_only 真在 finalize 扣 settled"：当前系统已经选择 **control-server 事后扣账** 路径，不应再把它简单表述成 gateway finalize 的必做项
- "customer_balances schema 改 tenant_id 主键"：该迁移已经完成

## III.2 Phase 划分（按风险递增 + 必要性递减）

### Phase 1（必做 · 治根）：period_kind 感知 TTL

**目标**：消除"长 period 计数器每 31 天静默归零" bug。

**改 1 个 Lua + 1 个 evaluator + 加 EffectivePolicy 字段**。不引入新业务能力，纯 bug 修复。**没有这步任何长 period 配额都不可信**。

### Phase 2（必做 · 自愈）：ledger_sum 镜像 + lazy on-miss CAS

**目标**：Redis 自身丢数据时自愈；不需要等 server / 不需要 503 重试。

依赖 Phase 1（period_kind TTL 决定恢复后是否 PERSIST）。

### Phase 3（应做 · 观测）：reconcile 漂移监控 + 告警

**目标**：把 Redis ↔ DB ledger 的偏差变可见、可告警。**Phase 2 的镜像写入正好是 reconcile 的副产品**——一个 job 两职责。

### Phase 4（应有 · 急救）：manual rebuild endpoint

**目标**：Redis 整体故障 / 灾难场景的运维抓手。上线后**演练一次**，平时不用。

### Phase 5（业务闭环）：tenant 余额扣费

**目标**：系统能拦截零余额、能正确扣费；前端 `/balance` 接真接口。

包含：
- 已落地部分：tenant/key `amount_usd` policy 编译、control-server 成功事件后事后扣账、key spend runtime state 发布
- 待补部分：三道护栏、gateway 侧金额回算、单价表下发优化、KeyMeta richer 字段扩展、前端适配收尾

**前置依赖**：Phase 1 + Phase 2 + Phase 3（这三步是基础设施，没它们 Phase 5 上线即翻车）。

## III.3 Phase 1：period_kind 感知 TTL

### III.3.1 接口契约变化（**破坏性**）

⚠ **当前 luaQuotaReserve 接口**（参 §I.5.1）：
- KEYS = 2N（pending, settled）
- ARGV = 4 + 2N（quota_count, input_tokens, max_tokens, model_max, [limit, mode] × N）

**Phase 1 之后**（仅 TTL 修复，不含 ledger_sum）：
- KEYS = 2N（不变）
- ARGV = **5 + 4N**（多了 now_unix、per-policy 多了 period_kind / contract_end_unix）

**若一并完成 Phase 2（推荐）**：
- KEYS = **3N**（多了 ledger_sum_key）
- ARGV = **5 + 5N**（per-policy 多了 period_start_unix）

调用方 `quota_policy_evaluator.go:88` 的 buildArgs 必须同步换。**旧 Lua 与新 Lua 不可互调**。

### III.3.2 改动文件清单

```
gateway:
- internal/auth/quota_helpers.go
    luaQuotaReserveV2 = `<完整脚本见 §III.4.2>`
    保留 luaQuotaReserve 旧版本一段时间，灰度切换
- internal/auth/quota_policy_evaluator.go
    buildArgs 改新 ARGV layout
    通过 platform config 开关 useV2Lua
- internal/model/policy.go
    EffectivePolicy.Meta 加 ContractEndAt int64 字段（已有则 reuse）
    PolicyResolver 计算 period_id 时同时填 PeriodStartUnix（Phase 2 用）

control-server:
- internal/policy/types.go
    Draft.Meta.ContractEndAt 字段（policy create/update 时校验）
- internal/compiler/effective_policy.go
    编译 EffectivePolicy 时写入 ContractEndAt（已有 contract_end_at 列就 join 出来）
```

### III.3.3 单测

```go
// gateway/internal/auth/quota_helpers_test.go (新增)
func TestQuotaReserveV2_TTLByPeriodKind(t *testing.T) {
    cases := []struct {
        name        string
        periodKind  string
        contractEnd int64
        wantTTL     time.Duration  // -1 = PERSIST
    }{
        {"daily",          "daily",    0,  7 * 24 * time.Hour},
        {"monthly",        "monthly",  0,  45 * 24 * time.Hour},
        {"yearly",         "yearly",   0,  400 * 24 * time.Hour},
        {"lifetime",       "lifetime", 0,  -1},
        {"contract_known", "contract",
                           time.Now().Add(180*24*time.Hour).Unix(),
                           (180 + 30) * 24 * time.Hour},
        {"contract_unknown","contract",0,  -1},
    }
    // ...
}

func TestQuotaReserveV2_LifetimePersist(t *testing.T) {
    // lifetime policy, INCRBY 30_000_000
    // 时钟前进 32 天
    // assert: settled 仍 = 30_000_000（PERSIST 生效）
    // 对比：旧版 luaQuotaReserve 同样场景 settled 归 0
}
```

### III.3.4 灰度

`PlatformConfig.use_quota_v2_lua` bool 默认 false。
- T0：上线代码，开关 false，行为与现网完全一致
- T1：开 1 个测试 tenant 验证 1 周
- T2：开 10% tenant 灰度
- T3：全量

### III.3.5 Phase 1 完成判定

- [ ] mini-redis 单测覆盖 6 种 period_kind TTL 行为
- [ ] e2e：lifetime policy 计数器 32 天后仍存活
- [ ] 灰度全量后 1 周无 quota 相关回归

## III.4 Phase 2：ledger_sum 镜像 + lazy on-miss CAS

### III.4.1 现状

§I.6 已点明：Redis settled 一旦异常丢失，下次读到 0，无任何恢复路径。

### III.4.2 完整 Lua 设计

```lua
-- luaQuotaReserveV2: period_kind aware TTL + lazy on-miss CAS recovery
-- KEYS layout (3 per policy):
--   KEYS[3i-2] = pending_key
--   KEYS[3i-1] = settled_key
--   KEYS[3i  ] = ledger_sum_key
-- ARGV layout (5 fixed + 5 per policy):
--   ARGV[1] = quota_count
--   ARGV[2] = input_tokens
--   ARGV[3] = max_tokens
--   ARGV[4] = model_max
--   ARGV[5] = now_unix
--   per policy:
--     ARGV[5 + 5i - 4] = limit_value
--     ARGV[5 + 5i - 3] = mode
--     ARGV[5 + 5i - 2] = period_kind
--     ARGV[5 + 5i - 1] = contract_end_unix
--     ARGV[5 + 5i    ] = period_start_unix
--
-- Returns:
--   {1,  capped_max, reserve_amount, quota_count, hard_quota_count, ...flags}  ← OK
--   {0,  0, 0, quota_count, hard_quota_count, ...}                              ← REJECTED
--   {-1, 0, 0, quota_count, 0, 'LEDGER_SUM_UNAVAILABLE',
--        policy_index, settled_key, ledger_sum_key}                             ← FATAL

local quota_count   = tonumber(ARGV[1])
local input_tokens  = tonumber(ARGV[2])
local max_tokens    = tonumber(ARGV[3])
local model_max     = tonumber(ARGV[4])
local now_unix      = tonumber(ARGV[5])

local function chooseTTL(period_kind, contract_end_unix)
    if period_kind == 'daily'   then return 86400 * 7   end
    if period_kind == 'monthly' then return 86400 * 45  end
    if period_kind == 'yearly'  then return 86400 * 400 end
    if period_kind == 'lifetime' then return -1 end
    if period_kind == 'contract' then
        if contract_end_unix > 0 then
            local ttl = (contract_end_unix - now_unix) + 86400 * 30
            if ttl < 0 then return 86400 * 7 end
            return ttl
        end
        return -1
    end
    return 86400 * 45
end

local function applyTTL(key, ttl)
    if ttl == -1 then
        redis.call('PERSIST', key)
    elseif redis.call('TTL', key) < 0 then
        redis.call('EXPIRE', key, ttl)
    end
end

-- Recover settled if missing, using ledger_sum mirror.
-- Returns: 'normal' | 'normal_zero' | 'recovered' | 'unavailable'
local function recoverSettledIfNeeded(settled_key, ledger_sum_key, period_start_unix, period_kind)
    if redis.call('EXISTS', settled_key) == 1 then return 'normal' end

    local safety_window = 60  -- 1min grace
    local should_have = false

    if period_kind == 'lifetime' then
        local ls = redis.call('GET', ledger_sum_key)
        if ls and tonumber(ls) > 0 then should_have = true end
    else
        if now_unix > period_start_unix + safety_window then
            should_have = true
        end
    end

    if not should_have then return 'normal_zero' end

    local ledger_sum = redis.call('GET', ledger_sum_key)
    if not ledger_sum then return 'unavailable' end

    -- CAS merge：用差值合并，幂等 + 不覆盖并发
    local current = tonumber(redis.call('GET', settled_key) or '0')
    local missing = tonumber(ledger_sum) - current
    if missing > 0 then
        redis.call('INCRBY', settled_key, missing)
    end
    return 'recovered'
end

local policy = {}
local hard_quota_count = 0
local min_affordable = nil
local recovery_flags = {}

for i = 1, quota_count do
    local key_offset = (i - 1) * 3
    local arg_offset = 5 + (i - 1) * 5

    local pending_key       = KEYS[key_offset + 1]
    local settled_key       = KEYS[key_offset + 2]
    local ledger_sum_key    = KEYS[key_offset + 3]

    local quota_total       = tonumber(ARGV[arg_offset + 1])
    local mode              = tostring(ARGV[arg_offset + 2] or 'hard_reject')
    local period_kind       = tostring(ARGV[arg_offset + 3] or 'monthly')
    local contract_end_unix = tonumber(ARGV[arg_offset + 4] or '0')
    local period_start_unix = tonumber(ARGV[arg_offset + 5] or '0')

    local recover_status = recoverSettledIfNeeded(
        settled_key, ledger_sum_key, period_start_unix, period_kind
    )
    if recover_status == 'unavailable' then
        return {-1, 0, 0, quota_count, 0,
                'LEDGER_SUM_UNAVAILABLE', i, settled_key, ledger_sum_key}
    end
    recovery_flags[i] = recover_status

    local pending = tonumber(redis.call('GET', pending_key) or '0')
    local settled = tonumber(redis.call('GET', settled_key) or '0')
    local remaining = quota_total - pending - settled

    policy[i] = {
        pending_key = pending_key,
        settled_key = settled_key,
        ledger_sum_key = ledger_sum_key,
        pending = pending,
        settled = settled,
        remaining = remaining,
        mode = mode,
        period_kind = period_kind,
        contract_end_unix = contract_end_unix,
        quota_total = quota_total
    }

    if mode == 'hard_reject' or mode == 'block' or mode == '' then
        hard_quota_count = hard_quota_count + 1
        if input_tokens > remaining then
            local out = {0, 0, 0, quota_count, hard_quota_count}
            for j = 1, quota_count do
                table.insert(out, policy[j].pending)
                table.insert(out, policy[j].settled)
            end
            return out
        end
        local affordable = remaining - input_tokens
        if min_affordable == nil or affordable < min_affordable then
            min_affordable = affordable
        end
    end
    -- mode == 'settle_only' 不做 admission 限制
end

local capped_max = max_tokens
if model_max > 0 and capped_max > model_max then capped_max = model_max end
if min_affordable ~= nil and capped_max > min_affordable then capped_max = min_affordable end
if capped_max < 1 then capped_max = 1 end
local reserve_amount = input_tokens + capped_max

local out = {1, capped_max, reserve_amount, quota_count, hard_quota_count}
for i = 1, quota_count do
    local p = policy[i]
    if p.mode ~= 'settle_only' then
        redis.call('INCRBY', p.pending_key, reserve_amount)
    end

    local ttl = chooseTTL(p.period_kind, p.contract_end_unix)
    applyTTL(p.pending_key, ttl)
    applyTTL(p.settled_key, ttl)
    applyTTL(p.ledger_sum_key, ttl)

    table.insert(out, p.pending + (p.mode == 'settle_only' and 0 or reserve_amount))
    table.insert(out, p.settled)
end

for i = 1, quota_count do
    table.insert(out, recovery_flags[i] or 'normal')
end

return out
```

### III.4.3 行为矩阵（必须断言）

| # | settled 状态 | ledger_sum 状态 | period_kind | period 时长 | 期望行为 |
|---|---|---|---|---|---|
| 1 | 存在 | 任意 | 任意 | 任意 | 走原有逻辑，仅 TTL 按 period_kind 设置 |
| 2 | 不存在（新周期） | 不存在或 0 | daily/monthly | now < period_start + 1min | settled = 0，正常通过 |
| 3 | 不存在 | 存在非零 | lifetime | — | CAS INCRBY 恢复，settled = ledger_sum |
| 4 | 不存在 | 存在非零 | yearly/contract | now > period_start | 同 3 |
| 5 | 不存在 + 并发 INCRBY | 存在非零 | lifetime | — | CAS 用差值合并，最终 = ledger_sum + 并发量，不丢不重 |
| 6 | 不存在 | **不存在** | lifetime/yearly | now > period_start + 1min | 返回 -1 / `LEDGER_SUM_UNAVAILABLE` |
| 7 | 不存在 | 不存在 | lifetime | period_start_unix=0 + ledger_sum 也 0 | settled=0（视作合法新 lifetime），正常通过 |

### III.4.4 调用方改动

```go
// gateway: internal/auth/quota_policy_evaluator.go
func (e *QuotaEvaluator) buildArgs(policies []EffectivePolicy, rc *RequestContext) ([]string, []any) {
    keys := make([]string, 0, len(policies)*3)
    argv := []any{
        len(policies),
        estimateInputTokens(rc),
        rc.MaxTokens,
        rc.ModelMaxOutput,
        time.Now().Unix(),
    }
    for _, p := range policies {
        keys = append(keys,
            p.RuntimeKeys.PendingKey,
            p.RuntimeKeys.SettledKey,
            p.RuntimeKeys.LedgerSumKey,
        )
        argv = append(argv,
            p.LimitValue,
            string(p.Mode),
            string(p.PeriodKind),
            p.Meta.ContractEndAt,
            p.Meta.PeriodStartUnix,
        )
    }
    return keys, argv
}

// 解析返回值
result := raw.([]any)
status := toInt(result[0])
switch status {
case 1: // OK
    quotaCount := toInt(result[3])
    flagsOffset := 5 + quotaCount*2
    for i := 0; i < quotaCount; i++ {
        flag := toString(result[flagsOffset+i])
        if flag == "recovered" {
            metrics.RecoveryTriggered.WithLabelValues(policies[i].PolicyID).Inc()
        }
    }
case 0:
    return ErrQuotaExceeded
case -1: // LEDGER_SUM_UNAVAILABLE
    policyIdx := toInt(result[6])
    e.eventBus.PublishLedgerSumMissing(LedgerSumMissingEvent{
        PolicyID:     policies[policyIdx-1].PolicyID,
        SettledKey:   toString(result[7]),
        LedgerSumKey: toString(result[8]),
    })
    return ErrLedgerSumUnavailable  // → HTTP 503
}
```

### III.4.5 改动文件清单

```
gateway:
- internal/auth/quota_helpers.go: 新 luaQuotaReserveV2
- internal/auth/quota_policy_evaluator.go: buildArgs 新 layout + 错误处理
- internal/auth/errors.go: ErrLedgerSumUnavailable
- internal/model/policy.go: EffectivePolicy.RuntimeKeys.LedgerSumKey、Meta.PeriodStartUnix
- internal/eventbus/event_bus.go: PublishLedgerSumMissing 事件类型

control-server:
- internal/compiler/effective_policy.go: 编译 EffectivePolicy 时填 LedgerSumKey 与 PeriodStartUnix
- internal/policy/types.go: Draft 持久化新字段
- internal/eventbus/consumer.go: 消费 LedgerSumMissing 事件触发 on_demand_rebuild
```

### III.4.6 e2e 测试

```go
func TestRecoveryE2E(t *testing.T) {
    // 1. 启动 control-server reconcile job
    // 2. tenant 充值 $100 + 调用 LLM 累计花 $30
    //    Redis settled = 30_000_000
    //    Redis ledger_sum = 30_000_000
    // 3. DEL settled_key（模拟 Redis 异常）
    // 4. 用户发新请求
    //    admission Lua 进入 recoverSettledIfNeeded
    //    GET ledger_sum 命中 → CAS INCRBY 恢复 settled
    //    本笔请求继续 admission，正常通过
    // 5. assert: 用户感知正常通过，无 503，无延迟
}
```

## III.5 Phase 3：reconcile 漂移监控

### III.5.1 双职责合并

```
[Server reconcile job, 每 5-15 min]
  for each active long-period policy:
    db_sum = SUM ledger WHERE settled_at < now - 10min
    
    # 任务 1：写镜像（Phase 2 用）
    SET gw:ledger_sum:{policy}:{period} = db_sum
    
    # 任务 2：观测漂移
    redis_settled = GET gw:quota:{policy}:settled:{period}
    diff = redis_settled - db_sum
    metrics.Record(policy, diff)
    if abs(diff) > threshold(policy):
        alert(policy, diff, redis_settled, db_sum)
```

### III.5.2 改动文件清单

```
control-server:
- internal/billing/reconcile_service.go（新文件）
    周期任务，5-15min 一轮
    任务 1：写镜像
    任务 2：观测告警
- internal/billing/on_demand_rebuild.go（新文件）
    消费 LedgerSumMissing 事件，立即跑该 policy reconcile
- 监控指标：
    quota_recovery_triggered_total{policy}
    quota_recovery_failed_total
    reconcile_diff_micro_usd{policy}
    ledger_sum_writes_total
- 告警规则：
    单 policy diff > $1（lifetime 余额）→ 强告警
    LEDGER_SUM_UNAVAILABLE 频率 > 1/min → 双重故障预警
    Kafka consumer lag > 30min → reconcile 数据失效预警
```

### III.5.3 阈值

| 数据 | 阈值 |
|---|---|
| amount_usd + scope=tenant（钱包） | $1 |
| amount_usd + scope=workspace/key | $5 |
| token 计数 | 1000 tokens |

## III.6 Phase 4：manual rebuild endpoint

### III.6.1 端点定义

```
POST /admin/billing/rebuild-redis
{
  "scope": "tenant" | "workspace" | "policy" | "all",
  "scope_id": "...",
  "dry_run": true   // 首次跑必须 dry_run
}
```

### III.6.2 实现要点

```go
func (h *AdminHandler) RebuildRedis(req) {
    // 1. 上分布式锁
    lockKey := "rebuild:lock:" + req.Scope + ":" + req.ScopeID
    acquired := h.redis.SetNX(lockKey, "1", 10*time.Minute)
    if !acquired { return error("locked") }
    defer h.redis.Del(lockKey)
    
    // 2. 检查 Kafka consumer lag < 阈值
    if lag := h.kafka.Lag(); lag > maxAcceptableLag {
        return error("kafka behind, retry later")
    }
    
    // 3. 计算 + 强同步
    policies := h.listAffected(req.Scope, req.ScopeID)
    for _, p := range policies {
        currentPeriodID := computePeriodID(p.PeriodKind, time.Now())
        dbSum := h.repo.SumLedgerForPolicy(p.ID, currentPeriodID, time.Now())
        
        if req.DryRun {
            log.Print("would SET", p.ID, dbSum)
            continue
        }
        
        h.redis.Set(ledgerSumKey(p.ID, currentPeriodID), dbSum, 0)
        h.redis.Set(settledKey(p.ID, currentPeriodID), dbSum, 0)
        applyTTLByPeriodKind(p, currentPeriodID)
    }
}
```

### III.6.3 改动文件

```
control-server:
- api/admin/billing.go: rebuild-redis endpoint
- 运维文档：Redis 故障恢复流程（先看 reconcile / 再用 rebuild）
```

### III.6.4 上线前演练

dry_run=true 跑一遍验证逻辑，之后留作运维急救工具，**不周期跑**。

## III.7 Phase 5：tenant 余额扣费业务闭环

### III.7.1 数据库迁移（按当前代码重写）

这部分原始迁移清单已经过时，当前代码对应的核心 schema 事实上已经存在：

```text
migrations/024_customer_balances_tenant_pk.sql
  - customer_balances 已切到 tenant_id 主键

migrations/026_model_tariffs.sql
  - price_policies 已升级/替换为 model_tariffs
  - 已具备 input / cached_hit / cached_write / output / reasoning 多档费率列

migrations/027_supplier_costs.sql
  - 采购侧 supplier_costs 已落地

migrations/028_api_key_spend_states.sql
  - per-key spend runtime 持久态表已落地
```

因此，Phase 5 对数据库层的主要剩余问题已不再是"从零建表/迁主键"，而是：
- 如何把 gateway / control-server / frontend 三侧金额语义统一到同一套事实来源
- 如何补齐长周期 TTL、自愈镜像、以及更完整的金额维度落库/观测

### III.7.2 Gateway 改动（按当前代码重写）

```text
当前已落地：
- amount_usd 已进入现有 quota chain；不新增独立 BalanceChecker
- tenant balance：gateway admission 只读 reject/pass
- key spend：gateway 读取 gw:key_spend_state runtime snapshot，并在 remaining <= 0 时拒绝
- ConfigSubscriber 已支持 key_update / key_spend_update 失效 spend store
- key spend / tenant runtime store 已补并发回源收敛，热点 key/tenant 不会在 TTL 边界打爆 Redis

当前未落地：
- KeyMeta 仍未增加 WorkspaceAncestors / ModelPrices / BalanceLowWaterMicroUSD / MaxCostPerCallMicroUSD
- gateway finalize 仍不会对 amount_usd 做统一 Lua settle；系统当前采用 control-server 事后扣账
- gateway 仍不计算 UsageEvent.Spend / InputCost / OutputCost
- max_tokens 按余额回算上限、low_water、动态降 CC 仍未落地
```

### III.7.3 Control-server 改动（按当前代码重写）

```text
当前已落地：
- internal/compiler/keymeta.go
  - 已把 customer_balances.balance_micro_usd 编为 tenant 级 amount_usd + settle_only policy
  - 已把 api_keys.spend_limit_usd 编为 key 级 amount_usd + settle_only policy
- internal/gatewayevents/repository.go
  - 成功请求事件入库后，已在同事务内：
    1. 写 usage ledger
    2. 写 supplier usage
    3. 扣减 customer_balances
    4. upsert api_key_spend_states
- internal/publisher/redis_publisher.go
  - 已把 gw:key_spend_state 发布链路做成 revision 防旧写覆盖
  - 请求路径更新已改为 quiet write，避免每请求广播导致 gateway 本地缓存抖动

当前未落地：
- 还没有把 WorkspaceAncestors / ModelPrices / BalanceLowWater / MaxCostPerCall 这类 richer 金额治理信息编进 KeyMeta
- 还没有把 workspace ancestor / platform / procurement 三视角 amount_usd policy 真正统一编成当前代码可执行的多层父链
- 当前金额计算仍主要基于 input/output 两维；虽然 model_tariffs 表已支持更多费率维度，但实际扣费路径尚未全量使用
```

### III.7.4 Frontend 改动

```
lib/types.ts:
  - WorkspaceCap 类型（对应 control_capabilities subject_type=workspace）

新页面或集成入 /settings:
  - workspace cap 设置 UI（递归树视图）

/balance 页:
  - 接真接口（lib/api.ts 已有 stub）
  - 余额告警 / 自动充值 UI 闭环
```

### III.7.5 完成判定

#### 当前闭环验证（对应已落地路径）
- [ ] `curl` 调 `/v1/chat/completions`：充值 $10 后调用成功；`customer_balances.balance_micro_usd` 下降；`api_key_spend_states.used_micro_usd` 上升；金额误差 < 1%
- [ ] tenant 余额 = 0 或 key `remaining_micro_usd <= 0` 时，gateway admission 直接拒绝
- [ ] topup / 扣费后 control-server 发布更新，gateway 对同 tenant / key 的后续请求在缓存失效后能恢复通过或及时拒绝
- [ ] control-server 成功事件消费幂等：重复事件不重复扣减 `customer_balances`，也不重复累加 `api_key_spend_states`

#### 增强项验证（当前未落地能力）
- [ ] 创建 API key 后 KeyMeta 含 ModelPrices / WorkspaceAncestors / BalanceLowWaterMicroUSD / MaxCostPerCallMicroUSD
- [ ] model_tariffs 主力模型多档费率种子数据完整
- [ ] 余额=$0.50（≤low_water）→ 调用返 402 `INSUFFICIENT_BALANCE`
- [ ] max_tokens=8192 但 balance=$0.30 → max_tokens 按余额钳到安全上限

#### ancestor 链命中
- [ ] 5 级 workspace 树：root → org → team → project → app + tenant + platform = 7 条 amount_usd policy 同时命中
- [ ] 任一级超限 → 整笔拒绝，按命中先后报最严格

#### Phase 1-4 联动
- [ ] lifetime balance settled 32 天后仍存活
- [ ] 模拟 DEL settled → lazy on-miss CAS 恢复 → 同笔请求 0 延迟通过
- [ ] reconcile diff 监控告警在 dashboard 可见

## III.8 灰度与回滚

### III.8.1 Phase 1-4 灰度门控

| Phase | 平台开关 | 默认 | 升级路径 |
|---|---|---|---|
| 1 V2 Lua | `use_quota_v2_lua` | false | tenant 维度灰度 |
| 2 ledger_sum 镜像 | `enable_ledger_sum_mirror` | false | 与 V2 Lua 同步打开 |
| 2 lazy on-miss CAS | 内嵌于 V2 Lua | — | 跟随 1 |
| 3 reconcile job | `enable_reconcile_job` | false | 全平台开 |
| 4 manual rebuild | endpoint 永远在线 | — | 演练后启用 |
| 5 amount_usd 计费 | `enable_amount_usd_billing` | false | tenant 维度灰度，先开内部账号 |

### III.8.2 回滚预案

| 问题类型 | 回滚动作 |
|---|---|
| V2 Lua bug | 关 `use_quota_v2_lua`，秒级降级回旧 Lua |
| ledger_sum 镜像写错 | 关 `enable_ledger_sum_mirror`；旧 Lua 不读这个 key 不影响 |
| reconcile 误告警 | 关 `enable_reconcile_job`；告警噪声归零 |
| amount_usd 多扣 / 少扣 | 关 `enable_amount_usd_billing`；走人工补账 + 退款 |

### III.8.3 监控埋点（必备）

- `quota_recovery_triggered_total{policy_id}` —— Phase 2 触发频率
- `quota_recovery_failed_total{policy_id}` —— LEDGER_SUM_UNAVAILABLE 双重故障频率
- `reconcile_diff_micro_usd{policy_id}` histogram —— Phase 3 漂移分布
- `ledger_sum_writes_total` —— reconcile job 健康度
- `quota_v2_lua_errors_total` —— V2 Lua 自身异常
- `kafka_consumer_lag` —— reconcile 前置依赖
- `amount_usd_settle_diff_micro_usd` —— Phase 5 settle vs DB 漂移

## III.9 总工作量估算（按当前代码重估剩余工作）

| Phase | 工作量 | 风险 |
|---|---|---|
| 1 period_kind TTL | 1 人日（Lua + buildArgs + 单测） | 低（数学清晰，单测易写） |
| 2 lazy on-miss CAS | 2-3 人日（Lua + evaluator + reconcile 写镜像） | 中（CAS 并发正确性需仔细测） |
| 3 reconcile observability | 1-2 人日（job + 监控 + 告警） | 低（只读不写）|
| 4 manual rebuild | 1 人日（含演练） | 中（涉及锁 + 写）|
| 5 amount_usd 业务闭环收尾 | **5-8 人日**（KeyMeta richer 字段 + gateway cost calc + 三道护栏 + frontend 适配） | 中高（跨 3 仓库，需保证金额口径一致） |
| **总剩余** | **约 10-15 人日** | — |

**关键提醒**：Phase 1-4 仍是 Phase 5 收尾的基础设施。如果跳过直接补 richer amount_usd 能力，**会在长 period 计数器静默归零、Redis 异常无法恢复、漂移不可观测三处同时翻车**。

## III.10 一句话实施总结

**按当前代码现状，剩余工作约 10-15 人日、跨 3 仓库**：控制面已经具备 tenant 余额扣减与 key spend 更新闭环，后续重点转为补齐 gateway TTL/自愈基础设施、金额字段计算、三道护栏和前端适配收尾。

---

# 附录

## 附录 A. 与组织层级文档的协同

完全采纳：
- Tenant + Workspace（递归 ≤5）+ Key 三层模型
- Default workspace 必建、kind 是标签
- Key 必挂 workspace（无特殊 case）
- EndUser 不进树
- Platform 是 subject_side 而非父节点
- 单次 Lua eval 处理 N 级父链
- 父子限校验（Σ 子 ≤ 父）

本设计提议对组织层级文档的修订（实施 Phase 完成后同步过去）：

1. §9.3 路径 A 的"reserve"应改为"按 control_semantic 走两种模式"（`hard_cutoff` reserve-then-settle vs `settle_only` admission-only-check + control-server post-settle）
2. §十二 决策点表加"amount_usd 计费时机：tenant 级 settle_only，workspace/key 级 hard_cutoff"
3. §13.2 gateway 实施清单加 settle_only 分支、动态降 CC、max_tokens 钳制
4. §13.3 amount_usd 实施清单改为"多档单价 + model_tariffs 下发"
5. §7.3 加 EndUser 与计费的边界澄清（"EndUser 不影响计费主体，但影响 provider-side 缓存命中率，反映在 cache_hit_tokens 数量上"）

## 附录 B. 文件索引

| 角色 | 文件 |
|---|---|
| 组织层级单一真相源 | `tokenplatform-gateway/docs/组织层级与主体边界设计_2026-05-08.md` |
| amount_usd 端到端分析 | `tokenplatform-gateway/docs/amount_usd端到端分析_2026-05-08.md` |
| 网关 chain 装配 | `tokenplatform-gateway/cmd/gateway/wire_auth.go` |
| 网关 KeyMeta 模型 | `tokenplatform-gateway/internal/model/keymeta.go` |
| 网关 quota Lua | `tokenplatform-gateway/internal/auth/quota_helpers.go:27` |
| 网关 finalizer Lua | `tokenplatform-gateway/internal/dispatch/finalizer.go:12` |
| 网关 quota policy runtime | `tokenplatform-gateway/internal/auth/quota_policy_runtime.go` |
| 网关 quota policy evaluator | `tokenplatform-gateway/internal/auth/quota_policy_evaluator.go` |
| 网关 guardrail checker | `tokenplatform-gateway/internal/auth/guardrail_checker.go` |
| Publisher KeyMeta 编译 | publisher intent/runtime config compiler |
| Billing 余额 API | billing service |
| Billing 金额计算 | billing service cost calculator |
| Billing 消费扣费 / key spend 更新 | billing UsageEvent v2 consumer |
| Billing customer_balances | billing datastore |
| Billing model_tariffs | billing datastore |
| Billing supplier_costs | billing datastore |
| Billing api_key_spend_states | billing datastore |
| Billing unified policy | billing datastore |
| 前端 balance 页 | `tokenplatform-control-frontend/app/(main)/balance/page.tsx` |
| 前端类型定义 | `tokenplatform-control-frontend/lib/types.ts:85-107` |

## 附录 C. 版本历史

- **2026-05-08 v1**：首版 balance-billing-design + cache-tiering-design 双文档
- **2026-05-08 v2**：v2 align with 组织层级与主体边界设计（amount_usd 走统一 policy chain）
- **2026-05-09 三文档版**：拆为现状 / 设计 / 实施三份独立文档，强制隔离 fact / decision / execution
- **2026-05-09 master 版**：合并三文档为单文档，保留 Part I/II/III 硬分层结构，方便单入口阅读
