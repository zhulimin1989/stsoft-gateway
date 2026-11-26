# 网关 raw body 100% 全量采集 — 改造方案

> **状态**:DRAFT / 待评审
>
> **关联**:
> - [2026-05-21-raw-body-capture-design.md](./2026-05-21-raw-body-capture-design.md) — 当前 child-spec(定位 best-effort,采样)
> - [2026-05-22-event-system-master-design.md](./2026-05-22-event-system-master-design.md) §9.6 — RawBody 在事件系统中的位置
>
> **改动定位**:把 raw body 从「best-effort 抽样侧路」升级为「100% 全量主路」。这是定位变更,不只是参数调整 —— buffer/worker/inline/scrub 全栈架构调整。
>
> **工时**:~5-7 天(代码) + infra 配套(Kafka/S3,~1-2 天 SRE)
>
> **范围**:gateway 仓 + infra(Kafka topic / S3 bucket lifecycle)。隐私脱敏规则不在本范围。

---

## 1. 背景与定位变更

### 1.1 现状定位(2026-05-21 child-spec)

raw body 当前定位「数据出口」,**显式不是**:
- ❌ 客户争议回溯
- ❌ 合规审计
- ❌ 协议适配排障

设计假设:**best-effort,丢就丢**。采样率 ≤ 0.1%(master §9.6.6)。

### 1.2 新定位

100% 全量 = raw body 升级为**完整的请求/响应内容记录**,服务以下用例:

| 用例 | 频率 | 对 raw body 依赖度 |
|---|---|---|
| 客户报内容问题(响应不对/截断/空) | 中 | 高 — 唯一可信复现源 |
| 内部审计 / 合规追溯 | 低 | 高 — 法务要求完整 |
| 计费争议(token 数对账) | 中 | 中 — 配合 UsageEvent |
| 安全取证(prompt injection 回查) | 低 | 高 — 内容可 grep |
| SDK 兼容性排错 | 低 | 高 — 看实际 wire bytes |
| 流式性能排查(per-frame timing) | 低 | 中 — 仅特定场景 |

"100% 全量"不等于"durable 保证 0 丢失"。架构目标是 **drop rate < 0.01%**(每秒最多丢一条),通过容量 + 兜底机制达到。仍可能在极端 burst 下丢失,但**不应在正常稳态下持续 drop**。

### 1.3 不变更的约束

- raw body 仍走独立 Kafka topic(`gateway.raw_body_events`),不混入 RequestEvent
- 仍通过 `RequestEvent.raw_body_refs[]` 双向关联
- inline ≤ 阈值 / external 走 S3 的二档存储模型不变
- master design §9.6.5 ring buffer 满优先 drop 的优先级**保留**(billing > audit > raw body),但容量大幅扩张让 drop 不再常态化

---

## 2. 现状代码不支撑的卡点(已确认)

详见上轮评估,简要列举:

| 卡点 | 文件:行 | 影响 |
|---|---|---|
| Buffer 容量四 channel 共享 | `emitter.go:218-224` | 1 秒过满 |
| RawBody worker 默认 1 | `emitter.go:209-212` | 出速 ~5-20/s vs 入速 30K/s |
| scrub/sha256/base64 跑在请求 goroutine | `raw_body_capture.go:159` | hot path 抢 ~1 核 CPU |
| inline 阈值 256KB | `raw_body_capture.go:15` | Kafka broker 流量直接对应 raw body 流量 |
| RawBody 无 overflow 队列 | `emitter.go:133-135` | primary 满即 drop,无第二层兜底 |
| SSE per-frame 同步 emit | `sse_transport.go:385` | 每帧 emit 走完全流程才返回 |

---

## 3. 目标架构

### 3.1 四个核心改造(Move)

