# 国内外主流模型厂商 / 模型 / 能力 / 接口官方事实底稿 (2026-05-16)

> 命名说明：本文件原名 `2026-05-16-supported-vendors-and-models.md`，容易被误解成“网关已经支持哪些 vendor / model”。
>
> 现改为更准确的命名：**主流厂商 / 模型 / 能力 / 接口官方事实底稿**。
>
> 目的：沉淀**仅来自厂商官方资料**的事实，用作后续网关代码对齐、协议测试验证、gap 分析、测试矩阵设计的唯一外部事实底座。

---

## 0. 本底稿的边界

### 0.1 只写什么

- 厂商官方模型 ID
- 厂商官方公开 API 入口
- 厂商官方鉴权方式
- 厂商官方明确宣称的能力
- 厂商官方接口调用形态：路径、头、必填字段、常见可选字段、成功响应形态、官方错误码
- 厂商官方上下文、版本、弃用说明

### 0.2 不写什么

- 网关已支持 / 未支持 / 部分支持
- 当前仓库是否已有 adapter / ingress / e2e
- 任何代码结论、测试结论、商业优先级、gap 判断
- 非官方博客、社区帖子、业界猜测、训练数据补全

### 0.3 不确定信息的处理方式

如果本轮无法从公开官方页面**稳定、逐字、可复核**提取某项事实：

- 明确写“本轮未从官方源稳定提取到该字段”
- 不用非官方资料补齐
- 留待后续重新抓取或登录态核验时补充

### 0.4 本版增强点

相对上一版，本版重点补了两类内容：

1. 把文档定位从“支持的 vendor 列表”纠正为“厂商 / 模型 / 能力 / 接口事实底稿”
2. 新增“**接口对接详单**”：尽量回答“怎么调用、哪些字段必填、成功返回什么、常见错误码是什么”

说明：由于部分厂商官方文档是 JS 渲染页、控制台页或登录态页，本版优先把**可稳定提取的公开官方接口事实**补齐；未稳定提取到的字段不做猜测补全。

---

## 1. 阅读方式

### 1.1 如果你的目标是“按厂商做接入”

先看：

- 第 2 节 厂商索引
- 第 3 节 接口对接详单
- 第 4 节 厂商到协议剖面的映射

### 1.2 如果你的目标是“按协议族做网关适配”

优先看：

- `3.1 OpenAI-compatible Chat Completions`
- `3.2 OpenAI-compatible Responses`
- `3.3 OpenAI-compatible Embeddings`
- `3.4 Anthropic Messages`
- `3.5 Gemini generateContent / streamGenerateContent / embedContent`
- `3.6 Cohere V2`
- `3.7 Zhipu BigModel / GLM 模型 API`
- `3.8 Azure OpenAI deployment-scoped API`

### 1.3 本文中“参数详细度”的口径

- `必填字段`：官方文档明确要求，没有它不能形成合法请求
- `常见可选字段`：官方文档明确存在，且是对接中高频会遇到的字段
- `未完整枚举`：表示官方页面还有更多字段，但本版先列接入时最关键的一层；后续可继续补全

---

## 2. 厂商索引（官方事实）

### 2.1 OpenAI

官方源：

- https://platform.openai.com/docs/api-reference/chat/create
- https://platform.openai.com/docs/api-reference/responses/create
- https://platform.openai.com/docs/api-reference/embeddings/create
- https://platform.openai.com/docs/guides/error-codes/api-errors
- https://github.com/openai/openai-openapi

本轮保留的主力模型 ID（来自官方文档 / OpenAPI 文本）：

- `gpt-5`
- `gpt-5-mini`
- `gpt-5.4`
- `gpt-4o`
- `gpt-4o-mini`
- `o4-mini`
- `o3-mini`
- `text-embedding-3-small`
- `text-embedding-3-large`
- `gpt-realtime`
- `gpt-image-1`
- `whisper-1`

官方主入口：

- `POST /v1/chat/completions`
- `POST /v1/responses`
- `POST /v1/embeddings`
- 其他音频、图像、文件、batch、fine-tuning、models 端点见官方 OpenAPI

官方鉴权：

- `Authorization: Bearer $OPENAI_API_KEY`

官方对接摘要：

- Chat Completions、Responses、Embeddings 是三条独立入口，不应混为同一个协议
- Chat Completions 最小请求需要 `model` 和 `messages`
- Responses 最小请求需要 `model` 和 `input`
- Embeddings 最小请求需要 `model` 和 `input`
- OpenAI 官方 embeddings 文档明确写出：`text-embedding-3-small` 和 `text-embedding-3-large` 最多支持 8192 input tokens；单次请求的输入数组最多 2048 项；总输入 token 上限 300,000
- OpenAI 官方错误码页把常见错误状态列为 `400/401/403/404/422/429/500/503`

对接时优先关注的官方文档：

- Chat: https://platform.openai.com/docs/api-reference/chat/create
- Responses: https://platform.openai.com/docs/api-reference/responses/create
- Embeddings: https://platform.openai.com/docs/api-reference/embeddings/create
- Errors: https://platform.openai.com/docs/guides/error-codes/api-errors

---

### 2.2 Anthropic

官方源：

- https://docs.anthropic.com/en/api/messages
- https://docs.anthropic.com/en/api/messages-count-tokens
- https://docs.anthropic.com/en/api/message-batches
- https://docs.anthropic.com/en/api/errors
- https://docs.anthropic.com/en/docs/about-claude/models/overview

本轮保留的主力模型 ID（来自官方模型概览页）：

- `claude-opus-4-1`
- `claude-opus-4-7`
- `claude-sonnet-4-5`
- `claude-sonnet-4-6`
- `claude-haiku-4-5`

官方主入口：

- `POST /v1/messages`
- `POST /v1/messages/count_tokens`
- `POST /v1/messages/batches`

官方鉴权与必需头：

- `x-api-key: $ANTHROPIC_API_KEY`
- `anthropic-version: 2023-06-01`
- 可选 `anthropic-beta: ...`

官方明确能力：

- vision
- tool use
- prompt caching
- extended thinking
- structured outputs
- batches

官方对接摘要：

- Messages API 是 Anthropic 的主协议，最小请求必须包含 `model`、`max_tokens`、`messages`
- Anthropic 官方强调 Messages API 是无状态的；需要完整对话上下文时，应在每次请求中显式发送历史消息
- Count Tokens API 用于在真正生成前估算 token 数；官方文档明确可用于包含 `system`、`tools`、图片、PDF、缓存控制等请求
- Message Batches API 是独立入口，官方文档明确存在批量处理语义
- Anthropic 官方错误页单独列出 `400/401/403/404/413/429/500/529`

对接时优先关注的官方文档：

- Messages: https://docs.anthropic.com/en/api/messages
- Count Tokens: https://docs.anthropic.com/en/api/messages-count-tokens
- Message Batches: https://docs.anthropic.com/en/api/message-batches
- Errors: https://docs.anthropic.com/en/api/errors

---

### 2.3 Google Gemini

官方源：

- https://ai.google.dev/api?hl=zh-cn
- https://ai.google.dev/gemini-api/docs/models
- https://cloud.google.com/vertex-ai/generative-ai/docs/learn/models

本轮可稳定确认的接口族：

- `generateContent`
- `streamGenerateContent`
- `embedContent`
- `batchGenerateContent`

官方公开鉴权：

- `x-goog-api-key: $GEMINI_API_KEY`
- 或 query 参数 `key=...`

官方对接摘要：

- Gemini API 公开文档同时存在 `v1beta` 与 `v1` 版本语义；官方 API versions 文档说明某些 beta 功能只在 `v1beta` 可用
- `generateContent` / `streamGenerateContent` 的最小请求主体是 `contents`
- `generateContent` 常见参数集中在 `systemInstruction`、`tools`、`safetySettings`、`generationConfig`
- `embedContent` 除 `model`、`content` 外，官方 embeddings 文档还给出 `taskType`、`title`、`outputDimensionality`
- Gemini 官方 embeddings 文档明确存在多模态 embedding 用法，示例覆盖文本、图片、音频、视频、PDF
- Gemini 官方 troubleshooting 文档列出常见错误状态：`400/403/404/429/500/503`

对接时优先关注的官方文档：

- API reference: https://ai.google.dev/api?hl=zh-cn
- Models: https://ai.google.dev/gemini-api/docs/models
- API versions: https://ai.google.dev/gemini-api/docs/api-versions
- Embeddings: https://ai.google.dev/gemini-api/docs/embeddings
- Troubleshooting / errors: https://ai.google.dev/gemini-api/docs/troubleshooting

说明：Gemini 全量模型 ID、每个模型的上下文 / 生命周期，本轮未从单一公开官方页面稳定抽出完整清单，因此不做非官方补全。

---

### 2.4 Cohere

官方源：

- https://docs.cohere.com/v2/reference/chat
- https://docs.cohere.com/v2/reference/embed
- https://docs.cohere.com/v2/reference/rerank
- https://docs.cohere.com/v2/docs/models

本轮保留的主力模型 ID：

- `command-a-03-2025`
- `command-a-reasoning-08-2025`
- `command-a-vision`
- `embed-v4.0`
- `rerank-v3.5`
- `command-r-plus-08-2024`
- `command-r-08-2024`

官方主入口：

- `POST https://api.cohere.com/v2/chat`
- `POST https://api.cohere.com/v2/embed`
- `POST https://api.cohere.com/v2/rerank`
- `POST https://api.cohere.com/v1/transcribe`

官方鉴权：

- `Authorization: Bearer $COHERE_API_KEY`

官方对接摘要：

- Cohere 的主接口不是 OpenAI Chat Completions，而是 V2 的 `chat` / `embed` / `rerank`
- `POST /v2/chat` 最小请求需要 `model` 和 `messages`
- `POST /v2/embed` 最小请求需要 `model`、`input_type`、`embedding_types`，以及至少一种输入数组（例如 `texts`）
- `POST /v2/rerank` 最小请求需要 `model`、`query`、`documents`
- Cohere 官方 reference 页可见常见错误状态：`400/401/403/404/422/429/498/499`

---

### 2.5 Mistral

官方源：

- https://docs.mistral.ai/getting-started/models/models_overview/
- https://docs.mistral.ai/api/

本轮保留的主力模型 ID：

- `codestral-25-08`
- `codestral-25-01`
- `codestral-mamba`
- `codestral-embed-25-05`
- `devstral-medium-2507`
- `devstral-small-2`

官方主入口：

- `POST https://api.mistral.ai/v1/chat/completions`

官方鉴权：

- `Authorization: Bearer $MISTRAL_API_KEY`

官方对接摘要：

- Mistral 官方 API reference 明确存在 `chat/completions` 与 `embeddings`
- Chat Completions 最小请求需要 `model` 和 `messages`
- 官方 chat 文档中可见高频参数包括 `temperature`、`top_p`、`max_tokens`、`stream`、`tools`、`tool_choice`、`response_format`
- Mistral 官方错误词汇表可见常见 HTTP 状态覆盖 `400/401/403/404/422/429/500`

说明：Mistral 公开文档体系存在更多 endpoint；本版先保留当前对网关最相关的 chat / code / embedding 事实。

