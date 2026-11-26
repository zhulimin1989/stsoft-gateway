# `amount_usd` 端到端分析

更新时间：2026-05-08

> 本文聚焦 `metric=amount_usd` 这一个 metric 的端到端实现：到底限的什么、涉及哪些组件、要做什么。
>
> 互补文档：
> - `网关账务闭环现状与改造方案_2026-05-07.md`（gateway 单仓视角的 phase 拆分）
> - `控制面与网关账务闭环联合设计_2026-05-07.md`（双仓 PG schema + Redis 规划）
>
> 本文不重复那两份的 phase 拆分，而是把"amount_usd"这一个数据维度从语义、数据类型、采集、累计、扣减、校验、观测、边界都讲清楚。

---

## 一、amount_usd 到底限的是什么

### 1.1 语义定位

`amount_usd` 是 **EffectivePolicy 的 metric 取值之一**（与 `token / tokens_total / request / rpm / tpm / cc` 平级）。schema 在 `internal/model/policy.go:33` 已接受：

```go
allowedMetrics = map[string]struct{}{
    "token": {}, "tokens": {}, "tokens_total": {},
    "request": {}, "amount_usd": {}, "rpm": {}, "tpm": {}, "cc": {},
}
```

**但生产路径完全没接入**：搜全仓 `amount_usd / AmountUSD / cost_usd` 仅出现在文档和 schema 校验列表，**没有任何运行时代码**会按这个 metric 累计或扣减。

### 1.2 它和其他 metric 的关系

| metric | 单位 | 计量来源 | 累计语义 | 扣减时机 |
|---|---|---|---|---|
| `token` / `tokens_total` | 个 | upstream usage `total_tokens` | 累计型 | finalize 时 settled += actual |
| `request` | 个 | 请求计数 | 累计型 | finalize 时 +1 |
| `rpm` | 个 / 60s 窗口 | 请求计数 | 窗口型 | admission 时 +1（不回滚） |
| `tpm` | 个 / 60s 窗口 | upstream usage | 窗口型 | admission 时 +estimated；finalize 时 corrector 修正 delta |
| `cc` | 个 | 并发 lease | 占用型 | admission 时 lease；finalize/janitor 释放 |
| **`amount_usd`** | **USD（精度问题见 §三）** | **`tokens × price(model, provider)`** | **累计型** | **finalize 时 settled += actual_cost** |

**结论**：`amount_usd` 在控制语义上和 `token` 完全对齐——都是累计型、都有 pending+settled、都需要周期重置。区别只是**单位不同 + 价格表换算**。

### 1.3 它能搭哪些 policy_type / control_semantic / scope

参照矩阵（`internal/model/policy.go:10-28`）：

| policy_type | 合法 control_semantic | 用 amount_usd 的产品形态 |
|---|---|---|
| `quota` | hard_cutoff | "用户月预算 100 USD，超了拒绝" |
| `quota` | accumulate_record | "只记账，不拒绝"——计费看板 |
| `quota` | degrade | "100 USD 后切到便宜模型"（需要 meta.degrade_target） |
| `budget` | hard_cutoff | "采购侧月预算 10 万 USD"（provider scope） |
| `budget` | accumulate_record | post-paid 模式：客户实际花了多少厂商成本 |
| `budget` | degrade | provider 预算超后切备用 provider |
| `concurrency` | lease | ❌ 不合法（lease 必须 metric=cc） |
| `rate_limit` | window_reject | ❌ 不应该——把"每分钟最多花 X USD"的语义留给 quota+短 period |

**配套必填字段**：
- `period_kind`（`amount_usd` 必须有周期，否则就是 lifetime）
- `limit_value`（USD 上限，**单位见 §三**）
- `runtime_keys`（`family=quota` 或 `family=budget`，pending+settled 模板）

### 1.4 谁的 USD（subject + scope 维度）

`amount_usd` 不是单一存储——它跨多个 subject_side × scope 组合：

```text
subject_side=user × scope=key       → 单 Key 月预算（最常见）
subject_side=user × scope=app       → 单 App 月预算
subject_side=user × scope=tenant    → 整个租户月预算
subject_side=user × scope=workspace
subject_side=procurement × scope=provider          → "对 OpenAI 的月度采购预算"
subject_side=procurement × scope=provider_account  → "OpenAI 子账号 prod-1 的预算"
subject_side=procurement × scope=model             → "对 gpt-4o 这个 model 的月度采购预算"
subject_side=platform × scope=tenant               → 平台给某租户兜底
```

