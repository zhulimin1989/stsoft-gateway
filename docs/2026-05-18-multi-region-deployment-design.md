# 多区部署设计 — 美区 + 新加坡

日期: 2026-05-18
状态: 设计稿,待评审

## 1. 背景与目标

### 真实动机

终极目标:**快和稳**。其中"快"具体落到:

- **接入快**: 客户到网关的 TLS 握手延迟降到 50ms 量级
- **出口快**: 网关到亚太 provider(DeepSeek/Kimi/Doubao/Qwen/Zhipu)零跨太平洋

### 不是动机

- ❌ 容灾/DR (单区多 AZ 已经把概率压到 0.1% 以下)
- ❌ 容量(Fargate 横向扩展无瓶颈)
- ❌ 合规驻留(暂无客户合同强制要求)

### 关键洞察

对美区 provider(OpenAI/Anthropic/Gemini),**Cloudflare Anycast + 美区单网关**就能拿到大部分"快"的收益,因为:

- 用户到 Cloudflare 边缘 TLS 握手 ~30ms
- Cloudflare 到 origin 走 Argo 优化路径,~100ms
- 网关到美区 OpenAI ~20ms
- 总额外开销 ~150ms,与"SG 网关 + SG 出口跨太平洋到 OpenAI" 持平甚至更快

**SG 网关的唯一不可替代价值**: 服务"亚太用户调亚太 provider"的交集流量 —— Cloudflare 内网无法把"美区 origin → 亚太 provider"的跨太平洋绕行省掉。

---

## 2. 网关运行时数据共享模型(基于代码事实)

### 2.1 多维分析框架

不能只看"存储位置 + 共享范围"。多区决策需要十二个维度交叉判断:

| 维度 | 影响多区决策的方式 |
|---|---|
| 真值位置 | 真值在 PG → publisher 决定写到哪;真值在 Redis → 该 Redis 必须可用;真值在内存 → 丢就丢 |
| 共享范围 | 全局 / 集群共享 / 单机 |
| 一致性级别 | 强一致 → 不能跨区(RTT 杀热路径);最终一致 → 可跨区同步;无要求 → 各区独立 |
| 读写频率 | 高频读 → 必须本区;高频写 + 强一致 → 必须本区 |
| 数据量级 | 大 → 跨区复制流量贵 |
| 更新触发源 | publisher 写(可控) / 请求触发(不可控) / 后台 GC |
| 失效容忍 | fail-open / fail-closed / 必须可用 |
| 冷启动需求 | 必须预热 / 可空 |
| 生效时效 | 强实时(撤销 key)/ 分钟级 / 无要求 |
| 安全敏感度 | 含明文密钥 / 含 hash / 公开 |
| 故障爆炸半径 | 丢了影响多少请求 / 多少客户 |
| 跨区共享意愿 | 跨国客户场景下是否要跨区可见 |

### 2.2 全部数据项多维矩阵

🔴 多区高摩擦点 / 🟡 中等关注 / 🟢 多区天然友好