---

### 2.6 Groq

官方源：

- https://console.groq.com/docs/models
- https://console.groq.com/docs/openai

本轮保留的模型 ID：

- `llama-3.3-70b-versatile`
- `llama-3.1-8b-instant`
- `llama-4-maverick-17b-128e-instruct`
- `llama-4-scout-17b-16e-instruct`
- `gpt-oss-120b`
- `gpt-oss-20b`
- `kimi-k2-instruct`
- `whisper-large-v3`
- `whisper-large-v3-turbo`

官方主入口：

- `POST https://api.groq.com/openai/v1/chat/completions`

官方鉴权：

- `Authorization: Bearer $GROQ_API_KEY`

官方对接摘要：

- Groq 官方文档明确提供 OpenAI-compatible endpoint，基础路径为 `/openai/v1`
- 官方 OpenAI compatibility 文档明确指出：可通过替换 base URL 与 API key 的方式复用 OpenAI SDK
- `chat/completions` 是 Groq 官方 API reference 中的核心入口
- Groq 官方文档还明确提到 Responses API、模型、错误码与速率限制等配套文档入口

对接时优先关注的官方文档：

- OpenAI compatibility: https://console.groq.com/docs/openai
- API reference: https://console.groq.com/docs/api-reference
- Models: https://console.groq.com/docs/models

---

### 2.7 DeepSeek

官方源：

- https://api-docs.deepseek.com/api/create-chat-completion
- https://api-docs.deepseek.com/api/create-embeddings
- https://api-docs.deepseek.com/quick_start/pricing
- https://api-docs.deepseek.com/quick_start/error_codes

官方文档中可见的模型信息：

- `deepseek-v4-flash`
- `deepseek-v4-pro`
- `deepseek-chat`
- `deepseek-reasoner`
- `deepseek-v4`

说明：上述模型 ID 来自不同官方页面；本版按“官方页面出现过”保留，不自行推断它们之间的别名关系。

官方主入口：

- `POST https://api.deepseek.com/v1/chat/completions`
- `POST https://api.deepseek.com/v1/embeddings`
- `GET https://api.deepseek.com/v1/models`

官方鉴权：

- `Authorization: Bearer $DEEPSEEK_API_KEY`

官方文档明确说明：

- API 格式兼容 OpenAI
- 也提供与 Anthropic 兼容的接入方式文档入口

---

### 2.8 Moonshot Kimi

官方源：

- https://platform.moonshot.cn/docs/guide/start-using-kimi-api
- https://platform.moonshot.cn/docs/guide/use-kimi-k2.5
- https://platform.moonshot.cn/docs/api-reference/chat-completion

本轮可稳定提取到的模型 ID：

- `kimi-k2.5`
- `kimi-k2-0905-preview`
- `kimi-k2-0711-preview`
- `kimi-k2-turbo-preview`
- `kimi-k2-thinking`
- `kimi-k2-thinking-turbo`
- `moonshot-v1-8k`
- `moonshot-v1-32k`
- `moonshot-v1-128k`
- `moonshot-v1-8k-vision-preview`
- `moonshot-v1-32k-vision-preview`
- `moonshot-v1-128k-vision-preview`

官方主入口：

- `POST https://api.moonshot.cn/v1/chat/completions`

官方鉴权：

- `Authorization: Bearer $MOONSHOT_API_KEY`

官方文档明确说明：

- Kimi API 兼容 OpenAI API 格式

---

### 2.9 Zhipu BigModel / GLM

官方源：

- https://docs.bigmodel.cn/cn/guide/develop/http/introduction
- https://docs.bigmodel.cn/api-reference/模型-api/对话补全
- https://docs.bigmodel.cn/api-reference/模型-api/文本嵌入
- https://docs.bigmodel.cn/api-reference/模型-api/文本重排序
- https://docs.bigmodel.cn/cn/api/api-code

本轮保留的公开模型 / 接口族信息：

- 对话补全页可见常用模型选项：`glm-5.1`、`glm-5-turbo`、`glm-5`、`glm-4.7`、`glm-4.7-flash`、`glm-4.7-flashx`、`glm-4.6`、`glm-4.5-air`、`glm-4.5-airx`、`glm-4.5-flash`、`glm-4-flash-250414`、`glm-4-flashx-250414`
- 文本嵌入页可见模型选项：`embedding-3`、`embedding-2`
- 文本重排序页可见模型选项：`rerank`

官方主入口：

- `POST https://open.bigmodel.cn/api/paas/v4/chat/completions`
- `POST https://open.bigmodel.cn/api/paas/v4/embeddings`
- `POST https://open.bigmodel.cn/api/paas/v4/rerank`

官方鉴权：

- HTTP 调用页明确支持 `Authorization: Bearer YOUR_API_KEY`
- 同一页也给出 `Authorization: Bearer <JWT Token>` 的鉴权写法

---

### 2.10 Qwen / DashScope

官方源：

- https://help.aliyun.com/zh/model-studio/models
- https://help.aliyun.com/zh/model-studio/text-generation/
- https://help.aliyun.com/zh/model-studio/compatibility-of-openai-with-dashscope
- https://help.aliyun.com/zh/model-studio/embedding-interfaces-compatible-with-openai
- https://help.aliyun.com/zh/model-studio/text-embedding-synchronous-api
- https://help.aliyun.com/zh/model-studio/error-code

本轮可稳定提取的模型 ID：

- `qwen3.6-max-preview`
- `qwen3.6-plus`
- `qwen3.6-flash`
- `qwen3.5-omni-plus`
- `qwen3.5-omni-plus-realtime`
- `qwen-image-2.0-pro`
- `text-embedding-v4`
- `text-embedding-v3`
- `qwen3-rerank`

官方主入口：

- DashScope 原生文本生成：`POST https://dashscope.aliyuncs.com/api/v1/services/aigc/text-generation/generation`
- DashScope 原生文本向量：`POST https://dashscope.aliyuncs.com/api/v1/services/embeddings/text-embedding/text-embedding`
- OpenAI-compatible：`POST https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions`
- OpenAI-compatible embeddings：`POST https://dashscope.aliyuncs.com/compatible-mode/v1/embeddings`
- 国际站 OpenAI-compatible：`POST https://dashscope-intl.aliyuncs.com/compatible-mode/v1/chat/completions`
- 金融云 OpenAI-compatible：`POST https://dashscope-finance.aliyuncs.com/compatible-mode/v1/chat/completions`

官方鉴权：

- `Authorization: Bearer $DASHSCOPE_API_KEY`

---

### 2.11 Doubao / Volcengine Ark

官方源：

- https://www.volcengine.com/docs/82379/1330310
- https://www.volcengine.com/docs/82379/1298454
- https://www.volcengine.com/docs/82379/1400320

本轮保留的模型 ID：

- `doubao-seed-1-6`
- `doubao-seed-1-6-flash`
- `doubao-seed-1-6-vision`
- `doubao-seed-1-8`
- `doubao-seed-2-0-code`
- `doubao-seed-2-0-lite`
- `doubao-1-5-pro-32k`
- `doubao-1-5-lite-32k`
- `doubao-1-5-vision-pro-32k`
- `doubao-embedding-vision`

官方主入口：

- `POST https://ark.cn-beijing.volces.com/api/v3/chat/completions`
- `POST https://ark.cn-beijing.volces.com/api/v3/embeddings`

官方文档导航中可见的能力入口：

- Chat API
- Responses API
- 上下文缓存 / Context Cache API
- Batch Chat API
- 向量化 / Embeddings API

官方鉴权：

- `Authorization: Bearer $VOLC_API_KEY`

说明：本轮对 Doubao 的字段级参数表补充到 chat / embeddings 主路径；Responses / Context Cache / Batch Chat 的字段级细项留待下一轮继续从官方页细化提取。

---

### 2.12 Hunyuan

官方源：

- https://cloud.tencent.com/document/product/1729/97731
- https://cloud.tencent.com/document/product/1729/97732
- https://cloud.tencent.com/document/product/1729/111008
- https://cloud.tencent.com/document/product/1729/111007

本轮可稳定保留的事实：

- 官方文档存在腾讯云原生调用方式
- 官方文档存在 OpenAI-compatible 接口说明
- 原生域名文档中可见 `hunyuan.tencentcloudapi.com`
- OpenAI-compatible 文档中可见 `https://api.hunyuan.cloud.tencent.com/v1`

官方主入口：

- 原生腾讯云接口：`POST https://hunyuan.tencentcloudapi.com`
- OpenAI-compatible：`POST https://api.hunyuan.cloud.tencent.com/v1/chat/completions`

官方鉴权：

- OpenAI-compatible：Bearer API Key
- 原生接口：腾讯云签名体系

说明：本轮未从公开官方页面稳定提取到完整模型列表，因此不做非官方补录。

---

### 2.13 Azure OpenAI

官方源：

- https://learn.microsoft.com/en-us/azure/ai-services/openai/reference
- https://learn.microsoft.com/en-us/azure/ai-services/openai/how-to/switching-endpoints

官方事实：

- Azure OpenAI 通过 `deployment_id` 暴露模型，而不是直接把模型 ID 放进 URL
- 同一 API 语义受 deployment 与 `api-version` 共同约束

官方主入口形态：

- `POST https://{resource}.openai.azure.com/openai/deployments/{deployment_id}/chat/completions?api-version={ver}`
- `POST https://{resource}.openai.azure.com/openai/deployments/{deployment_id}/embeddings?api-version={ver}`

官方鉴权：

- `api-key: $AZURE_OPENAI_KEY`

官方 API version 示例（官方文档页面可见）：

- `2024-02-01`
- `2024-10-21`
- `2025-01-01-preview`

官方对接摘要：

- Azure OpenAI 与 OpenAI 官方最大的接口差异在于：URL 中必须使用 `deployment_id`，而不是直接把模型 ID 放进路径
- Azure 官方 switching-endpoints 文档明确说明：在 Azure OpenAI 中，`model` 参数应使用 deployment name
- Azure 官方文档明确要求 query 中携带 `api-version`
- Azure embeddings 文档明确存在 deployment-scoped embeddings endpoint
- Azure switching-endpoints 文档明确写出：对 `text-embedding-ada-002`，输入数组最多支持 2048 items

---

## 3. 官方接口对接详单

### 3.1 OpenAI-compatible Chat Completions 剖面

适用厂商（官方文档明确提供该形态或兼容该形态）：

- OpenAI
- DeepSeek
- Moonshot Kimi
- DashScope OpenAI-compatible
- Doubao Ark Chat API（路径不同，但 body 形态近似 OpenAI）
- Groq OpenAI endpoint
- Hunyuan OpenAI-compatible
- Azure OpenAI（URL / auth 特殊，但 body 语义仍是该协议族）

官方主路径：

- OpenAI：`POST /v1/chat/completions`
- DeepSeek：`POST /v1/chat/completions`
- Moonshot：`POST /v1/chat/completions`
- DashScope：`POST /compatible-mode/v1/chat/completions`
- Groq：`POST /openai/v1/chat/completions`
- Doubao：`POST /api/v3/chat/completions`
- Hunyuan：`POST /v1/chat/completions`
- Azure：deployment-scoped `/chat/completions?api-version=...`

