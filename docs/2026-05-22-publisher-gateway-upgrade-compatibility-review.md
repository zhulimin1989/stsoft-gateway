# Publisher + Gateway 升级发布与配置兼容评审

> **状态**: 2026-05-22 评审吸收后 — Minor revision applied(详见 §1.bis 评审吸收)
> **范围**: `tokenplatform-publisher` + `tokenplatform-gateway`
> **日期**: 2026-05-22
> **目标**:回答三个问题  
> 1. 现在双仓升级发布为什么还不够“轻松、确定、可证明”  
> 2. 配置改动为什么还没有形成强兼容保证  
> 3. 每个已识别问题的可落地解决方案是什么，应该如何进入评审与实施

---

## 1. 结论

当前体系**不是底座差**，而是**治理层还不够硬**。

好的部分已经具备：

- `publisher` 已经是 `gw:*` 的唯一写入口，避免了多写源竞争。
- `publisher` 已经有 PG outbox + worker + Redis publish 主链路，具备 at-least-once 投递基础。
- `gateway` 已经有基于 revision 的 stale-skip、周期性 full refresh、readiness 自愈等热更新能力。

真正的差距在于：

1. **缺少跨仓统一配置契约索引页**，契约真值并非不存在，而是散落在多份文档和代码注释里，缺少统一入口。
2. **缺少配置域层的 schema 演化制度收口**，事件域规则已被 `master event-system-master-design.md §13.3` 覆盖，但配置域仍依赖发布顺序和人为记忆。
3. **缺少升级顺序与 mixed-version 共存保证**，无法一眼判断 old/new 组合是否安全。
4. **缺少 publisher 输出物对 gateway 读侧的强验证门**，存在“写成功但未被正确消费/应用”的风险。
5. **缺少 fleet 级应用完成证明和回滚证明**，上线/回滚更多依赖经验，而不是依赖可观察的闭环状态。

所以当前的判断不是“不能继续演进”，而是：

- **可以继续演进**
- **可以继续做 event 重构、raw body event 消费端开发、配置域扩展**
- 但要先把下面这几类兼容治理问题补成**制度 + 文档 + 测试 + 发布门禁**

---

## 1.bis 2026-05-22 评审吸收(含决策依据)

本节是 2026-05-22 第三方 code-grounded 评审的吸收记录。评审用 grep / Read 实际核对了 §3 提到的 8 个 P0 在代码侧的现状,结论是 **Minor revision** —— 文档定性合理但**严重低估了 gateway 仓现有代码资产**,且 P0-2 跟刚 ship 的 `master event-system-master-design.md §13.3` 直接重叠却没引用。本节按"问题 → 决策依据 → 解决方案"三段式整理每条修订。

### 1.bis.1 评审关键发现

| 维度 | 评审结论 | 代码 / 文档定位 |
| --- | --- | --- |
| P0 真实性 | 8 项中 4 项**部分高估**,4 项真实 | 详见各 P0 inset |
| 跟 master §13.3 重叠 | **P0-2 schema 演化规则与 master §13.3.1-13.3.4 强重叠**;事件域已被覆盖,本 doc 应只补配置域 | `master §13.3` 已 ship(commit 72b7b54) |
| 现有 doc 重叠 | P0-1 / P0-7 已被 `schema-evolution-audit §4` + `gateway-redis-keys-reference` + `publisher-interface-spec` 实质覆盖 | 三份合起来 3636 行 |
| 现有测试资产 | **P0-3 / P0-4 并非“几乎裸奔”**:已有 publisher revision key 测试 + gateway subscriber 对 `provider_update` / `platform_update` / `security_update` / stale `full_reload` 的回归测试 | `internal/configsync/publisher_test.go:125` / `internal/runtime/config_subscriber_test.go:454,666,725,761` |
| 纪律红线 | **2 处踩红线**(写 Redis 必须带 TTL / gateway 不造业务子系统);**1 处微踩**(聚合表 YAGNI) | 见 1.bis.3 |
| 遗漏的真 P0 | **publisher `Set` adapter 忽略 TTL 参数** — 接口签名先行 bug;gateway 仓 0 production caller,跨仓 publisher 仓写 `gw:platform:config` 才生效;补 P0-9 | `internal/configsync/publisher.go:164-166` |
| PR-22AN 范式描述 | §2.3 实质正确,但 P0-2 规则 B "reader 主动删兼容"跟 PR-22AN 实践偏差 | gateway 作 read-only 端,shim 留着自然死,不需要主动删 |

### 1.bis.2 P0 重新分级(评审吸收后)

| P0 | 评审前定级 | 评审后定级 | 决策依据 |
| --- | --- | --- | --- |
| P0-1 跨仓配置契约主表 | P0 | **降 P1** | 契约真值已在 `configsync/types.go` JSON tag + 三份现有文档;只缺 index page,不缺契约。**解决方案**:补一份 index doc 跨链三份现有文档,不再写新主表 |
| P0-2 schema 演化制度 | P0 | **P0**(但拆分)| 事件域已被 master §13.3 覆盖,本 doc 应:(1) 显式 reference master §13.3 处理事件域 / (2) 仅补**配置域**等价矩阵 5 行 / (3) 不创建第二个权威源。**解决方案**:重写 P0-2 落地物为"配置域 schema 5 行矩阵 + reference master §13.3" |
| P0-3 写入≠消费 | P0 | **P0**(保持) | reload 完备性矩阵真实缺失;e2e 矩阵化合理。**解决方案**:用 `configsync/publisher_test.go::TestConfigPublisher_FourDomainsHitCorrectRevisionKeys` 风格做底座扩 4 domain reload 矩阵 |
| P0-4 Revision 机制脆弱 | P0 | **P0**(强化方案)| `commitDomainUpdate` 已封装 write→Incr→Publish + invariant test 已有,doc 说"靠注释提醒"高估缺失。**解决方案**:加 lint/CI 硬约束 — 禁止 `configsync/publisher` 包外直接调 `redis.HSet/SET` 写 `gw:*` 前缀;违反 CI fail |
| P0-5 caller-compile 静默漂移 | P0 | **降 P1** | `schema-evolution-audit P0-3` 已给出 `DisallowUnknownFields` 测试方案。**解决方案**:cross-ref 现有 audit P0-3,不重复 |
| P0-6 升级顺序矩阵 | P0 | **P0**(保持,真 P0)| 无替代且无现成产物;落地最具体。**解决方案**:矩阵以 PR-22AN `ProviderInfo.UnmarshalJSON` + `KeyMeta.UnmarshalJSON` 作为已通过实证案例,其余空格按规则推导 |
| P0-7 配置域 schema/version 不齐 | P0 | **降 P1** | `schema-evolution-audit §2.2` 已列死 7 个域级风险。**解决方案**:dedup 进 audit,本 doc 改为 cross-ref |
| P0-8 fleet 兼容看板 | P0 | **P0 砍能力 B** | "节点 × domain × revision 三轴"保留;"caller_service / batch_id / request_id" 砍掉(踩 gateway 不造业务子系统红线)。聚合手段交给下游 Prometheus / 控制面 |
| **P0-9 publisher Set adapter 忽略 TTL 参数** | (新增) | **P0**(真 bug)| `internal/configsync/publisher.go:164-166` `goRedisPublisherAdapter.Set` 收 `ttlSeconds int` 但实现 `Set(ctx,key,value,0)` 完全忽略参数。**实证影响范围**(第二轮评审 grep 验证):gateway 仓**当前 0 production caller**(MutationWriter.Set 在 gateway 仓代码路径里没人用);跨仓 publisher 仓写 `gw:platform:config` String key 才真受影响;`gw:revoked_keys` / `gw:ip_blocklist` 是 Redis **Set 数据结构**,不走此路径。违反 memory `feedback_redis_ttl_required`。**解决方案**:让 `publisher.go:Set` 与 `infra/redis_impl.go:229-237 GoRedisClient.Set` 语义对齐(`ttlSeconds <= 0` → 无 TTL / `> 0` → 秒数);不引入新 0 值语义。详见 §3 P0-9 |

