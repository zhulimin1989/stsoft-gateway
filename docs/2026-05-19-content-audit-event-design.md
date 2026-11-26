# [OBSOLETE — 不实施] 网关全量请求/响应内容审计设计

> **状态:OBSOLETE / DO NOT IMPLEMENT(2026-05-21 决策归档)**
> **下方原设计正文保留供历史参考,不再维护、不再评审、不再实施**
> **本文件 2026-05-21 由 Claude 从对话 context 重建,可能存在 5-10% 文字漂移;不影响归档语义**

---

## 归档决策(2026-05-21)

经过四轮评审(2026-05-19 重写 / 2026-05-21 R/M 一轮 / 2026-05-21 代码对齐 / 2026-05-21 跨仓 schema)后,2026-05-21 最终判定**整份设计偏离了 gateway 的职责边界,直接归档不实施**。

### 决策理由

1. **没有一条 use case 是非 gateway 不可的**:
   - 协议适配排障 → dev/staging 回放就够
   - 客户争议回溯 → 下游消费 `RequestEvent` 自己存 raw body
   - 流式可追踪 → 现有 `RequestEvent` 的 `ttfb_ms` / `chunk_count` / `disconnect_stage` / `stream_end_reason` 已经是事实
   - 合规审计 → 合规真值在 PG 真值面,不该在数据面 gateway
2. **设计文档把 `TenantConfig` / `SubjectLabels` / RBAC 分层 / right-to-erasure 等业务概念塞进 gateway,违反现有纪律**:
   - `RequestContext.ScopeAttrs` 注释明确"gateway treats it as a freeform key/value map and never assumes any specific dimension name exists"(`internal/model/request_context.go:17-21`)
   - memory: [account 维度遗弃] / [事件只放事实不放派生字段] / [gateway 不造业务子系统]
   - gateway 应该出**事实事件**(`RequestEvent` 等 5 类),不该自建审计 / RBAC / tenant 维度体系
3. **跨仓 schema 成本远超收益**:H-1 三端 schema 锁步(RoutePolicy.AuditMode / TenantConfig.AuditMode / PlatformConfig.ContentAudit)需要造一个独立管理面来录入 audit 配置 — publisher 是 PG → Redis 投影器,不该承担管理面职责;gateway 仓内也不该自建管理面
4. **跟 capacity / perf 优先级冲突**:`docs/2026-05-20-capacity-bottlenecks.md` 已经识别 gateway 在 1 万 → 10 万用户量级有多个 P0 瓶颈未解;再做一套占 PG 5-10 倍写入的 audit 子系统是反向工程

### 取代方案

未来如果出现"必须留存 raw prompt / response"的需求,正确路径:

- gateway 继续维持 5 类事件 `RequestEvent / UsageEvent / ErrorEvent / ProcessEvent / OpsEvent`,加 `RawBodyRef` 等元信息字段
- **由下游消费方**(BI 数仓 / 合规归档 / 客户支持工单系统)订阅事件 + 一份 raw body 旁路 topic(由 `internal/observe/emitter.go` 平行发出)自己持久化
- 业务维度的查询、删除、RBAC、审批流全部在下游(control-plane / billing / 数仓)做,gateway 透明
- 此路径下 gateway 仓内**只需新增**:可选的 `RawBodyEmitter`(单独 Kafka topic,不进 PG),配 platform yaml 开关,十几行改动即可

### 不再适用的章节(供后人参考为什么标 obsolete)

| 章节 | 偏离原因 |
|---|---|
| §3.1 目标 4 条 | 4 条 use case 全部可外置 |
| §4.5.2 PolicyResolver audit_mode 优先级 | 引入 route / tenant 业务维度,与 ScopeAttrs opaque 纪律冲突 |
| §7 PG 表 manifest / chunk / delivery | 让 gateway 承担 audit storage 是反向工程 |
| §9 治理(retention / encryption / erasure / residency / RBAC) | 全是 control-plane / 合规面职责 |
| §9.5.1 SubjectLabels canonical projection | gateway 不该投影业务维度 |
| §10.3 三端 schema 契约 | publisher 不是 audit 管理面,gateway 仓内不该自建管理面 |
| §15 consumer interfaces / RBAC 分层 | 是 admin/合规系统职责 |
| §13.1 PG 写放大 / §13.4 required 可用性影响 | 全是这套设计引入的新风险 |

### 不要重启的红线

任何后续 PR 看到这份文档想"我们做个简化版 audit",**先看本归档决策的理由 1-4**。如果新需求绕得过这 4 条(eg. 真的是 gateway 内部排障专用、不引入 tenant 概念、不动 PG、不影响 capacity),再单独开新文档,不要复用本设计。

---

## 以下为原设计正文(归档保留,不再维护)

> 原状态:重写稿 / 已按评审结论修订 / 2026-05-21 二次评审纳入 R-1~R-7 + M-1~M-5 / 2026-05-21 第三轮代码核对纳入 M-6~M-9 + R-8~R-12 / 2026-05-21 第四轮 H-1~H-2 + M-10~M-11
> 原目标:在不破坏现有网关可靠性模型的前提下,记录并最终发送 `client_request`、`upstream_request`、`upstream_response`、`client_response` 四类内容
> 原适用范围:gateway data plane
> 语言:中文

## 修订记录

| 日期 | 修订要点 |
|---|---|
| 2026-05-19 | 重写稿首版(5 大决策 + PG-only durability + pre/post-scrub 分视图 + fast-path 禁用 + required 模式) |
| 2026-05-21 (R/M 一轮) | 评审纳入:§4.5.1 PG 短暂不可用 grace window;§7.2.1 长流 manifest 两阶段;§9.2 secret scrub 改为 **allowlist 默认**;§10.1 + §10.2 启动期 validate + capture_upstream pair + fast-path 禁用 platform 兜底;§12 新增 Phase 0 spike + 工时估算;§13.5 manifest 字段瘦身;§14 audit 自审计;§15 查询/回放接口;§16 schema evolution;§17 测试策略;§18 最终结论 |
| 2026-05-21 (代码对齐补订) | 第三轮代码核对发现 4 个代码假设错位 + 5 个设计漏洞。**M-6** §6.4/§11.4 SSE wrap 顺序与代码实际相反,改为 SSEDisclosure→SSETransform→AuditCapture→real;**M-7** §6.4.1 InjectFinalUsage 警告改成验证要求;**M-8** §9.2.2 endpoint 表补全 10 个;**M-9** §2.2/§6.1 RC 字段清空只 RawBody,统一字段需 spike 决定是否清空;**R-8** §5.4.1 attempt_id 生成模型;**R-9** chunk/manifest join key 明确为 payload_id;**R-10** §4.5.2 audit_mode 切换粒度走 PolicyResolver;**R-11** §7.1.3 PG 表分区策略 + Phase 0 必带分区 spike;**R-12** §7.3 default sink + retention 默认 30d。**§12 工时估算调高至 4-5 个月**;**§18 加 capacity P0 前置依赖**。 |
| 2026-05-21 (第四轮 跨仓 schema + 字段契约) | **H-1** 新增 §10.3 control-server / publisher / gateway 三端 audit_mode schema 契约;**H-2** §3.2 + §9.2.2 + §11.3 把 `/v1/rerank` 从 Phase 1 覆盖面降级(transport.Do 没 rerank 分支,is capability prerequisite);**M-10** 新增 §9.5.1 `subject_labels` canonical projection 契约;**M-11** §5.4.1 attempt_id 同时落到 AttemptPlan + RequestContext,executor 同步赋值。 |

---

## 1. 结论先行

这份设计的最终落点不是"把大字段塞进现有事件",而是:

1. 保持现有 `RequestEvent` / `UsageEvent` / `ErrorEvent` / `ProcessEvent` / `OpsEvent` 五类事件继续承担轻量事实与运维告警职责
2. 新增独立的 `ContentAuditManifest` / `ContentAuditChunk` 内容审计链路
3. 明确区分两类响应视图:
   - `upstream_response`:网关从上游收到的原始响应,属于 **pre-scrub / pre-disclosure** 视图
   - `client_response`:网关最终写给客户端的响应,属于 **post-transform / post-disclosure** 视图
4. 不再引入 "SQLite + /tmp 本地 spool 作为 durable source of truth" 的新可靠性主线;**统一复用 PG durability 模型**
5. 对 `upstream_request` 全量审计给出明确产品决策:**当某请求启用 upstream 审计时,该请求禁用 zero-copy fast path,改走完整构建路径**
6. 对审计故障语义给出明确决策:
   - 默认 `fail-open`
   - 对强合规租户/路由支持 `required` 模式;若无法在发往上游前完成最小必要持久化,则直接拒绝请求
7. 把 retention / encryption-at-rest / right-to-erasure / residency / access control 作为设计必选项,而不是上线后补

这意味着:

- 本设计依然保留"独立 audit 管道 + manifest/chunk + 后台异步投递"的骨架
- 但 ready-to-build 版本必须改成 **PG 优先、fast-path 边界明确、PII 策略先行** 的版本

---

## 2. 当前代码基线

### 2.1 现有事件是 5 类,不是 4 类

当前网关已有:

- `RequestEvent`
- `UsageEvent`
- `ErrorEvent`
- `ProcessEvent`
- `OpsEvent`

其中:

- 前四类承担请求事实、用量、错误摘要、过程追踪
- `OpsEvent` 负责运维开关、异常告警、降级动作等操作面信号

因此内容审计设计不能只参考 4 类事件,必须把 `OpsEvent` 也纳入"故障告警 / audit 降级通知"的现有体系。

### 2.2 现有请求体生命周期很短

当前 `RequestContext` 中与请求体相关的字段并不统一(`internal/model/request_context.go`):

- `RawBody []byte`(line 160)— 所有 decoder 都写,**dispatch 执行后被显式 nil**(`internal/dispatch/dispatch.go:488`,注释 "drop the reference so the underlying bytes can be reclaimed before the response writer / event emit / quota settle phases run")
- `Std *StandardRequest`(line 159)— chat / responses / anthropic / gemini 入口填充
- `EmbeddingBody []byte`(line 161)— **只** `/v1/embeddings` decoder 填充,**不被清空**
- `CountTokensBody []byte`(line 172)— **只** `/v1/messages/count_tokens` decoder 填充,**不被清空**
- `RerankRequest *RerankRequest`(line 166,结构化)— **只** `/v1/rerank` decoder 填充,**不被清空**

**重要事实**(代码核对 M-9):

- 显式清空只对 `RawBody` 发生,目的是早释放底层 byte 数组让 GC 回收,降低并发请求 RSS 峰值
- 其他 body 字段(`EmbeddingBody` / `CountTokensBody` / `RerankRequest`)的生命周期与 `RequestContext` 同进退,直到 `model.ReleaseRequestContext(rc)`(`internal/ingress/server.go:469` defer)归池
- 因此 audit capture window 在不同入口长度不同 — 主链 chat/completions 最短(dispatch 前必须 capture 完);其他入口窗口长(可在 postProcess 前 capture)
- 设计 §6.1 提出统一字段 `ClientRequestBody` 后,**需要在 Phase 0 spike 决定是否也走 dispatch.go:488 清空**:若清空,所有 capture 窗口都收紧到 dispatch 前;若不清空,RSS 峰值随并发线性上涨,需评估对 §13.1 PG 写放大之外的内存压力

并且 `rc.RawBody` 会在 dispatch 执行后被主动清空,**因此 `client_request` 采集时机必须在 ingress decoder 成功返回后立即触发,不能依赖"请求结束后再回头慢慢补采"**。

### 2.3 现有 SSE 写出链路已经区分了 transform 与 disclosure

当前流式写出顺序为(从内到外):

```text
real ResponseWriter
  -> SSETransformWriter
  -> SSEDisclosureWriter
```

所以:

- `upstream_response` 应采集上游原始 SSE block / 非流式原始 body
- `client_response` 应采集最终经 transform + disclosure 后真正写给客户端的字节流

这两个视图都必须保留,不能混为一谈。

### 2.4 现有 zero-copy fast path 与 upstream_request 全量审计天然冲突

当前 same-protocol trivial case 会走 zero-copy passthrough:

- 直接把 `rc.RawBody` 交给 `RawRequestAdapter.BuildRequestRaw(...)`
- 跳过标准化 decode/encode 往返

这条路径的核心价值就是"少 materialize、少复制、少改写"。

但 `upstream_request` 全量审计要求:

- 拿到最终 URL
- 拿到最终 header
- 拿到最终 body
- 最好还能拿到"真正实际发出的版本"

