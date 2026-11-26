package ingress

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/jobid"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// Dispatcher is the interface for request dispatch (forwarding).
type Dispatcher interface {
	Dispatch(w http.ResponseWriter, r *http.Request, rc *model.RequestContext)
	ReleaseConcurrency(ctx context.Context, rc *model.RequestContext)
}

// authFailureRecorder is the minimal slice of auth.AbuseDetector that
// the server uses post-chain on 401/403 — exposing it as an interface
// lets tests swap in counting stubs without dragging in the full
// infra.RedisClient surface.
type authFailureRecorder interface {
	RecordAuthFailure(ctx context.Context, ip string)
	RecordAuthFailureWithRequest(ctx context.Context, ip, requestID, clientRequestID, keyID string)
}

// ProviderResolver exposes the provider registry lookup that /v1/models needs
// for dedicated upstream passthrough. Production wires configsync.ProviderRegistry
// so misses still use the existing Redis-backed fallback.
type ProviderResolver interface {
	Resolve(providerID string) (configsync.ProviderInfo, bool)
}

type RefundDrainGate interface {
	Begin(ctx context.Context, keyHash string) (blocked bool, err error)
	End(ctx context.Context, keyHash string) error
}

// ServerOptions holds optional configuration for the Server.
type ServerOptions struct {
	Catalog            *model.ModelCatalog
	DefaultTimeoutMs   int // non-streaming request deadline, default 60000ms
	StreamTimeoutMs    int // streaming request deadline, default 1800000ms (1800s)
	MaxClientTimeoutMs int // non-stream X-Request-Timeout cap, default 600000ms; production wires 240000ms
	AbuseDetector      *auth.AbuseDetector
	Metrics            observe.MetricsRecorder
	Emitter            observe.EventEmitter
	// Decoders selects which inbound protocols the server mounts. When nil
	// the server uses DefaultDecoderRegistry(). Set this to extend the
	// gateway with extra inbound protocols (or to slim down the default
	// set in tests) without forking server.go.
	Decoders *DecoderRegistry
	// SSEMaxConcurrent is the global cap on concurrent in-flight streaming
	// requests. 0 (default) ⇒ unlimited (legacy back-compat). T96.
	SSEMaxConcurrent int
	// RawBodyCaptureEnabled controls RawBodyEvent capture hooks. Default false
	// because captured payloads may contain user content.
	RawBodyCaptureEnabled bool
	// DedicatedCredentialCache is the shared decrypt cache used by the
	// dispatcher for dedicated upstream credentials. /v1/models must use the
	// same cache rather than creating an ingress-only decrypt path.
	DedicatedCredentialCache *model.DedicatedCredentialCache
	// ProviderResolver resolves dedicated endpoint provider_id values to
	// ProviderInfo, including base URL and protocol binding path/auth facts.
	ProviderResolver ProviderResolver
	// ProductRouteIndex is the compiled route_graph snapshot used by
	// /v1/models to mirror dispatch-time enforce visibility.
	ProductRouteIndex *configsync.ProductRouteIndex
	// ProductRouteEnforceEnabled is the deploy gate shared with dispatch.
	ProductRouteEnforceEnabled bool
	// IngressAssertions seeds the G7 gate→product assertion index
	// (ADR-0010 first layer), keyed by the decoder's static registration
	// pattern ("POST /v1/messages"). Hot updates go through
	// SetIngressAssertions. Phase A: no production wiring populates this
	// — only tests inject entries; every live gate stays unasserted.
	IngressAssertions map[string]model.GateAssertion
	// VideoJobCodec verifies/mints ADR-0017 video job ids. nil ⇒ the video
	// poll route fail-closes with 503 video_jobs_unavailable.
	VideoJobCodec *jobid.Codec
	// VideoJobRedis backs the video billing exactly-once claim and the
	// per-job poll interval bucket. nil / unreachable degrades per the
	// Phase 1 ladder in job_tasks.go (throttle fails open, billing skips).
	VideoJobRedis VideoJobRedis
	// KeyPool resolves the pinned upstream credential (payload.up_key_ref)
	// for the video poll route. nil ⇒ 503 upstream_credential_unavailable.
	KeyPool *model.KeyPool
	// VideoUsageExtractor is the injected response.ExtractArkVideoTaskUsage
	// seam (T5 branch); see the type doc in job_tasks.go.
	VideoUsageExtractor VideoUsageExtractor
	RefundDrainGate     RefundDrainGate
}

type serverRuntime struct {
	defaultTimeoutMs   int
	streamTimeoutMs    int
	maxClientTimeoutMs int
	maxBodySize        int64
}

// Server is the HTTP server for the gateway.
type Server struct {
	cfg        *infra.Config
	dispatcher Dispatcher
	authChain  *auth.Chain
	catalog    *model.ModelCatalog
	rt         atomic.Pointer[serverRuntime]
	mux        *http.ServeMux

	// livenessProbe is an optional deeper liveness check called by /livez.
	// When nil (default), /livez returns 200 unconditionally — sufficient
	// for "is the process responding". Set via SetLivenessProbe to wire
	// goroutine-count thresholds, runtime-tick heartbeats, or any other
	// wedge detector that warrants a k8s pod restart. 2026-05-24 audit
	// [A][4].
	livenessProbe atomic.Pointer[func() error]

	// abuseDetector accepts the concrete *auth.AbuseDetector in production
	// but is field-typed as the minimal interface it consumes so tests
	// can inject a recording stub without copying the 19-method
	// infra.RedisClient surface that auth.AbuseDetector requires.
	abuseDetector         authFailureRecorder // optional; called after auth 401/403
	metrics               observe.MetricsRecorder
	emitter               observe.EventEmitter
	decoders              *DecoderRegistry
	rawBodyCaptureEnabled bool
	dedicatedCreds        *model.DedicatedCredentialCache
	providerResolver      ProviderResolver
	// Video job pinned poll channel deps (ADR-0017) — see job_tasks.go.
	videoJobCodec       *jobid.Codec
	videoJobRedis       VideoJobRedis
	keyPool             *model.KeyPool
	videoUsageExtractor VideoUsageExtractor
	refundDrainGate     RefundDrainGate
	productRouteIndex   atomic.Pointer[configsync.ProductRouteIndex]
	productRouteEnforce atomic.Bool
	// ingressAssertions is the immutable G7 gate→product assertion
	// snapshot (map keyed by decoder static pattern). Swapped whole via
	// SetIngressAssertions — same atomic-snapshot discipline as
	// productRouteIndex. nil ⇒ no gate is asserted.
	ingressAssertions atomic.Pointer[map[string]model.GateAssertion]

	// T96 (2026-05-21): global SSE in-flight semaphore.
	// streamConcurrent counts currently active streaming requests; the
	// max is consulted on each acquire. 0 ⇒ unlimited (legacy default,
	// preserves behaviour for deployments that don't set the knob).
	// Atomic CAS in TryAcquireStream prevents race overshoot under
	// concurrent acquire.
	streamConcurrent    atomic.Int64
	streamMaxConcurrent atomic.Int64
}

// SetSSEMaxConcurrent updates the global cap on concurrent SSE in-flight
// requests. max <= 0 means unlimited. Safe under concurrent traffic — uses
// atomic store; in-flight requests continue using the old cap, future
// acquires see the new one.
func (s *Server) SetSSEMaxConcurrent(max int) {
	if max <= 0 {
		s.streamMaxConcurrent.Store(0)
		return
	}
	s.streamMaxConcurrent.Store(int64(max))
}

// TryAcquireStream reserves a slot in the SSE semaphore. Returns false if
// at cap; caller MUST respond 429 with Retry-After and skip dispatch.
// Returns true on success; caller MUST defer ReleaseStream() once the
// stream terminates (graceful or aborted).
func (s *Server) TryAcquireStream() bool {
	max := s.streamMaxConcurrent.Load()
	if max <= 0 {
		s.streamConcurrent.Add(1) // still track for graceful drain
		return true
	}
	// Optimistic increment + check-and-rollback. atomic.Add+rollback is
	// simpler than a CAS loop for this read-mostly counter and gives the
	// same correctness guarantee: at most `max` callers can observe
	// post-Add value ≤ max.
	if cur := s.streamConcurrent.Add(1); cur > max {
		s.streamConcurrent.Add(-1)
		return false
	}
	return true
}

// ReleaseStream decrements the semaphore. Idempotent only by convention —
// callers must pair exactly one Release with each successful TryAcquire.
func (s *Server) ReleaseStream() {
	s.streamConcurrent.Add(-1)
}

