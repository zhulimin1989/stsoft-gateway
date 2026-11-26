# 网关 Event 字段级 Audit（未上线版）

> 状态：字段级合规审计 / 一次性改造清单
> 日期：2026-05-24（v3 修订）
> 范围：6 类 event 全字段大表 + 逐字段处置决策
>
> **前提：网关尚未上线，无外部消费方依赖**。本文按 master design §10 严格执行，**不为想象中的消费方留妥协字段**；上线前一次性收敛到目标 schema，不走 shadow / 两阶段 / 版本兼容路径。
>
> 配套文档：
> - `docs/2026-05-22-event-system-master-design.md` —— 字段归属规则权威源
> - `docs/2026-05-24-event-system-summary.md` —— 5 分钟全局总览
> - `docs/2026-05-24-event-system-walkthrough.md` —— 当前实现快照

---

## v3 修订摘要（vs v2）

| 修订点 | v2（考虑兼容） | v3（未上线一刀切） |
|---|---|---|
| UsageEvent 瘦身 | 两阶段：Stage 1 audit + v3 shadow ≥ 4 周；Stage 2 才删 | **一次性删 57 字段**，保留 26 个最小集 |
| B 类争议字段（KeyType/ParentKeyID/PolicyIDs/UpstreamKeyID/UpstreamKeyAlias/AccountID/TTFBMs）| ⚠️ 待 audit 决定 | **全部砍**（消费方实际需要时按需求加，不预留）|
| Failure 镜像（ExitPoint/FailStage/FailCode/FailType/DisconnectStage）| ⚠️ 待 audit（注释说"可能 billing 用"）| **全部砍**（去 RequestEvent.Error 取）|
| UsageEvent.PolicyBindings | 💀 兼容空字段保留 | **直接删字段**（恢复 settlement 明细时再加） |
| RequestEvent.Usage.QuotaSettlement | ⚠️ 架构待决策 | **砍**（settlement 主源在 UsageEvent，§10.3）|
| RequestEvent.Usage.PolicyBindings | 💀 兼容空字段保留 | **直接删字段** |
| RequestEvent.Trace.\*Us 8 字段 | ⚠️ 待商榷 | **保留**（吸收 ProcessEvent 语义）|
| OpsEvent.RequestID | ⚠️ 弱关联保留 | **砍**（按 §8.1 主语原则，挪 Attributes.request_id） |
| 测试改动 | "需同步改 dispatch_test.go" 当前置依赖 | **直接改测试，没上线无回归压力** |
| schema 版本 bump | UsageEvent v2→v3 / RequestEvent v1→v2 | **不 bump**，直接改 schema（当前版本号继续用）|
| ErrorEvent A/B 退役 | 拆两条线 + Phase 1→5 兼容窗口 | **同步直接退役**：A 类不再发，B 类改 EmitOps |
| ProcessEvent 退役 | Phase 1→5 | **直接删 schema/builder/topic** |

---

## 判断维度（严格）

1. 是否属于该 event 主语（§5.1）
2. 是否在 §10 字段归属规则**允许**的范围
3. 是否违反 §10.6 双写镜像禁令
4. 是否符合各 event 的"不应承载"清单（§6.5 / §7.3 / §8.3 / §9.3）
5. **是否真有具体消费方明确需要**（未上线 = 这一条永远是"否"，所以"为未来需求预留"= 砍）

## 处置标识

| 标识 | 含义 |
|---|---|
| ✅ | 保留 |
| ❌ | 删除 |
| 🔄 | 迁到另一个 event |
| 🗑 | 整个 event 退役 |

去掉 ⚠️ 和 💀——未上线就不留模糊态。

---

## 字段计数权威表（awk 从 Go struct 生成）

