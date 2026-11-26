# 网关事件体系全景梳理（设计 / 实现 / 配置 / 对接）

> 状态：当前实现的快照 / reviewer 引用基线
> 日期：2026-05-24
> 范围：`internal/model/*event*.go` + `internal/observe/*.go` + `internal/dispatch/*.go`（事件发出点）+ `internal/ingress/server.go`（早失败发出点）+ `cmd/gateway/wire_observe.go`（startup wiring）+ `config/gateway.yaml` (events / kafka block)
>
> 配套文档：
> - `docs/2026-05-22-event-system-master-design.md` —— master design（设计意图与字段语义真值）
> - `docs/2026-05-21-raw-body-capture-design.md` —— RawBody 极简设计
> - `docs/2026-05-22-publisher-gateway-upgrade-compatibility-review.md` —— 与 publisher 的兼容兜底
>
> 本文不替代上述设计文档；它把"代码现状"摊开成可一眼把握的全景，便于交付前自检与第三方对接前对齐。

---

## 1. 设计层

### 1.1 事件分类（共 6 类，各自承担不同职责）

| 事件类别 | 语义 | 主要消费方 |
| --- | --- | --- |
| `UsageEvent` | 每请求 1 条，token-consumption 精确事实 | billing / 对账 |
| `ErrorEvent` | 失败专属，attribution slim 流 | alerting / SLO |
| `RequestEvent` | canonical 全事实总账本 | audit / 分析 / 推荐 |
| `ProcessEvent` | 多阶段 trace + 行为分析 | observability |
| `OpsEvent` | 基础设施 / 健康观察 | ops / 告警 |
| `RawBodyEvent` | 用户请求/响应原文采集 | 推荐 / 调用习惯分析 |

**核心设计原则**：事件只放**原始事实**，不放派生字段（总耗时 = end - start 这种能算出来的不写）。

### 1.2 Versioning（`event_type+version` 严格校验）

`internal/model/events.go:11-38` + `request_events.go` + `raw_body_event.go`：

| Event | Type | Version | 备注 |
|---|---|---|---|
| UsageEvent | `usage` | **v2** | 2026-05-21 BUG-16 收口 6 个 cache/reasoning/audio 字段成 `TokenExtras`，未做 dual-write，MAJOR |
| ErrorEvent | `error` | v1 | 未发生 wire-breaking 变更 |
| ProcessEvent | `process` | v1 | 同上 |
| RequestEvent | `request` | v1 | 见 `request_events.go` |
| OpsEvent | `ops` | v1 | 同上 |
| RawBodyEvent | `raw_body` | v1 | 见 `raw_body_event.go` |

**Versioning 规则**（与 `docs/event-schema-evolution.md` 同步）：
- MINOR：加字段（omitempty）/ 加 map key / canonical → map 迁移（必经 dual-write 一个 MINOR）
- MAJOR：删 canonical 字段 / 类型变更 / 语义变更

### 1.3 事件分层与单一发射点（避免双发）

```
请求生命周期终点：
    Dispatch.postProcess (主链路完成)
            或
    Ingress.Server.emitRequestEnd (前置 reject 早失败)
            │
            ▼
    observe.EmitTerminalFacts(emitter, rc, quotaSettlement)   ← 单一出口
            │
            ├── 1. RequestEvent   (恒发，含 success 和 failure)
            ├── 2. UsageEvent     (有 token-fact 就发，含 SSE 中断也补 estimated)
            └── 3. ErrorEvent     (only failure)
```

**幂等保证**：`rc.RequestEventEmitted` flag 锁住（`terminal_emit.go:29`），无论多少 defer 路径都只发一次。

`ProcessEvent` / `OpsEvent` / `RawBodyEvent` 是**独立时序**的事件，不走 EmitTerminalFacts，由各阶段触发点散发：
- ProcessEvent：每阶段决策 / 每次 attempt / request_start / request_end
- OpsEvent：runtime（健康降级、operation_mode 切换、PoolKey CB）
- RawBodyEvent：四个采集点（client_request / upstream_request / upstream_response / client_response）

