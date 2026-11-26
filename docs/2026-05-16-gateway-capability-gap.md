# 网关协议 / 厂商适配差距文档 (2026-05-16)

> 输入：
> - `docs/2026-05-16-mainstream-vendors-models-capabilities-and-api-facts.md`
> - 当前仓库代码（重点：`internal/ingress`、`internal/upstream`、`internal/convert`、`internal/providercaps`、`internal/providerprofile`、`internal/e2e`）
>
> 目的：只输出“官方事实底稿”与“当前网关代码现实”之间的差距，不重复抄官方资料本身。

---

## 0. 分析边界

本文只回答 3 个问题：

1. 当前网关真正接了哪些上游协议 / 厂商入口？
2. 已接协议里，哪些字段、路径、鉴权或响应语义与官方事实不一致？
3. 哪些官方能力当前没有接，或者虽然看起来能接，但代码与测试证据还不够？

本文中的“已支持”必须同时满足：

- 有 ingress / adapter / response 处理链路证据
- 与官方路径、鉴权、核心请求字段大体对齐
- 有足够测试证明，不只是存在代码文件

---

## 1. 当前代码现实速览

### 1.1 当前明确有 ingress 入口的协议

从 `internal/ingress/decoder_registry.go` 看，当前网关只显式暴露了这些客户端入口：

- `POST /v1/chat/completions`
- `POST /v1/responses`
- `POST /v1/messages`
- `POST /v1beta/models/...`（Gemini）
- `POST /v1/embeddings`
- `POST /api/paas/v4/chat/completions`（Zhipu native chat）
- `POST /api/paas/v4/embeddings`（Zhipu native embeddings）

这意味着：大量厂商官方公开存在的原生端点，本轮代码里根本没有 ingress 层入口，例如：

- Anthropic `count_tokens` / `messages/batches`
- Gemini `batchGenerateContent`
- DashScope 原生 generation / 原生 embeddings
- DashScope compatible `responses` / `conversations` / `completions` / files / batch
- Zhipu `async/chat/completions` / `async-result/{id}` / `rerank`
- Doubao `responses` / `context cache` / `batch chat`
- Hunyuan 腾讯云原生入口

### 1.2 当前明确有专用上游 adapter 的厂商

从 `internal/upstream/bundle_templates.go`、`internal/providerprofile/*.go` 看，当前只有这些厂商走了专用 bundle：

- `anthropic`
- `gemini`
- `zhipu`
- `azure`
- `doubao`

其余这些厂商目前都被归入“通用 OpenAI-compatible”处理：

- `deepseek`
- `kimi`
- `hunyuan`
- `qwen`
- `cohere`
- `mistral`
- `groq`

这类归并并不自动等于“与该厂商官方协议完全对齐”。

---

## 2. 结论总览

### P0

1. `cohere` 在代码中被错误建模为 OpenAI-compatible，但官方底稿是 Cohere V2 协议族
2. Doubao embeddings 官方路径未对齐，当前仍会打到通用 `/v1/embeddings`

### P1

1. Zhipu native chat 路由已暴露，但官方 native 字段并未完整透传
2. Zhipu 鉴权实现停留在 `{id}.{secret} -> JWT`，未覆盖文档已公开的 Bearer API Key 方式
3. Qwen / DashScope 只按通用 OpenAI-compatible 处理，官方 native 协议完全未接，compatible 模式也缺少专用 path / 字段适配
4. Groq 只按通用 OpenAI-compatible 处理，官方 `/openai/v1/*` 路径前缀未由代码显式保证
5. Hunyuan 只按通用 OpenAI-compatible 处理，官方自定义字段与腾讯云原生协议未接
6. OpenAI `/v1/responses` 仍然只是 compatible mode，不是原生 Responses passthrough
7. Prompt cache 还停留在 TTL 观测抽取，没有形成统一可透传的协议能力层
8. OpenAI-compatible 厂商被过度同构，缺少厂商级 adapter / e2e 证据

### P2

1. Anthropic `count_tokens` / `messages/batches` 未接入
2. Gemini `batchGenerateContent` 未接入；embeddings 仍只支持单条输入
3. Zhipu `async chat` / `async-result` / `rerank` 未接入
4. Azure chat、Doubao chat 缺少 e2e 级验证
5. DeepSeek / Kimi / Qwen / Cohere / Mistral / Groq / Hunyuan 缺少厂商级 e2e 验证

---

## 3. 详细 Gap

