# QuotaRef Schema 演化与 DDD 分析

更新时间：2026-05-06

> 本文记录 QuotaRef（配额规则）schema 从 22 字段砍到 7+1 字段的完整演化过程，并从领域驱动设计（DDD）视角分析每个字段的领域归属、抽象层级、设计取舍。
>
> 本文配合 `docs/配额数据生命周期与治理_2026-05-06.md` 与 `docs/配额闭环与多维配额落地设计_2026-05-06.md` 一起阅读：那两份是"做什么"，本文是"为什么这样设计"。

---

## 1. 背景与目标

### 1.1 出发点

LLM Token 平台的客户存在至少 8 种典型付费形态：

1. 包月套餐（用完作废）
2. 包月套餐 + 滚转
3. 包年套餐 + 月度限速
4. 预付费余额（按金额）
5. 后付费按量计价
6. 免费试用配额
7. 合同期总额（按合同周期）
8. 多 scope 组合（key 级 + tenant 级 + account 级共存）

每种形态的配额定义都不同：是否归零、归零节点、超限行为、计量维度都各有差异。

### 1.2 设计目标

- **一份 schema 表达全部付费形态**——不为每种付费模式单独写代码分支
- **新增付费模式是数据问题，不是代码问题**
- **配置最小化**——常见场景 4-5 字段就能描述完整规则
- **DDD 边界清晰**——每个字段属于明确的领域概念，无字段冗余

---

## 2. 演化轨迹

### 2.1 V1 maximalist · 22 字段（"想到啥放啥"）

最初为了"覆盖一切",几乎把所有想到的属性都列了上去。

```go
type QuotaRef struct {
    // 基础类（7）
    ID         string
    Name       string                // ← 调试用人类可读名
    Enabled    bool
    Version    int                   // ← schema 演进版本
    Priority   int
    CreatedAt  time.Time             // ← DB 维度
    UpdatedAt  time.Time

    // 空间类（7）
    Scope         string             // key/account/tenant
    ScopeID       string
    ModelScope    []string
    Metric        string
    LimitValue    int64
    OnExceed      string
    DegradeTarget string              // ← OnExceed=degrade 时才用

    // 时间类（8）
    ResetPeriod      string           // monthly/lifetime/...
    ResetMode        string
    PeriodAnchor     string           // ← "1st" / "monday" / "2026-01-15"
    Timezone         string
    RolloverMax      int64            // ← rollover 模式才用
    RolloverTTLDays  int
    EffectiveFrom    *time.Time
    EffectiveUntil   *time.Time
}
```

**问题**：
- DB 元数据（CreatedAt / UpdatedAt）混进业务 schema
- 模式特化字段（DegradeTarget / RolloverMax）只在某种 mode 下才有值
- 调试性字段（Name / Version）不影响业务行为却占位
- 时区与锚点等概念粒度不统一（有些是周期内细节，有些是周期定义本身）

**字段数与价值密度**：22 字段中，**业务运行时实际读取**的只有 ~10 个；其他要么是元数据要么是条件特化。

### 2.2 V2 第一轮重组 · 13 字段（三分类 + Extras 收口）

引入"基础 / 空间 / 时间"三分类，把模式特化字段（rollover_max、degrade_target 等）收到 `Extras map[string]any`。

```go
type QuotaRef struct {
    // 基础（3）
    ID       string
    Enabled  bool
    Priority int

    // 空间（6）
    Scope        string
    ScopeID      string
    ModelScope   []string
    Metric       string
    LimitValue   int64
    ExceedPolicy string

    // 时间（3）
    ResetPeriod string
    ResetMode   string
    ValidUntil  *time.Time

    // 灵活（1）
    Extras map[string]any
}
```

**改进**：
- DB 元数据砍掉
- 时区上提到 KeyMeta 顶层（同一 Key 多个 QuotaRef 共用）
- 锚点 / 滚转参数 / 降级目标进 Extras

**仍有的问题**：
- `Enabled` 价值低——控制面"不下发"已替代
- `Priority` 在多 quota 默认 AND 语义下没必要
- `Scope` + `ScopeID` 是**孤立无意义的一对**——单独用 scope_type 没业务含义
- `ModelScope` 与 `ValidUntil` 不是核心维度，是修饰符

### 2.3 V3 minimalist · 7+1 字段（极致价值审视）

