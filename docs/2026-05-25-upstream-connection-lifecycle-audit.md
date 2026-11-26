# 上游连接初始化与生命周期审计（P0-4）

> 日期：2026-05-25
> 触发：用户提问"上游链接初始化和链接管理是怎么样的？新增 provider 和修改 provider url 时网关是怎么处理的？"
> 范围：`internal/upstream/transport.go` + `internal/upstream/prewarmer.go` + `internal/runtime/config_subscriber.go` + 启动 wire
> 结论：**启动 + 静态运行正确，但运行时 provider 增删改有三个 cleanup gap**（不影响正确性，影响内存 + 首请求 RTT）

---

## 1. 启动期：连接池怎么搭起来

### 1.1 物件结构

```
HTTPTransport (单例)
├── rt           atomic.Pointer[transportRuntime]
│   ├── defaultClient *transportClientSet  ← 兜底，永远存在
│   ├── opts          TransportOptions
│   └── fastPath      FastPathPolicy
├── buckets      map[string]*transportClientSet  ← 按 (providerID, scheme+host) bucket
└── dnsCache     *DNSCache  ← 跨所有 bucket 共享，TTL evict
```

每个 `transportClientSet` 持有：
- `doClient` (`*http.Client`) — 非流式
- `streamClient` (`*http.Client`) — 流式
- 各自的 `*http.Transport`（持连接池 + idle timeout + per-host caps + HTTP/2 attempt + DNS-aware DialContext + 共享 TLS session cache）

### 1.2 启动时序

```
main.go
  └─ NewHTTPTransport(opts)
       └─ 只创建 defaultClient；buckets 空；DNSCache 启动
  └─ runStartupPrewarm(transport, gwConfig.Providers)   ← 异步 goroutine
       └─ Prewarmer.Warm([]PrewarmTarget{provider,baseURL})
            └─ 每个 unique (providerID, host) 并发跑 warmOne:
                 └─ clientSetForPlan(plan)            ← 第一次触达,惰性建 bucket
                 └─ HEAD baseURL+"/" with timeout=2s  ← TCP+TLS+HTTP/2 idle conn 建好
                 └─ resp.Body.Close()                 ← conn 回 idle 池
       └─ 日志总结 (warmed N, failed M)
```

**关键事实**：
- `NewHTTPTransport` 自己**不**创建任何 per-provider bucket
- Bucket 是惰性创建（lazy）：`clientSetForPlan` 先 RLock 读，没命中再 Lock 写
- Prewarmer 通过发真 HEAD 请求强制 `clientSetForPlan` 触发——所以 prewarm 完成后每个 provider host 都有一个**已建立、温热**的 idle conn

### 1.3 Bucket key 算法（重要）

```go
// internal/upstream/transport.go:367-382
transportBucketKey(providerID, baseURL) =
    providerID + "|" + scheme + "://" + host    // 同 providerID 不同 host → 不同 bucket
                                                  // 不同 providerID 同 host → 不同 bucket
```

**含义**：
- 同一个 provider 的多个 host（少见，但 multi-region 部署可能）会拥有独立 bucket，互不影响
- 不同 provider 即便共享同一个 host（罕见的代理场景）也独立 bucket——这是**故意的**，保留 per-provider 连接隔离

---

## 2. 运行时：新增 provider

### 2.1 链路

```
publisher / admindebug
  └─ Redis HSET gw:providers {id} {JSON}
  └─ Redis PUBLISH gw:config:update
       ↓
gateway:
  ConfigSubscriber.handleConfigUpdate
    └─ ConfigLoader.ReloadProviders(ctx, cfg)
         └─ 重读 Redis,把新 ProviderInfo 加进 cfg.Providers map
    └─ <broadcast to dispatcher / planner via atomic.Value swap>
```

### 2.2 连接池在这一步做了什么

**什么都没做**。

`ReloadProviders` 只改 `GatewayConfig.Providers` map；HTTPTransport 完全不知情。

**首次有请求路由到这个新 provider 时**：
- `clientSetForPlan(plan)` 检查 `buckets` 没有这个 key
- Lock + 创建新 `transportClientSet`（含新的 `http.Transport` + DialContext）
- 第一次请求**承担**完整的 DNS+TCP+TLS+HTTP/2 握手成本（典型 100-300ms 额外）
- 后续请求复用 idle conn

### 2.3 GAP-1：新 provider 不会 auto-prewarm

| | 现状 | 影响 |
|---|---|---|
| 启动期 | runStartupPrewarm 把所有 provider host 都预热 | 第一个真请求是温的 |
| 运行时新加 | 无自动 prewarm | 第一个真请求要付 100-300ms 握手延迟 |