鉴权：

- 大多数 OpenAI-compatible 厂商使用 `Authorization: Bearer ...`
- Azure OpenAI 使用 `api-key`

调用时的固定要素：

- 请求方法：`POST`
- 请求体编码：`application/json`
- 非流式响应：`application/json`
- 流式响应：`text/event-stream`

最小合法请求骨架（按 OpenAI 官方 chat reference）：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | 要调用的模型 ID |
| `messages` | 是 | 对话消息数组 |
| `messages[].role` | 是 | 消息角色，如 `system` / `user` / `assistant` / `tool` |
| `messages[].content` | 是 | 消息内容；可为文本或多模态内容块 |

补充说明：

- OpenAI 官方 chat 文档把 `messages` 描述为“按顺序输入给模型的消息列表”
- 在多模态场景下，`content` 可以是内容块数组，而不只是纯字符串
- 工具调用通过 `tools` 和 `tool_choice` 表达；工具本体是 function schema

OpenAI 官方文档中可见的高频可选字段：

| 字段 | 含义 |
| --- | --- |
| `stream` | 是否以流式增量返回 |
| `temperature` | 采样温度 |
| `top_p` | nucleus sampling 参数 |
| `max_completion_tokens` | 输出 token 上限 |
| `tools` | 可调用工具定义 |
| `tool_choice` | 工具调用策略 |
| `response_format` | 结构化输出 / JSON 输出约束 |
| `reasoning_effort` | 推理强度档位 |
| `store` | 是否允许服务端保存结果 |
| `metadata` | 调用侧自定义元数据 |
| `user` | 终端用户标识 |

OpenAI 官方文档中可见的其他重要字段：

| 字段 | 含义 |
| --- | --- |
| `modalities` | 请求文本或音频等输出模态 |
| `audio` | 当输出模态包含音频时的音频参数，如 `format`、`voice` |
| `presence_penalty` | 主题新颖性惩罚 |
| `frequency_penalty` | 重复惩罚 |
| `logit_bias` | 对指定 token 的采样偏置 |
| `logprobs` | 是否返回输出 token 的 log probabilities |
| `top_logprobs` | 返回每步 top log probabilities 的数量 |
| `prediction` | Predicted Outputs 相关配置 |
| `prompt_cache_key` | OpenAI prompt cache key |
| `prompt_cache_retention` | Prompt cache 保留策略 |
| `service_tier` | 服务层级选择 |

请求示意（字段骨架）：

```json
{
  "model": "gpt-4o",
  "messages": [
    {"role": "system", "content": "You are a helpful assistant."},
    {"role": "user", "content": "Hello"}
  ],
  "stream": false,
  "temperature": 1,
  "tools": [],
  "response_format": {"type": "text"}
}
```

角色补充说明：

- OpenAI 官方示例中可见 `developer`、`user`、`assistant` 等角色
- 在工具 / 函数调用场景下，文档中也可见 `tool` / `function` 相关消息语义

成功返回：

- 非流式：HTTP `200 OK`，JSON body 通常包含：
  - `id`
  - `object`
  - `model`
  - `choices`
  - `usage`
- 流式：HTTP `200 OK`，`text/event-stream`

返回体阅读重点：

- `choices[].message`：非流式主回答
- `choices[].finish_reason`：本轮停止原因
- `usage`：本次调用 token 统计

OpenAI 官方错误码页可见的常见错误状态：

- `400 Bad Request`
- `401 Unauthorized`
- `403 Forbidden`
- `404 Not Found`
- `422 Unprocessable Entity`
- `429 Too Many Requests`
- `500 Internal Server Error`
- `503 Service Unavailable`

本轮已稳定提取到的 OpenAI 官方限制事实：

- Chat / Responses 的完整字段全集见官方 API reference 与 OpenAPI；本版先展开对接时最高频的字段层
- Embeddings 官方文档明确给出 `text-embedding-3-small` 与 `text-embedding-3-large` 的输入限制：单条输入最多 8192 tokens、输入数组最多 2048 items、单次请求总输入 token 上限 300,000

说明：

- 对 DeepSeek / Moonshot / DashScope compatible / Hunyuan compatible 这类厂商，如果官方文档明确写“兼容 OpenAI API”，则**请求体与响应体应优先按该剖面理解**；厂商自己的特殊字段、特殊错误码以各自官方页为准。
- 如果是 Azure OpenAI，同样的 body 语义仍可参考该剖面，但 URL、鉴权头、deployment 与 `api-version` 需要按 Azure 文档单独处理。

---

### 3.2 OpenAI Responses 剖面

主要官方来源：

- https://platform.openai.com/docs/api-reference/responses/create

官方路径：

- `POST /v1/responses`

官方鉴权：

- `Authorization: Bearer $OPENAI_API_KEY`

调用时的固定要素：

- 请求方法：`POST`
- 请求体编码：`application/json`
- 非流式响应：`application/json`
- 流式响应：`text/event-stream`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | 要调用的模型 ID |
| `input` | 是 | 输入内容，可为字符串或结构化 input items |

官方文档中可见的高频可选字段：

| 字段 | 含义 |
| --- | --- |
| `instructions` | 对当前 response 的附加指令 |
| `stream` | 是否以流式事件返回 |
| `tools` | 可调用工具定义 |
| `tool_choice` | 工具选择策略 |
| `reasoning` | 推理相关配置 |
| `metadata` | 自定义元数据 |
| `user` | 终端用户标识 |
| `max_output_tokens` | 输出 token 上限 |
| `previous_response_id` | 将本次请求接到某个已有 response 之后 |
| `store` | 是否允许服务端保存此轮结果 |
| `truncation` | 上下文超限时的截断策略 |

OpenAI 官方文档中可见的其他重要字段：

| 字段 | 含义 |
| --- | --- |
| `parallel_tool_calls` | 是否允许并行工具调用 |
| `prompt` | 以 prompt template 引用作为输入来源 |
| `include` | 控制是否返回额外输出片段 |
| `text` | 文本输出相关配置 |
| `conversation` | 会话语义相关字段 |

请求示意（字段骨架）：

```json
{
  "model": "gpt-5",
  "input": "Hello",
  "instructions": "Be concise",
  "stream": false,
  "tools": [],
  "reasoning": {},
  "max_output_tokens": 1024
}
```

输入补充说明：

- Responses 官方文档强调 `input` 不只是纯字符串，也可以是结构化 input items
- 文档中可见 image inputs、tool outputs、prompt template 引用等扩展输入语义

成功返回：

- 非流式：HTTP `200 OK`，返回 `response` 对象
- 流式：HTTP `200 OK`，`text/event-stream`

返回体阅读重点：

- 顶层是 `response` 语义对象，不是 chat completion object
- 流式下返回的是事件序列，而不是单纯的 `choices[].delta` 形态

常见错误状态：

- 与 OpenAI 通用 API 错误码体系一致，官方错误码页可见 `400/401/403/404/422/429/500/503`

说明：

- 本版把 Responses 单列，是因为它与 Chat Completions 在请求入口和响应事件模型上是两套独立协议，不应混在一起理解。
- 对接方如果只实现了 OpenAI Chat Completions SDK 语义，不能自动推导为已经支持 Responses。

---

### 3.3 OpenAI-compatible Embeddings 剖面

适用厂商：

- OpenAI
- DeepSeek
- Azure OpenAI（deployment-scoped URL）
- Doubao（官方路径不同）
- 以及公开提供 OpenAI-compatible embeddings 的其他厂商

主要官方来源：

- https://platform.openai.com/docs/api-reference/embeddings/create
- https://api-docs.deepseek.com/api/create-embeddings

官方路径：

- OpenAI：`POST /v1/embeddings`
- DeepSeek：`POST /v1/embeddings`
- Doubao：`POST /api/v3/embeddings`
- Azure：deployment-scoped `/embeddings?api-version=...`

调用时的固定要素：

- 请求方法：`POST`
- 请求体编码：`application/json`
- 响应编码：`application/json`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | 要调用的 embedding 模型 ID |
| `input` | 是 | 待向量化的字符串或输入数组 |

OpenAI 官方文档中可见的高频可选字段：

| 字段 | 含义 |
| --- | --- |
| `encoding_format` | 向量编码格式 |
| `dimensions` | 请求裁剪后的输出维度 |
| `user` | 终端用户标识 |

输入限制补充说明：

- OpenAI embeddings 官方文档明确：输入不能为空字符串
- 输入既可以是单条字符串，也可以是字符串数组或 token array

请求示意（字段骨架）：

```json
{
  "model": "text-embedding-3-large",
  "input": "hello world",
  "encoding_format": "float"
}
```

成功返回：

- HTTP `200 OK`
- JSON body 通常包含：
  - `object: "list"`
  - `data`
  - `model`
  - `usage`

补充说明：

- OpenAI 官方 embeddings 文档对输入规模给出了显式上限，实际接入时应同时校验单条 token 上限、数组元素数和总 token 上限

常见错误状态：

- 通常沿用各厂商通用 API 错误码体系
- OpenAI 官方错误码页可见 `400/401/403/404/422/429/500/503`
- DeepSeek 官方错误码页可见 `400/401/402/422/429/500/503`

说明：

- 即使都叫 embeddings，不同厂商对批量输入、维度裁剪、编码格式的支持可能不同，必须以各自官方 reference 为准。

---

### 3.4 Anthropic Messages / Count Tokens / Batches 剖面

主要官方来源：

- https://docs.anthropic.com/en/api/messages
- https://docs.anthropic.com/en/api/messages-count-tokens
- https://docs.anthropic.com/en/api/message-batches
- https://docs.anthropic.com/en/api/errors

#### 3.4.1 `POST /v1/messages`

鉴权与头：

- `x-api-key: $ANTHROPIC_API_KEY`
- `anthropic-version: 2023-06-01`
- 可选 `anthropic-beta`

调用时的固定要素：

- 请求方法：`POST`
- 请求体编码：`application/json`
- 非流式响应：`application/json`
- 流式响应：Anthropic 官方事件流

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | 要调用的 Claude 模型 |
| `max_tokens` | 是 | 最多输出 token 数 |
| `messages` | 是 | 对话消息数组 |

官方文档中可见的高频可选字段：

| 字段 | 含义 |
| --- | --- |
| `system` | 系统提示词 |
| `temperature` | 采样温度 |
| `top_p` | nucleus sampling 参数 |
| `top_k` | top-k 采样参数 |
| `stop_sequences` | 停止序列 |
| `stream` | 是否流式返回 |
| `tools` | 工具定义 |
| `tool_choice` | 工具选择策略 |
| `thinking` | 扩展推理配置 |
| `metadata` | 调用元数据 |

Anthropic 官方文档中可见的其他重要字段：

| 字段 | 含义 |
| --- | --- |
| `container` | 请求容器复用语义相关字段 |
| `mcp_servers` | Model Context Protocol 服务器配置 |
| `service_tier` | 服务层级 |
| `context_management` | 上下文管理配置 |

请求示意（字段骨架）：