### 1.bis.3 纪律红线核对(评审发现)

| 红线 | 当前是否踩 | 触发位置 | 处理 |
| --- | --- | --- | --- |
| **写 Redis 必须带 TTL** | ✅ **接口踩(实际生产风险在跨仓)** | `publisher.go:164-166` `Set` 忽略 `ttlSeconds`;gateway 仓 0 caller,跨仓 publisher 仓写 `gw:platform:config` 受影响 | **新增 P0-9 修复,需跨仓配合** |
| **gateway 不造业务子系统** | ✅ 踩 | P0-8 能力 B caller_service / batch_id 维度 | **砍能力 B 业务维度,只保留节点 × domain × revision 三轴** |
| 聚合表 YAGNI | ⚠️ 微踩 | P0-8 "fleet apply 收敛判定"隐含中心聚合,无具体报表 spec | 改 "提供节点级 endpoint 暴露 revision,聚合手段交给下游 Prometheus" |
| account 维度复活 | ✓ 不踩 | — | — |
| 模型名 bare-only | ✓ 不踩 | — | — |
| 金额类型 int64 | ✓ 不踩 | — | — |

### 1.bis.4 跟 master event design §13.3 的明确分工

刚 ship 的 master §13.3 "schema 演进兼容规则" 已经成文 5 节 + 12 行字段级变更矩阵,覆盖**事件域**(UsageEvent / RequestEvent / ErrorEvent / ProcessEvent / OpsEvent / RawBodyEvent)。

**本 doc P0-2 重新定位**:

- **事件域 schema 演化**:reference `master §13.3.1-13.3.5`,本 doc **不复述**
- **配置域 schema 演化**(本 doc 独有范围):补 5 行配置 domain 等价矩阵 + pending 配置变更清单

| 域 | schema 演化权威 | 处理 |
| --- | --- | --- |
| 事件(UsageEvent / RequestEvent / 等) | `master §13.3` | reference,本 doc 不重复 |
| 配置(KeyMeta / RouteConfig / ProviderInfo / KeyPoolMeta / PlatformConfig / SecurityPolicy / KeyPoolEntry) | **本 doc** | 5 行配置 domain 等价矩阵 + 镜像 master §13.3.5 的 pending 变更清单 |
| Deployment env(KMS / TLS / Redis) | `2026-05-14-control-server-integration-guide.md` | reference |

### 1.bis.5 落地优先级调整(评审吸收后)

原 §4 Phase 1/2/3 排序基本合理,但 Phase 1 全部产物都是"写文档",**会推迟实际兜底**(`publisher.go:164` TTL bug / `KeyPoolEntry` 漏 Revision)。调整如下:

**Phase 0(新增,先解 hard bug)**:
- P0-9:修 `publisher.go:164-166` TTL bug,跟 `infra/redis_impl.go:229-237` 语义对齐(`ttlSeconds <= 0 → 无 TTL` / `> 0 → 秒数`)+ miniredis 单测 + 跨仓 publisher 仓 caller 审计 `gw:platform:config` TTL 配置
- `KeyPoolEntry.Revision` 字段补齐(从 `schema-evolution-audit P1-4` 拉过来)
- 工时:**gateway 仓 0.5 人日 + 跨仓 publisher 仓配合 1-1.5 人日 + ack 等待 1-2 工作日;总计 1.5-2 工作日 + 跨仓协同**(原"0.5 天"估算第二轮评审订正后严重低估)

**Phase 1(原 Phase 1 精简)**:
- 跨仓配置契约 index page(P0-1 降级版,跨链三份现有 doc)
- P0-2 配置域 5 行等价矩阵(不写新 schema-evolution-governance.md,直接 reference master §13.3 + audit §4)
- P0-4 lint/CI 硬约束(禁止 `gw:*` 旁路写)
- **Wave A**(2026-05-22 已完成 commit `362fe1e`):7 配置域 + SecurityPolicy 补 SchemaVersion + Revision 字段 — 版本兼容硬基础
- **Wave A 跨仓 followup**(2026-05-22 已落 spec):
  - `docs/2026-05-22-publisher-schema-version-fill-spec.md`:publisher 仓补 `fill*Defaults` + dataplane struct 同步 + `gw:security:meta` 方案 A;2-3 工作日
  - `docs/2026-05-22-publisher-batch-status-endpoint-spec.md`:publisher 加 `GET /api/v1/batches/{id}` 让调用方查询 batch 行级状态(P0-3 / P0-8 实质修复);~2.5 工作日
  - `docs/2026-05-22-publisher-worker-logging-spec.md`:publisher worker 每次 Redis 失败都打日志 + 所有日志携带 batch_id(P0-3 实质修复);~2.3 工作日
- 工时:1 天(gateway 侧)+ 跨仓 publisher 仓 followup 3 份 spec 合计 ~7 工作日

**Phase 2 / Phase 3** 维持原顺序,但删除 P0-1 / P0-5 / P0-7 已被 dedup 的内容。

### 1.bis.6 与现有 docs 的关系明确化

- `schema-evolution-audit.md` — **本 doc 不超越,只在配置域层 reference**;P0-7 dedup 后只保留 cross-ref
- `gateway-redis-keys-reference.md` + `publisher-interface-spec.md` + `control-server-integration-guide.md` 三份现有 doc — **P0-1 index page 跨链这三份,不再写新主表**
- `master event-system-master-design.md §13.3` — **事件域 schema 演化授权,本 doc 不重复事件域规则**
- `redis-hotpath-optimization-plan.md` — 跟 P0-4 "禁止旁路写 gw:*" 直接相关,**新增 reference**

---

## 2. 已有基础

### 2.1 Publisher 已经具备“唯一写入口 + 顺序发布”基础

