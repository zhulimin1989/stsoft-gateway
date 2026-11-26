# control-server Policy基座详细设计稿

更新时间：2026-05-07

> 本文是 `docs/control-server资源控制基座设计_2026-05-07.md` 的落地稿。
>
> 字段、枚举、合法组合矩阵、统一校验口径，以 `docs/统一Policy字段枚举与校验总表_2026-05-07.md` 为准。
>
> 目标是把 control-server 的资源控制基座进一步细化到可开发级别，覆盖：
> - 分层后的核心对象
> - DB 表设计建议
> - Go struct 建议
> - compiler 输入输出
> - 发布链路
> - API/DTO 设计

本文默认 control-server 最终要承接三类来源：

1. 采购侧控制
2. 用户侧/租户侧控制
3. 平台侧默认控制

并最终统一编译成 gateway 可消费的 `EffectivePolicy[]`。

---

## 1. 总体分层落地

建议 control-server 内部分成 5 层：

```text
Presentation
  -> Application Service
    -> Commercial Domain
      -> Capability Domain
        -> Policy Compiler
          -> Publish Adapter (DB / Redis / PubSub)
```

对应职责：

- `Presentation`
  - 接口入参、页面 DTO、权限校验
- `Application Service`
  - 编排草稿、保存、发布、回滚、查询
- `Commercial Domain`
  - 套餐、合同、权益、业务规则
- `Capability Domain`
  - 统一资源控制能力基座
- `Policy Compiler`
  - capability -> `EffectivePolicy[]`
- `Publish Adapter`
  - 写 DB、Redis、PubSub

### 1.1 本次交付范围

本轮按“全栈四层一次性理顺”执行，不再把商业/权益层完全排除在范围外。

本次必须交付：

1. `commercial_plans`
2. `commercial_contracts`
3. `entitlements`
4. `control_capabilities`
5. `compiled_policy_snapshots`
6. capability -> `EffectivePolicy[]`
7. publish / preview / history

但实现优先级仍然应分层：

1. 先锁定 capability 与 compiler 合同
2. 再把 commercial / contract / entitlement 的最小闭环接上
3. 最后再补充完整的 UI、查询、历史、回滚细节

这样既满足“一次性把四层建起来”，也避免从商业对象开始失控扩散。

---

## 2. 核心对象关系

建议明确这 6 个核心对象：

### 2.1 CommercialPlan

表示商业层套餐/商品模板。

例子：

- `openai_monthly_pack`
- `anthropic_payg`
- `glm_global_cc_pack`

特点：

- 偏模板
- 可复用
- 不直接绑定最终 subject

### 2.2 Contract

表示签约或生效载体。

例子：

- 某租户购买某套餐
- 某采购账号签约某 provider 月度预算

特点：

- 有明确生效/失效时间
- 有签约对象
- 有业务归属

### 2.3 Entitlement

表示某主体最终拿到了什么权益。

例子：

- tenant-a 在 2026-05 ~ 2026-08 拥有某 token 额度
- provider=openai 在 2026-05 拥有采购 token 预算

特点：

- 连接商业世界与能力世界
- 可以看作“已展开的权益实例”

### 2.4 ControlCapability

表示标准化控制能力。

分为：

- `QuotaCapability`
- `BudgetCapability`
- `ConcurrencyCapability`
- `RateLimitCapability`

这是 control-server 最重要的基座层。

### 2.5 CompiledPolicySnapshot

表示 capability 编译后的网关原语快照。

特点：

- 保留历史
- 可审计
- 可比较 diff

### 2.6 PublishRecord

表示一次发布动作。

特点：

- 有发布人
- 有发布时间
- 有发布批次
- 有影响范围

---

## 3. DB 表设计建议

这里给的是“建议结构”，不是强制一模一样照抄。重点是职责边界。

### 3.1 `commercial_plans`

存套餐/商品模板。

建议字段：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | uuid | 主键 |
| `plan_code` | varchar | 稳定业务编码 |
| `plan_name` | varchar | 展示名 |
| `plan_type` | varchar | monthly_pack / payg / prepaid / contract_pack |
| `billing_mode` | varchar | prepaid / postpaid / hybrid |
| `currency` | varchar | USD / CNY |
| `config_json` | jsonb | 商业配置原文 |
| `status` | varchar | draft / active / archived |
| `created_by` | varchar | 创建人 |
| `created_at` | timestamptz | 创建时间 |
| `updated_at` | timestamptz | 更新时间 |

