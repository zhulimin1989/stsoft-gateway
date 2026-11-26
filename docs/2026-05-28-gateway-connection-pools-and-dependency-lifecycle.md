# 网关连接池与外部依赖生命周期梳理

日期: 2026-05-28  
范围: gateway 进程内的入站 HTTP、上游模型厂商 HTTP、Redis、Redis Pub/Sub / Streams、Kafka、Postgres outbox。

这份文档回答几个具体问题:

- 网关有没有对中间件连接做连接池、断线重连、连接复用。
- Redis / Kafka / DB 的连接在什么时候建立、大小在哪配置、失败后怎么恢复。
- 用户请求打到某个 provider 时,网关和模型厂商之间的连接池有多大、按什么维度隔离、什么时候创建、怎么维护。

---

## 1. 总览

| 对象 | 是否有连接池 / 复用 | 池维度 | 创建时机 | 默认规模 | 配置入口 | 维护 / 重连 |
| --- | --- | --- | --- | --- | --- | --- |
| 入站 HTTP client -> gateway | Go `http.Server` keep-alive | 每个 gateway 监听端口 | 进程启动 `ListenAndServe` | 由 Go runtime / client 并发决定 | `server.*` | `IdleTimeout` 回收空闲连接,`ReadHeaderTimeout` 防 Slowloris |
| gateway -> 模型厂商 | Go `http.Transport` 连接池 | 每进程每 `(provider_id, scheme://host)` bucket | 启动预热 + 首次请求懒创建 | 非流式: idle 256 / per-host idle 64 / per-host max 128; 流式: idle 翻倍 / per-host max `max(128*4, 2048)` | 当前主要是代码默认 + timeout 配置; pool size 尚未暴露到 yaml | `IdleConnTimeout` 回收,HTTP/2 复用,TLS session cache,DNS cache; 断线由下一次请求重新 dial |
| Redis | go-redis pool | standalone: 单节点; cluster: per-node | 网关启动 `NewGoRedisClient` + `Ping` | pool 200,min idle 40 | `redis.pool_size`, `redis.min_idle_conns`, timeouts | go-redis 自动重连; 连接最大寿命 30min; 短调用 200ms deadline |
| Redis Pub/Sub 配置订阅 | go-redis Pub/Sub 长连接 | 订阅连接 | runtime subscriber 启动 | 由 go-redis 管理 | Redis 连接配置 | channel 关闭或订阅失败后指数退避重连; 30s periodic full refresh 兜底 |
| Redis Streams 事件后端 | 复用 Redis pool | Redis pool | emitter 初始化后按 XADD 使用 | 同 Redis pool | `events.backend=redis_streams` + Redis 配置 | 由 Redis pool 自动维护 |
| Kafka | kafka-go writer 内部连接复用 | 每 topic 一个 writer,writer 内部按 broker 管理连接 | 事件 emitter 初始化; 启动先 TCP probe brokers | 无显式 pool size; batch 100 / 10ms | `kafka.*`, `events.backend=kafka` | writer 内部 retry; 写失败落 Postgres outbox |
| Postgres | pgxpool | gateway 进程一套 pool | outbox 连接时创建并 `Ping` | max 8,min 2 | `postgres.*` | pgxpool health check 30s; idle 300s; lifetime 1800s |

核心结论:

1. **用户没有独立的模型厂商连接池**。上游 HTTP 连接池不是按 user / tenant / API key 建的,而是按 gateway 进程内的 `(provider_id, baseURL host)` bucket 共享。
2. **上游 API key 不是连接池 key**。API key 在 `AttemptPlan` / request header 层注入; 同一个 provider + host 的不同 key 共用同一组 TCP/TLS/HTTP2 连接。
3. **模型厂商连接不是在用户创建 provider 时立即建立**。默认是请求首次命中该 provider+host 时懒创建; 启动时还会对已加载 provider 做 background prewarm,但 prewarm 失败只打 warn,不阻塞启动。
4. **Redis / Postgres 有明确 pool size 配置**。Kafka 没有 gateway 自己定义的连接池大小,主要通过 writer、batch、ack、retry、timeout 控制。
5. **当前上游 HTTP pool size 字段存在于 `TransportOptions`,但没有完整映射到 `config/gateway.yaml` 的 pool-size 配置**。现在生产有效值主要来自 `normalizeTransportOptions` 默认值; yaml 目前主要调 timeout / response cap。

