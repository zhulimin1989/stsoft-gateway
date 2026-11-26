package dispatch

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/jobid"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/responsesadmit"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/runtime"
	"github.com/tokenplatform/gateway/internal/tokencount"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// cbRetryAfterSecs is the Retry-After hint (seconds) returned on
// provider_circuit_open 503s, and the fallback for keys_rate_limited 429s
// when the planner has no cooling remainder. Without this header
// clients (OpenAI SDK ≥ 1.40, Anthropic SDK, etc.) immediate-retry,
// hammering a gateway whose entire candidate pool is already known to
// be unhealthy. 30s matches the default ScopedCB half-open timeout —
// by then at least one candidate should have transitioned to half-open
// and a retry has a real chance of going through.
const cbRetryAfterSecs = 30

// Dispatcher is the thin orchestrator for the main request chain.
// It calls each layer in sequence: plan → execute → respond.
// Business logic lives in Executor (④+⑤) and Responder (⑥).
type Dispatcher struct {
	planner   routing.Planner
	executor  *Executor
	responder *respkg.Responder
	catalog   *model.ModelCatalog
	keyPool   *model.KeyPool

	// Post-processing dependencies (defer cleanup)
	emitter   observe.EventEmitter
	ccLimiter engine.ConcurrencyLimiter
	// platformCCLimiter is the node-local in-memory limiter that backs the
	// platform admission cap (see auth.PlatformLimiter). It is a DIFFERENT
	// instance from ccLimiter (which is Redis-backed and serves per-key /
	// per-route / per-sse scopes). When ReleaseConcurrency encounters a
	// lease with Scope=="platform", the release MUST go to this limiter
	// — routing it through ccLimiter (the historical behaviour) only
	// touched Redis, while the actual counter lived in the platform
	// limiter's in-process map and was never decremented. Under sustained
	// traffic the local count climbed monotonically until every request
	// got 429 concurrency_exceeded. nil = no platform limiter wired (test
	// fixtures); release falls through to ccLimiter for back-compat.
	platformCCLimiter engine.ConcurrencyLimiter
	tpmCorrector      *respkg.TPMCorrector

	// Optional: idempotency cache writer (set via SetIdempotencyRedis)
	idemRedis idemCacheWriter

	metrics observe.MetricsRecorder // optional; nil = no-op

	finalizer requestFinalizer // optional optimized Redis finalizer

	// task #103: optional OpenAI Responses session-affinity writer. When set,
	// successful Responses turns persist {response.id → (provider, account,
	// key)} so subsequent turns carrying previous_response_id route back to
	// the same upstream. nil disables write-back (Get-only routing still
	// works; planner's lookup just always misses).
	responseStore responseStoreWriter

	// postProcessPool runs eventually-consistent best-effort tasks (TPM
	// correction, metrics, idempotency cache write) on a fixed worker pool
	// with a bounded queue. nil disables async path → tasks run inline (used
	// in tests / dev where the pool isn't wired up). See post_process_pool.go.
	postProcessPool *PostProcessPool

	// estimateOptions bounds the one-time admission tokenizer work. The same
	// options are shared with response fallback estimation.
	estimateOptions tokencount.BoundedOptions
}

// SetPostProcessPool wires the post-process worker pool. Must be called
// before the dispatcher serves traffic in production. When unset, the
// post-process work falls back to running synchronously inside postProcess
// so behavior remains correct without the pool — only loses the bounded
// concurrency property.
func (d *Dispatcher) SetPostProcessPool(pool *PostProcessPool) {
	d.postProcessPool = pool
}

// SetResponseFastPath forwards the response fast-path toggle to the
// internal Responder. See response/responder.go canResponseFastPath for
// eligibility semantics. Driven by the same opt-in flag as the request-side
// fast path.
func (d *Dispatcher) SetResponseFastPath(enabled bool) {
	if d.responder != nil {
		d.responder.SetResponseFastPath(enabled)
	}
}

func (d *Dispatcher) SetRawBodyCapture(enabled bool) {
	if d == nil {
		return
	}
	if d.responder != nil {
		d.responder.SetRawBodyCapture(d.emitter, enabled)
	}
	if d.executor != nil {
		d.executor.SetRawBodyCapture(enabled)
	}
}

func (d *Dispatcher) SetEstimateOptions(opts tokencount.BoundedOptions) {
	if d == nil {
		return
	}
	d.estimateOptions = opts
	if d.responder != nil {
		d.responder.SetEstimateOptions(opts)
	}
}

// SetVideoJobCodec forwards the ADR-0017 video job id codec to the internal
// Responder so video_generation create responses wrap the upstream task id.
// nil (unconfigured) leaves wrapping disabled — see response/video_create_wrap.go.
func (d *Dispatcher) SetVideoJobCodec(codec *jobid.Codec) {
	if d != nil && d.responder != nil {
		d.responder.SetVideoJobCodec(codec)
	}
}

// SetPlatformCCLimiter wires the node-local platform CC limiter so
// ReleaseConcurrency can route platform-scope leases to the right limiter.
// Required when auth.PlatformLimiter is enabled; otherwise platform leases
// leak (counter never decremented) — see field comment for context.
func (d *Dispatcher) SetPlatformCCLimiter(limiter engine.ConcurrencyLimiter) {
	if d == nil {
		return
	}
	d.platformCCLimiter = limiter
}

// idemCacheWriter abstracts Redis Set for idempotency cache.
type idemCacheWriter interface {
	Set(ctx context.Context, key string, value string, ttlSeconds int) error
}

// responseStoreWriter is the Put-side of runtime.ResponseStore. We define it
// locally here to keep dispatch decoupled from the runtime concrete type and
// to make stubbing in tests trivial.
type responseStoreWriter interface {
	Put(ctx context.Context, responseID string, aff runtime.ResponseAffinity) error
}

type requestFinalizer interface {
	Finalize(ctx context.Context, rc *model.RequestContext) string
}

// NewDispatcher creates a dispatcher with all injected dependencies.
func NewDispatcher(
	planner routing.Planner,
	gates *providerctl.GateChain,
	transport upstream.Transport,
	catalog *model.ModelCatalog,
	keyPool *model.KeyPool,
	emitter observe.EventEmitter,
	ccLimiter engine.ConcurrencyLimiter,
	adapters *upstream.AdapterRegistry,
	formatters *respkg.FormatterRegistry,
) *Dispatcher {
	executor := NewExecutor(gates, transport, adapters, formatters, ccLimiter, nil)
	executor.SetEmitter(emitter)
	return &Dispatcher{
		planner:   planner,
		executor:  executor,
		responder: respkg.NewResponder(adapters, formatters),
		catalog:   catalog,
		keyPool:   keyPool,
		emitter:   emitter,
		ccLimiter: ccLimiter,
	}
}