最终版本：每个字段必须满足"无法用其他方式表达"的独立价值。

```go
type QuotaRef struct {
    // 基础（1）
    ID string `json:"id"`

    // 空间（4）
    Scope        string `json:"scope"`         // "tenant:t-abc-123"
    Metric       string `json:"metric"`        // token / rpm / cc / amount_usd
    Limit        int64  `json:"limit"`
    ExceedPolicy string `json:"exceed_policy,omitempty"` // 默认 hard_reject

    // 时间（2）
    ResetPeriod string `json:"reset_period"`   // monthly / daily / lifetime
    ResetMode   string `json:"reset_mode,omitempty"` // 默认按 period 推断

    // 灵活（1）
    Extras map[string]any `json:"extras,omitempty"`
}
```

KeyMeta 顶层吸收 `Timezone`：

```go
type KeyMeta struct {
    KeyHash    string
    TenantID   string
    Status     string
    Timezone   string         // IANA, 所有 QuotaRef 共用
    QuotaRefs  []QuotaRef
    // ... 其他字段
}
```

### 2.4 演化对比

| 阶段 | 字段数 | 核心改动 | 价值密度 |
|---|---|---|---|
| V1 | 22 | 想到啥放啥 | 低（45% 字段是元数据/条件特化） |
| V2 | 13 | 三分类 + Extras 收口 | 中（69% 是业务核心） |
| **V3** | **7+1** | 合并冗余、默认值、上提共享 | **高（100% 业务核心）** |

砍掉 68%，无业务能力损失。

---

## 3. DDD 视角分析

### 3.1 整体定位

#### QuotaRef 在领域模型中的角色

```
[KeyMeta] (Aggregate Root)
   ├── KeyHash (Identity)
   ├── TenantID (Reference to Tenant Aggregate)
   ├── Timezone (Local Concept)
   └── QuotaRefs []QuotaRef (Value Object Collection)
                    │
                    └── 每条 QuotaRef 是 Value Object，
                        但带 ID 用于变更追踪 → "Tracked Value Object"
```

**KeyMeta 是聚合根**（Aggregate Root）：
- 拥有自身标识（KeyHash）
- 是事务一致性的边界
- 配置变更以 KeyMeta 为粒度发布事件

**QuotaRef 是值对象**（Value Object）：
- 没有独立生命周期
- 总是属于某个 KeyMeta
- 但带 `ID` 字段用于"变更追踪"——这是 DDD 中 **Tracked Value Object** 模式（区别于纯无状态值对象）

**Scope 字段的特殊性**：
- 引用其他聚合根（Tenant / Account / App）
- DDD 推荐**用 ID + 类型字符串引用**（Reference by ID），而不是对象引用——这正是 `Scope: "tenant:t-abc-123"` 的设计依据

#### 限界上下文（Bounded Context）

QuotaRef 在 **Auth & Admission** 限界上下文内：
- 上游：Control Plane（写入配额规则）
- 下游：Gateway（执行配额检查）
- 邻居：Billing（按 settled 数据出账单）、Observability（按 settled 监控用量）

跨上下文流转用 **Anti-Corruption Layer**：
- 网关 ← Redis Pub/Sub ← Control Plane（配置同步）
- 网关 → Kafka → Billing（事件分发）

### 3.2 三大分类的领域语义

#### 基础类 = 身份与可追踪性（Identity & Traceability）

回答：**"这条规则是谁、能不能被识别"**

| 字段 | DDD 角色 |
|---|---|
| `ID` | Value Object 的标识属性（Tracked Value Object 模式） |

**为什么不需要 Enabled / Version / Timestamps**：

- `Enabled` 属于"规则是否生效"——这是控制面的发布决策，不是规则本身的属性。控制面不下发 = 不生效，不需要 QuotaRef 自己记
- `Version` 是 **Schema Evolution** 关注，应该在序列化层（如 protobuf 版本号、JSON 字段 omitempty）解决，不是业务字段
- `CreatedAt` / `UpdatedAt` 属于 **Audit Concern**，由数据库或事件溯源（Event Sourcing）层管，不污染领域模型

#### 空间类 = 业务约束（Business Constraint）

回答：**"对什么 + 计什么 + 上限多少 + 超了怎么办"**

四个字段组成完整的约束声明：

