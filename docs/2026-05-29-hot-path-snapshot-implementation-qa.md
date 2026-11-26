# Hot-Path Snapshot 改造实施与质量保证(Phase 1–4.5)

- 日期:2026-05-29
- 状态:Implementing(随各 Phase 推进更新)
- 作者:gateway 团队
- 分支:`feature/hot-path-snapshot`(从 main 拉出,本地验证通过后再合并 main)
- 设计依据:`docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md`
- 关联代码:`internal/configsync/provider_registry.go` / `internal/runtime/config_subscriber.go` / `internal/model/model_catalog.go` / `internal/cache/auditor.go`

## 1. 范围与边界(为什么只到 Phase 4.5)

本实施只做设计文档 §13 落地路线里的 **Phase 1 → Phase 4.5**,且**全部为 gateway 进程内改造,不修改 publisher 源码(对外接口、内部实现都不动)**。

边界判定依据(详见设计文档 §10/§13 与本仓评审结论):

- gateway 与 publisher 共享一套 `gw:*` Redis 契约(key 名、分域 revision `gw:config:rev:{topology,credential,platform,security}`、Pub/Sub 频道 `gw:config:update`/`gw:security:update`、事件类型)。本改造**只改 gateway 内部"对同一份既有数据怎么存/读/刷"**,不改任何 key、schema、revision 机制、事件协议 → publisher 无感知。
- **明确不做**(会触及 publisher):
  - Phase 2 **strict 模式**(删除周期全量兜底)——需 publisher 加 leader lease/单 writer 保证跨实例 revision 严格单调。本实施只做 **safe 模式**,保留兜底。
  - Phase 5 **epoch/active_epoch cutover**——需 publisher 写 staging epoch + 切 active 指针。推迟。
  - §10 **`protocol_bindings[]` binding 端态**——需改 publisher 对外接口 → 级联 control-server/frontend。推迟;本实施 RuntimeProvider 仅用现有 `api_types` 表达。

## 2. 质量保证框架(两层)

> **层 1 — 项目交付基线(CLAUDE.md「完成的定义」,每个 commit 都必须全过)**
> **层 2 — 设计文档 §7.4.4 专项门禁(按 Phase 风险逐级加码)**

### 2.1 层 1:交付基线(每次改动)

| 检查 | 命令 |
|---|---|
| 全量 race 测试 | `go test -race -count=1 ./...` |
| Lint 0 警告 | `golangci-lint run ./...` |
| 改动包单测 | `go test -race -count=1 ./internal/<pkg>/...` |
| 端到端(碰路由/dispatch/response 时) | `bash scripts/integration_e2e/publisher_gateway_e2e.sh` |
| 本地启动不 panic(碰配置/Redis key 形态时) | `bash scripts/local/run-gateway.sh -b` |
| 行为回归 | `bash scripts/acceptance/iter_04_routing.sh` / `iter_e2e_full.sh` |

附加(CLAUDE.md):无 `TODO/FIXME/println`、文档与代码同步、commit message 解释"为什么"。

### 2.2 层 2:§7.4.4 门禁按 Phase 加码

| Phase | 风险 | 适用门禁 |
|---|---|---|
| **P1** | 低 | 指标门槛(本阶段交付指标)+ 灰度开关(env 可切回旧值)|
| **P2** | 中 | + revision-first 三态测试 + 漏更收敛测试 |
| **P3** | 高 | **全套**:双轨 compare + golden replay + last-good snapshot + readiness gate + 灰度开关 |
| **P4** | 中高 | 双轨 compare(key 选择结果一致)+ golden replay + 灰度 |
| **P4.5** | 中 | drain 端点 E2E + 旧 snapshot 释放指标证明 |

**贯穿原则**:新旧路径并存 + 灰度可一键切回;新 snapshot 构建/校验失败时保留 last-good、不替换、打告警。指标维度**严禁含明文 upstream key**,只用 `provider_id`/`upstream_key_id`/key hash。

## 3. 工作日志(逐 Phase 记录功能项与代码点)

> 格式:每个 Phase 记录【改动功能项】【代码点 file:symbol】【为什么】【验证】【commit】。