**严重度**：低。
- 握手开销是 absorb-able 的，特别是新 provider 通常先有低 QPS 探测期
- 如果运维想 prewarm，可以人工 curl 一下 admindebug 端点（如果有）

**建议**（非本期）：`ConfigSubscriber.handleConfigUpdate` 检测到新 provider 时调 `Prewarmer.Warm` 异步预热。约 1 小时工作量。

---

## 3. 运行时：修改 provider BaseURL

### 3.1 链路

```
publisher 把 provider 的 base_url 字段改了 → Redis HSET 新值 → PUBLISH 事件
  ↓
gateway:
  ReloadProviders 把 cfg.Providers[id].BaseURL 改成新值
```

### 3.2 连接池在这一步做了什么

**什么都没做**。HTTPTransport 仍然不知情。

**下次有请求路由过来时**：
- 走 `clientSetForPlan(plan)` 用**新 BaseURL** 计算 bucketKey
- 若新 BaseURL host 跟旧不同 → 这是个新 key,惰性建新 bucket
- 第一个真请求付握手延迟（同 §2.2）

### 3.3 GAP-2：旧 bucket 永远不被清理

**问题**：
- `buckets[oldKey]` 仍然在 map 里，含 `*http.Transport` 对象
- 该 transport 的连接池里可能还有 idle 连到**旧 host** 的 conn
- 这些 conn 会因 `IdleConnTimeout`（默认 120s）自然 evict
- **但 bucket 本身永远不删**——它只是不再被请求触达，但占用内存（每 bucket ~10-50KB Go heap）

**严重度**：
- **正确性**：零影响，旧 bucket 不再被任何 attempt plan 选中
- **内存**：每个废弃 bucket ~几十 KB，长期积累。BaseURL 频繁改的场景才会显著
- **DNS 缓存**：旧 host 的 DNS 缓存 TTL 后自然过期（30s）

**修复路径**（非本期）：在 `ReloadProviders` 完成后扫描 `buckets`，把不再被任何 active provider 引用的 key 删除并调 `closeIdle()`。约 2-3 小时工作量。

### 3.4 边缘情况：BaseURL 改了，但 host 没变

**例**：`https://api.example.com/v1` → `https://api.example.com/v2`

- `transportBucketKey` 只用 scheme+host，**不**包括 path → 新旧 baseURL 算出相同 bucket key
- 同一个 bucket 复用——旧 idle conn 立刻被新请求用
- 这是好的：避免不必要的握手成本
- 唯一风险：DNS cache 的旧 IP 还在 TTL 内（≤30s）；如果 host 在 TTL 内被 DNS 切到新 IP，会用旧 IP 直到 TTL 过期。罕见。

### 3.5 边缘情况：scheme 改了

**例**：`http://api.example.com` → `https://api.example.com`

- scheme+host 不同 → 不同 bucket key
- 走 §3.2 / §3.3 流程：建新 bucket，旧 bucket 留下
- TLS session cache 不能复用（旧 bucket 是 http transport，没 TLS 状态）

---

## 4. 运行时：删除 provider

### 4.1 链路

```
publisher 把 provider 设为 status="disabled" 或直接 HDEL
  ↓
gateway:
  ReloadProviders 从 cfg.Providers 里删除 / 标记 disabled
  ↓
planner 不再为它产 attempt plan
  ↓
该 provider 不再被任何请求触达
```

### 4.2 连接池在这一步做了什么

**什么都没做**。

### 4.3 GAP-3：删除的 provider bucket 永久驻留

**问题**：跟 GAP-2 完全相同 —— `buckets[deletedKey]` 永远不清理。

**严重度**：跟 §3.3 一样——正确性零影响，内存上长期积累。

**修复路径**：跟 GAP-2 一起修。`ReloadProviders` 出口处比对 active set，调 `delete(t.buckets, key)` + `closeIdle()`。

---

## 5. 运行时：修改 TransportOptions（如 SSEKeepaliveIntervalMs / timeout）

这条路径**有正确实现**。`HTTPTransport.UpdateTimeouts` (`transport.go:455-494`)：

1. 加 `t.mu.Lock()`
2. snapshot 当前 buckets 列表 + defaultClient
3. 用新 opts 重建 `defaultClient` + 用相同 keys 重建所有 bucket
4. 解锁
5. 异步调 `oldDefault.closeIdle() + 每个 oldBuckets.closeIdle()`

