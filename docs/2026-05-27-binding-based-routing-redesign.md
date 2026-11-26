# Binding-Based Routing Redesign

- 日期:2026-05-27
- 最近更新:2026-06-02
- 状态:Draft v1(设计征求意见/评审修正,未启动实施)
- 作者:gateway 团队
- 关联:CLAUDE.md (multi-binding ApiTypes 部分) / PR-22AN umbrella / PR #69 (Zhipu OutboundPathPrefix wire) / `docs/2026-06-02-llm-compatibility-adaptation-governance-plan.md`

## 1. 摘要

本设计把网关从入口到上游的路由链路重构为 **5 张显式注册表 + 1 套确定性规则**。目标是消除当前 `ApiTypes` 数组的 silent fallback、`OutboundPathPrefix` 只有 Zhipu adapter 读取的半 wired 状态、adapter 内 URL/Auth 硬编码、跨协议翻译触发点散落在各 adapter 内的问题。

### 1.0 实施定位:企业级平台的必要抽象,不是一次性万能协议路由器

当前网关定位是多区集群部署的企业级 token 转发平台,因此 provider/protocol/path/auth/translator 的选择不能长期依赖 `api_types[]`、adapter 硬编码和 silent fallback。把协议能力显式化为 `protocol_bindings[]` 是合理方向:它解决的是多 provider、多协议、多 endpoint、多区配置一致性、可观测和可回滚问题。

但本文的完整目标态容易被误读为“第一阶段实现任意协议互转”。这不是实施要求。本文应按以下边界执行:

- **方向合理**:显式 binding、BindingResolver、ProtocolRegistry、TranslationMatrix、publisher schema gate 是企业级平台需要的基础能力。
- **实施收敛**:第一阶段只覆盖当前真实业务路径,不承诺任意 `glm -> openai` / `gemini -> anthropic` / `anthropic -> glm` 等跨厂商互转。
- **配置降复杂度**:配置人员不应直接手写所有底层 registry key;codesphere-admin/control-server 或 `admin-sync` 应从高层选项编译生成 `protocol_bindings[]`。
- **代码先兼容、数据后切换**:先上线 reader/validator/shadow compare/DecisionTrace,再做 protocol-bindings-only 数据 cutover;禁止把完整目标态当成单个大 PR。

能力分层:

| 层级 | 范围 | 是否阻塞第一阶段 |
|---|---|---:|
| P0 最小闭环 | OpenAI-compatible inbound -> 当前已支持 provider;消除 silent fallback;provider binding/path/auth 显式化;publisher DTO/dry-run;基础 trace/指标 | 是 |
| P1 生产 cutover 能力 | protocol-bindings-only snapshot validate、strict schema mode、staging shadow compare、bulk provider snapshot、Responses native/compatible 精确分流 | 切生产前需要 |
| P2/P3 未来扩展 | 任意跨厂商协议互转、完整 vendor patch registry、request-level binding override、cost/latency-aware binding ranking、多区 snapshot_epoch/dual-read | 否 |

因此本文是目标架构 + 分阶段落地方案。评审与排期时必须优先收敛到 P0/P1,不能以 P2/P3 能力作为首轮交付范围。

一句话目标:

> 用户请求进网关后,到底能不能走某个 provider、该用哪个协议/路径/key/translator,不能再靠隐式 fallback 和 adapter 硬编码决定;必须变成配置驱动、可验证、可观测、可回滚的确定性决策链。

本文要把 provider/protocol/key/model 路由能力从 `api_types[]` 这种粗粒度标签,升级为 `protocol_bindings[]` 这种可执行契约:明确声明某 provider 接受哪些 `(inbound_protocol, capability, request_contract, logical_model?)`,并给出对应的 `outbound_protocol/path_prefix/auth_scheme/translator`。publisher 作为 gateway runtime config 的数据源,必须能稳定发布这份契约;gateway 则在启动期、snapshot 构建期和请求期按同一规则校验与消费。

核心 invariant:

> 每个上游 HTTP 请求的拼装信息 `(outbound_protocol, path, method, query, auth_scheme, base_url, credential, translator)` 都必须来自显式查表或注册函数。每一步只有 hit / reject / explicit-default 三态,不存在 silent fallback。

职责边界:

- **BindingResolver 负责 provider acceptance**:某 provider 是否接受当前 `(inbound_protocol, capability, logical_model?)` 请求,以及用哪个 `outbound_protocol/path_prefix/auth_scheme` 发出。
- **BindingRegistry 是设计概念,不是新增同名 Go 类型**:当前代码已有 `internal/configsync/provider_registry.go ProviderRegistry`;实施时优先扩展现有 provider snapshot/registry,或命名为 `BindingRegistry` / `ProviderBindingResolver`,避免与现有类型撞名。
- **TranslationMatrix 负责 body/response conversion**:入口协议和上游协议之间如何转换,不能替代 binding 决定 provider 是否可用。
- **ProtocolRegistry 负责 outbound wire metadata**:某 outbound protocol 对某 capability 的 method/path/query/header/codec/variant。
- **AuthSchemes 只负责鉴权**:协议固定 header/query 归 ProtocolRegistry,不塞进 auth。

### 1.1 与 Pipeline 决策点文档的关系

`docs/2026-05-28-gateway-pipeline-decision-points-and-flexibility.md` 是网关能力 umbrella 文档,负责回答“请求从进来到出去有哪些网关决策点,哪些点应该由 runtime 数据驱动,哪些点应保留代码实现”。

本文只解决其中的 **协议/binding 子问题**:

| Pipeline 决策点 | 本文是否负责 | 说明 |
| --- | --- | --- |
| #1 URL pattern -> InboundDecoder | 部分负责 | 本文定义 InboundRegistry 元数据;decoder 实现仍是代码 |
| #2 Endpoint -> inbound protocol/capability/contract | 负责 | RequestContext 正交化 |
| #10 model -> provider candidates | 不负责 | 仍归 ModelCatalog / RouteConfig / routing policy overlay |
| #13/#15 model -> key pool/key strategy | 不负责 | 仍归 KeyPool / KeyStrategy / key policy |
| #16 provider 内 binding 选择 | 负责 | BindingResolver 的核心职责,可带 logical model 约束 |
| #20 outbound method/path/query/auth | 负责 | ProtocolRegistry + AuthSchemes + OutboundRequestBuilder |
| #21 request/response translator | 负责 | TranslationMatrix |
| #22 vendor body patch | 部分负责 | 定义归属和时序;具体 patch 实现可先留在 adapter/codec |
| provider/key 优先级和策略叠加 | 不负责 | 由后续网关内 routing-policy-overlay 设计解决 |

因此:本文是 Pipeline 文档中的一个可实施子设计,不是全链路策略系统。后续若要实现“不同 request/key/model/runtime-class 使用不同 provider、key、协议优先级”,应在 Pipeline 文档基础上另起网关内 routing-policy-overlay 设计;本文只提供协议相关决策点的基础能力。

## 2. 当前现状的问题(grounded refs)

### 2.1 silent fallback(E5 脏边)

`internal/routing/planner.go:111-144` `resolveBinding`:

```
rc.EndpointApiType ∉ provider.ApiTypes
  -> fallback to ApiTypes[0]
```

后果:

- 配置错误不在启动期暴露,运行时表现为“请求看似工作但走到错的 adapter”或“靠 fallback 兜底意外工作”。
- `ApiTypes` 文档声明 set 语义、顺序无关,但 fallback 使 `ApiTypes[0]` 实际承担“主 binding”语义。
- 跨协议工作路径(OpenAI client -> Anthropic/Zhipu provider)可能依赖 fallback,而不是显式配置。

### 2.2 OutboundPathPrefix 半 wired(E6 脏边)

`internal/providerprofile/profile.go:19-26` 定义了 `OutboundPathPrefix`;`internal/upstream/protocol/chat/zhipu.go:114-119` 读取它。其他 adapter(OpenAI/Anthropic/Gemini/Doubao/Azure 等)仍在 adapter 内硬编码 URL path。

`internal/routing/planner.go:108-110` 注释仍写 “OutboundPathPrefix ... never wired”,已与 Zhipu 当前实现不一致。

### 2.3 capability->verb/path 硬编码(E8 脏边)

adapter 在 `BuildRequestRaw` 或 `BuildRequest` 中硬编码 capability 对应 endpoint:

- `internal/upstream/protocol/chat/openai.go:62-63`: `/v1/chat/completions`
- `internal/upstream/protocol/chat/anthropic.go`: `/v1/messages`
- `internal/upstream/protocol/chat/azure.go`: `/openai/deployments/{model}/chat/completions?api-version=...`
- `internal/upstream/protocol/chat/gemini.go`:根据 `std.Stream` 选择 `generateContent` / `streamGenerateContent`

后果:

- 新增 capability 或 provider variant 需要改多个 adapter。
- Azure/Gemini 这类动态 path/query 不能靠简单 `path_prefix + verb` 表达。

### 2.4 跨协议翻译触发隐式(E7 脏边)

`convert.StandardToOpenAI / StandardToAnthropic / StandardToGemini` 是纯函数,但“何时调用哪个转换器”由 adapter 内部决定,没有显式 `(inbound_protocol, outbound_protocol, capability) -> translator` 注册表。

后果:

- 不支持的跨协议组合无法在 planner/dispatch admission 阶段统一拒绝。
- response contract 也散在 responder/adapter 路径中,排障时很难回答“这次请求到底按什么入口协议返回”。

### 2.5 inbound protocol 与 capability 不正交(E1 脏边)

当前 `rc.InboundProtocol` 已存在,真正缺的是一等公民的 `rc.Capability` 与 `rc.RequestContract`。`rc.EndpointApiType` 同时承担“入口 api_type probe”和“上游 binding probe”;transport 还通过 sentinel 字段反推 capability:

- `rc.EmbeddingBody != nil` -> embedding
- `rc.RerankRequest != nil` -> rerank
- `rc.CountTokensBody != nil` -> count_tokens

后果:

- 事件分析维度不正交。
- 新 capability 需要新增 sentinel 字段并修改 transport if/else。

## 3. 目标与非目标

### 3.1 目标

- **G1**:消除 E5 silent fallback。binding 命中即用;不命中 reject 或走显式 `default_binding`。
- **G2**:URL/Auth/header/query 拼装数据化。adapter 不再各自硬编码 endpoint/auth header。
- **G3**:BindingResolver 与 TranslationMatrix 分离。provider acceptance 必须显式配置;translation 只处理转换。
- **G4**:新增 `rc.Capability` 与 `rc.RequestContract`,逐步淘汰 `EndpointApiType` 和 sentinel 字段作为 dispatch 判断依据。
- **G5**:新增 OpenAI-compatible 厂商尽量 0 代码改动;新增协议收敛在 ProtocolRegistry + codec/translator。
- **G6**:每条 miss 都有可观测错误码与诊断上下文,如 `binding_not_available` / `ambiguous_binding` / `translation_unsupported` / `capability_not_supported`。

### 3.1.1 核心要解决的问题

1. **`api_types[]` 表达力不足**:`api_types[]` 只能说明 provider 挂了哪些协议标签,不能表达 inbound protocol、capability、request contract、logical model、path prefix、auth scheme、translator、Responses native/compatible 等真实执行约束。本文用 `protocol_bindings[]` 把这些约束变成显式 provider 契约。
2. **silent fallback 让错误不可见**:当前 `EndpointApiType` 命不中时可能 fallback 到 `ApiTypes[0]`,导致配置错误被吞掉、请求走错协议或靠意外 fallback 工作。本文要求 binding miss 明确 reject 或命中显式 `default_binding`,并记录 reject reason。
3. **provider 选择、binding 选择、key 选择顺序不清**:当前代码在 route/key 选择后才 resolve binding,可能先选中 provider/key,最后才发现协议不支持。目标态应在 attempt candidate 构建期完成 BindingResolver 和 translation viability 判断。
4. **URL/Auth/header/query 分散在 adapter 内**:当前 adapter 各自硬编码 path/auth,导致 `OutboundPathPrefix` 半 wired、URL join 规则不统一、新 provider variant 需要改多处代码。本文把 wire metadata 收敛到 ProtocolRegistry + AuthSchemes + OutboundRequestBuilder。
5. **publisher 不知道新契约则设计无法落地**:publisher 是 gateway 数据源,必须从发布 `api_types[]` 升级为发布 `protocol_bindings[]`,并提供 strict/dry-run/snapshot 能力,保证 gateway 可以一次性切到 protocol-bindings-only。
6. **大重构必须可控**:本设计同时定义 shadow compare、DecisionTrace、feature flag、golden tests、E2E、CB scope 不变量、schema 兼容矩阵和 rollback snapshot,避免在 `RequestContext` / `AttemptPlan` / adapter / publisher schema 上同时大改导致质量失控。

### 3.2 非目标

- **NG1**:E4 路由策略引擎升级(`ProviderStrategy` 字符串 -> 结构化规则 / runtime policy overlay)。
- **NG2**:E2/E3 ModelCatalog + RouteConfig 合表。
- **NG3**:request / key / model / runtime-class overlay 作为一等公民进路由。
- **NG4**:马上合并 OpenAI/Doubao/Azure/Zhipu 为一个巨型 adapter。先抽公共 OutboundRequestBuilder,再逐步合并。
- **NG5**:本期删除所有 legacy sentinel 字段。迁移期保留,但新代码不再依赖它们做能力判断。
- **NG6**:把 decoder body parse、translator 实现、response parser 实现改成配置化。本文数据化的是选择关系、wire metadata、执行顺序和校验;协议解析/转换函数仍应是 Go 注册函数。
- **NG7**:第一阶段实现任意协议互转。`protocol_bindings[]` 可以表达 `openai -> glm`、`glm -> glm`、`glm -> openai`,但首轮只支持 registry/matrix 明确声明且已有业务需求的组合;未知组合必须在 validator 阶段拒绝,不能请求期临时尝试。
- **NG8**:让配置人员直接维护所有底层代码字符串。`accepts[].protocol`、`request_contract`、`outbound_protocol`、`auth_scheme`、`translator` 等必须由 admin/compiler 从高层选项生成,或由受控枚举下拉选择。

## 4. 设计总览:5 张表 + 1 套规则

### 4.1 数据流

```
HTTP request
   |
   v
[E1 InboundRegistry]
   -> rc.InboundProtocol / rc.Capability / rc.RequestContract / decoded request
   |
   v
[E2/E3 Route expansion]
   -> route provider candidates
   |
   v
[E5 BindingResolver(provider, inbound_protocol, capability, request_contract, logical_model, request_features, policy_overlay)]
   -> filter binding/translation-miss providers; build AttemptCandidate(route_entry + provider + binding + protocol_spec + translator_spec)
   |
   v
[E4 Attempt/key selection]
   -> selected attempt + selected key
   |
   +--> [E8 ProtocolRegistry(outbound_protocol, capability, variant)]
   |      -> method, path_template, query, fixed_headers, codec
   |
   +--> [E7 TranslationMatrix(inbound_protocol, outbound_protocol, capability, request_contract)]
   |      -> request translator + response contract/formatter
   |
   +--> [VendorPatchRegistry(provider/binding/outbound_protocol, capability)]
   |      -> post-translation body patch hooks
   |
   +--> [E11 AuthSchemes(auth_scheme)]
          -> auth headers
   |
   v
OutboundRequestBuilder
   -> final HTTP request
```

目标态应把 BindingResolver 前移到 attempt 构建期:先对每个 route provider candidate 解析 binding、protocol spec 与 translation viability,把 `binding_not_available` / `translation_unsupported` 的 provider 从候选集中剔除,再对 `AttemptCandidate(route_entry + provider + resolved_binding + protocol_spec + translator_spec)` 做 policy/health/priority/weight 排序并选 key。当前代码中 `resolveBinding` 位于 key selection 之后;一次性切干净方案下,迁移节奏应是 Phase A 先上兼容代码与影子计算,Phase B/C 用 protocol-bindings-only snapshot 做离线/预发 compare,Phase D 生产 cutover 时把 BindingResolver 前移为 planner 主路径。最终不能再“先选 provider/key,再发现 binding 不支持”。

### 4.2 5 张表清单

| 表 | 职责 | from | to | miss 行为 |
|---|---|---|---|---|
| InboundRegistry | URL 入口事实注册 | URL pattern | protocol + capability + request_contract + decoder | endpoint_not_found |
| BindingRegistry | provider + compiled bindings | provider + inbound_protocol + capability + request_contract + logical_model(optional) + request_features + policy_overlay | selected binding + protocol_spec + translator_spec | binding_not_available / ambiguous_binding / default_binding / translation_unsupported |
| ProtocolRegistry | outbound 协议元数据 | outbound_protocol + capability + variant | method + path/query/header + codec | 启动期校验;runtime capability_not_supported |
| TranslationMatrix | 请求/响应转换 | inbound_protocol + outbound_protocol + capability + request_contract | translator + response formatter/contract | translation_unsupported |
| VendorPatchRegistry | 厂商 body 后处理 | provider/binding/outbound_protocol + capability | post-translation body patch | 默认 no-op |
| AuthSchemes | 鉴权头注入 | scheme name | auth header injection fn | 启动期校验 |

## 5. RequestContext 正交化

新增字段:

```go
type RequestContext struct {
    InboundProtocol string // openai / anthropic / gemini / glm / glm_coding / openai_responses
    Capability      string // chat / embed / rerank / count_tokens
    RequestContract string // chat_completions / responses / anthropic_messages / gemini_generate / embeddings

    // Legacy during migration.
    EndpointApiType string
    EmbeddingBody   []byte
    RerankRequest   *RerankRequest
    CountTokensBody []byte
}
```

迁移期规则:

- decoder 必须写 `InboundProtocol + Capability + RequestContract`。
- `EndpointApiType` 继续写,供旧 `resolveBinding` fallback 与 diff 观测使用。
- `EmbeddingBody/RerankRequest/CountTokensBody` 暂保留,但 transport 后续优先读 `rc.Capability`。
- RequestEvent/UsageEvent 增加 `capability` 与 `request_contract` 字段。

### 5.1 AttemptPlan 字段演进

`OutboundRequestBuilder` 需要拿到 binding 解析后的 URL 拼装信息。当前 `resolveBinding` 返回 `ResolvedApiType` / `ResolvedBaseURL`;其中 planner 注释与实现仍把 `ResolvedBaseURL` 当作 base URL 原样返回,而 Zhipu adapter 另行通过 `providerprofile.ResolveAPITypeSpec(plan.ResolvedApiType).OutboundPathPrefix` 取 path prefix。为避免 builder 阶段继续回查 providerprofile,planner 应在 binding resolve 后写入显式字段:

```go
type AttemptPlan struct {
    ResolvedBaseURL     string // legacy field, migration only
    ResolvedApiType     string // legacy compatibility api_type during migration
    ResolvedBindingName string
    ResolvedProtocol    string // outbound_protocol
    ResolvedPathPrefix  string // binding.path_prefix
    ResolvedAuthScheme  string
    OutboundSpec        *OutboundSpec
}
```

数据流要求:

- `BindingResolver` 产出 `ResolvedBinding`。
- planner 把 `outbound_protocol/path_prefix/auth_scheme/binding_name` 写入 `AttemptPlan`。
- `ResolvedApiType` 在迁移期不是 inbound protocol,而是 legacy compatibility key:优先取 binding 的 `compat_api_type`,否则取 `outbound_protocol`。例如 `glm_coding` 在旧 adapter 未迁完前应写 `glm_coding`,因为当前 Zhipu adapter 仍通过 `ResolvedApiType` 回查 path prefix;builder 完全接管后可逐步退化为 `outbound_protocol` 或删除该字段。
- `AttemptPlan.BaseURL` 在迁移期必须保持裸 provider base URL,不得折叠 `path_prefix`。`path_prefix` 只能进入 `ResolvedPathPrefix` / `OutboundSpec.PathPrefix`;scoped circuit-breaker 当前使用的 scope key 输入(`ProviderID/KeyID/BaseURL/UpstreamModel`)不得因 OutboundSpec 接入而静默变化。若未来决定按 binding/path_prefix 拆 CB 桶,必须引入显式 scope version、shadow diff 和迁移 runbook。
- adapter/dispatcher 用 `AttemptPlan + ProtocolRegistry + AuthSchemes` 构造 `OutboundRequestSpec`。
- Zhipu 当前在 adapter 内通过 `providerprofile.ResolveAPITypeSpec(plan.ResolvedApiType).OutboundPathPrefix` 读取 path prefix;迁移后这条隐式回查应删除。

推荐边界:

- planner-time 解析 provider acceptance、protocol metadata、translation key,产出 immutable `OutboundSpec`。
- `AttemptPlan` 只持有 `*OutboundSpec` 指针和每个 attempt 自己变化的 `APIKey/UpstreamModel/APIVersion/AnthropicBeta` 等值。
- transport-time 不重跑 BindingResolver,只用 `plan.OutboundSpec` 加 attempt 变量渲染最终 request。
- 不把 `ResolvedPath/ResolvedQuery/ResolvedFixedHeaders/TranslatorKey/FormatterKey` 全部平铺进 `AttemptPlan`,避免 plan struct 继续膨胀。

```go
type OutboundSpec struct {
    BindingName     string
    OutboundProtocol string
    PathPrefix     string
    Method         string
    PathTemplate   string
    QueryTemplate  map[string]ValueSource
    FixedHeaders   map[string]ValueSource
    AuthScheme     string
    TranslatorKey  string
    FormatterKey   string
}
```

## 6. InboundRegistry

InboundRegistry 只表达入口事实,不表达上游 provider/binding。

