# Gateway Bounded Token Estimation 改造方案

> 日期：2026-06-10
> 目标分支：`test-aws-cn`
> 目标仓库：`tokenplatform-gateway`
> 方案状态：已实施（2026-06-10）；本文同步记录方案与本次代码改造变动
> 约束：只修改 gateway；不修改 admin / billing / publisher

## 1. 背景与问题

测试环境出现 gateway 单 pod CPU 长时间顶到约 `500m` 的问题。CPU profile 显示热点在 `tiktoken-go` 的 `bytePairMerge`。

触发链路：

1. 请求进入 gateway 并完成 decode。
2. auth chain 执行到 `UnifiedPolicyGate.runRateLimit`。
3. `runRateLimit` 在 Redis 限流前同步调用 `estimateTokens`。
4. `estimateInputTokens` 将 request text 拼接后交给 `tokencount.Shared().CountText`。
5. `CountText` 调用 `tiktoken-go` 的 `enc.Encode`。
6. `enc.Encode` 内部进入 `bytePairMerge`，对超长连续文本存在近似平方复杂度，且不响应 request context cancel。

当前风险：

- 持合法 API key 的调用方只需发送一个大 body，即可让一个 goroutine 长时间 CPU-bound。
- gateway body 上限为 10 MiB，因此攻击成本低。
- 客户端断开后，BPE 编码仍可能继续执行。
- CPU limit 只能把损害限制在容器 CPU 上限内，不能终止卡住的 goroutine。

## 2. 目标

本次改造目标：

- 将 gateway 内所有高风险 `CountText` 调用变成有上界的安全路径。
- auth 准入阶段不再对全文做 BPE。
- response usage fallback 阶段也不再存在无界 BPE 入口。
- 保持外部协议、控制面契约、计费事件 schema 不变。
- 只发布 gateway 镜像，不要求 admin / billing / publisher 配合改造。

非目标：

- 不修改 admin UI。
- 不修改 billing 结算逻辑。
- 不修改 publisher policy schema。
- 不修改 Redis runtime key 结构。
- 不修改 Kafka event schema。
- 不在本次 P0 中重构 JSON decode 为流式解析。

## 3. 现状代码路径

关键文件：

| 位置 | 说明 |
| --- | --- |
| `internal/auth/unified_policy_gate.go` | `runRateLimit` 在限流 evaluator 前调用 `estimateTokens` |
| `internal/auth/token_estimate.go` | `estimateInputTokens` / `concatStdRequestText` 拼接 request text 并调用 tokenizer |
| `internal/tokencount/counter.go` | `CountText` 调用 `enc.Encode`，当前无 context、无输入上限 |
| `internal/response/usage_extractor.go` | provider usage 缺失时，`ApplyTokenizerFallback` 也调用 `CountText` |
| `internal/providerctl/tpm_gate.go` | provider/upstream key TPM 使用 `rc.EstimatedTotal` 做预留 |
| `internal/providerctl/combined_gate.go` | provider budget / TPM gate 使用 `rc.EstimatedTotal` 做预留 |
| `internal/response/tpm_corrector.go` | 响应后按 `actual - estimated` 修正 TPM counter |

重要判断：

- `EstimatedTotal` 不只是分析字段，也会影响 gateway 内的 key TPM、provider/upstream key TPM、provider budget 预留。
- `TPMCorrector` 是事后修正机制，但不是所有失败/断开场景都一定能修正。
- 因此修复不能依赖“响应后一定收敛”，准入估算必须偏保守，不能系统性低估。

## 4. Gateway-only 边界

本方案只修改 `tokenplatform-gateway`。

不修改的系统：

| 系统 | 是否修改 | 原因 |
| --- | --- | --- |
| admin | 否 | 不新增 UI 配置，不改变策略录入方式 |
| billing | 否 | 不改变 usage event schema，不改变真实 usage 结算逻辑 |
| publisher | 否 | 不改变 policy schema，不改变 Redis 下发结构 |
| client SDK / API | 否 | 请求/响应协议不变 |

新增的“安全 API”是 gateway Go 代码内部 API，例如 `internal/tokencount` 包内新增 bounded tokenizer 方法，不是 HTTP API，也不是控制面 API。

## 5. 推荐改造方案

### 5.1 新增 bounded tokenizer 内部 API