// NewServer creates a new gateway HTTP server.
func NewServer(cfg *infra.Config, dispatcher Dispatcher, authChain *auth.Chain, opts ...ServerOptions) *Server {
	if cfg == nil {
		cfg = &infra.Config{}
	}
	cfg.Server.ApplyDefaults()
	cfg.Limits.ApplyDefaults()
	rt := &serverRuntime{
		defaultTimeoutMs:   60000,
		streamTimeoutMs:    1800000,
		maxClientTimeoutMs: 600000,
		maxBodySize:        int64(cfg.Limits.MaxBodySize),
	}
	s := &Server{
		cfg: cfg, dispatcher: dispatcher, authChain: authChain,
	}
	if len(opts) > 0 {
		if opts[0].Catalog != nil {
			s.catalog = opts[0].Catalog
		}
		if opts[0].DefaultTimeoutMs > 0 {
			rt.defaultTimeoutMs = opts[0].DefaultTimeoutMs
		}
		if opts[0].StreamTimeoutMs > 0 {
			rt.streamTimeoutMs = opts[0].StreamTimeoutMs
		}
		if opts[0].MaxClientTimeoutMs > 0 {
			rt.maxClientTimeoutMs = opts[0].MaxClientTimeoutMs
		}
		if opts[0].AbuseDetector != nil {
			s.abuseDetector = opts[0].AbuseDetector
		}
		if opts[0].Metrics != nil {
			s.metrics = opts[0].Metrics
		}
		if opts[0].Emitter != nil {
			s.emitter = opts[0].Emitter
		}
		if opts[0].Decoders != nil {
			s.decoders = opts[0].Decoders
		}
		if opts[0].SSEMaxConcurrent > 0 {
			s.streamMaxConcurrent.Store(int64(opts[0].SSEMaxConcurrent))
		}
		s.rawBodyCaptureEnabled = opts[0].RawBodyCaptureEnabled
		if opts[0].DedicatedCredentialCache != nil {
			s.dedicatedCreds = opts[0].DedicatedCredentialCache
		}
		if opts[0].ProviderResolver != nil {
			s.providerResolver = opts[0].ProviderResolver
		}
		s.videoJobCodec = opts[0].VideoJobCodec
		s.videoJobRedis = opts[0].VideoJobRedis
		s.keyPool = opts[0].KeyPool
		s.videoUsageExtractor = opts[0].VideoUsageExtractor
		s.refundDrainGate = opts[0].RefundDrainGate
		s.SetProductRouteIndex(opts[0].ProductRouteIndex)
		s.SetProductRouteEnforceEnabled(opts[0].ProductRouteEnforceEnabled)
		s.SetIngressAssertions(opts[0].IngressAssertions)
	}
	if s.productRouteIndex.Load() == nil {
		s.SetProductRouteIndex(nil)
	}
	s.rt.Store(rt)
	if s.metrics == nil {
		s.metrics = observe.NewNoopRecorder()
	}
	if s.decoders == nil {
		s.decoders = DefaultDecoderRegistry()
	}
	s.setupRoutes()
	return s
}

func (s *Server) runtime() *serverRuntime {
	if s == nil {
		return &serverRuntime{defaultTimeoutMs: 60000, streamTimeoutMs: 1800000, maxClientTimeoutMs: 600000, maxBodySize: int64(infra.DefaultMaxBodySize)}
	}
	if rt := s.rt.Load(); rt != nil {
		return rt
	}
	return &serverRuntime{defaultTimeoutMs: 60000, streamTimeoutMs: 1800000, maxClientTimeoutMs: 600000, maxBodySize: int64(infra.DefaultMaxBodySize)}
}

func (s *Server) updateRuntime(mutate func(*serverRuntime)) {
	if s == nil || mutate == nil {
		return
	}
	current := s.runtime()
	next := &serverRuntime{
		defaultTimeoutMs:   current.defaultTimeoutMs,
		streamTimeoutMs:    current.streamTimeoutMs,
		maxClientTimeoutMs: current.maxClientTimeoutMs,
		maxBodySize:        current.maxBodySize,
	}
	mutate(next)
	s.rt.Store(next)
}

func (s *Server) SetDefaultTimeoutMs(timeoutMs int) {
	if timeoutMs <= 0 {
		return
	}
	s.updateRuntime(func(rt *serverRuntime) {
		rt.defaultTimeoutMs = timeoutMs
	})
}

func (s *Server) SetStreamTimeoutMs(timeoutMs int) {
	if timeoutMs <= 0 {
		return
	}
	s.updateRuntime(func(rt *serverRuntime) {
		rt.streamTimeoutMs = timeoutMs
	})
}

func (s *Server) SetMaxClientTimeoutMs(timeoutMs int) {
	if timeoutMs <= 0 {
		return
	}
	s.updateRuntime(func(rt *serverRuntime) {
		rt.maxClientTimeoutMs = timeoutMs
	})
}

func (s *Server) SetMaxBodySize(bytes int) {
	if bytes <= 0 {
		return
	}
	s.updateRuntime(func(rt *serverRuntime) {
		rt.maxBodySize = int64(bytes)
	})
}

func (s *Server) SetProductRouteIndex(index *configsync.ProductRouteIndex) {
	if s == nil {
		return
	}
	if index == nil {
		index = configsync.EmptyProductRouteIndex()
	}
	s.productRouteIndex.Store(index)
}

func (s *Server) ProductRouteIndex() *configsync.ProductRouteIndex {
	if s == nil {
		return configsync.EmptyProductRouteIndex()
	}
	if index := s.productRouteIndex.Load(); index != nil {
		return index
	}
	return configsync.EmptyProductRouteIndex()
}

func (s *Server) SetProductRouteEnforceEnabled(enabled bool) {
	if s == nil {
		return
	}
	s.productRouteEnforce.Store(enabled)
}

// SetIngressAssertions atomically replaces the G7 gate→product assertion
// snapshot (ADR-0010 first layer). Keys are the decoders' static
// registration patterns ("POST /api/coding/paas/v4/chat/completions",
// "GET /v1/models", ...) — never runtime-parsed paths. The input map is
// defensively copied so callers cannot mutate the live snapshot; nil or
// empty clears every assertion (all gates revert to unasserted =
// pass-through). This is the entry the Phase B platform_update hot-reload
// lane will call; in Phase A only tests inject data.
func (s *Server) SetIngressAssertions(assertions map[string]model.GateAssertion) {
	if s == nil {
		return
	}
	if len(assertions) == 0 {
		s.ingressAssertions.Store(nil)
		return
	}
	snapshot := make(map[string]model.GateAssertion, len(assertions))
	for pattern, entry := range assertions {
		snapshot[pattern] = entry
	}
	s.ingressAssertions.Store(&snapshot)
}

// stampGateAssertion looks the gate's static pattern up in the assertion
// snapshot and stamps a per-request copy onto rc.GateAssertion for
// auth.ProductContextChecker to consume. Runs BEFORE the auth chain on
// every entry point (handleViaDecoder / handleModels). Miss ⇒ rc stays
// nil ⇒ the gate is unasserted and the checker passes unconditionally.
// The stamped Pattern always mirrors the lookup key — the gate actually
// hit — regardless of what the published entry carried.
func (s *Server) stampGateAssertion(rc *model.RequestContext, pattern string) {
	if s == nil || rc == nil || pattern == "" {
		return
	}
	snapshot := s.ingressAssertions.Load()
	if snapshot == nil {
		return
	}
	entry, ok := (*snapshot)[pattern]
	if !ok {
		return
	}
	entry.Pattern = pattern
	rc.GateAssertion = &entry
}

func (s *Server) defaultTimeout() int {
	return s.runtime().defaultTimeoutMs
}

func (s *Server) streamTimeout() int {
	return s.runtime().streamTimeoutMs
}

func (s *Server) maxClientTimeout() int {
	return s.runtime().maxClientTimeoutMs
}

func (s *Server) maxBodySize() int64 {
	return s.runtime().maxBodySize
}