```yaml
inbound_routes:
  - pattern: "POST /v1/chat/completions"
    protocol: openai
    capability: chat
    request_contract: chat_completions
    decoder: decode_openai_chat

  - pattern: "POST /v1/embeddings"
    protocol: openai
    capability: embed
    request_contract: embeddings
    decoder: decode_openai_embedding

  - pattern: "POST /v1/rerank"
    protocol: openai
    capability: rerank
    request_contract: rerank
    decoder: decode_openai_rerank

  - pattern: "POST /v1/responses"
    protocol: openai_responses
    capability: chat
    request_contract: responses
    decoder: decode_openai_responses

  - pattern: "POST /v1/messages"
    protocol: anthropic
    capability: chat
    request_contract: anthropic_messages
    decoder: decode_anthropic_messages

  - pattern: "POST /v1/messages/count_tokens"
    protocol: anthropic
    capability: count_tokens
    request_contract: anthropic_count_tokens
    decoder: decode_anthropic_count_tokens

  # 保留当前 prefix 行为,让 decoder 继续区分 :generateContent / :streamGenerateContent。
  - pattern: "POST /v1beta/models/"
    protocol: gemini
    capability: chat
    request_contract: gemini_generate
    decoder: decode_gemini_generate_prefix

  - pattern: "POST /api/paas/v4/chat/completions"
    protocol: glm
    capability: chat
    request_contract: chat_completions
    decoder: decode_openai_chat

  - pattern: "POST /api/paas/v4/embeddings"
    protocol: glm
    capability: embed
    request_contract: embeddings
    decoder: decode_openai_embedding

  - pattern: "POST /api/coding/paas/v4/chat/completions"
    protocol: glm_coding
    capability: chat
    request_contract: chat_completions
    decoder: decode_openai_chat
```

实现位置:

- 第一阶段仍保留 `internal/ingress/decoder_registry.go DefaultDecoderRegistry()` 的 Go 注册,但每个 decoder 增加 capability/contract 元数据。
- 第二阶段可把上表 embed 成 Go/YAML registry,由 registry 生成 decoder 注册。

## 7. BindingRegistry/ProviderInfo 与 BindingResolver

### 7.1 Provider schema

binding 显式表达 provider acceptance。OpenAI client -> Zhipu provider 是否允许,必须通过 binding 声明;TranslationMatrix 不自动让 provider 接受所有入口协议。

```yaml
providers:
  - id: zhipu-prod
    name: Zhipu GLM
    base_url: https://open.bigmodel.cn
    key_strategy: weight
    bindings:
      - name: glm-standard
        priority: 100
        accepts:
          - protocol: glm
            capabilities: [chat, embed]
        outbound_protocol: glm
        path_prefix: /api/paas/v4
        auth_scheme: jwt-or-bearer

      - name: glm-coding
        priority: 200
        accepts:
          - protocol: glm_coding
            capabilities: [chat]
        outbound_protocol: glm
        path_prefix: /api/coding/paas/v4
        auth_scheme: jwt-or-bearer

      - name: openai-compat-to-glm
        priority: 100
        accepts:
          - protocol: openai
            capabilities: [chat, embed]
        outbound_protocol: glm
        path_prefix: /api/paas/v4
        auth_scheme: jwt-or-bearer

      - name: anthropic-clone-models
        priority: 300
        accepts:
          - protocol: anthropic
            capabilities: [chat]
            models: [claude-haiku-clone, claude-sonnet-clone]
        outbound_protocol: glm
        bridge: anthropic_to_openai_chat
        path_prefix: /api/paas/v4
        auth_scheme: jwt-or-bearer
    default_binding: ""
```

命名说明:

- 文档中的 `BindingRegistry` 是 provider binding 的逻辑表,不建议在代码里再新增一个叫 `ProviderRegistry` 的类型。
- 当前已有 `internal/configsync/provider_registry.go ProviderRegistry`,实施时优先在现有 provider snapshot 上增加 effective bindings 与 `ResolveBinding()` 能力。
- 如果需要独立组件,建议命名为 `BindingRegistry` / `ProviderBindingResolver`,避免与 configsync cache 混淆。

字段:

- `accepts[]`:该 binding 接受的入口协议、capability 集合,以及可选 logical model 约束。
- `outbound_protocol`:上游 wire 协议,用于 ProtocolRegistry/TranslationMatrix 查询。
- `path_prefix`:provider/binding 级 path root,可为空。最终 path = `base_url + path_prefix + protocol.path_template`。
- `auth_scheme`:AuthSchemes key。
- `compat_api_type`:迁移期可选字段,用于填充旧 `AttemptPlan.ResolvedApiType`。为空时默认等于 `outbound_protocol`;`glm_coding` / `openai_responses` 这类旧代码仍有特殊语义的 binding 必须显式写。
- `priority`:用于 overlap 场景的显式优先级。值越大越具体/优先。
- `models`:可选 logical model allowlist。为空表示该 accepts entry 对所有 model 生效;非空时只有请求 logical model 命中才生效。
- `default_binding`:显式 fallback。空 = 严格模式下直接 reject。

### 7.2 BindingResolver 算法

请求期不遍历 raw `provider.protocol_bindings[]`。raw protocol bindings 只允许在 snapshot 构建期参与 validation / index build;请求期输入必须是 `CompiledProvider.BindingIndex`。逻辑算法写成 `match(...)` 只是表达语义,实现形态应是 O(1)/小集合 lookup + 少量候选排序。

权威签名:

```text
match(
  provider,
  inbound_protocol,
  capability,
  request_contract,
  logical_model,
  request_features,
  policy_overlay?
)
```

其中:

- `request_contract` 用于区分 chat_completions / responses / anthropic_messages 等请求契约。
- `request_features` 是 decoder 提取的轻量特征,例如 `responses_stateful=true`、`stream=true`、`has_tools=true`。它不能包含原始请求体大对象。
- `policy_overlay` 是 Pipeline/RoutingPolicyOverlay 已合并好的结果;BindingResolver 只消费 allow/deny/prefer,不解析 scope、不合并 policy、不查 KeyMeta。nil overlay 等价于 `EmptyPolicyOverlay`(allow-all/no-preference)。

```text
match(provider, inbound_protocol, capability, request_contract, logical_model, request_features, policy_overlay):
  raw_candidates = provider.binding_index.resolve_candidates(
    inbound_protocol,
    capability,
    logical_model,
    request_contract
  )

  candidates = []
  reject_reasons = []

  for binding in raw_candidates:
    if policy_overlay.denies_binding(binding.ref_or_name):
      reject_reasons.add(binding, binding_denied)
      continue
    if policy_overlay.denies_outbound_protocol(binding.outbound_protocol):
      reject_reasons.add(binding, protocol_denied)
      continue
    if policy_overlay.allowed_outbound_protocols_non_empty() &&
       !policy_overlay.allows_outbound_protocol(binding.outbound_protocol):
      reject_reasons.add(binding, protocol_not_allowed)
      continue
    if !ProtocolRegistry.supports(binding.outbound_protocol, capability):
      reject_reasons.add(binding, capability_not_supported)
      continue

    protocol_spec = ProtocolRegistry.resolve(binding.outbound_protocol, capability, request_features)
    translator_spec = TranslationMatrix.can_translate(
      inbound_protocol,
      binding.outbound_protocol,
      capability,
      request_contract,
      request_features
    )
    if translator_spec miss:
      reject_reasons.add(binding, translation_unsupported)
      continue

    candidates.append(binding + protocol_spec + translator_spec)

  if len(candidates) == 0:
    default_candidate = resolve_default_binding(provider, capability, request_contract, request_features, policy_overlay)
    if default_candidate ok:
      emit binding_default_used(provider, default_candidate, inbound_protocol, capability, logical_model)
      return default_candidate with explicit_default=true
    reject summarize_provider_reject(reject_reasons)

  sort candidates by total ordering:
    priority desc,
    policy_preference_rank desc,
    model_specificity desc,
    protocol_specificity desc,
    capability_specificity desc,
    default_rank desc,
    name asc

  if top candidate is unique:
    emit metric/log multiple_bindings_matched if len(candidates) > 1
    return top

  reject ambiguous_binding
```

注意:

- `ProtocolRegistry.supports` miss 是 per-binding reject,不能直接 reject 整个 provider;同 provider 其他 binding 仍可能支持该 capability。
- `TranslationMatrix.can_translate` 必须在 attempt 构建期执行轻量可行性判断。否则 stateful Responses 可能先选中 compatible binding,最后 translator 才拒绝,错过低优先级 native provider。
- BindingResolver 输出不只是 binding name,还应包含 `protocol_spec` 与 `translator_spec`,形成可执行 `AttemptCandidate`。

`models` 约束只作用于 binding acceptance,不替代 ModelCatalog/RouteConfig 的 model->provider 选择。它解决的是“同一个 provider 已被路由选中后,不同 logical model 需要不同 outbound protocol/path/auth”的场景。若 `models` 为空,表示该 accepts entry 对所有 logical model 生效。排序口径是:同 `priority` 下 model-specific binding 优先于 wildcard binding;如果 operator 显式给 wildcard 更高 `priority`,则以 operator priority 为准。

PolicyOverlay 与 BindingResolver 的接缝:

- `denied_outbound_protocols` / `allowed_outbound_protocols` 在候选 binding 过滤阶段生效,位置在 index 命中之后、加入 `candidates` 之前。deny 优先于 allow。
- `preferred_bindings` / `preferred_outbound_protocols` 不应覆盖 deny,只参与排序加权;排序键中 `priority` 仍高于 policy preference,在 `priority` 之后、`model_specificity` 之前使用 `policy_preference_rank`。
- `preferred_bindings` 的引用必须有命名空间:provider-local name 只在当前 provider 内解释;跨 provider 引用必须写 `provider_id/binding_name`;更推荐使用 `binding_tags/resource_class` 做策略引用。
- 请求级 binding override(header/hint) 如果允许,必须先经过 policy allow/deny、capability 与 translation viability 校验;命中多个或命中不可用时返回 `binding_override_invalid`,不能绕过 BindingResolver。
- cost/latency 默认应在 AttemptSelector 层影响 provider/attempt 排序;只有同 provider 多 binding 同时命中时,才可作为 binding 排序信号,输入来自 policy/health snapshot,不得在 BindingResolver 内动态访问外部系统。

`default_binding` 的 `supportsDefault(capability)` 是 capability-only 检查 + `ProtocolRegistry.supports(b.outbound_protocol, capability)`,不要求 `accepts.protocol` 匹配当前 inbound protocol。也就是说,`default_binding` 是显式配置的跨入口 fallback,不是 strict match 的另一种写法。但 default binding 绝不能成为 policy bypass:

- 默认不自动生成 `default_binding`。
- `default_binding` 必须在 snapshot 构建期解析成指针/索引,请求期不得按 name 遍历查找。
- 每次命中必须输出 `binding_default_used`。
- 生产 protocol-bindings-only cutover 前必须审计 default binding,确认这是 admin 有意兼容跨 inbound protocol,不是遗留 silent fallback 的残留。
- default candidate 必须完整通过 normal candidate 的校验链:`denied_binding`、`denied_outbound_protocols`、`allowed_outbound_protocols`、request override、`ProtocolRegistry.supports`、`TranslationMatrix.can_translate`。只写 `!policy_overlay.denies(b)` 不够。
- 如果需要跨 inbound protocol default,建议 binding 显式标记 `default_accepts_cross_protocol=true`,并在 validator 中强制审计。

排序必须是 total ordering,不能把 protocol 数和 capability 数揉成一个不可比较的 `specificity`。建议规则:

- `priority`:数值越大越优先,表达 provider 内 operator 静态优先级。
- `policy_preference_rank`:只表达已合并 policy 的偏好,不扩大 allow scope;若要强制,使用 `allowed_bindings/denied_bindings`。
- `model_specificity`:按所有 `accepts[]` 的 models 并集计算,显式 model allowlist > wildcard;allowlist 越短越具体。
- `protocol_specificity`:按所有 `accepts[]` 的 protocol 并集计算,接受的 protocol 越少越具体,单 protocol > 多 protocol。
- `capability_specificity`:按所有 `accepts[]` 的 capability 并集计算,接受的 capability 越少越具体,单 capability > 多 capability。
- `default_rank`:直接命中 > `default_binding`。
- `name`:字典序只作为稳定排序,不作为策略优先级。

启动期校验必须保证生产配置不会出现不可判定的并列最高候选。`default_binding` 是显式默认,不是 silent fallback;每次触发都必须产生日志/指标事件,用于 strict 切换前发现配置依赖。

### 7.3 Multi-binding overlap 纪律

同一个 logical model 允许对应多个 `protocol_bindings[]`。这不是配置错误,而是本方案要解决的核心场景:同一个 provider/model 可能同时提供 OpenAI-compatible chat、GLM native chat、Responses native、Embedding 或特殊 coding endpoint。关键约束是 **可以多,但必须能唯一选出一个可执行 binding**。

典型选择流程:

1. ModelCatalog/RouteConfig 先决定“这个 logical model 可以走哪些 provider”。
2. BindingResolver 再在单个 provider 内,按 `inbound_protocol + capability + request_contract + logical_model + request_features` 找 binding 候选。
3. PolicyOverlay 的 allow/deny/prefer 在候选过滤和排序阶段生效,不能绕过 capability / protocol / translation 校验。
4. `ProtocolRegistry.supports` 与 `TranslationMatrix.can_translate` 在 attempt 构建期做可行性过滤。
5. 多个候选同时成立时,按 `priority -> policy_preference_rank -> model/protocol/capability specificity -> default_rank -> name` 做 total ordering。
6. 如果最高候选仍不可唯一判定,启动期 validator 应拒绝为 `ambiguous_binding_config`;请求期残留命中必须拒绝为 `ambiguous_binding`,不得随机选或回落到 `api_types[0]`。

例如同一个 `glm-4.5` 可以有多个 binding:

```yaml
protocol_bindings:
  - name: openai-chat-to-glm
    priority: 100
    accepts:
      - protocol: openai
        capabilities: [chat]
        request_contract: chat_completions
        models: ["glm-4.5"]
    outbound_protocol: glm
    translator: openai-compat-to-glm

  - name: glm-native-chat
    priority: 120
    accepts:
      - protocol: glm
        capabilities: [chat]
        request_contract: glm_chat
        models: ["glm-4.5"]
    outbound_protocol: glm
    translator: passthrough

  - name: openai-responses-native
    priority: 200
    accepts:
      - protocol: openai_responses
        capabilities: [chat]
        request_contract: responses
        models: ["glm-4.5"]
    outbound_protocol: openai_responses
    translator: passthrough
```

选择结果:

| 请求 | 命中 binding | 原因 |
|---|---|---|
| OpenAI `/v1/chat/completions` + `glm-4.5` | `openai-chat-to-glm` | `inbound_protocol=openai` 且 `request_contract=chat_completions` |
| GLM native chat + `glm-4.5` | `glm-native-chat` | `inbound_protocol=glm` 且 `request_contract=glm_chat` |
| OpenAI `/v1/responses` + `glm-4.5` | `openai-responses-native` | `inbound_protocol=openai_responses` 且 `request_contract=responses` 更具体 |
| 两条 OpenAI chat binding 同 priority 同 specificity | reject | 配置不可判定,返回 `ambiguous_binding` |

允许“更具体 binding 覆盖通用 binding”,但必须可判定。例如:

```yaml
- name: glm-general
  priority: 100
  accepts:
    - protocol: glm
      capabilities: [chat, embed]

- name: glm-chat-special
  priority: 200
  accepts:
    - protocol: glm
      capabilities: [chat]
```

拒绝以下配置:

```yaml
- name: a
  priority: 100
  accepts: [{protocol: openai, capabilities: [chat]}]
- name: b
  priority: 100
  accepts: [{protocol: openai, capabilities: [chat]}]
```

## 8. ProtocolRegistry

ProtocolRegistry 管 outbound 协议能力,不管 provider 是否接受某入口协议。

```yaml
protocols:
  openai:
    family: openai
    codec: openai_chat_codec
    capabilities:
      chat:
        method: POST
        path: "/chat/completions"
      embed:
        method: POST
        path: "/embeddings"
      rerank:
        method: POST
        path: "/rerank"

  glm:
    family: openai
    codec: openai_chat_codec
    capabilities:
      chat:
        method: POST
        path: "/chat/completions"
      embed:
        method: POST
        path: "/embeddings"

  doubao_ark:
    family: openai
    codec: openai_chat_codec
    capabilities:
      chat:
        method: POST
        path: "/api/v3/chat/completions"
      embed:
        method: POST
        path: "/api/v3/embeddings"

  azure_openai:
    family: openai
    codec: openai_chat_codec
    capabilities:
      chat:
        method: POST
        path: "/openai/deployments/{upstream_model}/chat/completions"
        query:
          api-version:
            default: "2024-02-01"
            override_from_plan: api_version
      embed:
        method: POST
        path: "/openai/deployments/{upstream_model}/embeddings"
        query:
          api-version:
            default: "2024-02-01"
            override_from_plan: api_version

  anthropic:
    family: anthropic
    codec: anthropic_messages_codec
    capabilities:
      chat:
        method: POST
        path: "/messages"
      count_tokens:
        method: POST
        path: "/messages/count_tokens"
    fixed_headers:
      anthropic-version:
        default: "2023-06-01"
        override_from_plan: api_version
      anthropic-beta:
        merge_from_plan: [anthropic_beta, client_anthropic_beta]

  gemini:
    family: gemini
    codec: gemini_codec
    capabilities:
      chat:
        method: POST
        variants:
          select_by: request.stream
          cases:
            false:
              name: non_stream
              path: "/{api_version}/models/{upstream_model}:generateContent"
            true:
              name: stream
              path: "/{api_version}/models/{upstream_model}:streamGenerateContent"
        variables:
          api_version:
            default: "v1beta"
            override_from_plan: api_version
      embed:
        method: POST
        path: "/{api_version}/models/{upstream_model}:embedContent"
        variables:
          api_version:
            default: "v1beta"
            override_from_plan: api_version

  openai_responses:
    family: openai_responses
    stateful: true
    codec: openai_responses_codec
    capabilities:
      chat:
        method: POST
        path: "/responses"
```

设计要点:

- `method` 从第一版就纳入 schema,避免 GET `/v1/models` 等 endpoint 后续返工。
- `variants` 用于 Gemini stream/non-stream 这类同 capability 不同 path 的情况。第一版只支持有限枚举选择,例如 `select_by: request.stream`,不要引入通用表达式 DSL。
- Gemini 的 `api_version` 是 path segment,不是 query;默认 `v1beta`,由 `AttemptPlan.APIVersion` 覆盖。builder 需要支持 path template 变量,并在 URL join 前替换。
- Azure 作为 `azure_openai` outbound_protocol,不要强行复用 `openai` + path_prefix,否则 deployment path/query/auth 特例会继续外溢。
- 协议固定 header/query 属于 ProtocolRegistry,不是 AuthSchemes。

## 9. TranslationMatrix

TranslationMatrix 只决定转换,不决定 provider acceptance。当前 prod 闭世界只允许
显式 bridge 白名单里的跨协议正例；其它历史设想组合必须作为负例或后续设计处理，
不能写成可直接投产的 provider binding 样例。

```yaml
translations:
  - from: anthropic
    to: openai
    capability: chat
    request_contract: anthropic_messages
    request: standard_to_openai
    bridge: anthropic_to_openai_chat
    response: openai_to_anthropic_formatter

  - from: responses
    to: openai
    capability: chat
    request_contract: responses
    request: responses_to_chat_synthesis
    bridge: responses_to_chat
    response: chat_to_responses_synthesis
    preconditions:
      - no_stateful_responses_fields

negative_examples_not_whitelisted:
  - from: openai
    to: anthropic
    reason: no bridge registered
  - from: openai
    to: gemini
    reason: no bridge registered
  - from: gemini
    to: openai
    reason: no bridge registered
```

查询逻辑:

```
resolveTranslator(inbound, outbound, capability, request_contract):
  if explicit matrix entry exists:
    return entry

  outbound_family = ProtocolRegistry.family(outbound)
  if outbound_family != outbound AND explicit matrix entry exists for (inbound, outbound_family, capability, request_contract):
    return entry

  if same family AND request_contract is declared compatible with outbound codec:
    return same_family translator/formatter

  reject translation_unsupported
```

重要约束:

- 不能简单写成 “same family -> raw passthrough”。OpenAI Responses -> OpenAI Chat Completions 就是同大类但 contract 不兼容的典型例子。
- 历史方案曾考虑按 canonical family 复用转换,例如 `anthropic -> openai` 命中
  `outbound_protocol=glm` 的 family fallback。当前 prod explicit bridge whitelist
  不采用该放大规则；未注册 bridge 的跨协议/跨厂商组合必须在校验阶段拒绝或作为负例记录。
- `to` 可以是具体 outbound protocol,也可以是 canonical family。推荐跨 vendor 复用的转换写 family 名,厂商特例再写具体 protocol 覆盖。
- `preconditions` 在 translator 执行前检查。`openai_responses -> openai` 的 compatible synthesis 只有在没有 `previous_response_id/store/truncation` 等 stateful 字段时成立;失败时返回 `responses_native_required`,而不是 `translation_unsupported`。
- `same_family` 可以是 `StandardToOpenAI` 这类轻转换,不必等于 raw body zero-copy。
- raw passthrough 仍由 FastPathPolicy 单独判断,必须同时满足 model 不改写、field policy 不改写、request_contract 兼容等条件。

### 9.1 Vendor-specific body massage 归属

当前 adapter 内不只有协议转换,还有 vendor-specific body patch。例如:

- Zhipu:在 `StandardToOpenAI` 后把 reasoning 字段改写为厂商需要的 `thinking` 形态。
- Azure:同 OpenAI family,但 deployment path、`api-version` query、部分字段名/限制可能有厂商差异。

设计上拆成两层:

```text
TranslationMatrix:
  inbound_protocol + outbound_protocol + capability + contract
  -> canonical request translator

VendorPatchRegistry:
  provider/binding/outbound_protocol + capability
  -> post-translation request patch
```

执行顺序:

```text
decoded StandardRequest
  -> TranslationMatrix request translator
  -> VendorPatchRegistry post-translation body patch
  -> OutboundRequestBuilder URL/query/header/auth 合成
```

