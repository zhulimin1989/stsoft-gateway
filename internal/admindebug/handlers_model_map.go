package admindebug

// handlers_model_map.go is admindebug's "why won't this model resolve?"
// diagnostic surface. The Resolve Tab joins four independent Redis units
// (ModelCatalog / Routes / Providers / KeyPool) into one row per
// (model, provider) tuple, labels each row with a verdict, and surfaces
// the single first-broken link so operators don't have to flip between
// four tabs to find the dead branch.
//
// This is a pure read + join over the in-memory GatewayConfig snapshot —
// no extra Redis traffic, no business logic. The verdict columns mirror
// the order the planner / executor would consult them at request time.

import (
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/configsync"
)

// modelMapRow is one cell in the join — typically one row per
// (model_id, provider_id) combination, plus synthetic rows for the
// edge cases:
//   - model with no Routes entry → one row with provider_id="" + Verdict="no_route_configured"
//   - Routes referencing an unknown model_id (orphan route) → row with the
//     model still emitted; Verdict marks where the chain breaks
type modelMapRow struct {
	ModelID         string `json:"model_id"`
	DisplayName     string `json:"display_name,omitempty"`
	OwnedBy         string `json:"owned_by,omitempty"`
	ProviderID      string `json:"provider_id"`
	ProviderName    string `json:"provider_name,omitempty"`
	ProviderStatus  string `json:"provider_status,omitempty"`
	ProviderBaseURL string `json:"provider_base_url,omitempty"`
	ProviderApiType string `json:"provider_api_type,omitempty"`
	UpstreamModel   string `json:"upstream_model,omitempty"`
	RoutePriority   int    `json:"route_priority,omitempty"`
	RouteWeight     int    `json:"route_weight,omitempty"`
	RouteStatus     string `json:"route_status,omitempty"`
	KeypoolTotal    int    `json:"keypool_total"`
	KeypoolEnabled  int    `json:"keypool_enabled"`
	KeypoolCooling  int    `json:"keypool_cooling"`
	KeypoolDisabled int    `json:"keypool_disabled"`
	// Verdict is the one-word "is this chain serviceable right now?"
	// summary. Values:
	//   "usable"             — route/provider active, ≥1 enabled key
	//   "degraded_cooling"   — same as usable but all keys are in cooling
	//   "no_route_configured"— ModelCatalog has the model but Routes has no entry
	//   "no_active_keys"     — route + provider ok, but keypool has 0 enabled
	//   "route_disabled"     — RouteEntry.Status != "active"
	//   "provider_disabled"  — ProviderInfo.Status != "active"
	//   "provider_not_found" — RouteEntry.ProviderID refers to a non-existent provider
	//   "orphan_route"       — Routes references a model_id with no ModelCatalog entry
	Verdict string `json:"verdict"`
	// Reason is a human-readable amplification of Verdict — e.g. "provider
	// 'openai' status=disabled" or "no keypool entry exists for
	// provider_id=anthropic".
	Reason string `json:"reason,omitempty"`
}

// handleStateModelMap joins the 4 maps and returns rows + a verdict
// summary (count by verdict bucket) so the UI can show a top-line health
// banner.
func (m *module) handleStateModelMap(w http.ResponseWriter, r *http.Request) {
	gw, err := m.loadConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	rows := buildModelMapRows(gw)
	summary := map[string]int{}
	for _, row := range rows {
		summary[row.Verdict]++
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"rows":    rows,
		"count":   len(rows),
		"summary": summary,
	})
}

// buildModelMapRows is the pure join function — extracted so unit tests
// can exercise it without the HTTP wrapper. The caller hands in a
// loaded GatewayConfig snapshot and gets the cross-join + verdicts.
func buildModelMapRows(gw *configsync.GatewayConfig) []modelMapRow {
	if gw == nil {
		return nil
	}
	rows := make([]modelMapRow, 0, len(gw.ModelCatalog))

	// First pass: every model in the catalog. If Routes has an entry,
	// emit one row per RouteEntry; otherwise emit a synthetic
	// "no_route_configured" row so the operator sees the gap.
	for modelID, modelMeta := range gw.ModelCatalog {
		route, hasRoute := gw.Routes[modelID]
		if !hasRoute || len(route.Providers) == 0 {
			rows = append(rows, modelMapRow{
				ModelID:     modelID,
				DisplayName: modelMeta.DisplayName,
				OwnedBy:     modelMeta.OwnedBy,
				Verdict:     "no_route_configured",
				Reason:      "ModelCatalog has entry but Routes does not — request would return MODEL_NOT_FOUND or NO_PROVIDER",
			})
			continue
		}
		for _, entry := range route.Providers {
			rows = append(rows, buildOneRow(modelID, modelMeta, entry, gw))
		}
	}

	// Second pass: catch orphan routes — Routes referencing model_ids
	// that are NOT in ModelCatalog. These would resolve as MODEL_NOT_FOUND
	// at runtime because Planner consults ModelCatalog first.
	for modelID, route := range gw.Routes {
		if _, ok := gw.ModelCatalog[modelID]; ok {
			continue
		}
		for _, entry := range route.Providers {
			row := buildOneRow(modelID, configsync.ModelCatalogEntry{ModelID: modelID}, entry, gw)
			// Override verdict so the orphan situation is visible —
			// buildOneRow assumed the model exists.
			row.Verdict = "orphan_route"
			row.Reason = "Routes references model_id=" + modelID + " but ModelCatalog has no entry — planner will reject MODEL_NOT_FOUND"
			rows = append(rows, row)
		}
	}

	return rows
}