---

## 2. 入站 HTTP 连接:client 到 gateway

代码位置:

- `cmd/gateway/wire_server.go`
- `internal/infra/config.go:ServerConfig`

网关使用 Go 标准库 `http.Server`。这部分不是业务层自己写连接池,而是标准 HTTP keep-alive 连接管理。

有效配置:

| 配置 | 作用 | 默认 / 行为 |
| --- | --- | --- |
| `server.read_timeout_ms` | 读整个请求的上限 | 直接映射到 `http.Server.ReadTimeout` |
| `server.read_header_timeout_ms` | 读 header 的上限,防 Slowloris | 默认 10s |
| `server.write_timeout_ms` | 响应写超时 | 直接映射到 `http.Server.WriteTimeout` |
| `server.idle_timeout_ms` | keep-alive 空闲连接回收 | 默认 120s |
| `server.max_header_bytes` | 最大 header 大小 | 默认 65536 |

生命周期:

1. 进程启动后创建 `http.Server`。
2. client 建立 TCP 连接并发送 HTTP 请求。
3. Go `http.Server` 自动处理 keep-alive 复用。
4. 空闲超过 `IdleTimeout` 后关闭。
5. header 发送过慢超过 `ReadHeaderTimeout` 后关闭,避免慢连接占住 goroutine。

---

## 3. 上游模型厂商 HTTP 连接池

代码位置:

- `internal/upstream/transport.go`
- `internal/upstream/prewarmer.go`
- `cmd/gateway/wire_dispatch.go:runStartupPrewarm`

### 3.1 连接池按什么维度建

`HTTPTransport` 内部维护:

```go
buckets map[string]*transportClientSet
```

bucket key 来自:

```go
transportBucketKey(providerID, baseURL) = providerID + "|" + scheme + "://" + host
```

因此池维度是:

```text
一个 gateway 进程 + provider_id + baseURL 的 scheme://host
```

不是:

- 不是按用户建池。
- 不是按 tenant 建池。
- 不是按用户 API key 建池。
- 不是按模型名建池。
- 不是按上游 provider key 建池。

举例:

```text
provider_id = zhipu-prod
base_url    = https://open.bigmodel.cn/api/paas/v4
bucket      = zhipu-prod|https://open.bigmodel.cn
```

同一个 provider 下多个模型、多个上游 key、多个用户,只要 provider_id 和 host 相同,都会共用这组连接。

设计动机也写在代码注释里:避免 per-key pool explosion,同时让同一个上游 host 能复用连接。

### 3.2 一个 bucket 里有什么

每个 bucket 是一个 `transportClientSet`:

| client / transport | 用途 |
| --- | --- |
| `doClient` + `doTransport` | 非流式请求,例如普通 chat completions / embeddings |
| `streamClient` + `streamTransport` | SSE / streaming 请求 |

也就是说,同一个 provider host 下面,**非流式和流式是两套连接池**。这样流式长连接不会轻易占满普通短请求的连接槽。

### 3.3 默认连接池大小

默认值来自 `normalizeTransportOptions` 和 `newTransportClientSet`。

非流式 `doTransport`:

| 字段 | 默认值 | 含义 |
| --- | --- | --- |
| `MaxIdleConns` | 256 | 全局最大空闲连接数 |
| `MaxIdleConnsPerHost` | 64 | 单 host 最大空闲连接数 |
| `MaxConnsPerHost` | 128 | 单 host 最大总连接数,包含 active + idle |
| `IdleConnTimeout` | 120s | 空闲连接回收时间 |
| `TLSHandshakeTimeout` | 10s | TLS 握手上限 |
| `ResponseHeaderTimeout` | `FirstTokenTimeoutMs`,默认 30s | 等首包 / header 的上限 |
| `ForceAttemptHTTP2` | true | 支持 HTTP/2 时启用复用 |
| `DisableCompression` | true | 不让 net/http 自动 gzip 解压 |

流式 `streamTransport`:

| 字段 | 默认值 | 含义 |
| --- | --- | --- |
| `MaxIdleConns` | `MaxIdleConns * 2` = 512 | 流式池全局空闲连接更多 |
| `MaxIdleConnsPerHost` | `MaxIdleConnsPerHost * 2` = 128 | 单 host 空闲连接更多 |
| `MaxConnsPerHost` | `max(MaxConnsPerHost * 4, 2048)` = 2048 | 流式并发连接上限更高 |
| `IdleConnTimeout` | 120s | 空闲流式连接回收 |
| `TLSHandshakeTimeout` | 10s | TLS 握手上限 |
| `ForceAttemptHTTP2` | true | 支持 HTTP/2 时启用复用 |

注意:

- 流式 client 没有设置 `http.Client.Timeout`,因为 SSE 可能持续很久; stream timeout 在请求上下文 / gateway 逻辑层处理。
- 非流式 client 设置了 `http.Client.Timeout`,默认 60s。
- HTTP/2 下一个 TCP 连接可以多路复用多个 request stream,所以上表的连接数不是等于请求并发数的硬等式; 但对不支持 HTTP/2 或被代理降级到 HTTP/1.1 的上游,`MaxConnsPerHost` 就是非常关键的并发上限。

### 3.4 什么时候建立连接池

有两条路径。

第一条:请求懒创建。

```text
HTTPTransport.Do / Stream
  -> clientSetForPlan(plan)
  -> 按 provider_id + baseURL 查 bucket
  -> bucket 不存在则 newTransportClientSet
  -> http.Client.Do(req)
  -> Go http.Transport 按需 dial TCP/TLS
```

`newTransportClientSet` 只是创建 `http.Transport` / `http.Client`; 真正 TCP/TLS 连接通常在第一次 `Do(req)` 时建立。

第二条:启动预热。

`wire_dispatch.go` 在 dispatcher wiring 完成后启动 goroutine:

```text
go runStartupPrewarm(transport, gwConfig.Providers)
```

预热逻辑:

1. 遍历已加载 provider。
2. 跳过 disabled provider 和空 `BaseURL`。
3. 按 `(provider, host)` 去重。
4. 每个 target 用 2s timeout 发 `HEAD baseURL/`。
5. 总体 context 10s。
6. 成功后关闭 response body,让连接回到 idle pool。
7. 失败只 `WARN`,不阻塞启动。

所以准确说:

- **连接池对象**:启动预热或首次请求时创建。
- **真实网络连接**:预热时会主动建立; 没预热到的 bucket 在首次真实请求时建立。

### 3.5 连接怎么维护 / 断线怎么恢复

由 Go `http.Transport` 维护:

- 空闲连接超过 `IdleConnTimeout` 自动关闭。
- 连接被上游 / NAT / LB 断开后,下一次请求会重新 dial。
- 支持 HTTP/2 的上游会复用同一个 TLS 连接上的多路 stream。
- `net.Dialer.KeepAlive=30s` 开启 TCP keepalive。
- TLS 使用 `ClientSessionCache(128)`,后续新连接可复用 TLS session,降低握手成本。
- DNS cache 默认正缓存 30s、负缓存 5s; cache 被所有 bucket client 共享。

运行期 timeout 更新:

`HTTPTransport.UpdateTimeouts(timeoutMs, streamTimeoutMs, firstTokenTimeoutMs)` 会:

1. 基于当前 opts 生成新 opts。
2. 重建 default client。
3. 重建所有已有 bucket 的 client set。
4. 对旧 transport 调 `CloseIdleConnections()`。

这说明 timeout 可以热更新并促使新请求走新 client set。但当前函数只接收 timeout 类参数,不是完整 pool-size 热更新接口。

### 3.6 上游 HTTP pool size 在哪里配置

当前状态要分清两层:

1. `internal/upstream/transport.go` 的 `TransportOptions` 已经有这些字段:
   - `MaxIdleConns`
   - `MaxIdleConnsPerHost`
   - `MaxConnsPerHost`
   - `IdleConnTimeoutMs`
   - `DNSCacheTTLMs`
   - `DNSCacheNegativeTTLMs`
2. `internal/infra/config.go:UpstreamConfig` 当前只暴露:
   - `base_url`
   - `api_key`
   - `timeout_ms`
   - `stream_timeout_ms`
   - `first_token_timeout_ms`
   - `max_response_bytes`
   - `error_body_log_cap_bytes`

因此,从当前代码看,上游连接池大小虽然在 transport 层可配置,但**还没有作为正式 yaml 配置项完整暴露**。实际运行一般使用代码默认值。

如果后续要让运维可调,建议补充类似:

```yaml
upstream:
  max_idle_conns: 256
  max_idle_conns_per_host: 64
  max_conns_per_host: 128
  idle_conn_timeout_ms: 120000
  dns_cache_ttl_ms: 30000
  dns_cache_negative_ttl_ms: 5000
```

并在 `wire_dispatch.go` 构造 `upstream.TransportOptions` 时映射进去。

---

## 4. Redis 连接池

代码位置:

- `internal/infra/redis_impl.go`
- `internal/infra/config.go:RedisConfig`

### 4.1 创建时机

网关启动时创建 Redis client:

```text
NewGoRedisClient(cfg)
  -> buildRedisClient(cfg)
  -> go-redis NewClient / NewClusterClient
  -> Ping(ctx, 5s)
```

如果 `Ping` 失败,初始化返回错误,上层 wiring 决定启动失败或降级。

### 4.2 支持模式

支持:

- standalone Redis: `redis.NewClient`
- Redis Cluster: `redis.NewClusterClient`
- `host:port`
- `redis://...`
- `rediss://...` TLS URL

Cluster 模式下,`PoolSize` / `MinIdleConns` 是 **per-node** 生效,不是整个 cluster 总和。

### 4.3 默认连接池大小与超时

默认值:

| 字段 | 默认值 | 配置 |
| --- | --- | --- |
| call timeout | 200ms | `redis.call_timeout_ms` |
| dial timeout | 2000ms | `redis.dial_timeout_ms` |
| read timeout | 500ms | `redis.read_timeout_ms` |
| write timeout | 500ms | `redis.write_timeout_ms` |
| pool size | 200 | `redis.pool_size` |
| min idle conns | 40 | `redis.min_idle_conns` |
| pool timeout | 4000ms | `redis.pool_timeout_ms` |
| conn max lifetime | 30min | `redis.conn_max_lifetime_ms` |

`call_timeout_ms` 是网关自己包在每个短 Redis 调用上的 deadline。它覆盖 Get/Set/Eval/H*/Incr 等短操作,避免 Redis 慢时拖住热路径。

特殊点:

- `Subscribe` 是长连接,不会套 200ms 的短调用 timeout。
- `Eval` 使用 `redis.NewScript` 缓存,优先走 EvalSha,NOSCRIPT 时自动 fallback,减少 Redis CPU 和网络开销。

### 4.4 连接维护与重连

连接维护主要由 go-redis 完成:

- 连接池满时,最多等待 `PoolTimeout`。
- 单连接超过 `ConnMaxLifetime` 后会被回收重建。
- 网络错误后 go-redis 会在后续命令中重新建连。
- `MinIdleConns` 保持一定数量热连接,降低突发流量下的新建连接成本。

---

## 5. Redis Pub/Sub 配置订阅

代码位置:

- `internal/infra/redis_impl.go:Subscribe`
- `internal/runtime/config_subscriber.go`

配置更新链路使用 Redis Pub/Sub。它和普通 Redis 命令共用 go-redis client,但订阅本身是长连接语义。

订阅行为:

1. `Subscribe(ctx, channel)` 创建 pubsub。
2. 先 `Receive(ctx)` 确认订阅建立。
3. 启 goroutine 从 `pubsub.Channel()` 读消息。
4. 如果 channel 被关闭,返回。

上层 `config_subscriber` 做重连和兜底:

- `subscribeLoop` 订阅失败后指数退避重试,从 1s 到 60s。
- channel 正常关闭后也会重新进入订阅循环。
- `runSubscriberWithRestart` 捕获 goroutine panic,以 100ms 到 5min 的指数退避重启。
- `periodicRefresh` 每 30s 做一次全量刷新,作为 Pub/Sub 丢消息或断线期间的兜底。

所以 Redis Pub/Sub 的断线恢复不是靠单一连接自动魔法完成,而是:

```text
go-redis pubsub connection
  + subscriber loop retry
  + panic restart
  + 30s full refresh safety net
```

---

## 6. Redis Streams 事件后端

代码位置:

- `cmd/gateway/wire_observe.go`
- `internal/observe/redis_stream_emitter.go`

当配置选择:

```yaml
events:
  backend: redis_streams
```

事件写入走 Redis Streams,使用已有 Redis client / pool 做 `XADD`。没有单独的 Redis Streams 连接池。

因此 Redis Streams 的连接大小、重连、timeout 都继承第 4 节 Redis pool 配置。

---

## 7. Kafka 连接与 producer

代码位置:

- `internal/observe/kafka_emitter.go`
- `cmd/gateway/wire_observe.go`
- `internal/infra/config.go:KafkaConfig`

### 7.1 创建时机

当事件后端是 Kafka 且 brokers 非空时:

1. wiring 阶段读取 `kafka.*` 配置。
2. 启动前对每个 broker 做 TCP probe,默认 5s 内不可达则启动失败。
3. 创建 `KafkaEmitter`。
4. `KafkaEmitter` 为每个 topic 创建一个 `kafka.Writer`。

当前 topic writer:

| writer | 默认 topic |
| --- | --- |
| usage writer | `gateway.usage_events` |
| request writer | `gateway.request_events` |
| ops writer | `gateway.ops_events` |
| raw body writer | `gw.raw_body` |

### 7.2 安全模式

`kafka.mode`:

| mode | 行为 |
| --- | --- |
| empty / `plaintext` | 裸 TCP,无 SASL/TLS |
| `secure` | SASL_SSL + SCRAM-SHA-512 + TLS 1.2+ |

`secure` 模式下如果缺 username/password,启动直接失败,不会静默降级到 plaintext。

### 7.3 Kafka 没有 gateway 自定义连接池大小

网关层没有类似 `kafka.pool_size` 的字段。连接复用由 `segmentio/kafka-go` 的 `Writer` / `Transport` 内部管理。

网关能调的是 producer 行为:

| 字段 | 默认值 | 配置 |
| --- | --- | --- |
| batch size | 100 | `kafka.batch_size` |
| batch timeout | 10ms | `kafka.batch_ms` |
| async | false | `kafka.async` |
| required acks | all ISR | 代码默认 `RequireAll` |
| max attempts | 5 | 代码默认,当前 yaml struct 未暴露 |
| write timeout | 200ms | 代码默认,当前 yaml struct 未暴露 |
| compression | snappy | 代码固定 |
| partition balancer | hash | 代码固定 |

