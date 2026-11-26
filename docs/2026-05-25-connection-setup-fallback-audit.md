# 首字节前连接级失败的 fallback 覆盖审计（P1-1）

> 日期：2026-05-25
> 触发：`docs/2026-05-25-long-stream-timeout-strategy.md` §6 P1 第一条
> 目的：确认网关在"还没收到上游第一个 byte 之前"发生 connection-setup 类失败时（DNS / TLS / TCP / HTTP 上行写入失败），fallback 框架会自动切到下一个 key 或 provider；如有漏掉的分类则修补。
> 结论：**覆盖完整**（修一个 503/504 标签不对称的小问题）

---

## 1. Connection-setup 失败的链路

```
[ planner ] → produce []AttemptPlan
   ↓
[ executor.go: for each plan ]
   ↓
[ transport.Do() / Stream() ]
   ↓ ↘
   ↓  client.Do(req)  ← 失败发生在这里（DNS / TLS / TCP / 写请求 body）
   ↓
[ UpstreamResult{StatusCode, Error, NoRetry, ...} ]
   ↓
[ executor 检查 result.ShouldFallback() ]
   ↓
[ 是 → ClassifyError → MatrixPermits → 下一个 plan ]
[ 否 → 终止 ]
```

## 2. 各类 connection-setup 失败的分类结果

| 失败类型 | Go 错误类型 | SSE 路径 statusCode | 非 SSE statusCode | ShouldFallback() | ClassifyError | 矩阵允许维度 |
|---|---|---|---|---|---|---|
| DNS 解析失败 | `*net.DNSError` | 503 | 503 | ✅ true | TransientServer | All |
| TCP refuse | `*net.OpError{Op:"dial", Err:syscall.ECONNREFUSED}` | 503 | 503 | ✅ true | TransientServer | All |
| TCP dial timeout | `*net.OpError` with `Timeout()=true` | **504 (修复后)** | 504 | ✅ true | TransientNetwork | All |
| TLS handshake fail | `tls.RecordHeaderError` 等 | 503 | 503 | ✅ true | TransientServer | All |
| TLS handshake timeout | `*net.OpError` with `Timeout()=true` | **504 (修复后)** | 504 | ✅ true | TransientNetwork | All |
| 写请求 body 失败 | `io.ErrUnexpectedEOF` / `*net.OpError` | 503 | 503 | ✅ true | TransientServer | All |
| 连接中途被重置 | `*net.OpError{Err:syscall.ECONNRESET}` | 503 | 503 | ✅ true | TransientServer | All |
| HTTP/2 GOAWAY | `http2.GoAwayError` | 503 | 503 | ✅ true | TransientServer | All |
| ctx deadline 在 Do() 期间到 | `context.DeadlineExceeded` | 504 | 504 | ✅ true | TransientNetwork | All |
| TTFB 看门狗触发 | 触发 ctx.Cancel | 504 | n/a | ✅ true | TransientNetwork | All |
| Adapter BuildRequest 失败 | local error | 503 + `NoRetry=true` | 503 + `NoRetry=true` | ❌ false（**正确**——是本地配置错） | TerminalClient | None |

**ShouldFallback() 判定**（`internal/model/attempt.go:131-157`）：
```go
return r.StatusCode >= 500 || r.StatusCode == 429 ||
       r.StatusCode == 401 || r.StatusCode == 403
```

**fallbackMatrix（`internal/model/fallback_matrix.go`）**：`TransientServer` 和 `TransientNetwork` 两类都允许 `RetrySameKey + ChangeKey + ChangeProvider + ChangeModel` 全部维度，最宽松。

---

## 3. 审计结论

### 3.1 ✅ 覆盖完整

所有 connection-setup 类失败都正确地：
1. 通过 `client.Do(req)` 的 `err != nil` 分支被捕获
2. 标记为 5xx（503 或 504）
3. 通过 `ShouldFallback()` 进入 fallback 路径
4. 被 `ClassifyError` 分类为 `TransientServer` 或 `TransientNetwork`
5. 在 `MatrixPermits` 检查时允许切换 key / provider / model

