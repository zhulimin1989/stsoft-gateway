# 数据面 / 控制面架构契约（5 条原则）

**日期**：2026-05-12
**状态**：accepted v1.0
**作者**：session-2026-05-12
**性质**：**契约级文档** —— gateway 与 control-server 之间责任边界的最高级约定。本文档与下列文档冲突时，**以本文档为准**。

**关联文档（参考实现细节，受本契约约束）**：
- `./2026-05-12-pricing-data-pipeline-design.md`（L1→L5 价格数据流，§L5 受本契约约束）
- `./2026-05-12-gateway-amount-enforcement-three-dimensional-design.md`（三维抽象，§三/§四/§五 因本契约的原则 3 而废弃，仅保留 §一二的 Scope opaque 部分）
- `tokenplatform-control-server/docs/superpowers/specs/2026-05-12-gateway-atomicity-decision-record.md`（父 ADR，scope opaque）
- `tokenplatform-control-server/docs/superpowers/specs/2026-05-12-control-server-domain-refactor-design.md`（控制面 domain 切分，落实原则 4/5）

---

## 一、5 条原则

### 原则 1：控制面是 Redis 上编译产物的唯一写入方，且每次写入都伴随事件发布

**职责归属**：`control-server/internal/provisioning/compiler/*` + `control-server/internal/billing/allowance/*`

**契约**：
- 所有 `gw:*` 前缀的 Redis Key（编译产物 + allow flag），**只有 control-server 可以写**
- 每次写入完成后**必须 publish 变更事件**到对应 pub/sub channel
- 写 Redis 与 publish 事件应在同一事务边界（先写 Redis 再 publish，publish 失败回滚）

**Redis 写入清单**（这些 key 网关只读不写）：

| Key 模板 | 触发条件 | 发布 channel |
|---|---|---|
| `gw:platform_config` | ops 改全局默认配置 | `gw:config:changes` |
| `gw:provider_routing_policy:{provider}` | ops 改 provider 路由策略 | `gw:config:changes` |
| `gw:keypool`（单 Hash，field=credential_id） | ops 增删 provider_credential | `gw:config:changes` |
| `gw:model_catalog:{provider}:{model}` | ops 增删模型 | `gw:config:changes` |
| `gw:tariff:procurement:{provider}:{model}` | ops 改采购价 | `gw:config:changes` |
| `gw:tariff:customer:{plan_id}` | ops 改客户 plan / 客户 tariff | `gw:config:changes` |
| `gw:ip_blocklist` | ops 增删 IP 黑名单 | `gw:config:changes` |
| `gw:keymeta`（单 Hash，field=hash_value） | portal 建 key / 改 key 状态 | `gw:keymeta:changes` |
| `gw:allow:{scope}:{scope_id}:{period}` | billing consumer 翻 flag / topup / 周期翻转 | `gw:allow:changes` |
| `gw:allow_reason:{scope}:{scope_id}:{period}` | 同 allow flag | （随 allow flag） |

**禁止**：网关代码直接 SET 任何 `gw:*` key（限流计数器 `gw:limit:*` 除外，那是网关数据面自己的状态）。

---

### 原则 2：网关启动时 snapshot 拉取 Redis 原始数据，运行时订阅变更事件

**职责归属**：`tokenplatform-gateway/internal/configsync/*`

**契约**：
- 网关启动顺序：**Redis 连通 → snapshot load → subscribe pub/sub → 启动 HTTP server**
- snapshot load 失败 → fail-fast（exit），不允许带不一致状态对外服务
- subscribe 期间收到的事件用于**增量更新本地缓存**，atomic swap
- 网关本地 cache 全部带 TTL（推荐 5min），防 control-server 长期挂导致 cache 永不刷新

**网关 cold-load 清单**：

| 配置 | Redis Key 模板 | 加载方式 |
|---|---|---|
| 平台默认配置 | `gw:platform_config` | GET |
| Provider 路由策略 | `gw:provider_routing_policy:*` | SCAN + MGET |
| Credential 池 | `gw:credential_pool:*` | SCAN + MGET |
| Model catalog | `gw:model_catalog:*` | SCAN + MGET |
| IP 黑名单 | `gw:ip_blocklist` | SMEMBERS |

