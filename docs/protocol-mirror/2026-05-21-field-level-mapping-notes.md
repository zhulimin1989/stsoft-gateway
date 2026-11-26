# 2026-05-21 Field-Level Mapping Notes

核对日期：2026-05-21

目的：把“官网字段”→“网关内部字段”→“出站/回站合同”落一份本地说明，方便后续直接拿这份文档去官网逐项核对。

说明：

- 这里不抄官网全文，只沉淀核对时需要盯住的关键字段。
- 每项都附官方链接、网关代码位置、测试证据。
- 状态含义沿用 `Exact / Adapted / Unsupported / Capability-bound`。

## 1. 官方资料入口

### OpenAI

- Chat Completions: https://platform.openai.com/docs/api-reference/chat/create
- Responses: https://platform.openai.com/docs/api-reference/responses/create

### Anthropic

- Messages: https://docs.anthropic.com/en/api/messages
- Count Tokens: https://docs.anthropic.com/en/api/messages-count-tokens

### Gemini

- Generate Content / Stream Generate Content: https://ai.google.dev/api/generate-content

### Zhipu / GLM

- Chat Completions: https://docs.bigmodel.cn/api-reference/%E6%A8%A1%E5%9E%8B-api/%E5%AF%B9%E8%AF%9D%E8%A1%A5%E5%85%A8
- Embeddings: https://docs.bigmodel.cn/api-reference/%E6%A8%A1%E5%9E%8B-api/%E6%96%87%E6%9C%AC%E5%B5%8C%E5%85%A5

## 2. OpenAI Chat Completions

代码锚点：

- 入站归一：`internal/ingress/decoder.go`
- 内部字段：`internal/model/standard.go`
- 出站转换：`internal/convert/openai.go`
- 证据：`internal/e2e/chat_e2e_test.go:TestE2E_OpenAIInbound_MaxTokensRewritten`

| 官网字段 | 网关内部/行为 | 出站或回站合同 | 状态 | 证据 |
|---|---|---|---|---|
| `model` | 归一到 `StandardRequest.Model` | 出站写成上游模型名 | Exact | `internal/e2e/chat_e2e_test.go` |
| `messages` | 归一到 `StandardRequest.Messages` | OpenAI 同协议保留；跨协议转换 | Exact / Adapted | `internal/e2e/chat_e2e_test.go`, `internal/e2e/cross_protocol_e2e_test.go` |
| `max_tokens` | 归一到 `StandardRequest.MaxTokens` | OpenAI 上游重写为 `max_completion_tokens` | Exact | `internal/convert/openai.go`, `internal/e2e/chat_e2e_test.go:TestE2E_OpenAIInbound_MaxTokensRewritten` |
| `max_completion_tokens` | 也归一到 `StandardRequest.MaxTokens` | OpenAI 上游仍落到 `max_completion_tokens` | Exact | `internal/model/standard.go`, `internal/convert/openai.go` |
| `tool_choice` | 归一后走 `normalizeOpenAIToolChoice` | OpenAI 上游保留；跨协议依 provider profile 映射 | Exact / Adapted | `internal/convert/openai.go`, `internal/e2e/cross_protocol_e2e_test.go` |
| `response_format` | 存到 `StandardRequest.ResponseFormat` | OpenAI 上游保留；Anthropic/Gemini 走协议映射 | Exact / Adapted | `internal/convert/openai.go`, `internal/e2e/responses_e2e_test.go`, `internal/e2e/gemini_e2e_test.go` |
| `reasoning_effort` | 归一到统一 `Reasoning` | OpenAI chat 回落到 `reasoning_effort` | Adapted | `internal/convert/openai.go`, `internal/ingress/decoder_reasoning_test.go` |
| `logprobs` / `top_logprobs` | 网关请求 shape 能接 | 真正返回仍受模型能力影响 | Capability-bound | `test/test_gateway_api.py` |
| `stream=true` | 标记 `StandardRequest.Stream=true` | 回客户端必须保持 OpenAI SSE chunk | Exact | `internal/e2e/streaming_e2e_test.go:TestE2E_Stream_OpenAI` |

结论：

- OpenAI Chat 的核心风险点不是“能不能收下字段”，而是 `max_tokens` 重写、`tool_choice` 保留、`response_format` 保留，以及 streaming chunk 是否还是 OpenAI wire shape。
- `logprobs` 不能再当成“所有模型必定有”的合同断言，只能当能力相关 smoke。

## 3. OpenAI Responses

代码锚点：

- 入站解码：`internal/ingress/decoder_responses.go`
- 回站格式化：`internal/response/formatter_responses.go`
- 证据：`internal/e2e/responses_e2e_test.go`, `internal/e2e/responses_stateful_e2e_test.go`

