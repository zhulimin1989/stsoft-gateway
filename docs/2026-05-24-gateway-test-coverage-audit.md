# Gateway 测试覆盖有效性审计

日期：2026-05-24

审计目标：判断当前 `tokenplatform-gateway` 测试是否真实有效覆盖协议兼容、协议转发适配、响应适配、SSE、错误归一化、fallback/degrade、retry、circuit breaker、rate/concurrency limit、provider/key 负载均衡、Redis 配置热更新、Kafka/outbox/event、sdk/cli/agent 真实客户端兼容。

> 结论重点：不是证明“有测试”，而是判断测试是否能真实发现协议兼容、转发适配、响应适配、熔断、降级、重试、负载均衡中的问题。

## 1. 总体结论

- 当前 Go 仓库对“协议主链路 + 响应转换 + 基础可靠性”覆盖已经比较多，尤其是 `internal/e2e`、`internal/response`、`internal/dispatch`、`internal/routing`、`internal/runtime`。
- 但还不能说“所有对外兼容性都被真实客户端证明”。真实 SDK / CLI / Agent 消费能力主要依赖外部仓库 `D:\github\tokenplatform-gateway-conformance`，当前 gateway 仓库自身无法证明这一点。
- 当前最大风险不是“完全没测”，而是几个方向存在假覆盖或半覆盖：
  - Go E2E 验了 HTTP JSON，但不等于真实 OpenAI / Anthropic / Gemini SDK 都能消费。
  - selector / routing 单测验了权重逻辑，但缺少 public HTTP 层的统计型多 provider / 多 key 分布验证。
  - CB / fallback / retry 有单测和部分 E2E，但缺少完整“公开入口 -> 多次失败 -> CB open -> skip -> fallback -> recovery -> Redis/lease/event 校验”的闭环。
  - Kafka/outbox/event 有不少单元测试，但真实 Kafka topic 缺失、outbox replay、dead letter、raw_body 大对象路径的生产级集成闭环还不够。

## 2. 测试体系地图

### 2.1 协议 / endpoint E2E

- `internal/e2e/chat_e2e_test.go`
- `internal/e2e/anthropic_e2e_test.go`
- `internal/e2e/gemini_e2e_test.go`
- `internal/e2e/zhipu_e2e_test.go`
- `internal/e2e/responses_e2e_test.go`
- `internal/e2e/embeddings_e2e_test.go`
- `internal/e2e/count_tokens_rerank_e2e_test.go`
- `internal/e2e/cross_protocol_e2e_test.go`
- `internal/e2e/compat_matrix_test.go`
- `internal/e2e/endpoint_contract_matrix_test.go`

### 2.2 响应 / SSE / formatter

- `internal/response/formatter_test.go`
- `internal/response/formatter_responses_test.go`
- `internal/response/sse_converter_test.go`
- `internal/response/sse_transform_test.go`
- `internal/response/sse_transform_responses_test.go`
- `internal/response/error_normalize_test.go`
- `internal/response/protocol_error_test.go`
- `internal/response/usage_extractor_test.go`

### 2.3 fallback / retry / dispatch

- `internal/e2e/fallback_e2e_test.go`
- `internal/dispatch/dispatch_test.go`
- `internal/dispatch/executor_test.go`
- `internal/dispatch/executor_matrix_test.go`
- `internal/dispatch/executor_cb_rc_test.go`

### 2.4 circuit breaker

- `internal/e2e/circuit_breaker_e2e_test.go`
- `internal/runtime/cb_tracker_test.go`
- `internal/runtime/scoped_cb_classify_test.go`
- `internal/dispatch/dispatch_cb_skip_test.go`

### 2.5 rate limit / concurrency

- `internal/e2e/rate_limit_e2e_test.go`
- `internal/engine/rate_limiter_test.go`
- `internal/ingress/server_stream_semaphore_test.go`
- `internal/runtime/keypool_state_test.go`

### 2.6 routing / selector / load balance

- `internal/routing/*_test.go`
- `internal/e2e/multi_binding_e2e_test.go`

### 2.7 Redis config / hot update

- `internal/configsync/*`
- `internal/runtime/config_subscriber*`
- `internal/distributed/*`
- `internal/e2e/readiness_test.go`

### 2.8 event / RawBody / outbox / Kafka

- `internal/observe/*_test.go`
- `internal/outbox/*_test.go`
- `internal/response/raw_body_capture_test.go`
- `internal/observe/raw_body_capture_test.go`
- `internal/observe/kafka_emitter_test.go`

## 3. 逐项能力审计总表

| 能力 | 实现代码 | 已有测试 | 覆盖有效性 | 主要判断 |
|---|---|---|---|---|
| 协议兼容 | `internal/ingress/decoder_*.go`, `internal/model/standard.go`, `internal/upstream/protocol/*` | `internal/e2e/chat_e2e_test.go`, `anthropic_e2e_test.go`, `gemini_e2e_test.go`, `zhipu_e2e_test.go`, `responses_e2e_test.go`, `compat_matrix_test.go` | 中-强 | Go E2E 覆盖较多，但真实 SDK 消费不在本仓库证明 |
| 协议转发适配 | `internal/upstream/protocol/chat/*.go`, `internal/upstream/transport.go`, `internal/dispatch/*` | `cross_protocol_e2e_test.go`, `multi_binding_e2e_test.go`, `tool_history_e2e_test.go` | 中 | OpenAI/Anthropic/Gemini/Zhipu 主链路较强，长尾 provider 参数深度不足 |
| 响应适配 | `internal/response/formatter*.go`, `internal/response/responder.go` | `formatter_test.go`, `formatter_responses_test.go`, `protocol_error_test.go` | 强 | formatter 单测细，已覆盖 ID、usage、tool、finish_reason 等关键字段 |
| streaming SSE | `internal/upstream/sse_transport.go`, `internal/response/sse_converter.go`, `internal/response/sse_transform*.go` | `streaming_e2e_test.go`, `stream_truncation_e2e_test.go`, `sse_converter_test.go`, `sse_transform_test.go` | 中-强 | SSE 转换较强，但真实 SDK stream 消费、跨协议严格 chunk 顺序仍需加强 |
| 错误响应归一化 | `internal/response/error_normalize.go`, `internal/response/protocol_error.go`, `internal/ingress/server.go` | `protocol_error_e2e_test.go`, `error_normalize_test.go`, `disclosure_error_e2e_test.go` | 中-强 | envelope 有验证，但 SDK error object 解析仍需 gateway-conformance 补 |
| fallback / degrade | `internal/dispatch/executor.go`, `internal/dispatch/dispatch.go`, `internal/routing/*` | `fallback_e2e_test.go`, `dispatch_test.go`, `executor_test.go` | 中-强 | happy path 和 policy 覆盖较好，stream 已写出后的失败不 fallback 需更强 E2E |
| retry | `internal/dispatch/executor.go`, `internal/dispatch/dispatch.go` | `dispatch_test.go`, `executor_test.go`, `executor_matrix_test.go` | 中 | 单测较强，public HTTP 多 attempt + event + lease 清理闭环不足 |
| circuit breaker | `internal/runtime/scoped_cb.go`, `internal/runtime/cb_tracker.go`, `internal/dispatch/dispatch_cb_skip_test.go` | `circuit_breaker_e2e_test.go`, `cb_tracker_test.go`, `scoped_cb_classify_test.go` | 中 | runtime 单测强，完整 HTTP CB 生命周期弱一些 |
| rate/concurrency limit | `internal/engine/rate_limiter.go`, `internal/ingress/server.go`, `internal/runtime/keypool_state.go` | `rate_limit_e2e_test.go`, `rate_limiter_test.go`, `server_stream_semaphore_test.go` | 中 | 基础 E2E 有，Redis 状态和异常释放校验分散 |
| provider/key 负载均衡 | `internal/routing/selector*.go`, `internal/routing/planner.go`, `internal/dispatch/*` | `routing/*_test.go`, `multi_binding_e2e_test.go` | 弱-中 | 逻辑单测有，缺少 public HTTP 统计分布验证 |
| Redis 配置热更新 | `internal/configsync/*`, `internal/runtime/config_subscriber*`, `internal/ingress/server.go` | `runtime/*config*test.go`, `distributed/*`, 部分 E2E | 中 | 内部组件覆盖可以，publisher-driven 黑盒热更新仍不足 |
| Kafka/outbox/event | `internal/observe/*`, `internal/outbox/*`, `internal/model/events*.go` | `observe/*_test.go`, `outbox/*_test.go`, `protocol_error_e2e_test.go` | 中 | builder/outbox 单测较好，真实 Kafka/PG/replay 集成不足 |
| sdk/cli/agent 真实兼容 | 外部 `tokenplatform-gateway-conformance` | 本仓库基本无 | 弱/未覆盖 | gateway 仓库不能证明真实 SDK/CLI/Agent 可消费 |

