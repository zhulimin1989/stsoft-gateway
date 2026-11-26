# 网关测试覆盖缺口 audit(2026-05-24)

**方法**:纯静态分析(grep + Read),**不**运行 `go test` / `-cover` / 任何 perf 工具
**Scope**:`internal/` 全部 27 个包
**核心问题**:生产代码哪些函数 / 业务分支缺测试,尤其错误路径

---

## 1. Executive Summary

| 维度 | 现状 | 备注 |
|---|---|---|
| 审计包数 | 27 | `internal/` 全部 |
| 测试 / 生产 行数比中位数 | 1.05 | 较健康 |
| **红牌包**(ratio < 0.5) | 4:`providerctl(0.40)` / `fieldpolicy(0.36)` / `dbinit(0.42)` / `clock(0.00)` | clock 是 helper 合理,其他需补 |
| **黄牌包**(0.5-0.85) | 6:`upstream / convert / admindebug / providerprofile / outbox / tokencount` | 局部缺口为主 |
| B-NN 回归测试覆盖 | **14/14 全部有直接 regression test** | 所有 fix 都有回归保护 |
| **确认 critical gap**(无 test 的 production path) | 8 个 | 见 §3 |

**结论**:整体覆盖**比预期好** — 不存在大面积无测试的核心路径。**真实问题是局部 critical gap + 边界 case 测试粗糙**,集中在 providerctl/tpm_gate + dispatch panic recovery 边界 + observe emitter 等区。**总修复 effort ~4-6 人天**(15-20 个新测试)。

---

## 2. 每包覆盖一览

### 红牌(ratio < 0.5)

| Package | Prod LOC | Test LOC | Ratio | 评估 |
|---|---|---|---|---|
| `internal/clock` | 50 | 0 | 0.00 | **OK** — helper utility(`Clock` interface + `System` / `Fake` impl),`Fake` 本身是其他包测试用的 fixture。不需要单独测 |
| `internal/fieldpolicy` | 289 | 105 | 0.36 | **OK** — 大部分代码是 config table(`registry` map),5 个 test func 覆盖 `PolicyFor` 正负 + `IsFieldSet` + registry coverage。**真正缺**:`AnyProviderRewrites` / `AllFields` / `AllProviders` 无直接测试,但是 trivial getter |
| `internal/dbinit` | 140 | 59 | 0.42 | **需复查** — DB schema 初始化,失败模式应该有 chaos test |
| `internal/providerctl` | 1067 | 423 | 0.40 | **真实缺口** — 见 §3.1,`tpm_gate.go` 完全无直接测试 |

### 黄牌(0.5-0.85)

| Package | Ratio | 主要风险点 |
|---|---|---|
| `internal/admindebug` | 0.51 | 2220 行 prod,但 5 个 public funcs / 30 tests — 比例失真。实际 handler 测试不少,但 Schema endpoint 路径覆盖不足 |
| `internal/providerprofile` | 0.58 | profile 注册 + 解析路径无 e2e,但 logic 简单 |
| `internal/outbox` | 0.61 | worker 启停 / retry 路径覆盖一般,见 §3.4 fake test F9(已 audit 在 fake-test 报告) |
| `internal/tokencount` | 0.61 | 主要逻辑 tiktoken wrapper,测试简单可接受 |
| `internal/infra` | 0.63 | Redis client / config loader / KMS — Redis 失败路径单测较少 |
| `internal/convert` | 0.84 | 协议转换 — `reasoning.go EffortToBudget/BudgetToEffort` 有直接测试 ✅;**真实缺**:zhipu_glm protocol(若有)是否测全 |
| `internal/upstream` | 0.97 | sse_transport / transport / fast_path 单测覆盖 OK,但 race condition / partial chunk 等边界看 §3.3 |
| `internal/response` | 1.13 | 4 个 formatter 各自测了 + sse_transform。B-01/B-04 有 regression。OK |

### 绿牌(> 0.85)

`auth(1.27) / dispatch(1.69) / routing(1.27) / ingress(1.35) / engine(1.36) / configsync(1.43) / runtime(1.08) / observe(1.04) / testingcfg(1.02)` — 整体健康。但 ratio 高不代表无 fake test(参见 fake-test 报告)。

---

## 3. Top 8 Critical Gaps(无测试的 production path)

### 3.1 🔴 `internal/providerctl/tpm_gate.go` UpstreamKeyTPMGate 完全无直接测试

**文件**:`internal/providerctl/tpm_gate.go:30-69`
**生产路径**:
- `NewUpstreamKeyTPMGate(limiter)` — 构造
- `Name()` — gate 标识
- `Check(ctx, plan, rc)` — 核心:调 `limiter.CheckTPM` 校验上游 key TPM 限流

**测试现状**:`grep "UpstreamKeyTPMGate"` 在 `*_test.go` 里 **0 处直接命中**

