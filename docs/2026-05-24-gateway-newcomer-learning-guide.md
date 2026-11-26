# tokenplatform-gateway 网关学习文档

## 1. 一句话理解网关

`tokenplatform-gateway` 是一个多协议、多模型、多 provider 的 LLM 转发网关。

它的核心职责不是“简单 HTTP 代理”，而是：

- 接收不同客户端协议：OpenAI Chat、OpenAI Responses、Anthropic Messages、Gemini、Zhipu/GLM、Embeddings、Count Tokens、Rerank 等。
- 把客户端请求标准化成内部统一结构：`model.RequestContext`、`model.StandardRequest`。
- 基于 Redis 中 publisher 下发的配置做鉴权、限流、路由、provider/key 选择、fallback、circuit breaker。
- 把请求转换为上游 provider 协议并发送。
- 把上游响应转换回客户端期望协议。
- 采集 RequestEvent / UsageEvent / OpsEvent / RawBodyEvent，写 Kafka，失败时进入 PG outbox。
- 支撑 sdk-compat、mockllm、internal/e2e 等多层兼容性验证。

最重要的主链路是：

```text
Client SDK / CLI
  -> ingress.Server
  -> InboundDecoder
  -> RequestContext
  -> auth.Chain
  -> routing.Planner
  -> dispatch.Executor
  -> upstream.HTTPTransport
  -> upstream protocol adapter
  -> upstream provider
  -> response.Responder / SSEConverter / Formatter
  -> observe.EmitTerminalFacts
  -> Kafka / Outbox
```

## 2. 系统位置与整体架构

### 2.1 网关在平台中的位置

当前代码体现的系统边界是：

```text
publisher / control-server
  -> 写 Redis 配置
  -> 发 Pub/Sub 更新
  -> gateway 热加载

gateway
  -> 对外提供兼容 OpenAI / Anthropic / Gemini 等协议的 API
  -> 对内读取 Redis 配置
  -> 对上游 provider 发请求
  -> 对 Kafka / PG outbox 写事件

mockllm
  -> 本地 / CI 模拟上游 provider

tokenplatform-sdk-compat
  -> 黑盒验证真实 SDK / CLI / Agent 框架是否能通过 gateway 正常工作
```

关键代码：

- 启动入口：`cmd/gateway/main.go`
- HTTP 服务：`internal/ingress/server.go`
- 配置同步：`internal/configsync/`、`internal/runtime/config_subscriber.go`
- 路由规划：`internal/routing/planner.go`
- 调度执行：`internal/dispatch/dispatch.go`、`internal/dispatch/executor.go`
- 上游转发：`internal/upstream/transport.go`
- 协议 adapter：`internal/upstream/protocol/`
- 响应转换：`internal/response/`
- 事件：`internal/observe/`、`internal/model/request_events.go`、`internal/model/raw_body_event.go`
- outbox：`internal/outbox/`

### 2.2 文字版架构图

```text
┌─────────────────────────────┐
│ Client SDK / CLI / Agent    │
│ OpenAI / Anthropic / Gemini │
└──────────────┬──────────────┘
               │
               ▼
┌─────────────────────────────┐
│ ingress.Server              │
│ middleware / mux / probes   │
└──────────────┬──────────────┘
               │
               ▼
┌─────────────────────────────┐
│ InboundDecoder              │
│ body -> RequestContext      │
└──────────────┬──────────────┘
               │
               ▼
┌─────────────────────────────┐
│ auth.Chain                  │
│ key / policy / limit / cc   │
└──────────────┬──────────────┘
               │
               ▼
┌─────────────────────────────┐
│ routing.DefaultPlanner      │
│ model -> attempts           │
└──────────────┬──────────────┘
               │
               ▼
┌─────────────────────────────┐
│ dispatch.Executor           │
│ gate / retry / fallback / CB│
└──────────────┬──────────────┘
               │
               ▼
┌─────────────────────────────┐
│ upstream.HTTPTransport      │
│ adapter -> provider HTTP    │
└──────────────┬──────────────┘
               │
               ▼
┌─────────────────────────────┐
│ response.Responder          │
│ parse / format / SSE convert│
└──────────────┬──────────────┘
               │
               ▼
┌─────────────────────────────┐
│ observe events              │
│ Request / Usage / Ops / Raw │
└──────────────┬──────────────┘
               │
               ▼
┌─────────────────────────────┐
│ Kafka + PG Outbox           │
└─────────────────────────────┘
```

## 3. 一次请求完整生命周期

以 `POST /v1/chat/completions` 为例。

### 3.1 请求进入 HTTP Server

入口：

- `cmd/gateway/main.go`
- `internal/ingress/server.go`

启动时 `cmd/gateway/main.go` 完成：

- 加载 yaml/env 配置
- 连接 Redis
- 加载 runtime config
- 初始化 KMS retry
- 初始化 PG outbox
- 初始化 Kafka emitter
- 初始化 auth chain
- 初始化 dispatcher
- 构建 HTTP server
- 注册 admin/debug/metrics/probe 路由
- 启动 config subscriber / outbox worker / runtime workers

核心函数：

- `main`：`cmd/gateway/main.go`
- `NewServer`：`internal/ingress/server.go`
- `setupRoutes`：`internal/ingress/server.go`
- `Handler`：`internal/ingress/server.go`

### 3.2 中间件处理

`Server.Handler()` 组合中间件：

文件：`internal/ingress/server.go`

链路包括：

- `ProtocolErrorFallback`
- `BodySizeMiddleware`
- `RejectMultipleAuthHeaders`
- `RequestIDMiddleware`
- `TracePropagationMiddleware`
- `AccessLogMiddleware`
- `RecoverMiddleware`
- `MaxConnectionsMiddleware`

常见坑：

- 如果请求同时带 `Authorization`、`x-api-key`、`x-goog-api-key`，会被 `RejectMultipleAuthHeaders` 拒绝。
- `ProtocolErrorFallback` 要靠近 mux，否则可能错误包裹正常响应。
- `/metrics`、`/debug/pprof` 是单端口挂载，代码注释明确要求 LB/WAF/IP allowlist 控制访问。

### 3.3 协议识别与 Decoder

所有协议入口通过 `DecoderRegistry` 注册。

文件：

- `internal/ingress/decoder_registry.go`
- `internal/ingress/decoder.go`
- `internal/ingress/decoder_anthropic.go`
- `internal/ingress/decoder_responses.go`
- `internal/ingress/decoder_gemini.go`
- `internal/ingress/decoder_embedding.go`
- `internal/ingress/decoder_rerank.go`
- `internal/ingress/decoder_anthropic_count_tokens.go`

核心接口：

```go
type InboundDecoder interface {
    Pattern() string
    InboundProtocol() string
    Decode(r *http.Request, timeoutMs int) (*model.RequestContext, error)
}
```

