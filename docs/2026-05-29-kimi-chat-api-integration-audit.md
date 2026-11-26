# Kimi Chat API 对接审计与修复方案

- 日期:2026-05-29
- 状态:Draft v0(审计结论与修复方案,未启动实施)
- 关注范围:Kimi/Moonshot Chat Completions API,尤其是 `messages[].content` 与 Kimi 专有扩展字段
- 官方参考:
  - `https://platform.kimi.com/docs/api/chat#content`
  - `https://platform.kimi.com/docs/api/partial`
- 代码参考:
  - `internal/providerprofile/builtin_openai.go`
  - `internal/upstream/protocol/chat/openai.go`
  - `internal/convert/openai.go`
  - `internal/model/standard.go`
  - `internal/upstream/fast_path.go`
  - `internal/response/usage_extractor.go`
  - `internal/upstream/sse_parsers.go`


## 0. 官方能力核对摘要

官方文档核对时间:2026-05-29。关键事实如下:

| 官方能力 | 官方行为 | 网关当前结论 |
|---|---|---|
| endpoint/auth | `POST https://api.moonshot.cn/v1/chat/completions`, `Authorization: Bearer <token>` | 匹配:OpenAI adapter 使用 `/v1/chat/completions` + Bearer |
| `messages[].content` | 支持 string,也支持 `text` / `image_url` / `video_url` parts; `image_url`/`video_url` 可为 object 或 string | 同协议 raw/convert 基本保留;跨协议 video 未建模 |
| `partial` | message 字段,示例中为 `partial:false`;用于 Partial Mode | `StandardMessage` 无字段,convert path 丢失 |
| `max_tokens` | 已弃用,推荐 `max_completion_tokens` | 当前 convert 会改到 `max_completion_tokens`;但会连带丢 Kimi 扩展字段 |
| `usage.cached_tokens` | 非流式示例在 `usage` 顶层返回 `cached_tokens` | fast usage extractor/SSE 已支持;OpenAI adapter non-stream parse path未显式读取 |
| `prompt_cache_key` | 请求字段,用于缓存相似请求,提高命中率 | `StandardRequest` 无字段,convert path 丢失 |
| `safety_identifier` | 请求字段,用于稳定标识用户以做安全检测 | `StandardRequest` 无字段,convert path 丢失 |
| `thinking` | 请求字段,控制 Kimi 思考能力;默认启用 | 字段可被反序列化到 `Thinking`,但 `StandardToOpenAI` 会清空 |

## 1. 结论

当前网关把 Kimi/Moonshot 当作 OpenAI-compatible provider 使用。普通 Chat Completions 能跑通:

- `POST {base_url}/v1/chat/completions`。
- `Authorization: Bearer <api_key>`。
- OpenAI-shaped request / response / SSE。
- `messages[].content` 的文本与 OpenAI-style multimodal parts。

但这不等于 Kimi 官网能力完整对接正确。当前主要问题是:Kimi 专有字段只在 raw fast path 命中时被原样保留;一旦请求进入 convert path,这些字段会被 Go struct 反序列化丢弃,或被 `StandardToOpenAI` 显式清空。

最关键的缺口:

1. Kimi `thinking` 会在 convert path 被删除。
2. Kimi `prompt_cache_key` / `safety_identifier` 只在 raw fast path 下保留。
3. Kimi assistant `partial` 只在 raw fast path 下保留。
4. logical model alias / `max_tokens` / field rewrite 会触发 convert path,从而放大上述字段丢失。
5. 非流式 adapter path 可能漏 Kimi top-level `usage.cached_tokens`。

因此,当前状态只能说“基础 OpenAI-compatible Kimi Chat 可用”,不能说“Kimi API 按官网完整对接”。

## 2. 当前实现路径

### 2.1 Provider profile

`internal/providerprofile/builtin_openai.go` 只注册通用 OpenAI-compatible profile:

```go
RegisterProfileBuilder("openai", func(id string) Profile {
    return OpenAICompatibleProfile(id)
})
```

Kimi 若配置为 `api_type=openai`,会复用 OpenAI bundle。当前没有独立 `kimi` / `moonshot` profile。

### 2.2 Request adapter

