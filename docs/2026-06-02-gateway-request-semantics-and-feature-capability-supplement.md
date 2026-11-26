# Gateway Request Semantics and Feature Capability Supplement

- 日期: 2026-06-02
- 状态: Draft / 设计补充
- 关联文档:
  - `docs/2026-05-27-binding-based-routing-redesign.md`
  - `docs/2026-06-02-protocol-capability-routing-overall-design-and-task-plan.md`
  - `docs/2026-06-02-llm-compatibility-adaptation-governance-plan.md`
- 背景: MiniMax-M3 官方支持 function tools,但当前网关在 `tools/tool_choice` 请求上返回 `unsupported_param`,暴露出当前 binding 拆分粒度仍缺少 request feature / param capability 维度。
- 目的:把 MiniMax tools 问题、provider capability 误区、binding 拆分缺口和后续 MCP 等能力扩展原则整理成可落地的补充设计。

## 1. 结论

当前网关已经拆出了“协议转发能力”,但还没有完整拆出“请求语义能力”。

已拆出的能力主要是:

- inbound protocol
- request contract
- coarse capability
- outbound protocol
- path / method
- auth scheme
- translator
- adapter bundle

仍然缺失或分散的是:

- request feature: `function_tools` / `mcp_tools` / `web_search` / `code_interpreter` / `vision` / `json_mode` / `reasoning` / `streaming_tools`
- request param capability: `tools` / `tool_choice` / `response_format` / `stream_options` / `reasoning_effort`
- param value constraint: `tool_choice` 是否支持 `auto` / `none` / `required` / named function
- feature combination constraint: 是否支持 `stream + tools`
- semantic preservation guarantee: 不能静默丢弃用户要求的能力

MiniMax tools 事件说明:只拆 `protocol/path/auth/translator` 不能保证模型调用语义被保真执行。以后新增 MCP、web_search、code_interpreter、file_search、computer_use 等能力时,如果继续沿用当前 scattered capability 机制,仍会反复出现“上游/模型支持,但网关不放行”或“网关放行但语义被静默丢弃”的问题。

## 2. 网关的第一性原理

网关不是简单 HTTP proxy。

网关本质是:

> 一个模型调用请求的准入、路由、协议转换、执行、观测、计费与治理系统。

它必须完成五类职责:

1. **理解请求**:识别用户到底想做什么,请求携带了哪些不可丢失的语义。
2. **判断能不能做**:校验用户、模型、route、provider、binding、adapter、policy 是否都支持这些语义。
3. **选择怎么做**:选择模型、provider、key、协议、路径、鉴权方式、translator、adapter。
4. **安全执行**:构造上游请求、处理响应、处理流式、fallback、熔断,并禁止静默丢能力。
5. **记录与收费**:生成 request/usage/error/raw-body 等事件,支持账务、审计和排障。

因此网关的核心责任不是“把 OpenAI 请求转发出去”,而是:

> 把一个用户意图明确、能力边界明确、可审计的模型调用,安全地映射到一条真实可执行的上游供应链。

## 3. 一个模型调用请求的本质

一个模型调用请求不是一个 endpoint,也不是一个 JSON body。

它本质是:

```text
Intent + Inputs + Required Capabilities + Execution Constraints + Output Contract
```

展开为:

| 组成 | 示例 | 说明 |
|---|---|---|
| Intent | chat / embeddings / rerank / count_tokens / agent turn | 用户想完成的任务类型 |
| Inputs | text / image / audio / video / file / PDF / context | 请求输入模态 |
| Required Capabilities | function_tools / mcp_tools / vision / json_schema / reasoning / web_search | 请求要求模型或系统必须具备的能力 |
| Execution Constraints | stream / stateful / latency / region / no-training / zero-retention | 执行约束与治理约束 |
| Output Contract | openai.chat_completions / responses event / anthropic messages / gemini candidates | 返回协议与语义契约 |

因此模型调用请求更像是一组不可丢失的语义承诺。网关必须发现这些语义承诺,判断候选执行路径是否能完整满足;不能满足就明确拒绝,不能静默丢弃。

## 4. 一个请求可能保护哪些语义

### 4.1 输入模态

- `text`
- `image`
- `audio`
- `video`
- `file`
- `pdf`

如果请求带图片,但候选上游不支持 vision,网关不能静默转成纯文本。

### 4.2 交互能力

- `function_tools`
- `mcp_tools`
- `web_search`
- `code_interpreter`
- `file_search`
- `computer_use`
- `browser_use`
- `image_generation`

如果客户端给了工具,模型必须有能力返回工具调用。网关不能删掉工具定义再让请求“纯聊天”通过,否则客户端会误以为工具可用。

### 4.3 输出约束

- `json_mode`
- `json_schema`
- `structured_output`
- `tool_calls`
- `reasoning_content`
- `citations`

如果用户要求 JSON schema,候选路径必须真的支持 schema 约束,不能只靠 prompt 希望模型输出 JSON。

### 4.4 状态语义

- `previous_response_id`
- `store`
- `conversation/session`
- `cache_control`
- `prompt_cache`

如果请求要求 server-side state,候选上游必须真的能延续状态。不能把 stateful 请求当 stateless chat 转发。

### 4.5 推理与预算语义

- `reasoning_effort`
- `thinking_budget`
- `extended_thinking`
- `max_tokens`
- `max_completion_tokens`

这些字段影响模型内部行为和成本,不能随意丢弃或误映射。

### 4.6 流式协议语义

- `stream`
- `stream_options.include_usage`
- `streaming_tool_calls`
- partial usage
- SSE event contract

支持非流式 tools 不等于支持流式 tools。

### 4.7 治理约束

- region
- data retention
- no training
- tenant policy
- key policy
- budget
- rate limit
- PII / data policy

即使模型和 provider 支持某能力,也可能因平台或租户策略被禁止。

### 4.8 计费与观测语义

- usage
- token details
- cached tokens
- tool execution cost
- request id
- provider id
- fallback path

如果响应字段不完整,会影响账务、审计和排障。

## 5. 当前抽象为什么会漏 tools / MCP

当前代码把 `tools` 分散表示为:

- request body param: `tools`, `tool_choice`
- route capability: `tools`, `streaming_tools`, `no_streaming_tools`
- provider param capability: `internal/providercaps`
- adapter/convert 实现: `convert.StandardToOpenAI/Anthropic/Gemini`
- response parser 行为: `tool_calls` / stream delta handling

但没有统一成:

```text
RequestRequirement <= CandidateExecutionCapability
```

所以 MiniMax-M3 出现了典型断裂:

1. MiniMax 官方支持 function tools。
2. 纯聊天可通过 `api_type=openai` 的通用 OpenAI adapter。
3. 请求带 `tools` 后触发 high-risk param gate。
4. `providercaps` 静态表没有 MiniMax provider_id。
5. 网关在 routing 阶段返回 `unsupported_param param=tools`。

如果未来新增 MCP,按当前机制可能会散落成:

- `mcp_tools` capability
- `mcp_servers` param
- `mcp` providercaps
- adapter special case
- route config
- event field
- billing field

这会重复 MiniMax tools 的问题。

## 6. 正确的核心抽象:RequestRequirement

请求进入网关后,除了 decode 成 `StandardRequest`,还应提取一个规范化的 `RequestRequirement`。

示例:function tools 请求:

```json
{
  "task": "chat",
  "input_modalities": ["text"],
  "required_features": ["function_tools"],
  "required_params": ["tools", "tool_choice"],
  "feature_constraints": {
    "tool_choice": "auto",
    "stream": false
  },
  "output_contract": "openai.chat_completions"
}
```

示例:MCP 请求:

```json
{
  "task": "chat",
  "required_features": ["mcp_tools"],
  "required_params": ["mcp_servers", "tools"],
  "external_execution": true,
  "output_contract": "openai.responses"
}
```

示例:web search 请求:

```json
{
  "task": "chat",
  "required_features": ["web_search"],
  "server_side_tools": true,
  "output_contract": "responses"
}
```

Admission 的核心判断应变成:

```text
RequestRequirement <= EffectiveCandidateCapability
```

而不是:

```text
provider_id 是否在 providercaps 里?
route capabilities 是否包含 tools?
```

## 7. 能力应按四层分工

### 7.1 Model Capability

模型本身是否具备能力:

- `chat`
- `vision`
- `function_tools`
- `reasoning`
- `json_schema`
- `mcp_tools`
- `web_search`

这是模型事实能力。

### 7.2 Provider / Binding Capability

这条上游 API + provider + binding 是否能承接某语义:

- OpenAI tools
- Anthropic tools
- Gemini functionDeclarations
- MCP server-side tools
- streaming tool calls
- `tool_choice` values
- `response_format` variants

这是协议执行能力。

### 7.3 Route / Policy Capability

当前供应链、租户、产品、key 是否允许某能力:

- 这个账号是否开放 tools
- 这个客户是否允许 web_search
- 这个区域是否允许外部工具
- 这个 key 是否允许 MCP
- 当前预算/风控是否允许

这是业务治理能力。

### 7.4 Adapter / Translator Capability

网关代码是否真的实现了转换与响应解析:

- OpenAI tools -> Anthropic tools
- OpenAI tools -> Gemini functionDeclarations
- Responses built-in tools -> native Responses only
- MCP -> provider-specific execution model
- stream tool delta parsing

这是代码实现能力。

只有四层都满足,请求才能执行。

## 8. 推荐的能力合同结构

### 8.1 Binding 级能力合同

建议在 `protocol_bindings` 或 provider runtime config 中补充:

```json
{
  "name": "minimax-openai-chat",
  "task": "chat",
  "outbound_protocol": "openai",
  "auth_scheme": "bearer",
  "translator_key": "standard_to_openai",
  "supported_features": ["function_tools"],
  "supported_params": ["tools", "tool_choice"],
  "unsupported_params": ["response_format", "reasoning_effort"],
  "constraints": {
    "tool_choice": ["auto", "none"],
    "streaming_tools": false
  }
}
```

### 8.2 Provider 参数能力合同

如果不放在 binding 上,也可以放在 provider runtime config:

```json
{
  "id": "minimax",
  "api_types": ["openai"],
  "param_capabilities": {
    "openai.chat_completions": {
      "supported": ["model", "messages", "tools", "tool_choice", "stream"],
      "unsupported": ["response_format", "reasoning_effort"],
      "constraints": {
        "tool_choice": ["auto", "none"],
        "streaming_tools": false
      }
    }
  }
}
```

### 8.3 错误原因分层

拒绝时不应只返回笼统 `unsupported_param`,内部 metadata / DecisionTrace 至少区分:

| 拒绝来源 | 示例 code / internal reason |
|---|---|
| 模型不支持 | `model_capability_not_supported` |
| 路由/策略不允许 | `policy_capability_not_allowed` |
| provider/binding 不支持 | `binding_feature_not_supported` / `binding_param_unsupported` |
| adapter 未实现 | `adapter_feature_not_implemented` |
| 参数值不支持 | `param_value_not_supported` |

外部 envelope 可以保持兼容,但内部必须可诊断。

## 9. 对现有 binding redesign 的补充要求

`docs/2026-05-27-binding-based-routing-redesign.md` 的 `protocol_bindings[]` 仍然必要,但它不是完整 capability system。

它当前解决的是:

```text
用哪个协议 / path / auth / translator / adapter 发出请求
```

还必须补充:

```text
这个 provider/binding 对 chat 内部哪些 request features 和 high-risk params 负责
```

因此 redesign 后续应增加三项要求:

1. **Feature extraction**:decoder 后统一生成 `RequestRequirement`。
2. **Binding feature capability**:candidate binding 必须声明或继承 `supported_features/supported_params/constraints`。
3. **Binding-aware admission**:先解析 candidate binding,再做 feature/param gate;不再只用 provider_id 查静态 `providercaps`。

目标顺序:

```text
request -> RequestRequirement -> route candidates -> candidate bindings -> effective capability gate -> key selection -> outbound execution
```

而不是当前:

```text
request -> route candidates -> provider_id/providercaps gate -> binding resolve -> outbound execution
```

## 10. 防复发验收矩阵

