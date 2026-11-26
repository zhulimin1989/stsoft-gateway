# 网关事件可靠性 + 灾备设计（2026-05-14）

> 关联文档：`2026-05-14-gateway-enterprise-readiness-assessment.md`（差距评估）
>
> 本文聚焦三件事：
> 1. **事件不丢**（Kafka + outbox + 磁盘三层兜底）
> 2. **故障可见**（重试阶梯 + 告警 + 死信 runbook）
> 3. **依赖挂了仍能服务**（Redis / Kafka / KMS / outbox 多重故障下的降级矩阵）

---

## 0. 设计前提

| 前提 | 影响 |
|------|------|
| 网关是计费权威源 | 事件不能丢；丢一条 = 财务损失 |
| billing 据 UsageEvent 做扣费 / 刷新 Key 余额 | 事件延迟会让 Key 在余额耗尽后继续可用 → 双重损失 |
| 部署目标含美国 / 新加坡多区域 | 单 region 故障不能拖瘫全平台 |
| Kafka 走 MSK / Confluent / 类似 HA 方案 | 主路径 Kafka durability 是可信的（待确认）|
| 99%+ 请求 Kafka 正常 | outbox 只兜底少量；不是主路径 |

---

## 1. 事件可靠性总体架构

```
                   ┌─────────────────────────────────────────┐
                   │  EmitTerminalFacts()                    │
                   │  (Request/Usage/Error 三条终结事实)        │
                   └───────────────┬─────────────────────────┘
                                   │
                ┌──────────────────▼──────────────────┐
                │  L1: Kafka 同步 ack (acks=all)      │
                │  超时 200ms                          │
                └──┬───────────────────────────┬──────┘
              成功 │                      失败 / 超时
                   │                           │
              返回 2xx                         ▼
                                ┌──────────────────────────────┐
                                │  L2: PG outbox (shared with publisher)            │
                                │  INSERT 一行（含 payload）     │
                                └──┬────────────────────┬──────┘
                           成功 │                  失败
                                │                       │
                           返回 2xx                     ▼
                                        ┌──────────────────────────┐
                                        │  L3: 本地磁盘 WAL         │
                                        │  (append-only file)     │
                                        └──┬───────────────┬──────┘
                                      成功 │              失败
                                            │                  │
                                       返回 2xx              返回 5xx
                                                            (客户端按 Idempotency-Key 重试)
```

### 1.1 主路径：Kafka acks=all + 幂等 producer

**配置**：
- `enable.idempotence=true`（producer 端）
- `acks=all`
- `min.insync.replicas=2`（broker 端）
- 写超时：200ms（避免拖累 sync POST）

**幂等性**：
- 消息 key = `request_id`（已有），让消费侧按 `request_id` dedup
- 客户端 retry 用 `Idempotency-Key`（已有），同一 request_id 重发 = 消费侧去重

**预期表现**：99%+ 请求在 L1 完成，延迟开销 5-15ms。

### 1.2 兜底层 L2：PG outbox (shared with publisher)

**何时进入**：
- Kafka 写失败（broker 全挂 / 网络抖动 / 超过 200ms 超时）

**表结构**（PostgreSQL 13+，共用 publisher 的 PG 实例）：
```sql
CREATE TABLE gw_event_outbox (
  id              BIGSERIAL PRIMARY KEY,
  request_id      VARCHAR(64) NOT NULL,
  event_type      VARCHAR(32) NOT NULL,            -- request / usage / error
  payload         JSONB NOT NULL,                  -- 已 marshal 的 JSON
  status          VARCHAR(16) NOT NULL DEFAULT 'pending',  -- pending / delivered / dead_letter
  attempt_count   INT NOT NULL DEFAULT 0,
  last_error      TEXT,
  next_attempt_at TIMESTAMPTZ NOT NULL,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  delivered_at    TIMESTAMPTZ
);
CREATE INDEX idx_gw_event_outbox_due     ON gw_event_outbox (status, next_attempt_at);
CREATE INDEX idx_gw_event_outbox_request ON gw_event_outbox (request_id);
```

**为什么 PostgreSQL（与 publisher 共用）**：
- `SELECT ... FOR UPDATE SKIP LOCKED` 在 PostgreSQL 9.5+ 是标准支持
- 与 publisher 用同一种 RDBMS，运维 / 备份 / 监控一套
- 共用同一个 PG 实例（不同 schema 或表前缀隔离：`gw_event_outbox` vs publisher 的 `publisher_outbox`），低频写入下故障域耦合可接受
- pgx ecosystem 在 gateway 和 publisher 之间复用
- 共用 PG 的风险：QPS 共享 + 故障传染。outbox 写入是 < 1% 概率事件，量级 MB / 天，对 publisher 负载几乎无影响

**容量**：
- 99%+ 走 L1 → outbox 容量需求很小
- 即便 Kafka 完全挂 1 小时 + 1k QPS gateway → 360 万行 × ~2KB = 7GB（可容）
- 日常容量：几 MB - 几十 MB 量级

