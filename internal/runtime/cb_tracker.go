package runtime

import (
	"log/slog"
	"strings"
	"sync"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
)

// CircuitState represents the circuit breaker state for a CBTracker entry.
type CircuitState int

const (
	StateClosed   CircuitState = iota // normal, allowing requests
	StateOpen                         // tripped, rejecting requests
	StateHalfOpen                     // probing, allowing limited requests
)

func (s CircuitState) String() string {
	switch s {
	case StateClosed:
		return "closed"
	case StateOpen:
		return "open"
	case StateHalfOpen:
		return "half_open"
	default:
		return "unknown"
	}
}

// CBConfig configures a CBTracker instance.
type CBConfig struct {
	Window        int
	FailThreshold int
	MinRequests   int
	RecoveryCount int
	OpenDuration  time.Duration
	ProbeLimit    int
	// QuarantineDuration is the TTL for a quarantined entry. PR-22AP:
	// previously Quarantine() permanently locked an entry until process
	// restart or Reset(), causing 401-once / transient upstream auth glitches
	// to permanently kill an otherwise-healthy key. With this set > 0, an
	// IsHealthy() call after the TTL elapses clears the quarantined flag
	// and transitions the entry to HalfOpen for a probe.  Zero preserves
	// the legacy permanent-quarantine behaviour (used by callers that
	// genuinely need permanent — none in current code paths).
	QuarantineDuration time.Duration
	// MirrorTTLBase + MirrorTTLMaxMultiplier drive the Redis-mirror per-key
	// TTL with exponential backoff (PR-22AS). The mirror lives at
	// gw:health:state:{scope}:{key} and is set/deleted in wire_dispatch.go
	// onTransition callback.
	//
	// Effective mirror TTL = MirrorTTLBase * min(2^(consecutiveOpens-1),
	// MirrorTTLMaxMultiplier).
	//
	//   consecutiveOpens = 1 → MirrorTTLBase           (first Open)
	//   consecutiveOpens = 2 → MirrorTTLBase * 2
	//   consecutiveOpens = N → MirrorTTLBase * 2^(N-1) capped at max
	//
	// Recovery (HalfOpen → Closed) resets consecutiveOpens=0 and triggers
	// Redis DEL of the mirror key.  Zero MirrorTTLBase falls back to
	// OpenDuration (preserves legacy "mirror with no TTL" behaviour iff the
	// callback wiring doesn't read MirrorTTLBase — see wire_dispatch.go).
	MirrorTTLBase          time.Duration
	MirrorTTLMaxMultiplier int
}

// CBTracker is a generic circuit breaker keyed by arbitrary string scope keys.
// It implements the same Closed→Open→HalfOpen→Closed state machine as HealthState,
// but is scope-agnostic: works for key-route, account-model, provider-model, etc.
type CBTracker struct {
	mu           sync.RWMutex
	entries      map[string]*cbEntry
	scope        string
	cfg          CBConfig
	clock        gwclock.Clock
	onTransition func(scope, key string, old, new CircuitState, ttl time.Duration)
}

type cbEntry struct {
	results      []bool
	index        int
	totalCount   int
	state        CircuitState
	lastChange   time.Time
	probeSuccess int
	activeProbes int
	quarantined  bool
	// consecutiveOpens counts how many times this entry has tripped to Open
	// (or been Quarantined) without an intervening recovery. Increments on
	// Closed→Open, HalfOpen→Open, Quarantine, ForceOpen.  Reset to 0 on
	// HalfOpen→Closed (probe successful) and on Unquarantine/RemoveEntry.
	// Used to compute exponentially backed-off Redis-mirror TTL — see
	// CBConfig.MirrorTTLBase docs (PR-22AS).
	consecutiveOpens int
	// openReason classifies WHY this entry is in Open state. Three values:
	//   "failure_threshold" — accumulated RecordFailure > FailThreshold
	//                          (results[] window has the matching count)
	//   "auth_quarantine"   — Quarantine() called (typically 401/403 from
	//                          upstream — see scoped_cb.go ErrClassAuthInvalidKey
	//                          and model_prober.go 401/403 paths)
	//   "promotion"         — ForceOpen() called (typically by scopedCB
	//                          promoting a keyRoute failure to providerModel,
	//                          or a 404 promoting to providerModel)
	// Empty in StateClosed/StateHalfOpen.
	// BUG-5 (2026-05-21): admindebug CB tab showed counts=0/0 for entries
	// opened via Quarantine or ForceOpen (those paths skip results[] and
	// the count comes back 0), making operators think CB had broken
	// counters. Surfacing the reason resolves the misdiagnosis.
	openReason string
}