**关键**：`subject_side` 决定算的是 **客户付费视角（user）** 还是 **平台采购视角（procurement）**。同一次请求会**同时**触发多条 amount_usd policy（user 侧 + procurement 侧），分别累计在不同 Redis key。

### 1.5 售价 vs 厂商成本（关键区分）

LiteLLM 简化成一个 `response_cost` float。**我们的产品形态不能这么糙**：

| 概念 | 定义 | 用途 |
|---|---|---|
| **vendor_cost** | upstream provider 实际报价 × tokens（不含溢价） | 平台采购侧 budget、对账、毛利核算 |
| **charged_cost** | 平台对客户的售价 × tokens（含溢价 / 折扣 / 套餐） | 用户侧 quota、客户账单、计费 |
| **list_price** | 牌价（厂商官方价） | 兜底，可能滞后于 vendor_cost |

**对应 policy 用法**：
- `subject_side=user, metric=amount_usd` → 用 `charged_cost`
- `subject_side=procurement, metric=amount_usd` → 用 `vendor_cost`
- `subject_side=platform` → 看场景，一般用 `vendor_cost`

**实现要点**：cost calculator **必须输出两个值**（vendor + charged），admission/finalize 按 policy 的 `subject_side` 选用不同字段 INCRBY。

LiteLLM 没有这个区分（它就是个 SDK，不分销），我们必须有。

---

## 二、一笔 amount_usd 是怎么从无到有算出来的

### 2.1 数据流

```text
请求进入
  ↓
ingress decoder → rc.Std 含 messages
  ↓
admission（PolicyResolver + UnifiedPolicyGate）
  ├─ 估算 input_tokens = 函数(rc.Std.Messages)
  ├─ 估算 output_tokens = rc.MaxTokens（保守）
  ├─ 查价：prices[provider][model] → {input_rate, output_rate, cache_*_rate}
  ├─ estimated_cost = input_tokens × input_rate + output_tokens × output_rate
  ├─ Lua 原子 INCRBY pending {estimated_cost}
  └─ 若超 limit_value → reject
  ↓
upstream call（SSE 或 sync）
  ↓
response 完成，rc.InputTokens / OutputTokens / CacheHitTokens / CacheWriteTokens 已填
  ↓
finalize（dispatch.finalizer）
  ├─ actual_cost = ...
  ├─ Lua 原子：DECRBY pending {estimated} + INCRBY settled {actual}
  └─ 若 actual > estimated 触发软告警（实际超估）
  ↓
UsageEvent 发出，含 cost_nanos / cost_breakdown / pricing_version
```

### 2.2 cost 公式（按 provider）

每个 provider 的 cost 拆分不一样，必须分别处理：

#### OpenAI / Azure
```python
cost = (prompt_tokens - cached_tokens) × input_rate
     + cached_tokens × cached_rate           # 通常是 input_rate × 0.5
     + completion_tokens × output_rate
     + reasoning_tokens × output_rate         # o-series：和 output 同价
```
- `cached_tokens` 来自 `usage.prompt_tokens_details.cached_tokens`
- `reasoning_tokens` 来自 `usage.completion_tokens_details.reasoning_tokens`

#### Anthropic
```python
cost = input_tokens × input_rate
     + cache_creation_input_tokens × input_rate × 1.0   # 创建缓存：1x input
     + cache_read_input_tokens × input_rate × 0.1       # 命中缓存：10% input
     + output_tokens × output_rate
```
- 字段在 `usage.cache_creation_input_tokens / cache_read_input_tokens`
- 注意 Anthropic 的 cache 价格折扣比 OpenAI 大（10% vs 50%）

#### Gemini / Vertex
```python
cost = prompt_tokens × input_rate
     + cached_tokens × cache_rate              # 通常是 input × 0.25
     + candidates_tokens × output_rate
     + thoughts_tokens × output_rate           # Gemini 2 thinking
```
- `prompt_tokens` 在 `usageMetadata.promptTokenCount`
- `cached_tokens` 在 `usageMetadata.cachedContentTokenCount`
- `candidates_tokens` 在 `usageMetadata.candidatesTokenCount`
- `thoughts_tokens` 在 `usageMetadata.thoughtsTokenCount`

#### Bedrock (Converse)
- Anthropic-on-Bedrock 走 Anthropic 公式
- Cohere-on-Bedrock 不同
- 价格按 region 不同（同 model 不同 region 不同价）

