package dispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/runtime"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// Executor encapsulates the fallback loop: gate check → adapt → forward → health record → retry.
// Covers Layer ④ (supplier flow control) and Layer ⑤ (request adaptation & forwarding).
// Design ref: 网关功能.md 四 — 供应商级流控 + 五 — 请求适配与转发
type executorRuntime struct {
	providerCCLimits map[string]int
	// providerCCMinPerKey is the floor in the per-key fair-share formula
	// effective_per_key_cap = max(min_per_key, ceil(provider_total / N_active)).
	// PR-22AT: prevents one slow upstream key from monopolising the
	// provider's total concurrency budget. Sourced from yaml
	// provider_cc.min_per_key (default 1). Static deploy-time knob; not
	// hot-reloaded from control-plane policies. <= 0 normalizes to 1.
	providerCCMinPerKey int
	// rateLimitDefaultCooldown is the key cooling applied after an upstream
	// 429 that carried no Retry-After. Sourced from yaml
	// rate_limit_cooling.default_cooldown_ms; zero means the built-in 60s.
	rateLimitDefaultCooldown time.Duration
	attemptTimeoutMs         int64
	disclosure               configsync.ResolvedDisclosure
	rawBodyCapture           bool

	// Three-tier retry budget (spec 2026-05-12-provider-budget-prevention-design §6 / TODO T40).
	// Replaces the one-dimensional maxAttempts when any field is > 0.
	// All zero = legacy maxAttempts behavior (backward compat).
	maxKeysPerProvider int
	maxProviders       int
	totalWallTimeMs    int64
}

type Executor struct {
	gates           *providerctl.GateChain
	transport       upstream.Transport
	adapters        *upstream.AdapterRegistry
	formatters      *respkg.FormatterRegistry
	ccLimiter       engine.ConcurrencyLimiter     // for provider-level CC acquire/release
	coolingRecorder routing.KeyCoolingRecorder    // optional: record 429 cooling
	latencyRecorder routing.LatencyRecorder       // optional: feed LatencyModelSelector EWMA
	shadowRecorder  *routing.ShadowSampleRecorder // optional: feed ClusterShadow LocalStore (T31)
	scopedCB        *runtime.ScopedCB             // fine-grained per-scope circuit breaker; nil = no CB
	authHealth      AuthHealthRecorder            // PR-22BA optional: runtime PoolKey 401 degradation tracker; nil = no-op
	dedicatedCreds  *model.DedicatedCredentialCache
	metrics         observe.MetricsRecorder // optional; nil = no-op
	emitter         observe.EventEmitter

	maxAttempts   int
	minDeadlineMs int64

	// nowFn is the wall-clock source used by the total_wall_time retry
	// budget check. Defaults to time.Now; tests inject a deterministic
	// counter-driven function to avoid sleeps.
	nowFn func() time.Time

	rt atomic.Pointer[executorRuntime]
}

// SetDisclosure installs the resolved disclosure policy. Called from
// Dispatcher.SetDisclosurePolicy alongside Responder.SetDisclosure so
// both stream and non-stream paths use the same view.
func (e *Executor) SetDisclosure(d configsync.ResolvedDisclosure) {
	e.updateRuntime(func(rt *executorRuntime) {
		rt.disclosure = d
	})
}

// NewExecutor creates an Executor with flow control and transport dependencies.
func NewExecutor(
	gates *providerctl.GateChain,
	transport upstream.Transport,
	adapters *upstream.AdapterRegistry,
	formatters *respkg.FormatterRegistry,
	ccLimiter engine.ConcurrencyLimiter,
	providerCCLimits map[string]int,
) *Executor {
	e := &Executor{
		gates:         gates,
		transport:     transport,
		adapters:      adapters,
		formatters:    formatters,
		ccLimiter:     ccLimiter,
		maxAttempts:   3,
		minDeadlineMs: 5000,
		nowFn:         time.Now,
	}
	e.rt.Store(&executorRuntime{
		providerCCLimits: cloneIntMap(providerCCLimits),
		disclosure:       configsync.AnonymizedDisclosure,
	})
	return e
}

func (e *Executor) runtime() *executorRuntime {
	if e == nil {
		return &executorRuntime{disclosure: configsync.AnonymizedDisclosure}
	}
	if rt := e.rt.Load(); rt != nil {
		return rt
	}
	return &executorRuntime{disclosure: configsync.AnonymizedDisclosure}
}

func (e *Executor) updateRuntime(mutate func(*executorRuntime)) {
	if e == nil || mutate == nil {
		return
	}
	current := e.runtime()
	next := &executorRuntime{
		providerCCLimits:    cloneIntMap(current.providerCCLimits),
		providerCCMinPerKey: current.providerCCMinPerKey,
		attemptTimeoutMs:    current.attemptTimeoutMs,

		rateLimitDefaultCooldown: current.rateLimitDefaultCooldown,
		disclosure:               current.disclosure,
		rawBodyCapture:           current.rawBodyCapture,
		maxKeysPerProvider:       current.maxKeysPerProvider,
		maxProviders:             current.maxProviders,
		totalWallTimeMs:          current.totalWallTimeMs,
	}
	mutate(next)
	e.rt.Store(next)
}

// SetRetryBudget configures the three-tier retry budget. Any field <= 0
// disables that axis. When all three are <= 0, the executor falls back to
// the legacy maxAttempts cap (default 3). Hot-reloaded by PlatformApplier
// on platform config changes.
//
// Layer semantics (spec 2026-05-12-provider-budget-prevention-design §6):
//   - maxKeysPerProvider: how many plans within the same provider may
//     execute before subsequent same-provider plans are skipped. Stops
//     a single provider with many dead keys from burning the whole pool.
//   - maxProviders: how many distinct providers may be attempted before
//     the loop breaks entirely. Caps fan-out across upstream vendors.
//   - totalWallTimeMs: wall-clock cap on the retry pool. Stops slow
//     attempts from accumulating into long-tail latency.
func (e *Executor) SetRetryBudget(maxKeysPerProvider, maxProviders int, totalWallTimeMs int64) {
	e.updateRuntime(func(rt *executorRuntime) {
		rt.maxKeysPerProvider = maxKeysPerProvider
		rt.maxProviders = maxProviders
		rt.totalWallTimeMs = totalWallTimeMs
	})
}

// SetCoolingRecorder registers a recorder for 429 rate-limit events.
func (e *Executor) SetCoolingRecorder(r routing.KeyCoolingRecorder) {
	e.coolingRecorder = r
}

// SetLatencyRecorder registers a per-attempt latency recorder. Used by the
// latency-based ModelSelector to maintain a per-route EWMA.
func (e *Executor) SetLatencyRecorder(r routing.LatencyRecorder) {
	e.latencyRecorder = r
}

// SetShadowSampleRecorder registers the latency-shadow recorder that feeds
// the new bucket-histogram LocalStore. Coexists with the legacy EWMA
// recorder; T31 keeps both alive during observe mode, T31 cutover (enforce
// mode) switches the selector but keeps EWMA on standby for rollback.
func (e *Executor) SetShadowSampleRecorder(r *routing.ShadowSampleRecorder) {
	e.shadowRecorder = r
}

// SetScopedCB wires in a ScopedCB for fine-grained per-scope circuit breaking.
func (e *Executor) SetScopedCB(cb *runtime.ScopedCB) {
	e.scopedCB = cb
}

// AuthHealthRecorder is the minimum surface the executor needs to feed the
// runtime PoolKey health tracker (internal/runtime/auth_health). Concrete
// production binding is *runtime.AuthHealth. Interface keeps dispatch
// loosely coupled and lets tests substitute a stub. Nil = hook is no-op.
type AuthHealthRecorder interface {
	RecordFailure(ctx context.Context, poolKeyID, providerID, requestID string)
	RecordSuccess(ctx context.Context, poolKeyID string)
}

// SetAuthHealth wires in the auth-health tracker so each attempt result
// feeds into the per-PoolKey 401/403 counter. Distinct from ScopedCB
// (which tracks 5xx/429); AuthHealth specifically handles upstream-side
// auth invalidation that ScopedCB ignores by design — see
// internal/runtime/auth_health.go for the production case it covers
// (2026-05-22 sub2api token_invalidated).
func (e *Executor) SetAuthHealth(r AuthHealthRecorder) {
	e.authHealth = r
}

func (e *Executor) SetDedicatedCredentialCache(cache *model.DedicatedCredentialCache) {
	e.dedicatedCreds = cache
}

// SetMetrics wires a MetricsRecorder for per-attempt provider metrics.
func (e *Executor) SetMetrics(m observe.MetricsRecorder) {
	e.metrics = m
}

