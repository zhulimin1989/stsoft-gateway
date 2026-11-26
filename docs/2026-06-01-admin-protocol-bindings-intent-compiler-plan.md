# Admin Protocol Bindings Intent Compiler Plan

- 日期: 2026-06-01
- 状态: Draft
- 关联:
  - `docs/2026-05-27-binding-based-routing-redesign.md`
  - gateway: `/mnt/d/github/tokenplatform-gateway`
  - publisher: `/mnt/d/github/tokenplatform-publisher`
  - admin: `/mnt/d/github/codesphere-admin`
  - billing/admin-sync: `/mnt/d/github/codesphere-billing`

## 1. 摘要

Binding-based routing 的工程方向是正确的: gateway 运行时需要显式 `protocol_bindings[]`,用于消除 `api_types[]` silent fallback、adapter URL/Auth 硬编码、跨协议转换不可观测等问题。

但 `protocol_bindings[]` 不应成为运营侧主配置。如果直接让运营维护 `accepts[].protocol`、`request_contract`、`outbound_protocol`、`translator`、`compat_api_type`、`priority` 等 code-bound 字段,会把 gateway 代码实现细节转嫁给运营,导致配置复杂度和排障成本显著上升。

本方案建议引入:

```text
Admin 运营意图配置
  ProviderIntent / EndpointVariant / Exposure / ModelRouteIntent
        |
        v
Admin/Billing Compiler
  ProviderInfo v2 + protocol_bindings[]
  KeyPool
  ModelCatalog
  ModelRoute
  compile_manifest
        |
        v
Publisher
  schema/dry-run/strict validation
        |
        v
Gateway RuntimeSnapshot
  CompiledProvider / BindingIndex / OutboundSpec
```

核心原则:

> `protocol_bindings[]` 是 gateway runtime contract,不是运营主配置。运营只维护 provider profile、endpoint variant、exposure、models、keys、limits;底层 binding 由 compiler 生成。

### 1.1 给 Admin 开发的结论版

Admin 侧为什么要改:

- gateway 要从“provider 只声明 `api_types[]` 标签”升级为“provider 明确声明可执行的协议 binding”。
- 这样才能解决当前 provider 路由里的 silent fallback、URL/path/auth 硬编码、跨协议转换不可观测、Responses native/compatible 混淆、count_tokens/embeddings 等 capability 误路由问题。
- 但底层 `protocol_bindings[]` 是 gateway 代码契约,字段强绑定 decoder / protocol registry / translation matrix,不适合运营直接维护。
- 因此 admin 要改成“运营意图表单 + 编译预览 + 发布编译产物”的模式。

Admin 最终要让运营配置什么:

- 选 provider profile:例如 `openai_compatible` / `zhipu_glm` / `azure_openai` / `anthropic_official` / `gemini_official`。
- 选 endpoint variant:例如 `standard` / `coding` / `responses_native` / `deployment`。
- 选 exposure:例如“OpenAI Chat Completions”“OpenAI Embeddings”“OpenAI Responses”“Anthropic Messages”。
- 填业务字段:Base URL、API Key、模型白名单、上游模型别名、权重、限流、启停。
- 看只读编译预览:即将生成哪些 binding、最终打到哪个上游 path、哪些模型受影响、有无配置风险。

Admin 不让运营配置什么:

- `request_contract`
- `outbound_protocol`
- `translator`
- `compat_api_type`
- binding `priority`
- `default_protocol_binding`
- `auth_scheme`
- `path_template`

这些字段由 admin/billing compiler 根据 profile 模板生成,再交给 publisher/gateway 校验。

### 1.2 问题到改造的闭环