| 数据项 | 真值 | 一致性 | 读频率 | 写频率 | 更新源 | 失效容忍 | 时效 | 安全 | 多区策略 | 摩擦 |
|---|---|---|---|---|---|---|---|---|---|---|
| KeyMeta | PG | 因果 | 极高 | 低 | publisher | 必须可用 | 强实时(撤销) | 含 hash | 按 home_region 单写 | 🟡 |
| **KeyBalance** | PG → Redis | **强实时(财务)** | 高 | 中 | billing → publisher | fail-open(网关挂掉=客户能用) | **秒级,直接 = 钱** | 含 keyid | sticky home_region + 推荐补 PUBLISH + 阈值留 buffer | 🔴 |
| KeyPool(plaintext) | PG+KMS | 因果 | 极高 | 极低 | publisher | 必须可用 | 分钟级 | **明文密钥** | 各区独立 KeyPool | 🟢 |
| ModelCatalog | PG | 最终 | 极高 | 极低 | publisher | 必须可用 | 分钟级 | 无 | publisher fan-out 双写 | 🟢 |
| Routes | PG | 最终 | 极高 | 极低 | publisher | 必须可用 | 分钟级 | 无 | publisher fan-out 双写 | 🟢 |
| Providers | PG | 最终 | 高 | 极低 | publisher | 必须可用 | 分钟级 | 无 | publisher fan-out 双写 | 🟢 |
| PlatformConfig | PG | 最终 | 高 | 极低 | publisher | 有内存默认 | 分钟级 | 无 | publisher 按区写不同内容(限流切分) | 🟡 |
| RevokedKeys | PG | **强实时** | 高 | 中 | publisher | fail-closed | **秒级** | 含 hash | publisher 同步双写 + security channel | 🔴 |
| IPBlocklist | PG | 因果 | 高 | 低 | publisher | fail-open | 秒级 | 无 | publisher fan-out 双写 | 🟢 |
| ProviderOverrides | PG | 最终 | 高 | 中 | publisher | fail-open | 秒级 | 无 | publisher fan-out 双写 | 🟢 |
| RPM/TPM counter | **Redis** | 强一致 | **极高(每请求 INCR)** | 极高 | 网关 | fail-open | 即时 | 含 keyid | 见摩擦点 1(分层处理) | 🔴 |
| Concurrency counter | Redis | 强一致 | 极高 | 极高 | 网关 | fail-open | 即时 | 含 keyid | 同上(分层处理) | 🔴 |
| LeaseConcurrency | Redis | 强一致 | 极高 | 极高 | 网关 | fail-closed | 即时 | 含 reqid | 各区独立(请求级) | 🟢 |
| Local concurrency limiter | 内存 | 进程内 | 极高 | 极高 | 网关 | - | 即时 | 无 | 各区独立 | 🟢 |
| KeyMeta LRU 缓存 | 内存(Redis 真值) | 因果 | 极高 | 中 | 网关 | - | TTL 30s | 含 hash | 各区独立 | 🟢 |
| 延迟样本本地缓冲 | 内存 | 进程内 | 极高 | 极高 | 网关 | - | 1 分钟 flush | 无 | 各区独立 | 🟢 |
| ClusterShadow(延迟聚合) | Redis | 最终 | 高 | 中 | 网关 flusher | fail-open | 5-10s | 无 | 各区独立(本区学本区健康) | 🟢 |
| ScopedCB(circuit breaker) | 内存 + 弱同步 | 最终 | 极高 | 高 | 网关 | - | 即时 | 无 | 各区独立 | 🟢 |
| Override cache | Redis | 最终 | 高 | 中 | publisher | fail-open | 秒级 | 无 | publisher fan-out 双写 | 🟢 |
| Response store | **Redis(真值)** | **强一致** | 中 | 中 | 网关 | fail-closed | 即时 | 无 | **必须本区**(会话亲和) | 🔴 |
| Idempotency cache | Redis(真值) | 强一致 | 高 | 高 | 网关 | fail-closed | TTL 24h | 含响应快照 | 各区独立(同 key 不跨区) | 🟢 |
| Key cooling state | Redis | 最终 | 中 | 中 | 网关 | fail-open | 秒级 | 含 keyid | 各区独立 | 🟢 |
| HTTP client / 上游连接池 | 内存 | - | 极高 | - | 网关 | - | - | 无 | 各区独立 | 🟢 |
| KMS plaintext(解密后) | 内存 | - | 极高 | 极低 | publisher | - | - | **高度敏感** | 各区独立(绝不跨区) | 🟢 |
| Metrics(Prometheus) | 内存 | - | - | 极高 | 网关 | - | - | 无 | 各区独立 scrape | 🟢 |
| UsageEvent / ErrorEvent | Kafka | - | - | 极高 | 网关 | 缓冲后 fallback log | 异步 | 含 keyid | 各区独立 Kafka + MirrorMaker 汇聚 | 🟢 |

---

## 3. 多区摩擦点(必须设计回应)

### 摩擦点 1: Provider 防控限流的分层处理

**问题**: 限流 counter 真值在 Redis,Lua INCR 原子聚合 = 跨区共享必然引入 RTT 250ms,杀热路径。但限流的目的是**保护 provider 不被打挂**,不是简单的业务配额 — 不能为了热路径性能而失去防护能力。

**关键观察**: provider 看到的是**账号**或**org**,**不知道我们的 region 划分**。

四层限流真正防控的对象:

| 层级 | Scope | 防控对象 |
|---|---|---|
| upstream_key | 单个上游 key | 这个 key 自身被 provider 限速/封禁 |
| provider_account | 一个账号(可能多 key) | provider 侧账号级 rate limit |
| provider | 一个 provider 所有账号汇总 | 整个 org 级 rate limit |
| model | 一个逻辑 model | 业务层节流,与 provider 无关 |

**KeyPool 物理切分后的隐含效果**: KeyPool 各区独立(US 持账号 A/B/C,SG 持账号 X/Y/Z):
- `upstream_key` 限流: 每个 key 只存在于一个区,本区 counter 即该 key 全部流量,**自动准确**
- `provider_account` 限流: 每个账号只在一个区,本区 counter 即该账号全部流量,**自动准确**

**决策**(按层处理):

| 层级 | 多区策略 | 备注 |
|---|---|---|
| `upstream_key` | 各区独立 counter,**不切分配额**(本区即全集) | KeyPool 物理切分天然支撑 |
| `provider_account` | 各区独立 counter,**不切分配额** | 账号物理切分天然支撑 |
| `provider`(不同 org 跨区) | 各区独立 `ScopeID`(如 `openai-us-org-1` / `openai-sg-org-2`),独立 limit | 物理隔离 |
| `provider`(同 org 跨区) | 按区切分配额(US 80% + SG 20%) | 罕见;接受单区可能闲置 |
| `model` | 按区切分配额(业务自定) | 业务节流策略 |

