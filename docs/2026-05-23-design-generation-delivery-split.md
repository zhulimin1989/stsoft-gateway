# Generation-Delivery Split — Gateway Streaming 架构改造

**Status**: Design v3 — 已纳入第二轮 review feedback(production-readiness 精度提升 14 条)
**Author**: 2026-05-23 session
**Related**:
- `docs/2026-05-23-verification/probe_findings.md` (P-65 first_token_timeout 不可靠 的根因)
- `docs/2026-05-23-verification/bug_root_cause_analysis.md` (B-07 修复了首字节前/后区分,本设计接续)
- `docs/long_text_24f28396-0785-4781-96a9-43cb63eed587.txt` (user 早期 SSE 转发踩坑复盘:删 raw SSE proxy → events 表 + LISTEN/NOTIFY + from_event_id replay)
- memory `feedback_redis_ttl_required` / `feedback_event_facts_only` / `feedback_authorization_boundary`

---

## 0. Review 迭代摘要

### 0.0 第二轮 review 关键洞察(v2 → v3 修订)

第二轮 review 聚焦 **production-readiness**,核心发现:v2 已经把架构正确性写清楚,但**工程节奏感**和**成本控制**仍偏 design 不偏 operations。第二轮提出 14 条精度提升:

| # | 第二轮 finding | v3 落实位置 |
|---|---|---|
| R1 | persistence 不应全开/全关,按 header > model > User-Agent > 灰度 4 源决策;加 `result_only` 中间档(frames off + result on,默认所有 stream) | I9 + §1.6 + §7.5 |
| R2 | PR 顺序应是"旁路双写 → delivery 切 sink"两步,不一次性 split sse_transport | §8 重排 6 PR |
| R3 | `generation_end_reason` 跟 `delivery_end_reason` 必须拆,不混在 `StreamEndReason` 一个 enum | §3.5 + §6.5 |
| R4 | frame entry 不要 base64(33% 体积 + 编解码 CPU 浪费);Redis Stream field 直接 binary-safe | §4.3 |
| R5 | 持续 frame ping / keepalive / 空 delta 不入 Redis,只更新 meta.last_activity | §4.10 + §11.6 |
| R6 | per-session caps:max_chunks / max_bytes / max_duration / per-key concurrent / Redis HWM | §4.9 |
| R7 | error frame 拆 3 个 method:`EmitPartialError / EmitDone / EmitReplayBoundaryError` | §3.4 |
| R8 | 状态机加 `pending_first_frame` 和 `expired` 显式状态(共 8 态) | §3.2 |
| R9 | 代码包放 `internal/streaming/` 6 文件,不是 `internal/observe/streampersist/`(streaming 跟 observability 关注点不同) | §8 PR-1 + §13 |
| R10 | **永远保留 dual path**:不删 legacy `sse_transport.go:Stream()`(回滚通道 + 短流零开销路径) | §10 删 Step 3 |
| R11 | session 状态机字段 + EndReason 字段必须用 strong typed enum,不允许字符串 dispatch | §6.5 |
| R12 | 客户端 opt-in `X-Gateway-Stream-Persistence` header,优先级最高 | §7.1 |
| R13 | finalizer 用 `atomic.Bool` CAS + panic-recover,**不**用 `sync.Once`(sync.Once panic 后再也不重试,finalizer critical path 必须 panic-safe + retryable) | §6.3 |
| R14 | 时间紧时只做 PR-1~PR-3(接口 + MemorySink 旁路 + context+finalizer 拆分),不开放 Redis resume 也已经解 70% 价值 | §8 末段 + §14 |

### 0.1 第一轮 review 已处理的 finding

| # | Finding | 落实位置 |
|---|---|---|
| P0-1 | 授权边界未闭环,resume/retrieve 不能只靠 request_id 难猜;owner 校验必须从 v1 就强制 | §1.5 不变量 I1;§3.2 lifecycle state_machine 中 session_started 必写归属;§4.2 meta schema 加 7 个归属字段;§7.2 resume 协议必校验 |
| P0-2 | 生成生命周期与结算生命周期拆分不足,可能破坏 quota/UsageEvent/lease exactly-once | §1.5 不变量 I2/I3/I4;§3.3 三个 ctx 边界 + 责任矩阵;§6 与现有 finalizer/postProcess/quota/lease/RawBody 衔接细化 |
| P1-3 | "已格式化 SSE bytes" vs 任意协议终态拉取存在语义冲突 | §4 拆三类存储:meta / frames / result;frames=client-facing replay 同协议;result=canonical 标准化 + 各 formatter 重新序列化 |
| P1-4 | Redis Stream 序号模型未定义,Last-Event-ID 不可靠 | §4.5 序号协议:Lua 原子分配 seq + XADD 同步写;formatter 强制 emit `id: <seq>` |
| P1-5 | "首字节后启动 session"与"generation 先 XADD"时序矛盾 | §3.2 6 态状态机:planning → upstream_connected → first_frame_received → session_started → generating → finalized,first_frame_received 是 split 真正分叉点 |
| P1-6 | Redis 失败自动降级老路径会造成语义不一致 | §11.2 pre-session 决策可降级;post-session XADD 失败必须进 terminal partial,不透明 fallback |
| P1-7 | MemorySink Phase 1 不满足 ALB/ECS 重连语义 | §10 删除 MemorySink production 承诺;明示仅单进程单测使用;staging/prod 强制 RedisSink |
| P1-8 | provider 断流统一 `data: {"error":...}` 会破坏 SDK parser | §3.4 各 formatter 实现 `EmitStreamError(partial=true)`,按 inbound protocol 输出合法帧 |
| P2-9 | MAXLEN 与"TTL 内完整 replay"矛盾 | §4.6 区分 recent-window-resume vs full-retrieve;from_seq 落在 trimmed 区返 `stream_replay_window_expired` 但 result 仍可拿 |
| P2-10 | `/v1/responses/{id}` 与 OpenAI Responses API 语义混淆 | §7.3 endpoint 改为 `/v1/gateway/sessions/{request_id}/result`;不占用 `/v1/responses/{id}` 命名空间 |
| P2-11 | 测试矩阵缺 UsageEvent/RawBodyEvent/错误码/Dropped-Tools 兼容回归 | §9 新增 8 个 regression 测试覆盖 exactly-once / client-delivered body / B-07 pre-first-frame 504 / Dropped-Tools header 不被 lazy header 破坏 |

### 0.2 仍待对齐的设计决策(实施前需 yes/no)

见 §13。

---

## 1. 背景

### 1.1 现状问题

当前 gateway 的流式转发(`internal/upstream/sse_transport.go:Stream()`)**把生成绑死在客户端 HTTP 连接上**:

```go
func (t *HTTPTransport) Stream(ctx context.Context, plan model.AttemptPlan,
    rc *model.RequestContext, w http.ResponseWriter) *model.UpstreamResult {
    // upstream req + body 读取与 w.Write 在同一 goroutine
    // client 断 → ctx cancel → upstream Do() fail → upstream 也死
}
```

**症状链**:

| 失败点 | 客户端表现 | gateway 影响 |
|---|---|---|
| ALB / Nginx 60s idle 超时 | `incomplete chunked read` | 生成被杀,token 全计费但拿不到结果 |
| Cloudflare 100s 流量 idle | 同上 | 同上 |
| 客户端 fetch defaultTimeout(浏览器 5min) | 流截断 | 生成被杀 |
| 客户端进程重启 / 移动端切网 | 完全丢失 | 生成被杀 |
| Provider 中途断 | `incomplete chunked read` 同样裸露,客户端无法区分 "我们网络问题" vs "provider 问题" | 部分 chunk 已发,无法重试 |

### 1.2 P0/P1 的"调 timeout + heartbeat" 不是终局

调 ALB idle timeout 到 600s 解决 5 分钟生成,但:
- 30 分钟+ 推理型生成(o1 / DeepSeek-R1 长 reasoning)还是被杀
- Cloudflare 等 CDN 层有更紧的硬上限
- 多 hop 任一节都可能成为最短木桶
- 客户端 fetch 实现差异(尤其 mobile SDK)难以统一控制
- 即便 idle timeout 足够,**短暂网络断连**(2 秒切网)依然杀流

heartbeat(每 10s 发 `: ping`)能解 idle timeout,**但解决不了**真断连(packet loss / NAT rebind / mobile 切网),也解决不了客户端进程崩溃后无法恢复结果。

### 1.3 user 团队的历史经验

源文档 `long_text_24f28396*.txt` 记录 user 团队早期自己做 SSE 转发(`sse_proxy.py`,reconnect_delay=5 + max_retries=10)同样不可靠,**最终解法不是修流,是删流**:

- 重构提交 `0c0f5d2`: 删除 `app/core/sse_proxy.py`,改用 events 表 + PG LISTEN/NOTIFY
- 关键转变: "**不要让那条流永不断,而是不要把业务状态放在那条流里**"
- 核心策略:
  1. 重要事件先落库
  2. SSE 只是传输层,不是事实源
  3. 前端断线带 `from_event_id` 重连
  4. 实时通道失败时回退数据库查询
  5. raw streaming 只用于 transient delta,关键状态必须能重放

本设计就是把这套思路移植到 gateway,适配 LLM streaming 场景。

---

## 1.5 强制不变量(Hard Invariants — 不可妥协)

下列 8 条不变量是本设计的安全/正确性底线,**任何 PR 实施过程中违反任意一条即拒绝合并**。

### I1 — 归属信息从 v1 起就强制写入与校验(P0-1 闭环)

- session 创建时,`gw2:stream:{id}:meta` Hash 必须含 `owner_key_id` / `owner_key_hash` / `tenant_id` / `workspace_id` / `inbound_protocol` 5 个字段
- resume(`Last-Event-ID` / `?from_seq=`)与 retrieve(`GET /v1/gateway/sessions/{id}/result`)必须 100% 校验请求 API key 的 HMAC hash 与 `owner_key_hash` 相等且 `tenant_id` 匹配,否则 **403** `session_owner_mismatch`(不是 404,不能用 timing 区分存在与不存在)
- 校验失败必须 emit `ErrorEvent` type=`session_owner_mismatch` 给 SRE 看跨用户访问尝试
- **不允许 Phase 2 才加** — 第一行业务代码就要带

### I2 — UsageEvent / ErrorEvent exactly-once

- UsageEvent 必须**且仅**在 generation goroutine 终止时,由 finalizer 产生一次
- 客户端断开、客户端重连、客户端 retrieve 终态均**不得**触发 UsageEvent
- 实现层面:UsageEvent emit 持单调 latch(`emittedAt atomic.Bool`),CAS 成功才 emit
- ErrorEvent 同理 — `partial=true` 终态时由 finalizer emit,不依赖 delivery loop

### I3 — Quota / Lease release exactly-once

- 预扣 quota / 占 concurrency lease 在入站后(同现有 auth chain)
- release 由 finalizer 在终态时执行一次(无论客户端是否在线)
- 即使客户端断后 generation 仍在跑,lease 也必须撑到 finalize — 不能因为 client 断就 release(否则 concurrency counter 会错误地容许超额请求)
- janitor 兜底:扫 `gw2:stream:*:meta` state=`generating` 但 `started_at_ms + stream_timeout < now`,强 finalize + release

### I4 — RawBodyEvent 的 client-facing response body 以"实际写出客户端的字节"为准

- request body raw 入站时 emit(同现有)
- response body raw 必须等到 finalizer 阶段从 **canonical result** 重新序列化得到,**不是** delivery loop 累加的 bytes
- 原因:client 断后又重连,delivery loop 会重写一次同样的 chunks,但 RawBodyEvent 必须保持 1 个请求 ⇔ 1 个 response body,不能 emit 两次/累加两次
- 实现:finalizer 在写 `gw2:stream:{id}:result` 后,根据 result + inbound protocol formatter 生成 canonical-streaming-form bytes,作为 RawBody payload

### I5 — first_frame_received 是 split 唯一分叉点(P0-2 + P1-5)

