# RawBodyEvent 在 SSE 与非 SSE 链路下的实现分析

日期：2026-06-01  
范围：网关 RawBodyEvent 捕获链路，覆盖非 SSE 请求、SSE 正常结束、SSE 中断/异常、client_response 与 upstream_response 的一致性。

## 1. 结论

当前 RawBodyEvent 的整体方向是合理的：

- 非 SSE 链路闭环完整，能覆盖 `client_request -> upstream_request -> upstream_response -> client_response`。
- SSE 默认 hybrid 模式是正确方向，能避免每帧都发 Kafka 造成事件量爆炸。
- SSE 正常结束、EOF 无终止帧、read error、oversize、client cancel 等大多数路径都有 terminal capture。

但 SSE 下仍有几个边界问题：

| 问题 | 影响 | 优先级 |
|---|---|---|
| client_response SSE RawBodyEvent 在实际 `Write` 前捕获 | 可能记录了客户端并未真正收到的最后一帧 | P0 |
| first-token timeout 分支缺 upstream_response terminal RawBodyEvent | 无法区分“上游已返回 headers 但无首帧”和“连接都没建立” | P0/P1 |
| SSE 上游 HTTP 4xx/5xx body 缺 upstream_response RawBodyEvent | SSE 与非 SSE upstream error 捕获不一致 | P1 |
| per_frame 模式可能出现 final frame + terminal marker 双终止 | 消费端需要明确语义，否则可能重复计算 | P2 |
| RawBodyEvent 内含 provider/upstream/key/url/payload 等高敏信息 | 必须作为内部事件治理，不能暴露给普通客户 | P1 |

最终判断：

```text
非 SSE：基本合理。
SSE hybrid：设计合理，但需要修补 client_response 捕获时机、first-token timeout、上游 HTTP error body 三处缺口。
```

## 2. RawBodyEvent 捕获对象

RawBodyEvent 当前主要有四类：

| capture_kind | 含义 |
|---|---|
| `client_request` | 客户发给网关的原始请求 body |
| `upstream_request` | 网关实际发给上游的请求 body |
| `upstream_response` | 上游返回给网关的原始响应 body / SSE 聚合体 |
| `client_response` | 网关实际写给客户的响应 body / SSE 聚合体 |

相关 schema：

- `internal/model/raw_body_event.go`

关键字段：

- `event_id`
- `request_id`
- `client_request_id`
- `attempt_index`
- `capture_kind`
- `payload_storage`
- `payload_inline`
- `payload_uri`
- `payload_size_bytes`
- `payload_sha256`
- `truncated`
- `frame_seq`
- `is_final`
- `stream_end_reason`
- `status_code`
- `provider_id`
- `upstream_model`
- `resolved_api_type`
- `key_id`
- `labels`
- `frame_count`
- `aggregate_event_id`
- `payload_byte_offset`
- `payload_byte_length`

## 3. 非 SSE 实现分析

### 3.1 非 SSE 捕获链路

非 SSE 链路大致是：

```text
client_request
  -> ingress 捕获 rc.RawBody

upstream_request
  -> transport.Do 构造上游 request 后捕获

upstream_response
  -> transport.Do 读完上游 body 后捕获

client_response
  -> responder 写给客户端时捕获 disclosure 后的 body
```

相关代码入口：

| 阶段 | 文件/函数 |
|---|---|
| client_request | `internal/ingress/server.go` |
| upstream_request | `internal/upstream/transport.go` / `emitUpstreamRequestRawBody` |
| upstream_response | `internal/upstream/transport.go` / `EmitUpstreamResponseRawBody` |
| client_response | `internal/response/responder.go` / `EmitClientResponseRawBody` |
| 构造 RawBodyEvent | `internal/observe/raw_body_capture.go` |

### 3.2 非 SSE 合理点

非 SSE 实现整体合理，原因：