在 `internal/tokencount/counter.go` 保留现有 `CountText`，新增安全接口，供高风险路径使用。

建议语义：

```go
CountTextBounded(ctx, model, text, maxBytes, chunkBytes) Result
```

Result 建议包含：

- `Tokens int`
- `BytesTokenized int`
- `BytesTotal int`
- `Capped bool`
- `Fallback bool`
- `Err error`

核心要求：

- 单次交给 BPE 的文本不超过 `chunkBytes`。
- 总 tokenized bytes 不超过 `maxBytes`。
- chunk 间检查 `ctx.Done()`。
- tokenizer 出错、ctx 取消、样本为空时，调用方能降级到 `byte/4`。

建议默认：

- `maxBytes`: 64 KiB 起步，后续用 benchmark 定标。
- `chunkBytes`: 4 KiB 起步，避免单次 `enc.Encode` 输入过大。

### 5.2 Auth 准入估算改为 capped + conservative extrapolation

在 `internal/auth/token_estimate.go` 中，将准入估算从“全文 BPE”改为“有界样本 BPE + 保守外推”。

建议公式：

```text
sampleBytes = min(rawTextBytes, max_estimate_input_bytes)
sampleTokens = BPE(sampleText, chunked)

if rawTextBytes > sampleBytes:
    ratioEstimate = ceil(sampleTokens * rawTextBytes / sampleBytes)
    byteFloor = max(1, rawTextBytes / 4)
    inputTokens = max(ratioEstimate, byteFloor)
else:
    inputTokens = sampleTokens
```

原则：

- 小请求保持原 tokenizer 精度。
- 大请求 BPE CPU 成本固定有界。
- 大请求估算不得低于旧 `byte/4` heuristic，避免 provider TPM/budget 预留被系统性低估。
- 如果 tokenizer 被取消或失败，直接回退 `byte/4`。

### 5.3 UnifiedPolicyGate 透传 context 和配置

在 `internal/auth/unified_policy_gate.go` 中，让 `runRateLimit` 调用新的估算函数。

示意：

```go
estimated := estimateTokens(ctx, rc, g.estimateOptions)
```

`estimateOptions` 从 gateway config 注入。

### 5.4 Response usage fallback 同步加固

`internal/response/usage_extractor.go` 中 `ApplyTokenizerFallback` 当前也调用 `CountText`。

本次应同步改为 bounded tokenizer，避免留下第二个无界 BPE 入口。

建议策略：

- input side：使用与 auth 准入一致的 capped + conservative extrapolation。
- output side：也使用 bounded tokenizer；超出 cap 时可按 token/byte 外推，并保留 `byte/4` floor。
- 若 tokenizer 失败或 ctx 不适用，则回退 `ApplyByteEstimateFallback` 或局部 `byte/4`。

注意：

- 这里影响的是 provider 缺失 usage 时的 gateway fallback 估算。
- 上游返回真实 usage 的路径不受影响。
- 不改变 `TokenSource` 字段 schema；如需更细观测，可仅在内部日志/metric 增加 capped 标记。

### 5.5 Gateway 本地配置项

在 `internal/infra/config.go` 和 `config/gateway.yaml` 中新增 gateway 本地配置项。

建议字段：

```yaml
limits:
  max_body_size: 10485760
  max_estimate_input_bytes: 65536
  estimate_chunk_bytes: 4096
```

说明：

- 字段只属于 gateway yaml / gateway runtime config。
- 不进入 publisher platform config。
- 不要求 admin 暴露。
- 不修改控制面 schema。

默认语义建议：

- `max_estimate_input_bytes <= 0` 使用代码默认值，而不是 unlimited。
- 如需临时放大，可显式配置更大值。
- 不建议提供真正 unlimited 模式，避免误配置重新打开 DoS 面。

### 5.6 可观测性

建议增加低噪声观测：

- capped 路径命中次数。
- tokenizer fallback 次数。
- ctx canceled 次数。
- `raw_input_bytes` / `tokenized_bytes` / `estimate_source`。

避免在 hot path 打大量 info log；优先 metric 或 debug log。

建议 estimate source 枚举：

- `tokenizer_full`
- `tokenizer_bounded_extrapolated`
- `bytes_over_4`
- `tokenizer_fallback_bytes`

