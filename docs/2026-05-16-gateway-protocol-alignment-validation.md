# 网关协议对齐与测试验证文档 (2026-05-16)

> 输入：`docs/2026-05-16-mainstream-vendors-models-capabilities-and-api-facts.md`
>
> 目的：把“厂商官方事实”逐项映射到当前网关代码、现有测试，得出**代码现实**，为后续 gap 文档提供证据。

---

## 0. 分析边界

本文件回答 3 个问题：

1. 官方端点 / 鉴权 / 请求形态，网关是否已接入？
2. 官方能力（streaming / vision / tool / embeddings / reasoning 等），网关是否已正确适配？
3. 当前仓库有没有足够测试证明该适配是对的？

本文件不负责整理外部官方事实；官方事实只从底稿读取。

---

## 1. 代码证据入口

### 1.1 入站协议

- `internal/ingress/decoder_registry.go`
- `internal/ingress/decoder*.go`
- `internal/ingress/server.go`

### 1.2 上游请求适配

- `internal/upstream/adapter_openai.go`
- `internal/upstream/adapter_anthropic.go`
- `internal/upstream/adapter_gemini.go`
- `internal/upstream/adapter_doubao.go`
- `internal/upstream/adapter_zhipu.go`
- `internal/upstream/adapter_azure.go`
- `internal/upstream/adapter_*_embed.go`
- `internal/upstream/transport.go`

### 1.3 能力声明 / 参数支持

- `internal/providercaps/*.go`
- `internal/providerprofile/*.go`
- `internal/convert/*.go`

### 1.4 测试证据

- `internal/e2e/chat_e2e_test.go`
- `internal/e2e/anthropic_e2e_test.go`
- `internal/e2e/gemini_e2e_test.go`
- `internal/e2e/embeddings_e2e_test.go`
- `internal/e2e/cross_protocol_e2e_test.go`
- `internal/e2e/responses_e2e_test.go`
- `internal/e2e/zhipu_e2e_test.go`
- `internal/upstream/adapter_azure_test.go`
- `internal/upstream/adapter_azure_embed_test.go`

---

## 2. 验证口径

### 2.1 结论等级

- `支持`：有明确 ingress / adapter / formatter 证据，且有 e2e 或足够直接的测试证明
- `部分支持`：主链路可用，但官方能力未完整覆盖，或仅部分字段 / 场景有证明
- `未支持`：官方端点 / 能力存在，但当前无入口或无适配实现
- `有风险`：看起来可用，但测试证明不足，或实现细节与官方协议存在潜在偏差

### 2.2 本轮先核验的协议面

1. OpenAI Chat Completions
2. OpenAI Responses
3. OpenAI Embeddings
4. Anthropic Messages
5. Gemini generateContent / streamGenerateContent / embedContent
6. Zhipu GLM chat / embeddings
7. Azure OpenAI chat / embeddings
8. OpenAI-compatible 厂商共用链路（DeepSeek / Kimi / Qwen / Hunyuan / Cohere / Mistral / Groq / Doubao）

---

## 3. 总体结论速览

| 厂商 / 协议 | 官方事实输入 | 代码现实 | 测试证明 | 结论 |
| --- | --- | --- | --- | --- |
| OpenAI `/v1/chat/completions` | 底稿 2.1 | 已原生接入 | 有 e2e | 支持 |
| OpenAI `/v1/responses` | 底稿 2.1 | 仅 compatible mode | 有 e2e | 部分支持 |
| OpenAI `/v1/embeddings` | 底稿 2.1 | 已原生接入 | 有 e2e | 支持 |
| Anthropic `/v1/messages` | 底稿 2.2 | 已原生接入 | 有 e2e | 支持 |
| Anthropic `/v1/messages/count_tokens` | 底稿 2.2 | 无 ingress / adapter | 无测试 | 未支持 |
| Anthropic `/v1/messages/batches` | 底稿 2.2 | 无 ingress / adapter | 无测试 | 未支持 |
| Gemini `generateContent` | 底稿 2.3 | 已原生接入 | 有 e2e | 支持 |
| Gemini `streamGenerateContent` | 底稿 2.3 | 已原生接入，但流式 URL query 细节未校准 | 有 e2e | 部分支持 |
| Gemini `embedContent` | 底稿 2.3 | 已接入，但仅单条输入 | 有 e2e | 部分支持 |
| Zhipu `/api/paas/v4/chat/completions` | 底稿国内厂商部分 | 已原生接入 | 有 e2e | 支持 |
| Zhipu `/api/paas/v4/embeddings` | 底稿国内厂商部分 | 已原生接入 | 有 e2e | 支持 |
| Azure OpenAI chat | 底稿 Azure 部分 | 已有专用 adapter | 仅 unit 为主 | 有风险 |
| Azure OpenAI embeddings | 底稿 Azure 部分 | 已有专用 adapter | 有 e2e | 支持 |
| Doubao chat | 底稿国内厂商部分 | 已有专用 adapter | 缺少 e2e | 有风险 |
| Doubao embeddings | 底稿国内厂商部分 | 走通用 `/v1/embeddings` 适配 | 无专用测试 | 未对齐 |