- `client_request` 保留客户原始请求，方便重放和排查 decoder / auth / routing 问题。
- `upstream_request` 保留实际上游请求，能排查 adapter、model rewrite、path、header、payload 差异。
- `upstream_response` 保留上游原始响应，能排查 provider 原始错误、usage、响应格式。
- `client_response` 捕获的是 disclosure 之后真正给客户的响应，而不是未过滤的 upstream raw body。
- 小 payload inline，大 payload external，避免 Kafka 消息膨胀。
- payload 会 scrub bearer、api_key、token 等敏感内容。
- `RawBodyRef` 会挂到 `RequestEvent.raw_body_refs`，便于通过 `request_id` 串联。

### 3.3 非 SSE 场景判断

| 场景 | 当前行为 | 判断 |
|---|---|---|
| 正常成功 | 有 client_request / upstream_request / upstream_response / client_response | 合理 |
| decode/auth/routing 前置拒绝 | 有 client_request；有 client_response error；无 upstream_* | 合理 |
| build request 失败 | 有 client_request；通常无 upstream_request/response；有 client_response error | 合理 |
| 上游 connect 失败 | 有 upstream_request；无 upstream_response body；有 client_response error | 合理 |
| 上游 4xx/5xx 有 body | 有 upstream_response；有 client_response error | 合理 |
| response transform 失败 | 有 upstream_response；client_response 是网关 502 错误 | 合理 |

### 3.4 非 SSE 结论

非 SSE 当前实现基本合理，未发现明显设计缺口。

## 4. SSE 实现分析

SSE 与非 SSE 最大区别是：响应是多帧流式输出，不能简单把响应体一次性读完后捕获。

当前实现支持两种模式：

| 模式 | 说明 |
|---|---|
| `hybrid` | 默认生产模式；按 side 聚合，正常流只发 aggregate，异常流额外发 frame_ref |
| `per_frame` | 兼容/调试模式；每帧一个 RawBodyEvent |

相关代码：

- `internal/observe/raw_body_sse_mode.go`
- `internal/observe/raw_body_sse_hybrid.go`
- `internal/upstream/sse_transport.go`
- `internal/response/sse_disclosure_writer.go`

### 4.1 hybrid 模式设计

hybrid 模式下：

```text
正常流：
  upstream_request
  upstream_response aggregate
  client_response aggregate

异常流：
  upstream_request
  upstream_response aggregate
  upstream_response frame_ref × N
  client_response aggregate
  client_response frame_ref × N
```

aggregate 事件：

- 携带整条 SSE side 的拼接 payload。
- `frame_count` 记录帧数。
- `is_final=true`。
- `stream_end_reason` 记录最终原因。

frame_ref 事件：

- 不携带 payload。
- `payload_storage=external_ref`。
- 通过 `aggregate_event_id` 指向 aggregate。
- 通过 `payload_byte_offset` / `payload_byte_length` 定位某一帧。

这个设计合理，因为：

- 正常流避免每帧一个 Kafka event。
- 异常流保留逐帧复原能力。
- frame_ref 是 metadata-only，事件体积很小。
- 同时兼顾吞吐与排障。

## 5. SSE 正常结束

### 5.1 正常流程

正常 SSE 流程：

1. 捕获 `upstream_request`。
2. 上游响应 headers 返回。
3. 初始化 `rc.SSECapture`。
4. 每个上游 SSE event 被读取。
5. upstream side 每帧 append 到 `rc.SSECapture.Upstream`。
6. client side 通过 `SSEDisclosureWriter` 捕获 disclosure 后的 frame，append 到 `rc.SSECapture.Client`。
7. 看到协议终止帧，例如：
   - OpenAI `[DONE]`
   - Anthropic `message_stop`
   - Gemini `finishReason`
   - Responses `response.completed`
8. EOF 后设置 `StreamEndReason=normal`。
9. terminal drain：
   - `EmitUpstreamResponseSSETerminalRawBody`
   - `EmitClientResponseSSETerminalRawBody`
10. 生成 upstream/client 两个 aggregate RawBodyEvent。

最终事件形态：