**关键点**：
- 重建期间已经 in-flight 的请求**不**被打断（它们持有旧 client 引用）
- 新请求拿到新 client（atomic.Pointer swap）
- 旧 client idle conn 通过 `CloseIdleConnections()` 立即回收，活跃 conn 自然终止

**没问题**：这是教科书级的实现。

---

## 6. DNS 缓存生命周期

- TTL 默认 30s 正向 / 5s 负向（`TransportOptions.DNSCacheTTLMs`）
- 跨所有 bucket 共享
- 自动 evict——provider host 改了之后，30s 内可能拿到旧 IP（已建立 conn 不影响；新 dial 影响）

**严重度**：低。30s 切换窗口业界普遍可接受；要避免就把 TTL 调小（代价：更多 DNS 流量）。

---

## 7. 总体审计结论

### 7.1 ✅ 没问题的方面

1. 启动期 prewarm 完整正确（HEAD + drain + close）
2. UpdateTimeouts 路径正确——重建 + 异步 closeIdle
3. Bucket key 算法合理（providerID + host 隔离）
4. DNS 缓存 + TLS session resumption 都启用
5. 并发安全：`buckets` map 有 mu.RWMutex 保护；`rt` 是 atomic.Pointer

### 7.2 ⚠️ 三个待修 Gap（同质问题）

| ID | 现象 | 影响 | 优先级 |
|---|---|---|---|
| GAP-1 | 新加 provider 不自动 prewarm | 首请求付 100-300ms 握手 | P2（低）|
| GAP-2 | BaseURL 改后旧 bucket 不清理 | 内存累积，正确性无碍 | P2（低）|
| GAP-3 | 删除 provider 后 bucket 不清理 | 内存累积，正确性无碍 | P2（低）|

**为什么都是 P2 而不是 P0**：
- 三者都**不影响正确性**——废弃 bucket 不再被请求选中
- 内存累积量级是"几十 KB × 配置变更次数"，绝大多数 gateway 部署一辈子改不到 100 次 provider 配置
- 现有 IdleConnTimeout（120s）保证 socket 资源会自然释放
- 真要重置干净，rolling restart 一次就好

### 7.3 修复建议（统一方案，约 0.5 天）

新增 `HTTPTransport.ReconcileBuckets(activeKeys map[string]struct{})`：
1. 加 mu.Lock
2. 遍历 `t.buckets`,凡是 key 不在 activeKeys 里的:
   - 调 `clients.closeIdle()`
   - `delete(t.buckets, key)`
3. unlock

调用点：`ConfigSubscriber.handleConfigUpdate` 完成 ReloadProviders 后，遍历 `cfg.Providers` 算出 activeKeys 调一次。

可选改进：在 reconcile 完成后调 `Prewarmer.Warm` 给新 provider 自动预热——一并解决 GAP-1。

---

## 8. Action items

### 立即（本审计 PR）
- [x] 落本审计文档

### 短期（可选,1 天内）
- [ ] 实现 `HTTPTransport.ReconcileBuckets`
- [ ] 在 `ConfigSubscriber.handleConfigUpdate` 出口调它
- [ ] 加测试：模拟 provider add/remove/baseurl-change，验证 bucket map 同步

### 不做（设计决策）
- ❌ 把 bucket key 改成包含 path（同 host 不同 path 会废一份连接池，得不偿失）
- ❌ 把 buckets 改成 LRU（结构性改造，收益不成比例）

---

## 附录 A：关键代码位置

| 关注点 | 文件 / 函数 |
|---|---|
| HTTPTransport 结构 | `internal/upstream/transport.go:144-153` |
| Bucket 惰性创建 | `internal/upstream/transport.go:384-402` `clientSetForPlan` |
| Bucket key 算法 | `internal/upstream/transport.go:367-382` `transportBucketKey` |
| transportClientSet 构造 | `internal/upstream/transport.go:268-341` `newTransportClientSet` |
| Prewarmer | `internal/upstream/prewarmer.go` 整个 |
| 启动 prewarm 调用 | `cmd/gateway/wire_dispatch.go:409,429-468` `runStartupPrewarm` |
| Provider reload | `internal/configsync/catalog_loader.go` `ReloadProviders` |
| Subscriber 触发 reload | `internal/runtime/config_subscriber.go:546` |
| UpdateTimeouts (示范正确实现) | `internal/upstream/transport.go:455-494` |
| DNS 缓存 | `internal/upstream/dns_cache.go` |

---

*文档归档于：`docs/2026-05-25-upstream-connection-lifecycle-audit.md`*
*作者：基于 2026-05-25 P0-4 审计整理*