func (s *Server) setupRoutes() {
	mux := http.NewServeMux()

	// Kubernetes / ALB probes
	mux.HandleFunc("GET /live", s.handleLive)
	mux.HandleFunc("GET /ready", s.handleReady)

	// Health check
	mux.HandleFunc("GET /health", s.handleHealth)

	// Inbound protocol decoders. Every chat-style endpoint follows the
	// same authAndDispatch pipeline so they share a single generic
	// handler. Adding a new client protocol — or a new vendor-specific
	// alias such as Zhipu's /api/paas/v4 — means writing an
	// InboundDecoder and registering it here, with no edits to this
	// function or to handleViaDecoder.
	s.decoders.Each(func(d InboundDecoder) {
		mux.HandleFunc(d.Pattern(), s.handleViaDecoder(d))
	})

	// /v1/models is intentionally outside the registry: it does not
	// decode a body; it enumerates the catalog. Keep its handler
	// hand-wired so DecoderRegistry stays focused on body-decoding
	// inbound protocols.
	mux.HandleFunc("GET /v1/models", s.handleModels)
	mux.HandleFunc("GET /models", s.handleModels)
	mux.HandleFunc("GET /v1/v1/models", s.handleModels)

	// Video job pinned poll channel (ADR-0017 §5). Body-less GET; the job
	// id in the path carries all routing facts — see job_tasks.go.
	mux.HandleFunc("GET /api/v3/contents/generations/tasks/{id}", s.handleVideoJobTask)

	s.mux = mux
}

// handleViaDecoder is the single chat-completion entry point. It runs
// the decoder, writes any decode error verbatim, and hands off to the
// auth+dispatch pipeline. The whole inbound→standard→dispatch pipeline
// stays untouched when adding a new InboundDecoder.
func (s *Server) handleViaDecoder(d InboundDecoder) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rcPreview := model.NewRequestContext(s.defaultTimeout())
		applyHTTPMetadata(rcPreview, r)
		populateClientContext(r, rcPreview)
		rcPreview.RequestMethod = r.Method
		rcPreview.APIPath = r.URL.Path
		rcPreview.InboundProtocol = d.InboundProtocol()
		rcPreview.EndpointApiType = d.EndpointApiType()
		observe.LogStep(rcPreview, "==>", "请求进入网关", "start", map[string]any{
			"decoder": d.InboundProtocol(),
		})

		rc, err := d.Decode(r, s.defaultTimeout())
		if err != nil {
			model.ReleaseRequestContext(rcPreview)
			s.writeDecodeError(w, r, err)
			return
		}
		model.ReleaseRequestContext(rcPreview)
		stampDecoderMetadata(rc, d)
		if s.cfg != nil && s.cfg.Events.EffectiveRawBodyCaptureEnabled() {
			rc.RawBodyCaptureDecision = observe.NewRuntimeRawBodyCapturePolicy(s.cfg.Events.RawBodyCapturePolicy)
		} else {
			rc.RawBodyCaptureDecision = observe.DisabledRawBodyCapturePolicy{}
		}
		// G7: stamp the gate's product assertion (if published) before the
		// auth chain runs — ProductContextChecker reads rc.GateAssertion.
		// Match key is the decoder's static Pattern(), the exact string
		// registered on the mux; no runtime path parsing.
		s.stampGateAssertion(rc, d.Pattern())
		// PR3.5: shadow-compare the new structured Capability against the
		// legacy CallType-derived capability. Side-effect only (slog + counter);
		// catches decoder wiring inconsistency before dispatch relies on it.
		recordCapabilityShadow(rc)
		observe.LogStep(rc, "<==", "请求解码", "pass", map[string]any{
			"decoder":       d.InboundProtocol(),
			"body_size":     rc.BodySize,
			"stream":        rc.Stream,
			"elapsed_ms":    time.Since(start).Milliseconds(),
			"message_count": rc.MessageCount,
		})
		if s.rawBodyCaptureEnabled {
			observe.EmitClientRequestRawBody(s.emitter, rc, r)
		}
		s.authAndDispatch(w, r, rc)
	}
}

func stampDecoderMetadata(rc *model.RequestContext, d InboundDecoder) {
	if rc == nil || d == nil {
		return
	}
	rc.EndpointApiType = d.EndpointApiType()
	// PR3.3: stamp the orthogonalised binding fields from the decoder's static
	// declarations. Rebuild RequestRequirement after these fields are present:
	// populateStdContext runs inside Decode(), before handleViaDecoder can stamp
	// static metadata, so its first requirement build lacks task/contract facts.
	rc.Capability = d.Capability()
	rc.RequestContract = d.RequestContract()
	rc.RequestRequirement = model.BuildRequestRequirement(rc)
}

// Mux returns the underlying ServeMux so wiring code can attach extra
// routes (e.g. the admindebug module on a local-dev convenience port)
// before Handler() composes the middleware chain. Routes added after
// Handler() has been called won't get the middleware wrap — register
// before serving traffic.
func (s *Server) Mux() *http.ServeMux {
	return s.mux
}

// Handler returns the HTTP handler with middleware chain.
func (s *Server) Handler() http.Handler {
	// Middleware order (first = outermost, processes request first):
	// Request → BodySize → RequestID → AccessLog → Recover → MaxConns → mux
	// AccessLog must be inside RequestID so that request_id is available in log entries.
	//
	// ReadinessMiddleware deliberately removed: requests now fall through
	// to per-handler logic (auth chain / model lookup / dispatch), which
	// returns specific errors (invalid_api_key / model_not_found / …)
	// instead of a blanket 503 draining. K8s readiness probe at /ready
	// still reports not-ready state to the LB; this only affects requests
	// that bypass the LB (e.g. internal direct hits, debug curl).
	maxConns := int64(10000) // default max concurrent connections
	if s.cfg.Limits.LocalQPS > 0 {
		maxConns = int64(s.cfg.Limits.LocalQPS) * 10 // 10x QPS headroom for SSE
	}
	return Chain(
		s.mux,
		// ProtocolErrorFallback wraps the mux innermost so Go's stdlib
		// 404/405 (text/plain) becomes a protocol-aware JSON envelope
		// per inbound path. Must sit just outside the mux — anything
		// further out would buffer normal 2xx responses too.
		func(h http.Handler) http.Handler { return ProtocolErrorFallback(h) },
		BodySizeMiddlewareFunc(s.maxBodySize),
		func(h http.Handler) http.Handler { return BillingOutletMiddleware(h) },
		func(h http.Handler) http.Handler { return RejectMultipleAuthHeaders(h) },
		func(h http.Handler) http.Handler { return RequestIDMiddleware(h) },
		func(h http.Handler) http.Handler { return TracePropagationMiddleware(h) },
		AccessLogMiddleware(s.metrics),
		func(h http.Handler) http.Handler { return RecoverMiddleware(h) },
		MaxConnectionsMiddleware(maxConns, s.metrics),
	)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"status":             "ok",
		"active_connections": ConnectionMetrics.ActiveRequestCount(),
	})
}

