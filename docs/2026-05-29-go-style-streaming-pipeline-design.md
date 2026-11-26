# Go 风格流式管道设计记录

- 日期:2026-05-29
- 状态:Design Note / 不立即改生产主链路
- 背景:参考 Claude Code 源码分析中的 AsyncGenerator 流式输出模式,整理适合网关的 Go 风格流式管道设计。
- 关注范围:网关 SSE / streaming response 的读取、解析、转换、观测、写出与背压控制。

## 1. 结论

Claude Code 的 AsyncGenerator 管道模式值得借鉴的是思想,不是 JS 语法本身。

网关当前已经具备类似 AsyncGenerator 的核心效果:

- 上游 SSE frame 逐帧读取。
- 下游逐帧 `Write` + `Flush`。
- 不缓冲完整响应。
- 客户端慢时 `ResponseWriter.Write` 阻塞,从而自然暂停读取上游。
- 写超时 / 客户端断开会释放上游连接和网关资源。

但当前实现还不是显式的 staged streaming pipeline。`internal/upstream/sse_transport.go` 的一个大循环承担了多个职责:

- upstream SSE event 读取。
- first-token timeout。
- terminal frame 检测。
- usage / token 统计。
- raw body capture。
- lazy header write。
- client write / flush / write deadline。
- keepalive 注入。
- truncation / disconnect 分类。
- final usage / `response.completed` 注入。

后续可以借鉴 AsyncGenerator 的事件管道思想,但落地应采用 Go 风格:

```text
pull-based StreamIterator + StreamEvent + staged processor/sink
```

不建议直接照搬为多级 goroutine/channel pipeline。

## 2. 当前网关流式链路

当前主链路可概括为:

```text
upstream resp.Body
  -> bufio.Reader
  -> readSSEEvent()
  -> protocol parser / usage accumulator
  -> http.ResponseWriter.Write(event)
  -> Flush()
  -> client
```

关键代码位置:

- `internal/upstream/sse_transport.go`
  - `HTTPTransport.Stream`
  - `readSSEEvent`
  - `selectStreamParser`
  - `startSSEKeepaliveLoop`
  - `mirrorFrameToSink`
  - `applyStreamedTokenFallback`
- `internal/response/usage_extractor.go`
  - `ExtractUsageFromSSELine`
- `internal/upstream/sse_parsers.go`
  - provider-specific stream usage/text parser

当前已经具备的生产保护:

| 能力 | 当前行为 |
|---|---|
| 不缓冲完整响应 | 每次只读一个 SSE event |
| 自然背压 | 下游 `Write` 未完成前不继续读取下一帧 |
| 慢客户端保护 | per-chunk write deadline |
| 首帧超时 | first-token watchdog before header commit |
| 长连接保活 | SSE keepalive comment frame |
| 终止识别 | OpenAI `[DONE]`, Anthropic `message_stop`, Gemini `finishReason`, Responses terminal event 等 |
| 截断识别 | EOF-without-terminal 标记 `StreamEndTruncated` |
| usage 统计 | SSE frame 中提取 usage,缺失时 fallback estimate |
| 观测旁路 | raw body capture / mirror sink best-effort |

## 3. 与 Claude Code AsyncGenerator 的映射

| Claude Code | 网关中的对应概念 | 差异 |
|---|---|---|
| `AsyncGenerator.yield` | 每个 SSE frame / normalized stream event | Go 中不需要 JS yield 语法 |
| consumer `next()` 控制生产 | `w.Write` 阻塞控制上游读取 | Go HTTP/TCP 层自然背压 |
| React/Ink render | client HTTP stream / SDK reader | 网关不做 UI render |
| tool progress event | gateway keepalive / usage / terminal / error event | 网关不执行工具 |
| lazy computation | frame 被消费时才解析/转发 | 当前大循环已经接近 |
| pipeline stages | source/parser/transform/observe/sink | 当前尚未显式模块化 |

借鉴点:

```text
事件逐级流动,不整包缓存;
消费者慢则生产暂停;
每个 stage 只处理自己负责的语义;
观测旁路不能阻塞主输出。
```

不借鉴点:

```text
React render / REPL 事件模型;
工具执行 progress 管道;
JS AsyncGenerator 语法;
多级 channel + goroutine 的机械仿写。
```

## 4. Go 风格目标抽象

### 4.1 StreamEvent

建议引入统一事件类型作为内部边界:

```go
type StreamEventKind string

const (
    StreamEventData              StreamEventKind = "data"
    StreamEventUsage             StreamEventKind = "usage"
    StreamEventKeepalive         StreamEventKind = "keepalive"
    StreamEventTerminal          StreamEventKind = "terminal"
    StreamEventSyntheticTerminal StreamEventKind = "synthetic_terminal"
    StreamEventError             StreamEventKind = "error"
)

type StreamEvent struct {
    Kind      StreamEventKind
    Protocol  string
    Raw       []byte // exact upstream or outbound frame bytes when relevant
    Data      []byte // parsed `data:` payload when available
    Usage     *model.StandardUsage
    Terminal  bool
    EndReason string
    Err       error
}
```

原则:

- `Raw` 必须保持可选,避免每个 stage 都复制大块 bytes。
- hot path 默认尽量零拷贝或少拷贝。
- 只有观测/审计需要持久化时才复制。
- `StreamEvent` 不应携带 raw API key、Authorization、完整 secret header。

### 4.2 StreamIterator

建议使用 pull-based iterator,而不是 push-based channel:

```go
type StreamIterator interface {
    Next(ctx context.Context) (StreamEvent, error)
    Close() error
}
```

语义:

- `Next` 只在下游准备消费下一帧时调用。
- 下游写未完成时,不会提前读取上游下一帧。
- `io.EOF` 表示 upstream 正常结束;是否看见 terminal frame 由 event/state 判断。
- `Close` 必须释放 upstream body / temp resource。

### 4.3 Stage Processor

可以用简单 processor 组合,不要一开始设计复杂框架:

```go
type StreamStage interface {
    Process(ctx context.Context, ev StreamEvent, rc *model.RequestContext) ([]StreamEvent, error)
}
```

`Process` 返回 slice 是为了支持一个输入 frame 产生 0/N 个输出事件,例如:

- 过滤 keepalive。
- 一个 upstream event 转多个 outbound event。
- EOF 后注入 synthetic usage / terminal。

但 hot path 应避免频繁分配。实现时可先用 callback/sink 写法或 small fixed buffer。

### 4.4 StreamSink

下游写出封装为 sink:

```go
type StreamSink interface {
    WriteEvent(ctx context.Context, ev StreamEvent) error
    Flush() error
    Close(endReason string) error
}
```

HTTP SSE sink 负责:

- lazy header write。
- `Content-Type: text/event-stream`。
- `X-Accel-Buffering: no`。
- write deadline。
- `ResponseWriter.Write`。
- `Flush`。
- slow client / disconnect classification。

## 5. 推荐目标分层

目标管道:

```text
1. Source
   upstream resp.Body -> StreamEvent

2. Decode
   OpenAI / Anthropic / Gemini / Cohere / Responses SSE parser

3. Transform
   inbound protocol formatter
   OpenAI-compatible passthrough
   Responses-compatible synthesis
   final usage / response.completed injection

4. Observe
   usage accumulator
   raw body capture
   terminal classification
   DecisionTrace / RequestEvent facts

5. Sink
   http.ResponseWriter
   Flush
   write deadline
   keepalive
   client disconnect handling
```

对应职责:

| Layer | 职责 | 不应该做 |
|---|---|---|
| Source | 读取上游 frame、处理 oversize、处理 upstream read error | 不解析业务字段 |
| Decode | 协议级 terminal/usage/text 提取 | 不写客户端 |
| Transform | 协议转换、synthetic event 注入 | 不做 Redis/外部 I/O |
| Observe | 更新 rc、metrics、raw capture、trace | 不阻塞主链路 |
| Sink | 写 HTTP client、flush、deadline、keepalive | 不解析 provider JSON |

## 6. 背压原则

必须显式写入设计约束:

```text
Stream pipeline must be pull-based.
No stage may prefetch unbounded upstream frames.
No stage may buffer the full response.
No stage may spawn unbounded goroutines per frame.
Side-channel observers must be best-effort and non-blocking.
Client write backpressure must propagate to upstream reads.
```

当前 Go/HTTP 实现中的背压路径:

```text
client slow
  -> ResponseWriter.Write blocks
  -> Stream loop does not call readSSEEvent
  -> gateway stops reading upstream socket
  -> TCP receive window shrinks
  -> upstream send slows/stalls
```

这正是 AsyncGenerator “consumer 不拉取,producer 暂停” 在 Go HTTP 代理层的等价形式。

## 7. 为什么不建议 channel 化

不建议第一版做成:

```go
chan StreamEvent -> chan StreamEvent -> chan StreamEvent -> writer
```

