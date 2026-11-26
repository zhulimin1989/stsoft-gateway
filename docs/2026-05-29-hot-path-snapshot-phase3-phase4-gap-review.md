# Hot-Path Snapshot Phase 3/4 覆盖度与未通过项评审

- 日期: 2026-05-29
- 范围: 仅评审 gateway 本次基于 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md` 的代码变更
- 不纳入依据: `docs/2026-05-29-hot-path-snapshot-implementation-qa.md` 的自述结论
- 对比基线: `origin/main..HEAD` 今日 9 个 gateway commits
- 结论口径: 本文中的“未通过”指相对 05-27 文档目标态/验收项未完全满足,不代表目标包单测失败

## 总体结论

- Phase 3: 核心 `ModelCatalog` atomic snapshot 已完成,但 fallback 语义清理、启动失败后的 not-ready 自愈模型、P3 级质量门禁未完全通过。
- Phase 4: 核心 `KeyPool` atomic snapshot、去 `byAccount`、selector 防原地修改基本完成,但新增 API 并发安全、immutable 封装、多索引预编译、P4 级验收未完全通过。
- 目标包 race 单测已通过,但不能据此认定 05-27 设计验收整体通过。

## 已执行验证

已通过:

```bash
git diff --check origin/main..HEAD
```

已通过:

```bash
go test -race -count=1 \
  ./internal/model \
  ./internal/runtime \
  ./internal/configsync \
  ./internal/observe \
  ./internal/streamtrack \
  ./internal/admindebug \
  ./internal/upstream \
  ./cmd/gateway
