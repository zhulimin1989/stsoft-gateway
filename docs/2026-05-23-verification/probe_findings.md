# 2026-05-23 探测新发现 bug 候选

> Live gateway = HEAD `7d8076e`(本会话所有 fix + parallel WIP merge),mockllm=localhost:18080
> Probe 数:42 个 unique scenario,覆盖 auth / decoders / streaming / cross-protocol / edge cases / boundary / concurrency / paths
> 探测期间禁修网关代码(goal mode 约束)

---

## 🔴 P0 / P1 严重度

### P-17 ❌ BUG-2 sibling fix 错误码 502 而非 400(SELF-INFLICTED REGRESSION)

#### 现象

`max_tokens > model.max_output` 触发 502 upstream_unavailable,而非 fix 文档承诺的 400 invalid_param。

```
$ curl -s -w "%{http_code}\n" POST /v1/chat/completions
  body: {"model":"gpt-4o","messages":[{"role":"user","content":"x"}],"max_tokens":17000}
→ 502 application/json
{"error":{"message":"Upstream provider is unavailable","type":"server_error","code":"upstream_unavailable","request_id":"ee145b30-..."}}
```

边界扫描:
| max_tokens | 状态 | 备注 |
|---|---|---|
| 100 / 1000 / 10000 / 16384 | 200 | 在 cap 内 |
| 17000 / 50000 / 99999 | **502** | gpt-4o max_output=16384,超 cap |

#### 根因

`routing/planner.go` 在 BUG-2 sibling 处返回 `*model.APIError{HTTPStatus: 400}`:

```go
if modelMaxOutput > 0 && rc.MaxTokens > modelMaxOutput {
    return nil, &model.APIError{HTTPStatus: 400, Code: "invalid_param", ...}
}
```

`dispatch/dispatch.go` 期望 `*routing.PlannerError`:

```go
plans, err := d.planner.Plan(planCtx, rc, d.catalog, d.keyPool)
if err != nil {
    var pe *routing.PlannerError
    if errors.As(err, &pe) {           // ← APIError 不是 PlannerError,不匹配
        d.handlePlannerError(w, rc, pe)
    } else {                            // ← 进这里
        rc.MarkFailure(..., http.StatusBadGateway)
        // 502 upstream_unavailable
    }
}
```

`*model.APIError` 不实现 `*routing.PlannerError` 接口,`errors.As` 返 false → 走 else 分支 → 502。

**这是本会话 commit `d6c5ee1` 自己引入的 regression**。单测只测了 `err != nil` 和 `err.Error()` 含字符串,**没测 HTTP status code 真实落地**。

#### 影响

客户发 max_tokens 超模型 cap → 502 而非 400。客户 SDK 看 5xx 触发指数退避无意义 retry,生产事故告警 false-positive。

#### 修复方案

**方案 A(推荐)** — Plan 返回 `*routing.PlannerError`,新增 Reason:

```go
// internal/routing/errors.go
const ReasonMaxTokensExceedsModelCap FilterReason = "max_tokens_exceeds_model_cap"

// internal/routing/planner.go (替换当前 return)
return nil, &PlannerError{
    Reason: ReasonMaxTokensExceedsModelCap,
    Model:  primaryModel,
    Attrs: map[string]any{
        "max_tokens_requested": rc.MaxTokens,
        "model_max_output":     modelMaxOutput,
    },
}

// internal/dispatch/dispatch.go handlePlannerError 加 case
case routing.ReasonMaxTokensExceedsModelCap:
    requested, _ := pe.Attrs["max_tokens_requested"].(int)
    capLimit, _ := pe.Attrs["model_max_output"].(int)
    d.responder.WriteError(w, rc, &model.APIError{
        HTTPStatus: 400,
        Type:       "invalid_request_error",
        Code:       "invalid_param",
        Param:      "max_tokens",
        Message:    fmt.Sprintf("max_tokens (%d) exceeds model's max_output_tokens (%d) for %q", requested, capLimit, pe.Model),
    }, "routing")
```

**方案 B** — dispatch 也处理 `*model.APIError`(向后兼容,但破坏 PlannerError 单点路由):

```go
var apiErr *model.APIError
if errors.As(err, &apiErr) {
    d.responder.WriteError(w, rc, apiErr.WithRequestID(rc.RequestID), "routing")
    return
}
```

**A 更结构化**,符合 Reason 体系。也方便 ScopedCB / fallback_matrix 后续按 Reason 处理。

#### TDD

```go
func TestPlanner_MaxTokensExceedsCap_StructuredError(t *testing.T) {
    ...
    plans, err := planner.Plan(ctx, rc, catalog, pool)
    var pe *PlannerError
    if !errors.As(err, &pe) {
        t.Fatalf("err must be PlannerError, got %T", err)
    }
    if pe.Reason != ReasonMaxTokensExceedsModelCap {
        t.Errorf("Reason=%q want max_tokens_exceeds_model_cap", pe.Reason)
    }
}

func TestE2E_MaxTokensExceedsCap_Returns400(t *testing.T) {
    resp := POST("/v1/chat/completions", body{max_tokens: 99999})
    if resp.StatusCode != 400 {
        t.Errorf("got %d want 400", resp.StatusCode)
    }
    var errBody struct{ Error struct{ Code, Param string } }
    json.NewDecoder(resp.Body).Decode(&errBody)
    if errBody.Error.Code != "invalid_param" || errBody.Error.Param != "max_tokens" {
        t.Errorf("wrong error: %+v", errBody.Error)
    }
}
```

---

### P-35/P-36 ⚠️ M-18 多 auth 检测有 hole(跨 scheme 双 auth 静默接受)

#### 现象

```
$ curl POST /v1/messages \
    -H "Authorization: Bearer tk-probe-key-001" \
    -H "x-api-key: tk-probe-key-001" \
    ...
→ 200(同时两种 auth 都传,gateway 静默用 Authorization,不报 400)
```

```
$ curl POST /v1/messages \
    -H "Authorization: Bearer wrong-key" \
    -H "x-api-key: tk-probe-key-001" \
    ...
→ 401(header 优先,x-api-key 即便正确也不被 fallback)
```

#### 根因

`internal/ingress/middleware.go` RejectMultipleAuthHeaders:

```go
for _, name := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
    if len(r.Header.Values(name)) > 1 {
        respkg.WriteProtocolErrorForPath(w, r.URL.Path, model.ErrMultipleAuthHeaders)
        return
    }
}
```

只检查 **每个 header 内部** 重复,不检查 **跨 header 共存**。 M-18 commit 注释说 "at most one auth header per request",但实现只保证每种 header 至多 1 次,而 Authorization + x-api-key + x-goog-api-key + ?key= 4 种 surface **可以同时各一**。

ExtractAPIKey 按优先级 first-match-wins,后面的被静默丢弃。攻击面:proxy disagreement(我先用 Auth,proxy 用 x-api-key,smuggling)。

#### 修复方案

```go
func RejectMultipleAuthHeaders(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        count := 0
        for _, name := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
            vals := r.Header.Values(name)
            if len(vals) > 1 {
                // 单 header 重复
                respkg.WriteProtocolErrorForPath(w, r.URL.Path, model.ErrMultipleAuthHeaders)
                return
            }
            if len(vals) == 1 {
                count++
            }
        }
        // Gemini ?key= query 参数也算 auth surface
        if r.URL.Query().Get("key") != "" {
            count++
        }
        if count > 1 {
            respkg.WriteProtocolErrorForPath(w, r.URL.Path, model.ErrMultipleAuthHeaders)
            return
        }
        next.ServeHTTP(w, r)
    })
}
```

#### TDD

需要新加 4 个测试组合:
- Auth + x-api-key 同时 → 400
- Auth + x-goog-api-key 同时 → 400
- x-api-key + x-goog-api-key 同时 → 400
- Auth + ?key= 同时 → 400

---

## 🟡 P2 / 中危(UX / 观测)

### P-4 / P-5 误导性 "Request body is not valid JSON"

```
$ POST {... "stop":true}    → 400 "Request body is not valid JSON"
$ POST {... "max_tokens":"ten"} → 400 "Request body is not valid JSON"
```

Body 实际 valid JSON,只是字段类型不匹配 struct。

#### 根因

7 个 decoder 用 `json.Unmarshal(data, &req)`,任何 unmarshal error 都 catch 成 `ErrInvalidJSON`,丢失字段信息。

#### 修复

```go
if err := json.Unmarshal(data, &req); err != nil {
    var typeErr *json.UnmarshalTypeError
    if errors.As(err, &typeErr) {
        return nil, &model.APIError{
            HTTPStatus: 400,
            Type:       "invalid_request_error",
            Code:       "invalid_param",
            Param:      typeErr.Field,
            Message:    fmt.Sprintf("%s must be %s, got %s", typeErr.Field, typeErr.Type, typeErr.Value),
        }
    }
    return nil, model.ErrInvalidJSON
}
```

涉及 7 个 decoder:openai / anthropic / gemini / responses / embedding / rerank / anthropic_count_tokens。

### P-6 不识别 role 静默 drop → 误导性 "messages must not be empty"

```
$ POST {... "messages":[{"role":"","content":"hi"}]}  → 400 "messages must not be empty"
$ POST {... "messages":[{"content":"hi"}]}            → 400 "messages must not be empty"
```

messages 明明非空,但被空 role 过滤后变 0。

#### 修复

每条 message 显式校验 role 非空 → `400 missing_param messages[N].role`。

### P-7a `content:null` silently accepted

```
$ POST {... "messages":[{"role":"user","content":null}]} → 200(走上游)
```

OpenAI/Anthropic spec 要求 content 非 null。等同 M-59 的 chat 版。

### P-39 response_format 任意 type 触发 capability filter

```
$ POST {... "response_format":{"type":"weird_unknown"}}
→ 422 capability_not_supported missing=json_mode
```

`hasJSONMode` 函数有兜底 `return len(rc.Std.ResponseFormat) > 0` — 任何非空 response_format 都触发 json_mode capability,即使 type 不在 {json_object, json_schema} 范围。客户看到 422 困惑,真正问题是 type 值无效应 400 invalid_param。

---

## 🟢 P3 / 低危

### P-3 空 function 定义触发 capability filter 而非 decoder 校验

```
$ POST {... "tools":[{"type":"function","function":{}}]}
→ 422 capability_not_supported missing=tools
```

decoder 应 400 `tools[N].function.name is required`,目前 BUG-4 filter 撞墙。

### P-10 tool_choice 非枚举值静默接受

```
$ POST {... "tool_choice":"invalid_string"} → 200(走上游)
```

OpenAI spec 限 tool_choice ∈ {auto, none, required, function_object}。gateway 不验证。

### P-37 X-Gateway-Responses-Mode header retired 但不报警

PR-22AN.13 说该 header 应警告 OR 拒。Live 测试:发该 header + Compatible binding + stateful 字段 → 200 happy。warn 日志可能在 stdout(未抓),strict mode 应 400 但 default 似乎不开。验证不充分。

---

## ✅ 验证为 OK 的设计选择(non-bug)