`internal/upstream/protocol/chat/openai.go`:

```go
func (a *OpenAI) BuildRequest(plan model.AttemptPlan, std *model.StandardRequest) (*http.Request, error) {
    body, err := convert.StandardToOpenAI(std, convert.Options{UpstreamModel: plan.UpstreamModel})
    if err != nil {
        return nil, err
    }
    return a.BuildRequestRaw(plan, body)
}

func (a *OpenAI) BuildRequestRaw(plan model.AttemptPlan, body []byte) (*http.Request, error) {
    url := protocol.JoinURL(plan.BaseURL, "/v1/chat/completions")
    ...
    req.Header.Set("Authorization", "Bearer "+plan.APIKey)
}
```

这与 Kimi Chat Completions 的基本 endpoint/auth/body shape 匹配。

### 2.3 Fast path

`internal/upstream/fast_path.go` 允许同协议 OpenAI -> OpenAI-compatible 时 raw body passthrough,前提包括:

- inbound protocol 与 upstream protocol 相同。
- `rc.Hints.Model == plan.UpstreamModel`。
- `rc.RequiresUpstreamBodyRewrite == false`。
- OpenAI 入站 body 不含 `max_tokens`。

只要 raw fast path 命中,Kimi 专有字段会被字节级保留。

### 2.4 Convert path

一旦 fast path 不命中,请求会走:

```text
StandardRequest -> convert.StandardToOpenAI -> json.Marshal -> BuildRequestRaw
```

`StandardRequest` 没有声明的字段会在 `json.Unmarshal` 时丢失。`StandardToOpenAI` 还会主动删除部分字段:

```go
out.Thinking = nil
out.ThinkingBudget = nil
out.TopK = nil
out.SafetySettings = nil
```

这正是 Kimi 专有能力丢失的主要原因。

### 2.5 代码侧 grounded matrix

| 代码点 | 当前事实 | 对 Kimi 的影响 |
|---|---|---|
| `internal/upstream/protocol/chat/openai.go:54` | `BuildRequest` 只传 `convert.Options{UpstreamModel: ...}` | converter 不知道 provider 是 Kimi,无法做 Kimi 字段保留策略 |
| `internal/upstream/protocol/chat/openai.go:62` | `BuildRequestRaw` 固定 `/v1/chat/completions` + Bearer/x-api-key | Kimi 基础 endpoint/auth 匹配 |
| `internal/model/standard.go:137` | `StandardRequest` 未声明 `prompt_cache_key` / `safety_identifier` | convert path 会丢未知请求字段 |
| `internal/model/standard.go:227` | `Thinking json.RawMessage` 已存在 | Kimi `thinking` 有承载字段,但后续被 OpenAI converter 清空 |
| `internal/model/standard.go:327` | `StandardMessage` 未声明 `partial` | Kimi Partial Mode 在 convert path 丢失 |
| `internal/convert/openai.go:78` | `StandardToOpenAI` 是 OpenAI converter | 适合通用 OpenAI,但缺 provider-aware policy |
| `internal/convert/openai.go:109` | `out.Thinking = nil` | Kimi `thinking` 被静默删除 |
| `internal/convert/openai.go:126` | `max_tokens` 统一改写为 `max_completion_tokens` | Kimi 参数方向正确,但 full convert 会丢扩展字段 |
| `internal/upstream/transport.go:479` | raw path 失败会回到 convert path | alias/rewrite 场景触发字段丢失 |
| `internal/upstream/transport.go:498` | Responses 有 raw model patch | Chat 缺同类 patch,model alias 会导致 full convert |
| `internal/upstream/protocol/chat/openai.go:95` | non-stream usage shape无顶层 `cached_tokens` | adapter parse path可能漏 Kimi cached token |
| `internal/upstream/protocol/chat/openai.go:257` | SSE usage shape有顶层 `CachedTokens` | Kimi SSE usage 已覆盖 |


## 3. `messages[].content` 对接审计

Kimi 官方 `messages[].content` 支持 string 与数组 parts。数组 parts 至少包括:

- `{"type":"text","text":"..."}`
- `{"type":"image_url","image_url":"..."}`
- `{"type":"image_url","image_url":{"url":"..."}}`
- `{"type":"video_url","video_url":"..."}`
- `{"type":"video_url","video_url":{"url":"..."}}`

