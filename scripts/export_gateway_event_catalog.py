#!/usr/bin/env python3
from __future__ import annotations

import json
import zipfile
from datetime import datetime, timezone
from pathlib import Path
from xml.sax.saxutils import escape

ROOT = Path(__file__).resolve().parents[1]
OUT = ROOT / "docs" / "gateway_event_catalog.xlsx"

SCHEMAS = {
    "RequestEvent": ROOT / "internal" / "observe" / "contracts" / "request_event.schema.json",
    "GatewayEvent": ROOT / "internal" / "observe" / "contracts" / "gateway_event.schema.json",
    "UsageEvent": ROOT / "internal" / "observe" / "contracts" / "usage_event.schema.json",
    "ErrorEvent": ROOT / "internal" / "observe" / "contracts" / "error_event.schema.json",
    "OpsEvent": ROOT / "internal" / "observe" / "contracts" / "ops_event.schema.json",
}

OVERVIEW_ROWS = [
    [
        "一级归档事件",
        "RequestEvent",
        "request_event",
        "已接线",
        "每个请求生命周期结束时只发 1 条；早失败由 ingress 发，正常链路由 dispatch defer 发",
        "LogEmitter: request_event；KafkaEmitter: gateway.request_events",
        "internal/observe/request_event_builder.go; internal/ingress/server.go:462; internal/dispatch/dispatch.go:451; internal/observe/kafka_emitter.go:170",
        "聚合型事件：把鉴权、路由、回退、尝试、告警、审计、trace 都收敛进一条消息，是当前代码里最值得消费的主事件。",
    ],
    [
        "过程事件",
        "GatewayEvent",
        "request_start",
        "已定义未接线",
        "请求刚进入网关时应发 1 条",
        "若启用则走 gateway.process_events / gateway_event",
        "internal/observe/gateway_event_builder.go:54; internal/observe/kafka_emitter.go:147",
        "多条细粒度过程事件模型之一；当前生产代码没有实际调用 BuildRequestStartEvent。",
    ],
    [
        "过程事件",
        "GatewayEvent",
        "stage_decision",
        "已定义未接线",
        "每个阶段决策点各发 1 条",
        "若启用则走 gateway.process_events / gateway_event",
        "internal/observe/gateway_event_builder.go:79; internal/observe/gateway_event_policy.go",
        "设计上承载 ingress/auth/routing/flow_control 等阶段决策；当前等价信息已折叠进 RequestEvent.decision.steps[]。",
    ],
    [
        "过程事件",
        "GatewayEvent",
        "attempt_event",
        "已定义未接线",
        "每次上游尝试各发 1 条",
        "若启用则走 gateway.process_events / gateway_event",
        "internal/observe/gateway_event_builder.go:87; internal/observe/gateway_event_policy.go",
        "设计上承载 provider 尝试明细；当前等价信息已折叠进 RequestEvent.decision.attempts[]。",
    ],
    [
        "过程事件",
        "GatewayEvent",
        "request_end",
        "已定义未接线",
        "请求结束时应发 1 条",
        "若启用则走 gateway.process_events / gateway_event",
        "internal/observe/gateway_event_builder.go:123",
        "设计上承载结果、token、quota settle、trace；当前等价信息已折叠进 RequestEvent.usage/error/trace。",
    ],
    [
        "过程事件",
        "GatewayEvent",
        "ops_event",
        "已定义未接线",
        "运行时关键运维动作时应发 1 条",
        "若启用则走 gateway.process_events / gateway_event",
        "internal/observe/gateway_event_builder.go:182",
        "这是 legacy 泛化 ops 事件；与 formal OpsEvent 是两套模型。",
    ],
    [
        "计量事件",
        "UsageEvent",
        "N/A",
        "已定义未接线",
        "请求完成后理论上每次发 1 条",
        "KafkaEmitter: gateway.usage_events；LogEmitter: usage_event",
        "internal/response/event_builder.go:12; internal/observe/kafka_emitter.go:112",
        "面向计费/统计的 request-level usage fact；当前代码只有 builder，没有生产发射点。",
    ],
    [
        "错误事件",
        "ErrorEvent",
        "N/A",
        "已定义未接线",
        "请求失败时理论上发 1 条",
        "KafkaEmitter: gateway.error_events；LogEmitter: error_event",
        "internal/response/event_builder.go:124; internal/observe/kafka_emitter.go:128",
        "面向失败诊断的单独错误事实；当前代码只有 builder，没有生产发射点。",
    ],
    [
        "运维事件",
        "OpsEvent",
        "ops_event",
        "已定义未接线",
        "系统级运维/治理动作时理论上发 1 条",
        "KafkaEmitter: gateway.ops_events；LogEmitter: ops_event",
        "internal/observe/request_event_builder.go:147; internal/observe/kafka_emitter.go:193",
        "formal ops 事件模型；当前代码里没有 BuildFormalOpsEvent 的实际调用。",
    ],
]