```text
client_request
upstream_request
upstream_response aggregate, is_final=true, stream_end_reason=normal
client_response aggregate, is_final=true, stream_end_reason=normal
```

### 5.2 判断

正常结束路径设计合理。

## 6. SSE EOF 无终止帧

当前代码采用宽松策略：

- EOF 没看到协议终止帧，不直接判失败。
- 返回 `Success=true`。
- 设置 `rc.StreamEndReason=truncated`。
- hybrid 模式认为这是异常路径，额外产生 frame_ref。

事件形态：

```text
upstream_response aggregate, stream_end_reason=truncated
upstream_response frame_ref × N
client_response aggregate, stream_end_reason=truncated
client_response frame_ref × N
```

### 判断

合理。

原因：现实中代理/中间件可能丢终止帧，如果直接让客户失败会影响兼容性；内部保留 `truncated` 和 frame_ref 用于排障即可。

## 7. SSE 中断/异常场景

### 7.1 上游 SSE event 过大

触发：`ErrSSEEventOversize`

当前行为：

- `StreamEndReason=provider_error`
- `DisconnectStage=upstream_oversize_frame`
- terminal rawbody emit
- hybrid 下 aggregate + frame_ref

判断：合理。

### 7.2 SSE read error

触发：读取上游 SSE body 时出错。

当前行为：

- `StreamEndReason=provider_error`
- `DisconnectStage=sse_read_error`
- terminal rawbody emit
- hybrid 下 aggregate + frame_ref

判断：合理。

### 7.3 client context cancelled

触发：客户端断开、请求 ctx cancelled。

当前行为：

- `StreamEndReason=client_disconnect`
- `DisconnectStage=sse_context_cancelled`
- terminal rawbody emit
- hybrid 下 aggregate + frame_ref

判断：合理。

### 7.4 client write failed

触发：写客户响应失败，例如慢客户端、断连、write timeout。

当前行为：

- `StreamEndReason=client_disconnect`
- `DisconnectStage=sse_write_failed`
- terminal rawbody emit
- hybrid 下 aggregate + frame_ref

整体方向合理，但存在“client_response frame 捕获时机”问题，见第 8.1 节。

### 7.5 first-token timeout

触发：上游 HTTP response 已返回，但首帧迟迟没有到达。

当前行为：

- 如果还没写客户 headers，则返回非流式 504 JSON。
- 标记 `first_token_timeout`。
- 但没有 emit upstream_response terminal RawBodyEvent。

判断：存在缺口，见第 8.2 节。

### 7.6 上游 SSE endpoint 返回 HTTP 4xx/5xx

触发：上游返回非 2xx，body 是错误 JSON。

当前行为：

- 读取 `errBody`。
- 返回 `UpstreamResult{Body: errBody}`。
- 后续 responder 写客户 error。
- 但 SSE transport 没有 emit `upstream_response` RawBodyEvent。

判断：存在缺口，见第 8.3 节。

## 8. 发现的问题与解决方案

### 8.1 P0：SSE client_response RawBodyEvent 捕获发生在实际 Write 前

#### 当前实现

`SSEDisclosureWriter.Write` 当前顺序：

```go
out := p
out = rewriteSSEEvent(...)
s.emitRawBody(out)
s.ResponseWriter.Write(out)
```

也就是说，RawBodyEvent 先记录，之后才真正写给客户。

#### 问题

如果 `ResponseWriter.Write(out)` 失败：

- RawBodyEvent 已经记录该 frame 为 `client_response`。
- 但客户实际没有收到该 frame。

这会导致：

- client_response aggregate 多记录一帧。
- 客户断连排障时误判客户已经收到最后一帧。
- 如果 RawBodyEvent 用于交付审计、账务争议、客户实际收到内容复核，会不准确。

#### 解决方案

将 `emitRawBody(out)` 移到实际 write 成功之后：