const (
	// OpenReasonFailureThreshold marks entries opened by accumulated
	// RecordFailure exceeding FailThreshold.
	OpenReasonFailureThreshold = "failure_threshold"
	// OpenReasonAuthQuarantine marks entries opened via Quarantine() —
	// typically 401/403 upstream rejection or admin-action.
	OpenReasonAuthQuarantine = "auth_quarantine"
	// OpenReasonPromotion marks entries opened via ForceOpen() —
	// typically scopedCB cross-layer promotion (keyRoute → providerModel)
	// or 404 → providerModel from model_prober.
	OpenReasonPromotion = "promotion"
	// OpenReasonRemoteSync marks entries that this instance learned about
	// via Redis mirror (another instance recorded the actual failure).
	// Distinguishes "this pod observed the failure" from "synced from
	// elsewhere" — operator triaging cb_lookup_no_local_snapshot should
	// see this reason and know to grep other pod logs.
	OpenReasonRemoteSync = "remote_sync"
)

// transitionSource carries the caller's intent for applyTransition.
// Centralizing this struct means every entry point's intent is explicit
// and every field of cbEntry is updated in one consistent place — see
// the audit doc 2026-05-25: the pre-refactor code had 8+ scattered
// mutation paths, each forgetting to update one or two fields (openReason
// missing on Quarantine/ForceOpen/SetStateFromRemote, consecutiveOpens
// missing on IsHealthy promotion, ...). After this refactor adding a
// new entry, or a new field to cbEntry, requires touching exactly one
// place: applyTransition.
type transitionSource struct {
	// openReason must be supplied whenever the target is StateOpen. Empty
	// string for non-Open targets. Drives admindebug "WHY tripped" + the
	// cb_transition_open slog's reason field.
	openReason string
	// quarantine = true forces e.quarantined = true; used by Quarantine().
	// Mutually exclusive with clearQuarantine (which forces false).
	quarantine bool
	// clearQuarantine = true forces e.quarantined = false; used by the
	// IsHealthy quarantine→HalfOpen TTL-elapsed promotion + by Unquarantine.
	clearQuarantine bool
	// isRecovery = true triggers full results[] reset + totalCount=0 +
	// consecutiveOpens=0. Used on HalfOpen→Closed (probe success
	// accumulated) and on Unquarantine.
	isRecovery bool
	// suppressCallback = true skips onTransition. Used by SetStateFromRemote
	// (which is itself driven by a remote callback firing on the producer
	// side; firing locally would re-publish back).
	suppressCallback bool
}