当前网关:

- `model.StandardMessage.Content` 是 `json.RawMessage`,不会主动拆解 OpenAI-shaped parts。
- `convert.normalizeOpenAIMessageContent` 只在识别到 Anthropic-shaped `tool_use/tool_result/image.source` 时转换;对 OpenAI-shaped `text/image_url/video_url` 基本原样保留。

结论:

| Content 形态 | 当前支持度 | 说明 |
|---|---|---|
| `content: "hello"` | 支持 | OpenAI-compatible 原生形态 |
| `content: [{type:"text"}]` | 支持 | RawMessage 原样保留 |
| `image_url` object | 支持 | OpenAI-style multimodal 原样保留 |
| `image_url` string shorthand | 支持 | RawMessage 原样保留,不做类型约束 |
| `video_url` object/string | 同协议入站支持 | RawMessage 原样保留;跨协议转 Kimi video 尚未建模 |
| Anthropic image -> Kimi | 基本支持 | Anthropic `image.source` 会转 OpenAI `image_url` |
| Anthropic video -> Kimi | 不完整 | 当前 `ContentPart` 只建模 text/image_url,没有 video_url |

`content` 本身的问题不大;真正风险在 Kimi 专有字段进入 convert path 后丢失。

## 4. 问题清单

### P0-1. Kimi `thinking` 在 convert path 被删除

触发条件:

- 请求包含 Kimi `thinking`。
- fast path 不命中,例如 model alias、`max_tokens`、metadata/tags、或其它 rewrite 触发。

当前行为:

- `json.Unmarshal` 能把 `thinking` 放入 `StandardRequest.Thinking`。
- `requiresUpstreamBodyRewrite` 看到 `Thinking` 后标记需要 rewrite。
- `convert.StandardToOpenAI` 执行 `out.Thinking = nil`。
- 发给 Kimi 的 upstream body 不再包含 `thinking`。

预期行为:

- 对 Kimi/Moonshot provider,`thinking` 应按 Kimi 官方 schema 保留或按 Kimi schema验证后保留。
- 对普通 OpenAI 本家或不支持 thinking 的 OpenAI-compatible provider,才应 drop/reject/adapt。

影响:

- Kimi thinking 模型能力不可用或表现与用户请求不一致。
- 用户以为开启了 thinking,实际网关静默删除。

### P0-2. `prompt_cache_key` / `safety_identifier` 只在 raw fast path 下保留

触发条件:

- 请求包含 Kimi `prompt_cache_key` 或 `safety_identifier`。
- fast path 不命中。

当前行为:

- `StandardRequest` 没有这些字段。
- `json.Unmarshal` 忽略未知字段。
- convert path 输出 body 时字段丢失。

预期行为:

- 对 Kimi provider,这些字段应稳定透传,不应依赖 raw fast path。

影响:

- prompt cache 命中率、成本与延迟受影响。
- safety tracking / abuse attribution 失效。

### P0-3. assistant `partial` 只在 raw fast path 下保留

Kimi partial mode 允许 assistant 消息携带 `partial` 语义,用于预填/续写类场景。

当前行为:

- `StandardMessage` 没有 `Partial` 字段。
- convert path 会丢失 message-level `partial`。

预期行为:

- 对 Kimi provider,assistant message 的 `partial` 应保留。

影响:

- Kimi partial / prefill 能力在 model alias 或 rewrite 场景失效。

### P1-1. model alias 触发 convert path 后专有字段丢失

当前 Chat fast path 要求:

```go
rc.Hints.Model == plan.UpstreamModel
```

如果配置:

```text
logical_model = kimi-latest
upstream_model = kimi-k2.6
```

则 raw fast path 不命中。由于 Chat Completions 没有像 Responses Native 那样的 “只 patch model 字段” 分支,请求会进入 full convert path,导致 Kimi 专有字段丢失。

预期行为:

- 对同协议 OpenAI-compatible provider,如果唯一差异是 model rename,应支持 raw JSON model patch,保留其它字段。

### P1-2. `max_tokens` 触发 rewrite 后专有字段丢失