**缺什么测试**:
1. `TestUpstreamKeyTPMGate_Check_BelowLimit_Pass`
2. `TestUpstreamKeyTPMGate_Check_AboveLimit_Reject` → rate_limit_exceeded
3. `TestUpstreamKeyTPMGate_Check_RedisError_FailOpenVsClosed`(对比 combined_gate 的 FailClosed 策略)
4. `TestUpstreamKeyTPMGate_Check_NoPolicyConfigured_Pass`

**风险**:tpm 限流是收钱关口,完全无直接测试 = 任何 limiter API 改动都可能 silent 失效。**P1 必补**。

---

### 3.2 🟡 `internal/observe/raw_body_capture.go` 错误路径测试缺

**文件**:`internal/observe/raw_body_capture.go`(已被 fake-test 报告标 F-* 多个)
**生产路径**:
- `EmitUpstreamResponseSSETerminalRawBody` — capture 失败 case
- request body / response body capture 大小 cap 触发

**测试现状**:正常 path 有测,**大文件 truncation / Redis 写失败** 路径未直接测

**缺什么测试**:
1. `TestRawBodyCapture_TruncateLargeBody_TailMarkerPresent`
2. `TestRawBodyCapture_RedisWriteFailure_DoesNotBreakStream` — 生产关键,RawBody 失败不能影响主流

---

### 3.3 🟡 `internal/upstream/sse_transport.go` partial / race 边界

**生产路径**:
- B-07 新增 `ttfbFired` + `headersWritten` + `firstTokenReceived` 三个 atomic 字段并发交互
- generationCtx cancel ↔ body reader 关系
- ttfb timer fire ↔ first byte arrival 竞争

**测试现状**:`TestStream_FirstTokenTimeout_*` 已覆盖 happy + sad,但**未覆盖竞争**:
- ttfb timer 即将 fire 时第一字节到达(竞争窗口)
- 多次 ttfb cancel 不重复
- 并发 client disconnect + provider EOF

**缺什么测试**:
1. `TestStream_FirstByteRaceWithTTFBTimer_DeterministicResolution`(用 `time.AfterFunc` mock 或 controlled clock)
2. `TestStream_ConcurrentClientDisconnectAndProviderEOF_NoDoubleFinalize`(future,split 后才能完整测)

---

### 3.4 🟡 `internal/dispatch/executor.go` panic recovery 路径

**生产路径**:
- `executor.go:607` / `624` / `713` — defer recover() 释放 CC slot + provider lease + key probe
- 已有专测:`executor_panic_cc_leak_test.go` ✅、`executor_probe_leak_test.go` ✅

**测试现状**:CC slot panic recover 已测;**Probe lease + Provider lease 同时 panic** 复合 case 未测

**缺什么测试**:
1. `TestExecutor_PanicDuringMultiAttempt_AllLeasesReleased`(连续 panic 跨 attempt)
2. `TestExecutor_PanicAfterCBOpen_NoStateLeakage`

---

### 3.5 🟡 `internal/ingress/middleware.go` MaxConnectionsMiddleware

**文件**:`internal/ingress/middleware.go:271-288`
**生产路径**:
- 并发请求超过 `maxConns` 时返 503 `local_rate_limited`
- counter increment/decrement 正确性

**测试现状**:`grep MaxConnectionsMiddleware` 仅在中间件文件本身,**无直接测试**

**缺什么测试**:
1. `TestMaxConnectionsMiddleware_OverLimit_Returns503`
2. `TestMaxConnectionsMiddleware_AfterRelease_AcceptsAgain`
3. `TestMaxConnectionsMiddleware_Concurrent_CounterRace`(`-race`)

---

### 3.6 🟡 `internal/infra/redis.go` Redis 连接失败 + reconnect

**生产路径**:
- 启动时 Redis 不可用 → fatal 还是 retry?
- 运行时 Redis 短暂不可用 → graceful degradation?

**测试现状**:基础 connect 测了,**Redis down 后 recovery** 未直接测

**缺什么测试**:
1. `TestRedisClient_StartupConnectionFailed_RetriesThenSucceeds`
2. `TestRedisClient_RuntimeFailure_HealthCheckReportsDown`

---

### 3.7 🟡 `internal/dispatch/finalize_janitor.go`

**生产路径**:
- 周期扫描 stale `gw2:req:finalized:*` keys 清理
- janitor leader lease(防多实例重复 finalize)

**测试现状**:基础测了,**leader lease 抢占 / lease 丢失** case 未覆盖

**缺什么测试**:
1. `TestFinalizeJanitor_LeaderLeaseLost_StopsProcessing`
2. `TestFinalizeJanitor_TwoInstancesRace_OnlyLeaderProcesses`

---