REQUEST_ENUM_ROWS = [
    ["decision.steps[].stage", "ingress", "入口解析阶段", "internal/ingress/server.go"],
    ["decision.steps[].stage", "auth", "鉴权/准入阶段", "internal/ingress/server.go; internal/auth/*.go"],
    ["decision.steps[].stage", "routing", "路由规划阶段", "internal/dispatch/dispatch.go"],
    ["decision.steps[].stage", "dispatch", "调度器自身阶段", "internal/ingress/server.go"],
    ["decision.steps[].stage", "flow_control", "供应侧 gate / 并发 / 熔断探测阶段", "internal/dispatch/executor.go"],
    ["decision.steps[].component", "request_decode", "请求体/协议解析", "internal/ingress/server.go:435,446"],
    ["decision.steps[].component", "auth_chain", "整个鉴权链总结果", "internal/ingress/server.go:346,370,379,389"],
    ["decision.steps[].component", "dispatcher", "dispatcher 是否可用", "internal/ingress/server.go:409"],
    ["decision.steps[].component", "planner", "模型/Provider 规划器", "internal/dispatch/dispatch.go:223,345,351"],
    ["decision.steps[].component", "combined_rate_limiter", "统一限流器", "internal/auth/combined_rate_limiter.go:123,133,156,166"],
    ["decision.steps[].component", "quota_admission", "配额预留/准入", "internal/auth/quota_admission.go:164,184,203"],
    ["decision.steps[].component", "provider_gate_chain", "供应侧 gate 链", "internal/dispatch/executor.go:133,142"],
    ["decision.steps[].component", "provider_concurrency", "Provider 级并发限制", "internal/dispatch/executor.go:192"],
    ["decision.steps[].component", "circuit_breaker_probe", "半开熔断探测位", "internal/dispatch/executor.go:217"],
    ["decision.steps[].result", "pass", "通过", "多处"],
    ["decision.steps[].result", "reject", "拒绝", "多处"],
    ["decision.steps[].result", "replay", "命中幂等回放，未真正转发到上游", "internal/ingress/server.go:346"],
    ["decision.steps[].result", "pass_fail_open", "依赖异常但按 fail-open 放行", "internal/auth/combined_rate_limiter.go:133"],
    ["decision.steps[].priority", "critical", "关键事件，理论上不应被采样掉", "internal/model/events.go"],
    ["decision.steps[].priority", "normal", "普通摘要级事件", "internal/model/events.go"],
    ["alerts[].type", "panic", "dispatch recover 到 panic", "internal/dispatch/dispatch.go:314"],
    ["alerts[].type", "budget_alert", "软预算/软阈值告警", "internal/auth/quota_policy_evaluator.go:147"],
    ["alerts[].severity", "critical", "严重告警", "internal/dispatch/dispatch.go:314"],
    ["alerts[].severity", "warning", "预警级告警", "internal/auth/quota_policy_evaluator.go:147"],
    ["decision.attempts[].end_reason", "success", "该次尝试成功并返回结果", "internal/dispatch/executor.go:320"],
    ["decision.attempts[].end_reason", "non_retryable", "非可回退错误，直接结束", "internal/dispatch/executor.go:335"],
    ["decision.attempts[].end_reason", "fallback", "本次失败后继续尝试后续 plan", "internal/dispatch/executor.go:358"],
    ["usage.quota_settlement", "skipped", "没有 settle/rollback 动作", "internal/dispatch/finalizer.go:242"],
    ["usage.quota_settlement", "settled", "按真实 token 完成 quota settle", "internal/dispatch/finalizer.go:237"],
    ["usage.quota_settlement", "rollback", "释放此前的 quota reservation", "internal/dispatch/finalizer.go:240"],
    ["usage.status", "success", "最终请求成功", "internal/observe/request_event_builder.go:14-19"],
    ["usage.status", "failure", "最终请求失败 / 断连 / panic", "internal/observe/request_event_builder.go:14-19"],
]

GATEWAY_TYPE_ROWS = [
    ["request_start", "ingress", "请求刚进入网关", "method, path, response_contract, body_size, message_count, has_tool_calls, has_vision, model_parameters, metadata, tags, idempotency_key_present, start_time, route_policy_*", "internal/observe/gateway_event_builder.go:54"],
    ["stage_decision", "动态 stage", "阶段决策点", "decision_component, decision_result, attributes(阶段相关扩展字段)", "internal/observe/gateway_event_builder.go:79"],
    ["attempt_event", "upstream", "单次上游尝试", "attempt_index, status, status_code, logical_model, adapter_override, priority, attempt_end_reason, attempt_latency_ms, retry_after_ms, should_fallback, streamed, ttfb_ms, upstream_request_id, fallback_reason", "internal/observe/gateway_event_builder.go:87"],
    ["request_end", "response", "请求结束总结", "status, status_code, token/latency/quota/trace/error 相关 attributes", "internal/observe/gateway_event_builder.go:123"],
    ["ops_event", "动态 stage", "运维动作或系统状态变化", "attributes(运维扩展字段)", "internal/observe/gateway_event_builder.go:182"],
]

