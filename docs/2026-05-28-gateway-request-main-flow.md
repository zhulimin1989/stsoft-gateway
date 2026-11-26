# Gateway Request Main Flow

- 日期: 2026-05-28
- 状态: Draft v1
- 关联代码: `internal/ingress` / `internal/auth` / `internal/routing` / `internal/dispatch` / `internal/upstream` / `internal/response` / `internal/model`

## 1. 摘要

一个请求从进入网关到返回客户端,主链路可以拆成 8 段:

```text
HTTP request
  -> middleware
  -> ingress decoder
  -> auth chain
  -> planner: model -> route/provider -> key -> binding/api_type
  -> executor: gates -> attempts -> transport
  -> upstream adapter: build vendor request
  -> responder: parse vendor response -> format inbound protocol response
  -> post process: settle quota / emit events / idempotency cache / metrics
```

当前实现的核心特点:

- 入站协议由 `InboundDecoder` 决定,例如 OpenAI Chat、Responses、Anthropic Messages、Gemini、Embeddings、Rerank、CountTokens。
- 内部统一用 `model.RequestContext` + `model.StandardRequest` 承载请求事实。
- 模型路由通过 `ModelCatalog.Resolve(logical_model)` 找到候选 `ModelRoute`。
- provider 选择由 routing strategy、route policy、health/cooling/CB 过滤共同决定。
- upstream API key 来自 `KeyPool.GetKeysWithStrategy(provider, logical_model)`。
- 底层厂商协议当前主要由 `plan.ResolvedApiType -> providerprofile.APITypeSpec -> adapter bundle` 决定。
- 非流式响应先解析成 `StandardResponse`,再按入口 `ResponseContract` 格式化回客户端协议;流式响应在 SSE transport 中边读边写。

## 2. 总览图

```text
Client
  |
  | HTTP POST /v1/chat/completions 等
  v
[Server.Handler middleware]
  | BodySize / AuthHeader sanity / RequestID / Trace / AccessLog / Recover / MaxConns
  v
[ServeMux + InboundDecoder]
  | pattern -> decoder
  | decoder.Decode -> RequestContext + StandardRequest / raw body / sentinel body
  v
[authAndDispatch]
  | model name check / route policy headers / auth chain
  | key meta / revoked / blocklist / quota / idempotency / platform limiter
  v
[Dispatcher.Dispatch]
  |
  +--> Planner.Plan
  |      requested model -> alias/provider hint -> logical model
  |      ModelCatalog.Resolve(logical model) -> ModelRoute[]
  |      route policy + strategy + filters -> ordered candidate routes
  |      KeyPool.GetKeysWithStrategy(provider, model) -> PoolKey[]
  |      key filters: enabled / whitelist / cooling / CB / auth_degraded
  |      route x key -> AttemptPlan[]
  |
  +--> Executor.TryPlans
  |      retry budget / recovery matrix / provider gate chain
  |      provider/key concurrency / CB half-open probe
  |      transport.Do or transport.Stream
  |
  +--> Responder.WriteResult
  |      upstream error normalization OR adapter.ParseResponse -> StandardResponse
  |      Formatter(ResponseContract).FormatResponse -> client wire shape
  |
  +--> postProcess
         quota settle / usage events / TPM correction / idempotency cache / metrics
```

## 3. 入口匹配:HTTP path 到 RequestContext

### 3.1 Middleware

入口 handler 在 `internal/ingress/server.go` 里组装。`Server.Handler()` 的顺序是:

```text
Request
  -> BodySizeMiddleware
  -> RejectMultipleAuthHeaders
  -> RequestIDMiddleware
  -> TracePropagationMiddleware
  -> AccessLogMiddleware
  -> RecoverMiddleware
  -> MaxConnectionsMiddleware
  -> ServeMux
```

这些层做的是通用保护和观测,不做模型/provider 选择。

### 3.2 Decoder 匹配

每个业务 endpoint 由 `DefaultDecoderRegistry()` 注册一个 `InboundDecoder`。`Server.handleViaDecoder()` 做两件事:

1. 先根据 ServeMux 命中的 decoder 写入预览信息:
   - `rc.InboundProtocol = d.InboundProtocol()`
   - `rc.EndpointApiType = d.EndpointApiType()`
   - `rc.APIPath = r.URL.Path`
2. 调用 `d.Decode(r, timeout)` 把客户端请求解析成 `RequestContext`。

典型映射:

| 入口 | decoder 输出 | 当前用途 |
|---|---|---|
| `POST /v1/chat/completions` | `InboundProtocol=openai`, `EndpointApiType=openai` | OpenAI Chat 协议入口 |
| `POST /v1/responses` | `InboundProtocol=responses/openai_responses`, `EndpointApiType=openai_responses` | Responses 协议入口 |
| `POST /v1/messages` | `InboundProtocol=anthropic`, `EndpointApiType=anthropic` | Anthropic Messages 入口 |
| `POST /v1/messages/count_tokens` | `EndpointApiType=anthropic`, count_tokens body | Anthropic count_tokens |
| `POST /v1beta/models/...` | `EndpointApiType=gemini` | Gemini generate/stream generate |
| `POST /v1/embeddings` | `EndpointApiType=openai`, `EmbeddingBody` | Embedding |
| `POST /v1/rerank` | `EndpointApiType=openai`, `RerankRequest` | Rerank |
| Zhipu `/api/paas/v4/...` | `EndpointApiType=glm` | GLM native endpoint |
| Zhipu `/api/coding/paas/v4/...` | `EndpointApiType=glm_coding` | GLM Coding endpoint |

当前代码还没有全面使用一等公民的 `rc.Capability`;能力判断仍部分依赖 `EmbeddingBody` / `RerankRequest` / `CountTokensBody` 等 sentinel 字段。binding-based routing 设计会把这部分显式化。

### 3.3 标准化请求

decoder 通常会填充:

- `rc.Model` / `rc.RequestedModel`
- `rc.Stream`
- `rc.RawBody`
- `rc.Std *model.StandardRequest`
- `rc.ResponseContract`
- `rc.Hints`
- 特殊 body: `EmbeddingBody` / `RerankRequest` / `CountTokensBody`

`StandardRequest` 是网关内部的中间请求模型。跨协议转发时,adapter 以它为输入构造上游协议请求。

## 4. 认证链:客户端 key、权限、配额、幂等

入口 decode 成功后进入 `Server.authAndDispatch()`。

这一段先做通用请求检查:

- 调整 timeout。
- 校验客户端传入的 model 名不能是 `provider/model` 这种 provider-prefixed 形式。
- 解析 route policy header。
- 写入 deprecated routing header warning。

然后执行 `authChain.Check(r, rc)`。认证链会把客户端身份与准入信息写入 `RequestContext`,典型包括:

- client API key 对应的 `KeyMeta`。
- revoked / IP blocklist 判断。
- scope / model permission。
- RPM/TPM / budget / concurrency admission。
- idempotency marker 或 replay。
- platform local limiter。

如果 idempotency 命中已完成响应,auth chain 会返回 `IdempotencyReplayError`,入口直接把缓存响应写回客户端,不会进入 planner/executor。

## 5. 路由规划:模型怎么匹配 provider 和 upstream key

核心入口是 `Dispatcher.Dispatch()` 调用:

```go
plans, err := d.planner.Plan(ctx, rc, d.catalog, d.keyPool)
```

当前实现是 `routing.DefaultPlanner.Plan()`。

### 5.1 requested model -> logical model

planner 首先执行模型解析:

```text
resolveRequestedModel(catalog, rc.Model)
  -> providerHint
  -> primaryModel
  -> modelResolution
```

这里处理:

- 模型 alias。
- provider hint。
- 最终 `rc.ResolvedModel`。
- `rc.ModelResolution`。

如果 quota policy 给了 `degrade_target`,planner 会在 fallback policy 允许时把 primary model 改成 downgrade model。

### 5.2 logical model -> ModelRoute[]

对某个 logical model,planner 调用:

```go
routes := catalog.Resolve(logicalModel)
```

`ModelCatalog` 返回该逻辑模型的候选 `ModelRoute[]`。每个 route 描述一个 provider 上的具体上游模型,典型字段包括:

- `ProviderID`
- `BaseURL`
- `UpstreamName`
- `Priority`
- `Weight`
- `MaxOutput`
- `AuthType`
- `APIVersion`
- `AnthropicBeta`
- route policy / required capability 等

如果没有 route,planner 返回 `model_not_found` 或对应 `PlannerError`。

### 5.3 route policy 与 provider 候选过滤

拿到 `routes` 后,planner 会合并 route policy:

- request header policy。
- model/platform default policy。
- fallback policy。
- preferred providers。
- max attempts。
- required tags / capabilities。

然后按策略排序和过滤候选:

```text
routes
  -> preferred provider ordering
  -> routing strategy selector
  -> RequestPolicyFilter
  -> TagFilter
  -> ScopedHealthFilter / custom filters
  -> filtered routes
```

`RouteStrategyRegistry` 负责把策略名解析成 `ModelSelector`,比如默认选择、权重、优先级、latency-aware 等。

### 5.4 provider route -> upstream key pool

对每个被选中的 route,planner 取该 provider 的 key:

```go
keys, poolStrategy := keyPool.GetKeysWithStrategy(route.ProviderID, logicalModel)
```

key 来自配置同步构建的 `KeyPool`,每个 `PoolKey` 包含:

- `ID` / `Alias`
- `ProviderID`
- `Plaintext`
- `Status`
- `Priority` / weight
- `RPMLimit` / `TPMLimit`
- model whitelist
- key strategy

然后 planner 逐个过滤 key:

| 过滤 | 目的 |
|---|---|
| `IsEnabled()` | 跳过 admin disabled / decrypt_failed key |
| `IsModelAllowed(logicalModel)` | key 级模型白名单 |
| `coolingChecker.IsKeyCooling` | 跳过近期 429 cooling 的 key |
| `scopedHealthChecker.IsKeyHealthy` | 跳过 key-route / provider-model / provider-endpoint CB open 的 key |
| `authHealthChecker.IsDegraded` | 跳过 401/403 auth_degraded 的 key |

key 选择策略来自 `KeyStrategyRegistry`,由 keypool strategy 决定。策略缺失时回落到 planner 默认 key selector。

### 5.5 route x key -> AttemptPlan

每个通过过滤的 route/key 组合会生成一个 `model.AttemptPlan`。这是后续 executor/transport 的执行单位。

AttemptPlan 关键字段:

- `ProviderID`
- `KeyID` / `KeyAlias`
- `BaseURL`
- `APIKey` 明文上游 key
- `LogicalModel`
- `UpstreamModel`
- `ResolvedApiType`
- `ResolvedBaseURL`
- `ResponsesMode`
- `AuthType`
- `MaxOutput`
- `Priority`
- `RPMLimit` / `TPMLimit`
- `APIVersion`
- `AnthropicBeta` / `ClientAnthropicBeta`
- `IsFallback`
- provider request id opt-in 等

当前 multi-binding 相关字段主要是:

```text
rc.EndpointApiType + provider.ApiTypes[]
  -> planner.resolveBinding()
  -> plan.ResolvedApiType
  -> providerprofile.ResolveAPITypeSpec(plan.ResolvedApiType)
```

`resolveBinding` 当前语义:

- 如果 `rc.EndpointApiType` 在 `provider.ApiTypes[]` 中,使用它。
- 否则 fallback 到 `provider.ApiTypes[0]`。
- 再通过 `providerprofile.ResolveAPITypeSpec(apiType)` 得到默认 auth type / bundle / upstream protocol 等。

这也是 binding-based routing 文档要重构的地方:把 `ApiTypes[0]` silent fallback 替换成显式 `bindings[]` + `BindingResolver`。

### 5.6 fallback model expansion

如果 route policy 允许 fallback,planner 会沿 `catalog.GetFallbackModel(current)` 追加 fallback model 的 plans。

关键点:

- fallback model 也会完整走 `catalog.Resolve -> route filter -> key selection`。
- 如果 anonymized mode 禁止跨 provider fallback,会把 fallback plans 限制在 primary provider。
- fallback model 权限会再检查 `rc.Meta.IsModelAllowed(next)`。
- fallback 失败不会覆盖 primary plans;只跳过该 fallback model。

