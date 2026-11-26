# docs 过期/无用文档审计

日期: 2026-05-28  
范围: `tokenplatform-gateway/docs` 为主,同时参考 `tokenplatform-publisher` 与 `tokenplatform-control-server` 当前代码。  
结论类型: 不是按文件创建时间一刀切,而是按文档里的契约是否仍与当前代码一致来判断。

---

## 1. 当前代码事实基线

这次判断以以下代码事实为准。

### 1.1 Provider / publisher wire schema

当前 authoritative publisher schema 在:

- `tokenplatform-publisher/internal/types/dataplane.go`
- gateway 读侧在 `internal/configsync/types.go`
- control-server HTTP client 读写面在 `tokenplatform-control-server/pkg/publisherclient/types.go`

关键事实:

1. `ProviderInfo` 当前 canonical 字段是 `api_types []string`,不是旧的 `api_type string`。
2. `ProviderInfo.AuthType` 已从 gateway / publisher canonical schema 删除;auth header 由 gateway `providerprofile` 根据 `api_type` 推导。
3. `RouteEntry.Adapter` 已删除;adapter bundle 由 provider `api_type` / providerprofile 决定。
4. `RouteEntry.Tags` 已从 publisher wire 删除;保留的是 `ComplianceTags` / `CompliancePolicy`。
5. `KeyMeta.SSEConcurrency` 已删除;gateway 没消费这个字段。
6. `PlatformConfig.DefaultMarkup` / `ModelLimits` / `ExposeActualModelHeader` 已删除或被新字段替代;gateway 不做价格 markup,模型限制走 `EffectivePolicy` / `ProviderBudgetPolicies` / `RetryBudget` 等。
7. strategy canonical 名当前是 `priority` / `weight` / `latency` / `least_busy` 等;旧 `fixed_priority` / `weighted_capacity` / `default_strategy` 已不是当前 publisher-gateway contract 的主线。

### 1.2 事件体系

当前事件体系在:

- `internal/model/request_events.go`
- `internal/model/events.go`
- `internal/observe/emitter.go`
- `internal/observe/kafka_emitter.go`
- `internal/observe/terminal_emit.go`

关键事实:

1. `ErrorEvent` / `ProcessEvent` 已退役。
2. 失败详情进 `RequestEvent.Error`。
3. 过程决策进 `RequestEvent.Decision.Steps` / `RequestEvent.Decision.Attempts`。
4. 平台级运行事实进 `OpsEvent`。
5. 原始请求/响应体是独立 `RawBodyEvent`。
6. Kafka / Redis Streams 当前主题维度是 Usage / Request / Ops / RawBody,不是 Error / Process。

### 1.3 当前 gateway 支持的 providerprofile api_type

当前 `internal/providerprofile` 注册的 api_type 包括:

- `openai`
- `openai_responses`
- `anthropic`
- `gemini`
- `glm`
- `glm_coding`
- `zhipu` alias -> `glm`
- `doubao`
- `azure`
- `cohere_v2`

所以文档如果仍写“当前仅 6 个 api_type,Azure / Doubao 未来才启用”,就是过期。

---

## 2. 建议直接归档/标记 Historical 的文档

这些文档和当前代码契约冲突较多,新人继续按它们操作会误导。建议移到 `docs/archive/` 或在文件头加 `状态: Historical / 已过期,不要作为当前实现依据`。

