# 协议 / Provider / Adapter 对照表

这份表主要回答 4 个问题：

- 接入层支持哪些客户端协议
- 转发层如何把 provider 解析到 adapter bundle
- 响应层如何按客户端协议回写
- “同模型多厂商”时到底该复用几套 adapter / formatter

## 1. 总体原则

- ingress 只关心“客户端怎么调用网关”
- routing 只关心“该选哪个逻辑模型 / provider / key”
- providerprofile 只关心“这个 provider 最终走哪套 bundle”
- upstream adapter 只关心“怎么和上游 provider 说话”
- response formatter 只关心“怎么按入站协议回给客户端”

所以：

- 相同模型，不同厂商，如果上游线协议一致，优先共用 adapter bundle
- 相同模型，不同厂商，如果只是客户端协议相同，也优先共用 response formatter
- 只有在请求拼装 / 响应解析真的有差异时，才新建独立 bundle

## 2. 当前支持矩阵

| 客户端入站协议 | 典型入口 | provider profile 的 `UpstreamProtocol` | 常见 bundle | request adapter | response adapter | client formatter |
|---|---|---|---|---|---|---|
| OpenAI Chat Completions | `/v1/chat/completions` | `openai` / `anthropic` / `gemini` / `glm` 均可被路由命中 | `openai` / `azure` / `doubao` / `anthropic` / `gemini` / `glm` | 按 provider bundle 选 | 按 provider bundle 选 | `OpenAIFormatter` |
| OpenAI Responses | `/v1/responses` | 同上 | 同上 | 按 provider bundle 选 | 按 provider bundle 选 | `ResponsesFormatter` |
| Anthropic Messages | `/v1/messages` | 同上 | 同上 | 按 provider bundle 选 | 按 provider bundle 选 | `AnthropicFormatter` |
| Gemini GenerateContent | `/v1beta/models/...` | 同上 | 同上 | 按 provider bundle 选 | 按 provider bundle 选 | `GeminiFormatter` |
| GLM Native Chat | `/api/paas/v4/chat/completions` | 常见为 `glm`，也可路由到其他 provider | `glm` / 其他 bundle | 按 provider bundle 选 | 按 provider bundle 选 | 当前走 GLM/OpenAI 兼容回写路径 |

## 3. 当前内置 provider -> bundle 对照

| provider | profile 模板 | `UpstreamProtocol` | bundle | 说明 |
|---|---|---|---|---|
| `openai` | `OpenAICompatibleProfile` | `openai` | `openai` | 标准 OpenAI-compatible |
| `deepseek` | `OpenAICompatibleProfile` | `openai` | `openai` | 复用 OpenAI bundle |
| `kimi` | `OpenAICompatibleProfile` | `openai` | `openai` | 复用 OpenAI bundle |
| `hunyuan` | `OpenAICompatibleProfile` | `openai` | `openai` | 复用 OpenAI bundle |
| `qwen` | `OpenAICompatibleProfile` | `openai` | `openai` | 复用 OpenAI bundle |
| `cohere` | `OpenAICompatibleProfile` | `openai` | `openai` | 复用 OpenAI bundle |
| `mistral` | `OpenAICompatibleProfile` | `openai` | `openai` | 复用 OpenAI bundle |
| `groq` | `OpenAICompatibleProfile` | `openai` | `openai` | 复用 OpenAI bundle |
| `doubao` | `OpenAICompatibleProfileWithBundle` | `openai` | `doubao` | 请求拼装有 provider 特殊性 |
| `azure` | `OpenAICompatibleProfileWithBundle` | `openai` | `azure` | URL / 鉴权规则特殊 |
| `anthropic` | `DirectProtocolProfile` | `anthropic` | `anthropic` | 独立线协议 |
| `gemini` | `DirectProtocolProfile` | `gemini` | `gemini` | 独立线协议 |
| `zhipu` | `DirectProtocolProfile` | `glm` | `glm` | GLM / 智谱原生协议 |

## 4. 相同模型多厂商时应该有几个 adapter

结论不是“按厂商数量机械复制”，而是：

- `provider profile`：通常按厂商一个映射项
- `adapter bundle`：按“上游线协议 / 请求拼装 / 响应解析差异”建
- `formatter`：按“客户端入站 contract”建

### 4.1 什么时候可以共用 bundle

如果 3 个厂商都兼容 OpenAI 上游请求/响应线格式，例如：

- 请求 URL 规则兼容
- header / auth 规则兼容
- 非流式 JSON 响应兼容
- SSE 事件形状兼容

那么通常只需要：

- 3 个 provider profile
- 1 套 `openai` bundle
- 1 套对应的 client formatter

### 4.2 什么时候应该拆独立 bundle

遇到以下任一差异，就应考虑新 bundle：

- URL path 模式不同
- 鉴权头不同
- API version 注入方式不同
- body 字段名或结构不同
- SSE 事件结构不同
- 错误响应结构差异大到需要独立解析

例如当前：

- `azure` 单独 bundle
- `doubao` 单独 bundle
- `glm` 单独 bundle

## 5. 首发排障建议

请求到来后，优先看这些步骤日志：

1. `模型主路由解析`
2. `解析 provider profile 与 adapter bundle`
3. `准备上游尝试`
4. `上游尝试完成`
5. `处理上游响应`
6. `响应已写回客户端`

其中第 2 步能直接告诉你：

- provider profile 是否命中
- 是否命中了 `adapter_override`
- 最终 bundle 是什么
- profile 声明协议是什么
- 实际上游协议是什么

这一步最适合排查：

- 为什么 openai inbound 最终走了 anthropic/gemini/glm
- 为什么某个 provider 没走预期 bundle
- 为什么 route 配了 adapter override 后行为变了

## 6. 新增一个 provider 的推荐顺序

1. 先在 `internal/providerprofile/` 新增 profile
2. 判断是否需要新增 bundle
3. 如需新增，在 `BuiltinProtocolBundles()` 注册
4. 补 `protocol_registry_test`
5. 补 adapter 单测
6. 补最小 e2e
7. 跑 `go test ./internal/... ./cmd/gateway`

## 7. 当前代码里最关键的入口

- provider profile 模板：`internal/providerprofile/templates.go`
- provider 注册表：`internal/providerprofile/registry.go`
- 内置 bundle：`internal/upstream/bundle_templates.go`
- 默认 adapter registry：`internal/upstream/builtin_registry.go`
- provider -> bundle 解析：`internal/upstream/adapter.go`
- client formatter 注册：`internal/response/builtin_registry.go`