**Retry Worker**：
- 复用 publisher 设计（`ClaimDue` + `FOR UPDATE SKIP LOCKED`）
- 指数退避 + 抖动
- 投递目标：Kafka（同 L1 配置）

### 1.3 最后防线 L3：本地磁盘 WAL

> WAL = Write-Ahead Log。这层在 Kafka 和 PG outbox (shared with publisher) **同时挂**时启用，把事件 append 到本地磁盘文件，等存储恢复后回灌到 outbox，进而 drain 到 Kafka。本质是"双挂保单"——0.01% 进入概率，1-2 天代码量，可选但建议做。

#### 1.3.1 什么时候进入 L3

```
正常路径：
  EmitTerminalFacts → L1 Kafka send → ✓ 返回 2xx

Kafka 挂：
  L1 ✗ → L2 PostgreSQL INSERT → ✓ 返回 2xx

Kafka + PostgreSQL 都挂（极少）：
  L1 ✗ → L2 ✗ → L3 append 本地文件 → ✓ 返回 2xx
                  后台 worker 等 PostgreSQL 恢复 → 回灌 outbox → drain Kafka
```

#### 1.3.2 文件长什么样

**单条事件一行 JSON，append-only**：
```
/var/lib/gateway/wal/events-20260514-1430.log
─────────────────────────────────────────────
{"request_id":"req-abc","event_type":"request","payload":"...","ts":...}
{"request_id":"req-abc","event_type":"usage","payload":"...","ts":...}
{"request_id":"req-def","event_type":"request","payload":"...","ts":...}
```

**目录结构**：
```
/var/lib/gateway/wal/
├── events-20260514-1430.log         ← 当前写入文件（active）
├── events-20260514-1420.log.rolled  ← 已 roll，等 drain
├── events-20260514-1410.log.draining ← 正在回灌
└── events-20260514-1400.log.done    ← 已回灌完，可删
```

#### 1.3.3 框架要包含的组件

| 组件 | 干什么 |
|------|------|
| **Writer** | 序列化事件 → append 当前文件 + fsync（每 N 条或 M ms 触发，平衡耐久性与延迟）|
| **Roller** | 按文件大小（100MB）或时间（10min）切割文件，加 `.rolled` 后缀 |
| **Drainer** | 后台 goroutine：监视 PostgreSQL 健康 → 恢复后扫 `.rolled` → 批量 INSERT 到 outbox → 改后缀 `.done` → 异步清理 |
| **Startup Recovery** | 进程启动时扫描遗留 `.rolled` / `.draining` 文件 → 接着 drain（接 pod 重调度场景）|
| **Capacity Guard** | 文件总大小超阈值（如 1GB）→ 触发 DISASTER 告警，拒绝新写入避免磁盘打满 |
| **Corruption Detector** | 每行末尾加校验，drain 时跳过损坏行（panic 时可能写一半）|

#### 1.3.4 关键工程要点

| 点 | 处理 |
|---|------|
| **fsync 策略** | 太频繁拖延迟（每条 fsync = 几 ms），太松 pod crash 丢事件。推荐：每 16 条或 100ms 二选一触发 |
| **并发写** | gateway 多 goroutine 同时写同一文件需要互斥。**推荐单 writer goroutine + channel 收集**，简单可靠 |
| **PVC 必须** | k8s emptyDir 在 pod 重调度时丢失 → **必须挂 PVC（EBS / EFS / 类似 network volume）** |
| **回灌幂等** | WAL 回灌到 outbox 时按 `(request_id, event_type)` 唯一性约束去重，避免双写 |
| **磁盘满防护** | 必须有 capacity guard。没有就：双重故障期间磁盘写爆 = 整个 pod 死 |

#### 1.3.5 与 L2 outbox 的职责差异

| 维度 | L2 outbox（PostgreSQL）| L3 WAL（本地磁盘）|
|------|---|---|
| 持久化范围 | 跨 pod（数据库共享）| 单 pod（PVC 局部）|
| 进入概率 | 1% | 0.01% |
| 写延迟 | 5-20ms | < 1ms |
| 容量 | TB 级 | 1GB 级（有 cap）|
| 用途 | 兜 Kafka 失败 | 兜 outbox 也失败 |

#### 1.3.6 是否做 L3 — 决策依据

**做的理由**：
- 1-2 天代码量，cheap insurance
- 双重故障时不丢单，billing 信任度更高
- 上线后能告诉客户"gateway 不会丢计费事件"

**不做的理由**：
- 双重故障概率极低，承认"双挂时返回 5xx 让客户端重试"是合理 trade-off
- 客户端按 `Idempotency-Key` 重试，等存储恢复后自然成功
- 少 1-2 天工作量 + 少一层运维复杂度（PVC 配置 / 文件清理 / capacity 监控）

**默认建议**：**做**。但**不阻塞上线** — 即便先不做 L3，"双挂返回 5xx"也是可接受的 fallback 行为。可以放在上线后第二个迭代补。