默认注册：

文件：`internal/ingress/decoder_registry.go`

- `POST /v1/chat/completions` -> OpenAI Chat
- `POST /v1/responses` -> OpenAI Responses-compatible
- `POST /v1/messages` -> Anthropic Messages
- `POST /v1beta/models/` -> Gemini
- `POST /v1/embeddings` -> OpenAI Embeddings
- `POST /api/paas/v4/embeddings` -> Zhipu Embeddings
- `POST /v1/messages/count_tokens` -> Anthropic Count Tokens
- `POST /v1/rerank` -> Rerank
- `POST /api/paas/v4/chat/completions` -> Zhipu Chat
- `POST /api/coding/paas/v4/chat/completions` -> Zhipu Coding Chat

### 3.4 构建 RequestContext

核心结构：

文件：`internal/model/request_context.go`

`RequestContext` 是整个请求生命周期的上下文对象，里面存：

- 请求身份：`RequestID`、`ClientRequestID`
- 鉴权信息：`KeyID`、`KeyType`、`ScopeAttrs`、`Meta`
- 客户端上下文：`ClientIP`、`UserAgent`、`APIPath`
- 请求属性：`Model`、`RequestedModel`、`Stream`、`MaxTokens`
- 标准化请求：`Std *StandardRequest`
- raw body：`RawBody`
- 路由结果：`ResolvedModel`、`ProviderID`、`UpstreamModel`
- 上游执行：`UpstreamURL`、`UpstreamAPIKey`、`ExecutedApiType`
- 限流/并发 lease：`RateLimitReservations`、`ConcurrencyLeases`
- 响应统计：`StatusCode`、`FinishReason`、`ResponseSizeBytes`
- 事件信息：`DecisionSteps`、`Attempts`、`RawBodyRefs`
- usage/token 信息：`InputTokens`、`OutputTokens`、`TotalTokens`、`TokenExtras`

新人需要理解：`RequestContext` 是 gateway 的“事实承载容器”。绝大多数模块只读/写其中一部分字段。

### 3.5 鉴权与准入

入口：

- `internal/ingress/server.go` 的 `authAndDispatch`
- `internal/auth/checker.go`
- `cmd/gateway/wire_auth.go`

`auth.Chain` 顺序执行多个 `AdmissionChecker`，失败即短路。

核心接口：

```go
type AdmissionChecker interface {
    Check(r *http.Request, rc *model.RequestContext) error
    Name() string
}
```

涉及能力：

- API key 提取：`internal/auth/extract_apikey.go`
- Key 校验：`internal/auth/key_validator.go`
- revoked keys：`internal/auth/revoked_keys.go`
- IP blocklist / whitelist：`internal/auth/ip_blocklist.go`、`internal/auth/ip_whitelist.go`
- key 状态 / 过期：`internal/auth/status_checker.go`、`internal/auth/expiry_checker.go`
- 模型权限：`internal/auth/model_permission.go`
- 幂等：`internal/auth/idempotency_checker.go`
- 平台 RPM/CC：`internal/auth/platform_limiter.go`
- policy resolver：`internal/auth/policy_resolver.go`
- 统一 policy gate：`internal/auth/unified_policy_gate.go`
- rate limit evaluator：`internal/auth/rate_limit_policy_evaluator.go`
- concurrency evaluator：`internal/auth/concurrency_policy_evaluator.go`
- balance gate：`internal/auth/balance_gate.go`

常见坑：

- 新 checker 不要自己解析 API key，必须用 `auth.ExtractAPIKey`。
- 并发 lease 必须释放，释放逻辑在 `dispatch.Dispatcher.ReleaseConcurrency`。
- `PlatformLimiter` 的 CC 是本地 limiter，不是 Redis limiter；错误释放会导致 `concurrency_exceeded` 污染。

### 3.6 路由规划

入口：

- `internal/dispatch/dispatch.go`
- `internal/routing/planner.go`

`Dispatcher.Dispatch` 会调用 planner 生成 `[]model.AttemptPlan`。

核心接口：

```go
type Planner interface {
    Plan(ctx context.Context, rc *model.RequestContext, catalog *model.ModelCatalog, keyPool *model.KeyPool) ([]model.AttemptPlan, error)
}
```

核心实现：

- `routing.DefaultPlanner`
- `DefaultPlanner.Plan`
- `DefaultPlanner.buildPlansForModel`
- `DefaultPlanner.resolveBinding`

输入：

- `RequestContext`
- `ModelCatalog`
- `KeyPool`
- Redis 加载的 `GatewayConfig`
- provider snapshot
- routing policy
- key cooling / scoped health / auth health / session affinity

输出：

- `model.AttemptPlan`

`AttemptPlan` 表示一次可尝试的上游请求，包括：

- logical model
- upstream model
- provider id
- base url
- upstream key
- priority / weight
- resolved api type
- resolved auth type

### 3.7 调度执行、fallback、retry、CB

入口：

- `internal/dispatch/executor.go`
- `Executor.TryPlans`

每个 plan 会经历：

```text
candidate plan
  -> recovery matrix / budget check
  -> scoped circuit breaker probe
  -> provider gate
  -> provider/key concurrency acquire
  -> upstream transport Do/Stream
  -> record attempt
  -> classify result
  -> decide fallback/retry
```

相关模块：

- provider gate：`internal/providerctl/`
- circuit breaker：`internal/runtime/scoped_cb.go`
- key auth health：`internal/runtime/auth_health.go`
- rate/concurrency：`internal/engine/`
- transport：`internal/upstream/transport.go`
- fallback decision：`internal/upstream/transport.go` 的 `UpstreamResult.ShouldFallback`

常见坑：

- streaming 请求由 transport 直接写响应，Responder 只设置状态。
- 上游 400 不一定 fallback，普通 400 通常是请求问题。
- context length exceeded 有专门 fallback 逻辑。
- circuit breaker open 会跳过计划，反映在 `rc.CBSkippedCount` 和 RequestEvent decision 中。

### 3.8 上游请求构造与发送

入口：

- `internal/upstream/transport.go`
- `HTTPTransport.buildUpstreamRequest`
- `RequestAdapter.BuildRequest`
- `RawRequestAdapter.BuildRequestRaw`

adapter 接口：

文件：`internal/upstream/adapter.go`

```go
type RequestAdapter interface {
    BuildRequest(plan model.AttemptPlan, std *model.StandardRequest) (*http.Request, error)
    Name() string
}

type ResponseAdapter interface {
    ParseResponse(body []byte) (*model.StandardResponse, error)
    ParseEvent(event []byte) (*model.StandardStreamEvent, error)
    Name() string
}
```

上游协议实现：

