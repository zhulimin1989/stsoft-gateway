# P1-2 决策记录：Auth 链 EVAL pipeline 化 —— 当前阶段延后

> 日期：2026-05-25
> 状态：**Defer，附触发条件**
> 来源：`docs/2026-05-25-long-stream-timeout-strategy.md` 后续的 hot-path 性能 + 一致性审计
> 决策人：本次审计 + 实施会话

---

## 1. 候选改动是什么

把当前 auth 链上**串行**的 3 次 Redis EVAL 合并成 1 次 pipelined 调用：

| 现状 (sequential) | pipelined |
|---|---|
| RPMChecker.limiter.Allow → 1 RTT | 3 EVAL 一起进 1 个 TCP write |
| TPMChecker.limiter.Allow → 1 RTT | 3 个 response 一起 1 个 TCP read |
| PlatformLimiter EVAL → 1 RTT | **总计 1 RTT** |
| **总计 3 RTT** | |

## 2. 量化对照

| 维度 | 数据 |
|---|---|
| **价值** | 1-10 ms p99 节省 |
| **频率** | 仅 RPM+TPM+Platform 三限都配的请求路径(典型生产 ~70% 流量) |
| **工作量** | 4-6 小时设计 + 实现 + 测试重写 |
| **代码变更面** | 3 个包(`engine` + `auth` + chain composition),新增/改 ~300-500 行 |
| **测试影响** | 现有 RPM/TPM/Platform 单测断言"按顺序跑、按顺序短路",pipelined 后并发执行 → 契约重写 |

价值的不确定性主要在 Redis RTT。同区域部署单次 RTT ~0.5-1 ms,3 RTT ≈ 2-3 ms;跨 region / 网络抖动 RTT ~3-5 ms,3 RTT ≈ 9-15 ms。

## 3. 风险清单(按发生概率)

### 3.1 ⚠️ 失败语义变更 —— 最关键

- **现状(sequential 短路)**:RPM deny → TPM 不跑 → Platform 不跑。错误码确定性 = `rate_limit_exceeded:rpm`。
- **pipelined**:3 个 EVAL **同时跑** → RPM 即使 deny,TPM/Platform 也已经 `INCR` 了它们的计数器 → 累计 over-count。
- **影响**:被 throttle 的客户在边缘上下一个时间窗"额外吃 1 次配额"。约 **0.1-1% 请求**受影响。
- **新设计必须明确**:"which deny wins" 的优先级表;over-count 是否需要补偿回滚(更复杂)。

### 3.2 错误消息确定性 → 客户端 SDK 行为契约

客户端 SDK 经常 key on `error.code` 做特定逻辑(RPM 错走重试、Platform 错走告警)。pipelined 必须**明文规定**优先级(例:platform > rpm > tpm),否则同一情景下 SDK 拿到的 code 跟以前不一样 → silent behavioral change。

### 3.3 调试损失

- 现状:出问题看 access log "denied by rpm_checker" 一目了然
- pipelined:log 变成 "batch_deny: [rpm:exceeded, tpm:ok, platform:ok]" —— 能用,但 oncall 第一反应要重新训练

### 3.4 Cluster 跨 slot

**不是**风险。`Pipeline()`(非 transactional)在 Cluster 模式下能 work —— 每条命令路由到自己的节点,网络层批量化、应用层独立结果。验证:go-redis ClusterClient.Pipeline 文档明确支持。

### 3.5 回滚成本

- 真上线后发现 bug,回滚不仅是 commit revert,还要把 auth chain composition 切回 sequential —— 三个 checker 需要单独再 register
- 加 env-driven 双轨(参 BalanceGate 的 `GATEWAY_BALANCE_GATE_CACHE_TTL_MS` 模式)能缓解,但又增加 ~50 行 boilerplate

## 4. 设计草案 (供后续 PR 启动时参考)

### 4.1 接口扩展

跟 P0-1 BalanceGate 缓存 / P1-1 finalize ledger pipeline 同模式 —— **optional 接口 + type assertion 兜底**:

```go
// engine/rate_limiter.go 新增 optional 接口
type BatchAllower interface {
    // BatchAllow runs N rate-limit checks in a single Redis pipeline RTT.
    // Returns N results in the same order as input requests. On Redis-level
    // failure all results carry the same error; on individual EVAL error
    // only that index carries it.
    BatchAllow(ctx context.Context, requests []RateLimitRequest) ([]Result, error)
}

type RateLimitRequest struct {
    CountKey string
    Limit    int
    // Metric identifies the check kind for error-precedence resolution
    // (rpm / tpm / platform_rpm). Pipelined batcher uses it to surface the
    // right error.code when multiple deny.
    Metric string
}
```

生产实现 (`engine/redis_rate_limiter.go`) 用 `redis.Pipeline()`;test stubs **不实现**,自动 fallback。

### 4.2 Auth chain composition