- 在 `first_frame_received` 之前所有失败:走 B-07 已有路径(504/502/upstream_unavailable 等),**不创建 session**,**不写任何 Redis 持久化**,**不分叉 goroutine**
- 一旦 `first_frame_received` 成功(读到第一个非 control 数据帧 + atomic seq=1 分配 + meta + first frame XADD 成功): 状态机进入 `session_started`,从这一刻起:
  1. response status + headers 写客户端(包括 `X-Gateway-Stream-Session` 头)
  2. 启动独立 generation goroutine 接管 upstream socket
  3. delivery loop 切换为 XREAD subscribe 模式(从 frames stream 读 + 写客户端)
  4. clientCtx 与 generationCtx 解耦
- B-07 的 `firstTokenReceived atomic.Int32` + `headersWritten bool` 在本设计中扩展为完整状态机字段(见 §3.2)

### I6 — frames Redis Stream 一旦 XADD 成功即 append-only,seq 严格单调

- formatter 输出的每个 client-facing SSE frame,**先**通过 Lua 原子脚本 INCR seq + XADD 成功,**后**才送 delivery loop flush
- 失败处理:XADD 失败 = 进入 partial terminal,见 §11.2,**不**重试 XADD(否则可能 double-write)
- 客户端断后重连用 `Last-Event-ID: <last_seq>` → gateway XREAD from `(<last_seq>` (exclusive),严格不丢不重

### I7 — 同协议 replay 与跨协议 retrieve 分两个存储承载

- `gw2:stream:{id}:frames`(Redis Stream):**仅**承载 client-facing SSE frames(已 formatter 序列化好的 bytes,绑定 inbound_protocol)。只能用于**同 inbound_protocol** 客户端 replay
- `gw2:stream:{id}:result`(Redis String/JSON):承载 canonical `model.StandardResponse`,inbound_protocol 无关。retrieve 时由对应 formatter 重新序列化为客户端期望协议
- **任何代码不得**从 frames stream 反序列化推导 canonical result;**任何代码不得**用 result JSON 直接作为 SSE frame 发给客户端
- 这两条边界用编译期分离(`type FrameStore interface` vs `type ResultStore interface`)强制

### I8 — Redis 不可用时的退化与一致性

- session 创建之前:Redis 不可用 → **可降级** 走老 `sse_transport.go` 路径(无 resume / 无 retrieve / 无持久化),feature flag 表达
- session 创建之后:任何 Redis 写失败 → **不可降级**;进入 partial terminal,emit ErrorEvent type=`persistence_failure`,生成 goroutine 中止 upstream + finalize(I2/I3 必须执行,即使无法写 `result` key — finalizer 走纯内存路径 + ErrorEvent 给 SRE)

### I9 — Persistence 按策略启用,**不是**全开/全关(R1 闭环)

不所有 streaming 请求都需要持久化。Persistence 有 3 档(`off / result_only / full`),按 4 源决策树决定本次请求归属哪档:

1. **`X-Gateway-Stream-Persistence` request header** — 客户端 opt-in 显式声明(优先级最高);取值 `off / result_only / full`
2. **model_catalog `stream_persistence` 字段** — 模型默认策略;典型 R1 / o1 / Claude Opus 这种长 reasoning 默认 `full`,普通 GPT-4o-mini 默认 `result_only`
3. **User-Agent 启发推断** — Codex CLI / Claude Code / 已知 agent 类 UA 默认 `full`;无识别 UA 走 model 默认
4. **租户/key 灰度白名单**(`tenant_persistence_strategy:{tid}`)— SRE 全局开关,可覆盖

**最终决策**:`max(client_header, model_default, UA_推断, tenant_override)` — 任一源要求 `full` 即 `full`,任一要求 `result_only` 升档,默认 `off`。

| 档位 | frames Stream | result key | 适用场景 | 单请求 Redis 写入量 |
|---|---|---|---|---|
| `off` | ❌ | ❌ | 极轻量测试 / Redis HWM 触发后降级 / 显式 client opt-out | 0 |
| **`result_only`** | ❌ | ✅ | **大部分 streaming 请求的默认** — 不可 resume 但可 retrieve;覆盖"偶尔断了客服查不到" | 1 SET / 请求 |
| `full` | ✅ | ✅ | 长流 / agent / 显式 opt-in | N XADD + 1 SET / 请求 |

这条不变量同时是性能(R1)、运维(高峰可降级)、安全(显式 opt-in 不被静默开启)三方面的核心 lever,**必须先于其他实施任务对齐策略表**。

---

## 1.6 Persistence 决策树(I9 落地路径)

```
请求进入 → auth chain → planner.resolve(model)
                           │
                           ▼
                    ┌──────────────┐
                    │ 评估 4 源     │
                    │              │
                    │ a) header     │ "X-Gateway-Stream-Persistence: full|result_only|off"
                    │ b) model 默认 │ model_catalog.stream_persistence(默认 result_only)
                    │ c) UA 推断    │ Codex/Claude Code/agent SDK 默认 full
                    │ d) tenant 灰度│ tenant_persistence_strategy override
                    └──────┬───────┘
                           │
                           ▼ max(a,b,c,d) (off < result_only < full)
                    ┌──────────────┐
                    │ 决策值        │
                    │   off?        │ → 走老 sse_transport 路径
                    │   result_only?│ → 新路径,但不创建 frames Stream
                    │   full?       │ → 新路径 + frames Stream + 可 resume
                    └──────┬───────┘
                           ▼
                    存入 rc.StreamPersistenceLevel
                    后续 first_frame_received 状态机使用
```

**Redis HWM 触发自动降级**:`stream_persistence_redis_memory_watermark`(默认 80%)触发后,新请求 `full` 自动降级到 `result_only`,emit gauge `stream_persistence_auto_downgraded_total`。SRE alert 阈值。

---

## 2. 目标与非目标

### 2.1 目标

- **G1**: client 连接断裂(任何环节:ALB / CDN / 客户端进程)**不影响生成完成**
- **G2**: 客户端可以通过 `Last-Event-ID` / `?from_seq=N` 在 TTL 内**重连读取**剩余 chunks 与终态
- **G3**: provider 断流是**独立失败语义**(`partial=true`),不再被混淆为 client 网络问题
- **G4**: 生成时长不再被任何反代 idle timeout 上限制约,只受 stream 内容 TTL(默认 1h,可配)制约
- **G5**: 客户端 SDK **无需修改**也能用基础形态;重连协议遵循 SSE `Last-Event-ID` 标准,SDK 改动只是 opt-in
- **G6**: 改动**与 B-07 已交付的首字节前/后失败分类向前兼容**,不回滚已有行为

### 2.2 非目标

- **NG1**: **不修** provider→gateway 段断流。No vendor supports "continue from chunk N";这段断了照样 `partial=true`,只是变得**可识别**而不是裸露 `incomplete chunked read`
- **NG2**: 不引入新事件类型到现有 Kafka topics(`gateway.usage_events` / `gateway.error_events` / `gateway.request_events`)。**stream chunks 是流过程态,不是事实事件**,跟 [`feedback_event_facts_only`] 隔离开
- **NG3**: 不强求所有客户端立刻迁移。新协议为 opt-in;不传 `Last-Event-ID` 的客户端仍走"一次性转发"行为(只是底下多了 persistence,失败时可以拉 `/v1/responses/{id}` 兜底)
- **NG4**: 不实现"跨 gateway 实例的 stream session"。如果 gateway A 接的请求,gateway B 不能续读。两阶段方案:Phase 1 实例本地 + Phase 2(可选)Redis Stream 跨实例共享。本 doc 设计 Phase 2 形态,Phase 1 是子集

---

## 3. 架构总览

### 3.0 顶层视角

请求生命周期分两个独立维度:**生成**(generation,由 gateway 单方面驱动到完成或显式失败)与**投递**(delivery,跟客户端 TCP 连接共生)。两者通过 `gw2:stream:{id}:frames` (append-only Redis Stream) 与 `gw2:stream:{id}:result` (canonical 终态) 解耦。

### 3.1 两个独立 lifecycle

```
[client] ──HTTP POST /v1/chat/completions stream:true──┐
                                                        ▼
                                  ┌─────────────────────────────┐
                                  │ delivery loop               │
                                  │  - 持有 http.ResponseWriter │
                                  │  - 客户端断了它就结束       │
                                  │  - 不持有任何 upstream socket│
                                  └───────┬─────────────────────┘
                                          │ XREAD(seq+1, BLOCK 30s)
                                          ▼
                            ┌──────────────────────────────────────┐
                            │ Redis Stream                         │
                            │  gw2:stream:{request_id}:chunks       │
                            │  fields: seq, type, body, created_at │
                            │  TTL: 1h                              │
                            └──────────▲───────────────────────────┘
                                       │ XADD
                                       │
                            ┌──────────┴───────────────────────────┐
                            │ generation goroutine                 │
                            │  - 持有 upstream socket               │
                            │  - 跟 client 死活无关                 │
                            │  - 完成才退出 或 stream_timeout       │
                            │  - 终态写 gw2:result:{request_id}     │
                            └──────────┬───────────────────────────┘
                                       ▼
                                   [provider]


[client reconnect] ──GET /v1/chat/completions resume mode (Last-Event-ID: N)──┐
                                                                              ▼
                                                                  delivery loop (new)
                                                                  - XREAD from seq=N+1
                                                                  - 已 finalized → 直接读 result + flush
                                                                  - 未 finalized → BLOCK 等新 chunk
```

### 3.2 状态机(8 态 — replaces "首字节后启动" 矛盾,P1-5 + R8)

```
                ┌─────────────────┐
                │   planning      │   auth chain / route filter / planner / persistence
                │ (no session)    │   策略决策(§1.6)
                │                 │   失败 → 客户端 4xx/5xx,无 session,无 goroutine 分叉
                └────────┬────────┘
                         │ plan ok + rc.StreamPersistenceLevel ∈ {off, result_only, full}
                         ▼
                ┌─────────────────┐
                │ upstream_       │   HTTPTransport streamClient.Do() 返回
                │ connected       │   仍在 main goroutine,upstream socket 持有,
                │ (no session)    │   尚未读 first byte
                └────────┬────────┘
                         │
                         ▼
                ┌─────────────────┐
                │ pending_first_  │   bufio reader 阻塞读 upstream;ttfb 计时器在跑
                │ frame           │   (B-07 路径:超时 / 上游 EOF / err 都 → failed_pre_session)
                │ (no session)    │
                └────────┬────────┘
                         │ 收到第一帧非 control data
                         │ (extractSSEDataPayload != [DONE] 等)
                         ▼
            ┌─────────────────────────────┐
            │ first_frame_received        │   <<< 唯一 SPLIT 分叉点 >>>
            │ ─────────────────────────── │   原子动作(按 persistence_level 分支):
            │  off:                       │
            │    1. write client headers  │   走老 sse_transport 路径,本状态机退出
            │  result_only:               │
            │    1. write client headers  │
            │    2. HSET meta(轻量)       │   不创建 seq_counter / frames Stream
            │    3. 启动 gen goroutine    │
            │  full:                      │
            │    1. Lua: INCR seq + XADD  │   seq=1 + first frame XADD frames stream
            │    2. HSET meta(含 owner_*) │   含 I1 全部归属字段
            │    3. 启动 gen goroutine    │
            │    4. write client headers  │   含 X-Gateway-Stream-Session
            │    5. delivery loop = XREAD │
            └────────┬────────────────────┘   任一步失败 → failed_pre_session(B-07 504 路径)
                     │
                     ├──────────────────────┐
                     ▼                      ▼
            ┌─────────────────┐    ┌─────────────────┐
            │  session_started│    │ failed_pre_     │  无 session,无持久化,
            │  state="gen"    │    │ session         │  按 B-07 行为返 504/502 envelope
            └────────┬────────┘    └─────────────────┘
                     │
                     │ generation goroutine 读后续 chunks → Lua INCR+XADD
                     │ delivery goroutine XREAD frames + flush 给 client
                     │
                     ▼
            ┌─────────────────┐
            │  generating     │   upstream/delivery 同时跑;clientCtx 与 generationCtx 解耦
            │                 │   client 断 → 仅 delivery 退出;upstream 继续
            └────────┬────────┘
                     │
                     │ upstream EOF / response.completed / stream_timeout / janitor kill
                     ▼
            ┌─────────────────┐
            │  finalized      │   finalizer 阶段(exactly-once):
            │  generation_end │   - HSET meta state(见 §6.5 拆 generation/delivery)
            │  _reason ∈ {    │   - SET gw2:stream:{id}:result(canonical StandardResponse,
            │   normal_end,   │     persistence_level >= result_only 时写)
            │   provider_     │   - emit UsageEvent (I2)
            │     disconnect, │   - emit ErrorEvent if not normal_end
            │   provider_     │   - emit RawBodyEvent (I4,用 canonical 重新序列化)
            │     error,      │   - quota settle (I3)
            │   gateway_      │   - lease release (I3)
            │     timeout,    │   - cancel generationCtx 释放 goroutine
            │   quota_        │
            │     exceeded,   │   TTL 到期后 meta 进入 `expired`(janitor 标记或 Redis 自动 EXPIRE)
            │   sink_failed,  │
            │   gateway_      │
            │     shutdown }  │
            └────────┬────────┘
                     │
                     │ resultTTL / streamSessionTTL 到期 / janitor 清理
                     ▼
            ┌─────────────────┐
            │  expired        │   终态后所有 Redis key 已 EXPIRE 或 janitor 清掉
            │  (key 不存在)    │   resume/retrieve 命中此状态返 404 stream_session_expired
            └─────────────────┘
```