## 4. 重点能力详细判断

### 4.1 协议兼容

**实现代码**

- 入口注册：`internal/ingress/decoder_registry.go`
- OpenAI decoder：`internal/ingress/decoder_openai.go`
- Anthropic decoder：`internal/ingress/decoder_anthropic.go`
- Gemini decoder：`internal/ingress/decoder_gemini.go`
- Zhipu/GLM decoder：`internal/ingress/decoder_zhipu.go`
- 标准模型：`internal/model/standard.go`
- 上游协议适配：`internal/upstream/protocol/chat/openai.go`, `anthropic.go`, `gemini.go`, `zhipu.go`, `openai_responses.go`

**已有测试**

- `internal/e2e/chat_e2e_test.go`
- `internal/e2e/anthropic_e2e_test.go`
- `internal/e2e/gemini_e2e_test.go`
- `internal/e2e/zhipu_e2e_test.go`
- `internal/e2e/responses_e2e_test.go`
- `internal/e2e/embeddings_e2e_test.go`
- `internal/e2e/count_tokens_rerank_e2e_test.go`
- `internal/e2e/compat_matrix_test.go`
- `internal/e2e/endpoint_contract_matrix_test.go`

**已覆盖场景**

- OpenAI `/v1/chat/completions`
- Anthropic `/v1/messages`
- Gemini native
- Zhipu GLM native
- `/v1/responses`
- `/v1/embeddings`
- `/v1/messages/count_tokens`
- `/v1/rerank` 的未支持契约
- tools / vision / json mode / streaming 的主要路径

**未覆盖场景**

- 官方 API 参数全集不是全部覆盖，尤其是新增/小众参数。
- 长尾 OpenAI-compatible provider 的特殊字段差异覆盖不足。
- 真实 SDK/CLI 对 wire shape 的消费不在本仓库证明。

**是否存在假覆盖**

- `compat_matrix_test.go` 证明“矩阵项有测试函数绑定”，不等于所有字段和值都和官网协议完全一致。
- Go HTTP E2E 能通过，不等于 OpenAI Python SDK、Anthropic SDK、Claude Code、Codex CLI 都可消费。

**覆盖有效性评级**

- 协议主链路：强
- 对外真实兼容证明：中

**推荐补测方案**

- 在 `tokenplatform-gateway-conformance` 增加 real SDK smoke/release。
- 对每个协议补官方参数快照对照测试，尤其是 OpenAI Responses、Anthropic Messages、Gemini generateContent。

**推荐测试层级**

- e2e
- mockllm
- gateway-conformance

### 4.2 协议转发适配

**实现代码**

- 请求分发：`internal/dispatch/dispatch.go`, `internal/dispatch/executor.go`
- 上游协议 bundle：`internal/upstream/adapter_bundle.go`
- 协议接口：`internal/upstream/protocol/protocol.go`
- OpenAI upstream：`internal/upstream/protocol/chat/openai.go`
- Anthropic upstream：`internal/upstream/protocol/chat/anthropic.go`
- Gemini upstream：`internal/upstream/protocol/chat/gemini.go`
- Zhipu upstream：`internal/upstream/protocol/chat/zhipu.go`
- Azure / Doubao / Cohere 等：`internal/upstream/protocol/chat/*.go`

**已有测试**

- `internal/e2e/cross_protocol_e2e_test.go`
- `internal/e2e/tool_history_e2e_test.go`
- `internal/e2e/multi_binding_e2e_test.go`
- `internal/e2e/chat_e2e_test.go`
- `internal/e2e/responses_e2e_test.go`

**已覆盖场景**

- OpenAI inbound -> Anthropic / Gemini / Zhipu / OpenAI-compatible upstream
- Anthropic inbound -> OpenAI / Gemini upstream
- Gemini inbound -> OpenAI / Anthropic upstream
- tool call 转换
- vision 转换
- json mode 转换
- tool history 转换

**未覆盖场景**

- 更深层参数转发：`seed`、`logprobs`、`logit_bias`、`metadata`、`service_tier`、reasoning 参数、cache 控制等。
- 不同 provider 对 `max_tokens`、`max_completion_tokens`、`temperature` 等边界值差异的系统化测试不足。
- “非法参数被网关主动拦截/裁剪/透传”的策略测试不足。

**是否存在假覆盖**

- 只验证返回 200 和核心字段，不代表请求体发给上游的参数完全正确。
- mockllm 如果不严格校验上游请求字段，会造成转发适配假覆盖。

**覆盖有效性评级**

- 中

**推荐补测方案**

- 增加 mockllm strict mode：对上游收到的 request body 做字段级断言。
- 对 Kimi、DeepSeek、Zhipu、Anthropic、Gemini 的 max token、tool、json mode 参数做 provider-specific 断言。

**推荐测试层级**

- mockllm
- e2e
- gateway-conformance

### 4.3 响应适配

**实现代码**

- `internal/response/formatter.go`
- `internal/response/formatter_openai.go`
- `internal/response/formatter_anthropic.go`
- `internal/response/formatter_gemini.go`
- `internal/response/formatter_responses.go`
- `internal/response/responder.go`
- `internal/response/usage_extractor.go`

**已有测试**

- `internal/response/formatter_test.go`
- `internal/response/formatter_responses_test.go`
- `internal/response/usage_extractor_test.go`
- `internal/e2e/*`

**已覆盖场景**

- OpenAI response shape
- Anthropic message shape
- Gemini response shape
- Responses API lifecycle
- usage 字段
- finish_reason / stop_reason 映射
- tool call response
- Anthropic 缺失 message id 生成
- OpenAI usage-only chunk 保留 `choices: []`

**未覆盖场景**

- 真实 SDK 对响应字段的严格消费。
- 更多 provider-specific usage extras，如 cache、reasoning、audio、prediction token 的完整 E2E。
- response schema 版本随官方变化的自动对照。

**是否存在假覆盖**

- formatter 单测能保证局部函数，但不能证明完整 HTTP wire + SDK parse 没问题。

**覆盖有效性评级**

- 强；真实 SDK 消费维度为中/弱

**推荐补测方案**

- gateway-conformance 对 OpenAI/Anthropic/Gemini SDK 的 `.parse()` / streaming iterator / error object 做真实断言。
- E2E 增加 response JSON schema snapshot 校验。

**推荐测试层级**

- unit
- e2e
- gateway-conformance

### 4.4 streaming SSE

**实现代码**

- `internal/upstream/sse_transport.go`
- `internal/response/sse_converter.go`
- `internal/response/sse_transform.go`
- `internal/response/sse_parsers.go`
- `internal/response/sse_disclosure_writer.go`
- `internal/ingress/server.go`

**已有测试**

