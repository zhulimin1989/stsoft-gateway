# LLM Compatibility and Adaptation Governance Plan

- 日期: 2026-06-02
- 状态: Draft / new execution baseline
- 关联文档:
  - `docs/2026-05-27-binding-based-routing-redesign.md`
  - `docs/2026-06-02-gateway-request-semantics-and-feature-capability-supplement.md`
  - `docs/2026-06-02-protocol-capability-routing-overall-design-and-task-plan.md`
- 核心原则: Gateway adapts protocols, not vendors. Provider/model capability facts are data, not code.

## 1. 方案目标

本方案整合 LiteLLM 的广度兼容治理与 rd-llm-adapter 的深度协议严谨性,作为后续新分支的统一执行路线。

目标不是“每个模型一个 adapter”,也不是“每个 OpenAI-compatible 厂商一个 adapter”。目标是:

```text
少数协议 adapter
+ provider extension profile
+ binding/model capability
+ 参数策略/组合约束
+ 字段处理证据
+ stateful stream parser
+ standard event layer
+ conformance fixture matrix
```

核心原则:

- adapter 只解决 wire protocol 转换,不承载所有厂商差异。
- 厂商/模型差异优先通过 profile、binding、capability、FieldDisposition 表达。
- 请求兼容在 admission 阶段判断,不能等 provider 报错。
- 响应兼容通过标准事件和标准响应归一化。
- 所有 drop/reject/adapt/preserve 都要有证据。
- 每个 provider/model/profile 必须用 fixture/conformance 兜底。

## 2. 借鉴来源

### 2.1 LiteLLM: 广度兼容治理

LiteLLM 稳定支持大量模型和 provider 的关键不是每个模型一个 adapter,而是把兼容问题拆成:

- provider/provider-endpoint adapter。
- model/provider metadata。
- supported OpenAI params 查询。
- unsupported param 的 drop/reject/allow 策略。
- provider-specific params 透传。
- OpenAI 风格响应与错误归一化。
- 大量 provider/model fixture 与社区回归。

映射到本 gateway:

| LiteLLM 思路 | Gateway 对应设计 |
|---|---|
| provider adapter | 少数 wire protocol adapter |
| supported params | EffectiveCapability / param whitelist |
| drop params | FieldDisposition / param policy |
| provider-specific params | provider extension profile |
| model metadata | model catalog + binding capabilities |
| response normalization | StandardResponse / StandardEvent |
| tests/fixtures | conformance fixture matrix |

### 2.2 rd-llm-adapter: 深度协议严谨性

`rd-llm-adapter` 的关键经验是:真正容易翻车的不是普通 JSON 字段转换,而是流式状态、tool call 生命周期、thinking roundtrip、partial error、fixture replay。

值得借鉴的点:

- 不强行抽统一 `Adapter` Protocol,因为不同 provider request shape 没有共同最小公倍数。
- 稳定边界应是 `Transport` 与 `StreamParserSession`,而不是“万能 Adapter”。
- 流式解析必须是 stateful session,不能按 chunk stateless parse。
- 用 `StandardEvent` 表达 text/reasoning/tool/usage/turn_done。
- `TurnDone.content` / ordered content 是唯一真相源,分组字段只是 derived view。
- tool call 要有 lifecycle,非法 arguments 应进入 `InvalidToolCall`,不能直接炸整轮。
- thinking/reasoning 要保留 signature/redacted/data/provider_data,不能只存一个 string。
- recorded fixtures / golden replay / scenario gate 是兼容性护城河。

### 2.3 OpenRouter: 统一面 + 路由自持

OpenRouter 把数百个 provider 收敛到**一个 OpenAI 兼容 API 面**后面,稳定来自:

- 统一 OpenAI 兼容 schema + 强响应/错误归一化。
- **路由层是它的核心价值**:`provider`(order / allow_fallbacks / ignore / max_price)、`models`、`route`、`transforms`(如 middle-out)。
- 薄 provider adapter + 模型/provider 元数据 + 计费/可观测。

