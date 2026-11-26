# Gateway 字段治理热链路设计

日期：2026-05-25

适用仓库：`tokenplatform-gateway`

## 0. 结论

字段治理方向成立，但落地范围需要基于当前代码现状收窄，避免过度设计。

当前代码已经具备一部分治理基础：

- `max_tokens > model.max_output` 已在 `internal/routing/planner.go` 前置拒绝，返回 400 `invalid_request_error/invalid_param`，不会打到上游。
- `internal/auth/guardrail_checker.go` 还有 KeyMeta 级 `MaxOutputTokens` guardrail。
- `RequiresUpstreamBodyRewrite` 已由 `internal/ingress/decoder.go` 使用 `fieldpolicy.AllFields()` / `IsFieldSet()` / `AnyProviderRewrites()` 数据驱动，不再是纯手写散落逻辑。
- `internal/providercaps/consistency_test.go` 已经校验 converter 行为与 provider capabilities 声明一致。
- `UsageEvent.TokenExtras` / `VendorExtras` 已经能承载 provider 原始 usage 扩展字段。
- streaming 路径已有 usage 注入机制，`internal/upstream/sse_transport.go` 中的 usage injector 已承担一部分流式 usage 契约保证。

真正需要优先修复的 P0 是：**同协议非流 2xx fast path 绕过 formatter，导致 OpenAI-compatible / Anthropic-compatible 响应缺少客户端 SDK 期望的结构性字段**。

因此本设计的落地原则是：

```text
先修高 ROI 的真实缺口：same-protocol non-stream 2xx contract patch
再补最小事件观测：response_path / patched_fields / dropped_fields
再基于真实 case 评估是否扩展 fieldpolicy / capability gate
```

不建议第一阶段引入 5D FieldPolicyMatrix、重复的 RequestFeatures struct、全量 request_field_actions / response_field_actions 数组。这些可以保留为讨论方向，但不作为当前 P0。

## 1. 当前问题描述

### 1.1 已解决：max_tokens > model.max_output 前置拒绝

之前把 `max_tokens > model.max_output` 列为待做 P0 是过时表述。当前代码已经实现：

- `internal/routing/planner.go` 在规划阶段读取 catalog routes 的 `MaxOutput`。
- 当 `rc.MaxTokens > modelMaxOutput` 时，返回：
  - HTTP 400
  - `type=invalid_request_error`
  - `code=invalid_param`
  - `param=max_tokens`
  - message 包含请求值、模型上限和模型名。
- 该错误在上游调用前返回，不会继续打 provider。

同时：

- `internal/auth/guardrail_checker.go` 还有 KeyMeta 级 `MaxOutputTokens` guardrail。

因此后续文档和计划中不再把 `max_tokens > model.max_output` 作为待实现 P0，而是作为“已有正确设计”和回归测试基线。

### 1.2 已部分解决：decoder rewrite 判断已接入 fieldpolicy

当前 `internal/ingress/decoder.go` 的 `requiresUpstreamBodyRewrite()` 已是数据驱动：

```text
for f := range fieldpolicy.AllFields():
  if fieldpolicy.IsFieldSet(std, f) && fieldpolicy.AnyProviderRewrites(f):
    return true
```

这说明 decoder 层不是完全散落策略。它已经把“某字段是否会导致上游 body rewrite”交给 `internal/fieldpolicy` 做投影。

仍然存在的问题：

- `RequiresUpstreamBodyRewrite` 只是 bool，不能直接告诉排障人员具体哪个字段触发 rewrite。
- converter 内部仍然存在事实上的字段策略，例如某字段如何改名、是否写入目标协议 body。
- 当前 fieldpolicy 与 converter 的关系还不是唯一事实源，converter 仍是事实行为所在地。

### 1.3 已有治理基础：providercaps consistency test

`internal/providercaps/consistency_test.go` 已经提供关键回归：

- 构造 kitchen sink `StandardRequest`。
- 运行各 provider converter。
- 校验 converter 输出字段与 `providercaps` 声明一致。
- 如果 converter 增删字段但 caps 未同步，测试会失败。