**关键不变量**:
- 状态 transition 单向不可回退;只有 `expired` 是从 `finalized` 静默自然过渡(TTL 驱动,不需要显式 transition)
- `first_frame_received` → `session_started` 是原子 Lua + 一组 Redis 命令的事务等价物;部分成功(例如 INCR 成功但 HSET 失败)进入 `failed_pre_session` 不进 split
- 一旦 `session_started`,clientCtx 跟 generationCtx 不再共享 cancel 信号(I5)
- `persistence_level = off` 时整个状态机退化为 B-07 路径,不进 session_started

**8 个状态**:`planning / upstream_connected / pending_first_frame / first_frame_received(瞬态) / session_started / generating / finalized / expired`

**failed_pre_session 是 planning / upstream_connected / pending_first_frame 任一阶段失败的标签,不是独立状态** — 由 B-07 既有错误路径承载,**不需要** session 持久化。

### 3.3 三个 ctx + 责任矩阵(P0-2 闭环)

| Ctx | 父级 | 生命周期 | cancel 触发 | 控制的资源 |
|---|---|---|---|---|
| **`clientCtx`** | `r.Context()` HTTP 请求 ctx | client TCP 存活期 | client 断 / write deadline / handler 返回 | delivery goroutine 的 XREAD + w.Write;**不**控制 upstream 或 generation |
| **`generationCtx`** | `context.Background()`(独立!) | session_started → finalized | stream_timeout / gateway shutdown / quota cancel / janitor force-finalize | upstream socket 持有 + generation goroutine + frames XADD + 终态 finalizer |
| **`attemptCtx`** | `generationCtx` | 单 upstream attempt | attempt timeout / generationCtx cancel | upstream HTTP Do() + body read,attempt 间 retry/fallback 时重建 |

**`streamTimeoutCtx` 不是独立的 ctx,而是 `generationCtx` 的 deadline 表达**(`context.WithTimeout(background, streamTimeoutMs)`)。这一条修正 review 提到的"四个 ctx 边界"模糊问题。

#### 责任矩阵 — "谁产生哪个事件 / 释放哪个资源"

| 事件/动作 | 触发时机 | 负责的 goroutine | 防重复机制 |
|---|---|---|---|
| 预扣 quota | dispatch.go 入站 auth chain | main(request)goroutine | 现有(不变) |
| 占 concurrency lease | dispatch.go 入站 | main goroutine | 现有(不变) |
| First-frame headers + status code | first_frame_received | main goroutine(在切换 delivery 前) | `headersWritten bool`(同 B-07) |
| frames XADD | session_started → finalized 期间 | **generation goroutine 独占** | Lua 原子 INCR+XADD;无竞争 |
| client 写 frames | delivery loop XREAD 后 | **delivery goroutine 独占** | clientCtx done 时停止 |
| UsageEvent emit | finalize 阶段 | **generation goroutine 内 finalizer**(I2) | `usageEmitted atomic.Bool` CAS |
| ErrorEvent emit | finalize 阶段 + 鉴权 reject 阶段 | finalizer(终态) or auth(鉴权失败) | I2 同步;auth 路径无 session 不涉及 |
| RawBodyEvent (request) | dispatch 入站 | main goroutine(同现有) | 现有(不变) |
| RawBodyEvent (response) | finalize 阶段 | generation goroutine 内 finalizer(I4) | finalize exactly-once 蕴含 |
| Quota settle | finalize 阶段 | finalizer(I3) | `quotaSettled atomic.Bool` |
| Lease release | finalize 阶段 | finalizer(I3) | `leaseReleased atomic.Bool` |
| Janitor force-finalize | 超时扫描 | janitor goroutine(独立 worker) | finalize CAS 同上,janitor 抢到 token 才执行 |
| client_disconnect 监测 | delivery goroutine select clientCtx.Done() | delivery goroutine | 只 log,不触发 finalize |

**关键边界**: postProcess 当前在 `dispatch.go:Dispatch()` 顶层 defer 调,生成-投递拆开后需要**迁移到 generation goroutine 终止时**调用一次。这是本设计触及的最大现有代码耦合点,需 PR-A 处理(见 §8)。

### 3.4 各 inbound protocol 的 stream 错误/终结帧形态(P1-8 + R7 拆三 method)

按错误类型拆 3 个 method,SDK 端按 event 类型 dispatch 而非 code 字段二次解析:

```go
// 各 inbound protocol formatter 实现:
type StreamLifecycleEmitter interface {
    // 1) provider 中途断流 / 任意 generation 失败:已有 frames 发出 + partial 终结帧
    EmitPartialError(ctx ErrorCtx) ([]byte, error)
    // 2) 正常 finalize 终结帧(normal_end + completed/length/tool_calls 等)
    EmitDone(state FinalState) ([]byte, error)
    // 3) resume 时 from_seq 落 trimmed 区 / replay window expired
    EmitReplayBoundaryError(ctx ErrorCtx) ([]byte, error)
}
```

每个 method 输出按 inbound protocol 各自合法的 wire shape:

| Protocol | `EmitPartialError` | `EmitDone(normal_end)` | `EmitReplayBoundaryError` |
|---|---|---|---|
| OpenAI Chat Completions | `data: {"id":...,"object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"error"}]}\n\ndata: [DONE]\n\n` | `data: [DONE]\n\n`(实际 chunks 已发完) | 同 EmitPartialError(无替代客户端协议表示)|
| OpenAI Responses | `event: response.failed\ndata: {"type":"response.failed","response":{"id":...,"status":"failed","error":{"type":"provider_stream_disconnected","metadata":{"partial":true,"chunks_received":N}}}}\n\n` | `event: response.completed\ndata: {...}\n\n` | `event: response.incomplete\ndata: {"type":"response.incomplete","response":{"id":...,"status":"incomplete","incomplete_details":{"reason":"replay_window_expired"}}}\n\n` |
| Anthropic Messages | `event: error\ndata: {"type":"error","error":{"type":"api_error","message":"upstream stream disconnected"}}\n\n` | `event: message_stop\ndata: {"type":"message_stop"}\n\n` | 同 EmitPartialError |
| Gemini generateContent stream | `data: {"candidates":[{"finishReason":"OTHER"}],"promptFeedback":{"blockReason":"OTHER"}}\n\n` | 终态 candidate 含 `finishReason:"STOP"` 已经由 formatter 正常路径 emit | 同 EmitPartialError |

**`ErrorCtx` 字段**:`reason string`(分类 enum)、`chunks_received int`、`provider string`、`human_message string`。

**`FinalState`**:`finish_reason string`、`usage *Usage`、`final_text string`(用于补 output_text 字段)。

frames stream entry 的 `kind` 字段对应:`partial_error / done / replay_boundary_error`,delivery loop 不解码内容,只 flush bytes。

### 3.5 三种生命周期组合

| 场景 | generation | delivery | 客户端体验 |
|---|---|---|---|
| 正常完成 | 跑完写终态 | 同步读完 | 流式输出 + completed |
| 客户端短暂断,TTL 内重连 | 仍在跑 | 旧 loop 死,新 loop 从 `from_seq+1` 接 | 看到中断瞬间 + 重连后续 chunks |
| 客户端断,生成已完成,TTL 内重连 | 已终态 | 新 loop 读 result + replay | 立刻拿完整结果 |
| 客户端断,TTL 已过 | 已终态或被 janitor 杀 | 新 loop 返回 `stream_session_expired` 404 | 客户端必须重发完整请求(token 双计费,不可避免) |
| Provider 断流 mid-stream | goroutine 收到 EOF,写 `partial=true` 终态 | 已读 chunks 正常发,最后一帧发结构化 `data: {"error":{"code":"provider_stream_disconnected","partial":true,...}}` 然后正常 close | 客户端看到具体错误,可决定重试 |
| 客户端用 `/v1/responses/{id}` 拉终态 | 已完成 | 走非流式 path 从 `gw2:result:{request_id}` 反序列化 | 拿完整 JSON,无流式 |

---

## 4. 数据 Schema

### 4.1 三类存储的边界(I7 落地)

```
┌──────────────────────────────────────────────────────────────┐
│ gw2:stream:{id}:meta  — Redis Hash                            │
│  - 归属信息(owner_key_hash / tenant_id / workspace_id)      │
│  - 状态机字段(state / started_at / finalized_at)            │
│  - 计数器(chunks_count / bytes_sent)                         │
│  - inbound_protocol → frames 只能给同协议 client replay       │
│  TTL: streamSessionTTL(默认 1h,配置项)                       │
└──────────────────────────────────────────────────────────────┘

┌──────────────────────────────────────────────────────────────┐
│ gw2:stream:{id}:frames — Redis Stream(append-only)            │
│  - 每 entry = 1 个 已序列化的 client-facing SSE frame         │
│  - 严格绑定 meta.inbound_protocol                            │
│  - 仅用于同 inbound_protocol 客户端 SSE replay                │
│  - 永远不反序列化推导 canonical result                       │
│  TTL: streamSessionTTL                                       │
│  MAXLEN: frameMaxLen(默认 10000),只影响 recent-window-resume│
└──────────────────────────────────────────────────────────────┘

┌──────────────────────────────────────────────────────────────┐
│ gw2:stream:{id}:result — Redis String(JSON of StandardResp)   │
│  - canonical `model.StandardResponse`(internal standard)     │
│  - inbound_protocol 无关,任意 client 都能通过 GET retrieve   │
│  - 由 finalizer 在 finalize 阶段写一次,只读不改               │
│  - retrieve 时由 inbound formatter 重新序列化为客户端期望协议│
│  TTL: streamSessionTTL(可独立配置更长,用于 retrieve 兜底)    │
└──────────────────────────────────────────────────────────────┘

┌──────────────────────────────────────────────────────────────┐
│ gw2:stream:{id}:seq_counter — Redis String / int              │
│  - 由 Lua 原子脚本 INCR 分配每个 frame 的 seq                │
│  - 同 TTL                                                      │
└──────────────────────────────────────────────────────────────┘
```

强制类型边界:Go 层用两个独立 interface 表达,**编译期**避免误用:

```go
type FrameStore interface {           // 仅同协议 SSE replay
    AppendFrame(ctx, id, frame []byte, kind string) (seq int64, err error)
    ReadFromSeq(ctx, id, fromSeq int64) iter.Seq[Frame]
}
type ResultStore interface {          // canonical 终态,跨协议
    PutResult(ctx, id, result *model.StandardResponse) error
    GetResult(ctx, id) (*model.StandardResponse, error)
}
type MetaStore interface {            // 归属 + 状态机
    InitSession(ctx, id, meta SessionMeta) error
    GetSession(ctx, id) (SessionMeta, error)
    UpdateState(ctx, id, state SessionState) error
}
```