- `internal/e2e/streaming_e2e_test.go`
- `internal/e2e/stream_truncation_e2e_test.go`
- `internal/e2e/gemini_streaming_done_e2e_test.go`
- `internal/response/sse_converter_test.go`
- `internal/response/sse_transform_test.go`
- `internal/response/sse_transform_responses_test.go`
- `internal/response/sse_unwrap_test.go`

**已覆盖场景**

- OpenAI stream
- OpenAI include_usage
- Anthropic stream
- Gemini upstream -> OpenAI/Anthropic done marker
- streaming tools
- no done marker 截断
- malformed frame
- trailer 标记
- ResponseController unwrap，避免长 SSE 被 WriteTimeout 杀死

**未覆盖场景**

- 真实 SDK streaming iterator 是否可消费。
- 跨协议 SSE 严格事件顺序：例如 Anthropic `message_start -> content_block_start -> content_block_delta -> content_block_stop -> message_delta -> message_stop`。
- stream 已写出后，上游失败时必须不 fallback 的 public HTTP 闭环。
- 客户端中断后 CB/lease/usage/event 的组合状态。

**是否存在假覆盖**

- 单测里 converter 输出看似对，但真实 HTTP chunk flush、event line、SDK iterator 仍可能失败。

**覆盖有效性评级**

- 中-强

**推荐补测方案**

- 新增 raw SSE wire order 测试。
- gateway-conformance 增加 OpenAI/Anthropic SDK streaming iterator 测试。
- 新增 stream-mid-failure 不 fallback 测试。

**推荐测试层级**

- unit
- e2e
- gateway-conformance
- chaos

### 4.5 错误响应归一化

**实现代码**

- `internal/response/error_normalize.go`
- `internal/response/protocol_error.go`
- `internal/ingress/server.go`
- `internal/dispatch/executor.go`

**已有测试**

- `internal/e2e/protocol_error_e2e_test.go`
- `internal/response/error_normalize_test.go`
- `internal/response/protocol_error_test.go`
- `internal/e2e/disclosure_error_e2e_test.go`
- `internal/e2e/disclosure_regression_e2e_test.go`

**已覆盖场景**

- OpenAI envelope
- Anthropic envelope
- Gemini envelope
- Retry-After
- upstream 4xx 不产生孤儿事件
- disclosure/anonymized error 不泄漏

**未覆盖场景**

- 真实 SDK error object 是否能正常解析。
- 更多 provider 原生错误体。
- 上游错误体 malformed / HTML / empty body 的 full matrix。

**是否存在假覆盖**

- Raw JSON envelope 正确，不等于 SDK 会识别成对应异常类型。

**覆盖有效性评级**

- 中-强

**推荐补测方案**

- gateway-conformance 增加 error path：OpenAI SDK、Anthropic SDK、Gemini SDK 分别验证异常类型、status、code、message。
- E2E 增加 malformed upstream error body。

**推荐测试层级**

- e2e
- gateway-conformance

### 4.6 fallback / degrade

**实现代码**

- `internal/dispatch/executor.go`
- `internal/dispatch/dispatch.go`
- `internal/routing/planner.go`
- `internal/routing/model_fallback.go`
- `internal/model/routing_hints.go`

**已有测试**

- `internal/e2e/fallback_e2e_test.go`
- `internal/dispatch/dispatch_test.go`
- `internal/dispatch/executor_test.go`
- `internal/dispatch/executor_matrix_test.go`
- `internal/observe/request_event_builder_test.go`

**已覆盖场景**

- 第二 key 成功
- 跨 provider fallback 成功
- model fallback 默认拒绝
- request header 允许/禁止 fallback
- degrade target 默认拒绝 / header 允许
- fallback fields 写入 RequestEvent builder

**未覆盖场景**

- fallback 后 RequestEvent 的完整字段和 attempt 序列在 public HTTP E2E 中断言不足。
- stream 已开始写出后的失败不能 fallback。
- fallback 后 CB/lease/rate-limit 状态是否正确清理的组合断言不足。

**是否存在假覆盖**

- dispatch 单测可证明 executor 行为，但不一定证明完整入口、中间件、事件、Redis 状态全链路正确。

**覆盖有效性评级**

- 中-强

**推荐补测方案**

- `TestE2E_Fallback_AttemptsAndRequestEventFields`
- `TestE2E_StreamMidFailure_DoesNotFallbackAfterBytesWritten`

**推荐测试层级**

- e2e
- Redis integration
- chaos

### 4.7 retry

**实现代码**

- `internal/dispatch/executor.go`
- `internal/dispatch/dispatch.go`
- `internal/runtime/keypool_state.go`
- `internal/runtime/scoped_cb.go`

**已有测试**

- `internal/dispatch/executor_test.go`
- `internal/dispatch/dispatch_test.go`
- `internal/dispatch/executor_matrix_test.go`
- 部分 `internal/e2e/fallback_e2e_test.go`

**已覆盖场景**

- key retry 不标记为 model fallback
- 5xx/429 fallback reason
- upstream 4xx 不 fallback
- matrix gate 控制重试/换 key/换 provider

**未覆盖场景**

- public HTTP 层多 attempt 的 upstream 调用次数、顺序、RequestEvent attempt 细节。
- retry 后原 key/provider 的 lease 是否释放。
- retry 与 CB 状态联动。

**是否存在假覆盖**

- 单元测试 mock 了 executor 内部，可能绕过 ingress/auth/rate-limit/event 真实链路。

**覆盖有效性评级**

- 中

**推荐补测方案**

- `internal/e2e/fallback_e2e_test.go`
  - `TestE2E_RetrySameProviderMultiKey_AttemptsAndLeasesReleased`

**推荐测试层级**

- e2e
- Redis integration

### 4.8 circuit breaker

**实现代码**

- `internal/runtime/cb_tracker.go`
- `internal/runtime/scoped_cb.go`
- `internal/runtime/scoped_cb_classify.go`
- `internal/dispatch/dispatch_cb_skip_test.go`
- `internal/dispatch/executor_cb_rc_test.go`

**已有测试**

- `internal/e2e/circuit_breaker_e2e_test.go`
- `internal/runtime/cb_tracker_test.go`
- `internal/runtime/scoped_cb_classify_test.go`
- `internal/dispatch/dispatch_cb_skip_test.go`

**已覆盖场景**

- 单 key failure 隔离
- provider/model promotion
- recovery
- stream mid abort 不 charge CB
- probe slot release
- all plans CB skipped -> 503

**未覆盖场景**

- 完整 public HTTP 生命周期：
  - 连续失败打开 CB
  - 下一次请求跳过 primary
  - fallback provider 成功
  - half-open probe
  - recovery 后 primary 恢复
  - Redis/内存状态正确
  - RequestEvent 记录 CB skip / fallback attempt

**是否存在假覆盖**

- runtime 单测强，但 public HTTP route skip + fallback + recovery 的闭环还不够。

**覆盖有效性评级**

- 中

**推荐补测方案**

- `internal/e2e/circuit_breaker_e2e_test.go`
  - `TestE2E_CircuitBreaker_PublicHTTP_OpenSkipFallbackRecover`

**推荐测试层级**

- e2e
- Redis integration
- chaos

### 4.9 rate limit / concurrency limit

**实现代码**

- `internal/engine/rate_limiter.go`
- `internal/ingress/server.go`
- `internal/runtime/keypool_state.go`
- `internal/response/tpm_corrector.go`

**已有测试**

- `internal/e2e/rate_limit_e2e_test.go`
- `internal/engine/rate_limiter_test.go`
- `internal/ingress/server_stream_semaphore_test.go`
- `internal/runtime/keypool_state_test.go`
- `internal/response/tpm_corrector_test.go`
- `internal/chaos/provider_per_key_cc_test.go`

**已覆盖场景**

- User RPM exceeded
- User TPM exceeded
- Provider budget exceeded triggers fallback
- Fixed window limiter
- SSE global semaphore
- Redis fallback cooling
- TPM correction