这是字段治理的已有基础设施，应保留并扩展，而不是重新设计一套完全独立的能力声明。

### 1.4 真实 P0：same-protocol non-stream fast path 绕过 formatter

当前 `internal/response/responder.go` 的 same-protocol 非流 2xx fast path 大致行为是：

```text
canResponseFastPath == true
  -> ExtractUsage(result.Body, rc)
  -> FilterJSONResponseBody(result.Body, rc, disclosure)
  -> write raw body to client
```

问题：

- 这条路径跳过 `formatter_openai.go` 的 `applyOpenAIWireDefaults()`。
- 也跳过 `formatter_anthropic.go` 的 `anthropicWireUsage()`。
- 因此上游如果省略结构性字段，客户端响应也会省略。

实际风险范围需要收窄：

- OpenAI 官方直连通常会返回完整 `prompt_tokens_details` / `completion_tokens_details`，contract patch 多数是 no-op。
- 真正高风险的是 OpenAI-compatible 厂商，例如 Kimi、DeepSeek、Qwen、Zhipu、Doubao 等，它们可能省略 OpenAI SDK 期望的 usage detail 结构。
- Anthropic-compatible 或代理场景同理，可能省略 Anthropic SDK 期望的 cache usage 默认字段。

结论：

- 不需要全局关闭 fast path。
- 不需要所有 same-protocol 都走重 formatter。
- 需要把 fast path 拆成：官方直连 raw fast path + compatible vendor contract patch。

### 1.5 当前文档需要避免的过度设计

以下设计方向可以保留为长期讨论，但不应作为当前 P0：

1. **5D/6D FieldPolicyMatrix**
   - `(Field, InboundProtocol, TargetAPIType, ProviderID, ModelID, ProviderCaps)` 的笛卡尔积过大。
   - 当前 `fieldpolicy` 是 `(Provider, Field) -> Policy`，治理成本低。
   - 模型级差异应优先通过 `model_catalog.capabilities[] / max_output / context_window` 表达，而不是塞进 fieldpolicy 维度。

2. **新增 RequestFeatures struct**
   - `RequestContext` 已有 `HasToolCalls`、`HasVision`、`MaxTokens`、`Hints`、`ModelParameters`。
   - 真正需要的是 capability gate 的稳定入参，可以先用 `rc.RequestedCapabilities()` 这种 view 方法，而不是重复落一份结构。

3. **全量 field_actions 事件数组**
   - RequestEvent 已有 `EventDecisionSteps`、`EventAttempts`、`EventAlerts`。
   - 第一阶段只需要 `response_path`、`patched_fields`、`dropped_fields` 三类高价值字段。
   - 每字段动作明细等真实排障复盘证明必要后再加。

## 2. 当前热链路字段处理地图

### 2.1 Ingress Decoder

关键文件：

- `internal/ingress/decoder.go`
- `internal/ingress/decoder_anthropic.go`
- `internal/ingress/decoder_responses.go`
- `internal/ingress/decoder_gemini.go`
- `internal/ingress/decoder_registry.go`

现状判断：

- 协议解析职责清晰。
- `requiresUpstreamBodyRewrite()` 已接入 `fieldpolicy`。
- 后续可补充“哪些字段触发 rewrite”的可观测性，但不需要重写 decoder。

### 2.2 Routing / Capability

关键文件：

- `internal/routing/planner.go`
- `internal/configsync`
- `internal/providercaps`
- `internal/providerprofile`

现状判断：

- `max_tokens > model.max_output` 已前置拒绝。
- provider profile / caps 基础存在。
- 待增强的是 tools/json_mode/reasoning/cache_control 等 capability gate，而不是 max_tokens。

### 2.3 Convert / Upstream Protocol

关键文件：

- `internal/convert/openai.go`
- `internal/convert/anthropic.go`
- `internal/convert/gemini.go`
- `internal/upstream/protocol/chat/openai.go`
- `internal/upstream/protocol/chat/anthropic.go`
- `internal/upstream/protocol/chat/gemini.go`
- `internal/upstream/transport.go`

现状判断：

