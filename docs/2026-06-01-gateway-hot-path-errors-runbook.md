# 网关热链路异常点与快速定位手册

日期：2026-06-01  
范围：网关业务热链路，覆盖 `middleware/ingress decode -> auth/admission -> routing planner -> dispatch contract -> executor/gate -> upstream transport/SSE -> response transform`。

## 1. 结论

当前热链路建议按“客户端可见异常码/异常类”统计，而不是按代码里每个 `if err != nil` 分支逐个统计。

- 当前热链路约有 **52 类客户端可见异常码/异常类**。
- `internal/model/errors.go` 统一定义了 **39 个唯一 error code**。
- 热链路里还有一批 inline 构造的 code，例如：
  - `ip_rate_limited`
  - `sse_concurrency_limit`
  - `rerank_dispatch_unwired`
  - `provider_circuit_open`
  - `no_keys_configured`
  - `keys_rate_limited`
  - `session_affinity_unavailable`
  - `key_auth_degraded`
  - `key_unusable`
  - `no_keys_for_model`
  - `no_available_provider`
  - `upstream_error`

> 注意：如果按“代码分支”统计，数量会明显更多；如果按“客户端看到的 HTTP status + code + message”统计，约 52 类更适合作为排障和告警维度。

## 2. 异常点总览

