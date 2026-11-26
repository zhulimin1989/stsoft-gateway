# 网关企业级（美国/新加坡）部署能力差距评估（2026-05-14）

> 围绕"按美国/新加坡部署、企业级 LLM 平台应具备的能力"对当前 gateway 代码做的一次问题真实性审查 + 解决方案分析。
>
> 评级与 top 改进清单做了校准；6 个原始问题逐条审"是否真问题、是 bug 还是 trade-off、有几种解、决策依据"。最后给出"立即可做 vs 需先决策再做"的工作分组。

## 0. 关键定位（2026-05-14 锁定）

> **网关是计费权威数据源**。billing 服务依赖网关发出的 UsageEvent/RequestEvent 做：
> 1. 计费（cost 计算）
> 2. 对账
> 3. 扣费
> 4. 刷新 Key 余额（决定 Key 是否还能继续用）
>
> 因此 **事件不能丢**。
>
> 事件可靠性 + 灾备的完整设计（架构、重试阶梯、告警、降级矩阵）拆到独立文档：
> → **`2026-05-14-gateway-event-reliability-and-dr-design.md`**
>
> 本文档保留差距评估视角，详细方案不再重复。

---

## 1. 总评 + 评级校准

| 维度 | 初评 | 校准后 | 校准理由 |
|------|------|--------|---------|
| 协议兼容与转发 | A- | **A-** | 三协议 + 10 provider + RawRequestAdapter 零拷贝，spec 完整 |
| 运行时策略/路由 | A- | **A-** | Planner / Filter / Selector 分层 + UnifiedPolicyGate + ProviderGate + 多策略 fallback |
| 审计事件建模 | B+ | **A-（修完 ① ⑥ 后）** | 5 类事件、schema 跨仓 lockstep、attempts 链、policy_bindings 全。两个拖累项是已识别 P0；解决后即 A- |
| 安全与密钥治理 | C | **C-** | KMS fail-open + Redis/Kafka 明文 + pre-auth 本地。比 C 更紧 |
| 海外生产基础设施适配 | C | **C** | MSK / ElastiCache TLS-only 上不去 |
| 合规与数据治理 | C | **B-（网关侧）** | 评级须分主体：网关侧只差日志脱敏 hint + retention 标签；DSAR / 删除归档 / 跨境台账主体在 control-server，不该算到网关身上 |

**结论**：网关侧"安全与密钥治理 / 海外基础设施适配"是真短板，其余维度已具备 A- 实力或主体不在网关。

---

## 2. 职责划分（避免误把控制面的责任算到网关身上）

| 能力领域 | 网关该做的部分 | 控制面该做的部分 |
|---------|---------------|----------------|
| 数据生命周期合规 | 事件标签（region / data_class / retention_hint），slog 日志不落 PII | retention 配置、DSAR / 删除流程、跨境台账、归档冷热分离 |
| 租户隔离 | KeyMeta 分租户、ScopeAttrs 透传到事件 | 配额 policy 编译、租户级 Redis namespace 设计 |
| 变更审计 | OpsEvent 产生 + Publisher outbox（已实现）| control-server 控制面 API 审计日志 |
| 供应商费用归因 | `account_id` + `upstream_key_id` 标签产生 | tariff 表 + 成本归集报表 |
| 租户预算控制 | 运行时执行（已实现）| 编译期 policy + 预算管理 |
| 多 AZ / RTO/RPO | 无状态可水平扩展（已是）| LB / Redis / Kafka 多 AZ 部署 |
| WAF / Anti-bot | 本地软限位 + abuseDetector | LB / Cloudflare / AWS WAF 真正硬防 |

---

## 3. 6 个原始问题逐条审

### ① P0：Kafka async 配置失效

**问题是否真实**：✅ 真实，且**比表象更严重**

代码确认：
- `config/gateway.yaml:24` 配 `async: false`
- `cmd/gateway/wire_observe.go:90` 硬编码 `Async: true`
- `wire_observe.go:92-94` 只覆盖 `true→true`，`false` 永远到不了 `KafkaConfig`
- `internal/observe/kafka_emitter.go:84` `Async: cfg.Async` 收到 `true`，writer 永远 fire-and-forget