#### 多模态（image / audio）
- `image_tokens × image_rate` 或 per-image 计费
- `audio_seconds × audio_rate`（TTS / Whisper）
- 这些字段已在 `model.UsageActual` 留了位置（`internal/model/policy.go:231-244`）

### 2.3 估算函数（admission 阶段没有真实 tokens）

```go
// pseudo:
func EstimateInputTokens(rc *RequestContext) int64 {
    if rc.Std != nil && len(rc.Std.Messages) > 0 {
        total := 0
        for _, msg := range rc.Std.Messages {
            total += len(msg.Content)
        }
        return int64(total / 4)  // 4 字符 ≈ 1 token 粗估
    }
    return int64(rc.BodySize / 4)
}

func EstimateOutputTokens(rc *RequestContext) int64 {
    if rc.MaxTokens > 0 {
        return int64(rc.MaxTokens)  // 用户给上限当估值（保守）
    }
    return 4096  // 默认
}
```

**估算精度差异**：
- input：通常误差 ±10%（tokenizer 不同）
- output：差异最大——用户写 `max_tokens=4096` 但实际只输出 50 token，估算高 80×
- 解决方案：**预留 buffer 但不太大**，admission 用估算值预占；finalize 用真实值修正（DECRBY 估算 + INCRBY 真实）

### 2.4 估算 vs 真实的修正语义

```text
admission 时：pending += estimated
finalize 时：
  pending -= estimated   # 把估算值还回去
  settled += actual      # 真实值入账
```

这正是已经在用的 `quota_settler` 逻辑（`finalize_ledger`），**只需要换个 metric 维度**——之前是 token 数，现在是 USD nanos。

---

## 三、数值精度选型（关键决策）

### 3.1 价格的范围

最便宜：gpt-4o-mini input `$0.15/M tokens` = `0.15 micro/token` = `150 nano/token`
最贵：claude-opus-4 output `$75/M tokens` = `75 micro/token` = `75000 nano/token`
未来更便宜：开源模型可能 `$0.01/M tokens` = `0.01 micro/token` = `10 nano/token`

### 3.2 三种方案

| 方案 | 单位 | 优点 | 缺点 |
|---|---|---|---|
| A. float64 | USD | 直觉简单 | Redis `INCRBYFLOAT` 不支持 Lua 原子 / 累加 drift |
| B. micros (int64) | 1 USD = 10⁶ μUSD | INCRBY 原子，足够大（int64 max ≈ 9.2e12 USD） | 单 token 价格 < 1 micro 时被舍入 |
| C. **nanos (int64)** ★ | **1 USD = 10⁹ nanos** | **INCRBY 原子；单 token 精度足够（10 nano/token 起步）；累计上限 9.2e9 USD 足够** | **数值大，需要展示层 / 10⁹ 转 USD** |

**推荐 C（nanos）**：

- 价格存储：`int64 nanos_per_token`（gpt-4o output 写 `15000`）
- 累计存储：`int64 nanos`（pending / settled / limit_value 全部 nanos）
- 单次成本：`tokens × nanos_per_token`，结果直接是 nanos，无需浮点

### 3.3 LimitValue 单位约定

`EffectivePolicy.LimitValue int64` 已存在。当 `metric=amount_usd` 时，约定：

> **LimitValue 单位 = nanos（1 USD = 10⁹ nanos）**

例：100 USD/月 → `limit_value = 100_000_000_000`

需要 schema validation 加这一条：

```go
// model/policy.go Validate()
if p.Metric == "amount_usd" && p.LimitValue < 0 {
    return fmt.Errorf("amount_usd limit_value must be non-negative nanos")
}
// 软上限：limit_value > 1e15 nanos (1M USD) 时告警，避免误填 USD 整数
```

### 3.4 Lua 兼容性

`luaQuotaReserve`（`internal/auth/quota_helpers.go`）目前操作的就是 int64 / Lua number。Lua number 是 double，但 INCRBY 走 Redis 原生命令，原子性保证在 Redis 端。

**唯一 caveat**：Lua 内部 `tonumber()` 返回 double，超过 2^53 (≈9e15 nanos = 9e6 USD) 会丢精度。同一 Lua 调用内的 reserve 不会到这量级，**安全**。但要在 reservation 多 policy 累加时小心（如果一笔请求 reserve 10⁷ USD，会到极限）。生产场景不会，**忽略**。