```json
{
  "model": "claude-sonnet-4-5",
  "max_tokens": 1024,
  "messages": [
    {"role": "user", "content": "Hello"}
  ],
  "system": "You are a helpful assistant.",
  "stream": false,
  "tools": []
}
```

消息内容补充说明：

- Anthropic `messages[].content` 官方文档支持字符串或内容块数组
- 内容块数组语义可覆盖文本、图像、工具调用等多种 block

成功返回：

- 非流式：HTTP `200 OK`，message 对象
- 流式：HTTP `200 OK`，SSE 事件流

返回体阅读重点：

- `id`
- `type`
- `role`
- `content`
- `model`
- `stop_reason`
- `usage`

Anthropic 官方错误页可见的常见状态：

- `400 invalid_request_error`
- `401 authentication_error`
- `403 permission_error`
- `404 not_found_error`
- `413 request_too_large`
- `429 rate_limit_error`
- `500 api_error`
- `529 overloaded_error`

本轮已稳定提取到的 Anthropic 官方限制事实：

- Messages API 是无状态接口；需要完整上下文时，应由调用方在每次请求中显式发送历史消息
- Count Tokens API 官方文档明确支持用于包含 `system`、`tools`、图片、PDF、缓存控制等消息体的 token 估算
- Anthropic 官方错误页明确指出：`429` 既可能来自账户级 rate limit，也可能来自平台加速限制；`529` 表示 API 暂时过载

#### 3.4.2 `POST /v1/messages/count_tokens`

用途：

- 官方用于在真正生成前估算输入 token 数

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | 目标模型 ID |
| `messages` | 是 | 用于估算 token 的消息数组 |

常见可选字段：

- `system`
- `tools`
- `thinking`

补充说明：

- Count Tokens 官方文档明确该接口不是生成接口，而是只返回 token 统计

请求示意（字段骨架）：

```json
{
  "model": "claude-sonnet-4-5",
  "messages": [
    {"role": "user", "content": "Hello"}
  ],
  "system": "You are a helpful assistant."
}
```

成功返回：

- HTTP `200 OK`
- 返回 token 统计对象

#### 3.4.3 `POST /v1/messages/batches`

用途：

- 官方用于批量消息请求处理

本轮稳定提取到的事实：

- 官方存在 message batches 端点
- 端点路径是 `POST /v1/messages/batches`
- 官方文档示例中，batch 请求的核心是 `requests` 数组；数组中的每一项包含自定义 ID 与一组 message params
- 详细的字段级 request schema 本轮未完整逐字段摘录，后续可继续从官方 API reference 细化补充

---

### 3.5 Gemini API 剖面

主要官方来源：

- https://ai.google.dev/api?hl=zh-cn
- https://ai.google.dev/gemini-api/docs/models
- https://ai.google.dev/gemini-api/docs/embeddings

#### 3.5.1 `POST ...:generateContent`

路径形态：

- `POST https://generativelanguage.googleapis.com/v1beta/models/{model}:generateContent`

鉴权：

- `x-goog-api-key: $GEMINI_API_KEY`
- 或 query 参数 `key=...`

调用时的固定要素：

- 请求方法：`POST`
- 请求体编码：`application/json`
- 响应编码：`application/json`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `contents` | 是 | 输入内容数组，是 Gemini 请求主体 |

补充说明：

- Gemini 官方文档中，`contents` 由 `Content` 组成；每个 `Content` 又由 `parts` 组成
- 常见 `parts` 至少包括文本 part；多模态场景还会有其他媒体 part
- `generationConfig` 是 Gemini 生成参数的主要容器；OpenAI 风格参数通常不能直接平移成顶层字段

官方文档中可见的高频可选字段：

| 字段 | 含义 |
| --- | --- |
| `systemInstruction` | 系统级指令 |
| `tools` | 工具 / function declarations |
| `toolConfig` | 工具调用策略 |
| `safetySettings` | 安全策略 |
| `generationConfig` | 生成参数配置容器 |

Gemini 官方文档中可见的输入能力说明：

- 生成内容接口支持文本、图片、音频、代码、工具等能力形态
- 安全设置是按 `SafetyCategory` 维度配置；若某类别未显式传入，则使用该类别默认安全设置

请求示意（字段骨架）：

```json
{
  "contents": [
    {
      "parts": [
        {"text": "Hello"}
      ]
    }
  ],
  "systemInstruction": {
    "parts": [
      {"text": "You are a helpful assistant."}
    ]
  },
  "generationConfig": {
    "temperature": 1
  }
}
```

系统指令补充说明：

- Gemini 官方文档将 `systemInstruction` 也建模为 `Content`
- 这意味着系统提示与普通内容一样，也由 `parts` 组成

`generationConfig` 中官方文档可见的常用字段：

| 字段 | 含义 |
| --- | --- |
| `temperature` | 采样温度 |
| `topP` | nucleus sampling 参数 |
| `topK` | top-k 采样参数 |
| `candidateCount` | 候选回答数 |
| `maxOutputTokens` | 最大输出 token 数 |
| `stopSequences` | 停止序列 |
| `responseMimeType` | 期望返回 MIME 类型，如 JSON |
| `responseSchema` | 结构化输出 schema |
| `thinkingConfig` | 推理预算配置 |

补充说明：

- Gemini 官方 API versions 文档明确区分 `v1beta` 和 `v1`；某些特性会先出现在 `v1beta`
- 如果对接依赖 beta 特性，必须同时记录所使用的 API version

成功返回：

- HTTP `200 OK`
- JSON body 通常包含：
  - `candidates`
  - `usageMetadata`
  - 候选中的 `content.parts`

返回体阅读重点：

- `candidates[]`：候选回答集合
- `candidates[].content.parts[]`：文本 / functionCall 等输出块
- `usageMetadata`：输入、输出、总 token 统计

#### 3.5.2 `POST ...:streamGenerateContent`

路径形态：

- `POST https://generativelanguage.googleapis.com/v1beta/models/{model}:streamGenerateContent`

调用时的固定要素：

- 请求方法：`POST`
- 请求体编码：`application/json`
- 返回形态：流式分块 / SSE 风格事件流

最小合法请求骨架：

- 与 `generateContent` 同族，仍以 `contents` 为核心输入

成功返回：

- 官方文档明确存在流式生成接口
- 流式返回是分块响应 / SSE 风格事件流

请求示意（字段骨架）：

```json
{
  "contents": [
    {
      "parts": [
        {"text": "Hello"}
      ]
    }
  ],
  "generationConfig": {
    "temperature": 1
  }
}
```

补充说明：

- Gemini 官方 troubleshooting 文档单独讨论了 `streamGenerateContent` 的常见错误场景与状态码
- 官方文档体系中，流式与非流式共享大部分请求参数，但返回通道不同

返回补充说明：

- 流式场景下仍围绕候选内容逐步返回，只是分块传输

#### 3.5.3 `POST ...:embedContent`

路径形态：

- `POST https://generativelanguage.googleapis.com/v1beta/models/{model}:embedContent`

调用时的固定要素：

- 请求方法：`POST`
- 请求体编码：`application/json`
- 响应编码：`application/json`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | embedding 模型 ID |
| `content` | 是 | 待向量化内容 |

官方 embeddings 文档可见的高频可选字段：

| 字段 | 含义 |
| --- | --- |
| `taskType` | 向量用途，如检索、分类等 |
| `title` | 文档标题 |
| `outputDimensionality` | 期望输出维度 |

Gemini 官方 embeddings 文档可见的输入覆盖面：

- 文本
- 图片
- 音频
- 视频
- PDF

请求示意（字段骨架）：

```json
{
  "model": "models/gemini-embedding-001",
  "content": {
    "parts": [
      {"text": "hello world"}
    ]
  },
  "taskType": "RETRIEVAL_DOCUMENT"
}
```

成功返回：

- HTTP `200 OK`
- 返回 embedding 向量对象

补充说明：

- Gemini 官方 embeddings 文档同时展示了文本与多模态 embedding 的接入方式

#### 3.5.4 `POST ...:batchGenerateContent`

路径形态：

- `POST https://generativelanguage.googleapis.com/v1beta/models/{model}:batchGenerateContent`

本轮稳定提取到的事实：

- 官方公开 API 中存在该端点
- API reference 搜索结果可确认 path parameter 使用 `models/{model}` 形态
- 官方文档语义上这是 batch 异步任务入口，而不是同步逐条返回 chat 结果的普通接口
- 本轮未稳定摘取到完整字段级 request / response 表，留待下一轮继续细化

Gemini 官方 troubleshooting 文档可见的常见错误状态：

- `400`
- `403`
- `404`
- `429`
- `500`
- `503`

---

### 3.6 Cohere V2 剖面

主要官方来源：

- https://docs.cohere.com/v2/reference/chat
- https://docs.cohere.com/v2/reference/embed
- https://docs.cohere.com/v2/reference/rerank

#### 3.6.1 `POST /v2/chat`

鉴权：

- `Authorization: Bearer $COHERE_API_KEY`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | 对话模型 ID |
| `messages` | 是 | 消息数组 |

官方文档中可见的高频可选字段：

| 字段 | 含义 |
| --- | --- |
| `tools` | 工具定义 |
| `documents` | 供检索或引用的文档集合 |
| `temperature` | 采样温度 |
| `top_p` | nucleus sampling 参数 |
| `max_tokens` | 输出 token 上限 |
| `response_format` | 结构化输出约束 |
| `safety_mode` | 安全模式 |

成功返回：

- HTTP `200 OK`
- 返回 message / text / usage 等字段

请求示意（字段骨架）：

```json
{
  "model": "command-a-03-2025",
  "messages": [
    {"role": "user", "content": "Hello"}
  ]
}
```

返回体阅读重点：

- `message`
- `text`
- `usage`
- `finish_reason`

Cohere 官方 reference 页可见的常见错误状态：

- `400`
- `401`
- `403`
- `404`
- `422`
- `429`
- `498`
- `499`

#### 3.6.2 `POST /v2/embed`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | embedding 模型 ID |
| `input_type` | 是 | 输入用途类型 |
| `embedding_types` | 是 | 返回向量类型列表 |
| `texts` | 至少一种输入必填 | 需要向量化的文本数组 |

成功返回：

- HTTP `200 OK`
- 返回 embeddings / meta / response_id

请求示意（字段骨架）：

```json
{
  "model": "embed-v4.0",
  "input_type": "search_document",
  "embedding_types": ["float"],
  "texts": ["hello world"]
}
```

补充说明：

- Cohere 官方 embed 文档显式区分不同 `embedding_types`

#### 3.6.3 `POST /v2/rerank`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | rerank 模型 ID |
| `query` | 是 | 查询文本 |
| `documents` | 是 | 待排序文档数组 |

成功返回：

- HTTP `200 OK`
- 返回 rerank 结果列表

请求示意（字段骨架）：

```json
{
  "model": "rerank-v3.5",
  "query": "apple",
  "documents": ["red apple", "blue sky"]
}
```

补充说明：

- Cohere 官方 rerank 文档对文档数量与长度给出使用建议，真实接入时应同时关注输入规模限制

---

### 3.7 Zhipu BigModel / GLM 模型 API 剖面

