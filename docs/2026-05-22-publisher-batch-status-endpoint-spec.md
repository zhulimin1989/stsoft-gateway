# Publisher: Batch 状态查询 endpoint 跨仓 Spec

**日期**:2026-05-22
**目标仓**:`tokenplatform-publisher`
**类型**:新增 endpoint,跨仓 followup
**关联**:`docs/2026-05-22-publisher-gateway-upgrade-compatibility-review.md` P0-3 / P0-8

---

## 1. 背景:202 之后调用方是哑的

Publisher 当前所有写接口都返回 `202 Accepted + {"batch_id": "<UUID>", "status": "accepted"}`,真实语义是:

- ✅ 输入已验证
- ✅ outbox row 已写 PostgreSQL(`status='pending'`)
- ❌ Redis 还没碰 — worker 后台异步执行

**调用方没有任何业务接口能查询 batch 后续状态**:

| 状态阶段 | 调用方能感知吗? |
|---|---|
| outbox row pending(等 worker) | ❌ 不知道 |
| Redis 写命令发出但失败重试中 | ❌ 不知道 — worker `MarkFailed` 仅把错误塞 `last_error` 列,**无 per-failure 日志** |
| 重试到 MaxAttempts → `dead_letter` | ⚠️ 仅 publisher 一条 `slog.Error` 日志(`worker.go:77`),**没有任何机制通知调用方** |
| 最终 `delivered` | ❌ 不知道 — 只能间接靠 gateway Redis Pub/Sub 收到通知去推断,但**调用方不一定订阅了同一通道** |

**唯一已存在的"反向查询"**:`/sre/api/v1/replay` 接受 dry_run 标志,但这是 SRE 运维路径,需要 SRE token,不是业务可用接口。

**结果**:
- 一个 100 行的 bulk batch,如果其中 3 行最终 dead_letter,调用方**永远以为成功**
- 灰度发布期想确认"我刚刚推的新 keypool 真应用到所有节点了吗"无法回答
- 排障时 ops 必须 SSH 上去查 PG 才能定位 batch 卡哪
- gateway 仓 review doc P0-3 / P0-8 都点了这条 gap

---

## 2. 提议的 endpoint

### 2.1 路径与认证

```
GET /api/v1/batches/{batch_id}
```

- 认证 scope:与原 batch 创建者**同 service token**(billing token 只能查 billing 自己的 batch,user / admin / sre 同理)
- 权限实现:每个 outbox row 已经有 `caller_service` 字段(`outbox.go:85`)— handler 比对 token 的 service claim 与 row.caller_service,不匹配返回 404(不是 403,避免 enumeration)
- 不需要新的 service token 类型

### 2.2 状态机:5 阶段精细化(本 spec 核心扩展,2026-05-22)

把数据流转的 5 个阶段都暴露成独立状态,**调用方一眼看清卡在哪步**:

| Phase | Status 值 | 含义 | 谁设置 | 终态? |
|---|---|---|---|---|
| **(a)+(b)** | `received` | 请求验证通过,outbox row 已落 PG | API handler 同步 INSERT(202 返回时已此态) | ❌ 中间态 |
| **(c)-pre** | `dispatching` | worker 已 claim 该 row,正在调 Redis | worker `Claim` 时 `UPDATE status='dispatching'` | ❌ 短暂(秒级) |
| **(c)+(d)** | `published` | Redis 命令成功返回(数据面已写) | worker `MarkDelivered` | ✅ publisher 侧终态 |
| **(e)** | `applied` | 至少 N 个 gateway 节点收到 Redis Pub/Sub 并 apply 成功 | gateway 通过 feedback channel ACK,publisher 订阅更新 | ✅ 全链路终态(可选,见 §2.5) |
| `failed` | retry-in-progress | 最近一次失败,排在下个 next_attempt_at 重试 | worker `MarkFailed` | ❌ 中间态(回到 dispatching → published/dead_letter) |
| `dead_letter` | 死信 | 超 MaxAttempts | worker `MarkDeadLetter` | ✅ 失败终态 |

