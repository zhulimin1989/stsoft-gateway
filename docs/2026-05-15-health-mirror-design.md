# HealthMirror 设计 — 健康信号在四流模型下的落地 (2026-05-15)

> 任务编号：#75 P1.5 ANALYSIS — push-driven HealthMirror 设计文档
> 关联：依赖 control-server `docs/superpowers/specs/2026-05-11-provider-data-platform-design.md` v1.2 spec 建立的"四流模型"；为 #78 fallback 策略矩阵的"健康过滤轴" 提供 <1s 新鲜的健康快照
> 输出物：本文档；不动代码

---

## 0. 一句话总结

**HealthMirror 不是新架构，是把"健康/熔断"这类信号塞进 v1.2 spec 已经为 latency 策略建立的四流模型（热路径 + 冷路径 + 控制流 + 审计流）的同形落地**。复用同一套数据流模板，差量只在 fact 字段和聚合维度上。

---

## 1. 为什么写这份文档

### 1.1 #78 矩阵的健康过滤轴需要保证

[[fallback-strategy-matrix-design]] §5.2 二次过滤链定义了：

```
candidates → filter_by_allowed_dimension → filter_by_compliance
           → filter_by_health(scopedCB) → filter_by_budget → filter_by_disclosure
```

其中 `filter_by_health` 依赖 scopedCB 状态。该状态必须满足：

- **新鲜度**：单 pod 内 <100ms，跨 pod 同步延迟 <1s（Pub/Sub 到达 + 重建快照容错）
- **一致性**：所有 pod 看到的健康状态收敛（最终一致即可，不需要强一致）
- **可观测**：何时切到 Open、为什么、影响了哪些请求 — control-server 能查询、可审计、可人工 override

现网 ScopedCB 满足新鲜度和一致性（push-driven via Pub/Sub + 30s 周期兜底刷新），但**可观测维度完全缺失**（无 `UpstreamHealthEvent`、无审计流、control-server 无可见性）。

### 1.2 v1.2 spec §4.3 的约束

> "未来 `cost_aware` / `quota_aware` 等同上模板"

健康信号的存储/同步/观测**必须走同一条数据流模式**，否则会重蹈 latency 策略"独立内存独行"的覆辙（v1.2 spec §三 A1-A4 八个问题里有 7 个是数据流路径不对导致的）。

健康信号当前介于"对了一半"和"全错"之间：热路径 + 控制流齐了，冷路径 + 审计流缺失。

---

## 2. 四流模型下健康信号的现状映射

### 2.1 现状盘点

| 流 | 设计要求 | 健康信号的现状 | 缺口 |
|---|---|---|---|
| **热路径**（routing-bound） | 进程内存 + Redis HASH 跨实例聚合，微秒级读 | ✅ ScopedCB 4 层 (`kr/am/pm/pe`) 进程内存 + `gw:health:states:*` Redis HASH | 无（已实现完整） |
| **控制流** | 配置变更 push 同步 | ✅ `SetTransitionCallback` → Redis HSET + `gw:health:update` Pub/Sub → 其他 pod `ApplyTrackedRemoteState`（不触发再发布，防循环） | 仅"人工 override"链路缺失（控制面没接入 API 强制 open/close） |
| **冷路径**（governance-bound） | 完整 fact 事件 → Kafka → Postgres | ❌ 完全缺失，无 `UpstreamHealthEvent` 结构、无 emit 点、无 Kafka topic | **#75 主要补丁** |
| **审计流** | SelectionDecision 采样 → Kafka → control-server → Postgres | ❌ 完全缺失，CB transition 仅 slog.Info；没有"为什么 open / 触发的请求 id / 影响哪些 attempt" 的可查记录 | **#75 主要补丁** |

### 2.2 现状架构图（与 v1.2 spec §4.4 对照）

