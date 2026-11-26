# 容量瓶颈分析:100 → 10 万用户

**日期**:2026-05-20
**范围**:tokenplatform-gateway(数据面)
**目的**:评估当前架构在用户规模从 100 暴增到 10 万的过程中,瓶颈出现的**顺序、阈值、修复优先级**

---

## 1. 背景与假设

| 维度 | 假设值 |
|---|---|
| 注册用户 | 10 万 |
| 同时在线率 | 1%(短连接场景)/ 5%(SSE 场景) |
| 平均 RPS / 在线用户 | 1 |
| 网关实例数 | 50 个 Pod |
| 短连接 QPS | ~1000 |
| SSE 并发流 | ~5000 |
| Redis | 单实例(或 Cluster 主节点视角) |

下面所有"扛得住 / 扛不住"的判断都基于这个负载模型。

---

## 2. 瓶颈出现顺序(从最先崩到最后崩)

### Tier 1 — 几千用户就开始痛,加机器解决不了

#### 2.1 Redis IOPS 与连接池

**这是硬上限,且共享 Redis 让"加网关实例"完全无效。**

**事实**:
- 连接池配置**全部默认**(`internal/infra/redis_impl.go:78-85`)。PoolSize/MinIdleConns/PoolTimeout/ConnMaxIdleTime/ConnMaxLifetime 都没显式设。go-redis 默认 PoolSize = 10×CPU,16 核机器仅 160 个连接
- **每请求 4-5 次 EVAL,无 pipeline 合并**:

| # | 调用点 | 文件:行号 |
|---|---|---|
| 1 | KeyMeta HGET(LRU miss 时) | `auth/keymeta_store_redis.go:121` |
| 2 | 滥用检测 luaRecordAuthFail | `auth/abuse_detector.go:197` |
| 3 | 幂等检测 luaIdempotencyCheckAndSet | `auth/idempotency_checker.go:119` |
| 4 | PolicyEvaluator(budget / concurrency / rateLimit) | `auth/policy_evaluator.go:168-173` |
| 5 | settle luaRequestFinalize | `dispatch/finalizer.go:128` |

- **全部 EVAL 不是 EVALSHA**,每次都把 Lua 源码上行传输

**算账**:
- 10 万用户 × 1% 在线 × 1 RPS = 1000 QPS
- 1000 QPS × 5 EVAL = **5000 ops/s 单 Redis**
- Lua RTT 0.5ms,Redis 单核约 2000 ops/s 上限
- 1000 在线用户就到临界,3000 就跑满

**修复**(P0):
1. 显式配 PoolSize ≥ 200、MinIdleConns ≥ 50、ConnMaxLifetime 30min、PoolTimeout 100ms
2. 所有 EVAL 改 EVALSHA + script load 启动时预热
3. 合并 Lua:鉴权阶段 4 次合一(luaPreAuthBundle 同时校验 abuse + idempotency + policy),settle 留一个
4. KeyMeta LRU 扩容到 10 万 + 加 negative cache(见 2.2)

**预期收益**:Redis EVAL 从 5/req → 1.5/req,且 EVALSHA 省 Lua 源码上行,**实际 ops/s 降 70%**

---

#### 2.2 KeyMeta LRU 容量(放大 Redis 压力的元凶)

**事实**:
- `auth/keymeta_store_redis.go:35-40` LRU 容量固定 10000
- 10 万 user key 时 **99% miss → 99% 请求都要 HGET**
- 探 LRU 用 RLock,miss 后释放再 Lock startLoad,**雪崩时两段锁竞争放大**(`keymeta_store_redis.go:88-113`)

**修复**(P0):
1. 容量从 10000 → 100000(50% 缓存命中已经能砍掉一半 HGET)
2. 加 negative cache(invalid key 也缓 1-2s,防穿透)
3. 探+Load 改单段锁 + singleflight,消除两段锁窗口

**预期收益**:Redis HGET 砍 90% 以上

---

### Tier 2 — 1 万用户量级开始失真,加机器越多越糟

#### 2.3 本地限流穿透

