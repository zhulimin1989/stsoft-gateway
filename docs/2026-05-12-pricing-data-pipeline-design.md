# 价格数据全链路设计（L1 → L5）

> ⚠️ **§L5 (4.5 网关运行时) 已 SUPERSEDED**（2026-05-13）
>
> 后续讨论确立 "网关零计费" 原则，详见 `./2026-05-12-gateway-control-plane-contract.md` 原则 3。具体变更：
>
> - **§4.5 L5 网关运行时**: 网关侧不再消费 tariff JSON、不在网关跑 FormEvaluator / Strategy。网关只 MGET `gw:allow:*` 做 boolean AND。
> - **§五 tariff Form 体系**: 整章移到 control-server `internal/billing/cost/forms/`，网关无关。
> - **§七 采购价 vs 销售价 / runtime markup**: 全部 control-server 内部决策，网关无关。
>
> **仍然有效的章节**：
> - L1-L4（PG 真值、编译器、Redis 中间表示）—— control-server 内部仍按本文档执行
> - §六 客户付费模式 → binding 编译参考（控制面 L2/L3 视角）
> - §八 货币归一边界（control-server 内部）
> - §九 ADR-A~E 决策记录
> - §十 完整 PG schema
>
> 当前真值以 `gateway-control-plane-contract.md` 为准。

---

**日期**：2026-05-12
**状态**：partially superseded (2026-05-13)
**作者**：session-2026-05-12
**关联文档**：
- `./2026-05-12-gateway-control-plane-contract.md`（**当前真值**，5 条原则契约，本文档冲突部分以此为准）
- `tokenplatform-control-server/docs/superpowers/specs/2026-05-12-gateway-atomicity-decision-record.md`（父 ADR，scope opaque 决策）
- `./2026-05-12-gateway-amount-enforcement-three-dimensional-design.md`（三维抽象：Scope / Metric / ControlSemantic，已 partially superseded）

---

## 一、背景

三维抽象（Scope opaque / Metric 接口 / ControlSemantic 二态）解决了"网关怎么执行金额管控"，但没回答"价格数据怎么组织、怎么流动到网关"。本文档补齐这个缺口。

**讨论的起点**：

1. **采购侧复杂性**：各厂商价格规则差异极大
   - OpenAI / Anthropic：input/output/cache_read/cache_write 多档单价
   - 智谱 GLM：input 按 token 数分档（≤32k 一价，>32k 一价）
   - Anthropic：cache_write 按 TTL 分档（5m / 1h）
   - 火山方舟：按账号档 + 时段
2. **客户侧复杂性**：付费模式形态多样
   - 按量付费、次数套餐、token 套餐、免费试用、混合套餐
3. **多货币共存**：USD / CNY / EUR
4. **变更频繁**：厂商月度调价、客户合同调整、汇率波动

**目标**：把以上变化全部隔离在控制面之外，**网关代码不出现任何价格相关常量、厂商名、货币名**。

---

## 二、核心原则（贯穿全文）

| 原则 | 含义 |
|---|---|
| **P1 接口稳定，规则数据化** | 网关代码只有有限的 `FormEvaluator` 接口实现（6 个左右）；具体价格数字、阈值、tier 全部是 Redis 上的 JSON 数据 |
| **P2 货币归一在控制面** | L1 录原始货币，L3 编译时按锁定汇率换算到基准货币 nano。L4 之后所有数字都是基准货币 int64，无 `currency` 字段 |
| **P3 采购价 vs 销售价分离** | 两套 tariff 体系：procurement（我们付给上游）与 customer（我们扣客户）。通过 `tariff_ref` 在 binding 上引用 |
| **P4 客户付费模式不必走 metric=cost** | 套餐用 `metric=requests/tokens`，不走价格路径，不需要 tariff |
| **P5 账号信息平铺** | 删除 `provider_account` 表；`account_label` 作为 `provider_credential` 的字符串字段；账号级聚合走 opaque scope |

---

## 三、五层架构总览

```
┌──────────────────────────────────────────────────────────────────────┐
│ L1  采购侧真值（PostgreSQL）                                          │
│     provider / provider_credential / provider_model /                 │
│     procurement_tariff                                                │
│     ← 原始货币、原始规则、运营手动维护                                │
│     变更频率：天~周                                                    │
└────────────────────────────────┬─────────────────────────────────────┘
                                 │
┌────────────────────────────────▼─────────────────────────────────────┐
│ L2  定价侧真值（PostgreSQL）                                          │
│     customer_plan / plan_rule / customer_tariff                       │
│     ← 套餐定义、客户专属价格、markup 规则                             │
│     变更频率：周~月                                                    │
└────────────────────────────────┬─────────────────────────────────────┘
                                 │
                  ┌──────────────▼──────────────┐
                  │ L3 翻译层（control-server）  │  事件驱动 + 周期
                  │   - 汇率归一                 │
                  │   - keymeta + binding 编译   │
                  │   - tariff JSON 序列化       │
                  │   - 周期翻转                 │
                  └──────────────┬──────────────┘
                                 │
┌────────────────────────────────▼─────────────────────────────────────┐
│ L4  网关侧热数据（Redis）                                             │
│     gw:tariff:procurement:{provider}:{model}                          │
│     gw:tariff:customer:{plan_id}                                      │
│     gw:keymeta:{key_id}                                               │
│     gw:rt:amount:{scope}:{scope_id}:{metric}:{period}                 │
│     ← 全 int64 nano/micro，无 currency 字段，pub/sub 推送            │
└────────────────────────────────┬─────────────────────────────────────┘
                                 │
┌────────────────────────────────▼─────────────────────────────────────┐
│ L5  网关运行时                                                        │
│     6 个 FormEvaluator + CostEvaluator + Strategy + Lua              │
│     ← 纯 int64 算术，不识别厂商/货币/套餐                            │
└──────────────────────────────────────────────────────────────────────┘
```