COMMON_META = {
    "version": ("事件契约版本。", "v1", "用于消费者做 schema 兼容判断。"),
    "event_type": ("事件类型。", "见总览或枚举 sheet", "不同事件模型的 event_type 取值不同。"),
    "event_id": ("事件唯一 ID。", "UUID", "下游可用它做幂等去重。"),
    "request_id": ("网关为本次请求生成/透传的请求 ID。", "UUID / req_xxx", "跨事件、日志、响应体串联主键。"),
    "occurred_at": ("事件发生时间。", "RFC3339 时间", "RequestEvent/OpsEvent 使用 time.Time 序列化。"),
    "ts": ("事件时间戳。", "UnixNano", "GatewayEvent/UsageEvent/ErrorEvent 使用纳秒时间戳。"),
    "tenant_id": ("租户 ID。", "tenant_xxx", "Kafka 分区和租户归属常用字段。"),
    "workspace_id": ("工作区 ID。", "ws_xxx", "用于更细粒度的业务归属。"),
    "app_id": ("应用 ID。", "app_xxx", "调用方应用标识。"),
    "key_id": ("调用网关的客户侧 key ID。", "key_xxx", "记录的是安全 ID，不是明文密钥。"),
    "key_type": ("客户侧 key 类型。", "tenant / workspace / app ...", "取值取决于 key 体系。"),
    "parent_key_id": ("父级 key ID。", "parent_key_xxx", "用于主子 key 关系追踪。"),
    "policy_ids": ("本次请求命中的策略 ID 列表。", "[policy-a, policy-b]", "来源于鉴权阶段的匹配结果。"),
    "app_name": ("客户端透传的应用名。", "X-App-Name", "便于业务维度分析。"),
    "session_id": ("客户端透传的会话 ID。", "X-Session-ID", "便于会话链路聚合。"),
    "end_user": ("业务最终用户标识。", "user_123", "通常来自标准请求里的 user 字段。"),
    "requester_ip": ("真实客户端 IP。", "1.2.3.4", "来源于 Real IP / Forwarded 解析。"),
    "user_agent": ("客户端 User-Agent。", "openai-python/1.x", "用于 SDK/端侧分析。"),
    "requested_model": ("客户端请求的逻辑模型。", "gpt-4o-mini", "如果未显式区分，builder 会回落到 rc.Model。"),
    "served_model": ("网关路由时采用的逻辑模型。", "gpt-4o-mini", "真正最终服务模型在 fallback 场景下更建议看 actual_model。"),
    "provider_id": ("Provider 标识。", "openai / anthropic / gemini", "用于供应侧归属。"),
    "provider": ("Provider 标识。", "openai / anthropic / gemini", "GatewayEvent/UsageEvent 里的供应商字段。"),
    "upstream_model": ("实际转发给上游的模型名。", "gpt-4o-mini-2024-xx", "可与 requested/served model 做映射。"),
    "upstream_request_id": ("上游厂商返回的 request ID。", "req_xxx / chatcmpl_xxx", "排查 provider 工单时很关键。"),
    "upstream_key_id": ("上游池子中选中的 key ID。", "uuid", "安全 ID，不是明文 API key。"),
    "upstream_key_alias": ("上游 key 的可读别名。", "hk-prod-01", "便于人工排查。"),
    "account_id": ("Provider 账户/账号 ID。", "acct_xxx", "供应侧账本、预算、归属常用。"),
    "method": ("HTTP 方法。", "POST", "入口请求的方法。"),
    "api_path": ("入口 API 路径。", "/v1/chat/completions", "可区分 chat / embeddings / responses 等协议入口。"),
    "call_type": ("调用类型。", "chat / embedding / image / tts / stt / rerank", "入口推断出的业务类型。"),
    "inbound_protocol": ("入站协议。", "openai / responses / anthropic / gemini / glm", "决定 decoder 和 formatter。"),
    "response_contract": ("响应契约。", "chat_completions / responses / anthropic_messages / gemini_generate / embeddings", "网关内部统一的响应协议分类。"),
    "body_size": ("原始请求体大小。", "字节数", "入口侧计算。"),
    "message_count": ("标准化消息条数。", "整数", "常用于聊天请求规模判断。"),
    "max_tokens": ("客户端请求的 max_tokens。", "整数", "配额准入可能据此做 cap。"),
    "is_stream": ("是否流式请求。", "true / false", "streaming 与非 streaming 行为差异大。"),
    "has_tool_calls": ("请求是否包含工具/函数调用能力。", "true / false", "基于标准化请求解析。"),
    "has_vision": ("请求是否包含视觉/多模态输入。", "true / false", "基于标准化请求解析。"),
    "model_parameters": ("模型参数字典。", "temperature / top_p / reasoning 等", "用于审计与后续分析。"),
    "metadata": ("业务侧透传的元数据字典。", "map[string]string", "便于业务标签分析。"),
    "tags": ("结构化标签数组。", "[prod, finance]", "业务自定义标签。"),
    "idempotency_key": ("幂等键。", "字符串", "存的是网关作用域内的幂等 key。"),
    "is_idempotent_replay": ("是否命中幂等回放。", "true / false", "true 表示未真实调用上游而直接回放缓存结果。"),
    "routing_strategy": ("本次请求采用的路由策略。", "fixed_order / weighted_model / ...", "由 planner 决定。"),
    "routing_reason": ("路由选择原因。", "latency / policy / fallback ...", "帮助解释为什么选了当前 provider/model。"),
    "status": ("状态字段。", "success / failure", "具体含义取决于所在对象。"),
    "status_code": ("HTTP 状态码。", "200 / 429 / 500", "成功或失败都可用于定位问题。"),
    "input_tokens": ("输入 token 数。", "整数", "请求 prompt / input 部分。"),
    "output_tokens": ("输出 token 数。", "整数", "模型生成部分。"),
    "total_tokens": ("总 token 数。", "整数", "通常为 input + output。"),
    "prompt_tokens": ("输入 token 数。", "整数", "UsageEvent 中沿用 prompt 命名。"),
    "completion_tokens": ("输出 token 数。", "整数", "UsageEvent 中沿用 completion 命名。"),
    "cache_hit_tokens": ("命中 provider cache 的 token 数。", "整数", "只有 provider 返回该数据时才有值。"),
    "cache_write_tokens": ("写入 provider cache 的 token 数。", "整数", "只有 provider 返回该数据时才有值。"),
    "cache_miss_tokens": ("未命中 cache 的 token 数。", "整数", "只有 provider 返回该数据时才有值。"),
    "token_source": ("token 来源。", "provider / estimated", "provider=厂商真实返回；estimated=网关估算。"),
    "finish_reason": ("生成结束原因。", "stop / length / tool_calls / content_filter / error", "响应层解析出的结束原因。"),
    "disconnect_stage": ("断连阶段。", "before_upstream / stream_start / stream_mid", "主要用于流式请求中断诊断。"),
    "response_size_bytes": ("响应体大小。", "字节数", "用于流量规模分析。"),
    "latency_ms": ("总耗时。", "毫秒", "通常是从请求进入到响应完成。"),
    "ttfb_ms": ("首字节耗时。", "毫秒", "Time To First Byte。"),
    "started_at": ("开始时间。", "UnixNano", "通常是 rc.StartTime。"),
    "ended_at": ("结束时间。", "UnixNano", "请求/事件完成时间。"),
    "start_time": ("开始时间。", "UnixNano", "UsageEvent/GatewayEvent 使用纳秒时间戳。"),
    "end_time": ("结束时间。", "UnixNano", "UsageEvent/GatewayEvent 使用纳秒时间戳。"),
    "auth_cache_hit": ("鉴权缓存命中层级。", "lru / redis / db", "仅启用相关缓存时有值。"),
    "upstream_retry_after_ms": ("上游返回的 Retry-After。", "毫秒", "429/限流类问题排障关键字段。"),
    "stage": ("阶段名。", "ingress / auth / routing / flow_control / response ...", "具体候选值取决于事件类型。"),
    "type": ("类型字段。", "例如 panic / budget_alert / upstream_error", "具体含义取决于所在对象。"),
    "code": ("代码/错误码。", "invalid_request / soft_budget_threshold", "便于程序化统计。"),
    "message": ("可读消息。", "字符串", "便于人工排障。"),
    "severity": ("严重级别。", "warning / critical / ...", "通常用于告警分级。"),
    "attributes": ("扩展属性字典。", "map[string]any", "不同阶段/事件类型会放不同补充字段。"),
    "priority": ("优先级。", "critical / normal / detail", "GatewayEvent 或 decision step 的重要性等级。"),
    "recorded_at": ("该子记录写入 RequestContext 的时间。", "UnixNano", "适用于 steps / attempts / alerts。"),
    "attempt_index": ("第几次上游尝试。", "从 1 开始", "用于重试/回退顺序分析。"),
    "adapter_override": ("适配器覆盖值。", "openai / anthropic / gemini ...", "表示本次转发采用的显式 adapter。"),
    "retry_after_ms": ("该次尝试的 Retry-After。", "毫秒", "通常出现在 429。"),
    "should_fallback": ("本次失败后是否应该继续尝试 fallback。", "true / false", "来自 UpstreamResult.ShouldFallback()。"),
    "streamed": ("该次尝试是否走流式传输。", "true / false", "用于区分 stream/non-stream 行为。"),
    "operation": ("运维操作名。", "circuit_breaker_state_change", "formal OpsEvent 的动作标识。"),
    "source": ("事件来源组件。", "runtime / worker / dispatch ...", "formal OpsEvent 的来源模块。"),
    "sample_reason": ("采样保留原因。", "critical / core / stage_sample ...", "由 BufferedEmitter 采样策略补写。"),
    "decision_component": ("决策组件名。", "planner / quota_admission / auth_chain", "GatewayEvent.stage_decision 使用。"),
    "decision_result": ("决策结果。", "pass / reject / replay / pass_fail_open", "GatewayEvent.stage_decision 使用。"),
    "detail_level": ("细节级别。", "core / summary / detail", "GatewayEvent 使用。"),
    "attempt_end_reason": ("尝试结束原因。", "success / fallback / non_retryable", "GatewayEvent.attempt_event attributes 中的字段。"),
    "actual_model": ("真正最终服务本次请求的逻辑模型。", "fallback 后可能不同于 requested_model", "比 served_model 更能表达最终落在哪个逻辑模型上。"),
    "fallback_chain": ("尝试过的逻辑模型链路。", "[primary, fallback-1, ...]", "首元素总是主模型。"),
    "fallback_count": ("发生了多少次模型级 fallback。", "0,1,2...", "0 表示主模型直接成功。"),
    "fallback_reason": ("触发 fallback 的原因。", "gate_rejected / upstream_429 / upstream_5xx / attempt_timeout / primary_exhausted", "表示为什么会去下一个 plan / fallback model。"),
    "is_fallback": ("最终是否由 fallback 模型服务。", "true / false", "true 表示不是原始主模型直接服务。"),
    "route_policy_strategy": ("请求级 route policy 的策略名。", "fixed_order / weighted ...", "仅请求带 route policy 时有值。"),
    "route_policy_providers": ("route policy 指定的优选 providers。", "[openai, anthropic]", "仅请求带 route policy 时有值。"),
    "route_policy_attempts": ("route policy 指定的最大尝试次数。", "整数", "仅请求带 route policy 时有值。"),
    "route_policy_required_capabilities": ("route policy 要求的能力标签。", "[vision, tool_calling]", "仅请求带 route policy 时有值。"),
    "route_policy_required_params": ("route policy 要求 provider 支持的参数。", "[json_schema, reasoning]", "仅请求带 route policy 时有值。"),
    "route_policy_compliance_tags": ("route policy 要求的合规标签。", "[eu_only, pii_safe]", "仅请求带 route policy 时有值。"),
    "provider_response_headers": ("审计保留的上游响应头。", "map[string]string", "只保存挑选过的少量 header。"),
    "ingress_us": ("入口解析耗时。", "微秒", "ModuleTrace 字段。"),
    "auth_us": ("鉴权链耗时。", "微秒", "ModuleTrace 字段。"),
    "routing_us": ("路由规划耗时。", "微秒", "ModuleTrace 字段。"),
    "flow_control_us": ("供应侧 gate / 限流耗时。", "微秒", "ModuleTrace 字段。"),
    "adapt_us": ("协议适配耗时。", "微秒", "ModuleTrace 字段。"),
    "forward_us": ("HTTP 转发耗时。", "微秒", "ModuleTrace 字段。"),
    "response_us": ("响应处理耗时。", "微秒", "ModuleTrace 字段。"),
    "dispatch_us": ("dispatch 总耗时。", "微秒", "ModuleTrace 字段。"),
    "panic_value": ("panic 的值。", "字符串", "只在 panic recover 场景出现。"),
    "stack_trace": ("panic stack。", "字符串", "只在 panic recover 场景出现。"),
    "upstream_status_code": ("失败时记录的上游状态码。", "HTTP code", "只在 error 对象里使用。"),
    "upstream_body": ("上游错误响应体。", "字符串", "可能被截断，仅用于诊断。"),
    "disconnect_detected": ("是否检测到客户端/链路断连。", "true / false", "只在 failure 场景有意义。"),
    "disconnect_reason": ("断连原因。", "context canceled / sse_write_failed ...", "只在 failure 场景有意义。"),
    "quota_reserved": ("本次请求预留的 quota 总量。", "整数 token", "把多个 reservation.Reserved 求和。"),
    "quota_settlement": ("请求结束时 quota 的最终处理动作。", "skipped / settled / rollback", "反映 reservation 最终去向。"),
    "estimated_total_tokens": ("入口/鉴权阶段估算的总 token。", "整数", "用于 TPM / quota admission 等先验控制。"),
    "region": ("地域/区域。", "cn / us-east ...", "字段已预留，当前 builder 未赋值。"),
    "spend": ("总花费。", "浮点金额", "字段已预留，当前 builder 未赋值。"),
    "input_cost": ("输入成本。", "浮点金额", "字段已预留，当前 builder 未赋值。"),
    "output_cost": ("输出成本。", "浮点金额", "字段已预留，当前 builder 未赋值。"),
    "has_logged_content": ("是否已做内容落库/内容日志。", "true / false", "字段已预留，当前 builder 未赋值。"),
    "entitlement_id": ("权益/套餐 entitlement ID。", "ent_xxx", "从 rc.Meta 中提取。"),
}

