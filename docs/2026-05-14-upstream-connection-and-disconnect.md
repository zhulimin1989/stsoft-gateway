# 网关上游连接管理 + 断流处理（参考文档）

> 解答"上游连接有无断开重连"、"重试退避是怎么做的"、"请求发送到一半断开怎么办"等运维 / 排查问题。配合 `2026-05-14-control-server-integration-guide.md` 看完整决策点。

---

## 1. 概述

| 问题 | 答案 |
|------|------|
| 网关侧有"显式 reconnect"逻辑吗 | ❌ 没有。Go `net/http.Transport` 自动管理 TCP 连接池 |
| 一次 attempt 内会自动重发吗 | ❌ 不会。失败立即返回 application 层，由 executor 决定 fallback |
| 重试退避算法 | 指数退避 + ±20% jitter；上游 `Retry-After` header 覆盖 |
| 最大重试次数 | `RoutePolicy.max_attempts` 默认 3；`retry_budget` 三轴另算 |
| 流式中途断能重试吗 | ❌ 不能（已写客户端的 chunk 不可撤回）|
| 非流式中途断能重试吗 | ✅ 可以（gateway 缓冲完整 body 后才回客户端）|

---

## 2. HTTP / TCP 层连接管理

**网关用 Go 标准库 `net/http`**，所有连接相关工作交给 `http.Transport`。

### 2.1 连接池行为（自动）

| 项 | 实现 / 默认 |
|---|----------|
| 单 host 空闲连接数 | `MaxIdleConnsPerHost`（Go 默认 2，gateway 调高了）|
| 空闲超时回收 | `IdleConnTimeout` 默认 90s |
| TCP 建连超时 | `DialContext` 自带 timeout，从 ctx 继承 |
| TLS 握手超时 | `TLSHandshakeTimeout` |
| HTTP/2 多路复用 | 同主机同 TLS 自动复用一个 TCP 连接 |
| 连接断开 | 下次请求自动重建（透明）|

**核心事实**：HTTP 层**没有"重连"代码**——Go 自动管理。连接断了之后下次拿连接时若池里没空闲就新建。

### 2.2 DNS 缓存

`internal/upstream/dns_cache.go` 实现：
- 5min TTL 本地 DNS 缓存
- 减少每次请求的 DNS 查询
- 解析失败时 fallback 到 net.Resolver

### 2.3 连接预热

`internal/upstream/prewarmer.go`：
- 启动时按已知上游 baseURL 预热建立 TCP/TLS 连接池
- 首请求不用等冷启动 TLS 握手

---

## 3. Application 层重试机制

实际"重连"语义在 application 层 = **重试 = 试下一个 plan**。

### 3.1 哪些错误触发重试

| 上游 status | 重试？ | 备注 |
|-----------|------|------|
| 200 | — | 成功 |
| 401 | ❌ | key 失效 → quarantine 永久剔除 |
| 403 / 404 | ❌ | 权限错（4xx 用户错误）|
| 400 / 422 | ❌ | 请求体错 |
| 429 | ✅ | 限流 → fallback + cooling |
| 5xx | ✅ | 上游故障 |
| TCP 建连失败 | ✅ | 网络错 |
| TLS 握手失败 | ✅ | 同上 |
| Read timeout | ✅ | 同上 |
| Context deadline exceeded | ✅ | 同上 |

**架构原则**：4xx 用户错重试无意义 + 会扣额（同请求重复计费风险）；5xx/429/网络错才是"可能下次成功"的真正可重试。

### 3.2 退避算法

代码：`internal/dispatch/executor.go` `calcRetryDelay`

```
attempt 1 失败 → 立即下一个 plan（无延迟）
attempt 2 失败 → 退避 ~200ms ± 20% jitter
attempt 3 失败 → 退避 ~400ms ± 20% jitter
attempt 4 失败 → 退避 ~800ms ± 20% jitter
...
```

**指数 + jitter**：避免雷鸣群（多个 pod 在同一时刻同步重试同一上游）。

**优先级**：若上游回 `Retry-After: N` header（429 常用），用 N 替代指数计算的延迟。若 N 超过 `retry_budget.total_wall_time_ms` 剩余预算 → 放弃该 plan，跳到下一个。

### 3.3 最大重试预算（B4 fix 后）

| 字段 | 默认（B4 后）| 含义 |
|------|----------|------|
| `RoutePolicy.max_attempts` | 3 (legacy) | 总 attempt 上限 |
| `retry_budget.max_keys_per_provider` | **2** | 同 provider 试几个 key 后升级到 Level 2 |
| `retry_budget.max_providers` | **3** | 整请求最多换几个 provider |
| `retry_budget.total_wall_time_ms` | **5000ms** | 重试总耗时上限 |

**任一耗尽即停止重试**，返回最后一个 attempt 的错误。