**未覆盖场景**

- panic/client disconnect/load 下 lease 一定释放的 public HTTP 验证不足。
- Redis key TTL / counter 回收的 E2E 断言不足。
- concurrency limit 与 retry/fallback 组合。

**是否存在假覆盖**

- engine 单测证明 Lua/limiter 行为，不代表 dispatch 异常路径都释放。

**覆盖有效性评级**

- 中

**推荐补测方案**

- `internal/e2e/rate_limit_e2e_test.go`
  - `TestE2E_ConcurrencyLease_ReleasedAfterUpstreamPanic`
  - `TestE2E_ConcurrencyLease_ReleasedAfterClientDisconnect`
  - `TestE2E_RateLimit_RedisCountersAndRetryAfter`

**推荐测试层级**

- e2e
- Redis integration
- chaos

### 4.10 provider/key 负载均衡

**实现代码**

- `internal/routing/planner.go`
- `internal/routing/selector.go`
- `internal/routing/weighted_selector.go`
- `internal/routing/least_busy_selector.go`
- `internal/routing/latency_selector.go`
- `internal/dispatch/*`

**已有测试**

- `internal/routing/weighted_selector_test.go`
- `internal/routing/selector_test.go`
- `internal/routing/least_busy_selector_test.go`
- `internal/routing/latency_selector_test.go`
- `internal/e2e/multi_binding_e2e_test.go`

**已覆盖场景**

- selector 基础选择
- weight fallback
- least busy / latency selector
- multi binding route resolve

**未覆盖场景**

- public HTTP 多请求统计分布。
- 多 provider / 多 key / priority / weight / disabled / cooling 的组合测试。
- fallback 后是否切换到正确 provider/key。

**是否存在假覆盖**

- 单测验证 selector 函数，不代表真实 routing snapshot + dispatch attempt 使用一致。
- 权重分布如果没有统计验收，容易出现“代码路径有测但业务效果没测”。

**覆盖有效性评级**

- 弱-中

**推荐补测方案**

- 新增 `internal/e2e/load_balancing_e2e_test.go`
  - `TestE2E_LoadBalancing_WeightedProviderDistribution`
  - `TestE2E_LoadBalancing_PriorityDeterministicThenFallback`
  - `TestE2E_LoadBalancing_SkipsCoolingOrDisabledKey`

**推荐测试层级**

- e2e
- mockllm
- Redis integration

### 4.11 Redis 配置热更新

**实现代码**

- `internal/configsync/types.go`
- `internal/configsync/publisher.go`
- `internal/runtime/config_subscriber.go`
- `internal/ingress/server.go`
- `internal/routing/planner.go`

**已有测试**

- `internal/runtime/*config*test.go`
- `internal/distributed/*`
- `internal/e2e/readiness_test.go`
- `internal/e2e/multi_binding_e2e_test.go`

**已覆盖场景**

- 配置结构解析
- subscriber 基础行为
- readiness
- route snapshot 行为

**未覆盖场景**

- publisher 接口修改 provider/model/key -> Redis -> gateway 热更新 -> 下一次 public HTTP 路由变化。
- 旧 schema / 新 schema 滚动升级兼容。
- 配置删除、禁用、恢复的黑盒行为。

**是否存在假覆盖**

- 直接构造内存 snapshot 的测试不能证明真实 publisher/Redis/pubsub 链路。

**覆盖有效性评级**

- 中

**推荐补测方案**

- `internal/distributed/config_propagation_test.go`
  - `TestDistributed_ConfigHotReload_RouteChangeVisibleOnNextRequest`
  - `TestDistributed_ConfigHotReload_DisableProviderStopsSelection`
  - `TestDistributed_ConfigHotReload_LegacyPayloadStillAccepted`

**推荐测试层级**

- Redis integration
- e2e

### 4.12 Kafka/outbox/event

**实现代码**

- RequestEvent builder：`internal/observe/request_event_builder.go`
- terminal emit：`internal/observe/terminal_emit.go`
- Kafka emitter：`internal/observe/kafka_emitter.go`
- RawBodyEvent：`internal/observe/raw_body_capture.go`, `internal/response/raw_body_capture_test.go`
- Outbox writer：`internal/outbox/writer.go`
- Outbox worker：`internal/outbox/worker.go`
- Kafka replay：`internal/observe/kafka_replayer.go`

**已有测试**

- `internal/observe/request_event_builder_test.go`
- `internal/observe/terminal_emit_test.go`
- `internal/observe/kafka_emitter_test.go`
- `internal/observe/raw_body_capture_test.go`
- `internal/observe/raw_body_drain_test.go`
- `internal/observe/raw_body_store_s3_test.go`
- `internal/outbox/writer_test.go`
- `internal/outbox/worker_test.go`
- `internal/e2e/protocol_error_e2e_test.go`

**已覆盖场景**

- RequestEvent 字段构建
- ErrorEvent/ProcessEvent 合并后的 RequestEvent error/decision 字段
- RawBodyEvent capture / scrub / large payload
- Kafka emitter headers
- outbox backoff/retry/dead letter
- upstream 4xx RequestEvent carries error/no orphan events

**未覆盖场景**

- 真实 Kafka topic 不存在 -> outbox -> topic 创建后 replay 成功。
- RawBodyEvent 大对象外部存储 + Kafka 消费端读取闭环。
- fallback/retry/CB 后 RequestEvent fields 在真实 E2E 中强断言不足。
- 生产级 PG + Kafka integration 不足。

**是否存在假覆盖**

- mock writer 可证明调用，但不能证明 Kafka broker topic/partition、序列化 header、outbox SQL 类型在真实环境没问题。

**覆盖有效性评级**

- 中

**推荐补测方案**

- `internal/outbox/outbox_integration_test.go`
  - `TestKafkaOutbox_UnknownTopicThenReplayAfterTopicCreated`
  - `TestKafkaOutbox_DeadLetterAfterMaxAttempts`
- `internal/e2e/event_reliability_e2e_test.go`
  - `TestE2E_RequestEvent_FallbackRetryCBFields`
  - `TestE2E_RawBodyEvent_ExternalStoreAndRequestRefs`

**推荐测试层级**

- Kafka integration
- Redis integration
- e2e

### 4.13 sdk/cli/agent 真实客户端兼容

**实现代码**

- gateway 侧是协议实现；真实客户端测试应在外部仓库：`D:\github\tokenplatform-gateway-conformance`

**已有测试**

- 当前 gateway 仓库内基本不能证明真实 SDK/CLI/Agent 兼容。
- gateway 仓库只证明 HTTP wire 和 Go 层转换。

**已覆盖场景**

- 本仓库：HTTP E2E、formatter、SSE 转换。
- 外部若运行 gateway-conformance：OpenAI SDK、Anthropic SDK、Zhipu SDK、LangChain、LangGraph、Codex、Claude Code 等。

**未覆盖场景**

- OpenAI SDK streaming iterator
- Anthropic SDK event stream
- Claude Code 启动与消息流
- Codex CLI basic flow
- LangChain tool agent
- LangGraph react agent
- SDK error parsing

**是否存在假覆盖**

- 本仓库测试全绿，不等于真实客户端全绿。

**覆盖有效性评级**

- 本仓库：未覆盖/弱
- 加上 gateway-conformance 后：可提升到中-强

**推荐补测方案**

- 在 `tokenplatform-gateway-conformance` 建立 smoke/release/nightly 三档。
- smoke 至少覆盖：
  - OpenAI chat/tools/stream
  - Anthropic chat/tools/stream
  - Zhipu chat
  - OpenAI inbound -> Anthropic upstream
  - Anthropic inbound -> OpenAI upstream
  - Claude Code basic
  - Codex basic

**推荐测试层级**

- gateway-conformance

## 5. 关键验证点判断