```
SUBJECT × MEASUREMENT × THRESHOLD × BEHAVIOR
  Scope     Metric        Limit      ExceedPolicy
```

每个字段都是一个**独立的领域概念**：
- 缺 Subject 不知道"约束谁"
- 缺 Measurement 不知道"约束什么单位"
- 缺 Threshold 不知道"什么时候触发"
- 缺 Behavior 不知道"触发后做啥"

**为什么这四个不能再砍**：它们对应业务约束的四个**正交语义维度**。砍任意一个，剩下的字段都失去意义。

#### 时间类 = 时间维度（Temporal Aspect）

回答：**"这个约束在时间上怎么演化"**

```
PERIOD × MODE
  ResetPeriod  ResetMode
```

- `ResetPeriod` 是 **周期长度**（Cycle Length）
- `ResetMode` 是 **周期到期行为**（End-of-Cycle Behavior）

**为什么是两个字段而不是一个**：

它们是**正交的**——任何 Period 都可以配任何 Mode：

| | hard_reset | rollover | soft_billing | never_reset |
|---|---|---|---|---|
| monthly | ✓ 包月作废 | ✓ 滚转 | ✓ 月切账单不限准入 | ✗ 月度+不重置=矛盾 |
| daily | ✓ 日度作废 | ✓ 罕见 | ✓ 罕见 | ✗ |
| lifetime | ✗ 矛盾 | ✗ | ✗ | ✓ 预付费余额 |
| yearly | ✓ | ✓ | ✓ | ✗ |

虽然有些组合非法，但合法组合 ≥ 8 种，**合并成单字符串会损失正交性**。

#### Extras = 开闭原则的实现（Open-Closed Principle）

```go
Extras map[string]any  // 白名单 5 个 key
```

DDD 对应的是 **Specification Pattern with Parameters**——核心字段刻画 80% 通用语义，Extras 用参数化扩展刻画 20% 特殊语义。

**为什么不直接加字段**：5 种边角参数（model_scope / valid_until / period_start / rollover_max / degrade_target）每种只在 1-2 个特定模式下出现，加为顶层字段会让 80% 场景看到无意义的 nil。

**为什么不无限自由**：白名单约束保证 Extras 不会沦为"什么都往里塞"——这是 **Bounded Extension** 模式。

### 3.3 字段的领域归属与抽象层级

| 字段 | 领域概念 | 抽象层级 | DDD 模式 | 价值描述 |
|---|---|---|---|---|
| `ID` | Identity | 值对象标识 | Tracked Value Object | 配置变更追踪、幂等去重的唯一锚点 |
| `Scope` | Subject Reference | 跨聚合引用 | Reference by ID（合一字符串） | "约束作用在哪个业务实体上" |
| `Metric` | Measurement Dimension | 领域枚举 | Domain Enum | "约束的计量单位" |
| `Limit` | Constraint Quantity | 领域基础类型 | Domain Primitive | "约束的阈值数量" |
| `ExceedPolicy` | Reactive Strategy | 策略 | Strategy Pattern | "超限后的行为决策" |
| `ResetPeriod` | Time Cycle Type | 时间领域类型 | Time Domain Concept | "周期长度" |
| `ResetMode` | Lifecycle Behavior | 生命周期策略 | Strategy Pattern | "周期到期行为" |
| `Extras` | Extension Point | 开放扩展 | Open-Closed | "边角参数的统一容器" |

### 3.4 字段值的抽象层次取舍

每个字段的值都是**领域语言**（Ubiquitous Language）的反映。值的抽象高度有取舍：

#### 太抽象 → 失去业务表达力

例如曾经考虑：
- `Metric` 抽象成 `{Kind: counter|rate|resource, Unit: ...}`
  - **拒绝**：Lua 脚本和 PG 表都按字面 metric 字符串走，Kind 维度没有任何代码受益
- `ResetPeriod` + `ResetMode` 合成 `ResetSpec` 对象
  - **拒绝**：损失正交性，类型系统帮不了忙

#### 太具体 → 字段爆炸

例如曾经包含：
- `PeriodAnchor`（"1st" / "monday" / "2026-01-15"）
  - **挪到 Extras**：99% 场景默认就行
- `RolloverMax` + `RolloverTTLDays`
  - **挪到 Extras**：仅 rollover 模式下有意义
