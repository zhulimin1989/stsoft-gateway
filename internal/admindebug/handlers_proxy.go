package admindebug

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
)

// handleProxy forwards /admindebug/proxy/publisher/* to the configured
// publisher base URL with the publisher admin-service Bearer token
// attached. The browser only knows the gateway admin token; the
// gateway-side proxy transparently swaps in the publisher token so the
// UI can drive both surfaces with one credential.
//
// Path rewrite: /admindebug/proxy/publisher/<rest> → <publisher>/<rest>.
// Methods, query string, body forwarded verbatim.
func (m *module) handleProxy(w http.ResponseWriter, r *http.Request) {
	if m.deps.PublisherURL == "" {
		writeError(w, http.StatusServiceUnavailable, "PUBLISHER_URL not configured for proxy")
		return
	}
	if m.deps.PublisherToken == "" {
		writeError(w, http.StatusServiceUnavailable, "PUBLISHER_TOKEN not configured for proxy")
		return
	}
	const prefix = "/admindebug/proxy/publisher/"
	rest := strings.TrimPrefix(r.URL.Path, prefix)
	target := strings.TrimRight(m.deps.PublisherURL, "/") + "/" + rest
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}

	body, _ := io.ReadAll(r.Body)
	_ = r.Body.Close()

	req, err := http.NewRequestWithContext(r.Context(), r.Method, target, strings.NewReader(string(body)))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "build proxy request: "+err.Error())
		return
	}
	for k, vv := range r.Header {
		if strings.EqualFold(k, "Authorization") || strings.EqualFold(k, "Host") {
			continue
		}
		for _, v := range vv {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Authorization", "Bearer "+m.deps.PublisherToken)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "proxy upstream failed: "+err.Error())
		return
	}
	defer resp.Body.Close()
	for k, vv := range resp.Header {
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
	slog.Warn("admin debug proxy", "method", r.Method, "target", target, "status", resp.StatusCode)
}