### 1.4 失败到底：返回 5xx

L1 + L2 + L3 全挂 = 客户端拿 5xx → 按 Idempotency-Key 重试 → 直到任一层恢复。

这是**正确行为**：宁可让客户端重试，不在内存丢单。

---

## 2. 重试 + 告警阶梯

### 2.1 设计原则

| 原则 | 含义 |
|------|------|
| **重试 ≠ 静默** | 任何重试机制都必须配阶梯告警，重试 3 次不是自愈 OK 信号，是"该看一眼"信号 |
| **告警阈值 < 死信阈值** | 给运维介入时间窗口，同时系统继续自愈（瞬时问题可能在中间恢复）|
| **死信 = page** | 进入死信不是日志，是事故，必须立即介入 |

### 2.2 重试与告警阶梯

```
attempt 1   失败 → 1s 后重试        无告警
attempt 2   失败 → 5s 后重试        无告警
attempt 3   失败 → 30s 后重试       ⚠️  WARN 告警（on-call 知情）
attempt 4-8 失败 → 指数退避到 5min   ⚠️  持续 WARN（升级到 ERROR 级）
attempt 9-11 失败 → 30min 间隔重试   🚨 PAGE：开始介入
attempt 12+ 失败                    🛑 进入 dead_letter，强制 PAGE
```

具体 backoff 表：

| Attempt | 下次重试间隔 | 累计耗时 | 告警 |
|---------|------------|---------|------|
| 1 → 2 | 1s | 1s | — |
| 2 → 3 | 5s | 6s | — |
| 3 → 4 | 30s | 36s | WARN |
| 4 → 5 | 1min | ~1.5min | WARN |
| 5 → 6 | 2min | ~3.5min | ERROR |
| 6 → 7 | 5min | ~8.5min | ERROR |
| 7 → 8 | 10min | ~18min | ERROR |
| 8 → 9 | 20min | ~38min | PAGE |
| 9 → 10 | 30min | ~68min | PAGE |
| 10 → 11 | 30min | ~98min | PAGE |
| 11 → 12 | 30min | ~128min | PAGE |
| 12 失败 | — | — | dead_letter + PAGE |

总时间窗约 2 小时给瞬时故障自愈 + 给 on-call 介入。

### 2.3 关键指标

| 指标 | 类型 | 触发动作 |
|------|------|---------|
| `gw_kafka_send_total{result=ok\|fail}` | counter | L1 成功率监控 |
| `gw_kafka_send_seconds` | histogram | L1 延迟（p99 应 < 50ms）|
| `gw_outbox_inserts_total` | counter | 进入 L2 速率（应该很低）|
| `gw_outbox_pending_total` | gauge | 当前 pending 行数 |
| `gw_outbox_oldest_pending_age_seconds` | gauge | 最老 pending 行年龄 |
| `gw_outbox_dead_letter_total` | counter | **delta > 0 立即 page** |
| `gw_outbox_attempt_failed_total{reason}` | counter | 失败原因分桶（kafka_timeout / kafka_disconnect / serialize_err / ...）|
| `gw_disk_wal_writes_total{result}` | counter | 进入 L3 速率（应该极低）|
| `gw_disk_wal_size_bytes` | gauge | L3 文件大小（避免无限堆积）|

### 2.4 告警分级

| 严重性 | 触发条件 | on-call 响应时间 | 行动 |
|-------|---------|---------------|------|
| **P0 PAGE** | dead_letter 出现增长 | 5min | 看死信详情 → 决定 replay / 修上游 / 接受损失 |
| **P0 PAGE** | outbox oldest pending age > 10min | 5min | 检查 Kafka 健康 + outbox worker 状态 |
| **P0 PAGE** | disk WAL 文件出现 / 增长 | 5min | 双重故障！立即介入 |
| **P1 PAGE（工作时间）** | outbox attempt > 8（接近死信）| 30min | 分析失败原因 |
| **P2 WARN** | outbox attempt > 3 | 看趋势 | 单条事件可能有 schema 问题 |
| **P2 WARN** | outbox pending count > 1000 | 看趋势 | 检查是否系统性问题 |
| **P2 WARN** | Kafka L1 成功率 < 99% (5min) | 看趋势 | Kafka 健康降级 |

### 2.5 配套运维能力（必须做，不是 nice-to-have）

| 能力 | 工作量 | 必要性 |
|------|------|------|
| **死信 replay 工具**（CLI / admin API）| 1-2 天 | ❗ 不能让 on-call 手写 SQL |
| **死信详情查看**（按 last_error 聚合）| 0.5 天 | ❗ 必须看到错误原因分布 |
| **L3 WAL 回收工具**（恢复后 WAL → outbox）| 0.5 天 | ❗ 自动化，不能依赖人工 |
| **Runbook**：常见 last_error → 处置动作 | 0.5 天 | ❗ on-call 标准化响应 |
| **Grafana dashboard**：事件链路全景 | 1 天 | ❗ 不可观测 = 不存在 |

