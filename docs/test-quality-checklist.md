# 测试质量清单（gateway 项目强制基线）

> 2026-05-24 立项。背景：当轮 31 项审计发现里，大量 bug 通过现有测试套**跑了几个月没暴露**。本清单把"测试要做到什么程度"从经验主义改成可勾选项。
>
> 关联文档：
> - [`docs/2026-05-24-gateway-deep-review.md`](2026-05-24-gateway-deep-review.md) — 31 项审计发现
> - [`docs/event-schema-evolution.md`](event-schema-evolution.md) — schema 演进规则
> - `CLAUDE.md` §完成的定义 — 已有的 commit 前自检

---

## 1. 为什么需要

回顾审计 31 项发现，**测试为什么没抓到**的原因可分五类：

| 类 | 数量 | 模式 | 代表 |
|---|---:|---|---|
| 类 1 | 2 | 测试锁定 bug 行为 | `TestServer_ReadyProbe_AlwaysOK` 把"始终返回 200"写死，修对了反而测试失败 |
| 类 2 | ~12 | 只测 happy path | BufferedEmitter 所有测试都用 `captureEmitter`，从没问"inner panic 怎么办" |
| 类 3 | ~8 | wire / orchestration 层无测试 | `finalizer.Wait()` 自己有 6 个 unit test，但生产 shutdown 没调它，单元测试看不到 |
| 类 4 | ~5 | deployment-shape 无法验证 | Redis Cluster CROSSSLOT 在单节点 Redis 测试套永远不出现 |
| 类 5 | ~4 | 静态分析才能发现的设计观察 | PanicStack 绕过 disclosure / fmt.Sprintf 嵌套热点 |

类 5 不是测试能解决的（属于 code review / 静态分析 / audit），但**类 1-4 的盲区都是测试体系本身的债务**。

---

## 2. 新功能必须满足的测试矩阵

### 2.1 适用范围

任何新增的：
- 长生命周期 goroutine（drain worker / janitor / poller / scheduler）
- 异步任务派发（pool / queue）
- 关停路径 / 启动路径
- HTTP handler
- 跨组件协作的 orchestration 函数
- 状态机（CB / health / quota lifecycle）

都必须满足下面的测试矩阵。**不满足不允许 commit**。

### 2.2 测试矩阵（按 goroutine / handler / orchestration 分别约束）

#### 2.2.1 每个新增 goroutine

| 必测项 | 测什么 | 反审计参考 |
|---|---|---|
| **panic 恢复** | tick / task / iteration body panic 时 goroutine 不死、对 Stop/Close 信号仍响应 | [A][1] [A][2] [C][1] |
| **ctx 取消响应** | parent ctx cancel 后 goroutine 在 N 秒内退出（N≤normal-tick + 1） | [A][3] |
| **Stop 幂等** | Stop 调两次不 panic / 不 hang | [E][2] 类 |
| **完成信号** | Stop 返回后 wg.Done / doneCh close 已发生 | [A][1] |
| **资源清理** | goroutine 退出后无 timer / channel / lock 残留 | [A] 类 |

#### 2.2.2 每个新增异步 pool / queue

| 必测项 | 测什么 |
|---|---|
| **producer 不阻塞** | queue 满时 producer 立刻返回（drop 或 reroute），不被消费者拖死 |
| **task panic 不杀 worker** | task panic 后 sibling task 继续执行（参 `internal/dispatch/post_process_pool_panic_test.go`） |
| **task hang 不杀 pool** | 一 worker 卡死时 pool 整体仍能服务（剩余 workers 可工作 / DroppedCount 暴露 worker hang） |
| **Stop drain 完整** | Stop 前已 submit 的 task 全部跑完才返回（除非 ctx 显式超时） |
| **double Stop 安全** | 多次 Stop 不 panic |

#### 2.2.3 每个新增 HTTP handler

| 必测项 | 测什么 |
|---|---|
| **happy path** | 正常请求返回正确状态码 + body |
| **每个失败码** | 每个声明的错误码（4xx/5xx）至少一条用例触发 |
| **draining state** | 当 readiness gate 关闭时 handler 行为正确（probe vs 业务） |
| **method 校验** | 错误 HTTP method 返回 405 |
| **过大 body** | 超过 MaxHeaderBytes / Content-Length 上限的请求被拒 |
| **slow body** | body 上传慢时不无限阻塞（受 ReadTimeout 保护） |

#### 2.2.4 每个新增 orchestration 函数（shutdown / startup / hot-reload / job sequence）

| 必测项 | 测什么 | 反审计参考 |
|---|---|---|
| **依赖通过 interface 注入** | 关键依赖（HTTP server / dispatcher / worker mgr）必须能 mock，函数本体不直接调全局 | 整个 [E][2] 修复的前提 |
| **顺序锁定** | 用 recording mock 断言调用顺序与设计意图一致 | [E][2] race window |
| **失败不中止** | 任一步骤报错不停止整个序列（除非显式 fatal）| [E][2] |
| **bounded budget** | 每个 wait/drain step 有独立 ctx + timeout，不互相截断 | [A][3] |
| **nil 依赖容错** | 部分 fixture 不注入某个依赖时不 panic | 防御 |

#### 2.2.5 schema-evolution / wire-contract 测试

