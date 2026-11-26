package admindebug

import (
	"context"
	"log/slog"
	"net/http"
)

// handleReloadConfig triggers a full re-load of every gw:* key from
// Redis via the ConfigLoader, so operators don't have to wait for the
// next Pub/Sub event after a manual Redis edit.
func (m *module) handleReloadConfig(w http.ResponseWriter, r *http.Request) {
	if m.deps.Loader == nil {
		writeError(w, http.StatusServiceUnavailable, "ConfigLoader not configured")
		return
	}
	slog.Warn("admin debug reload-config triggered")
	_, err := m.deps.Loader.LoadAll(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "LoadAll failed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "note": "config reloaded from Redis"})
}

// handleFlushGWKeys removes every gw:* key. The same destructive op that
// GATEWAY_FLUSH_ON_START runs at boot — exposing it here lets operators
// reset without restarting the process. Requires explicit ?confirm=YES
// query param on top of the AllowWrites gate.
func (m *module) handleFlushGWKeys(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("confirm") != "YES" {
		writeError(w, http.StatusBadRequest, "destructive op requires ?confirm=YES")
		return
	}
	unlinker, ok := m.deps.Redis.(interface {
		UnlinkAllWithPrefix(ctx context.Context, prefix string, count int64) (int64, error)
	})
	if !ok {
		writeError(w, http.StatusNotImplemented, "redis client does not support UNLINK prefix")
		return
	}
	n, err := unlinker.UnlinkAllWithPrefix(r.Context(), "gw:", 512)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Warn("admin debug flush-gw-keys", "removed", n)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": n})
}