因此二者不能同时无成本成立。设计必须显式决定:

- 要 upstream 内容审计,就禁用该请求的 zero-copy fast path
- 接受 blind spot 只审一部分

本设计选择前者。

### 2.5 现有可靠性主线已经是 PG outbox,不应再平行引入 SQLite durability

当前网关事件可靠性主线已经围绕:

- Kafka 直发
- 失败后落 `gw_event_outbox`
- 后台 worker 重放
- dead-letter / Prometheus / admin debug 运维链路

如果再为内容审计单独引入:

- 本地大文件
- SQLite 索引
- `/tmp` 持久化假设
- 新 uploader lifecycle

就会形成第二套 durability / replay / recovery / 运维故事,复杂度和失效面都会明显放大。

因此本设计改为:**内容审计也以 PG 为 durable source of truth**。

---

## 3. 设计目标与非目标

### 3.1 目标

必须支持记录并最终发送以下四类内容:

- `client_request`
- `upstream_request`
- `upstream_response`
- `client_response`

并同时记录:

- `request_id` / `event_id` / `payload_id`
- `attempt_id` / `attempt_index`(对 `upstream_*` 必带,对 `client_response` 记录最终服务该响应的 attempt)
- `provider_id` / `upstream_model`
- `resolved_api_type` / `executed_api_type`
- `method` / `path` / `raw_query`
- `headers`
- `status_code`
- `content_type` / `content_encoding`
- `sha256` / `total_bytes` / `chunk_count`
- `complete` / `truncated` / `streamed`

同时必须覆盖:

- 非流式
- SSE 流式
- 多 binding provider
- disclosure/transform 后客户端视图
- 可靠发送
- 留存与删除治理

### 3.2 非目标

本期不做:

- 通用内容检索系统
- 全自动敏感内容识别引擎
- 任意大小无限正文留存
- 把全量正文直接塞进现有 `RequestEvent`
- 再引入一套独立于 PG 的本地 durable spool 架构
- **`/v1/rerank` 入口的任何 audit kind**(2026-05-21 H-2 补订)— transport.Do 没有 rerank 构建分支(`internal/upstream/transport.go:416-452`),audit 覆盖等 rerank capability 在 transport 层落地后再加

---

## 4. 核心设计决策

### 4.1 新增独立内容审计事件,而不是扩 `RequestEvent`

保留现有轻量事实:

- `RequestEvent` / `UsageEvent` / `ErrorEvent` / `ProcessEvent` / `OpsEvent`

新增两类内容事件:

- `ContentAuditManifest`
- `ContentAuditChunk`

其中:

- `manifest` 负责元数据、完整性、完成态、引用关系
- `chunk` 负责正文分片

原因:

1. 现有事件是 canonical fact,不应该被大正文拖慢
2. 当前 emitter / outbox / Kafka topic 都按轻量事件设计
3. 内容正文与"请求摘要事实"的存储、权限、保留策略不相同

### 4.2 durability 统一走 PG,不再使用 SQLite + /tmp 作为真相源

重写后的原则:

- **PG 是唯一 durable source of truth**
- 本地内存 / 临时文件只能是"本进程缓冲优化",不能承担崩溃恢复语义
- 审计发送、重试、补发、删除都围绕 PG 记录展开

因此不再采用:

- 本地 SQLite 任务索引
- `/tmp` 下大文件作为恢复依据
- "先落本地、再慢慢传,pod 重启后再说"的策略

### 4.3 pre-scrub 与 post-scrub 必须同时建模

内容审计必须明确区分:

- `upstream_response`:用于协议适配、供应商差异、错误码排障
- `client_response`:用于客户争议、对账、最终外发审计

二者不等价:

- 前者看到的是上游真实返回
- 后者看到的是 gateway transform + disclosure 之后的结果

对流式场景,这个区别尤其关键。

### 4.4 upstream 审计开启时禁用 zero-copy fast path

明确规则:

- 当请求策略要求采集 `upstream_request` 或 `upstream_response` 时,该请求不走 zero-copy fast path
- 仍保留"标准路径但尽量少复制"的实现优化空间
- 如果只采 `client_request` / `client_response`,则允许继续走 fast path

这是本设计的明确产品决策,不再保留隐含盲区。

### 4.5 审计故障语义默认 fail-open,并支持 required 模式

定义两种模式:

#### `best_effort`(默认)

- 审计链路失败不阻塞主请求
- 请求继续执行
- 记录 `audit_status=degraded/partial`
- 通过 `OpsEvent` + `RequestEvent.Alert` 暴露问题

#### `required`

- 对强合规租户/项目/路由启用
- 若在**发往上游前**无法完成最低要求的持久化,直接返回 `503`,不把请求发出去
- 若故障发生在上游已开始返回之后,则无法"回滚已发生的外部调用",此时:
  - 继续完成用户响应
  - 记录 `audit_status=partial`
  - 发 `OpsEvent`
  - 后台进入补偿/人工告警流程

这比简单写"fail-open / fail-closed"更符合真实链路。

### 4.5.1 PG 短暂不可用的 grace window(required 软降级)

朴素的 `required = PG 写不上就 503` 在生产中 blast radius 太大 — PG 单点抖 200ms,强合规租户瞬间全 503,客户感知就是"网关挂了"。

本设计**不重新引入第二套 durability**(拒绝 SQLite + /tmp 路线),但在内存中加一段**有上限的 grace buffer**,目的是吸收瞬时抖动而不是承担恢复语义:

- 进程内 `auditGraceBuffer`:固定容量 ring(建议 1k 条 manifest + 8MB chunk 总量上限)
- `required` 场景下,**只对 pre-dispatch 的最低必要持久化阶段**使用 grace buffer
- 请求线程在发往上游前最多同步等待 `audit_grace_window_ms`;期间后台重试 PG 写
- buffer 内时间窗口 `audit_grace_window_ms = 5000`(默认 5s)
- 5s 内 PG 恢复 → buffer 落 PG 成功 → 请求**继续放行到上游**
- 超过 5s 仍未落 → **请求仍未发往上游**,直接返回 `503`
- buffer 满时立即拒绝(不允许 buffer 替代 PG 容量)

**为什么不算"第二套 durability"**:进程挂掉 buffer 全丢,**与 `best_effort` 等价**,没有跨进程恢复承诺。它只是把 `required` 的可用性 SLO 从"PG p99.99"松到"PG p99.99 + 5s grace",没有降低 durability 保证。

注意:

- 一旦请求已经进入 `client.Do(req)` / `streamClient.Do(req)`,就**不再存在**"5s 后转 503"的选择
- post-dispatch 阶段若后续 capture 写 PG 失败,只能按 `partial` / `OpsEvent` 处理,不能回滚用户已发生的外部调用

**参数对外暴露**:

```yaml
content_audit:
  required_grace_window_ms: 5000
  required_grace_buffer_max_rows: 1000
  required_grace_buffer_max_bytes: 8388608
```

**指标**:`gateway_audit_grace_buffer_size` / `gateway_audit_grace_buffer_evictions_total` / `gateway_audit_grace_window_exceeded_total` 必须独立 publish。

### 4.5.2 `audit_mode` 切换粒度与优先级(2026-05-21 R-10 补订)

`best_effort` vs `required` 不能只在 platform-default 切换 — 需要按租户 / 路由级粒度独立配置。沿用现有 `PolicyResolver` 框架(`internal/auth/policy_resolver.go`,disclosure mode 也走这条),不新发明一套优先级。

**配置粒度**:

| 粒度 | 字段位置 | 写入方 |
|---|---|---|
| route | `RoutePolicy.AuditMode` | publisher / 上游管理面 |
| tenant | `TenantConfig.AuditMode` | publisher / 上游管理面 |
| key | `KeyMeta.AuditMode`(可选,P1 不做) | publisher / 上游管理面 |
| platform default | `PlatformConfig.ContentAudit.Mode` | publisher / 上游管理面 |

**优先级解析**(由高到低,first-match wins):

```
route_policy.audit_mode
  → tenant.audit_mode
  → platform_default.audit_mode
  → "best_effort" (hard fallback)
```

**in-flight 行为**:

- 模式快照在 `RequestContext` 建立时(decoder 成功后)冻结到 `rc.AuditMode`
- 之后请求生命周期内**不再读** PolicyResolver,即使配置 hot-update
- 这跟 disclosure mode 处理方式一致 — 一次请求一个语义,不会"半路从 best_effort 切到 required"造成行为错乱

**升级路径**(配置 hot-update 后已 in-flight 请求):

- 已通过 PolicyResolver 解析的请求按旧模式跑完
- 新到达的请求按新模式生效
- audit metric 加 label `mode={best_effort, required}` 便于事后区分

**沙箱保护**(防 misconfiguration):

- §10.1 启动期 strict validate 阶段对 route_policy / tenant config 的 `audit_mode` 校验:必须是 `best_effort` / `required` 之一,其他值 reject
- platform-default `audit_mode: required` **不被允许**(全站强合规会让任何 PG 抖动都打成 503,blast radius 过大)— 启动 strict validate 直接 reject

### 4.6 必须有 sampling 旋钮,但 required 模式不允许抽样

设计上必须支持:

- `sample_success_rate`
- `sample_error_rate`
- `sample_stream_rate`
- 按 tenant / route / provider / model policy 定义采样

规则:

- `required` 模式下,采样率固定为 `1.0`
- `best_effort` 模式下,允许按成功/失败/流式分开抽样
- 默认 rollout 建议先 `enabled=false`,按主体逐步放量,而不是全站 100%

---

## 5. 事件模型

### 5.1 `ContentAuditManifest`

建议新增:`internal/model/content_audit.go`

```go
type ContentAuditManifest struct {
    EventID          string              `json:"event_id"`
    RequestID        string              `json:"request_id"`
    PayloadID        string              `json:"payload_id"`
    AttemptID        string              `json:"attempt_id,omitempty"`
    AttemptIndex     int                 `json:"attempt_index,omitempty"`
    Kind             string              `json:"kind"` // client_request / upstream_request / upstream_response / client_response
    OccurredAt       time.Time           `json:"occurred_at"`

    ProviderID       string              `json:"provider_id,omitempty"`
    UpstreamModel    string              `json:"upstream_model,omitempty"`
    ResolvedApiType  string              `json:"resolved_api_type,omitempty"`
    ExecutedApiType  string              `json:"executed_api_type,omitempty"`
    InboundProtocol  string              `json:"inbound_protocol,omitempty"`
    ResponseContract string              `json:"response_contract,omitempty"`

    Method           string              `json:"method,omitempty"`
    Path             string              `json:"path,omitempty"`
    RawQuery         string              `json:"raw_query,omitempty"`
    URL              string              `json:"url,omitempty"`
    StatusCode       int                 `json:"status_code,omitempty"`
    Headers          map[string][]string `json:"headers,omitempty"`

    ContentType      string              `json:"content_type,omitempty"`
    ContentEncoding  string              `json:"content_encoding,omitempty"`
    BodyEncoding     string              `json:"body_encoding,omitempty"` // utf8 / base64
    Compression      string              `json:"compression,omitempty"`   // none / gzip

    TotalBytes       int64               `json:"total_bytes"`
    ChunkCount       int                 `json:"chunk_count"`
    SHA256           string              `json:"sha256"`

    Streamed         bool                `json:"streamed,omitempty"`
    Complete         bool                `json:"complete"`
    Truncated        bool                `json:"truncated,omitempty"`
    DisconnectStage  string              `json:"disconnect_stage,omitempty"`
    StreamEndReason  string              `json:"stream_end_reason,omitempty"`

    CaptureView      string              `json:"capture_view"` // client_raw / upstream_raw / client_final
    AuditMode        string              `json:"audit_mode,omitempty"`    // best_effort / required
    AuditStatus      string              `json:"audit_status,omitempty"`  // complete / partial / degraded / dropped

    StorageMode      string              `json:"storage_mode"` // inline / chunked / object_ref
    InlineBody       string              `json:"inline_body,omitempty"`
    ObjectRef        *ContentObjectRef   `json:"object_ref,omitempty"`

    RetentionClass   string              `json:"retention_class,omitempty"`
    ResidencyRegion  string              `json:"residency_region,omitempty"`
    SubjectLabels    map[string]string   `json:"subject_labels,omitempty"`
    Attributes       map[string]any      `json:"attributes,omitempty"`
}

type ContentObjectRef struct {
    Scheme string `json:"scheme"` // s3 / gcs / oss
    URI    string `json:"uri"`
    ETag   string `json:"etag,omitempty"`
}
```