| 网关要解决的问题 | Gateway/Publisher 改造 | Admin 需要承接的配置方式 |
|---|---|---|
| `api_types[]` 只有粗粒度协议标签,不能表达 capability/path/auth/translator | gateway 引入 `protocol_bindings[]`、BindingResolver、ProtocolRegistry、TranslationMatrix | admin 不能再只暴露 `sdkType`;要暴露 provider profile + endpoint variant + exposure |
| `ApiTypes[0]` silent fallback 让错配不显性 | gateway 去掉隐式 fallback,provider miss 返回明确错误;publisher 支持 v2 strict | admin 必须在保存前 compile preview,提前发现“未启用 OpenAI Chat exposure”等问题 |
| adapter 内硬编码 URL/Auth/path | gateway 由 binding + ProtocolRegistry + AuthSchemes 生成 outbound request | admin 只维护裸 `baseUrl`;`path_prefix/auth_scheme/path_template` 由 profile 生成 |
| Responses native/compatible 语义不同 | gateway 用 request_contract + binding 区分 native 与 compatible | admin exposure 明确区分“OpenAI Responses Native”和普通 OpenAI Chat |
| embeddings/rerank/count_tokens 容易走错 provider | gateway 将 capability 作为独立校验维度 | admin exposure 显式选择能力,不靠模型名或 sdkType 猜 |
| 运营直接维护底层 binding 会复杂且易错 | publisher 接收编译后的 `protocol_bindings[]`;gateway 做最终 validator | admin 只提供 intent 表单和只读 binding 预览 |

### 1.3 推荐开发顺序

Admin 开发拿到本文后,建议按这个顺序做:

1. **先做只读 preview**:不改发布行为,从现有 Channel 数据推导 ProviderIntent,展示将生成的 bindings 和 warnings。
2. **再改 Channel 表单**:新增 provider profile、endpoint variant、exposures,保留 legacy `sdkType` 兼容。
3. **再接 publisher dual payload**:billing 发布 legacy `api_type` 的同时附带 `protocol_bindings[]` shadow payload。
4. **最后 strict cutover**:gateway/publisher 都支持 v2 strict 后,admin 禁止 legacy `sdkType/api_type` 路径。

这样改是合理的,因为每一步都能 dry-run/preview/回滚,不会把 gateway 的大重构一次性压到 admin 表单上。

## 2. 当前现状

### 2.1 Gateway

当前 gateway 运行时仍以 `api_types[]` 为主:

- `internal/configsync/types.go` 的 `ProviderInfo` 仍只有 `ApiTypes []string`,尚未真正接入 `ProtocolBindings`。
- provider 校验、precheck、planner、adapter resolver 仍依赖 `api_types` / `providerprofile` / `ResolvedApiType`。
- `internal/bindingspec/spec.go` 已经准备了 code-bound 枚举:
  - inbound protocol: `openai` / `responses` / `anthropic` / `gemini` / `glm` / `glm_coding`
  - capability: `chat` / `embeddings` / `rerank` / `count_tokens`
  - request contract: `chat_completions` / `responses` / `anthropic_messages` / ...
  - outbound protocol: `openai` / `openai_responses` / `anthropic` / `gemini` / `glm` / `glm_coding` / ...
  - auth scheme: `bearer` / `x-api-key` / `azure-key` / `google-key` / `jwt-or-bearer`
  - translator: `passthrough` / `standard_to_openai` / ...

这些枚举可以作为 admin/compiler 的权威输入,但不应由运营自由填写。

### 2.2 Publisher

publisher 已经部分具备 v2 provider contract 形状:

- `internal/types/protocol_binding.go` 已有 `ProtocolBinding` / `ProtocolBindingAccept`。
- `internal/types/dataplane.go` 的 `ProviderInfo` 已有:
  - `ProtocolBindings []ProtocolBinding`
  - `DefaultProtocolBinding string`
- `internal/api/requests.go` 的 `ProviderInfoRequest` 已能接收并透传 `protocol_bindings[]`。

但当前主路径仍是 v1:

- `internal/publisher/provider_validate.go` 仍强制 `ApiTypes` 非空。
- `CurrentProviderInfoSchemaVersion` 仍是 1。
- 还没有明确的 schema mode:
  - `legacy_accept`
  - `dual_accept_shadow`
  - `protocol_bindings_only_strict`
- strict 阶段还不能明确拒绝 legacy `api_type/api_types` presence。

### 2.3 Codesphere Admin / Billing

当前 admin 前端 Channel 页面维护的是:

- `provider`
- `sdkType`
- `baseUrl`
- `apiKey`
- `models`
- `modelConfigs`
- `priority`
- `weight`
- `maxRpm`
- `maxTpm`

关键文件:

- admin 前端: `apps/admin/src/pages/Channels/index.tsx`
- admin API 代理: `apps/api/src/admin/admin.service.ts`
- billing 内部 client: `apps/api/src/billing/billing-internal.client.ts`
- billing Channel 表: `/mnt/d/github/codesphere-billing/apps/api/prisma/schema.prisma`
- billing ChannelService: `/mnt/d/github/codesphere-billing/apps/api/src/channel/channel.service.ts`
- billing PublisherSyncService: `/mnt/d/github/codesphere-billing/apps/api/src/publisher/publisher-sync.service.ts`

当前发布逻辑:

- `PublisherSyncService.syncOpsTopology()` 从 `Channel` 表生成 provider/keypool/model route。
- `buildProvider()` 按 `provider` 字符串分组,取第一条 channel 的 `baseUrl` / `sdkType`,生成 legacy `api_type` / `auth_type`。
- `apiTypeFor()` 通过 provider 名或 `sdkType` 推断 `openai` / `anthropic` / `gemini` / `glm` / `doubao` / `azure`。
- `buildKeyPool()` 把每个 channel 当作 keypool entry。
- `syncModelRoute()` 通过 `channel.models` 生成 `model -> provider` route。

当前最大结构性问题:

> `Channel` 同时承担 provider endpoint、credential/key、model route hint 三种角色。binding-based routing 后,如果继续在 Channel 上叠加底层 binding 字段,复杂度会进一步放大。

## 3. 复杂度风险

如果直接暴露 `protocol_bindings[]` 给运营,会出现以下风险:

| 风险 | 说明 |
|---|---|
| 字段偏代码实现 | `request_contract`、`translator`、`compat_api_type` 是 gateway registry key,不是业务语言 |
| 组合空间爆炸 | `inbound_protocol x capability x request_contract x outbound_protocol x translator x model` 组合太多 |
| 跨表一致性难维护 | Provider、ModelCatalog、RouteConfig、KeyPool、ProtocolRegistry、TranslationMatrix 都要对齐 |
| priority 难解释 | `priority`、specificity、policy preference、default binding 叠加后,运营很难预测最终选中 |
| 迁移字段危险 | `compat_api_type` 填错会复活 legacy fallback 风险 |
| model 约束重复 | `accepts[].models` 容易与 ModelCatalog / RouteConfig 漂移 |
| URL 规则细节外泄 | `base_url` 与 `path_prefix` 不得折叠,否则影响 CB scope key,不应靠运营记忆 |

因此需要把运营主配置与 gateway runtime contract 分层。

## 4. 目标架构

### 4.1 数据分层

```text
运营主配置
  ProviderIntent
  EndpointVariant
  Exposure
  ModelRouteIntent
        |
        v
编译产物
  ProviderInfo v2 with protocol_bindings[]
  KeyPool
  ModelCatalog
  ModelRoute
  compile_manifest
        |
        v
网关运行时
  RuntimeSnapshot
  CompiledProvider
  BindingIndex
  OutboundSpec
```

### 4.2 字段边界

运营可以编辑:

- `providerGroupId`
- `providerProfile`
- `endpointVariant`
- `exposures`
- `baseUrl`
- `apiKey`
- `models`
- `upstreamModelId`
- `priority` / `weight` / RPM / TPM
- status / remark

运营不应直接编辑:

- `accepts[].protocol`
- `accepts[].capabilities`
- `accepts[].request_contract`
- `outbound_protocol`
- `auth_scheme`
- `translator`
- `vendor_patches`
- `compat_api_type`
- binding-level `priority`
- `default_protocol_binding`

这些 code-bound 字段由 compiler 根据 profile 模板生成。

## 5. Admin 数据模型建议

### 5.1 P0: 扩展现有 Channel

短期不强制拆表,在现有 Channel 基础上增加 intent 字段:

```ts
type ChannelIntent = {
  id: string;

  // existing
  provider: string;
  baseUrl: string;
  apiKey: string;
  models: string[];
  modelConfigs?: Record<string, PerModelConfig>;
  priority: number;
  weight: number;
  maxRpm?: number;
  maxTpm?: number;

  // new intent fields
  providerGroupId?: string;
  providerProfile?: string;
  endpointVariant?: string;
  exposures?: string[];
};
```

兼容策略:

- `providerGroupId` 缺失时,临时用当前 `providerId(provider)` 推导。
- `providerProfile` 缺失时,由 legacy `sdkType` 映射。
- `endpointVariant` 缺失时默认为 `standard`。
- `exposures` 缺失时使用 profile 默认 exposure。

### 5.2 P1: 正规化拆表

