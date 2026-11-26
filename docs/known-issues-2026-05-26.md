# Known Issues — Gateway Code Audit 2026-05-26

User 在 2026-05-26 提出 8 个核心问题 + 6 个 P1/P2 跟进 + 6 个 meta-level
观察。本会话已修 12 条,3 条 deferred 需 user 决断。

## 已修(本会话)

| # | 等级 | 标题 | Commit |
|---|---|---|---|
| #44 | 🔴 | least_busy selector key mismatch | `402e53e` |
| #46 | 🟠 | SSE 帧无大小上限,可被打 OOM | `1ce2413` |
| #47 | 🟠 | OpenAI Responses ParseResponse 丢非 message items | `390abab` |
| #48 | 🟠 | cross-provider 重试无幂等保护 | `31682fc` |
| #49 | 🟠 | CB Open 状态不清 results[] | `0254b5a` |
| #50 | 🟠 | disclosure_filter 不覆盖 Anthropic SSE 上游 ID | `7a0f810` |
| #52 | 🟠 P1 | stateful Responses 可 fallback 到 Compatible 绕过合约 | `4900c6b` |
| #53 | 🟠 P1 | Native Responses raw passthrough 不改写 upstream model alias | `85f4464` |
| #54 | 🟠 P2 | 未知 provider capability fail-open | `270381e` |
| #55 | 🟠 P2 | 租户限流先 INCR 再判断,超限请求继续消耗窗口 | `fc1c033` |
| #56 | 🟡 P2 | tools 全局视为支持 streaming_tools | `85116df` |
| #57 | 🟡 P3 | Anthropic convert 多 system message 只保留最后一个 | `55a9536` |

每条均按 reproducer-first 纪律:测试先写、确认 FAIL on pre-fix code、再
应用 fix、re-run pass、commit。

---

## 待 user 决断

### ⏸️ #45 🟠 PlatformLimiter 是 no-op

`internal/auth/platform_limiter.go:62-83` `Check` 直接 `return nil`,真实
50 行逻辑被注释成块注释,但 `cmd/gateway/wire_auth.go:106-109` 仍在装配
它 —— 平台级限流当前**完全失效**。

**user 业务侧决断**:
- 路径 A:**还原代码** + 加单元测试(LRU + Redis fallback + fail-open
  边界)。装配保留,真正生效
- 路径 B:**装配也拿掉**。承认现在不需要平台级限流(已经靠 user-key 的
  tpm/rpm 兜底),避免观测面误导

需要 user 回答:"我们的转售模式 / 多租户场景里,是否需要一个跨租户的
platform-wide 限流闸刀?"

---

### ⏸️ #51 🟡 Medium/Low 杂项,user 提到 ~20 条但只具名 5 条

#### #51-1:限流 2× burst (window 切换边界)
**根因**:`auth/quota_policy_runtime.go:337` 用 fixed-window
`now.Unix() / windowSeconds`。客户端可在 `t=59.999s` 用满 limit (window
N) + `t=60.000s` 用满 (window N+1) → 1ms 内 2× 配额。

**修法**:Sliding window counter(Cloudflare 经典)
- model.PolicyRuntimeKeys 加 `PrevCountKey` 字段
- materializer 用 `now - windowDuration` 算 prev window_id
- Lua 改成:读 curr + prev → 按 `elapsed_in_window/windowMs` 加权 prev
  count → effective + incr > limit 拒绝,否则 INCR curr

**工作量**:150-200 LoC + 测试,半天-1 天。
**严重度**:P2 medium。limit=60/min 场景下最坏多 60 次/分钟 burst。
**为何 deferred**:不是 quick win,影响所有 rate-limit policies,Lua 原
子性 audit。需要 user 排优先级。

---

#### #51-2:selector 探测路径误算容量
**根因**(推测):health probe / least_busy probe 走的请求被一并计入
provider concurrency / rate-limit counter,导致实际容量低于配置 limit。

**定位**:需要 user 补 "哪些探测路径误算" 的具体复现 —— grep
`isProbe` / `IsHealthProbe` / model_prober 的 dispatch 路径。

**工作量**:audit 0.5 day,fix 取决于具体路径。
**为何 deferred**:user 未给具体复现路径。

---

#### #51-3:ShadowSelector 双锁冗余
**根因**(推测):RWLock 外面套 sync.Map 之类的锁层叠,可能在 hot path
上做了双重 atomic。

**定位**:`internal/routing/shadow_selector.go`(或类似文件)。

