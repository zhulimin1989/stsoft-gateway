# Deep Protocol Rigor TODO

日期:2026-06-03

## 1. 目标

本任务板用于跟踪网关“深度协议严谨性”的剩余建设项,重点解决四类问题:

1. 流式解析仍是按协议/按 chunk 的局部处理,缺少统一 stateful session 与标准事件层。
2. tool call 生命周期没有建模,streaming delta、非法 arguments、turn done 内容顺序缺少唯一真相源。
3. FieldDisposition 已有骨架,但请求侧、响应侧、unsupported/param policy、外置与 RawBody 关联接线不足。
4. Conformance fixture 已有 runner 和部分 fixture,但协议广度、失败模式、跨协议响应回映射和 CI 门禁仍不足。

核心原则:

```text
协议实现必须 stateful、可验证、可回放;
字段处置必须有 evidence;
声明必须由 conformance 证明;
事件是事实源,不是聚合层。
```

## 2. 当前完成度总览

| 方向 | 完成度 | 状态判断 |
|---|---:|---|
| StreamParserSession / StandardEvent | ~35% | 类型/接口 + OpenAI Chat/Anthropic Messages/Gemini Generate/OpenAI Responses session 已接入 SSETransformWriter 热路径;未覆盖协议仍走 legacy parser |
| Tool-call lifecycle | ~25% | OpenAI/Anthropic StreamParserSession 内最小累积/完成/InvalidToolCall 已进入已支持协议热路径 |
| FieldDisposition runtime evidence | ~55% | 请求侧 convert/param policy 已部分接线;响应侧 usage/error/formatter/SSE text-reasoning-tool-usage 第一批已接线;RawBodyKind 最小关联已落;外置/细粒度字段级 formatter 仍缺 |
| Conformance fixture replay matrix | ~50% | runner + fixtures 已在;最小 profile coverage gate 已落,广度/CI release gate 仍需加强 |

## 3. StreamParserSession / StandardEvent

### 3.1 当前现状

流式处理仍走现有按协议、按 chunk 的解析路径:

- `internal/upstream/sse_parsers.go`
- `internal/upstream/sse_event.go`
- `internal/upstream/sse_transport.go`
- `internal/response/sse_converter.go`
- `internal/response/sse_transform.go`

现状问题:

- `internal/model/standard_event.go` 已定义最小 StandardEvent 类型。
- `internal/streamsession` 已有 StreamParserSession 接口与 OpenAI Chat、Anthropic Messages、Gemini Generate SSE session 实现;`SSETransformWriter` 对已支持 parser 名称直接使用 session,不再调用 legacy `ParseEvent`。
- usage-only event、partial usage、`[DONE]`、空 chunk、中断等边界语义散落在协议解析与响应转换逻辑中。
- 无法严谨表达“一个 turn 内的 ordered content 真相”。

### 3.2 目标设计

新增标准事件层:

```text
StandardEvent
  - text
  - reasoning
  - tool
  - usage
  - turn_done
  - error
```

新增 stateful parser 接口:

```go
type StreamParserSession interface {
    Feed(chunk []byte) ([]StandardEvent, error)
    Finalize() ([]StandardEvent, error)
    FinalizeOnError(err error) ([]StandardEvent, error)
}
```

每次模型调用/每个 turn 创建一个 session。session 是唯一负责以下行为的组件:

- 拼接 text delta。
- 拼接 reasoning delta。
- 拼接 tool call delta。
- 接收 usage-only event。
- 处理 `[DONE]`。
- 处理空 chunk。
- 处理中断、上游断连、客户端断连。
- 产出 turn_done。

### 3.3 待办

