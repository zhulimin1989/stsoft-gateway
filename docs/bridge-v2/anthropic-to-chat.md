# anthropic → chat 请求方向直译 spec（P2b）

> Anthropic Messages 入站 → OpenAI Chat Completions 出站，**请求方向**。响应/流式见 `response-streaming-frozen.md`（不重写）。
>
> 现状：已有独立直译器 `internal/convert/bridges/anthropic_to_openai_chat.go`，body 翻译基本不过万能编码器。**P2b ≠ greenfield**，但**必须真断奶**：
> - 入口从 `AnthropicToOpenAIChat(std *model.StandardRequest, opts)` 改成 `TranslateRequest(raw []byte, opts)`；
> - 去掉内部为套 `ApplyOpenAIRequestParamPolicy` 而临时构造的 `model.StandardRequest`；
> - `internal/bridge/anthropicchat` 禁止 import `model.StandardRequest/StandardMessage/StandardTool`。
> - block-level helper（tool_choice / image / tool_use / tool_result / cache_control）可搬不可丢。

## 1. 顶层字段映射

| Anthropic | → Chat | 规则 | 证据 |
|---|---|---|---|
| `model` | `model` | 路由已定 upstream model 时覆盖 | bridges:241-246 |
| `max_tokens`(必填) | `max_completion_tokens` | 改名，**两者不能同时出现**（OpenAI 422）；不输出 `max_tokens` | bridges:192-195 |
| `temperature` | `temperature` | presence-aware 透传（入站上限 1.0，与 OpenAI 2.0 不对称，decoder 已校验） | decoder_anthropic:183-187 |
| `top_p` | `top_p` | presence-aware 透传 | bridges:175 |
| `top_k` | — | **400 拒绝**（Chat 无等价，不可静默丢） | bridges:261-263 |
| `stream` | `stream` | 透传；若 true 同时请求 `stream_options.include_usage=true` | |
| `stop_sequences` | `stop` | 数组改名 | decoder:106 / bridges:179 |
| `tools` | `tools`(function) | 只允许 function；非 function → 400；`input_schema`→`function.parameters`；tool 名**不 sanitize**（与 StandardToAnthropic 不同） | bridges:590-605 |
| `tool_choice` | `tool_choice` | 见 §3 | bridges:607-638 |
| `output_config` | `response_format` | 见 §4 | bridges:641-675 |
| `metadata.user_id` | `user` | 仅 user_id；metadata 有其他 key → **400** | bridges:677-693 |
| `thinking` | — | **400 拒绝**（不静默丢） | bridges:249-251 |
| `stream_options` | — | **400**（decoder 层就拒） | decoder_anthropic:55-63 |
| `mcp_servers`/`service_tier`/`container`/`context_management` | — | **400**（高风险，不透传） | bridges:228-238 |
| `tags`/`safety_settings`/`gemini_native_tools`/`reasoning`/`thinking_budget` | — | **400** | bridges:248-272 |
| `cache_control`（顶层/block/tool） | — | **strip + 记 decision**（Chat 无 per-block cache breakpoint，不乱映射） | |

## 2. messages 拆分（直译里最易错的地方）

Anthropic 一个 turn 的 content 数组混 text/image/tool_use/tool_result；Chat 是 message+tool_calls+`role:tool`。**不能一条 Anthropic message 对一条 Chat message**。

- **user**：连续 text/image 合并到一个 user message 的 content（无图时 content 为 string，多 text 用 `"\n"` 拼；有图时为 content parts 数组）。遇到 `tool_result` 先 flush 当前 user message，每个 tool_result 拆成独立 `{role:"tool", tool_call_id:tool_use_id, content:...}`，之后还有 text/image 再开新 user message。
  - image：base64 source → `data:<media_type>;base64,<data>`；url source → url。image block 只允许在 user，出现在 assistant → 400。
- **assistant**：text 合并到 `content`（空则 content=nil）；每个 `tool_use` → `tool_calls[]`（`id=block.id`，`function.name=block.name`，`function.arguments=canonicalJSON(input)`，input 为 null/空 → `"{}"`，input 必须是 object 否则 400）。其他 type（thinking 等）→ 400。
- **system**：合并为首部 `system` message（多 text 用 `"\n"` 拼）；含非 text block → 400。

### tool lifecycle 校验（全是 400，不是静默丢）

- assistant `tool_use` 后下一条必须是含 `tool_result` 的 user message，否则 `anthropic_bridge_tool_loop_interrupted`（bridges:277-279）
- `tool_result` 必须是 user content 的**前缀**，非前缀 → 400（bridges:341-348）
- `tool_result.tool_use_id` 必须匹配 pending id，否则 `anthropic_bridge_tool_result_orphan`（bridges:389-393）
- 重复 tool_use id → 400（bridges:438-440）
- assistant tool_use 没有匹配 tool_result 就结束 → 400（bridges:150）
- tool_result content 含非 text block → 400（bridges:579-582）

## 3. tool_choice 映射

| Anthropic `type` | Chat |
|---|---|
| `auto` | `"auto"` |
| `none` | `"none"` |
| `any` | `"required"`（注意：是 required 不是 "any"） |
| `tool`(+name) | `{"type":"function","function":{"name":...}}` |
| 其他 | 400 `unsupported_tool_choice` |
| 空 | 不输出 |

## 4. output_config → response_format

- 已是 OpenAI 形（含 `type`）→ 透传
- `{format:{type:"text"}}` → 不输出（nil）
- `{format:{type:"json_schema",schema}}` → `{"type":"json_schema","json_schema":{"name":"response","schema":{...}}}`
- 其他 → 400

## 5. 冻结行为（首版不许改，想改走 intentional-diff）

1. **`tool_result` 必须是 user content 前缀**（不支持 `text + tool_result + text` 任意混排）。
2. **多 text 用 `"\n"` 拼**（不是 `"\n\n"`）。
3. `max_tokens` → `max_completion_tokens`（不是反过来；与 responses→chat 相反，注意）。

## 6. 必须保真清单（最易丢/最易错）

1. `max_tokens`→`max_completion_tokens`，且两者不同时出现。
2. `top_k`/`thinking`/`mcp_servers` 等是 **400 拒绝**，不是静默丢（客户端要拿到报错）。
3. tool lifecycle 五条校验全保留（见 §2）。
4. `tool_use.input` 为 null/空 → arguments=`"{}"`，不是 omit/`""`。
5. `metadata` 有 user_id 以外 key → 400。
6. tool_choice：`any`→`required`，named tool 形状转换。
7. output_config json_schema 需包 `{type,json_schema:{name:"response",schema}}`。
8. cache_control：strip + decision，绝不乱转。
9. system / 多 text 的 `"\n"` 合并、user turn 的 text+tool_result+text 拆成 user→tool→user。

> 关键文件：`internal/convert/bridges/anthropic_to_openai_chat.go`（核心，搬 helper）、`internal/ingress/decoder_anthropic.go`（入站校验 + tools 规范化）。