**关键认知(影响我们的边界)**:OpenRouter 的 `provider/models/route/transforms` 是**它自己的控制面 DSL**。本网关**有意不吸收**这些字段——我们自己就是路由器(ModelCatalog / RoutePolicy / BindingResolver 取代它),吸收它等于"适配厂商控制面",违反 §1 原则。它们只能作为"若直连 OpenRouter 当上游"时的 raw passthrough,不进 `StandardRequest` 建模。

### 2.4 三源借鉴 → 本网关落点对照

| 来源 | 借鉴思路 | 本网关落点 | 状态 |
|---|---|---|---|
| LiteLLM | 少数协议 adapter,不按厂商 | `bindingspec` outbound 协议 + adapter bundle | 已落地 |
| LiteLLM | supported params 查询 | `EffectiveCapability` / capability profile 的 supported/unsupported params | 已落地 |
| LiteLLM | drop_params 策略 | `RequestParamPolicy`(omit/normalize/reject)+ `CompatibilityMode` | 已落地 |
| LiteLLM | provider-specific 透传 | provider extension profile(`minimax.openai_chat.*` 等) | 部分 |
| LiteLLM | model metadata 是数据 | `ModelCatalog` capabilities + binding capability contract | 已落地 |
| LiteLLM | 响应/错误归一化 | `StandardResponse`/formatters + `usage_extractor` + 错误 envelope | 已落地 |
| LiteLLM | fixture 回归 | `internal/conformance` runner + fixtures | 部分 |
| OpenRouter | 统一 OpenAI 兼容面 + 多协议入口 | ingress 多协议 decoder + 统一 `StandardRequest` | 已落地 |
| OpenRouter | 路由/fallback 平台自持 | `ModelCatalog`/`RoutePolicy`/`BindingResolver`(**不吸收其 provider/route DSL**) | 已落地 |
| rd-llm-adapter | StreamParserSession / StandardEvent | §3 设计已立 | 未开始 |
| rd-llm-adapter | tool-call lifecycle / InvalidToolCall | §4 设计已立 | 未开始 |
| rd-llm-adapter | golden replay 作护城河 | conformance fixture matrix → release gate | 部分 |

### 2.5 本网关的"企业级加强"(与 LiteLLM/OpenRouter 的有意不同)

LiteLLM/OpenRouter 偏"能跑 + silent drop + fail-open";作为**计费/审计/转发平台**,本网关刻意更严:

1. **Fail-closed,不 silent drop**:不支持的语义参数(tools/response_format/…)显式拒,不丢了让它"看似工作"。四层 `EffectiveCapability` 准入 + `BindingResolver` 无 silent fallback。
2. **FieldDisposition 证据体系**:每个字段 preserve/translate/strip/drop/reject 都落原子证据——可审计、可对账、GDPR 可删(LiteLLM 无逐字段证据)。
3. **binding 契约是数据,gateway 是最终权威**:配置声明的 code-bound 字段必须命中 registry/matrix,否则整批 reject(强于"信厂商声明")。
4. **conformance 作 release gate**:借 rd-llm golden replay,要求"声明继承某 profile → 必须过该 profile conformance",把"口头兼容"变成"可证明"。
5. **RawBodyEvent + FieldDisposition 双证**:RawBody 证 wire 真相,Disposition 解释差异。

一句话:**广度治理(LiteLLM)+ 统一面/路由自持(OpenRouter)+ 深度严谨(rd-llm-adapter)的合集,叠加 fail-closed / 可审计证据 / conformance 门禁三处企业级加强。**

## 3. 总体架构