partition key 默认按 tenant 维度,保证同 tenant 事件尽量进同 partition,便于有序消费。

### 7.4 Kafka 失败怎么处理

Kafka 写失败后不会在请求主链路里无限阻塞。路径是:

```text
BufferedEmitter drain
  -> KafkaEmitter.WriteMessages
  -> 成功: 记录 ok metric
  -> 失败: escalate 到 Postgres outbox
  -> outbox 也失败: 打 error / metric,事件丢弃
```

因此 Kafka 的高可用不是靠无限重连等待,而是:

- writer 内部有限 retry (`MaxAttempts`,默认 5)。
- 单次写超时 (`WriteTimeout`,默认 200ms)。
- 失败后交给 L2 Postgres outbox。
- outbox worker 后台重放到 Kafka。

---

## 8. Postgres 连接池与 outbox

代码位置:

- `internal/infra/pg.go`
- `internal/infra/config.go:PostgresConfig`
- `cmd/gateway/wire_observe.go`
- `internal/outbox/worker.go`

### 8.1 Postgres 在网关里的职责

Postgres 不是模型请求的常规热路径依赖。它主要用于事件可靠投递的 L2 outbox:

```text
Kafka 写成功 -> 不碰 Postgres
Kafka 写失败 -> 插入 Postgres outbox
outbox worker -> 后台重放到 Kafka
```

所以 DB pool 设计比较保守,不是按主请求 QPS 规模配置。

### 8.2 创建时机

```text
connectOutbox
  -> NewPostgresClient(ctx, cfg.Postgres)
  -> pgxpool.ParseConfig
  -> pgxpool.NewWithConfig
  -> Ping(connect_timeout)
  -> outbox.NewPGWriter(pg)
```

如果 DSN 为空,`NewPostgresClient` 返回 `ErrPostgresDisabled`。具体是启动失败还是降级,由 wiring / 运行环境策略决定。

### 8.3 默认 pool 配置

| 字段 | 默认值 | 配置 |
| --- | --- | --- |
| max conns | 8 | `postgres.max_conns` |
| min conns | 2 | `postgres.min_conns` |
| connect timeout | 3000ms | `postgres.connect_timeout_ms` |
| max idle | 300s | `postgres.max_conn_idle_sec` |
| max lifetime | 1800s | `postgres.max_conn_lifetime_sec` |
| health check | 30000ms | `postgres.health_check_interval_ms` |

维护由 pgxpool 负责:

- 保持 `MinConns` warm baseline。
- 连接空闲超过 `MaxConnIdleTime` 回收。
- 连接绝对寿命超过 `MaxConnLifetime` 回收。
- 按 `HealthCheckPeriod` 检查 idle conns。
- 网络断开 / server restart 后,后续 acquire / query 会重新建连或返回错误,由 outbox worker 下一轮重试。

### 8.4 outbox worker

worker 周期性扫描 outbox 表,把失败事件重放到 Kafka。它有自己的 interval、batch size、lease、attempt 机制。

重要语义:

- DB insert 是 Kafka 失败后的 L2 fallback。
- worker 是慢路径,不应该阻塞用户请求。
- 如果 Kafka 和 Postgres 同时失败,事件会记录错误并丢弃; 这时需要依赖 metrics / alert。

---

## 9. 一次模型请求与连接池的关系

以用户请求 `/v1/chat/completions` 命中 `zhipu-prod` 为例:

```text
client -> gateway HTTP server
  -> ingress decode / auth / route
  -> planner 选 model route
  -> provider = zhipu-prod
  -> keypool 选上游 API key
  -> AttemptPlan{ProviderID:zhipu-prod, BaseURL:https://open.bigmodel.cn/...}
  -> HTTPTransport.Do / Stream
  -> bucket = zhipu-prod|https://open.bigmodel.cn
  -> 取或创建 transportClientSet
  -> adapter 构造上游 HTTP request,注入 Authorization / body / path
  -> http.Client.Do
  -> Go http.Transport 复用 idle conn 或新建 TCP/TLS/HTTP2 conn
  -> 厂商返回
  -> adapter / formatter 转回入口协议 response
  -> gateway 写回 client
```

