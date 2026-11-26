# control-server 资源控制基座设计

更新时间：2026-05-07

> 本文聚焦 `tokenplatform-control-server` 底层应该具备的“资源控制基座”。
>
> 字段、枚举、合法组合矩阵、统一校验口径，以 `docs/统一Policy字段枚举与校验总表_2026-05-07.md` 为准。
>
> 核心结论：
> - control-server 不应直接围绕网关字段建模
> - 上层各类付费业务不应直接产出 `EffectivePolicy`
> - control-server 应先把商业语义收敛成一层稳定的“资源控制能力”
> - 最后再由 compiler 翻译成网关使用的资源控制原语

本文解决 4 个问题：

1. control-server 底层应该分几层
2. 哪一层承接上层各类付费业务
3. 哪一层作为稳定基座
4. 如何翻译成网关可执行的 `EffectivePolicy`

---

## 1. 为什么必须有基座层

如果 control-server 没有“资源控制基座”，通常会滑向两种坏结果。

### 1.1 坏结果一：上层业务直接耦合网关字段

例如上层页面或后端服务直接配置：

- `pending_key`
- `settled_key`
- `lease_ttl`
- `window`
- `period_id`

问题：

- 商业语义和运行时细节混在一起
- 网关执行模型一变，控制面和前端全部要跟着改
- 采购、销售、财务、运营侧很难理解这些字段

### 1.2 坏结果二：每种付费模式各写一套逻辑

例如：

- 月包一套
- 年包一套
- 预付费一套
- 后付费一套
- 并发控制一套
- 限流一套

问题：

- 代码会变成“产品分支集合”
- 发布、查询、回滚、审计都无法统一
- 新增一个模式要改 DB、接口、前端、compiler、网关多处逻辑

### 1.3 正确方向

正确方向应该是：

- 上层业务先表达“卖的是什么”
- control-server 基座把它翻译成“具备什么资源控制能力”
- 再由 compiler 翻译成“网关该怎么执行”

也就是：

```text
商业语义 -> 权益语义 -> 资源控制能力 -> 网关原语
```

---

## 2. control-server 的四层模型

我建议 control-server 明确分成 4 层。

### 2.0 本次实施范围

本次按“一次性把控制抽象整利索”的目标执行，范围锁定为四层全部建：

- 第一层：商业业务层
- 第二层：权益归一层
- 第三层：资源控制基座层
- 第四层：网关原语层

但四层里最需要先稳定的是第三层 capability 层，因为它是：

- 上承商业/权益
- 下接 compiler / gateway primitive

所以实施顺序上仍然建议“先稳 capability，再反推上层对象和下游原语”，而不是四层并行自由发散。

### 2.1 第一层：商业业务层

回答：

- 卖的是什么
- 签的是什么
- 给谁卖
- 怎么计费

典型对象：

- `CommercialPlan`
- `CommercialOffer`
- `Contract`
- `BillingRule`
- `EntitlementTemplate`

这一层是“业务世界”的语言，不应该出现：

- Redis key
- pending / settled
- lease
- period_id
- Lua

#### 示例

“OpenAI 月包 1 亿 token”

商业语义可以表达为：

- 套餐类型：月包
- 厂商：OpenAI
- 计量单位：token
- 额度：1 亿
- 超限策略：拒绝

### 2.2 第二层：权益归一层

回答：

- 某个主体到底获得了什么控制权益
- 这些权益在什么范围、什么时间内生效

这一层开始脱离“商品”视角，进入“系统应该授予什么能力”的视角。

推荐对象：

- `Entitlement`
- `ControlGrant`

#### 示例结构

```go
type ControlGrant struct {
    GrantID           string
    OwnerType         string         // tenant / workspace / provider / provider_account
    OwnerID           string
    ResourceType      string         // token / request / amount_usd / cc / rpm / tpm
    ControlIntent     string         // cutoff / record / degrade / concurrency / rate_limit
    LimitValue        *int64
    Unlimited         bool
    EffectiveFrom     time.Time
    EffectiveTo       *time.Time
    ScopeSelectors    []ScopeSelector
    CommercialContext map[string]any
}
```