| 文档 | 建议 | 过期原因 |
| --- | --- | --- |
| `docs/2026-05-13-publisher-api-reference.md` | 归档 | 大量旧 publisher API:provider 仍是 `api_type` + `auth_type`;RouteEntry 仍有 `adapter` / `tags`;KeyPool 仍是 `strategy + keys` 而非 `meta + entries`;策略仍写 `fixed_priority` / `weighted_capacity`;KeyMeta 仍有 `sse_concurrency`;guardrail 仍写 `max_max_tokens`。这些均与当前 publisher/gateway schema 冲突。当前应参考 `tokenplatform-publisher/docs/publisher-api-reference.md`,但那份也有小问题见 §4。 |
| `docs/2026-05-13-publisher-interface-spec.md` | 归档 | 与上面同源,包含旧 `auth_type`、旧 strategy、旧事件、旧 platform 字段;已经不是当前 publisher HTTP/write contract。 |
| `docs/2026-05-14-control-server-integration-guide.md` | 归档 | 仍把 `ErrorEvent` 作为终结事件;ProviderInfo 仍写 `auth_type`;KeyPool 仍有 `account_id/model_id/strategy=weighted_capacity`;Platform/Route 仍用 `default_strategy`;与当前 `api_types` / `provider_strategy` / `priority|weight` 不一致。 |
| `docs/2026-05-15-gateway-redis-keys-reference.md` | 归档或重写 | Redis key 参考本应是权威文档,但现在含旧字段:RouteEntry.`adapter`/`tags`;ProviderInfo.`api_type`/`auth_type`;KeyPoolMeta.`fixed_priority|weighted_capacity`;Platform.`default_keypool_strategy`/`default_markup`。这些会直接误导排障和写 Redis 数据。 |
| `docs/tmpconfig字段到DB_Redis_Gateway映射_2026-05-06.md` | 归档 | 早期 tmpconfig 映射,含 `auth_type`、route adapter、旧 strategy、旧 platform 字段。当前 control-server/publisher 已经过多轮重构,不适合作为实现依据。 |
| `docs/网关数据分层与三侧梳理_2026-05-06.md` | 归档 | 早期三侧数据文档,仍引用旧事件与旧 platform 字段。当前数据契约已迁移到 runtime snapshot + publisher V2 schema。 |
| `docs/网关数据合同总表_2026-05-05.md` | 归档 | 日期早且描述的是旧数据合同;当前代码已经有 schema_version/revision、api_types、多事件退役、outbox 等变化。 |
| `docs/控制面Redis写入顺序与发布协议_2026-05-05.md` | 归档 | 当前 publisher 服务采用 PG outbox + worker 写 Redis,不是早期直接写 Redis 的控制面协议。 |
| `docs/网关与控制面Kafka事件链路连通性分析_2026-05-07.md` | 归档 | 仍围绕旧事件链路;当前 Kafka 事件种类和 outbox fallback 都已变化。 |
| `docs/技术架构总览_2026-05-09.md` | 归档 | 总览类文档如果保留会被新人优先读,但其中事件和数据契约已明显旧。建议用 `docs/2026-05-28-gateway-newcomer-handover.md` 替代。 |
| `docs/网关开发入口README_2026-05-08.md` | 替换/归档 | 作为新人入口已经落后;建议改指向 `docs/2026-05-28-gateway-newcomer-handover.md`、主链路、连接池、新 binding 设计。 |
| `docs/文档索引_2026-05-08.md` | 重写 | 旧索引会把新人导向大量过期文档;应重做成“当前有效/历史归档/设计参考”三类索引。 |

---

## 3. 事件体系相关:大多已过期或只能作为历史设计

这些文档的主问题是仍围绕 `ErrorEvent` / `ProcessEvent` / `gateway.error_events` / `gateway.process_events` 讨论。当前代码已明确退役这两类事件。

