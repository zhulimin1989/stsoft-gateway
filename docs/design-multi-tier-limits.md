# 多层级能力管控设计

> 覆盖：组织层级设计、三种管控机制语义、共享扣减方案、KeyMeta 统一抽象、控制面与数据面分工。

---

## 一、背景与核心问题

用户购买后得到的"能力"可以挂在不同的组织层级下——挂在 Org，挂在 Workspace，挂在 Team，也可以直接挂在某个 Key 上。**当多个 Key 共享同一个能力池时，网关如何正确地检查和扣减？**

这是一个典型的「多消费者竞争有限资源」问题，不同类型的能力管控其语义完全不同，需要分开设计。

---

## 二、为什么不把组织层级直接引入网关

### LiteLLM 的做法

LiteLLM 将组织管理（Org → Team → User → Key）与 API 网关打包在同一个服务里，Proxy 自身维护 PostgreSQL，网关代码直接理解"这个 Key 属于哪个 Team"。

这种方式的代价是：**网关随着组织模型的演进不断变重**——加一个 Division 层，网关就要改一次。

### 我们的选择：控制面/数据面分离

我们的网关（数据面）不知道"Team 是什么"，只知道"这个 Key 需要检查哪几个 Redis 桶"。

```
控制面（PG）：维护 Org / Workspace / Team / User / Key 的关系
                           ↓  预计算有效值，写入 Redis
网关（数据面）：读取 KeyMeta，执行限制，不理解组织层级含义
                           ↓  UsageEvent 携带归因 ID
分析层（ClickHouse）：按 ID 关联组织关系，做多维统计
```

**网关只做三件事**：检查能力桶的余量/速率/槽位、执行扣减、把归因 ID 写进事件。组织层级的语义留在控制面。

### 成本归因不需要网关参与

成本统计、多维报表等分析需求，由控制面通过 Key→Team→Org 的关系进行 JOIN 聚合即可，网关只需在 UsageEvent 中携带必要的归因 ID（key_id、workspace_id、team_id、user_id），分析层按 ID 关联。

---

## 三、三种管控机制的语义

用户购买后得到的能力，拆分为三种语义完全不同的管控机制：

| 机制 | 管什么 | 单位 | 是否可逆 | 是否跨时间 |
|------|--------|------|---------|----------|
| **配额 Quota** | 你总共花了多少 | tokens / requests | 不可逆（消耗） | 累计，不自动重置 |
| **速率 Rate Limit** | 你最快能多快 | tokens/min、requests/min | 时间窗口自然重置 | 按窗口计数 |
| **并发 Concurrency** | 你同时占了多宽 | 槽位数 | 可逆（借出+归还） | 瞬时，无累计 |

三者互相独立，一个请求可能同时受三种机制约束。

---

## 四、组织层级推荐模型

根据 B2B SaaS 和企业内部部署两种场景，推荐以下层级：

```
Platform（我们）
  └── Organization（客户公司 / 注册账号）
        └── Workspace  ★ 核心隔离单元（环境/产品线）
              ├── Team（软分组，用于归因，不强制隔离）
              ├── User（成员，自然人）
              │     └── Key（个人凭证）
              └── Service Account（应用，非人）
                    └── Key（应用凭证）
```

**Workspace 是最重要的一层**：权限、配额、预算都以 Workspace 为边界独立核算。Team 是 Workspace 内的软标签，用于统计归因。

### Key 与层级的关联方式

Key 可以灵活挂在任意层级：

```
Key 直接挂 Org    → 受 Org 级别约束
Key 挂 Workspace  → 受 Workspace + Org 约束
Key 挂 Team       → 受 Team + Workspace + Org 约束
Key 挂 User       → 受 User + Team + Workspace + Org 约束
```

**控制面负责"压平"**：在写入 KeyMeta 时，根据 Key 挂载位置，将所有上层约束组装成引用列表。网关对这些引用是盲目执行的，不理解层级含义。