| Event / Struct | wire 字段 | process-only | Go struct 总数 |
|---|---|---|---|
| `RequestEvent`（顶层） | 14 | 0 | 14 |
| `RequestEvent.Base` | 11 | 0 | 11 |
| `RequestEvent.Request` | 31 | 0 | 31 |
| `RequestEvent.Usage` | 12 | 0 | 12 |
| `RequestEvent.Error` | 15 | 0 | 15 |
| `RequestEvent.Decision` | 22 | 0 | 22 |
| `RequestEvent.Alert` | 7 | 0 | 7 |
| `RequestEvent.Audit` | 1 | 0 | 1 |
| `RequestEvent.Trace` | 8 | 0 | 8 |
| `RequestEventAttempt`（子结构）| 24 | 0 | 24 |
| `RequestEventDecisionStep`（子结构）| 8 | 0 | 8 |
| `UsageEvent` | 83 | 0 | 83 |
| `ProcessEvent` | 38 | 0 | 38 |
| `ErrorEvent` | 35 | 0 | 35 |
| `OpsEvent` | 12 | 0 | 12 |
| `RawBodyEvent` | 29 | 1 | 30 |
| `RawBodyRef`（子结构）| 10 | 0 | 10 |

---

## 1. RequestEvent —— canonical 总账（目标态 ~96 字段）

定位（§6.1）：单次请求唯一权威事实，吸收 ErrorEvent + ProcessEvent 旧职责。
文件：`internal/model/request_events.go`

### 1.1 顶层（14 字段，全留）

| # | 字段 | 处置 |
|---|---|---|
| 1-14 | Version / EventType / EventID / RequestID / OccurredAt / Base / Request / Usage / Error / Decision / Alerts / Audit / Trace / RawBodyRefs | ✅ |

### 1.2 Base（11 字段，全留）

ClientRequestID / KeyID / KeyType / ParentKeyID / PolicyIDs / AppName / SessionID / EndUser / RequesterIP / UserAgent / Labels —— ✅

### 1.3 Request（31 字段，全留）

Method / APIPath / CallType / InboundProtocol / ResponseContract / RequestedModel / ServedModel / ProviderID / UpstreamModel / UpstreamRequestID / UpstreamKeyID / UpstreamKeyAlias / AccountID / BodySize / MessageCount / MaxTokens / IsStream / HasToolCalls / HasVision / ModelParameters / Metadata / Tags / IdempotencyKey / IsIdempotentReplay / RoutePolicy*（7） —— ✅

**新增 §12.2 补齐**（ErrorEvent A 类承接面）：
- `Request.UpstreamProtocol` —— 当前 RequestEvent 无对应字段
- `Request.ResolvedApiType` —— 当前 RequestEvent 无对应字段

### 1.4 Usage（12 字段 → 8 字段，砍 4）

| # | 字段 | 处置 | 备注 |
|---|---|---|---|
| 1 | Status | ✅ | |
| 2 | StatusCode | ✅ | |
| 3 | FinishReason | ✅ | |
| 4 | DisconnectStage | ✅ | |
| 5 | ResponseSizeBytes | ✅ | |
| 6 | **QuotaSettlement** | ❌ | settlement 主源按 §10.3 归 UsageEvent，删这边。测试 `dispatch_test.go:646-689` 同步改 |
| 7 | **PolicyBindings** | ❌ | 当前永久 nil，且 §10.3 settlement 归 UsageEvent，**字段直接删** |
| 8 | TTFBMs | ✅ | |
| 9 | StartedAt | ✅ | |
| 10 | EndedAt | ✅ | |
| 11 | **AuthCacheHit** | ❌ | 审计字段，非 request 主语义，挪到 Trace 或 Attributes |
| 12 | **UpstreamRetryAfterMs** | ❌ | 跟 Error.UpstreamRetryAfterMs 双写，只留 Error |

### 1.5 Error（15 字段 → 12 字段，砍 3）