EVENT_OVERRIDES = {
    "RequestEvent": {
        "base": ("调用身份与租户归属字段容器。", "object", "对应 RequestEventBase。"),
        "request": ("入站请求画像与路由条件容器。", "object", "对应 RequestEventRequest。"),
        "usage": ("本次请求的结果、token 与时延容器。", "object", "对应 RequestEventUsage。"),
        "error": ("最终失败详情容器。", "object", "只有失败/断连/panic 时才整体出现。"),
        "decision": ("路由、fallback、步骤、尝试容器。", "object", "对应 RequestEventDecision。"),
        "alerts": ("请求级告警列表。", "array", "当前代码会记录 panic 与 soft budget alert。"),
        "audit": ("审计字段容器。", "object", "当前主要存 provider response headers。"),
        "trace": ("模块耗时容器。", "object", "单位都是微秒。"),
        "usage.status": ("请求最终状态。", "success / failure", "success 要求未 panic、未断连且 HTTP 2xx/3xx。"),
        "usage.status_code": ("最终对客户端返回的状态码。", "HTTP code", "0 通常表示尚未形成有效响应。"),
        "error.stage": ("最终失败所在阶段。", "ingress / auth / routing / dispatch / upstream / response / panic", "由 rc.MarkFailure 写入。"),
        "error.type": ("最终失败类型。", "invalid_request_error / rate_limited / upstream_error / ...", "由 rc.MarkFailure 写入。"),
        "error.code": ("最终失败代码。", "invalid_request / no_available_provider / ...", "由 rc.MarkFailure 写入。"),
        "decision.steps": ("阶段决策步骤列表。", "array", "每次 observe.RecordDecision 都会追加一项。"),
        "decision.steps[].stage": ("发生决策的阶段。", "见 RequestEvent值域", "例如 ingress/auth/routing/flow_control。"),
        "decision.steps[].component": ("做出决策的组件。", "见 RequestEvent值域", "例如 planner、quota_admission。"),
        "decision.steps[].result": ("该步骤结果。", "pass / reject / replay / pass_fail_open", "枚举见 RequestEvent值域。"),
        "decision.steps[].detail": ("该步骤的细节级别。", "summary / detail", "当前代码由调用点决定。"),
        "decision.steps[].priority": ("该步骤的重要性。", "critical / normal / detail", "通常 critical 用于失败类决策。"),
        "decision.steps[].attributes": ("该步骤的补充上下文字段。", "map[string]any", "不同 component 填的键不同，例如 decision_basis、matched_quotas。"),
        "decision.attempts": ("上游尝试列表。", "array", "每次真正调用一个 plan 后追加一项。"),
        "decision.attempts[].priority": ("该 plan 的优先级。", "整数", "来自 AttemptPlan.Priority。"),
        "decision.attempts[].status": ("该次上游尝试结果。", "success / failure", "成功后请求可能立即结束；失败后可能继续 fallback。"),
        "decision.attempts[].status_code": ("该次尝试的上游状态码。", "HTTP code", "若 transport 失败也可能为 0。"),
        "decision.attempts[].end_reason": ("该次尝试为何结束。", "success / non_retryable / fallback", "枚举见 RequestEvent值域。"),
        "decision.attempts[].attributes": ("该次尝试的扩展字段。", "map[string]any", "当前至少包含 logical_model；fallback 场景可能追加 fallback_reason。"),
        "alerts[].stage": ("告警对应阶段。", "auth / dispatch ...", "与告警来源模块一致。"),
        "alerts[].type": ("告警类型。", "panic / budget_alert", "当前代码中只看到这两类。"),
        "alerts[].code": ("告警代码。", "panic / soft_budget_threshold", "便于程序化筛选。"),
        "alerts[].severity": ("告警级别。", "critical / warning", "当前代码中 critical=panic, warning=soft budget。"),
        "alerts[].message": ("告警文案。", "字符串", "用于人工查看。"),
        "alerts[].attributes": ("告警扩展字段。", "map[string]any", "budget alert 会带 quota 相关上下文。"),
        "audit.provider_response_headers": ("保留的上游响应头。", "map[string]string", "用于审计/诊断，不是所有 header 都会保留。"),
    },
    "GatewayEvent": {
        "event_type": ("GatewayEvent 子类型。", "request_start / stage_decision / attempt_event / request_end / ops_event", "详见 GatewayEvent子类型 sheet。"),
        "stage": ("事件所处阶段。", "ingress / upstream / response / 动态 stage", "不同子类型取值不同。"),
        "detail_level": ("事件细节层级。", "core / summary / detail", "用于采样和消费层级控制。"),
        "priority": ("事件优先级。", "critical / normal / detail", "GatewayEventPolicy 会基于它决定采样/保留。"),
        "attempt_index": ("第几次上游尝试。", "从 1 开始", "只在 attempt_event 场景有意义。"),
        "status": ("该 GatewayEvent 所描述动作的状态。", "success / failure", "常用于 attempt_event / request_end。"),
        "status_code": ("该 GatewayEvent 对应的 HTTP/上游状态码。", "HTTP code", "常用于 attempt_event / request_end。"),
        "attributes": ("扩展属性字典。", "不同子类型不同", "request_start/request_end/attempt_event 都把大部分细节放在这里。"),
    },
    "UsageEvent": {
        "status": ("请求最终状态。", "success / failure", "BuildUsageEvent 里按 HTTP 状态码判断。"),
        "status_code": ("最终响应状态码。", "HTTP code", "4xx/5xx 会让 status=failure。"),
        "actual_model": ("真正最终服务模型。", "字符串", "字段已在 struct 预留，但 BuildUsageEvent 当前未赋值。"),
        "fallback_chain": ("逻辑模型 fallback 链。", "数组", "字段已在 struct 预留，但 BuildUsageEvent 当前未赋值。"),
        "region": ("地域字段。", "字符串", "字段已预留，但 BuildUsageEvent 当前未赋值。"),
        "spend": ("总成本。", "浮点金额", "字段已预留，但 BuildUsageEvent 当前未赋值。"),
        "input_cost": ("输入成本。", "浮点金额", "字段已预留，但 BuildUsageEvent 当前未赋值。"),
        "output_cost": ("输出成本。", "浮点金额", "字段已预留，但 BuildUsageEvent 当前未赋值。"),
        "has_logged_content": ("是否写过内容日志。", "true / false", "字段已预留，但 BuildUsageEvent 当前未赋值。"),
    },
    "ErrorEvent": {
        "fail_stage": ("失败发生阶段。", "ingress / auth / dispatch / upstream / response", "BuildErrorEvent 的参数。"),
        "error_type": ("失败类型。", "timeout / rate_limited / quota_exceeded / upstream_error / internal ...", "BuildErrorEvent 的参数。"),
        "error_code": ("失败代码。", "字符串", "直接来自 APIError.Code。"),
        "upstream_body": ("上游返回的错误 body。", "字符串", "注释里写明建议截断到 512B，但当前 builder 只是直接复制 rc.UpstreamErrorBody。"),
    },
    "OpsEvent": {
        "event_type": ("formal 运维事件类型。", "ops_event", "当前常量固定为 ops_event。"),
        "source": ("事件来源模块。", "runtime / worker / dispatch ...", "由 BuildFormalOpsEvent 调用方传入。"),
        "operation": ("运维动作。", "circuit_breaker_state_change 等", "由 BuildFormalOpsEvent 调用方传入。"),
        "severity": ("严重等级。", "info / warning / error / critical 等", "当前没有硬编码枚举，由调用方约定。"),
    },
}


