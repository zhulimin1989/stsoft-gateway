package main

import (
	"log/slog"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/runtime"
)

type plannerPlatformApplier interface {
	SetPolicyResolver(routing.RoutePolicyResolver)
	SetMaxFallbackDepth(int)
	SetCrossProviderFallbackAllowed(bool)
	SetSessionAffinityEnabled(bool)
}

type dispatcherPlatformApplier interface {
	SetProviderCCLimits(map[string]int)
	SetAttemptTimeoutMs(int64)
	SetDisclosurePolicy(configsync.DisclosurePolicy)
	SetRetryBudget(maxKeysPerProvider, maxProviders int, totalWallTimeMs int64)
}

type providerGatePlatformApplier interface {
	SetLimits([]model.EffectivePolicy)
}

type transportTimeoutUpdater interface {
	UpdateTimeouts(timeoutMs, streamTimeoutMs, firstTokenTimeoutMs int)
	UpdateStreamUsageControls(idleMs, drainMs, drainMaxConcurrent int)
}

type platformLimiterApplier interface {
	SetLimits(rpmLimit, ccLimit int)
}

type ingressTimeoutApplier interface {
	SetDefaultTimeoutMs(int)
	SetStreamTimeoutMs(int)
	SetMaxClientTimeoutMs(int)
	SetMaxBodySize(int)
}

// ingressAssertionApplier carries the G7 gate→product assertion snapshot
// (ADR-0010 first layer) into the ingress server. Whole-snapshot replace:
// each platform apply pushes the complete compiled index; nil clears it.
// Split from ingressTimeoutApplier so existing timeout fakes don't have
// to grow an unrelated method.
type ingressAssertionApplier interface {
	SetIngressAssertions(map[string]model.GateAssertion)
}

// preAuthIPApplier carries the runtime-mutable per-IP cap used by the
// pre-key-validation rate limiter. Window-size lives on the underlying
// rate limiter (see preAuthIPWindowApplier).
type preAuthIPApplier interface {
	SetLimit(limit int)
}

// preAuthIPWindowApplier owns the token-bucket window. Split from the
// IP-limit applier because the window field is on a different type
// (engine.LocalTokenBucketLimiter); making them separate keeps both
// concrete types from depending on each other.
type preAuthIPWindowApplier interface {
	SetWindowMs(windowMs int64)
}

// abuseDetectorApplier carries the auto-ban tuning knobs. Threshold /
// window / ban-TTL travel together so an inconsistent partial update
// can't land — SetThresholds replaces all three atomically.
type abuseDetectorApplier interface {
	SetThresholds(threshold, windowSec, banTTLSec int64)
}

// idempotencyTTLApplier holds the idempotent-response cache retention.
type idempotencyTTLApplier interface {
	SetTTL(ttlSec int)
	SetScopeAttr(attr string)
}

type kafkaEmitterPartitionApplier interface {
	SetPartitionAttr(attr string)
}

// PlatformApplier applies hot-reloaded platform config to runtime components.
// It isolates config fanout from the subscriber loop so the behavior can be
// tested without spinning up runtime workers.
type PlatformApplier struct {
	planner         plannerPlatformApplier
	providerGate    providerGatePlatformApplier
	dispatcher      dispatcherPlatformApplier
	transport       transportTimeoutUpdater
	platformLimiter platformLimiterApplier
	ingressServer   ingressTimeoutApplier
	// ingressAssertions receives the compiled G7 gate→product assertion
	// index on every platform apply (nil-tolerant like the other fields).
	ingressAssertions ingressAssertionApplier
	// Auth defenses — runtime-mutable subset of infra.AuthConfig.
	// Sourced from PlatformConfig.Auth which control-server populates
	// via platform_update Pub/Sub. nil-tolerant: missing applier ⇒
	// that knob stays at its cold-start value.
	preAuthIPLimiter preAuthIPApplier
	preAuthIPWindow  preAuthIPWindowApplier
	abuseDetector    abuseDetectorApplier
	idempotency      idempotencyTTLApplier
	kafkaEmitter     kafkaEmitterPartitionApplier
	// authHealth hot-applies PR-22BA AuthHealthConfig from PlatformConfig.
	// nil-tolerant: applier without auth_health wired falls back to defaults.
	authHealth *runtime.AuthHealth
}