| # | 字段 | 处置 | 备注 |
|---|---|---|---|
| 1-11 | Stage / Type / Code / Message / PanicValue / StackTrace / UpstreamStatusCode / UpstreamRetryAfterMs / UpstreamBody / DisconnectDetected / DisconnectReason | ✅ | |
| 12 | **PolicyGate** | ❌ | 跟 Decision.PolicyGate 双写，只留 Decision |
| 13 | **ProviderGate** | ❌ | 跟 Decision 双写，只留 Decision |
| 14 | **MatchedPolicies** | ❌ | 跟 Decision 双写，只留 Decision |
| 15 | RejectAttrs | ✅ | |

### 1.6 Decision（22 字段，全留）

Region / RoutingStrategy / RoutingReason / ResolvedModel / ModelResolution / AllowFallback / FallbackPolicySource / IsFallback / FallbackCount / FallbackReason / ActualModel / FallbackChain / RerouteCount / RerouteChain / PlansExhausted / MatrixSkippedCount / CBSkippedCount / PolicyGate / ProviderGate / MatchedPolicies / Steps[] / Attempts[] —— ✅

#### 1.6.1 DecisionStep（8 子字段，全留）

Stage / Component / StepCode / Result / Detail / Priority / RecordedAt / Attributes —— ✅

#### 1.6.2 Attempt（24 子字段，全留 + 1 决策）

| # | 字段 | 处置 |
|---|---|---|
| 1-16 | AttemptIndex / ProviderID / UpstreamModel / UpstreamKeyID / UpstreamKeyAlias / AccountID / Priority / Status / StatusCode / EndReason / RetryAfterMs / LatencyMs / TTFBMs / ShouldFallback / Streamed / UpstreamRequestID | ✅ |
| 17-20 | ErrorClass / ErrorScope / ProviderCode / ProviderType | ✅ ErrorEvent A 类承接面 |
| 21-22 | UpstreamURL / UpstreamAPIKeyMasked | ✅ 已脱敏 |
| 23-24 | RecordedAt / Attributes | ✅ |

### 1.7 Alerts / Audit / Trace / RawBodyRefs

| 子结构 | 字段数 | 处置 |
|---|---|---|
| Alert（每条 7 字段） | Stage / Type / Code / Severity / Message / RecordedAt / Attributes | ✅ |
| Audit | ProviderResponseHeaders | ✅ |
| **Trace（8 字段）** | IngressUs / AuthUs / RoutingUs / FlowControlUs / AdaptUs / ForwardUs / ResponseUs / DispatchUs | ✅ **保留**：作为 ProcessEvent 退役承接面，按 §6.6.3 边界事实例外 |
| RawBodyRefs（每条 10） | EventID / CaptureKind / AttemptIndex / PayloadStorage / PayloadURI / PayloadSizeBytes / PayloadSHA256 / Truncated / FrameSeq / IsFinal / StreamEndReason | ✅ |

### RequestEvent 改动汇总

| 操作 | 数量 | 字段 |
|---|---|---|
| ❌ 删除 | 7 | Usage.{QuotaSettlement, PolicyBindings, AuthCacheHit, UpstreamRetryAfterMs}, Error.{PolicyGate, ProviderGate, MatchedPolicies} |
| ➕ 新增 | 2 | Request.UpstreamProtocol, Request.ResolvedApiType |

---

## 2. UsageEvent —— billing projection（83 → 26 字段，砍 57）

> **2026-08-28 追加 1 个字段：`IsStream`（MINOR，可选指针）。**
> billing 消费方：provisional-exposure writer —— 只在 `is_stream === false` 时登记平台暂估敞口
> （非流式超时 504 / 客户端取消 499 导致上游已产 token 但未完整投递）。
> 归类：属 §10.3 的 **settlement** 一类（它直接决定该笔是否进入结算侧的敞口登记），
> 不是"下游可能有用"。
> 为何不能复用 `StreamEndReason` 推断：该字段 rc 级赋值分散在 12 处、`executor.go` 重试时会
> **主动清空**，"出口必非空"依赖 `sse_transport` 出口兜底 + 兜底之前所有早退路径都不带正 output，
> 属每次改动都要重新审计的推断；且任何不经 sse_transport 的流式通道都在该结论之外。
> ⚠️ 消费方语义：**缺失 ≠ false**。缺失=旧 producer 产的事件、流式性未知，必须排除。


