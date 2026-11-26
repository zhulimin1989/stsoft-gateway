# 5 个 backlog 问题深度分析

更新时间：2026-05-08

> 完整 e2e 联调跑通后的复盘。每个问题给：现象 → 根因（指到代码行）→ 影响范围 → 修法选项 + 推荐 → 工时。

---

## 1. silent fail：上游漏报 usage 时不扣账

### 1.1 现象
mockllm 注入 `{"status_code":200,"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`，gateway 转发返 200，control-server consumer 收 event，但 customer_balances 不变。

### 1.2 根因（双层共谋）

**Layer 1：gateway `usage_extractor.go:74-82`**
```go
if resp.Usage != nil {
    rc.InputTokens = resp.Usage.PromptTokens   // = 0
    rc.OutputTokens = resp.Usage.CompletionTokens  // = 0
    rc.TotalTokens = resp.Usage.TotalTokens    // = 0
    if rc.TotalTokens > 0 && rc.TokenSource == "" {
        rc.TokenSource = "provider"
    }
    return  // ← 直接出，不走 fallback 估算
}
```
gateway 走"采信 provider"路径，emit RequestEvent.Usage = {0,0,0}。

注：gateway `line 102-123` 有 byte-fallback（`outBytes/4` 估算），但**只在 `resp.Usage == nil` 时进入**，遇到 `usage={0,0,0}` 这种"形似但内容空"的 case 不进。

**Layer 2：control-server `repository.go:472`**
```go
func (r *sqlxRepository) deductBalanceFromFactTx(ctx, tx, fact) (...) {
    if fact.PromptTokens == 0 && fact.CompletionTokens == 0 {
        return nil, nil  // ← 不算 cost，不扣 balance
    }
    ...
}
```
input+output=0 直接 return nil，不算账。

### 1.3 影响范围
- **真生产风险**：哪些 provider 在哪些场景会返 usage=0？
  - Anthropic 流式断连早 / 错误响应仍 200（罕见）
  - OpenAI 函数调用偶尔 omit completion_tokens（已知 issue）
  - 自建 / 转售 provider 的实现不严谨
- **客户能否构造**：能 — 改 prompt / 触发 provider 边界条件就能拿到 0/0 响应
- **每次损失**：单次调用 cost（gpt-4o ≈ $0.001~0.05），累积可观
- **审计盲区**：log 里能看到 RequestEvent，但对账时看不出哪些是真 0、哪些是 silent fail

### 1.4 修法

| 方案 | 改动 | 取舍 |
|---|---|---|
| **A. gateway 改进 fallback 触发条件**（推荐）| `usage_extractor.go:74` 改成 `if resp.Usage != nil && (resp.Usage.PromptTokens > 0 \|\| resp.Usage.CompletionTokens > 0)`，否则走 byte-fallback | 客户感知不到（仍 200）；估算可能略偏（byte/4 不精确）但比 0 强 |
| **B. consumer 改最小扣费** | `repository.go:472` 改成：当 token=0 时按 input.BodySize/4 估算 input_tokens，扣最小 cost | 改控制面侧；需 evt.Request.BodySize 已 emit |
| **C. 双修**（A + B 都做）| 两层防御 | 推荐生产方案 |
| **D. 仅告警不补偿** | 加 metric `gateway_usage_zero_total{provider, model}`，运营盯 | 不防泄漏，仅观察 |

**推荐**：A + 加一条 INFO log（非 WARN，免噪音）"upstream returned zero-usage; falling back to byte estimation"。

### 1.5 工时
- A：30 分钟代码 + 30 分钟测试
- 加个 metric：再 30 分钟
- 总计 1.5 小时

---

## 2. route_binding fanout 自动触发缺失

### 2.1 现象
control-server seed 期间写了 `provider_credentials` + `upstream_routes`，但 `gw:keypool` Redis HASH 始终空，需要手工 `INSERT INTO compilation_jobs (scope_type='keypool', scope_id='pa:lm', ...)` 才能让 worker 编出 keypool。

### 2.2 根因
`fanout.go` 的事件订阅清单（按 grep 结果）：
- `ProviderCredentialChanged` → keypool 触发 ✅（`fmt.Sprintf("%s:%s", c.ProviderAccountID, c.LogicalModelID)`）
- `UpstreamRouteChanged` → route_binding 触发 ✅
- 启动时的 `startup seed` 在 `cmd/server/main.go:306-354` 只发了：
  - 默认 portal tenants
  - model topology
  - providers
  - platform_config
  - security_policy
- **没发 ProviderCredentialChanged / UpstreamRouteChanged**——这些事件本是动态变更才 publish，但 startup seed 直接 SQL INSERT 不走 service 层

加上之前讨论的 ctx-cancel bug，连真实 admin POST `/ops/api/v1/provider-credentials` 也不能可靠触发（虽然 WithoutCancel 现在修了）。

### 2.3 影响范围
- 干净库 / 重置后 startup seed 跑完 → gateway 拿不到 keypool，所有上游调用 503
- 生产部署：第一次部署或灾难恢复后必须人工触发 keypool compile
- 每次新加 credential 通过 service 层都没问题（fanout 工作）；只有冷启动 seed 这条路径漏

