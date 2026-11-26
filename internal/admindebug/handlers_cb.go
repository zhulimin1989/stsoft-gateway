package admindebug

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
)

// handleCBState returns the current three-layer ScopedCB snapshot —
// every quarantined or non-Closed entry across kr/pm/pe layers.
// PR-22AQ: powers the admindebug "CB" tab so SRE can see at a glance
// which scope keys are open and decide whether to wait for the TTL,
// trigger unquarantine, or investigate the underlying upstream.
//
// PR-22AU+AW+AY: the "am" (accountModel) layer was removed; snapshots and
// responses drop it accordingly. UI clients that hardcoded "am" must
// follow suit.
//
// Returns 503 if ScopedCB isn't wired (rare; minimal test harness).
func (m *module) handleCBState(w http.ResponseWriter, r *http.Request) {
	if m.deps.ScopedCB == nil {
		writeError(w, http.StatusServiceUnavailable, "ScopedCB not configured")
		return
	}
	snap := m.deps.ScopedCB.Snapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"layers": map[string]any{
			"kr": snap.KeyRoute,
			"pm": snap.ProviderModel,
			"pe": snap.ProviderEndpt,
		},
		"totals": map[string]int{
			"kr": len(snap.KeyRoute),
			"pm": len(snap.ProviderModel),
			"pe": len(snap.ProviderEndpt),
		},
	})
}

// handleCBRemoveEntry deletes a single CB entry across any layer.
// PR-22AR: generic counterpart to handleCBUnquarantine — works on
// non-quarantined entries too (Open from RecordFailure, HalfOpen with
// stuck probes, prober-created shadow entries that no real traffic hit).
// Effectively returns the (provider, key, url, model) combo to "never
// seen" — next request through it starts a fresh CB cycle.
//
// Body: {"scope": "kr"|"pm"|"pe", "key": "<scope-key>"}.
//
//	200 {ok: true,  removed: true}  — entry existed and was deleted
//	200 {ok: true,  removed: false} — entry missing (idempotent no-op)
//	400 — malformed body / unknown scope
//	503 — ScopedCB not wired
func (m *module) handleCBRemoveEntry(w http.ResponseWriter, r *http.Request) {
	if m.deps.ScopedCB == nil {
		writeError(w, http.StatusServiceUnavailable, "ScopedCB not configured")
		return
	}
	var body struct {
		Scope string `json:"scope"`
		Key   string `json:"key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	scope := strings.TrimSpace(body.Scope)
	key := strings.TrimSpace(body.Key)
	if scope == "" || key == "" {
		writeError(w, http.StatusBadRequest, "scope and key are required")
		return
	}
	switch scope {
	case "kr", "pm", "pe":
	default:
		writeError(w, http.StatusBadRequest, "scope must be one of kr/pm/pe")
		return
	}
	removed := m.deps.ScopedCB.RemoveEntry(scope, key)
	slog.Warn("admin debug cb remove entry", "scope", scope, "key", key, "removed", removed)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
}

// handleCBUnquarantine clears a single quarantined entry from one ScopedCB
// layer. PR-22AP: companion to the QuarantineDuration TTL — when SRE knows
// a key is fixed (token rotated / upstream restored), this lets them
// release the quarantine immediately instead of waiting for the TTL probe.
//
// Body: {"scope": "kr"|"pm"|"pe", "key": "<scope-key>"}.
// The scope key string is the same shape produced by
// runtime.KeyRouteScope / ProviderModelScope / ProviderEndptScope, e.g.
//
//	kr:zhipu::k1:https://open.bigmodel.cn:glm-4.7
//
// Operator can pull it from /admindebug/state/summary or the slog
// "circuit breaker quarantined" line.
//
// Returns:
//   - 200 {ok: true,  cleared: true}  — entry was quarantined, now Closed
//   - 200 {ok: true,  cleared: false} — entry missing or not quarantined (idempotent no-op)
//   - 400 — malformed body / unknown scope
//   - 503 — ScopedCB not wired (rare; e.g. minimal test harness)
func (m *module) handleCBUnquarantine(w http.ResponseWriter, r *http.Request) {
	if m.deps.ScopedCB == nil {
		writeError(w, http.StatusServiceUnavailable, "ScopedCB not configured")
		return
	}
	var body struct {
		Scope string `json:"scope"`
		Key   string `json:"key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	scope := strings.TrimSpace(body.Scope)
	key := strings.TrimSpace(body.Key)
	if scope == "" || key == "" {
		writeError(w, http.StatusBadRequest, "scope and key are required")
		return
	}
	switch scope {
	case "kr", "pm", "pe":
	default:
		writeError(w, http.StatusBadRequest, "scope must be one of kr/pm/pe")
		return
	}
	cleared := m.deps.ScopedCB.Unquarantine(scope, key)
	slog.Warn("admin debug cb unquarantine", "scope", scope, "key", key, "cleared", cleared)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cleared": cleared})
}