如果后续复杂度继续上升,建议拆为:

```ts
type UpstreamProviderEndpoint = {
  id: string;                 // gateway provider_id
  name: string;
  providerProfile: string;    // zhipu_glm / openai_official / azure_openai
  baseUrl: string;
  status: 'active' | 'disabled';
  keyStrategy: 'weight' | 'priority';
  endpointVariants: EndpointIntent[];
};

type UpstreamCredential = {
  id: string;                 // key_id
  providerEndpointId: string;
  alias: string;
  apiKeyCiphertext: string;
  allowedModels: string[];
  priority: number;
  weight: number;
  rpmLimit?: number;
  tpmLimit?: number;
};
```

P1 拆表不是 P0 必需项。P0 应优先完成 compiler / preview / shadow publish。

## 6. Provider Profile 模板

建议在 billing/admin-sync 中新增 `ProviderProfileRegistry`,首版可以硬编码在 TypeScript 中,后续由 gateway 导出 manifest。

示例:

```ts
const providerProfiles = {
  zhipu_glm: {
    authScheme: 'jwt-or-bearer',
    variants: {
      standard: {
        outboundProtocol: 'glm',
        pathPrefix: '/api/paas/v4',
        defaultExposures: [
          'openai.chat',
          'openai.embeddings',
          'glm.chat',
          'glm.embeddings',
        ],
      },
      coding: {
        outboundProtocol: 'glm_coding',
        pathPrefix: '/api/coding/paas/v4',
        defaultExposures: [
          'openai.chat',
          'glm_coding.chat',
        ],
      },
    },
  },

  openai_compatible: {
    authScheme: 'bearer',
    variants: {
      standard: {
        outboundProtocol: 'openai',
        pathPrefix: '/v1',
        defaultExposures: [
          'openai.chat',
          'openai.embeddings',
          'openai.rerank',
        ],
      },
      responses_native: {
        outboundProtocol: 'openai_responses',
        pathPrefix: '/v1',
        defaultExposures: ['responses.chat'],
      },
    },
  },

  azure_openai: {
    authScheme: 'azure-key',
    variants: {
      deployment: {
        outboundProtocol: 'azure_openai',
        pathPrefix: '',
        defaultExposures: [
          'openai.chat',
          'openai.embeddings',
        ],
      },
    },
  },
};
```

Exposure 映射:

```ts
const exposureMap = {
  'openai.chat': {
    protocol: 'openai',
    capability: 'chat',
    requestContract: 'chat_completions',
  },
  'openai.embeddings': {
    protocol: 'openai',
    capability: 'embeddings',
    requestContract: 'embeddings',
  },
  'responses.chat': {
    protocol: 'responses',
    capability: 'chat',
    requestContract: 'responses',
  },
  'anthropic.messages': {
    protocol: 'anthropic',
    capability: 'chat',
    requestContract: 'anthropic_messages',
  },
};
```

注意: capability 命名必须与 gateway `internal/bindingspec/spec.go` 对齐,当前为 `embeddings`,不是早期文档中的 `embed`。

## 7. ProtocolBinding Compiler

### 7.1 输入

```ts
type ProviderIntent = {
  providerId: string;
  displayName: string;
  baseUrl: string;
  status: 'active' | 'disabled';
  keyStrategy: 'weight' | 'priority';
  channels: Array<{
    channelId: string;
    providerProfile: string;
    endpointVariant: string;
    exposures: string[];
    models: string[];
    priority: number;
    weight: number;
  }>;
};
```

### 7.2 输出

```ts
type CompileResult = {
  provider: PublisherProviderV2;
  manifest: CompileManifest;
  warnings: CompileWarning[];
  errors: CompileError[];
};
```

### 7.3 编译规则

1. 按 `providerGroupId` 分组;短期没有该字段时继续用 `providerId(provider)`。
2. 校验同一 provider group 下 `baseUrl` 是否一致;不一致必须 dry-run 报错或拆 provider。
3. 由 `providerProfile + endpointVariant + exposures` 生成 binding。
4. 如果同 provider 内多个 endpoint variant 都接受同一 `(protocol, capability, request_contract)`,用 `channel.models` 自动生成 model-specific binding,避免 ambiguous。
5. binding priority 由 compiler 生成:
   - native > explicit compatible > generic compatible
   - endpoint-specific > wildcard
   - model-specific > wildcard