## 6. 影响评估

### 6.1 安全影响

正向影响：

- 关闭“合法 API key + 大 body”触发无界 BPE 的低成本 DoS。
- request context 取消后，bounded/chunked tokenizer 可在 chunk 间退出。
- 即使 context 无法及时取消，单次 BPE 输入也被限制在小 chunk 内，CPU 上界可控。

残余风险：

- JSON decode 仍会读取 body 并 unmarshal，仍受 10 MiB body 上限影响。
- 本次主要解决 BPE CPU 爆炸，不解决所有大 body 内存分配问题。

### 6.2 性能影响

普通请求：

- 低于 cap 的请求基本保持原逻辑，性能变化很小。

超大请求：

- 认证链不再随全文长度进入近似平方复杂度。
- CPU 成本由 `max_estimate_input_bytes` 和 `estimate_chunk_bytes` 决定。
- 超大 body 准入耗时应从可能数小时降到可预测范围。

### 6.3 限流与预算影响

影响点：

- key TPM admission 使用 `EstimatedTotal`。
- provider/upstream key TPM admission 使用 `EstimatedTotal`。
- provider budget pending reserve 可能使用 `EstimatedTotal`。
- TPMCorrector 在响应后按实际值修正 TPM counter。

预期影响：

- 超大请求估算从“全文 tokenizer 精确值”变为“样本 tokenizer + 保守外推”。
- 因设置 `byte/4` floor，估算不会低于旧 heuristic。
- 可能对部分超大请求更早触发 429 或 provider budget reject。
- 这是可接受的安全侧偏保守行为。

需要注意：

- 对已经被 provider 接受并返回真实 usage 的请求，TPMCorrector 会继续修正计数。
- 对客户端断开、上游失败、无 usage 的请求，不应假设一定能修正，因此 admission 阶段必须保守。

### 6.4 Billing 影响

不变：

- 上游返回真实 usage 时，billing 仍按真实 usage 处理。
- UsageEvent schema 不变。
- billing consumer 不需要改。

变化：

- 当 provider 缺 usage 且 gateway 走 tokenizer fallback 时，fallback tokenizer 变为 bounded。
- 超大请求的 estimated token 可能与旧全文 BPE 有差异。
- 这是安全性和精度之间的取舍；通过 conservative extrapolation 和 byte floor 降低少计风险。

### 6.5 事件与分析影响

- `EstimatedTotal` 在超大请求上可能变化。
- 这不改变 event schema。
- 分析侧如果使用 `estimated_total_tokens` 做漂移分析，可能看到 capped/extrapolated 后的估算值。
- 如增加 `estimate_source` 到已有内部上下文或日志，应避免改 schema；如确需写入 event，需要另行评审。

### 6.6 跨系统影响

无 admin / billing / publisher 代码影响：

- 不改 DB migration。
- 不改 OpenAPI。
- 不改 Redis policy schema。
- 不改 publisher resync。
- 不改 admin UI。
- 不改 billing worker。

部署只需要 gateway 镜像。

### 6.7 大请求处理补充

本方案中的“拆解”只发生在 gateway 内部 tokenizer 估算函数中：把待估算文本切成小 chunk 后逐段 BPE，避免单次 `enc.Encode` 卡在超长连续文本上。它不是把用户的一次请求拆成多次上游请求，也不会改变 provider 实际收到的请求体。

改造后的大请求处理路径：

| 请求情况 | gateway 行为 | 上游调用 | 计费影响 |
| --- | --- | --- | --- |
| body 超过 `max_body_size`，当前测试环境为 10 MiB | ingress 阶段直接拒绝，返回 payload too large | 不调用 provider | 无真实 usage，通常不计费 |
| body 不超过 10 MiB，但文本很大且估算后超过 key TPM / provider TPM / budget | auth / provider gate 快速返回 429 或 quota reject | 不调用 provider | 无 provider usage，通常不计费 |
| body 不超过 10 MiB，估算后未超限 | 按原始请求继续转发 | provider 收到完整请求 | provider 返回 usage 时按真实 usage 计费 |
| provider 自己判定上下文过长 | gateway 透传或归一化 provider 错误 | provider 已收到请求 | 是否计费取决于 provider 是否返回 usage，以及现有 billing skip 规则 |
| 客户端在 gateway 处理过程中断开 | bounded tokenizer 在 chunk 间检查 ctx，尽快退出 | 视中断发生阶段而定 | 沿用现有 `status` / `disconnect_stage` / `quota_settlement` 规则 |