- Chat:
  - `internal/upstream/protocol/chat/openai.go`
  - `internal/upstream/protocol/chat/openai_responses.go`
  - `internal/upstream/protocol/chat/anthropic.go`
  - `internal/upstream/protocol/chat/gemini.go`
  - `internal/upstream/protocol/chat/zhipu.go`
  - `internal/upstream/protocol/chat/azure.go`
  - `internal/upstream/protocol/chat/doubao.go`
  - `internal/upstream/protocol/chat/cohere_v2.go`
- Embeddings:
  - `internal/upstream/protocol/embed/openai.go`
  - `internal/upstream/protocol/embed/zhipu.go`
  - `internal/upstream/protocol/embed/gemini.go`
  - `internal/upstream/protocol/embed/azure.go`
  - `internal/upstream/protocol/embed/doubao_ark.go`
- Rerank:
  - `internal/upstream/protocol/rerank/cohere_v2.go`

### 3.9 响应处理

非 streaming：

```text
UpstreamResult.Body
  -> ResponseAdapter.ParseResponse
  -> StandardResponse
  -> ResponseFormatter.FormatResponse
  -> client wire body
```

Streaming：

```text
upstream SSE frame
  -> ResponseAdapter.ParseEvent / ParseEvents
  -> StandardStreamEvent
  -> SSEConverter
  -> ResponseFormatter.FormatEvent
  -> client SSE frame
```

核心文件：

- `internal/response/responder.go`
- `internal/response/formatter.go`
- `internal/response/formatter_openai.go`
- `internal/response/formatter_anthropic.go`
- `internal/response/formatter_gemini.go`
- `internal/response/formatter_responses.go`
- `internal/response/sse_converter.go`
- `internal/response/sse_transform.go`
- `internal/upstream/sse_transport.go`

### 3.10 事件采集

请求结束统一入口：

- `internal/observe/terminal_emit.go`
- `EmitTerminalFacts`

当前代码已经收敛为 4 类目标事件：

1. `RequestEvent`
2. `UsageEvent`
3. `OpsEvent`
4. `RawBodyEvent`

`ErrorEvent` / `ProcessEvent` 已退休，内容吸收到：

- `RequestEvent.Error`
- `RequestEvent.Decision.Steps`
- `RequestEvent.Decision.Attempts`
- `OpsEvent`

## 4. 核心模块详解

### 4.1 ingress

关键文件：

- `internal/ingress/server.go`
- `internal/ingress/decoder_registry.go`
- `internal/ingress/decoder.go`
- `internal/ingress/middleware.go`

职责：

| 项 | 内容 |
|---|---|
| 输入 | HTTP 请求 |
| 输出 | `RequestContext` 或协议错误响应 |
| 依赖 | auth chain、dispatcher、decoder registry、metrics、emitter |
| 扩展点 | 新增 `InboundDecoder` 并注册到 `DefaultDecoderRegistry` |
| 常见坑 | 多 auth header、body size、model name 带 `/`、decoder 错误未带协议格式 |

重要函数：

- `Server.setupRoutes`
- `Server.handleViaDecoder`
- `Server.authAndDispatch`
- `Server.writeDecodeError`
- `Server.handleModels`

### 4.2 decoder

职责：

把不同客户端协议转换为 gateway 内部标准结构。

典型输出：

- `rc.InboundProtocol`
- `rc.ResponseContract`
- `rc.Model`
- `rc.RequestedModel`
- `rc.Stream`
- `rc.RawBody`
- `rc.Std`
- `rc.CallType`
- `rc.Hints`

常见坑：

- Decoder 只做“入口协议 shape 校验”，不要在这里做 provider 路由。
- OpenAI `max_completion_tokens` 会归一到 `MaxTokens`。
- `/v1/responses` 当前是 compatible 模式，不是完整 native passthrough。
- `RerankRequest` 当前 decoder 已有，但 dispatch 里仍有 501 guard，说明功能未完全打通。

### 4.3 RequestContext

文件：`internal/model/request_context.go`

职责：

- 串联请求全生命周期
- 承载各模块写入的事实
- 最终供响应、事件、日志、排障使用

常见坑：

- 不要在模块间隐式传散乱参数，优先写入/读取 `RequestContext`。
- 不要把敏感数据写入可外发事件。
- `AccountID` 字段仍存在于代码和事件结构中，但如果产品口径已废弃，新代码不要继续依赖它，应以 publisher 下发的 provider/key/scope attrs 为准。

### 4.4 auth

文件：

- `internal/auth/checker.go`
- `cmd/gateway/wire_auth.go`
- `internal/auth/key_validator.go`
- `internal/auth/unified_policy_gate.go`

职责：

- 凭证校验
- key metadata 加载
- key 状态/过期/权限判断
- 幂等
- 平台级 RPM/CC
- policy rate limit / concurrency
- balance gate

常见坑：

- Redis 限流在部分路径是 fail-open，平台 RPM 可配置 fail-closed。
- 幂等 replay 会直接返回缓存响应，不进入 dispatch。
- auth failure 会触发 abuse detector，但只记录 credential-invalid 类错误。

### 4.5 routing

文件：

- `internal/routing/planner.go`
- `internal/routing/policy_filter.go`
- `internal/routing/weighted_selector.go`
- `internal/routing/least_busy_selector.go`
- `internal/routing/latency_selector.go`
- `internal/routing/key_strategy_registry.go`
- `internal/routing/scoped_health_filter.go`

职责：

- 逻辑模型解析
- alias / fallback chain
- provider 候选过滤
- api_type binding
- key 选择
- 生成 attempt plans

输入：

- `RequestContext`
- `ModelCatalog`
- `KeyPool`
- `ProviderInfo`
- `RouteConfig`
- routing policy

输出：

- `[]model.AttemptPlan`

常见坑：

- 当前 Redis 路由 key 是 `gw:routes`，不是 `gw:model_routes`。
- provider 的协议能力来自 `api_types`，不是历史 `auth_type` / `code`。
- 多 api_type provider 会通过 path prefix 选择 `ResolvedApiType`。

### 4.6 dispatch / executor

文件：

- `internal/dispatch/dispatch.go`
- `internal/dispatch/executor.go`
- `internal/dispatch/finalizer.go`
- `internal/dispatch/post_process_pool.go`

职责：

- planner -> executor -> responder
- fallback/retry 主循环
- 并发 lease 释放
- post-process：TPM correction、idempotency cache、event emit

常见坑：

- `ReleaseConcurrency` 使用 background ctx，避免 request ctx cancel 后无法释放 Redis lease。
- platform scope lease 要释放到 `platformCCLimiter`。
- streaming response 已经在 upstream transport 中写回，Responder 不再转换 body。

### 4.7 upstream

文件：

- `internal/upstream/transport.go`
- `internal/upstream/sse_transport.go`
- `internal/upstream/adapter.go`
- `internal/upstream/builtin_registry.go`
- `internal/upstream/bundle_templates.go`

职责：