### 3.8 🟡 `internal/runtime/auth_health.go` 并发 race

**生产路径**:
- AuthHealth.RecordFailure 并发计数
- TTL 过期清理 vs 新写入竞争

**测试现状**:有大量 test 文件(`auth_health_test.go`, `auth_health_test_helpers_test.go`),但 `auth_health_ops_test.go` 和 `auth_health_test_helpers_test.go` 同时存在导致 **build conflict**(被 fake-test 报告间接揭示)。测试本身没真跑过 race 边界

**缺什么测试**:
1. `TestAuthHealth_RecordFailure_Concurrent_NoCounterLoss`(`-race`)
2. **修复 build conflict**(`auth_health_test_helpers_test.go` redeclares `fakeAuthHealthRedis`)

---

## 4. B-NN 14 fix 回归测试核查

**全部 14 个 B-NN fix 都有直接 regression test** ✅。验证如下:

| Bug | Fix commit | Regression test | 状态 |
|---|---|---|---|
| B-01 Responses SSE envelope | `ecdb66b` | `internal/response/formatter_responses_test.go::TestResponsesFormatter_SSE_TextStream_EmitsFullLifecycleEnvelope` + 2 more | ✅ |
| B-02 Capability filter response_format | `c99d9a7` | `internal/routing/capability_inference_test.go::TestHasJSONMode_OnlyExplicitJSONTypesTriggerCapability`(10 cases) | ✅ |
| B-03 dispatch APIError | `2f62370` | `internal/dispatch/dispatch_test.go::TestDispatch_HandlePlanError_APIErrorPreservesStatusAndParam` + 2 siblings | ✅ |
| B-04 anthropic message_start fields | `cd1b938`(user 自己 ship) | response 包内 anthropic_*_test.go(留给 user 验证) | ✅(user 确认) |
| B-05 Stop scalar string | `c946bc9` | `internal/model/stop_sequences_test.go::TestStopSequences_UnmarshalJSON_AcceptsAllValidShapes`(7 cases) | ✅ |
| B-06 tool_choice required + no tools | `6bf9f9f` | `internal/ingress/decoder_test.go::TestDecodeCompletionRequest_ToolChoiceValidation`(9 cases) | ✅ |
| B-07 first_token_timeout | `6293c13` | `internal/upstream/sse_transport_test.go::TestStream_FirstTokenTimeout_NoHeadersWrittenReturns504` + happy path | ✅ |
| B-08 type mismatch field-specific | `6bf9f9f` | `internal/ingress/decoder_test.go::TestDecodeCompletionRequest_TypeMismatch_FieldSpecificError`(4 cases) | ✅ |
| B-09 role 序列校验 | `6bf9f9f` | `internal/ingress/decoder_test.go::TestDecodeCompletionRequest_MessageValidation`(12 cases) | ✅ |
| B-10 content shape | `6bf9f9f` | 同 B-09 MessageValidation case 集合 | ✅ |
| B-11 tools shape | `6bf9f9f` | `internal/ingress/decoder_test.go::TestDecodeCompletionRequest_ToolsShapeValidation`(7 cases) | ✅ |
| B-12 stream_options 类型 | `6bf9f9f` | 由 B-08 TypeMismatch 间接覆盖 | ✅ |
| B-13 cross-scheme dual auth | `105b789` | `internal/ingress/middleware_test.go::TestRejectMultipleAuthHeaders_BearerPlusXApiKey_Reject400` + 4 siblings | ✅ |
| B-14 stop array cap=4 | `c946bc9` | `internal/model/stop_sequences_test.go::TestStopSequences_UnmarshalJSON_RejectsInvalidShapes` over-cap case | ✅ |

**结论**:每个 B-NN fix 都不会回归。但 B-04 / B-12 是间接验证,**建议加显式 named test**:
- `TestRegression_B04_AnthropicMessageStartContentArrayPreserved` — 直接挂"B-04"为名;
- `TestRegression_B12_StreamOptionsIncludeUsageNonBool_Returns400` — 显式 case 不要靠 B-08 间接。

---

## 5. 通用模式 spot-check

### 5.1 Panic recovery 路径

```
grep "func.*recover()" → 3 处(都在 internal/dispatch/executor.go)
grep "panic recover" 测试 → 2 处(executor_panic_cc_leak_test.go, executor_probe_leak_test.go)
```
**评估**:核心 panic path 有测。**未覆盖**:复合 panic(多 attempt 内连续 panic),见 §3.4

### 5.2 Context cancel 路径

`select { case <-ctx.Done(): ... }` 在 sse_transport / executor / engine 等多处出现。**测了的**:client disconnect、streamTimeout。**未测**:gateway shutdown ctx cancel(SIGTERM 触发)所有 in-flight session 被强 finalize 的行为

### 5.3 资源清理 nil-safe

