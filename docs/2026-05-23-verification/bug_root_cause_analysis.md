# 2026-05-23 Probe Session — Bug 根因分析 + 修复方案

**Session HEAD 最后 push**:`246375f`(round-10 末)
**Working tree dirty**:round-11~15 的 doc / mockllm 改动累积未 commit(per memory `feedback_batch_commit_at_session_end`)
**总 probe**:P-1 ~ P-77 + Codex CLI smoke
**Bug 候选总数**:7 个 P0/P1 + 7 个 P2/P3 共 14 大类

---


## Codex 代码核对修订(2026-05-23)

> 核对基线: 当前本地 `main`，包含 `cd1b938 fix(anthropic): preserve stream message defaults` 与 `13b811f test(dispatch): cover dropped tools header on streams`。
> 结论: 本文大部分 bug 候选真实有效，但不能原样直接指导编码；以下修订为落地前必须遵守的修正版。

### 修订结论总表

| ID | 当前有效性 | 修订意见 |
|---|---|---|
| B-01 | ✅ 有效 | P0 成立；补齐 Responses 普通 text message lifecycle，而不只处理 tool/reasoning。 |
| B-02 | ⚠️ 部分有效 | `response_format` 假阴成立；`reasoning_effort ↔ reasoning` alias 不成立，若仍 422 应查 catalog seed 是否缺 `reasoning`。 |
| B-03 | ✅ 有效 | dispatch 必须先识别 `*model.APIError`，否则 planner 业务 400 会伪装 502。 |
| B-04 | ✅ 已修复 | 旧代码有效；当前本地 `cd1b938` 已补 `content:[]` / `stop_reason:null` / `stop_sequence:null` / 默认 usage。线上需确认部署版本。 |
| B-05 | ✅ 有效 | 建议用自定义 `StopSequences.UnmarshalJSON`，不要把内部字段改成裸 `json.RawMessage`。 |
| B-06 | ✅ 有效 | 与 B-11 tools schema 校验一起做，避免 tool_choice 校验依赖不可信 tools。 |
| B-07 | ✅ 有效但方案需改 | 不能只 `cancel()+Close(resp.Body)`；必须首帧前延迟写客户端 200 header，否则超时后无法返回 504。 |
| B-08~B-14 | ✅ 基本有效 | 属于 decoder/validator 边界补强；B-13 是安全边界，应提前。 |

### 修订后的执行顺序

1. B-03 dispatch error 分发：最快止血，避免业务 400 伪装 502。
2. B-02 capability filter：修 `response_format` 误判，并核 catalog seed。
3. B-01 Responses SSE envelope：Codex CLI / Responses streaming 主线。
4. B-13 跨 scheme dual auth：安全边界，改动小，当前测试还锁了错误行为。
5. B-05 / B-06 / B-11 / B-14：请求参数校验一组做，测试矩阵一次补齐。
6. B-07 first_token_timeout：单独做，涉及 SSE header 写时机和流式错误语义。
7. B-08 / B-09 / B-10 / B-12：体验与 spec 严格性补强。

### 落地注意事项

- B-01 的核心不是简单多发几个字符串，而是 Responses stream state machine：`created/in_progress/output_item.added/content_part.added/delta/done/completed` 必须按序。
- B-02 的 `hasJSONMode()` 应对 `text` / `null` / 未知 type fail-open；未知 type 应在 decoder 阶段 400。
- B-04 不要重复实现；保留当前 `SSEConverter` 的 Anthropic expansion 与 `AnthropicFormatter` 默认字段测试。
- B-07 如果上游已回 2xx header 但首帧未到，网关不能立刻向客户端写 200；否则 timeout 只能截断流，不能给正确 504。
- 每个修复必须配一个能失败后转绿的 unit/e2e；Codex CLI smoke 应作为 B-01 的最终 gate。


## Severity & Effort 总表

| ID | Title | Sev | 影响范围 | 修复点 | Effort(h) |
|---|---|---|---|---|---|
| **B-01** | Responses SSE envelope 缺关键事件 | 🔴 **P0** | Codex CLI 等 Responses-only 客户端全部看不到模型输出 | `internal/response/formatter_responses.go` + `sse_transform.go` | **4-6h** |
| **B-02** | Capability filter 假阴 + response_format 误判 | 🔴 **P0** | 带 `response_format` 的请求；`reasoning_effort` 需另查 catalog seed | `internal/routing/policy_filter.go:351-365` + decoder enum 校验 | **3-4h** |
| **B-03** | Planner 返 `*model.APIError` 被 dispatch 误转 502 | 🔴 **P1** | `max_tokens` 超 / 任何 planner 业务错都吞掉 → 502 | `internal/dispatch/dispatch.go:528-537` | **1h** |
| **B-04** | Anthropic SSE message_start 剥 content/stop_reason/stop_sequence | ✅ **已修复** | 旧版本影响 `@anthropic-ai/sdk` 高级 `messages.stream()`；当前本地 `cd1b938` 已修 | `internal/response/sse_converter.go` + `formatter_anthropic.go` | **已完成** |
| **B-05** | `stop` 字段只接 `[]string`,拒 `string` | 🔴 **P1** | 所有 `stop: "User:"` 简写 SDK 客户端 | `internal/model/standard.go` 自定义 StopSequences unmarshal | **1-2h** |
| **B-06** | `tool_choice="required"` + 无 tools → 假调用 | 🔴 **P1** | 客户端拿到不存在工具的"调用",尝试执行必失败 | `internal/ingress/decoder_chat.go` 验证缺失 | **1h** |
| **B-07** | `first_token_timeout_ms` 不可靠 | 🔴 **P1** | 上游 header 已回但首帧迟迟不到时，客户端过早收到 200，无法得到 504 | `internal/upstream/sse_transport.go` 首帧前延迟写 header | **2-4h** |
| **B-08** | Decoder type mismatch 全归 "Request body is not valid JSON" | 🟡 P2 | SDK debug 体验差,客户端误以为 body 坏 | `internal/ingress/decoder.go:30-31` | **2h** |
| **B-09** | Message role 序列校验过松 | 🟡 P2 | 孤儿 tool message / unknown role 透传 | `internal/ingress/decoder.go:50-60` | **1-2h** |
| **B-10** | Message content shape 过松(null/number/empty array) | 🟡 P2 | OpenAI spec 该拒被放行 | `internal/model/standard.go:290`(content RawMessage)| **1-2h** |
| **B-11** | Tools 字段嵌套 shape 不校验 | 🟡 P2 | 缺 type/function/function.name 等都 200 | decoder + validator | **1-2h** |
| **B-12** | `stream_options.include_usage` 非 bool 不拒 | 🟡 P3 | 类型错被放行 | decoder | **<1h** |
| **B-13** | M-18 跨 scheme 双重 Auth 头检查 hole | 🔴 **P1** | Anthropic SDK 同时发 x-api-key + Authorization Bearer 不拒(从 env 自动注入)| `internal/ingress/middleware.go RejectMultipleAuthHeaders` | **1-2h** |
| **B-14** | OpenAI cap=4 for stop array 不强制 | 🟡 P3 | stop 数组 5 项 silently 接受 | validator | **<1h** |

