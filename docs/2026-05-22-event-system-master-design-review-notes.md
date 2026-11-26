# 评审笔记:event-system-master-design.md (2026-05-22)

> **本文件性质**:对 `docs/2026-05-22-event-system-master-design.md` 的设计评审产物,**不是** master 设计本身。
>
> **用法**:作者按 §A → §B → §C 顺序处理。每条修订给出位置 + 问题 + 可直接 paste 的建议文字。§D 是 master 缺失的三个必备章节骨架(§17 / §18 / §19),需要作者结合代码补全后并入主文档。
>
> **总体判断**:Major rework。方向(收口 RequestEvent / 退役 ErrorEvent+ProcessEvent)正确;但作为 "master" 名不副实 —— 12 份相关文档关系未声明、与现行代码现状错位、关键纪律(派生字段 / 字段正交 / scrub)未复述、可靠性 / DR / 容量章节缺失。

---

## §A 核心修订(P0)— 不做不能 ship

### A1. §1 文档关系重写

**位置**:§1.1 line 33-44(只显式 supersede 了 3 份,还有 9 份未声明)

**问题**:
- 未处理:`2026-05-13-usage-event-v2-redesign` / `2026-05-14-event-schema-for-billing` / `2026-05-14-gateway-event-reliability-and-dr-design` / `2026-05-15-stream-lifecycle-and-exit-reason-design` / `2026-05-21-raw-body-capture-design` / `2026-05-21-schema-evolution-audit` / `2026-05-21-usage-event-token-extraction-architecture` / `2026-05-22-usage-event-vendor-extras-gap-analysis-and-fix-plan` / `关键文档/billing-usage-event-schema-2026-05-21.md` 共 9 份
- 被 supersede 的 3 份头部没加反向指针 —— 单方面宣称权威,跨人协作不成立

**建议**:本节改写为下面骨架,作者结合代码/文档实际状态填类别:

```markdown
## 1. 文档关系与权威性

本文档为事件系统的主设计,以下相关文档关系明示:

### 1.1 SUPERSEDED(本文档接管,原文档应同步加反向指针 "Superseded by 2026-05-22-event-system-master-design.md")

| 原文档 | 接管范围 | 反向指针已加? |
| --- | --- | --- |
| docs/网关企业级标准_数据体系与代码差距分析_2026-05-13.md | 背景分析 / 历史动机 | ✓ (banner 已加) |

> **注（2026-05-22）**：原计划的另外两份 SUPERSEDED 文档（`2026-05-14-gateway-event-overview` / `2026-05-22-event-system-audit-and-raw-body-rollout-plan`）已**直接删除**——内容完全由 master 接管,保留 banner 也是冗余。删除前已 retarget 3 处外部引用。

### 1.2 CHILD-SPEC(子设计,本文档不重复其细节,仅做接口性引用)

| 子文档 | 角色 | 引用章节 |
| --- | --- | --- |
| docs/2026-05-21-raw-body-capture-design.md | RawBodyEvent 落盘 / 脱敏 / 取回 API | §9 |
| docs/2026-05-22-usage-event-vendor-extras-gap-analysis-and-fix-plan.md | vendor_extras / token_extras 分配 | §10 |
| docs/2026-05-21-usage-event-token-extraction-architecture.md | token 提取分层 | §10 |
| docs/2026-05-15-stream-lifecycle-and-exit-reason-design.md | SSE exit_reason 枚举 | §6.3 |

### 1.3 REFERENCE-ONLY(本文档基于其约束,不改其内容)

| 参考文档 | 约束 |
| --- | --- |
| docs/2026-05-14-gateway-event-reliability-and-dr-design.md | Kafka / outbox / WAL 三层投递可靠性 |
| docs/2026-05-20-capacity-bottlenecks.md | 1 万→10 万用户量级 P0 瓶颈,事件量预算上限 |
| docs/2026-05-21-schema-evolution-audit.md | 现行 5 类 schema 兼容性 gap,本文档须给出 follow-up |
| docs/关键文档/billing-usage-event-schema-2026-05-21.md | 计费消费方落地依赖的 schema 契约 |

### 1.4 OBSOLETE(明确不实施,本文档不复活相关字段/概念)

| 已归档文档 | 归档原因 | 本文档对其字段的处理 |
| --- | --- | --- |
| docs/2026-05-19-content-audit-event-design.md | 偏离 gateway 职责(留存/RBAC/Tenant 属于业务面) | 本文档**不引入** TenantConfig / SubjectLabels / RBAC 分层 / right-to-erasure |

### 1.5 本文档范围(scope in / scope out)

**Scope in**:
- 事件类型清单与字段所有权
- 投递可靠性接口(BufferedEmitter / overflow / dual-emit 窗口)
- 退役 / supersede 时间线
- schema evolution 规则(对接 §1.3 的 audit follow-up)

**Scope out**:
- Kafka 拓扑 / outbox 表结构 / WAL 文件格式(child of 2026-05-14-reliability)
- 计费消费方的聚合 / 报表(下游消费方职责,gateway 不输出 pre-aggregated counters)
- 控制面 / publisher 的 schema 录入流程
```