预期体验变化：

- 极大请求不会再让单个 goroutine 长时间 CPU-bound。
- 之前可能表现为长时间等待、502/504、pod CPU 顶满；改造后会更快返回明确结果。
- 对超大请求更早返回 429 是预期安全取舍，不是兼容性 bug。
- gateway 不会替用户截断 prompt 后继续请求 provider，避免模型语义被静默改变。

### 6.8 计费计算补充

计费优先级保持不变：

1. provider 返回真实 usage 时，billing 以 `prompt_tokens` / `completion_tokens` / `total_tokens` 为准。
2. `estimated_total_tokens` 是 admission-time 估算，主要用于 key TPM、provider TPM、provider budget 预留和事后 TPM 修正，不覆盖 provider 真实 usage。
3. provider 未返回 usage 时，gateway 才进入 fallback；本次会把 fallback tokenizer 也改为 bounded，避免留下第二个无界 BPE 入口。
4. 429、ingress error、quota rollback、zero usage 等场景继续沿用 billing consumer 现有 skip 规则。

典型场景：

| 场景 | UsageEvent token 来源 | billing 计算 |
| --- | --- | --- |
| 成功请求且 provider 返回 usage | `token_source=provider` | 按 provider 真实 input/output/total tokens 扣费 |
| 成功请求但 provider 缺 usage | `estimated_tokenizer` 或 `estimated` | 按 gateway fallback 估算扣费或进入现有 reconcile 规则 |
| 大请求在 auth / provider gate 被 429 | 通常无有效 usage | 不应产生用户 token 扣费 |
| provider 调用失败但返回 provider usage | `token_source=provider` | billing 现有规则允许按 provider usage 扣费 |
| 客户端中途断开且只有估算 usage | `estimated` / `estimated_tokenizer` | 由 `disconnect_stage` 和 `quota_settlement` 决定是否扣费 |

需要特别注意：

- admission 估算会更保守，因此 provider TPM / budget 的瞬时预留可能比旧全文 BPE 更大。
- 响应后拿到真实 usage 时，`TPMCorrector` 会继续按 `actual - estimated` 修正 TPM counter。
- 对于 provider 缺 usage 的超大请求，fallback 估算值可能与旧全文 BPE 不完全一致；这是安全性和精度之间的取舍。
- 不建议把 `estimated_tokenizer` 继续解释为“全文精确 tokenizer”，后续可在内部日志或 metric 中用 `tokenizer_bounded_extrapolated` 表示估算来源，但不改 event schema。

### 6.9 Admin 前端调用体验补充

本次 gateway-only 改造不要求 admin 前端同步修改：

- 新增的安全 API 是 gateway 内部 Go API，不是 HTTP API，也不是 admin 要调用的新接口。
- 不改变 OpenAI-compatible / Anthropic / Gemini 等客户端请求协议。
- 不改变 UsageEvent schema，因此用量明细、余额、账单、导出等 admin 页面无需适配字段。
- 普通请求体验不变，延迟变化可忽略。
- 大 prompt 测试体验会从“长时间 loading 或 502/504”变为“快速成功、快速 429、快速 413，或 provider 返回明确上下文错误”。

可能被 admin 用户感知到的变化：

- 超大请求更容易触发 429，尤其在 TPM / budget 比较紧的 key 上。
- 用量明细中 provider 缺 usage 的超大请求，token 数可能来自 bounded fallback，而不是旧的全文 BPE。
- 如果需要改善用户理解，可在后续独立前端优化中补充错误文案，例如“大请求触发 token rate limit，请缩短上下文或提高 TPM 限额”；这不是本次 P0 必需项。

## 7. 测试计划

### 7.1 单元测试

新增或调整：

- 小输入 `< max_estimate_input_bytes`：估算结果与旧 tokenizer 路径一致。
- 大输入 `> max_estimate_input_bytes`：走 capped + extrapolated。
- 大输入估算值不低于 `rawTextBytes / 4`。
- UTF-8 截断不 panic，不产生非法字符串。
- tools schema 文本参与 raw bytes 和 cap。
- tokenizer 失败或 ctx canceled 时回退 `byte/4`。
- `ApplyTokenizerFallback` 对大 request/response 不再无界调用 `CountText`。