- [x] 定义 `StandardEvent` 类型与事件枚举。
- [x] 定义 `StreamParserSession` 接口: `Feed/Finalize/FinalizeOnError`。
- [x] 为 OpenAI Chat Completions 实现 session parser 最小骨架(text/usage/[DONE]/error)。
- [x] 为 Anthropic native 实现 session parser 最小骨架(text/reasoning/tool/usage/stop)。
- [x] 为 Gemini native 实现 session parser 最小骨架(text/thought/functionCall/usage/finishReason)。
- [ ] 为 GLM/Zhipu stream shape 实现 session parser。
- [ ] 为 Azure/OpenAI-compatible 复用 OpenAI session parser。
- [x] 将 usage-only event 纳入 OpenAI Chat session 最小语义。
- [ ] 将 partial usage 纳入 session 语义。
- [ ] 将 `[DONE]` 缺失/重复纳入 session 语义。
- [ ] 将空 chunk 纳入 session 语义。
- [x] 将 upstream interruption / client disconnect 纳入 `FinalizeOnError` 最小 error event。
- [x] 将 OpenAI/Anthropic/Gemini 已支持路径从 `SSETransformWriter` 迁移到 session parser。
- [ ] 后续独立任务:将 Cohere 等剩余未建 session 的路径迁移到 session parser,再移除 legacy parser fallback。

### 3.4 验收

- 同一份 SSE fixture replay 后产出稳定 StandardEvent 序列。
- `[DONE]` 缺失时能产出明确 stream termination disposition/error。
- final usage chunk 不会丢失。
- usage-only chunk 不会污染 text content。
- 客户端断连与上游断连能区分。
- 老的协议级 parser 不再直接作为业务真相源,只作为 session parser 的内部实现细节。

## 4. Tool-call Lifecycle

### 4.1 当前现状

`tool_calls` 当前在 convert/SSE 路径中就地处理,没有独立生命周期模型。

现状问题:

- OpenAI Chat 与 Anthropic Messages StreamParserSession 已有最小 tool call accumulator,支持 `index/name/arguments` 分片累积。
- 非法 JSON arguments 已进入 `InvalidToolCall` 隔离桶,不影响 turn done。
- 已支持协议已接入现有 SSE 热路径;Gemini functionCall 已转换为 tool delta,但尚未统一 completed lifecycle;本阶段不再扩新协议,剩余协议迁移留作后续独立任务。
- `TurnDone.content` / ordered content 没有成为唯一真相源。
- tool message 合法性校验与流式 tool call 产物之间没有统一 contract。

### 4.2 目标设计

新增 tool call 状态机:

```text
ToolCallState
  - started
  - accumulating
  - completed
  - invalid
```

新增 tool call 产物:

```text
CompletedToolCall
InvalidToolCall
```

行为原则:

- streaming delta 只进入 session 内部状态机。
- `arguments` 分片只在状态机内拼接。
- 非法 arguments 进入 `InvalidToolCall`,不炸整轮。
- `TurnDone.content` / ordered content 是最终唯一真相源。
- tool call 的 name/id/index 变化必须有明确规则和 evidence。

### 4.3 待办

- [x] 定义 tool call lifecycle 最小 accumulator。
- [x] 定义 `InvalidToolCall`;completed 复用现有 `ToolCall`。
- [x] 将 OpenAI streaming `tool_calls[].index` 拼接纳入 session。
- [x] 将 OpenAI streaming `tool_calls[].function.name` 拼接纳入 session。
- [x] 将 OpenAI streaming `tool_calls[].function.arguments` 拼接纳入 session。
- [x] 将 Anthropic `tool_use` + `input_json_delta` 拼接纳入 session。
- [x] 非法 arguments 进入 `InvalidToolCall`,不导致整轮失败。
- [ ] 记录非法 tool call 的 FieldDisposition / parser evidence。
- [ ] `TurnDone.content` 作为 ordered content 唯一真相源。
- [ ] 统一非流式 tool_calls 与流式 tool_calls 的 lifecycle 产物。
- [ ] 将后续 `role=tool` message 合法性校验与 previous assistant tool calls 产物对齐。

### 4.4 验收

- tool call arguments 跨帧拼接 fixture 通过。
- 多 tool call 并发 index 乱序/缺失 fixture 有明确行为。
- 非法 arguments 不影响 text/reasoning 输出。
- `InvalidToolCall` 可观测、可回放、可计数。
- turn_done 内 ordered content 与客户端最终看到的内容一致。

## 5. FieldDisposition Runtime Evidence

### 5.1 当前完成项

PR11-A 已完成骨架:

- [x] `FieldDisposition` 类型。
- [x] `FieldDispositionRef` 类型,含 `ExternalizedReason`。
- [x] `RequestContext.RecordFieldDisposition`。
- [x] `RequestContext.RecordFieldDispositionRef`。
- [x] `RequestEvent` 已带 `field_dispositions`。
- [x] `RequestEvent` 已带 `field_disposition_refs`。
- [x] event builder 已投影。
- [x] `request_param_policy` omit/normalize 路径已记录 evidence。
- [x] convert path 的部分请求字段 drop/strip 已记录 evidence:`metadata/tags`、非 function tools、协议外 reasoning 字段、Responses state 字段、unmodeled top-level raw fields。

### 5.2 当前缺口

- convert 路径已覆盖部分 drop/strip evidence,但 translate/reject 以及所有协议字段仍未全覆盖。
- usage extraction、error normalize、response formatter 整体转换、SSE text/reasoning/tool/usage 第一批已记录 disposition;vendor usage extras 第一批已记录 wire field path + internal key;更细粒度 formatter 字段映射仍未全覆盖。
- fieldpolicy / unsupported param / request param policy 路径未接入 evidence。
- 大 evidence 外置逻辑未实现。
- `RawBodyKind` 最小关联已落到当前 request/response dispositions;完整 raw_body_ref / admindebug 跳转仍未完成。

### 5.3 待办

PR11-B:外置

- [ ] 定义 evidence size threshold。
- [ ] 超阈值时写入外部存储/S3/outbox payload store。
- [ ] `RequestEvent.field_disposition_refs` 留 external ref。
- [ ] `ExternalizedReason` 填写 `too_large/privacy_policy/production_mode` 等原因。
- [ ] 外置失败必须有 ops event / error log / fallback 行为。

PR11-C:请求侧接线

- [x] `convert.StandardToOpenAI` 主要 drop/strip 字段记录 disposition(metadata/tags、non-function tools、thinking/thinking_budget/top_k/safety_settings、responses state、unmodeled raw fields)。
- [ ] `convert.StandardToAnthropic` 字段 strip/translate 记录 disposition。
- [ ] `convert.StandardToGemini` 字段 strip/translate 记录 disposition。
- [ ] `convert.StandardToGLM/Zhipu` 字段 strip/translate 记录 disposition。
- [ ] unsupported param reject 记录 disposition。
- [x] param policy omit/normalize rewrite 路径记录 disposition。
- [x] param policy reject 与 compatibility-disabled 路径记录 rejected disposition。
- [x] metadata/tags drop 记录 disposition。
- [x] request field disposition 记录 `RawBodyKind=client_request`。
- [ ] request field disposition 与 upstream raw request refs 可直接跳转。

PR11-D:响应侧接线

- [x] response formatter 整体 format/translate 记录 disposition。
- [ ] response formatter 字段级 preserve/adapt/drop 记录 disposition。
- [x] usage extraction 第一批记录来源字段: `$.usage` / `$.usageMetadata` extracted,无 provider usage 时记录 synthesized fallback。
- [x] error normalize 第一批记录 `$.error` normalized evidence,包含错误 class/code/type 基础上下文。
- [ ] error envelope normalize 继续补客户端错误字段映射与 raw body ref。
- [x] SSE final usage chunk 第一批记录 `$.usage` / `$.usageMetadata` extracted evidence。
- [x] SSE text/reasoning/tool extraction 第一批记录 disposition。
- [x] SSE synthetic final usage 记录 synthesized disposition。
- [x] usage vendor extras preserve 第一批记录 disposition,保留 wire field path,并在 `param` 中记录内部落点 key,避免把 vendor key 误认为通用协议字段。
- [ ] formatter/vendor response extras 非 usage 字段 preserve 记录 disposition。
- [x] response field disposition 记录 `RawBodyKind=upstream_response` / formatter 记录 `client_response`。
- [ ] response field disposition 与 upstream raw response refs 可直接跳转。

PR11-E:RawBody 关联

