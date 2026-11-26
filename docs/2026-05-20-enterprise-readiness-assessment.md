# 企业级 LLM Token 转发平台 — 当前实现状态评估

**日期**:2026-05-20
**对象**:tokenplatform-gateway(数据面)
**基于**:TODO.md(95 任务清单)+ 9 维度横向扫描
**目的**:判定"距离生产 10 万用户"还差什么 / 哪些维度是 Tier C 缺口

---

## 一、整体定位

当前阶段:跨过 v0.1 MVP,跑在 PR-22AN 多 binding 已 ship、第十二/十四阶段大头已收尾的时点。

**一句话定性**:核心数据面"功能完整、可生产打小流量",但"企业级扩展性/治理/合规"还有明显缺口。1000 用户量级可以稳跑,1 万开始抖,10 万必崩(详见 [`2026-05-20-multi-region-load-test-plan.md`](./2026-05-20-multi-region-load-test-plan.md) 与 TODO.md 十六阶段)。

按"企业级 LLM Token 平台"该有的能力清单,大致 **65-70% 完成度**:
- 功能层 ~90%
- 扩展 / 治理层 ~30%

---

## 二、分维度成熟度(9 维)

| # | 维度 | 完成度 | 强项 | 缺口 |
|---|------|-------|------|------|
| 1 | 协议接入 | 95% | OpenAI / Anthropic / Gemini / Responses 全协议入站;Chat / Embeddings / Models / Rerank 全端点;SSE + 非流;Function Call + Vision | OpenAI Responses Native 多 chunk 复用场景不完整;Audio / Image 端点 v0.1 不做 |
| 2 | 鉴权准入 | 85% | API Key HMAC + 4 source 提取 + 滥用检测 + IP allow/block + idempotency + ScopeAttrs 多租户 | 无 OAuth / JWT / mTLS;无 service mesh 接入(零信任侧) |
| 3 | 限流配额 | 80% | RPM / TPM / CC / Budget 四维度 Lua 原子 + provider / key 两阶段 + fail-open 降级 | 本地限流 50 实例穿透 5 倍(`engine/local_concurrency_limiter.go:29-36`);Workspace 维度未独立注册;无显式 retry budget 编排 |
| 4 | 路由策略 | 90% | 多 binding(PR-22AN ship)+ Weighted / LeastBusy / Latency Shadow + CB 三态 + Cooling + Fallback + Session Affinity | latency EWMA 每实例独算,流量分布不均(`routing/latency_tracker.go:30`);Tag Filter 优先级文档缺 |
| 5 | 可观测性 | 80% | UsageEvent / ErrorEvent / ProcessEvent 字段完整 + Prometheus 指标 + slog 自动脱敏 + Kafka / Redis Streams 双 sink + step_log audit | 无 OpenTelemetry Trace 集成;审计日志与运营日志未分离;TraceID 仅 X-Request-ID 没 span 传播 |
| 6 | 配置同步运行时 | 85% | Redis Pub/Sub + 30s 周期 reconcile + KMS 失败重试 + Kill Switch 热开关 + Platform / Security / Catalog 多源 atomic.Value swap | 50 实例同时 swap 集群级 GC 尖刺;无灰度 / 金丝雀机制;周期 reconcile 全量拉,不是 revision-aware 增量 |
| 7 | 上游适配 | 95% | 10 provider(openai / deepseek / kimi / doubao / hunyuan / qwen / azure / anthropic / gemini / zhipu);Fast Path 零拷贝;SSE 转换;DNS cache;HTTP/2;DisableCompression | TLS ClientSessionCache 已加(2026-05-20 T82);bufio 64KB 大帧 stall;无显式 retry 策略 |
| 8 | 数据面安全 | 75% | KMS 加密 + 4+4 截断脱敏 + step_log 敏感字段掩码 + 禁 core dump + IP CIDR 黑白名单 + 上游 URL / 密钥分离 | 无完整审计日志(操作者 / 变更追踪);无 FieldPolicy 完整审查;无 SOC2 / FedRAMP 级合规材料 |
| 9 | 运维韧性 | 60% | `/health` + `/live` + `/ready` 三层探针 + 启动看门狗 60s + 优雅关闭 + Prometheus `/metrics` + pprof + Docker 多阶段 + Kill Switch 三类 | 无 Helm chart / K8s YAML;无 SLO / SLA 文档;无 load test 基线数字;无自动扩缩容指标;HPA 信号未对外 |

---

## 三、TODO.md 进度速览(95 任务)