// ReleaseConcurrency releases any acquired concurrency slots.
// Called by server.go authAndDispatch in defer — covers auth-failure path.
// Also called by postProcess — covers dispatch path. Both are idempotent.
//
// Bug#1 (2026-05-22): the caller's ctx is the request ctx, which may
// already be cancelled by the time the defer runs (client disconnect /
// request-deadline path). Forwarding a cancelled ctx straight to
// redis.Eval inside ReleaseWithLease made the Lua DEL/DECR fail
// silently — lease_key would still TTL-expire, but count_key stayed
// incremented forever. Under perf-test traffic the platform-level
// count_key grew monotonically until every request got
// ErrLocalRateLimited.
//
// Each release now runs on its own bounded background-derived ctx so
// caller cancellation can't break the DECR. Mirrors the pattern in
// executor.releaseAttemptConcurrency (executor.go:925-941).
func (d *Dispatcher) ReleaseConcurrency(ctx context.Context, rc *model.RequestContext) {
	if d.ccLimiter == nil && d.platformCCLimiter == nil {
		return
	}
	_ = ctx // intentionally not propagated — see Bug#1 note above.
	leaseLimiter, leaseMode := d.ccLimiter.(engine.LeaseConcurrency)
	if len(rc.ConcurrencyLeases) > 0 {
		leases := make([]model.ConcurrencyLease, len(rc.ConcurrencyLeases))
		copy(leases, rc.ConcurrencyLeases)
		rc.ConcurrencyLeases = nil
		for _, lease := range leases {
			if lease.CountKey == "" {
				continue
			}
			releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			// Platform-scope leases live in the node-local platform CC
			// limiter (auth.PlatformLimiter / engine.LocalConcurrencyLimiter),
			// NOT in the Redis lease limiter. Routing them through the
			// Redis path leaks the in-memory counter — see the
			// platformCCLimiter field comment above for the full incident
			// notes (2026-05-23 concurrency_exceeded pollution).
			if lease.Scope == "platform" && d.platformCCLimiter != nil {
				_ = d.platformCCLimiter.Release(releaseCtx, lease.CountKey)
				cancel()
				continue
			}
			if leaseMode {
				_ = leaseLimiter.ReleaseWithLease(releaseCtx, lease.CountKey, lease.HolderID)
			} else if d.ccLimiter != nil {
				_ = d.ccLimiter.Release(releaseCtx, lease.CountKey)
			}
			cancel()
		}
	}
}

// SetDisclosurePolicy installs the resolved disclosure view onto both
// the responder (non-stream + error paths) and the executor (stream
// path's writer wrapper). Called once at startup and on every
// gw:platform:config reload. Resolution from PlatformConfig.DisclosurePolicy
// → the flat ResolvedDisclosure happens here so the request hot path
// stays branch-free in both code paths.
func (d *Dispatcher) SetDisclosurePolicy(policy configsync.DisclosurePolicy) {
	resolved := policy.Resolve()
	if d.responder != nil {
		d.responder.SetDisclosure(resolved)
	}
	if d.executor != nil {
		d.executor.SetDisclosure(resolved)
	}
}

// SetProviderCodes installs the provider UUID → code lookup table on
// the responder. Called whenever the providers config reloads (gw:providers
// Hash). The map is taken over by the responder.
func (d *Dispatcher) SetProviderCodes(codes map[string]string) {
	if d.responder != nil {
		d.responder.SetProviderCodes(codes)
	}
}

func (d *Dispatcher) SetProviderCCLimits(limits map[string]int) {
	if d.executor != nil {
		d.executor.SetProviderCCLimits(limits)
	}
}

// SetProviderCCMinPerKey propagates the per-key fair-share floor to the
// executor (PR-22AT). Static yaml value; not hot-reloaded from control
// plane.
func (d *Dispatcher) SetProviderCCMinPerKey(minPerKey int) {
	if d.executor != nil {
		d.executor.SetProviderCCMinPerKey(minPerKey)
	}
}

// SetIdempotencyRedis sets the Redis client for idempotency cache writes.
func (d *Dispatcher) SetIdempotencyRedis(r idemCacheWriter) {
	d.idemRedis = r
}

func (d *Dispatcher) SetDedicatedCredentialCache(cache *model.DedicatedCredentialCache) {
	if d != nil && d.executor != nil {
		d.executor.SetDedicatedCredentialCache(cache)
	}
}

// SetTPMCorrector sets the TPM corrector for post-request token correction.
func (d *Dispatcher) SetTPMCorrector(c *respkg.TPMCorrector) {
	d.tpmCorrector = c
}

// SetRateLimitDefaultCooldown propagates the no-Retry-After 429 cooling to the
// executor. Static yaml value; not hot-reloaded from control plane.
func (d *Dispatcher) SetRateLimitDefaultCooldown(cooldown time.Duration) {
	if d.executor != nil {
		d.executor.SetRateLimitDefaultCooldown(cooldown)
	}
}

// SetCoolingRecorder wires the 429 cooling recorder into the executor.
func (d *Dispatcher) SetCoolingRecorder(r routing.KeyCoolingRecorder) {
	d.executor.SetCoolingRecorder(r)
}

// SetLatencyRecorder wires the latency tracker into the executor so attempts
// feed the EWMA behind the latency-based ModelSelector.
func (d *Dispatcher) SetLatencyRecorder(r routing.LatencyRecorder) {
	d.executor.SetLatencyRecorder(r)
}

// SetShadowSampleRecorder wires the latency-shadow LocalStore recorder.
// Mirrors SetLatencyRecorder so wire_dispatch keeps a single pattern for
// per-attempt observers.
func (d *Dispatcher) SetShadowSampleRecorder(r *routing.ShadowSampleRecorder) {
	d.executor.SetShadowSampleRecorder(r)
}

// SetScopedCB wires in a ScopedCB on the executor for fine-grained circuit breaking.
func (d *Dispatcher) SetScopedCB(cb *runtime.ScopedCB) {
	d.executor.SetScopedCB(cb)
}

// SetAuthHealth wires the runtime PoolKey auth-degradation tracker into
// the executor. Each attempt's status code feeds into the tracker so
// upstream-invalidated keys (401/403 bursts) get pulled out of rotation
// across gateway instances via a shared Redis hash. PR-22BA 2026-05-22.
func (d *Dispatcher) SetAuthHealth(r AuthHealthRecorder) {
	d.executor.SetAuthHealth(r)
}

// SetMetrics wires a MetricsRecorder for token usage and per-attempt provider metrics.
func (d *Dispatcher) SetMetrics(m observe.MetricsRecorder) {
	d.metrics = m
	d.executor.SetMetrics(m)
}

// SetResponseStore wires in the OpenAI Responses session-affinity writer.
// task #103. nil clears the binding.
func (d *Dispatcher) SetResponseStore(s responseStoreWriter) {
	d.responseStore = s
}

func (d *Dispatcher) SetRequestFinalizer(f requestFinalizer) {
	d.finalizer = f
}

// finalizerWaiter is the optional drain interface implemented by
// *redisRequestFinalizer. Used by graceful shutdown to wait for in-flight
// async settle goroutines before tearing down the Redis client. Stub
// finalizers used in tests do not implement it — WaitFinalize is a no-op
// for them (nothing to drain).
type finalizerWaiter interface {
	Wait(ctx context.Context)
}

// WaitFinalize blocks until every in-flight async-settle goroutine spawned
// by the underlying finalizer has completed, or ctx expires. Called by
// the graceful-shutdown sequence in cmd/gateway/wire_server.go between
// rt.cancel() and httpSrv.Shutdown() so quota settlements aren't lost on
// SIGTERM. Without this hook, asyncWG goroutines were truncated mid-Eval
// at process exit, leaving the publisher_outbox to reconcile later.
// 2026-05-24 audit [E][2].
func (d *Dispatcher) WaitFinalize(ctx context.Context) {
	if d == nil || d.finalizer == nil {
		return
	}
	if w, ok := d.finalizer.(finalizerWaiter); ok {
		w.Wait(ctx)
	}
}

// SetAttemptTimeoutMs sets the per-attempt deadline on the executor.
// When > 0, each upstream attempt gets its own context.WithTimeout so a slow
// first attempt cannot exhaust the total request deadline before retries run.
func (d *Dispatcher) SetAttemptTimeoutMs(ms int64) {
	d.executor.SetAttemptTimeoutMs(ms)
}

// SetRetryBudget proxies the three-tier retry budget configuration to the
// executor. Wired by PlatformApplier on platform config reload. All-zero
// keeps the legacy maxAttempts cap (backward compat).
func (d *Dispatcher) SetRetryBudget(maxKeysPerProvider, maxProviders int, totalWallTimeMs int64) {
	d.executor.SetRetryBudget(maxKeysPerProvider, maxProviders, totalWallTimeMs)
}