`internal/upstream/fast_path.go` 明确禁止 OpenAI->OpenAI fast path 透传含 `max_tokens` 的 body,因为 convert 会改写为 `max_completion_tokens`。

这对 OpenAI 本家合理,但对 Kimi 的副作用是:只要用户使用 `max_tokens`,就进入 convert path,Kimi 专有字段丢失。

预期行为:

- 若 Kimi 接受 `max_completion_tokens`,可以 patch `max_tokens -> max_completion_tokens` 时保留其它未知字段。
- 若 Kimi 同时接受 `max_tokens`,可在 Kimi provider policy 下允许 preserve 或做兼容 patch。

### P1-3. 非流式 adapter path 可能漏 Kimi top-level `usage.cached_tokens`

代码已经在以下路径识别 Kimi/Moonshot top-level `cached_tokens`:

- `internal/response/usage_extractor.go`
- `internal/upstream/sse_parsers.go`
- `internal/upstream/protocol/chat/openai.go` SSE usage struct

但 `internal/upstream/protocol/chat/openai.go` 的非流式 `openAIResponseShape.Usage` 当前只读取:

- `prompt_tokens`
- `completion_tokens`
- `total_tokens`
- `prompt_tokens_details.cached_tokens`
- `prompt_cache_hit_tokens` / `prompt_cache_miss_tokens`

没有显式 top-level `cached_tokens` 字段。若响应走 adapter parse path 而不是 response fast path / passthrough,可能丢 Kimi `usage.cached_tokens`。

预期行为:

- 非流式 adapter parse path 也应读取 top-level `usage.cached_tokens` 并写入 `TokenExtras["cached_tokens"]`。

## 5. 修复方案

### 5.1 增加 Kimi/Moonshot provider profile

新增 `api_type="kimi"` 或 binding 层 `provider_code="kimi"` 的明确表达,不要只依赖通用 `api_type="openai"`。

目标:

- 请求/响应 adapter 仍可复用 OpenAI bundle。
- field policy / fast path / conformance tests 能区分 OpenAI 本家与 Kimi。

建议:

```go
RegisterProfileBuilder("kimi", func(id string) Profile {
    return OpenAICompatibleProfileWithBundle(id, BundleOpenAI, AuthBearer)
})
```

但仅注册 api_type 不够。还需要在后续 binding/policy 中能知道 provider code 是 Kimi,因为 wire protocol 仍是 OpenAI。

### 5.2 Kimi 字段进入显式模型或 RawExtension

需要支持的字段:

Request-level:

```go
type StandardRequest struct {
    PromptCacheKey   string          `json:"prompt_cache_key,omitempty"`
    SafetyIdentifier string          `json:"safety_identifier,omitempty"`
    // Kimi thinking 可复用已有 Thinking json.RawMessage,但不能对 Kimi drop。
}
```

Message-level:

```go
type StandardMessage struct {
    Partial *bool `json:"partial,omitempty"`
}
```

更通用的方案是引入 provider extension bag:

```go
type StandardRequest struct {
    VendorExtensions map[string]json.RawMessage `json:"-"`
}
```

但 Go 标准 `json.Unmarshal` 不能自动保留未知字段,需要 custom unmarshal 或 decoder 先解析 `map[string]json.RawMessage`。短期建议先显式支持 Kimi 已知字段,避免扩大重构面。

### 5.3 `StandardToOpenAI` 改为 provider-aware

当前 `convert.Options` 只有 `UpstreamModel`。需要扩展:

```go
type Options struct {
    UpstreamModel string
    ProviderCode  string
    APIType       string
}
```

然后在 `StandardToOpenAI` 中:

```go
if opts.ProviderCode == "kimi" || opts.APIType == "kimi" {
    // preserve Kimi thinking / prompt_cache_key / safety_identifier / partial
} else {
    out.Thinking = nil
}
```

长期应接入 `fieldpolicy`:

```text
ProviderKimi + FieldThinking = Preserve
ProviderKimi + FieldPromptCacheKey = Preserve
ProviderKimi + FieldSafetyIdentifier = Preserve
ProviderKimi + FieldPartial = Preserve
```

### 5.4 Chat Completions raw model patch

