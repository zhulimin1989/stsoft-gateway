package configsync

import (
	"encoding/json"
	"log/slog"
)

// Hardcoded last-resort defaults applied when neither Redis nor
// yaml-sourced defaultPlatform supplies a usable value for a field.
// These mirror catalog_loader.go:181-187's pre-merge fallback so the
// gateway always boots with sensible timeouts / body limits even with
// a misconfigured deploy.
//
// 2026-05-26 #64 — extracted from catalog_loader to be reachable from
// the per-field merge path.
const (
	HardcodedDefaultTimeoutMs = 60000
	HardcodedStreamTimeoutMs  = 1800000
	// HardcodedMaxClientTimeoutMs 承担**两个**角色：
	//  1. 缺配置时的兜底值；
	//  2. **不可被远程突破的非流式安全上限** —— 见下方 clamped_to_safety_cap。
	// 有意收紧到 240000（ingress 为 300s）。
	// ⚠️ 与 ingress 现网默认 600000 不同：600000 会让 nginx 先断，
	// 本值确保「网关先于 ingress 结束、终态事件能发出」。
	// 流式总寿命走 StreamTimeout（1800s），不受此上限截断。
	HardcodedMaxClientTimeoutMs            = 240000
	HardcodedFirstTokenTimeoutMs           = 60000
	HardcodedStreamIdleTimeoutMs           = 300000
	HardcodedStreamUsageDrainMs            = 5000
	HardcodedStreamUsageDrainMaxConcurrent = 64
	HardcodedMaxBodySize                   = 10 * 1024 * 1024
	HardcodedSSEKeepaliveMs                = 15000
	HardcodedMaxFallbackDepth              = 2
)

// FieldResolution records how one PlatformConfig field was resolved.
// Source = "redis" (Redis carried a usable value),
//
//	"default" (yaml-sourced default applied),
//	"hardcoded" (neither Redis nor yaml; in-code fallback).
//
// Reason narrows the "why":
//   - "redis_wins"           — Redis value was present & reasonable
//   - "absent_in_redis"      — Redis JSON did not carry this key
//   - "redis_zero_invalid"   — Redis carried zero for a non-semantic-zero field
//   - "redis_negative"       — Redis carried a negative value
//   - "redis_empty_string"   — Redis carried "" for a string field
//   - "clamped_to_safety_cap" — remote value exceeded an in-code safety ceiling
//     and was clamped down to it (see MaxClientTimeout)
//
// The diagnostic log surfaces these so operators can answer "why is
// my Redis-pushed value not effective" without re-reading raw bytes.
type FieldResolution struct {
	Field        string
	Source       string
	Reason       string
	RedisValue   any
	DefaultValue any
	FinalValue   any
}