```go
func (s *SSEDisclosureWriter) Write(p []byte) (int, error) {
    out := p
    if !(s.disclosure.PassThroughSystemFingerprint && s.disclosure.ModelFieldStrategy == "echo_upstream") {
        out = rewriteSSEEvent(p, s.rc, s.disclosure)
    }

    if _, err := s.ResponseWriter.Write(out); err != nil {
        return 0, err
    }

    s.emitRawBody(out)
    return len(p), nil
}
```

#### 验收

新增测试：

- `TestSSEDisclosureWriter_RawBodyCapture_AfterWriteSuccess`
- `TestSSEDisclosureWriter_RawBodyCapture_NoClientEventOnWriteFailure`

断言：

- write 成功后才产生 `client_response` RawBodyEvent。
- write 失败时不产生该帧的 `client_response` RawBodyEvent。

### 8.2 P0/P1：first-token timeout 缺 upstream_response terminal RawBodyEvent

#### 当前实现

pre-first-frame timeout 分支会直接 return：

```go
return &model.UpstreamResult{
    StatusCode: http.StatusGatewayTimeout,
    Streamed: false,
}
```

但没有调用：

```go
EmitUpstreamResponseSSETerminalRawBody
```

#### 问题

RawBodyEvent 上只能看到：

```text
upstream_request
client_response 504 JSON
```

看不到：

```text
upstream_response terminal, frame_count=0, stream_end_reason=first_token_timeout
```

这会让排障无法区分：

- DNS/TCP/TLS 连接都没建立；
- 上游返回了 headers，但卡在首帧；
- gateway 自己在首 token watchdog 超时。

#### 解决方案

在两个 pre-first-frame timeout return 分支前补 terminal emit：

```go
if opts.RawBodyCaptureEnabled {
    observe.EmitUpstreamResponseSSETerminalRawBody(
        opts.Emitter,
        rc,
        resp.StatusCode, // 或 http.StatusGatewayTimeout，建议见下方
        resp.Header,
        rawFrameSeq,
        "first_token_timeout",
    )
}
```

推荐语义：

- `RawBodyEvent.StatusCode` 记录上游实际 HTTP status，例如 200。
- `StreamEndReason=first_token_timeout` 表示首帧超时。
- RequestEvent/ErrorEvent 记录客户响应 504。

这样更准确表达：上游 HTTP 层已响应，但 SSE body 首帧超时。

#### 验收

新增测试：

- `TestStream_RawBodyCapture_FirstTokenTimeout_EmitsEmptyUpstreamTerminal`

断言：

- 有 `upstream_request`。
- 有 `upstream_response` terminal event。
- `frame_count=0`。
- `is_final=true`。
- `stream_end_reason=first_token_timeout`。
- 客户响应仍是 504 JSON。

### 8.3 P1：SSE 上游 HTTP 4xx/5xx body 缺 upstream_response RawBodyEvent

#### 当前实现

`HTTPTransport.Stream` 中上游返回 `resp.StatusCode >= 400` 时：

```go
errBody, _ := io.ReadAll(...)
return &model.UpstreamResult{
    StatusCode: resp.StatusCode,
    Body: errBody,
}
```

但未调用：

```go
observe.EmitUpstreamResponseRawBody(...)
```

#### 问题

非 SSE `Do()` 路径会捕获 upstream error body；SSE 路径不会。

这造成两条路径不一致：

| 场景 | 非 SSE | SSE |
|---|---|---|
| 上游 4xx/5xx body | 有 upstream_response RawBodyEvent | 缺失 |

#### 解决方案

在 SSE `resp.StatusCode >= 400` 分支读取 `errBody` 后补：

```go
if opts.RawBodyCaptureEnabled {
    observe.EmitUpstreamResponseRawBody(opts.Emitter, rc, resp.StatusCode, resp.Header, errBody)
}
```

注意：这不是 SSE frame，而是普通 HTTP error body，因此使用 `EmitUpstreamResponseRawBody`，不是 `EmitUpstreamResponseSSEFrameRawBody`。

#### 验收

新增测试：

- `TestStream_RawBodyCapture_UpstreamHTTPError_EmitsUpstreamResponseBody`

断言：

