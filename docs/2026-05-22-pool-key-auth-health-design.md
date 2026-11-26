# PoolKey 运行时健康降级 (auth_health) 设计文档

日期: 2026-05-22
作者: PR-22BA
状态: 已落地

## 1. 触发事件

生产环境 2026-05-22 15:01:

- 用户调 `POST /v1/chat/completions` model=gpt-5.5
- 网关返 502 `upstream_unavailable`,request_id `dc2d10f7-b755-45ce-9cc9-66438f64478a`
- 后端日志显示:
  - planner 跑完了(`X-Routing-Strategy: weight`),按权重选了候选 PoolKey `378c03cc-...`
  - 上游 `https://sub2api-test.codesphere.run/v1` 返 HTTP 401 body `{"code":"token_invalidated","message":"Your authentication token has been invalidated. Please try signing in again."}`
  - gateway 包装成 502 给客户端

`attempt:1, fallback:false` — gateway 没有继续 fallback 到下一个候选,直接 hard-stop。

## 2. 根因

两个独立的问题叠加:

### 2.1 ShouldFallback 把 401 当 terminal

```go
// 旧 internal/model/attempt.go
return r.StatusCode >= 500 || r.StatusCode == 429
```

按 HTTP 语义,4xx 都是客户端错,不应该 retry。但这里有个**层间错位**:

- 网关层面的 401 = 客户端 API key 错 (auth chain 在 admission 阶段拒了,根本到不了 dispatch)
- 上游层面的 401 = 上游把我们配的 PoolKey 拒了 (revoked / geo-blocked / billing failure)

UpstreamResult.StatusCode=401 永远是后者,语义是"换把 key 应该能成"。一刀切 terminal 等于把可恢复的 attempt 浪费掉了。

### 2.2 没有运行时 PoolKey 健康降级

即使修了 2.1 让 401 触发 fallback,如果该 key 真的死了:

- 每个请求都把所有 key 都试一遍才能命中健康的
- 上游每接到一个 401 又是一次无效流量,极端情况会 IP-ban gateway
- gateway 重启后 fresh,又会重新探测同样一批死 key

需要把"这把 key 上游已经吊销"这个事实跨实例 / 跨重启地记住。

## 3. 设计方案

### 3.1 Redis 共享降级标记

| 字段 | 值 |
|---|---|
| Key | `gw2:key_health:auth_degraded` (单个 Hash) |
| Field | `{pool_key_id}` |
| Value | JSON `{pool_key_id, provider_id, marked_at_ns, expires_at_ns, marked_by_node, consecutive_count, last_request_id}` |
| TTL | 嵌在 value 的 `expires_at_ns` 里 (cooling_sec) |

**为什么用 Hash + value-level TTL 而不是 per-key Redis SET 带 native TTL**:

- gateway 的 `infra.RedisClient` 接口没暴露 SCAN(避免大表 SCAN 滥用),无法枚举 "所有以前缀开头的 key"
- Hash 一次 HGETALL 拿全集,每个 entry 在 value 里带 `expires_at_ns`,读侧 filter 过期项 + 顺手 HDEL housekeeping
- 降级集合通常 <100 entries,Hash 大小可控
- miniredis 友好(集成测试不需要单独 mock SCAN)

### 3.2 实例本地热路径

```
┌─────────────────────────────┐
│ executor.go (热路径)         │
│   plan.KeyID 试上游 → result │
│     ↓ result.StatusCode     │
│   401/403 → RecordFailure   │── 内存 counter,sync.Mutex
│   2xx     → RecordSuccess   │
└─────────────────────────────┘
            │ 到阈值 (3 次 / 60 秒内)
            ▼
┌─────────────────────────────┐
│ AuthHealth 内存 snapshot     │── snapshotMu, IsDegraded 读
│   snapshot[keyID] = true    │
└──────────┬──────────────────┘
           │ 一次性写 Redis (de-dup)
           ▼
   gw2:key_health:auth_degraded[keyID] = marker
   + 发 ErrorEvent (key_auth_degraded)
```

读侧:

```
┌─────────────────────────────┐
│ planner.go (热路径)          │
│   keys := keyPool.GetKeys() │
│   for k := range keys {     │
│     if authHealth.IsDegraded(k.ID) { continue }  ──┐
│     ...                                            │
│   }                                                │
└────────────────────────────────────────────────────┘
                                                     │ 读内存 snapshot
                                                     │ 没有 Redis 访问
                                                     ▼
                                              snapshotMu.RLock()
                                              return snapshot[id]
```

跨实例同步:

```
┌─────────────────────────────────────────────────────────────────┐
│ Gateway A                          Gateway B                     │
│ ┌──────────┐                       ┌──────────┐                  │
│ │ counter  │ ── 触发阈值 ───┐       │ counter  │                  │
│ │ snapshot │ ◄── mark───────┤       │ snapshot │ ◄── mark         │
│ └──────────┘                │       └──────┬───┘     │            │
│                             ▼              │ 30s/次  │            │
│                       Redis Hash ──────────┘ refresh │            │
│                       gw2:key_health:                │            │
│                       auth_degraded                  │            │
│                                                      │            │
│                       HSet (mark)                    │            │
│                       HGetAll (refresh)              │            │
│                       HDel (clear / housekeeping) ◄──┘            │
└─────────────────────────────────────────────────────────────────┘
```

### 3.3 状态字段拆分

| 字段 | 来源 | 决定 |
|---|---|---|
| `PoolKey.Status` | publisher / admin intent | `enabled` / `disabled` / `decrypt_failed` |
| `runtimeStatus` | gateway 运行时观测 | `""` / `auth_degraded` |

`EffectiveStatusOf(admin, runtime)`:
- admin 非 enabled → 返 admin (admin intent 永远优先,不能被 runtime 覆盖)
- admin = enabled + runtime 非空 → 返 runtime
- 否则 → enabled

**为什么不复用 `PoolKey.Status`**:

- `Status=disabled` 是 admin 显式禁用,信息量比 `auth_degraded` 高
- 如果合一,gateway 把死 key 标 `auth_degraded` 时会把原本 `disabled` 的信息丢掉
- admindebug 也分不清"admin 禁的"vs "gateway 探测出死的"

### 3.4 自动恢复路径

1. **TTL 过期**:`expires_at_ns < now` → 下次 RefreshSnapshot 读到时自动从 snapshot 移除并 HDel 清理 Redis
   - 然后 piggyback on 真实流量:下一个请求会试该 key,成 → RecordSuccess 重置 counter;败 → 再次累加到阈值再降级一次
2. **admin 重发 key (ciphertext rotation)**:`configsync.ReloadKeyPool` 检测到同 `KeyID` 但 `Ciphertext` 变化 → 调 `AuthHealth.Clear(keyID)` → HDel + 内存重置 + counter 清零
3. **成功响应**:RecordSuccess 立刻删 Redis marker + 内存清,如果之前 was degraded 还会发一条 `upstream_key_recovered` ErrorEvent

不做的事:

- ❌ 后台周期性 health probe (会消耗 vendor 配额,可能被识别为 bot)
- ❌ 把上游 401 body 当真理依赖(下游服务 wire 不稳,只靠"连续 N 次"作信号)

## 4. 配置

```yaml
# config/gateway.yaml — 仅在 publisher 未推 PlatformConfig.auth_health 时生效
# 实际生产配置通过 publisher 控制
platform:
  auth_health:
    failure_threshold: 3        # 连续 401 阈值
    failure_window_sec: 60      # 计数窗口
    cooling_sec: 900            # 降级 TTL (15 min)
    cache_refresh_sec: 30       # 实例间同步间隔
```

通过 publisher 控制面热更:

- `gw:platform:config.auth_health.*` 字段对应 `configsync.PlatformConfig.AuthHealth`
- Pub/Sub `platform_update` 触发 `PlatformApplier.Apply()` → `AuthHealth.SetConfig()`
- 零值字段保留 in-code 默认(防止 publisher 部分 payload 静默清零)

## 5. 与现有机制的边界

| 机制 | 触发条件 | 触发位置 | 与 auth_health 区别 |
|---|---|---|---|
| `scopedCB` (ScopedCB) | 5xx / 429 | per-route/account/key scope | 跟 transient 失败,不跟 401/403 |
| `keypool_state` (cooling) | 单个 429 | per-key | 短时 cooling (秒级),跟 rate limit |
| `auth_health` (本文) | 连续 401/403 | per-key | 长时 cooling (15 min),跟 auth 失效 |

三个机制独立,各自的 reason code 在 `FilterReason` 里:
- `ReasonKeyRouteCBOpen` (scopedCB)
- `ReasonAllKeysCooling` (keypool_state)
- `ReasonKeyAuthDegraded` (auth_health)

## 6. 失败模式 / 反面清单

| 场景 | 行为 | 设计上是否容忍 |
|---|---|---|
| Redis 完全宕机 | 内存 snapshot 仍然工作,本实例隔离正常;跨实例失同步,各看各的 | ✓ 优雅降级 |
| 一把 key 偶发 IP rate-limit 返 401 三次 | 会被错误标 auth_degraded,15 min 后 piggyback 恢复 | ✓ 误杀代价可控 |
| key 半死状态(50% 401) | 不会触发(要求连续 3 次) | ✓ 避免误杀 |
| 两实例同时撞阈值 | 都写 Redis,last-write-wins,marker shape 不变 | ✓ 数据无歧义 |
| 实例重启 | 内存 counter 清零,snapshot 在 refresh 拉回。从 Redis HGetAll 拉到的 degraded 仍然生效 | ✓ 状态持久 |
| admin 重发 key 但 ciphertext 没变 | 不触发 Clear,旧 marker 仍生效 | ✓ 防误清(ciphertext 没变 = 仍是同把 key) |
| Mid-stream SSE 上游 401 | `Streamed=true` 走另一条路径,不触发 401 fallback,也不调 RecordFailure(后续考虑) | 当前不处理 |