用途：

- 保存商业模板
- 前端回显套餐定义
- 不直接给网关消费

### 3.2 `commercial_contracts`

存签约/归属关系。

建议字段：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | uuid | 主键 |
| `contract_code` | varchar | 合同号/协议号 |
| `party_type` | varchar | tenant / provider_account / platform |
| `party_id` | varchar | 对应主体 ID |
| `plan_id` | uuid | 关联 `commercial_plans.id` |
| `effective_from` | timestamptz | 生效时间 |
| `effective_to` | timestamptz | 失效时间 |
| `status` | varchar | draft / active / expired / terminated |
| `metadata_json` | jsonb | 附加业务信息 |
| `created_by` | varchar | 创建人 |
| `created_at` | timestamptz | 创建时间 |
| `updated_at` | timestamptz | 更新时间 |

用途：

- 承接合同/购买关系
- entitlement 生成来源

### 3.3 `entitlements`

存“已授予的权益”。

建议字段：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | uuid | 主键 |
| `entitlement_code` | varchar | 权益编码 |
| `source_type` | varchar | plan / contract / manual |
| `source_id` | uuid | 来源 ID |
| `owner_type` | varchar | tenant / workspace / provider / provider_account |
| `owner_id` | varchar | 主体 ID |
| `status` | varchar | draft / active / suspended / revoked |
| `effective_from` | timestamptz | 生效时间 |
| `effective_to` | timestamptz | 失效时间 |
| `commercial_context_json` | jsonb | 原始商业上下文 |
| `created_by` | varchar | 创建人 |
| `created_at` | timestamptz | 创建时间 |
| `updated_at` | timestamptz | 更新时间 |

用途：

- 作为 capability 的上游来源
- 查询“谁当前拥有哪些权益”

### 3.4 `control_capabilities`

这是最关键的一张表。

建议字段：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | uuid | 主键 |
| `capability_code` | varchar | 稳定编码 |
| `capability_type` | varchar | quota / budget / concurrency / rate_limit |
| `source_type` | varchar | entitlement / manual / system_default |
| `source_id` | uuid | 来源 ID |
| `subject_side` | varchar | user / procurement / platform |
| `subject_type` | varchar | key / app / tenant / provider / provider_account / model |
| `subject_id` | varchar | 主体 ID |
| `metric` | varchar | token / request / amount_usd / cc / rpm / tpm |
| `control_mode` | varchar | cutoff / record / degrade / concurrency / rate_limit |
| `limit_value` | bigint | 阈值 |
| `unlimited` | boolean | 是否无硬上限 |
| `period_kind` | varchar | daily / monthly / yearly / lifetime / contract |
| `window_value` | varchar | 速率窗口，如 `60s` |
| `conditions_json` | jsonb | model_scope / protocol / call_type 等 |
| `meta_json` | jsonb | degrade_target / lease_ttl / rollover_max 等 |
| `priority` | int | 编译优先级，可选 |
| `lifecycle_state` | varchar | draft / published / superseded / archived |
| `version` | int | 版本号 |
| `publish_result` | varchar | pending / success / failed / rollbacked |
| `published_at` | timestamptz | 发布时间 |
| `published_by` | varchar | 发布人 |
| `created_by` | varchar | 创建人 |
| `created_at` | timestamptz | 创建时间 |
| `updated_at` | timestamptz | 更新时间 |
| `deleted_at` | timestamptz | 软删除 |

建议索引：

- `(capability_type, subject_side, subject_type, subject_id, lifecycle_state)`
- `(publish_result, lifecycle_state)`
- `(source_type, source_id)`
- `(capability_code, version)` 唯一

### 3.5 `compiled_policy_snapshots`

存 capability 编译后的快照。

建议字段：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | uuid | 主键 |
| `capability_id` | uuid | 关联 capability |
| `schema_version` | int | 当前固定为 2 |
| `compiler_version` | varchar | 编译器版本 |
| `policy_json` | jsonb | 单条或多条 `EffectivePolicy[]` |
| `policy_hash` | varchar | 内容 hash |
| `created_at` | timestamptz | 生成时间 |
| `created_by` | varchar | 生成人 |

用途：

- 发布前预览
- 发布后审计
- 版本回滚

### 3.6 `policy_publish_records`

存发布动作日志。