```text
Client Request
    |
    v
Ingress Protocol Parser
    |
    v
StandardRequest + RawFieldInventory
    |
    v
RequestRequirement
    - features
    - params present
    - param values
    - field paths
    - combinations
    |
    v
Capability Admission
    - route capability
    - model capability
    - binding capability
    - profile inheritance/composition
    - param presence support
    - param value constraints
    - param combination constraints
    - adapter/translator field support
    |
    v
OutboundSpec
    - outbound_protocol
    - adapter_kind
    - transport_kind
    - request field disposition
    - response field disposition
    - provider extension profile
    |
    v
Protocol Translator
    |
    v
Transport
    |
    v
StreamParserSession / ResponseParser
    |
    v
StandardEvent / StandardResponse
    |
    v
Client Protocol Formatter
```

## 4. 协议 Adapter 策略

adapter 只按 wire protocol 维度存在:

```text
openai
anthropic
gemini
glm/native if needed
openai_responses if needed
```

不要新增这种形态:

```text
MiniMaxAdapter
KimiAdapter
DeepSeekAdapter
QwenAdapter
GLMAdapter
```

MiniMax、Kimi、DeepSeek、Qwen 这类如果 wire 仍是 OpenAI-compatible,应走:

```text
outbound_protocol: openai
base profile: openai.chat_completions
extension profile: provider.openai_chat.xxx
```

MiniMax 示例:

```text
openai.chat_completions.base
openai.chat_completions.tools
openai.chat_completions.streaming_usage
minimax.openai_chat.thinking
minimax.openai_chat.response_extensions
```

## 5. Profile / Binding 能力模型

profile 用组合/继承表达能力,不写死 provider 分支。

能力模型包含:

```text
features
request_params
request_fields
response_fields
value_constraints
combination_constraints
protocol_limits
field_disposition
```

profile 组合示例:

```yaml
profiles:
  minimax.openai_chat.full:
    includes:
      - openai.chat_completions.full
      - minimax.openai_chat.thinking
      - minimax.openai_chat.response_extensions
```

binding 决定 route/model 实际启用哪些能力:

```yaml
provider_protocol_bindings:
  - provider: minimax
    outbound_protocol: openai
    profiles:
      - minimax.openai_chat.full
    request_fields:
      thinking: preserve_vendor_extra
      reasoning_split: preserve_vendor_extra
    response_fields:
      reasoning_details: preserve_vendor_extra
      base_resp: preserve_vendor_extra
```

## 6. 参数兼容治理

这部分借鉴 LiteLLM 的 supported params、drop params、provider-specific params,但 gateway 必须更可审计。

### 6.1 Param presence support

判断参数是否允许出现:

```yaml
request_params:
  tools: preserve
  tool_choice: preserve
  response_format: preserve
  stream_options.include_usage: preserve
  thinking: preserve_vendor_extra
  reasoning_split: preserve_vendor_extra
```

### 6.2 Param value constraints

判断参数值是否合法:

```yaml
value_constraints:
  tool_choice:
    enum: ["auto", "none", "required"]
  response_format.type:
    enum: ["json_object", "json_schema"]
  reasoning_effort:
    enum: ["low", "medium", "high"]
```

### 6.3 Param combination constraints

判断参数组合是否合法:

```yaml
combination_constraints:
  - when:
      stream_options.include_usage: true
    requires:
      stream: true

  - when:
      reasoning_split: true
    requires:
      thinking: present

  - when:
      response_format.type: json_schema
    conflicts:
      parallel_tool_calls: true
```

### 6.4 Unknown / unsupported param policy

未知字段不能静默处理,必须按策略执行:

```text
preserve
adapt
drop
reject
preserve_vendor_extra
passthrough_raw
```

这些 action 可以作为固定语义枚举存在,但不能在代码中散落硬编码 switch。应集中定义,配置引用,执行层只解释统一语义。

### 6.5 RequestParamPolicy / Compatibility Mode

Kimi K2.6 的 `temperature/top_p` 问题说明,参数兼容不仅是“是否支持”和“值是否合法”,还需要回答“客户端默认参数不合法时如何处理”。这类问题不能写成 hot path 的 vendor/model if-else,应通过模型/route/binding scoped `request_param_policy` 配置化。

示例:

```yaml
request_param_policy:
  temperature:
    category: sampling
    upstream_behavior: fixed
    fixed_value: 1
    on_equal: omit
    on_mismatch: omit_with_warning
  top_p:
    category: sampling
    upstream_behavior: fixed
    fixed_value: 0.95
    on_equal: omit
    on_mismatch: omit_with_warning
  n:
    category: generation_count
    upstream_behavior: fixed
    fixed_value: 1
    on_equal: omit
    on_mismatch: reject
```

参数类别与默认策略:

| 类别 | 示例 | 默认策略 | 原因 |
|---|---|---|---|
| sampling | `temperature/top_p/presence_penalty/frequency_penalty` | `omit_with_warning` 或 `normalize_with_warning` | 上游固定值时,OpenAI 客户端默认值通常是 UI/SDK 噪音 |
| generation_count | `n` | `reject` 或显式配置 | 影响成本、输出数量和 SLA |
| semantic | `tools/tool_choice/response_format/reasoning_effort` | `reject` 或 route 到支持路径 | 静默丢弃会改变用户期望 |
| content | 空 `user` message、非法 `role=tool` 顺序 | `reject` | 网关不能替客户端发明内容 |
| observability | 空 `metadata/user`、不支持的 usage 统计开关 | 可配置 `omit_with_warning` | 不影响模型生成语义,但必须记录证据 |

`ParamPolicyAction` 与 FieldDisposition 分工:

```text
ParamPolicyAction:
  preserve
  omit
  omit_with_warning
  normalize
  normalize_with_warning
  reject

FieldDisposition evidence:
  记录 ParamPolicyAction 执行后的原子事实,包括 client_value、upstream_value、policy_ref、reason。
```

兼容模式示例:

```yaml
compatibility_mode:
  openai_client_defaults: true
  drop_unsupported_default_params: true
  reject_semantic_params: true
```

兼容模式只允许处理低风险客户端默认噪音参数,不能伪造上游能力。`tools/response_format/reasoning_effort` 等语义参数仍必须 fail-closed 或 route 到支持路径。

## 7. FieldDisposition 证据体系

FieldDisposition 不只是执行策略,还要记录证据。

每个字段最终要能解释:

- 为什么允许。
- 来自哪个 profile。
- 来自哪个 binding。
- 是否 adapter/translator 支持。
- 是否被 preserve/adapt/drop/reject。
- 是否是 provider 私有字段。
- 是否原样透传。
- 是否被响应归一化。

建议证据结构:

```json
{
  "field": "reasoning_split",
  "direction": "request",
  "action": "preserve_vendor_extra",
  "source": "profile:minimax.openai_chat.thinking",
  "binding": "minimax/openai",
  "adapter": "openai",
  "reason": "MiniMax OpenAI-compatible extension field"
}
```

线上排查时必须能回答:

- 用户传了 `tools`,为什么没生效。
- 用户传了 `thinking`,是否透传。
- 用户看到 `reasoning_details`,来自 provider 还是 gateway 归一化。
- `stream_options.include_usage` 为什么被拒绝。

## 8. StandardEvent / StreamParserSession

流式解析不能 stateless。必须每个 turn 一个 stateful session:

```go
type StreamParserSession interface {
    Feed(rawChunk any) []StandardEvent
    Finalize() []StandardEvent
    FinalizeOnError() []StandardEvent
}
```

内部事件层建议包含:

```text
TextDelta
ReasoningDelta
ToolCallStart
ToolCallIdDelta
ToolCallNameDelta
ToolCallArgsDelta
ToolCallEnd
UsageUpdate
TurnDone
```

这样可以统一处理:

- OpenAI stream `tool_calls[index]`。
- Anthropic `content_block_start/delta/stop`。
- Gemini function call。
- DeepSeek `reasoning_content`。
- MiniMax `reasoning_details`。
- Kimi/GLM tool call 差异。
- usage 最后一包返回。
- partial stream error。

## 9. StandardResponse / Ordered Content Truth

不能只把结果拆成:

```text
content
reasoning
tool_calls
```

因为真实输出可能交错:

```text
reasoning -> text -> tool_use -> text -> reasoning -> tool_use
```

建议引入 ordered content truth:

```go
StandardMessage.ContentBlocks []StandardContentBlock
```

content block 包括:

```text
TextBlock
ReasoningBlock
ToolUseBlock
InvalidToolCall
```

`message.content`、`message.reasoning_blocks`、`message.tool_calls`、`message.invalid_tool_calls` 作为 derived view,以 `ContentBlocks` 为唯一真相源,避免顺序丢失。

## 10. Tool Call Lifecycle

工具调用必须按生命周期建模,而不是只看最终 `tool_calls`。

内部应支持:

```text
ToolCallStart
ToolCallIdDelta
ToolCallNameDelta
ToolCallArgsDelta
ToolCallEnd
```

accumulator 按 index 聚合:

```text
index -> id/name/raw_args/parsed_args/parse_error
```

非法工具参数不能直接导致整轮 500,应该进入 `InvalidToolCall`,并保留:

```text
raw_args
parse_error
index
encoding
```

这样可以兼容模型输出半截 JSON、非 object JSON、数组 JSON、字符串 JSON 等情况。

## 11. Thinking / Reasoning 建模

不要只存一个 `reasoning_content string`。

需要支持不同 provider 形态:

```text
reasoning_content
reasoning
reasoning_details
thinking block
redacted_thinking
signed thinking
xml tag thinking
OpenAI Responses reasoning
```

建议统一成:

```text
ReasoningBlock
  - text
  - signature
  - redacted
  - data
  - provider_data
```

profile 声明 extraction/roundtrip 策略:

```yaml
thinking_extraction:
  mode: openai_field | xml_tag | anthropic_block | openai_responses | none
  field: reasoning_content
  has_signature: false
  must_roundtrip: false
```

Anthropic 示例:

```yaml
thinking_extraction:
  mode: anthropic_block
  has_signature: true
  must_roundtrip: true
```

MiniMax 示例:

```yaml
thinking_extraction:
  mode: openai_field
  request_fields:
    thinking: preserve_vendor_extra
    reasoning_split: preserve_vendor_extra
```

## 12. Translator / Adapter 支持校验

配置声明的字段必须被 translator 支持。

例如 binding 写了:

```yaml
request_fields:
  thinking: preserve_vendor_extra
```

但 `openai` translator 实际不会保留 `thinking`,那应该在配置加载或发布时失败,而不是运行时静默丢掉。

需要增加:

```text
TranslatorCapability
```

用于校验:

```text
binding declared capability
+ profile declared field disposition
+ translator actual support
= effective capability
```

注意 `responses_to_chat_synthesis` 不是某个单一 provider 的 wire translator,而是
`OpenAI Responses -> StandardRequest(chat)` 的协议中间层。当前 prod explicit bridge
白名单只注册 `responses_to_chat`，因此正例只覆盖 Responses-compatible 到 OpenAI Chat：

```text
responses_to_chat_synthesis + openai outbound    -> StandardToOpenAI
responses_to_chat_synthesis + anthropic outbound -> negative: no bridge registered
responses_to_chat_synthesis + gemini outbound    -> negative: no bridge registered
```

因此 translator guard 与 provider 样例必须同时检查 bridge whitelist；不能只因为
translator 名称存在就把 Responses-compatible 到 Anthropic/Gemini 写成合法路径。

## 13. Fixture / Conformance Matrix

这是兼容性的长期护城河。需要建立 fixture replay/conformance 体系,覆盖真实 provider 请求和响应。

fixture 应包含:

```json
{
  "provider": "minimax",
  "model": "MiniMax-M2.5",
  "outbound_protocol": "openai",
  "profiles": [
    "openai.chat_completions.full",
    "minimax.openai_chat.thinking"
  ],
  "request": {
    "client_body": {},
    "expected_upstream_body": {},
    "expected_field_dispositions": []
  },
  "stream": {
    "raw_chunks": [],
    "expected_standard_events": [],
    "expected_client_chunks": []
  },
  "response": {
    "raw_body": {},
    "expected_standard_response": {},
    "expected_client_body": {}
  }
}
```

