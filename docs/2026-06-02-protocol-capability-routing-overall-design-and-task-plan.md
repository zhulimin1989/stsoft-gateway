# Protocol Capability Routing Overall Design and Task Plan

- 日期: 2026-06-02
- 状态: Draft / implementation plan
- 关联文档:
  - `docs/2026-05-27-binding-based-routing-redesign.md`
  - `docs/2026-06-02-gateway-request-semantics-and-feature-capability-supplement.md`
  - `docs/2026-06-02-llm-compatibility-adaptation-governance-plan.md`
- 核心原则:Gateway adapts protocols, not vendors. Provider/model capability facts are data, not code.

## 1. 目标

当前分支已经通过 `protocol_bindings[]` 把“协议怎么发”配置化,但还没有把“请求语义能否被这条路径承接”配置化。目标是补齐后半段,让完全兼容已有协议的 provider 通过配置接入,不改 gateway 代码。

目标链路:

```text
request
  -> inbound decode
  -> RequestRequirement extraction
  -> route candidates
  -> candidate binding resolution
  -> EffectiveCapability calculation
  -> binding-aware admission
  -> key selection
  -> OutboundSpec
  -> upstream execution
  -> response/usage/SSE contract validation by tests
```

核心判断:

```text
RequestRequirement <= EffectiveCandidateCapability
```

不再以 `provider_id -> static providercaps` 作为 high-risk 参数的主判断入口。

## 2. 非目标

- 不为 MiniMax/OpenRouter/Moonshot/Z.AI 等普通 OpenAI-compatible provider 新增专属 adapter。
- 不把普通厂商名加入 `outbound_protocol` enum。
- 不用 provider id 作为协议能力判断依据。
- 不静默丢弃用户显式请求的能力字段,例如 `tools/response_format/reasoning_effort/stream_options`。

## 3. 当前分支对齐

### 3.1 已经具备的能力

| 能力 | 当前代码 | 状态 |
|---|---|---|
| provider 协议绑定 | `internal/configsync/types.go` `ProviderInfo.ProtocolBindings` | 已有 |
| binding shape/registry 校验 | `internal/configsync/provider_protocol_bindings_validate.go` | 已有,但只校验协议/path/auth/translator |
| binding resolver | `internal/routing/binding_resolver.go` | 已有,按 inbound protocol/capability/contract/model/policy 选 binding |
| OutboundSpec | `internal/model/outbound_spec.go` | 已有,承载 outbound_protocol/path/auth/translator |
| planner stamped OutboundSpec | `internal/routing/planner.go` | 已有 |
| adapter 按 OutboundSpec 分派 | `internal/upstream/adapter.go` | 已有 |
| RequestFeatures shadow | `internal/model/request_features.go` | 已有雏形,但注释明确 binding resolver 暂未消费 |
| protocol/auth/translator enum | `internal/bindingspec/spec.go` | 已有 |
| protocol path/bundle template | `internal/bindingspec/runtime.go` | 已有 |

### 3.2 当前缺口

| 缺口 | 当前表现 | 影响 |
|---|---|---|
| 缺 RequestRequirement | `RequestFeatures` 只是 shadow flags,没有 required params/value/combination constraints | 无法统一表达请求语义 |
| binding 缺 capability contract | `ProtocolBinding` 没有 `supported_params/features/constraints` | 无法通过配置声明 tools/response_format 等能力 |
| admission 顺序不对 | `RequestPolicyFilter` 在 `resolveProtocolBinding` 之前运行 | binding 声明还没机会生效就被 static gate 拦截 |
| `providercaps` 仍是主闸门 | `policy_filter.go` 使用 `providercaps.Get(providerID)` 判断 high-risk params | 新 OpenAI-compatible provider 带 tools 等参数仍可能要改代码 |
| 缺 capability profile | 没有 `openai.chat_completions.full/tools/base` 继承模板 | 每个 provider 难以配置化表达差异 |
| 缺参数值域/组合约束 | 只能表达支持/不支持,不能表达 `tool_choice=auto/none` 或 `stream+tools=false` | 容易放行但语义不保真 |
| 缺分层 reject source | `unsupported_param` 难区分 model/binding/policy/adapter | 排障仍会混乱 |
| conformance 未硬门禁 | 响应/usage/SSE 兼容靠人工判断 | “OpenAI-compatible”响应侧漂移会影响账务和工具调用 |

## 4. 总体设计

### 4.1 RequestRequirement

在 decoder 后提取一个规范化请求需求对象。它不保存 raw body,只保存能力、参数和值域摘要。

建议结构:

```go
type RequestRequirement struct {
    Task                string
    InboundProtocol     string
    RequestContract     string
    OutputContract      string
    RequiredFeatures    []string
    RequiredParams      []string
    ParamValues         map[string]string
    ParamConstraints    map[string][]string
    FeatureConstraints  map[string]string
}
```

示例:

```json
{
  "task": "chat",
  "inbound_protocol": "openai",
  "request_contract": "chat_completions",
  "required_features": ["function_tools"],
  "required_params": ["tools", "tool_choice"],
  "param_values": {"tool_choice": "auto"},
  "output_contract": "openai.chat_completions"
}
```

提取规则示例:

| 请求字段 | RequiredFeature | RequiredParam / Constraint |
|---|---|---|
| `tools` / `functions` | `function_tools` | `tools` |
| `tool_choice` | `function_tools` | `tool_choice`, value=`auto/none/required/named` |
| `stream=true` + `tools` | `streaming_tools` | feature constraint |
| `response_format.type=json_object` | `json_mode` | `response_format` |
| `response_format.type=json_schema` | `json_schema` | `response_format` |
| `reasoning_effort` / `thinking_budget` | `reasoning` | `reasoning_effort` / `thinking_budget` |
| image input | `vision` | input modality |
| `stream_options.include_usage` | `streaming_usage` | `stream_options` |
| Responses stateful fields | `responses_stateful` | `previous_response_id/store/truncation` |

### 4.2 Binding Capability Contract

扩展 `ProtocolBinding`:

```go
type ProtocolBinding struct {
    Name             string
    Priority         int
    Accepts          []BindingAccept
    OutboundProtocol string
    PathPrefix       string
    AuthScheme       string
    TranslatorKey    string
    CompatAPIType    string

    CapabilityProfiles  []string
    SupportedFeatures   []string
    UnsupportedFeatures []string
    SupportedParams     []string
    UnsupportedParams   []string
    ParamConstraints    map[string][]string
    FeatureConstraints  map[string]string
}
```

配置示例:

```json
{
  "name": "openai-chat",
  "accepts": [{"protocol":"openai","capabilities":["chat"],"request_contract":"chat_completions"}],
  "outbound_protocol": "openai",
  "auth_scheme": "bearer",
  "translator": "standard_to_openai",
  "capability_profiles": ["openai.chat_completions.base", "openai.chat_completions.tools"],
  "unsupported_params": ["reasoning_effort"],
  "param_constraints": {"tool_choice": ["auto", "none"]},
  "feature_constraints": {"streaming_tools": "false"}
}
```

### 4.3 Capability Profiles

内置 profile 解决重复配置问题。

建议先提供:

```text
openai.chat_completions.base
openai.chat_completions.tools
openai.chat_completions.structured_output
openai.chat_completions.full
openai.responses.base
anthropic.messages.base
anthropic.messages.tools
gemini.generate_content.base
gemini.generate_content.tools
```

profile 合并规则:

```text
effective_binding_capability = union(profiles.supported) + binding.supported - binding.unsupported
constraints = profile constraints overridden by binding constraints
explicit unsupported wins over supported
```

### 4.4 EffectiveCapability

每个候选执行路径计算:

```text
EffectiveCapability =
  Model/Route Capability
  ∩ Provider/Binding Capability
  ∩ Route/Tenant/Key Policy
  ∩ Adapter/Translator Capability
```

其中:

- Model/Route: 来自 model catalog、route capabilities。
- Provider/Binding: 来自 `protocol_bindings` capability contract。
- Policy: 来自 tenant/key/region/data policy。
- Adapter/Translator: 来自 gateway 代码声明,例如 `standard_to_openai` 支持 `function_tools`,但未实现 MCP translator。

### 4.5 Binding-aware Admission

当前顺序:

```text
routes -> RequestPolicyFilter(provider_id/providercaps) -> resolveProtocolBinding -> OutboundSpec
```

目标顺序:

```text
routes -> resolve candidate bindings -> binding capability gate -> key selection -> OutboundSpec
```

兼容期 fallback:

```text
1. binding 有 capability contract -> 使用 binding capability 判断
2. binding 无 capability contract,provider 在 providercaps -> 使用 legacy providercaps
3. 两者都没有 -> high-risk fail-closed,plain chat 按兼容策略 fail-open 或按环境 fail-closed
```

### 4.6 Error / DecisionTrace

外部错误可保持 OpenAI-compatible envelope,但内部必须分层:

```text
model_capability_not_supported
policy_capability_not_allowed
binding_feature_not_supported
binding_param_unsupported
param_value_not_supported
feature_combination_not_supported
adapter_feature_not_implemented
```

DecisionTrace/admnindebug 至少展示:

```text
request_requirement
candidate binding name
binding capability profiles
supported/unsupported params/features
model/route capabilities
adapter capability
final effective capability
reject source / missing feature / missing param / invalid value
```

## 5. 需要重构和优化的代码点

| 优先级 | 文件/模块 | 当前问题 | 改造目标 |
|---|---|---|---|
| P0 | `internal/routing/policy_filter.go` | high-risk params 通过 `providercaps.Get(providerID)` 主判断 | 降级为 legacy fallback;主判断迁到 binding-aware admission |
| P0 | `internal/routing/planner.go` | request filter 早于 binding resolve | 先解析 candidate bindings,再做 capability gate |
| P0 | `internal/configsync/types.go` | `ProtocolBinding` 缺 capability contract 字段 | 增加 profiles/features/params/constraints 字段 |
| P0 | `internal/configsync/provider_protocol_bindings_validate.go` | 只校验协议字段 | 校验 capability profiles、known features、known params、constraint shape |
| P1 | `internal/model/request_features.go` | shadow flags,不够表达 params/value/combination | 升级或新增 `RequestRequirement` |
| P1 | `internal/ingress/decoder*.go` | 分散设置 flags / params | decoder 后统一提取 requirement |
| P1 | `internal/bindingspec/spec.go` | 只有 protocol/auth/translator enum | 增加 feature/param/profile taxonomy 或新包 `capabilityspec` |
| P1 | 新增 `internal/capabilityprofile` | 无 profile registry | 内置 profiles + merge/override 逻辑 |
| P1 | `internal/routing/binding_resolver.go` | 只判断 outbound protocol 能否表达 coarse capability | 增加 binding capability viability,返回 reject reason |
| P1 | `internal/model/outbound_spec.go` | 只承载执行字段 | 可增加 capability/profile snapshot 或由 AttemptPlan trace 承载 |
| P2 | `internal/admindebug/*` | 看不到 effective capability/reject source | 增加 provider/binding capability 展示 |
| P2 | `internal/observe/*` | 事件记录缺 request requirement/effective capability | 增加安全摘要字段 |
| P2 | `internal/providercaps/*` | provider id 静态能力表 | 迁移为 legacy fallback/profile source,最终移出主链路 |
| P2 | `internal/upstream/transport.go` | embeddings 分派仍有 bundle switch | 保持按 wire shape,确认无 provider-id 分支;后续注册表化 |
| P3 | conformance tests | 缺新 provider wire contract 门禁 | 建立 provider contract fixture/oracle |

## 6. 任务列表

### Task 1: 定义 capability taxonomy 与 RequestRequirement

- 新增 `internal/capabilityspec` 或扩展 `bindingspec`。
- 定义 features: `function_tools`, `streaming_tools`, `vision`, `json_mode`, `json_schema`, `reasoning`, `streaming_usage`, `responses_stateful`, `mcp_tools`, `web_search`, `code_interpreter`。
- 定义 params: `tools`, `tool_choice`, `response_format`, `reasoning_effort`, `stream_options`, `parallel_tool_calls`, `seed`, `logprobs` 等。
- 新增 `RequestRequirement` 类型和 extractor。
- 测试: 各 inbound protocol 的 tools/vision/reasoning/json/stream requirement 提取。

