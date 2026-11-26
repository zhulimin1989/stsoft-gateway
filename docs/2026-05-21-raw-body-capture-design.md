# 网关 raw body capture 极简设计

> **状态(2026-05-22 更新)**:CHILD-SPEC,与 [master design](./2026-05-22-event-system-master-design.md) 对齐
>
> - **粒度决策(决策 1 折衷 C)**:非 SSE per-request 聚合 / SSE per-frame —— 详见 master §9.6.2
> - **字段命名决策(决策 2 折衷 C)**:master 风格(snake_case + 准语义)+ child 7 个消费方便利字段 —— `§3.1` struct 已对应改写
> - **Topic 名**:`gw.raw_body`(沿用本文 §13 运维约定,master 已对齐)
> - **§12 待决策**:仅运维 / 部署项(Kafka SDK / S3 凭据 / 灰度策略等 11 项)与 schema 无关,**不阻塞消费端开发**
>
> ✓ **字段名 ratchet 已完成(2026-05-22)**:§3.1 / §3.3 / §4 / §5 / §5.1 / §6 / §7 / §9 / §10 / §10.ter / §11 / §12 / §14 / §15 全部对齐 master snake_case 命名(`capture_kind` / `payload_storage` / `payload_inline` / `payload_uri` / `payload_sha256` / `payload_size_bytes` 等)。**仍可能有遗漏**(本文档 600+ 行),若实施时发现 `kind` / `storage` / `body_base64` 等旧字段名残留,以 §3.1 新 struct 为准并 grep 清理。
>
> **取代**:`docs/2026-05-19-content-audit-event-design.md`(OBSOLETE,已归档)
> **范围**:gateway data plane
> **工时**:~7 天
> **核心定位**:**不是审计系统**,是"原始 prompt/response 数据出口" — 让下游消费方做模型/provider 推荐分析

---

## 1. 背景与定位

### 1.1 用途

**采集用户请求和响应的原始内容,流式输出到下游**,用于:

- 用户偏好分析(用什么模型、什么参数、prompt 风格)
- 模型适配性分析(retry / fallback / 截断 / 中断信号)
- vision / RAG / tool call 场景识别
- 后续生成"用户应该用哪个模型 / provider"的推荐

**不是**:

- ❌ 客户争议回溯(没有 durable 保证,可丢)
- ❌ 合规审计(没有 retention / erasure / RBAC)
- ❌ 协议适配排障(dev/staging 回放就够)
- ❌ 审计系统(没有 manifest / chunk / 治理面)

### 1.2 跟 OBSOLETE 设计的区别

| 维度 | OBSOLETE 1346 行设计 | 极简方案 |
|---|---|---|
| 定位 | 审计系统 | 数据出口 |
| 持久化 | PG durable + Kafka + S3 三层 | Kafka + S3 二档,best-effort |
| 故障模式 | best_effort + required + grace buffer | 只有 best-effort,丢就丢 |
| 业务维度 | TenantConfig.AuditMode / SubjectLabels / RBAC | **完全没有** |
| Scrub | 10 endpoint per-route schema allowlist | Header denylist + Body secret regex |
| 配置 | 跨仓 RoutePolicy / TenantConfig / PlatformConfig | gateway.yaml 单文件 |
| 跨仓改动 | publisher + 上游管理面 lockstep | **只动 gateway 仓** |
| 工时 | ~5-6 个月 | ~7 天 |
| 与 capacity P0 关系 | 必须等 P0 ship 后 | **可并行做**(不抢 PG/Redis) |

---

## 2. 目标 / 不做

### 2.1 目标

- 采集 4 种 raw 字节流:`client_request` / `upstream_request` / `upstream_response` / `client_response`
- 元数据(身份 / 路由 / 错误 / 性能 / token)**复用现有** `RequestEvent` + `UsageEvent` + `ErrorEvent`,不重复
- 大 body(图 / PDF / RAG)走 S3,小 body 走 Kafka 不阻塞 topic
- 单仓 gateway 改完即可,**不要求 publisher 改 schema**
- 故障纯 best-effort,丢了就丢,加 metric 告警

### 2.2 明确不做

- ❌ PG 表(`gw_content_audit_manifest` / `chunk` / `delivery`)
- ❌ manifest + chunk 两级结构
- ❌ required 模式 / grace buffer
- ❌ 跨仓 schema 锁步
- ❌ TenantConfig.AuditMode / RoutePolicy.AuditMode / per-tenant 优先级
- ❌ SubjectLabels canonical projection
- ❌ retention / erasure / residency / KMS DEK / RBAC 治理面
- ❌ admindebug UI 查询接口 / RBAC 分层
- ❌ outbox 重试 / dead letter / replay
- ❌ `/v1/rerank` 覆盖。注:rerank ingress decoder 已经注册并跑通(走 OpenAI-compat 通用路径,不需要单独 transport 分支),Phase 1 不开是为了把 client_response 非流改造的辐射面控小;Phase 2 加 capture 是 yaml 一行开关。

---

## 3. 数据模型

### 3.1 `RawBodyEvent`(新建,2026-05-22 对齐 master 后的最终 schema)

`internal/model/raw_body_event.go`:

```go
type RawBodyEvent struct {
    // ── 事件标识 ─────────────────────────────────────
    EventID         string            `json:"event_id"`           // UUID v7,消费方去重锚点(决策 2 后新加)
    Version         string            `json:"version"`            // 当前 "v1",schema bump 走 master §13.3 兼容规则

    // ── 关联键 ──────────────────────────────────────
    RequestID       string            `json:"request_id"`         // 跨事件 join key
    AttemptIndex    int               `json:"attempt_index,omitempty"`  // upstream_* 类型时填,client_* 类型不填(用 (request_id, attempt_index) 二元组替代旧设计的 AttemptID UUID)
    CaptureKind     string            `json:"capture_kind"`       // client_request / upstream_request / upstream_response / client_response
    CapturedAt      int64             `json:"captured_at"`        // μs since epoch (旧 OccurredAt time.Time 改为 int64 μs,列索引友好)

    // ── payload 三档存储 ─────────────────────────────
    PayloadStorage   string           `json:"payload_storage"`    // inline / external
    PayloadInline    []byte           `json:"payload_inline,omitempty"`  // < 256 KB,JSON marshal 为 base64
    PayloadURI       string           `json:"payload_uri,omitempty"`     // external 模式,s3:// / gs:// 等
    PayloadSizeBytes int64            `json:"payload_size_bytes"`        // scrub 前原始 size
    PayloadSHA256    string           `json:"payload_sha256"`            // scrub 后内容 sha256
    Truncated        bool             `json:"truncated"`                  // size > 10 MB 截断标记
    ScrubSummary     map[string]int   `json:"scrub_summary"`              // {rule_name: hit_count}

    // ── SSE per-frame 字段 (决策 1 折衷 C) ────────────
    FrameSeq         int              `json:"frame_seq,omitempty"`        // SSE per-frame 才填,从 0 严格单调
    IsFinal          bool             `json:"is_final,omitempty"`         // SSE 末帧 = true / 中间帧 = false / 非 SSE 隐含 true
    StreamEndReason  string           `json:"stream_end_reason,omitempty"` // done / disconnect / timeout / error,只末帧填

    // ── 媒体 + 协议元数据 (§9.6.7.7.5 多媒体) ──────────
    MediaKind        string           `json:"media_kind,omitempty"`       // text / image / audio / video / mixed
    MediaParts       int              `json:"media_parts,omitempty"`      // multipart 部件数
    ContentType      string           `json:"content_type,omitempty"`
    ContentEncoding  string           `json:"content_encoding,omitempty"`
    Headers          map[string]string `json:"headers,omitempty"`         // 经 master §9.5.1 denylist 过滤

    // ── 消费方便利字段 (决策 2 折衷 C, RequestEvent mirror,避免 join) ──
    Method           string           `json:"method,omitempty"`           // HTTP method,仅 request 侧 capture
    Path             string           `json:"path,omitempty"`             // HTTP path,仅 request 侧 capture
    URL              string           `json:"url,omitempty"`              // 完整 URL,仅 upstream_request 填
    StatusCode       int              `json:"status_code,omitempty"`      // HTTP status,仅 response 侧 capture
    ProviderID       string           `json:"provider_id,omitempty"`      // openai / anthropic / gemini / zhipu / ...
    UpstreamModel    string           `json:"upstream_model,omitempty"`   // 实际打的 upstream model
    ResolvedApiType  string           `json:"resolved_api_type,omitempty"` // openai / glm / anthropic / openai_responses
}
```