```
                            ┌────── Gateway Pod ──────┐
                            │                         │
                  CB 状态转换│ scoped_cb               │
                            │   │                     │
                            │   │ 仅 slog.Info        │
                            │   │ ⚠ 无 fact 产生       │
                            │   ▼                     │
                  ┌─────────┼──fork──┐                │
                  │         │        │                │
              [热路径]     │     [冷路径 ❌缺失]      │
                  │         │        │                │
                  ▼         │        ▼                │
        ┌─────────────┐    │   (本应有 KafkaEmitter, │
        │CB Tracker   │    │    本应 emit             │
        │进程内存 map  │    │    UpstreamHealthEvent) │
        │RLock 快路径  │    │                          │
        └──────┬──────┘    │                          │
               │ 转换触发   │                          │
               ▼           │                          │
        ┌─────────────┐    │                          │
        │Redis HASH    │   │                          │
        │gw:health:    │   │                          │
        │ states:*     │   │                          │
        └──────┬──────┘    │                          │
               │           │                          │
               ▼           │                          │
        ┌─────────────┐    │                          │
        │ Pub/Sub      │   │                          │
        │gw:health:    │   │                          │
        │ update       │   │                          │
        └──────┬──────┘    │                          │
               │ 跨 pod     │                          │
               ▼           │                          │
       其他 pod 同步       │                          │
        (ApplyTrackedRemoteState)                     │
                            │                          │
        ② planner.IsKeyHealthy                          │
        ③ scoped_health_filter.IsRouteHealthy          │
                            │                          │
                            └─────────────────────────┘

                          control-server
                          ❌ 完全看不到健康信号
                          ❌ 没有 override API（人工强制 open/close）
                          ❌ 没有审计查询能力
```

### 2.3 关键差异：健康 vs latency

| 维度 | latency（v1.2 spec）| 健康（本 spec） |
|---|---|---|
| 数据基本单位 | 每次上游调用产生一条 LatencySample | 每次 CB 状态**转换**产生一条 StateTransitionEvent；每次 IsHealthy 检查影响请求**也产生**一条 HealthCheckEvent（采样） |
| 聚合维度 | 4 个 scope (kr/am/pm/pe) 的 p50/p95 | 4 个 scope 的 currentState + recentFailureRate |
| 时间敏感度 | 中（5s flush + 5s pull 可接受） | 高（pod A 触发 open 后 < 200ms 内所有 pod 都得看到，否则差价请求继续打到死掉的 key）|
| 已实现部分 | 仅本地内存（v1.2 之前），现已升级 | 本地内存 + 跨实例 push（已升级，无需重建）|
| 缺失部分 | 冷路径 fact + 控制流 override + 审计流 | 冷路径 fact + 审计流（控制流的核心 push 同步已有，但 override API 也缺） |

健康信号比 latency **领先一半**（热路径 + 控制流 push 部分），缺**冷路径 + 审计流 + 控制流 override**。本设计就是把这三个缺口补齐。

---

## 3. 设计补丁

### 3.1 冷路径：UpstreamHealthEvent fact 流

**fact 结构**（新增 `internal/observe/upstream_health_event.go`）：

```go
type UpstreamHealthEvent struct {
    EventID       string    `json:"event_id"`        // ULID
    Timestamp     int64     `json:"ts"`              // unix milli
    Region        string    `json:"region"`
    PodID         string    `json:"pod_id"`

    // 事件类型：transition / probe_result / human_override
    EventType     string    `json:"event_type"`

    // CB scope: kr / am / pm / pe
    Scope         string    `json:"scope"`
    ScopeKey      string    `json:"scope_key"`       // 完整的 scope:key 字符串

    // 维度展开（便于 control-server SQL 查询，不用 parse ScopeKey）
    ProviderID    string    `json:"provider_id"`
    AccountID     string    `json:"account_id,omitempty"`
    KeyID         string    `json:"key_id,omitempty"`
    LogicalModel  string    `json:"logical_model,omitempty"`
    UpstreamModel string    `json:"upstream_model,omitempty"`

    // 状态转换
    PrevState     string    `json:"prev_state"`      // closed / half_open / open
    NewState      string    `json:"new_state"`
    TransitionReason string `json:"transition_reason"` // failure_threshold / probe_success / human_override / startup_sync

    // 失败统计（驱动转换的窗口数据）
    FailureCount  int       `json:"failure_count,omitempty"`
    TotalCount    int       `json:"total_count,omitempty"`
    WindowSec     int       `json:"window_sec,omitempty"`

    // ForceOpen 类需要附带 OpenDuration
    OpenDurationMs int64    `json:"open_duration_ms,omitempty"`

    // 关联请求（如果是 ProbeResult / 单次失败触发的转换）
    RequestID     string    `json:"request_id,omitempty"`
}
```