---

## 2. 实现层

### 2.1 接口层级（type-assertion 扩展模式）

```go
// internal/observe/emitter.go
type EventEmitter interface {       // 三大基础事件 — 任何 sink 都必须实现
    EmitUsage(*model.UsageEvent)
    EmitError(*model.ErrorEvent)
    EmitProcess(*model.ProcessEvent)
}

// internal/observe/event_helpers.go — 扩展接口（按 sink 能力可选）
type RequestEventEmitter interface { EmitRequest(*model.RequestEvent) }
type OpsEventEmitter     interface { EmitOps(*model.OpsEvent) }
type RawBodyEventEmitter interface { EmitRawBody(*model.RawBodyEvent) }
```

**设计含义**：基础 sink（如 metrics-only）只需实现 3 方法；高级 sink（Kafka）实现全部 6 方法。Helper `EmitRequestEvent / EmitOpsEvent / EmitRawBodyEvent` 通过 type-assertion 自动 fallback，扩展 sink 不需要改造现有 sink。

### 2.2 Sink 链 stacking（装饰器模式）

```
                            Capture site (sync, request goroutine)
                                        │
                                        ▼
                       BufferedEmitter (ring buffer + drain goroutines)
                                        │  ← 异步边界
                                        ▼
        ┌──────────────────────────────────────────────────────────┐
        │  inner EventEmitter (可叠加多层装饰器):                    │
        │                                                            │
        │    MultiEventEmitter      ── 扇出到多 sink                  │
        │    SamplingEventEmitter   ── 按比例采样（errors 不采样）   │
        │    FilterEmitter          ── 按条件过滤                    │
        │    KafkaEmitter           ── 真实 sink (生产)              │
        │    RedisStreamEmitter     ── 真实 sink (本地 dev)          │
        │    LogEmitter             ── 兜底 sink                     │
        └──────────────────────────────────────────────────────────┘
```

**关键文件**：

| 文件 | 职责 |
|---|---|
| `emitter.go` | BufferedEmitter（ring + drain goroutines + 二级 overflow） |
| `multi_emitter.go` | Fan-out 扇出 |
| `sample_emitter.go` | 采样（errors 永不采样） |
| `filter_emitter.go` | 条件过滤 |
| `kafka_emitter.go` | Kafka 真实 sink + L2 outbox 兜底 |
| `redis_stream_emitter.go` | Redis Streams sink (XADD MAXLEN ~) |
| `kafka_replayer.go` | 从 L2 outbox 重投失败事件 |

### 2.3 BufferedEmitter 内部结构（核心异步引擎）

```
EmitUsage/Error/Process/Request/Ops/RawBody  (capture site)
         │
         ▼ 非阻塞 select(<- ch, default: drop+counter)
┌────────────────────────────────────────────────┐
│  usageCh, errorCh, processCh, requestCh,        │
│  opsCh, rawBodyCh  (各自 ring buffer)            │
│                                                  │
│  + 二级 overflow:                                │
│  usageOverflowCh, errorOverflowCh,               │
│  requestOverflowCh (billing-critical 不丢)      │
└────────────────────────────────────────────────┘
         │
         ▼ N 个 drain goroutines (各类别独立 worker)
┌────────────────────────────────────────────────┐
│  drainUsage      → inner.EmitUsage              │
│  drainErrors     → inner.EmitError              │
│  drainProcess    → policy.ShouldEmit + inner    │
│  drainRequests   → inner.EmitRequest            │
│  drainOps        → inner.EmitOps                │
│  drainRawBody    → store.PutRawBody (S3/file)   │
│                  ↓ 完成上传后                    │
│                    inner.EmitRawBody (Kafka)    │
└────────────────────────────────────────────────┘
```