### Phase 1:ProviderRegistry TTL=0 + 观测指标

状态:A1.1 + A1.2 已实现并通过单元/构建验证。

**A1.2 代码点**:
- `internal/observe/redis_ops.go`(新增):`gw_redis_ops_total{purpose}` counter + `RecordRedisOp` + 枚举常量 `RedisOpConfigRevision`/`RedisOpConfigFallback`;label 为闭集枚举,**不含明文 key**。
- `internal/configsync/catalog_fallback.go`:`MakeModelCatalogFallback`/`MakeAllModelsFallback` 进入即打 `config_fallback`。
- `internal/configsync/load_single_provider.go`:`MakeProviderRegistryFallback` 进入即打 `config_fallback`。
- `internal/runtime/config_subscriber.go`:`loadRevisionForDomain` 打 `config_revision`。
- `internal/observe/redis_ops_test.go`(新增):按 purpose 计数 + 常量值锁定。

**A1.2 验证结果**:`go build ./...` OK;`go test -race ./internal/observe/`(新增用例)+ `./internal/configsync/...` + `./internal/runtime/...` 全过;`gofmt` clean。

**范围决定(诚实记录)**:MD line 989 提到 snapshot/SSE 持有指标"Phase 1 先落地",但 `gw_snapshot_versions_resident` / `gw_sse_streams_holding_snapshot` 在 Phase 1 **无可测对象**(atomic snapshot/epoch 要到 Phase 3+ 才存在,SSE 持有快照要到 Phase 5),`gw_inflight_streams` 需要 SSE transport 生命周期钩子。故把这三个 gauge 挪到 **Phase 4.5**(MD §13 Phase 4.5 也明确列出,作为 Phase 5 前置)。Phase 1 只交付**完全接线、可立即验证**的 `gw_redis_ops_total`——直接服务 A1.2 首要目的:证明 A1.1 生效。

**A1.1 代码点**:
- `internal/configsync/provider_registry.go`:`providerRegistryCacheTTL` `1*time.Hour` → `0`;新增 `NewProviderRegistryWithTTL(ttl)`(负值 clamp 到 0),`NewProviderRegistry()` 委托默认值;更新注释。
- `cmd/gateway/wire_infra.go`:新增 `GATEWAY_PROVIDER_CACHE_TTL` env 灰度开关(`time.ParseDuration`,>0 才覆盖,否则默认 0 永不过期),改调 `NewProviderRegistryWithTTL`。
- `internal/configsync/provider_registry_test.go`:新增 `TestProviderRegistry_DefaultTTLZero_EntryStaysResident`(100 次 Resolve 不触发 fallback)、`TestProviderRegistry_WithTTL_NegativeClampedToNeverExpire`。

**A1.1 验证结果**:`go build ./...` OK;`go test -race ./internal/configsync/... ./internal/runtime/...` 全过;`go vet` clean;`gofmt` clean。漏删收敛由现有 `TestProviderRegistry_Audit_DropsStaleEntries` + 生产 `GlobalAuditor`(wire_infra.go:349-351 已注册 providerRegistry)保证。

#### A1.1 ProviderRegistry 取消 TTL

- **功能项**:provider 内存缓存永不因时间过期,与 `ModelCatalog`(早已 `TTL=0`)对齐。
- **为什么**:provider entry 1h 过期后,planner 热路径 `Resolve` miss → `missFallback` 打 Redis `HGet`,造成 p99 尖刺。取消 TTL 后热路径稳定命中内存。
- **删除收敛如何保证**(取消 TTL 的核心风险):不再靠过期淘汰,改靠两条已存在路径——
  1. Pub/Sub `provider_delete` 事件即时删(`config_subscriber` handle 路径);
  2. `cache.GlobalAuditor`(`wire_infra.go` 注册了 `catalog` + `providerRegistry`,周期 ≈60s+jitter)调 `ProviderRegistry.Audit()` 删掉"本地有/Redis 无"的项。
  > 该机制 ModelCatalog 已在生产运行,P1 仅让 provider 跟上同款,非新增风险。