---

## 4. OpenAI / OpenAI-compatible

### 4.1 OpenAI Chat Completions

- 官方事实：底稿 `2.1 OpenAI` 明确存在 `POST /v1/chat/completions` 与 `Authorization: Bearer $OPENAI_API_KEY`
- 代码证据：`internal/ingress/decoder_registry.go` 注册 `POST /v1/chat/completions`；`internal/upstream/adapter_openai.go` 负责 OpenAI 风格请求构造；`internal/providerprofile/templates.go` / `internal/providercaps/openai_compatible.go` 把 OpenAI 及多家 OpenAI-compatible 厂商放入同一协议族
- 测试证据：`internal/e2e/chat_e2e_test.go` 覆盖 OpenAI inbound -> OpenAI upstream；`internal/e2e/chat_e2e_test.go` 同时覆盖 tools 转发
- 结论：`支持`
- 说明：对 OpenAI 原生 chat 请求、OpenAI 风格 tools 请求已有完整主链路证明

### 4.2 OpenAI Responses

- 官方事实：底稿 `2.1 OpenAI` 明确存在 `POST /v1/responses`
- 代码证据：`internal/ingress/decoder_registry.go` 注册 `POST /v1/responses`；`internal/ingress/decoder_responses.go` 明确把请求解码为 `StandardRequest`，并显式设置 `rc.ResponsesMode = model.ResponsesModeCompatible`；`internal/model/standard.go` 注释明确说明 native passthrough 还未实现；`internal/response/responder.go` 也明确 `/v1/responses` 当前统一走 adapter + formatter 重塑输出
- 测试证据：`internal/e2e/responses_e2e_test.go` 覆盖 Responses inbound -> Anthropic upstream、OpenAI upstream streaming、Gemini upstream 等路径
- 结论：`部分支持`
- 说明：客户端侧可用 `/v1/responses`，但当前只是“兼容模式的 Responses 外壳”，不是对上游原生 `/v1/responses` 的字节级透传，也不具备完整 stateful Responses 语义

### 4.3 OpenAI Embeddings

- 官方事实：底稿 `2.1 OpenAI` 明确存在 `POST /v1/embeddings`
- 代码证据：`internal/ingress/decoder_registry.go` 注册 `POST /v1/embeddings`；`internal/upstream/adapter_embedding.go` 负责默认 OpenAI-compatible embeddings 请求；`internal/upstream/transport.go` 在默认分支使用通用 `EmbeddingAdapter`
- 测试证据：`internal/e2e/embeddings_e2e_test.go` 覆盖 OpenAI-compatible embeddings 的 path / auth / model substitution / response parse
- 结论：`支持`

### 4.4 OpenAI-compatible 厂商共享链路

