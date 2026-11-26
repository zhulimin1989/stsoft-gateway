# Test quality audit — fake-test signals in `internal/`

Date: 2026-05-24
Scope: 静态分析,grep + Read,**未运行任何 go test / benchmark / e2e**。
Audit ref: 用户怀疑 2277 个 test func 里混杂着"pass 但没真验证代码"的假测试,8 条判定标准。

---

## 1. Executive summary

| 指标 | 数 |
|---|---|
| 扫描 `*_test.go` 文件 | 311 |
| 扫描 `func Test*` 函数 | 2277 |
| `t.Skip*` 直接调用 | **3** 处(都是基础设施缺失时跳过,合法) |
| `TODO` / `FIXME` / `XXX` 在 test 文件 | **0** |
| `if false` 死代码 test block | **0** |
| `//nolint` 抑制 | **0** |
| `t.Run` 嵌套但内层无 assert | 未发现 |
| **确认 fake**(没有有效断言或断言不验证宣称行为) | **9** |
| **可疑**(弱断言 / 防御性测试可强化) | **6** |
| **大量 false positive 来源** | 测试用 helper(`waitForCondition` / `waitForPropagation` / `checkSchemaVersionContract`)把 assertion 关在 helper 里,机械扫"函数体里有几个 `t.Fatal`"会漏。 |

整体结论:**这套 test suite 没有大规模假测试**。`make test` 的 2277 个用例绝大多数都真的在跑代码 + 验证 side-effect。问题集中在两类:

1. 几个 **"NoPanic" 类**测试只测 panic recovery,没有验证 noop 语义是否真 noop(状态 / 调用计数等)。
2. **`metrics_test.go` 中三个 Prometheus / Noop recorder 的 `*_NewMethods_NoPanic` 测试**没有读 registry,跟同文件下面 `_IncrementsCounter` 风格不一致 — 属于明显应该补 assertion 的漏。

修法都很轻:**给 mock 加 call counter,然后断言 counter==N**,不需要架构变动。

---

## 2. Confirmed fake tests

下面这 9 个是确认的 fake / 半成品 test,描述了为什么 fake + 建议 fix。

### F1. `TestPrometheusRecorder_NewMethods_NoPanic` — fake (#1 + #3)

- 位置:`internal/observe/metrics_test.go:34`
- 问题:三次调用 `RecordProviderRequest` / `RecordTokenUsage` / `SetCircuitBreakerState`,**没有读 registry 验证 metric 真的被记录了**。
- 同文件 line 105 的 `TestPrometheusRecorder_RecordProviderRequest_IncrementsCounter` 用 `getCounterValue` helper 验证了 counter 的正确性 — 这个测试纯粹是漏了。
- 真实风险:如果 `NewPrometheusRecorderWithRegistry` 把这三个方法接到 nil counter 上,test 仍 pass。
- Fix:在三次调用后追加 `getCounterValue` / `getGaugeValue` 断言,跟下面的 `_IncrementsCounter` 同套路。

```go
// 现状(34-41):
func TestPrometheusRecorder_NewMethods_NoPanic(t *testing.T) {
    reg := prometheus.NewRegistry()
    r := observe.NewPrometheusRecorderWithRegistry(reg)
    r.RecordProviderRequest("openai", "2xx", 0.05)
    r.RecordTokenUsage("openai", 50, 75)
    r.SetCircuitBreakerState("openai", 0)
}
```

应该加:
```go
if got := getCounterValue(reg, "gw_provider_requests_total",
    map[string]string{"provider":"openai","status_class":"2xx"}); got != 1 {
    t.Errorf("provider_request counter not recorded, got %v", got)
}
// ...同样断言 token usage / circuit breaker gauge
```

---

### F2. `TestNoopRecorder_NoPanic` + `TestNoopRecorder_NewMethods_NoPanic` — fake (#1 + #3)