**P0/P1 总 effort 估(修订)**:约 14-20h(1.5-2.5 人天) — B-04 当前本地已完成；B-07 因首帧前延迟写 header 上调到 2-4h
**P2/P3 总 effort 估**:约 8-12h(1 人天) — 校验体验提升

---

## B-01 🔴 P0 — Responses SSE envelope 缺关键事件

### 症状

```bash
$ curl -sS -N -X POST http://localhost:8082/v1/responses \
    -H "Authorization: Bearer tk-probe-key-001" \
    -d '{"model":"gpt-4o","input":"hi","stream":true}'

event: response.output_text.delta
data: {"delta":"hello",...}

event: response.output_text.delta  
data: {"delta":" world",...}

event: response.completed
data: {...}
```

只 3 个事件。真实 OpenAI Responses SSE 9 个事件:
```
response.created → response.in_progress → response.output_item.added →
response.content_part.added → response.output_text.delta × N →
response.output_text.done → response.content_part.done →
response.output_item.done → response.completed
```

Codex CLI(v0.133.0)严格按 state machine 跟 active item。`output_text.delta` 在没有前置 `output_item.added` + `content_part.added` 时,Codex 日志:
```
ERROR codex_core::util: OutputTextDelta without active item
```
并 silently 丢弃 delta,**用户看不到任何模型输出**。

### 根因

文件:`internal/response/formatter_responses.go:211-305` `formatEventInner`

当前实现只在 event.NativeEventType 为 Responses-native 类型时输出对应 frame。Compatible 模式(/v1/responses → 内翻 chat.completions → 回包 Responses shape)路径下,上游(chat protocol)的事件不会有 NativeEventType="output_item.added" 这种,所以 formatter 不主动 synthesize。

`internal/response/sse_transform.go:222-251` `formatEvents` 对 ResponsesFormatter 也只跑 inner format,没有 state-machine track 缺失的 envelope events。

### 修复方案

> Codex 修订: 方案方向正确，但状态最好放在 `ResponsesSSEState` 并由 `ResponsesFormatter.FormatEventWithState()` 统一维护；`sse_transform.go` 只负责把同一个 state 传入 formatter。普通 text message lifecycle 是本 bug 核心，不能只覆盖 tool/reasoning 的 `output_item.added`。

**Step 1**:在 `ResponsesSSEState` 加状态字段:

```go
type ResponsesSSEState struct {
    CreatedSent       bool   // emitted response.created?
    InProgressSent    bool   // emitted response.in_progress?
    MessageItemAdded  bool   // emitted response.output_item.added for message?
    ContentPartAdded  bool   // emitted response.content_part.added?
    CurrentItemID     string // for *.done events
    CurrentPartIndex  int
}
```

**Step 2**:`formatEvents` 在第一个 TextDelta 到达前补 emit envelope:

```go
if rf, ok := formatter.(*ResponsesFormatter); ok {
    for _, event := range events {
        if !w.state.Responses.CreatedSent && !event.Done {
            // emit response.created + response.in_progress + 
            // response.output_item.added + response.content_part.added
            for _, openEvent := range synthesizeResponsesOpening(event) {
                formatted, _ := rf.FormatEvent(openEvent)
                output.Write(formatted)
            }
            w.state.Responses.CreatedSent = true
            w.state.Responses.MessageItemAdded = true
            w.state.Responses.ContentPartAdded = true
        }
        // ... format event as before
    }
    // On stream end: emit response.output_text.done + content_part.done + output_item.done
    // before response.completed
}
```

**Step 3**:Add helper `synthesizeResponsesOpening(event) []*StandardStreamEvent` returning 4 synthetic events with `NativeEventType` set to each Responses lifecycle type.

### 测试

```go
// internal/e2e/responses_streaming_envelope_test.go
func TestResponsesStream_EmitsFullEnvelopeForCodexClient(t *testing.T) {
    // POST /v1/responses with stream:true to mockllm-backed gateway
    // Parse SSE events in order, expect:
    //   response.created, response.in_progress,
    //   response.output_item.added, response.content_part.added,
    //   response.output_text.delta×N,
    //   response.output_text.done, response.content_part.done,
    //   response.output_item.done, response.completed
    // exact order verified
}
```