| 验证点 | 当前是否真实验证 | 判断 |
|---|---:|---|
| HTTP wire shape | 部分充分 | Go E2E + formatter 覆盖较多 |
| response 字段和值 | 较充分 | formatter 单测强，E2E 部分强 |
| streaming chunk 顺序 | 中等 | converter/transform 有测，但真实 SDK stream 顺序还需补 |
| 真实 SDK/CLI 是否可消费 | 弱 | 依赖外部 gateway-conformance，gateway 仓库自身不能证明 |
| 多 provider / 多 key / 多 attempt | 中等偏弱 | dispatch/routing 单测有，public HTTP 统计/状态闭环不足 |
| fallback 后事件字段 | 中等 | builder 有测，完整 E2E 强断言不足 |
| CB/lease/Redis 状态清理 | 中等偏弱 | runtime/dispatch 单测有，异常路径 public HTTP + Redis 断言不足 |
| Kafka/outbox 生产链路 | 中等偏弱 | mock writer/outbox 单测有，真实 Kafka/PG/topic 集成不足 |

## 6. P0 测试缺口清单

| P0 缺口 | 新增/修改测试文件 | 测试函数名 | 核心断言 | 验收标准 |
|---|---|---|---|---|
| 完整 CB 生命周期 | `internal/e2e/circuit_breaker_e2e_test.go` | `TestE2E_CircuitBreaker_PublicHTTP_OpenSkipFallbackRecover` | public HTTP 连续失败打开 CB；下一次跳过 primary；fallback 成功；half-open 成功后关闭；RequestEvent 记录 skip/fallback/attempt | 能发现 CB 不跳过、不会恢复、事件缺字段 |
| stream 写出后失败不能 fallback | `internal/e2e/streaming_e2e_test.go` 或 `stream_truncation_e2e_test.go` | `TestE2E_StreamMidFailure_DoesNotFallbackAfterBytesWritten` | 上游已写 chunk 后断流；不调用第二 provider；返回截断标记；RequestEvent 记录 stream_truncated | 能发现“已写响应后错误 fallback”这种协议灾难 |
| retry 同 provider 多 key 闭环 | `internal/e2e/fallback_e2e_test.go` | `TestE2E_RetrySameProviderMultiKey_AttemptsAndLeasesReleased` | 第一个 key 失败，第二个 key 成功；attempts 有两条；失败 key lease 清零；成功 key 正确计费 | 能发现 retry 泄漏 lease / event attempt 丢失 |
| provider/key 权重分布 | 新增 `internal/e2e/load_balancing_e2e_test.go` | `TestE2E_LoadBalancing_WeightedProviderDistribution` | N 次请求按权重落到 provider/key，误差在容忍区间；disabled/cooling 不被选中 | 能发现 selector 和 dispatch 实际不一致 |
| priority + fallback | `internal/e2e/load_balancing_e2e_test.go` | `TestE2E_LoadBalancing_PriorityDeterministicThenFallback` | priority 先选 primary；primary 失败后选 next priority；事件记录 fallback reason | 能发现 priority 失效或 fallback 错 provider |
| SSE 跨协议严格顺序 | `internal/e2e/cross_protocol_e2e_test.go` | `TestE2E_Stream_OpenAIToAnthropic_StrictEventOrder` | 严格断言 Anthropic event 顺序和字段：`message_start/content_block_start/delta/stop/message_delta/message_stop` | 能发现 SDK IndexError 类问题 |
| 真实 SDK smoke gate | 外部 `D:\github\tokenplatform-gateway-conformance` | `pytest -m smoke` | OpenAI/Anthropic/Zhipu SDK chat/tools/stream 可消费；Claude/Codex basic 可用 | 能证明真实客户端兼容，不只证明 Go HTTP |
| Kafka/outbox 真实集成 | `internal/outbox/outbox_integration_test.go` | `TestKafkaOutbox_UnknownTopicThenReplayAfterTopicCreated` | topic 缺失写 outbox；topic 创建后 replay 成功；dead letter 条件正确 | 能发现生产 Kafka topic/partition/outbox SQL 问题 |
| publisher-driven Redis 热更新 | `internal/distributed/config_propagation_test.go` | `TestDistributed_ConfigHotReload_RouteChangeVisibleOnNextRequest` | 发布新 provider/model/key 配置后，gateway 下一次 HTTP 请求路由变化 | 能发现“内存测过但真实热更新不生效” |

## 7. P1 测试缺口清单

| P1 缺口 | 文件 | 函数名 | 断言 |
|---|---|---|---|
| OpenAI 深层参数转发 | `internal/e2e/openai_params_e2e_test.go` | `TestE2E_OpenAIParams_StrictForwarding` | `seed/logit_bias/reasoning_effort/max_tokens` 正确转发；`metadata/tags/service_tier` 按当前策略不转发 |
| Kimi max_tokens 边界 | `internal/e2e/provider_limits_e2e_test.go` | `TestE2E_Kimi_MaxTokensOverMaxOutputRejectedBeforeUpstream` / `TestE2E_Kimi_MaxTokensAtMaxOutputAllowed` | `max_tokens > max_output` 时网关返回明确 400 `invalid_param` 且不打上游；`max_tokens == max_output` 可通过并转成 OpenAI upstream `max_completion_tokens` |
| usage extras | `internal/e2e/usage_extras_e2e_test.go` | `TestE2E_UsageExtras_TokenBreakdown` / `TestE2E_UsageExtras_OpenAITopLevelVendorExtras_CurrentGap` | cache/reasoning/audio/prediction token 字段进入 UsageEvent；OpenAI 顶层 `service_tier/system_fingerprint` 当前存在 E2E gap |
| Gemini safety/thinking | `internal/e2e/gemini_params_e2e_test.go` | `TestE2E_GeminiSafetyAndThinkingParams` | Gemini native `generationConfig.thinkingConfig/topK/topP/maxOutputTokens` 与 `safetySettings` 正确透传 |
| Count tokens error matrix | `internal/e2e/count_tokens_rerank_e2e_test.go` | `TestE2E_AnthropicCountTokens_ErrorMatrix` / `TestE2E_AnthropicCountTokens_Upstream401And5xx_CurrentGap` | 400/429 envelope 已回归；401/5xx 当前存在 502 改写缺口 |
| RawBodyEvent full lifecycle | `internal/e2e/raw_body_event_e2e_test.go` | `TestE2E_RawBodyEvent_ClientUpstreamResponseRefs` | client request/upstream request/upstream response/client response 都有 ref；小 payload inline；header/body 脱敏生效 |
| 旧 Redis schema 兼容 | `internal/configsync/config_schema_compat_test.go` | `TestConfigSync_LegacyPayloadAccepted` | 旧 Redis payload 缺 `schema_version` 时可加载；provider legacy `api_type` 自动提升为 `api_types` |

### 7.1 P1 补测执行记录（2026-05-25）

