# TokenPlatform Gateway 新人交接:从架构到实现细节

日期: 2026-05-28  
目标读者: 第一次接手 `tokenplatform-gateway` 的后端 / 网关 / SRE 同学  
阅读目标: 先建立从大到小的层次感,再知道一个请求在代码里怎么走,最后知道改协议、改 provider、排障时该看哪里。

相关补充文档:

- 主链路细节: `docs/2026-05-28-gateway-request-main-flow.md`
- 连接池与依赖生命周期: `docs/2026-05-28-gateway-connection-pools-and-dependency-lifecycle.md`
- binding-based routing 目标设计: `docs/2026-05-27-binding-based-routing-redesign.md`
- hot-path snapshot 设计: `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md`

---

## 0. 先给新人一个心智模型

网关不是一个简单的 HTTP 反向代理。它更像一个 **模型访问控制面 + 协议转换面 + 运行时容灾面**。

一句话描述:

```text
客户端用一种协议和一个逻辑模型名请求网关;
网关认证用户、检查策略和配额;
根据模型目录选择 provider 和上游 key;
把请求翻译成底层模型厂商协议;
调用厂商;
把厂商响应再翻译回客户端入口协议;
最后结算配额、记录事件、更新健康状态。
```

最重要的 5 个概念:

| 概念 | 解释 | 代码主位置 |
| --- | --- | --- |
| `RequestContext` | 单个请求从入口到返回的全生命周期上下文,承载身份、模型、路由、上游、计量、观测字段 | `internal/model/request_context.go` |
| `StandardRequest` / `StandardResponse` | 网关内部标准请求 / 响应模型,用于跨协议转换 | `internal/model/standard.go` |
| `ModelCatalog` | 逻辑模型到候选 provider route 的目录 | `internal/model/model_catalog.go` |
| `KeyPool` / `PoolKey` | 上游 provider API key 池,负责选择可用 key | `internal/model/model_catalog.go` |
| `AttemptPlan` | 一次实际上游尝试的执行计划:provider、key、baseURL、上游模型、api_type 等 | `internal/model/attempt.go` |

请求主链路可以背成这 8 段:

```text
HTTP request
  -> ingress decoder
  -> auth chain
  -> planner: model -> provider route -> upstream key -> api_type/binding
  -> executor: gate -> attempt -> fallback
  -> upstream transport: adapter builds vendor request
  -> vendor returns
  -> responder: parse vendor response -> format inbound protocol
  -> postProcess: quota settle / event emit / idempotency / metrics
```

---

## 1. 仓库从大到小怎么分层

### 1.1 进程入口层

| 目录 / 文件 | 职责 |
| --- | --- |
| `cmd/gateway/main.go` | 生产 gateway 主入口,负责启动顺序和生命周期编排 |
| `cmd/gateway/wire_*.go` | 依赖装配:infra、auth、routing、dispatch、runtime、server、observe |
| `cmd/mockllm` | 本地 / 测试用 mock LLM |
| `cmd/local-seed` | 本地种子数据 |
| `cmd/keyhash-cli` | 用户 key hash 工具 |

`cmd/gateway` 的命名规律:

| 文件 | 看什么 |
| --- | --- |
| `wire_infra.go` | config、logger、Redis、KMS、runtime config load |
| `wire_auth.go` | 用户 API key 认证、限流、配额、幂等、防滥用 |
| `wire_routing.go` | catalog / planner / route policy 相关装配 |
| `wire_dispatch.go` | dispatcher、executor、transport、adapter、circuit breaker、provider gate |
| `wire_observe.go` | Kafka / Redis Streams / Postgres outbox / emitter |
| `wire_runtime.go` | config subscriber、model prober、janitors、worker manager |
| `wire_server.go` | HTTP server、middleware、admin/debug/metrics routes |

新人看启动流程时,先看 `main.go`,再顺着 `wire_*.go` 看。

### 1.2 请求入口层

| 包 | 职责 |
| --- | --- |
| `internal/ingress` | HTTP mux、middleware、入站协议 decoder、authAndDispatch |
| `internal/auth` | 认证链上的 checker: key、blocklist、quota、idempotency、rate limit 等 |
| `internal/model` | 请求上下文、标准模型、catalog、key pool、attempt plan、错误模型 |

入口层回答的问题:

- 请求 path 属于哪个协议?
- 请求 body 怎么解码成内部结构?
- 用户 key 是谁?
- 这个用户有没有权限调这个模型?
- 这个请求是否应该被限流 / 拒绝 / 幂等重放?

### 1.3 路由规划层

| 包 | 职责 |
| --- | --- |
| `internal/routing` | planner、model alias、provider route 选择、fallback 展开、key 选择 |
| `internal/configsync` | 从 Redis 加载 runtime config,维护 provider / routes / keypool snapshot |
| `internal/providerprofile` | provider api_type 到 adapter bundle / auth / path prefix 的描述 |
| `internal/providercaps` | provider capability / protocol 相关能力判断 |

路由层回答的问题:

- 客户端请求的 logical model 是什么?
- 这个 model 有哪些候选 provider?
- 当前策略要选哪个 provider?
- provider 下面选哪个上游 API key?
- 这个 provider 应该用哪个底层协议 / adapter 发出去?

### 1.4 执行与容灾层

| 包 | 职责 |
| --- | --- |
| `internal/dispatch` | Dispatcher / Executor,执行 plan、fallback、响应写回、postProcess |
| `internal/providerctl` | provider gate、concurrency、熔断等控制 |
| `internal/runtime` | config subscriber、model prober、lease janitor、auth health refresh |
| `internal/chaos` | 断连、异常场景测试辅助 |

