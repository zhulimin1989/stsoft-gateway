# 2026-05-21 Gemini Tool Call Contract

核对日期：2026-05-21

目的：把 Gemini function call / tool call 的官方合同、网关内部归一化语义、以及本次修正落地到本地文档，方便后续继续对官网核对。

## 1. 官方资料

- Gemini GenerateContent / StreamGenerateContent：
  - https://ai.google.dev/api/generate-content
- OpenAI Chat Completions（网关内部统一 finish_reason 对齐参考）：
  - https://platform.openai.com/docs/api-reference/chat/create

说明：

- 本文只镜像与 `tool_calls` 适配直接相关的字段，不复制官网全文。
- 若后续官网示例或 enum 有变化，应以以上官方页面重新核对。

## 2. 官方合同结论

### 2.1 Gemini 成功 function call 不是单靠 finishReason 表达

Gemini 成功工具调用时，核心信号在：

- `candidates[].content.parts[].functionCall`

`finishReason` 仍然可能是：

- `STOP`

而不是额外发一个 `FUNCTION_CALL` 枚举。

### 2.2 需要重点关注的 Gemini finishReason 枚举

本次核对时，Gemini 文档中可见的重点枚举包括：

- `STOP`
- `MAX_TOKENS`
- `MALFORMED_FUNCTION_CALL`
- `UNEXPECTED_TOOL_CALL`
- `TOO_MANY_TOOL_CALLS`

结论：

- `FUNCTION_CALL` 不应被当作 Gemini 成功 tool call 的规范 finishReason。
- 真实成功 tool call 应通过 `parts[].functionCall` 判断。

## 3. 网关内部对齐规则

### 3.1 Gemini upstream -> 网关标准响应

当前对齐规则应为：

- `finishReason == "STOP"` 且 `parts[].functionCall` 存在
  - 内部标准 `finish_reason = "tool_calls"`
- `finishReason == "STOP"` 且没有 `functionCall`
  - 内部标准 `finish_reason = "stop"`
- `finishReason == "MAX_TOKENS"`
  - 内部标准 `finish_reason = "length"`
- `MALFORMED_FUNCTION_CALL` / `UNEXPECTED_TOOL_CALL` / `TOO_MANY_TOOL_CALLS`
  - 保留 Gemini 原生语义，不伪装成成功 `tool_calls`

### 3.2 网关标准响应 -> Gemini wire

Gemini 客户端侧应看到：

- `parts[].functionCall` 作为工具调用内容
- `finishReason: "STOP"` 作为成功结束语义

不应再由 gateway 伪造：

- `finishReason: "FUNCTION_CALL"`

## 4. 本次代码修正锚点

已修正的关键文件：

- `internal/upstream/protocol/chat/gemini.go`
- `internal/upstream/sse_parsers.go`
- `internal/upstream/sse_transport.go`
- `internal/response/formatter_gemini.go`

本次修正的核心点：

1. Gemini 非流式解析不再只看 `finishReason` 字符串
2. Gemini 流式解析不再只看 `finishReason` 字符串
3. 识别到 `STOP + functionCall part` 时，内部统一为 `tool_calls`
4. Gemini formatter 改为输出 `STOP + functionCall`，不再输出假 enum
5. 保留对旧测试 / 非规范输入里 `FUNCTION_CALL` 的容错解析，但不再把它作为正确协议写回

## 5. 对应测试证据

关键单测 / e2e：

- `internal/upstream/protocol/chat/gemini_test.go`
- `internal/upstream/sse_transport_test.go`
- `internal/e2e/gemini_e2e_test.go`
- `internal/e2e/cross_protocol_e2e_test.go`
- `internal/e2e/responses_e2e_test.go`
- `internal/response/formatter_test.go`

建议的最小验证命令：

```bash
go test ./internal/upstream/protocol/chat ./internal/upstream ./internal/response ./internal/e2e -run 'Gemini|Responses|CrossProtocol'
```

更宽验证：

```bash
go test -count=1 ./internal/upstream ./internal/e2e
```

## 6. 这条结论对审计文档意味着什么

对 `docs/2026-05-21-e2e-audit.md` 的结论判断：

- 该审计把 Gemini `FUNCTION_CALL` 问题列为高优先级是合理的
- 且它不是“只补测试就行”的问题，而是“测试与实现互相背书”的真实合同偏差

所以后续看审计项时，可以把这条当成一个判定标准：

- 只要测试 mock 复用了错误协议假设，就必须同时检查实现是否也被同一个错误前提污染
