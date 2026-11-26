# 网关商业定位下的信息披露差距分析

日期：2026-06-01  
范围：网关客户侧响应、错误码、错误消息、响应 header、`/v1/models`、disclosure policy。  
商业定位：网关作为统一模型服务入口，通过多上游/多 key/多协议适配实现稳定性和成本优化；客户购买的是我们的统一模型服务，不应感知背后的供应链、采购、路由、keypool、provider、binding 等内部结构。

## 1. 结论

当前代码 **没有完全符合** “网关赚差价 / 统一模型服务 / 供应链不可见” 的商业定位。

当前状态可以概括为：

- 已经具备较好的 **anonymized disclosure 基础设施**，默认会隐藏 provider、upstream status、upstream raw body，并对错误 message 和 metadata 做过滤。
- 但仍存在多个客户可见泄漏面：
  - error code 原样暴露 `upstream` / `provider` / `key` / `binding` 语义。
  - 成功响应 header 默认暴露 routing / fallback / token source / gateway 适配信息。
  - `/v1/models` 的 `owned_by` 可能暴露原始 vendor 或 provider_id。
  - 部分 APIError message 源头就是内部运维语义，目前依赖 sanitizer 兜底。
  - debug / transparent disclosure mode 如果误配到生产客户流量，会直接暴露供应链。

因此，当前更像是：

```text
技术上有匿名化防护，但商业上还没有完成产品化隔离。
```

如果目标是“客户只感知我们提供的统一模型 API，不知道背后供应链”，需要继续做 public/internal 双层错误体系和响应 header 收敛。

## 2. 商业定位下的信息披露原则

### 2.1 客户应该看到什么

客户侧响应只应该表达：

- 请求是否格式正确。
- 客户 key 是否有效、是否有权限。
- 客户是否触发限流。
- 请求的模型/能力是否对客户产品可用。
- 服务是否暂时不可用。
- 是否超时。
- 用于支持排障的 `request_id`。

客户不需要知道：

- 背后是哪家 provider。
- 是否走了 fallback。
- 选路策略是什么。
- 哪把上游 key 被用了。
- keypool 是否有库存。
- KMS 是否解密失败。
- 上游原始状态码和原始错误体。
- 是 Native / Compatible / binding / api_type 哪种实现。

### 2.2 内部应该保留什么

内部 admin / request inspector / events / logs 应保留完整诊断信息：

- `fail_stage`
- `fail_code`
- `provider_id`
- `upstream_key_id`
- `key_alias`
- `upstream_url`
- `upstream_status`
- `upstream_request_id`
- `routing_strategy`
- `fallback_chain`
- `cb_skipped_count`
- `matrix_skipped_count`
- `unusable_reason`
- `resolved_api_type`
- `binding`
- `response_transform_mode`

但这些必须只存在于内部观测面，不进入普通客户响应。

## 3. 当前已经符合的部分

### 3.1 默认 disclosure 是 anonymized

`DisclosurePolicy.Resolve()` 默认和未知 mode 都返回 `AnonymizedDisclosure`。

相关代码：

- `internal/configsync/disclosure.go`
- `internal/response/responder.go`

默认行为：

- 不暴露 provider name。
- 不暴露 upstream status。
- 不暴露 upstream raw body。
- 不暴露 actual upstream model。
- 不透传 system_fingerprint。
- response body 的 `model` 默认回写 logical model。

符合商业定位。

### 3.2 错误 message 有统一 sanitize

`WriteProtocolError` 会走统一出口：

- `SanitizeErrorMessage`
- `SanitizeErrorMetadata`

默认 anonymized 下：

- message 命中已知 code 时使用安全文案。
- 5xx 未知错误统一变成 `Service temporarily unavailable`。
- 4xx message 如果包含 `upstream` / `provider` / `vendor` 等泄漏词，会降级成 status-class generic message。
- metadata 默认 deny-by-default，只保留少量客户可操作字段。

相关代码：

- `internal/response/error_sanitize.go`
- `internal/response/protocol_error.go`

符合方向。

### 3.3 provider header 已 gated

`X-Provider` 只有 `ExposeProviderName=true` 才会写出。

相关代码：

- `internal/response/headers.go`

符合商业定位。

### 3.4 成功响应体已有 disclosure filter

非流式和 SSE 都会对响应体做 disclosure filter：

- 去除 `system_fingerprint`。
- 按 disclosure policy 重写 `model` 字段。
- SSE 通过 `SSEDisclosureWriter` 逐 chunk 处理。

相关代码：

- `internal/response/disclosure_filter.go`
- `internal/response/sse_disclosure_writer.go`
- `internal/response/responder.go`

基本符合商业定位。

## 4. 差距总览