**反向指针操作**:对每份 SUPERSEDED 文档,头部加:

```markdown
> **状态:Superseded by [docs/2026-05-22-event-system-master-design.md](./2026-05-22-event-system-master-design.md)(2026-05-22)**
> 本文档保留作历史参考,字段定义以 master design 为准。
```

---

### A2. §6.3 字段表升级 + BUG-16 / PolicyBindings / Labels / AccountID 现状显式化

**位置**:§6.3 line 393-420 + 字段表全段

**问题**:
- BUG-16 已完成(`RequestEventUsage` 早已去除 token 字段,见 `internal/model/request_events.go:79-109`)的事被当成新工作描述,会让实现方误读为新一轮 breaking
- 漏了已有的 `RoutePolicy*` 6 字段、`IdempotencyKey`(代码已有)
- `account_id` 没标 always-empty(`PoolKey.AccountID` 早是空串)
- `PolicyBindings`(`events.go:301-310`)、`Labels` mirror(`events.go:128`)未显式写入字段表

**建议**:每个字段表统一升级为七元组,并在表头加 BUG-16 / always-empty 等现状注释。骨架:

```markdown
### 6.3.X <子结构名> 字段表

> 字段表规范:每行 `(name, type, unit, required, omitempty, deprecated_in, removed_in)`;`备注` 列必填,标注历史决策(如 BUG-16 / PR-22AN.X)、always-empty wire-only 字段、跨仓 ownership。

| 字段名 | 类型 | 单位 | 必填 | omitempty | deprecated_in | removed_in | 备注 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| upstream_request_id | string | — | 否 | ✓ | — | — | 上游 X-Request-Id 透传;部分 vendor 不返回 |
| key_id | string | — | 是 | ✗ | — | — | PoolKey 内部 UUID,**非** APIKey 明文 |
| account_id | string | — | 否 | ✓ | — | — | **always-empty,wire 兼容保留**;不要新增 account 维度逻辑(memory: account 维度遗弃) |
| ttfb_us | int64 | 微秒 | 否 | ✓ | — | — | 首字节时间;**唯一允许的派生字段**,因无 first_byte_time 事实 |
| policy_bindings | []PolicyBindingFact | — | 否 | ✓ | — | — | 见 events.go:301-310;Reserved/Actual 已 int64 |
| labels | map[string]string | — | 否 | ✓ | — | — | ScopeAttrs mirror;gateway 不解释 key 语义(memory: SubjectLabels 是业务面) |
| ... | ... | ... | ... | ... | ... | ... | ... |
```

**对已完成事项的显式声明**(放在 §6.3 章节开头):

