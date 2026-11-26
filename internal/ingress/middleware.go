package ingress

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	respkg "github.com/tokenplatform/gateway/internal/response"
)

type requestIDKey struct{}

// RequestIDMiddleware generates an internal request ID and stores it in request context.
// Design ref: review-1 问题2 — 统一 Request ID，只生成一次
func RequestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		internalID := uuid.New().String()

		if clientID := canonicalClientRequestID(r.Header); clientID != "" {
			w.Header().Set("X-Client-Request-ID", clientID)
		}

		w.Header().Set("X-Request-ID", internalID)

		// Store in request context so downstream can read it
		ctx := context.WithValue(r.Context(), requestIDKey{}, internalID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// GetRequestID retrieves the internal request ID from the request context.
func GetRequestID(r *http.Request) string {
	if id, ok := r.Context().Value(requestIDKey{}).(string); ok {
		return id
	}
	return ""
}

type traceIDKey struct{}

// TracePropagationMiddleware extracts the W3C traceparent header's trace_id
// segment so downstream code can stamp it on rc.ScopeAttrs["trace_id"] and
// every gateway event carries it. Lets external OTEL / Jaeger / Tempo systems
// join their distributed traces with gateway events without the gateway
// having to own the trace framework itself. Audit §7 #1, 2026-05-24.
//
// Spec: https://www.w3.org/TR/trace-context/#traceparent-header
//
// Format: {version}-{trace_id}-{parent_id}-{flags}
//
//	version:   2 hex chars
//	trace_id:  32 hex chars  ← extracted
//	parent_id: 16 hex chars
//	flags:     2 hex chars
//
// Malformed headers / all-zero trace_id are silently dropped so misbehaving
// clients don't pollute downstream join keys.
func TracePropagationMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if traceID := parseTraceparent(r.Header.Get("traceparent")); traceID != "" {
			ctx := context.WithValue(r.Context(), traceIDKey{}, traceID)
			r = r.WithContext(ctx)
		}
		next.ServeHTTP(w, r)
	})
}

// GetTraceID retrieves the W3C trace_id (32 hex chars) extracted from the
// traceparent header. Empty when the header was absent or malformed.
func GetTraceID(r *http.Request) string {
	if id, ok := r.Context().Value(traceIDKey{}).(string); ok {
		return id
	}
	return ""
}

// applyHTTPMetadata copies the per-request metadata that middlewares have
// stamped on r.Context() (request_id from RequestIDMiddleware, trace_id from
// TracePropagationMiddleware) onto rc. Centralised so every decoder /
// handler entrypoint does the same thing and we don't sprinkle GetXxx(r)
// inline reads across the codebase.
func applyHTTPMetadata(rc *model.RequestContext, r *http.Request) {
	if rc == nil {
		return
	}
	if id := GetRequestID(r); id != "" {
		rc.RequestID = id
	}
	if traceID := GetTraceID(r); traceID != "" {
		rc.TraceID = traceID
	}
}