**代价**: 仅"同 org 跨区"层有配额闲置可能,其余层物理切分天然准确。

### 摩擦点 2: RevokedKeys 强实时性

**问题**: 撤销 key 要求秒级生效(已经有独立 `gw:security:update` channel)。
跨区下,如果 publisher fan-out 异步,SG Redis 写失败而 US 已写,被撤销的 key 在 SG 仍可用 → 安全风险。

**决策**: 
- security domain 走"同步双写"路径(API 等两区都 ack 才返回 200)
- 配置类(KeyMeta、ModelCatalog 等)仍走 outbox 异步双写

### 摩擦点 3: Response Store(OpenAI Responses 有状态会话)

**问题**: `gw:responses:owner:{response_id}` 是强会话亲和。客户在 SG 创建 response,后续请求路由到 US 会找不到。

**决策**: Response 创建时,response_id 编码 region(如 `resp_sg_xxxxx` / `resp_us_xxxxx`)。
CF Worker 优先看 response_id 前缀路由,其次看 API key 前缀。

### 摩擦点 4: KeyMeta LRU 撤销传播窗口

**问题**: LRU 缓存默认 TTL 30s,撤销后这 30s 内该 key 仍可用。**单区已存在的问题**,但多区前最好修。

**决策**: LRU 改成订阅 invalidate 模式 — 收到 `gw:security:update` 立即 evict 该 key 项。

### 摩擦点 5: KMS 加密时的 region 感知

**问题**: 当前 admin-service 加密 KeyPool entry 时未必知道"这个 KeyPool 属于哪个 region"。
多区下,SG KeyPool 用 SG KMS 加密的 ciphertext 美区无法解,反之亦然。

**决策**: 
- admin-service 接受 `region` 字段,加密时选对应 region 的 KMS key
- 各区独立 KMS key,**不使用** MRK(简化,避免跨区 KMS 同步)
- 这是 admin-service 责任,publisher/gateway 不动

### 摩擦点 6: KeyBalance 传播窗口(财务高敏感)

**问题**: 

1. **当前代码状态**: gateway **不读 `gw:key_balance`**(T54 Phase 3 未上线)。balance gate 是断的,目前财务防护靠"事后追讨"。`scripts/integration_e2e/COVERAGE.md:218` 明确写着 `gateway 暂不读 gw:key_balance 做准入`。
2. **Publisher 单条 SetKeyBalance 不发 PUBLISH**(`impl.go:158-173`),只 bulk 版本发。意味着 T54 上线后 gateway 看不到事件驱动失效信号,只能轮询/TTL。
3. **多区下的额外延迟**: 计费链路 SG Gateway → SG Kafka → MirrorMaker(~1s) → US Kafka → US Billing → publisher → SG Redis,**端到端 ~2-3s 泄漏窗口**(vs 单区 ~1s)。
4. **泄漏成本**: 客户 100 RPS × $0.01/req × 3s ≈ $3/超支事件;反复触发可累积。

**决策**(按改造成本三档,推荐档 2):

| 档位 | 内容 | 窗口 | 适用 |
|---|---|---|---|
| 档 1 | 业务侧 95% 阈值预警 + 接受 ~3s 窗口 | ~3s | 客户超支罕见,改造成本受限 |
| **档 2(推荐)** | publisher 单条 SetKeyBalance 补 OpPublish(走 `gw:security:update` 通道)+ gateway BalanceGate 实现 HGET + LRU + 事件驱动 evict | ~100-500ms | T54 上线时一并做 |
| 档 3 | 在档 2 基础上,balance depletion 走"同步双写"(类 RevokedKeys) | ~200ms | toC/freemium 场景,大客户高 RPS |

**行动建议**:
- **立即(独立于多区)**: 修 publisher 单条 SetKeyBalance/DeleteKeyBalance 加 OpPublish。
- **T54 Phase 3**: BalanceGate 走档 2 方案。
- **多区上线时**: 监控"事件→balance flip→网关感知"端到端延迟,超过 500ms 报警。

---

## 4. 部署拓扑

```
                    [全球用户]
                        │
                        ▼
         ┌──────[Cloudflare Anycast 边缘]──────┐
         │   (TLS 终止 + Argo 优化路径 + 健康检查)
         │
         │   ┌─ Worker: 路由决策
         │   │   ① 看 response_id 前缀(resp_us / resp_sg)
         │   │   ② 否则看 API key 前缀(tk-us / tk-sg)
         │   │   ③ 否则默认 US Pool
         │   │
    ┌────┴───┴────┐                ┌────────────┐
    ▼             ▼                ▼            ▼
[US ALB]      [US ECS]         [SG ALB]    [SG ECS]
    │             │                │            │
    │      [US Gateway pods]       │     [SG Gateway pods]
    │             │                │            │
    │             ├── US Redis ────│            ├── SG Redis
    │             ├── US Kafka     │            ├── SG Kafka
    │             ├── US KMS       │            ├── SG KMS
    │             └── US ECR       │            └── SG ECR (cross-region replication)
    │                              │
    └──── PG (US, single writer) ──┘
              │
              ▼
       [Publisher (US)]
              │
              ├─ API Server (admin/user/billing/sre)
              └─ Outbox Worker (按 target_region 写两区 Redis)
              │
              ▲
              │
       [Billing Service (US 单实例)]
              │
              ├─ 消费 US Kafka(原生 + SG 镜像)
              └─ 检测超支 → 调 publisher.SetKeyBalance
```