- `DegradeTarget`
  - **挪到 Extras**：仅 degrade policy 下有意义

#### 刚好的抽象层级

| 字段 | 用什么形态 | 原因 |
|---|---|---|
| `Scope` | string `"type:id"` | 类型 + 引用合一，符合"两者只一起出现"语义 |
| `Metric` | string enum | 业务术语，不再抽象 |
| `Limit` | int64 | 整数足够，不需要 Money/Quantity 对象 |
| `ExceedPolicy` | string enum + Extras | 主体行为枚举化，参数化通过 Extras |
| `ResetPeriod` | string enum + 子语法 | 主体周期枚举化，合同期用 `contract:{id}` 子语法 |
| `ResetMode` | string enum | 同上 |

### 3.5 不变性（Invariants）

QuotaRef 必须满足的领域不变量（Domain Invariants）：

```go
// 每条 QuotaRef 必须满足以下不变性
func (q QuotaRef) Validate() error {
    if q.ID == "" { return errors.New("ID required") }
    if !isValidScope(q.Scope) { return errors.New("invalid scope") }
    if !isValidMetric(q.Metric) { return errors.New("invalid metric") }
    if q.Limit < 0 { return errors.New("limit must be non-negative") }
    if !isValidResetPeriod(q.ResetPeriod) { return errors.New("invalid period") }

    // 关键：Period 与 Mode 的兼容性
    if q.ResetPeriod == "lifetime" && q.derivedResetMode() == "hard_reset" {
        return errors.New("lifetime period incompatible with hard_reset mode")
    }
    if q.ResetMode == "rollover" && !q.HasRolloverConfig() {
        return errors.New("rollover mode requires extras.rollover_max")
    }

    return nil
}
```

不变性的领域价值：
- 保证非法组合（如 `lifetime + hard_reset`）在控制面写入时就被拒绝
- 让网关侧消费时不需要兜底逻辑——已经满足前置条件

### 3.6 统一语言（Ubiquitous Language）

字段名和值是与业务侧对齐的**统一语言**。每个术语在产品/法务/研发/运营之间应有共识：

| 术语 | 业务侧含义 | 技术侧映射 |
|---|---|---|
| Scope | "这条规则约束的对象" | scope 字段 |
| Metric | "约束的度量维度（按 token / 按请求 / 按金额）" | metric 字段 |
| Limit | "上限阈值" | limit 字段 |
| Hard Reject | "拒绝服务" | exceed_policy = hard_reject |
| Degrade | "降级模型" | exceed_policy = degrade |
| Reset | "周期归零" | reset_mode = hard_reset |
| Rollover | "滚转到下期" | reset_mode = rollover |
| Lifetime | "永不归零" | reset_period = lifetime |

如果产品侧文案说"我们的滚转套餐"，研发侧应该能立刻定位到 `reset_mode = rollover`。

---

## 4. 默认值规则与领域含义

V3 设计利用默认值让常见场景配置最小化：

| 字段 | 不填时的默认 | 默认背后的领域假设 |
|---|---|---|
| `ExceedPolicy` | `hard_reject` | "超限就拒"是绝大多数业务的默认期望 |
| `ResetMode` | `lifetime → never_reset`，其他 → `hard_reset` | 周期类型暗示了归零模式（lifetime 永不归零，monthly/daily 默认归零） |

**默认值的 DDD 价值**：减少配置噪声，让 schema 反映"业务常态"——少数特殊行为才需要显式声明。

最常见的"包月套餐"配置缩到 5 字段：

```yaml
{ id: q1, scope: "tenant:t-abc", metric: token, limit: 100000000, reset_period: monthly }
```

读起来就是业务原语：**"租户 t-abc 的月度 token 上限 1 亿"**——schema 即文档。

---

## 5. Extras 白名单

Extras 是开放扩展点，但**不是无序垃圾桶**。控制面 schema 校验强制白名单：

| Key | 适用场景 | 类型 | DDD 角色 |
|---|---|---|---|
| `model_scope` | 限定计入哪些模型 | `[]string` | 主约束的范围修饰符 |
| `valid_until` | 合同期/试用期到期失效 | ISO timestamp | 时间维度的边界扩展 |
| `period_start` | 非默认周期锚点 | ISO date | 时间维度的锚点扩展 |
| `rollover_max` | 滚转上限 | int64 | ResetMode=rollover 的策略参数 |
| `degrade_target` | 降级目标模型 | string | ExceedPolicy=degrade 的策略参数 |

