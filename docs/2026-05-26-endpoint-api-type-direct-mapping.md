# Endpoint → api_type 直接映射重构

2026-05-26 / PR 待定

## 动机

PR-22AN 引入 `ProviderInfo.ApiTypes []string` 支持多 binding(一个 provider 同时服务多个 inbound 协议,典型:Zhipu 一个上游账户同时跑 GLM / GLM Coding / Anthropic 兼容)。当时的实现走了 path prefix matching 路线:

1. 每个 `api_type` 在 `providerprofile.Profile.InboundPathPrefixes` 声明它服务哪些 inbound URL 前缀
2. planner 拿 `rc.APIPath` 跑 `ProviderInfo.ResolveApiType()`,最长 prefix 匹配 + ApiTypes 内 earlier-wins tie-break + 全无匹配 fallback 到 `ApiTypes[0]`
3. startup 校验 `DuplicatePrefixes`,防止两个 api_type 注册同一前缀导致后者不可达

这套设计有三个真实问题:

**1. decoder + planner 重复解析同一份信息。** Go 1.22 ServeMux 已经按 pattern 精确选 decoder(`POST /v1/messages` → anthropicDecoder),decoder 知道自己服务什么 endpoint。planner 又拿 `rc.APIPath` 跑 prefix matching 是把已经确定的答案再算一遍。

**2. prefix 注册稀疏 → `ApiTypes[0]` 变成隐性合约。** 9 个 api_type 里只有 3 个(`anthropic` / `glm_coding` / `openai_responses`)注册了 `InboundPathPrefixes`。其他 6 个(`openai` / `gemini` / `glm` / `cohere_v2` / `doubao` / `azure`)的 InboundPathPrefixes 为空,意味着 `/v1/chat/completions` `/v1/embeddings` `/v1beta/models/...` 这些 endpoint 在多 binding provider 上**全靠 ApiTypes 数组顺序撞运气** —— 一个声明 `ApiTypes=["openai","gemini"]` 的中转站接 Gemini 客户端请求,planner fallback to ApiTypes[0]=openai,decoder 解出的 Gemini StandardRequest 被 OpenAI adapter 拍成 chat completions body,Gemini 特有字段(safetySettings / generationConfig 嵌套)默默丢失。

**3. 中转站场景是真实需求,而它正是踩坑最深的。** 多 binding 设计本来就是给"一个上游账户多协议"准备的(LiteLLM-as-upstream / OneAPI / sub2api 这种),但现状下 ApiTypes 顺序错了就 silent 错配,运维心智负担高。

## 设计变更

**核心思路**:endpoint → api_type 由 decoder 一处声明,planner 只做集合查找,删掉 prefix matching 全套机制。

### Before (prefix matching)

```
inbound HTTP request
  ↓ ServeMux pattern match
decoder (e.g. anthropicDecoder)
  ↓ Decode() → StandardRequest, rc.APIPath="/v1/messages"
planner.resolveBinding
  ↓ info.ResolveApiType(rc.APIPath, providerprofile.InboundPathPrefixesFor)
  │   ├─ 遍历 provider.ApiTypes
  │   ├─ 对每个 api_type 查 providerprofile registry 的 InboundPathPrefixes
  │   ├─ 最长 prefix 匹配 + earlier-wins tie-break
  │   └─ 全不匹配 → ApiTypes[0]
plan.ResolvedApiType
```

### After (set membership)

```
inbound HTTP request
  ↓ ServeMux pattern match
decoder (e.g. anthropicDecoder, EndpointApiType="anthropic")
  ↓ Decode() → StandardRequest
handleViaDecoder
  ↓ rc.EndpointApiType = d.EndpointApiType()
planner.resolveBinding
  ↓ rc.EndpointApiType ∈ provider.ApiTypes ?
  │   ├─ yes → use rc.EndpointApiType
  │   └─ no  → fallback to ApiTypes[0] (test fixture / probe)
plan.ResolvedApiType
```

## 表查映射

decoder_registry.go 现在固化的 endpoint→api_type 表:

| Pattern | EndpointApiType |
|---|---|
| `POST /v1/chat/completions` | `openai` |
| `POST /v1/responses` | `openai_responses` |
| `POST /v1/messages` | `anthropic` |
| `POST /v1/messages/count_tokens` | `anthropic` |
| `POST /v1beta/models/` | `gemini` |
| `POST /v1/embeddings` | `openai` |
| `POST /v1/rerank` | `openai` |
| `POST /api/paas/v4/chat/completions` | `glm` |
| `POST /api/coding/paas/v4/chat/completions` | `glm_coding` |
| `POST /api/paas/v4/embeddings` | `glm` |

`internal/ingress/endpoint_api_type_test.go` 用 unit test 锁住这张表,加新 endpoint 时漏写 EndpointApiType 会被 `TestDecoderRegistry_EndpointApiTypeMapping` 当场拦下。

## 删除清单

- `internal/configsync/types.go`: `ResolveApiType` / `DuplicatePrefixes` / `InboundPrefixLookup` / `stringsHasPrefix`
- `internal/configsync/provider_binding_test.go`: 整个文件(全是 prefix 语义测试)
- `internal/providerprofile/profile.go`: `InboundPathPrefixes` 字段
- `internal/providerprofile/builders.go`: `InboundPathPrefixesFor` 函数 / `APITypeSpec.OutboundPathPrefix` 字段(从来没有被 Profile.OutboundPathPrefix 填充,dead code)
- `internal/providerprofile/builtin_anthropic.go` / `builtin_glm.go` / `builtin_openai_responses.go`: 删 `InboundPathPrefixes` 设置
- `cmd/gateway/provider_validate.go`: `validationStatusDuplicateInboundPrefix` 状态码 + dups 校验分支 + `fatalIDs` 双轨制(归并为单一 skippedIDs)
- `cmd/gateway/provider_validate_test.go`: duplicate_inbound_prefix 相关 3 个测试 + `registerCollidingTestApiTypes` helper
- `internal/admindebug/handlers_providers.go`: PUT 校验路径里 `DuplicatePrefixes` 调用
- `internal/e2e/multi_binding_e2e_test.go`: `init()` 里 `DuplicatePrefixes` 签名 pin
- `internal/routing/planner.go::resolveBinding`: prefix matching 算法 + `OutboundPathPrefix` dead branch + `strings` import

## 保留兼容

- `ProviderInfo.UnmarshalJSON` 的 legacy `api_type` → `ApiTypes` shim 保留(publisher 还在分阶段切换 schema)
- `ApiTypes []string` 字段不变 — 只是语义从"有序列表 + 隐性合约"退化为"无序集合"
- `catalog_loader.go:250` 的 `firstApiType` AuthType 派生保留 — 注释自承 fallback,runtime 真值由 planner 取 spec.DefaultAuthType
- 现有 `enforceResponsesContract` 完全不动:`/v1/responses` post-planner gate 沿用,Compatible 降级路径不变

## 验证

- **新增 unit test**:`internal/ingress/endpoint_api_type_test.go::TestDecoderRegistry_EndpointApiTypeMapping` 锁映射表;`TestDecoderRegistry_EndpointApiTypes_AllRegisteredInProviderprofile` 保证每个 endpoint 声明的 api_type 在 providerprofile 注册表里有 builder
- **更新 multi-binding test**:`planner_resolved_api_type_test.go` 里 Zhipu coding / anthropic 路由测试改用 `rc.EndpointApiType` 显式设置;新增 ApiTypes 顺序反转后结果不变的 assertion(锁 set 语义)
- **回归**:`make test` 在所有涉及 / 邻近包(`routing/configsync/providerprofile/ingress/dispatch/admindebug/cmd/gateway`)全绿;`go vet` 干净
- e2e 包 baseline 因为用户 WIP 文件 redeclaration 不能整体 build,跟本重构无关

## 未来工作

- decoder.EndpointApiType ∉ provider.ApiTypes 时当前 fallback to ApiTypes[0],可考虑加 Decision event 标 `binding_endpoint_missing=true` 让运维在 admindebug 看到 silent fallback
- 如果中转站需要表达 outbound URL 偏离原厂(譬如把 Anthropic 挂在 `relay/anthropic/v1/messages`),未来需要在 `Profile` 重新引入 outbound 字段 + planner 拼 `ResolvedBaseURL`;本重构不预留摆设字段(已删 `OutboundPathPrefix`)
