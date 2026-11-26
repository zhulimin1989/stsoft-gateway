# 网关协议接入 / 协议适配 / 响应适配测试验证任务清单 (2026-05-16)

> 输入：
> - `docs/2026-05-16-mainstream-vendors-models-capabilities-and-api-facts.md`
> - `docs/2026-05-16-gateway-protocol-alignment-validation.md`
> - `docs/2026-05-16-gateway-capability-gap.md`
>
> 目的：把“官方事实底稿 -> 代码现实 -> gap”收敛成一份**可直接执行**的测试验证与落地任务清单，供后续实现、补测、验收使用。

---

## 0. 文档边界

本文件只做 3 件事：

1. 定义接下来要补的测试验证专题
2. 把 gap 落成可执行任务
3. 明确每项任务的验收口径

本文件不重复整理厂商官方事实，不替代前两份分析文档。

---

## 1. 当前结论压缩版

### 已有较强主链路证明

- OpenAI chat / embeddings
- Anthropic messages
- Gemini generateContent
- Gemini streamGenerateContent 主链路
- Zhipu chat / embeddings
- Azure embeddings

### 当前最关键缺口

- Doubao embeddings 官方 path 未对齐
- `/v1/responses` 只是 compatible mode，不是 native passthrough
- Gemini stream URL 官方细节未锁死
- Gemini embeddings 仅支持单条输入
- Prompt cache 仍停留在 TTL 观测层
- 能力矩阵还没有 `(provider, model, endpoint) -> capability` 真值表

---

## 2. 执行原则

### 2.1 验证顺序

1. 先修“会直接请求失败或错误宣传”的问题
2. 再补“主协议链路已通，但能力不完整”的问题
3. 最后补“覆盖度 / 完整性 / 测试矩阵”问题

### 2.2 验收规则

每项任务至少满足：

- 有明确代码入口
- 有明确测试入口
- 有明确通过标准
- 文档口径与真实实现一致

### 2.3 任务状态定义

- `P0`：必须先做，否则协议正确性不成立
- `P1`：主路径可跑，但能力不完整或高风险
- `P2`：补齐覆盖、补强验证、扩展协议面

---

## 3. 测试验证专题

### 专题 A：协议接入正确性

目标：验证 ingress 注册、上游 path、鉴权头、query 细节是否与官方协议一致。

覆盖对象：

- OpenAI `/v1/chat/completions`
- OpenAI `/v1/responses`
- OpenAI `/v1/embeddings`
- Anthropic `/v1/messages`
- Gemini `generateContent` / `streamGenerateContent` / `embedContent`
- Zhipu `/api/paas/v4/chat/completions` / `/api/paas/v4/embeddings`
- Azure deployment-scoped chat / embeddings
- Doubao 官方 chat / embeddings path

主要看：

- ingress 是否已注册
- 上游 URL 是否完全对齐
- header / auth type 是否对齐
- route / adapter / transport 分派是否正确

### 专题 B：请求适配正确性

目标：验证客户端请求字段是否被正确翻译到上游协议。

重点字段：

- stream
- tools / tool_choice
- vision 内容块
- response_format / responseMimeType / responseSchema
- reasoning / thinking / thinkingBudget
- cache_control / cachedContent
- embedding 的 input 单条 / 批量

### 专题 C：响应适配正确性

目标：验证上游响应是否被正确重塑回客户端协议。

重点对象：

- OpenAI chat response / chunk
- Anthropic message / SSE 事件
- Gemini candidates / usageMetadata / functionCall / SSE
- Responses formatter 的 completed / delta / usage
- usage / token / cache 计数字段
- error response 语义

### 专题 D：能力矩阵与宣传口径一致性

目标：保证“对外说能支持的能力”都有事实、代码、测试三重证据。

输出应包含：

- `(provider, model, endpoint) -> capability`
- 官方事实引用
- 代码证据引用
- 测试证据引用
- 当前状态：支持 / 部分支持 / 未支持 / 风险

---

## 4. 任务清单

### 4.1 P0

| ID | 任务 | 目标 | 关键文件 | 验收标准 |
| --- | --- | --- | --- | --- |
| GWP-001 | Doubao embeddings 官方 path 对齐 | 让 Doubao embeddings 不再走通用 `/v1/embeddings` | `internal/upstream/transport.go` `internal/providerprofile/*.go` `internal/upstream/adapter_doubao*.go` `internal/e2e/embeddings_e2e_test.go` | 上游实际命中官方 embeddings path；auth 正确；e2e 通过 |

#### GWP-001 详细要求

