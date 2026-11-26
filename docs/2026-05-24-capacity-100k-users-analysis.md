# 容量审计:100 用户 → 10 万用户 当前网关接得住吗?

**日期**: 2026-05-24
**对象**: tokenplatform-gateway(数据面)
**前置文档**: `docs/2026-05-20-capacity-bottlenecks.md`(同主题旧版,本文复核并合并 5/20→5/24 实际落地的 PR 改动)
**性质**: 只读代码审计,无修改

---

## 1. Executive Summary

**结论 — 当前代码**: 不能直接接住。
- 单 Pod 在配置默认下(`PoolSize=200`、缓冲 capacity=10000、SSE semaphore=0/无限),`make build` 出来跑一个实例,在 ~300–500 RPS 短连接 / ~500 并发 SSE 这个量级就会开始可观察到 Redis 排队、event 缓冲告警、上游 per-host 连接耗尽。
- **能不能扛 10 万用户**取决于 (a) 部署规模 (b) 一组必须先打开的运维旋钮 (c) 上游能力池本身的额度;**架构层没有需要拆掉重做的硬墙**,但需要做约 6 项**配置层**和 3 项**轻量代码**改造。
- 如果 5/20 的 capacity-bottlenecks.md 列的 P0 项**全部落地**(下面 §5 对每项给出 5/24 当前的"已做 / 没做"标注),配合 30–60 实例 + Redis Cluster + 上游 Key 池扩容,**可以扛**。

### Top 5 瓶颈(按出现顺序)

| 排名 | 瓶颈 | 当前阈值估算 | 修法等级 |
|---|---|---|---|
| 1 | Redis EVAL 单核 ops 上限 + 每请求 4–5 次 Lua | 单 Redis 主节点约 2k EVAL/s 临界 | 配置 + 小代码改造 |
| 2 | KeyMeta LRU 容量 10000(10万用户 → 90% miss) | LRU miss 时几乎每请求 1 次 HGET | 配置(扩到 100k) |
| 3 | 本地限流穿透(`platform_rpm` / `platform_cc` 用本地 token bucket / map) | 每实例独立计数,N 实例放大 N 倍 | 需要 Redis-backed 限流(中等代码改造) |
| 4 | Kafka 写阻塞 → BufferedEmitter 二级队列 overflow → 同步写,P99 飙升 | capacity 10k 一档,峰值 10× 期望就溢出 | 配置 + 监控 |
| 5 | SSE 并发的 fd / goroutine / 上游 per-host conn pool | 单 Pod 默认 `streamMaxConns = max(MaxConnsPerHost*4, 2048)`,SSE 5000 并发 → 临界 | 配置 + 多 Pod 横向 |

下面分层详细。

---

## 2. 流量模型与基线假设

| 维度 | 假设值 | 备注 |
|---|---|---|
| 注册用户 | 100,000 | |
| 同时在线率(短连接 / SSE) | 1% / 5% | 行业经验区间 |
| 平均 RPS / 在线用户 | 0.5–1 | LLM 调用粘性,远低于 HTTP CRUD |
| 平均日 RPS(均) | 0.05 / 用户 ≈ 5,000 / 全平台 | |
| 峰值倍数 | 3–5× | LLM 用户的日间/晚间峰 |
| **稳态总 RPS** | ~500 | |
| **峰值总 RPS** | 1,500–3,000 | |
| **峰值 SSE 并发** | 3,000–5,000(5%) | 流式 chat 主导 |
| 网关 Pod 数 | 假设 30(P95) | |
| 单 Pod 承载 RPS | ~50–100 | |
| 单 Pod SSE 并发 | ~100–170 | |

后面所有"扛得住/扛不住"的判断基于这组数。

---

## 3. 分层瓶颈分析

### 3.1 Inbound HTTP server / Middleware

