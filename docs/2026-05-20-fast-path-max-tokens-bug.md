# Fast Path 绕过 max_tokens → max_completion_tokens 改写 — 真实 bug

**日期**:2026-05-20
**性质**:Production correctness bug,高置信推断(非 100% 抓包闭环)
**Triage**:P0 — 影响所有走 OpenAI 同协议 fast path + 带 `max_tokens` 字段的请求

---

## 现象

外部 e2e(`test/test_gateway_api.py`)第二次带 `-rs` 重跑时:

- `test_max_tokens`(`test_gateway_api.py:187` / `:196`)失败:请求 `max_tokens=20`,响应 `completion_tokens=128`(应被截到 20)

---

## 根因链

1. 入站解码把 `max_completion_tokens` 归一到 `StandardRequest.MaxTokens`(`internal/ingress/decoder.go:34`)
2. 正常 convert 路径会把 `MaxTokens` 写为 `max_completion_tokens`,并去掉 `max_tokens`(`internal/convert/openai.go:51`)
3. **但 fast path 直接透传原始 body**(`internal/upstream/fast_path.go:63`),只检查协议同不同 / model 是否改名 / 是否声明 `RequiresUpstreamBodyRewrite`
4. fast path eligibility 的 rewrite 条件清单里(`internal/upstream/fast_path.go:79`)**没有把"body 含 max_tokens"列为强制 rewrite 触发点**
5. 现代 OpenAI 系列上游对 `max_tokens` 字段静默忽略,只认 `max_completion_tokens` — 因此截断失效,`completion_tokens=128` 直接对应观察现象

`internal/upstream/fast_path_test.go:92` 现在只覆盖 model rename / metadata / tags,**没有覆盖 max_tokens 这条 fast path 缺口**。

## 不在 bug 范围

- **Anthropic 路径无此问题**:Anthropic capability 把 `max_tokens` 标为支持(`internal/providercaps/anthropic.go:8`),`StandardToAnthropic` 直接把 `MaxTokens` 写到 `max_tokens`(`internal/convert/anthropic.go:91`)— 协议语义就是 `max_tokens`,不存在改写需求
- 该 bug 仅在"入站 OpenAI + 出站 OpenAI 同协议 fast path"组合下出现

---

## 修复方案

### 第一刀(保守拦截)

在 fast path eligibility 加入:

> 当入站是 OpenAI、目标 provider 协议是 OpenAI、且原始 body 包含 `max_tokens` 字段时,**禁止 zero-copy**,强制走 `convert/openai`。

实现位置:`internal/upstream/fast_path.go` 的 eligibility 函数(line 63 附近),`shouldForceConvert` 的 OR 条件里加一个 body byte-scan(`bytes.Contains(body, []byte(`"max_tokens"`))`)即可。注意只在 OpenAI inbound + OpenAI outbound 组合下生效,Anthropic / Gemini 出站不要触发。

### 第二刀(回归测试)

`internal/upstream/fast_path_test.go` 加:

```go
TestFastPath_OpenAIToOpenAI_MaxTokensForcesConvert
  - body 含 "max_tokens": 20
  - 期望 fast path eligible == false,convert 路径出站 body 含 "max_completion_tokens": 20 且不含 "max_tokens"
```

### 更彻底的方案(可选)

让 fast path 判断"是否要 rewrite"时按目标 provider capability 表算,而不是用现在的粗布尔。这能避免下一次 OpenAI 系列再加 sunset 字段时同样的疏漏。但 blast radius 大,先做第一刀 + 测试。

---

## 边界 — 不是这个 bug 的失败

### logprobs / top_logprobs 失败

`test_gateway_api.py:327` / `:338` 断言 `choices[].logprobs` 必须存在。

但 Anthropic capability 明确把 logprobs / top_logprobs 列为 unsupported(`internal/providercaps/anthropic.go:26`)。如果路由把请求落到 Anthropic 体系,网关不返回 logprobs 是合理的。

**结论**:这是测试假设过强,不是网关 bug。修测试:按 provider capability 决定是否断言。

### Skipped 项分布

第二次跑 `-rs` 显示:

- 5 个:Provider unavailable [upstream_unavailable]
- 14 个:Provider unavailable [no_available_provider]
- 6 个:embedding 整个类被 `@pytest.mark.skip`(`test_gateway_api.py:1098`,理由"当前网关 catalog 无 embedding 模型")
- 1 个:X-RateLimit-* headers absent — key 无 RPM 配置(`test_gateway_api.py:1354`)

触发机制:

- 推理类 skip 走 `test_gateway_api.py:104` 的 `skip_if_no_provider()`,只在上游返回 502/503 且错误码 ∈ `{no_available_provider, provider_circuit_open, upstream_unavailable}` 时主动 skip
- embedding 是类级 decorator skip
- rate-limit headers skip 是 success 后断言失败导向 skip

**结论**:skip 大头是环境信号(上游不可用 / 当前 key 未配 / catalog 无 embedding),不是测试坏掉。

### 测试环境波动

第一次跑 `1 failed / 21 passed / 57 skipped`,第二次 `3 failed / 50 passed / 26 skipped`。

→ 这套外部联调测试有明显"环境波动",尤其 provider 可用性。不是纯本地稳定单测,跑出来的 pass 数字别直接当 gateway 健康度看。

---

## 验证计划

1. fast path 改完前先抓一次实际发到上游的 body 做 100% 闭环(`internal/observe` 的 step_log 或直接 wireshark)
2. 改完后跑 `internal/upstream/fast_path_test.go` 新增的回归
3. 用 `test_gateway_api.py:test_max_tokens` 跑一次端到端验证(需要真实 OpenAI-compat 上游)
4. 顺手把 logprobs 测试改 capability-aware(独立 commit)