### 3.1 `cohere` 被错误建模为 OpenAI-compatible

- 级别：`P0`
- 官方事实输入：主事实文档 `2.4`、`3.6` 明确整理的是 Cohere V2，核心端点是 `/v2/chat`、`/v2/embed`、`/v2/rerank`
- 当前代码现实：`internal/providerprofile/builtin_openai.go` 把 `cohere` 注册成 `OpenAICompatibleProfile`；`internal/providercaps/openai_compatible.go` 也把 `cohere` 声明成 OpenAI-compatible；仓库中不存在 `adapter_cohere.go`
- 直接后果：
  - chat 会默认按 `internal/upstream/adapter_openai.go` 打 `/v1/chat/completions`
  - embeddings 会默认按 `internal/upstream/adapter_embedding.go` 打 `/v1/embeddings`
  - rerank 没有任何入口和 adapter
- 为什么这是硬差距：这不是“字段少了几个”的问题，而是把厂商协议族判断错了
- 建议动作：
  - 先把 `cohere` 从“通用 OpenAI-compatible 厂商”中拆出
  - 新增 Cohere V2 专用 provider profile / request adapter / response adapter
  - 至少覆盖 `/v2/chat`、`/v2/embed`、`/v2/rerank`

### 3.2 Doubao embeddings 官方路径未对齐

- 级别：`P0`
- 官方事实输入：主事实文档 `2.11`、`3.14` 明确 Doubao embeddings 官方入口为 `POST /api/v3/embeddings`
- 当前代码现实：`internal/upstream/transport.go` 的 embeddings 分派只给 `gemini`、`azure`、`zhipu` 走专用 adapter；`doubao` 会落到默认 `EmbeddingAdapter`；默认 adapter 在 `internal/upstream/adapter_embedding.go` 中固定打 `/v1/embeddings`
- 直接后果：Doubao chat 虽然有 `adapter_doubao.go`，但 Doubao embeddings 仍然走错 path
- 建议动作：
  - 新增 `adapter_doubao_embed.go`
  - 在 `transport.go` embeddings 分派中给 Doubao 单独分支
  - 补一组 e2e 校验 path、auth、model substitution、错误返回

### 3.3 Zhipu native chat 只接了 path，没有完整接住官方 native 字段

- 级别：`P1`
- 官方事实输入：主事实文档 `3.7.2` 明确列出 Zhipu chat 的 native 高频字段：`request_id`、`do_sample`、`stream`、`temperature`、`top_p`、`max_tokens`、`stop`、`tools`、`tool_choice`、`response_format`、`thinking`、`user_id`
- 当前代码现实：
  - `internal/ingress/decoder_registry.go` 虽然把 `POST /api/paas/v4/chat/completions` 暴露为 native Zhipu 路由
  - 但它实际仍然复用 `DecodeCompletionRequest`
  - `DecodeCompletionRequest` 只会反序列化进 `model.StandardRequest`
  - `StandardRequest` 中并没有 `request_id`、`do_sample`、`user_id` 这些字段
  - `thinking` 虽然能进 `StandardRequest.Thinking`，但 `internal/convert/openai.go` 在出站时会把 `Thinking` 直接清空
- 直接后果：当前“Zhipu native chat”本质上只是“换了 URL 的 OpenAI 兼容子集”，不是 Zhipu 官方 native 字段全集
- 风险说明：
  - 用户通过 Zhipu native 路径发送 `request_id`、`do_sample`、`thinking`、`user_id` 等字段时，网关不会完整保留
  - 这会让“native 路径已支持”这句话产生误导
- 建议动作：
  - 单独给 Zhipu native chat 做 decoder，不要复用纯 OpenAI `DecodeCompletionRequest`
  - 在 `StandardRequest` 或 provider-native 扩展层中保留 `request_id`、`do_sample`、`thinking`、`user_id`
  - 给 Zhipu native 路径补字段级 e2e，不只测 tools / response_format / vision

### 3.4 Zhipu 鉴权实现落后于当前官方文档口径

- 级别：`P1`
- 官方事实输入：主事实文档 `2.9`、`3.7.1` 已整理出当前官方 HTTP 文档同时给出了 `Authorization: Bearer API Key` 和 `Authorization: Bearer <JWT Token>` 两种写法
- 当前代码现实：`internal/upstream/adapter_zhipu.go` 与 `internal/upstream/adapter_zhipu_embed.go` 都强制调用 `generateZhipuJWT(plan.APIKey)`；`generateZhipuJWT` 又硬性要求 key 格式必须是 `id.secret`
- 直接后果：
  - 代码只支持“把 key 拆成 `id.secret` 再签 JWT”这一条路
  - 没有直接 Bearer API Key 模式
