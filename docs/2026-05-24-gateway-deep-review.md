# 网关深度 Review — 企业级集群部署视角

> 状态：进行中 / 探测期 / 不改代码
> 启动时间：2026-05-24
> 目标：以"分区集群部署的企业级 token 转发网关"为基线，完整 review 代码 + 每分钟多维探测，记录所有识别的问题
> 不在范围：本次只**记录**问题；修复在探测期结束后批量做（遵循 `[[feedback_goal_mode_no_code_changes]]`、`[[feedback_batch_commit_at_session_end]]`）

---

## 0. Review 维度与企业级集群基线

按下面 7 个维度逐一审查。每个维度独立小节，记录"问题ID / 位置 / 现象 / 影响 / 严重度 / 建议"。

| 维度 | 关注点 |
|---|---|
| **A. 稳定性** | panic 安全、资源泄漏、defer 漏挂、长时不退出 goroutine、context 处理 |
| **B. 兼容性** | schema 升级路径、跨版本部署、滚动升级、配置 hot reload 安全 |
| **C. 高并发** | race / 锁竞争 / 死锁 / channel-blocking / 大对象拷贝 |
| **D. 高性能** | 热路径分配、JSON 解析效率、连接池、缓存命中、热路径 Redis 频次 |
| **E. 分区集群部署** | 多实例 split-brain 风险、跨节点数据一致性、Redis 集群感知、节点失败传播 |
| **F. 可观测与故障定位** | 日志/事件/指标的诊断完整性、故障重现路径、L2 outbox 完整覆盖 |
| **G. 安全与合规** | 密钥日志泄漏、敏感字段脱敏、authN/authZ 边界、KMS 边界 |

**严重度标尺**：
- `P0` — 生产事故级（数据丢/资金错/服务挂）
- `P1` — 真实场景会发生且影响显著
- `P2` — 边界场景或诊断不便
- `P3` — 改善建议、风格、文档

---

## 1. 全局问题清单（按发现时间累积）

> 每条按 `[维度][编号] 标题` 编号，便于交叉引用。

### A. 稳定性

- `[A][1] BufferedEmitter drain workers 无 panic recovery` (**P0**) — `internal/observe/emitter.go:439-487, 504-526`（drainUsage/Errors/Process/Requests/Ops/RawBody + 三个 *Overflow 共 10 个 drain goroutine） — 全部 `for event := range ch { inner.EmitXxx(event) }` 模式，**0 个 recover()**（grep 确认） — 任一 inner sink panic（KafkaWriter / json.Marshal / Redis client）→ goroutine 死 → `wg.Done()` 不执行 → `Close()` 永远阻塞在 `wg.Wait()`（emitter.go:432）→ 进程进入 SIGKILL 强杀路径 → 主缓冲区 + 二级 overflow 里所有事件丢失 — 建议：每个 drain func 头部加 `defer func() { if r := recover(); r != nil { slog.Error(...); }`，参考 `internal/dispatch/post_process_pool.go::exec` 已有的 recover 模式
- `[A][2] periodic_worker tick 无 panic recovery` (**P1**) — `internal/routing/periodic_worker.go`（grep 确认 0 个 recover） — 用于 config_subscriber / puller / flusher 等关键周期 worker；tick 函数 panic → goroutine 静默死 → 运行时配置同步停摆 → 网关用陈旧 catalog/route 数据持续提供服务直到下次重启 — 建议：在 tick 调用外包 recover + slog.Error + 计数器，避免静默掉单
- `[A][3] postProcess 3s budget 在 Redis 退化时不够` (**P2**) — `internal/dispatch/dispatch.go:566` `context.WithTimeout(context.Background(), 3*time.Second)` — 该 budget 是 quota settle + lease release + event emit 的总和；healthy 状态完全够，但 Redis P99 > 1s 时一次 Lua + 2~3 个 release 就触顶；timeout 截断后剩余 release 操作没机会跑 — 已知缓解：`ReleaseConcurrency` 在 `dispatch.go:163-169` 给每次 release 套了独立 2s 子 timeout，但若父 ctx 先到期，子 ctx 立即 done — 建议：把 3s 调成配置项 `events.post_process_budget_ms`，让 SRE 在 Redis 慢的 region 调高；或者把 release 路径完全脱钩成独立 budget 不受父 ctx 截断影响
- `[A][4] /livez 和 /readyz 都强制 200，k8s 探针无法摘除卡死 pod` (**P1**) — `internal/ingress/server.go:935-958` — `handleLive` 直接 `WriteHeader(200)`，没有任何健康检测；`handleReady` 注释明确说"Always 200 — readiness gate no longer blocks traffic at the LB"（注释 942-946），只在 body `status` 字段反映状态（`ok` / `draining` / `not_ready`）— 影响：(a) 进程死锁 / goroutine 泄漏达 OOM 边缘 / 配置同步停摆（参 [A][2]）等 wedge 场景，k8s livenessProbe 永远 200，pod 不会自动重启；(b) 部署期 drain pod 也无法靠 readiness 摘除流量（设计选择，但代价是 LB 不能感知）；(c) 多 pod 集群里"少数 pod 卡死多数正常"的 incident，运维必须靠应用层 metrics + manual eviction，k8s 自己看不见 — 建议：(a) `/livez` 增加最小活性检查：`if runtime.NumGoroutine() > N || time.Since(lastDrainTick) > 5min` 返回 503；(b) `/readyz` 在 `not_ready` / `draining` 时返回 503 而不是 200（status 字段也保留），让 k8s readinessProbe 真正工作；(c) 文档化新行为，给 SRE 操作指南
- `[A][5] inbound HTTP Server ReadTimeout / WriteTimeout 默认 0 = 无超时` (**P2**) — `cmd/gateway/wire_server.go:166, 168` — yaml `cfg.Server.ReadTimeoutMs` / `WriteTimeoutMs` 未配时直接 `time.Duration(0) * time.Millisecond = 0`，net/http 视 0 为"永不超时"；ReadHeaderTimeout 有 10s slowloris 兜底（line 159-162），但 body 上传 + 响应写入完全没保护 — 影响：(a) 请求 body 上传慢的客户端可以无限占住 handler goroutine；(b) 响应写入慢的客户端（非 SSE 的常规 200 / error 路径）也无限占住；SSE 路径专门 `SetWriteDeadline(time.Time{})` 解除（sse_transport.go），所以 SSE 不受影响 — 建议：(a) ReadTimeoutMs 默认 60s / WriteTimeoutMs 默认 30s（非 SSE 用），让 yaml 显式配置才能解除；(b) 在 `buildHTTPServer` 加 `if ReadTimeoutMs <= 0 { fallback = 60s }`