主要官方来源：

- https://docs.bigmodel.cn/cn/guide/develop/http/introduction
- https://docs.bigmodel.cn/api-reference/模型-api/对话补全
- https://docs.bigmodel.cn/api-reference/模型-api/对话补全异步
- https://docs.bigmodel.cn/api-reference/模型-api/查询异步结果
- https://docs.bigmodel.cn/api-reference/模型-api/文本嵌入
- https://docs.bigmodel.cn/api-reference/模型-api/文本重排序
- https://docs.bigmodel.cn/cn/api/api-code

#### 3.7.1 基础端点与鉴权

HTTP 开发文档中可直接提取到的基础事实：

- Base URL：`https://open.bigmodel.cn/api/paas/v4/`
- 请求头示例包含 `Content-Type: application/json`
- 官方明确支持 `Authorization: Bearer YOUR_API_KEY`
- 同一页也给出 `Authorization: Bearer <JWT Token>` 的写法
- 文档中单独说明了 Coding 套餐专用入口 `https://open.bigmodel.cn/api/coding/paas/v4`，与常规模型 API 入口不同

对接时最重要的区分是：

- 常规同步接口：直接返回模型结果
- 异步接口：先返回任务受理结果，再通过查询接口拉取最终状态与结果

#### 3.7.2 `POST /api/paas/v4/chat/completions`

官方页面当前可见的模型选项：

- `glm-5.1`
- `glm-5-turbo`
- `glm-5`
- `glm-4.7`
- `glm-4.7-flash`
- `glm-4.7-flashx`
- `glm-4.6`
- `glm-4.5-air`
- `glm-4.5-airx`
- `glm-4.5-flash`
- `glm-4-flash-250414`
- `glm-4-flashx-250414`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | 目标模型 ID |
| `messages` | 是 | 对话消息数组；官方页说明支持 `system`、`user`、`assistant`、`tool` 四种角色，最少 1 条，且不能只包含系统消息或助手消息 |

官方页面可稳定提取到的高频可选字段：

| 字段 | 含义 |
| --- | --- |
| `request_id` | 请求唯一标识；错误码页明确列出重复 `request_id` 的报错 |
| `do_sample` | 是否启用采样 |
| `stream` | 是否开启 SSE 流式输出；结束时返回 `data: [DONE]` |
| `temperature` | 采样温度 |
| `top_p` | 核采样参数 |
| `max_tokens` | 最大输出 token 数 |
| `stop` | 停止词或停止序列 |
| `tools` | 工具定义数组 |
| `tool_choice` | 工具选择策略 |
| `response_format` | 结构化输出格式约束 |
| `thinking` | 思维 / 推理相关配置对象 |
| `user_id` | 用户标识 |

成功返回：

- HTTP `200 OK`
- 返回体中可见 `id`、`request_id`、`created`、`model`、`choices`、`usage`

返回体阅读重点：

- `choices[].message`
- `choices[].message.reasoning_content`
- `choices[].message.tool_calls`
- `choices[].finish_reason`
- `usage.prompt_tokens`
- `usage.completion_tokens`
- `usage.total_tokens`
- `content_filter`

最小调用示意：

```bash
curl https://open.bigmodel.cn/api/paas/v4/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $ZHIPU_API_KEY" \
  -d '{
    "model": "glm-5.1",
    "messages": [
      {"role": "user", "content": "Hello"}
    ]
  }'
```

#### 3.7.3 `POST /api/paas/v4/embeddings`

官方页面当前可见的模型选项：

- `embedding-3`
- `embedding-2`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | embedding 模型 ID |
| `input` | 是 | 待向量化输入 |

官方页面可见的常见可选字段：

| 字段 | 含义 |
| --- | --- |
| `dimensions` | 输出向量维度 |
| `request_id` | 请求唯一标识 |

成功返回：

- HTTP `200 OK`
- 返回体中可见 `object`、`data`、`model`、`usage`

返回体阅读重点：

- `data[].embedding`
- `data[].index`
- `usage.prompt_tokens`
- `usage.total_tokens`

最小调用示意：

```bash
curl https://open.bigmodel.cn/api/paas/v4/embeddings \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $ZHIPU_API_KEY" \
  -d '{
    "model": "embedding-3",
    "input": "The food was delicious and the waiter..."
  }'
```

#### 3.7.4 `POST /api/paas/v4/async/chat/completions` 与 `GET /api/paas/v4/async-result/{id}`

异步对话补全受理接口：

- 路径：`POST https://open.bigmodel.cn/api/paas/v4/async/chat/completions`
- 最小必填字段仍是 `model` + `messages`
- 页面中可见的高频可选字段与同步对话补全高度重合，包括 `thinking`、`do_sample`、`temperature`、`top_p`、`max_tokens`、`tools`、`tool_choice`、`stop`、`response_format`、`request_id`、`user_id`

异步受理成功时可见的返回重点：

- HTTP `200 OK`
- `model`
- `id`
- `request_id`
- `task_status`

异步受理页中可见的 `task_status` 值：

- `PROCESSING`
- `SUCCESS`
- `FAIL`

查询异步结果接口：

- 路径：`GET https://open.bigmodel.cn/api/paas/v4/async-result/{id}`
- 路径参数 `id` 在官方页中定义为任务 ID
- 用途：按任务 ID 查询最终结果

查询结果页中可稳定提取到的返回重点：

- HTTP `200 OK`
- `id`
- `request_id`
- `created`
- `model`
- `choices`
- `usage`

最小调用示意：

```bash
curl https://open.bigmodel.cn/api/paas/v4/async/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $ZHIPU_API_KEY" \
  -d '{
    "model": "glm-5.1",
    "messages": [
      {"role": "user", "content": "Write a release note"}
    ]
  }'

curl https://open.bigmodel.cn/api/paas/v4/async-result/$TASK_ID \
  -H "Authorization: Bearer $ZHIPU_API_KEY"
```

#### 3.7.5 `POST /api/paas/v4/rerank`

官方页面当前可见模型选项：

- `rerank`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | 重排序模型 ID |
| `query` | 是 | 查询文本 |
| `documents` | 是 | 候选文档数组 |

官方页面可见的常见可选字段：

| 字段 | 含义 |
| --- | --- |
| `top_n` | 返回前 N 条结果 |
| `return_documents` | 是否在结果中回传文档内容 |
| `request_id` | 请求唯一标识 |

成功返回：

- HTTP `200 OK`
- 返回体中可见 `results`

返回体阅读重点：

- `results[].index`
- `results[].relevance_score`
- `results[].document`

最小调用示意：

```bash
curl https://open.bigmodel.cn/api/paas/v4/rerank \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $ZHIPU_API_KEY" \
  -d '{
    "model": "rerank",
    "query": "apple",
    "documents": ["red apple", "blue sky"]
  }'
```

#### 3.7.6 官方错误码与异常返回速查

HTTP 状态码页中可见的常见返回：

| HTTP 状态 | 官方说明摘要 |
| --- | --- |
| `200` | 请求成功 |
| `400` | 参数错误 |
| `401` | 认证失败 |
| `404` | 接口不存在 |
| `429` | 调用频率或并发超限 |
| `434` | 被防火墙拦截 |
| `435` | 被活动风控拦截 |
| `500` | 平台内部错误 |

错误码页中可稳定提取到的高频业务错误码：

| 业务码 | 官方说明摘要 |
| --- | --- |
| `1000` | 身份验证失败 |
| `1001` | Header 中缺少 `Authentication` 信息 |
| `1002` | Token 无效 |
| `1003` | Token 已过期 |
| `1004` | Token 验证失败 |
| `1210` | 参数填写错误 |
| `1211` | 模型不存在 |
| `1212` | 请求方法不支持 |
| `1213` | 缺少必填参数 |
| `1214` | 参数值不合法 |
| `1215` | 参数冲突 |
| `1231` | `request_id` 重复 |
| `1261` | prompt 长度超限 |
| `1301` | 存在敏感或高风险内容 |
| `1302` | 模型并发调用量超限 |
| `1303` | 模型调用频率超限 |
| `1304` | 模型调用次数超限 |
| `1305` | 触发流量限制 |
| `1312` | 模型服务负载已饱和 |

错误响应结构页中可见的统一返回形态：

```json
{
  "error": {
    "code": "1002",
    "message": "..."
  }
}
```

补充说明：

- 文档单独说明：流式返回若异常结束，不以普通 HTTP 错误体返回，而是通过 `finish_reason` 表达结束原因

---

### 3.8 Azure OpenAI deployment-scoped API 剖面

主要官方来源：

- https://learn.microsoft.com/en-us/azure/ai-services/openai/reference
- https://learn.microsoft.com/en-us/azure/ai-services/openai/how-to/switching-endpoints

#### 3.8.1 Chat Completions

路径形态：

- `POST https://{resource}.openai.azure.com/openai/deployments/{deployment_id}/chat/completions?api-version={ver}`

鉴权：

- `api-key: $AZURE_OPENAI_KEY`

最小合法请求骨架：

| 字段 / 部位 | 是否必填 | 含义 |
| --- | --- | --- |
| `deployment_id` | 是 | Azure deployment 名称，放在 URL 中 |
| `api-version` | 是 | Azure REST API 版本，放在 query 中 |
| `messages` | 是 | 对话消息数组 |

请求示意（字段骨架）：

```json
{
  "model": "my-gpt-4o-deployment",
  "messages": [
    {"role": "user", "content": "Hello"}
  ]
}
```

说明：

- Azure 的关键差异不在 body 形状，而在 deployment-scoped URL 和 `api-version`

#### 3.8.2 Embeddings

路径形态：

- `POST https://{resource}.openai.azure.com/openai/deployments/{deployment_id}/embeddings?api-version={ver}`

最小合法请求骨架：

| 字段 / 部位 | 是否必填 | 含义 |
| --- | --- | --- |
| `deployment_id` | 是 | Azure deployment 名称，放在 URL 中 |
| `api-version` | 是 | Azure REST API 版本，放在 query 中 |
| `input` | 是 | 待向量化输入 |

请求示意（字段骨架）：

```json
{
  "model": "my-embedding-deployment",
  "input": "hello world"
}
```

成功返回：

- HTTP `200 OK`
- 返回 Azure OpenAI 对应 REST 响应

补充说明：

- Azure 官方文档把请求 / 返回语义建立在 OpenAI REST 语义之上，但 deployment 与 `api-version` 是必须显式处理的 Azure 侧要素

---

### 3.9 Hunyuan 原生 / OpenAI-compatible 双入口剖面

主要官方来源：

- https://cloud.tencent.com/document/product/1729/111008
- https://cloud.tencent.com/document/product/1729/111007

#### 3.9.1 OpenAI-compatible

路径：

- `POST https://api.hunyuan.cloud.tencent.com/v1/chat/completions`

鉴权：

- `Authorization: Bearer $API_KEY`

理解方式：

- 按 OpenAI-compatible Chat Completions 剖面理解

#### 3.9.2 腾讯云原生入口

路径：

- `POST https://hunyuan.tencentcloudapi.com`

鉴权：

- 腾讯云签名体系

说明：