这里最容易误解的是 provider key / 用户 / 连接池的关系:

| 问题 | 真实行为 |
| --- | --- |
| 一个用户一个上游连接池吗 | 不是 |
| 一个用户 API key 一个连接池吗 | 不是 |
| 一个上游 API key 一个连接池吗 | 不是 |
| 一个 provider 一个连接池吗 | 接近,但还要区分 baseURL host |
| 同 provider 不同 baseURL 会共用吗 | 不会,host 不同会拆 bucket |
| 同 provider 同 host 不同 path prefix 会共用吗 | 会,因为 bucket 只取 scheme://host |
| 同 provider 同 host 的 stream / non-stream 会共用吗 | 不共用 transport,但属于同一个 bucket 的两套 client |

---

## 10. 当前缺口与建议

### 10.1 上游 HTTP pool size 应暴露成正式配置

现在 `TransportOptions` 已有 pool-size 字段,但 `UpstreamConfig` / yaml 没有完整暴露。建议补齐:

```yaml
upstream:
  max_idle_conns: 256
  max_idle_conns_per_host: 64
  max_conns_per_host: 128
  idle_conn_timeout_ms: 120000
  dns_cache_ttl_ms: 30000
  dns_cache_negative_ttl_ms: 5000
```

并在 startup log 打印 effective options,避免线上不知道实际池大小。

### 10.2 区分 stream / non-stream 的容量规划

默认 stream `MaxConnsPerHost=2048`,明显高于 non-stream 的 128。容量评估时要分别看:

- 非流式高 QPS: 关注 `MaxConnsPerHost=128` 是否成为瓶颈。
- SSE 长连接: 关注 2048 是否足够,以及 ALB/NAT idle timeout 是否需要 SSE keepalive。
- HTTP/2 上游: 连接数与并发请求不是一一对应,但仍要观察 h2 stream reset / goaway / per-host conn wait。

### 10.3 Redis pool size 已可配,但需要按场景调优

默认 200/40 是通用值。高 QPS 或 Redis Streams 事件后端下,建议压测后调:

```yaml
redis:
  pool_size: 400
  min_idle_conns: 80
  pool_timeout_ms: 2000
```

具体值要看 Redis CPU、连接数上限、P99 latency 和 gateway goroutine 堆积。

### 10.4 Kafka 连接池大小不是当前主要旋钮

Kafka 当前应优先调:

- broker 可达性和 `mode`。
- `batch_size` / `batch_ms`。
- `async` 是否接受 best-effort 风险。
- outbox 是否可用。
- Kafka 失败 metrics 和 outbox backlog alert。

如果需要更细的 producer 连接控制,要先确认 kafka-go 是否暴露对应 knob,再决定是否进入 gateway config。

---

## 11. 代码索引

| 主题 | 文件 |
| --- | --- |
| 上游 HTTP transport / bucket pool | `internal/upstream/transport.go` |
| 上游连接预热 | `internal/upstream/prewarmer.go` |
| 启动预热 wiring | `cmd/gateway/wire_dispatch.go` |
| Redis client / pool / deadline | `internal/infra/redis_impl.go` |
| Redis / Kafka / Postgres config struct | `internal/infra/config.go` |
| Redis config subscriber 重连 | `internal/runtime/config_subscriber.go` |
| Kafka emitter / writer | `internal/observe/kafka_emitter.go` |
| observe wiring / Kafka vs Redis Streams / outbox | `cmd/gateway/wire_observe.go` |
| Postgres pgxpool | `internal/infra/pg.go` |
| outbox worker | `internal/outbox/worker.go` |
| 入站 HTTP server | `cmd/gateway/wire_server.go` |