- `tokenplatform-publisher/README.md` 明确 `publisher` 是 gateway data-plane Redis(`gw:*`) 的唯一写入口。
- 调用链路是 `caller-service -> HTTP API -> PG outbox -> worker -> Redis -> gateway nodes`，这是正确的控制面/数据面分层。
- `internal/publisher/impl.go` 已经实现 `Idempotency-Key` 去重与 `BatchID` 回查，降低调用方重试双写风险。

**评价**:

- 这意味着“写路径收口”已经做对了。
- 后面的兼容治理，应该建立在“只允许经过 publisher 变更 gw:*”这一前提上继续加强，而不是再引入旁路写。

### 2.2 Gateway 已经具备 revision 驱动的热更新能力

- `internal/runtime/config_subscriber.go` 已按 domain 维护 revision 水位。
- message 缺失 revision 时，gateway 会回源 Redis 读取对应 domain 的 live revision。
- stale revision 会被 skip。
- `periodicRefresh()` 每 30s 做全量刷新，作为漏消息和局部失败的兜底。
- `SetReadinessRecheck()` 已支持启动后空配置场景的后续自愈。

**评价**:

- 热更新主干已经存在。
- 问题不在“有没有热更新”，而在“这套语义是否对所有配置域、所有消息类型、所有补偿路径都统一成立”。

### 2.3 局部配置域已经有正确的 schema 演化范式

- `internal/configsync/types.go` 的 `ProviderInfo.UnmarshalJSON()` 已支持 legacy `api_type` 到新 `api_types` 的提升。
- `internal/model/keymeta.go` 的 `KeyMeta.UnmarshalJSON()` 已支持 legacy `effective_policies` 到新 `policies` 的双读。
- `publisher` 端已经把 `KeyMeta.schema_version` / `revision` 默认值收口到 publisher 填充，避免调用方感知控制面协议版本。

**评价**:

- 这说明项目里已经有“正确答案样板”。
- 现在缺的不是想法，而是把样板推广成全仓统一制度。

---

## 3. 核心问题、风险与解决方案

> **2026-05-22 收口说明**:本节以 `§1.bis` 的评审吸收结论为准，下面的优先级已经按吸收后的最终定级重排。  
> - **真 P0**: P0-2 / P0-3 / P0-4 / P0-6 / P0-8 / P0-9  
> - **降级 P1**: P1-1(原 P0-1) / P1-2(原 P0-5) / P1-3(原 P0-7)  
> - 事件域 schema 演化**一律引用** `master event-system-master-design.md §13.3`，本节不再复述第二套权威规则

本节按“问题 -> 风险 -> 解决方案 -> 预期落地产物”的方式展开，供评审直接逐项讨论。

### P1-1 缺少跨仓配置契约 index page（原 P0-1，2026-05-22 降级）

#### 当前问题

当前关于 publisher 与 gateway 的配置契约，分散在：

- `tokenplatform-publisher/docs/publisher-api-reference.md`
- `docs/2026-05-14-control-server-integration-guide.md`
- `docs/2026-05-21-schema-evolution-audit.md`
- gateway / publisher 各自代码注释

它们都提供了局部真相，但没有一个**统一索引视图**快速回答：

- 这个配置域叫什么
- 通过哪个 publisher API 写入
- 最终落到哪个 Redis key / hash
- wire payload 的 authoritative struct 是什么
- schema/version 字段是什么
- gateway 的读取入口和 reload 入口是什么
- 允许哪些向后兼容方式
- 删除字段的顺序是什么
- 升级顺序是什么
- 回滚顺序是什么

#### 风险

- 新人或 reviewer 无法快速判断一次变更是不是跨仓 breaking change。
- 一个域的 schema 改动，往往需要同时翻 publisher 文档、gateway 代码、integration guide 才能确认。
- 发布风险从“系统自动校验”退化成“靠人记住”。

#### 解决方案

**不再新造一份“配置契约主表”权威源**，而是补一份 **index page**，把现有真值源跨链起来：

- `publisher-interface-spec` / `publisher-api-reference`
- `gateway-redis-keys-reference`
- `schema-evolution-audit`
- `control-server-integration-guide`

index page 只负责回答“去哪看”，不重复承载字段真值。建议列：

| 列 | 说明 |
|---|---|
| Config Domain | 拓扑 / credential / platform / security / override 等 |
| 真值源文档 | 哪份文档是该域的主说明 |
| Publisher API | 该域唯一写入口 |
| Redis Key / Hash | 最终落盘位置 |
| Gateway Reader | `LoadAll` / `ReloadProviders` / `ReloadSecurity` 等 |
| Notify Type | publisher 发的消息类型 |
| 兼容规则来源 | 指向 `schema-evolution-audit` 或 master §13.3 |
| 测试入口 | 对应 e2e / schema test / invariant test |

#### 预期落地产物

1. 新增 `docs/2026-05-22-publisher-gateway-config-contract-index.md`
2. 作为所有配置域变更 PR 的强引用索引页
3. checklist 文档继续只做“执行清单”，不重复承载契约真值

#### 评审结论建议

- **建议做(P1)**
- 这是降低查阅成本的治理补齐项，不应再制造第二权威源

---

### P0-2 字段 / schema 演化规则有实践、没制度

#### 当前问题

> **范围收口**:事件域 schema 演化由 `master event-system-master-design.md §13.3` 负责；本节只处理**配置域**(KeyMeta / RouteConfig / ProviderInfo / KeyPoolMeta / PlatformConfig / SecurityPolicy / KeyPoolEntry)。

目前已经出现多种演化方式：

- `api_type -> api_types`
- `effective_policies -> policies`
- `owned_by` 空值 fallback
- `KeyPoolMeta.Strategy` 作为兼容 fallback，未来退役
- `allowance_bindings` 计划退役

这些做法本身不一定错，但缺少统一制度来定义：

- 什么叫 additive change
- 什么时候必须双读
- 什么时候必须双写
- deprecated 字段至少保留多久
- 谁批准字段删除
- 什么时候允许 reader 停止兼容旧字段
- 哪些字段属于 caller 业务语义，哪些字段属于 publisher/gateway 协议语义

#### 风险

- 每次 schema 变更都需要重新发明一套迁移流程。
- 兼容窗口可能过短，consumer 尚未迁移完就被切断。
- 旧字段是否还能删，完全依赖个人记忆。

#### 解决方案

**不再新建第二份通用 schema governance 文档**。做法改为：

1. **事件域**:直接引用 `master §13.3.1-13.3.5`
2. **配置域**:在本仓补一张**5 行配置域等价矩阵**
3. **现有高风险 gap**:直接 cross-ref `schema-evolution-audit §4`

配置域等价矩阵建议至少回答：

| 域 | 当前兼容方式 | 历史字段/行为 | reader 策略 | writer 策略 | 退出条件 |
|---|---|---|---|---|---|
| ProviderInfo | Unmarshal shim | `api_type -> api_types` | dual-read | 只写新字段 | 旧 publisher 停写后保留 shim 自然失活 |
| KeyMeta | Unmarshal shim + SchemaVersion | `effective_policies -> policies` | dual-read | 只写新字段 | 历史数据完成重发/淘汰 |
| RouteConfig / ModelCatalog / PlatformConfig | additive + ignore-unknown | 以字段新增为主 | 宽读 | writer additive | 避免 rename/delete 无窗口 |
| SecurityPolicy | 当前版本信号弱 | `UpdatedAt` only | 宽读 | additive | 先补版本化模板 |
| KeyPoolEntry | 版本信号不齐 | `Revision` 缺口 | 宽读 | additive | 先补 `Revision` 字段 |