`SessionMeta` 强制含 owner 字段(I1)。`FrameStore` 没有 `GetResult` 方法,`ResultStore` 没有 `AppendFrame` 方法 — 越界由类型检查拦下,而不是运行时纪律。

### 4.2 `gw2:stream:{id}:meta` schema(P0-1 owner 字段强制)

```
# 归属(I1 — v1 强制写入与校验)
request_id            → uuid
owner_key_id          → KeyMeta.key_id(string,内部 uuid)
owner_key_hash        → HMAC-SHA256(api_key)(64-char hex,= gw:keymeta 的 field key)
tenant_id             → KeyMeta.scope_attrs.tenant_id
workspace_id          → KeyMeta.scope_attrs.workspace_id
session_creator       → gateway instance id(hostname:pid)
session_created_at_ms → unix ms

# 协议上下文
inbound_protocol      → "openai" / "anthropic" / "gemini" / "openai_responses" / ...
upstream_protocol     → 同 dispatch 阶段
api_path              → "/v1/chat/completions"
requested_model       → "gpt-4o"
resolved_model        → "gpt-4o"(可能被 alias / route policy 改写)
provider              → "openai"(主上游)
end_user              → 可空,来自 request body `user` 字段(透传观察用)

# 生命周期状态机
state                 → "generating" / "completed" / "partial" / "failed"
started_at_ms         → first_frame_received 那一刻
finalized_at_ms       → finalize 阶段
last_activity_at_ms   → 最近一次 XADD 时间(janitor 用)

# 计数器
chunks_count          → frames stream 里的 entry 数量(随 XADD 同步 HINCRBY)
bytes_added           → frame bytes 累加
finish_reason         → 终态 finish_reason
stream_end_reason     → 终态分类(见 §6.5)
```

TTL: `streamSessionTTL`(默认 3600s 1h)。

### 4.3 `gw2:stream:{id}:frames` Redis Stream entry 形态(R4 — 不 base64)

```
entry id (Redis 内置)  → ms-seq,gateway 不依赖
fields:
  seq           → int64,gateway 应用层逻辑 seq(Lua INCR 原子分配,见 §4.5)
  kind          → "data" / "partial_error" / "done" / "replay_boundary_error" / "usage"
                  (对应 §3.4 拆出来的 3 个 EmitX method 输出 + usage)
  frame         → **raw bytes**(Redis 字段 binary-safe),**不 base64**
                  内容是已 formatter 序列化好的 SSE frame,含强制注入的 `id: <seq>\n`
                  典型 200B-2KB,大 frame 极少 > 64KB
  created_at_ms → 写入时间(janitor 用)
```

**为什么不 base64**(R4):
- Redis Stream entry 的 field value 是 binary-safe 字节序列,直接存 raw bytes 即可
- base64 多 33% 体积(1MB 流变 1.33MB) + 编解码 CPU 开销(每 chunk ~10-50μs)
- 唯一需要 base64 的场景:把 entry dump 到 JSON log / 跨过 text-only 通道 — 这是 debug 路径,不放热路径

调试需要可读时:`redis-cli XRANGE gw2:stream:{id}:frames - +` 直接出原始 SSE 文本,本来就是可读的(formatter 输出已经是 ASCII)。

**严格 append-only**:一旦 XADD 成功,frame bytes 不可改;由 Lua 原子分配 seq 保证递增不丢不重(I6)。

MAXLEN 见 §4.6。

### 4.4 `gw2:stream:{id}:result` schema

```json
{
  "schema_version": 1,
  "request_id": "<uuid>",
  "model": "gpt-4o",
  "provider": "openai",
  "object": "chat.completion",
  "choices": [
    {
      "index": 0,
      "message": {
        "role": "assistant",
        "content": "hello world",
        "tool_calls": []
      },
      "finish_reason": "stop"
    }
  ],
  "usage": { "prompt_tokens": 10, "completion_tokens": 20, "total_tokens": 30, ... },
  "stream_end_reason": "normal_end" | "provider_partial" | "gateway_timeout" |
                      "client_disconnect_kept_generating" | "persistence_failure",
  "partial": false,
  "finalized_at_ms": 1779550000000,
  "raw_provider_chunks_count": 42,
  "raw_provider_bytes": 12345
}
```

是 `model.StandardResponse` 的 JSON 序列化 + 几个 stream-only 字段(`stream_end_reason / partial / finalized_at_ms / raw_provider_chunks_count / raw_provider_bytes`)。retrieve 时:
- inbound_protocol = openai chat → formatter 序列化为 OpenAI ChatCompletion(非流式)
- inbound_protocol = openai_responses → formatter 序列化为 Responses retrieve shape
- inbound_protocol = anthropic → 序列化为 Messages 非流式 shape
- inbound_protocol = gemini → 序列化为 generateContent 非流式

各 formatter 已有 `FormatResponse(std *model.StandardResponse)` 方法,直接复用。

### 4.5 序号协议与 Last-Event-ID 闭环(P1-4)

#### 4.5.1 Lua 原子 INCR + XADD

```lua
-- KEYS[1] = gw2:stream:{id}:seq_counter
-- KEYS[2] = gw2:stream:{id}:frames
-- KEYS[3] = gw2:stream:{id}:meta
-- ARGV[1] = frame bytes (formatter 已经包含 "id: <PLACEHOLDER>\n" 占位)
--          gateway 应用层在 frame bytes 里把 PLACEHOLDER 替换成下面 INCR 的结果
-- ARGV[2] = kind
-- ARGV[3] = ttl_seconds
-- ARGV[4] = maxlen
local seq = redis.call('INCR', KEYS[1])
redis.call('EXPIRE', KEYS[1], ARGV[3])
-- ARGV[1] 已经在调用层替换好 seq,这里直接 XADD
redis.call('XADD', KEYS[2], 'MAXLEN', '~', ARGV[4], '*',
           'seq', seq, 'kind', ARGV[2], 'frame', ARGV[1],
           'created_at_ms', redis.call('TIME')[1] * 1000)
redis.call('EXPIRE', KEYS[2], ARGV[3])
redis.call('HINCRBY', KEYS[3], 'chunks_count', 1)
redis.call('HSET', KEYS[3], 'last_activity_at_ms', redis.call('TIME')[1] * 1000)
return seq
```

**注意**: frame bytes 包含 `id: <seq>\n` 必须在 Lua 内或调用方先 INCR 再回填。若 INCR 后 XADD 失败,seq 已经"消耗"但没出现在 stream → 下次 XADD 用 seq+1,**客户端重连看到 seq 跳号但不丢内容**。可接受,因为 SSE Last-Event-ID 语义本来就是"我看到的最后一个 id";gateway 用 `(<last_seq>` exclusive XREAD 不会重发。

#### 4.5.2 Formatter 改造:强制 emit `id: <seq>\n`

各 formatter 输出 SSE frame 时,在 `data:` line 之前加 `id: <seq>\n` 行:

```
id: 42
event: response.output_text.delta
data: {"type":"response.output_text.delta","delta":"hello",...}

```

SSE spec:浏览器/SDK 收到 `id:` 后自动记录,断线重连时自动以 `Last-Event-ID: <last_seq>` header 发回。Gateway 解析这个 header 即得 from_seq。

对老 SDK 不识别 `id:` 行的:仍可正常工作,只是不能自动重连;手动用 `?from_seq=` query 参数也能续。

#### 4.5.3 Resume 流程

```
client: POST /v1/chat/completions ... ↓
         + Last-Event-ID: 42
         + X-Gateway-Stream-Session: <uuid>   (或 query ?stream_session=<uuid>&from_seq=42)

gateway:
  1. 检 stream session(meta HGETALL)
  2. 校验 API key HMAC hash == meta.owner_key_hash(I1) → 不等 403 session_owner_mismatch
  3. 校验 tenant_id 匹配(I1)
  4. XLEN frames stream,如果 from_seq > 最大 seq → 客户端 ahead,wait XREAD BLOCK
     如果 from_seq 落在 trimmed 区(MAXLEN 裁掉的)→ 404 stream_replay_window_expired
     (但 result 仍可拿,客户端可改用 GET /v1/gateway/sessions/{id}/result)
  5. XREAD COUNT 100 STREAMS frames "(<from_seq>"  (Redis Stream "exclusive" 语法略不同,
     实际用 from_seq 作 logical filter)
  6. 边读边 flush,读到 finalize 标记后从 result 取最后一帧(`data: [DONE]` 或对应协议
     terminator,由 formatter 决定)+ close
```

### 4.6 MAXLEN vs 完整 replay 的边界(P2-9)

frames stream MAXLEN ~10000 是 **recent-window-resume** 能力;不是"任意时刻都能完整 replay"承诺。

| 场景 | 行为 |
|---|---|
| client 断 10s 后重连,from_seq=42,当前 seq=80,MAXLEN=10000 未触发 | XREAD 42→80 全部正常发,然后 wait or finalize |
| client 断 1h 后重连,session 已 finalized,from_seq=42,但 frames 已 trim 掉 0~5000 | **404 `stream_replay_window_expired`** + response body 提示客户端改用 `GET /v1/gateway/sessions/{id}/result` 拿终态 |
| client 断后 reconnect,session TTL 已过(both frames 和 meta 都不存在) | **404 `stream_session_expired`**,客户端必须重发完整请求 |
| 客户端不用 SSE replay,直接 retrieve | `GET /v1/gateway/sessions/{id}/result` 走 ResultStore,不受 MAXLEN 影响,只受 result TTL 影响 |

**双 TTL 设计**(可独立配):
- `frameTTL` 默认 1h(承载 SSE replay)
- `resultTTL` 默认 1h(承载非流式 retrieve)— 可独立设更长(比如 24h)用于 retrieve 兜底,即使 frames 已过期 result 还能拿

### 4.7 与现有 Redis key 边界

```
gw:keymeta              — 用户级 key 元数据(不变)
gw:keypool:{provider}   — 上游 key pool(不变)
gw:model_catalog        — 模型目录(不变)
gw:health:state:*       — ScopedCB 状态(不变)
gw2:req:finalized:{id}  — UsageEvent finalize sentinel(不变)
gw2:rl:*                — RPM/TPM 限流计数器(不变)

gw2:stream:{id}:meta        — 【新】MetaStore,owner + 状态机 + 计数
gw2:stream:{id}:frames      — 【新】FrameStore,Redis Stream,append-only SSE frames
gw2:stream:{id}:result      — 【新】ResultStore,canonical StandardResponse JSON
gw2:stream:{id}:seq_counter — 【新】Lua INCR atomic seq 分配源
```

所有新 key 跟 `feedback_redis_ttl_required` 兼容,**必带 TTL**(`streamSessionTTL` / `frameTTL` / `resultTTL`,见 §4.6)。

### 4.9 Per-session 容量上限(R6 production hardening)

长流任务是容量放大器(1 个 30 min R1 chain ≈ 50MB Redis × 1K 并发 = 50GB)。必须有硬上限和明确"超限"语义。

**Session-level cap**(写入 meta + janitor 强 finalize):

| Cap | 默认 | 超限行为 |
|---|---|---|
| `max_stream_chunks_per_session` | 10000(= MAXLEN) | trim 老 chunks(R6 recent-window),meta state 维持 generating |
| `max_stream_bytes_per_session` | 5 MB | finalize partial,reason=`session_byte_cap_exceeded`,emit ErrorEvent |
| `max_stream_duration_per_session` | streamTimeout(默认 300s) | finalize partial,reason=`gateway_timeout` |

**Cross-session cap**:

| Cap | 默认 | 超限行为 |
|---|---|---|
| `max_concurrent_persisted_sessions_per_key` | 50 | 新请求降级 `result_only` 或 `off`(按策略),emit gauge |
| `max_concurrent_persisted_sessions_per_provider` | 500 | 同上 |
| `redis_persistence_memory_high_water_mark_bytes` | 80% of available | 新请求 `full` 降 `result_only`;若仍超 HWM 触发 → `result_only` 降 `off`,走 legacy 路径 |

