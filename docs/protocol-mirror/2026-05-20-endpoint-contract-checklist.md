# 2026-05-20 Endpoint Contract Checklist

核对日期：2026-05-20

目标：把网关公开入口按 5 类合同拆开，明确哪些已经有可执行测试证据，哪些还需要继续补。

状态含义：

- `Exact`：网关职责范围内已经有明确、可执行、可观测的合同测试。
- `Adapted`：跨协议存在映射/降级，但当前已有测试能证明映射行为。
- `Unsupported`：当前产品明确未实现，已有测试钉住清晰失败合同。
- `Capability-bound`：协议 shape 已测，但最终效果仍受真实上游/模型能力影响。

执行约束：

- 本清单的测试证据由 `internal/e2e/endpoint_contract_matrix_test.go` 做可执行校验。
- 若新增/删除公开入口或重命名证据测试，需要同时更新该矩阵。

## OpenAI Chat `POST /v1/chat/completions`

- 路径合同：`Exact`
  - 证据：`internal/e2e/chat_e2e_test.go:TestE2E_OpenAIInboundToOpenAICompat`
- Header 合同：`Exact`
  - 证据：`internal/e2e/chat_e2e_test.go:TestE2E_OpenAIInboundToOpenAICompat`
- Request body 合同：`Exact`
  - 证据：`internal/e2e/chat_e2e_test.go:TestE2E_OpenAIInboundWithTools`
  - 证据：`internal/e2e/chat_e2e_test.go:TestE2E_OpenAIInbound_MaxTokensRewritten`
- Response body 合同：`Exact`
  - 证据：`internal/e2e/chat_e2e_test.go:TestE2E_OpenAIInboundToOpenAICompat`
- Streaming event 合同：`Exact`
  - 证据：`internal/e2e/streaming_e2e_test.go:TestE2E_Stream_OpenAI`

## OpenAI Responses `POST /v1/responses`

- 路径合同：`Adapted`
  - 证据：`internal/e2e/responses_e2e_test.go`
- Header 合同：`Adapted`
  - 证据：`internal/e2e/responses_e2e_test.go`
- Request body 合同：`Adapted`
  - 证据：`internal/e2e/responses_e2e_test.go`
  - 证据：`internal/e2e/responses_stateful_e2e_test.go`
- Response body 合同：`Adapted`
  - 证据：`internal/e2e/responses_e2e_test.go`
- Streaming event 合同：`Adapted`
  - 证据：`internal/e2e/responses_e2e_test.go`

说明：

- Responses 在 non-OpenAI upstream 上多数是 compatible mode，不是 native preserve。

## Anthropic Messages `POST /v1/messages`

- 路径合同：`Exact`
  - 证据：`internal/e2e/anthropic_e2e_test.go`
- Header 合同：`Exact`
  - 证据：`internal/e2e/anthropic_e2e_test.go`
- Request body 合同：`Exact`
  - 证据：`internal/e2e/anthropic_e2e_test.go`
- Response body 合同：`Exact`
  - 证据：`internal/e2e/anthropic_e2e_test.go`
- Streaming event 合同：`Exact`
  - 证据：`internal/e2e/anthropic_e2e_test.go`

## Anthropic Count Tokens `POST /v1/messages/count_tokens`

- 路径合同：`Exact`
  - 证据：`internal/e2e/count_tokens_rerank_e2e_test.go:TestE2E_AnthropicCountTokens_Passthrough`
- Header 合同：`Exact`
  - 证据：`internal/e2e/count_tokens_rerank_e2e_test.go:TestE2E_AnthropicCountTokens_Passthrough`
- Request body 合同：`Exact`
  - 证据：`internal/e2e/count_tokens_rerank_e2e_test.go:TestE2E_AnthropicCountTokens_Passthrough`
- Response body 合同：`Exact`
  - 证据：`internal/e2e/count_tokens_rerank_e2e_test.go:TestE2E_AnthropicCountTokens_Passthrough`
- Streaming event 合同：`N/A`

## Gemini `POST /v1beta/models/*:generateContent`

- 路径合同：`Exact`
  - 证据：`internal/e2e/gemini_e2e_test.go:TestE2E_GeminiInboundToGemini`
- Header 合同：`Exact`
  - 证据：`internal/e2e/gemini_e2e_test.go:TestE2E_GeminiInboundToGemini`
- Request body 合同：`Exact`
  - 证据：`internal/e2e/gemini_e2e_test.go:TestE2E_GeminiInboundJSONMode`
- Response body 合同：`Exact`
  - 证据：`internal/e2e/gemini_e2e_test.go:TestE2E_GeminiInboundToGemini`
- Streaming event 合同：`See stream endpoint`