##### 规则 A：新增字段

- 默认只允许 additive
- 新字段必须 `omitempty`
- 新 gateway 必须容忍旧 publisher 不写该字段
- 如字段会改变行为，必须定义默认行为

##### 规则 B：字段 rename / shape 变化

- 禁止直接 rename
- 必须走“新字段上线 -> reader 双读 -> writer 切新字段 -> 观察窗口 -> 停写旧字段”的固定流程
- **gateway 作为 read-only 端**，compat shim 通常应“自然失活”，而不是为删而删

##### 规则 C：字段删除

- 删除必须有 `deprecated_in` / `stop_write_in` / `remove_read_in`
- 删除前必须先让 publisher 停写旧字段
- gateway 在观察窗口内继续 ignore / dual-read

##### 规则 D：版本字段

- 所有配置域都必须明确：
  - 是否有 `schema_version`
  - 当前版本号
  - 接受哪些历史版本
  - 对旧版本是兼容读取还是拒收

##### 规则 E：兼容窗口退出条件

- 旧字段删除不能只看“代码已经改完”
- 必须看：
  - 所有 writer 已切新字段
  - 所有 reader 已兼容新字段
  - integration / replay / rollback 验证已完成

#### 预期落地产物

1. 在 `publisher-gateway-config-contract-index` 中新增“Compatibility Source / Exit Condition”列
2. 在本 doc 或配套 doc 中补“配置域 5 行等价矩阵”
3. PR 模板新增一段：这次改动属于 add / rename / delete / semantic-change 中哪类
4. 显式 cross-ref `master §13.3` + `schema-evolution-audit §4`

#### 评审结论建议

- **必须做**
- 但只做**配置域补缺**，不再重复发明事件域第二套规则

---

### P0-3 Publisher 写成功不等于 Gateway 一定正确消费并应用

#### 当前问题

`scripts/integration_e2e/COVERAGE.md` 已记录过多类真实问题：

- gateway 不识别 publisher 事件类型
- gateway 空启动后不能因后续 publisher 写入而自愈 ready
- 缺 `ReloadAllModels` / `ReloadProviders`
- security 域写入未正确带 revision，导致 gateway 永远 skip reload

这说明过去真实出现过“控制面写了，但数据面没正确感知 / 没正确应用”的链路断层。

但 2026-05-22 code-grounded 评审也确认,这里**不是零覆盖**:

- `internal/configsync/publisher_test.go::TestConfigPublisher_FourDomainsHitCorrectRevisionKeys` 已覆盖四个 domain 的 revision key / publish channel 绑定
- `internal/runtime/config_subscriber_test.go` 已有 `provider_update` / `provider_delete` / `platform_update` / `security_update` subscriber 级回归用例
- `internal/runtime/config_subscriber_test.go` 还有 stale `full_reload` skip 测试,证明 gateway 侧 revision 护栏并非只停留在注释

所以本项真 gap 不是“完全没测”,而是**缺少把 writer 路径、消息契约、reader reload、最终行为验证串成同一张门禁矩阵**。

#### 风险

- 配置看起来“已经发布成功”，但部分网关节点其实仍跑旧配置。
- 问题不会立即表现成 HTTP 4xx/5xx，而是表现成局部节点行为不一致。
- 这是灰度发布、分批升级、跨 region rollout 最危险的一类隐性失败。

#### 解决方案

把“写入成功 -> 通知正确 -> reload 正确 -> 应用成功”拆成四层契约并分别收口：

##### 层 1：message type 契约化

- 为每个配置域维护唯一 notify type 列表
- 新增 notify type 时，必须同时更新：
  - publisher emit
  - gateway subscriber switch case
  - 契约测试

##### 层 2：reload completeness 契约化

- 每个 domain 明确对应的 reload 入口
- 禁止“写了域 X，但 gateway 实际只 reload 了域 Y 的一部分”
- 批量更新必须有明确的 batch reload 入口，不允许把批量语义寄托在多次单条 reload 上

##### 层 3：apply success 可观测化

- Gateway 每次 commit 后都应输出：
  - domain
  - revision
  - before/after count
  - success / fail
- 对失败的 reload 给出明确错误计数和最近一次失败原因

##### 层 4：e2e 验证产品化

- 为每个配置域建立统一验证模板：
  1. publisher API 写入
  2. Redis 数据形态验证
  3. gateway 日志 / 状态端点验证
  4. 实际请求行为验证

#### 预期落地产物

1. `publisher-gateway-config-contract-index` 增加 `Notify Type` 和 `Gateway Reader` 反向索引
2. 为每个 domain 建立 `publisher write -> gateway reload` 契约用例矩阵
3. `scripts/integration_e2e/COVERAGE.md` 从“发现 gap”升级为“强制门禁矩阵”

#### 评审结论建议

- **必须做**
- 历史已经证明这里只靠代码 review 不够，必须靠矩阵化测试和统一契约

---

### P0-4 Revision 机制是核心支柱，但当前边界仍然脆弱

#### 当前问题

当前 revision 机制已是热更新正确性的核心：

- publisher `commitWithRevision()` 会在 trailing publish 前插入 `INCR`
- worker 负责把 `INCR` 结果注入 notify message 的 `revision`
- gateway 依靠 message revision 或回源 revision 做 monotonic stale-skip

但代码里已经记录过真实事故：错误地把 UnixMicro 级业务 revision 带入 notify message，会污染 gateway 的本地水位，导致后续正常 revision 全部被判 stale。

#### 风险

- 任何一个新写路径如果漏走 `commitWithRevision()`，就可能重新引入“写成功但不生效”的风险。
- 任何一个新 domain 如果 revision 语义与现有 domain 不一致，会破坏全局可推理性。
- 周期性 refresh 虽能兜底，但会把确定性变成“最多 30s 后自愈”，不适合作为主正确性机制。

#### 解决方案

把 revision 协议提升为**双仓硬约束**。

##### 规则 A：notify message 的 revision 只能来自 domain counter

- 业务 payload 内自带的 `revision` 仅用于对象排序 / 对账 / DR replay
- notify message 的 `revision` 一律只允许来自 domain `INCR`
- 禁止任何 caller / publisher 业务层自行预填 notify revision

##### 规则 B：所有可触发 reload 的写路径必须走统一 helper

- publisher 侧禁止手工拼“写 Redis + 发消息”
- 必须统一走 `commitWithRevision(domain, rows...)`
- 对不需要 revision 的路径要明确标记“不触发 gateway reload”

##### 规则 C：每个 domain 的 revision key 和 message type 一一绑定