- 位置:`internal/observe/metrics_test.go:18` 和 `:27`
- 问题:NoopRecorder by definition 啥都不做。"no panic" 是 trivially 成立的(空函数永远不 panic),这两个 test 价值=0,**只在 coverage report 里凑数**。
- 不会捕获任何真实 bug:除非有人把 NoopRecorder 改成 panic,但那种"故意把空实现改成炸"不是真实事故模式。
- Fix:两种选项,任选其一。
  - (a) 删除这俩 test,Noop 接口实现合规由 `TestNoopRecorder_ImplementsInterface` (line 14) 已经覆盖。
  - (b) 改成"调用后断言不 record 任何 metric"(需要给 NoopRecorder 接到 spy 或对照 reg)— 这其实没必要,因为 Noop 没法被注册。

---

### F3. `TestKafkaEmitter_NoFallback_DropsEvent` — fake (#3)

- 位置:`internal/observe/kafka_emitter_fallback_test.go:92`
- 问题:函数名宣称 "DropsEvent",但 test 只确认 `EmitUsage` 不 panic、不 block。**没有断言 event 真的被丢弃**(没有 fallback writer 被调到、usage writer count 还是 0)。
- 注释承认:"Should not panic, should not block. With no fallback set the event is dropped per L1+nothing semantics" — 但代码没验证 "dropped" 这部分。
- 实际语义:`usage` mock writer 已经把 `writeErr` 设了,但 test 没读 writer 状态。
- Fix:
```go
if usage.count() != 0 {
    t.Fatalf("with writeErr set, no event should be persisted; got %d", usage.count())
}
// 也可以加 DroppedCount() 或 emitter 内部 dropMetric 断言
```

---

### F4. `TestKafkaEmitter_WriteError_DoesNotPanic` — weak (#1)

- 位置:`internal/observe/kafka_emitter_test.go:216`
- 问题:把 writer 设为 `writeErr` 后调 EmitUsage,然后 test 结束。没有验证 error 被 log 了、没有验证 metric 计数。"DoesNotPanic" 是真的 — 但生产中 kafka write 失败的关键 contract 是 "得有人能看到这个失败"(log / metric),test 完全没 cover。
- 跟 F3 类似但更轻微,因为隔壁 `TestKafkaEmitter_EmitUsage_FallsBackToRequestIDWhenNoTenant`(line 86)证明 happy-path 已经验证 send 链。
- Fix:挂个 metric spy 或者用 `slog` 的 test handler 断言 ERROR-level log 出现。

---

### F5. `TestBufferedEmitter_CloseIdempotent` — misnamed,不验证 idempotent (#3)

- 位置:`internal/observe/emitter_test.go:137`
- 问题:**测试名称 = `CloseIdempotent`,但测试体只调用了 Close 一次**。注释甚至自认:"Second close would panic — that's expected Go behavior."
- 含义:这个 test 实际是 "Close 一次不 panic",名字误导。真要测 idempotent 需要 `b.Close(); b.Close()` 都不 panic。
- 跟 `TestPeriodicWorker_StopIdempotent`(internal/routing/periodic_worker_test.go:69)对照:那个真的调了两次 Stop()。
- Fix:要么改名为 `TestBufferedEmitter_Close_DoesNotPanic`,要么真的支持 idempotent close(用 `sync.Once` 包一下)+ 测试调两次。
- 这是 8 条判定第 3 条 "只 setup / teardown 没有有意义的 assertion" 的变种:设了 setup 但 assertion 也跟语义错位。

---

### F6. `TestConfigSubscriber_TenantRevoke_NoOp` — 不验证 NoOp (#1 + #3)

- 位置:`internal/runtime/config_subscriber_test.go:876`
- 问题:函数名说 "NoOp",注释说 "Test just asserts no panic and no Limit invalidation from this handler" — 但 test 体里**没有创建 limitStore**(用 `_, _, _, _` 抛掉了),所以"no Limit invalidation"完全没法验证。
- 对照:同文件 line 856 的 `TestConfigSubscriber_TenantUpdate_DefensiveInvalidatesLimitStore` 老老实实建了 `limitStore`,调用后 `limitStore.count() == 1` 断言。
- Fix:
```go
sub, _, _, _ := setupSubscriber(redis)
limitStore := &mockCacheInvalidator{}
sub.SetLimitStore(limitStore)

msg, _ := json.Marshal(UpdateMessage{Type: "tenant_revoke", TenantID: "t-x"})
sub.handleSecurityUpdate(context.Background(), string(msg))

if got := limitStore.count(); got != 0 {
    t.Fatalf("tenant_revoke must NOT invalidate limit store (now per-key), got %d", got)
}
```