**事实**:
- `engine/local_concurrency_limiter.go:29-36` 用 `sync.Mutex + map[string]int64` 本地计数
- `engine/rate_limiter.go:48-57` token bucket 本地维护,**无 Redis 备份**,重启即丢
- 50 个网关实例 × `node_cc=1000` = **实际集群并发 5 万**,配置写的"1 万"被穿透 5 倍
- Budget 走 Redis Lua 是准的;**RPM/TPM 不准**

**修复**(P1):
1. 短期:把 node_cc 改为 `cluster_cc / replicas` 的动态值(运维兜底)
2. 中期:RPM/TPM 改 Redis-backed token bucket(用现有 `rateLimit` policy 框架,加一个 sliding window Lua)
3. 长期:考虑分布式限流网关(SLO 收敛后再做)

**预期收益**:限流准确性恢复;Redis 增加 1 次 EVAL/req(已在 2.1 合并 Lua 里抵消)

---

#### 2.4 多实例状态漂移导致正确性问题

**事实(全是本地 RWMutex + map,靠 Pub/Sub 同步)**:

| 状态 | 文件 | 漂移窗口 | 影响 |
|---|---|---|---|
| CB 状态 | `runtime/cb_tracker.go:74-81, 379-392` | OpenDuration 内不一致 | 重复探测 / 错误路由 |
| KeyPool 冷却 | `runtime/keypool_state.go:17-54` | RTT×2 ≈ 50ms | 期间 ~5000 req 打到坏 key |
| 滥用黑名单 | `auth/abuse_detector.go:41-42` | 本地缓存 30s | IP 在某实例被封,其他实例 30s 内仍通 |
| 路由 latency EWMA | `routing/latency_tracker.go:30-37` | 永久不一致 | 流量分布不均 |

**修复**(P1):
1. CB 状态:漂移可接受(故障期短),但 Pub/Sub 必须可靠 — 加 sequence number + gap detection 触发拉取
2. KeyPool 冷却:坏 key 标记走 Redis Pub/Sub + 加 local "soft cool 5s" 缓冲,A 实例标 cool 后立即对**全网**生效的窗口缩到 1 个 Pub/Sub RTT
3. latency EWMA:接受不一致(本地决策反而对 P99 更好,因为每个实例看自己的视角)
4. abuse cache TTL 从 30s → 5s 或改 Redis-only

---

### Tier 3 — SSE 场景独有,与短连接互不影响

#### 2.5 SSE 长连接的 fd + goroutine + 上游连接池硬墙

**事实**:
- 每路 SSE 流占用:**1 client fd + 1 upstream fd + 2-3 goroutine + 64KB bufio buffer**(`upstream/sse_transport.go:158`)
- **上游流式池 MaxConnsPerHost = 512**(`upstream/transport.go:155-156, 222-224`)— 单 provider 同时最多 512 路并发流
- 没有全局 in-flight semaphore,没限 `http.Server.MaxConcurrentStreams`
- bufio 固定 64KB,reasoning 模式 / 大 tool 输出单帧 > 64KB 会 stall

**算账**(5000 并发流):
- fd: 5000 × 2 = **10000 fd**(超 Linux 默认 ulimit 1024,需调到 65535+)
- goroutine: 10000-15000(可控)
- 内存: 5000 × 64KB ≈ **320MB SSE buffer 单实例**,加 RC、event 缓存,**单实例 1-2GB**

**修复**(P1):
1. 部署侧调 `ulimit -n 65535`,容器 `LimitNOFILE` 设到 65535
2. `MaxConnsPerHost` 提到 2048(每实例),配合实例数算上游配额
3. 加全局 in-flight semaphore(短连接 / SSE 各自一个 channel)
4. bufio 64KB → 256KB(`sse_transport.go:158`)
5. `http.Server.MaxConcurrentStreams` 显式配,防 HTTP/2 滥用

---

#### 2.6 KMS 启动全量同步解密

**事实**:
- `cmd/gateway/main.go:292-305` 启动时全量解密 keymeta,**同步阻塞**
- 失败的 key 标 `Status=decrypt_failed`,由 `configsync/kms_retry.go:281-305` 周期重试
- 10 万 user key + 1 万 upstream key 时**冷启动可能数十秒到分钟**