func (e *Executor) SetEmitter(emitter observe.EventEmitter) {
	e.emitter = emitter
}

func (e *Executor) SetRawBodyCapture(enabled bool) {
	e.updateRuntime(func(rt *executorRuntime) {
		rt.rawBodyCapture = enabled
	})
}

// SetAttemptTimeoutMs sets the per-attempt deadline in milliseconds.
// When > 0, each attempt in TryPlans gets its own context.WithTimeout independent
// of the total request deadline, preventing a slow first attempt from starving retries.
func (e *Executor) SetAttemptTimeoutMs(ms int64) {
	e.updateRuntime(func(rt *executorRuntime) {
		rt.attemptTimeoutMs = ms
	})
}

func (e *Executor) SetProviderCCLimits(limits map[string]int) {
	e.updateRuntime(func(rt *executorRuntime) {
		rt.providerCCLimits = cloneIntMap(limits)
	})
}

// SetProviderCCMinPerKey installs the per-key concurrency floor used in the
// fair-share formula effective_per_key_cap = max(min_per_key,
// ceil(provider_total / N_active)). PR-22AT: deploy-time yaml knob; pass <= 0
// to fall back to the in-code default of 1.
func (e *Executor) SetProviderCCMinPerKey(minPerKey int) {
	e.updateRuntime(func(rt *executorRuntime) {
		rt.providerCCMinPerKey = minPerKey
	})
}

// SetRateLimitDefaultCooldown sets the key cooling used after an upstream 429
// without Retry-After. Static yaml value; not hot-reloaded from control plane.
func (e *Executor) SetRateLimitDefaultCooldown(d time.Duration) {
	e.updateRuntime(func(rt *executorRuntime) {
		rt.rateLimitDefaultCooldown = d
	})
}