| Case | 输入 | 期望 |
|---|---|---|
| Dynamic OpenAI-compatible provider + tools | provider_id 不在静态表,但 binding/outbound=openai 且声明支持 `function_tools` | 不因 provider_id 未注册而 `unsupported_param` |
| Unknown provider + tools | 无 api_type/binding/feature capability | 继续 fail-closed |
| 模型缺能力 | binding 支持 tools,模型/route 不声明 tools | `model/route capability_not_supported` |
| binding 缺能力 | 模型/route 有 tools,binding 不支持 tools | `binding_feature_not_supported` |
| adapter 缺实现 | 模型/provider 都声明 MCP,但 adapter 无 MCP translator | `adapter_feature_not_implemented` |
| tool_choice value 限制 | `tool_choice=required`,binding 只支持 `auto/none` | `param_value_not_supported` |
| stream tools | `stream=true + tools`,binding `streaming_tools=false` | 明确拒绝,不静默转纯聊天 |

## 11. 最终原则

以后不应再问:

```text
这个 provider 支不支持 tools 参数?
```

而应问:

```text
这个请求需要哪些语义能力?
这条候选执行路径能否完整满足这些语义能力?
不能满足是模型、provider/binding、policy 还是 adapter 哪一层不满足?
```

网关的长期方向是:代码维护 capability taxonomy 和少数内置 adapter capability;provider/binding 支持哪些 request features 和 params 由 control/publisher 下发并被 gateway 校验。这样新增 MCP、web_search、code_interpreter、file_search、computer_use 等能力时,不会再因为 provider_id 未进入 Go 静态表而出现“官方支持但网关不放行”的问题。

## 12. 落地动作清单

### 12.1 main 分支 MiniMax 短期修复

- 增加 MiniMax provider param capability,provider id 必须与生产 `ModelRoute.ProviderID` 一致。
- 只声明官网已确认支持的参数,不要直接继承完整 OpenAI 参数集。
- MiniMax-M3 route/model capability 增加 `tools` 或 `function_tools`。
- 如未验证 `stream + tools`,先显式声明 `no_streaming_tools` 或 `streaming_tools=false`。
- 增加 `provider_id=minimax + tools/tool_choice:auto` 的 routing 回归测试。

### 12.2 binding redesign 中期补充

- decoder 后生成 `RequestRequirement`,统一描述请求需要的 features、params、value constraints、output contract。
- `protocol_bindings[]` 或 provider runtime config 增加 `supported_features/supported_params/unsupported_params/constraints`。
- admission 顺序调整为 binding-aware,不能在 binding resolve 前仅凭 provider_id 静态 `providercaps` 拒绝 high-risk param。
- DecisionTrace / admindebug 暴露每层能力来源和拒绝来源。
- 对 OpenAI-compatible 新 provider 增加 contract fixture,覆盖纯 chat、tools、stream、error envelope、usage 字段。

### 12.3 后续 MCP / web_search / code_interpreter 防复发

- 每个新增能力先定义 request feature,再定义 provider/binding/adapter/policy 四层 capability。
- 不允许 adapter 静默丢弃用户显式请求的能力字段。
- 不允许仅因 provider id 未进入 Go 静态表就拒绝 runtime 已声明支持的 binding。
- 对 server-side tools 与 client-side function tools 分开建模,避免把 MCP 当成普通 `tools` 参数处理。
- 对流式能力单独建模,避免把“支持非流式 tools”等同于“支持 stream tools”。

## 13. 新分支仍存在的设计问题:只配置化了协议,没有配置化请求能力

### 13.1 问题定义

新分支的 `protocol_bindings[]` 已经把“出站协议选择”从 legacy `api_type` 中拆出来,这是正确方向。但它当前主要表达的是:

```text
这个 provider/binding 用哪个 outbound_protocol 发出去
这个 provider/binding 用哪个 path/auth/translator/adapter bundle
这个 provider/binding 接受哪个 inbound protocol + coarse capability + request_contract
```

它还没有表达:

```text
这个 provider/binding 支持哪些 request features
这个 provider/binding 支持哪些 OpenAI/Anthropic/Gemini 参数
这些参数的 value domain 是什么
哪些 feature 组合不支持
adapter 是否真的实现了这些语义
```

因此新分支仍然可能出现同类问题:

```text
provider 声明 outbound_protocol=openai
纯 chat 可以走 openai adapter
请求一旦带 tools/response_format/reasoning_effort/stream_options 等 high-risk params
RequestPolicyFilter 在 binding resolve 之前用 provider_id 查 static providercaps
provider_id 不在 static registry 中就 fail-closed
请求到不了 openai adapter
```

这说明新分支解决了“怎么发出去”,但还没有解决“这条候选执行路径能否完整承接请求语义”。

### 13.2 代码证据

当前 `ProtocolBinding` 只有协议执行字段,没有参数/feature 合同字段:

- `internal/configsync/types.go`: `ProtocolBinding.Name/Priority/Accepts/OutboundProtocol/PathPrefix/AuthScheme/TranslatorKey/CompatAPIType`
- 缺失: `capability_profiles/supported_features/unsupported_features/supported_params/unsupported_params/param_constraints/feature_constraints`

当前 planner 顺序仍然是:

```text
route candidates
  -> NewRequestPolicyFilter
  -> RequestPolicyFilter.Filter
  -> resolveProtocolBinding
  -> OutboundSpec
```

对应代码:

- `internal/routing/planner.go`:先构造并执行 `NewRequestPolicyFilter(rc, resolved)`。
- `internal/routing/planner.go`:后续循环中才调用 `resolveProtocolBinding(...)`。

当前 high-risk param gate 仍然依赖静态 provider registry:

- `internal/routing/policy_filter.go`: `highRiskParams` 写死 `tools/tool_choice/response_format/reasoning_effort/stream_options`。
- `internal/routing/policy_filter.go`: `supportsRequiredParams(providerID)` 调用 `providercaps.Get(providerID)`。
- `internal/providercaps/openai_compatible.go`:静态登记 `deepseek/kimi/hunyuan/qwen/cohere/mistral/groq/doubao/zhipu/azure`,但没有 runtime provider/binding 参数能力。

因此,即使某个新厂商完全兼容 OpenAI 协议,只要它的 provider id 未进入 `internal/providercaps`,并且请求带 high-risk params,仍然可能被 gateway 自己拦截。