**状态机图**:

```
received ──────────► dispatching ──┬─► published ──(opt)─► applied
   ▲                     │         │       ▲
   │                     │         │       │ (gateway ACK 异步)
   │                     │         ▼       │
   │                     └─► failed ──retry─┘
   │                            │
   │                            ▼ (attempts > max)
   └─────────────────── dead_letter
```

注意:`failed` → `received` 不存在(retry 时直接 worker 再 claim 进 dispatching)。

### 2.3 响应 shape

**成功 (200 OK)**:

```json
{
  "batch_id": "0192abcd-...",
  "method": "PublishKeyPoolBulk",
  "caller_service": "admin",
  "caller_request_id": "01HK...",
  "created_at": "2026-05-22T10:30:00Z",

  "summary": {
    "total_rows":   100,
    "received":       0,
    "dispatching":    0,
    "published":     97,
    "applied":       97,
    "failed":         0,
    "dead_letter":    3,
    "overall_status": "partial_dead_letter"
  },

  "rows": [
    {
      "seq": 0,
      "op": "hset",
      "redis_key": "gw:keypool:openai",
      "redis_field": "key-abc",
      "method": "PublishKeyPoolBulk",
      "status": "applied",
      "attempt_count": 1,
      "received_at":    "2026-05-22T10:30:00.001Z",
      "dispatched_at":  "2026-05-22T10:30:00.500Z",
      "published_at":   "2026-05-22T10:30:00.512Z",
      "applied_at":     "2026-05-22T10:30:01.034Z",
      "applied_by_nodes": ["gw-A", "gw-B", "gw-C"]
    },
    {
      "seq": 1,
      "op": "publish",
      "notify_channel": "gw:config:update",
      "method": "PublishKeyPoolBulk",
      "status": "dead_letter",
      "attempt_count": 12,
      "received_at":   "2026-05-22T10:30:00.001Z",
      "dispatched_at": "2026-05-22T10:30:00.500Z",
      "last_error": "EOF",
      "next_attempt_at": null
    }
    // ... 100 行
  ]
}
```

### 2.4 `overall_status` 规则(更新)

按"最弱链 wins"取整批最不利的态:

| 行状态分布 | overall_status |
|---|---|
| 全部 `applied` | **`applied`**(全链路终态,可信) |
| 全部 `published`,部分 `applied` | **`published`**(publisher 侧成功;gateway 应用进行中) |
| 任一 `dead_letter` | **`partial_dead_letter`** ← 调用方告警信号 |
| 任一 `failed` 或 `dispatching` 或 `received`(都非终态) | **`in_flight`** |

### 2.5 (e) `applied` 阶段是可选扩展(2026-05-22 新增)

`applied` 状态需要 **gateway → publisher 的反向 ACK 通道**,这是新机制,不在 v1 endpoint 范围内必须做:

- **v1(本 spec 范围)**:实现 `received` / `dispatching` / `published` / `failed` / `dead_letter` 五态。`applied` 字段在响应里存在但永远空 0 / null,留接口位
- **v2(后续 spec,需 gateway 仓配套)**:加 gateway 端 apply feedback 机制
  - gateway 收到 Pub/Sub 消息并完成 commit 后,publish 到 `gw:apply:ack` channel:`{batch_id, gateway_node_id, applied_at, applied_revisions}`
  - publisher 订阅 `gw:apply:ack`,把对应 row 状态升到 `applied`,叠加 `applied_by_nodes` 列表
  - "全 fleet applied" 的判定靠跟 fleet roster 比对(从 admindebug `/state/nodes` 或者 prometheus targets 拿当前节点 set,取交集)

**为什么 v1 先不实现 v2**:
- gateway 仓 P0-8 "节点级 revision 状态面" 是先决条件,需要先暴露 `/state/nodes` + 各 domain revision
- 反向 ACK 通道会引入双向依赖,设计要慎重(gateway 不应承担 publisher 业务子系统职责,跟 memory `feedback_gateway_no_business_subsystem` 边界要议)
- v1 已能解 90% 的"我推完了到底成没成功"问题;v2 是 fleet 收敛证明的额外保险