**字段纪律(2026-05-22 对齐 master 后)**:

- **去掉的字段**:`AttemptID` UUID(用 `(request_id, attempt_index)` 二元组替代);`Streamed` bool(由 `frame_seq` presence 推导);`OccurredAt` time.Time(改用 `CapturedAt` int64 μs);`Kind`→`CaptureKind`;`BodySize`→`PayloadSizeBytes`;`SHA256`→`PayloadSHA256`;`Storage`→`PayloadStorage`;`BodyBase64`→`PayloadInline`(类型 string→[]byte,JSON 仍 base64);`S3URI`→`PayloadURI`;`SkipReason` 删(overflow 走 master §9.6.5 `event_id=<dropped-by-overflow>`,non-truncate skip 走 OpsEvent)
- **新加的字段**:`EventID`(全局去重锚点)/`Version`(schema 版本)/`Truncated`(明确 size 上限触发)/`ScrubSummary`(scrub 命中记录)/`FrameSeq`+`IsFinal`+`StreamEndReason`(SSE per-frame 拼帧)/`MediaKind`+`MediaParts`(多媒体)/`ContentType`+`ContentEncoding`
- **保留的便利字段**(7 个 RequestEvent mirror):`Method` / `Path` / `URL` / `StatusCode` / `ProviderID` / `UpstreamModel` / `ResolvedApiType` —— 决策 2 折衷 C 的核心收益
- 跟 RequestEvent 不重复 ScopeAttrs / Labels(消费方靠 `request_id` join 拿)
- 不引入 `PayloadID` / `CaptureView` / `AuditMode` / `RetentionClass` / `SubjectLabels` 这些 OBSOLETE 设计才需要的字段

**AttemptIndex 语义对齐**:跟现有 `internal/model/events.go:50`(UsageEvent.AttemptIndex)、`internal/model/request_events.go:185` 同语义 — 1-based,从首个 upstream attempt 起算,fallback model 算独立 +1。三处必须严格同源,publisher join 才不会错位。

### 3.2 `AttemptPlan.AttemptID`(新增字段,仅 plan,不 mirror 到 rc)

`internal/model/attempt.go`:

```go
type AttemptPlan struct {
    // ... existing fields ...
    AttemptID    string  // UUID,executor 进入新 attempt 时生成
    AttemptIndex int     // 1-based,跟 events.go:50 / request_events.go:185 同语义
}
```

**生成位置**:`internal/dispatch/executor.go` 每次新 attempt 开始时 `uuid.NewString()`,赋值 `plan.AttemptID + plan.AttemptIndex`。

**为什么不 mirror 到 RequestContext**:transport.go:397 / sse_transport.go:19 / responder.WriteResult 都接收 `plan model.AttemptPlan` 形参,emit 时直接从 plan 取就够。`client_request` / `client_response` 这两个事件本身没有 attempt 概念(AttemptID 字段 omitempty 留空),也不需要全局 rc 字段。在 rc 上再挂一份等于持有同一份事实的 mirror,违反 [feedback_event_facts_only],删掉。

### 3.3 `RequestEvent.RawBodyRefs`(扩展字段,顶层第 7 个子结构)

`internal/model/request_events.go` — RawBodyRefs **挂 RequestEvent 顶层**,不进 `RequestEventRequest`。后者是单个 request 的协议元数据,RawBodyRefs 描述整次请求生命周期内捕获的全部字节(含 attempt 维度的 upstream_*),语义上跟 Base / Request / Usage / Decision / Audit / Trace 6 个子结构平级,作为第 7 个挂顶层:

```go
type RequestEvent struct {
    // ... 现有 11 个顶层字段(Version / EventType / EventID / RequestID /
    //     OccurredAt / Base / Request / Usage / Error / Decision / Alerts /
    //     Audit / Trace)...
    RawBodyRefs []RawBodyRef `json:"raw_body_refs,omitempty"`
}

type RawBodyRef struct {
    EventID         string `json:"event_id"`           // 指向 RawBodyEvent.EventID,跨事件 join
    CaptureKind     string `json:"capture_kind"`       // client_request / upstream_request / ...
    AttemptIndex    int    `json:"attempt_index,omitempty"`
    PayloadSizeBytes int64 `json:"payload_size_bytes"` // 跟 RawBodyEvent 同源
    PayloadSHA256   string `json:"payload_sha256"`     // 跟 RawBodyEvent 同源
    PayloadStorage  string `json:"payload_storage"`    // inline / external
    PayloadURI      string `json:"payload_uri,omitempty"`
    Truncated       bool   `json:"truncated,omitempty"`
    FrameCount      int    `json:"frame_count,omitempty"` // SSE per-frame 时填,聚合后帧数;非 SSE 不填
}
```

**目的**:让消费方拿到 RequestEvent 就能看到 raw body 的关联指针(size / sha / 在哪),不用 join。RequestEvent 本身**不带正文**,保持轻量(< 10KB)。