- `convert/*` 仍然是请求字段策略的主要事实行为所在地。
- `internal/upstream/protocol/*` 也是实际字段策略的重要集中点，治理范围不能只看 `convert/*`。
- `providercaps/consistency_test.go` 已经给 converter/caps 一致性提供回归基础。

### 2.4 Response Adapter / Formatter / Fast Path

关键文件：

- `internal/response/responder.go`
- `internal/response/formatter_openai.go`
- `internal/response/formatter_anthropic.go`
- `internal/response/formatter_responses.go`
- `internal/response/formatter_gemini.go`

现状判断：

- formatter 已有协议契约补齐能力。
- fast path 绕过 formatter 是真实缺口。
- 修复范围应先限定在 same-protocol non-stream 2xx。
- 官方 OpenAI 直连可继续 raw fast path；OpenAI-compatible vendor 走 contract patch。

### 2.5 Streaming SSE

关键文件：

- `internal/upstream/sse_transport.go`
- `internal/response/sse_transform.go`
- `internal/response/sse_converter_test.go`
- `internal/response/sse_transform_test.go`

现状判断：

- streaming 已有 usage injector / SSE converter 链路。
- `stream_options.include_usage`、usage-only chunk `choices: []` 等问题应优先在现有 SSE injector / converter 内修，不需要 ContractFinalizer 介入。

### 2.6 Usage / Event

关键文件：

- `internal/response/usage_extractor.go`
- `internal/model/events.go`
- `internal/observe/event_builders.go`

现状判断：

- `TokenExtras` / `VendorExtras` 是正确方向。
- 当前缺的是最小可观测字段：`response_path`、`patched_fields`、`dropped_fields`。
- 不建议第一阶段增加复杂的 request/response field action 明细数组。

## 3. 修正后的设计目标

### 3.1 P0 目标

1. 修复 same-protocol non-stream 2xx fast path 绕过 formatter 的结构性缺口。
2. 只对高风险 compatible vendor 启用 contract patch，官方直连保留 raw fast path。
3. 事件侧补最小排障字段：`response_path`、`patched_fields`、`dropped_fields`。
4. 增加 fast path contract patch 的单测/e2e。
5. 保证 patch 只补结构性默认值，不改 provider 业务语义。

### 3.2 P1 目标

1. tools/json_mode/reasoning/cache_control 等字段进入 capability gate。
2. 扩展 `providercaps/consistency_test.go` 覆盖更多字段和 upstream protocol 层。
3. 根据真实 case 决定是否扩展 fieldpolicy 维度。
4. conformance 增加 OpenAI-compatible vendor 的 usage detail 验证。

### 3.3 非目标

1. 不第一阶段引入 5D FieldPolicyMatrix。
2. 不第一阶段新增重复的 `RequestFeatures` 状态结构。
3. 不第一阶段给 RequestEvent 增加全量 field action 数组。
4. 不用全局 `GATEWAY_RESPONSE_*` 开关决定正常响应路径。
5. 不把 streaming SSE 纳入 ContractFinalizer；streaming 继续由 SSE injector/converter 负责。

## 4. P0 设计：Compatible Vendor Contract Patch

### 4.1 响应路径分类

建议把响应路径表达清楚：

```text
raw_fast_path       官方直连、body 已满足协议契约，零拷贝/少拷贝写回
contract_patch      compatible vendor，同协议但需要补结构性默认字段
adapter_format      跨协议或 responses compatible，需要 parse -> standard -> format
passthrough_special count_tokens/rerank 等明确特殊 contract
```

### 4.2 触发范围

仅覆盖：

```text
same-protocol
non-stream
2xx
JSON body
OpenAI-compatible vendor 或 Anthropic-compatible/proxy vendor
```

不覆盖：

- streaming SSE：走现有 SSE injector/converter。
- cross-protocol：走 adapter + formatter。
- `/v1/responses` compatible：走 adapter + formatter。
- 官方 OpenAI 直连：默认保留 raw fast path。
- 明确 passthrough contract：保持专用路径。

### 4.3 OpenAI-compatible patch 规则

只做结构性补齐：