建议字段：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | uuid | 主键 |
| `publish_batch_id` | varchar | 一次发布批次 ID |
| `target_type` | varchar | keymeta / tenant / platform |
| `target_id` | varchar | 目标 ID |
| `capability_id` | uuid | 来源 capability |
| `snapshot_id` | uuid | 编译快照 |
| `schema_version` | int | 2 |
| `status` | varchar | success / failed / rollbacked |
| `error_message` | text | 失败原因 |
| `published_by` | varchar | 发布人 |
| `published_at` | timestamptz | 发布时间 |
| `metadata_json` | jsonb | 附加信息 |

### 3.7 `policy_publish_locks`

存持久发布锁。

建议字段：

| 字段 | 类型 | 说明 |
|---|---|---|
| `id` | uuid | 主键 |
| `lock_scope` | varchar | capability / target / batch |
| `lock_key` | varchar | 锁对象 |
| `locked_by` | varchar | 操作人 |
| `locked_at` | timestamptz | 锁定时间 |
| `released_at` | timestamptz | 释放时间 |
| `status` | varchar | locked / released |

说明：

- DB 持久锁为准
- Redis 锁只能当辅助锁

### 3.8 DB -> KeyMeta 数据流转

control-server 到 gateway 的主数据流必须明确为：

```text
control_capabilities
    -> compiler
compiled_policy_snapshots
    -> publish service
KeyMeta.Policies (Redis gw:keymeta)
    -> gateway PolicyResolver
gateway runtime evaluation
```

约束：

1. `control_capabilities` 是 compiler 的唯一输入源
2. `compiled_policy_snapshots` 是发布前后都可审计的中间快照
3. gateway 不直接读取 control-server 的业务表
4. gateway 入口永远是 `KeyMeta.Policies`

---

## 4. Go struct 设计建议

下面是建议结构，用于指导 control-server 内部代码组织。

### 4.1 Commercial 层

```go
type CommercialPlan struct {
    ID          string
    PlanCode    string
    PlanName    string
    PlanType    string
    BillingMode string
    Currency    string
    Config      map[string]any
    Status      string
}

type CommercialContract struct {
    ID            string
    ContractCode  string
    PartyType     string
    PartyID       string
    PlanID        string
    EffectiveFrom time.Time
    EffectiveTo   *time.Time
    Status        string
    Metadata      map[string]any
}
```

### 4.2 Entitlement 层

```go
type Entitlement struct {
    ID                string
    EntitlementCode   string
    SourceType        string
    SourceID          string
    OwnerType         string
    OwnerID           string
    EffectiveFrom     time.Time
    EffectiveTo       *time.Time
    Status            string
    CommercialContext map[string]any
}
```

### 4.3 Capability 层

建议先定义一个公共头：

```go
type CapabilityBase struct {
    ID            string
    CapabilityCode string
    CapabilityType string
    SourceType    string
    SourceID      string
    SubjectSide   string
    SubjectType   string
    SubjectID     string
    Metric        string
    LifecycleState string
    PublishResult  string
    Version       int
    Conditions    PolicyConditions
    Meta          map[string]any
}
```

```go
type PolicyConditions struct {
    Models        []string `json:"models,omitempty"`
    Providers     []string `json:"providers,omitempty"`
    Protocols     []string `json:"protocols,omitempty"`
    CallTypes     []string `json:"call_types,omitempty"`
    EffectiveFrom string   `json:"effective_from,omitempty"`
    EffectiveTo   string   `json:"effective_to,omitempty"`
}
```

然后定义 4 类 capability。

#### QuotaCapability

```go
type QuotaCapability struct {
    CapabilityBase
    Mode            string
    LimitValue      *int64
    Unlimited       bool
    PeriodKind      string
    PeriodAnchor    *string
    EffectiveFrom   *time.Time
    EffectiveTo     *time.Time
    ModelScope      []string
    DegradeTarget   *string
    RolloverMax     *int64
    RolloverTTLDays *int
}
```

#### BudgetCapability

```go
type BudgetCapability struct {
    CapabilityBase
    Mode          string
    LimitValue    *int64
    Unlimited     bool
    PeriodKind    string
    EffectiveFrom *time.Time
    EffectiveTo   *time.Time
}
```

#### ConcurrencyCapability