| P1 缺口 | 状态 | 验证命令 | 结论 |
|---|---|---|---|
| OpenAI 深层参数转发 | 已补 | `go test ./internal/e2e -run 'TestE2E_OpenAIParams_StrictForwarding' -count=1` | 已确认 OpenAI-compatible 出站会保留 `seed/logit_bias/temperature/top_p/frequency_penalty/presence_penalty/reasoning_effort`，并把入口 `max_tokens` 转成 upstream `max_completion_tokens`；当前策略下 `metadata/tags/service_tier` 不进入 upstream body，避免用户标签或未建模字段泄漏给 provider。 |
| Kimi max_tokens 边界 | 已补 | `go test ./internal/e2e -run 'TestE2E_Kimi_MaxTokens' -count=1` | 已确认 `kimi-k2.6` 类配置中 `context_window=262144`、`max_output=256000` 时，客户端传 `max_tokens=262144` 会在 planner 阶段被 400 `invalid_param` 拒绝，`param=max_tokens`，不会打到上游；传 `max_tokens=256000` 可通过并向 OpenAI-compatible upstream 发送 `max_completion_tokens=256000`。这覆盖了生产上游 400 被包装成模糊 `API_ERROR` 的回归风险。 |
| usage extras token breakdown | 部分已补 | `go test ./internal/e2e -run 'TestE2E_UsageExtras' -count=1` | 已确认非流式 OpenAI-compatible passthrough 会把 `prompt_tokens_details.cached_tokens/audio_tokens`、`completion_tokens_details.reasoning_tokens/audio_tokens/accepted_prediction_tokens/rejected_prediction_tokens` 写入 `UsageEvent.token_extras`。同时新增 skipped guard `TestE2E_UsageExtras_OpenAITopLevelVendorExtras_CurrentGap` 记录真实缺口：同一路径会丢失 OpenAI 顶层 `service_tier/system_fingerprint`，虽然 `internal/upstream/protocol/chat/openai.go` adapter parser 单测覆盖了这些字段，但 `response.ExtractUsage` 的 passthrough 路径只读取 usage block 内字段。该问题属于 gateway 观测/计费元数据缺口，未按要求修改功能代码。 |
| Count tokens error matrix | 部分已补 | `go test ./internal/e2e -run 'TestE2E_AnthropicCountTokens_ErrorMatrix|TestE2E_AnthropicCountTokens_Upstream401And5xx_CurrentGap' -count=1` | 已确认 Anthropic count_tokens 的 400、429 能保持 Anthropic error envelope，429 保留 `Retry-After`。补测同时发现真实缺口：上游 401、5xx 当前会被网关转成 502 `upstream_unavailable`，不能证明 401/5xx envelope 兼容；已用 skipped guard 记录，未改功能代码。 |
| Gemini safety/thinking | 已补 | `go test ./internal/e2e -run 'TestE2E_GeminiSafetyAndThinkingParams' -count=1` | 已确认 Gemini native inbound 到 Gemini upstream 会保持 `/v1beta/models/{model}:generateContent` 路径、`x-goog-api-key`、`generationConfig.temperature/topP/topK/maxOutputTokens/thinkingConfig.thinkingBudget` 以及 `safetySettings`。 |
| RawBodyEvent full lifecycle | 已补 | `go test ./internal/e2e -run 'TestE2E_RawBodyEvent_ClientUpstreamResponseRefs' -count=1` | 已确认打开 raw body capture 后，一次非流式 OpenAI 请求会产生 `client_request`、`upstream_request`、`upstream_response`、`client_response` 四类 RawBodyEvent；小 payload inline；Authorization header 不入事件；body 中 API key 样式内容被 scrub；RequestEvent 携带 raw_body_refs。外部大对象存储上传闭环仍属于 Kafka/对象存储集成层，不在该本地 E2E 内证明。 |
| 旧 Redis schema 兼容 | 已补 | `go test ./internal/configsync -run 'TestConfigSync_LegacyPayloadAccepted' -count=1` | 已确认 `model_catalog/routes/providers/keypool_meta/keypool/platform` 等旧 payload 在缺少 `schema_version` 时仍可被 `ConfigLoader.LoadAll` 接受；provider 旧字段 `api_type` 能提升为 `api_types`，避免 publisher/gateway 滚动升级期间启动或热更新失败。 |

## 8. 发布前最小测试基线命令

### 8.1 Go 协议矩阵

```bash
go test ./internal/e2e/... -run "TestE2E_(CompatibilityMatrix|EndpointContractMatrix)" -race -count=1
```

### 8.2 核心 E2E 全量

```bash
go test ./internal/e2e/... -race -count=1
```

### 8.3 响应转换 / SSE / 错误 envelope

```bash
go test ./internal/response/... -race -count=1
```

### 8.4 dispatch / routing / runtime / rate limit

```bash
go test ./internal/dispatch/... ./internal/routing/... ./internal/runtime/... ./internal/engine/... -race -count=1
```

### 8.5 event / outbox

```bash
go test ./internal/observe/... ./internal/outbox/... -race -count=1
```

### 8.6 全仓库兜底

```bash
go test -race -count=1 ./...
```

### 8.7 外部真实 SDK/CLI 兼容

```bash
cd /mnt/d/github/tokenplatform-gateway-conformance
pytest -m smoke -v
pytest -m release -v
```

如果 `gateway-conformance` 里是脚本入口，则用项目实际脚本，例如：

```bash
cd /mnt/d/github/tokenplatform-gateway-conformance
bash scripts/run_smoke.sh
bash scripts/run_release.sh
```

## 9. 当前能对外声明什么，不能声明什么

### 9.1 可以较有把握声明

- Go 层主协议入口和核心跨协议转换有系统性 E2E。
- OpenAI / Anthropic / Gemini / Zhipu / Responses / Embeddings / Count Tokens / Rerank 未支持契约都有测试证据。
- formatter、SSE converter、usage extractor、error envelope 有较多细粒度单测。
- fallback、rate limit、CB、outbox/event 不是空白，已有不少单测和部分 E2E。

### 9.2 暂时不建议声明

- “所有官方 SDK/CLI/Agent 已完全兼容”：当前 gateway 仓库证明不了，必须依赖 `tokenplatform-gateway-conformance`。
- “多 provider/key 负载均衡在线上真实有效”：缺少 public HTTP 统计型 E2E。
- “CB/fallback/retry 在所有异常组合下都闭环”：还缺 full lifecycle + Redis/lease/event 断言。
- “Kafka/outbox 生产可靠性完全验证”：还缺真实 Kafka/PG/topic/replay 集成测试。
- “所有模型官网参数和响应字段都覆盖”：当前更像主路径覆盖，不是官方协议全集覆盖。

## 10. 最终判断

当前测试体系已经能发现大量协议/响应/基础可靠性问题，但还不能完全证明网关在“真实客户端 + 多 provider/key + 异常恢复 + Kafka/outbox + Redis 热更新”的生产复杂场景下全面可靠。P0 缺口补完后，才可以把它作为更硬的发布前质量基线。

## 11. P0 补测执行记录（2026-05-24 第一批）

### 11.1 已新增测试文件

- `internal/e2e/p0_reliability_e2e_test.go`

### 11.2 已补齐的 P0 测试

| 缺口 | 测试函数 | 当前结果 | 说明 |
|---|---|---|---|
| 完整 CB 生命周期 | `TestE2E_CircuitBreaker_PublicHTTP_OpenSkipFallbackRecover` | 已通过 | 覆盖 public HTTP 连续 5xx -> key-route CB open -> 下一次请求跳过 primary -> backup 成功 -> cooldown 后 half-open primary probe 成功恢复；同时断言 RequestEvent attempts。 |
| stream 写出后失败不能 fallback | `TestE2E_StreamMidFailure_DoesNotFallbackAfterBytesWritten` | 已通过 | 覆盖 primary SSE 已写出 chunk 后无 `[DONE]` 截断，backup 不应被调用，RequestEvent 只有一次 streamed primary attempt。 |
| retry 同 provider 多 key 闭环 | `TestE2E_RetrySameProviderMultiKey_AttemptsAndLeasesReleased` | 已通过 | 覆盖 k1 失败后切 k2 成功，RequestEvent attempts 记录 k1 failure/k2 success，并用 lease limiter 断言并发 lease 全部释放。 |
| provider/key 权重分布 | `TestE2E_LoadBalancing_WeightedProviderDistribution` | 已通过 | 覆盖 public HTTP 层 weight route selection，断言两个 provider 都被命中且高权重 provider 明显占优。 |
| priority + fallback | `TestE2E_LoadBalancing_PriorityDeterministicThenFallback` | 已通过 | 覆盖 priority 健康时只打 primary，primary 5xx 后按计划 fallback 到 backup，并断言 RequestEvent attempts 顺序。 |