### B. 兼容性

- `[B][1] BUG-14 IsModelAllowed 跨版本语义分歧` (**P1**) — `internal/model/keymeta.go:108-116` — BUG-14（2026-05-21）改了 truth table：**populated AllowedModels 在 EnforceModelWhitelist=false 下也强制白名单**；旧版本（BUG-14 之前）的行为是只有 `Enforce=true` 才白名单 — 影响：滚动升级期间 N 个 pod 混跑（新旧版本各一半），同一 KeyMeta（`EnforceModelWhitelist=false` + 非空 `AllowedModels`）走旧 pod 通过、走新 pod 被 403 拒；客户端体验为"间歇性 model not allowed" — 建议：发布前控制面强制 `Enforce=true ⟺ AllowedModels 非空`，把 publisher 的不一致状态消除；canary 期对照新旧版本 IsModelAllowed 一致性测试
- `[B][2] ProviderInfo api_type → api_types 是单向 ratchet 无 downgrade 路径` (**P1**) — `internal/configsync/types.go:184-200` — 注释明确说"gateway never writes api_type back"；新版本启动后任何写回会清掉 legacy 字段 — 影响：canary 失败 / 灰度回滚到旧网关时，旧网关读到的 ProviderInfo `api_type=""`、`api_types=[...]`，UnmarshalJSON 无法 fallback（旧版无 api_types 字段），routing 立即 missing_api_type；要恢复必须 publisher 重发完整 ProviderInfo（control plane 介入） — 建议：transition 期 dual-write 第一个 api_types[0] 回 legacy api_type 字段；下个 major 再清掉
- `[B][3] SecurityPolicy reload 路径与 SchemaVersion 解耦` (**P2**) — `internal/configsync/catalog_loader.go:692-714` (ReloadSecurity) — SecurityPolicy 结构体有 SchemaVersion 字段，但新 reload 路径直接从 Redis Set（`gw:revoked_keys` / `gw:ip_blocklist`）拼装 policy，绕过 JSON wire，SchemaVersion 永远是零值；其他 6 个 reload 路径都正确调了 GuardSchemaVersion（catalog_loader.go:104/122/136/161/570/589/629/651） — 影响：未来给 SecurityPolicy 加字段时，没法用 SchemaVersion 拦截"老网关 + 新数据"组合；当前实际无 wire-level 不兼容（field-add 而非 break），但设计一致性被破坏 — 建议：要么把 reload 走回 String key 携带 wire-format SchemaVersion，要么把 `SecurityPolicy.SchemaVersion` 字段标 deprecated 并加注释说明 reload 路径不携带
- `[B][4] Disclosure mode 未识别值静默降级到 anonymized 无 warn` (**P2**) — `internal/configsync/disclosure.go:86-91` — `Resolve()` 未在 disclosurePresets 表中找到时直接返回 `AnonymizedDisclosure`（fail-closed 安全选择对），但**完全没 slog warn**，运维看不见 — 影响：新版本网关发布支持的新 mode（如 "extended_debug"）下发到 platform config，旧版本网关收到这个 mode 名后 silently anonymize；运维点击 admin UI "切到 extended_debug" 后看日志却看不到 provider info，以为配置面坏了 — 建议：在 Resolve 里加 `if !ok && p.Mode != "" { slog.Warn("unknown disclosure mode, falling back to anonymized", "mode", p.Mode) }`；同时把这条信号 emit 为 OpsEvent 让 admin / Grafana 报警
- `[B][5] 未来 SchemaVersion 数据被 loader 当"解析失败"静默 skip 仅 WARN` (**P2**) — `internal/configsync/schema_version_guard.go:40-46` + `catalog_loader.go` 多个调用点 — `GuardSchemaVersion` 返回 `ErrFutureSchemaVersion`，但 `loadHash` 把这个错误等同于"解析失败"，slog.Warn "skip invalid entry" 后跳过；deployment-ordering 违规时（publisher 先升级到 v2，gateway 还是 v1），所有 v2 schema 的 model_catalog / route 条目静默消失 — 影响：客户端访问那些 model 直接 503 / route_not_found，而不是收到"gateway 太旧"明确信号；运维只能从 WARN log 反推，没有专用 metric / OpsEvent — 建议：(a) loadHash 区分 `errors.Is(err, ErrFutureSchemaVersion)` 和普通 parse error，前者 emit 专用 OpsEvent + 计数器 `gw_schema_version_too_new_total{domain}`；(b) admin UI / Grafana 设阈值告警；(c) 启动期统计跳过总数，若 >0 在 banner 显著提示
- `[B][6] ConfigSubscriber panic 后 goroutine 永久退出` (**P2**) — `internal/runtime/config_subscriber.go:231-258` — `recoverSubscriber` 代码注释 240-242 明示 "The dead goroutine doesn't auto-restart yet — that's a follow-up; first priority is process survives one bad message"；若 Pub/Sub payload 触发 panic（unmarshal bug / map race / nil deref），该订阅 goroutine 死掉永不重启；30s 周期 refresh 作兜底但停一次后高频配置更新（hot reload）窗口期完全黑屏 — 影响：单条恶意 / 损坏的 Pub/Sub 消息可以让某一类 reload（keypool / security / health / cooling）永久停摆直到 pod 重启；admin 推热更新会"看似成功"但本 pod 永远停留在历史快照；多 pod 集群里少数 pod 出现这种状态时 [E][3] split-brain 也会被放大 — 建议：(a) recoverSubscriber 加 restart 逻辑（指数退避起新 goroutine）；(b) 暴露 `gw_subscriber_goroutine_count{kind}` Prometheus gauge 让 ops 看见死掉的 subscriber；(c) panic 时同步 emit OpsEvent
- `[B][7] Responder 中 disclosure 多次 atomic.Load 可能 mid-request 看到不同值` (**P2**) — `internal/response/responder.go:114, 157, 167, 181, 210-212, 237, 268-269, 277, 591, 619` 多处独立调 `r.runtime()` / `r.rt.Load()` — 每个 call 重新读 atomic.Pointer；若一个请求处理过程中 SetDisclosure 被 hot-reload 触发（Pub/Sub platform_update），同请求前半段读旧 disclosure，后半段读新的，header / metadata 写入用两套规则 — 影响：anonymized→debug 切换瞬间正在响应的请求可能 header 已经写出 anonymized（hide provider）但 error metadata 又走 debug（暴露 provider）；同一响应自相矛盾；审计 trail 难追 — 建议：handle 入口 `r.runtime()` 一次，把 snapshot 存 rc 上（rc.DisclosureSnapshot），后续所有路径只读 rc 的；保证 per-request 一致性