**深层问题**：即便修对 config 流转，**也不直接等于"对账可靠"**。当前架构：
```
EmitTerminalFacts → BufferedEmitter channel → drain goroutine → KafkaEmitter.WriteMessages
                            异步层 1                                  异步层 2（async=true 时）
```
- BufferedEmitter 已是异步层（channel + drain goroutine）
- Kafka writer 再 async = 双重异步
- `emitter.go:308` drain goroutine 调 `b.inner.EmitUsage(event)`，**错误吞掉**
- 单修 config bug **不解决可靠性**，只解决"配置开关失效"

**解决方案结论**

经多轮讨论，**不走单一持久化层方案，而是分层兜底**：

```
L1 Kafka acks=all + 幂等 producer    ← 99%+ 在此完成（主路径）
L2 PG outbox (shared with publisher)                       ← Kafka 失败时兜底（极少进入）
L3 本地磁盘 WAL                       ← outbox 也挂时的最后防线
L4 返回 5xx 让客户端重试               ← 全挂时
```

**关键决策**：
- outbox 是**兜底**不是**主路径**（99%+ 请求不进 outbox）
- 后端选 PostgreSQL，**与 publisher 共用同一 PG 实例**（不同表前缀隔离）— 一套备份 / 监控 / 运维
- 配套**必须**做：重试阶梯告警 + 死信工具 + runbook + dashboard

详细架构、重试阶梯、告警分级、灾备降级矩阵全部在新文档：
→ **`2026-05-14-gateway-event-reliability-and-dr-design.md`**

---

### ② P0：KMS plaintext fallback

**问题是否真实**：✅ 真实

威胁建模：
- 攻击向量：运维忘配 `KMS_KEY_ID` → 启动成功 → 上游 API key 明文进 `PoolKey.Plaintext`
- 后果：进程被入侵 / 内存被 dump → OpenAI/Anthropic vendor API key 全量泄露 → vendor 账户被刷 = 直接财务损失
- 概率：依赖运维 SOP 严格程度，**人为失误是泄漏事故统计大头**

代码位置：
- `cmd/gateway/wire_infra.go:94-103`：KMS_KEY_ID 空就走 plaintext，只打 info
- `internal/configsync/catalog_loader.go:250-260`：明文分支直接用 `entry.Plaintext`

**解决方案**

| 方案 | 工作量 | 安全性 | 易用性 |
|------|--------|--------|--------|
| **A. `GATEWAY_ENV=production` 时强制 KMS** | 5 行 | 高 | 复用现成 env，开发期 export 即可 |
| **B. 显式开关 `KMS_REQUIRED=true`** | 5 行 | 中（依赖运维设此开关）| 与 A 等价 |
| **C. 默认 deny，开发期 `GATEWAY_ALLOW_PLAINTEXT_KEYS=true` 才行** | 5 行 | 高（secure-by-default）| 开发期一次性 export |

**决策依据**：
- A 复用现成 `GATEWAY_ENV` 概念，认知负担最小
- C secure-by-default，但引入新 env
- **推荐 A** — 现成语义优先

实施代码：
```go
env := getEnvOrDefault("GATEWAY_ENV", "production")
if kmsKeyID == "" && env == "production" {
    log.Fatalf("KMS_KEY_ID required when GATEWAY_ENV=production")
}
```

---

### ③ P1：Readiness 太宽松

**问题是否真实**：✅ 真实，**但需要分层修**

代码读完后发现：「empty config + Pub/Sub seed」是**故意的设计**，目的是让运行时 Redis 抖动不拖瘫已就绪实例。所以**不能一刀切 fail-closed**，问题仅在启动期。

代码位置：
- `cmd/gateway/wire_infra.go:117-122`：Redis 加载失败"空配置启动"
- `internal/ingress/metrics.go:22`：`ReadinessGate.Store(true)` 开局 ready
- `internal/ingress/server.go:660-669`：`/ready` 只看 ReadinessGate，不看 catalog / keypool 是否非空