| 阶段 | 异常点 | HTTP | code | 对外 message / 说明 |
|---|---:|---:|---|---|
| middleware | 路径不存在 | 404 | `not_found` | `Endpoint not found` |
| middleware | 方法不允许 | 405 | `method_not_allowed` | `Method not allowed` |
| middleware | body 超限 | 413 | `payload_too_large` | `Request body exceeds maximum allowed size` |
| middleware | 多认证头/多认证来源 | 400 | `multiple_authorization_headers` | `Multiple authorization headers are not allowed...` |
| middleware | 网关连接数满 | 503 | `overloaded` | `Server is overloaded, please retry later` |
| middleware | panic | 500 | `internal_error` | `An internal error occurred` |
| ingress decode | JSON 非法 | 400 | `invalid_request` | `Request body is not valid JSON` |
| ingress decode | 缺 `model` / `messages` / `max_tokens` / `input` | 400 | `missing_param` | `model/messages/max_tokens/input is required` |
| ingress decode | `messages` 为空 | 400 | `invalid_param` | `messages must not be empty` |
| ingress decode | `input` 形态不支持 | 400 | `invalid_param` | `input must be a string or array of response items` |
| ingress decode | embedding batch 不支持 | 400 | `invalid_param` | `the selected embeddings model supports only a single input...` |
| ingress decode | 客户端传 `provider/model` | 400 | `invalid_model_format` | `model must be a bare model name...` |
| ingress decode | `Idempotency-Key` 格式非法 | 400 | `invalid_idempotency_key` | `Idempotency-Key must be 1-128 chars...` |
| auth | 没有 API Key | 401 | `missing_api_key` | `API key is required...` |
| auth | key 不存在/非法 | 401 | `invalid_api_key` | `Invalid API key` / `API key not found` |
| auth | key 过期 | 401 | `api_key_expired` | `API key has expired` |
| auth | key revoked | 401 | `api_key_revoked` | `API key has been revoked` |
| auth | key suspended | 403 | `key_suspended` | `API key is suspended` |
| auth | IP 不在白名单 | 403 | `ip_blocked` | `IP not in whitelist` |
| auth | key 不允许访问该模型 | 403 | `model_not_allowed` | `Model not allowed for this key` |
| auth | key policy 配置坏 | 422 | `invalid_key_policy` | `API key is configured with an invalid policy; contact platform support` |
| auth/admission | IP 预认证限流 | 429 | `ip_rate_limited` | `Too many requests from this IP address` |
| auth/admission | RPM 限流 | 429 | `rpm_exceeded` | `Requests per minute limit exceeded` |
| auth/admission | TPM 限流 | 429 | `tpm_exceeded` | `Tokens per minute limit exceeded` |
| auth/admission | 并发限流 | 429 | `concurrency_exceeded` | `Concurrency limit exceeded` |
| auth/admission | tenant 限流 | 429 | `tenant_rate_limit_exceeded` | `Tenant request rate exceeded` |
| auth/admission | limiter fail-closed | 503 | `limiter_unavailable` | `Rate limiter temporarily unavailable, please retry shortly` |
| auth/idempotency | 同一 idempotency key 对应不同 body | 409 | `idempotency_conflict` | `Idempotency key reused with different request body` |
| stream admission | SSE 全局并发满 | 429 | `sse_concurrency_limit` | `server is at SSE concurrency limit, retry shortly` |
| dispatch | dispatcher 未初始化 | 500 | `internal_error` | `An internal error occurred` |
| dispatch | rerank 已 decode/auth 但未接上游 | 501 | `rerank_dispatch_unwired` | `rerank requests are decoded and authenticated but upstream dispatch is pending...` |
| Responses contract | Stateful Responses 走到 Compatible binding | 400 | `responses_native_required` | `Stateful Responses fields require provider with api_types=["openai_responses"]...` |
| Responses contract | builtin tools 走到 Compatible binding | 400 | `responses_builtin_tools_not_supported` | `Responses builtin tools ... require provider with api_types=["openai_responses"]...` |
| Responses contract | 旧 header 被禁用 | 400 | `responses_mode_header_retired` | `X-Gateway-Responses-Mode header is retired...` |
| routing | 模型目录无此模型 | 400 | `model_not_found` | `Model not found in catalog` |
| routing | 无上游 key | 503 | `no_keys_configured` | `No upstream keys configured for model: xxx` |
| routing | 所有 key 都在 429 cooling | 503 | `keys_rate_limited` | `Service temporarily unavailable, please retry later` |
| routing | CB 打开/健康门控过滤完 | 503 | `provider_circuit_open` | `Service temporarily unavailable, please retry later` |
| routing | Responses session affinity 丢失 | 503 | `session_affinity_unavailable` | `Previous response is no longer available; please start a new turn` |
| routing | 参数不被目标 provider 支持 | 422 | `unsupported_param` | `Parameter not supported by target provider` |
| routing | tools / vision / json_mode / reasoning 等能力不匹配 | 422 | `capability_not_supported` | `Requested feature is not supported by any available route for this model` |
| routing | key 被 auth_health 标为 degraded | 503 | `key_auth_degraded` | `Upstream credentials temporarily marked unhealthy after repeated authentication failures...` |
| routing | key 不可用：disabled / decrypt_failed / empty plaintext | 503 | `key_unusable` | 匿名模式会被 scrub 成更泛化的服务不可用信息 |
| routing | key 白名单没有覆盖该模型 | 503 | `no_keys_for_model` | `No upstream keys are allow-listed for model: xxx` |
| routing | 其他候选全部过滤 | 503 | `no_available_provider` | `No available provider for model: xxx` 或更具体说明 |
| upstream transport | 没有 adapter | 503 | `upstream_error` | 匿名模式下通常是 `Service temporarily unavailable` |
| upstream transport | build request 失败 | 503 | `upstream_error` 或具体 `APIError` | 匿名模式下通常是 `Service temporarily unavailable` |
| upstream transport | DNS / TCP / TLS / connect 失败 | 503/504 | `upstream_error` | 匿名模式隐藏 URL/IP；日志里有原始错误 |
| upstream transport | 上游返回 4xx | 通常 400 | `invalid_request` | `The request was rejected as invalid`，透明模式可能透传上游 message/code |
| upstream transport | 上游 401/403 | 502 | `upstream_unavailable` 或最终全 auth rejected 为 `upstream_key_invalid` | 对客户隐藏上游凭据问题 |
| upstream transport | 上游 429 | 429 | `rpm_exceeded` | `Requests per minute limit exceeded`，带 `Retry-After` |
| upstream transport | 上游 5xx | 502 | `upstream_unavailable` | `Upstream provider is unavailable`，匿名模式为 `Service temporarily unavailable` |
| upstream transport | 上游响应体超限 | 502 | `upstream_response_too_large` | `Upstream response exceeded configured size limit` |
| upstream transport | 全部 attempt 失败且均为上游 401/403 | 502 | `upstream_key_invalid` | `Upstream rejected gateway credentials`，匿名模式隐藏 credentials |
| upstream/SSE | 无 Flusher | 500 | `internal_error` | `An internal error occurred` |
| upstream/SSE | stream connect 失败/超时 | 503/504 | `upstream_error` | 日志里 fail_code 是 `stream_connect_failed` |
| upstream/SSE | first token timeout | 504 | `upstream_error` / 内部 failure code `first_token_timeout` | 对外常规超时错误；内部可定位 TTFB |
| upstream/SSE | SSE event 单帧超限 | 502 | `upstream_error` / 内部 failure code `sse_event_oversize` | 流可能已经写出，不能总是标准 JSON |
| upstream/SSE | SSE read/write/client cancel | 可能已写 200/上游状态 | 流式中断类 | 主要靠 `disconnect_stage` / `stream_end_reason` 定位 |
| response | 跨协议响应转换失败 | 502 | `response_transform_failed` | `Failed to translate upstream response to client protocol` |
| response | 上游空错误体 | 原状态 | `upstream_error` | 504 会标内部 `upstream_timeout`，502 会标内部 `upstream_unreachable` |
| response | context length 被上游识别 | 422 | `context_length_exceeded` | `Request exceeds model context length` |
| fallback exhaustion | 没有任何可用结果 | 502/503 | `upstream_unavailable` / `provider_circuit_open` / `upstream_key_invalid` | 根据 attempt / CB / auth rejected 分类 |