| 文档 | 建议 | 过期原因 |
| --- | --- | --- |
| `docs/2026-05-13-usage-event-v2-redesign.md` | 归档 | 文档开头描述 UsageEvent/ErrorEvent/OpsEvent 发射缺口,但当前 `terminal_emit.go` 已改为 RequestEvent + 条件 UsageEvent;ErrorEvent 不再是当前工作项。 |
| `docs/2026-05-14-event-schema-for-billing.md` | 归档 | billing 事件 schema 已被后续 Usage/Request/Ops/RawBody 体系替代。 |
| `docs/2026-05-22-event-system-master-design.md` | 保留为历史设计,但不要作为当前实现说明 | 含大量 ErrorEvent / ProcessEvent 退役过程讨论。若保留,文件头应标“历史设计,当前实现见 model/request_events.go + observe/emitter.go”。 |
| `docs/2026-05-22-event-system-master-design-review-notes.md` | 归档 | 评审过程文档,不是当前契约。 |
| `docs/2026-05-24-event-system-walkthrough.md` | 重写或归档 | walkthrough 里大量旧事件内容;当前新人更应该看 RequestEvent/UsageEvent/OpsEvent/RawBodyEvent 现状。 |
| `docs/2026-05-24-event-system-summary.md` | 重写或归档 | summary 如果作为现状文档存在风险,需要改成当前事件四件套。 |
| `docs/2026-05-24-event-field-audit.md` | 归档 | 字段审计历史,含大量 retired event 语境;不应作为当前字段字典。 |
| `docs/关键文档/gateway-event-schema.md` | 重写 | 路径名像权威文档,但仍含 retired event;应更新为当前 JSON schema:Usage/Request/Ops/RawBody。 |
| `docs/billing-usage-event-schema-2026-05-21.md` 和 `docs/关键文档/billing-usage-event-schema-2026-05-21.md` | 二选一重写,另一个删 | 重复且时间点早;含旧 api_type/事件描述。建议只保留一份当前 billing usage schema。 |
| `docs/event-schema-evolution.md` | 归档 | schema 演进历史可保留,但不是当前 schema。 |
| `docs/网关企业级标准_数据体系与代码差距分析_2026-05-13.md` | 归档 | 命中大量 ErrorEvent/ProcessEvent 旧描述;作为差距分析已过时。 |

---

## 4. publisher / control-server 相关文档

### 4.1 gateway repo 内的 publisher 文档

| 文档 | 建议 | 原因 |
| --- | --- | --- |
| `docs/2026-05-13-publisher-api-reference.md` | 删除或迁移为 archive | 与当前 `tokenplatform-publisher/docs/publisher-api-reference.md` 重复且明显旧。继续留在 gateway repo 顶层会误导调用方看错 API。 |
| `docs/2026-05-13-publisher-interface-spec.md` | 删除或 archive | publisher repo 已有 `docs/interface-spec.md` 作为入口。gateway repo 不应继续维护旧副本。 |
| `docs/2026-05-22-publisher-batch-status-endpoint-spec.md` | 保留待核实 | 需对照 publisher `/admin/api/v1/batches`/outbox API;不在本轮确认删除。 |
| `docs/2026-05-22-publisher-worker-logging-spec.md` | 保留为实现参考或迁到 publisher repo | 内容属于 publisher 服务,不应长期放 gateway repo 作权威。 |
| `docs/2026-05-22-publisher-schema-version-fill-spec.md` | 保留历史/迁 publisher | schema_version/revision 当前仍存在,但权威应在 publisher repo 和 cross-repo tests。 |
| `docs/2026-05-22-publisher-gateway-upgrade-compatibility-review.md` | archive | 升级评审历史,不适合作当前契约。 |
| `docs/2026-05-22-publisher-gateway-deployment-checklist.md` / `.xlsx` | 保留或迁 release repo | checklist 可有用,但字段契约可能旧;使用前要按当前 api_types/outbox/事件更新。 |

### 4.2 publisher repo 自己的文档也有过期点

这些不在 gateway repo,但由于用户要求结合 publisher 代码,也列出来。