---

## 四、各层详解

### 4.1 L1 采购侧真值（PG）

```sql
provider(id, name, protocol_type);

-- 删除 provider_account（见 §九 ADR-B）

provider_credential(
    id,
    provider_id        UUID NOT NULL REFERENCES provider(id),
    encrypted_key      BYTEA,        -- KMS 加密
    account_label      TEXT,          -- 'production' / 'staging' / 'team-a'
    org_id             TEXT,          -- OpenAI org id / Anthropic workspace id
    billing_email      TEXT,
    metadata           JSONB DEFAULT '{}',
    status             TEXT,
    weight             INT
);

provider_model(
    id,
    provider_id        UUID REFERENCES provider(id),
    name               TEXT,          -- 'glm-5'
    actual_path        TEXT,          -- 上游实际调用路径
    protocol           TEXT           -- 'openai-chat' / 'anthropic-messages'
);

procurement_tariff(
    id,
    provider_id        UUID,
    model_id           UUID,
    effective_start    TIMESTAMP,
    effective_end      TIMESTAMP,
    version            BIGINT,
    source_currency    TEXT,          -- 'USD' / 'CNY' / 'EUR'
    spec               JSONB          -- 完整价格规则
);
```

`spec` 是接口稳定 + 数据自由的 JSON，**price 是原始货币的浮点**（人类录入友好）：

```jsonc
// procurement_tariff.spec for 智谱 glm-5
{
  "components": [
    { "type": "input_token",  "form": "tiered",
      "params": { "tiers": [
        { "max_tokens": 32000, "price": 0.5 },     // CNY/M tokens
        { "max_tokens": null,  "price": 0.8 }
      ]}},
    { "type": "output_token", "form": "flat",
      "params": { "price": 1.5 }},
    { "type": "cache_read_token", "form": "flat",
      "params": { "price": 0.05 }}
  ]
}
```

L1 不参与请求路径，只是数据源。运营在 ops 后台直接录入原始数字。

### 4.2 L2 定价侧真值（PG）

```sql
customer_plan(
    id,
    name,              -- 'Premium' / 'Free Trial' / 'Enterprise'
    plan_type,         -- 'pay_as_you_go' | 'package' | 'free' | 'hybrid'
    description,
    status             -- active/draft/deprecated
);

plan_rule(
    id,
    plan_id            UUID REFERENCES customer_plan(id),

    -- 三维属性（对应 binding）
    scope_type         TEXT,         -- 'tenant' | 'key' | 'workspace' | ...
    metric             TEXT,         -- 'cost' | 'tokens' | 'requests'
    control_semantic   TEXT,         -- 'hard_cutoff' | 'settle_only'
    period_kind        TEXT,         -- 'day' | 'month' | 'lifetime'

    -- metric=cost 时
    customer_tariff_id UUID,         -- → customer_tariff.id
    initial_amount     NUMERIC,      -- 周期初始预算（原始货币）

    -- metric=requests/tokens 时
    initial_count      BIGINT        -- 周期初始计数
);

customer_tariff(
    id,
    name,              -- 'Premium x1.2 markup' / 'Flat 0.6 CNY'
    spec               JSONB         -- 同 procurement_tariff.spec 结构
);
```

`customer_tariff.spec` 三种典型形态（详见 §五 form 定义）：

```jsonc
// (a) 直接定价（不依赖 procurement）
{ "components": [
    { "type": "input_token",  "form": "flat", "params": { "price": 0.6 }}]}

// (b) markup（在采购价基础上加比率）
{ "components": [
    { "type": "input_token",  "form": "markup",
      "params": { "base": "procurement", "rate_bps": 12000 }}]}     // ×1.20

// (c) 混合（按 provider 分支）
{ "components": [
    { "type": "input_token", "form": "composite",
      "params": { "discriminator": "provider",
        "branches": {
          "openai":   { "form": "markup", "params": { "base":"procurement", "rate_bps":12000 }},
          "anthropic":{ "form": "markup", "params": { "base":"procurement", "rate_bps":15000 }},
          "zhipu":    { "form": "flat",   "params": { "price": 0.6 }}
}}}]}
```

L2 不参与请求路径。变更触发 L3 重编译。

### 4.3 L3 翻译层（control-server compiler）

**核心职责**：把 L1+L2 的"组合爆炸"折叠成"每个 Key 当下的有效 binding 列表 + 它们用的 tariff"。

#### 触发条件

