# Redis数据分层与Keyspace设计

更新时间：2026-05-05

## 1. 目的

这份文档用于统一网关侧对 Redis 数据的理解和处理方式，解决以下问题：

1. 不能再把所有 Redis 数据都统称为“配置”。
2. 不同数据的变化频率、正确性要求、恢复方式不同，处理方案必须分层。
3. 为后续控制面写入规范、网关热更新、分布式一致性、预算与配额重构提供统一依据。

本文只讨论网关运行时视角的数据模型。

- 对网关来说，Redis 是运行时 source of truth。
- 控制面是否额外落 PostgreSQL，不影响网关侧的数据分层原则。

## 2. 设计结论

网关 Redis 数据不应只分为“静态配置”和“动态数据”两类，而应分成四层：

1. 部署静态配置
2. Redis 低频主数据 / 控制面配置
3. Redis 高频共享运行态
4. Redis 事务态 / 计数态

核心原则：

1. 低频配置走快照、revision、串行 apply。
2. 高频运行态不进入 `GatewayConfig`，走 baseline + 增量广播。
3. 事务态必须幂等，必须考虑未知结果和补偿。
4. 窗口计数态依赖 TTL 自恢复，不应塞进配置热更新链路。
5. 并发控制本质是租约，不应长期停留在裸 `INCR/DECR` 模式。

## 3. 四层数据模型

### 3.1 部署静态配置

定义：

- 部署期决定，运行中很少变化。
- 通常来自 `gateway.yaml` 或环境变量。
- 不进入 Redis 控制面热更新。

典型数据：

- 服务监听端口
- Redis/Kafka/KMS 连接参数
- 日志级别
- Fast path 等进程级开关

处理原则：

1. 启动加载。
2. 必要时重启生效。
3. 不和 Redis 热更新机制混用。

对应代码：

- `cmd/gateway/wire_infra.go`
- `cmd/gateway/wire_dispatch.go`

### 3.2 Redis 低频主数据 / 控制面配置

定义：

- 由控制面写入 Redis，网关只读。
- 变化频率低到中。
- 必须可被全量重建。

建议分成四个 revision 域：

1. `topology`
2. `credential`
3. `platform`
4. `security`

#### topology

包括：

- `gw:model_catalog`
- `gw:routes`
- `gw:providers`

语义：

- 描述逻辑模型、路由、provider 基础信息。
- 共同决定 `ModelCatalog`。

处理原则：

1. 作为一个快照域统一更新。
2. 使用 `gw:config:rev:topology` 做水位控制。
3. 增量更新也应基于快照副本构造后再提交。

#### credential

包括：

- `gw:keypool`

语义：

- 描述上游 key 池的静态信息。
- 共同决定 `KeyPool`。

处理原则：

1. 作为独立快照域。
2. 使用 `gw:config:rev:credential`。
3. 不承载运行时 cooling、熔断、延迟等状态。

#### platform

包括：

- `gw:platform:config`

语义：

- 平台级默认路由策略、超时、平台 RPM/CC、provider budget、模型 limits。

处理原则：

1. 作为独立快照域。
2. 使用 `gw:config:rev:platform`。
3. 变更后扇出到 planner、provider gate、dispatcher、transport、ingress timeout、platform limiter。

#### security

包括：

- `gw:security:policy`

语义：

- 安全策略快照，如静态 IP blocklist。

处理原则：

1. 作为独立快照域。
2. 使用 `gw:config:rev:security`。
3. 高优先处理。

### 3.3 Redis 高频共享运行态

定义：

- 由多个网关节点共同读写。
- 高频变化。
- 不属于配置。

典型数据：

#### 熔断状态

- `gw:health:states:kr`
- `gw:health:states:am`
- `gw:health:states:pm`
- `gw:health:states:pe`
- `gw:health:update`

处理原则：

1. Hash 是基线。
2. Pub/Sub 是增量。
3. 新节点或重连节点先做 `HGetAll` 回灌，再订阅广播。

#### 冷却状态

- `gw:key_cooling:{key_id}`
- `gw:key_cooling:update`

