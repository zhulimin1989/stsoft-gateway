# Hot-Path Data Lifecycle and Snapshot Design

- 日期:2026-05-27
- 最近更新:2026-05-29
- 状态:Draft v1(性能优化设计/评审修正,未启动实施)
- 作者:gateway 团队
- 关联: `internal/model/model_catalog.go` / `internal/configsync/catalog_loader.go` / `internal/runtime/config_subscriber.go` / `internal/configsync/provider_registry.go` / `internal/auth/keymeta_store_redis.go`

## 1. 摘要

网关热路径数据不能只按“动/静”区分。更实用的维度是:

- 是否每个请求都会读。
- 是否由 Redis/控制面作为权威源。
- 是否允许秒级陈旧。
- 是否需要 Redis 原子性。
- 数据量是否适合全量常驻内存。
- 是否安全敏感。

核心结论:

- `models / routes / providers / platform_config / upstream keys / strategy` 属于 **慢变热读配置**:数据量小、请求高频读、控制面低频写,适合 **immutable snapshot + atomic.Pointer**。
- `KeyMeta / limit config / balance` 属于 **身份权限热读数据**:只读当前 key/scope,数据量可能大,适合 **LRU/TTL cache + singleflight + Pub/Sub invalidate**。
- `RPM/TPM / budget / concurrency` 属于 **实时准入计数**:每请求写、需要原子性,不能 snapshot/cache,必须 Redis Lua/lease 或明确 node-local。
- `idempotency` 是特殊实时状态:写一次、TTL 内读多次,用 Redis `SET NX` / cached response 语义处理,不归入普通 snapshot。
- `CB / cooling / auth_degraded / latency shadow / override` 属于 **运行时健康与调度 overlay**:快变但允许短暂陈旧,适合 **本地 snapshot + TTL + Pub/Sub/periodic sync**。

本文不是 greenfield 设计。当前代码已经具备“分域 revision + Pub/Sub + periodic refresh + 多个本地 cache/snapshot”的骨架;本文重点是把剩余 delta 收敛成可执行路线:先修已知低风险点,再逐步把慢变热读配置从 mutex/TTL cache 迁到 immutable atomic snapshot。

最终推荐 **混合方案**:慢变热读配置进 RuntimeSnapshot;KeyMeta/Balance/计数/健康状态按各自语义独立处理。

## 2. 当前现状盘点

### 2.1 已经符合本设计方向的部分

| 设计方向 | 代码现状 | 结论 |
|---|---|---|
| KeyMeta LRU + TTL + singleflight + Pub/Sub invalidate + negative cache | `internal/auth/keymeta_store_redis.go` 已实现 LRU/TTL、inflight singleflight、invalidate、negative TTL | 已实现;后续只补指标与失效覆盖 |
| 健康 overlay 本地 snapshot + Pub/Sub/TTL | `runtime.ScopedCB` / `KeyPoolState` / `AuthHealth` / `routing.OverrideCache` 已按本地读、后台同步运行 | 已实现混合方案雏形;本文主要约束未来扩展 |
| plaintext upstream key 不 marshal | `model.PoolKey.Plaintext string \`json:"-"\`` 已存在 | RuntimeSnapshot 不引入新安全面,风险等同现状 |
| 写隔离 | `cloneGatewayConfig` 已深克隆后再 commit | 已具备 copy-before-commit 基础 |
| 分域 revision | `configRevisions{Topology, Credential, Platform, Security}` + 单域 commit 路径已存在 | 方案一骨架已在,底层还不是 atomic snapshot |
| 安全集合本地化 | revoked keys / IP blocklist 由 auth checker 本地持有并在 security reload 时替换 | 不建议塞进统一 RuntimeSnapshot |

### 2.2 设计推荐但尚未完成的 delta

| Delta | 代码现状 | 影响 | 优先级 |
|---|---|---|---|
| ProviderRegistry 取消 TTL | `providerRegistryCacheTTL = 1 * time.Hour`;ModelCatalog 已 `TTL=0` | Provider cache 过期可能让 planner 热路径 Redis fallback | P0 |
| periodic refresh 真正 revision-first | `refreshAllLocked` 在 `LoadAll` 后才 `shouldSkipRefresh(after)` | revision 不变时仍每 30s 做多次 HGETALL/GET | P0 |
| ModelCatalog atomic snapshot | `SwapModels` / `SwapRouting` 仍是 Purge -> Put,注释承认 NOT atomic | commit 窗口内 Resolve 可能 miss-fallback 到 Redis | P1 |
| KeyPool atomic snapshot | `KeyPool` 仍用 `sync.RWMutex` + map;`GetKeysWithStrategy` defensive copy | planner key 读取有锁与复制成本 | P2 |
| 请求内固定 snapshot | `RequestContext` 没有 snapshot 字段;planner 分别读 catalog/keyPool/provider snapshot | 同一请求可能跨结构不同 revision | P3 |
| RuntimeProvider binding 派生 | PR-22AN 仍在 planner `resolveBinding` 阶段解析 `ApiTypes`/providerprofile | RuntimeSnapshot 方案需明确 binding/spec 索引放置位置 | P2/P3 |

Revision 单调性补充:

- 单 publisher 实例内,revision 由 Redis `INCR` 提供单调递增。
- 多 publisher 实例并发写时,**revision counter 单调不等于 Pub/Sub 抵达顺序单调**。例如 A `INCR=42`、B `INCR=43`,B 先 publish 后 A 再 publish,gateway 先处理 rev=43 后,后到的 rev=42 会被 stale check 丢弃。
- rev=42 被丢弃是否造成短期漏更新,取决于 rev=43 事件触发的 reload 覆盖范围:如果 rev=43 走 full domain reload,rev=42 已落盘的数据可能已被一并拉取;如果 rev=43 只是 per-model / per-provider-keypool 窄 reload,rev=42 对应的其它对象就可能要等 periodic full refresh/hash audit 收敛。
- 因此 periodic refresh 不能删除;它是 Pub/Sub 丢消息、乱序、跨 publisher 非严格单调、窄 reload 覆盖不全时的 30s 兜底。
- 多 publisher 高频写场景若要收窄窗口,应在后续阶段做 revision-first / epoch pointer / outbox 顺序化优化,不要在当前方案里假设 Pub/Sub 严格单调。

处理原则:

1. **Pub/Sub 只作为 invalidation hint**,不能作为权威变更日志。收到事件后应按 domain/revision/hash 从 Redis 拉取权威数据。
2. **stale event 可以丢,但不能只靠事件推进状态**。只有当较新事件触发的 reload 覆盖了较旧事件所属对象/全域时,丢弃低 revision 才是立即安全的;否则下一次 periodic refresh/hash audit 必须能发现 Redis 权威数据与本地 snapshot 不一致。
3. **revision-first 只是降成本,不是删除 full audit**。正常路径先比 revision,异常/定期路径仍要做全量 hash compare 或 full refresh。
4. **强一致批量切换必须使用 epoch/manifest/active pointer**。如果未来要求“多个 domain 一次性对外生效”,需要 publisher 先写完整 snapshot manifest,再原子切 active pointer;gateway 只加载 active epoch,不能靠多条 Pub/Sub 事件拼装一致性。

### 2.3 当前已存在的跨 domain 一致性窗口

当前 `commitFullSnapshot` 串行执行 catalog swap、keyPool swap、`*s.gwConfig = *cfg`。两次 swap 之间,请求可能读到 “new catalog + old keypool” 或其他跨域组合。方案一的缺点不是未来风险,而是当前状态。

当前 `*s.gwConfig = *cfg` 也不是 atomic pointer 模式。代码用 `providersMu` 保护 Providers 读写,但 `GatewayConfig` 里其他 map header 的替换不是一个整体 atomic snapshot。现有热路径主要通过 `ModelCatalog` / `KeyPool` / `ProviderRegistry` 间接访问,所以风险被局部封装降低,但架构上仍不是请求级一致快照。

## 3. 当前热路径会触达的数据

一次请求大致经过:

```text
HTTP ingress
  -> decoder / request hints
  -> auth chain
  -> model catalog / route plan
  -> provider + key selection
  -> policy / budget / rate-limit / concurrency gates
  -> adapter / transport
  -> response parse / billing / event emission
```

热路径数据包括:

| 类别 | 数据 | 当前典型位置 | 热路径用途 |
|---|---|---|---|
| 代码静态元数据 | decoder registry / adapter registry / providerprofile / fieldpolicy | `internal/ingress`, `internal/upstream`, `internal/providerprofile`, `internal/fieldpolicy` | 解析入口、选择 adapter、字段转写策略 |
| 拓扑配置 | models / routes / providers / aliases / fallback / route policy | `ModelCatalog`, `ProviderRegistry`, `GatewayConfig` | 模型解析、provider 候选、route policy |
| 平台配置 | default strategy / timeout / max body / platform RPM/CC | `PlatformConfig`, `PlatformApplier` | 默认策略、超时、保护单节点 |
| 上游凭证 | keypool / plaintext key / key status / whitelist / key strategy | `model.KeyPool`, `ConfigLoader.BuildKeyPool` | key 选择、上游鉴权 |
| 身份权限 | KeyMeta / scope attrs / policies / expiry / model permission | `RedisKeyMetaStore`, auth chain | 客户鉴权、权限、policy 解析 |
| 安全集合 | revoked keys / IP blocklist | `RevokedKeysChecker`, `IPBlocklistChecker` | 请求早期拒绝 |
| 实时计数 | RPM/TPM / budget / concurrency / abuse | `providerctl`, `auth`, `engine`, `dispatch` | 准入、预算、并发 |
| 幂等状态 | idempotency key / response marker | `IdempotencyChecker` | 同一 key TTL 内复用/拒绝重复请求 |
| 运行时健康 | CB / cooling / auth_degraded / latency shadow / override | `runtime.ScopedCB`, `KeyPoolState`, `AuthHealth`, `routing.OverrideCache` | 避障、降级、调度优化 |
| 请求局部 | RequestContext / StandardRequest / AttemptPlan / reservations | `model.RequestContext`, `routing.Planner` | 单请求执行上下文 |
| 观测结算 | UsageEvent / RequestEvent / RawBodyEvent / outbox / pending ledger | `observe`, `outbox`, `dispatch` | 计费、审计、排障 |

## 4. 数据分类与处理原则

### 4.1 代码静态元数据

数据:

- Inbound decoder registry。
- Provider profile builders。
- Adapter/protocol registry。
- Field policy。
- 未来的 ProtocolRegistry / TranslationMatrix / AuthSchemes。

性质:

- 随发版变化。
- 运行期只读。
- 不应访问 Redis。

处理原则:

- 启动构造 immutable registry。
- 热路径只读。
- 如要支持热更新,也应 parse/validate 后整体 atomic swap。

### 4.2 慢变热读配置

数据:

- `models` / `routes` / `providers`。
- alias / fallback / default strategy / route policy。
- `platform_config` 中影响热路径的默认值。
- upstream keypool / key strategy / provider key strategy。
- future provider bindings / protocol-derived effective metadata。

性质:

- 控制面 Redis 是权威源。
- 网关每个请求高频读取。
- 低频更新,通常分钟级或小时级。
- 允许秒级最终一致。
- 数据规模较小,适合全量常驻内存。

处理原则:

- 使用 immutable snapshot + `atomic.Pointer`。
- Pub/Sub 负责低延迟更新。
- 定时 revision checker 兜底漏消息。
- 没有 revision 变化时不做 HGETALL。
- 热路径不查 Redis、不加锁。
- 请求内尽量固定同一个 snapshot,但长流请求的冻结语义需单独定义(见 §11)。

### 4.3 身份权限缓存

数据:

- KeyMeta。
- LimitConfig。
- Balance 与 balance reason。
- Key-level effective policies。

性质:

- 每个请求只访问当前 key/scope。
- 全量数据可能大。
- revoke/update 需要较快生效。
- 不适合全量 atomic map 常驻。

处理原则:

- LRU/TTL cache。
- singleflight 防击穿。
- Pub/Sub 精准 invalidate。
- 缺失项可短 negative TTL,避免穿透。
- revoke/blocklist 在本地安全集合中优先判断。

当前 KeyMeta 主体能力已实现;后续优化重点是指标、失效覆盖和必要时调整 TTL。

### 4.4 实时准入计数与幂等状态

实时计数数据:

- RPM/TPM。
- budget pending/settled。
- concurrency lease。
- abuse counters。

性质:

- 每请求写。
- 需要全局原子性或明确 node-local 语义。
- 不能用普通 cache/snapshot 替代。

处理原则:

- Redis Lua/EVAL/lease。
- node protection 明确使用 local limiter。
- 每个计数必须 TTL 或 janitor 回收。
- fail-open/fail-closed 按业务语义明确。

幂等状态特殊处理:

- idempotency 是写一次、TTL 内读多次,不是 RPM/TPM 这类连续计数。
- 仍不进入 RuntimeSnapshot。
- 使用 Redis `SET NX` / request marker / cached response 语义。
- TTL 到期自然删除;delete/update 不走配置 reload。