```markdown
> ### 6.3.0 现状已合规,本节巩固而非改造
>
> 以下已落地决策属于"现状已合规",本文档**复述其原则**而非"改造目标",避免实现方误读为新一轮 breaking:
>
> - **BUG-16(2026-05-21)**:`RequestEventUsage` 已去除 `prompt_tokens/completion_tokens/total_tokens` 顶层字段,token 计量下沉到 `UsageEvent.token_extras / vendor_extras`(见 `internal/model/request_events.go:79-109`)
> - **PolicyBindings(events.go:301-310)**:`Reserved int64 / Actual int64` 已 int64,符合金额纪律
> - **Labels mirror(events.go:128)**:`Labels map[string]string` 是 `RequestContext.ScopeAttrs` 的事件侧镜像,gateway 不解释 key 语义
> - **AccountID always-empty**:`PoolKey.AccountID` 自 2026-04 起永远为空,字段保留仅为 wire 兼容,不要复活 account 维度逻辑
```

---

### A3. §11 加投递可靠性章节

**位置**:§11 line 808-820(目前只描述发送时机,完全没提投递可靠性)

**问题**:master 不可能跳过已落地的 `BufferedEmitter` ring buffer / overflow channel / `DroppedCount` / critical event overflow 解耦(commit 6028754)/ leader election(commit 43bcb5d);完全缺少 Kafka / outbox / WAL 三层兜底如何随 schema 收敛。

**建议**:在 §11 后追加新节 `§11.X 投递可靠性`,直接 paste:

```markdown
### 11.X 投递可靠性(对接 2026-05-14-reliability)

本文档不重新定义可靠性架构,只声明**事件 schema 与可靠性层的接口**。详细 Kafka 拓扑 / outbox / WAL 见 [docs/2026-05-14-gateway-event-reliability-and-dr-design.md](./2026-05-14-gateway-event-reliability-and-dr-design.md)。

#### 11.X.1 本地内存层(已实现)

- `internal/observe/emitter.go::BufferedEmitter` ring buffer + 异步 goroutine
- buffer 满时 fallback 到 `inner.EmitUsage()` 同步写,**数据不丢**
- `DroppedCount()` 暴露溢出计数;**critical event(ErrorEvent / OpsEvent)走独立 overflow channel**(commit 6028754),不与 UsageEvent 抢容量
- 后台任务(janitor / prober)走 leader election(commit 43bcb5d),避免多实例重复发事件

#### 11.X.2 Kafka 层(child of reliability doc)

本文档对 Kafka 层的要求:
- 每类事件独立 topic(`gateway.usage` / `gateway.request` / `gateway.error` / `gateway.ops` / `gateway.raw_body`)
- schema 字段新增遵循 `omitempty` 规则(见 §13 schema evolution),消费方按 best-effort 解析
- 删字段必须经 §12 退役流程(deprecated_in → removed_in 跨 2 个 release)

#### 11.X.3 失败模式与 SLO

| 失败模式 | 现行兜底 | 数据丢失风险 | SLO 目标 |
| --- | --- | --- | --- |
| ring buffer 满 | sync write fallback | 无 | drop 率 < 0.01% |
| Kafka 不可达 | outbox WAL(reliability doc §X) | 无(回放) | RTO < 5min |
| outbox 磁盘满 | 退化为 critical-only 模式 | 非 critical 事件丢失 | 容量预警 < 80% |
| 消费方挂掉 | Kafka 保留窗口 | 无(回放窗口内) | 保留期 ≥ 7 天 |
```

---

### A4. §9 RawBodyEvent 加 scrub / 脱敏纪律

**位置**:§9 (RawBodyEvent 章节,目前未声明脱敏规则)

**问题**:raw body 显然有 Authorization / Bearer / API key 泄露风险;memory [日志不打 API key] 必须扩展到事件 schema。

**建议**:§9 末尾加 `§9.X 脱敏纪律(强制)`,直接 paste:

```markdown
### 9.X 脱敏纪律(强制,违反即 P0)

RawBodyEvent 是事件系统**唯一**有可能携带未脱敏用户数据 / 凭据的事件类型。所有 raw body capture 路径必须经下面三道滤网,缺一道即视为 P0 bug。

#### 9.X.1 Header denylist(完全删除,不入事件)

固定 denylist(case-insensitive):
- `Authorization` / `Proxy-Authorization`
- `X-API-Key` / `Api-Key` / `X-Goog-Api-Key`
- `Cookie` / `Set-Cookie`
- `X-Forwarded-Authorization`
- 任何 vendor 自定义 auth header(由 `providerprofile.Profile.AuthHeaderNames()` 注册)

denylist 命中:字段值替换为常量 `"<redacted-by-gateway>"`,不保留长度信息。

#### 9.X.2 Body secret regex(命中位置替换)

正则白名单(全部命中即替换):
- `(sk|tk|rk)-[A-Za-z0-9]{20,}` — OpenAI / 自家网关 key 格式
- `Bearer\s+[A-Za-z0-9._-]{20,}` — JWT / opaque token
- `(?i)password\s*[:=]\s*["'][^"']+["']`
- `(?i)secret\s*[:=]\s*["'][^"']+["']`

命中位置替换为 `<redacted:reason=<rule-name>>`,保留 reason 便于审计。

#### 9.X.3 业务字段排除(永不写入)

RawBodyEvent **不携带**以下业务面概念(见 [content-audit OBSOLETE 归档决策](./2026-05-19-content-audit-event-design.md)):
- `TenantConfig` / `SubjectLabels` / RBAC 分层 / right-to-erasure 标记
- gateway 出**事实事件**(原始请求/响应),业务面留存/审计在下游消费方实现

#### 9.X.4 关闭开关与默认值

- 默认值:`raw_body.enabled = false`(opt-in)
- 启用范围:仅 dev / staging,**禁止 prod 全量启用**(见 capacity-bottlenecks)
- prod 启用只允许两种形态:(a) 单 request 取回 API(by request_id);(b) 抽样率 ≤ 0.1% 的 sampling
```

---

### A5. 派生字段纪律显式声明

**位置**:§6.X(任一字段表附近)

**问题**:memory [事件只放事实不放派生字段] 完全没在文档复述;若 `audit` / `outcome` / `alerts` 子结构未声明,下个实施方会塞 `latency_total_ms = EndTime - StartTime` 之类派生值。

**建议**:在 §6 总览章节加 paste-able block:

```markdown
### 6.X 字段纪律:只放事实,不放派生(强制)

事件 schema 只承载**原始事实**(由代码某阶段一次性写入的值);**派生字段**(由其他字段计算得出)一律不入 schema,由消费方按需计算。

#### 禁止入 schema 的派生字段示例

| 派生字段 | 计算式 | 由谁算 |
| --- | --- | --- |
| `latency_total_ms` | `EndTime - StartTime` | 消费方 |
| `success` | `StatusCode < 400 && Error == nil` | 消费方 |
| `is_fast_path` | `ResponseTransformMode == "fast_path"` | 消费方 |
| `tokens_per_second` | `total_tokens / latency_ms * 1000` | 消费方 |

#### 唯一允许的派生字段例外

`ttfb_us`(首字节时间)。理由:gateway 没有 `first_byte_time` 这个原始事实字段,只在 SSE transport 层拿到时点做差;若不写 ttfb_us,消费方无法重建。**例外必须在字段表"备注"列显式标注**。

#### 边界事实字段(看似派生其实是事实)

- `is_fallback` / `fallback_count`:由 executor 决策时写入,**不是**从其他字段算出
- `disconnect_stage`:由 SSE transport 在断连时点写入,**不是**事后推断
- `token_source`:由 response 层根据 vendor usage 块是否存在写入,**不是**从 token 值反推
```

---

## §B 重要修订(P1)— 影响可读性 / 一致性

### B1. §12 退役流程补 dual-emit 窗口

> **状态(2026-05-22 更新)**:**已并入 master design** §12.4A / §12.4B / §12.6。master 现在区分"无外部依赖直接退役"(§12.4A)和"有外部依赖走兼容迁移"(§12.4B → §12.6),比下方原建议的单路径 4-step dual-emit 更精确。本节保留作历史参考,具体落地以 master §12.4A/4B/6 为准。

**位置**:§12.5 line 904-917

**问题**:ErrorEvent / ProcessEvent 退役没给 dual-emit 期、退役 watermark、跨仓信号、rollback 策略,直接退役有 SLO 中断风险。