// parseTraceparent extracts the trace_id segment of a W3C traceparent
// header. Returns "" for any malformed input or for the explicitly
// invalid all-zero trace_id.
func parseTraceparent(h string) string {
	if h == "" {
		return ""
	}
	// version(2) - trace_id(32) - parent_id(16) - flags(2) = 4 segments
	parts := strings.Split(h, "-")
	if len(parts) != 4 {
		return ""
	}
	version, traceID, parentID, flags := parts[0], parts[1], parts[2], parts[3]
	if len(version) != 2 || !isHex(version) {
		return ""
	}
	if len(traceID) != 32 || !isHex(traceID) {
		return ""
	}
	if len(parentID) != 16 || !isHex(parentID) {
		return ""
	}
	if len(flags) != 2 || !isHex(flags) {
		return ""
	}
	// All-zero trace_id is explicitly invalid per W3C spec.
	if traceID == "00000000000000000000000000000000" {
		return ""
	}
	return traceID
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// RecoverMiddleware catches panics and returns a standard 500 error.
func RecoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := recover(); err != nil {
				reqID := w.Header().Get("X-Request-ID")
				clientReqID := canonicalClientRequestID(r.Header)
				panicFields := []any{
					"request_id", reqID,
					"method", r.Method,
					"path", r.URL.Path,
					"remote_addr", r.RemoteAddr,
					"error", err,
					"stack", string(debug.Stack()),
				}
				if clientReqID != "" {
					panicFields = append(panicFields, "client_request_id", clientReqID)
				}
				slog.Error("panic recovered", panicFields...)
				respkg.WriteProtocolErrorForPath(w, r.URL.Path, model.ErrInternal.WithRequestID(reqID))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// BodySizeMiddleware rejects requests with body larger than maxBytes.
func BodySizeMiddleware(maxBytes int64) func(http.Handler) http.Handler {
	return BodySizeMiddlewareFunc(func() int64 { return maxBytes })
}

// BodySizeMiddlewareFunc rejects requests with a limit read at request time.
// This backs PlatformConfig.max_body_size hot updates while keeping the
// fixed-value BodySizeMiddleware helper for focused middleware tests.
func BodySizeMiddlewareFunc(maxBytesFn func() int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			maxBytes := int64(0)
			if maxBytesFn != nil {
				maxBytes = maxBytesFn()
			}
			if r.ContentLength > maxBytes {
				// 2026-05-25: this rejects BEFORE rc construction so we
				// can't go through rc.MarkFailure; inline slog instead
				// so SRE can see "413 payload_too_large + the actual
				// size" without grepping middleware source.
				slog.Warn("body size limit exceeded, request rejected",
					"path", r.URL.Path,
					"method", r.Method,
					"actual_size", r.ContentLength,
					"max_allowed", maxBytes,
					"client_ip", RealIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), currentTrustedProxies()),
					"user_agent", r.Header.Get("User-Agent"),
				)
				respkg.WriteProtocolErrorForPath(w, r.URL.Path, model.ErrPayloadTooLarge)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
			next.ServeHTTP(w, r)
		})
	}
}

// AccessLogMiddleware logs request entry and exit.
func AccessLogMiddleware(metrics observe.MetricsRecorder) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			reqID := w.Header().Get("X-Request-ID")
			// 2026-05-25: emit client_request_id (read directly from
			// incoming request) so the access log carries both the
			// internal correlation id and the one the caller can search
			// for in their own systems.
			clientReqID := canonicalClientRequestID(r.Header)

			// 2026-05-25: 主链路只留异常返回的日志,正常进入打 Debug。
			// 计数指标走 metrics(下面 RecordRequest)。
			// 2026-05-26: hot-path slog.Debug 关闭 — inFields 一起注释。
			// inFields := []any{
			// 	"request_id", reqID,
			// 	"method", r.Method,
			// 	"path", r.URL.Path,
			// 	"remote_addr", r.RemoteAddr,
			// 	"content_length", r.ContentLength,
			// }
			// if clientReqID != "" {
			// 	inFields = append(inFields, "client_request_id", clientReqID)
			// }
			// slog.Debug("request_in", inFields...)

			rw := &statusWriter{ResponseWriter: w, statusCode: http.StatusOK}
			next.ServeHTTP(rw, r)

			metrics.RecordRequest(normalizePathLabel(r.URL.Path), statusClassLabel(rw.statusCode), time.Since(start).Seconds())

			outFields := []any{
				"request_id", reqID,
				"status", rw.statusCode,
				"latency_ms", time.Since(start).Milliseconds(),
			}
			if clientReqID != "" {
				outFields = append(outFields, "client_request_id", clientReqID)
			}
			// 异常返回 (>=400) 仍打 Warn。
			// 2026-05-26: 成功路径 Debug 关闭。
			if rw.statusCode >= 400 {
				slog.Warn("request_out", outFields...)
			}
			// else {
			// 	slog.Debug("request_out", outFields...)
			// }
		})
	}
}

type statusWriter struct {
	http.ResponseWriter
	statusCode int
}

func (sw *statusWriter) WriteHeader(code int) {
	sw.statusCode = code
	sw.ResponseWriter.WriteHeader(code)
}

func (sw *statusWriter) Unwrap() http.ResponseWriter {
	return sw.ResponseWriter
}