Plus Codex CLI smoke 加入 `scripts/integration_e2e/codex_smoke.sh` — run `codex exec "hi"` against the gateway, grep for "hi" or similar in output.

---

## B-02 🔴 P0 — Capability filter 假阴 + response_format 误判

### 症状

```bash
$ curl ... -d '{"model":"gpt-4o","messages":[...],"response_format":{"type":"text"}}'
422 capability_not_supported

$ curl ... -d '{"model":"gpt-4o","messages":[...],"response_format":null}'
422 capability_not_supported

$ curl ... -d '{"model":"gpt-5-mini","messages":[...],"reasoning_effort":"high"}'
# gpt-5-mini catalog: capabilities=["chat","vision","tools","reasoning"]
422 capability_not_supported
```

9/9 case 全 422,包括 `type:"text"`(永远 ok)、`null`(等价 unset)、未知 type(应 400)。

### 根因

**问题 1**:`internal/routing/policy_filter.go:351-365` `hasJSONMode()`:

```go
func hasJSONMode(rc *model.RequestContext) bool {
    if rc == nil || rc.Std == nil || len(rc.Std.ResponseFormat) == 0 {
        return false
    }
    var payload struct{ Type string `json:"type"` }
    if err := json.Unmarshal(rc.Std.ResponseFormat, &payload); err == nil {
        switch strings.ToLower(strings.TrimSpace(payload.Type)) {
        case "json_object", "json_schema":
            return true
        }
    }
    return len(rc.Std.ResponseFormat) > 0  // ← BUG:任何 response_format 非空 → 强制需要 capability
}
```

`type:"text"` 走到 switch 没命中,跳到 line 364 → 返 true → 走 capability filter,但 text 不该走 capability gate(永远默认支持)。

**问题 2**:`internal/routing/policy_filter.go:199-214` `satisfiesCapabilities()`:

```go
for _, capName := range f.explicitCapabilities {
    if !routeHasCapability(route.Capabilities, capName) {
        return false, capName
    }
}
if len(route.Capabilities) == 0 {
    return true, ""  // ← 如果路由没声明任何 capability,explicit 全过
}
for _, capName := range f.inferredCapabilities {
    if !routeHasCapability(route.Capabilities, capName) {
        return false, capName  // ← inferred 仍然走 routeHasCapability — 空数组 always false
    }
}
```

当 `route.Capabilities` **非空但不含** inferred 的 capability 时,这里返回 false → 422。`routeHasCapability([], "json_mode")` 也返 false,但被前面 line 205 short-circuit 成 true 了。所以**只有 route.Capabilities 非空时才暴露问题**。

**问题 3(已修订)**: `reasoning_effort ↔ reasoning` alias 不一致这个判断当前代码核对后**不成立**。

当前 `policy_filter.go` 的 `hasReasoning()` 通过 `rc.Std.ResolveReasoning() != nil` 推断 capability，加入的是 `model.CapabilityReasoning`；`internal/model/capability.go` 中该常量就是 `"reasoning"`。因此 catalog 声明 `["chat","vision","tools","reasoning"]` 时应能匹配。

如果 `reasoning_effort` 请求仍然 422，优先核对:
1. 实际运行环境的 model_catalog seed 是否真的给目标模型写了 `reasoning`。
2. 配置热加载后 route.Capabilities 是否被正确刷新。
3. 是否还有显式 route policy / required capability 覆盖，而不是 alias 问题。

### 修复方案

**Fix 1**:`hasJSONMode` 区分类型:

```go
func hasJSONMode(rc *model.RequestContext) bool {
    if rc == nil || rc.Std == nil || len(rc.Std.ResponseFormat) == 0 {
        return false
    }
    var payload struct{ Type string `json:"type"` }
    if err := json.Unmarshal(rc.Std.ResponseFormat, &payload); err != nil {
        return false  // 形状错由 decoder 阶段管,这里不 infer capability
    }
    switch strings.ToLower(strings.TrimSpace(payload.Type)) {
    case "text", "":
        return false  // text/empty 不需 capability
    case "json_object", "json_schema":
        return true
    default:
        return false  // 未知 type — decoder 应该已 400 拦截,这里 fail-open
    }
}
```

**Fix 2**:decoder 阶段加 response_format type enum 校验:

`internal/ingress/decoder_chat.go` post-unmarshal:
```go
if len(req.ResponseFormat) > 0 {
    var rf struct{ Type string `json:"type"` }
    if err := json.Unmarshal(req.ResponseFormat, &rf); err != nil {
        return model.ErrInvalidParam("response_format", "must be object")
    }
    switch strings.ToLower(rf.Type) {
    case "", "text", "json_object", "json_schema": // ok
    default:
        return model.ErrInvalidParam("response_format.type", 
            fmt.Sprintf("must be one of [text,json_object,json_schema], got %q", rf.Type))
    }
}
```

**Fix 3(修订)**:不需要为 `reasoning_effort` 加 alias。当前 `hasReasoning()` 已 emit `"reasoning"`，与 catalog capability 一致。这里改为补 catalog/seed 回归测试:

```go
func TestPolicyFilter_ReasoningEffortMatchesReasoningCapability(t *testing.T) {
    // rc.Std.ReasoningEffort != nil
    // route.Capabilities = []string{"chat", "reasoning"}
    // expect pass
}
```

如果要支持 `json_schema` 的更严格能力边界，再另行新增/规范 `structured_outputs` capability；不要把它混同为 reasoning alias 问题。

### 测试

