# 响应 / 流式方向 —— FROZEN（保留，禁止在 bridge-v2 重写）

> **本次重构不碰这一层。** 它服务全部 6 通道的响应方向，不依赖 `StandardRequest`（吃的是 `StandardResponse` / `StandardStreamEvent`），所以删请求体 IR 与它无关。
>
> 列在这里是为了：① 让 P2 实现者知道「响应方向已经有人做好且焊死了 15 个修复，别重写」；② 万一将来真要重写流式，先读这份评估真实工作量。

## 架构（hub-and-spoke，N+M 不是 N×M）

```
上游 SSE 字节
  → streamsession.*Session.Feed → []model.StandardEvent     (4 个 parser: openai_chat / anthropic / gemini / openai_responses)
  → standardEventsToStreamEvents → []model.StandardStreamEvent
  → processStreamEvents (enrichStreamUsage / expandAnthropicEvents / state 更新)
  → formatter.FormatEvent(WithState)                         (4 个 formatter: anthropic / responses / openai / gemini)
  → 客户端 wire SSE
```

旁路：`sse_transport.go` 另有一条 `parseChunk → rc.InputTokens/...` 的**计费/观测侧路**，与 StandardEvent 无关（删 std 也不动它）。
快捷出口：`isNativeAnthropicSSEFrame` / `hasNativeResponsesEvent` 对同 wire native 上游直接 byte passthrough，绕过 converter（防双发）。

两层事件结构（都保留）：
- `model.StandardEvent`（standard_event.go）：session 层小词表。
- `model.StandardStreamEvent`（standard.go:805）：formatter 前更丰富事件（含 `Done`/`Role`/`OutputText`/`RedactedThinkingData`/`SignatureDelta`）。

## 跨协议 bridge 用到的两条流式格式化（保留）

- **chat SSE → anthropic SSE**：`message_start` → `content_block_start/delta/stop`（text_delta / thinking_delta / input_json_delta / signature_delta）→ `message_delta`(stop_reason+usage) → `message_stop`。块 key：text=`text:{OutputIndex}`、thinking=`thinking:{OutputIndex}`、tool=`tool_index:{tc.Index}`。
- **chat SSE → responses SSE**：9 事件 envelope（`response.created`→`in_progress`→`output_item.added(message)`→`content_part.added`→`output_text.delta`×N→`output_text.done`→`content_part.done`→`output_item.done`→`completed`）；function_call lifecycle（`output_item.added(in_progress)`→`function_call_arguments.delta`→`.done`→`output_item.done`）；reasoning item 在 tool/message 之前。

## 焊死在这层的 15 个对抗性修复（重写必复现，所以别重写）

| 标记 | 问题 | 修复点 |
|---|---|---|
| 2026-05-25 tool block key | 用 `tool:{ID}` 作 key，续帧 ID 空 → 双开 content_block_start → Claude CLI 崩 | 改用 `tool_index:{tc.Index}`（sse_converter.go:525-531） |
| M-63 | thinking 后 `signature_delta` 丢 → 下轮 Anthropic 400 | StandardStreamEvent.SignatureDelta + formatter signature_delta |
| task #99 | `redacted_thinking.data` 不透传 → multi-turn 断 | RedactedThinkingData + content_block_start type=redacted_thinking |
| B-01 (P-76) | Codex/openai-python≥1.40 缺 output_item.added/content_part.added → 丢 text delta | 9 事件 envelope（CreatedSent/InProgressSent/MessageStarted/ContentPartAdded） |
| PR-RM-C | 上游无 response.completed + synthetic usage 为 0 → Codex 4 次重试 | InjectFinalCompletedIfNeeded + ForceCompletedFrame EOF 兜底 |
| 2026-05-26 双发 | native responses 上游被解析后又重合成 → Codex 看到两遍 | hasNativeResponsesEvent passthrough + syncNativeResponsesPassthroughState |
| G6 | native /responses streaming 进 fallback parser → 计费全零 | parseOpenAIResponsesStreamChunk 专用解析器 |
| Phase-2 双层 usage | streaming 丢 cache/reasoning/modality token 细分 | openAIStreamChunkUsage/anthropicChunkUsage + SetTokenExtra 保留 vendor key |
| P-76 item_id | output_text.delta 缺 item_id+content_index → Codex "no active item" | stateful 路径补 item_id+content_index |
| task #107 | cross-protocol streaming tool calls 丢 arguments | FormatEventWithState + ResponsesSSEState.Tools 累积器 |
| task #102 | Anthropic wire input_tokens 含 cache 部分（违反协议） | anthropicWireUsage 减 cache_creation+cache_read |
| 2026-05-25 conformance | stop_reason/stop_sequence/cache_creation/service_tier 必须 always emit（缺则 SDK 崩） | 显式 always-emit + nil 默认 |

## response.id 策略（保留，不改 HMAC）

- 流式：`response.created/in_progress/...` 用上游 chat chunk 的 `id`（`event.ID` → `state.LastID`）。
- 非流式：用 `std.ID`（adapter 从上游响应解析）。
- 已验证 Codex 0.141 接受，**不改成 gateway HMAC 生成**（那是另一个产品决策，不混进删 IR）。
- 建议补一个 invariant 测试：`response.created.id == output_text.delta.response_id == response.completed.id == rc.ResponseID`。

> 关键文件（只读参考，勿在 bridge-v2 改）：`internal/response/{sse_converter.go,sse_transform.go,formatter_anthropic.go,formatter_responses.go,formatter_openai.go}`、`internal/streamsession/*`、`internal/upstream/sse_transport.go`。
