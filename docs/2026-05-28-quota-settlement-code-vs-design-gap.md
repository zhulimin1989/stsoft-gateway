# 网关"不预扣不修正"代码与描述差异梳理

- 日期:2026-05-28
- 状态:Draft v0(问题梳理,未启动落地)
- 作者:gateway 团队
- 背景:用户口述网关已不做预扣/修正,只做余额检查,但代码与 CLAUDE.md 描述都还指向旧的"预扣+结算"双态语义。本文档把代码现状逐条 grounded ref 列出,落到待裁断问题,**不动代码,不改 CLAUDE.md**。

## 1. 用户口述(权威输入)

> 配额结算 有这个吗?现在网关都不进行配置预扣和修正了,只是检查用户key是否还有余额,key和key对应的租户的余额扣减已经不在网关做了

拆解:

- (A)网关不做**预扣**
- (B)网关不做**修正**
- (C)网关只做**余额检查**(用户 key 是否还有余额)
- (D)用户 key / 租户余额扣减**已不在网关做**

## 2. 代码实际(grounded refs)

### 2.1 BalanceGate(余额二态校验)— 与口述 (C) 一致

`internal/auth/balance_gate.go:14-32`

```text
BalanceGate is the V2 admission gate aligned with publisher V2 spec
unit #2 KeyBalance (docs/2026-05-13-publisher-interface-spec.md §2.2).

Publisher writes two Hashes keyed by key_id (UUID v4):
  gw:key_balance        Hash field=key_id, value="1" or "0"
  gw:key_balance_reason Hash field=key_id, value="<reason str>"

Gateway side (this gate) does no money math — single HGET against the
main hash, one extra HGET for reason on deny. The actual cost/budget
computation lives in control-server's billing consumer.
```

**结论**:BalanceGate 只做 HGet 1/0 二态校验,不算钱,不扣减。**与口述一致**。

### 2.2 用户 key / 租户余额扣减 — 与口述 (D) 一致

全仓 Grep 没找到任何"用户级"或"租户级"的余额扣减代码。
- `gw:key_balance` 是 publisher 写,gateway 只读。
- 没有 `tenant_balance` 类似的 Redis key 被网关写。

**结论**:用户/租户余额扣减确实不在网关。**与口述一致**。

### 2.3 BudgetReservations(provider-level 预算预扣)— **与口述 (A) 冲突**

`internal/providerctl/combined_gate.go:272`

```go
if len(eval.budgetReservations) > 0 {
    rc.BudgetReservations = append(rc.BudgetReservations, eval.budgetReservations...)
}
```

测试看到的真实数据形态(`combined_gate_test.go:193, 196`):

```go
rc.BudgetReservations[0].PolicyID == "budget.provider.openai.monthly"
rc.BudgetReservations[0].SettledKey != ""
// 例如:gw2:budget:provider:openai:token:2026-05:pending
//      gw2:budget:provider:openai:token:2026-05:settled
```

这是 **平台运营方对单一上游(如 OpenAI)的月度 token 预算**,做 pending → settled 双态预扣。

`internal/dispatch/finalizer.go:392` `runBudgetSettle`:

```go
case "settle":
    for idx, r := range ledger.BudgetReservations {
        if !r.Selected || r.PendingKey == "" || r.Reserved <= 0 { continue }
        ...
        f.redis.IncrBy(ctx, r.PendingKey, -int64(r.Reserved))   // DECRBY pending
        f.redis.IncrBy(ctx, r.SettledKey, int64(ledger.TotalTokens)) // INCRBY settled
    }
case "rollback":
    for idx, r := range ledger.BudgetReservations {
        f.redis.IncrBy(ctx, r.PendingKey, -int64(r.Reserved))   // rollback
    }
```

**结论**:provider-level **预算**仍在做预扣 + 结算,与口述"不预扣"语义冲突。但**注意维度差异**:
- 这是**平台运营方对上游账单的预算控制**(我们公司本月在 OpenAI 上能花多少 token)
- 不是用户/租户余额(用户付费多少)
- 与口述 (D)"用户/租户余额扣减"是不同维度

**核心待裁断**:这一类 provider-level budget 预扣是否也属于"网关要砍"的范围?见 §4 问题 1。

### 2.4 TPMCorrector(TPM tokenizer 修正)— **与口述 (B) 冲突**