// applyTransition is THE single mutation point for cbEntry state. All
// entry points (record / IsHealthy promotion / SetStateFromRemote /
// AdvanceToHalfOpen / ForceOpen / Quarantine / Unquarantine / RemoveEntry)
// must come through here. Adding a new field to cbEntry means updating
// this function once — no scattered "did I forget openReason?" foot-guns.
//
// Caller must hold t.mu.Lock(). Returns the previous state and whether
// the onTransition callback should fire (which the caller does AFTER
// releasing the lock to keep callback work off the mutex).
func (t *CBTracker) applyTransition(e *cbEntry, target CircuitState, src transitionSource) (oldState CircuitState, willFire bool) {
	oldState = e.state
	e.state = target
	e.lastChange = t.clock.Now()
	e.activeProbes = 0
	e.probeSuccess = 0

	switch target {
	case StateClosed:
		e.consecutiveOpens = 0
		e.openReason = ""
		e.quarantined = false
		if src.isRecovery {
			for i := range e.results {
				e.results[i] = true
			}
			e.totalCount = 0
			// 2026-05-26 #49: index MUST reset alongside totalCount.
			// record() writes at e.results[e.index%Window] (ring buffer)
			// while countFailures iterates [0, totalCount) (linear prefix).
			// The two only agree when index == totalCount. Without this
			// reset, post-recovery failures land at slots index%Window
			// (stale-true entries from the just-cleared results) but
			// countFailures reads slots [0, totalCount) which are exactly
			// the slots isRecovery just set to true — so the threshold
			// check effectively ignores the first (index mod Window)
			// failures and the tracker won't trip until ~2× FailThreshold
			// failures accumulate (or the ring wraps back through slot 0).
			// Manifested as "CB stays Closed too long after recovery";
			// triggered by Quarantine → HalfOpen → Closed (via probe
			// successes) sequence which is the canonical recovery path.
			e.index = 0
		}
	case StateOpen:
		if oldState != StateOpen {
			e.consecutiveOpens++ // backoff counter only on actual entry
		}
		// openReason MUST be set explicitly on Open transitions. Detected
		// missing reason at compile-time is impossible in Go, so we fall
		// back to "failure_threshold" + slog at WARN — this triggers the
		// dev-time inspection that a new entry point forgot its reason.
		if src.openReason != "" {
			e.openReason = src.openReason
		} else if e.openReason == "" {
			e.openReason = OpenReasonFailureThreshold
			slog.Warn("cb applyTransition: Open with empty openReason — caller bug, defaulting",
				"scope", t.scope)
		}
		if src.quarantine {
			e.quarantined = true
		}
	case StateHalfOpen:
		// openReason preserved (HalfOpen is a probe state, not a clear).
		// quarantined cleared only on explicit ask (Quarantine TTL elapse).
		if src.clearQuarantine {
			e.quarantined = false
		}
	}

	willFire = (oldState != target) && !src.suppressCallback
	return oldState, willFire
}

// NewCBTracker creates a circuit breaker tracker for the given scope label.
func NewCBTracker(scope string, cfg CBConfig) *CBTracker {
	return NewCBTrackerWithClock(scope, cfg, gwclock.System{})
}

// NewCBTrackerWithClock creates a circuit breaker tracker with an injected
// clock. Nil falls back to the real wall clock.
func NewCBTrackerWithClock(scope string, cfg CBConfig, clock gwclock.Clock) *CBTracker {
	if clock == nil {
		clock = gwclock.System{}
	}
	return &CBTracker{
		entries: make(map[string]*cbEntry),
		scope:   scope,
		cfg:     cfg,
		clock:   clock,
	}
}

// SetTransitionFunc registers a callback fired on every local state transition.
// The callback must not acquire the tracker's mutex.
//
// PR-22AS: signature includes the effective Redis-mirror TTL for the new state
// (see computeMirrorTTL).  Callers that don't care about the TTL ignore it.
//   - newState=Closed: ttl==0 (signal to DEL the mirror key)
//   - newState=Open / HalfOpen: ttl = effective backed-off TTL (write SET EX)
func (t *CBTracker) SetTransitionFunc(fn func(scope, key string, old, new CircuitState, ttl time.Duration)) {
	t.mu.Lock()
	t.onTransition = fn
	t.mu.Unlock()
}

// computeMirrorTTL applies exponential backoff to the per-state base TTL
// using consecutiveOpens.  Caller already holds t.mu.  Base is chosen by
// whether the entry is quarantined (uses QuarantineDuration) vs plain Open
// (uses MirrorTTLBase, falling back to OpenDuration when unset).
func (t *CBTracker) computeMirrorTTL(e *cbEntry, newState CircuitState) time.Duration {
	if newState == StateClosed {
		return 0
	}
	var base time.Duration
	switch {
	case e.quarantined && t.cfg.QuarantineDuration > 0:
		base = t.cfg.QuarantineDuration
	case t.cfg.MirrorTTLBase > 0:
		base = t.cfg.MirrorTTLBase
	default:
		base = t.cfg.OpenDuration
	}
	if base <= 0 {
		return 0
	}
	cap := t.cfg.MirrorTTLMaxMultiplier
	if cap <= 0 {
		cap = 1
	}
	mult := 1
	if e.consecutiveOpens > 1 {
		shift := e.consecutiveOpens - 1
		// guard against overflow on absurdly large consecutiveOpens
		if shift > 30 {
			shift = 30
		}
		mult = 1 << shift
		if mult > cap {
			mult = cap
		}
	}
	return base * time.Duration(mult)
}