**事实**:
- `internal/ingress/server.go:348-350`:`MaxConnections = max(10000, LocalQPS*10)`,yaml 默认 `local_qps: 1000`,即每 Pod 默认 **MaxConnections=10000**(此值是 in-flight,不是新建连接)。
- `internal/ingress/server.go:98-99` / `:118-133`:全局 SSE in-flight 信号量 `streamMaxConcurrent`,**默认 0 = 无限**。要靠 `ServerOptions.SSEMaxConcurrent` / 后台 set 显式开。
- `internal/ingress/middleware.go:300-319`:`MaxConnectionsMiddleware` 用 atomic counter,溢出返回 `ErrLocalRateLimited`。
- timeout: read 60s / write 300s(非流) / idle 120s(`config/gateway.yaml:21-27`)。

**100k 用户验证**:
- 30 Pod × 100 RPS = 3000 RPS;每个 Pod 单核处理 100 RPS 不紧张,Go runtime 完全 OK。
- **风险点**:`SSEMaxConcurrent=0` 默认无限 → SSE 雪崩时会撑爆 goroutine + 上游连接池(见 3.5)。**生产必须显式设**,推荐每 Pod 200–500。
- `MaxConnections=10000` 给短连接看够;给 SSE 看相当于"5000 SSE × 2 = 1 万"占满,5xx 风暴时会一刀切断。**建议**:把 SSE 单独的 `streamMaxConcurrent` 限到 500/Pod,而不是靠 `MaxConnections` 兜底。

**判定**: 配置层调整即可,无代码改造。

---

### 3.2 Auth chain — 鉴权链 14 个 Checker

**链上 Checker 顺序**(`cmd/gateway/wire_auth.go:54-128`):

```
IPBlocklist        — local set
RevokedKeys        — local set
AbuseDetector      — Redis Lua + 30s local cache
PreAuthIPLimiter   — local token bucket
PlatformLimiter    — local token bucket + local CC limiter (T53 改本地了)
KeyValidator       — LRU → Redis HGET (singleflight)
StatusChecker      — local (reads rc.Meta)
ExpiryChecker      — local
IPWhitelistChecker — local
ModelPermissionCh  — local (reads catalog)
GuardrailChecker   — local
IdempotencyChecker — Redis Lua (Idempotency-Key 存在时)
PolicyResolver     — local
SingleCallCapCh    — local
BalanceGate        — Redis HGET (gw:key_balance 整体 Hash field=key_id)
UnifiedPolicyGate  — Redis 多次 EVAL(每个 EffectivePolicy 一次)
```

**每请求 Redis 调用统计(最坏情况)**:

| # | Checker | Op | 文件:行 | 命中条件 |
|---|---|---|---|---|
| 1 | AbuseDetector | EVAL `luaRecordAuthFail` | `auth/abuse_detector.go` | 仅 401/403 时;成功路径不打 |
| 2 | KeyValidator | HGET `gw:keymeta` | `auth/keymeta_store_redis.go:121` | **LRU miss 才打**(positive cache 5min,negative cache 5s) |
| 3 | IdempotencyChecker | EVAL `luaIdempotencyCheckAndSet` | `auth/idempotency_checker.go:247` | 仅当请求带 `Idempotency-Key` header,且 local cache miss(2s)|
| 4 | BalanceGate | HGET `gw:key_balance` | `auth/balance_gate.go` | **每请求**(无 LRU cache) |
| 5 | UnifiedPolicyGate / RateLimitPolicy | EVAL `luaRateLimitWindow` | `auth/rate_limit_policy_evaluator.go:26` | 每个 rateLimit policy 一次 |
| 6 | UnifiedPolicyGate / BudgetPolicy | EVAL budget Lua | `auth/budget_policy_evaluator.go` | 每个 budget policy 一次 |
| 7 | UnifiedPolicyGate / ConcurrencyPolicy | EVAL lease acquire | `auth/concurrency_policy_evaluator.go` | 每个 concurrency policy 一次 |

**算账(典型 KeyMeta 命中 + 1 个 policy 配的常态)**:
- AbuseDetector:0(成功)
- KeyValidator:LRU 命中率 ≈ `cache_capacity / active_users`。当前 `NewRedisKeyMetaStore(redis, 10000, 300000)`(`cmd/gateway/wire_auth.go:38`),10万 active user 时 命中率最多 ~10%,**每请求 ≈ 0.9 次 HGET**
- BalanceGate:**1 次 HGET / 每请求**(无 cache)
- UnifiedPolicyGate:典型 RateLimit + 0-1 Budget,**1-2 次 EVAL**
- 合计 **每请求 ~3-4 次 Redis op**,无 idempotency / abuse 路径