def load_schema(path: Path) -> dict:
    with path.open("r", encoding="utf-8") as fh:
        return json.load(fh)


def flatten_schema(node: dict, prefix: str = "") -> list[dict]:
    rows: list[dict] = []
    required = set(node.get("required", []))
    for name, prop in node.get("properties", {}).items():
        path = name if not prefix else f"{prefix}.{name}"
        typ = prop.get("type", "object")
        if isinstance(typ, list):
            typ = "|".join(typ)
        rows.append({"path": path, "type": typ, "required": name in required})
        if prop.get("type") == "object" and "properties" in prop:
            rows.extend(flatten_schema(prop, path))
        elif prop.get("type") == "array":
            items = prop.get("items", {})
            if isinstance(items, dict) and items.get("type") == "object":
                rows.extend(flatten_schema(items, path + "[]"))
    return rows


def field_leaf(path: str) -> str:
    if path.endswith("[]"):
        return path.split(".")[-1]
    leaf = path.split(".")[-1]
    if leaf.endswith("[]"):
        leaf = leaf[:-2]
    return leaf


def meta_for(event_name: str, path: str) -> tuple[str, str, str]:
    overrides = EVENT_OVERRIDES.get(event_name, {})
    if path in overrides:
        return overrides[path]
    leaf = field_leaf(path)
    if leaf in COMMON_META:
        return COMMON_META[leaf]
    if path.endswith("[]"):
        return ("列表字段。", "array", "具体元素结构见下一行。")
    if path.endswith("attributes"):
        return ("扩展属性字典。", "map[string]any", "不同场景放不同补充键值。")
    return ("字段语义可从命名直观理解。", "", "当前代码里没有额外注释/约束。")


