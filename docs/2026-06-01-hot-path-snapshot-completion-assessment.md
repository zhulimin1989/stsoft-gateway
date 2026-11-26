# Hot-Path Snapshot 改造完成度与代码质量评估

- 评估日期: 2026-06-01
- 评估范围: `saas/tokenplatform-gateway` 为主，补充 `saas/tokenplatform-control-server`、`saas/tokenplatform-control-frontend`、`saas/tokenplatform-publisher`、`saas/tokenplatform-rawbody-consumer`
- 评估依据:
  - 设计目标: `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md`
  - 实施自述: `docs/2026-05-29-hot-path-snapshot-implementation-qa.md`
  - 差距复核: `docs/2026-05-29-hot-path-snapshot-phase3-phase4-gap-review.md`
  - Git 时间窗: 2026-05-29 00:00 至 2026-06-01 23:59:59

## 1. 执行结论

本轮代码已经明显完成了 hot-path snapshot 路线中的 **Phase 1 ~ Phase 4.5 的一部分核心改造**，尤其是:

- `ProviderRegistry TTL=0`
- periodic refresh 的 revision-first safe mode
- `ModelCatalog` atomic snapshot
- `KeyPool` atomic snapshot
- 在途流指标与 drain escape hatch

但它距离 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md` 中定义的 **完整目标态** 仍有明显距离，尤其缺失:

- request-level `RuntimeSnapshot`
- `snapshot_revisions` / `snapshot_epoch` / `active_epoch`
- last-good snapshot 失败闭环
- snapshot resident / SSE holding 指标
- binding/spec 预编译索引
- 设计文档 `7.4.4` 规定的完整质量门禁

本次评估给出 3 个分数，均为人工审计分，不是 CI 自动分:

| 维度 | 评分 | 说明 |
|---|---:|---|
| gateway 已开工范围内的功能完成度 | **60/100** | 仅看 Phase 1 ~ 4.5 已落地范围，不含 Phase 5 / cross-repo 前置 |
| 对设计文档完整目标的整体完成度 | **48/100** | 包含 `7.4.4` 质量门禁、Phase 5、cross-repo cutover 前置 |
| 当前代码质量成熟度 | **70/100** | 局部实现质量中上，但离设计要求的最终交付态还有差距 |

一句话总结:

> 这是一个“主干方向正确、性能/一致性基础设施已搭起来、但还没有完成最终一致性与可观测性闭环”的版本。

## 2. Git 证据与分支现状

### 2.1 2026-05-29 ~ 2026-06-01 的直接改动证据

在 `tokenplatform-gateway` 中，和 hot-path snapshot 直接相关的提交全部集中在 **2026-05-29**:

| Commit | 日期 | 说明 |
|---|---|---|
| `89df3a5` | 2026-05-29 | `perf(configsync): ProviderRegistry TTL 1h→0` |
| `370800c` | 2026-05-29 | `feat(observe): gw_redis_ops_total{purpose} 指标` |
| `678fa5a` | 2026-05-29 | `perf(runtime): periodic refresh revision-first safe mode` |
| `72697ae` | 2026-05-29 | `perf(model): ModelCatalog atomic snapshot, eliminate Purge→Put window` |
| `ebf7877` | 2026-05-29 | `perf(model): KeyPool atomic snapshot + drop byAccount` |
| `ad9081d` | 2026-05-29 | `feat(streamtrack): in-flight stream gauge + drain escape hatch` |
| `6b762aa` | 2026-05-29 | `feat(gateway): startup LoadAll retry budget` |
| `2761652` | 2026-05-29 | `test: fix 3 pre-existing -race data races in test fixtures` |

截至本次评估时:

- `tokenplatform-gateway` 当前分支: `main`
- 在 `2026-06-01` 当天，上述 5 个项目均 **未发现新的相关 commit**

### 2.2 其他项目的时间窗证据

本次时间窗内未看到以下项目有对应的 hot-path snapshot 实施提交:

- `tokenplatform-control-server`
- `tokenplatform-control-frontend`
- `tokenplatform-publisher`
- `tokenplatform-rawbody-consumer`

评估时分支状态:

| 项目 | 当前分支 | 时间窗内相关结论 |
|---|---|---|
| `tokenplatform-gateway` | `main` | 有集中实现提交 |
| `tokenplatform-control-server` | `fix/tmpconfig-http-delete-sync` | 未见 hot-path snapshot 对应提交 |
| `tokenplatform-control-frontend` | `main` | 未见 hot-path snapshot 对应提交 |
| `tokenplatform-publisher` | `fix/tmpconfig-http-delete-sync` | 未见 hot-path snapshot 对应提交 |
| `tokenplatform-rawbody-consumer` | `master` | 未见 hot-path snapshot 对应提交 |

这意味着:

1. 当前评估主体应以 **gateway 仓** 为主。
2. 设计文档中依赖 publisher / cross-repo 的内容，当前大多仍应视为 **未开始**。

## 3. 设计目标对照结论

设计文档在 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:47` 定义了核心 delta，在 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:684` 定义了 Phase 1 ~ 5 路线，在 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:702` 定义了质量门禁。