// ResolvePlatformWithDefaults merges Redis-loaded PlatformConfig with
// yaml-sourced defaults on a per-field basis. See type doc on
// FieldResolution and #64 in the issue tracker for rationale.
//
//   - redis: PlatformConfig as parsed from gw:platform:config GET.
//     Nil treated as "all-zero / all-absent".
//   - redisRawJSON: original bytes from Redis. Required to distinguish
//     "field absent" (use default) from "field present with zero"
//     (preserve zero where the field's 0 carries semantic meaning).
//     Empty/nil treated as "everything absent".
//   - defaults: yaml-sourced fallback. Nil ⇒ hardcoded fallback used.
//
// Returns (resolved config never nil, per-field resolution log).
func ResolvePlatformWithDefaults(redis *PlatformConfig, redisRawJSON []byte, defaults *PlatformConfig) (*PlatformConfig, []FieldResolution) {
	present := parseKeyPresence(redisRawJSON)
	if redis == nil {
		redis = &PlatformConfig{}
	}

	out := &PlatformConfig{
		// SchemaVersion / Revision: Redis is authoritative, never merged.
		SchemaVersion: redis.SchemaVersion,
		Revision:      redis.Revision,
		// ProviderBudgetPolicies: array, Redis-only (no defaults supplied
		// for this field anywhere). Passthrough.
		ProviderBudgetPolicies: redis.ProviderBudgetPolicies,
		// IngressProductAssertions (G7 Phase B): array, Redis-only,
		// publisher-owned — same passthrough policy. No yaml default lane:
		// absent in Redis ⇒ nil ⇒ every gate unasserted (fail-open).
		IngressProductAssertions: redis.IngressProductAssertions,
	}
	var resolutions []FieldResolution

	// Scalar int fields with "positive-required" semantics: 0 / negative
	// are unreasonable and should fall through to defaults.
	out.DefaultTimeout, resolutions = mergePositiveInt("DefaultTimeout", redis.DefaultTimeout, defaultsOr(defaults, func(p *PlatformConfig) int { return p.DefaultTimeout }), HardcodedDefaultTimeoutMs, present["default_timeout_ms"], resolutions)
	out.StreamTimeout, resolutions = mergePositiveInt("StreamTimeout", redis.StreamTimeout, defaultsOr(defaults, func(p *PlatformConfig) int { return p.StreamTimeout }), HardcodedStreamTimeoutMs, present["stream_timeout_ms"], resolutions)
	// 旧配置兼容（冻结口径）：缺 max_client_timeout_ms 时**不得沿用 ingress 的隐式 600000**，
	// 而是回落到内置的 240000 —— 沿用 600000 等于让旧配置继续绕过约束。
	out.MaxClientTimeout, resolutions = mergePositiveInt("MaxClientTimeout", redis.MaxClientTimeout, defaultsOr(defaults, func(p *PlatformConfig) int { return p.MaxClientTimeout }), HardcodedMaxClientTimeoutMs, present["max_client_timeout_ms"], resolutions)
	// **只允许向下收紧**：远程配置可以把非流式上限调得更严，但不得突破内置上限。
	// 流式总寿命走 StreamTimeout，不受此上限截断。
	if out.MaxClientTimeout > HardcodedMaxClientTimeoutMs {
		resolutions = append(resolutions, FieldResolution{
			Field: "MaxClientTimeout", Source: "hardcoded", Reason: "clamped_to_safety_cap",
			RedisValue: out.MaxClientTimeout, DefaultValue: HardcodedMaxClientTimeoutMs,
			FinalValue: HardcodedMaxClientTimeoutMs,
		})
		out.MaxClientTimeout = HardcodedMaxClientTimeoutMs
	}
	out.FirstTokenTimeout, resolutions = mergePositiveInt("FirstTokenTimeout", redis.FirstTokenTimeout, defaultsOr(defaults, func(p *PlatformConfig) int { return p.FirstTokenTimeout }), HardcodedFirstTokenTimeoutMs, present["first_token_timeout_ms"], resolutions)
	// Idle / drain knobs: positive = ms (or concurrency); negative = explicit
	// disable (H3). Zero/absent falls through to yaml defaults / hardcoded.
	out.StreamIdleTimeoutMs, resolutions = mergeDisableableInt("StreamIdleTimeoutMs", redis.StreamIdleTimeoutMs, defaultsOr(defaults, func(p *PlatformConfig) int { return p.StreamIdleTimeoutMs }), HardcodedStreamIdleTimeoutMs, present["stream_idle_timeout_ms"], resolutions)
	out.StreamUsageDrainMs, resolutions = mergeDisableableInt("StreamUsageDrainMs", redis.StreamUsageDrainMs, defaultsOr(defaults, func(p *PlatformConfig) int { return p.StreamUsageDrainMs }), HardcodedStreamUsageDrainMs, present["stream_usage_drain_ms"], resolutions)
	out.StreamUsageDrainMaxConcurrent, resolutions = mergeDisableableInt("StreamUsageDrainMaxConcurrent", redis.StreamUsageDrainMaxConcurrent, defaultsOr(defaults, func(p *PlatformConfig) int { return p.StreamUsageDrainMaxConcurrent }), HardcodedStreamUsageDrainMaxConcurrent, present["stream_usage_drain_max_concurrent"], resolutions)
	out.MaxBodySize, resolutions = mergePositiveInt("MaxBodySize", redis.MaxBodySize, defaultsOr(defaults, func(p *PlatformConfig) int { return p.MaxBodySize }), HardcodedMaxBodySize, present["max_body_size"], resolutions)
	out.SSEKeepaliveIntervalMs, resolutions = mergePositiveInt("SSEKeepaliveIntervalMs", redis.SSEKeepaliveIntervalMs, defaultsOr(defaults, func(p *PlatformConfig) int { return p.SSEKeepaliveIntervalMs }), HardcodedSSEKeepaliveMs, present["sse_keepalive_interval_ms"], resolutions)

	// Scalar int fields with "0 carries semantic meaning when explicitly
	// set" — preserve Redis explicit 0 (treats negative as still
	// unreasonable, but key-present 0 wins over default).
	out.AttemptTimeoutMs, resolutions = mergeSemanticZeroInt("AttemptTimeoutMs", redis.AttemptTimeoutMs, defaultsOr(defaults, func(p *PlatformConfig) int { return p.AttemptTimeoutMs }), 0, present["attempt_timeout_ms"], resolutions)
	out.MaxFallbackDepth, resolutions = mergeSemanticZeroInt("MaxFallbackDepth", redis.MaxFallbackDepth, defaultsOr(defaults, func(p *PlatformConfig) int { return p.MaxFallbackDepth }), HardcodedMaxFallbackDepth, present["max_fallback_depth"], resolutions)
	out.PlatformRPM, resolutions = mergeSemanticZeroInt("PlatformRPM", redis.PlatformRPM, defaultsOr(defaults, func(p *PlatformConfig) int { return p.PlatformRPM }), 0, present["platform_rpm"], resolutions)
	out.PlatformCC, resolutions = mergeSemanticZeroInt("PlatformCC", redis.PlatformCC, defaultsOr(defaults, func(p *PlatformConfig) int { return p.PlatformCC }), 0, present["platform_cc"], resolutions)

	// String field: empty Redis (whether absent or explicit "") → default.
	out.DefaultProviderStrategy, resolutions = mergeNonEmptyString("DefaultProviderStrategy", redis.DefaultProviderStrategy, defaultsOrStr(defaults, func(p *PlatformConfig) string { return p.DefaultProviderStrategy }), "", present["default_provider_strategy"], resolutions)

	// Sub-structs: pattern is "if Redis didn't supply the key OR Redis
	// sub-struct is zero, use defaults; else Redis wins as a whole and
	// the downstream PlatformApplier handles per-field zero semantics".
	// This mirrors AuthRuntimeConfig.IsZero / AuthHealthConfig.IsZero
	// already-established convention.
	out.Auth, resolutions = mergeAuthRuntime(redis.Auth, defaults, present["auth"], resolutions)
	out.AuthHealth, resolutions = mergeAuthHealth(redis.AuthHealth, defaults, present["auth_health"], resolutions)
	out.RetryBudget, resolutions = mergeRetryBudget(redis.RetryBudget, defaults, present["retry_budget"], resolutions)
	out.DefaultRoutePolicy, resolutions = mergeRoutePolicy(redis.DefaultRoutePolicy, defaults, present["default_route_policy"], resolutions)
	out.Operational, resolutions = mergeOperational(redis.Operational, defaults, present["operational"], resolutions)
	out.DisclosurePolicy, resolutions = mergeDisclosurePolicy(redis.DisclosurePolicy, defaults, present["disclosure_policy"], resolutions)

	// LengthRouting / ResponsesAffinityEnabled: defaults-aware
	// passthrough. LengthRouting has its own LengthThresholds zero-value
	// resolution downstream; ResponsesAffinityEnabled nil ⇒ default
	// is handled by the consuming planner code today, but mirroring
	// the nil → default(true) decision here makes the resolved snapshot
	// match runtime behavior in admindebug.
	out.LengthRouting = redis.LengthRouting // passthrough
	if redis.ResponsesAffinityEnabled != nil {
		v := *redis.ResponsesAffinityEnabled
		out.ResponsesAffinityEnabled = &v
		resolutions = append(resolutions, FieldResolution{
			Field: "ResponsesAffinityEnabled", Source: "redis", Reason: "redis_wins",
			RedisValue: v, FinalValue: v,
		})
	} else if defaults != nil && defaults.ResponsesAffinityEnabled != nil {
		v := *defaults.ResponsesAffinityEnabled
		out.ResponsesAffinityEnabled = &v
		resolutions = append(resolutions, FieldResolution{
			Field: "ResponsesAffinityEnabled", Source: "default", Reason: "absent_in_redis",
			DefaultValue: v, FinalValue: v,
		})
	} else {
		t := true
		out.ResponsesAffinityEnabled = &t
		resolutions = append(resolutions, FieldResolution{
			Field: "ResponsesAffinityEnabled", Source: "hardcoded", Reason: "absent_in_redis",
			FinalValue: true,
		})
	}

	return out, resolutions
}

