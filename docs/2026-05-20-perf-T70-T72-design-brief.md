# Perf T70 + T72 设计 brief — 2026-05-20

落地需要架构判断的两个 P0 项,先写设计再实施。

## T70 — finalize settle 异步化

### 现状

`internal/dispatch/dispatch.go:598` `postProcess` 是 `Dispatch` 的 defer:

```go
defer func() {
    postCtx, postCancel := context.WithTimeout(context.Background(), 3*time.Second)
    defer postCancel()
    d.postProcess(postCtx, rc)  // ← 阻塞 handler 返回
}()
```

`postProcess` 内部三件事:

1. **`d.finalizer.Finalize(ctx, rc)`** — 同步 Redis Eval(10-50ms),返回 `quotaSettlement` 字符串
2. **`observe.EmitTerminalFacts(d.emitter, rc, quotaSettlement)`** — buffered emitter,非阻塞
3. **postProcessPool.Submit(task)** — TPM 修正 + 幂等缓存,已经异步

第 1 步是阻塞瓶颈。第 2 步消费 1 的输出。

### 约束

- `rc` 由 `internal/ingress/server.go:440 defer model.ReleaseRequestContext(rc)` 释放,**在 Dispatch 返回后**。如果 Finalize 进入 pool 异步,rc 可能在 task 跑完前被 release 回 sync.Pool,task 拿到的就是脏状态。
- `EmitTerminalFacts` 依赖 Finalize 的输出。两者顺序不能颠倒。
- 现有 pool task(line 634-677)的工作模式:**先把 rc 字段 copy 到 local**,然后 task 用 local 副本 — rc 释放对它无影响。

### 方案选择

| 方案 | 描述 | 优 | 劣 |
|---|---|---|---|
| A. snapshot 全部字段 | postProcess 抽 30+ 字段到 finalizeSnapshot struct,task 用 snapshot;Finalize / EmitTerminalFacts 改签名 | 不动 rc lifecycle,blast radius 局限在 dispatch 包 | 抽 30+ 字段繁琐,Finalize / event builder 大改 |
| B. rc 引用计数 | rc 加 borrow count(atomic),postProcess submit 前 +1,task tail -1 + 真正 release | 不需要改 Finalize / EmitTerminalFacts 签名 | 跨 ingress↔dispatch 改 rc 生命周期契约,server.go release 路径要分支 |
| C. dispatch 内置 release | `defer ReleaseRequestContext(rc)` 从 server.go 搬到 dispatch 的 postProcess task 末尾;auth-fail 短路径(没进 Dispatch)仍由 server.go 释放 | 改动小,语义清晰 | 释放责任跨包,需要 caller 明确知道 dispatch 接管了 rc |

**推荐方案 C**:

- server.go `authAndDispatch` 在 dispatch 路径不 defer release,改成 dispatch 接管
- Dispatch 的 postProcess 不再走 defer,而是显式构造异步 task 并 submit
- Task 内顺序: Finalize → EmitTerminalFacts → 现有 TPM/idem → `ReleaseRequestContext(rc)`
- Inline fallback(pool 满):同步跑完同一个 task,然后 release(语义保持一致)
- Auth-fail 短路径(`Dispatch` 没被调用):server.go 自己 release rc

### 风险

- **dispatch 失败提前 release**:如果 Dispatch panic 在 submit 前,rc 会泄漏。需要 recover 兜底 release。
- **并发写 rc**:理论上 postProcess submit 完毕后,handler goroutine 还在跑 `defer` 内其他代码。如果有任何代码在 submit 之后访问 rc,就并发了。需要 audit 所有 dispatch defer 的执行顺序。
- **测试 fixture**:很多测试预期 rc 用完后能立刻 Reset 验证(`if rc.X != ...`)。改完这些 assertion 在 race 窗口内可能 flaky。需要测试加显式 Wait(pool.Drain 之类)。

### 测试策略

1. `TestPostProcess_ReleasesRC_AfterAsyncTask`:submit pool 用 controlled scheduler,验证 task 跑完才 release。
2. `TestPostProcess_InlineFallback_ReleasesRC`:模拟 pool 满 inline 跑,inline 跑完 rc 同步可见已 reset。
3. `TestPostProcess_PanicInTask_StillReleasesRC`:task panic recover 后仍 release。
4. 现有 finalize_test.go / terminal_emit_test.go 不动断言,但加 `pool.Wait()` 保证 task 完成后再检查。