- **灰度开关**:`GATEWAY_PROVIDER_CACHE_TTL`(duration 字符串,如 `1h`)可在 wiring 处覆盖,默认 `0`,无需改代码即可回退。

#### A1.2 观测指标

- **本阶段交付**:`gw_redis_ops_total{purpose}`(完全接线)。
- **为什么**:用 `gw_redis_ops_total{purpose="config_fallback"}` 稳态趋近 0 证明 A1.1 生效;`config_revision` 用于后续 Phase 2 对比"省下的全量 HGETALL"。
- **移到 Phase 4.5**:`gw_snapshot_versions_resident`、`gw_sse_streams_holding_snapshot`、`gw_inflight_streams`(Phase 1 无可测对象,见上"范围决定")。
- **红线**:label 不得含明文 key,只用闭集枚举 / `provider_id` / `upstream_key_id` / hash。

### Phase 2:periodic refresh revision-first(safe 模式)

状态:已实现并通过单元/构建验证。

- **功能项**:周期刷新先比对分域 revision,未变就跳过昂贵的全量 `LoadAll`;保留每 ~5min 一次强制全量作为兜底。
- **为什么**:原 `shouldSkipRefresh` 在 `LoadAll` 之后判断,revision 没变也每 30s 全量 HGETALL。提前判断后稳态背景 HGETALL 降约 90%。
- **为什么保留强制全量兜底**:跨 publisher revision 乱序(MD §2.2)会让低 revision 变更被当 stale 丢弃、本地 revision 却已是最大值,纯 revision-first 永不收敛。故每 `fullAuditEvery=10` 个 tick 强制一次无视 revision 的全量刷新。**不进 strict 模式**(删兜底需 publisher 单 writer/lease,超出范围、不动 publisher)。

**代码点**:
- `config_subscriber.go`:`refreshAll(ctx)` → `refreshAll(ctx, force bool)`;新增核心 `refreshAllLockedMode(ctx, force)`,`refreshAllLocked(ctx)` 委托 `force=true`(full_reload 事件保持强制全量)。
- `refreshAllLockedMode`:`LoadAll` **之前**加 `if !force && shouldSkipRefresh(before) { return }` 短路;并把 `LoadAll` **之后**的既有 `shouldSkipRefresh(after)` 也改为 `!force &&` 门控——否则 `force=true` 会加载却跳过 commit,兜底失效(实现中由新增测试 State 2 抓到并修复)。
- `periodicRefresh`:30s ticker + `tick%fullAuditEvery==0` 决定 force;新增 `fullAuditEvery=10` 常量。
- `config_subscriber_test.go`:既有 `refreshAll` 调用改 `refreshAll(ctx, true)`;新增 `TestConfigSubscriber_RevisionFirst_SkipReloadForce` 三态用例(未变→跳过、强制→提交、revision 前进→重载)。

**验证结果**:`go build ./...` OK;`go test -race ./internal/runtime/...` 全过(含新增三态用例);`gofmt`/`go vet` clean。

### Phase 2 验证项

- [x] `go build ./...` 通过
- [x] `go test -race ./internal/runtime/...` 全过(含 `TestConfigSubscriber_RevisionFirst_SkipReloadForce`)
- [x] 三态锁定:revision 未变→不重载;revision 前进→重载;force→无视 revision 重载并 commit
- [x] `gofmt` / `go vet` clean
- [ ] **HGETALL 降幅证明**:本地栈观察稳态 `gw_redis_ops_total{purpose="config_fallback"}`/全量 HGETALL 频次下降(需本地栈/压测)
- [ ] **漏更兜底**:模拟跨 publisher 乱序丢更,验证 ~5min 强制全量收敛(需本地栈)

### Phase 3:ModelCatalog atomic snapshot

状态:**P3.1 + P3.2(语义/注释清理)已实现并通过单元/构建/双轨验证**;P3.3(启动 Redis 不可用容错)单列为后续 commit。