### 5.7 Responses session affinity

对 `/v1/responses` 且带 `previous_response_id` 的请求,planner 会查 session affinity:

```text
previous_response_id -> provider_id + key_id
```

如果命中并且对应 plan 仍存在,planner 把 plan list 收缩到该 provider/key。这样后续 turn 能回到同一个 upstream,避免 Responses state 无法解密。

## 6. 执行计划:gate、重试、fallback、transport

`Dispatcher.Dispatch()` 拿到 plans 后,先做 `/v1/responses` contract 检查。然后调用:

```go
result := d.executor.TryPlans(r.Context(), plans, rc, w)
```

### 6.1 Executor 遍历 AttemptPlan

Executor 按顺序遍历 `plans`。每个 plan 都可能被执行,也可能被跳过。

跳过原因包括:

- retry budget 达到上限。
- 总 wall time 超时。
- recovery matrix 不允许从上个错误切换到这个维度。
- key cooling。
- provider gate chain reject。
- provider concurrency / provider-key concurrency reject。
- circuit breaker half-open probe 限制。
- Responses per-attempt contract reject。

### 6.2 GateChain

每个 attempt 出网关前会先过 provider gate chain:

```go
e.gates.Check(ctx, plan, rc)
```

这里通常做 provider/key 维度的准入,例如:

- upstream key RPM/TPM reservation。
- provider budget。
- provider/key 保护类 gate。

gate reject 时,executor 不出网关,直接尝试下一个 plan。

### 6.3 Provider concurrency 与 circuit breaker

Gate 通过后,executor 还会做:

- provider total concurrency。
- provider-key fair-share concurrency。
- scoped circuit breaker half-open probe acquire。

这些是 attempt-scoped 的,请求结束或 attempt 结束会释放。

### 6.4 写入当前执行上下文

真正调用上游前,executor 把当前 plan 写入 `RequestContext`:

- `rc.UpstreamURL`
- `rc.ExecutedBaseURL`
- `rc.UpstreamAPIKey`
- `rc.UpstreamModel`
- `rc.ProviderID`
- `rc.UpstreamKeyID`
- `rc.UpstreamKeyAlias`
- `rc.UpstreamProtocol`
- `rc.ExecutedApiType`
- `rc.ResponsesMode`

这里会通过 `AdapterRegistry.ResolveBindingForPlan(plan)` 解析 adapter bundle / upstream protocol。

## 7. 底层厂商协议匹配:ResolvedApiType -> adapter bundle

当前实现里,底层协议匹配不是靠统一 `ProtocolRegistry`,而是靠 provider profile + adapter registry。

### 7.1 providerprofile

`providerprofile` 注册了 api_type 到 profile builder 的映射。典型 api_type:

| api_type | profile / bundle |
|---|---|
| `openai` | OpenAI bundle, bearer |
| `doubao` | OpenAI protocol + Doubao bundle |
| `azure` | OpenAI protocol + Azure bundle, x-api-key |
| `anthropic` | Anthropic bundle, x-api-key |
| `gemini` | Gemini bundle, x-api-key |
| `glm` | GLM bundle, `/api/paas/v4` path prefix |
| `glm_coding` | GLM protocol, `/api/coding/paas/v4` path prefix |
| `zhipu` | alias -> `glm` |
| `openai_responses` | Responses bundle |
| `cohere_v2` | Cohere bundle |

Planner 写入 `plan.ResolvedApiType`,transport/responder 再调用:

```text
providerprofile.ResolveAPITypeSpec(plan.ResolvedApiType)
  -> BundleKey
  -> DefaultAuthType
  -> UpstreamProtocol
  -> OutboundPathPrefix
```

### 7.2 AdapterRegistry

`AdapterRegistry` 根据 plan 解析 request/response adapter:

```text
ResolveRequestAdapterForPlan(plan)
ResolveResponseAdapterForPlan(plan)
ResolveAdapterKeyForPlan(plan)
ResolveBindingForPlan(plan)
```