### 11.3 本轮测试中发现的问题与归因

#### F-001：backup provider 返回 503

- 现象：新增 P0 测试中，fallback 到 `backup` provider 后返回 503，日志显示 `adapter_bundle=backup`、`upstream_protocol=""`。
- 根因：测试 helper 新建了 `backup` provider，但测试 fixture 没有在 `AdapterRegistry` 里注册 `backup` 的 OpenAI request/response adapter。
- 归类：测试 fixture 问题，不是 gateway 实现 bug。
- 处理：仅修正测试 helper，在测试 registry 中注册 `backup -> chat.NewOpenAI()`。

#### F-002：CB request3 没有 skip primary

- 现象：`TestE2E_CircuitBreaker_PublicHTTP_OpenSkipFallbackRecover` 初版期望 request3 跳过 primary，但实际 request3 命中 primary half-open probe。
- 根因：测试配置将 `OpenDuration` 设置为 60ms；前两次失败请求包含 executor retry backoff，等 request3 发起时 CB open window 已过期，状态已经进入 half-open。
- 归类：测试参数设计问题，不是 gateway 实现 bug。
- 处理：将测试 open window 调整为 3s，先验证 open 状态下 skip，再等待 cooldown 验证 half-open recovery。

### 11.4 已执行验证命令

```bash
go test ./internal/e2e -run 'TestE2E_(CircuitBreaker_PublicHTTP_OpenSkipFallbackRecover|StreamMidFailure_DoesNotFallbackAfterBytesWritten|RetrySameProviderMultiKey_AttemptsAndLeasesReleased|LoadBalancing_WeightedProviderDistribution|LoadBalancing_PriorityDeterministicThenFallback)' -count=1
```

结果：通过。

### 11.5 第一批后仍未完成的 P0 缺口

| 缺口 | 状态 | 后续建议 |
|---|---|---|
| SSE 跨协议严格事件顺序 | 未补 | 在 `internal/e2e/cross_protocol_e2e_test.go` 增加 `TestE2E_Stream_OpenAIToAnthropic_StrictEventOrder`，严格断言 Anthropic event 顺序。 |
| 真实 SDK smoke gate | 未补 | 需要在外部 `D:\github\tokenplatform-gateway-conformance` 执行/完善 `pytest -m smoke` 与 `pytest -m release`。 |
| Kafka/outbox 真实集成 | 未补 | 需要 PG + Kafka integration 环境；新增 topic 缺失 -> outbox -> topic 创建 -> replay 成功测试。 |
| publisher-driven Redis 热更新 | 未补 | 需要 publisher/Redis/gateway 联动测试；验证配置修改后下一次 public HTTP 路由变化。 |

## 12. P0 补测执行记录（2026-05-24 第二批）

### 12.1 已新增/增强测试

| 缺口 | 测试文件 | 测试函数 | 当前结果 | 说明 |
|---|---|---|---|---|
| SSE 跨协议严格事件顺序 | `internal/e2e/cross_protocol_e2e_test.go` | `TestE2E_Stream_AnthropicInboundToOpenAICompatUpstream_StrictEventOrder` | 已通过 | 覆盖 Anthropic inbound -> OpenAI upstream -> Anthropic SSE 输出的严格事件顺序：`message_start -> content_block_start -> content_block_delta -> content_block_delta -> content_block_stop -> message_delta -> message_stop`，并断言 message id、text delta、stop_reason、usage 字段。 |
| Kafka/outbox unknown topic replay | `internal/outbox/worker_test.go` | `TestWorker_UnknownTopicThenReplayAfterTopicCreated` | 已通过 | 用 stateful mock replayer 模拟 Kafka `Unknown Topic Or Partition`，第一次 sweep reschedule，topic 创建后第二次 sweep delivered；断言 raw_body kind、partition key、payload 不丢。 |
| publisher/Redis hot reload 后 public HTTP 生效 | `internal/distributed/config_propagation_test.go` | `TestDistributed_ConfigHotReload_RouteChangeVisibleOnNextPublicHTTPRequest` | 已通过 | 用 Redis Pub/Sub mock + 真实 ConfigSubscriber + 真实 ingress/dispatcher HTTP 链路验证 provider base_url 热更新后，下一次 `/v1/chat/completions` 从 primary 切到 backup。 |

### 12.2 本轮测试中发现的问题与归因

#### F-003：严格 SSE 测试初版因 JSON 字段顺序失败

- 现象：`TestE2E_Stream_AnthropicInboundToOpenAICompatUpstream_StrictEventOrder` 初版断言包含 `"message":{"id":"chatcmpl-strict"` 与 `"content_block":{"type":"text","text":""}`，实际 JSON marshal 输出字段顺序不同。
- 根因：测试断言把 JSON object 字段顺序当成协议契约；JSON 字段顺序不是 wire contract。
- 归类：测试断言问题，不是 gateway 实现 bug。
- 处理：保留事件顺序的严格断言，字段值改为顺序无关的 token 断言。

### 12.3 已执行验证命令

```bash
go test ./internal/e2e -run 'TestE2E_(CircuitBreaker_PublicHTTP_OpenSkipFallbackRecover|StreamMidFailure_DoesNotFallbackAfterBytesWritten|RetrySameProviderMultiKey_AttemptsAndLeasesReleased|LoadBalancing_WeightedProviderDistribution|LoadBalancing_PriorityDeterministicThenFallback|Stream_AnthropicInboundToOpenAICompatUpstream_StrictEventOrder)' -count=1

go test ./internal/outbox -run 'TestWorker_UnknownTopicThenReplayAfterTopicCreated' -count=1

go test ./internal/distributed -run 'TestDistributed_ConfigHotReload_RouteChangeVisibleOnNextPublicHTTPRequest' -count=1
```

结果：全部通过。

### 12.4 第一、二批后 P0 缺口状态

| P0 缺口 | 状态 | 说明 |
|---|---|---|
| 完整 CB 生命周期 | 已补 | `TestE2E_CircuitBreaker_PublicHTTP_OpenSkipFallbackRecover` |
| stream 写出后失败不能 fallback | 已补 | `TestE2E_StreamMidFailure_DoesNotFallbackAfterBytesWritten` |
| retry 同 provider 多 key + lease 清理 | 已补 | `TestE2E_RetrySameProviderMultiKey_AttemptsAndLeasesReleased` |
| provider/key 权重分布 | 已补 | `TestE2E_LoadBalancing_WeightedProviderDistribution` |
| priority + fallback | 已补 | `TestE2E_LoadBalancing_PriorityDeterministicThenFallback` |
| SSE 跨协议严格事件顺序 | 已补 | `TestE2E_Stream_AnthropicInboundToOpenAICompatUpstream_StrictEventOrder` |
| Kafka/outbox unknown topic replay | 已补（mock integration） | 已用 fake PG + stateful Kafka replayer mock 覆盖 outbox 行为；真实 broker 集成仍可作为 P1/环境型补充。 |
| publisher/Redis hot reload 后 public HTTP 生效 | 已补（Redis mock integration） | 已用 Redis Pub/Sub mock + 真实 subscriber/dispatcher/ingress 覆盖；真实 publisher 服务接口联动仍可作为 P1/环境型补充。 |
| 真实 SDK smoke gate | 未补 | 需要在外部 `D:\github\tokenplatform-gateway-conformance` 执行/完善；不属于 gateway Go 仓库内可完全证明的范围。 |

## 13. P0 gateway-conformance 真实客户端 smoke 执行记录（2026-05-25）

### 13.1 环境连通性结论

- WSL 到本机 Redis / PostgreSQL 网络并非不可达：
  - `redis-cli -h 127.0.0.1 -p 6379 PING` 返回 `PONG`。
  - `127.0.0.1:5432` TCP open；本机缺 `psql` 客户端，未做 SQL 登录验证。