**KeyMeta 不在 cold-load 范围**，lazy 拉取（首次请求时按 hash 查 Redis，写本地 LRU）。

**禁止**：网关直连 PG；网关从 control-server HTTP API 拉数据；网关启动忽略 snapshot 失败。

---

### 原则 3：网关只做"是否通过"校验，不算 token，不算金额，不扣减余额/限额；请求结束后发事件

**职责归属**：`tokenplatform-gateway/internal/auth/*` + `tokenplatform-gateway/internal/observe/*`

**契约**：
- 网关的金额/余额管控**简化为 boolean 准入**：
  - 读 keymeta 的 `allowance_bindings` 列表
  - `MGET gw:allow:{scope}:{scope_id}:{period}` × N
  - 全为 `"1"` → 放行；任一为 `"0"` → 拒，返回 `gw:allow_reason:*` 作为 reason
- 网关**不算 token**（不查 tariff、不算单价、不做 cost 加和）
- 网关**不扣减**（不写 `gw:allow:*`、不写 ledger、不维护任何余额状态）
- 请求结束（不论成功失败）必须发 UsageEvent，含**原料数据**（token 数、provider、model、cache_ttl、binding 列表、labels）

**保留的"防极端单次"护栏**：
- KeyMeta 上的 `MaxTokensPerCall int64`（token 计量，非金额）
- 估算 `prompt_tokens + max_tokens > MaxTokensPerCall` → 拒
- 这是 token 维度的硬上界，不涉及价格

**网关代码硬约束**：

| 模式 | 网关代码可见？ |
|---|---|
| `tariff` / `price` / `cost` / `nano` / `micro` / `currency` 类型/字段名 | ❌ 禁止 |
| `"USD"` / `"CNY"` / `"EUR"` 等货币字符串 | ❌ 禁止 |
| `MaxCostPerCallMicroUSD` | ❌ 改名 `MaxTokensPerCall` |
| `ModelPrices map[string]ModelPrice` | ❌ 删除 |
| Lua check+reserve / settle 脚本 | ❌ 删除 |
| `QuotaReservations` / `BudgetReservations` 字段 | ❌ 删除 |
| FormEvaluator / MetricEvaluator / EnforcementStrategy 接口 | ❌ 不在网关代码 |

---

### 原则 4：控制面 billing consumer 消费 UsageEvent → 算金额 → 扣减余额/限额 → 更新 DB + 翻 Redis allow flag

**职责归属**：`control-server/internal/billing/*`（参见 domain-refactor 文档）

**契约**：
- billing consumer 订阅 Redis Stream `gateway.usage_events`
- 对每个 event：
  1. 从 keymeta（缓存或 Redis）取 `allowance_bindings` 列表
  2. for each binding：
     - 加载对应 tariff（procurement 或 customer）
     - 用 FormEvaluator 算 cost / count（按 binding 的 metric）
     - 在内部 ledger（PG + 内存）扣减 remaining
     - 持久化扣减结果到 PG `billing_ledger`
     - if remaining ≤ 0 and current_allow == "1"：
       - 写 `gw:allow:{scope}:{scope_id}:{period}` = `"0"`
       - 写 `gw:allow_reason:{scope}:{scope_id}:{period}` = `"balance_depleted"`
       - publish `gw:allow:changes`
- 充值 / 周期翻转 / 手动 reset 走同一 allowance writer，保证 allow flag 唯一写入入口

**模块内部结构**（每个子包是 internal/billing/ 下的目录）：