// Per-protocol handlers were replaced by handleViaDecoder + DecoderRegistry.
// The protocol-specific decoding logic lives in decoder_registry.go and the
// existing Decode<X>Request functions; new inbound protocols register an
// InboundDecoder rather than adding a method here.

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	// /v1/models runs the auth chain when one is wired. Three outcomes:
	//   chain == nil          → unauthenticated server, return full catalog
	//   chain present, fail   → terminate with auth chain's error (401/403/500)
	//                           same as /v1/chat/completions etc.; OpenAI parity
	//   chain present, pass   → filter through KeyMeta.IsModelAllowed
	// KeyMeta.IsModelAllowed owns the dispatch/listing whitelist semantics:
	// legacy empty list allows all, while enforce_model_whitelist=true with
	// an empty list denies all.
	var modelsRC *model.RequestContext
	if s.authChain != nil {
		modelsRC = model.NewRequestContext(s.defaultTimeout())
		defer model.ReleaseRequestContext(modelsRC)
		applyHTTPMetadata(modelsRC, r)
		// Audit #44 fix: populate ClientIP / UserAgent / APIPath etc.
		// BEFORE running the auth chain. Without this call,
		// PreAuthIPLimiter / AbuseDetector / IPBlocklistChecker all
		// observe rc.ClientIP == "" and silently fail open — IP-based
		// defenses are bypassed entirely on /v1/models. Every other
		// inbound path (chat/responses/anthropic/gemini/embedding/
		// rerank/count_tokens) already calls populateClientContext
		// in its decoder; /v1/models was the only auth-chain entry
		// that decoded itself.
		populateClientContext(r, modelsRC)
		// G7: stamp the models gate's product assertion before the chain
		// runs, mirroring handleViaDecoder. The three models aliases
		// ("GET /v1/models" / "GET /models" / "GET /v1/v1/models") are
		// exact-match mux patterns, so r.Pattern is the registered static
		// pattern; the method+path fallback covers direct-handler tests
		// that bypass the mux (identical string for exact patterns).
		modelsPattern := r.Pattern
		if modelsPattern == "" {
			modelsPattern = r.Method + " " + r.URL.Path
		}
		s.stampGateAssertion(modelsRC, modelsPattern)
		// Release any concurrency slots acquired during auth.
		if s.dispatcher != nil {
			defer s.dispatcher.ReleaseConcurrency(r.Context(), modelsRC)
		}
		if err := s.authChain.Check(r, modelsRC); err != nil {
			// Audit #43 fix (2026-05-20): /v1/models was the only auth-chain
			// surface that didn't feed AbuseDetector on 401/403. Attackers
			// brute-forcing API keys could switch their probe target from
			// /v1/chat/completions to /v1/models and bypass the abuse ban
			// entirely while still getting a clean 401-on-bad / 200-on-good
			// signal. Mirror authAndDispatch's RecordAuthFailure path verbatim
			// so every auth-chain entry has the same brute-force feedback.
			if s.abuseDetector != nil {
				if apiErr, ok := err.(*model.APIError); ok {
					// Bug#3 (2026-05-22): only credential-invalid codes
					// feed the brute-force counter; permission_error /
					// guardrail / self-feedback 403s are not scanner
					// signals and would falsely ban legit perf-test IPs.
					if auth.ShouldRecordAuthFailure(apiErr) {
						s.abuseDetector.RecordAuthFailureWithRequest(r.Context(), modelsRC.ClientIP, modelsRC.RequestID, modelsRC.ClientRequestID, modelsRC.KeyID)
					}
				}
			}
			if apiErr, ok := err.(*model.APIError); ok {
				if apiErr.HTTPStatus == http.StatusTooManyRequests && modelsRC.UpstreamRetryAfterMs > 0 && apiErr.RetryAfter == 0 {
					copy := *apiErr
					copy.RetryAfter = int((modelsRC.UpstreamRetryAfterMs + 999) / 1000)
					apiErr = &copy
				}
				respkg.WriteResponseHeaders(w, modelsRC, configsync.AnonymizedDisclosure)
				respkg.WriteProtocolErrorForPath(w, r.URL.Path, apiErr.WithRequestID(modelsRC.RequestID))
			} else {
				respkg.WriteResponseHeaders(w, modelsRC, configsync.AnonymizedDisclosure)
				respkg.WriteProtocolErrorForPath(w, r.URL.Path, model.ErrInternal.WithRequestID(modelsRC.RequestID))
			}
			return
		}
		tracked, drainErr := s.beginRefundDrain(r.Context(), modelsRC)
		if drainErr != nil {
			respkg.WriteResponseHeaders(w, modelsRC, configsync.AnonymizedDisclosure)
			respkg.WriteProtocolErrorForPath(w, r.URL.Path, drainErr.WithRequestID(modelsRC.RequestID))
			return
		}
		if tracked {
			defer s.endRefundDrain(modelsRC)
		}
		if modelsRC.Meta != nil && modelsRC.Meta.DedicatedUpstream != nil {
			s.handleDedicatedModels(w, r, modelsRC)
			return
		}
	}

	// Wire shape: OpenAI /v1/models standard (id / object / created /
	// owned_by) plus three non-leak model-attribute extensions
	// (capabilities / context_window / max_output_tokens) that the
	// industry (LiteLLM / OpenRouter / Portkey) commonly returns and
	// that genuinely help clients pick a model.
	//
	// Deliberately NOT returned: routes / providers / default_strategy /
	// fallback_model / alias_target. Those are gateway-internal routing
	// state — exposing them leaks the supply chain (clients can reverse-
	// engineer which upstream vendors back which model, with what
	// weights) and ties the wire contract to implementation. Admins
	// who need this view use admindebug, not /v1/models.
	type modelEntry struct {
		ID              string   `json:"id"`
		Object          string   `json:"object"`
		Created         int64    `json:"created"`
		OwnedBy         string   `json:"owned_by"`
		Capabilities    []string `json:"capabilities,omitempty"`
		ContextWindow   int      `json:"context_window,omitempty"`
		MaxOutputTokens int      `json:"max_output_tokens,omitempty"`
	}

	var data []modelEntry

	if s.catalog != nil {
		allModels := s.catalog.AllModels()
		for modelID, routes := range allModels {
			if modelsRC != nil && modelsRC.Meta != nil && !modelsRC.Meta.IsModelAllowed(modelID) {
				continue
			}

			// 2026-05-21 (BUG-6): drop entries with no callable route.
			// An entry can land in catalog.Models with empty routes when
			// (a) BuildModelCatalog kept it as a pure alias (route.AliasTarget
			// set but route.Providers empty / all filtered out), or (b) a
			// publisher/billing half-write left the entry malformed.
			// /v1/models advertises callable models — listing an orphan
			// misleads OpenAI/Anthropic SDK clients into routing requests
			// that then 404 with model_not_found. Aliases survive ONLY when
			// their resolution target is itself callable.
			if len(routes) == 0 {
				target := s.catalog.GetAliasTarget(modelID)
				if target == "" {
					continue
				}
				targetRoutes, ok := allModels[target]
				if !ok || len(targetRoutes) == 0 {
					continue
				}
				if !s.productRouteModelVisible(modelsRC, modelID, target, targetRoutes) {
					continue
				}
			} else if !s.productRouteModelVisible(modelsRC, modelID, modelID, routes) {
				continue
			}

			entry := modelEntry{
				ID:      modelID,
				Object:  "model",
				OwnedBy: "system",
			}
			if len(routes) > 0 {
				// owned_by is the ORIGINAL vendor (publisher-supplied) — distinct
				// from ProviderID which is the routing target. Falling back to
				// ProviderID keeps /v1/models populated when publisher hasn't
				// written owned_by yet (older deploys / dev fixtures).
				if v := routes[0].OwnedBy; v != "" {
					entry.OwnedBy = v
				} else {
					entry.OwnedBy = routes[0].ProviderID
				}
				entry.MaxOutputTokens = routes[0].MaxOutput
				entry.ContextWindow = routes[0].ContextWindow
				entry.Capabilities = routes[0].Capabilities
				entry.Created = routes[0].CreatedAt
			}
			data = append(data, entry)
		}
	}

	if data == nil {
		data = []modelEntry{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"object": "list",
		"data":   data,
	})
}

func (s *Server) productRouteModelVisible(rc *model.RequestContext, requestedModel, logicalModel string, routes []model.ModelRoute) bool {
	if s == nil || rc == nil || rc.ProductID == "" {
		return true
	}
	modelRC := *rc
	modelRC.Model = requestedModel
	if modelRC.RequestedModel == "" {
		modelRC.RequestedModel = requestedModel
	}
	decision := routing.NewProductRouteResolver(s.ProductRouteIndex()).Resolve(&modelRC, logicalModel, routes)
	decision = routing.ApplyProductRouteEnforceGate(decision, s.productRouteEnforce.Load())
	if decision.Mode != routing.ProductRouteModeEnforce {
		return true
	}
	if decision.Error != nil {
		return false
	}
	return len(decision.PrimaryCandidates)+len(decision.DefaultCandidates) > 0
}