处理原则：

1. TTL key 承载事实状态。
2. Pub/Sub 只做加速同步。
3. 不能把 cooling 回写进 `keypool` 配置。

#### 动态风控状态

- `gw:block:ip:{ip}`
- `gw:abuse:auth_fail:{ip}:{window}`

处理原则：

1. 与静态安全策略分开。
2. 依赖 TTL 和窗口自恢复。

### 3.4 Redis 事务态 / 计数态

定义：

- 与单请求生命周期或窗口计数强绑定。
- 需要原子性、幂等性或补偿能力。

典型数据：

#### 幂等

- `gw:idempotent:{tenant}:{key}:{method}:{path}:{idem_key}`

处理原则：

1. 原子 check-and-set。
2. TTL 即业务生存期。

#### finalize 标记

- `gw:req:finalized:{request_id}`

处理原则：

1. 作为 finalize 幂等标记。
2. 必须通过 Lua 原子脚本写入。

#### quota

- `gw:quota:{key_id}:pending`
- `gw:quota:{key_id}:settled`

处理原则：

1. `pending` 代表预占。
2. `settled` 代表实际已结算。
3. finalize 负责 settle / rollback。

#### RPM / TPM

- `gw:rpm:key:{key_id}:{window}`
- `gw:tpm:key:{key_id}:{window}`
- `gw:rpm:model:{model}:{window}`
- `gw:tpm:model:{model}:{window}`
- `gw:rpm:upstream_key:{upstream_key_id}:{window}`
- `gw:tpm:upstream_key:{upstream_key_id}:{window}`
- `gw:platform:rpm:global`

处理原则：

1. RPM 是固定窗口计数。
2. TPM 是预估写入后修正。
3. TTL 就是生命周期。

#### 并发

- `gw:cc:key:{key_id}`
- `gw:cc:sse:key:{key_id}`
- `gw:cc:provider:{provider_id}:count`
- `gw:platform:cc`

处理原则：

1. 当前是共享 count 模式。
2. 最终目标应是 `count + lease:{request_id}` 租约模型。

#### provider budget

当前代码已采用 `pending + settled` 双键模型，详见第 8 节；剩余问题主要在账期切换、旧 key 下线与对账恢复策略。

## 4. Redis Keyspace 设计表

| 层级 | Key / Pattern | 语义 | 更新频率 | 推荐机制 |
|---|---|---|---:|---|
| 主数据 | `gw:keymeta` | 客户端 key 元数据 | 中低 | Hash + LRU + revoke/update 旁路事件 |
| 主数据 | `gw:model_catalog` | 模型目录 | 低 | topology snapshot |
| 主数据 | `gw:routes` | 模型路由 | 低 | topology snapshot |
| 主数据 | `gw:providers` | provider 描述信息 | 低 | topology snapshot |
| 主数据 | `gw:keypool` | 上游 key 静态池 | 中 | credential snapshot |
| 策略 | `gw:platform:config` | 平台策略 | 低 | platform snapshot |
| 策略 | `gw:security:policy` | 安全策略 | 低 | security snapshot |
| 水位 | `gw:config:rev:topology` | topology revision | 低 | 单调递增 |
| 水位 | `gw:config:rev:credential` | credential revision | 低中 | 单调递增 |
| 水位 | `gw:config:rev:platform` | platform revision | 低 | 单调递增 |
| 水位 | `gw:config:rev:security` | security revision | 低 | 单调递增 |
| 事件 | `gw:config:update` | 常规配置广播 | 低中 | Pub/Sub |
| 事件 | `gw:security:update` | 安全高优广播 | 低中 | Pub/Sub |
| 运行态 | `gw:health:states:*` | 熔断状态基线 | 高 | Hash baseline |
| 事件 | `gw:health:update` | 熔断状态广播 | 高 | Pub/Sub |
| 运行态 | `gw:key_cooling:{key}` | 冷却状态事实 key | 高 | TTL key |
| 事件 | `gw:key_cooling:update` | 冷却广播 | 高 | Pub/Sub |
| 运行态 | `gw:block:ip:{ip}` | 动态封禁 IP | 中高 | String/TTL |
| 运行态 | `gw:abuse:auth_fail:{ip}:{window}` | 认证失败计数 | 高 | Counter/TTL |
| 事务态 | `gw:idempotent:*` | 幂等状态/缓存 | 极高 | Lua + TTL |
| 事务态 | `gw:req:finalized:{request}` | finalize 幂等标记 | 极高 | Lua + TTL |
| 事务态 | `gw:quota:{kid}:pending` | quota 预占 | 极高 | Lua |
| 事务态 | `gw:quota:{kid}:settled` | quota 结算 | 极高 | Lua |
| 计数态 | `gw:rpm:*` | RPM 窗口计数 | 极高 | Counter/TTL |
| 计数态 | `gw:tpm:*` | TPM 窗口计数 | 极高 | Counter/TTL + corrector |
| 计数态 | `gw:cc:*` | 并发计数 | 极高 | 共享 count，后续 lease 化 |
| 计数态 | `gw:budget:provider:{provider_id}:pending` | provider 预算预占 | 中高 | Lua reserve |
| 计数态 | `gw:budget:provider:{provider_id}:settled` | provider 预算结算 | 中高 | Lua settle / rollback |