**emit 点**：
- `internal/runtime/cb_tracker.go:149-152` 已有 callback 注册点。**保留**原有 Redis 写 + Pub/Sub 发布，**新增**调用 emitter.EmitUpstreamHealth(event)。
- `internal/runtime/model_prober.go:172-197` 探测结果分支也 emit（event_type=probe_result）。

**通道**：复用现有 BufferedEmitter → Kafka topic（新 topic `gateway.upstream_health` 或挤进 `gateway.request_events` 加 `event_type` 字段——倾向独立 topic，因为流量级别和保留策略差异大）。

**保留策略**：Kafka 30 天，Postgres 90 天分区表。健康转换事件低频（正常状态下 << UsageEvent），存储成本可忽略。

### 3.2 审计流：HealthDecisionDecision 采样

每次 planner / executor 因为健康过滤**拒绝**了一个 attempt（filter_by_health 把候选剔除），采样发出一条 `HealthDecisionEvent`：

```go
type HealthDecisionEvent struct {
    EventID    string `json:"event_id"`
    Timestamp  int64  `json:"ts"`
    RequestID  string `json:"request_id"`

    // 决策结果
    Decision   string `json:"decision"`   // skipped / allowed
    ScopeKey   string `json:"scope_key"`
    Reason     string `json:"reason"`     // cb_open / cb_half_open_no_budget / cooling

    // 该 CB 当前状态来源（让审计能追溯到 §3.1 哪条 fact 导致）
    CBLastTransitionEventID string `json:"cb_last_transition_event_id,omitempty"`
}
```

**采样率**：默认 1%（PlatformConfig 可调）。被 reject 的 attempt 数量级和正常 attempt 接近，全量打太贵。

**emit 点**：
- `internal/routing/scoped_health_filter.go` 在剔除候选时 emit
- `internal/routing/planner.go:475` `selectKeys` 剔除 key 时 emit

**用途**：
- 客户申诉"为什么我的请求一直 fallback 到贵的 provider"→ 查这条事件链
- 合规审计"为什么对这个 tenant 走了备份链路"
- 故障复盘"open 之后影响了多少业务请求"

### 3.3 控制流补全：HumanOverride API

control-server 应能强制设置 CB 状态（紧急切流 / 商务下架）。当前缺失。

**接口设计**（control-server 侧，不在 gateway 范围，但 gateway 要消费）：

```
POST /control/health/override
{
  "scope": "kr",
  "scope_key": "openai:acct-1:key-2:https://api.openai.com:gpt-4o",
  "force_state": "open",            // open / closed
  "duration_sec": 3600,             // open 持续时间，0 = 永久直到再次 override
  "reason": "vendor incident",
  "operator": "sre@example.com"
}
```

**写入**：control-server → Redis HASH `gw:health:override:{scope}` + Pub/Sub `gw:health:override` channel

**gateway 消费**：
- 复用现有 `config_subscriber.go` 订阅模式，新增 `gw:health:override` channel
- 收到消息后调用 `scopedCB.ApplyHumanOverride(scope, key, forceState, durationMs)` — 新方法，类似 ApplyTrackedRemoteState 但带 OpenDuration
- 转换触发 §3.1 UpstreamHealthEvent emit，event_type=human_override