- 官方事实：底稿覆盖 DeepSeek、Kimi、Qwen、Hunyuan、Cohere、Mistral、Groq、Doubao 等厂商，但它们的官方 URL / 鉴权 / 额外能力并不完全同构
- 代码证据：`internal/providercaps/openai_compatible.go` 将 DeepSeek、Kimi、Hunyuan、Qwen、Cohere、Mistral、Groq 默认视作 OpenAI-compatible；`internal/providerprofile/builtin_openai.go` 为这些 provider 绑定 OpenAI 或特定 bundle
- 测试证据：当前仓库针对这些厂商中的大多数**没有独立 e2e**；除 Doubao 之外，也没有专用 adapter
- 结论：`有风险`
- 说明：当前实现更多是“协议族归类 + 共用 OpenAI 适配链路”，并不能等价证明这些厂商的官方特有字段、错误语义、增值能力已经逐项对齐

### 4.5 Doubao Chat

- 官方事实：底稿保留了 Doubao 官方特殊 chat path（非标准 OpenAI path）
- 代码证据：`internal/upstream/adapter_doubao.go` 将 chat 上游路径固定为 `/api/v3/chat/completions`，鉴权为 `Authorization: Bearer ...`；`internal/providercaps/openai_compatible.go` 也明确 Doubao 只是“body 近似 OpenAI，URL 不同”
- 测试证据：目前仅见 `internal/upstream/adapter_doubao_test.go` 级别证明，本轮未发现 Doubao chat e2e
- 结论：`有风险`
- 说明：chat adapter 存在，但缺少端到端证明

---

## 5. Anthropic

### 5.1 `/v1/messages`

- 官方事实：底稿 `2.2 Anthropic` 明确存在 `POST /v1/messages`、`x-api-key`、`anthropic-version`
- 代码证据：`internal/ingress/decoder_registry.go` 注册 `POST /v1/messages`；`internal/ingress/decoder_anthropic.go` 解析 Anthropic messages、tools、thinking、output_config；`internal/upstream/adapter_anthropic.go` 强制写入 `x-api-key` 与 `anthropic-version`，并支持 `anthropic-beta`
- 测试证据：`internal/e2e/anthropic_e2e_test.go` 覆盖 Anthropic inbound -> Anthropic upstream、tool use、streaming；`internal/upstream/adapter_anthropic_test.go` 还覆盖 header 默认值和覆盖逻辑
- 结论：`支持`

### 5.2 Anthropic tool / stream / vision / structured output

- 官方事实：底稿 `2.2 Anthropic` 明确出现 vision、tool use、prompt caching、extended thinking、structured outputs
- 代码证据：`internal/ingress/decoder_anthropic.go` 会把 Anthropic image block 归一化到统一内容块；tools 转成 `std.Tools`；`output_config` 进入 `std.ResponseFormat`；`thinking` 保存在 `std.Thinking`
- 测试证据：`internal/e2e/anthropic_e2e_test.go` 覆盖 tool use 与 streaming；`internal/e2e/cross_protocol_e2e_test.go` 覆盖 Anthropic <-> OpenAI / Gemini 的跨协议字段翻译；本轮未看到 Anthropic native vision 独立 e2e
- 结论：`部分支持`
- 说明：tool / stream / structured output 已有较多证据；vision 与 prompt caching 缺少同等强度的端到端证明

### 5.3 Prompt caching

- 官方事实：底稿 `2.2 Anthropic` 明确存在 prompt caching
- 代码证据：`internal/ingress/decoder_anthropic.go` 与 `internal/ingress/decoder.go` 目前只从原始 body 提取 `cache_control.ttl` 到 `rc.CacheWriteTTL`；没有看到统一的 `StandardRequest.cache_control` 语义层
- 测试证据：`internal/ingress/cache_ttl_test.go` 只证明 TTL 字符串提取逻辑；未见 prompt cache 端到端协议适配测试
- 结论：`部分支持`
- 说明：当前更像“观测与计量信号抽取”，不能写成“统一 prompt cache 协议完整支持”

### 5.4 `/v1/messages/count_tokens` 与 `/v1/messages/batches`

- 官方事实：底稿 `2.2 Anthropic` 明确存在这两个端点
- 代码证据：`internal/ingress/decoder_registry.go` 未注册这两个路由；本轮也未发现对应 upstream adapter / responder / formatter
- 测试证据：无
- 结论：`未支持`

---

## 6. Gemini

### 6.1 `generateContent`