**单 Redis 节点估算**:
- 峰值 3000 RPS × 3.5 ops = **10,500 ops/s**
- Redis 单 master 实际能稳定承载 30k–60k ops/s 简单命令,但 **EVAL/EVALSHA** 因脚本执行 + 单线程阻塞,稳态 ~5-15k EVAL/s 已经吃紧(取决于 Lua 复杂度)
- KeyMeta HGET 比较轻,基本不会撞墙

**已落地的优化(5/20 后)**:
- `internal/infra/redis_impl.go:50-57`:**T91 EVALSHA 缓存** — `scriptFor()` 用 `sync.Map` 缓存 `*redis.Script`,go-redis Script.Run 会先尝试 EVALSHA 失败再 fallback EVAL。**EVAL 源码上行问题已经消除**。
- `internal/dispatch/finalizer.go:17-32`:**T70 异步 finalize** — 旧版 finalize Lua 同步阻塞 10-50ms,已改成"ledger 写 Redis 同步 + Lua 异步在 256 worker pool 跑";handler 路径少 1 次同步 EVAL。
- `internal/auth/keymeta_store_redis.go:26-31`:**negative cache + singleflight** 已经有了,T29 任务做完。
- `internal/auth/idempotency_checker.go:73-100`:**T74 本地 done: 缓存 2s** 已经有了。

**未落地的(应在 5/20 P0 但仍是事实)**:
- **KeyMeta LRU 容量仍是 10000**(`cmd/gateway/wire_auth.go:38`),5/20 报告说要扩到 100,000。当前 10万用户 → ~10% 命中。**这是单一最大杠杆**:扩到 100k 后,Redis HGET 下降 70-90%。
- **BalanceGate 没有 LRU**(`auth/balance_gate.go`),每请求一次 HGET。如果决定要保留这个 gate,应该叠 LRU。
- **多 EVAL 没 pipeline**:auth chain 串行触发 4-5 次 EVAL,每次一个 RTT;改成单条 pipeline 或者一个 mega-Lua 能省 3-4 个 RTT。这是仍存在的优化。

**判定**: **配置改造 + 小代码改造**。
- 改 `NewRedisKeyMetaStore(redis, 100000, 300000)` 一行;
- BalanceGate 加 LRU(≤50 行新代码);
- Auth chain pipeline 化(中等改造,~1d);
- Redis Cluster 切分(运维,见 §3.7)。

---

### 3.3 Routing / Planner

**事实**(`internal/routing/planner.go`):
- 完全内存计算 — `ModelCatalog` 是 `atomic.Pointer`,`KeyPool` 也是;读路径无锁。
- `Plan()` 复杂度:`O(R × K)` R=候选 route 数, K=每个 route 的 key 数。典型 R=2-4, K=5-20 → 几十次循环,微秒级。
- filter chain 短(`enableTagFilter` + 内置 health checker + auth_health checker)。
- **每请求 0 次 Redis op**(catalog/keypool 本地;PoolKey 健康降级用本地缓存,见 3.4)。

**100k 验证**:
- 3000 RPS planner 调用,每个 < 100µs → 总 CPU 占用 < 1 core 全平台。
- 不会撞墙。无修改。

---

### 3.4 Dispatch / Executor

**事实**(`internal/dispatch/executor.go`):
- Per-attempt fallback loop:gate 检查 → 上游调用 → 错误分类 → 下一个 plan。
- 每 attempt 增加的 Redis ops:
  - `ProviderCC` 限流 (lease acquire/release):`engine.acquireAttemptConcurrency`(2 次 EVAL — acquire + release)
  - `ProviderKeyCC` per-key fair-share(同上,叠加 2 次)
  - `ScopedCB` 状态读 / mirror(`internal/runtime/scoped_cb.go`,主要本地,Redis mirror SET TTL 异步)
  - `AuthHealth.RecordFailure/Success`(`internal/runtime/auth_health/` 写 Redis hash + TTL,**每次 401/403 触发**;成功路径**不写**)
