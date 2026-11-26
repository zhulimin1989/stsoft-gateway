# responses -> chat 请求方向直译 spec（P2a）

> OpenAI Responses 入站（主要是 Codex 0.141）-> OpenAI Chat Completions 出站，**请求方向**。响应/流式见 `response-streaming-frozen.md`（不重写）。
>
> 现状是两段过 std：`decoder_responses.go`（Responses JSON -> `StandardRequest`）-> `ResponsesToOpenAIChat`（`convert/openai.go`，std -> chat，还复用 `StandardToOpenAI` 再把 `max_tokens` 改回来）。这条以现有 decoder + converter 为行为 oracle，目标是复刻当前 wire 行为，不按官方文档重新设计。shadow diff 要严格，非 intentional 必须 canonical JSON 等价。

## 0. 准入原则

`responses_to_chat` admission 默认放行。Bridge 只硬拒两项：

- `previous_response_id`：任何值都拒。chat-only 上游没有 Responses 服务端会话态/回放基建。
- `truncation: "auto"`：自动服务端裁窗无法由 chat bridge 兑现，静默 drop 会违背客户端意图。

`truncation: "disabled"` 和缺省都是 OpenAI no-op，放行，不记录 lossy disposition。

其他字段一律放行，由下游 translator drop/map，并且有损处理必须留下 `FieldDisposition`，不能隐藏在 admission：

- builtin/non-function tools（`namespace`、`web_search`、`web_search_preview`、`code_interpreter`、`file_search`、未来任何非 `function` type）放行，translator drop，记录 `builtin_tools_dropped`，并填 `DroppedBuiltinTools`。
- `store` 放行，作为 gateway-side hint；chat upstream 不转发，记录 `store_dropped`。
- `reasoning` 放行，映射到 chat-compatible `reasoning_effort`，记录 `reasoning_mapped`。
- `include` 或未来未建模 top-level 字段放行；convert path 丢弃时由 unmodeled field disposition 记录。

Planner gate 和 dispatch gate 必须共用 `internal/responsesadmit.Decide`。不要在 `protocol_strategy_enforce.go` 或 `dispatch.go` 复制一份准入规则。

## 1. 顶层字段映射

| Responses | -> Chat | 规则 |
|---|---|---|
| `model` | `model` | 路由覆盖为 upstream model |
| `max_output_tokens` | **`max_tokens`** | 不是 `max_completion_tokens`（与 anthropic->chat 相反）；为兼容 LiteLLM/GLM chat 接口，刻意输出 `max_tokens` |
| `temperature`/`top_p` | 同名 | presence-aware 透传 |
| `stream` | `stream` | true -> 强制 `stream_options.include_usage=true`（否则上游不返 usage，Codex 计费全零） |
| `tool_choice` | `tool_choice` | `{type:tool,name}` -> `{type:function,function:{name}}`；`any` -> `required`；`auto` 保留 |
| `parallel_tool_calls` | 同名 | 透传 |
| `text.format` | `response_format` | json_schema -> `{type:json_schema,json_schema:{name:"response",schema}}`；text -> 不发 |
| `reasoning`（`{effort}`） | `reasoning_effort` | 有 effort 直接用；只有 budget 用 `BudgetToEffort()` 换算；记录 `reasoning_mapped` |
| `instructions` | 首部 `system` message | prepend 到 messages 最前 |
| `user` | `user` | 透传 |
| `metadata`/`tags` | - | drop（不发上游，留观测） |
| `previous_response_id` | - | 任何值 -> 400 `responses_native_required` |
| `truncation:"auto"` | - | 400 `responses_native_required` |
| `truncation:"disabled"` / 缺省 | - | 放行 no-op，不转发，不记 disposition |
| `store` | - | 放行；不发上游；记录 `store_dropped` |

## 2. input 数组 -> chat messages