**工作量**:纯重构 0.5 day。
**为何 deferred**:**无观测到的 bug 表现**。perf 优化类,生产无
backpressure 告警证据 + 引入风险 → memory rule
`feedback_optimize_hot_path_only`:不做。

---

#### #51-4:热路径 3× JSON marshal
**根因**(推测):同一个 `StandardResponse` 被 marshal 3 次(response
writer / event builder / raw body capture)。

**修法**:cache marshalled bytes on rc;writer / event / raw-body 都读
同一份 `rc.MarshalledResponseBytes`。

**工作量**:1 day(rc lifecycle 改动 + 3 个调用方改 + 测试)。
**严重度**:Perf。同一条 response body 5-50KB,marshal 3 次 ~ 15-150μs
CPU/req。1000 req/s → 15-150ms/s CPU 浪费,2-15% 占用。
**为何 deferred**:**memory rule `feedback_optimize_hot_path_only`**:
生产无 p99 告警证据 → 不做。等 prod 看到 latency p99 升高 / CPU 拉满
告警再启动。

---

#### #51-5:并发计数误打(lease release leak)
**根因**(推测):concurrency lease 在某些 abort 路径(panic-recover /
context cancel 半路 / gate-rejected after lease acquired)漏 release →
counter 永久泄漏 → 该 provider 容量不可逆下降。

**定位**:`internal/dispatch/executor.go` 已有 `activeLease` /
`activeProviderCCKey` 用于 panic-recover 释放(line 277-280 注释提到
Bug#2)。需要 grep 其他可能漏的路径:context.Done 半路、handle middleware
panic 之前的 lease acquire。

**修法**:audit 所有 lease acquire 路径 → 确保配对 defer release;
janitor sweep 已有(`lease_janitor.go`)兜底 TTL,但 TTL 慢。

**工作量**:audit 0.5-1 day。
**严重度**:🟠 实际上偏 High(状态机泄漏类,跟 #49 同性质)。但 user
标 P2,可能已有 janitor 兜底所以观感不严重。
**为何 deferred**:user 未明示要做;current code 已有部分 audit
(`activeLease` panic-recover 路径);需要全面 grep 才能列具体漏点。

---

#### #51-余下 ~15 条
User 未具名。等具体清单。

---

### ⏸️ #58 🟡 适配观测不足 + Native→Chat 信息损失

**两件相关**:

1. `transport.go::upstream request build path` 的 `pickedPath/skipReason`
   被注释关掉(本会话 task #40 切 hot-path slog.Debug)。线上遇到 raw
   passthrough / convert path / model rewrite 问题难定位。
   - **修法**:不打每请求 Debug,但作为采样事件 / debug header
     (`X-Gateway-Build-Path`)在请求侧暴露,排障可拿
   - **工作量**:0.5 day

2. Native Responses → Chat 形态时 `state/status/error/reasoning` 表达
   不完整(#47 修了 reasoning + tool_calls + refusal,但 state/status/
   error envelope 仍缺)。不能宣称完整 Responses 兼容,marketing 文案要
   明确写 "Compatible mode is stateless wire shape, not full Responses
   semantic"。
   - **修法**:audit Responses output 字段映射;补 ParseResponse
     output[type=output_error / output_item.status / output_status]
   - **工作量**:1 day

**为何 deferred**:
- (1) 是 hot-path 观测的设计抉择,需要 user 确认要不要 sampled debug
  header(暴露给客户端可能不合规)
- (2) 是产品/marketing 决策类,先要 user 拍 "compat 范围到哪里"

---

## 跨仓 P2(本会话不动)

- **Publisher 控制面 capability schema**:供应商支持的 inbound 协议 /
  params / streaming_tools / reasoning_effort 用控制面下发,gateway 改
  成读 publisher snapshot 而非 hardcoded `providercaps`。
- **Idempotency-key dedup**(#48 配对):`X-Client-Request-ID` + Redis
  dedup window,解决 #48 的 NoRetry 没覆盖到的"upstream 成功但响应丢
  失"剩余 10%。

---

## 优先级建议(若 user 决定继续)

1. **#45 PlatformLimiter 决断** —— user 业务侧 5 分钟可拍板,然后 0.5
   天落地
2. **#51-1 限流 sliding window** —— 真问题,但是大改,建议拆独立 PR
3. **#51-5 lease release audit** —— 0.5-1 day,跟 #49 同性质
4. **#58 观测重启** —— 0.5 day,先做 (1) build_path header
5. **跨仓 capability schema** —— 跟 publisher 团队对齐时间表