### 预估工时

- 设计实施 + 测试: 4-6 小时
- 现有测试 fix-up: 2-3 小时
- benchmark 对照(handler return latency): 1 小时

合计 ~1 天,需要 dispatcher 测试改动 ~20 处。

---

## T72 — 非流响应 passthrough 路径重复 Unmarshal

### 现状

`internal/response/responder.go:310-358` 非流 passthrough 流程:

1. `parseStandardResponse(rc, body)` — 先 Unmarshal 一次到 `*StandardResponse`
2. 后续逻辑(token usage / finish reason 等)从 stdResp 读取
3. **`ExtractUsage(body, rc)`(usage_extractor.go:39-103)再 Unmarshal 一次原 body** — 同一份字节解析两遍

第 3 步存在因为 `ExtractUsage` 设计成"传 raw body,自己 parse"的独立函数,跨 stream / non-stream 复用。

### 约束

- 流式路径里没有 `*StandardResponse`(SSE 每个 chunk 独立),`ExtractUsage` 接 raw body 是合理的。
- 非流路径已经 parse 过了,再 parse 是浪费。
- `ExtractUsage` 还覆盖部分非 `StandardResponse` schema 的 provider 错误体降级路径(`PassThrough` 走过 normalizer 也走 ExtractUsage)。

### 方案选择

| 方案 | 描述 | 优 | 劣 |
|---|---|---|---|
| A. 接口分拆 | `ExtractUsageFromStandard(*StandardResponse, rc)` + `ExtractUsageFromBytes(body, rc)` 两个签名;调用方按场景选 | API 清晰,各场景最优 | 调用方都要改 |
| B. 单签名带缓存 | `ExtractUsage` 加可选 `*StandardResponse` 参数,非 nil 时跳过 Unmarshal | 改动局限 | 签名有歧义 |
| C. responder 内联 | 把 `ExtractUsage` 的非流逻辑直接 inline 到 responder.go 用已 parsed 的 stdResp | 直接消除重复 parse,signature 不变 | usage extraction 逻辑分散两份(stream / non-stream) |

**推荐方案 A**:

- 拆 `ExtractUsageFromStandard(*StandardResponse, *RequestContext)` 接已 parsed 结构
- 保留 `ExtractUsageFromBytes(body []byte, *RequestContext)` 作为 fallback / stream 用
- responder.go 调 FromStandard
- SSE 路径 / 流式不动,继续用 FromBytes

### 风险

- ExtractUsage 内部当前的"原始 body 含 `usage` 字段但未 parse 进 StandardResponse"的边界情况:某些 provider 用非标准 schema(reasoning_tokens 嵌套等)。需要 audit `StandardResponse` 是否吸收了所有 provider 字段。如果有遗漏,只用 stdResp 路径会丢字段。
- finish_reason 抽取:某些路径只读 finish_reason 而不读完整 usage。需要保留独立路径。

### 测试策略

1. 现有 `TestExtractUsage_*` 测试不动,FromBytes 实现保留原行为。
2. 新加 `TestExtractUsageFromStandard_*` 镜像现有 cases,但用 StandardResponse 作为输入。
3. Equivalence test:同一份 body,FromBytes 和 FromStandard(经 parse)产出的 rc 字段应一致。任何分歧 → 揭示 StandardResponse schema 缺字段,fix 才能 merge。
4. benchmark `BenchmarkResponder_PassthroughNoExtraParse` vs 旧:expect Allocs / ns 下降 ~30%。

### 预估工时

- 接口拆分 + responder 接线: 2-3 小时
- equivalence test 编写: 2 小时
- 处理 StandardResponse 字段缺失(如果有): 1-3 小时
- benchmark: 1 小时

合计 ~1 天,localized 在 internal/response 包内。

---

## 落地建议

两个都属于 P0,但风险面不同:

- **T72 先做** — blast radius 小,纯 internal/response 重构,equivalence test 能兜底
- **T70 紧接其后** — 跨包改 lifecycle,需要 T72 完成后再动以减少冲突面

合计 ~2 天工时,带 benchmark 数据后续再写 follow-up adjusting 工艺。