| 事件 | 编译范围 |
|---|---|
| 客户切换 plan | 该客户所有 Key 重编译 |
| procurement_tariff 变更 | 写新版本到 Redis；keymeta 不必重编译（runtime markup 路径下） |
| customer_tariff 变更 | 关联 plan 下的所有 Key 重编译 |
| 周期翻转（每月 1 号 00:00） | 重置所有 month period 的 amount_state |
| Key 创建/失效 | 单 Key |
| 汇率变更（如启用） | 重写所有 procurement_tariff 派生的 Redis 数据 |

#### 关键编译动作

**动作 1：货币归一**

```python
def compile_procurement_tariff(t: ProcurementTariff):
    rate = forex.get(t.source_currency, BASE_CURRENCY, t.effective_start)
    spec = deepcopy(t.spec)
    walk_components(spec, lambda price:
        int(price * rate * 1e9 / 1_000_000))    # 原始货币/M tokens → 基准货币 nano/token
    # 例：智谱 0.5 CNY/M × 0.14 USD/CNY × 1e9 nano/USD / 1e6 M = 70 nano/token
    redis.set(f"gw:tariff:procurement:{t.provider}:{t.model}", with_version(spec, t.version))
```

汇率策略：**编译时锁定**（推荐）。变更需重编译、可追溯，避免热路径汇率风险。

**动作 2：plan 展开成 binding 列表**

```python
def compile_keymeta(key: Key):
    plan = key.tenant.current_plan
    bindings = []
    for rule in plan.rules:
        scope_id = resolve_scope_id(key, rule.scope_type)
        period   = current_period(rule.period_kind)
        bindings.append(AmountBinding(
            scope            = rule.scope_type,
            scope_id         = scope_id,
            metric           = rule.metric,
            control_semantic = rule.control_semantic,
            period           = period,
            tariff_ref       = f"customer:{rule.customer_tariff_id}"
                                 if rule.metric == "cost" else None,
        ))
        init_amount_state(bindings[-1], rule.initial_amount or rule.initial_count)

    redis.set(f"gw:keymeta:{key.id}", {
        "scope_attrs":     resolve_scope_attrs(key),
        "amount_bindings": bindings,
    })
```

**动作 3：amount_state 周期初始化**

```python
def init_amount_state(b, initial):
    state_key = f"gw:rt:amount:{b.scope}:{b.scope_id}:{b.metric}:{b.period}"
    redis.hset(state_key, {
        "remaining":        normalize_initial(initial, b),     # micro for cost; count for others
        "pending_reserved": 0,
        "settled_used":     0,
        "tariff_version":   tariff_version_used,               # 审计用
    })
```

L3 是编译密集型代码，但执行频率低（事件驱动）。

### 4.4 L4 网关侧热数据（Redis）

最终落到网关眼前的结构（全部 int64，无 currency）：

```jsonc
// gw:tariff:procurement:zhipu:glm-5
{
  "version": 17,
  "components": [
    { "type": "input_token",  "form": "tiered",
      "params": { "tiers": [
        { "max_tokens": 32000, "price_nano": 70 },
        { "max_tokens": null,  "price_nano": 112 }
      ]}},
    { "type": "output_token", "form": "flat", "params": { "price_nano": 210 }}
  ]
}

// gw:tariff:customer:plan_premium
{
  "version": 3,
  "components": [
    { "type": "input_token",  "form": "markup",
      "params": { "base": "procurement", "rate_bps": 12000 }},
    { "type": "output_token", "form": "markup",
      "params": { "base": "procurement", "rate_bps": 12000 }}
  ]
}

// gw:keymeta:k_001
{
  "key_id": "k_001",
  "scope_attrs": { "tenant": "acme", "key": "k_001" },
  "amount_bindings": [
    { "scope":"tenant", "scope_id":"acme",  "metric":"cost",     "control_semantic":"hard_cutoff",
      "period":"202605", "tariff_ref":"customer:plan_premium" },
    { "scope":"key",    "scope_id":"k_001", "metric":"requests", "control_semantic":"hard_cutoff",
      "period":"202605", "tariff_ref": null }
  ]
}

// gw:rt:amount:tenant:acme:cost:202605
{ "remaining": 14000000, "pending_reserved": 0, "settled_used": 0, "tariff_version": 3 }
```

**L4 不变量**：所有数字都是基准货币 int64（nano 用于单价、micro 用于余额），无 `currency` 字段，无浮点。

### 4.5 L5 网关运行时

> ⚠️ **本节 SUPERSEDED**（2026-05-13）：当前真值见 `./2026-05-12-gateway-control-plane-contract.md` §一 原则 3。
>
> 实际网关运行时只做：
> 1. 读 keymeta 的 `AllowanceBindings`（V1-G8 已落地）
> 2. `MGET gw:allow:{scope}:{scope_id}:{period}` + AND（V1-G6 `internal/auth/allowance_check.go` 已落地）
> 3. `rc.MaxTokens > KeyMeta.MaxTokensPerCall` 单次封顶（V1-G7 `internal/auth/single_call_cap_checker.go` 已落地）
> 4. 转发上游 + emit UsageEvent（含 AllowanceBindings + Labels，V1-G8 已落地）
>
> **没有** FormEvaluator / MetricEvaluator / EnforcementStrategy / Lua reserve+settle / tariff 算术 —— 全部 control-server `internal/billing/` 内部。
>
> 下面这段历史描述保留作设计演进档案：

只做两件事：