| Probe | 行为 | 评估 |
|---|---|---|
| P-1 全 POST endpoint 空 body | 5 个 endpoint 全 protocol-aware JSON envelope 400 | ✅ 设计正确 |
| P-9 stream:true on embeddings | 200(silent 忽略) | ✅ 设计选择(Embedding struct 无 stream 字段) |
| P-12 10 并发 same request | 全 200 < 200ms | ✅ 无 race |
| P-13 Unicode/emoji content | 200 | ✅ UTF-8 透传 |
| P-18~P-22 auth 多种 | 401 invalid_api_key / 401 missing_api_key | ✅ 正确分类 |
| P-23 SSE + include_usage | 3 chunks + Trailer X-Stream-Truncated:true(M-7 lenient) | ✅ |
| P-24 idempotency replay | 第二次返 X-Idempotent-Replayed: true | ✅ |
| P-25 200-char Idempotency-Key | 400 invalid_idempotency_key(M-10) | ✅ |
| P-26 1000-char model | 400 model_not_found | ✅ |
| P-29~P-31 Gemini 3 种 auth | 全 200 | ✅ |
| P-38 top_logprobs=21 | 400 invalid_param "must be in [0, 20]"(BUG-2 sibling 正确路径) | ✅ |
| P-40~P-42 Content-Type/path 边角 | lenient 行为符合 OSS consensus | ✅ |

---

## 总结

| 编号 | 严重度 | 类型 | session-introduced |
|---|---|---|---|
| **P-17** | 🔴 **P0** | BUG-2 sibling 错误码 502 而非 400 | **YES** — commit `d6c5ee1` |
| P-35/P-36 | 🔴 P1 | M-18 多 auth 检测漏 cross-scheme | partial — M-18 是 session-introduced 但 hole 是新发现 |
| P-4/P-5 | 🟡 P2 | 误导性 JSON 错误信息 | 否(预存) |
| P-6 | 🟡 P2 | role 缺失误导信息 | 否 |
| P-7a | 🟡 P2 | content:null 静默 | 否 |
| P-39 | 🟡 P2 | response_format type 兜底误判 | 否 |
| P-3 | 🟢 P3 | tools.function.name 缺失 | 否 |
| P-10 | 🟢 P3 | tool_choice 不枚举 | 否 |
| P-37 | 🟢 P3 | X-Gateway-Responses-Mode 验证不充分 | 否(待复测) |

**P-17 是 hot-burning regression** — 本会话引入,客户面立即可见(502 触发指数退避无意义 retry),应优先修。

**P-35/P-36** 是 M-18 fix 的 scope 漏 — session 部分引入,需补完整 RFC §11.6.2 语义。

其余 P-* 是非紧迫 UX/观测改进,可批量后修。

---

## 第 2 轮(self-replicating cron,one-shot 链)

### P-43 SSE 客户中途断流(angle 9)— ⚠️ 观察受限

**Request**:
```
curl -sN --max-time 0.05 -X POST /v1/chat/completions
  body: {"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}],"max_tokens":10}
```

`--max-time 0.05` = 50ms 后 curl 强制断流。

**Response**: curl exit=28 (Operation timeout)。从 client 端看不到任何 body(已断)。

**期望 gateway 内部行为**:`rc.DisconnectStage = "stream_mid"` 或 `"stream_start"`(取决于已发字节数),`rc.StreamEndReason = "client_disconnect"`。

**Verdict**: ⚠️ **inconclusive**。本机 gateway STDOUT 流向 PowerShell 窗口(而非 logs/gateway.log),无法 grep 历史日志确认 disconnect_stage 是否正确设置。Redis 的 `gw2:req:finalized:*` 只 stash settle token,无 disconnect 字段。

**Follow-up**:
- 把 gateway STDOUT 重定向到 logs/gateway.log,或加 admin endpoint dump rc 状态
- 或在 BufferedEmitter 末端加 inspector hook(test-only)

### P-44 X-Stream-Truncated trailer 在 normal end 上是否 ABSENT(angle 15)— ✅ PASS

**Request**(normal end with [DONE]):
```
curl -sv --max-time 5 POST /v1/chat/completions
  body: {"model":"gpt-5-mini","stream":true,"messages":[{"role":"user","content":"hi"}],"max_tokens":10}
```

mockllm 对 gpt-5-mini 用默认 stream scenario,**emit `data: [DONE]` 终止符**。

**Response headers**:
```
HTTP/1.1 200 OK
Trailer: X-Stream-Truncated        ← header 声明 trailer 字段会存在
Content-Type: text/event-stream
Transfer-Encoding: chunked
```

**Response body tail**:
```
...
data: {"...","finish_reason":"length"}

data: [DONE]
```

**Trailers received (verbose curl 抓)**:
- `Trailer: X-Stream-Truncated` ← 仅 header 声明
- 实际 trailer block: **无 `X-Stream-Truncated: true` 值**

**Verdict**: ✅ M-7 C3 行为正确。`saw_terminal=true` → 不写 trailer value。客户端拿到干净 SSE 流 + [DONE],debug 工具看 Trailer 声明但无 truncated 标记。

对比 P-23b(truncated 路径 — mockllm 在 gpt-4o 默认 stream scenario 不发 [DONE]):trailer 实际 `X-Stream-Truncated: true`。两路径都正确。


### P-45 /v1/messages/count_tokens 路径(angle 10)— ⚠️ 部分验证

**Request**:
```
POST /v1/messages/count_tokens
  body: {"model":"gpt-4o","messages":[{"role":"user","content":"hello world"}]}
```

**Response**:
```
400 application/json
{"error":{"code":"upstream_client_error","message":"Upstream returned 404",
          "metadata":{"upstream_raw":"404 page not found\n","upstream_status":404,...},
          "type":"invalid_request_error"},
 "type":"error"}
```

**分析**:
- ✅ BUG-13 envelope fix 工作 — 用 Anthropic 形 `type:"error"` 外层(非 OpenAI 平 envelope),路径 HasPrefix 匹配 `/v1/messages/*`
- ✅ Gateway 把 `count_tokens` 透传给 upstream(未本地计算,合理 — gateway 不是 tokenizer 真值源)
- ⚠️ mockllm 未实现 `/openai/v1/messages/count_tokens`,返 404,gateway 包成 `upstream_client_error`
- ⚠️ `upstream_raw` 内容泄漏到客户端(`disclosure=transparent` 模式下,合规)。anonymized 模式应 scrub。需 separate probe 切换 disclosure 验证。

**Verdict**: ✅ envelope 形态正确;实际功能要求 upstream 支持 count_tokens 才能验证返回的 token 数。

### P-46 Idempotency 同 key 不同 body(angle 4)— ✅ 409 conflict 正确

**Request 1**:`Idempotency-Key: probe-46-uniq-X` + body `{"messages":[{"content":"hi"}]}` → **200**

**Request 2**:同 IK + body `{"messages":[{"content":"bye"}]}`(body 改) → **409**

```
{"error":{"message":"Idempotency key reused with different request body",
          "type":"invalid_request_error","code":"idempotency_conflict",...}}
```

**Verdict**: ✅ idempotency_conflict 检测正常,HTTP 409 + invalid_request_error type 符合 OpenAI 风格。

### P-47 跨协议 Anthropic in → OpenAI up tool_use 历史(angle 3)— ✅ tool_use_id roundtrip 正确

**Request** `/v1/messages` body:
```json
{"model":"gpt-5-mini","max_tokens":50,"messages":[
  {"role":"user","content":"weather in tokyo"},
  {"role":"assistant","content":[{"type":"tool_use","id":"toolu_42","name":"get_weather","input":{"city":"Tokyo"}}]},
  {"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_42","content":"sunny 25C"}]}
]}
```

**Upstream received(mockllm)** — gateway 转 OpenAI shape:
```json
{
  "model":"gpt-5-mini",
  "messages":[
    {"role":"user","content":"weather in tokyo"},
    {"role":"assistant","tool_calls":[{"id":"toolu_42","type":"function",
      "function":{"name":"get_weather","arguments":"{\"city\":\"Tokyo\"}"}}]},
    {"role":"tool","content":"sunny 25C","tool_call_id":"toolu_42"}
  ],
  "max_completion_tokens":50
}
```

**Verdict**: ✅ 跨协议 tool 历史完整 roundtrip:
- `tool_use_id="toolu_42"` 透传不变(`id` 字段 + `tool_call_id` 双侧)
- Anthropic `tool_use` block → OpenAI `tool_calls` array,arguments stringify 成 JSON
- Anthropic `tool_result` block → OpenAI `role:"tool"` message
- `max_tokens` → `max_completion_tokens`(新版 OpenAI 字段)

### P-48 metadata / tags 透传(angle 13)— ✅ 设计正确(chat 不外发)

**Request**:
```
POST /v1/chat/completions
{"model":"gpt-4o","messages":[...],"metadata":{"team":"qa","env":"probe"},"tags":["test","P-48"]}
```

**Response**: 200 happy。

**Upstream received**(mockllm):
```json
{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":10}
```

**Verdict**: ✅ metadata / tags 不外发给 OpenAI `/v1/chat/completions`(spec 不支持该字段),但 gateway 内部 `rc.Metadata` / `rc.Tags` 已捕获(将由 UsageEvent.Metadata / Tags emit)。这是 by-design 的 internal-observation-only 字段。

对 `/v1/responses` 路径,OpenAI spec 支持 metadata,需 separate probe 验证 pass-through。


---

## 第 3 轮(用 real SDK 探测)

### P-49 OpenAI Node SDK chat.completions non-stream — ✅ PASS

```js
const client = new OpenAI({ apiKey: "tk-probe-key-001", baseURL: "http://localhost:8082/v1" });
const r = await client.chat.completions.create({
  model: "gpt-4o",
  messages: [{ role: "user", content: "hi from SDK probe" }],
  max_tokens: 10,
});
```

Result: 200 + SDK 解析成 `ChatCompletion` 对象,no throw,`r.choices[0].message.content = "hello from mockllm"`,`r.usage = undefined`(mockllm 不返 usage,SDK 容忍)。

**Verdict**: ✅ OpenAI SDK ↔ gateway wire 完整兼容。

### P-50 OpenAI Node SDK streaming + tools — ✅ PASS

```js
const stream = await client.chat.completions.create({ model: "gpt-5-mini", stream: true, tools: [...], ... });
for await (const chunk of stream) { ... }
```

3 chunks 全部解析,SDK 无 throw。BUG-FC-001 lock-in 测试无法在此触发(mockllm 默认 stream 不发 tool_calls),需 seed 具体 tool-stream scenario 才能验证 arguments 累积。前文 P-44 已经走 raw curl 验证 normal end trailer 行为。

**Verdict**: ✅ SDK streaming 无 crash;BUG-FC-001 单元/e2e GREEN,production-live 验证需 OpenAI 真实上游(scope 之外)。

### 🔴 P-51 Anthropic SDK 触发 M-18 跨 scheme 双 auth hole(real-world LIVE 复现)

#### 现象

用官方 Anthropic Node SDK:
```js
const client = new Anthropic({ apiKey: "tk-probe-key-001", baseURL: "http://localhost:8082" });
await client.messages.create({ model: "gpt-4o", max_tokens: 10, messages: [{ role: "user", content: "hi" }] });
```

