# 网关熔断/降级/限流/配额/并发控制分层重构方案

日期：2026-06-01  
范围：Gateway 热链路中的 RPM、TPM、CC、Budget、Circuit Breaker、Cooling、AuthDegraded、Fallback/Degrade、Settlement/Reconcile。

## 1. 结论

当前问题不是某几个异常分支没有处理好，而是热链路控制能力在长期演进中形成了多个局部状态机：auth policy、provider gate、executor concurrency、runtime CB、key cooling、auth health、dispatcher finalizer 各自维护一部分分布式状态。

但这也不意味着应该把所有问题强行收敛成一个“大一统 Admission Engine”。RPM、TPM、CC、Budget、CB、Cooling、AuthDegraded、Fallback 本身不是同一个业务维度，生命周期、失败策略、一致性要求、结算方式都不同。硬统一会阻碍后续架构和业务演进。

更合理的方向是：

> 按问题域分治，按生命周期分层，在边界、契约、观测、补偿、配置策略上拉通。

需要统一的是治理能力，不是所有业务语义和实现模型。

最终目标：

- 请求级控制与 attempt 级控制边界清晰。
- 速率限制、并发控制、预算结算、健康抑制、路由降级分别由适合自己的机制解决。
- 所有 Redis key、failure policy、观测事件、evidence、reconcile contract 形成统一规范。
- 所有会产生副作用的控制项都有明确 owner、生命周期和恢复策略。
- 后续新增控制维度时，不需要复制一套隐式规则，降低 bug 泄漏概率。

## 2. 当前主要问题

### 2.1 控制职责分散

当前热链路中存在多处独立控制逻辑：

- auth policy evaluator：tenant/key/platform 维度 RPM、TPM、CC。
- providerctl CombinedProviderGate：provider/upstream key 维度 RPM、TPM、Budget。
- executor：provider CC、provider-key CC、CB probe、cooling 检查。
- runtime：ScopedCB、KeyCooling、AuthHealth。
- dispatcher/finalizer：CC release、Budget settle/rollback、TPM correction。

这些模块各自操作 Redis，各自决定 fail-open/fail-closed，各自维护状态生命周期，导致整体难以推理。

### 2.2 Admission 与副作用缺少强契约

典型问题是 provider gate：

1. entry1 通过并执行 Redis INCR。
2. entry2 reject。
3. 函数直接返回错误。
4. reservation 只有全量通过后才写入 request context。
5. finalizer 看不到 entry1 的副作用，无法 rollback。

这说明当前缺少一条硬规则：

> 只要 admission 阶段产生 Redis 副作用，就必须同步产生 reservation 或明确不可回滚语义，并由当前层负责 rollback 或交给 reconcile。

### 2.3 多种一致性模型混杂

| 模块 | 当前模型 | 主要问题 |
|---|---|---|
| auth RPM/TPM | Redis sliding window | 多 policy 非原子，存在 bounded over-count |
| provider RPM/TPM | fixed window | 窗口边界突刺，本机时钟导致多节点偏差 |
| CC | Redis lease 为主 | 仍保留 plain Acquire/Release 兼容路径 |
| Budget | pending/settled + finalizer | 与 provider gate 组合边界不清 |
| CB | local state + Redis mirror + Pub/Sub | half-open probe limit 不是全局限制 |
| Cooling | Redis TTL + Pub/Sub + fallback lookup | 最终一致，可接受，但 evidence 分散 |
| AuthHealth | Redis Hash + refresh | 最终一致，可接受，但与其他 suppression 未统一展示 |

### 2.4 failure policy 散落在代码中

当前 Redis 异常下的行为不一致：

- provider budget 倾向 fail-closed。
- provider RPM/TPM 部分路径 fail-open。
- auth rate-limit fail-closed。
- CC fail-open。
- cooling fail-open。
- CB mirror write best-effort 忽略。

这些策略可能各自有合理性，但必须产品化、配置化，而不是散落在代码分支里。

### 2.5 健康状态、路由降级与限流概念混杂

CB、Cooling、AuthDegraded 都会影响“某个 key/provider 是否参与路由”，但它们来源、恢复方式、运营动作不同：

- CB 是上游健康状态。
- Cooling 是 rate-limit/backoff 状态。
- AuthDegraded 是凭证失效风险。
- Manual disabled 是配置态。

它们可以统一对 planner 暴露“suppression 查询”，但不能强行合并成同一个状态机。

### 2.6 Settlement 分散

当前 settlement/release/correction 分散在多个地方：

- dispatcher finalizer release request-level CC。
- executor release attempt-level provider CC。
- finalizer settle/rollback budget。
- postProcess 异步 TPM correction。
- ScopedCB HandleResult 处理 probe。

结果是：不同资源的 owner、释放时机和异常恢复策略不清晰。

## 3. 设计原则

### 3.1 不为统一而统一

每个控制项是否可以拉通，先问五个问题：

1. 生命周期是否相同？
2. 失败策略是否相同？
3. 是否都需要 settlement？
4. 一致性要求是否相同？
5. 业务语义是否相同？

如果多个答案是否定，就不要强行统一实现。

### 3.2 可以统一的内容

适合统一的是横切治理能力：

- Redis key 规范。
- Redis Cluster hash tag 规则。
- failure policy 表达。
- request/attempt 生命周期边界。
- decision/evidence 观测结构。
- reservation/reconcile 最低契约。
- admin/publisher/gateway 职责边界。
- contract test 规则。

### 3.3 不应该强行统一的内容

不建议硬统一：

- RPM 与 Budget。
- CB 与 RateLimit。
- Cooling 与 CC。
- AuthDegraded 与 Provider CB。
- Request Admission 与 Attempt Admission。
- Accounting 与 Traffic Shaping。

### 3.4 按问题域分治

推荐把热链路控制能力拆成以下问题域：

1. Rate Limiting Domain：RPM、TPM-as-rate、窗口/桶算法。
2. Concurrency Domain：CC、lease、heartbeat、janitor。
3. Budget / Accounting Domain：pending、settled、cost、audit、reconcile。
4. Runtime Health Domain：CB、Cooling、AuthDegraded、ManualDisabled、Probe。
5. Routing / Fallback Domain：planner、fallback、reroute、capability、binding。
6. Business Policy Domain：failure policy、disclosure、cost guardrail、customer tier。

## 4. 分层架构

建议形成以下分层：

```text
Gateway Control Architecture

L0 Policy Runtime Layer
   - runtime snapshot
   - key builder
   - failure policy
   - policy compatibility

L1 Request Control Layer
   - tenant RPM/TPM
   - api key RPM/TPM
   - tenant/platform CC

L2 Attempt Control Layer
   - provider RPM/TPM
   - upstream key RPM/TPM
   - provider CC
   - provider-key CC
   - provider budget

L3 Runtime Health Layer
   - circuit breaker
   - cooling
   - auth_degraded
   - manual disabled
   - global probe coordination

L4 Routing / Fallback Layer
   - planner
   - candidate filtering
   - fallback graph
   - attempt result classification

L5 Settlement / Recovery Layer
   - request settlement
   - attempt settlement
   - TPM correction
   - budget settle/rollback
   - CC release
   - reconcile/janitor
```

这不是一个超级引擎，而是多个职责清晰的层。层与层之间通过明确 contract 协作。

## 5. L0：Policy Runtime Layer

### 5.1 职责

L0 负责把 admin/publisher 下发的数据转成 gateway 热链路可执行的 runtime view。

包括：

- policy 解析。
- provider/key/model/binding 快照。
- Redis key template 编译。
- failure policy 解析。
- 控制项默认值补齐。
- policy version 兼容校验。

### 5.2 设计建议

引入 RuntimeControlView：

```go
type RuntimeControlView struct {
    RequestPolicies []RequestPolicy
    AttemptPolicies []AttemptPolicy
    HealthPolicies  []HealthPolicy
    SettlementRules []SettlementRule
    FailurePolicies FailurePolicyTable
}
```

引入统一 KeyBuilder：

```go
type RuntimeKeyBuilder interface {
    RateLimitKey(policyID string, scope string, scopeID string, metric string, window Window) string
    ConcurrencyCountKey(scope string, scopeID string) string
    ConcurrencyLeaseKey(countKey string, holderID string) string
    BudgetPendingKey(policyID string, periodID string) string
    BudgetSettledKey(policyID string, periodID string) string
    CBStateKey(scope string, scopeID string) string
    CBProbeKey(scope string, scopeID string) string
}
```

### 5.3 约束

- 热链路业务代码不手写 Redis key。
- Redis Cluster hash tag 由 KeyBuilder 统一处理。
- admin 不维护 Redis key。
- publisher 不下发带当前窗口的短生命周期物化 key。
- gateway 根据 runtime policy 和统一 key builder 生成运行时 key。

## 6. L1：Request Control Layer

### 6.1 职责

L1 处理请求级控制，发生在进入具体 provider attempt 之前。

适合放在 L1：

- tenant RPM。
- tenant TPM。
- API key RPM。
- API key TPM。
- tenant CC。
- platform CC。
- 未来 request-level 用户预算。

这些控制项特点：

- 一个请求只执行一次。
- 与具体 provider/key 无关或弱相关。
- 主要保护入口公平性、租户额度和平台入口负载。
- fallback 多次时不应重复扣请求级资源。

### 6.2 输出模型

```go
type RequestControlResult struct {
    Decision     string
    Reservations []RequestReservation
    Reject       *RejectInfo
    Evidence     map[string]any
}
```

```go
type RequestReservation struct {
    Type      string // rpm/tpm/cc/budget
    PolicyID  string
    Scope     string
    ScopeID   string
    Metric    string
    Key       string
    Amount    int64
    TTLMillis int64
    Lifecycle string // request/window
}
```

### 6.3 设计约束

- 请求级 CC 必须 lease。
- 请求级 TPM 如果需要 correction，必须有 reservation。
- 多 policy 组合时，当前层内要么全过，要么处理已产生副作用。
- L1 不处理 provider fallback。
- L1 reject 不应该污染 L2，因为 L2 尚未执行。

## 7. L2：Attempt Control Layer

### 7.1 职责

L2 处理每一次具体上游尝试前的动态控制。

适合放在 L2：

- provider RPM。
- provider TPM。
- upstream key RPM。
- upstream key TPM。
- provider CC。
- provider-key CC。
- provider budget。
- attempt-level provider/key 可用性检查。

这些控制项特点：

- 与具体 provider/key/baseURL/upstream_model 强相关。
- 每个 fallback/reroute attempt 都需要重新判断。
- 主要保护上游、平台成本和 provider 额度。

### 7.2 输出模型

```go
type AttemptControlRequest struct {
    RequestID       string
    AttemptID       string
    ProviderID      string
    UpstreamKeyID   string
    BaseURL         string
    UpstreamModel   string
    LogicalModel    string
    EstimatedTokens int64
    Stream          bool
}
```

```go
type AttemptControlResult struct {
    Decision     string // pass/reject/skip/fail_open/fail_closed
    Reservations []AttemptReservation
    Reject       *RejectInfo
    SkipReason   string
    Evidence     map[string]any
}
```

```go
type AttemptReservation struct {
    Type      string // rpm/tpm/cc/budget/cb_probe
    PolicyID  string
    Scope     string
    ScopeID   string
    Key       string
    LeaseKey  string
    Amount    int64
    TTLMillis int64
    Lifecycle string // attempt/window/probe
}
```

### 7.3 当前问题如何在 L2 解决

#### provider gate partial reservation 泄漏

当前问题属于 L2 内部组合问题。

改造后：

```text
provider budget pass → 产生 attempt reservation
provider TPM pass    → 产生 attempt reservation
provider CC reject   → L2 rollback 已产生的 attempt reservation
return reject
```

这样不需要把 L1、CB、Cooling 都拉进同一个 ledger，只要求 L2 对自己这一层产生的副作用负责。

#### provider fixed window 问题

这是 Rate Limiting Domain 的算法问题，优先在 L2 provider RPM/TPM 中解决：

- provider RPM/TPM 从 fixed window 迁移到 sliding window 或 token bucket。
- 统一 key builder。
- 避免本机时钟造成多节点窗口偏差。
- policy 显式声明算法。