- 官方事实：底稿 `2.3 Google Gemini` 明确保留 `POST ...:generateContent` 与 `x-goog-api-key`
- 代码证据：`internal/ingress/decoder_registry.go` 以 `POST /v1beta/models/` 前缀统一承接 Gemini；`internal/ingress/decoder_gemini.go` 负责 native Gemini request decode；`internal/upstream/adapter_gemini.go` 负责构造 `.../models/{model}:generateContent` 并写入 `x-goog-api-key`
- 测试证据：`internal/e2e/gemini_e2e_test.go` 覆盖 Gemini inbound -> Gemini upstream 非流式；`internal/e2e/cross_protocol_e2e_test.go` 覆盖 OpenAI inbound -> Gemini upstream
- 结论：`支持`

### 6.2 `streamGenerateContent`

- 官方事实：底稿 `2.3 Google Gemini` 明确保留 `POST ...:streamGenerateContent`
- 代码证据：`internal/ingress/decoder_registry.go` 通过 URL suffix 区分 `:streamGenerateContent`；`internal/upstream/adapter_gemini.go` 在 `std.Stream=true` 时拼接 `:streamGenerateContent`
- 测试证据：`internal/e2e/gemini_e2e_test.go` 覆盖 Gemini native streaming tools；`internal/e2e/cross_protocol_e2e_test.go` 覆盖 OpenAI -> Gemini stream、Anthropic -> Gemini stream、Gemini -> OpenAI / Anthropic stream
- 结论：`部分支持`
- 说明：主链路与 SSE 重塑已有较强证明；但当前 adapter 只拼 `:streamGenerateContent`，没有把官方流式 query 细节单独显式编码，和底稿里的官方 URL 细节仍需复核对齐

### 6.3 JSON mode / schema / thinking / safety / vision

- 官方事实：底稿 `2.3 Google Gemini` 可确认 content generation、streaming、embeddings、batch generation；底稿没有对模型清单做非官方补全
- 代码证据：`internal/ingress/decoder_gemini.go` 解析 `generationConfig.responseMimeType`、`responseSchema`、`thinkingConfig.thinkingBudget`、`safetySettings`；`internal/convert/gemini.go` 也能把统一字段反向写回 Gemini 的 `generationConfig`、`thinkingConfig`、`safetySettings`、`tools`
- 测试证据：`internal/e2e/gemini_e2e_test.go` 覆盖 JSON mode、vision、streaming tools；`internal/e2e/cross_protocol_e2e_test.go` 覆盖 OpenAI / Anthropic -> Gemini 的 tools、JSON mode、streaming 翻译
- 结论：`支持`
- 说明：在“已实现字段”范围内，Gemini 是当前适配最完整的非 OpenAI 协议之一

### 6.4 `embedContent`

- 官方事实：底稿 `2.3 Google Gemini` 明确保留 `POST ...:embedContent`
- 代码证据：`internal/upstream/adapter_gemini_embed.go` 把 OpenAI embeddings body 翻译到 Gemini `embedContent`，并要求 body model 带 `models/` 前缀；但实现明确拒绝数组长度大于 1 的输入
- 测试证据：`internal/e2e/embeddings_e2e_test.go` 覆盖 `/v1/embeddings` -> Gemini `:embedContent`；`internal/upstream/adapter_gemini_embed_test.go` 覆盖单条输入、数组单条、批量输入拒绝
- 结论：`部分支持`
- 说明：当前只能证明“单条 text input 的兼容接入”；不能写成“完整 OpenAI embeddings 兼容”

### 6.5 `batchGenerateContent`

- 官方事实：底稿 `2.3 Google Gemini` 明确保留 `POST ...:batchGenerateContent`
- 代码证据：本轮未发现 ingress / adapter / test
- 测试证据：无
- 结论：`未支持`

---

## 7. Zhipu GLM

### 7.1 `/api/paas/v4/chat/completions`

- 官方事实：底稿国内厂商部分保留 Zhipu GLM 原生 chat path
- 代码证据：`internal/ingress/decoder_registry.go` 注册 `POST /api/paas/v4/chat/completions`；`internal/upstream/adapter_zhipu.go` 把上游 path 固定为 `/api/paas/v4/chat/completions`，并基于 `{id}.{secret}` 生成 JWT Bearer token
- 测试证据：`internal/e2e/zhipu_e2e_test.go` 覆盖 OpenAI inbound -> Zhipu upstream 与 GLM-native inbound -> GLM upstream；同时校验上游收到的是 3 段 JWT
- 结论：`支持`

