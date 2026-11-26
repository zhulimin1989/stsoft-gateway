# 2026-05-21 E2E Audit Triage

核对日期：2026-05-21

目的：对 `docs/2026-05-21-e2e-audit.md` 的评审结论做二次分级，区分：

- 已确认有效，建议立即修
- 有效但表述需收敛
- 需要继续核实，暂不直接按 bug 定性

说明：

- 本文不是替代原审计，而是给后续执行排优先级。
- 判定依据包含：当前代码、`internal/e2e`、`test/` 外部 smoke、以及官方协议文档。

## 1. 结论分级总览

### A. 已确认有效，建议立即修

1. Gemini `FUNCTION_CALL` finishReason 问题
2. cross-protocol 错误 envelope e2e 缺失
3. cross-protocol system 字段转换覆盖明显不足
4. GLM coding binding e2e 证明力不足
5. OpenAI chat / stream mock 关键字段过瘦
6. 429 缺 `Retry-After` e2e 锁，且实现层疑似真缺口
7. Zhipu invalid-key 测试名与实际行为不一致

### B. 有效但表述需收敛

1. `/v1/responses` streaming mock 使用 `chat.completion.chunk` 的指控
2. 多处“0 e2e”表述混淆了 `internal/e2e` 与 `test/` 外部 smoke 的范围
3. GLM coding streaming 目前更准确应写 `Capability-bound`，而不是直接说“完全没证据”

### C. 需要继续核实

1. Gemini REST streaming 是否必须额外带 `?alt=sse`
2. 某些中低优先级字段覆盖缺口是否已经由外部 smoke 足够覆盖

## 2. 已确认有效项

### 2.1 Gemini `FUNCTION_CALL` finishReason

结论：`Confirmed`

依据：

- 测试 mock 多处把 Gemini tool-call 场景写成 `finishReason:"FUNCTION_CALL"`：
  - `internal/e2e/gemini_e2e_test.go:104`
  - `internal/e2e/cross_protocol_e2e_test.go:909`
  - `internal/e2e/responses_e2e_test.go:365`
- 实现也按该值做映射：
  - `internal/upstream/protocol/chat/gemini.go:296`
  - `internal/upstream/sse_parsers.go:255`
  - `internal/upstream/sse_transport.go:531`
  - `internal/response/formatter_gemini.go:153`
- Gemini 官方 `generateContent` 文档列出的 `finishReason` 枚举中可见 `STOP` / `MAX_TOKENS` / `MALFORMED_FUNCTION_CALL` / `UNEXPECTED_TOOL_CALL` / `TOO_MANY_TOOL_CALLS` 等，但没有 `FUNCTION_CALL`：
  - https://ai.google.dev/api/generate-content

执行建议：

- 优先修，实现不能只靠 `finishReason` 字符串识别 tool call，必须结合 `parts[].functionCall`。
- 2026-05-21 当天已完成首轮修正；落地说明见：
  - `docs/protocol-mirror/2026-05-21-gemini-tool-call-contract.md`

### 2.2 cross-protocol 错误 envelope e2e 缺失

结论：`Confirmed`

依据：

- `internal/e2e/cross_protocol_e2e_test.go` 几乎全部是 happy path；未见针对 upstream 4xx/5xx native error body 的矩阵级 e2e。
- 对网关而言，错误翻译本身就是 path/header/body/stream 合同的一部分。

执行建议：

- 至少先补代表性组合，而不是等 9x 全矩阵一次补完。

### 2.3 cross-protocol system 转换覆盖不足

结论：`Confirmed`

依据：

- 在 `internal/e2e/cross_protocol_e2e_test.go` 中，`role:"system"` / 顶层 `system` / `systemInstruction` 证据非常稀疏。
- 当前能明确看到的是 Anthropic → Gemini 的一处 system case：
  - `internal/e2e/cross_protocol_e2e_test.go:2374`

执行建议：

- OpenAI→Anthropic、OpenAI→Gemini、Anthropic→OpenAI、Gemini→OpenAI 等至少补代表性断言。

### 2.4 GLM coding binding 证明不足

结论：`Confirmed`

依据：

- `internal/e2e/multi_binding_e2e_test.go:139` 的 coding 测试当前只证明 200，不证明真正命中 `glm_coding` 绑定。
- `internal/providerprofile/builtin_glm.go:19` 说明 `glm_coding` 当前只有 inbound 前缀差异，没有独立 outbound path。

执行建议：

- 需要引入可观测分流证据，而不是继续靠“入口能通”替代“binding 正确”。

