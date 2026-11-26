# 网关模型接口 / 协议兼容 / 响应适配测试清单（2026-05-22）

> 目的：把“网关当前实际暴露的接口面”与“厂商官方 API 合同”对齐，沉淀成一份可执行的兼容性测试清单，最终能回答 4 个问题：
>
> 1. 网关到底暴露了哪些模型接口
> 2. 每个接口对接哪些厂商协议 / 上游端点 / outbound api_type
> 3. 请求参数哪些真支持、哪些被改名、哪些被静默丢弃、哪些应明确拒绝
> 4. 响应体 / SSE / usage / error envelope 是否按客户端协议正确适配

---

## 0. 这份文档现在如何作为“当前已全面覆盖的证明”使用

### 0.1 结论

- 现在**可以**，但前提是：对外支持声明必须严格等于“当前承诺支持矩阵”，不能把 backlog、潜在能力、只有单测的适配器能力、或尚未纳入承诺矩阵的长尾 provider 一并算作“已支持”。
- 这里说的“当前已全面覆盖”，不是指“仓库里所有想到的细粒度协议场景都补测完了”；而是指“当前真正承诺给外部的支持范围，每一个单元格都有可执行证据，未支持项也被明确收口”。
- 这份文档现在承担的是**主索引**角色；真正的“可执行证明”由下面两份矩阵测试提供：
  - `internal/e2e/compat_matrix_test.go`
    - 机械校验 `committedCompatibilityPairs` 中每个 `inbound -> upstream -> capability` 承诺单元格，都绑定到真实存在的 `TestE2E_*`。
  - `internal/e2e/endpoint_contract_matrix_test.go`
    - 机械校验每个公开入口在 `path/header/request_body/response_body/streaming_event` 维度上的当前契约状态与证据测试。
- 因此，**这份文档 + 上述两份可执行矩阵**，已经可以作为“当前对外支持口径已被覆盖证明”的依据；后文仍保留 `[G]` 项，是为了驱动协议深水区增强，而不是继续放大当前承诺范围。

### 0.2 当前承诺支持矩阵（可直接对外）

下表是当前唯一允许对外使用的支持口径。它只包含两类内容：

- 已有可执行证据的承诺项
- 明确不支持、且对外要说清楚的收口项

| 范围 | 当前可对外承诺 | 证据锚点 | 不包含在当前承诺里的内容 |
| --- | --- | --- | --- |
| OpenAI Chat 入口 `POST /v1/chat/completions` | `openai -> openai/anthropic/gemini` 的 `chat/stream/tools/streaming_tools/json_mode/vision` | `internal/e2e/compat_matrix_test.go`, `internal/e2e/endpoint_contract_matrix_test.go` | `include_usage` 深断言、音频/预测 token extras、穷尽型 error envelope 细分 |
| Anthropic Messages 入口 `POST /v1/messages` | `anthropic -> anthropic/openai/gemini` 的 `chat/stream/tools/streaming_tools/json_mode/vision` | 同上 | `anthropic-beta` 深变体、cache/service_tier usage 深断言、穷尽型错误矩阵 |
| Gemini 入口 `POST /v1beta/models/{model}:generateContent` / `:streamGenerateContent` | `gemini -> gemini/openai/anthropic` 的 `chat/stream/tools/streaming_tools/json_mode/vision` | 同上 | `thinkingBudget`、`safetySettings`、Gemini built-in tools 深断言 |
| GLM 原生入口 `POST /api/paas/v4/chat/completions` / `POST /api/coding/paas/v4/chat/completions` | `glm -> zhipu` 的 `chat/stream/tools/streaming_tools/json_mode/vision`，以及 coding 路由 contract | `internal/e2e/compat_matrix_test.go`, `internal/e2e/endpoint_contract_matrix_test.go`, `internal/e2e/zhipu_e2e_test.go` | 把“所有 OpenAI-compatible 厂商”自动扩展成已支持 |
| OpenAI Responses 入口 `POST /v1/responses` | `responses -> openai/anthropic/gemini` 的 `chat/stream/tools/streaming_tools/json_mode/vision`；`openai_responses` native binding 基本链路、stateful 字段接入、streaming usage 有现证 | `internal/e2e/compat_matrix_test.go`, `internal/e2e/endpoint_contract_matrix_test.go`, `internal/e2e/multi_binding_e2e_test.go`, `internal/e2e/responses_streaming_usage_e2e_test.go` | 所有 binding 下的 stateful 深语义、退役 header HTTP 层严格模式 |
| OpenAI Embeddings 入口 `POST /v1/embeddings` | OpenAI-compatible / Gemini / Azure / GLM 的基础 request/response contract | `internal/e2e/endpoint_contract_matrix_test.go`, `internal/e2e/embeddings_e2e_test.go`, `internal/e2e/zhipu_e2e_test.go` | Gemini batch array、长尾 OpenAI-compatible 厂商批量外推 |
| Anthropic Count Tokens `POST /v1/messages/count_tokens` | 官方 path/header/request/response passthrough | `internal/e2e/endpoint_contract_matrix_test.go`, `internal/e2e/count_tokens_rerank_e2e_test.go` | `anthropic-beta` 深变体、协议错误体穷举 |
| Models / Probe | `GET /v1/models`、`/live`、`/ready`、`/health` 当前 HTTP contract | `internal/e2e/endpoint_contract_matrix_test.go` | 不外推为“所有模型筛选/权限语义都已穷尽覆盖” |
| 明确不支持项 | `POST /v1/rerank` 当前对外契约是 `501 rerank_dispatch_unwired`；Anthropic Message Batches 当前未支持 | `internal/e2e/count_tokens_rerank_e2e_test.go`，本文档 §5.6 / §5.12 | 不得对外宣传为“部分支持” |

### 0.2.1 承诺矩阵的前置条件（必须显式校验，不能默认成立）

§0.2 列出的"已可对外承诺"成立有一组隐性前置——**协议层证明 ≠ 端到端可用**。任何下游集成方在引用本承诺矩阵前，必须独立验证这些前置：

| 前置 | 来源 | 不满足时的真实表现 |
| --- | --- | --- |
| publisher 已为每个对外承诺模型声明 `chat/stream/tools/streaming_tools/json_mode/vision` 等 capability flag | publisher 下发的 `gw:model_catalog` 与 `gw:routes` | 网关在 routing/capability filter 阶段返回 `422 capability_not_supported`，**不会进入** convert/upstream 层；承诺矩阵的 E2E 测试在 fixture 拓扑下通过，但生产 publisher 数据下立刻拒 |
| publisher 已为每个承诺的 `inbound × upstream` 组合声明合法的 `ApiTypes` binding | publisher 下发的 `gw:providers` | strict 模式下网关启动失败；non-strict 模式下 binding 标 invalid 跳过，运行时返回 `route_not_found` |
| 后台 KMS / Redis / publisher_outbox 已正常连通 | infra 层 | 配置变更不会到达网关；承诺矩阵冻结在最后一次成功同步的状态 |

实例：截至 2026-05-24，生产 publisher 下发的 OpenAI / Anthropic 主模型 capability 仅声明 `chat/vision/tools`，**没有 `json_mode`**。这意味着即使 §0.2 把 `json_mode` 列为已承诺，外部 SDK 直接请求 `response_format={"type":"json_object"}` 仍会被网关 422 拒绝。详见 §8.9.3 G。

因此本节的对外口径必须同时回答两个问题：
1. **协议层证明**：网关的 convert/dispatch/responder 链路是否正确？由 §0.2 + 矩阵测试回答 ✓
2. **拓扑数据兜底**：publisher 当前下发的能力声明是否真的覆盖了承诺范围？由调用方在使用本矩阵前现场核对 publisher Redis 数据回答

### 0.3 当前不能对外承诺的范围

下面这些内容可以继续在本文档中保留为工程增强 backlog，但**不能**作为当前支持声明向外输出：

- Azure chat 全链路
- Doubao chat / embeddings 全链路
- DeepSeek / Kimi / Qwen / Hunyuan / Mistral / Groq 等长尾 OpenAI-compatible 厂商的“默认兼容”外推
- Gemini embeddings batch array 输入
- 分协议穷尽型 error envelope 矩阵
- OpenAI `include_usage`、audio/prediction token extras 等更深 usage 契约
- Anthropic / Gemini 的扩展 usage 字段与 provider 特有深参数

### 0.4 解释 `[E] / [G] / [U]` 时的口径

为了让本文档既能当“当前证明”，又能继续当“后续补测清单”，这里统一约定：

- **对外证明口径**：只看 §0.2 中列入“当前承诺支持矩阵”的能力，以及 §5 中与之对应的 `[E]` / 明确 unsupported 项。
- **内部增强口径**：§5 中剩余 `[G]` 项继续保留，表示“更细、更深、更稳”的协议深挖目标，但它们不自动扩大当前对外承诺范围。
- 换句话说，本文档现在是“两层结构”：
  - 第一层：当前可证明支持范围
  - 第二层：未来增强和补测 backlog

### 0.5 最小证明命令与判定规则

如果要把“当前支持已被全面覆盖”落成一次可重复执行的验证，最小应执行下面两组矩阵自校验：

```bash
go test ./internal/e2e/... -run "TestE2E_(CompatibilityMatrix|EndpointContractMatrix)"
```

判定规则：

- 只要上述矩阵测试通过，就说明“当前承诺支持矩阵”里的每个承诺单元格，都已经绑定到真实存在的 E2E 证据测试。
- 若未来新增一个对外承诺组合，却没有同步更新 `committedCompatibilityPairs` / `committedCompatibilityCoverage` 或 `endpointContractCoverage`，这组测试应当失败。
- 因此，外部口径必须跟着矩阵走，而不是跟着“代码里似乎也许能跑通”走。

### 0.6 生产上线前还必须并跑的系统级回归

本文件可以直接作为**协议契约兼容性基线**，但不能替代生产上线前的全部功能回归。

尤其下面 3 类系统级行为，必须与本文件的协议基线并跑：

1. `fallback`
2. `circuit breaker`
3. `rate limit / cooling / Retry-After`

原因：这些能力虽然会影响对外 HTTP 行为，但它们的正确性不只取决于协议 adapter，还取决于 routing / dispatch / gate / runtime state / cooling state / error normalize 等运行时链路。

#### 0.6.1 当前已有的测试资产

| 能力 | 当前测试资产 | 当前判断 | 说明 |
| --- | --- | --- | --- |
| `fallback` | `internal/e2e/fallback_e2e_test.go` | 已有较完整 HTTP E2E | 已覆盖同 provider 换 key、跨 provider fallback、model fallback default-deny / opt-in / permission reject、degrade target |
| `rate limit` | `internal/e2e/rate_limit_e2e_test.go` | 已有基础 HTTP E2E | 已覆盖 user RPM、user TPM、provider budget 触发 fallback；但 cooling / 跨请求回避仍更偏底层测试 |
| `circuit breaker` | `internal/e2e/circuit_breaker_e2e_test.go` + `internal/dispatch/dispatch_cb_skip_test.go` | 只有部分系统回归 | 当前更强的是 runtime / dispatch 层测试，尚缺完整的“从公开 HTTP 入口打入 → CB 打开 → route skip / fallback / recovery”E2E 闭环 |

#### 0.6.2 上线前推荐命令

协议基线之外，建议把下面命令纳入上线前回归套件：

```bash
# 1) fallback / rate limit / circuit breaker 现有回归
go test ./internal/e2e/... -run 'Test(E2E_(Fallback|DegradeTarget|UserRPMExceeded|UserTPMExceeded|ProviderBudgetExceeded)|CB_)' -race -count=1

# 2) 调度层关键保护（CB skip / 429 cooling / Retry-After）
go test ./internal/dispatch/... -run 'CB|429Cooling|provider_circuit_open' -race -count=1

# 3) 错误归一与 Retry-After 语义
go test ./internal/response/... -run '429|Retry-After|rate_limit' -race -count=1
```

#### 0.6.3 每类系统回归至少要断言什么

##### `fallback`

至少应断言：

- 主上游失败后是否真的切到下一个 key / provider / model
- default-deny 是否生效；显式 `X-Route-Allow-Fallback=true` 时是否才允许 model fallback
- fallback 成功后 `X-Provider` / `X-Model-ID` / 响应体是否反映真实成交上游
- fallback 被权限或策略拒绝时，是否只停留在 primary attempt
- 流式已写出 chunk 后是否**禁止** fallback（见 `docs/2026-05-14-upstream-connection-and-disconnect.md`）

##### `circuit breaker`

至少应断言：

- 单 key 故障不会误伤 sibling key
- 达到 promote 阈值后 provider-model / route 是否变为不健康
- CB 打开后 gateway 是否直接 skip 坏 plan，而不是继续访问坏上游
- 对外错误是否稳定呈现 `provider_circuit_open` 语义
- `openDuration` 结束后是否进入 half-open；probe success 后是否恢复，failure 后是否重新打开

##### `rate limit / cooling / Retry-After`

至少应断言：

- user RPM / TPM 超限是否返回 `429`
- `Retry-After` header 与 error body 中的 retry 信息是否存在且为正
- admission reject 时是否没有真实打到上游
- provider 级 budget / rate-limit 命中时，是否 skip 当前 provider 并按策略 fallback
- 同请求内某 key 收到 `429` 后，后续 attempt 是否不再重打该 key
- 跨请求 cooling / 跨节点 cooling（若启用 Redis 同步）是否生效

#### 0.6.4 当前仍建议补齐的系统级 gap

下面这些 gap **不阻塞本文档作为协议基线成立**，但若要把上线前“系统回归”也做扎实，建议优先补齐：

- 补 `circuit breaker` 的完整 HTTP E2E：
  - CB 打开后从 `/v1/chat/completions` 入口直接验证 route skip + fallback
  - recovery / half-open 也走真实入口链路
- 补 `429 cooling` 的 HTTP E2E：
  - 同请求命中 429 后不再打同 key
  - 跨请求 cooling 生效
- 补“流式中途断流禁止 fallback / 非流式中途失败允许 fallback”的显式 E2E，避免重构后回归

## 1. 这项工作的价值与目标

### 1.1 价值点

这项工作不是“补几条 happy path 测试”，而是做**协议契约验真**：

- 防止“伪兼容”
  - 接口返回 200 不代表兼容；参数可能被静默丢弃，响应结构可能“看起来像”，但语义不对。
- 防止 SDK / 模型升级后的协议回归
  - OpenAI / Anthropic / Gemini / GLM 的字段和事件形状都在演进，网关的协议层最容易出现回归。
- 防止计费与事件口径出错
  - `usage`、`reasoning_tokens`、`cached_tokens`、`audio_tokens`、`service_tier`、`accepted_prediction_tokens` 等字段一旦适配错误，会直接污染 usage event、账单与后续对账。
- 防止对外宣传失真
  - 必须把“已支持 / 部分支持 / 未支持 / 路由已接但未打通”区分清楚，而不是把所有已注册路由都算成能力。

### 1.2 最终目标

最终要产出一份可持续维护的真值表：

`入口协议 × 上游厂商 × 端点 × outbound api_type × 参数 / 响应能力 × 当前状态 × 证据`

其中 **§5 测试清单** 统一使用 3 态封闭枚举：

- `[E] EVIDENCE`
  - 已有证据。对 `P0` 项要求填写“关键测试函数（P0必填）”，指向具体 `func TestXxx`。
- `[G] GAP`
  - 行为已实现，但缺测试、缺 HTTP 契约、缺 E2E、或缺关键断言。
- `[U] UNIMPL`
  - 代码路径未实现；若只是文档收口，应在备注里标明“仅文档明确不支持”。

说明：§2 的“当前代码状态”是**入口/代码接入状态**，不与 §5 的测试证据状态混用。

---

## 2. 当前网关实际暴露的接口面

依据代码：`internal/ingress/decoder_registry.go`、`internal/ingress/server.go`