---

## 四、价格基础设施（最大缺口）

### 4.1 价格表 schema（control-server PG）

```sql
CREATE TABLE model_pricing (
    id              UUID PRIMARY KEY,
    provider        TEXT NOT NULL,           -- "openai" / "anthropic" / "gemini" / "bedrock-us-east-1"
    model           TEXT NOT NULL,           -- "gpt-4o" / "claude-3-5-sonnet" / ...
    region          TEXT,                    -- bedrock 等需要
    
    -- 厂商成本（vendor_cost 来源）
    vendor_input_nanos_per_token       BIGINT NOT NULL,
    vendor_output_nanos_per_token      BIGINT NOT NULL,
    vendor_cache_read_nanos_per_token  BIGINT,
    vendor_cache_write_nanos_per_token BIGINT,
    vendor_image_nanos_per_unit        BIGINT,
    vendor_audio_nanos_per_second      BIGINT,
    vendor_reasoning_nanos_per_token   BIGINT,    -- o-series
    
    -- 售价（charged_cost 来源；可与 vendor 不同）
    charged_input_nanos_per_token       BIGINT NOT NULL,
    charged_output_nanos_per_token      BIGINT NOT NULL,
    charged_cache_read_nanos_per_token  BIGINT,
    charged_cache_write_nanos_per_token BIGINT,
    charged_image_nanos_per_unit        BIGINT,
    charged_audio_nanos_per_second      BIGINT,
    charged_reasoning_nanos_per_token   BIGINT,
    
    -- 元数据
    currency        TEXT DEFAULT 'USD',
    effective_from  TIMESTAMPTZ NOT NULL,
    effective_to    TIMESTAMPTZ,
    version         BIGINT NOT NULL,         -- 单调递增
    source          TEXT,                    -- "litellm-import" / "manual" / "vendor-api"
    notes           TEXT,
    
    UNIQUE (provider, model, region, effective_from, version)
);

CREATE INDEX idx_model_pricing_active 
    ON model_pricing (provider, model, region) 
    WHERE effective_to IS NULL;
```

**版本字段**意义：每条 spend 记录锚定 `pricing_version`，事后调价不影响历史账。

### 4.2 价格表来源

| 来源 | 用途 | 维护方 |
|---|---|---|
| LiteLLM `model_prices_and_context_window.json` | 初始导入兜底 | 自动化 import 脚本 |
| 厂商官方价（OpenAI / Anthropic 文档） | 校准 vendor 价 | 运营手工 |
| 私有合同价 | 大客户自定义售价 | 销售工单 |
| 平台溢价规则 | charged = vendor × (1 + margin) | 运营策略表 |

### 4.3 Redis 下发

```text
gw:model_pricing                  HASH
  field: "{provider}:{model}:{region|''}"
  value: JSON
    {
      "version": 12345,
      "vendor": {input, output, cache_read, cache_write, ...},
      "charged": {input, output, cache_read, cache_write, ...},
      "effective_from": "2026-05-08T00:00:00Z"
    }

gw:config:rev:pricing             STRING  当前版本号
gw:config:update                  PUBSUB  type="pricing_update", revision=N
```

**控制面发布**：和 `gw:keymeta` / `gw:tenants` 一样的 publisher pattern——HSet + Publish。

**网关订阅**：`runtime.ConfigSubscriber` 加 `pricing_update` 处理分支，更新 `runtime.PriceStore` LRU。

### 4.4 网关侧 PriceStore

```go
// internal/runtime/price_store.go (新)
package runtime

type ModelPriceRates struct {
    Input              int64  // nanos per token
    Output             int64
    CacheRead          int64
    CacheWrite         int64
    Reasoning          int64
    ImagePerUnit       int64
    AudioPerSecond     int64
}

type ModelPrice struct {
    Vendor     ModelPriceRates
    Charged    ModelPriceRates
    Version    int64
    EffectiveFrom time.Time
}

type PriceStore interface {
    Get(provider, model, region string) *ModelPrice
}
```

**LRU 缓存大小**：1000+（一个 model × region 对一条），TTL 不设——靠 PubSub invalidate。

---

## 五、Cost calculator（gateway 新增）

### 5.1 包结构

```text
internal/cost/
  calculator.go         # 主接口 + 路由分发
  openai.go             # OpenAI / Azure 公式
  anthropic.go          # Anthropic 公式
  gemini.go             # Gemini 公式
  bedrock.go            # Bedrock per-family
  multimodal.go         # image / audio
  estimator.go          # admission 阶段的估算
  calculator_test.go    # 价格 × 字段映射的 golden
```