### 7.2 Zhipu native streaming / tools / JSON mode / vision

- 官方事实：底稿国内厂商部分把 Zhipu 作为独立厂商协议看待，而非简单 OpenAI alias
- 代码证据：chat body 仍走 OpenAI-compatible 结构，但 ingress 与 upstream path / auth 已独立；tools、response_format、多模态内容块都沿统一链路传输
- 测试证据：`internal/e2e/zhipu_e2e_test.go` 覆盖 native stream、native tools、native streaming tools、JSON mode、vision
- 结论：`支持`

### 7.3 `/api/paas/v4/embeddings`

- 官方事实：底稿国内厂商部分保留 Zhipu embeddings 原生 path
- 代码证据：`internal/ingress/decoder_registry.go` 注册 `POST /api/paas/v4/embeddings`；`internal/upstream/adapter_zhipu_embed.go` 构造 `/api/paas/v4/embeddings` 并复用 JWT auth；`internal/upstream/transport.go` 对 `BundleGLM` / `zhipu` 走专用 embedding adapter
- 测试证据：`internal/e2e/zhipu_e2e_test.go` 覆盖 Zhipu embeddings endpoint 端到端
- 结论：`支持`

### 7.4 Thinking 字段映射

- 官方事实：底稿若后续补进 Zhipu thinking 官方字段，需再对照
- 代码证据：本轮未发现 Zhipu 专用 thinking 字段适配逻辑，更多仍沿 OpenAI-compatible 结构
- 测试证据：未见 Zhipu thinking 专项测试
- 结论：`有风险`
- 说明：chat / tools / vision / embeddings 已有证明，但“官方推理 / thinking 语义”目前没有独立证据

---

## 8. Azure OpenAI

### 8.1 Chat Completions

- 官方事实：底稿 Azure 部分要求 deployment-scoped URL 与 `api-key` 鉴权
- 代码证据：`internal/upstream/adapter_azure.go` 把 chat URL 固定为 `/openai/deployments/{deployment}/chat/completions?api-version=...`，并写 `api-key` header；同时把 OpenAI body 中的 `max_completion_tokens` 重映射到 Azure 兼容的 `max_tokens`
- 测试证据：`internal/upstream/adapter_azure_test.go` 覆盖 URL、`api-key`、默认 / 自定义 `api-version`、header 不走 Bearer
- 结论：`有风险`
- 说明：adapter 级实现明确，但本轮未发现 Azure chat e2e，尤其缺少流式 / tools / vision / error shape 的端到端证明

### 8.2 Embeddings

- 官方事实：底稿 Azure 部分包含 deployment-scoped embeddings endpoint 与 `api-key`
- 代码证据：`internal/upstream/adapter_azure_embed.go` 构造 `/openai/deployments/{deployment}/embeddings?api-version=...` 并写 `api-key`
- 测试证据：`internal/e2e/embeddings_e2e_test.go` 覆盖 Azure embeddings path、`api-key`、model substitution；`internal/upstream/adapter_azure_embed_test.go` 覆盖默认 / 自定义 `api-version`
- 结论：`支持`

---

## 9. 横向能力核验

### 9.1 Streaming

- 代码证据：OpenAI / Anthropic / Gemini / Zhipu 都有对应 streaming path 或 SSE parse / format 逻辑
- 测试证据：`internal/e2e/anthropic_e2e_test.go`、`internal/e2e/gemini_e2e_test.go`、`internal/e2e/cross_protocol_e2e_test.go`、`internal/e2e/zhipu_e2e_test.go`、`internal/e2e/responses_e2e_test.go`
- 结论：`支持，但厂商间强弱不一`
- 说明：Gemini 和 Anthropic 的跨协议流式重塑证据较充分；Azure / Doubao 缺乏同级别 streaming e2e

### 9.2 Tool calling