// handlePlanError is the unified entry for any error returned by planner.Plan.
//
// 它按 (1) `*model.APIError`(planner 业务层校验,如 max_tokens 超 cap
// 返 400 invalid_param)→ 透传保 status/code/param;(2) `*routing.PlannerError`
// (容量 / 路由结构 / 能力 mismatch 等)→ 走 handlePlannerError 派发;
// (3) 其余未知错误 → 兜底 502 upstream_unavailable 的顺序处理。
//
// B-03 (2026-05-23):历史上这里只 `errors.As(&PlannerError)`,APIError
// 不匹配落到 else 分支被替换成 ErrUpstreamUnavailable —— planner 的 400
// invalid_param 变成 502 upstream_unavailable,客户端误以为上游故障开始
// 无效 retry。修复后业务 4xx 保 4xx,只有真未知错误才落 5xx。
func (d *Dispatcher) handlePlanError(w http.ResponseWriter, rc *model.RequestContext, err error) {
	var apiErr *model.APIError
	if errors.As(err, &apiErr) {
		failType := "client_error"
		if apiErr.HTTPStatus >= 500 {
			failType = "server_error"
		}
		code := apiErr.Code
		if code == "" {
			code = "planner_api_error"
		}
		rc.MarkFailure("routing", failType, code, apiErr.Error(), apiErr.HTTPStatus)
		d.emitDecision(rc, "routing", "planner", "reject", "detail", model.EventPriorityCritical,
			map[string]any{
				"requested_model": rc.Model,
				"error_message":   apiErr.Error(),
				"error_code":      code,
				"http_status":     apiErr.HTTPStatus,
				"param":           apiErr.Param,
			})
		d.responder.WriteError(w, rc, apiErr.WithRequestID(rc.RequestID), "routing")
		return
	}
	var pe *routing.PlannerError
	if errors.As(err, &pe) {
		failType := "server_error"
		httpStatus := http.StatusServiceUnavailable
		switch pe.Reason {
		case routing.ReasonModelNotAllowed:
			failType = "permission_error"
			httpStatus = http.StatusForbidden
		case routing.ReasonAllKeysCooling:
			// Keep request.end / alerts in step with the 429 written below.
			failType = "rate_limit_error"
			httpStatus = http.StatusTooManyRequests
		}
		rc.MarkFailure("routing", failType, string(pe.Reason), pe.Error(), httpStatus)
		d.handlePlannerError(w, rc, pe)
		return
	}
	rc.MarkFailure("routing", "upstream_error", "planner_error", err.Error(), http.StatusBadGateway)
	d.emitDecision(rc, "routing", "planner", "reject", "detail", model.EventPriorityCritical,
		map[string]any{"requested_model": rc.Model, "error_message": err.Error()})
	d.responder.WriteError(w, rc, model.ErrUpstreamUnavailable.WithRequestID(rc.RequestID), "routing")
}