| 入口 | 入站协议 | outbound api_type / binding | 当前代码状态 | 备注 |
| --- | --- | --- | --- | --- |
| `POST /v1/chat/completions` | OpenAI Chat Completions | 由路由计划决定，如 `openai` / `anthropic` / `gemini` / `glm` / `azure` / `doubao` / `cohere_v2` | 已接入 | 核心标准入口 |
| `POST /v1/responses` | OpenAI Responses | `openai_responses` 时走 native；其他 binding 走 compatible，最终由 dispatch 合同检查决定 | 已接入 | native / compatible 是 **outbound binding** 语义，不是单纯 inbound 协议语义 |
| `POST /v1/embeddings` | OpenAI Embeddings | 由路由计划决定，如 `openai` / `gemini` / `glm` / `azure` / `doubao` | 已接入 | 默认 OpenAI-compatible embeddings 入口 |
| `POST /v1/messages` | Anthropic Messages | 常见为 `anthropic`，也可跨协议转到其他 provider | 已接入 | 原生 Anthropic 客户端入口 |
| `POST /v1/messages/count_tokens` | Anthropic Count Tokens | 当前仅 Anthropic family 有意义 | 已接入 | 原样 passthrough |
| `POST /v1beta/models/{model}:generateContent` / `:streamGenerateContent` | Gemini | 常见为 `gemini`，也可跨协议转到其他 provider | 已接入 | 实际 mux 是单 prefix `POST /v1beta/models/`，decoder 内部按 URL 后缀分流 generate / stream |
| `POST /api/paas/v4/chat/completions` | GLM / Zhipu OpenAI-compatible | 常见为 `glm` | 已接入 | GLM 原生 URL |
| `POST /api/coding/paas/v4/chat/completions` | GLM Coding | 常见为 `glm_coding` | 已接入 | 多 binding 路由 |
| `POST /api/paas/v4/embeddings` | GLM / Zhipu embeddings | 常见为 `glm` | 已接入 | GLM 原生 embeddings URL |
| `POST /v1/rerank` | Gateway canonical rerank | 未来目标是 `cohere_v2` 等 rerank provider | **入口存在但 dispatch 未打通** | `internal/ingress/server.go` 直接返回 `501 rerank_dispatch_unwired` |
| `GET /v1/models` | Models API | 无 outbound api_type | 已接入 | 不属于模型推理协议，但属于 SDK 契约面 |

### 2.1 当前结论

当前测试清单要特别区分三类事实：

- **入口协议**：客户端打到网关的 URL / body contract
- **outbound api_type / binding**：路由器最终选择的上游协议族，如 `openai_responses` / `glm_coding`
- **是否真正可用**：路由已注册不代表 dispatch / responder / usage 已打通

这也是本任务的核心价值：避免把“注册了路由”误当成“协议已支持”。

---

## 3. 本轮对照的官方文档范围

下面只列本轮测试清单直接依赖的**官方文档锚点**。后续用例设计、断言字段和状态判定都以这些官方文档为准。

### 3.1 OpenAI

- Chat Completions API
  - https://platform.openai.com/docs/api-reference/chat
- Responses API
  - https://platform.openai.com/docs/api-reference/responses
- Embeddings API
  - https://platform.openai.com/docs/api-reference/embeddings

重点核对：

- `max_completion_tokens` / `stream_options.include_usage`
- tools / tool_choice / response_format / JSON schema
- Responses 的 `input`、`instructions`、`previous_response_id`、`store`、`truncation`
- 非流式 usage 与流式 usage chunk
- OpenAI error envelope

### 3.2 Anthropic

- Messages API
  - https://docs.anthropic.com/en/api/messages
- Count Message Tokens API
  - https://docs.anthropic.com/en/api/messages-count-tokens
- Message Batches API
  - https://docs.anthropic.com/en/api/message-batches

重点核对：

- `x-api-key`、`anthropic-version`、`anthropic-beta`
- `system`、`messages`、`tools`、`tool_choice`
- `thinking`、`top_k`、`stop_sequences`
- `output_config` / structured output
- SSE 事件与 `usage`
- `count_tokens` 返回契约

### 3.3 Google Gemini

- GenerateContent / StreamGenerateContent API
  - https://ai.google.dev/api/generate-content
- Embeddings / embedContent API
  - https://ai.google.dev/api/embeddings

重点核对：

- `contents` / `systemInstruction` / `generationConfig`
- `responseMimeType` / `responseSchema`
- `thinkingConfig.thinkingBudget`
- `safetySettings`
- `tools` / `tool_config`
- `streamGenerateContent` URL 与事件流
- `embedContent` 单条 / 批量输入行为
- `usageMetadata` 中的 `thoughtsTokenCount`、`cachedContentTokenCount`

### 3.4 Zhipu / GLM

- 智谱 OpenAI 兼容说明
  - https://docs.bigmodel.cn/cn/guide/develop/openai/introduction

重点核对：

- `/api/paas/v4/chat/completions`
- `/api/paas/v4/embeddings`
- Bearer / `id.secret -> JWT` 双模式鉴权
- OpenAI-compatible body + GLM-native reasoning / thinking 映射

### 3.5 Azure OpenAI

- Azure OpenAI REST reference
  - https://learn.microsoft.com/en-us/azure/ai-services/openai/reference

重点核对：

- deployment-scoped URL
- `api-key` header
- `api-version` query
- chat / embeddings 两条路径

### 3.6 Cohere

- Cohere Rerank API v2
  - https://docs.cohere.com/v2/reference/rerank

重点核对：

- `/v2/rerank` 请求体与响应体
- 作为 gateway canonical rerank 的当前差距

---

## 3.7 官方真值源原则（强制）

本清单的**参数、返回字段、错误体、SSE 事件形状**，若要声称“与某厂商官方 API 兼容”，其对比基准**必须来自厂商官网/官方 API 文档**。

允许作为真值源的材料只有：

- 厂商官网 API reference / guide / schema 文档
- 厂商官方 OpenAPI / JSON schema / protobuf / SDK 文档中明确承诺的 wire contract
- 厂商官方 changelog / migration guide 中对字段、事件、错误体的正式说明

以下材料**不能**单独作为契约依据：

- 第三方博客 / 教程 / 聚合站
- 社区帖子 / issue / 论坛回答
- 抓包样例 / 线上偶发表现
- 非官方 SDK 的隐式行为
- “某 provider 自称 OpenAI-compatible”的宣传文案

这些材料最多只能作为：

- 辅助排查线索
- 观察样例（observed behavior）
- 待官方文档确认前的临时经验

换句话说：

- **官网文档定义 contract**
- **网关测试验证 contract**
- **线上观察只用于补充，不用于替代 contract**

### 3.7.1 为什么必须这样

如果直接拿抓包结果、第三方文章、SDK 默认行为做基线，会把下面三类东西混在一起：

- 厂商**正式承诺**的协议字段
- 厂商**历史兼容**但未承诺长期保留的行为
- 厂商**偶发实现细节 / bug / 灰度行为**

这会让“兼容性测试”退化成“经验复现测试”，失去对外说明价值。

### 3.7.2 本文档里什么是“官网契约”，什么是“网关策略”

后续使用本清单时，必须显式区分两类验证：

1. `official_contract`
   - 对比官网是否定义了该参数 / 返回字段 / SSE 事件 / error envelope
   - 问题是：“官网承诺是什么？”
2. `gateway_adaptation`
   - 对比网关是否把该官网契约正确保留、转换、拒绝或降级
   - 问题是：“网关面对这个官网契约时做得对不对？”

例如：

- `stream_options.include_usage` 是否存在、usage chunk 长什么样 —— 属于 `official_contract`
- 当上游不返回 usage 时，网关是否补 usage / 怎样补 —— 属于 `gateway_adaptation`

### 3.7.3 新增 / 改造测试项的记录模板

自本文档后续更新起，新增或重写的测试项**应补充**下面两列元信息：

| 列名 | 含义 |
| --- | --- |
| `官方来源` | 对应厂商官网文档链接或锚点；若无官方锚点，不得标成“官方契约已验证” |
| `对比性质` | 只能取 `official_contract` / `gateway_adaptation` / `observed_only` / `unsupported` |

推荐表头模板：

| ID | 用例 | 目标 | 官方来源 | 对比性质 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |

四种 `对比性质` 的含义：

- `official_contract`
  - 这条断言直接对照厂商官网契约
- `gateway_adaptation`
  - 这条断言验证网关对官方契约的保留 / 适配 / 拒绝 / 降级策略
- `observed_only`
  - 当前只有经验行为或线上观察，**不能**对外宣称为官方兼容承诺
- `unsupported`
  - 当前明确不支持或明确拒绝

### 3.7.4 对当前文档存量条目的解释

当前 §5 的存量表格尚未逐行补齐 `官方来源` / `对比性质` 两列，因此目前的使用规则是：

- `§3` 提供协议级官方文档真值源
- `§5` 提供用例级测试资产、差距、优先级和建议补测路径
- 后续补 GAP 或重写表格时，应优先给 `P0` / `P1` 条目补齐这两列

在存量表尚未逐行回填之前，**不得**把任何“没有官方锚点的经验项”包装成“厂商官方承诺已验证”。

## 4. 测试设计原则

每个用例都应至少覆盖下面 6 个维度中的若干项：

1. **协议接入正确性**
   - 路由是否存在
   - path / query 是否与官方一致
   - auth header 是否与官方一致
2. **请求适配正确性**
   - 参数是否透传 / 重命名 / 下沉 / 拒绝 / 降级
3. **响应适配正确性**
   - 非流式 body 是否按客户端协议回写
4. **SSE 适配正确性**
   - 事件类型、delta、finish、usage 是否正确映射
5. **错误适配正确性**
   - 4xx / 429 / 5xx 是否按入站协议包一层正确 envelope
6. **计量与事件正确性**
   - usage / reasoning / cache / audio / prediction token 是否被提取并写回 `RequestContext` / event

测试结果统一只用 3 档：

- `[E] EVIDENCE`：已有证据
- `[G] GAP`：需补自动化 / 需补更高层契约 / 需补显式断言
- `[U] UNIMPL`：未实现，不能承诺支持

约束：`P0` 行必须填写“关键测试函数（P0必填）”；`[G]` 行若暂无现成测试，应填写建议新增的测试函数名。

---

## 5. 兼容性测试清单（全量盘点：当前承诺支持 + 内部增强 backlog）

下面的清单按“接口 / 协议族”分组。每条用例都对应一个最小验证目标；不要求一次补齐所有实现，但要求每条能力将来都能落到自动化测试或明确标注未支持。

使用方式要和 §0 保持一致：

- 若目的是回答“当前哪些能力可以对外承诺”，优先看 §0.2，并在本节中只引用其对应的 `[E]` / unsupported 行。
- 若目的是推动协议深度增强、补齐更细粒度测试，再看本节剩余 `[G]` 行。

为避免“3 份证据”原则停留在口头，下面各表都加了 **测试文件路径** 列；真正的测试函数名可继续挂在该文件内维护。

### 5.1 OpenAI Chat Completions

依据代码：`internal/ingress/decoder.go`、`internal/convert/openai.go`、`internal/upstream/protocol/chat/openai.go`

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| OAI-CHAT-001 | OpenAI 原生 non-stream happy path | 验证 `/v1/chat/completions` -> OpenAI upstream 路由、Bearer auth、基本响应适配 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/chat_e2e_test.go` | TestE2E_OpenAIInboundToOpenAICompat |
| OAI-CHAT-002 | `max_completion_tokens` 重写 | 客户端发 `max_completion_tokens` / `max_tokens` 时，网关内部统一，再向 OpenAI 上游写 `max_completion_tokens` | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/chat_e2e_test.go` | TestE2E_OpenAIInbound_MaxTokensRewritten |
| OAI-CHAT-003 | `stream_options.include_usage` | 验证流式请求中 usage 是否按 OpenAI 规范返回/注入 | [E] EVIDENCE | 已有自动化证据：已覆盖 include_usage 上送、usage chunk 与 `[DONE]` 终结 | P0 | `internal/e2e/streaming_e2e_test.go`, `internal/response/usage_extractor_test.go` | TestE2E_Stream_OpenAI_IncludeUsageChunk |
| OAI-CHAT-004 | tools / `tool_choice` | 验证 OpenAI tools 与 tool_choice 原样兼容 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/chat_e2e_test.go`, `internal/e2e/streaming_e2e_test.go` | TestE2E_OpenAIInboundWithTools; TestE2E_Stream_OpenAIStreamingTools |
| OAI-CHAT-005 | vision content parts | 验证 `image_url` / mixed parts 不被错误改写 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/chat_e2e_test.go` | TestE2E_OpenAIInboundWithVision |
| OAI-CHAT-006 | `response_format=json_object/json_schema` | 验证 JSON mode / schema 请求与响应契约 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/chat_e2e_test.go` | TestE2E_OpenAIInboundJSONMode |
| OAI-CHAT-007 | `reasoning_effort` | 验证推理强度字段对 OpenAI / OpenAI-compatible 上游的映射 | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/convert/openai_test.go`, `internal/upstream/protocol/chat/openai_test.go` | — |
| OAI-CHAT-008 | `logprobs` / `top_logprobs` | 验证请求字段是否真正透传，以及响应字段是否能回传 | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/convert/openai_test.go` | — |
| OAI-CHAT-009 | `frequency_penalty` / `presence_penalty` / `seed` / `logit_bias` | 验证这些 OpenAI 经典参数未丢失 | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/convert/openai_test.go` | — |
| OAI-CHAT-010 | `metadata` / `tags` 行为 | 验证它们当前会被网关保留在事件侧、但不会继续上送 OpenAI 上游 | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/upstream/fast_path_integration_test.go`, `internal/observe/event_builders_test.go` | — |
| OAI-CHAT-011 | audio / prediction token usage | 验证 `prompt_tokens_details.audio_tokens`、`completion_tokens_details.audio_tokens`、`accepted_prediction_tokens`、`rejected_prediction_tokens` 提取 | [G] GAP | 解析/单测已有，缺端到端证明 | P1 | `internal/response/usage_extractor_test.go`, `internal/upstream/protocol/chat/openai_test.go` | — |
| OAI-CHAT-012 | OpenAI error envelope | 验证 400/401/403/429/5xx 在 OpenAI 入站下返回 OpenAI 风格错误体 | [E] EVIDENCE | 已有入口级 contract + native E2E：已覆盖 decode/auth/upstream 429 三类关键错误路径 | P0 | `internal/ingress/contracts_test.go`, `internal/e2e/native_auth_chain_e2e_test.go`, `internal/e2e/protocol_error_e2e_test.go`, `internal/response/protocol_error_test.go` | TestContracts_ErrorShapeUnified; TestE2E_OpenAINative_AuthChain_RejectsRevokedKey; TestE2E_OpenAIInbound_Upstream429_OpenAIEnvelopeAndRetryAfter |

### 5.2 OpenAI Responses

依据代码：`internal/ingress/decoder_responses.go`、`internal/upstream/protocol/chat/openai_responses.go`、`internal/dispatch/responses_contract_test.go`

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| OAI-RESP-001 | Responses compatible mode happy path | 验证 `/v1/responses` 在 compatible mode 下的基本请求/响应重塑 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/responses_e2e_test.go` | TestE2E_ResponsesInboundToOpenAIUpstream |
| OAI-RESP-002 | Responses native binding happy path | 验证绑定 `api_type=openai_responses` 时走原生 `/v1/responses` upstream | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/multi_binding_e2e_test.go`, `internal/upstream/protocol/chat/openai_responses_test.go` | TestE2E_Responses_NativeBinding_PreservesStatefulFields |
| OAI-RESP-003 | `input` string / array / multimodal | 验证 Responses 输入格式被正确标准化 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/ingress/decoder_responses_test.go`, `internal/e2e/responses_e2e_test.go` | TestDecodeResponsesRequest_StringInput; TestDecodeResponsesRequest_WithInstructionsAndRichContent |
| OAI-RESP-004 | `instructions` -> system 语义 | 验证 system instruction 不丢失 | [G] GAP | 已有测试但缺针对性断言 | P1 | `internal/ingress/decoder_responses_test.go` | — |
| OAI-RESP-005 | `previous_response_id` / `store` / `truncation` 在 native binding | 验证状态字段进入上游原生 responses body | [E] EVIDENCE | 已有 contract + E2E 证据：native binding 会切到原生模式，并保留状态字段进入上游 body | P0 | `internal/dispatch/responses_contract_test.go`, `internal/e2e/multi_binding_e2e_test.go`, `internal/upstream/protocol/chat/openai_responses_test.go` | TestEnforceResponsesContract_NativeBinding_FlipsMode_NoError; TestE2E_Responses_NativeBinding_PreservesStatefulFields |
| OAI-RESP-006 | `previous_response_id` / `store` / `truncation` 在 compatible binding | 验证非 native binding 下的降级/容忍/拒绝逻辑与预期一致 | [E] EVIDENCE | 已有 contract + E2E 证据：strict 模式拒绝，默认模式容忍并维持兼容 | P0 | `internal/dispatch/responses_contract_test.go`, `internal/e2e/multi_binding_e2e_test.go`, `internal/e2e/responses_stateful_e2e_test.go` | TestEnforceResponsesContract_CompatibleBinding_StatefulFields_StrictMode_Rejects; TestE2E_Responses_CompatibleDefault_TolerantOfStatefulFields |
| OAI-RESP-007 | Responses streaming text delta | 验证 `response.output_text.delta` 等事件被正确转成客户端所需输出 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/responses_e2e_test.go`, `internal/upstream/sse_parsers_responses_test.go` | TestE2E_ResponsesStream_OpenAIUpstream |
| OAI-RESP-008 | Responses streaming usage | 验证 `response.completed` usage 提取、usage event 写入与对外 usage 呈现 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/responses_streaming_usage_e2e_test.go`, `internal/e2e/responses_e2e_test.go` | TestE2E_ResponsesNativeStreaming_EmitsUsageEventWithProviderTokens |
| OAI-RESP-009 | Responses tool call / tool result | 验证 native responses 与 compatible formatter 在 tool 场景下不丢语义 | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/response/formatter_responses.go`, `internal/response/sse_transform_responses_test.go` | — |
| OAI-RESP-010 | Responses error envelope | 验证 failed status / upstream error 在客户端仍是 Responses 风格 | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/response/protocol_error_test.go` | — |
| OAI-RESP-011 | 退役 header 默认容忍 | 验证 `X-Gateway-Responses-Mode` 默认仅 warn，不改变 decode-side mode | [E] EVIDENCE | 已有自动化证据 | P1 | `internal/ingress/decoder_responses_test.go` | — |
| OAI-RESP-012 | 退役 header strict=400 | 验证 `GATEWAY_RESPONSES_MODE_HEADER_STRICT=true` 时 legacy header 返回 400 / `ErrResponsesModeHeaderRetired` | [G] GAP | decode 层已有，缺 HTTP 契约层 | P1 | `internal/ingress/decoder_responses_test.go` | — |