- [ ] `FieldDisposition` 携带 `raw_body_ref` 或可关联 key。
- [x] 支持最小 `RawBodyKind` 标记以对齐 `capture_kind=client_request/upstream_response/client_response`。
- [ ] 支持完整 raw body ref 关联与跳转。
- [ ] admindebug 可从 disposition 跳到 raw body metadata。
- [ ] raw body external storage 缺失时 disposition 标记 evidence incomplete。

### 5.4 验收

- 任一请求字段被 omit/normalize/reject/adapt 都能在 RequestEvent 或 external refs 中查到原因。
- 任一响应字段被 extract/adapt/drop/preserve_vendor_extra 都能查到原因。
- event 不做聚合,只保存原子 facts 或 refs。
- 大 evidence 不被静默丢弃。
- RawBodyEvent 证明实际 wire bytes,FieldDisposition 解释差异。

## 6. Conformance Fixture Replay Matrix

### 6.1 当前完成项

已存在 `internal/conformance/`:

- [x] `fixture.go`。
- [x] `runner.go`。
- [x] `validator.go`。
- [x] Request / Response / Stream / Admission 四类断言。
- [x] 6 个测试入口。
- [x] 22 个 fixture。

已覆盖维度:

Admission fixtures:

- [x] OpenAI tools。
- [x] `tool_choice` 值拒。
- [x] `stream_options.include_usage` 需要 `stream=true`。
- [x] MiniMax `reasoning_split` 需要 `thinking`。
- [x] translator feature reject。

响应与流式 fixtures:

- [x] DeepSeek `reasoning_content`。
- [x] DeepSeek stream reasoning + usage。
- [x] GLM stream tool_calls。
- [x] GLM tools + stream + usage。
- [x] Kimi K2.6 fixed sampling。
- [x] Kimi tools + stream + usage。
- [x] MiniMax response extensions。
- [x] Qwen usage token extras。

Evidence fixtures:

- [x] Kimi temperature normalize/omit。
- [x] FieldDisposition evidence 基础校验。

Validation fixtures:

- [x] unknown profile。
- [x] invalid combination。
- [x] invalid param policy。
- [x] invalid field-disposition action。
- [x] fixed policy missing value。
- [x] provider binding legal case。

### 6.2 当前缺口

协议/厂商广度不足:

- [ ] Anthropic native inbound/outbound。
- [ ] Gemini native。
- [ ] Azure OpenAI。
- [ ] Doubao/Ark。
- [ ] Cohere rerank。
- [x] OpenAI Responses native stream parser 热路径第一批。

跨协议回映射不足:

- [ ] inbound=openai / outbound=anthropic 的响应字段保真对账。
- [ ] inbound=openai / outbound=gemini 的响应字段保真对账。
- [ ] inbound=anthropic / outbound=openai 的响应字段保真对账。
- [ ] tool_calls / reasoning / usage / finish_reason 跨协议映射 fixture。

SSE 失败模式不足:

- [ ] upstream 中断。
- [ ] client disconnect。
- [ ] final usage chunk。
- [ ] partial usage。
- [ ] `[DONE]` 缺失。
- [ ] `[DONE]` 重复。
- [ ] 空 chunk。
- [ ] tool_call delta 跨帧。
- [ ] 多 tool_call index 交错。

错误 envelope 不足:

- [ ] OpenAI 4xx/5xx -> 标准错误 envelope。
- [ ] Anthropic 4xx/5xx -> 标准错误 envelope。
- [ ] Gemini 4xx/5xx -> 标准错误 envelope。
- [ ] GLM/Zhipu 4xx/5xx -> 标准错误 envelope。
- [ ] MiniMax/Kimi/Qwen/DeepSeek OpenAI-compatible 错误漂移。

门禁不足:

- [x] 声明继承某 profile 必须过该 profile conformance 的最小门禁雏形。
- [ ] 新增 provider binding 必须选择 profile 并跑 profile fixture。
- [ ] 新增 param policy 必须有 request/upstream diff fixture。
- [ ] 新增 response extension profile 必须有 response preservation fixture。
- [ ] CI 中禁止只声明 capability 而无 fixture 证明。当前已有 `internal/conformance` validator 硬门禁雏形,待接 CI。