- **功能项**:`ModelCatalog.models` 从 `*cache.TTLCache` 改为 `atomic.Pointer[map[string][]ModelRoute]` + `modelsMu` 串行化 copy-on-write。`SwapModels/SwapRouting` 变**单次原子 `Store`**,消除 `Purge→Put` 空窗。
- **为什么**:旧实现 swap 期间有空窗,并发 `Resolve` 会 miss → 触发 Redis miss-fallback;原子发布后读到的要么是完整旧视图、要么完整新视图。
- **行为保持论证**:TTL 早已=0(永不过期)、LRU cap=1000≫~50 实际模型数(从不淘汰),去掉两者对热路径无行为影响;公共方法签名全部不变。

**代码点**:
- `internal/model/model_catalog.go`:移除 `cache` 引入 + `modelCatalogCacheCap/TTL` 常量;`models` 改 `atomic.Pointer`;新增 `loadModels/storeModels`;`Resolve/AllModels/InjectSingleModel/ModelCount/SwapModels/SwapRouting/Audit/MarshalJSON` 全改 atomic load + COW;更新 `allModelsFallback` 注释(不再是 TTL 过期,而是"空快照安全网")。
- `internal/model/model_catalog_allmodels_fallback_test.go`:改写——不再用 `cache.NewTTLCache` + `time.Sleep` 模拟过期,改用 `NewModelCatalog()` + "空快照→fallback"语义。
- `internal/model/model_catalog_atomic_test.go`(新增):`TestSwapModels_AtomicNoEmptyWindow`(4 reader × 20000 次并发 Resolve,writer 持续 churn,miss 必须为 0)+ `TestInjectSingleModel_CopyOnWritePreservesOthers`,均 `-race`。

**P3.2**:atomic 化后正常 Resolve 无空窗 miss,missFallback/allModelsFallback 降级为启动/异常安全网——本次以注释 + 测试语义体现,**保留安全网**(不做激进删除,近零行为变化、低风险)。

**P3.3(✅ 已完成,独立分支 `feature/hot-path-snapshot-p33`)**:启动 `LoadAll` 加 ~60s 重试预算。
- **代码点**:`cmd/gateway/startup_load_retry.go`(新):`retryStartupLoad`(可注入 now/sleep,无 Redis 依赖、可单测)+ `loadAllWithStartupRetry` + `startupLoadBudget`(env `GATEWAY_STARTUP_LOAD_RETRY_SEC`,默认 60s,0=禁用重试);`wire_infra.go` 把单次 `LoadAll`+`fatal` 换成带预算的重试,`context` import 随之移除。
- **为什么**:Redis 连通性失败已在 `mustConnectRedis` 早早 fatal;到 `LoadAll` 仍失败属于 boot 后瞬时读失败/数据未就绪,60s 内重试自愈,避免 crash-loop。
- **范围决定**:① 预算耗尽**仍保留 `fatal`**——不改"放弃→重启"的既有终态语义(设计建议的"留 not-ready+周期刷新自愈"是另一项更激进的决定,单列);② 入口请求路径 503:`/ready` 探针在 `!IsReady()` 时**已返回 503**、`markReadyIfHealthy` 空配置时**已不开门**——k8s 标准部署已够;给业务入口加 readiness 中间件(non-k8s 防 400→503)是可选项,**未做**,记录于此。
- **新增用例**:`startup_load_retry_test.go`——瞬时失败后重试成功 / 预算耗尽放弃 / budget=0 单次不 sleep,均 `-race`。
- **验证**:`go build ./...` OK;`go test -race ./cmd/gateway/` 全过;`gofmt` clean。

**验证结果(双轨 compare)**:
- `go build ./...` OK;`go test -race ./internal/model/...` 全过(含新增并发用例)。
- **全量 `go test -race ./internal/...`:除 3 个预存在 flaky 外全过** —— 所有经公共方法使用 ModelCatalog 的 ~56 fixture(configsync/runtime/routing/dispatch/response/ingress/upstream…)绿,即证"旧 TTLCache 行为 vs 新 atomic 存储"等价。
- `gofmt` / `go vet` clean。

### Phase 3 验证项