def group_for(event_name: str, path: str) -> str:
    if event_name == "RequestEvent":
        if "." not in path:
            return "顶层"
        prefix = path.split(".", 1)[0]
        mapping = {
            "base": "base 调用身份",
            "request": "request 请求画像",
            "usage": "usage 用量结果",
            "error": "error 失败详情",
            "decision": "decision 路由/回退",
            "alerts": "alerts 告警",
            "audit": "audit 审计",
            "trace": "trace 耗时",
        }
        return mapping.get(prefix, prefix)
    if event_name == "GatewayEvent":
        if path in {"attributes", "event_type", "stage", "detail_level", "priority"}:
            return "过程控制"
        if path in {"status", "status_code", "attempt_index", "sample_reason", "decision_component", "decision_result"}:
            return "过程结果"
        if path in {"request_id", "client_request_id", "tenant_id", "workspace_id", "app_id", "key_id", "key_type", "parent_key_id", "policy_ids", "app_name", "session_id", "end_user", "requester_ip", "user_agent"}:
            return "调用身份"
        if path in {"requested_model", "served_model", "provider", "upstream_model", "upstream_key_id", "upstream_key_alias", "account_id", "inbound_protocol", "api_path", "call_type", "is_stream"}:
            return "请求与路由"
        return "顶层"
    if event_name == "UsageEvent":
        groups = {
            "event_id": "事件标识",
            "request_id": "事件标识",
            "ts": "事件标识",
            "tenant_id": "归属",
            "workspace_id": "归属",
            "key_id": "归属",
            "app_id": "归属",
            "key_type": "归属",
            "parent_key_id": "归属",
            "policy_ids": "归属",
            "entitlement_id": "归属",
            "end_user": "归属",
            "requester_ip": "归属",
            "user_agent": "归属",
            "metadata": "业务上下文",
            "tags": "业务上下文",
            "app_name": "业务上下文",
            "session_id": "业务上下文",
            "call_type": "调用特征",
            "inbound_protocol": "调用特征",
            "api_path": "调用特征",
            "is_stream": "调用特征",
            "model": "模型与路由",
            "provider": "模型与路由",
            "upstream_model": "模型与路由",
            "upstream_key_id": "模型与路由",
            "upstream_key_alias": "模型与路由",
            "account_id": "模型与路由",
            "routing_strategy": "模型与路由",
            "routing_reason": "模型与路由",
            "region": "模型与路由",
            "is_fallback": "模型与路由",
            "fallback_count": "模型与路由",
            "fallback_reason": "模型与路由",
            "actual_model": "模型与路由",
            "fallback_chain": "模型与路由",
            "message_count": "请求画像",
            "model_parameters": "请求画像",
            "has_tool_calls": "请求画像",
            "has_vision": "请求画像",
            "prompt_tokens": "计量",
            "completion_tokens": "计量",
            "total_tokens": "计量",
            "token_source": "计量",
            "spend": "成本",
            "input_cost": "成本",
            "output_cost": "成本",
            "status": "状态",
            "status_code": "状态",
            "finish_reason": "状态",
            "disconnect_stage": "状态",
            "is_idempotent_replay": "状态",
            "response_size_bytes": "状态",
            "upstream_request_id": "关联",
            "start_time": "时序",
            "end_time": "时序",
            "ttfb_ms": "时序",
            "latency_ms": "时序",
            "auth_cache_hit": "时序/鉴权",
            "has_logged_content": "内容日志",
            "ingress_us": "trace",
            "auth_us": "trace",
            "routing_us": "trace",
            "flow_control_us": "trace",
            "adapt_us": "trace",
            "forward_us": "trace",
            "response_us": "trace",
            "dispatch_us": "trace",
        }
        return groups.get(path, "顶层")
    if event_name == "ErrorEvent":
        groups = {
            "event_id": "事件标识",
            "request_id": "事件标识",
            "tenant_id": "归属",
            "workspace_id": "归属",
            "key_id": "归属",
            "model": "归属",
            "requester_ip": "归属",
            "user_agent": "归属",
            "app_name": "归属",
            "api_path": "归属",
            "fail_stage": "失败详情",
            "error_type": "失败详情",
            "error_code": "失败详情",
            "message": "失败详情",
            "status_code": "失败详情",
            "upstream_body": "失败详情",
            "ts": "时序",
        }
        return groups.get(path, "顶层")
    if event_name == "OpsEvent":
        groups = {
            "version": "顶层",
            "event_type": "顶层",
            "event_id": "顶层",
            "occurred_at": "顶层",
            "source": "运维来源",
            "operation": "运维来源",
            "severity": "运维来源",
            "message": "运维来源",
            "provider_id": "关联",
            "request_id": "关联",
            "tenant_id": "关联",
            "attributes": "扩展字段",
        }
        return groups.get(path, "顶层")
    return "顶层"