### 6.3 待办

- [x] 定义最小 profile -> required fixtures 映射:`openai.chat_completions.tools`、`openai.chat_completions.streaming_usage`、`openai.chat_completions.full`、`minimax.openai_chat.thinking`、`minimax.openai_chat.response_extensions`。
- [x] conformance validator 检查 fixture/binding/config validation 中声明的 profile 均满足已登记 fixture coverage。
- [ ] 增加 Anthropic native fixture 集。
- [ ] 增加 Gemini native fixture 集。
- [ ] 增加 Azure OpenAI fixture 集。
- [ ] 增加 Doubao/Ark fixture 集。
- [ ] 增加 Cohere rerank fixture 集。
- [x] OpenAI Responses native stream parser 已接热路径;conformance fixture 集仍需扩展。
- [ ] 增加跨协议 response preservation fixtures。
- [ ] 增加 SSE failure replay fixtures。
- [ ] 增加 error envelope normalization fixtures。

### 6.4 验收

- 新 provider/binding 不能只靠配置声明能力,必须有 fixture 证明。
- 新 profile 不能只登记 schema,必须声明 required fixtures。
- CI 能阻止“声明即信任”。
- fixture 能同时验证 client request、upstream request、upstream response、client response 四段差异。
- 每个差异都能被 FieldDisposition 或 protocol contract 解释。

## 7. 优先级建议

### P0:StreamParserSession + Tool-call Lifecycle

① 和 ② 强耦合,应作为同一专题推进。

原因:

- 流式工具调用最容易出现跨帧、乱序、非法 arguments、final usage 丢失等问题。
- 没有 stateful session,conformance 对 SSE 失败模式无法严谨。
- 没有 StandardEvent,跨协议响应回映射缺少统一中间层。

### P1:FieldDisposition runtime evidence 接线

③ 可与 P0 并行。

原因:

- 投入中等。
- 立刻提升排障能力。
- 能支撑 request param policy、field preservation、raw body diff。

### P2:Conformance 广度与门禁

④ 随 P0/P1 推进补齐。

优先先立门禁规则:

```text
声明继承某 profile -> 必须过该 profile conformance。
```

然后逐步补协议广度与失败模式。

## 8. 建议验收命令

基础测试:

```bash
go test ./internal/conformance ./internal/model ./internal/observe
```

协议相关测试:

```bash
go test ./internal/upstream ./internal/response ./internal/convert
```

路由/能力相关测试:

```bash
go test ./internal/routing ./internal/configsync ./internal/capabilityspec ./internal/capabilityprofile
```

全量相关包测试:

```bash
go test ./internal/conformance ./internal/upstream ./internal/response ./internal/convert ./internal/routing ./internal/configsync ./internal/model ./internal/observe
```

## 9. 当前推进记录