### 4.1 核心属性

- 网关代码两区**同一镜像**,行为完全一致,只读 `GATEWAY_REGION` env 写进 UsageEvent
- 控制面(PG + Publisher API + Billing)单写美区 —— 真值唯一,无双写冲突
- 数据面(Redis/Kafka/KMS)各区独立 —— 热路径零跨区调用
- 客户用 API key 前缀粘性绑定 home region —— 无 session cookie,无 KV 查询延迟
- Response 有状态会话用 response_id 前缀做二级 sticky

### 4.2 数据归属决策表

| Redis 资源 | 写哪个区 | 决策依据 |
|---|---|---|
| `gw:keymeta` | 单区(home_region) | 创建时客户选 / 合同约定 |
| `gw:key_balance` + reason + revision | 单区(随 KeyMeta) | 跟着 home_region;由 US Billing 经 publisher 写入 |
| `gw:revoked_keys` | **同步双区写** | 安全强实时,失败不可容忍 |
| `gw:ip_blocklist` | 双区(异步) | 全局生效 |
| `gw:model_catalog` | 双区 | 全局产品定义 |
| `gw:routes` | 双区 | 路由策略全局 |
| `gw:keypool:{provider_id}` | 按 provider × region 切分 | 不同账号 key 各自写各自区 |
| `gw:keypool_meta` | 随 keypool | 同上 |
| `gw:providers` | 双区 | provider 定义全局 |
| `gw:platform:config` | 双区,**Policies 内容按区切分** | 限流配额按层处理(见摩擦点 1) |
| `gw:routing:overrides` | 双区(异步) | 临时路由 override |
| `gw:responses:owner:{rid}` | 单区(创建区) | response_id 编码 region,后续请求 sticky |

---

## 5. 数据流路径

### 5.1 请求路径(SG 用户调亚太 provider 的典型场景)

```
[SG 用户] tk-sg-abc... → CF Edge(SG) ─Worker→ SG ALB → SG ECS pod
                                                        │
                                                        ├─ 读 SG Redis: KeyMeta、KeyBalance、KeyPool、ModelCatalog、Routes、PlatformConfig
                                                        ├─ Lua CombinedProviderGate: SG Redis 上的限流 counter
                                                        ├─ KMS Decrypt(启动时一次) ← SG KMS
                                                        ├─ HTTP 出口到 provider(亚太 ~30ms,美区 ~200ms)
                                                        └─ UsageEvent → SG Kafka(MirrorMaker2 → US Kafka 汇聚分析)
```

### 5.2 配置发布路径(双区版 outbox)

```
[admin 调 publisher API: 写 KeyMeta(home_region="sg")]
         │
         ▼
[Publisher.commit()] → PG publisher_outbox (每行带 target_region)
         │
         ▼
[Outbox Worker tick] ClaimDue() FOR UPDATE SKIP LOCKED
         │
         ▼
[runOne(row)] 根据 row.target_region 选 Redis client
         │
         ├─ target_region="us"   → US Redis HSet / Publish gw:config:update
         ├─ target_region="sg"   → SG Redis HSet / Publish gw:config:update
         └─ target_region="all"  → 两区都写(配置类全局资源)
         │
         ▼
[各区 Gateway ConfigSubscriber] 收到本区 channel → Apply 增量更新
```

### 5.3 安全更新同步路径(撤销 key)

```
[admin 调 publisher: AddRevokedKey(hash, home_region="sg")]
         │
         ▼
[Publisher.PublishRevokedKey] 不走 outbox,直接同步
         │
         ├─ 同步 SADD + PUBLISH 到 SG Redis ─┐
         ├─ 同步 SADD + PUBLISH 到 US Redis ─┤(双区都成功才返回)
         │                                    │
         ▼                                    ▼
       任一失败 → 返回 5xx,客户端重试        都成功 → 返回 200
         │
         ▼
[各区 Gateway] gw:security:update channel 收到 → UpdateRevokedSet + LRU 立即 evict
```

### 5.4 计费闭环路径(事件 → balance flip)