**触发降级 emit metrics**:
- `stream_persistence_cap_exceeded_total{cap, level}` counter
- `stream_persistence_auto_downgraded_total{from_level, to_level, reason}` counter
- 在 dashboard 上必须有 alert 阈值

**关键设计**:cap exceeded **不**是 generation failure,只是 persistence layer 退化。generation 仍可继续(只是不再写 Redis),客户端继续收 frames(老路径)。只在不可恢复的容量耗尽场景才中止 generation(`gateway_timeout` reason)。

### 4.10 哪些 frame 不入持久化(R5 减写入量)

只有"影响客户端语义"的 frame 进 frames Stream。**纯 transient** frame 不入(只更新 `meta.last_activity_at_ms`):

不入的 frame:
- Provider 心跳(OpenAI `: ping`、Anthropic `event: ping`、Gemini SSE comment)
- 空 delta(`{"choices":[{"delta":{}}]}` 但无 content / tool_calls / role / finish_reason)
- gateway 自己 emit 给 client 的 keep-alive(下个版本 P0 heartbeat,见 §14)

入的 frame:
- 任何 `text_delta` / `content_block_delta` / `input_json_delta` / `output_text.delta`
- `output_item.added` / `content_part.added` / `message_start` 类 envelope events(B-01 / B-04 修复涉及)
- `usage` 类 final usage chunk
- finish 类(`[DONE]` / `message_stop` / `response.completed` / etc.)
- `partial_error` / `replay_boundary_error`

实现:formatter 输出每个 frame 时附带一个 `IsTransient() bool` 判定。`true` 则 generation goroutine 跳过 Lua XADD,只 HSET `last_activity_at_ms`。

**预估收益**:OpenAI / Anthropic 流大约 5-15% 的 frame 是 ping/keepalive;跳过这部分能减少 ~10% Redis 写入量 + 减少 frames stream MAXLEN 压力。

### 4.8 不污染现有 event 系统

`gateway.usage_events` / `gateway.error_events` / `gateway.request_events` Kafka topics **不变**。流过程态 frames 不进 Kafka — 这是 transient 数据,跟 user 文档说的"raw streaming 只用于 transient delta"对齐。事件系统继续只放**事实**(per `feedback_event_facts_only`)。

---

## 5. 故障矩阵

10 种 client × generation × delivery 组合的处理矩阵:

| # | 客户端状态 | 生成状态 | 投递状态 | gateway 行为 |
|---|---|---|---|---|
| 1 | 在线 | 跑完 | 流完 | normal_end,写 result,正常关 |
| 2 | 在线 | 跑完 | 客户端读慢 | 不影响生成完成;delivery loop 阻塞在 w.Write,SSEWriteTimeout 后断,但 result 已写 |
| 3 | 短暂断 | 跑中 | delivery loop EOF/err | **不杀 generation goroutine**;loop 退出,记 `client_disconnect_kept_generating` |
| 4 | 重连 TTL 内 | 跑中 | 新 loop XREAD from N+1 | 拼接历史 + 等新 chunks,跟连续流体验一致 |
| 5 | 重连 TTL 内 | 跑完 | 新 loop 读 result + replay 全 chunks | 一次性 flush 给客户端,然后 `[DONE]` |
| 6 | 重连 TTL 过期 | result 还在 / 也过期 | 404 `stream_session_expired` | 客户端必须重发请求 |
| 7 | 客户端进程崩 | 跑中 | loop 死 | 等同 case 3,后续无人重连就 TTL 后清理 |
| 8 | 在线 | provider 中途断 | 已有 chunks 全发 + 结构化 error frame | `data: {"error":{"code":"provider_stream_disconnected","partial":true,"chunks_received":N,...}}` + 正常关。result.partial=true |
| 9 | 在线 | provider 首字节前断 | 0 chunks 发出 | 不走 stream path,正常 504 envelope(B-07 已实现) |
| 10 | gateway 进程重启 | 跑中 → 死 | 客户端断 | TTL 内 result 不存在;客户端重连拿到 `partial=true` (从 meta 推) 或 404 |

### 5.1 关键不变量

- **生成 goroutine 的退出条件唯一**:upstream EOF / err / stream_timeout / `response.completed` 等价帧。**绝不**因为 client 断而退出。
- **delivery loop 退出条件**:w.Write err / ctx done / 看到 finalize 标记且已读完所有 chunks。
- **chunks 一旦写入 Redis Stream 不可改**(append-only)。客户端重连看到的内容跟原 stream 完全一致。

---

## 6. 与现有系统的边界

### 6.1 B-07(已交付)关系

B-07 区分了"首字节前" vs "首字节后"失败语义。本设计**接续 B-07,不冲突**:
- 首字节前失败仍然 504(B-07 path),**不进入 generation-delivery split** — 因为没有任何 chunks 可缓存,直接报错让客户端重发即可
- 首字节后才启动 stream session(`X-Gateway-Stream-Session` 头开始下发,Redis Stream 开始 XADD)
- B-07 的 `writeClientHeaders()` 闭包改为 `ensureStreamSessionStarted()`,职责扩展:除了写 client headers,还要创建 Redis Stream + 启动 generation goroutine(若使用 split path)

### 6.2 ScopedCB 关系

ScopedCB 三层(kr/pe/pm)行为不变。CB open 期间 planner 阶段就拒绝,根本不进入 Stream() → 也不进入 split path。

`provider_stream_disconnected` partial=true 是否触发 CB 失败计数?**应该触发**,跟现有 `provider_error` 同等对待。失败阈值不变。

### 6.3 finalizer / postProcess 关系(P0-2 落地的核心耦合点 + R13 panic-safe)

现状:`dispatch.go:Dispatch()` 顶层 defer postProcess(quota settle + emit UsageEvent + release lease)绑在 main request goroutine 上,client 断 = r.Context() cancel,内部用一个独立 background ctx 给 postProcess 续命 3s 跑 Redis 收尾。

split 后必须迁移 + 加保护:
- **postProcess 调用点迁移到 generation goroutine 终止时**(finalize 阶段)
- generation goroutine **不依赖** clientCtx;client 断了 generation 自跑,完成 → finalize → postProcess
- finalize 内部 emit UsageEvent / ErrorEvent / RawBodyEvent 必须 CAS exactly-once(I2/I3/I4)
- main request goroutine 的 defer 改为只 release delivery 相关资源(`w` 的关闭由 net/http 自管,无需特别动作),**不**调 postProcess

非 split path(B-07 路径 / `off` 档 / 非 streaming / Redis 不可用降级)保留原 dispatch.go defer postProcess 不变。这条同时意味着 dispatch 层需要区分 "split mode finalizer" 还是 "legacy mode finalizer",用一个 finalizer interface 抽象:

```go
type RequestFinalizer interface {
    // SettleQuota + ReleaseLease + EmitUsage + EmitError + EmitRawBody
    Finalize(ctx context.Context, rc *model.RequestContext, terminal TerminalState) error
}
```

split path 在 generation goroutine 内调一次;legacy path 在 dispatch.go defer 调一次。两者底层逻辑共享。

**exactly-once 实现选择(R13)**:用 `atomic.Bool` CAS,**不**用 `sync.Once`:

```go
type onceCAS struct {
    done atomic.Bool
}

func (o *onceCAS) Do(fn func() error) error {
    if !o.done.CompareAndSwap(false, true) {
        return nil // 别的调用者已 / 正在执行
    }
    defer func() {
        if r := recover(); r != nil {
            // panic 后回滚 done,让下次重试 — 这是 sync.Once 做不到的
            o.done.Store(false)
            panic(r) // re-panic let upper layer log
        }
    }()
    return fn()
}
```

**为什么不 sync.Once**:
- `sync.Once.Do(fn)` 第一次 fn panic → 内部仍标记 done=true → **再也不会重试**
- 对 finalizer 这种 critical path:第一次 panic 后 quota 没结算 + lease 没 release + UsageEvent 没 emit → **资源永久泄漏**
- 用 atomic.Bool + 显式 recover 回滚 → panic 后下次调用可以重试。代价是要小心 panic 期间状态:emit UsageEvent 用 atomic 增量计数,不能用 list append(append 不幂等)

janitor 兜底:若 generation goroutine 自己 finalize 失败(panic 反复 + retry 也失败),janitor 周期扫到 stale session 后强 finalize + emit `force_finalized_by_janitor` ErrorEvent。这是 I3 的最终防线。

### 6.4 RawBody capture 与 Dropped-Tools header 衔接

现有 `internal/observe/raw_body_capture.go` 在 streaming 路径有专门 hook(`EmitUpstreamResponseSSETerminalRawBody`)。split 后:
- raw upstream chunks 仍在 generation goroutine 内 capture(`opts.RawBodyCaptureEnabled` path 不变)
- **client-facing response body** 的 RawBodyEvent 不再依赖 delivery loop 累加,**改由 finalizer 从 `gw2:stream:{id}:result` 拼出 canonical bytes**(I4)
- Dropped-Tools header(`X-Gateway-Dropped-Tools`,B-04 cd1b938 + 13b811f 修复的)在 `first_frame_received` 切换到 split 之前由 `writeClientHeaders()` 写入,**仍在 main goroutine 中执行**,不被 lazy header delay 破坏
- 测试矩阵 §9 加显式回归

### 6.5 EndReason 拆 generation 与 delivery 两套 enum(R3 + R11)

现有 `StreamEndReason` 5 态混在一个字段:`normal_end / provider_error / truncated / client_disconnect / usage_fallback`(`internal/model/standard.go:44-59`)。混在一起的问题:
- generation 的结束原因(模型生成侧)跟 delivery 的结束原因(客户端连接侧)语义完全不同
- `client_disconnect` 写进同一个字段,导致"client 断 + generation 还在跑"无法准确表达
- ScopedCB 失败计数判定要区分"provider 真坏"还是"client 网络问题",混字段后逻辑模糊

split 后**拆两套独立 enum**(都用 Go strong-typed 常量,不允许字符串 dispatch):

```go
// internal/model/stream_end_reason.go(新文件)
type GenerationEndReason string
const (
    GenEndNormal              GenerationEndReason = "normal_end"
    GenEndProviderDisconnect  GenerationEndReason = "provider_disconnect"   // upstream 中途断
    GenEndProviderError       GenerationEndReason = "provider_error"        // 真上游错误
    GenEndGatewayTimeout      GenerationEndReason = "gateway_timeout"       // 我们 timeout
    GenEndQuotaExceeded       GenerationEndReason = "quota_exceeded"        // 用户 quota 用尽
    GenEndSinkFailed          GenerationEndReason = "sink_failed"           // I8 post-session 持久化失败
    GenEndGatewayShutdown     GenerationEndReason = "gateway_shutdown"      // 进程 SIGTERM
    GenEndForceFinalized      GenerationEndReason = "force_finalized"       // janitor 兜底
)

type DeliveryEndReason string
const (
    DelEndClientComplete       DeliveryEndReason = "client_complete"        // client 正常读完 + close
    DelEndClientDisconnect     DeliveryEndReason = "client_disconnect"      // client 主动断
    DelEndClientSlowTimeout    DeliveryEndReason = "client_slow_timeout"    // SSEWriteDeadline 触发
    DelEndResumeExpired        DeliveryEndReason = "resume_expired"         // resume from_seq 落 trimmed 区
)
```

**字段归属**:
- `meta.generation_end_reason` — generation goroutine finalizer 写,**唯一**
- `meta.delivery_end_reason` — delivery loop 退出时写,**可多次**(client 断 + reconnect + 再断 → 后写覆盖)
- 用于 ScopedCB 失败计数判定:只有 `GenEndProviderError / GenEndProviderDisconnect` 计数,client 断系列**不**计

**UsageEvent / ErrorEvent 字段**:
- UsageEvent: 加 `generation_end_reason`(单值)
- ErrorEvent: 加 `generation_end_reason` 跟 `delivery_end_reason` 各一个字段;失败 stage 决定哪个非空

**legacy `StreamEndReason`**:保留为 derived view,优先取 generation_end_reason 兼容现有下游消费者(渐进迁移)。

