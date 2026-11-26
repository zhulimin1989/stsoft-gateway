# 多 region 网关压测方案 — 维度、聚焦与分层落地

日期: 2026-05-20
状态: 设计稿,待评审

## 0. 与已有文档的关系

本文档**只补"多 region + LLM 真链路"增量**,以下内容已在他处定义,不重复:

- `2026-05-18-multi-region-deployment-design.md` — 多区拓扑、数据共享模型、十二维度矩阵
- `网关首发部署与压测基线方案.md` — 单 region ECS on EC2 部署基线、§4 压测基线场景、§5 容量建模、§6 可观察性缺口
- `性能与退化测试实施方案.md` / `Go性能与退化Harness方案.md` / `CI性能脚本用法.md` — 单元/包级 perf harness 与 CI 集成

本文回答的问题:**在多 region 部署成立的前提下,压测要怎么做才能既测到价值又不烧钱不撞厂商限流。**

---

## 1. 价值假设与验证(前置,不是压测)

压测之前先要回答"多 region 到底带来了什么",否则压测目标无锚点。基于 §0 多区设计文档,价值假设按优先级排:

| 价值假设 | 验证方式 | 是否压测题 |
|---|---|---|
| 合规 / 数据驻留 | trace 一笔跨境请求,审计日志/事件落点 | 否,功能验证 |
| 故障域隔离(单 region 挂不全断) | chaos 杀一个 region,观察客户端 RTO | 部分(故障注入) |
| 亚太→亚太 provider 出口就近(SG 网关核心价值) | 同 prompt 同上游 Key 双 region 对照,**拆分 `ttfb_ms` 中的网关本地耗时 vs 上游 dial 耗时** | 是 |
| 客户端→网关 TLS 握手就近 | 多客户端位置实测,与 Cloudflare Anycast 单 region 方案对照 | 是 |
| 配额池扩容 | **生产数据反证**:目前 PoolKey 跨 region 共享时,这条假设**不成立**,见 [多区设计 §2.2 KeyPool 行] | 否 |

**关键纪律**:不要把"端到端 p99"当成多 region 价值指标 — 那里面 90% 是 LLM 推理时间和厂商端 RTT,与网关本地处理无关。**价值验证必须拆出"网关本地耗时"这一段**(即 `ttfb_ms` 减去上游 dial+wait)。

---

## 2. 压测维度全集

七个正交维度,每轮压测必须先确定每个维度的取值:

| 维度 | 含义 | 取值空间 |
|---|---|---|
| **目的** | 想用这轮压测回答什么 | 容量规划 / SLO 验证 / 找瓶颈 / 故障形态 / 回归基线 |
| **被测组件** | 压力施加在哪一层 | 网关本地处理 / Redis(限流+配额+订阅) / 上游连接池 / 事件出口 / 多 region 同步 |
| **流量形态** | 请求长什么样 | 短/长 prompt、SSE vs 非流、burst vs sustained、单租户集中 vs 多租户分散、tool/vision/embedding |
| **时间尺度** | 看多久 | 秒级 burst / 分钟级(RPM 窗口) / 小时级 soak / 跨日(KMS 续期、配置 reload) |
| **故障注入** | 在压力下叠加什么异常 | 上游 5xx / SSE 中断 / Redis 抖动 / Key 失效 / 配置 reload 风暴 / region 黑洞 |
| **真实度** | 离生产多近 | stub upstream / mock server / 真厂商;单实例 / 集群 / 多 region |
| **成本约束** | 这轮能烧多少钱 | $0(stub) / <$5(mock) / <$50(真链路 SLO 一轮) |

**七维全压一遍既没必要也没钱**,必须按价值聚焦。

---

## 3. 聚焦优先级(按 ROI 排)

### P0 — 网关本地处理基线(stub upstream,占预算 80%)

**测什么**:upstream 完全 stub 化,单实例/单 region 能扛多少 RPS、p99 本地耗时多少。

**为什么 P0**:
- 这是**唯一 100% 可控**的部分,数字可复现可回归
- 容量规划、HPA 阈值、SLO 都依赖这个基线
- 零成本零厂商风险,可跑无数遍
- 暴露 auth chain / convert / providerctl / 事件 buffer 代码热点 — 这些是自己的代码,bug 就在这

**目标数字(待 Phase 1 实测校准,先列假设)**:

| 指标 | 假设目标 | 不达标说明 |
|---|---|---|
| 单实例 p99 网关本地处理 | < 50ms | chain / convert / 流控某层有热点 |
| 单实例 sustained RPS | > 3k | goroutine 调度或 Redis 是瓶颈 |
| Goroutine 稳态 | < 10k | 上游连接池 / SSE 流泄漏 |
| Redis 占用比 | 网关单实例 RPS × 2-3 ops | 限流 Lua 或配额 reserve 调用过多 |
| 内存稳态(1h soak) | 无明显增长 | 事件 buffer / Key cache LRU 泄漏 |