**全部加起来 3-4 天，必须包含在第一版 outbox 上线**。否则就是只做了"上下文 + 没做产品"。

---

## 3. KMS 运行期依赖与兜底

### 3.1 KMS 的调用路径（修正之前的错误认知）

| 时机 | 调用点 | 影响 |
|------|--------|------|
| 启动期 | `BuildKeyPool` 解密所有 KeyPool 明文 | KMS 挂 → 起不来（fail-closed，正确）|
| **运行期：新 provider / 新 key** | Pub/Sub `gw:config:update` → ConfigSync reload → `BuildKeyPool` → `DecryptKeyValue` 新条目 | KMS 挂 → 新 key 加不进来（当前 silent skip）|
| **运行期：key rotation** | 同上 | 同上 |

**关键事实**：KMS 是**运行期依赖**，不是仅启动期。运营随时可能新增 provider / 轮换 key，gateway 必须能在线解密新条目。

### 3.2 现有问题

代码位置：`internal/configsync/catalog_loader.go:253-258`

```go
if l.decryptor != nil {
    decrypted, err := infra.DecryptKeyValue(...)
    if err != nil {
        slog.Warn("KMS decrypt failed, skipping key", ...)
        continue   // ← silent skip，control-server 不知情
    }
    plaintext = decrypted
}
```

**问题**：
1. 跳过条目仅打 warn，没有指标 / 告警
2. 跳过的条目永久丢失（下次 reload 还是 skip），除非 KMS 恢复后**手动**重触发 reload
3. 运营写 control-server 成功 → 在 gateway 端"假成功"（实际没生效）

### 3.3 兜底方案

#### 方案 A：内存缓存 + 重试队列

```
对每个 reload 失败的 key：
  - 记录到内存 retry queue (kept by KeyID)
  - 后台 goroutine 定期（每 30s）重试 retry queue 中的条目
  - KMS 恢复后自动重新解密 → 加入 KeyPool
  - 重试 5 次仍失败 → 加入"持久失败"指标 + 告警
```

#### 方案 B：snapshot 持久化

定期 dump 已成功解密的 KeyPool 到本地磁盘加密 snapshot：
- 启动期：Redis 不通 → 读 snapshot
- 已加载 key 即便 KMS 挂也能继续服务

> ⚠️ 注意：snapshot 写盘必须**加密**（用本地 dek 加密 key 内容），不能明文。否则 §6.2 内存中明文 key 的风险扩大到磁盘。

### 3.4 KMS 健康监控指标

| 指标 | 触发动作 |
|------|---------|
| `gw_kms_decrypt_total{result=ok\|fail}` | 失败率 > 10% (5min) → PAGE |
| `gw_kms_skipped_keys_total` | 累计跳过的 key 数 — 反映"运营写了但未生效" |
| `gw_kms_retry_queue_size` | 等待重试的 key 数 — 趋势上涨告警 |

---

## 4. Redis 失联兜底（启动期 + 运行期分别处理）

### 4.1 Redis 在网关里的角色（盘点）

| 用途 | 读/写 | Redis 挂的影响 |
|------|------|--------------|
| KeyMeta 配置 | 读 | 新配置拿不到 |
| KeyPool 配置 | 读 | 新 key 加不进来 |
| ModelCatalog | 读 | 新模型加不进来 |
| RoutePolicy | 读 | 新路由策略不生效 |
| PlatformConfig | 读 | 平台级配置不更新 |
| 限流计数（RPM/TPM/CC）| 读写 | 限流失效 |
| AuthCache | 读写 | 鉴权回 db / 重新计算 |
| 幂等键 cache | 读写 | 重复请求重复执行 |
| Abuse detector counter | 读写 | abuse 检测失效 |
| Pub/Sub 配置通知 | 订阅 | 收不到变更，配置 stale |

### 4.2 启动期兜底：本地 snapshot

**问题**：当前新 pod 启动时 Redis 不通 → 走 "empty config + 等 Pub/Sub seed" → 进入 LB 后真实请求拿空 catalog。

**方案**：本地磁盘 snapshot 兜底

```
启动流程：
  1. 尝试连 Redis → 加载 KeyMeta / KeyPool / Catalog / Routes / Platform
  2. 成功 → 设 ReadinessGate=true，同时**异步**写 snapshot 到 PVC
  3. 失败 → 尝试读 PVC snapshot
     - 有 snapshot → 加载，设 ReadinessGate=true，进 "degraded mode"
     - 无 snapshot → 启动失败（fail-closed），让 k8s 重调度

运行期：
  - 每 5min 自动 snapshot 一次（异步，不阻塞）
  - Pub/Sub 收到 invalidate 事件 → 触发 snapshot 刷新
```

**snapshot 文件**：
- 路径：`/var/lib/gateway/snapshot/`
- 文件：`keymeta.json` / `keypool.json` / `catalog.json` / `routes.json` / `platform.json`
- 加密：keypool snapshot 必须加密（含 KMS 解密后的明文 API key）