// TryPlans iterates through attempt plans with fallback.
// For each plan: gate check → forward (Do or Stream) → record health → decide retry.
// Returns the final UpstreamResult (success or last failure).
// For streaming, the response is written to w directly by transport.
func (e *Executor) TryPlans(ctx context.Context, plans []model.AttemptPlan, rc *model.RequestContext, w http.ResponseWriter) *model.UpstreamResult {
	rt := e.runtime()
	// TokenExtras/VendorExtras may already contain request-derived facts from
	// ingress (for example cache_write_ttl). Preserve that immutable baseline,
	// while ensuring response usage from one transport attempt can never bleed
	// into a fallback attempt.
	usageBaseline := captureAttemptUsageBaseline(rc)
	// PR-22AT: count distinct active KeyIDs per provider in this plan
	// list. Used as N_active in the fair-share formula. Planner already
	// filters out cooled / CB-open keys, so this reflects the candidates
	// available to THIS request — when fewer keys are healthy, each gets
	// a larger share of the provider's total slot pool.
	nActiveByProvider := countActiveKeysByProvider(plans)

	// PR-22Y: panic-recovery defer for the half-open probe lease.
	// Between TryAcquireProbes (success) and HandleResultWithContext we run
	// ~100 lines of code — transport.Do / Stream, body normalization,
	// metrics / latency / shadow recorders, and the dispatch decision
	// emit. A panic on any of those paths would leave the probe slot
	// pinned in the CB tracker until process restart; once the slot pool
	// is exhausted no half-open probe can run and the breaker can never
	// transition back to Closed. The active-lease tracker captures the
	// most recent lease so the recover() can release before re-panicking.
	//
	// Bug#2 (2026-05-22): the same defer must also release the per-attempt
	// provider CC slots acquired at the providerCCKey / providerKeyCCKey
	// sites below. Without this, a panic between acquire (line ~505/530)
	// and the legitimate release (line ~669-670) leaks the provider/-key
	// count_key counter — eventually the provider's total CC budget
	// saturates and every request fallback-skips. Mirrors the
	// activeLease pattern: stash after acquire, clear after legitimate
	// release, release in recover() if still set.
	var activeLease *runtime.ScopedProbeLease
	var activeLeasePlan model.AttemptPlan
	var activeProviderCCKey string
	var activeProviderKeyCCKey string
	var activeCCHolder string
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		if e.scopedCB != nil && activeLease != nil {
			activeLease.Release(e.scopedCB, activeLeasePlan)
		}
		// Bug#2: release any provider CC slots that were acquired but
		// not yet legitimately released. releaseAttemptConcurrency
		// already uses an independent background-derived ctx, so caller
		// ctx state is irrelevant here.
		if activeProviderKeyCCKey != "" {
			e.releaseAttemptConcurrency(context.Background(), activeProviderKeyCCKey, activeCCHolder)
		}
		if activeProviderCCKey != "" {
			e.releaseAttemptConcurrency(context.Background(), activeProviderCCKey, activeCCHolder)
		}
		panic(r)
	}()

	attempts := 0
	maxAttempts := e.maxAttempts
	if rc != nil && rc.RoutePolicy != nil && rc.RoutePolicy.MaxAttempts > 0 {
		maxAttempts = rc.RoutePolicy.MaxAttempts
	}
	// Three-tier retry budget (§13.11.5 / spec 2026-05-12-provider-budget-prevention-design §6).
	// All-zero budget falls back to legacy maxAttempts cap.
	budgetActive := rt.maxKeysPerProvider > 0 || rt.maxProviders > 0 || rt.totalWallTimeMs > 0
	attemptsPerProvider := map[string]int{}
	providersTried := map[string]bool{}
	now := e.nowFn
	if now == nil {
		now = time.Now
	}
	wallStart := now()
	var lastResult *model.UpstreamResult
	var lastNativeFailureClass model.ErrorClass
	// PR-22T.1: recovery matrix state — track the previous upstream
	// attempt's plan + classified ErrorClass so each iteration can ask
	// the matrix whether the planned transition (change_key /
	// change_account / change_provider / change_model) is allowed for
	// that class. Only updated after a REAL upstream attempt fails
	// retryably; skips (budget / cooling / gate / matrix) leave the
	// prev-pair untouched so a string of skips doesn't open up a
	// transition that the matrix would have rejected.
	var lastPlan *model.AttemptPlan
	var lastErrorClass model.ErrorClass
	// Keys that answered 429 earlier in THIS request. Retrying one of them
	// within the same request is pointless; keys cooled by other requests
	// are not skipped here — the planner deliberately fails open onto them
	// when no non-cooling candidate exists, and the upstream decides.
	rateLimitedThisRequest := map[string]struct{}{}

	for _, plan := range plans {
		// Legacy backward-compat cap. Active only when no three-tier
		// budget field is set; new deployments configure the budget and
		// this branch becomes a no-op.
		if !budgetActive && attempts >= maxAttempts {
			break
		}
		// Three-tier budget Layer 3: total wall time. Checked first
		// because it bounds the entire pool regardless of plan provider.
		if rt.totalWallTimeMs > 0 && now().Sub(wallStart).Milliseconds() >= rt.totalWallTimeMs {
			e.emitDecision(rc, "flow_control", "retry_budget", "reject", "total_wall_time_exhausted",
				model.EventPriorityCritical, map[string]any{
					"budget_type": "total_wall_time",
					"budget_ms":   rt.totalWallTimeMs,
				})
			break
		}
		// Layer 1: per-provider keys cap. Skip this plan and try the
		// next one (may be a different provider with budget remaining).
		if rt.maxKeysPerProvider > 0 && attemptsPerProvider[plan.ProviderID] >= rt.maxKeysPerProvider {
			// Without this decision step the post-hoc audit can't explain
			// why a particular (provider, key) combo was skipped: there's
			// no attempt row (the real upstream call never happened) and
			// no other reject record. EV-5.
			e.emitDecision(rc, "flow_control", "retry_budget", "reject", "max_keys_per_provider_exhausted",
				model.EventPriorityCritical, map[string]any{
					"budget_type":           "max_keys_per_provider",
					"max_keys_per_provider": rt.maxKeysPerProvider,
					"provider":              plan.ProviderID,
					"upstream_key_id":       plan.KeyID,
					"upstream_model":        plan.UpstreamModel,
					"attempts_for_provider": attemptsPerProvider[plan.ProviderID],
				})
			continue
		}
		// Layer 2: distinct providers cap. If adding this provider would
		// exceed, break — there's no point walking further providers.
		if rt.maxProviders > 0 && !providersTried[plan.ProviderID] && len(providersTried) >= rt.maxProviders {
			e.emitDecision(rc, "flow_control", "retry_budget", "reject", "max_providers_exhausted",
				model.EventPriorityCritical, map[string]any{
					"budget_type":   "max_providers",
					"max_providers": rt.maxProviders,
				})
			break
		}
		if rc.RemainingMs() < e.minDeadlineMs {
			slog.Warn("deadline exhausted",
				"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID, "remaining_ms", rc.RemainingMs())
			// Same audit-gap fix as the per-provider branch above: without
			// this step the timeline shows planning attempted but provides
			// no fingerprint for "why we stopped here". EV-5.
			e.emitDecision(rc, "flow_control", "deadline", "reject", "deadline_exhausted",
				model.EventPriorityCritical, map[string]any{
					"remaining_ms":    rc.RemainingMs(),
					"min_deadline_ms": e.minDeadlineMs,
					"provider":        plan.ProviderID,
					"upstream_key_id": plan.KeyID,
					"upstream_model":  plan.UpstreamModel,
					"attempts_so_far": attempts,
				})
			break
		}
		// PR-22T.1: recovery matrix gate. Until this PR, after a 5xx/429
		// the loop would walk to the next plan regardless of dimension —
		// e.g. trying a sibling key after the WHOLE PROVIDER 429'd.
		// Now: each step asks `MatrixPermits(prev_class, transition,
		// route_policy)`. Denials emit a decision step and skip without
		// the upstream call.
		if lastPlan != nil {
			dim := model.ClassifyTransition(lastPlan, plan)
			if !model.MatrixPermits(lastErrorClass, dim, rc.RoutePolicy) {
				rc.MatrixSkippedCount++
				e.emitDecision(rc, "dispatch", "recovery_matrix", "reject", "matrix_denies_dimension",
					model.EventPriorityCritical, map[string]any{
						"prev_error_class": string(lastErrorClass),
						"transition":       string(dim),
						"provider":         plan.ProviderID,
						"upstream_key_id":  plan.KeyID,
						"logical_model":    plan.LogicalModel,
						"decision_basis":   "fallback_matrix",
					})
				continue
			}
		}
		if _, throttled := rateLimitedThisRequest[plan.KeyID]; throttled && !isDedicatedPlan(plan) {
			rc.AppendFallbackReason("upstream_429")
			observe.LogStep(rc, "==>", "检查上游 key cooling", "reject", map[string]any{
				"provider":        plan.ProviderID,
				"upstream_key_id": plan.KeyID,
				"upstream_model":  plan.UpstreamModel,
			})
			e.emitDecision(rc, "routing", "cooling", "reject", "detail", model.EventPriorityCritical, map[string]any{
				"provider":        plan.ProviderID,
				"upstream_key_id": plan.KeyID,
				"upstream_model":  plan.UpstreamModel,
				"decision_basis":  "same_request_key_cooling",
			})
			continue
		}
		if trace, reason := protocolStrategyBridgeBlockAfterNativeFailure(plan, lastNativeFailureClass); reason != "" {
			rc.ProtocolStrategyTrace = trace
			e.emitDecision(rc, "routing", "protocol_strategy", "reject", reason, model.EventPriorityCritical, map[string]any{
				"provider":                           plan.ProviderID,
				"upstream_key_id":                    plan.KeyID,
				"upstream_model":                     plan.UpstreamModel,
				"native_failure_class":               string(lastNativeFailureClass),
				"reason_code":                        reason,
				"effective_protocol_strategy":        trace.EffectiveProtocolStrategy,
				"effective_protocol_strategy_source": trace.EffectiveProtocolStrategySource,
				"effective_max_allowed_loss":         trace.EffectiveMaxAllowedLoss,
				"bridge":                             trace.Bridge,
				"bridge_lossy_tier":                  trace.BridgeLossyTier,
				"degraded":                           trace.Degraded,
				"degradation_source":                 trace.DegradationSource,
				"allow_bridge_on_native_failure":     trace.AllowBridgeOnNativeFailure,
			})
			continue
		}

		// ④ Gate check (supplier budget, TPM reservation, etc.)
		budgetReservationStart := 0
		if rc != nil {
			budgetReservationStart = len(rc.BudgetReservations)
		}
		if e.gates != nil && !skipProviderGateChain(plan) {
			if err := e.gates.Check(ctx, plan, rc); err != nil {
				slog.Warn("gate rejected",
					"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
					"key_id", rc.KeyID, "provider", plan.ProviderID, "error", err)
				rc.AppendFallbackReason("gate_rejected")
				e.emitDecision(rc, "flow_control", "provider_gate_chain", "reject", "detail", model.EventPriorityCritical, map[string]any{
					"provider":        plan.ProviderID,
					"upstream_key_id": plan.KeyID,
					"upstream_model":  plan.UpstreamModel,
					"decision_basis":  "gate_rejected",
					"error_message":   err.Error(),
				})
				continue
			}
			e.emitDecision(rc, "flow_control", "provider_gate_chain", "pass", "summary", model.EventPriorityNormal, map[string]any{
				"provider":        plan.ProviderID,
				"upstream_key_id": plan.KeyID,
				"upstream_model":  plan.UpstreamModel,
			})
		} else if e.gates != nil && skipProviderGateChain(plan) {
			e.emitDecision(rc, "flow_control", "provider_gate_chain", "skip", "dedicated_upstream",
				model.EventPriorityNormal, map[string]any{
					"provider":                 plan.ProviderID,
					"upstream_key_id":          plan.KeyID,
					"credential_source":        plan.CredentialSource,
					"skip_quota":               plan.SkipQuota,
					"skip_provider_rate_limit": plan.SkipProviderRateLimit,
					"fallback_to_pool":         false,
				})
		}

		if isDedicatedPlan(plan) {
			resolvedPlan, decryptResult := e.resolveDedicatedCredential(ctx, plan, rc)
			if decryptResult != nil {
				return decryptResult
			}
			plan = resolvedPlan
		}
		plan.ProtocolStrategyTrace = protocolStrategyTraceForAttempt(plan, lastNativeFailureClass)

		// Populate upstream context on rc.
		// UpstreamURL/ExecutedBaseURL show the effective outbound root for
		// observability. Scope-keyed systems still use plan.BaseURL; binding
		// path prefixes remain in OutboundSpec.
		effectiveBaseURL := plan.EffectiveBaseURL()
		rc.UpstreamURL = effectiveBaseURL
		rc.ExecutedBaseURL = effectiveBaseURL
		rc.UpstreamAPIKey = plan.APIKey
		rc.UpstreamModel = plan.UpstreamModel
		rc.ProviderID = plan.ProviderID
		rc.UpstreamKeyID = plan.KeyID
		rc.UpstreamKeyAlias = plan.KeyAlias
		rc.ProviderAccountRef = plan.ProviderAccountRef
		rc.CredentialSource = plan.CredentialSource
		rc.DedicatedProviderID = plan.DedicatedProviderID
		rc.DedicatedUpstreamKeyID = plan.DedicatedUpstreamKeyID
		if isDedicatedPlan(plan) {
			rc.FallbackToPool = false
		}
		// Bundle/protocol metadata is selected from the planner-stamped
		// OutboundSpec. Missing specs fail closed in the registry instead of
		// falling back to provider_id.
		binding := upstream.ProviderBinding{ProviderID: plan.ProviderID}
		if e.adapters != nil {
			binding = e.adapters.ResolveBindingForPlan(plan)
		}
		rc.UpstreamProtocol = binding.UpstreamProtocol
		// Stash executed protocol facts for response formatting and events.
		rc.ExecutedApiType = plan.ResolvedApiType
		rc.ProtocolStrategyTrace = plan.ProtocolStrategyTrace
		if plan.OutboundSpec != nil {
			rc.ExecutedOutboundProtocol = plan.OutboundSpec.OutboundProtocol
			if rc.ExecutedApiType == "" {
				// Protocol-binding plans intentionally omit the legacy compat
				// api_type. Preserve the actually executed protocol for event
				// observability; runtime routing still uses OutboundSpec.
				rc.ExecutedApiType = plan.OutboundSpec.OutboundProtocol
			}
			rc.ExecutedBridge = plan.OutboundSpec.Bridge
			// G4 P1 (R9): stash the executed bundle + pre-normalization
			// vendor protocol for RequestEvent.Request.adapter_bundle /
			// legacy_protocol, refreshed per attempt like the fields above.
			rc.ExecutedAdapterBundle = plan.OutboundSpec.AdapterBundle
			rc.ExecutedLegacyProtocol = plan.OutboundSpec.LegacyProtocol
		} else {
			rc.ExecutedOutboundProtocol = ""
			rc.ExecutedBridge = ""
			rc.ExecutedAdapterBundle = ""
			rc.ExecutedLegacyProtocol = ""
		}
		// PR-RM-B: refresh ResponsesMode per attempt. plans[0] dispatch-time
		// init only reflects the first binding's mode; cross-provider /
		// cross-model fallback can land on a binding with a different api_type
		// (Native↔Compatible), so every consumer downstream (transport zero-copy
		// gate, sse_transform formatter, responder) must see the mode for THIS
		// attempt, not the original. Empty string (non-Responses contract)
		// stays empty regardless of plan.ResponsesMode.
		if rc.ResponseContract == model.ResponseContractResponses {
			rc.ResponsesMode = plan.ResponsesMode
			// #52 2026-05-26: per-attempt contract re-validation. The
			// entry-level enforceResponsesContract only checked plans[0];
			// when planner emits a [native, compatible] fallback list and
			// the native attempt fails, the compatible attempt would
			// previously run the stateful / builtin-tools request anyway
			// — bypassing the responses_native_required gate. Re-check
			// here so every attempt sees the same contract as the entry
			// would have applied. continue to next plan on rejection;
			// observability handled by enforceResponsesContract's own
			// decision step + AppendFallbackReason below.
			if err := enforceResponsesContract(rc, plan); err != nil {
				rc.AppendFallbackReason("responses_contract_rejected_per_attempt")
				attrs := map[string]any{
					"provider":          plan.ProviderID,
					"upstream_key_id":   plan.KeyID,
					"resolved_api_type": plan.ResolvedApiType,
					"error_code":        err.Code,
					"decision_basis":    "per_attempt_contract_rejected",
				}
				addResponsesPlanDecisionAttrs(attrs, plan)
				e.emitDecision(rc, "flow_control", "responses_contract", "reject", "detail",
					model.EventPriorityCritical, attrs)
				slog.Warn("per-attempt responses contract rejected; skipping plan",
					"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
					"key_id", rc.KeyID, "provider", plan.ProviderID,
					"resolved_api_type", plan.ResolvedApiType, "error_code", err.Code)
				continue
			}
		}
		observe.LogStep(rc, "<==", "解析 provider profile 与 adapter bundle", "pass", map[string]any{
			"provider":            plan.ProviderID,
			"provider_profile":    binding.ProfileFound,
			"adapter_bundle":      binding.BundleKey,
			"profile_protocol":    binding.ProfileProtocol,
			"upstream_protocol":   binding.UpstreamProtocol,
			"default_auth_type":   binding.DefaultAuthType,
			"default_api_version": binding.DefaultAPIVersion,
		})
		observe.LogStep(rc, "==>", "准备上游尝试", "start", map[string]any{
			"attempt":           attempts + 1,
			"provider":          plan.ProviderID,
			"upstream_key_id":   plan.KeyID,
			"upstream_model":    plan.UpstreamModel,
			"base_url":          effectiveBaseURL,
			"is_fallback":       plan.IsFallback,
			"adapter_bundle":    binding.BundleKey,
			"upstream_protocol": binding.UpstreamProtocol,
		})

		// PR-22T.2: Track attempt across two orthogonal dimensions —
		// degrade (logical-model fallback, FallbackChain/Count) and
		// reroute (same logical model, different provider/key,
		// RerouteChain/Count). On every transition INTO a fallback plan,
		// set FallbackReason to "primary_exhausted" — overriding any
		// per-attempt reason set by earlier failures (e.g. "upstream_5xx").
		// The semantic is "why did we end up on the fallback model?" not
		// "why did the last attempt fail?" — per-attempt reasons are
		// recorded in EventAttempts.
		rc.TrackAttempt(plan)
		if plan.IsFallback {
			rc.AppendFallbackReason("primary_exhausted")
		}

		// ④ Provider concurrency acquire (attempt-scoped)
		// PR-22AU+AW+AY: the per-account concurrency tier was retired
		// alongside the rest of the account dimension; only provider-total
		// and the PR-22AT per-key fair-share counters remain.
		providerCCKey := ""
		providerKeyCCKey := ""
		concurrencyHolder := fmt.Sprintf("%s:%d", rc.RequestID, attempts+1)
		if e.ccLimiter != nil && rt.providerCCLimits != nil {
			if limit, ok := rt.providerCCLimits[plan.ProviderID]; ok && limit > 0 {
				providerCCKey = engine.ProviderConcurrencyCountKey(plan.ProviderID)
				if count, err := e.acquireAttemptConcurrency(ctx, providerCCKey, concurrencyHolder, limit); err != nil {
					recordProviderGateComponent(rc, "provider_concurrency", "executor_provider_concurrency", "reject", nil)
					slog.Warn("provider concurrency exceeded in executor",
						"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
						"key_id", rc.KeyID, "provider", plan.ProviderID, "limit", limit, "current", count)
					rc.AppendFallbackReason("provider_concurrency")
					e.emitDecision(rc, "flow_control", "provider_concurrency", "reject", "detail", model.EventPriorityCritical, map[string]any{
						"provider":        plan.ProviderID,
						"upstream_key_id": plan.KeyID,
						"provider_cc_key": providerCCKey,
						"limit_value":     limit,
						"current_count":   count,
						"decision_basis":  "provider_concurrency_exceeded",
					})
					continue // skip to next plan
				}
				recordProviderGateComponent(rc, "provider_concurrency", "executor_provider_concurrency", "pass", nil)
				// Bug#2: stash for panic-recovery release. Cleared at the
				// legitimate release site (after transport returns).
				activeProviderCCKey = providerCCKey
				activeCCHolder = concurrencyHolder

				// PR-22AT: per-key fair-share cap layered on top of the
				// provider-total cap. Prevents a single slow/bad key from
				// monopolising the provider's slot pool. Skipped when
				// plan.KeyID is empty (no per-key counter to enforce).
				if plan.KeyID != "" {
					perKeyCap := providerctl.ComputeEffectivePerKeyCap(limit, nActiveByProvider[plan.ProviderID], rt.providerCCMinPerKey)
					if perKeyCap > 0 {
						providerKeyCCKey = engine.ProviderKeyConcurrencyCountKey(plan.ProviderID, plan.KeyID)
						if count, err := e.acquireAttemptConcurrency(ctx, providerKeyCCKey, concurrencyHolder, perKeyCap); err != nil {
							e.releaseAttemptConcurrency(ctx, providerCCKey, concurrencyHolder)
							activeProviderCCKey = "" // released; don't double-release in recover
							recordProviderGateComponent(rc, "provider_key_concurrency", "executor_provider_key_concurrency", "reject", nil)
							slog.Warn("provider per-key concurrency exceeded in executor",
								"request_id", rc.RequestID,
								"client_request_id", rc.ClientRequestID,
								"key_id", rc.KeyID,
								"provider", plan.ProviderID,
								"upstream_key_id", plan.KeyID,
								"per_key_cap", perKeyCap,
								"current", count,
								"provider_total", limit,
								"n_active", nActiveByProvider[plan.ProviderID],
							)
							rc.AppendFallbackReason("provider_key_concurrency")
							e.emitDecision(rc, "flow_control", "provider_key_concurrency", "reject", "detail", model.EventPriorityCritical, map[string]any{
								"provider":            plan.ProviderID,
								"upstream_key_id":     plan.KeyID,
								"provider_key_cc_key": providerKeyCCKey,
								"limit_value":         perKeyCap,
								"current_count":       count,
								"provider_total":      limit,
								"n_active":            nActiveByProvider[plan.ProviderID],
								"decision_basis":      "provider_key_concurrency_exceeded",
							})
							providerCCKey = "" // already released
							continue
						}
						recordProviderGateComponent(rc, "provider_key_concurrency", "executor_provider_key_concurrency", "pass", nil)
						// Bug#2: stash per-key slot for panic-recovery release.
						activeProviderKeyCCKey = providerKeyCCKey
					}
				}
			}
		}
		var probeLease *runtime.ScopedProbeLease
		if e.scopedCB != nil {
			var rejectedLayer string
			var ok bool
			probeLease, rejectedLayer, ok = e.scopedCB.TryAcquireProbesWithLayer(plan)
			if !ok {
				e.releaseAttemptConcurrency(ctx, providerKeyCCKey, concurrencyHolder)
				e.releaseAttemptConcurrency(ctx, providerCCKey, concurrencyHolder)
				// Bug#2: clear active-CC trackers — slots just released, must
				// not be double-released by the function-level recover().
				activeProviderCCKey = ""
				activeProviderKeyCCKey = ""
				// 2026-05-26: hot-path slog.Debug 关闭。
				// slog.Debug("half-open probe limit reached, skipping plan",
				// 	"provider", plan.ProviderID, "key", plan.KeyID,
				// 	"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID, "rejected_layer", rejectedLayer)
				rc.AppendFallbackReason("circuit_breaker_probe_limited")
				rc.CBSkippedCount++
				e.emitDecision(rc, "flow_control", "circuit_breaker_probe", "reject", "detail",
					model.EventPriorityCritical, map[string]any{
						"provider":        plan.ProviderID,
						"upstream_key_id": plan.KeyID,
						"rejected_layer":  rejectedLayer, // kr / pm / pe
						"decision_basis":  "probe_limit_reached",
					})
				continue
			}
			// PR-22Y: stash the lease so the function-level recover() can
			// release it if anything between here and HandleResult panics.
			activeLease = probeLease
			activeLeasePlan = plan
		}

		// Per-attempt context: non-streaming attempts get their own deadline,
		// independent of the total request deadline. Streaming attempts are
		// bounded inside transport.Stream by stream_timeout_ms and the TTFB
		// watchdog; wrapping them here would make attempt_timeout_ms the
		// effective parent deadline for the whole stream. A validated client
		// timeout override is also request-authoritative and bypasses this cap.
		// Created here (after all continue paths) to prevent context leaks on CC/probe rejection.
		attemptCtx := ctx
		var attemptCancel context.CancelFunc
		if !rc.Stream && rt.attemptTimeoutMs > 0 && !rc.ClientTimeoutOverride {
			attemptCtx, attemptCancel = context.WithTimeout(ctx, time.Duration(rt.attemptTimeoutMs)*time.Millisecond)
		}

		// ⑤ Forward
		// A response transform can fail after parsing a provider SSE usage frame
		// but before the first client write. That result is Streamed=false and is
		// legitimately eligible for fallback. Reset every response-usage field at
		// this real-attempt boundary; clearing only the independent evidence
		// snapshot would leave core/cache totals available to poison the retry.
		resetAttemptUsageState(rc, usageBaseline)
		// Response identity is attempt-scoped. The previous real attempt was
		// already copied into EventAttempts before the loop advanced; clear its
		// IDs and selected headers now so a fallback that omits one cannot
		// inherit stale provider identity in the final UsageEvent.
		rc.ResetUpstreamAttemptIdentity()
		var result *model.UpstreamResult
		if rc.Stream {
			streamWriter := e.wrapStreamWriter(w, rc, plan, rc.ResponseContract, rt.disclosure)
			result = e.transport.Stream(attemptCtx, plan, rc, streamWriter)
		} else {
			result = e.transport.Do(attemptCtx, plan, rc)
		}
		if attemptCancel != nil {
			attemptCancel()
		}
		attempts++
		attemptIndex := attempts
		attemptsPerProvider[plan.ProviderID]++
		providersTried[plan.ProviderID] = true

		// Guard against nil result from transport implementations.
		if result == nil {
			result = &model.UpstreamResult{
				StatusCode: 500,
				Error:      errors.New("transport returned nil result"),
			}
		}
		clientCancelled := model.IsClientCancellationResult(result)
		if clientCancelled {
			// 499 is the Gateway's downstream-facing synthetic status, not a
			// provider response. Keep upstream_status empty in terminal events.
			rc.UpstreamStatus = 0
		} else {
			rc.UpstreamStatus = result.StatusCode
		}
		if isDedicatedPlan(plan) && (result.StatusCode == http.StatusUnauthorized || result.StatusCode == http.StatusForbidden || result.StatusCode == http.StatusTooManyRequests) {
			result.NoRetry = true
		}
		// PR-22S.2: normalize the upstream body per bundle. transport
		// can't call response.Normalize directly (response → upstream
		// cycle exists); doing it here keeps the call adjacent to where
		// `result` is built and gives ClassifyError + scoped_cb the
		// structured class/scope they need.
		if result.Normalized == nil && len(result.Body) > 0 {
			var hdr http.Header
			if len(result.Headers) > 0 {
				hdr = http.Header{}
				for k, v := range result.Headers {
					hdr.Set(k, v)
				}
			}
			result.Normalized = respkg.NormalizeWithDisposition(binding.BundleKey, result.StatusCode, hdr, result.Body, rc)
		}

		// Record per-attempt provider metrics
		if e.metrics != nil && !clientCancelled {
			statusClass := "5xx"
			if result.StatusCode >= 200 && result.StatusCode < 300 {
				statusClass = "2xx"
			} else if result.StatusCode >= 400 && result.StatusCode < 500 {
				statusClass = "4xx"
			}
			e.metrics.RecordProviderRequest(plan.ProviderID, statusClass, result.Latency.Seconds())
		}
		// Feed per-route latency to the EWMA tracker behind LatencyModelSelector.
		// Both successful and failed attempts contribute — failures cost real
		// time and shouldn't be hidden from selection.
		if e.latencyRecorder != nil && result.Latency > 0 && !clientCancelled {
			e.latencyRecorder.Record(model.ModelRoute{
				ProviderID:   plan.ProviderID,
				BaseURL:      plan.BaseURL,
				UpstreamName: plan.UpstreamModel,
			}, result.Latency)
		}
		// Feed the latency shadow LocalStore (bucket histogram). The recorder
		// also notes (scope -> model_alias) for the flusher's Redis key
		// partitioning. Selector switches to this data when shadow mode
		// reaches enforce; until then it's observe-only.
		if e.shadowRecorder != nil && !clientCancelled {
			e.shadowRecorder.RecordAttempt(plan, result, plan.LogicalModel, routing.SampleSignals{
				TTFBMs:          rc.TTFBMs,
				DisconnectStage: rc.DisconnectStage,
			})
		}

		// Release attempt-scoped provider concurrency slots (per-key fair
		// share then provider total).
		e.releaseAttemptConcurrency(ctx, providerKeyCCKey, concurrencyHolder)
		e.releaseAttemptConcurrency(ctx, providerCCKey, concurrencyHolder)
		// Bug#2: clear active-CC trackers — slots just released, must
		// not be double-released by the function-level recover().
		activeProviderCCKey = ""
		activeProviderKeyCCKey = ""

		// ⑦ Health data collection (cross-cutting observation)
		// PR-22AH: switch to the RC-aware variant so rc.DisconnectStage
		// ("stream_mid") feeds ClassifyError. Without this, a stream that
		// aborted mid-flight whose UpstreamResult didn't surface
		// Streamed=true was misclassified as TransientServer and charged
		// to keyRoute — opening the CB on a request the executor could
		// never have retried. With rc threaded through, those cases route
		// to ErrClassStreamMidAbort and are CB no-ops.
		if e.scopedCB != nil {
			e.scopedCB.HandleResultWithContext(plan, result, probeLease, rc)
			// PR-22Y: lease has now been consumed by HandleResult — clear
			// the panic-recovery tracker so the deferred safety release
			// doesn't double-release it.
			activeLease = nil
		}

		// PR-22BA 2026-05-22: feed runtime PoolKey health tracker. Distinct
		// from ScopedCB above — that one tracks 5xx/429 transient failures.
		// AuthHealth specifically counts upstream-confirmed key invalidation
		// (401/403) so dead PoolKeys get pulled out of rotation cross-instance.
		// Hook runs on every attempt regardless of which return branch follows.
		if e.authHealth != nil && plan.KeyID != "" && !isDedicatedPlan(plan) {
			switch {
			case result.Success:
				e.authHealth.RecordSuccess(ctx, plan.KeyID)
			case result.StatusCode == 401 || result.StatusCode == 403:
				e.authHealth.RecordFailure(ctx, plan.KeyID, plan.ProviderID, rc.RequestID)
			}
		}

		// Success — return result for Responder to handle
		if result.Success {
			for i := budgetReservationStart; i < len(rc.BudgetReservations); i++ {
				rc.BudgetReservations[i].Selected = true
			}
			// Track whether this was a fallback attempt. IsFallback now means
			// "served by a model other than the originally-requested one";
			// FallbackCount counts how many distinct models we tried before
			// landing on this one (0 = primary served on first attempt).
			rc.ClearFailure()
			rc.ActualModel = plan.LogicalModel
			rc.IsFallback = plan.IsFallback
			rc.FallbackCount = len(rc.FallbackChain) - 1
			if rc.FallbackCount < 0 {
				rc.FallbackCount = 0
			}
			if !plan.IsFallback && attempts == 1 {
				// First-attempt primary success: scalar clears so HTTP
				// gateway_meta and back-compat consumers see "no
				// fallback". The chain is append-only and stays empty
				// (no AppendFallbackReason was ever called), so direct
				// assignment is the right tool here — using
				// AppendFallbackReason("") would be a no-op anyway. F[2].
				rc.FallbackReason = ""
			}
			e.emitAttempt(rc, plan, attemptIndex, result, "success")
			// 2026-05-26: hot-path slog.Debug 关闭(成功路径每请求触发,生产无价值)。
			// slog.Debug("upstream ok",
			// 	"request_id", rc.RequestID,
			// 	"client_request_id", rc.ClientRequestID,
			// 	"provider", plan.ProviderID,
			// 	"key_id", plan.KeyID,
			// 	"key_alias", plan.KeyAlias,
			// 	"status", result.StatusCode,
			// 	"latency_ms", result.Latency.Milliseconds(),
			// )
			observe.LogStep(rc, "<==", "上游尝试完成", "success", map[string]any{
				"attempt":         attemptIndex,
				"provider":        plan.ProviderID,
				"upstream_key_id": plan.KeyID,
				"status":          result.StatusCode,
				"latency_ms":      result.Latency.Milliseconds(),
				"is_fallback":     plan.IsFallback,
			})
			return result
		}

		// Downstream cancellation is terminal for this request but says
		// nothing about provider health. Preserve the transport's original
		// context.Canceled cause and do not rewrite it as a generic upstream
		// non-retryable failure.
		if clientCancelled {
			if rc.FailureCode != model.CodeClientCancelled {
				rc.MarkFailure("client", "client_error", model.CodeClientCancelled, result.Error.Error(), model.StatusClientClosedRequest)
			}
			e.emitAttempt(rc, plan, attemptIndex, result, model.CodeClientCancelled)
			observe.LogStep(rc, "<==", "上游尝试完成", "cancelled", map[string]any{
				"attempt":         attemptIndex,
				"provider":        plan.ProviderID,
				"upstream_key_id": plan.KeyID,
				"status":          result.StatusCode,
				"latency_ms":      result.Latency.Milliseconds(),
			})
			return result
		}

		// Non-retryable error (4xx) — return as-is
		if !result.ShouldFallback() {
			rc.MarkFailure("upstream", nonRetryableErrorType(result), "non_retryable_upstream", upstreamFailureMessage(result), result.StatusCode)
			e.emitAttempt(rc, plan, attemptIndex, result, "non_retryable")
			observe.LogStep(rc, "<==", "上游尝试完成", "reject", map[string]any{
				"attempt":         attemptIndex,
				"provider":        plan.ProviderID,
				"upstream_key_id": plan.KeyID,
				"status":          result.StatusCode,
				"latency_ms":      result.Latency.Milliseconds(),
			})
			return result
		}

		// Retryable error — log, record key-scoped 429 cooling if applicable,
		// then try the next plan. Provider-scoped 429s are handled by ScopedCB's
		// provider-model layer; cooling the concrete key as well would broaden
		// the outage to every model that shares that credential.
		// PR-22AC: include masked upstream URL + API key so on-call can answer
		// "is the URL right? is the key right?" without grepping configs.
		slog.Warn("attempt failed, trying fallback",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"provider", plan.ProviderID,
			"key", plan.KeyID,
			"key_alias", plan.KeyAlias,
			"upstream_url", plan.EffectiveBaseURL(),
			"upstream_api_key_masked", model.MaskAPIKey(plan.APIKey),
			"status", result.StatusCode,
			"attempt", attempts,
		)
		failureClass := model.ClassifyError(result, rc)
		coolingApplied := false
		cooldown := time.Duration(0)
		if result.StatusCode == 429 && failureClass == model.ErrClassRateLimitKey &&
			e.coolingRecorder != nil && !isDedicatedPlan(plan) {
			cooldown = upstream.CooldownFromRetryAfterMsOr(result.RetryAfterMs, e.runtime().rateLimitDefaultCooldown)
			e.coolingRecorder.RecordRateLimited(plan.KeyID, cooldown)
			coolingApplied = true
		}
		if result.StatusCode == 429 {
			rateLimitedThisRequest[plan.KeyID] = struct{}{}
			rc.AppendFallbackReason("upstream_429")
		} else if result.StatusCode >= 500 {
			rc.AppendFallbackReason("upstream_5xx")
		} else if attemptCtx.Err() != nil {
			rc.AppendFallbackReason("attempt_timeout")
		}
		e.emitAttempt(rc, plan, attemptIndex, result, "fallback")
		observe.LogStep(rc, "<==", "上游尝试完成", "retry", map[string]any{
			"attempt":         attemptIndex,
			"provider":        plan.ProviderID,
			"upstream_key_id": plan.KeyID,
			"status":          result.StatusCode,
			"latency_ms":      result.Latency.Milliseconds(),
			"fallback_reason": rc.FallbackReason,
			"error_class":     string(failureClass),
			"cooling_applied": coolingApplied,
			"cooldown_ms":     cooldown.Milliseconds(),
		})
		lastResult = result
		// PR-22T.1: arm the recovery matrix gate for the NEXT iteration.
		// Only do this when a real upstream attempt failed retryably —
		// skips (budget/cooling/gate/matrix) leave these untouched so a
		// chain of skips doesn't unlock a transition that the matrix
		// would otherwise deny.
		lastErrorClass = failureClass
		if protocolStrategyPlanIsNativePassthrough(rc, plan) {
			lastNativeFailureClass = lastErrorClass
		}
		planCopy := plan
		lastPlan = &planCopy

		// No backoff sleep between fallback attempts. Each plan targets a
		// different (provider, key) tuple — they're independent upstreams,
		// so making one wait for the previous one to "cool" doesn't
		// reduce load on anyone. Backoff used to live here as a generic
		// retry pattern, but it was conflating two different operations:
		//
		//   - Same-key retry on transient error → backoff would help
		//     (avoid hammering one upstream). But the planner doesn't
		//     produce same-key repeats; cooling handles 429 separately.
		//   - Different-key/provider fallback → no reason to delay.
		//     Just move on. Client is waiting in the hot path.
		//
		// 429 Retry-After is still honored via the cooling recorder
		// (line ~822 in this loop): the failed key gets marked cooling
		// for the requested duration so subsequent requests skip it.
	}

	// All plans exhausted. PR-22T.3: surface a single, structured
	// decision step describing the give-up condition so dashboards can
	// answer "did we try everything?" without walking every attempt
	// step. lastErrorClass is the class of the LAST real upstream
	// attempt (DimNone-empty when the loop never made an upstream
	// call — every plan was skipped before reaching transport).
	rc.PlansExhausted = true
	// Per-attempt summary: provider / status / error_class for each
	// upstream call we actually issued. Used by slog + rc.FailureRejectAttrs
	// so operators can answer "which N providers failed how" from one
	// log line / one RequestEvent without joining EventAttempts.
	attemptSummaries := make([]map[string]any, 0, len(rc.EventAttempts))
	for _, a := range rc.EventAttempts {
		s := map[string]any{
			"i":           a.AttemptIndex,
			"provider_id": a.ProviderID,
			"key_id":      a.UpstreamKeyID,
			"model":       a.UpstreamModel,
			"status_code": a.StatusCode,
			"latency_ms":  a.LatencyMs,
			"end_reason":  a.EndReason,
		}
		if a.ErrorClass != "" {
			s["error_class"] = a.ErrorClass
		}
		if a.ProviderCode != "" {
			s["provider_code"] = a.ProviderCode
		}
		attemptSummaries = append(attemptSummaries, s)
	}
	exhaustAttrs := map[string]any{
		"total_plans":       len(plans),
		"upstream_attempts": attempts,
		"matrix_skipped":    rc.MatrixSkippedCount,
		"cb_skipped":        rc.CBSkippedCount,
		"last_error_class":  string(lastErrorClass),
		"fallback_count":    rc.FallbackCount,
		"reroute_count":     rc.RerouteCount,
		"attempt_summary":   attemptSummaries,
	}
	e.emitDecision(rc, "dispatch", "plans_exhausted", "reject", "fallback_exhaust",
		model.EventPriorityCritical, exhaustAttrs)
	// Self-contained slog at the moment of exhaustion — without this the
	// only way to reconstruct "what failed in each attempt" was joining
	// RequestEvent.Routing.Attempts post-hoc. Each attempt now logged
	// inline by index so a single `grep request_id` shows the full chain.
	slog.Warn("upstream_plans_exhausted",
		"request_id", rc.RequestID,
		"client_request_id", rc.ClientRequestID,
		"key_id", rc.KeyID,
		"total_plans", len(plans),
		"upstream_attempts", attempts,
		"matrix_skipped", rc.MatrixSkippedCount,
		"cb_skipped", rc.CBSkippedCount,
		"last_error_class", string(lastErrorClass),
		"attempt_summary", attemptSummaries,
	)
	if rc.FailureRejectAttrs == nil {
		rc.FailureRejectAttrs = make(map[string]any, len(exhaustAttrs))
	}
	for k, v := range exhaustAttrs {
		rc.FailureRejectAttrs[k] = v
	}
	if lastResult != nil {
		if lastResult.IsContextLengthExceeded {
			// Surface a clean 422 instead of the raw upstream 400 body.
			rc.AppendFallbackReason("context_length_exceeded")
			lastResult.Error = model.ErrContextLengthExceeded
			lastResult.StatusCode = 422
			return lastResult
		}
		// Return the last upstream result so the client receives the actual error body
		// (e.g. "余额不足", rate limit details) rather than a generic 502.
		// The responder will pass the body through to the client unchanged.
		return lastResult
	}

	return nil
}

