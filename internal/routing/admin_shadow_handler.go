package routing

import (
	"encoding/json"
	"net/http"
)

// AdminShadowResponse is the JSON shape returned by GET /control/routing/shadow.
// control-server's live view consumes this directly — keep field names
// stable across repos.
type AdminShadowResponse struct {
	Region string                       `json:"region"`
	Scopes map[string]ShadowEntryDTO    `json:"scopes"`
}

// ShadowEntryDTO is the wire form of ShadowEntry — it intentionally
// duplicates the struct rather than reusing it so we can evolve the wire
// format independently from the in-memory representation. Fields match
// design doc §7.2.C.
type ShadowEntryDTO struct {
	P50Ms          int     `json:"p50_ms"`
	P95Ms          int     `json:"p95_ms"`
	TTFBP50Ms      int     `json:"ttfb_p50_ms"`
	MeanMs         int     `json:"mean_ms"`
	FailureRate    float64 `json:"failure_rate"`
	LastSeenUnixMs int64   `json:"last_seen_unix_ms"`
	BoundsVersion  int     `json:"bounds_version"`
	Fresh          bool    `json:"fresh"`
}

// AdminShadowHandler exposes the current in-memory ClusterShadow as JSON.
// Per design doc §7.2.B:
//   - shared-secret header X-Gateway-Admin-Secret; empty secret = 503
//     (operator must opt in explicitly)
//   - returns ClusterShadow snapshot only — never raw dirty data
//   - GET only
//
// Mounted on the business HTTP mux (single-port deployment) at
// /control/routing/shadow. LB rules must restrict this path to internal
// callers (control-server); secret check is the only auth gate.
type AdminShadowHandler struct {
	shadow ClusterShadow
	secret string
	region string
}

// NewAdminShadowHandler constructs the handler. secret="" means the
// endpoint is disabled (returns 503 to make the misconfiguration visible
// rather than silently exposing data).
func NewAdminShadowHandler(shadow ClusterShadow, secret, region string) *AdminShadowHandler {
	return &AdminShadowHandler{shadow: shadow, secret: secret, region: region}
}

func (h *AdminShadowHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.secret == "" {
		http.Error(w, "admin shadow endpoint disabled: X-Gateway-Admin-Secret not configured", http.StatusServiceUnavailable)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	provided := r.Header.Get("X-Gateway-Admin-Secret")
	if provided == "" || provided != h.secret {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.shadow == nil {
		http.Error(w, "cluster shadow not initialised (shadow_mode=off)", http.StatusServiceUnavailable)
		return
	}

	resp := AdminShadowResponse{
		Region: h.region,
		Scopes: map[string]ShadowEntryDTO{},
	}
	for _, scope := range h.shadow.AllScopes() {
		entry, ok := h.shadow.Get(scope)
		if !ok {
			continue
		}
		resp.Scopes[ScopeKey(scope)] = ShadowEntryDTO{
			P50Ms:          entry.P50Ms,
			P95Ms:          entry.P95Ms,
			TTFBP50Ms:      entry.TTFBP50Ms,
			MeanMs:         entry.MeanMs,
			FailureRate:    entry.FailureRate,
			LastSeenUnixMs: entry.LastSeenUnixMs,
			BoundsVersion:  entry.BoundsVersion,
			Fresh:          entry.Fresh,
		}
	}
	body, err := json.Marshal(resp)
	if err != nil {
		http.Error(w, "encode failure: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