| 编号 | 差距 | 当前表现 | 商业风险 | 优先级 |
|---|---|---|---|---|
| G1 | error code 原样暴露内部架构 | `upstream_*` / `provider_circuit_open` / `key_unusable` 等直接给客户 | 客户知道背后是多上游、多 key、多 provider 架构 | P0 |
| G2 | 成功响应 header 暴露路由/fallback/网关信息 | `X-Routing-Strategy`、`X-Fallback-Count`、`X-Token-Source` 默认输出 | 客户知道有选路、fallback、usage 来源差异 | P0 |
| G3 | `/v1/models owned_by` 可能暴露 vendor/provider_id | `owned_by` 使用 route.OwnedBy 或 ProviderID | 直接暴露供应商或内部 provider 命名 | P0 |
| G4 | 部分 public message 源头是内部运维语义 | `Upstream keys... KMS decrypt... api_types... binding...` | 一旦 sanitizer 绕过或 debug 误开，会泄漏 | P1 |
| G5 | Responses 错误暴露 binding/api_type/Compatible | code/message 带 `responses_native_required`、`provider.api_types` | 客户感知内部协议适配结构 | P1 |
| G6 | debug/transparent 模式缺生产隔离 | 全局 mode 可打开 provider/raw/upstream 信息 | 误配即全量泄漏供应链 | P1 |
| G7 | `X-Model-ID` 可能暴露 fallback 后实际 logical model | 默认写 `ActualModel` 优先 | 客户可能知道请求模型被替换 | P2，取决于产品策略 |
| G8 | admin/request inspector 与客户响应尚未形成显式双层模型 | 当前靠 APIError + sanitizer | 难以稳定保证客户侧干净、内部侧可诊断 | P0 |


## 4.1 问题与解决方案矩阵

| 问题 | 根因 | 解决方案 | 改造点 | 优先级 |
|---|---|---|---|---|
| 客户侧 error code 暴露 `upstream` / `provider` / `key` / `binding` | `SanitizeErrorMessage` 只改 message，不改 code | 引入 public/internal 双层错误码；客户响应用 public code，内部事件保留 fail_code | `internal/response/public_error.go`、`WriteProtocolError`、`Responder.WriteError` | P0 |
| 成功响应默认暴露路由/fallback/token-source/gateway header | `WriteResponseHeaders` 无条件写诊断 header | 默认 anonymized 下只保留必要协议 header；诊断 header 仅 debug/admin 可见 | `internal/response/headers.go` | P0 |
| `/v1/models owned_by` 暴露 vendor/provider_id | `handleModels` 使用 route.OwnedBy 或 ProviderID | 默认 `owned_by` 固定为自有品牌或 `system`；debug 才展示真实 owner | `internal/ingress/server.go` | P0 |
| APIError 源头 message 是内部运维语义 | APIError 同时承载 public 响应和 internal 诊断 | APIError 默认 message 改 public-safe；内部细节写入 FailureAttrs / DecisionStep / logs | `internal/model/errors.go`、`internal/dispatch/dispatch.go` | P1 |
| Responses 错误暴露 `api_types` / `binding` / `Compatible` | 客户文案直接引用内部 binding 设计 | 客户侧统一映射为 `capability_not_supported`；内部保留 `responses_native_required` | `internal/model/errors.go`、public error mapper | P1 |
| debug/transparent 误配会全量泄漏供应链 | disclosure mode 是全局配置，缺少生产保护 | 生产禁止全局 debug/transparent；debug 信息走 admin request inspector | `internal/configsync/disclosure.go`、platform config apply | P1 |
| `X-Model-ID` 可能暴露 fallback 后实际 logical model | header 默认取 ActualModel 优先 | 产品决策：严格隐藏则 echo requested model；debug/admin 才展示 actual model | `internal/response/headers.go` | P2 |
| 收敛客户响应后 admin 排障信息可能不足 | 当前内部诊断散落在日志/事件 | admin request inspector 展示 public error + internal failure + attempts + action | admin + event schema | P1 |

### 4.2 P0 解决方案细化

#### 4.2.1 Public/Internal 双层错误码

目标：客户响应不出现内部架构词，内部排障不丢细节。

新增映射层：

```go
// internal/response/public_error.go
func PublicAPIError(apiErr *model.APIError, rc *model.RequestContext, d configsync.ResolvedDisclosure) *model.APIError
```

建议规则：

- `d.ExposeUpstreamStatus=true` 时可保持现有 debug 行为，但普通客户永远走 public code。
- `apiErr.Code` 映射为客户侧稳定 code。
- `rc.FailureCode` / `apiErr.Code` 原值写入内部事件，不进客户响应。
- `metadata` 继续 deny-by-default。

