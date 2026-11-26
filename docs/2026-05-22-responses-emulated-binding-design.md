# Responses Emulated Binding 设计文档

日期: 2026-05-22
作者: 主 session (Task #4 of #4-#8)
状态: 实施中 — 六决策点已审批 (2026-05-22), 范围因 §0 现状盘点大幅收敛

## 0. 现状盘点 (2026-05-22, 在 §1 草拟后追加)

**先写在最前面避免读者按原范围误判工作量**:

文档原版 §1-§10 是基于"emulated 这层翻译还不存在,要从头建"假设。深入读
`internal/response/formatter_responses.go` 注释和 `internal/dispatch/dispatch.go:776-779`
后发现现状已经覆盖大部分:

| 设计文档说要做 | 实际现状 | 状态 |
|---|---|---|
| Responses request → StandardRequest | `internal/ingress/decoder_responses.go` 已实现 | ✓ |
| StandardRequest → Chat / Anthropic body | `convert.StandardToOpenAI/Anthropic/Gemini` 已实现 | ✓ |
| Chat response → Responses output | `response.ResponsesFormatter.FormatResponse` 已实现 | ✓ |
| 流式 Chat chunks → Responses events | `ResponsesFormatter.FormatEventWithState` + `ResponsesSSEState`, 含 tool_call multi-delta 累加 (task #107 修过 LiteLLM #25321) | ✓ |
| session affinity (previous_response_id) | `runtime.ResponseStore` Redis Hash, task #103 | ✓ |
| ResponsesMode 枚举 + dispatch 分发 | `model.ResponsesModeCompatible` / `NativePassthrough` 已存在, dispatch.go:776-779 按 ResolvedApiType 自动分流 | ✓ |
| e2e 覆盖 (16 case 矩阵) | `internal/e2e/responses_e2e_test.go` 已有 19 个 case (OpenAI/Anthropic/Gemini × 非流式/流式/usage 注入/tools/streaming tools/JSON mode/vision) | ✓ |

**emulated 这条路 == 现有 Compatible mode**, 只是没有 "emulated" 这个名字。
给任意 provider 配 `ApiTypes=["openai"]` 或 `["anthropic"]`, 客户端发 /v1/responses
就自动走 Compatible → 翻译给上游 → ResponsesFormatter 翻回 Responses 输出。

### 真实剩余缺口 (2-3 项)

1. **reasoning_content 非流式翻译**: `FormatResponse` 没读 `StandardMessage.ReasoningContent`,
   DeepSeek/o1 在 Compatible 路径非流式响应里 reasoning 段被丢。**已在本 PR commit
   `c520956` 修复** (formatter_responses.go + 5 个 unit test)。

2. **built-in tools silent drop 显式化**: decoder 早就 silent skip 了
   `type != function` 的 tools, 但没记录到观测面, 运维不知道 "客户依赖 web_search
   但我们吞了"。**已在本 PR commit `a0f0090` 修复** (rc.Hints.DroppedBuiltinTools
   字段 + slog.Warn 一次 + 2 个 unit test)。

3. **预存量 bug**: `StandardToOpenAI` 注释说要 silent drop Responses stateful
   字段 (PreviousResponseID/Store/Truncation), 但实现没显式 drop。**已在本 PR
   commit `898278d` 修复**。

### 撤销的 Task 范围

- **Task #6 (Anthropic ↔ Responses 双向翻译)**: 现状已完整覆盖, 撤销
- **Task #7 (streaming state machine)**: `ResponsesFormatter.FormatEventWithState`
  + `ResponsesSSEState` 完整覆盖含 tool_call 多 delta 累加, 撤销
- **Task #8 (binding 注册 + 集成 + E2E)**: 19 个 e2e case 已覆盖,
  `openai_responses_emulated` 新 binding 命名经评估**不引入**(决策 §3.1 之前
  推荐做, 但盘点后看到现状 Compatible mode 已经在按 ApiTypes 自动分流, 引入
  新命名等于重复语义, 增加心智无新行为), 撤销

### 实际工作量

原估 4-6 周(从头建), 现估 **3-5 天**(补缺 + 文档同步), 实际花费 1 个主 session。

### 六个决策点的最终去向

| ID | 决策内容 | 当前实施状态 |
|---|---|---|
| 3.1 | 新 api_type `openai_responses_emulated` | **决议撤销** — 现状 Compatible mode 已按 ApiTypes 自动分流, 不引入新命名 |
| 3.2 | enforceResponsesContract 加 Emulated 枚举 | **决议撤销** — Compatible 已经放行非 Native 路径, ResponsesMode 二态够用 |
| 3.3 | previous_response_id 处理 | 现有 ResponseStore (task #103) 已实现, **无需改动** |
| 3.4 | strict 检查粒度 | 现有 `GATEWAY_RESPONSES_COMPATIBLE_STRICT` env 已实现 |
| 3.5 | built-in tools silent drop + 落 attrs | **已实现** (本 PR a0f0090) |
| 3.6 | reasoning 字段映射 | **流式已实现** (sse_converter.go), **非流式已实现** (本 PR c520956) |

---

## 1. 背景

### 1.1 触发场景

codex CLI 强制走 `POST /v1/responses` (OpenAI Responses API),但生产环境的上游不总是支持 Responses:

- sub2api 这类中转层只暴露 `/v1/chat/completions`
- 直连 Anthropic / Gemini / DeepSeek / Qwen / Kimi 等只有自家协议
- 部分 OpenAI 兼容厂商没跟进 Responses

PR-22AN 已经做了一支 Native passthrough (api_type=`openai_responses` → 原样透传给真 Responses 上游),但**只解决了上游也是 Responses Native 的那一支**。客户端用 codex CLI + 上游是 Chat/Anthropic 的组合现在无解:

- Native binding (api_type=`openai_responses`): 透传给 `/v1/responses` 上游 — 需要上游支持
- Compatible (其他 binding): non-strict 模式下 silent drop stateful 字段调用上游 — 上下文丢失,客户端"模型失忆"
- Strict (`GATEWAY_RESPONSES_COMPATIBLE_STRICT=true`): 直接 400 `responses_native_required` — fail-closed 保护

业务诉求是: **客户端无脑用 Responses 协议,后端任意 OpenAI Chat 兼容 / Anthropic 兼容上游都能跑通**。这就是 Emulated binding 要解决的问题。

### 1.2 定位对比

| 系统 | Native passthrough | stateful 跨 provider 翻译 | 对话历史存储 |
|---|---|---|---|
| 网关 (现状) | ✓ openai_responses | ✗ (Compatible silent drop) | ✗ |
| **网关 (本设计后)** | ✓ openai_responses | **✓ openai_responses_emulated** | **✗ (ResponseStore session affinity 替代)** |
| LiteLLM | ✓ | ✓ (response_id 编码元数据,半 stateful) | 可选 S3 |
| OpenRouter | ✓ | ✗ (要求客户端传完整历史) | ✗ |
| sub2api | ✓ | ✓ (apicompat 协议翻译) | ✗ (上游 / 客户端自管) |

**本设计跟 sub2api 路径基本一致**: 协议翻译 + session affinity + 不存对话内容。sub2api 不存历史是因为它假定客户端会在 input 数组里塞完整对话 (codex CLI 实际行为),网关沿用同样假定。

### 1.3 跟现有架构边界对齐

按 memory `feedback_gateway_no_business_subsystem`: "gateway 只出事实事件;留存/审计/RBAC/tenant/SubjectLabels 这类业务面交给下游消费方"。

- 协议翻译 = 数据面变换 → **gateway 该做**
- 对话历史存储 = 业务面对话管理 → **gateway 不做**
- session affinity (response_id → upstream key 粘性) = 数据面路由 → **gateway 该做** (ResponseStore 已经有)

所以 Emulated binding **只多做协议翻译那一层**,业务边界不破。

## 2. 跟 Native passthrough 的关系

```
                       inbound /v1/responses
                                ↓
                    planner.resolveBinding
                                ↓
                    plan.ResolvedApiType
                  ┌─────────────┼─────────────┐
                  ↓             ↓             ↓
        openai_responses  openai_responses_   其他 binding
            (Native)         emulated         (openai / anthropic)
                  │             │             │
              原样透传      翻 body + SSE   silent drop stateful
            上游 Responses  上游 Chat/Ant   strict env=true → 400
              不进 convert    走 convert    走 convert (无 stateful 字段)
```

三条路在 dispatch 层并存,由 `enforceResponsesContract` 分发。

## 3. 六个核心决策点

> 这六条是本文档的"待审批"项。用户审完通过即固化为实现约束。

### 3.1 binding 命名

**选择: 新增 api_type `openai_responses_emulated`**

备选: 给现有 binding 加 `EmulatesResponses=true` flag。否决理由:
- 同一个 provider 不会既支持 Native 又需要 emulated (二者矛盾: 既支持 Responses 就用 Native,不支持才需要 emulated)
- emulated 跟 Native 的 outbound 形态完全不同 (一个是 `/v1/responses`,一个是 `/v1/chat/completions` 或 `/v1/messages`),用同一个 binding 加 flag 会让 planner / executor 处处分支判断
- 现有 multi-binding 体系 (PR-22AN) 就是为了让 ApiTypes 数组承载这类语义差异

新 api_type 注册路径:
- `internal/providerprofile/builtin_openai_responses_emulated.go`
- `Profile{InboundPathPrefixes: ["/v1/responses"], OutboundPathPrefix: "", DefaultAuthType: "bearer"}`
- `OutboundPathPrefix=""` 因为 emulated 的 outbound URL 取决于 *下游 binding* (Chat 是 `/v1/chat/completions`,Anthropic 是 `/v1/messages`),由 emulated 内部逻辑动态选

### 3.2 enforceResponsesContract 放行

**选择: 加新 ResponsesMode 枚举 `Emulated`,显式豁免 strict 检查**

```go
// model/standard.go (扩展)
const (
    ResponsesModeCompatible       ResponsesMode = "compatible"        // 现有
    ResponsesModeNativePassthrough ResponsesMode = "native_passthrough" // 现有
    ResponsesModeEmulated         ResponsesMode = "emulated"          // 新增
)

// dispatch.go enforceResponsesContract (扩展)
switch plan.ResolvedApiType {
case "openai_responses":
    rc.ResponsesMode = model.ResponsesModeNativePassthrough
    return nil
case "openai_responses_emulated":
    rc.ResponsesMode = model.ResponsesModeEmulated
    return nil  // 放行所有 stateful 字段,转交 convert 层处理
}
// fallthrough: 其他 binding 走 Compatible (现有逻辑)
```

strict env `GATEWAY_RESPONSES_COMPATIBLE_STRICT=true` **仍对 Compatible 生效**,仅对 Emulated 显式豁免。理由: strict 是给"语义不可恢复"的 fallback 路径兜底,emulated 是"语义已经在 convert 层处理过"的明确路径,不属于 fallback 风险面。

### 3.3 previous_response_id 处理

**选择: ResponseStore 沿用,emulated 路径生成独立命名空间 response_id**

```
Native binding 的 response_id  : 上游 OpenAI 真身返回 "resp_xxx"   (gateway 不动)
Emulated binding 的 response_id: gateway 自己生成 "resp_emu_xxx"  (24 字节随机)
```

理由:
- 上游 Chat / Anthropic 返回的 ID 是 `chatcmpl_xxx` / `msg_xxx`,直接当 response_id 给客户端会让客户端拿这个 ID 调 OpenAI /v1/responses/{id} 时被认为是非法 ID
- emulated 的 response_id 是网关私有命名空间,必须能跟 Native 的 OpenAI 真身 ID 区分,否则客户端混用 (一次 Native 一次 Emulated) 会把 affinity 串错
- 前缀 `resp_emu_` 让 ResponseStore lookup 时一眼分流: `strings.HasPrefix(id, "resp_emu_")` → 走 emulated 路径

ResponseStore 字段无需改:
- `ResponseAffinity{ProviderID, AccountID, KeyID, UpstreamModel}` 已经携带定位 emulated 上游所需的所有信息
- 同一个 affinity hash 同时服务 Native 和 Emulated,key 命名空间隔离即可

下游 body 处理:
- 上游 Chat 的 body 里 `previous_response_id` 字段 silent drop (Chat 协议不认)
- 上游 Anthropic 的 body 里同样 silent drop
- 客户端继续靠"input 数组里塞完整历史" + "affinity 粘回同一上游 key 拿 prompt cache"双重保障来续上下文

### 3.4 strict 检查粒度

**选择: env 全局保留,emulated binding 显式豁免**

`GATEWAY_RESPONSES_COMPATIBLE_STRICT=true` 仍然对 Compatible 模式生效 (3.2 已说明)。无需新 env,无需 per-binding 配置。

### 3.5 built-in tools 处理

**选择: silent drop + slog.Warn 一次 + RequestEvent.attrs.dropped_builtin_tools 记录**

```
Responses request 携带 tools = [
  {type: "function", name: "..."},        ← 保留,翻译给下游
  {type: "web_search_preview"},           ← drop
  {type: "code_interpreter"},             ← drop
  {type: "file_search", ...},             ← drop
]
```

处理逻辑:
- convert 层把 `type == "function"` 的 tool 翻译给下游 Chat / Anthropic
- 其他 type 收集到 `rc.Hints.DroppedBuiltinTools []string` 字段 (新增)
- 一次 `slog.Warn("responses_emulated: built-in tools dropped", "request_id", rc.RequestID, "dropped_types", ...)`
- RequestEvent 落 `attrs.dropped_builtin_tools = ["web_search_preview", "code_interpreter"]` 方便对账

理由:
- 直接 400 会卡死客户端 — codex CLI 默认带 `code_interpreter` 工具,如果 400 就用不了
- silent drop 跟 OpenRouter 行为一致,客户端拿不到 web 搜索结果会知道是上游能力问题
- 落 attrs 让运营能查"是不是因为 drop 了关键工具导致响应质量降"

### 3.6 reasoning 字段映射

**选择: 双向对称映射,reasoning_content (Chat) ↔ thinking (Anthropic) ↔ reasoning summary (Responses)**

| 来源 | 字段 | 翻译成 Responses |
|---|---|---|
| Chat (DeepSeek/o1) non-stream | `choices[0].message.reasoning_content` | `output[].type="reasoning", summary=[{type:"summary_text", text}]` |
| Chat (DeepSeek/o1) stream | `delta.reasoning_content` | `response.reasoning_summary_text.delta` event |
| Anthropic non-stream | `content[].type="thinking", thinking="..."` | 同上 |
| Anthropic stream | `content_block_delta.delta.type="thinking_delta"` | 同上 |

反向 (Responses → Chat/Anthropic):
| Responses 字段 | Chat | Anthropic |
|---|---|---|
| `reasoning.effort = "high"` | `reasoning_effort = "high"` (透传) | `thinking = {type: "enabled", budget_tokens: ...}` |
| `reasoning.summary` 输入项 | drop (输入侧 Chat 无对应字段) | drop (Anthropic 接收侧靠 messages 角色推断) |
| Responses request `include = ["reasoning.encrypted_content"]` | drop (Chat 无 encrypted_content 概念) | drop |

`budget_tokens` 默认值: effort=low→1024, medium→4096, high→16384, xhigh→32768 (沿用 OpenAI 公开映射)。

## 4. 互斥关系

**同一 provider 的 `ApiTypes` 数组不允许同时含 `openai_responses` 和 `openai_responses_emulated`**。

校验:
- `cmd/gateway/provider_validate.go` strict 模式启动检查
- panic message: `provider {id} declares both openai_responses (native) and openai_responses_emulated; pick one — native is for upstreams that natively support /v1/responses, emulated is for Chat/Anthropic upstreams`
- non-strict: warn + 把 emulated 静默从 ApiTypes 里剔除 (保守降级,native 优先)

理由 (跟 3.1 同源): 既然上游能 Native passthrough 就没必要 emulated,反过来也成立。两个都声明等于配置冲突。

## 5. 数据流图

### 5.1 矩阵格子 A: Responses → Chat (请求侧)

```
codex CLI                  gateway                          OpenAI Chat 上游
═══════════════════════════════════════════════════════════════════════════
POST /v1/responses    ─→ ingress.decoder_responses
{ model, input,            ↓
  reasoning.effort,      → rc.Std (StandardRequest)
  tools, store,            ↓
  previous_response_id } → planner.Plan
                           ↓ binding = openai_responses_emulated
                         → dispatch.enforceResponsesContract → mode=Emulated
                           ↓
                         → ResponseStore.Get(previous_response_id)
                           ↓ 命中 → 强制粘到 (provider, key); 不命中 → 正常负载均衡
                           ↓
                         → convert.StandardToOpenAI (复用现有)
                           + emulated 特殊处理:
                             - previous_response_id  drop (字段)
                             - store=true             drop
                             - tools[type!=function] drop + 记 rc.Hints
                             - reasoning.effort      → reasoning_effort
                           ↓
                         → upstream.Adapter (OpenAI Chat)
                           ↓
                          POST /v1/chat/completions  ──────→
```

### 5.2 矩阵格子 B: Chat → Responses (响应侧, 非流式)

```
                          gateway                                    OpenAI Chat 上游
═══════════════════════════════════════════════════════════════════════════════════
                         convert.ChatToResponses                ←── chat.completion JSON
                          ↓ output 数组组装:                       { choices[0].message:
                            - reasoning_content → reasoning            { content, tool_calls,
                            - content           → message                reasoning_content } }
                            - tool_calls        → function_call
                          ↓
                         generateEmulatedResponseID() = "resp_emu_xxx"
                          ↓
                         ResponseStore.Put(resp_emu_xxx, affinity)
                          ↓
codex CLI         ←──── ResponsesResponse JSON
{ id: "resp_emu_xxx",     { id, object: "response", model,
  output, usage }            output: [...], usage }
```

### 5.3 矩阵格子 C: Chat chunks → Responses events (流式)

State machine,参照 sub2api `apicompat/chatcompletions_responses_bridge.go:442-606`:

| Chat chunk 输入 | 触发的 Responses event |
|---|---|
| 首 chunk | `response.created` (含 id=resp_emu_xxx, status=in_progress) |
| 首 `delta.content` | `response.output_item.added` (type=message) + `response.output_text.delta` |
| 后续 `delta.content` | `response.output_text.delta` |
| `delta.reasoning_content` | `response.reasoning_summary_text.delta` (output_index=0, summary_index=0) |
| 首 `delta.tool_calls[i]` | `response.output_item.added` (type=function_call, output_index=i+1) |
| `delta.tool_calls[i].function.arguments` (each) | `response.function_call_arguments.delta` (call_id, name) |
| `finish_reason != null` (last chunk) | `response.output_text.done` + `response.output_item.done` + `response.completed` (含 usage, incomplete_details if finish=length) |

关键不变量:
- `sequence_number` 全局递增,跨所有事件类型
- `output_index`: message=0, 第 N 个 tool_call=N
- `content_index` 在 message 内 content parts 之间递增 (一般稳定为 0)
- 多 chunk 的 tool_call.arguments 字段在 state.ToolCalls[idx] 里累加
- `finish_reason="length"` → status="incomplete" + incomplete_details.reason="max_output_tokens"
- 末尾 ResponseStore.Put(resp_emu_xxx, affinity) 在 `response.completed` 之后

### 5.4 矩阵格子 D: Responses ↔ Anthropic

请求侧 (Responses → Anthropic Messages):
- input 数组 → messages (role + content blocks)
- instructions → system block
- tools (type=function) → tools (Anthropic schema)
- reasoning.effort → thinking={type:"enabled", budget_tokens:映射值}
- max_output_tokens → max_tokens (Anthropic 必填,缺省用 `convert.DefaultTransitionalAnthropicMaxTokens`)
- 单边字段 silent drop: ParallelToolCalls / Seed / FrequencyPenalty / PresencePenalty / StreamOptions / Stop

响应侧 (Anthropic Messages → Responses):
- content[type=text] → output[type=message, content=[output_text]]
- content[type=thinking] → output[type=reasoning, summary=[summary_text]]
- content[type=tool_use] → output[type=function_call, call_id, name, arguments]
- stop_reason="max_tokens" → status="incomplete", incomplete_details.reason="max_output_tokens"

流式 (Anthropic SSE → Responses events):
| Anthropic SSE | Responses event |
|---|---|
| `message_start` | `response.created` |
| `content_block_start` (text) | `response.output_item.added` (message) |
| `content_block_delta` (text_delta) | `response.output_text.delta` |
| `content_block_start` (thinking) | `response.output_item.added` (reasoning) |
| `content_block_delta` (thinking_delta) | `response.reasoning_summary_text.delta` |
| `content_block_start` (tool_use) | `response.output_item.added` (function_call) |
| `content_block_delta` (input_json_delta) | `response.function_call_arguments.delta` |
| `content_block_stop` | `response.output_item.done` |
| `message_delta` + `message_stop` | `response.completed` |

## 6. 失败模式 / 反面清单

1. **强行支持 server-side tools (web_search / code_interpreter / file_search)** — 不做。silent drop + Warn + attrs 记录。客户端会感受到能力缺失但跑得通。
2. **emulated 跨到 Native binding fallback** — 不做。Native / Emulated 的 response_id 命名空间分离,ResponseStore lookup 用前缀分流,跨命名空间自动不命中。
3. **多个 emulated key 共享 affinity** — 不做。affinity 是 key 级别,跟 Native 一致。
4. **伪造 OpenAI 真身 response_id 给客户端** — 不做。emulated 用 `resp_emu_` 前缀显式区分。
5. **store=true 真存对话内容** — 不做。silent drop。客户端拿 response_id 续轮靠 affinity 路由回同一 key + 客户端自传 input 数组,不靠服务端 stored 状态。
6. **同时声明 openai_responses + openai_responses_emulated** — strict 启动拒绝;non-strict warn + 剔除 emulated。
7. **emulated SSE 跟 Native 透传 SSE 混淆** — transport 层按 plan.ResolvedApiType 分流;emulated 走 ChatToResponsesStreamState,Native 透传上游 SSE。
8. **tool_call.id 冲突** — 直接用上游真实的 tool_call.id 当 Responses call_id。如果上游不给 (DeepSeek 某些版本),用 `call_<8字节随机>` 兜底。
9. **`/v1/responses/{id}` GET (retrieve) / DELETE / `/{id}/input_items` 端点** — 第一版不支持。返回 501 `not_implemented_for_emulated`。不在 codex CLI 核心路径,延后再做。
10. **image input** — 检查下游 capability (Chat 支持 image_url / Anthropic 支持 source.base64);上游不支持就 400 `unsupported_capability`,不要伪装翻译。
11. **audio / file input** — 同 10。一律 400 unsupported_capability。
12. **background mode (`background: true`)** — 不支持。silent drop + warn。
13. **encrypted_content (`include=["reasoning.encrypted_content"]`)** — drop。下游 Chat / Anthropic 都没这个概念,客户端如果依赖 → 上下文确实丢失,但比假装翻译给假数据安全。
14. **client retry 拿到同一 emulated response_id 重复 Put** — ResponseStore.Put 仍用 SET 覆盖语义 (跟 Native 一致);幂等性由客户端 idempotency-key 上层保证。
15. **convert 错误 (上游返回的 JSON 不符合协议) 时的处理** — 抛 500 `upstream_response_parse_failed`,不要伪造空 Responses 返回给客户端。

## 7. 测试矩阵

### 7.1 单元 (per file, TDD 先于实现)

| 测试文件 | 覆盖矩阵 |
|---|---|
| `convert/responses_to_chat_test.go` | stateless / +reasoning / +tools / +image / built-in tools drop / previous_response_id drop |
| `convert/chat_to_responses_test.go` | 同上反向 (非流式响应) |
| `convert/responses_to_anthropic_test.go` | content 多态 / system 多态 / thinking / tool_use / max_tokens 默认 |
| `convert/anthropic_to_responses_test.go` | 同上反向 |
| `convert/sse_chat_to_responses_test.go` | tools_only / reasoning_only / mixed / finish_length / finish_stop / 多 tool 并发 (6 case) |
| `convert/sse_anthropic_to_responses_test.go` | text / thinking / tool_use / mixed / stop reason (5 case) |
| `dispatch/responses_contract_test.go` (扩展) | emulated binding 放行 stateful;strict env 对 emulated 失效;native/compatible 不受影响 |
| `providerprofile/builtin_openai_responses_emulated_test.go` | profile 注册 + InboundPathPrefix / DefaultAuthType |
| `cmd/gateway/provider_validate_test.go` (扩展) | native + emulated 互斥 panic;只声明一个不 panic |

测试 fixture 按 memory `feedback_per_vendor_realistic_test_bodies` 要求,每个 vendor 单独 fixture (真实 wire shape):
- `testdata/codex_cli_responses_request_stateless.json`
- `testdata/codex_cli_responses_request_with_tools.json`
- `testdata/openai_chat_completion_with_tool_calls.json`
- `testdata/deepseek_chat_completion_with_reasoning.json` (reasoning_content 字段)
- `testdata/anthropic_messages_response_with_thinking.json`

### 7.2 集成 (gateway in-process + mock upstream)

`internal/e2e/responses_emulated_e2e_test.go`:
- 起 mock Chat upstream + mock Anthropic upstream
- 通过 gateway 完整 dispatch chain 发 /v1/responses
- 验证 4 关键 case (非流式 × 流式) × (Chat × Anthropic) = 4 case

### 7.3 E2E shell (真客户端 + 真 mock 上游)

`scripts/integration_e2e/responses_emulated_e2e.sh`:
- 用 openai Python SDK 模拟 codex CLI 发 Responses 请求
- 矩阵: (Chat 上游 × Anthropic 上游) × (stream=true × false) × (tools=有 × 无) × (reasoning=有 × 无) = 16 case
- **至少 4 关键 case 必跑**:
  1. Chat 上游 + stream=true + tools + reasoning
  2. Chat 上游 + stream=false + tools (codex 多轮典型)
  3. Anthropic 上游 + stream=true + reasoning (Claude thinking)
  4. Anthropic 上游 + stream=false + tools

## 8. Rollout

### 8.1 灰度策略

阶段 1: 单 provider 配 emulated binding 在本地 + staging 跑通,验证 16 case 矩阵 ≥ 12 case 通过。

阶段 2: 生产单 provider (低流量,如内部测试用账号) 配 emulated,跑 1 周观测。

阶段 3: 扩到外部客户的 codex 流量上游。

### 8.2 Monitoring (新增 metrics)

- `responses_emulated_request_total{outbound_proto="chat|anthropic", stream="true|false"}`
- `responses_emulated_dropped_builtin_tools_total{tool_type}` — 看哪些客户端依赖被 drop 的工具
- `responses_emulated_session_affinity_hit_total` — affinity 命中率
- `responses_emulated_convert_error_total{stage="request|response|stream"}` — 翻译失败

告警: emulated dispatch error rate > 1%(5min 窗口) → P2。

### 8.3 文档

- CLAUDE.md "支持的 Provider" 表加 `openai_responses_emulated` 行
- `docs/关键文档/provider协议.md` 增加 emulated binding 配置示例
- Operator runbook (新建): 客户端用 codex CLI 接 Anthropic 上游的完整配置步骤

## 9. YAGNI (本版本不做)

1. 跨实例 emulated response_id 中央化生成 — 当前 24 字节随机碰撞概率可忽略,无需中央 ID generator
2. `/v1/responses/{id}/input_items` 反向查询端点 — 不在 codex CLI 核心路径
3. emulated 对 OpenAI 特殊工具 (local_shell / mcp 等) 的语义保留 — 全部归到 built-in tools drop 桶
4. 多步 reasoning 的语义聚合 — delta 直接累加成一段 summary_text,不做分段切割
5. emulated 跟 Native 的 response_id 跨命名空间互转 — 客户端混用 = 行为未定义,文档明示不支持
6. emulated 模式下的 prompt cache 优化 — 沿用上游 cache 行为,不在 gateway 层主动 cache

## 10. 任务分解 (本设计的 Task A-E)

| ID | 名称 | 工作量估计 | 阻塞依赖 | 状态 |
|---|---|---|---|---|
| A | 本设计文档 + 测试用例清单 | 1d | - | **审批中** |
| B | convert: Chat ↔ Responses 双向 (请求 + 非流式响应) | 1-2 周 | A 通过 | pending |
| C | convert: Anthropic ↔ Responses 双向 (请求 + 非流式响应) | 1-2 周 | A 通过 | pending |
| D | streaming state machine (Chat chunks / Anthropic SSE → Responses events) | 1 周 | A 通过 | pending |
| E | 集成 (binding 注册 + dispatch 放行 + provider_validate 互斥 + E2E 矩阵) | 1 周 | B & C & D | pending |

总计 4-6 周,跟 sub2api/apicompat 同款能力的实现规模一致 (apicompat 是 ~2000 行 Go + 测试)。

## 11. 参考实现 (only-read reference)

`D:\github\sub2api-main\backend\internal\pkg\apicompat\` 是 sub2api 的同款翻译层,8 个文件:
- `types.go` — 三套协议 Go struct
- `chatcompletions_to_responses.go` + `responses_to_chatcompletions.go` — Chat ↔ Responses
- `anthropic_to_responses.go` + `anthropic_to_responses_response.go` — Anthropic → Responses (请求 + 响应)
- `responses_to_anthropic.go` + `responses_to_anthropic_request.go` — Responses → Anthropic
- `chatcompletions_responses_bridge.go` — streaming state machine 核心

**只做设计参照,不抄代码** (License 未核对)。字段映射表、事件序列、坑点处理可参考。