借鉴 Responses Native 已有逻辑,为 Chat Completions 增加“只 patch model 字段”的 raw path:

触发条件:

- inbound protocol == upstream protocol == OpenAI-compatible。
- raw body 非空。
- body 除 model rename 外不需要结构改写。
- provider policy 允许 preserve unknown vendor fields。

行为:

```text
raw body -> patch JSON string field "model" -> BuildRequestRaw
```

这样 `kimi-latest -> kimi-k2.6` 时也能保留:

- `thinking`
- `prompt_cache_key`
- `safety_identifier`
- `partial`
- 未来 Kimi 新字段

### 5.5 `max_tokens` rewrite 改成 surgical patch

当前只要 raw body 包含 `"max_tokens"`,OpenAI->OpenAI fast path 就禁用。建议新增 Kimi 专用或通用 OpenAI-compatible surgical patch:

```text
raw body:
  if max_tokens exists and max_completion_tokens absent:
      rename max_tokens -> max_completion_tokens
  preserve all other fields
```

注意:

- 如果两者同时存在,应按 decoder 当前语义优先 `max_completion_tokens`,并删除 `max_tokens` 或直接 400。
- patch 失败再回退 convert path。

### 5.6 补齐 Kimi non-stream usage.cached_tokens

在 `internal/upstream/protocol/chat/openai.go` 的 non-stream usage shape 中加入:

```go
CachedTokens int `json:"cached_tokens"`
```

并在 ParseResponse 中:

```go
if resp.Usage.CachedTokens > 0 {
    extras["cached_tokens"] = int64(resp.Usage.CachedTokens)
}
```

## 6. 验收用例

### 6.1 Request conformance

| 用例 | 输入 | 预期 |
|---|---|---|
| Kimi content string | `content:"hi"` | upstream body 保留 string |
| Kimi text part | `content:[{type:"text",text:"hi"}]` | upstream body 原样保留 |
| Kimi image_url object | `image_url:{url:"..."}` | upstream body 原样保留 |
| Kimi image_url string | `image_url:"..."` | upstream body 原样保留 |
| Kimi video_url object | `video_url:{url:"..."}` | upstream body 原样保留 |
| Kimi video_url string | `video_url:"..."` | upstream body 原样保留 |
| Kimi thinking | `thinking:{...}` | upstream body 保留 |
| Kimi prompt cache | `prompt_cache_key:"abc"` | upstream body 保留 |
| Kimi safety identifier | `safety_identifier:"u1"` | upstream body 保留 |
| Kimi partial | assistant message `partial:true` | upstream body 保留 |
| model alias | body model=`kimi-latest`, plan upstream=`kimi-k2.6` | 只 patch model,其它字段保留 |
| max_tokens | body 有 `max_tokens` + Kimi 专有字段 | token 字段按策略修正,其它字段保留 |

### 6.2 Response / usage conformance

| 用例 | 输入 | 预期 |
|---|---|---|
| non-stream top-level cached_tokens | `usage.cached_tokens=40` | `TokenExtras["cached_tokens"] == 40` |
| SSE top-level cached_tokens | final chunk `usage.cached_tokens=40` | `TokenExtras["cached_tokens"] == 40` |
| response fast path | raw Kimi OpenAI-shaped response | raw response preserved, usage extracted |
| adapter path forced | forced transform path | cached_tokens 不丢 |

### 6.3 Regression

| 用例 | 预期 |
|---|---|
| OpenAI 本家 thinking | 仍 drop/reject/adapt,不误传 Kimi thinking |
| DeepSeek OpenAI-compatible | 不因为 Kimi policy 保留未知字段 |
| Anthropic -> Kimi image | Anthropic image.source 仍转 image_url |
| OpenAI max_tokens bug | 对 OpenAI 本家仍不能 raw passthrough 旧 `max_tokens` |

## 7. 推荐实施顺序

### PR 1:文档与测试先行

- 增加 Kimi request conformance tests。
- 增加 Kimi non-stream `cached_tokens` test。
- 暂不改生产行为或只补明显无风险的 usage parse。

### PR 2:Kimi usage parse 小修

- `openAIResponseShape.Usage.CachedTokens`。
- ParseResponse 写 `TokenExtras["cached_tokens"]`。