```
internal/billing/
  consumer/        Redis Stream consumer（订阅 gateway.usage_events，ACK 模型）
  cost/
    forms/         flat / tiered / time_window / account_tier / ttl_tier / markup / composite
    evaluator.go   CostEvaluator 入口
  tariff/          从 PG 加载 procurement / customer tariff
  ledger/          PG + 内存 int64 余额（pending_reserved + settled_used）
  allowance/       唯一写入 gw:allow:* / gw:allow_reason:* 的代码
  invoice/         月结对账（异步定时任务）
  refund/          退款 / 补偿（PG 事务）
  ports.go         对其他 domain 暴露的接口
```

**外部入参/出参**：

| 方向 | 数据 |
|---|---|
| in（Kafka topic / Redis Stream） | UsageEvent |
| in（PG） | tariff / plan / customer_plan / amount_state_init |
| in（控制面其他 domain）| topup / plan_change / period_rollover 等触发 |
| out（PG） | billing_ledger / invoice / refund |
| out（Redis） | `gw:allow:*` + `gw:allow_reason:*` |
| out（pub/sub） | `gw:allow:changes` |

---

### 原则 5：控制面分析消费模块消费同一份 UsageEvent，输出统计与报表

**职责归属**：`control-server/internal/reporting/*`（或 `internal/billing/analytics/`，看团队偏好）

**契约**：
- 与 billing consumer **共享同一 Redis Stream**（`gateway.usage_events`），但**用不同 consumer group**（独立 offset / 独立 ACK）
- 各自互不影响：billing 慢 / 挂不影响 reporting；反之亦然
- reporting 职责：
  - 实时聚合（按 tenant / key / model / provider / hour / day 切片）
  - 写聚合表（PG，如 `usage_summary_hourly`、`usage_summary_daily`）
  - 派生指标（cache_hit_rate、ttfb_p99、failure_rate）
  - 异常检测（流量突增 / 失败率突增 → 告警）
  - 为 portal / ops 后台的 dashboard 提供查询服务

**reporting 不参与 allowance 决策**（不写 `gw:allow:*`），billing 才写。两者职责严格分离：billing 是"管钱的"，reporting 是"看数的"。

```
内部结构：
internal/reporting/
  consumer/        独立 consumer group: control-server-reporting
  aggregator/      多维聚合（time × scope × model × provider）
  dashboard/       为 portal/ops API 提供查询
  alert/           异常检测 + 告警
  ports.go
```

---

## 二之零、credential 解密路径（多区安全特例）

provider_credential（上游 API key）是平台所有敏感数据中最高密级的，多区集群部署下不允许明文驻留 Redis。

### 写入侧（control-server）

```
control-server compiler 编译 gw:credential_pool:{provider} 时：
- 从 PG 读 provider_credential（PG 上是 KMS 加密密文 + IV）
- 不解密，原样写入 Redis
- 每个区独立 Redis，control-server 应用层 fanout 写各区
```

Redis 上 credential 的形态：

```jsonc
gw:credential_pool:openai = [
  {
    "id": "...",
    "alias": "openai-prod-1",
    "encrypted_key": "<base64 KMS 密文>",
    "iv": "<base64>",
    "status": "active",
    "weight": 100,
    "account_label": "production",
    "org_id": "org-xxx"
  },
  ...
]
```

**KMS Key ID 不进 Redis，不进 PG**。网关 / control-server 通过环境变量持有：

```bash
KMS_KEY_ID=alias/gw-credential-key
KMS_REGION=us-east-1
```

理由：即便 Redis / PG 被攻破，攻击者拿到的是密文 + IV，无 Key ID 仍不能直接解密；且 Key ID 集中在部署配置层，便于轮换。

### 读取侧（gateway）

```
1. 启动时获取 KMS Decrypt IAM 权限（环境变量 KMS_KEY_ID + KMS_REGION）
2. 路由阶段第一次用某 credential：
   a. 从 Redis 拿 encrypted_key + iv
   b. KMS Decrypt(encrypted_key, iv, KMS_KEY_ID) → 明文
   c. 写进程内 LRU（key: credential.id，value: 明文 API key）
3. 后续命中 LRU 直接用明文
4. LRU 配置：TTL ≤ 10 min，size 上限，过期重新 Decrypt
```