**关键不变量**：HumanOverride 期间，被动失败/成功计数**不影响**强制状态；duration 到期后自动回到 Closed 让正常逻辑接管。

---

## 4. 与现有代码对齐

### 4.1 改动点（按文件）

| 文件 | 改动 | 优先级 |
|---|---|---|
| `internal/observe/upstream_health_event.go`（新增）| UpstreamHealthEvent + HealthDecisionEvent 结构 + JSON schema 契约文件 | M1 |
| `internal/observe/contracts/upstream_health_event.schema.json`（新增）| Schema 锁，纳入 schema_contract_test | M1 |
| `internal/observe/buffered_emitter.go` | 加 `EmitUpstreamHealth` / `EmitHealthDecision` 方法 | M1 |
| `internal/runtime/cb_tracker.go:149-152` | 状态转换 callback 内 emit fact | M1 |
| `internal/runtime/model_prober.go:172-197` | 探测分支 emit fact (event_type=probe_result) | M1 |
| `internal/routing/scoped_health_filter.go` | reject 时 emit HealthDecisionEvent | M2 |
| `internal/routing/planner.go:475` | selectKeys 剔除 key 时 emit | M2 |
| `internal/runtime/config_subscriber.go` | 新增 `gw:health:override` channel 订阅 | M3 |
| `internal/runtime/scoped_cb.go` | 新增 ApplyHumanOverride 方法 | M3 |
| `configsync/types.go` | PlatformConfig 加 `HealthDecisionSampleRate` | M2 |

### 4.2 保持不动

- ScopedCB 四层架构 + state machine（v0.x 已稳）
- `gw:health:states:*` Redis HASH 写入路径（控制流核心，不动）
- `gw:health:update` Pub/Sub channel + ApplyTrackedRemoteState（push 同步链路，不动）
- 30s 周期兜底刷新（Pub/Sub 丢包补救，不动）
- ModelProber 主动探测（10s 间隔 / 5s 超时，不动）

### 4.3 不在本设计范围

- **CB 阈值调优**（FailThreshold / MinRequests / openDuration）— 现网已有 PlatformConfig 链路，#75 不重复定义
- **跨 region 健康聚合**—当前架构 single-region；多 region 留待 P3+
- **HealthMirror 的反向 pull**（pod 主动询问 control-server "当前真值是什么"）— v1.2 spec 已论证 push + 30s 兜底足够，不引入反向 pull

---

## 5. 实施分阶段（3 个 milestone）

### M1：UpstreamHealthEvent fact 流上线
- 新增 event 结构 + schema 锁
- BufferedEmitter 加 emit 方法
- cb_tracker.go + model_prober.go 接入 emit
- 单测：每种 event_type 至少一个用例
- e2e：触发一次 CB open，验证 Kafka topic 收到对应 fact
- control-server 侧需要建消费者 + Postgres 分区表（**跨仓库工作**，对应 #80 backup tag 处置之外的新立项）

### M2：HealthDecisionEvent 审计流上线
- 新增 HealthDecisionEvent 结构 + emit 点
- PlatformConfig.HealthDecisionSampleRate 接入 PlatformApplier（沿用 P1.6 模式）
- 单测：filter reject 时 emit
- e2e：mock CB open → 触发 fallback → 验证审计 event 含正确的 cb_last_transition_event_id

### M3：HumanOverride API（人工干预）
- gateway 侧订阅 `gw:health:override` channel
- ApplyHumanOverride 方法实现 + 单测
- 与 control-server 联调（control-server 写入 + UI 展示，**跨仓库工作**）
- e2e：control-server 触发 override → gateway 立刻看到状态变化 → 影响下一个 attempt 的路由决策

---

## 6. 风险与缓解