**修复**(P2):
1. KMS 解密改并发(worker pool,如 50 workers),启动时间数十秒 → 数秒
2. 不阻塞 ready probe — 解密失败的 key 标 fail-state,请求到达时再尝试解密
3. 加 KMS 解密结果 LRU(decrypt 结果 5min TTL,避免重启后重新解密)

---

### Tier 4 — 隐性瓶颈(平时看不出来,QPS 上来才暴露)

#### 2.7 GC 压力(对象分配 + 不复用)

**事实**:

| 每请求分配点 | 文件:行号 | 现象 |
|---|---|---|
| RequestContext | `model/request_context.go:352-358` | 没 sync.Pool,只有 Reset;事件字段在 fast path 无用也分配 |
| body Unmarshal | `ingress/decoder.go:19,30,258` | decoder + StreamOptions raw + convert 层共 2-3 次 |
| UsageEvent clone | `observe/event_builders.go:24-115, 247` | cloneScopeLabels + cloneFallbackChain + cloneEventAttempts 三次 map/slice 复制 |
| Planner 切片 | `routing/planner.go:517,649,751` + `weighted_selector.go:20` | candidates/filters/remaining/weights 每请求 make |
| ProviderCtl entries | `providerctl/combined_gate.go:185-314` | buildEntries 多个 slice + 3 次 string concat 拼 Redis key |
| SSE 帧 | `upstream/sse_event.go:44-69` | bytes.Split 每帧一次 |
| Bearer header | `upstream/protocol/chat/*.go:62-107` | `"Bearer "+key` 每请求拼 |
| Disclosure filter | `response/disclosure_filter.go:80-114` | passthrough 也走完整 Unmarshal→map→Marshal |

**没设 GOMEMLIMIT**(`cmd/gateway/main.go`)— Go GC 反应慢,OOM 而不是早做 GC

**修复**(P1,GC 降 30-50%):
1. `RequestContext` 上 sync.Pool;事件字段拆 `*RequestEventState` 指针,fast path 不分配
2. Planner / weighted_selector / providerctl 切片改 `s[:0]; append(...)` 复用模式
3. Bearer header 在 KeyMeta 解密时预拼,放 KeyMeta 字段
4. Disclosure filter passthrough 加 `bytes.Contains` 快路径,无敏感字段直通
5. UsageEvent 让 RC 自带 event 指针,emitter 用完 release 回 pool
6. 设 GOMEMLIMIT = 容器 limit × 0.8

---

#### 2.8 后台任务集群放大

**事实**:
- `runtime/lease_janitor.go:30-46` 每 30s SCAN `gw2:cc:*:count`,**50 实例并发 SCAN 同一前缀**,无 leader election
- `runtime/model_prober.go:64-80` 每 Pod 独立探测 Open 状态 key,**50 倍探测放大**,反而把上游打死
- `runtime/config_subscriber.go:233` 周期 30s 全量 reconcile,**50 实例同时拉全量**
- catalog/keypool 变更 → 50 实例同时 `atomic.Value.Store(newMap)` → **集群级 GC 尖刺**

**修复**(P2):
1. LeaseJanitor 加 hash shard:`shard = hash(key) % replicas`,每实例只扫自己的 shard
2. ModelProber 加 Redis lease(SET NX EX),持有 lease 的实例才探测,失败让出
3. 周期 reconcile 加 jitter ±15s,错开 50 实例的同步刷新
4. atomic.Value swap 改增量更新(只 swap 变更的 entry),避免整 map 进入 GC

---

#### 2.9 Settle 同步阻塞 + BufferedEmitter 满

**事实**:
- `dispatch/finalizer.go:106-150` settle 跑在响应写完之后但**还在 handler goroutine 里**;Redis Eval 10-50ms 占着 goroutine
- `observe/emitter.go:137-159` ring buffer 满 → fallback **同步调 inner.EmitUsage**,持 inner 锁阻塞 handler

