package admindebug

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/providerprofile"
)

func registeredAPITypesImpl() []string {
	return providerprofile.RegisteredAPITypes()
}

// loadConfig pulls the current GatewayConfig snapshot via the loader.
// Each debug call refetches from Redis — sparse traffic, so the extra
// HGETALLs are fine and the data is guaranteed fresh.
func (m *module) loadConfig(ctx context.Context) (*configsync.GatewayConfig, error) {
	if m.deps.Loader == nil {
		return configsync.EmptyGatewayConfig(), nil
	}
	return m.deps.Loader.LoadAll(ctx)
}

// handleStateSummary returns one-shot counters for the overview tab.
func (m *module) handleStateSummary(w http.ResponseWriter, r *http.Request) {
	gw, err := m.loadConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "load config: "+err.Error())
		return
	}
	summary := map[string]any{
		"providers_count": len(gw.Providers),
		"routes_count":    len(gw.Routes),
		"models_count":    len(gw.ModelCatalog),
		"keypools_count":  len(gw.KeyPools),
		"keypool_keys":    countKeyPoolKeys(gw.KeyPools),
		"platform_loaded": gw.Platform != nil,
	}
	if gw.Security != nil {
		summary["revoked_keys_count"] = len(gw.Security.RevokedKeys)
		summary["blocked_ips_count"] = len(gw.Security.BlockedIPs)
	} else {
		summary["revoked_keys_count"] = 0
		summary["blocked_ips_count"] = 0
	}
	if m.deps.Profiles != nil {
		summary["profiles_count"] = len(m.deps.Profiles.List())
	} else {
		summary["profiles_count"] = 0
	}
	summary["known_api_types"] = registeredAPITypesImpl()
	summary["api_type_aliases"] = providerprofile.RegisteredAPITypeAliases()
	summary["writes_allowed"] = m.deps.AllowWrites
	summary["publisher_pg_configured"] = m.deps.PublisherPGDSN != ""
	summary["publisher_http_configured"] = m.deps.PublisherURL != ""
	summary["node_id"] = m.deps.NodeID
	summary["region"] = m.deps.Region
	writeJSON(w, http.StatusOK, summary)
}

func countKeyPoolKeys(pools map[string]configsync.KeyPoolConfig) int {
	n := 0
	for _, p := range pools {
		n += len(p.Entries)
	}
	return n
}

func (m *module) handleStateProviders(w http.ResponseWriter, r *http.Request) {
	gw, err := m.loadConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"providers": gw.Providers,
		"count":     len(gw.Providers),
	})
}

func (m *module) handleStateModels(w http.ResponseWriter, r *http.Request) {
	gw, err := m.loadConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"catalog": gw.ModelCatalog,
		"count":   len(gw.ModelCatalog),
	})
}

func (m *module) handleStateRoutes(w http.ResponseWriter, r *http.Request) {
	gw, err := m.loadConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"routes": gw.Routes,
		"count":  len(gw.Routes),
	})
}

func (m *module) handleStateKeyPool(w http.ResponseWriter, r *http.Request) {
	gw, err := m.loadConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// 2026-05-20 design change: failed keys are SHOWN (not hidden), with
	// the runtime view's status="decrypt_failed" + status_reason overlaid
	// onto the publisher-sent entries. This matches how the gateway's
	// in-memory keypool actually presents them (Status=PoolKeyStatusDecryptFailed)
	// — operators need to see broken keys to diagnose them, not have
	// them filtered out of the view.
	failedKeyMeta := collectFailedDecryptKeyMeta(m.deps.Loader)
	raw, _ := json.Marshal(gw.KeyPools)
	var poolsView any
	_ = json.Unmarshal(raw, &poolsView)
	overlayDecryptFailedStatus(poolsView, failedKeyMeta)
	MaskJSONInPlace(poolsView)
	writeJSON(w, http.StatusOK, map[string]any{
		"keypools":            poolsView,
		"count":               len(gw.KeyPools),
		"decrypt_failed_keys": len(failedKeyMeta),
	})
}

// failedKeyDetail carries the per-key forensic info admindebug overlays
// onto the publisher-view JSON. Sourced from KMSRetry.Snapshot() entries.
type failedKeyDetail struct {
	StatusReason string
	Attempts     int
}

// collectFailedDecryptKeyMeta returns KeyID -> { reason, attempts } for
// every key currently in the KMSRetry queue. Empty for nil loader/tracker.
func collectFailedDecryptKeyMeta(loader *configsync.ConfigLoader) map[string]failedKeyDetail {
	out := make(map[string]failedKeyDetail)
	if loader == nil || loader.KMSRetry == nil {
		return out
	}
	for _, e := range loader.KMSRetry.Snapshot() {
		out[e.KeyID] = failedKeyDetail{StatusReason: e.LastError, Attempts: e.AttemptCount}
	}
	return out
}