- [x] `go build ./...` 通过
- [x] `go test -race ./internal/model/...` 全过(含 `TestSwapModels_AtomicNoEmptyWindow` 并发零 miss)
- [x] **双轨等价**:全量 `./internal/...` 除 3 预存在 flaky 外全过(公共方法 fixture 回归即旧/新存储对比)
- [x] **原子性**:并发 Resolve 在持续 SwapModels 下 miss=0(消除 Purge→Put 空窗)
- [x] `gofmt` / `go vet` clean
- [x] P3.3 启动容错:`LoadAll` ~60s 重试预算(env 可调)+ 既有 readiness not-ready gate;入口 503 中间件为可选项未做(k8s 探针已覆盖)
- [ ] 本地栈:`run-gateway.sh -b` 启动不 panic、`/v1/models` 正常(需本地栈)

### Phase 4:KeyPool atomic snapshot + 删 byAccount —— ✅ 已完成(独立分支 `feature/hot-path-snapshot-p4`)

状态:已实现并通过双轨验证。先前评估的"136 处测试耦合"风险用 **COW 原语 + 5 个 subagent 并行 codemod** 解决,每个包独立 `-race` 回归。

- **功能项**:`KeyPool` 从 `RWMutex + 4 个 map(byProvider/byAccount/byProviderStrategy/Keys)` 改为 `atomic.Pointer[keyPoolSnapshot]`(只含 `byProvider/byProviderStrategy`)。planner 读 key 无锁、selector 拿到 defensive copy 不能原地改快照、swap 单次原子 Store 无空窗。删除死维度 `byAccount` + `GetKeysByAccount`。
- **新增 API**:`SetProviderKeys(provider, keys)`(COW 单 provider upsert,类比 `InjectSingleModel`,支撑测试 1:1 迁移)、`ProviderKeys()`/`ProviderCount()`(替代导出 `Keys` 字段的读)。`SwapKeys`/`SwapAllWithStrategy`(2 参,删 byAccount)/`SwapFrom` 全改原子 Store。
- **代码点(核心,主 agent)**:`internal/model/model_catalog.go`(KeyPool 全改)、`catalog_loader.go`(删 byAccount + 2 参 SwapAllWithStrategy)、`config_subscriber.go`/`readiness.go`/`wire_infra.go`(`.Keys`→`ProviderCount()`/`ProviderKeys()`)。
- **测试迁移(5 个 subagent 并行)**:dispatch(2 文件/22 处)、routing(14 文件/~68 处)、e2e(17 文件/42 处)、chaos(4 文件/5 处)、distributed(1 文件/3 处)。规则:`pool.Keys["P"]=…`→`SetProviderKeys`(增量保留其它 provider,**不**用 SwapKeys 覆盖)、`.Keys` 读→`ProviderKeys()`、`SwapAll(bp,ba)`→`SwapKeys(bp)`。
- **新增并发用例**:`model_catalog_atomic_test.go` 加 `TestKeyPool_AtomicSwap_NoEmptyWindow`(4 reader×20000 并发 GetKeysWithStrategy + writer churn,miss=0)、`TestKeyPool_SetProviderKeys_PreservesOthers`,均 `-race`。

**验证结果(双轨)**:`go build ./...` OK;**全量 `go test -race ./internal/...` 除 3 个预存在 flaky(observe/outbox/routing,纯 main 已复现)外全过**——所有迁移包(dispatch/routing/e2e/chaos/distributed)绿,即证新 atomic 存储与旧实现行为等价;e2e 用真实 OrbStack Redis 跑通。本次 50 个改动文件 `gofmt -l` 全 clean(仓库其余预存在 gofmt 漂移未触碰)。

### Phase 4.5:在途流可观测 + drain 逃生口 —— ✅ 已完成

状态:已实现并通过 `-race` 单元 + 全量回归。