```
[SG Gateway 处理客户请求] 
         │
         ▼ UsageEvent → SG Kafka
         │
         │ MirrorMaker 2 (SG → US,单向,~1s 滞后)
         ▼
[US Kafka topic "usage-events"]  ← 包含 US 原生 + SG 镜像
         │
         ▼
[US Billing Service]
         │
         ├─ 按 tenant_id 聚合 spend
         ├─ 更新 Billing PG (US)
         └─ 阈值触发 → publisher.SetKeyBalance(key_id, false, "balance_depleted")
                          │
                          ▼
[Publisher 从 PG 查 key home_region]
                          │
                          ▼
[Outbox row target_region=该 key 的 home_region]
                          │
                          ▼
[Worker → 对应区 Redis HSet gw:key_balance + PUBLISH gw:security:update(档 2)]
                          │
                          ▼
[对应区 Gateway] BalanceGate(T54 上线后)→ HGET 命中 "0" → 拒绝

端到端延迟(档 2): ~100-500ms
端到端延迟(档 1): ~2-3s
```

---

## 6. Billing Service 部署

### 6.1 结论:US 单实例

**Billing 不分区,与 Publisher 同处美区**。理由:

- **余额是 tenant 维度**,billing 必须聚合一个 tenant 的全部消费才能判断超支
- **简化更多**: 一套部署、一套配置、一套监控;tenant 跨区迁移不动 billing 数据
- **PG 共址**: Billing 自有 PG 与 Publisher PG 同区(可同库不同 schema)

### 6.2 数据流

```
[SG Gateway] ──UsageEvent──→ [SG Kafka]
                                  │
                                  │ MirrorMaker SG → US (单向,~1s 滞后)
                                  ▼
[US Gateway] ──UsageEvent──→ [US Kafka]
                                  │
                                  ▼
                      [Billing Service (US 单实例)]
                                  │
                        ┌─────────┼─────────┐
                        ▼         ▼         ▼
                    消费事件   写 Billing PG  调 publisher.SetKeyBalance
                                                  │
                                                  ▼
                                          [Publisher (US)]
                                                  │ outbox 按 home_region 写
                                        ┌─────────┴─────────┐
                                        ▼                   ▼
                                  [SG Redis]           [US Redis]
                                        │                   │
                                        ▼                   ▼
                                  [SG Gateway 读]      [US Gateway 读]
```

### 6.3 关键边界条件

| 边界场景 | 行为 | 缓解 |
|---|---|---|
| MirrorMaker 滞后增大(~10s) | billing 看到的 tenant spend 过期,超支检测延迟 | 监控 lag,业务侧 95% 阈值留 buffer |
| 跨区链路完全中断 | SG Kafka 本地堆积,US Billing 看不到 SG 流量,链路恢复后批量发现超支 | 设跨区 SLA 报警;故障窗口的财务泄漏接受 |
| Tenant 跨区迁移 | tenant_id 不变,billing 数据不迁,只更新 home_region 指针 | publisher 负责迁 Redis,billing 无感 |
| Billing Service 故障 | UsageEvent 在 Kafka 堆积,无新 balance flip → 客户继续可用(fail-open) | 这是"客户挂掉网关、billing 挂客户能用"的可用性优先级 |
| 单区客户不受跨区故障影响 | 故障域天然隔离(美区客户用美区,SG 客户用 SG) | 设计选择 |

### 6.4 Billing PG 表设计要点

- 部署: US 单实例 RDS,与 publisher PG 可同库可分库
- 关键表: `tenant_balance`(tenant_id, balance_micro_usd, threshold), `spend_transactions`(tenant_id, key_id, region, amount, ts), `recharge_events`
- `region` 字段用于**事件归因和分析**,不参与主键
- 与 publisher PG 关系: 各自独立 schema,通过 tenant_id / key_id 关联

### 6.5 关键 SLA

- MirrorMaker SG → US lag < 2s(p99)
- 超支检测到 balance flip 端到端 < 5s(档 1) / < 500ms(档 2)
- Billing 故障 = fail-open,不影响热路径

### 6.6 何时升级为多区 Billing

延后到出现以下任一信号:

- tenant 数 > 100 万,聚合压力大
- 合规要求某国家计费数据本地落地
- 业务要求超支检测窗口 < 1s(MirrorMaker 滞后不可接受)

**当前阶段(< 10 万 tenant)绝对不需要**。

---

## 7. Kafka 多区设计

### 7.1 结论:各区独立 MSK + MirrorMaker 单向 SG → US

```
[SG Gateway] → SG MSK(本区 < 5ms 写延迟)
                   │
                   │ MirrorMaker 2 (异步单向,topics: usage-events / error-events / upstream-health-events)
                   ▼
[US Gateway] → US MSK ← MirrorMaker 镜像 SG 数据
                   │
                   ▼
            [下游: 计费 / 分析]
```

### 7.2 为什么不集中写美区 Kafka