执行层回答的问题:

- 计划列表按什么顺序尝试?
- 哪些计划因为熔断 / 健康 / 并发被跳过?
- 上游 429 / 5xx / timeout 是否要 fallback 到下一个 key/provider/model?
- 如果客户端已经开始收到 stream,还能不能 fallback?
- 请求结束后如何释放租约、结算、发事件?

### 1.5 协议转换与上游调用层

| 包 | 职责 |
| --- | --- |
| `internal/upstream` | HTTP transport、adapter registry、fast path、SSE transport、prewarm |
| `internal/upstream/protocol` | 新一代 protocol registry 雏形 / 能力适配 |
| `internal/upstream/protocol/chat` | OpenAI / Anthropic / Gemini / Azure / Zhipu 等 chat adapter |
| `internal/convert` | 协议之间的 request / response 字段转换 |
| `internal/response` | response formatter、error normalize、SSE transform |

上游层回答的问题:

- 这个 `AttemptPlan` 应该用哪个 request adapter?
- 上游 URL 怎么拼?
- Authorization / x-api-key / vendor header 怎么填?
- 请求 body 是否能 raw passthrough,还是要 Standard -> vendor body?
- 厂商响应怎么 parse 成 `StandardResponse`?
- 最终返回给客户端时要用 OpenAI / Responses / Anthropic / Gemini 哪种 envelope?

### 1.6 观测、可靠投递与外部依赖层

| 包 | 职责 |
| --- | --- |
| `internal/observe` | UsageEvent / RequestEvent / OpsEvent、Kafka / Redis Streams emitter、metrics |
| `internal/outbox` | Kafka 失败后的 Postgres outbox fallback 和 replay worker |
| `internal/infra` | Redis、Postgres、KMS、config 加载等基础设施 |
| `internal/dbinit` | Postgres database / migration 初始化 |
| `internal/admindebug` | 内部 debug UI 和 JSON API |

这层回答的问题:

- 请求发生了什么,怎么记录?
- Kafka 挂了事件会不会丢?
- Redis / DB / Kafka 连接池怎么维护?
- 管理员怎么查看 runtime snapshot / emitter / provider / key 状态?

---

## 2. 进程启动顺序

生产入口是 `cmd/gateway/main.go`。按时间线看:

```text
main
  -> setupLogger
  -> disableCoreDump
  -> mustLoadConfig
  -> mustConnectRedis
  -> optional GATEWAY_FLUSH_ON_START
  -> buildShadowState
  -> mustLoadRuntimeConfig
  -> start cache auditor
  -> start KMS retry loop
  -> ensure Postgres database + migrations
  -> connectOutbox
  -> mustBuildEmitter
  -> buildAuthChain
  -> buildDispatcher
  -> buildHTTPServer
  -> startRuntimeServices
  -> mark readiness
  -> runServers
```

### 2.1 启动阶段最关键的依赖

| 依赖 | 启动行为 | 失败影响 |
| --- | --- | --- |
| Config yaml/env | `infra.LoadConfig` | 失败直接 fatal |
| Redis | `NewGoRedisClient` + `Ping` | 失败直接 fatal |
| Runtime config | 从 Redis 加载 provider/routes/keypool/platform 等 | 失败直接 fatal 或按 loader 语义处理 |
| KMS / local decryptor | 解密上游 API key | 生产缺 decryptor 默认 fatal; 单 key 解密失败会进入 KMS retry / key 状态降级 |
| Postgres | 有 DSN 时 ensure database + migrate + pgxpool | outbox 依赖; 生产策略可能要求存在 |
| Kafka / Redis Streams | 事件后端 | Kafka backend 下 brokers 不可达会启动失败; Redis Streams 复用 Redis |

### 2.2 runtime config 是什么

网关的很多业务配置不是静态 yaml 写死,而是由 control-plane 发布到 Redis,网关加载到内存 snapshot。

典型包括:

- provider 列表:baseURL、api_types、status、code 等。
- model routes: logical model -> provider/upstream model。
- keypool: provider -> encrypted upstream keys -> decrypted plaintext。
- platform 默认策略:timeout、fallback、auth health、limits 等。
- security / revoked / blocklist / policy 相关状态。

核心代码:

- `internal/configsync`
- `cmd/gateway/wire_infra.go:mustLoadRuntimeConfig`
- `cmd/gateway/wire_runtime.go:startRuntimeServices`

---

## 3. 一个请求进来后的主链路

下面用 OpenAI Chat 请求举例:

```http
POST /v1/chat/completions
Authorization: Bearer sk-user-xxx
Content-Type: application/json

{"model":"gpt-4o","messages":[...]}
```

### 3.1 HTTP middleware

入口在 `internal/ingress/server.go`。

`Server.Handler()` 大致顺序:

```text
BodySizeMiddleware
  -> RejectMultipleAuthHeaders
  -> RequestIDMiddleware
  -> TracePropagationMiddleware
  -> AccessLogMiddleware
  -> RecoverMiddleware
  -> MaxConnectionsMiddleware
  -> ServeMux
```

这里做通用保护,不做 provider 选择。

### 3.2 path 匹配到 decoder

`DefaultDecoderRegistry()` 注册所有入站 endpoint:

| 入口 | decoder | EndpointApiType / 协议语义 |
| --- | --- | --- |
| `POST /v1/chat/completions` | `chatCompletionDecoder` | OpenAI Chat |
| `POST /v1/responses` | `responsesDecoder` | OpenAI Responses |
| `POST /v1/messages` | `anthropicDecoder` | Anthropic Messages |
| `POST /v1/messages/count_tokens` | `anthropicCountTokensDecoder` | Anthropic count_tokens |
| `POST /v1beta/models/...` | `geminiDecoder` | Gemini |
| `POST /v1/embeddings` | `embeddingDecoder` | OpenAI embeddings |
| `POST /v1/rerank` | `rerankDecoder` | rerank |
| `POST /api/paas/v4/chat/completions` | `zhipuChatDecoder` | GLM native |
| `POST /api/coding/paas/v4/chat/completions` | `zhipuCodingChatDecoder` | GLM Coding |

Decoder 的职责:

1. 验证和读取 body。
2. 提取 model、stream、messages、metadata、vendor extras。
3. 生成 `RequestContext`。
4. 尽量生成 `StandardRequest`。
5. 设置响应合同 `ResponseContract`,告诉响应层最后应该返回哪种协议 envelope。

### 3.3 RequestContext 是请求的事实账本

`RequestContext` 会在链路中持续被填充。

可以按阶段理解:

| 阶段 | 写入字段举例 |
| --- | --- |
| ingress | `RequestID`, `ClientIP`, `APIPath`, `EndpointApiType`, `RawBody`, `Std`, `ResponseContract` |
| auth | `KeyID`, `ScopeAttrs`, `Meta`, `MatchedPolicies`, `PolicyGate`, `AuthCacheHit` |
| routing | `RequestedModel`, `ResolvedModel`, `RoutingStrategy`, `AllowFallback`, `FallbackPolicy` |
| executor | `ProviderID`, `UpstreamKeyID`, `ActualModel`, `FallbackChain`, `RerouteChain`, `EventAttempts` |
| transport | `UpstreamRequestID`, `TTFBMs`, `ProviderResponseHeaders`, `RetryAfterMs` |
| response | `StatusCode`, `FinishReason`, `ResponseID`, `ResponseSizeBytes`, `TokenSource` |
| postProcess | usage、quota settle、events、metrics、idempotency cache |

新人排障时,要优先看 RequestEvent / logs 里这些字段,因为它们对应 `RequestContext`。

### 3.4 Auth chain 做什么

入口 decode 成功后进入 `Server.authAndDispatch()`。

认证链大致负责:

- 用户 API key 格式和哈希校验。
- Redis / cache 查 key meta。
- revoked key / blocklist。
- 用户 / key / policy 级别限流。
- 模型权限 / whitelist。
- quota 预占或检查。
- 幂等 key 检查和 replay。
- abuse / IP 防滥用。
- platform limiter。

认证通过后才进入 dispatcher。

---

## 4. model -> provider -> key -> plan 怎么选

这是新人最容易迷糊的一段。要分 4 层看。

### 4.1 第一层:客户端 model 名标准化

客户端 body 里传:

```json
{"model":"gpt-4o"}
```

网关会把它看成 logical model。中间可能经过:

- alias 解析。
- provider prefix hint。
- fallback/degrade model 展开。
- route policy header 覆盖。

结果写入:

- `rc.RequestedModel`
- `rc.ResolvedModel`
- `rc.ModelResolution`

### 4.2 第二层:ModelCatalog 找候选 route

`ModelCatalog` 存的是:

```text
logical model -> []ModelRoute
```

`ModelRoute` 里有:

- `ProviderID`
- `UpstreamName`
- `BaseURL`
- `AuthType`
- `Priority`
- `Weight`
- `MaxOutput`
- `ContextWindow`
- `Capabilities`
- `APIVersion`
- `AnthropicBeta`
- tags / compliance 等

例子:

```text
gpt-4o
  -> route A: provider=openai-prod, upstream=gpt-4o-2024-08-06
  -> route B: provider=azure-prod, upstream=deployment-gpt4o
  -> route C: provider=proxy-prod, upstream=gpt-4o
```

### 4.3 第三层:Planner 对 route 排序和过滤

`routing.DefaultPlanner.Plan(...)` 会综合:

- route priority / weight。
- request routing strategy。
- route policy。
- fallback policy。
- provider status。
- capability / context window。
- health / cooling / circuit breaker mirror。
- compliance / tag / region 等策略。

输出不是一个 provider,而是一组有序 `AttemptPlan`。

### 4.4 第四层:KeyPool 给 provider 选上游 key

Provider 被选中后,还要选上游 API key。

`KeyPool` 里按 provider 维护 `[]PoolKey`。每个 key 有:

- `ID`
- `Alias`
- `ProviderID`
- `Plaintext`
- `Priority`
- `Weight`
- `Status`
- `IsCooling`
- `RPMLimit`
- `TPMLimit`
- model whitelist

Planner 会过滤掉:

- disabled key。
- decrypt_failed key。
- auth_degraded key。
- cooling key。
- 不允许当前 model 的 key。
- 被健康 / 熔断 / 并发策略排除的 key。

然后把 route x key 组合成 `AttemptPlan`。

---

## 5. provider 支持多个协议时,当前怎么选 api_type

当前实现里 provider 可能有多个 `ApiTypes`,例如:

```text
provider zhipu-prod:
  api_types = [glm, glm_coding, anthropic]
```

当前主逻辑是:

```text
selected_api_type =
  if rc.EndpointApiType in provider.ApiTypes:
      rc.EndpointApiType
  else:
      provider.ApiTypes[0]
```

含义:

- 入站 decoder 声明自己是什么入口协议,例如 `/v1/chat/completions` 是 `openai`。
- Planner 看 provider 是否声明支持这个 `EndpointApiType`。
- 如果支持,就使用它。
- 如果不支持,就 fallback 到 `ApiTypes[0]`。