// parseKeyPresence reports which top-level JSON keys are present in
// the Redis bytes. Distinguishes "field absent" from "field zero"
// in the parsed struct — Go's encoding/json can't on its own.
func parseKeyPresence(raw []byte) map[string]bool {
	out := map[string]bool{}
	if len(raw) == 0 {
		return out
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return out
	}
	for k := range m {
		out[k] = true
	}
	return out
}

func defaultsOr(defaults *PlatformConfig, pick func(*PlatformConfig) int) int {
	if defaults == nil {
		return 0
	}
	return pick(defaults)
}

func defaultsOrStr(defaults *PlatformConfig, pick func(*PlatformConfig) string) string {
	if defaults == nil {
		return ""
	}
	return pick(defaults)
}

// mergeDisableableInt: positive Redis/default wins; negative (when Redis key
// present, or yaml default) means explicit disable and is preserved for
// normalizeTransportOptions to map to 0. Zero/absent falls through like
// mergePositiveInt.
func mergeDisableableInt(name string, redisVal, defaultVal, hardcoded int, present bool, log []FieldResolution) (int, []FieldResolution) {
	if present && redisVal < 0 {
		log = append(log, FieldResolution{
			Field: name, Source: "redis", Reason: "redis_negative_disables",
			RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: redisVal,
		})
		return redisVal, log
	}
	if redisVal > 0 {
		log = append(log, FieldResolution{
			Field: name, Source: "redis", Reason: "redis_wins",
			RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: redisVal,
		})
		return redisVal, log
	}
	reason := "absent_in_redis"
	if present {
		reason = "redis_zero_invalid"
	}
	if defaultVal < 0 {
		log = append(log, FieldResolution{
			Field: name, Source: "default", Reason: reason + "_default_disables",
			RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: defaultVal,
		})
		return defaultVal, log
	}
	if defaultVal > 0 {
		log = append(log, FieldResolution{
			Field: name, Source: "default", Reason: reason,
			RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: defaultVal,
		})
		return defaultVal, log
	}
	log = append(log, FieldResolution{
		Field: name, Source: "hardcoded", Reason: reason,
		RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: hardcoded,
	})
	return hardcoded, log
}