**RawBody 例外**：`drainRawBody` 多 worker，每个 worker 先 `PutRawBody` 上传外部存储拿到真实 URI，再转发到 Kafka。其他事件类别都是 1 个 drain。

**背压策略**：

| 事件类别 | 主 ring 满时行为 |
|---|---|
| usage / error / request | 二级 overflow ring → 仍满 → 同步写（billing-critical 不丢） |
| process / ops / raw_body | 满即 drop + counter（throttled warn，每 1000 条一次） |

### 2.4 L2 outbox 兜底（PG → publisher worker 重投）

`KafkaEmitter` 写失败时（`kafka_emitter.go:287` `escalate`）：

```
WriteMessages 失败 → outbox.RecordKafkaSend("fail") →
  if fallback != nil:
    fallback.Insert(ctx, kind, requestID, payload)
        ↓
    PG table publisher_outbox (eventually consistent)
        ↓
    publisher async worker → 重投 Kafka
  else:
    drop + WARN (生产必须配 outbox)
```

只有 usage / error / request / ops / process / raw_body 这 6 类**有独立的 KindXxx 标识**（`internal/outbox/writer.go:25-30`），按 kind 分别 outbox。

### 2.5 ProcessEvent 采样策略（policy gate）

`process_event_policy.go:34` `ShouldEmit`：

```
critical priority      → 永远发
tenant 在 FullDetailTenants 白名单 → 永远发（debug 模式）
request_start / request_end          → 永远发（core 骨架）
stage_decision:
  result == reject/fallback         → 永远发（异常路径）
  否则                                → SuccessStageSamplePct%(默认 10%)
attempt_event:
  status == failure                  → 永远发
  attributes.fallback_reason 非空    → 永远发
  否则                                → SuccessAttemptSamplePct%(默认 5%)
```

成功流量被高比例采样掉，failure / decision-reject 全量留底。

### 2.6 RawBody 异步上传与 Kafka 发布顺序（2026-05-24 重构）

要害：Kafka 里任何 `PayloadStorage=external` 的事件都带可访问 URI（或 `failed:...` 明示出错），**消费方永不 404 也不读到孤儿对象**。

```
请求 handler goroutine（永远不碰 S3/网络）:
  buildRawBodyEvent:
    ≤256KB → PayloadInline = base64(scrubbed)
    >256KB → PendingPayload = scrubbed bytes（json:"-"），PayloadURI 留空
  EmitRawBodyEvent → BufferedEmitter.rawBodyCh (非阻塞)

drainRawBody worker pool (N=4 默认 for S3，1 for file):
  for event := range rawBodyCh:
      if event.PendingPayload != nil:
          uri, err := store.PutRawBody(ctx, event, payload)
          if err: event.PayloadURI = "failed:" + err.Error()
          else  : event.PayloadURI = uri
          event.PendingPayload = nil
      target.EmitRawBody(event) → Kafka         ← URI 此时一定对应真实对象
```

**外部存储选择策略**（`buildRawBodyStore` in `wire_observe.go`）：

```
events.raw_body_external_s3.bucket 非空 → S3RawBodyStore
否则 events.raw_body_external_dir 非空  → FileRawBodyStore
否则 RawBodyStore = nil                   → event.PayloadURI = "failed:external_storage_unwired"
```

**敏感数据脱敏**：在 `buildRawBodyEvent` 阶段同步完成（`raw_body_capture.go:204-225`），扫 4 类正则：
- `bearer <token>`
- JSON 里的 `api_key` / `access_token` / `refresh_token` / `id_token` / `authorization`
- query string 的 `api_key=` / `access_token=` / `refresh_token=`

脱敏后 `scrub_summary` 记录每类命中次数。敏感 header（`Authorization` / `X-Api-Key` / `Cookie` 等）整段不入 event。

---

## 3. 配置层