- 新增 Doubao 专用 embeddings adapter
- transport 对 Doubao embeddings 分派到专用 adapter
- 保持 OpenAI-compatible 其他厂商默认行为不受影响
- 补 1 组 unit + 1 组 e2e

---

### 4.2 P1

| ID | 任务 | 目标 | 关键文件 | 验收标准 |
| --- | --- | --- | --- | --- |
| GWP-002 | 明确 Responses 兼容模式边界 | 防止把 `/v1/responses` 误宣传成原生支持 | `internal/ingress/decoder_responses.go` `internal/model/standard.go` `internal/response/responder.go` `docs/2026-05-16-gateway-protocol-alignment-validation.md` | 文档与代码统一写明 compatible mode；测试覆盖当前语义 |
| GWP-003 | Gemini stream URL 官方细节对齐 | 锁定 `streamGenerateContent` 的完整 URL 形态 | `internal/upstream/adapter_gemini.go` `internal/upstream/adapter_gemini_test.go` `internal/e2e/gemini_e2e_test.go` | unit 断言完整 URL；e2e 断言 path/query 与官方一致 |
| GWP-004 | Gemini embeddings 批量输入策略落地 | 明确批量输入是拒绝、拆分还是聚合 | `internal/upstream/adapter_gemini_embed.go` `internal/upstream/adapter_gemini_embed_test.go` `internal/e2e/embeddings_e2e_test.go` | 行为有明确设计；错误或聚合结果可预测；测试覆盖 |
| GWP-005 | Prompt cache 统一语义层设计 | 从 TTL 观测字段提升到标准能力字段 | `internal/model/*.go` `internal/ingress/decoder.go` `internal/ingress/decoder_anthropic.go` `internal/convert/*.go` `internal/e2e/*` | 有统一字段定义；有至少 1 条 native e2e；计量口径可验证 |
| GWP-006 | 三维 capability matrix 落地 | 建立官方事实 -> 代码 -> 测试的真值表 | `internal/providercaps/*.go` `internal/providerprofile/*.go` `docs/*.md` | 能回答某 provider 某 model 某 endpoint 是否真支持某能力 |
| GWP-007 | OpenAI-compatible 厂商分厂商验证 | 不再只靠“大类同构”判断支持度 | `internal/providercaps/openai_compatible.go` `internal/e2e/*` `docs/*.md` | 至少补齐 Cohere / Qwen / Kimi / DeepSeek / Doubao 的厂商级验证结论 |

#### GWP-002 详细要求

- 不改现有 compatible mode 行为本身
- 先补足对外描述与测试命名
- 若后续做 native passthrough，单独再开新任务，不混在当前任务里

#### GWP-003 详细要求

- 复核底稿中 Gemini 官方流式 URL 形态
- 如果官方要求 query 参数，adapter 必须显式编码
- 测试不能只断言 path，必须覆盖 query

#### GWP-004 详细要求

- 先出设计结论：
  - 方案 A：继续拒绝批量输入，但错误语义更清晰
  - 方案 B：网关拆分为多个 Gemini 请求并聚合返回
  - 方案 C：仅在能力矩阵里明确“不支持批量”
- 无论选哪种，都要让文档、实现、测试三方一致

#### GWP-005 详细要求

- 区分“仅观测到 TTL”与“真正支持 prompt cache 协议字段”
- 至少明确：哪些 inbound 可读、哪些 upstream 可写、哪些响应可计量
- 不要只在 `RequestContext` 放观察字段，要有标准语义归宿

#### GWP-006 详细要求

- 真值表最少包含：`provider` `model` `endpoint` `tool` `vision` `json_mode` `thinking` `embeddings` `streaming` `prompt_cache`
- 每条能力都要挂“官方事实证据”和“测试证据状态”
- 后续测试矩阵以它为唯一来源

#### GWP-007 详细要求

- 不要求一轮补齐所有厂商
- 第一批优先：Cohere、Qwen、Kimi、DeepSeek、Doubao
- 每家至少补：
  - 1 条 chat happy path
  - 1 条厂商特有差异项验证
  - 1 条文档结论

---

### 4.3 P2