**建议**:paste 入 §12.5:

```markdown
### 12.5.X 退役 watermark 与 dual-emit 窗口

退役 ErrorEvent / ProcessEvent 不是一次性切换,按 PR-22AN.1 ratchet 范式分四步:

#### Step 1: 双发期(dual-emit,持续 ≥ 14 天)

- gateway 同时发新 `RequestEvent.error` 子结构 + 旧 `ErrorEvent` 顶层事件
- 新事件加 `schema_version: "v2"`,旧事件保留 `schema_version: "v1"`
- 消费方按 `event_id` 去重(若同一 request 出现两条,以 v2 为准)

#### Step 2: 消费方切换信号(by 跨仓 commit)

- billing 消费方仓库提交 PR:从 `v1.ErrorEvent` 切换到 `v2.RequestEvent.error`
- 监控消费方同步切换
- gateway 不主动停 v1,等所有已知消费方都切换并稳定运行 ≥ 7 天

#### Step 3: 单发期(仅 v2,持续 ≥ 7 天)

- gateway 停发 v1.ErrorEvent / ProcessEvent
- 若有任何消费方报 SLO 异常,立即 rollback 到 Step 1(rollback 路径必须保留)

#### Step 4: 字段清理

- gateway 代码删除 v1.ErrorEvent / ProcessEvent struct 定义
- 旧文档头部加 OBSOLETE + 反向指针

#### Rollback 触发条件

- 任一消费方 SLO 跌出阈值
- 新事件 schema 发现不可向后兼容的字段缺失
- Rollback 路径:Step 3 → Step 1(重新启用 v1 双发);代码侧 v1 struct 保留到 Step 4 完成
```

---

### B2. `audit` / `alerts` / `trace` 子结构正交性论证

**位置**:§6.2 line 356-364

**问题**:6 个子结构中,`audit`(只放 ProviderResponseHeaders)和 `alerts`(只放 1 类 alert)是 "1 字段 1 类型" 薄壳;`trace` 8 个 `*_us` 字段实际是 1 维数据。memory [字段正交需经验验证] 要求 <2 个真实并行组合就合并。

**建议**:对每个子结构补论证表,paste 入 §6.2:

```markdown
### 6.2.X 子结构正交性论证

每个子结构必须给出 ≥2 个真实并行(A,B)用例,否则合并到上级或派生:

| 子结构 | 当前字段 | 真实并行用例 (A,B) | 决定 |
| --- | --- | --- | --- |
| outcome | <列字段> | (A: 成功 200 + token 实际写入, B: 5xx + token 全 0) | KEEP — 状态字段与计量字段确实独立 |
| request | <列字段> | (A: chat 入站, B: rerank 入站,字段大半不同) | KEEP |
| decision | <列字段> | (A: 主路径成功, B: fallback 走 backup key) | KEEP |
| audit | provider_response_headers | <待填:第二个并行用例?> | **疑似薄壳,合并到 outcome 或保留待 raw_body_refs 进入后再判断** |
| alerts | overflow_alert | <待填:第二个并行用例?> | **疑似薄壳,合并到 outcome 或独立成 OpsEvent 子类** |
| trace | ttfb_us / ttlb_us / dns_us / ... | 单维时间序列,无并行组合 | **合并为 timings map[string]int64,key 即 stage 名** |
| error | code / message / reject_attrs | (A: auth 拒, B: upstream 5xx) | KEEP |
| raw_body_refs | upload_id / sha256 | (A: 完整 capture, B: 仅 prompt) | KEEP — child-spec 决定 |
```

---

### B3. schema evolution 对接 audit follow-up

**位置**:§13.3 line 936-939

**问题**:目前只说 "兼容标记",未对接 `2026-05-21-schema-evolution-audit.md` 列出的 5 类真问题。

**建议**:paste 入 §13.3:

```markdown
### 13.3.X 对接 schema-evolution-audit 的 5 类 follow-up

[docs/2026-05-21-schema-evolution-audit.md](./2026-05-21-schema-evolution-audit.md) 识别的 5 类 gap,本文档给出处理:

| Audit gap | 处理 | Owner |
| --- | --- | --- |
| UnmarshalJSON shim 散落 | 收敛到 `internal/model/events_compat.go`(新文件),每个 shim 必须带 deprecated_in 注释 | gateway |
| Version 字段缺失 | 所有事件 struct 加 `SchemaVersion string \`json:"schema_version"\`` | gateway,本文档完成日生效 |
| DisallowUnknownFields 0 命中 | publisher 侧打开 DisallowUnknownFields,gateway 侧保持宽松(forward compat) | publisher |
| 跨仓 schema 漂移检测 | publisher 仓 CI 加 `compatibility_test.go`,对比 gateway export 的 schema fixture | publisher |
| Deprecated 字段无生命周期标记 | 字段表强制 `deprecated_in / removed_in` 列(见 §A2) | gateway |
```

---

### B4. 容量预估章节

**位置**:新增 §11.Y 或 §15

**问题**:`docs/2026-05-20-capacity-bottlenecks.md` 已识别 Kafka 流量瓶颈;本文 4 事件保留 + RawBodyEvent 新增 + RequestEvent 字段膨胀,字节量净增,但 master 一字未提。

**建议**:加新节 paste:

```markdown
### 11.Y 容量预算(对接 capacity-bottlenecks)

按 10 万用户 / 1000 QPS 量级预估(参考 [docs/2026-05-20-capacity-bottlenecks.md](./2026-05-20-capacity-bottlenecks.md)):

| 事件类型 | 单条 size 上限 | QPS 峰值 | 字节/秒 | 备注 |
| --- | --- | --- | --- | --- |
| RequestEvent | ~4 KB(含 policy_bindings / labels) | 1000 | 4 MB/s | 主流量 |
| UsageEvent | ~1 KB | 1000 | 1 MB/s | 每 request 1 条 |
| ErrorEvent(v1 兼容期) | ~2 KB | <50(错误率 5%) | 100 KB/s | dual-emit 期翻倍 |
| OpsEvent | ~500 B | <1 | <1 KB/s | 后台事件 |
| RawBodyEvent | ~50 KB(prompt+response 上限) | sampling 0.1% | 50 KB/s | 仅 opt-in |

**总字节量上限**:dual-emit 期峰值 ~10 MB/s;Kafka 拓扑须能消化此量,否则启用 sampling。

**触发降级条件**:Kafka 写入延迟 > 1s 持续 30s → 切换为 critical-only 模式(只发 ErrorEvent / OpsEvent,UsageEvent 走 outbox 重试)。
```

---

## §C 可选修订(P2)— 收尾打磨

### C1. §6.2 `usage → outcome` rename 明确性质

**位置**:§6.2 line 368-371

**建议**:加一句声明 rename 性质:

```markdown
> **rename 性质**:`RequestEventUsage → RequestEventOutcome` 是**字段语义重述**,不是 schema major bump。
> 理由:BUG-16(2026-05-21)已经把 token 字段从 `usage` 子结构移除,当前 `usage` 子结构内容已经是 "outcome 语义"(生命周期事实,不含计量明细)。本次仅 rename struct 名以消除字面歧义,wire JSON 字段名同步从 `"usage"` 改为 `"outcome"`,**双发期与 §12.5 dual-emit 窗口对齐**。
```

---

### C2. §8.2 OpsEvent 白名单核对现行调用点

**位置**:§8.2 line 614-627

**建议**:把当前列的 4 个白名单逐项与代码对照,核对方式:

```bash
grep -r "EmitOps\|emitter.EmitOps\|observe.EmitOps" --include='*.go' .
```

把 grep 结果整理成下表 paste 入 §8.2:

```markdown
| OpsEvent 类型 | 代码调用点 | 已落地? |
| --- | --- | --- |
| <type-1> | <file:line> | ✓ |
| <type-2> | <file:line> | ✓ |
| provider_keypool_degraded | <file:line> | <待核对> |
| config_sync_kms_decrypt_failed | <file:line> | <待核对> |
| <文档列了但代码没有的> | — | UNIMPL,需补实现或从白名单移除 |
```

---

### C3. 定位再确认

**位置**:文档文件名 + §1 标题

**建议**:作者自查:本文档究竟是 master,还是 vision/direction?

- 若坚持 master 定位:必须补齐 §17 / §18 / §19(见 §D)
- 若实际是 vision:改名 `event-system-consolidation-direction.md`,头部加:
  ```markdown
  > **状态**:Direction / Vision 文档,**非** master design。
  > 字段级细节以 [docs/2026-05-22-event-system-master-design.md](./2026-05-22-event-system-master-design.md)(待创建)为准,本文档仅做方向性收敛说明。
  ```

---

## §D 缺失章节骨架(P0,补齐后并入 master)

### §17 文档拓扑图(在 §1 之后)

```markdown
## 17. 文档拓扑