这一层仍然不是网关原语，但已经开始稳定。

### 2.3 第三层：资源控制基座层

这是本文最核心的一层。

回答：

- 系统最终要授予网关哪些“标准化控制能力”
- 这些能力如何稳定承接未来各种付费形态

这一层建议定义成少量强类型 capability，而不是无限制的 `map[string]any`。

我建议先固定 4 类：

- `QuotaCapability`
- `BudgetCapability`
- `ConcurrencyCapability`
- `RateLimitCapability`

这是 control-server 的真正基座。

### 2.4 第四层：网关原语层

回答：

- 网关热路径要如何执行这些能力

输出对象：

- `EffectivePolicy[]`

这是给 gateway 的运行时合同，不应该反向污染上层商业建模。

---

## 3. 资源控制基座应该长什么样

### 3.1 设计目标

基座层必须满足：

1. 能承接大多数付费模式
2. 字段稳定，不频繁随产品文案变化
3. 可直接编译成网关原语
4. 便于列表、发布、审计、回滚
5. 不泄漏网关热路径实现细节

### 3.2 四类标准能力

#### 3.2.1 QuotaCapability

适合：

- 月包 token
- 日请求额度
- 年度资源总量
- 一次性试用额度
- 合同期总额

建议结构：

```go
type QuotaCapability struct {
    CapabilityID    string
    SubjectType     string
    SubjectID       string
    Metric          string
    Mode            string      // cutoff / record / degrade
    LimitValue      *int64
    Unlimited       bool
    PeriodKind      string      // daily / monthly / yearly / lifetime / contract
    PeriodAnchor    *string
    EffectiveFrom   *time.Time
    EffectiveTo     *time.Time
    ModelScope      []string
    DegradeTarget   *string
    RolloverMax     *int64
    RolloverTTLDays *int
}
```

字段解释：

- `SubjectType/SubjectID`：这条能力约束谁
- `Metric`：按什么资源计量
- `Mode`：超限后怎么控制
- `PeriodKind`：账期/周期语义
- `ModelScope`：仅统计某些模型
- `DegradeTarget`：仅 `degrade` 模式下有意义

#### 3.2.2 BudgetCapability

适合：

- provider 月度采购预算
- provider_account 余额池
- 后付费按量记账

建议结构：

```go
type BudgetCapability struct {
    CapabilityID  string
    SubjectType   string        // provider / provider_account
    SubjectID     string
    Metric        string        // token / amount_usd
    Mode          string        // cutoff / record
    LimitValue    *int64
    Unlimited     bool
    PeriodKind    string        // monthly / lifetime / contract
    EffectiveFrom *time.Time
    EffectiveTo   *time.Time
}
```

这类能力和 quota 很像，但业务归属不同：

- quota 更偏“用户侧/租户侧权益”
- budget 更偏“采购侧/供应侧控制”

#### 3.2.3 ConcurrencyCapability

适合：

- provider 并发上限
- model 并发上限
- tenant 并发上限
- app 并发上限

建议结构：

```go
type ConcurrencyCapability struct {
    CapabilityID string
    SubjectType  string
    SubjectID    string
    Metric       string   // cc
    LimitValue   int64
    LeaseTTL     string
    ModelScope   []string
    EffectiveFrom *time.Time
    EffectiveTo   *time.Time
}
```

这里不要引入 `reset_period`，因为它不是累计型语义。

#### 3.2.4 RateLimitCapability

适合：

- key 级 RPM
- model 级 TPM
- provider_account QPS

建议结构：

```go
type RateLimitCapability struct {
    CapabilityID string
    SubjectType  string
    SubjectID    string
    Metric       string   // rpm / tpm / request
    LimitValue   int64
    Window       string   // 1s / 60s / 1m / 1h
    Burst        *int64
    EffectiveFrom *time.Time
    EffectiveTo   *time.Time
}
```

---

## 4. 资源控制基座与上层商业语义的关系

### 4.1 一种商业模式，不等于一种 capability

同一个商业模式可以映射成一个或多个 capability。

例如“年包 + 月度限速”：

- 一条 `QuotaCapability`
  - 年度 token 总额