- 根据 `AttemptPlan` 找 adapter
- 构造上游 HTTP 请求
- 发送非流式/流式请求
- 处理超时、连接、响应大小限制
- 对 streaming 做 SSE transform

常见坑：

- Fast path 只在安全条件满足时走 raw body。
- Gemini / Cohere V2 等 response shape 特殊，不适合简单 passthrough。
- raw body capture 在 upstream request/response 处有 hook。

### 4.8 response

文件：

- `internal/response/responder.go`
- `internal/response/formatter.go`
- `internal/response/sse_converter.go`
- `internal/response/sse_transform.go`
- `internal/response/error_normalize.go`
- `internal/response/protocol_error.go`
- `internal/response/usage_extractor.go`

职责：

- 非流式响应 parse + format
- streaming SSE parse + convert + format
- usage 提取
- 错误归一化
- disclosure policy
- 响应 header 注入

常见坑：

- ResponseFormatter 的选择取决于 inbound contract，不取决于 upstream provider。
- `StandardStreamEvent` 是 streaming 中间表示。
- Anthropic `message_start.message.id` 不能为空；代码已通过 `AnthropicSSEState.MessageID` 和 formatter fallback 生成 `msg_<uuid>`。

### 4.9 observe / event

文件：

- `internal/observe/terminal_emit.go`
- `internal/observe/request_event_builder.go`
- `internal/observe/event_builders.go`
- `internal/observe/raw_body_capture.go`
- `internal/observe/kafka_emitter.go`
- `internal/observe/emitter.go`
- `internal/model/request_events.go`
- `internal/model/raw_body_event.go`

职责：

- 构造事件
- buffered emit
- Kafka emit
- raw body scrub / inline / external
- event drop / panic recovery metrics

当前事件收敛状态：

| 事件 | 定位 | 当前状态 |
|---|---|---|
| RequestEvent | 请求全量事实 / 审计 / 排障 | 主事件，始终发 |
| UsageEvent | billing / token metering | 有 token fact 才发 |
| OpsEvent | 无 request 的平台操作/状态 | 保留 |
| RawBodyEvent | 原始请求/响应数据 | 独立事件，默认关闭 |
| ErrorEvent | 失败投影 | 已退休，合入 RequestEvent.Error |
| ProcessEvent | 过程观测 | 已退休，合入 RequestEvent.Decision |
| PlatformEvent | 平台事件 | 不存在，使用 OpsEvent |

## 5. 协议适配与响应转换

### 5.1 入站协议

| 协议 | 路径 | Decoder |
|---|---|---|
| OpenAI Chat | `POST /v1/chat/completions` | `internal/ingress/decoder.go` |
| OpenAI Responses | `POST /v1/responses` | `internal/ingress/decoder_responses.go` |
| Anthropic Messages | `POST /v1/messages` | `internal/ingress/decoder_anthropic.go` |
| Anthropic Count Tokens | `POST /v1/messages/count_tokens` | `internal/ingress/decoder_anthropic_count_tokens.go` |
| Gemini | `POST /v1beta/models/...` | `internal/ingress/decoder_gemini.go` |
| Zhipu Chat | `POST /api/paas/v4/chat/completions` | `internal/ingress/decoder_registry.go` |
| Zhipu Coding | `POST /api/coding/paas/v4/chat/completions` | `internal/ingress/decoder_registry.go` |
| Embeddings | `POST /v1/embeddings` | `internal/ingress/decoder_embedding.go` |
| Zhipu Embeddings | `POST /api/paas/v4/embeddings` | `internal/ingress/decoder_embedding.go` |
| Rerank | `POST /v1/rerank` | `internal/ingress/decoder_rerank.go` |

### 5.2 上游协议 adapter

| 上游协议 | 文件 |
|---|---|
| OpenAI chat | `internal/upstream/protocol/chat/openai.go` |
| OpenAI responses | `internal/upstream/protocol/chat/openai_responses.go` |
| Anthropic | `internal/upstream/protocol/chat/anthropic.go` |
| Gemini | `internal/upstream/protocol/chat/gemini.go` |
| Zhipu | `internal/upstream/protocol/chat/zhipu.go` |
| Azure OpenAI | `internal/upstream/protocol/chat/azure.go` |
| Doubao | `internal/upstream/protocol/chat/doubao.go` |
| Cohere V2 | `internal/upstream/protocol/chat/cohere_v2.go` |
| Embedding OpenAI | `internal/upstream/protocol/embed/openai.go` |
| Embedding Zhipu | `internal/upstream/protocol/embed/zhipu.go` |
| Rerank Cohere | `internal/upstream/protocol/rerank/cohere_v2.go` |

### 5.3 标准中间模型

核心类型：

- `model.StandardRequest`
- `model.StandardResponse`
- `model.StandardStreamEvent`
- `model.AttemptPlan`
- `model.UpstreamResult`

设计原则：

```text
client wire shape
  -> decoder
  -> StandardRequest
  -> upstream adapter
  -> provider wire shape
  -> response adapter
  -> StandardResponse / StandardStreamEvent
  -> formatter
  -> client wire shape
```

### 5.4 SSEConverter

文件：`internal/response/sse_converter.go`

职责：

- 读取上游 SSE parser 的 `StandardStreamEvent`
- 维护 stream state
- 对 Anthropic 输出补齐：
  - `message_start`
  - `content_block_start`
  - `content_block_delta`
  - `content_block_stop`
  - `message_delta`
  - `message_stop`
- 对 Responses 输出维护 item/content/tool/reasoning lifecycle
- 注入 final usage / done

重点字段：

- `SSEState.SawUsage`
- `SSEState.SawDone`
- `SSEState.LastID`
- `SSEState.OutputText`
- `AnthropicSSEState.MessageID`
- `ResponsesSSEState.MessageItemID`
- `ResponsesSSEState.TextBuf`

真实 bug 示例：

- OpenAI-compatible upstream stream chunk 可能没有 `id`
- Anthropic `message_start.message.id` 是 SDK/Claude Code 强依赖字段
- 当前代码通过 `AnthropicSSEState.MessageID` 保证：
  - 上游有 id：保留
  - 上游无 id：生成 `msg_<uuid>`
- 相关文件：
  - `internal/response/sse_converter.go`
  - `internal/response/formatter_anthropic.go`
  - `internal/response/sse_converter_test.go`
  - `internal/response/formatter_test.go`

## 6. 配置、路由与模型选择

### 6.1 Redis 配置 key

文件：`internal/configsync/redis_keys.go`