原因:

- channel buffer 容量难定,容易意外预读,破坏背压。
- 多 goroutine stage 错误传播复杂。
- 客户端断开时 close 顺序复杂,容易泄漏 goroutine。
- 高并发 SSE 下 goroutine/内存成本更难预测。
- `http.ResponseWriter` 不能并发写,最终仍要串行化。

可以接受的 goroutine:

- keepalive 定时注入,但必须和真实 frame 写出共用 mutex。
- 非阻塞观测旁路,但必须 bounded/best-effort,不能反压主输出。

## 8. 兼容当前生产语义的迁移路线

不要为了抽象一次性重写 `sse_transport.go`。建议渐进拆分:

### Phase 0: 只记录边界,不改行为

- 在文档中固定 pull-based streaming contract。
- 给 `sse_transport.go` 增加注释,标出 Source/Decode/Transform/Observe/Sink 边界。

### Phase 1: 抽纯函数

先抽不涉及 I/O 的逻辑:

- terminal frame detection。
- stream end reason classification。
- final usage injection decision。
- synthetic `response.completed` injection decision。
- event kind classification。

成功标准:

- 单测覆盖 OpenAI `[DONE]`、Anthropic `message_stop`、Gemini `finishReason`、Responses `response.completed`。
- 行为与现有测试完全一致。

### Phase 2: 抽 Source

把 upstream frame 读取封装为 `SSESource`:

```text
resp.Body + max_event_bytes -> Next(ctx) -> StreamEvent
```

保持单 goroutine、pull-based。

### Phase 3: 抽 Sink

把 client write 逻辑封装为 `HTTPStreamSink`:

- lazy header write。
- write deadline。
- `Flush`。
- `X-Accel-Buffering: no`。
- keepalive loop。
- write failure classification。

成功标准:

- 慢客户端 / client disconnect / first-token timeout / headers-not-written 504 语义不变。

### Phase 4: 抽 Decode/Observe stage

把 provider-specific parse 与 usage accumulator 从主循环移出。

成功标准:

- usage/token extra tests 不回归。
- raw body capture hybrid/per-frame 行为不回归。

### Phase 5: Transform stage

把 Responses-compatible final event、usage injection、protocol-specific formatter 逐步纳入 Transform stage。

成功标准:

- `/v1/responses` streaming 不缺 `response.completed`。
- Chat/Anthropic/Gemini/Cohere SSE 线协议保持兼容。

## 9. 质量门禁

每次拆分必须保留以下测试维度:

| 场景 | 成功标准 |
|---|---|
| OpenAI normal stream | token frame 逐帧 flush, `[DONE]` 后正常结束 |
| Anthropic stream | `message_start/message_delta/message_stop` usage 与 terminal 正确 |
| Gemini stream | `finishReason` 被识别为 terminal |
| Responses-compatible stream | 必有 terminal `response.completed` 或等价 synthetic terminal |
| first-token timeout | headers 未写时返回 504 JSON envelope |
| upstream pre-stream 4xx/5xx | 不误写 SSE headers,保持 fallback/error envelope 行为 |
| mid-stream read error | 标记 disconnect/truncated,不 retry 已写出流 |
| slow client | write deadline 触发,释放 upstream connection |
| keepalive | 上游沉默时发送 comment frame,真实 frame 流动时不多发 |
| oversize frame | 返回 provider error 分类,不继续读完整大帧 |
| raw body capture | per-frame/hybrid 观测不阻塞主链路 |

## 10. 非目标

- 不把网关变成 agent runtime。
- 不引入 React/Ink/REPL 风格渲染模型。
- 不执行工具 progress event。
- 不为了抽象引入多级 channel 和无界 buffer。
- 不改变当前 wire compatibility。
- 不把完整响应读入内存再做转换。

## 11. 最终判断

当前网关已经在 I/O 层实现了 AsyncGenerator 模式的关键效果:

```text
逐帧读取 -> 逐帧处理 -> 逐帧写出 -> 下游背压自然传回上游
```

后续值得借鉴 Claude Code 的是“事件管道显式化”,但应落成 Go 风格的 pull-based streaming pipeline:

```text
StreamIterator.Next(ctx)
  -> StreamEvent
  -> pure stage processors
  -> HTTPStreamSink.WriteEvent()
```

这样能保留当前低内存、低延迟、自然背压的优势,同时让协议转换、usage 注入、terminal classification、observability 的边界更清晰。

文档结束。