核心映射：

| internal code | public code | public message | 是否可重试 |
|---|---|---|---|
| `upstream_unavailable` | `service_unavailable` | `Service temporarily unavailable` | 是 |
| `upstream_key_invalid` | `service_unavailable` | `Service temporarily unavailable` | 否，需运维处理 |
| `provider_circuit_open` | `service_unavailable` | `Service temporarily unavailable, please retry later` | 是 |
| `keys_rate_limited` | `service_unavailable` | `Service temporarily unavailable, please retry later` | 是 |
| `no_keys_configured` | `model_unavailable` | `Service not configured for this model` | 否，需运维处理 |
| `no_keys_for_model` | `model_unavailable` | `Service not configured for this model` | 否，需运维处理 |
| `key_unusable` | `service_unavailable` | `Service temporarily unavailable` | 否，需运维处理 |
| `key_auth_degraded` | `service_unavailable` | `Service temporarily unavailable` | 可能自动恢复 |
| `upstream_timeout` | `request_timeout` | `Request timed out` | 可重试 |
| `upstream_ttfb_timeout` | `request_timeout` | `Request timed out` | 可重试 |
| `upstream_stream_timeout` | `request_timeout` | `Request timed out` | 可重试 |
| `upstream_response_too_large` | `response_too_large` | `Response exceeded size limit` | 否，需调整请求 |
| `responses_native_required` | `capability_not_supported` | `This model does not support the requested feature` | 否 |
| `responses_builtin_tools_not_supported` | `capability_not_supported` | `This model does not support the requested tool feature` | 否 |
| `response_transform_failed` | `service_unavailable` | `Service temporarily unavailable` | 否，需运维处理 |
| `no_adapter` / `build_request_failed` | `service_unavailable` | `Service temporarily unavailable` | 否，需运维处理 |

验收：普通客户响应中 `error.code` 不得包含：

```text
upstream
provider
key
binding
gateway
circuit
transform
```

#### 4.2.2 收敛成功响应 header

目标：成功路径也不能泄漏供应链与路由策略。

默认 anonymized 下建议只保留：

```text
X-Request-ID
Request-Id                 // Anthropic 兼容
X-Client-Request-ID
Retry-After
X-RateLimit-Limit-RPM      // 客户自身配额，可保留
X-RateLimit-Remaining-RPM
X-RateLimit-Limit-TPM
X-RateLimit-Remaining-TPM
```

默认关闭：

```text
X-Routing-Strategy
X-Routing-Reason
X-Fallback-Count
X-Token-Source
X-Gateway-Dropped-Tools
X-Upstream-Request-ID
X-Provider
X-Gateway-Actual-Model
X-Gateway-Stream-End-Reason
X-Gateway-Native-Finish-Reason
X-Gateway-Response-Transform-Mode
X-Gateway-Upstream-Protocol
```

建议实现：

```go
func WriteResponseHeaders(w http.ResponseWriter, rc *model.RequestContext, d configsync.ResolvedDisclosure) {
    writePublicHeaders(w, rc, d)
    if d.ExposeProviderName || d.ExposeUpstreamStatus {
        writeDiagnosticHeaders(w, rc, d)
    }
}
```

验收：anonymized 响应 header 不出现 `Routing` / `Fallback` / `Gateway` / `Provider` / `Upstream`。

#### 4.2.3 `/v1/models` owner 品牌化

目标：模型列表不暴露真实上游或内部 provider_id。

默认：

```json
{
  "id": "gpt-4o",
  "object": "model",
  "owned_by": "codesphere"
}
```

或中性值：

```json
"owned_by": "system"
```

debug/admin 才展示：

```json
"owned_by": "openai"
```

建议配置项：

```yaml
public_brand_owner: codesphere
```

如没有配置，默认 `system`。

### 4.3 P1 解决方案细化

#### 4.3.1 源头 message public-safe

目标：即使 sanitizer 被绕过，默认 APIError message 也不暴露供应链。

改造原则：

- `APIError.Message` 是客户侧文案。
- 内部原因进入 `FailureMessage` / `FailureRejectAttrs` / logs / events。

建议替换：

| 当前 | 替换为 |
|---|---|
| `Upstream provider is unavailable` | `Service temporarily unavailable` |
| `Upstream rejected gateway credentials` | `Service temporarily unavailable` |
| `Request to upstream timed out` | `Request timed out` |
| `Upstream first token timeout` | `Request timed out` |
| `Upstream streaming timeout` | `Request timed out` |
| `Failed to translate upstream response to client protocol` | `Failed to process service response` |
| `Parameter not supported by target provider` | `Parameter not supported by this model` |
| `Stateful Responses fields require provider with api_types...` | `This model does not support the requested Responses feature` |
| `No upstream keys configured for model...` | `Service not configured for this model` |
| `Upstream keys for this model are not usable...` | `Service temporarily unavailable` |