def source_for(event_name: str, path: str) -> str:
    if event_name == "RequestEvent":
        if path.startswith("decision.steps"):
            return "internal/model/request_context.go:224; internal/observe/event_helpers.go:37; internal/ingress/server.go; internal/auth/combined_rate_limiter.go; internal/auth/quota_admission.go; internal/dispatch/dispatch.go; internal/dispatch/executor.go"
        if path.startswith("decision.attempts"):
            return "internal/model/request_context.go:231; internal/observe/event_helpers.go:44; internal/dispatch/executor.go:320,335,358"
        if path.startswith("alerts"):
            return "internal/model/request_context.go:280; internal/observe/event_helpers.go:51; internal/auth/quota_policy_evaluator.go:147; internal/dispatch/dispatch.go:314"
        if path.startswith("audit"):
            return "internal/observe/request_event_builder.go:103"
        if path.startswith("trace"):
            return "internal/observe/request_event_builder.go:106"
        return "internal/observe/request_event_builder.go"
    if event_name == "GatewayEvent":
        if path == "sample_reason":
            return "internal/observe/emitter.go:129; internal/observe/gateway_event_policy.go"
        return "internal/observe/gateway_event_builder.go"
    if event_name in {"UsageEvent", "ErrorEvent"}:
        return "internal/response/event_builder.go"
    if event_name == "OpsEvent":
        return "internal/observe/request_event_builder.go:147"
    return ""


def rows_for_event(event_name: str) -> list[list[str]]:
    schema = load_schema(SCHEMAS[event_name])
    rows = []
    for item in flatten_schema(schema):
        meaning, example, note = meta_for(event_name, item["path"])
        rows.append([
            group_for(event_name, item["path"]),
            item["path"],
            item["type"],
            "Y" if item["required"] else "",
            meaning,
            example,
            source_for(event_name, item["path"]),
            note,
        ])
    return rows


def col_name(idx: int) -> str:
    out = []
    idx += 1
    while idx:
        idx, rem = divmod(idx - 1, 26)
        out.append(chr(ord("A") + rem))
    return "".join(reversed(out))


def make_sheet_xml(rows: list[list[str]]) -> str:
    max_cols = max((len(r) for r in rows), default=1)
    last_cell = f"{col_name(max_cols - 1)}{len(rows)}"
    parts = [
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>',
        '<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">',
        f'<dimension ref="A1:{last_cell}"/>',
        '<sheetViews><sheetView workbookViewId="0"><pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews>',
        '<sheetFormatPr defaultRowHeight="15"/>',
        '<sheetData>',
    ]
    for r_idx, row in enumerate(rows, start=1):
        parts.append(f'<row r="{r_idx}">')
        for c_idx, value in enumerate(row):
            ref = f"{col_name(c_idx)}{r_idx}"
            txt = escape(str(value or ""))
            parts.append(f'<c r="{ref}" t="inlineStr"><is><t xml:space="preserve">{txt}</t></is></c>')
        parts.append('</row>')
    parts.extend(['</sheetData>', '</worksheet>'])
    return "".join(parts)