→ **401 invalid_api_key "API key not found"**

但同样 endpoint + 同样 X-Api-Key header 用 curl:
```
curl -X POST .../v1/messages -H "X-Api-Key: tk-probe-key-001" ...
→ 200 OK
```

SDK 失败的根因 — fetch hook 捕获实际发出的 headers:
```
authorization: Bearer cr_***REDACTED***       ← SDK 从环境变量 ANTHROPIC_AUTH_TOKEN 自动注入
x-api-key: tk-probe-key-001                   ← 显式配置的 apiKey
```

**SDK 同时发了 Authorization Bearer + X-Api-Key 两个 auth header**。

#### 根因(2 个 + 影响放大)

1. **Anthropic Node SDK 默认行为**:若 ENV 里有 `ANTHROPIC_AUTH_TOKEN`,SDK **同时**发送 Authorization Bearer(env)+ X-Api-Key(constructor.apiKey)。SDK 不视作冲突。
2. **Gateway M-18 fix 的 hole**(已在 P-35/P-36 静态发现,这里 real-world 真复现):`RejectMultipleAuthHeaders` 只检查同名 header 重复,不检查跨 scheme 共存。所以两 header 都通过 middleware。
3. **Gateway ExtractAPIKey 优先级**:Authorization > X-Api-Key。SDK 注入的 Bearer 不在 keymeta → 401。用户配置的 X-Api-Key 被静默丢弃。

影响放大:任何运行在 Claude Code / Codex / 其他 Anthropic 工具环境内的用户脚本,如果 ENV 已有 `ANTHROPIC_AUTH_TOKEN`,用 Anthropic SDK 调网关一律 401,**用户无从排查**(他们以为只发了 apiKey)。

#### 修复方案

跟 P-35/P-36 一致 — `RejectMultipleAuthHeaders` 改 cross-scheme 计数:

```go
func RejectMultipleAuthHeaders(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        count := 0
        for _, name := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
            vals := r.Header.Values(name)
            if len(vals) > 1 {
                respkg.WriteProtocolErrorForPath(w, r.URL.Path, model.ErrMultipleAuthHeaders)
                return
            }
            if len(vals) == 1 { count++ }
        }
        if r.URL.Query().Get("key") != "" { count++ }
        if count > 1 {
            respkg.WriteProtocolErrorForPath(w, r.URL.Path, model.ErrMultipleAuthHeaders)
            return
        }
        next.ServeHTTP(w, r)
    })
}
```

修复后,Anthropic SDK + ENV ANTHROPIC_AUTH_TOKEN 的用户会看到 400 multiple_authorization_headers,**比 401 invalid_api_key 容易理解**。错误信息再提示"unset ANTHROPIC_AUTH_TOKEN env var or pass `authToken: null` to SDK constructor"就完美了。

#### TDD

```go
func TestRejectMultipleAuthHeaders_BearerAndXApiKey_Reject400(t *testing.T) {
    req := httptest.NewRequest("POST", "/v1/messages", nil)
    req.Header.Set("Authorization", "Bearer foo")
    req.Header.Set("X-Api-Key", "bar")
    w := httptest.NewRecorder()
    h := RejectMultipleAuthHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
    h.ServeHTTP(w, req)
    if w.Code != 400 { t.Errorf("got %d want 400", w.Code) }
}
// + similar for Bearer+X-Goog-Api-Key, X-Api-Key+X-Goog-Api-Key, Bearer+query key=
```

**Verdict**: 🔴 **P1 — 比 P-35/P-36 严重**,因为这是 real-world SDK 用户复现路径。**修复优先级紧仅次于 P-17**(BUG-2 sibling 502 regression)。


---

## 第 4 轮(SDK probes 受阻 + Redis/DB 全清重 seed)

### 环境重建

User 命令清 Redis + PG。FLUSHDB + TRUNCATE 全部 PG 表 → fresh state。

**重 seed mockllm-only fixture**(`D:\tmp\seed-mockllm-v3.mjs`):
- 10 providers,全部 base_url 指 `http://127.0.0.1:18080/<provider>`(mockllm),不再有任何真上游
- 8 个 model catalog(gpt-4o, gpt-5-mini, gpt-4.1, claude-sonnet-4-6, claude-opus-4-7, gemini-2.0-pro, deepseek-chat, kimi-k2.6)
- Flat KeyPoolEntry schema(per-provider hash `gw:keypool:<provider>` field=key_id,value=schema_version=1 flat JSON)
- gw:platform:config disclosure_policy.mode=transparent

**关键发现**:redis-cli 用 shell-quoted `'<json>'` 会把单引号转义错;改用 spawnSync `-x` 从 stdin 读 JSON value 解决。**Seed 脚本踩雷:文档 + 后续 reuse**。

### P-52(占位 — M-18 hole 已 P-51 记录,无需重复)

---

## 第 6 轮(round-6 — SDK 探测 models.list / embeddings / cross-protocol)