#### provider CC 生命周期

provider CC 和 provider-key CC 属于 attempt 生命周期：

- attempt 开始前 acquire lease。
- attempt 结束后 release。
- 如果 attempt 未发出就被后续组件 reject，需要 rollback/release。
- 长 SSE 或慢请求由 lease heartbeat 保护。

### 7.4 L2 设计约束

- attempt 级副作用必须绑定 attempt_id。
- attempt 未真正发到上游时，attempt reservation 必须 rollback。
- fallback 到下一 attempt 时，不继承上一 attempt 的 provider reservation。
- provider budget、provider TPM 默认偏 fail-closed。
- provider CC 必须 lease-only。

## 8. L3：Runtime Health Layer

### 8.1 职责

L3 处理运行时健康状态和 suppression，不直接处理额度结算。

包括：

- Circuit Breaker。
- Key Cooling。
- AuthDegraded。
- Manual disabled。
- Provider/model unavailable。
- Half-open probe coordination。

### 8.2 为什么单独成层

CB、Cooling、AuthDegraded 与 RPM/TPM/CC 不同：

- 它们主要回答“当前是否应该选择这个 route/key/provider”。
- 多数状态允许最终一致。
- 恢复方式和运营动作不同。
- 不都需要 reservation 或 settlement。

因此它们不应硬塞进 rate-limit 或 budget 模型。

### 8.3 统一 Health Suppression 查询

可以统一对 planner/executor 暴露 suppression 查询：

```go
type HealthSuppression struct {
    Type     string // cb_open/cooling/auth_degraded/manual_disabled
    Scope    string // provider/provider_model/provider_endpoint/upstream_key
    ScopeID  string
    Until    time.Time
    Severity string
    Evidence map[string]any
}
```

```go
type RuntimeHealth interface {
    IsRouteSuppressed(route RouteIdentity) (*HealthSuppression, bool)
    IsKeySuppressed(key KeyIdentity) (*HealthSuppression, bool)
    RecordAttemptResult(result AttemptResult)
    AcquireProbe(ctx context.Context, scope, scopeID, requestID string) (*ProbeLease, error)
}
```

统一的是查询和解释，不是状态机。

### 8.4 CB 分层

CB 建议继续保留本地状态机，但拆成三部分：

1. Local CB：快速判断 Closed/Open/HalfOpen。
2. Redis mirror：跨节点同步 state、TTL、last failure evidence。
3. Global probe semaphore：HalfOpen probe 用 Redis lease 控制全局并发。

这样解决多 pod 下 probe limit 被放大的问题。

## 9. L4：Routing / Fallback Layer

### 9.1 职责

L4 负责路由、候选过滤、fallback、reroute、错误分类后的下一步动作。

包括：

- model route planning。
- binding/capability/protocol 匹配。
- health suppression filtering。
- fallback graph。
- reroute provider/key。
- attempt result classification。

### 9.2 与控制层边界

- Routing 负责选谁。
- L2 Attempt Control 负责这个 attempt 能不能打。
- L3 Runtime Health 负责谁暂时不该选。
- L5 Settlement 负责打完怎么算。

不要让 executor 同时散落 provider gate、provider CC、CB probe、cooling、fallback 判断。

### 9.3 fallback 语义

需要明确哪些错误允许 fallback：

- provider 429：可 fallback，并触发 cooling/health 记录。
- provider 5xx：可 fallback，并触发 CB。
- network/transient：可 fallback。
- auth invalid key：可 fallback 到其他 key，并触发 auth_degraded。
- terminal client error：不可 fallback。
- content policy / request validation：不可 fallback。
- protocol/capability 不支持：由 planner 阶段处理。

## 10. L5：Settlement / Recovery Layer

### 10.1 职责

L5 负责所有资源生命周期的最终处理：

- request settlement。
- attempt settlement。
- TPM correction。
- Budget settle/rollback。
- CC release。
- CB probe release/result。
- crash 后 reconcile。
- janitor。

### 10.2 当前问题如何解决

#### TPM correction 过期 key

这是 RateLimit 与 Settlement 的边界问题。

修正原则：

- correction 不复活过期窗口 key。
- correction 不产生负 counter。
- correction 保留或对齐 TTL。
- correction 失败可观测，可按策略 reconcile。

#### Budget accounting

Budget 属于 Accounting Domain，不应只是 provider gate 的一个普通 entry。

要求：

- pending 预占。
- 成功后 pending -> settled。
- 失败后 pending rollback。
- 幂等 settle。
- 可 audit。
- 可 reconcile。

#### CC release

所有 CC 属于 Concurrency Domain：

- request-level CC 在 request end release。
- attempt-level CC 在 attempt end release。
- release 使用独立 background timeout。
- release 失败由 lease TTL + janitor 补偿。

### 10.3 Reconcile Contract

不是所有资源都用同一个 ledger，但所有产生副作用的资源必须声明恢复方式：

| 资源 | 恢复方式 |
|---|---|
| CC | lease TTL + janitor drift correction |
| Budget | accounting ledger + idempotent settle/rollback |
| TPM correction | safe correction + skip expired + metrics |
| CB probe | probe lease TTL |
| Cooling | Redis TTL 自恢复 |
| AuthDegraded | marker TTL/refresh/admin clear |

## 11. 问题域与解决思路映射

| 问题域 | 示例 | 本质 | 合理解法 |
|---|---|---|---|
| Rate Limiting | RPM、TPM-as-rate | traffic shaping | sliding window/token bucket、统一 key/time |
| Concurrency | tenant/provider/key CC | resource lease | lease、heartbeat、janitor |
| Accounting | Budget、token cost | 成本/结算 | pending/settled、ledger、audit、reconcile |
| Runtime Health | CB、Cooling、AuthDegraded | suppression | local state、Redis mirror、TTL、evidence |
| Routing/Fallback | fallback、reroute、binding | 路由决策 | planner、fallback graph、error classification |
| Business Policy | fail-open/closed、disclosure | 商业取舍 | policy 化、admin 可配置、默认策略 |

## 12. 需要拉通的横切能力

### 12.1 Redis Key 规范

统一：

- namespace。
- family。
- scope。
- metric。
- window。
- hash tag。
- TTL。

禁止业务代码到处拼 key。

### 12.2 Failure Policy

统一表达：

```yaml
failure_policy:
  redis_timeout: fail_open
  redis_unavailable: fail_closed
  rollback_failed: reconcile
  settlement_failed: reconcile
```

不同 domain 可以有不同默认策略。

建议默认：

| 控制项 | 默认策略 |
|---|---|
| provider budget | fail-closed |
| provider TPM | fail-closed 或 conservative fail-closed |
| provider RPM | fail-closed 或 configurable |
| provider CC | fail-closed |
| tenant RPM | configurable，默认偏 fail-open |
| tenant TPM | configurable，取决于计费模型 |
| cooling | fail-open |
| CB mirror write | retry + alert |
| auth_degraded read | local fallback |

### 12.3 Observability / Evidence

统一事件字段：

```json
{
  "stage": "attempt_control",
  "component": "provider_tpm",
  "policy_id": "...",
  "decision": "reject",
  "basis": "limit_exceeded",
  "scope": "provider",
  "scope_id": "openai",
  "metric": "tpm",
  "current": 99000,
  "limit": 100000,
  "failure_policy": "fail_closed",
  "evidence": {}
}
```

无论是 limit reject、CB skip、cooling skip、budget reject，都要能解释原因。

### 12.4 Request / Attempt 生命周期

必须明确每个资源属于哪个生命周期：

| 资源 | 生命周期 |
|---|---|
| tenant RPM | request/window |
| tenant TPM | request/window + correction |
| tenant CC | request |
| provider RPM | attempt/window |
| provider TPM | attempt/window + correction |
| provider CC | attempt |
| provider-key CC | attempt |
| budget | attempt reserve + request/attempt settle |
| CB probe | attempt/probe |
| cooling | health TTL |
| auth_degraded | health marker |

### 12.5 Contract Test

所有控制组件必须通过契约测试：

- 有副作用必须有 owner。
- reservation 必须声明 lifecycle。
- failure policy 必须明确。
- Redis key 必须来自 KeyBuilder。
- CC 必须有 lease key。
- attempt reservation 必须有 attempt_id。
- rollback/settlement 必须幂等或声明不可回滚语义。

## 13. 分阶段落地计划

### Phase 1：划清边界和契约

产出：

- Request Control / Attempt Control / Runtime Health / Settlement / Business Policy 边界文档。
- KeyBuilder 接口。
- FailurePolicy 模型。
- Reservation lifecycle 模型。
- Decision/Evidence 事件规范。

### Phase 2：优先改 Attempt Control

优先处理当前风险最大的 provider 侧：

- provider gate partial reservation 泄漏。
- provider RPM/TPM fixed window。
- provider budget 从普通 gate entry 中独立出来。
- provider CC/provider-key CC 统一 attempt lifecycle。

目标：

- attempt 内部要么全过，要么回滚本 attempt 内副作用。
- provider 成本保护默认 fail-closed。

### Phase 3：独立 Accounting Domain

将 Budget 与 token cost settlement 独立治理：

- pending/settled。
- idempotent settle/rollback。
- audit event。
- reconcile。

目标：

- 不多扣。
- 可对账。
- crash 后可恢复。

### Phase 4：收敛 Concurrency Domain

- 生产禁用 plain Acquire/Release。
- tenant/provider/provider-key/CB-probe 使用 lease primitive。
- 统一 heartbeat。
- 统一 janitor/drift metrics。

### Phase 5：Health Control 统一查询

- CB、Cooling、AuthDegraded、ManualDisabled 保留各自状态机。
- 对 planner/executor 暴露统一 suppression 查询。
- CB half-open probe 改为 Redis global lease。
- last failure evidence 写 Redis。

### Phase 6：Business Policy 配置化

- fail-open/fail-closed 从代码分支中抽出。
- admin/publisher 支持 failure policy。
- gateway 按 policy 执行。
- 对外 disclosure 与内部 evidence 解耦。

### Phase 7：admin / publisher 收敛

- admin 配业务语义，不配 Redis key。
- publisher 编译 runtime policy。
- gateway 只执行 runtime view。
- policy version 与兼容性校验。

## 14. 改造质量保障

### 14.1 单元测试

按问题域覆盖：

- RateLimit：窗口边界、Redis TIME、reject 不 increment、clock skew。
- Concurrency：lease acquire/release、heartbeat、TTL、janitor。
- Accounting：pending/settled、幂等、crash replay。
- Runtime Health：CB open/half-open/close、cooling TTL、auth_degraded refresh。
- Routing：fallback eligibility、attempt classification。

### 14.2 集成测试

覆盖跨层行为：

- L1 pass，L2 reject，fallback success。
- L2 provider budget pass，provider TPM reject，budget rollback。
- attempt 未发出时 rollback attempt reservation。
- attempt 发出后 429，触发 cooling/CB/fallback。
- SSE stream_mid 断开，TPM/Budget settlement 正确。
- 多实例 half-open probe 不超过全局上限。

### 14.3 分布式测试

必须模拟：

- 两个 gateway 共享 Redis。
- Redis Cluster CROSSSLOT。
- Pub/Sub 丢消息后 snapshot 恢复。
- gateway clock skew。
- Redis timeout/unavailable。
- 进程 crash 后 janitor reconcile。

### 14.4 运行时自检

启动时检查：

- 是否仍使用 plain CC limiter。
- policy 是否缺 failure policy。
- Redis key 是否缺 hash tag。
- provider TPM 是否仍使用 fixed window。
- CB probe 是否开启 global lease。
- publisher policy version 是否兼容。

严重问题应 fail fast。

## 15. admin / publisher / gateway 职责边界

### 15.1 admin

admin 维护业务语义：

- 限多少。
- 限谁。
- 什么窗口。
- Redis 异常时保护谁。
- 是否允许 fallback。
- 对外错误码/消息。
- 熔断和恢复参数。

admin 不维护：

- Redis key。
- hash tag。
- Lua 参数。
- window id。
- pending/settled key。
- lease key。

### 15.2 publisher

publisher 负责配置编译：