| ID | 任务 | 目标 | 关键文件 | 验收标准 |
| --- | --- | --- | --- | --- |
| GWP-008 | Anthropic `count_tokens` 接入评估/实现 | 补齐 Anthropic 官方非 chat 端点 | `internal/ingress/*` `internal/upstream/*` `internal/e2e/*` | 明确支持或明确不支持 |
| GWP-009 | Anthropic `messages/batches` 接入评估/实现 | 补齐官方 batch 端点 | 同上 | 明确支持或明确不支持 |
| GWP-010 | Gemini `batchGenerateContent` 接入评估/实现 | 补齐 Gemini batch 端点 | `internal/ingress/*` `internal/upstream/*` `internal/e2e/*` | 明确支持或明确不支持 |
| GWP-011 | Azure chat e2e 补齐 | 把 Azure chat 从 adapter 级证明提升到端到端证明 | `internal/e2e/*` `internal/upstream/adapter_azure.go` | 至少覆盖 non-stream；最好覆盖 stream/tools |
| GWP-012 | Doubao chat e2e 补齐 | 把 Doubao chat 从 unit 提升到 e2e | `internal/e2e/*` `internal/upstream/adapter_doubao.go` | 至少覆盖 path、auth、response parse |

---

## 5. 建议执行顺序

### 第一阶段：先把协议正确性兜住

1. `GWP-001` Doubao embeddings path 对齐
2. `GWP-002` Responses compatible mode 文档/测试口径统一
3. `GWP-003` Gemini stream URL 细节锁死
4. `GWP-004` Gemini embeddings 批量输入策略定稿

### 第二阶段：把“能力”从隐式变显式

1. `GWP-005` Prompt cache 统一语义层
2. `GWP-006` capability matrix
3. `GWP-007` OpenAI-compatible 厂商分厂商验证

### 第三阶段：补完整性和证明强度

1. `GWP-011` Azure chat e2e
2. `GWP-012` Doubao chat e2e
3. `GWP-008` / `GWP-009` Anthropic 非 chat 端点
4. `GWP-010` Gemini batch 端点

---

## 6. 测试矩阵建议

### 6.1 协议接入矩阵

| 协议 | non-stream | stream | auth | path/query | status |
| --- | --- | --- | --- | --- | --- |
| OpenAI chat | 已覆盖 | 已覆盖 | 已覆盖 | 已覆盖 | 维护 |
| OpenAI responses | 已覆盖 | 已覆盖 | 已覆盖 | 已覆盖 | 维护 |
| OpenAI embeddings | 已覆盖 | n/a | 已覆盖 | 已覆盖 | 维护 |
| Anthropic messages | 已覆盖 | 已覆盖 | 已覆盖 | 已覆盖 | 维护 |
| Gemini generate/stream/embed | 已覆盖 | 已覆盖 | 已覆盖 | `stream query` 待加强 | 补测 |
| Zhipu chat/embeddings | 已覆盖 | 已覆盖 | 已覆盖 | 已覆盖 | 维护 |
| Azure chat | 待补 | 待补 | unit 已有 | unit 已有 | 补 e2e |
| Azure embeddings | 已覆盖 | n/a | 已覆盖 | 已覆盖 | 维护 |
| Doubao chat | 待补 | 待补 | unit 已有 | unit 已有 | 补 e2e |
| Doubao embeddings | 未对齐 | n/a | 未验证 | 未对齐 | 先修 |

### 6.2 能力矩阵

| 能力 | OpenAI | Anthropic | Gemini | Zhipu | Azure | Doubao |
| --- | --- | --- | --- | --- | --- | --- |
| tools | 已验证 | 已验证 | 已验证 | 已验证 | 待验证 | 待验证 |
| vision | 已有统一链路 | 部分验证 | 已验证 | 已验证 | 待验证 | 待验证 |
| json mode | 已验证 | 部分验证 | 已验证 | 已验证 | 待验证 | 待验证 |
| thinking/reasoning | 基础链路存在 | 部分验证 | 已验证 | 待验证 | 待验证 | 待验证 |
| prompt cache | 待统一 | 仅 TTL 观测 | 待核实 | 待核实 | 待核实 | 待核实 |
| embeddings batch | 已验证 | n/a | 未完成 | 待核实 | 待核实 | 未对齐 |

---

## 7. 完成定义

当以下条件同时满足时，这轮“协议接入 / 协议适配 / 响应适配”专项可视为完成：

1. 底稿中的官方端点都被标记为：支持 / 部分支持 / 未支持
2. 每个“支持”结论都有代码证据和测试证据
3. 每个“部分支持 / 未支持”结论都有明确 gap 和后续动作
4. OpenAI-compatible 厂商不再只靠族级推断
5. capability matrix 成为后续回归测试和对外能力描述的唯一事实表

---

## 8. 下一步直接可做的实现项

如果按最小闭环推进，建议马上开做：

1. `GWP-001` Doubao embeddings path 对齐
2. `GWP-003` Gemini stream URL 细节锁死
3. `GWP-011` Azure chat e2e

这 3 项完成后，协议正确性和测试可信度会立刻上一个台阶。