**S3URI 是乐观写,可能 dangling**(本设计 best-effort 体系下不可避免):RequestEvent 在 `postProcess` 阶段同步落,与 raw body emitter 的 S3 PUT **并行**。RequestEvent 写出时 PUT 不一定 ack 完成,失败时 §7 规则下 Kafka 引用消息不发,但 `S3URI` 已经写进 RequestEvent。消费方使用规约:
- 读 RequestEvent.RawBodyRefs 拿到 `S3URI` 后**必须容忍 404**;HEAD 检查存在性,缺失则当作"这次 capture 丢了"处理
- 想要"S3URI 一定可读"语义就走独立的 RawBodyEvent(Kafka 那条),其引用消息只在 PUT ack 之后发,语义更强
- 这是 denormalization for read convenience 的代价 — 设计有意识接受,不是 bug

---

## 4. 采集点(6 处)

| Kind | 采集点(函数 / 位置描述) | 备注 |
|---|---|---|
| `client_request` | `internal/ingress/server.go:272 handleViaDecoder` 中 decoder 返回成功后、调 dispatch 之前 emit | 读 `rc.RawBody` / `rc.EmbeddingBody` / `rc.CountTokensBody`(rerank 同 OpenAI-compat 路径,Phase 1 不开)。**dispatch.go:499 `rc.RawBody = nil` 发生在 dispatch 内部,emit 早于 dispatch 调用,无需提前 copy**。EmbeddingBody / CountTokensBody 根本不会被清。 |
| `upstream_request`(非流 chat / count_tokens / embed)| `internal/upstream/transport.go:HTTPTransport.Do` 中 — `t.buildUpstreamRequest()` 返回后(line ~470)、`buildAnthropicCountTokensRequest`(line ~428)出口、四个 embed adapter case 出口(line ~441-456)各自的 `c.Do(req)` 前 | 用 adapter 已构造好的 `req.Body` 字节,不二次 read。**四个独立入口都要 tap**,实现时统一抽到一个 `emitUpstreamRequest(plan, req, rc)` helper |
| `upstream_request`(流 chat)| `internal/upstream/sse_transport.go:HTTPTransport.Stream` 中 `t.buildUpstreamRequest()` 返回后(line ~82)、`streamClient.Do(req)` 前 | 同上,共用 helper |
| `upstream_response` 非流 | `internal/upstream/transport.go` 中 `io.ReadAll(resp.Body)` 之后,emit 完整 body bytes | |
| `upstream_response` SSE | `internal/upstream/sse_transport.go` 主循环 `event, err := readSSEEvent(reader)` 返回成功后(line ~162),tap 整段 `event`(含 `data: ...\n\n` 头尾)— **不能用 line 218 之后的 `data` payload**(那已经被剥了 `data:` 前缀,且只是 text 解析切片) | tap **在 disclosure rewrite 之前**(SSEDisclosureWriter 会改写字节);采到的是 upstream 真发的原样 frame |
| `client_response` 非流 | `internal/response/responder.go` 中所有四条非流出口的 `w.Write(...)` 前各 tap 一次:`fast_path`(line ~330 `filteredBody`)/ `passthrough_count_tokens`(line ~283 `result.Body`)/ `adapter_transform`(line ~406 `filtered`)/ 最终 `passthrough`(line ~475 `finalBody`) | **不复用 `responseRecorder.buf`** — 该字段只在 `rc.IdempotencyKey != ""` 时填,且只有 adapter_transform 路径走 recorder;其余三条出口压根没有 recorder。Phase 1 在四条 `w.Write` 前直接 tap 已写出的 `[]byte`,实现简单且无需改 recorder 语义 |
| `client_response` SSE | `internal/response/sse_disclosure_writer.go:SSEDisclosureWriter.Write` 入口 tap | **采集 disclosure rewrite 后的字节**(= 客户端实际看到的),与 `upstream_response` SSE 的"rewrite 前字节"形成对比对:upstream_response 是上游真发,client_response 是网关真发出。两者之差就是 disclosure 处理足迹,合规分析需要 |

**关键设计**:**不重排 SSE wrap 顺序**(避开 OBSOLETE 设计 M-6 的坑),只在指定位置加只读 tap 旁路,主链路字节不变。

**tap 语义对照表**(防止跟下游消费方解释时口径不一致):

| Kind | 字节相对 disclosure 的位置 | 语义 |
|---|---|---|
| `client_request` | N/A | client 真发进来 |
| `upstream_request` | N/A(网关单向写出)| 网关真发上游(同协议禁 fast-path 时 ≠ client_request,见 §10)|
| `upstream_response` | disclosure rewrite **前** | 上游真发回来的字节 |
| `client_response` | disclosure rewrite **后** | 客户端真收到的字节 |

---

## 5. 三档分层

> **决策 1 折衷 C 后 size 阈值语义**(2026-05-22 对齐 master §9.6.7.1):
> - **非 SSE capture**:对**整段聚合后** body 应用阈值
> - **SSE per-frame capture**:对**单帧** body 应用阈值(几乎永远 inline,因为单帧通常 < 4 KB)
> - **SSE 聚合后总 size**:由消费方拼帧后自行计算,gateway 不在 event 里给"聚合 size"字段
> - master §9.6.7 三段式正式上限 = 256 KB inline / 10 MB external / >10 MB truncated;本文下表的 32 MB 阈值待与 master 对齐后收紧(Phase 2 处理)

| body 大小 | 出口 | 行为 |
|---|---|---|
| `<= 256 KB`(`inline_threshold_bytes`)| Kafka topic `gw.raw_body` 直发 | event 完整包含 `payload_inline`,`payload_storage=inline` |
| `256 KB ~ 32 MB`(`max_body_bytes`)| S3 PUT + Kafka 引用消息 | event 只带 `payload_uri + payload_sha256 + payload_size_bytes`,`payload_storage=external` |
| `> 32 MB` | skip + metadata only | event 不带正文,只带 size/sha/headers/status,`truncated=true`(对齐 master §9.6.7.1 取代旧 `storage=skipped` 语义) |

**256KB 阈值理由**:

- Kafka 默认 `message.max.bytes = 1MB`
- base64 编码膨胀 1.33×
- 留一半空间给 headers + JSON envelope
- 256KB × 1.33 + 元数据 ≈ 350KB,稳进 1MB 上限

**32MB 上限**:覆盖几乎所有 vision 多图 + PDF 场景。**与 master §9.6.7.1 的 10 MB external cap 不一致,Phase 1 沿用 32 MB(child 原设计),Phase 2 收紧到 10 MB 并加 `Platform.MaxBodySize × 2` 动态化**。

### 5.1 S3 路径设计

```
s3://<bucket>/<prefix>/<yyyy-mm-dd>/<request_id>/<capture_kind>[-<attempt_index>][-frame-<frame_seq>].b64

# 例:
#   client_request.b64                       (无 attempt 后缀,client 侧单次)
#   upstream_request-1.b64                   (第 1 次 attempt)
#   upstream_response-2.b64                  (非 SSE 第 2 次 attempt 的响应)
#   upstream_response-2-frame-0042.b64       (SSE per-frame:第 2 次 attempt 第 42 帧)
#   client_response.b64                      (非 SSE)
#   client_response-frame-0042.b64           (SSE per-frame:第 42 帧)
```