- admin 配置 -> runtime policy。
- policy id。
- key template。
- 默认 failure policy。
- version compatibility。
- snapshot 发布。

### 15.3 gateway

gateway 负责运行时执行：

- 加载 runtime snapshot。
- 执行各层控制。
- 执行 settlement/reconcile。
- 输出事件和指标。
- 屏蔽上游细节。
- 保护平台成本和上游稳定性。

## 16. 总结

当前熔断、降级、限流、预算、并发控制的问题，不能简单理解为“需要一个统一引擎”。真正的问题是边界不清、生命周期不清、failure policy 不清、副作用 owner 不清。

合理的重构方向是分层分治：

- RateLimit 用适合 traffic shaping 的算法解决。
- CC 用 lease/semaphore 解决。
- Budget 用 accounting ledger 解决。
- CB/Cooling/AuthDegraded 用 runtime health/suppression 解决。
- Fallback 用 routing policy 解决。
- failure policy/disclosure/cost guardrail 用 business policy 解决。

同时在以下横切能力上拉通：

- Runtime policy。
- Redis key builder。
- failure policy。
- request/attempt lifecycle。
- decision/evidence。
- reconcile contract。
- contract tests。

这样既能解决当前 provider gate 泄漏、TPM correction、provider fixed window、CC plain path、CB probe 放大等具体问题，也不会因为过度统一阻碍后续架构和业务演进。

## 17. 质量门禁与架构约束

上一章“改造质量保障”主要描述需要覆盖哪些测试场景。本章进一步明确哪些规则必须成为 CI、contract test、review checklist 或启动自检中的硬约束，避免后续又通过局部改造把控制逻辑散落回热链路。

### 17.1 架构约束原则

质量保障不能只依赖人工 review。凡是已经明确的架构边界，都应该尽量固化为代码接口、contract test、lint 规则、启动自检或 CI 门禁。

核心原则：

- 禁止新增隐式副作用。
- 禁止新增无 owner 的 Redis 状态。
- 禁止绕过统一 key builder 手写 Redis key。
- 禁止在 executor 中继续堆叠 provider gate / CC / CB / cooling 逻辑。
- 禁止生产路径使用非 lease 的 CC。
- 禁止新增 policy 时缺失 failure policy。
- 禁止新增控制组件时没有分布式测试和异常路径测试。

### 17.2 必须强制的代码约束

#### 17.2.1 Redis key 必须来自 KeyBuilder

所有新增 Redis key 必须通过 RuntimeKeyBuilder 或明确归属的 key builder 生成。

禁止在热链路中直接拼接类似：

```go
"gw2:rl:" + scope + ":" + id + ":rpm:1m:" + window
```

例外情况必须满足：

- key 只用于测试；或
- key 是已有历史存量路径；或
- 代码中明确标注 owner、TTL、Cluster hash tag、迁移计划。

门禁建议：

- CI 中增加静态扫描，检测新增 `gw:` / `gw2:` 字符串拼接。
- 对允许的历史存量 key 建白名单。
- 新增 key family 必须补 key builder 单测。

#### 17.2.2 所有 CC 必须 lease-only

生产路径禁止使用 plain `INCR/DECR` 实现并发控制。

要求：

- CC acquire 必须创建 lease key。
- CC release 必须按 lease idempotent release。
- 长请求/SSE 必须 heartbeat。
- release 失败必须可由 janitor 修复。

门禁建议：

- 启动时检查注入的 CC limiter 是否实现 lease 能力。
- contract test 覆盖 acquire/release/heartbeat/janitor。
- review checklist 中禁止新增 `ConcurrencyLimiter.Acquire` plain path 调用。

#### 17.2.3 有副作用必须有 owner 和 lifecycle

任何控制组件如果执行 Redis mutation，例如：

- `INCR/INCRBY`。
- `SET lease`。
- `pending += amount`。
- `probe acquire`。

必须声明：

- owner：由哪一层负责释放/回滚/结算。
- lifecycle：request、attempt、window、probe、health TTL。
- failure policy：失败时 fail-open、fail-closed、rollback、reconcile。
- reconcile strategy：如果进程崩溃或 Redis 失败如何恢复。

门禁建议：

- 新增 control component 必须提供 lifecycle 文档。
- contract test 中校验 pass 后是否产生对应 reservation 或显式标记不可回滚。
- 对不可回滚资源必须说明业务含义，例如“RPM 代表请求尝试，reject 后仍计数”。

#### 17.2.4 attempt reservation 必须绑定 attempt_id

provider 维度控制属于 attempt 生命周期，必须绑定 attempt_id。

包括：

- provider RPM。
- provider TPM。
- upstream key RPM/TPM。
- provider CC。
- provider-key CC。
- provider budget reservation。
- CB probe lease。

原因：fallback/reroute 会产生多个 attempt。如果 attempt reservation 不绑定 attempt_id，后续 settlement、rollback、event attribution 都会混乱。

门禁建议：

- AttemptControlResult 中的 reservation 必须包含 attempt_id。
- fallback 集成测试必须验证 attempt1 的 reservation 不污染 attempt2。

#### 17.2.5 failure policy 必须显式

新增 policy 或控制项必须声明 Redis 异常、rollback 异常、settlement 异常下的处理方式。

最低要求：

```yaml
failure_policy:
  redis_timeout: fail_open | fail_closed | local_fallback
  redis_unavailable: fail_open | fail_closed | local_fallback
  rollback_failed: reconcile | ignore_with_metric
  settlement_failed: reconcile | fail_closed
```

默认策略可以由 domain 决定，但不能散落在代码里。

门禁建议：

- publisher 输出 runtime policy 时补齐默认 failure policy。
- gateway 加载 snapshot 时校验 failure policy 完整性。
- 缺失关键策略时启动失败或拒绝该 policy。

#### 17.2.6 provider 成本保护默认 fail-closed

与平台成本和上游额度直接相关的控制项，默认应偏 fail-closed：

- provider budget。
- provider TPM。
- provider CC。
- provider-key CC。

如需 fail-open，必须显式配置并说明业务原因，例如企业客户可用性优先、短时 Redis 降级策略等。

门禁建议：

- policy validation 中校验 provider 成本保护类控制项默认值。
- fail-open 配置必须进入审计事件。

#### 17.2.7 Budget 不允许作为普通 rate-limit entry 处理

Budget 属于 Accounting Domain，不是普通 RPM/TPM 限流。

要求：

- 必须有 pending/settled 语义。
- 必须幂等 settle/rollback。
- 必须可 audit。
- 必须可 reconcile。

禁止只通过一个通用 gate entry 做 `pending += estimated`，但没有 accounting owner。

#### 17.2.8 CB/Cooling/AuthDegraded 不强行统一状态机

Runtime Health 层可以统一 suppression 查询和 evidence，但不能强行把 CB、Cooling、AuthDegraded 合并成同一个状态机。

要求：

- 各自保留适合自己的恢复方式。
- 对 planner/executor 暴露统一查询。
- 对 admin/debug 暴露统一 evidence。
- CB half-open probe 必须使用全局 probe lease。

### 17.3 必须强制的测试门禁

#### 17.3.1 Contract Test

每个新增 control component 必须通过 contract test：

- pass 后副作用是否有 owner。
- reject 是否正确处理本层已产生副作用。
- Redis error 是否按 failure policy 处理。
- reservation lifecycle 是否完整。
- rollback/settlement 是否幂等。
- evidence 是否包含定位字段。

#### 17.3.2 Distributed Test

涉及 Redis 状态的控制组件必须有分布式测试，至少覆盖：

- 两个 gateway 实例共享 Redis。
- Redis Cluster hash slot。
- clock skew。
- Redis timeout/unavailable。
- Pub/Sub 丢消息后 snapshot 恢复。
- 进程 crash 后 janitor/reconcile。

#### 17.3.3 Fallback / Attempt 生命周期测试

涉及 attempt 级控制的组件必须覆盖：

- attempt1 产生 reservation 后被 reject，reservation rollback。
- attempt1 发到上游失败，attempt2 成功。
- attempt1 的 provider reservation 不污染 attempt2。
- 所有 attempt 都失败时，request-level settlement 正确。

#### 17.3.4 SSE / 长请求测试

涉及 CC、TPM、Budget 的组件必须覆盖 SSE/长请求：

- 请求时间超过 lease TTL。
- heartbeat 连续失败。
- stream_start disconnect。
- stream_mid disconnect。
- token source 为 estimated/actual 时的 settlement 差异。
- TPM correction 不复活过期窗口 key。

### 17.4 CI 门禁建议

建议新增 CI job：

```text
control-contract-tests
redis-single-node-integration
redis-cluster-integration
control-distributed-tests
control-chaos-tests
key-builder-static-check
failure-policy-validation
```

最低进入主干要求：

- 单元测试通过。
- contract test 通过。
- Redis single-node integration 通过。
- 涉及 Redis Cluster key 的改动必须跑 Redis Cluster integration。
- 涉及 attempt lifecycle 的改动必须跑 fallback/attempt integration。
- 涉及 SSE 的改动必须跑 streaming settlement 测试。

### 17.5 Review Checklist

涉及本方案范围的 PR，review 时必须回答：

1. 这个改动属于哪个问题域：RateLimit、Concurrency、Accounting、RuntimeHealth、Routing、BusinessPolicy？
2. 这个控制项的生命周期是什么：request、attempt、window、probe、health TTL？
3. 是否产生 Redis 副作用？如果是，owner 是谁？
4. reject/error 时已产生的副作用如何处理？
5. Redis timeout/unavailable 时按什么 failure policy？
6. Redis key 是否来自 KeyBuilder？Cluster hash tag 是否正确？
7. 是否影响 fallback/reroute？是否有 attempt_id？
8. 是否影响 SSE/长请求？lease/correction 是否安全？
9. 是否新增对外错误码/消息？是否符合 disclosure policy？
10. 是否补齐 contract/distributed/chaos 测试？

### 17.6 启动自检

gateway 启动或 runtime snapshot reload 时应执行自检：

- policy 是否缺 failure policy。
- key template 是否缺 hash tag。
- provider 成本保护类策略是否错误配置为 fail-open。
- CC limiter 是否非 lease。
- CB probe global lease 是否未启用。
- runtime policy version 是否与 gateway 兼容。
- Budget policy 是否缺 settlement rule。
- Attempt policy 是否缺 lifecycle。

严重问题处理策略：

- 启动期：fail fast。
- reload 期：拒绝新 snapshot，继续使用上一版有效 snapshot，并发出告警。

### 17.7 质量目标

改造完成后，应达到以下质量目标：

- 新增控制项不需要改 executor 主流程。
- 新增 Redis key 不会绕过 key builder。
- 新增 CC 不可能走 plain INCR/DECR。
- 新增 provider 成本保护项默认不会 fail-open。
- 任意 attempt reject 都能说明已产生副作用如何处理。
- 任意 request/attempt 结束都能定位 settlement owner。
- 分布式部署下 probe、CC、provider 成本保护具有明确一致性模型。

## 18. 影响范围分析

本次改造不是单点 bugfix，而是对网关热链路控制能力的分层治理。因此影响范围需要从 gateway、publisher、admin、Redis 数据、事件观测、测试发布等多个维度评估。

### 18.1 Gateway 代码影响

#### 18.1.1 `internal/auth`

影响内容：

- request-level RPM/TPM/CC 的归属需要明确为 Request Control Layer。
- rate-limit evaluator 当前 sliding window 逻辑可以保留，但需要纳入统一 key builder、failure policy、decision/evidence 规范。
- concurrency evaluator 当前已要求 lease limiter，方向正确，但需要与全局 CC lease-only 约束对齐。
- policy decision 需要补充 lifecycle、failure policy、owner 信息。

主要风险：

- 迁移过程中不能改变现有租户/Key 限流语义。
- request-level policy 不应因为 provider fallback 被重复扣。
- auth 侧 reject 与 attempt 侧 reject 的错误码、事件 stage 不能混淆。

#### 18.1.2 `internal/providerctl`

影响内容：

