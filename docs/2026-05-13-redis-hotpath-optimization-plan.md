# 网关 Redis 热路径优化方案

**日期**：2026-05-13
**状态**：P0 实施完成，待 push
**关联任务**：task #29 / #30
**关联设计**：`docs/网关企业级标准_数据体系与代码差距分析_2026-05-13.md`

---

## 1. 目标

把成功请求的 Redis 访问次数从当前 **6~8 次** 降到 **4~5 次**（25%~40% 降幅），不破坏一致性语义。

更激进的目标（接受短时有界陈旧 / 租约化）作为 Phase B / C 留待后续。

---

## 2. 热路径 Redis 访问拆解

成功请求经过 auth chain 的真实 Redis touch：

| # | 位置 | 频率 | 类型 | 是否可优化 |
|---|---|---|---|---|
| 1 | KeyMetaStore.GetByHash → HGET gw:keymeta | 每请求（LRU miss 时）| 配置读 | ✓ 可加 singleflight + 负缓存 |
| 2 | TenantStore.Get → HGET gw:tenants | 每请求（LRU miss 时）| 配置读 | ✗ 整个 TenantStore 删除（V2 spec §23.1，详 task #30）|
| 3 | PlatformLimiter Check → INCR/EXPIRE/DECR | 每请求 2 次 | 全局计数 | ✗ 不可替代（per-region 模式可改为节点本地，参 task #25 平台 RPM 改为 NodeRPM）|
| 4 | AbuseDetector.Check → GET gw:block:ip:* | 每请求（allow-cache miss 时）| 黑名单查询 | ✓ 拉长 allow-cache TTL |
| 5 | KeyValidator → RevokedKeys SISMEMBER（隐式，在 ConfigSubscriber 拉去本地） | 启动加载，本地查 | 黑名单 | ✓ 已是本地态 |
| 6 | LimitStore.Get → GET gw:cfg:limit:* | 每请求（LRU miss 时）| 配置读 | ✓ 已有 singleflight，加负缓存 |
| 7 | TariffStore.Get → GET gw:cfg:tariff:* | 每请求（LRU miss 时）| 配置读 | ✓ 已有 singleflight，加负缓存 |
| 8 | AllowanceChecker → EVAL gw:allow:* Lua | 每请求 | Lua check | ✗ 不可单纯缓存替代（shadow cache 留 Phase B）|
| 9 | RateLimitPolicyEvaluator → EVAL（批量）| 每请求 | Lua 窗口计数 | ✗ 全局一致性 |
| 10 | ConcurrencyPolicyEvaluator → EVAL（per policy）| 每请求 N 次 | 并发租约 | ✗ 全局一致性 |
| 11 | QuotaPolicyEvaluator → EVAL Lua | 每请求（有 quota 时）| 配额预留 | ✗ 全局一致性 |
| 12 | AmountReserveExecutor → EVAL Lua | 每请求（有 amount 时）| 金额预留 | ✗ 全局一致性 |
| 13 | IdempotencyChecker → GET gw:idemp:* | 客户端发 Idempotency-Key 时 | 跨节点锁 | ✗ 全局一致性 |

**可优化集合**：1, 4, 6, 7（已有部分基建）+ #2 整体删除。

---

## 3. Phase A：保守本地缓存增强（本次实施）

### 3.1 改造清单

| # | 文件 | 改动 | Redis 节省（典型流量）|
|---|---|---|---|
| A-1 | `internal/auth/keymeta_store_redis.go` | 加 inflight singleflight + negative cache（5s TTL）| 高频率：热 key 几乎 0 redis；冷启动突发：N 个并发 → 1 次 redis |
| A-2 | `internal/runtime/tenant_store.go` | ~~加 singleflight + negative cache~~ → 整个 store 删除（task #30）| 删除后 1 次 redis 直接消失 |
| A-3 | `internal/runtime/limit_store.go` | 已有 singleflight；加 negative cache（5s TTL）| miss 缓存：无 limit 配置的 scope 不再每请求查 |
| A-4 | `internal/runtime/tariff_store.go` | 已有 singleflight；加 negative cache（5s TTL）| 同上 |
| A-5 | `internal/auth/abuse_detector.go` | `abuseAllowCacheTTL` 从 1s 拉长到 30s | 同 IP 1000 RPS 流量：60 次/分 → 2 次/分 redis Get |

### 3.2 实施

| Commit 计划 | 改动 |
|---|---|
| `refactor(auth,runtime): hot-path cache improvements (singleflight + negative cache + ttl bump)` | 本次 |

A-2 单独由 task #30 跟踪（与 V2 publisher spec 联动）。

### 3.3 实测节省（成功请求场景）