环境复用 round-5 重建:gateway @ localhost:8082 健康 200,mockllm @ localhost:18080,8 个 catalog model,probe key `tk-probe-key-001`。SDK 模板 `D:\tmp\sdk-probe\`(openai SDK + @anthropic-ai/sdk 已 install)。

### P-52(实) OpenAI SDK `client.models.list()` — ✅ PASS

**目的**:验证 `GET /v1/models` 能被 OpenAI Node SDK 的 typed ListResponse iterator 正确反序列化。

**Probe**:`D:\tmp\sdk-probe\p52.mjs`

**Result**:

```json
{ "ok": true, "count": 8, "sample": ["deepseek-chat", "claude-opus-4-7", "gpt-5-mini", "gemini-2.0-pro", "gpt-4.1"] }
```

count=8 与 seed catalog 一致。字段 `id` / `object` / `owned_by` / `created` 齐。

**Verdict**: ✅ 兼容 OpenAI SDK。

### P-53 OpenAI SDK `embeddings.create` 未注册 model — ✅ PASS(envelope clean)

**目的**:Catalog 无 `text-embedding-3-small`,验证错误是 4xx invalid_request 而非 502/503。

**Probe**:`D:\tmp\sdk-probe\p53.mjs`(`model: "text-embedding-3-small"`)。

**Result**:

```json
{ "ok": false, "status": 400, "code": "model_not_found", "type": "invalid_request_error", "param": "model" }
```

SDK 把错误类型化成 `BadRequestError`,`param=model` 也对。

**Verdict**: ✅ 错误 envelope 与 OpenAI 官方对齐;未注册 model 走 4xx 不会泄漏 5xx。

### P-54 Anthropic SDK `/v1/messages` + tools (非 stream) — ✅ PASS

**目的**:tool_use 块端到端通过 gateway → mockllm Anthropic → SDK 反序列化。

**Probe**:`D:\tmp\sdk-probe\p54.mjs`,`tool_choice: {type: "any"}`(用 any 因为 mockllm 当前只在 type=="any" 时返回 tool_use)。

**Result**:

```json
{
  "ok": true,
  "stop_reason": "tool_use",
  "contentTypes": ["tool_use"],
  "tool_name": "get_weather",
  "tool_input": { "city": "Tokyo" },
  "usage": { "input_tokens": 10, "output_tokens": 20 }
}
```

SDK 正确识别 content_block.type=="tool_use",id / name / input 字段齐。stop_reason="tool_use" 也对。

**Mockllm fidelity gap**(非 gateway bug):`cmd/mockllm/main.go:937 anthropicToolChoiceAny` 当前只在 `tool_choice.type=="any"` 时触发 tool_use 返回。Anthropic 真实 wire 支持 4 种 tool_choice 值(`auto` / `any` / `tool` / `none`),`auto` 在 prompt 明显需要 tool 的情况下也应返回 tool_use。本轮 time-box 不扩 mockllm,记入后续工作。

**Verdict**: ✅ Gateway 透传 tool_use 正确。

### P-55 Cross-protocol — OpenAI SDK → Anthropic upstream — ✅ PASS

**目的**:`POST /v1/chat/completions` 用 `model: "claude-sonnet-4-6"`,gateway 应路由到 anthropic mockllm,response 应转回 OpenAI shape。Tests inbound 解码 + 出向转 Anthropic body + 回向 Anthropic→OpenAI 转响应。

**Probe**:`D:\tmp\sdk-probe\p55.mjs`(普通 chat,system + user message)。

**Result**:

```json
{
  "ok": true,
  "model": "claude-sonnet-4-6",
  "finish_reason": "stop",
  "role": "assistant",
  "content_sample": "hello from mockllm",
  "usage": {
    "prompt_tokens": 10, "completion_tokens": 20, "total_tokens": 30,
    "input_tokens": 10, "output_tokens": 20,
    "_gateway": {
      "provider": "anthropic",
      "routing_strategy": "priority",
      "routing_reason": "platform_default",
      "token_source": "provider",
      "provider_gate_decision": "pass",
      "latency_ms": 8
    }
  }
}
```

观察:
1. `finish_reason: "stop"` ← Anthropic `end_turn` 映射到 OpenAI `stop`(M-11 mapping 在 live wire 上工作)
2. `role: "assistant"` + `content: "hello from mockllm"` ← Anthropic content blocks 被 flatten 成 OpenAI plain string content
3. `usage` 双标:OpenAI 的 `prompt_tokens / completion_tokens / total_tokens` 和 Anthropic 原始 `input_tokens / output_tokens` 同时存在 — backward-compat
4. `usage._gateway` 透明披露(seed disclosure_policy.mode=transparent)— 暴露 provider / routing / latency。生产应 anonymized,seed 是 debug 选项,**非 bug**

**Verdict**: ✅ 跨协议链路完整。

### 下轮重点

- angle 14:OpenAI SDK stream + tools — mockllm openai stream 当前只支持 `{"content":...}` delta(`cmd/mockllm/main.go:565-567`),需扩 mockllm `Chunk` 类型加 `tool_call_delta`,且要 WebFetch OpenAI SSE spec 核对再改
- angle 17:Anthropic SDK stream + tools — mockllm anthropic stream 当前只 emit text content_block(`cmd/mockllm/main.go:613`),需扩为支持 tool_use content_block_start + input_json_delta 序列(real Anthropic wire spec)
- angle 18:`first_token_timeout_ms` 探测 — 用 mockllm `first_token_delay_ms` scenario 触发超时,验证 gateway 502/504 envelope

---

## 第 7 轮(round-7 — 输入校验 / max_body / 错误 envelope 系统检查)

### P-56 max_body_size — ✅ PASS

**Probe**:`D:\tmp\sdk-probe\p56.mjs`,11 MiB user content,seed `max_body_size=10 MiB`(10485760)。

**Result**:

```json
{ "status": 413, "code": "payload_too_large", "type": "invalid_request_error", "message": "Request body exceeds maximum allowed size" }
```

**Verdict**: ✅ 413 而非 5xx,envelope 干净,SDK 错误类型化正确。

### P-57 malformed JSON body — ✅ PASS

**Probe**:`D:\tmp\sdk-probe\p57.mjs`,raw `fetch` POST `{not valid json,`。

**Result**:

```json
{
  "status": 400,
  "contentType": "application/json",
  "body": {
    "error": {
      "message": "Request body is not valid JSON",
      "type": "invalid_request_error",
      "code": "invalid_request",
      "request_id": "2f6a0604-..."
    }
  }
}
```

**Verdict**: ✅ 400 + 标准 envelope 含 `request_id`(便于客户端排障)。

### P-58 missing required fields — ✅ PASS

**Probe**:`D:\tmp\sdk-probe\p58.mjs`,5 个 case:

| 输入 | 状态 | code | param | message |
|---|---|---|---|---|
| `{}` | 400 | `missing_param` | `model` | "model is required" |
| `{model: "gpt-4o"}` | 400 | `missing_param` | `messages` | "messages is required" |
| `{messages: [...]}` | 400 | `missing_param` | `model` | "model is required" |
| `model="no-such-model"` | 400 | `model_not_found` | `model` | "Model not found in catalog" |
| `{model:"gpt-4o", messages:[]}` | 400 | `missing_param` | `messages` | "messages is required" |

**Verdict**: ✅ 全部 4xx,param 字段精确指向问题字段(OpenAI envelope 兼容)。

### P-59 🟡 输入校验漏洞 — message content 形状不严格

**Probe**:`D:\tmp\sdk-probe\p59.mjs`,8 个 edge case 探测 message 形状校验。

| Case | Gateway 返回 | 应当 | Gap |
|---|---|---|---|
| `user.content=null` | **200** | 400 | 🟡 应拒 |
| `user.content=""` | **200** | 200 ✅ | OK(空字符串可接受,有歧义,prod 实现各异) |
| `user.content=[]` | **200** | 400 | 🟡 应拒(content parts 必须 ≥1) |
| user 缺 content 字段 | **200** | 400 | 🟡 应拒(content 必填) |
| assistant + tool_calls + content=null | **200** | 200 ✅ | OK(合法 - tool_calls 场景下 null content 允许) |
| `role="wizard"` 未知角色 | **200** | 400 | 🟡 应拒(role enum) |
| 缺 role 字段 | 400 ⚠️ | 400 ✅ | 但 message 误导(返回 "messages must not be empty",应为 "role is required") |
| `content=42`(数字) | **200** | 400 | 🟡 应拒(必须 string 或 array) |

**Analysis**:

`internal/ingress/decoder_chat.go`(读 OpenAI 入站协议)对 messages 的形状校验过于宽松:
- 接受 `content: null` 和 `content: <number>` — 应拒
- 接受 `content: []` 空数组 — 应拒  
- 接受未知 `role` 值 — 应拒
- 缺 `role` 时报 "messages must not be empty",消息不准确

**Severity**: 🟡 **P2 — 校验软糖**。这不会让 gateway crash 或泄漏数据,但:
- 上游收到这种半完整请求,行为不确定(mockllm "正好"返回 200,真上游会 400)
- 客户端 SDK 用户依赖 gateway 给出 OpenAI 兼容错误 envelope,gateway 放行后真上游报错,debug 路径错乱
- 安全:有些 SDK 默认会"宽容"地把 content 字段从其他类型 cast 成 string;gateway 让步可能放过攻击载荷

**OpenAI 官方 spec 参考**(基于已知):
- `messages[].role` 必填,enum: `system|user|assistant|tool|developer`
- `messages[].content` user role:必填,`string` 或 `Array<ContentPart>`,**禁 null / number**
- `messages[].content` assistant role:nullable 当且仅当 `tool_calls` 存在
- 空 content_parts 数组应被拒

**Repro**:`node D:\tmp\sdk-probe\p59.mjs`

**修复方向**(不在本轮 — goal 模式不动 gateway 代码):
- `internal/ingress/decoder_chat.go` 加强 message 校验
- 改 decoder 接受时强类型反序列化 + 显式 nullable 标记
- "缺 role 字段"那条要 fix 错误 message 文案 ("role is required" 而非 "messages must not be empty")

**Verdict**: 🟡 **P2 校验漏洞 8 case ▸ 5 case 应拒被放行,1 case 错误 message 误导**。Bug 候选记录,等 goal 模式结束统一修。

### 下轮重点

- angle 14:OpenAI SDK stream + tools(mockllm 需扩 `tool_call_delta` chunk)
- angle 17:Anthropic SDK stream + tools(mockllm 需扩 content_block_start tool_use + input_json_delta)
- angle 18:`first_token_timeout_ms` 探测
- angle 25:`tools` 字段形状校验(parameters 必填?function 必填?function.name 缺?)
- angle 26:`response_format: {type: "json_object"}` + `json_schema` 形状校验
- angle 27:`stream_options.include_usage: true` 但 stream=false → 应 400 或忽略?

---

## 第 8 轮(round-8 — mockllm tool_calls SSE 扩展 + BUG-FC-001 OpenAI 协议 live 验证)

### 用户授权 (2026-05-23 19:30) — 代理 7897

WebFetch 被企业 SSL 拦截。用户提供本机代理端口 `7897`(clash 路径),`HTTPS_PROXY=http://127.0.0.1:7897` + curl `-k` 绕 CRYPT_E_REVOCATION_OFFLINE。已缓存:
- `/d/tmp/wire-specs/openai-openapi.yaml` (2.7 MB)
- `/d/tmp/wire-specs/anthropic-messages-streaming.html` (1.5 MB)
- `/d/tmp/wire-specs/anthropic-messages.html` (548 KB)

下游 round 离线 Read / Grep 即可,不再联网。

### mockllm 扩展(per memory 例外条款)

**对照 OpenAI OpenAPI spec**(`ChatCompletionMessageToolCallChunk` schema,line 40612):

```yaml
ChatCompletionMessageToolCallChunk:
  properties:
    index:                      # required
      type: integer
    id:                          # only first chunk
      type: string
    type:                        # only first chunk, enum [function]
      type: string
    function:
      properties:
        name:                    # only first chunk
          type: string
        arguments:               # accumulating fragment
          type: string
  required: [index]
```

**改 `cmd/mockllm/main.go`**:
1. `StreamChunk` 加字段 `ToolIndex / ToolID / ToolName / ToolArgsFragment`(opt)
2. `writeOpenAIStream` 加 `case "tool_call_delta"` 输出符合 wire spec 的 SSE frame:
   - 首 chunk(ToolID 非空): `{role:"assistant", tool_calls:[{index, id, type:"function", function:{name, arguments:""}}]}`
   - 续 chunk: `{tool_calls:[{index, function:{arguments:"<frag>"}}]}`(无 id/name/role)
3. `handleOpenAIChat` stream 分支:`forceTool && !streamHasToolCallDelta(sc.Stream)` 时合成默认序列(4 个 fragment + usage + done),`streamFinish="tool_calls"`
4. `streamHasToolCallDelta` helper 防止覆盖已有显式 scenario

**TDD**:`cmd/mockllm/main_test.go::TestWriteOpenAIStream_ToolCallDeltaWire` —
- 验证首 chunk 含 `id` + `type:"function"` + `function.name`
- 验证 `"id":"call_abc"` 在整个 stream 只出现 1 次(后续 chunk 不应重复)
- **累加 function.arguments 跨所有 SSE frame → 必须等于 `{"city":"Tokyo"}` 且 `json.Unmarshal` 成功** ← 核心 contract
- 验证 done frame `finish_reason=tool_calls` 和终结 `[DONE]`

`go test -count=1 ./cmd/mockllm/...` PASS。

### P-60 OpenAI SDK stream + tools — ✅ PASS (BUG-FC-001 mirror live verified)

**Probe**:`D:\tmp\sdk-probe\p60.mjs` — OpenAI Node SDK `chat.completions.create({stream: true, tools, tool_choice: "required"})`,model=gpt-4o → openai mockllm。

**结果**:

```json
{
  "ok": true,
  "frame_count": 6,
  "finish_reason": "tool_calls",
  "tools": {
    "tool_undefined": {
      "id": "call_mock_1",
      "name": "get_weather",
      "args_raw": "{\"city\":\"Shanghai\"}",
      "args_parsed": { "city": "Shanghai" },
      "parse_err": null
    }
  }
}
```

**Verdict**:
- ✅ 6 个 SSE frame(1 首 tool chunk + 3 续 fragment chunk + 1 usage + 1 done)
- ✅ `finish_reason="tool_calls"` 正确
- ✅ 跨 4 段 fragment(`""` → `"{\"ci"` → `"ty\":\"Sh"` → `"anghai\"}"`)累加后是 `"{"city":"Shanghai"}"`
- ✅ `JSON.parse(args_raw)` 成功 → `{city:"Shanghai"}`
- ✅ gateway 透传 tool_calls 分片,没引入 BUG-FC-001 形态的占位空对象 / 多余 `{}` 污染

**这是 BUG-FC-001 在 OpenAI 协议侧的 live 验证**:之前的 fix (commit 17540a0) 只有 unit test 锁过 Anthropic 路径的 placeholder 处理。本轮通过实际 OpenAI Node SDK 跨 6 个 SSE frame 消费验证,确认 gateway 对 tool_calls 分片转发的契约在 wire 上 hold。SDK 客户端无需任何特殊处理就能 parse 出有效 JSON。

**Repro**:
```bash
go build -o bin/mockllm ./cmd/mockllm
# restart mockllm
node /d/tmp/sdk-probe/p60.mjs
```

### 下轮重点

- angle 17:Anthropic SDK stream + tools — mockllm 扩 content_block_start tool_use + input_json_delta 序列(对照 anthropic-messages-streaming.html SSE 事件 spec)+ TDD
- angle 18:first_token_timeout_ms 触发(用 scenario first_token_delay_ms=35000,seed timeout=30000 → 期望 504 / 502 envelope)
- angle 25:tools 字段 shape 校验
- angle 27:stream_options.include_usage + stream=false 组合

---

## 第 9 轮(round-9 — mockllm Anthropic tool_use SSE 扩展 + BUG-FC-001 跨协议侧验证 + Gateway formatter 字段剥离 P1)

### mockllm 扩展(per memory 例外条款)

**对照 anthropic-messages-streaming.html**(`/d/tmp/wire-specs/`):

```
event: message_start
event: content_block_start  { content_block: { type: "tool_use", id, name, input: {} } }
event: content_block_delta  { delta: { type: "input_json_delta", partial_json: "..." } } × N
event: content_block_stop
event: message_delta        { delta: { stop_reason: "tool_use" }, usage: { output_tokens } }
event: message_stop
```

**改 `cmd/mockllm/main.go`**:
1. 新增 `writeAnthropicStreamTool(w, sc, model, toolName)` — emit 真实 6 段 SSE 事件,含 `event:` line + `data:` line(原 writeAnthropicStream 缺 event: line 也是 fidelity gap,本轮不动它)
2. 关键 wire 形状:
   - `content_block_start` 携带 `input:{}` 空对象占位 ← BUG-FC-001 核心
   - 3 个 `content_block_delta` 切片 `partial_json`:`{\"ci` / `ty\":\"Tok` / `yo\"}` ← 累加 = `{"city":"Tokyo"}`
   - `message_delta` `stop_reason:"tool_use"`
3. `handleAnthropic` stream 分支:`anthropicToolChoiceAny(req.ToolChoice)` 真 → 走 `writeAnthropicStreamTool`,否则原 `writeAnthropicStream`

**TDD**:`TestWriteAnthropicStream_ToolUseWire` 锁契约 —
- 6 个 event 类型按顺序出现
- content_block_start 含 `type:"tool_use"` + `name:"get_weather"` + `input:{}` 占位
- **累加 partial_json 跨所有 SSE frame → 必须 `{"city":"Tokyo"}` 且 `json.Unmarshal` 成功** ← BUG-FC-001 contract
- message_delta 有 `stop_reason:"tool_use"`

`go test -count=1 ./cmd/mockllm/...` PASS。

### P-61 Anthropic SDK stream + tools — 部分通过 + 🔴 P1 候选 bug 发现

**Probe**:`D:\tmp\sdk-probe\p61.mjs`(高级 `client.messages.stream()`)+ `p61b.mjs`(低级 `client.messages.create({stream:true})`)。

**重要前置**:在 shell `unset ANTHROPIC_AUTH_TOKEN ANTHROPIC_BASE_URL`(memory permission #14)— 否则 SDK 自动注入用户级 token 走 P-51 老路被网关 401。

#### P-61a 高级 MessageStream API → ❌ FAIL(高级 helper 崩)

```
AnthropicError: Cannot read properties of undefined (reading 'push')
  at MessageStream._MessageStream_accumulateMessage (.../MessageStream.mjs:464:34)
```

#### P-61b 低级 stream iterator → ✅ PASS

```json
{
  "event_sequence": ["message_start","content_block_start","content_block_delta","content_block_delta","content_block_delta","content_block_stop","message_delta","message_stop"],
  "stop_reason": "tool_use",
  "tool_use_meta": { "id": "toolu_mock_1", "name": "get_weather", "placeholder_input": {} },
  "accumulated": {
    "block_0": {
      "partial_json_raw": "{\"city\":\"Tokyo\"}",
      "parsed": { "city": "Tokyo" },
      "parse_err": null
    }
  }
}
```

- ✅ 8 个 SSE event 完整 forward
- ✅ content_block_start 含 `input:{}` 占位(BUG-FC-001 核心 wire 形状)
- ✅ 3 段 partial_json 累加 = `{"city":"Tokyo"}` 完美 JSON parse
- ✅ stop_reason="tool_use"

#### 🔴 P1 候选 bug:Gateway Anthropic formatter 剥 message_start 关键字段

**Repro**:

```bash
curl -sS -X POST http://localhost:8082/v1/messages \
  -H "x-api-key: tk-probe-key-001" \
  -d '{"model":"claude-sonnet-4-6","max_tokens":256,"stream":true,"messages":[{"role":"user","content":"hi"}]}' \
  | head -3
```

Gateway 转发后的 `message_start`:

```json
{"message":{"id":"msg_stream","model":"claude-sonnet-4-6","role":"assistant","type":"message","usage":{"input_tokens":10,"output_tokens":0}},"type":"message_start"}
```

mockllm(=真实 Anthropic wire shape)发出:

```json
{"type":"message_start","message":{"id":"msg_tool_mock_1","type":"message","role":"assistant","model":"...","content":[],"stop_reason":null,"stop_sequence":null,"usage":{...}}}
```

**缺失字段**:`content:[]`、`stop_reason:null`、`stop_sequence:null`

**影响**:Anthropic SDK 高级 `MessageStream` helper(@anthropic-ai/sdk lib/MessageStream.mjs:464)在 accumulate 阶段需要 `message.content` 是数组才能 push content_block;gateway 剥光后 SDK 抛 `Cannot read properties of undefined (reading 'push')`。任何用 SDK 高级 helper 流式消费 Anthropic 协议的客户端都受影响 — **不止 tool_use,普通 text 流也复现**(已 curl 验证非 tool 路径同样剥)。

**Severity**: 🔴 **P1 — 兼容性硬伤**
- 影响范围:任何走 `/v1/messages` 流式 + 用 @anthropic-ai/sdk 高级 `messages.stream()` API 的客户端
- 工作回避:downgrade 到 `messages.create({stream:true})` 低级 iterator(✅ P-61b 已证可绕过)
- 标准修复:`internal/response/formatter_anthropic.go`(或 SSE 响应路径)应保留 message_start 原始字段,不删 `content/stop_reason/stop_sequence`,即便它们是 `[]` / `null`

**修复方向**(本轮 goal 模式不动 gateway 代码,记 bug 候选):
- 找到 Anthropic SSE message_start 序列化点(可能在 response/formatter_anthropic.go 或 stream_responder)
- 改 json.Marshal struct 加 `omitempty` 移除 或确保字段存在
- 加 e2e test:`TestAnthropicStreamMessageStartPreservesContentEmptyArray`

**Verdict**: 🔴 **P1 bug 候选**。BUG-FC-001 的 wire 累加契约在 gateway 上 hold ✅,但 message_start 字段剥离独立破坏 SDK 高级 helper。两条 issue 正交,都得修。

### Memory 授权 #14/#15 更新

- #14:禁用 `ANTHROPIC_AUTH_TOKEN` / `ANTHROPIC_BASE_URL` env(user 强调,token 已被 P-51 暴露需 redact)
- #15:所有 provider base_url 必须 = `http://127.0.0.1:18080/*`(sanity check passed:10 个 provider 全 mockllm)

### 下轮重点

- 🔴 P-61 P1 bug 复现到 e2e test,等 goal 模式结束修 formatter_anthropic
- angle 18:first_token_timeout_ms 触发
- angle 25:tools 字段 shape 校验(parameters/function 缺各种字段)
- angle 27:stream_options.include_usage + stream=false 组合
- angle 28:Gemini SDK stream + tools(@google/generative-ai)— mockllm Gemini stream 当前只 emit text,需扩 functionCall 序列

---

## 第 10 轮(round-10 — tools shape 校验软糖 + Gemini SDK 不可用 + first_token_timeout 失效)

### P-62 🟡 tools 字段 shape 校验 — 11/12 case 应拒被放行

**Probe**:`D:\tmp\sdk-probe\p62.mjs` 12 case。

| Case | Got | 期望 | Verdict |
|---|---|---|---|
| `tools=null` | 200 | 200 ✅(无 tools 与未传等效) | OK |
| `tools=[]` | 200 | 200 ✅ | OK |
| `tools="string"` | 400 | 400 ✅ | OK(JSON 反序列化失败) |
| **`tools[0]` 缺 `type` 字段** | 200 | 400 | 🟡 应拒(type required) |
| **`tools[0].type="wizard"` 未知** | 200 | 400 | 🟡 应拒(type enum) |
| **`tools[0]` 缺 `function`** | 200 | 400 | 🟡 应拒(function required when type=function) |
| **`tools[0].function` 缺 `name`** | 200 | 400 | 🟡 应拒(name required) |
| **`tools[0].function.name=""` 空字符串** | 200 | 400 | 🟡 应拒(non-empty required) |
| **`tools[0].function.parameters="string"`** | 200 | 400 | 🟡 应拒(parameters must be object) |
| **`tool_choice="required"` + 无 tools** | 200 + 假 tool_call | 400 | 🔴 严重:gateway 把空 tools 还路由到 tool_calls,mockllm 回了 mock_tool 假调用 |
| **`tool_choice="banana"` invalid string** | 200 | 400 | 🟡 应拒(enum: none/auto/required/specific function) |
| **`tool_choice` 指向不存在的 function name** | 200 + 错误 tool_call | 400 | 🟡 应拒(name 必须在 tools[] 里) |

**Severity**: 🟡 P2 校验软糖(9 cases),其中 `tool_choice=required 无 tools` 升级为 🔴 P1 — 它会让 mockllm 编造一个不存在工具的"调用"返回给客户端,SDK 客户端尝试执行 `mock_tool` 必失败。

**修复方向**(goal 模式不动 gateway 代码,记 bug 候选):
- `internal/ingress/decoder_chat.go`:Tools 字段强类型反序列化 + 必填字段校验
- ToolChoice 字段校验:`required` 要求 `len(Tools)>0`、`{type:"function",function:{name:X}}` 要求 X 在 Tools 内

### P-63 ❌ Gemini SDK 不可经 gateway 测试

**Probe**:`D:\tmp\sdk-probe\p63.mjs` — `@google/generative-ai` 0.24.1。

**结果**:`fetch failed` to `https://generativelanguage.googleapis.com/v1beta/models/gemini-2.0-pro:generateContent`。

**原因**:Gemini Node SDK **不暴露 baseURL constructor 参数**,只能 hard-code 命中 google API endpoint。SDK 自包含一个 fetch wrapper 没有 override 入口。

**Verdict**: SDK 层限制,**不能通过 gateway 走 SDK 路径**测试 Gemini。后续 Gemini probe 走:
- 直接 raw HTTP POST 到 `http://localhost:8082/v1beta/models/{model}:generateContent` ✅
- 或 patch SDK 的 internal fetch(复杂,跳过)

记 finding:Gemini SDK 不便测,跳过 angle 28,改用 raw HTTP probe。

### P-64 🟡 stream_options 字段 shape 校验 — 部分软糖

**Probe**:`D:\tmp\sdk-probe\p64.mjs` 4 case。

| Case | Got | 期望 | Verdict |
|---|---|---|---|
| `stream=false + include_usage=true` | 200 + usage block | 200 silently ignore stream_options | OK(usage 本来非 stream 就返,容忍 stream_options 字段无害)|
| **`stream=true + stream_options="string"`** | 200 流式正常 | 400 类型错误 | 🟡 应拒 |
| `stream_options.unknown_field` | 200 | 200(unknown fields tolerated) | OK |
| **`stream_options.include_usage="yes"`(非 bool)** | 200 | 400 | 🟡 应拒(type mismatch) |

**Verdict**: 🟡 P2,2 case 应拒被放行(type mismatch 容忍)。同 decoder_chat 校验软糖体系。

### P-65 🔴 first_token_timeout_ms 不生效(streaming 路径)

**实验设置**:
- `redis SET gw:platform:config` first_token_timeout_ms=3000(3s)+ PUBLISH refresh
- `PUT /admin/scenarios/openai/gpt-4o` 含 `first_token_delay_ms=5000`(5s)

**Probe**:`D:\tmp\sdk-probe\p65.mjs` OpenAI SDK 流式 chat.completions。

**结果**:

```json
{
  "ok": true,
  "frames": 3,
  "elapsed_ms": 5137
}
```

**分析**:
- 网关并未在 3s 切断,正常完成 5s 后的全部 3 个 SSE frame(role+content delta、done、usage)
- 直接 curl mockllm 验证:`TIME_STARTTRANSFER=5.002` — mockllm 立刻发 200 + 头,然后 sleep 5s 才发第一个 `data: ` 帧
- 因此可能歧义解读:
  - 解读 A(name-implied):"first token" = 第一个 SSE data frame,应在 3s 时 timeout → 当前行为是 bug
  - 解读 B(impl-likely):"first token" = HTTP 响应头到达,mockllm 立即送 → 0ms 不超 → 行为是 by design

**Severity**: 🔴 **P1 候选 — 至少是语义歧义需要文档化**。
- 字段名 `first_token_timeout_ms` 强烈暗示是 first data token(SSE 第一帧),不是 HTTP 头
- 上游 vendor(OpenAI、Anthropic)有时会 200 立即返头,然后中间 hang 几十秒不发任何 data;按解读 B 该 timeout 永远不会触发,价值为零
- 解读 A 是真正有用的语义。当前实现行为(若 = 解读 B)需要修

**修复方向**(goal 模式不动 gateway,记 bug 候选等结束查):
- 找到 `first_token_timeout_ms` 用处:`internal/upstream/sse_transport.go` / `internal/dispatch/executor.go`
- 验证 timer reset 锚点是 response.Body 收到第一个 byte 还是收到第一帧 data: 行
- 若是头到达时间 → 改为首 SSE event 时间

**注**:已恢复 `first_token_timeout_ms=30000` + `POST /admin/reset` 清 mockllm scenarios。

### 下轮重点

- 🔴 P-61 / P-65 / P-62 tool_choice=required 无 tools 都记 P1 候选,等 goal 模式结束统一修
- angle 26:`response_format: {type: "json_object"}` + `json_schema` 形状校验
- angle 30:multiple system messages / interleaved roles 校验
- angle 31:max_completion_tokens vs max_tokens 优先级
- angle 32:Anthropic 流式中混合 text + tool_use(`tools=[{...}]` + 自由问句 like "describe and call")— mockllm 当前只在 type=any 时 emit tool_use,需要看真实 anthropic 是否能交错

---

## 第 11 轮(round-11 — response_format 全军覆没 + Responses API 路径 ✅)

### P-66 🔴 response_format 9/9 case 全 422 capability_not_supported(包括 `type:"text"` 和 `null`)

**Probe**:`D:\tmp\sdk-probe\p66.mjs` 9 case。

| Case | Got |  期望 | Verdict |
|---|---|---|---|
| `{type:"json_object"}` | 422 capability_not_supported | 200(gpt-4o 标 caps 应支持) | 🔴 catalog 缺 capability 声明 / 校验过严 |
| `{type:"json_schema", json_schema:{name,strict,schema}}` | 422 capability_not_supported | 200 | 🔴 同上 |
| `{type:"json_anything"}` 未知 | 422 capability_not_supported | 400 invalid_request | 🟡 错误类别错(应是 invalid_request 而非 capability) |
| json_schema 缺 json_schema 字段 | 422 capability_not_supported | 400 missing_param | 🟡 |
| json_schema.schema 缺 type | 422 capability_not_supported | 200 or 400 schema_validation | 🟡 |
| `json_schema:"string"` shape 错 | 422 capability_not_supported | 400 invalid_request | 🟡 |
| **`response_format=null`** | 422 capability_not_supported | 200(等价未传) | 🔴 严重 |
| `response_format="json"` 字符串 | 422 capability_not_supported | 400 invalid_request | 🟡 |
| **`{type:"text"}`** | 422 capability_not_supported | 200(text 是隐式默认显式) | 🔴 严重 |

**Severity**: 🔴 **P1 候选**
- 2 个核心 case **完全错**:`response_format=null` 和 `{type:"text"}` 都应该 always-ok,gateway 一律拒
- 7 个 case **错误分类**:gateway 把"shape 错"和"feature 不支持"都归 `capability_not_supported` (422),应该按 OpenAI envelope 分:
  - shape 错:`invalid_request_error / 400 / code=invalid_request`
  - feature 已知但不支持:`capability_not_supported / 422`(只有 type=json_object/json_schema/structured_outputs 这类有明确 capability 含义时)
  - type=text / null 应直接放行

**根因猜测**(不动 gateway 代码 read-only):
- `internal/routing/planner.go` 或 `internal/dispatch/dispatch.go` 在 capability filter 阶段把所有 response_format 字段都当作 "needs capability declaration" 处理
- model_catalog 里 gpt-4o 的 `capabilities: ["chat","vision","tools"]`(本地 seed)缺 `json_object` / `structured_outputs`,任何 response_format 都过不了 filter
- 应分清:`type:"text"` / `null` 不需要 capability;`type:"json_object"` 需要 `json_object` capability;`type:"json_schema"` 需要 `structured_outputs` capability;未知 type 应在 decoder 层 400 拒(invalid_request_error)

**修复方向**(记 bug 候选等 goal 结束):
- decoder_chat:校验 response_format.type enum 在 [text, json_object, json_schema]
- routing capability filter:`type:"text"` / `null` 跳过 capability gate
- capability mapping:`json_object → json_object cap`、`json_schema → structured_outputs cap`,不要混在一起
- seed `model_catalog` 加 `json_object` / `structured_outputs` capability 给 gpt-4o / gpt-5-mini / gpt-4.1(独立任务)

### P-67 OpenAI Responses API `/v1/responses` — ✅ PASS(Compatible mode)

**Probe**:`D:\tmp\sdk-probe\p67.mjs` 3 case via `client.responses.create()`。

**Case 1 — 基础 responses.create**:

```json
{
  "ok": true,
  "id": "mock-chat-1",
  "object": "response",
  "status": "completed",
  "output_text": "hello from mockllm",
  "output_count": 1,
  "first_output_type": "message",
  "usage": { "input_tokens": 10, "output_tokens": 20, "total_tokens": 30, "_gateway": {...} }
}
```

- ✅ SDK 收到合法 Response 对象,`object="response"`、`status="completed"`、`output[0].type="message"`
- ✅ `output_text` 字段(SDK 便利字段)= "hello from mockllm"
- ✅ `usage` 块同时含 `input_tokens/output_tokens/total_tokens` 三组(Responses 命名),还有 `_gateway` disclosure
- 推断:Compatible mode 把 /v1/responses 翻译成 chat.completions 上行 mockllm,回来再翻译成 Responses shape

**Case 2 — previous_response_id stateful 字段**(默认非 strict):

```json
{ "ok": true, "id": "mock-chat-1", "status": "completed" }
```

- ⚠️ 200 通过,但 `previous_response_id: "resp_abc123"` 是 stateful 字段,Compatible mode 在 non-strict 下默认放行
- 这是 by design:per CLAUDE.md `GATEWAY_RESPONSES_COMPATIBLE_STRICT=true` 才 400。当前环境默认 non-strict
- **可能潜在客户端期望落空**:客户端以为 gateway 保存了对话状态,实际 gateway 没存,下次请求 chat 历史依赖客户端自己传。但这是 architecture 选择不是 bug

**Case 3 — 退役的 `X-Gateway-Responses-Mode: native` header**:

```json
{ "status": 200, "has_id": true, "body_brief": "{\"id\":\"mock-chat-1\",\"object\":\"response\",..." }
```

- ✅ 200 通过,200 + 正常响应(header 被 warn-log 后忽略,符合 PR-22AN.13 设计)
- legacy header 已退役,只有 `GATEWAY_RESPONSES_MODE_HEADER_STRICT=true` 才 400

**Verdict**: ✅ Responses API 路径完整,Compatible mode 翻译干净。Native passthrough 需要 provider api_types 含 `openai_responses`,当前 seed openai provider 只有 `["openai"]`,所以走 Compatible,**未测试 Native 路径**。

### 下轮重点

- 🔴 P-66 response_format 全 422 → 候选 P1
- angle 30:多 system message / role 交错
- angle 31:max_tokens vs max_completion_tokens
- angle 32:Anthropic mixed text+tool_use stream
- angle 35:reasoning_effort / reasoning 字段对非 reasoning 模型(gpt-4o)的处理 — 应忽略还是拒
- angle 36:logprobs / top_logprobs 字段透传
- angle 37:Native Responses passthrough(reseed openai provider api_types=["openai","openai_responses"] + reseed model_catalog)

---

## 第 12 轮(round-12 — role 校验过松 + max_tokens 大值 502 + reasoning capability filter 同 bug pattern)

### P-68 🟡 role 字段校验过松 — 9/9 case 全放行

**Probe**:`D:\tmp\sdk-probe\p68.mjs` 9 case role 异常。

| Case | Got | OpenAI 真实行为 | Verdict |
|---|---|---|---|
| 2 个 system msg | 200 | 200 ✅(允许多 system) | OK |
| system 在中间 | 200 | 200(允许) | OK |
| 只有 system 没 user | 200 | 400(至少需 1 个 user/assistant) | 🟡 |
| 只有 assistant 没 user | 200 | 400 | 🟡 |
| user-user-user 不轮换 | 200 | 200(允许) | OK |
| assistant 第一条 | 200 | 200(allowed prefilling) | OK |
| developer role(gpt-4o) | 200 | 200(gpt-5)/可能 400(gpt-4o) | 🟡 |
| tool role 无前置 tool_calls | 200 | 400(orphan tool message) | 🟡 严重 — 客户端会拼错对话 |
| function role(已废弃) | 200 | 视模型(新模型 ignore,旧 deprecated) | 🟡 |

**Severity**: 🟡 P3 — 多数客户端不会触发这些 edge case,但 `tool role 无前置 tool_calls` 是真 bug — 客户端把 tool 调用结果发了但 assistant 没承认调用过,模型会困惑。

**修复方向**(记 bug 候选):
- `internal/ingress/decoder_chat.go` 加 message 序列校验:
  - 至少 1 个 user/assistant message(可能是历史首条)
  - role=tool 必须紧跟前一条 assistant message 且该 assistant 含 tool_calls 且 tool.tool_call_id 在那个 list 里

### P-69 max_tokens vs max_completion_tokens — 大体 ✅,1 个 🔴

**Probe**:`D:\tmp\sdk-probe\p69.mjs` 10 case。

| Case | Got | 期望 | Verdict |
|---|---|---|---|
| max_tokens=5 | 200, finish=length | finish=length | ✅ |
| max_completion_tokens=5 | 200, finish=length | finish=length | ✅ |
| max_tokens=2000 | 200, finish=stop | finish=stop | ✅ |
| max_completion_tokens=2000 | 200, finish=stop | finish=stop | ✅ |
| 同时 max_tokens=5 + max_completion=2000 | 200, finish=**stop** | 取 max_completion=2000 | ✅ max_completion 优先 |
| 同时 max_tokens=2000 + max_completion=5 | 200, finish=**length** | 取 max_completion=5 | ✅ max_completion 优先 |
| 两者都 5 | 200, finish=length | finish=length | ✅ |
| max_tokens=0 | 200, finish=stop | 200(0 = unset) | ✅ |
| max_tokens=-10 | 400 invalid_param "must be > 0" | 400 | ✅ 校验干净 |
| **max_tokens=999999**(超模型 max_output=16384) | **502 upstream_unavailable** | 400 invalid_param 或 200(clamped) | 🔴 |

**Severity**: 🔴 **P1 候选**
- max_tokens=999999 应在 decoder 层 400("max_tokens exceeds model max_output"),或路由前 clamp 到 catalog 的 max_output(16384),但绝不能 502 upstream_unavailable
- mockllm 直接测过 max_tokens=999999 是 200 正常响应,所以是 **gateway 自己** 把请求转换成什么形态后 mockllm 拒了 / 或 gateway 自己 503/502 (capability filter? validation? requestRewriter?)
- 客户端体验:正常调用大上限 → 502 → 触发 retry / fallback / circuit breaker,放大问题

**修复方向**:
- decoder 校验 max_tokens / max_completion_tokens 上限是 catalog max_output(从 model_catalog 拿)
- 超限时:400 invalid_param,或文档化的 clamp behavior(必加 warning header / event 字段)
- 绝不允许 502

### P-70 🔴 reasoning_effort/reasoning 在 reasoning 模型 gpt-5-mini 上 422(同 P-66 capability filter bug pattern)

**Probe**:`D:\tmp\sdk-probe\p70.mjs` 10 case。

| Case | Got | 期望 | Verdict |
|---|---|---|---|
| **gpt-4o + reasoning_effort=low** | 422 capability_not_supported | 200(忽略 reasoning 字段) 或 400 invalid_param | 🟡 错误分类 |
| gpt-4o + reasoning_effort=invalid_enum | 422 capability_not_supported | 400(enum 错) | 🟡 |
| gpt-4o + reasoning 对象 | 422 capability_not_supported | 同上 | 🟡 |
| **gpt-5-mini + reasoning_effort=high** | **422 capability_not_supported** | 200 ✅(caps 含 "reasoning") | 🔴 |
| **gpt-5-mini + reasoning 对象** | **422 capability_not_supported** | 200 ✅ | 🔴 |
| logprobs=true | 200,gateway 透传 mockllm 不返 logprobs ok | 200 | ✅ |
| logprobs=true + top_logprobs=5 | 200 | 200 | ✅ |
| top_logprobs=5 无 logprobs | 200 | 400("logprobs must be true when top_logprobs set") | 🟡 |
| top_logprobs=100 超 | 400 invalid_param "must be in [0, 20]" | 400 | ✅ 校验干净 |
| top_logprobs=-1 负 | 400 invalid_param | 400 | ✅ |

**Severity**: 🔴 **P1 — 与 P-66 同一 capability filter bug**
- gpt-5-mini 在 seed 的 `model_catalog` 里有 `capabilities: ["chat","vision","tools","reasoning"]`,但客户端用 reasoning_effort 还是 422
- 说明 capability filter 的 mapping 或 lookup 有问题:**没真正按 capability 列表放行**
- 同 P-66 的现象:任何 declared/undeclared 都被一刀切拒

**根因猜测**(不动 gateway):
- routing capability filter 可能比 catalog capabilities 多一层 hardcoded 黑名单
- 或字段名 normalize 错:`reasoning_effort` 字段名在 gateway 内部映射到的 capability key 不是 "reasoning",可能是 "reasoning_effort" / "reasoning_outputs" / "structured_reasoning" 等,跟 catalog 里 "reasoning" 没对上
- 或 provider 层 capability filter 拒了(provider providercaps/openai 是否声明 reasoning_effort 支持?)

**修复方向**:
- 找 capability filter 实现 → 看 `internal/providercaps/openai.go` 是否声明 reasoning_effort
- 找 reasoning_effort → capability key 的 mapping
- 验证 model_catalog `capabilities` 字段是否真在 routing filter 中起作用

### 综合观察 — capability filter 是 P0 系统问题

P-66(response_format)+ P-70(reasoning_effort)两边都暴露同一 bug pattern:**capability filter 把客户端字段一刀切拒为 422,即使 model_catalog 明确声明了相关 capability**。这不只是几个字段错,是 capability gate 实现本身有问题。

**优先级提升**: 🔴 **P0 候选 — 影响所有现代 OpenAI 字段路径**。建议 goal 结束后第一时间排查 `internal/routing/planner.go` 的 capability filter 实现,先把"先认 model_catalog.capabilities 再 fall back providercaps"的 mapping table 走通。

### 下轮重点

- 🔴 P-66 / P-70 → capability filter P0 候选
- 🔴 P-69 max_tokens 大值 → 502 候选
- 🟡 P-68 role 序列校验
- angle 32:Anthropic mixed text+tool_use stream
- angle 37:Native Responses passthrough(reseed openai provider api_types=["openai","openai_responses"])
- angle 38:N>1 multi-choice 流式
- angle 39:`presence_penalty / frequency_penalty / temperature / top_p` 字段透传 + 范围校验

---

## 第 13 轮(round-13 — Native Responses ✅ + 数值范围校验 ✅ excellent + stop field 部分软糖)

### Seed 调整(per memory #15 仍保持 mockllm-only)

`redis HSET gw:providers openai` 把 api_types 升 `["openai","openai_responses"]`(原只有 `["openai"]`)+ `PUBLISH gw:config:invalidate all`,触发 Native Responses passthrough 路径。base_url 仍 `http://127.0.0.1:18080/openai` 不变。

### P-71 Native Responses passthrough — ✅ PASS

**Probe**:`D:\tmp\sdk-probe\p71.mjs` 4 case `POST /v1/responses`。

| Case | Got | Verdict |
|---|---|---|
| native basic input | 200,object="response",output_text="hello from mockllm" | ✅ |
| native + `previous_response_id` stateful | 200,正常响应 | ✅(Native mode 不查 stateful 字段是否能 honor) |
| native + `instructions` field | 200 | ✅ |
| native + `X-Gateway-Responses-Compatible-Strict: true` header + previous_response_id | 200(strict header 在 Native 路径不生效) | ✅ by design — strict 只对 Compatible 路径生效 |

**Verdict**: ✅ Native passthrough 路径完整;Strict header 不混淆 Native(by design)。**与 P-67 Compatible 路径 ✅ 共同覆盖 Responses API 双路径**。

### P-72 数值参数范围校验 — ✅ excellent

**Probe**:`D:\tmp\sdk-probe\p72.mjs` 19 case。

✅ **所有合法值** 200 通过:`temperature ∈ [0,2]`、`top_p ∈ [0,1]`、`frequency_penalty / presence_penalty ∈ [-2,2]`、`seed=int`

✅ **所有越界值** 400 invalid_param + 精确 message:
- `temperature=2.0001` → "must be in [0, 2], got 2.0001"
- `top_p=1.0001` → "must be in [0, 1], got 1.0001"
- `frequency_penalty=-2.01` / `=2.01` → "must be in [-2, 2], got X"
- `presence_penalty=2.5` / `=-3` → "must be in [-2, 2], got X"

🟡 **类型错误归并到 invalid_request**(其实是 JSON 反序列化失败):
- `temperature="0.7"`(看似可解析的字符串) → 400 invalid_request "Request body is not valid JSON"
- `temperature="abc"` → 同上
- `seed="42"` → 同上

后两个的错误 message **不准确** — 不是"JSON 不合法",而是"字段类型不匹配"。OpenAI 真实行为:返回 `400 invalid_type` 带 `param=temperature` + 明确说"expected number got string"。但 gateway 给的是 catch-all "not valid JSON",会让 SDK 用户困惑(实际 body 是合法 JSON,只是字段类型错)。

**Severity**: 🟡 P3 — 数值校验本身 ✅,只是 type mismatch 错误分类不准。

### P-73 stop field shape — 大部分严格 ✅,1 个 🟡

**Probe**:`D:\tmp\sdk-probe\p73.mjs` 10 case。

| Case | Got | OpenAI Spec | Verdict |
|---|---|---|---|
| stop="STOP" 字符串 | 400 "not valid JSON" | 200(string 是合法) | 🔴 严重 — OpenAI 明确允许 string |
| stop="" 空 | 400 | 200 或 400 (debate) | 🔴 |
| stop=["END"] | 200 | 200 | ✅ |
| stop=[a,b,c,d] | 200 | 200 | ✅ |
| **stop=[a,b,c,d,e] over OpenAI cap of 4** | 200 | 400 max_items_exceeded | 🟡 OpenAI cap 4 不强制 |
| stop=null | 200 | 200(=unset) | ✅ |
| stop=[] | 200 | 200(空数组=unset) | ✅ |
| stop=["a", 42, true] 非 string | 400 "not valid JSON" | 400 invalid_type | OK(message 不准但 status 对) |
| stop=42 数字 | 400 | 400 | OK |
| stop={match:"x"} 对象 | 400 | 400 | OK |

**🔴 大问题**:`stop="STOP"` 字符串(legitimate OpenAI value,SDK 也支持单 stop string)被拒。OpenAI spec 明确:`stop` 可以是 `string` OR `array<string>(≤4)`。Gateway 只支持 array,拒了 string,会让 SDK 客户端用 `stop: "User:"` 这种常见 prompt-engineering pattern 直接 400。

**Severity**: 🔴 **P1 候选** — 影响所有用 `stop: "<string>"` 简写的客户端。

**修复方向**:
- `internal/ingress/decoder_chat.go`:`stop` 字段允许 `string | []string | null`,反序列化用 RawMessage + 分支
- OpenAI 4-element cap 应该 enforce(不要 silently 接受 5 个)

### 综合观察

P-72 数值校验是本轮唯一**整体优秀**的区域 — 范围精确,error message 精准。可作为其他校验路径的参考模板。

P-73 stop=string 拒收 + P-66 response_format / P-70 reasoning_effort 一起,**至少 3 个 P1 级 OpenAI 兼容性 hole**。

### 下轮重点

- 🔴 P-73 stop=string 不支持 + P-66 / P-70 capability filter → goal 结束后第一时间修
- angle 32:Anthropic mixed text+tool_use stream
- angle 38:N>1 multi-choice + streaming
- angle 41:Anthropic tool_use_id + tool_result multi-turn(/v1/messages)
- angle 42:Anthropic system param 长 text array(content blocks 形式)
- angle 43:`metadata` 字段 透传 + reach event stream

---

## 第 14 轮(round-14 — multi-turn tool_result ✅ + 字段类型 mismatch 错误 message 系统性误导)

### P-74 Anthropic tool_use → tool_result multi-turn — ✅ 主路径

**Probe**:`D:\tmp\sdk-probe\p74.mjs` 5 turn。

| Turn | Input | Got | Verdict |
|---|---|---|---|
| 1 | user 简单 "weather please" | text + end_turn | ✅ |
| 2 | user → assistant{tool_use[get_weather]} → user{tool_result(tool_use_id="toolu_x")} | tool_use + tool_use(因 tool_choice=any) | ✅ gateway 接受并转发 tool_result |
| 3 **orphan tool_result** | 第一条就 user{tool_result(tool_use_id="nonexistent")} | text + end_turn(没拒) | 🟡 应 400 — Anthropic spec 要求 tool_result 必须 reference 前一条 assistant 的 tool_use |
| 4 | tool_result.content = `[{type:"text", text:"Sunny"}]` 数组形式 | tool_use 成功 | ✅ 接受 array content blocks |
| 5 | tool_result.is_error=true | end_turn 成功 | ✅ 接受 is_error 字段 |

**Verdict**: ✅ 主路径完整(简单 + 数组 content + is_error),🟡 1 个边界 case:orphan tool_result 应拒但放行。

### P-75 user / parallel_tool_calls / metadata 字段 — 类型校验系统性错误 message

**Probe**:`D:\tmp\sdk-probe\p75.mjs` 14 case。

| Case | Got | Expected | Verdict |
|---|---|---|---|
| user=string id | 200 透传 | 200 | ✅ |
| user=长 300 chars | 200 | 200 or 400(OpenAI cap 64) | 🟡 没限长 |
| user=空字符串 | 200 | 200(=unset) | ✅ |
| **user=数字 42** | 400 "not valid JSON" | 400 invalid_type "expected string" | 🟡 status 对 message 误 |
| **user=对象** | 400 "not valid JSON" | 400 invalid_type | 🟡 同 |
| parallel_tool_calls=true 无 tools | 200 | 200 or 400("parallel_tool_calls requires tools") | 🟡 |
| parallel_tool_calls=true + tools | 200 | 200 | ✅ |
| parallel_tool_calls=false + tools | 200 | 200 | ✅ |
| **parallel_tool_calls="yes" string** | 200 | 400 invalid_type | 🔴 type 不校验 |
| metadata={project:"demo"} flat map | 200 | 200 | ✅ |
| **metadata={biz:{dept:"eng"}} nested object** | 400 "not valid JSON" | 400 "metadata values must be strings" | 🟡 status 对 message 误 |
| metadata=null | 200 | 200 | ✅ |
| metadata=array | 400 "not valid JSON" | 400 | OK status |
| metadata=string | 400 "not valid JSON" | 400 | OK status |

### 🔴 系统性 finding(P-72 / P-73 / P-75 共同暴露):**字段类型 mismatch 错误 message 全部归到 "Request body is not valid JSON"**

**复现**:任何字段类型不符 Go struct 反序列化的请求,gateway 都返回:

```json
{
  "error": {
    "message": "Request body is not valid JSON",
    "type": "invalid_request_error",
    "code": "invalid_request"
  }
}
```

但 body **是合法 JSON**(可 parse),只是字段类型不符 struct 定义(string vs int / object vs string 等)。

**根因猜测**(不动 gateway):
- `internal/ingress/decoder_chat.go` 用 `json.Unmarshal` 严格反序列化到 Go struct,任何字段类型 mismatch 都返回相同 JSON parse error
- error path 没区分"语法错误"vs"字段类型错误"
- 标准 OpenAI envelope 应该是:
  - 语法错误:`{message:"Request body is not valid JSON", code:"invalid_request"}`
  - 字段类型错:`{message:"expected <type> for field <param>, got <actual>", code:"invalid_type", param:"<field>"}`

**影响范围**: 🟡 P2 系统性 — 影响所有客户端的 debug 体验:
- SDK 用户传错类型(stop:"x"、user:42、metadata:nested、temperature:"0.7"、seed:"42"、stop:[a,42,b]、parallel_tool_calls:"yes")时 message 让人怀疑 body 损坏,真去检查 body 是好的
- 修复需要 decoder 用 `json.RawMessage` 分阶段解码 + type-aware error,或用 `json.Decoder` 配 `DisallowUnknownFields` + 错误类型 sniff

**修复方向**(记 bug 候选):
- `internal/ingress/decoder_chat.go` 增加 fallback path:先 RawMessage 反序列化检查 syntax,通过后再 strict struct unmarshal,失败时抽取 `*json.UnmarshalTypeError` 拼成准确 message
- 字段级 message:`{"message":"expected number for field 'temperature', got string","param":"temperature","code":"invalid_type"}`
- e2e test:为 ~10 个常见 OpenAI 字段类型错误各加 1 个用例

### 综合观察 — round-14

- multi-turn 多 content_block 主路径 ✅
- decoder 类型 mismatch 错误 envelope 系统性误导 — 不修不致命,但 dev 体验很差
- 已开始呈现的 bug pattern 累计模型 catalog 不全 / decoder 错误分类不准 / capability filter 一刀切

### 下轮重点

- 🟡 P-75 type mismatch error message 与 P-72 / P-73 同 issue 合并 → 系统性候选 P2
- angle 38:N>1 multi-choice 流式
- angle 42:Anthropic system param array of content blocks
- angle 46:`/v1/embeddings` 完整 lifecycle(reseed catalog 加 embedding model)
- angle 47:`/v1/chat/completions` content array(vision input image_url / text mixed)
- angle 48:Idempotency-Key 重放(M-6 那次修过,verify 还 OK)

---

## 第 15 轮(round-15 — 🔴 P0 Codex CLI smoke 暴露 Responses SSE envelope 缺事件 — gateway 反 Codex 直接致命)

### User 任务 ad-hoc:Codex CLI 端到端 smoke

User 说"目前我们没有真实 Codex CLI smoke / e2e 验证,你验证下"。背景:OpenAI 推 Responses API,Codex CLI 等新客户端只支持 Responses 协议,Chat 兼容/Anthropic 后端就跑不通。本网关价值之一是给 Codex 这种 Responses-only 客户端做协议适配 → **必须本地 smoke 跑通**才能 ship 此 use case。

### 准备

- `npm install --strict-ssl=false @openai/codex@latest`(经 proxy 7897,耗时 5 min)→ codex-cli v0.133.0
- 写 `/d/tmp/codex-test/.codex/config.toml`:

```toml
model = "gpt-4o"
model_provider = "gw"

[model_providers.gw]
name = "gateway"
base_url = "http://localhost:8082/v1"
env_key = "GW_API_KEY"
wire_api = "responses"
```

- `export CODEX_HOME=/d/tmp/codex-test/.codex GW_API_KEY=tk-probe-key-001`
- gateway openai provider api_types 已含 `openai_responses`(round-13 P-71 改的)

### P-76 🔴 P0 Codex CLI smoke 跑通了进程但**模型输出文本被丢弃**

**命令**:
```bash
codex exec --skip-git-repo-check --sandbox read-only --dangerously-bypass-approvals-and-sandbox "Say hello"
```

**结果**:exit 0,session 成功创建,**最后只显示 `tokens used 30`**,没有任何模型回答文本。

**Codex 日志**:

```
2026-05-23T13:42:46.225903Z ERROR codex_core::util: OutputTextDelta without active item
2026-05-23T13:42:46.227437Z ERROR codex_core::util: OutputTextDelta without active item
tokens used
30
```

**根因**:`OutputTextDelta without active item` — Codex CLI 严格按 Responses SSE wire spec tracking active item state。它期望:

1. `response.created`
2. `response.in_progress`
3. **`response.output_item.added`**(创建 output item slot)
4. **`response.content_part.added`**(在 item 内创建 content part)
5. `response.output_text.delta` × N(此时 delta 才有 active part 可绑)
6. `response.output_text.done`
7. `response.content_part.done`
8. `response.output_item.done`
9. `response.completed`

但 gateway 当前 emit 的 SSE 只 3 个事件(curl 验证):

```bash
$ curl -sS -N -X POST http://localhost:8082/v1/responses \
    -H "Authorization: Bearer tk-probe-key-001" \
    -d '{"model":"gpt-4o","input":"hi","stream":true}'

event: response.output_text.delta
data: {"delta":"hello","output_index":0,"response_id":"mock-chat-stream-1","type":"response.output_text.delta"}

event: response.output_text.delta
data: {"delta":" world","output_index":0,"response_id":"mock-chat-stream-1","type":"response.output_text.delta"}

event: response.completed
data: {"response":{...output:[{type:"message",content:[{type:"output_text",text:"hello world"}]}]...}}
```

**缺失 6 个关键 envelope events**:
- `response.created` / `response.in_progress`(可选,有些 client 容忍)
- `response.output_item.added` ← Codex 强依赖
- `response.content_part.added` ← Codex 强依赖
- `response.output_text.done` / `response.content_part.done` / `response.output_item.done`

由于 `output_text.delta` 在 Codex 看不到 active item / content part 时直接被丢弃,**Codex CLI 用户看不到模型输出**。tokens used 30 是 completed 帧的 usage 算进来的。

**复现 100%**:每次都一样,Codex 静默错误 + 0 文本输出。

**Severity**: 🔴 **P0 — 阻塞 gateway 的核心 use case**
- 用户原本期待:`上游 OpenAI 真身 + 任意客户端 ✓ 代码层就绪(需补 Codex CLI smoke 验证)`
- 实际:Codex CLI **完全不能用**。Codex 是 Responses-only 新客户端的 primary 代表,所有同类客户端(继 Codex 后陆续出的)都会撞这个 bug
- 不光 Codex,任何严格按 Responses SSE state machine 的客户端都会有相同行为

**路由验证**(确认走 Compatible 翻译路径):
mockllm `admin/requests` 显示 Codex 的 /v1/responses 请求最终落在 `/openai/v1/chat/completions` 上 — gateway 把 Native intent **拆 down 到 Compatible 模式**(因为 mockllm 没真的 /v1/responses endpoint,gateway 探路失败后回退翻译;或 planner 没选 Native)。**所以这是 Compatible 翻译的 envelope 缺失,不是 Native passthrough 的问题**。

但即使是 Native passthrough,如果上游(例如 sub2api 中转层)emit 不完整 events,gateway 也不应原样裸传 — Native 模式至少应做"event sniff + 补齐"才能保证 Codex CLI 工作。

**修复方向**(记 bug 候选,goal 结束后第一时间):
1. `internal/response/formatter_responses.go`(或类似)在 Compatible 翻译流的开头补 emit `response.created` + `response.in_progress` + `response.output_item.added` + `response.content_part.added`
2. 每个 output_text.delta 之后,内部 state machine tracking,流末 emit `response.output_text.done` + `content_part.done` + `output_item.done`
3. 写 e2e test:`TestResponsesStreamEmitsFullEnvelopeForCodexClient` 校验事件序列与 OpenAI 真实 wire 一致
4. Native passthrough 路径 sniff + 补齐(防止上游中转层不规范)

### P-77 第二个 user table case:Chat 兼容上游 + 客户端自传完整历史

User table 的 case 2:`Chat 兼容上游 + 客户端每次自传完整历史 ✓ 代码层就绪`。

**测试方式**:Codex 默认 wire_api=responses,会通过 gateway 走 Compatible 翻译走到 mockllm /openai/v1/chat/completions(完整 chat history 翻译送上去)。

**结果**:已被 P-76 覆盖 — chat 兼容上游收到了请求(P-76 验证 mockllm admin/requests path=`/openai/v1/chat/completions`),但 SSE envelope 不全。

**Verdict**: 🔴 与 P-76 是同一个 bug,**case 2 也未跑通** — codex 客户端拿不到回答。

### 综合观察

User 期望"代码层就绪"的两个 use case 实测下来 **都不能用**。Gateway 的 Responses API 路径在非 stream 看上去 OK(P-67/P-71 都 ✅),但 stream 路径有严重 envelope 缺失,导致依赖 SSE state machine 的客户端无输出。

### 下轮重点

- 🔴 P0:Responses SSE envelope 缺事件 — **goal 模式结束后这条必须第一时间修**(阻塞 Codex / 同类客户端 ship)
- 验证一下 SDK p67/p71 这些非 stream 路径是因为字段对了所以 ✅,跟 stream envelope bug 正交,不需要回归
- angle 38:N>1 multi-choice 流式(可能 OpenAI chat 的 stream envelope 也有类似问题?)
- angle 47:vision content array