- CombinedProviderGate 是优先改造对象。
- provider RPM/TPM/Budget 需要从“单个 combined gate”拆分为 Attempt Control 语义。
- provider budget 不应再只是普通 gate entry，需要归入 Accounting Domain。
- provider RPM/TPM fixed window 需要迁移到统一 Rate Limiting Domain。

主要风险：

- 当前 provider gate 的 partial reservation 泄漏必须优先解决。
- 迁移期间要避免 provider 成本保护短暂失效。
- Redis Cluster 兼容不能回退。

#### 18.1.3 `internal/dispatch`

影响内容：

- executor 中当前散落的 provider CC、provider-key CC、CB probe、cooling 检查需要逐步迁移到 Attempt Control / Runtime Health 层。
- dispatcher finalizer 中的 release/settle/correct 需要向 Settlement/Recovery 层收敛。
- postProcess 中的 TPM correction 需要变成 settlement 的一部分，而不是普通异步附加逻辑。

主要风险：

- executor 是热链路核心，不能一次性大改。
- attempt 生命周期必须保持清晰：attempt 未发出、attempt 已发出、stream 中断、fallback 继续等路径要区分。
- postProcess 异步化不能丢失 settlement 可靠性。

#### 18.1.4 `internal/runtime`

影响内容：

- ScopedCB、KeyCooling、AuthHealth 需要统一对外暴露 HealthSuppression 查询与 evidence。
- CB 本地状态机可以保留，但 half-open probe 需要全局 Redis lease。
- health state mirror 需要补充 last failure evidence，便于跨节点排障。
- Pub/Sub + snapshot 的最终一致模型需要明确化，并补充指标。

主要风险：

- 不应把 CB、Cooling、AuthDegraded 强行合并状态机。
- 迁移时 planner/executor 对健康状态的判断不能出现双重过滤或漏过滤。
- 多实例 half-open probe 不能继续被放大。

#### 18.1.5 `internal/response`

影响内容：

- TPMCorrector 需要调整为 settlement-aware 的 safe correction。
- correction 必须避免复活过期窗口 key、产生负数 counter、产生无 TTL key。
- correction 失败需要输出指标和 evidence。

主要风险：

- 长 SSE、慢请求、异步 finalize 场景下窗口 key 可能已过期。
- 不能因为修正 TPM 而破坏 provider/token 成本统计。

#### 18.1.6 `internal/model`

影响内容：

- 需要补充或调整 reservation、decision、failure policy、health suppression、lifecycle 等模型。
- RequestContext 可能需要区分 request-level reservation 与 attempt-level reservation。
- 事件模型需要承载更多 control evidence。

主要风险：

- RequestContext 已经承载较多热链路字段，继续堆字段会增加复杂度。
- 建议将控制层运行时结果用明确结构聚合，而不是继续平铺字段。

#### 18.1.7 `cmd/gateway` wiring

影响内容：

- wiring 需要注入 KeyBuilder、FailurePolicyResolver、Control layers、Settlement handlers。
- 启动自检需要在 wiring 完成后执行。
- runtime snapshot reload 需要支持 validation，失败时拒绝新 snapshot 并保留旧 snapshot。

主要风险：

- wiring 复杂度上升。
- 需要保证 reload 原子性，避免半更新状态进入热链路。

### 18.2 Publisher 影响

publisher 需要从“下发可用 runtime 数据”进一步承担“控制策略编译”职责。

影响内容：

- 输出 request policy 与 attempt policy 的分层信息。
- 输出 policy lifecycle：request、attempt、window、probe、health TTL。
- 输出 failure policy，或补齐默认 failure policy。
- 输出 key template，而不是下发短生命周期物化 key。
- 输出 policy version 与 gateway compatibility 信息。
- 对 provider 成本保护类策略执行默认 fail-closed 校验。

主要风险：

- publisher 与 gateway schema 需要版本匹配。
- 新分支改造期间，publisher 输出与 gateway runtime schema 不一致会导致启动或 reload 失败。
- key template 变更可能影响 Redis key namespace 和清理策略。

建议：

- runtime snapshot 增加 `control_schema_version`。
- gateway 声明本分支支持的 schema version。
- publisher 在发布前做 schema match check。
- 关键策略缺失时不要静默补默认后发布，应直接阻断发布并提示配置问题。

### 18.3 Admin 影响

admin 不应该暴露底层 Redis key 或 Lua 细节，但需要提供更清晰的业务配置与解释能力。

影响内容：

- 配置项从底层 key/窗口细节转向业务语义：限制谁、限制多少、什么窗口、异常时保护谁。
- 新增 failure policy 配置或展示：Redis 异常时 fail-open/fail-closed/local fallback。
- 新增 control domain 展示：RateLimit、Concurrency、Accounting、RuntimeHealth、Routing、BusinessPolicy。
- 新增 policy lifecycle 展示：request、attempt、window、probe、health TTL。
- 增加发布前预览：admin 配置会编译成哪些 runtime policy。
- 增加风险提示：provider 成本保护策略配置为 fail-open 时必须提示或审批。

主要风险：

- 如果把底层概念直接暴露给运营，会增加配置复杂度。
- 如果完全隐藏 failure policy，运营无法理解 Redis 故障时为什么拒绝或放行。

建议：

- 普通运营视图只展示业务配置。
- 高级/平台视图展示 failure policy、lifecycle、compiled policy preview。
- 对危险配置增加二次确认和审计。

### 18.4 Redis 数据与 Key 空间影响

影响内容：

- rate-limit key 需要统一命名和 hash tag。
- provider fixed window key 迁移到 sliding window/token bucket key。
- CC count/lease key 需要统一 lease-only 规范。
- Budget pending/settled key 需要归属 Accounting Domain。
- CB state key 需要补充 evidence/probe key。
- Health suppression 可能新增统一 evidence key 或 index。

主要风险：

- key namespace 变更后，如果代码回滚，旧版本必须不受新 key 残留影响。
- Redis Cluster hash tag 变更可能导致 CROSSSLOT 或数据迁移成本。
- TTL 规则改变可能造成历史 key 残留或提前过期。

建议：

- 新 key namespace 与历史 key 明确区分，避免同一真实资源被两套 key 同时计数。
- 在新分支测试环境完成 Redis key 验证，不在生产热链路做双写或旁路验证。
- 提供历史 key 与新 key 的清理脚本、安全 TTL 和回滚后残留 key 处理说明。
- Redis key 变更必须有 migration checklist。

### 18.5 请求行为影响

可能变化：

- provider RPM/TPM 从 fixed window 迁到 sliding window 后，边界突刺会减少，但临界窗口的放行/拒绝结果可能变化。
- provider 成本保护默认 fail-closed 后，Redis 故障时可能比过去更保守。
- provider gate partial reject 修复后，部分过去被污染的计数不再发生。
- CB half-open probe 改全局 lease 后，多实例恢复探测会更少、更稳定。
- attempt-level rollback 更严格后，未发到上游的 attempt 不再污染 provider 计数。

需要关注：

- 客户感知的 429/503 比例是否变化。
- fallback 成功率是否变化。
- provider 侧真实请求量是否下降。
- Redis 异常期间请求成功率是否变化。

### 18.6 对外错误码与消息影响

影响内容：

- 不同控制域需要有清晰但不泄露上游商业细节的错误码。
- request-level reject 与 attempt-level provider reject 要区分内部 evidence，但对外不一定暴露 provider/key 信息。
- provider 成本保护类 reject 不应暴露 provider quota、key id、内部 Redis key。
- CB/cooling/auth_degraded 对外错误应符合 disclosure policy。

建议：

- 对外错误保持抽象：rate_limited、temporarily_unavailable、capacity_limited、service_unavailable。
- 内部事件保留详细 evidence：policy_id、scope、scope_id、current、limit、provider、upstream_key_id。
- 文档中同步更新错误码映射和屏蔽策略。

### 18.7 事件、指标与排障影响

影响内容：

- 新增或标准化 control decision event。
- 新增 reservation/rollback/settlement/reconcile 指标。
- 新增 failure policy 命中指标。
- 新增 Redis key/evidence 关联字段。
- RuntimeHealth suppression 需要统一 evidence 输出。

建议新增指标：

- `control_decision_total{layer,component,decision}`
- `control_fail_open_total{component,reason}`
- `control_fail_closed_total{component,reason}`
- `reservation_created_total{type,lifecycle}`
- `reservation_rollback_total{type,result}`
- `settlement_applied_total{type,result}`
- `reconcile_applied_total{type,result}`
- `cb_probe_global_reject_total{scope}`
- `tpm_correction_skipped_total{reason}`

排障影响：

- 以前需要 grep 多个模块日志；改造后应能通过 request_id 查到 request control、attempt control、health suppression、settlement 的完整链路。
- admin/debug 应能解释“为什么这个 key/provider/model 被跳过”。

### 18.8 测试影响

需要新增或调整测试层级：

- domain unit tests。
- contract tests。
- Redis single-node integration。
- Redis Cluster integration。
- distributed multi-gateway tests。
- fallback/attempt lifecycle tests。
- SSE/long request settlement tests。
- chaos/reconcile tests。

现有测试影响：

- provider gate 测试需要从 combined gate 迁移到 Attempt Control 语义。
- auth policy 测试需要补 failure policy 和 lifecycle。
- dispatch/executor 测试需要减少对内部散落控制逻辑的假设。
- runtime CB 测试需要补 global probe lease。

### 18.9 发布与迁移影响

本次改造明确采用新分支方式推进，不在主干或生产代码中长期保留新旧双轨、灰度开关或运行时切换分支。回滚策略以代码回滚为主，而不是在业务代码中到处埋兼容开关。

推荐策略：

1. 新分支完成分层改造与测试用例先行落地。
2. 在独立环境完成单元、集成、分布式、Redis Cluster、SSE、chaos/reconcile 测试。
3. 合并前通过代码评审和架构约束检查，确认旧路径已被明确替换或删除。
4. 发布后如发现严重问题，直接回滚到上一稳定代码版本。
5. 回滚后保留 Redis TTL 自然过期和必要的清理脚本，不通过运行时双轨逻辑做长期兼容。

关键要求：

- 不做 Big Bang 到主干：大改在新分支完成，主干保持稳定。
- 不在热链路引入大量新旧路径判断。
- 不允许新旧逻辑同时写同一真实 Redis 资源，避免重复扣减。
- 如确实需要验证差异，使用离线测试、集成测试或临时工具，不进入生产热链路。
- Redis key namespace 迁移要有清理计划，但不要为了回滚在代码里长期维护两套读写路径。

### 18.10 运维与 SRE 影响

SRE 需要新增关注：

- Redis 控制面延迟。
- fail-open/fail-closed 命中率。
- provider 成本保护 reject 数。
- reservation rollback/reconcile 积压。
- CC lease drift。
- CB probe global reject。
- health suppression 数量与 TTL。
- policy snapshot validation 失败。

需要新增 runbook：

- Redis 故障时各控制域行为。
- provider 成本保护触发排查。
- reservation/reconcile 积压排查。
- CB/cooling/auth_degraded suppression 排查。
- policy reload 被拒绝排查。

### 18.11 数据迁移与代码回滚影响

本次改造不要求生产代码长期兼容两套控制模型。需要控制的是数据迁移和代码回滚后的安全性。

数据迁移要求：

- 新分支如引入新 Redis key namespace，需要明确 TTL、owner 和清理脚本。
- 不允许新旧代码同时写同一真实计数资源。
- Budget/accounting 类数据迁移必须有 reconciliation 方案，不能简单删除。
- Redis key 变更必须能在回滚后安全遗留，即旧版本不依赖这些新 key，新 key 可通过 TTL 或清理脚本退出。

代码回滚策略：

- 线上严重问题直接回滚到上一稳定代码版本。
- 回滚不依赖业务代码中的 enforce 开关。
- 回滚前后需要确认 in-flight 请求的最长生命周期、lease TTL、finalize TTL。
- 如新版本已写入 accounting 类数据，回滚前必须执行或安排 reconciliation。
- 清理新 key 应延迟到最大请求生命周期 + lease TTL + finalize TTL 之后。

### 18.12 影响范围总结