优先级:

```text
plan.ResolvedApiType
  -> providerprofile.ResolveAPITypeSpec(api_type)
  -> bundle key
  -> adapter registry lookup
  -> fallback providerID-based lookup
```

这保证一个 provider 多 api_type 时,同一个 ProviderID 可以按入口 endpoint 选择不同 adapter。例如 Zhipu `glm` 和 `glm_coding` 共用 provider/key,但上游 path prefix 不同。

### 7.3 当前特殊路径

Transport 里有几个非 chat 的特殊路径:

| 请求类型 | 当前路径 |
|---|---|
| `CountTokensBody` | `buildAnthropicCountTokensRequest` raw forward |
| `EmbeddingBody` | 按 adapter bundle 选择 `embed.NewOpenAI/Gemini/Azure/Zhipu/DoubaoArk` |
| chat/rerank/normal | `ResolveRequestAdapterForPlan(plan).BuildRequest(...)` |
| Responses native | raw adapter zero-copy,必要时 patch `model` 字段 |
| same-protocol fast path | `BuildRequestRaw(plan, rc.RawBody)` |

## 8. 构造上游请求:adapter 做什么

Transport 的非流入口是 `HTTPTransport.Do()`。它先确保 `plan.APIKey` 非空,然后构造上游 HTTP request。

### 8.1 请求构造流程

```text
HTTPTransport.Do
  -> choose adapter
  -> buildUpstreamRequest(adapter, plan, rc)
     -> native responses raw path OR fast path OR adapter.BuildRequest(plan, rc.Std)
  -> req.WithContext(ctx)
  -> optional X-Gateway-Request-ID
  -> optional raw body capture
  -> http client Do(req)
  -> UpstreamResult
```

### 8.2 adapter.BuildRequest

每个厂商 adapter 负责:

- 把 `StandardRequest` 转成厂商请求 JSON。
- 拼 URL path。
- 写 auth header。
- 写协议固定 header/query。
- 应用厂商特殊 body patch。

例子:

| adapter | 典型行为 |
|---|---|
| OpenAI | `StandardToOpenAI`, `/v1/chat/completions`, bearer |
| Anthropic | `StandardToAnthropic`, `/v1/messages`, `x-api-key`, `anthropic-version/beta` |
| Gemini | `StandardToGemini`, `/{apiVersion}/models/{model}:generateContent` 或 `:streamGenerateContent` |
| Zhipu/GLM | OpenAI-family body, `/api/paas/v4` 或 `/api/coding/paas/v4`, JWT/Bearer 自适应, reasoning -> thinking patch |
| Doubao | OpenAI-family body, `/api/v3/chat/completions` |
| Azure | OpenAI-family body, deployment path + `api-version` query + `api-key` header |

### 8.3 未来设计里的变化

binding-based routing 设计会把现在散在 adapter 里的 URL/Auth/Protocol 选择拆出来:

```text
BindingResolver
  -> outbound_protocol / path_prefix / auth_scheme
ProtocolRegistry
  -> method / path_template / query / fixed_headers
TranslationMatrix
  -> request translator / response formatter
VendorPatchRegistry
  -> vendor body patch
OutboundRequestBuilder
  -> final http.Request
```

但当前生产代码还主要是 adapter 自己完成这些事情。

## 9. 上游返回后:怎么适配回客户端协议

非流式响应由 `Responder.WriteResult()` 处理。

### 9.1 错误响应

如果 `UpstreamResult.StatusCode >= 400`,Responder 会:

- 规范化 upstream error。
- 根据 disclosure policy 决定是否暴露 provider/upstream 原文。
- 构造协议感知错误响应。
- 写回客户端。

空 body 的 502/504 会被区分为:

- `upstream_timeout`
- `upstream_unreachable`
- `empty_error_body`

### 9.2 成功响应 fast path

如果满足 same-wire-protocol fast path,Responder 可以不做 `ParseResponse -> FormatResponse` 往返,直接转发 raw body。

但仍会做:

- usage extract。
- disclosure filter。
- model field patch。
- gateway diagnostic headers。
- idempotency response body capture。

### 9.3 adapter -> StandardResponse -> formatter