### 13.3 为什么这是设计问题

`provider_id -> static providercaps` 的粒度太粗,原因是:

1. provider id 是实例标识,不是协议/能力事实。
2. 同一 provider 可能有多个 binding,不同 binding 支持不同参数。
3. OpenAI-compatible 不等于 OpenAI full-compatible,需要声明参数和值域差异。
4. 参数支持不是简单 bool,还包括 value constraints 和 feature combination constraints。
5. 新增完全兼容已有协议的厂商不应该要求 gateway 发版。

正确的判断对象不是 provider id,而是候选执行路径:

```text
route + provider + binding + adapter + policy + model
```

准入判断应是:

```text
RequestRequirement <= EffectiveCandidateCapability
```

而不是:

```text
providercaps.Get(providerID) 是否命中
```

### 13.4 解决方案

#### 13.4.1 扩展 binding capability contract

建议在 `protocol_bindings[]` 上增加能力合同字段:

```json
{
  "name": "minimax-openai-chat",
  "accepts": [
    {
      "protocol": "openai",
      "capabilities": ["chat"],
      "request_contract": "chat_completions"
    }
  ],
  "outbound_protocol": "openai",
  "auth_scheme": "bearer",
  "translator": "standard_to_openai",
  "capability_profiles": [
    "openai.chat_completions.base",
    "openai.chat_completions.tools"
  ],
  "supported_features": ["function_tools"],
  "supported_params": ["tools", "tool_choice"],
  "unsupported_params": ["response_format", "reasoning_effort", "stream_options"],
  "param_constraints": {
    "tool_choice": ["auto", "none"]
  },
  "feature_constraints": {
    "streaming_tools": false
  }
}
```

字段含义:

| 字段 | 作用 |
|---|---|
| `capability_profiles` | 继承内置协议能力模板,避免每个厂商重复列参数 |
| `supported_features` | 声明语义能力,如 `function_tools/json_schema/reasoning/vision` |
| `supported_params` | 声明该 binding 放行并保真的请求参数 |
| `unsupported_params` | 声明该 binding 明确不支持的参数 |
| `param_constraints` | 声明参数值域,如 `tool_choice` 只支持 `auto/none` |
| `feature_constraints` | 声明组合约束,如不支持 `stream + tools` |

#### 13.4.2 引入 capability profile

新增完全兼容已有协议的 provider 不应该重复配置所有参数。应内置 profile:

```text
openai.chat_completions.base
openai.chat_completions.tools
openai.chat_completions.structured_output
openai.chat_completions.full
openai.responses.base
anthropic.messages.base
gemini.generate_content.base
```

完全兼容 OpenAI Chat Completions 的 provider 可以只配置:

```json
{
  "outbound_protocol": "openai",
  "translator": "standard_to_openai",
  "capability_profiles": ["openai.chat_completions.full"]
}
```

部分兼容的 provider 则在 profile 基础上覆盖:

```json
{
  "capability_profiles": ["openai.chat_completions.base", "openai.chat_completions.tools"],
  "unsupported_params": ["response_format", "reasoning_effort"],
  "feature_constraints": {
    "streaming_tools": false
  }
}
```

#### 13.4.3 调整 planner 顺序

目标顺序:

```text
request
  -> Decode StandardRequest
  -> Extract RequestRequirement
  -> route candidates
  -> resolve candidate bindings
  -> compute EffectiveCandidateCapability
  -> binding-aware admission
  -> key selection
  -> OutboundSpec
  -> upstream execution
```

关键变化:

- 先解析候选 binding,再做 feature/param gate。
- `RequestPolicyFilter` 不再对已声明 runtime binding capability 的 provider 使用 `providercaps.Get(providerID)` 拦截 high-risk params。
- 如果没有 runtime binding capability,再进入 legacy fallback。

兼容期判断顺序:

```text
1. 有 binding capability contract -> 使用 binding capability 判断
2. 无 binding capability,provider 在 static providercaps -> 使用 providercaps fallback
3. 两者都没有 -> high-risk params fail-closed,plain chat fail-open 或按策略 fail-closed
```

#### 13.4.4 分层错误原因

内部 reject reason 应区分:

| 来源 | internal reason |
|---|---|
| 模型不支持 | `model_capability_not_supported` |
| 路由/租户策略不允许 | `policy_capability_not_allowed` |
| binding 不支持 feature | `binding_feature_not_supported` |
| binding 不支持参数 | `binding_param_unsupported` |
| 参数值不支持 | `param_value_not_supported` |
| feature 组合不支持 | `feature_combination_not_supported` |
| adapter 未实现 | `adapter_feature_not_implemented` |

外部可以继续返回兼容 OpenAI 的 `unsupported_param`,但 DecisionTrace / admindebug / logs 必须暴露真实来源。

#### 13.4.5 回归测试矩阵

| Case | 输入 | 期望 |
|---|---|---|
| dynamic OpenAI-compatible provider + tools | provider id 不在 `providercaps`,binding 声明支持 `tools/tool_choice` | 通过,不因 provider id 未登记而拒绝 |
| dynamic provider 未声明 tools | 请求带 `tools`,binding 未声明 | `binding_param_unsupported` |
| route/model 未声明 tools | binding 支持 tools,route/model 缺 tools | `capability_not_supported` |
| tool_choice value 不支持 | binding 只支持 `auto/none`,请求 `required` | `param_value_not_supported` |
| stream + tools 不支持 | `stream=true + tools`,binding `streaming_tools=false` | `feature_combination_not_supported` |
| 完全兼容 OpenAI provider | 继承 `openai.chat_completions.full` | 不需要 provider-specific Go 代码 |
| unknown provider + high-risk param | 无 binding capability,无 static caps | fail-closed |
| adapter 未实现 feature | binding 声明 MCP,adapter 未实现 MCP translator | `adapter_feature_not_implemented` |

## 14. 全链路代码写死点审计

原则:代码里只能写“网关自身实现的协议、translator、adapter、parser、auth scheme、feature taxonomy”。厂商是否支持某个已有协议的某个参数/feature,应由 runtime config / binding contract / model catalog / route policy 表达。

### 14.1 当前仍偏厂商化或静态化的点