### 2.6 PG schema 变更

publisher_outbox 表 `status` 列当前 4 值(`pending` / `failed` / `delivered` / `dead_letter`),需要扩成 6 值:

```sql
-- migration 0002_extended_status.up.sql
-- 1. rename for clarity (wire-level alias 保留)
UPDATE publisher_outbox SET status='received' WHERE status='pending';
UPDATE publisher_outbox SET status='published' WHERE status='delivered';

-- 2. add new transient state
-- (no UPDATE needed — only worker writes 'dispatching' going forward)

-- 3. add 'applied' final state
-- (no UPDATE needed — only v2 feedback channel writes 'applied')

-- 4. enum constraint(如果当前是 enum)
ALTER TABLE publisher_outbox DROP CONSTRAINT IF EXISTS publisher_outbox_status_check;
ALTER TABLE publisher_outbox ADD CONSTRAINT publisher_outbox_status_check
    CHECK (status IN ('received', 'dispatching', 'published', 'applied', 'failed', 'dead_letter'));

-- 5. timestamp columns (per-phase audit trail)
ALTER TABLE publisher_outbox
    ADD COLUMN IF NOT EXISTS dispatched_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS published_at  TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS applied_at    TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS applied_by_nodes TEXT[]; -- gateway node ids that ACK'd
-- created_at 已存在 = received_at;delivered_at 列若存在改名为 published_at,或保留为别名
```

**向后兼容**:旧 row 在 migration 中已被 UPDATE 成新值;worker 代码同步改写新值。无业务行为变化(worker 状态机扩了两个新态,旧 4 态退化为子集)。

### 2.7.bis Attribution 字段补齐(2026-05-22 新增)

> User 订正:"才能查出这条数据哪个用户推过来的,哪次请求推过来的"

**现状审计**(`migrations/0001_publisher_outbox.up.sql` + `0003_caller_request_id.up.sql`):

| 字段 | 现状 | 表达粒度 |
|---|---|---|
| `batch_id UUID` | ✅ 已存 | 一次写操作 |
| `dedup_key TEXT` | ✅ 已存 | Idempotency-Key 客户端去重 |
| `method_name TEXT` | ✅ 已存 | 调用了哪个 publisher 方法 |
| `caller_service TEXT` | ✅ 已存 | 哪个 **服务** 推的(admin / billing / user / sre) |
| `caller_trace_id TEXT` | ✅ 已存 | 跨服务 trace 链路 ID |
| `caller_request_id TEXT` | ✅ 已存(0003) | 单次 HTTP 请求 UUID |
| **`actor_id TEXT`** | ❌ **缺** | 哪个**最终用户/管理员账户**推的(publisher 当前 token 不验 actor) |

**核心 gap**:`caller_service="admin"` 只告诉你"管理员服务调的",不告诉你**具体是哪个 admin 用户**点了那个按钮。审计想问"上个礼拜谁把 keypool 改成 X 的"时,answer 不存在于 publisher 这边。

**要补的**:

1. **publisher token claim 加 actor 字段**(跨仓 control-server / publisher 协议改):
   - 在 auth token 里塞 `sub` / `actor_id`(典型是 admin 用户 UUID,或 SRE 工单号,或 billing service 内部 account)
   - publisher `internal/api/middleware.go` 解 token 时把 actor_id 注入 ctx

2. **publisher_outbox 加列**:
   ```sql
   -- migration 0004_actor_id.up.sql
   ALTER TABLE publisher_outbox ADD COLUMN actor_id TEXT;
   CREATE INDEX IF NOT EXISTS idx_publisher_outbox_actor
       ON publisher_outbox (actor_id, created_at DESC)
       WHERE actor_id IS NOT NULL;
   ```

3. **`commit()` 写 row 时填入** `actor_id := ctx.Value(actorKey)`

4. **batch status 响应里暴露**:`actor_id` 出现在顶层(一个 batch 一个 actor)+ 每行不重复