### Task 2: 扩展 ProtocolBinding schema

- 修改 `internal/configsync/types.go`。
- 同步 routing-local `ProtocolBinding` 或消除重复结构。
- 增加 JSON tags 与 publisher schema 对齐。
- 更新 fixtures 和 admindebug tests。
- 测试: unknown profile/feature/param/constraint 被拒,合法配置通过。

### Task 3: Capability profile registry

- 新增 profile registry 和 merge 逻辑。
- 内置 OpenAI Chat base/tools/full profile。
- 把现有 `providercaps` 中通用 OpenAI params 迁移为 profile 数据来源。
- 测试: profile union、unsupported wins、binding override constraints。

### Task 4: Binding-aware admission

- 在 planner 中对每个 route 先解析候选 binding。
- 对每个 route+binding 计算 effective capability。
- 替换 high-risk param 主判断。
- 保留 `providercaps` legacy fallback。
- 测试: dynamic provider 不在 providercaps,但 binding 声明 tools -> 通过。

### Task 5: 分层 reject reason 与 trace

- 增加 internal reject reason enum。
- PlannerError attrs 带 `reject_source`, `binding_name`, `missing_param`, `missing_feature`, `invalid_value`。
- admindebug/DecisionTrace 展示候选 binding reject summary。
- 测试: route 缺 tools、binding 缺 tools、adapter 缺 feature 的错误来源不同。

### Task 6: Adapter capability declaration

- 为 translator/adapter 声明支持的 features。
- 例如 `standard_to_openai` 支持 `function_tools/json_mode/reasoning passthrough` 的实际范围。
- 未实现 MCP 时,即使 binding 声明也应 `adapter_feature_not_implemented`。
- 测试: adapter capability gate 生效。

### Task 7: MiniMax/OpenAI-compatible smoke fixture

- 不新增 MiniMax adapter。
- 用 dynamic provider binding 声明 `outbound_protocol=openai` + tools profile。
- 增加请求 fixture: pure chat、tools、tool_choice value、stream tools constraint。
- 证明不需要 provider-specific Go 代码。

### Task 8: Conformance / contract fixture 门禁

- 建立 provider contract suite 或对接 `tokenplatform-gateway-conformance`。
- 覆盖 request body、response body、SSE、usage、error envelope、tool_calls delta。
- 新 provider 配置接入前必须通过对应 profile 的 conformance。

## 7. 质量保障方案

### 7.1 单元测试

- `RequestRequirement` extraction tests:
  - OpenAI tools/tool_choice/response_format/reasoning/stream_options。
  - Anthropic tools/thinking/cache_control。
  - Gemini functionDeclarations/vision。
- capability profile merge tests:
  - supported union。
  - unsupported overrides supported。
  - constraints override。
- binding schema validation tests:
  - unknown feature/param/profile 拒绝。
  - invalid constraint shape 拒绝。
- binding-aware gate tests:
  - dynamic provider + tools 通过。
  - missing binding param 拒绝。
  - invalid tool_choice value 拒绝。
  - stream + tools constraint 拒绝。

### 7.2 路由集成测试

必须覆盖:

| Case | 期望 |
|---|---|
| provider id 不在 `providercaps`,binding 支持 tools | 不返回 `unsupported_param` |
| provider id 不在 `providercaps`,binding 缺 tools | `binding_param_unsupported` |
| route/model 缺 tools,binding 支持 tools | `capability_not_supported` |
| binding 支持 tools,adapter 不支持目标 feature | `adapter_feature_not_implemented` |
| unknown provider 无 binding capability + high-risk param | fail-closed |
| legacy provider 无 binding capability 但在 `providercaps` | legacy fallback 行为不变 |

### 7.3 Wire contract / conformance tests

每个 capability profile 至少有一组 oracle:

```text
openai.chat_completions.base:
  non-stream chat response
  stream chat response
  error envelope
  usage

openai.chat_completions.tools:
  non-stream tool_calls
  stream tool_call delta
  tool_choice values
  finish_reason=tool_calls

openai.chat_completions.structured_output:
  response_format json_object/json_schema
```

厂商接入规则:

```text
声明继承哪个 profile,就必须通过该 profile 的 conformance suite。
不通过则不得继承该 profile,只能声明更窄 capability 或新增 parser/adapter。
```

### 7.4 回归保护

- Golden test:新增 provider 不允许新增 provider-id 分支,除非测试说明是新 wire shape。
- Static grep test/CI rule:
  - 禁止在 routing/admission 中新增 `case "vendor"`。
  - 允许在 protocol adapter registry 中新增 outbound protocol/wire shape。
- Existing behavior tests:
  - 已有 OpenAI/Anthropic/Gemini/Azure/Doubao/GLM route 不回归。
  - `providercaps` legacy fallback 在迁移期保持。

### 7.5 可观测性验收

每次 rejection 必须能在 trace 中回答:

```text
请求需要什么 feature/param/value?
选中了哪些 candidate binding?
每个 binding 缺什么?
最终是 model、binding、policy 还是 adapter 不支持?
如果外部返回 unsupported_param,内部具体 source 是什么?
```

### 7.6 发布策略

1. Shadow 阶段:生成 `RequestRequirement` 和 binding capability trace,不改变路由结果。
2. Dual-run 阶段:同时跑 legacy `providercaps` gate 和 binding-aware gate,记录 diff。
3. Enforce 阶段:对有 capability contract 的 binding 启用 binding-aware gate。
4. Fallback 阶段:无 contract 的 legacy provider 继续走 `providercaps`。
5. Cleanup 阶段:将 `providercaps` 从主链路移除,仅保留 profile/legacy 数据。

## 8. 验收标准

