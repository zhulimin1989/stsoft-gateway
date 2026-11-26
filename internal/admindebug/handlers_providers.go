package admindebug

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/admindebug/ui"
	"github.com/tokenplatform/gateway/internal/configsync"
)

// handleProviderUI serves the standalone Provider Editor page. Kept
// out of the main index.html so the whole feature can be deleted by
// removing handlers_providers.go + ui/provider_tab.* + 2 route
// registrations.
func (m *module) handleProviderUI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	_, _ = w.Write(ui.ProviderTabHTML)
}

// handlers_providers.go — admindebug Provider tab. The read endpoint remains
// useful for inspecting live provider JSON, but api_types hot-edit is retired:
// strict runtime routing requires protocol_bindings to be published by the
// control-plane/publisher path.
//
// Two endpoints:
//   GET  /admindebug/providers/{id}            — read single provider from Redis
//   PUT  /admindebug/providers/{id}/api-types  — removed, returns 410 Gone

// handleProviderGet returns the current ProviderInfo for {id} as
// stored in Redis. Used by the UI to populate the edit form so admins
// see the live state, not the (possibly older) memory snapshot.
func (m *module) handleProviderGet(w http.ResponseWriter, r *http.Request) {
	providerID := strings.TrimSpace(r.PathValue("id"))
	if providerID == "" {
		writeError(w, http.StatusBadRequest, "missing provider id in path")
		return
	}
	raw, err := m.deps.Redis.HGet(r.Context(), configsync.KeyProviders, providerID)
	if err != nil {
		// Surface the raw error — operators need to distinguish
		// "missing field" from "redis down" when debugging.
		writeError(w, http.StatusNotFound, fmt.Sprintf("provider %q not in %s: %v", providerID, configsync.KeyProviders, err))
		return
	}
	var info configsync.ProviderInfo
	if err := json.Unmarshal([]byte(raw), &info); err != nil {
		writeError(w, http.StatusInternalServerError, "parse provider json: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"provider_id": providerID,
		"provider":    info,
		"raw":         raw,
	})
}

// handleProviderUpdateApiTypes is intentionally left as a tombstone so old
// admindebug UI/scripts fail loudly instead of writing legacy api_types.
func (m *module) handleProviderUpdateApiTypes(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusGone, "api_types hot-edit is removed; publish protocol_bindings via control-plane")
}
