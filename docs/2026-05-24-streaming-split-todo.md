# Streaming Split 待办清单(基于 design v3)

**Source**: `docs/2026-05-23-design-generation-delivery-split.md`
**Status**: Pre-implementation;待 §12.2 7 个 open decision 对齐后启动
**Total effort**: 9 人天(6 PR);时间紧时可止于 PR-1+2+3 = 4.5 人天解 70% 价值

---

## Pre-PR-0:决策点对齐(需 yes/no,半天)

下列 7 项决策影响 PR-1 接口签名,**实施前必须对齐**:

- [ ] D1: TTL 默认值 → 推荐:`frameTTL=1h / metaTTL=1h / resultTTL=24h`
- [ ] D2: MAXLEN frames stream 阈值 → 推荐:`10000`,可配置
- [ ] D3: 客户端不带 Last-Event-ID 重发同 body → 当新请求(不做 server-side idempotency dedupe)
- [ ] D4: Janitor force-finalize 阈值 → 推荐:`streamTimeout * 2` = 600s
- [ ] D5: retrieve 是否严格同 protocol → 推荐:严格(retrieve 端 inbound_protocol 必须匹配 meta,否则 400 `inbound_protocol_mismatch`)
- [ ] D6: error frame 是否单帧 vs 持续 XADD → 推荐:单帧 + 立即 close
- [ ] D7: `gw2:stream:{id}:result` 是否压缩 → 推荐:不压缩(典型 <50KB,debug 优先)

新增(v3):

- [ ] D8: persistence 决策树各源默认值 — model_catalog `stream_persistence` 字段每个 model 怎么填?(R1 + I9 落地需要 strategy table)
- [ ] D9: per-session bytes/chunks/duration cap 默认值(R6)— 推荐:`max_chunks=10000 / max_bytes=5MB / max_duration=streamTimeout`
- [ ] D10: Redis memory HWM 触发自动降级阈值 — 推荐:`80%`(以 Redis maxmemory 计算)

---

## PR-1:接口骨架 + no-op(1 人天)

**目标**:抽接口,默认 no-op,**老路径行为字节级不变**。

- [ ] 新建 `internal/streaming/` 包
- [ ] `streaming/types.go`:
  - [ ] `SessionMeta` struct(含 I1 owner 字段:owner_key_id / owner_key_hash / tenant_id / workspace_id / inbound_protocol / api_path / requested_model / resolved_model / provider / end_user)
  - [ ] `TerminalState` struct
  - [ ] `FrameKind` enum:`data / partial_error / done / replay_boundary_error / usage`
  - [ ] `GenerationEndReason` enum(8 值,§6.5)
  - [ ] `DeliveryEndReason` enum(4 值,§6.5)
  - [ ] `PersistenceLevel` enum:`off / result_only / full`
- [ ] `streaming/sink.go`:
  - [ ] `StreamSink` interface(`AppendFrame / Finalize`)
  - [ ] `NoOpSink` 默认实现
- [ ] `streaming/session_store.go`:`MetaStore` interface + `NoOpMetaStore`
- [ ] `streaming/result_store.go`:`ResultStore` interface + `NoOpResultStore`
- [ ] `internal/upstream/sse_transport.go` 引入 `Sink StreamSink` 参数,默认 `NoOpSink{}`
- [ ] **不修改**任何现有行为
- [ ] 测试:
  - [ ] `TestStreamingTypes_EnumValues_Stable`
  - [ ] `TestNoOpSink_AllMethodsReturnNil`
  - [ ] `TestRegression_AllExistingSSETests_Unchanged`
- [ ] DoD:`make test` / `make lint` / Codex CLI smoke 仍 OK / sse_transport diff < 200 行

## PR-2:MemorySink + finalizer + 旁路记录(1.5 人天)

**前提**:PR-1 merged。
**目标**:旁路记录 client-facing frames,**仍走老 delivery 路径**;验证 chunk 顺序 / RawBody / UsageEvent 不变。

- [ ] `streaming/sink.go`:`MemorySink` ring buffer(容量 ~10000)
- [ ] `streaming/finalizer.go`:`RequestFinalizer` interface
- [ ] `streaming/once_cas.go`:`atomic.Bool` CAS + panic-recover(R13)
- [ ] `internal/upstream/sse_transport.go`:每写 client frame 同时 `sink.AppendFrame()`,失败不影响主流
- [ ] 单测:
  - [ ] `TestMemorySink_AppendFrame_ConcurrentNoGap`
  - [ ] `TestOnceCAS_PanicThenRetry_NotSyncOnce`
  - [ ] `TestOnceCAS_ConcurrentInvocation_OneSucceeds`