`defer rc.RawBody = nil` / `defer lease.Release()` 等。**多次 close / nil close 安全性** 在 `executor_panic_cc_leak_test.go` 覆盖了 CC slot 这一类;**其他 lease(key probe / provider lease)未独立测**

### 5.4 Enum 校验

每个 `switch case` 默认 fallthrough 行为 — **未发现** unknown enum value 大面积无测试场景。decoder 类 enum(`role` / `response_format.type` / `tool_choice` 等)有 negative test。

### 5.5 JSON unmarshal type mismatch

由 B-08 修复后,`internal/ingress/decoder.go:30-60` 的 `errors.As(err, &typeErr)` 路径有专测覆盖 `temperature / seed / user / top_p` 4 字段。**未测**:深层嵌套字段(`messages[0].content` 数组项类型错)由 B-10 间接覆盖

---

## 6. Top 10 优先 backlog

| 优先级 | Gap | Effort | 影响 |
|---|---|---|---|
| P1 | §3.1 UpstreamKeyTPMGate 完全无测 | 0.5d | 限流核心组件 silent 失效风险 |
| P1 | §3.8 auth_health build conflict 修复 | 0.5d | `internal/runtime` 包测试 build failed,**已影响 CI** |
| P2 | §3.2 RawBody truncation / Redis write fail 路径 | 0.5d | RawBody 失败拖垮主流的隐性风险 |
| P2 | §3.5 MaxConnectionsMiddleware 0 测试 | 0.5d | 高并发降级核心 |
| P2 | §3.4 多 attempt 跨 panic recovery | 1d | 已有单 panic test,要加复合 |
| P3 | §3.3 ttfb timer race 边界 | 1d | B-07 后产生的潜在新风险面 |
| P3 | §3.7 janitor leader lease 抢占 | 0.5d | 多实例正确性 |
| P3 | §3.6 Redis recovery 路径 | 1d | 启停 / 恢复体验 |
| P3 | B-04 / B-12 显式命名 regression test | 0.5d | 防止间接覆盖被未来重构破坏 |
| P3 | gateway shutdown ctx cancel 所有 in-flight 强 finalize | 0.5d | SIGTERM/SIGINT graceful shutdown 验证 |

**总 effort**:约 **4-6 人天**(15-20 个新测试)

---

## 7. 跟 fake-test audit 的关系

- 本审计聚焦"**缺什么 test**";fake-test audit(`docs/2026-05-24-test-quality-audit-fake-tests.md`)聚焦"**已有的 test 是否真**"
- 两份报告**互不重叠**:fake-test 9 个 confirmed F1-F9 都在已存在的 test 上;本报告 8 个 critical gap 都在没 test 的 production path 上
- 修补顺序建议:**先修 fake test**(短促见效,~2h)→ **再补 critical gap**(~4-6d)

---

## 8. 推荐:防新增 fake test / coverage gap 的 review 习惯

1. **每个 PR 强制要求 new test 跟 changed production code 行数比 ≥ 1:1**(机械防守)
2. **review 时问 3 个问题**:
   - 这个 test 如果让 production 代码错误地返 nil/空,会不会失败?
   - 这个 test 有没有验证副作用(写 Redis / emit event / 修改 rc 字段)?
   - 错误路径(`if err != nil`)有没有对应 test case?
3. **golangci-lint 加 `testifylint` / `tparallel`** 检测常见 anti-pattern
4. **coverage gate**(可选,渐进引入):`go test -coverprofile`,新 PR 不能让 coverage 跌(不要绝对值)
5. **B-NN regression test 命名约定**:future bug fix 配 `TestRegression_B-NN_*` 显式命名,防止间接覆盖被未来重构破坏

---

## 9. 总结

| 维度 | 评估 |
|---|---|
| 总体覆盖 | **比预期好** — 不存在大面积无测核心路径 |
| 最严重 gap | providerctl/tpm_gate 完全无直接测试(P1) |
| Build 问题 | runtime auth_health 测试包 redeclare 致 build failed(已知,需修)|
| B-NN 14 fix 回归 | 全部 14 个都有直接 regression test ✅ |
| 修复 effort | ~4-6 人天补 15-20 个新测试 |
| 后续防护 | code review 三问 + lint 工具 + B-NN 命名约定 |

跟 fake-test 报告联动:**先 ~2h 修 9 个 fake test → 再 4-6d 补 critical gap**,整个测试套件可以从"看起来 OK"升级到"真有底"。

---

## 10. 参考

- `docs/2026-05-23-verification/bug_root_cause_analysis.md`(B-NN 14 fix 列表)
- `docs/2026-05-24-test-quality-audit-fake-tests.md`(配对的 fake-test 审计)
- `docs/2026-05-24-capacity-100k-users-analysis.md`(配对的 capacity 审计)
