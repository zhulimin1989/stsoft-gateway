# Control-Plane Routing Feedback Loop — Design

**Date**: 2026-05-12
**Status**: approved
**Parent design**: `docs/provider实时路由与控制面观测分层设计_2026-05-12.md`
**TODO mapping**: T31 残余（OverrideCache）+ T32 残余（DecisionAudit serialization、Region 字段）

## Problem

Gateway 主链路（latency 数据跨 Pod 共享 → ShadowSelector 用 ClusterShadow 排序）由 T29/T30/T31 主体已经解决；但 control-server 还拿不到三类必需数据：

1. **Decision audit**：`ShadowSelector` 已经构造 `routing.DecisionAudit`，但 `wire_dispatch.go:240` 用的是 `NoopDecisionAuditEmitter{}`，数据**到选择器就丢**。CP 的 Decision Audit View（设计 §3.3）拿不到候选集 / p50 / buffer / reason。
2. **Region**：`region.ResolveRegion()` 在启动时已经解析 `GATEWAY_REGION`，但 region 字符串**从未进入 `request_event`**。CP 跨 region 切分析 / SLA 失去维度。
3. **Override 反向通道**：CP 计划写 `gw:routing:overrides`（设计 §7.2 D / T34），但 gateway 还没订阅这个 Hash，CP 写入等于无效。

## Out of scope (本 spec 不做)

- Typed `latency_slo_ceiling_ms`：gateway 内部 selector 参数，CP 不消费，v1 用一刀切 5000ms
- §6.7 failure 分类暴露成 `request_event` 顶层字段：CP 用现有 `Error.Type` 已能区分 client/provider/timeout
- 候选数上限 N：v1 模型路由表 ≤5 个 provider，不设上限
- 租户级 override：设计 §7.2 D 不含此维度，YAGNI
- Override `weight_boost` / `weight_reduce`：CP spec P3 才落地，gateway 当前 ShadowSelector 用 buffer_ratio 随机无权重概念，v1 不做。action 字段保留 string 类型，未来加新 action 不破现有 entry——gateway 见到未知 action 时 log warn + 跳过

## Cross-repo protocol alignment（与 control-server spec 2026-05-11-provider-data-platform-design.md 对齐）

控制面消费协议以本 spec 为准（gateway 是事实数据生产者，CP 跟随）：

| 协议点 | 本 spec 选定 | 备注 |
|---|---|---|
| DecisionAudit 通道 | `request_event.decision.steps[]`，**每请求**写一条 component=shadow_selector 的 step | CP spec §5.2 提的 1% 采样独立 topic 在故障点查场景下失能（客户事后申诉无法回溯采样率）；gateway 设计文档 §6.5（2026-05-12，晚于 CP spec）已明确收敛到 request_event |
| Override action 集合 | v1 仅 `disable` / `pin` | weight_* 留待 CP P3 时并行扩展，gateway 见到未知 action 跳过 + 告警 |
| OverrideEntry value schema | 对齐 CP `{action, param, effective_from, effective_until, reason, created_by, created_at}` | `reason / created_by / created_at` 是 audit 透传字段，gateway 不参与逻辑 |
| Override Pub/Sub payload | CP 格式 `{"kind":"override","scope":"<scope_key>"}` | 复用 `gw:config:update` 频道 |
| scope_key 格式 | `<provider_id>\|<base_url>\|<upstream_model>` | CP spec §9.4 未明确，gateway 这边固化 |
| Region 字段 | `request_event.decision.region` 保留 | CP §20 暂不做地域聚合，但字段无害且为未来地域 spec 留接入点 |
| Admin shadow 端点 | 现有 `/admin/routing/shadow` 保留 + 新增 `/admin/provider-status` 别名 | CP scraper 二者皆可调；保持现有调用者不破 |

## Design

## Design

### 1. DecisionAudit 序列化

**数据流**：
```
ShadowSelector.Select(...) 内构造 DecisionAudit
  → DecisionAuditEmitter.Emit(audit)              [现实现 Noop]
    → 写到 RequestContext（via context value）    [新增]
      → BuildRequestEvent 读出，写一条 decision.step  [新增]
```

**实现**：

ShadowSelector 是进程级单例，emitter 也是单例，rc 是每请求一个。三者解耦通过 `context.Context` 串联（已经有 `WithModelAlias` 同款模式）。