- topology / credential / platform / security / override 分开维护
- 配置契约 index page 或 `revision-protocol-spec` 中必须显式列出 revision key

##### 规则 D：新增路径必须过 invariant test

- 验证顺序必须是：
  - HSET/SET/SADD/SREM 落盘
  - INCR 对应 domain revision
  - PUBLISH 消息带 revision
  - gateway 收到后成功 apply

#### 预期落地产物

1. 新增 `docs/2026-05-22-revision-protocol-spec.md`
2. 在 publisher 侧建立“所有 gateway reload 相关写路径必须走 `commitWithRevision`”的 reviewer checklist
3. 在 gateway 侧建立“所有 `UpdateMessage.Type` 必须映射 domain + reload 入口”的 reviewer checklist
4. lint/CI 硬约束:禁止 `configsync/publisher` 包外直接写 `gw:*`

##### lint 实现工具选型(2026-05-22 跨仓核对补充)

golangci-lint 标准 linter **没有 prefix-aware 的写约束** checker;`forbidigo` 只能基于函数名/方法名禁用,**无法表达"调用方包路径 × 调用目标 key 前缀"组合判定**。可行方案:

- **方案 A(推荐)**:写一个 `cmd/check-gw-redis-write` 自定义 analyzer(go/analysis 框架,~150 行),CI 跑 `go vet -vettool=...`。可以 AST 解析具体识别"`*redis.Client.Set/HSet/SAdd/SRem` 调用 + 字符串字面量参数 prefix=='gw:' + 调用方包路径 ∉ allowlist";误报率最低
- **方案 B(轻量)**:pre-commit / CI script + `grep -nE 'redis\.(Set|HSet|SAdd|SRem)\(' --include='*.go' --exclude-dir=test/...` + 人工 review allowlist;false positive 较多(误命中 `gw2:*`)
- **方案 C(中间)**:`forbidigo` 禁所有 `redis.Set`/`redis.HSet` 等基础方法 + 在 allowlist 包内加 `//nolint:forbidigo` 标注豁免;粒度粗,但实施成本最低

**推荐方案 A**:Phase 1 落地时单独估 1-1.5 人日完成 analyzer + CI 接入。运行时合法的非配置域写(`gw2:*` 前缀的 `auth_health` / `keypool_state` / `scoped_cb mirror` / `finalize_ledger` / `routing flusher` 等)需进 allowlist。

**关键 scope 边界**(2026-05-22 第三轮核对):
- **禁止**:`gw:*` 前缀(配置域 — publisher 唯一写入口)的非 `configsync/publisher` 包写入
- **放行**:`gw2:*` 前缀(运行时业务子系统:CC 计数 / health mirror / cooling / kill switch)所有包都可写
- **放行**:`*_test.go` / `cmd/disttest` / `scripts/integration*` 故意直写 harness

#### 评审结论建议

- **必须做**
- revision 机制已经是系统主正确性基础,不能继续停留在"靠代码注释提醒"
- **lint scope 需 code-grounded 收口**:仅约束 production 代码路径;放行 `*_test.go`、`cmd/disttest`、`scripts/integration*` 这类故意直写 Redis 的测试/演练 harness,避免把测试夹具误判为旁路写

---

### P1-2 “caller compile -> publisher shape-check -> gateway execute” 仍有静默漂移风险（原 P0-5，2026-05-22 降级）

#### 当前问题

现在不少字段是 caller 业务侧 compile 产物，例如：

- `policies`
- `resource_bindings`
- `allowance_bindings`
- 某些 route / provider 相关配置的业务解释

publisher 文档也明确说明，publisher 对这些字段主要负责：

- 校验 wire shape
- 不展开业务语义
- 不承担业务编译责任

这条分工本身是对的，但中间缺了一层保障：

- caller compile 出来的新字段 / 新枚举 / 新语义，gateway 读侧是否真正理解？
- publisher 只是“收下并转发”，却没有对“gateway 是否可消费”做系统性验证。

#### 风险

- caller 以为自己发布了新能力，gateway 实际忽略或部分忽略。
- 形成“publisher API 200 + Redis 有数据 + gateway 行为没变”的静默漂移。
- 最难排查，因为每一层看起来都没报错。

#### 解决方案

这项**不再单独起一套治理体系**,而是并入两条现有工作:

1. `schema-evolution-audit P0-3`:补 `DisallowUnknownFields` writer-side schema test
2. Phase 2 的 `publisher-output -> gateway-reader` 契约测试矩阵

也就是说:

- 先通过 writer-side strict schema test 堵"拼错 key / 类型漂移"
- 再通过契约测试堵"能写但读侧不懂 / 行为变了"

##### 现状澄清(2026-05-22 跨仓核对补充)

跨仓核对 publisher 仓后发现:audit P0-3 提的 `DisallowUnknownFields` **不是 publisher 仓当前的现状机制**。publisher 仓走的是**显式枚举校验** (`tokenplatform-publisher/internal/publisher/impl.go:1097-1178`):

- 用 `validateKeyMeta()` / `validateEnum()` 显式遍历每个字段的合法枚举值(`keyMetaStatuses` / `providerStatuses` / `keyPoolEntryStatuses` / `routeEntryStatuses` 4 张 map)
- 校验 KeyHash 格式、revision 范围、IP whitelist、model list 上限、scope attrs 上限等
- **不使用 `json.NewDecoder().DisallowUnknownFields()`** —— 拼错 key 会被静默忽略,不 fail

所以 P1-2 落地时,**两个方向都可以走但要先选一条**:

- **方向 A(扩 publisher 端现有显式校验)**:把 audit P0-3 的产物从"补 DisallowUnknownFields test"改成"扩 4 张枚举 map 到完整字段覆盖 + 加 strict field-presence 校验";改动量更可控,不破坏现有 publisher 行为
- **方向 B(改造 publisher 端解码层)**:audit P0-3 的原方案,在 publisher writer 入口处加 `DisallowUnknownFields` 解码;改动量更大,但跟 gateway 仓 strict header / strict catalog 风格更一致

**推荐方向 A** —— 跟 publisher 仓现有 explicit-validation 风格自洽,工作量可估,不引入两套 schema 校验心智模型。

#### 预期落地产物

1. cross-ref `schema-evolution-audit P0-3`
2. 建立跨仓 fixture 套件：publisher 生成样本，gateway 消费样本
3. 在必要字段上补枚举 / 互斥 / 必填组合校验

#### 评审结论建议

- **建议做(P1)**
- 不单独造新权威源，挂靠现有 audit + Phase 2 契约测试即可

---

### P0-6 缺少升级顺序保证，无法明确 old/new 版本组合是否安全

#### 当前问题

当前虽然有许多局部兼容说明，但没有一份显式矩阵说明以下组合的安全性：

1. old publisher + new gateway
2. new publisher + old gateway
3. mixed gateway fleet + old publisher
4. mixed gateway fleet + new publisher
5. rollback publisher while gateway stays new
6. rollback gateway while publisher stays new