- 早期 `127.0.0.1` 访问失败主要来自 Codex sandbox 网络命名空间隔离，以及 gateway-conformance `.env.wsl` 端口配置过时：
  - 旧值 `GATEWAY_BASE_URL=http://127.0.0.1:18080` 实际指向 mockllm，不是 gateway。
  - 旧值 `REDIS_ADDR=127.0.0.1:16379` 与当前可用 Redis `127.0.0.1:6379` 不一致。
- 本轮临时测试 env 使用：
  - `GATEWAY_BASE_URL=http://127.0.0.1:8082`
  - `REDIS_ADDR=127.0.0.1:6379`
  - `GATEWAY_HMAC_SECRET=your-hmac-secret-change-me`
  - `POSTGRES_DSN=postgres://postgres:root@127.0.0.1:5432/postgres?sslmode=disable`

### 13.2 gateway-conformance seed 契约问题

发现并修正 gateway-conformance 测试数据问题，不涉及 gateway 功能代码：

1. `setup/seed_redis.py` 仍用 plain SHA256 写 `gw:keymeta`。
   - gateway 当前代码 `internal/auth/keyhash/keyhash.go` 明确要求 `hex(HMAC-SHA256(rawKey, auth.hmac_secret))`。
   - 现象：OpenAI / Anthropic SDK 全部 401 `invalid_api_key`。
   - 处理：gateway-conformance seed 改为使用 `GATEWAY_HMAC_SECRET` / `HMAC_SECRET` 计算 HMAC key hash。

2. `setup/seed_redis.py` 写出的 KeyMeta 缺 `schema_version: 2`。
   - gateway 当前代码 `internal/auth/policy_contract.go` 要求 `meta.SchemaVersion == model.PolicySchemaVersion`，当前值为 2。
   - 现象：key hash 命中后 gateway 返回 500，日志为 `keymeta contract validation failed: schema_version=0 is unsupported`。
   - 处理：gateway-conformance seed 写入 `schema_version: 2`。

修正后结果：真实 SDK 已通过 gateway 鉴权并进入协议断言阶段。

### 13.3 gateway-conformance smoke 当前结果

命令：

```bash
python3 scripts/run_smoke.py \
  --env-file /tmp/gateway-conformance-gateway.env \
  --pytest-bin ./.venv-wsl/bin/pytest \
  -- --tb=short --disable-warnings --maxfail=20
```

当前最好结果：

- `62 passed`
- `11 skipped`
- `20 failed` 后停止（`--maxfail=20`）

已确认通过的真实客户端能力：

- OpenAI SDK chat non-stream：5/5 passed。
- OpenAI SDK chat stream：5/5 passed。
- OpenAI SDK tool two-turn：5/5 passed。
- Anthropic SDK messages non-stream：5/5 passed。
- Anthropic SDK messages stream：5/5 passed。
- Anthropic SDK tool two-turn：5/5 passed。
- OpenAI inbound cross-protocol 到 OpenAI / Anthropic / DeepSeek / Kimi / MiniMax / Qwen / Hunyuan 的部分 chat 场景已通过。

### 13.4 当前剩余失败归因

#### F-004：gateway 启动后 Redis 拓扑热更新对 `/v1/models` / ingress 可见性存在疑点

现象：

- gateway-conformance seed 后 Redis `gw:model_catalog` 中已有 `glm-4.7` / `deepseek-v4-pro` / `doubao-seed-2-0-pro-260215`。
- gateway config subscriber 日志显示 `loaded model_catalog count=47`。
- 但不重启 gateway 时，`GET /v1/models` 仍只返回 32 个模型，直打 `glm-4.7` 返回 `model_not_found`。
- 重启 gateway 后，启动日志 `catalog_models=47`，`GET /v1/models` 返回 47 个模型，`glm-4.7` / `deepseek-v4-pro` / `doubao-seed-2-0-pro-260215` 均可见。

判断：

- 这是 Redis 配置热更新闭环的高优先级疑点：subscriber 日志显示已加载，但 ingress/models handler 使用的运行时引用可能未完全替换，或部分组件持有旧 catalog 快照。
- 本轮未修改 gateway 功能代码；需要后续新增专门回归，断言 `publisher/Redis update -> config subscriber -> /v1/models -> public request` 全链路一致。

建议补测：

- 在 gateway Go 仓库新增/扩展 Redis hot reload e2e：
  - 初始 catalog 32。
  - Redis HSET 新模型并 publish `full_reload`。
  - 断言 `/v1/models` 出现新模型。
  - 断言 `POST /v1/chat/completions` 可使用新模型。
- 若测试复现，则再修 gateway runtime catalog 引用替换逻辑。

#### F-005：Zhipu / Doubao mock base_url 与 adapter path 仍不完全匹配

现象：

- Zhipu cross-protocol 请求返回 `upstream_client_error`，mock 上游 404。
- Doubao 请求返回 `no_keys_configured` 或上游路径不匹配。

判断：

- 这更像 gateway-conformance 本地 mock 拓扑与 gateway adapter URL 拼接规则不一致，不是已经证明的 gateway 协议 bug。
- Zhipu/Doubao 不是 OpenAI `/openai/v1/chat/completions` 形态；它们的 adapter 会走各自 native path，本地 mock base_url 必须按 adapter path 配置。

建议：

- gateway-conformance seed_config / env 需要为每类 api_type 提供 mockllm 对应 base URL：
  - OpenAI-compatible：`http://127.0.0.1:18080/openai`
  - Anthropic：`http://127.0.0.1:18080/anthropic`
  - GLM/Zhipu native：按 mockllm 支持的 `/api/paas/v4/...` 组合配置，不能简单复用 `/openai`。
  - Doubao native：按 mockllm 支持的 `/api/v3/...` 组合配置，并确认 keypool field 与 route account_id/model_id 一致。

#### F-006：OpenAI inbound -> Anthropic upstream 工具调用仍返回 stop

现象：

- `tests/cross_protocol/test_openai_in_upstream.py::test_openai_in_tools[anthropic:*]` 期望 OpenAI tool_calls，但返回 `finish_reason=stop`。
- `test_openai_in_streaming_tools[anthropic:*]` 期望 `tool_calls`，但返回 `stop`。

判断：

- 与 OpenAI native mock 不同，OpenAI inbound 转 Anthropic upstream 时，gateway 需要把 OpenAI `tool_choice` / `tools` 转为 Anthropic tool_use 请求，再把 Anthropic tool_use 响应转回 OpenAI tool_calls。
- 本轮 mockllm 捕获证明 OpenAI native tools 已稳定通过；跨协议 Anthropic tools 失败需要进一步看 gateway 转发到 mockllm 的 Anthropic request body 是否包含 `tool_choice`，以及 response formatter 是否把 `tool_use` 映射回 OpenAI `tool_calls`。
- 暂不改 gateway，实现层需单独分析。

建议补测：

- 新增 gateway Go e2e：OpenAI inbound + tools -> Anthropic upstream mock，断言上游 request body 包含 Anthropic `tools/tool_choice`，响应为 OpenAI `tool_calls`。
- gateway-conformance 保留该用例作为真实 SDK 层验收。

### 13.5 gateway-conformance 测试夹具已修正项

为避免 smoke 假失败，已调整 gateway-conformance 测试代码：

- OpenAI chat smoke `max_tokens` 从 20 提高到 200，避免 mockllm 合理返回 `finish_reason=length` 时误报。
- OpenAI stream 遇到 `choices: []` usage chunk 时跳过，符合 OpenAI stream usage chunk 形态。
- OpenAI/Anthropic tool smoke 使用显式 `tool_choice`，避免自然语言诱导工具调用导致非确定性。
- tool two-turn 第二轮只断言 SDK 可发送 tool result 且网关返回可消费文本，不再强行要求 mockllm 语义复述工具结果。