- [ ] 行为不变性测试:
  - [ ] `TestSSETransport_WithMemorySink_BehaviorByteIdentical`
  - [ ] `TestSSETransport_WithMemorySink_RawBodyMatches`
  - [ ] `TestSSETransport_WithMemorySink_UsageEventIdentical`
- [ ] DoD 同 PR-1

## PR-3:context 拆分 + finalizer 迁移(2 人天)

**前提**:PR-2 merged。
**目标**:`clientCtx` 跟 `generationCtx` 解耦,**client 断不杀 generation**。**时间紧时可止于此**。

- [ ] `internal/upstream/sse_transport.go`:
  - [ ] 创建 `generationCtx = context.WithTimeout(context.Background(), streamTimeoutMs)`
  - [ ] upstream RoundTrip + body read 用 `generationCtx`
  - [ ] delivery write 用 `clientCtx`(= `r.Context()`)
- [ ] `internal/dispatch/dispatch.go`:`defer postProcess` 条件化(split mode 不调,legacy 仍调)
- [ ] finalizer 调用点迁移到 generation 完成时
- [ ] feature flag `GATEWAY_STREAM_GENERATION_DETACHED=false` 灰度
- [ ] 不变量测试:
  - [ ] `TestStream_ClientDisconnect_GenerationContinuesAndFinalizes`(I5)
  - [ ] `TestStream_ClientDisconnect_UsageEventEmittedOnceAtGenerationEnd`(I2)
  - [ ] `TestStream_ClientDisconnect_LeaseReleasedAtGenerationEnd`(I3)
  - [ ] `TestStream_ClientCompletes_NoDoubleFinalize`(I2/I3 防 double)
- [ ] B-NN 回归:
  - [ ] `TestRegression_B07_FirstTokenTimeout_504WithNoBytes`
  - [ ] `TestRegression_B03_PlannerAPIErrorReturns400`
  - [ ] `TestRegression_B01_ResponsesSSEEnvelope_FullLifecycleIntact`
  - [ ] `TestRegression_B04_DroppedToolsHeaderEmitted`
  - [ ] `TestRegression_B13_CrossSchemeDualAuthStillRejected`
  - [ ] `TestRegression_NonStreaming_DispatchDeferPathUnchanged`
- [ ] **里程碑**:至此 70% 架构价值已交付,后续 PR 是"加 Redis 持久化以解锁 resume",不是必需

## PR-4:RedisSink 旁路双写 + 策略决策树(1.5 人天)

**前提**:PR-3 merged。
**目标**:Redis 实现 + 4 源决策树 + per-session caps + ping skip;**delivery 仍走老 upstream 直读路径**。

- [ ] `streaming/redis_meta_store.go`(HSET / HGETALL 带 TTL)
- [ ] `streaming/redis_frame_store.go`(Lua atomic INCR+XADD+HINCRBY+EXPIRE,§4.5.1)
- [ ] `streaming/redis_result_store.go`(SET with TTL)
- [ ] `streaming/policy.go`:4 源决策树 evaluate(R1 + I9)
- [ ] 各 formatter 加 method:
  - [ ] OpenAI Chat:`EmitWithSeq / IsTransient / EmitPartialError / EmitDone / EmitReplayBoundaryError`
  - [ ] OpenAI Responses:同上 5 个
  - [ ] Anthropic Messages:同上 5 个
  - [ ] Gemini generateContent:同上 5 个
- [ ] per-session caps 实现(§4.9 R6):
  - [ ] `max_chunks / max_bytes / max_duration` enforcement
  - [ ] `per_key_concurrent / per_provider_concurrent` enforcement
  - [ ] Redis memory HWM auto-downgrade
- [ ] feature flag `GATEWAY_STREAM_PERSISTENCE_LEVEL_DEFAULT=off`(灰度)
- [ ] 单测:
  - [ ] `TestRedisFrameStore_LuaAtomicSeq_NoGaps_ConcurrentXADD`
  - [ ] `TestRedisFrameStore_MAXLEN_TrimmedRangeReadError`
  - [ ] `TestPersistencePolicy_4SourceDecisionTree_MaxLevel`
  - [ ] `TestPersistencePolicy_HeaderOptInWinsOverDefaults`
  - [ ] `TestPerSessionCaps_BytesExceeded_FinalizePartial`
  - [ ] `TestPerSessionCaps_DurationExceeded_FinalizeGatewayTimeout`
  - [ ] `TestPerKeyCaps_ConcurrentLimit_NewRequestDowngraded`
  - [ ] `TestRedisHWM_NewRequestAutoDowngraded`(R6)
  - [ ] `TestRedisSink_TransientFrameSkipped_OnlyUpdatesLastActivity`(R5)
