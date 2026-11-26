package main

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"os"
	"strings"

	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/runtime"
)

// adminKillSwitchHandler exposes the kill-switch registry on the
// business port under /control/v1/*. Two endpoints:
//
//	GET  /control/v1/kill_switches            — snapshot all registered switches
//	POST /control/v1/kill_switches/{name...}  — flip one switch
//
// Authentication: shared GATEWAY_ADMIN_SECRET via Authorization Bearer
// header (constant-time compare to defeat timing oracles). When the
// secret is unset the handler returns 503 (consistent with the existing
// admin shadow handler — a missing secret is visible, not silently open).
//
// POST body:
//
//	{ "enabled": true, "operator": "alice@corp", "reason": "kafka outage" }
//
// Both `operator` and `reason` are recorded in slog + OpsEvent for audit.
type adminKillSwitchHandler struct {
	registry *runtime.KillSwitchRegistry
	secret   string
}

func newAdminKillSwitchHandler(registry *runtime.KillSwitchRegistry) *adminKillSwitchHandler {
	return &adminKillSwitchHandler{
		registry: registry,
		secret:   os.Getenv("GATEWAY_ADMIN_SECRET"),
	}
}

func (h *adminKillSwitchHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.registry == nil {
		http.Error(w, "kill switch registry not wired", http.StatusServiceUnavailable)
		return
	}
	if h.secret == "" {
		http.Error(w, "GATEWAY_ADMIN_SECRET not configured", http.StatusServiceUnavailable)
		return
	}
	if !h.authenticate(r) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="gateway-admin"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		h.handleSnapshot(w, r)
	case http.MethodPost, http.MethodPut:
		h.handleSet(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *adminKillSwitchHandler) authenticate(r *http.Request) bool {
	auth := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(auth, prefix) {
		return false
	}
	provided := strings.TrimSpace(auth[len(prefix):])
	if provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(h.secret)) == 1
}

func (h *adminKillSwitchHandler) handleSnapshot(w http.ResponseWriter, _ *http.Request) {
	snap := h.registry.Snapshot()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"switches": snap,
		"op_mode":  observe.GetOperationMode().String(),
	})
}

type killSwitchSetRequest struct {
	Enabled  bool   `json:"enabled"`
	Operator string `json:"operator"`
	Reason   string `json:"reason"`
}

func (h *adminKillSwitchHandler) handleSet(w http.ResponseWriter, r *http.Request) {
	// Switch name lives in the URL path after the prefix.
	const prefix = "/control/v1/kill_switches/"
	name := strings.TrimPrefix(r.URL.Path, prefix)
	if name == "" || name == r.URL.Path {
		http.Error(w, "missing switch name in URL path", http.StatusBadRequest)
		return
	}

	var req killSwitchSetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if req.Operator == "" {
		http.Error(w, "operator field is required for audit", http.StatusBadRequest)
		return
	}
	if req.Reason == "" {
		http.Error(w, "reason field is required for audit", http.StatusBadRequest)
		return
	}

	if err := h.registry.Set(r.Context(), name, req.Enabled, req.Operator, req.Reason); err != nil {
		if err == runtime.ErrUnknownKillSwitch {
			http.Error(w, "unknown switch: "+name, http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name":    name,
		"enabled": req.Enabled,
	})
}