5. **新查询接口(可选 v2)**:`GET /api/v1/actors/{actor_id}/batches?since=X` 列出某用户最近发起的 batches — 审计场景常用

**向后兼容**:
- 旧 row `actor_id IS NULL`(migration 不回填,因为无 source of truth)
- 新代码遇到 `actor_id` 字段缺失或空,响应里返回 `"actor_id": null`
- 跟 schema_version 一样的 v0 历史数据兼容模式

### 2.7 worker 代码改动

`worker.go` 需要把状态转移变成:

- `Claim()` 时,把 row.status 从 `received` / `failed` → `dispatching`(原来直接处理,不改 status)
- `MarkDelivered()` 时改名 → `MarkPublished()`,status `dispatching` → `published`,stamp `published_at`
- `MarkFailed()` 时 status `dispatching` → `failed`,stamp `last_error` + `next_attempt_at`
- `MarkDeadLetter()` 新方法(原本是 attempt >= max 时进 failed 状态,但实际语义已死),status → `dead_letter`,stamp `dead_letter_at`(可选)
- (v2)新 subscriber goroutine 订阅 `gw:apply:ack`,UPDATE row → `applied`,append node id 到 `applied_by_nodes` 数组

### 2.4 错误响应

| HTTP | 场景 |
|---|---|
| 404 | batch_id 不存在 **或** caller_service 不匹配(故意混淆,避免 enumeration) |
| 401 | token 无效 |
| 410 | batch_id 存在但已被 cleanup 清掉(`outbox.go:266` 过 TTL 删 delivered)|

### 2.5 大 batch 分页

`rows` 数组无分页 — bulk 上限 1000 行,JSON 串约 500KB,可接受。

如果需要更大 batch,后续加 `?rows=summary_only` 参数省略 rows 数组,只返回 summary,响应稳定在 < 1KB。**v1 不做**,YAGNI。

---

## 3. 实现要点

### 3.1 store 层新方法

`internal/outbox/outbox.go` Store 加方法:

```go
func (s *Store) GetBatch(ctx context.Context, batchID types.BatchID) ([]OutboxRow, error) {
    rows, err := s.pool.Query(ctx,
        `SELECT id, batch_id, seq, op, redis_key, redis_field, method, status,
                attempt_count, last_error, next_attempt_at, created_at, delivered_at,
                caller_service, caller_request_id
         FROM publisher_outbox
         WHERE batch_id = $1
         ORDER BY seq`, batchID)
    // ... scan into []OutboxRow
}
```

性能:`batch_id` 已有索引(seq 联合主键的一部分,查得快)。

### 3.2 handler 层

`internal/api/handlers.go` 加:

```go
func (h *Handlers) HandleGetBatch(w http.ResponseWriter, r *http.Request) {
    batchID := chi.URLParam(r, "batch_id")
    callerService := r.Header.Get("X-Service") // 或 token claim

    rows, err := h.store.GetBatch(r.Context(), batchID)
    if err != nil { ... }
    if len(rows) == 0 {
        writeNotFound(w)
        return
    }
    // Permission check: 第一行的 caller_service 必须匹配
    if rows[0].CallerService != callerService {
        writeNotFound(w) // 故意 404,不暴露 batch 存在
        return
    }

    summary := computeSummary(rows)
    writeJSON(w, 200, BatchStatusResponse{
        BatchID:    batchID,
        Method:     rows[0].MethodName,
        Summary:    summary,
        Rows:       toAPIRows(rows),
        // ...
    })
}
```

### 3.3 路由

`internal/api/router.go` 加:

```go
r.Route("/api/v1/batches", func(r chi.Router) {
    r.Get("/{batch_id}", h.HandleGetBatch)
})
```

不挂在 `/user|admin|billing|sre/api/v1/` 前缀下 — 是**所有 service 共享**的查询接口,权限靠 caller_service 字段做 row-level 过滤。

### 3.4 cleanup 与 TTL 互动

`outbox.go:266` 的 cleanup job 会删:
- delivered 行(过 cleanup_after_delivered TTL,典型 24h)
- dead_letter 行(过 cleanup_after_dead_letter TTL,典型 7d)