- 完全 OpenAI-compatible provider 通过配置接入,不新增 provider-specific Go 文件。
- `provider_id` 不在 `providercaps` 的 dynamic provider,只要 binding 声明支持 tools,`tools/tool_choice` 请求不再被 static gate 拦截。
- MiniMax 类 provider 不需要专属 adapter 即可跑 pure chat + 已声明 tools 能力。
- 若 provider 不支持 `stream + tools`,必须明确拒绝,不能静默降级为 pure chat。
- admindebug 能展示 binding profiles、effective capability、reject source。
- conformance fixture 能证明“兼容已有协议”不是口头声明。

## 9. 审计边界与仍需补扫的链路

本文已经覆盖主请求热路径,但不能宣称“全仓库无遗漏”。后续实施前必须把以下旁路也纳入变/不变审计。

### 9.1 已确认的主链路边界

已确认需要重构的主链路点:

- `internal/routing/policy_filter.go`: high-risk params 仍以 `provider_id -> providercaps` 为主闸门。
- `internal/routing/planner.go`: request policy filter 仍早于 binding resolve。
- `internal/configsync/types.go`: `ProtocolBinding` 缺 capability contract。
- `internal/configsync/provider_protocol_bindings_validate.go`: 缺 capability contract schema 校验。
- `internal/model/request_features.go`: `RequestFeatures` 仍是 shadow flags,不是完整 `RequestRequirement`。

已确认合理保留为代码边界的点:

- `internal/bindingspec/spec.go`: protocol/auth/translator enum。
- `internal/bindingspec/runtime.go`: protocol path template 和 adapter bundle map。
- `internal/upstream/bundle_templates.go`: adapter bundle registry。
- `internal/upstream/sse_parsers.go`: 按 wire protocol 选择 stream parser。
- `internal/response/contract_patch.go`: 按 wire protocol 做 response/usage patch。

### 9.2 还需要补扫的旁路

| 链路 | 风险 | 目标 |
|---|---|---|
| pricing / billing | token detail、cached/reasoning/tool cost 如果按厂商写死会错账 | 价格和模型能力是配置;usage parser 是协议代码 |
| usage extraction | OpenAI-compatible 厂商 usage 字段漂移 | conformance fixture 必须验证 usage shape |
| fallback / retry | 某些错误是否可 fallback 可能被 provider status/error shape 影响 | 错误分类按 protocol/error envelope;策略配置化 |
| auth health / key degradation | 401/403 语义可能因厂商不同 | auth failure 规则按 auth/error contract;key 状态配置/运行时化 |
| embeddings / rerank | `transport.go` 仍有 bundle switch | 普通 OpenAI-compatible embeddings 走 openai;新 wire shape 才代码 |
| admin/debug/control publisher | 新 capability contract 需要端到端 schema 对齐 | publisher/gateway/admindebug schema golden tests |
| raw body / conformance | 请求转发正确但响应侧不兼容 | provider profile 继承必须绑定 conformance suite |
| mockllm / test harness | 测试工具可能按厂商名而不是协议名建 scenario | 测试场景可以用厂商名,但断言要覆盖协议/profile |

### 9.3 审计验收方式

实施前增加一次仓库级审计:

```text
1. 搜索 provider/vendor literal 是否出现在 hot path production code。
2. 每个 literal 分类为 protocol/wire-shape、test fixture、config seed、真实 provider-id 特判。
3. 真实 provider-id 特判必须删除或证明它代表新 wire shape。
4. CI 增加 guard: routing/admission 不允许新增 vendor-name switch/case。
5. conformance suite 作为“配置化接入”的门禁。
```

最终只能承诺:

```text
主请求热路径的变/不变边界已明确;
全链路无遗漏需要通过上述仓库级审计和 CI guard 证明,不能靠人工口头确认。
```

## 10. 第一性原理:实现是代码,事实是配置,声明必须被证明

### 10.1 网关保护的不是 HTTP 转发,而是模型调用语义闭环

模型网关不是简单把 HTTP 请求转发给厂商。它保护的是一次模型调用的完整语义闭环:

```text
User Intent
+ Inputs
+ Required Capabilities
+ Execution Constraints
+ Output Contract
+ Policy Constraints
+ Accounting Contract
+ Observability Contract
```

因此,请求准入要证明的不是“某个 JSON 参数能不能传过去”,而是:

```text
这条候选执行路径能否完整承接请求语义,并且不会静默丢失能力、错误计费或误导观测。
```

如果不能证明,应该明确拒绝,并在内部 trace 中说明是哪一层不满足。

### 10.2 不变:代码应该固化网关自己的实现能力

“不变”是网关代码必须实现的能力。没有这些代码,网关本身就不具备对应语义。

代码应固化:

- inbound protocol decoder。
- outbound protocol request builder。
- protocol-to-protocol translator。
- response parser / SSE parser / usage parser / error normalizer。
- auth algorithm,例如 bearer、x-api-key、jwt-or-bearer。
- feature taxonomy,例如 `function_tools/json_schema/vision/reasoning/mcp_tools`。
- admission / routing / fallback / billing / observability 的算法。

例子:

| 问题 | 归属 |
|---|---|
| OpenAI tools 如何转 Anthropic tools | 代码 |
| Gemini functionCall 如何转 OpenAI tool_calls | 代码 |
| SSE tool_call delta 如何拼接 | 代码 |
| JWT auth 如何签名 | 代码 |
| MCP server-side execution 是什么 feature | 代码 |

### 10.3 变:厂商、模型、租户、key、route 的事实必须是配置

“变”是运行时事实。换一个厂商、模型、租户、key 或 route 时会变化,但网关实现能力并没有变化。

这些必须是配置或运行时数据:

- 某模型是否支持 tools / vision / reasoning。
- 某 provider binding 是否支持 `response_format`。
- 某 binding 的 `tool_choice` 支持哪些值。
- 某 binding 是否支持 `stream + tools`。
- 某 route 是否允许 tools。
- 某 tenant 是否允许 web_search / code_interpreter / data egress。
- 某 key 是否 auth degraded。
- 某模型价格、上下文窗口、最大输出。
- provider `base_url/path_prefix/auth_scheme/upstream_model`。

例子:

| 问题 | 归属 |
|---|---|
| MiniMax-M3 是否支持 tools | 配置/contract fact |
| 某 provider 是否支持 `stream_options.include_usage` | 配置/contract fact |
| 某 model 是否开启 vision | model catalog / route policy |
| 某租户是否允许 web_search | tenant policy |
| 某 key 当前是否不可用 | runtime state |

如果这些写进代码,就会导致新厂商、新模型或能力变更必须重新发版。

### 10.4 判据

判断某个逻辑应该落在代码还是配置,使用以下判据:

```text
如果变化的是“网关如何实现某种语义”,这是代码。
如果变化的是“谁支持这个语义”,这是配置。
```

进一步细化:

```text
tools 如何跨协议转换 = 代码
某 provider/model 支不支持 tools = 配置

stream tool_call delta 怎么解析 = 代码
某 provider 支不支持 stream tools = 配置

JWT auth 怎么签名 = 代码
某 binding 使用 jwt-or-bearer 还是 bearer = 配置

OpenAI usage shape 怎么解析 = 代码
某 provider 的 usage shape 是否符合 OpenAI profile = conformance 结果 + 配置
```

### 10.5 用第一性原理重新看当前分支

当前分支已经把一部分“变”配置化:

```text
outbound_protocol
path_prefix
auth_scheme
translator
request_contract
accepted inbound protocol
accepted coarse capability
```

这说明“协议怎么发”已经开始从代码/provider-id 推断迁到 `protocol_bindings[]`。

但以下事实仍未配置化:

```text
supported_features
supported_params
unsupported_params
param value constraints
feature combination constraints
```

因此 `tools` 这类请求语义仍会落到:

```text
provider_id -> static providercaps
```

这违反第一性原理。因为 MiniMax 是否支持 tools 是事实,不是网关实现。

### 10.6 请求准入要证明的是语义保真

目标准入逻辑不是:

```text
provider 支不支持 tools 参数?
```

而是:

```text
请求需要 function_tools;
候选 model/route 支持 function_tools;
候选 binding 支持 function_tools;
候选 binding 支持 tools/tool_choice 参数和值域;
候选 adapter/translator 能保真转换 function_tools;
当前 policy 允许 function_tools;
如果 stream=true,候选路径支持 streaming_tools;
因此可以执行。
```

这就是:

```text
RequestRequirement <= EffectiveCandidateCapability
```

它比 `provider_id -> providercaps` 更接近网关的本质职责。

### 10.7 协议兼容必须被证明

“OpenAI-compatible”不能只看请求体能否发出。真正的协议兼容至少包括:

- request body shape。
- non-stream response shape。
- stream response event shape。
- `tool_calls` shape。
- tool call delta shape。
- `finish_reason` value set。
- usage fields。
- error envelope。
- auth/path/method/query behavior。

因此,配置化接入必须有 proof layer:

```text
配置声明必须由 conformance / contract fixture 证明。
```

否则“配置化接入”会退化为:

```text
厂商说兼容 -> gateway 相信 -> 请求能发 -> 响应侧错账/错工具/错流式/错观测
```

### 10.8 三层建设模型

后续建设按三层推进:

| 层 | 作用 | 内容 |
|---|---|---|
| Code Capability Layer | 网关实现能力 | protocol adapter、translator、parser、auth algorithm、feature taxonomy、admission algorithm |
| Runtime Fact Layer | 运行时事实声明 | provider binding capability、model capability、route policy、tenant/key policy、price、base_url、path_prefix、constraints |
| Proof Layer | 证明声明为真 | conformance fixture、contract tests、CI guard、DecisionTrace |

三层缺一不可。只有 Code Capability Layer 会因为新增协议/新 wire shape/新 feature taxonomy 而发版;Runtime Fact Layer 的变化不应要求 gateway 发版;Proof Layer 负责防止错误声明进入生产。

### 10.9 不能口头承诺无遗漏

主请求热路径的核心错位已经明确:

```text
协议执行配置化了;
请求语义能力没有配置化;
provider_id -> static providercaps 是 high-risk params 的最大病灶。
```

但全链路“变/不变无遗漏”不能靠人工口头确认。必须通过以下机制证明:

```text
仓库级 provider/vendor literal 审计
hot path provider-id 分支审计
pricing/usage/fallback/auth_health/embeddings 旁路审计
conformance fixture 门禁
CI guard
```

最终边界:

```text
实现是代码;
事实是配置;
声明必须被证明。
```

## 11. Implementation TODO Board

状态说明: `todo` 未开始,`doing` 当前进行,`done` 已完成,`blocked` 等待外部依赖。

