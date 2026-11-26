# Publisher: Worker 日志增强跨仓 Spec

**日期**:2026-05-22
**目标仓**:`tokenplatform-publisher`
**类型**:可观测性增强,跨仓 followup
**关联**:`docs/2026-05-22-publisher-batch-status-endpoint-spec.md`(同一波 observability)

---

## 1. 现状问题

### 1.1 Redis 单次失败完全静默(在 MaxAttempts 内)

Worker 重试期间(典型 12 次,几小时跨度)**没有任何日志**,错误只被塞进 PG row 的 `last_error` 列:

```go
// worker.go:133-145 当前实现
if err := w.runOne(ctx, r, state); err != nil {
    attempt := r.AttemptCount + 1
    delay := w.backoff(attempt)
    // ❌ 这里没 slog 任何东西
    if mErr := w.store.MarkFailed(ctx, r.ID, attempt, w.cfg.MaxAttempts, err.Error(), time.Now().Add(delay)); mErr != nil {
        slog.Error("outbox mark failed", "id", r.ID, "err", mErr)  // 只在 PG 写状态失败时报
    }
    return
}
```

**结果**:
- on-call 看不到"现在某个 batch 重试 8/12 次了"
- 重试期间 Redis 长期抖动也只能等 dead_letter 才报警
- 没有 metric 喂给监控系统直观看到 batch 失败率上升

### 1.2 现有日志大量缺 batch_id

审计 publisher 仓 `slog.*` 调用:

| 文件:行 | 日志事件 | 当前字段 | 缺 batch_id? |
|---|---|---|---|
| `worker.go:77` "dead-letter" | 终态告警 | ✅ batch_id | — |
| `worker.go:94` "outbox tick" | tick 整体失败 | ❌ 只有 error | **缺**(虽然 tick 跨多 batch,但应记 batch_ids 列表)|
| `worker.go:144` "outbox mark failed" | PG 写失败 | ❌ 只有 row id | **缺** batch_id |
| `worker.go:150` "outbox mark delivered" | PG 写失败 | ❌ 只有 row id | **缺** batch_id |
| `worker.go:235` "revision injection skipped" | JSON 解析失败 | ❌ 只有 msg len | **缺** batch_id |
| `access_log.go:44` "publisher request" | HTTP 接入 | ❌ 无 | **缺** batch_id(写接口 202 后能拿到)|
| `middleware.go:236` "request_id mint failed" | 起步失败 | n/a(此时 batch 还没建)| — |
| `middleware.go:252/284` "auth ok/fail" | 认证 | n/a | — |
| `metrics/poller.go:56` "metrics poller" | 后台 metric | n/a | — |

**核心修复点**:`worker.go` 内**所有** log,必须能拿到 `r.BatchID` 就要带上;`access_log.go:44` 写接口完成时(2xx)response body 已有 batch_id,也要 echo 进访问日志。

---

## 2. 要做的事

### 2.1 新增 — Redis 单次失败 per-attempt 日志

`worker.go:runOne` 失败分支(~line 133)在 MarkFailed 之前加:

```go
if err := w.runOne(ctx, r, state); err != nil {
    attempt := r.AttemptCount + 1
    delay := w.backoff(attempt)
    deadLettering := attempt >= w.cfg.MaxAttempts

    logLevel := slog.LevelWarn
    if deadLettering {
        logLevel = slog.LevelError  // 终态再升级到 Error
    }
    slog.Log(ctx, logLevel, "publisher outbox row attempt failed",
        "batch_id",       r.BatchID,
        "row_id",         r.ID,
        "seq",            r.Seq,
        "method",         r.MethodName,
        "op",             r.Op,
        "redis_key",      r.RedisKey,
        "attempt",        attempt,
        "max_attempts",   w.cfg.MaxAttempts,
        "next_attempt_at", time.Now().Add(delay).Format(time.RFC3339),
        "dead_lettering", deadLettering,
        "error",          err.Error(),
    )

    if mErr := w.store.MarkFailed(...); mErr != nil { ... }
    return
}
```