// handlePlannerError maps a structured PlannerError to the appropriate HTTP response.
func (d *Dispatcher) handlePlannerError(w http.ResponseWriter, rc *model.RequestContext, pe *routing.PlannerError) {
	attrs := map[string]any{
		"reason":          string(pe.Reason),
		"filtered_by":     pe.FilteredBy,
		"requested_model": pe.Model,
	}
	maps.Copy(attrs, pe.Attrs)
	d.emitDecision(rc, "routing", "planner", "reject", "detail", model.EventPriorityCritical, attrs)
	// Same observability fix as rate-limit reject (commit e6ccf90): the
	// data is already on hand (pe.Attrs carries filter-specific detail —
	// which CB scope opened, which keys were cooling, what capabilities
	// were missing). Without a slog, oncall has only fail_code=
	// provider_circuit_open / no_keys_configured / model_not_found and
	// no way to tell "why" without grepping events. Inline so the line
	// is self-contained at the moment of decision.
	slog.Warn("routing rejected",
		"request_id", rc.RequestID,
		"client_request_id", rc.ClientRequestID,
		"key_id", rc.KeyID,
		"reason", string(pe.Reason),
		"requested_model", pe.Model,
		"filtered_by", pe.FilteredBy,
		"attrs", pe.Attrs,
		"cb_skipped_count", rc.CBSkippedCount,
		"matrix_skipped_count", rc.MatrixSkippedCount,
	)
	// BUG-10 (2026-05-21): stash a copy on the RequestContext so the
	// RequestEvent builder can land these attrs under
	// event.Error.RejectAttrs. Without this, the only place the structured
	// rejection data (missing_capability / route_capabilities / etc.)
	// survives is ProcessEvent — admindebug operators had to cross-search
	// two event types to figure out "why was kimi-k2.6 with tools rejected".
	// Now a single RequestEvent + request_id lookup shows the full picture.
	if rc.FailureRejectAttrs == nil {
		rc.FailureRejectAttrs = make(map[string]any, len(attrs))
	}
	maps.Copy(rc.FailureRejectAttrs, attrs)
	// G6 raw-first: when EVERY candidate was a bridge/compatible binding and
	// each was planner-rejected for a decoder-registered unknown Responses
	// item, the all-filtered PlannerError must surface the SAME
	// deterministic 4xx the legacy decode-time reject produced
	// (unsupported_responses_item_type with the original param) — not the
	// generic 422 capability_not_supported. Guarded on both the planner's
	// last-reject reason_code AND the inventory actually carrying a mark.
	if pe.Reason == routing.ReasonProtocolNotSupported {
		if code, _ := pe.Attrs["reason_code"].(string); code == model.ProtocolStrategyReasonUnsupportedResponsesItem {
			if mark, ok := rc.FeatureInventory.First(model.FeatureKindResponsesItem); ok {
				d.responder.WriteError(w, rc,
					model.UnsupportedResponsesItemTypeErrorFromMark(mark).WithRequestID(rc.RequestID), "routing")
				return
			}
		}
	}
	switch pe.Reason {
	case routing.ReasonModelNotFound:
		d.responder.WriteError(w, rc, model.ErrModelNotFound.WithRequestID(rc.RequestID), "routing")

	case routing.ReasonModelNotAllowed:
		d.responder.WriteError(w, rc, model.ErrModelNotAllowed.WithRequestID(rc.RequestID), "routing")

	case routing.ReasonAllKeysCooling:
		// 429, not 503: every candidate key is cooling after an upstream
		// 429, so this is a rate limit with a known recovery time, not an
		// outage. SDKs treat 429 + Retry-After as "back off and retry";
		// 503 reads as service failure. Retry-After is the real remaining
		// cooling (planner retry_after_sec), falling back to 30s.
		// CB-open stays 503 below — that is upstream health, not quota.
		d.responder.WriteError(w, rc, &model.APIError{
			HTTPStatus: http.StatusTooManyRequests,
			Type:       "rate_limit_error",
			Code:       "keys_rate_limited",
			Message:    "Rate limit reached, please retry later",
			RequestID:  rc.RequestID,
			RetryAfter: plannerRetryAfterSecs(pe, cbRetryAfterSecs),
		}, "routing")

	case routing.ReasonNoKeys:
		// 503 (not 500): the request is well-formed, the gateway isn't
		// internally broken — the admin just hasn't added upstream keys
		// to the provider's pool. Same semantic as "all keys cooling"
		// / "CB open" — all map to 503 service-unavailable.
		// Audit #106: also unblocks the case where buildPlansForModel
		// now actually emits ReasonNoKeys (previously collapsed to
		// ReasonAllFiltered → 503 anyway, so no behavior change on
		// the wire, just a more specific Code).
		d.responder.WriteError(w, rc, &model.APIError{
			HTTPStatus: http.StatusServiceUnavailable,
			Type:       "server_error",
			Code:       "no_keys_configured",
			Message:    "No upstream keys configured for model: " + pe.Model,
			RequestID:  rc.RequestID,
		}, "routing")

	case routing.ReasonKeyRouteCBOpen,
		routing.ReasonProviderModelCBOpen:
		// pe.Reason (key_route_cb_open / provider_model_cb_open) is a
		// gateway-internal id and MUST NOT leak in client-visible message.
		// SRE / admindebug get the precise reason via rc.FailureRejectAttrs
		// and the routing.reject decision step instead.
		d.responder.WriteError(w, rc, &model.APIError{
			HTTPStatus: http.StatusServiceUnavailable,
			Type:       "server_error",
			Code:       "provider_circuit_open",
			Message:    "Service temporarily unavailable, please retry later",
			RequestID:  rc.RequestID,
			RetryAfter: cbRetryAfterSecs,
		}, "routing")

	case routing.ReasonSessionAffinityLost:
		// session_affinity is per-conversation — retrying the same
		// previous_response_id won't help because the upstream session
		// is gone. No Retry-After: client should start a fresh turn.
		d.responder.WriteError(w, rc, &model.APIError{
			HTTPStatus: http.StatusServiceUnavailable,
			Type:       "server_error",
			Code:       "session_affinity_unavailable",
			Message:    "Previous response is no longer available; please start a new turn",
			RequestID:  rc.RequestID,
		}, "routing")

	case routing.ReasonParamNotSupported:
		apiErr := model.ErrUnsupportedParam.WithRequestID(rc.RequestID)
		if param, _ := pe.Attrs["missing_param"].(string); param != "" {
			apiErr = apiErr.WithParam(param)
		}
		d.responder.WriteError(w, rc, apiErr, "routing")

	case routing.ReasonCapabilityNoMatch, routing.ReasonProtocolNotSupported:
		// BUG-4 (2026-05-23, probe-024/025/030/102 同根): capability /
		// inbound-protocol mismatch is a CLIENT-side error — the request
		// asks for a feature (tools, json_mode, reasoning, extended
		// thinking, vision) that no candidate route declares, OR the
		// inbound bundle doesn't map to any provider profile. Previously
		// fell to default 503 `no_available_provider`, which:
		//   - Anthropic protocol envelope rendered as `overloaded_error`
		//     (canonical retry trigger), so Anthropic-SDK clients entered
		//     exponential backoff for what is actually a static config
		//     issue — retries never succeeded.
		//   - ops mis-routed alerts to "vendor capacity" runbook instead
		//     of "publisher needs to declare capability X on route Y".
		// 422 + invalid_request_error / capability_not_supported tells
		// the SDK to fail fast; the missing capability / param surfaces
		// in APIError.Metadata so callers / dashboards can pick a
		// different model or strip the unsupported feature.
		// #66: client-facing metadata carries ONLY customer-actionable
		// details: missing_capability and the coarse reject_stage.
		// provider_id (internal UUID) and inbound_protocol (gateway
		// architecture) used to be attached here and leaked to the client —
		// they now live solely on rc.FailureRejectAttrs / the routing.reject
		// decision step for SRE / admindebug. SanitizeErrorMetadata in
		// WriteProtocolError is the systemic net; this is defense-in-depth
		// at the construction site.
		apiErr := model.ErrCapabilityNotSupported.WithRequestID(rc.RequestID)
		if meta := plannerCapabilityRejectMetadata(pe); len(meta) > 0 {
			apiErr = apiErr.WithMetadata(meta)
		}
		d.responder.WriteError(w, rc, apiErr, "routing")

	case routing.ReasonKeyAuthDegraded:
		// PR-22BA 跟进: runtime auth_health 把每把候选 key 都标 degraded
		// 时,之前落 default 输出 no_available_provider。但语义其实是
		// "provider 配置存在,key 也存在,只是临时被 runtime 标为不健康"
		// — 跟 "找不到 provider" 完全两回事。运维看 no_available_provider
		// 会去查 catalog / publisher,实际上应该等 cooling 过 OR publisher
		// 重发 keypool 自动 Clear。改成专用 code key_auth_degraded 让
		// 告警 / runbook 能精确路由。Code 字面值跟 routing.ReasonKey
		// AuthDegraded(="key_auth_degraded") + ErrorEvent 的
		// model.ErrorCodeKeyAuthDegraded(="upstream_key_auth_degraded")
		// 保持同源命名,运维 grep 不会断链。
		d.responder.WriteError(w, rc, &model.APIError{
			HTTPStatus: http.StatusServiceUnavailable,
			Type:       "server_error",
			Code:       "key_auth_degraded",
			Message:    "Upstream credentials temporarily marked unhealthy after repeated authentication failures; retry shortly or re-issue the upstream key",
			RequestID:  rc.RequestID,
		}, "routing")

	case routing.ReasonKeyUnusable:
		// 2026-05-25 architectural fix: candidate keys exist but ALL are
		// unusable — admin disabled, KMS decrypt_failed, runtime
		// auth_degraded admin marker, or empty plaintext. Root cause is
		// gateway-side (admin config / KMS), NOT upstream availability.
		// Distinct from provider_circuit_open so ops doesn't chase
		// upstream incidents when the real issue is "publisher needs to
		// fix the key" / "KMS needs to recover". HTTP 503 (we're
		// unavailable to serve, but no upstream call was attempted —
		// retry won't help until ops acts).
		// #66: unusable_reason (decrypt_failed / disabled / auth_degraded)
		// is internal admin/KMS state — it stays on rc.FailureRejectAttrs
		// and slog for ops, but is NOT placed on client-facing metadata or
		// in the Message. The client gets a generic 503 (SanitizeErrorMessage
		// collapses the leak-word Message to "Service temporarily unavailable"
		// anyway, since key_unusable isn't white-listed).
		unusable, _ := pe.Attrs["unusable_reason"].(string)
		if unusable == "" {
			unusable = "key_unusable"
		}
		slog.Warn("all candidate keys unusable",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"requested_model", pe.Model,
			"unusable_reason", unusable,
		)
		apiErr := &model.APIError{
			HTTPStatus: http.StatusServiceUnavailable,
			Type:       "server_error",
			Code:       "key_unusable",
			Message:    "Upstream keys for this model are not usable (" + unusable + "); operator action required (admin status / KMS decrypt)",
			RequestID:  rc.RequestID,
		}
		d.responder.WriteError(w, rc, apiErr, "routing")

	case routing.ReasonKeyModelNotAllowed:
		// Upstream key contract: every candidate key carries a
		// per-model allow-list and the requested logical model is not
		// in any of them. 503 with a specific code so ops can route
		// the alert to "publisher needs to attach a key for this
		// model to the provider" (NOT a transient CB / cooling issue
		// that ops shouldn't act on).
		model_, _ := pe.Attrs["requested_model"].(string)
		if model_ == "" {
			model_ = pe.Model
		}
		d.responder.WriteError(w, rc, &model.APIError{
			HTTPStatus: http.StatusServiceUnavailable,
			Type:       "server_error",
			Code:       "no_keys_for_model",
			Message:    "No upstream keys are allow-listed for model: " + model_,
			RequestID:  rc.RequestID,
		}, "routing")

	default:
		message := "No available provider for model: " + pe.Model
		if reason := specificPlannerFailureMessage(pe); reason != "" {
			message = reason
		}
		d.responder.WriteError(w, rc, &model.APIError{
			HTTPStatus: http.StatusServiceUnavailable,
			Type:       "server_error",
			Code:       "no_available_provider",
			Message:    message,
			RequestID:  rc.RequestID,
		}, "routing")
	}
}