// overlayDecryptFailedStatus walks the JSON-decoded keypools view and
// for every entry whose KeyID is in failedKeyMeta:
//   - sets status="decrypt_failed"
//   - adds status_reason="<error>"
//   - adds attempts=<retry count>
//
// Does nothing if failedKeyMeta is empty. Mutates poolsView in place
// (the caller round-tripped through json.Marshal so the underlying
// configsync structs are untouched).
func overlayDecryptFailedStatus(poolsView any, failedKeyMeta map[string]failedKeyDetail) {
	if len(failedKeyMeta) == 0 {
		return
	}
	root, ok := poolsView.(map[string]any)
	if !ok {
		return
	}
	for _, providerView := range root {
		pool, ok := providerView.(map[string]any)
		if !ok {
			continue
		}
		entries, _ := pool["entries"].([]any)
		for _, e := range entries {
			entry, ok := e.(map[string]any)
			if !ok {
				continue
			}
			keyID, _ := entry["key_id"].(string)
			detail, failed := failedKeyMeta[keyID]
			if !failed {
				continue
			}
			entry["status"] = "decrypt_failed"
			entry["status_reason"] = detail.StatusReason
			entry["attempts"] = detail.Attempts
		}
	}
}

func (m *module) handleStatePlatform(w http.ResponseWriter, r *http.Request) {
	gw, err := m.loadConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if gw.Platform == nil {
		writeJSON(w, http.StatusOK, map[string]any{"platform": nil})
		return
	}
	raw, _ := json.Marshal(gw.Platform)
	var pc any
	_ = json.Unmarshal(raw, &pc)
	MaskJSONInPlace(pc)
	writeJSON(w, http.StatusOK, map[string]any{"platform": pc})
}

func (m *module) handleStateProfiles(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{
		"known_api_types":  registeredAPITypesImpl(),
		"api_type_aliases": providerprofile.RegisteredAPITypeAliases(),
		"profile_list":     []string{},
	}
	if m.deps.Profiles != nil {
		out["profile_list"] = m.deps.Profiles.List()
	}
	writeJSON(w, http.StatusOK, out)
}

func (m *module) handleStateSecurity(w http.ResponseWriter, r *http.Request) {
	gw, err := m.loadConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := map[string]any{
		"revoked_keys": []string{},
		"blocked_ips":  []string{},
	}
	if gw.Security != nil {
		out["revoked_keys"] = gw.Security.RevokedKeys
		out["blocked_ips"] = gw.Security.BlockedIPs
	}
	writeJSON(w, http.StatusOK, out)
}

// handleStateKeyMeta serves the UserKey tab. Two modes:
//
//   - no query param → HGETALL gw:keymeta (the publisher V2 Hash, field=
//     HMAC-SHA256 hash of the raw client key). Returns a map keyed by hash
//     so the UI can render a list / filter / pick rows to expand. Goes
//     straight to Redis (no L1 LRU) so the operator sees authoritative
//     state. The HGETALL is bounded by the keymeta count which is the
//     business-key count — admindebug is debug-only, no production
//     traffic, so even tens of thousands is acceptable.
//
//   - ?hash=<64-hex> → HGet gw:keymeta field=hash. Used by the UI as a
//     "show this row's JSON" detail panel. Older code (pre PR-22F) read
//     "gw:keymeta:"+hash as a STRING key, which was the V1 schema before
//     publisher V2 consolidated keymeta into a single Hash. That STRING
//     never existed in V2 deployments, so the endpoint was returning
//     "not found" for every lookup — fixed here.
func (m *module) handleStateKeyMeta(w http.ResponseWriter, r *http.Request) {
	hash := strings.TrimSpace(r.URL.Query().Get("hash"))
	if hash == "" {
		m.handleStateKeyMetaAll(w, r)
		return
	}
	val, err := m.deps.Redis.HGet(r.Context(), "gw:keymeta", hash)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"hash":  hash,
			"found": false,
			"error": err.Error(),
		})
		return
	}
	var km any
	if jerr := json.Unmarshal([]byte(val), &km); jerr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"hash":      hash,
			"found":     true,
			"raw":       val,
			"parse_err": jerr.Error(),
		})
		return
	}
	MaskJSONInPlace(km)
	writeJSON(w, http.StatusOK, map[string]any{
		"hash":  hash,
		"found": true,
		"meta":  km,
	})
}

// handleStateKeyMetaAll returns every keymeta currently in Redis (HGETALL
// gw:keymeta), parsed + masked. Unlike Provider / Routes / ModelCatalog,
// gateway does NOT cache keymeta in-memory (only an LRU populated on
// demand) so there's no "in-memory snapshot to diff against" — the UI
// shows just the Redis-side state.
func (m *module) handleStateKeyMetaAll(w http.ResponseWriter, r *http.Request) {
	raw, err := m.deps.Redis.HGetAll(r.Context(), "gw:keymeta")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make(map[string]any, len(raw))
	for hash, body := range raw {
		var km any
		if jerr := json.Unmarshal([]byte(body), &km); jerr != nil {
			// Malformed JSON — surface the parse error inline so operators
			// see exactly which row publisher wrote in a bad shape.
			out[hash] = map[string]any{"_parse_err": jerr.Error(), "_raw": body}
			continue
		}
		MaskJSONInPlace(km)
		out[hash] = km
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"keymetas": out,
		"count":    len(out),
	})
}