| 必测项 | 测什么 |
|---|---|
| **MAJOR / MINOR bump 一致性** | 字段类型变更 / 删除走 MAJOR；加 omitempty 字段走 MINOR | event-schema-evolution.md §1 |
| **dual-write 期** | MINOR canonical→map migration 期间老 / 新字段都写 | UsageEvent v1→v2 的反面教训 |
| **未知字段忽略** | consumer 收到将来版本的多余字段不 panic / 不报错 | wire compat |
| **schema_version guard** | 读到未来 schema_version 时 reject + 记 metric + emit OpsEvent，**不**当 parse error 静默 skip | [B][5] |

---

## 3. 必须避免的测试反模式

| 反模式 | 例子 | 为什么是 bug |
|---|---|---|
| **测试名预设结论** | `Test_AlwaysOK` / `Test_NeverFails` | 名字写死了结论，未来真有 reason to fail 时反而被认为是 regression |
| **断言 expects 跟设计抄写** | `expect 200 OK` 不写为什么是 200 | 设计错了测试也错；改不了 |
| **time.Sleep 等异步完成** | `time.Sleep(20ms); assert ...` | CI 慢机器 / 高负载下 flaky；用 atomic 计数 + 轮询有 deadline 替代 |
| **happy path mock** | 所有 inner 都返回 success | 漏 panic / 慢 / err 三大类失败 |
| **测函数不测 wire** | finalize.Wait 有 6 个测，但没人测它被 shutdown 调用 | 类 3 盲区 |
| **依赖全局状态** | 共用 `ReadinessGate.Store` 不在测试间重置 | 测试顺序影响结果 |
| **assert 200 而不 assert body** | 只校验状态码 / 长度，不校验 contract 字段 | bug 可以让响应"看起来对"但语义错（参 usage-only choices: [] 事件） |

---

## 4. PR review 时要问的 7 个问题

任何 PR review 时强制按这 7 项打钩：

- [ ] **新 goroutine 有 panic 测试吗？**（如果引入 `go func()` 且 lifetime > 单请求 → 必须）
- [ ] **新 chan 有 close-after-close / send-after-close 防御吗？**
- [ ] **新 ctx 派生位置选对了吗？**（请求结束后还要跑的清理 → 不要继承 r.Context()，参 dispatch.go::ReleaseConcurrency Bug#1）
- [ ] **新增字段 / event 改动有 schema bump 吗？**（MAJOR 必须 dual-write；MINOR 必须 omitempty）
- [ ] **新增 HTTP handler 错误码每个都有测试吗？**
- [ ] **新增 wire / orchestration 改动有 ordering 测试吗？**（参 `cmd/gateway/shutdown_test.go`）
- [ ] **新代码改了已有测试断言吗？** 如果改了，**先问设计原意**，再问代码——很可能是测试在锁 bug

---

## 5. 已落地的"债务回填"测试（reference 用例）

写新测试时优先参考这些已有文件作为模板：

| 测试类型 | 参考文件 |
|---|---|
| Drain worker panic 恢复 | [`internal/observe/drain_panic_recovery_test.go`](../internal/observe/drain_panic_recovery_test.go) |
| Periodic worker panic 恢复 | [`internal/routing/periodic_worker_panic_test.go`](../internal/routing/periodic_worker_panic_test.go) |
| Async pool task panic 恢复 | [`internal/dispatch/post_process_pool_panic_test.go`](../internal/dispatch/post_process_pool_panic_test.go) |
| Shutdown sequence ordering | [`cmd/gateway/shutdown_test.go`](../cmd/gateway/shutdown_test.go) |
| Concurrency lease release | [`internal/dispatch/dispatch_platform_release_test.go`](../internal/dispatch/dispatch_platform_release_test.go) |
| Hot-reload disclosure swap | (待补 — [B][7] 修复时同步加) |
| Schema version guard | [`internal/configsync/schema_version_guard_test.go`](../internal/configsync/schema_version_guard_test.go) |

---

## 6. Deployment-shape 测试（类 4）的特殊处理

类 4 盲区（Redis Cluster / 多 pod / Pub/Sub failure）单测无法覆盖。处理策略：

- **基础设施 fixture 投资**：未来 [E][1] Redis Cluster 修复时同步起 `docker-compose -f cluster.yml`，所有 Lua 操作过 cluster path 跑一次
- **混沌测试**：每周一次手动 chaos drill — Pub/Sub disconnect / Redis failover / 多 pod stale state
- **明确 OUT-OF-SCOPE**：本清单 §2 矩阵不要求 class-4 覆盖，但 review 时**必须显式回答**"这个改动在 Redis Cluster / 多 pod 下还成立吗"

---

## 7. 适用例外

下列代码可以放宽矩阵：

- **纯函数** / 无 goroutine / 无状态：只需 happy + 边界（empty / nil / overflow）
- **纯 yaml 配置类型**：只需 unmarshal happy / unknown-field-ignored
- **dev-only 路径**（在 `if env != "production"` 后面的代码）：标 `// dev-only` 注释 + 一条 smoke 测试即可
- **临时实验性代码**：标 `// experimental: $ticket` + 移除截止日期；过了截止日期没去掉就升级到完整矩阵

---

## 8. 实施

- **2026-05-24 起**：本清单生效。所有新 PR review 走 §4 七问。
- **存量代码**：本清单不强制回填存量。后续遇到 bug 修复时若涉及未覆盖的 goroutine / orchestration，**修 bug 同时把矩阵补齐**（参本次 Batch 1 → Batch 2.5 流程）。
- **演进**：本文档随审计 / 事故新发现持续修订。新的盲区类型加入 §1 类型表 + §2 矩阵。
