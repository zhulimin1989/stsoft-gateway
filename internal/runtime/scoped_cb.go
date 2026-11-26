package runtime

import (
	"strings"
	"sync"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// Default CBConfig per scope layer — coarser layers have higher thresholds and longer recovery.
// PR-22AP: QuarantineDuration defaults to 30s across all layers so a transient
// 401 / auth blip doesn't permanently kill a key. SRE can extend per-layer via
// yaml `quarantine_duration_ms` for keys that truly should stay locked longer.
// PR-22AS: MirrorTTLBase + MirrorTTLMaxMultiplier drive the Redis-mirror per-key
// TTL with exponential backoff. Defaults sized slightly larger than OpenDuration
// per layer so the mirror outlives the in-memory state during cross-node sync;
// max multiplier 32 caps the worst-case backoff at base*32 (16min at keyRoute).
var (
	defaultKeyRouteCfg = CBConfig{
		Window: 10, FailThreshold: 5, MinRequests: 5,
		RecoveryCount: 3, OpenDuration: 30 * time.Second, ProbeLimit: 1,
		QuarantineDuration:     30 * time.Second,
		MirrorTTLBase:          60 * time.Second,
		MirrorTTLMaxMultiplier: 32,
	}
	defaultProviderModelCfg = CBConfig{
		Window: 30, FailThreshold: 10, MinRequests: 10,
		RecoveryCount: 3, OpenDuration: 120 * time.Second, ProbeLimit: 2,
		QuarantineDuration:     30 * time.Second,
		MirrorTTLBase:          300 * time.Second,
		MirrorTTLMaxMultiplier: 16,
	}
	defaultProviderEndptCfg = CBConfig{
		Window: 40, FailThreshold: 12, MinRequests: 12,
		RecoveryCount: 3, OpenDuration: 300 * time.Second, ProbeLimit: 3,
		QuarantineDuration:     30 * time.Second,
		MirrorTTLBase:          600 * time.Second,
		MirrorTTLMaxMultiplier: 8,
	}
)

// Default promotion thresholds — 2 means two sibling Open key-routes (or
// provider-models) under the same parent scope must be open before the
// parent layer is promoted to Open. Chosen so a single bad key doesn't
// cascade and lock out healthy siblings, but two simultaneous failures
// (statistically signalling a real upper-layer issue) DO escalate.
//
// PR-22AU+AW+AY: the accountModel tier was removed; promotion now jumps
// keyRoute → providerModel directly.
//
// Bug this prevents: production yaml deployments that forget to set the
// Promote* fields — previously they defaulted to 0 which silently disabled
// cascade entirely. Multi-layer escalation never fired.
const (
	defaultPromoteToProviderModel = 2
	defaultPromoteToProviderEndpt = 2
)

// ScopedCBConfig holds promotion thresholds and optional per-layer CBConfig overrides.
type ScopedCBConfig struct {
	PromoteToProviderModel int // number of Open key-routes under same provider-model to trigger promotion
	PromoteToProviderEndpt int // number of Open provider-models under same provider-endpoint to trigger promotion

	// Optional per-layer overrides (zero value = use defaults above)
	KeyRoute      CBConfig
	ProviderModel CBConfig
	ProviderEndpt CBConfig
}

// ScopedCB aggregates three CBTracker layers with automatic upward promotion.
// PR-22AU+AW+AY: the accountModel tier was removed.
type ScopedCB struct {
	keyRoute      *CBTracker
	providerModel *CBTracker
	providerEndpt *CBTracker
	cfg           ScopedCBConfig
	remoteMu      sync.Mutex
	remoteTracked map[string]map[string]struct{}
	// lastFailMu / lastFail record the most recent upstream failure that
	// drove a CB-state transition (RecordFailure / Quarantine). Indexed
	// by "scope|scopeKey" — scope ∈ {kr,pm,pe}, scopeKey is the same
	// string the tracker uses. Purpose: when planner skips a key because
	// `IsKeyHealthy=false`, we want operators to see the upstream status
	// + error class that opened the CB, not just `key_route_cb_open`.
	// Best-effort only — the entry may outlive CB closure (no GC tied to
	// state transitions), and cross-instance traffic (instance B reads
	// the CB-open mirror from Redis without ever observing the failure
	// itself) sees an empty evidence map; ops should grep all instances.
	lastFailMu sync.RWMutex
	lastFail   map[string]*CBLastFailure
}

// CBLastFailure is the diagnostic snapshot the CB layer keeps about why
// a specific scope key was last marked unhealthy. Surfaced by
// KeyHealthEvidence / LastFailure for planner + dispatch + admindebug.
//
// Fields are all best-effort: the instance that recorded the failure
// fills what it could observe; remote instances see zero values when
// they read the mirror without having driven the failure themselves.
type CBLastFailure struct {
	At              time.Time
	Scope           string // "kr" / "pm" / "pe"
	ScopeKey        string
	ProviderID      string
	KeyID           string
	Model           string
	BaseURL         string
	ResolvedAPIType string
	UpstreamStatus  int    // upstream HTTP status when observable
	UpstreamErr     string // truncated err string (max ~200 chars)
	ErrorClass      string // model.ErrClass* string form
	NormalizedCode  string // upstream normalized error code when available
	// RequestID / ClientRequestID — the request that drove this failure.
	// Required so cb_transition_open slog (fired async from rc) can still
	// be grep'd against an individual request. Empty for the legacy
	// no-rc test path (RecordResult without context).
	RequestID       string
	ClientRequestID string
}

// ScopedProbeLease tracks the half-open probe slots acquired for one attempt.
// Closed scopes do not consume slots and therefore remain false here.
type ScopedProbeLease struct {
	keyRoute      bool
	providerModel bool
	providerEndpt bool
}

// NewScopedCB creates a ScopedCB with four tracker layers configured from cfg.
// Per-layer overrides merge with defaults at the field level: any zero field
// in cfg.<layer> falls back to the corresponding default. This lets callers
// shorten OpenDuration alone (common in dev) without restating every field.
func NewScopedCB(cfg ScopedCBConfig) *ScopedCB {
	krCfg := mergeCBConfig(cfg.KeyRoute, defaultKeyRouteCfg)
	pmCfg := mergeCBConfig(cfg.ProviderModel, defaultProviderModelCfg)
	peCfg := mergeCBConfig(cfg.ProviderEndpt, defaultProviderEndptCfg)
	// Promotion defaults — caller's explicit value takes precedence.
	if cfg.PromoteToProviderModel <= 0 {
		cfg.PromoteToProviderModel = defaultPromoteToProviderModel
	}
	if cfg.PromoteToProviderEndpt <= 0 {
		cfg.PromoteToProviderEndpt = defaultPromoteToProviderEndpt
	}
	return &ScopedCB{
		keyRoute:      NewCBTracker("kr", krCfg),
		providerModel: NewCBTracker("pm", pmCfg),
		providerEndpt: NewCBTracker("pe", peCfg),
		cfg:           cfg,
		remoteTracked: map[string]map[string]struct{}{
			"kr": make(map[string]struct{}),
			"pm": make(map[string]struct{}),
			"pe": make(map[string]struct{}),
		},
		lastFail: make(map[string]*CBLastFailure),
	}
}

func lastFailMapKey(scope, scopeKey string) string {
	return scope + "|" + scopeKey
}

// recordLastFailure persists a diagnostic snapshot of the upstream failure
// that drove a CB transition. Called from applyClass after every branch
// that records a failure (RecordFailure or Quarantine). Successful results
// do NOT clear an existing entry on purpose — once a key has tripped, the
// "last failure" stays as forensic evidence until a fresh failure
// overwrites it, even after the CB recovers.
func (cb *ScopedCB) recordLastFailure(scope, scopeKey string, plan model.AttemptPlan, result *model.UpstreamResult, class model.ErrorClass, rc *model.RequestContext) {
	if cb == nil || scopeKey == "" {
		return
	}
	snap := &CBLastFailure{
		At:              time.Now(),
		Scope:           scope,
		ScopeKey:        scopeKey,
		ProviderID:      plan.ProviderID,
		KeyID:           plan.KeyID,
		Model:           plan.LogicalModel,
		BaseURL:         plan.EffectiveBaseURL(),
		ResolvedAPIType: plan.ResolvedApiType,
		ErrorClass:      string(class),
	}
	if rc != nil {
		snap.RequestID = rc.RequestID
		snap.ClientRequestID = rc.ClientRequestID
	}
	if result != nil {
		snap.UpstreamStatus = result.StatusCode
		if result.Error != nil {
			msg := result.Error.Error()
			if len(msg) > 200 {
				msg = msg[:200] + "...[truncated]"
			}
			snap.UpstreamErr = msg
		}
		if result.Normalized != nil {
			snap.NormalizedCode = result.Normalized.ProviderCode
		}
	}
	cb.lastFailMu.Lock()
	cb.lastFail[lastFailMapKey(scope, scopeKey)] = snap
	cb.lastFailMu.Unlock()
}

// LastFailure returns the most recent diagnostic snapshot for (scope,
// scopeKey). ok=false when no failure has been recorded on this instance.
// scope ∈ {"kr","pm","pe"}; scopeKey is the same string returned by
// KeyRouteScope / ProviderModelScope / ProviderEndptScope.
func (cb *ScopedCB) LastFailure(scope, scopeKey string) (CBLastFailure, bool) {
	if cb == nil {
		return CBLastFailure{}, false
	}
	cb.lastFailMu.RLock()
	v, ok := cb.lastFail[lastFailMapKey(scope, scopeKey)]
	cb.lastFailMu.RUnlock()
	if !ok || v == nil {
		return CBLastFailure{}, false
	}
	return *v, true
}

// KeyHealthEvidence flattens the per-key CB diagnostic snapshot into the
// attrs map shape planner / dispatch expect. Called from planner's
// CB-skip path so the rejection reason becomes "key_route_cb_open BECAUSE
// upstream returned 502 with err 'connection reset' 47s ago". Empty map
// (not nil) when no snapshot is on this instance — distinguish absent
// evidence from "no evidence wanted" so dispatch can still log a stub.
func (cb *ScopedCB) KeyHealthEvidence(route model.ModelRoute, key model.PoolKey) map[string]any {
	out := map[string]any{}
	if cb == nil {
		return out
	}
	// Mirror KeyRouteScope's composition (cb-side keys use BaseURL not
	// ResolvedBaseURL — see attempt.go EffectiveBaseURL comment).
	scopeKey := "kr:" + route.ProviderID + ":" + key.ID + ":" + route.BaseURL + ":" + route.UpstreamName
	snap, ok := cb.LastFailure("kr", scopeKey)
	if !ok {
		out["evidence_source"] = "cb_lookup_no_local_snapshot"
		return out
	}
	out["evidence_source"] = "cb_last_failure"
	out["cb_scope"] = "key_route" // kr | provider_model | provider_endpoint
	out["cb_last_failure_at"] = snap.At.UTC().Format(time.RFC3339Nano)
	out["cb_last_failure_age_sec"] = int(time.Since(snap.At).Seconds())
	out["cb_last_provider_id"] = snap.ProviderID
	out["cb_last_key_id"] = snap.KeyID
	out["cb_last_model"] = snap.Model
	if snap.BaseURL != "" {
		out["cb_last_base_url"] = snap.BaseURL
	}
	if snap.ResolvedAPIType != "" {
		out["cb_last_api_type"] = snap.ResolvedAPIType
	}
	if snap.UpstreamStatus != 0 {
		out["cb_last_upstream_status"] = snap.UpstreamStatus
	}
	if snap.UpstreamErr != "" {
		out["cb_last_upstream_err"] = snap.UpstreamErr
	}
	if snap.ErrorClass != "" {
		out["cb_last_error_class"] = snap.ErrorClass
	}
	if snap.NormalizedCode != "" {
		out["cb_last_normalized_code"] = snap.NormalizedCode
	}
	if snap.RequestID != "" {
		out["cb_last_request_id"] = snap.RequestID
	}
	if snap.ClientRequestID != "" {
		out["cb_last_client_request_id"] = snap.ClientRequestID
	}
	return out
}

// SetTransitionCallback registers a callback fired on every local state transition
// across all four layers. Wire this to Redis + PubSub in wire_dispatch.go.
//
// PR-22AS: signature carries the effective per-entry Redis-mirror TTL.
// newState=Closed → ttl=0 means "DEL the mirror key".
// newState=Open/HalfOpen → ttl = exponentially backed-off base, write SET EX.
func (cb *ScopedCB) SetTransitionCallback(fn func(scope, key string, old, new CircuitState, ttl time.Duration)) {
	cb.keyRoute.SetTransitionFunc(fn)
	cb.providerModel.SetTransitionFunc(fn)
	cb.providerEndpt.SetTransitionFunc(fn)
}

// EffectiveMirrorTTL exposes the per-layer TTL helper to non-callback callers
// (admindebug snapshot, probe). Returns 0 when scope unknown or entry healthy.
func (cb *ScopedCB) EffectiveMirrorTTL(scope, key string) time.Duration {
	switch scope {
	case "kr":
		return cb.keyRoute.EffectiveMirrorTTL(key)
	case "pm":
		return cb.providerModel.EffectiveMirrorTTL(key)
	case "pe":
		return cb.providerEndpt.EffectiveMirrorTTL(key)
	}
	return 0
}

// RecordResult classifies the upstream result and records it in the appropriate CB layer(s).
//
// Uses model.ClassifyError (12-class taxonomy after PR-22AU+AW+AY removed
// the account-scoped classes) so the same classification drives both
// fallback decisions (dispatch.executor) and CB transitions.
//
// Per-class CB action:
//
//   - ErrClassNone                  → RecordSuccess(keyRoute)
//   - ErrClassAuthInvalidKey         → Quarantine(keyRoute)   (this key bad)
//   - ErrClassRateLimitKey           → no-op (rate limit, not breakage)
//   - ErrClassRateLimitProvider      → RecordFailure(providerModel)
//   - ErrClassTransientServer/Network → RecordFailure(keyRoute) + promote check
//   - ErrClassModelUnavailable        → no-op (fallback domain, not CB)
//   - ErrClassContextExceeded         → no-op (request-specific)
//   - ErrClassTerminal*               → no-op (request-specific)
//   - ErrClassStreamMidAbort          → no-op (response already on wire)
func (cb *ScopedCB) RecordResult(plan model.AttemptPlan, result *model.UpstreamResult) {
	class := model.ClassifyError(result, nil)
	cb.applyClassWithResult(plan, class, result, nil)
}

// RecordResultWithContext is the RC-aware variant — passes rc.DisconnectStage
// into ClassifyError so stream mid-abort is detected even when transport
// records res.Streamed=false. Prefer this in dispatch.executor; the
// no-rc variant remains for tests / legacy callers.
func (cb *ScopedCB) RecordResultWithContext(plan model.AttemptPlan, result *model.UpstreamResult, rc *model.RequestContext) {
	class := model.ClassifyError(result, rc)
	cb.applyClassWithResult(plan, class, result, rc)
}

func (cb *ScopedCB) applyClassWithResult(plan model.AttemptPlan, class model.ErrorClass, result *model.UpstreamResult, rc *model.RequestContext) {
	switch class {
	case model.ErrClassNone:
		cb.keyRoute.RecordSuccess(KeyRouteScope(plan))

	case model.ErrClassAuthInvalidKey:
		// Bad key — quarantine indefinitely until SRE rotates / re-enables.
		// Doesn't promote on its own; sibling keys stay healthy.
		// Post PR-22AU+AW+AY this also subsumes the old AuthAccountDisabled
		// path: every 401/403 lands here.
		// IMPORTANT — recordLastFailure BEFORE Quarantine. Quarantine's
		// state transition fires SetTransitionCallback which reads
		// LastFailure to populate the cb_transition_open slog; if we
		// recorded AFTER, the callback would see the previous snapshot
		// and the transition log shows stale evidence for the NEW failure.
		cb.recordLastFailure("kr", KeyRouteScope(plan), plan, result, class, rc)
		cb.keyRoute.Quarantine(KeyRouteScope(plan))

	case model.ErrClassRateLimitKey:
		// 429 on this specific key means "too fast", not "broken". Key
		// cooling owns it; counting it here as well made a burst of 429s
		// open the key-route breaker and reject locally with 503 even
		// though the upstream would accept again as soon as its window
		// reset. The breaker only tracks availability failures.

	case model.ErrClassRateLimitProvider:
		// Provider-wide quota exhaustion — open the providerModel layer.
		// Post PR-22AU+AW+AY this also subsumes the old RateLimitAccount
		// path: org/account-scoped throttles all roll up to provider.
		cb.recordLastFailure("pm", ProviderModelScope(plan), plan, result, class, rc)
		cb.providerModel.RecordFailure(ProviderModelScope(plan))

	case model.ErrClassTransientServer, model.ErrClassTransientNetwork:
		// 5xx / network — classic availability failure. Same as old
		// errAvailability path.
		cb.recordLastFailure("kr", KeyRouteScope(plan), plan, result, class, rc)
		cb.keyRoute.RecordFailure(KeyRouteScope(plan))
		cb.maybePromote(plan)

	case model.ErrClassModelUnavailable,
		model.ErrClassContextExceeded,
		model.ErrClassTerminalClient,
		model.ErrClassTerminalContent,
		model.ErrClassTerminalBudget,
		model.ErrClassStreamMidAbort:
		// Request-specific or post-headers — not a circuit-breaker signal.
	}
}

// HandleResult records the key-route outcome and then completes any probe
// bookkeeping for higher-scope half-open breakers.
func (cb *ScopedCB) HandleResult(plan model.AttemptPlan, result *model.UpstreamResult, lease *ScopedProbeLease) {
	cb.HandleResultWithContext(plan, result, lease, nil)
}

// HandleResultWithContext is the RC-aware variant — passes rc.DisconnectStage
// into ClassifyError so stream mid-abort is correctly identified regardless
// of res.Streamed bookkeeping.
func (cb *ScopedCB) HandleResultWithContext(plan model.AttemptPlan, result *model.UpstreamResult, lease *ScopedProbeLease, rc *model.RequestContext) {
	cb.RecordResultWithContext(plan, result, rc)
	if lease == nil {
		return
	}

	class := model.ClassifyError(result, rc)
	switch class {
	case model.ErrClassNone:
		lease.recordUpperSuccess(cb, plan)
	case model.ErrClassTransientServer, model.ErrClassTransientNetwork:
		// Availability failure: feed upper layers the same outcome.
		lease.recordUpperFailure(cb, plan)
	case model.ErrClassRateLimitKey:
		// Single-key 429 is neutral for every layer (see applyClassWithResult):
		// release all probe slots, including key-route, so a half-open probe
		// that got throttled does not leave the breaker stuck.
		lease.Release(cb, plan)
	case model.ErrClassRateLimitProvider:
		// Provider 429: providerModel got the failure record already;
		// charge providerEndpt too if probing, release the key-route slot.
		if lease.providerEndpt {
			cb.providerEndpt.RecordFailure(ProviderEndptScope(plan))
		}
		if lease.keyRoute {
			cb.keyRoute.ReleaseProbe(KeyRouteScope(plan))
		}
		if lease.providerModel {
			cb.providerModel.ReleaseProbe(ProviderModelScope(plan))
		}
	case model.ErrClassAuthInvalidKey:
		// Key quarantined in applyClass; upper layers just release probes.
		lease.releaseUpper(cb, plan)
	default:
		// Terminal / request-specific / stream mid-abort: release everything,
		// don't charge any layer.
		lease.Release(cb, plan)
	}
}

// TryAcquireProbe checks whether a key-route probe request may proceed.
// Kept for tests and narrow callers; the executor should prefer TryAcquireProbes.
func (cb *ScopedCB) TryAcquireProbe(plan model.AttemptPlan) bool {
	return cb.keyRoute.TryAcquireProbe(KeyRouteScope(plan))
}

// ReleaseProbe releases a key-route probe slot.
// Kept for tests and narrow callers; the executor should prefer ScopedProbeLease.Release.
func (cb *ScopedCB) ReleaseProbe(plan model.AttemptPlan) {
	cb.keyRoute.ReleaseProbe(KeyRouteScope(plan))
}

// TryAcquireProbes checks all four scope layers for plan and acquires probe
// slots only on layers currently in HalfOpen. Open layers are advanced by the
// normal IsHealthy cooldown path before the attempt; if any layer still
// rejects the plan or has already consumed its half-open budget, the lease is
// released and ok=false is returned.
func (cb *ScopedCB) TryAcquireProbes(plan model.AttemptPlan) (*ScopedProbeLease, bool) {
	lease, _, ok := cb.tryAcquireProbesWithLayer(plan)
	return lease, ok
}

// TryAcquireProbesWithLayer is the diagnostic variant — when ok=false the
// returned `rejectedLayer` names which layer rejected ("kr" / "pm" / "pe"
// or "" if unknown). Used by the executor to surface
// "circuit_breaker_probe scope=<layer>" in the dispatch decision event so
// operators can tell at a glance which tier of the breaker is hot.
func (cb *ScopedCB) TryAcquireProbesWithLayer(plan model.AttemptPlan) (*ScopedProbeLease, string, bool) {
	return cb.tryAcquireProbesWithLayer(plan)
}

func (cb *ScopedCB) tryAcquireProbesWithLayer(plan model.AttemptPlan) (*ScopedProbeLease, string, bool) {
	lease := &ScopedProbeLease{}
	if ok := lease.acquireTracker(cb.providerEndpt, ProviderEndptScope(plan), &lease.providerEndpt); !ok {
		return nil, "pe", false
	}
	if ok := lease.acquireTracker(cb.providerModel, ProviderModelScope(plan), &lease.providerModel); !ok {
		lease.Release(cb, plan)
		return nil, "pm", false
	}
	if ok := lease.acquireTracker(cb.keyRoute, KeyRouteScope(plan), &lease.keyRoute); !ok {
		lease.Release(cb, plan)
		return nil, "kr", false
	}
	return lease, "", true
}

// IsRouteHealthy returns false if the provider-model or provider-endpoint layer is Open.
// Implements routing.ScopedHealthChecker. Called by ScopedHealthFilter.Filter().
func (cb *ScopedCB) IsRouteHealthy(r model.ModelRoute) bool {
	p := model.AttemptPlan{ProviderID: r.ProviderID, BaseURL: r.BaseURL, UpstreamModel: r.UpstreamName}
	return cb.providerModel.IsHealthy(ProviderModelScope(p)) &&
		cb.providerEndpt.IsHealthy(ProviderEndptScope(p))
}

// IsKeyHealthy returns false if the key-route layer is Open.
// Implements routing.ScopedHealthChecker. Called by DefaultPlanner's key-selection loop.
// PR-22AU+AW+AY: accountModel layer removed; only keyRoute is checked here.
func (cb *ScopedCB) IsKeyHealthy(r model.ModelRoute, k model.PoolKey) bool {
	plan := model.AttemptPlan{
		ProviderID:    r.ProviderID,
		KeyID:         k.ID,
		BaseURL:       r.BaseURL,
		UpstreamModel: r.UpstreamName,
	}
	return cb.keyRoute.IsHealthy(KeyRouteScope(plan))
}

// SetStateFromRemote routes a cross-node sync event to the correct tracker layer.
func (cb *ScopedCB) SetStateFromRemote(scope, key string, state CircuitState) {
	switch scope {
	case "kr":
		cb.keyRoute.SetStateFromRemote(key, state)
	case "pm":
		cb.providerModel.SetStateFromRemote(key, state)
	case "pe":
		cb.providerEndpt.SetStateFromRemote(key, state)
	}
}

// ApplyTrackedRemoteState updates one remote-sourced scope state and records it
// in the current remote baseline so later snapshot replays can close keys that
// disappeared from Redis.
func (cb *ScopedCB) ApplyTrackedRemoteState(scope, key string, state CircuitState) {
	cb.SetStateFromRemote(scope, key, state)
	cb.remoteMu.Lock()
	defer cb.remoteMu.Unlock()
	if cb.remoteTracked == nil {
		cb.remoteTracked = make(map[string]map[string]struct{})
	}
	if cb.remoteTracked[scope] == nil {
		cb.remoteTracked[scope] = make(map[string]struct{})
	}
	cb.remoteTracked[scope][key] = struct{}{}
}

// ClearMissingTrackedRemoteStates closes tracked remote keys that were present
// in a previous snapshot but are absent from the new baseline.
func (cb *ScopedCB) ClearMissingTrackedRemoteStates(scope string, baseline map[string]struct{}) {
	cb.remoteMu.Lock()
	tracked := cb.remoteTracked[scope]
	if len(tracked) == 0 {
		cb.remoteMu.Unlock()
		return
	}

	var missing []string
	for key := range tracked {
		if _, ok := baseline[key]; ok {
			continue
		}
		missing = append(missing, key)
		delete(tracked, key)
	}
	cb.remoteMu.Unlock()

	for _, key := range missing {
		cb.SetStateFromRemote(scope, key, StateClosed)
	}
}

// SetKeyRouteTracker replaces the key-route CBTracker. Used in tests only.
func (cb *ScopedCB) SetKeyRouteTracker(t *CBTracker) {
	cb.keyRoute = t
}

// mergeCBConfig overlays override on top of dflt at the field level. Any
// zero-valued field in override is replaced with the same field from dflt.
func mergeCBConfig(override, dflt CBConfig) CBConfig {
	out := dflt
	if override.Window > 0 {
		out.Window = override.Window
	}
	if override.FailThreshold > 0 {
		out.FailThreshold = override.FailThreshold
	}
	if override.MinRequests > 0 {
		out.MinRequests = override.MinRequests
	}
	if override.RecoveryCount > 0 {
		out.RecoveryCount = override.RecoveryCount
	}
	if override.OpenDuration > 0 {
		out.OpenDuration = override.OpenDuration
	}
	if override.ProbeLimit > 0 {
		out.ProbeLimit = override.ProbeLimit
	}
	if override.QuarantineDuration > 0 {
		out.QuarantineDuration = override.QuarantineDuration
	}
	if override.MirrorTTLBase > 0 {
		out.MirrorTTLBase = override.MirrorTTLBase
	}
	if override.MirrorTTLMaxMultiplier > 0 {
		out.MirrorTTLMaxMultiplier = override.MirrorTTLMaxMultiplier
	}
	return out
}

// RemoveEntry routes an admin "remove this entry" request to the correct
// tracker layer. PR-22AR: generic escape hatch for any non-Closed entry —
// not just quarantined. Returns true when the entry existed and was removed.
func (cb *ScopedCB) RemoveEntry(scope, key string) bool {
	switch scope {
	case "kr":
		return cb.keyRoute.RemoveEntry(key)
	case "pm":
		return cb.providerModel.RemoveEntry(key)
	case "pe":
		return cb.providerEndpt.RemoveEntry(key)
	}
	return false
}

// Unquarantine routes an admin unquarantine request to the correct tracker
// layer. PR-22AP: SRE in-band recovery path for keys that were quarantined
// by an Auth* error class (previously the only escape was process restart
// or full Reset()). Scope value must match the CB layer label (`kr` / `am`
// / `pm` / `pe`). Returns true when the entry existed and was actually
// cleared; false otherwise (unknown scope, missing entry, not quarantined).
func (cb *ScopedCB) Unquarantine(scope, key string) bool {
	switch scope {
	case "kr":
		return cb.keyRoute.Unquarantine(key)
	case "pm":
		return cb.providerModel.Unquarantine(key)
	case "pe":
		return cb.providerEndpt.Unquarantine(key)
	}
	return false
}

// ScopedCBSnapshot is the aggregate view of all three layers, one slice
// per layer label. PR-22AQ: powers GET /admindebug/state/cb so the UI
// can render a "what's currently tripped" table without per-layer fetch.
// PR-22AU+AW+AY: AccountModel field removed alongside the layer itself.
type ScopedCBSnapshot struct {
	KeyRoute      []EntrySnapshot `json:"kr"`
	ProviderModel []EntrySnapshot `json:"pm"`
	ProviderEndpt []EntrySnapshot `json:"pe"`
}

// Snapshot returns the union of non-healthy entries across all three
// layers. Each layer's slice contains only entries that are quarantined
// or not StateClosed.
func (cb *ScopedCB) Snapshot() ScopedCBSnapshot {
	return ScopedCBSnapshot{
		KeyRoute:      cb.keyRoute.Snapshot(),
		ProviderModel: cb.providerModel.Snapshot(),
		ProviderEndpt: cb.providerEndpt.Snapshot(),
	}
}

// Reset clears all tracker state across every layer. Used by the CI/test
// reset endpoint to return CB state to "all closed/healthy".
func (cb *ScopedCB) Reset() {
	cb.keyRoute.Reset()
	cb.providerModel.Reset()
	cb.providerEndpt.Reset()
}

// --- Scope key constructors ---

// KeyRouteScope builds the key-route scope key from an AttemptPlan.
func KeyRouteScope(p model.AttemptPlan) string {
	return "kr:" + p.ProviderID + ":" + p.KeyID +
		":" + p.BaseURL + ":" + p.UpstreamModel
}

// ProviderModelScope builds the provider-model scope key from an AttemptPlan.
func ProviderModelScope(p model.AttemptPlan) string {
	return "pm:" + p.ProviderID + ":" + p.BaseURL + ":" + p.UpstreamModel
}

// ProviderEndptScope builds the provider-endpoint scope key from an AttemptPlan.
func ProviderEndptScope(p model.AttemptPlan) string {
	return "pe:" + p.ProviderID + ":" + p.BaseURL
}

func (l *ScopedProbeLease) acquireTracker(tracker *CBTracker, key string, acquired *bool) bool {
	if tracker == nil {
		return true
	}
	if !tracker.IsHealthy(key) {
		return false
	}
	if tracker.State(key) != StateHalfOpen {
		return true
	}
	if !tracker.TryAcquireProbe(key) {
		return false
	}
	*acquired = true
	return true
}

// Release frees every half-open probe slot captured in the lease.
func (l *ScopedProbeLease) Release(cb *ScopedCB, plan model.AttemptPlan) {
	if l == nil || cb == nil {
		return
	}
	if l.keyRoute {
		cb.keyRoute.ReleaseProbe(KeyRouteScope(plan))
	}
	l.releaseUpper(cb, plan)
}

func (l *ScopedProbeLease) releaseUpper(cb *ScopedCB, plan model.AttemptPlan) {
	if l == nil || cb == nil {
		return
	}
	if l.providerModel {
		cb.providerModel.ReleaseProbe(ProviderModelScope(plan))
	}
	if l.providerEndpt {
		cb.providerEndpt.ReleaseProbe(ProviderEndptScope(plan))
	}
}

func (l *ScopedProbeLease) recordUpperSuccess(cb *ScopedCB, plan model.AttemptPlan) {
	if l == nil || cb == nil {
		return
	}
	if l.providerModel {
		cb.providerModel.RecordSuccess(ProviderModelScope(plan))
	}
	if l.providerEndpt {
		cb.providerEndpt.RecordSuccess(ProviderEndptScope(plan))
	}
}

func (l *ScopedProbeLease) recordUpperFailure(cb *ScopedCB, plan model.AttemptPlan) {
	if l == nil || cb == nil {
		return
	}
	if l.providerModel {
		cb.providerModel.RecordFailure(ProviderModelScope(plan))
	}
	if l.providerEndpt {
		cb.providerEndpt.RecordFailure(ProviderEndptScope(plan))
	}
}

// sameProviderModelScope reports whether a key-route scope string belongs
// to the same (provider, base_url, upstream_model) cohort as the given plan.
// Used by maybePromote to count Open siblings under a provider-model.
func sameProviderModelScope(plan model.AttemptPlan, scope string) bool {
	parsed, ok := parseKeyRouteAttemptScope(scope)
	return ok &&
		parsed.ProviderID == plan.ProviderID &&
		parsed.BaseURL == plan.BaseURL &&
		parsed.UpstreamModel == plan.UpstreamModel
}

func sameProviderEndpointScope(plan model.AttemptPlan, scope string) bool {
	parsed, ok := parseProviderModelAttemptScope(scope)
	return ok &&
		parsed.ProviderID == plan.ProviderID &&
		parsed.BaseURL == plan.BaseURL
}

func parseKeyRouteAttemptScope(key string) (model.AttemptPlan, bool) {
	return parseScopeKey(key, "kr", 2)
}

func parseProviderModelAttemptScope(key string) (model.AttemptPlan, bool) {
	return parseScopeKey(key, "pm", 1)
}

func parseScopeKey(key, prefix string, leftFields int) (model.AttemptPlan, bool) {
	prefix = prefix + ":"
	if !strings.HasPrefix(key, prefix) {
		return model.AttemptPlan{}, false
	}
	rest := key[len(prefix):]

	fields := make([]string, 0, leftFields+2)
	for i := 0; i < leftFields; i++ {
		idx := strings.Index(rest, ":")
		if idx < 0 {
			return model.AttemptPlan{}, false
		}
		fields = append(fields, rest[:idx])
		rest = rest[idx+1:]
	}

	lastColon := strings.LastIndex(rest, ":")
	if lastColon < 0 {
		return model.AttemptPlan{}, false
	}
	baseURL := rest[:lastColon]
	upstreamModel := rest[lastColon+1:]
	if baseURL == "" || upstreamModel == "" {
		return model.AttemptPlan{}, false
	}

	plan := model.AttemptPlan{
		BaseURL:       baseURL,
		UpstreamModel: upstreamModel,
	}
	if len(fields) > 0 {
		plan.ProviderID = fields[0]
	}
	if len(fields) > 1 {
		plan.KeyID = fields[1]
	}
	return plan, true
}

// --- Error classification ---
//
// Removed: legacy errorClass enum (errSuccess / errAvailability / errPermission
// / errKeyInvalid / errRateLimit / errClientFault). RecordResult and
// HandleResult now drive off model.ClassifyError's 14-class taxonomy — see
// applyClass in this file for the per-class CB action mapping.

// --- Promotion logic ---

// maybePromote walks the two-step promotion ladder keyRoute → providerModel
// → providerEndpt. PR-22AU+AW+AY: the accountModel intermediate stage was
// retired; key-route Open count rolls up to providerModel directly.
func (cb *ScopedCB) maybePromote(plan model.AttemptPlan) {
	if cb.cfg.PromoteToProviderModel <= 0 {
		return
	}
	if cb.keyRoute.CountOpenMatching(func(scope string) bool {
		return sameProviderModelScope(plan, scope)
	}) >= cb.cfg.PromoteToProviderModel {
		cb.providerModel.ForceOpen(ProviderModelScope(plan))
		cb.maybePromoteAboveProviderModel(plan)
	}
}

func (cb *ScopedCB) maybePromoteAboveProviderModel(plan model.AttemptPlan) {
	if cb.cfg.PromoteToProviderEndpt <= 0 {
		return
	}
	if cb.providerModel.CountOpenMatching(func(scope string) bool {
		return sameProviderEndpointScope(plan, scope)
	}) >= cb.cfg.PromoteToProviderEndpt {
		cb.providerEndpt.ForceOpen(ProviderEndptScope(plan))
	}
}