```go
// policy_filter_test.go
func TestPolicyFilter_ResponseFormat(t *testing.T) {
    cases := []struct{
        rf       []byte
        caps     []string
        wantPass bool
    }{
        {[]byte(`{"type":"text"}`), []string{"chat"}, true},
        {[]byte(`{"type":"json_object"}`), []string{"chat"}, false},
        {[]byte(`{"type":"json_object"}`), []string{"chat","json_mode"}, true},
        {nil, []string{"chat"}, true},
        // unknown type 在 decoder 应已 400,filter 看不到
    }
    // ...
}

// reasoning_effort with gpt-5-mini catalog ["chat","vision","tools","reasoning"]
// 期望 200 通过
```

---

## B-03 🔴 P1 — Planner `*model.APIError` 被 dispatch 错误 dispatch 成 502

### 症状

```bash
$ curl ... -d '{...,"max_tokens":999999}'  # exceed gpt-4o max_output=16384
HTTP 502 — {"error":{"code":"upstream_unavailable",...}}
```

gateway.log:
```
step_code: routing.plan_finish, result: reject, status: 502
fail_stage: routing, fail_code: upstream_unavailable
upstream_attempted: false
```

mockllm 没收到请求(`upstream_attempted: false`)— planner 拒了。但状态是 502,不是 400。

### 根因

`internal/routing/planner.go:373-392` 检查 `max_tokens > model.max_output`,**返 `*model.APIError`**(HTTPStatus=400, Code="invalid_param"):

```go
if modelMaxOutput > 0 && rc.MaxTokens > modelMaxOutput {
    return nil, &model.APIError{
        HTTPStatus: 400,
        Type:       "invalid_request_error",
        Code:       "invalid_param",
        Message:    fmt.Sprintf("max_tokens (%d) exceeds model's max_output_tokens (%d) for %q",...),
        Param:      "max_tokens",
    }
}
```

但 `internal/dispatch/dispatch.go:526-541`:

```go
plans, err := d.planner.Plan(planCtx, rc, d.catalog, d.keyPool)
if err != nil {
    var pe *routing.PlannerError
    if errors.As(err, &pe) {       // ← 只检查 PlannerError 类型
        rc.MarkFailure("routing", "server_error", string(pe.Reason), pe.Error(), http.StatusServiceUnavailable)
        d.handlePlannerError(w, rc, pe)
    } else {
        // ← else 分支:所有非 PlannerError 都被吞,统一 502 upstream_unavailable
        rc.MarkFailure("routing", "upstream_error", "planner_error", err.Error(), http.StatusBadGateway)
        d.responder.WriteError(w, rc, model.ErrUpstreamUnavailable.WithRequestID(rc.RequestID), "routing")
    }
}
```

planner 返 `*model.APIError`,`errors.As(err, &pe)` 不匹配(pe 是 *PlannerError),走 else → 502 upstream_unavailable。**APIError 的 400 状态 + invalid_param code 全丢失**。

这是已记录的 **P-17(BUG-2 sibling regression,commit d6c5ee1)**,session 早期就识别过但未修。

### 修复方案

`internal/dispatch/dispatch.go:528-537`:

```go
if err != nil {
    var apiErr *model.APIError
    if errors.As(err, &apiErr) {
        rc.MarkFailure("routing", "client_error", apiErr.Code, apiErr.Error(), apiErr.HTTPStatus)
        d.responder.WriteError(w, rc, apiErr.WithRequestID(rc.RequestID), "routing")
        return
    }
    var pe *routing.PlannerError
    if errors.As(err, &pe) {
        rc.MarkFailure("routing", "server_error", string(pe.Reason), pe.Error(), http.StatusServiceUnavailable)
        d.handlePlannerError(w, rc, pe)
        return
    }
    // 真未知错误才 502
    rc.MarkFailure("routing", "upstream_error", "planner_error", err.Error(), http.StatusBadGateway)
    d.responder.WriteError(w, rc, model.ErrUpstreamUnavailable.WithRequestID(rc.RequestID), "routing")
}
```

### 测试

```go
// dispatch_test.go
func TestDispatch_PlannerReturnsAPIError_Returns400NotUpstream502(t *testing.T) {
    // mock planner to return *model.APIError with HTTPStatus=400, Code="invalid_param"
    // dispatch should call WriteError with that APIError, status=400
    // NOT WriteError with ErrUpstreamUnavailable / status=502
}

// e2e: max_tokens=999999 → expect 400 with code=invalid_param, param=max_tokens
```

---

## B-04 ✅ 已修复 — Anthropic SSE message_start 剥 content/stop_reason/stop_sequence

> Codex 代码核对修订: 该问题在历史版本成立，但当前本地 `main` 已由 `cd1b938 fix(anthropic): preserve stream message defaults` 修复。`SSEConverter` 已能 synthesize Anthropic `message_start`，`AnthropicFormatter` 已补 `content:[]` / `stop_reason:null` / `stop_sequence:null` / 默认 `usage`。本节保留为历史根因和部署核对项，不应重复实现。

### 症状

```bash
$ curl -sS -X POST http://localhost:8082/v1/messages \
    -H "x-api-key: tk-probe-key-001" \
    -d '{"model":"claude-sonnet-4-6","max_tokens":256,"stream":true,"messages":[{"role":"user","content":"hi"}]}'

event: message_start
data: {"message":{"id":"msg_stream","model":"claude-sonnet-4-6","role":"assistant","type":"message","usage":{...}},"type":"message_start"}
```

缺 `content:[]`、`stop_reason:null`、`stop_sequence:null`。

`@anthropic-ai/sdk` 高级 `client.messages.stream(...)` API:

```
AnthropicError: Cannot read properties of undefined (reading 'push')
  at MessageStream._MessageStream_accumulateMessage (MessageStream.mjs:464:34)
```

SDK 把 message_start.message.content 当数组 `push` 后续 content_block,gateway 剥光后 SDK 崩。低级 `messages.create({stream:true})` iterator 不依赖 accumulator,正常工作(P-61b ✅)。

### 根因