1. 把 binding 列表里 metric=cost 的项目通过 `FormEvaluator` + tariff 算出 int64
2. 把所有 binding 通过 `EnforcementStrategy` 走原子 Lua check+reserve / settle

详见 `2026-05-12-gateway-amount-enforcement-three-dimensional-design.md`。本文档不重复。

---

## 五、tariff 数据格式 —— Forms + Components

### 5.1 顶层结构

```jsonc
{
  "version": <int>,
  "components": [
    { "type": <string>, "form": <string>, "params": {<object>} },
    ...
  ]
}
```

- **type** 是 component 角色（`input_token` / `output_token` / `cache_read_token` / `cache_write_token` / ...）
- **form** 选哪个 FormEvaluator 来解释 params
- **params** 是 form 特定的配置数据

总价 = 各 component 的 Compute 结果之和。

### 5.2 FormEvaluator 接口

```go
type FormEvaluator interface {
    Compute(params json.RawMessage, usage Usage, ctx TariffContext, component string) int64
}

var Forms = map[string]FormEvaluator{
    "flat":         flatForm,         // 单一单价
    "tiered":       tieredForm,       // 阶梯（按用量分档）
    "time_window":  timeWindowForm,   // 时段（高峰/平峰）
    "account_tier": accountTierForm,  // 账号档（个人/企业/旗舰）
    "ttl_tier":     ttlTierForm,      // TTL 分档（cache write 5m/1h）
    "markup":       markupForm,       // 在 base tariff 上加比率
    "composite":    compositeForm,    // 按 discriminator 分支递归
}
```

**6~7 个 form 覆盖当前所有主流厂商和客户付费模式**。新增 form 是稀有动作（半年级别），是真正的网关代码改动；新增 provider / 改价是数据动作（天级），0 代码改动。

### 5.3 各 form 的 params schema

**flat**
```jsonc
{ "price_nano": 150 }
```

**tiered**
```jsonc
{ "tiers": [
    { "max_tokens": 32000, "price_nano": 70 },
    { "max_tokens": null,  "price_nano": 112 }
]}
```
注：`max_tokens: null` 表示 "至无穷"，必须放最后；tiers 按 `max_tokens` 升序。

**time_window**
```jsonc
{ "schedule": [
    { "start_hour": 0,  "end_hour": 8,  "price_nano": 80 },
    { "start_hour": 8,  "end_hour": 22, "price_nano": 150 },
    { "start_hour": 22, "end_hour": 24, "price_nano": 80 }
]}
```

**account_tier**
```jsonc
{ "tiers": {
    "personal":   { "price_nano": 200 },
    "enterprise": { "price_nano": 120 },
    "flagship":   { "price_nano": 80 }
}}
```
注：discriminator 字段来自 `TariffContext.AccountTier`（路由决策后写入）。

**ttl_tier**
```jsonc
{ "tiers": [
    { "ttl": "5m", "price_nano": 18750 },
    { "ttl": "1h", "price_nano": 30000 }
]}
```
注：discriminator 来自 `Usage.CacheWriteTTL`。

**markup**
```jsonc
{ "base": "procurement", "rate_bps": 12000 }
```
- `base` = `"procurement"`：引用本次请求路由到的 procurement tariff 的同 component
- `base` = `"customer:<id>"`：引用另一个 customer tariff
- `rate_bps` = 1 万 = ×1.0，12000 = ×1.20

**composite**
```jsonc
{ "discriminator": "provider",
  "branches": {
    "openai":   { "form": "...", "params": {...} },
    "anthropic":{ "form": "...", "params": {...} }
}}
```
discriminator 可为 `provider` / `model` / `account_tier` / `time_window` 等 ctx 字段名。

### 5.4 数据 / 代码分离的硬边界

- **网关代码**：只有上述 6~7 个 FormEvaluator 实现，加新 form 是工程动作
- **Redis 数据**：所有 `tiers / schedule / price_nano / rate_bps / branches` 都是数据，运营改

→ 智谱阈值从 32k 改 64k：改 Redis tiers 数组，**网关代码 0 改动**
→ 加新 provider（同样的价格形态）：改 Redis 加新 tariff，**网关代码 0 改动**
→ 新出现"按 perplexity 计费"这种新形态：补 1 个 FormEvaluator，**半年级别罕见**

---

## 六、客户付费模式 → binding 编译参考（控制面 L2 / L3 视角）

> **本节读者**：控制面 L2 / L3 开发者、产品同学。
>
> **本节作用**：把人话的"付费模式"（按量/套餐/免费/混合）翻译成下发给网关的 binding 元组形态，便于在控制面建模 `plan_rule` 表与 L3 编译器时对齐。
>
> **网关不在本节读者范围**。网关代码不出现 "按量"、"套餐"、"免费"、"plan_type" 任何字样，**网关只消费下表"典型 binding"列里的元组结构**，不区分该元组背后对应的是何种付费模式。

下表是 L2 `plan_rule` 录入 → L3 编译输出的标准对照（控制面侧的产品 / 工程参考资料）：