定位（§7.1）：billing / metering 投影。§10.3 严格**只应**包含 5 类：token 主字段 / token source / vendor token breakdown / vendor usage metadata / settlement。
文件：`internal/model/events.go:112-325`

| # | 字段 | 处置 | 备注 |
|---|---|---|---|
| 1 | EventType | ✅ | 信封 |
| 2 | Version | ✅ | 信封 |
| 3 | EventID | ✅ | 信封 |
| 4 | RequestID | ✅ | join key |
| 5 | Ts | ✅ | 信封 |
| 6 | KeyID | ✅ | 归属（settlement 上下文）|
| 7 | KeyType | ❌ | 非 §10.3，需要时去 RequestEvent.Base 取 |
| 8 | ParentKeyID | ❌ | 同上 |
| 9 | PolicyIDs | ❌ | 同上 |
| 10 | EndUser | ✅ | end-user-attributed billing |
| 11 | RequesterIP | ❌ | 审计字段 |
| 12 | UserAgent | ❌ | 审计字段 |
| 13 | Metadata | ✅ | 业务标签 |
| 14 | Tags | ✅ | 业务标签 |
| 15 | AppName | ❌ | 审计字段 |
| 16 | SessionID | ❌ | 审计字段 |
| 17 | Labels | ✅ | 业务维度透传 |
| 18 | CallType | ✅ | 计费维度（chat / embed）|
| 19 | InboundProtocol | ❌ | 审计字段 |
| 20 | APIPath | ❌ | 审计字段 |
| 21 | IsStream | ⚠️ **2026-08-28 反转为 ✅（settlement）** | 本次审计（2026-05-24）判它为纯审计字段而砍掉，当时**没有** billing 消费方，该判断在当时成立。2026-08-28 出现了真实的 settlement 消费方：billing 的 provisional-exposure writer 只在 `is_stream === false` 时登记平台暂估敞口（非流式 504 超时 / 499 客户端取消导致上游已产 token 但未完整投递）⇒ 该字段直接决定一笔是否进入结算侧敞口登记，不再是「可能有用」。形态为 `*bool` + `omitempty`（MINOR 兼容），**缺失 ≠ false**（缺失=旧 producer，须排除）。为何不能改用 `StreamEndReason` 推断：其 rc 级赋值分散 12 处、重试时会被主动清空，「出口必非空」依赖 sse_transport 出口兜底与所有早退路径都不带正 output，属每次改动都要重审的推断。 |
| 22 | Model | ✅ | 计费维度 |
| 23 | Provider | ✅ | 计费维度 |
| 24 | UpstreamModel | ✅ | 计费维度 |
| 25 | UpstreamKeyID | ❌ | join convenience，未上线不预留 |
| 26 | UpstreamKeyAlias | ❌ | 同上 |
| 27 | AccountID | ❌ | 同上 |
| 28 | ResolvedApiType | ✅ | 多 binding 计费 |
| 29-45 | RoutingStrategy ... CBSkippedCount（17 字段路由细节）| ❌ | §7.3 不该有，去 Decision 取 |
| 46 | MessageCount | ❌ | request 静态属性 |
| 47 | ModelParameters | ❌ | request 静态属性 |
| 48 | HasToolCalls | ❌ | request 静态属性 |
| 49 | HasVision | ✅ | 影响 vision token 价 |
| 50 | PromptTokens | ✅ | §10.3 核心 |
| 51 | CompletionTokens | ✅ | §10.3 核心 |
| 52 | TotalTokens | ✅ | §10.3 核心 |
| 53 | TokenSource | ✅ | §10.3 核心 |
| 54 | EstimatedTotal | ✅ | §10.3 核心 |
| 55 | TokenExtras | ✅ | §10.3 vendor token breakdown |
| 56 | VendorExtras | ✅ | §10.3 vendor usage metadata |
| 57 | **PolicyBindings** | ❌ | 当前永久 nil，**字段直接删**；恢复 settlement 明细时再加 |
| 58 | QuotaSettlement | ✅ | §10.3 settlement 核心，主源在这 |
| 58a | UsageSemantic | ✅ | 出站协议族（openai_chat 含豆包/智谱/DeepSeek）。只写事件，不落 PG |
| 58b | SettlementReason | ✅ | 解释为何(不)向客户结算。只写事件，不落 PG |
| 59 | Status | ✅ | billing 跳过判断 |
| 60 | StatusCode | ✅ | billing 跳过判断 |
| 61 | FinishReason | ❌ | failure 镜像，去 RequestEvent.Usage 取 |
| 62 | DisconnectStage | ❌ | failure 镜像 |
| 63 | IsIdempotentReplay | ✅ | billing 跳过条件 |
| 64 | ResponseSizeBytes | ❌ | 非 token 计量 |
| 65 | ExitPoint | ❌ | failure 镜像，未上线不预留 |
| 66 | FailStage | ❌ | failure 镜像，去 RequestEvent.Error 取 |
| 67 | FailCode | ❌ | 同上 |
| 68 | FailType | ❌ | 同上 |
| 69 | UpstreamRequestID | ✅ | 对账 join |
| 70 | StartTime | ✅ | 计费时间 |
| 71 | EndTime | ✅ | 计费时间 |
| 72 | TTFBMs | ❌ | 性能埋点，非 billing |
| 73 | AuthCacheHit | ❌ | 非 §10.3 |
| 74 | HasLoggedContent | ❌ | RawBody 标记，非 billing |
| 75-82 | IngressUs ... DispatchUs（8 字段 module trace）| ❌ | §7.3 / 非 billing |
| 83 | Attributes | ✅ | 开放扩展 |