| 文档 | 问题 | 建议 |
| --- | --- | --- |
| `/mnt/d/github/tokenplatform-publisher/docs/publisher-api-reference.md` | §6.1.1 写“当前网关支持 6 个 api_type,Azure/Doubao 未来才启用”,但 gateway `providerprofile` 当前已注册 `azure`、`doubao`、`cohere_v2`、`zhipu` alias 等;同一文档后面又举 `doubao`/`azure` 例子,自相矛盾。 | 更新 api_type 表为当前 `validateProviderInfo` 错误提示里的列表:openai/anthropic/gemini/glm/glm_coding/doubao/azure/zhipu/cohere_v2/openai_responses。 |
| `/mnt/d/github/tokenplatform-publisher/docs/2026-05-16-api-field-ambiguity-audit.md` | 审计对象是旧字段歧义,仍讨论 `auth_type`、Code 驱动 adapter、RouteEntry.adapter 等。 | 标 Historical,不要作为当前 API 说明。 |
| `/mnt/d/github/tokenplatform-publisher/docs/provider的apitype.md` | 只列入口 `EndpointApiType`,不是 providerprofile 支持的完整 api_type;缺 `azure`/`doubao`/`cohere_v2`/`zhipu` alias。 | 改名为 `endpoint-api-type.md`,或补充“这不是 provider api_types 合法值表”。 |

### 4.3 control-server docs / types 的注意点

control-server 代码里仍有两套类型:

- `internal/dataplane/types.go` 仍有一些旧字段,例如 `AuthType`、`Adapter`、`DefaultMarkup`、`ModelLimits`、`ExposeActualModelHeader`、`SSEConcurrency`。
- `pkg/publisherclient/types.go` 较新,但 `ProviderInfo` 仍保留 legacy `ApiType` / `AuthType` 兼容字段。

这说明 control-server 侧有兼容层/历史字段未清干净。因此 docs 如果引用 control-server `internal/dataplane` 的旧字段,不能自动认为它是当前 gateway contract。当前 gateway/publisher canonical contract 应以 `tokenplatform-publisher/internal/types/dataplane.go` + gateway `internal/configsync/types.go` 为准。

---

## 5. Provider / adapter / api_type 相关过期文档

| 文档 | 建议 | 原因 |
| --- | --- | --- |
| `docs/2026-05-19-multi-protocol-single-provider-design.md` | archive | 这是 PR-22AN 早期设计,里面仍有 `ApiType string + ApiTypes []ApiTypeBinding`、`ResolvedBundleKey`、`ResolvedAuthType` 等未按当前实现命名落地的内容。当前现状是 `ProviderInfo.ApiTypes []string` + `AttemptPlan.ResolvedApiType/ResolvedBaseURL/ResponsesMode`;后续方向看 `2026-05-27-binding-based-routing-redesign.md`。 |
| `docs/2026-05-26-endpoint-api-type-direct-mapping.md` | 保留为历史背景 | 它描述了当前 `EndpointApiType` 与 `provider.ApiTypes[]` 集合匹配/fallback 的问题,仍有背景价值;但应在头部标“已被 binding redesign 接续”。 |
| `docs/2026-05-17-adapter-architecture-refactor.md` | 保留为历史设计 | adapter registry 已多轮演进,当前应以 `upstream/adapter.go`、`providerprofile`、新 handover 文档为准。 |
| `docs/ADAPTER_MIGRATION.md` | 需复核后归档 | 如果仍指导 `RegisterRequest(providerID)` 或 route adapter override,就过期;生产路径现在应走 protocol bundle + providerprofile。 |
| `docs/协议_Provider_Adapter_对照表_2026-05-08.md` | 重写或归档 | 老对照表通常按 provider code/adapter 文件列;当前是 api_type -> providerprofile -> bundle。 |
| `docs/新增Provider接入模板_2026-05-08.md` | 重写 | 接入模板若还要求填 `auth_type` / route `adapter`,会误导;当前应要求 `api_types` + base_url + keypool + providerprofile 是否已有。 |
| `docs/关键文档/网关协议与厂商适配总览.md` | 重写 | 命中旧 `api_type`/`auth_type`;且缺当前 cohere_v2/azure/doubao 等 providerprofile 状态。 |
| `docs/关键文档/provider协议.md` | 重写 | provider 协议说明如果还以 `auth_type` 为 wire 字段则过期。 |
| `docs/首发排障日志Checklist_2026-05-08.md` | 局部重写 | 仍提示 route `adapter_override`;当前 `AdapterOverride` 已删除。 |
| `docs/故障类型排障手册_2026-05-08.md` | 局部重写 | 旧 adapter 选择排障方式不再准确,需要换成 `ResolvedApiType` / providerprofile / bundle。 |
| `docs/核心日志字段字典_2026-05-08.md` / `docs/日志与事件字段对照表_2026-05-08.md` | 重写 | 日志/事件字段已经转到 RequestEvent decision steps/attempts;旧 adapter/event 字段容易误导。 |