### 3.4 三层 fallback 触发

| Level | 触发 | 关键开关 |
|-------|------|--------|
| L1 key | 自动 | KeyPool 有多 key 即可 |
| L2 provider | 自动（默认按 plan 顺序）| `crossProviderFallbackAllowed`（由 disclosure 决定）|
| L3 model | 显式开启 | `RoutePolicy.allow_fallback=true`（**default-deny**）|

详见 `2026-05-14-control-server-integration-guide.md` §9.3。

---

## 4. 中途断开 4 种场景

按"断在哪个阶段"分类。

### 4.1 场景 A：连接建立失败 / 请求体未发完

```
gateway → 上游：开始建 TCP
                    ✗ TCP 建连失败
```

| 检测 | gateway 行为 |
|------|---------|
| `*net.OpError` / 拨号失败 | `ShouldFallback=true` → 试下一个 plan |
| TLS 握手失败 | 同上 |
| 请求体上传中断（罕见，比如客户端 IO 错）| 同上 |
| 首字节超时（`first_token_timeout_ms`=30s）| 取消 ctx → 标记失败 → fallback |

**安全性**：请求体还没到达上游业务逻辑，重试无副作用（幂等的）。

### 4.2 场景 B：流式响应中途断（**核心场景**）

```
gateway → 上游：发完请求 ✓
上游 → gateway：开始流式返回
   ↓
   chunk 1, chunk 2, chunk 3 ... 边收边转发客户端
                                    ↓
                                   ✗ 上游连接突然断
```

#### 4.2.1 关键状态变量

| 字段 | 取值 | 含义 |
|------|------|------|
| `rc.DisconnectStage` | `before_upstream` / `stream_start` / `stream_mid` | 断在哪个阶段 |
| `rc.TokenSource` | `provider` / `estimated` | token 数是否精确（上游 usage 帧到达与否）|
| `result.Streamed` | `true` / `false` | 是否已经写过 chunk 给客户端 |
| `rc.FailureDisconnect` | `true` / `false` | 是否标记为断流失败 |

#### 4.2.2 关键决策：`Streamed=true` 时禁止 fallback

代码：`internal/model/attempt.go:65-84`

```go
func (r *UpstreamResult) ShouldFallback() bool {
    if r.Success { return false }
    if r.Streamed { return false }   // ← 已经写过 chunk 给 client
    if r.NoRetry { return false }
    if r.IsContextLengthExceeded { return true }
    return r.StatusCode >= 500 || r.StatusCode == 429
}
```

**为什么不能 fallback**：
- gateway 已经把"前半段"chunk 写给客户端了
- 如果切到下一个 plan 重发 → 客户端会收到"前半段 + 完整新响应" → 业务逻辑错乱
- 切回去等于让客户端看到"内容突然变成另一个东西"

#### 4.2.3 实际行为

- 中断的连接 → 客户端 SSE 流提前结束（看到不完整响应）
- gateway 标记 `DisconnectStage=stream_mid` 进事件
- 计费按 `TokenSource` 决定：
  - 上游已发 usage 帧 → `provider` → 精确扣
  - 没收到 usage → `estimated` → 按已写出字符数 / 4 估算
- **不重试 / 不 fallback**

### 4.3 场景 C：客户端先断（client cancel）

```
gateway → 上游：流式中
客户端 ✗ 主动断开（用户关页面 / SDK 超时取消 / Ctrl+C）
```

| 检测 | gateway 行为 |
|------|---------|
| `r.Context().Done()` | gateway 主动取消上游 ctx → 释放上游资源 |
| 标记 | `DisconnectStage` 标记客户端断 |
| 计费 | 按 `TokenSource` 决定（同 4.2）|
| 上游资源 | gateway 关连接 → 上游可以提前停 generation（如果上游支持 ctx cancel）|

**重要**：客户端断时 gateway 必须**主动关上游连接**，否则上游继续生成、占着配额，浪费 vendor 资源。代码在 SSE transport 的 ctx.Done() 监听。

### 4.4 场景 D：非流式中途断

```
gateway → 上游：发完请求
上游 → gateway：开始一次性返回 body
   ↓ 读到一半连接断
```

- 没有 `result.Streamed=true`（非流式 gateway 自己缓冲完整 body 再回客户端）
- body 不完整 → JSON 反序列化失败 → 返回错误
- `ShouldFallback=true` → **可以重试下一个 plan**

**为什么和流式不同**：gateway 还没回客户端任何内容，可以完整重试。

---

## 5. 流式 vs 非流式 容错性对比