- 风险说明：如果控制面或客户侧按当前官方文档提供的是直接 API Key，而不是需要网关自行签 JWT 的 `id.secret`，当前代码会直接构造失败
- 建议动作：
  - 给 Zhipu provider 增加显式 auth mode
  - 至少支持 `bearer_api_key` 与 `jwt_from_id_secret` 两种模式
  - 将“JWT only”从代码硬编码改成配置项

### 3.5 Qwen / DashScope 目前只有“通用 OpenAI-compatible 子集”，没有真正对齐官方双协议面

- 级别：`P1`
- 官方事实输入：主事实文档 `2.10`、`3.13` 已拆开 DashScope 原生 generation / 原生 embeddings / compatible chat / compatible embeddings / compatible responses 等多条端点
- 当前代码现实：
  - `internal/providerprofile/builtin_openai.go` 把 `qwen` 注册成通用 `OpenAICompatibleProfile`
  - 没有 `adapter_dashscope.go` / `adapter_qwen.go`
  - 默认 chat path 来自 `internal/upstream/adapter_openai.go`，固定是 `/v1/chat/completions`
  - 默认 embeddings path 来自 `internal/upstream/adapter_embedding.go`，固定是 `/v1/embeddings`
- 这意味着两层问题：
  - `兼容模式 path 问题`：代码本身不会自动补 `/compatible-mode` 前缀，是否能打到官方 compatible path 完全依赖控制面把 `base_url` 事先配成带前缀地址
  - `字段问题`：官方 compatible 文档里的 `enable_search`、`search_options`、`enable_thinking`、`preserve_thinking`、`parallel_tool_calls`、`repetition_penalty` 等字段，当前 `StandardRequest` 根本没有；`top_k`、`thinking_budget` 虽然在 `StandardRequest` 中存在，但 `convert.StandardToOpenAI` 会在出站时剥掉
- 直接后果：
  - DashScope 原生 generation / 原生 embeddings 当前没有协议接入
  - DashScope compatible 模式也只是“OpenAI 公共子集可用”，不是官方字段全集可用
- 建议动作：
  - 至少新增 DashScope compatible 专用 adapter，显式固化 `/compatible-mode/v1/*`
  - 对 `enable_search`、`enable_thinking`、`search_options`、`parallel_tool_calls` 等字段建立 provider-native 扩展层
  - 再决定是否补 DashScope 原生 generation / 原生 embeddings

### 3.6 Groq 官方 `/openai/v1/*` 路径前缀没有被代码显式保证

- 级别：`P1`
- 官方事实输入：主事实文档 `2.6`、`3.1` 明确 Groq chat 入口是 `/openai/v1/chat/completions`
- 当前代码现实：`groq` 在 `internal/providerprofile/builtin_openai.go` 中被注册成通用 OpenAI-compatible profile，默认 adapter 仍是 `adapter_openai.go`，固定只补 `/v1/chat/completions`
- 风险说明：
  - 只有当 `base_url` 已经被外部配置成带 `/openai` 前缀时，最终 URL 才可能正确
  - 代码中没有任何 Groq 专用 adapter 或 path 校验
- 建议动作：
  - 新增 Groq adapter，或者至少在 provider profile 中固化 `/openai` 前缀策略
  - 补一个 Groq URL 拼接测试，避免根域名配置时默默打错 path

### 3.7 Hunyuan 只支持通用 OpenAI-compatible 子集，官方 native 协议和自定义字段未接

- 级别：`P1`
- 官方事实输入：主事实文档 `2.12`、`3.9`、`3.15.2` / `3.15.3` 明确 Hunyuan 有 OpenAI-compatible 入口，也有腾讯云原生签名协议；compatible 文档还列出 `enable_enhancement` 等自定义字段
- 当前代码现实：
  - `hunyuan` 在 `internal/providerprofile/builtin_openai.go` 中被注册成通用 OpenAI-compatible profile
  - 没有 Hunyuan native ingress / adapter / signer
  - `enable_enhancement` 这类字段不在 `StandardRequest` 中，会在解码时直接丢失
- 直接后果：
  - 现在只能说“支持 Hunyuan 的 OpenAI 公共子集”
  - 不能说“已对齐 Hunyuan 官方协议”