type attemptUsageBaseline struct {
	tokenExtras  map[string]int64
	vendorExtras map[string]string
}

func captureAttemptUsageBaseline(rc *model.RequestContext) attemptUsageBaseline {
	if rc == nil {
		return attemptUsageBaseline{}
	}
	return attemptUsageBaseline{
		tokenExtras:  cloneAttemptTokenExtras(rc.TokenExtras),
		vendorExtras: cloneAttemptVendorExtras(rc.VendorExtras),
	}
}

func resetAttemptUsageState(rc *model.RequestContext, baseline attemptUsageBaseline) {
	if rc == nil {
		return
	}
	rc.InputTokens = 0
	rc.OutputTokens = 0
	rc.TotalTokens = 0
	rc.TokenSource = ""
	rc.StreamEndReason = ""
	rc.DisconnectStage = ""
	rc.FinishReason = ""
	rc.NativeFinishReason = ""
	rc.SSEOutputChars = 0
	rc.SSEOutputText = nil
	rc.ProviderUsage = nil
	rc.SSETerminalUsage = nil
	rc.SSETerminalFrameSeen = false
	rc.SSEInvalidCoreUsageFields = 0
	rc.TokenExtras = cloneAttemptTokenExtras(baseline.tokenExtras)
	rc.VendorExtras = cloneAttemptVendorExtras(baseline.vendorExtras)
}