## 5. 生命周期与恢复策略

| 类别 | Key / Pattern | TTL | 可否丢失 | 恢复方式 |
|---|---|---|---|---|
| 主数据 | `gw:keymeta` / `gw:model_catalog` / `gw:routes` / `gw:providers` / `gw:keypool` | 无 | 不可随意丢 | 控制面全量重建 |
| 策略 | `gw:platform:config` / `gw:security:policy` | 无 | 不可随意丢 | 控制面覆盖写 |
| revision | `gw:config:rev:*` | 无 | 不建议丢 | 控制面重写 |
| 运行态 | `gw:health:states:*` | 建议无 TTL 或短 TTL + 刷新 | 可短时丢 | Hash 回灌 + 增量广播 |
| 运行态 | `gw:key_cooling:{key}` | 必须有 TTL | 可丢 | 再次 429 或 TTL 事实恢复 |
| 运行态 | `gw:block:ip:{ip}` | 建议 TTL | 可丢 | 再次触发风控 |
| 事务态 | `gw:idempotent:*` | 必须有 TTL | 有效期内不可丢 | 无回放，TTL 窗口即语义窗口 |
| 事务态 | `gw:req:finalized:*` | 必须有 TTL | 不可随意丢 | 补偿任务兜底 |
| 事务态 | `gw:quota:*` | 建议长 TTL | 不可随意丢 | 对账 / 补偿 |
| 计数态 | `gw:rpm:*` / `gw:tpm:*` | 必须 TTL | 可丢 | 下一窗口自然恢复 |
| 计数态 | `gw:cc:*` | 最好 lease TTL | 不应长期漂 | lease 过期 / janitor / 补偿 |
| 长周期计数 | `gw:budget:*` | 建议账期 TTL 或月切换 | 不可随意丢 | 对账重建 |

## 6. 当前代码与本文设计的对齐情况

### 已经对齐的部分

1. 配置热更新已按四个域区分：
   - `topology`
   - `credential`
   - `platform`
   - `security`
2. `ConfigSubscriber` 已接入 revision 水位。
3. 增量更新已改为快照副本构造后提交。
4. `health` 已改为 Hash baseline + Pub/Sub。
5. `key cooling` 已独立为运行态，不进入 `GatewayConfig`。
6. `request finalizer` 已引入幂等标记，归入事务态。
7. 平台 RPM / CC 已切到 Redis 共享治理。

对应代码：

- `internal/runtime/config_subscriber.go`
- `internal/configsync/redis_keys.go`
- `internal/runtime/keypool_state.go`
- `internal/dispatch/finalizer.go`
- `cmd/gateway/wire_auth.go`
- `cmd/gateway/wire_dispatch.go`

### 还未完全对齐的部分