- 一条 `RateLimitCapability`
  - 月度或分钟级速率限制

所以商业模式不是运行时控制模型。

### 4.2 一个 capability 也可以服务多种商业模式

例如：

- 试用额度
- 赠送额度
- 月包额度
- 合同总额

都可以收敛成 `QuotaCapability`，只是：

- `PeriodKind`
- `EffectiveTo`
- `LimitValue`
- `Mode`

不同。

### 4.3 关键分工

- 商业业务层负责“解释业务”
- capability 层负责“归一控制能力”
- compiler 层负责“翻译成网关原语”

---

## 5. 从基座到网关原语的翻译

### 5.1 翻译目标

网关只认少量原语：

- `quota`
- `budget`
- `concurrency`
- `rate_limit`

以及少量执行语义：

- `hard_cutoff`
- `accumulate_record`
- `degrade`
- `lease`
- `window_reject`

### 5.2 compiler 输入输出

#### 输入

- `QuotaCapability`
- `BudgetCapability`
- `ConcurrencyCapability`
- `RateLimitCapability`

#### 输出

- `EffectivePolicy[]`

### 5.3 映射规则

#### QuotaCapability -> EffectivePolicy

| Capability 字段 | Policy 字段 |
|---|---|
| `SubjectSide` | `subject_side` |
| `SubjectType` | `scope` |
| `SubjectID` | `scope_id` |
| `Metric` | `metric` |
| `Mode=cutoff` | `policy_type=quota`, `control_semantic=hard_cutoff` |
| `Mode=record` | `policy_type=quota`, `control_semantic=accumulate_record` |
| `Mode=degrade` | `policy_type=quota`, `control_semantic=degrade` |
| `PeriodKind` | `period_kind` |
| `LimitValue` | `limit_value` |
| `Unlimited` | `unlimited` |
| `DegradeTarget` | `meta.degrade_target` |
| `ModelScope` | `conditions.models` 或 `meta.model_scope` |

特殊规则：

- `RolloverMax` / `RolloverTTLDays`
  - 编译到 `meta.rollover_enabled / meta.rollover_max / meta.rollover_ttl_days`
  - 仍由 `policy_type=quota` + `control_semantic=hard_cutoff` 承载
- `PeriodKind=contract`
  - 编译到 `period_kind=contract`
  - 补充 `meta.contract_id / meta.contract_end_at`
- `Mode=record`
  - 若业务上叫“soft_billing”，统一映射为 `control_semantic=accumulate_record`
  - 不再把 `soft_billing` 单独升格为新的原语类型

#### BudgetCapability -> EffectivePolicy

| Capability 字段 | Policy 字段 |
|---|---|
| `SubjectSide` | `subject_side` |
| `SubjectType` | `scope` |
| `SubjectID` | `scope_id` |
| `Metric` | `metric` |
| `Mode=cutoff` | `policy_type=budget`, `control_semantic=hard_cutoff` |
| `Mode=record` | `policy_type=budget`, `control_semantic=accumulate_record` |
| `Mode=degrade` | `policy_type=budget`, `control_semantic=degrade` |
| `PeriodKind` | `period_kind` |
| `LimitValue` | `limit_value` |
| `Unlimited` | `unlimited` |

特殊规则：

- 后付费按量 = `Mode=record` + `Unlimited=true`
- 合同期采购预算 = `PeriodKind=contract` + `meta.contract_id`

#### ConcurrencyCapability -> EffectivePolicy

| Capability 字段 | Policy 字段 |
|---|---|
| `SubjectSide` | `subject_side` |
| `SubjectType` | `scope` |
| `SubjectID` | `scope_id` |
| `Metric=cc` | `metric=cc` |
| `LimitValue` | `limit_value` |
| `LeaseTTL` | `meta.lease_ttl` |
| 固定映射 | `policy_type=concurrency`, `control_semantic=lease` |

#### RateLimitCapability -> EffectivePolicy

| Capability 字段 | Policy 字段 |
|---|---|
| `SubjectSide` | `subject_side` |
| `SubjectType` | `scope` |
| `SubjectID` | `scope_id` |
| `Metric` | `metric` |
| `LimitValue` | `limit_value` |
| `Window` | `window` |
| 固定映射 | `policy_type=rate_limit`, `control_semantic=window_reject` |

