package observe

import "strings"

var stepCodeByName = map[string]string{
	"请求进入网关":                               "ingress.request_enter",
	"请求解码":                                 "ingress.request_decode",
	"开始执行认证与转发主链路":                         "gateway.main_flow",
	"执行认证链":                                "auth.chain",
	"进入调度与转发":                              "dispatch.enter",
	"调度与转发完成":                              "dispatch.finish",
	"开始路由规划":                               "routing.plan_start",
	"路由规划":                                 "routing.plan_finish",
	"模型主路由解析":                              "routing.model_resolve",
	"配额降级目标判定":                             "routing.degrade_eval",
	"跨模型 fallback 规划":                      "routing.fallback_plan",
	"追加 fallback 模型计划":                     "routing.fallback_append",
	"fallback 模型权限检查":                      "routing.fallback_permission",
	"执行上游转发":                               "dispatch.execute",
	"检查上游 key cooling":                     "upstream.key_cooling",
	"冷却放行":                                 "routing.cooling_fail_open",
	"解析 provider profile 与 adapter bundle": "dispatch.provider_binding",
	"准备上游尝试":                               "upstream.attempt_prepare",
	"上游尝试完成":                               "upstream.attempt_finish",
	"处理上游响应":                               "response.process",
	"响应已写回客户端":                             "response.write_back",
	"请求结束":                                 "request.end",
}

func stepCode(step string) string {
	if code, ok := stepCodeByName[step]; ok {
		return code
	}
	if strings.HasPrefix(step, "执行 ") && strings.HasSuffix(step, " 检查") {
		return "auth.checker"
	}
	return ""
}

var decisionStepCodeByStageComponent = map[string]string{
	"ingress.request_decode":                    "ingress.request_decode",
	"auth.auth_chain":                           "auth.chain",
	"auth.unified_policy_gate":                  "auth.policy_gate",
	"routing.planner":                           "routing.plan_finish",
	"routing.cooling":                           "upstream.key_cooling",
	"dispatch.dispatcher":                       "dispatch.finish",
	"flow_control.provider_gate_chain":          "flow_control.provider_gate_chain",
	"flow_control.provider_concurrency":         "flow_control.provider_concurrency",
	"flow_control.provider_account_concurrency": "flow_control.provider_account_concurrency",
	"flow_control.circuit_breaker_probe":        "flow_control.circuit_breaker_probe",
}

func decisionStepCode(stage, component string) string {
	key := sanitizeCodeSegment(stage)
	if component != "" {
		key += "." + sanitizeCodeSegment(component)
	}
	if code, ok := decisionStepCodeByStageComponent[key]; ok {
		return code
	}
	return key
}

func sanitizeCodeSegment(value string) string {
	value = strings.TrimSpace(strings.ToLower(value))
	replacer := strings.NewReplacer(" ", "_", "-", "_", "/", "_")
	return replacer.Replace(value)
}