#### 风险

- 发布时只能凭经验回答“先发哪边”。
- rollback 场景最危险，因为最容易出现“前滚路径可行，后滚路径不可行”。
- mixed fleet 期间如果没有明确保证，灰度上线就可能把问题放大到整批节点。

#### 解决方案

建立**升级顺序与回滚顺序矩阵**，并把它变成 release gate。

##### 矩阵维度

每个配置域或 schema 变更项都要回答：

- gateway 是否可先升级
- publisher 是否必须先升级
- 旧 publisher 是否能喂新 gateway
- 旧 gateway 是否能忽略新 publisher 新字段
- rollback 的最小安全顺序是什么

##### 典型策略

- **新增字段**: 允许 gateway 先升级，再升级 publisher
- **字段 rename / shape 变化**: gateway 先具备双读，再升级 publisher writer
- **字段删除**: publisher 先停写旧字段，gateway 保留双读窗口，最后删 reader 兼容
- **notify type 变更**: gateway 必须先支持新 type，再允许 publisher 发

#### 预期落地产物

1. 新增 `docs/2026-05-22-publisher-gateway-rollout-matrix.md`
2. 每次跨仓 PR 必须在矩阵中登记变更类型和安全顺序
3. deployment checklist 引用该矩阵，不再只写抽象提示

#### 评审结论建议

- **必须做**
- 这是把“经验发布”升级为“制度发布”的关键一步

---

### P1-3 配置域的 schema/version discipline 不统一（原 P0-7，2026-05-22 降级）

#### 当前问题

不同配置域目前成熟度不一致：

- `ProviderInfo` 有兼容 shim
- `KeyMeta` 有 `SchemaVersion` 和 legacy dual-read
- `SecurityPolicy` 只有 `UpdatedAt`
- `KeyPoolEntry` 的版本/演化信号较弱
- `RouteConfig` / `ModelCatalogEntry` / `PlatformConfig` 虽有 `Revision`，但 schema 演化制度不统一

#### 风险

- 不同域需要不同的“心智模型”，难以统一评审标准。
- reviewer 很难一眼判断“这个域能不能安全做 breaking-adjacent 改动”。
- 新增域时没有明确模板，很容易回到“先跑起来再说”的路径。

#### 解决方案

这项不再单独扩成新主线，直接作为 `schema-evolution-audit §2.2 / §4` 的 follow-up 执行。

##### 每个配置域至少回答 6 个问题

1. authoritative struct 是什么
2. 是否有 `schema_version`
3. 是否有 object-level `revision`
4. 是否有 domain-level revision counter
5. 对旧字段是 dual-read、ignore-unknown 还是 hard reject
6. 该域的删除和回滚策略是什么

##### 统一模板建议

- **配置实体版本**: `schema_version`
- **对象实例版本**: `revision`
- **域级 reload 水位**: `gw:config:rev:<domain>`

其中：

- `schema_version` 解决“如何解释结构”
- `revision` 解决“哪个对象更新”
- `domain revision` 解决“gateway 是否该 reload”

三者职责不能再混用。

#### 预期落地产物

1. 在配置契约 index page 中对每个 domain 标明三类版本字段现状
2. `schema-evolution-audit` 保持为域级缺口真值源
3. 新增域时按统一模板验收

#### 评审结论建议

- **建议做(P1)**
- 重点不是重写一份新文档，而是按 audit 逐域补齐

---

### P0-8 缺少 fleet 级应用完成证明、回滚证明和运行时兼容看板

#### 当前问题

当前已经有一些日志和调试入口，但还没有形成下面这些关键能力：

- 某个节点当前应用到各 domain 的哪个 revision
- 某个 batch / 某次配置变更是否已经被全部 gateway 节点应用
- 哪些节点落后
- rollback 后是否已经全量回到目标 revision

#### 风险

- 发布时只能看“publisher 写成功了”或“部分流量没报错”，但看不到整体落地情况。
- 回滚时缺少“回滚已完成”的证据。
- 排障时很难区分是 writer 问题、notify 问题、reload 问题还是节点 lag 问题。

#### 解决方案

建立**运行时兼容与 rollout 可观测闭环**。

##### 能力 A：节点级 revision 状态面

- 每个 gateway 节点暴露：
  - topology revision
  - credential revision
  - platform revision
  - security revision
  - 最近一次 reload 成功时间
  - 最近一次 reload 失败原因

##### 能力 B：fleet apply 收敛判定

- 通过 scrape/聚合判断“所有节点 revision >= target revision”
- 作为上线后观察和回滚完成的明确门禁

#### 预期落地产物

1. 发布观测面板：按 domain 看各节点 revision
2. rollout runbook：如何判定“已全部收敛”
3. rollback runbook：如何判定“已全部回退”

#### 评审结论建议

- **必须做**
- 这是“上线容易”和“回滚容易”的最后一公里
- **范围已收口**:只保留节点 × domain × revision 三轴；聚合手段交给下游 Prometheus / 控制面

---

### P0-9 publisher Set adapter 忽略 TTL 参数(2026-05-22 评审新增;**2026-05-22 第三轮交叉核对再订正**)

> **第三轮交叉核对订正(2026-05-22 跨仓 publisher subagent 实证)**:第二轮订正指出"gateway 仓 0 production caller,跨仓 publisher 仓写 `gw:platform:config` 真受影响"。**第三轮跨仓核对发现 publisher 仓也是 0 caller** —— publisher 仓直接用 outbox `OpSet`(`internal/publisher/impl.go:757-760` `PublishPlatformConfig` 走 `commitWithRevision` + outbox row),**根本没有 `MutationWriter.Set` ttlSeconds 参数管道**。
>
> **当前定性应调整为"接口签名先行的预防性 bug"** —— `goRedisPublisherAdapter.Set` 接口签名收了 `ttlSeconds` 但实现忽略,**当前没有任何 production caller 真正传非零值进来**。修复仍然必须做(否则未来加 TTL 时静默失败),但不应描述为"production bug",而是**接口实现兑现签名承诺的预防性修复**。
>
> 早期版本另一处事实错误已订正:把 `gw:revoked_keys` / `gw:ip_blocklist` 当成 String 类 key,实际它们是 Redis Set(SADD/SREM),不走 `Set` 路径。
>
> 修复仍需与 `internal/infra/redis_impl.go:229-237` `GoRedisClient.Set` 语义对齐(`ttlSeconds <= 0 → 无 TTL` / `> 0 → time.Duration(秒)`),不引入新的"0 = 显式永不过期"语义。

#### 当前问题

`internal/configsync/publisher.go:164-166` `goRedisPublisherAdapter.Set` 实现:

```go
func (a goRedisPublisherAdapter) Set(ctx context.Context, key string, value string, ttlSeconds int) error {
    return a.client.Set(ctx, key, value, 0).Err()  // ← 第 4 参数硬编码 0,完全忽略 ttlSeconds
}
```

接口签名收 `ttlSeconds int`,但实现**完全忽略**这个参数,直接传 `0` 给 go-redis 的 `Set`(`expiration = 0` 表示永不过期)。