- 有 `upstream_request`。
- 有 `upstream_response`。
- `status_code` 等于上游 4xx/5xx。
- payload 是上游 error body scrub 后内容。
- 后续 client_response error 仍正常捕获。

### 8.4 P2：per_frame 模式终止语义需要明确

#### 当前行为

per_frame 模式下：

- 每帧都会产生 RawBodyEvent。
- 终止帧本身可能 `is_final=true`。
- 成功返回前仍会调用 terminal emit，产生 payload-less terminal marker。

可能出现：

```text
frame N, is_final=true, stream_end_reason=normal
terminal marker, is_final=true, stream_end_reason=normal
```

#### 风险

如果消费端假设每条流只有一个 final event，可能重复计算或误判。

#### 解决方案选项

方案 A：保留 terminal marker，并文档化语义。

```text
per_frame 中 final frame 表示协议终止帧；terminal marker 表示网关生命周期终止。
```

方案 B：正常结束不额外发 terminal marker，只在异常路径发。

推荐：如果 per_frame 主要用于调试，方案 A 可以接受；如果希望消费端简单，方案 B 更好。

#### 验收

新增测试：

- `TestStream_RawBodyCapture_PerFrameTerminalSemantics`

明确断言 per_frame 正常结束到底是一种还是两种 final 信号。

### 8.5 P1：RawBodyEvent 是内部高敏事件，需权限治理

RawBodyEvent 中包含：

- `provider_id`
- `upstream_model`
- `resolved_api_type`
- `url`
- `headers`
- payload 内容
- `key_id`
- labels

这些对内部排障合理，但属于高敏信息。

#### 治理建议

- rawbody topic 只允许内部服务消费。
- rawbody 外置存储 URI 不得暴露给普通客户。
- admin 展示 rawbody 必须做权限控制和审计。
- rawbody payload scrub 只是基础防护，不等于完全脱敏。
- 客户侧 request inspector 默认不展示 upstream/rawbody，只展示 public error 和 request_id。

## 9. 场景合理性总表

| 场景 | 当前 RawBodyEvent 行为 | 判断 | 建议 |
|---|---|---|---|
| 非 SSE 正常成功 | 四类事件完整 | 合理 | 无 |
| 非 SSE 前置拒绝 | client_request + client_response error | 合理 | 无 |
| 非 SSE 上游 4xx/5xx | upstream_response + client_response error | 合理 | 无 |
| SSE 正常终止 | hybrid 下 upstream/client 各一个 aggregate | 合理 | 无 |
| SSE EOF 无终止帧 | `truncated` + frame_ref | 合理 | 无 |
| SSE read error | terminal + aggregate + frame_ref | 合理 | 无 |
| SSE event oversize | terminal + aggregate + frame_ref | 合理 | 无 |
| SSE client context cancel | terminal + aggregate + frame_ref | 合理 | 无 |
| SSE client write failed | 有 terminal，但可能多捕获未送达帧 | 有问题 | capture 移到 write 成功后 |
| SSE first-token timeout | 返回 504 JSON，但缺 upstream terminal | 有问题 | 补 frame_count=0 terminal |
| SSE 上游 HTTP 4xx/5xx body | 缺 upstream_response rawbody | 有问题 | 补 `EmitUpstreamResponseRawBody` |
| SSE per_frame 正常结束 | 可能双 final | 语义需明确 | 文档化或调整 |

## 10. 建议开发任务

| 任务 | 内容 | 文件 | 优先级 |
|---|---|---|---|
| T1 | SSE client_response rawbody 捕获移到 Write 成功后 | `internal/response/sse_disclosure_writer.go` | P0 |
| T2 | first-token timeout 补 upstream_response terminal rawbody | `internal/upstream/sse_transport.go` | P0/P1 |
| T3 | SSE HTTP 4xx/5xx error body 补 upstream_response rawbody | `internal/upstream/sse_transport.go` | P1 |
| T4 | 明确 per_frame terminal marker 语义 | `internal/upstream/sse_transport.go` / docs / tests | P2 |
| T5 | 补 RawBodyEvent SSE 回归测试 | `internal/response/*_test.go`、`internal/upstream/*_test.go`、`internal/observe/*_test.go` | P1 |
| T6 | rawbody topic / external store 权限治理 | 部署 / admin / event consumer | P1 |