mermaid 图(或文字版):

  master(本文)
   ├── SUPERSEDES → 网关企业级标准_数据体系与代码差距分析_2026-05-13
   │   (其余两份 SUPERSEDED 文档已直接删除,见 §A1 表注)
   ├── CHILD-SPEC ← 2026-05-21-raw-body-capture-design
   ├── CHILD-SPEC ← 2026-05-22-usage-event-vendor-extras-gap-analysis-and-fix-plan
   ├── CHILD-SPEC ← 2026-05-21-usage-event-token-extraction-architecture
   ├── CHILD-SPEC ← 2026-05-15-stream-lifecycle-and-exit-reason-design
   ├── REFERENCES → 2026-05-14-gateway-event-reliability-and-dr-design
   ├── REFERENCES → 2026-05-20-capacity-bottlenecks
   ├── REFERENCES → 2026-05-21-schema-evolution-audit
   ├── REFERENCES → 关键文档/billing-usage-event-schema-2026-05-21
   └── EXCLUDES   → 2026-05-19-content-audit-event-design (OBSOLETE)
```

---

### §18 字段所有权矩阵(在 §6 之后)

每字段必须能定位:**属于哪个事件、由代码哪个阶段写入、所属包**。这是 master 的核心交付物。

```markdown
## 18. 字段所有权矩阵

| 字段 | 所属事件 | 子结构 | 写入阶段 | 代码位置 | 类型 | 单位 | 必填 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| client_ip | RequestEvent | request | Ingress Decoder | internal/ingress/decoder_*.go | string | — | 是 |
| user_agent | RequestEvent | request | Ingress Decoder | 同上 | string | — | 是 |
| api_path | RequestEvent | request | Ingress Decoder | 同上 | string | — | 是 |
| app_name | RequestEvent | request | Ingress Decoder | 同上 | string | — | 否 |
| session_id | RequestEvent | request | Ingress Decoder | 同上 | string | — | 否 |
| auth_cache_hit | RequestEvent | decision | Auth Chain | internal/auth/ | bool | — | 是 |
| is_idempotent_replay | RequestEvent | decision | Auth Chain | internal/ingress/server.go | bool | — | 是 |
| upstream_key_id | RequestEvent | decision | Executor | internal/dispatch/executor.go | string | — | 是 |
| account_id | RequestEvent | decision | Executor | 同上(always-empty) | string | — | 否 |
| is_fallback | RequestEvent | decision | Executor | 同上 | bool | — | 是 |
| fallback_count | RequestEvent | decision | Executor | 同上 | int | — | 是 |
| ttfb_us | RequestEvent | outcome | SSE Transport | internal/upstream/sse_transport.go | int64 | μs | 否 |
| upstream_request_id | RequestEvent | outcome | Transport | internal/upstream/{sse_,}transport.go | string | — | 否 |
| token_source | RequestEvent | outcome | SSE / Response | sse_transport.go / responder.go | string | — | 是 |
| disconnect_stage | RequestEvent | outcome | SSE Transport | sse_transport.go | string | — | 否 |
| finish_reason | RequestEvent | outcome | Response | response/usage_extractor.go | string | — | 否 |
| response_size_bytes | RequestEvent | outcome | Response | response/responder.go | int64 | byte | 是 |
| message_count | RequestEvent | request | Ingress Decoder | decoder_*.go | int | — | 是 |
| has_tool_calls | RequestEvent | request | Ingress Decoder | 同上 | bool | — | 是 |
| has_vision | RequestEvent | request | Ingress Decoder | 同上 | bool | — | 是 |
| model_parameters | RequestEvent | request | Ingress Decoder | 同上 | map[string]any | — | 否 |
| metadata | RequestEvent | request | Ingress Decoder | 同上 | map[string]string | — | 否 |
| tags | RequestEvent | request | Ingress Decoder | 同上 | []string | — | 否 |
| policy_bindings | RequestEvent | decision | Routing Planner | internal/routing/planner.go | []PolicyBindingFact | — | 否 |
| labels | RequestEvent | request | Ingress Decoder | 同上(mirror ScopeAttrs) | map[string]string | — | 否 |
| prompt_tokens | UsageEvent | (top) | Response | response/usage_extractor.go | int64 | token | 否 |
| completion_tokens | UsageEvent | (top) | Response | 同上 | int64 | token | 否 |
| total_tokens | UsageEvent | (top) | Response | 同上 | int64 | token | 否 |
| token_extras | UsageEvent | (top) | Response | 同上 | map[string]int64 | token | 否 |
| vendor_extras | UsageEvent | (top) | Response | 同上 | map[string]string | — | 否 |
| <补全所有字段> | ... | ... | ... | ... | ... | ... | ... |