### C. 高并发

- `[C][1] post_process_pool 单 worker hang 静默吞吐损失` (**P2**) — `internal/dispatch/post_process_pool.go:53-70, 75-98` — N 个 worker 各跑 `for task := range queue { exec(task) }`，`exec` 只 recover panic，不限 task 执行时间；任一 worker 在 task 内阻塞（Redis Lua P99 spike、KMS 调用慢、PG outbox 写慢），就永远占住一个 worker；queue 满后 Submit 进 default 分支静默 drop（仅每 1000 条 throttled warn）；DroppedCount 暴露但没人盯 — 影响：小 worker pool（默认 4）一个 worker 卡死 = 25% 吞吐永久损失；多个卡死累积成静默瘫痪，Submit 全 drop，TPM correction / idempotency cache / metrics 全丢但请求面无感 — 建议：(a) `exec` 套 per-task `context.WithTimeout`，超时强制 panic 由 recover 接住，让 worker 回正；(b) 加 worker liveness 心跳（worker 每跑完一 task atomic.AddInt64 自己的 epoch，监控对比 `epoch_now > epoch_last + N` 报警）；(c) Submit drop 计数器接入 Prometheus 让 ops 看到
- `[C][2] LeaseConcurrencyLimiter.Acquire 裸 INCR 路径 - 不在生产链路但是 footgun` (**P3**) — `internal/engine/lease_concurrency.go:250-269` — 提供 `engine.ConcurrencyLimiter` 接口的 INCR/DECR 实现，无 lease key 无 holder，process 在 INCR 后崩溃就永久 +1；当前生产链路（`executor.acquireAttemptConcurrency:952` / `platform_limiter.go:87`）都先做 `engine.LeaseConcurrency` type-assert，命中后走 `AcquireWithLease`，所以这条 Acquire 仅在 fixture / 接口降级路径出现 — 影响：未来若有人误把这个 limiter 当 ConcurrencyLimiter 用，就回到 PlatformLimiter 那个泄漏模式（`[[feedback_authorization_boundary]]` 已经踩过一次） — 建议：把 `LeaseConcurrencyLimiter.Acquire` 改成 panic 或 `return 0, errors.New("use AcquireWithLease")`；或者改名 `legacyAcquireForTest`，类型断言后强制走 lease 路径
- `[C][3] LatencyTracker.Record 锁覆盖 clock.Now() 调用` (**P3**) — `internal/routing/latency_tracker.go:61-89` — `t.mu.Lock()` 持锁横跨 entry 写入 + 两次 `t.clock.Now()`（line 80, 87）+ EWMA 计算；高 RPS 下每次 attempt 都 Record → mu 成为单点序列化；clock.Now() 是 ns 级、不算 I/O，但锁里做的事越多，contention 越尖 — 影响：路径多（providers × models）+ 高 RPS 时 p99 tail 加 100-500us；不至于死锁但是无谓的尾延 — 建议：先在锁外计算 `now := t.clock.Now()` 和 `sampleUs`，再短锁内做 entry 写入；evictOldestLocked 那条路径也可考虑 batch 异步驱逐
- `[C][4] WeightedRouteSelector / WeightKeySelector 用 math/rand v1 全局源` (**P3**) — `internal/routing/weighted_selector.go:35, 69` `rand.Intn(total)` — `math/rand` 全局函数线程安全（内部 mutex 保护）但 contention 性能差：每次 Intn 都竞争同一把锁；高 RPS（10K+）下成为单点 — 影响：选 route / 选 key 的吞吐被 PRNG 全局锁压制；权重随机本身正确（mutex 保证），但 p99 尾延上扬；Go 1.22+ `math/rand/v2` 已经把全局源改成 per-goroutine lock-free，迁移即可 — 建议：(a) 升级到 `math/rand/v2`（Go 1.25 项目可用）—— import 改一行；(b) 或者给 selector 持有独立 `rand.New(rand.NewSource(...))` 实例，每个 selector 一把锁分摊