| 方案 | 评价 |
|---|---|
| 各区独立 MSK + MirrorMaker(推荐) | 本区写延迟 < 5ms;跨区断连不影响本区写;成本可控 |
| SG 直接写美区 MSK | 每事件 200ms 跨区写;跨区断连 SG 完全无法上报;流量费用更高 |
| 全局共享 MSK Cluster | MSK 不支持跨区集群,**物理不可行** |

### 7.3 MirrorMaker 配置要点

- **单方向 SG → US**: 不双向同步(避免事件环)
- **topics**: usage-events / error-events / upstream-health-events
- **sync interval**: 100ms 批
- **replication factor**: 3(US 侧)
- **lag 监控阈值**: 2s 报警,10s 升级

### 7.4 网关代码影响:零改动

`internal/observe/emitter.go` 当前的 BufferedEmitter:
- KafkaEmitter 持有一个 producer 连本区 MSK
- 每个事件 chan 缓冲后异步写,溢出 fallback 到 slog

部署时设环境变量即可:
```
KAFKA_BOOTSTRAP_SERVERS=sg-msk.amazonaws.com:9092  # SG 区
KAFKA_BOOTSTRAP_SERVERS=us-msk.amazonaws.com:9092  # 美区
```

### 7.5 与 Redis 的对比

| 维度 | Redis(状态) | Kafka(事件) |
|---|---|---|
| 读模式 | 高频读(每请求多次) | 不读(只生产) |
| 写模式 | 强一致 atomic | 异步 append |
| 跨区共享意愿 | 必须本区(热路径) | 本来就该本区(异步) |
| 跨区同步必要性 | 部分配置类需要 | 仅离线分析需要 |
| 多区方案 | 各区独立 + publisher 双写 | 各区独立 + MirrorMaker |

**Kafka 的多区设计反而比 Redis 简单**: 不需要 publisher 双写、不需要强一致同步、不需要事务保证。MirrorMaker 是 Kafka 生态标准组件。

---

## 8. 代码改造清单

### 8.1 网关侧(`tokenplatform-gateway`)

| # | 文件 | 改动 | 工作量 |
|---|---|---|---|
| 1 | `internal/model/events.go` UsageEvent | 加 `Region string` 字段 | 5 分钟 |
| 2 | `internal/observe/process_event_builder.go` | 写入 `event.Region = observe.GetProcessRegion()` | 5 分钟 |
| 3 | `internal/runtime/response_store.go` | 生成 response_id 时加 region 前缀 | 1 小时 |
| 4 | `internal/auth/keymeta_store_redis.go` | LRU 收到 security_update 立即 evict 对应项 | 半天 |
| 5 | (T54 Phase 3,独立任务)`internal/auth/balance_gate.go` | BalanceGate 实现 HGET + LRU + security_update evict | 1-2 天 |
| 6 | (零代码)`cmd/gateway/wire_routing.go` 已经读 `GATEWAY_REGION` | 部署 SG 时设对 env | 0 |

**网关侧总工作量(不含 T54): 1 个工作日**。
**含 T54 BalanceGate: 2-3 个工作日**(可与多区并行)。

为什么这么少:代码已经具备的能力
- `routing.ResolveRegion()` 已经从 env 读 region
- `observe.SetProcessRegion()` 已经能写全局 region 标签
- 限流/KeyPool/ModelCatalog 全部从本区 Redis 读 — 本来就是 region-local
- KMS 已支持 region 参数
- Kafka/Redis client URL 已经走配置,无硬编码

### 8.2 Publisher 侧(`tokenplatform-publisher`)

| # | 内容 | 工作量 |
|---|---|---|
| 1 | `internal/config/config.go` 多 Redis target 配置(`[redis.us]` / `[redis.sg]`) | S |
| 2 | `cmd/publisher/main.go` 初始化 `RegionRedis` 多 client | S |
| 3 | `migrations/0003_add_target_region.up.sql` outbox 表加 `target_region` 列 | XS |
| 4 | `internal/outbox/outbox.go` `OutboxRow` struct 加 `TargetRegion string` | XS |
| 5 | `internal/outbox/worker.go` `runOne` 按 target_region 选 client;`"all"` 走 fanout 路径 | M |
| 6 | `internal/publisher/impl.go` 各 Unit 方法决定 target_region | M |
| 7 | `internal/types/dataplane.go` `KeyMeta` 加 `HomeRegion string` 字段 | XS |
| 8 | `internal/api/user_handlers.go` 创建 key API 接受 `home_region`,编码到生成的 raw key 前缀 `tk-us-` / `tk-sg-` | S |
| 9 | **安全双写改造**: `PublishRevokedKey` 等 security 方法绕过 outbox 直接同步双写,等两区都 ack 才返回 | M |
| 10 | `PlatformConfig` 写入按区写不同 Policies(限流分层切分) | S |
| 11 | **balance 补 PUBLISH(独立任务,T54 前置)**: 单条 `SetKeyBalance` / `DeleteKeyBalance` 追加 OpPublish(走 `gw:security:update`) | XS |