---

### F7. `TestConfigSubscriber_KeyUpdate` — duplicate-but-weaker (#3)

- 位置:`internal/runtime/config_subscriber_test.go:886`
- 问题:**与 line 896 的 `TestConfigSubscriber_KeyUpdate_InvalidatesLimitStore` 是同一个事件,但这一版完全没断言**。"No panic = pass (key wasn't in LRU, invalidate is a no-op)" — 但 LRU noop 也没验证(因为没建 LRU spy)。
- 推断:历史上先写了这个,后来补了 `_InvalidatesLimitStore` 完整版,但旧版没删。
- Fix:直接删掉 line 886-894,完整版已经在下面了。或者改成 "EmptyKeyHash_NoOp" 显式断言 limitStore.count()==0。

---

### F8. `TestConfigSubscriber_InvalidJSON` 和 `TestConfigSubscriber_UnknownType` — 弱 (#7)

- 位置:`internal/runtime/config_subscriber_test.go:910`, `:919`
- 问题:发了 invalid JSON / 未知 type,test 全靠 "no panic = pass"。"just warns" 是注释提到的预期行为,但测试没捕 log 也没验证 metric counter。这种用例的真实风险:invalid payload 触发了某个意外的 fall-through(比如清空了 catalog),test 没法发现。
- Fix:用 `slog` 的 test handler 捕一条 WARN-level log,或者断言 catalog/keyPool 状态没变。

---

### F9. `TestWorker_RefreshMetricsScansStats` — 显式自认 smoke,assertion 缺位 (#1 + #3)

- 位置:`internal/outbox/worker_test.go:241`
- 问题:函数名说 "Scans Stats",但注释自承:"Smoke test: no panic, no error; correctness asserted via prom registry state would require introspection — covered indirectly by metrics_test in integration. Here we just verify no nil deref."
- `_ = pg` 是无意义占位符。`workerFakePG.stats` 设了 `pending: 5, dead: 1, age: 12.5` 但**从未在 test 中读出来或验证 metric 拿到了这些值**。
- "covered indirectly by metrics_test" 这种话最危险 — 两个 test 都以为对方在 cover,实际两边都没 cover。
- Fix:`workerFakePG` 加 call counter,断言 `pg.statsCallCount == 1`;或者用真 prom registry 跟 F1 一样读 metric 值。

---

## 3. Suspicious cases(边界,需要 manual judge)

以下 6 处不严格构成 fake,但**测试强度低于函数名暗示的语义**,值得 code review 时拎出来:

### S1. `TestExecutor_NilTransportResult_DoesNotPanic` — 防御性 nil-result,无 explicit `recover`
- 位置:`internal/dispatch/executor_test.go:364`
- 现状:调用 `e.TryPlans` 然后 test 结束。panic 会让 test crash(Go 默认行为)。
- 评估:**合法但脆弱**。Go testing 框架确实会把 panic 标为 fail,所以"no panic = pass"在工程上 OK。可以更稳:加 `defer func() { if r := recover(); r != nil { t.Fatalf("panicked: %v", r) } }()` 让 fail message 更友好,但不是 bug。

### S2. `TestEmitTerminalFacts_NilEmitterIsNoop` — 同上
- 位置:`internal/observe/terminal_emit_test.go:272`
- 评估:防御性 nil-emitter 测试。注释说 "Should not panic."。同 S1 评估 — 合法但可加 `recover`。

### S3. `TestRecoverSubscriber_*` — 测了 recover,但没验证 panic 真的发生过
- 位置:`internal/runtime/config_subscriber_panic_recover_test.go:22, 41, 57`
- 现状:`TestRecoverSubscriber_MultipleConcurrentPanics_AllRecovered` 启 3 个 goroutine 各 panic,`wg.Wait()` 后退出。如果 `recoverSubscriber` 误把 panic 升级成 `os.Exit`,test 会挂(被 goroutine 的 panic 拉爆) — 所以 test 是有效的。但**没有 atomic counter 验证 "3 个 panic 全部被 recover 了"**,只验证了"主 goroutine 走到了 wg.Wait 之后"。
- 真实漏:如果有 race condition 导致 recover 误把 一个 panic 漏到了某个不属于这个 defer 的 frame,test 仍可能 pass。
- 评估:**有效但弱**。加个 `var recovered atomic.Int32; recovered.Add(1)` 在每个 deferred recoverSubscriber 内部(需要 hook)更好。