**严禁**:把 LLM 推理时间算到这个数字里。stub 必须返回固定 latency(建议 800ms 模拟典型推理 + 50ms TTFB),否则测的是 LLM 不是网关。

### P1 — Redis 极限与降级行为(占预算 ~10%)

**测什么**:
- 限流 Lua / 配额 reserve / 配置订阅 全打满时 Redis 的 QPS 上限、p99
- Redis 抖动(packet loss / 断连)时网关行为:auth chain 是 fail-open 还是 fail-closed?是否符合 [feedback_control_semantic](memory)
- 单 Redis 实例饱和点是多少 RPS 的网关流量

**为什么 P1**:Redis 是单点依赖,生产事故里相当大比例来自这。压测里它是最容易先饱和的环节,**不专项压它,P0 测出的"网关 5k RPS"很可能是 Redis 限制而非网关本身**。

### P2 — SSE 长连接并发上限(占预算 ~5%)

**测什么**:同时挂多少条 SSE 流,网关还稳。**这不是 RPS 问题,是并发连接 + goroutine + 上游 HTTP client 连接池**的问题。

**为什么单列**:LLM 网关真实负载主要由活跃流构成,不是新请求 RPS。HPA 该按 RPS 扩还是按 active streams 扩,答案就在这里。生产打挂多半是流积压而不是 QPS 过载。

### P3 — 多 region 故障切换 RTO(占预算 ~3%,真链路)

**测什么**:kill 一个 region 后,客户端可观察的失败窗口是多少秒。DNS TTL + 健康检查 + 客户端重试合计。

**为什么靠后**:小流量真链路就能测,**不是压测,是混沌实验**。和"网关能扛多少"是两个独立问题,不要混到同一轮。

### P4 — 真实 LLM 链路 SLO(占预算 ~2%)

**测什么**:小样本打通真厂商,验证 convert/response/计量正确性,以及端到端延迟分布与生产一致。

**为什么最后**:成本最高、风险最大、可复现性最差,只在每次发版前做一轮 SLO gate 检查,**不做常规压测**。

---

## 4. 明确**不**测的反面清单

| 不该测 | 原因 |
|---|---|
| "网关每秒能处理多少 token" | token 由 LLM 决定,不是网关瓶颈,指标无意义 |
| "测各 provider 调通" | 这是集成测试不是压测,不要混 |
| 包含 LLM 推理时间的端到端 p99 | 测的是厂商,不是网关 |
| 真实大流量打真厂商 | 烧钱 + 撞限流 + 干扰生产配额,价值不如 stub |
| "顺手把 control-server 一起压了" | 数据面 vs 控制面是两条独立链路,混测噪声大;且本仓不主动碰 control-server |

---

## 5. 三层分层落地方案

LLM 压测最大的坑是**打真上游 = 烧钱 + 撞厂商限流 + 干扰生产配额**。分层分担:

### Layer 1 — Stub Upstream(覆盖 P0,90% 压测量)

**实现**:`internal/upstream/` 加 stub adapter,按配置返回:
- 固定 latency(可分布化:p50 800ms / p99 3s,模拟真实推理分布)
- 固定 token usage 字段(让计量/事件链路真实跑)
- 可选 SSE 流(按配置 chunk 间隔,典型 30ms/chunk)
- 可选错误注入(按概率返回 429/5xx)

**接入点**:通过 provider 配置选 stub adapter,或 `GATEWAY_STUB_UPSTREAM=1` 环境变量全局切换。生产编译产物默认**不包含** stub 代码(build tag 控制)。

**压测工具**:k6,场景脚本沉淀到 `scripts/perf/`。

**输出**:P0 基线数字。

### Layer 2 — Mock Server(覆盖 P0 增强 + 部分 P1,占 ~5%)

**实现**:本地起独立 mock HTTP server,模拟 OpenAI/Anthropic/Gemini 协议层(请求/响应 JSON 结构、SSE event 格式)。延迟分布**从生产 `UsageEvent.ttfb_ms` 直方图采样**,贴近真实。

**为什么需要这层**:Layer 1 跳过了 convert/response/计量的真实序列化反序列化,Layer 2 验证这一层。

**输出**:协议转换层全链路验证 + 真实延迟分布下的网关稳态。

### Layer 3 — 真实小样本(覆盖 P3+P4,占 <5%)

**专用资源**:
- 独立**测试租户**,与生产物理隔离,事件带 `tag: synthetic` 让下游分析 pipeline 默认 exclude
- 独立**测试厂商账号 + 测试上游 Key**,与生产 KeyPool 物理隔离
- 全部用**最便宜模型**:`gpt-4o-mini` / `claude-haiku-4-5` / `gemini-flash`
- 短 prompt(<200 token in / <100 token out),固定 fixture