| 客户付费模式（人话） | 编译输出 metric | tariff 需要吗 | L3 输出的 binding 元组 |
|---|---|---|---|
| **按量付费** | `cost` | ✅ 是 | `{metric:cost, control:hard_cutoff, tariff_ref:customer:xxx}` |
| **次数套餐**（每月 10k 次） | `requests` | ❌ 否 | `{metric:requests, period:month, control:hard_cutoff, tariff_ref:null}` |
| **Token 套餐**（每月 100M tokens） | `tokens` | ❌ 否 | `{metric:tokens, period:month, control:hard_cutoff, tariff_ref:null}` |
| **免费试用**（1000 次 / 1 小时） | `requests` 或 `tokens` | ❌ 否 | `{metric:requests, period:day, initial_count:1000}` |
| **混合套餐**（套餐用完转按量） | 多 binding | ✅ 部分 | 两条 binding：套餐 binding 优先扣，超出走 cost binding |

**关键认识**（对网关侧的承诺）：
- 网关代码无 `plan_type` / `package` / `free_trial` / `markup` 等业务字符串
- 网关 binding 数据结构里没有任何字段指示"它来自哪种付费模式"
- 同一条 `{metric:requests, tariff_ref:null}` 的 binding，可能来自次数套餐、免费试用或企业内部计数指标 —— 网关一视同仁
- 所有"付费模式"概念在 L2/L3 边界**完全消化**

---

## 七、采购价 vs 销售价

### 7.1 双 tariff 设计

| 价格 | 用途 | 谁消费 |
|---|---|---|
| **procurement tariff** | 算我们付给上游多少（内部 P&L、路由选键、对账） | 控制面 billing 系统（异步） |
| **customer tariff** | 算客户从他自己余额扣多少 | 网关同步管控 |

实际场景：客户 ACME 走"premium plan"，markup 20%。调 OpenAI gpt-4o：
- 上游收我们：$0.001（procurement tariff）
- 我们扣 ACME 余额：$0.0012（customer tariff = procurement × 1.2）
- 我们净赚：$0.0002

### 7.2 选 runtime markup（不选编译时预算）

| 方案 | 优 | 劣 |
|---|---|---|
| **Runtime markup**（采用） | procurement 单一真值；改采购价立即对全客户生效；无派生数据 | 网关多一次嵌套查表；evaluator 实现稍复杂 |
| Compile-time markup | 网关只见 flat tariff；evaluator 极简 | procurement 变更级联重编译所有 customer tariff；Redis 派生数据 N×M |

决策依据：markup 是 1 行参数的 form，evaluator 实现 10 行代码，复杂度可控。runtime 方案避免了"采购价变更要级联重编译数千个客户 tariff"的运维风险。

### 7.3 网关侧只见 customer tariff

binding 上的 `tariff_ref` 永远指向 customer tariff（或 null）。procurement tariff 仅作为 markup form 内部的 `base` 引用对象。

控制面的 billing 系统消费 UsageEvent + 查 procurement tariff 异步算采购成本。**网关数据面热路径不算采购成本**。

---

## 八、货币归一

### 8.1 边界

| 层 | 货币状态 |
|---|---|
| L1 | 原始货币（CNY/USD/EUR），浮点价 |
| L2 | 原始货币（同 L1） |
| **L3 编译时换算**（边界） | — |
| L4 | 基准货币（如 USD）的 int64 nano/micro，无 currency 字段 |
| L5 | 同 L4 |

### 8.2 汇率策略

- **编译时锁定**：L3 编译每条 procurement_tariff / customer_tariff 时查当时汇率，写入 Redis 后冻结至下次重编译
- 汇率源：`forex_rate(source_currency, base_currency, effective_date, rate)` 表，由控制面手动/定时拉
- 重编译触发：汇率变化超阈值（如 ±2%）→ 全量重编 procurement_tariff 派生数据

### 8.3 用户展示侧

- Portal 前端 / ops 后台拿 L1 原始数据展示，按用户偏好换回原始货币
- UsageEvent.cost 是基准货币的 int64 micro，BI 系统按部署级配置加货币标签展示
- 网关 HTTP 响应（402 等）的 amount 字段是基准货币 micro

### 8.4 不允许

- 网关代码 / Redis JSON 出现 `currency` 字段或 `"USD"` / `"CNY"` 字符串
- 运行时计算汇率
- 多基准货币的部署（一套部署只有一种基准货币）

---

## 九、关键决策记录（ADR）

### ADR-A：tariff 是数据，不是代码

**问题**：智谱阶梯阈值从 32k 调 64k，要不要改 Go 代码？

**选项**：
1. tariff 是 Go struct，各 provider 一个具体类型（如 `TieredTariff`、`FlatTariff`） — **反模式**：阈值数字写在代码里
2. **tariff 是数据，网关只有 FormEvaluator 接口 + 实现集合** — 采用
3. 抽出独立的 pricing DSL 解释器 — 过度设计

**决策**：方案 2。

**依据**：
- P1 价格规则变更频率（天~周）远高于网关发版频率（月）
- 6 个 form 实现覆盖当前所有主流厂商形态
- 加新 form（如新出现一种新形态计费）半年罕见一次，受控可接受
- 改阈值/价格/汇率 = 改 Redis 数据，无代码改动、无重启、无重发版

**验收**：`grep -rE '"openai"|"zhipu"|"anthropic"|\b\d{3,}_nano' internal/auth/ --include='*.go'` 0 命中。

---

### ADR-B：删除 provider_account 表

**问题**：`provider_account` 是否值得作为一张独立表？

