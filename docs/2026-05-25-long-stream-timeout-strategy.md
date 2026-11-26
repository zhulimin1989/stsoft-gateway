# 长流式响应断流：问题分析与应对策略

> 日期：2026-05-25
> 触发事件：token-gateway-prod-alb → 后端 chunked stream 在长 HTML 报告生成过程中断流
> 范围：所有经网关代理的 streaming LLM 调用（SSE / chunked transfer encoding）
> 性质：架构层策略文档，**不是 PR 计划**——优先级与方向梳理

---

## 1. 这次事故的归因

| 维度 | 结论 |
|---|---|
| **谁没传完整** | token-gateway-prod-alb（网关层）返回给后端的 chunked stream 中途断开 |
| **为什么** | 大概率是网关 ↔ Claude 上游通道在长流式输出时超时或断流；本次大输出 HTML 报告让单次 stream 太长，触发了链路中某个 idle / 硬性 timer |
| **不是谁** | 不是用户浏览器、不是前端 SSE 层、不是 workspace 文件系统、不是主动停止任务 |

**已采取的应急措施**：
1. 触发断流后不再死磕同一个 Claude 通道（fallback 到其它 key/provider）
2. 长报告类任务先拆 subagent，降低单次模型调用生成超大内容的概率

---

## 2. 问题本质

长流式输出的故障概率**随时长非线性增长**。原因是中间每一跳都有自己的 timer，任何一跳超时就杀流；流越长，每跳触发的概率独立累积。

```
Client → ALB → Gateway → Claude
        ①     ②          ③
```

- 每个箭头是一个网络段，存在 TCP keepalive / NAT 表项 / 中间设备 idle 风险
- 每个节点是一个进程，存在 read/write timer + 业务硬上限

**关键洞察**：单纯延长 timer **不解决根本问题**——只是把概率降低，没消除。要真正解决，必须在协议层或架构层动手。

---

## 3. 杀手清单（按经验频率排序）

| # | 杀手 | 典型默认值 | 表现 | 调整方向 |
|---|------|-----------|------|----------|
| 1 | **AWS ALB idle_timeout** | 60s | 上游"思考"超过 60s 没字节流出 → ALB 主动 RST | 拉到 4000s（max） + 配合 keepalive 帧 |
| 2 | **Gateway `http.Server.WriteTimeout`** | 30s/60s | Go 里这个值非零会直接杀 SSE | SSE 路径必须解除 / 设极大 |
| 3 | **上游 LLM 硬上限** | Anthropic / OpenAI ~10min | 真正生成 60k token 的请求会撞墙 | 改用 batch / background API |
| 4 | **Client 端 HTTP read deadline** | SDK 默认 30s-60s | `http.Client{Timeout: ...}` 会把 SSE 一起杀 | 用 per-request ctx，不用 Client.Timeout |
| 5 | **TCP keepalive / NAT 表项** | 5-15min | 罕见但真实，长寂静段被中间 NAT 设备清 | 链路级 keepalive + 应用层 ping |

**Debug 优先级**：拿 ALB target-group access log + 网关 disconnect_stage 标记，能直接定位是哪一跳先 RST 的。没观测就是猜。

---

## 4. 业界主流应对（5 种范式）

### 4.1 Keepalive 帧 + tune 所有 idle timer

**基础措施，ROI 最高**。SSE 协议天然支持注释行（`:keepalive\n\n`），不算 data，但**重置所有中间设备的 idle timer**。

- Anthropic 自己发 `event: ping`
- OpenAI 也发注释行（`:`）

**做法**：
- 网关侧每 15-20s 给客户端注一个 `:keepalive` 注释行（即使上游真的在思考没数据）
- ALB idle_timeout 拉到 4000s（max）
- 所有 hop 的 read/write idle 都 > 上游最长可能寂静（Claude 在 long-thinking 模式下可能 60-90s 不出 token）

这一步能消掉 ~80% 的"莫名其妙断流"。

### 4.2 异步化长任务：background + poll

**业界正在迁移的方向**。代表实现：

- **OpenAI Responses API** 的 `background: true` 模式：服务端存储结果，客户端轮询
- **Anthropic Message Batches API**：24h SLA，但稳定
- **内部 job pattern**：`POST /generate` → 返 `job_id` → 客户端 `GET /jobs/{id}` 轮询 → done 后 `GET /jobs/{id}/result`

**适用场景**：预期 > 5min 的任务（大报告、文档生成、批量改写）。把"长连接"问题转化成"短连接 + 状态机"，**所有 timer 都不再是问题**。

**代价**：延迟感知差（无 streaming UX）。所以是"长任务专用通道"，不是 streaming 的替代。

### 4.3 任务分解（你刚才做的）

**架构层的分治**。把"一次性生成 32k token HTML 报告"拆成：