// EffectiveMirrorTTL returns the current backed-off mirror TTL for an
// entry, or 0 when no entry exists / the entry is healthy. Public so the
// admindebug CB tab and operator probes can read the same number Redis
// will see.  Read-only — does not allocate or mutate.
func (t *CBTracker) EffectiveMirrorTTL(key string) time.Duration {
	t.mu.RLock()
	defer t.mu.RUnlock()
	e, ok := t.entries[key]
	if !ok {
		return 0
	}
	if e.state == StateClosed && !e.quarantined {
		return 0
	}
	return t.computeMirrorTTL(e, e.state)
}

// RecordSuccess records a successful request for a key.
func (t *CBTracker) RecordSuccess(key string) { t.record(key, true) }

// RecordFailure records a failed request for a key.
func (t *CBTracker) RecordFailure(key string) { t.record(key, false) }

func (t *CBTracker) record(key string, success bool) {
	t.mu.Lock()
	e := t.getOrCreate(key)
	if e.quarantined {
		t.mu.Unlock()
		return
	}
	if e.activeProbes > 0 {
		e.activeProbes--
	}
	e.results[e.index%t.cfg.Window] = success
	e.index++
	if e.totalCount < t.cfg.Window {
		e.totalCount++
	}

	var oldState CircuitState
	var fire bool
	logMsg := ""

	switch e.state {
	case StateClosed:
		if e.totalCount >= t.cfg.MinRequests && t.countFailures(e) >= t.cfg.FailThreshold {
			oldState, fire = t.applyTransition(e, StateOpen, transitionSource{
				openReason: OpenReasonFailureThreshold,
			})
			logMsg = "circuit breaker open"
		}
	case StateHalfOpen:
		if success {
			e.probeSuccess++
			if e.probeSuccess >= t.cfg.RecoveryCount {
				oldState, fire = t.applyTransition(e, StateClosed, transitionSource{isRecovery: true})
				logMsg = "circuit breaker closed (recovered)"
			}
		} else {
			oldState, fire = t.applyTransition(e, StateOpen, transitionSource{
				openReason: OpenReasonFailureThreshold,
			})
			logMsg = "circuit breaker open (probe failed)"
		}
	case StateOpen:
		// ignore records in Open state — cooldown is owned by IsHealthy promotion
	}

	var ttl time.Duration
	if fire {
		ttl = t.computeMirrorTTL(e, e.state)
	}
	newState := e.state
	openReason := e.openReason
	fn := t.onTransition
	t.mu.Unlock()

	if logMsg != "" {
		if newState == StateClosed {
			slog.Info(logMsg, "scope", t.scope, "key", key)
		} else {
			slog.Warn(logMsg, "scope", t.scope, "key", key, "reason", openReason)
		}
	}
	if fire && fn != nil {
		fn(t.scope, key, oldState, newState, ttl)
	}
}