**为什么需要白名单**：
- 防止 Extras 演变成"什么都能塞"的反模式
- 控制面写入时强制校验，不允许的 key 直接拒绝
- 网关侧消费时类型可预期，无需兜底解析

**为什么不直接加为顶层字段**：
- `model_scope` 99% 场景为空——为 1% 场景污染顶层 schema
- `rollover_max` 仅 `rollover` 模式有意义——加为顶层会出现"非 rollover 模式下这个字段值是 nil"的尴尬
- 同理其他三个

---

## 6. 8 种付费模式的 DDD 映射

每种付费形态在最终 schema 上的领域语义解读：

### 6.1 包月套餐（用完作废）

```yaml
{ id: q1, scope: "tenant:t-abc", metric: token, limit: 100000000, reset_period: monthly }
```

**领域解读**：
- Subject = Tenant 聚合（租户级共享配额）
- Measurement = Token（按 token 计）
- Threshold = 1 亿
- Behavior（隐式 hard_reject + hard_reset）= "超限拒绝、月初归零"

### 6.2 滚转套餐

```yaml
{ id: q2, scope: "tenant:t-abc", metric: token, limit: 100000000,
  reset_period: monthly, reset_mode: rollover,
  extras: { rollover_max: 20000000 } }
```

**领域解读**：在包月基础上加 Lifecycle Strategy = Rollover；策略参数（最多滚转 2000 万）通过 Extras 表达。

### 6.3 预付费余额

```yaml
{ id: q3, scope: "account:a-1", metric: amount_usd, limit: 10000, reset_period: lifetime }
```

**领域解读**：
- Measurement 切换到 USD（量纲不同）
- Period = lifetime → 隐式 ResetMode = never_reset
- 整条规则即"预付费 1 万美元，按金额扣，不归零"

### 6.4 GPT-4o 降级

```yaml
{ id: q4, scope: "account:a-1", metric: token, limit: 1000000,
  exceed_policy: degrade, reset_period: monthly,
  extras: { model_scope: ["gpt-4o"], degrade_target: "gpt-4o-mini" } }
```

**领域解读**：
- 主约束：账号月度 GPT-4o token = 100 万
- 范围修饰：仅 GPT-4o 计入（model_scope）
- 行为策略：超限降级（exceed_policy = degrade）
- 策略参数：降到 gpt-4o-mini（degrade_target）

### 6.5 合同期

```yaml
{ id: q5, scope: "tenant:t-abc", metric: token, limit: 100000000, reset_period: monthly,
  extras: { period_start: "2026-01-15", valid_until: "2026-07-15T00:00:00+08:00" } }
```

**领域解读**：
- 周期类型还是 monthly（每月 1 亿）
- 周期锚点变更为 1/15（合同起算日）
- 整体规则失效时间 7/15（合同结束）

### 6.6 后付费按量

```yaml
{ id: q6, scope: "app:app-1", metric: token, limit: 0,
  exceed_policy: record_only, reset_period: monthly, reset_mode: soft_billing }
```

**领域解读**：
- Limit = 0 表示"无硬上限"
- ExceedPolicy = record_only 表示"不拒绝，仅记录用量"
- ResetMode = soft_billing 表示"周期切片仅用于出账单，不重置"

### 6.7 RPM 限速

```yaml
{ id: q7, scope: "key:k-1", metric: rpm, limit: 60, reset_period: daily }
```

**领域解读**：在 Key 维度按 RPM 计量，每日重置——本质是 daily 滚动的 hard_reset。

### 6.8 并发限额

```yaml
{ id: q8, scope: "key:k-1", metric: cc, limit: 10, reset_period: lifetime }
```

**领域解读**：
- Measurement = cc（concurrent connections）—— 资源型计数，不是累计型
- Period = lifetime 反映"并发不存在归零概念"

---

## 7. 设计哲学总结

### 7.1 三个核心原则

1. **每个字段必须有不可替代的核心理由**
   - 通过"非要这个字段不可吗"反复审视
   - 价值不充分的字段砍掉或移到 Extras

2. **正交分类避免概念混淆**
   - 基础（身份）/ 空间（业务约束）/ 时间（生命周期）三个独立维度
   - 同一维度内的字段不互相替代