```go
type ConcurrencyCapability struct {
    CapabilityBase
    LimitValue    int64
    LeaseTTL      string
    ModelScope    []string
    EffectiveFrom *time.Time
    EffectiveTo   *time.Time
}
```

#### RateLimitCapability

```go
type RateLimitCapability struct {
    CapabilityBase
    LimitValue    int64
    Window        string
    Burst         *int64
    EffectiveFrom *time.Time
    EffectiveTo   *time.Time
}
```

### 4.4 Compiler 输出层

这一层直接复用或镜像 gateway 的 `EffectivePolicy` 合同。

```go
type EffectivePolicy struct {
    Version         int               `json:"version"`
    PolicyID        string            `json:"policy_id"`
    PolicyType      string            `json:"policy_type"`
    ControlSemantic string            `json:"control_semantic"`
    SubjectSide     string            `json:"subject_side"`
    Metric          string            `json:"metric"`
    Scope           string            `json:"scope"`
    ScopeID         string            `json:"scope_id"`
    PeriodKind      string            `json:"period_kind,omitempty"`
    Window          string            `json:"window,omitempty"`
    LimitValue      int64             `json:"limit_value,omitempty"`
    Unlimited       bool              `json:"unlimited,omitempty"`
    EnforcementMode string            `json:"enforcement_mode,omitempty"`
    Conditions      PolicyConditions  `json:"conditions,omitempty"`
    RuntimeKeys     PolicyRuntimeKeys `json:"runtime_keys,omitempty"`
    Meta            map[string]string `json:"meta,omitempty"`
}

type PolicyRuntimeKeys struct {
    Family        string `json:"family,omitempty"`
    PendingSuffix string `json:"pending_suffix,omitempty"`
    SettledSuffix string `json:"settled_suffix,omitempty"`
    CountSuffix   string `json:"count_suffix,omitempty"`
    LeaseSuffix   string `json:"lease_suffix,omitempty"`
    MetaSuffix    string `json:"meta_suffix,omitempty"`
}
```

---

## 5. compiler 设计

### 5.1 compiler 入口

建议统一 capability 接口，再按子类型分发：

```go
type ControlCapability interface {
    GetCapabilityID() string
    GetCapabilityType() string
    GetSubjectSide() string
    GetSubjectType() string
    GetSubjectID() string
}

type PolicyCompiler interface {
    CompileCapability(cap ControlCapability, input CompileContext) ([]EffectivePolicy, error)
}

type CompileContext struct {
    SchemaVersion int
    Timezone      string
}
```

application service 仍可用显式分发：

- `CompileQuotaCapability`
- `CompileBudgetCapability`
- `CompileConcurrencyCapability`
- `CompileRateLimitCapability`

### 5.2 compiler 输出要求

每个 capability 编译后至少要得到：

1. 稳定 `policy_id`
2. 正确 `policy_type`
3. 正确 `control_semantic`
4. 正确 `runtime_keys` suffix 模板
5. 正确 `enforcement_mode`
6. 正确 `meta`

### 5.2.1 `PolicyType` 与 `ControlSemantic` 合法组合矩阵

保留双字段，但只允许以下组合：

| `PolicyType` | 合法 `ControlSemantic` |
|---|---|
| `quota` | `hard_cutoff` / `accumulate_record` / `degrade` |
| `budget` | `hard_cutoff` / `accumulate_record` / `degrade` |
| `concurrency` | `lease` |
| `rate_limit` | `window_reject` / `degrade` |

要求：

1. control-server draft 保存前校验一次
2. compiler 编译前再校验一次
3. gateway 加载 `EffectivePolicy` 时也再校验一次

### 5.2.2 policy_id 规则

`policy_id` 必须 deterministic，不允许“同一个 capability 每编译一次 id 都变”。

建议算法：

```text
{policy_type}.{scope}.{scope_id}.{metric}.{period_or_window}.{control_semantic}.{short_hash}
```

其中：

- `period_or_window`
  - quota / budget 取 `period_kind`
  - concurrency 固定 `lease`
  - rate_limit 取 `window`
- `short_hash`
  - 基于 `capability_id + version + normalized fields` 计算稳定短 hash

目标：

1. 人类可读
2. 同输入重复编译结果稳定
3. 字段微调后 policy_id 可预测变化

### 5.3 compiler 内部模块建议

建议拆分：

- `policy_id_builder.go`
- `runtime_key_builder.go`
- `policy_meta_builder.go`
- `policy_validator.go`
- `capability_compiler.go`