`internal/response/formatter_anthropic.go:187-250` `FormatEvent`:Compatible 模式上游是 chat completions,事件 `NativeEventType` 为空 → 不走 `formatNativeEvent` → **永远不发 message_start**,直接发 content_block_delta。

`internal/response/sse_transform.go:222-251` `formatEvents` 对 AnthropicFormatter 没有 state-machine synthesize message_start。

### 当前修复状态

当前本地 `main` 的实际实现已经完成以下闭环，不需要再按旧方案重复编码:

- `internal/response/sse_converter.go` 已有 `AnthropicSSEState.MessageStarted`，`expandAnthropicEvents()` 会在 Compatible chat → Anthropic SSE 路径自动 `ensureAnthropicMessageStart()`。
- `internal/response/formatter_anthropic.go` 的 `formatNativeEvent("message_start")` 已输出 `content: []`、`stop_reason: null`、`stop_sequence: null` 与默认 `usage`。
- `internal/response/formatter_test.go` 已覆盖 message_start 必需字段和无 usage 默认值。
- 线上/部署环境仍需确认是否包含 `cd1b938`；如果没有，该 bug 在线上仍真实存在。

保留建议测试:

### 测试

```go
// e2e/anthropic_streaming_envelope_test.go
func TestAnthropicStreamMessageStart_PreservesContentStopReasonFields(t *testing.T) {
    // stream a chat to mockllm-backed gateway via /v1/messages
    // parse first SSE event = message_start
    // assert: message.content == []
    // assert: message.stop_reason == nil (key present)
    // assert: message.stop_sequence == nil (key present)
}

// 真 SDK smoke:client.messages.stream(...).then(s => s.finalMessage())
// expect no "Cannot read properties of undefined" error
```

---

## B-05 🔴 P1 — `stop` 字段只接 array,拒 string

### 症状

```bash
$ curl ... -d '{...,"stop":"STOP"}'
400 {"error":{"message":"Request body is not valid JSON",...}}
```

OpenAI spec:`stop` 接 `string` OR `array<string>(≤4)` OR `null`。

### 根因

`internal/model/standard.go:71`:

```go
type StandardRequest struct {
    ...
    Stop  []string  `json:"stop,omitempty"`  // ← 只接 []string
    ...
}
```

`json.Unmarshal` 见到 `"stop":"STOP"`(scalar string)直接 type mismatch,decoder.go:30 fall-through 到 ErrInvalidJSON。

### 修复方案

```go
// standard.go — 推荐低风险做法:保持内部仍像 []string 一样使用
type StopSequences []string

func (s *StopSequences) UnmarshalJSON(raw []byte) error {
    raw = bytes.TrimSpace(raw)
    if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
        *s = nil
        return nil
    }
    var one string
    if err := json.Unmarshal(raw, &one); err == nil {
        if one == "" {
            *s = nil
        } else {
            *s = []string{one}
        }
        return nil
    }
    var many []string
    if err := json.Unmarshal(raw, &many); err == nil {
        *s = many
        return nil
    }
    return fmt.Errorf("stop must be string or array of strings")
}

type StandardRequest struct {
    Stop StopSequences `json:"stop,omitempty"`
}
```

然后在 validator 阶段统一校验 OpenAI stop cap=4、元素类型/空值策略，并把 unmarshal 错误映射为 `invalid_param`，不要暴露成笼统 `Request body is not valid JSON`。这种做法比把 `Stop` 改成裸 `json.RawMessage` 改动面小，不会破坏 convert/provider caps/已有 `len(std.Stop)` 逻辑。

### 测试

```go
func TestParseStopSequences(t *testing.T) {
    cases := []struct{
        in       string
        wantSlc  []string
        wantErr  bool
    }{
        {`"STOP"`, []string{"STOP"}, false},
        {`["a","b"]`, []string{"a","b"}, false},
        {`["a","b","c","d","e"]`, nil, true},  // over cap
        {`null`, nil, false},
        {`""`, nil, false},
        {`42`, nil, true},
        {`{"x":1}`, nil, true},
    }
    // ...
}
```

---

## B-06 🔴 P1 — `tool_choice="required"` + 无 tools → 假调用

### 症状

```bash
$ curl ... -d '{"model":"gpt-4o","messages":[...],"tool_choice":"required"}'
# 注意:没有 "tools" 字段
200 {"choices":[{"finish_reason":"tool_calls","message":{"tool_calls":[{"function":{"name":"mock_tool",...}}]}}]}
```

客户端 SDK 拿到不存在的工具调用,尝试执行 `mock_tool` 必失败。

### 根因

`internal/ingress/decoder_chat.go` 没校验 `tool_choice` 与 `tools` 一致性:
- `tool_choice="required"` → tools 必须 ≥1
- `tool_choice="auto"/"none"` → tools 可空
- `tool_choice={type:"function",function:{name:X}}` → tools 中必有 X

OpenAI 真实行为:`required` + 无 tools 直接 400。

### 修复方案

decoder_chat.go post-unmarshal:

```go
func validateToolChoice(req *StandardRequest) *APIError {
    if len(req.ToolChoice) == 0 {
        return nil
    }
    // 解析 string 形式
    var s string
    if err := json.Unmarshal(req.ToolChoice, &s); err == nil {
        switch s {
        case "required":
            if len(req.Tools) == 0 {
                return ErrInvalidParam("tool_choice", "'required' requires non-empty tools array")
            }
        case "auto", "none":
            return nil
        default:
            return ErrInvalidParam("tool_choice", 
                fmt.Sprintf("must be 'none'/'auto'/'required' or {type:function,function:{name:X}}, got %q", s))
        }
        return nil
    }
    // 解析 object 形式
    var obj struct {
        Type     string `json:"type"`
        Function struct{ Name string `json:"name"` } `json:"function"`
    }
    if err := json.Unmarshal(req.ToolChoice, &obj); err != nil {
        return ErrInvalidParam("tool_choice", "must be string or object")
    }
    if obj.Type != "function" {
        return ErrInvalidParam("tool_choice.type", "must be 'function'")
    }
    if obj.Function.Name == "" {
        return ErrInvalidParam("tool_choice.function.name", "required when type=function")
    }
    found := false
    for _, t := range req.Tools {
        if t.Function.Name == obj.Function.Name { found = true; break }
    }
    if !found {
        return ErrInvalidParam("tool_choice.function.name", 
            fmt.Sprintf("tool %q not in tools[]", obj.Function.Name))
    }
    return nil
}
```