### 5.2 `ContentAuditChunk`

```go
type ContentAuditChunk struct {
    EventID        string    `json:"event_id"`
    RequestID      string    `json:"request_id"`
    PayloadID      string    `json:"payload_id"`
    AttemptID      string    `json:"attempt_id,omitempty"`
    AttemptIndex   int       `json:"attempt_index,omitempty"`
    Kind           string    `json:"kind"`
    OccurredAt     time.Time `json:"occurred_at"`

    ChunkIndex     int       `json:"chunk_index"`
    ChunkCount     int       `json:"chunk_count,omitempty"`
    Data           string    `json:"data"`
    DataEncoding   string    `json:"data_encoding"` // utf8 / base64
    Compression    string    `json:"compression"`   // none / gzip
    SHA256         string    `json:"sha256,omitempty"`
    FinalChunk     bool      `json:"final_chunk,omitempty"`
}
```

### 5.3 必带字段说明

重写后必须补上的字段:

- `resolved_api_type`
- `executed_api_type`
- `capture_view`
- `audit_mode`
- `audit_status`
- `retention_class`
- `residency_region`

其中 `resolved_api_type` / `executed_api_type` 用于解决:

- 同一个 `provider_id` 下多个 binding 共存
- 回放 / 排障时必须区分到底走了哪条协议族

### 5.4 粒度约束(request 级 vs attempt 级)

必须在模型里显式区分"整请求一次"和"每个上游尝试一次",否则 fallback / reroute / retry 下无法可靠配对:

- `client_request`:**每个 request 最多一条**;`attempt_id/attempt_index` 留空
- `upstream_request`:**每个 upstream attempt 一条**
- `upstream_response`:**每个 upstream attempt 一条**(流式时同一 attempt 下一个 manifest + 多个 chunk)
- `client_response`:**每个最终外发响应一条**;若该响应来自上游调用,必须带最终胜出 attempt 的 `attempt_id/attempt_index`

建议:

- `attempt_index` 直接复用现有 executor / `RequestEventAttempt` 语义(第一次上游尝试为 `1`)
- 新增稳定 `attempt_id`(推荐 UUID),避免消费侧仅靠 `(request_id, attempt_index)` 做宽松 join
- `payload_id` 只标识"这份正文本体",**不能替代 attempt 维度**

### 5.4.1 `attempt_id` 生成模型与传播路径(2026-05-21 R-8 + M-11 补订)

`attempt_id` 不能依赖消费侧 join,必须在网关侧产生并贯穿全链路。**当前代码层 `AttemptPlan`(`internal/model/attempt.go:7`)没有 attempt id 字段,`RequestEventAttempt`(`request_context.go:388` 附近)也只用临时构造的 `AttemptIndex`** — Phase 1 必须把 AttemptID 同时挂到 AttemptPlan 和 RequestContext 两处。

#### 字段位置(M-11)

新增三处字段:

```go
// internal/model/attempt.go
type AttemptPlan struct {
    // ... existing fields ...
    AttemptID    string  // UUID,由 executor 在每次 attempt 开始时生成
    AttemptIndex int     // 1-based,跟 RequestEventAttempt 语义一致
}

// internal/model/request_context.go
type RequestContext struct {
    // ... existing fields ...
    CurrentAttemptID    string  // 当前 in-flight attempt 的 UUID
    CurrentAttemptIndex int     // 当前 in-flight attempt 的 1-based index
}

// internal/model/request_event.go (现有 RequestEventAttempt struct 扩展)
type RequestEventAttempt struct {
    // ... existing fields ...
    AttemptID string  // 跟 AttemptPlan.AttemptID 相同值
}
```

**为什么 plan 和 rc 都要持有**:

- `AttemptPlan` 是 per-attempt 数据载体,会被 transport / sse_transport / responder 直接消费 — 让 plan 自带 ID 避免下游再从 rc 反查("同一函数同时收 plan 和 rc"是当前签名,二者不一致会出错)
- `RequestContext` 是请求生命周期 owner,event/audit emit 时只看 rc,这条路径上 plan 已不可达
- 二者同步赋值:executor 生成 UUID 后**同时**写 `plan.AttemptID` + `rc.CurrentAttemptID = plan.AttemptID`,保证两个视图永远一致

#### 生成位置

`internal/dispatch/executor.go` 进入第 N 次上游尝试时(在 `BuildRequest` 之前):

```go
// 伪代码 — executor.go 内 attempt 循环开头
for i, plan := range plans {
    plan.AttemptID = uuid.NewString()
    plan.AttemptIndex = i + 1
    rc.CurrentAttemptID = plan.AttemptID
    rc.CurrentAttemptIndex = plan.AttemptIndex
    // ... transport.Do(rc, plan) ...
}
```

#### 重试时的语义

- 每次新 attempt 生成新 UUID,不复用旧 attempt 的 UUID
- 同一 attempt 下多个 manifest(`upstream_request` + `upstream_response`)共享同一 `attempt_id`
- 同一 attempt 下流式响应的多个 chunk 都带这个 `attempt_id`

#### 关联键的唯一性保证

- `(request_id, attempt_id)` 唯一确定一次上游交互
- `(request_id, attempt_index)` 仍保留作为 fallback,但消费侧应优先用 `attempt_id` 关联

#### `client_response` 与 attempt 的关系

- 当 `client_response` 是单 attempt 直接 forward 的结果 → manifest.AttemptID = 该 attempt 的 attempt_id
- 当 `client_response` 是 fallback 后最终胜出 attempt 的结果 → manifest.AttemptID = 最终胜出 attempt 的 attempt_id
- 当 `client_response` 是网关自己生成的拒绝响应(auth reject / planner reject) → manifest.AttemptID 留空,`attempt_index` 留空,消费侧据此识别"未发上游"的情况

#### 代码改造点

- `internal/model/attempt.go` 加 `AttemptID string` / `AttemptIndex int` 字段
- `internal/model/request_context.go` 加 `CurrentAttemptID string` / `CurrentAttemptIndex int`
- `internal/model/request_event.go` 给 `RequestEventAttempt` 加 `AttemptID string`
- `internal/dispatch/executor.go` 第 N 次循环开头生成 UUID,**同步赋值 plan + rc**(M-11 关键约束)
- `internal/observe/event_builders.go` 把 attempt_id 落进 `RequestEvent.attempts[]`
- `internal/upstream/transport.go` / `sse_transport.go` 接收 plan 后从 `plan.AttemptID` 直接取(不用反查 rc),audit capture 写入 manifest.AttemptID 时也走 plan
- 任何引用 `RequestEventAttempt` 的 builder 都补上字段

#### 验证

- 单测:同一请求 N 次重试 → 收到 N 个不同 attempt_id,但同 request_id
- 集成测试:audit manifest 表里 `(request_id, attempt_id)` UNIQUE 不冲突,但 `attempt_index` 在同 request_id 内可能出现 gap
- 跨字段一致性测试:同一 attempt 的 RequestEventAttempt.AttemptID == ContentAuditManifest.AttemptID == plan.AttemptID

---

## 6. 采集范围与采集时机

### 6.1 `client_request`

采集内容:

- method
- path
- raw query
- headers
- client 原始 body

采集时机:**ingress decoder 成功返回后立即采集**。

实现要求:

1. 不再让内容审计层去猜 `RawBody` / `EmbeddingBody` / `CountTokensBody`
2. 在 `RequestContext` 中新增统一字段:

```go
type RequestContext struct {
    ClientRequestHeaders     map[string][]string
    ClientRequestQuery       string
    ClientRequestBody        []byte
    ClientRequestContentType string
}
```

3. 各 decoder 负责把自己的真实入口请求统一写入这些字段

说明:

- 这一步是迁移,不是小修
- Embedding / CountTokens / Rerank 入口都要补齐

### 6.2 `upstream_request`

采集内容:

- 最终 URL
- method
- headers
- 最终 body

采集时机:**build 完最终 `*http.Request` 后、真正 `client.Do(req)` 前**。

实现要求:

1. 标准路径:adapter/build 阶段返回旁路 body snapshot,避免二次读取 `req.Body`
2. fast-path 请求若开启 upstream 审计:直接禁用 fast path,强制走完整构建路径
3. 不能只覆盖 chat/completions 标准 adapter 路径;必须覆盖现有所有 request build 分支,包括:
   - `BuildRequest(...)`
   - `BuildRequestRaw(...)`(启 upstream capture 时应禁用,转回标准路径)
   - embedding 专用构建路径
   - `count_tokens` 专用构建路径
   - 后续 rerank / 其他 capability 的专用构建路径
4. manifest 必须记录:
   - `resolved_api_type`
   - `executed_api_type`
   - `upstream_full_url`

说明:

- 这是"协议适配排障最关键"的 capture
- 因此必须进入首批可交付范围,不能排到后面再补

### 6.3 `upstream_response`

#### 非流式

采集内容:

- status code
- headers
- raw response body

采集时机:`io.ReadAll(resp.Body)` 之后。

#### 流式

采集内容:

- 每个原始 SSE event block
- 顺序号
- 完成态 / 截断态 / 中断原因

采集时机:`sse_transport` 逐个读取 upstream event 时。

说明:

- 这份是 **pre-scrub / upstream 真实视图**
- 必须和 `client_response` 分开

### 6.4 `client_response`

采集内容:

- status code
- headers
- 最终写回客户端的真实 body / SSE 字节流

采集时机:**真实 write path 上**。

新增:`AuditCaptureWriter`

职责:

- 拦截 `WriteHeader`
- 拦截 `Write`
- 记录最终出站字节
- 支持 `Flush()` / `Unwrap()` / `InjectFinalUsageIfNeeded()` 透传

接入边界:

- `client_response` 的内容审计作用域从 **decoder 成功、`RequestContext` 已建立之后**开始
- 因此应覆盖:
  - auth reject
  - planner reject
  - 幂等 replay
  - responder 正常/异常写回
  - stream path
- 但**不覆盖** decoder 之前 / middleware 之前的早期拒绝(例如 body-too-large、panic middleware 直接写协议错误、pre-RC parse failure);这些继续由现有轻量事件与接入层日志承担

流式场景必须用"写调用顺序"表达,而不是只写 wrapper 名字,避免再产生内外层歧义。

**当前代码 wrap 顺序**(`internal/dispatch/executor.go:974-989`,从内到外):

```text
real ResponseWriter
  -> SSETransformWriter (inner)
  -> SSEDisclosureWriter (outer,transport 直接持有它写)
```

`sse_transport` 调最外层 `SSEDisclosureWriter.Write(data)`,disclosure 处理后 forward 给 inner 的 `SSETransformWriter`,最后写 real。

**设计目标的 wrap 顺序**(在 SSETransform 与 real 之间插入 `AuditCaptureWriter`):

```text
real ResponseWriter
  -> AuditCaptureWriter (新增,最内层,贴近 real)
  -> SSETransformWriter
  -> SSEDisclosureWriter (transport 直接持有它写)
```

对应的**写调用顺序**(caller 视角):

```text
transport writes upstream event
  -> SSEDisclosureWriter
  -> SSETransformWriter
  -> AuditCaptureWriter
  -> real ResponseWriter
```

注意:

- 这里捕到的是 **post-transform + post-disclosure** 的客户端最终视图(完全等价于"即将落 socket 的 bytes")
- `AuditCaptureWriter` 必须是**最内层**(最靠近 real),而不是最外层 — 这跟 2026-05-19 首版的描述方向一致,但 2026-05-21 第三轮代码核对发现 §6.4 原图中 `SSETransform` 与 `SSEDisclosure` 位置颠倒(代码注释 `executor.go:967-969` "Disclosure filter runs LAST (outermost)" 是 wrap 视角,不是数据处理视角),本节已纠正
- 非流式场景同理:`AuditCaptureWriter` 必须在 `responder.go` 真正 `WriteHeader` / `Write` 之前的最内层位置,记录"最后落到 socket 的字节"
- §11.4 改造任务必须按本节修正后的顺序实施,不要按 2026-05-19 首版图改

### 6.4.1 `InjectFinalUsageIfNeeded` 兜底路径验证

SSE 流末尾 gateway 通过 `InjectFinalUsageIfNeeded` 合成一个 `usage` chunk 注入到客户端(`internal/response/sse_transform.go:124-159` + `internal/upstream/sse_transport.go:204-207`)。

**代码现状**(2026-05-21 核对,M-7):