- 按日期分前缀:**S3 lifecycle policy 自动 retention**(bucket 级配 30d → IA → Glacier → delete),网关代码不写 retention 逻辑
- 路径模板:`client_request` / `client_response` 不带 `-<attempt_index>` 后缀;`upstream_*` 带
- 不引入 PayloadID UUID(对齐 attempt_index 是事实纪律)

### 5.2 S3 PUT 时机

```
handler goroutine            emitter goroutine
─────────────────            ───────────────────
读 raw body
tap 到 channel  ───────────→ 从 channel 取
返回 client(早返回)            PUT S3(同步等 ack,5s 超时)
                              发 Kafka 引用消息
```

**handler goroutine 不调 S3,不卡 TTFB**。emitter goroutine 内同步 PUT + ack 后才发 Kafka 引用。

---

## 6. Scrub(最简)

`internal/observe/raw_body_scrub.go`:

### 6.1 Headers — denylist 强制 mask

**复用现有敏感字段集合**:`internal/upstream/redactErrorBody` / auth chain / `model.MaskAPIKey` 已有自己的敏感 key/header 处理。Phase 1 把这套整合到 `internal/observe/sensitive_headers.go` 统一导出一个 `IsSensitiveHeader(string) bool`,然后 scrub / log / capture 共用一份。**不要新写第二份 denylist** — 两份在不同 PR 漂移会让 [feedback_no_apikey_in_logs] 出现死角。

初始集合(以现有代码为准,迁移时核对):

```go
var sensitiveHeaders = map[string]struct{}{
    "authorization": {}, "proxy-authorization": {},
    "cookie": {}, "set-cookie": {},
    "x-api-key": {}, "api-key": {},
    "x-goog-api-key": {}, "anthropic-api-key": {}, "azure-api-key": {},
    "x-admin-token": {},
}
// 命中(case-insensitive)→ "<redacted>"
// 其他 header 原样
```

### 6.2 Body — secret regex 兜底

```go
var secretPatterns = []*regexp.Regexp{
    regexp.MustCompile(`Bearer\s+[A-Za-z0-9_\-\.]{20,}`),
    regexp.MustCompile(`sk-[A-Za-z0-9]{20,}`),
    regexp.MustCompile(`sk-proj-[A-Za-z0-9]{20,}`),
    regexp.MustCompile(`tk-[A-Za-z0-9]{15,}`),
    regexp.MustCompile(`rk-[A-Za-z0-9]{15,}`),
}
// 命中 → "<redacted>",其他原文保留
```

**故意不做**:

- ❌ schema-aware allowlist(不维护 per-route schema 表)
- ❌ PII 字段(邮箱 / 身份证 / 信用卡)— 业务/合规决定,gateway 不解释
- ❌ 用户自定义 scrub config — Phase 1 全局一套

---

## 7. Emitter + 故障语义

### 7.0 为什么不复用 `BufferedEmitter`

项目已有 `internal/observe/emitter.go:BufferedEmitter`(channel + drop counter + overflow fallback)。**raw body 单独起 `KafkaS3RawBodyEmitter` 不是图新意,是这三个语义 BufferedEmitter 没法直接吃**:

1. **payload 字节量级不同** — BufferedEmitter 跑的是 UsageEvent / ErrorEvent / RequestEvent,单条 KB 级;raw body 单条可达 MB 级(vision)。BufferedEmitter 的 `capacity int`(条数)上限不够用,必须叠加 `channel_max_bytes`(字节)上限,两者任一 hit 即 drop。
2. **S3 异步 PUT** — drain goroutine 内要做有阻塞性 I/O(等 PUT ack 5s),BufferedEmitter 的 drain 假设是纯轻量 inner.Emit。混进 BufferedEmitter 会拖累 UsageEvent 出口延迟。
3. **drop 后行为不同** — BufferedEmitter 有 overflow fallback(满了同步写),raw body 不需要这个(就是丢),否则会阻塞 handler。

不复用是有意,**不要后续 PR 把它们再合**。

### 7.1 实现

`internal/observe/raw_body_emitter.go`:

```go
type RawBodyEmitter interface {
    Emit(ev RawBodyEvent)
}

type KafkaS3RawBodyEmitter struct {
    ch       chan RawBodyEvent  // buffered,默认 10000
    inner    KafkaProducer
    s3       S3Uploader
    topic    string
    bucket   string
    inlineThresholdBytes int64
    maxBodyBytes         int64
    dropCount  atomic.Int64
    skipCount  atomic.Int64
}

func (e *KafkaS3RawBodyEmitter) Emit(ev RawBodyEvent) {
    select {
    case e.ch <- ev:
    default:
        e.dropCount.Add(1)  // channel 满,直接 drop,不阻塞主请求
    }
}

// drain goroutine 异步处理:
//   1. body 大小判断 → 选 payload_storage 档
//   2. > 32MB: skip body,直接 emit metadata only event
//   3. 256KB~32MB: PUT S3,失败 → drop + 不发 kafka(避免发"指向不存在 S3 object"的指针)
//   4. < 256KB: 直接发 Kafka
```

### 故障策略(纯 best-effort)

| 故障 | 行为 |
|---|---|
| Channel 满 | drop + counter,**不阻塞 handler** |
| Kafka 写失败 | drop + counter,**不重试**,**不进 outbox** |
| S3 PUT 失败/超时 | drop + counter,**Kafka 引用消息也不发** |
| S3 PUT 慢(>100ms)| Channel 堆积 → 满了 drop 后续 |

**不引入**:重试 / outbox / dead letter / replay 工具 — 这是 OBSOLETE 设计才需要的。

### 7.2 大 body 内存 trade-off(必读)

极简方案**没有 PG 第一持久化边界**(跟 OBSOLETE 设计的核心区别)。256KB-32MB 中档 body 在 handler 写入 channel → emitter PUT S3 期间,**必然短时持有完整字节在 emitter goroutine / channel 内存**(直到 S3 PUT ack 后释放)。

**不可能同时满足**"handler 不阻塞 + emitter channel 不占内存":

| 策略 | handler 阻塞 | 内存占用 | 是否采用 |
|---|---|---|---|
| 同步 PUT(handler 等 S3 ack) | ❌ 卡 TTFB 100-300ms | 低 | 不可接受 |
| **异步 PUT(channel buffer)** | ✅ 不阻塞 | ⚠️ 高(channel 持 raw bytes 到 PUT 成功)| **本方案选这个** |
| 同步落 PG → 异步 PUT S3 | ✅ 不阻塞 | 低 | 这是 OBSOLETE 设计,放弃 |

**保护机制**:Channel 容量 = `min(channel_buffer_size 个数上限, channel_max_bytes 字节上限)`,任一达到立即 drop + counter。`channel_max_bytes` 防止 vision 大请求把单实例 RSS 撑爆。

**容量估算**(默认 `channel_max_bytes=256MB`):