// mergePositiveInt: for fields where "positive value required" — Redis
// value used only when >0; <=0 falls to default; defaults <=0 falls
// to hardcoded. Reason field traces the path.
func mergePositiveInt(name string, redisVal, defaultVal, hardcoded int, present bool, log []FieldResolution) (int, []FieldResolution) {
	if redisVal > 0 {
		log = append(log, FieldResolution{
			Field: name, Source: "redis", Reason: "redis_wins",
			RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: redisVal,
		})
		return redisVal, log
	}
	reason := "absent_in_redis"
	if present {
		if redisVal < 0 {
			reason = "redis_negative"
		} else {
			reason = "redis_zero_invalid"
		}
	}
	if defaultVal > 0 {
		log = append(log, FieldResolution{
			Field: name, Source: "default", Reason: reason,
			RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: defaultVal,
		})
		return defaultVal, log
	}
	log = append(log, FieldResolution{
		Field: name, Source: "hardcoded", Reason: reason,
		RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: hardcoded,
	})
	return hardcoded, log
}

// mergeSemanticZeroInt: for fields where Redis-explicit 0 carries
// meaning — preserve Redis 0 when the key is PRESENT in Redis JSON,
// fall back to default when ABSENT (or when Redis is negative, which
// is universally unreasonable).
func mergeSemanticZeroInt(name string, redisVal, defaultVal, hardcoded int, present bool, log []FieldResolution) (int, []FieldResolution) {
	if redisVal < 0 {
		// Negative → defaults regardless of key presence.
		if defaultVal != 0 || hardcoded == 0 {
			// defaultVal of 0 is fine here when 0 IS the semantic answer
			// (e.g. AttemptTimeoutMs yaml default = 0 "no limit").
			log = append(log, FieldResolution{
				Field: name, Source: "default", Reason: "redis_negative",
				RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: defaultVal,
			})
			return defaultVal, log
		}
		log = append(log, FieldResolution{
			Field: name, Source: "hardcoded", Reason: "redis_negative",
			RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: hardcoded,
		})
		return hardcoded, log
	}
	if present {
		// Key present in Redis (even with 0) → Redis wins, including the
		// semantic-0 choice.
		log = append(log, FieldResolution{
			Field: name, Source: "redis", Reason: "redis_wins",
			RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: redisVal,
		})
		return redisVal, log
	}
	// Absent → fall to defaults / hardcoded.
	if defaultVal != 0 {
		log = append(log, FieldResolution{
			Field: name, Source: "default", Reason: "absent_in_redis",
			RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: defaultVal,
		})
		return defaultVal, log
	}
	// defaults is 0 too — only "hardcoded" if hardcoded itself differs.
	if hardcoded != 0 {
		log = append(log, FieldResolution{
			Field: name, Source: "hardcoded", Reason: "absent_in_redis",
			RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: hardcoded,
		})
		return hardcoded, log
	}
	// All zero — that's the answer, record as redis-absent / default.
	log = append(log, FieldResolution{
		Field: name, Source: "default", Reason: "absent_in_redis",
		RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: 0,
	})
	return 0, log
}

