package routing

import (
	mdl "github.com/tokenplatform/gateway/internal/model"
)

// PR-22Z: ParseModelName removed — client-supplied "provider/model"
// names are rejected at ingress (see model.ValidateClientModelName).
// Provider selection is the gateway's job, expressed via routes /
// route_policy, not via the model identifier.

// NormalizeRequest clamps parameters to valid ranges and caps max_tokens.
// Design ref: 网关功能清单 #25 — 请求标准化（参数归一化）
func NormalizeRequest(rc *mdl.RequestContext, maxOutput int) {
	if rc.Std == nil {
		return
	}

	// Temperature clamp: 0.0 ~ 2.0
	if rc.Std.Temperature != nil {
		t := *rc.Std.Temperature
		if t < 0 {
			t = 0
		} else if t > 2.0 {
			t = 2.0
		}
		rc.Std.Temperature = &t
	}

	// TopP clamp: 0.0 ~ 1.0
	if rc.Std.TopP != nil {
		p := *rc.Std.TopP
		if p < 0 {
			p = 0
		} else if p > 1.0 {
			p = 1.0
		}
		rc.Std.TopP = &p
	}

	// FrequencyPenalty clamp: -2.0 ~ 2.0
	if rc.Std.FrequencyPenalty != nil {
		fp := *rc.Std.FrequencyPenalty
		if fp < -2.0 {
			fp = -2.0
		} else if fp > 2.0 {
			fp = 2.0
		}
		rc.Std.FrequencyPenalty = &fp
	}

	// PresencePenalty clamp: -2.0 ~ 2.0
	if rc.Std.PresencePenalty != nil {
		pp := *rc.Std.PresencePenalty
		if pp < -2.0 {
			pp = -2.0
		} else if pp > 2.0 {
			pp = 2.0
		}
		rc.Std.PresencePenalty = &pp
	}

	// max_tokens cap to model max_output
	if maxOutput > 0 && rc.MaxTokens > maxOutput {
		rc.MaxTokens = maxOutput
		rc.Std.MaxTokens = maxOutput
	}
}