## 11. 回归测试清单

建议新增或补强以下测试：

```text
TestSSEDisclosureWriter_RawBodyCapture_AfterWriteSuccess
TestSSEDisclosureWriter_RawBodyCapture_NoClientEventOnWriteFailure
TestStream_RawBodyCapture_FirstTokenTimeout_EmitsEmptyUpstreamTerminal
TestStream_RawBodyCapture_UpstreamHTTPError_EmitsUpstreamResponseBody
TestStream_RawBodyCapture_PerFrameTerminalSemantics
```

断言重点：

- client_response 表示“实际写给客户成功的内容”。
- first-token timeout 能看到 upstream_response terminal。
- SSE 上游 HTTP error body 与非 SSE 一样有 upstream_response RawBodyEvent。
- 正常 SSE hybrid 只产生 aggregate，不产生 frame_ref。
- 异常 SSE hybrid 产生 aggregate + frame_ref。
- per_frame 模式终止语义明确且测试固定。

## 12. 最终建议

如果 RawBodyEvent 只用于普通排障，当前实现大体可用；但如果它要用于：

- 客户争议处理；
- 实际交付内容审计；
- 账务复核；
- 安全合规留痕；
- SSE 中断 RCA；

则必须优先修复：

1. `client_response` SSE 捕获必须在 write 成功后发生。
2. first-token timeout 必须产生 upstream_response terminal RawBodyEvent。
3. SSE 上游 HTTP error body 必须产生 upstream_response RawBodyEvent。

修完后，RawBodyEvent 才能较准确地回答两个关键问题：

```text
上游到底返回了什么？
客户到底收到了什么？
```

## 13. 实现状态更新（2026-06-03）

三个 P0/P1 代码缺口已修复并加防回归测试；8.4/8.5 是语义/治理决策项，未做代码改动。

| 项 | 状态 | 改动 |
|---|---|---|
| 8.1 client_response 在 Write 后捕获 | ✅ 已修 | `sse_disclosure_writer.go`：`emitRawBody` 移到 `ResponseWriter.Write` 成功之后；Write 失败不记该帧 |
| 8.2 first-token timeout 补 upstream terminal | ✅ 已修 | `sse_transport.go` 两个 `!headersWritten && firstTokenReceived==0` 分支补 `EmitUpstreamResponseSSETerminalRawBody`（`frame_count=0`、`StatusCode`=上游实际、`StreamEndReason=first_token_timeout`）；新增常量 `model.StreamEndFirstTokenTimeout` |
| 8.3 SSE 上游 4xx/5xx 补 upstream_response | ✅ 已修 | `sse_transport.go` `resp.StatusCode>=400` 分支补 `EmitUpstreamResponseRawBody`，与非 SSE `Do()` 对齐 |
| 8.4 per_frame 终止语义 | ⏸ 未做 | P2，需先决定"正常结束发一个还是两个 final 信号"再固化 |
| 8.5 RawBodyEvent 权限治理 | ⏸ 未做 | 非网关代码，属消费侧/部署治理（topic 内部消费、外置 URI 不暴露、admin 权限+审计） |

新增回归测试：

```text
internal/response/sse_disclosure_rawbody_gap_test.go
  TestSSEDisclosureWriter_RawBodyCapture_AfterWriteSuccess
  TestSSEDisclosureWriter_RawBodyCapture_NoClientEventOnWriteFailure
internal/upstream/raw_body_sse_gaps_test.go
  TestStream_RawBodyCapture_FirstTokenTimeout_EmitsEmptyUpstreamTerminal
  TestStream_RawBodyCapture_UpstreamHTTPError_EmitsUpstreamResponseBody
```

全量 `go test ./...` 绿，`go vet` 干净。