### 5.3 OpenAI Embeddings

依据代码：`internal/ingress/decoder_embedding.go`、`internal/upstream/protocol/embed/openai.go`

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| OAI-EMB-001 | OpenAI-compatible embeddings happy path | 验证 `/v1/embeddings` 基本链路 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/embeddings_e2e_test.go` | TestE2E_Embeddings_OpenAICompat |
| OAI-EMB-002 | `input` 支持 string / array[string] / token array | 验证网关对 OpenAI 输入形状的兼容性 | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/ingress/decoder_embedding_test.go`, `internal/upstream/protocol/embed/openai_test.go` | — |
| OAI-EMB-003 | `encoding_format` / `dimensions` / `user` | 验证这些字段不会在通用 OpenAI embed 适配层丢失 | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/ingress/decoder_embedding_test.go`, `internal/upstream/protocol/embed/openai_test.go` | — |
| OAI-EMB-004 | embeddings error envelope | 验证错误形状仍按 OpenAI 返回 | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/response/protocol_error_test.go` | — |

### 5.4 Anthropic Messages

依据代码：`internal/ingress/decoder_anthropic.go`、`internal/convert/anthropic.go`、`internal/upstream/protocol/chat/anthropic.go`

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| ANT-CHAT-001 | Anthropic 原生 non-stream happy path | 验证 `/v1/messages`、`x-api-key`、`anthropic-version` | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/anthropic_e2e_test.go` | TestE2E_AnthropicInboundToAnthropic |
| ANT-CHAT-002 | `anthropic-beta` 头 | 验证 control-plane 注入 beta header 时，chat 与 count_tokens 都能正确携带 | [E] EVIDENCE | 已有 unit + E2E：chat 与 count_tokens 都已覆盖 `anthropic-version` + `anthropic-beta` 透传 | P0 | `internal/upstream/protocol/chat/anthropic_test.go`, `internal/upstream/count_tokens_test.go`, `internal/e2e/anthropic_beta_e2e_test.go` | TestAnthropic_BuildRequest_AnthropicBetaFromPlan; TestBuildAnthropicCountTokensRequest_APIVersionAndBetaOverride; TestE2E_AnthropicInbound_BetaHeaderAndAPIVersion; TestE2E_AnthropicCountTokens_BetaHeaderAndAPIVersion |
| ANT-CHAT-003 | system message 提升 | 验证 OpenAI/Gateway 标准 system 被正确挪到 Anthropic top-level `system` | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/cross_protocol_e2e_test.go`, `internal/convert/anthropic_test.go` | TestE2E_CrossProtocol_System_OpenAIInboundToAnthropicUpstream |
| ANT-CHAT-004 | tools / `tool_choice` | 验证 OpenAI 风格工具定义与 Anthropic `tool_use` / `tool_result` 互转 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/anthropic_e2e_test.go`, `internal/e2e/cross_protocol_e2e_test.go` | TestE2E_AnthropicInboundToolUse; TestE2E_OpenAIInboundToolsToAnthropicUpstream |
| ANT-CHAT-005 | streaming | 验证 Anthropic SSE 事件到 OpenAI / Anthropic 客户端的回写 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/anthropic_e2e_test.go`, `internal/e2e/streaming_e2e_test.go` | TestE2E_AnthropicInboundStreaming; TestE2E_Stream_OpenAIInboundToAnthropicUpstream |
| ANT-CHAT-006 | vision blocks | 验证 image/url/base64 内容块转换 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/anthropic_e2e_test.go`, `internal/e2e/cross_protocol_e2e_test.go` | TestE2E_AnthropicInboundVision; TestE2E_OpenAIInboundVisionToAnthropicUpstream |
| ANT-CHAT-007 | `output_config` / structured output | 验证 response format 适配 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/anthropic_e2e_test.go`, `internal/e2e/cross_protocol_e2e_test.go` | TestE2E_AnthropicInboundJSONMode; TestE2E_OpenAIInboundJSONModeToAnthropicUpstream |
| ANT-CHAT-008 | `thinking` / `reasoning` / `top_k` | 验证 unified reasoning 到 Anthropic `thinking` 映射，以及 `top_k` 是否透传 | [G] GAP | 已有测试但缺针对性断言 | P1 | `internal/convert/anthropic_test.go` | — |
| ANT-CHAT-009 | `metadata.user_id` | 验证当前是否支持透传；若不支持，要明确写成 drop / gap | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/fieldpolicy/fieldpolicy.go`, `internal/convert/anthropic_test.go` | — |
| ANT-CHAT-010 | cache token / service_tier usage | 验证 Anthropic usage 中 cache/read/write 与 `service_tier` 提取 | [G] GAP | 解析/单测已有，缺端到端证明 | P1 | `internal/upstream/protocol/chat/anthropic_test.go`, `internal/response/usage_extractor_test.go` | — |
| ANT-CHAT-011 | error envelope | 验证在 Anthropic 入站时错误仍按 Anthropic envelope 返回 | [E] EVIDENCE | 已有入口级 contract + native E2E：已覆盖 decode/auth/upstream 429 三类关键错误路径 | P0 | `internal/ingress/contracts_test.go`, `internal/e2e/native_auth_chain_e2e_test.go`, `internal/e2e/protocol_error_e2e_test.go`, `internal/response/protocol_error_test.go`, `internal/e2e/disclosure_error_e2e_test.go` | TestContracts_ErrorShapeUnified; TestE2E_AnthropicNative_AuthChain_RejectsRevokedKey; TestE2E_AnthropicInbound_Upstream429_AnthropicEnvelopeAndRetryAfter |

### 5.5 Anthropic Count Tokens

依据代码：`internal/ingress/decoder_anthropic_count_tokens.go`、`internal/upstream/count_tokens.go`、`internal/response/responder.go`

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| ANT-COUNT-001 | `/v1/messages/count_tokens` passthrough happy path | 验证 URL 命中官方 count_tokens 端点，body 原样透传，响应原样回写 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/count_tokens_rerank_e2e_test.go`, `internal/upstream/count_tokens_test.go` | TestE2E_AnthropicCountTokens_Passthrough |
| ANT-COUNT-002 | `anthropic-beta` on count_tokens | 验证 beta header 也适用于 count_tokens | [E] EVIDENCE | 已有 unit + E2E：count_tokens 已覆盖 `anthropic-version` + `anthropic-beta` 透传 | P1 | `internal/upstream/count_tokens_test.go`, `internal/e2e/anthropic_beta_e2e_test.go` | TestBuildAnthropicCountTokensRequest_APIVersionAndBetaOverride; TestE2E_AnthropicCountTokens_BetaHeaderAndAPIVersion |
| ANT-COUNT-003 | Anthropic 风格错误体 | 验证 count_tokens 失败时仍返回 Anthropic 风格错误 envelope | [E] EVIDENCE | 已有 unit + E2E：已覆盖 `WriteProtocolError(count_tokens)` 与入口级 429 error envelope | P1 | `internal/response/protocol_error_test.go`, `internal/e2e/protocol_error_e2e_test.go` | TestWriteProtocolError_CountTokens_UsesAnthropicEnvelope; TestE2E_AnthropicCountTokens_Upstream429_AnthropicEnvelopeAndRetryAfter |

### 5.6 Anthropic Message Batches

依据官方文档存在，但当前代码未见 ingress / transport / responder 支持。

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| ANT-BATCH-001 | 是否存在官方支持声明与网关实际实现 | 明确当前网关未支持 `/v1/messages/batches`，不得对外宣传支持 | [U] UNIMPL | 当前未实现，仅需文档明确不支持 | P0 | `docs/2026-05-22-gateway-protocol-compatibility-test-cases.md` | 建议: TestDocs_AnthropicMessageBatches_NotSupported |
| ANT-BATCH-002 | 若后续实现，补 happy path / cancel / retrieve | 预留测试骨架 | [U] UNIMPL | 代码路径未实现，需先实现再补测 | P2 | `internal/e2e/`（待新增） | — |

### 5.7 Gemini GenerateContent / StreamGenerateContent

依据代码：`internal/ingress/decoder_gemini.go`、`internal/convert/gemini.go`、`internal/upstream/protocol/chat/gemini.go`

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| GEM-CHAT-001 | Gemini 原生 non-stream happy path | 验证 `:generateContent` 路径、`x-goog-api-key`、基本响应映射 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/gemini_e2e_test.go` | TestE2E_GeminiInboundToGemini |
| GEM-CHAT-002 | Gemini 原生 streaming happy path | 验证 `:streamGenerateContent` 路径、SSE 转换、DONE 终结 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/gemini_e2e_test.go`, `internal/e2e/gemini_streaming_done_e2e_test.go` | TestE2E_GeminiInboundStreaming; TestE2E_Stream_GeminiUpstreamToOpenAI_EmitsDoneFrame |
| GEM-CHAT-003 | `responseMimeType` / `responseSchema` | 验证 JSON mode / schema 对 Gemini 原生生效 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/gemini_e2e_test.go`, `internal/convert/gemini_test.go` | TestE2E_GeminiInboundJSONMode |
| GEM-CHAT-004 | `thinkingBudget` | 验证 unified reasoning / Gemini native thinking budget 双向映射 | [G] GAP | 已有测试但缺针对性断言 | P1 | `internal/convert/gemini_test.go` | — |
| GEM-CHAT-005 | `safetySettings` | 验证 safety settings 在 Gemini native 入站与跨协议入站都不丢 | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/convert/gemini_test.go`, `internal/ingress/decoder_gemini_test.go` | — |
| GEM-CHAT-006 | Gemini native tools（如 `googleSearchRetrieval` / `codeExecution`） | 验证 Gemini built-in tools preserve；非 Gemini provider 应明确 drop | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/convert/gemini_test.go`, `internal/fieldpolicy/fieldpolicy.go` | — |
| GEM-CHAT-007 | tools / functionCall / functionResponse | 验证 Gemini tool call 与 OpenAI / Anthropic 工具语义互转 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/gemini_e2e_test.go`, `internal/e2e/cross_protocol_e2e_test.go` | TestE2E_GeminiInboundFunctionCall |
| GEM-CHAT-008 | vision parts | 验证 inlineData / fileData / image_url 互转 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/gemini_e2e_test.go`, `internal/e2e/cross_protocol_e2e_test.go` | TestE2E_GeminiInboundVision |
| GEM-CHAT-009 | `usageMetadata` 全量提取 | 验证 `thoughtsTokenCount`、`cachedContentTokenCount`、modality token 细分 | [G] GAP | 解析/单测已有，缺端到端证明 | P1 | `internal/upstream/protocol/chat/gemini_test.go`, `internal/response/usage_extractor_test.go` | — |
| GEM-CHAT-010 | error envelope | 验证 Gemini 入站错误能返回 Gemini 风格错误体，而不是 OpenAI flat error | [E] EVIDENCE | 已有入口级 contract + native E2E：已覆盖 decode/auth/upstream 400 三类关键错误路径 | P0 | `internal/ingress/contracts_test.go`, `internal/e2e/native_auth_chain_e2e_test.go`, `internal/e2e/protocol_error_e2e_test.go`, `internal/response/protocol_error_test.go`, `internal/e2e/disclosure_error_e2e_test.go` | TestContracts_ErrorShapeUnified; TestE2E_GeminiNative_AuthChain_RejectsRevokedKey; TestE2E_GeminiInbound_Upstream400_GeminiEnvelope |

### 5.8 Gemini Embeddings

依据代码：`internal/upstream/protocol/embed/gemini.go`

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| GEM-EMB-001 | Gemini embed happy path | 验证 `/v1/embeddings` -> `:embedContent` 路由与响应翻译 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/embeddings_e2e_test.go` | TestE2E_Embeddings_Gemini |
| GEM-EMB-002 | 单条 string input | 验证最常见单文本场景 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/upstream/protocol/embed/gemini_test.go`, `internal/e2e/embeddings_e2e_test.go` | TestE2E_Embeddings_Gemini; TestGemini_BodyTranslatedToGeminiShape |
| GEM-EMB-003 | 单元素数组 input | 验证 `input:["..."]` 能兼容 | [G] GAP | 单测已有，缺更高层证据 | P1 | `internal/upstream/protocol/embed/gemini_test.go` | — |
| GEM-EMB-004 | 批量数组 input | 验证当前网关明确拒绝 batch，而不是 silent truncate | [E] EVIDENCE | 已有单测 + 入口级 E2E：已覆盖预拒绝、不打上游、稳定错误体 | P0 | `internal/upstream/protocol/embed/gemini_test.go`, `internal/e2e/embeddings_e2e_test.go` | TestGemini_BatchInputRejected; TestE2E_Embeddings_Gemini_BatchRejected |
| GEM-EMB-005 | Gemini embeddings error envelope | 验证拒绝 batch 时对客户端的错误体是否清晰、稳定 | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/response/protocol_error_test.go` | — |

### 5.9 Zhipu / GLM Chat & Embeddings

依据代码：`internal/ingress/decoder_registry.go`、`internal/upstream/protocol/chat/zhipu.go`、`internal/upstream/protocol/embed/zhipu.go`

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| GLM-CHAT-001 | GLM native chat happy path | 验证 `/api/paas/v4/chat/completions` 官方 path | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/zhipu_e2e_test.go` | TestE2E_ZhipuInboundEndpointAcceptsGLMSDKRequests |
| GLM-CHAT-002 | OpenAI inbound -> GLM upstream | 验证 OpenAI 入口也可正确转到 GLM | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/zhipu_e2e_test.go` | TestE2E_OpenAIInboundToZhipuUpstream |
| GLM-CHAT-003 | plain Bearer key | 验证非 `id.secret` key 走 Bearer passthrough | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/zhipu_e2e_test.go`, `internal/upstream/protocol/chat/zhipu_test.go` | TestE2E_ZhipuUnreachableUpstreamWithPlainBearerKeyReturnsStructuredError; TestZhipu_BearerForNonDottedKey |
| GLM-CHAT-004 | `id.secret` -> JWT | 验证 key 形状触发 JWT 鉴权 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/zhipu_e2e_test.go`, `internal/upstream/protocol/chat/zhipu_test.go` | TestZhipu_BuildRequest_URLIsPaasV4; TestZhipu_JWTForDottedKey |
| GLM-CHAT-005 | native streaming | 验证 GLM 流式 chunk 转换 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/zhipu_e2e_test.go` | TestE2E_ZhipuNativeStream |
| GLM-CHAT-006 | tools / JSON mode / vision | 验证 GLM 作为 OpenAI-compatible body 的这些能力 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/zhipu_e2e_test.go` | TestE2E_ZhipuNativeTools; TestE2E_ZhipuNativeJSONMode; TestE2E_ZhipuNativeVision |
| GLM-CHAT-007 | GLM native thinking | 验证 unified reasoning 会被替换成 GLM `thinking`，而不是保留 `reasoning_effort` | [G] GAP | 已有测试但缺针对性断言 | P1 | `internal/upstream/protocol/chat/zhipu_test.go` | — |
| GLM-EMB-001 | GLM native embeddings happy path | 验证 `/api/paas/v4/embeddings` path 与鉴权 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/zhipu_e2e_test.go`, `internal/upstream/protocol/embed/zhipu_test.go` | TestE2E_ZhipuEmbeddingsEndpoint; TestZhipu_URL |
| GLM-EMB-002 | embeddings error envelope | 验证 GLM embeddings 失败时错误被正确适配 | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/response/protocol_error_test.go` | — |