---

## 五、三种机制的共享扣减设计

### 5.1 配额（Quota）——共享余额池

**语义**：总量有限，消耗不可逆。多个 Key 共享时，本质是多个消费者从同一个余额池扣款。

**Redis 结构**（每层独立一对 key）：

```
gw:quota:key:{kid}:pending       gw:quota:key:{kid}:settled
gw:quota:workspace:{wid}:pending gw:quota:workspace:{wid}:settled
gw:quota:team:{tid}:pending      gw:quota:team:{tid}:settled
gw:quota:org:{oid}:pending       gw:quota:org:{oid}:settled
```

**扣减规则**：

- 实际可用量 = `min(key余量, workspace余量, team余量, org余量)`
- 请求通过时，**所有层同时预扣**（写 pending）
- 请求完成时，**所有层同时结算**（pending → settled）
- 任一层余量不足，全部拒绝，**不写任何计数**

**Lua 脚本（原子检查+预扣）**：

```lua
-- KEYS[2i-1] = pending_i，KEYS[2i] = settled_i  (i = 1..n)
-- ARGV[1..n] = quota_total_i，ARGV[n+1] = reserve_amount

local n       = (#KEYS) / 2
local reserve = tonumber(ARGV[n + 1])

-- 第一步：遍历所有层，找最小余量
local min_avail = math.huge
for i = 1, n do
    local pending = tonumber(redis.call('GET', KEYS[2*i-1])) or 0
    local settled = tonumber(redis.call('GET', KEYS[2*i]))   or 0
    local avail   = tonumber(ARGV[i]) - pending - settled
    if avail < min_avail then min_avail = avail end
end

-- 第二步：任一层不够则拒绝
if min_avail < reserve then return {0} end

-- 第三步：全部预扣
for i = 1, n do
    redis.call('INCRBY', KEYS[2*i-1], reserve)
end
return {1}
```

**结算 Lua（请求完成时）**：

```lua
-- ARGV[1] = reserved，ARGV[2] = actual_tokens
local reserved = tonumber(ARGV[1])
local actual   = tonumber(ARGV[2])
for i = 1, #KEYS / 2 do
    redis.call('DECRBY', KEYS[2*i-1], reserved)     -- 释放 pending
    redis.call('INCRBY', KEYS[2*i],   actual)        -- 写入 settled
    -- 防止 pending 因并发出现负数
    if tonumber(redis.call('GET', KEYS[2*i-1])) < 0 then
        redis.call('SET', KEYS[2*i-1], 0)
    end
end
return {1}
```

**TPM 场景的额外处理**：请求进来时只能估算 token 数（输入 + 预估输出），完成后用实际值修正。`TPMCorrector` 对每一层都做 `INCRBY delta`（实际 - 估算），delta 可为负数（估多了则回退）。

---

### 5.2 速率（Rate Limit）——共享时间窗口计数

**语义**：时间窗口内的速度上限。多个 Key 共享时，本质是多个消费者往同一个计数窗口打点。

**Redis 结构**（按分钟窗口分桶，TTL=60s）：

```
gw:rpm:key:{kid}:{min_window}
gw:rpm:workspace:{wid}:{min_window}
gw:rpm:team:{tid}:{min_window}
gw:rpm:org:{oid}:{min_window}
```

**扣减规则**：

- 被拒绝的请求**不消耗任何层的计数**
- 必须先读全部计数，全部通过才写——不能先 INCR 再检查（多级共享下无法原子回滚）
- 窗口自然过期，无需手动清理

**Lua 脚本（原子检查+计数）**：