migration:`internal/model/standard.go` 的 5 个常量保留,文档标 `Deprecated`,新代码用新两套 enum。下游事件消费(Kafka topic schema)同步加新字段不删旧字段,跑 N 个版本后再清。

### 6.6 ResponsesSSEState / formatter 关系

B-01 加的 `ResponsesSSEState` lifecycle state 现在跟随 delivery loop。Split 后:
- **state 跟随 generation,不跟随 delivery loop**(因为 state 由 upstream events 驱动)
- delivery loop 只是"读 Redis Stream 中已序列化好的 SSE frames flush 给 client"
- formatter 在 generation goroutine 内执行,生成的 SSE frames XADD 入 Stream
- 重连场景:Redis Stream 里存的是已 formatter 处理过的 SSE bytes,replay 直接写客户端,无需重跑 state machine

这对 B-01 是好事:Codex CLI 重连时,**envelope 完整性自然保留**,不需要重跑生成 envelope。

---

## 7. 客户端协议

### 7.1 默认请求(向前兼容 + R12 opt-in header)

```http
POST /v1/chat/completions
Authorization: Bearer tk-...
Content-Type: application/json
X-Gateway-Stream-Persistence: full   ← 新增可选;取值 off | result_only | full
                                        默认按 §1.6 决策树
{"model":"gpt-4o","stream":true,"messages":[...]}
```

`X-Gateway-Stream-Persistence` 客户端 opt-in 优先级最高(§1.6 决策树第 1 源)。客户端不传则按 model / UA / 灰度推断。

响应头(取决于 persistence_level):

| persistence_level | 响应头 |
|---|---|
| `off` | `Content-Type / Cache-Control / X-Accel-Buffering / Trailer` — 同 legacy,**无** Stream-Session 头 |
| `result_only` | 加 `X-Gateway-Request-Id: <uuid>`(同 request_id);**无** Stream-Session 头(无 resume 能力) |
| `full` | 加 `X-Gateway-Request-Id` + `X-Gateway-Stream-Session: <uuid>`(supports resume + retrieve)|

```http
HTTP/1.1 200 OK
Content-Type: text/event-stream
X-Request-Id: <uuid>
X-Gateway-Stream-Session: <uuid>     ← 仅 full 档下发
X-Gateway-Persistence-Level: full    ← 新增,客户端可读取确认实际启用级别
Cache-Control: no-cache
X-Accel-Buffering: no                ← 新增,反代 hint(quick win 也加)
Trailer: X-Stream-Truncated
```

正常客户端不识别这些新头也不影响读流。

### 7.2 重连请求(opt-in)

客户端断后,带以下任一形式重连:

**SSE 标准方式**(浏览器/Node SDK/Python SDK 默认行为):

```http
POST /v1/chat/completions
Authorization: Bearer tk-...
Last-Event-ID: 42
X-Gateway-Stream-Session: <uuid>
```

**Query 参数方式**(非 SSE-aware 客户端、curl 调试):

```http
POST /v1/chat/completions?stream_session=<uuid>&from_seq=42
Authorization: Bearer tk-...
```

Gateway 行为(I1 + I6 闭环):

1. 解析 stream_session id(来自 `X-Gateway-Stream-Session` header 或 `?stream_session=` query),解析 from_seq(`Last-Event-ID` header 或 `?from_seq=` query)
2. **鉴权前置**:正常 auth chain 跑过,得到本次请求的 `requesterKeyHash`
3. **session 归属强校验**:
   - HGETALL `gw2:stream:{id}:meta`,不存在 → **404 `stream_session_expired`**
   - meta.owner_key_hash != requesterKeyHash → **403 `session_owner_mismatch`**,emit ErrorEvent
   - meta.tenant_id != requester's tenant_id → **403 `session_owner_mismatch`**
4. 资源 quota / lease 不再次预扣(原 session 已扣)
5. 用 inbound_protocol(从 meta 拿)校验客户端协议匹配,不匹配(比如 OpenAI inbound 试图 resume 一个 Anthropic session)→ **400 `inbound_protocol_mismatch`**
6. 检查 from_seq 范围:
   - from_seq 大于当前最大 seq 且 state="generating" → BLOCK XREAD 等新 frames
   - from_seq 落在 trimmed 区(MAXLEN 裁掉)→ **404 `stream_replay_window_expired`** + 提示客户端改用 retrieve
   - state="finalized" 且 from_seq 已到 final seq → 直接发 terminal frame(`data: [DONE]` 或对应协议 terminator)+ close
7. 进入 delivery loop:XREAD frames stream from (from_seq, +∞] 边读边 flush

Body 应为空或省略;SDK 即便强制带,网关忽略 body 内容(不重复解码 / 不重复入站校验)。

### 7.3 终态拉取(canonical retrieve)

**Endpoint 名(P2-10 修订)**:不占用 `/v1/responses/{id}` 命名空间(避免与 OpenAI Responses API 的 stateful response retrieve 语义混淆),改用 gateway 自有路径:

```http
GET /v1/gateway/sessions/{request_id}/result
Authorization: Bearer tk-...
```

可选别名(平行支持,二选一在 §13 决策):
- `/ops/api/v1/stream-sessions/{id}/result`(更明确"运维 / 调试用途"色彩)
- `/v1/gateway/sessions/{id}/result`(更接近常规 API)

行为:
1. 同 §7.2 步骤 2-3 鉴权 + 归属校验,**严格 I1 不变量**
2. `state="generating"` → 返 `200 {"object":"response","status":"in_progress","request_id":"...","chunks_count":N,"started_at":...}` 让客户端可以轮询
3. `state in {completed,partial,failed}` → 读 `gw2:stream:{id}:result`,由对应 inbound_protocol formatter 重新序列化为客户端协议的非流式 response shape 返回
4. result key 已过期(超 resultTTL)→ **404 `stream_result_expired`**

**重要**:任意客户端(不管 inbound_protocol 是哪个)都可以拿这个 endpoint;返回的 shape 由 stream 原 inbound_protocol 决定。这是 cross-protocol 的;OpenAI Responses 的 `previous_response_id` / `store=true` stateful 语义**不**在这里实现,跟本 endpoint 解耦。

### 7.4 SDK 改造

- **零改动 SDK**:正常流式调用;若断了客户端不知道有 resume / retrieve,行为不变。但生成在 gateway 仍跑完,运维可以人工 curl `/v1/gateway/sessions/{id}/result` 拿终态。
- **轻改动 SDK**:实现自己的重连逻辑,带 `Last-Event-ID` 跟 `X-Gateway-Stream-Session` 头。SSE 浏览器 EventSource API 天然支持。
- **OpenAI Chat / Anthropic / Gemini SDK**:都不会自动用 `Last-Event-ID`(它们是 fetch-based 不是 EventSource),客户端层包一层 retry-with-resume helper 即可。

---

## 8. 实现拆分(v3 — 6 PR 旁路双写优先,sse_transport 大改最后)

按 R2 修订:从"PR-A 接口 → PR-C 切 sse_transport"两步,**拆成 6 步**。核心策略:**旁路双写优先**,让 generation/delivery 在 sse_transport 内还是一个 goroutine,先验证 sink 行为不破坏现有,再切真 split。

代码包(R9):新建 `internal/streaming/` 6 文件,**不**放 `internal/observe/`(streaming 跟 observe 关注点不同):

```
internal/streaming/
  runner.go         GenerationRunner — 持 upstream socket,跑 formatter
  delivery.go       DeliveryLoop — 持 client,负责 write + flush
  session_store.go  MetaStore impl(Redis HSET / In-mem mock)
  sink.go           StreamSink interface + MemorySink + RedisFrameStore
  result_store.go   ResultStore impl
  replay.go         resume protocol(PR-5)
```

### PR-1: 接口骨架 + no-op,**不改行为**(1 人天)

**目标**:把后续 PR 用到的接口抽出来,默认 no-op 实现,**老路径完全不变**。

- 新建 `internal/streaming/sink.go`:
  ```go
  type StreamSink interface {
      AppendFrame(ctx context.Context, seq int64, kind FrameKind, frame []byte) error
      Finalize(ctx context.Context, terminal TerminalState) error
  }
  type NoOpSink struct{}  // 默认实现,所有方法 return nil
  ```
- 新建 `streaming/session_store.go`:`MetaStore` / `ResultStore` interface
- 新建 `streaming/types.go`:`SessionMeta`(含 I1 owner 字段)/ `TerminalState` / `FrameKind` / `GenerationEndReason` / `DeliveryEndReason`
- `internal/upstream/sse_transport.go` 引入 `Sink StreamSink` 参数,默认 `NoOpSink{}`,**调用点暂时也是 no-op**
- 单测:接口类型一致性、no-op 不引发副作用

**Acceptance**:`go test ./...` 全过;sse_transport 行为字节级不变;diff < 200 行。

### PR-2: MemorySink + finalizer interface + 单测(1.5 人天)

**前提**:PR-1 merged。

**目标**:旁路记录每个 frame,**仍走老 delivery 路径**;验证 chunk 顺序 / RawBodyEvent / UsageEvent 不变。

- `streaming/sink.go`:`MemorySink`(per-request ring buffer,容量 ~10000)
- `streaming/finalizer.go`:`RequestFinalizer` interface + `atomic.Bool` CAS 实现(§6.3)
- `internal/upstream/sse_transport.go` 每写一个 client frame **同时** 调 `sink.AppendFrame()`;sink 失败不影响 client 流
- 单测:
  - `TestMemorySink_AppendFrame_ConcurrentNoGap` — 并发 append seq 严格递增
  - `TestFinalizer_AtomicBoolCAS_ExactlyOnce_PanicSafe` — panic 后 atomic 回滚允许重试,sync.Once 不行
  - `TestSSETransport_WithMemorySink_BehaviorByteIdentical` — 启用 MemorySink 后,client 收到的字节流跟禁用时**完全一致**(回归保护)
  - `TestSSETransport_WithMemorySink_RawBodyMatches` — RawBodyEvent response_body == client 实际收到 bytes
  - `TestSSETransport_WithMemorySink_UsageEventIdentical` — UsageEvent 字段值不变

**Acceptance**:生产可启用 MemorySink(零外部依赖),不破坏现有行为,但**还没**有 resume 能力。

### PR-3: context 拆分 + finalizer 移到 generation 完成时(2 人天)

**前提**:PR-2 merged。

**目标**:`clientCtx` 跟 `generationCtx` 解耦;**client 断不杀 generation**;finalizer **不再** 在 dispatch.go defer 调,改成 generation 结束时调一次。

- `internal/upstream/sse_transport.go`:upstream RoundTrip + body read 使用 `generationCtx`(`context.WithTimeout(context.Background(), streamTimeoutMs)`),delivery write 使用 `clientCtx`
- `internal/dispatch/dispatch.go`:`defer postProcess` 条件化 — split mode 不调,legacy 仍调
- finalizer 调用点迁移到 generation 结束的代码路径
- **persistence_level 仍可以是 `off`** — 这步主要是 lifecycle 拆,不要求 Redis;`off` 档同样受益(client 断不杀 generation,降低 quota 异常 release 风险)
- 集成测试:
  - `TestStream_ClientDisconnect_GenerationContinuesAndFinalizes` — client 断后 generation 继续跑完,finalizer 仍被调一次,UsageEvent emit
  - `TestStream_ClientDisconnect_UsageEventNotEmittedTwice` — defer postProcess vs 新 finalizer 不重复
  - `TestStream_ClientCompletes_NoLegacyDeferCalled` — 不再有 dispatch defer 调用
  - `TestRegression_B07_FirstTokenTimeout_504WithNoBytes` — 不回归
  - `TestRegression_NonStreaming_DispatchDeferStillCalled` — 非流式仍走老路径
  - `TestRegression_AllB-NN_E2E` — B-01 / B-03 / B-04 / B-13 全套 e2e 跑一遍

**Acceptance**:不变量 I2 / I3 / I4 / I5 在生产路径锁定;Redis 还没接入,但已经解了"client 断杀 generation"的 70% 价值。**时间紧时可以止于此**。

### PR-4: RedisSink 旁路双写(1.5 人天)

**前提**:PR-3 merged。