新增 `PrebatchRateLimiter` checker,**注册在 RpmChecker 之前**:

```go
// Pre-batch checker:
//   - 解析当前 rc 的 RPM/TPM/Platform 配置
//   - 如果 limiter 实现了 BatchAllower → 一次 BatchAllow 跑完,结果写 rc.RateLimitResults
//   - 否则 → no-op,fallback 路径由下游 checker 自己跑
//
// 下游 RpmChecker/TpmChecker/PlatformLimiter:
//   - 先查 rc.RateLimitResults[metric],命中 → 直接用结果做 admit/deny
//   - 未命中 → 旧的 limiter.Allow 路径(fallback)
```

### 4.3 错误优先级 (3.2 处理)

明文写死:

```go
// Priority (高 → 低):  platform_rpm > rpm > tpm
// 多 deny 时返回 priority 最高的 error.code,保持 SDK 行为契约不变。
var rateLimitErrorPrecedence = []string{"platform_rpm", "rpm", "tpm"}
```

理由:platform 级别 = 平台保护,优先级最高;RPM = 用户级,绝对刚性;TPM = token 用量,可调头。

### 4.4 Over-count 补偿 (3.1 处理)

**初版不做** —— 现有 sequential 在 TPM deny 时 RPM 已经 incr 过,**接受同样的 over-count 语义**。"deny 也算用一次配额" 业界普遍接受。

如果后续业务侧抱怨 → 加 Lua 脚本做 conditional INCR (如果别的 metric 已经 deny,本 metric 不 INCR)。Lua 跨 slot 问题再处理(可能需要分 group)。

## 5. 当前为什么 defer

逐项对照当前会话已完成的 7 项 (P0-1/P0-2/P1-1/P2-1/P2-2/P3-1/P3-2):

| 已做的 7 项 | P1-2 |
|---|---|
| 修真问题:budget settle 掉钱 / disconnect 无观测 | 优化 ~70% 流量上的 1-3 RTT (典型生产 1-3 ms) |
| 砍 100% 流量上的固定开销:BalanceGate 全请求 1 RTT、Finalize ledger 全请求 1 RTT、AuthHealth 99.9% 流量 3 把锁 | 改语义 + 改契约 + ~500 行测试重写 |
| 收益单点测得清:每项 1-2 ms / 一致性 bug 收口 / observability 补齐 | 收益跟部署形态强相关 (同区 ~2ms vs 跨区 ~10ms),没数据前估不准 |

**当前阶段做的边际收益偏低,且引入语义变更风险偏高**。

## 6. 触发条件:何时该启动 P1-2 PR

满足下列 **至少 2 条** 时,认为 P1-2 该上:

1. ✅ **生产 p99 trace 显示 auth 链占了请求 p99 ≥ 30%**
   - 数据来源:`gw_request_duration_seconds{path="..."}` 减去 `gw_provider_latency_seconds`,粗算 auth+routing 占比。auth 是其中大头。
2. ✅ **Redis 单次 RTT 测得 ≥ 2 ms**
   - 数据来源:`gw_provider_latency_seconds_bucket` 跟内网 Redis baseline 比;或 admindebug `/redis/latency` 端点(若有)。
3. ✅ **下个季度无更高 ROI 的 hot-path 优化空间**
   - 例如:已经把 finalize / balance / auth_health / dispatch lease release 这种 "全请求固定开销" 全砍完
4. ✅ **有 1 周 dedicated 时间**
   - 设计 (1 天) + 实现 (2 天) + 测试重写 (1 天) + 灰度对比 (2 天)

### 不该启动的反向信号

- ❌ p99 主要瓶颈在上游 LLM 自身 (`gw_provider_latency_seconds` 占绝对大头) → 砍 auth 没用
- ❌ 当前正在 ship 其它会改 auth chain 的功能 (例如新增 checker) → 等那个落地再合并
- ❌ Redis 已经过载 (op/s 接近上限) → 优先扩容 Redis,而非把现有 op 合并(合并不降总 op,只降 RTT)

## 7. 期内只做的小事 (低成本占位)

- [ ] (可选, 0.5 天) 加 `gw_auth_chain_duration_seconds` histogram,把 auth 链每段 latency 切出来,方便日后判断 P1-2 是否该启动
- [ ] 把本 doc 链到 `docs/2026-05-25-long-stream-timeout-strategy.md` audit ROI 表的 P1-2 行,标记为 "deferred,见 [decision doc]"

---

## 8. 一句话总结

**P1-2 的价值 < 风险,在当前生产数据缺失的情况下**。等数据告诉你它该做了再做,而不是因为 audit 表格上有它就做。 设计已就绪,触发条件已写明。

---

*文档归档于:`docs/2026-05-25-p1-2-auth-eval-pipeline-deferred.md`*
*作者:2026-05-25 hot-path 审计落地会话*