明文永不落盘 / 入 log / 入 metric label / 跨进程边界。

### Dev 环境特例

```bash
KMS_BYPASS=true    # 仅 dev，明示跳过 KMS
```

- 设置后 `encrypted_key` 字段视为明文直接使用
- 生产环境启动 sanity check：如果 `KMS_BYPASS=true` 且 `ENV=prod` → fail-fast，不允许启动

### 多区部署模式

| 项 | 决定 |
|---|---|
| Redis 跨区主从 | ❌ 不用（避免密文 + 部分 metadata 跨 WAN） |
| 每区独立 Redis | ✅ control-server compiler 应用层 fanout |
| KMS Key 跨区 | 单 Key 多区 IAM 授权 或 每区独立 Key —— 由安全团队定，配置在环境变量 |
| 明文 LRU 跨区共享 | ❌ 每区 gateway 独立 LRU |

---

## 二、Redis 数据归属总表

```
                          写入方                  读取方
─────────────────────────────────────────────────────────────────────────
gw:platform_config        control-server          gateway
gw:provider_routing_policy:* control-server       gateway
gw:credential_pool:*      control-server          gateway
gw:model_catalog:*        control-server          gateway
gw:tariff:procurement:*   control-server          control-server billing（不是网关）
gw:tariff:customer:*      control-server          control-server billing（不是网关）
gw:ip_blocklist           control-server          gateway
gw:keymeta:*              control-server          gateway
gw:keymeta_by_hash:*      control-server          gateway
gw:allow:*                control-server billing  gateway
gw:allow_reason:*         control-server billing  gateway
gw:limit:user:*           gateway                 gateway       (网关自己的限流计数器)
gw:limit:provider:*       gateway                 gateway       (provider 限流计数器)
gw:rt:idempotent:*        gateway                 gateway       (幂等缓存)
gateway.usage_events      gateway                 control-server (billing + reporting)
gateway.error_events      gateway                 control-server (reporting)
gateway.health_events     gateway                 control-server (reporting)
```

---

## 三、事件 channel 总表

### 3.1 Pub/sub（配置变更通知，prod / dev 都用 Redis pub/sub）

```
channel                      发布方                          订阅方
─────────────────────────────────────────────────────────────────────
gw:config:changes            control-server compiler         gateway (configsync subscriber)
gw:keymeta:changes           control-server compiler         gateway (keymeta LRU invalidator)
gw:allow:changes             control-server billing/allowance gateway (allow flag LRU；可选)
```

### 3.2 事件 stream（业务事件，prod = Kafka，dev = Redis Stream）

**抽象层**：`internal/observe/emitter.go::EmitterBackend` interface。
- prod 实现：`KafkaEmitter`
- dev 实现：`RedisStreamEmitter`（仅本机回放调试用）
- 网关代码只 import 接口，不感知后端

```
topic / stream               发布方         订阅方 + consumer group
─────────────────────────────────────────────────────────────────────
gateway.usage_events         gateway        control-server billing/consumer   (group: cs-billing)
                                            control-server reporting/consumer (group: cs-reporting)
gateway.error_events         gateway        control-server reporting/consumer (group: cs-reporting)
gateway.health_events        gateway        control-server reporting/consumer (group: cs-reporting)
```

**Retention 由 broker 配置，不由 gateway 端控制**：
- prod (Kafka)：topic 配置 `retention.ms` / `retention.bytes`，典型 7-30 天
- dev (Redis Stream)：`MAXLEN ~ XX`（典型 10k entries，仅供本机回放）

**不允许 gateway 端硬编码 retention 数值**。

**消费组隔离**（即便 prod 用 Kafka，dev 用 Redis Stream，都遵守）：
- `cs-billing` 与 `cs-reporting` 必须是不同 consumer group
- 任一 consumer 慢 / 挂不影响另一 consumer 的消费进度

---

## 四、跨服务不变量