| Redis Key | 类型 | 作用 |
|---|---|---|
| `gw:keymeta` | Hash | 客户端 API key 元信息 |
| `gw:model_catalog` | Hash | 模型元信息：capabilities/context/max_output/owned_by |
| `gw:routes` | Hash | 模型路由配置 |
| `gw:providers` | Hash | provider 配置 |
| `gw:keypool:{provider_id}` | Hash | provider 的上游 key 列表 |
| `gw:keypool_meta` | Hash | keypool 策略等池级元数据 |
| `gw:platform:config` | String | 平台全局配置 |
| `gw:revoked_keys` | Set | revoked key hash |
| `gw:ip_blocklist` | Set | IP/CIDR blocklist |
| `gw:config:update` | Pub/Sub | 常规配置变更 |
| `gw:security:update` | Pub/Sub | 安全配置变更 |

注意：

- 当前代码中路由 key 是 `gw:routes`。
- provider 协议字段是 `api_types []string`。
- 旧 `api_type` 单字段有兼容 shim，但新配置应写 `api_types`。

### 6.2 关键配置结构

文件：`internal/configsync/types.go`

- `ModelCatalogEntry`
  - `model_id`
  - `capabilities`
  - `context_window`
  - `max_output`
  - `owned_by`

- `RouteConfig`
  - `model_id`
  - `alias_target`
  - `providers`
  - `fallback_model`
  - `provider_strategy`
  - `default_policy`

- `RouteEntry`
  - `provider_id`
  - `upstream_model`
  - `priority`
  - `weight`
  - `status`
  - `api_version`
  - `anthropic_beta`
  - `compliance`

- `ProviderInfo`
  - `id`
  - `api_types`
  - `base_url`
  - `status`
  - `key_strategy`

### 6.3 配置热更新

文件：

- `internal/configsync/publisher.go`
- `internal/runtime/config_subscriber.go`
- `cmd/gateway/main.go`

流程：

```text
publisher writes Redis
  -> INCR revision
  -> PUBLISH gw:config:update / gw:security:update
  -> gateway ConfigSubscriber receives
  -> reload affected domain
  -> swap in-memory catalog/keypool/provider snapshot
  -> recheck readiness
```

常见坑：

- publisher 写 Redis 后必须发布 Pub/Sub 或触发 full reload。
- config subscriber 有 panic restart/backoff 逻辑，但不要依赖它吞掉配置错误。
- rolling upgrade 期间 schema_version / legacy shim 很重要。

### 6.4 模型选择

核心文件：`internal/routing/planner.go`

基本流程：

```text
requested model
  -> validate bare model
  -> alias resolution
  -> route lookup
  -> route policy merge
  -> provider candidate filter
  -> api_type binding
  -> key selection
  -> fallback model expansion
  -> attempt plans
```

常见坑：

- gateway 入口拒绝 `vendor/model` 这种带 `/` 的模型名。
- `max_output` 当前主要来自 `model_catalog`，但是否裁剪请求参数要看具体代码路径；新人不要假设“配置了 max_output 就一定会自动裁剪所有协议”。
- fallback 既可能是同模型换 key/provider，也可能是跨模型降级；代码里通过 `RerouteCount` 与 `FallbackCount` 区分。

## 7. 鉴权、安全与调试

### 7.1 API Key 提取

文件：`internal/auth/extract_apikey.go`

支持顺序：

1. `Authorization: Bearer <token>`
2. `x-api-key`
3. `x-goog-api-key`
4. `?key=`

多 header 拒绝：

- `internal/ingress/middleware.go`
- `RejectMultipleAuthHeaders`

常见错误：

```json
{
  "error": {
    "message": "Multiple authorization headers are not allowed ...",
    "type": "invalid_request_error",
    "code": "multiple_authorization_headers"
  }
}
```

排查：

- 浏览器 / 代理 / UI 是否同时带了 `Authorization` 和 `x-api-key`
- admindebug 是否走了业务 auth middleware
- 请求是否经过本地代理注入 header

### 7.2 KeyMeta 与权限

相关文件：

- `internal/auth/key_validator.go`
- `internal/auth/keymeta_store_redis.go`
- `internal/auth/model_permission.go`
- `internal/auth/revoked_keys.go`

关键数据：

- `gw:keymeta`
- `gw:revoked_keys`
- `gw:ip_blocklist`

### 7.3 admindebug

文件：

- `internal/admindebug/`
- `cmd/gateway/main.go` 的 `registerAdminRoutes`

功能包括：

- Redis inspect
- provider / model / keypool 查看
- routing resolve
- circuit breaker 查看
- emit recorder 查看
- ops/debug UI

风险：

- admindebug 是强运维面，必须由 `GATEWAY_ADMIN_SECRET` 和 LB/WAF 控制。
- 不应走业务 API key 鉴权。
- Redis inspect 返回内容需要注意敏感字段脱敏。

## 8. 事件系统与 RawBodyEvent

### 8.1 当前事件模型

当前代码已经完成事件收敛，目标事件是：

```text
RequestEvent
UsageEvent
OpsEvent
RawBodyEvent
```

文件：

- `internal/observe/emitter.go`
- `internal/observe/terminal_emit.go`
- `internal/model/request_events.go`
- `internal/model/raw_body_event.go`

### 8.2 RequestEvent

定位：

- 请求生命周期的完整事实
- 排障主入口
- 失败、过程、attempt、decision 都在这里

关键字段：

- `Base`
- `Request`
- `Usage`
- `Error`
- `Decision`
- `Alerts`
- `Audit`
- `Trace`
- `RawBodyRefs`

注意：

- token 数量不在 `RequestEventUsage`，在 `UsageEvent`。
- `ErrorEvent` 内容合入 `RequestEvent.Error`。
- `ProcessEvent` 内容合入 `RequestEvent.Decision.Steps` / `Attempts`。

### 8.3 UsageEvent

定位：

- billing / metering
- token 消耗事实

触发条件：

文件：`internal/observe/terminal_emit.go`

`hasUsageFact(rc)` 为 true 才发。

也就是说：

- 前置拒绝通常不发 UsageEvent
- SSE 中途失败但有 token fact 仍会发 UsageEvent

### 8.4 OpsEvent

定位：

- 无 request 主体的平台操作或平台状态
- 不要把 request 失败塞进 OpsEvent

当前 operation allow-list 在：

- `internal/model/request_events.go`

包括：

- `kill_switch_change`
- `operation_mode_change`
- `kms_decrypt_failed`
- `provider_keypool_degraded`
- `upstream_key_auth_degraded`
- `upstream_key_recovered`

### 8.5 RawBodyEvent

定位：

- 原始请求/响应数据采集
- 可能很大，独立 topic、独立发送/存储策略

文件：

- `internal/model/raw_body_event.go`
- `internal/observe/raw_body_capture.go`
- `internal/observe/raw_body_store.go`
- `internal/observe/raw_body_store_s3.go`

采集点：

- client request
- upstream request
- upstream response
- client response
- SSE frame / terminal

存储策略：