func buildOneRow(modelID string, modelMeta configsync.ModelCatalogEntry, entry configsync.RouteEntry, gw *configsync.GatewayConfig) modelMapRow {
	row := modelMapRow{
		ModelID:       modelID,
		DisplayName:   modelMeta.DisplayName,
		OwnedBy:       modelMeta.OwnedBy,
		ProviderID:    entry.ProviderID,
		UpstreamModel: entry.UpstreamModel,
		RoutePriority: entry.Priority,
		RouteWeight:   entry.Weight,
		RouteStatus:   entry.Status,
	}

	// Provider lookup.
	provider, providerExists := gw.Providers[entry.ProviderID]
	if !providerExists {
		row.Verdict = "provider_not_found"
		row.Reason = "RouteEntry.ProviderID=" + entry.ProviderID + " has no matching entry in gw:providers (typo? deleted?)"
		return row
	}
	row.ProviderName = provider.Name
	row.ProviderStatus = provider.Status
	row.ProviderBaseURL = provider.BaseURL
	bindingNames := make([]string, 0, len(provider.ProtocolBindings))
	for _, b := range provider.ProtocolBindings {
		bindingNames = append(bindingNames, b.Name)
	}
	row.ProviderApiType = strings.Join(bindingNames, ",")

	// Keypool tally (the join's most useful column — shows whether the
	// upstream actually has a usable key, not just whether config knows
	// about the provider).
	pool, hasPool := gw.KeyPools[entry.ProviderID]
	if hasPool {
		for _, k := range pool.Entries {
			row.KeypoolTotal++
			switch strings.ToLower(strings.TrimSpace(k.Status)) {
			case "enabled":
				row.KeypoolEnabled++
			case "cooling":
				row.KeypoolCooling++
			case "disabled":
				row.KeypoolDisabled++
			}
		}
	}

	// Verdict cascade — first failing link wins so the UI shows the
	// most actionable single error per row. Ordered the same way a
	// request would fail at runtime.
	switch {
	case strings.ToLower(entry.Status) != "active":
		row.Verdict = "route_disabled"
		row.Reason = "RouteEntry.Status=" + entry.Status + " (must be 'active'); planner skips disabled routes"
	case strings.ToLower(provider.Status) != "active":
		row.Verdict = "provider_disabled"
		row.Reason = "ProviderInfo.Status=" + provider.Status + " — every route through this provider is unreachable"
	case row.KeypoolEnabled == 0 && row.KeypoolCooling == 0:
		row.Verdict = "no_active_keys"
		if row.KeypoolTotal == 0 {
			row.Reason = "gw:keypool:" + entry.ProviderID + " is empty — publisher hasn't pushed any upstream keys for this provider"
		} else {
			row.Reason = "all " + itoaSafe(row.KeypoolTotal) + " keypool entries are disabled — re-enable at least one to serve traffic"
		}
	case row.KeypoolEnabled == 0 && row.KeypoolCooling > 0:
		row.Verdict = "degraded_cooling"
		row.Reason = "all enabled keys are in cooling — requests will queue or fall through fallback until cooling clears"
	default:
		row.Verdict = "usable"
	}

	return row
}

// itoaSafe wraps strconv.Itoa without pulling the import into the top of
// the file — the only call site is the verdict message above.
func itoaSafe(n int) string {
	// Tiny inline impl so we don't add a "strconv" import for one place.
	if n == 0 {
		return "0"
	}
	negative := false
	if n < 0 {
		negative = true
		n = -n
	}
	var buf [20]byte
	pos := len(buf)
	for n > 0 {
		pos--
		buf[pos] = byte('0' + n%10)
		n /= 10
	}
	if negative {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}