### 5.2 核心接口

```go
type CostBreakdown struct {
    InputNanos          int64
    OutputNanos         int64
    CacheReadNanos      int64
    CacheWriteNanos     int64
    ReasoningNanos      int64
    ImageNanos          int64
    AudioNanos          int64
    
    TotalNanos          int64  // 各项之和
    PricingVersion      int64  // 锚定版本
}

type Calculator interface {
    // Estimate 在 admission 阶段调用，只用 max_tokens + body 估算
    Estimate(rc *model.RequestContext, prices *runtime.ModelPrice) (vendor, charged CostBreakdown, err error)
    
    // Actual 在 finalize 阶段调用，用 rc.InputTokens / OutputTokens / CacheHitTokens 等真实值
    Actual(rc *model.RequestContext, prices *runtime.ModelPrice) (vendor, charged CostBreakdown, err error)
}
```

**注意**返回两个 breakdown：vendor + charged。policy 按 subject_side 选用。

### 5.3 RequestContext 需要的字段

已经有的（看 `internal/model/request_context.go`）：
- `rc.InputTokens / OutputTokens / TotalTokens`
- `rc.CacheHitTokens / CacheWriteTokens / CacheMissTokens`
- `rc.ReasoningTokens`
- `rc.UpstreamModel / ProviderID`

**需要补的**：
- `rc.ImageCount`（已在 `UsageActual.ImageRequests`，但 rc 上没有顶层字段）
- `rc.AudioSeconds`
- `rc.Region`（bedrock 需要）

### 5.4 estimator vs actual 共用 internal helper

```go
func computeBreakdown(rates ModelPriceRates, t TokenCounts) CostBreakdown {
    return CostBreakdown{
        InputNanos:     t.Input × rates.Input,
        OutputNanos:    t.Output × rates.Output,
        CacheReadNanos: t.CacheRead × rates.CacheRead,
        ...
        TotalNanos:     sum...,
    }
}
```

estimator 喂"估算 token counts"，actual 喂"实际 token counts"。一个函数。

---

## 六、Admission 路径改造

### 6.1 quota_policy_evaluator.go 的扩展

`internal/auth/quota_policy_evaluator.go` 当前的 `EvaluateQuotaAdmission` 只处理 `metric ∈ {token, tokens_total}`：
1. 估算 input_tokens
2. reserve_amount = input + max_tokens
3. Lua check + INCRBY pending

需要加一条 **`metric=amount_usd` 分支**：

```go
func (e *redisQuotaPolicyEvaluator) EvaluateQuotaAdmission(...) {
    for _, policy := range policies {
        switch policy.Metric {
        case "token", "tokens_total":
            reserveAmount = estimateTokens  // 现有逻辑
        case "amount_usd":
            // 新逻辑
            prices := e.priceStore.Get(rc.ProviderID, rc.UpstreamModel, rc.Region)
            if prices == nil {
                // 价格表缺失：fail-closed？fail-open？
                // 推荐：fail-open + 严重告警，因为 Redis 里没价格表是配置问题，不是用户问题
                continue
            }
            
            inputEst := estimateInputTokens(rc)
            outputEst := int64(rc.MaxTokens)
            
            rates := selectRates(prices, policy.SubjectSide)  // user → charged, procurement → vendor
            reserveAmount = inputEst*rates.Input + outputEst*rates.Output
            // cache 估算困难，admission 不算 cache cost；finalize 时用真实值修正
        }
    }
    
    // Lua 调用同 token 路径，只是 reserveAmount 单位换了
    luaQuotaReserve(...)
}
```

`selectRates`：

```go
func selectRates(p *ModelPrice, side string) ModelPriceRates {
    switch side {
    case "procurement", "platform":
        return p.Vendor
    default:  // user
        return p.Charged
    }
}
```

### 6.2 Lua 脚本不需要改

`luaQuotaReserve` 操作的就是整数累加 + 比较，单位是 token 还是 nanos 它不关心。**只换 evaluator 喂进去的数**。

### 6.3 Reservation 字段加单位

`model.QuotaReservation` 加：

```go
type QuotaReservation struct {
    ...
    Reserved      int64           // 既存：amount in 某 metric 的 unit
    MetricUnit    string          // 新增："token" / "amount_usd_nanos"
    PricingVersion int64          // 新增：amount_usd 时锚定的 pricing version
}
```