| ID | 不变量 | 验收 |
|---|---|---|
| **原则 1 / 写入唯一性** | | |
| INV-C1 | gateway 代码无 `SET gw:tariff:* / gw:allow:* / gw:keymeta:* / gw:platform_config / gw:credential_pool:* / gw:model_catalog:* / gw:ip_blocklist` | grep verification |
| INV-C2 | 控制面 compiler 写 Redis 后必须 publish 对应 channel | code review + lint |
| **原则 2 / 拉取顺序** | | |
| INV-C3 | gateway 启动日志顺序：`configsync ready` → `subscriber ready` → `server listening` | boot 日志测试 |
| INV-C4 | gateway 不直连 PG | grep `database/sql\|pgx\|pq` in `tokenplatform-gateway/` 0 命中 |
| INV-C5 | gateway 不调用 control-server HTTP API | grep verification |
| **原则 3 / 网关零计费** | | |
| INV-C6 | gateway 代码无 `tariff / price / cost / nano / micro / currency` 类型与字段 | grep verification |
| INV-C7 | gateway 代码无货币字符串 `USD / CNY / EUR` | grep |
| INV-C8 | gateway 代码无 Lua check+reserve / settle 脚本 | grep `eval` |
| INV-C9 | gateway 准入路径只调 `MGET gw:allow:*`，不做扣减写入 | code review |
| INV-C10 | gateway 仍发 UsageEvent，含 binding 列表 + 原料 token 数 | event schema test |
| **原则 4 / billing 唯一写 allow** | | |
| INV-C11 | `gw:allow:*` 的唯一写入代码在 `internal/billing/allowance/` | grep |
| INV-C12 | billing/cost 是唯一 import tariff forms 的 package | grep |
| INV-C13 | billing consumer 用独立 consumer group | redis 配置审计 |
| **原则 5 / reporting 独立** | | |
| INV-C14 | reporting consumer 与 billing consumer 使用不同 consumer group | redis 配置审计 |
| INV-C15 | reporting 不写 `gw:allow:*` | grep |
| **credential 安全** | | |
| INV-C16 | Redis 上 `gw:credential_pool:*` 永远是密文（除 KMS_BYPASS=true 的 dev 环境） | code review + 部署校验 |
| INV-C17 | `KMS_KEY_ID` / `KMS_REGION` 只来源于环境变量，不进 Redis 不进 PG | grep + 配置审计 |
| INV-C18 | gateway 进程外（Redis / log / metric label）永不出现上游 API key 明文 | log 审计 + metric 字段审查 |
| INV-C19 | 明文 credential 仅在网关进程内 LRU，TTL ≤ 10 min | code review |
| INV-C20 | `KMS_BYPASS=true` 与 `ENV=prod` 共存时启动 fail-fast | 启动 sanity check 测试 |
| **event 传输** | | |
| INV-C21 | gateway 事件发布走 `EmitterBackend` 接口，不硬编码 Kafka / Redis Stream 客户端 | grep |
| INV-C22 | event retention 不在 gateway 端硬编码，由 broker 配置控制 | grep `MAXLEN.*\d` / `retention` |

---

## 五、违反契约的后果

- **违反原则 1**（多服务竞写 Redis）：脏写 / 状态漂移 / 难排查
- **违反原则 2**（网关绕过 Redis 直连 PG）：耦合控制面，单点故障扩散
- **违反原则 3**（网关算钱）：复杂性回流，迁移倒退，性能退化
- **违反原则 4**（多模块写 allow flag）：余额状态不可信，扣穿/拒服并发不一致
- **违反原则 5**（billing 与 reporting 混用 consumer group）：报表延迟阻塞计费，反之亦然

---

## 六、与既有文档的关系