func specificPlannerFailureMessage(pe *routing.PlannerError) string {
	if pe == nil {
		return ""
	}
	switch pe.Reason {
	case routing.ReasonComplianceNoMatch:
		if tag, _ := pe.Attrs["missing_tag"].(string); tag != "" {
			return "No available provider satisfies compliance tag: " + tag
		}
	case routing.ReasonCapabilityNoMatch:
		if capName, _ := pe.Attrs["missing_capability"].(string); capName != "" {
			return "No available provider satisfies required capability: " + capName
		}
	case routing.ReasonProtocolNotSupported:
		if protocol, _ := pe.Attrs["inbound_protocol"].(string); protocol != "" {
			return "No available provider supports inbound protocol: " + protocol
		}
	case routing.ReasonSessionAffinityLost:
		return "The previous response is pinned to an upstream session that is not currently available"
	}
	return ""
}

func plannerCapabilityRejectMetadata(pe *routing.PlannerError) map[string]any {
	if pe == nil {
		return nil
	}
	meta := make(map[string]any, 2)
	if stage := plannerRejectStage(pe); stage != "" {
		meta["reject_stage"] = stage
	}
	if missing := plannerMissingCapability(pe); missing != "" {
		meta["missing_capability"] = missing
	}
	if len(meta) == 0 {
		return nil
	}
	return meta
}

func plannerRejectStage(pe *routing.PlannerError) string {
	if pe == nil {
		return ""
	}
	if stage, _ := pe.Attrs["reject_stage"].(string); stage != "" {
		return stage
	}
	if source, _ := pe.Attrs["evidence_source"].(string); source != "" {
		switch source {
		case "protocol_binding":
			return "binding_resolver"
		case "binding_capability":
			return "binding_admission"
		}
	}
	switch pe.Reason {
	case routing.ReasonCapabilityNoMatch:
		return "route_filter"
	case routing.ReasonProtocolNotSupported:
		return "protocol_filter"
	default:
		return ""
	}
}

func plannerMissingCapability(pe *routing.PlannerError) string {
	if pe == nil {
		return ""
	}
	for _, key := range []string{
		"missing_capability",
		"missing_feature",
		"missing_param",
		"invalid_param",
		"invalid_combination",
		"capability",
	} {
		if value, _ := pe.Attrs[key].(string); value != "" {
			return value
		}
	}
	return ""
}

// Dispatch orchestrates the main request chain:
//
//	③ Plan → ④+⑤ Execute (with fallback) → ⑥ Respond
//	defer: quota settle + concurrency release + event emit
func (d *Dispatcher) Dispatch(w http.ResponseWriter, r *http.Request, rc *model.RequestContext) {
	dispatchStart := time.Now()
	defer func() {
		rc.Trace.DispatchUs = time.Since(dispatchStart).Microseconds()
		// postProcess settles quota / releases lease / emits events. It
		// MUST NOT use r.Context(): when the client disconnects (the
		// motivating reason this defer fires), r.Context() is already
		// cancelled, so every Redis call inside finalizer fails, leases
		// are never released, and the concurrency count_key leaks
		// upward forever. Use an independent background context with
		// a short bounded deadline instead — release-path Redis ops
		// shouldn't take more than a few hundred ms in healthy state.
		postCtx, postCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer postCancel()
		d.postProcess(postCtx, rc)
	}()
	defer func() {
		if err := recover(); err != nil {
			wroteResponse := rc.StatusCode != 0
			rc.StatusCode = http.StatusInternalServerError
			rc.MarkPanic(err, string(debug.Stack()))
			observe.RecordAlert(rc, "dispatch", "panic", "panic", "critical", "request panic recovered", map[string]any{
				"panic_value": rc.PanicValue,
			})
			slog.Error("dispatch panic recovered",
				"request_id", rc.RequestID,
				"client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID,
				"panic", err,
				"stack", rc.PanicStack,
			)
			if !wroteResponse {
				d.responder.WriteError(w, rc, model.ErrInternal.WithRequestID(rc.RequestID), "panic")
			}
		}
	}()

	// 2026-05-25: 主链路只留异常返回的日志。Dispatch 入口的成功路径
	// 标记降到 Debug;失败时下游 routing rejected / upstream_plans_exhausted /
	// request rejected 等 Warn 行已经带完整 evidence。
	// 2026-05-26: hot-path slog.Debug 关闭。
	// slog.Debug("dispatch",
	// 	"request_id", rc.RequestID,
	// 	"client_request_id", rc.ClientRequestID,
	// 	"model", rc.Model,
	// 	"stream", rc.Stream,
	// 	"messages", rc.MessageCount,
	// 	"protocol", rc.InboundProtocol,
	// )
	observe.LogStep(rc, "==>", "开始路由规划", "start", map[string]any{
		"stream":        rc.Stream,
		"message_count": rc.MessageCount,
	})
	// Rate-limit admission already computes this estimate when a TPM policy is
	// matched. Requests without such a policy still need context admission, so
	// fill it here once, after authentication and before route planning.
	if rc.EstimatedInputTokens <= 0 {
		rc.EstimatedInputTokens = tokencount.EstimateRequestInput(r.Context(), rc, d.estimateOptions)
	}
	if rc.MaxTokens > 0 {
		rc.EstimatedOutputBudget = rc.MaxTokens
	} else {
		rc.EstimatedOutputBudget = 0
	}

	// ③ Routing decision
	// Bind rc to the context so process-level singletons (e.g. ShadowSelector's
	// audit emitter) can pull the in-flight RequestContext out and write
	// per-request audit data without changing every interface signature.
	planCtx := model.WithRequestContext(r.Context(), rc)
	plans, err := d.planner.Plan(planCtx, rc, d.catalog, d.keyPool)
	if err != nil {
		d.handlePlanError(w, rc, err)
		observe.LogStep(rc, "<==", "路由规划", "reject", map[string]any{
			"status": rc.StatusCode,
		})
		return
	}
	observe.LogStep(rc, "<==", "路由规划", "pass", map[string]any{
		"plan_count":             len(plans),
		"resolved_model":         rc.ResolvedModel,
		"model_resolution":       rc.ModelResolution,
		"allow_fallback":         rc.AllowFallback,
		"fallback_policy_source": rc.FallbackPolicy,
	})
	// Native vs Compatible enforcement. Use the first plan's ResponsesMode
	// to reject Compatible+stateful combos before the executor burns provider
	// quota on a request we know we can't fulfill.
	if rc.ResponseContract == model.ResponseContractResponses && len(plans) > 0 {
		// Design §15.3/§23.8: a stateful Responses request must PREFER a
		// Native (openai_responses) binding over any Compatible one. When the
		// candidate list mixes both (e.g. a higher-priority chat-completions
		// provider plus a lower-priority native provider), drop the
		// Compatible plans so the executor never touches a binding that
		// cannot honor the stateful fields — the native upstream is the only
		// one attempted (compatible outbound count = 0). Only when NO native
		// candidate survives do we fall through to the 400 below.
		plans = preferNativeForStatefulResponses(rc, plans)
		if err := enforceResponsesContract(rc, plans[0]); err != nil {
			d.responder.WriteError(w, rc, err, "dispatch")
			return
		}
	}
	plannerDecisionAttrs := map[string]any{
		"requested_model":        rc.Model,
		"resolved_model":         rc.ResolvedModel,
		"model_resolution":       rc.ModelResolution,
		"routing_strategy":       rc.RoutingStrategy,
		"routing_reason":         rc.RoutingReason,
		"allow_fallback":         rc.AllowFallback,
		"fallback_policy_source": rc.FallbackPolicy,
		"plan_count":             len(plans),
		"candidate_providers":    providerIDs(plans),
	}
	if rc.ResponseContract == model.ResponseContractResponses && len(plans) > 0 {
		addResponsesPlanDecisionAttrs(plannerDecisionAttrs, plans[0])
	}
	d.emitDecision(rc, "routing", "planner", "pass", "summary", model.EventPriorityNormal, plannerDecisionAttrs)

	// ④+⑤ Execute (gate → forward → retry across the full plan list,
	// which already includes any fallback-model attempts the planner
	// expanded from catalog.FallbackModels).
	observe.LogStep(rc, "==>", "执行上游转发", "start", map[string]any{
		"plan_count": len(plans),
	})
	result := d.executor.TryPlans(r.Context(), plans, rc, w)

	// rawBody is no longer needed — every caller that reads it has run
	// (auth phase computed the idempotency hash; transport's last attempt
	// has already been built). Drop the reference so the underlying bytes
	// can be reclaimed before the response writer / event emit / quota
	// settle phases run. Concurrent in-flight requests benefit linearly.
	rc.RawBody = nil

	// ⑥ Response processing. Executor sets rc.IsFallback / ActualModel /
	// FallbackChain when a fallback-model plan wins, so the responder picks
	// up the right metadata without an extra branch here.
	if result != nil {
		d.responder.WriteResult(w, rc, result)
	} else {
		d.writeNilResultError(w, rc)
	}
	observe.LogStep(rc, "<==", "执行上游转发", responseResult(result, rc), map[string]any{
		"status":   rc.StatusCode,
		"provider": rc.ProviderID,
	})

	// task #103: write Responses session affinity after a successful turn.
	// Only fires for the /v1/responses contract on 2xx responses; gated by
	// the client's `store` field (default-on per OpenAI spec — nil treated
	// as true). Failures are best-effort and never affect the client.
	d.maybeWriteResponseAffinity(r.Context(), rc)
}