#### 4.3.2 debug/transparent 生产保护

目标：debug 能用，但不能误伤客户流量。

建议三层保护：

1. **配置保护**：生产环境拒绝或高危告警 `disclosure.mode=debug|transparent`。
2. **身份保护**：只有 admin/internal key 可以请求 debug disclosure。
3. **审计保护**：每次 debug disclosure 生效都写安全审计事件。

推荐目标：全局永远 anonymized，debug 信息通过 admin request inspector 查询，不通过客户响应透出。

#### 4.3.3 admin request inspector 补偿内部可观测性

客户侧收敛后，admin 必须看到内部细节。

请求详情页建议结构：

```text
客户响应
- http_status
- public_code
- public_message
- request_id

内部失败
- fail_stage
- fail_code
- failure_message
- retryable
- operator_action_required

路由诊断
- requested_model
- resolved_model
- routing_strategy
- filtered_by
- reject_attrs
- fallback_chain

上游尝试
- provider_id
- upstream_key_id
- upstream_status
- latency_ms
- upstream_request_id
- error_class

建议动作
- 跳转 provider 配置
- 跳转 keypool
- 查看 CB 状态
- 查看 KMS/decrypt 状态
```

### 4.4 开发任务拆分

| 任务 | 内容 | 文件/模块 | 验收 |
|---|---|---|---|
| T1 | 新增 public error mapper | `internal/response/public_error.go` | 客户 code 不含内部词 |
| T2 | 接入错误写出路径 | `protocol_error.go`、`responder.go` | 所有协议错误 envelope 生效 |
| T3 | header 诊断信息 gated | `headers.go` | anonymized 成功响应无 routing/fallback/gateway header |
| T4 | `/v1/models owned_by` 品牌化 | `ingress/server.go` | 默认 owned_by 不等于 vendor/provider_id |
| T5 | APIError message public-safe | `model/errors.go`、`dispatch.go` | 源头 message 不含 upstream/provider/key/KMS/binding |
| T6 | debug/transparent 生产保护 | configsync/platform apply | 生产误配会拒绝或告警 |
| T7 | admin request inspector 展示内部诊断 | admin + event | 客户收敛后不影响排障 |
| T8 | disclosure regression tests | response/ingress/dispatch tests | 黑名单词断言通过 |

### 4.5 回归测试清单

普通客户 anonymized 模式下断言：

- `error.code` 不含 `upstream|provider|key|binding|gateway|circuit|transform`。
- `error.message` 不含 `upstream|provider|vendor|keypool|KMS|api_types|Compatible|binding`。
- response header 不含 `X-Routing-*`、`X-Fallback-*`、`X-Token-Source`、`X-Gateway-*`、`X-Provider`、`X-Upstream-*`。
- `/v1/models.data[].owned_by` 不等于真实 provider/vendor。
- SSE chunk 不含 upstream model / system_fingerprint / gateway diagnostic。
- admin/event 中仍能查到 internal fail_code 和诊断 attrs。


## 5. 详细差距分析

### 5.1 G1：客户侧 error code 泄漏内部架构

当前 sanitizer 只改 message，不改 code/type/status。

这意味着客户仍可能看到：

```text
upstream_unavailable
upstream_key_invalid
upstream_response_too_large
upstream_timeout
upstream_ttfb_timeout
upstream_stream_timeout
provider_circuit_open
no_keys_configured
keys_rate_limited
key_auth_degraded
key_unusable
no_keys_for_model
responses_native_required
responses_builtin_tools_not_supported
response_transform_failed
```

这些 code 对内部排障非常有价值，但对客户响应来说泄漏了：

- 背后存在 upstream。
- 背后存在 provider。
- 背后存在上游 key 和 keypool。
- 背后有 circuit breaker / cooling / auth health。
- 背后有 binding / transform / api_type。

典型代码：

- `internal/model/errors.go`
- `internal/dispatch/dispatch.go`
- `internal/response/error_sanitize.go`

#### 风险

即使 message 已经变成 `Service temporarily unavailable`，客户仍可通过 code 判断供应链结构。例如：

```json
{
  "error": {
    "message": "Service temporarily unavailable",
    "code": "upstream_key_invalid"
  }
}
```

这会让客户知道：

- 他自己的 key 没问题；
- 是网关背后的上游 key 有问题；
- 平台是转发/聚合架构，而不是自有统一服务。

#### 建议

增加 public/internal 双层错误码：

- 客户响应使用 `public_code`。
- 内部事件和 admin 使用 `fail_code`。