conformance 必须覆盖:

```text
text only
stream text
tools non-stream
tools stream
parallel tool calls
invalid tool args
reasoning_content
reasoning_details
thinking
redacted/signed thinking
stream_options.include_usage
usage details
response_format json_object
response_format json_schema
provider error
partial stream error
length finish
content_filter finish
```

CI gate 应支持:

```text
每个 adapter 至少 N 个 fixture
每个 provider 至少 N 个 fixture
每个 model family 至少 N 个 fixture
每个关键 scenario 必须覆盖
recorded fixture 必须脱敏
空 fixture 不能默默 skip
```

## 14. 灰度策略

不能一次性全量切换。建议分阶段:

```text
Phase 0: 文档和配置 schema
Phase 1: shadow admission,只记录不拦截
Phase 2: enforce admission,对明显非法组合 reject
Phase 3: field disposition 生效,带 evidence
Phase 4: stream parser/event layer 局部接入
Phase 5: conformance fixture gate 成为发布门禁
Phase 6: provider extension profile 大规模接入
```

灰度开关示例:

```yaml
protocol_runtime:
  enable_profile_admission: true
  enable_value_constraints: true
  enable_combination_constraints: true
  enable_field_disposition: true
  enable_stream_event_layer: false
  adapter_allowlist:
    - openai
    - anthropic
```

## 15. 待办任务清单

### P0: 固化新方案

- 更新关联设计文档,形成统一口径。
- 增加 LiteLLM / rd-llm-adapter 借鉴点。
- 增加新目标架构。
- 增加任务拆解和阶段计划。
- 明确 MiniMax/Kimi/DeepSeek/Qwen 默认不是新 adapter,而是 OpenAI-compatible extension profile。

### P1: 补 profile/binding 能力组合

- 完善 `Profile.Includes` 组合/继承。
- 完善 `RequestFields` / `ResponseFields`。
- 完善 MiniMax extension profile: `thinking`、`reasoning_split`、`reasoning_details`、`base_resp`、sensitive flags。
- 补齐 Kimi/GLM tools profile 或 binding。
- 预留 DeepSeek/Qwen OpenAI-compatible extension profile。

### P2: Param presence support 配置化

- 从 request 中提取所有已知参数 presence。
- 支持部分 raw top-level provider fields inventory。
- admission 阶段判断字段是否允许出现。
- unsupported 字段按 FieldDisposition 处理。
- 测试支持字段通过、不支持字段 reject/drop、provider extra preserve、unknown field 不静默丢失。

### P3: Param value constraints 配置化

- 增加 value constraint schema。
- 支持 enum / bool / range / pattern / object-shape 最小集合。
- admission 阶段校验参数值。
- 覆盖 `tool_choice`、`response_format.type`、`reasoning_effort`、`reasoning_split`、`parallel_tool_calls`。

### P3.5: RequestParamPolicy / Compatibility Mode

- 增加 `request_param_policy` schema,支持 model/route/binding scoped 固定值、值域、组合约束和 violation action。
- 增加 `ParamPolicyAction`: preserve / omit / omit_with_warning / normalize / normalize_with_warning / reject。
- 增加 `compatibility_mode.openai_client_defaults`,专门处理 ChatWise/OpenAI-compatible 客户端默认噪音参数。
- 固定采样参数第一批覆盖 `temperature`、`top_p`、`presence_penalty`、`frequency_penalty`。
- `n/max_tokens/tools/response_format/reasoning_effort` 等成本或语义参数默认 fail-closed,除非显式配置。
- 空 `user` message、非法 `role=tool` 顺序纳入 request content validation guard。
- 所有 omit/normalize/reject 必须写入 FieldDisposition evidence,不能静默改写。