| 维度 | 影响程度 | 说明 |
|---|---:|---|
| Gateway 热链路 | 高 | provider gate、executor、finalizer、runtime health 都会受影响 |
| Publisher | 中高 | 需要输出分层 policy、failure policy、key template、version |
| Admin | 中 | 配置语义更清晰，但需要新增高级策略展示/校验 |
| Redis 数据 | 高 | key namespace、hash tag、TTL、lease、budget、CB evidence 都会变化 |
| 事件与指标 | 中高 | 需要标准化 decision/evidence/settlement/reconcile 观测 |
| 测试体系 | 高 | 必须补 contract、distributed、cluster、chaos 测试 |
| 发布运维 | 高 | 新分支发布、代码回滚、Redis 清理、runbook |
| 对外 API | 低中 | 响应结构应尽量稳定，但错误码/429/503 比例可能变化 |

## 19. 测试用例先行设计

本次改造必须采用“测试用例先行”的方式推进。原因是控制链路涉及请求热路径、分布式 Redis 状态、fallback、SSE、settlement、reconcile、failure policy 等多个维度，如果先写实现再补测试，很容易让代码按局部理解生长，最终偏离架构边界。

要求：

> 每个改动点在编码前，必须先提交测试用例设计，并优先落地测试代码。实现代码只有在测试用例明确后才允许进入开发。

测试用例不只验证 happy path，还必须覆盖边界、异常、分布式、代码回滚后的数据安全、观测等场景。

### 19.1 测试先行原则

#### 19.1.1 每个改动点必须有测试矩阵

每个改动点至少输出：

- 改动目标。
- 影响层级。
- 正常场景。
- 边界场景。
- 异常场景。
- 分布式场景。
- 代码回滚后的数据安全场景。
- 观测/evidence 验证。

示例格式：

```text
改动点：provider TPM fixed window -> sliding window
影响层级：L2 Attempt Control / Rate Limiting Domain
测试类型：unit / integration / distributed / regression
正常场景：窗口内未超限 pass
边界场景：窗口边界突刺、estimated token 等于 limit
异常场景：Redis timeout、Redis MOVED/CROSSSLOT
分布式场景：两个 gateway 共享 Redis，clock skew
回滚场景：代码回滚后新 key 不影响旧版本，必要数据可通过 TTL/清理脚本退出
观测验证：decision event 包含 current/limit/window/policy_id
```

#### 19.1.2 先提交失败测试，再提交实现

推荐流程：

1. 新增测试用例，确认在当前代码下失败或标记为 pending。
2. 评审测试用例是否覆盖目标行为。
3. 再写实现。
4. 实现通过测试。
5. 补充必要的 metrics、事件和回归验证。

#### 19.1.3 测试名称必须表达业务语义

测试名不能只写实现细节，应表达业务行为。

推荐：

```go
TestAttemptControl_ProviderBudgetReservedThenTPMReject_RollsBackBudget
TestTPMCorrection_WindowExpired_DoesNotRecreateCounter
TestCBProbe_TwoGateways_GlobalProbeLimitNotExceeded
```

不推荐：

```go
TestLuaReturn0
TestCombinedGateCase2
TestRedisMock
```

### 19.2 测试分层

#### 19.2.1 Unit Test

验证单个 domain 或组件的纯逻辑：

- key builder。
- failure policy resolver。
- rate-limit Lua result parser。
- lifecycle classification。
- decision/evidence construction。

#### 19.2.2 Contract Test

验证所有控制组件必须满足的架构契约：

- 有副作用必须有 owner/lifecycle。
- Redis error 必须按 failure policy 处理。
- attempt-level reservation 必须携带 attempt_id。
- CC 必须 lease-only。
- provider cost guardrail 默认 fail-closed。

#### 19.2.3 Integration Test

验证单进程完整链路：

- Request Control + Planner + Attempt Control + Executor + Settlement。
- fallback 多 attempt 生命周期。
- request/attempt settlement 归属。

#### 19.2.4 Distributed Test

验证多 gateway 共享 Redis：

- 分布式 RPM/TPM。
- 分布式 CC lease。
- CB global probe。
- Pub/Sub 丢消息后的 snapshot 恢复。

#### 19.2.5 Chaos / Recovery Test

验证崩溃、超时、重放、幂等：

- admission 后进程崩溃。
- settlement 中途崩溃。
- Redis timeout。
- janitor replay。
- duplicate finalize。

#### 19.2.6 Release / Rollback Safety Test

验证新分支发布和代码回滚后的数据安全，不要求生产代码保留双轨逻辑：

- 新 key 具备 TTL 或清理脚本。
- 回滚到旧代码后，旧代码不读取或误用新 key。
- 新版本已写入的 lease/budget/settlement 数据有明确收敛方式。
- 回滚前后的 in-flight 请求不会重复 release/settle。
- 发布包不包含长期新旧路径热链路分支。

### 19.3 关键改动点测试用例设计

#### 19.3.1 KeyBuilder 与 Redis Cluster

目标：所有新增 Redis key 由 KeyBuilder 生成，并满足 Redis Cluster 约束。

正常场景：

- rate-limit key 包含 namespace、scope、metric、window。
- CC count key 与 lease key 使用相同 hash tag。
- budget pending/settled key 按 policy/period 生成。
- CB state/probe/evidence key 可按 scope/scopeID 生成。

边界场景：

- scope_id 为空时拒绝生成或返回明确错误。
- scope_id 包含冒号、斜杠、特殊字符时 key 稳定。
- 已带 hash tag 的 key 不重复注入。
- window id 为空或非法时处理明确。

异常场景：

- 不支持的 metric。
- 不支持的 lifecycle。
- key template 缺 required placeholder。

分布式/Cluster 场景：

- 同一 Lua 访问的多个 key 必须同 slot。
- 不同 policy key 不强行同 slot。
- Redis Cluster integration 中不出现 CROSSSLOT。

建议测试：

```go
TestKeyBuilder_RateLimitKeys_AreStableAndNamespaced
TestKeyBuilder_CCCountAndLeaseKeys_ShareHashSlot
TestKeyBuilder_BudgetPendingSettledKeys_ShareExpectedTag
TestKeyBuilder_RejectsMissingScopeID
TestKeyBuilder_DoesNotDoubleInjectHashTag
```

#### 19.3.2 FailurePolicy

目标：所有控制组件遇到 Redis 异常时行为由 failure policy 决定。

正常场景：

- provider budget Redis timeout -> fail-closed。
- tenant RPM Redis timeout -> 按配置 fail-open。
- cooling Redis read error -> local fallback / fail-open。
- CB mirror write error -> request 不失败，但产生 metric/alert。

边界场景：

- policy 未配置 failure policy 时使用 domain default。
- provider 成本保护类 policy 配置 fail-open 时产生审计事件。
- unknown error type 使用 default_error_action。

异常场景：

- failure policy 缺关键字段，snapshot validation 失败。
- gateway 不支持 policy 中声明的 action。

建议测试：

```go
TestFailurePolicy_ProviderBudgetRedisTimeout_FailClosed
TestFailurePolicy_TenantRPMRedisTimeout_UsesConfiguredFailOpen
TestFailurePolicy_MissingRequiredPolicy_RejectsSnapshot
TestFailurePolicy_ProviderCostFailOpen_EmitsAuditEvidence
```

#### 19.3.3 Provider Gate / Attempt Control Partial Rollback

目标：解决 provider gate 前序 entry 已扣减、后序 reject 后无法 rollback 的问题。

正常场景：

- provider budget pass、provider TPM pass、provider CC pass，attempt 允许发送。
- reservations 包含 budget、TPM、CC。

边界场景：

- provider budget pass 后 provider TPM reject，budget pending rollback。
- provider RPM pass 后 provider TPM reject，RPM 按声明语义 rollback 或明确保留。
- provider CC acquire 成功后 CB probe reject，provider CC release。
- estimated token 等于 limit 时 pass，limit+1 reject。

异常场景：

- rollback Redis error，写入 reconcile/pending ledger。
- entry pass 后进程 panic，janitor 可恢复。
- Redis Eval 返回未知格式，按 failure policy 处理。

fallback 场景：

- attempt1 provider control reject，不污染 attempt2。
- attempt1 发出后 429，attempt1 reservation 按 attempt result settle/correct，attempt2 重新 admission。

建议测试：

```go
TestAttemptControl_BudgetPassThenTPMReject_RollsBackBudget
TestAttemptControl_ProviderCCPassThenProbeReject_ReleasesCCLease
TestAttemptControl_Attempt1Reject_DoesNotPolluteAttempt2Reservations
TestAttemptControl_RollbackRedisError_WritesReconcileRecord
TestAttemptControl_EstimatedEqualsLimit_Passes
TestAttemptControl_EstimatedExceedsLimit_RejectsWithoutIncrement
```

#### 19.3.4 Provider RPM/TPM 算法迁移

目标：provider RPM/TPM 从 fixed window 迁移到 sliding window 或 token bucket，减少边界突刺和本机时钟偏差。

正常场景：

- 窗口内未超限 pass。
- 超过 limit reject。
- reject 不 increment。
- pass 返回 reservation/evidence。

边界场景：

- 窗口边界前后连续请求，不允许 fixed-window 2 倍突刺。
- previous window 有计数时按权重计算。
- incr 为 0、limit 为 0、limit 为负数。
- estimated tokens 非常大。

异常场景：

- Redis TIME 不可用或 Eval timeout。
- Redis Cluster MOVED/CROSSSLOT。
- Lua 返回异常格式。

分布式场景：

- 两个 gateway 节点同时请求，共享同一 Redis counter。
- 两个 gateway 本机时钟相差数秒，结果仍由统一时间源决定。

建议测试：

```go
TestProviderRateLimit_SlidingWindow_PreventsBoundaryDoubleBurst
TestProviderRateLimit_RejectDoesNotIncrement
TestProviderRateLimit_TwoGatewaysShareCounter
TestProviderRateLimit_ClockSkew_DoesNotSplitWindow
TestProviderRateLimit_RedisTimeout_UsesFailurePolicy
```

#### 19.3.5 TPM Correction

目标：TPM correction 安全处理 estimated 与 actual 的差异。

正常场景：

- actual > estimated，counter 增加 delta。
- actual < estimated，counter 减少 delta。
- actual == estimated，不操作。

边界场景：

- key 不存在时不复活窗口。
- negative delta 大于当前 counter 时 clamp 到 0。
- key 存在但 TTL 缺失时补齐或按策略处理。
- request duration 超过窗口 TTL。
- estimated 为 0 或 actual 为 0。

异常场景：

- Redis IncrBy/Eval 失败，输出 metric 并保留 reconcile 可能性。
- duplicate correction 不应重复应用。

SSE 场景：

- stream_start disconnect，无 actual token，rollback 或 skip。
- stream_mid disconnect，token source 为 estimated 时 rollback。
- stream_mid disconnect，已有 actual token 时按 actual settle。

建议测试：

```go
TestTPMCorrection_PositiveDelta_IncrementsExistingCounter
TestTPMCorrection_NegativeDelta_ClampsAtZero
TestTPMCorrection_WindowExpired_DoesNotRecreateCounter
TestTPMCorrection_MissingTTL_AlignsOrReportsMetric
TestTPMCorrection_DuplicateCorrection_IsIdempotent
TestTPMCorrection_StreamMidEstimated_RollsBackReservation
```

#### 19.3.6 Concurrency Lease

目标：所有生产 CC 使用 lease-only，覆盖 request-level、attempt-level、probe-level。

正常场景：

- acquire 成功创建 lease + count。
- release 成功删除 lease + decrement count。
- duplicate release 幂等。
- 长请求 heartbeat 续租。

边界场景：

- limit=0 表示不限制或禁用，语义必须明确。
- current == limit 时 reject。
- current == limit-1 时 pass。
- release 时 lease 不存在，不应 decrement。

异常场景：

- acquire Redis timeout 按 failure policy。
- release Redis timeout，janitor 后续修复。
- heartbeat 连续失败，lease 过期后 janitor 修复 count drift。

分布式场景：

- 两个 gateway 同时 acquire，总数不超过 limit。
- 一个 gateway crash 后，lease TTL 过期，janitor 修复。

建议测试：