// writeNilResultError chooses the right client-facing error code for
// the "TryPlans returned nil" branch. Audit #107 (2026-05-19): without
// this disambiguation, every nil-result case collapsed into 502
// upstream_unavailable, which is misleading when the actual cause is
// the gateway's own circuit-breaker / recovery matrix short-circuiting
// every plan pre-flight (no real upstream attempt was ever made).
//
// BUG-7 (2026-05-21): add another branch — when every real attempt
// failed with 401/403 auth class, the cause is "upstream rejected our
// key", not "vendor is down". Conflating into upstream_unavailable
// made SRE chase a healthy relay station for hours (the real cause was
// billing-side: a Claude key sitting in the "other" relay pool with no
// AllowedModels constraint, randomly handed to a gpt-5.4 request).
//
// Rules:
//   - 0 real attempts (EventAttempts empty) AND CB/matrix dropped at
//     least one plan → 503 provider_circuit_open
//   - all real attempts failed with auth_invalid_key / auth_forbidden →
//     502 upstream_key_invalid (BUG-7)
//   - everything else → 502 upstream_unavailable (legacy; gateway tried
//     upstream but got nothing usable back)
func (d *Dispatcher) writeNilResultError(w http.ResponseWriter, rc *model.RequestContext) {
	if len(rc.EventAttempts) == 0 && (rc.CBSkippedCount > 0 || rc.MatrixSkippedCount > 0) {
		// Counterpart to the routing-stage slog in handlePlannerError:
		// here every candidate was filtered before a single real attempt
		// could fire. Surface the skip counters so oncall sees scope
		// ("3 candidates skipped by CB") instead of just an opaque 503.
		slog.Warn("upstream: all candidates filtered before any attempt",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"requested_model", rc.Model,
			"cb_skipped_count", rc.CBSkippedCount,
			"matrix_skipped_count", rc.MatrixSkippedCount,
		)
		d.responder.WriteError(w, rc, &model.APIError{
			HTTPStatus: http.StatusServiceUnavailable,
			Type:       "server_error",
			Code:       "provider_circuit_open",
			Message:    "Service temporarily unavailable, please retry later",
			RequestID:  rc.RequestID,
			RetryAfter: cbRetryAfterSecs,
		}, "upstream")
		return
	}
	if isAllAttemptsAuthRejected(rc.EventAttempts) {
		d.responder.WriteError(w, rc, model.ErrUpstreamKeyInvalid.WithRequestID(rc.RequestID), "upstream")
		return
	}
	d.responder.WriteError(w, rc, model.ErrUpstreamUnavailable.WithRequestID(rc.RequestID), "upstream")
}

// isAllAttemptsAuthRejected returns true when EVERY recorded attempt
// failed with auth_invalid_key (the classifier folds both 401 and 403
// into this class — see error_classify.go:72-82). Requires at least
// one attempt; the empty-attempts case is handled by the CB/matrix
// branch above. A mixed batch (one 401 + one 5xx) does NOT qualify —
// even one non-auth failure means vendor health is in question and
// "upstream_unavailable" stays more honest.
func isAllAttemptsAuthRejected(attempts []model.RequestEventAttempt) bool {
	if len(attempts) == 0 {
		return false
	}
	for _, a := range attempts {
		if a.Status != "failure" {
			return false
		}
		if model.ErrorClass(a.ErrorClass) != model.ErrClassAuthInvalidKey {
			return false
		}
	}
	return true
}

func responseResult(result *model.UpstreamResult, rc *model.RequestContext) string {
	if rc != nil {
		if rc.IsFallback {
			return "fallback"
		}
		if rc.StatusCode >= 500 {
			return "error"
		}
		if rc.StatusCode >= 400 {
			return "reject"
		}
	}
	if result == nil {
		return "error"
	}
	if result.Success {
		return "success"
	}
	if result.ShouldFallback() {
		return "retry"
	}
	return "error"
}

// maybeWriteResponseAffinity persists the (response_id → upstream) mapping for
// OpenAI Responses turns, so subsequent turns sending previous_response_id can
// be routed back to the same key. See task #103 + routing.SessionAffinityLookup.
func (d *Dispatcher) maybeWriteResponseAffinity(ctx context.Context, rc *model.RequestContext) {
	if d.responseStore == nil {
		return
	}
	if rc == nil || rc.ResponseContract != model.ResponseContractResponses {
		return
	}
	if rc.ResponseID == "" || rc.StatusCode < 200 || rc.StatusCode >= 300 {
		return
	}
	// Honour the client's store flag. nil ⇒ default-on (matches OpenAI's
	// stated default behaviour). Explicit false opts out of write-back.
	if rc.Std != nil && rc.Std.Store != nil && !*rc.Std.Store {
		return
	}
	if rc.ProviderID == "" || rc.UpstreamKeyID == "" {
		return
	}
	aff := runtime.ResponseAffinity{
		ProviderID:    rc.ProviderID,
		KeyID:         rc.UpstreamKeyID,
		UpstreamModel: rc.UpstreamModel,
	}
	if err := d.responseStore.Put(ctx, rc.ResponseID, aff); err != nil {
		slog.Warn("response affinity write failed",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"response_id", rc.ResponseID,
			"error", err,
		)
	}
}