| 日期 | 分支 | 变更 | 验收 |
|---|---|---|---|
| 2026-06-03 | main | PR11-C 请求侧 evidence 部分接线:convert path 记录 metadata/tags、non-function tools、协议外 reasoning 字段、Responses state 字段、unmodeled raw fields;修正 OpenAI extension preserve 与 Anthropic/Gemini native 字段不误报 | `go test ./internal/upstream -run 'TestRecordConvertStripDispositions|TestRequestParamPolicy'` |
| 2026-06-03 | main | PR11-C 补齐 RequestParamPolicy reject evidence:显式 `reject` 与 compatibility-disabled warning action 均记录 `FieldActionRejected`,不强制 rewrite | `go test ./internal/upstream -run 'TestRecordRequestParamPolicyDispositions|TestRecordConvertStripDispositions|TestRequestParamPolicy'`; `go test ./internal/upstream ./internal/convert ./internal/model ./internal/observe` |
| 2026-06-03 | main | PR11-D 响应侧 evidence 第一批:usage extraction/fallback、finish_reason normalize、SSE final usage、error normalize 记录 FieldDisposition | `go test ./internal/response -run 'TestExtractUsage.*Disposition|TestExtractUsage_NonStreaming|TestExtractUsage_NoUsageField|TestExtractUsageFromSSELine|TestNormalizeWithDisposition'`; `go test ./internal/response ./internal/dispatch ./internal/upstream ./internal/convert ./internal/model ./internal/observe` |
| 2026-06-03 | main | 并行补齐:最小 profile coverage conformance gate、StreamParserSession/StandardEvent + OpenAI Chat SSE session 骨架、response formatter 整体 FieldDisposition、RawBodyKind 最小关联 | `go test ./internal/conformance ./internal/model ./internal/streamsession ./internal/response ./internal/dispatch ./internal/upstream ./internal/convert ./internal/observe` |
| 2026-06-03 | main | Tool-call lifecycle 最小实现:OpenAI Chat StreamParserSession 累积 tool_call delta,完成时产出 completed ToolCall 或 InvalidToolCall 隔离事件 | `go test ./internal/model ./internal/streamsession` |
| 2026-06-03 | main | PR11-D SSE response evidence 第一批:流式 text/reasoning/tool/finish_reason/usage 提取记录 FieldDisposition;合成 final usage 记录 synthesized disposition;同字段同原因按请求去重避免事件膨胀 | `go test ./internal/response`; `go test ./internal/conformance ./internal/model ./internal/streamsession ./internal/response ./internal/dispatch ./internal/upstream ./internal/convert ./internal/observe` |
| 2026-06-03 | main | PR11-D vendor usage extras evidence 第一批:未知 usage scalar 保留 wire 原名;Gemini `usageMetadata` 展开字段记录原始 field path 与内部 key(`param`),说明这是协议解析产物而非通用能力字段 | `go test ./internal/response` |
| 2026-06-03 | main | StreamParserSession 协议广度第一批:新增 Anthropic Messages 与 Gemini Generate session parser 最小骨架,覆盖 text/reasoning/tool/usage/turn_done | `go test ./internal/model ./internal/streamsession` |
| 2026-06-03 | main | StreamParserSession 热路径第一批: `SSETransformWriter` 对 OpenAI-compatible/Azure/Doubao/Zhipu、Anthropic、Gemini parser 直接使用 StreamParserSession,并保留 id/object/model/output_index 元数据;新增测试证明 known parser 不再调用 legacy `ParseEvent` | `go test ./internal/model ./internal/streamsession ./internal/response` |
| 2026-06-03 | main | StreamParserSession 热路径第二批:新增 OpenAI Responses native session parser,保留 `NativeEventType` 以维持 Responses->Responses byte passthrough,并证明 native path 不再调用 legacy `ParseEvent` | `go test ./internal/model ./internal/streamsession ./internal/response` |

## 9.1 本阶段收尾范围

本阶段不再继续扩展新协议,先按当前主流路径收口:

- 已切热路径:OpenAI-compatible/Azure/Doubao/Zhipu、Anthropic Messages、Gemini Generate、OpenAI Responses native。
- 已建立证据链:请求侧 param policy/convert 第一批,响应侧 usage/error/formatter/SSE/vendor usage extras 第一批。
- 已建立证明链:profile coverage gate 最小实现 + conformance runner。
- 不在本阶段继续做:Cohere 等剩余协议 session、完整外置存储、admindebug 跳转、全部 response formatter 字段级 disposition。
- 收尾判据:当前已切路径测试全绿,文档明确剩余项,后续按独立 PR 继续,不在本轮扩大范围。

| 2026-06-03 | main | StreamParserSession 回归修复:补回跨协议流式 finish_reason canonical mapping(Anthropic end_turn/tool_use -> OpenAI stop/tool_calls, Gemini STOP+functionCall -> tool_calls),并为 Gemini terminal finishReason 合成 OpenAI `[DONE]`;新增防回归测试 | `go test ./internal/model ./internal/streamsession ./internal/response` |

## 10. 最终判据

这四项完成后,网关应满足:

```text
流式事件有统一 stateful 真相源;
tool call 有完整生命周期;
字段变化有 evidence;
协议声明有 fixture 证明;
OpenAI-compatible 不再靠口头兼容;
跨协议适配不再靠散落 if-else。
```

## 11. 保留 / 阻塞项(2026-06-03 收口决定)