## 3. 快速定位流程

### 3.1 用 request_id 串联

客户端响应里会带 `request_id`，排障第一步先用它查日志：

```bash
rg '"request_id":"<request_id>"|request_id=<request_id>|<request_id>' logs/
```

如果客户端传了 `X-Request-ID` / `X-Client-Request-ID`，同时查 `client_request_id`：

```bash
rg '"client_request_id":"<client_request_id>"|<client_request_id>' logs/
```

### 3.2 先看失败阶段

优先看事件或日志里的：

- `fail_stage`
- `fail_code`
- `status`
- `request_id`
- `client_request_id`
- `key_id`
- `provider`
- `upstream_key_id`
- `upstream_url`
- `upstream_request_id`

按 `fail_stage` 分流：

| fail_stage | 说明 | 优先查 |
|---|---|---|
| `ingress` | 请求未通过解码/入口校验 | body、path、method、auth header 数量、body size |
| `auth` | 客户 key / policy / admission 拒绝 | key 状态、IP 白名单、allowed_models、policy、rate/concurrency |
| `routing` | 没找到可用 route/key/binding | model catalog、route capability、keypool、CB、cooling、auth_health |
| `dispatch` | dispatch 入口或协议契约拒绝 | Responses Native/Compatible、rerank 是否接上游 |
| `upstream` | 已进入上游尝试 | DNS/TCP/TLS、上游 HTTP status、上游 key、fallback attempts |
| `response` | 上游有结果但响应处理失败 | adapter/parser/formatter、跨协议转换、响应体过大/空体 |
| `panic` | 网关内部 panic | `panic recovered` 日志和 stack |

## 4. 按阶段定位要点

### 4.1 ingress / decode

关键日志：

- `request_decode reject`
- `body size limit exceeded, request rejected`
- `duplicate auth header, request rejected`
- `multiple auth schemes, request rejected`
- `request_out` 且 status >= 400

常见动作：

- 对照请求 body 是否符合目标协议。
- 检查客户端是否混用了 `Authorization`、`x-api-key`、`x-goog-api-key`、`?key=`。
- 检查 LB / SDK 是否自动注入了额外认证头。
- 检查 `Content-Length` 是否超过 `limits.max_body_size`。