// postProcess runs after every request via defer.
// Settles quota, releases concurrency, emits events.
func (d *Dispatcher) postProcess(ctx context.Context, rc *model.RequestContext) {
	// Reconcile the independent terminal provider snapshot before quota
	// settlement. Detection after Finalize is too late: the smaller value may
	// already have reached the quota ledger even if the eventual UsageEvent
	// carries an alert.
	observe.ReconcileSSETerminalUsageForSettlement(rc)

	quotaSettlement := "skipped"
	if d.finalizer != nil {
		quotaSettlement = d.finalizer.Finalize(ctx, rc)
	} else {
		// Finalizer not wired (test/dev mode without Redis): release leases
		// idempotently and surface settlement as skipped.
		d.ReleaseConcurrency(ctx, rc)
	}

	rc.RequestQuotaSettlement = quotaSettlement

	// Single terminal emit point: fans out RequestEvent (canonical fact),
	// UsageEvent (consumer-side cost identification), and ErrorEvent (on
	// failure) so every dispatch-completed request produces the same set
	// of facts in the same order, regardless of pre-upstream rejects or
	// successful upstream returns.
	// Spec: docs/网关企业级标准_数据体系与代码差距分析_2026-05-13.md §10.4
	observe.EmitTerminalFacts(d.emitter, rc, quotaSettlement)

	// P0-3 (2026-05-25): mirror the disconnect classification to a
	// Prometheus counter so SREs can alert without a Kafka event
	// consumer. DisconnectStage is set by applyStreamedTokenFallback
	// whenever the stream terminated abnormally (TTFB timeout, SSE read
	// error, ctx cancel, write fail, truncated-EOF-without-terminator);
	// FailureReason carries the classification site. The canonical
	// observability still flows via RequestEvent.usage.disconnect_stage
	// for downstream analytics.
	if d.metrics != nil && rc.DisconnectStage != "" {
		d.metrics.RecordSSEDisconnect(rc.DisconnectStage, rc.FailureReason)
	}

	// Async: non-critical eventually-consistent updates that don't affect admission control.
	// TPM correction, budget settlement, and idempotency caching are best-effort.
	// Extract all fields needed by the async goroutine BEFORE it starts,
	// so rc can be returned to the pool at the end of this function.
	statusOK := rc.StatusCode >= 200 && rc.StatusCode < 400
	idemKey := rc.IdempotencyKey
	idemBodyHash := rc.IdempotencyBodyHash
	providerID := rc.ProviderID
	totalTokens := rc.TotalTokens
	inputTokens := rc.InputTokens
	outputTokens := rc.OutputTokens
	requestID := rc.RequestID
	clientRequestID := rc.ClientRequestID
	keyID := rc.KeyID
	estimatedTotal := rc.EstimatedTotal
	rateLimitReservations := append([]model.RateLimitReservation(nil), rc.RateLimitReservations...)
	responseBody := rc.ResponseBody // already a reference; rc.ResponseBody only set when IdempotencyKey != ""

	task := func() {
		defer func() {
			if err := recover(); err != nil {
				slog.Error("post_process_async panic",
					"request_id", requestID,
					"client_request_id", clientRequestID,
					"key_id", keyID,
					"panic_value", err,
					"stack_trace", string(debug.Stack()),
				)
			}
		}()
		bgCtx := context.Background() // detached — request context may already be cancelled
		// TPM correction using extracted values — rc is no longer accessed.
		if d.tpmCorrector != nil {
			d.tpmCorrector.CorrectValues(bgCtx, estimatedTotal, totalTokens, rateLimitReservations, requestID, clientRequestID)
		}
		// Record token usage metrics
		if d.metrics != nil && (inputTokens > 0 || outputTokens > 0) && providerID != "" {
			d.metrics.RecordTokenUsage(providerID, inputTokens, outputTokens)
		}
		// Idempotency cache management
		if d.idemRedis != nil && idemKey != "" {
			if statusOK && len(responseBody) > 0 {
				// Success: store response for replay with body hash prefix for conflict detection
				prefix := "done:" + idemBodyHash + ":"
				val := make([]byte, len(prefix)+len(responseBody))
				copy(val, prefix)
				copy(val[len(prefix):], responseBody)
				d.idemRedis.Set(bgCtx, idemKey, string(val), 86400)
			} else if !statusOK {
				// Failure: clear "processing:" marker so client can retry
				d.idemRedis.Set(bgCtx, idemKey, "", 1) // TTL 1s = effectively delete
			}
		}
	}

	// Bounded-concurrency execution via the post-process worker pool.
	// Pool full / unwired → run inline so the work still happens; the
	// bounded-concurrency property is the only thing we lose, not
	// correctness. (Inline run is back-of-the-line for the request handler;
	// in production the pool is always wired up and this path should be
	// rarely hit.)
	if d.postProcessPool == nil || !d.postProcessPool.Submit(task, requestID, clientRequestID, keyID) {
		task()
	}
}

func (d *Dispatcher) emitDecision(rc *model.RequestContext, stage, component, result, detail string, priority model.EventPriority, attrs map[string]any) {
	observe.RecordDecision(rc, stage, component, result, detail, priority, attrs)
}

// enforceResponsesContract is the post-planner gate for the OpenAI
// Responses API. With multi-binding providers (PR-22AN), the inbound
// /v1/responses path can resolve to either:
//
//	api_type=openai_responses → Native passthrough
//	any other api_type        → Compatible (stateless subset only)
//
// A non-native binding cannot honor upstream Responses state fields such as
// previous_response_id and truncation:auto. The responses_to_chat bridge admits
// store as a gateway-side hint and truncation:disabled as the OpenAI no-op;
// plain Compatible mode still treats store as requiring native state.
// Gateway rejects 400 rather than silently stripping replay/auto-truncation:
// silent strip leaves the client thinking the server resumed prior turn state
// when it didn't.
//
// Sticky-key session affinity (PR-22S.4) is unaffected: it reads
// rc.Hints.PreviousResponseID (decoder-populated) in planner.Plan to
// collapse the candidate list to the prior upstream. When affinity lands
// the request back on an openai_responses-binding provider, this gate
// passes; if affinity routes to a Compatible-only provider, 400 surfaces
// the misconfiguration rather than masking it.
//
// PR-RM-A (2026-05-26): mode-setting side-effect REMOVED. rc.ResponsesMode
// is now driven by plan.ResponsesMode and refreshed per-attempt in the
// executor (PR-RM-B). This function only does:
//  1. Initial rc.ResponsesMode seed from plan (covers dispatch-time code
//     that runs BEFORE the first executor attempt — e.g. responder
//     contract dispatch, observability snapshots).
//  2. Compatible × stateful-field validation (reject inbound 400).
//  3. DroppedBuiltinTools hint (Compatible-only, plans[0]-derived;
//     convert adapter on each attempt still emits per-attempt slog).
//
// Pre-PR-RM-A, this function wrote rc.ResponsesMode unconditionally,
// which became sticky across fallback attempts even when subsequent
// plans had different api_types (sniff_log 20260526T1044*: Native
// envelopes mixed with Compatible synthesised envelopes, no terminal
// response.completed). Mode is now per-plan; this stays as the inbound
// validation gate only.
// preferNativeForStatefulResponses implements the design §15.3/§23.8
// native-over-compatible preference for Responses requests that carry upstream
// state or server-side tools. If the candidate list contains at least one Native
// (openai_responses) plan, the Compatible plans are dropped so the executor
// only ever attempts Native — a Compatible upstream is never contacted.
//
// Returns the input unchanged when:
//   - the request is not stateful (stateless Responses may use Compatible
//     synthesis), or
//   - there is no Native candidate (the caller then surfaces the deterministic
//     responses_native_required 400 via enforceResponsesContract).
func preferNativeForStatefulResponses(rc *model.RequestContext, plans []model.AttemptPlan) []model.AttemptPlan {
	if len(plans) <= 1 {
		return plans
	}
	// G6 raw-first: decoder-registered FeatureInventory marks join stateful
	// fields / builtin tools as a native-preference trigger — a compatible
	// plans[0] would deterministically 4xx on the marks while a native
	// candidate could serve the request verbatim.
	if len(statefulFieldsPresent(rc.Std)) == 0 && len(rc.Hints.BuiltinTools) == 0 && rc.FeatureInventory.Empty() {
		return plans
	}
	native := make([]model.AttemptPlan, 0, len(plans))
	for _, p := range plans {
		if p.ResponsesMode == model.ResponsesModeNativePassthrough {
			native = append(native, p)
		}
	}
	if len(native) == 0 {
		return plans
	}
	if len(native) != len(plans) {
		rc.AddDecisionStep("dispatch", "responses_contract", "stateful_native_preferred",
			"pass",
			"dropped compatible bindings in favor of native for stateful Responses request",
			model.EventPriorityNormal, map[string]any{
				"native_plan_count": len(native),
				"total_plan_count":  len(plans),
			})
	}
	return native
}