| ID | 状态 | 任务 | 验收 |
|---|---|---|---|
| PR1-A | done | 新增 `RequestRequirement` 类型 | RequestContext 能承载请求语义摘要,Reset 清零 |
| PR1-B | done | 从 `StandardRequest` 提取 tools/json/reasoning/stream requirement | 单测覆盖 tools/tool_choice/streaming_tools/response_format/reasoning/stream_options |
| PR1-C | done | 将 requirement 写入 DecisionTrace/observe shadow 字段 | 不改变路由结果,可观测可查 |
| PR2-A | done | 扩展 `ProtocolBinding` capability contract 字段 | configsync/routing binding schema 对齐 |
| PR2-B | done | 增加 capability taxonomy 与 schema 校验 | unknown profile/feature/param 拒绝 |
| PR3-A | done | 新增 capability profile registry | OpenAI base/tools/full profile 可 merge |
| PR4-A | done | 实现 binding-aware admission shadow | 与 legacy providercaps decision 记录 diff |
| PR4-B | done | 对有 capability contract 的 binding enforce | dynamic provider + tools 不再被 static gate 拦截(commit 453a075;defer-hook + post-binding enforce,无 contract provider 行为不变) |
| PR5-A | todo | 分层 reject reason | 能区分 model/binding/policy/adapter/param value/combination |
| PR5-B | todo | admindebug 展示 effective capability | 能看见 binding profile、constraints、reject source |
| PR6-A | todo | OpenAI-compatible conformance suite | profile 继承必须有 fixture 证明 |
| PR6-B | todo | CI guard 禁止 hot path provider-id 特判 | routing/admission 不新增 vendor-name switch/case |
| AUDIT-A | todo | pricing/usage/fallback/auth_health/embeddings 旁路审计 | 输出 provider fact vs protocol implementation 分类 |
| PR7-A | todo | 建立 Field Preservation Inventory / Contract | 覆盖 request/response high-impact fields 与 preserve/translate/strip/reject/extract 规则 |
| PR8-A | todo | Request Field Preservation Tests | tools/tool_choice/response_format/stream_options/reasoning 等 decode+convert+upstream body 不丢 |
| PR9-A | todo | Response Field Preservation Tests | tool_calls/delta/finish_reason/usage/error envelope 不丢或可解释 normalize |
| PR10-A | todo | Raw-body diff / Conformance Oracle | client request vs upstream request、upstream response vs client response 差异必须由 field contract 声明 |
| PR11-A | done | FieldDisposition 基础结构与 RequestEvent 投影 | RequestContext 累积 evidence, RequestEvent 输出 inline evidence/ref 基础字段 |
| PR11-B | todo | FieldDisposition externalization | 完整 evidence 超阈值时外置存储并在 RequestEvent 留 refs |
| PR11-C | todo | 请求侧 disposition 接入 | fieldpolicy/convert/unsupported/rejected/strip/translate 记录 evidence |
| PR11-D | todo | 响应侧 disposition 接入 | usage extraction/contract patch/error normalize/SSE extraction 记录 evidence |
| PR11-E | todo | RawBody correlation | FieldDisposition 与 raw_body_refs/capture_kind 可关联排障 |
| PR12-A | todo | RequestParamPolicy schema | 支持 model/binding scoped 固定值、值域、组合约束与 on_violation 策略 |
| PR12-B | todo | Compatibility mode admission/transform | 对低风险客户端默认参数执行 omit/normalize/reject,不硬编码 vendor/model |
| PR12-C | todo | Kimi K2.6 fixed sampling policy fixture | temperature/top_p/presence/frequency 的 omit_with_warning 有 FieldDisposition 证据 |
| PR12-D | todo | Semantic param fail-closed guard | tools/response_format/reasoning_effort 等语义参数不允许静默 drop |

## 12. Field Preservation:请求与响应字段保真闭环

### 12.1 问题定义

当前能力准入解决的是“这条路径能不能做”,协议绑定解决的是“这条路径怎么发”。但还必须单独解决字段保真问题:

```text
1. Request Field Preservation:
   客户端请求字段在 decode / requirement extraction / routing / convert / upstream build 中不能误删、误改、误判。

2. Response Field Preservation:
   上游响应字段和值在 parser / normalizer / formatter / usage extraction / event / billing 中不能误删、误改、误归因。
```

MiniMax tools 类问题完整验收不只是“不被 admission 拦截”,还必须证明:

```text
client request tools/tool_choice
  -> decoder preserves Std.Tools/Std.ToolChoice
  -> RequestRequirement records function_tools/tools/tool_choice/value
  -> binding admits tools
  -> convert.StandardToOpenAI preserves tools/tool_choice
  -> upstream request body contains tools/tool_choice
  -> upstream response tool_calls preserved to client
  -> usage/finish_reason/error envelope extracted or preserved correctly
```

### 12.2 当前已有机制

| 方向 | 已有机制 | 位置 | 不足 |
|---|---|---|---|
| request decode | `StandardRequest` 承载 tools/tool_choice/response_format/reasoning/stream_options 等 | `internal/model/standard.go` | 字段合同分散在 decoder/convert 中 |
| request semantics | `RequestRequirement` shadow extraction | `internal/model/request_requirement.go` | 只描述语义需求,不是字段保真证明 |
| request field policy | `fieldpolicy` + `RequiresUpstreamBodyRewrite` | `internal/fieldpolicy/*`, `internal/ingress/decoder.go` | 主要服务 fast-path/rewrite,不是完整字段合同 |
| upstream request audit | RawBody capture upstream request | `internal/observe/raw_body_capture.go` | 能追责,不能主动保证 |
| response parse | protocol/SSE parser | `internal/upstream/sse_parsers.go` | 按协议分散解析,缺字段级合同 |
| usage extraction | usage/token extras extraction | `internal/response/usage_extractor.go` | usage 覆盖较多,但还需 profile fixture 证明 |
| response patch/drop | patched/dropped fields | `internal/response/*`, `RequestEvent.Usage` | 没有统一 field preservation trace |
| raw response audit | upstream/client response raw body | `internal/observe/raw_body_capture.go` | 能追责,不能主动保证 |

结论:当前有基础设施,但缺统一 `Field Preservation Contract`、逐字段 contract tests、conformance oracle 和 runtime trace。

### 12.3 Field Preservation Contract

新增第三类合同:

```text
Protocol Binding Contract: 怎么发
Capability Contract: 能不能做
Field Preservation Contract: 做的过程中字段和值会不会丢
```

#### Request field contract

每个请求字段至少定义:

```text
direction=request
protocol/openapi field path
semantic_feature
decode_behavior: preserve / normalize / reject / ignore
admission_behavior: required_param / optional_param / policy_only / not_applicable
forward_behavior: preserve / translate / strip / synthesize / same_protocol_only
on_unsupported: reject / strip_with_trace / synthesize / passthrough_raw
```

首批 request high-impact fields:

```text
tools
tool_choice
response_format
stream_options
reasoning_effort
thinking
thinking_budget
metadata
tags
safety_settings
gemini_native_tools
```

原则:

```text
用户显式请求的能力字段不能 silent strip。
如果不支持,必须 reject;如果因平台策略 strip,必须记录 dropped/patch/trace。
```

#### Response field contract

每个响应字段至少定义:

```text
direction=response
protocol field path
semantic_feature
parse_behavior: preserve / extract / normalize / ignore
client_response_behavior: preserve / normalize / patch / strip
billing_behavior: none / token_usage / cached_tokens / reasoning_tokens / tool_cost
event_behavior: none / request_event / usage_event / token_extra / raw_body_ref
on_missing: ignore / protocol_violation / mark_unknown / fallback
```

首批 response high-impact fields:

```text
choices[].message.tool_calls
choices[].delta.tool_calls
finish_reason
reasoning_content
usage.prompt_tokens
usage.completion_tokens
usage.total_tokens
usage.cached_tokens
usage.reasoning_tokens
error.type
error.code
error.param
error.message
provider_request_id
```

### 12.4 Contract tests / conformance oracle

对每个 protocol/profile 建 golden fixtures:

```text
client request fixture
expected StandardRequest
expected RequestRequirement
expected upstream request body
upstream response fixture
expected client response body
expected UsageEvent / RequestEvent facts
```

请求侧必须覆盖:

```text
tools/tool_choice
response_format
stream_options.include_usage
reasoning_effort/thinking/thinking_budget
safety_settings
gemini_native_tools
metadata/tags strip policy
```

响应侧必须覆盖:

```text
non-stream message.tool_calls
stream delta.tool_calls index/name/arguments chunks
finish_reason=tool_calls
final usage chunk
cached/reasoning/audio token details
error envelope type/code/param/message
provider request id
```

### 12.5 Runtime field facts / raw-body diff

运行时至少能回答:

```text
客户端传了哪些 high-impact 字段?
RequestRequirement 是什么?
发给上游的 body 是否还包含这些字段?
上游返回了哪些 high-impact 字段?
返回客户端时是否还在?
哪些字段被 patch/drop/extract/unmapped?
```

不要在对外 `RequestEvent` 中新增聚合型 `FieldPreservationTrace` / summary。网关对外 event 是事实源,不是计算层;聚合、计数、趋势、按 provider/model 统计应由下游数据平台从原子事实计算。

建议记录原子 `FieldDisposition` facts:

```json
[
  {
    "direction": "request",
    "field_path": "metadata",
    "action": "stripped",
    "reason": "provider_forward_policy",
    "source_stage": "convert",
    "target_stage": "upstream_request"
  },
  {
    "direction": "response",
    "field_path": "usage.reasoning_tokens",
    "action": "extracted",
    "reason": "usage_accounting",
    "source_stage": "upstream_response",
    "target_stage": "usage_event"
  }
]
```

短期可以先用 tests + raw-body diff 证明,再补 runtime field facts。

### 12.6 可执行保证标准

不能承诺“任意未知厂商任意未知字段永远不丢”。可执行标准是:

```text
对声明支持的 protocol/profile:
  所有 contract 中列出的字段必须有 decode/forward/parse/response/event/billing 规则;
  所有规则必须有 fixture 测试;
  如果字段不支持,必须 reject 或记录 dropped/patch,不能 silent drop;
  对未知字段,必须有明确策略: passthrough / raw capture / ignore_with_trace。
```

### 12.7 Evidence completeness and externalization

Field disposition evidence cannot be dropped because RequestEvent may become large. Event size is an implementation constraint, not a reason to lose evidence.

Principle:

```text
Every field action that is part of the declared contract must emit evidence.
Event size is an implementation constraint, not a reason to drop evidence.
Large evidence must be externalized and referenced.
```

Target storage model:

```text
RequestEvent:
  field_disposition_refs      // refs to full evidence payloads
  field_dispositions          // inline only for bounded/debug/conformance cases

External evidence store / S3 / outbox topic:
  full field_dispositions payload

RawBodyEvent:
  source-of-truth raw client/upstream request/response bytes
```

RequestEvent remains an atomic fact source: it carries field disposition facts when bounded, or references to externalized evidence when large. It should not carry derived aggregation; aggregation belongs downstream. FieldDisposition explains why a field was handled; RawBodyEvent proves what actually happened on the wire.

Implementation notes:

- Short term: inline `field_dispositions` while volume is small and tests are being built.
- Mid term: add ref fields and externalize when evidence exceeds threshold or in production mode; do not add derived aggregation to RequestEvent.
- Debug/conformance mode may inline all evidence for easier assertion.
- Production mode should always keep full evidence in external storage if it cannot fit safely in RequestEvent.

## 31. 2026-06-02 补充:OpenAI-compatible Provider Extension Profile

### 31.1 背景

MiniMax、Kimi、GLM 等 provider 的 `tools` 问题证明,不能继续按单个 provider 打补丁。它们大多不是新协议,而是:

```text
OpenAI Chat Completions 基础 wire shape
  + 通用能力差异(tools / stream_options / response_format 等)
  + 厂商私有 request fields(thinking / cache / routing hints 等)
  + 厂商私有 response fields(reasoning_details / sensitive metadata / base_resp 等)
  + 模型/route 级能力差异
```

因此 MiniMax 不应该新增完整专属 adapter。正确做法是在 `outbound_protocol=openai` 上组合 OpenAI 基础 profile 与 provider extension profile。

### 31.2 分层模型

能力事实按以下顺序组合,越靠后优先级越高:

```text
builtin protocol profile
  < provider extension profile
  < binding local override
  < route/model capability
  < request-time value constraint
```

冲突规则:

- `unsupported_params` 覆盖 inherited `supported_params`。
- `unsupported_features` 覆盖 inherited `supported_features`。
- route/model capability 只能收窄,不能扩大 binding 不支持的能力。
- adapter/converter 无法保真的字段必须明确 reject 或记录 disposition,不能静默丢弃高风险语义。

### 31.3 Profile 组合示例

MiniMax OpenAI-compatible binding 示例:

```yaml
protocol_bindings:
  - name: minimax-openai-chat
    outbound_protocol: openai
    auth_scheme: bearer
    translator: standard_to_openai
    accepts:
      - protocol: openai
        capabilities: [chat]
        request_contract: chat_completions
    capability_profiles:
      - openai.chat_completions.base
      - openai.chat_completions.tools
      - openai.chat_completions.streaming_usage
      - minimax.openai_chat.thinking
      - minimax.openai_chat.response_extensions
    unsupported_params:
      - response_format
      - seed
      - logprobs
      - top_logprobs
      - parallel_tool_calls
    param_constraints:
      stream_options: [include_usage]
```

这里 `minimax.openai_chat.thinking` 不是新协议,只是在 OpenAI-compatible body 上声明 MiniMax 私有字段 `thinking` / `reasoning_split` 可保真转发。