建议映射：

| internal code | public code | public message |
|---|---|---|
| `upstream_unavailable` | `service_unavailable` | `Service temporarily unavailable` |
| `upstream_key_invalid` | `service_unavailable` | `Service temporarily unavailable` |
| `upstream_response_too_large` | `response_too_large` | `Response exceeded size limit` |
| `upstream_timeout` | `request_timeout` | `Request timed out` |
| `upstream_ttfb_timeout` | `request_timeout` | `Request timed out` |
| `upstream_stream_timeout` | `request_timeout` | `Request timed out` |
| `provider_circuit_open` | `service_unavailable` | `Service temporarily unavailable, please retry later` |
| `keys_rate_limited` | `service_unavailable` | `Service temporarily unavailable, please retry later` |
| `no_keys_configured` | `model_unavailable` | `Service not configured for this model` |
| `no_keys_for_model` | `model_unavailable` | `Service not configured for this model` |
| `key_unusable` | `service_unavailable` | `Service temporarily unavailable` |
| `key_auth_degraded` | `service_unavailable` | `Service temporarily unavailable` |
| `responses_native_required` | `capability_not_supported` | `This model does not support the requested feature` |
| `responses_builtin_tools_not_supported` | `capability_not_supported` | `This model does not support the requested tool feature` |
| `response_transform_failed` | `service_unavailable` | `Service temporarily unavailable` |

### 5.2 G2：成功响应 header 暴露路由/fallback/网关信息

当前 `WriteResponseHeaders` 默认会写：

```text
X-Routing-Strategy
X-Routing-Reason
X-Fallback-Count
X-Token-Source
X-Gateway-Dropped-Tools
```

相关代码：

- `internal/response/headers.go`

这些 header 即使在成功响应里也会暴露内部机制。

#### 风险

| header | 泄漏内容 |
|---|---|
| `X-Routing-Strategy` | 暴露内部选路策略，例如 priority / weight / latency / cost |
| `X-Routing-Reason` | 暴露策略来源，例如 request_header / platform_default / planner_default |
| `X-Fallback-Count` | 明确告诉客户发生了 fallback，背后有多个供应源 |
| `X-Token-Source` | 暴露 token 是否来自 provider 或估算，客户可推断上游 usage 质量 |
| `X-Gateway-Dropped-Tools` | 直接出现 Gateway，并暴露兼容层丢弃工具能力 |

这些都不是客户完成业务调用必须知道的信息。

#### 建议

默认 anonymized 下不写这些 header。只在 debug/admin/transparent 模式下开放。

建议分类：

| header | 默认客户响应 | debug/admin |
|---|---|---|
| `X-Routing-Strategy` | 不写 | 可写 |
| `X-Routing-Reason` | 不写 | 可写 |
| `X-Fallback-Count` | 不写 | 可写 |
| `X-Token-Source` | 不写 | 可写或 admin inspector 展示 |
| `X-Gateway-Dropped-Tools` | 不写 | 可写；客户侧可用产品化 warning 替代 |
| `X-Upstream-Request-ID` | 不写 | 可写 |
| `X-Provider` | 不写 | 可写 |
| `X-Gateway-*` diagnostic | 不写 | 可写 |

建议实现：

```go
if d.ExposeUpstreamStatus || d.ExposeProviderName {
    // routing/fallback/token-source/gateway diagnostic headers
}
```

或者新增更精细 disclosure flags：

```go
ExposeRoutingDiagnostics
ExposeBillingDiagnostics
ExposeCompatibilityDiagnostics
```

### 5.3 G3：`/v1/models` 暴露 vendor/provider_id

当前 `/v1/models` 的 `owned_by` 使用：

```go
if v := routes[0].OwnedBy; v != "" {
    entry.OwnedBy = v
} else {
    entry.OwnedBy = routes[0].ProviderID
}
```

相关代码：

- `internal/ingress/server.go`

#### 风险

客户调用 `/v1/models` 可能看到：

```json
{
  "id": "xxx",
  "owned_by": "openai"
}
```

或者：

```json
{
  "id": "xxx",
  "owned_by": "zhipu-prod"
}
```

这会直接暴露：

- 原始供应商；
- 内部 provider_id 命名；
- 平台模型与真实供应链的关系。

#### 建议

默认 owned_by 固定为平台自有品牌或中性值：

```json
"owned_by": "system"
```

或：

```json
"owned_by": "codesphere"
```

仅 debug/transparent 模式允许显示真实 `OwnedBy` / `ProviderID`。

### 5.4 G4：部分 APIError message 源头是内部运维语义

当前多处 APIError message 直接写内部语义，例如：