func (s *Server) handleDedicatedModels(w http.ResponseWriter, r *http.Request, rc *model.RequestContext) {
	if rc == nil || rc.Meta == nil || rc.Meta.DedicatedUpstream == nil {
		s.writeModelsError(w, r, rc, dedicatedModelsError(http.StatusServiceUnavailable, "dedicated_credential_unavailable", "Dedicated upstream credential is unavailable"))
		return
	}
	cred := rc.Meta.DedicatedUpstream
	rc.CredentialSource = model.CredentialSourceDedicatedUpstream
	rc.DedicatedUpstreamKeyID = cred.UpstreamKeyID
	rc.FallbackToPool = false

	if err := cred.Validate(time.Now()); err != nil {
		rc.DecryptError = "config_error"
		s.writeModelsError(w, r, rc, dedicatedModelsError(http.StatusServiceUnavailable, "dedicated_credential_config_error", "Dedicated upstream credential is misconfigured"))
		return
	}
	endpoint, ok := cred.EndpointForClientProtocol(bindingspec.InboundOpenAI)
	if !ok {
		s.writeModelsError(w, r, rc, dedicatedModelsError(http.StatusServiceUnavailable, "dedicated_endpoint_missing", "Dedicated upstream endpoint for OpenAI protocol is missing"))
		return
	}
	rc.DedicatedProviderID = endpoint.ProviderID

	if s.providerResolver == nil {
		s.writeModelsError(w, r, rc, dedicatedModelsError(http.StatusServiceUnavailable, "dedicated_provider_resolver_unavailable", "Dedicated upstream provider resolver is unavailable"))
		return
	}
	provider, ok := s.providerResolver.Resolve(endpoint.ProviderID)
	if !ok {
		s.writeModelsError(w, r, rc, dedicatedModelsError(http.StatusServiceUnavailable, "dedicated_provider_missing", "Dedicated upstream provider is unavailable"))
		return
	}
	if provider.Status != "" && provider.Status != "active" {
		s.writeModelsError(w, r, rc, dedicatedModelsError(http.StatusServiceUnavailable, "dedicated_provider_inactive", "Dedicated upstream provider is unavailable"))
		return
	}
	if strings.TrimSpace(provider.BaseURL) == "" {
		s.writeModelsError(w, r, rc, dedicatedModelsError(http.StatusServiceUnavailable, "dedicated_provider_base_url_missing", "Dedicated upstream provider is misconfigured"))
		return
	}
	binding, ok := dedicatedModelsOpenAIBinding(provider)
	if !ok {
		s.writeModelsError(w, r, rc, dedicatedModelsError(http.StatusServiceUnavailable, "dedicated_provider_binding_missing", "Dedicated upstream provider does not support OpenAI models listing"))
		return
	}
	if binding.AuthScheme == "" {
		s.writeModelsError(w, r, rc, dedicatedModelsError(http.StatusServiceUnavailable, "dedicated_provider_auth_missing", "Dedicated upstream provider auth scheme is misconfigured"))
		return
	}

	if s.dedicatedCreds == nil {
		s.writeModelsError(w, r, rc, dedicatedModelsError(http.StatusServiceUnavailable, "credential_unavailable", "Dedicated upstream credential is unavailable"))
		return
	}
	plaintext, hit, err := s.dedicatedCreds.Decrypt(r.Context(), rc.KeyID, cred)
	rc.DecryptCacheHit = hit
	if err != nil {
		rc.DecryptError = "kms_decrypt_failed"
		s.writeModelsError(w, r, rc, dedicatedModelsError(http.StatusServiceUnavailable, "credential_unavailable", "Dedicated upstream credential is unavailable"))
		return
	}

	upstreamReq, err := dedicatedModelsRequest(r.Context(), provider, binding, plaintext)
	if err != nil {
		s.writeModelsError(w, r, rc, dedicatedModelsError(http.StatusServiceUnavailable, "dedicated_models_request_build_failed", "Dedicated upstream models request could not be built"))
		return
	}
	upstreamResp, err := s.dedicatedModelsHTTPClient().Do(upstreamReq)
	if err != nil {
		s.writeModelsError(w, r, rc, model.ErrUpstreamUnavailable.WithRequestID(rc.RequestID))
		return
	}
	defer func() { _ = upstreamResp.Body.Close() }()
	maxBodyBytes := maxDedicatedModelsBodyBytes(s.cfg)
	body, readErr := io.ReadAll(io.LimitReader(upstreamResp.Body, maxBodyBytes+1))
	if readErr != nil {
		s.writeModelsError(w, r, rc, model.ErrUpstreamUnavailable.WithRequestID(rc.RequestID))
		return
	}
	if int64(len(body)) > maxBodyBytes {
		s.writeModelsError(w, r, rc, model.ErrUpstreamResponseTooLarge.WithRequestID(rc.RequestID))
		return
	}

	if upstreamResp.StatusCode >= 200 && upstreamResp.StatusCode < 300 {
		if rc.Meta != nil && len(rc.Meta.AllowedModels) > 0 {
			filteredBody, err := filterDedicatedModelsBody(body, rc.Meta.AllowedModels)
			if err != nil {
				s.writeModelsError(w, r, rc, dedicatedModelsError(http.StatusServiceUnavailable, "dedicated_models_filter_failed", "Dedicated upstream models response could not be filtered"))
				return
			}
			body = filteredBody
		}
		if ct := upstreamResp.Header.Get("Content-Type"); ct != "" {
			w.Header().Set("Content-Type", ct)
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(upstreamResp.StatusCode)
		_, _ = w.Write(body)
		return
	}

	result := &model.UpstreamResult{
		StatusCode:   upstreamResp.StatusCode,
		Body:         body,
		RetryAfterMs: retryAfterMillis(upstreamResp.Header.Get("Retry-After")),
		Error:        fmt.Errorf("dedicated upstream models returned %d", upstreamResp.StatusCode),
		NoRetry:      true,
	}
	switch upstreamResp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		apiErr := respkg.BuildProtocolAwareUpstreamErrorWithDisclosure(rc, result, configsync.AnonymizedDisclosure)
		s.writeModelsError(w, r, rc, apiErr)
	default:
		s.writeModelsError(w, r, rc, model.ErrUpstreamUnavailable.WithRequestID(rc.RequestID))
	}
}

func filterDedicatedModelsBody(body []byte, allowedModels []string) ([]byte, error) {
	if len(allowedModels) == 0 {
		return body, nil
	}
	allowed := make(map[string]struct{}, len(allowedModels))
	for _, modelID := range allowedModels {
		allowed[modelID] = struct{}{}
	}

	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	var data []json.RawMessage
	if rawData, ok := payload["data"]; ok && len(rawData) > 0 {
		if err := json.Unmarshal(rawData, &data); err != nil {
			return nil, err
		}
	}
	filtered := make([]json.RawMessage, 0, len(data))
	for _, raw := range data {
		var entry struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &entry); err != nil {
			return nil, err
		}
		if _, ok := allowed[entry.ID]; ok {
			filtered = append(filtered, raw)
		}
	}
	filteredData, err := json.Marshal(filtered)
	if err != nil {
		return nil, err
	}
	payload["data"] = filteredData
	return json.Marshal(payload)
}

func dedicatedModelsOpenAIBinding(provider configsync.ProviderInfo) (configsync.ProtocolBinding, bool) {
	var matches []configsync.ProtocolBinding
	for _, binding := range provider.ProtocolBindings {
		if binding.AuthScheme != "" && !bindingspec.IsAuthScheme(binding.AuthScheme) {
			continue
		}
		if binding.OutboundProtocol != "" && !bindingspec.IsOutboundProtocol(binding.OutboundProtocol) {
			continue
		}
		for _, accept := range binding.Accepts {
			if strings.TrimSpace(accept.Protocol) == bindingspec.InboundOpenAI {
				matches = append(matches, binding)
				break
			}
		}
	}
	if len(matches) == 0 {
		return configsync.ProtocolBinding{}, false
	}
	sort.SliceStable(matches, func(i, j int) bool {
		if matches[i].Priority != matches[j].Priority {
			return matches[i].Priority > matches[j].Priority
		}
		return matches[i].Name < matches[j].Name
	})
	return matches[0], true
}

func dedicatedModelsRequest(ctx context.Context, provider configsync.ProviderInfo, binding configsync.ProtocolBinding, apiKey string) (*http.Request, error) {
	plan := model.AttemptPlan{
		ProviderID: provider.ID,
		BaseURL:    provider.BaseURL,
		APIKey:     apiKey,
		OutboundSpec: &model.OutboundSpec{
			BindingName:      binding.Name,
			OutboundProtocol: binding.OutboundProtocol,
			PathPrefix:       binding.PathPrefix,
			Method:           http.MethodGet,
			PathTemplate:     "/models",
			AuthScheme:       binding.AuthScheme,
		},
	}
	method, target := protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:       http.MethodGet,
		DefaultPathPrefix:   "/v1",
		DefaultPathTemplate: "/models",
	})
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	applyDedicatedModelsAuth(req, binding.AuthScheme, apiKey)
	return req, nil
}

