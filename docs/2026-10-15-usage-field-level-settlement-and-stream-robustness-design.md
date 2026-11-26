# 计量字段级化 + 流式健壮性优化设计（2026-10-15）

来源：GLM-5.3 断连/0-token 验证报告复盘 + new-api（QuantumNous/new-api）一手源码对比。
生产症状（10-12 基线 / 复测）：流式 300s 硬切后 `unsafe_estimated_usage` 整单归零（含真实 input 98 连坐）；
非流式 180s 超时 504 后 usage 全 0（`quota_settlement_skipped`）。

## 决策记录（已与负责人确认）

| 决策点 | 结论 |
|---|---|
| estimated_local input 结算开关（Billing SystemConfig） | **默认开、全局生效，不做 per-provider 分组**（2026-10-15 负责人拍板：不对智谱单独处理）。显式写 `false` 仅作为本地计量发现系统性偏差时的事故回退总闸 |
| zhipu 超时 | **不单独配 provider 参数**（实施期事实修正：全局 `stream_idle_timeout_ms` 默认实际为 300s，已覆盖 GLM thinking 静默，不改值）；per-provider 覆盖机制保留暂不填值，配孤儿 key 告警 + 首次生效日志防静默失效 |
| 上线批次 | 批次 1 gateway 先行（事件只加字段，Billing 不消费时行为不变）；批次 2 billing 后上。**两批次均已实施完成** |

## ① 结算字段不连坐（字段级合并）

现状断点：`applyStreamedTokenFallback` 已是字段级填充（保留 InputTokens 真值、缺的才估），
但结尾 `TokenSource="estimated"` 拍平成单值 → Billing 侧
`resolveSettlementUsageUncertaintyReason` 见 `estimated` 即整单归零
（`customer_protective_zero:unsafe_estimated_usage`）。连坐发生在"字段级 → 单值"这一步。

Gateway 改动：
- `model.RequestContext` 增加 `InputTokenSource` / `OutputTokenSource`，
  值域：`provider` / `estimated_local` / `estimated`。
  - `provider`：上游给过的真值（Anthropic message_start input/cache、Gemini 累计帧）。
  - `estimated_local`：文本完整在手、本地加权计数（请求原文 prompt、非流整包）。
    语义 = 文本精确、仅分词近似；**不**冒充 tokenizer-accurate。
  - `estimated`：半截文本估算（流式中断的 output）。
  - 单一 `TokenSource` 保留为最差值兼容标签，老消费者行为不变。
- `applyStreamedTokenFallback` / `finalizeOpenAIStreamUsageAuthority`：按上表标注字段级 source。
- 事件 `BuildUsageEvent` 增加 `input_token_source` / `output_token_source`。
- `quotaSettlementMode`（dispatch/finalizer.go，只管 provider 预算预留尾差）：
  stream_mid + estimated 时，input 为 provider/estimated_local 的按 input tokens 结算预留、
  只回滚 output 对应部分。

Billing 改动（codesphere-billing，批次 2，已实施）：
- `token_source==='estimated'` 时改读字段级 source：
  input 可结算（provider，或 estimated_local 且开关未显式关闭）→ 部分结算：计 input、output 计 0，
  basis=`PARTIAL_SETTLED_INPUT`，reason=`partial_settled_estimated_output`，reconciliation 保持 OPEN。
- SystemConfig `billing.gateway.partialSettleEstimatedLocalInput` **默认开、全局生效**；
  显式 `false` 回退整单 protective zero。不做 per-provider 分组。

## ② 非流政策分离

- 非流 200 整包在手但缺 usage：`settlement_reason` 新增枚举 `nonstream_full_body_estimated`，
  input/output 均标 `estimated_local`（整包文本在手，置信度高于流式半截）。
- Billing：该 reason 默认"结 input、免 output"；整单结算留配置位默认关。

## ③ 上游 200 头后提前 flush + keepalive

- `Stream()` 进入时若 `resp.StatusCode` 2xx → 立即写下游 SSE headers + 启动 keepalive，
  不再等首字节。解决 GLM thinking 期（上游已回 200、首 data 未至）下游 ALB/nginx
  60s idle 掐断客户端连接（参照 new-api `startPingKeepAlive`，但 flush 点按
  #7130 教训修正为"上游 200 头校验通过后"，非 Do() 前）。
- TTFB watchdog 语义变化：headers 已提交后无法再回 504 envelope，ttfb/idle 触发
  改走流中截断路径（stopForward → drain → cancel → 终止下游流），与首 token 后
  idle 截断一致。
- 能力损失评估：error-in-200-body 厂商现状即无法改写（首字节即提交），无新增损失。