**容量**：
- KeyMeta: ~1KB/key × N keys → 假设 10k key 即 10MB
- 其他 catalog / routes / platform：~10MB 量级
- 总和：~50MB 量级，PVC 完全可容

### 4.3 运行期兜底：内存优先 + 失败开放

| 场景 | 当前 | 兜底策略 |
|------|------|---------|
| 读配置 | 走 Redis | ✓ 已有内存缓存，Redis 挂时继续用 |
| 限流计数 | Redis Eval | ❗ Redis 挂 → 失败开放（放行 + 告警），不要 fail-closed 拒绝合法用户 |
| 幂等检查 | Redis Get | ❗ Redis 挂 → 失败开放（首次照常处理），可能少量重复 |
| Auth cache | Redis Get | ✓ 已有 LRU 兜底 |
| Abuse counter | Redis Eval | ❗ Redis 挂 → 失败开放，靠前置 WAF 防扫描 |
| Pub/Sub 订阅 | Redis SUB | ❗ Redis 挂 → 重连机制，配置 stale 期间用内存版本 |

**失败开放 vs 关闭原则**：
- **限流类失败开放**：宁可短暂超限，不能拒绝合法用户（用户体验优先）
- **安全类失败关闭**：不能因 Redis 挂跳过鉴权（鉴权链有 LRU 本地兜底）
- **观测类失败丢弃**：abuse counter 等指标可接受短暂缺失

### 4.4 关键告警

| 告警 | 触发 | 行动 |
|------|------|------|
| `gw_redis_call_failed_total` 速率突变 | 持续 30s | Redis 健康问题，检查 |
| `gw_using_snapshot_mode` gauge = 1 | 启动用 snapshot 而非 Redis | 立即 page，运维介入修 Redis |
| `gw_config_staleness_seconds` | > 600s | 配置已 stale 10min，运营变更可能未生效 |

---

## 5. 多重故障与降级矩阵

### 5.1 工作模式定义

```
NORMAL    全功能正常
DEGRADED  部分功能降级（如配置 stale / 限流失效 / 计费延迟）但 LLM 转发正常
DISASTER  仅保 LLM 转发；丢失计费可见性 / 限流 / abuse 检测
DOWN      无法服务（fail-closed）
```

### 5.2 故障组合 × 工作模式

| Redis | Kafka | KMS | PG outbox (shared with publisher) | 模式 | 影响 |
|-------|-------|-----|------|------|------|
| ✓ | ✓ | ✓ | ✓ | **NORMAL** | 全功能 |
| ✗ 短暂（< 5min）| ✓ | ✓ | ✓ | **DEGRADED** | 配置 stale，限流 / 幂等失效 |
| ✗ 长时（已起）| ✓ | ✓ | ✓ | **DEGRADED** | 同上 + 启动 snapshot fallback |
| ✗ 长时（未起）| ✓ | ✓ | ✓ | **DEGRADED**（有 snapshot）/ **DOWN**（无 snapshot）| 见 §4.2 |
| ✓ | ✗ | ✓ | ✓ | **DEGRADED** | 事件走 L2 outbox，billing 延迟 |
| ✓ | ✗ | ✓ | ✗ | **DISASTER** | 事件走 L3 disk WAL，billing 延迟更久 |
| ✓ | ✓ | ✗ | ✓ | **DEGRADED** | 已有 key 服务，新 key 加不进 |
| ✗ | ✗ | ✓ | ✓ | **DISASTER** | 配置 stale + 限流失效 + 事件走 L2 |
| ✗ | ✗ | ✓ | ✗ | **DISASTER** | 全降级，仅 LLM 转发 + L3 disk |
| ✗ | ✗ | ✗ | ✗ | **DOWN** | 服务终止 |
| 上游 Provider 挂 | — | — | — | 走 fallback chain | 已有 |

### 5.3 灾难模式（DISASTER）的明确语义

进入 DISASTER 模式时网关保证什么、放弃什么：

**保证**：
- LLM 请求转发（最核心功能）
- 上游 fallback chain 仍工作
- 事件最终会落地（L3 WAL → 恢复后 drain 到 Kafka）

**放弃**：
- 限流准确性（接受短期超限）
- 实时计费（事件延迟 5min - 数小时）
- 幂等保护（接受短期重复）
- abuse 检测（靠前置 WAF）

**触发条件**：
- L1 + L2 都不可用 → 自动进入 DISASTER
- 或运维手动通过 admin API 进入（用于演练 / 计划维护）

**指标**：`gw_operation_mode{mode=normal|degraded|disaster|down}` gauge

**告警**：进入 DISASTER → 立即 PAGE，运维介入

### 5.4 跨 region 灾备（高阶设计，不阻塞当前上线）