- 平均 5MB vision body:≈ 50 个 event 排队
- 平均 5KB 短文本 chat:≈ 50k 个 event(先撞 `channel_buffer_size=10000` 上限按个数 drop)

**职责划分**:

- handler 路径:决策 payload_storage 档(< 256KB inline / < 32MB external / 否则 truncated),深 copy 必要 bytes 进 event,非阻塞 Emit
- emitter goroutine:从 channel 取 → S3 档发 PUT 等 ack → Kafka 发引用;inline 档直接 Kafka;skipped 档只 Kafka metadata

### 7.3 优雅关闭 / SIGTERM 行为

容器滚动重启每次都会把 channel 里堆积的 raw body 处理掉,**不写"暴力丢"会让 staging / canary 的滚动重启每次掉一批 capture**,看起来像 emitter bug。明确语义:

- 启动期注册 SIGTERM 处理:收到信号后 emitter 进入 **drain 模式 5 秒**(`shutdown_drain_seconds=5`,yaml 可配)— 期间不再接受新 Emit(直接 drop + counter `dropped_by_shutdown`),drain goroutine 继续清 channel
- 5 秒到 → 强制 close channel,channel 内剩余 event 丢弃,`dropped_by_shutdown` 计数 + 上报
- best-effort 不承诺零丢失,但承诺**有可观测的丢失计数**,告警可识别"重启抖动" vs "稳态 drop"

---

## 8. 配置(单文件)

`config/gateway.yaml`:

```yaml
raw_body_capture:
  enabled: false                                  # 默认 off
  sample_rate: 1.0                                # 0.0 - 1.0
  channel_buffer_size: 10000                      # event 个数上限
  channel_max_bytes: 268435456                    # 256MB,字节上限;两者任一触发 drop(防 vision 大请求撑爆 RSS)
  shutdown_drain_seconds: 5                       # SIGTERM 后 drain 多久,超时强制 close + dropped_by_shutdown 计数

  inline_threshold_bytes: 262144                  # 256KB,小于直 Kafka
  max_body_bytes: 33554432                        # 32MB,大于 skip metadata only

  capture_client_request: true
  capture_upstream_request: false                 # 开启会禁 fast-path
  capture_upstream_response: false
  capture_client_response: true

  disable_fast_path_when_upstream_capture: true   # hard rule

  kafka:
    topic: gw.raw_body                            # 单 topic,所有 capture_kind 混发,消费方按 capture_kind 字段 filter

  s3:
    enabled: false                                # 关 = 大 body 也降级为 skipped
    bucket: gateway-raw-body
    region: cn-north-1
    prefix: capture
    put_timeout_ms: 5000
    # SSE / KMS / ACL 都在 bucket 级别配,网关不感知
    # 凭据走 IRSA / Workload Identity,不写 access key
```

**故意不引入**:

- ❌ per-endpoint sample rate
- ❌ per-tenant override
- ❌ retention class
- ❌ residency region
- ❌ Pub/Sub hot reload(改 yaml 重启即可)

---

## 9. 跟现有事件的关系

```
   一次请求生命周期内 emit:
   
   ┌─────────────────────────────────────────────────────────────┐
   │ T1  ingress decoder 成功                                     │
   │     → emit RawBodyEvent {capture_kind=client_request, payload_inline=...} │
   ├─────────────────────────────────────────────────────────────┤
   │ T3  attempt #1 transport build → emit upstream_request       │
   │     transport 收 resp     → emit upstream_response          │
   ├─────────────────────────────────────────────────────────────┤
   │ T5  attempt #2 (fallback) → emit upstream_request × 1        │
   │     SSE 流 → 每帧 emit upstream_response (frame_seq=0..N) │
   ├─────────────────────────────────────────────────────────────┤
   │ T7  SSE 写客户端 → 每帧 emit client_response (frame_seq=0..N, │
   │     末帧 is_final=true + stream_end_reason=done/disconnect/...)│
   ├─────────────────────────────────────────────────────────────┤
   │ T10 postProcess                                              │
   │     → emit RequestEvent { Base/Request/Usage/Decision/Audit/ │
   │              Trace/RawBodyRefs 等顶层段,raw_body_refs=[...]}│
   │     → emit UsageEvent                                        │
   │     → emit ErrorEvent(失败场景)                              │
   └─────────────────────────────────────────────────────────────┘
   
   消费方按 (request_id, capture_kind, attempt_index) 三元组 join(决策 2 折衷 C 后
   不再用 attempt_id UUID,改用 attempt_index 二元组与 UsageEvent/RequestEvent 对齐;
   SSE per-frame 再加 frame_seq 单调排序拼帧)。
```

**RequestEvent 不带正文**,只带 raw_body_refs 指针(S3URI 是乐观写,消费方容忍 404,见 §3.3)。计费/监控/路由分析消费方只读 RequestEvent;推荐分析消费方读 RequestEvent + RawBodyEvent。

---

## 10. 代码改动清单