// mergeNonEmptyString: any empty Redis value (absent or "") falls to
// default; empty default falls to hardcoded.
func mergeNonEmptyString(name, redisVal, defaultVal, hardcoded string, present bool, log []FieldResolution) (string, []FieldResolution) {
	if redisVal != "" {
		log = append(log, FieldResolution{
			Field: name, Source: "redis", Reason: "redis_wins",
			RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: redisVal,
		})
		return redisVal, log
	}
	reason := "absent_in_redis"
	if present {
		reason = "redis_empty_string"
	}
	if defaultVal != "" {
		log = append(log, FieldResolution{
			Field: name, Source: "default", Reason: reason,
			RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: defaultVal,
		})
		return defaultVal, log
	}
	log = append(log, FieldResolution{
		Field: name, Source: "hardcoded", Reason: reason,
		RedisValue: redisVal, DefaultValue: defaultVal, FinalValue: hardcoded,
	})
	return hardcoded, log
}

func mergeAuthRuntime(redisVal AuthRuntimeConfig, defaults *PlatformConfig, present bool, log []FieldResolution) (AuthRuntimeConfig, []FieldResolution) {
	if !redisVal.IsZero() || present {
		log = append(log, FieldResolution{
			Field: "Auth", Source: "redis", Reason: "redis_wins",
			RedisValue: redisVal, FinalValue: redisVal,
		})
		return redisVal, log
	}
	var d AuthRuntimeConfig
	if defaults != nil {
		d = defaults.Auth
	}
	log = append(log, FieldResolution{
		Field: "Auth", Source: "default", Reason: "absent_in_redis",
		RedisValue: redisVal, DefaultValue: d, FinalValue: d,
	})
	return d, log
}

func mergeAuthHealth(redisVal AuthHealthConfig, defaults *PlatformConfig, present bool, log []FieldResolution) (AuthHealthConfig, []FieldResolution) {
	if !redisVal.IsZero() || present {
		log = append(log, FieldResolution{
			Field: "AuthHealth", Source: "redis", Reason: "redis_wins",
			RedisValue: redisVal, FinalValue: redisVal,
		})
		return redisVal, log
	}
	var d AuthHealthConfig
	if defaults != nil {
		d = defaults.AuthHealth
	}
	log = append(log, FieldResolution{
		Field: "AuthHealth", Source: "default", Reason: "absent_in_redis",
		RedisValue: redisVal, DefaultValue: d, FinalValue: d,
	})
	return d, log
}

func mergeRetryBudget(redisVal RetryBudgetConfig, defaults *PlatformConfig, present bool, log []FieldResolution) (RetryBudgetConfig, []FieldResolution) {
	zero := RetryBudgetConfig{}
	if redisVal != zero || present {
		log = append(log, FieldResolution{
			Field: "RetryBudget", Source: "redis", Reason: "redis_wins",
			RedisValue: redisVal, FinalValue: redisVal,
		})
		return redisVal, log
	}
	var d RetryBudgetConfig
	if defaults != nil {
		d = defaults.RetryBudget
	}
	log = append(log, FieldResolution{
		Field: "RetryBudget", Source: "default", Reason: "absent_in_redis",
		RedisValue: redisVal, DefaultValue: d, FinalValue: d,
	})
	return d, log
}