finalize 时按 MetricUnit 决定怎么解读 Reserved。

---

## 七、Finalize 路径改造

### 7.1 actual cost 计算

`internal/dispatch/finalizer.go` 当前只 settle token 数。需要在 ledger 序列化前增一步：

```go
func (f *redisRequestFinalizer) Finalize(ctx, rc) {
    // 算 actual cost（所有 amount_usd reservation 公用一次计算）
    if hasAmountUsdReservation(rc) {
        prices := f.priceStore.Get(rc.ProviderID, rc.UpstreamModel, rc.Region)
        vendor, charged, _ := f.costCalc.Actual(rc, prices)
        rc.ActualCostVendor = vendor.TotalNanos
        rc.ActualCostCharged = charged.TotalNanos
        rc.PricingVersion = prices.Version
    }
    
    // 现有 ledger build：现在每条 reservation 知道 actual
    ledger := buildFinalizePendingLedger(rc, settlement)
    // ...
}
```

### 7.2 Ledger 字段补齐

```go
type QuotaReservation struct {
    ...
    Actual          int64    // 新：metric 单位下的实际值（token 数 或 nanos）
    Settlement      string   // settle / rollback / pending
}
```

### 7.3 Lua settle/rollback 不需改

`luaRequestFinalize` 也是按整数加减。

### 7.4 cost > estimated 的告警

```go
if charged.TotalNanos > reserveCharged {
    observe.RecordAlert(rc, "finalize", "cost_overrun", "warning", ...)
}
```

不拒绝（请求已经发出去了），但留观测。

---

## 八、UsageEvent / 观测扩展

### 8.1 字段加在哪

`model.RequestContext` 已经有 `UsageActual` 类型的位置（`policy.go:231-244`），但没接入 RequestEvent。

需要在 `model.RequestEvent` 或其 Usage 子结构上加：

```go
type EventUsage struct {
    InputTokens          int64
    OutputTokens         int64
    TotalTokens          int64
    CacheHitTokens       int64
    CacheWriteTokens     int64
    ReasoningTokens      int64
    
    // 新增 amount_usd 相关
    VendorCostNanos      int64
    ChargedCostNanos     int64
    CostBreakdown        CostBreakdown   // 详细分项
    PricingVersion       int64
}
```

### 8.2 schema 同步

`internal/observe/contracts/request_event.schema.json` / `usage_event.schema.json` 加字段，`GATEWAY_UPDATE_SCHEMAS=1 go test` 刷新固定值。

### 8.3 ErrorEvent 也需要

请求失败但已经发到上游的场景（如 SSE 中途断），可能也要记账（如果按断连前部分计费）。Error event 也加 cost 字段。

---

## 九、校验规则（编译期 + 运行期）

### 9.1 control-server 编译时

`internal/policy/validate.go`：

```go
if draft.Metric == "amount_usd" {
    // 1. policy_type 必须是 quota / budget
    if draft.CapabilityType != "quota" && draft.CapabilityType != "budget" {
        return error
    }
    // 2. period_kind 必填
    if draft.PeriodKind == "" {
        return error  // amount_usd 没有"全局无周期"的合理形态
    }
    // 3. limit_value 必填（unlimited 时可为 0）
    if !draft.Unlimited && (draft.LimitValue == nil || *draft.LimitValue <= 0) {
        return error
    }
    // 4. limit_value 单位告警
    if *draft.LimitValue < 1_000_000 {
        warning("amount_usd limit_value < 0.001 USD: 检查是否误填 USD 整数而非 nanos")
    }
}
```

### 9.2 gateway 加载时

`model/policy.go:Validate()` 已经有矩阵校验。补：

```go
if p.Metric == "amount_usd" {
    if p.PolicyType != "quota" && p.PolicyType != "budget" {
        return error
    }
    if p.PeriodKind == "" {
        return error
    }
}
```

### 9.3 父子限校验

control-server compiler 加：当一条 user × scope=key × amount_usd × period=monthly policy 被发布时，校验：
- 同一 tenant 下所有 key 的 amount_usd policy 限额之和 ≤ tenant 级 amount_usd limit
- 类似 LiteLLM `_check_key_model_specific_limits`

### 9.4 运行时缺价格的处理

价格表 miss 时的策略需要拍板：