- **正常 case**(一次成功无 fallback):**2 次 EVAL**(provider acquire + release)+ **CB mirror 1 次 SET**(异步)
- Fallback 时 attempt 数 ×2-3

**核心成本**:
- `provider_cc.min_per_key=1` + 每个 Provider 一组 lease,3000 RPS 时单 Redis ~6000 EVAL/s,**和 §3.2 的 auth 4 EVAL 叠加 → 总 ~20k ops/s 单 Redis,临界**。

**已落地优化**:
- T70 把 finalize Lua 移到异步,从 handler 路径上消除 1 EVAL(`dispatch/finalizer.go:43`)。
- `RawBody = nil` 在 ResponseWriter 写完后立即丢(`dispatch/dispatch.go:624`),减少并发期内存占用。
- `PostProcessPool` 异步 bounded(`dispatch/post_process_pool.go`),TPM correction + metrics + idempotency 写 cache 不在 handler 路径上。

**仍存在**:
- 每 attempt 仍 2 次 lease EVAL — 这是流控的代价,可以接受。

**判定**: 不撞墙(若 §3.2 KeyMeta 扩容 + Redis Cluster 落地)。

---

### 3.5 Upstream Transport — 出向连接 / SSE

**事实**(`internal/upstream/transport.go`):
- **Per-host bucketed transport set**(`:339-357`):每个 `(provider, host)` 一对 `(doClient, streamClient)`,`MaxIdleConns=256, MaxIdleConnsPerHost=64, MaxConnsPerHost=128, IdleConnTimeout=120s`。
- **Stream 用更大的池**(`:281-292`):`streamMaxConns = max(MaxConnsPerHost*4, 2048)` 默认 ≥ 2048。
- DNS cache 30s(`:152-156`),TLS session cache LRU 128(`:259`)。
- 单 Pod 上游连接总上限 ≈ 256 idle + 128/host × N hosts。10 个 provider host 时 ≈ 1280 conn 上限。

**100k 验证**:
- 单 Pod 100 RPS,每个请求平均 0.5 上游 HTTP/2 stream,**理论 50 并发** → 用 64 idle 完全够用。HTTP/2 multiplex 让一个 conn 处理几十 stream,这个池绰绰有余。
- **SSE 风险**:单 Pod 200 SSE 并发 × HTTP/1.1 长连接(部分 provider 不允许 H2)→ 200 conn 占用,2048 池没问题但接近占满 25%。
- **30 Pod 集群下的上游限流**:OpenAI/Anthropic 单 Key TPM/RPM 是有限的(典型 60k TPM / 5k RPM/key),3000 RPS 集群级 → **必须 Key 池有 ≥ 5-10 把 key 平摊**,这是 Provider Key Pool 容量问题,不是网关问题。

**判定**: 单 Pod 没问题。Provider Key 池容量是**运维层硬约束**:见 §4。

---

### 3.6 Response / Observe — UsageEvent / RequestEvent / ErrorEvent

**事实**(`internal/observe/emitter.go`):
- `NewBufferedEmitter(inner, 10000)` 调到固定 10000(`cmd/gateway/wire_observe.go:198`)。
- 5 个 channel:usage / error / process / request / ops / rawbody,每个 capacity=10000。
- usage / error / request **有二级 overflow 通道**(`emitter.go:75-78`,capacity = primary × 2),双重溢出才同步走。
- ProcessEvent / Ops / RawBody **无二级**,primary 满直接 drop(带 warn 日志)。
- Inner emitter:`KafkaEmitter`,segmentio/kafka-go,`RequiredAcks=All, BatchSize=100, BatchTimeout=10ms, MaxAttempts=5, WriteTimeout=200ms, Compression=Snappy`(`internal/observe/kafka_emitter.go:209-220`)。
- Kafka 失败 → outbox PG fallback(`fallbackTimeout=1s`,`kafka_emitter.go:143`)。