func (a PlatformApplier) Apply(platform *configsync.PlatformConfig) {
	if platform == nil {
		return
	}
	if a.planner != nil {
		a.planner.SetPolicyResolver(routing.NewDefaultRoutePolicyResolver(platform.DefaultProviderStrategy))
		a.planner.SetMaxFallbackDepth(platform.MaxFallbackDepth)
		resolved := platform.DisclosurePolicy.Resolve()
		a.planner.SetCrossProviderFallbackAllowed(resolved.ExposeProviderName)
		// T59: Responses-API session affinity is a default-on gate; only an
		// explicit false from the published config flips it off.
		a.planner.SetSessionAffinityEnabled(platform.ResponsesAffinityOn())
	}
	if a.providerGate != nil {
		budgetPolicies := platform.ProviderBudgetPolicies
		if err := model.ValidateEffectivePolicies(budgetPolicies); err != nil {
			slog.Error("invalid provider budget policies ignored", "error", err)
			budgetPolicies = nil
		}
		a.providerGate.SetLimits(budgetPolicies)
	}
	if a.dispatcher != nil {
		// PR-22AU+AW+AY: SetAccountCCLimits was removed alongside the rest
		// of the account dimension. Only provider-total concurrency remains
		// configurable from control-plane policies.
		a.dispatcher.SetProviderCCLimits(parseProviderCCPolicyLimits(platform.ProviderBudgetPolicies))
		a.dispatcher.SetAttemptTimeoutMs(int64(platform.AttemptTimeoutMs))
		a.dispatcher.SetDisclosurePolicy(platform.DisclosurePolicy)

		// B4 safety net: if control-server forgot to write retry_budget,
		// apply the fan-out defaults and derive a wall-time budget that leaves
		// room for two complete attempt windows. A fixed 5s budget combined
		// with a 60s first-token timeout silently prevented every fallback
		// after the first slow/failed attempt.
		// User-explicit zero on a single axis is preserved as "unlimited
		// for that axis" — see RetryBudgetConfig.ApplyDefaults.
		budget := platform.RetryBudget
		if budget.ApplyDefaults() {
			budget.TotalWallTimeMs = coherentDefaultRetryWallTimeMs(platform)
			slog.Info("retry_budget safety defaults applied (caller had none)",
				"max_keys_per_provider", budget.MaxKeysPerProvider,
				"max_providers", budget.MaxProviders,
				"total_wall_time_ms", budget.TotalWallTimeMs)
		} else if attemptWindow := retryAttemptWindowMs(platform); budget.TotalWallTimeMs > 0 &&
			attemptWindow > 0 && budget.TotalWallTimeMs < attemptWindow {
			slog.Warn("retry_budget total wall time is shorter than one attempt window; fallback may be starved",
				"total_wall_time_ms", budget.TotalWallTimeMs,
				"attempt_window_ms", attemptWindow,
				"attempt_timeout_ms", platform.AttemptTimeoutMs,
				"first_token_timeout_ms", platform.FirstTokenTimeout,
				"default_timeout_ms", platform.DefaultTimeout)
		}
		a.dispatcher.SetRetryBudget(
			budget.MaxKeysPerProvider,
			budget.MaxProviders,
			budget.TotalWallTimeMs,
		)
	}
	if a.transport != nil {
		a.transport.UpdateTimeouts(platform.DefaultTimeout, platform.StreamTimeout, platform.FirstTokenTimeout)
		a.transport.UpdateStreamUsageControls(
			platform.StreamIdleTimeoutMs,
			platform.StreamUsageDrainMs,
			platform.StreamUsageDrainMaxConcurrent,
		)
	}
	if a.platformLimiter != nil {
		a.platformLimiter.SetLimits(platform.PlatformRPM, platform.PlatformCC)
	}
	if a.ingressServer != nil {
		a.ingressServer.SetDefaultTimeoutMs(platform.DefaultTimeout)
		a.ingressServer.SetStreamTimeoutMs(platform.StreamTimeout)
		a.ingressServer.SetMaxClientTimeoutMs(platform.MaxClientTimeout)
		a.ingressServer.SetMaxBodySize(platform.MaxBodySize)
	}
	if a.ingressAssertions != nil {
		// G7 Phase B: compile ingress_product_assertions into the
		// gate→product index and swap it whole. Absent/empty field ⇒ nil ⇒
		// clears the index (forward compat: pre-G7 payloads keep every gate
		// unasserted; publisher rollback = drop the field). Bad entries are
		// dropped inside CompileIngressAssertions with WARN logs — assertion
		// parsing must never poison the rest of this platform apply.
		a.ingressAssertions.SetIngressAssertions(
			configsync.CompileIngressAssertions(platform.IngressProductAssertions))
	}

	// Apply runtime-tunable auth defenses. Missing PlatformConfig.Auth
	// (the IsZero case) means control-server hasn't published any
	// override yet — the cold-start yaml values stay in effect. When
	// fields ARE published we still pass through them as-is; each
	// component's SetXxx clamps non-positive values to safe in-code
	// defaults so partial payloads never silently disable the defense.
	if !platform.Auth.IsZero() {
		if a.preAuthIPLimiter != nil {
			a.preAuthIPLimiter.SetLimit(platform.Auth.PreAuthIPRPM)
		}
		if a.preAuthIPWindow != nil && platform.Auth.PreAuthIPWindowMs > 0 {
			a.preAuthIPWindow.SetWindowMs(int64(platform.Auth.PreAuthIPWindowMs))
		}
		if a.abuseDetector != nil {
			a.abuseDetector.SetThresholds(
				int64(platform.Auth.AbuseFailThreshold),
				int64(platform.Auth.AbuseWindowSec),
				int64(platform.Auth.AbuseBanTTLSec),
			)
		}
		if a.idempotency != nil && platform.Auth.IdempotencyTTLSec > 0 {
			a.idempotency.SetTTL(platform.Auth.IdempotencyTTLSec)
		}
	}

	// PR-22BA 2026-05-22: PoolKey auth-health knobs are hot-reloadable so
	// ops can tighten (or relax) the threshold / cooling window without a
	// gateway restart. IsZero ⇒ no published override ⇒ in-code defaults
	// continue. SetConfig itself preserves prior values when a field is
	// passed zero, so partial publishes don't silently lose ground.
	if a.authHealth != nil && !platform.AuthHealth.IsZero() {
		a.authHealth.SetConfig(runtime.AuthHealthConfig{
			FailureThreshold: platform.AuthHealth.FailureThreshold,
			FailureWindowSec: platform.AuthHealth.FailureWindowSec,
			CoolingSec:       platform.AuthHealth.CoolingSec,
		})
	}

	// Operational dimensions: which ScopeAttrs key the gateway uses for
	// idempotency isolation / Kafka partitioning / full-detail filtering.
	// Each setter falls back to "tenant_id" on empty so missing config is
	// equivalent to the historical default.
	if a.idempotency != nil {
		a.idempotency.SetScopeAttr(platform.Operational.IdempotencyAttr)
	}
	if a.kafkaEmitter != nil {
		a.kafkaEmitter.SetPartitionAttr(platform.Operational.KafkaPartitionAttr)
	}
}

