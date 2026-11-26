# `SimpleConcurrencyLimiter.Release` Floor 修复方案

> **状态**:Ready to implement(2026-05-22 二轮评审吸收后降级为 P2 防御性修复)
> **范围**:`internal/engine/concurrency_limiter.go` + 配套测试
> **工时**:~80 分钟
> **优先级**:**P2 防御性**(原 P0 标签**已订正**——production 热路径走 `LeaseConcurrencyLimiter`(`cmd/gateway/wire_auth.go:41`),已带 floor 保护(`internal/engine/lease_concurrency.go:46-60`);`SimpleConcurrencyLimiter` 仅在 test fixture / 非 Lease ccLimiter 实现的 fallback 路径出现,**不是 production hot path**)
> **关联**:
> - 来源:`docs/2026-05-22-hot-path-algorithm-correctness-review.md`(暂未落 doc,在 agent review 报告中标 P0-1)
> - **二轮评审 2026-05-22**:发现 production 不走 Simple,降级 P0 → P2;同时指出 4 处技术问题(双 lock / distributed mock 兼容 / SET 清 TTL / production 路径误判)—— 本 doc 修订全部吸收
> - 纪律:`feedback_redis_ttl_required` / `feedback_tdd_strict_order`
> - 真 P0 仍是其他 2 项:`AuthHealth RefreshSnapshot race` / `AuthHealth E2E 缺失`(独立修)

---

## 1. 背景

2026-05-22 第三方 code-grounded agent 对热路径 7 个核心算法(fallback / provider 选择 / key 选择 / 熔断 / 限流 / 负载均衡 / AuthHealth 降级)做正确性评审,发现 **3 个真 P0 production bug**。本文档处理其中**第 1 个**:`SimpleConcurrencyLimiter.Release` 路径无 floor 保护,导致 CC(并发)限流可被突破。

其余两个 P0(AuthHealth race + AuthHealth E2E)独立修,工时各 1-2h + 4-6h。

## 2. Bug 本体

### 2.1 代码定位

`internal/engine/concurrency_limiter.go:81-84`:

```go
func (l *SimpleConcurrencyLimiter) Release(ctx context.Context, key string) error {
    _, err := l.redis.Decr(ctx, key)
    return err
}
```

`Release` 直接调 `redis.Decr` raw 命令,**无 floor 保护**。

### 2.2 错误的语义

对比 `Acquire` 路径的 `luaConcurrencyAcquire`(L36-46):

```lua
local count = redis.call('INCR', KEYS[1])
if count == 1 then redis.call('EXPIRE', KEYS[1], tonumber(ARGV[2])) end
if count > tonumber(ARGV[1]) then
    redis.call('DECR', KEYS[1])          -- ← over-limit 时回退,但只回到 count-1,**不防负数**
    return {0, count-1}
end
return {1, count}
```

`Acquire` 自己的 floor 是"INCR 之后的 count 不会 < 0 因为前面是 INCR"。但 `Release` 没这个保护。

### 2.3 触发场景(real-world)

**场景 A:Fail-open Acquire 后正常 Release**

`Acquire` 在 Redis 故障时 fail-open(`concurrency_limiter.go:59-65`):
```go
if err != nil {
    observe.RecordRedisFailOpen("concurrency", ...)
    return 0, nil  // ← fail-open, caller 视为已 acquire
}
```

此时 INCR 没真的发生,但 caller 拿到 nil err 继续走主链路 → 请求结束调 Release → DECR → count 从 0 变 -1。

**场景 B:Caller bug / panic-recovery 重复 Release**

`executor.go` 在 panic recovery 路径释放 CC lease(L268-277),正常 path 也释放。任何重复释放(代码漏洞 / panic stack 双触发)→ stray Decr。

**场景 C:Race**

Acquire over-limit 路径 Lua 内 INCR + DECR 原子,但 fail-open + Release 不是原子。多线程 fail-open 同时各 Release 一次 → count 多减 N。

### 2.4 突破 limit 的具体路径

count 走到 `-N` 后:

| 步 | INCR 后 count | `count > limit` ? | Acquire 结果 |
| --- | --- | --- | --- |
| 1 | `-N+1` | 否(负数 ≤ limit) | ✓ 允许 |
| 2 | `-N+2` | 否 | ✓ 允许 |
| ... | ... | ... | ... |
| N+1 | `1` | 否 | ✓ 允许 |
| ... | ... | ... | ... |
| limit+N+1 | `limit+1` | **是** | ✗ 拒 |

**实际并发上限被突破 N**(等于负数偏移量)。