```go
TestConcurrencyLease_AcquireRelease_Idempotent
TestConcurrencyLease_CurrentEqualsLimit_Rejects
TestConcurrencyLease_LongSSE_HeartbeatRenewsLease
TestConcurrencyLease_ReleaseMissingLease_DoesNotDecrement
TestConcurrencyLease_TwoGateways_EnforcesGlobalLimit
TestConcurrencyLease_CrashAfterAcquire_JanitorCorrectsDrift
```

#### 19.3.7 Budget / Accounting

目标：Budget 从普通 provider gate entry 中独立为 Accounting Domain，保证不多扣、可对账、可恢复。

正常场景：

- admission pending += estimated。
- success 后 pending -= estimated，settled += actual。
- failure before upstream 后 pending rollback。

边界场景：

- actual > estimated。
- actual < estimated。
- settled key TTL 与 pending key TTL 对齐。
- period 切换边界。
- lifetime/contract period。

异常场景：

- settle 中途崩溃，janitor replay 不重复扣。
- rollback 中途失败，写 reconcile。
- duplicate finalize 不重复 apply。

建议测试：

```go
TestBudgetAdmission_ReservePending_OnPass
TestBudgetSettlement_Success_MovesPendingToSettledActual
TestBudgetSettlement_FailureBeforeUpstream_RollsBackPending
TestBudgetSettlement_DuplicateFinalize_IsIdempotent
TestBudgetSettlement_CrashMidSettle_JanitorDoesNotDoubleApply
TestBudget_PeriodBoundary_UsesCorrectKeysAndTTL
```

#### 19.3.8 Runtime Health Suppression

目标：CB、Cooling、AuthDegraded、ManualDisabled 保持独立状态机，但对 planner/executor 提供统一 suppression 查询和 evidence。

正常场景：

- cooling key 被 suppress，并返回 cooling evidence。
- auth_degraded key 被 suppress，并返回 degraded evidence。
- CB open route/key 被 suppress，并返回 CB evidence。
- manual disabled 优先级明确。

边界场景：

- 多个 suppression 同时存在，优先级稳定。
- TTL 到期后 suppression 自动解除。
- evidence 只在内部事件展示，对外按 disclosure 屏蔽。

异常场景：

- Redis read 失败时使用 local fallback。
- Pub/Sub 丢消息，snapshot 后恢复状态。
- evidence 缺失时仍能给出基本 reason。

建议测试：

```go
TestHealthSuppression_KeyCooling_ReturnsEvidence
TestHealthSuppression_AuthDegraded_ReturnsEvidence
TestHealthSuppression_CBOpen_ReturnsEvidence
TestHealthSuppression_MultipleReasons_UsesStablePriority
TestHealthSuppression_PubSubLost_SnapshotRestoresState
```

#### 19.3.9 Circuit Breaker Global Probe

目标：CB half-open probe 在多 gateway 下全局受限。

正常场景：

- half-open 时 acquire probe lease 成功。
- probe success 后关闭 CB。
- probe failure 后重新 open。
- probe 完成后 release lease。

边界场景：

- ProbeLimit=1，两个 gateway 同时 probe，只有一个成功。
- probe lease TTL 过期后允许新 probe。
- local state closed 时不消耗 global probe。

异常场景：

- Redis acquire probe 失败，按 failure policy。
- release probe 失败，TTL 自恢复。
- gateway crash，probe lease TTL 释放。

建议测试：

```go
TestCBProbe_TwoGateways_GlobalProbeLimitOne
TestCBProbe_LeaseTTL_AllowsRetryAfterExpiry
TestCBProbe_LocalClosed_DoesNotAcquireGlobalLease
TestCBProbe_ReleaseFailure_TTLRecovers
TestCBProbe_ProbeFailure_ReopensBreaker
```

#### 19.3.10 Routing / Fallback

目标：Routing 负责选谁，Attempt Control 负责能不能打，Settlement 负责打完怎么算。

正常场景：

- primary attempt 5xx，fallback attempt 成功。
- primary key 429，记录 cooling，fallback 到另一个 key。
- auth invalid key，标记 auth_degraded，fallback 到其他 key。

边界场景：

- L1 request control pass，L2 attempt control reject，fallback 到下一 attempt。
- 所有 attempts 因 health suppression 被过滤，返回合理错误。
- capability/protocol 不匹配不进入 attempt control。

异常场景：

- attempt control Redis timeout fail-closed，跳过该 attempt 或返回错误的策略明确。
- fallback 链耗尽，settlement 正确。

建议测试：

```go
TestFallback_Primary5xx_SecondAttemptSucceeds
TestFallback_AttemptControlReject_TriesNextCandidate
TestFallback_Provider429_RecordsCoolingAndRetriesOtherKey
TestFallback_AuthInvalidKey_MarksAuthDegradedAndRetriesOtherKey
TestFallback_AllAttemptsSuppressed_ReturnsProviderUnavailable
```

#### 19.3.11 Release / Code Rollback Safety

目标：新分支发布后如果出现严重问题，可以直接代码回滚；回滚不依赖生产热链路中的双轨、灰度或运行时切换开关。

正常场景：

- 新分支发布包中只保留目标架构路径，不在热链路长期保留新旧双分支。
- 回滚到上一稳定版本后，旧版本不读取新版本引入的 Redis key。
- 新版本写入的 TTL 型 key 可自然过期。

边界场景：

- 回滚时存在 in-flight SSE 请求，lease/finalize 在最大生命周期内可收敛。
- 回滚前新版本已写入 budget/accounting 数据，需要 reconciliation 后再清理。
- 新 key namespace 与旧 key namespace 不冲突。

异常场景：

- 新版本发布后 settlement 失败率升高，代码回滚后 pending/reconcile 队列仍可被旧版本忽略或由清理任务处理。
- 回滚后 Redis 中残留新 key，不影响旧版本 admission、routing、settlement。

建议测试：

```go
TestReleaseArtifact_DoesNotContainLongLivedLegacyNewHotPathSwitches
TestCodeRollback_NewRedisKeys_DoNotAffectPreviousVersion
TestCodeRollback_InFlightLease_FinalizesOrExpiresSafely
TestCodeRollback_BudgetDataRequiresReconciliationBeforeCleanup
TestCodeRollback_NewKeyNamespace_DoesNotConflictWithOldKeys
```

### 19.4 测试数据设计

需要准备标准测试数据集：

- provider：单 provider、多 provider。
- keypool：单 key、多 key、disabled key、auth_degraded key、cooling key。
- route：primary/fallback route、protocol mismatch route、capability mismatch route。
- policy：tenant RPM/TPM、provider RPM/TPM、provider budget、provider CC、provider-key CC。
- Redis：单节点、Cluster、timeout mock、CROSSSLOT mock。
- request：non-stream、SSE、client disconnect、large max_tokens。

建议建立 `tests/control/fixtures` 或对应 Go test helper，避免每个测试重复构造复杂 runtime snapshot。

### 19.5 测试落地顺序

推荐按风险从高到低落地：

1. Provider gate partial rollback 测试。
2. TPM correction expired window 测试。
3. Provider CC lease-only 测试。
4. CB global probe distributed 测试。
5. Provider RPM/TPM sliding window distributed 测试。
6. Budget accounting idempotency 测试。
7. Health suppression evidence 测试。
8. Release/code rollback safety 测试。
9. Admin/publisher schema validation 测试。

### 19.6 编码准入要求

任何进入实现阶段的 PR，必须先满足：

- 测试用例设计已写入文档或 PR 描述。
- 对应测试文件已创建。
- 至少核心 happy path、边界 path、异常 path 已有测试。
- 如果暂时无法实现 distributed/chaos 测试，必须标记 TODO 并说明阻塞原因。
- reviewer 先评审测试是否覆盖需求，再评审实现。

### 19.7 防止测试跟着实现走形

为避免测试被实现细节绑架，测试应优先验证业务语义：

- 验证“provider budget 已预占后 provider TPM reject 会 rollback”，而不是验证某个私有函数调用次数。
- 验证“过期 TPM window 不被复活”，而不是验证某个 Lua 分支。
- 验证“两个 gateway 全局 probe limit 不超过 1”，而不是验证本地 activeProbes 值。

Mock 应用于隔离外部依赖，但关键分布式语义必须用 Redis integration 覆盖。

## 20. 评审增补：风险解决方案（2026-06-01，结合代码 review）

本节是结合现有代码对前述风险的具体落地补充。前提与 §18.9/§18.11 一致：**新分支一次性推进、不在生产保留双轨/灰度/运行时切换、回滚以代码 revert 为主**。在该前提下，把安全网从"运行时预防（shadow）"重构为"**结构性预防 + 离线验证 + 事后对账 + 干净回滚**"。

### 20.0 前置硬约束：Redis 键空间隔离 = 干净回滚的真正前提

"无兼容代码 + 代码回滚"在控制面有隐藏陷阱：新代码若改了 Redis 状态形态（新 KeyBuilder 命名、lease 替代 plain INCR、ledger 键），revert 回旧代码后**旧代码看不懂新写的状态 → 可能重复计数或忽略在途 reservation**，回滚并不干净。

约束（非兼容代码，是数据布局）：

- **新控制面一律用全新命名空间（如 `gw3:`），与旧 `gw2:` 完全不相交。** 新旧永不共享同一把 key。
- revert 后旧 `gw2:` 完好、新 `gw3:` 自然 TTL 过期 → 回滚干净，无需任何运行时兼容逻辑。
- 这是让"§18.9 一次性切 + 代码回滚"真正安全成立的开关——不是 flag，是不相交键空间。启动自检（§17.6）应校验新控制面不写入 legacy 命名空间。

### 20.1 财务安全：从"事后发现"前移到"结构上不可能"

不依赖 shadow，用三层防御：

1. **副作用与回滚句柄原子绑定（编译期/CI 强制）。** §2.2 泄漏的根因是"INCR 了、reservation 另记、finalizer 再对账"——解耦即有孤儿。限流/预算原语签名统一为 `Acquire(...) (Reservation, error)`，**禁止 fire-and-forget 的裸 mutate**：要么没动 Redis，要么返回能回滚它的 token。把 §17.2.3 的规范升级为**接口签名 + lint 禁止热链路裸 `INCR/INCRBY`**，让"孤儿副作用"编译/CI 不过。
2. **离线 replay corpus 作为 shadow 替身（唯一不放弃的验证）。** 不在生产跑双轨，但建确定性回放集：抓脱敏请求轨迹（model/tokens/provider/时序），**离线**用新旧两套控制逻辑跑同一批，diff admission 决策 + 结算金额。shadow 级信心、纯测试产物、CI 跑、切完即弃、零生产兼容代码。财务路径必须有。
3. **不变量属性测试（非用例测试）。** Budget property：对任意 (reserve/settle/rollback/crash-replay) 序列恒有 `settled+pending == Σ实际成本`、`pending≥0`、settle 幂等。一次抓掉"多扣"整类。
4. **低流量紧硬护栏。** reconcile job 持续算 pending 漂移，超极小阈值即 fail-closed budget 路径 + page。流量小 → 阈值可卡死、误报代价低。属监控非兼容代码。

### 20.2 §2.2 partial reservation 泄漏：独立先修

真 bug（已代码核实：`combined_gate.go` reject 路径不回滚已 INCR 的 entry）。先写复现测试，再在 reject 路径回滚已 mutate 的 entry（或按 20.1.1 重构为"每 entry 返回回滚句柄、任一 reject 全部回滚"）。**独立于整个重构、最高性价比第一步。**

### 20.3 fixed→sliding window：属性测试 + 离线 delta + 提前告知

shadow 不适用（行为是有意改的，不是行为保持迁移）。用属性测试验正确性（窗口边界/clock skew/reject 不 increment/并发）。额外用 20.1.2 的 replay corpus **离线刻画 delta**——哪些请求在边界上从放行翻成拒绝；低流量直接吃掉，但**提前告知 support**避免"突然被限流"误判。

### 20.4 分期：tracer bullet 替代"纯地基阶段"