### 2.4 修法

| 方案 | 改动 | 取舍 |
|---|---|---|
| **A. startup seed 跟着 publish 事件**（推荐）| `cmd/server/main.go` startup seed 写完 credential 后调 `bus.Publish(supply.ProviderCredentialChanged{ProviderAccountID:...})` | seed 路径与 service 路径行为一致 |
| **B. seed 路径直接 enqueueCompilationJob** | 跳过 fanout，直接 INSERT pending job | 绕开抽象；如果以后又加新 scope_type 还要再打补丁 |
| **C. worker 启动时全表扫一遍** | 不依赖事件，启动时枚举 provider_credentials 全部强制 enqueue | 重启惩罚大；冷启动 30s 起 |

**推荐 A**——和 `seed.go` 已有的 EnsureDefaultPortalTenants 模式一致。

### 2.5 工时
- A：1 小时（seed.go 加 publish 调用 + 单测）

---

## 3. fallback_policies trigger schema CHECK 与 gateway 实际行为脱钩

### 3.1 现象
```
INSERT INTO fallback_policies VALUES (..., trigger='upstream_5xx', ...)
→ pq: 关系 "fallback_policies" 的新列违反了检查约束 "fallback_policies_trigger_check"
```
schema 仅允许 `quota_exceeded / all_pools_failed / timeout / any_error`。

### 3.2 根因

```sql
-- migrations/002_product.sql
trigger VARCHAR(32) NOT NULL CHECK (trigger IN
  ('quota_exceeded','all_pools_failed','timeout','any_error'))
```

但 gateway 端 `dataplane.RouteData` 仅有一个 `FallbackModel string` 字段，**没有 trigger 字段**。`request_context.go:67` 的 `FallbackReason` 用的是 gateway 自己生成的常量：`"gate_rejected" / "upstream_5xx" / "upstream_429" / "attempt_timeout" / "primary_exhausted"`——和 schema CHECK 的字符串集**完全不一致**。

意味着：
- schema 允许的 4 个 trigger 值 gateway 一个都不区分
- gateway 实际触发 fallback 时记录的 5 种 reason，schema 一个都不认

trigger 是个**死字段**，仅作元数据落库，不影响行为。

### 3.3 影响范围
- 客户配 fallback 时被 schema CHECK 拒，体验差
- 如果未来 gateway 想真按 trigger 区分（比如 quota_exceeded 不切，timeout 才切），现在的字典不能用
- 文档误导：客户以为配 `trigger=timeout` 只在超时时切，其实任何错误都切

### 3.4 修法

| 方案 | 改动 | 取舍 |
|---|---|---|
| **A. 放宽 schema 到 gateway 实际值集**（推荐）| migration NN 改 CHECK 为 `('upstream_5xx','upstream_429','attempt_timeout','primary_exhausted','gate_rejected','any_error')`；保留旧值 backward-compat | 字段含义与 gateway 行为对齐 |
| **B. gateway 真按 trigger 过滤** | gateway 加载 fallback policy 时把 trigger 一起读，dispatch fail 时只在 reason ∈ trigger 时切 | 工作量大，要改 RouteData / planner |
| **C. 去掉 CHECK** | `ALTER TABLE ... DROP CONSTRAINT` | 让客户随便填，文档说明 trigger 当前不生效 |

**推荐 A**——保持 schema 守卫但对齐 gateway。`any_error` 留作"全捕获"。

### 3.5 工时
- A：30 分钟（migration + 文档）

---

## 4. CB cooldown 偏长 + 跨 tenant 共享

### 4.1 现象
触发上游 5xx 几次后所有调用返 `provider_circuit_open`，30s 后才半开（log 测量）。dev 测试连续注入 503 + 修复 + 重试时撞这个限制。**跨 tenant**：T1 触发 CB，T2 用同一 keypool 也撞同一 CB。

### 4.2 根因

`runtime/scoped_cb.go:14-32`，4 层默认配置：

| 层 | OpenDuration | RecoveryCount | FailThreshold |
|---|---|---|---|
| KeyRoute | 30s | 3 | 5/5 win |
| AccountModel | 60s | 3 | 8/8 |
| ProviderModel | 120s | 3 | 10/10 |
| ProviderEndpoint | **300s** | 3 | 12/12 |

- KeyRoute scope 是 `(provider_credential_id, model_id)`：所有 tenant 共用此 CB
- 5 次 5xx → trip → 30s open
- 半开期需 3 次成功才 close；仅 1 个 probe 槽

**为啥跨 tenant 共享**：CB scope 是上游 key，不是请求方 tenant。逻辑正确（保护上游不被重复打）但 dev 期不友好。

**没暴露给配置**：`scoped_cb.go` 默认值是 const，没暴露到 yaml。

### 4.3 影响范围
- 生产：合理保护，正确行为
- 开发期：注入故障 + 修复 + 重试链路被 30s 阻断
- 联调：T1 测出问题，T2 不能立即用同一 model 验证修复
- 测试：CB 状态在 process memory（不是 Redis），重启 gateway 即清

### 4.4 修法