| 文件 | 操作 | 估算行数 |
|---|---|---|
| `internal/model/raw_body_event.go` | 新建 RawBodyEvent struct | ~60 |
| `internal/model/attempt.go` | 加 AttemptID / AttemptIndex 字段(仅 plan)| +5 |
| `internal/model/request_events.go` | 加顶层 `RawBodyRefs []RawBodyRef` + RawBodyRef struct;**不挂 RequestEventRequest 内** | +25 |
| `internal/observe/raw_body_emitter.go` | 新建 KafkaS3RawBodyEmitter + drain goroutine + SIGTERM drain 5s | ~110 |
| `internal/observe/sensitive_headers.go` | 抽现有 redact/auth chain 的敏感 header 集合到一个公共 helper | ~20 |
| `internal/observe/raw_body_scrub.go` | 新建 body secret regex(header denylist 复用 sensitive_headers.go,不重写)| ~40 |
| `internal/observe/s3_uploader.go` | 新建 S3 PUT wrapper(基于 aws-sdk-go-v2) | ~80 |
| `internal/infra/config.go` | 加 `RawBodyCaptureConfig` + `S3Config` struct | ~25 |
| `internal/ingress/server.go` | `handleViaDecoder` 内 decoder 返回成功后、dispatch 调用前 emit `client_request`。**不需要提前 copy** — emit 早于 dispatch.go:499 清 RawBody | ~10 |
| `internal/upstream/transport.go` | 抽一个 `emitUpstreamRequest(plan, req, rc)` helper,在四处 build req 后调用:`Do` 的 chat 出口(~line 470)/ embed 四个 case(~line 441-456)/ count_tokens 路径(~line 428);再加 `io.ReadAll(resp.Body)` 后 `emitUpstreamResponse`。**待决:line 113 SSE 错误路径 `errBody, _ := io.ReadAll(...)` 是否纳入 upstream_response capture?2026-05-22 review 标 P1**(原 doc 未说明,默认不采;若采则需把 transport.go 改动行数从 ~40 升到 ~55)| ~40 |
| `internal/upstream/sse_transport.go` | `Stream` 内 build req 后调 helper;主循环 `readSSEEvent` 返回(~line 162)后 tap 原 `event` 字节(**不是** line 218 的 `data` payload)。**决策 1 折衷 C 后:维护 `frameSeq int` 计数器从 0 递增;4 个 stream-end 出口各 emit 一帧 `is_final=true` + `stream_end_reason`**(line ~170 sawDone / ~186 sse_read_error / ~240 sse_write_failed / ~201 context cancel)。工作量比原估算的 ~20 行翻倍到 ~40-50 行 | ~40-50 |
| `internal/response/sse_disclosure_writer.go` | **tap 位置严格规约**(2026-05-22 review P0,原描述含混):tap 必须在 `Write` 函数末尾、`s.ResponseWriter.Write(...)` 调用之前;**pass-through 短路分支**(line 43-45 preset disclosure 时不 rewrite)tap 原 `p` 字节;**rewrite 分支**(line 50 之后)tap `rewritten` 变量。同样维护 frameSeq + 4 stream-end 出口 IsFinal 末帧(同 sse_transport)| ~20 |
| `internal/response/responder.go` | 四条非流出口 `w.Write` 前各 tap 一次:`fast_path`(**实际 line 296**,16b08f8 改后)/ `count_tokens passthrough`(实际 line 342-343)/ `adapter_transform`(实际 line ~406)/ 最终 `passthrough`(实际 line 487-488)— **不复用 responseRecorder.buf**,见 §4 备注。**原 doc 列的 ~283/~330/~475 行号过时,16b08f8 起 Content-Type hardcode 改了三处行号偏移**(2026-05-22 review P1)| ~30 |
| `internal/upstream/fast_path.go` | 给 `FastPathPolicy` 加 `CaptureUpstreamRequest bool` 字段 + 改 `DefaultFastPathPolicy(enabled bool, captureUpstreamRequest bool)` 签名 + 找全 5 个构造点(`internal/upstream/transport.go` + `sse_transport.go` + 单测 + bench);`CanFastPath` / `CanZeroCopyPassthrough` 起头加 `if policy.CaptureUpstreamRequest { return false }` 短路,**包括 Responses Native zero-copy 也一并禁**(carve-out 见 §10.bis)。**原估算 +5 行严重低估,实际 25-40 行**(2026-05-22 review P0)| ~25-40 |
| `internal/dispatch/executor.go` | 每次新 attempt 开始时 stamp `plan.AttemptIndex`(决策 2 折衷 C 后不再用 UUID `AttemptID`,改用 `(request_id, attempt_index)` 二元组);**必须在 `transport.Stream/Do` 调用之前完成 stamp,否则 Day 2 的 transport tap 拿不到 attempt_index**(2026-05-22 review P0) | ~15-25 |
| `internal/observe/request_event_builder.go` | BuildRequestEvent 时把 rc 累积的 raw body 指针注入顶层 RawBodyRefs(注:2026-05-22 review 修正,原 `event_builders.go` 是错目标文件) | ~15 |
| `cmd/gateway/wire_observe.go` | wire emitter(对照现有 kafka 段 broker 探测 / topic 选名 / outbox fallback / `RegisterDroppedCounter`)+ S3 client + IRSA credential chain。**原 +25 严重低估,实际 60-90 行**(2026-05-22 review P1)| ~60-90 |
| `cmd/gateway/main.go` | **server lifecycle / shutdown handler 注册 SIGTERM drain**(独立 goroutine + signal hook);**不在 wire_observe.go**(2026-05-22 review P1 拆出新条目)| ~15 |
| `go.mod` / `go.sum` | 加 `aws-sdk-go-v2/service/s3` 依赖(原 doc 漏列,Day 5 才发现要拖一天;2026-05-22 review P1)| +5 行 mod / ~30 行 sum |
| `config/gateway.yaml` | yaml 新段 + shutdown_drain_seconds | ~15 |
| `cmd/gateway/provider_validate.go`(或同款启动 validate)| **启动 validate(P2,2026-05-22 review)**:`capture_upstream_request=true && GATEWAY_RESPONSES_COMPATIBLE_STRICT=true` 时 warn(不 fatal,因为 capture 是可观测性,降级 OK);记下当前 doc §10.bis 描述的互斥行为 | ~10 |
| 测试(单测 + 集成测) | — | ~300 |
| **合计** | — | **~900-960 行(含测试,2026-05-22 review 重估后)** |

### 10.ter 决策 1/2 新字段赋值位置(2026-05-22 review 补完)

C agent review 指出原 §10 没把决策 1/2 新加字段的"由谁在哪赋值"列清,实施 Day 1 测试无法写。补完如下:

| 字段 | 由谁赋值 | 在哪赋值 | 备注 |
| --- | --- | --- | --- |
| `EventID` (UUID v7) | RawBodyEvent 构造 helper | `internal/model/raw_body_event.go` 新建 helper `NewRawBodyEvent(...)` | UUID v7 时序友好;避免每个 caller 自己生成 |
| `Version` ("v1") | 同上 | 同上 | hardcode 常量,以后 bump 时改 helper |
| `Truncated` | scrub 阶段 | `internal/observe/raw_body_scrub.go` | size > 32 MB 时返回 truncated=true(目前阈值,Phase 2 收紧到 10 MB) |
| `ScrubSummary` | scrub helper 返回 | 同上 | helper 签名:`Scrub(body []byte) (scrubbed []byte, summary map[string]int)` |
| `FrameSeq` | sse_transport 主循环维护 frame counter | `internal/upstream/sse_transport.go:162` 主循环 + `sse_disclosure_writer.go` 各自独立计数器 | 从 0 开始严格单调;每次成功读到 SSE event 自增 |
| `IsFinal` 末帧判定 | sse_transport / sse_disclosure_writer 各自 stream-end 出口 | **4 个出口**:`sse_transport.go:170` (sawDone) / `:186` (sse_read_error) / `:240` (sse_write_failed) / `:201` (context cancel);**每个出口在终止前 emit 一帧 `IsFinal=true`,并填对应 `StreamEndReason`** | 这是 SSE per-frame 语义的核心;§10 漏列,**必须 Day 3 落地** |
| `StreamEndReason` | 同 IsFinal | 同上 4 个出口 | 取值:`done` / `disconnect` / `timeout` / `error` |
| `MediaKind` | ingress decoder 解析后填 | `internal/ingress/decoder*.go` 或 capture 入口前置 helper | 根据 inbound `Content-Type` + body 解析判定 `text` / `image` / `audio` / `video` / `mixed` |
| `MediaParts` | 同上 | 同上 | multipart 部件数;text 时 1;vision 多图按图数 |
| `Method` / `Path` / `URL` / `StatusCode` | tap 调用点 | 各 tap callsite(transport.go / sse_transport.go / responder.go) | `URL` 仅 `upstream_request` 填,client 侧只有 `r.URL.Path` 没 host |
| `ProviderID` / `UpstreamModel` / `ResolvedApiType` | tap 调用点 | 同上(routing 后已知) | 从 `rc.PlanProviderID` / `rc.PlanUpstreamModel` / `rc.PlanResolvedApiType` 取 |
| `sample_rate` 消费(决策点) | emitter Emit 入口 或 tap 调用点 | **建议 emitter Emit 入口**:`if rand.Float32() < sampleRate { return }` —— 比每个 tap callsite 都判断省代码 | yaml 在 §8 已声明,§10 漏列消费它的代码改动;补到 `raw_body_emitter.go` |