func (sw *statusWriter) Flush() {
	if f, ok := sw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// protocolErrorBufferingWriter intercepts the inner handler's response. If
// the inner handler emits Go's stdlib 404/405 (text/plain "Not Found" /
// "Method Not Allowed"), the buffered output is discarded and the wrapping
// middleware writes a protocol-aware JSON envelope instead. Any other
// status streams through untouched (modulo a one-time WriteHeader replay).
//
// Implementation note: we only buffer the body for the 404/405 statuses
// emitted by ServeMux — buffering all responses would break streaming.
// We snapshot status + content-type at WriteHeader time; if status is
// 404/405 AND content-type starts with text/plain, we lock into
// "discard + envelope rewrite" mode. Any other code path is a passthrough.
type protocolErrorBufferingWriter struct {
	http.ResponseWriter
	status       int
	contentType  string
	allowHeader  string
	wroteHeader  bool
	discardBody  bool
	innerHeaders http.Header
}

func newProtocolErrorBufferingWriter(w http.ResponseWriter) *protocolErrorBufferingWriter {
	return &protocolErrorBufferingWriter{
		ResponseWriter: w,
		innerHeaders:   make(http.Header),
	}
}

func (p *protocolErrorBufferingWriter) Header() http.Header {
	if p.wroteHeader {
		return p.ResponseWriter.Header()
	}
	return p.innerHeaders
}

func (p *protocolErrorBufferingWriter) WriteHeader(status int) {
	if p.wroteHeader {
		return
	}
	p.wroteHeader = true
	p.status = status
	p.contentType = p.innerHeaders.Get("Content-Type")
	p.allowHeader = p.innerHeaders.Get("Allow")

	// Defer rewrite for the two Go stdlib auto-emitted error statuses.
	if (status == http.StatusNotFound || status == http.StatusMethodNotAllowed) &&
		strings.HasPrefix(p.contentType, "text/plain") {
		p.discardBody = true
		return
	}
	// Otherwise pass headers through and unlock body streaming.
	for k, v := range p.innerHeaders {
		p.ResponseWriter.Header()[k] = v
	}
	p.ResponseWriter.WriteHeader(status)
}

func (p *protocolErrorBufferingWriter) Write(b []byte) (int, error) {
	if !p.wroteHeader {
		p.WriteHeader(http.StatusOK)
	}
	if p.discardBody {
		// Body is the Go stdlib "Method Not Allowed\n" / "404 page not
		// found\n" string; throw it away — caller emits envelope below.
		return len(b), nil
	}
	return p.ResponseWriter.Write(b)
}

func (p *protocolErrorBufferingWriter) Flush() {
	if f, ok := p.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (p *protocolErrorBufferingWriter) Unwrap() http.ResponseWriter {
	return p.ResponseWriter
}

// ProtocolErrorFallback wraps the mux so Go ServeMux's stdlib 404/405
// (text/plain "Not Found" / "Method Not Allowed") becomes a
// protocol-aware JSON envelope (BUG-1). Without this layer Anthropic /
// Gemini / OpenAI SDKs receive an unparseable text body on
// path/method mismatch and raise generic exceptions instead of typed
// APIError. The protocol writer (`WriteProtocolErrorForPath`) chooses
// the envelope by URL path prefix — so `/v1/messages*` → Anthropic
// shape, `/v1beta/models/*` → Google RPC shape, everything else →
// OpenAI flat shape.
func ProtocolErrorFallback(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pw := newProtocolErrorBufferingWriter(w)
		next.ServeHTTP(pw, r)

		if !pw.discardBody {
			// Either a 2xx/3xx/explicit-app-error was streamed through, or
			// the handler never wrote anything. In the latter case Go's
			// http will already have written an empty 200 from the outer
			// recorder — nothing to do.
			return
		}

		// Stdlib 404/405 caught — emit protocol envelope. Preserve the
		// Allow: header on 405 because clients expect it per RFC 9110.
		if pw.allowHeader != "" {
			w.Header().Set("Allow", pw.allowHeader)
		}
		var apiErr *model.APIError
		switch pw.status {
		case http.StatusMethodNotAllowed:
			apiErr = model.ErrMethodNotAllowed
		case http.StatusNotFound:
			apiErr = model.ErrNotFound
		default:
			apiErr = model.ErrInternal
		}
		respkg.WriteProtocolErrorForPath(w, r.URL.Path, apiErr)
	})
}