1. 一次 outline 调用（small）
2. N 次 section 调用（each ≤ 4k output，**独立可重试**）
3. 一次 final stitching（small）

每段独立 retry / fallback / 计费。失败半径从"整份报告丢"缩到"一节重做"。

**业界叫法**：plan-then-execute / map-reduce over LLM / agentic decomposition。这是为什么 Claude Code 的 subagent、LangGraph 的 graph、CrewAI 的 task 都做这个抽象——不是因为"AI 智能体很酷"，**而是因为长流不可靠**。

### 4.4 Length-aware routing

基于**预期输出长度**分通道。短请求走 normal pool，长请求走 long-lived pool（更宽松 timer、更高优先级、更少混部）。

- 可以是同一个 upstream，但用不同 key / 不同 ALB / 不同 timeout config
- 进一步：根据 `max_tokens` 显式路由——`max_tokens > 16k` 的请求强制走 background 模式或者 long pool

### 4.5 流级重试

**Mid-stream 不可逆**：第一个字节已经发给客户端后，再"换一个 key 重新调上游"不能用——新的上游不知道前面已经吐了什么。所以业界默认：

| 阶段 | 处理 |
|---|---|
| **首字节前断** | 重试，换 key / 换 provider，客户端无感 |
| **首字节后断** | 流终止，向客户端发结束事件，由 client 决定是否"补完"（通常 client 用已收到的内容拼 prompt 续写） |

少数尝试中间态恢复的方案（Vercel AI SDK 早期、一些自建网关）都是把已 emit 的 token 在网关侧 buffer，但 buffer 跟"换 key 重生成"对不上——上游是 stateless 的，会重新从头开始，导致 client 看到重复 token。所以这条路**工业界普遍放弃**。

---

## 5. 网关现状对照

> 截至 2026-05-25，本网关 (`tokenplatform-gateway`) 在断流防护上的现状。

| 范式 | 现状 | 关键文件 |
|---|---|---|
| **HTTP WriteTimeout 对 SSE 解除** | ✅ 已做 | `internal/upstream/sse_transport.go:177-178`（"Cancel Server's WriteTimeout — SSE streams are long-lived"） |
| **SSE 单 chunk write deadline** | ✅ 已做（默认 10s） | `internal/upstream/transport.go:90-96`，`internal/upstream/sse_transport.go:354` `SSEWriteTimeoutMs` |
| **HTTP server WriteTimeout 配置** | ⚠️ 5min（`WriteTimeoutMs: 300000`） | `internal/distributed/config_propagation_test.go:463` 等；非 SSE 路径仍受限 |
| **DisconnectStage 观测** | ✅ 已做（`stream_start` / `stream_mid`） | `internal/model/request_events.go:DisconnectStage`，`internal/runtime/scoped_cb_classify_test.go` 一系列测试覆盖 |
| **首字节前重试（fallback 换 key/provider）** | ✅ 已做 | `internal/runtime/fallback_matrix.go` + `internal/dispatch/executor.go` AuthHealth / ScopedCB 联动 |
| **Mid-stream 错误分类**（不计 CB) | ✅ 已做（`StreamMidAbort` 短路 classify） | `internal/runtime/scoped_cb_classify_test.go:400-460` |
| **SSE keepalive 帧注入** | ❌ 未做 | 上游静默时网关不向 client 主动注 `:keepalive` |
| **ALB idle_timeout 配置** | ⚠️ 部署侧 | 需在 IaC / deploy checklist 显式拉到 4000s |
| **背景/异步任务 API** | ❌ 未做 | 无 `POST /generate` + `GET /jobs/{id}` 这套 |
| **Length-aware routing** | ❌ 未做 | `max_tokens` 不参与路由决策 |
| **Lease 心跳**（不是 SSE 心跳） | ✅ 已做 | `internal/engine/lease_concurrency.go` —— 但这是并发槽位心跳，不是给客户端发的应用层 ping |

### 5.1 最大风险点

按上面 §3 杀手清单对照网关现状：

1. **杀手 #1（ALB idle）+ 缺失的 keepalive 注入**：双重风险叠加。上游 thinking 60-90s 没字节时，ALB 会先 RST，而我们没有应用层 ping 兜底。**这次事故最可能的根因**。
2. **杀手 #2（WriteTimeout）**：SSE 路径已解除（✅）。非 SSE 路径有 5min 上限，对生成型请求基本够用。
3. **杀手 #3（上游硬上限）**：现在还没碰到，因为分发 + fallback 多次小流；将来报告类长输出会顶到。

---

## 6. 优先级建议（按 ROI 排序）