### 4.5 运行时健康与调度 overlay

数据:

- key cooling。
- auth_degraded。
- ScopedCB state。
- latency shadow。
- routing override。
- model probing result。

性质:

- 秒级快变。
- 允许短暂陈旧。
- 影响调度/避障,不应污染控制面配置。

处理原则:

- 热路径读本地 snapshot。
- Pub/Sub 或 periodic pull 同步。
- TTL 自动恢复。
- admin status 与 runtime observation 分层合成 effective status。

当前代码已经基本按此模式运行。本文不建议把这些状态合并到 topology/credential snapshot,只建议在 planner 读取时批量化/bitmap 化以降低 per-key 调用成本。

### 4.6 请求局部与观测结算

请求局部数据:

- `RequestContext`。
- decoded `StandardRequest` / raw body refs。
- routing hints。
- `AttemptPlan`。
- reservations。

处理原则:

- request-local。
- 不进全局 cache。
- 避免跨请求共享 mutable map/slice。

观测结算数据:

- UsageEvent / RequestEvent / OpsEvent / RawBodyEvent。
- outbox。
- pending finalize ledger。

处理原则:

- 同步构建事实,异步或 bounded timeout 落地。
- 计费/结算类高可靠,debug/raw body 类可采样/降级。
- sink 失败不应无界阻塞主请求。

## 5. 方案一:分域 Atomic Snapshot

### 5.1 结构

按 domain 拆分 atomic snapshot:

```go
type TopologyStore struct {
    ptr atomic.Pointer[TopologySnapshot]
}

type CredentialStore struct {
    ptr atomic.Pointer[CredentialSnapshot]
}

type PlatformStore struct {
    ptr atomic.Pointer[PlatformSnapshot]
}

type SecurityStore struct {
    ptr atomic.Pointer[SecuritySnapshot]
}

type HealthStore struct {
    ptr atomic.Pointer[HealthSnapshot]
}
```

### 5.2 TopologySnapshot

```go
type TopologySnapshot struct {
    Revision int64
    BuiltAt  time.Time

    Models    map[string]RuntimeModel
    Routes    map[string][]RuntimeRoute
    Providers map[string]RuntimeProvider

    Aliases            map[string]string
    Fallbacks          map[string]string
    DefaultStrategies  map[string]string
    RoutePolicies      map[string]model.RoutePolicy
    ProviderValidation map[string]ProviderValidation
}
```

包含:

- model catalog。
- route config。
- provider info。
- alias/fallback/default strategy/default route policy。
- provider validation。
- model + route + provider join 后的 runtime route。

### 5.3 CredentialSnapshot

```go
type CredentialSnapshot struct {
    Revision int64
    BuiltAt  time.Time
    KeyPools map[string]RuntimeKeyPool
}

type RuntimeKeyPool struct {
    ProviderID string
    Strategy   string
    Keys       []RuntimePoolKey
}
```

包含:

- provider -> upstream keys。
- plaintext upstream key。
- key status / decrypt_failed reason。
- weight / priority。
- RPM/TPM limit。
- model whitelist。
- resolved key strategy。

明确排除:

- 不再新增或延续 account 维度索引。当前 `KeyPool.byAccount` 已是遗留维度,`PoolKey.AccountID` 不再参与路由;新 snapshot 不应暴露 `byAccount`。

### 5.4 初始化

```text
startup:
  Load static registries
  Redis LoadAll:
    HGETALL gw:model_catalog
    HGETALL gw:routes
    HGETALL gw:providers
    HGETALL gw:keypool_meta
    HGETALL gw:keypool:{provider}
    GET gw:platform:config
    SMEMBERS gw:revoked_keys
    SMEMBERS gw:ip_blocklist

  Build TopologySnapshot
  Build CredentialSnapshot(decrypt keys)
  Build PlatformSnapshot
  Build SecuritySnapshot
  Store snapshots atomically

  Start Pub/Sub subscribers
  Start periodic revision checker
  Start health/cooling/override workers
```

### 5.5 更新与删除

| 事件 | 处理 |
|---|---|
| model_catalog_update / model_route_update | HGET 单 model catalog + route,clone topology map,替换该 model,Store |
| model_delete / route_delete | clone topology map,删除 model/route/alias/fallback/policy,Store |
| provider_update | reload provider,validate,重建受影响 routes 或 full topology rebuild,Store |
| provider_delete | 删除 provider,过滤引用该 provider 的 routes,Store |
| keypool_update / keypool_entry_update | HGETALL provider pool + HGET meta,decrypt,替换 provider pool,Store |
| keypool_delete | 删除 provider pool,Store |
| platform_update | GET platform config,merge defaults,Store + PlatformApplier |
| security_update | SMEMBERS revoked/blocklist,Store 到独立安全集合;不触发 topology rebuild |

### 5.6 优缺点

优点:

- 与当前 `ConfigSubscriber` 的 topology/credential/platform/security domain 匹配。
- 改造成本中等。
- keypool 更新不会重建 topology。
- 热路径大部分读无锁。

缺点:

- 一个请求可能读到不同 domain 的不同 revision;这是当前代码已有状态。
- planner 需要同时读 topology + credential + platform + health。
- 跨 domain 强关联更新存在短暂不一致。

## 6. 方案二:统一 RuntimeSnapshot

### 6.1 结构

```go
type RuntimeStore struct {
    ptr atomic.Pointer[RuntimeSnapshot]
}

type RuntimeSnapshot struct {
    Revision RuntimeRevision
    BuiltAt  time.Time

    Models    map[string]RuntimeModel
    Routes    map[string][]RuntimeRoute
    Providers map[string]RuntimeProvider
    KeyPools  map[string]RuntimeKeyPool
    Platform  RuntimePlatformConfig

    // Security 不建议默认放入此 snapshot;见 §8/§10。

    Aliases            map[string]string
    Fallbacks          map[string]string
    DefaultStrategies  map[string]string
    RoutePolicies      map[string]model.RoutePolicy
    ProviderValidation map[string]ProviderValidation

    // Derived hot indexes.
    RoutesByModelProvider map[string][]RuntimeRoute
    KeysByProvider        map[string][]RuntimePoolKey
    StrategyByProvider    map[string]string
}

type RuntimeRevision struct {
    Topology   int64
    Credential int64
    Platform   int64
}
```

请求开始固定 snapshot:

```go
snap := runtimeStore.Load()
if snap == nil {
    // 目标态入口层应在 readiness 未通过时统一返回 503。
    // 当前部分 Resolve 路径可能表现为 400 model_not_found,见 Phase 3 startup 容错说明。
    return 503
}
rc.RuntimeSnapshot = snap
```

### 6.2 初始化

```text
startup:
  Redis LoadAll topology + credential + platform
  build full RuntimeSnapshot
  runtimeStore.Store(snapshot)
```

### 6.3 更新方式

有两种实现子方案:

**B1:copy current + replace changed domain**

```text
topology update:
  old := runtimeStore.Load()
  next := shallow clone old
  next.Models/Routes/Providers = rebuilt topology maps
  next.Revision.Topology = newRevision
  Store(next)
```

**B2:any changed revision -> full rebuild**

```text
revision changed:
  LoadAll topology + credential + platform
  build full RuntimeSnapshot
  Store(next)
```

B1 性能更好但代码复杂;B2 简单但 keypool 更新时也会重建 topology。

### 6.4 优缺点

优点:

- 请求内慢变数据天然版本一致。
- planner 只 Load 一次 snapshot。
- 可提前构建所有热路径索引。
- 最适合后续 Binding-Based Routing。

缺点:

- 改造成本最大。
- auth/planner/dispatch/transport 接口都要调整。
- security 不应默认放入此 snapshot,否则 key revoke/IP block 更新会触发全局 snapshot swap。
- snapshot 包含 plaintext upstream key,但安全风险等同现状;仍需严格禁止 debug/JSON/log 暴露。

## 7. 方案三:混合方案(推荐)

### 7.1 结构

RuntimeSnapshot 只承载慢变热读配置:

```go
type RuntimeSnapshot struct {
    Revision RuntimeRevision
    BuiltAt  time.Time

    Models    map[string]RuntimeModel
    Routes    map[string][]RuntimeRoute
    Providers map[string]RuntimeProvider
    KeyPools  map[string]RuntimeKeyPool
    Platform  RuntimePlatformConfig

    Aliases            map[string]string
    Fallbacks          map[string]string
    DefaultStrategies  map[string]string
    RoutePolicies      map[string]model.RoutePolicy
    ProviderValidation map[string]ProviderValidation
}
```

独立组件保留各自语义:

```go
type AuthRuntime struct {
    keyMetaCache *auth.RedisKeyMetaStore
    limitCache   *runtime.RedisLimitStore
    revokedKeys  atomic.Pointer[RevokedSnapshot]
    ipBlocklist  atomic.Pointer[IPBlockSnapshot]
    balanceGate  *auth.BalanceGate
}

type HealthRuntime struct {
    scopedCB      *runtime.ScopedCB
    cooling       *runtime.KeyPoolState
    authHealth    *runtime.AuthHealth
    overrideCache *routing.OverrideCache
    latencyShadow *routing.InMemoryClusterShadow
}
```

### 7.2 生命周期

RuntimeSnapshot:

```text
init:
  Redis full load -> build immutable snapshot -> atomic store

update:
  Pub/Sub -> check revision -> pull latest Redis row/domain
  -> build new snapshot -> atomic store

delete:
  Pub/Sub delete -> remove from new snapshot -> atomic store
  missed delete -> revision checker full refresh/audit 收敛

hot path:
  snapshot.Load()
  map lookup only
  no Redis
  no mutex
```

KeyMeta:

```text
init:
  empty LRU

read:
  LRU hit -> return
  miss -> singleflight HGET gw:keymeta -> parse -> cache

update:
  key_update -> invalidate key hash
  key_update_bulk -> invalidate all or listed hashes

delete:
  key_delete/key_revoke -> invalidate
  revoked set blocks before KeyMeta

hot path:
  mostly LRU hit; miss bounded Redis
```

Revoked/blocklist:

```text
init:
  SMEMBERS -> atomic set

update:
  security_update -> SMEMBERS -> atomic replace

delete:
  removed from Redis set -> next security reload disappears

hot path:
  local set lookup
```

Realtime counters:

```text
init:
  no preload

read/write:
  Redis atomic operation or local limiter

delete:
  TTL / settle / janitor

hot path:
  Redis is expected, not fallback
```

Health overlay:

```text
init:
  load Redis snapshot where needed

update:
  Pub/Sub or periodic pull

delete:
  TTL expiry or admin clear

hot path:
  local snapshot lookup
```

### 7.3 为什么推荐混合方案

不是所有数据都适合塞进一个全局 snapshot:

- KeyMeta 数量可能大,且每次只访问当前 key,适合 LRU。
- Balance 强一致要求更高,默认应 Redis 权威;有精准 invalidate 后再开短 TTL。
- Rate/budget/concurrency 是实时计数,不能 snapshot。
- CB/cooling/auth_degraded 是运行时健康,不应污染控制面配置。
- Event/outbox 是请求产物,不属于配置数据。

混合方案保留统一 RuntimeSnapshot 的热路径优势,同时避免把不同一致性语义的数据强行塞进同一个机制。

### 7.4 方案三的收益、风险与质量边界

方案三不是“折中后什么都做一点”,而是按数据一致性语义拆分:

- **慢变配置** 进 RuntimeSnapshot:models/routes/providers/keypool/platform/bindings/policy-derived metadata。
- **身份权限热读** 继续 KeyMeta LRU/TTL/singleflight/invalidate。
- **强一致计数** 继续 Redis/Lua/lease。
- **安全撤销** 继续独立 atomic set,不和慢变配置同 snapshot。
- **运行时健康** 继续 RuntimeStateView/本地 overlay。

#### 7.4.1 主要收益

| 收益 | 具体表现 | 价值 |
|---|---|---|
| 热路径稳定 | planner 读取慢变配置变成一次 snapshot load + map/index lookup | 降低锁竞争、TTL miss、Redis fallback 对 p99 的影响 |
| 请求内一致 | 同一请求固定慢变 RuntimeSnapshot | 避免 route/provider/keypool/binding 跨版本组合 |
| 改造可控 | 不重写 KeyMeta、rate、budget、CB 等已经合适的机制 | 避免方案二式大范围重构 |
| 与 binding cutover 对齐 | snapshot build 期可预编译 BindingIndex / TranslationMatrix / KeyPool index | 支撑 provider+model+protocol+policy 组合选择 |
| 回滚可行 | 每个阶段可保留旧读路径或 last-good snapshot | 出问题可按域回退,不需要一次性推倒 |

#### 7.4.2 改动范围