### 3.1 总体判断

| Phase | 设计目标 | 当前判断 | 完成度 |
|---|---|---|---:|
| Phase 1 | ProviderRegistry TTL=0 + 指标 | 大体完成，但 resident/holding 指标未做 | 70% |
| Phase 2 | revision-first safe/strict + 审计兜底 | safe mode 完成，strict mode 未开始 | 70% |
| Phase 3 | ModelCatalog immutable snapshot + fallback 语义收口 | 核心实现完成，语义收口与 last-good 未完成 | 60% |
| Phase 4 | KeyPool snapshot + selector 不改原地数据 + 预编译索引 | 原子快照完成，但不可变边界和预编译不足 | 50% |
| Phase 4.5 | inflight/drain + snapshot holding 观测 | inflight/drain 完成，resident/holding 缺失 | 50% |
| Phase 5 | request snapshot + epoch cutover | 未开始 | 0% |

## 4. 已完成的内容

### 4.1 Phase 1: ProviderRegistry TTL=0

设计目标见 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:944`。

代码证据:

- `internal/configsync/provider_registry.go:27` 将默认 TTL 设为 `0`
- `internal/configsync/provider_registry.go:54` 增加 `NewProviderRegistryWithTTL`

评语:

- 这一项已经满足“热路径 provider 不再因 TTL 过期触发 Redis miss-fallback”的核心目标。
- 但 `ProviderRegistry` 本身仍不是 atomic snapshot，`SwapAll` 仍是 purge 后逐个 put，见 `internal/configsync/provider_registry.go:122`。

### 4.2 Phase 2: periodic refresh revision-first safe mode

设计目标见 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:952`。

代码证据:

- `internal/runtime/config_subscriber.go:388` 定义 `fullAuditEvery = 10`
- `internal/runtime/config_subscriber.go:753` 的 `refreshAllLockedMode` 已先读 revisions 再决定是否 `LoadAll`
- `internal/runtime/config_subscriber.go:850` 的 `loadRevisionForDomain` 为廉价 revision probe

评语:

- 这已经是设计文档要求的 **safe mode**。
- 但 design doc 明确区分 safe 与 strict，strict mode 依赖 publisher 单 writer/lease，见 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:967`。
- 当前 cross-repo 侧没有对应改动，因此 strict mode 仍不能算开始。

### 4.3 Phase 3: ModelCatalog atomic snapshot

设计目标见 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:991`。

代码证据:

- `internal/model/model_catalog.go:46` 使用 `atomic.Pointer[map[string][]ModelRoute]`
- `internal/model/model_catalog.go:511` `SwapModels` 已为单次 atomic store
- `internal/model/model_catalog.go:534` `SwapRouting` 已消除原来的 Purge -> Put 空窗

评语:

- 这一块是当前改造里收益最高、实现也最扎实的一块。
- 设计文档要求的“消除 topology commit 空窗”已经达成。

### 4.4 Phase 4: KeyPool atomic snapshot

设计目标见 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:1011`。

代码证据:

- `internal/model/model_catalog.go:111` 定义 `keyPoolSnapshot`
- `internal/model/model_catalog.go:123` `KeyPool` 改为 `atomic.Pointer[keyPoolSnapshot]`
- `internal/model/model_catalog.go:701` `GetKeysWithStrategy` 返回 defensive copy
- `internal/model/model_catalog.go:768` `SwapAllWithStrategy` 支持单次发布完整 snapshot

评语:

- 已经完成从“读加锁 + map 直接暴露”向“读无锁 + 原子发布”方向的主迁移。
- `byAccount` 维度已移除，符合设计目标。

### 4.5 Phase 4.5: inflight stream + drain

设计目标见 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:1029`。

代码证据:

- `internal/streamtrack/registry.go:23` 增加 `gw_inflight_streams`
- `internal/streamtrack/registry.go:90` 提供按 `upstream_key_id` 的 drain
- `internal/admindebug/handlers_streams.go:21` 提供 `POST /admindebug/streams/drain`
- `internal/admindebug/handlers_streams.go:37` 提供 `GET /admindebug/streams/status`

评语:

- “紧急止血能力”已落地。
- 这是 Phase 4.5 最实用的一部分，运维价值很高。