```

未执行/未完成:

- 全量 `go test -race -count=1 ./...`
- `golangci-lint run ./...`
- 本地栈启动验证,如 `scripts/local/run-gateway.sh -b`
- publisher/gateway E2E
- `/metrics` 实际输出敏感 label 检查
- Redis HGETALL 降幅证明
- 跨 publisher revision 乱序/漏更后的强制 full audit 收敛验证
- drain 端点真实 SSE E2E

## Phase 3 未通过/未完全覆盖项

### 1. `ModelCatalog` fallback 语义没有按 05-27 §12 完全清理

05-27 目标态:

- atomic 化后,正常 `Resolve` 不再触发 Redis miss fallback。
- 内存 snapshot 是当前 committed view。
- Redis fallback 只应降级为异常/启动安全网或低频对账。

当前实现:

- `Resolve` miss 仍会读取 `missFallback`。
- fallback 仍会进入 Redis 回源。

相关代码:

- `internal/model/model_catalog.go:336`
- `internal/model/model_catalog.go:342`
- `internal/configsync/catalog_fallback.go:46`

评价:

- 核心 atomic pointer 已完成,`Purge -> Put` 空窗已消除。
- 但从 05-27 §12 原文看,`Resolve` 正常路径仍能触发 Redis fallback,所以只能算部分通过。
- 该保留有容错价值,但需要明确标注为偏离目标态的安全网,不能算 Phase 3 完整达标。

### 2. `AllModels` 空快照 fallback 仍保留

05-27 目标态:

- atomic 化后,`AllModels` 不再需要空快照 fallback。
- 空快照应代表当前 snapshot 确认空或实例未 ready。

当前实现:

- 空 snapshot 下仍可能触发 full `LoadAll` fallback。

评价:

- 该实现可以提升启动/异常场景容错。
- 但按 05-27 目标态验收,仍属于 fallback 语义未完全清理。

### 3. Startup 容错只实现“重试后 fatal”,没有实现完整“not-ready + periodic 自愈”

05-27 目标态:

- 启动 `LoadAll` 建议同步重试,总预算约 60s。
- 预算耗尽后不应把空 catalog 当健康服务。
- 更完整的目标是 readiness 保持 not-ready,并依赖后续 periodic refresh 自愈。

当前实现:

- 已实现默认 60s retry。
- 预算耗尽后仍返回错误给启动流程并最终 fatal。
- 未实现留在 not-ready 状态等待 periodic refresh 自愈。

相关代码:

- `cmd/gateway/startup_load_retry.go`

评价:

- 相比旧逻辑“一次 LoadAll 失败即退出”已有改进。
- 但不是 05-27 描述的完整自愈模型。

### 4. Phase 3 专项质量门禁未完全完成

05-27 §7.4.4 对 Phase 3 要求更高,包括:

- 双轨 compare
- golden replay
- last-good snapshot
- readiness gate
- 灰度开关

当前验证证据:

- 有目标包 race 单测。
- 有 atomic 并发测试。
- 有部分改动包回归。

缺口:

- 未看到完整 golden replay 证据。
- 未看到本地栈启动验证。
- 未看到全量 lint / 全量 race 证据。
- 未看到完整端到端行为回归证据。

评价:

- 代码层局部验证通过。
- 设计级 Phase 3 质量门禁未完全通过。

## Phase 4 未通过/未完全覆盖项

### 1. `KeyPool.SetProviderKeys` 存在并发 lost-update 风险

05-27 Phase 4 目标:

- `KeyPool` 进入可靠 atomic snapshot。
- planner 读 keypool 无锁。
- reload 构建完整 snapshot 后原子发布。

当前实现:

- `SetProviderKeys` 是 copy-on-write upsert。
- 但没有 writer mutex 或 CAS retry。
- 两个 goroutine 同时为不同 provider 调用时,可能都基于同一个旧 snapshot 构建新 map,后一次 `Store` 覆盖前一次,导致 provider 丢失。

相关代码:

- `internal/model/model_catalog.go:748`

评价:

- 生产 hot reload 主路径更偏 `SwapFrom` / `SwapAllWithStrategy`,所以不一定是 P0。
- 但作为新增 public API,且 `KeyPool` 注释声明 Thread-safe,这里未达到并发安全要求。

### 2. `ProviderKeys()` 暴露内部 snapshot map/slice,immutable 边界不严

05-27 核心原则:

- snapshot 发布后不可变。
- 读路径不能拿到可修改内部结构。

当前实现:

- `ProviderKeys()` 直接返回当前 snapshot 的 `map[string][]PoolKey`。
- 注释要求调用方只读,但 Go 类型无法强制。
- 如果调用方写 map 或改 slice,可能污染当前 snapshot。

相关代码:

- `internal/model/model_catalog.go:731`

评价:

- 这破坏 immutable snapshot 的封装边界。
- 更稳妥做法是返回 deep copy,或提供只读遍历/查询 API。

### 3. `SwapAllWithStrategy` 直接存入调用方传入 map,没有 clone

当前实现:

- `SwapAllWithStrategy` 将 `byProvider` / `byProviderStrategy` 直接放进 snapshot。
- 如果调用方在 `Store` 后继续修改这些 map/slice,snapshot 会被外部改变。

相关代码:

- `internal/model/model_catalog.go:771`

评价:

- 如果当前构建路径保证 map 发布后不再修改,短期可用。
- 但从 snapshot 质量看,发布前 clone 更稳,可降低未来误用风险。

### 4. “多索引预编译”覆盖不充分

05-27 Phase 4 不只是换成 atomic pointer,还提到:

- `KeyPoolSnapshot`
- 选择器不原地修改 key slice
- 多索引预编译
- filter 用 index slice 或复制候选

当前完成:

- `byProvider` / `byProviderStrategy` 最小索引。
- `GetKeysWithStrategy` 返回 defensive copy,避免 selector 原地修改 snapshot。
- 删除 legacy `byAccount` 维度。

缺口:

- 未看到更完整的 key filtering/index 预编译。
- 例如 enabled/status、model hint、policy/binding 等更细粒度候选索引仍未形成目标态。

评价:

- Phase 4 的“atomic + 去锁 + 不原地修改”基本完成。
- “多索引预编译”仅部分覆盖。

### 5. Phase 4 专项质量门禁未完全完成

05-27 对 Phase 4 要求:

- key 选择结果双轨 compare
- golden replay
- 灰度

当前证据:

- 有大量测试迁移。
- 有目标包 race 通过。
- 有 KeyPool atomic swap 并发测试。

缺口:

- 未看到完整 key-selection 双轨对比。
- 未看到 golden replay 证据。
- 未看到真实 publisher/gateway E2E 或本地栈验证证据。

评价:

- 代码回归证据较强。
- 但还不能说 05-27 的 Phase 4 设计验收完全通过。

## 简短判断

- Phase 3: 核心 atomic 化通过;fallback 清理、startup 自愈、P3 级质量门禁未完全通过。
- Phase 4: 核心 KeyPool atomic 化通过;新增 API 并发安全、immutable 封装、多索引预编译、P4 级验收未完全通过。

## 附录 A: 完整评审明细(不参考 05-29 QA 自述)

本附录补齐本次口头评审中的完整明细,便于后续直接按此文档跟踪。

### A.1 评审口径

本次评审只采用以下输入:

- `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md`
- `origin/main..HEAD` 今日 gateway commits
- 当前代码实现
- 实际执行过的只读 diff / status / log 与目标包测试结果

明确不采用:

- `docs/2026-05-29-hot-path-snapshot-implementation-qa.md` 的自述结论

注意:

- “未通过”表示“相对 05-27 目标态或质量门禁未完全满足”。
- 不是指目标包单测失败。
- 目标包 race 单测已经通过,但 05-27 整体设计验收不能据此判定为通过。

### A.2 检索到的变更范围

当前分支相对 `origin/main` ahead 9 个提交。评审范围为:

- `89df3a5` ProviderRegistry TTL 1h -> 0
- `370800c` `gw_redis_ops_total{purpose}` 指标
- `678fa5a` periodic refresh revision-first safe mode
- `72697ae` ModelCatalog atomic snapshot
- `d314a32` QA 记录文档
- `ebf7877` KeyPool atomic snapshot + drop byAccount
- `ad9081d` streamtrack / drain escape hatch
- `6b762aa` startup LoadAll retry budget
- `2761652` pre-existing flaky race fixture 修复

当前 worktree 额外存在未提交项:

- `Dockerfile`
- `Dockerfile.mockllm`
- `.idea/`
- 本文档 `docs/2026-05-29-hot-path-snapshot-phase3-phase4-gap-review.md`

其中 `Dockerfile` / `Dockerfile.mockllm` 不属于上述 9 个提交的设计评审范围,但如果随发布混入,需要单独处理。

### A.3 总体覆盖度判断

一句话结论:

- Phase 1-4 主体方向正确,核心代码改造大体有效。
- Phase 4.5 只算部分覆盖。
- Phase 5 未覆盖。
- 设计级质量门禁未完全通过。

覆盖度矩阵:

| 05-27 要求 | 当前覆盖度 | 评价 |
|---|---:|---|
| ProviderRegistry TTL=0 | 高 | 已实现默认 TTL=0,并有 env 回退开关 |
| periodic refresh revision-first safe mode | 高 | 已在 `LoadAll` 前先读 revision;保留强制 full audit |
| 删除 periodic full refresh / strict mode | 不应做 | 05-27 明确当前多 publisher 下不能删,代码保留是正确的 |
| Redis ops 指标 | 中 | 已有 `config_revision` / `config_fallback`,未覆盖 keymeta / balance / rate_limit / budget / event_sink |
| ModelCatalog atomic snapshot | 中高 | 核心 atomic pointer 已完成,`Purge -> Put` 空窗消除 |
| ModelCatalog fallback 热路径语义清理 | 中低 | `Resolve` miss 仍会 Redis fallback,未达到 05-27 §12 目标态 |
| startup LoadAll 60s retry | 中 | 已有重试;预算耗尽仍 fatal,未做 not-ready + periodic 自愈 |
| KeyPool atomic snapshot | 中高 | 主读写快照化、去 byAccount、selector 防原地修改基本完成 |
| KeyPool writer API 线程安全 | 中低 | `SetProviderKeys` 有并发 lost-update 风险 |
| SSE in-flight 指标 | 中 | 有实现,但指标名与 05-27 文档不完全一致 |
| snapshot resident / SSE holding 指标 | 低 | 未实现 |
| drain escape hatch | 中 | 有 debug-gated endpoint,但生产默认不可用 |
| request-level RuntimeSnapshot | 未覆盖 | Phase 5 未做 |
| snapshot_revisions / epoch 写入事件 | 未覆盖 | Phase 5 未做 |
| RuntimeProvider binding 预编译 | 未覆盖 | 仍是后续项 |

### A.4 按严重级别排序的主要发现

#### P1: Phase 4.5 drain 逃生口默认不可用

05-27 要求:

- Phase 4.5 需要紧急 drain 指定 upstream key 的在途流。
- 目的: key 泄露、上游封禁、错误路由时快速止血。

当前实现:

- drain 入口是 `/admindebug/streams/drain`。
- 只有 `GATEWAY_DEBUG_UI=true` 时才注册 `/admindebug/*`。
- 写操作还要求 `GATEWAY_DEBUG_ALLOW_WRITES=true`。
- 生产默认关闭 debug UI 时,该逃生口不可用。

相关代码:

- `internal/admindebug/module.go:161`
- `internal/admindebug/module.go:162`
- `internal/debugsurface/module.go:55`
- `internal/debugsurface/module.go:56`
- `internal/admindebug/module.go:89`
- `internal/admindebug/module.go:96`

评价:

- streamtrack / drain 的功能代码存在。
- 但从 05-27 的“生产运维逃生口”目标看,默认挂在 debug surface 下会导致生产不可用。
- 应明确这是 debug-only 工具,还是迁移到正式 admin/control endpoint。

#### P2: `KeyPool.SetProviderKeys` 有并发 lost-update 风险

当前实现:

- `SetProviderKeys` 从当前 snapshot 读 map。
- copy-on-write 构建 next map。
- 直接 `Store` 新 snapshot。
- 没有 writer mutex 或 CAS retry。

风险:

- 两个 goroutine 同时为不同 provider 调用 `SetProviderKeys` 时,可能都基于同一个旧 snapshot 构建。
- 后一次 `Store` 会覆盖前一次 `Store` 的 provider。

相关代码:

- `internal/model/model_catalog.go:748`

评价:

- 生产 reload 主路径更常用 `SwapFrom` / `SwapAllWithStrategy`,所以不一定是即时 P0。
- 但 `KeyPool` 注释声明 Thread-safe,新增 public API 应满足并发 upsert 安全。

#### P2: `ProviderKeys()` 直接暴露内部 snapshot map/slice

05-27 核心原则:

- immutable snapshot 发布后不应被外部修改。
- 读路径不应拿到可变内部结构。

当前实现:

- `ProviderKeys()` 直接返回 `p.load().byProvider`。
- 注释要求调用方只读,但 Go 类型无法强制。

相关代码:

- `internal/model/model_catalog.go:727`
- `internal/model/model_catalog.go:731`

风险:

- 调用方可以写 map。
- 调用方可以修改 slice 元素。
- 调用方也可能通过 `append(pool.ProviderKeys()[provider], key)` 在容量允许时污染旧 slice。

评价:

- 这破坏 immutable snapshot 的封装边界。
- 更稳妥做法是返回 deep copy,或提供只读遍历 / 查询 API。

#### P2: `SwapAllWithStrategy` 直接存调用方传入 map,没有 clone

当前实现:

- `SwapAllWithStrategy` 将 `byProvider` / `byProviderStrategy` 直接放进 snapshot。
- 没有复制 map / slice。

相关代码:

- `internal/model/model_catalog.go:771`
- `internal/model/model_catalog.go:778`

风险:

- 如果调用方在 `Store` 后继续修改这些 map/slice,snapshot 会被外部改变。

评价:

- 如果当前构建路径保证发布后不修改,短期可运行。
- 但从 snapshot 质量看,Store 前 clone 更符合 05-27 的 immutable 目标。

#### P2: `ModelCatalog.Resolve` 正常 miss 仍可触发 Redis fallback

05-27 §12 目标:

- Phase 3 atomic 后,正常 `Resolve` 不再触发 Redis miss fallback。
- 内存 snapshot 是当前 committed view。
- fallback/audit 只能是低频对账或异常兜底。

当前实现:

- `Resolve` miss 仍读取 `missFallback`。
- `MakeModelCatalogFallback` 会记录 `config_fallback` 并执行 Redis 回源。

相关代码:

- `internal/model/model_catalog.go:336`
- `internal/model/model_catalog.go:342`
- `internal/configsync/catalog_fallback.go:46`

评价:

- 保留 fallback 有安全网价值。
- 但相对 05-27 原文目标,这是未完全完成项。

#### P3: snapshot resident / SSE holding 指标未实现

05-27 要求:

- `gateway_snapshot_versions_resident`
- `gateway_sse_streams_holding_snapshot{snapshot_epoch}`
- `gateway_inflight_streams{provider_id,upstream_key_id}`

当前实现:

- 实现了 in-flight stream registry / gauge。
- 未实现 snapshot resident。
- 未实现 SSE holding snapshot by epoch。

相关 05-27 位置:

- `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:918`
- `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:919`
- `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:920`
- `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:1033`
- `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md:1034`

评价:

- 因为 request-level RuntimeSnapshot / epoch 尚未实现,这两个指标现在确实缺少可测对象。
- 但如果按 05-27 Phase 4.5 原文验收,仍属于未完成。

#### P3: ProviderRegistry 仍不是 atomic snapshot

当前实现:

- Phase 1 完成了 TTL=0。
- 但 `SwapAll` 仍是 `Purge -> Put`。

相关代码:

- `internal/configsync/provider_registry.go:110`

评价:

- Phase 1 的 05-27 要求只是取消 TTL,因此不算该 commit 的核心 bug。
- 但从 05-27 最终“providers 也属于慢变热读配置”的目标看,ProviderRegistry 仍有后续 atomic 化空间。

### A.5 Phase 1 覆盖情况

05-27 Phase 1 主要要求:

- ProviderRegistry 取消 TTL。
- 与 ModelCatalog TTL=0 对齐。
- miss fallback 只作为异常兜底。

当前完成:

- 默认 TTL 改为 0。
- 新增 `NewProviderRegistryWithTTL(ttl)`。
- `ttl < 0` clamp 到 0。
- wiring 层新增 `GATEWAY_PROVIDER_CACHE_TTL` 回退开关。

评价:

- 覆盖度高。
- 当前仍保留 provider miss fallback,但 05-27 Phase 1 允许 fallback 作为异常兜底。
- 删除/漏删收敛依赖 Pub/Sub delete + GlobalAuditor,这与 05-27 思路一致。

### A.6 Phase 2 覆盖情况

05-27 Phase 2 主要要求:

- periodic refresh 在 `LoadAll` 前先比 revision。
- 未变化时跳过 full `LoadAll`。
- 保留 periodic full refresh / full audit。
- 不进入 strict 模式,除非 publisher 具备单 writer / leader lease。

当前完成:

- `refreshAllLockedMode(ctx, force)` 在 `LoadAll` 前读 domain revisions。
- `force=false` 且 revision 未推进时直接返回。
- 每 `fullAuditEvery=10` 个 tick 强制 full reload。
- `full_reload` 事件仍强制 reload。

评价:

- 覆盖度高。
- safe mode 方向正确。
- 仍缺本地栈证明 HGETALL 背景流量下降、跨 publisher 乱序兜底收敛验证。

### A.7 Phase 3 覆盖情况

已完成:

- `ModelCatalog.models` 改为 atomic pointer 持有不可变 map。
- `SwapModels` / `SwapRouting` 构造完整 map 后单次 Store。
- `modelsMu` 串行化 read-modify-write writer。
- 新增并发 atomic 测试。
- 启动 `LoadAll` 增加默认 60s retry budget。

未完全完成:

- `Resolve` 正常 miss 仍触发 Redis fallback。
- `AllModels` 空快照 fallback 仍保留。
- 预算耗尽仍 fatal,不是 not-ready + periodic refresh 自愈。
- P3 质量门禁缺 golden replay / last-good snapshot / 完整灰度证据。

结论:

- Phase 3 核心 atomic 化通过。
- Phase 3 目标态和质量门禁未完全通过。

### A.8 Phase 4 覆盖情况

已完成:

- `KeyPool` 改为 atomic pointer 持有 `keyPoolSnapshot`。
- 删除 `byAccount` / `GetKeysByAccount`。
- `GetKeysWithStrategy` 返回 defensive copy。
- `SwapKeys` / `SwapAllWithStrategy` / `SwapFrom` 走 atomic Store。
- 大量测试 fixture 从直接写 `Keys` 改为 `SetProviderKeys` / `ProviderKeys`。

未完全完成:

- `SetProviderKeys` 并发 lost-update 风险。
- `ProviderKeys` 暴露内部 map/slice。
- `SwapAllWithStrategy` 未 clone 输入。
- 多索引预编译只覆盖最小 byProvider / strategy,没有完整候选索引。
- 缺 key-selection 双轨 compare / golden replay / 真实 E2E 证据。

结论:

- Phase 4 的 atomic + 去锁 + 不原地修改核心目标基本通过。
- Phase 4 的 API 并发安全、immutable 封装、多索引预编译与专项门禁未完全通过。

### A.9 Phase 4.5 覆盖情况

已完成:

- 新增 `internal/streamtrack` registry。
- SSE `Stream()` 注册 in-flight stream。
- stream 结束后 defer unregister。
- `Drain(upstream_key_id)` 调用 cancel。
- `/admindebug/streams/status` 查看当前计数。
- `/admindebug/streams/drain` 触发 drain。

未完全完成:

- drain endpoint 默认只在 debug UI 打开时注册。
- drain 写操作还要打开 debug writes。
- 未实现正式生产 admin/control 端点。
- 未实现 `gateway_snapshot_versions_resident`。
- 未实现 `gateway_sse_streams_holding_snapshot{snapshot_epoch}`。
- 未完成 drain 真实 SSE E2E 验证。

结论:

- Phase 4.5 只能算部分覆盖。
- 不能按 05-27 完整验收通过。

### A.10 Phase 5 覆盖情况

05-27 Phase 5 要求:

- request-level RuntimeSnapshot。
- 请求开始固定慢变 snapshot。
- 事件记录 `snapshot_revisions` 或 `snapshot_epoch + domain revisions`。
- RuntimeProvider 预解析 ApiTypeSpecs / future ProtocolBindings。
- 引入 snapshot epoch / active pointer 作为跨 domain 强一致切换的长期方案。

当前状态:

- 未覆盖。

评价:

- 这属于后续阶段,不应要求本次 Phase 1-4.5 代码完成。
- 但不能在总体结论里声称 05-27 设计整体完成。

### A.11 当前验证状态详表

| 验证项 | 状态 | 说明 |
|---|---|---|
| `git diff --check origin/main..HEAD` | 通过 | diff 格式无 whitespace error |
| 目标包 `go test -race` | 通过 | model/runtime/configsync/observe/streamtrack/admindebug/upstream/cmd/gateway |
| 全量 `go test -race ./...` | 未执行 | 不能声明全仓 race 通过 |
| `golangci-lint run ./...` | 未执行 | 不能声明 lint 通过 |
| 本地栈启动 | 未执行 | 不能证明 Redis/Kafka/PG 组合启动不 panic |
| publisher/gateway E2E | 未执行 | 不能证明跨服务契约与发布链路无回归 |
| `/metrics` 敏感 label 检查 | 未执行 | 代码看 label 设计较安全,但未抓实际输出 |
| HGETALL 降幅 | 未执行 | 缺压测/本地栈指标证明 |
| 跨 publisher 乱序收敛 | 未执行 | 缺强制 full audit 收敛实测 |
| drain SSE E2E | 未执行 | 只有 registry 层和目标包测试 |

### A.12 工作区额外风险: 未提交 Dockerfile 改动

该项不是 `origin/main..HEAD` 9 个 commits 的一部分,但当前 worktree 中存在:

- `Dockerfile`
- `Dockerfile.mockllm`

风险:

- `Dockerfile` 运行镜像中去掉了 `apk add --no-cache ca-certificates wget`。
- 但 `HEALTHCHECK` 仍使用 `wget`。
- Alpine 镜像如果没有 wget/ca-certificates,可能导致健康检查失败或 HTTPS 上游 CA 校验失败。

评价:

- 不纳入 hot-path snapshot commit 质量结论。
- 但如果一起发布,需要单独修正或确认基础镜像已包含所需能力。

### A.13 最终测评结论

可以确认:

- Phase 1 ProviderRegistry TTL=0: 基本通过。
- Phase 2 revision-first safe refresh: 基本通过。
- Phase 3 ModelCatalog atomic 核心实现: 通过。
- Phase 4 KeyPool atomic 核心实现: 基本通过。

不能确认:

- 05-27 Phase 3 完整验收通过。
- 05-27 Phase 4 完整验收通过。
- 05-27 Phase 4.5 完整验收通过。
- 05-27 整体设计完成。

最终判断:

- 这批代码是方向正确、核心性能改造有效的阶段性实现。
- 它更适合标记为“Phase 1-4 代码主体完成,Phase 3/4 质量门禁与 Phase 4.5 运维闭环待补”。
- 不建议标记为“完全满足 05-27 设计文档”。