func applyDedicatedModelsAuth(req *http.Request, authScheme, apiKey string) {
	switch authScheme {
	case bindingspec.AuthXAPIKey:
		req.Header.Set("X-API-Key", apiKey)
	case bindingspec.AuthAzureKey:
		req.Header.Set("api-key", apiKey)
	case bindingspec.AuthGoogleKey:
		q := req.URL.Query()
		q.Set("key", apiKey)
		req.URL.RawQuery = q.Encode()
	default:
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
}

func (s *Server) dedicatedModelsHTTPClient() *http.Client {
	timeout := time.Duration(s.defaultTimeout()) * time.Millisecond
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	return &http.Client{Timeout: timeout}
}

func maxDedicatedModelsBodyBytes(cfg *infra.Config) int64 {
	if cfg != nil && cfg.Upstream.MaxResponseBytes > 0 {
		return int64(cfg.Upstream.MaxResponseBytes)
	}
	return 50 * 1024 * 1024
}

func retryAfterMillis(value string) int64 {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if secs, err := time.ParseDuration(value + "s"); err == nil && secs > 0 {
		return int64(secs / time.Millisecond)
	}
	if at, err := http.ParseTime(value); err == nil {
		d := time.Until(at)
		if d > 0 {
			return int64(d / time.Millisecond)
		}
	}
	return 0
}

func dedicatedModelsError(status int, code, message string) *model.APIError {
	typ := "server_error"
	switch status {
	case http.StatusUnauthorized:
		typ = "authentication_error"
	case http.StatusForbidden:
		typ = "permission_error"
	case http.StatusTooManyRequests:
		typ = "rate_limit_error"
	}
	return &model.APIError{
		HTTPStatus: status,
		Type:       typ,
		Code:       code,
		Message:    message,
	}
}

func (s *Server) writeModelsError(w http.ResponseWriter, r *http.Request, rc *model.RequestContext, apiErr *model.APIError) {
	if apiErr == nil {
		apiErr = model.ErrInternal
	}
	if rc != nil && rc.RequestID != "" && apiErr.RequestID == "" {
		apiErr = apiErr.WithRequestID(rc.RequestID)
	}
	if rc != nil {
		respkg.WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)
	}
	respkg.WriteProtocolErrorForPath(w, r.URL.Path, apiErr)
}

// authAndDispatch runs auth chain then dispatches. Shared by all 3 protocol handlers.
func (s *Server) authAndDispatch(w http.ResponseWriter, r *http.Request, rc *model.RequestContext) {
	// Return RC to pool after all defers complete.
	// Registered first so it executes last (LIFO), after ReleaseConcurrency.
	defer model.ReleaseRequestContext(rc)

	// Ensure concurrency slots are released even if auth fails.
	// This defer covers the auth-failure path where Dispatcher is never entered.
	defer func() {
		if s.dispatcher != nil {
			s.dispatcher.ReleaseConcurrency(r.Context(), rc)
		}
	}()

	// Adjust timeout based on stream mode and client override
	s.adjustTimeout(r, rc)
	s.adjustWriteDeadline(w, rc)
	rc.RequestMethod = r.Method
	rc.APIPath = r.URL.Path
	if rc.RequestedModel == "" {
		rc.RequestedModel = rc.Model
	}
	// PR-22Z: reject provider-prefixed model names ("openai/gpt-4o") at
	// the ingress chokepoint. Every decoder funnels through here on the
	// way to authAndDispatch; rejecting in one spot covers chat /
	// responses / anthropic / gemini / embeddings / rerank /
	// count_tokens uniformly. Bare names (e.g. "gpt-4o") pass through.
	if err := model.ValidateClientModelName(rc.RequestedModel); err != nil {
		if apiErr, ok := err.(*model.APIError); ok {
			respkg.WriteProtocolErrorForPath(w, r.URL.Path, apiErr.WithRequestID(rc.RequestID))
		} else {
			respkg.WriteProtocolErrorForPath(w, r.URL.Path, model.ErrInternal.WithRequestID(rc.RequestID))
		}
		return
	}
	rc.RoutePolicy = parseRoutePolicy(r)
	// M-3/M-9: emit Warning: 299 ... for each deprecated routing alias
	// the client used. Per RFC 7234 §5.5 a 299 warn-code signals
	// "miscellaneous persistent warning" without changing status. SDKs
	// surface this on stderr / log layer so the migration hint reaches
	// the developer.
	for _, msg := range deprecatedRoutingHeaders(r) {
		w.Header().Add("Warning", fmt.Sprintf("299 - %q", msg))
	}
	observe.LogStep(rc, "==>", "开始执行认证与转发主链路", "start", map[string]any{
		"stream": rc.Stream,
	})

	if s.authChain != nil {
		authStart := time.Now()
		observe.LogStep(rc, "==>", "执行认证链", "start", map[string]any{
			"checker_count": s.authChain.Len(),
		})
		if err := s.authChain.Check(r, rc); err != nil {
			rc.Trace.AuthUs = time.Since(authStart).Microseconds()

			// Idempotency replay: auth chain stopped before QuotaAdmission ran.
			// Return the cached response directly — no quota consumed.
			if replayErr, ok := err.(*auth.IdempotencyReplayError); ok {
				rc.IsIdempotentReplay = true
				rc.StatusCode = http.StatusOK
				observe.LogStep(rc, "<==", "执行认证链", "replay", map[string]any{
					"cached_response_bytes": len(replayErr.CachedResponse),
				})
				observe.RecordDecision(rc, "auth", "auth_chain", "replay", "detail", model.EventPriorityCritical, map[string]any{
					"idempotency_key":       rc.IdempotencyKey,
					"cached_response_bytes": len(replayErr.CachedResponse),
				})
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Request-ID", rc.RequestID)
				w.Header().Set("X-Idempotent-Replayed", "true")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(replayErr.CachedResponse))
				s.logRequestEnd(rc, "replay")
				s.emitRequestEnd(rc, "skipped")
				return
			}

			// Record auth failure for brute-force detection (fire-and-forget).
			// Bug#3 (2026-05-22): selective on credential-invalid codes only;
			// see auth.ShouldRecordAuthFailure.
			if s.abuseDetector != nil {
				if apiErr, ok := err.(*model.APIError); ok {
					if auth.ShouldRecordAuthFailure(apiErr) {
						s.abuseDetector.RecordAuthFailureWithRequest(r.Context(), rc.ClientIP, rc.RequestID, rc.ClientRequestID, rc.KeyID)
					}
				}
			}
			if apiErr, ok := err.(*model.APIError); ok {
				rc.StatusCode = apiErr.HTTPStatus
				if apiErr.HTTPStatus == http.StatusTooManyRequests && rc.UpstreamRetryAfterMs > 0 && apiErr.RetryAfter == 0 {
					copy := *apiErr
					copy.RetryAfter = int((rc.UpstreamRetryAfterMs + 999) / 1000)
					apiErr = &copy
				}
				observe.LogStep(rc, "<==", "执行认证链", "reject", map[string]any{
					"status":     apiErr.HTTPStatus,
					"error_code": apiErr.Code,
				})
				rc.MarkFailure("auth", apiErr.Type, apiErr.Code, apiErr.Message, apiErr.HTTPStatus)
				observe.RecordDecision(rc, "auth", "auth_chain", "reject", "detail", model.EventPriorityCritical, map[string]any{
					"error_type":    apiErr.Type,
					"error_code":    apiErr.Code,
					"error_message": apiErr.Message,
				})
				respkg.WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)
				respkg.WriteProtocolError(w, rc.ResponseContract, apiErr.WithRequestID(rc.RequestID))
			} else {
				rc.StatusCode = http.StatusInternalServerError
				observe.LogStep(rc, "<==", "执行认证链", "error", map[string]any{
					"status": http.StatusInternalServerError,
				})
				rc.MarkFailure("auth", "internal_error", "auth_chain_error", err.Error(), http.StatusInternalServerError)
				observe.RecordDecision(rc, "auth", "auth_chain", "reject", "detail", model.EventPriorityCritical, map[string]any{
					"error_type":    "internal_error",
					"error_message": err.Error(),
				})
				respkg.WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)
				respkg.WriteProtocolError(w, rc.ResponseContract, model.ErrInternal.WithRequestID(rc.RequestID))
			}
			s.logRequestEnd(rc, requestResult(rc))
			s.emitRequestEnd(rc, "skipped")
			return
		}
		rc.Trace.AuthUs = time.Since(authStart).Microseconds()
		observe.LogStep(rc, "<==", "执行认证链", "pass", map[string]any{
			"auth_us":             rc.Trace.AuthUs,
			"key_id_present":      rc.KeyID != "",
			"scope_attrs_count":   len(rc.ScopeAttrs),
			"allowed_model_count": allowedModelCount(rc),
		})
		observe.RecordDecision(rc, "auth", "auth_chain", "pass", "summary", model.EventPriorityNormal, map[string]any{
			"key_id_present":    rc.KeyID != "",
			"scope_attrs_count": len(rc.ScopeAttrs),
			"auth_cache_hit":    rc.AuthCacheHit,
		})
	}

	// Track SSE active connections for graceful drain (only real dispatches, not replays).
	if rc.Stream {
		// T96 (2026-05-21): admission control — reject if the global SSE
		// in-flight cap is reached. Saves the cost of dispatch + upstream
		// pool slot + 64KB bufio per request when at capacity. Replies
		// 429 with Retry-After so SDK clients back off automatically.
		if !s.TryAcquireStream() {
			rc.StatusCode = http.StatusTooManyRequests
			rc.MarkFailure("admission", "rate_limit_exceeded", "sse_concurrency_limit",
				"server SSE concurrency limit reached", http.StatusTooManyRequests)
			observe.RecordDecision(rc, "admission", "sse_semaphore", "reject", "detail", model.EventPriorityCritical, map[string]any{
				"limit": s.streamMaxConcurrent.Load(),
			})
			w.Header().Set("Retry-After", "5")
			respkg.WriteProtocolError(w, rc.ResponseContract, &model.APIError{
				HTTPStatus: http.StatusTooManyRequests,
				Type:       "rate_limit_error",
				Code:       "sse_concurrency_limit",
				Message:    "server is at SSE concurrency limit, retry shortly",
				RequestID:  rc.RequestID,
			})
			s.logRequestEnd(rc, requestResult(rc))
			s.emitRequestEnd(rc, "skipped")
			return
		}
		ConnectionMetrics.SSEActive.Add(1)
		s.metrics.IncSSEActive()
		defer func() {
			s.ReleaseStream()
			ConnectionMetrics.SSEActive.Add(-1)
			s.metrics.DecSSEActive()
		}()
	}

	if s.dispatcher == nil {
		rc.StatusCode = http.StatusInternalServerError
		rc.MarkFailure("dispatch", "internal_error", "dispatcher_unavailable", "dispatcher unavailable", http.StatusInternalServerError)
		observe.RecordDecision(rc, "dispatch", "dispatcher", "reject", "detail", model.EventPriorityCritical, map[string]any{
			"error_type": "internal_error",
			"error_code": "dispatcher_unavailable",
		})
		respkg.WriteProtocolError(w, rc.ResponseContract, model.ErrInternal.WithRequestID(rc.RequestID))
		s.logRequestEnd(rc, requestResult(rc))
		s.emitRequestEnd(rc, "skipped")
		return
	}

	tracked, drainErr := s.beginRefundDrain(r.Context(), rc)
	if drainErr != nil {
		rc.StatusCode = drainErr.HTTPStatus
		rc.MarkFailure("admission", drainErr.Type, drainErr.Code, drainErr.Message, drainErr.HTTPStatus)
		respkg.WriteProtocolError(w, rc.ResponseContract, drainErr.WithRequestID(rc.RequestID))
		s.logRequestEnd(rc, requestResult(rc))
		s.emitRequestEnd(rc, "skipped")
		return
	}
	if tracked {
		defer s.endRefundDrain(rc)
	}

	observe.LogStep(rc, "==>", "进入调度与转发", "start", nil)
	s.dispatcher.Dispatch(w, r, rc)
	observe.LogStep(rc, "<==", "调度与转发完成", requestResult(rc), map[string]any{
		"status":         rc.StatusCode,
		"total_ms":       time.Since(rc.StartTime).Milliseconds(),
		"fallback":       rc.IsFallback,
		"fallback_count": rc.FallbackCount,
	})
	s.logRequestEnd(rc, requestResult(rc))
}