## 5. 未完成或只完成一半的内容

下面按严重度从高到低列出。

### 5.1 未实现 request-level RuntimeSnapshot / epoch cutover

设计目标见:

- `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:1046`
- `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:1054`

当前现状:

- 在 `cmd/` 和 `internal/` 的非测试代码中，没有发现 `RuntimeSnapshot`
- 没有 `snapshot_revisions`
- 没有 `snapshot_epoch`
- 没有 `active_epoch`
- `RequestContext` 也没有 snapshot 字段，见 `internal/model/request_context.go:13`

结论:

- 设计文档里关于“同一请求固定慢变配置快照”的关键目标尚未开始。
- 当前系统仍允许一次请求分别读取 catalog / provider / keypool 的不同瞬时版本。

### 5.2 ModelCatalog 的 fallback 语义未完全收口

设计目标见 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:998`。

当前代码:

- `internal/model/model_catalog.go:336` `Resolve()` 仍保留 `missFallback`
- `internal/model/model_catalog.go:385` `AllModels()` 仍保留“空快照时 Redis 回源”

结论:

- “atomic snapshot 作为权威热读源”只完成了结构层，没完全完成语义层。
- 这使得 snapshot 的实际职责仍混有 startup safety-net 和运行期 fallback 两套语义。

### 5.3 last-good snapshot / fail-closed 机制未落地

质量门禁要求见 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:708`。

当前代码:

- `cmd/gateway/startup_load_retry.go:37` 已有启动 `LoadAll` retry budget
- `cmd/gateway/wire_infra.go:300` 启动预算耗尽后仍然 `fatal`
- `internal/runtime/config_subscriber.go:1125` 的运行期 `commitFullSnapshot` 没有独立的“build/validate 失败后保持 last-good snapshot”框架

结论:

- 现在是“启动期更抗抖了”，但不是设计文档要求的“last-good snapshot + readiness 自愈闭环”。
- 运行期也没有真正独立的 snapshot build/reject 生命周期。

### 5.4 KeyPool 的不可变边界不够严格

当前代码:

- `internal/model/model_catalog.go:731` `ProviderKeys()` 直接返回内部 snapshot map
- `internal/model/model_catalog.go:748` `SetProviderKeys()` 为普通 load-copy-store，没有写 CAS 或串行写保护
- `internal/model/model_catalog.go:771` `SwapAllWithStrategy()` 直接发布调用方传入 map，没有 clone

结论:

- 这并不一定已经在生产中造成 bug，但属于“实现约束靠约定，不靠类型/代码保证”。
- 如果后续调用方误写返回 map，或者多个 writer 并发写，容易出现快照污染或丢更新。

### 5.5 snapshot resident / SSE holding 指标未实现

质量门禁要求见 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:710`。

设计需要:

- `gateway_snapshot_versions_resident`
- `gateway_sse_streams_holding_snapshot`

当前代码:

- 已有 `gw_redis_ops_total`，见 `internal/observe/redis_ops.go:32`
- 已有 `gw_inflight_streams`，见 `internal/streamtrack/registry.go:23`
- 但缺失 resident / holding 观测

结论:

- 这会导致 Phase 5 推进前缺少“旧 snapshot 是否被长流持有”的直接证据。

### 5.6 binding / provider spec 的预编译仍未开始

设计目标见:

- `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:819`
- `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:865`

当前代码:

- `internal/routing/planner.go:92` 仍在请求期 `resolveBinding`
- `internal/routing/planner.go:142` 仍是 `providerprofile.ResolveAPITypeSpec(apiType)`
- `internal/routing/provider_snapshot.go:17` 注释也明确写了“未来可切到覆盖 catalog + keypool + providers 的 atomic snapshots”

结论:

- 这说明 binding/spec 仍是运行时动态派生，不是 snapshot 预编译结果。
- 设计文档中的 RuntimeProvider / binding-derived snapshot 化尚未开始。

## 6. 质量门禁完成度

设计文档 `7.4.4` 在 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:704` 定义了进入下一阶段前必须满足的门禁。

### 6.1 门禁对照

| 门禁 | 当前状态 | 说明 |
|---|---|---|
| 双轨 compare | 部分有替代证据 | 有大量回归测试和并发测试，但未看到正式 `reject_summary` / 影子 compare 框架 |
| golden replay | 不足 | 未看到覆盖 design doc 所列全场景的统一 golden replay 证据 |
| last-good snapshot | 未完成 | 没有完整的 build/reject/保留 last-good 机制 |
| readiness gate | 部分完成 | 启动 readiness gate 存在，但不是完整 snapshot 自愈语义 |
| 指标门槛 | 部分完成 | 只有 `gw_redis_ops_total`、`gw_inflight_streams` 完成 |
| 灰度开关 | 部分完成 | TTL 有 env 回退，但 atomic/request snapshot 没形成完整灰度矩阵 |
| 审计事件 | 未完成 | 未记录 `snapshot_revisions` 或 `snapshot_epoch + domain revisions` |