func cloneAttemptTokenExtras(src map[string]int64) map[string]int64 {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]int64, len(src))
	for key, value := range src {
		dst[key] = value
	}
	return dst
}

func cloneAttemptVendorExtras(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string]string, len(src))
	for key, value := range src {
		dst[key] = value
	}
	return dst
}

func (e *Executor) emitDecision(rc *model.RequestContext, stage, component, result, detail string, priority model.EventPriority, attrs map[string]any) {
	observe.RecordDecision(rc, stage, component, result, detail, priority, attrs)
}

func isDedicatedPlan(plan model.AttemptPlan) bool {
	return plan.CredentialSource == model.CredentialSourceDedicatedUpstream
}

func skipProviderGateChain(plan model.AttemptPlan) bool {
	return isDedicatedPlan(plan) && plan.SkipQuota && plan.SkipProviderRateLimit
}

func (e *Executor) resolveDedicatedCredential(ctx context.Context, plan model.AttemptPlan, rc *model.RequestContext) (model.AttemptPlan, *model.UpstreamResult) {
	if rc != nil {
		rc.CredentialSource = model.CredentialSourceDedicatedUpstream
		rc.DedicatedProviderID = plan.DedicatedProviderID
		rc.DedicatedUpstreamKeyID = plan.DedicatedUpstreamKeyID
		rc.FallbackToPool = false
	}
	apiKeyID := ""
	if rc != nil {
		apiKeyID = rc.KeyID
	}
	if e == nil || e.dedicatedCreds == nil {
		err := errors.New("dedicated credential cache unavailable")
		status, typ, code, safeErr := dedicatedCredentialFailure(err)
		if rc != nil {
			rc.DecryptError = safeErr
			rc.MarkFailure("dispatch", typ, code, "dedicated upstream credential unavailable", status)
			rc.FailureErrorSource = "gateway_credential"
		}
		return plan, &model.UpstreamResult{
			Success:    false,
			StatusCode: status,
			Error:      errors.New(code),
			NoRetry:    true,
		}
	}
	plaintext, hit, err := e.dedicatedCreds.Decrypt(ctx, apiKeyID, plan.DedicatedUpstream)
	if rc != nil {
		rc.DecryptCacheHit = hit
	}
	if err == nil && (model.ProviderAccountRefMatchesSecret(plan.ProviderAccountRef, plaintext) ||
		(plan.DedicatedUpstream != nil && model.ProviderAccountRefMatchesSecret(plan.DedicatedUpstream.ProviderAccountRef, plaintext))) {
		// This can only be checked after decrypt (and must also run on cache
		// hits). Keep the error static so neither the account ref nor the
		// plaintext credential can reach logs or serialized failure events.
		plaintext = ""
		err = errors.New("dedicated credential provider_account_ref conflicts with decrypted credential")
	}
	if err != nil {
		status, typ, code, safeErr := dedicatedCredentialFailure(err)
		if rc != nil {
			rc.DecryptError = safeErr
			rc.MarkFailure("dispatch", typ, code, "dedicated upstream credential unavailable", status)
			rc.FailureErrorSource = "gateway_credential"
		}
		e.emitDecision(rc, "dispatch", "dedicated_credential", "reject", safeErr,
			model.EventPriorityCritical, map[string]any{
				"provider":              plan.ProviderID,
				"dedicated_provider_id": plan.DedicatedProviderID,
				"upstream_key_id":       plan.KeyID,
				"credential_source":     plan.CredentialSource,
				"decrypt_cache_hit":     hit,
				"decrypt_error":         safeErr,
				"fallback_to_pool":      false,
			})
		return plan, &model.UpstreamResult{
			Success:    false,
			StatusCode: status,
			Error:      errors.New(code),
			NoRetry:    true,
		}
	}
	plan.APIKey = plaintext
	e.emitDecision(rc, "dispatch", "dedicated_credential", "pass", "decrypt_ready",
		model.EventPriorityNormal, map[string]any{
			"provider":              plan.ProviderID,
			"dedicated_provider_id": plan.DedicatedProviderID,
			"upstream_key_id":       plan.KeyID,
			"credential_source":     plan.CredentialSource,
			"decrypt_cache_hit":     hit,
			"fallback_to_pool":      false,
		})
	return plan, nil
}