Vendor patch 不应修改 route/binding 选择结果。第一阶段不强制抽独立 `VendorPatchRegistry`;可以让 codec/adapter 暂时保留这些 patch。但文档必须明确它们不属于 BindingResolver,也不应塞进 AuthSchemes。等 ProtocolRegistry/TranslationMatrix 稳定后,再把 Zhipu reasoning、Azure 字段差异等迁到显式 post-translation hook。

## 10. AuthSchemes

```yaml
auth_schemes:
  bearer:
    headers:
      Authorization: "Bearer {key}"

  x-api-key:
    headers:
      X-API-Key: "{key}"

  azure-key:
    headers:
      api-key: "{key}"

  google-key:
    headers:
      x-goog-api-key: "{key}"

  jwt-or-bearer:
    transform: zhipu_jwt_if_single_dot
    headers:
      Authorization: "Bearer {transformed_key}"
```

实现位置:`internal/auth/schemes.go`。`transform` 是纯函数 `func(rawKey string) (string, error)`。

## 11. OutboundRequestBuilder

先不要立刻合并 OpenAI/Doubao/Azure/Zhipu adapter。第一步新增公共 builder,adapter 继续负责 body transform 与 response parse。

```go
type OutboundRequestSpec struct {
    BaseURL     string
    PathPrefix  string
    Method      string
    Path        string
    Query       map[string]string
    Headers     map[string]string
    AuthScheme  string
    APIKey      string
    Body        []byte
    Variables   map[string]string // upstream_model, deployment_id, api_version, etc.
}
```

builder 负责:

- path template 渲染与变量白名单校验。
- URL join,顺序固定为 `base_url + path_prefix + protocol.path_template`;path template 变量先替换,再 join。
- URL join 需要避免重复 slash/base suffix。例如 base URL 已带 `/v1` 且 path_prefix 也是 `/v1` 时只保留一份。
- query 合成,如 Azure `api-version`。
- protocol fixed headers 合成,如 `anthropic-version`。
- auth scheme 注入。

adapter 改造原则:

- body transform 保留在 adapter/codec/translator。
- response parse/format 保留在 adapter/codec/formatter。
- URL/Auth/header/query 从 binding + ProtocolRegistry + AuthSchemes 获取。

## 12. `api_types[]` 到 `protocol_bindings[]` 的离线编译规则

命名约束:publisher 已有 `ResourceBindings` / `AllowanceBindings` 表达配额/权益 binding。协议路由新增 wire 字段统一命名为 `protocol_bindings[]`,Go 字段为 `ProtocolBindings []ProtocolBinding`;本文保留“binding / bindings-only”作为概念简称,但生产 ProviderInfo v2 不新增裸 `Bindings []ProviderBinding` 字段。

一次性切干净后,gateway runtime 不再依赖 `api_types[]`,也不再在请求期做 legacy promote。本节的表只用于 **cutover 前的离线编译 / audit / golden tests**:

```text
旧 provider snapshot(api_types/base_url/历史兼容策略)
  -> offline compiler
  -> bindings-only ProviderInfo
  -> gateway protocol-bindings-only validation
```

| legacy api_type | compiled accepts | outbound_protocol | path_prefix | auth_scheme |
|---|---|---|---|---|
| openai | openai:[chat,embed,rerank] | openai | /v1 | bearer |
| anthropic | anthropic:[chat,count_tokens] | anthropic | /v1 | x-api-key |
| gemini | gemini:[chat,embed] | gemini | "" | google-key |
| glm | glm:[chat,embed], openai:[chat,embed] | glm | /api/paas/v4 | jwt-or-bearer |
| glm_coding | glm_coding:[chat], openai:[chat] | glm_coding | /api/coding/paas/v4 | jwt-or-bearer |
| zhipu | glm:[chat,embed], openai:[chat,embed] | glm | /api/paas/v4 | jwt-or-bearer |
| doubao | openai:[chat,embed] | doubao_ark | "" | bearer |
| azure | openai:[chat,embed] | azure_openai | "" | azure-key |
| openai_responses | openai_responses:[chat] | openai_responses | /v1 | bearer |
| cohere_v2 | openai:[rerank], cohere_v2:[chat,rerank]按实际支持拆分 | cohere_v2 | /v2 | bearer |

规则:

- compiler 输出的 provider JSON 必须只有 `protocol_bindings[]` 作为 routing 输入;生产 cutover 后 `api_types[]` 不再写入 `gw:providers`。
- 表中 `glm` / `zhipu` 显式生成 OpenAI-compatible compat binding,用于覆盖历史上靠 `ApiTypes[0]` silent fallback 工作的路径。
- 不能被安全编译的 provider 必须进入人工清单,由 admin 选择“补 compat binding”或“切后显式拒绝”,不能让 runtime fallback 兜底。
- compiler / audit 必须有 golden tests 覆盖当前所有 `providerprofile.RegisteredAPITypes()`;新增 legacy api_type 没有编译规则时测试失败。
- `compat_api_type` 只用于 cutover 前后短窗口的 `ResolvedApiType` / compare / 回滚兼容;protocol-bindings-only 主路径不依赖它。
- 若选择最激进的代码+数据同窗口硬切,本节 compiler 仍必须先离线跑完并生成可回滚 snapshot。

## 13. 错误模型

运行时错误码:

- `endpoint_not_found`:没有 inbound route。
- `binding_not_available`:provider 没有接受该 `(inbound_protocol, capability)` 的 binding。
- `ambiguous_binding`:多个 binding 命中且无法判定唯一最高优先级。
- `capability_not_supported`:binding 的 outbound_protocol 不支持该 capability。
- `translation_unsupported`:有 binding,但转换矩阵不支持。
- `auth_scheme_unknown`:配置错误,provider 不进入可路由集合。
- `path_template_invalid`:配置错误,provider 不进入可路由集合。
- `protocol_unknown`:配置错误,provider 不进入可路由集合。

示例错误体:

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "binding_not_available",
    "message": "provider zhipu-prod has no binding for inbound_protocol=openai capability=chat",
    "metadata": {
      "provider": "zhipu-prod",
      "looked_up": {
        "inbound_protocol": "openai",
        "capability": "chat"
      },
      "available_bindings": [
        {
          "name": "glm-standard",
          "accepts": [{"protocol": "glm", "capabilities": ["chat", "embed"]}],
          "outbound_protocol": "glm"
        }
      ]
    }
  }
}
```

实现注意:

- 当前 `model.APIError` 已有 `Metadata map[string]any`,但没有名为 `details` 的外部字段。
- 本设计默认复用现有 `metadata` 字段承载 `looked_up` / `available_bindings` / `available_translations`;只有坚持外部字段名必须叫 `details` 时才需要改错误 envelope。
- 所有 inbound formatter 都要确认错误序列化兼容;对 OpenAI-compatible 响应建议先复用 `metadata`,并由 disclosure policy 控制是否对外暴露 provider 诊断,避免一次性改变外部错误 schema。

## 14. 启动期校验

遵循当前网关容错哲学:单个 provider 配错时,该 provider 不进入可路由集合;gateway 继续服务健康 provider。只有全局必需配置缺失、所有 provider 不可用、或 registry 自身无法加载时,readiness fail。

Provider-level 校验:

- `bindings` 非空。`api_types[]` 只允许在 cutover 前的离线 compiler/audit 输入中出现,不得作为生产 runtime provider validation 的兜底。
- `binding.name` 唯一。
- `binding.accepts` 非空。
- `accepts.protocol` 是已注册 inbound protocol。
- `accepts.capabilities` 非空且合法。
- `outbound_protocol` 已注册。
- `outbound_protocol` 支持声明 capability。
- `auth_scheme` 已注册。
- `compat_api_type` 如果存在,必须是已注册 legacy api_type,且与 `outbound_protocol/path_prefix/auth_scheme` 不冲突。若 `compat_api_type` 为空,默认值 `outbound_protocol` 也必须能被迁移期 legacy `ResolveAPITypeSpec` 识别;protocol-bindings 路径禁止在 `ResolvedApiType` miss 后静默 fallback 到 `providercaps.UpstreamProtocolFor(providerID)`。
- `path_prefix/path_template` 变量只允许白名单(`upstream_model`, `deployment_id` 等)。
- `default_binding` 如果存在,必须指向有效 binding。
- 多 binding overlap 必须有唯一优先级,否则 provider validation = `ambiguous_binding_config`。

Protocol-level 校验:

- 每个 capability 有 method。
- path template 变量合法。
- variant 条件合法且互斥。
- codec 函数存在。
- fixed header/query override 来源合法。

Translation-level 校验:

- matrix 的 `from/to/capability/request_contract` 都存在。
- request translator 与 response formatter 函数存在。
- 显式声明的 same-family compatible contract 可解析。

## 15. 请求生命周期示例

### 15.1 OpenAI client -> Zhipu GLM provider

前提:Zhipu provider 显式配置 `openai-compat-to-glm` binding。

```
HTTP IN: POST /v1/chat/completions body={"model":"glm-4.7", ...}

InboundRegistry:
  protocol=openai
  capability=chat
  request_contract=chat_completions

ModelCatalog/RouteConfig:
  glm-4.7 -> provider zhipu-prod, upstream_model glm-4.7

BindingResolver(zhipu-prod, openai, chat):
  selected binding=openai-compat-to-glm
  outbound_protocol=glm
  path_prefix=/api/paas/v4
  auth_scheme=jwt-or-bearer

ProtocolRegistry(glm, chat):
  method=POST
  path=/chat/completions

TranslationMatrix(openai -> glm, chat, chat_completions):
  family(openai)==family(glm)==openai and contract compatible
  translator=standard_to_openai or same-family passthrough

AuthSchemes(jwt-or-bearer):
  Authorization: Bearer <jwt-or-raw-token>

Final outbound:
  POST https://open.bigmodel.cn/api/paas/v4/chat/completions
```

如果未配置 `openai-compat-to-glm`,则 BindingResolver 返回 `binding_not_available`;不再 fallback 到 `ApiTypes[0]`。

### 15.2 Gemini stream

```
InboundRegistry:
  protocol=gemini capability=chat request_contract=gemini_generate

BindingResolver:
  outbound_protocol=gemini

ProtocolRegistry(gemini, chat):
  request.stream=true -> variant=stream
  path=/{api_version}/models/{upstream_model}:streamGenerateContent
```

这避免把 stream 请求错误打到 `generateContent`。

### 15.3 Responses native 与 compatible

Responses inbound 不是简单的 “有 openai_responses binding 才能工作”。当前代码已经区分 Native 与 Compatible,设计应保留这个语义。

```text
InboundRegistry:
  protocol=openai_responses capability=chat request_contract=responses

Case A: provider 有 openai_responses binding
  BindingResolver -> outbound_protocol=openai_responses
  ResponsesMode -> native_passthrough
  stateful fields(previous_response_id/store/truncation) allowed

Case B: provider 有显式 responses-compatible-to-openai-chat binding
  accepts.protocol=openai_responses
  outbound_protocol=openai
  TranslationMatrix(openai_responses -> openai, request_contract=responses)
  precondition=no_stateful_responses_fields
  if request has previous_response_id/store/truncation:
      compatible binding 在 attempt 构建期被过滤
      如果无 native candidate -> reject responses_native_required
  else:
      allow compatible synthesis
```

因此:

- `previous_response_id/store/truncation` 这类 stateful 字段必须要求 Native binding。
- reasoning-only / stateless Responses 请求可以走 chat-completions compatible path,但必须由显式 `responses-compatible-*` binding 表达,不能靠普通 `openai` chat binding 隐式命中。
- 这不是 legacy fallback,而是显式 contract synthesis;protocol-bindings-only cutover 删除 `api_types` runtime fallback 不应删除该能力。
- `previous_response_id` 命中 session affinity 时,应在 model/attempt selection 前形成 stateful route constraint;命中后强约束 provider/key/binding,不可用时返回明确错误,不能重新自由路由到其他 compatible provider。

### 15.4 Count tokens capability 拒绝

`/v1/messages/count_tokens` 应在网关内拒绝不能表达该 capability 的 provider,不要等上游 404。

```text
InboundRegistry:
  protocol=anthropic capability=count_tokens request_contract=anthropic_count_tokens

BindingResolver:
  if zhipu anthropic-compat binding only accepts chat:
      binding_not_available
  if binding mistakenly accepts count_tokens but outbound_protocol=glm:
      ProtocolRegistry(glm, count_tokens) miss -> capability_not_supported
```

这修复了当前 multi-binding `api_types=["glm","glm_coding","anthropic"]` 可能把 Anthropic count_tokens 打到非 Anthropic upstream 的隐患。

## 16. 一次性 protocol-bindings-only cutover 策略

目标是 **数据面一次性切到 protocol-bindings-only**,避免长期维护 `api_types[] + protocol_bindings[]` 双轨。但为了质量和回滚,代码发布仍建议先具备兼容/审计能力,再做一次受控数据 cutover。

Cutover 不变量:

- **no mixed schema**:protocol-bindings-only provider payload 必须使用 `ProviderInfoSchemaVersion=2`;v1 provider 只允许在 `legacy_compat` / rollback 模式读取。
- **no partial snapshot**:provider/routes/keypool/policy/platform config 必须同一 `snapshot_epoch/topology_revision`;gateway 只加载同一 epoch。
- **no runtime api_types routing**:生产 strict 模式下 `api_types[]` 即使存在也必须被 loader 忽略并告警,不得参与 planner。
- **fail to last-good snapshot**:新 snapshot 任一 strict gate 失败,整批 reject,继续服务 last-good snapshot。
- **old gateway never reads new snapshot**:v2 snapshot 激活前必须确认所有 gateway 实例具备 v2 dual-read 能力。


### 16.1 Phase A:兼容代码与观测先上线(不切数据)

- gateway 增加 `ProviderInfo.protocol_bindings[]` reader、BindingResolver、protocol-bindings-only validator、diff/trace 指标。
- publisher 增加 `protocol_bindings[]` wire struct / DTO / validation dry-run,但暂不拒绝旧 `api_types[]`。
- codesphere-admin/control-server 开始能从 channel/provider 配置编译 `protocol_bindings[]`。
- 当前行为不变:旧 `resolveBinding` 仍是主路径,新 resolver 只做 shadow compare。生产 shadow compare 默认采样,关键客户/关键模型可提高采样;shadow compare 超时/异常不影响主请求,且不构建 full trace。
- 工作量不要低估:Phase A 建议拆成 A.1/A.2。A.1 gateway 端兼容代码 + DecisionTrace + BindingResolver shadow 约 1 周;A.2 publisher 端 `protocol_bindings[]` DTO/wire struct/provider validator dry-run + fixture 更新约 1-2 周。Phase A 不切生产数据,但不是“几天加字段”级别。
- 指标:
  - `gateway_binding_resolution_diff_total{provider,reason}`
  - `gateway_binding_compile_gap_total{provider,reason}`
  - `gateway_binding_legacy_fallback_total{provider,inbound_protocol,fallback_to}`

### 16.2 Phase B:离线生成 protocol-bindings-only snapshot

- freeze provider/channel 配置变更窗口,导出当前 Redis/DB 中 provider、route、keypool、channel 配置。
- 使用第 12 节 compiler 生成 bindings-only `ProviderInfo`。
- 对不能自动编译的 provider 生成人工清单,必须在 cutover 前处理。
- 输出两份 snapshot:
  - `snapshot_old_legacy.json` 用于回滚。
  - `snapshot_new_bindings_only.json` 用于切换。
- 每份 snapshot 必须带 `snapshot_manifest.json`:snapshot_id、epoch、source revisions、compiler version、gateway/publisher build version、schema version、domain hashes、whole snapshot hash、validation summary。
- compiler 输出必须 deterministic,同输入多次生成 byte-level 或 semantic hash 等价;`compile_gap_report.json` gap 为 0 才允许 cutover。

### 16.3 Phase C:全量离线校验与 staging shadow

离线校验必须覆盖:

- provider.protocol_bindings 非空、binding.name 唯一、accepts/outbound_protocol/path_prefix/auth_scheme 合法。
- 每个 active route provider 都能 resolve 至少一个 binding。
- 每个 active provider 有可用 key,且 key whitelist 覆盖 route model。
- ProtocolRegistry 支持 `outbound_protocol + capability`。
- TranslationMatrix 对所有 inbound/outbound/capability/contract 组合可命中或明确 reject。
- 历史 OpenAI-compatible fallback provider 已显式 binding 化。
- Responses native/compatible、count_tokens、embeddings、rerank、Gemini api_version 等关键路径有 E2E。

staging 使用生产等价 snapshot 跑 smoke + shadow compare。diff 必须归零或逐项签字接受。

除真实/预发流量外,必须跑 deterministic replay corpus。replay 维度至少覆盖 `(inbound_protocol, request_contract, capability, logical_model, provider, binding, tier/key policy)`,每个 active route、每个 binding、每个 translation precondition 都要有 allow/reject case。diff 签字必须精确到 case/provider/binding/reason,不能只看总量。

### 16.4 Phase D:生产 protocol-bindings-only 数据 cutover

推荐 runbook:

```text
1. freeze provider/channel 管理入口与 publisher sync job
2. 备份 gw:providers / gw:routes / gw:keypool* / platform config
3. 部署已兼容 protocol-bindings-only 的 publisher / gateway / admin sync
4. 写入 snapshot_new_bindings_only.json 到 staging epoch keys(gw:next:* 或等价机制)
5. validator 全量校验通过后原子切换 active_snapshot_epoch
6. gateway 打开 protocol-bindings-only strict/readiness gate
7. 运行 smoke / E2E / 关键客户 canary
8. 观察 reject、provider load error、translation error、key unavailable 指标,达到 abort 阈值立即恢复 last-good snapshot
9. 解冻配置入口与 sync job
```

生产 cutover 后,`gw:providers` 中不应再出现 `api_types` / `api_type` 作为 routing 输入。若为了短期回滚保留字段,也必须由 gateway loader 忽略并告警,不能参与 planner。

Strict/readiness gate 行为:

- provider v2 校验失败:整批 snapshot reject。
- 任一 active route provider binding miss:整批 snapshot reject,除非 route/provider 显式 disabled。
- 任一 active route provider 无可用 key:按发布策略决定 reject snapshot 或标记 provider unavailable,但必须在 manifest 中列出。
- loader reject 时继续服务 last-good snapshot。
- readiness 只基于当前 active snapshot 的 strict validation 结果。

### 16.5 Phase E:删除 legacy 代码与契约

稳定窗口结束并满足以下 gate 后删除:

- 生产 protocol-bindings-only 运行满约定天数或请求量。
- `gateway_binding_legacy_fallback_total` 连续为 0。
- `schema_violation_api_types_total` 连续为 0。
- Redis active snapshot 无 v1 provider payload。
- emergency rollback TTL 到期并确认不再需要旧镜像。
- admindebug / tests / fixtures / docs 中所有 api_types runtime 能力清理完。

删除范围:

- gateway runtime legacy promote 与 `ApiTypes[0]` fallback。`configsync.ProviderInfo.UnmarshalJSON` 的 legacy `api_type/api_types` promote 只能在 Phase E 删除;删除前必须确认 active snapshot 与 rollback snapshot 都不再依赖 v1 payload。
- publisher `api_type/api_types` input compat shim。
- codesphere-admin/control-server 的 `auth_type/api_types` provider 发布字段。
- 旧 fixture 和 legacy-only tests。

保留:

- protocol-bindings-only golden fixtures。
- offline compiler 的审计能力(只用于历史数据迁移/排障,不进入请求期)。
- emergency rollback 文档和旧 snapshot 格式说明,限定保留期。

### 16.6 回滚策略

必须提前验证数据/镜像/schema 的兼容矩阵:

| 组合 | 是否允许 | 说明 |
|---|---|---|
| new gateway + old v1 snapshot | 允许 | 仅在 `legacy_compat` / rollback 模式 |
| old gateway + new v2 snapshot | 禁止 | cutover 前必须确认 old gateway 不会读取 v2 active epoch |
| new publisher strict + old admin sync | 禁止 | strict 会拒绝旧 `api_types` 输入 |
| new gateway strict + mixed v1/v2 provider | 禁止 | strict gate 必须整批 reject |

推荐回滚顺序:

```text
1. freeze publisher/admin sync
2. set gateway legacy_compat 或 rollback gateway image
3. restore snapshot_old_legacy.json / switch active_snapshot_epoch to old
4. rollback publisher/admin sync if needed
5. readiness + smoke pass
6. resume sync
```

若保留 emergency flag,只能短窗口使用:

```text
GATEWAY_PROVIDER_SCHEMA_MODE=legacy_compat
```

该 flag 不能成为长期双轨运行方案。要求:

- 只能启动时读取,不支持热切。
- 必须有过期日期 / build-time warning。
- 开启时 readiness/metrics 明确标红。
- 开启时所有 legacy planner 使用都要审计。
- Phase E 后删除该 flag。

## 17. 测试矩阵

### 17.1 单元测试

- InboundRegistry:每条 inbound route 写入正确 `protocol/capability/request_contract`。
- ProtocolRegistry:每个 `(protocol, capability, variant)` 生成正确 method/path/query/header。
- BindingResolver:0/1/N 命中、priority overlap、default_binding、ambiguous config、per-binding reject accumulation、policy allow/deny/default 校验。
- Offline compiler:每个 legacy `api_type` 生成 expected bindings-only provider fixture。
- TranslationMatrix:显式命中、same-family compatible、same-family incompatible、跨 family miss、`CanTranslate` request_features precondition。
- AuthSchemes:bearer/x-api-key/azure-key/google-key/jwt-or-bearer。
- OutboundRequestBuilder:path template/query/header/auth 合成。

### 17.2 E2E

- OpenAI inbound -> OpenAI provider native。
- OpenAI inbound -> Zhipu provider,有 `openai-compat-to-glm` binding -> 成功。
- OpenAI inbound -> Zhipu provider,无 compat binding -> `binding_not_available`。
- Zhipu coding inbound -> Zhipu provider -> `/api/coding/paas/v4/chat/completions`。
- Anthropic inbound -> Anthropic provider native。
- OpenAI inbound -> Anthropic provider,有显式 binding + translation -> 成功。
- Responses inbound with stateful fields -> only compatible binding -> attempt 构建期过滤,最终 `responses_native_required`,且 fake upstream outbound count = 0。
- Responses inbound without stateful fields -> 显式 `responses-compatible-*` binding -> compatible synthesis succeeds。
- Azure OpenAI chat/embed -> deployment path + api-version + api-key 正确。
- Gemini non-stream/stream -> generateContent/streamGenerateContent 正确。
- Embedding -> Zhipu/OpenAI/Doubao/Azure path 正确。
- Anthropic count_tokens -> non-Anthropic/GLM outbound -> `binding_not_available` 或 `capability_not_supported`,fake upstream outbound count = 0,不得出网关后等上游 404。
- Policy overlay deny outbound protocol / binding tag / default_binding policy filter -> 不可绕过。
- BYOK/key scope mismatch -> `key_scope_mismatch`,不得选到其它 tenant/platform key。
- Channel compiler golden fixture -> codesphere-admin Channel 编译出的 ProviderInfo/KeyPoolEntry/ModelRoute 经 publisher/gateway validator 全部通过。
- Publisher strict DTO -> legacy `api_type/api_types` presence 400;Redis payload 不含 `api_types` key。

### 17.3 cutover 前观测指标

以下指标只服务兼容代码阶段的影子计算、差异定位和 cutover 门禁。生产 cutover 后,`api_types[]` 不再参与 planner,legacy fallback 指标应归零并在 Phase E 删除或改为配置违规告警。

- `gateway_binding_legacy_fallback_total{provider,inbound_protocol,endpoint_api_type,fallback_to}`
- `gateway_binding_resolution_diff_total{provider,old_api_type,new_binding,reason}`
- `gateway_binding_strict_reject_total{provider,inbound_protocol,capability,reason}`
- `gateway_translation_unsupported_total{from,to,capability,request_contract}`
- `gateway_ambiguous_binding_total{provider,inbound_protocol,capability}`

## 18. 验收标准

- [ ] `internal/routing/planner.go:108-110` 陈旧注释已立即删除或改正,不等 legacy cleanup。
- [ ] 当前状态文档已说明:`ApiTypes[0]` 只是切换前兼容行为;protocol-bindings-only cutover 后不再承担任何 runtime fallback 语义。
- [ ] `rc.Capability` 与 `rc.RequestContract` 已接入所有当前 decoder。
- [ ] ProtocolRegistry 覆盖当前所有 outbound adapter 的 method/path/query/header/variant。
- [ ] ProviderInfo runtime contract 已切为 `protocol_bindings[]` 必填;`api_types[]` 不再作为 planner 输入。
- [ ] 离线 compiler 能把当前全量 legacy provider snapshot 编译成 protocol-bindings-only snapshot,并输出不可编译清单。
- [ ] BindingResolver 在 compare 模式下与旧行为差异可观测,且 cutover 前差异归零或逐项签字。
- [ ] `GATEWAY_PROVIDER_SCHEMA_MODE=bindings_only` 在 staging 连续 7 天无非预期 reject。
- [ ] 所有 E2E 矩阵通过。
- [ ] 错误体能列出 looked_up 与 available_bindings/available_translations。

## 19. 后续工作

- E4 routing policy DSL: `ProviderStrategy` 字符串升级成结构化规则。
- ModelCatalog/RouteConfig 合表。
- request / key / model / runtime-class overlay 作为一等公民进路由。
- audio/image/moderation 等新 capability:沿用 InboundRegistry + ProtocolRegistry + BindingResolver 模式。
- OpenAIFamilyAdapter 合并:等 URL/Auth/header/query 全部数据化后再做,避免一次性大重构。

## 20. Capability 归属与正交校验

capability 不属于单一实体,而是横跨四层、把 model x provider x protocol join 起来的 key。四层语义各不相同:

| 层 | 持有者 | 语义 | 基数 |
|---|---|---|---|
| 模型语义层 | `ModelCatalog.Capabilities`(已存在:chat/vision/embeddings/reasoning) | 模型本身**能做什么** | 一对多 |
| 协议 wire 层 | `ProtocolRegistry.protocols[p].capabilities` | 协议**怎么在 wire 上表达**该能力(method/path) | 一对多 |
| 接口请求层 | `InboundRegistry` route | **这一个请求**要做什么 | **一对一**(每个 endpoint 钉死一个) |
| provider 服务层 | `binding.accepts[].capabilities` | provider 这条 binding **接受哪些能力** | 一对多 |

model / protocol / provider 三层都是一对多;只有单个请求/接口是一对一。

### 20.1 请求时四方校验

capability=C 的请求合法,当且仅当四个条件全满足:

```
1. C in model.Capabilities            (模型能做)       -> ModelCatalog / RoutePolicy.RequiredCapabilities
2. C in binding.accepts.capabilities  (provider 接受)  -> BindingResolver
3. C in outbound_protocol.capabilities (上游协议能表达) -> ProtocolRegistry.supports
4. C 来自 interface                    (请求声明)       -> InboundRegistry 钉死
```

各失败对应独立错误码:

- `C not in model.Capabilities` -> `model_capability_mismatch`(RoutePolicy filter,在 E4 候选过滤阶段)
- `C not in binding.accepts` -> `binding_not_available`(E5)
- `C not in outbound_protocol.capabilities` -> `capability_not_supported`(E8)

### 20.2 为什么 capability 必须独立正交字段

`rc.Capability` 要同时跟模型、provider、协议三个维度做 join 校验。若把它揉进 `EndpointApiType`(协议族标识),join 不动 —— 这正是第 5 节把 capability 提为一等公民字段的根因。事件分析同理:capability 作为独立维度才能跨 provider/protocol 切片(例:统计 embed 流量在各 provider 的占比)。

### 20.3 与 RoutePolicy 的关系

模型语义层校验(条件 1)落在现有 `RoutePolicy.RequiredCapabilities` filter,**本设计不改动它**。binding 设计只负责条件 2/3。条件 1 与 2/3 正交:模型支持 embed 不代表被选中的 provider binding 接受 embed,也不代表上游协议有 embed verb —— 三者必须同时满足,缺一即拒,且错误码区分清楚在哪一层断的。

## 21. Gateway 与 Publisher 的 protocol-bindings-only 数据契约

publisher 是 gateway runtime config 的数据源。一次性切干净时,provider 协议契约必须以 `protocol_bindings[]` 为唯一 runtime routing 输入;`api_types[]` 只允许存在于 cutover 前的离线 compiler/audit 输入,不再写入生产 `gw:providers` 作为 planner 输入。

边界:

- gateway 保留最终 validation 权威。
- publisher 做结构校验,不做 gateway protocol enum 锁死。
- codesphere-admin/control-server 或独立 `admin-sync` 负责把业务侧 channel/provider 配置编译成 protocol-bindings-only ProviderInfo。publisher 只接收已编译 ProviderInfo,不在发布主链路里临时做 Channel -> Provider 编译。

### 21.1 Gateway 期望输入(protocol-bindings-only)

| 输入字段 | 要求 | 说明 |
|---|---|---|
| `ProviderInfo.protocol_bindings[]` | 必填,非空 | 显式 provider binding;字段语义以第 7 节为准 |
| `ProviderInfo.api_types[]` | 不作为 runtime 输入 | cutover 后不写入 `gw:providers`;若短期保留也必须被 gateway 忽略并告警 |
| `ProviderInfo.base_url` | 必填 | URL join 的根;不承载协议 path 语义 |
| `ProviderInfo.key_strategy` | 保持现状 | key 选择仍归 KeyPool/KeyStrategy,不归 binding |
| route 的 `upstream_model` / `api_version` | 保持现状 | 作为 ProtocolRegistry path/query 模板变量来源 |

### 21.2 Publisher 当前代码现状

当前 publisher 发布 provider 的主链路是:

```text
PUT /admin/api/v1/providers/{provider_id}
  -> internal/api/admin_handlers.go HandleAdminPutProvider
  -> internal/api/requests.go ProviderInfoRequest.ToProviderInfo()
  -> internal/publisher/publisher.go PublishProvider interface
  -> internal/publisher/impl.go Impl.PublishProvider()
  -> validateProviderInfo()
  -> json.Marshal(types.ProviderInfo)
  -> outbox HSET gw:providers field={provider_id}
  -> PUBLISH gw:config:update provider_update