### 4.2 auth / admission

关键日志/字段：

- `执行认证链 reject`
- `error_code`
- `key_id`
- `matched_rate_limit_policy_ids`
- `matched_concurrency_policy_ids`
- `Retry-After`

常见动作：

- `missing_api_key` / `invalid_api_key`：查 key 是否传入、HMAC secret 是否与 publisher/admin 一致、key hash 是否存在。
- `api_key_expired` / `api_key_revoked` / `key_suspended`：查 admin/publisher 的 key 状态。
- `ip_blocked`：查 key 的 IP 白名单、LB 是否正确传递真实 IP。
- `model_not_allowed`：查 key 的 allowed_models / scope policy。
- `invalid_key_policy`：查 publisher 下发的 KeyMeta policy schema。
- `rpm_exceeded` / `tpm_exceeded` / `concurrency_exceeded`：查 policy、Redis 计数 key、窗口配置。

### 4.3 routing / planner

这是目前最需要依赖结构化 evidence 的阶段。

关键日志：

- `routing rejected`
- `all candidate keys unusable`
- `upstream: all candidates filtered before any attempt`

关键字段：

- `reason`
- `filtered_by`
- `attrs`
- `cb_skipped_count`
- `matrix_skipped_count`
- `requested_model`
- `total_keys_across_routes`
- `last_key_rejected_reason`
- `unusable_reason`
- `missing_capability`

常见动作：

| code | 排障方向 |
|---|---|
| `model_not_found` | model catalog 是否有该 logical model；alias 是否可解析 |
| `no_keys_configured` | keypool 是否给 provider/model 配了 key |
| `no_keys_for_model` | PoolKey 的 model allow-list 是否覆盖请求模型 |
| `keys_rate_limited` | key cooling 证据，通常由上游 429 触发 |
| `provider_circuit_open` | CB / recovery matrix 状态，查 CB evidence |
| `key_auth_degraded` | 上游 401/403 累积导致 runtime auth_health 标记 key 不健康 |
| `key_unusable` | admin disabled、decrypt_failed、KMS 解密失败、plaintext 为空 |
| `capability_not_supported` | route capabilities 是否声明 tools / vision / json_mode / reasoning / embeddings 等 |
| `unsupported_param` | 请求参数与目标 provider/binding 能力不匹配 |
| `session_affinity_unavailable` | previous_response_id 绑定的 provider/key 已不可用，需要客户端新开一轮 |

### 4.4 dispatch contract

重点关注 `/v1/responses`：

| code | 说明 | 处理方向 |
|---|---|---|
| `responses_native_required` | stateful 字段走到了 Compatible binding | admin/publisher 给该 provider 配置 `api_types=["openai_responses"]` 或调整 routing |
| `responses_builtin_tools_not_supported` | builtin tools 走到了 Compatible binding | 同上，需要 Native Responses binding |
| `responses_mode_header_retired` | 客户端传了已废弃 header | 客户端删除 header，Native/Compatible 由 provider binding 决定 |

### 4.5 upstream transport

关键日志：

- `attempt failed, trying fallback`
- `upstream connect failed`
- `upstream error response`
- `upstream response exceeded max bytes`
- `upstream transport: refusing to dispatch with empty plaintext`

关键字段：

- `provider`
- `upstream_key_id`
- `key_alias`
- `upstream_url`
- `upstream_api_key_masked`
- `status`
- `error`
- `timeout`
- `no_retry`
- `upstream_request_id`
- `upstream_request_id_anthropic`
- `upstream_retry_after`
- `upstream_cf_ray`
- `upstream_amz_request_id`
- `upstream_body`

常见动作：

- 503/504 且 `upstream_connect_failed`：查 DNS、TCP、TLS、base_url、代理、防火墙、上游域名可达性。
- 401/403：查上游 key 是否过期/撤销/模型无权限/供应商账号受限。
- 429：查上游 quota、key cooling、Retry-After。
- 5xx：查上游状态、供应商 request id、是否触发 CB。
- `upstream_response_too_large`：查上游响应异常、`upstream.max_response_bytes` 配置。