// RejectMultipleAuthHeaders rejects ambiguous client authentication before it
// reaches the auth chain. RFC 9110 §11.6.2 still requires a single
// Authorization field, so same-name duplicates are always rejected. Distinct
// credential sources are also rejected, with one deliberately narrow
// compatibility exception: Authorization: Bearer T plus X-Api-Key: T is a
// redundant expression of the same credential and is safe to admit.
//
// Rejects 400 multiple_authorization_headers when ANY of:
//
//   - same-name dup: Authorization × 2, X-Api-Key × 2, X-Goog-Api-Key × 2
//   - conflicting cross-scheme: Authorization + X-Api-Key with different or
//     malformed values, Authorization + X-Goog-Api-Key,
//     X-Api-Key + X-Goog-Api-Key, or any header + query ?key=
//
// Defence in depth: gateway picks the first value via ExtractAPIKey, but if a
// reverse proxy disagrees (some merge headers, some pick last) the request
// smuggling vector reopens. Reject at ingress edge so the inconsistency never
// reaches downstream auth.
//
// B-13 (2026-05-23 P-51): conflicting cross-scheme dual auth was historically
// accepted first-wins. Keep rejecting that identity-confusion case; accepting
// the equivalent-token pair does not reintroduce it because every parser sees
// the same customer credential.
func RejectMultipleAuthHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// (1) reject same-name duplicates first — these are the canonical
		//     RFC 9110 violation.
		for _, name := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
			if len(r.Header.Values(name)) > 1 {
				slog.Warn("duplicate auth header, request rejected",
					"path", r.URL.Path,
					"method", r.Method,
					"header_name", name,
					"count", len(r.Header.Values(name)),
					"client_ip", RealIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), currentTrustedProxies()),
				)
				respkg.WriteProtocolErrorForPath(w, r.URL.Path, model.ErrMultipleAuthHeaders)
				return
			}
		}
		// (2) reject cross-scheme — count distinct credential sources.
		sources := 0
		if len(r.Header.Values("Authorization")) > 0 {
			sources++
		}
		if len(r.Header.Values("X-Api-Key")) > 0 {
			sources++
		}
		if len(r.Header.Values("X-Goog-Api-Key")) > 0 {
			sources++
		}
		// Gemini-style ?key= query parameter is another credential source
		// only on business/API paths. Admin/debug endpoints also use ordinary
		// query parameters named "key" for Redis inspection
		// (/admindebug/redis/inspect?key=gw:model_catalog) while authenticating
		// with GATEWAY_ADMIN_SECRET in Authorization. Counting that as a second
		// API credential blocks the debug surface before its own auth handler.
		if r.URL != nil && r.URL.Query().Get("key") != "" && countsQueryKeyAsCredential(r.URL.Path) {
			sources++
		}
		equivalentBearerAndXAPIKey := sources == 2 && auth.HasEquivalentBearerAndXAPIKey(r)
		if sources > 1 && !equivalentBearerAndXAPIKey {
			// Cross-scheme dual auth — list which schemes were detected
			// so SDK / proxy authors can fix their request shape.
			schemes := make([]string, 0, 4)
			if len(r.Header.Values("Authorization")) > 0 {
				schemes = append(schemes, "Authorization")
			}
			if len(r.Header.Values("X-Api-Key")) > 0 {
				schemes = append(schemes, "X-Api-Key")
			}
			if len(r.Header.Values("X-Goog-Api-Key")) > 0 {
				schemes = append(schemes, "X-Goog-Api-Key")
			}
			if r.URL != nil && r.URL.Query().Get("key") != "" && countsQueryKeyAsCredential(r.URL.Path) {
				schemes = append(schemes, "query?key")
			}
			slog.Warn("multiple auth schemes, request rejected",
				"path", r.URL.Path,
				"method", r.Method,
				"schemes", schemes,
				"client_ip", RealIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), currentTrustedProxies()),
			)
			respkg.WriteProtocolErrorForPath(w, r.URL.Path, model.ErrMultipleAuthHeaders)
			return
		}
		if equivalentBearerAndXAPIKey {
			// Canonicalize before the auth chain. Every current checker gives
			// Authorization priority, and deleting the redundant source keeps a
			// future checker from accidentally interpreting the same request by a
			// different precedence rule.
			r.Header.Del("X-Api-Key")
		}
		next.ServeHTTP(w, r)
	})
}