- 当前实现走标准 SSE chain — `SyntheticFinalUsageEvent()` → `formatEvents()` → `w.inner.Write(...)`,与普通 SSE chunk 等价
- `SSEDisclosureWriter.InjectFinalUsageIfNeeded()`(`sse_disclosure_writer.go:82-87`)也做 transparent forward
- 因此当前代码下注入字节会自然流经任何 wrap chain;**风险不在"绕过 Write",而在"wrap 顺序调整后 AuditCapture 仍然在 Inject 写入路径上"**

约束:

- §6.4 修订后的 wrap 顺序(SSEDisclosure → SSETransform → AuditCapture → real)实施时,**必须验证 `InjectFinalUsage` 仍然流经 AuditCapture**
- 任何未来引入的 fast-forward shortcut(eg. SSE injector 直接 hold real writer)**都属于 audit blind spot,设计阶段拒绝**
- Phase 2 必须有 acceptance test:发起一个 OpenAI inbound + 走 `injectFinalUsage` 路径的请求,断言 `audit_capture.client_response.body` 字节序列**必含**注入的 usage chunk
- 测试名建议:`TestAuditCapture_ClientResponse_IncludesInjectedFinalUsage`
- 同时补一条"chain 中插入 mock writer 验证 Inject 流经" 的单测,锁死结构

---

## 7. 存储、发送与恢复模型

### 7.1 总体原则

内容审计的 durable source of truth 改为 PG,推荐拆成两层:

1. **内容表层**:保存 manifest/chunk 的真实持久化记录
2. **投递层**:后台 relay 把这些记录发往 Kafka / Redis Stream / object store

#### 7.1.1 为什么不直接把所有大正文塞进现有 `gw_event_outbox`

原因不是"不能用 PG",而是:

- 当前 outbox 是"每条事件一行"的轻量模型
- 超大正文会显著放大单行 payload、重放开销和 admin debug 复杂度

因此重写后的建议是:

- 复用 PG reliability 模型
- 但内容正文使用 sibling tables,而不是粗暴塞回现有轻量 outbox 表

#### 7.1.2 推荐表模型

建议新增:

- `gw_content_audit_manifest`
- `gw_content_audit_chunk`
- `gw_content_audit_delivery`

职责:

- `manifest`:元数据、完成态、存储模式、治理字段
- `chunk`:正文分片数据
- `delivery`:发往 Kafka / Redis / object store 的投递状态、重试、dead-letter

**Join key 规则**(2026-05-21 R-9 补订):

- **唯一关联键 = `payload_id`**(`ContentAuditManifest` 与 `ContentAuditChunk` 共享的字段)
- `gw_content_audit_chunk.payload_id` **建 FOREIGN KEY 引用** `gw_content_audit_manifest.payload_id`
- 长流场景(§7.2.1 两阶段):manifest 行先 INSERT(start_manifest,`complete=false`)→ chunk 陆续写入引用同一 payload_id → manifest UPDATE 补完字段(end_manifest)。FK 不冲突,因为 manifest 行始终存在
- `event_id` / `request_id` / `attempt_id` **不**作为表间 FK,仅作消费侧 query 过滤条件
- `payload_id` 在 manifest 上加 UNIQUE 约束(每份正文一行 manifest);chunk 上加 `(payload_id, chunk_index)` 复合 UNIQUE 防重复写入

**索引建议**:

- manifest 表:`PRIMARY KEY (payload_id)` + `INDEX (request_id, kind)` + `INDEX (occurred_at)` 配 retention scan
- chunk 表:`PRIMARY KEY (payload_id, chunk_index)` — chunk 拉取永远按 (payload_id, ASC chunk_index)
- delivery 表:`PRIMARY KEY (payload_id, sink)` — 一份 payload 对每个 sink 一行投递状态

这样仍然是一套 PG durability / retry / recovery 语义,而不是第二套 SQLite 体系。

#### 7.1.3 PG 表分区策略(2026-05-21 R-11 补订)

**量级估算**(10w 用户 / 1% 在线 / 5% SSE 同时流):

- 短连接 QPS:1000 × 平均 3 manifest(client_request + upstream_request + upstream_response/client_response)= **3000 manifest/s**
- SSE 流:5000 并发流 × 平均 100 chunk/流 / 30s 生命周期 = **~17k chunk/s**
- 一天 manifest 行数:3000 × 86400 ≈ **2.6 亿**
- 一天 chunk 行数:17k × 86400 ≈ **14.7 亿**

**单表撑不住**:PG 单表 1 亿行已经接近 vacuum / index rebuild / partition prune 阈值,**Phase 1 上线一周必须重做表结构**。

**分区方案候选**(Phase 0 spike 决定):

| 方案 | 优点 | 缺点 | 适用 |
|---|---|---|---|
| **按 `occurred_at` 按天 RANGE 分区** | retention drop partition 即可,O(1) 删除;时间局部性好 | 分区表 DDL 升级麻烦;`payload_id` join 需要把分区键带上 | **推荐默认**(配合 retention class 短/标准/长) |
| 按 `request_id` HASH 分区 | 写入压力分散到 N 张子表,锁竞争降低 | retention 删除变成全表 DELETE,vacuum 压力大 | 仅在写入热点严重时考虑 |
| 不分区,放 ClickHouse / TimescaleDB | OLAP 写入吞吐高,内置时间分区 | 引入新基础设施依赖,与 §4.2 "PG only" 决策冲突,运维负担+1 | 若 Phase 0 显示 PG 单机扛不住才考虑 |

**默认推荐组合**(待 Phase 0 spike 验证):

- manifest 表:按 `occurred_at` 每天一个分区(`gw_content_audit_manifest_20260521` 等),保留 30 天(默认 retention),drop 30+ 天前分区
- chunk 表:同上按天分区,与 manifest 同步 drop(payload_id FK 在分区内有效)
- delivery 表:**不分区**(写入量小,retention 7 天,周期性 DELETE)

**Phase 0 spike 必须验证**:

- 按天分区 + 14.7 亿 chunk/天 的写入吞吐能不能扛(单机 PG WAL 上限)
- 跨分区 query(消费侧按 request_id 查最近 N 天)的性能
- retention drop 一个分区时是否会阻塞写入

### 7.2 写入路径

#### 小中包

- 请求线程在采集完成后,直接把 manifest/chunk 写入 PG
- 事务提交成功后,请求即可继续
- 后台 relay 异步发送到目标 sink

#### 大包 / 长流

- recorder 边采边切 chunk
- chunk 可以逐段落 PG,而不是先拼成完整大字符串
- 这样即使流很长,也不依赖无限内存

#### 7.2.1 长流 manifest 两阶段提交

单条 SSE 流可能跑 10 分钟以上。等流结束才一次性写 manifest 是危险的 — 进程在流末尾挂掉,**该请求所有元数据全丢,已写入的 chunk 变孤儿**。

约束:

- **start_manifest**:流开始(首字节到达 / 首 chunk 写入前)即刻写一行 manifest,标 `complete=false`
- 字段填能确定的:`request_id` / `provider_id` / `resolved_api_type` / `headers` / `status_code` / `capture_view`
- 字段留空:`total_bytes` / `chunk_count` / `sha256` / `streamed=true` 但 `complete=false`
- **end_manifest**:流结束(正常 message_stop / [DONE] / 客户端断 / 上游断 / timeout)UPDATE 该行
- 字段补齐:`complete` / `truncated` / `disconnect_stage` / `stream_end_reason` / `total_bytes` / `chunk_count` / `sha256`
- 进程挂掉但 start_manifest 已落:**janitor worker** 扫描 `complete=false AND start_at < now() - X` 的孤儿 manifest,根据已写 chunk 推断状态,标 `audit_status=orphan_recovered`
- janitor 必须存在,否则孤儿 manifest 永久占位

**回放语义**:
- 消费方拿到 manifest 必须检查 `complete` 字段,`false` 不能假定数据完整
- chunks 表与 manifest 通过 `payload_id` 关联(manifest UPDATE 不影响已写 chunk)

#### object store offload

对于超出阈值的 payload:

1. 请求线程仍先把 chunk durable 写入 PG
2. 后台 compactor/uploader 再把这些 chunk 聚合上传 object store
3. 上传成功后把 manifest 更新为 `storage_mode=object_ref`
4. 达到 retention / compaction 条件后提前删除 PG chunk

要点:

- **object store 只是二级存储 / 成本优化,不是第一持久化边界**
- 这样才能避免本地 `/tmp` durability 问题

### 7.3 发送语义

#### 默认策略

- 请求线程只负责"写 PG durable 记录"
- 不在请求线程等待 Kafka / Redis / object store ack
- relay worker 负责最终发送

#### 7.3.1 默认 sink 与消费方向(2026-05-21 R-12 补订)

**默认 sink**:Kafka topic(配置见 §10),理由:

- 复用网关现有 Kafka 主线(`internal/observe` 已有 `KafkaEmitter`),不引入新组件
- consumer 端解耦 — 各下游消费方可各自订阅,不影响网关
- Phase 1 上线后默认配置 `kafka_topic_manifest=gw.content.audit.manifest` / `kafka_topic_chunk=gw.content.audit.chunk`

**Redis Streams 作备选**:仅在 Kafka 不可用的小规模部署使用,P1 不主推

**object store 是二级冷存储**:Phase 3 才开,**Phase 1 不实施**;Phase 1 数据完全靠 Kafka topic + PG 表

**消费方向**(下游谁吃这些数据):

| consumer | 用途 | 接收方式 |
|---|---|---|
| billing 对账 | 与 UsageEvent 对账 / 异常 prompt 排查 | Kafka topic `gw.content.audit.manifest` 元数据流 |
| 客户支持工单系统 | 按 request_id 拉客户争议样本(§15.1 工单查询接口) | `/admindebug/audit/case-lookup` API 实时查 PG |
| 合规审计归档 | 长期保留(`legal_hold`) | Kafka topic → 归档数仓 → object store 长存 |
| 模型质量分析 | prompt/response 分析(脱敏后) | Kafka topic → 数仓 ETL |

**重要边界**:下游消费方**不直接读 gateway PG audit 表** — 走 Kafka topic 解耦,避免反向依赖 gateway 数据面表结构

#### 故障处理

- relay 失败:保留在 `gw_content_audit_delivery`,指数退避重试
- 超过最大尝试次数:进入 dead-letter
- 同时发 `OpsEvent`,并在 `RequestEvent.Alert` 中标注 `content_audit_delivery_failed`

### 7.4 fail-open / required 细化

#### `best_effort`

- PG 写失败时:
  - 记录告警
  - 主请求继续
  - `audit_status=degraded`

#### `required`

- 在上游 dispatch 之前,如果 `client_request` 最低必要持久化失败:直接 `503`
- 若启用 grace buffer,则请求线程最多阻塞到 `required_grace_window_ms`;窗口内 durable 成功才允许继续 dispatch
- 在 upstream 过程中若后续 capture 持久化失败:
  - 不能回滚已经发出的上游调用
  - 请求继续返回
  - `audit_status=partial`
  - 发 `OpsEvent`
  - 后台人工介入

最低必要持久化建议定义为:

- `client_request` manifest + body
- 若配置要求 upstream 审计,则还包括 `upstream_request` manifest + body

---

## 8. 大小策略与采样策略

### 8.1 大小分层

建议保留三档语义,但把第一持久化边界统一改成 PG:

- `<= inline_max_bytes`:`inline`
- `> inline_max_bytes && <= object_ref_threshold_bytes`:`chunked`
- `> object_ref_threshold_bytes`:先 `chunked in PG`,后台再 `object_ref`

建议默认值:

- `inline_max_bytes = 64KB`
- `chunk_bytes = 256KB`
- `object_ref_threshold_bytes = 1MB`
- `single_payload_max_bytes = 20MB`

说明:

- `single_payload_max_bytes` 是平台保护阈值,不是"理论无限支持"承诺
- 超阈值时必须显式标记 `truncated=true`

### 8.2 sampling

建议新增:

```yaml
content_audit:
  enabled: false
  mode: best_effort
  sample_success_rate: 0.0
  sample_error_rate: 1.0
  sample_stream_rate: 0.0
```

规则:

- `required` 模式自动强制所有 sample rate = `1.0`
- 首次 rollout 建议先只开错误流量与灰度主体
- `upstream_request` / `upstream_response` 一旦启用,应成对开启,避免只留单边视图

---

## 9. 安全、合规与治理

这是本设计必须前置写清楚的一章,不再作为"上线后再补"。

### 9.1 数据分类

内容审计默认落入高敏感级别,因为可能包含:

- 用户 prompt / completion
- tool args
- 文件片段
- 内部业务标识
- API key / session token / cookie / bearer token

因此它不是普通日志。

### 9.2 默认脱敏规则(allowlist 优先)

**根本原则**:黑名单(denylist)天然漏列等死 — 新 provider 加 `X-MyProvider-Secret` 或新业务字段里塞 `internal_token`,不在列表 → 原文进 audit → 泄漏。**改用 allowlist 默认**。

#### 9.2.1 Headers — allowlist 默认

**允许原文记录的 header**(业务无关 / 公共语义):

- `Content-Type` / `Content-Encoding` / `Content-Length` / `Accept` / `Accept-Encoding` / `Accept-Language`
- `User-Agent`
- `Origin` / `Referer`(部分 PII 风险,可由 policy 关闭)
- `X-Request-Id` / `X-Correlation-Id`(自家追踪头)
- `X-Forwarded-For` / `X-Real-IP`(PII,policy 控制)
- 平台自定义业务标签头:`X-Account-Id` / `X-Project-Id` 等(清单由 platform config 维护)

**任何不在 allowlist 的 header → mask 为 `<redacted:hdr_name>`**

显式 redact 的 header 名(即使 allowlist 列错也强制 mask):

- `Authorization` / `Proxy-Authorization` / `Cookie` / `Set-Cookie`
- `x-api-key` / `api-key` / `x-goog-api-key` / `anthropic-api-key` / `azure-api-key` 等已知 provider 鉴权头
- 网关内部管理头(`X-Admin-Token` / `X-Internal-*`)

#### 9.2.2 Body — per-route schema-aware 信任

`client_request` 与 `upstream_request` 的 scrub 规则不能共用一套键空间:

- `client_request`:按**入站 endpoint / inbound protocol**维护信任字段路径
- `upstream_request`:按**`executed_api_type` / 实际上游 wire shape**维护信任字段路径
- `upstream_response`:默认不做 body schema allowlist;仅做 header allowlist + secret regex / PII 兜底,避免把 provider 原始错误体误当成某个入站协议结构去解析

对 `client_request`,按入站 endpoint 维护"信任字段路径"清单(默认所有其他路径都 mask)。**2026-05-21 M-8 核对后清单覆盖全部 10 个真实注册 endpoint**(`internal/ingress/decoder_registry.go`):

| Inbound endpoint | 信任原文记录的字段 | 其他字段处理 |
|---|---|---|
| `/v1/chat/completions` | `model` / `messages[].role` / `messages[].content` / `messages[].tool_calls` / `tools` / `temperature` / `max_completion_tokens` / `stream` / `response_format` | 默认 mask 任何顶层未知字段 |
| `/v1/responses` (OpenAI Responses) | `model` / `input` / `instructions` / `tools` / `response_format` / `stream` / `previous_response_id` / `reasoning` / `metadata`(per-key allowlist) | 默认 mask 任何顶层未知字段 |
| `/v1/messages` (Anthropic) | `model` / `system` / `messages[].role` / `messages[].content` / `tools` / `max_tokens` / `stream` | 同上 |
| `/v1/messages/count_tokens` (Anthropic) | `model` / `system` / `messages[].role` / `messages[].content` / `tools` | 同上 |
| `/v1beta/models/{model}:generateContent` (Gemini) | `contents[].role` / `contents[].parts` / `systemInstruction` / `generationConfig.*` / `tools` | 同上 |
| `/v1/embeddings` | `model` / `input` / `dimensions` / `encoding_format` | 同上 |
| `/api/paas/v4/chat/completions` (Zhipu GLM) | 同 `/v1/chat/completions` | 同上 |
| `/api/coding/paas/v4/chat/completions` (Zhipu GLM Coding) | 同 `/v1/chat/completions` | 同上 |
| `/api/paas/v4/embeddings` (Zhipu) | 同 `/v1/embeddings` | 同上 |

**注**:Zhipu 三个 endpoint 跟 OpenAI 同结构,但 schema-aware 信任清单必须独立注册 — 不能"按 inbound 协议族共享",因为 `executed_api_type` 区分要保留(`glm` / `glm_coding` / `openai`)。
**注**:`/v1/responses` 的 `metadata` 字段是开放 map,需要二级 allowlist:租户/平台可配 `metadata` 内部哪些 key 算业务标签可原文,其他默认 mask。

**关于 `/v1/rerank`**(2026-05-21 H-2 补订,降级为 Phase 1 不覆盖):

- `internal/ingress/decoder_rerank.go:81` 已有 rerank decoder,`internal/upstream/protocol/protocol.go:135` 有 `RerankAdapter` 接口
- **但** `internal/upstream/transport.go:416-452` 的 `Transport.Do` 只识别 `CountTokensBody` / `EmbeddingBody` / 通用 chat 三条 request build 分支,**没有 rerank 分支** — 即上游 rerank 实际未接通
- 因此 rerank 入口在 Phase 1 时点既无法做 `upstream_request` / `upstream_response` capture(transport 跑不到),也不应假定 `client_response` capture 走标准 responder 路径
- **Phase 1 不覆盖 `/v1/rerank` 的任何 audit kind**;`client_request` 即使想采也只能裸记 `rc.RawBody` + `rc.RerankRequest`(结构化),没有完整链路语义,不算 first-class endpoint
- 等 transport.Do 加上 rerank build 分支后,在后续 minor release 把 `/v1/rerank` 加回上表 + 加上 schema-aware 信任清单

依赖关系:`/v1/rerank` 的 audit 覆盖是 **rerank capability prerequisite 的下游**,不是 audit Phase 1 的范围。

#### 9.2.3 字面量正则兜底(在 allowlist 字段内部)

即使在信任字段内(如 `messages[].content` 用户文本),仍跑一遍模式匹配兜底:

- `Bearer\s+[A-Za-z0-9_\-\.]{20,}` → mask
- `sk-[A-Za-z0-9]{20,}` / `sk-proj-[A-Za-z0-9]{20,}` / `tk-[A-Za-z0-9]{15,}` / `rk-[A-Za-z0-9]{15,}` → mask
- `[A-Z0-9]{20,}[A-Z0-9\-_]{20,}`(粗 token shape) → mask
- 邮箱(可选,按租户 PII policy 决定)
- 信用卡号(Luhn 校验)/ 中国身份证号(按 PII policy)

#### 9.2.4 配置开关

```yaml
content_audit:
  scrub:
    header_allowlist: [Content-Type, Accept, User-Agent, X-Request-Id, ...]
    body_schema_aware: true
    secret_regex_pass: true
    pii_email: false
    pii_id_number: true
```

说明:

- "记录所有业务参数"不等于"把平台密钥也原样外发"
- allowlist 比 denylist 安全得多 — 漏列 allowlist 顶多是少看到字段,漏列 denylist 直接泄密
- per-route schema 需要维护,但只覆盖网关支持的入站协议(目前 6-8 个),可控

### 9.3 encryption-at-rest

必须支持:

- PG 字段加密(推荐 envelope encryption,KMS 管理 DEK/KEK)
- object store `SSE-KMS`
- 管理员调试界面默认不展示原文,仅授权角色可按需解密

### 9.4 retention

建议引入 `retention_class`:

- `short`:7 天(仅运维排障使用,业务争议不够回溯)
- `standard`:**30 天**(默认 — 覆盖大部分客户争议回溯窗口)
- `extended`:90 天(合规要求场景)
- `legal_hold`:显式人工保留(不参与自动清理)

**默认值**(2026-05-21 R-12 补订):

- **正文类审计 Phase 1 默认 `standard` = 30 天**(不是 7 天 — 客户争议工单平均处理周期 15-21 天,7 天数据会等不到回放就被删)
- 非正文元数据保留更久(60 天起,看 §15 PG view query 需求)
- object store 与 PG chunk 必须使用一致的 TTL 策略
- `retention_class_default: standard` 写入 platform config,租户/路由可单独 override 到 `short` / `extended`

**自动清理执行方式**:

- 配合 §7.1.3 按天分区方案:retention 到期 = drop partition,O(1) 删除,无 vacuum 压力
- janitor worker 每天扫一次,drop 超期分区,记 `OpsEvent` 审计

### 9.5 right-to-erasure

必须支持按以下维度删除:

- `request_id`
- `key_id`
- `subject_labels`(例如 organization/team/project/end_user)
- 时间窗口

删除动作包括:

1. 标记 manifest 删除
2. 删除/覆写 PG chunk
3. 删除 object store 对象
4. 写审计删除记录(不是删完无痕)

### 9.5.1 `subject_labels` canonical projection 契约(2026-05-21 M-10 补订)

`SubjectLabels` 在 §5.1 manifest 里是 `map[string]string`,被 §9.5 erasure / §15.1 case lookup 当成稳定键使用。**但当前代码层的 ScopeAttrs 是 opaque 自由形态** — `internal/model/request_context.go:17-21` 注释明确"gateway treats it as a freeform key/value map and never assumes any specific dimension name exists"。如果不补 canonical projection 契约,以下问题会暴露:

- 不同租户 ScopeAttrs 字段名漂移(eg. 一边写 `tenant_id`,一边写 `org_id`)→ erasure 跨租户失效
- 重命名(eg. `team_id` → `workspace_id` 的迁移期)→ 历史 audit 删不掉
- 缺失维度(eg. 某 key 没设 `end_user`)→ end_user 维度 erasure 查不到记录

**canonical projection 规则**(audit 系统专用,不影响 ScopeAttrs 本身的 opaque 语义):

```go
// internal/observe/subject_projection.go  (新增)
//
// ProjectSubjectLabels 从 rc.ScopeAttrs 投影出 audit-canonical 键集。
// 不修改 rc.ScopeAttrs;仅在 BuildContentAuditManifest 时调用。
//
// 投影规则:
//   ScopeAttrs[src] → SubjectLabels[dst]
// 缺失的 src → SubjectLabels[dst] 不存在(不写空字符串占位)
func ProjectSubjectLabels(scope map[string]string) map[string]string {
    out := make(map[string]string)
    for src, dst := range subjectProjectionMap {
        if v := strings.TrimSpace(scope[src]); v != "" {
            out[dst] = v
        }
    }
    return out
}

// 投影表(platform 默认,可由上游管理面下发覆盖)
var subjectProjectionMap = map[string]string{
    "tenant_id":    "tenant",      // 租户(多租户隔离 + 合规归档)
    "workspace_id": "workspace",   // 工作空间(team / project)
    "app_id":       "app",         // 应用(同租户内 SaaS app)
    "project_id":   "project",     // 项目(可选,与 workspace 并存)
    "end_user":     "end_user",    // 终端用户(GDPR / CCPA 个人删除)
    "region":       "region",      // 区域(residency,与 §9.6 residency_region 联动)
    "cost_center":  "cost_center", // 成本中心(可选)
}
```

**投影表来源与下发**:

- platform 默认投影表写死在 gateway 代码(上面 7 个 canonical key),覆盖大部分 SaaS 场景
- 租户级 override:`TenantConfig.SubjectProjection map[string]string`(`internal/runtime/tenant_store.go` 扩展),允许租户在 ScopeAttrs 用自家命名(eg. `customer_id` 而非 `tenant_id`)
- 优先级:`tenant.SubjectProjection` → `platform.SubjectProjection`(可空)→ 上面 hard-coded 默认

**重命名迁移**(eg. `team_id` 升级为 `workspace_id`):

- 在 publisher 端临时双写:`ScopeAttrs["team_id"]` 和 `ScopeAttrs["workspace_id"]` 同时填同值
- 投影表临时支持双 src key 映射到同一 dst:`{"team_id": "workspace", "workspace_id": "workspace"}`
- 历史 audit 行靠老投影查找;新写入只看新键
- 老 key 用满 retention 周期(默认 30d)后,从 publisher 停写 + 投影表删 old src key

**缺失 canonical key 时的兜底**:

- 不强制要求所有 7 个 canonical key 都存在;实际 SubjectLabels 可能只有 `tenant` 一个
- erasure 调用方必须按存在的 canonical key 做精确匹配,不允许"`tenant=*`"通配
- case lookup(§15.1)允许 query 多 canonical key 交集(eg. `tenant=A AND end_user=B`),缺失 canonical key 的 manifest 不命中

**对外暴露的 SubjectLabels 范围**:

- §15.1 "客户支持工单跟单"角色只能 query 自己有权限的 canonical key(eg. SaaS app 维度 query 只能 within 自己 app_id)
- 普通研发(排障)拿到的 manifest 字段中 SubjectLabels 默认 mask 个人信息字段(`end_user` 默认 redact 到 hash);合规角色才能看 raw
- §15.1 接口实现层依据当前调用者角色决定 SubjectLabels 字段过滤,而非 manifest 入库时过滤(入库保留全量便于后期合规查询)

**测试约束**(§17.6 安全测扩展):

- 写一组 fixture 验证 7 个 canonical key 投影正确
- 测试 tenant override + platform default 的合并优先级
- 测试缺失 ScopeAttrs key 时 SubjectLabels 不留空 placeholder
- 测试重命名双写期 invariant

### 9.6 residency

必须支持:

- 按区域选择 PG 集群 / object bucket
- `residency_region` 写入 manifest
- 不允许跨区后台 worker 把正文搬出受限区域

### 9.7 access control

建议分离三类权限:

- 平台运维:看状态、看大小、看失败原因,不默认看正文
- 合规/审计:可审批后查看正文
- 普通研发:默认只看摘要、哈希、告警,不看正文

---

## 10. 配置设计

```yaml
content_audit:
  enabled: false
  mode: best_effort                # best_effort / required

  capture_client_request: true
  capture_upstream_request: false
  capture_upstream_response: false
  capture_client_response: true
  capture_headers: true

  disable_fast_path_when_upstream_capture: true

  sample_success_rate: 0.0
  sample_error_rate: 1.0
  sample_stream_rate: 0.0

  redact_credentials: true
  scrub_body_secrets: true

  inline_max_bytes: 65536
  chunk_bytes: 262144
  object_ref_threshold_bytes: 1048576
  single_payload_max_bytes: 20971520

  compression: gzip

  retention_class_default: standard
  residency_region_default: cn-north-1

  sink:
    kafka_topic_manifest: gw.content.audit.manifest
    kafka_topic_chunk: gw.content.audit.chunk
    object_store_enabled: false
    object_bucket: ""
    object_prefix: gateway-content/
```

说明:

- `capture_upstream_request/upstream_response` 默认关闭,避免一上来就禁用 fast path
- `required` 模式仅允许在主体级策略中按需启用,不建议全站默认

### 10.1 启动期 strict validate

启动期对 `content_audit.*` 配置做硬校验,**不合理的组合直接拒绝启动**而不是 silent 接受导致后续行为诡异:

- `capture_upstream_request != capture_upstream_response` → reject,error log "upstream capture must be enabled in pairs (req+resp); single-side leaves blind spot"
- 平台 default `disable_fast_path_when_upstream_capture: false` 但同时 `capture_upstream_request: true` → reject,error log "platform-wide capture_upstream_request with fast-path enabled is a known footgun; either disable fast-path or limit upstream capture to subject-level policy"
- `mode: required` 但 `sample_*_rate < 1.0` → 自动 upgrade 到 1.0 + warn log(doc §4.6 已说明,validate 兜底)
- `inline_max_bytes > chunk_bytes` → reject,配置错乱

### 10.2 capture_upstream 是主体级覆盖优先

**强制**:`capture_upstream_request` / `capture_upstream_response` **不应**在 platform-default 直接打开(fast-path 全局退化风险)。

- platform-default 永远 `false`
- 主体级(tenant / route / provider / model policy)按需 override 到 `true`
- override 时校验 `disable_fast_path_when_upstream_capture: true` 必须 true(hard cap,platform-default 关不动)

实现侧:

- platform config validate 阶段如果发现 `capture_upstream_*: true`,error log 提示"应改在主体级 override"
- 主体级 policy 应用阶段如发现 `disable_fast_path_when_upstream_capture: false` 且 `capture_upstream_*: true` → reject 这条 policy

### 10.3 三端 schema 契约(2026-05-21 H-1 补订)

§4.5.2 提到 `RoutePolicy.AuditMode` / `TenantConfig.AuditMode` / `PlatformConfig.ContentAudit.Mode`,但**当前代码这三个字段都不存在**:

- `internal/model/route_policy.go:10` 的 `RoutePolicy` 只有 `PreferredProviders / AllowFallback / MaxAttempts / Strategy / RequiredCapabilities / RequiredParams / ComplianceTags / Compliance` 八个字段
- `internal/model/policy.go` 的 `allowedPolicySemanticMatrix` 只认 `budget` / `concurrency` / `rate_limit` 三类 policy_type,`PolicySchemaVersion=2`
- `configsync.PlatformConfig` 没有 `ContentAudit` 子结构

Phase 1 必须先把这三处 schema 拉通,否则 §4.5.2 的优先级解析无 input。**这是一个跨仓 schema 变更**,涉及上游管理面(写)/ publisher(投影)/ gateway(读),按下述纪律推进。

#### 10.3.1 字段位置(gateway 侧)

```go
// internal/model/route_policy.go
type RoutePolicy struct {
    // ... existing fields ...
    AuditMode    string                  `json:"audit_mode,omitempty"`  // "" / "best_effort" / "required"
    AuditCapture *AuditCaptureOverride   `json:"audit_capture,omitempty"`
}

// internal/model/route_policy.go 新增
type AuditCaptureOverride struct {
    ClientRequest    *bool    `json:"client_request,omitempty"`
    UpstreamRequest  *bool    `json:"upstream_request,omitempty"`
    UpstreamResponse *bool    `json:"upstream_response,omitempty"`
    ClientResponse   *bool    `json:"client_response,omitempty"`
    SampleSuccess    *float64 `json:"sample_success_rate,omitempty"`
    SampleError      *float64 `json:"sample_error_rate,omitempty"`
    SampleStream     *float64 `json:"sample_stream_rate,omitempty"`
    RetentionClass   string   `json:"retention_class,omitempty"`
}

// internal/runtime/tenant_store.go 现有 TenantConfig 扩展
type TenantConfig struct {
    // ... existing fields ...
    AuditMode    string                  `json:"audit_mode,omitempty"`
    AuditCapture *AuditCaptureOverride   `json:"audit_capture,omitempty"`
}

// internal/configsync/types.go PlatformConfig 扩展
type PlatformConfig struct {
    // ... existing fields ...
    ContentAudit *ContentAuditPlatformConfig `json:"content_audit,omitempty"`
}

// internal/configsync/types.go 新增 — 镜像 §10 yaml block
type ContentAuditPlatformConfig struct {
    Enabled                            bool                    `json:"enabled"`
    Mode                               string                  `json:"mode"`  // best_effort / required
    CaptureClientRequest               bool                    `json:"capture_client_request"`
    CaptureUpstreamRequest             bool                    `json:"capture_upstream_request"`
    CaptureUpstreamResponse            bool                    `json:"capture_upstream_response"`
    CaptureClientResponse              bool                    `json:"capture_client_response"`
    CaptureHeaders                     bool                    `json:"capture_headers"`
    DisableFastPathWhenUpstreamCapture bool                    `json:"disable_fast_path_when_upstream_capture"`
    SampleSuccessRate                  float64                 `json:"sample_success_rate"`
    SampleErrorRate                    float64                 `json:"sample_error_rate"`
    SampleStreamRate                   float64                 `json:"sample_stream_rate"`
    RetentionClassDefault              string                  `json:"retention_class_default"`
    ResidencyRegionDefault             string                  `json:"residency_region_default"`
    RequiredGraceWindowMs              int                     `json:"required_grace_window_ms"`
    RequiredGraceBufferMaxRows         int                     `json:"required_grace_buffer_max_rows"`
    RequiredGraceBufferMaxBytes        int64                   `json:"required_grace_buffer_max_bytes"`
    Scrub                              ContentAuditScrubConfig `json:"scrub,omitempty"`
    Sink                               ContentAuditSinkConfig  `json:"sink,omitempty"`
}
```

**为什么不走现有 `EffectivePolicy` 框架**:EffectivePolicy 是 quota/budget/rate_limit 三类强语义的统一壳(`policy.go:10` 的 `allowedPolicySemanticMatrix` 已 hard-code),硬塞 `audit_capture` 会污染限流热路径(`PolicyEvaluatorRegistry` 每请求 EVAL Lua,audit 不需要)。audit 是观测面行为开关,直接走 RoutePolicy / TenantConfig / PlatformConfig 三层结构更清晰。

#### 10.3.2 三端写入约定

| 仓 | 写入方 | 读取方 | 同步路径 |
|---|---|---|---|
| **上游管理面** | DB schema 加 `route_policy.audit_mode` / `route_policy.audit_capture_*` / `tenant.audit_mode` / `platform.content_audit_*` 列;Admin UI 添加表单 | — | 是 audit_mode 的**唯一管理面入口** — 不允许通过其他渠道下发 |
| **publisher** | 把上游 DB 字段编译进 KeyMeta / TenantConfig / PlatformConfig / RouteConfig 的 Redis 投影 | 上游 DB | publisher 不发明字段,只透传 |
| **gateway** | 不写,只读 | publisher 投影到 Redis 的 KeyMeta / TenantConfig / PlatformConfig / RouteConfig | 现有 `configsync` Pub/Sub + 周期 reconcile 主线 |

**publisher 端字段透传约束**:

- 三端字段名严格一致(`audit_mode` / `audit_capture` 子结构 / `content_audit` 子结构),不允许 publisher 在 wire 上做 rename
- 加字段:publisher 先加(向 Redis 写入支持新字段),gateway omitempty 容忍未知
- 删字段:gateway 先停读 → publisher 停写 → DB drop 列(参见 §16.1)

#### 10.3.3 优先级合并代码位置

`internal/auth/policy_resolver.go` 已有 disclosure mode 的合并逻辑(`route → tenant → platform_default`),audit mode 复用同一框架,加一个 `ResolveAuditMode(rc) string` 方法。代码改动:

- `policy_resolver.go` 新增 `ResolveAuditMode(rc *model.RequestContext) string`,返回 `best_effort` / `required`,优先级 route → tenant → platform → "best_effort"
- `policy_resolver.go` 新增 `ResolveAuditCapture(rc *model.RequestContext) AuditCaptureFlags`,合并 platform default 与 route/tenant override
- `internal/ingress/server.go` 在 decoder 后、auth 前调用,把结果冻结到 `rc.AuditMode` / `rc.AuditCapture`(in-flight 不再读 PolicyResolver,§4.5.2 要求)
- `internal/model/request_context.go` 增加 `AuditMode string` / `AuditCapture AuditCaptureFlags` 字段(在 RequestContext 上,而非 KeyMeta 上 — 跟 disclosure mode 的位置一致)

#### 10.3.4 向后兼容

- `AuditMode` 字段缺失时:fallback "best_effort"(§4.5.2 hard fallback);全字段缺失等价于 audit 关闭
- 旧 publisher(没写 `audit_mode`)→ 新 gateway:`audit_mode == ""` → 视为未配置,走 platform default,**不报错不 warn**(避免迁移期 log flood)
- 新 publisher(写 `audit_mode`)→ 旧 gateway:旧 gateway `RoutePolicy` struct 没有 `AuditMode` 字段,encoding/json 自动 ignore 未知字段,旧 gateway 行为不变(audit 不存在,继续按现有 RequestEvent 走)
- 同样适用于 `AuditCaptureOverride`(每个子字段都是 `*bool` / `*float64`,nil = 继承)

#### 10.3.5 schema 回归测试(参见 §17.4)

- Publisher 写的 wire schema sample → gateway 反序列化 → 断言 RoutePolicy.AuditMode / TenantConfig.AuditMode / PlatformConfig.ContentAudit.Mode 都能拿到
- 旧 publisher sample(无 audit 字段)→ 新 gateway → 断言 audit_mode 解析为 `best_effort` 且不 panic
- 新 publisher sample(有 audit 字段)→ 旧 gateway → 通过 `encoding/json` ignore unknown 字段验证

---

## 11. 代码改造面

### 11.1 model

- 新增 `internal/model/content_audit.go`
  - `ContentAuditManifest`
  - `ContentAuditChunk`
  - `ContentObjectRef`
- 扩展 `internal/model/request_context.go`
  - `ClientRequestHeaders`
  - `ClientRequestQuery`
  - `ClientRequestBody`
  - `ClientRequestContentType`
  - 审计模式 / 审计状态字段

### 11.2 ingress

- `internal/ingress/*decoder*.go`
  - decode 成功后统一填充 client request capture 字段
  - 不再让下游区分 `RawBody` / `EmbeddingBody` / `CountTokensBody`

### 11.3 upstream