**选项**：
1. 保留 `provider_account` —— 多层 FK 链
2. **删除 `provider_account`，account 信息平铺到 `provider_credential`** — 采用
3. 把 account 升级到一等业务对象 —— 过度

**决策**：方案 2。

**依据**：
- 网关侧早已不感知 account（与 provider/credential/model 三概念之外的任何"中间层"都该 opaque）
- 控制面"账号"承载的所有职责都能 denormalize 到 credential 或用 scope 机制处理：
  - 多 Key 共享 org 限流 → `account_label` 字段 + opaque scope policy
  - 财务对账 → `GROUP BY account_label`
  - 元数据（org_id / billing_email）→ credential 上字段，多 key 重复一份可接受
- 控制面与网关在采购侧的概念集合统一（provider / credential / model 三个），减少认知成本

**迁移**（独立 migration）：
```sql
ALTER TABLE provider_credential
  ADD COLUMN provider_id   UUID,
  ADD COLUMN account_label TEXT,
  ADD COLUMN org_id        TEXT,
  ADD COLUMN billing_email TEXT,
  ADD COLUMN metadata      JSONB DEFAULT '{}';

UPDATE provider_credential c
SET provider_id   = a.provider_id,
    account_label = a.label,
    org_id        = a.org_id,
    billing_email = a.billing_email,
    metadata      = COALESCE(a.metadata, '{}')
FROM provider_account a
WHERE c.provider_account_id = a.id;

ALTER TABLE provider_credential
  ALTER COLUMN provider_id SET NOT NULL,
  DROP COLUMN provider_account_id;

DROP TABLE provider_account;
```

**配套删除**：
- control-server `internal/supply/*` 里 `ProviderAccount` 类型 / repo / handler
- ops API `/ops/api/v1/provider-accounts` 路由
- ops-frontend 的 provider-accounts 页面

---

### ADR-C：采购价与销售价独立 tariff

**问题**：网关要同时算"我们付上游多少"和"我们扣客户多少"两个数吗？

**选项**：
1. 网关只算客户扣款，采购成本异步算 — 采用
2. 网关同步算两个数

**决策**：方案 1。

**依据**：
- 客户余额管控是同步硬约束（余额不足必须当场拒）
- 采购成本是慢业务（P&L、对账、报表），可以从 UsageEvent 异步算
- 不在网关数据面跑两份 tariff Compute，性能与认知开销最低

**实现**：binding 上 `tariff_ref` 永远指 customer tariff；procurement tariff 仅作为 markup form 内部的 `base` 引用。

---

### ADR-D：runtime markup（非编译时预算）

**问题**：markup（customer = procurement × rate）在哪里计算？

**选项**：
1. **运行时**：markup 是 form 之一，evaluator 在请求时查 procurement 算 — 采用
2. 编译时：L3 把每个客户 × 每个模型预算一份 flat customer tariff

**决策**：方案 1。

**依据**：
- procurement 单一真值，改采购价立即对全客户生效，无级联
- Redis 派生数据少（避免 N 客户 × M 模型 × K provider 的爆炸）
- markup evaluator 仅 10 行代码，运行时开销可忽略（μs 级）

**配合**：`MarkupFormEvaluator` 内部访问全局 `TariffStore`，按 `ctx.RoutedProvider/Model` 查 procurement tariff。

---

### ADR-E：客户付费模式映射到 binding 维度

**问题**：套餐、按量、免费等付费模式怎么在网关侧表达？

**选项**：
1. 网关有 `PlanType` enum，分支处理 — 反模式（业务对象进网关代码）
2. **L2/L3 把付费模式编译成 `(metric, scope, control_semantic, tariff_ref)` 组合，网关只看 binding** — 采用

**决策**：方案 2。

**依据**：
- 与三维抽象一致：套餐用 `metric=requests/tokens` 不需要 tariff；按量用 `metric=cost` 带 tariff；混合是多 binding
- 网关代码无任何套餐/付费形态相关字符串
- 新增付费模式 = 增加 plan_rule 记录，0 代码改动

---

## 十、完整 PG schema（修订后）