### 5.3.1 `PolicyType` 与 `ControlSemantic` 合法组合矩阵

为了避免 capability 能配、compiler 能编、gateway 却无法稳定执行，第一版只允许以下组合：

| `PolicyType` | 合法 `ControlSemantic` |
|---|---|
| `quota` | `hard_cutoff` / `accumulate_record` / `degrade` |
| `budget` | `hard_cutoff` / `accumulate_record` / `degrade` |
| `concurrency` | `lease` |
| `rate_limit` | `window_reject` / `degrade` |

control-server 草稿校验、compiler 编译校验、gateway 加载校验都要复用同一张矩阵。

### 5.3.2 RuntimeKeys 分层

`RuntimeKeys` 继续保留为统一运行时合同的一部分，但 control-server 只负责生成逻辑 key 的 `family + suffix` 模板，不负责携带 `gw2:` 前缀。

约定如下：

- quota -> `family=quota`
- budget -> `family=budget`
- concurrency -> `family=cc`
- rate_limit -> `family=rl`

例如：

- `pending_suffix = {scope}:{scope_id}:{metric}:{period_id}:pending`
- `settled_suffix = {scope}:{scope_id}:{metric}:{period_id}:settled`
- `count_suffix = {scope}:{scope_id}:{metric}:{window}:{window_id}`
- `lease_suffix = {scope}:{scope_id}:{metric}:lease:{holder_id}`

最终 Redis key 由 gateway `KeyBuilder` 统一拼成 `gw2:{family}:{suffix}`。

### 5.4 统一命名说明

本方案中：

- `QuotaRef` 是旧文档中的演化期命名
- `QuotaCapability` 是 control-server 基座层命名
- `EffectivePolicy` 是网关运行时命名

从本方案开始，control-server 侧统一使用 `*Capability`，不再把 `QuotaRef` 作为控制面目标命名。

---

## 6. 典型业务如何落到基座

### 6.1 OpenAI 月包 1 亿 token

商业语义：

- OpenAI 月包
- 总额度 1 亿 token
- 超限拒绝

基座表达：

```yaml
type: QuotaCapability
subject_side: procurement
subject_type: provider
subject_id: openai
metric: token
mode: cutoff
limit_value: 100000000
period_kind: monthly
```

网关原语：

```yaml
policy_type: quota
control_semantic: hard_cutoff
subject_side: procurement
scope: provider
scope_id: openai
metric: token
period_kind: monthly
limit_value: 100000000
```

### 6.2 Anthropic 后付费按量

商业语义：

- 按量后付费
- 不拦截，只记账

基座表达：

```yaml
type: BudgetCapability
subject_side: procurement
subject_type: provider
subject_id: anthropic
metric: token
mode: record
unlimited: true
period_kind: monthly
```

网关原语：

```yaml
policy_type: budget
control_semantic: accumulate_record
subject_side: procurement
scope: provider
scope_id: anthropic
metric: token
unlimited: true
period_kind: monthly
enforcement_mode: record_only
```

### 6.3 GLM 并发 50

商业语义：

- GLM 全局同时最多 50 并发

基座表达：

```yaml
type: ConcurrencyCapability
subject_side: procurement
subject_type: provider
subject_id: glm
metric: cc
limit_value: 50
lease_ttl: 120s
```

网关原语：

```yaml
policy_type: concurrency
control_semantic: lease
subject_side: procurement
scope: provider
scope_id: glm
metric: cc
limit_value: 50
meta:
  lease_ttl: 120s
```

### 6.4 租户级 RPM 60

商业语义：

- 某租户每分钟最多 60 次请求

基座表达：

```yaml
type: RateLimitCapability
subject_side: user
subject_type: tenant
subject_id: tenant-a
metric: rpm
limit_value: 60
window: 60s
```

网关原语：

```yaml
policy_type: rate_limit
control_semantic: window_reject
subject_side: user
scope: tenant
scope_id: tenant-a
metric: rpm
window: 60s
limit_value: 60
```

---

