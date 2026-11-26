# SRE 告警建议：长流式连接断流维度（P0-3）

> 日期：2026-05-25
> 配套：`docs/2026-05-25-long-stream-timeout-strategy.md`
> 范围：网关 (`tokenplatform-gateway`) 的 SSE 断流维度 Prometheus 告警规则建议
> 受众：SRE / Oncall

---

## 1. 一句话定位

2026-05-25 长流断流事故后，新增 Prometheus 指标 **`gw_sse_disconnect_total{stage, reason}`** —— SRE 可基于此**直接**对 SSE 截断告警，**不依赖** Kafka 事件消费者链路。

---

## 2. 指标说明

### 2.1 `gw_sse_disconnect_total`

- **类型**：Counter
- **代码位置**：`internal/observe/metrics.go` (`PrometheusRecorder.RecordSSEDisconnect`)
- **触发点**：`internal/dispatch/dispatch.go:postProcess` —— 单一终点，每个请求 ≤ 1 次自增
- **触发条件**：`rc.DisconnectStage != ""` —— 即异常终止流的所有路径

### 2.2 Label 取值

#### `stage` —— 断在哪里

| 值 | 含义 | 大致根因 |
|---|---|---|
| `before_upstream` | 还没打到上游就拒了 | policy / gate 拒，无业务影响 |
| `stream_start` | 上游 200 + headers 来了，**但一个字节正文都没出来** | 上游侧停、TTFB 超时、上游 thinking 卡死 |
| `stream_mid` | **拿到了部分正文，中途被截** | ALB idle / 网关↔客户端断、上游中途 EOF |
| `unknown` | DisconnectStage 未设置（指标侧 normalize 兜底） | 一般是非 SSE 路径走错；几乎不应出现 |

#### `reason` —— 哪个代码点检出的

| 值 | 来源 | 信号 |
|---|---|---|
| `first_token_timeout` | `sse_transport.go:133/277/311` | TTFB 看门狗触发，上游迟迟不出 token |
| `sse_read_error` | `sse_transport.go:287` | 从上游读时报错 |
| `sse_context_cancelled` | `sse_transport.go:323` | request ctx 被取消（多数是 client 主动关 / 上游 timeout 传导） |
| `sse_write_failed` | `sse_transport.go:414` | 写客户端时报错（slow client / 客户端断开 / ALB 杀连） |
| 自定义 | 各 fallback / policy 路径 | 业务侧分类 |

### 2.3 与 RequestEvent 字段的关系

`gw_sse_disconnect_total` 是 `RequestEvent.usage.disconnect_stage` + `RequestEvent.error.disconnect_reason` 的 **Prometheus 投影**。

- 实时告警 → 用本指标
- 深度分析 / 历史排查 / 关联 token 计量 → 走 Kafka `gateway.request_events`

两套保持一致；canonical truth 仍是事件流。

---

## 3. 告警规则（PromQL）

### 3.1 P1（必上）：`stream_mid` 截断速率显著升高

```promql
# 5 分钟窗口 stream_mid 截断率 vs 上一小时 baseline 的 3 倍
(
  sum(rate(gw_sse_disconnect_total{stage="stream_mid"}[5m]))
  /
  clamp_min(sum(rate(gw_sse_disconnect_total{stage="stream_mid"}[1h] offset 5m)), 0.001)
) > 3
```

**触发含义**：网关↔客户端 / 网关↔上游链路在中途被切的频率突增。**最可能的根因排序**：
1. ALB idle_timeout 配置回退到默认 60s（IaC drift）
2. SSE keepalive 注入被关掉（PlatformConfig 误改）
3. 上游 provider 网络降级
4. 大批量客户端代码引入了 `http.Client{Timeout:...}` 把 SSE 杀掉

**Runbook**：
- 检查 ALB `idle_timeout` 配置（必须 4000s）
- 检查 gateway 启动日志的 `"SSE keepalive frame injection active"`（必须有，interval ≥ 15000ms）
- 看 `gw_sse_disconnect_total` 是否按 provider 集中 → provider 侧问题
- 按 client User-Agent 切片 → client SDK 配置问题

### 3.2 P1（必上）：`stream_start` 突增 = 上游 TTFB 慢

```promql
sum(rate(gw_sse_disconnect_total{stage="stream_start"}[5m])) > 0.1
# 0.1 events/s ≈ 6 次/分钟 — 调整阈值匹配本环境基线
```

**触发含义**：上游开始返回 headers 后，第一个 body 字节也吐不出来。基本上 = 上游 thinking 卡住或上游 provider 后端被打爆。

**Runbook**：
- 看 `gw_sse_disconnect_total{stage="stream_start", reason="first_token_timeout"}` 是否主导
  - 是 → 上游 TTFB > `FirstTokenTimeoutMs` (默认 30s)
  - 检查上游 provider status page；如有必要走 fallback provider