### 3.1 顶层 yaml block（`config/gateway.yaml:56-104`）

```yaml
events:
  backend: kafka                       # kafka | redis_streams
  streams_max_len: 10000               # Redis Streams MAXLEN
  raw_body_capture_enabled: false      # 默认关，含用户内容
  raw_body_external_dir: ""            # 本地 file store 路径
  raw_body_external_s3:                # S3 优先级 > file
    bucket: ""
    region: ""
    prefix: ""
    sse_mode: ""                       # "" | "AES256" | "aws:kms"
    kms_key_id: ""
  raw_body_drain:
    workers: 0                         # 0 ⇒ 1 (file) / 4 (S3)
    put_timeout_ms: 0                  # 0 ⇒ unbounded; 推荐 S3=5000

kafka:
  mode: "${KAFKA_MODE}"                # plaintext | secure
  brokers: "${KAFKA_BROKERS}"
  usage_topic:   "gateway.usage_events"
  error_topic:   "gateway.error_events"
  process_topic: "gateway.process_events"
  request_topic: "gateway.request_events"
  ops_topic:     "gateway.ops_events"
  raw_body_topic: "gw.raw_body"        # 注意命名约定：业务事件 gateway.*；大对象旁路 gw.*
  batch_size: 100
  batch_ms: 10
  async: false                         # billing 要求 ack=all sync delivery
```

### 3.2 环境变量覆盖

| 变量 | 作用 |
|---|---|
| `KAFKA_BROKERS` / `KAFKA_MODE` | kafka 接入 |
| `KAFKA_{USAGE,ERROR,PROCESS,REQUEST,OPS,RAW_BODY}_TOPIC` | per-event topic 覆盖 |
| `GATEWAY_EVENT_BACKEND` | `kafka` / `redis_streams` |
| `GATEWAY_RAW_BODY_CAPTURE_ENABLED` | true/1/yes 开 raw body 采集 |
| `GATEWAY_RAW_BODY_EXTERNAL_DIR` | 本地 file store 路径 |
| `GATEWAY_RAW_BODY_S3_{BUCKET,REGION,PREFIX,SSE_MODE,KMS_KEY_ID}` | S3 后端 |
| `GATEWAY_SUCCESS_ATTEMPT_SAMPLE_PCT` / `GATEWAY_SUCCESS_STAGE_SAMPLE_PCT` | ProcessEvent 采样比例 |
| `GATEWAY_FULL_DETAIL_TENANTS` | 逗号分隔的 tenant 白名单（全采样） |

### 3.3 后端 backend 选择树（`wire_observe.go:67-187`）

```
events.backend == "redis_streams":
    if redis 非 nil:
        inner = RedisStreamEmitter      ← 本地 dev / MVP
    else:
        WARN, inner = LogEmitter        ← 兜底
    early return (不连 Kafka)

否则按 kafka.brokers 决定：
    brokers 非空:
        TCP 5s probe → 不可达 fatal
        inner = KafkaEmitter (+ L2 outbox fallback)
    brokers 空:
        INFO "kafka not configured", inner = LogEmitter
```

---

## 4. 对接层（上下游集成）

### 4.1 上游：网关内部产事件的 11 个调用点

| 调用点 | 触发事件 | 时机 |
|---|---|---|
| `terminal_emit.go::EmitTerminalFacts` | RequestEvent + UsageEvent + ErrorEvent | 请求生命周期终点 |
| `dispatch.postProcess` | 调 EmitTerminalFacts | 主链路完成 |
| `ingress.Server.emitRequestEnd` | 调 EmitTerminalFacts | 早失败（auth reject / 前置 5xx） |
| `routing.DecisionAuditRCEmitter` | ProcessEvent (stage_decision) | 每个路由决策点 |
| `runtime.AuthHealth` | ErrorEvent (key_health degraded/recovered) | PoolKey 401 阈值跨越 |
| `runtime.KillSwitch` | OpsEvent (operation_mode_change) | 网关进入 degraded/disaster |
| `configsync.kms_retry` | OpsEvent (kms_decrypt_retry) | KMS 解密重试 |
| `chaos.emitter_backpressure_test` | drop 计数测试 | chaos 测试 |
| 四个 raw body 采集点 (capture / transport / sse_transport / responder) | RawBodyEvent | client_request / upstream_request / upstream_response / client_response |