`internal/response/tpm_corrector.go:32-49`

```go
func (c *TPMCorrector) Correct(ctx context.Context, rc *model.RequestContext) {
    if rc == nil || rc.EstimatedTotal <= 0 || rc.TotalTokens <= 0 { return }
    delta := int64(rc.TotalTokens - rc.EstimatedTotal)
    if delta == 0 { return }
    c.applyDelta(ctx, delta, rc.RateLimitReservations, ...)
}
```

`internal/dispatch/dispatch.go:980-981`

```go
if d.tpmCorrector != nil {
    d.tpmCorrector.CorrectValues(bgCtx, estimatedTotal, totalTokens, rateLimitReservations, requestID, clientRequestID)
}
```

`cmd/gateway/wire_dispatch.go:375` 仍在 wire:

```go
d.SetTPMCorrector(response.NewTPMCorrector(redis))
```

**结论**:TPM 修正路径完整存在:`combined_gate` 预扣 estimated TPM → 上游回来后 `TPMCorrector.CorrectValues` 用 delta IncrBy 修正。**与口述"不修正"直接冲突**。

**核心待裁断**:这一类 TPM tokenizer 修正是否要砍?见 §4 问题 2。

### 2.5 RateLimitReservations(TPM 限流的 reservation)— 与口述维度不同

`internal/providerctl/combined_gate.go:274-276` 也在写 `rc.RateLimitReservations`。这是 **fixed-window 限流的预占** —— 是 upstream key RPM/TPM 限流(保护上游不爆),不是计费维度。

CLAUDE.md 当前描述 `Limit (RPM/TPM/并发)作为统一约束载体,分两阶段执行——鉴权准入阶段做用户级流控,路由后做供应商级流控` —— 这部分还合理(限流和计费是不同维度)。

但是:**TPMCorrector 把 estimated→actual delta 写回 RateLimitReservations 的 CountKey** —— 这就把"限流"和"修正"绑在一起了,所以 §2.4 的修正路径其实**只服务于限流准确度**,不服务于计费。

## 3. CLAUDE.md 不一致点

`CLAUDE.md` 当前"核心设计约定"段:

```
**限流实体**:`Limit`(RPM/TPM/并发)作为统一约束载体,分两阶段执行——
鉴权准入阶段做用户级流控,路由后做供应商级流控。

**配额双态**:`pending_reserved`(预扣)+ `settled_used`(精确结算),
硬配额走 Lua 原子 check+reserve。
```

对照实际:

- "用户级流控" —— 代码里有 `rc.RateLimitReservations` 走 user RPM/TPM 限流(`combined_gate.go:274`)→ 这部分仍在
- "供应商级流控" —— upstream key RPM/TPM(`combined_gate.go:375-400`)→ 这部分仍在
- "配额双态 pending_reserved + settled_used" —— provider-level budget 仍在(`finalizer.go:runBudgetSettle`)→ 与口述 (A) 冲突

**建议**:等用户裁断后再决定 CLAUDE.md 怎么改。

## 4. 待裁断问题(请用户回答)

### 问题 1:provider-level budget 预扣是否要砍?

| 选项 | 含义 | 影响 |
|---|---|---|
| 1a · 保留 | provider-level "平台对上游账单的月预算"预扣保留;只承认这与"用户/租户余额"是不同维度 | 代码不变;CLAUDE.md "配额双态"段保留但澄清"指 provider-level budget,不指用户余额" |
| 1b · 砍掉 | provider-level budget 也下沉到控制面 billing consumer(消费 UsageEvent 累积) | 删 `combined_gate.go:272` budgetReservations 写入;删 `finalizer.go runBudgetSettle` + `luaClaimReservationApply` + `appliedKeyFor`;删相关 Redis Key `gw2:budget:provider:*` 形态;同步删测试 |

### 问题 2:TPM tokenizer 修正是否要砍?

| 选项 | 含义 | 影响 |
|---|---|---|
| 2a · 保留 | TPM 修正保留,服务于 TPM 限流准确度(估计 vs 真实差值写回 rate limit counter) | 代码不变 |
| 2b · 砍掉 | TPM 限流接受用估计值的不精确,不修正 | 删 `internal/response/tpm_corrector.go` 整个文件;删 `dispatch.go:980-981` 修正调用;删 `wire_dispatch.go:375` SetTPMCorrector;改 `combined_gate` 不再写 rate limit reservation 的修正字段;同步删测试 |
| 2c · 折中 | 保留修正,但只用于限流准确度;事件 UsageEvent 仍按"原始 token 事实"出,不受修正影响 | 现状即此,无需改动 |