```
                  ┌──────────────┐
                  │ Global DNS / │
                  │   WAF / CDN  │
                  └──────┬───────┘
                         │
            ┌────────────┼────────────┐
            ▼            ▼            ▼
       ┌─────────┐  ┌─────────┐  ┌─────────┐
       │ US-East │  │ EU-West │  │ AP-East │
       │ Gateway │  │ Gateway │  │ Gateway │
       │ + Redis │  │ + Redis │  │ + Redis │
       │ + Kafka │  │ + Kafka │  │ + Kafka │
       └─────────┘  └─────────┘  └─────────┘
            │            │            │
            └────────────┴────────────┘
                  │ 跨 region 事件汇总
                  ▼
            ┌─────────────┐
            │ control-server (PG 真值)│
            │  + billing  │
            └─────────────┘
```

**核心原则**：
- 每 region 独立 Redis / Kafka / outbox，不共享
- control-server 是全局真值 → publisher 推到每 region 的 Redis（已经是这个架构）
- billing 汇总各 region Kafka topic
- 单 region 完全挂 = DNS / WAF 把流量切到别 region；本 region 数据 → 等 region 恢复 → Kafka 自动 drain

**RTO / RPO**（建议目标）：
- RTO（恢复时间目标）：< 5min（DNS 切流）
- RPO（恢复点目标）：< 1min（依赖事件 outbox + Kafka HA）

**实施前提**：control-server 跨 region fanout 已设计（见 publisher spec §20）。

---

## 6. 故障场景 × 兜底程序（防御性预设）

> §5 的矩阵给的是"哪种故障组合进入哪个模式"的高层视图。本节是**每个具体故障的逐场景兜底程序**——包含触发判定、自动行为、临时方案、备选架构、退出条件，配运维 admin kill switches（见 §7）使用。
>
> 设计原则：**每个外部依赖都要有 timeout、有降级路径、有人工介入开关、有退出条件**。

### 6.1 Kafka 完全挂了

**触发判定**：连续 5s 内 send 失败率 > 90% / 连接全失联

| 层 | 行为 |
|---|------|
| **自动兜底** | L1 200ms 超时 → 落 L2 PG outbox (shared with publisher) → 返回 2xx；retry worker 持续重试 |
| **临时方案** | admin API 切 Kafka broker 地址（备 cluster）/ 开"全量降级到 L2"开关跳过 L1 省 200ms 超时 |
| **备选架构** | 双 Kafka 集群（active-passive）/ MSK + 备 Confluent / 同 region 多 broker AZ |
| **退出条件** | Kafka 恢复 → retry worker 自动 drain outbox → pending 归零 |

**影响**：
- 用户：无感（仍 2xx）
- sync POST 延迟：+200ms（切到 L2 前）
- 计费：延迟（积压期内事件还没到 billing）
- **Key 余额刷新延迟 → 可能短期超扣**
- billing 余额对账时间窗变大

---

### 6.2 Kafka 消息积压（broker 慢但能写）

**两种含义**：
- (a) cluster 内部积压（消费侧跟不上）— **不是 gateway 问题**，但需暴露 producer 端 p99 指标方便上下游联动
- (b) producer 端写入慢（broker 响应慢）

| 层 | 行为 |
|---|------|
| **自动兜底** | (b): send 超过 200ms → 视为失败 → 落 L2；retry worker 用更短间隔（30s）重试，能成功就成功 |
| **临时方案** | 调短 send timeout（如 100ms）加快切 L2；增加 producer 并发；加 broker 容量 |
| **备选架构** | 自适应 timeout（按 p99 动态调整）/ 多 broker partition rebalance |
| **退出条件** | Kafka 延迟回落 → 主路径自然恢复 |

**影响**：
- 用户：sync POST 延迟可能临时 +200ms
- 计费：少量延迟

---

### 6.3 PG outbox (shared with publisher) 挂了

**触发判定**：INSERT 失败 / 连接拿不到 / 主从切换中

| 层 | 行为 |
|---|------|
| **自动兜底** | L2 写失败 → 落 L3 本地磁盘 WAL（PVC append-only file）→ 返回 2xx |
| **临时方案** | 主从切换（standby promote）/ 切到备 PG 实例 / 临时关闭 retry worker 让积压暂存 |
| **备选架构** | PostgreSQL streaming replication + PgBouncer / Patroni 自动 failover / Aurora PostgreSQL / RDS for PostgreSQL（AWS 托管自动 failover）|
| **退出条件** | PostgreSQL 恢复 → WAL drain 工具回灌到 outbox → outbox retry worker drain 到 Kafka |

**影响**：
- 用户：无感
- 链路变长：Kafka → outbox → disk → 回 outbox → 回 Kafka
- 这是**双重故障**（前提是 Kafka 也挂或慢才会到 L2，然后 L2 又挂）— 必须 PAGE

**关键告警**：
- L3 WAL 文件出现 / 文件增长 → 立即 PAGE（双重故障信号）

---

### 6.4 PostgreSQL 慢（查询或写入）

写入慢与"挂"同处理路径：超时 → 切 L3。

查询慢只影响 retry worker：