**解决方案**

| 方案 | 行为 | 缺点 |
|------|------|------|
| **A. 启动初始 ready=false，首次成功加载非空 catalog/keypool 后 ready=true** | 启动期不进 LB；运行期抖动不影响 | 需明确"非空"定义 |
| **B. A + 启动超时（60s 仍未 ready 则 fatal，让 k8s 重调度）** | 防止"卡在 init 状态"假活 | 超时阈值需按部署调 |
| **C. 完全 fail-closed（Redis/config 加载失败直接 fatal）** | 最严格 | 破坏故意的 startup-with-empty-config 设计 |

**决策依据**：

选 **A + B 组合**。先 A 解决"半就绪进 LB"，再 B 防止"永远 init 状态"。

"非空"定义：`len(catalog.Models) > 0 && len(keypool.Keys) > 0`。其中 `keypool` 是底线 — 没有上游 key 收到请求只能 503。

---

### ④ P1：Redis/Kafka TLS/SASL/IAM

**问题是否真实**：✅ 真实，**但分场景**

代码位置：
- `internal/infra/config.go:84-90` RedisConfig：只有 Addr/Password/DB/Cluster
- `internal/infra/redis_impl.go:21-31`：`NewClusterClient`/`NewClient` 无 `TLSConfig`
- `internal/infra/config.go:95-105` KafkaConfig：无 SASL/TLS
- `internal/observe/kafka_emitter.go:81`：`kafka.TCP(...)` 明文 TCP，无 SASL Dialer

| 部署场景 | 是否真有问题 |
|---------|------------|
| VPC 内自建 Redis + Kafka + 内网 | ❌ 不是问题（VPC 流量隔离已是事实安全边界）|
| AWS MSK | ✅ 阻塞（强制 TLS + SASL/SCRAM 或 IAM auth）|
| AWS ElastiCache 加密版 | ✅ 阻塞（强制 TLS）|
| Confluent Cloud / Aiven Kafka | ✅ 阻塞（强制 TLS + SASL）|
| 跨 AZ 流量（合规审计要求）| ✅ 应该做 |

**解决方案**

依目标云服务不同，实现差异大：

| 目标 | 需要的能力 |
|------|---------|
| MSK | `aws-msk-iam-auth-go` 库 + IAM auth + TLS |
| Confluent Cloud | SASL/PLAIN + TLS |
| 自建 Kafka | SASL/SCRAM-SHA-512 + 可选 TLS |
| ElastiCache encrypted | Redis `tls.Config` + 可选 ACL/IAM |

**决策依据**：**先定云目标，再做实现**

- 不要做"通用大而全"的方案 — 没有需求驱动的能力先做就是债务
- 推荐：上线前 1-2 周确定云目标 → 一次做完对应实现 + 测试
- 工作量预估：3-5 天（含测试 + 文档）

---

### ⑤ P1：Pre-auth limiter 本地

**问题是否真实**：⚠️ **trade-off，不是 bug**

代码位置：
- `cmd/gateway/wire_auth.go:43`：`engine.NewLocalTokenBucketLimiter(60000, 5*time.Minute)`
- `wire_auth.go:44`：pre-auth IP limiter 注册到 chain，本地内存

| 维度 | 本地 | 分布式（Redis）|
|------|------|---------------|
| 扫描洪峰防护 | 容量 ×N pods | 全局精确 |
| 热路径 Redis 负载 | 0 | 每个未认证请求 1 次 Redis 调用 |
| 实现复杂度 | 现状 | 中等 |
| 抗 DDoS | ❌ | ❌（都不行，DDoS 要在更前面挡）|

**决策依据**：

防扫描洪峰真正合理的层级是 **WAF / CDN / LB**，不是 application layer：
- DDoS 流量到达 application = 已经晚了，CPU 已经在解 TLS / 解 HTTP 头
- WAF/CDN 在边缘按 IP/UA/指纹挡，application 永远不该看到这部分流量
- 分布式 limiter 也只是"app 层防御"，对真实 DDoS 仍然无效