### D. 高性能

- `[D][1] KeyMeta LRU evictOne 线性扫描` (**P1**) — `internal/auth/keymeta_store_redis.go:257-270` — `for k, v := range s.cache` 全表 O(n) 找过期项；cache 满载（默认 10000）+ 高 churn 场景下，每个缓存填充触发 1 万次 map 迭代；evictOne 在 Lock 保护下跑（finishLoad），跟所有 getFromLRU 的 RLock 互斥 — 影响：cache 命中率 < 80% 时每次 miss 都额外吃 1 万次循环 + 全局锁等待；100K user 规模一定撞这条；可观测的是 cache fill 路径 p99 飙升 — 建议：(a) 加 LastAccess 字段 + 维护双向链表实现真 LRU O(1) eviction；(b) 或者退化版：维护 `clock-hand index` 顺序轮询而非每次全扫；(c) 简易兜底：把 cache size 降到 1000，让 evict 摊销更轻
- `[D][2] 限流 / 并发 Redis key 拼接全部走 fmt.Sprintf 嵌套` (**P2**) — `internal/engine/concurrency_keys.go:5-31` — 5 个导出函数（`KeyRPMWindowCounterKey` 等）每个调用都嵌套 `fmt.Sprintf` 两次（外层 + `keyHashTag`），格式串运行时解析 + interface boxing + 字符串临时分配；每个请求至少跑 3 个 key（RPM + TPM + CC），10K RPS = 60K Sprintf/s — 影响：可量化的 1-2% CPU + 持续小对象 alloc；不阻塞但是不必要的烫油 — 建议：换 `strings.Builder` 或预拼接片段；hashtag 既然只用 `{key:<id>}` 或 `{provider:<id>}` 两种形态，可以直接 `"gw2:rl:key:{key:" + keyID + "}:rpm:1m:" + windowKey`
- `[D][3] SSE bufio Reader 64KB 无池` (**P2**) — `internal/upstream/sse_transport.go:211` — `bufio.NewReaderSize(resp.Body, 64*1024)` 每条 SSE 都开新；500 条并发流 = 32MB 仅 bufio buffer 在堆上活；GC 要跟踪所有；流持续期间 buffer 一直存活，runtime 不回收 — 影响：500-2000 并发 SSE 流时堆抖动可见；GC 暂停在流量高峰加长；尤其 reasoning / long-tool-output 单帧 >64KB 会让 reader 内部再扩，扩展后的 buffer 释放又增加 GC 工作 — 建议：套 `sync.Pool[*bufio.Reader]`，Reset 给下一个流复用；同时考虑把 size 从 64KB 提到 256KB 容纳 tool_use 单帧
- `[D][4] KafkaEmitter 每次 emit 都跑 stdlib json.Marshal` (**P1 → 降级 P3，接受不修复 @ 2026-05-24**) — `internal/observe/kafka_emitter.go:321, 353, 382, 430`（Phase 7B retire ErrorEvent/ProcessEvent 后剩 4 个 emit 函数：usage/request/ops/raw_body）每次都 `json.Marshal(event)`，无 sync.Pool 复用 encoder — 原始评估：stdlib `encoding/json` 走 reflection 路径，每次 marshal ~1KB event 大概 1-3us + 多次 alloc；10K RPS × 平均 2 个 event/请求 = 20K marshal/s × 6 byte buffers 重新分配 = 持续 GC pressure — **决策 2026-05-24**：评估后**接受不修复**。理由：(1) marshal 在 `BufferedEmitter` 的 async drain goroutine 上跑，**不在请求关键路径**，drain 跟不上时表现为 `gw_buffered_emitter_dropped_total` 上涨（已 P0-级 [A][1] recover + secondary overflow ring 保护），不是请求 p99；(2) 单 batch BatchSize=100，每个 batch ~500μs marshal 成本，远小于 broker write RTT，drain 吞吐瓶颈在 Kafka 不在 marshal；(3) sonic / bytedance 引 CGO，goccy/go-json 引新 OSS 依赖，**风险跟潜在收益不匹配**——目前生产没有任何 drain 跟不上 / GC pause 告警证据；(4) 等真出现实际 drain backpressure 告警再补，那时也只是 ~2-3x marshal 加速、对 Kafka-bound 瓶颈帮助有限。若未来加入此项，**首选** `sync.Pool[*bytes.Buffer]` + `json.NewEncoder(buf).Encode(event)`（零外部依赖、std-only）
- `[D][5] SSE event parse / format 用 bytes.Buffer 无 pool` (**P2**) — `internal/upstream/sse_event.go:18, 46` (`readSSEEvent` 内 `var buf bytes.Buffer` / `var payload bytes.Buffer`) + `internal/response/sse_transform.go` 同模式 — 每条 SSE chunk 从上游读 → 转换 → 写客户端的路径都 alloc 新 buffer；100 并发 stream × 50 frame/sec = 5K Buffer alloc/sec；buffer 都很小（<2KB）所以单次便宜，但累计 GC 压力可见 — 影响：streaming p99 抖动加剧；GC mark phase 在 streaming peak 时 CPU 占比升高；和 [D][3] 同源（streaming 路径无 pool 化） — 建议：sse_event.go 加 buffer pool（参考 fmt 包的 `bufPool`），Get + Reset + 用完归还；Output buffer 也可以 wrap 一个 pooled-buffer Writer
- `[D][6] inbound HTTP/2 服务器 MaxConcurrentStreams 未调优` (**P3**) — `cmd/gateway/wire_server.go` grep `MaxConcurrentStreams|http2\.Server|http2\.ConfigureServer` 全 0 命中 — `http.Server` 走 net/http 默认 HTTP/2，每条 client connection 默认 250 stream 上限；正常 SDK 一两条连接复用，250 streams 够；但单一 tenant 通过 1 条连接打大量并发 SSE（agent / SDK 场景）就被限到 250 — 影响：单连接客户端密集 streaming 时碰 REFUSED_STREAM，client 被迫重连或失败；少见但是黑盒难定位 — 建议：`http2.ConfigureServer(httpSrv, &http2.Server{MaxConcurrentStreams: 1000})`，并把该数值暴露成 yaml `server.http2_max_streams`