```json
{
  "usage": {
    "prompt_tokens_details": {
      "cached_tokens": 0
    },
    "completion_tokens_details": {
      "reasoning_tokens": 0
    }
  }
}
```

规则：

1. 如果 `usage` 不存在，不凭空新增 usage。
2. 如果 `usage.prompt_tokens_details` 不存在，补对象。
3. 如果 `cached_tokens` 不存在，补 `0`。
4. 如果 `usage.completion_tokens_details` 不存在，补对象。
5. 如果 `reasoning_tokens` 不存在，补 `0`。
6. 不覆盖上游已有非零值。
7. 保留 unknown fields。
8. patch 后继续执行 disclosure filter。

### 4.4 Anthropic-compatible patch 规则

只做结构性补齐：

```json
{
  "usage": {
    "cache_creation_input_tokens": 0,
    "cache_read_input_tokens": 0
  }
}
```

规则：

1. 如果 `usage` 不存在，不凭空新增 usage。
2. 如果 cache usage 字段不存在，补 `0`。
3. 不覆盖上游已有值。
4. 保留 unknown fields。

### 4.5 patch 失败策略

patch 失败不建议 fallback 到 adapter+formatter。

原因：

- patch 失败通常说明 body 不是预期 JSON 或结构异常。
- 此时 adapter+formatter 大概率也会失败，且引入额外延迟和错误路径复杂度。

建议策略：

```text
patch success -> write patched body, response_path=contract_patch
patch failed  -> raw passthrough + warn, response_path=raw_fast_path_patch_failed
```

同时记录：

- `response_path`
- `patch_error`
- `patched_fields=[]`

## 5. 事件观测设计

### 5.1 第一阶段只加最小字段

RequestEvent 或 terminal facts 建议补：

```json
{
  "response_path": "contract_patch",
  "patched_fields": [
    "usage.prompt_tokens_details.cached_tokens",
    "usage.completion_tokens_details.reasoning_tokens"
  ],
  "dropped_fields": []
}
```

说明：

- `response_path` 是排障核心标量。
- `patched_fields` 是短 list，只记录实际补过的字段。
- `dropped_fields` 只记录明确被 gateway 丢弃的 P0 字段。
- 暂不加 `request_field_actions[]` / `response_field_actions[]` / `preserved_vendor_extras[]`。

### 5.2 为什么不先加全量 field_actions

原因：

1. RequestEvent 已有多个数组字段，继续加大数组会增加 consumer 成本。
2. 多数排障只需要知道走了哪条响应路径和补了哪些字段。
3. 字段动作明细可以从 fieldpolicy、converter、caps 测试推导，不一定要每次事件都打全。
4. 等真实事故复盘证明必要后，再扩展明细。

## 6. Capability Gate 后续增强

### 6.1 已完成项

- `max_tokens > model.max_output`：已完成。
- KeyMeta `MaxOutputTokens` guardrail：已完成。

### 6.2 已部分完成项

`internal/routing/policy_filter.go` 已经通过 `inferredCapabilities(rc)` 和 `satisfiesCapabilities(route)` 对部分请求语义做 route capability 过滤：

1. tools：`rc.HasToolCalls` 推导 `tools`，stream+tools 推导 `streaming_tools`，且 `tools` 可满足 `streaming_tools`。
2. vision：`rc.HasVision` 推导 `vision`。
3. JSON mode：仅 `response_format.type=json_object/json_schema` 推导 `json_mode`。
4. reasoning：`Reasoning / ReasoningEffort / Thinking / ThinkingBudget` 统一推导 `reasoning`。
5. embedding/rerank：按 call type / response contract 推导 `embeddings` / `rerank`。

因此 tools/json_mode/reasoning/vision 不能笼统列为“未做”。当前真实缺口是：

1. capability gate 主要基于 route/model `Capabilities`，provider 级实际能力和 route capability 的一致性还需要 publisher/config 流程保证。
2. prompt caching/cache_control 是否可用还缺少同等级别的显式 capability gate。
3. provider-specific 字段差异仍需通过 `providercaps` / `fieldpolicy` / conformance 补充验证。

### 6.3 不建议的做法