### S4. `TestAliasRegistry_ConcurrentSafe` — 全靠 `-race` flag
- 位置:`internal/routing/alias_registry_test.go:54`
- 现状:16 个 goroutine 各跑 100 次 `Note / AliasOf / Aliases`,test 结束没有断言。`make test` 用 `-race`,所以数据竞争会被 race detector 抓出。
- 真实漏:如果有人改成 `go test -race=false`(不会发生但理论上),test 会变成 fake。
- 评估:**合法,但依赖外部 flag**。可加 `t.Skip()` if `!testing.RaceEnabled` 来明确这是 race-only test,或者补一个最终 state consistency 断言(比如 alias count 等于总插入次数)。

### S5. `TestLeaseJanitor_Sweep_NoPanic` — 不带 Redis 的 sweep 是空操作
- 位置:`internal/runtime/lease_janitor_test.go:113`
- 现状:`NewLeaseJanitor` 不传 redis,`sweep(ctx)` 内部应该是 nil-redis fast return。test 体仅 2 行。
- 评估:**几乎是 trivial test**。如果生产 `sweep` 内部加了一行 `if j.redis == nil { panic("redis required") }`,这个 test 会 catch。否则啥都没测。建议改成 "传入空 keyspace 的 redis 后 sweep 不做任何 ZRem" — 更有意义。

### S6. `TestWeightModelSelector_ZeroWeightFallback` — 不验证 "treated as weight 1" 的分布
- 位置:`internal/routing/weighted_selector_test.go:26`
- 现状:两个 weight=0 的 route,选 20 次,只断言 `got != nil`。注释说 "both treated as weight 1"。
- 漏:如果 fallback 退化成 "总是返回第一个",test 仍 pass。要真验证 fallback 等权,需要分布检查(20 次里两个 route 都至少出现 1 次)。
- 评估:**测了非 nil,没测分布**。建议加 `seen := map[string]int{}; ...; if len(seen) < 2 { t.Errorf("expected both routes hit, got %v", seen) }`。

---

## 4. 防 fake 的 anti-pattern 总结

抽样下来 9 confirmed + 6 suspicious 都聚拢在 5 个 anti-pattern:

| Anti-pattern | 示例 | 触发机制 |
|---|---|---|
| **A1. 函数名宣称 X 行为,test 只验证 "不 panic"** | F5 CloseIdempotent / F6 NoOp / F9 ScansStats | 写测试时偷懒,假设 no-panic 等于 contract 满足 |
| **A2. 历史遗留的弱测试 + 后来补的强测试并存** | F7 KeyUpdate vs KeyUpdate_InvalidatesLimitStore | 没人删旧版,coverage 表面 OK,实际是后者在干活 |
| **A3. NoOp 的"反向证明"缺失** | F3 DropsEvent / F6 TenantRevoke_NoOp / S5 LeaseJanitor_Sweep_NoPanic | "应该不发生 X" 比 "应该发生 X" 难测,常常被偷懒成 "no panic" |
| **A4. 同一文件下后写的测试范式好,前写的没回头补** | F1/F2 metrics_test.go(后面用 getCounterValue,前面没用) | 测试范式演进时不回填 |
| **A5. 跟 NoopRecorder / nilEmitter 这种空实现"扭打"** | F2 NoopRecorder_NoPanic | trivially pass 的测试在 coverage report 上凑数,但 0 价值 |

**两个反 anti-pattern 的提醒**:
- 多用 helper(`checkSchemaVersionContract` / `waitForPropagation`)— 它们把断言集中在一处,机械扫"函数体里几个 t.Fatal"会误报,但实际质量很好。审计要看 helper。
- `mockChecker.called bool` / `count() int` 这种 spy 是好习惯,F3/F4/F6/F9 都缺这种 spy。

---

## 5. Recommendations(怎么防)

短期 fix(明确 actionable):