这个 fallback 是历史兼容行为,也是 binding-based routing 要解决的问题。

### 5.1 为什么这个逻辑有风险

例如 OpenAI client 请求 Zhipu:

```text
inbound EndpointApiType = openai
provider.ApiTypes = [glm]
```

当前匹配不到 `openai`,会 fallback 到 `glm`。如果 GLM endpoint 恰好兼容 OpenAI body,请求可能意外成功。

问题是:

- 这不是显式配置,属于 silent fallback。
- provider 支持多个协议时,`ApiTypes[0]` 的顺序会变得非常关键。
- 新增 api_type / 调整 publisher 输出顺序可能改变真实上游协议。
- 某些 capability 比如 count_tokens 可能被错误发到不支持的上游 endpoint。

### 5.2 目标设计:BindingResolver

`docs/2026-05-27-binding-based-routing-redesign.md` 的方向是把它改成:

```text
BindingResolver(provider, inbound_protocol, capability):
  找 provider.bindings 中 accepts 包含 inbound_protocol + capability 的 binding
  找到 -> 使用该 binding 的 outbound_protocol/path_prefix/auth_scheme
  找不到 -> reject binding_not_available
  只有显式 default_binding 才允许 fallback,且必须打日志/指标
```

新旧对比:

| 维度 | 当前 ApiTypes[] | 目标 Bindings[] |
| --- | --- | --- |
| 匹配输入 | `EndpointApiType` | `inbound_protocol + capability` |
| fallback | 隐式 `ApiTypes[0]` | 只有显式 `default_binding` |
| 是否知道 capability | 弱,很多靠 body sentinel | 强,chat/embed/rerank/count_tokens 等显式化 |
| 是否能表达 path prefix/auth | 分散在 providerprofile / adapter | binding 直接携带 |
| 观测 | fallback 不够显式 | binding_default_used / binding_not_available |

新人要知道:当前代码和目标设计并存过渡。看 bug 时要确认到底走的是历史 `ResolvedApiType` 逻辑,还是某个 binding PR 已落地的字段。

---

## 6. AttemptPlan 是执行层的最小单位

`AttemptPlan` 可以理解为:

```text
一次实际要发给上游的请求 = provider + upstream key + upstream model + protocol/api_type + URL/auth 参数
```

关键字段:

| 字段 | 含义 |
| --- | --- |
| `ProviderID` | 目标 provider |
| `KeyID` / `KeyAlias` | 使用哪个上游 key,日志用 alias 更安全 |
| `BaseURL` | provider base URL |
| `APIKey` | 上游 plaintext key,禁止日志输出 |
| `LogicalModel` | 平台侧模型名 |
| `UpstreamModel` | 厂商侧模型名 / deployment 名 |
| `AuthType` | bearer / x-api-key 等 |
| `Priority` | route/key 排序相关 |
| `RPMLimit` / `TPMLimit` | 上游 key 限额 |
| `APIVersion` | Azure / Gemini 等 provider 版本参数 |
| `AnthropicBeta` / `ClientAnthropicBeta` | Anthropic beta header |
| `ResolvedApiType` | planner 选中的 api_type,驱动 adapter bundle |
| `ResolvedBaseURL` | 带 api_type path prefix 后的 base URL |
| `ResponsesMode` | `/v1/responses` 当前 attempt 是 native 还是 compatible |

Executor 不再重新做模型路由。它只按 planner 给的 `[]AttemptPlan` 一个个尝试。

---

## 7. Executor 怎么执行、fallback 怎么判断

核心代码:

- `internal/dispatch/dispatch.go:Dispatcher.Dispatch`
- `internal/dispatch/executor.go:Executor.TryPlans`

### 7.1 Dispatcher 的职责

`Dispatcher.Dispatch` 做的是编排:

```text
Plan
  -> enforce special contracts, e.g. Responses stateful contract
  -> TryPlans
  -> WriteResult / WriteError
  -> maybeWriteResponseAffinity
  -> defer postProcess
```

注意 `postProcess` 在 defer 里跑,并且用独立 background context,不是 `r.Context()`。原因是客户端断开后 `r.Context()` 会取消,如果还用它释放 Redis 租约/配额,会造成泄漏。

### 7.2 Executor 的职责

Executor 按顺序尝试 plans:

```text
for plan in plans:
  preflight gates
  acquire provider/key concurrency
  check scoped circuit breaker probe permission
  call transport.Do or transport.Stream
  record attempt
  release / update health
  if success: return result
  if should fallback: continue
  else: stop
```

会影响是否继续 fallback 的因素:

| 情况 | 是否 fallback |
| --- | --- |
| 上游 5xx | 通常是 |
| 上游 429 | 通常是,会记录 Retry-After |
| context length exceeded | 是,可能换长上下文模型 |
| local adapter build error | 否,`NoRetry=true` |
| 401 / 403 | 可能标记 key auth_degraded,再按策略决定 |
| stream 已经写给客户端 | 否,不能撤回已写出的响应 |
| circuit breaker / matrix 跳过 | 不算真实上游尝试,但会记录 skip |

### 7.3 UpstreamResult 是执行结果

Transport 返回 `UpstreamResult`:

| 字段 | 含义 |
| --- | --- |
| `Success` | 上游调用是否成功 |
| `StatusCode` | HTTP status |
| `Body` | 非流式响应 body |
| `Headers` | 选定响应 header |
| `Error` | transport/build/local error |
| `Latency` | 上游耗时 |
| `Streamed` | stream 是否已经写给客户端 |
| `IsContextLengthExceeded` | 是否上下文超限 |
| `RetryAfterMs` | 429 retry-after |
| `NoRetry` | 本地不可重试错误 |
| `Normalized` | 结构化上游错误分类 |