func countsQueryKeyAsCredential(path string) bool {
	switch {
	case strings.HasPrefix(path, "/admindebug/"):
		return false
	case strings.HasPrefix(path, "/control/"):
		return false
	case strings.HasPrefix(path, "/metrics"):
		return false
	case strings.HasPrefix(path, "/debug/"):
		return false
	default:
		return true
	}
}

// MaxConnectionsMiddleware limits the number of concurrent in-flight requests.
// Prevents fd exhaustion under extreme load. Rejects with 503 when full.
func MaxConnectionsMiddleware(maxConns int64, metrics observe.MetricsRecorder) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			current := ConnectionMetrics.ActiveRequests.Add(1)
			metrics.IncInflight()
			defer func() {
				ConnectionMetrics.ActiveRequests.Add(-1)
				metrics.DecInflight()
			}()

			if current > maxConns {
				// 2026-05-25: log the actual current vs max so oncall can
				// distinguish "real saturation" (current really at max) from
				// "leaked counter" (current >> max with low actual load —
				// indicates the connection_count atomic is being incremented
				// faster than decremented somewhere; see e.g. the
				// platform-CC counter pollution incident on 2026-05-23).
				slog.Warn("max connections exceeded, request rejected",
					"path", r.URL.Path,
					"method", r.Method,
					"current", current,
					"max_allowed", maxConns,
					"client_ip", RealIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), currentTrustedProxies()),
				)
				respkg.WriteProtocolErrorForPath(w, r.URL.Path, model.ErrLocalRateLimited)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Chain applies middleware in order (first = outermost).
func Chain(handler http.Handler, middlewares ...func(http.Handler) http.Handler) http.Handler {
	for i := len(middlewares) - 1; i >= 0; i-- {
		handler = middlewares[i](handler)
	}
	return handler
}

// normalizePathLabel returns a low-cardinality path label for Prometheus.
func normalizePathLabel(path string) string {
	switch {
	case path == "/v1/chat/completions":
		return "chat_completions"
	case path == "/v1/responses":
		return "responses"
	case path == "/v1/messages":
		return "messages"
	case path == "/v1/messages/count_tokens":
		return "count_tokens"
	case path == "/v1/embeddings":
		return "embeddings"
	case path == "/v1/rerank":
		return "rerank"
	case path == "/v1/models" || path == "/models" || path == "/v1/v1/models":
		return "models"
	case strings.HasPrefix(path, "/v1beta/models/"):
		return "gemini_generate"
	case path == "/health":
		return "health"
	case path == "/live":
		return "live"
	case path == "/ready":
		return "ready"
	default:
		return "other"
	}
}

// statusClassLabel maps HTTP status code to a class string.
func statusClassLabel(code int) string {
	switch {
	case code < 200:
		return "1xx"
	case code < 300:
		return "2xx"
	case code < 400:
		return "3xx"
	case code < 500:
		return "4xx"
	default:
		return "5xx"
	}
}