1. **修改接口** `internal/routing/decision_audit.go`：
   ```go
   type DecisionAuditEmitter interface {
       Emit(ctx context.Context, audit DecisionAudit)
   }
   ```
   `NoopDecisionAuditEmitter` 同步签名调整。

2. **新增 context helpers** `internal/model/request_context.go`：
   ```go
   func WithRequestContext(ctx context.Context, rc *RequestContext) context.Context
   func RequestContextFromContext(ctx context.Context) *RequestContext
   ```

3. **新文件** `internal/observe/decision_audit_emitter.go`（~40 行）：
   - `RequestContextDecisionEmitter` 实现新 emitter 接口
   - `Emit(ctx, audit)`：从 ctx 取 rc，构造 step 写进 `rc.EventDecisionSteps`

4. **dispatcher 注入 rc 进 ctx**：`internal/dispatch/executor.go` 或 planner 入口，在调用 selector 前 `ctx = model.WithRequestContext(ctx, rc)`。

5. **builder 无需改动**：`BuildRequestEvent` line 108 已经把 `rc.EventDecisionSteps` 写进 `Steps`。

**Step 形态**：
```go
RequestEventDecisionStep{
    Stage:      "routing",
    Component:  "shadow_selector",
    StepCode:   audit.ReasonCode,  // auto_latency_buffer / hard_override / ...
    Result:     "selected",
    Detail:     ScopeKey(audit.Chosen),
    RecordedAt: clock.Now().UnixMilli(),
    Attributes: map[string]any{
        "candidates":         /* CandidateState map[scopeKey]state */,
        "buffer_candidates":  /* []string scope keys */,
        "override_match":     audit.OverrideMatch,
    },
}
```

### 2. Region 字段

**改动**：
- `internal/model/request_events.go`：`RequestEventDecision` 新增 `Region string \`json:"region,omitempty"\``
- `internal/observe/request_event_builder.go`：`BuildRequestEvent` 函数签名加一个 `region string` 参数（或 builder 改成持有 region 的结构体）
- `cmd/gateway/wire_observe.go`（或同等位置）：启动时把 `routing.ResolveRegion(...)` 结果注入 builder
- **不**在 `RequestContext` 加 Region 字段——region 是进程常量，没必要每请求复制

**选定形态**：把 builder 从顶层函数改成结构体：
```go
type RequestEventBuilder struct{ region string }
func NewRequestEventBuilder(region string) *RequestEventBuilder
func (b *RequestEventBuilder) Build(rc *model.RequestContext) *model.RequestEvent
```
所有调用点（`dispatch.go` / `server.go` / `event_helpers.go`）改成调 builder 方法。

### 3. OverrideCache

**Redis 协议**（对齐 CP spec §9.4）：
```
KEY    gw:routing:overrides
TYPE   HASH
FIELD  <scope_key>  ==  <provider_id>|<base_url>|<upstream_model>
VALUE  JSON(OverrideEntry)
```

```go
type OverrideEntry struct {
    Action          string         `json:"action"`          // "disable" | "pin" (v1) ; 未知 action 跳过 + warn
    Param           map[string]any `json:"param,omitempty"` // action-dependent；pin 时 = {"target_scope": "<scope_key>"}
    EffectiveFrom   int64          `json:"effective_from"`  // unix seconds; 0 = 立即
    EffectiveUntil  *int64         `json:"effective_until,omitempty"` // unix seconds; null = 永久
    Reason          string         `json:"reason,omitempty"`
    CreatedBy       string         `json:"created_by,omitempty"`
    CreatedAt       int64          `json:"created_at,omitempty"`
}
```

`Reason / CreatedBy / CreatedAt` 是 audit 透传字段，gateway 不参与逻辑，但保留在内存供 `/admin/provider-status` 暴露。

**生效窗口判定**：`Effective(now)`：`now >= effective_from && (effective_until == nil || now < *effective_until)`。Cache 内部维护过期清理，过期 entry 不参与 match。

**组件**：`internal/routing/override_cache.go`
- 实现 `OverrideLookup` 接口
- 内部维护 `map[scopeKey]OverrideEntry`，`sync.RWMutex` 保护
- `Reload(ctx)`：HGETALL `gw:routing:overrides` → 解析 → swap map
- 启动时 bootstrap 调一次 `Reload`
- 接收外部 trigger（Pub/Sub hook）→ 再 `Reload`
- 30s ticker 兜底 refresh
- 时间判定走 `gwclock.Clock` 抽象，fake-clock-friendly