不建"先把所有 KeyBuilder/FailurePolicy/契约建完"的纯地基 Phase（分析瘫痪陷阱）。**先拿 provider budget 端到端穿过新分层**（财务命门 + §2.2 泄漏所在），只建支撑它的最小契约，跑通后把验证过的模式复制给 RPM/TPM/CC。即把 §13 Phase 1 与 Phase 2 合并、以 budget 为曳光弹。

### 20.5 跨仓：把 publisher 依赖推到最后

L1-L5 运行时正确性（去泄漏、lease-only、health 统一查询、ledger）**完全不需要 publisher**——policy 先在 gateway 内 hardcode/default。policy 配置外化（§13 Phase 6/7）推迟到 binding 的 PR7 publisher 工作完成后，避免与并行工作抢同一资源。控制面 80% 价值纯 gateway 侧即可交付。

### 20.6 残余风险（明确接受）

无兼容代码一次性切，即便上述全做，仍是对生产真实行为盲切——离线 replay 再全也只是采样。**接受它的前提**：低流量 + 紧 reconcile 告警 + 秒级代码回滚 + `gw3:` 不相交键空间。该风险姿态对低流量划算；高流量则不应如此切。

### 20.7 与正文的两点关键差异

1. **财务安全位置前移**：正文靠 §10.3 事后 ledger 对账兜底；本节把它前移为"接口签名让孤儿副作用编译不过"（结构性预防），ledger 退为第二道而非唯一兜底。
2. **`gw3:` 不相交键空间立为头等前置**：正文 §18.11 只模糊带过数据/回滚安全；本节明确它才是"无兼容代码 + 干净代码回滚"成立的真正地基。

## 21. 二次评审修正：风险方案的前置条件与缺口补齐

本节用于修正 §20 中容易被误解为“已经完全解决”的部分。结合现有代码复核后，§20 的方向是正确的，但有些方案只是必要条件，不是充分条件。若不补充以下前置条件，仍可能在新分支一次性切换后引入新的隐蔽问题。

### 21.1 `gw3:` 不相交键空间只是回滚安全的必要条件，不是业务连续性的充分条件

§20.0 提出新控制面使用全新命名空间，例如 `gw3:`，这个方向可以让代码回滚更干净：旧版本不会误读新版本写入的新 key。

但它只能解决“旧代码不误读新 key”，不能自动解决“新代码切换后控制状态从空开始”的问题。

当前代码中 provider/upstream key 的 rate-limit key 直接写在 `gw2:` namespace，例如：

- upstream key RPM：`gw2:rl:upstream_key:<key_id>:rpm:1m:<window>`。
- upstream key TPM：`gw2:rl:upstream_key:<key_id>:tpm:1m:<window>`。
- provider policy rate-limit key 来自 runtime policy 的 `CountKey`。
- CB mirror 当前写 `gw:health:state:<scope>:<key>`。

如果新分支全部切到 `gw3:`，旧 `gw2:` 中的窗口计数、pending、lease、health state 不会自动迁移。结果可能是：

- 新 rate-limit counter 为空，短窗口内放行量增加。
- 新 provider budget pending/settled 为空，可能绕过成本保护。
- 新 health state 为空，短时间重新选择旧状态中已经 open/cooling/degraded 的 route/key。
- 新 CC count 为空，短时间并发保护变宽。

因此，`gw3:` 只能作为代码回滚安全的基础，还必须明确“切换时新 keyspace 初始状态策略”。

#### 21.1.1 可选初始状态策略

按控制域选择，不允许混用不说明。

| 控制域 | 推荐策略 | 说明 |
|---|---|---|
| 短窗口 RPM | 可接受从空开始，但必须在低流量/维护窗口切换 | 60s 级窗口风险可控，但需提前告知行为变化 |
| provider TPM | 不建议无保护从空开始 | 可能放大 token 成本；应维护窗口切换或迁移当前窗口值 |
| Budget/accounting | 必须迁移或 reconciliation 后切换 | 不能简单从空开始，否则成本保护失效 |
| CC lease/count | 可从空开始但必须确认无大量 in-flight | 否则会短时间放宽并发；建议排空或维护窗口 |
| CB/Cooling/AuthDegraded | 可从空开始但会影响健康抑制 | 建议切换前导入当前 suppression snapshot，或接受短暂重新探测 |

#### 21.1.2 文档约束更新

`gw3:` 方案成立必须同时满足：

1. 新旧 keyspace 不相交，保证代码回滚不误读。
2. 每个控制域声明新 keyspace 初始状态策略。
3. Budget/accounting 类不允许无迁移从空开始。
4. CC 类切换前确认 in-flight 请求规模可接受，或维护窗口排空。
5. CB/Cooling/AuthDegraded 类必须说明是否接受短暂重新探测。
6. 切换后新 key 的 TTL/owner/清理脚本明确。

建议新增测试：

```go
TestKeyspaceCutover_RateLimitEmptyState_BehaviorAcceptedOrMigrated
TestKeyspaceCutover_BudgetState_MustBeMigratedOrBlocked
TestKeyspaceCutover_CCEmptyState_RequiresNoInFlightOrMaintenanceWindow
TestKeyspaceCutover_HealthState_ImportsSuppressionOrAcceptsReprobe
TestCodeRollback_Gw3Keys_DoNotAffectGw2LegacyRuntime
```

### 21.2 `Acquire(...) (Reservation, error)` 不能单独保证无孤儿副作用

§20.1 提出副作用与回滚句柄绑定，这个方向正确，但接口签名本身不能覆盖所有 crash 窗口。

仍需考虑以下情况：

```text
Redis INCR 成功
↓
Acquire 准备返回 Reservation
↓
进程 panic / pod kill / request context cancelled
↓
Reservation 未进入 attempt/request ledger
↓
后续无人 rollback/settle
```

因此，“返回 reservation”只是代码层面的必要条件，还必须定义 reservation 注册和 durable owner 的时机。

#### 21.2.1 分类型处理

不同资源使用不同强度的 owner 绑定：

| 资源类型 | 最低要求 | 是否需要 durable ledger |
|---|---|---|
| RPM | 可声明不可回滚或 best-effort rollback | 通常不需要，窗口 TTL 兜底 |
| TPM-as-rate | 需要 reservation + safe correction | 建议关键 provider TPM 有可观测 correction，不一定每次 durable |
| CC | lease key + TTL + janitor | 不需要每次 durable，lease TTL/scan 兜底 |
| Budget/accounting | pending reservation + idempotent settlement ledger | 必须 durable |
| CB probe | probe lease + TTL | 不需要 durable，TTL 兜底 |
| Cooling/AuthDegraded | TTL/marker | 不需要 reservation ledger |

#### 21.2.2 Budget 类强约束

Budget/accounting 类不能只依赖 in-memory reservation。

要求：

1. pending 增加成功后，必须尽快持久化 request/attempt reservation ledger。
2. 如果 ledger persist 失败，必须同步 rollback pending 或 fail-closed 保留待 reconcile 记录。
3. settle/rollback 必须 idempotent。
4. crash replay 不允许重复扣或重复退。

#### 21.2.3 Rate-limit 类约束

Rate-limit 类可以比 Budget 轻，但必须显式声明：

- 该 counter 是否可回滚。
- reject 后是否计入“请求尝试”。
- TTL 是否足够短，能否接受短期 over-count。
- TPM correction 是否需要避免负数和过期 key 复活。

#### 21.2.4 文档约束更新

§20.1.1 的正确表述应升级为：

> 控制原语必须做到“要么没有副作用，要么返回带 owner/lifecycle 的 reservation；对 Budget/accounting 类，还必须把 reservation 持久化到 durable ledger 或同步 rollback，不能只依赖函数返回值”。

建议新增测试：

```go
TestAcquireMutationSuccessBeforeReservationRegistration_CoveredByTTLOrLedger
TestBudgetReserve_LedgerPersistFailure_RollsBackOrReconcile
TestRateLimitReserve_DeclaresRollbackOrWindowTTLBehavior
TestCCAcquire_CrashBeforeRequestLedger_LeaseJanitorRecovers
```

### 21.3 `provider budget tracer bullet` 可以作为切入点，但不能掩盖 provider RPM/TPM 仍有风险

§20.4 建议先拿 provider budget 端到端穿过新分层，这是合理的落地方式，因为 Budget 是财务命门，也最能验证 reservation/settlement/reconcile 模型。

但必须同时明确：

- 当前 `CombinedProviderGate` 中 budget、provider rate-limit、upstream key rate-limit 在同一个 loop 中执行。
- 如果只迁 budget，provider RPM/TPM 仍可能发生 partial over-count。
- 如果 budget 从旧 gate 拆出，旧 gate reject 时不能污染新 budget reservation。
- 迁 budget 后，旧 gate 中的 budget entry 必须删除或禁用，避免重复 pending。

#### 21.3.1 tracer bullet 边界

provider budget tracer bullet 的目标是验证：

- attempt-level reserve。
- pending/settled。
- rollback。
- idempotent settle。
- code rollback data safety。

它不自动解决：

- provider RPM/TPM fixed window。
- upstream key RPM/TPM over-count。
- TPM correction 过期窗口。
- CB probe 全局并发。

因此 Phase 2 不能只写“provider budget 端到端”，还必须保留 provider RPM/TPM 的独立修复任务。

建议新增测试：

```go
TestBudgetTracerBullet_DisablesOldBudgetEntry_AvoidsDoublePending
TestBudgetTracerBullet_OldRateLimitReject_DoesNotLeakNewBudgetPending
TestProviderRateLimit_RemainsTrackedAfterBudgetTracerBullet
```

### 21.4 TPM correction 必须提升为独立先修项

当前代码中 TPM correction 会对每个 TPM reservation 直接 `IncrBy(delta)`。这存在明确风险：

- 如果窗口 key 已过期，负 delta 会创建负数 key。
- 如果窗口 key 已过期，正 delta 会创建无 TTL key。
- 如果 current 小于负 delta，会产生负 counter。
- duplicate correction 可能重复应用。

这与 provider gate partial leak 同级，应该作为独立先修项，而不是只放在测试章节里。

#### 21.4.1 修复要求

TPM correction 必须改成 safe correction：

1. key 不存在时不复活窗口，直接 skip 并记录 metric。
2. negative delta 后 counter 不得小于 0。
3. key 存在但无 TTL 时，按 reservation TTL 对齐或输出告警。
4. duplicate correction 必须幂等，至少对关键 provider TPM correction 幂等。
5. correction 失败必须可观测，不允许只打 warn。

#### 21.4.2 建议 Lua 语义

伪逻辑：

```lua
if EXISTS key == 0 then
  return {"skipped", "missing_key"}
end
local cur = tonumber(GET key or "0")
local next = cur + delta
if next < 0 then next = 0 end
SET key next KEEPTTL
if ttl missing and ttl_ms > 0 then PEXPIRE key ttl_ms end
return {"applied", next}
```

建议新增测试：

```go
TestTPMCorrection_MissingKey_SkipsWithoutRecreate
TestTPMCorrection_NegativeDelta_ClampsAtZero
TestTPMCorrection_PositiveDelta_ExistingKey_KeepsTTL
TestTPMCorrection_MissingTTL_AlignsOrAlerts
TestTPMCorrection_DuplicateApply_IsIdempotentForProviderTPM
```

### 21.5 Publisher 推后只能用于早期分支 bootstrap，不能作为上线形态

§20.5 说 L1-L5 可以先在 gateway 内 hardcode/default，不依赖 publisher。这在早期新分支验证中可以接受，但不能作为真实上线形态。

原因：

- 当前 provider-side policy 已由 runtime config 下发为 `EffectivePolicy`。
- admin/publisher 是运营配置来源。
- gateway hardcode/default 容易绕开真实业务策略。
- 测试环境通过不代表线上策略一致。

#### 21.5.1 修正约束

允许：

- 单元测试 hardcode policy。
- 新分支早期 bootstrap hardcode 少量 provider policy。
- tracer bullet 阶段用 fixture policy 验证模型。

不允许：

- 上线形态依赖 gateway hardcode provider budget/rate-limit policy。
- failure policy 在 gateway 中长期写死而不是来自 runtime policy/default resolution。
- admin/publisher 配置无法表达新控制域时直接上线 enforce。

上线前必须满足：