| 选项 | 行为 | 风险 |
|---|---|---|
| Fail-closed | 拒绝请求，要求先配价 | 配置漏一条全局停摆 |
| Fail-open + skip policy | 跳过这条 amount_usd policy，其他 policy 正常 | 配置漏导致客户白嫖 |
| Fail-open + use vendor list_price | 用兜底默认价（LiteLLM JSON）| 默认价可能滞后 |

**推荐：Fail-open + skip + 严重告警**，配合后台 reconcile job 核对历史成本。配置漏价是"不该发生"的，让请求继续但喷告警。

---

## 十、周期重置（与 token 一致）

`amount_usd` 的 period 语义和 `token` 完全一样：

- `period_kind=daily` → period_id=YYYY-MM-DD，跨天自动新 key
- `period_kind=monthly` → YYYY-MM
- `period_kind=contract` → contract:{contract_id}（合同期）

Redis key 模板：

```text
gw2:quota:user:tenant:{tid}:amount_usd:{period_id}:pending
gw2:quota:user:tenant:{tid}:amount_usd:{period_id}:settled
gw2:budget:procurement:provider:{pid}:amount_usd:{period_id}:pending
gw2:budget:procurement:provider:{pid}:amount_usd:{period_id}:settled
```

**自然过期**：跨周期后旧 key TTL 到期就清。`runtime_keys.PendingSuffix` / `SettledSuffix` 模板已经支持 `{period_id}` 占位符。

---

## 十一、边界与陷阱

### 11.1 流式断连

**问题**：用户客户端断连，rc.OutputTokens 可能只到一半。
- 估算 reserve 的是"全部 max_tokens × output_rate"
- 实际只产出一半 → actual_cost 远小于 reserved
- finalize 时正常 settle actual + rollback (reserved - actual)

**陷阱**：如果 actual_cost 计算前 panic，要靠 `finalize_janitor` 兜底。**janitor 必须用 reserved 值 rollback**（不能用 actual=0，因为那样厂商钱白付）——这是已有逻辑，沿用即可。

### 11.2 cache miss / hit 的 admission 估算

admission 时**不知道**会不会命中 cache。
- Anthropic：cache 命中 input cost 折 90%
- Gemini：cache 命中折 75%

策略：**admission 按全价估**（保守预占多），finalize 按实际折扣 settle。结果：偶尔 reserved > settled 较多，正常。

如果 cache hit 率稳定 > 50%，可以做一个 ML 估算系数，但 v1 不需要。

### 11.3 vendor 调价（pricing_version 锚定）

T 时刻 pricing v=12 → 一笔请求 reserve 100 nanos
T+5min vendor 调价 pricing v=13（input rate +20%）
T+10min 同请求 finalize → 用哪个版本？

**选项 A**：用 reserve 时锚定的 v=12 → 本笔账 nanos 不变
**选项 B**：用 finalize 时最新 v=13 → 本笔账重算

**推荐 A**：每条 reservation 锚 `PricingVersion`，finalize 时 lookup 历史版本计算。这是为什么 `model_pricing` 表保留所有历史版本。

LiteLLM 是 B（每次重读 model_cost dict），简单但不严谨。我们要 A。

### 11.4 0-cost 模型

自部署模型 / 试用 / 内部测试可能 cost = 0。处理：
- 价格表 input_rate=0, output_rate=0 → cost = 0
- amount_usd policy 的 pending/settled INCRBY 0 → 不变 → 不超
- ✅ 自然支持，无需特判

### 11.5 多币种

未来出海客户付 EUR / JPY 怎么办？

**v1 不支持**：`model_pricing.currency` 字段留 `'USD'` 不动。`amount_usd` 名字写死 USD。

**v2 方案**：
- `model_pricing` 加多币种行
- metric 拆 `amount_usd / amount_eur / amount_jpy`
- key 上挂币种 tag，路由到对应 metric

不在本次范围。

### 11.6 金额展示精度

UI / 报表层把 nanos 转 USD：

```go
func NanosToUSD(n int64) string {
    return fmt.Sprintf("$%.6f", float64(n) / 1e9)
}
```

显示精度按场景：
- 客户账单：4 位小数（$0.0123）
- 内部对账：6 位小数（$0.012345）
- 实时大盘：2 位小数（$12.34）

### 11.7 跨 metric 多 policy 冲突

一个 tenant 同时有：
- `metric=tokens_total, limit=10M, period=monthly`
- `metric=amount_usd, limit=100B nanos (=100 USD), period=monthly`