### 5.10 Azure OpenAI

依据代码：`internal/upstream/protocol/chat/azure.go`、`internal/upstream/protocol/embed/azure.go`

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| AZ-CHAT-001 | Azure chat URL | 验证 deployment-scoped chat URL 与 `api-version` query | [E] EVIDENCE | 已有单测 + E2E：deployment path 与 `api-version` 都有入口级断言 | P0 | `internal/upstream/protocol/chat/azure_test.go`, `internal/e2e/chat_e2e_test.go` | TestAzure_BuildRequest_URLContainsDeploymentAndAPIVersion; TestE2E_OpenAIInboundToAzureChat |
| AZ-CHAT-002 | Azure chat `api-key` header | 验证鉴权不是 Bearer，而是 `api-key` | [E] EVIDENCE | 已有单测 + E2E：已断言 `api-key` 存在且 `Authorization` 为空 | P0 | `internal/upstream/protocol/chat/azure_test.go`, `internal/e2e/chat_e2e_test.go` | TestAzure_BuildRequest_APIKeyHeader; TestE2E_OpenAIInboundToAzureChat |
| AZ-CHAT-003 | Azure chat E2E | 验证完整 gateway -> Azure chat 链路 | [E] EVIDENCE | 已有入口级 E2E：已覆盖 URL、鉴权、模型替换与 `max_tokens` 重写 | P0 | `internal/e2e/chat_e2e_test.go` | TestE2E_OpenAIInboundToAzureChat |
| AZ-CHAT-004 | Azure chat stream / tools / error | 验证 Azure 作为 OpenAI 方言时的流式 / 工具 / 错误兼容 | [G] GAP | 行为目标已定义，缺自动化或更高层验证 | P1 | `internal/e2e/`（待新增） | — |
| AZ-EMB-001 | Azure embeddings URL + `api-version` | 验证 deployment-scoped embeddings URL | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/embeddings_e2e_test.go`, `internal/upstream/protocol/embed/azure_test.go` | TestE2E_Embeddings_Azure; TestAzure_URLContainsDeploymentAndAPIVersion |
| AZ-EMB-002 | Azure embeddings `api-key` | 验证 embeddings 的 header 与路径 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/embeddings_e2e_test.go`, `internal/upstream/protocol/embed/azure_test.go` | TestE2E_Embeddings_Azure; TestAzure_APIKeyHeader |

### 5.11 Doubao / OpenAI-compatible 长尾厂商

依据代码：`internal/upstream/protocol/chat/doubao.go`、`internal/upstream/protocol/embed/doubao_ark.go`、`internal/providercaps/openai_compatible.go`

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| OAI-COMP-001 | Doubao chat URL | 验证 `/api/v3/chat/completions` | [E] EVIDENCE | 已有单测 + E2E：Ark V3 path 已在 chat 链路上被入口级断言 | P0 | `internal/upstream/protocol/chat/doubao_test.go`, `internal/e2e/chat_e2e_test.go` | TestDoubao_BuildRequest_URLIsArkV3; TestE2E_OpenAIInboundToDoubaoChat |
| OAI-COMP-002 | Doubao embeddings URL | 验证 `/api/v3/embeddings`，避免误打 `/v1/embeddings` | [E] EVIDENCE | 已有单测 + E2E：Ark V3 embeddings path 已被入口级断言 | P0 | `internal/upstream/protocol/embed/doubao_ark_test.go`, `internal/e2e/embeddings_e2e_test.go` | TestDoubaoArk_BuildEmbeddingRequest_URLIsArkV3; TestE2E_Embeddings_Doubao |
| OAI-COMP-003 | Doubao chat E2E | 验证 path / auth / response parse | [E] EVIDENCE | 已有入口级 E2E：已覆盖 path、Bearer auth、模型替换与响应解析 | P0 | `internal/e2e/chat_e2e_test.go` | TestE2E_OpenAIInboundToDoubaoChat |
| OAI-COMP-004 | Doubao embeddings E2E | 验证 path / auth / response parse | [E] EVIDENCE | 已有入口级 E2E：已覆盖 path、Bearer auth、模型替换、input passthrough 与响应解析 | P0 | `internal/e2e/embeddings_e2e_test.go` | TestE2E_Embeddings_Doubao |
| OAI-COMP-005 | DeepSeek / Kimi / Qwen / Hunyuan / Mistral / Groq 至少各 1 条链路验证 | 避免“挂着 OpenAI-compatible 标签就默认全支持” | [G] GAP | 行为目标已定义，缺自动化或更高层验证 | P1 | `internal/e2e/`（待新增） | — |
| OAI-COMP-006 | 长尾厂商 error body 适配 | 验证上游错误不会透出不兼容 envelope 或 provider 私有字段 | [G] GAP | 行为目标已定义，缺自动化或更高层验证 | P1 | `internal/response/error_normalize_test.go`, `internal/e2e/disclosure_error_e2e_test.go` | — |

### 5.12 Cohere Rerank

依据代码：`internal/ingress/decoder_rerank.go`、`internal/upstream/protocol/rerank/cohere_v2.go`、`internal/ingress/server.go`

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| RERANK-001 | `/v1/rerank` 当前状态验真 | 验证当前不是“已支持 rerank”，而是“入口存在但 dispatch 还未打通” | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/count_tokens_rerank_e2e_test.go` | TestE2E_Rerank_NotImplemented |
| RERANK-002 | `501 rerank_dispatch_unwired` 契约 | 验证现在返回 501，且错误码稳定 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/count_tokens_rerank_e2e_test.go` | TestE2E_Rerank_NotImplemented |
| RERANK-003 | Cohere `/v2/rerank` 真正 happy path | 后续 dispatch 接通后补正式 E2E | [U] UNIMPL | 代码路径未实现，需先实现再补测 | P1 | `internal/upstream/protocol/rerank/cohere_v2_test.go`, `internal/e2e/`（待新增） | — |
| RERANK-004 | rerank response shape | 验证 index / relevance_score / return_documents 兼容 | [U] UNIMPL | 代码路径未实现，需先实现再补测 | P1 | `internal/upstream/protocol/rerank/cohere_v2_test.go` | — |

### 5.13 跨协议矩阵

这是网关的核心价值所在：不是只支持原生入口，而是要验证**一个入站协议调另一家上游**时，参数与响应仍然正确。