**推荐组合**：
1. 保留当前本地 limiter（cheap first-line）
2. **必须**前置 WAF/CDN（CloudFront + AWS WAF / Cloudflare）—— 上线**硬要求**
3. 文档化"本地 limiter 是软限位，硬防靠前置"
4. **不做分布式 limiter** — Redis 单点压力换不来对应价值

例外：私有化部署（无云 WAF）才需要分布式 limiter，但那时需要的远不止这一项。

---

### ⑥ P2：Server TLS/mTLS

**问题是否真实**：⚠️ **看部署场景**

代码位置：
- `internal/infra/config.go:113-131` ServerConfig：无 TLS 字段
- `cmd/gateway/wire_server.go:139, :144`：都是 `ListenAndServe`（HTTP）

| 场景 | 是否需要 |
|------|--------|
| 前置 ALB / CloudFront（TLS 在 LB 终结）| ❌ 不需要，当前架构合理 |
| 私有化部署（无云 LB）| ✅ 需要 |
| 专线场景（端到端 TLS 合规）| ✅ 需要 |
| 零信任 / mTLS | service mesh（istio）通常更合适 |

**决策依据**：
- 云原生场景：**不做**，保持当前 LB 层终结假设
- 私有化场景：加 TLS 字段 + `ListenAndServeTLS`，mTLS 用 `tls.Config.ClientAuth`
- 工作量：基础 TLS 中等，mTLS 略大

**建议**：**当前不做，等真有私有化需求时再加**。

---

## 4. 自查 4 个隐蔽盲点 — 重新评估

| 盲点 | 重新评估 | 修正后判断 |
|------|---------|----------|
| 1. 日志/事件 PII 脱敏 | ❌ **部分误判**。事件是**计费/审计原始数据**，不是日志。Billing 需要原始 IP/end_user 做对账。脱敏应该在**消费端**（BI 入仓前的 ETL）做，不是 gateway。gateway 唯一该做的是 slog 日志侧避免落 PII（slog 当前没显式打这些字段，已 OK）| **撤回**，无需 gateway 侧改动 |
| 2. Core dump / 内存明文 key | ✅ 真实但**优先级低**。Go 默认 `GOTRACEBACK=single`，生产 panic 不写 core；k8s pod 也默认无 core。除非显式启用，否则风险低 | **可做可不做**，1 行代码（`prctl(PR_SET_DUMPABLE, 0)`），打包到其他改动一起做 |
| 3. Fallback 风暴防护 | ✅ 真实。`internal/runtime/cooling.go` 是 key 级冷却，不是 provider 级。OpenAI 全挂时所有流量 fallback 到 Azure 会真打爆 | **是真问题**，需要 provider-level circuit breaker（不在 top-5 但同等优先级）|
| 4. 慢上游 = goroutine 占用 | ⚠️ **架构上正确**：Go HTTP server 每请求 1 goroutine，没全局 inflight cap 是事实。但**实际防御点应该在 k8s memory limit + LB connection limit**，不是 application。Application 层加 budget 是过度防御 | **撤回 + 改用 k8s/LB 配置兜底** |

---

## 5. 真问题汇总与决策矩阵

| # | 问题 | 真实性 | 工作量 | 决策依赖 | 建议时机 |
|---|------|--------|--------|---------|---------|
| ① | Kafka async + 三层兜底（L1 Kafka / L2 PG outbox (shared with publisher) / L3 disk WAL）| ✅ | 1-2 周 | 已决策走分层兜底 | **上线必做**（详见可靠性文档）|
| ② | KMS fail-closed | ✅ | 0.5 天 | 无 | **立即** |
| ③ | Readiness 分层 | ✅ | 1-2 天 | 无 | 美国/SG 上线前 |
| ④ | Redis/Kafka TLS/SASL | ✅ | 3-5 天 | **需先定云目标** | 接入 MSK / ElastiCache 前 |
| ⑤ | Pre-auth distributed limiter | ❌ trade-off | — | — | **不做**（靠前置 WAF）|
| ⑥ | Server TLS/mTLS | ⚠️ 看场景 | 中等 | 看部署模式 | 私有化场景时做 |
| 盲点 3 | Provider-level circuit breaker | ✅ | 2-3 天 | 无 | 可独立做 |