- 小于等于 256 KiB：inline base64
- 大于 256 KiB：external，通过 `PendingPayload` 异步上传
- 最大 external cap：10 MiB
- 内置 scrub 规则会清理 bearer/api_key/token 等敏感内容

常见坑：

- RawBody 默认应关闭，因为含用户内容。
- raw body topic 不存在时 Kafka 写失败，会进入 outbox；重试耗尽后 dead_letter。
- external upload 不在请求 goroutine 内做，而是在 buffered emitter drain worker 里做。

## 9. 可靠性机制

### 9.1 Timeout

位置：

- ingress timeout：`internal/ingress/server.go`
- upstream transport timeout：`internal/upstream/transport.go`
- executor attempt timeout：`internal/dispatch/executor.go`

类型：

- request deadline
- stream timeout
- first token timeout
- per-attempt timeout
- total wall time retry budget

### 9.2 Rate Limit

位置：

- `internal/engine/rate_limiter.go`
- `internal/auth/rate_limit_policy_evaluator.go`
- `internal/auth/tpm_checker.go`
- `internal/response/tpm_corrector.go`

特点：

- Redis fixed window
- TPM admission 先估算，响应后用 actual token 做 correction
- Redis 错误部分路径 fail-open

### 9.3 Concurrency Limit

位置：

- `internal/engine/concurrency_limiter.go`
- `internal/engine/lease_concurrency.go`
- `internal/auth/concurrency_policy_evaluator.go`
- `internal/auth/platform_limiter.go`
- `internal/dispatch/dispatch.go`

重点：

- request auth 阶段可能获取 lease
- dispatch 结束或失败必须释放
- platform CC 是本地 limiter，不能用 Redis lease 释放路径

### 9.4 Fallback / Retry

位置：

- `internal/routing/planner.go`
- `internal/dispatch/executor.go`
- `internal/upstream/transport.go`

区分：

- reroute：同逻辑模型换 provider/key
- fallback：跨逻辑模型降级

观测字段：

- `RerouteCount`
- `RerouteChain`
- `FallbackCount`
- `FallbackChain`
- `PlansExhausted`
- `MatrixSkippedCount`
- `CBSkippedCount`

### 9.5 Circuit Breaker

位置：

- `internal/runtime/scoped_cb.go`
- `internal/runtime/cb_tracker.go`
- `internal/routing/scoped_health_filter.go`
- `internal/observe/scoped_cb_metrics.go`

作用：

- 按 provider/baseURL/model/key 等 scope 熔断
- open 时 planner/executor 跳过
- half-open 时需要 probe lease
- 结果写入 metrics / event decision

### 9.6 Outbox

位置：

- `internal/outbox/writer.go`
- `internal/outbox/worker.go`
- `internal/observe/kafka_emitter.go`
- `internal/observe/kafka_replayer.go`

流程：

```text
Kafka write fail
  -> KafkaEmitter.escalate
  -> PGWriter.Insert gw_event_outbox
  -> Worker claim pending rows
  -> KafkaReplayer.Replay
  -> success: delivered
  -> max attempts exhausted: dead_letter
```

事件 kind：

- `request`
- `usage`
- `ops`
- `raw_body`

注意：

- `error` / `process` kind 已退休；遗留 outbox rows 可能 replay 失败进入 dead_letter。

## 10. 测试体系

### 10.1 单元测试

常用：

```bash
go test ./internal/response -count=1
go test ./internal/ingress -count=1
go test ./internal/routing -count=1
go test ./internal/dispatch -count=1
go test ./internal/auth -count=1
```

价值：

- 快速验证模块逻辑
- 适合 decoder / formatter / planner / limiter / event builder

### 10.2 internal/e2e

目录：

- `internal/e2e/`

重点文件：

- `internal/e2e/compat_matrix_test.go`
- `internal/e2e/endpoint_contract_matrix_test.go`
- `internal/e2e/cross_protocol_e2e_test.go`
- `internal/e2e/fallback_e2e_test.go`
- `internal/e2e/circuit_breaker_e2e_test.go`
- `internal/e2e/rate_limit_e2e_test.go`
- `internal/e2e/responses_e2e_test.go`
- `internal/e2e/anthropic_e2e_test.go`
- `internal/e2e/gemini_e2e_test.go`
- `internal/e2e/embeddings_e2e_test.go`
- `internal/e2e/count_tokens_rerank_e2e_test.go`

协议兼容基线：

```bash
go test ./internal/e2e/... -run "TestE2E_(CompatibilityMatrix|EndpointContractMatrix)" -race -count=1
```

### 10.3 mockllm

文件：

- `cmd/mockllm/main.go`

作用：

- 模拟上游 provider
- 构造错误、延迟、stream、tool、usage 等场景
- 支撑 e2e 和 sdk-compat 黑盒验证

### 10.4 sdk-compat

仓库：

- `D:\github\tokenplatform-sdk-compat`

价值：

- 真实 SDK / CLI / Agent 框架黑盒验证
- 能发现 Go e2e 不容易发现的 SDK 严格字段问题
- 例如 Claude Code 对 Anthropic `message.id` 的强依赖

建议分层：

- smoke：主链路
- release：发布前兼容验收
- nightly：全生态长尾

## 11. 如何扩展

### 11.1 新增一个入口协议

要改：

1. 新增 decoder 文件：
   - `internal/ingress/decoder_xxx.go`
2. 实现：
   - `InboundDecoder`
   - Decode 函数
3. 注册：
   - `internal/ingress/decoder_registry.go`
4. 增加 response contract：
   - `internal/model`
5. 增加 formatter：
   - `internal/response/formatter_xxx.go`
6. 增加测试：
   - `internal/ingress/decoder_xxx_test.go`
   - `internal/e2e/xxx_e2e_test.go`
   - sdk-compat 黑盒测试

常见坑：

- decoder 不要直接耦合 provider。
- 必须设置 `InboundProtocol` 和 `ResponseContract`。
- 错误响应要符合入口协议格式。

### 11.2 新增一个上游 provider

如果是 OpenAI-compatible：

1. publisher 写 provider `api_types:["openai"]`
2. 配置 `gw:providers`
3. 配置 `gw:keypool:{provider_id}`
4. 配置 `gw:routes`
5. 通常不需要新增 adapter

如果是新 wire protocol：

1. 新增 adapter：
   - `internal/upstream/protocol/chat/xxx.go`
2. 实现：
   - `BuildRequest`
   - `ParseResponse`
   - `ParseEvent`
3. 注册 bundle：
   - `internal/upstream/bundle_templates.go`
   - `internal/upstream/builtin_registry.go`
4. 注册 provider profile：
   - `internal/providerprofile/`
5. 补 formatter 或复用现有 formatter
6. 补测试：
   - adapter 单测
   - e2e
   - sdk-compat

### 11.3 新增模型能力字段

要改：