## ④ 流中 idle 与防静默失效

- 实施期事实修正：全局 `stream_idle_timeout_ms` 默认实际为 **300s**（HardcodedStreamIdleTimeoutMs=300000，
  非 45s），生产 300.05s 硬切即 idle 触发；全局 300s 已覆盖 GLM thinking 静默，**不改值**。
- per-provider 覆盖机制保留、暂不填值。
- 新增：provider catalog（Redis）加载后，yaml override key 与已知 ProviderID 比对，
  不匹配打 Warn（孤儿 key 告警）；每个 provider 的 override 首次生效打 Info。

## ⑤ tokenkit 式分族权重估算器

- `internal/tokencount` 新增模型族分类（openai/claude/gemini/zhipu/unknown）+
  字符特征加权估算（CJK 每字、拉丁词、数字串、符号、URL 分隔符、emoji 等），
  权重表参照 new-api tokenkit 已校准值；zhipu 无公开校准，CJK 权重先取 1.0，
  上线后用对账数据回归校准。
- 替换 `applyStreamedTokenFallback` 与 `ApplyTokenizerFallback` 中的 byte/4。
- `TokenSource=estimated` 语义不变（不假装精确）。

## ⑥ new-api 用量精度 P0（2026-10-19，`token_unsafe_estimated_usage_0`）

对照 QuantumNous/new-api 结算路径，不扩大「估算可计费」面，只修 provider 真值漏采/误判：

| 项 | Gateway | Billing |
|---|---|---|
| OpenAI SSE 倒数第二帧 usage | `recoverOpenAIUsageFromSecondLastFrame`（末帧空/残缺时回放 prev） | — |
| Moonshot/DeepSeek/Zhipu/llama.cpp cache 别名 | `providerusage.ApplyVendorCacheUsageAliases` → `cached_tokens` | 既有 `firstPositiveInt` 列表即可吃到 |
| Gemini `toolUsePromptTokenCount` | `NormalizeGeminiTokenCounts`：prompt+=toolUse，completion+=thoughts | 存量事件 total=prompt+completion+toolUse 时折入 input |
| cache_read+write > prompt | — | clamp（先压 write），**不再** `provider_cache_tokens_exceed_prompt` 保护零 |
| fallback 链 provider | — | `finalAttempt` 取**最后一个** 2xx；`resolveProvider` 优先其 `provider_id` |

原则不变：`estimated` / `estimated_local` 不对客户整单计费（字段级 PARTIAL / protective zero 策略见①②）。

## 验证

- `go build ./...` + `go test ./...`（CI 补 -race，本机 Windows 无 gcc）。
- mockllm 模拟 GLM 慢思考（首 token >60s、中途静默 45~90s）验证 keepalive 不断连、
  idle 不误杀；`.tmp-seed/run_usage_matrix.ps1` 回归。
- billing：`pnpm test`（unsafe_estimated_usage 用例更新 + partial 新用例）。

## 实施状态（2026-10-15）

- **批次 1（gateway）：全部落地**，`go build ./...` + `go test ./...` 43 包全绿。
  字段级 source / 事件字段 / quota 部分结算 / 提前 flush+keepalive / 孤儿 key 告警 /
  分族权重估算器（byte/4 作为 output 侧保守地板保留）均已实施。
  提前 flush 后 TTFB 截断不再合成 504 envelope（上游 2xx 即提交 200+keepalive），
  相关契约测试已迁移。
- **批次 2（billing）：全部落地**，`gateway-request-event-billing.service.spec.ts` 180/180 全绿
  （本机既有的 7 个币种迁移相关失败与本次无关，stash 对照已验证）。
  basis 新增 `PARTIAL_SETTLED_INPUT`；estimated_local 开关默认开。

## 实施状态（2026-10-19，⑥ P0）

- Gateway：`providerusage` Gemini 归一化 + vendor cache 别名；SSE second-last recovery
  已接入 `sse_transport` defer。包测 `providerusage` / `upstream` / `response` / `protocol/chat` 全绿。
- Billing：cache clamp、Gemini toolUse 存量折入、`finalAttempt` 末次 2xx + provider 优先。
  相关 `gateway-request-event-billing.service.spec` 用例全绿。未 commit（待显式指令）。

## 上线后观测

- `stream_idle_timeout` 熔断事件按 provider 分布：zhipu 占比仍高 → 启用 per-provider
  覆盖（120s）；全局都高 → 回到能力档位方案。
- 对账：`estimated_local` input vs 上游账单 prompt 偏差 → 校准 zhipu CJK 权重；
  偏差系统性超标 → 显式关 `billing.gateway.partialSettleEstimatedLocalInput` 回退。