**目标**:加 Redis 实现的 `MetaStore` / `FrameStore` / `ResultStore`,生产灰度旁路双写,**delivery 仍走老 upstream 直读路径**。

- `streaming/redis_meta_store.go` / `redis_frame_store.go` / `redis_result_store.go`
- Lua atomic INCR+XADD+HINCRBY+EXPIRE(§4.5.1)
- 各 formatter 加 3 个 method:`EmitPartialError / EmitDone / EmitReplayBoundaryError`(§3.4 R7),含 `id: <seq>\n` 注入(§4.5.2)
- 各 formatter 加 `IsTransient(frame) bool` 判定(§4.10 R5)
- §1.6 persistence 决策树落地:`internal/streaming/policy.go` evaluate 4 sources
- §4.9 per-session caps + Redis HWM 触发降级实现
- feature flag `GATEWAY_STREAM_PERSISTENCE_LEVEL_DEFAULT=off`(灰度)
- 集成测试:
  - `TestRedisFrameStore_LuaAtomicSeq_NoGaps`(seq 不丢不重)
  - `TestRedisFrameStore_MAXLEN_TrimmedRangeReadError`
  - 4 个 protocol 各 3 个 `EmitX` method 输出 wire shape 验证
  - `TestRedisSink_TransientFrameSkipped` — ping 类 frame 不入 XADD,只 HSET last_activity
  - `TestPersistencePolicy_DecisionTreeMaxOfFourSources`
  - `TestPerSessionCaps_BytesExceeded_FinalizePartial`
  - `TestRedisHWM_NewRequestAutoDowngraded`

**Acceptance**:灰度 1% staging 跑一周;Redis 内存增长可控;client 收到 frames 跟老路径字节级一致(旁路双写)。

### PR-5: delivery 切 sink 读 + resume + retrieve(2 人天)

**前提**:PR-4 merged + 灰度稳定。

**目标**:`full` 档下 delivery loop 切换为 XREAD;实现 resume + retrieve endpoint。

- `streaming/delivery.go`:`runDeliveryFromSink(clientCtx, sink, w)` 替代直接 upstream read
- `streaming/replay.go`:resume request 走专门 path,带 owner 校验(I1)
- 新 endpoint:`GET /v1/gateway/sessions/{id}/result`(§7.3)
- **第二 feature flag**:`GATEWAY_STREAM_DELIVERY_FROM_SINK=false`(仍灰度,跟 PR-4 旁路双写解耦)— enabled 后 `full` 档客户端真正从 sink 读
- 集成测试:
  - `TestDeliveryFromSink_ChunksByteIdenticalToUpstream` — 旁路双写时上下路径字节级一致
  - `TestResume_FromValidSeq_ReceivesRemainingFrames`
  - `TestResume_WrongAPIKey_Returns403SessionOwnerMismatch`(I1)
  - `TestResume_CrossTenant_Returns403`(I1)
  - `TestResume_TrimmedSeq_Returns404StreamReplayWindowExpired`
  - `TestRetrieve_AfterFinalized_ReturnsCanonicalResultInInboundProtocolShape`
  - `TestRetrieve_BeforeFinalized_ReturnsInProgressStatus`
  - `TestRetrieve_WrongAPIKey_Returns403`(I1)
  - **Codex CLI 断重连 smoke**(PR-5 硬门禁)

**Acceptance**:灰度按 key 启用,resume/retrieve 工作。

### PR-6: 按场景 / 灰度逐步启用,janitor + observability(1 人天)

**前提**:PR-5 merged。

**目标**:策略表上线 + janitor 兜底 + Prometheus 指标完善。

- `internal/runtime/stream_session_janitor.go`:周期 scan + force finalize stale generating sessions(I3 兜底)
- `internal/streaming/policy.go`:strategy table 配置化(tenant override / model 默认 / UA 推断)
- Prometheus counters:
  - `stream_session_created_total{persistence_level}`
  - `stream_session_resumed_total`
  - `stream_session_owner_mismatch_total`(I1 安全告警)
  - `stream_session_persistence_failure_total`
  - `stream_session_force_finalized_janitor_total`
  - `stream_persistence_auto_downgraded_total{from, to, reason}`
  - `stream_persistence_redis_memory_bytes`(gauge)
- SRE runbook:`docs/runbook-streaming-split.md`

**Acceptance**:生产 1% → 5% → 25% → 100% 按 key/model/UA 灰度逐档放量。

---

### 时间紧的最优折中(R14)

如果本版本节奏紧,**只做 PR-1 + PR-2 + PR-3**(约 **4.5 人天**),就能拿到:
- ✅ `clientCtx` 跟 `generationCtx` 解耦 — **client 断不杀 generation**,这是核心架构修复
- ✅ finalizer exactly-once + panic-safe 锁死,UsageEvent/lease/quota 不再因 client 断异常
- ✅ MemorySink 旁路记录可用于单测 + 行为验证
- ✅ B-01/03/04/07/13 全套不退化
- ❌ 暂无 Redis resume 能力(留下版本)
- ❌ 暂无 cross-instance retrieve(留下版本)

**PR-4/5/6 留下个版本主线推进**(约 4.5 人天),独立灰度。

### 总 effort

**全量做完 6 PR ≈ 9 人天**(比 v2 的 7.5 略高,主要是 PR 拆细 + 多了"旁路双写"过渡阶段),分 6 个独立可回滚 PR。**前 3 PR 即 4.5 人天解决 70% 价值**。每 PR merge 前必须满足 CLAUDE.md "完成的定义"。

---

## 9. 测试矩阵

3 类:**核心 chaos**(stream 路径行为)、**不变量回归**(I1~I8)、**现有功能不退化**(B-NN / Dropped-Tools / UsageEvent / RawBody)。每 PR merge 前对应行必须全绿。

### 9.1 核心 chaos(stream 路径行为)

| Test | 模拟 | 期望 |
|---|---|---|
| `TestGen_ClientDisconnectMidStream_GenerationContinues` | client 断,继续 mockllm 50 chunks | generation goroutine 跑完写 result + meta.state=completed;frames stream 有 50 entry |
| `TestGen_ClientReconnectFromSeq_ReceivesRemainingFrames` | 断后 100ms reconnect Last-Event-ID:10 | 客户端收到 frames 11~N + terminal frame |
| `TestGen_ReconnectAfterFinalized_GetsFullReplay` | 断后等 finalize,reconnect Last-Event-ID:0 | 一次性 flush 全部 frames 后 terminal |
| `TestGen_ReconnectAfterTTLExpiry_Returns404SessionExpired` | 断后等 streamSessionTTL+1s reconnect | 404 `stream_session_expired` + body 含错误码 |
| `TestGen_ReconnectFromTrimmedSeq_Returns404ReplayWindowExpired` | MAXLEN trim 掉 0~5000,client reconnect from_seq=42 | 404 `stream_replay_window_expired` + body 提示 retrieve endpoint |
| `TestGen_ProviderMidStreamDisconnect_EmitsStructuredErrorPerProtocol` | mockllm 发 20 chunks 后断,inbound_protocol ∈ {openai, anthropic, gemini, openai_responses} | 每 protocol 各自合法的 error frame shape(§3.4 4 表);result.partial=true |
| `TestGen_FirstByteTimeoutStillReturns504AndNoSession` | mockllm sleep > first_token_timeout | 504(B-07 行为不回归)+ frames/meta/result key 不存在 |
| `TestGen_RetrieveAfterFinalized_ReturnsInboundProtocolShape` | inbound_protocol=openai_chat → GET /v1/gateway/sessions/{id}/result | 返 OpenAI ChatCompletion 非流式 JSON |
| `TestGen_RetrieveBeforeFinalized_ReturnsInProgress` | session 还在 generating | 返 `{"status":"in_progress","chunks_count":N}` |
| `TestGen_FirstFrameXADDFailure_FallsBackPreSession` | Redis 第一次 XADD 失败 | 走 legacy path(B-07 504 envelope) — 不创建 session |
| `TestGen_PostSessionXADDFailure_EntersPartialTerminal` | 已 session_started 后 XADD 失败 | finalize partial=true + emit ErrorEvent persistence_failure;**不**降级 legacy |

### 9.2 不变量回归(I1~I8)

| Test | 锁定 |
|---|---|
| `TestI1_ResumeWrongAPIKey_Returns403SessionOwnerMismatch` | owner_key_hash 不等 → 403,不能拿别人的 stream content |
| `TestI1_ResumeCrossTenant_Returns403` | tenant_id 不等 → 403 |
| `TestI1_RetrieveWrongAPIKey_Returns403` | retrieve endpoint 同样校验 |
| `TestI1_SessionMetaWithoutOwnerKeyHash_RefusedAtInit` | meta init 时 owner_key_hash 字段为空 → panic 或 error,不允许 anonymous session 进 store |
| `TestI2_UsageEventExactlyOnce_ConcurrentFinalize` | 10 goroutine 并发 finalize → UsageEvent 只 emit 1 次 |
| `TestI2_UsageEventNotEmittedOnClientDisconnect` | client 断 + generation 仍 in progress → 不发 UsageEvent;generation 完成时才发 |
| `TestI3_LeaseReleaseExactlyOnce_OnFinalize` | finalize 多次调用 → lease release 只 1 次;concurrency counter 不被多减 |
| `TestI3_QuotaSettleExactlyOnce` | 同上 |
| `TestI4_RawBodyResponseUsesCanonicalNotDelivered` | client reconnect 重发同样 frames → RawBodyEvent response_body 仍只 emit 1 次,内容是 finalizer canonical 重序列化结果 |
| `TestI5_FailedPreSession_NoFramesNoMetaNoResult` | first_frame_received 之前失败 → 3 个 Redis key 都不存在 |
| `TestI6_FramesSeqMonotonic_ConcurrentXADD` | 并发 AppendFrame seq 严格递增不丢不重 |
| `TestI7_FrameStoreInterface_NoGetResult` | 编译期:`FrameStore` 没有 `GetResult` 方法(Go 类型断言) |
| `TestI7_ResultStoreInterface_NoAppendFrame` | 编译期同上反向 |
| `TestI8_RedisDownPreSession_FallsBackToLegacy` | Redis 连不上 + first frame 未到 → legacy sse_transport 路径 |
| `TestI8_RedisDownPostSession_EntersPartialNoFallback` | 已 session_started 后 Redis 挂 → partial terminal,**不**透明 fallback |

### 9.3 现有功能不退化(P2-11 review 补)

| Test | 锁定不回归 |
|---|---|
| `TestRegression_UsageEvent_TokenSourceFieldsUnchanged` | UsageEvent.token_source / TTFBMs / FinishReason 字段值跟 split 前完全一致(对 happy path) |
| `TestRegression_RawBodyEvent_ResponseBodyMatchesClientDelivered` | RawBody response_body == client 实际 SSE 字节流(对 happy path,无断重连) |
| `TestRegression_DroppedToolsHeader_EmittedOnFirstFrame` | B-04 cd1b938 / 13b811f:`X-Gateway-Dropped-Tools` header 在 first frame 前写入,不被 lazy header delay 破坏 |
| `TestRegression_B07_FirstTokenTimeout_504WithNoBytes` | B-07: mockllm 5s delay + ttfb 3s → 504 + 0 body bytes(回归 sse_transport_test.go 既有) |
| `TestRegression_B03_PlannerAPIErrorReturns400NotUpstreamUnavailable` | B-03:planner 业务 400 不被 dispatch 转 502(回归 dispatch_test.go 既有) |
| `TestRegression_B01_ResponsesSSEEnvelope_FullLifecycleIntact` | B-01:happy path 仍发完整 9-event envelope;Codex CLI smoke 仍能显示模型输出 |
| `TestRegression_B13_CrossSchemeDualAuth_StillRejected` | B-13:resume 路径同样跑 RejectMultipleAuthHeaders,跨 scheme 仍 400 |
| `TestRegression_B05_StopSequencesStringAccepted_ResumeNoEffect` | B-05 + B-09/10/11/12 入站 decoder 校验在 resume path 跳过(resume 不走 decoder),不影响 |