Responder 只关心最后那个 result; Executor 负责决定哪些失败要继续尝试。

---

## 8. 上游请求怎么构造

核心代码:

- `internal/upstream/transport.go`
- `internal/upstream/adapter.go`
- `internal/upstream/builtin_registry.go`
- `internal/providerprofile`
- `internal/upstream/protocol/chat/*`

### 8.1 AdapterRegistry

`AdapterRegistry` 维护两类 adapter:

| adapter | 作用 |
| --- | --- |
| `RequestAdapter` | `StandardRequest` / raw body -> 上游 HTTP request |
| `ResponseAdapter` | 上游 HTTP response -> `StandardResponse` |

生产 wiring 使用 `NewDefaultAdapterRegistry(profiles)`:

```text
BuiltinProtocolBundles
  -> providerprofile.Registry
  -> providerID/api_type -> bundleKey
  -> RequestAdapter / ResponseAdapter
```

### 8.2 request adapter 做什么

一个 request adapter 通常负责:

- 拼上游 URL。
- 设置 method。
- 注入 auth header。
- 注入 vendor-specific header。
- 把 `StandardRequest` 转成 vendor body。
- 处理 provider-specific body massage,例如 Azure max_tokens 字段、Zhipu reasoning 字段等。

例子:

| provider / protocol | 常见处理 |
| --- | --- |
| OpenAI | `/v1/chat/completions`, bearer auth, OpenAI body |
| Azure OpenAI | deployment path、`api-version` query、`api-key` auth、max token 字段差异 |
| Anthropic | `/v1/messages`, `x-api-key`, `anthropic-version`, beta header |
| Gemini | `/v1beta/models/{model}:generateContent`, query key 或 header, stream/non-stream action |
| Zhipu GLM | `/api/paas/v4/chat/completions`, JWT-or-bearer 兼容, reasoning 字段修正 |

### 8.3 fast path 和 convert path

`HTTPTransport.buildUpstreamRequest` 会尝试判断能不能 raw passthrough。

两条路径:

| 路径 | 条件 | 特点 |
| --- | --- | --- |
| fast path | 同协议、模型匹配、不需要 body rewrite、adapter 支持 `RawRequestAdapter` | 尽量字节级转发,保留 vendor 扩展字段 |
| convert path | 默认路径 | decode -> StandardRequest -> adapter re-encode |

fast path 的价值:

- 保留 OpenAI / Anthropic / vendor 新字段。
- 减少 JSON decode/encode 成本。
- 减少字段丢失风险。

但只要模型名要替换、协议要转换、body 要 massage,就会退回 convert path。

---

## 9. 上游 HTTP 连接池怎么用在请求里

简化链路:

```text
Executor.TryPlans
  -> HTTPTransport.Do / Stream
  -> clientSetForPlan(plan)
  -> bucket = providerID + scheme://host
  -> ResolveRequestAdapterForPlan(plan)
  -> buildUpstreamRequest
  -> http.Client.Do
```

重点:

- 上游连接池不是按用户建,而是按 `(provider_id, host)` 建。
- stream 和 non-stream 是两套 transport。
- 启动会 background prewarm provider host。
- bucket 不存在时首次请求懒创建。

详细见 `docs/2026-05-28-gateway-connection-pools-and-dependency-lifecycle.md`。

---

## 10. 厂商返回后怎么适配回客户端

核心代码:

- `internal/response/responder.go`
- `internal/response/formatter.go`
- `internal/response/builtin_registry.go`
- `internal/response/sse_transform.go`
- `internal/response/error_normalize.go`
- `internal/upstream/adapter.go` 的 response adapter 部分

### 10.1 非流式响应

非流式大致是:

```text
UpstreamResult.Body
  -> response adapter ParseResponse
  -> StandardResponse
  -> FormatterRegistry.Get(rc.ResponseContract)
  -> FormatResponse
  -> write HTTP response
```

`ResponseContract` 来自入口 decoder。它决定客户端看到什么格式,而不是上游 provider 决定。

例子:

| 入站 | 上游 | 返回给客户端 |
| --- | --- | --- |
| OpenAI Chat | OpenAI | OpenAI chat completion |
| OpenAI Chat | Anthropic | OpenAI chat completion |
| Anthropic Messages | OpenAI-compatible provider | Anthropic message |
| Gemini | OpenAI-compatible provider | Gemini generateContent response |
| Responses non-stateful compatible | OpenAI chat backend | Responses envelope synthesis |

### 10.2 错误响应

错误响应会尽量 normalize:

```text
vendor error body
  -> response.Normalize(bundle, status, headers, body)
  -> model.APIError / gateway error code
  -> inbound protocol error envelope
```

这解决的问题:

- 不同厂商 401/403/429/5xx body 格式不同。
- 网关内部 fallback 判断需要统一 error class。
- 客户端看到的错误 envelope 要符合入口协议。

### 10.3 流式响应

流式路径不同:

```text
HTTPTransport.Stream
  -> upstream SSE response
  -> read chunks/events
  -> optional SSE parser + formatter transform
  -> write client ResponseWriter
  -> record usage / finish reason / disconnect reason
```

流式的关键约束:

- 一旦写出 chunk 给客户端,就不能 fallback 到别的 provider。
- 需要 SSE keepalive,避免 ALB/NAT idle timeout。
- 要限制单个 SSE event 大小,防止单行无限增长 OOM。
- 客户端断开时要取消上游请求,释放连接。