## Gemini `POST /v1beta/models/*:streamGenerateContent`

- 路径合同：`Exact`
  - 证据：`internal/e2e/gemini_e2e_test.go:TestE2E_GeminiInboundStreaming`
- Header 合同：`Exact`
  - 证据：`internal/e2e/gemini_e2e_test.go:TestE2E_GeminiInboundStreaming`
- Request body 合同：`Exact`
  - 证据：`internal/e2e/gemini_e2e_test.go:TestE2E_GeminiInboundStreamingTools`
- Response body 合同：`Stream only`
- Streaming event 合同：`Exact`
  - 证据：`internal/e2e/gemini_e2e_test.go:TestE2E_GeminiInboundStreaming`
  - 证据：`internal/e2e/gemini_e2e_test.go:TestE2E_GeminiInboundStreamingTools`

## Embeddings `POST /v1/embeddings`

- 路径合同：`Exact`
  - 证据：`internal/e2e/embeddings_e2e_test.go`
- Header 合同：`Exact`
  - 证据：`internal/e2e/embeddings_e2e_test.go`
- Request body 合同：`Exact`
  - 证据：`internal/e2e/embeddings_e2e_test.go`
- Response body 合同：`Exact`
  - 证据：`internal/e2e/embeddings_e2e_test.go`
- Streaming event 合同：`N/A`

## Rerank `POST /v1/rerank`

- 路径合同：`Exact`
  - 证据：`internal/e2e/count_tokens_rerank_e2e_test.go:TestE2E_Rerank_NotImplemented`
- Header 合同：`Exact`
  - 证据：同上
- Request body 合同：`Exact`
  - 证据：同上
- Response body 合同：`Unsupported`
  - 证据：当前明确返回 `501 rerank_dispatch_unwired`
- Streaming event 合同：`N/A`

说明：

- 当前 rerank 的正确合同不是“返回结果成功”，而是“明确告知还未接通 upstream dispatch”。

## Zhipu `POST /api/paas/v4/chat/completions`

- 路径合同：`Exact`
  - 证据：`internal/e2e/zhipu_e2e_test.go`
- Header 合同：`Exact`
  - 证据：`internal/e2e/zhipu_e2e_test.go`
- Request body 合同：`Exact`
  - 证据：`internal/e2e/zhipu_e2e_test.go`
- Response body 合同：`Exact`
  - 证据：`internal/e2e/zhipu_e2e_test.go`
- Streaming event 合同：`Exact`
  - 证据：`internal/e2e/zhipu_e2e_test.go`

## Zhipu coding `POST /api/coding/paas/v4/chat/completions`

- 路径合同：`Exact`
  - 证据：`internal/e2e/multi_binding_e2e_test.go`
- Header 合同：`Exact`
  - 证据：`internal/e2e/multi_binding_e2e_test.go`
- Request body 合同：`Exact`
  - 证据：`internal/e2e/multi_binding_e2e_test.go`
- Response body 合同：`Exact`
  - 证据：`internal/e2e/multi_binding_e2e_test.go`
- Streaming event 合同：`Capability-bound`
  - 说明：可执行 `internal/e2e` 里尚未拆出独立 coding-stream 证据函数；
    但 `test/test_gateway_api.py` 已补外部 streaming smoke，能在真实环境里巡检该入口。

## Zhipu embeddings `POST /api/paas/v4/embeddings`

- 路径合同：`Exact`
  - 证据：`internal/e2e/zhipu_e2e_test.go`
- Header 合同：`Exact`
  - 证据：`internal/e2e/zhipu_e2e_test.go`
- Request body 合同：`Exact`
  - 证据：`internal/e2e/zhipu_e2e_test.go`
- Response body 合同：`Exact`
  - 证据：`internal/e2e/zhipu_e2e_test.go`
- Streaming event 合同：`N/A`

## Models `GET /v1/models`

- 路径合同：`Exact`
  - 证据：`internal/e2e/models_e2e_test.go`
- Header 合同：`Capability-bound`
  - 说明：主要依赖 auth chain / request id 注入，不属于 upstream forwarding 合同
- Request body 合同：`N/A`
- Response body 合同：`Exact`
  - 证据：`internal/e2e/models_e2e_test.go`
- Streaming event 合同：`N/A`

## Probes `/live` `/ready` `/health`

- 路径合同：`Exact`
  - 证据：`internal/e2e/probes_e2e_test.go`
- Header 合同：`Exact`
  - 证据：`internal/e2e/probes_e2e_test.go`
- Request body 合同：`N/A`
- Response body 合同：`Exact`
  - 证据：`internal/e2e/probes_e2e_test.go`
- Streaming event 合同：`N/A`