### 7.2 Benchmark

新增 adversarial benchmark：

- 1 MiB / 5 MiB / 10 MiB 单一超长连续 ASCII。
- 1 MiB / 5 MiB / 10 MiB CJK。
- 长 tools JSON。
- 多 message 长上下文。

验收：

- 耗时不随 body size 呈近似平方增长。
- 10 MiB adversarial 输入能在固定上界内完成估算。
- 500m CPU limit 下不会出现长时间单 goroutine 满载。

### 7.3 回归测试

建议执行：

```bash
go test ./internal/tokencount ./internal/auth ./internal/response ./cmd/gateway
go test ./...
```

如有条件，增加 targeted benchmark：

```bash
go test ./internal/auth -bench 'BenchmarkEstimateTokens' -benchmem
go test ./internal/tokencount -bench . -benchmem
```

### 7.4 测试环境验证

在 `test-aws-cn` 环境仅发布 gateway 镜像后验证：

- 普通 chat 请求成功。
- 带 rate_limit policy 的大 body 请求不会卡住 auth chain。
- 大 body 请求不会让 pod CPU 长时间顶到 `500m`。
- 当前正常请求 CPU 回落到低水位。
- HPA 不因单个估算请求持续扩容。

## 8. 上线与回滚

### 8.1 上线建议

1. 在 `test-aws-cn` 分支实现并本地通过测试。
2. 跑 adversarial benchmark，确认默认 cap。
3. 仅构建并发布 gateway 镜像。
4. 测试环境先使用默认 `64KiB`。
5. 根据 benchmark 和线上观测决定是否调整到 `128KiB` 或 `256KiB`。

### 8.2 回滚

回滚方式：

- 回滚 gateway 镜像即可。
- 不需要回滚 admin / billing / publisher。
- 不需要 DB rollback。
- 不需要 Redis schema cleanup。

不建议通过配置设置 unlimited 回滚，因为这会重新打开 DoS 风险。

## 9. 需评审确认的问题

1. 默认 `max_estimate_input_bytes` 是否先采用 `64KiB`，再由 benchmark 定标。
2. 默认 `estimate_chunk_bytes` 是否采用 `4KiB`。
3. response usage fallback 是否本次同步纳入 P0。
4. 是否允许在日志/metric 中增加 estimate source，不改 event schema。
5. 对超大请求估算偏保守、可能更早 429 是否接受。

## 10. 推荐结论

建议按本方案实施 gateway-only 修复：

- P0 必须同时覆盖 auth 准入估算和 response tokenizer fallback。
- P0 不修改 admin / billing / publisher。
- P0 不修改控制面契约和事件 schema。
- 默认使用小 cap 起步，靠 benchmark 决定是否放大。
- 准入估算宁可偏保守，不能系统性低估 provider TPM/budget 预留。

该方案能在最小跨系统影响下关闭当前 DoS 根因，并保留后续按压测数据调优精度/性能的空间。

## 11. 2026-06-10 实施变更记录

实施分支：

- 已在本地 `tokenplatform-gateway` 仓库执行 `git fetch origin test-aws-cn`。
- 本地 `test-aws-cn` 与 `origin/test-aws-cn` 同步结果为 `0 0`，没有额外 merge / rebase。
- 本次只修改 gateway 仓库代码与 gateway 本地配置；未修改 admin / billing / publisher。

代码变更：