1. **删 F2** (NoopRecorder NoPanic 系列)— 没价值的 trivial test。
2. **删 F7** (`TestConfigSubscriber_KeyUpdate`)— `_InvalidatesLimitStore` 已经覆盖。
3. **补 F1 / F3 / F6 / F9 的 assertion**(都是 mock spy +一行 count 断言,工时各 5-10 分钟)。
4. **重命名 F5** (CloseIdempotent → Close_DoesNotPanic),否则未来重构以为 idempotent 已测,实际没测。
5. **补 F4 / F8** (kafka writeError + invalid JSON):用 `slog.NewLogLogger` + bytes.Buffer 捕 log,或加 metric spy。

长期(code review checklist):

| Checklist 项 | 怎么查 |
|---|---|
| test 名含 "NoOp" / "NoPanic" / "Dropped" 这种否定语义? | 看 body 有没有验证那个 "否定" 真发生了(call count==0 / state unchanged) |
| test 名含 "Idempotent" / "ConcurrentSafe"? | Idempotent 必须重复调用至少一次。ConcurrentSafe 必须明确依赖 `-race` 或加 state-consistency 断言 |
| test 用了 mock 但 mock 没 spy 字段? | 加 spy(`called bool` / `count() int` / 记录入参) |
| test body 全靠 helper 调用,helper 是不是真在 helper 里 assert? | grep helper 名,看是否有 `t.Fatal*`(`t.Helper()` 标记是好信号) |
| "// no panic = pass" 注释? | 一律 review 是否需要补 state 断言;defensive nil-receiver 类合法,其余基本是漏 |

CI 增强(可选):

- 加 `golangci-lint` 的 `tparallel` / `paralleltest` / `testifylint` 检测器(目前 lint 配置见 `.golangci.yml`,未引入这几个)。
- 加自定义 lint:扫 `func Test*` 函数,如果函数体没出现 `t.Fatal|t.Error|t.Fail|require.|assert.` 且不在 helper 调用链中,warn。这条规则容易误报(helper 关在另一文件),但可以人工审 warn 列表。

---

## 6. 没找到的 — 8 条判定挨条核查

按 user brief 的 8 条逐一回报:

| # | 判定标准 | 扫描方法 | 结论 |
|---|---|---|---|
| 1 | 只断言 `err == nil` 不查返回值 / side effect | grep 单 assert 数,人工抽样 50 处 | **2 个真案例**(F4 / F8)、F6/F9 也属于变种。大部分单 assert 是 compound check(如 `!ok || apiErr.Code != "..."`),合法 |
| 2 | mock 了被测对象本身 | grep `type mock*` / `type stub*`,sample 10 个 mock 定义 | **0**。所有抽样的 mock 都在 mock 依赖(transport / redis / limiter / catalog),没有 mock 被测对象本身。`mockChecker` / `mockGate` 是用来填 Chain/GateChain 的注册元素,不是 mock Chain 本身 |
| 3 | 只 setup / teardown 没有有意义的 assertion | awk 扫"无 t.Fatal/Error"的 test func,过滤掉 helper 调用 | **9 个 confirmed**(全部 F1-F9 都中) |
| 4 | `t.Skip()` 但 issue 没 link | grep `t.Skip[fp]?\(` | **3 处全部合法**:都是 Redis/loopback 等基础设施不可用时跳过的运行环境保护,不是永久 skip。无 unguarded skip |
| 5 | hardcoded mock 输出 → assert 等于该输出(tautology) | grep mock 中字面常量 `return "hello"` 等 | **0**。stubTransport / classifiedTransport / staticResultTransport 都是结构化结果,不是 string tautology |
| 6 | 关键 assertion 被注释 / `// TODO: assert` | grep `// TODO.*assert` / `(TODO|FIXME)` | **0** in test 文件 |
| 7 | 泛用 catch error 没分 expected vs unexpected | grep `_ = err` / `if err != nil { }` 空 body | **1 处**(`internal/configsync/catalog_loader_reload_test.go:140`)— 合法,注释明确说允许 error or no-op,后续有真断言验证 platform config 没被擦除 |
| 8 | `if false` / 永久 disabled feature flag | grep `if false` | **0** |

---