- publisher 数据模型
- `internal/configsync/types.go`
- `model.ModelCatalog`
- `routing.policy_filter`
- `/v1/models` 输出：`internal/ingress/server.go`
- event 字段，如需要
- admindebug 展示
- sdk-compat 测试

常见坑：

- 字段写入 Redis 不代表 gateway 已使用。
- 要明确字段是“展示字段”“路由过滤字段”还是“请求改写字段”。

### 11.4 新增事件字段

要改：

- `internal/model/request_events.go`
- `internal/observe/request_event_builder.go`
- 对应单测：
  - `internal/observe/request_event_builder_test.go`
  - `internal/observe/schema_contract_test.go`
- 下游 Kafka schema / consumer 文档

规则：

- token 消耗字段放 UsageEvent。
- request lifecycle / 错误 / attempts 放 RequestEvent。
- 无 request 的平台状态放 OpsEvent。
- 原始 payload 放 RawBodyEvent。

### 11.5 新增测试

Go 内部测试：

- decoder：`internal/ingress/*_test.go`
- adapter：`internal/upstream/protocol/*/*_test.go`
- formatter：`internal/response/*_test.go`
- e2e：`internal/e2e/*_test.go`

黑盒测试：

- sdk-compat 对应协议目录
- mockllm 场景
- smoke/release/nightly 分层

## 12. 常见问题排查

### 12.1 401 / 403 鉴权失败

看：

- `internal/auth/key_validator.go`
- `internal/auth/status_checker.go`
- `internal/auth/revoked_keys.go`
- `internal/auth/model_permission.go`
- Redis `gw:keymeta`
- Redis `gw:revoked_keys`

排查：

```bash
redis-cli HGET gw:keymeta <key_hash>
redis-cli SMEMBERS gw:revoked_keys
```

### 12.2 multiple authorization headers

表现：

```json
code = "multiple_authorization_headers"
```

看：

- `internal/ingress/middleware.go`
- `internal/auth/extract_apikey.go`

修：

- 客户端只保留一个：
  - `Authorization`
  - `x-api-key`
  - `x-goog-api-key`

### 12.3 model not found

看：

- `internal/model/model_name_validate.go`
- `internal/routing/planner.go`
- Redis `gw:model_catalog`
- Redis `gw:routes`

常见原因：

- 客户端传 `vendor/model`
- `gw:routes` 没有该 model
- route providers 全部 disabled
- provider keypool 为空

### 12.4 400 upstream invalid max_tokens

看：

- `internal/ingress/decoder.go`
- `internal/routing/planner_max_tokens_test.go`
- `internal/configsync/types.go` 的 `MaxOutput`
- 对应上游 adapter

判断：

- 如果 `model_catalog.max_output=256000`，客户端传 `max_tokens=262144`，但网关没有裁剪，则上游 400 是符合预期暴露。
- 如果产品要求网关自动裁剪，需要明确在哪层实现：decoder、routing policy、adapter build request，不能只配置 `max_output`。

### 12.5 429 rate limit / concurrency exceeded

看：

- `internal/auth/platform_limiter.go`
- `internal/auth/rate_limit_policy_evaluator.go`
- `internal/auth/concurrency_policy_evaluator.go`
- `internal/engine/lease_concurrency.go`
- `internal/dispatch/dispatch.go` 的 release

重点：

- 确认 lease 是否释放
- 确认平台 limiter 和 Redis limiter 是否混淆
- 看 RequestEvent.Decision 和 Alerts

### 12.6 502 API_ERROR

看：

- `internal/upstream/transport.go`
- `internal/response/error_normalize.go`
- `internal/response/responder.go`
- RequestEvent.Error.UpstreamBody
- RequestEvent.Decision.Attempts

常见原因：

- 上游 5xx
- 网络超时
- provider base_url 错
- key 无效
- 响应 body 空
- response adapter parse 失败

### 12.7 SSE 客户端解析失败

看：

- `internal/upstream/sse_transport.go`
- `internal/response/sse_converter.go`
- `internal/response/sse_transform.go`
- 对应 formatter

典型问题：

- usage-only chunk shape 不符合 SDK
- Anthropic 缺 `message_start`
- Anthropic `message.id` 为空
- Responses 缺 item/content lifecycle
- done/message_stop 重复或缺失

### 12.8 RawBodyEvent 进 dead_letter

看：

- `internal/observe/kafka_emitter.go`
- `internal/outbox/worker.go`
- Kafka topic 是否存在
- outbox last_error

典型错误：

```text
Unknown Topic Or Partition
```

修：

- 创建 raw body topic
- 或默认关闭 raw body capture
- 或确保 outbox replay topic 映射正确

### 12.9 publisher 改配置后 gateway 不生效

看：

- Redis key 是否写入
- revision 是否 INCR
- Pub/Sub 是否发布
- `internal/runtime/config_subscriber.go`
- readiness recheck 是否触发

排查：

```bash
redis-cli HGETALL gw:providers
redis-cli HGETALL gw:routes
redis-cli HGETALL gw:model_catalog
redis-cli GET gw:platform:config
redis-cli GET gw:config:rev:topology
```

### 12.10 mockllm 和 gateway 版本不一致

表现：

- 源码已有修复，但本地黑盒仍失败
- mockllm stream shape 与源码不一致
- gateway binary 不是最新

排查：

```bash
ps -ef | grep gateway
ps -ef | grep mockllm
```

## 13. 新人阅读代码路线

推荐顺序：

1. `cmd/gateway/main.go`
   - 先理解进程怎么启动、依赖怎么装配。

2. `internal/ingress/server.go`
   - 理解 HTTP 路由、中间件、authAndDispatch。

3. `internal/ingress/decoder_registry.go`
   - 理解支持哪些入口协议。

4. `internal/model/request_context.go`
   - 理解请求生命周期共享状态。

5. `internal/auth/checker.go` 和 `cmd/gateway/wire_auth.go`
   - 理解鉴权链和准入逻辑。

6. `internal/routing/planner.go`
   - 理解模型、provider、key 如何被选中。

7. `internal/dispatch/dispatch.go`
   - 理解 planner/executor/responder 如何串起来。

8. `internal/dispatch/executor.go`
   - 理解 fallback、retry、gate、CB、attempt。

9. `internal/upstream/adapter.go` 和 `internal/upstream/transport.go`
   - 理解 provider 请求怎么发。

10. `internal/upstream/protocol/chat/openai.go`
    - 从最熟悉的 OpenAI adapter 开始看。

11. `internal/response/responder.go`
    - 理解非流式响应转换。

12. `internal/response/sse_converter.go`
    - 理解 streaming 转换，这是最容易出 SDK 兼容 bug 的地方。

13. `internal/observe/terminal_emit.go`
    - 理解事件最终在哪里发。

14. `internal/outbox/worker.go`
    - 理解 Kafka 失败后的可靠性补偿。