```

结合 `/mnt/d/github/tokenplatform-publisher` 当前代码,影响点如下:

| publisher 文件 | 当前行为 | bindings-only 影响 |
|---|---|---|
| `internal/types/dataplane.go` `ProviderInfo` | 只有 `ApiTypes []string json:"api_types"`,没有 `ProtocolBindings` | 必须新增 `ProtocolBindings`,最终删除 `ApiTypes` |
| `internal/api/requests.go` `ProviderInfoRequest` | 接收 `api_type` legacy 和 `api_types[]`;`ToProviderInfo()` 只复制 `ApiTypes/...` | 必须接收并复制 `protocol_bindings[]`;Phase E 删除 legacy input 或明确 400 |
| `internal/api/middleware.go` `decodeJSON` | 未开启 `DisallowUnknownFields` | 旧字段删除时要在 DTO 显式捕获,避免静默忽略 |
| `internal/publisher/provider_validate.go` | 强制 `api_types` 非空 | 必须改为 `protocol_bindings[]` 必填 + binding 结构校验 |
| `internal/publisher/impl.go` `PublishProvider` | validate 后 marshal + HSET `gw:providers` | 主链路无需重做,struct 有字段即可透传 |
| `internal/publisher/redis_keys.go` | `KeyProviders = "gw:providers"` | 不新增 Redis key |
| `internal/api/*test.go` / `internal/publisher/*test.go` | 固化 api_types 兼容语义 | 新增 protocol-bindings-only 测试,cutover 后删除 legacy-only 测试 |

### 21.3 ProviderInfo v2 与 Publisher schema mode

`protocol_bindings[]` 替代 `api_types[]` 是破坏性 wire schema 变化,必须升级 ProviderInfo schema:

- gateway `ProviderInfoSchemaVersion = 2`。
- publisher `CurrentProviderInfoSchemaVersion = 2`。
- v2 payload 必须 `protocol_bindings[]` 非空。
- v1 provider 只允许离线 compiler/audit 或 rollback 模式读取。
- cutover gate 必须全量扫描 Redis active snapshot,确认所有 active provider 都是 v2。

Publisher 必须有显式 schema mode:

| mode | 行为 |
|---|---|
| `legacy_accept` | 仅 cutover 前/回滚使用,接受 legacy `api_type/api_types` |
| `dual_accept_shadow` | 接收旧字段和 `protocol_bindings[]`,用于兼容代码阶段和 shadow compare |
| `protocol_bindings_only_strict` | `protocol_bindings[]` 必填;`api_type/api_types` presence 直接 400 |

注意:strict 阶段不能靠删除 DTO 字段实现 400。当前 publisher `decodeJSON` 未开启 `DisallowUnknownFields`;如果简单删字段,旧字段会被静默忽略。DTO 应保留 legacy field presence detector(例如 `json.RawMessage` 或等价机制),只用于返回明确错误。

Redis payload 要求:

- strict cutover 后 active `gw:providers` payload 不得出现 `api_types` key,包括 `api_types:null`。
- 如果 Go struct 为兼容短期保留 `ApiTypes`,必须使用 `omitempty` 或 v2 专用 struct 保证 payload key 不存在。
- `compat_api_type` 只服务 compare/回滚/旧 `ResolvedApiType` 短窗口;Phase E 后 gateway 不读取,或删除该字段。

### 21.4 Publisher 必改项

| 影响面 | publisher 具体改动 | 质量要求 |
|---|---|---|
| wire struct | `ProviderInfo` 增加 `ProtocolBindings []ProtocolBinding`, `DefaultProtocolBinding`;`ProtocolBinding` 增加 `compat_api_type` 透传字段 | JSON tag 与 gateway 完全一致 |
| admin DTO | `ProviderInfoRequest` 接收 `protocol_bindings[]`;cutover 后 `api_type/api_types` 出现返回明确错误 | 不允许旧字段静默丢失 |
| validation | 校验 protocol_bindings 非空、binding name 唯一、accepts 非空、protocol/capability/outbound_protocol 非空、default_binding 指向存在 binding | 不校验 gateway enum,避免锁步发版 |
| Redis payload | 继续写 `gw:providers` Hash value JSON | cutover 后 payload 不包含 runtime `api_types` |
| docs/tests | API 文档、request tests、boundary tests、provider validate tests、cross-repo fixture | publisher/gateway 使用同一 provider JSON fixture |
| calling systems | codesphere-admin/control-server 或独立 admin-sync 生成 protocol-bindings-only provider body | 不再发送 `auth_type/api_types` 作为 provider routing 字段 |

ProtocolBinding 最小字段集:

```json
{
  "name": "openai-compat-to-glm",
  "priority": 100,
  "accepts": [
    {
      "protocol": "openai",
      "capabilities": ["chat", "embed"],
      "request_contract": "chat_completions",
      "models": ["optional-logical-model"]
    }
  ],
  "outbound_protocol": "glm",
  "path_prefix": "/api/paas/v4",
  "auth_scheme": "jwt-or-bearer",
  "compat_api_type": "glm"
}
```

字段口径:

- `accepts[].models` 为空表示适用于该 provider 下所有 logical model;非空表示 per-(provider x model) 精确 binding。
- `compat_api_type` 只服务 cutover 前后短窗口的 compare/回滚/旧 `ResolvedApiType` 兜底,最终热路径不依赖它。
- `auth_scheme` 可为空时由 gateway 默认表补齐;publisher 只校验字符串形状。

### 21.4.1 代码绑定字段与配置复杂度边界

`protocol_bindings[]` 拆细后可以表达 `openai -> glm`、`glm -> glm`、`glm -> openai` 等组合,但灵活性来自 gateway 代码里的 decoder / adapter / translator registry。配置层不能把这些字段当自由字符串填写;否则代码无法定位到对应实现,最终表现为 binding miss、adapter not found、translator unsupported、URL 404,排障成本会很高。

因此这些字段必须分成两类:

- **代码绑定字段**:值必须来自 gateway 已注册枚举 / registry key / translation matrix。publisher strict/dry-run 可以先做形状校验,但 gateway validator 必须做最终权威校验。
- **业务配置字段**:值可由业务配置决定,但仍需引用完整性校验,不能让代码解析其命名语义。

建议 codesphere-admin/control-server 或 `admin-sync` 不让配置人员直接手写底层字符串,而是通过高层选择项生成:

```text
入口协议:OpenAI Chat Completions / GLM Native / Anthropic Messages
上游协议:Zhipu GLM / OpenAI / Anthropic
能力:chat / embeddings / rerank / count_tokens
接口族:普通 chat / coding / embeddings / images
```

然后 compiler 生成 `protocol_bindings[]`,publisher 做结构校验,gateway 做 registry/matrix 校验。

代码绑定字段清单:

| 字段 | 示例值 | 代码如何识别 | 配置要求 |
|---|---|---|---|
| `accepts[].protocol` | `openai`,`anthropic`,`gemini`,`glm` | 必须匹配 ingress decoder 产出的 inbound protocol;当前 `internal/ingress/decoder_registry.go` 已有 `InboundDecoder.InboundProtocol()` 雏形 | 受控枚举,不能自由填 |
| `accepts[].capabilities[]` | `chat`,`embed`,`rerank`,`count_tokens`,`image` | 匹配请求能力,并决定 outbound adapter 能力集合 | 受控枚举,统一命名,不要混用 `embed`/`embedding`/`embeddings` |
| `accepts[].request_contract` | `chat_completions`,`responses`,`anthropic_messages`,`gemini_generate`,`embeddings`,`rerank`,`count_tokens` | 区分同一 protocol/capability 下的 API 语义;例如 OpenAI Chat Completions 与 Responses 都可能是 `protocol=openai, capability=chat`,但 contract 不同 | gateway-owned enum;decoder 必须产出,admin 只能引用 |
| `outbound_protocol` | `openai`,`openai_responses`,`anthropic`,`gemini`,`glm`,`glm_coding` | 查 outbound protocol/adapter registry;当前 `internal/upstream/protocol/registry.go` 已有 provider capability -> protocol adapter 的雏形 | 受控枚举,必须有对应 adapter |
| `auth_scheme` | `bearer`,`x-api-key`,`anthropic-x-api-key`,`google-api-key`,`azure-api-key` | 决定上游鉴权 header/query 的构造方式 | 受控枚举;为空时只能由 gateway 默认表补齐 |
| `translator` / `translation_mode` | `passthrough`,`standard_chat`,`responses_to_chat`,`anthropic_to_standard_chat`,`glm_to_standard_chat` | 查 translator / translation matrix,决定 body/stream/tool/usage 如何转换 | 受控枚举;优先由 compiler 生成,不要人工自由填 |
| `bridge` | 空,`anthropic_to_openai_chat`,`responses_to_chat` | 当前 prod explicit bridge whitelist | 跨协议非同 wire 绑定必须声明;未注册组合作为负例 |
| `vendor_patches[]` | `drop_builtin_tools`,`strip_unsupported_response_fields`,`anthropic_cache_control` | 查 vendor patch registry,处理厂商差异或降级策略 | 受控枚举;只允许已实现 patch |
| `compat_api_type` | `glm`,`glm_coding`,`openai_responses` | 迁移期兼容旧 `ResolvedApiType` / `ResolveAPITypeSpec`;填错会复活 silent fallback 风险 | 受控枚举;Phase E 后删除或不进热路径 |
| `key_strategy` | `priority`,`weighted`,`round_robin` | key selector 策略 | 受控枚举 |
| `status` | `active`,`disabled` | provider 启停判断 | 受控枚举 |
| `schema_version` | `2` | loader/validator 判断 payload 版本 | 固定版本号 |

业务配置/引用字段清单:

| 字段 | 示例值 | 约束 |
|---|---|---|
| `name` | `openai-chat-to-glm` | provider 内唯一、稳定;代码不得解析名字里的 `openai`/`glm` 作为语义;只用于 trace、metrics、`default_protocol_binding`、`preferred_bindings[]` 引用 |
| `default_protocol_binding` / `preferred_bindings[]` | `openai-chat-to-glm` | 必须引用当前 provider 中已存在的 binding name |
| `provider_id` / `id` | `zhipu-prod` | 必须与 route、keypool、provider override 中引用一致 |
| `accepts[].models` | `glm-4`,`glm-4-coding` | 可为空;非空时必须能与 catalog/route 的 logical model 对齐 |
| `upstream_model` | `glm-4-plus` | 由 model catalog/route 管理,不是 protocol binding 自由推断 |
| `base_url` | `https://open.bigmodel.cn` | 必须保持裸 provider base;不要把 `path_prefix` 折叠进 base_url,否则会改变 CB scope key |
| `path_prefix` | `/api/paas/v4` | 半受控配置,最好由 provider profile/admin 模板生成;需做 slash/overlap 归一化测试 |
| `path_template` | `/chat/completions` | 半受控配置,应来自 request_contract/outbound_protocol 的模板表,不要人工拼错 |
| `priority` | `100` | 排序用数字,不承载协议语义 |

配置错误的典型表现:

| 错配字段 | 典型结果 |
|---|---|
| `accepts[].protocol` 错 | decoder 产出的 inbound protocol 与 binding 不匹配,provider 被 `binding_not_available` 剔除 |
| `request_contract` 错 | 同协议 endpoint 命中失败,例如 `/v1/responses` 被误当 chat 或直接 binding miss |
| `capabilities[]` 错 | embedding/rerank/count_tokens 请求可能打不到对应接口 |
| `outbound_protocol` 错 | 找不到 adapter 或 validator 报 `protocol_not_implemented` |
| `auth_scheme` 错 | 上游鉴权 header/query 错误,表现为 401/403 |
| `translator` 错 | body/stream/tool/usage 转换失败或字段丢失 |
| `path_prefix` / `path_template` 错 | 上游 404;若错误折叠进 `base_url`,还会造成 CB scope key churn |
| `compat_api_type` 错 | 迁移期 `ResolveAPITypeSpec` miss,可能触发旧 fallback 风险 |
| `name` / `preferred_bindings[]` 引用错 | default/preferred binding 无法解析,排序或强制选择失效 |

落地要求:

- gateway 应导出/生成这些受控枚举与 translation matrix 的测试 fixture,供 admin/publisher 复用。
- publisher `dual_accept_shadow` 阶段可以只做形状校验 + dry-run warning;`protocol_bindings_only_strict` 阶段必须拒绝明显未知字段或至少阻断写入 active snapshot。
- gateway loader/snapshot validator 是最终权威:任何 active provider 的 code-bound 字段未命中 registry/matrix,整批 snapshot reject 或 provider disabled,不能请求期 silent fallback。
- admindebug / DecisionTrace 必须显示 `binding_name`、`inbound_protocol`、`request_contract`、`capability`、`outbound_protocol`、`translator`、`binding_reject_reason`,让配置错时能直接定位到具体字段。

### 21.5 Publisher 接口影响范围

本设计不要求改动 publisher 的所有数据面接口。必须改的是 provider 协议路由契约;key/balance/security 等快变或独立域接口不应被本次重构牵连。

| publisher 接口/方法 | 是否需要改 | 原因 |
|---|---:|---|
| `PublishProvider` / provider create/update HTTP | 必改 | provider routing 输入从 `api_type/api_types` 改为 `protocol_bindings[]` |
| Provider bulk replace / snapshot apply | 建议新增或增强 | protocol-bindings-only cutover 需要全量校验 + 一次性写入/回滚 |
| Provider validate / dry-run | 建议新增 | admin/control 在写入前校验 v2 payload,cutover 前做全量 audit |
| Provider schema mode 配置 | 必改 | 需要 `legacy_accept` / `dual_accept_shadow` / `protocol_bindings_only_strict` 显式模式 |
| `PublishModelCatalog` | 一般不改 | model catalog 不承载 provider protocol binding |
| `PublishModelRoute` | 可能间接受影响 | 若 route 仍携带 `auth_type/api_type` 等 provider routing 字段,应清理或停止生成 |
| `PublishKeyPool` / `PublishKeyPoolEntry` | 不改 | keypool 仍按 provider_id/key 管理,不承载协议 binding |
| `PublishKey` / `PublishKeyBulk` | 不改 | key metadata/scope/quota 与 provider protocol binding 无关 |
| `SetKeyBalance` / `SetKeyBalanceBulk` / `DeleteKeyBalance` | 不改 | balance 是快变独立数据,不属于 provider 协议路由契约 |
| `PublishRevokedKeys` / `PublishBlockedIPs` | 不改 | security domain 独立 |
| `PublishPlatformConfig` | 不改 | platform config 不直接承载 binding |
| `PublishProviderOverride` | 一般不改 | 除非 override 里新增 provider/binding/protocol policy |

### 21.6 Provider API 目标形态

Provider 创建/更新接口必须从接收 `api_type/api_types` 转为接收 `protocol_bindings[]`。签名可以保持 `PublishProvider(ctx, providerID, info)`,但 DTO、validation 和 Redis payload 语义必须变。

当前 legacy 请求示例:

```json
{
  "id": "zhipu-prod",
  "name": "Zhipu",
  "base_url": "https://open.bigmodel.cn",
  "api_types": ["glm", "glm_coding"],
  "status": "active"
}
```

目标 v2 请求示例:

```json
{
  "schema_version": 2,
  "id": "zhipu-prod",
  "name": "Zhipu",
  "base_url": "https://open.bigmodel.cn",
  "status": "active",
  "key_strategy": "priority",
  "protocol_bindings": [
    {
      "name": "openai-chat-to-glm",
      "priority": 100,
      "accepts": [
        {
          "protocol": "openai",
          "capabilities": ["chat"],
          "request_contract": "chat_completions"
        }
      ],
      "outbound_protocol": "glm",
      "path_prefix": "/api/paas/v4",
      "auth_scheme": "bearer",
      "compat_api_type": "glm"
    },
    {
      "name": "openai-chat-to-glm-coding",
      "priority": 90,
      "accepts": [
        {
          "protocol": "openai",
          "capabilities": ["chat"],
          "request_contract": "chat_completions"
        }
      ],
      "outbound_protocol": "glm_coding",
      "path_prefix": "/api/coding/paas/v4",
      "auth_scheme": "bearer",
      "compat_api_type": "glm_coding"
    }
  ]
}
```

`ProviderInfoRequest` 目标结构建议:

```go
type ProviderInfoRequest struct {
    ID               string            `json:"id"`
    Code             string            `json:"code,omitempty"`
    Name             string            `json:"name"`
    BaseURL          string            `json:"base_url"`
    Status           string            `json:"status"`
    KeyStrategy      string            `json:"key_strategy,omitempty"`
    ProtocolBindings []ProtocolBinding `json:"protocol_bindings,omitempty"`

    // legacy presence detector, strict 模式下用于明确返回 400。
    LegacyAPIType  *json.RawMessage `json:"api_type,omitempty"`
    LegacyAPITypes *json.RawMessage `json:"api_types,omitempty"`
}
```

`ToProviderInfo()` 在 v2 主路径只复制 `ProtocolBindings`。dual 模式可继续解析 legacy 字段用于 shadow/dry-run,但 strict runtime 不得把 legacy 字段转换成 routing 输入。

### 21.7 Provider snapshot / validate 接口建议

单 provider upsert 难以保证 protocol-bindings-only cutover 的全量一致性。publisher 应提供以下能力之一:

```go
func ValidateProviderSnapshot(ctx context.Context, providers []types.ProviderInfo) error
func PublishProviderSnapshot(ctx context.Context, providers []types.ProviderInfo) (types.BatchID, error)
```

或 HTTP/CLI 等价能力:

```text
POST /admin/providers:validate
PUT  /admin/providers:snapshot
POST /admin/providers:bulk_replace
```

要求:

- validate 支持 dry-run,不写 Redis,返回 provider_id / field / reason。
- bulk publish 必须全量校验通过后才写,不允许部分成功。
- 写入仍走 outbox/revision/PubSub 审计链路,不能绕过 publisher 既有可靠发布机制。
- 写入后推进 topology revision,并发布 provider bulk/full reload 事件。
- 推荐与 snapshot_epoch/active pointer 协同,避免 old gateway 读到 v2 active snapshot。

validate 错误示例:

```json
{
  "ok": false,
  "errors": [
    {
      "provider_id": "zhipu-prod",
      "field": "protocol_bindings[1].compat_api_type",
      "reason": "unknown_compat_api_type"
    }
  ]
}
```

### 21.8 Publisher schema mode 的 API 行为

| mode | 接收 legacy `api_type/api_types` | 接收 `protocol_bindings[]` | Redis 写入 | 用途 |
|---|---:|---:|---|---|
| `legacy_accept` | 是 | 可选/忽略 | legacy v1 payload | 回滚或旧 admin 未升级阶段 |
| `dual_accept_shadow` | 是 | 是 | 可保持 legacy;对 v2 做 dry-run/compare | Phase A/B 兼容代码阶段 |
| `protocol_bindings_only_strict` | 否,出现即 400 | 必填 | v2 payload,不得包含 `api_types` key | Phase D/E |

strict 阶段错误响应建议:

```json
{
  "error": {
    "code": "legacy_provider_schema_not_allowed",
    "message": "provider.api_type/api_types is not accepted in protocol_bindings_only_strict mode; use protocol_bindings"
  }
}
```

注意:不能靠删除 DTO 字段实现 strict,因为当前 JSON decode 默认会忽略未知字段。必须保留 legacy field presence detector,只用于返回明确错误。

### 21.9 Redis payload 前后对比

legacy payload:

```json
{
  "id": "zhipu-prod",
  "api_types": ["glm", "glm_coding"],
  "name": "Zhipu",
  "base_url": "https://open.bigmodel.cn",
  "status": "active"
}
```

v2 payload:

```json
{
  "schema_version": 2,
  "id": "zhipu-prod",
  "name": "Zhipu",
  "base_url": "https://open.bigmodel.cn",
  "status": "active",
  "key_strategy": "priority",
  "protocol_bindings": [
    {
      "name": "openai-chat-to-glm",
      "priority": 100,
      "accepts": [
        {
          "protocol": "openai",
          "capabilities": ["chat"],
          "request_contract": "chat_completions"
        }
      ],
      "outbound_protocol": "glm",
      "path_prefix": "/api/paas/v4",
      "auth_scheme": "bearer",
      "compat_api_type": "glm"
    }
  ]
}
```

strict payload 约束:

- 不得包含 `api_type`。
- 不得包含 `api_types`。
- 不得包含 `api_types:null`。
- 如果 Go struct 仍短期保留 `ApiTypes`,必须 `omitempty`,或使用 v2 专用 marshal struct。

### 21.10 兼容矩阵

| Gateway | Publisher | Admin/control | Redis payload | 是否允许 |
|---|---|---|---|---|
| old | old | old | `api_types` | 允许,当前态 |
| new dual-read | old | old | `api_types` | 允许,Phase A |
| new dual-read | new dual | old | `api_types` + dry-run | 允许,Phase A/B |
| new dual-read | new dual | new | `protocol_bindings` shadow | 允许,Phase B/C |
| old | new strict | new | protocol-bindings-only | 禁止 |
| new strict | old | old | `api_types` | 禁止 |
| new strict | new strict | new | protocol-bindings-only | 允许,Phase D |
| new strict | new strict | old | legacy input | 禁止,publisher 400 |

### 21.11 Publisher 侧质量门禁

- `ProviderInfoRequest` 支持 `protocol_bindings[]`。
- strict 模式下 `api_type/api_types` presence 明确返回 400。
- Redis v2 payload 不包含 `api_type/api_types` key。
- `provider_validate` 覆盖 binding name 唯一性。
- `provider_validate` 覆盖 `accepts` 非空。
- `provider_validate` 覆盖 `outbound_protocol` 非空。
- `provider_validate` 覆盖 `default_binding` 指向存在。
- gateway/publisher 使用同一 ProviderInfo v2 JSON fixture。
- bulk snapshot dry-run 可跑全量 provider。
- rollback 到 `legacy_accept` 可用。

### 21.12 Cutover 协作门禁

- **全量配置冻结**:切换窗口冻结 provider/channel 配置入口和 publisher sync job。
- **protocol-bindings-only snapshot**:写入前必须通过离线 compiler + gateway validator;推荐 publisher 提供 `ApplyProviderSnapshot` / bulk replace API 或 validator CLI,避免绕过 audit/outbox/revision。
- **无 runtime api_types**:`gw:providers` 生产 snapshot 不再依赖 `api_types[]`;全量验证 payload 不包含 `api_types` key。
- **shadow compare**:兼容代码阶段的 old/new decision diff 归零或逐项签字。
- **E2E 必跑**:OpenAI native、Zhipu compat、Anthropic compat、Responses native/compatible、count_tokens、embed/rerank、Gemini api_version。
- **回滚验证**:旧 snapshot + 旧镜像/兼容模式回滚流程必须在 staging 用真实 v1/v2 payload 跑通。
- **发布门禁**:publisher 可以提前拒绝形状错误;gateway 仍保留最终 validation/readiness gate。

## 22. 与 RuntimeSnapshot 设计的协同

本设计与 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md` 的慢变热读配置 snapshot 直接相关。

协同原则:

- `BindingResolver` 应尽量是 stateless 函数,输入为 `RuntimeProvider` / provider snapshot、`InboundProtocol`、`Capability`、`RequestContract`、`LogicalModel`、`RequestFeatures`、已合并 `PolicyOverlay`,输出 `ResolvedBinding + ProtocolSpec + TranslatorSpec`。
- provider 的 raw `protocol_bindings[]` 应在 snapshot 构建期变成 effective bindings;legacy `api_types[] -> protocol_bindings[]` 只发生在 cutover 前的离线 compiler,不得在生产请求期 promote。
- `RuntimeProvider` 应持有预解析的 `ApiTypeSpecs` / `Bindings` / validation result,planner 请求期只做 map/slice lookup,不再调用 providerprofile builder 链。
- provider_update Pub/Sub -> topology commit -> provider snapshot atomic swap 时,BindingResolver 看到的 binding 配置也随 snapshot 一起切换。
- 请求级 RuntimeSnapshot 落地后,单个请求内的 provider binding、protocol metadata、keypool strategy 应来自同一慢变 snapshot,避免 “new provider binding + old keypool/platform” 的组合。

推荐代码形态:

```go
type BindingResolver struct {
    protocols *ProtocolRegistry
}

func (r *BindingResolver) Resolve(
    provider RuntimeProvider,
    inboundProtocol string,
    capability string,
    requestContract string,
    logicalModel string,
    requestFeatures RequestFeatures,
    overlay *CompiledRouteIntent,
) (ResolvedAttemptBinding, error)
```

这样 `BindingResolver` 不自己持有 `atomic.Pointer`,而由 planner 在请求开始时拿到 snapshot 后传入 `RuntimeProvider`。在请求级 RuntimeSnapshot 尚未落地前,可以先复用当前 planner 的 provider snapshot。

## 23. 质量保证与风险控制方案

本节是本设计的实施质量门禁。目标不是一次性把所有设计落到主链路,而是先把当前行为钉住、可观测化、可对比化、可回滚化,再逐步切换语义。

### 23.0 范围收敛与反过度设计门禁

本设计的风险不在于“显式 binding”本身,而在于把目标态一次性实施成万能协议路由器。每个 phase 必须先回答:这个能力是否服务当前企业级 token 转发平台的真实生产路径,还是只是未来可表达能力。

首轮必须优先交付的最小闭环:

1. `ProviderInfo.protocol_bindings[]` reader / validator / shadow resolver。
2. publisher `protocol_bindings[]` DTO、wire struct、provider validator dry-run。
3. admin/control 或 `admin-sync` 生成当前真实 provider 的基础 binding。
4. `api_types[]` runtime fallback 指标化,并能解释每次 fallback/miss。
5. RequestEvent / log / admindebug 暴露 `binding_name`、`inbound_protocol`、`request_contract`、`capability`、`outbound_protocol`、`binding_reject_reason`。
6. URL/Auth 的数据化先覆盖当前有真实痛点的 adapter,不一次性迁移全部 adapter。
7. `AttemptPlan.BaseURL` 与 `path_prefix` 分离,确保 CB scope key 不因 URL 拼装重构而静默 churn。

第一阶段建议支持的组合:

| 组合 | 首轮是否支持 | 说明 |
|---|---:|---|
| `openai/chat_completions -> openai-compatible provider` | 是 | 当前主流兼容入口 |
| `openai/chat_completions -> glm` | 是 | 解决 Zhipu/GLM path_prefix 与 fallback 问题 |
| `openai/embeddings -> embedding provider` | 是 | capability 与 chat 分离的必要验证 |
| `anthropic/messages -> anthropic provider` | 是 | 原生 Anthropic 入口/上游 |
| `openai/responses -> openai_responses native` | 是 | Responses native 不能被 chat fallback 污染 |
| `openai/responses -> chat compatible fallback` | 条件支持 | stateful/previous_response_id 必须 admission 阶段拒绝或优先 native |
| `glm native inbound -> glm` | 暂缓 | 只有对外暴露 GLM 原生入口后再做 |
| `glm -> openai` | 暂缓 | 需要 GLM inbound decoder + GLM-to-standard translator + 字段损失评估 |
| `anthropic -> glm` / `gemini -> openai` 等任意跨厂商互转 | 暂缓 | 不作为 P0/P1 目标 |

阶段门禁:

- 如果某协议组合没有 inbound decoder、outbound adapter、translation matrix、stream/tool/usage 支持矩阵,不得只靠配置放行。
- 如果新增字段会要求配置人员手写 code-bound 字符串,必须先有 admin/compiler 或 shared fixture/enum,否则不进入 strict。
- 如果某能力只服务 P2/P3 未来扩展,不得阻塞 P0/P1 cutover。

### 23.1 质量目标

- **行为可解释**:每次 provider / binding / key / adapter 选择都能通过 DecisionTrace 解释。
- **行为可对比**:legacy `resolveBinding/api_types` 路径与新 `BindingResolver/protocol_bindings` 路径可以 shadow compare。
- **行为可回滚**:高风险切换必须有运行时 flag,不能只依赖 git revert。
- **数据可验证**:`protocol_bindings[]` cutover 前必须通过离线 compiler、全量 coverage audit、staging shadow compare。
- **变更可分摊**:禁止在同一个 PR 同时修改 `RequestContext`、`AttemptPlan`、adapter URL/Auth、publisher schema 与生产数据。

### 23.2 风险分级

| 风险项 | 级别 | 原因 | 质量策略 |
|---|---:|---|---|
| `AttemptPlan` 演进 / `OutboundSpec` 接入 | P0 | executor、CB、transport、adapter、observability 都消费 plan;CB scope key 当前依赖 `BaseURL` | 先加 `*OutboundSpec` 只写不读;CB scope key 输入字段(`ProviderID/KeyID/BaseURL/UpstreamModel`)冻结;path_prefix 只进 OutboundSpec;shadow compare 后逐点切读 |
| `RequestContext` 正交化 | P0 | decoder、policy filter、transport sentinel 分支都依赖 rc | 只新增 `Capability/RequestFeatures`;不删 `EmbeddingBody/RerankRequest/CountTokensBody` |
| `OutboundRequestBuilder` | P0 | 多个 adapter 各自硬编码 URL/Auth/body | 单 adapter 迁移;golden diff;flag 回退 legacy builder |
| `BindingResolver` 前移 | P0 | 会改变 provider/key candidate 集合 | Phase A-C 只 shadow;Phase D 后小流量 enabled |
| `protocol_bindings[]` cutover | P0 | gateway/publisher/admin 跨仓 wire schema | 兼容代码先行;离线生成;一次性数据 cutover;旧 snapshot 可回滚 |
| `resolveBinding` 去 silent fallback | P1 | 调用面窄但语义改变 | 先 trace fallback;再 shadow reject;最后 fail closed |
| `Capability` 推导 | P1 | 当前混用 `CallType/ResponseContract/sentinel` | 新旧 resolver 双算并记录 mismatch |
| `TranslationMatrix` 接管触发点 | P1 | 纯函数稳定,但调用编排会变 | 先只记录 translator decision,不改变 body transform |
| 删除陈旧注释 / 增加类型定义 / 增加指标 | P2 | 不改变请求行为 | 独立 PR,单测或 smoke 即可 |

### 23.3 禁止事项

- 不得在同一个 PR 同时改 `RequestContext`、`AttemptPlan` 和 adapter。
- 不得把 `path_prefix` 折叠回 `AttemptPlan.BaseURL`;`BaseURL` 在迁移期必须保持裸 provider base,避免 scoped CB key 静默 churn。
- 不得在 Phase E 前删除 `ProviderInfo.UnmarshalJSON` 的 legacy promote;否则 v1 active/rollback snapshot 会导致旧 payload 启动失败。
- 不得把 `BindingResolver` 前移与 `protocol_bindings[]` 生产 cutover 放在同一个发布窗口。
- 不得在删除 sentinel 字段的同时改 transport 分支;sentinel 只能在新链路稳定后另行清理。
- 不得一次迁移全部 adapter URL/Auth 构建。
- 不得把 translator 重构和 outbound URL/Auth builder 重构混在一个 PR。
- 不得在 shadow compare 归零或签字前切 `strict`。
- publisher 未支持 `protocol_bindings[]` 之前,gateway 不得要求生产 ProviderInfo strict 必填。
- Phase D 生产 cutover 与 Phase E 删除 legacy 代码不得同窗口进行。

### 23.4 运行时开关

建议所有高风险切换都支持运行时 flag。默认值必须偏保守。

```text
GATEWAY_BINDING_RESOLVER_MODE=legacy|shadow|enabled|strict
GATEWAY_CAPABILITY_RESOLVER_MODE=legacy|shadow|enabled
GATEWAY_OUTBOUND_SPEC_MODE=off|shadow|enabled
GATEWAY_OUTBOUND_BUILDER_MODE=legacy|shadow|enabled
GATEWAY_PROTOCOL_BINDINGS_MODE=off|shadow|prefer|strict
GATEWAY_TRANSLATION_MATRIX_MODE=off|shadow|enabled
```

2026-06-01 执行口径更新:线上流量仍小,adapter URL/Auth 迁移采用更激进但更干净的
`OutboundSpec presence gate`: `plan.OutboundSpec != nil` 即走新组装路径,`nil` 只作为
测试/探活/未接 planner 路径的 legacy fallback。不再新增 per-adapter env flag,避免配置面
膨胀;风险控制依赖 adapter golden、slash/path_prefix 负向测试、CB scope key 不变量和
上线观察。

模式语义:

| 模式 | 语义 |
|---|---|
| `legacy` / `off` | 完全走旧逻辑 |
| `shadow` | 新逻辑只计算并记录 diff,不影响请求结果 |
| `prefer` | 新数据优先,旧数据只作短窗口回滚兜底 |
| `enabled` | 新逻辑进入主链路,仍可 flag 回退 |
| `strict` | 新逻辑唯一有效,旧字段只作为配置违规告警或被忽略 |

Phase A 默认建议:

```text
GATEWAY_BINDING_RESOLVER_MODE=shadow
GATEWAY_CAPABILITY_RESOLVER_MODE=shadow
GATEWAY_OUTBOUND_SPEC_MODE=shadow
GATEWAY_OUTBOUND_BUILDER_MODE=legacy
GATEWAY_PROTOCOL_BINDINGS_MODE=off
GATEWAY_TRANSLATION_MATRIX_MODE=shadow
```

### 23.5 DecisionTrace 最小字段

每个采样请求至少应能记录以下决策字段。trace 不应包含 plaintext upstream key、Authorization header、原始请求体、完整用户 key 或敏感 metadata 原文。

```text
request_id
logical_model
requested_model
inbound_protocol
endpoint_api_type
capability
request_contract
request_features
route_candidates
provider_candidates
binding_candidates
key_candidates
selected_provider
selected_binding
selected_key_id
resolved_api_type
resolved_api_type_spec_miss
outbound_protocol
path_prefix
auth_scheme
translator_key
adapter_key
cb_scope_key_legacy
cb_scope_key_new
reject_reasons[]
fallback_reason_chain[]
```

Binding shadow diff 建议结构:

```json
{
  "binding_shadow_diff": {
    "provider_id": "zhipu-prod",
    "legacy_api_type": "glm",
    "new_binding": "openai-chat-to-glm",
    "legacy_base_url": "https://open.bigmodel.cn",
    "new_base_url": "https://open.bigmodel.cn",
    "new_path_prefix": "/api/paas/v4",
    "legacy_auth": "bearer",
    "new_auth": "bearer",
    "diff_type": "base_url_path_prefix",
    "accepted": false
  }
}
```

### 23.6 指标门禁

兼容代码阶段必须先有 slog trace;如果 Prometheus 可用,增加以下 counter/gauge。指标名可按现有 metrics 命名规范调整,但维度语义不能丢。

```text
gateway_binding_shadow_total
gateway_binding_shadow_mismatch_total{provider_id,reason}
gateway_capability_shadow_mismatch_total{endpoint,legacy_capability,new_capability}
gateway_outbound_spec_shadow_mismatch_total{provider_id,field}
gateway_translation_shadow_mismatch_total{from_protocol,to_protocol,reason}
gateway_resolved_api_type_miss_total{provider_id,resolved_api_type}
gateway_cb_scope_key_churn_total{provider_id,scope_type}

gateway_binding_resolve_total{provider_id,outbound_protocol,result}
gateway_binding_reject_total{provider_id,reason}
gateway_binding_ambiguous_total{provider_id}
gateway_binding_default_used_total{provider_id}
gateway_no_binding_total{provider_id,capability,inbound_protocol}
gateway_translation_unsupported_total{from_protocol,to_protocol,capability}

gateway_outbound_builder_total{adapter,result}
gateway_outbound_builder_error_total{adapter,reason}
gateway_adapter_build_error_total{adapter,provider_id}
gateway_adapter_url_diff_total{adapter,provider_id}
gateway_auth_scheme_diff_total{adapter,provider_id}

gateway_protocol_bindings_provider_total
gateway_protocol_bindings_validation_error_total{reason}
gateway_provider_payload_with_api_types_total
gateway_api_types_runtime_fallback_total
gateway_schema_violation_api_types_total
```

进入下一阶段的最低门槛:

- `binding_shadow_mismatch` 为 0,或全部差异逐项签字接受。
- `adapter_build_error` 不高于 baseline。
- `no_binding` 只出现在预期白名单。
- `resolved_api_type_miss` 必须为 0。
- `cb_scope_key_churn` 必须为 0,除非该发布明确包含带 scope version 的 CB 分桶迁移。
- `api_types_runtime_fallback` 为 0 后才允许进入 `strict`。
- `provider_payload_with_api_types` 为 0 后才允许进入 Phase E 删除 legacy。

### 23.7 测试矩阵补充

#### 23.7.1 Planner / BindingResolver 单元测试

| 场景 | 预期 |
|---|---|
| provider 无 `protocol_bindings[]` | validation fail |
| 0 个 binding 命中 | `binding_not_available` |
| 1 个 binding 命中 | selected |
| 多 binding 命中且 priority 不同 | 选最高 priority |
| 多 binding priority 相同且不可区分 | `ambiguous_binding` |
| default binding 命中 | trace `binding_default_used` |
| policy denied outbound_protocol | reject |
| allowed_outbound_protocols 不包含 | reject |
| request-level override 命中合法 binding | selected |
| request-level override 命中非法 binding | `binding_override_invalid` |
| capability 不支持 | `capability_not_accepted` |
| translation 不存在 | `translation_unsupported` |
| protocol spec 不存在 | `protocol_not_registered` |
| `compat_api_type` / 默认 `outbound_protocol` 无法 ResolveAPITypeSpec | validation fail;不得 fallback 到 providerID protocol |
| OutboundSpec 接入后既有 binding 的 CB scope key | `KeyRouteScope/ProviderModelScope` 输出逐字节不变 |

#### 23.7.2 CapabilityResolver 单元测试

| 输入 | 预期 capability / feature |
|---|---|
| `/v1/chat/completions` | `chat` |
| chat + stream | `chat`, `request_features.stream=true` |
| tools | `tools` |
| tools + stream | `streaming_tools` |
| vision input | `vision` |
| json mode / structured output | `json_mode` |
| reasoning 参数 | `reasoning` |
| `/v1/embeddings` | `embeddings` |
| `/v1/rerank` | `rerank` |
| `/v1/messages/count_tokens` | `count_tokens` |

#### 23.7.3 Adapter golden 测试

每个 adapter golden 至少固定以下输出:

```text
method
scheme / host / path / query
selected auth headers
content-type
body canonical json
adapter key
response contract / responses mode
```

必须覆盖的 adapter:

| Capability | Adapter |
|---|---|
| chat | openai / openai_responses / anthropic / azure / gemini / zhipu / doubao / cohere_v2 |
| embedding | openai / azure / gemini / zhipu / doubao |
| rerank | cohere_v2 |
| count_tokens | anthropic |

URL 归一化负向用例必须覆盖:

- `base_url` 末尾带 `/`, `path_prefix` 开头带 `/`,最终不得出现双 slash。
- `base_url` 已带 `/v1`, `path_prefix=/v1`,最终只保留一份 `/v1`。
- `base_url + path_prefix + protocol.path_template` 的拼接结果不得改变 `AttemptPlan.BaseURL` 与 CB scope key。

#### 23.7.4 Gateway-Publisher 契约测试

必须维护跨仓 JSON fixture,覆盖以下链路:

```text
publisher ProviderInfoRequest
-> publisher ProviderInfo
-> Redis gw:providers payload
-> gateway configsync.ProviderInfo
-> RuntimeProvider / BindingResolver
```

验收要求:

- JSON tag 完全一致。
- `protocol_bindings[]` 字段不丢失。
- cutover 后 payload 不含 `api_types` key。
- legacy `api_type/api_types` 在 strict 模式返回明确 400。

### 23.8 E2E 场景验收

| 场景 | 触发条件 | 成功标准 |
|---|---|---|
| OpenAI inbound -> OpenAI provider | `inbound=openai capability=chat outbound=openai` | URL 为 chat completions;auth=bearer;无 translation |
| OpenAI inbound -> Zhipu GLM | `inbound=openai outbound=glm path_prefix=/api/paas/v4` | URL 含 `/api/paas/v4/chat/completions`;不 fallback 到 `api_types[0]` |
| GLM Coding path | `outbound_protocol=glm_coding path_prefix=/api/coding/paas/v4` | URL 含 `/api/coding/paas/v4`;trace 中 outbound_protocol 正确 |
| Responses native | provider 支持 `openai_responses` | `ResponsesMode=native`;stream contract 正确 |
| Responses compatible | provider 只有 chat binding 且存在 compatible binding | client 收到 responses contract;trace 标明 compatible synthesis |
| Responses native 优先于 compatible | stateful Responses 同时存在 native 与 compatible provider/binding | attempt 构建期过滤 compatible;必须选 native;fake compatible upstream outbound count = 0 |
| count_tokens 拒绝 | provider 无 count_tokens binding | 本地返回 `binding_not_available`;不得打到 chat/GLM upstream |
| embedding | `/v1/embeddings` | `Capability=embeddings`;走 embedding adapter |
| rerank | `/v1/rerank` | `Capability=rerank`;走 rerank adapter |
| policy deny outbound_protocol | overlay deny `glm` | glm binding 被过滤;trace reason=`policy_denied_outbound_protocol` |
| request-level binding override | header/hint 指定 binding | 合法 override 生效;非法 override 返回 `binding_override_invalid` |
| BYOK / scoped key | key scope 限定 provider/key/binding | 非法 key 不进 candidate;trace 解释 key reject |
| fallback 跨 provider | primary 失败,fallback provider 协议不同 | 每个 AttemptPlan 使用自己的 `OutboundSpec/ResponsesMode` |

### 23.9 分阶段门禁

#### Phase A:兼容代码 + 观测,不切数据

交付:

- `RequestContext.Capability` 与轻量 `RequestFeatures`。
- decoder 写入新字段,legacy sentinel 保留。
- `OutboundSpec` 类型与 planner shadow 填充。
- BindingResolver shadow。
- DecisionTrace / shadow mismatch 指标。
- gateway 可读 `protocol_bindings[]`,默认不使用。
- publisher DTO / wire struct / validator dry-run。

进入 Phase B 门槛:

- shadow 逻辑异常不影响主请求。
- DecisionTrace 脱敏测试通过。
- capability/binding/outbound spec mismatch 已可观测。
- 当前行为 golden 全部通过。

#### Phase B:离线 compiler + protocol-bindings-only snapshot

交付:

- `api_types[]` / 旧 channel/provider 配置到 `protocol_bindings[]` 的离线 compiler。
- providerprofile 全量覆盖测试。
- production provider coverage audit 报告。
- protocol-bindings-only Redis payload golden。

进入 Phase C 门槛:

- 所有线上 provider 都能生成 `protocol_bindings[]`。
- 无 `ambiguous_binding` / `protocol_not_registered` / `translation_unsupported`。
- golden diff 全部通过。

#### Phase C:staging shadow compare

交付:

- staging 使用生产等价 snapshot。
- `GATEWAY_PROTOCOL_BINDINGS_MODE=shadow`。
- 全量 smoke + replay。
- shadow diff 报告。

进入 Phase D 门槛:

- binding shadow mismatch 为 0 或逐项签字。
- adapter URL/Auth diff 为 0 或逐项签字。
- 无非预期 `no_binding`。
- success rate 与 baseline 一致。
- `adapter_build_error` 不上升。

#### Phase D:生产 protocol-bindings-only 数据 cutover

推荐步骤:

1. 发布 gateway 兼容代码,保持 shadow/prefer。
2. 发布 publisher 兼容代码,开启 dry-run validator。
3. 备份当前 production `gw:providers`。
4. 写入 protocol-bindings-only provider snapshot。
5. gateway 切 `GATEWAY_PROTOCOL_BINDINGS_MODE=prefer`。
6. 观察 15 分钟核心指标。
7. 小流量切 `GATEWAY_BINDING_RESOLVER_MODE=enabled`。
8. 观察 1 小时 fallback/adapter 指标。
9. 全量 enabled。
10. 稳定后再切 `strict`。

#### Phase E:删除 legacy

前置:

- `gateway_api_types_runtime_fallback_total = 0`。
- `gateway_provider_payload_with_api_types_total = 0`。
- `gateway_schema_violation_api_types_total = 0`。
- Phase D 稳定观察完成且未触发紧急回滚。

删除范围:

- gateway runtime `api_types[]` fallback。
- publisher `api_type/api_types` input compat shim。
- admin/control legacy provider 发布字段。
- legacy tests/fixtures/docs。
- `compat_api_type` runtime 读取。

### 23.10 Cutover runbook

Cutover 前 checklist:

```text
[ ] gateway 兼容代码已发布
[ ] publisher protocol_bindings DTO + dry-run validator 已发布
[ ] admin/control 已停止生成 runtime api_types
[ ] compiler 全量 provider 通过
[ ] staging shadow diff 归零或签字
[ ] production gw:providers 已备份
[ ] rollback Redis snapshot 已准备
[ ] feature flags 可运行时切换
[ ] dashboard / alert 已上线
[ ] on-call 知道回滚步骤
```

生产切换模板:

```text
1. backup gw:providers
2. publish protocol-bindings-only provider snapshot
3. set GATEWAY_PROTOCOL_BINDINGS_MODE=prefer
4. keep GATEWAY_BINDING_RESOLVER_MODE=shadow
5. observe 15 min
6. set GATEWAY_BINDING_RESOLVER_MODE=enabled for canary scope
7. observe 60 min
8. expand enabled globally
9. if stable, set GATEWAY_PROTOCOL_BINDINGS_MODE=strict
```

回滚模板:

```text
1. set GATEWAY_BINDING_RESOLVER_MODE=legacy
2. set GATEWAY_PROTOCOL_BINDINGS_MODE=off or shadow
3. restore previous gw:providers snapshot
4. set publisher schema mode=dual_accept_shadow or legacy_accept
5. run OpenAI/Zhipu/Responses/Embedding/Rerank smoke
6. verify adapter_build_error/no_binding return to baseline
```

### 23.11 执行拆票建议(细化到子 PR)

粗粒度 PR 列表只够"避免大爆炸",不足以约束概率性执行(LLM agent / 多人并行)。本节把高风险 PR 继续拆到**最小可验证单元**,并显式标注每个子 PR 的风险类与回滚方式。

**粒度按风险成比例,不是一刀切**:

- **加法/shadow 步**(只新增代码,只计算+记日志,不改现有行为,oracle = "现有 test 全绿 + 新 trace 出现"):低方差,**允许适度批量**(如多个 decoder 一起写 capability)。
- **切主路径/改行为步**(改 URL 拼装、切读路径、schema strict):高方差,**必须按最小单元原子化**(如 adapter 一个一个一个 PR)。

每个子 PR 卡片字段(供执行 agent 直接消费):`改的数据载体` / `风险类` / `验证门禁(可粘贴命令)` / `blockedBy` / `out-of-scope` / `回滚`。


进度口径:以下勾选以当前分支 `feat/protocol-bindings-routing` 的代码/测试状态为准;勾选表示该子 PR 的代码或文档任务已在本分支完成或当前工作区完成,不代表允许生产 cutover。未勾选项不得被后续任务隐式跳过。

#### PR0 — 共享契约(必须最先,所有 code-bound 字段的单一真值源)

| 项 | 内容 |
|---|---|
| 进度 | [x] 已完成 |
| 数据载体 | 新增受控 enum + golden fixture + translation matrix fixture(§21.4.1 表) |
| 风险类 | 加法 |
| 内容 | gateway 导出 `inbound_protocol/capability/request_contract/outbound_protocol/auth_scheme/translator` 受控枚举与 matrix 为共享 fixture,供 admin/publisher/后续子 PR 复用 |
| 验证 | `go test ./internal/...`;fixture 自洽测试(枚举无重名、matrix from/to 均存在) |
| blockedBy | — |
| out-of-scope | 不接入任何读路径;不改 planner |
| 回滚 | 纯新增文件,直接 revert |

> 缺了 PR0,PR3.3 / PR5 / PR6.4 / PR7.4 会各自"记得"枚举长什么样 —— 这正是 `gemini_generate` 命名漂移的根源。契约必须先落盘。

#### PR1 / PR2 — 零行为变更前置(保持原样,本就足够小)

| 进度 | 子 PR | 数据载体 | 风险类 | 验证 | out-of-scope |
|---|---|---|---|---|---|
| [x] | PR1 | 文档/注释 | 无行为 | 删 `planner.go:108-110` 陈旧注释;补 Zhipu path + planner `ResolvedApiType` golden;`go test ./internal/routing/... ./internal/upstream/...` | 不改任何行为 |
| [x] | PR2 | DecisionTrace 骨架 | 加法 | shadow mismatch 指标基础设施;trace 脱敏测试通过 | 不改变 planner 选择 |

#### PR3.x — RequestContext 正交化(原 PR3 拆 5 子)

blockedBy: PR0。数据载体 = `RequestContext`(唯一)。全程不删 sentinel。

| 进度 | 子 PR | 动作 | 风险类 | 验证门禁 |
|---|---|---|---|---|
| [x] | PR3.1 | 只加 `Capability/RequestContract/RequestFeatures` 字段,不改读路径 | 加法 | 字段零值测试;`go test ./internal/model/...` |
| [x] | PR3.2 | `InboundDecoder` 接口补元数据方法,所有 decoder 返回默认值 | 加法 | 接口实现编译通过;现有 decoder test 不变 |
| [x] | PR3.3 | 让 decoder 写真实 capability(chat/embed/rerank/responses/count_tokens **可同批**) | 加法/shadow | §23.7.2 CapabilityResolver 单测每 endpoint 断言 |
| [x] | PR3.4 | event/trace 写入新字段 | 加法 | RequestEvent builder test 断言新字段;`go test ./internal/observe/...` |
| [x] | PR3.5 | shadow compare legacy sentinel vs 新 capability | shadow | `gw_capability_shadow_mismatch_total` 采样归零或签字 |

#### PR4.x — OutboundSpec(原 PR4 拆 4 子 + CB/协议双守卫)

blockedBy: PR0。数据载体 = `AttemptPlan`(唯一)。adapter 全程不读 OutboundSpec。

| 进度 | 子 PR | 动作 | 风险类 | 验证门禁 |
|---|---|---|---|---|
| [x] | PR4.1 | 只加 `OutboundSpec` 类型 + 类型测试 | 加法 | `go test ./internal/model/...` |
| [x] | PR4.2 | planner 填充 OutboundSpec,adapter 完全不读 | 加法/shadow | planner test 断言填充正确;主路径行为不变 |
| [x] | PR4.3 | legacy URL vs OutboundSpec URL 的 shadow diff | shadow | `gw_outbound_spec_shadow_mismatch_total` 归零或签字 |
| [x] | PR4.4 **守卫** | 固化 CB scope key 不变测试 | 守卫 | 断言既有 binding 的 `KeyRouteScope/ProviderModelScope` 输出**逐字节不变**;`cb_scope_key_churn_total=0` |
| [x] | PR4.5 **守卫** | compat_api_type / resolved_api_type 守卫 | 守卫 | 每个 binding 的 `compat_api_type` 必须被 `ResolveAPITypeSpec` 命中(golden);接入 `gw_resolved_api_type_miss_total` |

> PR4.4 / PR4.5 是两个静默雷(熔断桶静默重置、协议静默错配)的**先于功能存在的硬断言**,必须在任何切 OutboundSpec 读路径的 PR 之前 merge。

#### PR5.x — BindingResolver shadow(原 PR5 拆 5 子)

blockedBy: PR0。

| 进度 | 子 PR | 动作 | 风险类 | 验证门禁 |
|---|---|---|---|---|
| [x] | PR5.1 | 只实现 binding index build + validation | 加法 | snapshot 构建期 validation 单测 |
| [x] | PR5.2 | 实现 resolver match/filter/sort 单测 | 加法 | §23.7.1 全 case(0/1/N 命中、priority、default、ambiguous、policy) |
| [x] | PR5.3 | 接入 shadow trace,不影响 planner | shadow | trace 出现 binding 决策;主路径不变 |
| [x] | PR5.4 | per-provider reject reason 聚合 | 加法 | reject reason 聚合测试 |
| [x] | PR5.5 | provider candidate shadow diff | shadow | `gw_binding_shadow_mismatch_total` 归零或签字 |

#### PR6.x — gateway ProviderInfo.ProtocolBindings(原 PR6 拆 5 子)

blockedBy: PR0。数据载体 = `ProviderInfo`(唯一)。

| 进度 | 子 PR | 动作 | 风险类 | 验证门禁 |
|---|---|---|---|---|
| [x] | PR6.1 | DTO/JSON 结构读取 | 加法 | unmarshal 测试 |
| [x] | PR6.2 | legacy api_types 与 protocol_bindings 双读 | 加法 | 双读兼容测试(存量 api_types 不 panic) |
| [x] | PR6.3 | shape validation | 加法 | binding name 唯一/accepts 非空等 |
| [x] | PR6.4 | registry/matrix validation(用 PR0 fixture) | 加法 | code-bound 字段未命中 registry → reject |
| [x] | PR6.5 | protocol-bindings-only snapshot golden | 加法 | golden 固定 v2 payload 形状 |

#### PR7.x — publisher 侧(原 PR7 拆 6 子,跨仓)

blockedBy: PR0(共享 fixture)。数据载体 = publisher DTO(唯一)。

| 进度 | 子 PR | 动作 | 风险类 | 验证门禁 |
|---|---|---|---|---|
| [x] | PR7.1 | publisher 类型加 `ProtocolBindings`,不改发布行为 | 加法 | 类型编译 + 现有发布 test 不变 |
| [x] | PR7.2 | `ProviderInfoRequest` 接收字段 | 加法 | request 解析测试 |
| [x] | PR7.3 | `ToProviderInfo()` 复制字段 | 加法 | 复制测试 |
| [x] | PR7.4 | validator dry-run,仅 warning | 加法 | dry-run 不阻断写入 |
| [x] | PR7.5 | schema mode(legacy_accept/dual_accept_shadow/protocol_bindings_only_strict) | 加法 | 模式行为表测试;strict 行为独立验证 |
| [x] | PR7.6 | fixture 全量更新(与 gateway PR0 同一份) | 加法 | 跨仓 fixture 一致性(§23.7.4) |

##### PR7 与 Admin Compiler Plan 对齐核对(2026-06-01)

对照 `docs/2026-06-01-admin-protocol-bindings-intent-compiler-plan.md` 与
`/mnt/d/github/tokenplatform-publisher` 当前分支 `feat/publisher-protocol-bindings-pr7`:

| 项 | 本文 PR7 拆分 | Admin compiler plan 要求 | publisher 当前核对结论 |
|---|---|---|---|
| `ProtocolBindings` 类型 | PR7.1 | publisher 接收编译后的 `protocol_bindings[]` | 已有人部分完成: `internal/types/protocol_binding.go` / `dataplane.go` 已有类型与 `ProviderInfo.ProtocolBindings` |
| `ProviderInfoRequest` DTO | PR7.2 | billing/admin 发布 dual payload | 已有人部分完成: `internal/api/requests.go` 已接收并透传 `protocol_bindings[]` / `default_protocol_binding` |
| `ToProviderInfo()` 复制 | PR7.3 | publisher 不编译,只接收已编译 ProviderInfo | 已有人部分完成: DTO 已复制到 `types.ProviderInfo` |
| `translator` 字段 | PR7.1/7.2 | admin 不让运营填,compiler 生成;publisher 透传 | 已补 `TranslatorKey json:"translator,omitempty"` 与 DTO/round-trip 测试 |
| validator dry-run | PR7.4 | `dual_accept_shadow` 阶段结构校验/dry-run warning,不阻断 legacy | 已补 `validateProviderProtocolBindingsDryRun`;发布时仅 warn,不阻断 legacy |
| schema mode | PR7.5 | `legacy_accept` / `dual_accept_shadow` / `protocol_bindings_only_strict` | 已补进程内 schema mode 与行为表测试;`CurrentProviderInfoSchemaVersion` 暂仍为 1 |
| strict legacy presence | PR7.5 | strict 下 `api_type/api_types` presence 明确 400;不能靠删除字段 | 已补 publisher 层 strict: effective `ApiTypes` 非空即拒绝;HTTP 启动 wiring/配置化后再进入切换窗口 |
| 共享 fixture | PR7.6 | admin/compiler、publisher、gateway 使用同一 provider JSON fixture | 已补 `providerinfo_protocol_bindings_only_anthropic.json`;gateway 与 publisher 均加载同一 JSON 形状验证 protocol-bindings-only、`translator` 与无 legacy `api_type/api_types` |

结论:

- 两份文档方向一致:admin/billing compiler 生成 `protocol_bindings[]`,publisher 只做发布与结构/模式门禁,gateway 做最终 registry/matrix 权威校验。
- Admin compiler plan 对 publisher 的要求比本文 PR7 表更明确:必须补 schema mode 与 strict legacy presence detector。
- publisher 已有人完成 PR7.1-PR7.3 的大部分;本轮补齐 `translator` 字段、PR7.4 dry-run warning、PR7.5 schema mode 行为表与 PR7.6 共享 fixture。
- PR7.5 当前为 publisher 进程内模式能力:默认 `legacy_accept`,可切 `dual_accept_shadow` / `protocol_bindings_only_strict`;strict 会拒绝 effective `api_type/api_types` 与缺失/非法 `protocol_bindings`。后续若要通过配置文件/env 启动切换,需在 publisher 启动 wiring 单独接入。
- publisher 为支持 protocol-bindings-only golden,`ProviderInfo.ApiTypes` / zero `Revision` 在 JSON 上使用 `omitempty`;legacy 发布路径仍由 validator/schema mode 决定是否要求 `api_types`。
- 剩余 publisher 项主要是 strict cutover 前的 admin/billing compiler 联调与启动配置/env wiring。

#### PR8 / PR9.x — adapter URL/Auth 迁移(每 adapter 一个 PR)

blockedBy: PR4.4 + PR4.5(两个守卫必须先在)。数据载体 = 单个 adapter(唯一)。风险类 = **切行为,严禁批量**。

| 进度 | 子 PR | adapter | 验证门禁(每个都必须有) |
|---|---|---|---|
| [x] | PR8 | openai chat(样板,额外产出迁移范式) | adapter golden(method/host/path/query/auth/body 逐字段) + slash/path_prefix 负向测试 |
| [x] | PR9.1 | zhipu glm | 同上 + `/api/paas/v4` 与 `/api/coding/paas/v4` 区分 |
| [x] | PR9.2 | anthropic messages | 同上 + anthropic-version/beta fixed header |
| [x] | PR9.3 | azure openai | 同上 + deployment path + api-version query |
| [x] | PR9.4 | gemini | 同上 + stream/non-stream variant + `{api_version}` path 段 |
| [x] | PR9.5 | doubao | 同上 |
| [x] | PR9.6 | embeddings(各 provider) | embedding adapter golden |
| [x] | PR9.7 | rerank(cohere_v2) | rerank adapter golden |

> adapter 迁移已从 per-adapter env flag 收敛为 `OutboundSpec presence gate`:生产 planner
> 产出 `OutboundSpec` 后走新路径;未接 planner 的测试/探活路径保留 nil fallback。translator
> 重构禁止混入任何 adapter PR。

##### 当前分支激进切换状态(2026-06-01)

本轮按"线上用户少,不做长期双轨"的执行口径,将 gateway 侧从原 Phase A/B 的兼容推进方式调整为
**protocol-bindings-only strict-first**。该状态是当前开发分支事实,不代表生产 cutover 已完成。

已落地:

- `ProviderInfo.ApiTypes` 已从 gateway runtime struct 移除;provider JSON 出现 `api_type` / `api_types` 会在 `UnmarshalJSON` 阶段明确 reject。
- `catalog_loader` / `load_single_model` 不再用 `api_types[0]` 推导 `AuthType`。
- planner 主路径通过 `ProviderInfo.ProtocolBindings` + `BindingResolver` 解析 `OutboundSpec`,不再用 `resolveBinding(ApiTypes)`。
- upstream adapter registry / transport 主路径按 `AttemptPlan.OutboundSpec.OutboundProtocol` 选择 adapter bundle;无 `OutboundSpec` 时 fail closed。
- admindebug 的 `/admindebug/providers/{id}/api-types` 已变为 tombstone,返回 `410 Gone`,不再写 legacy `api_types`。
- local seed、configsync、cmd/gateway、routing、upstream、admindebug、runtime/distributed/e2e 的主要 fixture 已迁到 `protocol_bindings[]` 或 test-only provider snapshot。
- dispatch、runtime、e2e、response 等旧测试夹具已补齐 strict provider snapshot / request metadata;测试侧不再依赖 `api_types[]`、`ApiTypes[0]` 或 providerID adapter fallback。
- response 写回侧已补 `ExecutedOutboundProtocol`,用于非流响应 adapter/formatter 选择;`executedOutboundSpec()` 不再从 `ExecutedApiType` / `provider_id` fallback,旧 `ExecutedApiType` 仅作为历史事件字段,不得重新作为 runtime routing 输入。
- 主链路 stale 注释已按 strict-first 语义清理:adapter / transport / executor / ingress / provider precheck 注释统一指向 `protocol_bindings` + `OutboundSpec`,避免后续实现者误以为仍可按 `api_type` 或 `provider_id` 推断协议。
- Attempt event 增加 `binding_name` / `outbound_protocol` / `outbound_path_root` 调试属性,替代旧测试对 `resolved_api_type` 的断言。

当前验证结果:

- 已通过:`go test ./internal/bindingspec ./internal/configsync ./cmd/gateway ./internal/routing ./internal/upstream ./internal/admindebug -run Test -count=1`
- 已通过编译检查:`go test ./internal/runtime ./internal/distributed ./internal/e2e ./internal/dispatch ./internal/ingress -run TestDoesNotExist -count=0`
- 已通过:`go test ./internal/chaos ./internal/distributed -run Test -count=1`
- 已通过:`go test ./internal/bindingspec ./internal/configsync ./cmd/gateway ./internal/routing ./internal/upstream ./internal/admindebug ./internal/runtime ./internal/dispatch ./internal/e2e -run Test -count=1`
- 已通过:`go test ./internal/bindingspec ./internal/configsync ./cmd/gateway ./internal/routing ./internal/upstream ./internal/response ./internal/runtime ./internal/dispatch ./internal/e2e -run Test -count=1`
- 已通过:`go test ./...`

继续执行约束:

- 不恢复 `ProviderInfo.ApiTypes` 字段。
- 不恢复 `ApiTypes[0]` / `ResolveAPITypeSpec` / providerID fallback 到 planner、transport 或 adapter registry 热路径。
- 测试夹具必须显式安装符合生产语义的 `protocol_bindings[]`;不能用"万能 binding"让所有 protocol/capability 都通过。
- 允许 test-only helper 给旧单测补 `InboundProtocol= openai`、`Capability=chat`、`RequestContract=chat_completions`,但生产代码不得据此增加空值默认 fallback。

##### strict-first 与 §16/§23 渐进方案的偏离(2026-06-02 评审收口)

本分支没有实现 §16/§23 描述的 shadow → dual-track → 受控 cutover 安全装置。这是
有意的(线上流量小,不维护长期双轨),但必须如实记录,避免后续实施者误以为
§16.4/§23.10 的 runbook 可以照搬:

- **无运行时切换 flag**:§23.4 的 `GATEWAY_BINDING_RESOLVER_MODE` /
  `GATEWAY_PROTOCOL_BINDINGS_MODE` / `GATEWAY_OUTBOUND_SPEC_MODE` /
  `GATEWAY_PROVIDER_SCHEMA_MODE=legacy_compat` 等开关**均未实现**。
  `BindingResolver.Resolve` 是权威主路径,`ResolveShadow` 只附加 trace,不再有
  "shadow 计算但不影响请求"的双算阶段。
- **无 legacy 回滚通路**:gateway 已硬删 `ProviderInfo.ApiTypes` 与 `UnmarshalJSON`
  legacy promote(§23.3 原本禁止在 Phase E 前删除)。因此 §16.6/§23.10 依赖
  `legacy_compat` flag + dual-read 的回滚步骤**不可执行**:回滚 = 部署上一镜像 +
  恢复旧 snapshot,而不是切 flag。
- **schema_version 仍为 1**:gateway `ProviderInfoSchemaVersion` 与 publisher
  `CurrentProviderInfoSchemaVersion` 都仍是 1,protocol-bindings-only 由
  `UnmarshalJSON` 拒收 `api_type/api_types` + validator 强制,而非 §16/§21.3 的
  v1/v2 segregation。§21.10 兼容矩阵据此失效。

进入真正生产 cutover 前必须先做(任选其一并更新本文 §16/§23.10):
1. 要么按 §16 补回 schema v2 bump + publisher dual-write + 镜像/数据双读回滚矩阵;
2. 要么正式将 §16.4/§23.10 改写为 strict-first runbook(回滚=换镜像+恢复 snapshot,
   并在跨仓发布顺序上钉死 "old gateway 不得读到拒收 legacy 的新 payload")。

无论哪条,都**不得**通过恢复 `ApiTypes` 运行期 fallback 来"修复"回滚能力。

##### 评审修复落地(2026-06-02)

针对评审发现的设计保真缺口,本分支已修(均带单测/e2e):

- **F1**:stateful Responses 在 dispatch 层 `preferNativeForStatefulResponses`
  过滤 compatible plan,存在 native 候选时只打 native(compatible outbound=0);
  无 native 才回落 `responses_native_required`。
- **F2**:`BindingResolver` 候选过滤期做 per-binding capability 校验
  (`bindingspec.OutboundSupportsCapability`),不再整 provider 拒绝。
- **F3**:启动校验补 outbound 能否表达声明的 `(capability, request_contract)`。
- **F4**:启动校验补 ambiguous overlap 探测(复用真 resolver),歧义 provider
  warn-skip。
- **F10**:binding index 改为 Plan() 请求级 memo,消除每路由重建热路径。

#### PRN.x — cutover 与清理(各自独立窗口)

| 进度 | 子 PR | 动作 | blockedBy | 禁止混入 |
|---|---|---|---|---|
| [ ] | PRN | BindingResolver enabled 灰度 | PR5.x 全 + shadow diff 归零 | 不做 schema strict |
| [ ] | PRN+1 | protocol-bindings-only production cutover(§16.4) | PRN 稳定 | 不删 legacy |
| [ ] | PRN+2 | schema strict 切换(publisher + gateway) | PRN+1 | 单独 PR,不混字段接入/dry-run |
| [ ] | PRN+3 | 删除 legacy(§16.5) | Phase D 稳定观察完成 | 必须最后,单独 PR |

### 23.11.1 任务拆分验收标准(硬约束,10 条)

只列 PR 不够约束执行,每个 PR 必须**全部满足**以下标准,否则继续拆:

1. **单一数据载体**:一个 PR 只允许改变一个主数据载体(`RequestContext` / `AttemptPlan` / `ProviderInfo` / 单个 adapter / publisher DTO),不能混改。
2. **单一新读路径**:一个 PR 只能引入一个新读路径;默认只写 shadow,不切主路径。
3. **独立回滚**:每个 PR 必须有独立回滚方式,不能依赖后续 PR 才能恢复。
4. **门禁齐全**:每个 PR 必须有对应 golden / unit / smoke 门禁,且门禁是**可粘贴执行的命令**,不是"有测试"这种叙述。
5. **flag 可关**:每个 PR 的行为变化必须能通过 feature flag 关闭(§23.4)。
6. **adapter 不批量**:adapter 迁移必须一个 adapter 一个 PR。
7. **flag 粒度自洽**:若多个 adapter 共用一个 builder flag,必须显式声明"回滚 = 退回全部已迁 adapter";要独立回滚则 flag 必须做到 per-adapter 粒度。第 3 条与第 5 条不能同时声称却做不到。
8. **strict / 删除独立**:publisher schema strict 必须单独 PR,不能和字段接入/dry-run 混;legacy 删除必须最后单独 PR。
9. **context 预算上限**:一个 PR 触及文件数 > 5 或需通读设计章节 > 2 节,必须再拆(操作化"装得进一个上下文窗口")。
10. **显式依赖与边界**:每张任务卡必须写明 `blockedBy`(依赖 DAG,不只是有序列表)与 `out-of-scope`,防止概率性执行"顺手多改"。

> 风险分级补充:第 1-2 条对**加法/shadow 步**可适度放宽(允许多 decoder 同批);对**切行为步**(adapter URL、schema strict、切读路径)必须严格逐项,不得放宽。

### 23.12 编码质量与测试质量验收标准

`go test ./...` 通过只是最低门槛,不能作为本改造的质量结论。每个 PR 必须同时通过**编码质量验收**与**测试质量验收**;否则即使 CI 绿色,也只能视为"现有断言未失败",不能说明实现符合设计目标。

#### 23.12.1 编码质量验收

每个 PR 必须满足以下标准:

| 类别 | 验收标准 | 不合格信号 |
|---|---|---|
| 架构边界 | 只改一个主数据载体;不同时改数据结构、读路径、生产行为 | 同 PR 同时改 `RequestContext`、`AttemptPlan`、adapter、`ProviderInfo`、publisher schema |
| shadow-first | 高风险逻辑先只计算/记录 diff,不影响请求结果 | `BindingResolver` / `OutboundSpec` / `TranslationMatrix` 直接进入主路径 |
| no silent fallback | miss 必须 reject、validation fail 或显式 metric;不得隐式默认 | binding miss 后选 `bindings[0]` / `api_types[0]`;`ResolveAPITypeSpec` miss 后回 provider 默认协议 |
| 热路径 | 请求期使用 compiled index / snapshot;不做大遍历、JSON 往返、无界内存增长 | 每请求遍历 raw `protocol_bindings[]` / 所有 provider;在 hot path 访问 compiler/admin 逻辑 |
| CB 不变量 | `AttemptPlan.BaseURL` 迁移期保持裸 provider base;`path_prefix` 只进 `OutboundSpec` | 把 `path_prefix` 拼进 `BaseURL`;`KeyRouteScope/ProviderModelScope` 输出变化 |
| 配置契约 | code-bound 字段必须来自受控 enum / registry / matrix;gateway validator 是最终权威 | `inbound_protocol` / `outbound_protocol` / `translator` 等自由字符串直通请求期 |
| 可观测 | 每次选择、拒绝、fallback、default、miss 都有 trace/metric/log 可解释 | 新行为无 DecisionTrace,只靠最终 4xx/5xx 猜原因 |
| 回滚 | 行为变化可 flag 关闭;legacy 读路径与旧 payload 在 Phase E 前保留 | 生产数据已写新 schema,只能靠 git revert 回滚 |

硬性拒绝示例:

```go
if binding == nil {
    binding = provider.Bindings[0] // 不合格:silent fallback
}
```

```go
if spec == nil {
    return providercaps.UpstreamProtocolFor(providerID) // 不合格:spec miss 静默换协议
}
```

```go
plan.BaseURL = join(baseURL, pathPrefix) // 不合格:CB scope key 输入被静默改变
```

允许的例外必须同时满足:仅在 `legacy/off` 模式、带明确 fallback metric/trace、且有 Phase E 删除计划。

#### 23.12.2 测试质量验收

测试必须证明"实现语义正确",不是只证明"代码跑过"。每个相关 PR 的测试必须覆盖对应风险面:

| 测试类型 | 必须覆盖 | 不合格信号 |
|---|---|---|
| 行为断言 | selected binding/provider/key、reject reason、trace 字段、URL/Auth/body 逐字段 | 只断言 `err == nil` / `got != nil` / HTTP 200 |
| 负向测试 | no binding、ambiguous、unknown protocol、unknown translator、policy deny、strict legacy、stateful Responses compatible | 只有 happy path |
| shadow diff | legacy/new 一致时 mismatch=0;不一致时 diff 字段完整且脱敏 | 只打印日志,无可断言 diff |
| golden | adapter 的 method/host/path/query/auth/content-type/body/adapter key/contract | golden 由当前实现现生成现比较 |
| 不变量 | CB scope key 逐字节不变、BaseURL 不含 path_prefix、miss 不 fallback、default 必 trace | 没有防回归测试 |
| 跨仓契约 | admin/control -> publisher DTO -> Redis JSON -> gateway ProviderInfo -> BindingResolver | gateway/publisher 各测各的,没有共享 fixture |
| E2E/replay | OpenAI、Zhipu、Responses、Anthropic、Embeddings、count_tokens、policy deny、fallback 跨 provider | 只跑单 provider chat smoke |

关键测试要求:

- **负向测试必须多于 happy path 的最小集**:本改造最怕"配置错但还能跑",所以 unknown / ambiguous / denied / missing 场景必须 fail closed。
- **adapter golden 必须断言细粒度字段**:不能只看 status code;必须固定 `method`、`scheme/host/path/query`、auth header、body canonical JSON、adapter key。
- **Responses native-vs-compatible 必须断言未调用错误上游**:例如 fake compatible upstream outbound count 必须为 0。
- **CB scope key 测试是守卫测试**:不是可选优化;任何 OutboundSpec / URL builder PR 前必须存在。
- **shadow 测试必须证明不影响主请求**:新逻辑 panic/error 时,shadow mode 不得改变旧路径结果。

低质量测试示例:

```go
if got == nil {
    t.Fatal("nil")
}
```

合格测试应断言语义:

```go
if got.SelectedBinding != "openai-chat-to-glm" {
    t.Fatalf("selected binding mismatch: %q", got.SelectedBinding)
}
if got.RejectReasons["glm-native"] != "inbound_protocol_mismatch" {
    t.Fatalf("missing reject reason: %#v", got.RejectReasons)
}
```

#### 23.12.3 PR 验收模板

每个 PR 必须在描述中填写以下模板;缺失则不得合并到主分支:

```text
对应文档任务:
  PR4.2 OutboundSpec planner shadow 填充

改动类型:
  加法 / shadow / 切主路径 / schema strict / legacy delete

改的数据载体:
  AttemptPlan

是否改变生产行为:
  否

flag:
  GATEWAY_OUTBOUND_SPEC_MODE=shadow

out-of-scope:
  - adapter 不读取 OutboundSpec
  - 不修改 BaseURL
  - 不修改 BindingResolver

编码质量自检:
  [ ] 单一数据载体
  [ ] shadow-first 或明确说明切主路径门禁
  [ ] 无 silent fallback
  [ ] 不改变 CB scope key
  [ ] 不引入请求期大遍历/无界内存/阻塞外部调用
  [ ] 不泄露 plaintext key / Authorization / 原始 body / 敏感 metadata
  [ ] 有独立 rollback 方法

测试质量自检:
  [ ] 行为单元测试
  [ ] 负向测试
  [ ] golden / invariant 测试
  [ ] shadow diff 测试
  [ ] trace/metric 测试
  [ ] 旧行为回归测试

验证命令:
  go test ./internal/model/...
  go test ./internal/routing/...
  go test ./internal/runtime/...

回滚方式:
  flag 设为 off/shadow,或 revert 单 PR;不需要后续 PR 配合
```

#### 23.12.4 评审结论等级

代码评审结论统一使用以下等级,避免"测试通过"被误解为"允许发布":

| 结论 | 含义 |
|---|---|
| `PASS` | 可合并;满足当前子 PR 的编码/测试/观测/回滚门禁 |
| `PASS-BUT-NO-CUTOVER` | 可合并,但只能 shadow/观测,不得切主路径或进入下一 Phase |
| `BLOCK-P0` | 不得合并;会影响生产正确性、回滚能力、CB scope、schema 兼容或安全边界 |
| `BLOCK-P1` | 建议打回;测试质量、观测、flag、边界或负向覆盖不足 |
| `WARN-P2` | 可合并,但有命名、文档、维护性或后续清理问题 |

本改造的真正验收标准是:改动仍在设计边界内;新逻辑先 shadow;旧行为被 golden 固定;错误配置 fail closed;silent fallback 被消灭;CB scope 不变;每个选择/拒绝/fallback 可解释;生产可一键回滚。

### 23.13 停止条件

出现以下任一情况,停止推进并回退到上一阶段:

- success rate 下降超过发布阈值。
- `adapter_build_error` 突增。
- `no_binding` 出现非白名单增长。
- `binding_shadow_mismatch` 出现未知大类。
- Responses stream contract 异常。
- Zhipu `glm/glm_coding` path diff 未解释。
- `gateway_resolved_api_type_miss_total` 非零。
- open-circuit 数量异常波动或 `gateway_cb_scope_key_churn_total` 非零。
- fallback dimension 分布异常。
- strict 模式下 provider payload 仍出现 `api_types`。
- publisher validator dry-run 与 gateway validator 不一致。

### 23.14 最小安全启动包

第一批只允许做以下低风险事项:

1. 修 `planner.go` 陈旧注释。
2. 补 planner + Zhipu path golden。
3. 加 DecisionTrace 骨架。
4. 加 binding shadow mismatch 指标。
5. 加 `RequestContext.Capability`,但不切读。
6. 加 `OutboundSpec` 类型,planner shadow 填充。
7. 建 adapter URL/Auth/body golden 框架。

完成以上事项后,才进入真正的 BindingResolver、adapter builder、publisher schema 改造。

## 24. 评审意见处理记录

本节记录对外部评审意见的采纳/反驳结论,避免把建议不加判断地合入设计。

| 评审点 | 结论 | 理由 | 文档处理 |
|---|---|---|---|
| ProviderRegistry 命名会撞现有 `configsync.ProviderRegistry` | 采纳 | 代码确有同名类型,设计概念继续叫 ProviderRegistry 会干扰实施 | 改为 `BindingRegistry`,并说明优先扩展现有 provider snapshot |
| `OutboundRequestBuilder` 缺 path prefix 数据流 | 采纳但修正事实 | builder 确实需要显式 path prefix;但当前 `resolveBinding` 是 baseURL 原样返回,Zhipu adapter 自己回查 prefix | 新增 §5.1 `AttemptPlan.ResolvedPathPrefix/ResolvedProtocol/ResolvedAuthScheme` |
| 离线编译表缺 `zhipu`,且 `doubao/azure` 没 builtin | 部分采纳,部分反驳 | `zhipu` alias 需要显式列出;但当前 `builtin_openai.go` 已注册 `doubao/azure`,不需要补 builtin 文件 | 表中补 `zhipu`;删除“补 builtin”先决条件,改为 golden test 覆盖 |
| `default_binding` 可能变成另一种 silent fallback | 采纳 | explicit default 可以成功,但必须可观测,否则 strict 切换前无法识别依赖 | 要求 `binding_default_used` 观测事件 |
| ambiguous binding specificity 不是 total ordering | 采纳 | protocol specificity 与 capability specificity 可能反向,必须分开排序 | 改成 priority/protocol/capability/default/name 的确定序 |
| gateway 没有 Prometheus,所以 metric 方案悬空 | 反驳原事实,采纳风险 | 代码已有 `promhttp.Handler()` 和 `/metrics`;但 binding counter 尚未定义,仍需明确观测通道 | §16.0 改为 slog 必做 + Prometheus counter 推荐 |
| `APIError` 没有 details 字段 | 部分采纳 | 没有 `details`,但已有 `Metadata map[string]any`,无需一定扩 schema | 改为优先复用 `metadata`,只有坚持外部 `details` 才扩 envelope |
| Phase 1 decoder 字段穿透工作量被低估 | 采纳 | `InboundDecoder` interface、多个 decoder、RequestEvent/UsageEvent 都要改 | 路线图维持 1-2 天,不再描述为纯小改 |
| RuntimeSnapshot 耦合点没说 | 采纳 | bindings 是 provider snapshot 的派生热索引,必须随 provider_update/topology swap | 新增 §22 |
| vendor-specific body massage 归属不清 | 采纳 | Zhipu reasoning/Azure 字段差异不是 provider acceptance,也不是 auth | 新增 §9.1,先留 adapter,后续 post-translation hook |
| Gemini `when` 表达式会引入 mini-DSL | 采纳 | 第一版不需要通用表达式引擎 | 改为 `select_by: request.stream` 有限枚举 |
| strict cutover 不能只按 fallback metric 补 provider | 采纳 | metric 只覆盖已发生流量,无法覆盖未观测 provider;strict 切换会把历史 silent fallback 变成硬拒绝 | §16.3/§21.4 改为 gateway 全量 coverage audit 前置 |
| TranslationMatrix 需要 outbound family fallback | 采纳 | `outbound_protocol=glm` 但 matrix 可能只声明 `to=openai`;需要 `ProtocolRegistry.family(glm)=openai` | §9 查询顺序增加 `(inbound, family(outbound), ...)` |
| Gemini `api_version` 漏进 path | 采纳 | 当前 Gemini adapter 用 `/{apiVersion}/models/...`,不是 query | §8 增加 `{api_version}` path 变量,§12 gemini path_prefix 改为空 |
| Responses Native/Compatible 语义被设计模糊 | 采纳 | 当前代码允许 stateless Responses compatible,只拒 stateful 字段 | §15.3 与 E2E 矩阵明确 `responses_native_required` |
| AttemptPlan 应明确 bake 还是重跑 resolver | 采纳 | 否则实施时会各自加字段,plan struct 膨胀 | §5.1 推荐 planner-time 产出 `*OutboundSpec` |
| `ResolvedApiType` 迁移期语义不清 | 采纳并修正推荐 | 不能简单等于 inbound;也不能总等于 `outbound_protocol`,否则 `glm_coding` 旧 adapter 会丢 path prefix | §5.1 定义为 `compat_api_type` 优先,否则 `outbound_protocol` |
| VendorPatchRegistry 不在数据流图里 | 采纳 | Zhipu/Azure body patch 必须在 translator 后、builder 注入 body 前执行 | §4.1 增加节点,§9.1 明确执行顺序 |
| `default_binding` 的 `explicitly_supports` 有歧义 | 采纳 | protocol+capability 会导致 default 永远无意义;capability-only 则必须承认是显式 fallback | §7.2 定义为 capability-only + protocol support,并要求审计 |
| 多 accepts entry 的 specificity 口径不清 | 采纳 | per-entry 计算会低估跨 entry 接受面 | §7.2 改为按 protocol/capability 并集计算 |
| path_prefix + path 拼接顺序应在 builder 章节重复 | 采纳 | §7.1 有一句,但 §11 才是实施入口 | §11 明确 `base_url + path_prefix + protocol.path_template` |
| ProtocolBindings 与 ApiTypes 并存存在半迁移黑洞 | 采纳并改变路线 | 长期双轨最容易让漏配、半迁移、fallback 语义混在一起 | 改为“兼容代码先行 + protocol-bindings-only 数据一次性 cutover”,§12/§16/§21 只保留离线 compiler/audit |
| count_tokens 到非 Anthropic provider 是典型修复 case | 采纳 | 当前 api_type 级匹配可能把 count_tokens 打出网关后 404;新设计可本地拒绝 | §15.4 与 E2E 矩阵新增 case |
| 立即改 CLAUDE.md / planner 注释 | 采纳为独立低风险事项 | 这两项是现状文档/注释不准,不依赖大设计落地 | 放入 §16.10 与验收前置项 |

---

文档结束。建议第一个落地 PR 只做兼容代码与观测字段:RequestContext 正交化、ProviderInfo `protocol_bindings[]` reader、BindingResolver 影子计算、publisher DTO/validator dry-run。不要在同一个 PR 里切生产数据。生产数据切换采用一次性 protocol-bindings-only cutover,前置条件是离线 compiler、全量 coverage audit、staging shadow compare、回滚 snapshot 都通过。


## 25. 2026-06-02 复盘:MiniMax tools 暴露的拆分粒度缺口

补充设计详见: `docs/2026-06-02-gateway-request-semantics-and-feature-capability-supplement.md`。

### 25.1 事件摘要

现象:

- MiniMax-M3 官方 OpenAI-compatible Chat API 支持 function tools。
- 纯聊天请求可通过当前网关转发成功。
- 请求体携带 `tools` / `tool_choice:auto` 时,当前网关返回:

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "unsupported_param",
    "param": "tools"
  }
}
```

结论:

> 这不是 OpenAI adapter 不会转发 tools,也不是 MiniMax 官方不支持 tools;这是当前网关在 routing policy 阶段把 MiniMax provider_id 视为未登记 provider,再因 `tools` 属于 high-risk param 而 fail-closed。

这个问题说明本文原设计虽然拆开了 `protocol/path/auth/translator`,但遗漏了同等重要的 **request feature / param capability** 粒度。`tools` 不是单纯的 coarse capability,也不是单纯的 OpenAI path 问题;它需要在 provider/binding 层表达为可验证的参数与特性契约。

### 25.2 完整链路证据

#### 25.2.1 入站 decoder 已正确保留 tools

OpenAI Chat 入口:

- `internal/ingress/decoder.go:20` `DecodeCompletionRequest` 把请求体解到 `model.StandardRequest`。
- `internal/model/standard.go:155` `StandardRequest.Tools` 保存 `tools`。
- `internal/model/standard.go:156` `StandardRequest.ToolChoice` 保存 `tool_choice`。
- `internal/ingress/decoder.go:137` `validateTools` 校验 `tools[]` 结构。
- `internal/ingress/decoder.go:145` `validateToolChoice` 校验 `tool_choice` 与 `tools[]` 一致性。
- `internal/ingress/decoder.go:403` `populateStdContext` 设置 `rc.HasToolCalls = len(rc.Std.Tools) > 0`。

Responses 入口:

- `internal/ingress/decoder_responses.go:42` 接收 `tool_choice`。
- `internal/ingress/decoder_responses.go:55` 接收 raw `tools`。
- `internal/ingress/decoder_responses.go:153` `parseAllResponsesTools` 保留 function 与 non-function tools。
- `internal/ingress/decoder_responses.go:168` 写入 `std.Tools`。
- `internal/ingress/decoder_responses.go:201` 写入 `rc.Hints.HasTools`。

因此,MiniMax tools 失败不是 decoder 丢字段。

#### 25.2.2 routing policy 在 adapter 之前拦截

`internal/routing/policy_filter.go`:

- `NewRequestPolicyFilter` 构造 request-time filter。
- `requestedParams` 从 `rc.Std` 推断请求参数需求。
- 看到 `std.Tools` 时加入 required param `tools`。
- 看到 `std.ToolChoice` 时加入 required param `tool_choice`。
- `inferredCapabilities` 根据 `rc.HasToolCalls` 推断 capability `tools`;若同时 `stream=true`,再推断 `streaming_tools`。
- `highRiskParams` 明确包含 `tools` / `tool_choice` / `response_format` / `reasoning_effort` / `stream_options`。
- `supportsRequiredParams(providerID)` 先查 `providercaps.Get(providerID)`。
- provider 不在 `providercaps` 时,若 required param 是 high-risk param,直接返回 false。

对应测试:

- `internal/routing/unknown_provider_failopen_repro_test.go` 固定了 unknown provider + `tools` / `tool_choice` 必须 reject。
- 同文件也固定了 known `openai` + `tools` 必须 allow。

dispatch 映射:

- `internal/dispatch/dispatch.go` 把 `ReasonParamNotSupported` 映射为 `model.ErrUnsupportedParam`。
- `internal/model/errors.go` 中 `ErrUnsupportedParam.Code = "unsupported_param"`。

因此用户看到的 `unsupported_param param=tools` 是 gateway admission 结果,不代表 upstream MiniMax 返回。

#### 25.2.3 OpenAI adapter 本身可转发 function tools

如果请求通过 routing 并进入 OpenAI outbound adapter:

- `internal/upstream/protocol/chat/openai.go:54` `BuildRequest` 调 `convert.StandardToOpenAI`。
- `internal/convert/openai.go` 保留 function tools。
- `internal/convert/openai.go` normalize 并保留 `tool_choice`。
- `internal/upstream/protocol/chat/openai.go` 构造 `/chat/completions` 请求。

因此,本案不是 adapter 不支持 tools。

### 25.3 当前 main 分支为什么纯 chat 能用、tools 不能用

main 分支有两套互相独立的机制:

| 机制 | 依据 | MiniMax 纯 chat | MiniMax tools |
|---|---|---:|---:|
| 转发适配 | provider `api_type=openai` -> OpenAI adapter | 可以 | 如果能到 adapter,理论上可以 |
| 参数能力门禁 | `ProviderID` -> `internal/providercaps` | 低风险参数 fail-open | `tools` high-risk,provider_id 未登记则 fail-closed |

纯聊天请求只包含 `model/messages` 等低风险字段。未知 provider 对低风险字段保留 legacy fail-open,所以 MiniMax 可以通过通用 OpenAI-compatible path 工作。

带 `tools` 的请求触发 high-risk param gate。当前 `internal/providercaps/openai_compatible.go` 登记了 `deepseek/kimi/hunyuan/qwen/cohere/mistral/groq/doubao/zhipu/azure`,但没有 `minimax`。因此 `providercaps.Get("minimax")` miss,请求被 gateway 拦截。

这说明 main 分支对 MiniMax 的状态是:

> 已具备基础 OpenAI-compatible chat 转发能力;未完整适配 MiniMax provider 的参数能力,尤其是 `tools/tool_choice`。

### 25.4 当前 protocol_bindings 分支为什么仍会漏

当前分支新增了:

- `ProviderInfo.ProtocolBindings`
- `BindingResolver`
- `OutboundSpec`
- `rc.Capability`
- `rc.RequestContract`
- `bindingspec` 的 outbound protocol/path/auth/translator 枚举

但 `RequestPolicyFilter` 仍在 binding resolution 之前执行:

1. `RequestPolicyFilter` 按 route/provider_id 做 param/capability gate。
2. 之后 planner 才调用 `resolveProtocolBinding`。
3. `resolveProtocolBinding` 才能知道 provider 的 `outbound_protocol=openai` 与 adapter bundle。

结果是:

> 即使 provider 的 `protocol_bindings` 已声明 `outbound_protocol=openai`,param gate 仍然只看 provider_id 是否在 `providercaps` 静态表里。binding 信息没有参与 `tools/tool_choice` 支持判断。

也就是说,本文的拆分目前只覆盖了:

- inbound protocol
- request contract
- coarse capability(`chat/embeddings/rerank/count_tokens`)
- outbound protocol
- path prefix
- auth scheme
- translator

但没有覆盖:

- request features: `tools`, `streaming_tools`, `vision`, `json_mode`, `reasoning`
- request params: `tools`, `tool_choice`, `response_format`, `stream_options`, `reasoning_effort`
- param value constraints:例如 `tool_choice` 是否只支持 `auto/none`
- feature constraints:例如 provider 是否支持 `stream + tools`

这是本设计的真实粒度缺口。

### 25.5 为什么这个缺口会漏掉

根因不是“忘了 MiniMax”,而是抽象层误判:

1. **把 `capability` 设计成 coarse capability**
   - 本文把 `capability` 收敛为 `chat/embeddings/rerank/count_tokens`。
   - 这有利于 protocol path 选择,但无法表达 chat 内部的高风险 request feature。
   - `tools` 被留在旧的 route capability / providercaps 体系里。

2. **把 provider acceptance 与 protocol feasibility 混在一起**
   - `protocol_bindings` 回答“这个 provider 能否用某 outbound protocol/path/auth/translator 服务当前 coarse request”。
   - 但没有回答“这个 binding 是否支持当前请求携带的参数与特性”。

3. **`providercaps` 仍按 provider_id 静态登记**
   - main 的目标曾写过“新增 OpenAI-compatible vendor 可零代码改动,配置 `api_type=openai` 即可”。
   - 实际上 `providercaps` 没有按 `api_type=openai` 继承参数能力,导致新增 provider 的基础 chat 可用,high-risk params 被拒。

4. **filter 顺序不允许 binding 参与 admission**
   - 当前 `RequestPolicyFilter` 在 `resolveProtocolBinding` 前运行。
   - 因此即使新分支有 binding 数据,也无法用于 param gate。

这就是“就这么个东西还能漏了”的具体原因:我们拆的是协议出站面,没有同时把 chat 内部的参数/特性能力纳入 binding 契约与 admission 顺序。

### 25.6 修复目标

修复后必须满足:

1. 官方 OpenAI-compatible provider 只要配置声明为 OpenAI-compatible 且明确支持 tools,不需要改 Go 代码即可放行 `tools`。
2. 未声明或明确不支持 tools 的 provider 仍然 fail-closed。
3. `model/route capability` 与 `provider/binding param capability` 同时参与判断,且错误原因可区分。
4. `tools` 与 `tool_choice` 不再被单一布尔值粗暴表达,至少支持 value-level 与 stream 约束。
5. admindebug / DecisionTrace 能解释最终 effective capabilities/params 来自哪里。

### 25.7 短期修复(main 分支止血)

适用于先让 MiniMax-M3 function tools 工作。

#### 25.7.1 代码:新增 MiniMax providercaps

新增 `internal/providercaps/minimax.go` 或在 `openai_compatible.go` 登记 MiniMax。建议使用保守参数集,不要直接复用完整 `openAIBaseSupportedParams`,除非逐项核对 MiniMax 官网。

示例:

```go
package providercaps

var minimaxSupportedParams = []string{
	"model",
	"messages",
	"max_tokens",
	"temperature",
	"top_p",
	"stream",
	"stop",
	"tools",
	"tool_choice",
}

var minimaxUnsupportedParams = []string{
	"response_format",
	"stream_options",
	"reasoning_effort",
	"logprobs",
	"top_logprobs",
	"logit_bias",
	"n",
	"seed",
	"frequency_penalty",
	"presence_penalty",
	"user",
	"top_k",
	"thinking",
	"thinking_budget",
	"safety_settings",
}

func init() {
	Register(Capabilities{
		ID:                        "minimax",
		DisplayName:               "MiniMax",
		UpstreamProtocol:          ProtocolOpenAI,
		SupportedInboundProtocols: []string{ProtocolOpenAI},
		SupportedOpenAIParams:     minimaxSupportedParams,
		UnsupportedOpenAIParams:   minimaxUnsupportedParams,
	})
}
```

注意: `ID` 必须与生产 `ModelRoute.ProviderID` 一致。

#### 25.7.2 配置:模型/路由 capability 加 tools

MiniMax-M3 对应 route 必须包含:

```json
"capabilities": ["chat", "tools"]
```

如未验证 stream + tools,先加 opt-out:

```json
"capabilities": ["chat", "tools", "no_streaming_tools"]
```

#### 25.7.3 配置:main 仍走 api_type=openai

MiniMax 如果使用官方 OpenAI-compatible endpoint,main 分支 provider 配置继续用:

```json
"api_type": "openai"
```

或:

```json
"api_types": ["openai"]
```

#### 25.7.4 测试

必须增加:

- `provider_id=minimax` + `tools` + `tool_choice:auto` 不触发 `unsupported_param`。
- `provider_id=minimax` + route 缺 `tools` capability -> `capability_not_supported`。
- unknown provider + `tools` 仍 -> `unsupported_param`。
- MiniMax unsupported param 按预期拒绝。
- `convert.StandardToOpenAI` fixture 保留 `tools/tool_choice`。

### 25.8 中期修复:MiniMax 官网 contract 适配

短期登记只能说明“不被网关拦截”。要保证适配官网参数、接口、返回字段,必须建立 MiniMax contract 测试。

建议新增:

- `docs/provider-contracts/minimax-openai-chat.md`
- `internal/upstream/protocol/chat/minimax_contract_test.go`
- `internal/upstream/protocol/chat/testdata/minimax_chat_tools_response.json`
- `internal/upstream/protocol/chat/testdata/minimax_chat_tools_stream.sse`

覆盖:

- endpoint/path/auth 是否符合官网。
- `tools` schema 是否按官网传递。
- `tool_choice` 支持哪些值: `auto/none/required/named_function` 必须逐项确认。
- `stream + tools` 是否支持。
- `max_tokens` vs `max_completion_tokens` 字段名。
- non-stream response 的 `choices[].message.tool_calls/finish_reason/usage`。
- stream response 的 `choices[].delta.tool_calls/finish_reason`。
- MiniMax error envelope。

### 25.9 长期修复:把 param/features 纳入 binding 或 runtime provider config

#### 25.9.1 provider param capability 从静态表迁出

`providercaps` 不应只按 Go 代码硬编码 provider_id。推荐支持 runtime 数据:

```json
{
  "id": "minimax",
  "api_types": ["openai"],
  "param_capabilities": {
    "supported": ["model", "messages", "max_tokens", "temperature", "top_p", "stream", "tools", "tool_choice"],
    "unsupported": ["response_format", "reasoning_effort", "stream_options"],
    "constraints": {
      "tool_choice": ["auto", "none"],
      "streaming_tools": false
    }
  }
}
```

没有 runtime override 时,可按 `api_type` / `outbound_protocol` 继承保守模板,但不能默认继承完整 OpenAI 参数集。

#### 25.9.2 protocol_bindings 增加 param/features

建议扩展 binding:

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
  "translator_key": "standard_to_openai",
  "supported_params": ["tools", "tool_choice"],
  "unsupported_params": ["response_format", "reasoning_effort"],
  "feature_constraints": {
    "tool_choice": ["auto", "none"],
    "streaming_tools": false
  }
}
```

这可以让 admission 基于最终 candidate binding 判断,而不是基于 provider_id 静态表。

#### 25.9.3 调整 planner 顺序

当前顺序:

```text
route candidates -> RequestPolicyFilter(provider_id/providercaps) -> resolveProtocolBinding -> OutboundSpec
```

目标顺序:

```text
route candidates -> resolve candidate bindings -> binding/provider param-feature gate -> key selection -> OutboundSpec
```

或者让 `RequestPolicyFilter` 持有 `ProviderSnapshot`,在每个 route 上先解析可用 binding,再按 binding effective params/features 判断。

#### 25.9.4 effective capability 计算

route effective capabilities 不应只等于 model catalog capabilities。目标:

```text
effective = model capability ∩ route override ∩ provider/binding feature capability
```

并在 admindebug 暴露:

- model declared capabilities
- route declared capabilities
- binding supported params/features
- provider param capabilities
- final effective capabilities
- reject reason source

### 25.10 防复发验收用例

新增以下测试矩阵:

| Case | 输入 | 期望 |
|---|---|---|
| Dynamic OpenAI-compatible provider + tools | provider_id 不在静态表,但 binding/outbound=openai 且声明支持 tools | 不因 provider_id 未注册而 `unsupported_param` |
| Unknown provider + tools | 无 api_type/binding/param capability | 继续 fail-closed `unsupported_param` |
| Route 缺 tools | provider 支持 tools,route capabilities 缺 tools | `capability_not_supported` |
| Binding 缺 tools | route 有 tools,binding/provider 不支持 tools | `unsupported_param` 或更精确 `binding_param_unsupported` |
| MiniMax tool_choice value | `auto/none/required/named` | 按官网支持集通过或拒绝 |
| Stream tools | `stream=true + tools` | 未验证时 `no_streaming_tools` 拒绝;验证后通过 |

### 25.11 文档结论

本文原设计的 `protocol_bindings[]` 是必要的,但不是完整的 capability system。它解决了“用哪个协议/路径/auth/translator 发出请求”,没有解决“这个 provider/binding 对 chat 内部哪些高风险参数和 request features 负责”。MiniMax tools 问题证明,只拆 protocol binding 还不够。

后续设计必须把 `tools/tool_choice/streaming_tools/json_mode/reasoning/vision` 等 request features 与 `supported_params/unsupported_params/value_constraints` 纳入 provider/binding runtime contract。否则任何新 OpenAI-compatible provider 都可能出现同类问题:纯 chat 可用,一旦带 high-risk param 就被 gateway 自己拦截。

## 26. 2026-06-02 补充:兼容与适配治理新基线

Binding-based routing 只解决“用哪个协议/路径/auth/translator 发出请求”的基础执行契约。后续转发站最容易出问题的兼容和适配问题,统一按以下新基线推进:

- `docs/2026-06-02-llm-compatibility-adaptation-governance-plan.md`

该文档明确新增 provider/model 时不默认新增厂商 adapter,而是按以下流程治理:

```text
1. 判断 wire protocol
2. 选择 base adapter
3. 组合 base profile + provider extension profile
4. 配置 request/response field disposition
5. 配置 param value/combination constraints
6. 跑 conformance fixture
7. 通过后上线
```

因此本文的 `protocol_bindings[]` 后续应与 capability/profile、FieldDisposition evidence、translator capability gate、StandardEvent/StreamParserSession、conformance fixture matrix 共同构成完整协议治理体系。