---

## 6. 推荐分组实施

### 6.1 立即可做（无决策依赖）

| 项 | 工作量 |
|----|--------|
| ② KMS fail-closed gate | 0.5 天 |
| ① Kafka async config bug 修正 + acks=all + 幂等 producer | 1 天 |
| ③ Readiness 分层 | 1-2 天 |
| 盲点 2 关闭 core dump（可选）| 1 行 |

**合计：约 2-3 天**

### 6.2 上线必做（已决策）

| 项 | 工作量 | 决策已定 |
|----|--------|---------|
| ① 完整事件可靠性 + 灾备链路（L2 PG outbox (shared with publisher) + L3 WAL + 重试阶梯 + 告警 + 死信工具 + Redis snapshot + KMS retry queue）| ~3 周 | 详见可靠性文档 §6.1 |

### 6.3 需先决策再做

| 项 | 待决策问题 |
|----|----------|
| outbox 后端是否复用 publisher 的 PG 实例？ | ✅ **已决策：复用**。不同表前缀（`gw_event_outbox` vs `publisher_outbox`）。低频写入（< 1% 请求），故障域耦合可接受 |
| ④ Redis/Kafka TLS/SASL | 云目标（MSK / Confluent / 自建 / ElastiCache）|
| ⑥ Server TLS/mTLS | 是否私有化部署？ |

### 6.3 不立即做但需文档化

| 项 | 文档化内容 |
|----|---------|
| ⑤ Pre-auth limiter 本地 | 明确"本地软限位，硬防靠前置 WAF"|
| 盲点 1 PII 脱敏 | 明确"脱敏在消费端做，不在 gateway"|
| 盲点 4 慢上游 / inflight cap | 明确"靠 k8s memory limit + LB conn limit 兜底"|

### 6.4 可独立推进

| 项 | 工作量 |
|----|--------|
| 盲点 3 Provider-level circuit breaker | 2-3 天 |

---

## 7. 上线前决策点清单

| # | 决策点 | 当前状态 | 影响 |
|---|--------|---------|------|
| 1 | 网关是计费权威源吗？ | ✅ **已决策：是** | ① 必走三层兜底（详见可靠性文档）|
| 2 | outbox 后端：复用 publisher 的 PG？ | ✅ **已决策：复用**（共 PG 实例，不同表前缀）| — |
| 3 | Kafka 选什么？（MSK / Confluent / 自建）| ⏳ 待决策 | 决定 ④ 实现方案 |
| 4 | Redis 选什么？（自建 / ElastiCache 加密）| ⏳ 待决策 | 决定 ④ 实现方案 |
| 5 | 是否有云 WAF（CloudFront / Cloudflare）？ | ⏳ 待决策 | 决定 ⑤ 是否要分布式 limiter |
| 6 | 是否私有化部署？ | ⏳ 待决策 | 决定 ⑥ Server TLS 是否要做 |

---

---

## 8. 关联文档

事件可靠性 + 灾备的完整设计已经独立成文，包含：
- 三层兜底架构（L1 Kafka / L2 PG outbox (shared with publisher) / L3 本地磁盘 WAL / L4 5xx）
- 重试 + 告警阶梯（attempt 阈值、告警分级、死信工具、runbook）
- KMS 运行期依赖与兜底（snapshot 加密缓存 + retry queue）
- Redis 失联兜底（启动期 snapshot + 运行期失败开放策略）
- 多重故障降级矩阵 + 工作模式（NORMAL / DEGRADED / DISASTER / DOWN）
- 跨 region 灾备（高阶设计）

→ **`2026-05-14-gateway-event-reliability-and-dr-design.md`**