**Publisher 侧总工作量: 6-7 个工作日**(含 #11)。

### 8.3 Billing 侧

- 消费 US Kafka(支持 SG MirrorMaker 后的合并事件流)
- tenant balance 聚合时按 tenant_id 不区分 region(events 已含 region 字段用于审计)
- 调 publisher API 时不需要传 region(publisher 从 PG 查 key.home_region)
- 估算工作量: 0-1 天(基本无改动,前提是 billing 已经按 tenant 聚合)

### 8.4 admin-service 侧(本仓外)

- 加密 KeyPool entry 时按 KeyPool.region 选对应 region 的 KMS key
- 各区独立 KMS key,**不使用 MRK**
- 工作量约 1-2 天(需与 admin-service owner 同步)

### 8.5 Cloudflare 侧

- Worker 实现路由逻辑(优先级: response_id 前缀 → API key 前缀 → 默认 US)
- 健康检查 + 自动 failover(home region 故障切对方,但 SG 客户在 US 找不到 KeyMeta → 401,是预期降级)
- ALB Pool 配置(US + SG)

工作量约 1 天。

---

## 9. 故障模式与降级

| 故障 | 影响范围 | 自动降级行为 | 手工干预 |
|---|---|---|---|
| SG ECS 全挂 | SG 客户 | CF Worker 检测 → 路由到 US origin → SG 客户 KeyMeta 不在 US → 401 | 临时迁移 KeyMeta 到 US,或返回 503 |
| SG Redis 挂 | SG 客户 | 网关 fail-open(限流跳过)+ 内存中已加载配置仍可用 | 修 SG Redis;短期可手动把 outbox 重放到备用 Redis |
| US Publisher 挂 | 两区配置停止更新 | 网关内存中既有 KeyMeta/KeyPool 继续服务 | 重启 publisher;PG 是真值无丢失 |
| US PG 挂 | publisher 写入失败 | API 返回 500,但已 publish 的配置仍生效 | 修 PG,outbox 自动重放 |
| US Billing 挂 | 新 balance flip 停止 | Gateway 看到上次状态,客户可继续使用(fail-open) | 重启 billing,事件 Kafka 中无丢失 |
| 跨区网络分区 | publisher worker 写不到对方 Redis;MirrorMaker 滞后 | outbox 该 region 的 row 重试堆积;billing 看不到对方区事件 | 网络恢复后自动追齐;security 同步写会 500 |
| Cloudflare 故障 | 全平台接入受影响 | Cloudflare 自身 anycast 冗余 | 切 DNS 直指 ALB(应急) |
| KMS 故障 | 该区新启动 pod 无法解密 KeyPool | 已运行 pod 内存中明文仍可用 | 等 KMS 恢复 |

**关键设计**: 任何单点故障都不会丢数据 — PG 是真值 + outbox 重放 + Redis 是可重建缓存 + Kafka 是事件持久化。

---

## 10. 分期实施

| 阶段 | 内容 | 时长 | 美区上线影响 |
|---|---|---|---|
| **0. 网关无害化改造 + balance 修补** | UsageEvent.Region + response_id 加前缀 + LRU evict on security_update + publisher 补 SetKeyBalance OpPublish | 2 天 | 无 |
| **1. (并行)T54 BalanceGate** | 网关 BalanceGate 实现 + e2e 验证 | 2 天 | 无(开启 balance 准入) |
| **2. Publisher 多 Redis 改造** | 配置 + worker selector + target_region 列迁移(默认全 "us") | 3 天 | 无 |
| **3. Publisher API 加 home_region** | KeyMeta.HomeRegion 字段 + raw key 前缀编码 + 老 key 兼容 | 1 天 | 无 |
| **4. Publisher 安全同步双写** | PublishRevokedKey 等绕过 outbox 双写 | 1 天 | 无(美区单区无差异) |
| **5. admin-service KMS region 化** | 加密时按 region 选 KMS key | 1-2 天 | 与 admin-service 协调 |
| **6. SG 基础设施** | VPC / ALB / ECS / SG Redis / SG Kafka + MirrorMaker / SG KMS / SG ECR replication / TGW | 3 天 | 无 |
| **7. SG Gateway 部署** | 部署 SG ECS,内部压测(`GATEWAY_REGION=ap-southeast-1`),测试 KeyMeta home_region="sg" | 2 天 | 无 |
| **8. Cloudflare 配置** | Worker + LB + 健康检查,白名单测试 1% | 2 天 | 可回滚(Worker 强制 US) |
| **9. 灰度放量** | 1% → 10% → 50% → 100%(每档观察 24h:p99、错误率、跨区 publisher 同步延迟、balance 链路延迟) | 5 天 | 可回滚 |

**总计**: 22 天有效工时,~5 周完成。

---

## 11. 关键设计决策汇总

| # | 决策项 | 选择 | 理由 |
|---|---|---|---|
| 1 | Gateway 是否要 region-aware? | 不要,只加 UsageEvent.Region 1 个字段 | 路由信息上移到 Cloudflare,网关保持 region-agnostic 最干净 |
| 2 | 用户 sticky 形式? | API key 前缀编码(`tk-us-` / `tk-sg-`) | CF Worker 零查询路由,简单可靠 |
| 3 | Publisher 单实例还是多实例? | 单实例(美区),多 Redis client | 控制面真值唯一,无双写冲突 |
| 4 | Billing 单实例还是多实例? | 单实例(美区),消费 US Kafka(含 SG 镜像) | tenant 聚合需求,简化部署 |
| 5 | RPM/TPM 跨区策略? | **分层处理**:upstream_key/account 物理切分天然准确,provider 不同 org 独立 ScopeID,同 org 跨区切分配额 | 防控目标是 provider,按物理映射处理 |
| 6 | KeyPool 跨区还是切分? | 物理切分,不同账号 key 各开各区 | 避免 provider 侧 rate limit 合并 |
| 7 | 全局资源(ModelCatalog/Providers)? | 双区 fan-out | 全局产品定义 |
| 8 | 安全资源(RevokedKeys)? | 同步双写,等两区 ack | 安全强实时,异步窗口风险大 |
| 9 | Balance 传播? | 档 2:补 publisher PUBLISH + 网关事件驱动 evict | 财务高敏感,~100-500ms 窗口 |
| 10 | Response Store? | 必须本区 + response_id 编码 region 做二级 sticky | 强会话亲和 |
| 11 | KMS? | 各区独立 KMS key,**不用 MRK** | 安全隔离,简化设计 |
| 12 | Kafka? | 各区独立 MSK + MirrorMaker 单向 SG → US | UsageEvent 汇聚到美区分析 |
| 13 | PG? | 美区单写,publisher/billing 都不下沉 | SG 无 PG 节点,简化运维 |
| 14 | 灰度策略? | CF Worker 按前缀 + 比例参数路由 | 可精细控制 + 快速回切 |

---

## 12. 未解决的开放问题

### 12.1 跨国客户的多区同时使用

当前方案:一个 API key 绑定一个 home_region。跨国客户(在美区 + SG 都有办公室)只能创建两个不同 home_region 的 key,各自路由各自快。

**未来可能演进**: tenant 级别 sticky(同一 tenant 多个 key 都路由到 tenant.home_region),需要 Cloudflare KV 维护 `key_hash → tenant_id → region` 映射,Worker 加 10ms KV 查询延迟。

**当前阶段不做** —— 因为绝大多数 B2B 客户单一区就够,延后到有需求时再升级。

### 12.2 客户搬家(home_region 切换)

如果客户从 US 搬到 SG,需要:
- publisher 把 KeyMeta 从 US Redis 删,SG Redis 写
- billing 数据不动(在美区,通过 tenant_id 追踪)
- raw key 前缀已固定,客户感知"我的 key 现在路由到 SG 了"
- 但前缀 `tk-us-xxxxx` 仍然走 CF Worker → US ALB → US Gateway → 找不到 KeyMeta → 401

**解决**: 客户搬家 = 重发 key。或者 publisher 在搬家时同时往两区写,过渡期内两区都能用,过渡期结束删 US 那份。这是运营层面动作,代码无需特殊支持。

### 12.3 SG 区域选址

新加坡覆盖 SG/HK/JP/AU/部分东南亚。中国大陆用户走不走 SG? 走的话延迟改善 50%(vs 美区);不走的话,客户体验取决于客户的网络出口。**默认走 SG**,客户可显式申请 US 前缀绕开。

### 12.4 同一 OpenAI org 跨区使用

如果运营上无法分别开 US/SG 独立 org(例如只能用一个 enterprise plan),provider 全局限流会出现配额切分的资源闲置问题(摩擦点 1)。**建议运营优先开独立 org**,避免这个问题进入工程层。

---

## 13. 参考代码

- 网关 region 读取: `cmd/gateway/wire_routing.go:57`、`internal/routing/region.go:30-48`
- ConfigSubscriber 订阅链路: `internal/runtime/config_subscriber.go:56-120`
- Lua 限流原子 eval: `internal/providerctl/combined_gate.go:16-63, 138`
- Publisher outbox worker: `tokenplatform-publisher/internal/outbox/worker.go:158-202`
- Publisher API impl: `tokenplatform-publisher/internal/publisher/impl.go:67` 等各 Unit
- Publisher KeyBalance(注意 PUBLISH 缺失): `tokenplatform-publisher/internal/publisher/impl.go:158-219`
- Response Store: `internal/runtime/response_store.go:38-100`
- 安全 channel 设计: `internal/auth/revoked_keys.go:13-32`
- BalanceGate 当前状态(未上线): `scripts/integration_e2e/COVERAGE.md:218`
- Kafka emitter: `internal/observe/emitter.go:13-70`
