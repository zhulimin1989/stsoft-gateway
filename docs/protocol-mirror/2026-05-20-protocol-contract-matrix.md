# 2026-05-20 Protocol Contract Matrix

核对日期：2026-05-20

目的：把第三方协议官方资料、网关当前入口、现有测试覆盖、以及需要补的适配回归点放到一张表里，后续补测试和排查协议兼容问题都以此为准。

注意：

- 本文档记录的是"协议合同"与"网关适配责任边界"。
- "某个真实模型当前是否支持某字段"属于能力问题，不等同于协议问题。
- 适配测试应优先验证 wire request / wire response，而不是只看最终 200/400。

## 1. 官方资料索引

### OpenAI

- Chat Completions:
  - https://platform.openai.com/docs/api-reference/chat/create
- Responses:
  - https://platform.openai.com/docs/api-reference/responses/create

### Anthropic

- Messages:
  - https://docs.anthropic.com/en/api/messages
- Messages Count Tokens:
  - https://docs.anthropic.com/en/api/messages-count-tokens

### Gemini

- Generate Content:
  - https://ai.google.dev/api/generate-content

### Zhipu / GLM

- Chat Completions:
  - https://docs.bigmodel.cn/api-reference/%E6%A8%A1%E5%9E%8B-api/%E5%AF%B9%E8%AF%9D%E8%A1%A5%E5%85%A8
- Embeddings:
  - https://docs.bigmodel.cn/api-reference/%E6%A8%A1%E5%9E%8B-api/%E6%96%87%E6%9C%AC%E5%B5%8C%E5%85%A5

## 2. 网关入口总览

当前网关公开入口来自 decoder registry 与手工路由：

- `POST /v1/chat/completions` - OpenAI Chat
- `POST /v1/responses` - OpenAI Responses
- `POST /v1/messages` - Anthropic Messages
- `POST /v1/messages/count_tokens` - Anthropic Count Tokens
- `POST /v1beta/models/*:generateContent` - Gemini
- `POST /v1beta/models/*:streamGenerateContent` - Gemini stream
- `POST /v1/embeddings` - OpenAI-style embeddings
- `POST /v1/rerank` - rerank
- `POST /api/paas/v4/chat/completions` - Zhipu GLM
- `POST /api/coding/paas/v4/chat/completions` - Zhipu GLM Coding
- `POST /api/paas/v4/embeddings` - Zhipu embeddings
- `GET /v1/models`
- `GET /live`
- `GET /ready`
- `GET /health`

本地代码位置：

- `internal/ingress/decoder_registry.go`
- `internal/ingress/server.go`

## 3. 协议矩阵

### 3.1 OpenAI Chat Completions

网关入口：

- `POST /v1/chat/completions`

本地代码：

- 解码：`internal/ingress/decoder.go`
- 出站转换：`internal/convert/openai.go`
- 快路径：`internal/upstream/fast_path.go`

关键协议点：

- 现代 OpenAI 请求里，网关内部 `MaxTokens` 出站时应写到 `max_completion_tokens`，而不是继续透传 `max_tokens`。
- `tool_choice`、`response_format`、`reasoning_effort` 需要按目标上游能力决定 Preserve / Adapt / Drop。
- 流式模式下应返回 OpenAI 风格 SSE chunk。

现有覆盖：

- `test/test_gateway_api.py` 对该入口做了较多公网合同 smoke。
- `internal/e2e/chat_e2e_test.go` 已验证 `tools`、`tool_choice`、`response_format` 等直接转发场景。
- `internal/e2e/chat_e2e_test.go` 已补 `max_tokens` 到 `max_completion_tokens` 的端到端可观测回归。
- `internal/upstream/fast_path_test.go` 已新增 `max_tokens` 与 fast path 的回归保护。

当前缺口：

- `max_tokens` -> `max_completion_tokens` 的端到端断言已补齐；仍需保持回归警惕。
- `logprobs` / `top_logprobs` 已从“强成功断言”调整为 capability-aware smoke；后续不要再把这类字段当成所有模型必过的协议合同。

建议新增测试：

- OpenAI inbound -> OpenAI upstream: `max_tokens` rewrite
- OpenAI inbound -> OpenAI upstream: `response_format` json object / json schema
- OpenAI inbound -> OpenAI upstream: `tool_choice` preserve