### P4: Param combination constraints 配置化

- 增加 combination constraint DSL。
- 支持 `requires`、`conflicts`、`requires_value`、`forbids_value`。
- 第一批规则:
  - `stream_options.include_usage=true` requires `stream=true`。
  - `reasoning_split=true` requires `thinking`。
  - `response_format.json_schema` 与不支持的 tools/parallel combinations 冲突。
- 测试非法组合 reject、合法组合 admit、evidence 记录 reject 原因。

### P5: FieldDisposition evidence

- 建立统一 evidence 结构。
- request path 记录 preserve/adapt/drop/reject/preserve_vendor_extra/passthrough_raw。
- response path 记录 normalize/preserve_vendor_extra/drop。
- 接入 debug/log/trace。
- 测试字段处理证据完整性。

### P6: Translator capability gate

- 每个 translator 声明自己支持哪些 request/response field action。
- 配置加载时校验 binding/profile 声明与 translator 实现是否一致。
- 不支持则配置无效或 admission reject。
- 避免“配置说 preserve,实际代码 drop”。

### P7: StandardEvent / StreamParserSession skeleton

- 定义内部接口和事件类型。
- OpenAI stream parser 先接 text delta、reasoning delta、tool call delta、usage update、turn done。
- 初期可 shadow 生成 events,不急于全量替换现有输出。
- Anthropic/Gemini/Responses 后续直接基于该接口扩展。

### P8: Ordered content truth

- `StandardMessage` 增加 `ContentBlocks`。
- 定义 `TextBlock`、`ReasoningBlock`、`ToolUseBlock`、`InvalidToolCall`。
- 现有 `content` / `reasoning` / `tool_calls` 作为 derived view。
- 保证 provider 原始输出顺序不丢失。

### P9: Tool call lifecycle

- 增加 tool call accumulator。
- 按 index 聚合 id/name/raw_args/parsed_args/parse_error。
- invalid JSON 变成 `InvalidToolCall`,不直接炸整轮。
- 测试多 chunk 拼接、name 重复发送、id 后到、非 object JSON、valid/invalid tool calls 混合。

### P10: Thinking / Reasoning 增强

- `ReasoningBlock` 支持 text/signature/redacted/data/provider_data。
- OpenAI-compatible parser 支持 `reasoning_content`、`reasoning`、`reasoning_details`。
- Anthropic native 预留 `thinking`、`redacted_thinking`、signature roundtrip。
- MiniMax response extensions 纳入 response profile。

### P11: Conformance fixture matrix