```sql
-- ============================================================
-- L1 采购侧
-- ============================================================
CREATE TABLE provider (
    id              UUID PRIMARY KEY,
    name            TEXT NOT NULL UNIQUE,         -- 'openai' / 'anthropic' / 'zhipu'
    protocol_type   TEXT NOT NULL                 -- 'openai-chat' / 'anthropic-messages' / 'gemini-generate'
);

CREATE TABLE provider_credential (
    id              UUID PRIMARY KEY,
    provider_id     UUID NOT NULL REFERENCES provider(id),
    encrypted_key   BYTEA NOT NULL,
    account_label   TEXT,
    org_id          TEXT,
    billing_email   TEXT,
    metadata        JSONB DEFAULT '{}',
    status          TEXT NOT NULL DEFAULT 'active',
    weight          INT NOT NULL DEFAULT 1,
    created_at      TIMESTAMP NOT NULL DEFAULT now(),
    updated_at      TIMESTAMP NOT NULL DEFAULT now()
);
CREATE INDEX idx_provider_credential_account_label
  ON provider_credential (provider_id, account_label);

CREATE TABLE provider_model (
    id              UUID PRIMARY KEY,
    provider_id     UUID NOT NULL REFERENCES provider(id),
    name            TEXT NOT NULL,                -- 'glm-5'
    actual_path     TEXT NOT NULL,                -- 上游实际路径
    protocol        TEXT NOT NULL,
    UNIQUE (provider_id, name)
);

CREATE TABLE procurement_tariff (
    id                  UUID PRIMARY KEY,
    provider_id         UUID NOT NULL REFERENCES provider(id),
    model_id            UUID NOT NULL REFERENCES provider_model(id),
    effective_start     TIMESTAMP NOT NULL,
    effective_end       TIMESTAMP,
    version             BIGINT NOT NULL,
    source_currency     TEXT NOT NULL,             -- 'USD' / 'CNY' / 'EUR'
    spec                JSONB NOT NULL,
    UNIQUE (provider_id, model_id, version)
);

-- ============================================================
-- L2 定价侧
-- ============================================================
CREATE TABLE customer_plan (
    id              UUID PRIMARY KEY,
    name            TEXT NOT NULL,
    plan_type       TEXT NOT NULL,                 -- 'pay_as_you_go' | 'package' | 'free' | 'hybrid'
    description     TEXT,
    status          TEXT NOT NULL DEFAULT 'active'
);

CREATE TABLE customer_tariff (
    id              UUID PRIMARY KEY,
    name            TEXT NOT NULL,
    spec            JSONB NOT NULL
);

CREATE TABLE plan_rule (
    id                  UUID PRIMARY KEY,
    plan_id             UUID NOT NULL REFERENCES customer_plan(id),
    scope_type          TEXT NOT NULL,
    metric              TEXT NOT NULL,             -- 'cost' | 'tokens' | 'requests'
    control_semantic    TEXT NOT NULL,             -- 'hard_cutoff' | 'settle_only'
    period_kind         TEXT NOT NULL,             -- 'day' | 'month' | 'lifetime'
    customer_tariff_id  UUID REFERENCES customer_tariff(id),    -- metric=cost 时必填
    initial_amount      NUMERIC,                                 -- metric=cost 时
    initial_count       BIGINT,                                  -- metric=requests/tokens 时
    CHECK (
        (metric = 'cost'      AND customer_tariff_id IS NOT NULL AND initial_amount IS NOT NULL) OR
        (metric IN ('requests','tokens') AND initial_count IS NOT NULL)
    )
);

-- ============================================================
-- 汇率（L3 编译时引用）
-- ============================================================
CREATE TABLE forex_rate (
    id              UUID PRIMARY KEY,
    source_currency TEXT NOT NULL,
    base_currency   TEXT NOT NULL,
    rate            NUMERIC NOT NULL,
    effective_at    TIMESTAMP NOT NULL,
    source          TEXT                          -- 'manual' / 'auto:xe.com' / ...
);
CREATE INDEX idx_forex_rate_lookup
  ON forex_rate (source_currency, base_currency, effective_at DESC);
```

---

## 十一、迁移路径

复用父 ADR 的 V1→V3 阶段：

| 阶段 | 本设计涉及动作 |
|---|---|
| **V1**（加字段，纯增量） | - 建 `customer_plan` / `customer_tariff` / `plan_rule` / `forex_rate` 表<br>- L3 compiler 增量：编译 customer_tariff 写入 Redis（`gw:tariff:customer:*`）<br>- 网关增量：加 6 个 FormEvaluator 实现（仅注册，不在主路径使用） |
| **V2**（决策切换） | - 网关启用 FormEvaluator 路径（feature flag）<br>- 旧硬编码 tariff struct 标 deprecated<br>- 监控对账：旧路径 vs 新路径计算结果一致性 ≥ 99.99%<br>- ProviderAccount 删除 migration |
| **V3**（破坏式） | - 删除旧 tariff 硬编码结构<br>- 删除 ProviderAccount 类型 / API / 前端页面 |
| **V4** | - 加 FormEvaluator 扩展点（如未来新形态计费） |

---

## 十二、不变量（验收清单）

| ID | 不变量 | 验收 |
|---|---|---|
| INV-G | 网关代码无 currency 字符串 | `grep -rE '"USD"\|"CNY"\|"EUR"\|currency' internal/ --include='*.go'` 0 命中（除 tariff 注释） |
| INV-H | ModelTariff 字段无 Currency | struct 定义里不存在 `Currency string` 字段 |
| INV-I | UsageEvent 字段无 Currency | events.go 不存在 `Currency string` 顶层字段 |
| INV-J | 价格运算只发生在 FormEvaluator 内部 | `*ModelTariff` 不被外传到 strategy / state / lua |
| INV-K | 网关代码无厂商名常量 | `grep -rE '"openai"\|"zhipu"\|"anthropic"' internal/auth/ internal/observe/ --include='*.go'` 0 命中 |
| INV-L | 网关代码无具体价格数字 | `grep -rE '\b\d{3,}_nano\|price.*= *\d+' internal/auth/ --include='*.go'` 0 命中 |
| INV-M | Forms 集合显式枚举 | `Forms map` 字面量列表，加项需 review |
| INV-N | control-server 代码无 ProviderAccount 类型 | `grep -rn 'ProviderAccount' --include='*.go' D:/github/tokenplatform-control-server/` 0 命中 |
| INV-O | ops API 无 /provider-accounts 路由 | `grep -rn '/provider-accounts' --include='*.go' D:/github/tokenplatform-control-server/api/` 0 命中 |
| INV-P | 网关代码无 ProviderAccount 字符串 | 同上对 gateway 仓库 |
| INV-Q | binding.tariff_ref 只指向 customer:* | 路径不允许直接引用 procurement:*（procurement 仅作为 markup base） |