---

## 6. 配额/金额/Policy 早期设计文档

这类文档很多是 2026-05-06~05-11 的早期方案,其中部分业务概念仍有参考价值,但不能作为当前 gateway 实现说明。

| 文档 | 建议 | 原因 |
| --- | --- | --- |
| `docs/2026-05-09-gateway-billing-master.md` | archive | 仍含 typed `TenantID`/`WorkspaceID`/`AppID`、早期金额/tenant 钱包模型、旧 Redis key。当前 gateway 原则是 ScopeAttrs + token/usage facts;价格/markup 不在 gateway。 |
| `docs/2026-05-12-gateway-amount-enforcement-three-dimensional-design.md` | archive | 金额 enforcement 早期三维设计;当前代码已走 allowance/resource bindings/key balance 等多轮变更。 |
| `docs/2026-05-12-gateway-control-plane-contract.md` | 重写或 archive | 仍命中旧事件/控制面字段;但“控制面契约”这个标题很像权威,风险高。 |
| `docs/key_spend_runtime_state对接契约_2026-05-09.md` | 复核后保留/更新 | key_spend_state 仍存在,但需对照当前 gateway/model 和 control-server billing writer。 |
| `docs/统一Policy*.md` 系列 | archive 或合并成一份当前版 | 大量设计过程文档,部分还提 SSEConcurrency/旧字段;新人读会混乱。 |
| `docs/配额*.md` 系列 | archive 或合并 | 多轮早期设计,当前实现应以 `EffectivePolicy`、`ResourceBindings`、`AllowanceBindings`、settlement 代码为准。 |
| `docs/金额runtime修复链路落地_2026-05-11_*` 系列 | archive | 多轮落地进展记录,不适合作当前设计入口。 |
| `docs/金额闭环落地进展_2026-05-11_第二轮.md` | archive | 进展记录,含旧 workspace/tenant 语境。 |

---

## 7. 测试/审计/进展类文档:建议批量归档

这些文档不是“错”,但它们是某一天的审计快照/执行计划。新人交接不应把它们当现状。

| 文档 | 建议 | 原因 |
| --- | --- | --- |
| `docs/2026-05-19-test-audit-findings.md` | archive | 一次性审计快照。 |
| `docs/2026-05-21-e2e-audit.md` | archive | 一次性审计快照。 |
| `docs/2026-05-24-gateway-test-coverage-audit.md` | archive | 测试覆盖快照,可能已变化。 |
| `docs/2026-05-24-test-coverage-gap-audit.md` | archive | 同上。 |
| `docs/2026-05-24-test-quality-audit-fake-tests.md` | archive | 同上。 |
| `docs/网关当前测试覆盖与缺口矩阵.md` | archive/重写 | 标题像现状,但未必随代码更新。 |
| `docs/网关整体测试方案.md` | 保留但更新 | 可作为测试原则,但需要去掉旧字段/旧事件。 |
| `docs/网关必须覆盖测试矩阵.md` | 保留但更新 | 如果仍列旧 ErrorEvent/adapter override,需要更新。 |
| `docs/2026-05-22-gateway-probe-report.md` | archive | probe 报告是历史运行结果,不是现状文档。 |
| `docs/2026-05-22-gateway-probe-state.md` | archive | 同上。 |
| `docs/2026-05-22-gateway-probe-summary.md` | archive | 同上。 |
| `docs/2026-05-24-gateway-deep-review.md` | archive | 评审快照,不是当前权威。 |
| `docs/review-1.md` | archive/delete | 临时评审文件。 |

