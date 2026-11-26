# 事件 schema 演进规则

> 状态：normative — 所有事件类型变更都必须遵守
> 范围：`internal/model/events.go`, `internal/model/request_events.go`, `internal/model/raw_body_event.go`
> 配套：`docs/2026-05-24-event-system-walkthrough.md`

## 1. 为什么需要这份规则

网关通过 Kafka / Redis Streams 向 billing / 对账 / 告警 / 分析等多个外部消费方持续推送事件。事件 schema 一旦发出去，消费方就开始依赖。**未协调的 schema 变更 = 数据流断裂 / 账单错误 / 告警漏单**。

因此每个事件类型都带 `event_type + version` 字段。消费方读取时：
1. 校验 `event_type` 匹配自己关心的事件
2. 按 `version` 选 decoder
3. 不匹配 → 进 dead-letter，不要 best-effort 解析

不遵守这份演进规则意味着把"协调升级"的责任推给所有消费方，谁先升谁先死。

## 2. 演进类型与升级规则

### 2.1 MINOR bump（向后兼容）

**允许的变更**：

- 新增字段（必须带 `,omitempty` JSON tag）
- 已有 `map[string]any` / `map[string]string` 字段加新 key
- canonical key → map 迁移（**必须经过一个 MINOR 阶段的 dual-write**，新旧字段同时存在；消费方先升级读 map，再下个 MINOR 把 canonical 字段移除变 MAJOR）

**消费方影响**：旧版 decoder 自动忽略未知字段，正常工作。

**操作**：

```go
// internal/model/events.go
const UsageEventVersion = "v2"  // 不动
```

```go
type UsageEvent struct {
    ...
    NewField string `json:"new_field,omitempty"`  // 新增
}
```

### 2.2 MAJOR bump（破坏性变更）

**会触发 MAJOR 的变更**：

- 删除已有 canonical 字段（含改名）
- 已有字段的 JSON type 变化（如 `int64 → string`）
- 已有字段的语义变化（同名但含义不同）
- 必填字段（无 `omitempty`）的添加 / 删除
- map 字段的 key 命名空间收口（删 key 等同删字段）

**消费方影响**：旧版 decoder 会失败或得到错误结果，**必须先升级消费方**。

**操作**：

```go
const UsageEventVersion = "v3"  // 从 v2 → v3
```

同时：
1. 在 `docs/2026-05-24-event-system-walkthrough.md` §1.2 表格里更新版本号
2. 在本 doc §4 演进日志里加一行
3. 给关键消费方发邮件 / IM 公告，说明升级窗口
4. 准备 dual-publish 策略（见 §3）

### 2.3 灰色地带与判断标准

| 变更 | 类型 | 理由 |
|---|---|---|
| 加 enum 值（如 `event_type` 加一种） | MINOR | 旧消费方未知 enum 进 dead-letter，不影响已知 enum 解析 |
| `omitempty` 字段从空字符串变成 nil | MINOR | wire 表现相同 |
| 嵌套对象加字段 | MINOR | 同顶层字段规则 |
| 字段加约束（如某 int 从 [0,n] 变 [0,100]） | **MAJOR** | 旧生产者可能写出 > 100 的值打破消费方校验 |
| 改 `event_type` 字符串 | **MAJOR** | 等同删旧 + 加新 |
| 默认值变化（omitempty 字段不发时的语义） | **MAJOR** | 消费方对 absent 的假设变了 |

判断不准时：默认升 MAJOR 不会错；升 MINOR 出问题就是不可逆的兼容性灾难。

## 3. Dual-write 过渡（canonical → map 迁移的强制路径）

**触发场景**：把 6 个 canonical 字段（如 `cache_read_input_tokens`、`cache_write_input_tokens` 等）收口到一个 `TokenExtras map[string]int64`。

**强制流程**（2026-05-21 BUG-16 反例：直接做了 MAJOR，没经过 dual-write，留下了"v1 消费方现在 decode v2 会丢字段"的债，至今没还）：

### Phase 1：MINOR dual-write（兼容期）

```go
type UsageEvent struct {
    // 保留旧字段（继续写，加 deprecation 注释）
    CacheReadInputTokens  int64 `json:"cache_read_input_tokens,omitempty"`  // DEPRECATED, read from TokenExtras
    CacheWriteInputTokens int64 `json:"cache_write_input_tokens,omitempty"` // DEPRECATED, read from TokenExtras

    // 新增 map（同样数据写两份）
    TokenExtras map[string]int64 `json:"token_extras,omitempty"`
}

const UsageEventVersion = "v1.x"  // 仍 v1，MINOR 加字段
```

producer 端**同时写**两个字段。