// IsHealthy returns false when the key is Open.
// Transitions Open→HalfOpen when openDuration has elapsed, firing the callback.
// Uses RLock for the common Closed/HalfOpen fast path; promotes to Lock only for
// the Open→HalfOpen state mutation.
func (t *CBTracker) IsHealthy(key string) bool {
	t.mu.RLock()
	e, ok := t.entries[key]
	if !ok {
		t.mu.RUnlock()
		return true
	}
	if e.quarantined {
		if t.cfg.QuarantineDuration <= 0 ||
			t.clock.Since(e.lastChange) < t.cfg.QuarantineDuration {
			t.mu.RUnlock()
			return false
		}
		t.mu.RUnlock()
		t.mu.Lock()
		e, ok = t.entries[key]
		if !ok || !e.quarantined {
			t.mu.Unlock()
			return e == nil || (!e.quarantined && e.state != StateOpen)
		}
		oldState, fire := t.applyTransition(e, StateHalfOpen, transitionSource{clearQuarantine: true})
		var ttl time.Duration
		if fire {
			ttl = t.computeMirrorTTL(e, StateHalfOpen)
		}
		fn := t.onTransition
		t.mu.Unlock()
		slog.Info("circuit breaker quarantine TTL elapsed → half-open probe",
			"scope", t.scope, "key", key)
		if fire && fn != nil {
			fn(t.scope, key, oldState, StateHalfOpen, ttl)
		}
		return true
	}
	switch e.state {
	case StateClosed, StateHalfOpen:
		t.mu.RUnlock()
		return true
	case StateOpen:
		elapsed := t.clock.Since(e.lastChange) >= t.cfg.OpenDuration
		t.mu.RUnlock()
		if !elapsed {
			return false
		}
		// Cooldown elapsed: promote Open→HalfOpen. Acquire write lock and re-check
		// state in case another goroutine already transitioned it.
		t.mu.Lock()
		e, ok = t.entries[key]
		if !ok || e.state != StateOpen {
			t.mu.Unlock()
			return e == nil || e.state != StateOpen
		}
		oldState, fire := t.applyTransition(e, StateHalfOpen, transitionSource{})
		var ttl time.Duration
		if fire {
			ttl = t.computeMirrorTTL(e, StateHalfOpen)
		}
		fn := t.onTransition
		t.mu.Unlock()
		slog.Info("circuit breaker half-open (cooldown elapsed)", "scope", t.scope, "key", key)
		if fire && fn != nil {
			fn(t.scope, key, oldState, StateHalfOpen, ttl)
		}
		return true
	default:
		t.mu.RUnlock()
		return true
	}
}

// TryAcquireProbe returns true if a probe request is allowed to proceed.
func (t *CBTracker) TryAcquireProbe(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.getOrCreate(key)
	if e.quarantined {
		return false
	}
	switch e.state {
	case StateClosed:
		return true
	case StateOpen:
		return false
	case StateHalfOpen:
		limit := t.cfg.ProbeLimit
		if limit <= 0 {
			limit = 1
		}
		if e.activeProbes >= limit {
			return false
		}
		e.activeProbes++
		return true
	default:
		return true
	}
}

// ReleaseProbe releases a probe slot without recording a result.
func (t *CBTracker) ReleaseProbe(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e, ok := t.entries[key]; ok && e.activeProbes > 0 {
		e.activeProbes--
	}
}

// State returns the current circuit state for key. Unknown keys are treated as Closed.
func (t *CBTracker) State(key string) CircuitState {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if e, ok := t.entries[key]; ok {
		return e.state
	}
	return StateClosed
}

// SetStateFromRemote sets state from a cross-node sync event.
// Does NOT fire onTransition to avoid re-publishing to Redis.
func (t *CBTracker) SetStateFromRemote(key string, state CircuitState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.getOrCreate(key)
	if e.quarantined {
		return
	}
	// Sync-driven; we don't know upstream's openReason — caller (wire side)
	// should write evidence via ScopedCB.recordLastFailure in parallel.
	// suppressCallback so we don't re-publish back to Redis.
	_, _ = t.applyTransition(e, state, transitionSource{
		openReason:       OpenReasonRemoteSync,
		suppressCallback: true,
	})
}

// AdvanceToHalfOpen transitions an Open key to HalfOpen and fires onTransition.
func (t *CBTracker) AdvanceToHalfOpen(key string) {
	t.mu.Lock()
	e := t.getOrCreate(key)
	if e.quarantined || e.state != StateOpen {
		t.mu.Unlock()
		return
	}
	oldState, fire := t.applyTransition(e, StateHalfOpen, transitionSource{})
	var ttl time.Duration
	if fire {
		ttl = t.computeMirrorTTL(e, StateHalfOpen)
	}
	fn := t.onTransition
	t.mu.Unlock()
	slog.Info("circuit breaker advancing to half-open", "scope", t.scope, "key", key)
	if fire && fn != nil {
		fn(t.scope, key, oldState, StateHalfOpen, ttl)
	}
}

