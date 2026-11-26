# SSE 终态 Usage 合并告警

## 目标

当上游 Anthropic SSE 终帧已经提供累计 `input_tokens`，但网关合并后的普通输入没有采用该值时，在单次请求内立即产生信号，不再等到月度供应商对账才发现。

## 信号

- Prometheus counter：`gw_sse_usage_merge_anomaly_total{provider_id,outbound_protocol,field,reason}`
- RequestEvent alert：`stage=upstream_response`、`type=usage_merge`
- `reason=merge_mismatch`：终帧报告值与合并后的 UsageEvent 状态不一致，严重级别 `critical`
- `reason=non_monotonic`：上游累计 prompt/output 小于先前安全快照；网关保留安全值，严重级别 `critical`
- `reason=invalid_value`：上游返回负数或累计值加总溢出；网关保留上一份有效快照，严重级别 `critical`
- `reason=terminal_usage_missing`：已正常收到 `message_stop`，但没有终态 usage，严重级别 `critical`
- `reason=terminal_usage_partial`：终态 usage 不足以形成完整 provider 计量，严重级别 `critical`
- `reason=terminal_usage_disconnected`：断连前没有完整终态 usage，使用估算计量，严重级别 `warning`

`request_id` 保留在 RequestEvent 顶层；token 数值和终帧字段存在性进入 alert attributes。它们都不进入 Prometheus label，避免高基数。

完整终帧快照与可变计量投影不一致时，网关会在 quota finalizer 之前恢复终帧的 INPUT/CACHE/OUTPUT，防止较小值继续进入后续结算；告警本身不会执行金额冲正。缺失、部分或断连场景没有完整的 provider truth，仍必须按 `request_id` 隔离复核，并通过独立对账/冲正流程处理。

## 必须配置的生产规则

```promql
sum by (provider_id, outbound_protocol, field) (
  increase(gw_sse_usage_merge_anomaly_total{
    outbound_protocol="anthropic",
    reason=~"merge_mismatch|invalid_value"
  }[5m])
) > 0
```

建议直接路由 P1。任何一次命中都表示终态用量没有可靠进入计量事件，或上游提供了不可能安全结算的值。

累计值回退必须和 merge mismatch 一样直接告警：

```promql
sum by (provider_id, outbound_protocol, field) (
  increase(gw_sse_usage_merge_anomaly_total{
    outbound_protocol="anthropic",
    reason=~"non_monotonic|terminal_usage_missing|terminal_usage_partial"
  }[10m])
) > 0
```

断连估算独立监控，不与正常完成混在一起：

```promql
sum by (provider_id, outbound_protocol) (
  increase(gw_sse_usage_merge_anomaly_total{
    outbound_protocol="anthropic",
    reason="terminal_usage_disconnected"
  }[10m])
) > 0
```

## 灰度验收

1. 用故障注入把终帧 fresh input 保留为 250、把待发送 UsageEvent 的普通 input 改为 0，创建一条可控的 `merge_mismatch` series。
2. 确认新版本 `/metrics` 暴露该 counter、Prometheus 抓取值增加且 Alertmanager 能送达 on-call。
3. 用智谱 `glm-5.2` 正常流量确认 UsageEvent 满足：`prompt_tokens = input_tokens + cache_read_input_tokens + cache_creation_input_tokens`。
4. 确认正常全缓存请求（`input_tokens=0` 且 cache 大于 0）不触发告警。
5. 按 `request_id` 联查 RequestEvent alert、原始终帧和 UsageEvent，核对 `reported_value` 与 `merged_value`。
6. 验证终帧累计 prompt/output 回退时，最终结算值保留上一份安全快照，且 finalizer 在告警之后读取修复值。
7. 分别注入正常结束缺 usage 与中途断连，确认前者 critical、后者 warning 且 `token_source=estimated`。

本仓库不包含生产 PrometheusRule/Alertmanager 配置；以上规则必须同步落到实际监控配置仓库，并完成一次真实告警送达验证，才能视为“生产告警已上线”。当前 `/metrics` 受 `LoopbackOnly` 保护，生产部署还必须提供受网络策略或认证保护、且 Prometheus 实际可达的抓取路径；不能为了抓取直接把指标端点暴露到公网。