| 层 | 行为 |
|---|------|
| **自动兜底** | 写：超时切 L3；读（ClaimDue）：超时 → retry worker drain 速率下降 → 积压指标上涨 → 告警 |
| **临时方案** | 加 PostgreSQL 实例 / 给 `(status, next_attempt_at)` 索引加 hint / 临时关闭 retry worker / 临时减少 retry 并发避免压垮 DB |
| **备选架构** | 读写分离（retry worker 走从库）/ outbox 分表分库 / 自适应 retry 并发（按 DB latency 动态调）|
| **退出条件** | DB 调优 / 扩容后自然恢复 |

**影响**：
- 用户：无感
- 积压清理变慢 → 计费延迟从分钟级延长到小时级

---

### 6.5 Redis 抖动（短暂断连 <30s）

**触发判定**：Redis 错误数 < 阈值 + < 30s 内自愈，通常是网络抖动 / primary failover

| 层 | 行为 |
|---|------|
| **自动兜底** | go-redis 客户端自动重连；业务层 fail-open（限流放行 / 幂等跳过）；用内存最新 config 继续服务 |
| **临时方案** | 无需介入（30s 内自愈）|
| **备选架构** | Redis Sentinel 自动 failover / Redis Cluster 多节点 |
| **退出条件** | Redis 恢复 → 客户端自动重连 → 业务恢复 |

**影响**：
- 用户：抖动期间可能短暂超限（fail-open 放行）
- 限流 / 幂等准确性：~30s 窗口降级
- 计费：无影响

---

### 6.6 Redis 延迟增大（性能问题，仍响应）

**触发判定**：Redis 调用 p99 > 50ms 但还在响应

| 层 | 行为 |
|---|------|
| **自动兜底** | 业务层调用都带 deadline（context timeout 100-200ms）→ 超时视为不可用 → fail-open |
| **临时方案** | Redis 扩容 / 削减非关键 Redis 流量（如 abuse counter 临时关）/ key 分片重新平衡 |
| **备选架构** | Redis Cluster 多分片 / 关键 vs 非关键 key 分库 / 本地缓存 TTL 拉长降 Redis QPS |
| **退出条件** | Redis 性能恢复 |

**影响**：
- gateway 主路径延迟小幅增加（前提：所有 Redis 调用必须有 deadline，需审计）
- 限流/幂等若超时 fail-open → 准确性下降

---

### 6.7 Redis 完全不可用（长时间挂 > 1min）

**触发判定**：连续失败 > 1min 或服务不可达

#### 已运行 pod 的行为

| 项 | 行为 |
|---|------|
| 配置（KeyMeta / KeyPool / Catalog / Routes / Platform）| **内存缓存继续服务**（已有部分实现）|
| 限流 RPM/TPM/CC | **fail-open**（放行）|
| 幂等键 | **fail-open**（首次照常处理，接受短期重复）|
| AuthCache | LRU 兜底（已有）|
| Abuse detector | fail-open，靠前置 WAF 兜底 |
| Pub/Sub | 重连机制开启；期间用内存版配置 |

#### 新启动 pod 的行为

| 项 | 行为 |
|---|------|
| 启动 | 走 §4.2 本地磁盘 snapshot 兜底 |
| 有 snapshot | 加载 → ready=true → 进 LB（DEGRADED 模式）|
| 无 snapshot | fail-closed → 不进 LB（不能用空数据服务）|

#### 临时方案

- **Redis 备 cluster 切换**：admin API 切 Redis 端点
- **从 publisher 紧急推**：control-server 强制重推一次全量到备 Redis
- **强制只读模式**：admin API 关掉所有需要写 Redis 的功能（限流 / 幂等），减少业务侧错误

#### 备选架构

- Redis Sentinel + 多副本（推荐第一步）
- Redis 双 cluster active-passive（成本高但稳）
- 关键 vs 非关键配置分本地化（KeyPool "必须实时"留 Redis，其他能落本地的不打 Redis）

#### 影响

- 用户：能继续用，但**新增 Key / 新 provider 不生效**（直到 Redis 恢复）
- 限流 / 幂等 / abuse：全部失效（DEGRADED 模式）
- 计费：**不影响**（Kafka 走 L1，与 Redis 独立故障域）
- 进入 **DEGRADED 模式** + PAGE

#### 退出条件

- Redis 恢复 + Pub/Sub 重订阅 + 等下次 reload 拉新数据
- DEGRADED → NORMAL 状态切换告警

---

### 6.8 通用设计原则（贯穿所有故障场景）

| 原则 | 具体含义 |
|------|--------|
| **每个外部依赖都要 timeout** | 没有 timeout = 故障可以拖死整个 gateway |
| **每个 fail 都要分类决策** | fail-open（限流类）/ fail-closed（安全类）/ fail-route（事件类走下一层）|
| **关键开关运行时可调** | admin API 暴露 kill switch，不要重启才能改 |
| **故障必须可见** | 每个降级路径配指标 + 告警；"降级了但没人知道" = 没做兜底 |
| **退出条件可观测** | 恢复时要有指标显式翻 flag，不要"悄悄恢复"，让 SRE 知道已回到 NORMAL |
| **降级路径要测试** | 每个 fallback 路径必须有 chaos test 验证（季度演练）|