// ForceOpen immediately opens the CB, firing onTransition.
func (t *CBTracker) ForceOpen(key string) {
	t.mu.Lock()
	e := t.getOrCreate(key)
	if e.quarantined || e.state == StateOpen {
		t.mu.Unlock()
		return
	}
	oldState, fire := t.applyTransition(e, StateOpen, transitionSource{
		openReason: OpenReasonPromotion,
	})
	var ttl time.Duration
	if fire {
		ttl = t.computeMirrorTTL(e, StateOpen)
	}
	fn := t.onTransition
	t.mu.Unlock()
	slog.Warn("circuit breaker force-opened (promotion)", "scope", t.scope, "key", key, "reason", OpenReasonPromotion)
	if fire && fn != nil {
		fn(t.scope, key, oldState, StateOpen, ttl)
	}
}

// Quarantine permanently blocks a key (e.g., 401 auth failure).
// PR-22AP: lastChange MUST be stamped so QuarantineDuration TTL can
// anchor from the quarantine event; pre-PR Quarantine left lastChange
// at its previous value (or zero on fresh entries), causing IsHealthy's
// TTL check to immediately think the quarantine had expired.
func (t *CBTracker) Quarantine(key string) {
	t.mu.Lock()
	e := t.getOrCreate(key)
	oldState, fire := t.applyTransition(e, StateOpen, transitionSource{
		openReason: OpenReasonAuthQuarantine,
		quarantine: true,
	})
	var ttl time.Duration
	if fire {
		ttl = t.computeMirrorTTL(e, StateOpen)
	}
	fn := t.onTransition
	t.mu.Unlock()
	slog.Warn("circuit breaker quarantined (auth failure)", "scope", t.scope, "key", key, "reason", OpenReasonAuthQuarantine)
	if fire && fn != nil {
		fn(t.scope, key, oldState, StateOpen, ttl)
	}
}

// RemoveEntry deletes a single entry from the tracker, effectively
// returning it to "never seen" state — next request through this key
// starts fresh with state=Closed and an empty results window.
// PR-22AR: pairs with Unquarantine — Unquarantine is the narrow tool for
// quarantined keys, RemoveEntry is the generic "kill this entry now"
// escape hatch for any non-Closed entry (Open from RecordFailure,
// HalfOpen with stuck probes, residual entries from cross-node sync).
// Returns true when an entry actually existed and was removed.
func (t *CBTracker) RemoveEntry(key string) bool {
	t.mu.Lock()
	old, ok := t.entries[key]
	if !ok {
		t.mu.Unlock()
		return false
	}
	oldState := old.state
	delete(t.entries, key)
	fn := t.onTransition
	t.mu.Unlock()
	slog.Info("circuit breaker entry removed (admin)", "scope", t.scope, "key", key)
	// Treat removal as a transition to Closed so the Redis mirror catches up
	// (wire_dispatch.go's transition callback DELs the key on Closed).
	if fn != nil && oldState != StateClosed {
		fn(t.scope, key, oldState, StateClosed, 0)
	}
	return true
}

// Unquarantine clears the quarantined flag on a single entry and returns it
// to Closed. PR-22AP: gives SRE an in-band path to recover a key that was
// permanently quarantined by an Auth* error class — previously only Reset()
// (which clears every entry) could unblock it. Idempotent: no-op when the
// key isn't present or isn't quarantined. Returns true when the entry was
// actually cleared.
func (t *CBTracker) Unquarantine(key string) bool {
	t.mu.Lock()
	e, ok := t.entries[key]
	if !ok || !e.quarantined {
		t.mu.Unlock()
		return false
	}
	oldState, fire := t.applyTransition(e, StateClosed, transitionSource{
		clearQuarantine: true,
		isRecovery:      true,
	})
	fn := t.onTransition
	t.mu.Unlock()
	slog.Info("circuit breaker unquarantined (admin)", "scope", t.scope, "key", key)
	if fire && fn != nil {
		fn(t.scope, key, oldState, StateClosed, 0)
	}
	return true
}