### 6.2 特别说明

`cmd/gateway/main.go:243` 的注释写的是“self-terminate so k8s reschedules”，但实际 `startupWatchdog()` 在 `cmd/gateway/readiness.go:77` 中只是周期性 warn，不会自杀退出。

这不一定是 bug，但属于 **实现与注释/预期不完全一致** 的维护风险点。

## 7. 代码质量评估

### 7.1 优点

1. **主改造方向正确**
   - 从 TTL 驱动和读路径回源 Redis，走向 immutable snapshot + revision-first。

2. **并发模型明显进步**
   - `ModelCatalog` 和 `KeyPool` 的 atomic publish 让并发读取语义更清晰。

3. **实现边界相对克制**
   - 本轮没有贸然改 publisher 外部接口，也没有强行一口气做到 Phase 5。

4. **运维可操作性在增强**
   - `gw_inflight_streams` + drain endpoint 是非常实用的逃生口。

### 7.2 风险点

1. **注释与当前语义存在历史残留**
   - 例如 `cmd/gateway/wire_infra.go:320` 仍保留旧 TTLCache 时代的注释。

2. **部分结构完成、语义未完成**
   - 典型是 `ModelCatalog` atomic snapshot 已落地，但 fallback 仍在。

3. **不可变发布边界仍靠约定**
   - `ProviderKeys()` / `SwapAllWithStrategy()` 暴露出后续维护风险。

4. **缺少“最终态视角”的可观测性**
   - 没有 resident/holding 指标，就很难证明 Phase 5 的前提是否成立。

### 7.3 综合评价

| 维度 | 评价 |
|---|---|
| 架构方向 | 好 |
| 局部实现质量 | 好 |
| 并发安全基线 | 好 |
| 交付完整度 | 中 |
| 设计闭环程度 | 中下 |
| 上线门禁完备度 | 中下 |

结论:

> 当前代码更像“完成了关键底座改造的可用中间态”，而不是“已经满足 design doc 最终交付定义的完成态”。

## 8. 本次复核的测试证据

本次评估额外执行了以下命令，均通过:

```bash
go test -race -count=1 ./cmd/gateway/...
go test -race -count=1 ./internal/model/...
go test -race -count=1 ./internal/runtime/...
go test -race -count=1 ./internal/observe/...
go test -race -count=1 ./internal/streamtrack/...
go test -race -count=1 ./internal/admindebug/...
go test -race -count=1 ./internal/routing/...
go test -race -count=1 ./internal/...
```

这说明:

- 当前 gateway 仓的并发测试基线是健康的
- 本文指出的问题主要是 **设计完成度 / 语义闭环 / 运维可观测性** 层面的缺口，不是“代码已经跑不起来”

## 9. 推荐的后续优先级

建议按下面顺序推进，而不是直接跳 Phase 5:

### P0

1. 收口 `ModelCatalog` fallback 语义
2. 修正 `KeyPool` 的不可变边界
3. 补 `last-good snapshot` / build-reject 生命周期

### P1

1. 增加 `gateway_snapshot_versions_resident`
2. 增加 `gateway_sse_streams_holding_snapshot`
3. 增加 snapshot build 成败/耗时指标

### P2

1. 给请求链路挂 `snapshot_revisions`
2. 引入最小版 request-level `RuntimeSnapshot`
3. 将 provider/binding/spec 的热路径解析前移到 snapshot build

### P3

1. 再评估 publisher 侧是否要做 single-writer / lease
2. 再推进 `snapshot_epoch` / `active_epoch` cutover
3. 最后再谈 strict mode 与 cross-repo 一次性切换

## 10. 最终判断

如果只问“2026-05-27 文档里的改造有没有开始并产生有效收益”，答案是:

> **有，而且 gateway 内部的 Phase 1 ~ 4.5 已经完成了最关键的第一轮落地。**

如果问“当前代码是否已经满足 2026-05-27 文档定义的完整交付目标”，答案是:

> **还没有。当前更接近 48% 完整度的中间态，而不是最终态。**

最关键的差距，不在“再补几条小逻辑”，而在于:

1. 没有 request-level snapshot
2. 没有 epoch cutover
3. 没有 last-good 失败闭环
4. 没有 resident/holding 观测
5. 没有完整质量门禁证据

这 5 点没有完成前，不建议把当前状态认定为 design doc 的 fully-done 版本。