- string input -> 单条 `{role:"user",content:string}`。
- message / input_text / text / 空 type：role 经 `normalizeResponsesRole`（`developer` -> `system`）；content 字符串直接用；多 part：`input_text`/`output_text`/`text` -> `{type:text}`，`input_image`/`image_url` -> `{type:image_url,image_url:{url,detail}}`。
- `function_call`（批聚合）：连续多个 function_call item 合并为一条 assistant message 的 `tool_calls[]`，遇到非 function_call 类型先 flush。`id=call_id`（用 call_id，不是 item.id），`function.name=name`，`function.arguments`：null/空/空白 -> `"{}"`，JSON string 直接用，raw JSON object -> 原字符串。`call_id`/`name` 为空 -> 400。
- `function_call_output` -> `{role:"tool", tool_call_id:call_id, content:output}`；output 非字符串 -> `json.Marshal(string(output_bytes))` 包成字符串；空 -> `""`。
- reasoning item -> strip，记 `FieldDisposition{stripped, reasoning_item_not_forwardable}`，不生成 chat message。
- 不支持的 type -> 400 `unsupported_responses_item_type`。
- `input: null` -> 400 `ErrMissingInput`。

## 3. tools

- `type=function` + name -> `tools[].function`。
- builtin / non-function tools -> decoder 保留 Raw，admission 放行；translator 用 `filterFunctionTools` drop，只留下 function tools 发给 chat upstream；记录 `builtin_tools_dropped`，并填 `DroppedBuiltinTools`。
- Native passthrough（`openai_responses`）不走这个 drop。

## 4. 冻结行为（首版不许改）

1. `max_output_tokens` -> **`max_tokens`**（不是 `max_completion_tokens`）。
2. `stream=true` -> 强制注入 `stream_options.include_usage=true`（已有值则 merge）。
3. `function_call.call_id` -> chat `tool_calls[].id` 和 `tool_call_id`（不是 item.id）。
4. reasoning input item -> strip + decision。
5. `store` 在 Emulated 接受、不发上游、记录 `store_dropped`。
6. `previous_response_id` / `truncation:"auto"` -> 400；`truncation:"disabled"` -> no-op 放行。
7. builtin tools -> admission 放行，translator drop + disposition；不要重新改回 admission reject。

## 5. 必须保真清单（20 条精华）

1. input string -> user message。
2. message role：`developer` -> `system`；多 part input_text/input_image 展开。
3. function_call 批聚合成一条 assistant.tool_calls，遇非 function_call flush。
4. arguments null/空 -> `"{}"`。
5. function_call_output -> role:tool，非字符串 output 包成 JSON string。
6. reasoning item strip + decision。
7. instructions -> 首部 system。
8. `max_output_tokens` -> `max_tokens`。
9. stream=true -> `stream_options.include_usage=true`（merge 不覆盖）。
10. text.format -> response_format（json_schema 包 name:"response"）。
11. reasoning.effort -> reasoning_effort（无 effort 用 `BudgetToEffort`）。
12. tool_choice：tool -> function、any -> required。
13. builtin tools admission 放行，由 translator drop，记录 `builtin_tools_dropped`。
14. previous_response_id -> 400；不做 StateStore。
15. truncation 按值区分：`auto` -> 400；`disabled`/缺省 -> no-op。
16. store -> Emulated 接受、不发上游、记录 `store_dropped`。
17. include / future fields -> admission 默认放行，convert drop 时记 disposition。
18. planner/dispatch gates 都只能消费 `responsesadmit.Decide`。
19. response/status/usage/9 事件 envelope 属于响应方向，见 `response-streaming-frozen.md`。
20. Codex-shaped request with builtin tools must reach the chat bridge with builtin tools dropped and function tools preserved.

> 关键文件：`internal/responsesadmit/admission.go`（唯一 admission 策略）、`internal/routing/protocol_strategy_enforce.go`（planner gate adapter）、`internal/dispatch/dispatch.go`（dispatch gate adapter）、`internal/ingress/decoder_responses.go`（input/tools decode）、`internal/convert/openai.go`（`ResponsesToOpenAIChat`）、`internal/upstream/transport.go`（convert-path FieldDisposition）。
