# P3 — StandardRequest 旁路消费者迁移清单

> 删 `StandardRequest` 不是删 struct 那么简单——它被请求翻译之外的大量旁路读着（鉴权/路由/限流/可观测/计费）。P3 必须**先把这些消费者迁到轻量 request-context facts，再整类删除** `StandardRequest` + 4×`StandardToX`。否则牵一发动全身。
>
> 来源：std 消费者耦合审计 agent（2026-06-19）。排在 P2a/P2b shadow 全绿之后做。

## 消费者全景（非 convert、非 _test）

| 功能域 | 文件:行 | 读的字段 | 用途 | 删 std 后取数来源 |
|---|---|---|---|---|
| ingress 扁平化 | decoder.go:568-587 `populateStdContext` | User/Messages/Tools/Metadata/Tags/Stream/ResolveReasoning/ResponseFormat/PreviousResponseID/Store/Truncation | 写 rc 扁平字段（EndUser/MessageCount/HasTools/HasVision/RequestFeatures…） | 解码时直接从 raw 填 rc，不经 std |
| ingress rewrite 判定 | decoder.go:620-628 + fieldpolicy/presence.go | Metadata/Tags/Reasoning/Responses stateful/GeminiNativeTools/SafetySettings/TopK/Thinking/ThinkingBudget | `RequiresUpstreamBodyRewrite` | raw 字段 presence 检测 |
| **auth TPM** | auth/token_estimate.go:87 → tokencount.StandardRequestText | Messages[].Content + Tools[].Function.* | BPE tokenizer 入口预扣 | **P0**：raw 实时 parse 或 ingress 生成轻量「文本摘要」结构 |
| **routing normalize** | routing/normalizer.go:14-68 | Temperature/TopP/Freq/Presence/MaxTokens（**读+写回**） | clamp 钳位 | **P0**：clamp 改成就地 patch rawBody 或提到 rc 顶层（注意是写回，不只读） |
| **routing 候选过滤** | routing/policy_filter.go:211-304 `requestedParams` | 20+ 参数字段 | 与 route RequiredParams 比对过滤候选 | **P0**：扩 rc.RequestFeatures/RequestPolicyFacts（现只 6 个 bool，不够） |
| routing responses 准入 | routing/protocol_strategy_enforce.go:108-125 | PreviousResponseID/Store/Truncation/ResolveReasoning | bridge 场景拒 stateful | P1：部分已在 RequestFeatures/Hints |
| upstream convert 入口 | transport.go:598,648 | 整体 rc.Std | adapter.BuildRequest（convert 路径） | P2：convert 删除后此入口消失 |
| upstream disposition 观测 | transport.go:711-936 `recordConvertStripDispositions` | 几乎所有字段 | FieldDisposition 事件（纯观测） | P1：passthrough 无 convert 即不需要；bridge 从自己 parsed struct 读 |
| upstream param policy | transport.go:986-1025 | 整体 rc.Std | EvaluateOpenAIRequestParamPolicy | P2：随 convert 接口变更 |
| upstream SSE token fallback | sse_transport.go:918-931 | Messages[].Content len | SSE 断裂估 input token | P3-低：兜底可用 BodySize/4 |
| dispatch affinity | dispatch.go:986 `writeStatefulResponseAffinity` | **Store** | store=false 跳过 affinity 写 | P3-低：改读 rc.Hints.Store / ingress 提顶层。⚠️ 别在 P2 把 store 语义改坏 |
| dispatch native 优选 | dispatch.go:1165 `statefulFieldsPresent` | PreviousResponseID/Store/Truncation | 有状态字段优选 native plan | P1：已有 RequestFeatures.ResponsesStateful，需知道具体哪个字段 |
| dispatch responses contract | dispatch.go:1225 `enforceResponsesContract` | PreviousResponseID/Store/Truncation | Compatible 拒 stateful 400 | P1：同上 |
| model facts | model/request_requirement.go:64-180 | 几乎全部字段 | BuildRequestRequirement（binding-aware shadow） | P2：shadow data，可从 RequestFeatures+Hints 重建，可暂缓 |
| response token fallback | responder.go:528 + usage_extractor.go:527 → tokencount.StandardRequestText | Messages[].Content + Tools[].Function.* | tokenizer 兜底 | **P0**：同 auth TPM |
| runtime prober | runtime/model_prober.go:234 | 构造最小 StandardRequest | 健康探测请求 | P3-低：保留局部 std 实例即可 |

## 删 std 阻塞排序（迁移顺序）

1. **P0**（最难，先迁）：
   - `tokencount.StandardRequestText`（auth TPM + response fallback，3 调用点）：读 Messages.Content + Tools.Function.*。→ 新接口从 rawBody parse 或 ingress 生成轻量文本结构。
   - `routing/normalizer`：是**写回** std 的 clamp，不只读。→ 就地 patch raw 或 rc 顶层。
   - `routing/policy_filter.requestedParams`：20+ 参数。→ 扩 RequestFeatures/RequestPolicyFacts。
2. **P1**：dispatch stateful 判断 + responses 准入 + disposition 观测（passthrough 不需要、bridge 自持）。
3. **P2**：convert 入口（随 StandardToX 删除消失）、request_requirement（shadow，可缓）。
4. **P3-低**：affinity store、SSE fallback、prober。

## 跨协议通用元数据（删 std 最难绕，建议进 request-context facts）

`Messages[].Content`（tokenizer）、`Tools[]`（路由过滤+计费+观测）、`MaxTokens`（normalizer 写回+TPM）、`Temperature/TopP/Freq/Presence`（normalizer clamp）、`PreviousResponseID/Store/Truncation`（responses stateful，4 处读）、`Stream`（已扁平到 rc.Stream）。

建议落到：`rc.RequestFeatures` / `rc.RequestPolicyFacts` / `rc.ResponseStateHints` / `rc.TokenCountInput`（或类似 facts），ingress 解码时一次性填好，下游一律读 rc facts 不读 std。

> 关键文件：见上表。`rc.Std` 声明在 `internal/model/request_context.go:221`。