- 若 reason 是 `sse_read_error` → 上游连接质量问题（DNS / TLS / 重置）

### 3.3 P2：`first_token_timeout` 占比异常

```promql
# stream_start 类断流里 first_token_timeout 占比 > 50%
sum(rate(gw_sse_disconnect_total{stage="stream_start", reason="first_token_timeout"}[10m]))
/
clamp_min(sum(rate(gw_sse_disconnect_total{stage="stream_start"}[10m])), 0.001)
> 0.5
```

**触发含义**：网关 TTFB 看门狗（`FirstTokenTimeoutMs`，默认 30s）成为主要杀手。要么上游真的慢，要么阈值配低了。

**Runbook**：
- 查看 `gw_provider_latency_seconds` p95 / p99 是否同时上升
- 若上游真的变慢，调高 `PlatformConfig.first_token_timeout_ms`
- 若上游正常，看是否大量请求是 cold-start 或冷连接（HTTP/2 池为空）

### 3.4 P2：keepalive 失效告警（间接指标）

> **直接告警 keepalive 是否生效** 在网关侧没有专门指标——但可以**间接**通过：
> "ALB 之后 60s 内出现一批 stream_mid，但 gateway 侧的 stream timeout 远大于 60s" 这一组合判断。

```promql
# 报警语义：gateway 还没自己 timeout，stream_mid 就来了一批
sum(rate(gw_sse_disconnect_total{stage="stream_mid", reason="sse_write_failed"}[1m])) > 0
and
sum(rate(gw_provider_latency_seconds_bucket{le="60"}[5m])) ==
sum(rate(gw_provider_latency_seconds_count[5m]))
# 即 60s 内 100% 的上游请求都已完成 → 不是上游慢，是中间设备杀
```

不完美但能定向到"中间层杀流"假设；进一步靠 ALB target-group 5xx + RST 速率交叉验证。

### 3.5 信息（非告警）：分维度看板查询

#### Top-N 断流原因
```promql
topk(5, sum by (reason) (rate(gw_sse_disconnect_total[5m])))
```

#### 断流总速率 vs 总请求速率
```promql
sum(rate(gw_sse_disconnect_total[5m]))
/
sum(rate(gw_requests_total{path=~"/v1/chat/completions|/v1/messages|/v1/responses"}[5m]))
```

#### 按 stage 拆分时间序列
```promql
sum by (stage) (rate(gw_sse_disconnect_total[5m]))
```

---

## 4. 告警阈值校准建议

| 项 | 默认建议 | 调整方式 |
|---|---|---|
| `stream_mid` 突增倍数 | 3x | 看本环境真实波动，重新设 |
| `stream_start` 速率阈值 | 0.1 events/s | 按总 QPS × 历史断流占比设；典型健康环境应 < 0.01 events/s |
| `first_token_timeout` 占比 | 50% | 高占比说明 timeout 配置 / 上游慢成主因；保持 50% 较敏感 |
| 评估窗口 | 5m | 长流场景下太短会误报；不应短于 60s |

**建议节奏**：
- 上线后第 1 周：所有阈值 +50%（防警报海），同时盯 Grafana 实际波形
- 第 2 周收紧到本表推荐值
- 月度复检：基于 P50/P90/P99 历史值重新校准

---

## 5. 配套观测

> 告警只是入口；调查靠下面这些。

| 关注点 | 数据源 | 用法 |
|---|---|---|
| 完整断流上下文 | Kafka `gateway.request_events`（topic）| `request_id` 反查 → 完整 attempt 链 + finish_reason + token 计量 |
| Token 计量误差 | `RequestEvent.usage.token_source` | `stream_mid` 时 `token_source != "provider"` 必然，billing 端按 `disconnect_stage` join |
| 上游延迟 | `gw_provider_latency_seconds` | 上游本身是否慢，与断流关联 |
| 上游错误率 | `gw_provider_requests_total{status_class="5xx"}` | 上游侧错误是否同时上升 |
| 网关接收速率 | `gw_requests_total` | 是否流量异常 |
| 在飞 SSE 连接数 | `gw_sse_active_connections` | 连接数是否堆积（指向客户端慢 / kept-open）|

---

## 6. 部署 Action items

- [ ] 把本文 §3.1-3.3 三条 PromQL 配进 Alertmanager
- [ ] Grafana dashboard 加 §3.5 三个 panel
- [ ] 写 runbook 文档把 §3 各条 alert 触发后的 step-by-step 检查动作落地
- [ ] 上线后第一周专人盯，每天早会 review 误报 / 漏报情况调阈值
- [ ] 每月复检阈值 + 校准

---

*文档归档于：`docs/2026-05-25-sre-streaming-alert-recommendations.md`*
*作者：基于 2026-05-25 P0-3 落地整理*