func dedicatedCredentialFailure(err error) (status int, typ, code, safe string) {
	if err == nil {
		return http.StatusServiceUnavailable, "credential_unavailable", "credential_unavailable", "decrypt_error"
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "provider_account_ref"):
		return http.StatusInternalServerError, "config_error", "dedicated_credential_config_error", "config_error"
	case strings.Contains(msg, "missing"):
		return http.StatusInternalServerError, "config_error", "dedicated_credential_config_error", "config_error"
	case strings.Contains(msg, "expired"):
		return http.StatusForbidden, "credential_unavailable", "dedicated_credential_expired", "expired"
	case strings.Contains(msg, "status"):
		return http.StatusForbidden, "credential_unavailable", "dedicated_credential_inactive", "inactive"
	default:
		return http.StatusServiceUnavailable, "credential_unavailable", "credential_unavailable", "kms_decrypt_failed"
	}
}

func recordProviderGateComponent(rc *model.RequestContext, component, checker, decision string, policyIDs []string) {
	if rc == nil {
		return
	}
	rc.ProviderGate.Executed = true
	if rc.ProviderGate.Decision == "" {
		rc.ProviderGate.Decision = "pass"
	}
	index := -1
	for i := range rc.ProviderGate.Components {
		if rc.ProviderGate.Components[i].Component == component {
			index = i
			break
		}
	}
	if index < 0 {
		rc.ProviderGate.CheckedComponents = append(rc.ProviderGate.CheckedComponents, component)
		rc.ProviderGate.Components = append(rc.ProviderGate.Components, model.PolicyGateComponentResult{
			Component: component,
			Checker:   checker,
			Decision:  decision,
			PolicyIDs: append([]string(nil), policyIDs...),
		})
	} else {
		rc.ProviderGate.Components[index].Checker = checker
		rc.ProviderGate.Components[index].Decision = decision
		if len(policyIDs) > 0 {
			rc.ProviderGate.Components[index].PolicyIDs = append([]string(nil), policyIDs...)
		}
	}
	if decision == "reject" {
		rc.ProviderGate.Decision = "reject"
		rc.ProviderGate.FailedComponent = component
		return
	}
	if rc.ProviderGate.Decision != "reject" {
		rc.ProviderGate.Decision = "pass"
	}
}