- 代码证据：`internal/convert/gemini.go`、`internal/ingress/decoder_gemini.go`、`internal/ingress/decoder_anthropic.go`、OpenAI / Zhipu 统一 tool_calls 链路均已存在
- 测试证据：`internal/e2e/chat_e2e_test.go`、`internal/e2e/anthropic_e2e_test.go`、`internal/e2e/gemini_e2e_test.go`、`internal/e2e/cross_protocol_e2e_test.go`、`internal/e2e/zhipu_e2e_test.go`
- 结论：`支持`

### 9.3 Vision / multimodal

- 代码证据：`internal/ingress/decoder_gemini.go` 和 `internal/ingress/decoder_anthropic.go` 能把图片内容归一化进统一内容块；OpenAI / Zhipu 仍沿统一 message parts 透传
- 测试证据：`internal/e2e/gemini_e2e_test.go`、`internal/e2e/zhipu_e2e_test.go`、`internal/e2e/cross_protocol_e2e_test.go` 有多模态覆盖；Anthropic native vision 证据相对弱
- 结论：`部分支持`

### 9.4 Structured output / JSON mode

- 代码证据：`internal/ingress/decoder_gemini.go`、`internal/convert/gemini.go`、`internal/ingress/decoder_anthropic.go` 已接入 `responseMimeType` / `responseSchema` / `output_config` / `response_format`
- 测试证据：`internal/e2e/gemini_e2e_test.go`、`internal/e2e/cross_protocol_e2e_test.go`、`internal/e2e/zhipu_e2e_test.go`
- 结论：`支持`

### 9.5 Reasoning / thinking

- 代码证据：`internal/ingress/decoder_gemini.go` 与 `internal/convert/gemini.go` 明确支持 `thinkingConfig.thinkingBudget`；`internal/ingress/decoder_anthropic.go` 保留 `thinking`；`internal/model/standard.go` 提供统一 reasoning 语义
- 测试证据：Gemini 的 thinking budget 有 unit 证明（`internal/convert/gemini_test.go`、`internal/ingress/decoder_reasoning_test.go`）；本轮未见 Anthropic / Zhipu / Azure thinking 的同等级 e2e
- 结论：`部分支持`

### 9.6 Capability matrix

- 代码证据：`internal/providercaps/types.go` 的能力声明粒度仅到 provider；`internal/providerprofile/profile.go` 也只是 provider -> bundle 的传输绑定
- 测试证据：无所谓 e2e，因为当前不存在 `(provider, model, endpoint) -> capability` 的真值表结构
- 结论：`未建立`
- 说明：这直接影响“调用前预检”和“按模型精确宣传能力”的准确性

---

## 10. 本轮验证结论

### 10.1 可视为“已验证主链路”的对象

- OpenAI chat / embeddings
- Anthropic messages
- Gemini generateContent
- Gemini streamGenerateContent（主链路层面）
- Zhipu chat / embeddings
- Azure embeddings

### 10.2 只能写“部分支持 / 有风险”的对象

- OpenAI Responses：当前仅 compatible mode
- Gemini stream：官方流式 URL query 细节未单独校准
- Gemini embeddings：仅单条输入
- Anthropic prompt caching：仅 TTL 观测信号抽取
- Azure chat：仅 adapter / unit 级证明
- Doubao chat：有 adapter，缺少 e2e
- OpenAI-compatible 族的大部分厂商：主要依赖共用链路，没有厂商级逐项验证

### 10.3 明确未支持 / 未对齐项

- Anthropic `/v1/messages/count_tokens`
- Anthropic `/v1/messages/batches`
- Gemini `batchGenerateContent`
- Doubao 官方 embeddings path 对齐
- `(provider, model, endpoint) -> capability` 三维能力真值表

---

## 11. 与 gap 文档的衔接

基于本文件，后续 gap 文档建议优先落以下 6 个问题：

1. Gemini 流式 URL 细节与官方文档是否完全一致
2. Doubao embeddings 是否必须改成官方 `/api/v3/embeddings`
3. Gemini embeddings 批量输入缺口
4. Responses native passthrough 缺失
5. Prompt cache 统一语义层缺失
6. Capability matrix 三维真值表缺失