### 10.bis fast-path 禁用规则(完整语义)

`capture_upstream_request=true` 时禁 fast-path 的真理由:**zero-copy 走通的话,upstream_request bytes 与 client_request bytes 完全相同**,采 upstream_request 等于采两份一样的数据。只有禁 fast-path 让 convert 真正跑一遍,upstream_request 才反映"网关实际发上游"的字节(model rename / metadata 剥离 / max_completion_tokens 改写等)。命中率下降 → p99 +5-15ms 是已知代价。

**Responses Native passthrough 一并禁**:`fast_path.go:CanZeroCopyPassthrough` 不区分 OpenAI 同协议 fast-path 与 `openai_responses` Native passthrough,本规则会把后者一并禁掉。意味着开 capture 后 `/v1/responses` 也会强制走 convert(走 dispatch.enforceResponsesContract 的 Compatible 路径),`GATEWAY_RESPONSES_COMPATIBLE_STRICT=true` 时 stateful 字段会触发 400 — Phase 1 接受这条隐含约束,**capture 与 stateful Responses Native 互斥**。需要同时启用的场景留给 Phase 2 单独 carve-out。

---

## 11. 工时(7-8 天,2026-05-22 review 重估后)

每天先写测试用例(列清单 → 自查 → 起测试文件 placeholder 失败)→ 实现 → 跑测试通过 → 再下一项,严格按 [feedback_tdd_strict_order]。

> **重估说明**:原 7 天估算按 SSE per-request 聚合算的;决策 1 折衷 C 后 Day 3 SSE per-frame 工作量加重(`FrameSeq` 严格单调 + 4 个 stream-end 出口各 emit 末帧 `IsFinal=true`),预估 **+0.5-1 天**。整体 7-8 天。

| Day | 内容 |
|---|---|
| 1 | **RawBodyEvent struct + NewRawBodyEvent helper(EventID/Version 生成) + `executor.go` plan.AttemptIndex stamp 必须前置(决策 2 + review P0)** + KafkaEmitter + sensitive_headers.go 抽出 + scrub helper(返回 ScrubSummary):先列测试用例 → 写测试 → 实现。**go.mod 加 aws-sdk-go-v2/service/s3**(review P1,Day 5 才发现要拖一天)。**fast_path 禁用配置字段提前进 `FastPathPolicy`**(review P0 不再 Day 6 才动) |
| 2 | ingress `client_request` emit + media_kind/parts 解析:先列 chat / embedding / count_tokens 三入口测试用例 → 写测试 → 实现。同 day 起 transport.go 抽 `emitUpstreamRequest` helper(填 method/path/url/provider_id/upstream_model/resolved_api_type)测试 → 实现(非流 chat / embed / count_tokens 四出口) |
| 3 | **upstream_response / client_response 非流 + SSE(决策 1 后工作量加倍):FrameSeq 严格单调 + IsFinal=true 在 4 个 stream-end 出口 + StreamEndReason 落字段 + 每帧 256KB 阈值判定(决策 1 注释)**;先写帧序保持 + disclosure 边界 + 末帧 IsFinal 测试 → 实现 sse_transport.go / sse_disclosure_writer.go。**预估 +0.5-1 天**(原 doc 按 per-request 聚合写的,决策 1 后工作量加重) |
| 4 | responder 非流四出口 tap(fast_path / count_tokens / adapter_transform / 最终 passthrough):先写四条路径黑盒测试 → 实现。**§10 责任行号过时,实施时按当前 responder.go line 296 / 342 / 487 重新定位**(review P1) |
| 5 | S3Uploader + emitter 三档分层(含 sample_rate Emit 入口判定) + SIGTERM drain(main.go server lifecycle hook,**不在 wire_observe**;review P1)+ S3 集成测(minio 跑)|
| 6 | RequestEvent.RawBodyRefs 顶层注入(改 `internal/observe/request_event_builder.go`,**非 event_builders.go**)+ Prometheus 指标(`gateway_raw_body_emit_total{capture_kind,payload_storage}` 等,**capture_kind / payload_storage 用新命名**)+ 配置 wiring;**启动 validate**:同时 `capture_upstream_request=true + GATEWAY_RESPONSES_COMPATIBLE_STRICT=true` 时 warn(review P2) |
| 7 | 灰度跑 staging(sample=0.01)+ 监控告警 + 消费方接入文档(Kafka topic schema / S3 路径规范 / payload_uri 容忍 404)+ 交付。**消费方 SDK 需写 unit test 验证 payload_uri 404 容忍语义**(2026-05-22 review P2,Phase 1 跨仓 ack 即可,代码落地推到 Phase 2)|

---

## 12. 待决策点(实施前必须 ack)

| # | 决策项 | 建议默认 |
|---|---|---|
| 1 | Kafka 单 topic 还是分 topic 按 capture_kind | 单 topic `gw.raw_body`,partition 12+,消费端按 capture_kind 字段 filter |
| 2 | S3 SDK 选 | aws-sdk-go-v2(支持 AWS / S3-compat) |
| 3 | S3 凭据管理 | IRSA / Workload Identity 优先;落地阶段 env var 兜底 |
| 4 | S3 retention 怎么管 | 运维配 bucket lifecycle,网关代码不管 |
| 5 | sample 策略粒度 | Phase 1 单全局 sample_rate,真要 per-endpoint 后加 |
| 6 | 配置 hot reload | 启动时读 yaml,改 audit 配置需重启(简化)|
| 7 | metrics 命名 | `gateway_raw_body_emit_total{capture_kind,payload_storage}` / `_dropped_total{capture_kind,reason}` / `_truncated_total{capture_kind}` / `s3_put_latency_seconds` / `s3_put_failed_total`(label 名对齐新字段命名;`_skipped_total` 重命名为 `_truncated_total` 跟 master §9.6.7.1 truncated 语义对齐)|
| 8 | RequestEvent.RawBodyRefs 是否引入 | yes(本设计已确认),挂顶层不挂 Request 子结构;S3URI 乐观写消费方容忍 404 |
| 9 | AttemptID UUID 是否引入 | yes(本设计已确认),**仅 plan 单字段,不 mirror 到 rc**;AttemptIndex 跟 events.go:50 / request_events.go:185 同源 |
| 10 | 灰度策略 | staging sample=0.01 → 0.1 → 1.0 渐进 |
| 11 | Responses Native + capture 互斥是否接受 | yes(本设计已确认),Phase 1 capture 启用时 `/v1/responses` 走 Compatible 路径 |