| 既有文档 | 契约对它的影响 |
|---|---|
| `2026-05-12-gateway-amount-enforcement-three-dimensional-design.md` | §一二保留（Scope opaque + Metric/ControlSemantic 概念有效）；§三/§四/§五（FormEvaluator/EnforcementStrategy/Lua）**全部下沉到 control-server billing**，不再在网关实现 |
| `2026-05-12-pricing-data-pipeline-design.md` | L1~L4 保留；**§L5 网关运行时全段废弃**（网关不参与 cost 计算）；§六~§九保留（适用于 control-server billing） |
| `2026-05-12-control-server-domain-refactor-design.md` | **配合本契约的落地结构**，原则 4 → billing domain，原则 5 → reporting domain |
| `2026-05-12-gateway-atomicity-decision-record.md` | 完全兼容（scope opaque 是本契约的前提） |

待后续修订两份 gateway docs 加 superseded 头注，**本契约是最终真值**。

---

## 七、一句话契约

**控制面写 Redis 发事件；网关启动拉、运行时订阅；网关只 boolean 准入不算账；控制面 billing 算账翻 flag；控制面 reporting 独立消费做报表。**

---

## 附录 A：现状差距与迁移清单（contract vs 当前代码）

本契约描述**目标态**。当前网关代码相对契约存在以下差距，按 V1/V2/V3 阶段消除。读完契约后请配合本附录与 task list 一起看。

### A.1 已对齐的（无差距）

- 控制面单写、网关只读 Redis ✅（grep 验证无 `SET.*gw:` 写入热路径 key）
- `EventEmitter` 接口（`internal/observe/emitter.go`）+ Kafka / RedisStream / Log 三实现 ✅
- BufferedEmitter 缓冲 + 同步降级 ✅
- KMS 环境变量配置 + Decryptor 接口（`PlaintextDecryptor` / `AWSKMSDecryptor`） ✅
- credential 密文 `enc:{base64}` 约定 + KMS Decrypt + LRU ✅（`catalog_loader.go:249-260`）
- ConfigSync snapshot（`LoadAll`）+ `ConfigSubscriber` 增量订阅 ✅
- KeyMeta lazy load + LRU TTL 5min ✅（`keymeta_store_redis.go:57-98`）
- 网关代码无货币字符串 USD/CNY/EUR ✅

### A.2 Redis key 命名 —— 契约与现状对齐说明

| 契约表述 | 实际 Redis 形态 | 备注 |
|---|---|---|
| `gw:keymeta`（单 Hash，field=hash） | 相同 | 已对齐 |
| `gw:keypool`（单 Hash，field=credential_id） | 相同 | 已对齐 |
| `gw:tariff:procurement:{provider}:{model}` | 现状 `gw:cfg:tariff:{version}:{model}` 且网关侧有读取 | 网关读 tariff 是 V3 要删的（见 A.3 D-5）；目标态契约 key 路径在 control-server billing 内部 |
| 其他 key（platform_config / model_catalog / ip_blocklist / allow / keymeta:changes 等） | 与契约一致 | 已对齐 |

### A.3 网关零计费 —— V3 待删清单（原则 3 目标态）

下列模块/字段当前仍在网关代码，目标 V3 阶段全部移除或重构：

| 编号 | 文件 / 字段 | 当前作用 | 目标 |
|---|---|---|---|
| **D-1** | `internal/auth/amount_reserve_evaluator.go` | Lua reserve+settle，MicroUSD 算账 | 删（下沉 control-server `billing/consumer`） |
| **D-2** | `internal/auth/amount_reserve_executor.go` | settle 执行器 | 同 D-1 |
| **D-3** | `internal/auth/balance_guardrails.go` | balance/max_cost 动态 CC 钳制 | 改 token-based 或删 |
| **D-4** | `internal/cost/cost.go` | nano 单价计算 | 删（下沉 control-server `billing/cost`） |
| **D-5** | `internal/runtime/tariff_store.go` | `gw:cfg:tariff:*` 拉取缓存 | 删（control-server billing 自加载） |
| **D-6** | `model.KeyMeta.ModelPrices` 字段 | 价格快照 | 删 |
| **D-7** | `model.KeyMeta.MaxCostPerCallMicroUSD` 字段 | 动态 CC 算式输入 | 改 `MaxTokensPerCall int64`（token 计量） |
| **D-8** | `model.KeyMeta.BalanceLowWaterMicroUSD` 字段 | 余额低水位 | 删（告警移 reporting） |