- `internal/upstream/transport.go`
  - build request 后采集 `upstream_request`(三条分支都要覆盖:CountTokensBody / EmbeddingBody / 通用 chat-via-RequestAdapter,见 `transport.go:416, 423, 452`)
  - 非流式读取响应后采集 `upstream_response`
  - 当 upstream capture 开启时禁用 zero-copy fast path
  - **rerank 路径在 Phase 1 不覆盖**(2026-05-21 H-2):当前 `transport.Do` 没有 rerank build 分支;rerank capability 在 transport 层落地后,需在 §11.3 同时补 rerank capture 路径
- `internal/upstream/sse_transport.go`
  - 逐 event block 采集 `upstream_response`

### 11.4 response / dispatch

- 新增 `internal/response/audit_capture_writer.go` — 实现 `Write` / `WriteHeader` / `Flush` / `Unwrap` / 必要时透传 `InjectFinalUsageIfNeeded()`(参见 §6.4.1 验证要求)
- `internal/ingress/server.go`
  - decoder 成功、`RequestContext` 建立后立刻包一层 `AuditCaptureWriter`(**最内层**,即最贴近 real writer)
  - 让 auth reject / planner reject / idempotency replay / responder / stream path 共用同一条 client write capture 链
- `internal/dispatch/executor.go`
  - stream path 调整 wrapper 顺序为 **`real → AuditCaptureWriter → SSETransformWriter → SSEDisclosureWriter`**(从内到外),对应写调用链为 `SSEDisclosure → SSETransform → AuditCapture → real`(参见 §6.4 修订后顺序;**不要按 2026-05-19 首版图实施**,首版方向反了)
  - 注意:`executor.go:967-969` 已有 wrap 顺序注释,实施时同步更新,并在该函数加 acceptance test 覆盖三层 wrap 调用顺序
- `internal/response/responder.go`
  - non-stream path 复用上面注入的 `AuditCaptureWriter`,**位于 disclosure_filter 应用之后的最终 byte serialization 之前**

### 11.5 observe

- 新增 content audit builder / relay / metrics
- 扩展 `OpsEvent` 使用场景:
  - audit required pre-dispatch reject
  - audit partial capture
  - audit delivery dead-letter

### 11.6 storage / worker

- 新增 PG-backed content audit store
- 新增 relay worker / compactor worker
- 可选新增 object store uploader(P1)

注意:

- 不新增 SQLite runtime
- 不把 `/tmp` 作为恢复来源

---

## 12. 推荐实施顺序

### Phase 0:基线 + spike(必做,2-3 周;2026-05-21 R-11 / M-9 / 13.5 验证范围扩展)

**核心目的**:在落地任何代码之前,把 §13.1 PG 写放大风险从"定性"转成"定量",同时验证 §7.1.3 分区策略、§13.5 manifest hot-path overhead、§6.1 RC 字段清空 trade-off 三个 unknown。

目标:

- **当前生产基线测量**(在 staging):
  - `gw_event_outbox` 当前 QPS / 表大小 / replay lag
  - fast-path 命中率(grep prod log + 工具脚本)
  - 现有 PG p99 写延迟
  - 当前网关每请求 RSS 峰值(为 M-9 RC 字段清空 trade-off 建基线)

- **合成 audit 流量 spike**:
  - 复刻一份 PG 表(manifest + chunk + delivery)**按 §7.1.3 按天分区方案**(每天一个子表)
  - 按 §8.1 默认值(chunk_bytes=256KB / inline_max=64KB)灌 10× 当前 QPS 的合成流量
  - 测 PG / WAL / pgxpool / disk IO 极限
  - 测 `required` grace buffer(§4.5.1)在 PG 抖动模拟下的表现
  - **新增 R-11**:压一份**满 10w 用户级**的 chunk 写入(目标:17k chunk/s × 86400 = 14.7 亿/天),验证按天分区下单分区表行数极限
  - **新增 R-11**:测 retention drop partition 时是否阻塞写入,验证 janitor 不会卡 hot-path

- **manifest hot-path overhead 量化**(§13.5):
  - benchmark `ContentAuditManifest` marshal/unmarshal 在 30+ 字段下的开销
  - benchmark `Headers map[string][]string` 序列化占比
  - 输出:是否需要拆 essential / extended schema

- **RC 字段清空 trade-off 量化**(M-9):
  - 压测两套方案:(a) 统一 `ClientRequestBody` 走 dispatch.go:488 清空 vs (b) 不清空保留到 release
  - 测 5000 QPS 短连接 + 5000 SSE 并发场景下的 RSS 差异
  - 输出:统一字段是否走清空(默认 yes;若 RSS 差异 < 200MB 单实例,可选 no)

- **输出**:
  - 当前生产基线数据 doc
  - 默认配置参数最终值
  - Phase 1 开发是否需要先优化 PG/pgxpool 配置
  - 分区方案最终选(按天 RANGE / 不分区 / 切 ClickHouse)
  - manifest schema 是否要拆 essential vs extended
  - 统一 `ClientRequestBody` 是否走 dispatch 清空

**Gate criteria**:基线 + spike 数据出来后,review 通过才进 Phase 1。如果数据显示:

- 当前 PG 容量不够 10× → 先做 PG 扩容/分表/优化,再 ship Phase 1
- 按天分区扛不住 14.7 亿 chunk/天 → 切 ClickHouse / TimescaleDB(打破 §4.2 "PG only" 决策,需重做 §4.2)
- manifest marshal 占请求 CPU > 5% → 必须先做 §13.5 schema 瘦身才能 ship Phase 1

### Phase 1:PG-backed 基础版,非流式 + 客户端视图 + 必要 upstream 视图(8-10 周)

目标:

- `client_request`
- `upstream_request`
- `upstream_response`(非流式)
- `client_response`(非流式)
- PG manifest/chunk 存储
- relay worker
- `best_effort` / `required` 双模式 + §4.5.1 grace buffer
- §9.2 allowlist-based scrub(必须在 Phase 1 完整,不能"上线后再补 secret 范围")

说明:

- 这是第一批可直接支撑"协议适配排障 + 客户争议回溯"的最小闭环
- `upstream_request` 必须进 Phase 1,不再后移

### Phase 2:SSE 全链路(3-4 周)

目标:

- SSE `upstream_response`
- SSE `client_response`
- `AuditCaptureWriter` + `SSETransformWriter` + `SSEDisclosureWriter` 联动
- §6.4.1 `InjectFinalUsageIfNeeded` 兜底测试
- §7.2.1 long-stream 两阶段 manifest + janitor worker
- `complete/truncated/disconnect_stage/stream_end_reason`

### Phase 3:治理与 object store offload(6-8 周)

目标:

- retention class
- erasure workflow
- residency routing
- envelope encryption
- 大包 object store offload

### Phase 4:灰度放量与采样策略(1-2 周)

目标:

- 主体级 rollout
- sampling policy
- dead-letter 运维工具
- 成本/吞吐压测

### 工时估算汇总(2026-05-21 R-8 ~ R-12 + M-6 ~ M-9 + H-1 + H-2 + M-10 + M-11 修订)

| Phase | 描述 | 工时估算(原 → 修订) | 修订原因 |
|---|---|---|---|
| Phase 0 | 基线 + spike(R-11 分区 + 13.5 manifest overhead + M-9 RC 清空 trade-off) | 1-2 周 → **2-3 周** | 验证范围扩展三项 |
| Phase 1 | PG-backed 非流式 + 客户端 + upstream 视图 + grace buffer + allowlist scrub(全 10 endpoint per M-8,**不含 /v1/rerank per H-2**)+ attempt_id(R-8 + M-11)+ audit_mode 切换(R-10)+ 三端 schema 契约(H-1)+ subject_labels projection(M-10) | 3-4 周 → **8-10 周** | RC 字段统一动 10 个 decoder + dispatch.go:488 重新评估清空时机 + AuditCaptureWriter 改 SSE wrap 顺序(M-6)+ 3 张 PG 表(含 manifest UPDATE 路径 + 分区)+ relay worker + allowlist scrub 9 endpoint(M-8 / H-2)+ attempt_id 同步落 AttemptPlan + rc(M-11)+ PolicyResolver audit_mode 集成(R-10)+ grace buffer + 三端 schema 跨仓 lockstep(H-1)+ SubjectLabels projection 表 + tenant override(M-10)。**真实 churn ≥ 35 个文件 + 跨仓 PR 串行** |
| Phase 2 | SSE 全链路 + 两阶段 manifest + janitor | 2-3 周 → **3-4 周** | wrap 顺序修订后(M-6)需要 wrap 调用顺序 acceptance test;InjectFinalUsage 验证(M-7);manifest UPDATE 路径与按天分区交互测试 |
| Phase 3 | 治理 + object store offload | 4-5 周 → **6-8 周** | envelope encryption(KMS DEK/KEK)+ erasure workflow(跨表 + audit log + object store delete)+ residency routing 任何一个独立做都是 2 周 |
| Phase 4 | 灰度采样 + 压测工具 | 1-2 周 → **1-2 周** | 无变化 |
| **合计** | | **~3 个月 → ~5-6 个月** | 需要独立 owner + 周报 + Phase gate 评审,跨仓 schema 锁步会拉长 |

**强烈建议拆 owner**:Phase 1+2 一个 owner(数据面集成);Phase 3 治理一个 owner(KMS / erasure / residency / RBAC 共享);Phase 0 可由 SRE / DBA 主导;**H-1 三端 schema 必须先有上游管理面 owner ack** 才进 Phase 1 — 跨仓未对齐前贸然开工只会 churn。

---

## 13. 风险与对策

### 13.1 PG 写放大

风险:

- 正文 chunk 进入 PG 后,写放大会比轻量事件高很多

对策:

- sampling
- `single_payload_max_bytes`
- object store offload
- 内容表与轻量 outbox 分表分索引

### 13.2 fast path 命中率下降

风险:

- upstream capture 开启后,部分请求不再走 zero-copy fast path

对策:

- 默认仅对需要排障/合规的主体启用 upstream capture
- 保留"只采 client 侧视图"的低成本模式

### 13.3 敏感数据面扩大

风险:

- 正文类审计天然扩大 PII 暴露面

对策:

- header + body scrub
- encryption-at-rest
- 角色隔离
- 明确 retention 与 erasure

### 13.4 required 模式影响可用性

风险:

- PG 故障可能让强合规请求直接 503

对策:

- 只对强合规主体启用
- 平台默认 `best_effort`
- 运维面明确主体覆盖范围
- §4.5.1 grace buffer 吸收瞬时抖动

### 13.5 Manifest 字段过多,hot-path 序列化开销

风险:

- `ContentAuditManifest` 有 30+ 字段(其中 `Headers map[string][]string` 单条 marshal 开销大)
- 大多数 audit case 只需要 5-10 个核心字段
- 进 PG 时多余字段写放大 + WAL 放大

对策:

- 暂不拆 essential / extended schema(Phase 1 不动),只在 Phase 0 spike 数据里量化 hot-path overhead
- 如果 spike 显示 manifest marshal 成为瓶颈,考虑:
  - `Headers` 只保留 allowlist 字段,其他不进 manifest(用 hash 留指纹)
  - 加 sub-schema:`ContentAuditManifestEssential`(进 hot-path)+ `ContentAuditManifestExtended`(进延后路径)
- 文档化 trade-off,不在 Phase 1 提前优化

---

## 14. Audit 系统本身的可观测性(self-observability)

审计系统挂了无人察觉是最坏的情况。必须为 audit 链路本身 publish 一套独立指标 + 告警。

### 14.1 必备指标(Prometheus)

| 指标 | 类型 | 含义 |
|---|---|---|
| `gateway_audit_capture_total{kind, mode}` | counter | 按 capture kind(client_request/upstream_request/...)+ mode(best_effort/required)分维度计数 |
| `gateway_audit_capture_failed_total{kind, reason}` | counter | 采集失败分原因(`marshal` / `pg_write` / `buffer_full` / `scrub_unknown_field`) |
| `gateway_audit_pg_write_latency_seconds` | histogram | PG manifest/chunk 写延迟 p50/p95/p99 |
| `gateway_audit_relay_lag_seconds` | gauge | relay worker 距最新 PG 行的延迟 |
| `gateway_audit_delivery_status{sink, status}` | counter | sink(kafka/redis/object_store)× status(success/retry/dead_letter)|
| `gateway_audit_dead_letter_total{kind}` | counter | 进入 dead-letter 计数 |
| `gateway_audit_grace_buffer_size` | gauge | §4.5.1 grace buffer 当前占用 |
| `gateway_audit_grace_buffer_evictions_total` | counter | grace buffer 满被驱逐次数 |
| `gateway_audit_grace_window_exceeded_total` | counter | required 模式超 grace window 触发 503 次数 |
| `gateway_audit_truncated_total{kind}` | counter | 因 single_payload_max_bytes 被截断的事件数 |
| `gateway_audit_object_store_offload_total{status}` | counter | object store 卸载状态 |