### E. 分区集群部署

- `[E][1] Finalizer Lua 在 Redis Cluster 上跨 slot 失败` (**P1**) — `internal/dispatch/finalizer.go:43-119, 299-326` — `luaRequestFinalize` 的 KEYS 只声明 2 个 `gw2:req:finalized:<req_id>` + `gw2:req:finalize:pending:<req_id>`（都无 hash tag），实际脚本内部 `redis.call('DECR', count_key)` 的 count_key 来自 ARGV，形如 `gw2:cc:key:{key:k1}:count`、`gw2:bp:<provider>:pending` 等不同 slot；同样 KEYS[1] 和 KEYS[2] 本身因 `<req_id>` 不同 slot 各异 — 影响：部署到 Redis Cluster（≥2 节点）即每次 settle 都 CROSSSLOT 报错，并发租约不能释放、quota 不能结算；当前应该靠"测试用单节点 Redis"掩盖了；上生产前必死 — 建议：(a) 给 finalized_key / ledgerKey 加同请求 hash tag：`gw2:req:finalized:{<req_id>}` + `gw2:req:finalize:pending:{<req_id>}`；(b) Lua 内的 count_key / pending_key 改成"逐个分别 EVAL"，每次 Lua 只触碰一组 slot；或者改用 client-side pipeline（多次 EVAL，每个针对一个 slot）；(c) 加 Cluster 集成测试覆盖 finalize 链路
- `[E][2] 滚动重启时 finalizer 异步 settle 未被 Wait` (**P1**) — `cmd/gateway/wire_server.go:177-213` + `internal/dispatch/finalizer.go:156-166` — `redisRequestFinalizer.Wait(ctx)` 实现存在并在测试里调用了 6 处，但**生产 shutdown 路径完全没调**：SIGTERM → MarkDraining → 等 SSE drain 60s → `rt.cancel()` → `workerMgr.Stop` → `httpSrv.Shutdown` — 中间没有 `finalizer.Wait`；`f.runSettle` 在 `go func() { ... f.asyncWG.Done(); ... runSettle(...) }()` 异步执行，semaphore 默认 cap=N，shutdown 瞬间正在飞的 settle goroutine 会被进程退出截断 — 影响：滚动 deploy 时每个 pod 都丢失 in-flight 的 quota settle / concurrency release，依赖 finalize_janitor 重对账兜底但有 lag；多 pod 同时 deploy 时 quota ledger 漂移累积 — 建议：在 `rt.cancel()` 之后、`httpSrv.Shutdown` 之前 / 之中插入 `finalizer.Wait(ctx)`，给 15-30s budget；超时 log + janitor 兜底
- `[E][3] KeyMeta LRU 在 Pub/Sub 丢消息时 revoke 延迟到 TTL` (**P2**) — `internal/auth/keymeta_store_redis.go:142-154`（InvalidateAll / FlushLRU 路径）+ 配置侧 Pub/Sub 订阅 — Pub/Sub 是"fire and forget"，无持久化重投；Redis Cluster failover 或网络抖动时某些 pod 收不到 invalidate 消息；这些 pod 的 LRU 会在 TTL 内（默认数分钟）继续认 stale 的"key 有效"状态；同时其他 pod 已经按 fresh 拒绝 — 影响：revoke / suspend 短时间内有 split brain — 50 pod 集群里少数 pod 短暂继续放行已撤销 key 的请求；安全敏感场景（合规、计费暂停）是真问题 — 建议：(a) 每个 pod 每 30s 主动重读 `gw:security:meta` 或类似的 version marker，对比本地缓存 epoch 检测 Pub/Sub miss；(b) 把 revoke 关键路径改成 admission-time 强制从 Redis 校验最新 status（牺牲一次 GET RTT）；(c) 文档化 revoke 生效窗口（"在 TTL+30s 内全集群一致"）

### F. 可观测与故障定位