- [ ] 4 protocol × 3 EmitX wire-shape 验证:
  - [ ] `TestFormatter_OpenAIChat_EmitPartialError_FinishReasonError`
  - [ ] `TestFormatter_OpenAIChat_EmitDone_DoneFrame`
  - [ ] `TestFormatter_OpenAIChat_EmitReplayBoundary_SameAsPartial`
  - [ ] `TestFormatter_OpenAIResponses_EmitPartialError_ResponseFailed`
  - [ ] `TestFormatter_OpenAIResponses_EmitDone_ResponseCompleted`
  - [ ] `TestFormatter_OpenAIResponses_EmitReplayBoundary_ResponseIncomplete`
  - [ ] `TestFormatter_AnthropicMessages_EmitPartialError_EventError`
  - [ ] `TestFormatter_AnthropicMessages_EmitDone_MessageStop`
  - [ ] `TestFormatter_AnthropicMessages_EmitReplayBoundary_EventError`
  - [ ] `TestFormatter_Gemini_EmitPartialError_FinishReasonOther`
  - [ ] `TestFormatter_Gemini_EmitDone_FinishReasonStop`
  - [ ] `TestFormatter_Gemini_EmitReplayBoundary_FinishReasonOther`
- [ ] DoD + staging 跑 1 周

## PR-5:delivery 切 sink 读 + resume + retrieve(2 人天)

**前提**:PR-4 merged + 灰度稳定。
**目标**:`full` 档 delivery 真正从 sink 读;resume / retrieve endpoint 上线。

- [ ] `streaming/delivery.go`:`runDeliveryFromSink(clientCtx, sink, w)`
- [ ] `streaming/replay.go`:resume request handler
- [ ] `streaming/runner.go`:`GenerationRunner` 独立 goroutine 跑 upstream + formatter
- [ ] `internal/upstream/sse_transport.go` 重构成"`persistence_level=full` 时分叉 GenerationRunner + DeliveryLoop,否则走 legacy"
- [ ] 新 endpoint `GET /v1/gateway/sessions/{id}/result`(§7.3)
- [ ] `internal/ingress/decoder*.go`:detect `Last-Event-ID` / `X-Gateway-Stream-Session` / query
- [ ] **I1 owner 校验 4 个 gate**:resume + retrieve 入口都 100% 校验 owner_key_hash + tenant_id
- [ ] feature flag `GATEWAY_STREAM_DELIVERY_FROM_SINK=false`(独立于 PR-4 双写 flag)
- [ ] 集成测试:
  - [ ] `TestDeliveryFromSink_ChunksByteIdenticalToUpstream`(旁路双写 vs 真切对比)
  - [ ] `TestResume_FromValidSeq_ReceivesRemainingFrames`
  - [ ] `TestResume_WrongAPIKey_Returns403SessionOwnerMismatch`(I1)
  - [ ] `TestResume_CrossTenant_Returns403`(I1)
  - [ ] `TestResume_TrimmedSeq_Returns404StreamReplayWindowExpired`
  - [ ] `TestResume_AfterFinalized_ReplaysFullThenTerminates`
  - [ ] `TestRetrieve_AfterFinalized_ReturnsCanonicalResultInInboundProtocolShape`
  - [ ] `TestRetrieve_BeforeFinalized_ReturnsInProgressStatus`
  - [ ] `TestRetrieve_WrongAPIKey_Returns403`(I1)
  - [ ] `TestRetrieve_CrossProtocol_Returns400InboundProtocolMismatch`(D5)
- [ ] **Codex CLI 断重连 smoke**(PR-5 硬门禁):
  - [ ] `codex exec "long prompt"` 中途 `Ctrl+C`
  - [ ] `curl -H "X-Gateway-Stream-Session: <id>" /v1/gateway/sessions/<id>/result` 拿完整 JSON
  - [ ] 用 user_B key 试图 retrieve user_A session,必须 403 + ErrorEvent

## PR-6:janitor + observability + 策略表生产化(1 人天)

**前提**:PR-5 merged。