### 31.4 Field Disposition

仅声明 `supported_params` 不够,还需要声明 converter/formatter 对字段的处置方式:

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

动作含义:

- `preserve`: 原样保留到上游/下游。
- `adapt`: 转换成目标协议等价字段。
- `drop`: 仅允许低风险字段静默丢弃。
- `reject`: 请求携带则拒绝。
- `preserve_vendor_extra`: 进入 vendor extras / observability,不一定改变客户端 wire shape。
- `passthrough_raw`: 仅同协议同模型 zero-copy 场景允许原样穿透。

### 31.5 当前分支落地范围

本分支先落地骨架:

- `capabilityprofile.Profile` 支持 `Includes`,可表达 profile 继承/组合。
- 新增 `minimax.openai_chat.thinking` 与 `minimax.openai_chat.response_extensions` 内置 extension profiles。
- `ProtocolBinding.field_disposition` 支持 request/response 字段处置声明。
- planner 将 effective field disposition 写入 `OutboundSpec`。
- OpenAI converter 根据 binding-scoped request disposition 保留 MiniMax `thinking` / `reasoning_split`,默认 OpenAI 路径仍 drop。

后续任务:

1. 将 response parser/formatter 的 `preserve_vendor_extra` 完整接入 `reasoning_details`、`input_sensitive/output_sensitive`、`base_resp`。
2. 为 Kimi/GLM/MiniMax 建 provider contract fixture,覆盖 `tools + stream_options.include_usage + stream`。
3. 将 `fieldpolicy` 从 provider family 维度升级为 binding-scoped policy,替换 converter 中剩余硬编码 drop。

## 32. 2026-06-02 补充:兼容与适配治理新基线

后续协议能力路由、provider extension profile、字段处置、流式解析和 conformance 测试统一按以下新基线推进:

- `docs/2026-06-02-llm-compatibility-adaptation-governance-plan.md`

该文档整合了 LiteLLM 的广度兼容治理和 rd-llm-adapter 的深度协议严谨性,明确后续方向为:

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

本文件中未展开的新增任务,以后以该新基线文档的 P0-P12 待办为准。

## 33. 2026-06-02 补充:固定采样参数与 OpenAI 客户端兼容模式

### 33.1 背景

`kimi-k2.6` 的 recent failures 说明,OpenAI-compatible 入口不只需要回答“参数是否支持”,还要回答“参数值是否能被这条上游路径承接”。该模型 minimal chat、tools、response_format、stream_options 可通,但显式携带非固定值采样参数时上游返回 400:

```text
temperature: only 1 is allowed
top_p: only 0.95 is allowed
```

这类失败不是协议 adapter bug,也不是 provider tools capability 问题。它是 model-level request param value constraint。若完全透明透传,ChatWise 等客户端默认参数会让用户觉得网关不可用。因此新分支目标必须包含“客户端默认参数兼容治理”。

### 33.2 第一性原理判据

```text
模型是否固定 temperature/top_p 是事实 -> 配置。
网关如何执行 omit/normalize/reject 是算法 -> 代码。
某次请求被怎样处置是事实 -> event/evidence。
```

禁止做法:

- 在 converter 中写 `if model == "kimi-k2.6" { delete(temperature) }`。
- 为普通 OpenAI-compatible provider 新增专属 adapter。
- 静默丢弃 `tools/response_format/reasoning_effort` 等高语义参数。
- 修改请求但不记录 FieldDisposition。

允许做法:

- 在 model/binding config 声明 `param_constraints` 与 `request_param_policy`。
- 在 compatibility mode 中按分类执行低风险 omit/normalize。
- 对语义能力和会话内容错误 fail-closed。
- 将每次非 preserve 行为写入 RequestEvent refs / RawBodyEvent 关联证据。

### 33.3 RequestParamPolicy 目标模型

新增配置对象可挂在 model、binding、route 或 tenant policy 上,优先级按运行时 resolved path 合成:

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

动作语义:

- `preserve`: 原样转发。
- `omit`: 不发给上游,记录 evidence。
- `omit_with_warning`: 不发给上游,记录 evidence,debug/event 中可见。
- `normalize`: 改成配置值,记录原值和目标值。
- `reject`: 返回 4xx,错误中标明 param、model、constraint、建议动作。

默认策略:

| 类别 | 默认动作 | 说明 |
|---|---|---|
| 低风险固定采样参数 | `omit_with_warning` | 兼容 OpenAI 客户端默认参数 |
| 成本/数量参数 | `reject` | 避免隐式改变成本与输出数量 |
| 语义能力参数 | `reject` | 不伪造 tools/json/reasoning 能力 |
| 内容/会话结构 | `reject` | 不替客户端发明对话内容 |

### 33.4 与现有任务对齐

本补充形成 PR12 系列任务:

- `PR12-A`: 扩展 schema,支持 `request_param_policy`、固定值、allowed values、组合约束、on_violation。
- `PR12-B`: 在 binding-aware admission 之后、upstream convert 之前执行 compatibility transform。
- `PR12-C`: 增加 Kimi K2.6 fixed sampling fixture,证明 `temperature/top_p` 被 omit 且请求成功。
- `PR12-D`: 增加 semantic fail-closed guard,证明 `tools/response_format/reasoning_effort` 不会被静默 drop。
- `PR11-C/PR11-D`: 所有 `omit/normalize/reject` 必须记录 FieldDisposition。
- `PR10-A`: Raw-body diff 证明 client request 与 upstream request 的差异均由 policy 声明解释。

### 33.5 验收标准

1. ChatWise 类客户端发送 `kimi-k2.6 + temperature=0.7 + top_p=1` 时,compatibility mode 可转成不携带这些固定采样参数的上游请求。
2. 同一次请求的 RequestEvent / external evidence 中能看到 `temperature/top_p` 的 FieldDisposition。
3. 关闭 compatibility mode 时,网关按配置提前返回可读 400,而不是让上游错误透出为不可解释失败。
4. `tools/response_format/reasoning_effort` 等语义能力在不支持路径上仍然 fail-closed。
5. 代码中没有新增 vendor/model name hot-path if-else。