15. `internal/e2e/compat_matrix_test.go`
    - 理解对外协议承诺如何被测试绑定。

## 14. 关键文件索引表

| 模块 | 关键文件 | 职责 | 新人阅读建议 |
|---|---|---|---|
| 启动 | `cmd/gateway/main.go` | 进程启动、依赖装配、worker 启动 | 第一优先级 |
| HTTP Server | `internal/ingress/server.go` | 路由、中间件、authAndDispatch | 必看 |
| Decoder Registry | `internal/ingress/decoder_registry.go` | 注册入口协议 | 必看 |
| OpenAI Decoder | `internal/ingress/decoder.go` | OpenAI Chat 请求解码 | 从这里理解标准化 |
| Anthropic Decoder | `internal/ingress/decoder_anthropic.go` | Anthropic Messages 解码 | 看跨协议 |
| Responses Decoder | `internal/ingress/decoder_responses.go` | `/v1/responses` 解码 | 看 Codex 兼容 |
| Gemini Decoder | `internal/ingress/decoder_gemini.go` | Gemini native 解码 | 看非 OpenAI 协议 |
| RequestContext | `internal/model/request_context.go` | 请求生命周期事实容器 | 必看 |
| Auth Chain | `internal/auth/checker.go` | 准入链抽象 | 必看 |
| Auth Wiring | `cmd/gateway/wire_auth.go` | checker 注册顺序 | 排查鉴权时看 |
| API Key | `internal/auth/extract_apikey.go` | key 提取规则 | 排查 401/多 header |
| Policy Gate | `internal/auth/unified_policy_gate.go` | rate/concurrency policy | 排查 429 |
| Routing Planner | `internal/routing/planner.go` | 模型/provider/key 路由 | 必看 |
| Config Types | `internal/configsync/types.go` | Redis 配置结构 | 理解 publisher 数据 |
| Redis Keys | `internal/configsync/redis_keys.go` | Redis key 规范 | 排查配置 |
| Config Subscriber | `internal/runtime/config_subscriber.go` | 配置热更新 | 排查不生效 |
| Dispatcher | `internal/dispatch/dispatch.go` | 主链路编排 | 必看 |
| Executor | `internal/dispatch/executor.go` | fallback/retry/CB/attempt | 深入必看 |
| Transport | `internal/upstream/transport.go` | 上游 HTTP 请求 | 排查 502 |
| Adapter Interface | `internal/upstream/adapter.go` | provider adapter 抽象 | 新增 provider 必看 |
| Builtin Adapter | `internal/upstream/builtin_registry.go` | 内置 bundle 注册 | 新增协议看 |
| OpenAI Adapter | `internal/upstream/protocol/chat/openai.go` | OpenAI 上游协议 | adapter 入门 |
| Anthropic Adapter | `internal/upstream/protocol/chat/anthropic.go` | Anthropic 上游协议 | 跨协议重点 |
| Gemini Adapter | `internal/upstream/protocol/chat/gemini.go` | Gemini 上游协议 | 非 OpenAI 重点 |
| Formatter Interface | `internal/response/formatter.go` | 响应 formatter 抽象 | 必看 |
| Responder | `internal/response/responder.go` | 响应 parse/format/write | 必看 |
| SSEConverter | `internal/response/sse_converter.go` | streaming 协议转换 | SDK 兼容核心 |
| OpenAI Formatter | `internal/response/formatter_openai.go` | OpenAI 响应输出 | 常看 |
| Anthropic Formatter | `internal/response/formatter_anthropic.go` | Anthropic 响应输出 | Claude Code 重点 |
| Responses Formatter | `internal/response/formatter_responses.go` | Responses API 输出 | Codex 重点 |
| Error Normalize | `internal/response/error_normalize.go` | 上游错误归一 | 排查 API_ERROR |
| Usage Extractor | `internal/response/usage_extractor.go` | usage/token 提取 | billing 排查 |
| Event Emitter | `internal/observe/emitter.go` | 事件发送接口和 buffer | 事件系统入口 |
| Terminal Emit | `internal/observe/terminal_emit.go` | 请求结束统一发事件 | 必看 |
| RequestEvent | `internal/model/request_events.go` | 请求事件 schema | 排障主事件 |
| RawBodyEvent | `internal/model/raw_body_event.go` | raw body schema | raw body 开发 |
| Raw Capture | `internal/observe/raw_body_capture.go` | raw body 构建/scrub | raw body 排查 |
| Kafka Emitter | `internal/observe/kafka_emitter.go` | Kafka 发送和 outbox fallback | 事件可靠性 |
| Outbox Writer | `internal/outbox/writer.go` | Kafka 失败写 PG | 事件可靠性 |
| Outbox Worker | `internal/outbox/worker.go` | PG pending replay Kafka | 事件可靠性 |
| Scoped CB | `internal/runtime/scoped_cb.go` | 熔断状态机 | fallback/可靠性 |
| Provider Gate | `internal/providerctl/` | provider 侧限流/准入 | provider 保护 |
| E2E Matrix | `internal/e2e/compat_matrix_test.go` | 协议兼容承诺 | 发布前验证 |
| Endpoint Matrix | `internal/e2e/endpoint_contract_matrix_test.go` | endpoint 契约 | 发布前验证 |

## 当前实现中的风险和历史遗留

- `Rerank`：decoder 已接入，但 `internal/ingress/server.go` 中仍有 `rerank_dispatch_unwired` 501 guard，说明上游 dispatch 未完全落地。
- `AccountID`：代码结构中仍存在 `AccountID` 字段；如果业务口径已废弃，新功能不要继续依赖，应逐步清理或仅作为 legacy diagnostic。
- `api_type`：旧单字段仍有兼容 shim，新 publisher 应写 `api_types`。
- `gw:routes`：当前路由 key 是 `gw:routes`，不是部分旧文档里的 `gw:model_routes`。
- `RawBodyEvent`：能力已具备，但默认应关闭；Kafka topic / external store / scrub / outbox 都要配套验证后才能生产开启。
- `EventEmitter`：当前接口已收敛为 Usage/Ops，Request/RawBody 通过扩展接口发送；如果写新 emitter，必须同时实现 `RequestEventEmitter` / `RawBodyEventEmitter`，否则事件会被静默跳过。
- `Responses`：compatible 能力较多，但 native passthrough 仍是保留模式；新增 Responses 行为要特别测 Codex/openai-python streaming lifecycle。
- `max_output`：配置中存在，但是否对所有协议做 max_tokens 自动裁剪需要逐路径确认；不要把 catalog 字段等同于强校验能力。

这份文档的阅读重点是：先抓主链路，再看协议转换，最后看事件和可靠性。新人如果能把 `RequestContext`、`Planner -> Executor -> Transport -> Responder`、`TerminalFacts` 三条线串起来，就可以开始做小型功能改造和问题定位。