### 测试

```go
// decoder_chat_test.go
func TestValidateToolChoice(t *testing.T) {
    cases := []struct{
        toolChoice string
        tools      int
        wantErr    string
    }{
        {`"required"`, 0, "non-empty tools array"},
        {`"required"`, 2, ""},
        {`"banana"`, 0, "must be 'none'/'auto'/'required'"},
        {`{"type":"function","function":{"name":"nonexistent"}}`, 1, "not in tools"},
        {`{"type":"function","function":{"name":""}}`, 1, "name.*required"},
    }
}
```

---

## B-07 🔴 P1 — `first_token_timeout_ms` 不可靠

### 症状

platform_config: `first_token_timeout_ms=3000`(3s)
mockllm scenario: `first_token_delay_ms=5000`(5s,HTTP 头立刻发,first SSE data frame 5s 后)

```bash
$ curl -N ... -d '{...,"stream":true}'
# 5.1s 后正常完成 — gateway 没在 3s 切断
```

### 根因

`internal/upstream/sse_transport.go:52-64` 上下文:

```go
ttfbTimer := time.AfterFunc(ttfbTimeout, func() {
    if firstTokenReceived.Load() == 0 {
        cancel()
    }
})
```

timer 从 **请求开始** 起 3s 后 fire,但 firstTokenReceived 标志只看"是否收到第一个 SSE data frame"。问题在:`timer.AfterFunc` 是请求级,如果 HTTP 头(line 179 `w.WriteHeader(resp.StatusCode)`)已经发了,timer 触发的 cancel() 也只关 ctx — 但 ctx cancel 不会 immediate 中断已经发头的 stream(因为 stream reader 在 mockllm 那边 sleep,gateway 端 stream loop 在 read deadline 内等待)。

实际行为:timer 触发 cancel ctx → mockllm 端不知道 ctx canceled,继续 sleep → 5s 后开始送 frame → gateway 读到 → 正常处理 → 5.1s 后结束。timer 触发了但没生效。

### 修复方案(修订)

不要只做 `cancel()+Close(resp.Body)`。那只能让 read loop 尽快退出，但如果已经向客户端 `WriteHeader(200)`，就无法再返回正确的 504/协议错误 envelope。当前代码在收到上游 2xx header 后、首个 SSE frame 前就写客户端 200，这是这条 bug 的关键。

推荐改法:

1. 上游 `resp.StatusCode < 400` 后，先不要立刻向客户端写 SSE headers / `WriteHeader(200)`。
2. 在首帧等待阶段使用 `first_token_timeout_ms` deadline 读取第一个 SSE event。
3. 如果首帧超时且客户端 header 尚未写出，返回协议错误，例如 504 `upstream_ttfb_timeout` / `first_token_timeout`，并关闭上游 `resp.Body`。
4. 如果首帧成功到达，再写客户端 SSE headers + 200，并立即写首帧。后续进入正常 streaming loop。
5. stream 已经开始后再发生超时/断流，只能按 stream truncation / trailer / terminal event 处理，不能再改变 HTTP status。

伪代码:

```go
reader := bufio.NewReaderSize(resp.Body, 64*1024)
firstEvent, err := readFirstSSEEventWithTimeout(reader, resp.Body, opts.FirstTokenTimeoutMs)
if err != nil {
    // header 尚未写给客户端，可以返回真正 504
    rc.MarkFailure("upstream", "upstream_error", "upstream_ttfb_timeout", err.Error(), http.StatusGatewayTimeout)
    return &model.UpstreamResult{
        StatusCode: http.StatusGatewayTimeout,
        Error:      err,
        Latency:    time.Since(start),
    }
}

writeSSEHeaders(w, rc, resp.StatusCode)
writeAndFlush(firstEvent)
for {
    event, err := readSSEEvent(reader)
    // existing loop
}
```

`readFirstSSEEventWithTimeout` 可以用 goroutine + timer，也可以在 timer fire 时关闭 `resp.Body` 来 unblock read；但关闭 body 是 unblock 手段，不是完整修复。完整修复必须包含“首帧前不写客户端 200”。

`stream_timeout_ms` 是另一层总 stream deadline，仍可保留现有 `context.WithTimeout`。

### 测试

```go
// e2e/sse_first_token_timeout_test.go
func TestSSE_FirstTokenTimeout_Triggers(t *testing.T) {
    // platform_config: first_token_timeout_ms=2000
    // mockllm: first_token_delay_ms=5000
    // expect: gateway returns 504/502 with code "first_token_timeout" at ~2.5s
    // NOT a successful response at 5s
}
```

---

## B-08 🟡 P2 — Decoder type mismatch 错误 message 系统性误导

### 症状

任何字段类型 mismatch 都返:
```json
{"error":{"message":"Request body is not valid JSON","type":"invalid_request_error","code":"invalid_request"}}
```

但 body **是合法 JSON**,只是字段类型不符 struct(如 `temperature:"0.7"`、`user:42`、`metadata:{nested}`、`seed:"42"`)。

### 根因