- 本轮仅稳定提取到“双入口存在”这一事实；原生接口的字段级 request / response 表后续继续单独补录

---

### 3.10 国外三大厂商最小调用示意（基于官方字段定义整理）

说明：

- 本节不是逐字抄录官方示例，而是**基于官方路径、鉴权、必填字段定义整理出的最小调用示意**
- 目的只是帮助阅读者快速理解“如何真正发起一次合法请求”

#### 3.10.1 OpenAI Chat Completions 最小调用示意

```bash
curl https://api.openai.com/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $OPENAI_API_KEY" \
  -d '{
    "model": "gpt-4o",
    "messages": [
      {"role": "user", "content": "Hello"}
    ]
  }'
```

#### 3.10.2 OpenAI Responses 最小调用示意

```bash
curl https://api.openai.com/v1/responses \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $OPENAI_API_KEY" \
  -d '{
    "model": "gpt-5",
    "input": "Hello"
  }'
```

#### 3.10.3 Anthropic Messages 最小调用示意

```bash
curl https://api.anthropic.com/v1/messages \
  -H "Content-Type: application/json" \
  -H "x-api-key: $ANTHROPIC_API_KEY" \
  -H "anthropic-version: 2023-06-01" \
  -d '{
    "model": "claude-sonnet-4-5",
    "max_tokens": 1024,
    "messages": [
      {"role": "user", "content": "Hello"}
    ]
  }'
```

#### 3.10.4 Gemini generateContent 最小调用示意

```bash
curl "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-pro:generateContent" \
  -H "Content-Type: application/json" \
  -H "x-goog-api-key: $GEMINI_API_KEY" \
  -d '{
    "contents": [
      {
        "parts": [
          {"text": "Hello"}
        ]
      }
    ]
  }'
```

#### 3.10.5 Gemini embedContent 最小调用示意

```bash
curl "https://generativelanguage.googleapis.com/v1beta/models/gemini-embedding-001:embedContent" \
  -H "Content-Type: application/json" \
  -H "x-goog-api-key: $GEMINI_API_KEY" \
  -d '{
    "model": "models/gemini-embedding-001",
    "content": {
      "parts": [
        {"text": "hello world"}
      ]
    }
  }'
```

---

### 3.11 DeepSeek OpenAI-compatible 剖面

主要官方来源：

- https://api-docs.deepseek.com/api/create-chat-completion
- https://api-docs.deepseek.com/api/create-embeddings
- https://api-docs.deepseek.com/quick_start/error_codes

#### 3.11.1 `POST /v1/chat/completions`

路径形态：

- `POST https://api.deepseek.com/v1/chat/completions`

鉴权：

- `Authorization: Bearer $DEEPSEEK_API_KEY`

调用时的固定要素：

- 请求方法：`POST`
- 请求体编码：`application/json`
- 非流式响应：`application/json`
- 流式响应：`text/event-stream`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | 目标模型 ID |
| `messages` | 是 | 对话消息数组 |

官方文档中可见的高频可选字段：

| 字段 | 含义 |
| --- | --- |
| `stream` | 是否流式返回 |
| `temperature` | 采样温度 |
| `top_p` | nucleus sampling 参数 |
| `max_tokens` | 输出 token 上限 |
| `response_format` | 响应格式约束 |
| `tools` | 工具定义 |
| `tool_choice` | 工具选择策略 |
| `frequency_penalty` | 频次惩罚 |
| `presence_penalty` | 新颖性惩罚 |
| `logprobs` | 返回 log probabilities |

请求示意（字段骨架）：

```json
{
  "model": "deepseek-chat",
  "messages": [
    {"role": "user", "content": "Hello"}
  ],
  "stream": false
}
```

成功返回：

- HTTP `200 OK`
- 返回 OpenAI-compatible `choices` / `usage` 结构

DeepSeek 官方错误码页可见的常见状态：

- `400 Bad Request`
- `401 Authentication Fails`
- `402 Insufficient Balance`
- `422 Invalid Parameters`
- `429 Rate Limit Reached`
- `500 Server Error`
- `503 Server Overloaded`

#### 3.11.2 `POST /v1/embeddings`

路径形态：

- `POST https://api.deepseek.com/v1/embeddings`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | embedding 模型 ID |
| `input` | 是 | 待向量化输入 |

请求示意（字段骨架）：

```json
{
  "model": "deepseek-embedding",
  "input": "hello world"
}
```

成功返回：

- HTTP `200 OK`
- 返回 OpenAI-compatible embedding 结果

补充说明：

- DeepSeek 官方文档明确说明 API 格式兼容 OpenAI

---

### 3.12 Moonshot Kimi OpenAI-compatible 剖面

主要官方来源：

- https://platform.moonshot.cn/docs/guide/start-using-kimi-api
- https://platform.moonshot.cn/docs/guide/use-kimi-k2.5
- https://platform.moonshot.cn/docs/api-reference/chat-completion

#### 3.12.1 `POST /v1/chat/completions`

路径形态：

- `POST https://api.moonshot.cn/v1/chat/completions`

鉴权：

- `Authorization: Bearer $MOONSHOT_API_KEY`

调用时的固定要素：

- 请求方法：`POST`
- 请求体编码：`application/json`
- 非流式响应：`application/json`
- 流式响应：`text/event-stream`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | 目标模型 ID |
| `messages` | 是 | 对话消息数组 |

官方文档中可见的高频可选字段：

| 字段 | 含义 |
| --- | --- |
| `temperature` | 采样温度 |
| `top_p` | nucleus sampling 参数 |
| `max_tokens` | 输出 token 上限 |
| `stream` | 是否流式返回 |
| `tools` | 工具定义 |
| `tool_choice` | 工具调用策略 |
| `response_format` | 响应格式约束 |
| `presence_penalty` | 新颖性惩罚 |
| `frequency_penalty` | 频次惩罚 |

请求示意（字段骨架）：

```json
{
  "model": "kimi-k2.5",
  "messages": [
    {"role": "user", "content": "Hello"}
  ]
}
```

成功返回：

- HTTP `200 OK`
- 返回 OpenAI-compatible `choices` / `usage` 结构

补充说明：

- Moonshot 官方指南明确说明 Kimi API 兼容 OpenAI API
- 本轮未从公开官方页面稳定提取到独立错误码附录，因此错误状态以后续官方页补录为准

---

### 3.13 Qwen / DashScope 原生与 OpenAI-compatible 双剖面

主要官方来源：

- https://help.aliyun.com/zh/model-studio/text-generation/
- https://help.aliyun.com/zh/model-studio/compatibility-of-openai-with-dashscope
- https://help.aliyun.com/zh/model-studio/qwen-api-via-openai-chat-completions
- https://help.aliyun.com/zh/model-studio/embedding-interfaces-compatible-with-openai
- https://help.aliyun.com/zh/model-studio/text-embedding-synchronous-api
- https://help.aliyun.com/zh/model-studio/error-code
- https://help.aliyun.com/zh/model-studio/models

#### 3.13.1 DashScope 原生文本生成

路径形态：

- `POST https://dashscope.aliyuncs.com/api/v1/services/aigc/text-generation/generation`
- 新加坡地域文档示例同样使用该路径形态，仅域名替换为 `https://dashscope-intl.aliyuncs.com/api/v1/services/aigc/text-generation/generation`

鉴权：

- `Authorization: Bearer $DASHSCOPE_API_KEY`

调用时的固定要素：

- 请求方法：`POST`
- 请求体编码：`application/json`
- 响应编码：`application/json`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | 目标模型 ID |
| `input` | 是 | 输入对象，常见为 prompt / messages 容器 |

官方文档中可见的高频可选字段：

| 字段 | 含义 |
| --- | --- |
| `parameters` | 生成参数容器 |
| `result_format` | 返回格式 |
| `incremental_output` | 是否增量输出 |
| `temperature` | 采样温度 |
| `top_p` | 核采样参数 |
| `enable_thinking` | 是否开启思考模式 |
| `response_format` | 结构化输出约束 |
| `enable_search` | 是否开启联网搜索 |
| `search_options` | 联网搜索策略对象 |

流式调用补充：

- HTTP 流式返回需要在请求头中显式设置 `X-DashScope-SSE: enable`
- 文档明确 `incremental_output` 仅在流式输出模式下生效
- `result_format=message` 时，返回体重点字段位于 `output.choices[].message`

请求示意（字段骨架）：

```json
{
  "model": "qwen3.6-plus",
  "input": {
    "messages": [
      {"role": "user", "content": "Hello"}
    ]
  },
  "parameters": {
    "result_format": "message"
  }
}
```

成功返回：

- HTTP `200 OK`
- 原生响应体以 `output`、`usage`、`request_id` 为主

返回体阅读重点：

- `output.choices[].message.content`
- `output.choices[].message.reasoning_content`
- `output.choices[].finish_reason`
- `usage.input_tokens`
- `usage.output_tokens`
- `usage.total_tokens`
- `request_id`

最小调用示意：

```bash
curl -X POST "https://dashscope.aliyuncs.com/api/v1/services/aigc/text-generation/generation" \
  -H "Authorization: Bearer $DASHSCOPE_API_KEY" \
  -H "Content-Type: application/json" \
  -H "X-DashScope-SSE: enable" \
  -d '{
    "model": "qwen3.6-plus",
    "input": {
      "messages": [
        {"role": "user", "content": "Hello"}
      ]
    },
    "parameters": {
      "result_format": "message",
      "incremental_output": true
    }
  }'
```

补充说明：

- DashScope 原生入口与 OpenAI-compatible 入口并存
- 原生入口的 body 语义不应直接按 OpenAI chat schema 理解
- 阿里云帮助文档可见 `result_format` 与 `incremental_output` 这类原生参数；这类参数不应直接按 OpenAI 字段名替代

#### 3.13.2 DashScope OpenAI-compatible Chat Completions

路径形态：

- `POST https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions`
- `POST https://dashscope-us.aliyuncs.com/compatible-mode/v1/chat/completions`
- `POST https://dashscope-intl.aliyuncs.com/compatible-mode/v1/chat/completions`
- `POST https://dashscope-finance.aliyuncs.com/compatible-mode/v1/chat/completions`
- `POST https://{WorkspaceId}.eu-central-1.maas.aliyuncs.com/compatible-mode/v1/chat/completions`

鉴权：

- `Authorization: Bearer $DASHSCOPE_API_KEY`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | 目标模型 ID |
| `messages` | 是 | 对话消息数组 |

官方页面可稳定提取到的高频可选字段：

| 字段 | 含义 |
| --- | --- |
| `stream` | 是否流式输出 |
| `stream_options.include_usage` | 是否在最后一个 chunk 中携带 usage |
| `temperature` | 采样温度，取值范围 `[0, 2)` |
| `top_p` | 核采样参数，取值范围 `(0, 1.0]` |
| `top_k` | 候选 token 数；该字段非 OpenAI 标准字段 |
| `repetition_penalty` | 重复惩罚系数 |
| `response_format` | 结构化输出约束，支持 `text` / `json_object` |
| `max_tokens` | 最大输出 token 数；触发时 `finish_reason=length` |
| `n` | 返回候选数；文档说明取值范围 `1-4` |
| `tools` | Function Calling 工具定义 |
| `tool_choice` | 工具选择策略；支持 `auto`、`none`、`required` 或指定函数 |
| `parallel_tool_calls` | 是否开启并行工具调用 |
| `enable_search` | 是否开启联网搜索；该字段非 OpenAI 标准字段 |
| `search_options` | 联网搜索策略对象 |
| `enable_thinking` | 是否开启思考模式；该字段非 OpenAI 标准字段 |
| `preserve_thinking` | 是否把历史 `reasoning_content` 拼接回输入 |
| `thinking_budget` | 思考过程最大 token 数 |