// acquireAttemptConcurrency returns the post-acquire count alongside the
// error so reject paths can include current_count in their decision
// events (PR-22AH-followup: observability — operators need to see what
// the actual count was when a request was rejected; "limit=N reject=true"
// without the current value makes diagnosis guesswork).
func (e *Executor) acquireAttemptConcurrency(ctx context.Context, key, holder string, limit int) (int64, error) {
	if e.ccLimiter == nil || key == "" || limit <= 0 {
		return 0, nil
	}
	if leaseLimiter, ok := e.ccLimiter.(engine.LeaseConcurrency); ok {
		count, err := leaseLimiter.AcquireWithLease(ctx, key, holder, limit)
		if err != nil {
			return count, err
		}
		// Start lease heartbeat tied to the request context. The
		// goroutine exits when ctx ends OR when the lease is gone
		// (explicit release / TTL expiry / Janitor sweep). Without
		// this, SSE streams longer than the lease TTL (default 120s)
		// lose their lease silently, ReleaseWithLease later DELs a
		// non-existent key and never DECRs the count → count leaks
		// upward forever, eventually blocking all traffic.
		engine.StartLeaseHeartbeat(ctx, leaseLimiter, key, holder)
		return count, nil
	}
	return e.ccLimiter.Acquire(ctx, key, limit)
}