3. **抽象有边界，过度抽象同样有害**
   - Metric 不抽象为 Kind+Unit（无代码受益）
   - Period+Mode 不合并为单字符串（损失正交）
   - 在"够用"和"过度抽象"之间找平衡点

### 7.2 DDD 核心运用

- **Aggregate Root**：KeyMeta，QuotaRef 是其内部 Value Object
- **Tracked Value Object**：QuotaRef 带 ID 用于变更追踪
- **Reference by ID**：跨聚合（Tenant/Account/App）用字符串引用而非对象引用
- **Strategy Pattern**：ExceedPolicy / ResetMode 都是策略
- **Domain Invariants**：Period 与 Mode 兼容性等约束在写入时校验
- **Bounded Extension**：Extras 用白名单约束扩展边界
- **Ubiquitous Language**：字段名和枚举值与业务术语一一对应

### 7.3 演进的元教训

**字段数量不是越多越好**——多字段意味着：
- 更多 nil 状态
- 更多兼容性 check
- 更多文档负担
- 更多控制面 schema 校验代价

**最少字段原则**（Minimal Sufficient Schema）—— 满足业务能力的最少字段集合。每加一个字段都必须证明它**不可替代**。

---

## 8. 后续工作

### 8.1 落地清单

- [ ] `internal/model/quota.go` 替换 QuotaRef 定义为 V3 schema
- [ ] `internal/model/keymeta.go` 顶层增加 `Timezone` 字段
- [ ] `internal/auth/quota_admission.go` Lua 脚本支持 Scope 单字符串拼 Redis Key
- [ ] `internal/auth/period_id.go` `ComputePeriodID(period, anchor, tz, t)` 实现
- [ ] `internal/auth/quota_validator.go`（新建）实现 V3 schema 不变性校验
- [ ] 控制面 `tokenplatform-control-server/internal/compiler/keymeta.go` 同步生成新格式 Redis Key
- [ ] 控制面 schema validation 强制 Extras 白名单
- [ ] 单元测试覆盖 8 种付费模式

### 8.2 关联文档

| 文档 | 关系 |
|---|---|
| `docs/配额闭环与多维配额落地设计_2026-05-06.md` | 多维配额功能维度（做什么） |
| `docs/配额数据生命周期与治理_2026-05-06.md` | 配额数据生命周期（怎么活） |
| `docs/网关数据分层与三侧梳理_2026-05-06.md` | 网关数据全景 |
| `tokenplatform-control-server/docs/控制面详细架构设计文档.md` | 控制面侧 keymeta_compiler |

---

## 附录：V1 → V2 → V3 字段表

| 字段 | V1 | V2 | V3 |
|---|---|---|---|
| `id` | ✓ | ✓ | ✓ |
| `name` | ✓ | ✗ | ✗ |
| `enabled` | ✓ | ✓ | ✗ |
| `version` | ✓ | ✗ | ✗ |
| `priority` | ✓ | ✓ | ✗ |
| `created_at` / `updated_at` | ✓ | ✗ | ✗ |
| `scope` | ✓ | ✓ | ✓（与 scope_id 合并）|
| `scope_id` | ✓ | ✓ | ✗（合入 scope）|
| `model_scope` | ✓ | ✓ | ✗（移到 Extras）|
| `metric` | ✓ | ✓ | ✓ |
| `limit_value` / `limit` | ✓ | ✓ | ✓（重命名 limit）|
| `on_exceed` / `exceed_policy` | ✓ | ✓ | ✓（重命名）|
| `degrade_target` | ✓ | ✗ | ✗（Extras） |
| `reset_period` | ✓ | ✓ | ✓ |
| `reset_mode` | ✓ | ✓ | ✓（可省）|
| `period_anchor` | ✓ | ✗ | ✗（Extras） |
| `timezone` | ✓ | ✓ | ✗（上提到 KeyMeta）|
| `rollover_max` | ✓ | ✗ | ✗（Extras） |
| `rollover_ttl_days` | ✓ | ✗ | ✗（Extras） |
| `effective_from` | ✓ | ✗ | ✗ |
| `effective_until` / `valid_until` | ✓ | ✓ | ✗（Extras） |
| `extras` | — | ✓ | ✓ |
| **合计** | **22** | **13** | **7+1** |