---

## 8. 明显可删的生成/临时/二进制类文件

这些不应长期放在 `docs/` 顶层。

| 文件 | 建议 | 原因 |
| --- | --- | --- |
| `docs/long_text_2026-05-25-09-31-22.txt` | 删除或移临时目录 | 临时文本,不是文档。 |
| `docs/long_text_24f28396-0785-4781-96a9-43cb63eed587.txt` | 删除或移临时目录 | 临时文本。 |
| `docs/token-platform-bug-report-20260523.zip` | 移 artifact 存储 | zip 二进制不适合 docs。 |
| `docs/task-definition.json` | 移 deploy 目录 | 部署产物/样例不应混在 docs 顶层。 |
| `docs/seed_redis.py` | 移 scripts | 脚本不应放 docs。 |
| `docs/gen_comparison.py` / `docs/update_comparison.py` / `docs/update_comparison_v2.py` / `docs/gen_forwarding_comparison_xlsx.py` | 移 scripts 或删除 | 生成脚本/一次性脚本。 |
| `docs/*.xlsx` | 移 artifacts 或保留少量发布清单 | 二进制表格无法 review diff;建议转 markdown/csv 或归档。 |
| `docs/*.drawio` / `docs/*.png` | 保留到 `docs/assets/` | 图可以保留,但不应和权威文本混在顶层。 |

---

## 9. 建议保留作为当前入口的文档

这些是最近按当前代码重新梳理的,建议作为新人入口/当前实现说明。

| 文档 | 作用 |
| --- | --- |
| `docs/2026-05-28-gateway-newcomer-handover.md` | 新人交接总览,从大到小。 |
| `docs/2026-05-28-gateway-request-main-flow.md` | 请求主链路。 |
| `docs/2026-05-28-gateway-connection-pools-and-dependency-lifecycle.md` | Redis/Kafka/DB/上游 HTTP 连接池和生命周期。 |
| `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md` | hot-path snapshot / 数据生命周期设计。 |
| `docs/2026-05-27-binding-based-routing-redesign.md` | provider 多协议和 ApiTypes fallback 的下一步目标设计。 |
| `docs/2026-05-28-quota-settlement-code-vs-design-gap.md` | 如果是最近按代码核对的 gap 文档,可保留。 |
| `docs/known-issues-2026-05-26.md` | 如果仍维护,可作为已知问题入口。 |

---

## 10. 建议的整理动作

1. 新建 `docs/archive/`。
2. 把 §2/§3/§6/§7 的历史文档批量移入 archive。
3. 顶层只保留“当前实现入口文档 + 少量仍维护的设计文档”。
4. 重写 `README.md` 的开发阅读入口,指向:
   - `2026-05-28-gateway-newcomer-handover.md`
   - `2026-05-28-gateway-request-main-flow.md`
   - `2026-05-28-gateway-connection-pools-and-dependency-lifecycle.md`
   - `2026-05-27-binding-based-routing-redesign.md`
5. 给历史文档加统一头:

```md
> 状态: Historical / 已过期。本文仅保留设计演进背景,不要作为当前 gateway/publisher 实现依据。
> 当前实现请看: ...
```

6. 在 CI 或脚本里加一个轻量 docs lint,至少扫描这些已删除/退役词出现在非 archive 文档时报警:
   - `ErrorEvent`, `ProcessEvent`
   - ``api_type`` singular 作为 ProviderInfo canonical 字段
   - ``auth_type`` 作为 ProviderInfo wire 字段
   - `RouteEntry.adapter`, `adapter_override`
   - `fixed_priority`, `weighted_capacity`
   - `sse_concurrency`, `SSEConcurrency`
   - `default_markup`, `model_limits`, `ExposeActualModelHeader`