```text
No upstream keys configured for model
Upstream credentials temporarily marked unhealthy
Upstream keys for this model are not usable (... KMS decrypt)
No upstream keys are allow-listed for model
```

相关代码：

- `internal/dispatch/dispatch.go`
- `internal/model/errors.go`

虽然 anonymized 模式下会被 sanitize，但源头 message 不应承担内部诊断职责。

#### 风险

- debug/transparent 模式会直接透出。
- 未来新增错误路径如果绕过 `WriteProtocolError`，可能泄漏。
- APIError 作为公共响应对象和内部诊断对象混用，边界不清。

#### 建议

将 APIError 默认 message 改为 public-safe：

| 当前 message | public-safe message |
|---|---|
| `No upstream keys configured for model: xxx` | `Service not configured for this model` |
| `Upstream credentials temporarily marked unhealthy...` | `Service temporarily unavailable` |
| `Upstream keys for this model are not usable... KMS decrypt` | `Service temporarily unavailable` |
| `No upstream keys are allow-listed for model: xxx` | `Service not configured for this model` |
| `Upstream provider is unavailable` | `Service temporarily unavailable` |
| `Upstream rejected gateway credentials` | `Service temporarily unavailable` |
| `Request to upstream timed out` | `Request timed out` |

内部详细原因放在：

- `rc.FailureMessage`
- `rc.FailureRejectAttrs`
- `RequestEvent.Error`
- `DecisionStep.Attrs`
- admin request inspector
- logs

### 5.5 G5：Responses 错误暴露 binding/api_type/Compatible

当前 Responses 相关错误 message 带有：

```text
provider with api_types=["openai_responses"]
current binding only supports Compatible
Native passthrough is configured via provider.api_types
```

相关代码：

- `internal/model/errors.go`
- `internal/dispatch/dispatch.go`

#### 风险

客户会知道：

- 网关背后有 provider 配置；
- 有 `api_types`；
- 有 Native / Compatible 两种内部模式；
- 有 binding / passthrough / translator。

#### 建议

客户侧只表达产品能力不支持：

```text
This model does not support the requested Responses feature.
```

或：

```text
This model does not support server-side tools.
```

内部保留：

```json
{
  "fail_code": "responses_native_required",
  "resolved_api_type": "openai_chat_completions",
  "required_api_type": "openai_responses",
  "provider_id": "xxx",
  "binding": "xxx"
}
```

### 5.6 G6：debug/transparent 模式缺生产隔离

当前 disclosure presets 中：

```text
debug / transparent:
- ExposeProviderName = true
- ExposeUpstreamStatus = true
- ExposeUpstreamRawBody = true
- ExposeActualModel = true
- PassThroughSystemFingerprint = true
- ModelFieldStrategy = echo_upstream
```

相关代码：

- `internal/configsync/disclosure.go`

#### 风险

如果全局配置误设为 debug/transparent，普通客户会看到完整供应链信息。

#### 建议

- 生产环境禁止全局 `debug` / `transparent`。
- 或只允许 admin/internal key 触发 debug disclosure。
- 平台配置加载时，如果生产环境检测到 `debug` / `transparent`，打高危告警或拒绝应用。
- 更推荐：全局永远 anonymized；debug 信息通过 admin request inspector 查询，不通过客户响应透出。

### 5.7 G7：`X-Model-ID` 可能暴露 fallback 后实际 logical model

当前 `X-Model-ID` 使用 logical model，不暴露 upstream wire model，这是安全改进。  
但如果跨模型 fallback 后 `ActualModel` 与 `RequestedModel` 不同，则客户可看到模型被替换。

相关代码：

- `internal/response/headers.go`

#### 风险

客户请求：

```text
gpt-4o
```

响应 header 可能显示：

```text
X-Model-ID: glm-4-plus
```

客户会知道平台做了模型替换。

#### 建议

取决于产品策略：

- 如果平台承诺“等价模型自动兜底”，可以保留，但应在产品协议中说明。
- 如果平台希望完全隐藏供应调度，则默认 `X-Model-ID` echo requested model；actual logical model 只给 admin/debug。

### 5.8 G8：客户响应与内部诊断尚未形成显式双层模型

当前 `APIError` 同时承担：

- 客户响应对象；
- 内部错误分类对象；
- 运维诊断载体。

再通过 sanitizer 在最后出口改写。

#### 风险

- 新增错误点时容易把内部 message/code 放进 public APIError。
- sanitizer 只能兜底 message/metadata，不能解决 code 语义泄漏。
- admin 需要细粒度错误，客户需要产品化错误，两者天然不是同一个对象。

#### 建议

建立显式双层模型：