- 建议动作：
  - 若近期只做 compatible 模式，应在文档和能力矩阵中明确“native 未支持、自定义字段未支持”
  - 若要对齐官方全量协议，需要新增腾讯云原生 signer 与原生 decoder/adapter

### 3.8 OpenAI `/v1/responses` 仍然只是 compatible mode

- 级别：`P1`
- 官方事实输入：主事实文档 `2.1`、`3.2` 把 OpenAI 原生 Responses 单独作为协议族整理
- 当前代码现实：
  - `internal/ingress/decoder_responses.go` 明确把所有 `/v1/responses` 请求标成 `ResponsesModeCompatible`
  - `internal/model/standard.go` 注释明确写了 `ResponsesModeNativePassthrough` “Not implemented today”
  - `internal/response/responder.go` 也是按“先转 StandardRequest，再重组 Responses 输出”的思路处理
- 直接后果：客户端能调 `/v1/responses`，但不是原生 OpenAI Responses 语义透传
- 风险说明：涉及 `previous_response_id` 链式状态、原生 tool state、server-managed session 时，容易与客户预期不一致
- 建议动作：
  - 对外明示“Responses compatible mode”
  - 若要宣传“原生 Responses 支持”，必须补 native passthrough 线路

### 3.9 Prompt cache 还没有成为统一协议能力

- 级别：`P1`
- 官方事实输入：主事实文档 `3.4` 已明确 Anthropic prompt caching 的官方存在性；后续更多厂商也会涉及 cache 相关能力
- 当前代码现实：
  - `internal/ingress/decoder.go` 只做 `cache_control.ttl` 的字面抽取
  - `RequestContext` 能记录 `CacheWriteTTL`
  - 但 `StandardRequest` 没有统一 cache 语义层
  - `convert/*` 也没有形成“跨协议读 / 写 / 拒绝 / 保留”的统一规则
- 直接后果：现在更像“观测到了 cache TTL”，而不是“真正支持了 prompt cache 协议能力”
- 建议动作：
  - 给 cache 建立标准语义层
  - 区分哪些 provider 可写、可读、可计量、可跨协议保留

### 3.10 OpenAI-compatible 厂商被过度同构，厂商级差异没有落到 adapter 与测试

- 级别：`P1`
- 官方事实输入：主事实文档现在已经把 DeepSeek、Kimi、Qwen / DashScope、Doubao、Hunyuan、Groq、Cohere 等拆出了不同 path、不同字段、不同错误语义
- 当前代码现实：
  - `internal/providercaps/openai_compatible.go` 把大量厂商直接套同一组 `openAIBaseSupportedParams`
  - `internal/providerprofile/builtin_openai.go` 也把其中大部分统一挂到 `openai` bundle
  - `internal/e2e` 中缺少 DeepSeek / Kimi / Qwen / Cohere / Mistral / Groq / Hunyuan 的厂商级 e2e
- 风险说明：
  - 代码层容易把“OpenAI 公共子集”误当成“该厂商官方协议已对齐”
  - 文档层容易高估支持面
  - 测试层无法证明每家厂商 path / auth / 自定义字段 / 错误体都正确
- 建议动作：
  - 能拆 adapter 的拆 adapter
  - 不能拆 adapter 的，也至少建立厂商级 e2e 矩阵，不再只测协议族

### 3.11 Anthropic `count_tokens` / `messages/batches` 未接入

- 级别：`P2`
- 官方事实输入：主事实文档 `3.4` 已把 Messages / Count Tokens / Batches 并列整理
- 当前代码现实：`internal/ingress/decoder_registry.go` 没有这两个路由；仓库中也没有对应 adapter / formatter
- 建议动作：按业务优先级拆成两条独立任务，不要继续把 Anthropic 能力等同于“只有 messages”

### 3.12 Gemini 批处理仍缺失，embeddings 仍只支持单条输入

- 级别：`P2`
- 官方事实输入：主事实文档 `3.5` 已包含 `batchGenerateContent`，并明确 embeddings 文档覆盖更广输入形态
- 当前代码现实：
  - 仓库中没有 `batchGenerateContent` ingress / adapter
  - `internal/upstream/adapter_gemini_embed.go` 明确拒绝长度大于 1 的 embeddings 输入数组
- 建议动作：
  - 若暂不支持批量，至少在外部能力矩阵里明确写“Gemini embeddings 当前仅单条 input”
  - `batchGenerateContent` 单列为后续协议接入项

### 3.13 Zhipu `async chat` / `async-result` / `rerank` 未接入