普通非流式成功响应走标准转换链:

```text
upstream raw body
  -> ResponseAdapter.ParseResponse(body)
  -> model.StandardResponse
  -> apply usage to RequestContext
  -> tokenizer fallback if usage missing
  -> FormatterRegistry.Get(rc.ResponseContract)
  -> Formatter.FormatResponse(StandardResponse)
  -> disclosure filter / gateway meta
  -> write client response
```

关键点:

- `ResponseAdapter` 由 `plan.ResolvedApiType` / `rc.ExecutedApiType` 决定。
- `Formatter` 由客户端入口协议的 `rc.ResponseContract` 决定。
- 这就是跨协议返回适配的核心:上游厂商响应先归一到 `StandardResponse`,再按客户端原协议格式化。

例如:

```text
OpenAI client -> Anthropic upstream
  Anthropic raw response
  -> Anthropic.ParseResponse
  -> StandardResponse
  -> OpenAIFormatter.FormatResponse
  -> OpenAI-compatible response
```

```text
Anthropic client -> OpenAI/GLM upstream
  OpenAI-family raw response
  -> OpenAI.ParseResponse / GLM.ParseResponse
  -> StandardResponse
  -> AnthropicFormatter.FormatResponse
  -> Anthropic Messages response
```

```text
Responses client -> Chat-only upstream, stateless
  OpenAI Chat raw response
  -> OpenAI.ParseResponse
  -> StandardResponse
  -> ResponsesFormatter.FormatResponse
  -> Responses envelope
```

### 9.4 Count tokens passthrough

`/v1/messages/count_tokens` 是特殊响应契约。成功时 Responder 直接 passthrough:

```text
{"input_tokens": N}
```

不走 chat adapter 的 `ParseResponse`,否则会变成空 choices。

## 10. 流式响应链路

流式请求在 executor 中调用:

```go
e.transport.Stream(attemptCtx, plan, rc, streamWriter)
```

SSE transport 负责:

- 构造上游 request。
- 建立上游 SSE 连接。
- 读取上游 chunk。
- 按上游协议解析 chunk。
- 按客户端 `ResponseContract` 写回 SSE event。
- 记录 TTFB / token / disconnect stage / stream end reason。

流式响应通常不会回到 `Responder` 做 body transform,因为数据已经边读边写。`Responder.WriteResult()` 看到 `result.Streamed=true` 只记录状态。

## 11. 请求结束后的后处理

`Dispatcher.Dispatch()` 有 defer 调用 `postProcess()`。这部分不影响客户端实时响应,但影响计费、审计、幂等和指标。

### 11.1 同步终态

postProcess 首先做:

- request finalizer `Finalize(ctx, rc)`。
- quota settlement。
- concurrency release。
- terminal facts emit。

会发出:

- RequestEvent。
- UsageEvent。
- ErrorEvent。

### 11.2 异步/best-effort 后处理

随后进入 bounded worker pool 或 inline fallback:

- TPM correction:用真实 token 修正预估 reservation。
- Prometheus token usage metrics。
- idempotency cache write:
  - 成功且有 response body:写 `done:<body_hash>:<response>`。
  - 失败:清理 processing marker。

Responses 请求成功时还会写 session affinity:

```text
response_id -> provider_id + key_id
```

供下一轮 `previous_response_id` 路由回同一个 upstream。

## 12. 一个完整例子:OpenAI Chat 请求打到 Zhipu GLM

输入:

```http
POST /v1/chat/completions
Authorization: Bearer sk-client

{"model":"glm-4.7","messages":[{"role":"user","content":"hi"}],"stream":false}
```

主链路:

```text
1. ServeMux 命中 OpenAI chat decoder
   -> rc.InboundProtocol=openai
   -> rc.EndpointApiType=openai
   -> rc.Std = StandardRequest{Model: glm-4.7, Messages: ...}

2. auth chain 校验 client key
   -> rc.Meta / scopes / quotas / idempotency / rate reservations

3. Planner 解析模型
   -> catalog.Resolve("glm-4.7")
   -> routes: [{ProviderID: zhipu-prod, UpstreamName: glm-4.7, BaseURL: https://open.bigmodel.cn}]

4. Planner 选择 provider route
   -> route policy / strategy / filters
   -> selected route zhipu-prod

5. Planner 选择 upstream key
   -> keyPool.GetKeysWithStrategy("zhipu-prod", "glm-4.7")
   -> filter disabled / whitelist / cooling / CB / auth_degraded
   -> selected PoolKey k1

6. Planner 解析 binding/api_type
   -> rc.EndpointApiType=openai
   -> provider.ApiTypes contains openai ? use openai; otherwise current code falls back ApiTypes[0]
   -> plan.ResolvedApiType
   -> plan.AuthType

7. Executor 执行 attempt
   -> gate chain
   -> provider/key concurrency
   -> scoped CB probe
   -> transport.Do(plan, rc)

8. Transport 选择 adapter
   -> AdapterRegistry.ResolveRequestAdapterForPlan(plan)
   -> Zhipu/GLM adapter
   -> StandardToOpenAI body
   -> Zhipu reasoning/thinking patch if needed
   -> URL: https://open.bigmodel.cn/api/paas/v4/chat/completions
   -> Authorization: Bearer/JWT upstream key

9. 上游返回 OpenAI-family response
   -> Responder.ResolveResponseAdapterForPlan(plan)
   -> ParseResponse -> StandardResponse
   -> OpenAIFormatter because inbound response contract is chat_completions
   -> write OpenAI-compatible JSON to client

10. postProcess
   -> quota settlement / usage event / TPM correction / idempotency cache / metrics
```

## 13. 当前实现与目标设计的差异

| 关注点 | 当前实现 | binding-based routing 目标 |
|---|---|---|
| 入站协议 | `InboundDecoder.InboundProtocol()` + `EndpointApiType()` | 增加显式 `Capability` / `RequestContract` |
| provider binding | `provider.ApiTypes[]` + `EndpointApiType` membership + `ApiTypes[0]` fallback | `bindings[]` + `BindingResolver`,无 silent fallback |
| 底层协议 | `ResolvedApiType -> providerprofile -> adapter bundle` | `outbound_protocol -> ProtocolRegistry` |
| URL/Auth | 多数在 adapter 内硬编码 | `ProtocolRegistry + AuthSchemes + OutboundRequestBuilder` |
| 跨协议请求转换 | adapter 内调用 `StandardToX` | `TranslationMatrix` 显式声明 |
| 厂商 body patch | adapter 内散落 | `VendorPatchRegistry` 或 codec hook |
| 响应转换 | `ResponseAdapter.ParseResponse -> Formatter` | 保留,但由 matrix/contract 更显式驱动 |
| 请求内 snapshot | planner 构建 plans 时固化部分字段 | RuntimeSnapshot + OutboundSpec |

## 14. 关键数据对象速查

| 对象 | 生命周期 | 作用 |
|---|---|---|
| `RequestContext` | 单请求 | 串联 auth/routing/dispatch/response/observability 的上下文 |
| `StandardRequest` | 单请求 | 内部标准请求模型,adapter 输入 |
| `ModelCatalog` | 全局热数据 | logical model -> route list / alias / fallback |
| `ModelRoute` | catalog 派生 | provider/upstream model/baseURL/route policy |
| `KeyPool` | 全局热数据 | provider -> upstream keys + strategy |
| `PoolKey` | keypool 派生 | upstream API key、状态、限流、白名单 |
| `AttemptPlan` | 单请求计划 | 一次上游尝试的 provider/key/model/api_type/auth 信息 |
| `ProviderSnapshot` | 全局热数据 | provider.ApiTypes 等 provider 元信息 |
| `APITypeSpec` | 静态/派生 | api_type -> bundle/auth/protocol/path prefix |
| `RequestAdapter` | 静态 registry | StandardRequest -> upstream HTTP request |
| `ResponseAdapter` | 静态 registry | upstream response -> StandardResponse |
| `Formatter` | 静态 registry | StandardResponse -> client protocol response |
| `UpstreamResult` | 单 attempt 结果 | status/body/error/latency/streamed/normalized error |