| 阶段 | 主要改动 | 不改动 |
|---|---|---|
| Phase 1 | ProviderRegistry TTL=0、观测指标、snapshot resident/SSE 持有指标 | 不改 planner 主链路 |
| Phase 2 | periodic refresh revision-first、domain hash/audit compare、Pub/Sub 只作为 invalidation hint | 不删除 periodic refresh |
| Phase 3 | ModelCatalog immutable atomic snapshot、清理 missFallback/allModelsFallback 热路径语义 | 不改 KeyMeta/计数/安全撤销 |
| Phase 4 | KeyPoolSnapshot + 选择器无原地修改 + 多索引预编译 | 不把 key 写死进 provider |
| Phase 5 | request-level RuntimeSnapshot、AttemptCandidate 预编译引用 provider/keypool/binding/policy indices | 不把 RevokedKeys/IPBlocklist/实时计数并入慢变 snapshot |

#### 7.4.3 核心风险

| 风险 | 说明 | 是否可控 | 控制方式 |
|---|---|---|---|
| 多 publisher revision 乱序 | 高 revision 事件先到、低 revision 事件后到时,低 revision 事件会被 stale check 丢弃;若高 revision 只触发窄 reload,低 revision 对应的其它对象可能短期未加载 | 可控,但不是严格实时 | Pub/Sub 仅作 hint;高 revision 尽量触发足够覆盖范围的 reload; periodic full refresh/hash audit 兜底;后续用 snapshot_epoch/active pointer 收窄窗口 |
| 跨 domain 混合版本 | topology/credential/platform/security 分域推进,短时间可能组合不同 revision | 可控 | 请求记录 `snapshot_revisions`;Phase 5 固定请求级 snapshot;跨域强切用 epoch manifest |
| Phase 3 测试面大 | ModelCatalog fixture 分布广,空快照/fallback 预期会变 | 可控但耗时 | 2-4 周估时;先 golden/replay,再改 fixture;双读 compare |
| Startup Redis 不可用 | 空 catalog 可能表现为 400 model_not_found,不是天然 503 | 可控 | LoadAll 60s 同步重试 + readiness gate + periodic 自愈 |
| SSE 长流持有旧 snapshot | 长流期间旧 snapshot 不能释放 | 可控 | 5 分钟 StreamTimeout 上限 + resident/holding 指标 + drain endpoint |
| plaintext key 生命周期 | KeyPoolSnapshot 会持有 upstream plaintext key | 与现状同级风险 | `json:"-"`;禁止 debug/log/trace 暴露;trace 只记 key hash |
| PlatformApplier 过度重构 | 完全 pull 化会放大到 8-12 人天且回滚困难 | 可控 | 本轮只做低成本并行/读取路径,不做全 pull 重写 |

#### 7.4.4 质量保证

每个阶段进入下一阶段前必须满足:

- **双轨 compare**:新 snapshot/index 构建后与旧路径对同一 Redis 输入做离线/影子 compare,差异进入 reject_summary。
- **golden replay**:覆盖 provider route、key whitelist、BYOK、binding、policy overlay、fallback、delete、startup empty 等场景。
- **last-good snapshot**:新 snapshot build/validate 失败时不替换当前 snapshot,实例保持旧版本继续服务并打告警。
- **readiness gate**:启动全量加载失败不进入 ready;运行期连续 refresh 失败超过阈值时进入 degraded/readiness false 策略。
- **指标门槛**:上线前必须有 `redis_ops_total{purpose=...}`、`gateway_snapshot_versions_resident`、`gateway_sse_streams_holding_snapshot`、`gateway_inflight_streams`、snapshot build 成败/耗时指标。
- **灰度开关**:按实例/环境启用 atomic snapshot 与 request snapshot;支持快速切回旧路径。
- **审计事件**:DecisionTrace/usage 至少记录 `snapshot_revisions` 或 `snapshot_epoch + domain revisions`,便于解释同一时刻不同实例的选择差异。

## 8. 三种方案对比

| 维度 | 方案一:分域 Atomic | 方案二:统一 RuntimeSnapshot | 方案三:混合方案 |
|---|---|---|---|
| 热路径性能 | 高 | 最高 | 很高 |
| 请求内版本一致性 | 中,跨域可能不一致 | 最高 | 高,慢变数据一致 |
| 改造成本 | 中 | 高 | 中高 |
| 实施风险 | 低中 | 高 | 中 |
| keypool 更新成本 | 低,只换 credential | 取决于实现 | 低或中 |
| topology 更新成本 | 中 | 中高 | 中 |
| KeyMeta 处理 | 独立 cache | 仍需独立 cache | 独立 cache |
| 实时计数处理 | Redis/local 独立 | Redis/local 独立 | Redis/local 独立 |
| 运行时健康处理 | 独立 snapshot | 不建议全塞入 | 独立 snapshot |
| Security update 影响 | 独立 security store | 若放入会触发全局 swap | 独立 atomic set |
| 与当前代码匹配度 | 高 | 中 | 中高:慢变域分立基础已具备,缺统一 snapshot 容器与 epoch 协议 |
| 长期架构清晰度 | 中 | 高 | 高 |
| 回滚复杂度 | 低 | 高 | 中 |
| 测试改造范围 | 中 | 高 | 中高 |
| admindebug 影响 | 低 | 高 | 中 |
| 多实例 Pub/Sub 乱序容忍 | 依赖 periodic refresh | 依赖 snapshot epoch/refresh | 依赖 periodic refresh + snapshot epoch |
| 估算 LOC | ~500 | ~2000 | ~700 |

说明:方案二/三的“请求内版本一致性”只覆盖慢变配置域。`RevokedKeys/IPBlocklist`、KeyMeta、balance、实时计数、health overlay 仍按各自一致性语义独立更新,不会也不应与 RuntimeSnapshot 做强原子集合。

## 9. 决策依据

### 9.1 是否全量可常驻内存

适合 atomic map:

- models。
- routes。
- providers。
- platform config。
- keypool。
- strategy。
- provider bindings / validation。
- revoked/blocklist,如果规模可控,但建议独立 atomic set。

不适合全量 atomic map:

- KeyMeta,如果客户 key 数量大。
- idempotency records。
- budget/rate/concurrency counters。
- event/outbox payload。

### 9.2 是否每个请求都高频读

每个请求高频读且低频变更 -> snapshot:

- routes。
- providers。
- keypool。
- platform defaults。
- strategy。
- protocol/binding metadata。

只读当前 key/scope -> cache:

- KeyMeta。
- limit config。
- balance reason。

### 9.3 是否允许短暂陈旧

允许秒级陈旧:

- route topology。
- provider config。
- keypool。
- runtime health。
- strategy。

不太允许陈旧:

- key revoke。
- balance exhausted。
- abuse ban。
- idempotency。

### 9.4 是否需要 Redis 原子性

需要原子性的数据不能 snapshot:

- RPM/TPM。
- budget reserve/settle。
- concurrency lease。
- idempotency SET NX。

### 9.5 是否安全敏感

plaintext upstream key 当前已经在 `model.PoolKey.Plaintext` 中流通。进入 RuntimeSnapshot 是 lifecycle/routing 结构变化,不是新增安全面。仍需遵守:

- 不 JSON marshal。
- 不 admindebug 输出。
- 不 event/log 输出。
- snapshot 发布后 immutable。
- reload 后旧 snapshot 只交给 GC。

client KeyMeta 同样敏感,但更适合 LRU cache。

## 10. RuntimeProvider 与 binding-based routing 的 snapshot 表达

本节与 `docs/2026-05-27-binding-based-routing-redesign.md` §22 对齐:binding 字段、`ResolvedBinding`、`ProtocolSpec`、`TranslatorSpec` 的权威语义以 binding 文档为准;本文只说明这些派生数据放进 RuntimeSnapshot 的生命周期位置。

PR-22AN 当前通过 `ProviderInfo.ApiTypes []string` + `providerprofile.ResolveAPITypeSpec` + planner `resolveBinding` 在请求期决定 `ResolvedApiType`。引入 RuntimeSnapshot 后,应把可预计算部分前移到 snapshot 构建期。

目标结构:

```go
type RuntimeProvider struct {
    ID      string
    Code    string
    Name    string
    BaseURL string
    Status  string

    // Legacy view. bindings-only cutover 后仅限 legacy_compat / rollback / audit 使用。
    ApiTypes []string

    // Legacy specs, keyed by api_type. Phase E 后 gateway 热路径不读取。
    ApiTypeSpecs map[string]RuntimeAPITypeSpec

    // Binding-based view. protocol-bindings-only cutover 后必填。
    ProtocolBindings []RuntimeProtocolBinding
    BindingIndex *CompiledBindingIndex
}

type RuntimeAPITypeSpec struct {
    ApiType            string
    UpstreamProtocol   string
    BundleKey          string
    DefaultAuthType    string
    OutboundPathPrefix string
}
```

规则:

- snapshot 构建期解析所有 legacy `ApiTypes` 对应 spec;unknown api_type 在 provider validation 阶段拒绝该 provider。
- protocol-bindings-only cutover 后 `ProtocolBindings` 必填,`ApiTypes` 不再作为 runtime routing 输入;其生命周期跟随 binding 文档 §16 Phase E 删除 legacy 代码与契约。
- planner 请求期只做 `BindingIndex` / `ProtocolRegistry` / `TranslationMatrix` lookup,不再调用 providerprofile builder 链。
- `BundleKey` 是 legacy providerprofile 的 bundle 表达;binding-based routing 目标态使用 `ProtocolRegistry.codec` / `TranslationMatrix` 表达同一事实。两者在过渡期可并存,但新逻辑不应再扩展 `BundleKey`。
- build failure 策略与 binding 文档保持一致:单个 provider binding/spec 校验失败时,该 provider 不进入可路由集合;全局 registry 缺失或所有 provider 不可用时 readiness fail。
- RuntimeProvider 不持有 account 维度。

Publisher schema 前置条件:

- gateway Phase E 删除 legacy `ApiTypes` runtime 路径之前,publisher 必须已经支持 `protocol_bindings[]` DTO / wire struct / validator dry-run,且能在 strict 模式下拒绝 legacy `api_type/api_types`。
- 过渡期 gateway loader 需要双读:收到只有 `api_types` 的 v1 record 时走 `RuntimeAPITypeSpec` 兼容路径;收到 `protocol_bindings[]` 的 v2 record 时构建 `ProtocolBindings` / `BindingIndex`。
- protocol-bindings-only cutover 后,active provider snapshot 不应再包含 `api_types` key;若为了回滚短期保留,也只能进入 audit/rollback 元数据,不能作为 planner 输入。
- 该 cross-repo 前置属于 Binding 文档 §16 Phase A/D 的门禁,也是本文 Phase 5 request-level RuntimeSnapshot 前置。否则 gateway 侧把 `ProtocolBindings` 设为必填会被当前 publisher `provider_validate.go` 的 `api_types` hard-require 卡住。

## 11. SSE 长流的 snapshot 生命周期

请求级固定 snapshot 对普通非流请求收益明确,但 SSE 长流可能持续几十秒到数分钟。期间可能发生:

- key rotation。
- admin disabled 某 upstream key。
- provider status disabled。
- auth_degraded/cooling/CB 状态变化。

需要明确语义。

### 11.1 选择 A:请求开始冻结慢变 snapshot(推荐)

规则:

- 一旦 AttemptPlan 生成,本次请求使用该 snapshot/plan 到结束。
- key rotation/admin disabled 不主动中断已建立的 upstream 请求。
- 如果上游因 key 被吊销返回 401/403,按现有 auth_degraded/CB/重试逻辑处理后续请求。
- runtime health overlay 可以在 attempt 间重新读取,但已发出的单个 upstream request 不被中途改写。

优点:

- 请求行为可预测。
- 避免流中途切换 key/provider 带来的响应不一致。
- 与当前大多数 HTTP client/transport 语义一致。

缺点:

- admin 禁用 key 后,已经在途的长流可能继续使用旧 key 直到结束或上游拒绝。

### 11.2 选择 B:长流中途感知最新状态

规则:

- SSE loop 周期检查 key/provider 是否仍 enabled。
- 若禁用则主动断开或标记失败。

优点:

- admin 操作更快影响在途请求。

缺点:

- 实现复杂。
- 容易破坏用户长流体验。
- 与上游已建立 HTTP 请求的取消语义耦合。

本文建议选择 A。需要在文档和事件中记录 `snapshot_revisions` 与 `attempt_plan_key_id`,让排障能解释“请求开始时 key 仍有效”。

当前平台配置里的 `StreamTimeoutMs=300000` 意味着 SSE 长流默认有 5 分钟硬上限。选择 A 的旧 snapshot 持有窗口因此不是无限期;但实现仍必须补观测和紧急逃生口:

- `gateway_inflight_streams{provider_id,upstream_key_id}` gauge。
- `gateway_snapshot_versions_resident` gauge。
- `gateway_sse_streams_holding_snapshot{snapshot_epoch}` gauge 或 sampled event。
- `POST /admin/streams/drain?upstream_key_id=...` 或等价 admindebug/admin endpoint,用于紧急 drain 指定上游 key 的在途流。