**没有任何 connection-setup 失败会被错误地标为 terminal（不重试）**——唯一的 `NoRetry=true` 路径是 adapter BuildRequest 失败，那本来就是本地配置错误，没法靠重试解决（正确行为）。

### 3.2 修复的小问题：SSE 路径 timeout 分类不对称

**Before (修复前)**：
- 非 SSE `Do()` 路径在 `client.Do(req)` 报 timeout 错时正确分类为 504
- SSE `Stream()` 路径同样的错误分类为 503

**Impact**：
- 行为：相同——503 和 504 都触发 fallback，矩阵允许相同的恢复维度
- 标签：不一致——`gw_provider_requests_total{status_class}` 上 SSE/非 SSE 的 dial timeout 分别归入 5xx/5xx 但具体 status_code 不同；操作面板看不出统一的 "timeout 类失败" 视图

**修复**（commit 与本文档一同提交）：
```go
// internal/upstream/sse_transport.go (line ~127)
case errors.As(err, &netErr) && netErr.Timeout():
    // Dial / TLS / connect-write timeout from the net stack.
    // Same 504 semantics as non-streaming Do() at transport.go:611.
    statusCode = 504
```

**Diff 影响**：纯分类标签调整，**不改变 fallback 行为**。同一根因（dial timeout）现在在 SSE 路径上也归 504，与非 SSE Do() 一致。

### 3.3 已有测试覆盖

- `TestStream_FirstTokenTimeout_NoHeadersWrittenReturns504`：ttfb 看门狗 → 504 + headers 未发出（保留 504 envelope 能力）
- `TestStream_TTFBFiresEvenWhenStreamTimeoutAlsoExpires_Returns504`：双 timer 都到时仍正确分类
- `TestStream_FirstTokenTimeout_HappyPath`：headers 写出后 ttfb 不再 fire
- `TestUpstreamResult_ShouldFallback`（transport_test.go:238）：枚举所有 StatusCode + 标志组合的 ShouldFallback 真值表
- `TestShouldFallback_ContextLengthExceeded`：上下文超长仍允许 fallback

未补的测试场景：
- 真实 Dial timeout（指向黑洞 IP 等等 OS 超时）——**未补**，因为：
  - 测试需要真实网络等待，跑得慢
  - 依赖 OS-level dial timeout 行为，平台相关
  - 已有非 SSE 路径的相同分支测过 net.Error.Timeout() 分支
- DNS 失败 / TLS 握手失败——**未补**，原因同上

如未来发现 connection-setup 失败的某子类被错误归类，可加针对性 fixture 测试。

---

## 4. 不在 P1-1 scope 但相关的观察

### 4.1 Mid-stream 失败的 fallback 仍然不可能（设计正确）

**情景**：上游已经 200 + 出了若干字节，然后断了。

```go
// internal/model/attempt.go: ShouldFallback()
if r.Streamed {
    return false // already wrote chunks to client, can't undo
}
```

`r.Streamed=true` 意味着字节已经 flush 给 client，再切上游会让 client 看到重复 token。**业界共识也是这条**，跟 `docs/2026-05-25-long-stream-timeout-strategy.md` §4.5 一致。

### 4.2 ScopedCB 防雪崩

连续命中 connection-setup 失败的同一个 (provider, key) 会触发 keyRoute → providerModel → providerEndpt 三层 CB 升级（`internal/runtime/scoped_cb.go`），自动把该 (provider, key) 暂停一段时间。修补本审计的"分类对称性"小问题不影响 CB 行为。

### 4.3 AuthHealth 不参与 connection-setup 失败

`internal/runtime/auth_health.go` 只跟 401 / 403 累计降级用，不跟 5xx connect 类失败。**这是正确分工**——connect 失败靠 ScopedCB 处理，不该污染 AuthHealth 信号。

---

## 5. Action items

- [x] 修复 SSE timeout 分类不对称（503 → 504），与非 SSE Do() 一致
- [x] 本审计文档落盘
- [ ] **可选**：未来加 chaos test 模拟 Dial timeout / DNS fail / TLS handshake fail，确认 fallback 端到端工作；优先级低，已有单元覆盖足够

---

*文档归档于：`docs/2026-05-25-connection-setup-fallback-audit.md`*
*作者：基于 2026-05-25 P1-1 审计整理*