### 4.6 upstream SSE

关键日志：

- `SSE first-token timeout, cancelling stream`
- `SSE event exceeded max bytes; tearing stream down`
- `SSE read error, stream truncated`
- `SSE context cancelled`
- `SSE write failed (slow client / disconnect)`

关键字段：

- `stream_end_reason`
- `disconnect_stage`
- `TTFBMs`
- `provider`
- `upstream_key_id`
- `SSEMaxEventBytes`
- `FirstTokenTimeoutMs`

注意：SSE 一旦已经写出响应头/部分 chunk，就不能再回写标准 JSON 错误体。因此流式问题必须看事件和日志，不能只依赖客户端最后收到的 body。

### 4.7 response transform

关键日志：

- `cross-protocol response transform failed, returning 502`
- `response formatting failed, passing through raw body`
- `response_body`

关键字段：

- `response_transform_mode`
- `response_transform_inbound_protocol`
- `response_transform_upstream_protocol_key`
- `response_transform_provider_id`
- `inbound`
- `upstream_protocol_key`
- `provider_id`

常见动作：

- 查 provider 的 `api_type` / binding 是否和 inbound protocol 匹配。
- 查 adapter/parser/formatter 是否支持该上游响应格式。
- 查是否跨协议 fallback 到不兼容 provider。

## 5. 按 code 的排障索引

| code | 优先查什么 |
|---|---|
| `invalid_request` / `missing_param` / `invalid_param` | 请求 body、协议入口 decoder、SDK 传参 |
| `multiple_authorization_headers` | 客户端/代理是否同时传 `Authorization`、`x-api-key`、`x-goog-api-key`、`?key=` |
| `missing_api_key` / `invalid_api_key` | key 是否传入、HMAC secret 是否与 publisher/admin 一致、key hash 是否存在 |
| `api_key_expired` / `api_key_revoked` / `key_suspended` | admin/publisher 的 key 状态 |
| `ip_blocked` | key 的 IP 白名单、LB 是否正确传递真实 IP |
| `model_not_allowed` | key 的 allowed_models / scope policy |
| `invalid_key_policy` | publisher 下发的 KeyMeta policy schema |
| `rpm_exceeded` / `tpm_exceeded` / `concurrency_exceeded` | matched policy、Redis 计数 key、`Retry-After` |
| `model_not_found` | model catalog 是否有该 logical model、alias 是否可解析 |
| `no_keys_configured` | keypool 是否给 provider/model 配了 key |
| `no_keys_for_model` | PoolKey 的 model allow-list 是否覆盖请求模型 |
| `keys_rate_limited` | key cooling 证据，通常由上游 429 触发 |
| `provider_circuit_open` | CB / recovery matrix 状态，查 `cb_skipped_count`、`matrix_skipped_count`、CB evidence |
| `key_auth_degraded` | 上游 401/403 累积导致 runtime auth_health 标记 key 不健康 |
| `key_unusable` | admin disabled、decrypt_failed、KMS 解密失败、plaintext 为空 |
| `capability_not_supported` | route capabilities 是否声明 tools/vision/json_mode/reasoning/embeddings 等 |
| `unsupported_param` | 请求参数与目标 provider/binding 能力不匹配 |
| `responses_native_required` | `/v1/responses` stateful 字段需要 `api_types=["openai_responses"]` |
| `responses_builtin_tools_not_supported` | builtin tools 需要 Native Responses binding |
| `upstream_unavailable` | 上游 5xx、连接失败、全部 fallback 失败；先看 attempt 列表 |
| `upstream_key_invalid` | 网关持有的上游 key 被上游 401/403 拒绝；查 key 池、key 类型、模型授权 |
| `upstream_response_too_large` | 上游响应超过 `upstream.max_response_bytes` |
| `response_transform_failed` | 跨协议 adapter/formatter 失败，检查 provider api_type / binding / formatter |
| `upstream_error` | transport 或 response 兜底错误，必须结合内部 `fail_code` 和日志原始 error 看 |