请求示意（字段骨架）：

```json
{
  "model": "qwen3.6-plus",
  "messages": [
    {"role": "user", "content": "Hello"}
  ]
}
```

成功返回：

- HTTP `200 OK`
- 返回 OpenAI-compatible `choices` / `usage` 结构

返回体阅读重点：

- `choices[].message.content`
- `choices[].message.reasoning_content`
- `choices[].message.tool_calls`
- `choices[].finish_reason`
- `usage.prompt_tokens`
- `usage.completion_tokens`
- `usage.total_tokens`
- `id`
- `model`
- `created`
- `system_fingerprint`

最小调用示意：

```bash
curl https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $DASHSCOPE_API_KEY" \
  -d '{
    "model": "qwen3.6-plus",
    "messages": [
      {"role": "user", "content": "Hello"}
    ]
  }'
```

补充说明：

- 当前官方 Chat API 参考页已明确列出北京、新加坡、美国（弗吉尼亚）以及德国（法兰克福）Workspace 形态的访问地址
- 流式返回时使用 OpenAI 风格 chunk；`stream=true` 且 `stream_options.include_usage=true` 时，usage 仅出现在最后一个数据块
- DashScope 兼容模式官方文档中已明确存在 `responses`、`conversations`、`batch` 等更多 OpenAI-compatible 端点
- 如果要做完整对接，不能只看 `chat/completions`

#### 3.13.3 DashScope OpenAI-compatible Embeddings

路径形态：

- `POST https://dashscope.aliyuncs.com/compatible-mode/v1/embeddings`

鉴权：

- `Authorization: Bearer $DASHSCOPE_API_KEY`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | embedding 模型 ID |
| `input` | 是 | 输入文本；支持字符串、字符串数组或文件 |

官方页面可见的常见可选字段：

| 字段 | 含义 |
| --- | --- |
| `dimensions` | 输出向量维度；`text-embedding-v3` / `v4` 支持 |
| `encoding_format` | Embedding 编码格式；当前仅 `float` |

官方页面可稳定提取到的输入限制：

- `text-embedding-v3` / `text-embedding-v4`：单字符串最长 `8192` Token；字符串数组或文件最多 `10` 条（行），每条最长 `8192` Token
- `text-embedding-v1` / `text-embedding-v2`：单字符串最长 `2048` Token；字符串数组或文件最多 `25` 条（行），每条最长 `2048` Token

成功返回：

- HTTP `200 OK`
- 返回体中可见 `data`、`model`、`object`、`usage`、`id`

返回体阅读重点：

- `data[].embedding`
- `data[].index`
- `model`
- `usage.prompt_tokens`
- `usage.total_tokens`
- `id`

异常返回示意：

```json
{
  "error": {
    "message": "Incorrect API key provided.",
    "type": "invalid_request_error",
    "param": null,
    "code": "invalid_api_key"
  }
}
```

最小调用示意：

```bash
curl --location 'https://dashscope.aliyuncs.com/compatible-mode/v1/embeddings' \
  --header "Authorization: Bearer $DASHSCOPE_API_KEY" \
  --header 'Content-Type: application/json' \
  --data '{
    "model": "text-embedding-v4",
    "input": "风急天高猿啸哀，渚清沙白鸟飞回",
    "dimensions": 1024,
    "encoding_format": "float"
  }'
```

#### 3.13.4 DashScope 原生文本向量

路径形态：

- `POST https://dashscope.aliyuncs.com/api/v1/services/embeddings/text-embedding/text-embedding`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | embedding 模型 ID |
| `input.texts` | 是 | 待向量化文本数组 |

官方页面可见的常见可选字段：

| 字段 | 含义 |
| --- | --- |
| `parameters.dimension` | 输出向量维度 |
| `parameters.output_type` | 输出类型；支持 `dense`、`sparse`、`dense&sparse` |

补充说明：

- 原生向量接口与 OpenAI-compatible embeddings 并存
- 原生 HTTP 调用时，`dimension` 与 `output_type` 放在 `parameters` 对象中，而不是顶层

#### 3.13.5 DashScope 官方已公开的其他兼容模式端点

本轮已稳定确认官方公开存在：

- `POST /compatible-mode/v1/embeddings`
- `POST /compatible-mode/v1/responses`
- `POST /compatible-mode/v1/completions`
- `POST /compatible-mode/v1/conversations`
- File API
- Batch File API（兼容 OpenAI batch）
- Batch Chat API

说明：

- 本轮先把这些端点作为“官方存在事实”记下
- 完整字段级 request / response 表留待下一轮按各自官方页面继续细化

---

### 3.14 Doubao / Volcengine Ark 剖面

主要官方来源：

- https://www.volcengine.com/docs/82379/1330310
- https://www.volcengine.com/docs/82379/1298454
- https://www.volcengine.com/docs/82379/1400320

#### 3.14.1 `POST /api/v3/chat/completions`

路径形态：

- `POST https://ark.cn-beijing.volces.com/api/v3/chat/completions`

鉴权：

- `Authorization: Bearer $VOLC_API_KEY`

调用时的固定要素：

- 请求方法：`POST`
- 请求体编码：`application/json`
- 非流式响应：`application/json`
- 流式响应：`text/event-stream`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | 目标模型 ID |
| `messages` | 是 | 对话消息数组 |

官方文档中可见的高频可选字段：

| 字段 | 含义 |
| --- | --- |
| `stream` | 是否流式返回 |
| `temperature` | 采样温度 |
| `top_p` | nucleus sampling 参数 |
| `max_tokens` | 输出 token 上限 |
| `tools` | 工具定义 |
| `tool_choice` | 工具选择策略 |
| `response_format` | 响应格式约束 |

Volcengine 官方错误码页与文档导航可稳定确认的相关事实：

- 缺少必要参数会返回 `400 MissingParameter`
- 参数非法会返回 `400 InvalidParameter`
- 鉴权失败会返回 `401 AuthenticationError`
- 账户状态异常会返回 `401 InvalidAccountStatus`
- 账号欠费等拒绝类错误会返回 `403 OperationDenied.ServiceOverdue`

请求示意（字段骨架）：

```json
{
  "model": "doubao-seed-1-6",
  "messages": [
    {"role": "user", "content": "Hello"}
  ]
}
```

成功返回：

- HTTP `200 OK`
- 返回 OpenAI-compatible `choices` / `usage` 结构

最小调用示意：

```bash
curl https://ark.cn-beijing.volces.com/api/v3/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $VOLC_API_KEY" \
  -d '{
    "model": "doubao-seed-1-6",
    "messages": [
      {"role": "user", "content": "Hello"}
    ]
  }'
```

#### 3.14.2 `POST /api/v3/embeddings`

路径形态：

- `POST https://ark.cn-beijing.volces.com/api/v3/embeddings`

最小合法请求骨架：

| 字段 | 是否必填 | 含义 |
| --- | --- | --- |
| `model` | 是 | embedding 模型 ID |
| `input` | 是 | 待向量化输入 |

请求示意（字段骨架）：

```json
{
  "model": "doubao-embedding-vision",
  "input": "hello world"
}
```

成功返回：

- HTTP `200 OK`
- 返回 OpenAI-compatible embedding 结果

最小调用示意：

```bash
curl https://ark.cn-beijing.volces.com/api/v3/embeddings \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $VOLC_API_KEY" \
  -d '{
    "model": "doubao-embedding-vision",
    "input": "hello world"
  }'
```

补充说明：

- Volcengine 官方文档导航中还明确列出 Responses API、Context Cache API、Batch Chat API，但本轮未把这些端点的字段级表完整摘录下来

#### 3.14.3 Doubao / Ark 官方已公开的其他接口族

本轮已稳定确认官方公开存在：

- Responses API
- Context Cache API
- Batch Chat API

说明：

- 这些能力已经能在官方文档导航或相关文档页面中确认存在
- 但本轮还没有把它们的逐字段 request / response 表完整摘到本底稿中

---

### 3.15 Zhipu BigModel / GLM 与 Hunyuan 国内入口速查补充

#### 3.15.1 Zhipu BigModel / GLM

- 主 chat 入口：`POST https://open.bigmodel.cn/api/paas/v4/chat/completions`
- 主 embeddings 入口：`POST https://open.bigmodel.cn/api/paas/v4/embeddings`
- 主 rerank 入口：`POST https://open.bigmodel.cn/api/paas/v4/rerank`
- 鉴权：`Authorization: Bearer $ZHIPU_API_KEY`；官方页也给出 Bearer JWT 写法
- 最小 chat 必填：`model` + `messages`
- 最小 embeddings 必填：`model` + `input`
- 异步 chat 入口：`POST https://open.bigmodel.cn/api/paas/v4/async/chat/completions`
- 异步结果查询：`GET https://open.bigmodel.cn/api/paas/v4/async-result/{id}`
- 详细字段、返回结构与错误码见 `3.7`

最小调用示意：

```bash
curl https://open.bigmodel.cn/api/paas/v4/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $ZHIPU_API_KEY" \
  -d '{
    "model": "glm-5.1",
    "messages": [
      {"role": "user", "content": "Hello"}
    ]
  }'
```

#### 3.15.2 Hunyuan OpenAI-compatible

- 入口：`POST https://api.hunyuan.cloud.tencent.com/v1/chat/completions`
- 鉴权：`Authorization: Bearer $API_KEY`
- 最小必填：`model` + `messages`
- 腾讯云官方兼容接口文档可见的高频参数包括：`stream`
- 腾讯云官方兼容接口文档可见的自定义参数包括：`enable_enhancement`
- 官方文档明确说明：`messages` 最多 40 条，按时间从旧到新排列；超过模型输入长度上限时会截断最前面的内容，只保留尾部内容
- 官方文档明确说明：流式返回采用 SSE，增量内容在 `choices[n].delta` 中

最小调用示意：

```bash
curl https://api.hunyuan.cloud.tencent.com/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $HUNYUAN_API_KEY" \
  -d '{
    "model": "hunyuan-turbos-latest",
    "messages": [
      {"role": "user", "content": "Hello"}
    ]
  }'
```

#### 3.15.3 Hunyuan 腾讯云原生

- 入口：`POST https://hunyuan.tencentcloudapi.com`
- 鉴权：腾讯云签名体系
- 官方原生文档体系中可见 `向量化` 等独立 API 页面，说明原生接口不只 chat 一条
- 腾讯云原生 API 文档普遍包含“请求参数”“输出参数”“错误码”“公共参数”结构
- 本轮已稳定确认原生入口存在；字段级 request / response 表待后续继续补录