| 官网字段/事件 | 网关内部/行为 | 出站或回站合同 | 状态 | 证据 |
|---|---|---|---|---|
| `input` | 归一到标准消息或文本输入 | 兼容模式下转换成目标协议请求体 | Adapted | `internal/e2e/responses_e2e_test.go` |
| `instructions` | 归一到 system 语义 | Anthropic/Gemini 上游映射成 `system` / `systemInstruction` | Adapted | `internal/e2e/responses_e2e_test.go` |
| `previous_response_id` | 进入 routing hints | 用于同 upstream / 同 key 亲和 | Adapted | `internal/e2e/responses_stateful_e2e_test.go` |
| `response_format` | 统一到 `StandardRequest.ResponseFormat` | non-OpenAI upstream 上做降级映射 | Adapted | `internal/e2e/responses_e2e_test.go` |
| `output_text` | formatter 聚合文本内容 | 回客户端时稳定给出 `output_text` | Exact | `internal/response/formatter_responses.go`, `internal/e2e/responses_e2e_test.go` |
| `response.output_text.delta` | 来自 stream formatter | 流式完成前持续输出 text delta | Exact | `internal/response/formatter_responses.go`, `internal/e2e/responses_e2e_test.go` |
| `response.completed` | usage / output 汇总帧 | 流结束时必须出现 | Exact | `internal/e2e/responses_e2e_test.go` |

结论：

- `/v1/responses` 现在的核心是 compatibility mode，不是所有上游都 native preserve。
- 所以这里最重要的是“映射后能否稳定回成 Responses envelope”，而不是要求上游也讲 Responses 原生协议。

## 4. Anthropic Messages / Count Tokens

代码锚点：

- 入站解码：`internal/ingress/decoder_anthropic.go`
- 出站转换：`internal/convert/anthropic.go`
- Count Tokens：`internal/upstream/count_tokens.go`
- 证据：`internal/e2e/anthropic_e2e_test.go`, `internal/e2e/count_tokens_rerank_e2e_test.go`

| 官网字段/头 | 网关内部/行为 | 出站或回站合同 | 状态 | 证据 |
|---|---|---|---|---|
| `anthropic-version` header | 网关出站默认补 `2023-06-01`，允许 override | 上游必须看到该 header | Exact | `internal/upstream/protocol/chat/anthropic.go` |
| `max_tokens` | 入站必填；内部仍用 `StandardRequest.MaxTokens` | Anthropic 上游保持 `max_tokens` | Exact | `internal/ingress/decoder_anthropic.go`, `internal/convert/anthropic.go` |
| `system` | 与 message 分离 | 上游写到顶层 `system` | Exact | `internal/convert/anthropic.go` |
| content blocks | 统一到标准消息 / 工具历史 | OpenAI / Gemini 互转时按 block 语义拆装 | Exact / Adapted | `internal/convert/anthropic.go`, `internal/e2e/cross_protocol_e2e_test.go` |
| `tools` / `tool_choice` | 归一后再映射 | 同协议保留；跨协议适配 | Exact / Adapted | `internal/convert/anthropic.go`, `internal/e2e/cross_protocol_e2e_test.go` |
| `thinking` | 归一成统一 reasoning，再按 Anthropic 形状回写 | 真实效果仍受模型能力影响 | Adapted / Capability-bound | `internal/convert/anthropic.go`, `test/test_gateway_api.py` |
| `stop_reason` / `usage.input_tokens` / `usage.output_tokens` | 回站直接使用 Anthropic shape | 客户端看到 Anthropic 原生字段 | Exact | `internal/e2e/anthropic_e2e_test.go` |
| `POST /v1/messages/count_tokens` | raw passthrough | upstream path 必须仍是 `/v1/messages/count_tokens` | Exact | `internal/e2e/count_tokens_rerank_e2e_test.go:TestE2E_AnthropicCountTokens_Passthrough` |

结论：

- Anthropic Messages 的主风险不是 header/body 能不能收，而是 `system` 抽离、tool history 转译、thinking 预算回写、count_tokens 是否真的命中正确上游路径。

## 5. Gemini Native

代码锚点：

- 入站解码：`internal/ingress/decoder_gemini.go`
- 出站构造：`internal/convert/gemini.go`
- 证据：`internal/e2e/gemini_e2e_test.go`, `internal/e2e/cross_protocol_e2e_test.go`