---

## 11. 配额、并发、熔断和健康

这部分分布在 auth、dispatch、runtime 中。

### 11.1 用户侧限制

认证阶段处理:

- key 是否有效。
- key 是否 revoked。
- IP / abuse 限制。
- policy gate。
- quota 预检查 / 预占。
- idempotency replay。
- platform limiter。

### 11.2 provider / key 侧限制

执行阶段处理:

- provider concurrency。
- per-key concurrency。
- RPM / TPM。
- scoped circuit breaker。
- auth health degraded key 跳过。
- cooling key 跳过。

### 11.3 健康状态从哪里来

来源包括:

- 请求实时失败反馈:429/5xx/401/403/timeout。
- `ModelProber` 主动探测。
- Redis health mirror 跨实例同步。
- config subscriber 刷新 runtime snapshot。

### 11.4 请求结束后的结算

`Dispatcher.postProcess` 负责:

- quota settle。
- concurrency release。
- usage/request/ops event emit。
- TPM correction。
- idempotency cache 写入。
- metrics 更新。

它是 defer 执行,并且使用独立 3s background context,避免客户端断开导致释放失败。

---

## 12. 配置与 runtime snapshot

### 12.1 静态配置

静态配置入口:

- `config/gateway.yaml`
- `internal/infra/config.go`
- 环境变量插值 / override

主要包括:

- server timeout。
- Redis / Kafka / Postgres。
- KMS。
- upstream timeout。
- auth 防滥用参数。
- event backend。
- testing mock。

### 12.2 动态配置

动态配置由 control-plane 发布到 Redis,网关通过 `configsync.ConfigLoader` 加载。

动态配置包括:

- providers。
- model catalog / routes。
- keypool。
- policies。
- platform defaults。
- revoked / security。
- routing overrides。

### 12.3 ConfigSubscriber

`runtime.ConfigSubscriber` 做:

- Redis Pub/Sub 订阅配置变更。
- 收到事件后 reload 对应配置。
- periodic full refresh 兜底。
- 调用 post load hooks 更新 adapter profiles、planner provider snapshot、platform hook 等。

关键原则:

```text
请求热路径读内存 snapshot;
配置更新在后台构建新 snapshot 后原子替换;
不要在每个请求里临时查 Redis 获取 provider/routes/keypool。
```

这也是 hot-path snapshot 设计的核心。

---

## 13. 事件、日志和排障入口

### 13.1 事件类型

主要事件:

| 事件 | 用途 |
| --- | --- |
| UsageEvent | 计费 / 用量 / token / fallback 结果 |
| RequestEvent | 请求审计 / 路由决策 / attempts / 错误定位 |
| OpsEvent | 运行时告警 / 配置 / fallback / degradation |
| raw body event | 诊断用,默认不应随意打开 |

### 13.2 事件后端

支持:

- Kafka: 生产常用,失败落 Postgres outbox。
- Redis Streams: 复用 Redis pool。
- BufferedEmitter: 请求链路不直接被 Kafka 慢写死。

### 13.3 日志原则

当前代码里刻意减少 hot-path debug slog。成功路径更多依赖结构化事件,异常路径用 warn/error slog。

排障优先级:

1. RequestEvent: 看 request_id、model、provider、plans、attempts、decision_steps。
2. UsageEvent: 看实际用量、fallback_chain、actual_model、token_source。
3. OpsEvent: 看系统级异常。
4. slog warn/error: 看启动、配置、上游异常、outbox、Kafka、Redis。
5. admindebug: 看当前内存 snapshot / provider / key / emitter ring。

---

## 14. 后台 worker

启动位置: `cmd/gateway/wire_runtime.go:startRuntimeServices`

| worker | 职责 |
| --- | --- |
| config subscriber | Redis Pub/Sub 配置更新 + full refresh |
| lease janitor | 清理过期 lease / 防并发租约泄漏 |
| finalize pending ledger janitor | 清理 / 补偿 pending 结算状态 |
| model prober | 主动探测模型/provider/key 健康 |
| auth health refresh loop | 拉取 Redis 中跨实例共享的 auth_degraded key 状态 |
| outbox worker | Kafka 失败事件从 Postgres outbox 重放 |
| cache auditor | 全局 cache 与 Redis truth 的审计兜底 |

这些 worker 的共同原则:

- 不应该阻塞请求主链路。
- 失败要有 backoff / metrics / logs。
- 关闭时通过 WorkerManager 和 graceful shutdown 有序退出。

---

## 15. 新增协议怎么改

新增“入口协议”时,按从外到内改。

### 15.1 入站入口

1. 在 `internal/ingress` 增加 decoder。
2. 实现 `InboundDecoder`:
   - `Pattern()`
   - `InboundProtocol()`
   - `EndpointApiType()`
   - `Decode()`
3. 注册到 `DefaultDecoderRegistry()`。
4. Decode 时填好:
   - `rc.Model`
   - `rc.Stream`
   - `rc.Std`
   - `rc.RawBody`
   - `rc.ResponseContract`
   - capability/body sentinel。

### 15.2 内部标准模型

如果新协议字段能映射到现有 `StandardRequest`,优先复用。

如果不能:

- 看是否要扩展 `StandardRequest`。
- 或放到 `VendorExtras` / `ModelParameters`。
- 明确 fast path 是否必须保留 raw body。

### 15.3 出站转换

如果要转到已有上游协议:

- 在 `internal/convert` 或 adapter 中加 translator。
- 增加 response formatter 或扩展现有 formatter。