## 6. 相关代码入口

| 模块 | 文件 |
|---|---|
| 统一错误定义 | `internal/model/errors.go` |
| middleware / 404 / 405 / body / auth header / 连接数 | `internal/ingress/middleware.go` |
| decode / auth / dispatch 入口 | `internal/ingress/server.go` |
| routing 错误映射 | `internal/dispatch/dispatch.go` |
| planner 过滤原因 | `internal/routing/errors.go`、`internal/routing/planner.go` |
| executor fallback / gate / attempt | `internal/dispatch/executor.go` |
| 非流式上游请求 | `internal/upstream/transport.go` |
| SSE 上游请求 | `internal/upstream/sse_transport.go` |
| 上游错误标准化/匿名化 | `internal/response/headers.go`、`internal/response/protocol_error.go`、`internal/response/error_sanitize.go` |
| 最终响应写出 / transform | `internal/response/responder.go` |

## 7. 整理过程中发现的问题

### 7.1 错误码体系还没有完全收敛到统一定义

`internal/model/errors.go` 已经定义了大部分标准错误，但热链路里仍有不少 inline 构造的 `APIError`：

- `ip_rate_limited`
- `sse_concurrency_limit`
- `rerank_dispatch_unwired`
- `no_keys_configured`
- `provider_circuit_open`
- `keys_rate_limited`
- `session_affinity_unavailable`
- `key_auth_degraded`
- `key_unusable`
- `no_keys_for_model`
- `no_available_provider`

影响：

- 排障文档需要从多个文件汇总，容易漏。
- 前端/admin/告警侧很难自动生成错误码字典。
- 同类错误的 message、匿名化策略、Retry-After 行为不容易统一。

建议：

- 新增一个错误码注册表，例如 `internal/model/error_catalog.go`。
- 把 inline APIError 至少收敛成构造函数，例如 `ErrNoKeysConfigured(model)`、`ErrProviderCircuitOpen(requestID)`。
- 输出一份机器可读的错误码清单，给 admin 和告警系统使用。

### 7.2 `upstream_error` 过于泛化，客户端 code 无法区分真实原因

多个不同异常最终都可能对外表现为 `upstream_error`：

- connect 失败
- stream connect 失败
- build request 失败
- no adapter
- SSE first token timeout
- SSE event oversize
- 上游空错误体

内部 `rc.MarkFailure` 有更细的 failure code，例如：

- `upstream_connect_failed`
- `stream_connect_failed`
- `build_request_failed`
- `no_adapter`
- `first_token_timeout`
- `sse_event_oversize`
- `upstream_timeout`
- `upstream_unreachable`

影响：

- 客户端或 admin 只看响应 code 时，不知道是网络、超时、adapter、SSE 还是上游空体。
- 排障强依赖 request_id 查内部日志/事件。

建议：

- 对外仍可保持匿名，但 admin/request inspector 应展示内部 `failure_code`。
- 对非敏感类可以细化客户端 code，例如：
  - `upstream_connect_failed`
  - `stream_connect_failed`
  - `first_token_timeout`
  - `sse_event_oversize`
  - `adapter_not_configured`
  - `build_request_failed`
- 如果担心泄漏供应链，可在匿名模式隐藏 message，但保留稳定 code 给内部 key/admin 使用。

### 7.3 上游 4xx 统一映射为 400 `invalid_request`，会损失状态细节

当前 `StandardizeUpstreamError` 对上游普通 4xx 统一转成：

- HTTP 400
- code `invalid_request`
- message `The request was rejected as invalid`

影响：

- 上游 404 / 422 / 400 的差异被抹平。
- 客户端视角更安全，但 admin 排障必须看 `metadata.upstream_status` 或事件。

建议：

- 客户端匿名模式可以继续统一。
- admin/request inspector 必须展示 `upstream_status`、上游 error body 摘要、上游 request id。
- 告警维度不要只按客户端 HTTP/code 聚合，要按 `upstream_status` 和 `failure_code` 聚合。