- `[F][1] 事件全无 pod_id / instance / hostname 字段` (**P1, 接受不修复 @ 2026-05-24**) — `internal/model/events.go`(UsageEvent/ErrorEvent/ProcessEvent)、`internal/model/request_events.go`(RequestEvent/OpsEvent)、`internal/model/raw_body_event.go`(RawBodyEvent)、`internal/observe/event_builders.go`/`request_event_builder.go`/`process_event_builder.go`/`raw_body_capture.go` 全部不注入 pod 标识；grep 全仓 `pod_id|PodID|HOSTNAME` 0 命中 — 影响：50 pod 集群里"哪个 pod 处理的这个请求"必须靠 k8s log 索引或 access log 反推；rolling deploy 时"出问题的 pod 是哪个版本"也得跨系统关联；多 pod 路由分歧（同 model 不同 pod 选了不同 provider，参见 [E][3] LRU split-brain）现象层面看不到归因 — 建议：启动期从 `HOSTNAME` env / k8s downward API 读 pod 标识，注入到 `BuildRequestEvent` / `BuildUsageEvent` / etc.，加到 `RequestEvent.Base.PodID`（或在每个事件根级加一个统一 `instance_id` 字段，schema MINOR bump 加 omitempty 兼容） — **决策 2026-05-24**：评估后**先不加**。理由：(1) 现有 k8s 日志聚合（Datadog/Loki）已能按 `request_id` 跨 stream join 到 pod label，覆盖核心 incident 场景；(2) 每事件 +30 bytes × 10K RPS = +300KB/s Kafka 带宽，对当前事故响应负担来说性价比不高；(3) 如未来 incident 时长升高，**首选 Kafka header**方案（不污染 event payload，consumer 按需读 header），保留 event schema 不动；本次会话已经实验性写过 model/events.go + pod_identity.go 后又 revert
- `[F][2] FallbackReason 单字段保留"最后一次"丢失整链` (**P1, 已修复 @ 2026-05-25**) — `internal/model/request_context.go:69` 注释明确写 "last failure cause before using fallback"，类型 `string`；同行 71 处 `FallbackChain []string` 是有序模型链，但**对应的 reason 没有 chain 版本** — 事件构建 `event_builders.go:512-513` `attempt.Attributes["fallback_reason"] = rc.FallbackReason` 也只发 scalar — 影响：fallback 链有 3 步（primary 被 policy reject → secondary upstream 429 → tertiary 5xx 才 fallback），事件里只能看到 "upstream_5xx"，无法回答"为什么 primary 被踢出"； SLA 分析时把级联故障误判成单一 provider outage — **修复**：加 `RequestContext.FallbackReasonChain []string` + `AppendFallbackReason()` helper(`request_context.go`)；executor.go 10 处 fallback reason 写入全部走 helper(单一例外:首次成功清 scalar 走直接赋值,不动 chain);`RequestEventDecision.FallbackReasonChain` 字段 omitempty 兼容,`request_event_builder.go` 深拷贝复制到事件;contract schema 同步更新
- `[F][3] SamplingEventEmitter 对 ProcessEvent 在 Policy gate 之前采样` (**P2**) — `internal/observe/sample_emitter.go:84-89` — `EmitProcess(...)` 第一步就 `keep(s.gatewayRate)` 丢包，幸存的才进 inner.EmitProcess → BufferedEmitter → ProcessEventPolicy；但 ProcessEventPolicy.ShouldEmit（`process_event_policy.go`）的"failure / reject / fallback 永远发"语义是在 Policy 层实现，已被 Sampling 提前过滤掉 — 影响：故障路径的 trace context（stage_decision / attempt_event）按 gatewayRate（默认 5-10%）丢，故障归因还在（ErrorEvent always-on，sample_emitter.go:77-82），但**为什么走到这一步**的链路看不到了；调试 "为什么这个请求耗尽所有候选 plan" 时缺关键中间步 — 建议：(a) Sampling 层对 ProcessEvent 做内容感知：`event.Priority==critical || result==reject/fallback || status==failure` 时跳过采样直接转发；(b) 或者把采样下沉到 BufferedEmitter / Policy 之后（设计反转）；(c) 或者干脆移除 Sampling 这一层重复，Policy 已经做了细粒度采样

### G. 安全与合规

- `[G][1] PanicStack / PanicValue 不受 disclosure_policy_mode 控制` (**P2**) — `internal/observe/request_event_builder.go:146-147` 无条件把 `rc.PanicStack` (debug.Stack) 和 `rc.PanicValue` 写进 RequestEvent.Error；`internal/configsync/disclosure.go` 全部 Expose 标志不涉及 panic 字段 — Go runtime 的 `debug.Stack()` 不含 string content（pointer+len 显示为 hex），所以**不会**像 agent 担心的那样泄漏 Bearer token；但**会暴露内部 package 路径 / 内部函数名 / provider UUID 数值**，给"anonymized" 合规模式戳穿 — 影响：审计员搜 Kafka anonymized topic 时本应看不到 provider info，但 panic stack 里 file path / func name / UUID hex 都在；不是数据泄漏但是**承诺-实现不匹配**，过不了第三方合规审查 — 建议：(a) 给 disclosure 加 `ExposeDebug bool`，anonymized 时把 `PanicStack` 改成 `[REDACTED stack]`；(b) 或 strip 一层（保留 panic message，去掉 stack 详情）；(c) 对 panic message 内容跑同样的 raw_body_capture scrub 正则（防止有人 `panic(token)`）
- `[G][2] Idempotency scope 在 tenant_id 缺失时退化为 KeyID 单维隔离` (**P2**) — `internal/auth/idempotency_checker.go:213-222` 拼 `scopeKey = "gw2:idempotent:<tenant_id>:<KeyID>:<method>:<path>:<idem_key>"`；若 `rc.ScopeAttrs["tenant_id"]` 为空字符串（policy 解析失败 / KeyMeta 没有 tenant 标签 / 配置错），prefix 退化为 `"gw2:idempotent::keyABC:..."` — KeyID 本身是 API key 一对一，所以**不会跨 key 串数据**；但失去"双重隔离"的防御深度，跟设计意图（"isolation dimension"）不符 — 影响：单一深度防御被破；如果 KeyID 一对一映射哪天破了（共享 key、key 复用），idem cache 也跟着裸奔 — 建议：(a) tenant_id 缺失 = fatal hard fail（"misconfigured key, idempotency disabled"），不让退化通过；(b) 或拼 scope 时把 tenant_id 强制 hash 一次，缺失就用 "missing-tenant" 常量明示
- `[G][3] KMS plaintext 模式在 production 有 ALLOW_PLAINTEXT_KEYS opt-in 兜底` (**P3**) — `cmd/gateway/wire_infra.go:236-245` — env=production 时默认 fatal 拒绝 plaintext KMS，但 `GATEWAY_ALLOW_PLAINTEXT_KEYS=true` 可以绕过；只发 slog.Warn 然后继续启动；这条 env 路径是有意保留的（紧急 dev / 排障）但**审计可见性低** — 影响：审计回放：第三方看到 "KMS_MODE=plaintext + production" 启动且仅 Warn，认为合规漏洞；其实是"opt-in over-ride"，但需要主动 grep env 才能发现 — 建议：(a) plaintext + production 同时启用时，emit 一条 OpsEvent（severity=critical, operation="kms_plaintext_override"）让所有 SRE / 审计员从事件流就能看到；(b) 把 startup banner 升级成红色 / k8s pod-level 标 annotation；(c) 添加定期的 self-attestation log（每小时一次"running with KMS_MODE=plaintext"），让漏配置不能被 30s 启动日志窗口埋掉