当前仓库已存在大量跨协议 E2E，建议把它们继续固化成矩阵真值表。

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| XPRO-001 | OpenAI inbound -> Anthropic upstream | 验证 system / tools / vision / JSON mode / stream | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/cross_protocol_e2e_test.go` | TestE2E_OpenAIInboundToAnthropicUpstream |
| XPRO-002 | OpenAI inbound -> Gemini upstream | 同上 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/cross_protocol_e2e_test.go` | TestE2E_OpenAIInboundToGeminiUpstream |
| XPRO-003 | Anthropic inbound -> OpenAI-compatible upstream | 同上 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/cross_protocol_e2e_test.go` | TestE2E_AnthropicInboundToOpenAICompatUpstream |
| XPRO-004 | Anthropic inbound -> Gemini upstream | 同上 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/cross_protocol_e2e_test.go` | TestE2E_AnthropicInboundToGeminiUpstream |
| XPRO-005 | Gemini inbound -> OpenAI-compatible upstream | 同上 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/cross_protocol_e2e_test.go` | TestE2E_GeminiInboundToOpenAICompatUpstream |
| XPRO-006 | Gemini inbound -> Anthropic upstream | 同上 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/cross_protocol_e2e_test.go` | TestE2E_GeminiInboundToAnthropicUpstream |
| XPRO-007 | Responses inbound -> OpenAI / Anthropic / Gemini upstream | 验证 responses formatter 与 tool / vision / json / stream 语义 | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/responses_e2e_test.go` | TestE2E_ResponsesInboundToOpenAIUpstream; TestE2E_ResponsesInboundToAnthropicUpstream; TestE2E_ResponsesInboundToGeminiUpstream |
| XPRO-008 | 跨协议 error adaptation | 验证上游失败后错误体按入站协议回写 | [E] EVIDENCE | 现有三向跨协议 E2E 已覆盖当前承诺矩阵下的 error adaptation 基线；更细的 decode/auth 细分仍留给 `ERR-*` 深化 | P0 | `internal/e2e/cross_protocol_e2e_test.go`, `internal/response/protocol_error_test.go` | TestE2E_CrossProtocol_Error_OpenAIInboundToAnthropicUpstream; TestE2E_CrossProtocol_Error_AnthropicInboundToGeminiUpstream; TestE2E_CrossProtocol_Error_GeminiInboundToOpenAICompatUpstream |
| XPRO-009 | 跨协议 synthetic usage 注入 | 验证上游流式缺 usage 时网关补 usage 行为一致 | [G] GAP | 已有部分证据，仍缺关键断言或链路 | P1 | `internal/e2e/cross_protocol_e2e_test.go`, `internal/e2e/responses_e2e_test.go` | — |

### 5.14 错误码适配 / 协议错误体

依据代码：`internal/response/protocol_error.go`、`internal/response/error_normalize.go`

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| ERR-001 | OpenAI 入站下 decode/auth/upstream error | 验证 OpenAI error envelope 稳定 | [E] EVIDENCE | 已有入口级 contract + native E2E：decode/auth/upstream 三层证据齐备 | P0 | `internal/ingress/contracts_test.go`, `internal/e2e/native_auth_chain_e2e_test.go`, `internal/e2e/protocol_error_e2e_test.go`, `internal/response/protocol_error_test.go` | TestContracts_ErrorShapeUnified; TestE2E_OpenAINative_AuthChain_RejectsRevokedKey; TestE2E_OpenAIInbound_Upstream429_OpenAIEnvelopeAndRetryAfter |
| ERR-002 | Anthropic 入站下 decode/auth/upstream error | 验证 Anthropic error envelope 稳定 | [E] EVIDENCE | 已有入口级 contract + native E2E：decode/auth/upstream 三层证据齐备 | P0 | `internal/ingress/contracts_test.go`, `internal/e2e/native_auth_chain_e2e_test.go`, `internal/e2e/protocol_error_e2e_test.go`, `internal/response/protocol_error_test.go` | TestContracts_ErrorShapeUnified; TestE2E_AnthropicNative_AuthChain_RejectsRevokedKey; TestE2E_AnthropicInbound_Upstream429_AnthropicEnvelopeAndRetryAfter |
| ERR-003 | Gemini 入站下 decode/auth/upstream error | 验证 Gemini error envelope 稳定 | [E] EVIDENCE | 已有入口级 contract + native E2E：decode/auth/upstream 三层证据齐备 | P0 | `internal/ingress/contracts_test.go`, `internal/e2e/native_auth_chain_e2e_test.go`, `internal/e2e/protocol_error_e2e_test.go`, `internal/response/protocol_error_test.go` | TestContracts_ErrorShapeUnified; TestE2E_GeminiNative_AuthChain_RejectsRevokedKey; TestE2E_GeminiInbound_Upstream400_GeminiEnvelope |
| ERR-004 | `/v1/messages/count_tokens` error envelope | 验证不误落成 OpenAI flat error | [E] EVIDENCE | 已有 unit + E2E：已覆盖 count_tokens 专属 Anthropic error envelope | P1 | `internal/response/protocol_error_test.go`, `internal/e2e/protocol_error_e2e_test.go` | TestWriteProtocolError_CountTokens_UsesAnthropicEnvelope; TestE2E_AnthropicCountTokens_Upstream429_AnthropicEnvelopeAndRetryAfter |
| ERR-005 | `Retry-After` 透传 / 改写 | 验证 429 与网关自建限流都能稳定返回 retry 语义 | [G] GAP | 行为已实现，缺自动化覆盖 | P1 | `internal/e2e/rate_limit_e2e_test.go`, `internal/ingress/server_test.go` | — |
| ERR-006 | disclosure mode | 验证 anonymized / transparent / debug 三种模式不破坏协议形状 | [E] EVIDENCE | 已有自动化证据 | P1 | `internal/e2e/disclosure_error_e2e_test.go` | — |
| ERR-007 | bare-only model name 校验（跨入口） | 验证所有入口都会拒绝 `openai/gpt-4o` 这类 provider-prefixed model name，而只接受 bare model name | [G] GAP | 规则已存在，缺跨入口 HTTP 层矩阵 | P2 | `internal/model/model_name_validate_test.go`, `internal/routing/routing_test.go`, `internal/ingress/server.go` | — |

### 5.15 Usage / Billing / 事件口径

依据代码：`internal/response/usage_extractor.go`、`internal/upstream/sse_transport.go`、`internal/observe/contracts/*.json`

| ID | 用例 | 目标 | 状态 | 备注 | 优先级 | 测试文件路径 | 关键测试函数（P0必填） |
| --- | --- | --- | --- | --- | --- | --- | --- |
| USAGE-001 | OpenAI non-stream usage | 验证 prompt/completion/total tokens | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/upstream/protocol/chat/openai_test.go`, `internal/response/usage_extractor_test.go` | TestOpenAI_ParseResponse_PromptCacheDetails; TestExtractUsage_NonStreaming |
| USAGE-002 | OpenAI stream final usage | 验证 SSE final usage / include_usage | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/upstream/protocol/chat/openai_test.go`, `internal/response/usage_extractor_test.go`, `internal/e2e/streaming_e2e_test.go` | TestOpenAI_ParseSSEEvents_UsageOnlyTailFrame; TestExtractUsageFromSSELine |
| USAGE-003 | OpenAI audio / prediction tokens | 验证 `audio_tokens` / `accepted_prediction_tokens` / `rejected_prediction_tokens` | [G] GAP | 解析/单测已有，缺端到端证明 | P1 | `internal/response/usage_extractor_test.go`, `internal/upstream/protocol/chat/openai_test.go` | — |
| USAGE-004 | Anthropic cache / service tier | 验证 cache read/write 与 `service_tier` | [G] GAP | 解析/单测已有，缺端到端证明 | P1 | `internal/upstream/protocol/chat/anthropic_test.go`, `internal/response/usage_extractor_test.go` | — |
| USAGE-005 | Gemini `thoughtsTokenCount` / `cachedContentTokenCount` | 验证 usageMetadata 扩展字段 | [G] GAP | 解析/单测已有，缺端到端证明 | P1 | `internal/upstream/protocol/chat/gemini_test.go`, `internal/response/usage_extractor_test.go` | — |
| USAGE-006 | Responses native streaming usage event | 验证 native responses 流式 usage event 不丢 token extras | [E] EVIDENCE | 已有自动化证据 | P0 | `internal/e2e/responses_streaming_usage_e2e_test.go` | TestE2E_ResponsesNativeStreaming_EmitsUsageEventWithProviderTokens |

---

## 6. 参数支持核对边界与分工

这一节**不再手工重抄** `SupportedOpenAIParams` 列表。

原因：

- `SupportedOpenAIParams` / `UnsupportedOpenAIParams` / `ParamRenames` 的**声明 ↔ wire 一致性**，已经由 `internal/providercaps/consistency_test.go` 机械校验。
- 那个测试会构造 kitchen-sink request，跑 `convert.StandardToOpenAI` / `StandardToAnthropic` / `StandardToGemini`，并检查“声明支持的参数是否真的出现在 wire payload 中、声明不支持的参数是否真的不出现”。
- 因此本文档不应再维护第二份手工参数表，否则两边漂移时只会制造额外维护负担。

### 6.1 本文档负责什么

本文档专门负责下面 3 类“`consistency_test.go` 覆盖不到”的事实：

- **上游真实响应解析**
  - 如 OpenAI `audio_tokens` / `accepted_prediction_tokens`
  - Anthropic `service_tier` / cache token 字段
  - Gemini `thoughtsTokenCount` / `cachedContentTokenCount`
- **跨入口适配端到端断言**
  - OpenAI inbound -> Anthropic/Gemini upstream
  - Anthropic inbound -> OpenAI/Gemini upstream
  - Responses inbound -> native / compatible binding
- **协议错误体 / HTTP 合同断言**
  - 同一个错误在 OpenAI / Anthropic / Gemini / count_tokens 入口下是否返回正确 envelope
  - `X-Gateway-Responses-Mode` 退役策略
  - bare-only model name 校验等 ingress chokepoint 规则

### 6.1.1 `consistency_test.go` 的明确边界

`TestDeclaredParamsMatchConvertOutput` 仅校验“`providercaps` 声明 ↔ `convert.StandardToX` JSON body 顶层 key”的存在性一致：声明 `supported` 的参数（经 `ParamRenames` 映射、Gemini 允许嵌套到 `generationConfig`）必须出现在 wire；声明 `unsupported` 的参数不得出现在 top level。

它**不覆盖**：HTTP method / URL / query / auth header 装配（`internal/upstream/protocol/*` 责任）、SSE 事件解析与转换、error envelope 形状、response body 重塑、usage 提取、字段值正确性、跨协议适配语义。

因此，本文档 §5 与 `consistency_test.go` 在**验证层级上正交**：即使围绕同一参数族，也分别验证不同责任面。§5 负责 HTTP 合同、响应适配、错误体、SSE 与跨协议语义。

### 6.1.2 装配层（path/URL/query/auth header）的兜底缺口

§6.1.1 留下的"HTTP 装配层"目前**没有一份机械化的矩阵测试在保护**——这是与 `consistency_test.go` 同等价值的下一道防线：

| 维度 | `consistency_test.go` 的覆盖 | 现状的覆盖 |
|---|---|---|
| 参数声明 ↔ wire body 顶层 key | ✅ 矩阵机械校验 | — |
| HTTP method | ❌ | 散落在各 provider `*_test.go` 的 build-request 断言里，没有矩阵化 |
| URL path | ❌ | 同上（如 `TestAzure_BuildRequest_URLContainsDeploymentAndAPIVersion`、`TestDoubao_BuildRequest_URLIsArkV3`） |
| query string | ❌ | 同上（如 Azure `api-version`） |
| auth header（Bearer / `api-key` / `x-api-key` / JWT） | ❌ | 同上（如 `TestZhipu_BearerForNonDottedKey` / `TestZhipu_JWTForDottedKey`） |
| 跨 provider 一致性 | ❌ | **没有**——同一组 `(provider, api_type)` 的装配特征如果跟 publisher 下发的 binding 不一致，目前依赖人眼审查 |

**风险面**：`providercaps/consistency_test.go` 能保证"`stream` 参数会进入 body"，但**不能**保证"该请求被发到 `https://api.openai.com/v1/chat/completions` 而不是 `https://api.openai.com/v1/responses`"——任何 URL/auth/query 的回归都不会触发这个矩阵的失败。

**建议建立 `committedAssemblyMatrix` 测试**（与 `committedCompatibilityPairs` 平级）：

```go
// internal/upstream/protocol/assembly_matrix_test.go (建议新增)
//
// 对承诺矩阵里的每个 (provider, api_type) 组合，断言：
//   - URL path 等于官方文档锚点
//   - HTTP method = POST（或 Azure 例外的 deployment-scoped 形态）
//   - auth header 名 = 官方期望（Bearer / api-key / x-api-key / x-goog-api-key）
//   - query 关键参数（如 Azure api-version、Gemini alt=sse）按官方契约
//
// 数据来源：从 internal/providerprofile/profile.go 的 Profile 声明 + 各
// adapter 的 BuildRequest 实际输出双向校验。
```

落地后等价于"§0.2 承诺矩阵里的每个单元格，URL/auth/query 装配都跟官方文档锚点对齐"——补上 §6.1.1 留下的缺口，未来任何 path/auth 回归都会被这层矩阵截住。

优先级：建议 P0（当前承诺矩阵的 wire-level 兜底）。落地工作量约 200~300 行，需要先在 §3 列每个 provider 的 path/auth/query 官方锚点（多数已有，少数补 URL 即可）。

### 6.2 参数声明的代码证据指针

如果要核对“某 provider 声称支持哪些 OpenAI 风格参数”，以代码为准，优先看：

- `internal/providercaps/openai.go`
- `internal/providercaps/openai_compatible.go`
- `internal/providercaps/anthropic.go`
- `internal/providercaps/gemini.go`
- `internal/providercaps/consistency_test.go`
- `internal/providercaps/registry_test.go`

换句话说：

- **参数声明 ↔ wire 一致性**：由 `providercaps` 测试负责
- **真实 E2E 协议兼容 / 响应适配 / 错误适配**：由本文档及其后续测试补齐负责

---

## 7. 当前已识别的高优先级增强项（不阻塞当前证明口径）

基于代码与现有测试资产，本节列的是“下一轮协议深水区增强项”，不是“当前对外支持证明仍不成立”的阻塞项。

换句话说：§0.2 当前承诺支持矩阵已经可以作为证明口径；本节讨论的是如何把覆盖继续做深，而不是如何让最小支持声明成立。

### P0

- `Azure chat` 缺少端到端验证，只停留在 adapter 单测
- `Doubao chat / embeddings` 缺少端到端验证
- `/v1/rerank` 需要在文档与测试里明确写成“入口存在但未打通”
- `Responses native vs compatible` 需要持续锁定边界，防止误宣传
- `Gemini embeddings batch input` 当前为明确不支持，必须有稳定错误契约测试
- `error envelope` 必须按 OpenAI / Anthropic / Gemini / count_tokens 分协议验证

### P1

- OpenAI `logprobs` / `top_logprobs` / `logit_bias` / `seed` 等参数缺少显式验证
- OpenAI audio / prediction token usage 缺少 E2E
- Anthropic `metadata.user_id` 透传状态需要验真
- Gemini `safetySettings` / native tools / thinking budget 需要更强自动化
- 长尾 OpenAI-compatible 厂商不能只靠“共用 adapter”默认算支持
- `X-Gateway-Responses-Mode` strict=400 需要从 decoder 级测试升级到 HTTP 契约级测试

### P2

- bare-only model name 规则目前已有 model/unit 级证据，但缺跨入口 HTTP 层矩阵

---

## 8. 建议执行顺序（面向下一轮补测/加固）

### 8.1 可执行任务拆分（直接按批次开工）

本节把 §5 的 GAP 进一步收敛成可直接建任务、排 PR、分配负责人的执行清单。原则：

- 先做 `P0`，优先修“对外承诺可信度”和“入口协议稳定性”
- 每完成一项测试补齐，都要同步更新本文档对应条目的状态和“关键测试函数”列
- 若补完后仍不能升为 `[E]`，备注里必须明确“还缺哪一层断言”

#### Batch 0：先锁当前协议基线

| 批次 | 目标 | 推荐命令 | 完成定义 |
| --- | --- | --- | --- |
| B0 | 确保当前承诺矩阵无漂移 | `go test ./internal/e2e/... -run "TestE2E_(CompatibilityMatrix|EndpointContractMatrix)" -race -count=1` | 当前承诺矩阵全绿，后续补测不在漂移基线上继续叠问题 |

#### Batch 1：已闭环 P0 错误体 + 剩余 Responses 边界

| 批次 | 覆盖条目 | 建议测试文件 | 预期动作 |
| --- | --- | --- | --- |
| B1-ERR | `ERR-001 ~ ERR-004`；同时支撑 `OAI-CHAT-012` / `ANT-CHAT-011` / `GEM-CHAT-010` | `internal/response/protocol_error_test.go`, `internal/e2e/native_auth_chain_e2e_test.go`, `internal/e2e/protocol_error_e2e_test.go`, `internal/e2e/disclosure_error_e2e_test.go` | 已完成：入口级错误体契约已补齐，保留作回归索引；覆盖 decode/auth/upstream 三层与 count_tokens 特殊入口 |
| B1-RESP | `OAI-RESP-012` | `internal/ingress/decoder_responses_test.go`, 建议新增 `internal/e2e/responses_header_retirement_e2e_test.go` | 补 legacy header strict=400 的 HTTP 契约；`OAI-RESP-005/006` 已有 contract + E2E 证据 |

#### Batch 2：已收口的 P0 厂商链路（保留为证据索引）

| 批次 | 覆盖条目 | 建议测试文件 | 预期动作 |
| --- | --- | --- | --- |
| B2-AZ | `AZ-CHAT-001` / `AZ-CHAT-002` / `AZ-CHAT-003` | `internal/upstream/protocol/chat/azure_test.go`, `internal/e2e/chat_e2e_test.go` | 已完成：Azure chat 已具备 gateway→Azure 入口级 E2E；保留作回归索引 |
| B2-DB | `OAI-COMP-001` / `OAI-COMP-002` / `OAI-COMP-003` / `OAI-COMP-004` | `internal/upstream/protocol/chat/doubao_test.go`, `internal/upstream/protocol/embed/doubao_ark_test.go`, `internal/e2e/chat_e2e_test.go`, `internal/e2e/embeddings_e2e_test.go` | 已完成：Doubao chat / embeddings 已具备 URL 单测 + 入口级 E2E；保留作回归索引 |

#### Batch 3：剩余 P0 单点高价值缺口

| 批次 | 覆盖条目 | 建议测试文件 | 预期动作 |
| --- | --- | --- | --- |
| B3-OAI-STREAM | `OAI-CHAT-003` | `internal/e2e/streaming_e2e_test.go`, `internal/response/usage_extractor_test.go` | 已完成：`TestE2E_Stream_OpenAI_IncludeUsageChunk` 已闭环 `stream_options.include_usage`；保留作回归索引 |
| B3-GEM-EMB | `GEM-EMB-004` | `internal/upstream/protocol/embed/gemini_test.go`, `internal/e2e/embeddings_e2e_test.go` | 已完成：`TestE2E_Embeddings_Gemini_BatchRejected` 已证明 batch array 被明确拒绝而非 silent truncate；保留作回归索引 |

#### Batch 4：P1 参数 / usage 深水区

| 批次 | 覆盖条目 | 建议测试文件 | 预期动作 |
| --- | --- | --- | --- |
| B4-OAI | `OAI-CHAT-007 ~ 011`, `USAGE-003` | `internal/convert/openai_test.go`, `internal/upstream/protocol/chat/openai_test.go`, `internal/response/usage_extractor_test.go` | 补 OpenAI 深参数透传与 audio/prediction token extras 断言 |
| B4-ANT | `ANT-CHAT-008 ~ 010`, `USAGE-004` | `internal/upstream/protocol/chat/anthropic_test.go`, `internal/upstream/count_tokens_test.go`, `internal/convert/anthropic_test.go`, `internal/response/usage_extractor_test.go` | `ANT-CHAT-002`、`ANT-COUNT-002 ~ 003` 已闭环；剩余补 thinking/top_k、metadata.user_id、cache/service_tier |
| B4-GEM | `GEM-CHAT-004 ~ 006`, `GEM-CHAT-009`, `GEM-EMB-003/005`, `USAGE-005` | `internal/convert/gemini_test.go`, `internal/ingress/decoder_gemini_test.go`, `internal/upstream/protocol/chat/gemini_test.go`, `internal/response/usage_extractor_test.go` | 补 thinkingBudget / safetySettings / built-in tools / usageMetadata / embeddings error |
| B4-RESP-SEM | `OAI-RESP-004`, `OAI-RESP-009`, `OAI-RESP-010` | `internal/ingress/decoder_responses_test.go`, `internal/response/sse_transform_responses_test.go`, `internal/response/protocol_error_test.go` | 补 instructions->system、tool/result 语义、Responses 风格错误体 |

#### Batch 5：P1/P2 长尾和边界收口

| 批次 | 覆盖条目 | 建议测试文件 | 预期动作 |
| --- | --- | --- | --- |
| B5-LONGTAIL | `OAI-COMP-005` / `OAI-COMP-006` | 建议新增 `internal/e2e/openai_compatible_longtail_e2e_test.go`, `internal/response/error_normalize_test.go`, `internal/e2e/disclosure_error_e2e_test.go` | 每个长尾 OpenAI-compatible 厂商至少做 1 条最小链路，去掉“默认全支持”风险 |
| B5-XPRO | `XPRO-009` | `internal/e2e/cross_protocol_e2e_test.go`, `internal/e2e/responses_e2e_test.go` | 补 synthetic usage 注入在跨协议场景下的一致性断言 |
| B5-MODELNAME | `ERR-007` | `internal/model/model_name_validate_test.go`, `internal/routing/routing_test.go`, 建议新增 `internal/e2e/model_name_validation_e2e_test.go` | 补 bare-only model name 的跨入口 HTTP 层矩阵 |

### 8.2 建议 PR 切分

| PR | 负责范围 | 目标 |
| --- | --- | --- |
| PR-1 | `ERR-001 ~ ERR-004` + `OAI-CHAT-012` + `ANT-CHAT-011` + `GEM-CHAT-010` | 已完成：本 worktree 已补齐三大入口 + count_tokens 的错误体契约 |
| PR-2 | `OAI-RESP-012` | 收紧 retired header strict=400 的 HTTP 契约 |
| PR-3 | `ANT-CHAT-002` + `ANT-COUNT-002/003` | 已完成：本 worktree 已补齐 Anthropic beta / count_tokens 高层契约 |
| PR-4 | `OAI-CHAT-007 ~ 011` + `USAGE-003` | 收口 OpenAI 深参数和 usage extras |
| PR-5 | `GEM-CHAT-004 ~ 006` + `GEM-CHAT-009` + `USAGE-005` | 收口 Gemini 深参数与 usageMetadata |
| PR-6 | `ANT-CHAT-008 ~ 010` + `USAGE-004` | 收尾 Anthropic 深参数与 usage 真值 |

### 8.3 每个任务完成后要回填什么

每个任务完成后，至少同步回填 3 件事：

1. 把对应条目从 `[G] GAP` 改成 `[E] EVIDENCE`（若升级条件满足）
2. 把“关键测试函数（P0必填）”改成真实存在的函数名
3. 若仍保留 `[G]`，把备注改成精确缺口，而不是继续写泛化描述如“覆盖不完整”


### 8.4 P0 条目的官方来源 / 对比性质回填表

为落实 §3.7 的“官方真值源原则”，下面先把第一批最关键的 `P0` 条目做成可直接回填的 mapping。后续补测时，优先按这张表把 `官方来源` / `对比性质` 补回对应条目。

| 条目 | 官方来源 | 对比性质 | 回填说明 |
| --- | --- | --- | --- |
| `OAI-CHAT-003` | OpenAI Chat Completions API: `https://platform.openai.com/docs/api-reference/chat/create-chat-completion` | `official_contract` + `gateway_adaptation` | `include_usage` 参数与 usage chunk 形状属于官网契约；若网关在上游缺 usage 时做补偿，则补偿部分单独记为 `gateway_adaptation` |
| `OAI-CHAT-012` | OpenAI Chat Completions / OpenAI error shape: `https://platform.openai.com/docs/api-reference/chat/create-chat-completion` | `gateway_adaptation` | 官网定义入口与响应语义；“网关在 OpenAI 入站下如何统一 decode/auth/upstream error”为适配层验证 |
| `OAI-RESP-005` / `OAI-RESP-006` / `OAI-RESP-012` | OpenAI Responses API: `https://platform.openai.com/docs/api-reference/responses` | `official_contract` + `gateway_adaptation` | `previous_response_id/store/truncation` 是否存在属于官网契约；native/compatible/retired-header strict 行为属于网关策略 |
| `ANT-CHAT-002` / `ANT-CHAT-011` | Anthropic Messages API: `https://docs.anthropic.com/en/api/messages` | `official_contract` + `gateway_adaptation` | `anthropic-beta` header / error envelope 的官方字段先对官网，再验证网关入站回包与透传 |
| `ANT-COUNT-002` / `ERR-004` | Anthropic Count Message Tokens API: `https://docs.anthropic.com/en/api/messages-count-tokens` | `official_contract` + `gateway_adaptation` | count_tokens path / header / error shape 先对官网，再验证网关入口行为 |
| `GEM-CHAT-010` | Gemini GenerateContent / StreamGenerateContent: `https://ai.google.dev/api/generate-content` | `gateway_adaptation` | Gemini 原生错误体形状以官网为基准；“Gemini 入站是否返回 Gemini 风格错误而非 OpenAI flat error”是网关适配验证 |
| `GEM-EMB-004` | Gemini Embeddings / `models.embedContent`: `https://ai.google.dev/api/embeddings` | `official_contract` + `gateway_adaptation` | 官网先定义单条 embedding contract；“网关对 batch array 的 reject 行为”属于适配/限制策略，要明确不是官网承诺 |
| `ERR-001` | OpenAI Chat / OpenAI API reference | `gateway_adaptation` | 入口 decode/auth/upstream error 统一成 OpenAI envelope 是网关适配，不是上游官网直接提供 |
| `ERR-002` | Anthropic Messages API | `gateway_adaptation` | 同上 |
| `ERR-003` | Gemini GenerateContent API | `gateway_adaptation` | 同上 |
| `AZ-CHAT-001` / `AZ-CHAT-002` / `AZ-CHAT-003` | Azure OpenAI REST reference: `https://learn.microsoft.com/en-us/azure/cognitive-services/openai/reference` | `official_contract` + `gateway_adaptation` | deployment-scoped path / `api-version` / `api-key` 来自 Azure 官方；gateway->Azure 链路断言同时验证适配层 |
| `OAI-COMP-001` / `OAI-COMP-002` / `OAI-COMP-003` / `OAI-COMP-004` | Doubao / 火山方舟官方 API 文档：`https://api.volcengine.com/api-docs/view/overview?serviceCode=ark` | `official_contract` + `gateway_adaptation` | Ark V3 path / auth 来自官方文档；网关把 OpenAI inbound 转成 Doubao upstream 的行为属于适配层 |
| `USAGE-001` / `USAGE-002` | OpenAI Chat Completions API：`https://platform.openai.com/docs/api-reference/chat` | `official_contract` + `gateway_adaptation` | non-stream usage 字段名 / SSE final usage chunk 形状属于官网契约；网关 usage extractor 的提取行为属于适配层 |
| `USAGE-006` | OpenAI Responses API：`https://platform.openai.com/docs/api-reference/responses` | `official_contract` + `gateway_adaptation` | `response.completed` 事件 + usage 字段属于官网契约；网关 native streaming 提取到 UsageEvent 属于适配层 |
| `ERR-005` | OpenAI / Anthropic / Gemini 官方限流文档 + RFC 9110 §10.2.3 (`Retry-After`) | `official_contract` + `gateway_adaptation` | `Retry-After` header 与 body 的并存语义来自 HTTP 规范 + 各厂商错误体；网关把上游 429 透传 / 自建限流改写为统一 header + body 字段属于适配层 |
| `ERR-007` | 网关内部规则 PR-22Z（model 参数 bare-only） | `gateway_adaptation` | model 命名约束是网关侧强制规则，不是厂商官网契约；条目验证跨入口一致性 |
| `XPRO-001` ~ `XPRO-007` | OpenAI Chat / Responses / Anthropic Messages / Gemini GenerateContent 官方协议（各厂商对应文档） | `gateway_adaptation` | 跨协议矩阵的本质是"把官网 inbound 形状 + 官网 outbound 形状两端按官方契约对齐"，中间转换层完全由网关实现 → 整体记为 `gateway_adaptation` |
| `XPRO-008` | 各厂商官方错误体规范 | `gateway_adaptation` | 跨协议下"按入站协议回包"的转换行为是网关适配；官网定义两端 error envelope 形状 |

### 8.5 新增测试项时的落地动作模板

后续任何人新增或重写测试项，建议按下面顺序执行，避免“测试写了、文档没回填、来源没补齐”：

1. 在 §5 找到目标条目，确认它属于 `official_contract`、`gateway_adaptation`、还是两者混合
2. 在厂商官网找到对应 API 参数 / 响应 / 错误体文档
3. 先写或补自动化测试，再跑目标包测试
4. 回填本文档：
   - `官方来源`
   - `对比性质`
   - `状态`
   - `关键测试函数（P0必填）`
5. 若仍不能升为 `[E]`，在备注里写“具体缺失层级”，例如：
   - “仅有 unit test，缺 HTTP 契约”
   - “已有 E2E，但缺 error envelope 断言”
   - “已有 parser test，缺 streaming tail frame 断言”

### 8.6 当前最短落地路径（给执行人）

如果目标是“在当前已可证明基线之上，继续最短路径提升剩余边界可信度”，建议直接按下面顺序做：

1. `OAI-RESP-012`
2. `OAI-RESP-004`
3. `OAI-CHAT-007 ~ 011` + `USAGE-003`
4. `ANT-CHAT-008 ~ 010` + `USAGE-004`
5. `GEM-CHAT-004 ~ 006` + `GEM-CHAT-009` + `USAGE-005`
6. `XPRO-009` + `ERR-005` + `ERR-007`

这一轮做完后：

- Responses retired header 与 `instructions` 语义边界会更清楚
- OpenAI / Anthropic / Gemini 的深参数与 usage 真值会从“已有实现”提升到“可证明”
- 跨协议 synthetic usage、`Retry-After`、bare-only model name 的系统边界会更稳

### 8.7 `P0` 条目逐行回填总表（给执行 / review / 回填用）

> 用法：这张表不是替代 §5，而是把“当前所有需要重点盯住的 `P0` 条目”压成一张 review/checklist 表。实现或 review 时，可直接按本表核对：这条是官方契约、网关适配、还是未支持收口；当前状态是什么；下一步动作是什么。

| 条目 | 当前状态 | 官方来源 | 对比性质 | 下一步动作 |
| --- | --- | --- | --- | --- |
| `OAI-CHAT-001` | `[E]` | OpenAI Chat API | `official_contract` + `gateway_adaptation` | 保持；后续只在 OpenAI 官方契约变化时回归 |
| `OAI-CHAT-002` | `[E]` | OpenAI Chat API | `gateway_adaptation` | 保持；关注 `max_tokens` / `max_completion_tokens` 官方变更 |
| `OAI-CHAT-003` | `[E]` | OpenAI Chat API | `official_contract` + `gateway_adaptation` | 保持；已具备 `include_usage` 流式 E2E 与 usage chunk 断言 |
| `OAI-CHAT-004` | `[E]` | OpenAI Chat API | `official_contract` + `gateway_adaptation` | 保持 |
| `OAI-CHAT-005` | `[E]` | OpenAI Chat API | `official_contract` + `gateway_adaptation` | 保持 |
| `OAI-CHAT-006` | `[E]` | OpenAI Chat API | `official_contract` + `gateway_adaptation` | 保持 |
| `OAI-CHAT-012` | `[E]` | OpenAI Chat API | `gateway_adaptation` | 保持；已具备 contract + auth-chain E2E + upstream 429 E2E |
| `OAI-RESP-001` | `[E]` | OpenAI Responses API | `gateway_adaptation` | 保持 |
| `OAI-RESP-002` | `[E]` | OpenAI Responses API | `official_contract` + `gateway_adaptation` | 保持 |
| `OAI-RESP-003` | `[E]` | OpenAI Responses API | `official_contract` | 保持 |
| `OAI-RESP-005` | `[E]` | OpenAI Responses API | `official_contract` + `gateway_adaptation` | 保持；native binding stateful 字段已具备 contract + E2E 证据 |
| `OAI-RESP-006` | `[E]` | OpenAI Responses API | `gateway_adaptation` | 保持；compatible binding tolerant/strict 已有 contract + E2E 证据 |
| `OAI-RESP-007` | `[E]` | OpenAI Responses API | `official_contract` + `gateway_adaptation` | 保持 |
| `OAI-RESP-008` | `[E]` | OpenAI Responses API | `official_contract` + `gateway_adaptation` | 保持 |
| `OAI-EMB-001` | `[E]` | OpenAI Embeddings API | `official_contract` + `gateway_adaptation` | 保持 |
| `ANT-CHAT-001` | `[E]` | Anthropic Messages API | `official_contract` + `gateway_adaptation` | 保持 |
| `ANT-CHAT-002` | `[E]` | Anthropic Messages API | `official_contract` + `gateway_adaptation` | 保持；chat + count_tokens 已具备 beta header unit + E2E 证据 |
| `ANT-CHAT-003` | `[E]` | Anthropic Messages API | `gateway_adaptation` | 保持 |
| `ANT-CHAT-004` | `[E]` | Anthropic Messages API | `official_contract` + `gateway_adaptation` | 保持 |
| `ANT-CHAT-005` | `[E]` | Anthropic Messages API | `official_contract` + `gateway_adaptation` | 保持 |
| `ANT-CHAT-006` | `[E]` | Anthropic Messages API | `official_contract` + `gateway_adaptation` | 保持 |
| `ANT-CHAT-007` | `[E]` | Anthropic Messages API | `official_contract` + `gateway_adaptation` | 保持 |
| `ANT-CHAT-011` | `[E]` | Anthropic Messages API | `gateway_adaptation` | 保持；已具备 contract + auth-chain E2E + upstream 429 E2E |
| `ANT-COUNT-001` | `[E]` | Anthropic Count Tokens API | `official_contract` + `gateway_adaptation` | 保持 |
| `ANT-BATCH-001` | `[U]` | Anthropic Message Batches API | `unsupported` | 维持“不支持”收口，禁止误宣传 |
| `GEM-CHAT-001` | `[E]` | Gemini GenerateContent API | `official_contract` + `gateway_adaptation` | 保持 |
| `GEM-CHAT-002` | `[E]` | Gemini StreamGenerateContent API | `official_contract` + `gateway_adaptation` | 保持 |
| `GEM-CHAT-003` | `[E]` | Gemini GenerateContent API | `official_contract` + `gateway_adaptation` | 保持 |
| `GEM-CHAT-007` | `[E]` | Gemini GenerateContent API | `official_contract` + `gateway_adaptation` | 保持 |
| `GEM-CHAT-008` | `[E]` | Gemini GenerateContent API | `official_contract` + `gateway_adaptation` | 保持 |
| `GEM-CHAT-010` | `[E]` | Gemini GenerateContent API | `gateway_adaptation` | 保持；已具备 contract + auth-chain E2E + upstream 400 E2E |
| `GEM-EMB-001` | `[E]` | Gemini Embeddings API | `official_contract` + `gateway_adaptation` | 保持 |
| `GEM-EMB-002` | `[E]` | Gemini Embeddings API | `official_contract` + `gateway_adaptation` | 保持 |
| `GEM-EMB-004` | `[E]` | Gemini Embeddings API | `gateway_adaptation` | 保持；batch reject 已具备单测 + 入口级 E2E 证据 |
| `GLM-CHAT-001` ~ `GLM-CHAT-006` | `[E]` | 智谱 / GLM 官方文档 | `official_contract` + `gateway_adaptation` | 保持 |
| `GLM-EMB-001` | `[E]` | 智谱 / GLM 官方文档 | `official_contract` + `gateway_adaptation` | 保持 |
| `AZ-CHAT-001` / `AZ-CHAT-002` / `AZ-CHAT-003` | `[E]` | Azure OpenAI REST reference | `official_contract` + `gateway_adaptation` | 保持；已具备 gateway→Azure chat E2E |
| `AZ-EMB-001` / `AZ-EMB-002` | `[E]` | Azure OpenAI REST reference | `official_contract` + `gateway_adaptation` | 保持 |
| `OAI-COMP-001` / `OAI-COMP-002` / `OAI-COMP-003` / `OAI-COMP-004` | `[E]` | Doubao / 方舟官方文档 | `official_contract` + `gateway_adaptation` | 保持；Ark V3 chat / embeddings 已具备 URL 单测 + 端到端 E2E |
| `RERANK-001` / `RERANK-002` | `[E]` | Cohere Rerank API / gateway 当前行为 | `unsupported` | 保持“501 未打通”收口 |
| `XPRO-001` ~ `XPRO-008` | `[E]` | OpenAI / Anthropic / Gemini 官方协议组合 | `gateway_adaptation` | 保持；跨协议矩阵是当前核心证据 |
| `ERR-001` / `ERR-002` / `ERR-003` | `[E]` | OpenAI / Anthropic / Gemini 官方协议 | `gateway_adaptation` | 保持；decode/auth/upstream 三层证据已齐备 |
| `USAGE-001` / `USAGE-002` / `USAGE-006` | `[E]` | OpenAI / Responses 官方协议 | `official_contract` + `gateway_adaptation` | 保持 |

### 8.8 系统级回归任务拆分（fallback / circuit breaker / rate limit）

> 这一组不直接改变 §5 的协议支持矩阵，但它们是生产上线前必须并跑的功能回归。这里把它们也整理成与协议清单同风格的执行表，避免上线前遗漏。

#### 8.8.1 回归目标

| 能力 | 目标 | 主要入口 / 责任层 |
| --- | --- | --- |
| `fallback` | 验证 key/provider/model/degrade 的切换行为与默认拒绝策略 | `internal/e2e/fallback_e2e_test.go`, routing / dispatch / response |
| `circuit breaker` | 验证 CB 打开、跳过故障域、恢复与 half-open probe | `internal/e2e/circuit_breaker_e2e_test.go`, `internal/dispatch/dispatch_cb_skip_test.go`, runtime |
| `rate limit / cooling / Retry-After` | 验证 admission reject、429 语义、provider budget fallback、同请求/跨请求 cooling | `internal/e2e/rate_limit_e2e_test.go`, dispatch, response |

#### 8.8.2 批次拆分

| 批次 | 覆盖范围 | 建议测试文件 | 预期动作 |
| --- | --- | --- | --- |
| SYS-1-FB | key/provider/model fallback + degrade | `internal/e2e/fallback_e2e_test.go` | 维持现有覆盖，并补“流式中途断流禁止 fallback / 非流式中途失败允许 fallback”显式 E2E |
| SYS-2-CB | CB 打开 / skip / recovery | `internal/e2e/circuit_breaker_e2e_test.go`, `internal/dispatch/dispatch_cb_skip_test.go`, 建议新增 `internal/e2e/circuit_breaker_http_e2e_test.go` | 把 runtime/dispatch 级测试提升成入口级 HTTP E2E 闭环 |
| SYS-3-RL | RPM/TPM/Provider budget/Retry-After/cooling | `internal/e2e/rate_limit_e2e_test.go`, `internal/dispatch/executor_test.go`, `internal/response/protocol_error_test.go` | 补同请求 429 cooling skip；补跨请求 cooling；补 `Retry-After` header/body 一致性 |

#### 8.8.3 每类至少要有的断言

| 能力 | 至少要断言 |
| --- | --- |
| `fallback` | 主路径失败是否真的切到下一候选；default-deny 是否生效；显式允许时是否才允许 model fallback；fallback 成功后的 `X-Provider` / `X-Model-ID` 是否反映真实成交上游 |
| `circuit breaker` | 单 key 故障是否隔离；CB 打开后是否直接 skip 坏 plan；错误是否稳定呈现 `provider_circuit_open`；`openDuration` 后是否进入 half-open 并能恢复 |
| `rate limit` | RPM/TPM 是否返回 `429`；`Retry-After` header 与 body 是否一致；admission reject 是否未打上游；provider budget/limit 命中后是否 fallback；429 cooling 是否阻止同 key 重试 |

#### 8.8.4 建议命令（上线前并跑）

```bash
# fallback / rate limit / circuit breaker 现有回归
go test ./internal/e2e/... -run 'Test(E2E_(Fallback|DegradeTarget|UserRPMExceeded|UserTPMExceeded|ProviderBudgetExceeded)|CB_)' -race -count=1

# 调度层关键保护（CB skip / 429 cooling）
go test ./internal/dispatch/... -run 'CB|429Cooling|provider_circuit_open' -race -count=1

# 错误归一与 Retry-After 语义
go test ./internal/response/... -run '429|Retry-After|rate_limit' -race -count=1
```

### 8.9 sdk-compat 黑盒回归观察与归因（2026-05-24）

本节记录 2026-05-24 基于 `tokenplatform-sdk-compat` 对本地 `publisher -> gateway -> mockllm` 链路做黑盒回归后的最新判断。规则如下：

- 先分清是 `gateway bug`、`publisher/拓扑数据问题`、`mockllm fixture 缺口` 还是 `测试环境问题`
- 只有能被直连上游、代码路径、publisher 下发数据三者交叉证实的问题，才升级为网关缺陷
- 所有“看起来失败”的用例都必须给出归因，不能只登记现象

#### 8.9.1 已确认闭环的问题

##### A. 平台并发门 `429 concurrency_exceeded` 污染簇：已确认是 gateway P0 bug，修复已在 2026-05-24 落地

- 现象：
  - 2026-05-23 大量 SDK 用例被统一打成 `429 concurrency_exceeded`，甚至覆盖了本该出现的 `401 invalid_api_key`、`422 capability_not_supported`、`501 rerank_dispatch_unwired`
- 根因：
  - `PlatformLimiter` 通过 `cmd/gateway/wire_auth.go:91` 创建的 `engine.NewLocalConcurrencyLimiter()`（**节点本地**）做 acquire，把 `Scope="platform"` 的 lease 塞进 `rc.ConcurrencyLeases`
  - 但 `Dispatcher.ReleaseConcurrency` 当时只能通过 `d.ccLimiter` 释放，而 `d.ccLimiter` 是 `cmd/gateway/wire_auth.go:41` 创建的 **Redis** `LeaseConcurrencyLimiter`
  - 两个 limiter 是不同实例 → Redis 收到了一份不存在的 key 的 phantom DECR，而本地内存 counter 永不递减，每次请求 +1
  - 打满 `PlatformCC` 阈值后所有请求 429 直到进程重启
- 修复落点（2026-05-24 已落地）：
  - `internal/dispatch/dispatch.go`：Dispatcher 增加 `platformCCLimiter` 字段 + `SetPlatformCCLimiter(...)` 方法；`ReleaseConcurrency` 按 `lease.Scope == "platform"` 路由到正确 limiter
  - `cmd/gateway/wire_auth.go`：`authState` 暴露 `platformCCLimiter`
  - `cmd/gateway/wire_dispatch.go`：构造 dispatcher 后调用 `d.SetPlatformCCLimiter(as.platformCCLimiter)`
- 回归测试（已合并）：
  - `internal/dispatch/dispatch_platform_release_test.go`
    - `TestReleaseConcurrency_PlatformLeaseGoesToPlatformLimiter`
    - `TestReleaseConcurrency_MixedScopes_RoutedSeparately`
    - `TestReleaseConcurrency_AcquireReleaseLoop_NoLeakOver100Iterations`（核心 — 100 次循环 counter 必须回到 0）
    - `TestReleaseConcurrency_PlatformLeaseWithoutLimiterFallsThroughGracefully`（向后兼容）
- 2026-05-24 当晚黑盒复跑：
  - 命令：
    - `tests/models/test_basic.py`
    - `tests/models/test_auth.py`
    - `tests/models/test_filtering.py`
    - `tests/rerank/test_not_implemented.py`
  - 结果：`5 passed, 1 skipped`
  - 说明：此前被 `429 concurrency_exceeded` 污染的 `/v1/models`、鉴权、`/v1/rerank=501` 这些链路，在黑盒上已经恢复正常，不再被平台并发 lease 泄漏覆盖

##### B. OpenAI `stream_options.include_usage=true` 的 usage-only 终帧丢失 `choices: []`：已确认是 gateway 协议格式 bug

- 现象：
  - `tests/openai/test_chat.py`、`tests/openai/test_streaming_tools.py` 在读取最终 usage chunk 时，OpenAI SDK 报 `TypeError: 'NoneType' object is not subscriptable`
- 直连对比：
  - 2026-05-24 直打 `mockllm`：
    - `POST http://127.0.0.1:18080/openai/v1/chat/completions`
    - usage-only chunk 原始输出是 `choices: []`
  - 同样请求经 gateway：
    - usage-only chunk 只剩 `usage`，`choices` 字段被省略
- 代码根因：
  - `internal/upstream/protocol/chat/openai.go` 已正确把上游 `choices: []` usage-only frame 解析成带 `Usage` 的 `StandardStreamEvent`
  - 但 `internal/response/formatter_openai.go` 在重新组装 OpenAI SSE 时，只在存在 `delta/finish_reason/role` 时才写入 `choices`
  - 同时 `choices` 使用 `omitempty`，导致 usage-only chunk 最终被 marshal 成“有 usage、无 choices 字段”
- 修复策略：
  - 对 usage-only chunk 强制输出显式空数组 `choices: []`
  - 同时把测试从“只校验长度为 0”加强为“字段必须存在且为数组”
- 当前 worktree 已落地：
  - 代码：`internal/response/formatter_openai.go`
  - 单测：`internal/response/formatter_test.go` -> `TestOpenAIFormatter_FormatEvent_UsageOnlyChunkKeepsEmptyChoices`
  - E2E 断言加强：`internal/e2e/streaming_e2e_test.go` -> `TestE2E_Stream_OpenAI_IncludeUsageChunk`
- 备注：
  - 2026-05-24 本地 `go test` 复跑仍受 S3 新依赖模块拉取环境影响，见 §8.9.4-E；但根因、修复点与断言补强已明确，不再属于“待归因”
- 代码复核补充（2026-05-24）：
  - 这条判断和代码完全一致：
    - parser 侧 `internal/upstream/protocol/chat/openai.go` 在 `len(p.Choices)==0` 时会正确生成一个仅带 `Usage` 的 `StandardStreamEvent`
    - formatter 侧 `internal/response/formatter_openai.go` 现在也已对 usage-only chunk 显式写回 `choices: []`
  - 现有 E2E 过去之所以漏检，是因为只校验 `len(choices)==0`；字段缺失时 `len(nil)==0` 也会过
  - 当前 `internal/e2e/streaming_e2e_test.go` 已把断言强化成“字段必须存在且必须是数组”，方向正确
- 2026-05-24 当晚复跑补充：
  - 重新抓取 `POST http://127.0.0.1:18084/v1/chat/completions` 的 SSE，gateway usage-only chunk 仍是：
    - `{"id":"mock-chat-stream-1","object":"chat.completion.chunk","model":"gpt-5","usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`
  - 同时直打 `POST http://127.0.0.1:18080/openai/v1/chat/completions`，mockllm usage-only chunk 仍是：
    - `{"id":"mock-chat-stream-1","object":"chat.completion.chunk","created":1700000000,"model":"gpt-5","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`
  - 这说明“黑盒现象仍未消失”，但和当前 source code 已修复并不矛盾；更准确的判断是：
    - **当前运行中的 `18084` gateway 进程还没有带上这次 formatter 修复**
    - 本地 `ps -ef` 显示在跑的是 `/tmp/gateway-compat-bin`，而不是用当前 worktree 重新编出的新 binary
  - 因此这条问题现在应拆成两件事看：
    - **代码层**：已修
    - **本地运行实例层**：尚未用新 binary 重启验证通过

#### 8.9.2 已确认不是 gateway 代码 bug 的问题

##### C. OpenAI Chat JSON mode `422 capability_not_supported`：当前首先是 publisher 下发拓扑能力缺口，不是 gateway formatter/adapter bug

- 现象：
  - `tests/openai/test_json_mode.py` 全量失败，gateway 返回：
    - `422 capability_not_supported`
    - `metadata.missing_capability='json_mode'`
    - `metadata.provider_id='openai'`
- 交叉证据：
  - 2026-05-24 直打 `mockllm` 同样请求：
    - `POST http://127.0.0.1:18080/openai/v1/chat/completions`
    - 带 `response_format={"type":"json_object"}` 可返回 `200`，且内容是 `{"ok":true}`
  - 2026-05-24 检查 gateway 当前 Redis 拓扑快照：
    - `gw:model_catalog` 中 `gpt-5.2` 的 `capabilities` 只有 `["chat","vision","tools"]`
    - `gw:routes` 中 `gpt-5.2` 路由也未声明 `json_mode`
- 结论：
  - gateway 的 capability filter 在按 publisher 下发的数据正确工作
  - 当前失败首先说明“publisher/seed/拓扑配置没有把 `json_mode` 声明给该模型”，而不是 gateway 不能转发 `response_format`
- 后续动作：
  - 由 publisher/seed 补齐 `json_mode` 能力声明后，再复测 OpenAI / long-tail OpenAI-compatible JSON mode
  - 在 publisher 数据修正之前，这批失败不能当作 gateway 对外协议不兼容的最终证据
- 代码复核补充（2026-05-24）：
  - 这个归因与当前实现吻合：
    - `internal/routing/policy_filter.go` 会把 `response_format.type=json_object/json_schema` 推断为 `json_mode`
    - route 不满足时会落成 `missing_capability`
    - `/v1/models` 对外暴露的 capabilities 又直接来自 catalog/route 数据
  - 所以只要 publisher 下发的 `capabilities` 没有 `json_mode`，gateway 先返回 `422 capability_not_supported` 就是符合设计的
  - 这说明当前重点不在 gateway converter，而在 publisher capability 数据面

##### D. Anthropic streaming `IndexError`：source 已补，当前黑盒失败指向运行中的 mockllm 旧实例

- 现象：
  - `tests/anthropic/test_chat.py`、`tests/anthropic/test_streaming_tools.py`、`tests/anthropic/test_json_mode.py` 的 streaming 分支大量报：
    - `IndexError: list index out of range`
- 直连证据：
  - 2026-05-24 直打 `POST http://127.0.0.1:18080/anthropic/v1/messages`
  - mockllm 当前事件序列是：
    - `message_start`
    - `content_block_delta`
    - `message_delta`
  - 缺少 Anthropic SDK 期望的 `content_block_start`
- 结论：
  - 这会直接触发官方 Anthropic SDK 在累计 content block 时下标越界
  - 问题先发生在 mockllm fixture，不构成 gateway streaming 适配失败的直接证据
- 后续动作：
  - 先用当前 source 重新构建并重启 `18080` mockllm，再复测 Anthropic 与 Responses 相关流式用例
- 代码复核补充（2026-05-24）：
  - 当前 `cmd/mockllm/main.go` 已经不是上述旧行为：
    - `writeAnthropicStream(...)` 已经会发：
      - `message_start`
      - `content_block_start(text)`
      - `content_block_delta`
      - `content_block_stop`
      - `message_delta`
      - `message_stop`
  - 但 2026-05-24 当晚直打 `POST http://127.0.0.1:18080/anthropic/v1/messages`，实际仍只看到：
    - `message_start`
    - `content_block_delta`
    - `message_delta`
  - 这说明当前 `18080` 上运行的 mockllm 进程同样是**旧 binary**，还没吃到 `cmd/mockllm/main.go` 的最新修复
  - 所以这条问题的更准确结论是：
    - **source code 层**：Anthropic 普通文本 stream fixture 已补 `content_block_start`
    - **本地运行实例层**：18080 端口上的 mockllm 仍是旧版本，导致 Anthropic SDK 继续 `IndexError`

##### E. OpenAI / Anthropic tools 与 Responses tools 失败：mockllm 缺稳定的自主 tool-selection 语义

- 现象：
  - `tests/openai/test_tools.py` / `tests/openai/test_streaming_tools.py`
  - `tests/anthropic/test_tools.py` / `tests/anthropic/test_streaming_tools.py`
  - `tests/responses/test_tools.py`
  - 都在期望 `tool_calls` / `tool_use` / `response.function_call_arguments.delta` 时失败
- 直连证据（2026-05-24）：
  - mockllm 已经具备一部分工具语义：
    - OpenAI non-stream 可返回 `tool_calls`
    - OpenAI stream 可合成 `tool_call_delta`
    - Anthropic stream 工具分支可返回 `content_block_start(tool_use)` + `input_json_delta`
  - 但当前 fixture 偏"被 `tool_choice` 强制时才产出 tool wire"
  - 黑盒兼容测试里大量"只给 tools、不强制 tool_choice、期望模型自主选择工具"的场景，mockllm 默认回普通文本
- 结论：
  - 准确表述是"mockllm 缺稳定的自主 tool-selection 语义与完整工具回合闭环"
  - 不是"完全没有 tool-call 语义"——之前正文这样写不准确
  - 这批失败不能直接归为 gateway bug，需要先补 mockllm fixture 再复测
- 后续动作：
  - 补 mockllm 自主 tool selection 触发条件（如 prompt 中包含特定关键词时自动产出 tool_calls）
  - 补完整工具回合闭环 fixture（tool_use → tool_result → final response）
  - 再复测 gateway tools 语义
- 2026-05-24 当晚复跑补充：
  - `tests/responses/test_tools.py` 仍失败，gateway `/v1/responses` non-stream 返回的 `output` 只有普通 message：
    - `{"type":"message","content":[{"type":"output_text","text":"hello from mockllm"}]}`
  - 对照当前仓内证据：
    - `internal/e2e/responses_e2e_test.go` 已覆盖 OpenAI upstream tool stream -> `response.function_call_arguments.delta`
    - `internal/e2e/responses_e2e_test.go` 也已覆盖 Anthropic upstream tool stream -> `response.function_call_arguments.delta`
  - 因此这批黑盒失败目前更像：
    - 运行中的 mockllm 没有稳定产出“Responses 期望的 function-call 闭环”
    - 而不是 gateway 的 Responses formatter / transformer 已被黑盒证伪

##### F. Anthropic inbound cross-protocol `stop_reason=max_tokens`：高概率是 mockllm 对 OpenAI `max_completion_tokens` 的桩语义造成

- 现象：
  - `tests/cross_protocol/test_anthropic_in_upstream.py` 里，多数 non-stream happy path 断言期望 `stop_reason=end_turn`，实际得到 `max_tokens`
- 旁证：
  - 2026-05-24 直打 mockllm 的 OpenAI 接口：
    - 当请求走 `max_tokens` 时，`finish_reason=stop`
    - 当请求走 `max_completion_tokens` 时，`finish_reason=length`
- 判断：
  - Anthropic inbound -> OpenAI upstream 的转换路径会落到 OpenAI token 上限语义
  - 现阶段更像 mockllm 对 `max_completion_tokens` 的固定桩行为，而不是 gateway stop_reason 映射逻辑本身错误
- 结论：
  - 先记为“高概率 fixture 语义问题，待真实上游或增强 mockllm 后复核”
- 代码复核补充（2026-05-24）：
  - 该推断有代码支撑：
    - `internal/convert/openai.go` 会把内部统一的 `MaxTokens` 改写成 OpenAI wire 的 `max_completion_tokens`
    - Anthropic -> OpenAI 的跨协议链路会经过这一层
  - 因此，当前观察到的 `stop_reason=max_tokens/finish_reason=length`，确实更像是 mockllm 对 `max_completion_tokens` 的固定桩行为，而不是 gateway stop-reason mapper 已被证伪
  - 2026-05-24 当晚补充直连：
    - 直打 `POST http://127.0.0.1:18080/openai/v1/chat/completions` 并传 `max_tokens=20`，mockllm 直接返回 `finish_reason="length"`
    - 这意味着即使不经过 gateway，这个本地夹具本身也把“有限 token 上限”固定映射成 `length`
  - 所以：
    - OpenAI native `finish_reason=length`
    - Anthropic inbound cross-protocol `stop_reason=max_tokens`
    - 目前都更像夹具语义，而不是本轮新引入的 gateway 回归

#### 8.9.3 当前仍需补齐的数据/环境差距

##### G. Publisher 下发的模型能力还不够支撑完整黑盒兼容回归

- 当前确认缺口：
  - OpenAI / Anthropic 主模型当前 capability 只声明了 `chat` / `vision` / `tools`
  - 未声明 `json_mode`
- 影响：
  - 这会让 gateway 在 routing/capability filter 阶段就拒绝请求，导致黑盒回归无法进入真正的 upstream request/response 适配层
- 需要补齐：
  - publisher 侧 provider/model capability 模型
  - 本地 seed / publisher 接口写入路径
  - 回归基线里对 `gw:model_catalog` / `gw:routes` 的前置核对步骤
- 代码复核补充（2026-05-24）：
  - 这个问题是系统级关键短板，因为 gateway 当前就是数据驱动决策：
    - planner / filter 按 route capability 做候选过滤
    - ingress `/v1/models` 也把这些能力直接暴露给外部
  - 所以 publisher capability 不完整，不只是“测试跑不过”，还会直接影响外部客户看到的支持面与真实可路由行为
  - 建议把“publisher capability 前置校验”纳入每次黑盒兼容回归的第一步
- 2026-05-24 后续补充：
  - 当前 `/mnt/d/github/tokenplatform-sdk-compat` 主目录里的 `setup/seed_config.yaml` 仍未把 `json_mode` 写入主模型 capabilities
  - 因此即使 gateway converter / upstream adapter 具备 JSON mode 处理能力，黑盒回归仍会先被 capability filter 拒绝
  - 结论：补 `json_mode` 不是可选优化，而是把“协议承诺矩阵”变成“黑盒可验证矩阵”的前置数据修复

##### H. MockLLM 还不是“协议级真值夹具”，只能覆盖基础 happy path

- 当前已确认缺口：
  - OpenAI 工具场景缺稳定的自主 tool selection 语义
  - 当前运行中的旧 mockllm 普通文本 stream 缺 `content_block_start`；source 已补，需重启验证
  - Responses 侧仍缺更完整的 function-call streaming 真值夹具
  - 部分 JSON / finish_reason 行为仍是固定桩，不足以代表真实上游
- 影响：
  - 会把大量“fixture 不足”伪装成“gateway 兼容失败”
- 需要补齐：
  - OpenAI tool_calls non-stream / stream
  - Anthropic text/tool_use 完整事件序列
  - Responses tool stream 事件序列
  - JSON mode / structured outputs 的更真实模板
- 代码复核补充（2026-05-24）：
  - 这里也需要修正文档措辞：
    - 不是“mockllm 什么都没有”
    - 而是“mockllm 已有部分协议形状，但距离协议级真值夹具还有差距”
  - 尤其要注意：
    - OpenAI/Anthropic tool wire 的部分能力已经存在
    - gateway 自己对 Responses tool stream 的变换，本地单测/E2E 证据也已经比较完整
  - 所以后续补 fixture 时，重点应放在“行为真实性”和“回合闭环”，不是从零开始补字段

##### I. 本地代码验证环境仍有依赖引导差距

- 现象：
  - 2026-05-24 在本地针对新补测试执行 `go test` 时，暴露 `internal/observe/raw_body_store_s3.go` 的 S3 依赖未完成模块引导
- 当前处理：
  - 已把 `github.com/aws/aws-sdk-go-v2/service/s3` 及相关 `go.sum` 条目补入当前 worktree
- 剩余问题：
  - 当前环境仍在拉取/准备该依赖，导致本轮 `go test` 验证没有在本次会话内完整收敛
- 结论：
  - 这是本地验证环境问题，不影响前述黑盒归因结论；但会影响“修复后立即用仓库单测闭环”的速度
- 代码复核补充（2026-05-24）：
  - 该问题与协议兼容本身无关，但会影响评审节奏：
    - `internal/observe/raw_body_store_s3.go` 已经直接依赖 AWS S3 SDK
    - 当前 `go.mod` 也已显式加入 `github.com/aws/aws-sdk-go-v2/service/s3`
  - 因此这里应定义为“依赖引导/本地模块缓存问题”，不是“本次协议修复失败”
  - 评审时要把“代码问题”和“环境问题”分开，避免因为本地 `go test` 卡依赖而误判协议改动本身不成立
- 2026-05-24 当晚复跑补充：
  - 除了 `go test` / `go build` 受 S3 模块拉取影响，本地运行拓扑本身也存在“**进程版本滞后**”问题：
    - `18084` 上的 gateway 仍是旧 `/tmp/gateway-compat-bin`
    - `18080` 上的 mockllm 也仍是旧进程，和当前 `cmd/mockllm/main.go` 不一致
  - 另外，尝试通过 `tokenplatform-sdk-compat/setup/seed_redis.py` 重新走一次 `publisher -> outbox -> Redis -> gateway` 拓扑刷新时，2026-05-24 在 `PUT /admin/api/v1/providers/{provider}` 阶段发生 publisher HTTP timeout，说明这轮黑盒回归使用的是**现有已加载拓扑**，不是“刚 freshly reseed 的最新拓扑”
  - 2026-05-24 后续复核发现：当前主目录 `/mnt/d/github/tokenplatform-sdk-compat` 的 `setup/seed_redis.py` 仍是 direct Redis seed 版本；publisher-driven seed 来自 prunable worktree `/tmp/tokenplatform-sdk-compat-publisher` 的 `compat_publisher_bootstrap` 分支，当前路径已经不存在
  - 因此，“publisher-driven reseed timeout”不能直接代表 sdk-compat 主线当前行为；它代表的是 publisher-driven 改造分支/临时 worktree 的阻塞点
  - 因此本地环境当前至少有 3 个独立差距：
    - Go 依赖未完全引导
    - gateway/mockllm 运行实例不是最新 binary
    - publisher-driven seed 改造分支未合回主线，且临时 worktree 的 reseed 未闭环成功
  - 后续所有“修复已落地但黑盒仍旧失败”的判断，都必须先排除这 3 个环境因素，再决定是否回到代码层继续追 bug

##### J. sdk-compat 主线 seed 仍是 direct Redis，不是 publisher-driven

- 现象：
  - 当前主目录 `/mnt/d/github/tokenplatform-sdk-compat/setup/seed_redis.py` 的文件头仍写明“Seed Redis with test data”
  - 代码直接执行 `HSET gw:providers`、`HSET gw:model_catalog`、`HSET gw:routes`、`HSET gw:keymeta`
  - 这与“网关依赖数据都来源于 publisher，所以兼容测试也应通过 publisher 接口构造数据”的目标不一致
- 影响：
  - direct Redis seed 能验证 gateway 对 Redis schema 的读取与协议转发，但不能验证：
    - publisher HTTP API 入参兼容性
    - publisher validation/default/backfill 逻辑
    - publisher outbox 写入
    - worker 投递 Redis
    - gateway hot reload
  - 因此 direct Redis seed 下跑通的 sdk-compat 不能作为“publisher -> gateway 完整链路兼容性证明”
- 额外风险：
  - 当前 direct Redis seed 的 client key hash 使用普通 SHA256，而真实 publisher/gateway 链路要求 HMAC-SHA256
  - 如果 gateway 认证链严格按 HMAC 工作，direct Redis seed 会制造与生产不同的数据形态
  - 之前黑盒能跑通，不应反推 direct Redis seed 就是正确生产基线；可能是 Redis 中已有旧 keymeta、兼容路径或测试拓扑残留共同作用
- 结论：
  - sdk-compat 主线需要二选一明确：
    - 要么改成 publisher-driven seed，并把 publisher 作为唯一配置写入面
    - 要么保留 direct Redis seed，但文档和测试报告必须明确它只覆盖 gateway 数据面读取，不覆盖 publisher 链路

##### K. publisher-driven seed timeout 的优先排查方向是 PG/outbox

- 现象：
  - 2026-05-24 使用 publisher-driven seed 分支时，`PUT /admin/api/v1/providers/{provider}` 阶段发生 HTTP timeout
- 代码路径：
  - `internal/api/admin_handlers.go` 的 `HandleAdminPutProvider` 只负责 decode、path/body id 校验，然后调用 `PublishProvider`
  - `internal/publisher/impl.go` 的 `PublishProvider` 只做 provider validation/default、marshal payload、组装 outbox rows
  - 最终通过 `commitWithRevision -> commit -> outbox.Store.InsertBatch` 写入 `publisher_outbox`
- 推断：
  - 这个 timeout 更像 PG 连接、PG 锁、迁移状态、outbox 表写入、连接池耗尽或事务阻塞
  - 它不是 Redis worker 投递失败的典型表现，因为 handler 返回前只需要把 outbox rows 写入 PG，不需要等 worker 投递到 Redis
- 后续排查：
  - 先检查 publisher 进程日志中 `PublishProvider` 对应 request 是否进入 handler、是否卡在 `InsertBatch`
  - 查 PG 是否可连接、`publisher_outbox` 是否存在、是否有锁等待、是否有长事务
  - 再查 worker 是否积压 pending rows；worker 积压会影响 gateway 热更新，但通常不应让 `PUT /providers` 本身超时
  - 如果要把 sdk-compat 切成 publisher-driven seed，需要给 seed 脚本增加“写入 batch accepted 后等待 gateway `/v1/models` 观测到模型”的分阶段超时与错误输出，避免只看到一个泛化 HTTP timeout

#### 8.9.4 当前建议的执行顺序

1. 先解决构建依赖问题，重建并重启 gateway / mockllm：
   - 目标是让 `18084` gateway 吃到 OpenAI usage-only `choices: []` 修复
   - 让 `18080` mockllm 吃到 Anthropic `content_block_start(text)` 修复
2. 再复跑最小 focused suites：
   - `tests/openai/test_chat.py`
   - `tests/openai/test_streaming_tools.py`
   - `tests/anthropic/test_chat.py`
   - `tests/anthropic/test_streaming_tools.py`
3. 然后补 sdk-compat 数据面：
   - `seed_config.yaml` 给应承诺 JSON mode 的模型补 `json_mode`
   - key hash 从 plain SHA256 对齐到 gateway 真实 HMAC-SHA256
   - provider base_url 强制指向 mockllm，禁止外部真实地址混入本地兼容基线
4. 再决定 seed 模式：
   - 推荐把 sdk-compat 主线切到 publisher-driven seed
   - 若短期保留 direct Redis seed，必须在 README / 报告里标注“不覆盖 publisher 链路”
5. 最后增强 mockllm 协议 fixture 并重跑深水区：
   - OpenAI 自主 tool selection
   - Anthropic text/tool_use 完整事件序列
   - Responses function-call stream
   - `responses/test_tools.py`
   - `cross_protocol/test_anthropic_in_upstream.py`
   - `cross_protocol/test_anthropic_in_upstream.py`

### 第一梯队：剩余入口边界与宣传风险任务

1. `OAI-RESP-012`
2. `OAI-RESP-004`
3. `OAI-COMP-005` ~ `OAI-COMP-006`
4. `ERR-005`
5. `ERR-007`

### 第二梯队：把参数与 usage 真值补齐

1. `OAI-CHAT-007` ~ `OAI-CHAT-011`
2. `ANT-CHAT-008` ~ `ANT-CHAT-010`
3. `GEM-CHAT-004` ~ `GEM-CHAT-006`, `GEM-CHAT-009`
4. `USAGE-003` ~ `USAGE-005`
5. `XPRO-009`

### 第三梯队：补长尾与未实现协议的边界说明

1. `ERR-007`
2. `ANT-BATCH-001`
3. `OAI-COMP-005` ~ `OAI-COMP-006`
4. `GEM-EMB-005`
5. `RERANK-003` ~ `RERANK-004`

---

## 9. 执行附录

本节补齐“如何把 §5 清单真正落成可执行测试资产”的统一规则，避免不同实施者对 `[E]/[G]/[U]`、断言口径、PR 边界理解不一致。

### 9.1 状态升级规则

先补一条总原则：**不是要求 §5 里所有行都变成 `[E]`，本文档才能作为“当前证明”成立。**

成立条件是：

1. 当前对外承诺范围已经被收敛到 §0.2
2. §0.2 中每个承诺项都能落到可执行矩阵与真实测试函数
3. 未承诺/未支持项被明确标为 unsupported 或 `[U]`，而不是混淆成“已支持但待补测试”

因此，§5 中保留 `[G]` 的意义，是继续推进协议深度，而不是否定当前承诺矩阵的可证明性。

#### 9.1.1 `[E] EVIDENCE`

一条用例只有在满足以下条件时，才能标记为 `[E]`：

1. 有**明确代码路径**
   - 能指出对应 decoder / converter / upstream adapter / responder / usage extractor / error adapter 实现位置。
2. 有**自动化测试证据**
   - `P0` 项必须填写“关键测试函数（P0必填）”。
   - 测试函数必须真实存在于仓库中，而不是建议名。
3. 有**与目标一致的关键断言**
   - 不能只有 `200 OK`；必须断到该用例声明的关键协议语义，例如 path / auth / request transform / response shape / SSE / usage / error envelope 中至少一项核心行为。

补充约束：

- `P0` 项原则上要求至少具备 **HTTP 契约级或 E2E 证据**。
- 仅有底层单测，但没有入口 HTTP 契约、没有协议层断言时，不应轻易标成 `[E]`。
- 若一个 `[E]` 用例依赖多个测试函数共同覆盖，备注里应写清“哪条测试覆盖哪部分语义”。

#### 9.1.2 `[G] GAP`

符合以下任一情况时，标记为 `[G]`：

1. 代码行为已经实现，但缺自动化测试
2. 已有自动化测试，但断言层级不够
   - 例如只有 unit test，没有 HTTP 契约 / E2E
   - 或只有 happy path，没有 error / SSE / usage 断言
3. 已有部分测试，但与用例目标不完全对应
   - 例如验证了 stream 成功，但没验证 usage chunk
4. 文档上声称支持，但仓库里缺可定位证据

`[G]` 项必须补充：

- 建议新增的测试函数名，或
- 现有测试文件路径 + 缺失断言说明

#### 9.1.3 `[U] UNIMPL`

符合以下任一情况时，标记为 `[U]`：

1. 代码路径未实现
2. 入口存在，但 dispatch / responder / usage / error adaptation 未打通
3. 当前仅有规划、注释或文档承诺，没有真实行为实现

`[U]` 项不得宣传为“部分支持”；若入口已存在但主链未打通，应在备注中明确写清当前对外契约，例如：

- `501 rerank_dispatch_unwired`
- “仅文档明确不支持”
- “native binding 未接通”

---

### 9.2 统一断言模板

§5 每条用例不要求覆盖所有维度，但至少应按照下面模板选择并落地关键断言。实施者新增测试时，应在测试注释或 PR 描述中说明覆盖了哪些断言维度。

#### 9.2.1 Request / HTTP 合同断言

适用于验证入口协议、上游 path、query、header 是否正确。

至少可断言：

- HTTP method 正确
- URL path 正确
- query 参数正确
- auth header 正确
- content-type 正确

典型适用：

- Azure deployment-scoped URL
- Doubao Ark V3 path
- Anthropic `x-api-key` / `anthropic-version`
- Gemini `alt=sse`

#### 9.2.2 Request body 适配断言

适用于验证参数透传、重命名、拒绝、降级是否正确。

至少可断言：

- 某字段存在于上游 wire body
- 某字段被重命名为预期字段
- 某字段在非支持协议下被显式拒绝
- 某字段在 tolerant / strict 模式下行为不同

典型适用：

- `max_completion_tokens`
- `reasoning_effort`
- `previous_response_id`
- `dimensions`
- `thinkingBudget`

#### 9.2.3 Response body 适配断言

适用于验证非流式响应体是否按入站协议正确回写。

至少可断言：

- 顶层字段名
- message / content / candidates / output 结构
- tools / json mode / vision 返回形状
- usage 是否落在正确位置

典型适用：

- OpenAI chat response
- Responses compatible response
- Anthropic messages response
- Gemini generateContent response

#### 9.2.4 SSE / 流式断言

适用于验证流式事件的事件名、delta、结束语义、usage 是否正确。

至少可断言：

- 事件顺序正确
- delta 形状正确
- finish 事件正确
- usage / final usage 正确
- `[DONE]` 或协议等价结束标记正确

典型适用：

- OpenAI stream
- Responses stream
- Anthropic SSE
- Gemini streamGenerateContent

#### 9.2.5 Error envelope 断言

适用于验证 decode/auth/upstream/provider error 是否按入站协议封装。

至少可断言：

- HTTP status 正确
- 顶层 envelope 正确
- code / message / type 字段正确
- `Retry-After` 语义正确

典型适用：

- OpenAI flat error
- Anthropic error object
- Gemini error envelope
- count_tokens 特殊入口错误

#### 9.2.6 Usage / Event 断言

适用于验证 usage 提取、token extras、事件写入是否正确。

至少可断言：

- `prompt_tokens` / `completion_tokens` / `total_tokens`
- `reasoning_tokens`
- `cached_tokens`
- `audio_tokens`
- `accepted_prediction_tokens`
- `service_tier`
- UsageEvent 是否被正确写出

典型适用：

- OpenAI non-stream / stream
- Responses native stream
- Anthropic cache / service tier
- Gemini `usageMetadata`

---

### 9.3 实施批次与测试命令

本节给出推荐落地顺序，目标是让实现者能直接开工，而不是先自行拆执行计划。

#### 9.3.1 PR 切分原则

建议每个 PR 只处理一类协议或一组紧密相关的契约，避免“一个 PR 同时改 OpenAI / Anthropic / Gemini / Azure / Doubao”导致 review 成本失控。

推荐粒度：

1. `Responses native / compatible` 一组
2. `Azure chat` 一组
3. `Doubao chat + embeddings` 一组
4. `Error envelope` 一组
5. `Usage extraction` 一组
6. `Rerank unsupported contract` 一组

#### 9.3.2 第一批：剩余入口边界与宣传风险

优先做以下用例：

1. `OAI-RESP-012`
2. `OAI-RESP-004`
3. `OAI-COMP-005` ~ `OAI-COMP-006`
4. `ERR-005`
5. `ERR-007`

推荐测试命令：

```bash
go test ./internal/e2e/... ./internal/ingress/... ./internal/response/...
```

若只改 Responses：

```bash
go test ./internal/e2e/... -run 'Responses|Rerank'
go test ./internal/dispatch/... -run 'Responses'
go test ./internal/ingress/... -run 'Responses'
```

#### 9.3.3 第二批：参数与 usage 真值

优先做以下用例：

1. `OAI-CHAT-007` ~ `OAI-CHAT-011`
2. `ANT-CHAT-008` ~ `ANT-CHAT-010`
3. `GEM-CHAT-004` ~ `GEM-CHAT-006`, `GEM-CHAT-009`
4. `USAGE-003` ~ `USAGE-005`
5. `XPRO-009`

推荐测试命令：

```bash
go test ./internal/upstream/... ./internal/response/... ./internal/e2e/...
```

若只改 usage：

```bash
go test ./internal/response/... -run 'Usage|Extract'
go test ./internal/upstream/... -run 'Usage|Parse|SSE'
go test ./internal/e2e/... -run 'Usage|Streaming'
```

#### 9.3.4 第三批：长尾与未实现边界

优先做以下用例：

1. `ERR-007`
2. `ANT-BATCH-001`
3. `OAI-COMP-005` ~ `OAI-COMP-006`
4. `GEM-EMB-005`
5. `RERANK-003` ~ `RERANK-004`

推荐测试命令：

```bash
go test ./internal/e2e/... ./internal/ingress/... ./internal/upstream/...
```

#### 9.3.5 提交前最低要求

任何将 `[G]` 升级为 `[E]` 的提交，至少要满足：

1. 文档中的状态被更新
2. 测试文件路径被确认存在
3. 关键测试函数名真实存在
4. 至少有一条测试能直观证明该用例声明的关键目标

---

## 10. 本文档的使用方式

后续每个兼容性专题都建议同时产出 3 份证据：

1. **官方合同证据**
   - 官方文档 URL
2. **代码证据**
   - decoder / converter / adapter / responder 对应文件
3. **测试证据**
   - 测试文件路径 + 关键测试函数名

只有三者同时成立，才能把某项能力从“部分支持 / 有风险”升级为“支持”。