| 位置 | 当前写死内容 | 风险 | 目标形态 |
|---|---|---|---|
| `internal/providercaps/*` | provider id 到 supported/unsupported params 的静态表 | 新 OpenAI-compatible provider 涉及 high-risk params 时需要发版 | 迁移为 binding capability contract + profile fallback |
| `internal/routing/policy_filter.go` | `highRiskParams` 静态列表 + `providercaps.Get(providerID)` | admission 在 binding resolve 前发生,误拦 runtime 已声明支持的 provider | high-risk param taxonomy 可代码内置,但判断必须 binding-aware |
| `internal/providerprofile/builtin_*.go` | legacy `api_type` 到 profile/bundle/auth 的 builder | 新厂商如果不用现有 `openai` api_type,可能被迫新增 builder | 新分支以 `protocol_bindings` 为主;仅新增协议/URL/auth 变体才新增 builder 或逐步废弃 |
| `internal/upstream/bundle_templates.go` | adapter bundle 注册表 | 合理的代码边界;新增真正协议/厂商私有 wire shape 需要代码 | 保留为 code-bound protocol adapter registry |
| `internal/bindingspec/spec.go` | inbound/outbound protocol、auth_scheme、translator 枚举 | 合理的代码边界;新增协议/auth/translator 才需要代码 | 保留;不要把普通厂商名加入 outbound protocol |
| `internal/bindingspec/runtime.go` | protocol path template、outbound protocol 到 adapter bundle 映射 | 合理的协议级静态表;厂商 base path 应走 `PathPrefix` | 保留协议模板;厂商差异放 binding `path_prefix` |
| `internal/configsync/provider_protocol_bindings_validate.go` | binding 字段只校验协议/path/auth/translator,没有校验 capability contract | 配置无法声明 tools/response_format 等参数能力 | 增加 capability contract schema 校验 |
| `internal/upstream/transport.go` embeddings switch | embeddings 按 bundle 分派 Gemini/Azure/GLM/Doubao/OpenAI | 对不同 embeddings wire shape 需要代码;但 OpenAI-compatible embeddings 不应新增厂商分支 | 改为 protocol/binding-aware adapter registry,普通 OpenAI-compatible 走 OpenAI embed adapter |
| `internal/upstream/sse_parsers.go` | 按 upstream protocol 选择 SSE parser | 合理的协议级代码;未知协议 fallback 只是兼容 | 保留;新增真正 stream wire shape 才新增 parser |
| `internal/response/contract_patch.go` | 按 wire protocol patch usage/response | 合理的协议级代码;厂商 usage 扩展需谨慎 | 协议级保留;厂商字段保真通过 usage extras/contract fixture 验证 |

### 14.2 哪些写死是合理的

以下内容属于 gateway 自身实现边界,必须由代码控制:

- inbound decoder: OpenAI / Responses / Anthropic / Gemini 等入口协议。
- outbound protocol adapter: OpenAI / Anthropic / Gemini / AzureOpenAI / DoubaoArk / GLM / CohereV2 等真实 wire shape。
- translator: `standard_to_openai` / `standard_to_anthropic` / `standard_to_gemini` 等转换函数。
- auth scheme 实现: bearer / x-api-key / azure-key / google-key / jwt-or-bearer。
- path template: 某协议的标准 endpoint 模板。
- SSE parser / response parser: 不同 wire shape 的解析实现。
- feature taxonomy: `function_tools/json_schema/vision/reasoning/mcp_tools/web_search` 等能力类型。

这些变更代表“网关代码能力新增”,需要发版。

### 14.3 哪些写死不合理

以下内容不应写死在 gateway 代码中:

- 某个普通 OpenAI-compatible 厂商是否支持 `tools`。
- 某个普通 OpenAI-compatible 厂商是否支持 `response_format`。
- 某个普通 OpenAI-compatible 厂商的 `tool_choice` 支持哪些值。
- 某个普通 OpenAI-compatible 厂商是否支持 `stream + tools`。
- 某个模型是否支持 vision/tools/reasoning。
- 某条 route 是否允许 tools/web_search/code_interpreter。
- 某个 key/tenant 是否允许外部工具或数据出境。

这些应来自:

```text
provider protocol_bindings capability contract
model catalog capabilities
route policy
tenant/key policy
control/publisher runtime config
```

### 14.4 判定规则

新增厂商时按以下规则判断是否需要改代码:

| 情况 | 是否需要改代码 | 原因 |
|---|---|---|
| 完全兼容已有 OpenAI Chat Completions 协议 | 否 | 配置 `outbound_protocol=openai` + capability profile 即可 |
| 部分兼容 OpenAI 协议,仅参数有差异 | 否 | 用 `unsupported_params/constraints` 表达 |
| OpenAI-compatible 但 path prefix 不同 | 否 | 用 binding `path_prefix` 表达 |
| OpenAI-compatible 但 auth 是现有 auth scheme | 否 | 用 binding `auth_scheme` 表达 |
| OpenAI-compatible 但返回/stream shape 不同 | 是 | 需要 response/SSE parser 或 adapter |
| 新增非 OpenAI/Anthropic/Gemini 等协议 | 是 | 需要新增 protocol adapter |
| 新增 auth scheme,现有无法表达 | 是 | 需要新增 auth builder |
| 新增 request feature taxonomy,如 MCP server-side execution | 是 | 需要网关理解和治理该语义 |
| 某模型开启/关闭 tools/vision/reasoning | 否 | model catalog / route policy 配置 |

### 14.5 对 MiniMax 的定位

MiniMax 如果采用 OpenAI-compatible Chat Completions,并且 request/response/stream/error/usage 都符合 OpenAI wire shape,则不需要 MiniMax 专属 adapter,也不应该把 MiniMax 写成新的 outbound protocol。

它应该是:

```text
outbound_protocol = openai
translator = standard_to_openai
adapter_bundle = openai
provider/binding capability = runtime config 声明支持 tools/tool_choice 等
```

MiniMax 当前 tools 问题不是协议 adapter 问题,而是 `provider_id -> static providercaps` 在 binding-aware admission 前拦截了 high-risk params。

### 14.6 迁移建议

迁移顺序:

1. 在 `ProtocolBinding` 上增加 capability contract 字段,并做 configsync schema 校验。
2. decoder 后生成 `RequestRequirement`,统一提取 request features/params/value constraints。
3. planner 先 resolve candidate binding,再做 binding-aware admission。
4. `providercaps` 降级为 legacy fallback 或内置 profile 来源,不再作为主判断入口。
5. admindebug/DecisionTrace 暴露 effective capability 和 reject source。
6. 建立 provider contract fixture,保证“配置声明支持”与真实 wire 行为一致。

最终目标:

```text
完全兼容已有协议的 provider,通过配置接入,不改 gateway 代码。
只有新增协议、translator、parser、auth scheme、feature taxonomy 或厂商私有 wire shape 时,才改 gateway 代码。
```

## 15. 建设原则:网关适配协议,不适配厂商

### 15.1 核心判据

后续网关建设以以下判据作为边界:

```text
代码只应固化网关自己实现的东西:
协议解析/装配、translator、parser、auth 算法、能力分类法。

某个厂商/模型支不支持某协议的某能力,这是事实声明,必须是下发数据。

区分方法:
换一个厂商/模型,如果要动的是“实现”,那是代码;
如果动的只是“事实声明”,那必须是配置。
```

这意味着:

```text
新增厂商 != 新增代码
新增模型 != 新增代码
新增协议 / 新 wire shape / 新 translator / 新 parser / 新 auth 算法 / 新 feature taxonomy = 新增代码
```

网关核心价值是协议适配和协议间转换,不是 provider-by-provider 特判。

### 15.2 请求生命周期中的配置/代码边界

| 阶段 | 关键文件/模块 | 性质 | 换厂商是否应改代码 | 换模型是否应改代码 |
|---|---|---|---|---|
| 协议接入 inbound decode | `internal/ingress/decoder_registry.go` | 代码绑定 | 否,除非新增入口协议 | 否 |
| 用户鉴权准入 | `internal/auth/*` | 配置/策略驱动 | 否 | 否 |
| 能力/参数准入 | `internal/routing/policy_filter.go`, `internal/providercaps/*` | 当前静态代码表,这是错位点 | 当前可能要,目标不应要 | 当前部分可能,目标不应要 |
| 路由决策 | `internal/routing/planner.go`, model catalog | 配置驱动 | 否 | 否,catalog/route 改配置 |
| binding 解析 | `internal/routing/binding_resolver.go`, `internal/bindingspec/*` | 混合:选择是配置,枚举/模板是代码 | 否,声明 binding | 否 |
| 供应商级流控 | provider control / runtime | 配置驱动 | 否 | 否 |
| 请求适配转发 | `internal/upstream/*`, `internal/convert/*` | 代码绑定,按 outbound protocol/wire shape | 同协议否;新 wire shape 是 | 否 |
| 响应处理 | `internal/upstream/sse_parsers.go`, `internal/response/*` | 代码绑定,按 wire shape | 真兼容否;响应/stream shape 不同是 | 否 |
| 观测采集 | `internal/observe/*` | 事实事件/配置驱动 | 否 | 否 |
| 后台运行时 | `internal/runtime/*` | 配置驱动 | 否 | 否 |

理想状态下,一个真 OpenAI-compatible 厂商接入应该只改:

```text
provider binding 配置
model catalog / route 配置
key / policy 配置
provider/binding capability contract
```

不应改 gateway 代码。

### 15.3 按扩展轴定义是否需要代码

| 扩展轴 | 是否应改代码 | 应改位置 | 当前状态 |
|---|---|---|---|
| 新模型,协议/能力都已有 | 否 | model catalog / route capabilities | 基本达标 |
| 新厂商,纯 OpenAI-compatible chat | 否 | provider binding + catalog | 纯 chat 通常可跑;high-risk params 仍受静态表影响 |
| 新厂商,参数子集不同 | 否 | binding `unsupported_params/constraints` | 未达标,字段还未建 |
| 新厂商,path prefix 不同 | 否 | binding `path_prefix` | 基本达标 |
| 新厂商,auth 是已有种类 | 否 | binding `auth_scheme` | 基本达标 |
| 新厂商,响应/usage/SSE shape 不同 | 是 | parser / adapter / contract fixture | 合理,但必须由 fixture 证明差异 |
| 新出站协议 | 是 | adapter bundle + `bindingspec` enum/template | 合理 |
| 新 auth 算法 | 是 | auth scheme 实现 | 合理 |
| 新 request feature taxonomy | 是,一次性 | `RequestRequirement` taxonomy + 四层能力建模 | 合理;已有 feature 的开关应回到配置 |
| 某模型开/关 tools/vision/reasoning | 否 | model catalog / route policy | 依赖 capability gate 改造完成 |

关键结论:

```text
真正应该导致代码变化的只有:
新协议、新 auth 算法、新 wire/stream shape、新 feature taxonomy。

已有协议上的厂商/模型能力差异,必须是配置。
```

### 15.4 四层能力的归属

| 层 | 回答的问题 | 归属 | 配置/代码 |
|---|---|---|---|
| Model Capability | 模型本身能不能 | model catalog capabilities / route capabilities | 配置 |
| Provider/Binding Capability | 这条上游 + 协议能不能承接 | `protocol_bindings` capability contract | 配置 |
| Route/Policy Capability | 租户/key/区域/策略允不允许 | route / tenant / key policy | 配置 |
| Adapter/Translator Capability | 网关代码是否实现转换、解析、执行 | `convert/*`, `upstream/*`, parser | 代码 |

只有第四层是代码实现边界。前三层如果写成代码,就会重新回到“来一个厂商/模型适配一遍”。

### 15.5 响应侧兼容必须成为硬门禁

“OpenAI-compatible”不能只看请求能否发出。很多厂商在响应侧自称兼容,但实际差异会影响账务、SSE、工具调用和错误处理。

必须验证:

- non-stream response 的 `choices/message/tool_calls/finish_reason/usage`。
- stream response 的 `delta/tool_calls/index/arguments` 分片拼接。
- SSE `[DONE]`、空 chunk、final usage chunk、`stream_options.include_usage`。
- usage 字段: `prompt_tokens/input_tokens/cached_tokens/reasoning_tokens` 等。
- finish_reason 取值集: `stop/length/tool_calls/content_filter` 及厂商私有值。
- error envelope: status code、error type、code、param、message。