**校验规则**:任一字段不在矩阵中即视为未授权字段,CI 拒收。
```

---

### §19 现状 vs 目标 diff 表(在 §18 之后)

```markdown
## 19. 现状 vs 目标态差异

| 字段 / 概念 | 现状(2026-05-22 main) | 目标态(本文档) | 差异性质 | 迁移步骤 |
| --- | --- | --- | --- | --- |
| RequestEventUsage | 已去除 token 字段(BUG-16 完成) | rename → RequestEventOutcome | rename only(C1) | dual-emit JSON 字段名,§12.5 窗口 |
| ErrorEvent 顶层事件 | 存在,与 RequestEvent.error 子结构并存 | 退役,只保留 RequestEvent.error | retire | §B1 4-step dual-emit |
| ProcessEvent | 存在 | 退役 | retire | 同上 |
| RawBodyEvent | 未实现 | 新增,opt-in,默认关 | new | child-spec(raw-body-capture)实现 |
| schema_version 字段 | 大多事件缺失 | 所有事件强制 | new field | omitempty=false,默认值 "v2" |
| account_id | always-empty 但未注释 | always-empty + 显式 wire-only 注释 | doc-only | A2 字段表注释 |
| policy_bindings | events.go:301-310 已实现 | 收入 §18 矩阵 | doc-only | §18 |
| labels | events.go:128 已实现 | 收入 §18 矩阵 | doc-only | §18 |
| ttfb_us | 已实现,无派生字段例外注释 | 加例外注释(唯一允许的派生) | doc-only | A5 |
| audit 子结构 | events.go 中实际只放 ProviderResponseHeaders | 论证正交性(§B2),否则合并 | 设计决策 | §B2 |
| alerts 子结构 | 1 类 alert | 同上 | 设计决策 | §B2 |
| trace 子结构(8 个 *_us) | 散字段 | 合并为 timings map | refactor | breaking,需 §12.5 dual-emit |
| <补全所有差异> | ... | ... | ... | ... |
```

---

## §E 处理顺序建议

1. **第一轮(2 天)**:§A1 / §A2 / §A3 / §A4 / §A5 五个 P0 paste-able 块直接并入,跑 `make lint` 检查文档锚点
2. **第二轮(1 天)**:§D 三张表(拓扑 / 字段所有权 / diff)与代码对照填全
3. **第三轮(0.5 天)**:§B1-§B4 重要修订
4. **第四轮(0.5 天)**:§C 可选修订;同时去 §A1 列的 SUPERSEDED 文档头部加反向指针
5. **第五轮(评审)**:把改完的 master design 再走一轮设计评审,验证纪律红线全部归零