## 3. Production 风险

> **2026-05-22 二轮评审订正**:核对 production 接线后,**这个 bug 实际不在 production 热路径上**,详见下方"评审吸收"段。下表保留作为"假如未来 swap 回 Simple"的风险评估,**但当前生产环境不暴露这些风险**。

| 维度 | 假设暴露时风险 | 当前 production 实际 |
| --- | --- | --- |
| CC 限流失效 | 高 | **不暴露**——production 走 `LeaseConcurrencyLimiter` |
| 跨实例放大 | 中 | **不暴露**——同上 |
| 持续性 | 高 | **不暴露**——同上 |
| 监控可见性 | 低 | n/a |
| 实际危害 | 中-高 | **当前 0** |

### 3.bis 二轮评审吸收:为什么不是 production P0

| 验证点 | 实测 | 结论 |
| --- | --- | --- |
| `cmd/gateway/wire_auth.go:41` | `engine.NewLeaseConcurrencyLimiter(redis, 0)` | production ccLimiter 实例**永远是 Lease** |
| `internal/dispatch/executor.go:929` | `if leaseLimiter, ok := e.ccLimiter.(engine.LeaseConcurrency); ok` → 走 `ReleaseWithLease` | type-assertion 命中,走 Lease 路径 |
| `internal/dispatch/dispatch.go:137-141` | `if leaseMode { ReleaseWithLease } else { d.ccLimiter.Release }` | leaseMode 实际为 true 时走 Lease;非 Lease 实现的 ccLimiter 在 production 不出现 |
| `internal/engine/lease_concurrency.go:46-60 luaReleaseLease` | L52-56 `if count < 0 then SET count_key '0'` | **Lease 路径早已带 floor 保护**,production 真路径**没 bug** |

**结论**:`SimpleConcurrencyLimiter.Release` 缺 floor 是**测试 fixture / dead-code path 问题**,不是 production 热路径 bug。**优先级 P0 → P2 防御性 / 一致性修复**(以防未来 swap 或新引入 Simple-based 实现)。

## 4. 决策依据

### 4.0 修不修?(P2 防御性的合理性)

虽然 production 不走 Simple,本修复仍**值得做**:

- **一致性**:`SimpleConcurrencyLimiter` 跟 `LeaseConcurrencyLimiter` 都暴露同一个 `ConcurrencyLimiter` 接口,语义应该统一(都带 floor 保护)
- **测试一致**:test fixture 用 Simple 的并发测试不应被 Release 走负这种 mock-only artifact 干扰
- **未来 swap 风险**:如果将来有人为某个特殊场景 swap 回 Simple,或新写非 Lease ccLimiter 实现,容易踩同一个坑
- **代码读者期望**:接口 doc 不应让"Release 可让 count 变负"成为隐含约定

**修但不阻塞 production 上线**——P2 优先级,可在下次 cycle 时与其他 cleanup 一起 ship。

### 4.1 修复方案选择(二轮评审订正)

| 方案 | 实现复杂度 | 原子性 | TTL 影响 | 备注 |
| --- | --- | --- | --- | --- |
| A:`SET '0'`(无 flag) | 低 | ✓ 原子 | **✗ 清 TTL**(Redis 默认行为) | 二轮评审指出**会丢 crash-recovery TTL**,放弃 |
| B:`SET '0' KEEPTTL` | 低 | ✓ 原子 | ✓ 保留 TTL | 需 Redis 6.0+;集群版本敏感 |
| C:`PTTL` + `SET ... PX <ttl>` | 中(4 Redis 命令) | ✓ 原子(Lua 块内) | ✓ 保留 TTL | 跨版本兼容,但 Lua 行数翻倍 |
| **D:DECR + 条件 INCR 回滚**(选) | 低 | ✓ 原子(Lua 块内) | ✓ **完全不动 TTL**(INCR/DECR 都不影响 expiry) | 逻辑最清晰:DECR 多减了就 INCR 补回,无需 SET |
| E:client-side Decr + check + Set | 低 | ✗ TOCTOU race | n/a | 多 client 间 race window 内可读到负 count |
| F:新增 `RedisClient.DecrWithFloor` 接口 | 中 | ✓ | n/a | 接口扩散,实质同 Lua |

**选 D**:Lua `DECR + (if <0 then INCR; return 0)` —— 既原子又不动 TTL,二轮评审 Finding 4 的核心订正。

**选 A**:`Acquire` 已经走 Lua,Release 走 Lua 保持对称;原子性保证;只新增一个常量,无接口变更。

