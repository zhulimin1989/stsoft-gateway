# Gateway 架构分析(2026-05-18)

外部 reviewer 视角的一次系统性梳理,内容覆盖:整体设计、5 个核心设计点、热路径 Redis 调用统计、4 个难点、5 个关键点。配合 `docs/技术架构总览_2026-05-09.md` 阅读。

---

## 一、整体设计:Pub/Sub-driven 控制面/数据面分离

```
                                    PostgreSQL (publisher outbox)
                                          ↑
┌──────────────┐    HTTP API    ┌───────────────────┐
│ Admin /      │ ─────────────► │   PUBLISHER       │
│ Control-     │                │   (单写者,跨域单事务)│
│ Server       │                └───────────────────┘
└──────────────┘                          │
                              outbox worker│ (PG row → Redis op)
                                          ↓
                                      ┌────────┐  pub/sub  ┌─────────────┐
                                      │ REDIS  │ ────────► │   GATEWAY   │
                                      │ (单读) │           │  (N pod 横扩)│
                                      └────────┘           └─────────────┘
                                          ↑                       │
                                          │← 限流/CB 跨 pod 协调 ─┤  Lua
                                                                  │  原子
                                                                  ↓
                                                          ┌──────────┐
                                                          │ Upstream │
                                                          │ Provider │
                                                          └──────────┘
```

**核心解耦**:
- **写路径**:Admin → Publisher → PG outbox → worker → Redis HSET + PUBLISH
- **读路径**:Gateway 启动 6 次 HGETALL 冷加载 + 全程内存命中 + 订阅 PubSub 失效缓存
- **跨 pod 一致性**:Redis Lua 脚本做原子限流 / CB 状态;PubSub 做配置传播

**最重要的红利**:**publisher 挂了 gateway 不会立刻挂**(本地缓存继续跑),**publisher 慢了 gateway 也不阻塞**——故障域真正隔离。

---

## 二、5 个核心设计

### 设计 1:Wire-style DI(`cmd/gateway/wire_*.go`)

整个程序装配靠 4 个 `wire_*.go` 文件硬编码 constructor 注入,**没用任何 DI 框架**。`wire_dispatch.go:123-365` 把路由 planner、4 层 CB、provider gate、adapter registry、HTTP transport、post-process pool 全串起来——读起来像看一份装配表。

**好处**:`go build` 时 panic-free,没有 reflection,易测试,启动顺序清晰可控。**坏处**:每加一个组件要改 wire 文件,初学者上手成本高,但对一个核心服务来说**这是对的取舍**。

### 设计 2:4 层 Scoped Circuit Breaker(`runtime/scoped_cb.go`)

```
KeyRoute(30s)  →  AccountModel(60s)  →  ProviderModel(120s)  →  ProviderEndpoint(300s)
   细粒度                                                            粗粒度
```

逐层"晋升":一个 key 频繁失败 → cooldown 30s;同一 account+model 多个 key 全失败 → cooldown 60s;同 provider+model 全员失败 → 120s;最后整个 provider endpoint 都坏了 → 300s。**跨 pod 通过 Redis `gw:health:states:*` Hash + `gw:health:update` PubSub 同步**。

这是真正的"故障隔离金字塔"——晋升阈值、降级条件、探针策略每一条都是一道决策。

### 设计 3:三轴 Retry Budget(`dispatch/executor.go:215-349`)

替代了传统 `maxAttempts=N` 一维设计,改成三个独立轴:

| 轴 | 含义 | 默认 |
|---|---|---|
| `maxKeysPerProvider` | 同 provider 内 key 重试上限 | 2 |
| `maxProviders` | 跨 provider 切换上限 | 3 |
| `totalWallTimeMs` | 整个 retry 循环壁钟预算 | 5000ms |

**任一轴用完都停**。最关键的第 3 条 wall-clock budget,直接根治了"一个慢上游把所有请求拖到全局超时,把并发位耗光"的雪崩——这是 LLM 网关最容易死的场景。

### 设计 4:Standard{Request,Response,StreamEvent}:跨 provider 的中间语言

`internal/model/standard.go` 把 OpenAI/Anthropic/Gemini/GLM/Cohere 等所有协议规约到统一中间表示。请求流:

```
入站协议 → InboundDecoder → StandardRequest → 路由 → convert/openai|anthropic|... → 上游协议
```

**优雅之处**:`convert/reasoning.go` 一处处理所有协议的 reasoning 翻译;`FieldPolicy` 控制每个 provider × field 的 Drop/Preserve/Adapt 策略,**架构上可声明配置**。

**痛点**(`2026-05-17-adapter-architecture-refactor.md` 在解决):Cohere V2、Doubao embed、Zhipu native、Qwen 等都需要原生协议路径——标准化中间层撑不下了,要走"**能力 × 协议**二维矩阵"。

### 设计 5:Outbox + Kafka 双路计费

业务计费链路用 PG outbox(publisher-style)→ Kafka 双写,确保**exactly-once 计费**:
- 客户端断开?outbox 保证扣账事件最终写到 Kafka
- Kafka 消费者挂了?outbox 不删,worker 持续重试
- 端到端最强的 idempotency 保证