不建议把 model 级能力塞进 fieldpolicy 维度。

推荐拆分：

```text
(Provider, Field) -> field action
(Model, Capability) -> bool / limit
```

例如：

- `fieldpolicy`: Anthropic `cache_control` 是否 preserve。
- `model_catalog`: 某模型是否有 `caching` capability。
- routing gate: 两者共同决定能不能走。

## 7. FieldPolicy 后续演进

### 7.1 当前可接受形态

当前 `(Provider, Field) -> Policy` 仍可接受。

优势：

- 维度少。
- review 成本低。
- 与当前 `requiresUpstreamBodyRewrite()` 已对齐。

### 7.2 建议扩展方向

短期不要做 5D 矩阵。建议只扩展为：

```text
Provider/Protocol default
  -> Provider override
  -> optional capability condition
```

示例：

```go
type Rule struct {
    Provider string
    Field    string
    Action   Policy
    RequiresCapability string // optional
}
```

这样能覆盖大部分真实需求，同时避免笛卡尔积爆炸。

## 8. 改造风险与应对策略

### 8.1 风险：contract patch 改变响应 shape

风险：

- 客户端依赖原始 provider 响应。
- patch 引入非预期字段。

应对：

1. 只对 compatible vendor 开启，官方 OpenAI 直连保留 raw fast path。
2. 只补结构性默认值，不删除、不覆盖 provider 字段。
3. 不新增业务非零值。
4. patch 前后加单测/e2e。
5. conformance 验证 OpenAI / Anthropic SDK 可消费。

### 8.2 风险：patch 性能开销

风险：

- JSON parse/patch 增加延迟。

应对：

1. 范围限定为 same-protocol non-stream 2xx compatible vendor。
2. 官方直连继续 raw fast path。
3. 设置 body size 上限。
4. 增加 benchmark。
5. 记录 patch 命中率，用数据决定是否扩大范围。

### 8.3 风险：patch 失败路径复杂

风险：

- patch 失败后再走 adapter+formatter 可能二次失败。

应对：

1. patch 失败直接 raw passthrough + warn。
2. 事件记录 `response_path=raw_fast_path_patch_failed`。
3. 不把 patch 失败升级为 5xx。

### 8.4 风险：事件 schema 增加影响 consumer

风险：

- consumer 不兼容新字段。
- event 体积变大。

应对：

1. 只加 optional additive 字段。
2. 第一阶段只加标量和短 list。
3. 限制 `patched_fields` / `dropped_fields` 数量和长度。
4. 不改变既有字段语义。

### 8.5 风险：过度抽象拖慢修复

风险：

- 先做 5D 矩阵、RequestFeatures、全量 field_actions，导致真正 P0 延后。

应对：

1. 当前 P0 只做 contract patch 和最小事件观测。
2. FieldPolicy/Capability 大改放到 P1/P2。
3. 每个抽象都要求有真实 case 支撑。

### 8.6 风险：同协议厂商判断不准

风险：

- provider 是否官方直连/compatible 判断错误，导致该 patch 没 patch或不该 patch却 patch。

应对：

1. 基于 `ProviderID`、`ExecutedApiType`、`providerprofile.BundleKey()`、provider code 明确判断。
2. OpenAI 官方 provider 使用 allowlist。
3. 其他 OpenAI-compatible 默认进入 contract patch。
4. admindebug 暴露 provider profile 和 response path。

## 9. 测试策略

### 9.1 Unit

建议新增：

- `internal/response/contract_patch_openai_test.go`
- `internal/response/contract_patch_anthropic_test.go`
- `internal/response/response_path_test.go`

断言：

1. OpenAI usage details 缺失时补 `0`。
2. 已有 cache/reasoning 非零值不被覆盖。
3. unknown fields 保留。
4. body 非 JSON 时 patch failed，返回原 body 和 warn 状态。
5. OpenAI 官方 provider 仍 raw fast path。
6. OpenAI-compatible provider 走 contract patch。

### 9.2 E2E

建议新增/强化：

- `internal/e2e/cache_usage_e2e_test.go`
- `internal/e2e/field_contract_matrix_test.go`