**硬约束**:
- 压测脚本订阅本次 run 的 `UsageEvent` 实时累加成本,**超过阈值($20/轮)自动 abort**,写死在代码里不靠人盯
- 用 token bucket **主动 self-throttle 在厂商 RPM/TPM 的 50% 以下**,绝不让压测自己撞厂商限流(否则测的是厂商限流不是网关)
- max_tokens 限制 + 客户端 connection timeout,避免长尾 SSE 挂着烧钱

**输出**:发版前 SLO gate 验证 + 多 region failover RTO 实测。

---

## 6. 多 region 专项场景(P3 真链路)

这些场景**必须**打真链路,但量极少,每场景一次单轮足够:

| 场景 | 操作 | 观察 |
|---|---|---|
| 跨 region 故障切换 | 黑洞 region A 入口 | 客户端首次失败 → 恢复成功的窗口(目标 < 30s) |
| 跨 region 限流隔离 | 打爆 region A 配额 | region B 是否独立服务(注意:若共享 PoolKey 上游账号,**结论会是"不独立"**,这是设计事实而非 bug) |
| DNS / LB 切流 | 调 ALB / Route53 健康检查权重 | 流量曲线下降/上升斜率 |
| 配置同步分裂 | publisher 写入后两个 region 的 Redis 读到不同版本时长 | 与多区设计文档假设的"分钟级最终一致"是否吻合 |

---

## 7. 费用与厂商限流防护清单

| 风险 | 防护 |
|---|---|
| 失控的压测脚本烧钱 | 实时成本累加 + 硬阈值 abort;专用测试账号与生产隔离 |
| 撞厂商账号 RPM 影响生产 | 测试用独立厂商账号,**不和生产共享上游 Key** |
| SSE 长连接成本爆炸 | 限制 max_tokens,客户端侧 connection timeout,避免长尾流 |
| 测试数据污染 UsageEvent / 计量分析 | 测试租户带 `tag: synthetic`,下游 pipeline 默认 exclude |
| 厂商封号风险 | 提前与厂商沟通或用其 sandbox(部分厂商提供);避开高峰时段 |
| Redis 测试数据污染生产 | 测试环境**必须用独立 Redis 实例**,不与生产共享 keyspace |

---

## 8. 实施路线图

按以下顺序推进,每一步完成后产出基线数字归档:

1. **Phase 1 — Stub upstream 落地 + P0 基线**(预估 3-5 天)
   - `internal/upstream/stub_adapter.go` 实现,build tag 隔离
   - `scripts/perf/p0-baseline.js` k6 脚本
   - 产出:单实例 RPS / p99 / goroutine / 内存 4 个数字,作为后续所有压测的锚点

2. **Phase 2 — Redis 专项 + SSE 并发上限**(预估 2-3 天)
   - 在 Phase 1 stub 基础上加 Redis 故障注入(toxiproxy)
   - SSE 长连接专项场景
   - 产出:Redis 饱和点 + SSE 并发上限,反推 HPA 策略

3. **Phase 3 — 真链路 SLO + 多 region 故障实验**(预估 2 天)
   - 测试租户 + 测试上游 Key 配置就绪
   - 成本守护脚本(订阅 UsageEvent + 阈值 abort)
   - 跑 P3+P4 场景,产出 SLO 报告与 RTO 数字

每个 Phase 产出**单独的基线快照**写入 `docs/perf-baselines/`(目录后建),记录:压测日期 / git HEAD / 实例规格 / Redis 规格 / 关键数字 / 异常。

---

## 9. 不在本轮范围

- **生产环境压测** — 永不;压测在测试环境,见 `网关首发部署与压测基线方案.md §2.1`
- **control-server 压测** — 不在 gateway 仓的工作边界内
- **Kafka 事件下游消费链路压测** — 由事件链路 owner 单独规划,本文只保证网关侧 BufferedEmitter 满 buffer 降级行为
- **跨大区(中美/中欧)真链路压测** — Phase 3 暂只覆盖单 region 内 chaos 与双 region failover,跨大洲实测留待 Phase 4(目前无明确客户需求,YAGNI)
- **构建 Prometheus / OTEL 出口** — P0 可观察性缺口,见 `网关首发部署与压测基线方案.md §6.2`,与本压测方案解耦推进

---

## 10. 一句话总结

**先用 stub upstream 把"网关本地处理"做成可重复、零成本的回归基线;Redis 与 SSE 并发是接下来两个最容易先饱和的点;真实 LLM 链路只在发版前 SLO gate 跑一轮,用最便宜模型 + 硬成本上限 + 主动 self-throttle 三重防护。多 region 价值不靠端到端 p99 证明,而靠"网关本地耗时拆分 + failover RTO"两个可验证的硬指标。**