`internal/ingress/decoder.go:30-31`:

```go
var std model.StandardRequest
if err := json.Unmarshal(data, &std); err != nil {
    return nil, model.ErrInvalidJSON
}
```

吞了所有 unmarshal 错误,包括 `*json.UnmarshalTypeError`。

### 修复方案

```go
var std model.StandardRequest
if err := json.Unmarshal(data, &std); err != nil {
    var typeErr *json.UnmarshalTypeError
    if errors.As(err, &typeErr) {
        return nil, &model.APIError{
            HTTPStatus: 400,
            Type:       "invalid_request_error",
            Code:       "invalid_type",
            Message:    fmt.Sprintf("expected %s for field %q, got %s", typeErr.Type, typeErr.Field, typeErr.Value),
            Param:      typeErr.Field,
        }
    }
    var syntaxErr *json.SyntaxError
    if errors.As(err, &syntaxErr) {
        return nil, model.ErrInvalidJSON
    }
    return nil, model.ErrInvalidJSON
}
```

### 测试

```go
func TestDecoder_TypeMismatchErrorMessages(t *testing.T) {
    cases := []struct{
        body          string
        wantParam     string
        wantCode      string
    }{
        {`{"model":"x","messages":[...],"temperature":"0.7"}`, "temperature", "invalid_type"},
        {`{"model":"x","messages":[...],"seed":"42"}`, "seed", "invalid_type"},
        {`{"model":"x","messages":[...],"user":42}`, "user", "invalid_type"},
    }
}
```

---

## B-09 / B-10 🟡 P2 — Role 序列 / Content shape 校验过松

### 症状

| Case | Got | Should |
|---|---|---|
| user.content=null | 200 | 400 |
| user.content=42 | 200 | 400 |
| user.content=[] | 200 | 400 |
| role="wizard" | 200 | 400 |
| tool role 无前置 assistant.tool_calls | 200 | 400 |
| 只 system 无 user | 200 | 400 |

### 根因

`internal/ingress/decoder.go:50-60`:只检查 `msg.Role != ""`,不校验 role enum / 序列。

`internal/model/standard.go:290` Content 是 `json.RawMessage`,完全 opaque,不校验。

### 修复方案

加 `validateMessages(msgs []StandardMessage) *APIError`:

```go
func validateMessages(msgs []StandardMessage) *APIError {
    if len(msgs) == 0 {
        return ErrInvalidParam("messages", "messages must not be empty")
    }
    validRoles := map[string]bool{"system":true,"user":true,"assistant":true,"tool":true,"developer":true}
    hasUserOrAsst := false
    lastAsstHasToolCalls := false
    for i, msg := range msgs {
        if !validRoles[msg.Role] {
            return ErrInvalidParam(fmt.Sprintf("messages[%d].role", i),
                fmt.Sprintf("invalid role %q", msg.Role))
        }
        if err := validateMessageContent(msg, i); err != nil {
            return err
        }
        if msg.Role == "user" || msg.Role == "assistant" { hasUserOrAsst = true }
        if msg.Role == "tool" {
            if !lastAsstHasToolCalls {
                return ErrInvalidParam(fmt.Sprintf("messages[%d]", i),
                    "tool message must follow assistant with tool_calls")
            }
        }
        if msg.Role == "assistant" {
            lastAsstHasToolCalls = len(msg.ToolCalls) > 0
        } else {
            lastAsstHasToolCalls = false
        }
    }
    if !hasUserOrAsst {
        return ErrInvalidParam("messages", "at least one user or assistant message required")
    }
    return nil
}

func validateMessageContent(msg StandardMessage, i int) *APIError {
    if len(msg.Content) == 0 {
        // assistant 允许 nil content 当且仅当 tool_calls 存在
        if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
            return nil
        }
        return ErrInvalidParam(fmt.Sprintf("messages[%d].content", i),
            "content is required")
    }
    trimmed := bytes.TrimSpace(msg.Content)
    if bytes.Equal(trimmed, []byte("null")) {
        if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
            return nil
        }
        return ErrInvalidParam(fmt.Sprintf("messages[%d].content", i),
            "content must not be null")
    }
    // string OR array of content_parts only
    if trimmed[0] != '"' && trimmed[0] != '[' {
        return ErrInvalidParam(fmt.Sprintf("messages[%d].content", i),
            "content must be string or array")
    }
    if bytes.Equal(trimmed, []byte("[]")) {
        return ErrInvalidParam(fmt.Sprintf("messages[%d].content", i),
            "content array must be non-empty")
    }
    return nil
}
```

### 测试

矩阵 testing,覆盖 P-59 / P-68 各 case。

---

## B-11 🟡 P2 — Tools 嵌套 shape 校验缺失

### 症状

```bash
{tools:[{}]}            → 200(缺 type/function)
{tools:[{type:"wizard",function:{name:"f"}}]} → 200(unknown type)
{tools:[{type:"function"}]} → 200(缺 function)
{tools:[{type:"function",function:{}}]} → 200(缺 name)
{tools:[{type:"function",function:{name:"f",parameters:"string"}}]} → 200(parameters 类型错)
```

### 根因

decoder 没校验 tools[].type enum + tools[].function.name 非空 + tools[].function.parameters object。

### 修复方案

```go
func validateTools(tools []StandardTool) *APIError {
    for i, t := range tools {
        if t.Type == "" || t.Type != "function" {
            return ErrInvalidParam(fmt.Sprintf("tools[%d].type", i),
                fmt.Sprintf("must be 'function', got %q", t.Type))
        }
        if t.Function.Name == "" {
            return ErrInvalidParam(fmt.Sprintf("tools[%d].function.name", i),
                "required")
        }
        if len(t.Function.Parameters) > 0 {
            var probe map[string]any
            if err := json.Unmarshal(t.Function.Parameters, &probe); err != nil {
                return ErrInvalidParam(fmt.Sprintf("tools[%d].function.parameters", i),
                    "must be JSON Schema object")
            }
        }
    }
    return nil
}
```