### 5.4 runtime key builder 规则

建议 control-server 只编译逻辑 key family 与 suffix 模板，不编译运行时的 `period_id/window_id` 实例值，也不直接下发 `gw2:` 前缀。`gw2:` 由 gateway `KeyBuilder` 统一追加。

例如：

#### quota

```text
family = quota
pending_suffix = {scope}:{scope_id}:{metric}:{period_id}:pending
settled_suffix = {scope}:{scope_id}:{metric}:{period_id}:settled
```

#### budget

```text
family = budget
pending_suffix = {scope}:{scope_id}:{metric}:{period_id}:pending
settled_suffix = {scope}:{scope_id}:{metric}:{period_id}:settled
```

#### concurrency

```text
family = cc
count_suffix = {scope}:{scope_id}:{metric}:count
lease_suffix = {scope}:{scope_id}:{metric}:lease:{holder_id}
```

#### rate limit

```text
family = rl
count_suffix = {scope}:{scope_id}:{metric}:{window}:{window_id}
```

说明：

- `period_id`
- `window_id`
- `holder_id`

由 gateway 在运行时实例化，不建议 control-server 写死。

### 5.5 特殊模式编译规则

#### 5.5.1 rollover

输入：

- `QuotaCapability.Mode = cutoff`
- `RolloverMax`
- `RolloverTTLDays`

输出：

- `policy_type = quota`
- `control_semantic = hard_cutoff`
- `meta.rollover_enabled = "true"`
- `meta.rollover_max`
- `meta.rollover_ttl_days`

说明：

- rollover 不新增独立 `policy_type`
- 它是 quota 在账期切换协议中的增强参数

#### 5.5.2 soft_billing

输入：

- `Mode = record`
- `Unlimited = true` 或高阈值

输出：

- `control_semantic = accumulate_record`
- `enforcement_mode = record_only`

说明：

- `soft_billing` 是业务别名，不单独新增原语

#### 5.5.3 合同期

输入：

- `PeriodKind = contract`
- `Meta.contract_id`
- `Meta.contract_end_at`

输出：

- `period_kind = contract`
- `meta.contract_id`
- `meta.contract_end_at`

说明：

- gateway 运行时据此生成 `period_id = contract:{contract_id}`

---

## 6. compiler 输入输出示例

### 6.1 QuotaCapability 输入

```json
{
  "id": "cap_quota_openai_monthly",
  "capability_type": "quota",
  "subject_side": "procurement",
  "subject_type": "provider",
  "subject_id": "openai",
  "metric": "token",
  "mode": "cutoff",
  "limit_value": 100000000,
  "unlimited": false,
  "period_kind": "monthly",
  "meta": {},
  "conditions": {}
}
```

### 6.2 QuotaCapability 输出

```json
[
  {
    "version": 2,
    "policy_id": "quota.provider.openai.token.monthly.cutoff",
    "policy_type": "quota",
    "control_semantic": "hard_cutoff",
    "subject_side": "procurement",
    "metric": "token",
    "scope": "provider",
    "scope_id": "openai",
    "period_kind": "monthly",
    "limit_value": 100000000,
    "unlimited": false,
    "enforcement_mode": "hard_reject",
    "runtime_keys": {
      "family": "quota",
      "pending_suffix": "provider:openai:token:{period_id}:pending",
      "settled_suffix": "provider:openai:token:{period_id}:settled",
      "meta_suffix": "provider:openai:token:{period_id}:last_event"
    },
    "meta": {}
  }
]
```

### 6.3 ConcurrencyCapability 输入

```json
{
  "id": "cap_cc_glm",
  "capability_type": "concurrency",
  "subject_side": "procurement",
  "subject_type": "provider",
  "subject_id": "glm",
  "metric": "cc",
  "limit_value": 50,
  "meta": {
    "lease_ttl": "120s"
  }
}
```

### 6.4 ConcurrencyCapability 输出

```json
[
  {
    "version": 2,
    "policy_id": "concurrency.provider.glm.cc",
    "policy_type": "concurrency",
    "control_semantic": "lease",
    "subject_side": "procurement",
    "metric": "cc",
    "scope": "provider",
    "scope_id": "glm",
    "limit_value": 50,
    "runtime_keys": {
      "family": "cc",
      "count_suffix": "provider:glm:cc:count",
      "lease_suffix": "provider:glm:cc:lease:{holder_id}"
    },
    "meta": {
      "lease_ttl": "120s"
    }
  }
]
```