### 9.4 决策点遗留(§13)

stream session 单读者 vs 多读者?**Phase 1 仍倾向多读者**(配合 I1 强校验已足够安全;UUID + owner_key_hash double-gate)。Phase 2 视生产观测需要再加单读者抢占。

---

## 10. 渐进迁移路径

不需要一次切换。但**必须明示**:本设计的 resume 能力**仅在 RedisSink 启用时承诺**(P1-7 闭环)。Sink 选择不是"渐进迁移"的产物,是"生产能力"开关。

### Sink 选择(明示)

- **MemorySink**:**仅** 单进程单测 / 本地验证使用。文档不承诺 staging/prod resume — 多实例 ALB 后无 sticky session,MemorySink 重连基本拿不到原 session。`go test ./internal/observe/streampersist/...` 默认用这个,**不会**出现在生产 binary 启用路径
- **RedisSink**:生产默认路径。任何 staging / prod resume 能力以这个为准

### Step 1: feature flag 灰度,RedisSink 默认实现

- `GATEWAY_STREAM_PERSISTENCE_ENABLED=false`(默认关)
- Enabled 时启动 generation goroutine + RedisFrameStore + RedisMetaStore + RedisResultStore
- Disabled 时走原 `sse_transport.go:Stream()` 老路径(legacy,无 resume)
- staging 跑 1 周观察:`stream_session_created` 速率、`gw2:stream:*` Redis 内存、persistence_failure 率
- 生产灰度 1% → 5% → 25% → 100%,每档观察 24h

### Step 2: Default enabled,**条件化** fallback

- 默认开启
- **Pre-session** Redis 不可用(health check + first XADD attempt 失败)→ **可降级**到 legacy 路径(I8)
- **Post-session** XADD 失败 → **不降级**,进入 partial terminal(I8),emit ErrorEvent
- 监控 `pre_session_redis_fallback_rate`,稳定 < 0.1% 后 → Step 3
- **不允许** session_started 后中途切换 sink — 这一条由代码强制,而不是运行时纪律

### Step 3: **永远保留 dual path,不删 legacy**(R10 修订)

- 老 `sse_transport.go:Stream()` 路径**永远保留**,作为:
  - `persistence_level=off` 档的零开销执行路径(普通短聊天默认走这条)
  - Redis 灾难性不可用时的紧急回滚通道(feature flag 一秒切回)
  - 短期回归 baseline(任意新 streaming bug 可以对比"老路径有没有同样问题")
- MemorySink 用于单测;RedisSink 用于 `result_only / full` 档生产路径
- 删旧路径**省的代码量不值**冒"无法 1 秒回滚"的运维风险

**dual path 长期成本**:`sse_transport.go` 多 ~200-300 行 legacy 代码 + 测试矩阵跑两份。但**永久回滚通道**是无价的。

---

## 11. 风险与权衡

### 11.1 资源成本

每个 streaming request 多 1 个 goroutine + N 个 Redis Stream entries(N = chunks 数,典型 100-2000)。

- 内存:1 goroutine ≈ 4-8KB stack,1000 并发 = 4-8 MB,**可接受**
- Redis:1 entry ≈ 200B-2KB,1000 chunks × 1000 并发 = 200MB-2GB,**需要监控,可能要 cap MAXLEN**
- 测试发现:30 分钟生成 ≈ 5000 chunks ≈ 10MB Redis,1h TTL 后清,**单实例上限约 10K 并发 streaming sessions**(Redis 200GB+)

如果 chunks 太多撑爆 Redis,fallback 策略:
- 选项 A: MAXLEN 严格设 5000(超出旧 chunks 丢弃,客户端只能 resume 最近 5000)
- 选项 B: 只持久化 delta 类型,跳过 ping / heartbeat 这种纯 transient 帧
- 选项 C: chunk 内容压缩(zstd?)— 性价比不高,SSE 帧本来就小

### 11.2 跨用户读响应正文(P0-1 review 已闭环)

review 指出"不能 Phase 2 才加 owner 校验"。v2 设计起 owner_key_hash + tenant_id 强制校验从 session init 写入(I1)+ resume/retrieve 入口 100% 校验(§7.2/§7.3)+ 9.2 不变量测试矩阵锁死。Phase 1 即生产就绪。

### 11.3 OpenAI Responses 协议 stateful 字段

OpenAI Responses API 有 `previous_response_id` / `store=true` 等 stateful 字段。我们 Compatible 模式默认 ignore(P-71 验证)。本设计**不**实现 stateful 真正逻辑(`store=true` 不会让 `/v1/responses/{id}/input_items` 工作),也不占用 `/v1/responses/{id}` 命名空间(P2-10 改 endpoint 为 `/v1/gateway/sessions/{id}/result`,与 OpenAI 自有 retrieve 解耦)。

Native passthrough 模式仍可以透传 stateful 字段给上游,上游负责语义。

### 11.4 与 B-04 anthropic message_start 字段保留 互动

B-04 修复 message_start 必须含 `content:[]/stop_reason:null/stop_sequence:null`。Generation goroutine 内 formatter 跑同一个 emit 路径,**行为不变**。Replay 时 Redis Stream 里存的就是已 formatter 处理过的 SSE bytes(已含 `id: <seq>` 行,§4.5.2),**不需要重跑 formatter**。

### 11.5 与 B-04 cd1b938 / 13b811f Dropped-Tools header 衔接

`X-Gateway-Dropped-Tools` header 在 first frame 发送前 main goroutine 中写入(§6.4),不被 lazy-header delay 破坏。9.3 测试矩阵显式锁定。

### 11.6 multi-tenant 隔离

I1 强校验从 v1 起 enforced;`session_id = request_id`(uuid v4)+ owner_key_hash + tenant_id triple-gate。9.2 测试矩阵 4 条 I1 测试覆盖跨 user / 跨 tenant 攻击场景。

### 11.7 Generation 跑飞 + janitor force-finalize

generation goroutine 受双重保护:
- `streamTimeout` deadline 在 generationCtx 上;到期上下文 cancel,upstream socket close,generation 自然终止
- janitor 周期扫 `gw2:stream:*:meta` state="generating" 且 `last_activity_at_ms + janitor_force_threshold < now`,CAS 抢 finalize token 强 finalize + emit ErrorEvent type=`force_finalized_by_janitor`(I3 兜底)
- quota 用尽:正常 quota 拒绝 + generation 中止

---

## 12. 决策点(v1 → v2 已收口 + 仍 open)

### 12.1 v2 收口的决策(review 已落到不变量/章节)

| 原 Q | v1 旧推荐 | v2 收口为 | 落实位置 |
|---|---|---|---|
| Phase 1 单读者 vs 多读者 | 多读者 + uuid entropy | **多读者 + I1 owner_key_hash 强校验**(不再依赖 uuid 难猜) | I1 + 9.2 |
| MemorySink vs RedisSink 默认 | Memory 默认渐进迁移 | **RedisSink 是唯一生产 sink;MemorySink 仅单测**(P1-7) | §10 |
| `/v1/responses/{id}` 跨 inbound protocol | 任意 protocol | **改 endpoint 名为 `/v1/gateway/sessions/{id}/result`,不占 OpenAI 命名空间;支持跨 protocol**(P2-10) | §7.3 |

### 12.2 仍 open 的决策(实施前需 yes/no)

| Q | 候选 | 推荐 |
|---|---|---|
| `streamSessionTTL` / `frameTTL` / `resultTTL` 默认值? | A) 三者都 1h;B) frame/meta 1h,result 24h | **B**(retrieve 兜底窗口更长,frames 紧;独立配置项) |
| MAXLEN ~10000 frames 是否合适? | A) 10000;B) 50000;C) 配置项基于 chunks_per_minute 估算 | **C 配置项**,先 default 10000,生产观测后调 |
| 客户端不带 `Last-Event-ID` 重发同 body → 是否 dedupe? | A) 用 Idempotency-Key 做 server-side dedup;B) 当全新请求(token 双计费) | **B 当新请求**(避免 idempotency 复杂度;客户端自己负责) |
| Janitor force-finalize 阈值 | A) `streamTimeout * 2`;B) `last_activity + 5min` 静默 | **A streamTimeout * 2** (= 默认 600s) |
| 多 protocol retrieve 是否允许查别 protocol 写的 session? | A) 严格同 protocol(以 meta.inbound_protocol 为准);B) 任意 protocol 客户端都可查 | **A 严格同 protocol**(retrieve 时 inbound_protocol 必须匹配 meta,否则 400 `inbound_protocol_mismatch`) |
| 错误 frame 时序 | A) finalize 时一次性 XADD 一帧 stream_error;B) 持续 XADD 直到 close | **A 一次性**(简单,匹配各 SDK 期待的"终态 + close")|
| `gw2:stream:{id}:result` 是否压缩 | A) 不压缩 plain JSON;B) gzip | **A 不压缩**(典型 < 50KB,可读性优先) |

---

## 13. 与 B-NN 已完成 fix 的衔接(v3)

| Bug fix | 与本设计的关系 |
|---|---|
| B-01 Responses SSE envelope | ✅ formatter 在 generation goroutine 跑,产物 XADD 入 Stream;重连 replay 自然保留 envelope 完整性 |
| B-03 dispatch APIError | ✅ 不变,planner 层 4xx 仍直接 return,不进入 generation path |
| B-07 first_token_timeout | ✅ 首字节前失败仍 504,不创建 stream session;首字节后才启动 split |
| B-04 anthropic message_start | ✅ 跟 B-01 同理,formatter 路径不变 |
| B-13 cross-scheme dual auth | ✅ 鉴权前置,不变;但 resume request 同样要走鉴权 |
| B-08~B-12 decoder validation | ✅ 入站校验前置,resume request 直接跳过解码进 resume path,不冲突 |

---

## 14. 实施建议

PR-A → PR-B → PR-C → PR-D → PR-E 顺序串行(§8 已重排:**接口/lifecycle 单测先,Redis 实现次之,sse_transport 大改最后,resume/retrieve 收尾,janitor/observability 兜底**)。每 PR 单 PR 一组对应测试(§9),通过 review 才往下走。

每 PR 必须满足 CLAUDE.md "完成的定义":
- `make test` 通过(`go test -race -count=1 ./...`)
- `make lint` 0 警告
- 改动包级测试:`go test -race -count=1 ./internal/<改动包>/...`
- 触及主链路:`bash scripts/integration_e2e/publisher_gateway_e2e.sh`
- 触及配置/Redis schema:`bash scripts/local/run-gateway.sh -b` 不 panic
- CLAUDE.md / 本 doc 同步更新

PR-C 与 PR-D 间额外门禁(超出常规 DoD):
- **Codex CLI smoke 断重连场景** — `codex exec "long prompt"` mid-stream `Ctrl+C`,然后 `curl -H "X-Gateway-Stream-Session: <id>" /v1/gateway/sessions/<id>/result` 拿到完整 JSON,验证 result 端到端能拉
- **跨用户读响应 negative test** — 用 user_B 的 API key 试图 resume / retrieve user_A 的 session,必须 403 + ErrorEvent emit

Step 1 灰度上线时观测指标(Prometheus):
- `stream_session_created_total` rate 应跟 `chat.completions stream=true` request rate 一致
- `stream_session_resumed_total`(staging 接近 0,生产移动端会高,>1% 是预期)
- `stream_session_owner_mismatch_total`(应几乎为 0;> 0/min 触发安全告警 — 可能有人在 probe session_id)
- `stream_session_persistence_failure_total`(post-session XADD 失败,触发 partial terminal)
- `gw2:stream:*` Redis 内存占用绝对值 + 增长速率
- janitor `stream_session_force_finalized_total`(应小;偏高说明 streamTimeout 配错或 upstream 实际 hang)

---

## 15. 参考

- OpenAI Responses API stateful 模式 — 按 id retrieve final response
- `docs/long_text_24f28396*.txt` user 团队早期 events table + LISTEN/NOTIFY 复盘
- Stripe Idempotency-Key 设计 — request 级幂等参考
- Twitter Streaming API "since_id" pattern
- BetterStack Logtail "ingestion checkpoint" pattern