func enforceResponsesContract(rc *model.RequestContext, plan model.AttemptPlan) *model.APIError {
	// Seed rc.ResponsesMode for code that runs before the executor loop
	// (responder.go contract dispatch, dispatch-stage observability). The
	// executor refreshes this value per-attempt from plan.ResponsesMode
	// — so cross-binding fallback no longer carries the wrong mode.
	rc.ResponsesMode = plan.ResponsesMode

	if plan.ResponsesMode == model.ResponsesModeNativePassthrough {
		return nil
	}
	// G6 R8: input assembly merged into responsesadmit.InputFromContext —
	// the same single source the planner candidate gate consumes.
	admissionInput := responsesadmit.InputFromContext(rc, responseBridgeForPlan(plan))
	admission := responsesadmit.Decide(admissionInput)
	// G6 raw-first: a final-selected bridge/compatible plan cannot carry a
	// decoder-registered item outside the bridge vocabulary. Deterministic
	// 4xx reusing the LEGACY decode-time error bytes (code/param/message) —
	// the reject moved from decode to post-planner without changing what
	// the client sees (design §2.4/R5). Checked before the builtin-tools /
	// stateful branches to preserve the legacy ordering (the decode-time
	// item reject fired before any dispatch-stage 4xx could).
	if len(admission.UnsupportedItems) > 0 {
		mark := admission.UnsupportedItems[0]
		attrs := map[string]any{
			"unsupported_item_types": rc.FeatureInventory.Values(model.FeatureKindResponsesItem),
			"param":                  mark.ResponsesItemErrorParam(),
			"resolved_api_type":      plan.ResolvedApiType,
			"provider_id":            plan.ProviderID,
		}
		addResponsesPlanDecisionAttrs(attrs, plan)
		rc.AddDecisionStep("dispatch", "responses_contract", "responses_item_rejected",
			"reject",
			"Responses input item type outside the bridge vocabulary requires api_type=openai_responses binding",
			model.EventPriorityCritical, attrs)
		return model.UnsupportedResponsesItemTypeErrorFromMark(mark).WithRequestID(rc.RequestID)
	}
	// Plain Compatible mode + server-side builtin tools still rejects. The
	// explicit responses_to_chat bridge is different: responsesadmit.Decide
	// admits builtin tools and the convert path records the actual drop.
	if admission.HasUnsupportedFeature(responsesadmit.FeatureBuiltinTools) {
		// Mirror onto DroppedBuiltinTools so the decision step / response
		// surface still record what was rejected (response header /
		// observability paths read DroppedBuiltinTools, not BuiltinTools).
		rc.Hints.DroppedBuiltinTools = append(rc.Hints.DroppedBuiltinTools[:0], rc.Hints.BuiltinTools...)
		attrs := map[string]any{
			"rejected_tools":    append([]string(nil), rc.Hints.BuiltinTools...),
			"resolved_api_type": plan.ResolvedApiType,
			"provider_id":       plan.ProviderID,
		}
		addResponsesPlanDecisionAttrs(attrs, plan)
		rc.AddDecisionStep("dispatch", "responses_contract", "compatible_builtin_tools_rejected",
			"reject",
			"server-side Responses builtin tools require api_type=openai_responses binding",
			model.EventPriorityCritical, attrs)
		return model.ErrResponsesBuiltinToolsNotSupported.WithRequestID(rc.RequestID)
	}

	dropped := statefulFieldsRejectedForMode(admissionInput)
	if len(dropped) == 0 {
		if len(admission.UnsupportedFeatures) == 0 {
			return nil
		}
		attrs := map[string]any{
			"unsupported_features": admission.UnsupportedFeatures,
			"resolved_api_type":    plan.ResolvedApiType,
			"provider_id":          plan.ProviderID,
		}
		addResponsesPlanDecisionAttrs(attrs, plan)
		rc.AddDecisionStep("dispatch", "responses_contract", "compatible_responses_feature_rejected",
			"reject",
			"requested Responses feature is outside the admitted bridge subset",
			model.EventPriorityCritical, attrs)
		return model.ErrResponsesUnsupportedFeature.WithRequestID(rc.RequestID)
	}
	// Emit a high-priority decision step listing the rejected fields so
	// SRE dashboards / RCA can answer "which clients are routing stateful
	// Responses calls to non-Native bindings?" without parsing payloads.
	attrs := map[string]any{
		"rejected_fields":   dropped,
		"resolved_api_type": plan.ResolvedApiType,
		"provider_id":       plan.ProviderID,
	}
	addResponsesPlanDecisionAttrs(attrs, plan)
	rc.AddDecisionStep("dispatch", "responses_contract", "compatible_stateful_rejected",
		"reject",
		"stateful Responses fields require api_type=openai_responses binding",
		model.EventPriorityCritical, attrs)
	return model.ErrResponsesNativeRequired.WithRequestID(rc.RequestID)
}

func responseBridgeForPlan(plan model.AttemptPlan) string {
	if plan.OutboundSpec == nil {
		return ""
	}
	return plan.OutboundSpec.Bridge
}

func addResponsesPlanDecisionAttrs(attrs map[string]any, plan model.AttemptPlan) {
	if attrs == nil {
		return
	}
	attrs["responses_mode"] = plan.ResponsesMode
	if plan.OutboundSpec == nil {
		return
	}
	attrs["response_bridge"] = plan.OutboundSpec.Bridge
	attrs["translator"] = plan.OutboundSpec.TranslatorKey
}

// statefulFieldsPresent returns the names of stateful Responses fields
// the request carries — the fields that require server-side conversation
// state on the upstream. Reasoning is intentionally NOT here: reasoning_effort
// is supported by chat completions too, so Compatible bindings can honor it
// (or upstream ignores it gracefully). Order is fixed (presence-order in
// the StandardRequest struct) so dashboards can rely on a stable list for
// grouping.
func statefulFieldsPresent(std *model.StandardRequest) []string {
	if std == nil {
		return nil
	}
	var out []string
	if std.PreviousResponseID != "" {
		out = append(out, "previous_response_id")
	}
	if std.Store != nil {
		out = append(out, "store")
	}
	if std.Truncation != "" {
		out = append(out, "truncation")
	}
	return out
}

func statefulFieldsRejectedForMode(input responsesadmit.Input) []string {
	return responsesadmit.Decide(input).RejectedFields
}

func providerIDs(plans []model.AttemptPlan) []string {
	if len(plans) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(plans))
	out := make([]string, 0, len(plans))
	for _, plan := range plans {
		if _, ok := seen[plan.ProviderID]; ok {
			continue
		}
		seen[plan.ProviderID] = struct{}{}
		out = append(out, plan.ProviderID)
	}
	return out
}

func plannerRetryAfterSecs(pe *routing.PlannerError, fallback int) int {
	if pe == nil {
		return fallback
	}
	for _, key := range []string{"retry_after_sec", "cooling_remaining_sec"} {
		switch v := pe.Attrs[key].(type) {
		case int:
			if v > 0 {
				return v
			}
		case int64:
			if v > 0 && uint64(v) <= uint64(^uint(0)>>1) {
				return int(v)
			}
		case float64:
			if v > 0 && v <= float64(^uint(0)>>1) {
				return int(v)
			}
		}
	}
	return fallback
}