```
Move 1 — RawBody 从 BufferedEmitter 拆出独立子系统
Move 2 — Hot path 与处理路径严格分离(enqueue only / 后台处理)
Move 3 — SSE 默认 Hybrid 模式(aggregate + 失败展 per-frame)
Move 4 — Inline 阈值降到 4KB,external 成为默认存储路径
```

### 3.2 数据流(改造后)

```
┌─────────────────────────────────────────────────────────────────┐
│              REQUEST HANDLER (hot path,SLO < 1ms)                │
│                                                                  │
│  非 SSE:                                                         │
│    rc.RawBody         → enqueueRawCapture(client_req)           │
│    upstream req body  → enqueueRawCapture(upstream_req)         │
│    upstream resp body → enqueueRawCapture(upstream_resp)        │
│    filtered resp body → enqueueRawCapture(client_resp)          │
│                                                                  │
│  SSE:                                                            │
│    rc.RawBody         → enqueueRawCapture(client_req)           │
│    upstream req body  → enqueueRawCapture(upstream_req)         │
│    per frame          → rc.SSECapture.Append(payload)           │  ← 无 emit
│    stream end         → 按 failure 状态分支:                     │
│      normal end:        enqueueRawCapture(stream_aggregate)     │  ← 1 event
│      failure end:       enqueueRawCapture(stream_aggregate)     │
│                         + N × enqueueRawCapture(frame_ref)      │  ← N events,共享 aggregate URI
│                                                                  │
│           ↓ non-blocking select 带 1ms 短阻塞                   │
└───────────┼─────────────────────────────────────────────────────┘
            │
   ingestCh (cap 200K, dedicated to raw body)
            │
            ↓
┌─────────────────────────────────────────────────────────────────┐
│         RawBodyEmitter (独立子系统,与 BufferedEmitter 平级)       │
│                                                                  │
│  processPool (workers=16,可配):                                  │
│    ├─ scrubRawBody(payload)        # 脱敏 regex                  │
│    ├─ sha256.Sum256                # 完整性                       │
│    ├─ if size <= 4KB:                                            │
│    │    payload_inline = base64                                  │
│    │  else:                                                      │
│    │    submit uploadPool → S3 PUT → fill payload_uri           │
│    └─ build RawBodyEvent → kafkaSink                             │
│                                                                  │
│  uploadPool (workers=32,可配):                                   │
│    └─ rawBodyStore.PutRawBody → URI                              │
│                                                                  │
│  kafkaSink:                                                      │
│    ├─ 独立 KafkaWriter (raw_body topic)                          │
│    └─ Kafka 失败 → outbox(PG) → drop with metric                 │
└─────────────────────────────────────────────────────────────────┘
```

### 3.3 与 BufferedEmitter 的边界

```go
// 现有 EventEmitter 接口保留
type EventEmitter interface {
    EmitUsage(*model.UsageEvent)
    EmitOps(*model.OpsEvent)
}

// raw body capture 不再走 EventEmitter,改走专属注入
type RawBodyCapturer interface {
    Capture(pending *rawBodyPending)
    Close() error
}

// handler 注入两个对象,而不是一个混合 Emitter
type Dispatcher struct {
    emitter    EventEmitter      // usage/request/ops
    rawCapture RawBodyCapturer   // raw body 独立路径
    ...
}
```

旧的 `EmitClientRequestRawBody / EmitUpstreamRequestRawBody / ...` 公共函数保留,内部改为构造 `rawBodyPending` 后调用 `RawBodyCapturer.Capture()`。**调用方零改动**。

---

## 4. SSE Hybrid 模式详细设计

### 4.1 三态行为

| 状态 | 触发条件 | emit 行为 |
|---|---|---|
| normal | `StreamEndReason == StreamEndNormal && StatusCode < 400 && DisconnectStage == ""` | 1 个 aggregate event(payload = 所有帧拼接) |
| failure | 任一为真:`StatusCode >= 400` / `DisconnectStage != ""` / `StreamEndReason != Normal` | 1 个 aggregate event + N 个 frame_ref event |
| debug | env knob 或 trace_id hook 触发 | aggregate + N frame_ref(同 failure) |

