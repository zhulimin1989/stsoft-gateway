package admindebug

import (
	"log/slog"
	"net/http"

	"github.com/tokenplatform/gateway/internal/streamtrack"
)

// handleStreamsDrain emergency-drains all in-flight upstream SSE streams
// bound to a given upstream_key_id (the PoolKey internal UUID). Use for
// key leak / upstream ban / mis-route fast bleed-stop: matching streams
// have their context cancelled so they tear down promptly; pair with
// disabling the key via publisher so new requests stop selecting it.
// Idempotent — draining a key with no in-flight streams returns drained=0.
//
// Phase 4.5 (docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md
// §11 / §13). The label/identifier is the internal key id only — never a
// plaintext key.
//
// POST /admindebug/streams/drain?upstream_key_id=<id>
func (m *module) handleStreamsDrain(w http.ResponseWriter, r *http.Request) {
	keyID := r.URL.Query().Get("upstream_key_id")
	if keyID == "" {
		writeError(w, http.StatusBadRequest, "upstream_key_id query param required")
		return
	}
	n := streamtrack.Default().Drain(keyID)
	slog.Warn("admin debug streams drain", "upstream_key_id", keyID, "drained", n)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "upstream_key_id": keyID, "drained": n})
}

// handleStreamsStatus reports the current in-flight stream count. The
// per-provider / per-key breakdown lives in the gw_inflight_streams gauge.
//
// GET /admindebug/streams/status
func (m *module) handleStreamsStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"inflight_streams": streamtrack.Default().Count()})
}
