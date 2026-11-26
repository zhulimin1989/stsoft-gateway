# Length-aware routing 设计（P2-2）

> 日期：2026-05-25
> 触发：`docs/2026-05-25-long-stream-timeout-strategy.md` §6 P2 第二条
> 状态：**设计 + 观测一期落地**，长池真正分通道落地分阶段
> 目的：根据预期输出长度（`max_tokens`）把请求分通道，让长生成走独立 timeout/并发/队列配置，缩小"一个 60k token 报告把整池 timeout 调高就拖垮所有短请求"的连带损害

---

## 1. 问题陈述

当前网关对所有请求一视同仁地用同一组 timeout / 并发 / 重试预算：

| 配置 | 默认 | 适用 |
|---|---|---|
| `StreamTimeoutMs` | 300s | 所有 stream 请求 |
| `FirstTokenTimeoutMs` | 30s | 所有 stream 请求 |
| `provider_cc` 并发 | 全局 | 所有请求 |

**问题**：
- 一个 `max_tokens=64k` 的报告请求需要 5-10 分钟，会顶到 `StreamTimeoutMs` 上限
- 想让长请求成功 → 调高 `StreamTimeoutMs` → 短请求的快速失败检测变迟钝
- 长请求占用并发 slot 时间长 → 挤压短请求容量
- 不同上游 key 容量 / 速率 / context window 差别大，长请求其实只能落在少数 key 上

**业界共识**（参 `long-stream-timeout-strategy.md` §4.4）：基于"预期输出长度"做物理 / 逻辑分通道。

---

## 2. 设计目标

| ID | 目标 |
|---|---|
| G1 | 短/中/长三类请求有不同的 timeout/并发/路由策略 |
| G2 | 操作侧可观测各类请求的真实分布，先有数据再调参 |
| G3 | 不破坏现有 contracts；客户端无需感知 |
| G4 | 设计支撑后续把"长任务"进一步分流到 background API（P2-1）|

**非目标**：
- 不在本期改变请求体接收逻辑（`max_tokens` 字段依旧客户端自填）
- 不引入按 prompt token 估算的预测器（先用 `max_tokens` 上限值，再后续优化）

---

## 3. 分类规则

**`RequestLengthClass`** 三档：

| Class | 触发条件 | 含义 |
|---|---|---|
| `short` | `max_tokens` 未设置（0）或 ≤ 2048 | 短回复 / FAQ / 简单工具调用 |
| `normal` | 2048 < `max_tokens` ≤ 16384 | 一般对话 / 中等长度生成 |
| `long` | `max_tokens` > 16384 | 大报告 / 长文档 / 代码批量生成 |

阈值可热配：`PlatformConfig.LengthRouting{LongThreshold, ShortThreshold}`。

**为什么用 `max_tokens` 而不用 prompt 长度**：
- 长 prompt 不等于长输出（一个 RAG 调用 prompt 40k token 输出可能就 500 token）
- `max_tokens` 是客户端意图的上限声明，最接近"打算让上游算多久"
- 客户端不填 `max_tokens` 时多数 SDK 默认 1024 ≈ short

---

## 4. 落地分两期

### 4.1 一期（本 PR 内）：分类 + 观测

**改动范围**：
1. `internal/model/length_class.go` 新文件，提供：
   ```go
   type RequestLengthClass string
   const (
       LengthClassShort  RequestLengthClass = "short"
       LengthClassNormal RequestLengthClass = "normal"
       LengthClassLong   RequestLengthClass = "long"
   )
   type LengthThresholds struct {
       ShortMaxTokens int // <= → short
       LongMinTokens  int //  > → long
   }
   func ClassifyRequestLength(maxTokens int, t LengthThresholds) RequestLengthClass
   ```
2. `configsync.PlatformConfig` 新增 `LengthRouting LengthRoutingConfig` 字段（含两个阈值；零值兜底 2048/16384）
3. `model.RequestEventRequest` 新增 `LengthClass string` 字段
4. `observe.BuildRequestEvent` 计算并填入
5. Prometheus 标签维度：在 `gw_requests_total` / `gw_provider_requests_total` 上增加 `length_class` label（label cardinality +3，可接受）

**收益**：
- 不改变任何路由行为
- 立刻有真实流量按类别分布的观测数据
- 1-2 周观测后用真实分布调阈值
- 后续二期落地时不需要再补观测

### 4.2 二期（独立 PR，需 1-2 周）：真的分池