- 级别：`P2`
- 官方事实输入：主事实文档 `3.7.4`、`3.7.5` 已明确这些端点存在
- 当前代码现实：
  - `decoder_registry.go` 没有对应 ingress
  - `internal/upstream` 没有 `async` 或 `rerank` adapter
- 建议动作：
  - 如果 Zhipu 是重点国内厂商，这三条不应长期停留在“文档已知、代码没有”状态

### 3.14 Azure chat / Doubao chat 仍缺少 e2e 级证明

- 级别：`P2`
- 官方事实输入：主事实文档 `3.8`、`3.14` 已明确这两家都有专用 URL 规则
- 当前代码现实：
  - Azure chat 目前主要是 `internal/upstream/adapter_azure_test.go` 级别证明
  - Doubao chat 目前主要是 `internal/upstream/adapter_doubao_test.go` 级别证明
  - `internal/e2e/embeddings_e2e_test.go` 已覆盖 Azure embeddings，但 chat 侧没有同等级验证
- 建议动作：
  - 补 Azure chat e2e
  - 补 Doubao chat e2e

---

## 4. 按厂商的当前结论

| 厂商 | 当前代码结论 | 主要问题 |
| --- | --- | --- |
| OpenAI | Chat / Embeddings 可用；Responses 仅 compatible mode | Responses 不是原生 passthrough |
| Anthropic | Messages 主链路较完整 | `count_tokens` / `batches` 未接；prompt cache 仅 TTL 观测 |
| Gemini | generate / stream / embeddings 已接 | embeddings 仅单条输入；batch 未接 |
| Cohere | 当前建模错误 | 官方是 V2，不是通用 OpenAI-compatible |
| DeepSeek | 仅按通用 OpenAI-compatible 处理 | 缺少厂商级 e2e |
| Kimi | 仅按通用 OpenAI-compatible 处理 | 缺少厂商级 e2e |
| Qwen / DashScope | 仅支持 OpenAI 公共子集，且依赖 baseURL 前缀配置 | native 协议未接；compatible 自定义字段大量缺失 |
| Groq | 仅按通用 OpenAI-compatible 处理 | `/openai/v1` 前缀没有代码级保证 |
| Doubao | chat 有专用 path；embeddings 未对齐 | embeddings path 错误；responses/cache/batch 未接 |
| Zhipu | chat / embeddings 基础链路已有 | native 字段不完整；auth 模式单一；async/rerank 未接 |
| Hunyuan | 仅支持 OpenAI 公共子集 | native 协议未接；自定义字段缺失 |
| Azure OpenAI | chat / embeddings adapter 已有 | chat 缺少 e2e |

---

## 5. 建议执行顺序

### 第一批（先修硬错误）

1. 把 `cohere` 从 OpenAI-compatible 通道拆出去，改成 Cohere V2 专用协议族
2. 修 Doubao embeddings path，补专用 adapter 和 e2e
3. 收紧“已支持厂商”对外表述：Qwen / DashScope、Groq、Hunyuan、Zhipu native 目前都不能写成“官方协议完整支持”

### 第二批（修高频厂商真实协议差距）

1. 补 Zhipu native 字段层支持：`request_id`、`do_sample`、`thinking`、`user_id`
2. 给 Zhipu 增加 Bearer API Key / JWT 双鉴权模式
3. 给 DashScope compatible 做专用 adapter，并明确 native / compatible 两套能力边界
4. 给 Groq 做 path 前缀显式适配或校验
5. 给 Hunyuan compatible 增加自定义字段支持，评估 native 协议是否要接

### 第三批（补完整性与证明）

1. Anthropic `count_tokens` / `messages/batches`
2. Gemini `batchGenerateContent`
3. Zhipu `async` / `rerank`
4. Azure chat / Doubao chat / DeepSeek / Kimi / Qwen / Groq / Cohere / Hunyuan 厂商级 e2e

---

## 6. 一句话结论

当前网关已经具备 `OpenAI / Anthropic / Gemini / Azure / Zhipu / Doubao` 的一部分主链路能力，但它的真实强项仍然是“少数协议族 + OpenAI 公共子集路由”，还远没有达到“对国内外主流厂商官方协议逐家逐端点对齐”的程度；其中最需要先修的是 `Cohere` 协议建模错误、`Doubao embeddings` 路径错误，以及 `Zhipu / DashScope / Groq / Hunyuan` 这些厂商在 native 字段、官方 path 或专用能力上的缺口。