## 7. control-server 内部分层建议

建议目录结构这样拆。

```text
internal/
  domain/
    commercial/
      plan.go
      contract.go
      entitlement.go
    capability/
      quota_capability.go
      budget_capability.go
      concurrency_capability.go
      rate_limit_capability.go
  mapper/
    commercial_to_capability.go
  compiler/
    capability_to_policy.go
    runtime_key_builder.go
    policy_validator.go
  service/
    policy_publish_service.go
    policy_query_service.go
```

### 7.1 domain/commercial

承接：

- 套餐
- 合同
- 试用
- 采购方案
- 价格与规则

### 7.2 domain/capability

承接：

- 统一资源控制能力

这是底层稳定基座。

### 7.3 mapper

负责：

- 商业语义 -> capability

这是业务变化最频繁的一层。

### 7.4 compiler

负责：

- capability -> `EffectivePolicy`

这是对 gateway 的适配层。

---

## 8. DB 设计建议

### 8.1 不建议只存 `EffectivePolicy`

如果 DB 只存网关原语，会有两个问题：

1. 丢失商业语义，后续页面难回显
2. 网关原语一变，历史数据难演进

### 8.2 建议至少存三类数据

#### 1. 商业对象

例如：

- `commercial_plans`
- `contracts`
- `entitlements`

#### 2. capability 对象

例如：

- `control_capabilities`

建议字段：

- `id`
- `capability_type`
- `subject_side`
- `subject_type`
- `subject_id`
- `metric`
- `mode`
- `limit_value`
- `unlimited`
- `period_kind`
- `conditions_json`
- `meta_json`
- `status`
- `version`

`subject_side` 固定枚举：

- `user`
- `procurement`
- `platform`

#### 3. 编译产物

例如：

- `compiled_policies`

建议字段：

- `id`
- `capability_id`
- `policy_json`
- `schema_version`
- `compiled_at`
- `compiler_version`

这样好处是：

- 上层页面回显看商业对象或 capability
- 对 gateway 发布看 compiled policy
- 历史可追溯

---

## 9. 发布链路建议

建议发布分两步：

### 9.1 先固化 capability

用户或管理员在页面上配置后：

1. 写商业对象
2. 映射生成 capability
3. capability 入库

### 9.2 再发布 compiled policy

发布动作时：

1. 读取 capability
2. 编译成 `EffectivePolicy[]`
3. 写 `compiled_policies`
4. 写 `KeyMeta.Policies`
5. 发布 Redis / PubSub

这样分离后，控制面就具备：

- 草稿态 capability
- 已发布 capability 版本
- 已发布 policy 快照

### 9.3 基座层验收口径

为了和主方案、详细设计稿、三仓实施清单保持一致，基座层至少要满足以下验收口径：

1. capability -> `EffectivePolicy` 的 compiler golden tests 覆盖 `quota / budget / concurrency / rate_limit`
2. `PolicyType + ControlSemantic` 合法组合矩阵在草稿校验、编译校验、gateway 加载校验三处一致
3. `subject_side` 能贯通 draft、DB、snapshot、publish、list/filter
4. `RuntimeKeys` 只下发 `family + suffix`，不把 `gw2:` 前缀泄漏进 control-server 领域模型
5. 至少覆盖 8 类主场景：月包、日包、生命周期包、合同期、rollover、soft_billing、provider budget、model/provider rate limit

---

## 10. 最终建议

control-server 底层应该明确承担这个角色：

- **不是网关字段录入器**
- **不是套餐页面拼接器**
- **而是“商业控制语义 -> 资源控制能力 -> 网关原语”的翻译中枢**

一句话总结这套设计：

```text
上层各类付费业务，先落到 control-server 的资源控制基座，
再由 compiler 翻译成 gateway 可执行的资源控制原语。
```

因此，control-server 最值得优先建设的，不是某个单独页面，也不是某个单独接口，而是这两项底层能力：

1. **商业语义归一到 capability 的能力**
2. **capability 编译成 `EffectivePolicy` 的能力**

只要这两层稳住了，后续月包、预付费、后付费、合同总额、并发、限流、降级等模式，才能真正被统一承接。