**前置依赖**：一期数据看 1-2 周，确认 long class 占比 + 真实 `max_tokens` 上限分布。

**Pool 抽象**（草案）：

```yaml
# PlatformConfig 扩展（publisher 端）
length_routing:
  enabled: true
  short_max_tokens: 2048
  long_min_tokens: 16384
  pools:
    short:
      stream_timeout_ms: 120000
      first_token_timeout_ms: 15000
      max_concurrent: 200
    normal:
      stream_timeout_ms: 300000   # current default
      first_token_timeout_ms: 30000
      max_concurrent: 100
    long:
      stream_timeout_ms: 900000   # 15 min — closer to upstream hard limit
      first_token_timeout_ms: 60000
      max_concurrent: 20          # tight cap
      key_tag_filter: "long_capable"  # only keys tagged this can serve long
```

**Planner 改造点**：
- `routing.Planner.Plan` 接收 `lengthClass`（从 rc 派生）
- Key 过滤器新增"按 tag 匹配"维度——key 上加 `tags: ["long_capable"]`，long 池只放 tagged key
- `TransportOptions` 不再是全局单实例，每 length_class 有一套

**Risks**：
1. Key tagging 需要 publisher 端 schema 改造，跨仓
2. 三个 transport instance → 连接池碎片化（per-host pool 重叠）；需 share underlying http.Transport
3. 短池配置过紧时，把本来能走的请求误判为 long 反而拒掉——需要 fallback：long 池被拒 → 退到 normal 池重试一次
4. **`max_tokens` 不准时怎么办**：客户端报 `max_tokens=64000` 但实际只生成 800 token，请求占用了 long pool 的紧资源——浪费但不损害正确性；可后续用历史平均输出做修正

**Migration**：
- v1 (本期一期)：分类 + 观测，行为不变
- v2：pool 配置上线但 `enabled: false`，影子运行验证
- v3：`enabled: true`，灰度 10% → 50% → 100%
- v4：long pool 引入 key tagging

---

## 5. 与 P2-1（background job）的关系

`max_tokens > X` 的请求**应该考虑直接走 background API**，因为：
- 即使分了 long pool，单个流式请求拿 10-15 min 仍然脆弱
- background 模式天然避免所有 timer 问题（短 connection + poll）

二期的 long pool 是**过渡方案**——给"还在 streaming"的客户端一个比 normal pool 更宽松的通道；最终目标是把 long 类客户端搬到 background。

---

## 6. 一期实现清单（本 PR）

- [x] `internal/model/length_class.go` 新文件 + 单测
- [x] `RequestEventRequest.LengthClass` 字段 + JSON Schema 更新
- [x] `configsync.LengthRoutingConfig` 类型 + `PlatformConfig.LengthRouting` 字段 + 默认值
- [x] `observe.BuildRequestEvent` 计算 LengthClass
- [x] `metrics.go` 在 `gw_requests_total` 添加 `length_class` label（**否决**——参 §6.1 决策）
- [x] 文档：本设计文档 + `event-system-summary.md` 加一段对照

### 6.1 是否在 metric 上加 length_class label？

**否决**。理由：
- `gw_requests_total` 已经有 `path / status_class` 两维，再加一维使行数 ×3
- 一期阶段不知道 long class 真实占比；加了 label 但只有 short 维度有数据，浪费
- 真要按 length 切分析直接走 Kafka `RequestEvent.request.length_class`，Grafana 的 Loki/datasource 可以 join

二期把 long pool 落地时再决定是否加 metric label（届时知道是否 cardinality 值得）。

---

## 7. 行动项

### 立即（本 PR）
- [x] 一期实现完成 + 测试
- [x] 落 doc

### 短期（1-2 周）
- [ ] 观测真实流量按 length_class 分布
- [ ] 跟 publisher 团队对齐：key tagging（`tags: ["long_capable"]`）需要 schema 改造
- [ ] 评估上线时机

### 中期（1-2 月）
- [ ] 二期 pool 实现 PR
- [ ] 灰度 → 上线
- [ ] 沉淀 long pool 真实 SLO 数据

### 中长期
- [ ] 探索 background API（P2-1）让真正长任务走异步通道
- [ ] 探索基于历史输出实际 token 数的预测器替代 `max_tokens` 上限

---

*文档归档于：`docs/2026-05-25-length-aware-routing-design.md`*
*作者：基于 2026-05-25 P2-2 一期落地整理*
