# bridge-v2 — 协议核心架构收尾重构 spec

> 本目录是「删除请求体统一 IR `StandardRequest`、把两条跨协议 bridge 改成 wire-to-wire 直译」这次重构的**行为 oracle**。实现 P2/P3 的人（含 codex）以这里为准，不要凭协议文档重新设计。
>
> 来源：2026-06-19 四个只读调研 agent 的实证 + GPT Pro 协议层方案 + 双方交叉综合。

## 0. 一句话目标

**只删请求方向的 `StandardRequest`（请求体统一 IR）；响应/流式方向的 `StandardEvent` / `StandardStreamEvent` / `SSEConverter` / formatter 全部保留且行为冻结。**

这两个是不同的东西，名字都带 Standard，但：

| IR | 方向 | 处置 |
|---|---|---|
| `StandardRequest` | 请求（入站 body → 出站 body） | **删** |
| `StandardEvent` / `StandardStreamEvent` | 响应（上游 SSE → 客户端 SSE） | **保留，冻结，禁止重写** |

为什么响应方向不动：它是 hub-and-spoke（4 上游 parser → event → 4 formatter，N+M 而非 N×M），且 15 个对抗性 conformance 修复焊死在 formatter/sse_converter 里（见 `response-streaming-frozen.md`）。重写流式 = 把最高风险区重新打开、把每个修复复制 N 遍。而且 formatter 吃的是 `StandardResponse`/`StandardStreamEvent`，**不依赖 `StandardRequest`**，两者干净解耦。

## 1. 六条通道（目标态）

| # | 通道 | 类型 |
|---|---|---|
| 1 | responses → responses | passthrough（含别名 model-patch） |
| 2 | anthropic → anthropic | passthrough |
| 3 | chat → chat | passthrough |
| 4 | gemini → gemini | passthrough |
| 5 | responses → chat | 协议转换 bridge（直译） |
| 6 | anthropic → chat | 协议转换 bridge（直译） |

同协议（1-4）走字节透传 + 仅 model 字段定点改写（P1 已落地，见 `fast_path.go:canSameWireModelAliasPatch` / `transport.go`）。跨协议（5-6）直译，不经任何统一 IR。

## 2. 阶段计划

| 阶段 | 内容 | spec |
|---|---|---|
| **P1** | same-wire passthrough + 别名 model-patch（解 kimi-k2.7-code） | 已完成，`fix/same-wire-model-alias-patch` |
| **建骨架** | `internal/wire/*` DTO + `internal/bridge/*` + `bridgeutil/{rawjson,diagnostics}` + shadow-compare harness + intentional-diff manifest + import-边界 CI | 本目录 + §4 |
| **P2b** | `anthropic→chat` 请求方向**真断奶**（入口换 raw，去掉内部临时 StandardRequest） | `anthropic-to-chat.md` |
| **P2a** | `responses→chat` 请求方向直译（大头，以现有 decoder/converter 为 oracle） | `responses-to-chat.md` |
| **P3** | 迁移 StandardRequest 旁路消费者 → 整类删除 `StandardRequest` + 4×`StandardToX` | `std-consumer-migration.md` |

响应/流式全程不动，见 `response-streaming-frozen.md`。

> 注意：本次重构只在 **gateway 协议核心**（请求翻译 + passthrough + bridge）内。Billing → Publisher → Gateway 的管理/配置面是**另一条并行线**（另一个 codex 负责），不在此范围。

## 3. 目标包结构（采纳 GPT Pro，收窄到请求方向）

```
internal/
  wire/
    chat/        # Chat Completions request DTO（presence-aware）
    anthropic/   # Anthropic Messages request DTO
    responses/   # Responses request DTO
  bridge/
    anthropicchat/   request.go   # raw anthropic JSON -> chat JSON
    responseschat/   request.go   # raw responses JSON -> chat JSON
    bridgeutil/
      rawjson/        # presence / null / zero-value 区分的 JSON 工具
      diagnostics/    # decisions（drop/reject/serialize/clamp）记录
```

**红线（GPT Pro 全篇最重要的判断）**：**共享工具可以，共享语义不能有。** `rawjson`、`diagnostics` 这类字节/日志工具安全共享；一旦出现「标准 Message」「标准 ContentBlock」「标准 Event」就是又长回旧 IR。请求方向现阶段不需要 `sse`/`jsonfrag`（那是流式用的，流式不重写）。

接口：每条 bridge 自己的 typed API，**不设全局 `Translator` 接口**。薄 `Meta` 只放 request_id/response_id/stream/decisions/stop_sequences——**绝不塞「标准消息列表」**。

```go
// bridge/anthropicchat/request.go
func TranslateRequest(raw []byte, opts Options) (chatBody []byte, meta Meta, decisions []Decision, err error)
// 禁止保留 func TranslateRequest(std *model.StandardRequest, ...) —— 那只是把债从一个包挪到另一个包
```

## 4. Guardrail（实现时强制）

1. **import 边界 CI**：`internal/bridge/**` 禁止引用 `model.StandardRequest` / `model.StandardMessage` / `model.StandardTool` / `model.ContentPart`。（`model.APIError` 临时允许，更好是抽到 `internal/apierror`。）加一条 `go vet`/staticcheck/脚本检查，违反即 fail。
2. **request-only shadow compare**：每条 bridge 双跑——旧 `raw → DecodeX → StandardRequest → 旧 converter → chat JSON` vs 新 `raw → bridge/request.go → chat JSON`，对 chat body 做 **canonical JSON diff**。非 intentional diff 必须逐字节等价。**不覆盖 stream**（流式不改）。
3. **intentional-diff manifest**：新 bridge 修了旧 bug 的地方必须登记（见 `frozen-behavior-and-intentional-diffs` 段，下方）。等价处自动保证、修复处显式记录——既不丢历史修复、又不把旧 bug 当「必须复制的行为」。
4. **decisions 进 fixture**：不能只断言最终 chat body，否则字段被静默吞了不知道。每条翻译输出结构化 decisions（`{path, action, reason}`），fixture 一并断言。生产侧出 metrics：`bridge_decision_total{action,path}`、`bridge_missing_final_usage_total` 等。
5. **首版冻结旧行为，禁止顺手「改善」协议语义**（见各 request spec 的「冻结行为」段）。想改 → 走 intentional-diff 单开，不混进首版。
6. **分支**：按 `git-branching-standard`——从 `prod` 切功能分支，合 `test` 测，再用功能分支合 `prod`，禁止 test 直合 prod。

### intentional-diff manifest 模板

```yaml
# docs/bridge-v2/intentional-diffs.yaml
- case: anthropic_user_tool_result_interleaved
  bridge: anthropic_to_chat
  path: /messages
  old_behavior: reject (tool_result 必须是 user content 前缀)
  new_behavior: 暂不改 —— 首版保持 reject
  reason: 本次目标是删 IR，不是改 tool loop 语义
```

## 5. 落地顺序

P1（已完成）→ 建骨架（wire DTO + bridgeutil + shadow harness + import CI）→ P2b（轻、先验证骨架）→ shadow 全绿 → P2a（重）→ shadow 全绿 → P3（迁消费者 → 删 StandardRequest）。