**修复**(P0,SSE 场景关键):
1. Settle 走现有 `postProcessPool` 异步执行,handler 写完 client 立即返回
2. BufferedEmitter ring 满了直接 drop + counter,**不要同步写**;加 drain goroutine 数量(从 1 到 4)
3. event 序列化用 jsoniter ConfigFastest

---

## 3. 修复优先级与落地路线

### P0(必做,影响"能不能扛 1 万用户")

| # | 项 | 文件 | 工作量 | 预期收益 |
|---|---|---|---|---|
| 1 | Redis 连接池显式配 | `infra/redis_impl.go` | 0.5d | Redis 连接不再瓶颈 |
| 2 | EVAL → EVALSHA + Lua 合并 | `auth/*.go`, `dispatch/finalizer.go` | 3d | Redis ops/s 降 70% |
| 3 | KeyMeta LRU 10k → 100k + negative cache | `auth/keymeta_store_redis.go` | 1d | HGET 砍 90% |
| 4 | Settle 异步化 | `dispatch/finalizer.go`, `dispatch.go` | 1d | handler goroutine 早释放,SSE goroutine 不堆积 |
| 5 | BufferedEmitter 满了 drop 不同步写 | `observe/emitter.go` | 0.5d | 防 emitter 回压 TTFB |

**总工作量 ~6 天,扛住 1 万用户**

### P1(应做,影响"能不能扛 5 万用户")

| # | 项 | 文件 | 工作量 |
|---|---|---|---|
| 6 | RequestContext sync.Pool + 事件字段拆指针 | `model/request_context.go` | 2d |
| 7 | RPM/TPM 改 Redis-backed | `engine/rate_limiter.go` | 3d |
| 8 | 全局 in-flight semaphore + MaxConcurrentStreams | `ingress/server.go` | 1d |
| 9 | 上游 MaxConnsPerHost 提到 2048 + TLS ClientSessionCache | `upstream/transport.go` | 0.5d |
| 10 | KeyPool 冷却加 local soft-cool 缓冲 | `runtime/keypool_state.go` | 1d |
| 11 | Planner / Selector 切片复用 | `routing/*.go`, `providerctl/*.go` | 2d |
| 12 | SSE bufio 64KB → 256KB,删 extractStreamUsage 死代码 | `upstream/sse_transport.go` | 0.5d |

**总工作量 ~10 天,扛住 5 万用户**

### P2(可做,影响"扛 10 万 + 运维优雅")

| # | 项 | 工作量 |
|---|---|---|
| 13 | LeaseJanitor / ModelProber 加 lease 或 hash shard | 2d |
| 14 | KMS 解密并发 + 不阻塞 ready probe | 1d |
| 15 | configsync atomic.Value 增量 swap | 3d |
| 16 | Disclosure filter passthrough 快路径 | 1d |
| 17 | Bearer header 预拼 + UsageEvent 复用 | 1d |
| 18 | GOMEMLIMIT 设置 | 0.5d |

**总工作量 ~8.5 天**

---

## 4. 风险与非目标

**本文档非目标**:
- 不讨论 Redis Cluster vs 主从扩展(运维议题)
- 不讨论多 region 部署(已有 `2026-05-20-multi-region-load-test-plan.md`)
- 不讨论数据面安全加固

**风险**:
- P0 #2(Lua 合并)改动了鉴权关键路径,需要 endpoint test 全量回归 + 灰度
- P1 #7(本地 → Redis 限流)改变限流语义,需要先用 shadow mode 跑通对账
- P0 #4(Settle 异步)的故障语义需要明确:settle 失败时如何对账(目前同步语义下也只是 best-effort,异步化不引入新问题但要写明)

---

## 5. 一句话总结

**Redis 是硬上限,5000 EVAL/s 单实例就到顶,且加网关实例解决不了。本地限流和缓存的实例间漂移让"加机器扩"实际效果远低于线性。SSE 长连接的 fd 和上游连接池是 SSE 场景的额外硬墙。**

不做 P0,当前架构 2-3 千用户就开始抖,1 万用户明显痛,10 万用户必崩。
做完 P0 + P1(~16 天工作量),架构能稳定扛 5 万用户;加上 P2(~24 天总),10 万用户可达。