**求值语义**（参 ShadowSelector 已有 `MatchHardOverride` / `MatchSoftOverrideFilter` 接口）：
- `MatchHardOverride(alias, candidates)`：扫候选，命中 `action=pin` 的，按 `param.target_scope` 在 candidates 中找到对应 route 返回；找不到则 ok=false
- `MatchSoftOverrideFilter(alias, candidates)`：剔除命中 `action=disable` 的候选

> 注：v1 不区分 soft/hard 语义层 —— 设计文档 §6.3.2 的 soft/hard 区分依赖未来 CB bypass 能力（hard 凌驾 CB），v1 落地 disable/pin 时 pin 已经按 ShadowSelector 现有 hard override 路径执行（bypass CB+shadow），disable 走 soft filter 路径（仍由 CB 兜底）。即 **v1 用现有 ShadowSelector 接口意图，无需新增 type 字段**。

**Pub/Sub payload**（对齐 CP spec §9.4 / §10.3）：
```json
{"kind": "override", "scope": "<scope_key>"}
```

**订阅集成**（复用 `config_subscriber`）：
- `UpdateMessage` 增加字段 `Kind string \`json:"kind,omitempty"\`` 与 `Scope string \`json:"scope,omitempty"\``
- `handleConfigUpdate` switch 增加 `case msg.Kind == "override"`（与现有 `msg.Type == "..."` 并列）
- `ConfigSubscriber.SetRoutingOverrideHook(func(ctx))` 新增 setter
- `wire_runtime.go` 把 `overrideCache.Reload` 注入为 hook

**启动流程**：
1. `wire_dispatch.go` 构造 `OverrideCache` 并调 `Reload(ctx)` 一次（不阻塞启动，失败仅 warn）
2. `wire_dispatch.go` 把 cache 注入 `ShadowSelector` 替换 `NoopOverrideLookup{}`
3. `wire_runtime.go` 把 `cache.Reload` 注册为 `ConfigSubscriber` 的 override hook

## Testing

每个组件独立单测，TDD 顺序：

1. `override_cache_test.go`：bootstrap、hard pin 命中、hard disable、soft disable 剔除、soft pin 保留、过期 entry 不返回、reload 替换、fake clock 推进
2. `decision_audit_emitter_test.go`：emitter 把 audit 转成 step 写进 rc.EventDecisionSteps，字段映射准确
3. `request_event_builder_test.go`：region 写进 `decision.region`
4. 集成：`shadow_selector_test.go` 已有 capture-style mock，确认 emitter 替换后 audit 流转端到端通

无 sleep 测试，全部走 fake clock（`gwclock.NewFake()`）。

## Wire 改动汇总

| 文件 | 改动 |
|---|---|
| `internal/observe/decision_audit_emitter.go` | 新文件 |
| `internal/observe/request_event_builder.go` | 函数 → builder 结构体，加 region |
| `internal/model/request_events.go` | `RequestEventDecision.Region` 字段 |
| `internal/routing/override_cache.go` | 新文件 |
| `internal/routing/shadow_selector.go` | `WithRequestContext` ctx helper |
| `internal/runtime/config_subscriber.go` | `routing_override_update` case + hook setter |
| `cmd/gateway/wire_dispatch.go` | 替换 Noop emitter / Noop override lookup |
| `cmd/gateway/wire_runtime.go` | 注册 override reload hook |
| `cmd/gateway/wire_observe.go` (或 main) | builder 注入 region |

合计 ~150 行新代码 + ~200 行测试。

## Acceptance

- CP HGET `gw:routing:overrides` 后下发 `routing_override_update` Pub/Sub 通知，gateway 在 ≤ 30s 内（兜底 refresh 内）应用新 override
- `request_event.decision.steps[]` 至少包含一条 `component=shadow_selector` 的 step，`attributes.candidates` 含每候选 p50/p95/warm/cb_state
- `request_event.decision.region` 等于 `GATEWAY_REGION` 环境变量值
- 所有新单测在 `-race` 下通过，无 `time.Sleep`