### PR 3:Kimi provider profile + field policy

- 增加 `api_type="kimi"` 或 binding/provider code 识别。
- fieldpolicy 增加 ProviderKimi。
- `thinking/prompt_cache_key/safety_identifier/partial` presence 与 preserve policy。

### PR 4:Kimi request fields preserve

- `StandardRequest` 增加 `PromptCacheKey` / `SafetyIdentifier`。
- `StandardMessage` 增加 `Partial`。
- `StandardToOpenAI` provider-aware preserve Kimi fields。

### PR 5:Chat raw model patch / max_tokens surgical patch

- 对同协议 OpenAI-compatible 增加 raw model patch。
- 对 Kimi 或配置允许的 provider 增加 `max_tokens -> max_completion_tokens` surgical patch。
- 失败时回退 convert path并记录 decision step。

## 8. 最终判断

Kimi 作为 OpenAI-compatible provider 的基础对接是正确的,尤其是普通文本与 OpenAI-style multimodal `content`。但 Kimi 官网能力不是纯 OpenAI 子集,当前实现缺少 provider-specific field policy 与 Kimi 扩展字段建模。

上线前至少应修复:

1. `thinking` 不得在 Kimi path 静默丢失。
2. `prompt_cache_key` / `safety_identifier` / `partial` 在 convert path 下不得丢失。
3. model alias 下应保留 Kimi 专有字段。
4. non-stream top-level `usage.cached_tokens` 应在 adapter path 计入 `TokenExtras`。

## 9. Kimi 限速与网关统一资源抽象

### 9.1 结论

Kimi 文档新增暴露的两个点:

- TPD:每天 Token 数。
- 用户级限速:rate limit 在 user 级别实施,不是 key 级别。

这两个点没有推翻网关原来的资源抽象。它们仍落在已有控制族之下:

| Kimi 限制 | 归属控制族 | 推荐 runtime 表达 | 是否新增资源族 |
|---|---|---|---|
| 并发 | `concurrency` | `metric=cc` | 否 |
| RPM | `rate_limit` | `metric=rpm`, `window=1m` | 否 |
| TPM | `rate_limit` | `metric=tpm`, `window=1m` | 否 |
| TPD | `rate_limit` | `metric=tpd`, `window=1d` | 否 |
| 用户级限速 | scope 维度 | `subject_side=user`, `scope=user`, `scope_id=<user_id>` | 否 |

真正需要补的是 schema / evaluator / compiler 的落地细节,不是新增一套 Kimi 专用限速系统。

### 9.2 `amount_usd` 不再属于网关热路径资源抽象

当前网关能力建设中,`amount_usd` 应视为历史字段/废弃方向,不要继续作为 gateway admission 的核心 metric 设计。

修正后的网关热路径资源抽象:

| 控制族 | 保留状态 | 热路径职责 | 典型 metric |
|---|---|---|---|
| `rate_limit` | 保留 | 窗口限速,请求前 reject | `rpm`, `tpm`, `tpd` |
| `concurrency` | 保留 | 并发 lease / stream 占位 | `cc` |
| `quota` | 谨慎保留 | token/次数类用户侧累计额度;不要承载金额结算 | `token`, `tokens_total`, `request` |
| `budget` | 供应侧保留 | provider/key/account 侧容量保护;不要承载金额结算 | `token`, `request` |
| `balance/allowance flag` | 保留为布尔准入 | gateway 只消费 publisher/control 编译后的 allow/deny 结果 | `gw:key_balance` 等 flag |
| `amount_usd` | 废弃 | 不在 gateway runtime 做金额 reserve/settle | 不推荐 |

金额相关逻辑应放在控制面/账务侧:

- 余额判断由 publisher/control 聚合成 key balance 或 allow flag。
- 实际计费由 billing consumer 根据 UsageEvent + tariff 计算。
- 金额额度、套餐余额、欠费冻结不应让 gateway 在热路径按金额做实时 reserve/settle。

### 9.3 TPD 的正确归类

Kimi 的 TPD 不是账务 quota。它的语义是 provider 风格的长窗口 rate limit:

```text
limit check = input_tokens + effective_max_completion_tokens
window      = 1d / 24h
reject      = rate_limited
billing     = 仍按 input_tokens + actual_output_tokens
```

因此推荐表达为:

```json
{
  "policy_type": "rate_limit",
  "subject_side": "user",
  "scope": "user",
  "scope_id": "user_9",
  "metric": "tpd",
  "window": "1d",
  "limit_value": 1000000,
  "meta": {
    "token_estimator": "input_plus_max_completion_tokens",
    "default_max_completion_tokens": "4096",
    "correction_mode": "none"
  }
}
```

不要新增 `policy_type=tpd`,也不要把 Kimi TPD 塞进 `amount_usd`/billing quota。

### 9.4 用户级限速的正确归类

Kimi 的“用户级别而非密钥级别”是 scope 问题,不是新的 checker。

同一个用户持有多把 client key 时,这些 key 必须共享同一个 counter bucket:

```text
key_a -> user_9
key_b -> user_9
key_c -> user_9

rate-limit buckets:
  gw2:rl:user:{user_9}:rpm:1m:<window_id>
  gw2:rl:user:{user_9}:tpm:1m:<window_id>
  gw2:rl:user:{user_9}:tpd:1d:<window_id>
  gw2:cc:user:{user_9}:cc:count
```

推荐表达:

```json
{
  "policy_type": "rate_limit",
  "subject_side": "user",
  "scope": "user",
  "scope_id": "user_9",
  "metric": "rpm",
  "window": "1m",
  "limit_value": 20
}
```

并发:

```json
{
  "policy_type": "concurrency",
  "subject_side": "user",
  "scope": "user",
  "scope_id": "user_9",
  "metric": "cc",
  "limit_value": 2
}
```

`tier` / `plan` 不应作为 counter scope。否则所有 trial 用户会共享一个桶。正确方式是:

```text
scope_attrs.tier=trial
  -> 匹配 trial 限速模板
  -> compiler 生成 scope=user, scope_id=user_9 的 RPM/TPM/TPD/CC policy
  -> runtime counter 按 user_9 聚合
```

### 9.5 当前代码缺口

Kimi 限速需求落在原抽象内,但当前代码未完全闭合:

| 缺口 | 当前现状 | 需要补 |
|---|---|---|
| `scope=user` | `allowedScopes` 无 `user` | `EffectivePolicy` schema、matcher、runtime key builder 增加 user scope |
| `metric=tpd` | 只显式支持 `rpm/tpm` | metric normalize 支持 `tpd/tokens_per_day` |
| per-policy window | 部分 path 固定 60s | rate_limit evaluator 按 policy.Window 计算 windowMs/TTL/window_id |
| Kimi token estimator | 当前 `input + min(max_tokens,4096)*0.5` | 支持 `input_plus_max_completion_tokens` |
| 默认 max_completion_tokens | 当前默认写死在估算逻辑 | policy/meta 或 model/provider default 显式配置 |
| correction mode | `TPMCorrector` 修正所有 `metric=tpm` reservation | reservation 增加 `correction_mode=none` 或等价字段 |
| tier/plan 编译 | gateway 不理解业务套餐 | publisher/control 编译成 user-scope policy |

### 9.6 最小实现建议

按最小闭环拆 4 个 PR:

1. Schema PR
   - `EffectivePolicy.allowedScopes` 增加 `user`。
   - `allowedMetrics` 增加 `tpd` 或 normalize alias。
   - `RateLimitReservation` 增加 `CorrectionMode`。

2. Evaluator PR
   - `rate_limit` evaluator 使用每条 policy 的 `Window`。
   - `window=1d/24h` 生成独立 daily/rolling bucket。
   - `metric=tpd` 使用 token increment,不是 request increment。

3. Estimator PR
   - 增加 `token_estimator=input_plus_max_completion_tokens`。
   - 无请求参数时读取 `default_max_completion_tokens`。
   - Kimi-style reservation 写 `correction_mode=none`。

4. Compiler/Publisher PR
   - `tier/plan` 只作为模板选择条件。
   - 编译结果落到 `scope=user` 的 RPM/TPM/TPD/CC policies。
   - 同一 user 多 key 共享 counter,不同 user 即使同 tier 也互不影响。

文档结束。