因此,“配置化接入”的前提不是厂商口头声明兼容,而是:

```text
provider contract fixture / conformance oracle 全绿
```

如果 fixture 不绿:

```text
要么通过 unsupported_params/constraints 明确限制;
要么新增 parser/adapter,把差异变成网关代码能力。
```

### 15.6 接入 SOP

```text
新接入对象?
├─ 新模型,协议/能力已有
│  └─ 仅改 ModelCatalog / route / capabilities                         [0 代码]
├─ 新厂商
│  ├─ 出站协议已有(OpenAI/Anthropic/Gemini/GLM/...)
│  │  ├─ 响应/usage/SSE conformance fixture 全绿?
│  │  │  ├─ 是 -> binding + capability profile + catalog               [0 代码]
│  │  │  └─ 否 -> 新增 parser/adapter 或声明 unsupported/constraints    [按差异决定]
│  │  ├─ path 不同 -> binding.path_prefix                              [0 代码]
│  │  ├─ auth 是已有种类 -> binding.auth_scheme                         [0 代码]
│  │  └─ 参数子集不同 -> unsupported_params/param_constraints           [0 代码]
│  └─ 新出站协议 / 新 auth 算法 / 新 wire shape
│     └─ adapter bundle / auth scheme / parser                          [代码]
└─ 新能力(MCP/web_search/code_interpreter/...)
   ├─ 网关还不认识该能力 -> feature taxonomy + 四层能力建模             [代码,一次性]
   └─ 已有能力在某 provider/model 上开关 -> binding/catalog/policy       [0 代码]
```

这份 SOP 的目标是让“完全兼容已有协议的 provider,配置接入不改代码”成为可执行流程。

### 15.7 对当前新分支的直接要求

为让上述 SOP 成立,新分支必须补齐两项硬能力:

1. **binding-aware admission**

   当前顺序仍是:

   ```text
   route candidates -> RequestPolicyFilter(provider_id/providercaps) -> resolveProtocolBinding
   ```

   目标顺序必须改为:

   ```text
   RequestRequirement -> route candidates -> resolve candidate binding -> EffectiveCapability -> binding-aware admission
   ```

   否则 binding 即使声明支持 `tools`,也会在 binding 解析前被 static `providercaps` 闸门拦掉。

2. **binding capability contract**

   `ProtocolBinding` 必须增加:

   ```text
   capability_profiles
   supported_features / unsupported_features
   supported_params / unsupported_params
   param_constraints
   feature_constraints
   ```

   并在 `configsync` 中校验 schema,在 admindebug / DecisionTrace 中暴露 effective capability 与 reject source。

### 15.8 结论

这不是 MiniMax 的特殊问题,而是网关建设边界问题。

最终目标:

```text
Gateway adapts protocols, not vendors.
Provider is a runtime binding instance, not a code branch.
Provider/model capability facts are data, not code.
Only protocol implementation, translator, parser, auth algorithm, and feature taxonomy are code.
```

只要这个边界不落实,后续任何 OpenAI-compatible 厂商在 `tools/response_format/reasoning_effort/stream_options/MCP` 等能力上都会继续重复 MiniMax tools 事件。

## 16. 后续落地方案

整体设计、当前分支代码对齐、重构任务列表与质量保障方案见:

- `docs/2026-06-02-protocol-capability-routing-overall-design-and-task-plan.md`
- `docs/2026-06-02-llm-compatibility-adaptation-governance-plan.md`

其中 `2026-06-02-llm-compatibility-adaptation-governance-plan.md` 是后续兼容与适配治理的新执行基线,整合 LiteLLM 的 provider/model 广度治理与 rd-llm-adapter 的 stateful stream parser、StandardEvent、ordered content truth、fixture replay 等深度协议经验。

## 16. 2026-06-02 补充:OpenAI-compatible 扩展 Profile 与字段处置

MiniMax / Kimi / GLM 的问题必须按面处理,不是逐 provider 增加 adapter。OpenAI-compatible provider 的正确模型是:

```text
OpenAI Chat Completions base profile
  + openai.chat_completions.tools / streaming_usage / structured_output
  + provider extension profile(minimax.openai_chat.thinking 等)
  + binding-local override
  + route/model capability
```

### 16.1 Profile 组合与继承

`capability_profiles` 支持组合多个 profile。内置 profile 可以通过 `includes` 继承其他 profile,本地 `unsupported_params/unsupported_features` 始终覆盖继承来的 supported 集合。

示例:

```yaml
capability_profiles:
  - openai.chat_completions.base
  - openai.chat_completions.tools
  - openai.chat_completions.streaming_usage
  - minimax.openai_chat.thinking
  - minimax.openai_chat.response_extensions
unsupported_params:
  - logprobs
  - parallel_tool_calls
```

### 16.2 Field Disposition

同一个 `outbound_protocol=openai` 下,不同 provider 可以有不同私有字段。字段行为不应散落在 converter 的硬编码里,而应通过 binding-scoped field disposition 描述:

```yaml
field_disposition:
  request:
    thinking: preserve
    reasoning_split: preserve
  response:
    reasoning_details: preserve_vendor_extra
    input_sensitive: preserve_vendor_extra
    output_sensitive: preserve_vendor_extra
    base_resp: preserve_vendor_extra
```

动作枚举由 gateway 代码集中定义,用于配置校验和 converter/formatter 决策:

- `preserve`: 原样保留。
- `adapt`: 转换为目标协议等价字段。
- `drop`: 低风险字段允许丢弃。
- `reject`: 请求携带则拒绝。
- `preserve_vendor_extra`: 进入 vendor extras / observability。
- `passthrough_raw`: 仅 zero-copy 同协议场景原样穿透。

### 16.3 当前实施状态

当前分支已落地:

- `capabilityprofile.Profile.Includes` 与 profile 组合 merge。
- `minimax.openai_chat.thinking` / `minimax.openai_chat.response_extensions` 内置 extension profile。
- `ProtocolBinding.field_disposition` 配置与校验。
- planner 将 effective field disposition 写入 `OutboundSpec`。
- OpenAI converter 按 binding disposition 保留 MiniMax `thinking` / `reasoning_split`,默认 OpenAI 路径继续 drop。
- OpenAI response parser 保留 `reasoning_details` 与 MiniMax sensitive/base_resp 字段到标准响应/vendor extras。
- Kimi/GLM tools 诊断测试证明:route/model 声明 `tools` 后可通过,问题不是新增 adapter。