### 2.5 OpenAI mock 关键字段过瘦

结论：`Confirmed`

依据：

- 非流式 chat mock 多处缺 `object` / `created` / `model`，如：
  - `internal/e2e/chat_e2e_test.go:110`
- 流式 mock 多处缺首块 `delta.role:"assistant"` / `object:"chat.completion.chunk"`，如：
  - `internal/e2e/streaming_e2e_test.go:115`

执行建议：

- 先从最常被 SDK 严格依赖的字段补起。

### 2.6 429 Retry-After

结论：`Likely valid`

依据：

- 响应头仅在 `rc.UpstreamRetryAfterMs > 0` 时写 `Retry-After`：
  - `internal/response/headers.go:55`
- `internal/e2e/rate_limit_e2e_test.go:360` 仅断言 429 与错误码，没有断言该 header。

执行建议：

- 同时补实现与 e2e 锁，再决定是否升级这条的严重级别表述。
- 2026-05-21 当天已补：
  - 本地 rate-limit reject 写 `Retry-After`
  - `internal/e2e/rate_limit_e2e_test.go` 断言 header + error body 中的 `retry_after`

### 2.7 Zhipu invalid-key 测试名误导

结论：`Confirmed`

依据：

- `internal/e2e/zhipu_e2e_test.go:560` 一带实际验证的是不可达 upstream 导致的 `504 upstream_error`，不是 invalid key 401。

执行建议：

- 至少先改测试名与注释，避免误导后续读者。

## 3. 有效但表述需收敛项

### 3.1 `/v1/responses` streaming mock “schema 张冠李戴”

结论：`Partially valid`

原因：

- 若测试目标是 `/v1/responses` 兼容模式走 OpenAI chat-compatible upstream，则使用 `chat.completion.chunk` 有其上下文。
- 真正的问题不是“这些 mock 全错”，而是 native `openai_responses` passthrough 的 e2e 证明仍然偏弱。

### 3.2 多处“0 e2e”

结论：`Overstated in scope`

原因：

- 原审计范围包含 `test/test_gateway_api.py` / `test/connectivity_test.py`。
- 但若按全文总范围来写“0 e2e”，与事实不完全一致；更准确说法应是“`internal/e2e` 缺 deterministic 证据，外部 smoke 已有部分覆盖”。

例子：

- `reasoning_effort`：`test/test_gateway_api.py:733`
- `stream_options.include_usage`：`test/test_gateway_api.py:803`
- `seed`：`test/test_gateway_api.py:395`
- `n>1`：`test/test_gateway_api.py:402`

### 3.3 Zhipu coding streaming

结论：`Partially valid`

原因：

- 在 `internal/e2e` 层确实没有独立 coding-stream 证据函数。
- 但当前外部 smoke 已经补了 coding native stream 巡检，所以更准确状态应是 `Capability-bound`，而不是“完全无证据”。

## 4. 需要继续核实项

### 4.1 Gemini `?alt=sse`

结论：`Needs verification`

现状：

- 代码当前未拼 `?alt=sse`：`internal/upstream/protocol/chat/gemini.go:63`
- 该点值得高度关注，但需要再用官方资料核死后再定性为 bug。

## 5. 执行优先级建议

### P0

1. Gemini `FUNCTION_CALL` → `STOP + functionCall part` 路径修正
2. 相应 e2e / formatter / parser 同步修正

### P1

1. cross-protocol 错误 envelope e2e
2. cross-protocol system 转换 e2e
3. GLM coding binding 证明增强
4. OpenAI mock 关键字段补齐
5. `/v1/responses` native binding 真正转发 `previous_response_id`
6. Zhipu Anthropic-compat 第三入口补 deterministic e2e

进度更新（2026-05-21 晚）：

- 1-3 已补到 `internal/e2e/cross_protocol_e2e_test.go` 与 `internal/e2e/multi_binding_e2e_test.go`
- 4 已开始落地到 `internal/e2e/chat_e2e_test.go`、`internal/e2e/streaming_e2e_test.go`、`internal/e2e/responses_e2e_test.go`
- 5 已补：`TestE2E_Responses_NativeBinding_AcceptsStatefulFields` 现在断言 upstream 真收到 `previous_response_id`
- 6 已补：`TestE2E_MultiBinding_AnthropicInbound_ResolvesToAnthropicViaZhipu`

### P2

1. 429 `Retry-After` 实现 + e2e
2. Zhipu invalid-key 测试重命名 / 真 401 路径补测
3. 其余 medium/low 项按合同价值逐步清理