func coherentDefaultRetryWallTimeMs(platform *configsync.PlatformConfig) int64 {
	window := retryAttemptWindowMs(platform)
	if window <= 0 {
		return configsync.DefaultRetryBudgetTotalWallTimeMs
	}
	const maxInt64 = int64(^uint64(0) >> 1)
	if window > maxInt64/2 {
		return maxInt64
	}
	wall := window * 2
	if wall < configsync.DefaultRetryBudgetTotalWallTimeMs {
		return configsync.DefaultRetryBudgetTotalWallTimeMs
	}
	return wall
}

func retryAttemptWindowMs(platform *configsync.PlatformConfig) int64 {
	if platform == nil {
		return 0
	}
	window := int64(platform.DefaultTimeout)
	for _, candidate := range []int64{
		int64(platform.FirstTokenTimeout),
		int64(platform.AttemptTimeoutMs),
	} {
		if candidate > window {
			window = candidate
		}
	}
	return window
}

var _ ingressTimeoutApplier = (*ingress.Server)(nil)
var _ ingressAssertionApplier = (*ingress.Server)(nil)
var _ providerGatePlatformApplier = (*providerctl.CombinedProviderGate)(nil)
var _ platformLimiterApplier = (*auth.PlatformLimiter)(nil)
var _ preAuthIPApplier = (*auth.PreAuthIPLimiter)(nil)
var _ preAuthIPWindowApplier = (*engine.LocalTokenBucketLimiter)(nil)
var _ abuseDetectorApplier = (*auth.AbuseDetector)(nil)
var _ idempotencyTTLApplier = (*auth.IdempotencyChecker)(nil)
var _ kafkaEmitterPartitionApplier = (*observe.KafkaEmitter)(nil)