---

## 4. 厂商到协议剖面的映射

| 厂商 | 官方主入口 | 主要协议剖面 | 关键差异 |
| --- | --- | --- | --- |
| OpenAI | `/v1/chat/completions` `/v1/responses` `/v1/embeddings` | `3.1` `3.2` `3.3` | 原生 OpenAI |
| Anthropic | `/v1/messages` | `3.4` | 自有 Messages 协议，不是 OpenAI chat |
| Gemini | `generateContent` / `streamGenerateContent` / `embedContent` | `3.5` | 自有 contents / generationConfig 语义 |
| Cohere | `/v2/chat` `/v2/embed` `/v2/rerank` | `3.6` | V2 schema 非 OpenAI chat |
| Mistral | `/v1/chat/completions` | `3.1` | 本轮先按官方 chat 入口理解 |
| Groq | `/openai/v1/chat/completions` | `3.1` | OpenAI endpoint 前缀是 `/openai/v1` |
| DeepSeek | `/v1/chat/completions` `/v1/embeddings` | `3.1` `3.3` | 官方写明兼容 OpenAI |
| Moonshot Kimi | `/v1/chat/completions` | `3.1` | 官方写明兼容 OpenAI |
| Zhipu | `/api/paas/v4/chat/completions` `/api/paas/v4/embeddings` `/api/paas/v4/rerank` | `3.7` | Bearer API Key 或 Bearer JWT，路径非 `/v1/*` |
| Qwen / DashScope | 原生 generation + compatible-mode chat + compatible embeddings | `3.1` + DashScope 原生 | OpenAI-compatible 与原生并存 |
| Doubao Ark | `/api/v3/chat/completions` `/api/v3/embeddings` | `3.1` `3.3` | 路径是 `/api/v3/*`；官方文档还列 Responses / Cache / Batch |
| Hunyuan | OpenAI-compatible + 腾讯云原生 | `3.1` `3.9` | 双入口 |
| Azure OpenAI | deployment-scoped chat / embeddings | `3.8` | URL 必带 deployment 与 `api-version` |

### 4.1 国外重点厂商对接速查表

| 厂商 | 最常用 chat / gen 入口 | 最常用 embeddings 入口 | 鉴权 | 最小必填核心字段 |
| --- | --- | --- | --- | --- |
| OpenAI | `POST /v1/chat/completions` 或 `POST /v1/responses` | `POST /v1/embeddings` | `Authorization: Bearer` | Chat=`model`+`messages`; Responses=`model`+`input`; Embeddings=`model`+`input` |
| Anthropic | `POST /v1/messages` | 官方公开主协议中无同级独立 embeddings 主入口 | `x-api-key` + `anthropic-version` | `model` + `max_tokens` + `messages` |
| Gemini | `POST ...:generateContent` / `...:streamGenerateContent` | `POST ...:embedContent` | `x-goog-api-key` 或 `key=` | Gen=`contents`; Embed=`model`+`content` |
| Cohere | `POST /v2/chat` | `POST /v2/embed` | `Authorization: Bearer` | Chat=`model`+`messages`; Embed=`model`+`input_type`+`embedding_types`+输入数组 |
| Mistral | `POST /v1/chat/completions` | 官方文档体系存在 embeddings 入口 | `Authorization: Bearer` | Chat=`model`+`messages` |
| Groq | `POST /openai/v1/chat/completions` | 本轮未把 embeddings 主入口稳定提取为对接主路径 | `Authorization: Bearer` | `model` + `messages` |
| Azure OpenAI | `POST /openai/deployments/{deployment_id}/chat/completions?api-version=...` | `POST /openai/deployments/{deployment_id}/embeddings?api-version=...` | `api-key` | URL 需含 `deployment_id`+`api-version`; body 至少含 `messages` 或 `input` |

### 4.2 国内重点厂商对接速查表

| 厂商 | 最常用 chat / gen 入口 | 最常用 embeddings 入口 | 鉴权 | 最小必填核心字段 |
| --- | --- | --- | --- | --- |
| DeepSeek | `POST /v1/chat/completions` | `POST /v1/embeddings` | `Authorization: Bearer` | Chat=`model`+`messages`; Embeddings=`model`+`input` |
| Moonshot Kimi | `POST /v1/chat/completions` | 本轮未稳定提取到独立官方 embeddings 主入口 | `Authorization: Bearer` | `model` + `messages` |
| Qwen / DashScope | 原生 `POST /api/v1/services/aigc/text-generation/generation`；兼容模式 `POST /compatible-mode/v1/chat/completions` | 兼容模式 `POST /compatible-mode/v1/embeddings`；原生 `POST /api/v1/services/embeddings/text-embedding/text-embedding` | `Authorization: Bearer` | 原生 generation=`model`+`input`; compatible chat=`model`+`messages`; embeddings=`model`+`input` |
| Doubao / Ark | `POST /api/v3/chat/completions` | `POST /api/v3/embeddings` | `Authorization: Bearer` | Chat=`model`+`messages`; Embeddings=`model`+`input` |
| Zhipu BigModel / GLM | `POST /api/paas/v4/chat/completions` | `POST /api/paas/v4/embeddings` | `Authorization: Bearer API Key`；官方页也给出 Bearer JWT | Chat=`model`+`messages`; Embeddings=`model`+`input` |
| Hunyuan | OpenAI-compatible `POST /v1/chat/completions`；原生 `POST https://hunyuan.tencentcloudapi.com` | 本轮未稳定提取为主入口 | Bearer 或腾讯云签名 | compatible=`model`+`messages`; 原生字段表待后续补录 |

---

## 5. 官方错误码视图（按厂商文档稳定可提取到的粒度）

### 5.1 OpenAI

官方错误码页可见常见状态：

- `400`
- `401`
- `403`
- `404`
- `422`
- `429`
- `500`
- `503`

来源：

- https://platform.openai.com/docs/guides/error-codes/api-errors

### 5.2 Anthropic

官方错误页可见常见状态：

- `400 invalid_request_error`
- `401 authentication_error`
- `403 permission_error`
- `404 not_found_error`
- `413 request_too_large`
- `429 rate_limit_error`
- `500 api_error`
- `529 overloaded_error`

来源：

- https://docs.anthropic.com/en/api/errors

### 5.3 DeepSeek

官方错误码页可见常见状态：

- `400 Bad Request`
- `401 Authentication Fails`
- `402 Insufficient Balance`
- `422 Invalid Parameters`
- `429 Rate Limit Reached`
- `500 Server Error`
- `503 Server Overloaded`

来源：

- https://api-docs.deepseek.com/quick_start/error_codes

### 5.4 Cohere

官方 reference 页面中可见常见错误状态：

- `400`
- `401`
- `403`
- `404`
- `422`
- `429`
- `498`
- `499`

来源：

- https://docs.cohere.com/v2/reference/chat
- https://docs.cohere.com/v2/reference/embed
- https://docs.cohere.com/v2/reference/rerank

### 5.5 Zhipu

HTTP 状态码页可见常见返回：

- `200` 请求成功
- `400` 参数错误
- `401` 认证失败
- `404` 接口不存在
- `429` 调用频率或并发超限
- `434` 被防火墙拦截
- `435` 被活动风控拦截
- `500` 平台内部错误

错误码页可见高频业务错误码：

- `1000` 身份验证失败
- `1001` Header 中缺少认证信息
- `1002` Token 无效
- `1003` Token 已过期
- `1004` Token 验证失败
- `1210` 参数填写错误
- `1211` 模型不存在
- `1212` 请求方法不支持
- `1213` 缺少必填参数
- `1214` 参数值不合法
- `1215` 参数冲突
- `1231` `request_id` 重复
- `1261` prompt 长度超限
- `1301` 存在敏感或高风险内容
- `1302` 模型并发调用量超限
- `1303` 模型调用频率超限
- `1304` 模型调用次数超限
- `1305` 触发流量限制
- `1312` 模型服务负载已饱和

来源：

- https://docs.bigmodel.cn/cn/api/api-code

### 5.6 DashScope

OpenAI-compatible Chat 页面可见常见状态：

- `400 Invalid Request Error`
- `401 Incorrect API key provided`
- `429 Rate limit reached for requests`
- `429 You exceeded your current quota, please check your plan and billing details`
- `500 The server had an error while processing your request`
- `503 The engine is currently overloaded, please try again later`

OpenAI-compatible Embeddings 页面可见异常体形态：

```json
{
  "error": {
    "message": "...",
    "type": "invalid_request_error",
    "param": null,
    "code": "invalid_api_key"
  }
}
```

来源：

- https://help.aliyun.com/zh/model-studio/qwen-api-via-openai-chat-completions
- https://help.aliyun.com/zh/model-studio/embedding-interfaces-compatible-with-openai
- https://help.aliyun.com/zh/model-studio/error-code

### 5.7 其他厂商

- Gemini、Doubao、Hunyuan、Azure 本轮已确认官方文档存在错误码 / 错误处理章节或 reference 页面，但未全部逐条抄录到本页
- 后续可按厂商再补一个“错误码附录”章节，把每家官方错误状态与业务错误码拆开整理

---

## 6. 本版仍待继续补强的官方事实

以下内容已经确认“官方文档存在”，但本轮还没把字段级细节完整抄到位：

1. OpenAI Chat / Responses / Embeddings 的更完整字段全集附录（当前已补高频字段，但还没展开成 OpenAPI 级全字段表）
2. Anthropic `message batches` 的完整字段表
3. Gemini `batchGenerateContent` 的完整 request / response schema
4. Cohere V2 chat / embed / rerank 的更完整字段全集附录
5. Mistral chat / embeddings 的字段级细表与错误码附录
6. Groq OpenAI-compatible / Responses / 错误码的字段级附录
7. DashScope 原生 generation 与 compatible-mode Chat / Embeddings 的完整全字段差异表
8. Doubao Responses / Context Cache / Batch Chat 的字段级 request / response 表
9. Hunyuan 腾讯云原生接口字段表与错误码附录
10. Azure OpenAI chat / embeddings 的按 `api-version` 差异表

说明：这些都属于**继续补正文档**的工作，不代表它们不存在，只代表本轮还未从公开官方页面稳定提炼完整。

---

## 7. 本地 / 官方原始来源清单

本轮整理主要依据以下官方源：

- OpenAI API reference / error guide / OpenAPI
- Anthropic API reference / errors / models overview
- Google Gemini API docs / models / embeddings docs
- Cohere V2 reference / models docs
- Mistral docs
- Groq docs
- DeepSeek API docs / pricing / error codes
- Moonshot Kimi docs
- Zhipu docs.bigmodel.cn / open.bigmodel.cn docs
- DashScope / 阿里云百炼官方帮助文档
- Volcengine Ark 官方文档
- 腾讯云混元官方文档
- Azure OpenAI 官方文档

---

## 8. 后续文档边界

基于本底稿，后续应分别产出：

1. 网关代码对齐 / 协议测试验证文档
2. 网关能力 gap 文档
3. 网关协议接入 / 协议适配 / 响应适配任务清单

这些派生文档都应把本底稿当作唯一外部事实输入，但不得把代码结论反写回本底稿。