### 4.2 rc 上的捕获结构

```go
// 加在 RequestContext
SSECapture *sseCapture  // 仅 SSE 路径分配,非 SSE 为 nil

type sseCapture struct {
    aggregatedBuf bytes.Buffer    // 所有帧 payload 拼接,1 份不复制
    frameMeta     []sseFrameMeta  // 每帧 metadata,无 payload 复制
    truncated     bool            // 超 max_bytes 即停止 append
    maxBytes      int             // 默认 10MB
}

type sseFrameMeta struct {
    Seq        int64
    OffsetByte int   // 在 aggregatedBuf 里的起始偏移
    SizeBytes  int
    CapturedNs int64
    IsFinal    bool
}
```

**内存预算**:500 帧 × `sseFrameMeta(40B)` = 20KB / 请求。payload 一份,~SSE 流体大小。

### 4.3 失败展开的 wire 模型

**aggregate event** 走 S3:
```json
{
  "capture_kind": "upstream_response",
  "payload_storage": "external",
  "payload_uri": "s3://bucket/2026/05/25/<request_id>/upstream_response_aggregate.bin",
  "payload_size_bytes": 250000,
  "frame_count": 500,
  "stream_end_reason": "provider_error",
  ...
}
```

**N 个 frame_ref event**(同一 request,IsFinal=true 在最后一条):
```json
{
  "capture_kind": "upstream_response",
  "payload_storage": "external_ref",            ← 新枚举值
  "payload_uri": "s3://bucket/.../aggregate.bin",
  "payload_byte_offset": 12345,                 ← 新字段
  "payload_byte_length": 234,                   ← 新字段
  "frame_seq": 42,
  "captured_at": <ns>,
  ...
}
```

**关键**:N 条 frame_ref **不重复存 payload**,通过 `(uri, offset, length)` 引用 aggregate 对象内容。consumer 想看具体某帧 → S3 `GetObject` 带 Range header。

S3 PUT 次数:**每流 1 次**(aggregate),frame_ref 只是 Kafka 消息,无额外 PUT。

### 4.4 配置项

```yaml
events:
  raw_body_sse_mode: hybrid              # hybrid(默认) | aggregate | per_frame
  raw_body_sse_max_bytes: 10485760       # 10MB rc 累积上限
  raw_body_sse_debug_sample_rate: 0.0    # 0.0-1.0,触发 frame_ref 抽样,默认关
```

`per_frame` 仅作为兼容选项保留,允许回退到当前行为;默认 `hybrid`。

---

## 5. 数据结构变更清单

### 5.1 新增

| 路径 | 类型/字段 | 用途 |
|---|---|---|
| `internal/observe/raw_body_emitter.go` | `RawBodyEmitter` struct | 独立子系统 |
| `internal/observe/raw_body_pending.go` | `rawBodyPending` struct | hot path 入队载荷 |
| `internal/model/request_context.go` | `RequestContext.SSECapture *sseCapture` | SSE 帧累积 |
| `internal/upstream/sse_capture.go` | `sseCapture` / `sseFrameMeta` | SSE 累积器实现 |
| `internal/model/raw_body_event.go` | `RawBodyStorageExternalRef = "external_ref"` | 新枚举值 |
| `internal/model/raw_body_event.go` | `PayloadByteOffset int64` `PayloadByteLength int64` | frame_ref 字段 |
| `internal/observe/raw_body_metrics.go` | Prometheus counters/gauges | 监控 |

### 5.2 修改