1. `GatewayConfig` 仍是总快照对象，尚未拆成四个独立 snapshot 类型。
2. `providers` 目前只承载低频描述信息，后续若增加实时运行信息，需要单独分层。
3. `gw:keymeta` 本质是主数据，不应混入“平台配置”语义。
4. 并发计数尚未统一 lease 化。
5. provider budget 主链路已对齐，但账期 TTL、旧 `monthly_tokens` key 下线与对账恢复策略尚未固化。

## 7. Revision 与热更新规则

### 7.1 控制面要求

控制面更新以下域时，必须同步维护 revision：

1. topology
2. credential
3. platform
4. security

推荐顺序：

1. 先写 Redis 数据本体
2. 再递增对应 revision key
3. 最后发布带 revision 的 Pub/Sub 消息

原因：

- 确保 subscriber 收到消息时，回源读取到的新 revision 与新数据是一致的。

### 7.2 网关要求

网关处理更新时：

1. 先解析消息 revision。
2. 若消息没有显式 revision，则回源读取对应 `gw:config:rev:*`。
3. 若 `messageRevision <= localRevision`，跳过该更新。
4. 增量更新基于快照副本构造。
5. `full reload` 前后两次读取 revision，若漂移则重试，避免拿到撕裂快照。

## 8. Provider Budget 现状结论

### 8.1 当前实现

当前代码中，provider budget 主链路已经收口：

1. `CombinedProviderGate` 在 admission 阶段读取 `pending + settled`，并把本次预计 token reserve 到 `pending`。
2. `BudgetGate` 在独立检查时同样按 `pending + settled` 判断预算已使用量。
3. `RequestContext` 已记录 `BudgetReservations` 与 `BudgetWinningReservation`。
4. `Finalizer` 在请求结束时统一释放全部 reservation 的 `pending`，并仅对 winning attempt 把实际 token 记入 `settled`。

对应代码：

- `internal/providerctl/combined_gate.go`
- `internal/providerctl/budget_checker.go`
- `internal/dispatch/finalizer.go`
- `internal/model/request_context.go`

结论：

- provider budget 不再是“待重构主链路”，而是“已落地主链路，剩运维与迁移收口”。

### 8.2 当前数据合同

当前采用和 quota 一致的双键模型：

1. `gw:budget:provider:{provider_id}:pending`
2. `gw:budget:provider:{provider_id}:settled`

语义：

1. `pending`：已放行但未最终结算的预计 token
2. `settled`：已完成请求的实际 token

准入规则：

- `pending + settled + estimated <= limit`

完成规则：

- 成功：`pending -= reserved`，`settled += actual`
- 失败：`pending -= reserved`

### 8.3 剩余待收口事项

1. 明确 budget 账期 TTL 或月切换策略。
2. 制定旧 `gw:budget:{provider}:monthly_tokens` 的下线与兼容方案。
3. 增加跨阶段语义测试和对账恢复说明。
4. 将预算主链路完成状态同步回待办、合同和运维文档。

### 8.4 为什么当前实现应坚持双键模式

单键模式只适用于：

- 预算只是软限制
- 可以接受短时超发

但对当前网关定位：

- 分布式
- 企业级
- 经营型预算控制

更适合使用 `pending + settled` 双键模型。

## 9. 推荐的下一步工作

按优先级建议如下：

1. 控制面落地 revision 写入和发布顺序规范。
2. 将 key / provider / platform / SSE 并发统一收敛到 lease 模型。
3. 固化 budget 的账期 TTL、旧 key 下线与对账恢复策略。
4. 将 `GatewayConfig` 真正拆成四个独立 snapshot 运行态对象。
5. 输出 Redis key 生命周期、迁移策略、监控告警指标的正式运维文档。

## 10. 这份文档在后续工作中的用途

后续以下事项应直接以本文为依据：

1. 控制面写 Redis 的数据合同
2. Pub/Sub 更新协议
3. 网关热更新机制
4. 分布式一致性测试设计
5. budget / quota / concurrency 重构
6. Redis key 命名迁移与兼容期规划