```lua
-- KEYS[i] = rpm_counter_i，ARGV[i] = rpm_limit_i，ARGV[last] = ttl

local ttl = tonumber(ARGV[#ARGV])

-- 第一步：读全部当前计数，任一超限则拒绝
for i = 1, #KEYS do
    local cur = tonumber(redis.call('GET', KEYS[i])) or 0
    if cur >= tonumber(ARGV[i]) then
        return {0, i}   -- 第 i 层满，拒绝，不写任何计数器
    end
end

-- 第二步：全部通过，全部 +1
for i = 1, #KEYS do
    local new_val = redis.call('INCR', KEYS[i])
    if new_val == 1 then
        redis.call('EXPIRE', KEYS[i], ttl)
    end
end
return {1}
```

**TPM 的处理**：与配额类似，请求完成后对每层计数做 `INCRBY delta` 修正（实际 token 数 - 估算 token 数）。

---

### 5.3 并发（Concurrency）——共享槽位池

**语义**：瞬时占用，有借有还。多个 Key 共享时，本质是多个消费者从同一个槽位池借槽。

**Redis 结构**（无 TTL，依赖归还操作）：

```
gw:cc:key:{kid}:count
gw:cc:workspace:{wid}:count
gw:cc:team:{tid}:count
gw:cc:org:{oid}:count
```

**获取（Acquire）规则**：

- 对所有层做原子「检查+加一」
- 任一层满则全部不操作（不需要回滚，因为读操作不改变状态）
- 读后写之间有微小竞争窗口——可用 Lua 原子处理

**获取 Lua 脚本**：

```lua
-- KEYS[i] = cc_counter_i，ARGV[i] = cc_limit_i

-- 第一步：检查所有层
for i = 1, #KEYS do
    local cur = tonumber(redis.call('GET', KEYS[i])) or 0
    if cur >= tonumber(ARGV[i]) then
        return {0, i}   -- 第 i 层满，拒绝
    end
end

-- 第二步：全部获取
for i = 1, #KEYS do
    redis.call('INCR', KEYS[i])
end
return {1}
```

**释放（Release）规则**：

- 无论请求成功还是失败，必须对**获取时操作过的所有层** DECR
- 防止因 panic 或超时导致槽位泄漏，可以加 `EXPIRE`（宽松 TTL，如 3600s）兜底

**释放 Lua 脚本**：

```lua
-- KEYS = 本次请求实际获取过的 cc_counter 列表（从 rc.AcquiredCCKeys 读取）
for i = 1, #KEYS do
    local v = redis.call('DECR', KEYS[i])
    if v < 0 then redis.call('SET', KEYS[i], 0) end  -- 防止负数
end
return {1}
```

**RequestContext 变更**：需要记录本次请求实际获取了哪些层的槽位，释放时才知道要操作哪几个 key：

```go
// 当前设计（两个 bool 不够用）：
//   UserCCAcquired    bool
//   PlatformCCAcquired bool

// 新设计：
AcquiredCCKeys []string
// 示例值：["gw:cc:key:k1:count", "gw:cc:workspace:ws-x:count", "gw:cc:org:o1:count"]
```

---

## 六、三种机制对比

| 维度 | Quota（配额） | Rate Limit（速率） | Concurrency（并发）|
|------|------------|--------------------|----------------|
| Redis 数据 | pending + settled 双 key | 单计数器，按窗口分桶 | 单计数器，无 TTL |
| 共享方式 | 多 Key 消耗同一余额 | 多 Key 打同一时间窗口 | 多 Key 借同一槽位池 |
| 拒绝时写计数？ | 否 | 否 | 否 |
| 请求完成后操作 | settle（pending→settled） | 无（窗口自然过期） | DECR 所有已获取层 |
| RC 需记录什么 | QuotaRefs（结算用） | 无需记录 | AcquiredCCKeys（释放用） |
| 估算/修正 | 有（TPMCorrector） | 有（TPMCorrector） | 无 |
| 原子操作方式 | Lua 先读后写 | Lua 先读后写 | Lua 先读后写 |

---

## 七、KeyMeta 统一抽象

三种机制统一用「引用列表」模式表达。网关不理解引用的含义，只管执行。

