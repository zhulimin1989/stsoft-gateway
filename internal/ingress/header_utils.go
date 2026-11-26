package ingress

import "net/http"

func canonicalClientRequestID(h http.Header) string {
	for _, key := range []string{"X-Client-Request-ID", "X-Request-ID", "Request-ID"} {
		if value := h.Get(key); value != "" {
			return value
		}
	}
	return ""
}