### 3.2 OpenAI Responses

网关入口：

- `POST /v1/responses`

本地代码：

- 解码：`internal/ingress/decoder_responses.go`
- 现有 e2e：`internal/e2e/responses_e2e_test.go`
- stateful compatible mode：`internal/e2e/responses_stateful_e2e_test.go`

关键协议点：

- `input`
- `previous_response_id`
- `store`
- `reasoning`
- `response_format`

现有覆盖：

- Go e2e 已有。
- `test/test_gateway_api.py` 已补 `/v1/responses` 的公网 smoke（最小请求、结构化输入、`previous_response_id`、stream）。

当前缺口：

- 需要补一个矩阵，明确哪些字段在 non-OpenAI upstream 上是 Downgrade，不是 Native preserve。

建议新增测试：

- Responses inbound -> OpenAI upstream: preserve 关键字段
- Responses inbound -> non-OpenAI upstream: downgrade 行为可观测

### 3.3 Anthropic Messages

网关入口：

- `POST /v1/messages`

本地代码：

- 解码：`internal/ingress/decoder_anthropic.go`
- 出站转换：`internal/convert/anthropic.go`
- 响应格式化：`internal/response/formatter_anthropic.go`

关键协议点：

- `max_tokens` 为 Messages 必填
- `system`
- content blocks
- `tools`
- `tool_choice`
- `thinking`
- `stop_reason`
- usage 的 `input_tokens` / `output_tokens`

现有覆盖：

- `test/test_gateway_api.py` 已对 `/v1/messages` 做公网合同 smoke。
- `internal/e2e/anthropic_e2e_test.go`
- `internal/e2e/cross_protocol_e2e_test.go`

当前缺口：

- 需要明确 `thinking`、`output_config` 在跨协议场景中的映射合同。
- 需要区分协议 shape 是否正确，与真实模型是否支持 thinking。

建议新增测试：

- Anthropic inbound -> OpenAI upstream: `tool_choice` 映射
- Anthropic inbound -> OpenAI upstream: `output_config` -> `response_format`
- Anthropic inbound -> Gemini upstream: stream path 与 stop event 映射

### 3.4 Anthropic Count Tokens

网关入口：

- `POST /v1/messages/count_tokens`

本地代码：

- 解码：`internal/ingress/decoder_registry.go`
- 传输：`internal/upstream/count_tokens.go`

关键协议点：

- URL 必须命中 `/v1/messages/count_tokens`
- body 由上游计数接口自行解释，网关应原样透传
- 错误响应合同应保持 Anthropic 风格

现有覆盖：

- 有单元测试：`internal/upstream/count_tokens_test.go`
- 已新增 e2e：`internal/e2e/count_tokens_rerank_e2e_test.go`
- `test/test_gateway_api.py` 已补公网 smoke。

当前缺口：

- 端到端 path 断言已补齐；外部 smoke 仍主要用于确认真实环境可用性，而不是替代 wire-level e2e。

建议新增测试：

- inbound `/v1/messages/count_tokens` -> upstream `/v1/messages/count_tokens`
- error contract 仍是 Anthropic shape

### 3.5 Gemini generateContent / streamGenerateContent

网关入口：

- `POST /v1beta/models/*:generateContent`
- `POST /v1beta/models/*:streamGenerateContent`

本地代码：

- 解码：`internal/ingress/decoder_gemini.go`
- 现有 e2e：`internal/e2e/gemini_e2e_test.go`
- 跨协议：`internal/e2e/cross_protocol_e2e_test.go`

关键协议点：

- path 上包含模型名与动作后缀
- `responseSchema`
- `toolConfig`
- `thinkingBudget`
- stream 结束语义

现有覆盖：

- 已有 stream path 断言：
  - `internal/e2e/gemini_e2e_test.go`
  - `internal/e2e/cross_protocol_e2e_test.go`
- `test/test_gateway_api.py` 已提供可选的 Gemini native 入口 smoke（需显式传 `--gemini-model`）。
- `test/test_gateway_api.py` 已补 `:streamGenerateContent` 的外部 streaming smoke。

当前缺口：

- 需要补对 `thinkingBudget` 和 schema 适配的可观测 wire 断言。