| 阶段 | 任务范围 | 完成度 | 备注 |
|------|---------|--------|------|
| 0-3 鉴权真值 + Redis + auth chain + observe + 响应头 | T00-T10 | 100% | 第零~三阶段全部 ship |
| 4-7 Auth 头 + 协议 + adapter + embeddings / models | T11-T20 | 100% | 10 provider adapter 全 ship |
| 8 端到端验收脚本 | T21 | 0% | `scripts/acceptance/e2e_full.sh` 未写,无 CI 集成 |
| 9 可测试性下沉(fake clock / snapshot / applier) | T22-T28 | ~70% | T22 / T24 / T26 / T27 部分;T28 文档缺 |
| 10 Provider 路由热视图 + control-server live / audit | T29-T35 | gateway 端 50%(T31 / T32 ship)/ control 端 0% | T29 / T30 latency shadow 骨架未起 |
| 11 Provider 预算预防式(CP 主动 disable) | T36-T40 | gateway 端 100%(T40 三层 retry budget ship)/ control 端 0% | T36-T39 全在 control-server |
| 12 Publisher schema 对齐 | T41-T49 | P0 100%(T41-T45 ship)/ P1 / P2 60% | 跨仓阻塞 api_type → api_types 仍未解 |
| 13 Redis Key 命名规范 | T50-T51 | 0% | 跨三仓 rename 待启动 |
| 14 数据模型对齐 33 项 | T52-T68 | P0 ~80%(T52 / T53 Phase1 / T54 Phase1 / T56 Phase1 / T57 / T58 / T59 / T60 / T61 ship)/ P2 文档 ~50% | 多个 P2 / P3 留 follow-up |
| 14' 测试缺口 backfill | T60-T63 | ~10% | 108 项 audit 已分类,5 个 high-risk 未做 |
| 15 perf 优化 18 项 | T70-T87 | ~5%(T82 TLS session cache ship,2 项 audit 失效降级) | 大部分待启动 |
| 16 百倍扩展瓶颈 22 项 | T90-T111 | ~5%(T90 Redis pool config working tree) | 大部分待启动 |

**已 ship 项总数 ≈ 60-65 / 95**,剩下 30+ 都是企业级关键(扩展性 / 治理 / 容量)。

---

## 四、能力分级:对照"企业级"标准

### Tier A 已达企业级标准 ✅

- 协议接入:多协议入站 + 多 provider 出站 + Fast Path 零拷贝 + SSE — 业内顶配
- 路由策略:多 binding + CB + Cooling + Latency Shadow(observe mode)+ Session Affinity — 设计完整,实现到位
- 配置同步:Pub/Sub + 周期 reconcile + KMS retry — 架构正确,落地完整
- 可观测事件层:UsageEvent / ErrorEvent / ProcessEvent 字段完整,Kafka / Redis Streams 双 sink

### Tier B MVP 可用,企业级有缺口 ⚠️

- 限流 / 配额:本地 RPM / TPM / CC 多实例穿透;Workspace 维度未独立
- 可观测 Trace 层:无 OpenTelemetry;TraceID 没 span context
- 审计:slog step_log 有,但没分离审计日志 vs 运营日志;变更操作无 actor / timestamp 追踪
- 安全合规:KMS 加密齐全,但没 SOC2 / FedRAMP 材料;无 FieldPolicy 完整 review
- 运维:health / pprof / 优雅关闭都有,但没 Helm / K8s YAML / SLO 文档 / load test baseline

### Tier C 完全缺位 ❌

- 水平扩展:Redis 单点是天花板(5000 EVAL/s 单实例),本地限流无 cluster 一致性,无 leader election
- 容量基线:从未跑过 100 / 1k / 1w / 10w 用户的 load test,没有数字,所有"性能预测"都是代码推断
- 多区域 / 多 region:有 [`2026-05-20-multi-region-load-test-plan.md`](./2026-05-20-multi-region-load-test-plan.md) 设计,但未落地
- 灾备 / DR:Redis 主从切换 → 幂等 SET 可能漏 replicate(已识别,无 mitigation)
- 正确性合规:对账模式(settle 失败如何 reconcile)、强一致 quota(目前 best-effort)未规范化

---

## 五、距离"生产 10 万用户"路线图

按必要性排序(对应已写的 TODO.md 十六阶段 + capacity-bottlenecks 文档):

### P0(必做,~6 天)— 扛 1 万用户

- T90 Redis 连接池显式配(改动落地中,working tree)
- T91 EVAL → EVALSHA(减少 Redis CPU + 网络)
- T92 KeyMeta LRU 扩容 + 分层缓存
- T93 / T106 / 旧 T70 Settle 异步化(设计 brief [`2026-05-20-perf-T70-T72-design-brief.md`](./2026-05-20-perf-T70-T72-design-brief.md) 已写)
- T94 Emitter 不同步回压

### P1(应做,~10 天)— 扛 5 万

- T101 RequestContext sync.Pool 复用
- T102 本地限流改 Redis-backed(消除 50 实例穿透)
- T103 全局 in-flight semaphore(SSE fd hardwall)
- T104 上游连接池扩容

### P2(可做,~8.5 天)— 扛 10 万

- T108-T111 Leader election + KMS 解密缓存 + atomic 增量 swap + Bearer header 预拼
- T107 GOMEMLIMIT(生产 runtime,非 test/build)
- T98 GC pressure 降低

### 跨阶段(真正的"企业级合规"补齐)

- K8s / Helm 部署 chart
- load test 基线(100 / 1k / 1w / 10w)
- SLO / SLA 文档
- Trace 集成(OpenTelemetry)
- 审计日志独立(operator 维度 step_log)

---

## 六、本评估的使用约定

- 这是 **2026-05-20 时点的快照**,完成度数字会随 PR 推进过时 — 引用前先看 git log
- 任务编号(T90 / T101 等)对应 `docs/TODO.md` 十五 / 十六阶段
- "完成度" 是按代码 + ship 状态判断,**不依据 load test 实测**(因为还没跑过)
- Tier 分级用于沟通用户量级风险,不是产品发布卡点