## 17. 2026-06-02 补充:Kimi K2.6 固定采样参数兼容策略

### 17.1 问题定位

生产日志和外部验证显示,`kimi-k2.6` 的 minimal chat、`tools`、`response_format`、`stream_options` 可以成功,但客户端显式携带部分采样参数时会被上游拒绝:

```text
temperature != 1   -> upstream 400: invalid temperature: only 1 is allowed for this model
top_p != 0.95      -> upstream 400: invalid top_p: only 0.95 is allowed for this model
empty user content -> upstream/client request validation error
```

这不是当前网关的协议适配 bug,也不是 `tools` 类能力被网关拦截的问题。它属于模型固定参数约束:该模型不接受客户端用 OpenAI 默认采样参数覆盖上游固定值。

但如果网关完全透明透传,ChatWise 等 OpenAI-compatible 客户端默认携带 `temperature/top_p` 时,用户体感会变成“别的转发站能用,我们不能用”。因此这类问题不能只用“上游报错”结束,需要进入兼容治理。

### 17.2 LiteLLM 参考结论

LiteLLM 的 Moonshot/Kimi adapter 不是为 `kimi-k2.6` 完整硬编码固定值策略。它主要做了 provider 级 OpenAI-compatible 转发与少量 Moonshot normalize:

- `moonshot/kimi-k2.6` 在模型表中声明 `supports_function_calling/supports_reasoning/supports_tool_choice/supports_vision` 等能力。
- `temperature > 1` 会被截断为 `1`。
- `temperature < 0.3 && n > 1` 会被提升到 `0.3`。
- 未看到针对 `kimi-k2.6` 把任意 `temperature` 强制改为 `1` 的逻辑。
- 未看到针对 `kimi-k2.6` 把 `top_p` 强制改为 `0.95` 的逻辑。
- 未看到自动修复空 `user` message 的逻辑。

因此“其他转发站好使”通常来自以下策略之一,而不是上游真的支持任意采样参数:

- 客户端没有发送这些参数。
- 转发站丢弃 OpenAI 客户端默认噪音参数。
- 转发站将固定采样参数 normalize/omit 后再发。
- 转发站失败后移除报错参数重试。

### 17.3 处理原则

不能把所有参数都静默丢弃。参数要先按语义风险分类:

| 参数类别 | 示例 | 默认策略 | 原因 |
|---|---|---|---|
| 固定采样参数 | `temperature/top_p/presence_penalty/frequency_penalty` | `omit_with_warning` 或 `normalize_with_warning` | 上游固定值,客户端默认值通常只是 OpenAI UI/SDK 噪音 |
| 生成数量/成本参数 | `n/max_tokens` | `reject` 或显式配置 | 影响成本、输出数量和 SLA |
| 语义能力参数 | `tools/tool_choice/response_format/reasoning_effort` | `reject` 或 route 到支持路径 | 静默丢弃会改变用户期望的模型能力 |
| 对话内容 | 空 `user` message、非法 `role=tool` 顺序 | `reject` | 网关不能替客户端发明内容或修复会话语义 |
| 观测/非语义默认项 | 空 `metadata/user`、不支持的 usage 统计开关 | `omit_with_warning` | 不影响模型生成语义,但必须记录证据 |

### 17.4 目标方案:模型参数兼容策略配置化

不要在 Go 代码中硬编码 `kimi-k2.6`。应增加 model/binding scoped request param policy:

```yaml
models:
  kimi-k2.6:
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
      presence_penalty:
        category: sampling
        upstream_behavior: fixed
        fixed_value: 0
        on_equal: omit
        on_mismatch: omit_with_warning
      frequency_penalty:
        category: sampling
        upstream_behavior: fixed
        fixed_value: 0
        on_equal: omit
        on_mismatch: omit_with_warning
      n:
        category: generation_count
        upstream_behavior: fixed
        fixed_value: 1
        on_equal: omit
        on_mismatch: reject
```

示例:客户端请求携带:

```json
{
  "model": "kimi-k2.6",
  "messages": [{"role": "user", "content": "hi"}],
  "temperature": 0.7,
  "top_p": 1
}
```

兼容模式下,网关发往上游时可省略固定采样参数:

```json
{
  "model": "kimi-k2.6",
  "messages": [{"role": "user", "content": "hi"}]
}
```

这样不会假装上游支持 `temperature=0.7`,也不会把请求打挂。

### 17.5 事件与证据要求

任何非 preserve 行为都必须记录 `FieldDisposition` 原子事实。示例:

```json
{
  "field_path": "$.temperature",
  "source": "client_request",
  "action": "omitted",
  "reason": "model_fixed_sampling_param",
  "client_value": 0.7,
  "upstream_fixed_value": 1,
  "policy_ref": "models.kimi-k2.6.request_param_policy.temperature",
  "safe_to_omit": true
}
```

记录要求:

- RequestEvent 只保存原子事实或 external refs,不做聚合。
- 大 evidence 进入 S3/外部存储,RequestEvent 留 `field_disposition_refs`。
- RawBodyEvent 证明 client request / upstream request 实际 wire bytes。
- FieldDisposition 解释为什么某字段被 `omit/normalize/reject/adapt`。

### 17.6 对当前网关的落地结论

`kimi-k2.6 temperature/top_p` 不进入“必须修复的网关 bug”清单,但进入“OpenAI-compatible 客户端兼容增强”清单。

短期策略:

1. 为线上 OpenAI-compatible 客户端增加 compatibility mode。
2. 对固定采样参数支持配置化 `omit_with_warning`。
3. 对语义能力参数继续 fail-closed,不能静默丢弃。
4. 对空 user message / 非法 tool message 顺序继续返回 400。
5. 所有处置写 FieldDisposition,并可通过 admindebug 查询。

长期目标:

```text
用户默认参数不应打挂可执行请求;
网关不伪造上游能力;
所有改变都可追溯;
规则来自配置,不是 vendor if-else。
```