建议新增测试：

- OpenAI inbound -> Gemini upstream: `thinking_budget` mapping
- OpenAI inbound -> Gemini upstream: `response_format` to schema-related fields
- Gemini inbound -> OpenAI / Anthropic upstream: response and stream remap

### 3.6 Embeddings

网关入口：

- `POST /v1/embeddings`
- `POST /api/paas/v4/embeddings`

本地代码：

- 解码：`internal/ingress/decoder_embedding.go`
- e2e：`internal/e2e/embeddings_e2e_test.go`

关键协议点：

- `input`
- `model`
- `encoding_format`
- `dimensions`
- usage

现有覆盖：

- 本地 e2e 有
- `test/test_gateway_api.py` 已改成按 `--embedding-model` / `GATEWAY_EMBEDDING_MODEL` 条件启用，不再永久 skip

当前缺口：

- OpenAI-style `/v1/embeddings` 与 Zhipu-native `/api/paas/v4/embeddings` 现在都可做外部 smoke；
  仍需继续观察真实模型对 `dimensions` 等能力相关字段的差异。

建议新增测试：

- 让 `test/` embeddings 改成 capability-aware，而不是永久 skip
- 补 `/api/paas/v4/embeddings` 的入口验证

### 3.7 Rerank

网关入口：

- `POST /v1/rerank`

本地代码：

- 解码：`internal/ingress/decoder_rerank.go`
- 适配：`internal/upstream/protocol/rerank/cohere_v2.go`

关键协议点：

- query
- documents
- top_n
- max_tokens_per_doc
- return_documents

现有覆盖：

- 目前看得到的是 adapter 单测
- 已新增入口级 e2e：`internal/e2e/count_tokens_rerank_e2e_test.go`
- `test/test_gateway_api.py` 已补最小请求与当前 `501 rerank_dispatch_unwired` 合同 smoke。

当前缺口：

- 需要确认当前实现是 fully wired 还是明确 not implemented contract

建议新增测试：

- `/v1/rerank` 最小请求
- 当前阶段若未接通，应稳定返回明确错误码与错误消息

### 3.8 Zhipu / GLM

网关入口：

- `POST /api/paas/v4/chat/completions`
- `POST /api/coding/paas/v4/chat/completions`
- `POST /api/paas/v4/embeddings`

本地代码：

- `internal/ingress/decoder_registry.go`
- `internal/e2e/zhipu_e2e_test.go`

关键协议点：

- 入口 path 绑定
- protocol identity 区分 `glm` / `glm_coding`
- OpenAI-compatible body

现有覆盖：

- `internal/e2e/zhipu_e2e_test.go` 已有一定基础
- `test/test_gateway_api.py` 已补可选 Zhipu native chat smoke（需显式传 `--zhipu-model`）
- `test/test_gateway_api.py` 已补 Zhipu native / coding native 的外部 streaming smoke。

当前缺口：

- `test/` 已补 GLM coding 与 Zhipu embeddings 的外部 smoke 入口；
  但 GLM coding 目前仍沿用与标准 GLM 相同的上游 URL，若未来厂商公布独立 coding URL，需要同步更新 e2e 与 smoke。

建议新增测试：

- GLM chat 最小请求
- GLM coding 入口分流
- GLM embeddings 入口 path 和响应 shape

## 4. 现有 `test/` 目录定位

当前 `test/` 目录更适合定义为：

- 外网 smoke
- 线上联调
- 排障脚本
- 对 `internal/e2e` 的真实环境补充视角

不适合作为以下目标的唯一质量门：

- 全接口覆盖
- 全协议适配验证
- 稳定 CI 回归

原因：

- 真实外部环境不稳定
- provider 可用性会触发 skip
- 看不到上游实际收到的 wire body
- 容易把"模型能力问题"误判为"协议适配问题"

## 5. 首批建议落地项

按优先级排序：

1. OpenAI Chat: `max_tokens` -> `max_completion_tokens` 端到端 e2e
2. Anthropic Count Tokens: upstream path e2e
3. Gemini: `thinking_budget` / stream path e2e
4. Responses: 外网 smoke 最小集
5. Rerank: 入口级合同测试

## 6. 变更记录

- 2026-05-20：建立首版协议合同矩阵与资料镜像目录。