### 14.2 告警规则建议

- `rate(gateway_audit_dead_letter_total[5m]) > 10/min` → P2 告警
- `gateway_audit_relay_lag_seconds > 60s for 5m` → P2
- `rate(gateway_audit_grace_window_exceeded_total[5m]) > 1/min` → P1(required 模式被打成 503)
- `rate(gateway_audit_capture_failed_total{reason="pg_write"}[5m]) > 50/min` → P1
- `gateway_audit_pg_write_latency_seconds{quantile="0.99"} > 200ms for 10m` → P2

### 14.3 自检 endpoint

- `GET /admindebug/audit/health` 返回 audit 链路自检结果:PG 表大小 / pending rows / oldest pending / dead_letter count / grace buffer status
- 用于 SRE oncall 一眼看清 audit 健康度

---

## 15. 消费侧 / 回放接口(consumer interfaces)

audit 数据写了就完事的 lifecycle 不存在 — 必须有清晰的消费路径。

### 15.1 查询接口分层

| 角色 | 接口 | 权限 |
|---|---|---|
| 普通研发(排障) | admindebug UI: `/admindebug/audit/lookup?request_id=X` | 看摘要 / 状态 / 哈希 / 大小,**不看正文** |
| 合规审计员 | admindebug UI: `/admindebug/audit/payload/{payload_id}?reason=<工单 id>` | 需审批工单 id,审批通过返回正文,记审计日志 |
| 平台运维 | admindebug UI: `/admindebug/audit/dead-letter` | 看失败列表,触发重试 |
| 客户支持(工单跟单) | 内部 API: `POST /internal/audit/case-lookup` | 按 `subject_labels`(tenant / end_user)+ 时间窗 查 manifest,不直接看正文,看正文走合规审批 |

### 15.2 回放 / 重新投递

- relay worker 把 audit 投递到 Kafka / Redis Stream / object store
- 失败行进入 `gw_content_audit_delivery` dead-letter,admindebug UI 可触发重试单条或批量
- 不允许"绕过 dead-letter 直接重投" — 必须经 admindebug 审计触发

### 15.3 PG 直查 SQL view(SRE / DBA)

提供 read-only view 让 DBA 不读 chunk 字段查 manifest:

```sql
CREATE VIEW gw_content_audit_manifest_metadata AS
SELECT
    event_id, request_id, payload_id, attempt_id, attempt_index, kind,
    occurred_at, provider_id, upstream_model,
    resolved_api_type, executed_api_type,
    status_code, total_bytes, chunk_count, sha256,
    complete, truncated, audit_status, storage_mode,
    retention_class, residency_region
FROM gw_content_audit_manifest;
```

应用层接口只读这个 view,正文字段(`chunk.data`)单独走授权路径。

---

## 16. Schema evolution 策略

audit 字段未来必然演化 — `ContentAuditManifest` 30+ 字段已经不少,新加 capture kind / 新加 provider / 协议字段都会触发 schema 变化。设计阶段就要写清演化纪律。

### 16.1 字段加减规则

- **加字段**:永远 nullable + 不重命名旧字段;消费侧按"未知字段忽略"语义实现
- **删字段**:不允许直接 drop;先停写(标 deprecated)→ 等 retention 完整周期(默认 30d)→ drop column。drop 前提:消费侧已停读
- **改语义**:不允许;必须加新字段不动旧字段

### 16.2 manifest schema 版本

- `ContentAuditManifest` 加 `Version int` 字段,初始 `1`,每次加批量字段 bump
- 消费侧按 `version` 决定如何解析(老 consumer 也能解新 manifest,只 ignore unknown 字段)

### 16.3 PG schema migration

- 加字段 = `ALTER TABLE ... ADD COLUMN ... NULL`,**永远不加 NOT NULL** 到现有表
- 加索引 = `CREATE INDEX CONCURRENTLY`(避免长时间锁表)
- migration 文件命名 `0XXX_audit_<change>.up/down.sql`
- 每次 schema 变更必须同时改 `internal/model/content_audit.go` 结构体 + 提交一对 .up/.down 迁移文件

### 16.4 forward-compat 测试

每次 schema 变更必须有"新 publisher + 旧 consumer"+"旧 publisher + 新 consumer"两条 forward-compat 测试,锁死"未知字段忽略"语义不会漂。

---

## 17. 测试策略

### 17.1 单测层(internal/observe + internal/model)

- `ContentAuditManifest` JSON marshal/unmarshal 往返
- `AuditCaptureWriter.Write / WriteHeader / Flush / Unwrap` 各路径
- `recordChunk` 切片边界(单 byte / 边界 byte / 大 chunk)
- scrub:allowlist hit/miss + per-route schema match + 正则兜底(每个 provider 的 secret 形态各一条)

### 17.2 集成测层(internal/dispatch + internal/upstream + httptest mock)

- 真实跑完整 dispatch flow,断言 manifest + chunk 内容等于"模拟上游真实收到的请求 / 真实返回的响应"
- 多 attempt 测试:primary 失败 + fallback 成功,断言 `upstream_request/upstream_response/client_response` 的 `attempt_id/attempt_index` 关联正确
- embeddings / count_tokens 专用构建路径测试:断言不是只覆盖标准 chat adapter 路径
- 包装顺序测试:调换 `SSETransform` / `SSEDisclosure` / `AuditCapture` 的写调用链时,必须能被 negative test 抓到语义漂移
- §6.4.1 InjectFinalUsage 兜底测试(SSE 末尾合成 usage 必须被捕)

### 17.3 fault-injection 测

- PG 写失败 → best_effort 继续 / required + grace 内继续 / required + 超 grace 503
- 长流中途断开 → manifest UPDATE 正确反映 `disconnect_stage`
- relay worker 失败 → dead-letter 记录
- janitor 扫到孤儿 manifest → 标 `audit_status=orphan_recovered`

### 17.4 forward-compat 测

- §16.4 旧/新 publisher × consumer 矩阵

### 17.5 性能压测

- Phase 0 spike 阶段:`BenchmarkAuditCaptureWriter` / `BenchmarkScrub` / `BenchmarkPGWrite` 三件套
- Phase 4 灰度阶段:全链路压测,断言 audit 开启对 p99 影响 < X%(X 数值由 Phase 0 baseline 决定)

### 17.6 安全测

- 已知 secret pattern 兜底覆盖率:测一组 fixture(里面塞各 provider 风格 secret + Bearer token + sk- / tk- / api_key / x-goog-api-key)断言全部被 mask
- 不在 allowlist 的 header 必须 mask
- per-route schema 之外的字段必须 mask

---

## 18. 最终结论

重写并经 2026-05-21 评审纳入 R/M 项 + 第三轮代码核对(M-6~M-9 / R-8~R-12)+ 第四轮跨仓 schema 与字段契约(H-1 / H-2 / M-10 / M-11)后的结论:

1. 网关确实应该新增独立 `ContentAuditManifest` / `ContentAuditChunk` 链路
2. 但不能再走"SQLite + /tmp spool"这条平行 durability 路线
3. 正确的 ready-to-build 方向是:
   - **PG 作为唯一 durable source of truth**(§7.1)
   - **PG 表按天分区,Phase 0 必须 spike 验证 14.7 亿 chunk/天的吞吐**(§7.1.3 R-11)
   - **`upstream_response` 与 `client_response` 明确分成 pre-scrub / post-scrub 两份视图**(§4.3)
   - **开启 upstream 审计时禁用该请求的 zero-copy fast path,且 platform-default 不允许全局开**(§4.4 + §10.2)
   - **显式支持 `best_effort` 与 `required` 两种故障语义,加 §4.5.1 grace buffer 软降级,模式切换走 PolicyResolver 优先级**(§4.5.2 R-10)
   - **secret scrub 默认 allowlist,覆盖全部 10 个真实注册 endpoint**(§9.2 / §9.2.2 M-8)
   - **长流 manifest 两阶段 + janitor 兜底孤儿;chunk 表 join key = `payload_id`(FK)**(§7.1.2 R-9 / §7.2.1)
   - **SSE wrap 顺序:`real → AuditCaptureWriter → SSETransformWriter → SSEDisclosureWriter`(AuditCapture 是最内层贴 real),实施时不要按 2026-05-19 首版顺序图**(§6.4 M-6)
   - **`attempt_id` 由 `executor` 在每次新 attempt 开始时生成 UUID,贯穿 rc / RequestEventAttempt / manifest**(§5.4.1 R-8)
   - **把 retention / encryption / erasure / residency / access control 写成设计必选项;retention default = 30d(`standard`)而非 7d**(§9 / §9.4 R-12)
   - **default sink = Kafka topic 复用现有主线;下游消费方走 topic 不直读 gateway PG**(§7.3.1 R-12)
   - **三端 schema 跨仓 lockstep:RoutePolicy.AuditMode / TenantConfig.AuditMode / PlatformConfig.ContentAudit 都是新字段,上游管理面 / publisher / gateway 必须同步落地**(§10.3 H-1)
   - **`/v1/rerank` 不在 Phase 1 覆盖范围**:`transport.Do` 还没 rerank 构建分支,audit 跟 rerank capability 落地一起做(§9.2.2 + §3.2 H-2)
   - **SubjectLabels 走 canonical projection 契约**:7 个稳定 dst 键 + tenant override + 重命名期双写;不允许 audit 直接读 opaque ScopeAttrs(§9.5.1 M-10)
   - **attempt_id 同时挂 AttemptPlan 和 RequestContext**:executor 进入新 attempt 时同步赋值两处,plan 是 transport / responder 数据载体,rc 是 event / audit emit 数据载体,不允许只挂一边(§5.4.1 M-11)
   - **审计系统本身的 self-observability + consumer interfaces + schema evolution + 测试策略都是设计必选项,不是上线后补**(§14-17)
4. **不立刻进 Phase 1**,先做 Phase 0 spike(2-3 周)拿到 PG 真实容量数据 + 分区方案验证 + manifest hot-path overhead + RC 清空 trade-off,再 Gate 评审决定参数 / 是否需要 PG 扩容前置(§12 Phase 0)
5. **跟 capacity P0 抢资源** — 当前网关连 1 万用户都扛不住(`docs/2026-05-20-capacity-bottlenecks.md` Tier 1),audit 写 PG 放大 5-10 倍 QPS,**Phase 1 落地前必须先 ship `capacity-bottlenecks` P0(6 天扛 1 万用户)** — 否则 audit 上线只会把瓶颈提前
6. **Phase 0 可与 capacity P0 并行**,因为 Phase 0 是 spike + 量化,不写生产代码
7. 在这个前提下,内容审计才能同时兼顾:
   - 协议适配排障
   - 错误码适配排障
   - 客户争议回溯
   - 流式链路可追踪
   - 生产环境可运维性
   - 审计系统自身可运维 + 可演化

## 19. 与 capacity-bottlenecks 的依赖关系(2026-05-21 补订)

参见 `docs/2026-05-20-capacity-bottlenecks.md`。content audit 不是 100→10w 用户扩展的关键路径,但 audit 上线**会放大 PG 写入 5-10 倍**,因此与 capacity P0 有强依赖。

**落地时序**:

1. capacity P0(~6 天,Redis 连接池 + EVALSHA + KeyMeta LRU + Settle 异步 + Emitter 不同步回压)
2. perf P0(~2 天,settle 异步化 + idempotency 本地 LRU)
3. content audit Phase 0 **可与 1+2 并行**(2-3 周 spike 不写生产代码)
4. capacity P1(~10 天,RC sync.Pool + Redis-backed 限流 + 上游连接池扩容)
5. content audit Phase 1(8-10 周)— 必须在 capacity P0+P1 全部 ship 后启动
6. content audit Phase 2+3 串行
7. content audit Phase 3 治理 lane 跟下游 provider 预算预防式管理共享 RBAC / audit log / KMS DEK 框架

**强烈不建议**:在 capacity P0 未 ship 前启动 audit Phase 1。理由:audit 写 PG 会让当前 Redis EVAL 5000 ops/s 临界压力雪上加霜,且 PG 单点会从"后台 outbox"变成"主线 audit 写入" — 任何 PG 抖动都会触发 `required` 模式 503。