---

## 7. Admin API kill switches（运行时降级开关）

> 没有这些开关 = 故障时只能改代码 + 重启，时间窗口太长。必须把"运营介入手段"做成 API。

### 7.1 必做的 kill switches

```
# Kafka / 事件链路
POST /admin/v1/kafka/bypass            { enabled: true }     # 跳过 L1 直接走 L2，省 200ms 超时
POST /admin/v1/outbox/pause            { paused: true }      # 暂停 retry worker（DB 慢时减压）
POST /admin/v1/outbox/replay           { since: ts, limit: N }  # 死信回放

# Redis
POST /admin/v1/redis/fail_open         { enabled: true }     # 强制 Redis 调用 fail-open
POST /admin/v1/redis/endpoint          { addr: "..." }       # 切 Redis 端点

# 限流 / 幂等 / abuse（紧急关闭单点压力）
POST /admin/v1/limits/disable          { enabled: true }     # 关限流（仅紧急）
POST /admin/v1/idempotency/disable     { enabled: true }     # 关幂等
POST /admin/v1/abuse/disable           { enabled: true }     # 关 abuse counter

# 工作模式
POST /admin/v1/operation_mode/force    { mode: "disaster" }  # 手动进 DISASTER

# 查询
GET  /admin/v1/operation_mode                                 # 当前模式 + 哪些 kill switch 已开
GET  /admin/v1/dependencies/health                            # Redis / Kafka / PostgreSQL / KMS 健康
```

### 7.2 工程要求

- **独立 port**：`admin_port=8081` 已存在，复用
- **独立 token 认证**：单独的 admin token，与业务 API token 区分
- **所有操作进 OpsEvent**：谁、何时、做了什么操作要可审计
- **kill switch 状态进 metrics**：`gw_kill_switch{name=...} gauge` 让 dashboard 一眼看到当前哪些开关被开
- **重启不丢**：开关状态存 Redis（如 Redis 也挂，新 pod 退回默认值 — 这是接受的副作用）
- **runbook**：每个 kill switch 配明确的"何时开 / 何时关"决策树

### 7.3 状态持久化

| 状态 | 存储 | 重启行为 |
|------|------|---------|
| Kafka bypass | Redis | 重启拉最新；Redis 挂时回默认 false |
| Redis fail-open | 进程内存 | 重启回默认 false（Redis 都挂了存哪里都没用）|
| 限流 disable | Redis | 同上 |
| operation_mode | Redis + 本地文件 | 双写防止单点丢失 |

---

## 8. 整体工作量与决策点

### 8.1 必做（上线前）

| 项 | 工作量 | 关联章节 |
|----|--------|---------|
| Kafka acks=all + 幂等 producer | 1 天 | §1.1 |
| PG outbox (shared with publisher) (L2) + retry worker | 3-5 天 | §1.2 |
| 本地磁盘 WAL (L3) | 1-2 天 | §1.3 |
| 重试阶梯 + 告警指标 | 1-2 天 | §2 |
| 死信 replay 工具 + dashboard + runbook | 3 天 | §2.5 |
| KMS retry queue + 告警 | 1-2 天 | §3 |
| Redis snapshot 兜底 | 2-3 天 | §4.2 |
| Redis 失败开放策略 + deadline 审计 | 1-2 天 | §4.3, §6.6 |
| 工作模式 gauge + DISASTER 自动转换 | 1 天 | §5.3 |
| **Admin API kill switches + OpsEvent 审计** | 2-3 天 | §7 |
| **故障场景 runbook（7 种场景应急流程）** | 1-2 天 | §6 |

**总计：约 3-4 周**

### 8.2 可推迟（不阻塞上线）

| 项 | 工作量 | 触发时机 |
|----|--------|---------|
| 跨 region active-active | 数月级工程 | 业务规模到达 |
| KMS snapshot 加密磁盘缓存 | 1 周 | KMS 出现可用性问题 |
| 自动化故障演练 chaos testing（季度演练）| 1-2 周 | 系统稳定后 |
| Redis 关键 vs 非关键 key 分库 | 1-2 周 | Redis 性能成为瓶颈 |

### 8.3 关键决策点

| # | 决策 | 默认建议 |
|---|------|---------|
| 1 | outbox 后端：PostgreSQL / PG | PostgreSQL（栈一致性）|
| 2 | Kafka 部署：MSK / Confluent / 自建 HA | MSK（AWS 部署）/ Confluent（多云）|
| 3 | L3 WAL 是否启用 | 启用（cheap insurance）|
| 4 | DISASTER 模式策略：限流 fail-open vs fail-closed | fail-open（保用户体验）|
| 5 | 跨 region 时机 | 业务量达到单 region 容量上限前 6 个月启动 |
| 6 | Admin kill switch 状态存储 | Redis + 本地双写（防 Redis 自身挂时丢状态）|