| 维度 | 流式 (SSE) | 非流式 |
|------|---------|------|
| gateway 是否缓冲完整响应 | ❌ 边收边转发 | ✅ 完整缓冲 |
| 已写给客户端的能撤回吗 | ❌ 不能 | — |
| 中途断能 fallback 吗 | ❌ 不能 | ✅ 可以 |
| 计费精度 | 看 `token_source`（可能 estimated）| ✅ 精确（上游给完整 usage）|
| Disconnect 影响 | 客户端看到截断输出 | 客户端看到 5xx |
| 客户端体验 | 部分响应（可能不完整）| 错误重试 |

**这就是为什么流式响应容错性差**：一旦开始写客户端，承诺已经做出，没回头路。

---

## 6. 关键代码定位

| 关注点 | 文件:行 |
|--------|------|
| HTTP transport 配置 | `internal/upstream/transport.go` |
| SSE 流处理 + 断流检测 | `internal/upstream/sse_transport.go` |
| DNS 缓存 | `internal/upstream/dns_cache.go` |
| 连接预热 | `internal/upstream/prewarmer.go` |
| `ShouldFallback()` 决策 | `internal/model/attempt.go:65-84` |
| 退避计算 `calcRetryDelay` | `internal/dispatch/executor.go` |
| 重试预算控制 | `internal/dispatch/executor.go:140-155` |
| Fallback 主循环 | `internal/dispatch/executor.go:565-654` |
| 客户端断流处理 | `internal/upstream/sse_transport.go` |
| Quarantine 永久剔除（401 时）| `internal/runtime/scoped_cb.go:116` |
| 配置：retry_budget 默认值 | `internal/configsync/types.go` (B4 commit)|

---

## 7. 未来优化方向（未实现）

### 7.1 Hedging（双发等先到）

启动流式前**同时打两个 provider**，谁先返回首字节就用谁，慢的取消。

| 优点 | 缺点 |
|------|------|
| 流式首字节延迟下降 ~50% | upstream QPS 翻倍（成本）|
| 容错性提升 | vendor 限额吃得快 |

**适用**：对首字节延迟敏感的客户（API 直接吐给前端用户）。

### 7.2 Buffer first N chunks（首批 chunk 缓冲）

先缓存上游前 N 个 chunk 不写客户端，确认稳定再开闸。

| 优点 | 缺点 |
|------|------|
| 前 N chunk 内断流可 fallback | 首字节延迟增加 |
| 容错性提升 | 实现复杂（缓冲管理）|

**适用**：对完整性优先于延迟的场景。

### 7.3 SSE 流断流后部分重试（"续传"）

让上游支持"从第 N 个 token 继续生成"。**业界目前没实现**——LLM 模型不支持 context 中途接续。

### 7.4 Provider-side reconnect

让上游自带"网络断了内部重连"的能力（Go std http 已经做了），但流式响应里上游中断了就是中断了，不可重连。

---

## 8. 常见排查问题

### Q：用户反馈"流式响应突然中断"

诊断步骤：
1. 拉 `request_id` 对应的 RequestEvent
2. 看 `usage.disconnect_stage`：
   - `before_upstream` → 上游没开始返回就断了 → 看 attempts 链
   - `stream_start` → 首字节后断 → 上游不稳
   - `stream_mid` → 流中间断 → 上游不稳 或 客户端断
3. 看 `usage.token_source`：
   - `provider` → 收到完整 usage，断点在 usage 帧之后
   - `estimated` → 没收到 usage，按字符估算
4. 看 `decision.attempts[]`：
   - 长度 = 1 + status_code 200 + streamed=true → 不可 fallback 的流式断
   - 长度 > 1 → 网关试了多次

### Q：上游一直不响应，请求是怎么超时的

按超时优先级：
1. `attempt_timeout_ms`（单次 attempt）→ 取消 ctx，标记失败 → 试下一个 plan
2. `first_token_timeout_ms`（流式首字节）→ 取消 ctx → fallback
3. `default_timeout_ms` / `stream_timeout_ms`（请求总）→ 整请求结束
4. `retry_budget.total_wall_time_ms` → 不再尝试新 plan

实际生效的是**最严格**的那个。

### Q：智谱余额耗尽返回 429，为什么没切到 Azure

见 `2026-05-14-control-server-integration-guide.md` §9.3 三层 fallback：
- L1 key fallback 自动尝试同账户其他 key（也都没钱，浪费 budget）
- L2 provider fallback 需要 `crossProviderFallbackAllowed`（anonymized 默认关）或 disclosure_policy 改 mode
- L3 model fallback 需要 `allow_fallback=true`（B 系列后默认 true）

**待补 gap**：429 业务级（余额）vs 频率级细分识别，让 L1 直接跳过同账户其他 key。

---

## 9. 关联文档

- `docs/2026-05-14-control-server-integration-guide.md` — 配置策略 canonical 入口（决策字段含义 / 15 阶段流程 / 配置点全集）
- `docs/2026-05-22-event-system-master-design.md` — 事件 schema 主设计（disconnect_stage / token_source 等字段见 §18 字段所有权矩阵）