如果新协议也可以作为上游协议:

- 增加 request adapter。
- 增加 response adapter。
- 注册 protocol bundle。
- 注册 providerprofile / api_type spec。

### 15.4 响应合同

新增入口协议几乎一定要检查:

- `internal/response/formatter.go`
- `internal/response/builtin_registry.go`
- SSE transform 是否需要新增 parser / formatter。
- 错误 envelope 是否符合该协议。

### 15.5 测试

至少补:

- decoder registry route test。
- decode body test。
- planner 能选 route / key。
- adapter build request test。
- responder format test。
- e2e happy path。
- error path:401/429/5xx/body malformed。
- stream path,如果协议支持 stream。

---

## 16. 新增 provider 怎么改

新增 provider 要先判断它是“新协议”还是“兼容已有协议”。

### 16.1 OpenAI-compatible provider

如果 provider 本质兼容 OpenAI chat/completions:

1. 在 providerprofile 注册 OpenAI compatible profile。
2. 如果 auth/path 有差异,选择或新增 bundle。
3. control-plane provider 配置里加 `api_types` / 后续 `bindings`。
4. model route 指向 provider 和 upstream model。
5. keypool 加上 provider key。
6. 跑 chat / stream / embeddings 等能力测试。

### 16.2 需要自定义 adapter 的 provider

如果 provider body/header/path 有差异:

1. 在 `internal/upstream/protocol/chat` 或对应能力目录新增 adapter。
2. 实现 `RequestAdapter` / `ResponseAdapter`。
3. 必要时实现 `RawRequestAdapter`。
4. 在 `BuiltinProtocolBundles()` 注册 bundle。
5. 在 `providerprofile` 增加 api_type spec 或 provider profile。
6. 在 error normalize 里注册错误 decoder,否则错误分类会弱化。
7. 补 e2e 和错误路径测试。

### 16.3 新 provider 最容易漏的点

| 容易漏 | 后果 |
| --- | --- |
| auth header 类型 | 上游 401/403,并可能把 key 标记 auth_degraded |
| path prefix | 404 或打到错误 endpoint |
| api version | Azure / Gemini 常见问题 |
| stream SSE 格式 | 客户端 stream 解析失败或 usage 丢失 |
| error body decoder | fallback / alert 分类不准 |
| max_tokens 字段名 | provider 拒绝请求或行为异常 |
| model name vs deployment name | OpenAI/Azure/Gemini 路径差异明显 |
| Responses native vs compatible | stateful responses 可能错误落到 chat backend |

---

## 17. 新人排障时按这个顺序看

### 17.1 请求被网关拒绝,没打到上游

先看:

1. HTTP status 和 error code。
2. RequestEvent decision steps。
3. `rc.StatusCode` 对应的阶段。
4. auth chain 是否拒绝。
5. planner error reason。

常见原因:

- 用户 key 无效 / revoked。
- 模型不存在。
- key 无权限调用模型。
- quota 不足。
- 没有 provider route。
- provider 不支持入口协议或 capability。
- 所有 key cooling / disabled / auth_degraded。
- circuit breaker 打开。

### 17.2 打到上游但失败

看:

1. `EventAttempts`。
2. provider / upstream_key / status / latency。
3. `NormalizedError.Class`。
4. 是否 fallback 到下一个 attempt。
5. `FallbackReasonChain`。
6. upstream raw error body 是否被截断。

常见原因:

- 上游 401/403: key 错、key 无模型权限、provider auth scheme 错。
- 上游 404: path / deployment / api_version 错。
- 上游 429: key/provider 限额不足。
- 上游 5xx: provider 故障或 proxy 故障。
- timeout: 连接、首包、stream、客户端断开。

### 17.3 返回格式不对

看:

1. 入站 `ResponseContract`。
2. plan 的 `ResolvedApiType` / adapter bundle。
3. response adapter 是否 parse 正确。
4. formatter 是否按入口协议输出。
5. stream transform 是否走了 fast path / contract patch / convert。

常见原因:

- 入站协议和出站协议混淆。
- Fast path 保留了 vendor 原始 envelope,但客户端期待另一种 envelope。
- Response formatter 没覆盖新字段。
- Responses native / compatible mode 判断错。

### 17.4 provider 多协议问题

看:

1. `rc.EndpointApiType` 是什么。
2. provider `ApiTypes[]` 是什么顺序。
3. `plan.ResolvedApiType` 实际选了什么。
4. providerprofile 里该 api_type 映射到哪个 bundle/path/auth。
5. 是否发生了 `ApiTypes[0]` fallback。

这类问题是 binding-based routing 重构的核心背景。

---

## 18. 重要数据结构速查

### 18.1 RequestContext

一句话:单请求全生命周期大账本。

必看字段:

- identity: `RequestID`, `ClientRequestID`, `TraceID`, `KeyID`
- ingress: `APIPath`, `EndpointApiType`, `InboundProtocol`, `ResponseContract`
- model: `RequestedModel`, `ResolvedModel`, `ActualModel`
- routing: `AllowFallback`, `RoutingStrategy`, `FallbackPolicy`
- upstream: `ProviderID`, `UpstreamKeyID`, `UpstreamRequestID`, `TTFBMs`
- fallback: `FallbackChain`, `FallbackReasonChain`, `RerouteChain`
- response: `StatusCode`, `FinishReason`, `ResponseID`, `TokenSource`

### 18.2 ModelRoute

一句话:一个 logical model 的一种 provider 供给方式。

核心字段:

- `ProviderID`
- `UpstreamName`
- `BaseURL`
- `Priority` / `Weight`
- `MaxOutput` / `ContextWindow`
- `Capabilities`
- `APIVersion`
- `AnthropicBeta`

### 18.3 PoolKey

一句话:一个上游 provider credential。

核心字段:

- `ID`, `Alias`, `ProviderID`
- `Plaintext`
- `Status`
- `IsCooling`
- `RPMLimit`, `TPMLimit`
- model whitelist

### 18.4 AttemptPlan

一句话:Executor 可以直接执行的一次上游尝试。

核心字段:

- provider/key/baseURL/APIKey
- logical/upstream model
- api version / beta header
- `ResolvedApiType`
- `ResolvedBaseURL`
- `ResponsesMode`

### 18.5 UpstreamResult

一句话:一次上游尝试的结果。

核心字段:

- success/status/body/header/error/latency
- streamed/no-retry/context-length/retry-after
- normalized error

---

## 19. 代码阅读路线建议

### 19.1 第一天:知道请求怎么走

按顺序读:

1. `README.md`
2. `cmd/gateway/main.go`
3. `cmd/gateway/wire_server.go`
4. `internal/ingress/server.go`
5. `internal/ingress/decoder_registry.go`
6. `internal/dispatch/dispatch.go`
7. `internal/routing/planner.go`
8. `internal/dispatch/executor.go`
9. `internal/upstream/transport.go`
10. `internal/response/responder.go`

### 19.2 第二天:知道配置怎么来

读:

1. `internal/infra/config.go`
2. `cmd/gateway/wire_infra.go`
3. `internal/configsync`
4. `cmd/gateway/wire_runtime.go`
5. `internal/runtime/config_subscriber.go`
6. `internal/model/model_catalog.go`

### 19.3 第三天:知道协议和 provider 怎么扩

读:

1. `internal/upstream/adapter.go`
2. `internal/upstream/builtin_registry.go`
3. `internal/upstream/protocol_registry.go`
4. `internal/providerprofile`
5. `internal/upstream/protocol/chat`
6. `internal/convert`
7. `internal/response/formatter.go`
8. `docs/2026-05-27-binding-based-routing-redesign.md`

### 19.4 第四天:知道稳定性和观测

读:

1. `internal/observe`
2. `cmd/gateway/wire_observe.go`
3. `internal/outbox`
4. `internal/providerctl`
5. `internal/runtime/model_prober.go`
6. `internal/runtime/lease_janitor.go`
7. `docs/2026-05-28-gateway-connection-pools-and-dependency-lifecycle.md`

---

## 20. 一张从大到小的总图

```text
TokenPlatform Gateway Process
|
+-- Startup / Wiring (cmd/gateway)
|   +-- load static config
|   +-- connect Redis / Postgres / Kafka
|   +-- load runtime config snapshot
|   +-- build auth / routing / dispatch / transport / server
|   +-- start runtime workers
|
+-- HTTP Ingress (internal/ingress)
|   +-- middleware
|   +-- decoder registry
|   +-- RequestContext + StandardRequest
|   +-- authAndDispatch
|
+-- Auth / Policy (internal/auth + model policy)
|   +-- user key
|   +-- revoked/blocklist
|   +-- quota / limiter
|   +-- idempotency
|   +-- model permission
|
+-- Routing (internal/routing + model catalog)
|   +-- logical model resolve
|   +-- ModelCatalog routes
|   +-- provider filtering
|   +-- keypool selection
|   +-- api_type / binding resolution
|   +-- AttemptPlan[]
|
+-- Execution (internal/dispatch)
|   +-- provider/key gates
|   +-- circuit breaker / recovery matrix
|   +-- fallback attempts
|   +-- postProcess defer
|
+-- Upstream (internal/upstream)
|   +-- adapter registry
|   +-- fast path / convert path
|   +-- HTTP transport pool
|   +-- SSE transport
|
+-- Response (internal/response)
|   +-- parse vendor response
|   +-- normalize vendor error
|   +-- format by inbound contract
|   +-- stream transform
|
+-- Runtime / Observability
    +-- config subscriber
    +-- model prober
    +-- lease janitor
    +-- Kafka / Redis Streams emitter
    +-- Postgres outbox
    +-- metrics / admindebug
```

---

## 21. 最后给新人记住的几条规则

1. **入口协议和上游协议不是一回事**。客户端从 OpenAI 入口进来,上游可能是 Anthropic/Gemini/GLM;最终响应还要回到入口协议。
2. **logical model 和 upstream model 不是一回事**。前者是平台暴露给用户的名字,后者是厂商真实模型或 deployment。
3. **provider 和 key 也不是一回事**。provider 是上游服务/厂商配置,key 是这个 provider 下的 credential。
4. **Executor 只执行 AttemptPlan,不重新做模型路由**。如果 plan 字段错了,后面都会跟着错。
5. **stream 一旦写出就不能 fallback**。非流式可以在 429/5xx/timeout 后尝试下一个 plan。
6. **不要在热路径临时查 Redis 取 provider/routes/keypool**。热路径应该读内存 snapshot。
7. **上游连接池不是按用户建的**。它按 `(provider_id, host)` bucket 共享。
8. **ApiTypes[0] fallback 是历史风险点**。多协议 provider 的问题优先看 `EndpointApiType`、`ApiTypes[]`、`ResolvedApiType`。
9. **新增 provider 优先复用 protocol bundle**。只有 path/header/body/error 真不同,才新增 adapter。
10. **排障先看 RequestEvent 的 attempts/decision_steps**。它比成功路径 debug log 更可靠。