// CountOpen counts entries whose keys start with prefix and are in Open state.
func (t *CBTracker) CountOpen(prefix string) int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	n := 0
	for k, e := range t.entries {
		if e.state == StateOpen && strings.HasPrefix(k, prefix) {
			n++
		}
	}
	return n
}

// CountOpenMatching counts keys in Open state that satisfy match.
func (t *CBTracker) CountOpenMatching(match func(string) bool) int {
	if match == nil {
		return 0
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	n := 0
	for k, e := range t.entries {
		if e.state == StateOpen && match(k) {
			n++
		}
	}
	return n
}

// Reset clears all per-key state — used by the CI test-reset endpoint.
func (t *CBTracker) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.entries = make(map[string]*cbEntry)
}

// EntrySnapshot is a JSON-serialisable read-only view of one cb entry.
// PR-22AQ: feeds admindebug CB introspection tab so SRE can see which
// scope keys are currently Open / quarantined and decide unquarantine
// without grep'ing the gw:health:states:* hash.
type EntrySnapshot struct {
	Key                  string `json:"key"`
	State                string `json:"state"` // "open" / "half_open" / "closed"
	Quarantined          bool   `json:"quarantined"`
	LastChangeUnixMs     int64  `json:"last_change_unix_ms"`
	ActiveProbes         int    `json:"active_probes,omitempty"`
	ProbeSuccess         int    `json:"probe_success,omitempty"`
	FailureCount         int    `json:"failure_count,omitempty"`
	OpenDurationMs       int64  `json:"open_duration_ms"`
	QuarantineDurationMs int64  `json:"quarantine_duration_ms,omitempty"`
	// OpenReason classifies why an entry is in Open state (BUG-5,
	// 2026-05-21). Values: "failure_threshold" / "auth_quarantine" /
	// "promotion". Empty when state=closed/half_open.
	// Lets admindebug CB tab show "this entry was opened because of N
	// 401s" instead of "counts=0/0 but open" misdiagnosis (the latter
	// happens whenever entry was opened via Quarantine/ForceOpen, which
	// bypass the results[] window and naturally show failure_count=0).
	OpenReason string `json:"open_reason,omitempty"`
}

// Snapshot returns one EntrySnapshot per non-healthy entry (anything
// quarantined OR not StateClosed). Healthy entries are skipped so the
// admindebug CB tab focuses operator attention on the actual problem set.
func (t *CBTracker) Snapshot() []EntrySnapshot {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]EntrySnapshot, 0, len(t.entries))
	for key, e := range t.entries {
		if e.state == StateClosed && !e.quarantined {
			continue
		}
		out = append(out, EntrySnapshot{
			Key:                  key,
			State:                e.state.String(),
			Quarantined:          e.quarantined,
			LastChangeUnixMs:     e.lastChange.UnixMilli(),
			ActiveProbes:         e.activeProbes,
			ProbeSuccess:         e.probeSuccess,
			FailureCount:         t.countFailures(e),
			OpenDurationMs:       t.cfg.OpenDuration.Milliseconds(),
			QuarantineDurationMs: t.cfg.QuarantineDuration.Milliseconds(),
			OpenReason:           e.openReason,
		})
	}
	return out
}

// OpenKeys returns all keys currently in Open or HalfOpen state.
func (t *CBTracker) OpenKeys() []string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	var keys []string
	for k, e := range t.entries {
		if e.state == StateOpen || e.state == StateHalfOpen {
			keys = append(keys, k)
		}
	}
	return keys
}

func (t *CBTracker) getOrCreate(key string) *cbEntry {
	if e, ok := t.entries[key]; ok {
		return e
	}
	e := &cbEntry{results: make([]bool, t.cfg.Window), state: StateClosed}
	for i := range e.results {
		e.results[i] = true
	}
	t.entries[key] = e
	return e
}

func (t *CBTracker) countFailures(e *cbEntry) int {
	n := 0
	for i := 0; i < e.totalCount && i < t.cfg.Window; i++ {
		if !e.results[i] {
			n++
		}
	}
	return n
}