### 7.4 routing 层错误码更细，但与 admin 配置项的映射还需要产品化

routing 已经能区分：

- `no_keys_configured`
- `no_keys_for_model`
- `key_unusable`
- `key_auth_degraded`
- `keys_rate_limited`
- `provider_circuit_open`
- `capability_not_supported`
- `unsupported_param`

但这些 code 对 admin 来说还需要直接映射到可操作配置：

| code | admin 应跳转/展示 |
|---|---|
| `no_keys_configured` | provider 的 keypool 配置 |
| `no_keys_for_model` | PoolKey allowed_models / provider-model 授权关系 |
| `key_unusable` | key 状态、KMS 解密状态、decrypt_failed 原因 |
| `key_auth_degraded` | runtime auth health、最近 401/403 attempt |
| `keys_rate_limited` | key cooling 到期时间、最近 429、Retry-After |
| `provider_circuit_open` | CB scope、打开原因、恢复时间、最近失败 attempt |
| `capability_not_supported` | route capabilities / provider binding capability |

建议：

- admin 的请求详情页增加“下一步处理建议”。
- 每个错误码绑定一个 runbook action 和配置跳转链接。
- publisher/admin 发布配置时做 preflight 校验，提前发现 `no_keys_configured`、`no_keys_for_model`、capability 缺失。

### 7.5 SSE 异常天然难以通过响应体定位

SSE 一旦已经写出 headers 或部分 frame，后续错误不能再改成标准 JSON 错误体。

影响：

- 客户端可能只看到流中断，不一定看到结构化错误。
- 排障必须依赖 `stream_end_reason`、`disconnect_stage`、SSE raw body terminal event。

建议：

- admin 请求详情必须突出展示流式终止原因。
- SSE 指标需要单独维度：`first_token_timeout`、`sse_read_error`、`sse_write_failed`、`upstream_oversize_frame`、`client_disconnect`。
- 对已写出的 SSE 错误，尽量在流内补充标准 error event；补不了时至少完整落事件。

### 7.6 `rerank_dispatch_unwired` 仍在热链路暴露 501

当前 rerank 已经过 decode/auth，但 dispatch 层直接返回：

- HTTP 501
- code `rerank_dispatch_unwired`

影响：

- 如果 rerank 对外已被认为可用，会形成“入口可用但实际不可转发”的体验落差。

建议：

- 如果近期不接上游，入口层就不要暴露该 endpoint，或者 admin 标记为 disabled。
- 如果要支持，补齐 transport / adapter / formatter，并把该 code 从热链路中移除。

### 7.7 部分 503 是“配置错误”，不是“临时故障”

例如：

- `no_keys_configured`
- `no_keys_for_model`
- `key_unusable`
- `responses_native_required`
- `capability_not_supported`

这些错误不是简单重试能解决的。

影响：

- 客户端 SDK 可能按 503 做重试，造成无效重试和噪音。
- 运维告警如果只看 503，会把配置问题误判为上游容量问题。

建议：

- 告警分组必须按 `code` / `fail_stage`，不要只按 HTTP status。
- 对明显配置类错误，在 admin 里标记为 `operator_action_required`。
- 评估是否把部分配置类错误从 503 调整到 422/424/409，或者至少不设置 `Retry-After`。

## 8. 建议后续落地

1. 建一个统一错误码字典：code、HTTP、type、message、stage、是否可重试、是否配置类、admin 跳转目标。
2. admin 请求详情页展示：客户端错误 + 内部 `fail_stage/fail_code` + routing attrs + upstream attempt 列表。
3. 告警聚合从 HTTP status 升级为：`fail_stage + fail_code + provider + upstream_status`。
4. publisher/admin 发布前做静态 preflight：模型有 route、route 有 key、key 允许模型、capability 覆盖请求能力、Responses Native binding 是否满足。
5. 对 `upstream_error` 做进一步拆分，至少在 admin 侧不能只显示泛化 code。
