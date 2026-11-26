package admindebug

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

var (
	errMissingToken          = errors.New("admin debug: missing or malformed Authorization header")
	errInvalidToken          = errors.New("admin debug: invalid admin token")
	errWritesDisabled        = errors.New("admin debug: writes disabled (set GATEWAY_DEBUG_ALLOW_WRITES=true)")
	errPublisherPGNotConfigured = errors.New("admin debug: publisher PG DSN not configured")
)

// auth wraps h with Bearer-token verification against deps.AdminToken.
// Empty deps.AdminToken disables debug entirely with 503 so a forgotten
// token doesn't accidentally expose the surface.
func (m *module) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if m.deps.AdminToken == "" {
			writeError(w, http.StatusServiceUnavailable,
				"GATEWAY_ADMIN_SECRET not set; debug UI refuses to start without it")
			return
		}
		// Accept ?token= for convenience when loading the HTML page first
		// time (browser can't set Authorization header on the initial GET);
		// page subsequently uses Authorization header for AJAX calls.
		auth := r.Header.Get("Authorization")
		var token string
		switch {
		case strings.HasPrefix(auth, "Bearer "):
			token = strings.TrimPrefix(auth, "Bearer ")
		case r.URL.Query().Get("token") != "":
			token = r.URL.Query().Get("token")
		default:
			writeError(w, http.StatusUnauthorized, errMissingToken.Error())
			return
		}
		if token != m.deps.AdminToken {
			writeError(w, http.StatusForbidden, errInvalidToken.Error())
			return
		}
		h(w, r)
	}
}

// requireWrites refuses non-read operations unless AllowWrites is on.
func (m *module) requireWrites(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !m.deps.AllowWrites {
			writeError(w, http.StatusForbidden, errWritesDisabled.Error())
			return
		}
		h(w, r)
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"message": msg, "code": status},
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