## 12. ModelCatalog fallback 的 atomic 化清理

当前 ModelCatalog 有三类 fallback:

- `missFallback`:单模型 miss 后 Redis HGET。
- `allModelsFallback`:AllModels 空快照后 Redis LoadAll。
- `auditFetcher`:枚举 Redis routes 后删除本地多余项。

如果 Phase 3 将 ModelCatalog 内部切到 immutable atomic snapshot,语义应调整:

- 正常 `Resolve` 不再触发 Redis miss fallback;内存 snapshot 是当前 committed view。
- `AllModels` 不再需要空快照 fallback;空就是当前 snapshot 确认空或未 ready。
- delete 收敛依赖 Pub/Sub delete + revision-first full refresh。
- auditFetcher 可保留为低频对账/告警,但不作为热路径数据来源。

因此 Phase 3 工作量不仅是替换 map 存储,还包括清理 fallback 语义与相关测试。

## 13. 推荐落地路线

### Phase 1:立即可做(<1 天)

1. ProviderRegistry 取消 TTL:

- 将 `providerRegistryCacheTTL` 改为 `0`。
- 与 `modelCatalogCacheTTL = 0` 对齐。
- miss fallback 只作为异常兜底。

收益:消除 provider cache 过期导致的 planner 热路径 Redis fallback。风险低。

### Phase 2:本周可做(3-4 天)

2. periodic refresh 真正 revision-first:

```text
every 30s:
  load revisions
  if revisions <= local:
      return
  else:
      reload changed domains
```

当前代码是在 `LoadAll` 后才 `shouldSkipRefresh(after)`,没有减少 Redis 背景 HGETALL。应把比较提前到 LoadAll 前。

revision-first 有两个模式:

- **safe 模式**:revision 只用于减少常规 HGETALL;仍保留 periodic full refresh/hash audit。当前多 publisher 无 leader lease 且 gateway 存在 per-model / per-provider-keypool 窄 reload 时只能上 safe 模式。
- **strict 模式**:完全依赖 revision 判断跳过 reload。该模式的前置是 publisher 单实例写入、或 publisher outbox worker 加 leader lease / 顺序化发布,并且 gateway 收到较新 revision 时必须执行覆盖该 domain 的 authoritative reload,否则低 revision 窄事件被 stale skip 后仍可能遗漏其它对象。

因此 Phase 2 不应承诺删除 full audit。若要进入 strict,需要 publisher 侧先补 `SETNX`/lease 或等价单 writer 机制。

3. Redis 访问和 snapshot/SSE memory 指标:

```text
redis_ops_total{purpose="config_revision"}
redis_ops_total{purpose="config_fallback"}
redis_ops_total{purpose="keymeta"}
redis_ops_total{purpose="balance"}
redis_ops_total{purpose="rate_limit"}
redis_ops_total{purpose="budget"}
redis_ops_total{purpose="event_sink"}
gateway_snapshot_versions_resident
gateway_sse_streams_holding_snapshot
gateway_inflight_streams{provider_id,upstream_key_id}
```

snapshot resident / SSE 持有指标应在 Phase 1 先落地,不要等到请求级 RuntimeSnapshot 完成后才补;否则无法验证长流是否导致旧 snapshot 永驻。

### Phase 3:下个月(2-4 周)

4. ModelCatalog atomic snapshot:

- `TTLCache` -> `atomic.Pointer[map[string][]ModelRoute]` 或 `TopologySnapshot`。
- `SwapModels` / `SwapRouting` 改为构造完整新 map 后单次 Store。
- 消除 Purge -> Put 空窗。
- 清理 `missFallback` / `allModelsFallback` 的热路径数据来源语义。
- `auditFetcher` 降级为低频对账。

收益最大:减少热路径 Redis fallback,消除 topology commit 空窗。

估时说明:该阶段不只是替换 map 存储。当前 `NewModelCatalog` / `InjectSingleModel` / `SwapModels` / `SwapRouting` 等测试 fixture 分布在约 56 个 Go 测试文件中,需要同步改造 fallback 语义和空快照预期;按 2-4 周估算更现实。

Startup Redis 不可用容错:

- `LoadAll` 初始化建议同步重试,总预算 60s 左右。
- 预算耗尽仍失败时不应把空 catalog 当作健康服务;应依赖 readiness gate 保持 not ready,并由 30s periodic refresh 自愈。
- 现状若 `Resolve` 在空 catalog 下返回 model not found,外部可能表现为 HTTP 400 `model_not_found`,不是文档曾经假设的 503。文案和错误映射要按实际行为修正,或在 readiness 未通过时由入口层统一返回 503。

### Phase 4:下个月

5. KeyPool atomic snapshot:

```go
type KeyPool struct {
    ptr atomic.Pointer[KeyPoolSnapshot]
}
```

要求:

- planner 读 keypool 无锁。
- selector 不原地修改 keys slice。
- filter 用 index slice 或复制候选。
- reload 构建完整 `KeyPoolSnapshot` 后 Store。
- 不再保留 account 维度。

### Phase 4.5:Observability & Escape Hatch(Phase 5 前置)

Phase 5 要把慢变配置固定到 request-level RuntimeSnapshot,必须先能观测旧 snapshot 是否被长流持有,也必须有紧急 drain 手段。以下是 Phase 5 前置 deliverable,不能只停留在 §11 风险描述:

- `gateway_snapshot_versions_resident` gauge:当前进程仍被引用的 snapshot/epoch 数量。
- `gateway_sse_streams_holding_snapshot{snapshot_epoch}` gauge 或 sampled event:按 epoch 统计长流持有情况。
- `gateway_inflight_streams{provider_id,upstream_key_id}` gauge:按 provider/key 统计在途 stream。
- `POST /admin/streams/drain?upstream_key_id=...` 或等价 admindebug/admin endpoint:紧急 drain 指定上游 key 的在途流,用于 key 泄露、上游封禁、错误路由时快速止血。

成功标准:

- 能证明旧 snapshot 在 `StreamTimeoutMs=300000` 上限后被释放。
- drain 后新请求不再选择被 drain 的 upstream key;已有流按策略完成、超时或被显式关闭。
- 指标维度不能暴露 plaintext key,只能使用 key hash / upstream_key_id / provider_id。

### Phase 5:季度级

6. 请求级 RuntimeSnapshot + 跨 domain 一致性:

- 请求开始固定 `RuntimeSnapshot`。
- planner/dispatch/transport 逐步改为从 snapshot 取慢变配置。
- 事件记录 `snapshot_revisions` 或 `snapshot_epoch + domain revisions`。
- SSE 长流选择“冻结慢变 snapshot,不中途主动切换”。
- RuntimeProvider 加入预解析 `ApiTypeSpecs` / future `ProtocolBindings`。

Cutover atomicity: `snapshot_epoch` / `active_epoch`

Binding / protocol-bindings-only cutover 需要比普通分域 revision 更强的一次性可见性。建议引入:

```text
gw:snapshot:active_epoch                  # string/uint64,当前生效 epoch pointer
gw:snapshot:{epoch}:manifest              # JSON,包含 schema_version/domain revisions/hashes/build versions
gw:snapshot:{epoch}:providers             # Hash/String,该 epoch 的 provider payload
gw:snapshot:{epoch}:routes                # Hash/String,该 epoch 的 route payload
gw:snapshot:{epoch}:keypool               # Hash/String,该 epoch 的 keypool payload
gw:snapshot:{epoch}:platform              # JSON,该 epoch 的 platform config
```

Go 侧最小类型:

```go
type SnapshotEpoch uint64

type RuntimeRevision struct {
    Epoch      SnapshotEpoch
    Topology   int64
    Credential int64
    Platform   int64
    Security   int64
}

type RuntimeSnapshot struct {
    Epoch     SnapshotEpoch
    Revision  RuntimeRevision
    Manifest  SnapshotManifest
    BuiltAt   time.Time
    Providers map[string]RuntimeProvider
    Routes    map[string][]RuntimeRoute
    KeyPools  map[string]RuntimeKeyPool
    Platform  RuntimePlatformConfig
}
```

写入规则:

1. publisher/admin-sync 先把新 epoch 的所有 domain 写到 staging key。
2. validator 读取 staging epoch,校验 provider/route/keypool/policy/platform/domain hash/whole snapshot hash。
3. 校验通过后只原子切 `gw:snapshot:active_epoch`,并 PUBLISH `snapshot_epoch_update{epoch}`。
4. gateway 收到 Pub/Sub 或 periodic refresh 发现 active epoch 变化后,读取 manifest 与所有 domain,本地 validator 通过才 build new `RuntimeSnapshot` 并 atomic store。
5. 任一实例 build/validate 失败时不切本地 pointer,继续服务 last-good snapshot 并告警;其它实例可先切到新 epoch,形成短暂 split-brain,由 readiness/alert 处理。
6. 回滚只切回 old active_epoch 并发布事件,不要求逐个 Redis hash 回写。

切换时序:

```text
publisher/admin-sync:
  write gw:snapshot:{new_epoch}:*
  validate staging epoch
  SET gw:snapshot:active_epoch new_epoch
  PUBLISH snapshot_epoch_update new_epoch

gateway instance:
  receive event or poll active_epoch
  if active_epoch == local_epoch: return
  load manifest + domains for active_epoch
  validate hashes/schema/provider-route-keypool consistency
  build RuntimeSnapshot{Epoch: active_epoch}
  atomic.Store(snapshot)
  emit snapshot_epoch_loaded / snapshot_epoch_rejected
```

这不是两阶段提交。gateway 实例之间不等待互相 ack;一致性目标是“active epoch 原子可见 + 单实例 last-good fail closed + 秒级最终收敛”。如果未来需要所有实例同时切换,需要额外引入 coordinator/ack quorum,不在本文 Phase 5 范围。

这解决的是“生产 cutover 一次性生效”。日常单 domain 小变更仍可继续使用 domain revision + Pub/Sub hint + periodic refresh,不要求每次都生成全量 epoch。

Phase 5 跨实例一致性补充:

- `snapshot_revision` 不应是单数。RuntimeSnapshot 事件、trace、usage 应使用 `snapshot_revisions={topology,credential,platform,security}` 或 `snapshot_epoch + domain revisions`。
- Pub/Sub 抵达时差会造成实例间短暂 split-brain;这是允许秒级最终一致的设计前提,必须由 periodic refresh 和 last-good snapshot 兜底。
- periodic refresh 建议加入 jitter:基础 30s + `hash(pod_id) % 5s`,避免多实例同时 HGETALL/GET 放大 Redis 峰值。
- publisher 切换/大批量发布时需要 quiesce/freeze 机制,避免 snapshot cutover 期间继续产生新 revision。
- Responses session affinity 跨滚动升级要带 binding/schema 版本信息;新实例无法识别旧 binding 版本时应显式失败或走兼容路径,不能自由重路由。

### 不建议做

- 不把 RevokedKeys / IPBlocklist 塞进统一 RuntimeSnapshot。它们更新频率和一致性语义不同,应保持独立 atomic set。
- 不把 KeyMeta 全量塞进 RuntimeSnapshot。KeyMeta 继续 LRU/TTL + invalidate。
- 不把 rate/budget/concurrency 计数 snapshot 化。

## 14. 最终建议

采用 **方案三:混合方案**。其中 PlatformApplier 不建议在本轮大改:wire_runtime 多数 hook 仍保留现状,只让 snapshot 与 applier 并行,先改低成本的 SetPlatformHook/平台配置读取路径,避免把 Phase 5 扩成 8-12 人天的大重构。

最终形态:

1. RuntimeSnapshot 承载慢变热读数据:
   - models。
   - routes。
   - providers。
   - platform config。
   - upstream keypool。
   - strategy。
   - provider validation。
   - future bindings/protocol-derived effective metadata。

2. KeyMeta 保持 cache:
   - 已有 LRU + TTL + singleflight + invalidate + negative cache。
   - 后续补指标与失效覆盖。

3. Balance 默认 Redis 权威:
   - 高 Redis 压力时可启用短 TTL。
   - 前提是有精准 invalidate。

4. RevokedKeys/IPBlocklist 用独立 atomic set:
   - security_update 全量替换。
   - auth chain 最早阶段读取本地 set。

5. Rate/Budget/Concurrency 继续 Redis 原子:
   - 优化方向是 Lua 合并、减少 RTT、slot 拆分,不是 cache。

6. CB/Cooling/AuthDegraded 用本地 runtime snapshot:
   - 当前已基本实现。
   - 后续优化 planner 批量读取 health bitmap。

决策理由:

- 慢变热读配置规模小、读频高、写频低、允许秒级最终一致,最适合 atomic immutable snapshot。
- KeyMeta/Balance/实时计数/健康状态的一致性和规模特征不同,不能强行套同一种机制。
- 混合方案能先落低风险性能优化,再逐步收敛到请求级 RuntimeSnapshot,与当前代码结构最匹配。