```go
type InternalFailure struct {
    Stage string
    Code string
    Message string
    Attrs map[string]any
}

type PublicError struct {
    HTTPStatus int
    Type string
    Code string
    Message string
    Param string
    RetryAfter int
}
```

响应写出流程：

```text
internal failure -> public error mapping -> protocol envelope -> client
                 -> full internal event/log/admin inspector
```

## 6. 建议目标状态

### 6.1 客户侧错误码集合

客户侧 code 应该少而稳定，产品化命名，不出现 `upstream` / `provider` / `key` / `binding` / `gateway`。

建议集合：

```text
invalid_request
missing_param
invalid_param
authentication_failed
permission_denied
rate_limit_exceeded
model_not_found
model_unavailable
capability_not_supported
service_unavailable
request_timeout
response_too_large
internal_error
idempotency_conflict
payload_too_large
method_not_allowed
not_found
```

### 6.2 内部 fail_code 集合

内部继续保留细粒度：

```text
upstream_unavailable
upstream_key_invalid
upstream_connect_failed
stream_connect_failed
first_token_timeout
sse_event_oversize
provider_circuit_open
keys_rate_limited
no_keys_configured
no_keys_for_model
key_unusable
key_auth_degraded
responses_native_required
responses_builtin_tools_not_supported
response_transform_failed
build_request_failed
no_adapter
```

### 6.3 客户响应示例

客户看到：

```json
{
  "error": {
    "message": "Service temporarily unavailable",
    "type": "server_error",
    "code": "service_unavailable",
    "request_id": "gw_xxx"
  }
}
```

admin 看到：

```json
{
  "request_id": "gw_xxx",
  "public_code": "service_unavailable",
  "fail_stage": "routing",
  "fail_code": "key_unusable",
  "provider_id": "zhipu-prod",
  "upstream_key_id": "pk_xxx",
  "unusable_reason": "decrypt_failed",
  "action": "检查 provider key 状态和 KMS 解密"
}
```

## 7. 落地方案

### 7.1 P0：新增 public error mapper

新增模块建议：

```text
internal/response/public_error.go
```

职责：

- 输入内部 `APIError` / `RequestContext.FailureCode`。
- 输出客户可见 `APIError`。
- 在 anonymized 模式下同时改写 `Code` 和 `Message`。
- debug/admin 模式下可保留内部 code，但建议普通客户永远 public code。

伪代码：

```go
func PublicAPIError(apiErr *model.APIError, rc *model.RequestContext, d configsync.ResolvedDisclosure) *model.APIError {
    if apiErr == nil {
        return nil
    }
    if d.ExposeUpstreamStatus {
        return apiErr
    }
    mapped := mapInternalCodeToPublic(apiErr.Code, apiErr.HTTPStatus)
    out := *apiErr
    out.Code = mapped.Code
    out.Message = mapped.Message
    out.Type = mapped.Type
    return &out
}
```

接入点：

- `WriteProtocolError`
- `Responder.WriteError`
- `Responder.WriteResult` upstream error path

### 7.2 P0：收敛默认响应 header

修改 `WriteResponseHeaders`：

默认只保留：

```text
X-Request-ID
Request-Id      // Anthropic 兼容，可保留内部 request id
X-Client-Request-ID
Retry-After
X-RateLimit-*   // 客户自身限流信息，可保留
```

默认移除或 gate：

```text
X-Model-ID
X-Routing-Strategy
X-Routing-Reason
X-Fallback-Count
X-Token-Source
X-Gateway-Dropped-Tools
X-Upstream-Request-ID
X-Provider
X-Gateway-Actual-Model
X-Gateway-* diagnostic
```

建议：

- `X-Model-ID` 是否保留需产品决策；如保留，默认 echo requested model，不暴露 actual fallback model。
- routing/fallback/token-source/gateway diagnostics 全部 gated。

### 7.3 P0：修改 `/v1/models owned_by`

默认：

```go
entry.OwnedBy = "system"
```

或配置：

```go
entry.OwnedBy = cfg.PublicBrandOwner
```

debug/transparent 才允许：

```go
entry.OwnedBy = routes[0].OwnedBy or routes[0].ProviderID
```

### 7.4 P1：源头 message 改 public-safe

将以下 message 改成安全表达：