---

## B-13 🔴 P1 — M-18 跨 scheme 双重 Auth 头检查 hole

### 症状

@anthropic-ai/sdk 在 ANTHROPIC_AUTH_TOKEN env 存在时,既发 `x-api-key` 又自动注入 `Authorization: Bearer`(从 ANTHROPIC_AUTH_TOKEN)。Gateway 当前 `RejectMultipleAuthHeaders` 只查同名 header 重复,不查 **跨 scheme 共存**。

P-51 复现:user env 设 `ANTHROPIC_AUTH_TOKEN=cr_***`(已 redact),SDK call `/v1/messages`,gateway 既看 x-api-key=tk-probe-key-001 又看 Authorization=Bearer cr_*** → 接受 → 401 from upstream(因为 cr_*** 不是有效 key)。客户端混淆。

### 根因

`internal/ingress/middleware.go RejectMultipleAuthHeaders`:只查 `r.Header.Values("Authorization")`、`r.Header.Values("X-Api-Key")` 各自是否 ≥2 个,**没检测跨 scheme 同时存在**。

### 修复方案

```go
func RejectMultipleAuthHeaders(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        sources := 0
        if len(r.Header.Values("Authorization")) > 0 { sources++ }
        if len(r.Header.Values("X-Api-Key")) > 0 { sources++ }
        if len(r.Header.Values("X-Goog-Api-Key")) > 0 { sources++ }
        if r.URL.Query().Get("key") != "" { sources++ }
        if sources > 1 {
            writeError(w, ErrMultipleAuthHeaders)  // 400
            return
        }
        // 然后再检查每个 header 内部的重复
        // ...
        next.ServeHTTP(w, r)
    })
}
```

### 测试

每对 scheme 组合一个 case(Bearer+X-Api-Key、Bearer+X-Goog-Api-Key、X-Api-Key+X-Goog-Api-Key、Bearer+query?key=)。

---

## 修复顺序建议(优先级 + 依赖)

```
Phase 1 (P0/止血,约 1-1.5 人天)
├── B-03 dispatch error 分发(1h) ← 先阻断 planner 业务 400 伪装 502
├── B-02 capability filter(3-4h) ← 修 response_format 误判；reasoning 只核 catalog seed
└── B-01 Responses SSE envelope(4-6h) ← 解 Codex CLI / Responses stream 主线

Phase 2 (P1 小面修复 + 安全边界,约 1 人天)
├── B-13 M-18 跨 scheme dual auth(1-2h) ← 当前测试还锁了错误 pass 行为，需改成 reject
├── B-05 stop=string + B-14 stop cap=4(1-2h) ← 用 StopSequences.UnmarshalJSON，保持内部 []string 语义
└── B-06 tool_choice=required + B-11 tools schema(2-3h) ← 一组做，避免 tool_choice 校验依赖不可信 tools

Phase 3 (SSE timeout 专项,约 0.5-1 人天)
└── B-07 first_token_timeout(2-4h) ← 首帧前延迟写客户端 200；不能只 close body

Phase 4 (P2/P3 体验与 spec 严格性,约 1 人天)
├── B-08 type mismatch error message(2h)
├── B-09 role 序列校验(1-2h)
├── B-10 content shape 校验(1-2h)
└── B-12 stream_options.include_usage 类型校验(<1h)

已完成/部署核对
└── B-04 anthropic message_start fields ← 当前本地 cd1b938 已修，线上只需确认部署版本
```

### 修复完后回归验证

跑 `D:\tmp\sdk-probe\p*.mjs` 全 series(P-1~P-77,逐个 expected vs got)。新增 e2e tests:
- `internal/e2e/codex_smoke_test.go` — Codex CLI exec roundtrip
- `internal/e2e/anthropic_sdk_smoke_test.go` — @anthropic-ai/sdk messages.stream() 高级 API roundtrip
- `internal/e2e/openai_sdk_smoke_test.go` — OpenAI SDK 多场景(stream / tool_calls / response_format / reasoning)
- 每个 P-NN 加 1 个对应的 decoder/validation/route unit test

### 修复完后的 model_catalog seed 调整

把 capability 列表补全:

```json
{
  "model_id": "gpt-4o",
  "capabilities": ["chat", "vision", "tools", "json_mode", "structured_outputs"],
  ...
}
{
  "model_id": "gpt-5-mini", 
  "capabilities": ["chat", "vision", "tools", "reasoning", "json_mode", "structured_outputs"],
  ...
}
```

这样 capability gate 跑通后所有合法字段都能透传上游。

---

## 文档结尾

本根因分析基于:
- live SDK probe P-1 ~ P-77(`docs/2026-05-23-verification/probe_findings.md`)
- Codex CLI smoke(P-76)
- 三个 Explore subagent 并行调研 gateway 源码
- 1 个我亲自验证的 P-69 dispatch.go 错误 dispatch 链(B-03)

所有 fix sketch 已经 **point to file:line + 给出 Go 代码片段**，但经 Codex 代码核对后不能原样直接 ship；必须按本文开头“Codex 代码核对修订”与上方修订后的 Phase 顺序执行。代码层面动手前,建议:

1. 起 PR 模板按 B-NN 拆,每 PR 单 bug + 单 e2e test
2. P-77 之后的 probe(angle 32 mixed text+tool_use stream / angle 38 N>1 stream / angle 46 embeddings 等)在 fix 落地后跑回归
3. 整个 fix wave 完成后,**Codex CLI smoke 必须接入 CI**,作为协议兼容性 gate