| 路径 | 变更 |
|---|---|
| `internal/observe/emitter.go` | BufferedEmitter 移除 `rawBodyCh / drainRawBody / rawBodyWorkers` |
| `internal/observe/raw_body_capture.go` | 公共 `Emit*RawBody` 函数改为构造 pending 后调 `RawBodyCapturer.Capture()` |
| `internal/upstream/sse_transport.go` | per-frame `EmitFrameRawBody` 替换为 `rc.SSECapture.Append()`;stream end 后判 failure 状态决定 emit 模式 |
| `internal/upstream/transport.go` | 注入 `RawBodyCapturer` 替代部分 emitter 用法 |
| `internal/response/responder.go` | 同上 |
| `internal/ingress/server.go` | 同上 |
| `internal/dispatch/dispatch.go` | Dispatcher 持有 `RawBodyCapturer` |
| `cmd/gateway/wire_observe.go` | 装配独立 `RawBodyEmitter`,注入 |
| `internal/infra/config.go` | 新增 `events.raw_body_*` 配置项 |
| `config/gateway.yaml` | 默认值 |

### 5.3 兼容性

- `RawBodyEvent` schema **仅新增字段**(`payload_byte_offset` / `payload_byte_length`,omitempty;`payload_storage` 加 `external_ref` 枚举值)
- 旧 consumer 收到 `external_ref` storage 不识别 → 应当 fallback 到把它当 `external` 但不读 payload —— **需要 master design §13.3 兼容动作矩阵确认**
- inline 阈值变化对 consumer 不可见(它本来就要支持 inline / external 二态)

---

## 6. 实现拆解(PR 划分)

按依赖与可独立验证拆 5 个 PR:

### PR-1:`RawBodyEmitter` 独立 + hot path off-load
- 范围:Move 1 + Move 2
- 文件:`raw_body_emitter.go`(新) + `raw_body_pending.go`(新) + `raw_body_capture.go`(改) + `emitter.go`(改) + `wire_observe.go`(改) + 注入点改造
- 测试:
  - `raw_body_emitter_test.go`:process worker 行为 / 队列满 / shutdown drain
  - `raw_body_hot_path_test.go`:capture 单次延迟 < 1ms(benchmark)
- 范围内不引入新 schema 字段;仅是架构重构
- **可独立 ship,行为等价于现状**(只是更快、容量更大)

### PR-2:SSE Hybrid 模式
- 范围:Move 3
- 文件:`request_context.go`(加 SSECapture) + `sse_capture.go`(新) + `sse_transport.go`(改) + `raw_body_event.go`(加枚举/字段) + `raw_body_capture.go`(加 EmitStreamAggregated / EmitStreamFailureFrames)
- 测试:
  - `sse_capture_test.go`:Append / max_bytes 截断 / frame meta 正确性
  - e2e `raw_body_sse_hybrid_e2e_test.go`:normal end / disconnect / status>=400 三态
- **依赖 PR-1**(走新 RawBodyCapturer 路径)
- consumer 侧:需要 `external_ref` 解读能力 → 跨仓事项,见 §10

### PR-3:Inline 阈值降低
- 范围:Move 4
- 文件:`raw_body_capture.go`(阈值常量改 env knob) + `config.go` + `gateway.yaml`
- 测试:边界值单元测试
- **独立小 PR**,可单独 ship

### PR-4:Prometheus per-kind metrics
- 范围:监控基础设施
- 文件:`raw_body_metrics.go`(新) + 各 emit/process/upload 点埋点 + `cmd/gateway/wire_observe.go`
- 测试:metric 计数正确性单元测试
- **可与 PR-1 并行**

### PR-5:yaml 默认翻 true + runbook
- 范围:配置 + 文档,**无代码改动**
- 文件:`config/gateway.yaml`(默认 true) + `docs/2026-05-25-rawbody-100pct-rollout-runbook.md`(新)
- **依赖 PR-1~PR-4 全部 ship + infra 配套就绪**

---

## 7. 测试策略

### 7.1 单元(必)

- `raw_body_emitter_test.go`:容量 / shutdown / worker scale
- `sse_capture_test.go`:Append / 上限 / frame meta
- `raw_body_hot_path_test.go`:benchmark 单次 capture < 1ms p99
- `raw_body_inline_threshold_test.go`:边界