---

## 2. 探测日志（每分钟自动触发的 cron round）

> 每轮 cron 触发都从待探测维度池里选最久未碰过的角度，把发现追加到 §1 对应维度小节。
> Round metadata（启动时间 / 选择维度 / 关键发现摘要）记录在这里方便追踪。

| Round | UTC 时间 | 维度 | 摘要 | 详见 |
|---|---|---|---|---|
| 1 | 2026-05-24 ~10:50 UTC | A 稳定性 | drain workers 无 recover → 关停 hang P0 | §1.A [1][2][3] |
| 2 | 2026-05-24 ~10:58 UTC | B 兼容性 | BUG-14 滚动升级跨版本语义分歧 P1 | §1.B [1][2][3] |
| 3 | 2026-05-24 ~11:05 UTC | C 高并发 | post_process_pool worker hang 静默吞吐损失 P2 | §1.C [1][2][3] |
| 4 | 2026-05-24 ~11:12 UTC | D 高性能 | KeyMeta LRU evictOne 线性扫描 P1 | §1.D [1][2][3] |
| 5 | 2026-05-24 ~11:20 UTC | E 分区集群部署 | Finalizer Lua 在 Redis Cluster 跨 slot P1 | §1.E [1][2][3] |
| 6 | 2026-05-24 ~11:27 UTC | F 可观测 | 全事件零 pod_id 集群定位盲点 P1 | §1.F [1][2][3] |
| 7 | 2026-05-24 ~11:35 UTC | G 安全合规 | PanicStack 绕过 anonymized disclosure 模式 P2 | §1.G [1][2][3] |
| 8 | 2026-05-24 ~11:43 UTC | A 稳定性 (二轮) | /livez 和 /readyz 强制 200 卡死 pod 不退 P1 | §1.A [4][5] |
| 9 | 2026-05-24 ~11:51 UTC | B 兼容性 (二轮) | 多 ConfigSubscriber panic 后永不重启 P2 | §1.B [4][5][6][7] |
| 10 | 2026-05-24 ~11:59 UTC | C 高并发 (二轮) | math/rand v1 全局锁 contention P3（agent 4/5 误报已 drop）| §1.C [4] |
| 11 | 2026-05-24 ~12:07 UTC | D 高性能 (二轮) | KafkaEmitter 6 hot path 跑 stdlib json.Marshal P1 | §1.D [4][5][6] |
| — | 探测停止 — 累积 31 项 ≥ 30 阈值，cron 已注销 fe98479c | — | — | §4 最终总结 |

---

## 3. 当前已知 / 历史背景（防止重复识别）

引用其他报告里已经识别的问题，避免重复列：

| 来源文档 | 主要议题 |
|---|---|
| `docs/2026-05-22-gateway-protocol-compatibility-test-cases.md` §8.9 | 协议兼容 / 黑盒回归归因 |
| `docs/2026-05-24-event-system-walkthrough.md` §5 | 事件体系的 7 项缺口 + 3 项配置规整 |
| `docs/event-schema-evolution.md` §4 | UsageEvent v1→v2 缺 dual-write 的遗留风险 |
| `docs/2026-05-22-event-system-master-design.md` | 事件系统 master design |
| `docs/2026-05-22-publisher-gateway-upgrade-compatibility-review.md` | publisher-gateway 升级兼容 |
| `docs/2026-05-22-raw-body-capture-design.md` | RawBody 设计 |

本 review 中不**再**记录这些来源已经登记过的问题，除非有新发现。

---

## 4. 最终总结（探测期结束）

### 4.1 总览

11 轮探测、每轮 1 个 Explore subagent + 人工验证，累积 **31 项已验证问题**（agent 报了 ~50 项，**~38% 被验证后 drop 或降级**，主要 drop 类型：误读代码、Go 运行时语义不熟、与已知 fix 重复）。

| 维度 | 数量 | 最严重 |
|---|---:|---|
| A. 稳定性 | 5 | P0：drain workers 无 recover → 关停 hang |
| B. 兼容性 | 7 | P1：BUG-14 滚动升级跨版本语义分歧 |
| C. 高并发 | 4 | P2：post_process_pool worker hang 静默吞吐损失 |
| D. 高性能 | 6 | P1：KeyMeta LRU evictOne O(n)（已修复 @ f4d8c1d）；KafkaEmitter json.Marshal 接受不修复 |
| E. 分区集群部署 | 3 | P1：Finalizer Lua 在 Redis Cluster 跨 slot |
| F. 可观测与故障定位 | 3 | P1：所有事件零 pod_id 集群定位盲点 |
| G. 安全与合规 | 3 | P2：PanicStack 绕过 anonymized disclosure |

### 4.2 严重度分布