def workbook_xml(sheets: list[tuple[str, str]]) -> str:
    items = []
    for idx, (name, _) in enumerate(sheets, start=1):
        items.append(
            f'<sheet name="{escape(name)}" sheetId="{idx}" r:id="rId{idx}"/>'
        )
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" '
        'xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">'
        '<workbookPr/>'
        '<bookViews><workbookView xWindow="0" yWindow="0" windowWidth="24000" windowHeight="12000"/></bookViews>'
        f'<sheets>{"".join(items)}</sheets>'
        '</workbook>'
    )


def workbook_rels_xml(sheet_count: int) -> str:
    rels = []
    for idx in range(1, sheet_count + 1):
        rels.append(
            f'<Relationship Id="rId{idx}" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet{idx}.xml"/>'
        )
    rels.append('<Relationship Id="rId{0}" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>'.format(sheet_count + 1))
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
        + "".join(rels)
        + '</Relationships>'
    )


def root_rels_xml() -> str:
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
        '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>'
        '<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>'
        '<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/extended-properties" Target="docProps/app.xml"/>'
        '</Relationships>'
    )


def content_types_xml(sheet_count: int) -> str:
    overrides = [
        '<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>',
        '<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>',
        '<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>',
        '<Override PartName="/docProps/app.xml" ContentType="application/vnd.openxmlformats-officedocument.extended-properties+xml"/>',
    ]
    for idx in range(1, sheet_count + 1):
        overrides.append(
            f'<Override PartName="/xl/worksheets/sheet{idx}.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>'
        )
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
        '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>'
        '<Default Extension="xml" ContentType="application/xml"/>'
        + "".join(overrides)
        + '</Types>'
    )


def styles_xml() -> str:
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">'
        '<fonts count="1"><font><sz val="11"/><name val="Calibri"/></font></fonts>'
        '<fills count="1"><fill><patternFill patternType="none"/></fill></fills>'
        '<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>'
        '<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>'
        '<cellXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/></cellXfs>'
        '<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles>'
        '</styleSheet>'
    )


def core_xml() -> str:
    now = datetime.now(timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" '
        'xmlns:dc="http://purl.org/dc/elements/1.1/" '
        'xmlns:dcterms="http://purl.org/dc/terms/" '
        'xmlns:dcmitype="http://purl.org/dc/dcmitype/" '
        'xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">'
        '<dc:title>Gateway Event Catalog</dc:title>'
        '<dc:creator>Codex</dc:creator>'
        f'<dcterms:created xsi:type="dcterms:W3CDTF">{now}</dcterms:created>'
        f'<dcterms:modified xsi:type="dcterms:W3CDTF">{now}</dcterms:modified>'
        '</cp:coreProperties>'
    )


def app_xml(sheet_count: int) -> str:
    titles = [
        "01_总览",
        "02_RequestEvent字段",
        "03_RequestEvent值域",
        "04_GatewayEvent字段",
        "05_GatewayEvent子类型",
        "06_UsageEvent字段",
        "07_ErrorEvent字段",
        "08_OpsEvent字段",
    ]
    vector = ''.join(f'<vt:lpstr>{escape(t)}</vt:lpstr>' for t in titles[:sheet_count])
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties" '
        'xmlns:vt="http://schemas.openxmlformats.org/officeDocument/2006/docPropsVTypes">'
        '<Application>Codex</Application>'
        f'<TitlesOfParts><vt:vector size="{sheet_count}" baseType="lpstr">{vector}</vt:vector></TitlesOfParts>'
        '</Properties>'
    )


def build_workbook() -> None:
    sheets = [
        (
            "01_总览",
            [
                ["一级分类", "事件模型", "event_type/子类型", "当前状态", "触发时机", "输出链路", "关键代码", "备注"],
                *OVERVIEW_ROWS,
            ],
        ),
        (
            "02_RequestEvent字段",
            [["模块", "字段路径", "JSON类型", "必填", "含义", "取值/示例", "当前代码来源", "备注"], *rows_for_event("RequestEvent")],
        ),
        (
            "03_RequestEvent值域",
            [["字段", "当前值", "含义", "关键代码"], *REQUEST_ENUM_ROWS],
        ),
        (
            "04_GatewayEvent字段",
            [["模块", "字段路径", "JSON类型", "必填", "含义", "取值/示例", "当前代码来源", "备注"], *rows_for_event("GatewayEvent")],
        ),
        (
            "05_GatewayEvent子类型",
            [["event_type", "默认 stage", "语义", "当前 builder 写入的核心字段/attributes", "关键代码"], *GATEWAY_TYPE_ROWS],
        ),
        (
            "06_UsageEvent字段",
            [["模块", "字段路径", "JSON类型", "必填", "含义", "取值/示例", "当前代码来源", "备注"], *rows_for_event("UsageEvent")],
        ),
        (
            "07_ErrorEvent字段",
            [["模块", "字段路径", "JSON类型", "必填", "含义", "取值/示例", "当前代码来源", "备注"], *rows_for_event("ErrorEvent")],
        ),
        (
            "08_OpsEvent字段",
            [["模块", "字段路径", "JSON类型", "必填", "含义", "取值/示例", "当前代码来源", "备注"], *rows_for_event("OpsEvent")],
        ),
    ]

    OUT.parent.mkdir(parents=True, exist_ok=True)
    with zipfile.ZipFile(OUT, "w", compression=zipfile.ZIP_DEFLATED) as zf:
        zf.writestr("[Content_Types].xml", content_types_xml(len(sheets)))
        zf.writestr("_rels/.rels", root_rels_xml())
        zf.writestr("xl/workbook.xml", workbook_xml([(name, "") for name, _ in sheets]))
        zf.writestr("xl/_rels/workbook.xml.rels", workbook_rels_xml(len(sheets)))
        zf.writestr("xl/styles.xml", styles_xml())
        zf.writestr("docProps/core.xml", core_xml())
        zf.writestr("docProps/app.xml", app_xml(len(sheets)))
        for idx, (_, rows) in enumerate(sheets, start=1):
            zf.writestr(f"xl/worksheets/sheet{idx}.xml", make_sheet_xml(rows))


if __name__ == "__main__":
    build_workbook()
    print(OUT)