## 7. 已知不在范围内

- **半开探测**: 暂时不开后台 goroutine。靠 TTL 过期后真实流量自动验证
- **admin UI 标红 / 主动告警**: ErrorEvent 已发,但下游 publisher / admin UI 消费这条事件改 UI 状态属于跨仓库工作,在 backlog
- **mid-stream 401 触发降级**: 当前只对 non-streamed 401 做计数。流式中途身份失效罕见,真碰到再补
- **provider 级的 auth-degraded**: 一把 key 死和整个 provider 死是不同问题(provider 死 = 全部 key 都死)。本机制只处理 key 粒度,provider 级降级由现有 ScopedCB 的 provider-endpoint scope 处理

## 8. 文件改动总结

| 文件 | 改动 |
|---|---|
| `internal/model/attempt.go` | `ShouldFallback()` 加 401/403 → true |
| `internal/model/model_catalog.go` | 加 `PoolKeyStatusAuthDegraded` 常量 + `EffectiveStatusOf()` 纯函数 |
| `internal/model/events.go` | 加 `FailStageRuntime` / `ErrorTypeKeyHealth` / `ErrorCodeKeyAuthDegraded` / `ErrorCodeKeyRecovered` 常量 |
| `internal/runtime/auth_health.go` | 新文件:`AuthHealth` tracker (核心模块) |
| `internal/configsync/types.go` | 加 `AuthHealthConfig` + `PlatformConfig.AuthHealth` field |
| `internal/configsync/keypool_auth_health_clear.go` | 新文件:ciphertext-rotation 自动 Clear hook |
| `internal/configsync/catalog_loader.go` | `ReloadKeyPool` 加 ciphertext diff |
| `internal/routing/planner.go` | 加 `AuthHealthChecker` interface + per-key filter |
| `internal/routing/errors.go` | 加 `ReasonKeyAuthDegraded` |
| `internal/dispatch/executor.go` | 在 attempt result 处理点加 RecordFailure/Success hook |
| `internal/dispatch/dispatch.go` | 加 `AuthHealthRecorder` interface + `SetAuthHealth` |
| `cmd/gateway/wire_dispatch.go` | 构造 `AuthHealth` + wire planner / dispatcher / loader |
| `cmd/gateway/wire_runtime.go` | 启动 `RunRefreshLoop` goroutine |
| `cmd/gateway/platform_applier.go` | `AuthHealth.SetConfig` 接 PlatformConfig 热更 |

测试覆盖(全部已加 + 通过):

- `internal/model/poolkey_effective_status_test.go` (6 cases)
- `internal/model/events_auth_health_test.go` (2 cases)
- `internal/upstream/transport_test.go` 内嵌 (新增 4 cases)
- `internal/runtime/auth_health_test.go` (16 cases — unit)
- `internal/runtime/auth_health_multi_instance_test.go` (4 cases — multi-instance integration)
- `internal/configsync/platform_auth_health_test.go` (3 cases)
- `internal/configsync/keypool_auth_health_clear_test.go` (5 cases)
- `internal/routing/planner_auth_health_test.go` (3 cases)
- `internal/dispatch/executor_auth_health_test.go` (6 cases)

## 9. 上线 checklist

- [x] 全包 `go test` 通过
- [x] `go build` 通过
- [x] `cmd/gateway` 启动期日志输出 `auth_health tracker installed` + `auth_health refresh loop started`
- [ ] publisher 侧推一次 PlatformConfig 含 `auth_health.*` 字段,验证 admindebug 看到值
- [ ] 模拟上游 401 burst,验证 Redis Hash 出现 marker,planner 跳过该 key
- [ ] admin 改 ciphertext,验证 marker 立刻清掉(不等 TTL)
- [ ] 跨两实例验证 marker 共享 — A 撞,B refresh 后跳过

## 10. 后续 backlog

- 跨仓库:publisher / admin UI 消费 `upstream_key_auth_degraded` ErrorEvent,把对应 key 在 UI 标红 + 一键 reset 入口
- gateway:admindebug 增加"近 N 次该 key 出 401 次数"字段,运营无需翻日志即可定位
- gateway:支持后台周期 probe(可选,当前 piggyback 已经够用)
- gateway:mid-stream 401 触发降级(罕见 case,真碰到再做)