### UsageEvent 目标 schema（2026-05-24 快照 —— **已被后续 MINOR 追加超越，非当前权威**）

⚠️ **当前权威的字段清单是 field-set 门禁**：`internal/observe/event_builders_test.go` 的
`TestUsageEvent_FieldSet_MinimalCore`（每个字段都必须有已文档化的 billing 消费方）。
下面这份是 5 月的快照，此后至少两批 MINOR 追加未回填进来：
① 2026-08-06 的 evidence / reconciliation 一族（`UsageEvidence`、
`ProviderReconciliationRequired`、`UpstreamResponseID`、`ProviderCredentialRef`、
`ProviderAccountRef`、`ProducerBuildSHA`、`ProviderUsageHash`、`StreamEndReason` 等）；
② 2026-08-28 的 `IsStream`。**因此本块的分组与合计都不可作为当前依据**，
读者请以门禁为准；保留它只为记录当时的裁剪决策。

```
信封:     EventType / Version / EventID / RequestID / Ts            (5)
归属:     KeyID / EndUser                                            (2)
业务标签: Labels / Metadata / Tags                                   (3)
计费维度: Model / Provider / UpstreamModel / CallType / HasVision    (5)
          / ResolvedApiType                                          (1)
Token:    PromptTokens / CompletionTokens / TotalTokens              (3)
          TokenSource / EstimatedTotal                               (2)
          TokenExtras / VendorExtras                                 (2)
Settlement: QuotaSettlement                                          (1)
          / UsageSemantic / SettlementReason  ← 2026-10-14 追加      (2)
          / IsStream  ← 2026-08-28 追加                             (1)
Status:   Status / StatusCode                                        (2)
跳过条件: IsIdempotentReplay                                          (1)
对账:     UpstreamRequestID                                          (1)
时间:     StartTime / EndTime                                        (2)
扩展:     Attributes                                                 (1)
                                                            合计:   36
```