- [ ] `internal/runtime/stream_session_janitor.go`:周期 scan + force finalize stale sessions
- [ ] Prometheus counters / gauges:
  - [ ] `stream_session_created_total{persistence_level}`
  - [ ] `stream_session_finalized_total{generation_end_reason}`
  - [ ] `stream_session_resumed_total`
  - [ ] `stream_session_owner_mismatch_total`(I1 安全告警阈值 = 0)
  - [ ] `stream_session_persistence_failure_total`
  - [ ] `stream_session_force_finalized_janitor_total`
  - [ ] `stream_persistence_auto_downgraded_total{from, to, reason}`
  - [ ] `stream_persistence_redis_memory_bytes`(gauge)
  - [ ] `stream_persistence_cap_exceeded_total{cap, level}`
- [ ] SRE runbook:`docs/runbook-streaming-split.md`
  - [ ] "client 断了但日志还在输出" 解释
  - [ ] `stream_session_owner_mismatch_total > 0` 排查
  - [ ] Redis memory 告警 + 处置
  - [ ] janitor force_finalized 监控含义
  - [ ] feature flag rollback 流程
- [ ] CLAUDE.md 加 streaming split 路径节
- [ ] 客户端 SDK migration guide(opt-in resume 协议)— 单独 doc
- [ ] 生产灰度 1% / 5% / 25% / 100% 分档

---

## 灰度上线检查表

每档观察 24h,任一指标超阈值立即停止 + RCA:

- [ ] `stream_session_owner_mismatch_total / min` = 0(任一非零触发 security incident)
- [ ] `stream_session_persistence_failure_total / total` < 0.1%
- [ ] `stream_persistence_redis_memory_bytes` < HWM × 0.8
- [ ] `stream_session_force_finalized_janitor_total / total` < 0.5%(偏高说明 streamTimeout 配错)
- [ ] P50 / P99 latency 不退化(对比 legacy)
- [ ] B-NN regression 矩阵全绿(每档跑一次)
- [ ] Codex CLI smoke 跑通

## 完成定义(每 PR 必备)

来自 CLAUDE.md:
- `make test` 通过(`go test -race -count=1 ./...`)
- `make lint` 0 警告
- 改动包级测试:`go test -race -count=1 ./internal/<改动包>/...`
- 触及主链路:`bash scripts/integration_e2e/publisher_gateway_e2e.sh`
- 触及 Redis schema:`bash scripts/local/run-gateway.sh -b` 不 panic
- CLAUDE.md / design doc 同步更新

超出常规的 PR-5 硬门禁:
- Codex CLI 断重连 smoke 必跑通
- 跨用户 retrieve negative test 必 403

---

## 风险登记

| 风险 | 触发场景 | mitigations |
|---|---|---|
| postProcess 迁移漏 path | 某条 fallback retry / panic recovery 路径忘了调 finalizer | `atomic.Bool` CAS + 9.2 exactly-once 测试 + janitor 兜底 |
| Redis 内存爆 | 大量 `full` 档长流并发 | per-session caps + Redis HWM 自动降级 |
| 跨用户读响应 | session_id 泄漏 + 鉴权 bug | I1 三 gate(UUID + key_hash + tenant_id) + 9.2 negative tests + 监控 |
| 客户端 SDK 错误重试 = 双计费 | SDK 不知道 resume 协议,断了就重发 | client migration guide + 上线前 Idempotency-Key 后续可加 |
| feature flag toggle 不及时 | 监控阈值触发但 SRE 没看到 | 自动降级机制(`stream_persistence_auto_downgraded`)+ alert 阈值
| MAXLEN 与 replay window 用户预期不一致 | 客户端期待"任意 TTL 内可 resume" | 明确 `stream_replay_window_expired` 错误码 + 文档清楚说明:resume 是窗口能力 |
| Lua 脚本错 | Redis 升级后 Lua API 行为变化 | 单测 + Redis SCRIPT LOAD 灰度首小时观察 |

---

## 状态

- [x] design doc v1 完成
- [x] 第一轮 review v1 → v2 修订
- [x] 第二轮 review v2 → v3 修订(R1~R14 落实)
- [ ] **Pre-PR-0 决策点对齐(D1~D10)**← 当前 blocker
- [ ] PR-1 接口骨架
- [ ] PR-2 MemorySink 旁路
- [ ] PR-3 context 拆分(70% 价值里程碑)
- [ ] PR-4 RedisSink 旁路双写 + 策略
- [ ] PR-5 delivery 切 sink + resume + retrieve
- [ ] PR-6 janitor + observability + 策略表
- [ ] 生产灰度 1% / 5% / 25% / 100%