收口评审后,以下两项**有意不做**并记录在此,避免被当成"遗漏"重复评估。两项都不是当前 bug,影响均不大,且各有明确的"该停在原地"理由。

### 11.1 P1:FieldDisposition 下沉到 converter/parser 返回值 —— 状态:保留(待排期)

**是什么问题**:设计层**双真相源 / DRY 违反**。`convert.StandardToX` 在代码里真正执行字段转换(reasoning→`$.thinking`、drop metadata、strip top_k…),而 `transport.go` 的 5 个手写函数(`recordConvertStripDispositions` / `recordOpenAIConvertDispositions` / `recordAnthropicConvertDispositions` / `recordGeminiConvertDispositions` / `recordRequestParamPolicyDispositions`,~240 行)**另起一张表照着抄一份镜像**。证据不是从转换器推导,是人手维护的平行声明。

- **定性**:设计问题(双真相源)为主,职责错位(证据该归转换层却在 HTTP 装配层生成)为次。**不是 correctness bug** —— 当前由 `internal/upstream/convert_strip_disposition_test.go` 逐字段钉住一致性。
- **不做的影响(低,埋雷型)**:
  - 静默漂移风险:改转换器忘了同步这张表 → FieldDisposition 与实际字节对不上 → 证据"说谎"(比没有证据更糟)。
  - 安全网强度 = 测试覆盖度:新增字段无配对 disposition 测试即出现静默缺口。
  - 覆盖天花板:手写表只认枚举过的字段,嵌套/新字段无证据。
- **做的收益**:转换器返回 `(body, []FieldDisposition, error)`、parser 返回 `ParsedResponse + []FieldDisposition`,执行转换处顺手出证据 → **结构上不可能漂移**;覆盖自动完整;transport 砍 ~240 行;把"字段处置必须有 evidence"从测试约束升级成结构保证。
- **做的风险**:签名级重构,爆炸半径 = 4 个转换器 + 13 个调用方 + parser 侧;**转换器在热路径**,改错 = 上游收到错 body(风险烈度远高于"证据漂移");大 diff 难原子审查。
- **为什么保留**:用高烈度热路径回归风险换低烈度整洁收益,不该塞进多任务会话尾部。
- **启动条件 / 做法**:单开计划模式,先定 `ConvertedBody{Body, []FieldDisposition}` 结构 + 13 个调用方迁移顺序 + 每步可回滚提交,再动手。

### 11.2 G4:清理 policy_filter legacy providercaps 残留 —— 状态:阻塞(等跨仓迁移 ratchet)

**是什么问题**:两套能力真相源并存。`policy_filter.go` 3 处 `providercaps.Get(providerID)`(`supportsInboundProtocol` / `paramCheckCaps` 等)是**旧的按 provider-ID 静态能力表**;binding 改造后能力真相已搬到**按 binding 的契约**(`capabilityprofile`/`bindingspec`)。

- **定性**:架构层"双真相源"气味,但**有干净的 defer 钩子接缝**(`providerHasCapabilityContract`)隔开新旧——有 binding 契约的 provider 走新 gate,无契约的才落回 providercaps 做 #54 fail-closed 兜底。两路**互斥**,运行时不产生冲突决策。**不是 bug**,是有意保留的 fail-closed 安全网。
- **影响(小)**:运行时正确性**无影响**;留着代价仅为 3 个调用点 + providercaps 包存活 + 轻微认知负担。
- **删早了的代价(高、回归)**:无契约 provider 丢能力准入 → 要么 fail-open(#54"custom provider 静默不支持 anthropic"复活),要么 fail-closed(custom provider 断路由)。
- **为什么阻塞**:这 3 处是无 binding 契约 provider 的唯一能力准入。需等 publisher 把**所有** provider(且每个 binding 都声明 capability contract)推成 binding 契约后才能安全删 —— 跨仓库单向 ratchet,gateway 单方做不了。
- **启动条件 / 做法**:加启动期断言统计"无契约 provider"数量,降到 0 即可一次性删掉 3 处 fallback + `providercaps` 包。属于**等信号的收尾动作**。