---

## 十三、走查示例

### 13.1 智谱阈值从 32k 改 64k

```
T0      运营 ops 后台：procurement_tariff.spec.components[0].params.tiers[0].max_tokens 32000 → 64000
T0+50ms control-server compiler 检测到变更：
        - 重编译该 tariff，汇率归一
        - 写 gw:tariff:procurement:zhipu:glm-5 (version+=1)
        - keymeta 不必重编译（runtime markup 路径）
T0+60ms Redis pub/sub: gw:tariff:changes
T0+62ms 网关 internal/configsync 收到，atomic 替换本地缓存
T0+62ms+ε 下一笔智谱请求按 64k 阈值算费

网关代码改动: 0 行
重启: 0 次
重发版: 0 次
```

### 13.2 客户充值后跑一笔 OpenAI gpt-4o

```
配置:
  customer_plan: ACME 走 plan_premium
  plan_rule: scope=tenant, metric=cost, control=hard_cutoff, period=month, initial_amount=¥100
  customer_tariff_id: 指向 'premium x1.2 markup'

T0 ACME 充值 ¥100:
   - 控制面 TOPUP 接口
   - 按当时汇率 (¥1=$0.14): ¥100 → $14
   - 写 gw:rt:amount:tenant:acme:cost:202605 { remaining: 14_000_000 }

T1 ACME 调用 gpt-4o (input=500, max_output=1000):
   - 网关路由到 openai/gpt-4o
   - 查 keymeta: bindings = [{tenant, acme, cost, hard_cutoff, period=202605, ref=customer:plan_premium}]
   - MarkupFormEvaluator:
     - 查 gw:tariff:procurement:openai:gpt-4o (price_nano: 15000/output, 5000/input)
     - estimated = (500*5000 + 1000*15000) * 12000/10000 = 21_000_000 nano = 21_000 micro
   - Lua reserve:
     - remaining (14_000_000) >= 21_000? YES, OK
     - remaining: 14_000_000 - 21_000 = 13_979_000
     - pending_reserved: 21_000

T2 上游返回 (usage: input=512, output=843):
   - actual_cost = (512*5000 + 843*15000) * 1.2 = 18_249_600 nano = 18_249 micro
   - Lua settle:
     - pending_reserved -= 21_000 → 0
     - settled_used += 18_249
     - remaining += (21_000 - 18_249) = +2751 (退多扣)
   - 最终: remaining=13_981_751, settled_used=18_249

T3 UsageEvent:
   { cost: 18_249, labels: { tenant_id: "acme", provider: "openai", model: "gpt-4o" } }

T4 异步:
   - billing 系统消费 UsageEvent
   - 查 procurement tariff，算采购成本: (512*5000 + 843*15000) = 15_208_000 nano = 15_208 micro
   - 写采购成本归集表
```

### 13.3 套餐 + 按量混合

```
配置:
  plan: enterprise_combo
  plan_rule 1: scope=tenant, metric=requests, control=hard_cutoff, period=month, initial_count=10000
  plan_rule 2: scope=tenant, metric=cost,     control=hard_cutoff, period=month,
               initial_amount=¥500, tariff=customer:overage_rate

keymeta.amount_bindings:
  - {tenant, acme, requests, hard_cutoff, 202605, tariff_ref=null}
  - {tenant, acme, cost,     hard_cutoff, 202605, tariff_ref=customer:overage_rate}

每次请求：
  Lua reserve 跨两 binding:
    Phase 1: 检查 requests state + cost state
    Phase 2: requests -1, cost -estimated

如果 requests 用完（remaining=0），Phase 1 第一条失败 → 整体 reject 402
  → 提示 "请求次数套餐已用完"

如果 requests 未用完但 cost 不足 → Phase 1 第二条失败
  → 提示 "余额不足"

混合行为天然由"任一 binding 失败即整体失败"实现，**无任何分支代码**。
```

---

## 十四、各层职责边界（速查）

| 层 | 只做 | 不做 |
|---|---|---|
| L1 | 录入原始价格规则（任何形态、任何货币） | 不做汇率换算、不做客户匹配 |
| L2 | 录入套餐与客户定价（可引用 L1） | 不直接被网关读 |
| L3 | 汇率归一、笛卡尔积折叠成 binding、写 Redis | 不参与请求路径 |
| L4 | int64 nano/micro，无货币、无套餐二字 | 不存原始货币 |
| L5 | FormEvaluator + Lua 原子 | 不识别厂商/货币/套餐/markup 语义 |

---

## 十五、一句话总结

**采购复杂性进 L1，定价复杂性进 L2，所有复杂性的解构与汇率归一在 L3 编译一次性完成，L4 Redis 只剩 int64 + 接口元数据，L5 网关只跑 6 个 FormEvaluator + Lua。价格规则要变只动 L1/L2 数据，网关代码岿然不动。**