**当前实际影响范围**(第二轮评审 grep 实证):

- gateway 仓内 `MutationWriter.Set` 唯一使用点是 `admindebug/handlers_providers.go:152`,但它**只调 `w.HSet` 不调 `w.Set`**;**`goRedisPublisherAdapter.Set` 在 gateway 仓 production code 路径里 0 caller**
- 跨仓 publisher 仓负责写 `gw:platform:config`(`redis_keys.go:56` KeyPlatformConfig)等 String 类 key,通过 `MutationWriter.Set` 路径——这些 caller 才会真正受影响
- `gw:revoked_keys`(`redis_keys.go:63`)和 `gw:ip_blocklist`(`:68`)注释明确写"Set"——是 **Redis Set 数据结构**,不是 String;它们走 SADD/SREM,**不经过 `MutationWriter.Set`**;而且 `MutationWriter` 接口当前根本没声明 SADD/SREM 方法(只有 HSet/HDel/Set/Incr/Publish)

**结论**:这是**接口签名先行**的 bug(`Set` 已声明 `ttlSeconds` 参数但实现没用上),production 风险**当前不在 gateway 仓**,而是跨仓 publisher 仓里的 `gw:platform:config` 写入。

#### 风险

> **2026-05-22 第四轮订正(框架性修正)**:本节早期版本把 P0-9 定性为"TTL 纪律违反",错误地把 memory `feedback_redis_ttl_required`(只约束**网关自己写的运行时状态**)套用到 publisher 写控制面真值的场景。**控制面真值 key(`gw:model_catalog` / `gw:platform:config` 等)绝对不能带 TTL** —— 网关唯一数据源就是这些 key,加 TTL 后 publisher 短暂不写就让全机房失明。本节真实风险只剩接口签名兑现一项:

- **接口签名先行 bug**:`Set` 接口声明 `ttlSeconds int` 但实现忽略,签名承诺与实现不一致 —— 当前两仓都 0 caller,但未来若 publisher 有**非配置类**写入需要 TTL(如 publisher 写自身 ban list / feature flag 等过渡型 key)就会撞 silent drop
- **不是 TTL 纪律违反**:publisher 写控制面 `gw:*` 配置类 key 本来就不该有 TTL,所以"老 publisher 写的 key 永远不过期"是**正常设计**而非问题。"幽灵 key"清理应靠 publisher 显式 DEL / SREM,不靠 TTL 自动到期

#### 决策依据

**为什么 0 值语义跟 `infra/redis_impl.go:229-237` 对齐**:

- 现有 `GoRedisClient.Set` 已经按"`ttlSeconds <= 0` 视为无 TTL / `> 0` → 那么多秒"实现;Go 惯例"0 是 zero value,通常表示'用默认'或'未设置'"
- 如果 `publisher.go:Set` 引入"0 = 显式永不过期,目前无合法用例"的反向语义,会**跟 infra 层语义打架**,跨仓 caller 反序列化时需要记两套规则
- 正确修复是让 `publisher.go:Set` 跟 `infra.Set` 语义完全一致,**而不是引入新语义**

#### 解决方案

**Phase 0 hard bug fix**:

让 `publisher.go:164-166` 跟 `infra/redis_impl.go:229-237` 语义对齐:

```go
func (a goRedisPublisherAdapter) Set(ctx context.Context, key string, value string, ttlSeconds int) error {
    ttl := time.Duration(0)  // 0 = 无 TTL(永不过期),与 infra.GoRedisClient.Set:232 一致
    if ttlSeconds > 0 {
        ttl = time.Duration(ttlSeconds) * time.Second
    }
    return a.client.Set(ctx, key, value, ttl).Err()
}
```

这样修复后:

- 跨仓 caller 现有"传 `ttlSeconds = 0` → 永不过期"行为不变(向后兼容)
- 跨仓 caller 传 `ttlSeconds > 0` → 实际生效(修真 bug)
- 跟 infra 层 `GoRedisClient.Set` 完全一致

**Phase 0 配套测试**:

- 添加 `internal/configsync/publisher_test.go::TestPublisherAdapterSet_RespectsTTLSeconds`(用 miniredis 验证 ttlSeconds > 0 时 key 真过期;ttlSeconds = 0 时永不过期,跟 infra 一致)
- 跨仓 publisher 仓审计:grep 所有 `MutationWriter.Set` caller 传的 `ttlSeconds` 值;`gw:platform:config` 写入应配 publisher 写入频率 × 3 的 TTL(典型 5 分钟 × 3 = 15 分钟)

**Phase 1 治理(独立于 Phase 0 hard fix)**:

- 添加 CI lint:禁止 `internal/configsync/publisher` 包**外**直接调 `redis.UniversalClient.Set` 写 `gw:*` 前缀;统一走 `MutationWriter.Set` 收口(对应 P0-4 "禁止旁路写")
- `MutationWriter.Set` 接口注释明确:"`ttlSeconds = 0` 表示无 TTL(无 expiration);`> 0` 表示该秒数后过期。语义对齐 `internal/infra/redis_impl.go::GoRedisClient.Set`"

#### 预期落地产物

- `internal/configsync/publisher.go` `Set` 实现修正(~5 行;跟 infra 对齐)
- `internal/configsync/publisher_test.go` 新增 TTL 单测(~30 行,miniredis-based)
- 跨仓 publisher 仓 `gw:platform:config` 写入加 TTL(跨仓 ack;预估 1-2 人日跨仓协同)
- `MutationWriter.Set` 接口注释更新

#### 工时重估(第二轮评审修正)

- **gateway 仓侧修复**:0.5 人日(代码 + 单测)
- **跨仓 publisher 仓配套**:1-1.5 人日(caller 审计 + 真值 TTL 决策 + publisher 仓 PR)
- **跨仓 ack 等待**:realistic 1-2 个工作日(取决于 publisher 仓 reviewer 排程)
- **总计**:**1.5-2 个工作日 + 跨仓 publisher 仓配合**(原 0.5 天估算严重低估,因为这是跨仓 bug,gateway 仓单独修了也没用 production 价值)

#### 评审结论建议

- **必须做**(接口签名先行的预防性 bug,`infra.Set` 已示范正确语义,修复成本低 0.5 人日)
- **当前两仓 0 production caller**(gateway 仓 `MutationWriter.Set` 0 调用 + publisher 仓 outbox `OpSet` 无 TTL 参数管道),所以**不阻塞 Phase 0 启动也无产线损失** —— 但实现一旦修了,未来加 TTL 时不会再撞这个签名先行 bug
- **0 值语义不引入新约定**,跟 `infra/redis_impl.go:229-237` 完全对齐

---

## 4. 建议的落地顺序

> **2026-05-22 评审吸收后调整**:Phase 1 全部产物是"写文档",会推迟实际兜底(`publisher.go:164` TTL bug + `KeyPoolEntry.Revision` 漏字段)。新增 Phase 0 优先修真 bug,然后 Phase 1 精简(不再写新 schema-evolution-governance.md,引用 master §13.3 + audit §4 即可)。