### Phase 2：消费方迁移（公告期）

- 邮件 / IM 通知所有消费方
- billing 团队改 decoder 优先读 `TokenExtras`，fallback 读 canonical
- 给出明确的迁移截止日期（建议 ≥ 4 周）

### Phase 3：MAJOR 收口（清理期）

```go
type UsageEvent struct {
    // 删除旧 canonical 字段
    TokenExtras map[string]int64 `json:"token_extras,omitempty"`
}

const UsageEventVersion = "v2"  // 终于 MAJOR
```

未在 Phase 2 期内迁移的消费方现在崩溃 — 但他们已经收到公告。

## 4. 版本演进日志

| Event | 当前 Version | 升级历史 |
|---|---|---|
| `UsageEvent` | **v2** | v1 → v2（2026-05-21 BUG-16）：6 个 cache/reasoning/audio token 字段从 canonical key 收口到 `TokenExtras` map。**未经 dual-write**，遗留风险：v1 时代上线的消费方 decode v2 会丢这些字段。2026-08-06 MINOR：新增可选 `usage_evidence`（含 `dimensions_present`）、`provider_reconciliation_required`、`upstream_response_id`、`provider_credential_ref`、`provider_account_ref`、`producer_build_sha`、`provider_usage_hash`、`stream_end_reason`；新 Gateway 总是写 evidence/reconciliation，历史事件缺失时消费方必须按 `unverified + reconciliation required` 处理。protocol-binding 路径的历史 `ExecutedApiType` 允许为空，因此事件投影以实际 `ExecutedOutboundProtocol` 回填 `resolved_api_type`；这仅是兼容观测，不可作为 routing/adapter 输入。显式 provider 全零由核心全零 + `token_source=provider` + 四项 presence 表达；`TokenExtras` 仍保持 vendor-raw 且过滤 0，消费方不得要求合成 `cached_tokens: 0`。 2026-08-28 MINOR：新增可选 `is_stream`（`*bool` + `omitempty`，与 `provider_reconciliation_required` 同形态）。新 Gateway 恒写非 nil，故新事件即使为 false 也一定序列化该键；历史事件缺失。⚠️ 消费方语义：**缺失 ≠ false** —— 缺失表示「旧 producer，流式性未知」，必须与显式 false 区分对待（下游若把缺失当 false，会把流式请求误判为非流式）。加它的原因是 `stream_end_reason` 不能用于推断流式性：rc 级赋值分散 12 处、重试时会被主动清空，「出口必非空」依赖 sse_transport 出口兜底与所有早退路径都不带正 output，属每次改动都要重审的推断。 |
| `ErrorEvent` | v1 | 未发生 wire-breaking 变更 |
| `ProcessEvent` | v1 | 未发生 wire-breaking 变更 |
| `RequestEvent` | v1 | 2026-08-06 MINOR：`decision.attempts[]` 新增可选 `upstream_response_id`、`provider_response_headers`，用于多次上游尝试的逐次身份取证 |
| `OpsEvent` | v1 | 未发生 wire-breaking 变更 |
| `RawBodyEvent` | v1 | 未发生 wire-breaking 变更 |

## 5. 强制 checklist（变更 schema 时核对）

- [ ] 变更类型判定：MINOR / MAJOR（参考 §2.3 灰色地带表）
- [ ] 如是 canonical → map 迁移：是否经过 §3 dual-write Phase 1+2+3 三阶段？
- [ ] 如是 MAJOR：是否更新 `<Event>Version` 常量？
- [ ] 是否更新 §4 演进日志？
- [ ] 是否更新 `docs/2026-05-24-event-system-walkthrough.md` §1.2 版本表？
- [ ] 是否更新对应 `internal/observe/contracts/*.schema.json`？
- [ ] 是否通知关键消费方（billing / 控制面 / 告警）？
- [ ] 测试覆盖：是否有 `schema_contract_test.go` 一类的回归测试锁住新 wire 形状？

## 6. 相关代码锚点

| 文件 | 职责 |
|---|---|
| `internal/model/events.go` (line 11-38) | Version 常量定义（v1 / v2）+ event_type 常量 + versioning 规则注释（→ 本 doc） |
| `internal/model/request_events.go` | RequestEvent / OpsEvent struct |
| `internal/model/raw_body_event.go` | RawBodyEvent struct |
| `internal/observe/contracts/*.schema.json` | JSON schema（消费方校验源） |
| `internal/observe/schema_contract_test.go` | wire 形状回归测试 |
| `internal/observe/event_builders.go` | BuildUsageEvent / BuildErrorEvent 等构造函数 |
| `internal/observe/terminal_emit.go` | 单一终点发射（保证幂等） |