### 4.2 下游：消费方契约

每个事件 type+version 是消费方的**严格校验键**。Schema 锚点：

| Event | JSON Schema | Kafka Topic | Redis Stream |
|---|---|---|---|
| UsageEvent | `internal/observe/contracts/usage_event.schema.json` | `gateway.usage_events` | 同名 |
| ErrorEvent | `internal/observe/contracts/error_event.schema.json` | `gateway.error_events` | 同名 |
| ProcessEvent | `internal/observe/contracts/process_event.schema.json` | `gateway.process_events` | 同名 |
| RequestEvent | `internal/observe/contracts/request_event.schema.json` | `gateway.request_events` | 同名 |
| OpsEvent | `internal/observe/contracts/ops_event.schema.json` | `gateway.ops_events` | 同名 |
| RawBodyEvent | `internal/observe/contracts/raw_body_event.schema.json` | `gw.raw_body` | 同名 |

**主要消费方**：
- **publisher / billing** — `gateway.usage_events`（精确结算）+ `gateway.request_events`（对账兜底）
- **publisher / outbox worker** — 从 `publisher_outbox` 表重投失败事件
- **control-server** — `gatewayevents.RedisStreamConsumer` / `KafkaConsumer`，支撑分析 / 实时 KPI
- **告警系统** — `gateway.error_events` + `gateway.ops_events`
- **推荐分析** — `gw.raw_body` + `gateway.request_events` 联合消费（raw_body_uri 在 request event 里有 ref）

### 4.3 Kafka 消息 partition key 策略

`kafka_emitter.go:139` `partitionAttr`（默认 `tenant_id`）：
- 同一 tenant 的所有 event 进同一 partition
- 保证 per-tenant **顺序消费**（关键 — billing 对账要看请求时序）
- `partitionAttr` 可热更新（PlatformConfig）

### 4.4 Disclosure 模式对事件的影响

`disclosure_policy_mode` 控制**对外响应**透露什么（provider 名 / 模型名 / 错误细节）；**对内事件不受影响**——事件永远是 transparent，把所有事实写入。Disclosure 仅作用于 `internal/response/responder.go` 写响应头/响应体那一步。

---

## 5. 当前体系的弱点 / 待改进项

### 5.1 已确认的强项
- ✅ 单一终点 `EmitTerminalFacts` + 幂等保证，杜绝双发
- ✅ Type+version 严格校验，杜绝 schema 漂移静默通过
- ✅ BufferedEmitter 二级 overflow + L2 outbox，billing-critical 不丢
- ✅ RawBody drain 异步上传 + Kafka 在 URI 实在后才发，杜绝孤儿引用
- ✅ Disclosure 隔离对内/对外，事件永远是 transparent

### 5.2 弱点 / 缺口