### 问题 3:rc.BudgetReservations / rc.RateLimitReservations 字段保留与否

依问题 1+2 结论级联:
- 问题 1b → 删 `rc.BudgetReservations`,删 `model.BudgetReservation` 类型
- 问题 2b → 删 `rc.RateLimitReservations` 中由 TPMCorrector 用的部分(但限流本身的 reservation 可能要保留 — 见问题 4)

### 问题 4:upstream key 维度的 RPM/TPM 限流(combined_gate)如何

这部分代码是 **保护上游不爆**(plan.RPMLimit / plan.TPMLimit 取自 PoolKey 配置),与"用户余额扣减"完全无关。

| 选项 | 含义 |
|---|---|
| 4a · 保留(推荐) | 保护性限流是上游硬性约束,不能砍 |
| 4b · 砍掉 | 把上游 RPM/TPM 保护也下放到适配层 / 移除 |

## 5. 网关侧动作清单(待裁断后才能开工)

按问题 1+2 的选项组合:

### 路径 A · 完全砍掉(1b + 2b)

1. **删除文件**:
   - `internal/response/tpm_corrector.go` + 同名测试
2. **修改文件**:
   - `internal/providerctl/combined_gate.go:272-275` 删 budgetReservations / rateLimitReservations 写入
   - `internal/dispatch/finalizer.go` 删 `runBudgetSettle` / `luaClaimReservationApply` / `appliedKeyFor` / `BudgetReservations` 字段相关代码;`runSettle` 保留 lease release + idempotency commit
   - `internal/dispatch/dispatch.go:980-981` 删 TPMCorrector 调用
   - `internal/dispatch/dispatch.go:57, 260-262` 删 tpmCorrector 字段 + setter
   - `cmd/gateway/wire_dispatch.go:375` 删 SetTPMCorrector
   - `internal/model/request_context.go` 删 `BudgetReservations`/`RateLimitReservations` 字段(级联检查所有引用)
   - `internal/model/*.go` 删 `BudgetReservation` / `RateLimitReservation` 类型
3. **删除测试**:
   - `internal/dispatch/finalize_async_test.go` 涉及 BudgetReservations 的 case
   - `internal/dispatch/finalize_cluster_safety_test.go` 涉及 budget 的 case
   - `internal/providerctl/combined_gate_test.go` budget 相关断言
4. **CLAUDE.md 修订**:
   - 删"配额双态 pending_reserved + settled_used"
   - 改"限流实体"段:只保留 upstream key RPM/TPM 保护性限流
5. **更新已发布的 6 张 SVG 图**:
   - 实际已按 1b+2b 描绘,无需改

### 路径 B · 保留 budget 砍 TPM 修正(1a + 2b)

1. 删除文件 + dispatch + wire 改动同 A 中 TPMCorrector 部分
2. 保留 finalizer.runBudgetSettle / BudgetReservations / luaClaim*
3. CLAUDE.md 配额双态保留但加注"指 provider-level budget;用户余额校验在 BalanceGate"

### 路径 C · 全保留(1a + 2a)

1. 代码不动
2. CLAUDE.md 改:"配额双态"加注它的真实范围(provider-level budget,不是用户余额);"限流"段加注"TPM 修正服务限流准确度,不服务计费"
3. SVG 图需要回滚 —— 因为我已按"不预扣不修正"画了

## 6. 已对外发布的图

`docs/2026-05-28-gateway-request-main-flow-diagrams/` 下的 6 张 SVG 在前一轮交互里**已按"不预扣不修正"修订过**(假定口述完全正确)。如果裁断结果是路径 B 或 C,SVG 需要回滚相应部分。

## 7. 暂停状态

- 网关代码:**不动**(等用户裁断 §4 问题 1+2+3+4)
- CLAUDE.md:**不动**(同上)
- 文档已落地此份;6 张 SVG 已发布(可能需回滚)
- TaskList 中 #2/#3/#4/#5 已 deleted;#6 为本文档收口

下一轮等用户在 §4 给路径选择,再开新 TaskCreate 启动代码改动。