func mergeRoutePolicy(redisVal RoutePolicyConfig, defaults *PlatformConfig, present bool, log []FieldResolution) (RoutePolicyConfig, []FieldResolution) {
	if isRoutePolicyConfigSet(redisVal) || present {
		log = append(log, FieldResolution{
			Field: "DefaultRoutePolicy", Source: "redis", Reason: "redis_wins",
			RedisValue: redisVal, FinalValue: redisVal,
		})
		return redisVal, log
	}
	var d RoutePolicyConfig
	if defaults != nil {
		d = defaults.DefaultRoutePolicy
	}
	log = append(log, FieldResolution{
		Field: "DefaultRoutePolicy", Source: "default", Reason: "absent_in_redis",
		RedisValue: redisVal, DefaultValue: d, FinalValue: d,
	})
	return d, log
}

func isRoutePolicyConfigSet(c RoutePolicyConfig) bool {
	return len(c.PreferredProviders) > 0 || c.AllowFallback != nil ||
		len(c.RequiredCapabilities) > 0 || len(c.RequiredParams) > 0 ||
		len(c.ComplianceTags) > 0 ||
		c.Compliance.Region != "" || c.Compliance.ZeroDataRetention != nil || c.Compliance.NoTraining != nil
}

func mergeOperational(redisVal OperationalAttrs, defaults *PlatformConfig, present bool, log []FieldResolution) (OperationalAttrs, []FieldResolution) {
	zero := OperationalAttrs{}
	if redisVal != zero || present {
		log = append(log, FieldResolution{
			Field: "Operational", Source: "redis", Reason: "redis_wins",
			RedisValue: redisVal, FinalValue: redisVal,
		})
		return redisVal, log
	}
	var d OperationalAttrs
	if defaults != nil {
		d = defaults.Operational
	}
	log = append(log, FieldResolution{
		Field: "Operational", Source: "default", Reason: "absent_in_redis",
		RedisValue: redisVal, DefaultValue: d, FinalValue: d,
	})
	return d, log
}

func mergeDisclosurePolicy(redisVal DisclosurePolicy, defaults *PlatformConfig, present bool, log []FieldResolution) (DisclosurePolicy, []FieldResolution) {
	if redisVal.Mode != "" || redisVal.Overrides != nil || present {
		log = append(log, FieldResolution{
			Field: "DisclosurePolicy", Source: "redis", Reason: "redis_wins",
			RedisValue: redisVal, FinalValue: redisVal,
		})
		return redisVal, log
	}
	var d DisclosurePolicy
	if defaults != nil {
		d = defaults.DisclosurePolicy
	}
	log = append(log, FieldResolution{
		Field: "DisclosurePolicy", Source: "default", Reason: "absent_in_redis",
		RedisValue: redisVal, DefaultValue: d, FinalValue: d,
	})
	return d, log
}

// LogPlatformResolutions emits an INFO log per defaulted/hardcoded
// field so operators can answer "why did this field show up as X" by
// reading boot logs. Source=redis lines are skipped to keep startup
// quiet on the happy path. Production callers use this; tests can
// inject a custom *slog.Logger via LogPlatformResolutionsTo.
func LogPlatformResolutions(resolutions []FieldResolution) {
	LogPlatformResolutionsTo(slog.Default(), resolutions)
}

// LogPlatformResolutionsTo writes one line per non-Redis-sourced field
// to the supplied logger. Lets tests capture and assert log content
// without piping through the package default sink.
func LogPlatformResolutionsTo(logger *slog.Logger, resolutions []FieldResolution) {
	if logger == nil {
		return
	}
	for _, r := range resolutions {
		if r.Source == "redis" {
			continue
		}
		logger.Info("platform_config field defaulted",
			"field", r.Field,
			"source", r.Source,
			"reason", r.Reason,
			"redis_value", r.RedisValue,
			"default_value", r.DefaultValue,
			"final_value", r.FinalValue,
		)
	}
}