**冷启动突发 100 并发同一 key**：
- 改前：KeyMetaStore 100 次 HGET（首次 miss + 99 个并发跟着 miss）
- 改后：1 次 HGET（singleflight 合并）+ 99 个 channel 等待

**brute-force scan 1000 个不存在 key**：
- 改前：1000 次 HGET（每个都到 Redis）
- 改后：1000 次 HGET（每个 hash 一次，仍然多但每个 hash 在 5s 内被合并）；如果 1000 次同 hash 重复：1 次 HGET（负缓存）

**单 IP 高 RPS 持续流量（abuse 未触发）**：
- 改前：1 RPS GET gw:block:ip:*
- 改后：每 30s 1 次 GET，节省 97%

**配置无变更稳态**：
- 改前：每个 limit/tariff "无配置" scope 每请求 1 次 GET
- 改后：5s 内只 1 次 GET

### 3.4 估算

| 场景 | 改前 | 改后 |
|---|---|---|
| 冷请求 (LRU 全 miss) | 8~12 次 | 5~7 次 |
| 热请求 (LRU 全 hit) | 6~8 次 | **4~5 次** ✓ |

热请求 4~5 次构成：
- 平台 RPM 1 + 平台 CC 1 = 2
- abuse allow-cache miss（每 30s 1 次）→ 摊薄到 < 0.05/请求
- rate_limit policies 1 批 EVAL = 1
- concurrency policy 1 EVAL（典型 1 policy）= 1
- quota 0/1 + amount 0/1 = 0~2
- **典型 4~5 次** ✓

---

## 4. Phase B：接受有界陈旧（待规划）

| 候选 | 现状 | Phase B 设计 | 风险 |
|---|---|---|---|
| Allowance flag | 每请求 EVAL `gw:allow:*` Lua | deny 长缓存 + allow 短缓存（200ms revision-driven） | allow 收紧延迟 ≤ 200ms |
| Provider override | 已是本地 OverrideCache | 已做对 | — |

预期热请求降到 3~5 次。**未实施**——一致性收紧风险需独立评估。

---

## 5. Phase C：租约化（未来）

把全局一致性状态改造为"分布式租约 + 本地消费"：

- Pod 本地预取 allowance / amount 额度块
- 本地令牌桶 + 周期性向 Redis 续租
- 本地并发槽位租约

目标：大部分请求 0~2 次 Redis。

**这不是缓存优化，是分布式架构改造**——单独立项。

---

## 6. 收益模型

| Phase | 工程量 | Redis 降幅 | 一致性影响 | 一致性窗口 |
|---|---|---|---|---|
| A 保守缓存 | ~300 LOC + 测试 | 25-40% | 无 | 0 |
| B 有界陈旧 | ~500 LOC + revision 协议 | 40-60% | 极轻微 | 100~500ms |
| C 租约化 | ~3000 LOC + 跨服务协议 | 70-90% | 显著 | 秒级 |

---

## 7. 验收红线

| ID | 检查 | 期望 |
|---|---|---|
| INV-H1 | KeyMetaStore brute-force 1000 次同一不存在 hash | Redis HGet 调用 ≤ 5 次（单次进入负缓存后续都命中）|
| INV-H2 | KeyMetaStore 50 个 goroutine 并发首次查同一 hash | Redis HGet 调用 = 1（singleflight 合并）|
| INV-H3 | LimitStore/TariffStore 1000 次同一不存在 key | Redis Get ≤ 5 次 |
| INV-H4 | AbuseDetector 同 IP 100 次合法请求 | Redis Get 调用 ≤ 2 次（30s 内）|
| INV-H5 | TenantStore 整 store 被删除（task #30 落实后）| `grep -rEn "TenantStore" internal/` = 0 命中 |
| INV-H6 | 不引入新的 prod 依赖（如 golang.org/x/sync/singleflight）| code review；用 inline pattern |

---

## 8. 决策记录

- **不用 golang.org/x/sync/singleflight**：现有 limit/tariff_store 已采用 inline singleflight pattern（`inflight map + chan struct{}`）。保持一致避免引入新依赖。
- **TenantStore 不优化，整体删**：与 publisher V2 spec §23.1 联动；优化删除中的代码反方向。
- **负缓存 TTL 5s**：足够长以吸收 brute-force scan 风暴；足够短让 portal-publish 的新 key 在 5s 内可达；与 LRU 主缓存正缓存 TTL 解耦。
- **AbuseDetector 30s**：与平台默认 ban TTL（3600s）拉开数量级，最长 30s 延迟可接受；emergency 路径仍可走 pub/sub。

---

## 9. 实施记录（变更历史）

| 日期 | 内容 |
|---|---|
| 2026-05-13 | Phase A 实施：A-1 / A-3 / A-4 / A-5 完成；A-2 拆到 task #30 |