**对查询的影响**:
- 24h 内可以查到 delivered batch 完整状态(包括所有 100 行历史)
- 24h 后查 delivered batch 返回 410 Gone(告诉调用方"这个 batch 已经成功并归档")
- 7d 内可以查 dead_letter batch(告警窗口足够)

---

## 4. 调用方收益

### 4.1 Gateway 仓视角(暂不主动调,但 admindebug 可用)

Gateway 自身仍靠 Redis Pub/Sub + revision skip 主动 reload,**不需要轮询 publisher**。但:
- admindebug `/state/*` 可加一列 "last_publisher_batch_id";SRE 排障时点开能看到 publisher 后台失败
- gateway readiness 自愈(`SetReadinessRecheck`)期可选项:启动后 publisher 没推过来时,如果有最近 batch_id 提示,可直接 query publisher 看是不是 dead_letter

### 4.2 调用方仓视角(billing / control-server / admin UI)

- **发布灰度**:推完 keypool 配置后,client 可循环 query 直到 overall_status=delivered,作为"已生效"门禁
- **失败告警**:client 检测 `partial_dead_letter` → 自动重试或告警
- **审计对账**:per-行 status 直接落审计日志,不再依赖 publisher 自身的 dead-letter slog

### 4.3 SRE 仓视角

- 不再需要 `/sre/api/v1/replay?dry_run=true` 反向窥探(那个接口主要用途变成"重放",查询用此 endpoint 更轻)
- on-call 排障流程:`curl /api/v1/batches/{id}` 一句话定位

---

## 5. 实现工作量

| 任务 | 工作量 |
|---|---|
| `store.GetBatch` 方法 | 0.5 人日 |
| `HandleGetBatch` handler + 权限检查 | 0.5 人日 |
| router 接入 | 0.1 人日 |
| 单测(命中 / 不存在 / 权限不匹配 / 5 种 overall_status) | 0.5 人日 |
| Integration test(真 PG + 真 worker 跑一遍 batch 生命周期) | 0.5 人日 |
| API doc 更新(`docs/publisher-api-reference.md`) | 0.3 人日 |
| **总计** | **~2.5 人日** |

---

## 6. 验收 checklist

- [ ] `GET /api/v1/batches/{batch_id}` 路由生效
- [ ] 权限:同 service token 200,跨 service 404(单测覆盖)
- [ ] **5 种 overall_status 计算正确**(received / dispatching / published / failed / dead_letter + 可选 applied)(单测)
- [ ] **6 个 row 状态枚举 PG 约束扩展**(migration 0002,见 §2.6)
- [ ] **timestamp 列齐全**:received_at / dispatched_at / published_at / applied_at(后者 v1 可全 NULL)
- [ ] **attribution 字段齐全**(§2.7.bis):actor_id 列 + index + middleware 注入 + response 暴露
- [ ] 已 cleanup 的 batch 返回 410(integration test)
- [ ] dead_letter row 的 `last_error` 字段出现在响应里(运维信号)
- [ ] worker 状态机改动:Claim 进 dispatching、MarkPublished、MarkDeadLetter 等(§2.7)
- [ ] **v2 预留**:applied 字段 + applied_by_nodes[] + 文档说明 v2 落地条件(gateway P0-8 端点先)
- [ ] API doc 更新 + 添加 sequence diagram "202 → claim → dispatch → publish → (v2: apply)"
- [ ] OpenAPI / Swagger spec(如果 publisher 有)同步

---

## 7. 后续依赖

落地后,gateway 仓 review doc P0-3 / P0-8 可关闭:
- P0-3 "写入 ≠ 应用":调用方有了主动查询通道
- P0-8 "fleet apply 收敛证明":runbook 可改为 "推完后 query batch_id 等 overall_status=delivered"

---

**referenced from**:
- `docs/2026-05-22-publisher-gateway-upgrade-compatibility-review.md` P0-3 / P0-8
- `docs/2026-05-22-publisher-schema-version-fill-spec.md`(同一波跨仓 followup)