修订：实际目标态 35 字段（不是 26），因为信封 + 计费维度等无法再砍。**砍 57 字段后剩 35**，对得上 §10.3。
（2026-08-28：加入 `IsStream` 后该快照的合计为 36。前述后续 MINOR 追加仍未回填，故仍非当前权威。）

### UsageEvent 改动汇总

| 操作 | 数量 |
|---|---|
| ❌ 删除 | 47（2026-08-28：`IsStream` 从删除转为保留） |
| ✅ 保留 | 36 |

---

## 3. OpsEvent —— 平台事件（12 → 11 字段，砍 1）

定位（§8.1）：无 request 主体的平台动作 / 状态变化。
文件：`internal/model/request_events.go:248+`

| # | 字段 | 处置 | 备注 |
|---|---|---|---|
| 1 | Version | ✅ | |
| 2 | EventType | ✅ | |
| 3 | EventID | ✅ | |
| 4 | OccurredAt | ✅ | |
| 5 | Source | ✅ | 触发来源 |
| 6 | Operation | ✅ | 白名单事件类型 |
| 7 | Severity | ✅ | |
| 8 | Message | ✅ | |
| 9 | ProviderID | ✅ | 关联 provider |
| 10 | **RequestID** | ❌ | 按 §8.1 主语原则，平台事件主语不是请求；需要弱关联时挪到 `Attributes.request_id` |
| 11 | Labels | ✅ | |
| 12 | Attributes | ✅ | |

### Operation 白名单扩张（接 platform-scoped ErrorEvent）

新增 Operation 枚举值：

| Operation | 来源 ErrorEvent | 字段映射 |
|---|---|---|
| `upstream_key_auth_degraded` | `runtime/auth_health.go:245` | FailStage → Source; ErrorCode → Operation; Message → Message; Provider → ProviderID; KeyID → Attributes.pool_key_id |
| `upstream_key_recovered` | `runtime/auth_health.go` RecordSuccess | 同上 |
| `kms_decrypt_failed` | `configsync/kms_retry.go:223` | KeyID → Attributes.key_id; 现有 Attributes（ciphertext_len/prefix/attempts）原样保留 |
| `provider_keypool_degraded` | `configsync/kms_retry.go:258` | 现有 Attributes（provider_id/failed_count/total_count/failed_key_ids/failed_aliases）原样保留 |

### OpsEvent 改动汇总

| 操作 | 数量 |
|---|---|
| ❌ 删除 | 1（RequestID 字段）|
| ➕ Operation 白名单扩张 | 4 种新值 |

---

## 4. RawBodyEvent —— 原文采集（29 + 1 字段，0 改动）

定位（§9.1）：原始 request / response 内容流。
文件：`internal/model/raw_body_event.go`

| 处置 | 数量 |
|---|---|
| ✅ 保留 | 30（wire 29 + process-only PendingPayload 1） |
| ❌ 删除 | 0 |

字段全部对齐定位，无需改动。

---

## 5. ErrorEvent —— 失败专属（35 字段，整体退役）

定位（§4.1）：退役。但**当前承载两类信号**，必须分别处理：

### 5.1 A 类：request-scoped（terminal_emit.go 调用）

请求结束时跟 RequestEvent 一起发的 ErrorEvent。**全部 35 字段吸收到 RequestEvent.Error + Decision.Attempts**：