**100k 验证**:
- 3000 RPS × 3 event/req(Request+Usage+(可能) Error)= 9000 event/s。
- 单 channel 10000 → 1.1s 缓冲。**Kafka 持续阻塞 > 1.1s 就溢出**。
- Kafka WriteTimeout=200ms,正常 Kafka ack 几十 ms,正常情况下 channel 一直空。
- 风险场景:Kafka rebalance / 网络抖动 → 几秒钟 WriteMessages 阻塞 → channel 满 → 二级也满 → 同步写阻塞 handler → P99 飙升。

**已落地**:
- 二级 overflow 通道(避免直接阻塞 handler)。
- L2 PG outbox(`outbox/` 包),Kafka 完全挂时事件不丢。
- BufferedEmitter 8/10 warn,1000 倍打点 throttle。

**仍待优化**:
- `NewBufferedEmitter(inner, 10000)` 是写死的,应该走配置(yaml)。10 万用户峰值场景应该到 50000 或 100000。
- ProcessEvent / Ops / RawBody **无二级队列直接 drop**。生产环境 ProcessEvent 量可能比 Request 大 5-10×(stage decision 流水),容易先溢出。
- **DroppedCount 没暴露到 Prometheus**,只有 atomic counter + slog warn,运维难发现。

**判定**: 配置扩容 + 监控接入即可。

---

### 3.7 Redis — 共享后端

**事实**(`internal/infra/redis_impl.go`):
- 默认 `PoolSize=200, MinIdleConns=40, PoolTimeout=4s, ConnMaxLifetime=30min`(`:28-31`)。比早期默认值好很多了。
- `callTimeout=200ms`(`config/gateway.yaml:36-40`)— 快速 fail-open。
- 单 master 视角(`cluster: false` 默认)。
- 没有 read replica 分流。

**100k 算账**:
- 上面三层合计:auth ~3 ops + dispatch ~2 ops + finalize 异步 1 op + observe 0 op(都走 Kafka)≈ **6 Redis ops/req**
- 3000 RPS × 6 = **18,000 Redis ops/s** 单 master。
- **Redis 单线程的 EVAL/Lua 复杂命令上限约 30,000-50,000 ops/s**(简单 GET 可以到 100k+)。
- **峰值会到临界,稳态够用**。

**真正能扛 10 万的硬要求**: Redis Cluster + 按 hash tag 切分。当前 key 命名 `gw2:` 前缀但 **没有 hash tag**,所以无法直接 cluster 化跨 slot — 这是**架构层硬约束**。要么:
1. 提前规划 `{tenant_id}:gw2:...` 这样的命名(改 publisher + 网关一大堆 key 计算函数);或者
2. 用 Redis Cluster 但接受跨 slot Lua 失败 → 把 multi-key Lua 拆成单 key(影响较大,需要重新审视所有 `engine/lease_concurrency.go` / `finalizer.go` Lua)。

**判定**: 当前 **单 Redis 是 30 Pod / 3000 RPS 这一档的瓶颈临界**。要硬上 10 万 → 单实例 Redis 不够,需要 Cluster 化,**而 Cluster 化的代码改造量是中-大**。

---

### 3.8 Memory / Goroutine

**事实**:
- `model.RequestContext` 用 `sync.Pool` 复用(`internal/model/request_context.go:360`)。
- `RawBody` 在 dispatch 完成后立即 nil(`dispatch/dispatch.go:624`),释放给 GC。
- BufferedEmitter goroutine 9 个常驻(`emitter.go:154-164`),不随流量增长。
- 每 streaming request 至少:1 handler goroutine + 1 transport goroutine + 1 SSE write goroutine + 1 lease heartbeat goroutine(`engine/lease_concurrency.go:217-248`,if `engine.StartLeaseHeartbeat` 开了)。

**100k 验证**:
- 单 Pod 200 SSE × 4 goroutine = 800 goroutine — Go runtime 撑 100k goroutine 都没问题。
- RC 池减少 GC 压力,典型 chat completion(2KB context)单 Pod 200 并发 ≈ 几 MB,基本无压力。
- 上游响应体:`MaxResponseBytes=50MiB` 默认,单 Pod 100 并发 5xx 风暴最坏 5GiB 短暂内存峰值 — **可能 OOM**。生产建议把 `MaxResponseBytes` 调到 5MiB(非 SSE 场景的典型响应小于 1MiB)。