### 4.2 0 值语义

参考 `internal/infra/redis_impl.go:229-237 GoRedisClient.Set` 的 0 值语义:`ttlSeconds <= 0 → 无 TTL`,这是 Go 惯例。

本修复**不引入新的 0 值语义**:Lua 直接判 `< 0` 走 SET '0',`= 0` 不动(已经是最低)。

### 4.3 不动 `crashRecoveryTTLSec=600`

CC 计数器的 `EXPIRE` 在 Acquire 首次 INCR 时设(`if count == 1 then EXPIRE`)。Release 后即使 count 走负,EXPIRE 已设,600s 后整 key 失效自然修复。**这是 crash recovery 兜底,不是本 bug 的修复路径**(600s 内 N 个 slot 仍漏)。

## 5. TDD 测试用例(6 个)

### TC-1 [Bug 复现 — 核心]:Stray Release 让 limit 失效
- **名**:`TestSimpleConcurrency_StrayRelease_DoesNotMaskLimit`
- **设置**:`limit=1`, key 空
- **动作**:
  1. `Release` 1 次(stray)
  2. `Acquire(limit=1)` × 2
- **断言**:第 2 次 `Acquire` 必须返回 `ErrConcurrencyExceeded`
- **修复前**:第 2 次成功(count 从 -1 → 0 → 1,2 次都 ≤ 1)
- **修复后**:第 1 次成功(count 0 → 1),第 2 次拒(count 2 > 1)

### TC-2 [Bug 复现 — 放大]:连续 stray Release 突破 limit N 次
- **名**:`TestSimpleConcurrency_MultipleStrayRelease_OverLimitBreach`
- **设置**:`limit=2`, key 空
- **动作**:`Release` × 3(无 floor 时 count = -3),然后循环 `Acquire(limit=2)` 直到拒
- **断言**:最多 2 次成功(等于 limit),第 3 次必拒
- **修复前**:5 次成功(-3 → -2 → -1 → 0 → 1 → 2,全 ≤ 2),第 6 次拒
- **修复后**:2 次成功,第 3 次拒

### TC-3 [边界]:内部 count 永不为负
- **名**:`TestSimpleConcurrency_StrayRelease_NeverNegativeCount`
- **设置**:key 空
- **动作**:`Release` × 2
- **断言**:`redis.Get(key)` 返回 `"0"` 或 ErrNil(永不返回负数字符串)
- **作用**:防御性测试,直接 inspect 内部状态

### TC-4 [回归保护]:正常 Acquire+Release 闭环
- **名**:`TestSimpleConcurrency_NormalAcquireRelease_NoRegression`
- **设置**:`limit=5`, key 空
- **动作**:
  1. `Acquire` × 2(成功)
  2. `Release` × 2(回到 count=0)
  3. `Acquire` × 5(应全成功)
  4. `Acquire` × 1(应拒)
- **断言**:5 次 Acquire 都成功 + 第 6 次拒
- **作用**:确保 floor 不误清正常路径

### TC-5 [并发]:并发 stray Release 不破 limit
- **名**:`TestSimpleConcurrency_ConcurrentStrayRelease_PreservesLimit`
- **设置**:`limit=1`, key 空
- **动作**:10 个 goroutine 各 `Release` 一次(模拟 fail-open 后 caller 都 Release)
- 然后:`Acquire(limit=1)` × 2
- **断言**:第 1 次成功,第 2 次拒
- **执行**:必须 `go test -race`

### TC-6 [Acquire 互动]:fail-open Acquire 后 Release 不破 limit
- **名**:`TestSimpleConcurrency_FailOpenAcquireThenRelease_PreservesLimit`
- **设置**:`limit=1`,mockRedis 支持 inject 一次 Acquire error
- **动作**:
  1. `Acquire(limit=1)` 第 1 次 → redis err → fail-open 返 0 nil(caller 视为 acquired)
  2. caller `Release`(redis 已恢复)
  3. `Acquire(limit=1)` × 2(redis 已恢复)
- **断言**:Step 3 第 1 成功,第 2 拒
- **mock 改动**:需扩 `mockRedis` 支持"第 N 次 Eval inject error"

## 6. 修复实施

### 6.1 新增 Lua 常量(二轮评审 Finding 4 订正:DECR + 条件 INCR 回滚)

`internal/engine/concurrency_limiter.go` 加:

```go
// luaConcurrencyRelease atomically decrements the count with a floor at 0,
// preventing stray Releases (fail-open Acquire path / panic-recovery double
// release) from driving count negative, which would later let Acquire
// exceed the configured limit.
//
// Design: DECR then conditional INCR rollback. This pattern is preferred
// over SET '0' because SET wipes the existing EXPIRE (Acquire sets a
// crashRecoveryTTL on the count key); INCR/DECR do not touch TTL, so the
// crash-recovery window is preserved across stray releases.
//
// Returns: final count (>= 0).
const luaConcurrencyRelease = `
local v = redis.call('DECR', KEYS[1])
if v < 0 then
    redis.call('INCR', KEYS[1])   -- rollback the over-decrement; TTL untouched
    return 0
end
return v
`
```

**为什么不用 `SET '0'`**:二轮评审 Finding 4 指出,Redis SET 默认行为是清除现有 TTL(除非 `KEEPTTL`/`EX`/`PX` 显式声明)。`Acquire` 在首次 INCR 时设的 `crashRecoveryTTLSec=600` 会被 SET 抹掉,key 失去 crash recovery 兜底,直到下次 Acquire 重设 TTL 才恢复。INCR/DECR 都不影响 expiry,所以 DECR + INCR 回滚是干净的对称操作。

### 6.2 改 `Release` 实现

```go
func (l *SimpleConcurrencyLimiter) Release(ctx context.Context, key string) error {
    _, err := l.redis.Eval(ctx, luaConcurrencyRelease, []string{key})
    if err != nil {
        // Fail-open mirror Acquire path: a transient Redis error during
        // Release should NOT propagate to the caller (request is already
        // done; surfacing this error would force callers to handle errors
        // they cannot recover from). Metric records the event.
        observe.RecordRedisFailOpen("concurrency_release", observe.ClassifyRedisError(err))
        return nil
    }
    return nil
}
```

注:fail-open Release 跟 fail-open Acquire 对称(Acquire 返 0 nil 而非 err);现在 Release 也吸收 err,加 metric 暴露。

### 6.3 配套 mockRedis.Eval 扩展(二轮评审 Finding 2 订正:不再内层 Lock)

`internal/engine/mock_redis_test.go` Eval 已经只支持 rate_limit-style(`len(args) >= 2`)。新加 release Lua 是 0 args,需要新分支。

**关键**:`Eval` 入口已经 `m.mu.Lock() + defer Unlock`(L29-30 of mock_redis_test.go),`sync.Mutex` 非重入。新分支**绝不能再 Lock**,否则 deadlock。直接复用外层 lock 范围:

```go
// Inside (m *mockRedis) Eval(...), AFTER the existing m.mu.Lock() at L29:
//
// (注:这段加在 Eval 函数体内,在 "Simplified Lua emulation for rate_limit_check"
//  分支之后或之前,作为新的 elif 分支。已经持有 m.mu,无需也禁止再 Lock。)
if len(keys) == 1 && len(args) == 0 {
    // Emulate luaConcurrencyRelease: DECR with INCR rollback floor.
    // Mirrors the production Lua at internal/engine/concurrency_limiter.go.
    key := keys[0]
    v, _ := strconv.ParseInt(m.data[key], 10, 64)
    v--
    if v < 0 {
        v = 0   // floor: don't go negative; in real Redis this is the INCR rollback
    }
    m.data[key] = strconv.FormatInt(v, 10)
    return v, nil
}
```

### 6.3.bis 配套 sharedRedisMock.Eval 扩展(二轮评审 Finding 3 订正)

`internal/distributed/limits_shared_redis_test.go:27-35` `sharedRedisMock.Eval` 当前**无条件**读 `args[0]` 和 `args[1]`(`limit := toInt(args[0])` / `windowMs := toInt64(args[1])`)。如果不加 release 分支,**`TestDistributed_CCSharedAcrossInstances` 会因为 index out of range panic**。

补对应分支(同样在外层 `m.mu.Lock` 范围内,不再内层 Lock):

```go
// Inside (m *sharedRedisMock) Eval(...), 在 m.expireIfNeeded(key) 之后、
// limit := toInt(args[0]) 之前:
if len(args) == 0 {
    // luaConcurrencyRelease: DECR with INCR rollback floor.
    v, _ := strconv.ParseInt(m.data[key], 10, 64)
    v--
    if v < 0 {
        v = 0
    }
    m.data[key] = strconv.FormatInt(v, 10)
    return v, nil
}
```

**注**:`sharedRedisMock` 的 expireIfNeeded(L32)在 release 路径**不该跑**(release 不应触发 expiry 计算,只是 DECR),所以 release 分支应放在 expireIfNeeded 之前——具体位置以实施时 grep 现行代码为准。