// LoopbackOnly wraps a handler so that only requests originating from a
// loopback address (127.0.0.0/8 or ::1) can reach it. Anything else gets
// 403. Designed for the merged-port mode where /metrics and /debug/pprof
// share the business listener — without this guard those endpoints would
// be publicly accessible (Prometheus QPS / token leaks, pprof heap dumps
// possibly containing in-flight raw keys, etc.).
//
// Reverse-proxy mode: when the gateway listens directly on the public
// interface, RemoteAddr is the real client and IsLoopback() works as-is.
// When there's a trusted reverse proxy in front (nginx / cloud LB), set
// `GATEWAY_LOOPBACK_TRUST_FORWARDED=true` — the middleware then trusts
// the right-most IP in `Forwarded` / `X-Forwarded-For` and treats it as
// the client. Only enable this where the LB is configured to strip any
// client-supplied forwarded headers; otherwise a malicious client can
// spoof loopback by setting `X-Forwarded-For: 127.0.0.1`.
//
// The auth-gated /control/* and /admindebug/* endpoints use Bearer
// secret comparison instead and don't need this wrapper.
func LoopbackOnly(next http.Handler) http.Handler {
	trustForwarded := os.Getenv("GATEWAY_LOOPBACK_TRUST_FORWARDED") == "true"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clientIP := remoteIP(r)
		if trustForwarded {
			if fwd := forwardedClientIP(r); fwd != "" {
				clientIP = fwd
			}
		}
		ip := net.ParseIP(clientIP)
		if ip == nil || !ip.IsLoopback() {
			http.Error(w, "forbidden: endpoint restricted to loopback", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// remoteIP returns the host portion of r.RemoteAddr without the port.
// Falls back to RemoteAddr verbatim if SplitHostPort fails (which itself
// is enough to fail the IsLoopback check downstream, so it's safe).
func remoteIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// forwardedClientIP extracts the right-most non-empty IP from the
// X-Forwarded-For chain. Right-most because nginx-style proxies APPEND
// the immediate client's IP, so the right-most entry is the one the
// trusted proxy directly observed. Returns "" if no Forwarded header.
func forwardedClientIP(r *http.Request) string {
	xff := r.Header.Get("X-Forwarded-For")
	if xff == "" {
		return ""
	}
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip := strings.TrimSpace(parts[i])
		if ip != "" {
			return ip
		}
	}
	return ""
}

// ReadinessMiddleware rejects non-probe requests with 503 when ReadinessGate is false.
// This stops ALB from sending new connections during graceful drain.
// Probe paths (/live, /ready, /health) always pass through.
func ReadinessMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/live" || p == "/ready" || p == "/health" {
			next.ServeHTTP(w, r)
			return
		}
		if !IsReady() {
			w.Header().Set("Retry-After", "10")
			// Audit fix (2026-05-20): Type aligned to OpenAI canonical 5-class
			// taxonomy. Pre-fix "service_unavailable" was an orphan string
			// not in {invalid_request_error, authentication_error,
			// permission_error, rate_limit_error, server_error} — clients
			// classifying on Type would fall into the unknown bucket and
			// skip the standard 503-retry behavior. Code "draining" carries
			// the load-bearing identifier for ops drains; HTTP 503 +
			// Retry-After header still drive client retry timing.
			// Client-facing wording stays neutral — "draining" is
			// gateway-internal jargon for graceful-shutdown / startup
			// readiness gate and was confusing to API consumers. Code
			// "draining" stays for ops dashboards / log greps; HTTP 503
			// + Retry-After: 10 still drive client retry timing.
			respkg.WriteProtocolErrorForPath(w, r.URL.Path, &model.APIError{
				HTTPStatus: http.StatusServiceUnavailable,
				Type:       "server_error",
				Code:       "draining",
				Message:    "Server is temporarily unavailable, please retry",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// BillingOutletMiddleware rejects new business requests after a
// billing_required emitter reports that both Kafka and its PostgreSQL outbox
// failed. Probe/metrics traffic remains reachable for Kubernetes and SREs.
func BillingOutletMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/live", "/livez", "/ready", "/readyz", "/health", "/metrics":
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/control/") ||
			strings.HasPrefix(r.URL.Path, "/admindebug/") ||
			strings.HasPrefix(r.URL.Path, "/debug/") {
			next.ServeHTTP(w, r)
			return
		}
		if !IsBillingOutletAvailable() {
			w.Header().Set("Retry-After", "10")
			respkg.WriteProtocolErrorForPath(w, r.URL.Path, &model.APIError{
				HTTPStatus: http.StatusServiceUnavailable,
				Type:       "server_error",
				Code:       "billing_outlet_unavailable",
				Message:    "Server is temporarily unavailable, please retry",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}