| ErrorEvent 字段 | 吸收到 |
|---|---|
| Version / EventID / RequestID / Ts | RequestEvent 同名 |
| KeyID / Model / RequesterIP / UserAgent / AppName / APIPath | RequestEvent.Base / Request |
| FailStage / ErrorType / ErrorCode / Message / StatusCode | RequestEvent.Error.Stage / Type / Code / Message + Usage.StatusCode |
| UpstreamBody | RequestEvent.Error.UpstreamBody |
| PolicyGate / ProviderGate / MatchedPolicies | RequestEvent.Decision.PolicyGate / ProviderGate / MatchedPolicies |
| UpstreamURL / UpstreamAPIKeyMasked / UpstreamRequestID | RequestEvent.Decision.Attempts[] |
| Provider | RequestEvent.Request.ProviderID |
| **UpstreamProtocol / ResolvedApiType** | **§12.2 新增** RequestEvent.Request.UpstreamProtocol / ResolvedApiType |
| LatencyMs / RetryAfterMs | Attempts[].LatencyMs / Error.UpstreamRetryAfterMs |
| FallbackCount / RerouteCount / PlansExhausted / MatrixSkippedCount / CBSkippedCount | RequestEvent.Decision 同名 |
| Attempts[] | RequestEvent.Decision.Attempts[] |
| Labels / Attributes | RequestEvent.Base.Labels（Attributes 直接消失）|

**动作**：terminal_emit.go 不再发 ErrorEvent；删 schema/builder/topic/Kafka consumer。

### 5.2 B 类：platform-scoped（runtime / configsync 调用）

无 request 主体的运维告警，**全部迁到 OpsEvent**：

| 来源代码 | 字段映射 |
|---|---|
| `runtime/auth_health.go:245` (auth_degraded) | EmitError → EmitOps；按 §3 Operation 白名单表 |
| `runtime/auth_health.go` (recovered) | 同上 |
| `configsync/kms_retry.go:223` (kms_decrypt_failed) | 同上 |
| `configsync/kms_retry.go:258` (provider_keypool_degraded) | 同上 |

**动作**：把这 4 处 `EmitError` 改成 `EmitOps`，并按 OpsEvent.Operation 映射表填字段。

### 5.3 ErrorEvent 整体改动

| 操作 | 数量 |
|---|---|
| 🗑 A 类（request-scoped）退役 | terminal_emit.go 停发 + 删 schema/builder/topic |
| 🔄 B 类（platform-scoped）迁 OpsEvent | 4 处 EmitError → EmitOps |
| ➕ 前置补齐 RequestEvent | Request.UpstreamProtocol / ResolvedApiType |
| 删除全部代码 | `internal/model/events.go:347-417` ErrorEvent 类型；`internal/observe/event_builders.go` BuildErrorEvent；`internal/observe/contracts/error_event.schema.json` |

---

## 6. ProcessEvent —— 多阶段 trace（38 字段，整体退役）

定位（§4.1）：退役。按 §6.4 内容已吸收到 RequestEvent.Decision.Steps[] / Attempts[] + Trace。

**动作**：直接删 schema/builder/topic/policy。所有当前发 ProcessEvent 的调用点（routing.DecisionAuditRCEmitter 等）改成更新 `rc.EventDecisionSteps` 让 BuildRequestEvent 统一投影。

### ProcessEvent 整体改动

| 操作 | 数量 |
|---|---|
| 🗑 全字段退役 | 38 |
| 改造代码 | DecisionAuditRCEmitter 等 ProcessEvent 调用点改写 rc 字段 |
| 删除代码 | `internal/model/events.go:62-107` ProcessEvent 类型；`internal/observe/process_event_builder.go`；`internal/observe/process_event_policy.go`；`internal/observe/contracts/process_event.schema.json` |

---

## 综合矩阵

| Event | 当前字段 | 删除 | 新增 | 目标态 | 状态 |
|---|---|---|---|---|---|
| **RequestEvent**（含子结构）| ~107 | 7 | 2 | ~102 | 改造 |
| **UsageEvent** | 83 | 48 | 0 | 35 | 改造 |
| **OpsEvent** | 12 | 1 | 0 + Operation 白名单扩 4 | 11 | 微调 |
| **RawBodyEvent** | 30 | 0 | 0 | 30 | 不变 |
| **ErrorEvent** | 35 | 35 | 0 | 0 | 退役 |
| **ProcessEvent** | 38 | 38 | 0 | 0 | 退役 |

---

## 一次性改造清单（按依赖顺序）