断言：

1. mock OpenAI-compatible upstream 省略 usage details，客户端响应补齐。
2. UsageEvent 仍能提取已有 usage extras。
3. RequestEvent 或 terminal facts 记录 `response_path=contract_patch`。
4. `patched_fields` 包含实际补齐字段。
5. 官方 OpenAI mock route 保持 raw fast path。

### 9.3 Conformance

外部项目：`D:\github\tokenplatform-gateway-conformance`

重点：

1. OpenAI SDK 能消费 OpenAI-compatible response。
2. Anthropic SDK 能消费 Anthropic-compatible/proxy response。
3. Kimi/DeepSeek/Qwen/Zhipu/Doubao 等厂商至少覆盖 usage detail 缺失场景。

## 10. 修正后的优先级

| 优先级 | 项 | 现状 | 行动 |
|---|---|---|---|
| 已完成 | `max_tokens > model.max_output` 前置拒绝 | `planner.go` 已实现 | 从 P0 待办删除，保留回归测试 |
| P0-1 | OpenAI-compatible non-stream fast path 补 usage details 默认结构 | 缺 | 在 response fast path 分流，compatible vendor 走 contract patch |
| P0-2 | Anthropic-compatible non-stream cache usage 默认结构 | 缺 | 与 P0-1 共用 contract patch 框架 |
| P0-3 | 事件补 `response_path` / `patched_fields` / `dropped_fields` | 缺 | optional additive schema |
| P1 | cache_control / provider-specific 字段能力 gate | tools/json_mode/reasoning/vision 已有 inferred capability 过滤；cache/provider 差异仍弱 | 先补 cache_control 和 provider capability 一致性测试 |
| P1 | converter 策略进一步收敛到 fieldpolicy | 部分散落 | 基于真实 drift 决定范围 |
| P2 | RequestFeatures / 多维 FieldPolicyMatrix | 设计讨论项 | 暂不落地，等真实 case 证明必要性 |

## 11. 验收标准

P0 完成标准：

1. OpenAI-compatible same-protocol non-stream 2xx 响应缺 usage details 时，客户端响应补齐结构性默认字段。
2. Anthropic-compatible same-protocol non-stream 2xx 响应缺 cache usage 字段时，客户端响应补齐结构性默认字段。
3. OpenAI 官方直连仍可走 raw fast path。
4. patch 不覆盖 provider 已有字段，不删除 unknown fields。
5. patch 失败时 raw passthrough + warn，不升级为 5xx。
6. RequestEvent 或 terminal facts 能看到 `response_path` 和 `patched_fields`。
7. unit + e2e + conformance smoke 通过。
8. `max_tokens > model.max_output` 保持现有 400 前置拒绝能力，有回归测试覆盖。
9. tools/json_mode/reasoning/vision 保持现有 inferred capability 过滤能力，有回归测试覆盖。

## 12. 排障路径

字段问题按以下顺序排查：

1. 协议路径
   - `InboundProtocol`
   - `ExecutedApiType`
   - `ProviderID`
   - `ResponseContract`
   - `ResponseTransformMode` / `response_path`

2. 模型能力
   - `gw:model_catalog` 中 `capabilities`、`context_window`、`max_output`。

3. provider 能力
   - provider `api_types`。
   - `providerprofile` bundle。
   - `providercaps` 支持/不支持列表。

4. 请求字段 rewrite
   - `RequiresUpstreamBodyRewrite`。
   - `fieldpolicy.AllFields()` / `IsFieldSet()` / `AnyProviderRewrites()`。

5. 上游 wire
   - RawBodyEvent upstream request。
   - mock upstream captured body。

6. 响应契约
   - 是否 raw fast path。
   - 是否 contract patch。
   - `patched_fields` 是哪些。

7. usage/event
   - `UsageEvent.TokenExtras`。
   - `UsageEvent.VendorExtras`。
   - `response_path` / `patched_fields` / `dropped_fields`。

8. 测试覆盖
   - 是否有 unit/e2e。
   - 是否有 `tokenplatform-gateway-conformance` 真实 SDK 验证。