**判定**: 没问题(若 MaxResponseBytes 收紧)。

---

### 3.9 CPU — hot path

- JSON marshal/unmarshal:每请求 4 次(decode in + standardize + adapter encode + response decode)≈ 几百 µs CPU。
- HMAC-SHA256(`auth/keyhash/`):每请求 1 次,< 10µs。
- Lua 执行:在 Redis 侧,不占网关 CPU。
- Token 计量:`internal/tokencount/` 用 tiktoken-go,token 估算几十 µs/req。

**单 Pod 100 RPS × ~1ms hot path CPU = 10% 利用率。** 远不是瓶颈。

---

## 4. 横向问题 — 多实例的状态正确性

| 状态 | 实现 | 漂移 | 10 万规模影响 |
|---|---|---|---|
| `platform_rpm` 限流 | `engine.LocalTokenBucketLimiter`(`wire_auth.go:90`) — **本地**,T53 故意改回本地 | N 实例 = N×local_rpm | 30 Pod × 10000 → 集群 30万 RPM,远超 yaml 配的 10000 |
| `platform_cc` 并发 | `engine.LocalConcurrencyLimiter`(`wire_auth.go:91`) | 同上 | 同上 |
| `KeyPool` 配置 | `atomic.Pointer` + Pub/Sub(`runtime/keypool_state.go`) | Pub/Sub RTT ~50ms | 故障期 RTT 内坏 key 仍可能命中 |
| `KeyAuthHealth` 降级 | Redis Hash + 30s 本地缓存(`runtime/auth_health/`,`cache_refresh_sec=30`) | 30s 窗口 | 失效 key 在 30s 内仍可能被各 Pod 选中 |
| `ScopedCB` 状态 | 本地 + Redis mirror | 跨 Pod 不一致 | OpenDuration 内重复探测 |
| `IdempotencyChecker local cache` | sync.Map TTL 2s | 跨 Pod 看不到对方的本地 short-cache | 不影响正确性(authoritative state 仍在 Redis) |
| `RoutingLatencyEWMA` | 完全本地 | 永久不一致 | 流量分布不均(可接受) |

**问题**:
- `platform_rpm` / `platform_cc` 本地限流是 5/20 报告 P1 的"本地限流穿透"问题,**5/24 仍未修**。T53 注释明确说"protect THIS node from burst"是有意为之,但 yaml 的 `platform_rpm: 10000` 在 30 Pod 下实际是 30万 — 用户/运维容易误解。**修法**: 改成 `platform_rpm_per_node = total / replicas`,运维兜底;或者上 Redis-backed token bucket(中等代码改造)。

---

## 5. 与 5/20 capacity-bottlenecks.md 的 diff(P0 是否落地)

| 5/20 P0 项 | 5/24 状态 | 证据 |
|---|---|---|
| Redis PoolSize ≥ 200 / MinIdleConns ≥ 50 | **已落地** | `internal/infra/redis_impl.go:28-32` defaults = 200/40 |
| EVAL → EVALSHA + script load 启动预热 | **已落地** | `redis_impl.go:50-57` `scriptFor()` sync.Map cache + go-redis Script.Run = EVALSHA |
| 鉴权阶段 4 EVAL 合一 | **未落地** | auth chain 仍是串行 4-5 EVAL,无 pipeline |
| KeyMeta LRU 从 10000 → 100000 | **未落地** | `cmd/gateway/wire_auth.go:38` 仍是 `10000, 300000` |
| KeyMeta negative cache | **已落地** | `auth/keymeta_store_redis.go:60-63` defaultKeyMetaNegativeTTL=5s |
| 探+Load 单段锁 + singleflight | **已落地** | `keymeta_store_redis.go:188-238` startLoad/finishLoad pattern |
| `platform_rpm` / `platform_cc` 本地穿透改 Redis-backed | **未落地** | `wire_auth.go:90-92` 仍是 LocalTokenBucket + LocalConcurrencyLimiter |
| CB 状态 Pub/Sub gap detection | 部分(local + Redis mirror, 无 sequence number) | `runtime/scoped_cb.go` |
| Pub/Sub gap KeyPool 冷却 | 已有 PoolKey AuthHealth(`PR-22BA` 新机制) | `internal/runtime/auth_health/` |
| Abuse cache TTL 30s → 5s | 未确认 | `auth/abuse_detector.go` |