## 7. 修复代码示例(对前 3 个最高 ROI 的 fake)

### F1 fix — `internal/observe/metrics_test.go:34`

```go
func TestPrometheusRecorder_NewMethods_RecordsToRegistry(t *testing.T) { // rename
    reg := prometheus.NewRegistry()
    r := observe.NewPrometheusRecorderWithRegistry(reg)

    r.RecordProviderRequest("openai", "2xx", 0.05)
    r.RecordTokenUsage("openai", 50, 75)
    r.SetCircuitBreakerState("openai", 0)

    if got := getCounterValue(reg, "gw_provider_requests_total",
        map[string]string{"provider":"openai","status_class":"2xx"}); got != 1 {
        t.Errorf("provider_requests_total: want 1, got %v", got)
    }
    if got := getCounterValue(reg, "gw_provider_tokens_total",
        map[string]string{"provider":"openai","direction":"prompt"}); got != 50 {
        t.Errorf("tokens_total prompt: want 50, got %v", got)
    }
    if got := getCounterValue(reg, "gw_provider_tokens_total",
        map[string]string{"provider":"openai","direction":"completion"}); got != 75 {
        t.Errorf("tokens_total completion: want 75, got %v", got)
    }
    if got := getGaugeValue(reg, "gw_circuit_breaker_state",
        map[string]string{"provider":"openai"}); got != 0 {
        t.Errorf("circuit_breaker_state: want 0, got %v", got)
    }
}
```

### F3 fix — `internal/observe/kafka_emitter_fallback_test.go:92`

```go
func TestKafkaEmitter_NoFallback_DropsEvent(t *testing.T) {
    usage := &mockWriter{writeErr: errWriteFailed}
    errorW := &mockWriter{}
    e := newKafkaEmitterWithWriters(usage, errorW, false)
    e.usageTopic = "gateway.usage_events"
    // no SetFallback() call

    e.EmitUsage(&model.UsageEvent{RequestID: "req-drop",
        Labels: map[string]string{"tenant_id": "t"}})

    // With writeErr set, the write call returned err, but EmitUsage
    // swallowed it. The contract is "drop silently when no fallback":
    // - writer was attempted (count attempts vs successes)
    // - no event was persisted
    // - no fallback was invoked (capturingFallback would catch it)
    if usage.count() != 0 {
        t.Fatalf("with no fallback + writeErr, no event should be persisted; got count=%d", usage.count())
    }
    // Optional: assert metric counter incremented on the drop path
    // if e.dropCounter() != 1 { t.Fatalf(...) }
}
```

### F6 fix — `internal/runtime/config_subscriber_test.go:876`

```go
func TestConfigSubscriber_TenantRevoke_NoOp(t *testing.T) {
    redis := newMockSubRedis()
    sub, _, _, _ := setupSubscriber(redis)
    limitStore := &mockCacheInvalidator{}
    sub.SetLimitStore(limitStore)

    msg, _ := json.Marshal(UpdateMessage{Type: "tenant_revoke", TenantID: "t-x"})
    sub.handleSecurityUpdate(context.Background(), string(msg))

    if got := limitStore.count(); got != 0 {
        t.Fatalf("tenant_revoke must NOT invalidate limit store (Tenant projection removed in PR-22AU; revocation drives via security_update + gw:revoked_keys); got count=%d", got)
    }
}
```

---

## 8. Bonus — scan 中发现的非 fake 但值得注意的事项

不属于 fake test,但 grep 过程中顺手捞到的小问题:

| 项 | 位置 | 描述 |
|---|---|---|
| N1 | `internal/dispatch/dispatch_cb_skip_test.go:78` | `d.writeNilResultError(w, rc)` 直接调用 unexported helper 验证分支,**绕过 TryPlans 全路径**。注释解释清楚 — "isolate the audit-#107 branch"。**不是 fake**,但要保证 executor 路径上确实有别的测试设置这些 `CBSkippedCount` 字段(executor_exhaust_test.go 已覆盖)。算合法 branch-isolation 测试 |
| N2 | `internal/configsync/catalog_loader_reload_test.go:140` | `_ = err` — 注释明确允许 reload 返 err 或 no-op,关键断言在 `cfg.Platform != nil && cfg.Platform.PlatformRPM == originalRPM`。**合法**,这是 "tolerate either implementation choice + verify the postcondition that matters" 模式 |
| N3 | `internal/upstream/fast_path_bench_test.go` 中的 `b.Loop()` 写法 | Go 1.24+ 新 benchmark API。每个 Bench 都有 `if err != nil { b.Fatal(err) }`,benchmark 本身不需要 assertion。**合法** |
| N4 | `internal/distributed/config_propagation_test.go:165` 的 `waitForPropagation` helper | helper 内有 `t.Fatal` on timeout。前面 ~10 个 distributed test 都用它,机械扫"几个 t.Fatal"会误以为这些 test 是 fake — 这是最大的 false-positive 来源 |
| N5 | `internal/configsync/schema_version_test.go` 7 个 `Test*_SchemaVersion` | 同上 — 全部委托给 `checkSchemaVersionContract` helper,helper 内有 4 道断言(omitempty / round-trip / backward-compat 等)。**质量极高,但单看 func 体看不出来** |

---

## 9. 出口数字

| 类目 | 数 | 占 2277 总 test 比例 |
|---|---|---|
| 确认 fake | 9 | 0.40% |
| 可疑(弱断言) | 6 | 0.26% |
| 涉及文件 | 6 个 |  |
| 涉及 package | 4 个(`observe`, `runtime`, `outbox`, `routing`) |  |
| 8 条判定全部命中 | 第 1 / 第 3 各几个,其他 6 条 = 0 |  |
| `t.Skip` 永久 skip | **0**(3 处都是基础设施缺失保护) |  |
| `if false` / disabled flag fake | **0** |  |
| mock 被测对象本身 | **0** |  |
| TODO/FIXME 漏 | **0** |  |
| hardcoded tautology | **0** |  |

---

## 10. 结论

不存在用户担忧的"成片假测试"。问题局限于:

- `internal/observe/` 的 metrics + kafka emitter 一类(F1-F4)— 共同模式是"调用了方法但没读 spy / registry"
- `internal/runtime/config_subscriber_test.go` 的几条 NoOp 弱断言(F6-F8)— 共同模式是"声称 NoOp 但没有 spy 来反向证明 NoOp"
- `internal/outbox/worker_test.go` 一条 smoke test 显式自承(F9)
- `internal/observe/emitter_test.go` 一条名实不副的 `CloseIdempotent`(F5)

修法都是机械的(给 mock 加 spy + 一行 count 断言,改 1 个测试名)。一个下午足够。

**整理顺序建议**(从最 trivial / 收益最大开始):

```
F1 (3 行 → 12 行)           — metrics 漏断言,影响 prom monitoring 正确性
F3 (1 行 → 5 行)            — kafka drop 漏断言,影响 critical observability path
F6 (4 行 → 11 行)           — config_subscriber NoOp 漏 spy,影响 limit store invalidation 防护
F9 (3 行 → 8 行,加 spy)    — outbox refreshMetrics 漏 spy
F4 / F8 (各 +1-2 行)        — 加 log capture 或 metric counter spy
F5 重命名                   — 0 代码改动,只改名 + 改注释
F2 / F7 删除                — 0 行改动,删 trivial 测试
```

预计总工时 ~2 小时,**不需要架构变动 / 不影响 production 行为**。

---

## 附录:扫描方法学

1. `grep -rln "func Test"` 找 311 个 test 文件 / 2277 个 test func
2. `awk` 统计每个 test func 的 body lines / assert count(`t.Fatal|t.Error|t.Fail`)
3. 过滤 `assert_count == 0 && body_lines > 3` → 39 个候选
4. 逐个 `Read` 候选,人工判定:
   - helper 调用模式 → 排除(false positive)
   - defensive nil-recv / nil-emitter → 标 suspicious 但不 confirmed
   - 真的没 assert / 跟函数名宣称的行为不一致 → confirmed
5. 单独 grep 8 条判定每一条,逐条核对(`t.Skip` / `if false` / `TODO` / `_ = err` 等)
6. 抽样高密度区(auth / dispatch / observe)读 mock 定义,验证不是 mock 被测对象本身
7. **没有运行任何 go test / benchmark / e2e**,纯静态分析。