代价:整个 Kafka 端依赖(MSK + Multi-VPC + ACL),复杂度可观。但 LLM 网关漏算钱是 P0,这个复杂度是必须的。

---

## 三、热路径 Redis 调用统计

### 必然发生(每个 chat 请求一定会打)

| Op | 文件 | Redis 命令 |
|---|---|---|
| Provider 级限流 | `providerctl/combined_gate.go:138` | **1× EVAL Lua**(原子做 budget + RPM + TPM 检查) |
| Provider 并发 slot 占位 | `engine/concurrency_limiter.go` | **1× EVAL Lua**(获取并发 lease) |

**最少 = 2 次**。绕不过——分布式系统跨 pod 的并发计数和限流原子性必须落在 Redis 上。

### 缓存 miss 才发生(LRU 命中率决定)

| Op | 文件 | 缓存 |
|---|---|---|
| Key 元数据查询 | `auth/keymeta_store_redis.go:121` | LRU 10k / 5 min,生产 99%+ 命中 |
| RateLimit 策略评估 | `auth/rate_limit_policy_evaluator.go:108` | 策略 LRU |
| Quota 策略评估 | `auth/quota_policy_evaluator.go:109` | 策略 LRU |
| Budget 策略评估 | `auth/budget_policy_evaluator.go` | 策略 LRU |

**热请求(全 hit) = 0 次**(这一组全部跳过)。**冷请求(全 miss) = 4 次**。

### 条件触发(请求形态决定)

| 触发条件 | Op | 文件 | Redis |
|---|---|---|---|
| 客户端发 `Idempotency-Key` header | Idempotency 查重 | `auth/idempotency_checker.go:118` | **1× EVAL Lua**(GET+SET 原子) |
| 客户端发 `previous_response_id`(OpenAI Responses API stateful) | Session affinity 查找 | `routing/planner.go:277` | **1× GET** `gw:responses:owner:{id}` |
| Key 上挂了 allowance 绑定 | Allowance 检查 | `auth/allowance_check.go:89` | **1× EVAL Lua**(N×GET 原子) |

### 异步路径(响应返回后,不算热路径)

post-process 池里的 idempotency cache 写入、affinity store 写入、metrics、outbox 计费事件等都是 fire-and-forget,**不阻塞响应**。

### 3 个数字答案

| 场景 | 次数 |
|---|---|
| **极热请求**(5 分钟内同 key 重复 + 无 idempotency + 无 affinity) | **2** |
| **典型生产请求**(LRU 全命中 + 有 Idempotency-Key + 无 affinity) | **3** |
| **冷请求**(LRU 全 miss + 有 idempotency + 有 affinity) | **7** |

**生产中绝大多数请求落在 2-3 次**——上游 HTTP 调用通常 200ms-数秒,Redis 一次 RTT ~0.5ms,**Redis 在整体延迟里占不到 1%**。

---

## 四、4 个真正的难点

### 难点 1:Publisher / Gateway 双 repo 的 wire schema 同步

**典型表现**:gateway 的 `configsync/types.go` 历史上多个 struct 漏了 `Revision` 字段(已于 2026-05-18 修复 ProviderInfo / ModelCatalogEntry / RouteConfig / PlatformConfig 共 4 处),Publisher 一直在 JSON 里发,Go `json.Unmarshal` **静默丢弃**未知字段——**这种错误只能靠测试或人眼对账发现,编译器不报**。

为什么难:
- 两个 repo 独立部署节奏
- 没有 schema 中央仓(没有 OpenAPI/protobuf 强契约)
- `omitempty` 的小差异会引起兼容问题

**缓解措施**(建议改进):
- Publisher 写一份单源 schema(IDL / JSON Schema)同时生成两端代码
- Gateway 有 `publisher_schema_test.go`(`configsync/`)做对账,但只是测试,不强制
- 启动时 gateway 拿到 payload 后,**对未知字段告警**(Go 默认 silent,需要打开 `DisallowUnknownFields`)

### 难点 2:多 pod 间的 cache 失效顺序

Gateway 水平扩(N 个 pod 共用 Redis)。Publisher 一次写入触发一次 PubSub `gw:config:update`。**但每个 pod 收到这条消息的时间不一定相同**——网络抖动一下,可能 pod-A 已经用新配置了,pod-B 还在用老配置。

`runtime/config_subscriber.go` 用了 **Revision 单调递增 + 30s tick 轮询兜底**:
- PubSub 消息带 `revision`,小于本地的丢弃(防止乱序)
- 即便完全错过 PubSub,30s 内也会被 tick 拉回来

**inflight 请求**怎么办?一个请求开始时是旧配置,执行中配置变了——**没有解**,只能靠"足够细的缓存粒度 + 足够快的重试"减小窗口。

### 难点 3:Fast-path 与 Standard-path 的双轨陷阱

`upstream/fast_path.go` 这条优化路径:**如果请求没有跨协议字段,跳过 `StandardRequest` 序列化,直接 byte-level 转发**。性能巨大改善,但**两条路径必须语义一致**——任何一边修改了字段处理逻辑,另一边没跟上 = 客户的请求被 silently 修改。