| 文件 | 变更 |
| --- | --- |
| `internal/tokencount/counter.go` | 新增 `BoundedOptions`、`Result`、`CountTextBounded`、`ByteEstimate`、`ConservativeEstimate`；BPE 输入按 `chunkBytes` 分块，总 tokenized bytes 受 `maxBytes` 限制，并在 chunk 间检查 `context.Context`。 |
| `internal/auth/token_estimate.go` | auth admission 估算改为 bounded tokenizer + conservative extrapolation；大输入估算不低于 byte/4 floor；ctx canceled 或 tokenizer fallback 时回退 byte/4。 |
| `internal/auth/unified_policy_gate.go` | `UnifiedPolicyGate` 保存估算配置，并在 `runRateLimit` 中把 request context 传给 bounded estimator。 |
| `internal/response/usage_extractor.go` | `ApplyTokenizerFallback` 改为 bounded tokenizer；input / output 两侧都使用保守外推；request tools schema 也纳入 fallback 输入估算。 |
| `internal/response/responder.go`、`internal/dispatch/dispatch.go` | Responder / Dispatcher 增加估算配置透传，使 fast path、passthrough、adapter fallback 都使用同一 bounded 配置。 |
| `internal/infra/config.go` | `limits` 新增 `max_estimate_input_bytes`、`estimate_chunk_bytes`，默认分别为 `65536` 和 `4096`。 |
| `config/gateway.yaml`、`config/gateway.local.yaml`、`config/gateway.mock.yaml`、`config/gateway.wsl.yaml` | 写入 gateway 本地估算配置默认值。 |
| `internal/tokencount/counter_test.go` | 增加 bounded tokenizer 小输入一致性、cap 命中、ctx canceled fallback、CJK cap 不 panic 测试。 |
| `internal/auth/token_estimate_test.go` | 增加大输入保守 floor、ctx canceled 回退测试。 |
| `internal/response/usage_extractor_test.go` | 增加大 request/response fallback bounded + conservative 测试。 |
| `internal/auth/token_estimate_bench_test.go` | 增加 adversarial bounded benchmark，覆盖 1MiB / 10MiB 长 ASCII 与 1MiB CJK。 |

配置默认值：

```yaml
limits:
  max_body_size: 10485760
  max_estimate_input_bytes: 65536
  estimate_chunk_bytes: 4096
```

本地验证：

```bash
go test ./internal/tokencount ./internal/auth ./internal/response ./internal/dispatch ./cmd/gateway
go test ./...
go test ./internal/auth -run '^$' -bench 'BenchmarkEstimateInputTokens_BoundedAdversarial' -benchmem -benchtime=3x
```

验证结果：

- `go test ./internal/tokencount ./internal/auth ./internal/response ./internal/dispatch ./cmd/gateway` 通过。
- `go test ./...` 通过。
- adversarial benchmark 在 `Apple M5 / darwin arm64` 上显示 1MiB 与 10MiB 长 ASCII 输入估算耗时保持同一量级，BPE 成本受 `64KiB / 4KiB` 配置上界约束；当前总耗时仍包含 JSON 内容解析与文本拼接，这部分属于本方案非目标中的 request decode / unmarshal 成本。

本次未做：

- 未修改事件 schema，也未新增 billing consumer 依赖字段。
- 未增加 admin UI 配置项。
- 未修改 publisher platform config / Redis runtime schema。
- 未重构 ingress JSON decode 为流式解析。

## 12. 后续迭代遗留项（2026-06-10）

当前实现先保留为 P0 止血版本：已关闭 gateway 内无界 BPE 的主要 DoS 入口，但以下事项需要在后续迭代中补齐，才能按本文档严格意义完成“准入、provider 预留、fallback billing、观测”的完整闭环。

### 12.1 Provider TPM / budget 预留闭环

现状：

- `rc.EstimatedTotal` 当前由 `UnifiedPolicyGate.runRateLimit` 写入。
- 如果请求没有匹配 user-side `rate_limit` policy，但后续仍进入 provider/upstream key TPM 或 provider budget gate，`providerctl` 仍可能使用默认 `defaultTPMEstimate=500`。
- 这意味着部分没有 key rate_limit 的请求，没有使用 bounded conservative estimate 做 provider-side 预留。

风险：

- 对超大请求，provider/upstream key TPM 与 provider budget admission 可能低估预留。
- 与本文第 3 节、第 6.3 节中“`EstimatedTotal` 影响 provider/upstream key TPM、provider budget 预留；admission 必须偏保守”的目标不完全一致。

建议：

- 在 request decode / auth 后、provider gate 前，确保每个 LLM 请求都至少计算一次 bounded conservative estimate 并写入 `rc.EstimatedTotal`。
- `UnifiedPolicyGate.runRateLimit` 可复用已有值，避免重复估算。
- providerctl 只在确实没有 request context 或非 LLM 请求时才退回 `defaultTPMEstimate`。

验收：