### 7.2 集成(必)

- `internal/e2e/raw_body_sse_aggregate_e2e_test.go`:正常 SSE 流 → 1 个 aggregate event
- `internal/e2e/raw_body_sse_failure_frames_e2e_test.go`:disconnect / 5xx → aggregate + N frame_ref
- `internal/e2e/raw_body_high_volume_e2e_test.go`:发 1000 并发请求,验证 drop rate < 0.01%(用 mock kafka)

### 7.3 性能(必)

- benchmark:hot path enqueue p99 < 1ms
- 压测:30K events/s 入,worker pool 出速跟得上 ≥ 20s

### 7.4 规模与混沌(建议)

- chaos:S3 PUT 注入 1s 延迟,upload queue 不应反压回 hot path
- chaos:Kafka writer 注入失败,raw body fallback 到 outbox 但不影响其他事件

---

## 8. 灰度与回滚

### 8.1 灰度路径

```
1. PR-1~PR-4 上线,raw_body_capture_enabled 仍默认 false  ← 现状不变
2. dev/staging 翻 true,跑 24h smoke,看 metrics
3. prod 灰度 1 个 node 翻 true,观察 drop rate / TTFB / Kafka 流量
4. 扩展到 25% / 50% / 100% node
5. PR-5 上线把 yaml 默认翻 true
```

### 8.2 回滚

任一异常都可立即回滚:

```bash
# 即时关闭(不需要重启):
kubectl set env deploy/gateway GATEWAY_RAW_BODY_CAPTURE_ENABLED=false

# 或回滚 image 到 PR-1 之前(架构改动不影响其他路径)
```

回滚后 raw body 通道 0 流量,billing/audit/RequestEvent 不受影响。

### 8.3 紧急熔断

config hot reload 增加 `events.raw_body_emergency_disable: true` knob,运维一次性配置变更即关。

---

## 9. 配置默认值(对照表)

| 配置 | 现在 | 改造后默认 | 备注 |
|---|---|---|---|
| `events.raw_body_event_enabled` | false | **true(灰度后)** | 主开关 |
| `events.raw_body_capture_enabled` | false | **true(灰度后)** | 采集开关 |
| `events.raw_body_capacity` | 共享 10K | **200000** | 独立容量 |
| `events.raw_body_process_workers` | 1 | **16** | 处理并发 |
| `events.raw_body_upload_workers` | 与 process 合并 | **32** | S3 PUT 并发 |
| `events.raw_body_inline_bytes` | 256KB | **4096** | inline 阈值 |
| `events.raw_body_sse_mode` | 仅 per-frame | **hybrid** | 新枚举 |
| `events.raw_body_sse_max_bytes` | 无 | **10485760** | rc 累积上限 |
| `events.raw_body_sse_debug_sample_rate` | 无 | **0.0** | 默认关 |
| `events.raw_body_hot_path_timeout_ms` | 0 | **1** | 短阻塞防 burst drop |

---

## 10. 范围外(本次不做)

| 项 | 谁负责 | 不做的理由 |
|---|---|---|
| Kafka topic partition 扩到 16-32 | SRE / infra repo | 不在 gateway 代码 |
| Kafka `max.message.bytes` 配置 | SRE | 同上 |
| S3 bucket lifecycle 7 天 | SRE | 同上 |
| Prometheus 告警规则 | SRE | gateway 出 metrics,SRE 写告警 |
| PII / prompt 内容脱敏规则 | 法务 + 产品 | 政策决定,代码层不能假设规则 |
| GDPR 删除请求级联到 raw body 存储 | 数据治理团队 | 跨系统流程 |
| Consumer 侧 `external_ref` 解析 | 消费方 | 跨仓 schema 变更,见 master design §13.3 |
| raw body 内容搜索 / 索引 | 数据团队 | 不是 gateway 职责 |