## 13. 实施前需要运维 / 平台配合

| 资源 | 工作 |
|---|---|
| Kafka 集群 | 建 topic `gw.raw_body`,partition 12+,retention 7d,`message.max.bytes` 默认 1MB(不改) |
| S3 / 对象存储 | 建 bucket `gateway-raw-body-<region>`,配 SSE-S3 或 SSE-KMS,配 lifecycle(30d → IA → 90d → Glacier → 180d delete) |
| K8s | gateway pod SA 绑定能写该 bucket 的 IAM Role(IRSA) |
| 监控 | Grafana 看板:`raw_body_emit_total` / `_dropped_total` 速率 + `s3_put_latency` p99 + `s3_put_failed_total` |
| 告警 | `rate(_dropped_total[5m]) > 100/s` P2;`s3_put_failed_total` 持续 > 0 P2 |

---

## 14. 风险与明确接受限制

| 风险 | 说明 | 明确接受 |
|---|---|---|
| Kafka 故障 = 丢数据 | best-effort 就是这样 | ✅ 可丢;真要 durable 走 OBSOLETE 设计 |
| 中档 body(256KB-32MB)在 emitter channel 持有内存 | 没 PG 第一持久化层,只能在 channel 缓冲到 S3 PUT ack;`channel_max_bytes` 上限保护 RSS | ✅ §7.2 已分析 trade-off,接受 |
| S3 PUT 失败 = Kafka 引用也不发 | 避免发"指向不存在 object"的指针 | ✅ 丢就丢 |
| `RequestEvent.RawBodyRefs.S3URI` 可能 dangling | 该字段是 postProcess 阶段乐观写,S3 PUT 异步,失败时 §7 规则下 Kafka 引用不发但 RequestEvent 已经带了 URI | ✅ 消费方规约容忍 404(§3.3);要强 durability 走 RawBodyEvent Kafka 流(其引用在 PUT ack 后才发,语义更强)|
| SIGTERM 滚动重启 drain 不完会丢 channel 内的 body | 5s drain 后强制 close,剩余 event 计入 `dropped_by_shutdown` | ✅ §7.3,有可观测的丢失计数 |
| capture 与 Responses Native zero-copy 互斥 | 开 `capture_upstream_request` 后 fast_path 一并禁,`/v1/responses` 走 Compatible | ✅ §10.bis,Phase 1 接受 |
| > 32MB 的请求 skip 正文 | 罕见但存在(多图 OCR) | ✅ 接受;有 metadata 能识别"这条丢了" |
| 没有 retention / erasure | 由 S3 lifecycle + Kafka topic 保留期决定 | ✅ gateway 不承担合规面 |
| 没有 per-tenant 配置 | 全平台一致 | ✅ 真有需要后加 `KeyMeta.RawBodyCapture *bool` 单字段 |
| upstream capture 禁 fast-path | 命中率下降 → p99 +5-15ms | ✅ 平台 default 不开,只主体级启用 |
| attempt_index 跨重启不稳定 | rc.attempts 计数在进程内生成,重启后无关联;但单次请求生命周期内一致 | ✅ 决策 2 折衷 C 后不再依赖 UUID,直接用 (request_id, attempt_index) 二元组 |
| SSE 长流 | 每帧独立 emit,消费方按 (request_id, capture_kind, attempt_index, frame_seq) 排序拼帧;末帧 is_final=true | ✅ Kafka 消息有序 by partition;frame_seq 严格单调保证拼装可重建 |

---

## 15. 跟现有原则对账

| memory 原则 | 本方案是否符合 |
|---|---|
| [gateway 不造业务子系统] | ✅ 不引入 tenant / RBAC / RoutePolicy.AuditMode / SubjectLabels / 治理面 |
| [事件只放事实不放派生字段] | ✅ RawBodyEvent 是原始字节(事实);RequestEvent.RawBodyRefs 是指针(事实快照),严格说是有意识的 denormalization for read convenience — 与 RawBodyEvent 自身重复一份 payload_size_bytes/payload_sha256/payload_storage,接受这条 trade-off 是为了让"读 RequestEvent 即知有无 body"。**`is_final` 是决策 1 后的第 2 个 documented 派生字段例外**(对齐 master §6.6.2 ttfb_us 例外),为索引友好优化 |
| [写 Redis 必须带 TTL] | ✅ 不写 Redis |
| [日志禁止打 API key] | ✅ Header denylist + body secret regex |
| [删除文件必须二次确认] | ✅ 不涉及删文件 |
| [model 参数只接受 bare 名] | ✅ 不相关 |
| [新 endpoint push 前必须 endpoint test] | ✅ 工时 Day 7 含 e2e 测试 |
| [TDD 流程严格先后] | ✅ 工时表每 Day 内"先列测试用例 → 写测试 → 实现",见 §11 头部 |
| [测出 bug 必须汇报] | ✅ 实施时遵守 |
| [设计阶段不加 scope] | ✅ 明确不做 / 待决策点清单已锁,不扩展 |
| [聚合表 YAGNI] | ✅ 不预建聚合,下游消费方决定 |
| [字段正交需经验验证] | ✅ RawBodyEvent 字段全部源于真实使用场景,无投机字段 |

---

## 16. 跟 capacity-bottlenecks 的关系

参见 `docs/2026-05-20-capacity-bottlenecks.md`。

| 资源 | 本方案影响 |
|---|---|
| Redis | 零影响 — 不写 Redis |
| PG | 零影响 — 不写 PG(跟 OBSOLETE 设计核心区别)|
| Kafka | 增加 1 个 topic,partition 12+,容量按 sample_rate × QPS × avg_body_size 估算 |
| S3 | 增加 PUT QPS,按 vision 比例 × QPS 估算 |
| 网关 RSS | +50MB(channel buffer 10k × 平均 5KB)+ 单实例 SSE tap 缓冲 |

**可与 capacity P0 并行做**,不抢资源。

---

## 17. Phase 后续(暂不做)

如果 Phase 1 上线后真出现:

| 需求 | Phase 2+ 补 |
|---|---|
| per-tenant 配置 | `KeyMeta.RawBodyCapture *bool` 单字段,不引入 AuditMode 体系 |
| 大 body 完整留存必须 | 退回 OBSOLETE 设计或开新设计文档 |
| 合规审计要求 | 拒绝 — gateway 不承担,推下游合规系统 |
| SLA 99.9% durability | 退回 OBSOLETE 或开新设计 |
| RBAC / 审批流 | 拒绝 — 走下游 admin / consumer ACL |

---

## 18. 一句话

**不是审计系统,是数据出口**:gateway 把请求/响应原始字节透明发到 Kafka + S3,下游消费方自己做分析 / 推荐 / 留存。极简 7 天落地,跟 capacity P0 不抢资源。