| 位置 | 当前 | 建议 |
|---|---|---|
| `ErrUpstreamUnavailable` | `Upstream provider is unavailable` | `Service temporarily unavailable` |
| `ErrUpstreamKeyInvalid` | `Upstream rejected gateway credentials` | `Service temporarily unavailable` |
| `ErrUpstreamTimeout` | `Request to upstream timed out` | `Request timed out` |
| `ErrUpstreamTTFBTimeout` | `Upstream first token timeout` | `First token timed out` 或 `Request timed out` |
| `ErrUpstreamStreamTimeout` | `Upstream streaming timeout` | `Streaming response timed out` |
| `ErrUnsupportedParam` | `Parameter not supported by target provider` | `Parameter not supported by this model` |
| `ErrResponseTransformFailed` | `Failed to translate upstream response to client protocol` | `Failed to process service response` |
| inline `no_keys_configured` | `No upstream keys configured...` | `Service not configured for this model` |
| inline `key_unusable` | `Upstream keys... KMS decrypt` | `Service temporarily unavailable` |
| inline `no_keys_for_model` | `No upstream keys are allow-listed...` | `Service not configured for this model` |

内部详细诊断不丢，移动到 event attrs/logs/admin inspector。

### 7.5 P1：debug/transparent 生产保护

建议策略：

- 生产环境禁止全局 `debug` / `transparent`。
- 或仅 admin/internal API key 可请求 debug disclosure。
- 平台配置下发时增加校验：

```text
if env == production && disclosure.mode in [debug, transparent] {
    reject or high severity alert
}
```

### 7.6 P1：admin request inspector 补齐内部诊断

客户侧收敛后，admin 必须能看到完整内部诊断，否则排障效率下降。

请求详情页建议展示：

- 客户响应：HTTP/status/public code/public message。
- 内部失败：fail_stage/fail_code/failure_message。
- routing：reason/filtered_by/attrs/fallback_chain/candidates。
- upstream attempts：provider/upstream_key/status/latency/error_class/upstream_request_id。
- response transform：inbound/upstream_protocol/transform_mode。
- 建议动作：按 fail_code 映射到 admin 配置页。

## 8. 验收标准

### 8.1 客户响应不得出现的词

普通客户响应 body/header 中不得出现：

```text
upstream
provider
vendor
gateway
binding
api_type
Compatible
Native passthrough
keypool
upstream key
KMS
circuit
fallback
routing strategy
transform
relay
```

例外：

- `X-Request-ID` 中的 request id 可以保留。
- 产品明确公开的模型名可以保留。
- 客户自己传入的 request id 可以 echo。

### 8.2 自动化测试建议

新增 disclosure regression tests：

1. routing error anonymized：`provider_circuit_open` 内部失败时，客户 code/message/header 不含 provider/upstream/key/circuit。
2. key unusable anonymized：内部 `key_unusable`，客户只看到 `service_unavailable`。
3. upstream 401/403：内部 `upstream_key_invalid`，客户只看到 `service_unavailable`。
4. Responses native required：客户看到 `capability_not_supported`，不出现 `api_types` / `binding` / `Compatible`。
5. success headers anonymized：不出现 `X-Routing-*`、`X-Fallback-Count`、`X-Token-Source`、`X-Gateway-*`、`X-Provider`、`X-Upstream-Request-ID`。
6. `/v1/models` anonymized：`owned_by` 不等于 provider id / vendor id。
7. SSE anonymized：chunk 不含 upstream model / system_fingerprint / gateway diagnostic。
8. debug/admin inspector：内部 fail_code 和 attrs 仍完整可见。

## 9. 推荐实施顺序

1. **P0-1：新增 public error code mapper**，先解决 code 泄漏。
2. **P0-2：gate 成功响应诊断 header**，先解决成功路径泄漏。
3. **P0-3：修 `/v1/models owned_by`**，先解决模型列表泄漏。
4. **P1-1：把 APIError 源头 message 改 public-safe**，降低绕过 sanitizer 风险。
5. **P1-2：debug/transparent 增加生产保护**。
6. **P1-3：admin request inspector 补齐内部诊断字段和跳转动作**。
7. **P1-4：补 disclosure regression 测试矩阵**。

## 10. 最终目标

最终客户看到的是稳定、产品化、供应链不可见的错误：

```json
{
  "error": {
    "message": "Service temporarily unavailable",
    "type": "server_error",
    "code": "service_unavailable",
    "request_id": "gw_xxx"
  }
}
```

内部仍保留完整诊断：

```json
{
  "request_id": "gw_xxx",
  "public_code": "service_unavailable",
  "fail_stage": "routing",
  "fail_code": "provider_circuit_open",
  "provider_id": "p_xxx",
  "upstream_key_id": "k_xxx",
  "cb_scope": "key_route",
  "last_error_class": "transient_server",
  "action": "查看 provider/key/model 维度 CB 状态和最近 upstream attempts"
}
```

这样才能同时满足：

- 客户侧：统一模型服务体验，不暴露赚差价供应链。
- 运维侧：内部诊断信息完整，能快速定位。
- 产品侧：错误码稳定，后续可做文档、SDK、告警和 admin 跳转。