`convert/openai.go` 用 `FieldPolicy` 驱动两条路径,目标是让 fast-path eligibility 完全 data-driven。当前实现还在过渡期(adapter refactor 文档里能看出来),**是一个隐形的 footgun**。

### 难点 4:全异步路径的可观测性

热路径短,复杂逻辑都推到异步:
- **post-process pool**(8 worker 有界队列):TPM 修正、metrics、affinity 写入
- **outbox worker**(轮询 PG):计费事件分发
- **KMS retry loop**:30s 轮询解密失败的 key
- **config subscriber**:PubSub 监听
- **latency shadow**:5s flush + cross-region pull

这些后台 worker 任一卡了,业务表象不会立刻可见:
- post-process 卡 → TPM 计数滞后 → 限流不准
- outbox 卡 → 钱算不上,客户没意识
- config subscriber 卡 → 某个 pod 用着老配置半天

需要**强 metric + alert**覆盖每个 worker 的 queue depth / lag / error rate。

---

## 五、5 个关键点(出问题就是 P0)

### 关键点 1:Redis Lua 脚本的原子性

热路径上 5 个不同 EVAL 都是 Lua 脚本(idempotency / rate_limit / quota / budget / combined_gate / concurrency_limiter)。**任一 Lua 写错**(变量名、KEYS 数量、ARGV 解析、边界条件)都是**生产事故**,Redis EVAL 出错 stacktrace 极简。

**Lua 脚本必须有完整单测覆盖**。

### 关键点 2:Session Affinity TTL 与 stateful APIs

OpenAI Responses API stateful。Gateway 用 `gw:responses:owner:{response_id}` 记录哪个 (provider, account, key) 持有该会话。**TTL 配短了**:用户继续会话被路由到别的 provider → 上游报 `invalid_encrypted_content`;**TTL 配长了**:某个 provider 死了,流量还往那里送。

TTL 在 `platform_config.responses_affinity_*` 配置,**改动要小心**。

### 关键点 3:KMS key 加载失败的兜底

启动时 KMS 解密失败 → 30s 轮询重试 → 仍失败 → 启动超时 → 自杀重启。**生产中常见**:KMS API 限流、网络抖动、IAM 临时失效。

如果重启 loop 自己撞了 KMS 限流(N 个 pod 同时启动),会**集体陷入死循环**。需要 jitter + 指数退避 + circuit breaker。

### 关键点 4:Outbox worker 的 PG / Kafka 反压

Outbox worker 是 SELECT FOR UPDATE SKIP LOCKED 模式从 PG 拉记录写 Kafka。**Kafka 写慢或挂**时,outbox 表会持续堆积,**最终把 PG 撑爆**。

需要监控:
- `publisher_outbox WHERE status='pending'` 行数(健康时 ≈ 0)
- Kafka 写入延迟分布
- Worker 处理延迟 SLO

### 关键点 5:配置 schema 跨 repo 的"漏字段"

参见难点 1。是真正的**高危项**——我们刚才修了 4 个 struct,但谁能保证下次 publisher 加新字段时 gateway 不会再漏?

**可执行的缓解**:
- gateway 启动加载完配置后,**对每个 struct 做一遍"已知字段总数 vs 实际 unmarshal 字段数"对账**,差值 > 0 告警
- 长期方案:protobuf / JSON Schema + codegen 两端代码

---

## 六、顺便记录:2026-05-18 修复的 Revision 字段

`internal/configsync/types.go` 给以下 4 个 struct 补了 `Revision int64 \`json:"revision,omitempty"\`` 字段:

- `ProviderInfo`
- `ModelCatalogEntry`
- `RouteConfig`
- `PlatformConfig`

publisher 端这 4 个 wire struct 一直在 JSON 里发 `"revision"`,gateway 端历史漏字段定义,导致 admindebug UI 看不到版本号、无法对账。

---

## 七、后续可深读的地方

| 文件 | 想看什么 |
|---|---|
| `internal/dispatch/executor.go:215-400` | 三轴 retry budget 的退出条件、429 冷却跳过细节 |
| `internal/runtime/scoped_cb.go` | 4 层 CB 的晋升 / 探针 / 跨 pod 同步实现 |
| `internal/providerctl/combined_gate.go` 的 Lua 脚本 | 原子限流的边界条件 |
| `internal/upstream/transport.go` 流式部分 | SSE 双向 pipe 的错误处理 |
| `internal/outbox/` 在 gateway 端 | 计费链路 exactly-once 的具体保证 |
| `internal/auth/*.go`(14 个 checker) | 鉴权链的优先级排序与 checker 间数据传递 |

---

## 八、一句话总结

> Gateway 是一个**"看起来简单、做起来非平凡"**的系统:**热路径必须短**、**控制路径必须丰富**(限流/熔断/重试/降级缺一不可)、**容错必须深**(K8s 重启、上游挂、配置异常)、**契约必须稳**(跟 publisher 的 wire schema)。代码层面已经很扎实——**最大的工程风险不在某个文件,而在跨服务契约、多 pod 一致性、和异步路径的可观测性**。