| 方案 | 改动 | 取舍 |
|---|---|---|
| **A. yaml 暴露 4 层配置**（推荐）| `gateway.yaml` 加 `circuit_breaker.{key_route,account_model,...}.open_duration_ms` 等；`gateway.local.yaml` 设 5s/10s/15s/30s | 生产仍用默认；dev 缩短 |
| **B. dev 路径 admin endpoint 一键 reset** | 加 `POST /admin/cb/reset` 内部接口 | 调试便利；生产不暴露 |
| **C. CB 状态写 Redis 跨 instance 共享** | 多 gateway 实例 CB 一致；同时支持 admin reset 下推 | 实现复杂，超出 MVP |

**推荐 A + B**——成本低收益高。A 让 dev/prod 行为不同；B 让 dev 反复调试免重启。

### 4.5 工时
- A：1.5 小时（config 4 层结构 + 加载 + 测试）
- B：1 小时（admin endpoint + 调用 cb.Reset()）

---

## 5. mock override 按 provider_code 找但 Redis HSET 用 UUID

### 5.1 现象
gateway 启动 log：
```
WARN mock override skipped: provider not found provider=openai
WARN mock override skipped: provider not found provider=anthropic
WARN mock override skipped: provider not found provider=gemini
```

最终用户实测 mock override 不生效（gateway 仍打真 base_url），生产环境意外被规避（虽然 ENV=production 时 forbid_in_prod 兜底）。

### 5.2 根因

`testingcfg/mock.go:40-53`：
```go
for providerID, p := range mockCfg.Providers {  // 这里 providerID = "openai" / "anthropic" / "gemini"
    info, ok := gwCfg.Providers[providerID]      // ❌ gwCfg.Providers 用 UUID 索引
    if !ok {
        slog.Warn("mock override skipped: provider not found", "provider", providerID)
        continue
    }
    ...
}
```

而 `gwCfg.Providers` 是从 `gw:providers` HASH 读的（`configsync/loader`），control-server publisher 写 Redis 时 HSET key=`provider_id (UUID)`：
```
gw:providers
  d497baea-... → {id, name="OpenAI", base_url, ...}
  b5c3c64c-... → {id, name="Anthropic", ...}
  bc66a8ef-... → {id, name="智谱 GLM", ...}
```

mock 配置里的 key 是 lowercase code 而非 UUID，必然不匹配。

**为何之前没暴露**：测试都用 `gateway.mock.yaml` 配置但实际验证不充分；或者用 `gateway-devui` 直接 seed Redis（devui 自己用 code 命名 HSET，那种是另一套）。

### 5.3 影响范围
- 用 control-server 路径 seed 数据 → mock override 100% 失效
- 用 gateway-devui 路径（直 seed Redis 用 code 命名）→ mock override 工作
- 生产：production 模式 mock 自动禁用，没问题
- dev/test：mock 完全失效，必须手工改 DB 把 base_url 写成 mockllm —— 这次调试我就是这么绕的

### 5.4 修法

| 方案 | 改动 | 取舍 |
|---|---|---|
| **A. 给 ProviderInfo 加 Code 字段**（推荐）| `dataplane.types.go` ProviderInfo 加 `Code string`；control-server compiler 写时填；gateway mock.go 按 Code 找 | 干净；以后其他场景也能按 code 寻 |
| **B. mock.go 按 Name 模糊匹配** | 现有 ProviderInfo.Name 是 "OpenAI"，可用 strings.EqualFold 匹配 "openai" | 没改 schema；display_name 翻译后失效（"智谱 GLM" 不能匹配 "zhipu"）|
| **C. control-server publisher 写 Redis 时同时 HSET 一份 by-code** | `gw:providers:by_code` 双索引 | 多写一份，运维负担 |
| **D. mock.yaml 改用 UUID 配置** | 用户填 UUID 而非 code | UX 差，UUID 不直观 |

**推荐 A**——schema 单字段，前后端都受益。Code 字段在 DB 已有（`providers.provider_code`），只需 publish 时塞进去。

### 5.5 工时
- A：1 小时（types + compiler.providers + gateway loader）

---

## 优先级与顺序

| # | 问题 | 严重性 | 修法工时 | 推荐时机 |
|---|---|---|---|---|
| 1 | silent fail 不扣账 | 🔴 真 free ride | 1.5h | 下个迭代必修 |
| 5 | mock override 失效 | 🟡 dev 阻塞 | 1h | dev 友好性，跟 1 一起 |
| 4 | CB cooldown dev 期烦 | 🟡 dev 阻塞 | 2.5h | dev 工具，可推迟 |
| 2 | startup seed 不触 fanout | 🟢 灾难恢复才撞 | 1h | 见 |
| 3 | trigger 字段死掉 | 🟢 文档误导 | 30min | 顺手做 |

**总修法工时：~6 小时**。

---

## 一句话定论

5 个里 **1（silent fail）** 是真 P1 — 客户能制造可重复的 free ride。**5（mock override）** 是 dev 阻塞但生产 production 模式自动禁用，所以 P2。其余 3 个都是 P3。

修一波后 MVP 闭环可以发 v0.2 标签。