| 缺口 | 影响 | 建议 |
|---|---|---|
| 没有事件 schema 版本协商（消费方拿到 v2 但只能 decode v1 时无降级路径） | 升级断流 | 加 `min_supported_version` header 或 dual-publish 一个 MINOR |
| L2 outbox 只覆盖 Kafka 失败、不覆盖 BufferedEmitter ring overflow drop | usage chan 满时事件丢，L2 看不到 | overflow secondary chan 已兜底 usage/error/request；只剩 process/ops/raw_body 不进 L2（设计取舍，但要明示） |
| RawBody 队列丢和 S3 失败语义不同（chan 丢 = 全无；S3 失败 = `failed:` URI 仍发到 Kafka） | 消费方需要差异化处理 | 设计 §3.3 已声明，可容忍 |
| 没有 cross-event 关联 ID（同一请求的 5 类事件靠 `request_id` join，但 raw_body 是 4 段，每段 `event_id` 不同） | 消费方拼接成本 | 已在 `RawBodyRef` 里 ref 解决，但需要在文档明示 |
| ProcessEvent 采样落到 `hash(request_id) % 100`，非加权 | 高 QPS tenant 被掩盖 | 已有 `FullDetailTenants` 白名单兜底，但缺业务维度（如按 model 采样） |
| Schema 演进规则只在代码注释里（`events.go:21`），缺独立文档 | 新人易忽略 | `docs/event-schema-evolution.md` 是承诺但未独立产出 |
| `gw.raw_body` 命名分裂（其他都是 `gateway.*`） | ops 配置不一致 | 设计选择（业务事件 vs 大对象旁路），可文档化但不改 |

### 5.3 配置侧待规整

- 当前 `events.raw_body_*` 和 `kafka.raw_body_topic` 拆在两个 yaml block，命名分裂
- `events.backend` 和 `kafka.brokers` 之间的 fallback 逻辑全在 `wire_observe.go` 代码里，没有配置层明示
- `disclosure_policy_mode` 在 yaml 根但只影响 response，不影响 event — 容易让运维误以为可以"隐藏事件里的 provider 名"

---

## 6. 给消费方的最小对接 checklist

1. **确定 backend**：生产 Kafka / 本地 Redis Streams，订阅对应 topic / stream
2. **协议解析**：JSON Lines，每行单 event
3. **版本校验**：每条 event 取 `event_type` + `version`，匹配自己的 decoder；不匹配 → 直接进 dead-letter
4. **partition order**：按 `request_id`（usage/request/error）保序消费 — 同 request 的 4 类终点事件可能不在同 partition，需用 request_id 在 consumer 侧 join
5. **RawBody ref**：从 RequestEvent 的 `raw_body_refs` 拿 URI，按 `payload_storage` 判断 inline 还是 external，external 时 GET 容忍 404（设计 §3.3）
6. **失败兜底**：消费 lag 后从 `publisher_outbox` 表读 L2 重投流（publisher worker 已经在做）

---

## 附录 A. 文件位置 quick lookup

| 关注点 | 主文件 |
|---|---|
| Event struct 定义 | `internal/model/events.go`, `internal/model/request_events.go`, `internal/model/raw_body_event.go` |
| Emitter 接口与默认实现 | `internal/observe/emitter.go` |
| 接口扩展 / type-assertion helper | `internal/observe/event_helpers.go` |
| 单一终点发射 | `internal/observe/terminal_emit.go` |
| Event builders | `internal/observe/event_builders.go`, `internal/observe/request_event_builder.go`, `internal/observe/process_event_builder.go` |
| Kafka sink + L2 outbox | `internal/observe/kafka_emitter.go`, `internal/outbox/writer.go` |
| Redis Streams sink | `internal/observe/redis_stream_emitter.go` |
| 装饰器 sinks | `internal/observe/multi_emitter.go`, `internal/observe/sample_emitter.go`, `internal/observe/filter_emitter.go` |
| RawBody 采集 + 异步上传 | `internal/observe/raw_body_capture.go`, `internal/observe/raw_body_store.go`, `internal/observe/raw_body_store_s3.go` |
| ProcessEvent 采样策略 | `internal/observe/process_event_policy.go` |
| Startup wiring | `cmd/gateway/wire_observe.go` |
| Yaml 配置定义 | `internal/infra/config.go` (EventsConfig, KafkaConfig, RawBodyS3Config, RawBodyDrainConfig) |
| 默认 yaml | `config/gateway.yaml`, `config/gateway.local.yaml` |
| Schema contracts | `internal/observe/contracts/*.schema.json` |