- 设计 fixture 格式。
- 增加 validator。
- 第一批 provider: MiniMax、Kimi、GLM、DeepSeek、Qwen。
- 第一批 scenario: text、stream、tools、stream tools、reasoning、usage、invalid tool args、provider error。
- CI 支持 adapter coverage gate、provider coverage gate、scenario coverage gate、redaction gate、empty fixture fail gate。
- 增加 raw-body diff oracle: client request 与 upstream request 的每个字段差异都必须由 FieldDisposition/RequestParamPolicy evidence 解释。
- 增加 Kimi K2.6 fixed sampling fixture: `temperature/top_p/presence_penalty/frequency_penalty` omit/normalize/reject 行为可回放验证。
- 增加 Kimi K2.6 tools + streaming usage fixture: `tools/tool_choice/stream/stream_options.include_usage` 必须在 OpenAI-compatible 出站 body 中保留,避免 GLM/Kimi 等 tools 类问题回归。
- 增加 MiniMax response extension fixture: `reasoning_details/base_resp/input_sensitive/output_sensitive` 必须由 OpenAI-compatible parser 保留到标准响应或 vendor extras。
- 增加 GLM tools + streaming usage fixture: 与 Kimi 同面验证,证明 tools 问题不是单 provider patch,而是 OpenAI-compatible request surface 的系统约束。
- 增加 DeepSeek reasoning fixture: `reasoning_content` 和 `completion_tokens_details.reasoning_tokens` 必须保留。
- 增加 Qwen usage fixture: `cached_tokens/prompt_cache_hit_tokens/prompt_cache_miss_tokens` 必须进入 token extras,防止计费/观测字段被归一化丢失。
- 增加 OpenAI-compatible stream fixture: DeepSeek stream reasoning + usage-only tail frame,GLM stream tool call delta,验证 `reasoning_delta/tool_call_deltas/usage token extras/[DONE]` 都能保留。
- 增加 capability admission fixture: 覆盖 allow、param value reject、combination reject、translator feature reject,把 profile 参数白名单/值约束/组合约束/代码实现能力统一纳入 conformance。
- 增加 config chain fixture: 覆盖 provider binding、model-level policy、route-level policy、compatibility mode 从 configsync -> model catalog -> planner -> outbound spec 的合并与透传,防止“配置写了但转换器拿不到”。
- 增加 config validation fixture: 覆盖合法 binding、非法 profile、非法 RequestParamPolicy action、非法 FieldDisposition action、非法 combination field、fixed policy 缺 fixed_value,防止控制面发布坏配置后网关静默接受。
- 增加 FieldDisposition evidence fixture: 覆盖 request param policy 的 omit/normalize evidence,强制 evidence 带 `reason/policy_ref/client_value/upstream_value/provider_id/protocol_from/protocol_to`,确保线上能解释“为什么被删/改”。
- 增加 conformance release gate: `cmd/conformance --release` 输出 provider/scenario 覆盖矩阵并在缺 fixture/坏 fixture 时非零退出; `make conformance-gate` 作为发布门禁入口。

### P12: E2E 失败复查

- 复查当前 `go test ./...` 的 e2e 失败。
- 区分当前改动导致、分支已有不稳定、环境依赖导致、upstream mock/port 导致。
- 对与协议层相关的失败补 regression test。

## 16. 近期执行顺序

建议按以下顺序推进:

1. 同步文档,形成统一口径。
2. 补 combination constraints,先解决请求字段组合类兼容缺口。
3. 补 RequestParamPolicy / compatibility mode,解决 Kimi K2.6 这类 OpenAI 客户端默认参数兼容问题。
4. 补 FieldDisposition evidence,提升线上排查能力。
5. 补 translator capability gate,防止配置声明和代码实现不一致。
6. 补 MiniMax/Kimi/GLM conformance tests,先覆盖已经暴露问题的 provider。
7. 落 StandardEvent/StreamParserSession skeleton,为后续流式深水区打基础。

## 17. 新 provider/model 接入标准流程

以后新增一个 provider/model 时,理想流程是:

```text
1. 判断 wire protocol: openai / anthropic / gemini / native
2. 选择 base adapter
3. 组合 base profile + provider extension profile
4. 配置 request/response field disposition
5. 配置 param value/combination constraints
6. 跑 conformance fixture
7. 通过后上线
```

禁止回到以下模式:

```text
1. 新增 provider if/else
2. adapter 里特判字段
3. parser 里随手兼容
4. 线上出问题再补 patch
```

## 18. 结论

LiteLLM 告诉我们:兼容很多模型要靠 provider adapter、capability metadata、参数策略、响应统一,不要每个模型写 adapter。

rd-llm-adapter 告诉我们:真正容易翻车的是流式状态、tool call 生命周期、thinking roundtrip、partial error、fixture replay;这些必须用 stateful parser、标准事件、ordered content truth 和真实样本回放兜住。

本 gateway 的最终路线是:

```text
LiteLLM 式广度治理
+
rd-llm-adapter 式深度协议严谨性
```

落地为:

```text
少数协议 adapter
+ provider extension profile
+ binding capability
+ field disposition/evidence
+ stateful stream parser
+ standard event layer
+ conformance fixture matrix
```

目标是把转发站最容易出问题的“兼容和适配”,从经验型 patch 变成配置化、可验证、可审计、可灰度的协议治理体系。