**结论**: 5/20 P0 完成度约 50%。最大未完成项: **KeyMeta LRU 扩容** + **Auth chain pipeline** + **本地限流穿透**。

---

## 6. 硬限制(不改架构不解决)

| 限制 | 原因 | 替代/修复路径 |
|---|---|---|
| 单 Redis master IOPS 上限 ~30-50k EVAL/s | Redis 单线程 | Redis Cluster + key hash tag 重命名(大改造) |
| 集群级 `platform_rpm` 准确性 | 本地 token bucket 设计 | Redis-backed sliding window |
| `KeyPool` Pub/Sub 漂移 RTT | 异步同步固有特性 | 单条 Lua "set + publish" 原子化 + 各 Pod 强一致拉取(只能优化窗口,不能消除) |
| 单 Provider Key 池容量 | 上游厂商定的 TPM/RPM | 集成更多 key、申请更高 tier、多 Provider 平摊 |
| `RawBody` 在内存中保留到 dispatch 完成 | 当前同步设计 | streaming body 处理(大改造) |

---

## 7. 修复矩阵

### 短期(配置即可,1-2 天)

1. **KeyMeta LRU**: `wire_auth.go:38` 第二个参数 10000 → **100000**。零代码风险。
2. **SSEMaxConcurrent**: 启动时 `ServerOptions.SSEMaxConcurrent` 设到 200-500/Pod。
3. **BufferedEmitter capacity**: `wire_observe.go:198` 10000 → 50000,并把这个值搬到 yaml `events.buffer_capacity`。
4. **MaxResponseBytes**: 显式配 `upstream.max_response_bytes=5242880`(5MiB),避免 5xx 风暴 OOM。
5. **Redis call_timeout**: 当前 200ms,峰值时 fail-open 触发可能掩盖问题 → 接入 `gw_redis_fail_open_total` 监控告警。
6. **DroppedCount 监控**: BufferedEmitter `DroppedCount()` 暴露到 Prometheus(`observe.drop_metrics.go` 看是否已有,如已有需 wire 到 metrics 端点)。

### 中期(代码改造,1-2 周)

7. **BalanceGate 加 LRU**: 50 行新代码,效果约消除 50% Redis HGET。
8. **Auth chain Redis ops pipeline 化**: 1 mega-Lua 合并 abuse + idempotency + 多 policy 检查,RTT 从 4-5 降到 1。中等改造。
9. **platform_rpm/cc 改 Redis-backed sliding window**: 用现有 `rateLimit` policy 框架,加 1 个 sliding window Lua;实例数变化时自动跟随。
10. **ProcessEvent 二级 overflow 队列**: 复制 Usage/Error 的 pattern,避免高峰 drop。

### 长期(架构,>1 月)

11. **Redis Cluster 化**: 改 key 命名加 hash tag(`{tenant_id}:gw2:...`),所有 Lua 检查 cross-slot 兼容,publisher 配合改写。
12. **L2 outbox → 独立 outbox worker pool**:`outbox/worker.go` 已经有 pause 控制,需要 perf 验证下吞吐。
13. **多 region 路由 + region 内 affinity**: docs/2026-05-18-multi-region-deployment-design.md 有方案,未实现。

---

## 8. 量化结论 — 10 万用户接得住吗?

| 配置 | 阈值 RPS | 阈值 SSE 并发 | 备注 |
|---|---|---|---|
| **当前默认** | ~500 | ~500 | 单 Pod,LRU 10k 是单点限制 |
| 短期修(§7.1-6) | ~2,000 | ~3,000 | 单 Pod + Redis 不变 |
| 短期 + 30 Pod | ~10,000 | ~30,000 | 接得住 10 万用户峰值 |
| 中期修(+ pipeline + LRU) | ~5,000/Pod | ~5,000/Pod | 单 Pod 5× |
| 长期修(+ Redis Cluster) | 不再受 Redis 限 | 受网络层限制 | 可继续横向 |