### Phase 0:先修 production 实证 bug(2026-05-22 评审新增;第二轮订正后工时 1.5-2 天 + 跨仓配合)

本阶段不写文档,直接修 hard bug:

1. **P0-9 publisher Set adapter 补 TTL**:`internal/configsync/publisher.go:164-166` 当前忽略 `ttlSeconds` 参数。gateway 仓 0 production caller(`MutationWriter.Set` 在 gateway 仓 unused),修复**主要为跨仓 publisher 仓 `gw:platform:config` 写入服务**。修复跟 `infra/redis_impl.go:229-237` 语义对齐 + miniredis 单测 + 跨仓 publisher 仓 caller 审计
2. `KeyPoolEntry.Revision` 字段补齐(从 `schema-evolution-audit P1-4` 拉过来,5-10 行 schema)

**目标**:

- 在治理 doc 立起来之前,先把 production 真 bug 修了,避免治理工作期间继续累积残留

### Phase 1:精简版治理 + 真值源补齐(评审吸收后,1 天)

本阶段也不要求先改大量代码,但**产物比原版减半**(三份重复 doc dedup 后只剩 index page + 矩阵):

1. **配置契约 index page**(P0-1 降级):跨链 `publisher-interface-spec` + `gateway-redis-keys-reference` + `schema-evolution-audit`,不再写新主表
2. **配置域 schema 演化 5 行等价矩阵**(P0-2 拆解后):事件域 reference `master §13.3`,本 doc 只补配置域 5 行
3. **`publisher-gateway-rollout-matrix`**(P0-6 真 P0):以 PR-22AN `ProviderInfo.UnmarshalJSON` + `KeyMeta.UnmarshalJSON` 作为已通过实证案例做底
4. **P0-4 lint/CI 硬约束**:禁止 `configsync/publisher` 包外直接调 `redis.HSet/SET` 写 `gw:*` 前缀
5. 把上述 4 项接入发布 checklist

**目标**:

- 以后任何跨仓配置变更，先判断它属于哪一类，再决定发布方式
- 不再允许“代码先改了，文档之后再补”

### Phase 2：把关键兼容保障升级为门禁

1. publisher-output -> gateway-reader 契约测试
2. notify type / reload completeness 契约测试
3. revision invariant 测试
4. mixed-version rollout 测试

**目标**:

- 把“历史上踩过的坑”变成自动化门禁
- 让 reviewer 不必每次靠记忆回忆过去的事故

### Phase 3：把上线和回滚可证明化

1. 节点级 revision 可观测面
2. batch -> revision -> node apply 的关联能力
3. rollout / rollback runbook

**目标**:

- 发布从“感觉应该好了”变成“系统证明已经好了”

---

## 5. 对评审的建议结论

本次评审建议明确以下结论：

### 5.1 可以继续做的事

- 可以继续推进 event 重构
- 可以继续推进 raw body event / raw response body 的独立上报方案
- 可以继续新增配置域或扩展现有配置域
- 可以继续推进 publisher 和 gateway 的协议增强

### 5.2 但必须先补齐的制度项(2026-05-22 评审吸收后调整)

- 任何新的跨仓配置变更,在没有**配置契约 index 页**(P0-1 降级版)前,不应继续扩散
- 任何新的 schema 演化,**事件域 reference master §13.3**,配置域参照本 doc §1.bis.4 + `schema-evolution-audit §4`
- 任何新的 notify type / reload path,在没有契约测试前,不应直接进生产
- **P0-9 publisher Set 路径 TTL bug 必须在 Phase 0 优先修复**(production 实证 bug,不是治理改进项)

### 5.3 推荐的评审通过条件(2026-05-22 评审吸收后)

建议把下面项目作为"评审通过但落地前必须补齐"的 blocker:

**Phase 0(real-bug fix,~1.5-2 工作日 + 跨仓 publisher 仓配合)**:
1. **P0-9 `publisher.go:164` TTL bug 修复 + miniredis 单测 + 跨仓 publisher 仓 caller 审计**(必须先做;gateway 仓单独修无 production 价值,需 publisher 仓配 `gw:platform:config` 写入 TTL)
2. `KeyPoolEntry.Revision` 字段补齐(从 `schema-evolution-audit P1-4` 拉过来)

**Phase 1(治理,~1 天)**:
3. `publisher-gateway-config-contract-index`(P0-1 降级:跨链 `publisher-interface-spec` + `gateway-redis-keys-reference` + `schema-evolution-audit`,不写新主表)
4. 配置域 schema 演化 5 行等价矩阵(P0-2 拆解:事件域 reference master §13.3,本 doc 只补配置域)
5. `publisher-gateway-rollout-matrix`(P0-6,真 P0,无替代)
6. P0-4 lint/CI 硬约束(禁止 `configsync/publisher` 包外直接写 `gw:*` 前缀)

**Phase 2(契约测试 + 可观测)**:
7. `publisher-output -> gateway-reader` 契约测试矩阵(用 `TestConfigPublisher_FourDomainsHitCorrectRevisionKeys` 风格做底座)
8. P0-8 节点 × domain × revision 可观测端点(砍掉 caller_service 维度)

---

## 6. 一句话结论(2026-05-22 评审吸收后)

当前双仓体系的主要问题,**不是没有 outbox、没有 revision、没有热更新**;真正的问题分两层:

1. **production 实证 bug 层**:`publisher.go:164` `Set` adapter 忽略 `ttlSeconds` 参数 — Phase 0 必修的接口签名先行 bug(P0-9,2026-05-22 评审新增 + 第二轮评审订正影响范围)
2. **治理层**:已有能力还没有被收敛成统一契约 / 统一演化制度 / 统一发布顺序 / 统一证明闭环

**评审吸收后的下一步最优先做的**:

1. 先修 P0-9(TTL bug,gateway 仓 0.5 天 + 跨仓 publisher 仓配合 1-1.5 天 + ack 等待;总计 1.5-2 工作日)
2. 然后把治理层 Phase 1 4 项 blocker 立起来(1 天,产物全部是文档 + lint/CI 硬约束,不需要大改代码)
3. 然后 Phase 2 契约测试 + 节点可观测端点

只要这两层补齐,后面的 gateway 重构、event 重构、raw body event 消费端开发和跨仓配置演化,都会明显更稳、更容易发、更容易回滚。

**关键认知调整**:本 doc 评审吸收前定的 8 个 P0,最终应收口为 **P0-2 / P0-3 / P0-4 / P0-6 / P0-8** 再加新增 **P0-9**;其中 **P0-1 / P0-5 / P0-7 降为 P1**。另外 **P0-2 并未取消**,而是明确收口为“只补配置域 schema 演化规则,事件域一律引用 `master event-system-master-design.md §13.3`”。因此本 doc 的职责是 cross-ref 现有真值源、补配置域缺口、消除重复权威,而不是再造第二份 master 文档。