func (s *Server) beginRefundDrain(ctx context.Context, rc *model.RequestContext) (bool, *model.APIError) {
	if s.refundDrainGate == nil || rc == nil || rc.KeyHash == "" {
		return false, nil
	}
	blocked, err := s.refundDrainGate.Begin(ctx, rc.KeyHash)
	if err != nil {
		slog.Error("refund drain admission unavailable", "key_id", rc.KeyID, "request_id", rc.RequestID, "error", err)
		return false, model.ErrRefundDrainUnavailable
	}
	if blocked {
		return false, model.ErrKeyRefundDraining
	}
	return true, nil
}

func (s *Server) endRefundDrain(rc *model.RequestContext) {
	if s.refundDrainGate == nil || rc == nil || rc.KeyHash == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.refundDrainGate.End(ctx, rc.KeyHash); err != nil {
		slog.Error("refund drain request release failed", "key_id", rc.KeyID, "request_id", rc.RequestID, "error", err)
	}
}

// writeDecodeError writes the appropriate error from decoding.
func (s *Server) writeDecodeError(w http.ResponseWriter, r *http.Request, err error) {
	rc := model.NewRequestContext(s.defaultTimeout())
	defer model.ReleaseRequestContext(rc)
	applyHTTPMetadata(rc, r)
	populateClientContext(r, rc)
	rc.RequestMethod = r.Method
	rc.APIPath = r.URL.Path
	rc.CallType = inferCallType(r.URL.Path)
	observe.LogStep(rc, "<==", "请求解码", "reject", map[string]any{
		"path": rc.APIPath,
	})
	if apiErr, ok := err.(*model.APIError); ok {
		rc.StatusCode = apiErr.HTTPStatus
		rc.MarkFailure("ingress", apiErr.Type, apiErr.Code, apiErr.Message, apiErr.HTTPStatus)
		respkg.WriteProtocolErrorForPath(w, r.URL.Path, apiErr.WithRequestID(rc.RequestID))
		observe.RecordDecision(rc, "ingress", "request_decode", "reject", "detail", model.EventPriorityCritical, map[string]any{
			"error_type":    apiErr.Type,
			"error_code":    apiErr.Code,
			"error_message": apiErr.Message,
		})
		s.logRequestEnd(rc, requestResult(rc))
		s.emitRequestEnd(rc, "skipped")
		return
	}
	rc.StatusCode = http.StatusBadRequest
	rc.MarkFailure("ingress", "invalid_request_error", "invalid_request", "invalid request", http.StatusBadRequest)
	respkg.WriteProtocolErrorForPath(w, r.URL.Path, model.ErrInvalidJSON.WithRequestID(rc.RequestID))
	observe.RecordDecision(rc, "ingress", "request_decode", "reject", "detail", model.EventPriorityCritical, map[string]any{
		"error_type": "invalid_request_error",
		"error_code": "invalid_request",
	})
	s.logRequestEnd(rc, requestResult(rc))
	s.emitRequestEnd(rc, "skipped")
}

func (s *Server) emitRequestEnd(rc *model.RequestContext, quotaSettlement string) {
	// Single terminal emit point shared with dispatch.postProcess: fans
	// out RequestEvent + UsageEvent + ErrorEvent so every pre-dispatch
	// rejection (auth fail, idempotency replay, model-not-found) produces
	// the same fact set as a successful upstream call.
	// Spec: docs/网关企业级标准_数据体系与代码差距分析_2026-05-13.md §10.4
	observe.EmitTerminalFacts(s.emitter, rc, quotaSettlement)
}

func inferCallType(path string) string {
	switch {
	case strings.Contains(path, "/embeddings"):
		return "embedding"
	default:
		return "chat"
	}
}

func allowedModelCount(rc *model.RequestContext) int {
	if rc == nil || rc.Meta == nil {
		return 0
	}
	return len(rc.Meta.AllowedModels)
}

func requestResult(rc *model.RequestContext) string {
	if rc == nil {
		return "unknown"
	}
	if rc.StatusCode >= 500 {
		return "error"
	}
	if rc.StatusCode >= 400 {
		return "reject"
	}
	if rc.IsFallback {
		return "fallback"
	}
	return "success"
}