6. 默认不生成 `default_protocol_binding`。
7. 输出 `compile_manifest`,记录每条 binding 来自哪个 channel/profile/exposure。

### 7.4 示例输出

```json
{
  "schema_version": 2,
  "id": "zhipu-prod",
  "code": "zhipu-prod",
  "name": "Zhipu",
  "base_url": "https://open.bigmodel.cn",
  "status": "active",
  "key_strategy": "weight",
  "protocol_bindings": [
    {
      "name": "standard-openai-chat",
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
      "auth_scheme": "jwt-or-bearer",
      "compat_api_type": "glm"
    },
    {
      "name": "coding-openai-chat",
      "priority": 110,
      "accepts": [
        {
          "protocol": "openai",
          "capabilities": ["chat"],
          "request_contract": "chat_completions",
          "models": ["glm-4-coding"]
        }
      ],
      "outbound_protocol": "glm_coding",
      "path_prefix": "/api/coding/paas/v4",
      "auth_scheme": "jwt-or-bearer",
      "compat_api_type": "glm_coding"
    }
  ]
}
```

## 8. Billing / Admin-Sync 改造

### 8.1 PublisherSyncService

当前 `buildProvider()`:

```ts
private buildProvider(providerId: string, channels: Channel[]): PublisherProvider {
  const first = channels[0];
  const hasActive = channels.some((ch) => ch.isActive && ch.status === 'active');
  return {
    id: providerId,
    code: providerId,
    name: first.provider || providerId,
    base_url: first.baseUrl,
    api_type: this.apiTypeFor(providerId, first.sdkType),
    auth_type: this.authTypeFor(providerId, first.sdkType),
    status: hasActive ? 'active' : 'disabled',
    key_strategy: 'weight',
  };
}
```

目标:

```ts
private buildProviderV2(providerId: string, channels: Channel[]): PublisherProvider {
  const intent = this.compileProviderIntent(providerId, channels);
  const compiled = this.protocolBindingCompiler.compile(intent);

  return {
    schema_version: 2,
    id: providerId,
    code: providerId,
    name: intent.displayName,
    base_url: intent.baseUrl,
    status: intent.hasActive ? 'active' : 'disabled',
    key_strategy: 'weight',
    protocol_bindings: compiled.protocolBindings,
    compiled_from: compiled.manifest,
  };
}
```

迁移期可以同时输出 legacy 和 v2:

```ts
{
  id,
  code,
  name,
  base_url,
  status,
  key_strategy,

  // legacy, dual_accept_shadow 阶段保留
  api_type,
  auth_type,

  // v2 shadow
  protocol_bindings,
}
```

### 8.2 KeyPool 和 ModelRoute

这两块可基本保持现状:

- `buildKeyPool()` 仍把每个 channel 作为 key pool entry。
- `allowed_models` 仍来自 `channel.models`。
- `priority/weight/rpm/tpm` 仍来自 channel。
- `syncModelRoute()` 仍按 model 生成 provider route。

但需要修正:

1. `upstreamModelFor()` 目前读取 `upstreamModel` / `upstream_model` / `model`,而前端和 validator 使用 `upstreamModelId`;应统一支持 `upstreamModelId`,否则上游别名不会进入 `PublisherModelRoute.upstream_model`。
2. 同 provider 多 endpoint variant 的歧义应通过 compiler 生成 model-specific binding 解决,不靠 route 层猜。

### 8.3 新增 Preview / Validate API

建议在 billing admin controller 增加:

```text
GET  /admin/channel-profiles
POST /admin/channels/:id/compile-preview
POST /admin/channels/compile-preview
POST /admin/publisher-sync-jobs/validate-topology
POST /admin/publisher-sync-jobs/replay?mode=protocol_bindings_shadow
```

Preview 响应:

```json
{
  "ok": true,
  "provider_id": "zhipu-prod",
  "profile": "zhipu_glm",
  "generated_bindings": [
    {
      "name": "standard-openai-chat",
      "from": "OpenAI Chat Completions",
      "to": "Zhipu GLM standard",
      "models": ["*"],
      "path": "https://open.bigmodel.cn/api/paas/v4/chat/completions"
    }
  ],
  "warnings": []
}
```

错误应业务化:

```json
{
  "ok": false,
  "errors": [
    {
      "field": "endpointVariant",
      "code": "exposure_not_supported",
      "message": "Zhipu coding endpoint 不支持 embeddings,请改用 standard endpoint 或移除 OpenAI Embeddings exposure"
    }
  ]
}
```

## 9. Publisher 改造

### 9.1 TypeScript Client 类型

`/mnt/d/github/codesphere-billing/apps/api/src/publisher/publisher.types.ts` 的 `PublisherProvider` 需要支持 v2:

```ts
export interface PublisherProtocolBindingAccept {
  protocol: string;
  capabilities: string[];
  request_contract?: string;
  models?: string[];
}

export interface PublisherProtocolBinding {
  name: string;
  priority?: number;
  accepts: PublisherProtocolBindingAccept[];
  outbound_protocol: string;
  path_prefix?: string;
  auth_scheme?: string;
  compat_api_type?: string;
}

export interface PublisherProvider {
  schema_version?: number;
  id: string;
  code: string;
  name: string;
  base_url: string;
  status: 'active' | 'disabled';
  key_strategy?: 'priority' | 'weight' | '';

  // legacy
  api_type?: string;
  api_types?: string[];
  auth_type?: string;

  // v2
  protocol_bindings?: PublisherProtocolBinding[];
  default_protocol_binding?: string;
}
```

### 9.2 Go Publisher

publisher Go 侧需要:

- 增加 provider schema mode:
  - `legacy_accept`
  - `dual_accept_shadow`
  - `protocol_bindings_only_strict`
- `validateProviderInfo()` 按 mode 校验:
  - legacy: 继续要求 `api_types`
  - dual: `api_types` 或 `protocol_bindings` 至少一个;对 `protocol_bindings` 做结构校验
  - strict: `protocol_bindings` 必填;出现 `api_type/api_types` 明确 400
- strict 阶段不能靠删除 DTO 字段实现,因为当前 JSON decode 默认会忽略未知字段;必须保留 legacy field presence detector。
- 结构校验只做通用规则,不锁死 gateway enum:
  - binding name 唯一
  - accepts 非空
  - protocol 非空
  - capabilities 非空
  - outbound_protocol 非空
  - default_protocol_binding 引用存在

Gateway enum / registry 校验仍由 gateway loader/snapshot validator 最终执行。

## 10. Gateway 前置改造

Admin strict cutover 前,gateway 至少需要:

- `ProviderInfo` 增加 `ProtocolBindings` / `DefaultProtocolBinding`。
- v1/v2 schema dual-read。
- provider `protocol_bindings[]` validator。
- binding shadow resolver。
- `bindingspec` 导出 JSON manifest,供 admin/compiler 使用。
- DecisionTrace / admindebug 暴露:
  - `binding_name`
  - `inbound_protocol`
  - `request_contract`
  - `capability`
  - `outbound_protocol`
  - `binding_reject_reason`

P0 可以不切主路径,只做 shadow compare。

## 11. Admin 前端改造

`apps/admin/src/pages/Channels/index.tsx` 当前字段:

- 供应商 `provider`
- 端点协议 `sdkType`
- Base URL
- API Key
- models
- per-model config

目标 UI:

### 11.1 Provider Profile

选择项:

- OpenAI 官方
- OpenAI 兼容
- Anthropic 官方
- Gemini 官方
- Zhipu GLM
- Azure OpenAI
- Doubao Ark
- Cohere v2

### 11.2 Endpoint Variant

根据 profile 动态显示:

- `standard`
- `coding`
- `responses_native`
- `deployment`

### 11.3 Exposures

多选:

- OpenAI Chat Completions
- OpenAI Embeddings
- OpenAI Responses
- Anthropic Messages
- Gemini Native
- GLM Native

### 11.4 编译预览

保存前展示:

- 将生成哪些 binding
- 每条 binding 的入口协议/能力
- 最终 upstream path
- 是否 model-specific
- warnings/errors

编译后的 binding JSON 只读展示,不允许普通运营编辑。

### 11.5 Legacy sdkType

`sdkType` 可短期保留为 legacy advanced 字段:

- 新 UI 根据 `providerProfile + endpointVariant` 自动派生。
- 普通模式隐藏。
- 迁移完成后删除或只保留在 debug 面板。

## 12. 分阶段落地

### Phase 0: Shadow Compiler, 不改发布结果