---

## 7. 应用服务设计

建议 application service 不直接接收 `EffectivePolicy`，而是围绕 capability 运作。

### 7.1 CapabilityDraftService

职责：

- 创建 capability 草稿
- 修改 capability 草稿
- 校验 capability 草稿

### 7.2 CapabilityPublishService

职责：

1. 读取 capability
2. 校验发布锁
3. 调 compiler
4. 写 snapshot
5. 写 publish record
6. 写 Redis / PubSub
7. 更新 capability 状态

### 7.3 CapabilityQueryService

职责：

- 列表查询
- 详情查询
- 发布历史查询
- 编译预览查询

---

## 8. API / DTO 建议

### 8.1 创建草稿

`POST /portal/api/v1/policies`

请求：

```json
{
  "capability_type": "quota",
  "subject_type": "provider",
  "subject_id": "openai",
  "metric": "token",
  "control_mode": "cutoff",
  "limit_value": 100000000,
  "period_kind": "monthly",
  "conditions": {},
  "meta": {}
}
```

### 8.2 更新草稿

`PUT /portal/api/v1/policies/{id}`

### 8.3 预览编译结果

`POST /portal/api/v1/policies/{id}:preview`

返回：

```json
{
  "schema_version": 2,
  "compiled_policies": [ ... ]
}
```

### 8.4 发布

`POST /portal/api/v1/policies/{id}:publish`

请求：

```json
{
  "publish_reason": "initial rollout"
}
```

返回：

```json
{
  "publish_batch_id": "pub_20260507_001",
  "status": "success"
}
```

### 8.5 列表

`GET /portal/api/v1/policies`

支持筛选：

- capability_type
- subject_side
- subject_type
- subject_id
- lifecycle_state
- publish_result

### 8.6 详情

`GET /portal/api/v1/policies/{id}`

返回建议同时带：

- capability 原文
- 最近一次 compiled snapshot
- 最近一次 publish record

---

## 9. 发布与版本策略

### 9.1 建议版本规则

发布后不允许“原地改发布中的 capability 再次发布”。

建议：

- 草稿修改：允许
- 已发布修改：必须复制新版本
- 新版本发布后，旧版本标记为 `superseded`

### 9.2 状态机建议

`lifecycle_state`

- `draft`
- `published`
- `superseded`
- `archived`

`publish_result`

- `pending`
- `success`
- `failed`
- `rollbacked`

说明：

- `lifecycle_state` 表示 capability 的业务生命周期
- `publish_result` 表示最近一次发布动作结果
- 两者不要再使用重复取值

### 9.3 发布锁策略

建议锁粒度：

1. `capability:{id}`
2. `target:{subject_type}:{subject_id}`

防止：

- 同一条 capability 并发发布
- 同一目标被两个批次同时覆盖发布

---

## 10. 与 gateway 的边界再明确一次

control-server 负责：

- capability 存储
- compiler
- publish
- history
- rollback record

gateway 负责：

- resolve
- evaluate
- finalize
- runtime counters

control-server 不负责：

- pending/settled 计数
- lease acquire/release
- request-level period_id/window_id 实例值

---

## 11. 推荐开发顺序

如果现在就开始动 control-server，我建议顺序如下：

### 第一阶段

1. 建 `control_capabilities`
2. 建 `compiled_policy_snapshots`
3. 建 `policy_publish_records`
4. 定 capability struct

### 第二阶段

1. 写 compiler
2. 写 preview API
3. 写 list/detail API

### 第三阶段

1. 写 publish service
2. 写发布锁
3. 写 Redis/PubSub adapter

### 第四阶段

1. 对接 frontend
2. 对接 gateway v2
3. 跑联调和发布演练

---

## 12. 最终结论

control-server 真正应该建设的，不是“一个新页面”本身，而是一套稳定的底座：

```text
Commercial / Contract / Entitlement
            ->
     ControlCapability
            ->
      EffectivePolicy[]
```

其中真正的基座层是：

- `ControlCapability`

而真正最有价值的底层能力是：

1. **商业语义 -> capability 的归一能力**
2. **capability -> gateway policy 的编译能力**

只要这两层建稳了，上层各类付费业务才能长期承接，底层 gateway 也才能保持运行时原语的稳定。