---

## 11. 风险评估

| 风险 | 影响 | 缓解 |
|---|---|---|
| 改造引入新 bug 影响 billing/audit 路径 | 高 | RawBodyEmitter 完全独立,改造时其他路径零变更 + e2e 全跑 |
| SSE accumulator OOM | 中 | 10MB rc 上限 + truncate 标记,有上限保护 |
| frame_ref 引用 aggregate 失败(S3 上传未完成) | 中 | aggregate event 先 emit,frame_ref 在 aggregate URI 回填后才 emit(顺序保证) |
| consumer 不识别 `external_ref` | 中 | schema 加项前在 master design §13.3 走变更评审;旧 consumer 失败 fallback 为 external 不读 payload |
| Kafka 流量翻倍 | 中 | inline 阈值降到 4KB + SSE aggregate 让 Kafka 消息体稳定 ~1KB |
| S3 PUT 成本激增 | 低 | SSE 1 PUT/流,非 SSE 4 PUT/请求 → 100 QPS × 4 = 400 PUT/s = ~$170/月 |
| 翻 flag 后 TTFB 漂移 | 高 | hot path < 1ms benchmark + 灰度 1 node 先验证 |
| outbox 表压力 | 中 | raw body Kafka 失败才入 outbox,稳态应该 ~0 |

---

## 12. 验收标准

PR-1~PR-4 合并 + dev/staging 24h 跑通后:

- [ ] hot path enqueue p99 < 1ms(benchmark + 实测)
- [ ] 30K events/s 持续 60s,drop rate < 0.01%
- [ ] SSE normal 流 1 个 event,失败流 1 + N event
- [ ] aggregate 与 frame_ref offset/length 一致性 e2e 验证
- [ ] inline 4KB / external > 4KB 路径分别 e2e 验证
- [ ] Prometheus metrics 暴露完整(per-kind drop / buffer depth / process latency / upload latency)
- [ ] 紧急熔断 env / config 翻 false 立即停止 emit,其他路径不受影响
- [ ] `make test` 全绿 + `make lint` 0 warning + e2e 全绿

prod 灰度 100% 后追加:
- [ ] drop rate 持续观察 7 天 < 0.01%
- [ ] TTFB p99 与翻 flag 前相比漂移 < 5%
- [ ] Kafka broker 负载未告警

---

## 13. 推进顺序与 ETA

```
Day 1-2  PR-1  RawBodyEmitter 独立 + hot path off-load
Day 2-3  PR-2  SSE Hybrid 模式
Day 4    PR-3  inline 阈值
Day 4    PR-4  Prometheus metrics
Day 5    本地 + dev 联调
Day 5-7  staging smoke + prod 灰度准备
Day 7+   prod 灰度 → 全量(配合 SRE)
```

代码侧 ~5 天,加上联调和灰度共 ~7-10 天。

---

## 14. 开放问题

提交评审前需明确:

1. **SSE max_bytes 上限 10MB 是否合理?** 极端长流(如代码生成 200K tokens)按 5KB/帧 = 1MB,远低于 10MB;但图生成 / 多模态流可能更大。建议保留 10MB 默认 + env knob。

2. **`external_ref` 是否需要在 master design §13.3 走 schema RFC?** 建议:走轻量评审,因为它是 storage 枚举值扩展不是字段语义改变。

3. **outbox PG 表是否要给 raw body 单独 partition?** 当前 outbox 表所有事件混在一起,raw body 失败入 outbox 会增加压力。建议:监控 outbox 入速,如果稳态 > 100/s 再考虑拆 partition。

4. **是否引入 sampling header(`X-Gateway-Raw-Body-Mode: per_frame`)让特定请求强制 per_frame?** 用于客户报障时快速开启完整捕获。建议:**保留但默认禁用**,仅 admin Key 可触发。