func (e *Executor) releaseAttemptConcurrency(ctx context.Context, key, holder string) {
	if e.ccLimiter == nil || key == "" {
		return
	}
	if leaseLimiter, ok := e.ccLimiter.(engine.LeaseConcurrency); ok {
		// Use a bounded independent context for the release call:
		// the caller-supplied ctx may already be cancelled (client
		// disconnect path). A 2s timeout is enough for a healthy
		// Redis round-trip and prevents the release from blocking.
		releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = leaseLimiter.ReleaseWithLease(releaseCtx, key, holder)
		_ = ctx // intentionally ignore caller ctx for release
		return
	}
	_ = e.ccLimiter.Release(ctx, key)
}

func (e *Executor) emitAttempt(rc *model.RequestContext, plan model.AttemptPlan, attemptIndex int, result *model.UpstreamResult, endReason string) {
	observe.RecordAttempt(rc, plan, attemptIndex, result, endReason)
}

func nonRetryableErrorType(result *model.UpstreamResult) string {
	if result == nil {
		return "upstream_error"
	}
	switch result.StatusCode {
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusUnauthorized, http.StatusForbidden:
		return "auth_error"
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "client_error"
	default:
		if result.StatusCode >= 400 && result.StatusCode < 500 {
			return "client_error"
		}
		return "upstream_error"
	}
}

func upstreamFailureMessage(result *model.UpstreamResult) string {
	if result == nil {
		return "upstream request failed"
	}
	if result.Error != nil {
		return result.Error.Error()
	}
	if result.StatusCode > 0 {
		return http.StatusText(result.StatusCode)
	}
	return "upstream request failed"
}

// wrapStreamWriter wraps the ResponseWriter with SSE cross-protocol transformation if needed,
// then with a disclosure-aware filter that strips system_fingerprint /
// rewrites the model field on each chunk per the resolved policy.
// adapterOverride allows the route to specify a different response adapter than the provider default.
//
// Wrapping order (innermost to outermost): w → SSETransformWriter →
// SSEDisclosureWriter. Disclosure filter runs LAST (outermost) so it
// sees the post-transform JSON shape that the customer would actually
// receive. PR-22AN.8 changed the signature from providerID to plan so
// the response adapter lookup can route on plan.ResolvedApiType for
// multi-binding providers.
func (e *Executor) wrapStreamWriter(w http.ResponseWriter, rc *model.RequestContext, plan model.AttemptPlan, responseContract string, disclosure configsync.ResolvedDisclosure) http.ResponseWriter {
	if rc != nil {
		prevActualModel := rc.ActualModel
		if prevActualModel == "" && plan.LogicalModel != "" {
			rc.ActualModel = plan.LogicalModel
		}
		respkg.WriteResponseHeaders(w, rc, disclosure)
		respkg.WriteProviderHeader(w, rc.ProviderID, disclosure.ExposeProviderName)
		respkg.WriteActualModelHeader(w, rc, disclosure.ExposeActualModel)
		rc.ActualModel = prevActualModel
	}

	wrapped := w
	if e.adapters != nil && e.formatters != nil && !shouldBypassStreamTransform(rc, plan) {
		if responseContract == "" && rc != nil {
			responseContract = rc.InboundProtocol
		}
		respAdapter := e.adapters.ResolveResponseAdapterForPlan(plan)
		formatter := e.formatters.Get(responseContract)
		policy := responseTransformPolicy(rc, plan)
		if respAdapter != nil && formatter != nil {
			wrapped = respkg.NewSSETransformWriterWithPolicy(wrapped, respAdapter, formatter, rc, policy)
		} else if responseTransformMustGuard(policy) {
			wrapped = respkg.NewSSETransformWriterWithPolicy(wrapped, nil, nil, rc, policy)
		}
	}
	// Always apply the disclosure wrapper. In passthrough preset
	// (debug/transparent) the wrapper short-circuits with zero
	// allocations, so this is a free no-op.
	disclosureWriter := respkg.NewSSEDisclosureWriter(wrapped, rc, disclosure)
	disclosureWriter.SetRawBodyCapture(e.emitter, e.runtime().rawBodyCapture)
	wrapped = disclosureWriter
	return wrapped
}

func shouldBypassStreamTransform(rc *model.RequestContext, plan model.AttemptPlan) bool {
	if rc == nil || plan.OutboundSpec == nil {
		return false
	}
	outboundProtocol := strings.TrimSpace(plan.OutboundSpec.OutboundProtocol)
	if outboundProtocol == "" || strings.TrimSpace(plan.OutboundSpec.Bridge) != "" {
		return false
	}
	if !bindingspec.SameWireProtocol(rc.InboundProtocol, outboundProtocol) {
		return false
	}
	if bindingspec.IsNativeRawPassthrough(rc.InboundProtocol, outboundProtocol) {
		return true
	}
	translator := strings.TrimSpace(plan.OutboundSpec.TranslatorKey)
	if translator == "" || translator == bindingspec.TranslatorPassthrough {
		return true
	}
	trace := plan.ProtocolStrategyTrace
	if trace.IsZero() {
		trace = rc.ProtocolStrategyTrace
	}
	// Only an actual native-passthrough routing decision bypasses the stream
	// transform. (The retired legacy "passthrough_only" strategy value used to
	// be honored here; legacy values now fail closed at credential validation
	// and can never reach a plan — ADR-0014/0015.)
	return trace.ReasonCode == model.ProtocolStrategyReasonNativePassthrough
}

func responseTransformPolicy(rc *model.RequestContext, plan model.AttemptPlan) respkg.ResponseTransformPolicy {
	policy := respkg.ResponseTransformPolicy{}
	if rc != nil {
		policy.InboundProtocol = rc.InboundProtocol
	}
	if plan.OutboundSpec != nil {
		policy.OutboundProtocol = plan.OutboundSpec.OutboundProtocol
		policy.BridgeKind = plan.OutboundSpec.Bridge
	}
	return policy
}

func responseTransformMustGuard(policy respkg.ResponseTransformPolicy) bool {
	if policy.InboundProtocol == "" || policy.OutboundProtocol == "" {
		return false
	}
	return policy.RejectReason() != "" || !policy.AllowsRawFallback()
}

func cloneIntMap(src map[string]int) map[string]int {
	if src == nil {
		return nil
	}
	dst := make(map[string]int, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// countActiveKeysByProvider returns, for each provider seen in plans,
// the count of distinct KeyIDs present. Used by PR-22AT to derive N_active
// for the per-key fair-share concurrency cap.
//
// Plans with an empty KeyID don't contribute — they have no per-key counter
// to enforce — but they still register the provider with at least zero
// distinct keys so a downstream "n == 0" check distinguishes "provider not
// in plans" from "provider with only keyless plans".
func countActiveKeysByProvider(plans []model.AttemptPlan) map[string]int {
	if len(plans) == 0 {
		return nil
	}
	byProvider := make(map[string]map[string]struct{}, 4)
	for _, p := range plans {
		if p.ProviderID == "" || p.KeyID == "" {
			continue
		}
		set, ok := byProvider[p.ProviderID]
		if !ok {
			set = make(map[string]struct{}, 4)
			byProvider[p.ProviderID] = set
		}
		set[p.KeyID] = struct{}{}
	}
	out := make(map[string]int, len(byProvider))
	for pid, set := range byProvider {
		out[pid] = len(set)
	}
	return out
}