### Phase 1 —— RequestEvent 补齐（前置）

```diff
internal/model/request_events.go RequestEventRequest:
+ UpstreamProtocol string `json:"upstream_protocol,omitempty"`
+ ResolvedApiType  string `json:"resolved_api_type,omitempty"`
```

`internal/observe/request_event_builder.go` 补对应赋值。

### Phase 2 —— RequestEvent 删 7 字段

```diff
internal/model/request_events.go RequestEventUsage:
- QuotaSettlement
- PolicyBindings
- AuthCacheHit
- UpstreamRetryAfterMs

internal/model/request_events.go RequestEventError:
- PolicyGate
- ProviderGate
- MatchedPolicies
```

`internal/observe/request_event_builder.go` 删对应赋值。
`internal/dispatch/dispatch_test.go:646-689` 改测试断言。

### Phase 3 —— UsageEvent 删 48 字段 + 改 builder

`internal/model/events.go` UsageEvent 砍到 35 字段（清单见 §2）。
`internal/observe/event_builders.go` BuildUsageEvent 删 ~48 行赋值 + 删 buildPolicyBindings 函数。
`internal/observe/contracts/usage_event.schema.json` 同步。

### Phase 4 —— OpsEvent 扩 Operation + 删 RequestID

```diff
internal/model/request_events.go OpsEvent:
- RequestID
```

新增 4 个 Operation 枚举常量（在 `internal/model/exit_reason.go` 或新建 `ops_event_operation.go`）。
`internal/configsync/kms_retry.go` 把 `*model.ErrorEvent` 改成 `*model.OpsEvent`，字段重映射。
`internal/runtime/auth_health.go` 同上。

### Phase 5 —— ErrorEvent / ProcessEvent 退役

删除：
- `internal/model/events.go` ErrorEvent + ProcessEvent 类型定义
- `internal/observe/event_builders.go` BuildErrorEvent
- `internal/observe/process_event_builder.go`
- `internal/observe/process_event_policy.go`
- `internal/observe/contracts/error_event.schema.json` / `process_event.schema.json`
- `internal/observe/emitter.go` `EmitError` / `EmitProcess` 接口方法
- `internal/observe/kafka_emitter.go` `errorTopic` / `processTopic` 配置项
- `config/gateway.yaml` kafka.error_topic / process_topic

调用点改造：
- `internal/observe/terminal_emit.go` 停发 ErrorEvent
- `internal/routing/audit.go`（或类似） DecisionAuditRCEmitter 改写 rc.EventDecisionSteps
- 各 attempt 失败点改写 rc.EventAttempts 让 BuildRequestEvent 投影

### Phase 6 —— 验证

- `make test`（重点 dispatch / observe 包）
- `make lint`
- 启动一次本地网关 + 跑 publisher_gateway_e2e.sh
- 用 admindebug events tab 看 RequestEvent 是否包含失败 attempts 的完整信息

---

## 字段计数自动化

加 `scripts/audit/event_field_count.sh`：

```bash
#!/bin/bash
for struct in RequestEvent RequestEventBase RequestEventRequest \
              RequestEventUsage RequestEventError RequestEventDecision \
              RequestEventAttempt RequestEventDecisionStep \
              UsageEvent ProcessEvent ErrorEvent OpsEvent RawBodyEvent; do
  count=$(awk "/^type $struct struct/,/^}/" internal/model/*.go | grep -cE '`json')
  printf "%-30s %d\n" "$struct" "$count"
done
```

跟 lint 一起跑 CI，schema 变更字段计数变化时由人确认。

---

## 一句话

> **未上线前提下一次性收敛：RequestEvent 删 7 + 加 2，UsageEvent 砍 48 留 35，OpsEvent 删 1 + 扩 Operation 白名单接 platform ErrorEvent，RawBodyEvent 不动，ErrorEvent + ProcessEvent 共 73 字段全删（A 类语义吸收 RequestEvent，B 类调用迁 OpsEvent）**。