1. runtime snapshot 能表达 request/attempt/lifecycle/failure policy。
2. gateway 能校验 snapshot schema version。
3. publisher/admin 对关键策略有发布前校验。
4. gateway default 只用于缺省补齐，不覆盖显式配置。

建议新增测试：

```go
TestRuntimePolicySnapshot_ContainsControlLifecycleAndFailurePolicy
TestGatewayRejectsSnapshot_MissingCriticalFailurePolicy
TestGatewayDefaults_DoNotOverrideExplicitPublisherPolicy
TestProviderPolicy_NotHardcodedInProductionWiring
```

### 21.6 Budget property 不变量需要修正

§20.1.3 中原表述 `settled+pending == Σ实际成本` 不准确。pending 通常代表未完成请求的 estimated reserve，settled 才代表已完成请求的 actual cost。

更准确的不变量应为：

- `pending >= 0`。
- `settled >= 0`。
- `pending == Σ未完成请求的预占估算`。
- `settled == Σ已完成请求的实际成本`。
- 对任意 request，settle/rollback 只能 apply 一次。
- crash replay 不重复 apply。
- 对 enforcement 判断，`pending + settled + new_reserve <= limit`。

建议替换 §20.1.3 的 property 表述，避免测试误导实现。

建议新增测试：

```go
TestBudgetProperty_PendingEqualsInflightEstimatedReservations
TestBudgetProperty_SettledEqualsFinalizedActualUsage
TestBudgetProperty_PendingNeverNegative
TestBudgetProperty_SettleRollbackApplyAtMostOnce
TestBudgetProperty_EnforcementUsesPendingPlusSettledPlusNewReserve
```

### 21.7 离线 replay 不能替代分布式/chaos 测试

§20.1.2 的离线 replay corpus 有价值，但它只能验证确定性输入下的新旧逻辑差异，不能覆盖：

- Redis 并发竞争。
- TTL 到期时序。
- Pub/Sub 丢消息。
- 多 gateway clock skew。
- lease heartbeat。
- janitor leader 切换。
- process crash。
- Redis Cluster MOVED/CROSSSLOT。

因此 replay 是补充，不是替代。

上线前仍必须通过：

- Redis single-node integration。
- Redis Cluster integration。
- distributed multi-gateway test。
- SSE/long request test。
- crash/reconcile chaos test。

建议新增 replay 最小覆盖要求：

- 至少覆盖 provider 429、5xx、fallback、SSE、client disconnect、large token request。
- 至少覆盖 provider budget 接近阈值、TPM 接近阈值、CC 接近阈值。
- replay diff 必须输出 old/new decision、settlement delta、error code delta。

### 21.8 修正后的先修优先级

结合代码现状，进入大重构前必须优先处理或至少测试锁定以下问题：

1. Provider gate partial reservation 泄漏。
2. TPM correction missing/expired key 安全问题。
3. CC production lease-only 校验。
4. CB probe global lease 设计验证。
5. `gw3:` keyspace 切换初始状态策略。
6. Budget durable ledger 与 idempotent settlement。
7. Runtime policy schema 对 lifecycle/failure policy 的表达能力。

其中 1、2 是已由代码确认的当前 bug 风险，应作为新分支第一批红线测试。

## 22. 三次评审修正：跨分支合流风险与当前生产 bug 先修策略

本节补充两个比单一控制面设计更高优先级的工程风险：

1. 控制面重构与 binding 重构同时修改 dispatch/executor 热链路，不能各自新分支一次性推进后再自然合并。
2. 已确认的当前生产风险不能只作为新分支红线测试等待大重构，应独立 PR 先修进 main。

### 22.1 Binding 重构与控制面重构的交叉风险

Binding 重构当前在另一分支推进，主要改动方向是：

- `AttemptPlan`。
- `OutboundSpec`。
- binding/capability/protocol 解析。
- executor 路由与上游出站构造。
- 可能影响 request/attempt 的字段来源和生命周期。

控制面重构改动方向是：

- executor 中的 provider gate。
- provider/provider-key CC。
- CB probe。
- cooling / health suppression。
- request/attempt reservation。
- finalizer / settlement / TPM correction。
- `RequestContext` 中控制面字段。

两者都修改 dispatch 热链路，尤其是 executor attempt 循环和 `RequestContext`。如果两个分支都按“一次性新分支”独立开发，存在典型风险：

```text
binding 分支测试通过
control 分支测试通过
合并后 AttemptPlan 字段语义变了 / executor 调用顺序变了 / rc 字段被重用
=> 单分支测试都绿，合流后热链路出问题
```

因此，不能只要求各自分支测试通过，必须明确合流策略。

#### 22.1.1 共同所有权边界

以下文件/模型属于 binding 与 control 的共同所有权区域，任何一方修改都需要另一方 review：

- `internal/dispatch/executor.go`
- `internal/dispatch/dispatch.go`
- `internal/model/request_context.go`
- `internal/model/attempt_plan` 相关定义
- `internal/routing` 中生成 `AttemptPlan` 的逻辑
- `internal/upstream` 中消费 outbound/binding 的逻辑
- finalizer / settlement 使用的 request/attempt 字段

#### 22.1.2 合流顺序建议

推荐顺序：

1. **先合 binding 重构**：让 `AttemptPlan` / `OutboundSpec` / executor 出站语义稳定。
2. **控制面分支 rebase 到 binding 后的新热链路**：基于稳定后的 attempt 结构实现 L2 Attempt Control。
3. **控制面只消费稳定后的 attempt contract**，不再假设旧 `AttemptPlan` 字段。
4. **合流前跑联合测试矩阵**，覆盖 routing + attempt control + settlement。

如果业务上必须控制面先合，则需要反向约束：binding 分支必须 rebase 到控制面后的 executor，并显式适配新的 Attempt Control hook。两者不能并行各自重写 executor 后再盲合。

#### 22.1.3 合流接口策略

为了减少冲突，建议在 binding 分支稳定后先定义一个较薄的 attempt contract：

```go
type AttemptRuntimeView struct {
    RequestID       string
    AttemptID       string
    ProviderID      string
    UpstreamKeyID   string
    LogicalModel    string
    UpstreamModel   string
    BaseURL         string
    Protocol        string
    BindingKey      string
    EstimatedTokens int64
    Stream          bool
}
```

控制面只依赖 `AttemptRuntimeView`，不要直接依赖 binding 内部结构。binding 负责把 `AttemptPlan/OutboundSpec` 投影成 `AttemptRuntimeView`。

这样可以把两类改造的耦合点缩小为一个 contract。

#### 22.1.4 联合测试必须覆盖

合流前必须增加联合测试，而不是只跑各自测试：

- binding 后的 `AttemptPlan/OutboundSpec` 能正确生成 `AttemptRuntimeView`。
- Attempt Control 使用 binding 后的 provider/key/model/protocol 字段。
- provider gate reject 后 fallback 到下一 binding attempt。
- capability/protocol mismatch 不进入 Attempt Control。
- binding fallback/reroute 后 provider CC 和 provider TPM 使用正确 provider/key。
- SSE 出站 binding 与 CC lease heartbeat/settlement 同时生效。
- finalizer 使用的 request/attempt 字段在 binding 重构后仍完整。

建议测试：

```go
TestBindingControl_AttemptRuntimeView_MapsOutboundSpecFields
TestBindingControl_ProtocolMismatch_DoesNotAcquireAttemptControlReservation
TestBindingControl_ProviderGateReject_FallbackUsesNextBindingAttempt
TestBindingControl_Reroute_UsesCorrectProviderKeyForCCAndTPM
TestBindingControl_SSEBinding_LeaseHeartbeatAndSettlementStillRun
TestBindingControl_Finalizer_HasRequestAndAttemptReservationsAfterBindingRefactor
```

#### 22.1.5 文档约束更新

§18/§19/§21 的风险控制都默认只看控制面分支。现在补充：

> 控制面重构不得在 binding 重构未稳定的 executor/AttemptPlan 之上闭门完成。二者必须明确先后顺序，或通过 `AttemptRuntimeView` 形成合流 contract。否则“两个分支各自测试通过”不能作为上线依据。

### 22.2 当前生产 bug 必须独立先修进 main

§21.8 中列出的前两项：

1. Provider gate partial reservation 泄漏。
2. TPM correction missing/expired key 安全问题。

这两项不是“新架构实施时才可能出现的风险”，而是结合当前代码已经确认存在的当前风险。因此不应只放在新分支第一批红线测试里等待大重构上线。

#### 22.2.1 为什么必须先进 main

如果只在新分支中 test-lock：

- main 分支继续保留 partial reservation 泄漏。
- main 分支继续保留 TPM correction 复活过期 key/负数 counter 风险。
- 大重构周期越长，线上暴露窗口越长。
- 后续如果新分支延期或被拆分，这两个已知 bug 会继续存在。

因此应拆为两个独立小 PR，先进入 main。

#### 22.2.2 先修 PR-1：Provider gate partial rollback

目标：修复 `CombinedProviderGate` 当前 reject 路径不回滚前序已 mutate entry 的问题。

范围：

- 只改 `internal/providerctl/combined_gate.go` 及其测试。
- 不引入新分层架构。
- 不改 admin/publisher schema。
- 不改变对外错误码。

最低行为要求：

- entry pass 后立即记录本地 applied mutation。
- 后续 entry reject 时，rollback 本次 check 内已经成功 mutate 的 budget/rate-limit entry。
- rollback 失败必须打 metric/log，并保留可排查 evidence。
- 如果某类 RPM 明确声明不可回滚，必须在代码和测试中说明；provider budget 必须 rollback。

建议测试：

```go
TestCombinedProviderGate_BudgetPassThenTPMReject_RollsBackBudgetPending
TestCombinedProviderGate_RPMPassThenTPMReject_RollsBackOrDocumentsRPMPolicy
TestCombinedProviderGate_FailClosedRedisError_RollsBackPriorMutations
TestCombinedProviderGate_RollbackFailure_EmitsEvidence
```

#### 22.2.3 先修 PR-2：TPM correction safe apply

目标：修复当前 `TPMCorrector` 直接 `IncrBy(delta)` 带来的过期 key 复活、负数 counter、无 TTL key 风险。

范围：

- 只改 `internal/response/tpm_corrector.go` 及测试。
- 不引入完整 settlement 重构。
- 使用 Redis Lua 或等价原子逻辑。

最低行为要求：

- key 不存在时 skip，不创建新 key。
- negative delta 后 counter 不小于 0。
- key 存在时保留 TTL 或按 reservation TTL 补齐。
- Redis error 记录 metric/log。
- duplicate correction 的幂等性如果当前无法完全解决，必须至少测试并记录残余风险。

建议测试：

```go
TestTPMCorrector_MissingKey_DoesNotRecreateCounter
TestTPMCorrector_NegativeDelta_ClampsAtZero
TestTPMCorrector_PositiveDelta_ExistingKey_KeepsTTL
TestTPMCorrector_MissingTTL_AlignsOrReportsMetric
TestTPMCorrector_RedisError_ContinuesAndEmitsEvidence
```

#### 22.2.4 与新分支的关系

新分支不再从零实现这两个修复，而应：

1. 先 rebase 到包含 PR-1/PR-2 的 main。
2. 保留对应测试作为回归测试。
3. 在新分层中继承这些语义。
4. 如果新分层替换实现，必须保证上述测试仍通过。

#### 22.2.5 修正 §21.8 优先级表述

§21.8 应理解为：

- 1、2 是 main 先修项，不等待大重构。
- 3~7 是新分支红线测试和架构约束。

修正后优先级：

| 优先级 | 项目 | 进入路径 |
|---|---|---|
| P0 | Provider gate partial reservation 泄漏 | 独立 PR 先进 main |
| P0 | TPM correction safe apply | 独立 PR 先进 main |
| P1 | CC production lease-only 校验 | 新分支红线，可独立小 PR |
| P1 | CB probe global lease 设计验证 | 新分支 |
| P1 | `gw3:` keyspace 初始状态策略 | 新分支合流前必须明确 |
| P1 | Budget durable ledger 与幂等 settlement | 新分支 |
| P1 | Runtime policy schema lifecycle/failure policy | 新分支，需与 publisher 节奏对齐 |