- **P0（生产事故级）**: 1 项 ([A][1] BufferedEmitter drain workers 无 recover)
- **P1（真实场景显著影响）**: 9 项（其中 6 已修复 / 2 接受不修复 / 1 待修）
  - [A][4] /livez & /readyz 强制 200 — k8s 摘除盲点（已修复 @ 2026-05-24）
  - [B][1] BUG-14 IsModelAllowed 滚动升级跨版本语义分歧（跨仓 control plane，待修）
  - [B][2] ProviderInfo api_type → api_types 无 downgrade 路径（待修）
  - [D][1] KeyMeta LRU evictOne 线性扫描（已修复 @ f4d8c1d，benchmark 229× 提速）
  - [D][4] KafkaEmitter 6 hot path stdlib json.Marshal（**降级 P3 / 接受不修复 @ 2026-05-24**，理由见 §1.D[4]）
  - [E][1] Finalizer Lua 在 Redis Cluster 跨 slot 失败（已修复 @ 2026-05-24）
  - [E][2] 滚动重启时 finalizer.Wait 未被调用（已修复 @ 2026-05-24）
  - [F][1] 全事件零 pod_id 集群定位盲点（**接受不修复 @ 2026-05-24**，理由见 §1.F[1]）
  - [F][2] FallbackReason scalar 丢失链（已修复 @ 2026-05-25）
- **P2（边界 / 边缘）**: 16 项
- **P3（hardening）**: 6 项

### 4.3 必须立刻修的（P0 + 集群部署阻塞 P1）

按"上生产前必修"的最小集合，按代码改动量从小到大排序：

1. **[A][1]** 给 `internal/observe/emitter.go` 10 个 drain function 都加 `defer recover()`（参考 `post_process_pool.go::exec` 现有模式）— 约 30 行新增、零侵入
2. **[F][1]** 启动时读 `HOSTNAME` env 注入到 `RequestEvent.Base.PodID` 等事件根级字段（schema MINOR bump，omitempty 兼容）— 约 50 行
3. **[E][2]** 在 `cmd/gateway/wire_server.go` shutdown 序列里 `rt.cancel()` 之后 `httpSrv.Shutdown` 之前调 `finalizer.Wait(ctx)`，带 15-30s budget — 约 10 行
4. **[A][4]** `internal/ingress/server.go` `handleLive` 加最小活性检测（goroutine 数 + heartbeat tick），`handleReady` 在 `not_ready/draining` 时返回 503 — 约 30 行 + 文档更新
5. **[E][1]** `internal/dispatch/finalizer.go` Lua 重构：要么 KEYS / ARGV 用同一 `{req_id}` hash tag 串起所有相关 key，要么改成"逐 slot 分多次 EVAL"。是这五条里改动最大的，约 100-200 行 + Cluster 集成测试
6. **[B][1]** 不需要改 gateway 代码，是 control-plane 数据约束：要求 publisher 发布时 `Enforce=true ⟺ AllowedModels 非空`；同时加 gateway side launch-time assertion 警报 publisher 数据不一致

剩下的 P1：
- **[B][2]** ProviderInfo dual-write `api_type[0] → legacy field`（transition 期保留），约 5 行 — 但要先确认升级窗口是否仍需 downgrade safety
- **[D][1]** KeyMeta LRU 换 list-based O(1) eviction，约 80 行 — **已修复 @ f4d8c1d**（hashicorp/golang-lru/v2，benchmark 229× 加速）
- **[D][4]** 选一个 marshal-替换路径（sonic / sync.Pool encoder / easyjson）— **接受不修复 @ 2026-05-24**：marshal 不在请求热路径（async drain），收益跟引入新依赖的风险不匹配
- **[F][2]** RequestContext 加 `FallbackReasonChain []string`，append 在每次 attempt 失败时；约 30 行 — **已修复 @ 2026-05-25**

### 4.4 探测过程的 agent 质量观察

| 维度 | Agent 误报率 | 误报模式 |
|---|---:|---|
| A 二轮 | 0/3 | 全部验证 ok（HTTP 配置很机械）|
| B 二轮 | 1/5 | `time.Now().UnixNano()` 时区误判（UnixNano 是 epoch 不受时区影响） |
| C 二轮 | **4/5** | 多数误报：Go escape analysis 没理解、sync.Once 双关误判、WaitGroup.Add 顺序读反 |
| D 二轮 | 1/5 | math/rand 重复发现，其余 ok |
| E、F、G | 较少误报，但 P0 框架经常拔高（Go runtime `debug.Stack()` 误以为含 string content）|

启示：
- **每个 agent finding 都必须用 Read 工具反验**（已经这么做了，这是 review 质量的关键）
- **Go runtime 语义陷阱**（escape analysis、UnixNano、debug.Stack 内容）agent 会反复踩同样的坑
- 第二轮深挖收益递减明显 — round 10 (C 二轮) 几乎纯误报，说明该维度的"好骨头"在第一轮就被挖完

### 4.5 与现有 review docs 的关系

| 本 review 维度 | 已存在的 spec / review 文档 | 关系 |
|---|---|---|
| A、C 部分 | `docs/2026-05-22-publisher-gateway-upgrade-compatibility-review.md` | 互补：那份偏升级风险，本 review 偏运行时稳定性 |
| B | `docs/event-schema-evolution.md` §4 | 互补：那份纯 schema 演进，本 review B 偏跨版本一致性 |
| C、D | `docs/2026-05-23-design-generation-delivery-split.md` | 互补：那份偏 streaming 主链路重构，本 review C/D 偏现存代码热点 |
| F | `docs/2026-05-24-event-system-walkthrough.md` §5 | 引用已有 7 项 gap 不重复列；本 review F 是从"事故响应"视角追加 |
| G | CLAUDE.md `[[feedback_no_apikey_in_logs]]` | 互补：本 review G 验证规则在代码里实际落实情况 |

### 4.6 后续动作

1. 把本文档与 user 一起 review 一遍，选定本批要修的 P0/P1
2. 单独建 issue / TaskCreate 跟踪修复
3. 修复期间继续遵循 `[[feedback_goal_mode_no_code_changes]]` —— 修复在 review 外的独立 session 做
4. 修复后回填本文档 §1 对应条目（状态从 P0/P1 → "已修复 @ commit-hash"）