**替换/新增代码**：

| 编号 | 新代码 | 作用 |
|---|---|---|
| **N-1** | `internal/auth/allowance_check.go` | MGET `gw:allow:*` + AND，替代 amount_reserve |
| **N-2** | `model.KeyMeta.AllowanceBindings []AllowanceBinding` 字段 | 控制面告诉网关读哪几把锁 |
| **N-3** | `model.UsageEvent.AllowanceBindings` + `Labels` 字段 | billing consumer 知道扣哪些 binding |
| **N-4** | `internal/auth/single_call_cap_checker.go` | 用 `MaxTokensPerCall` 做单次封顶（token 计量护栏） |

### A.4 启动失败语义 —— 目标 fail-fast / 现状 warn-continue

| 场景 | 现状 | 目标 |
|---|---|---|
| Redis 连不上 | `mustLoadRuntimeConfig` 内 panic | 同（已 fail-fast）✅ |
| Redis 连上但某 key 缺失（如 keypool 为空） | warn + 继续启动，订阅 pub/sub 等 seed | V1 期保持 warn-continue（弱依赖控制面发布顺序）；V2 期监控覆盖率 ≥ 99.9% 持续 7 天后切 fail-fast |

理由：当前 control-server 编译产物的发布顺序对网关启动是有耦合的，强制 fail-fast 会让首次部署/系统重置变成"先有蛋还是先有鸡"的问题。

### A.5 UsageEvent 缺字段（对应任务 V1-G4）

| 字段 | 类型 | 目的 |
|---|---|---|
| `AllowanceBindings` | `[]AllowanceBinding` | billing consumer 据此扣减 |
| `Labels` | `map[string]string` | tenant_id / workspace_id / app_id / 其他业务标签 |
| `ScopeAttrs` | `map[string]string` | 可选透传，调试 / BI 用 |

加字段是纯增量，event schema contract 测试需 `GATEWAY_UPDATE_SCHEMAS=1` 同步更新 pinned schema。

### A.6 限流计数器待回填契约

`gw:limit:user:*` / `gw:limit:provider:*` 在当前代码 grep 没找到（可能在 `internal/engine/` 限流引擎内或使用其他模板）。后续核对 engine 模块实际 key 后回填契约 §二 表格。

### A.7 task list 与本附录的映射

| 附录条目 | task list 编号（修订后） |
|---|---|
| A.3 D-1~D-8 删除 | V1-G6 / V1-G7 / V1-G7 / V1-G7 |
| A.3 N-1 allowance_check | V1-G6 |
| A.3 N-2 AllowanceBindings 字段（KeyMeta） | V1-G8 |
| A.3 N-3 UsageEvent 加字段 | V1-G4（已重新解读） |
| A.3 N-4 single_call_cap_checker | V1-G7（合并） |

旧的 V1-P1 / V1-P2 / V1-P3 / V1-P4 / V1-P5 / V1-G5 任务**全部作废**（FormEvaluator / Strategy / TariffStore 整批不再在网关侧实现，下沉 control-server）。

---

## 附录 B：术语表

| 术语 | 含义 |
|---|---|
| **allow flag** | Redis 上 `gw:allow:{scope}:{scope_id}:{period}` = "1"/"0" 的 bool 锁 |
| **allowance binding** | 网关读 allow flag 所需的三元组 `(scope, scope_id, period)`，挂在 KeyMeta 上 |
| **scope attrs** | KeyMeta 上的 `map[string]string`，业务对象标签 opaque 透传 |
| **billing consumer** | control-server 的 UsageEvent 流式消费者，算 cost + 翻 allow flag |
| **reporting consumer** | control-server 的另一独立 consumer group，做聚合统计 |
| **single_call_cap** | 单次请求估算 token 数上限护栏（`MaxTokensPerCall`） |
| **EmitterBackend** | gateway 事件发布的抽象后端：prod=Kafka，dev=Redis Stream |