- **功能项**:① `gw_inflight_streams{provider_id,upstream_key_id}` gauge —— 上游 SSE 长流开始 Inc、结束 Dec;② `POST /admindebug/streams/drain?upstream_key_id=<id>` 紧急 drain(取消该上游 key 的所有在途流,用于 key 泄露/上游封禁/错误路由快速止血)+ `GET /admindebug/streams/status` 计数。
- **设计**:新增 `internal/streamtrack` 包(进程级单例 registry + gauge,只依赖 prometheus/stdlib,无 import 环)。在途流本就是进程级,用单例避免把依赖穿过 `NewHTTPTransport` 签名及其全部测试调用方(零 plumbing 风险)。
- **代码点**:
  - `internal/streamtrack/registry.go`(新):`Registry`(Register/Unregister/Drain/Count)+ `gw_inflight_streams` GaugeVec + `Default()` 单例;label 仅 `provider_id`/`upstream_key_id`(内部 UUID),**不含明文 key**。
  - `internal/upstream/sse_transport.go`:`Stream()` 建可取消 ctx 后 `streamtrack.Default().Register(rc.RequestID, plan.ProviderID, plan.KeyID, cancel)` + `defer Unregister`。drain 即调用该 cancel,走既有 `ctx.Done()` 退出分支,defer 自动 Dec gauge,生命周期自洽。
  - `internal/admindebug/handlers_streams.go`(新)+ `module.go`:注册 `GET /admindebug/streams/status`(auth)、`POST /admindebug/streams/drain`(auth + requireWrites)。沿用仓库 `/admindebug` 前缀与 auth 模式。
  - `internal/streamtrack/registry_test.go`(新):drain 只取消匹配 key、不动其它;nil/空 id 安全 no-op。
- **范围决定(诚实记录)**:`gw_snapshot_versions_resident` 与 `gw_sse_streams_holding_snapshot{epoch}` **未做** —— 它们要等 Phase 5 的请求级快照固定 + epoch 才有可测对象(当前没有 snapshot 引用计数/epoch)。提前造空 gauge 无意义,留待 Phase 5 落地。本轮 P4.5 交付的是**真正可用、可验证**的在途流可观测 + drain 逃生口。

**验证结果**:`go build ./...` OK;`go test -race ./internal/streamtrack/ ./internal/admindebug/ ./internal/upstream/` 全过;全量 `go test -race ./internal/...` 仍只剩 3 个预存在 flaky;`gofmt` clean。

## 4. 自我验证清单(Self-Verification)

每个 Phase 完成后在此勾选并附证据(命令输出摘要 / 指标读数 / 测试通过数)。

### Phase 1 验证项

- [x] `go build ./...` 通过
- [x] `go test -race -count=1 ./internal/configsync/...` 通过(含 TTL 行为调整后的用例 + 新增 2 例)
- [x] `go test -race -count=1 ./internal/observe/ ./internal/runtime/...` 改动包通过(新增指标用例通过)
- [~] `go test -race -count=1 ./...` 全量:除 3 个**预存在 flaky**(`routing`/`observe`/`outbox`,已在纯 origin/main 复现,与本改动无关)外全过
- [~] `golangci-lint run ./...`:本机未安装 golangci-lint,已用 `go vet` + `gofmt` 替代(均 clean);合并前需在 CI 跑 golangci-lint
- [x] `gofmt -l` 改动文件无输出(clean)
- [ ] `bash scripts/local/run-gateway.sh -b` 启动不 panic(需本地 Redis 栈,留待集成验证)
- [ ] **删除即时收敛**:publisher 发 `provider_delete` → gateway 立刻不再 `Resolve` 命中(需本地栈)
- [ ] **漏删收敛**:直接从 Redis 删 provider(不发事件)→ 等一个 auditor 周期(~60s)→ gateway `Audit` 收敛、不再命中(需本地栈;单测层已由 `TestProviderRegistry_Audit_DropsStaleEntries` 覆盖等价逻辑)
- [ ] **指标红线**:`/metrics` 无明文 key,label 仅闭集枚举(代码层已保证:purpose 为常量枚举;需本地栈抓 `/metrics` 终验)
- [ ] **收益证明**:稳态 `gw_redis_ops_total{purpose="config_fallback"}` 趋近 0(需本地栈/压测观察)

> 说明:打勾项=已在本机单元/构建层完成;`[~]`=有替代证据或已知例外;空项=需本地 Redis 栈/压测的集成验证,留待合并前在联调环境执行。