请求来时**同时检查两条**（PolicyResolver 命中、Lua 一次 eval 多条 policy）。任一超限拒绝。这是已有的"多 policy 矩阵"语义，**amount_usd 自动 fit**。

### 11.8 并发 race（与 token quota 一致）

amount_usd 的并发预占 / 结算 race 模型和 token quota 完全一样——**Lua 原子保证**。
- LiteLLM 在 USD 维度有 race 窗口（前文分析）
- 我们走 Lua → 没有

---

## 十二、与已有 phase 设计的对齐

参考 `网关账务闭环现状与改造方案_2026-05-07.md` 的三阶段：

| Phase | 该文档定义 | 本文 amount_usd 视角 |
|---|---|---|
| 1（修 token bug） | 无关 amount_usd | 不依赖 |
| 2（引入美元维度）★ | 完整 amount_usd 实现 | 本文章节 §四~§八 全部归这里 |
| 3（治理） | per-model budget / soft alert / period reset | §六-9.3 父子限校验、§九.4 fail-open 告警归这里 |

**实施顺序建议**（细化 phase 2）：

1. **价格表先到位**（§四）
   - control-server PG schema + migration
   - LiteLLM JSON 一次性导入脚本
   - 控制面发布到 Redis + PubSub
   - gateway PriceStore 加载 + LRU + 订阅
2. **cost calculator 包**（§五）
   - estimator + actual 两套 entry
   - 4 个主 provider（OpenAI / Anthropic / Gemini / Bedrock）
   - golden test 覆盖 cache_read / cache_write / reasoning / multimodal
3. **EffectivePolicy schema 微调**（§九）
   - LimitValue 单位约定
   - validation 规则
   - control-server compiler 同步加规则
4. **admission 接通**（§六）
   - quota evaluator 加 amount_usd 分支
   - reservation 字段加 MetricUnit + PricingVersion
5. **finalize 接通**（§七）
   - finalizer 算 actual cost
   - ledger 加 actual + version
   - cost > estimated 告警
6. **observability**（§八）
   - UsageEvent / ErrorEvent 加 cost 字段
   - schema 刷新
7. **端到端 e2e**
   - publish 一条 amount_usd policy
   - 模拟请求 → 验证 pending → settled
   - 跨周期重置验证
8. **soft alert webhook**（治理 phase）
   - 80% / 90% / 100% 阈值
   - 控制面 webhook 配置 + 签名

---

## 十三、关键决策清单（需要拍板）

| 决策点 | 推荐方案 | 备选 |
|---|---|---|
| 数值单位 | **nanos (int64)** | micros / float |
| vendor vs charged | **两套都存，按 subject_side 分流** | 单字段简化 |
| 价格表来源 | **PG 真值 + Redis 下发 + PubSub 失效** | 静态 JSON |
| 价格版本 | **每条 spend 锚定 PricingVersion** | 始终用最新 |
| 缺价格行为 | **Fail-open + 严重告警** | Fail-closed |
| cache hit admission | **按全价估，finalize 修正** | ML 系数估算 |
| 流式断连 | **rollback 估算值，settle 实际产出** | 全 rollback |
| 周期重置机制 | **依赖 period_id 切换 + TTL 自然过期** | 主动清 |
| 多币种 | **v1 不支持** | 一开始就多币 |
| 父子限校验 | **control-server compiler 强校验** | 不校验 |

---

## 十四、一句话总结

`amount_usd` 不是"再加一个 metric"，**它是给整个网关补上"钱"这一维**：

1. **数据来源**：tokens × price → cost。tokens 已有，price 完全没有，**最大缺口就是价格表**。
2. **计算方式**：vendor + charged 双轨；cache / reasoning / multimodal 各 provider 不同，**集中在 `internal/cost/` 包**。
3. **运行时合同**：和 token quota 完全同构（pending+settled / period / Lua 原子），**只是数值单位换 nanos**。
4. **观测/对账**：UsageEvent 加 cost 字段 + PricingVersion 锚定，**配合控制面 spend_records 表对账闭环**。
5. **决策点**：单位 / vendor vs charged / 缺价行为 / 价格版本——这些不拍板就动手会返工。

实现完后，gateway 就能**真正做到 USD 维度的硬预算 + 软告警 + per-key per-model**，这一刻就和 LiteLLM 在产品力上对齐了，且工程严谨度（原子 + 锚版本 + 双轨）压一档。