### 6.4 TC-6 配套:mockRedis 支持 inject-error-once

加新方法:

```go
// SetEvalErrorOnce makes the next Eval call return an error, then resets.
func (m *mockRedis) SetEvalErrorOnce(err error) {
    m.mu.Lock()
    defer m.mu.Unlock()
    m.evalErrOnce = err
}

// inside Eval:
if m.evalErrOnce != nil {
    err := m.evalErrOnce
    m.evalErrOnce = nil
    return nil, err
}
```

## 7. 验收 checklist

按 CLAUDE.md "完成的定义",commit 前必须:

- [ ] 先写 TC-1 ~ TC-6 → 跑 → 确认 TC-1/2/3/5/6 失败,TC-4 过(TDD 红状态)
- [ ] 加 `luaConcurrencyRelease` + 改 `Release`
- [ ] 扩 `mockRedis.Eval`(不再内层 Lock,直接用外层 mu 范围)
- [ ] **扩 `sharedRedisMock.Eval`**(`internal/distributed/limits_shared_redis_test.go`)加 0-args release 分支,防 `TestDistributed_CCSharedAcrossInstances` panic
- [ ] 跑 6 个 TC + `TestDistributed_CCSharedAcrossInstances` → 全过(TDD 绿状态)
- [ ] `go test -race -count=1 ./internal/engine/... ./internal/distributed/...` 全过
- [ ] **验证 TTL 保留**:写一条 `TestSimpleConcurrency_Release_PreservesTTL` 单测,Acquire 设 TTL → Release 多次走 floor → 再 PTTL 查 key 还有 TTL(非 -1)
- [ ] `golangci-lint run ./internal/engine/...` 0 警告
- [ ] grep `\.Release\(` 在 `internal/` 下确认 caller 语义不变(返回 error 仍可忽略)
- [ ] commit message 解释 why(不只 diff)+ 链 doc + 标 P2 防御性

## 8. 真 P0(本 doc **不在**这清单里;独立修)

经二轮评审订正,本 doc(`SimpleConcurrencyLimiter.Release` floor)**降级为 P2 防御性**,**不在 P0 列表里**。真 P0 仍是:

| P0 | 描述 | 工时 |
| --- | --- | --- |
| AuthHealth RefreshSnapshot race | `internal/runtime/auth_health.go:284-317` 抹除新写的 in-memory true | 1-2h |
| AuthHealth E2E 完全缺 | 当日 ship(PR-22BA 2026-05-22)但 0 端到端测试 | 4-6h |

修这 2 P0 + 本 P2 后,综合 prod ready 从 78% → ~88%。

## 9. 关联文档 + 二轮评审 cross-ref

- `docs/CLAUDE.md` 完成的定义 / 禁止事项
- memory `feedback_tdd_strict_order`(测试先,代码后,严格 TDD)
- memory `feedback_redis_ttl_required`(Acquire 已带 TTL;**二轮评审 Finding 4** 指出原 `SET '0'` 方案会**反向破坏 TTL**,本 doc 改用 DECR + INCR 回滚保留 TTL)
- `internal/engine/lease_concurrency.go:46-60`(Lease 路径**早已带 floor**:L52-56 `if count < 0 then SET count_key '0'`;production 走的就是这条,所以本 bug 不暴露)
- `cmd/gateway/wire_auth.go:41`(production 构造 `LeaseConcurrencyLimiter`,**确认 production 不走 Simple**)
- `internal/dispatch/executor.go:929-936` + `internal/dispatch/dispatch.go:137-141`(type-assertion + leaseMode 双重保证生产走 Lease)

### 9.bis 二轮评审 4 项 finding 落 doc 位置索引

| Finding | 评审等级 | 已订正到 |
| --- | --- | --- |
| 1. Production 不走 Simple,误标 P0 | 高 | §1 头部 / §3 风险表 / §3.bis 评审吸收 / §8 真 P0 清单 |
| 2. mockRedis 内层 Lock 会 deadlock | 中 | §6.3 改:不再内层 Lock,复用外层 mu 范围 |
| 3. sharedRedisMock 无条件读 args[0/1] 会 panic | 中 | §6.3.bis 新增:`distributed/limits_shared_redis_test.go` Eval 加 0-args 分支 |
| 4. Lua `SET '0'` 清 TTL,跟 §9 自相矛盾 | 中 | §4.1 改:方案 D(DECR + INCR 回滚)/ §6.1 Lua 改写 / §7 加 TTL 保留单测 |