- 没有 matched `rate_limit` policy、但有 provider TPM / budget 的大请求，也使用 bounded conservative `rc.EstimatedTotal`。
- provider budget pending reserve、upstream key TPM、provider TPM 的测试覆盖 `rate_limit` 缺席场景。

### 12.2 Response fallback byte/4 floor 一致性

现状：

- auth admission 在 capped tokenizer 成功后，会确保大输入估算不低于 byte/4 floor。
- response usage fallback 已改为 bounded tokenizer，但 capped 成功时主要使用 `tokencount.ConservativeEstimate(result)`，没有显式再与 `rc.BodySize/4` 或 response bytes/4 做 max。

风险：

- provider 缺 usage 且 gateway 走 fallback billing 时，极端样本分布下 response fallback 的估算保守性可能弱于 auth admission。
- 不改变 provider 返回真实 usage 的路径，只影响 provider 缺 usage 的 fallback 估算。

建议：

- input fallback：capped 时 `max(ConservativeEstimate(sample), rc.BodySize/4, textBytes/4)`。
- output fallback：capped 时 `max(ConservativeEstimate(sample), rc.ResponseSizeBytes/4 或 len(body)/4, textBytes/4)`。
- 保持 `TokenSource` schema 不变，仍使用 `estimated_tokenizer` / `estimated`。

验收：

- provider 缺 usage 的大 request / response fallback 估算值不低于对应 byte/4 floor。
- 增加覆盖“bounded tokenizer 成功但样本 ratio 低”的单元测试。

### 12.3 可观测性闭环

现状：

- `tokencount.Result` 已包含 `Capped`、`Fallback`、`Err`、`BytesTokenized`、`BytesTotal`。
- 这些信息目前只在内部返回，没有低噪声 metric / debug log / estimate source 暴露。

风险：

- 上线后难以回答 capped 命中率、tokenizer fallback 次数、ctx canceled 次数、样本大小是否合适。
- 调整 `max_estimate_input_bytes` 与 `estimate_chunk_bytes` 缺少线上依据。

建议：

- 增加低基数 metric，例如：
  - `gateway_token_estimate_capped_total{stage="auth|response_input|response_output"}`
  - `gateway_token_estimate_fallback_total{stage="auth|response_input|response_output",reason="ctx_canceled|encoder_unavailable|invalid_sample"}`
  - `gateway_token_estimate_tokenized_bytes` / `gateway_token_estimate_total_bytes` histogram。
- 或先增加 debug log，字段包含 `request_id`、`estimate_stage`、`raw_bytes`、`tokenized_bytes`、`capped`、`fallback`。
- 不把这些字段写入 UsageEvent schema；如后续要进 event，需要单独评审。

验收：

- 在测试环境能看到 capped/fallback/canceled 指标或 debug 记录。
- 热路径默认不产生 info 级日志噪声。

### 12.4 JSON decode / concat 成本治理

现状：

- 本次 P0 只限制 BPE 成本，不改变 request body decode / unmarshal / 文本拼接方式。
- adversarial benchmark 中 1MiB 与 10MiB 输入总耗时仍包含 JSON 解析与拼接成本，这部分不属于 BPE 上界。

风险：

- 大 body 虽然不会再触发无界 BPE，但仍可能带来内存分配与 JSON decode 压力。
- `max_body_size=10MiB` 仍是主要外层保护。

建议：

- 后续单独评估流式 JSON decode、只抽样提取 tokenizable text、或在 decode 阶段提前构建 bounded sample。
- 对 tools schema、messages content 的 concat 过程增加上界，避免为了估算构造完整超长字符串。

验收：

- 10MiB adversarial 请求在 decode + estimate 阶段的 CPU / alloc 可预测。
- 不改变客户端协议，也不静默截断转发给 provider 的原始请求。

### 12.5 当前版本上线注意事项

- 当前版本适合作为“关闭无界 BPE DoS 入口”的 P0 修复发布到 `test-aws-cn`。
- 不建议把它标记为“完整闭环最终版”；后续至少应补齐 12.1 与 12.2。
- `test-aws-cn` 验证时需要特别覆盖：
  - 有 key rate_limit 的大请求。
  - 没有 key rate_limit、但有 provider TPM / budget 的大请求。
  - provider 不返回 usage 的大 response fallback。
  - 客户端取消请求时 bounded tokenizer 是否尽快退出。