```go
type LimitRef struct {
    RedisKey string  // 控制面组装，网关不解释含义
    Limit    int64
}

type QuotaRef struct {
    PendingKey string
    SettledKey string
    Total      int64
}

type KeyMeta struct {
    KeyID      string
    Status     string
    ExpiresAt  int64

    // 归因 ID（透明传递到 UsageEvent，用于分析层关联组织关系）
    TenantID    string            // = Org ID
    WorkspaceID string
    TeamID      string
    UserID      string
    Labels      map[string]string // 兜底：未来加任何维度放这里，网关零修改

    // 有效限制（控制面预计算，网关直接执行）
    RPMLimits  []LimitRef   // 速率：每层一个引用
    TPMLimits  []LimitRef   // TPM 速率：每层一个引用
    CCLimits   []LimitRef   // 并发：每层一个引用
    QuotaRefs  []QuotaRef   // 配额：每层一个引用
    
    AllowedModels []string
    IPWhitelist   []string
}
```

**控制面组装示例**（Key 挂在 Team 下）：

```
RPMLimits = [
    {RedisKey: "gw:rpm:key:{kid}:{win}",       Limit: 100},   // Key 自身
    {RedisKey: "gw:rpm:team:{tid}:{win}",      Limit: 1000},  // Team 共享
    {RedisKey: "gw:rpm:workspace:{wid}:{win}", Limit: 5000},  // Workspace 共享
    {RedisKey: "gw:rpm:org:{oid}:{win}",       Limit: 20000}, // Org 共享
]
QuotaRefs = [
    {PendingKey: "gw:quota:key:{kid}:pending",       SettledKey: "...:settled", Total: 50000},
    {PendingKey: "gw:quota:workspace:{wid}:pending", SettledKey: "...:settled", Total: 2000000},
]
```

---

## 八、控制面职责

### 初始化/变更时

任何上层规则变化（Team 限额调整、Workspace 配额购买、Key 移动到新 Team）时，控制面重新计算有效值：

```
effective_rpm   = 根据 Key 挂载路径，收集所有上层 rpm 配置，组装 RPMLimits
effective_quota = 同上，组装 QuotaRefs
effective_cc    = 同上，组装 CCLimits
```

写入 `gw:keymeta:{hash}` 后发布 Pub/Sub 消息，网关 LRU 自动失效。

### 统计/对账时

控制面通过 ClickHouse 中的 UsageEvent（含 workspace_id、team_id、user_id 等归因字段）与组织关系表 JOIN，生成多维度报表，**不需要查网关**。

---

## 九、架构分层总结

```
┌─────────────────────────────────────────┐
│  控制面（PostgreSQL + 管理 API）           │
│  维护：Org / Workspace / Team / User / Key│
│  计算：有效限制值，组装 KeyMeta 引用列表   │
│  写入：gw:keymeta Redis Hash              │
└────────────────┬────────────────────────┘
                 │ Pub/Sub 推送
                 ▼
┌─────────────────────────────────────────┐
│  网关数据面                               │
│  读取：KeyMeta（扁平化引用列表）           │
│  执行：Lua 原子操作（检查+扣减/归还）      │
│  输出：UsageEvent（含归因 ID）             │
│  不知道：Org/Team/Workspace 是什么        │
└────────────────┬────────────────────────┘
                 │ Kafka / UsageEvent
                 ▼
┌─────────────────────────────────────────┐
│  分析层（ClickHouse）                     │
│  JOIN：UsageEvent.team_id → 组织关系表    │
│  输出：多维度报表、成本归因、预算告警      │
└─────────────────────────────────────────┘
```

**底层（网关）可以固定**。控制面的组织模型无论如何演进，网关只需在 KeyMeta 里新增一个归因 ID 字段和对应的引用列表条目即可，核心执行逻辑（三段 Lua 脚本）永远不变。