func (s *Server) logRequestEnd(rc *model.RequestContext, result string) {
	if rc == nil {
		return
	}
	// "请求结束" 是每个请求的唯一终点日志,grep request_id 一定能命中。
	// 这里塞够字段让 "请求在哪挂" 一目了然 — 不再需要 cross-ref 中间
	// stage 日志:
	//   - exit_point — "<stage>.<code>" 复合 ID,直接拿去 Grafana 切片
	//     (e.g. "auth.invalid_api_key" / "routing.no_available_provider"
	//     / "upstream.upstream_http_error" / "upstream.success")
	//   - fail_stage — ingress / auth / routing / providerctl / upstream / panic
	//   - fail_type / fail_code — provider-flavor 错误分类 (与 ErrorEvent 一致)
	//   - upstream_attempted — 是否真的发起过 upstream 调用 (区分 "前置拒"
	//     vs "调上游挂")
	attrs := map[string]any{
		"status":             rc.StatusCode,
		"total_ms":           time.Since(rc.StartTime).Milliseconds(),
		"fallback":           rc.IsFallback,
		"fallback_count":     rc.FallbackCount,
		"response_bytes":     rc.ResponseSizeBytes,
		"replayed":           rc.IsIdempotentReplay,
		"exit_point":         deriveExitPoint(rc),
		"upstream_attempted": rc.ProviderID != "",
	}
	if rc.FailureStage != "" {
		attrs["fail_stage"] = rc.FailureStage
	}
	if rc.FailureType != "" {
		attrs["fail_type"] = rc.FailureType
	}
	if rc.FailureCode != "" {
		attrs["fail_code"] = rc.FailureCode
	}
	if rc.UserID != "" {
		attrs["user_id"] = rc.UserID
	}
	if productName := requestEndProductName(rc.ScopeAttrs); productName != "" {
		attrs["product_name"] = productName
	}
	if productSlug := requestEndProductSlug(rc.ScopeAttrs); productSlug != "" {
		attrs["product_slug"] = productSlug
	}
	observe.LogStep(rc, "<==", "请求结束", result, attrs)
}

func requestEndProductName(scopeAttrs map[string]string) string {
	if name := strings.TrimSpace(scopeAttrs["usr.product_name"]); name != "" {
		return name
	}
	return strings.TrimSpace(scopeAttrs["product_name"])
}

func requestEndProductSlug(scopeAttrs map[string]string) string {
	if slug := strings.TrimSpace(scopeAttrs["usr.product_slug"]); slug != "" {
		return slug
	}
	return strings.TrimSpace(scopeAttrs["product_slug"])
}

// deriveExitPoint computes a compact "<stage>.<code>" identifier from
// rc state, suitable for log-based dashboards. Examples:
//
//	"upstream.success"                 — 200 from upstream, full path completed
//	"upstream.upstream_http_error"     — 5xx exhausted retries
//	"auth.invalid_api_key"             — auth chain rejected
//	"routing.no_available_provider"    — planner returned no plans
//	"providerctl.gate_reject"          — per-provider gate rejected
//	"ingress.invalid_request"          — decoder rejected
//	"ingress.idempotent_replay"        — served from idempotency cache
//	"panic.panic"                      — recovery middleware caught panic
//	"unknown.unknown"                  — fallback (should never see this)
//
// Successful upstream calls leave FailureStage empty — we synthesize
// "upstream.success" so the field is never blank on a 2xx response.
//
// Exported via model.DeriveExitPoint so observe.BuildUsageEvent can
// reach the same logic without an ingress import cycle.
func deriveExitPoint(rc *model.RequestContext) string {
	return model.DeriveExitPoint(rc)
}

// adjustTimeout sets the request deadline from stream mode plus the optional
// X-Request-Timeout client override.
//
// 两个独立时间域：
//
//	候选值 = header 合法 ? header : (流式 ? stream_timeout_ms : default_timeout_ms)
//	最终值 = min(候选值, 天花板)
//	天花板 = 流式 ? stream_timeout_ms : max_client_timeout_ms
//
// max_client_timeout_ms（240s）只约束非流式，让网关先于 nginx 300s 结束、
// 终态计费事件发得出。流式天花板是 stream_timeout_ms（1800s）。
func (s *Server) adjustTimeout(r *http.Request, rc *model.RequestContext) {
	ceilingMs := s.maxClientTimeout()
	timeoutMs := s.defaultTimeout()
	if rc.Stream {
		timeoutMs = s.streamTimeout()
		ceilingMs = timeoutMs
	}
	rc.ClientTimeoutOverride = false

	if clientTimeout := r.Header.Get("X-Request-Timeout"); clientTimeout != "" {
		if ct, err := strconv.Atoi(strings.TrimSpace(clientTimeout)); err == nil && ct > 0 {
			timeoutMs = ct
			rc.ClientTimeoutOverride = true
		}
	}

	if ceilingMs > 0 && timeoutMs > ceilingMs {
		timeoutMs = ceilingMs
	}

	rc.Deadline = rc.StartTime.Add(time.Duration(timeoutMs) * time.Millisecond)
}

const responseWriteGrace = 5 * time.Second

// adjustWriteDeadline keeps net/http's server-level WriteTimeout from
// truncating a request whose validated X-Request-Timeout extends beyond the
// process default. The request context remains authoritative; this deadline
// only leaves enough time to serialize the terminal response after it expires.
func (s *Server) adjustWriteDeadline(w http.ResponseWriter, rc *model.RequestContext) {
	if w == nil || rc == nil || rc.Deadline.IsZero() {
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(rc.Deadline.Add(responseWriteGrace))
}

// extractGeminiModel parses the bare model name from a Gemini URL path.
// /v1beta/models/gemini-2.0-flash:generateContent → "gemini-2.0-flash"
// /v1beta/models/gemini-2.5-pro:streamGenerateContent → "gemini-2.5-pro"
//
// PR-22Z: the result is intentionally a bare name (no "gemini/" prefix).
// Provider selection is the gateway's job — the model identifier is just
// identity.
func extractGeminiModel(path string) string {
	const prefix = "/v1beta/models/"
	if !strings.HasPrefix(path, prefix) {
		return ""
	}
	rest := path[len(prefix):]
	if idx := strings.Index(rest, ":"); idx > 0 {
		rest = rest[:idx]
	}
	return rest
}

// SetLivenessProbe registers (or clears, when fn is nil) a deeper
// liveness check called by /livez. Returning a non-nil error from the
// probe causes /livez to respond 503 so k8s restarts the pod. Safe to
// call concurrently; safe to swap at runtime via atomic.Pointer.
func (s *Server) SetLivenessProbe(fn func() error) {
	if fn == nil {
		s.livenessProbe.Store(nil)
		return
	}
	s.livenessProbe.Store(&fn)
}

// handleLive backs the k8s livenessProbe. Default behavior returns 200
// (the process responded), which is sufficient for "is the binary
// running". To detect process wedges (deadlock / goroutine leak / config
// sync death), callers can register a deeper probe via SetLivenessProbe;
// when set, the probe is invoked and any non-nil error switches the
// response to 503 so k8s restarts the pod.
//
// 2026-05-24 audit [A][4]: prior implementation was hard-coded 200 with
// no extension point — k8s livenessProbe could not detect wedges and
// rolling restarts had to be triggered manually.
func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	probe := s.livenessProbe.Load()
	if probe != nil {
		if err := (*probe)(); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unhealthy","error":"` + sanitizeProbeErr(err.Error()) + `"}`))
			return
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// handleReady backs the k8s readinessProbe and any LB health check that
// drives traffic admission. The HTTP status is now meaningful:
//   - 200 when ready (startup complete + not draining)
//   - 503 when draining (rolling deploy: LB must remove pod from rotation)
//   - 503 when not_ready (cold start: config not yet loaded)
//
// 2026-05-24 audit [A][4]: prior implementation always returned 200 and
// only reflected state in the body's `status` field — k8s ignores body
// for probe outcome, so draining pods kept receiving new traffic until
// SSE drain completed by accident. Operators relying on body-only
// status break gracefully (body field unchanged), but k8s probes now
// drive LB rotation correctly.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	state := "ok"
	httpStatus := http.StatusOK
	if !IsReady() {
		httpStatus = http.StatusServiceUnavailable
		if startupComplete.Load() {
			state = "draining"
		} else {
			state = "not_ready"
		}
	}
	w.WriteHeader(httpStatus)
	_, _ = w.Write([]byte(`{"status":"` + state + `"}`))
}

// sanitizeProbeErr strips characters that would break the JSON envelope
// when echoing a probe error message. Quotes/newlines/control chars are
// elided. Keeps probe error messages opaque enough not to leak internals.
func sanitizeProbeErr(s string) string {
	if len(s) > 120 {
		s = s[:120]
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '"' || c == '\\' || c < 0x20 {
			continue
		}
		out = append(out, c)
	}
	return string(out)
}

// startupComplete is set true once MarkReady has been called for the
// first time. Used by handleReady to distinguish "startup not yet
// complete" (503 + "not_ready") from "intentionally draining" (503 +
// "draining"). Set-once semantics.
var startupComplete atomic.Bool