| 优先级 | 行动项 | 工作量 | 收益 | 性质 |
|---|---|---|---|---|
| **P0** | SSE keepalive 帧注入（每 15-20s `:keepalive\n\n`） | 0.5 天 | 砍掉 80% ALB-杀-流的事故 | 代码 |
| **P0** | ALB idle_timeout = 4000s（IaC） | 0.5 天 | 配合 keepalive 才能生效 | 部署 |
| **P0** | `disconnect_stage` 维度的 dashboard / 告警 | 0.5 天 | 没观测下次还是猜 | 观测 |
| **P1** | 首字节前 stream 连接级重试（已有 fallback 框架，确认覆盖 connection-setup 失败） | 1-2 天 | 解决"换一个就好"的 setup 类断流 | 代码 |
| **P1** | 长任务架构层分解（subagent / map-reduce） | 持续投入 | 真正解决 32k+ output 可靠性 | 上层产品 |
| **P2** | Background job + polling API | 1-2 周 | 给"想生成大报告"的场景一条稳定路 | 新 endpoint |
| **P2** | Length-aware routing（`max_tokens` 参与决策） | 2-3 天 | 显式分通道，long pool 独立调优 | 代码 |
| **不做** | Mid-stream 恢复 / 流 buffer | — | 工业界共识：成本高、对客户端不透明、上游不支持 | — |

---

## 7. 关键洞察

**不要把 streaming 当成"低延迟的同步调用"**。它是"长连接 + 时间不确定的多消息序列"——属于消息队列的世界观，**不属于 HTTP request/response 的世界观**。

一旦理解这个，所有抉择都清晰：

| 任务时长 | 推荐范式 |
|---|---|
| **短任务**（output < 60s） | streaming + keepalive + 连接级重试 |
| **中任务**（output 60s - 5min） | streaming + 任务分解（subagent / map-reduce） |
| **长任务**（output > 5min） | background + poll，**别强求 streaming UX** |

本次事故响应里采取的"fallback 通道 + subagent 拆分"两手，恰好对应 §6 表里 P1 的两条——方向是对的。**下一步最该补的是 keepalive + disconnect 观测**，因为没观测下次断流还是定位不到具体是哪一跳。

---

## 8. 行动项总结

### 立即（本周）
- [ ] **P0**: SSE 路径加 keepalive 帧注入，间隔 15-20s（`internal/upstream/sse_transport.go` 或 `internal/response/sse_transform.go`）
- [ ] **P0**: deploy checklist 校验 ALB idle_timeout = 4000s
- [ ] **P0**: `disconnect_stage` 拉到 dashboard，按 `stream_start` / `stream_mid` 分桶告警

### 短期（2 周内）
- [ ] **P1**: 审查 connection-setup 失败的 fallback 覆盖率（确认首字节前失败一定会触发 key/provider 切换）
- [ ] **P1**: 上层产品/客户端侧推动"长报告 → subagent 分解"成为默认模式

### 中期（1-2 月）
- [ ] **P2**: 新增 background generation endpoint（`POST /generate` + `GET /jobs/{id}`），优先服务报告 / 文档类任务
- [ ] **P2**: Length-aware routing：`max_tokens > 16k` 强制走 long pool 或 background 模式

### 永远不做
- ❌ Mid-stream token buffer + 跨上游恢复（上游 stateless，技术上行不通；客户端会看到重复 token）

---

## 附录 A：相关代码位置 quick lookup

| 关注点 | 文件 / 位置 |
|---|---|
| SSE 单 chunk write deadline | `internal/upstream/sse_transport.go:354`，`internal/upstream/transport.go:90-96` `SSEWriteTimeoutMs` |
| HTTP Server WriteTimeout 解除 | `internal/upstream/sse_transport.go:177-178` |
| DisconnectStage 字段定义 | `internal/model/request_events.go` `RequestEventUsage.DisconnectStage` |
| stream_mid 分类短路 | `internal/runtime/scoped_cb_classify_test.go:400-460` `TestClassifyError_DisconnectStageOverridesNormalized` |
| Fallback matrix（key / provider 切换） | `internal/model/fallback_matrix.go` |
| AuthHealth（401/403 累计降级） | `internal/runtime/auth_health.go` |
| 并发 lease 心跳（不是 SSE 心跳） | `internal/engine/lease_concurrency.go:167-243` |
| 当前 HTTP server timeout 配置 | `infra.ServerConfig{ReadTimeoutMs, WriteTimeoutMs}`，集成测试样例 `internal/ingress/server_test.go:17` |

## 附录 B：参考资料

- SSE 规范 keepalive 约定：注释行（`:` 开头）不算 data event，但能重置中间设备 idle timer
- AWS ALB idle timeout 文档：https://docs.aws.amazon.com/elasticloadbalancing/latest/application/load-balancer-target-groups.html
- Anthropic SSE event taxonomy：`message_start` / `content_block_*` / `ping` / `message_delta` / `message_stop`
- OpenAI Responses background mode：`background: true` + `response.id` 回轮询

---

*文档归档于：`docs/2026-05-25-long-stream-timeout-strategy.md`*
*作者：基于 2026-05-25 事故响应整理*