| 风险 | 影响 | 缓解 |
|---|---|---|
| **Kafka topic 流量估算偏低** | UpstreamHealthEvent 比预期高频，存储压力 | M1 上线时观测 1 周，按需调采样率（虽然 transition 应低频，但 `failure_threshold` 配置不当可能造成抖动）|
| **HumanOverride 误用** | SRE 强制 close 不健康 key，造成请求大量失败 | M3 同时实现 control-server 侧确认对话框 + 操作审计；override 默认 duration 1h 而非永久 |
| **HealthDecisionEvent 采样偏差** | 1% 采样可能漏掉重要决策（罕见但关键的拒绝）| 加 "always-emit" 触发条件：当一个 scope 单分钟内拒绝 > N 个 attempt 时强制全量 emit |
| **跨仓库改动协调** | gateway M1 上线但 control-server 消费者没建，事件堆积在 Kafka | M1 上线前 control-server 必须先 ready；用 feature flag (`PlatformConfig.HealthEventEmitEnabled`) 闭门测试 |
| **schema drift** | event schema 演化破坏 control-server 解析 | 沿用现有 `internal/observe/contracts/` 锁 schema，schema_contract_test 自动校验 |

---

## 7. 与 #78 / #76 的衔接

### 7.1 #78 矩阵的 D3 健康过滤轴

[[fallback-strategy-matrix-design]] §5.2 的 `filter_by_health(scopedCB)` 在 M1 上线后**功能不变但可观测变了**：

- 当前：filter 拒绝候选 → 仅 slog.Info
- M1 后：filter 拒绝候选 → 同时 emit UpstreamHealthEvent（如果是 CB 转换触发）+ HealthDecisionEvent（采样）
- control-server 能查询"过去 5 分钟内有多少请求被健康过滤剔除，集中在哪个 scope"

### 7.2 #76 P1.4 cost_aware selector

cost_aware 的 §6.2 score 公式包含 `health_score`，定义为"1 if all 4 CB layers Closed else 0.5"。M1 上线后该信号的**来源不变（本地 CB tracker）**，但 control-server 能审计"cost_first 选了便宜的 provider，但后来该 provider open 了"这种关联，做事后归因分析。

### 7.3 latency / cost_aware / quota_aware 的统一模板

本设计落地后，未来加 `cost_aware` / `quota_aware` 时只需复刻同一套四流模式：
- 热路径：本地聚合 + Redis HASH 共享
- 控制流：Pub/Sub push 同步 + Override API
- 冷路径：Fact event → Kafka
- 审计流：Decision event 采样 → Kafka

不再有"latency 这种独立内存独行"的偏差（v1.2 spec §三 核心定位错误的根治）。

---

## 8. 验收准则

设计落地完成当：
- UpstreamHealthEvent 和 HealthDecisionEvent 上线 Kafka，control-server 能查询
- HumanOverride API 端到端可用（control-server UI → Redis → gateway → 状态切换 → fact event）
- 一份 dashboard：CB 状态实时分布（per-scope）+ 每小时 transition 计数 + 人工 override 历史
- v1.2 spec §三 列举的 B1-B4 控制面失明问题在健康维度上全部关闭

---

## 9. 参考

- `docs/2026-05-15-fallback-strategy-matrix-design.md` (#78) — 健康过滤轴消费方
- `D:/github/tokenplatform-control-server/docs/superpowers/specs/2026-05-11-provider-data-platform-design.md` v1.2 spec — 四流模型的源头定义
- `internal/runtime/scoped_cb.go` — 4 层 CB 实现
- `internal/runtime/cb_tracker.go:116-152` — 状态机 + 转换 callback
- `internal/runtime/model_prober.go` — 主动探测
- `internal/runtime/config_subscriber.go:826-894` — Pub/Sub 同步链路
- `docs/gateway-circuit-breaker-design-2026-04-29.md` — 4 层 ScopedCB 原始设计