| 官网字段/路径 | 网关内部/行为 | 出站或回站合同 | 状态 | 证据 |
|---|---|---|---|---|
| `/v1beta/models/{model}:generateContent` | model 从 URL path 抽取 | path 必须保留动作后缀 | Exact | `internal/ingress/decoder_gemini.go`, `internal/e2e/gemini_e2e_test.go` |
| `/v1beta/models/{model}:streamGenerateContent` | stream=true 走原生 Gemini stream path | path + SSE contract 必须保留 | Exact | `internal/e2e/gemini_e2e_test.go:TestE2E_GeminiInboundStreaming` |
| `contents` / `systemInstruction` | 归一到标准消息 / system | 跨协议时做消息转换 | Exact / Adapted | `internal/ingress/decoder_gemini.go`, `internal/e2e/cross_protocol_e2e_test.go` |
| `generationConfig.maxOutputTokens` | 归一到 `StandardRequest.MaxTokens` | OpenAI / Anthropic 方向可逆映射 | Adapted | `internal/ingress/decoder_gemini.go`, `internal/providercaps/gemini.go` |
| `responseMimeType` + `responseSchema` | 归一到统一 `response_format`，同时保留 Gemini 原生字段 | Gemini 同协议保留；跨协议映射 | Exact / Adapted | `internal/ingress/decoder_gemini.go`, `internal/convert/gemini.go`, `internal/e2e/gemini_e2e_test.go:TestE2E_GeminiInboundJSONMode` |
| `thinkingConfig.thinkingBudget` | 归一到 `ThinkingBudget` | 跨协议走推理预算映射 | Adapted | `internal/ingress/decoder_gemini.go`, `internal/e2e/cross_protocol_e2e_test.go` |
| header `x-goog-api-key` | Gemini provider auth header | 上游必须看到该 header | Exact | `internal/upstream/protocol/chat/gemini.go`, `internal/e2e/gemini_e2e_test.go` |

结论：

- Gemini native 最关键的是 path contract 和 `generationConfig` 字段保真。
- `responseSchema` / `responseMimeType` 现在已经有明确代码锚点和 e2e 证据，不再只是口头约定。
- 外部 smoke 现在还会额外检查 native `generateContent` / `streamGenerateContent`
  响应头里是否带有 gateway 的 `X-Request-Id`，用于补强 Header 合同证据。

## 6. Zhipu / GLM Native

代码锚点：

- 原生入口注册：`internal/ingress/decoder_registry.go`
- 证据：`internal/e2e/zhipu_e2e_test.go`, `internal/e2e/multi_binding_e2e_test.go`

| 官网字段/路径 | 网关内部/行为 | 出站或回站合同 | 状态 | 证据 |
|---|---|---|---|---|
| `/api/paas/v4/chat/completions` | GLM native ingress | path 必须保持原生别名 | Exact | `internal/e2e/zhipu_e2e_test.go` |
| `/api/coding/paas/v4/chat/completions` | coding binding | 路由必须落到 coding binding | Exact | `internal/e2e/multi_binding_e2e_test.go` |
| OpenAI-compatible `messages` / `tool_choice` / `response_format` | 作为 GLM native body 直接前传 | 同协议保留 | Exact | `internal/e2e/zhipu_e2e_test.go` |
| streaming `tool_calls` | SSE chunk 原样保留 | 客户端仍看到 OpenAI-style tool_calls chunk | Exact | `internal/e2e/zhipu_e2e_test.go` |
| `/api/paas/v4/embeddings` | Zhipu embeddings alias | path 和 response shape 均需保留 | Exact | `internal/e2e/zhipu_e2e_test.go` |

结论：

- Zhipu native 的重点不是跨协议转换，而是“原生别名入口不能被错误吸到 OpenAI/Anthropic/Gemini 兼容链路里”。
- 外部 smoke 现已覆盖 chat / coding / embeddings，以及 chat / coding 的 streaming 形态，
  用来验证这些原生别名入口在真实环境里仍然能走通。

## 7. 当前最值得继续盯的风险点

1. `test/` 外部 smoke 能证明“入口对外合同”和“真实环境可用性”，但不能替代 `internal/e2e` 的 wire-level 断言。
2. `logprobs`、`thinking` 这类字段一定要继续按 `Capability-bound` 处理，避免把模型能力问题误判成 gateway 适配 bug。
3. 2026-05-21 已补的高价值证据：
   - `internal/e2e/cross_protocol_e2e_test.go` 现已覆盖代表性的跨协议 error envelope
   - `internal/e2e/cross_protocol_e2e_test.go` 现已覆盖 OpenAI / Anthropic / Gemini 间 system 字段位置转换
   - `internal/e2e/multi_binding_e2e_test.go` 现已通过 `RequestEvent.Decision.Attempts[].Attributes.resolved_api_type` 证明 GLM coding 入口确实命中 `glm_coding`
   - `internal/e2e/multi_binding_e2e_test.go` 现已补 `AnthropicInbound_ResolvesToAnthropicViaZhipu`，把 Zhipu 三入口中的 `/v1/messages` 也纳入 deterministic e2e
   - `internal/e2e/multi_binding_e2e_test.go` 现已断言 `/v1/responses` native binding 真正把 `previous_response_id` 透传到 upstream，而不只是“返回 200”
   - OpenAI 形态 mock 已开始统一补 `object` / `created` / `model`，流式首块补 `delta.role:"assistant"`，避免测试夹带非官方瘦身 schema
4. 新增公开入口或新增字段映射时，需要同时更新：
   - `docs/protocol-mirror/2026-05-20-endpoint-contract-checklist.md`
   - `internal/e2e/endpoint_contract_matrix_test.go`
   - 外部 smoke 跑法文档 `docs/protocol-mirror/2026-05-21-external-smoke-runbook.md`