- 在 billing 增加 `ProtocolBindingCompiler`。
- 用当前 `provider + sdkType + baseUrl + models` 推导 ProviderIntent。
- 新增 compile preview API。
- 记录 compile gap:
  - mixed baseUrl
  - unknown sdkType
  - unsupported exposure
  - ambiguous model overlap
- publisher 仍发布 legacy `api_type`。

### Phase 1: Admin UI 模板化

- Channel 表单增加 Provider Profile / Endpoint Variant / Exposures。
- `sdkType` 隐藏或作为 legacy advanced 字段。
- 保存前展示 compile preview。
- 数据可先落在现有 Channel 扩展字段中,不立即拆表。

### Phase 2: Publisher Dual Payload

- billing `PublisherProvider` 支持 `protocol_bindings[]`。
- `buildProvider()` 同时生成 legacy `api_type/api_types` 和 v2 `protocol_bindings[]`。
- publisher Go 进入 `dual_accept_shadow`。
- gateway 开启 shadow compare。

### Phase 3: providerGroupId 正规化

- Channel 增加:
  - `providerGroupId`
  - `providerProfile`
  - `endpointVariant`
  - `exposures`
- 不再从显示名 `provider` 临时推导 provider_id。
- 对现有数据跑 migration:
  - `providerGroupId = sanitize(provider)`
  - `providerProfile = legacy sdkType 映射`
  - `endpointVariant = standard`
  - `exposures = profile defaults`

### Phase 4: Protocol-Bindings-Only Cutover

- gateway 支持 v2 strict。
- publisher 进入 `protocol_bindings_only_strict`。
- billing 发布 v2 ProviderInfo,不再写 `api_type/api_types`。
- admin 禁止编辑 legacy sdkType。
- 所有 active provider dry-run + gateway validator 通过后切。

### Phase 5: 拆表优化

如果业务复杂度继续上升,再把 Channel 拆为:

- ProviderEndpoint
- Credential / KeyPoolEntry

这不是 P0 必需项。

## 13. 最小可行改造清单

### Gateway

- 导出 `bindingspec` JSON manifest。
- `ProviderInfo` 加 `ProtocolBindings` 字段。
- 只做 shadow validate,不切主路径。

### Publisher

- `validateProviderInfo()` 支持 dual mode。
- `CurrentProviderInfoSchemaVersion` 暂不升,先允许 v1 + `protocol_bindings` shadow payload。

### Billing

- 新增 `ProtocolBindingCompiler`。
- `PublisherSyncService.buildProvider()` 旁边加 `buildProviderV2Preview()`。
- `syncOpsTopology()` 记录 preview gap,暂不切写。
- 修 `upstreamModelFor()` 支持 `upstreamModelId`。

### Admin Frontend

- Channel 编辑页增加“协议编译预览”按钮。
- 新增 profile/variant/exposure 下拉。
- 不允许运营手写 binding JSON。

## 14. 关键原则

- `protocol_bindings[]` 不进普通运营表单。
- 普通运营只选 profile、endpoint、exposure、models。
- `default_protocol_binding` 默认禁用,不在普通 UI 暴露。
- binding `priority` 由 compiler 生成,不让运营填。
- `compat_api_type` 只在 compiler 内部生成,Phase E 删除。
- `provider_id` 必须稳定,不再从 display provider 字符串临时推导。
- 同 provider 多 endpoint 的歧义,用 model constraints 或 endpoint-specific route 解决,不靠排序猜。
- 所有变更先 dry-run + compile manifest + gateway validator。

## 15. 验收标准

- [ ] billing 可对现有 Channel 数据生成 protocol binding preview。
- [ ] preview 能列出所有 compile gaps,且错误信息面向运营。
- [ ] admin 前端能选择 provider profile / endpoint variant / exposures。
- [ ] 普通 UI 不允许编辑 `request_contract` / `translator` / `compat_api_type`。
- [ ] publisher dual mode 可接受并透传 `protocol_bindings[]`。
- [ ] gateway shadow validator 可读取并校验 `protocol_bindings[]`。
- [ ] `upstreamModelId` 能正确进入 `PublisherModelRoute.upstream_model`。
- [ ] provider id 不再依赖 display provider 字符串推导。
- [ ] strict cutover 前所有 active provider 的 compile gap 为 0。