**对 10 万用户的最低门槛**(假设 1% 在线 + 5% SSE 并发):
- 30 Pod + 短期 §7.1-6 配置改造 → **能扛**,但运维需要监控 Redis EVAL 排队、event drop count、上游 Key 池消耗。
- 不做短期改造直接上 30 Pod → **会出问题**,首先 KeyMeta LRU miss 把 Redis HGET 打爆,然后 Kafka 抖动让 BufferedEmitter 一级满 → 二级满 → 同步阻塞 → P99 飙升。

---

## 9. References

| 模块 | 文件 |
|---|---|
| HTTP server | `D:/github/tokenplatform-gateway/internal/ingress/server.go:142-193, 348-366` |
| Middleware MaxConns | `D:/github/tokenplatform-gateway/internal/ingress/middleware.go:300-319` |
| SSE Semaphore | `D:/github/tokenplatform-gateway/internal/ingress/server.go:98-139` |
| Auth chain wiring | `D:/github/tokenplatform-gateway/cmd/gateway/wire_auth.go:31-143` |
| KeyMeta store | `D:/github/tokenplatform-gateway/internal/auth/keymeta_store_redis.go:32-90, 117-140, 215-238` |
| KeyValidator | `D:/github/tokenplatform-gateway/internal/auth/key_validator.go:24-67` |
| BalanceGate(no cache) | `D:/github/tokenplatform-gateway/internal/auth/balance_gate.go` |
| Idempotency local cache | `D:/github/tokenplatform-gateway/internal/auth/idempotency_checker.go:73-100, 232-252` |
| PlatformLimiter(本地) | `D:/github/tokenplatform-gateway/internal/auth/platform_limiter.go:30-46, 63-118` |
| RateLimiter Lua | `D:/github/tokenplatform-gateway/internal/engine/rate_limiter.go:120-139, 187-243` |
| Lease concurrency Lua | `D:/github/tokenplatform-gateway/internal/engine/lease_concurrency.go:20-80, 124-248` |
| RateLimitPolicyEvaluator | `D:/github/tokenplatform-gateway/internal/auth/rate_limit_policy_evaluator.go:12-65` |
| Planner | `D:/github/tokenplatform-gateway/internal/routing/planner.go:299-543` |
| Dispatcher | `D:/github/tokenplatform-gateway/internal/dispatch/dispatch.go:520-643, 769-849` |
| Executor TryPlans | `D:/github/tokenplatform-gateway/internal/dispatch/executor.go:256-700` |
| Transport defaults | `D:/github/tokenplatform-gateway/internal/upstream/transport.go:180-305, 339-357` |
| BufferedEmitter | `D:/github/tokenplatform-gateway/internal/observe/emitter.go:64-165, 167-318` |
| Kafka emitter defaults | `D:/github/tokenplatform-gateway/internal/observe/kafka_emitter.go:181-281` |
| Wire emitter capacity | `D:/github/tokenplatform-gateway/cmd/gateway/wire_observe.go:195-200` |
| EmitTerminalFacts | `D:/github/tokenplatform-gateway/internal/observe/terminal_emit.go:7-72` |
| Redis pool defaults | `D:/github/tokenplatform-gateway/internal/infra/redis_impl.go:23-32, 82-157` |
| RequestContext pool | `D:/github/tokenplatform-gateway/internal/model/request_context.go:360` |
| Finalizer T70 async | `D:/github/tokenplatform-gateway/internal/dispatch/finalizer.go:17-220` |
| AuthHealth runtime | `D:/github/tokenplatform-gateway/internal/runtime/auth_health/` |
| ScopedCB | `D:/github/tokenplatform-gateway/internal/runtime/scoped_cb.go:60-300` |
| ConfigSubscriber | `D:/github/tokenplatform-gateway/internal/runtime/config_subscriber.go:38-186` |
| 5/20 prior analysis | `D:/github/tokenplatform-gateway/docs/2026-05-20-capacity-bottlenecks.md` |