**字段选择理由**:
- `batch_id` / `seq`:定位是 batch 哪一行
- `method` / `op` / `redis_key`:操作是什么 → ops 可立刻判断"是 keypool 写挂了还是 platform 写挂了"
- `attempt` / `max_attempts` / `next_attempt_at`:剩多少机会、何时再试
- `dead_lettering=true` 时 level=Error,这一条与原 `worker.go:77` dead-letter 日志可二选一(或保留两条,但用 dead_lettering 字段可让告警规则单条 match)

### 2.2 现有日志补 batch_id

| 位置 | 补什么字段 |
|---|---|
| `worker.go:94` "outbox tick" | tick 内 claim 失败时无具体 batch — 但可在 process loop 内每条 row 处理出错时单独已被 §2.1 覆盖。本 log 保持原样(tick 自己的总错) |
| `worker.go:144` "outbox mark failed" | + `batch_id=r.BatchID`,+ `method=r.MethodName` |
| `worker.go:150` "outbox mark delivered" | + `batch_id=r.BatchID`,+ `method=r.MethodName` |
| `worker.go:235` "revision injection skipped" | 调用方传 row 进来 — 接口要改成 `injectRevision(msg, rev, row.BatchID)` 或者在 caller 处加 log;+ `batch_id` |
| `access_log.go:44` "publisher request" | 写接口 2xx 时把 response body 的 batch_id 提取到 log;ResponseWriter wrapper 或 context 注入。404/4xx 不要求(无 batch) |

### 2.3 metric 增强(可选,非阻塞)

如果 publisher 已有 prometheus metrics(看 `internal/metrics/`),建议加:

- `publisher_outbox_row_attempts_total{method, op, dead_lettering}` counter
- `publisher_outbox_row_attempt_seconds{method}` histogram(单 row 实际 Redis 调用耗时)

让 on-call 看到 "某个 method 现在失败率持续高于 5%" 而不必等 dead_letter 告警。

---

## 3. 兼容性 & 不破坏现状

- 新增日志:只是多打日志,不改任何业务行为;ELK / 日志聚合系统不受影响
- 现有日志补字段:slog structured log,新字段追加,旧 query/dashboard 仍能用
- `worker.go:77` dead-letter 日志:**保留**,跟 §2.1 新加的 "row attempt failed" 不冲突(后者 dead_lettering=true 时也会被发,可以选择上线后观察一段时间再决定是否合并)

---

## 4. 验收 checklist

- [ ] worker.go 失败分支加 per-attempt slog.Warn(dead_lettering=true 时 Error)
- [ ] worker.go 内所有 slog 调用都带 `batch_id`(grep 验证)
- [ ] access_log.go 写接口 2xx 时记录 batch_id
- [ ] 单测验证:故意触发 Redis 失败 → 检查日志中含 batch_id + attempt + method
- [ ] integration test:跑一个 batch 12 次重试到 dead_letter,从日志里抓 batch_id 串成完整时间线
- [ ] alerting rule 更新(如果有):基于新的 "publisher outbox row attempt failed dead_lettering=true" 替换 / 补充原 dead-letter 告警规则
- [ ] runbook 更新:on-call 排障第一步从 "查 PG outbox 表" 改为 "grep batch_id"

---

## 5. 工作量估算

| 任务 | 人日 |
|---|---|
| `worker.go` runOne 失败分支加 per-attempt slog | 0.3 |
| 4 处现有 slog 补 batch_id | 0.2 |
| `access_log.go` ResponseWriter wrapper 提取 batch_id | 0.5 |
| 单测覆盖 | 0.5 |
| integration test(真 Redis 故意 down → 跑到 dead_letter)| 0.5 |
| alerting rule + runbook 更新(如有)| 0.3 |
| **总计** | **~2.3 人日** |

---

## 6. 跟 batch 状态查询 endpoint 的关系

两份 spec 并行落地:

- **本 spec(日志增强)**:解决 SRE 抓 publisher 日志能定位是哪个 batch 卡哪
- **batch 状态 endpoint spec**(`docs/2026-05-22-publisher-batch-status-endpoint-spec.md`):解决调用方主动查询 batch 进度

合在一起,publisher 异步链路从"完全黑盒"变成"日志 + 主动查询 + dead_letter 告警"三路可见。

---

**referenced from**:
- `docs/2026-05-22-publisher-gateway-upgrade-compatibility-review.md` P0-3 / P0-8
- `docs/2026-05-22-publisher-batch-status-endpoint-spec.md`(同波 observability)
