package upstream

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/bridge/anthropicchat"
	"github.com/tokenplatform/gateway/internal/bridge/bridgeutil/diagnostics"
	"github.com/tokenplatform/gateway/internal/bridge/responseschat"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/convert"
	"github.com/tokenplatform/gateway/internal/convert/bridges"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/passthrough"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/streaming"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/embed"
)

// Transport handles the actual HTTP call to upstream.
// Uses RequestAdapter to build the request (not raw body passthrough).
// Returns a structured result — does NOT write to ResponseWriter (for non-streaming).
type Transport interface {
	Do(ctx context.Context, plan model.AttemptPlan, rc *model.RequestContext) *model.UpstreamResult
	Stream(ctx context.Context, plan model.AttemptPlan, rc *model.RequestContext, w http.ResponseWriter) *model.UpstreamResult
}

const outboundCorrelationUserAgentPrefix = "tokenplatform-gateway request_id/"

// prepareOutboundAttempt installs request-write/response-start probes and the
// binding-scoped correlation marker. The probes are evidence boundaries:
// invoking RoundTrip is not enough to say a provider could have charged; the
// complete request body must have been written successfully.
func prepareOutboundAttempt(req *http.Request, plan model.AttemptPlan, rc *model.RequestContext) *http.Request {
	if req == nil || rc == nil {
		return req
	}
	rc.UpstreamStarted = false
	rc.ResponseStarted = false
	rc.UpstreamCorrelationID = ""
	rc.UpstreamCorrelationMode = ""

	mode := ""
	if plan.OutboundSpec != nil {
		mode = plan.OutboundSpec.RequestCorrelationMode
	}
	// Backward compatibility for direct callers/tests that predate the
	// binding field. Planner-produced attempts use OutboundSpec exclusively.
	if mode == "" && plan.EmitGatewayRequestID {
		mode = model.RequestCorrelationGatewayHeader
	}
	switch mode {
	case model.RequestCorrelationGatewayHeader:
		req.Header.Set("X-Gateway-Request-ID", rc.RequestID)
	case model.RequestCorrelationUserAgent:
		appendCorrelationUserAgent(req, rc.RequestID)
	case model.RequestCorrelationGatewayHeaderAndUserAgent:
		req.Header.Set("X-Gateway-Request-ID", rc.RequestID)
		appendCorrelationUserAgent(req, rc.RequestID)
	default:
		mode = ""
	}
	if mode != "" {
		rc.UpstreamCorrelationID = rc.RequestID
		rc.UpstreamCorrelationMode = mode
	}

	// Pass the caller's own X-Session-ID through to the upstream. Providers
	// with session/instance-affinity caching (e.g. Tencent TokenHub/ADP keep
	// one session on the same inference instance for KV-cache reuse) need it;
	// upstreams that don't know the header ignore it. Pure passthrough: the
	// gateway never invents a value, so requests without the header are
	// byte-identical to before.
	if sid := strings.TrimSpace(rc.SessionID); sid != "" {
		req.Header.Set("X-Session-ID", sid)
	}

	trace := &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				rc.UpstreamStarted = true
			}
		},
		GotFirstResponseByte: func() {
			rc.ResponseStarted = true
		},
	}
	return req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
}

func appendCorrelationUserAgent(req *http.Request, requestID string) {
	marker := outboundCorrelationUserAgentPrefix + requestID
	existing := strings.TrimSpace(req.Header.Get("User-Agent"))
	if existing != "" {
		marker = existing + " " + marker
	}
	req.Header.Set("User-Agent", marker)
}

func emitUpstreamRequestRawBody(emitter observe.EventEmitter, rc *model.RequestContext, req *http.Request) {
	if emitter == nil || rc == nil || req == nil || req.Body == nil {
		return
	}
	payload, err := io.ReadAll(req.Body)
	if err != nil {
		req.Body = io.NopCloser(bytes.NewReader(nil))
		return
	}
	req.Body = io.NopCloser(bytes.NewReader(payload))
	req.ContentLength = int64(len(payload))
	observe.EmitUpstreamRequestRawBody(emitter, rc, req, payload)
}

// TransportOptions holds configuration (injected, not imported from infra).
type TransportOptions struct {
	TimeoutMs           int // fallback when a direct caller provides no RequestContext deadline
	StreamTimeoutMs     int
	FirstTokenTimeoutMs int // streaming first-token watchdog

	// StreamIdleTimeoutMs caps silence BETWEEN SSE frames after the first
	// token. Distinct from FirstTokenTimeoutMs (pre-first-byte) and
	// StreamTimeoutMs (hard total fuse). Default 300000 (300s). Negative
	// disables. Aligns with Bifrost IdleTimeoutReader: any upstream bytes
	// (including comment keepalives) reset the clock until finish_reason,
	// after which comments stop resetting so parked-after-finish can fire.
	// See sse_transport.go.
	StreamIdleTimeoutMs int

	// ProviderFirstTokenTimeoutMs overrides FirstTokenTimeoutMs per upstream
	// provider (key = AttemptPlan.ProviderID). A positive value for the
	// request's provider wins over the global FirstTokenTimeoutMs; an absent
	// or non-positive entry falls back to the global value. Sourced from
	// gateway.yaml (upstream.provider_first_token_timeout_ms) and injected at
	// construction — it is NOT part of the Redis-driven PlatformConfig, so it
	// stays a gateway-local knob (lets a slow-first-token provider such as a
	// reasoning model get a longer TTFB without inflating it for everyone).
	// Honoured on the streaming path (see sse_transport.go). Non-streaming
	// calls use the request's absolute deadline for both TTFB and total time.
	ProviderFirstTokenTimeoutMs map[string]int

	// ProviderStreamIdleTimeoutMs overrides StreamIdleTimeoutMs per upstream
	// provider_id. Gateway-local (yaml upstream.provider_stream_idle_timeout_ms);
	// not Redis-driven. Positive wins; absent/<=0 falls through to global.
	ProviderStreamIdleTimeoutMs map[string]int

	// StreamUsageDrainMs is the short-tail window used to keep reading the
	// upstream SSE body (without forwarding to the client) after an idle or
	// hard timeout, hoping to catch a trailing provider usage frame.
	// Default 5000 (5s). Negative disables. Long/resume drain stays off.
	StreamUsageDrainMs int

	// StreamUsageDrainMaxConcurrent caps how many short-tail drains may run
	// process-wide at once (semaphore). Default 64. Non-positive after
	// normalize with a disabled drain budget skips acquisition.
	StreamUsageDrainMaxConcurrent int

	// Connection pool settings (outbound to upstream providers).
	// Zero values use sensible defaults.
	MaxIdleConns        int // default 256
	MaxIdleConnsPerHost int // default 64
	MaxConnsPerHost     int // default 128
	IdleConnTimeoutMs   int // default 120000 (2min)

	// RawBodyCaptureEnabled emits upstream_request/upstream_response raw body
	// events. Requires Emitter. Default false because payloads may contain
	// user content.
	RawBodyCaptureEnabled bool
	Emitter               observe.EventEmitter

	// DNSCacheTTLMs is the positive TTL for hostname→IP cache entries.
	// 0 disables the cache and falls back to the system resolver per dial.
	// Default 30000 (30s) via normalizeTransportOptions. Steady-state HTTP/2
	// reuses an established connection, so the cache pays off on cold start,
	// new provider rotation, and post-idle reconnects.
	DNSCacheTTLMs int

	// DNSCacheNegativeTTLMs is the TTL for failed lookups so a flapping host
	// doesn't hammer the resolver. Default 5000 (5s). Ignored if cache off.
	DNSCacheNegativeTTLMs int

	// SSEWriteTimeoutMs caps how long a single SSE chunk write to the client
	// may take before we treat the client as a slow reader and tear down the
	// upstream connection. Default 10000 (10s). Each chunk resets the
	// deadline; this is per-chunk, not per-stream. A timeout cancels the
	// stream context which propagates to the upstream Do() request and
	// releases the provider connection back to the pool.
	SSEWriteTimeoutMs int

	// SSEKeepaliveIntervalMs sets the cadence of `: keepalive\n\n` SSE
	// comment frames injected during upstream silence. Default 15000 (15s).
	// A negative value disables injection entirely.
	//
	// Rationale (P0-1, 2026-05-25): long-running LLM streams traverse
	// ALB / NAT / reverse-proxy chains whose idle timers commonly default
	// to 60s. When upstream is "thinking" (no data flow for tens of
	// seconds), the first such device sends RST and the gateway-to-client
	// stream dies, even though both sockets remain technically open.
	// Periodic SSE comment frames are the protocol-blessed way to keep
	// every intermediate idle timer pinned. Anthropic and OpenAI both do
	// this on their own SSE endpoints.
	//
	// Set to a value strictly less than the smallest intermediate idle
	// timer in the deployment (typically 15-20s for default ALB).
	SSEKeepaliveIntervalMs int

	// MaxResponseBytes caps the size of a non-streaming upstream response
	// body read by Do(). When the upstream sends more than this, the
	// gateway tears the connection down and returns 502
	// upstream_response_too_large rather than risk multi-GiB memory
	// pressure (BUG-10, 2026-05-22). Default 50 MiB. Set to a negative
	// value to disable (NOT recommended outside benchmarks).
	//
	// Streaming responses (Stream()) are not bounded by this knob — they
	// pipe chunks to the client and never buffer the full body. The
	// per-SSE-event cap lives on SSEMaxEventBytes below.
	MaxResponseBytes int

	// SSEMaxEventBytes caps the cumulative size of one logical SSE event
	// block (all lines from upstream up to the boundary blank line).
	// Without this cap, a malicious or malformed upstream sending a
	// single line with no '\n' (or a many-line block) could grow the
	// per-request buffer unboundedly and OOM the gateway process — the
	// stream path is separate from MaxResponseBytes which only bounds
	// Do() / non-streaming reads.
	//
	// Default 4 MiB (4_194_304). Set to a negative value to disable
	// (NOT recommended outside benchmarks). When the cap is hit the
	// gateway emits 502 with disconnect=upstream_oversize_frame and
	// closes the upstream connection.
	//
	// #46 2026-05-26.
	SSEMaxEventBytes int

	// UpstreamErrorBodyLogCapBytes bounds how much of an upstream 4xx/5xx
	// response body is inspected to build the redacted structural slog
	// summary. Raw body bytes never enter slog. Distinct from
	// MaxResponseBytes, which bounds what the gateway accepts at all.
	// 0 → in-code default (defaultUpstreamErrorBodyLogCap). Negative →
	// unlimited inspection (not recommended on a hot path).
	UpstreamErrorBodyLogCapBytes int

	// Sink is the streaming generation/delivery split drain (PR-1).
	// Nil → behaves identically to legacy path (the Stream() / Do()
	// fast path checks for nil before invoking). NoOpSink{} works too
	// and is the recommended default until PR-3 wires the real sinks
	// — both shapes preserve byte-level legacy behaviour. RedisSink
	// (PR-4) lands here when persistence_level >= result_only.
	//
	// See docs/2026-05-23-design-generation-delivery-split.md for the
	// full architecture rationale.
	Sink streaming.StreamSink
}

type transportClientSet struct {
	doClient        *http.Client
	streamClient    *http.Client
	doTransport     *http.Transport
	streamTransport *http.Transport
}

func (s *transportClientSet) closeIdle() {
	if s == nil {
		return
	}
	if s.doTransport != nil {
		s.doTransport.CloseIdleConnections()
	}
	if s.streamTransport != nil {
		s.streamTransport.CloseIdleConnections()
	}
}

// HTTPTransport is the default HTTP-based transport.
// It uses provider/baseURL host buckets so each upstream host gets its own
// non-streaming and streaming client pool while still avoiding per-key pool
// explosion.
type HTTPTransport struct {
	mu       sync.RWMutex
	buckets  map[string]*transportClientSet
	adapters *AdapterRegistry
	rt       atomic.Pointer[transportRuntime]
	// dnsCache is shared across all per-host bucketed clients so a hostname
	// resolved for one credential is reused by every other credential
	// targeting the same provider host. Nil = cache disabled (raw resolver).
	dnsCache *DNSCache
}

type transportRuntime struct {
	defaultClient *transportClientSet
	opts          TransportOptions
	fastPath      FastPathPolicy
}

func NewHTTPTransport(opts TransportOptions, adapters *AdapterRegistry) *HTTPTransport {
	opts = normalizeTransportOptions(opts)
	resizeStreamUsageDrainSem(opts.StreamUsageDrainMaxConcurrent)
	var dns *DNSCache
	if opts.DNSCacheTTLMs > 0 {
		dns = NewDNSCache(
			time.Duration(opts.DNSCacheTTLMs)*time.Millisecond,
			time.Duration(opts.DNSCacheNegativeTTLMs)*time.Millisecond,
		)
	}
	t := &HTTPTransport{
		buckets:  make(map[string]*transportClientSet),
		adapters: adapters,
		dnsCache: dns,
	}
	t.rt.Store(&transportRuntime{
		defaultClient: newTransportClientSet(opts, dns),
		opts:          opts,
		fastPath:      DefaultFastPathPolicy(),
	})
	return t
}

// DNSCache exposes the shared resolver cache for diagnostics endpoints.
// May be nil when caching is disabled via DNSCacheTTLMs=0.
func (t *HTTPTransport) DNSCache() *DNSCache {
	if t == nil {
		return nil
	}
	return t.dnsCache
}

// providerOverrideLogged dedupes the "per-provider timeout override in
// effect" info log: one line per (kind, providerID, value) per process,
// so a hot-reload that changes the value logs again while steady-state
// per-request lookups stay silent.
var providerOverrideLogged sync.Map

func logProviderTimeoutOverrideOnce(kind, providerID string, valueMs int) {
	key := kind + "|" + providerID + "|" + strconv.Itoa(valueMs)
	if _, loaded := providerOverrideLogged.LoadOrStore(key, struct{}{}); !loaded {
		slog.Info("per-provider timeout override in effect",
			"kind", kind,
			"provider_id", providerID,
			"timeout_ms", valueMs,
		)
	}
}

// effectiveFirstTokenTimeoutMs returns the per-provider first-token (TTFB)
// timeout override for providerID when one is set (>0), otherwise the global
// FirstTokenTimeoutMs. Indexing a nil map yields 0, so a missing override is
// safe and falls through to the global value.
func effectiveFirstTokenTimeoutMs(opts TransportOptions, providerID string) int {
	if ov := opts.ProviderFirstTokenTimeoutMs[providerID]; ov > 0 {
		logProviderTimeoutOverrideOnce("first_token_timeout_ms", providerID, ov)
		return ov
	}
	return opts.FirstTokenTimeoutMs
}

func effectiveStreamIdleTimeoutMs(opts TransportOptions, providerID string) int {
	if ov := opts.ProviderStreamIdleTimeoutMs[providerID]; ov > 0 {
		logProviderTimeoutOverrideOnce("stream_idle_timeout_ms", providerID, ov)
		return ov
	}
	return opts.StreamIdleTimeoutMs
}

func normalizeTransportOptions(opts TransportOptions) TransportOptions {
	if opts.MaxIdleConns <= 0 {
		opts.MaxIdleConns = 256
	}
	if opts.MaxIdleConnsPerHost <= 0 {
		opts.MaxIdleConnsPerHost = 64
	}
	if opts.MaxConnsPerHost <= 0 {
		opts.MaxConnsPerHost = 128
	}
	if opts.TimeoutMs <= 0 {
		opts.TimeoutMs = 60000
	}
	if opts.StreamTimeoutMs <= 0 {
		opts.StreamTimeoutMs = 1800000
	}
	if opts.FirstTokenTimeoutMs <= 0 {
		opts.FirstTokenTimeoutMs = 60000
	}
	// Stream idle: 0 → 300s default; negative → explicitly disabled.
	if opts.StreamIdleTimeoutMs == 0 {
		opts.StreamIdleTimeoutMs = 300_000
	} else if opts.StreamIdleTimeoutMs < 0 {
		opts.StreamIdleTimeoutMs = 0
	}
	// Short-tail usage drain: 0 → 5s default; negative → disabled.
	if opts.StreamUsageDrainMs == 0 {
		opts.StreamUsageDrainMs = 5_000
	} else if opts.StreamUsageDrainMs < 0 {
		opts.StreamUsageDrainMs = 0
	}
	if opts.StreamUsageDrainMaxConcurrent == 0 {
		opts.StreamUsageDrainMaxConcurrent = 64
	} else if opts.StreamUsageDrainMaxConcurrent < 0 {
		opts.StreamUsageDrainMaxConcurrent = 0
	}
	// DNS cache defaults: 30s positive, 5s negative. Set to a negative value
	// to explicitly disable (rare — only useful when running against a
	// resolver that itself caches aggressively and you want fall-through).
	if opts.DNSCacheTTLMs == 0 {
		opts.DNSCacheTTLMs = 30_000
	} else if opts.DNSCacheTTLMs < 0 {
		opts.DNSCacheTTLMs = 0
	}
	if opts.DNSCacheNegativeTTLMs == 0 {
		opts.DNSCacheNegativeTTLMs = 5_000
	} else if opts.DNSCacheNegativeTTLMs < 0 {
		opts.DNSCacheNegativeTTLMs = 0
	}
	if opts.SSEWriteTimeoutMs <= 0 {
		opts.SSEWriteTimeoutMs = 10_000
	}
	// SSEKeepaliveIntervalMs default 15s; negative is "explicitly disabled".
	// 0 (unset) falls through to default.
	if opts.SSEKeepaliveIntervalMs == 0 {
		opts.SSEKeepaliveIntervalMs = 15_000
	} else if opts.SSEKeepaliveIntervalMs < 0 {
		opts.SSEKeepaliveIntervalMs = 0
	}
	// BUG-10: 50 MiB default cap for non-streaming upstream response bodies.
	// 0 falls back to the default; negative explicitly disables (for benchmarks).
	if opts.MaxResponseBytes == 0 {
		opts.MaxResponseBytes = defaultMaxResponseBytes
	} else if opts.MaxResponseBytes < 0 {
		opts.MaxResponseBytes = 0
	}
	// #46 2026-05-26: 4 MiB default cap per SSE event block. 0 → default,
	// negative → explicitly disabled (for benchmarks / regression tests).
	if opts.SSEMaxEventBytes == 0 {
		opts.SSEMaxEventBytes = defaultSSEMaxEventBytes
	} else if opts.SSEMaxEventBytes < 0 {
		opts.SSEMaxEventBytes = 0
	}
	return opts
}

// defaultMaxResponseBytes is the production fall-back when
// upstream.max_response_bytes is unset (BUG-10). 50 MiB is well above any
// legitimate non-streaming completion (GPT-4o-mini @ 32k tokens ≈ 200 KiB
// JSON; embedding batches of 2048 cap around 8 MiB) while still leaving
// ample headroom against the 104 MiB amplification we saw in probe-064.
const defaultMaxResponseBytes = 52_428_800 // 50 MiB

const codeGeminiNativePartsRequirePassthrough = "gemini_native_parts_require_passthrough"

// patchJSONStringField rewrites a single top-level string field in a JSON
// object while preserving every other byte. Used by native/same-wire raw
// passthrough paths to swap an alias `model` for the catalog-resolved
// UpstreamModel without going through the full convert layer.
func patchJSONStringField(body []byte, field, value string) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, fmt.Errorf("json body must be an object")
	}

	type replacement struct {
		start int
		end   int
	}
	var replacements []replacement
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, fmt.Errorf("json object key must be a string")
		}
		if key != field {
			var discard any
			if err := dec.Decode(&discard); err != nil {
				return nil, err
			}
			continue
		}
		start, err := jsonObjectValueStart(body, int(dec.InputOffset()))
		if err != nil {
			return nil, err
		}
		valueTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if _, ok := valueTok.(string); !ok {
			return nil, fmt.Errorf("json field %q must be a string", field)
		}
		replacements = append(replacements, replacement{start: start, end: int(dec.InputOffset())})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if len(replacements) == 0 {
		return nil, fmt.Errorf("json field %q not found", field)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	out := append([]byte(nil), body...)
	for i := len(replacements) - 1; i >= 0; i-- {
		r := replacements[i]
		next := make([]byte, 0, len(out)-(r.end-r.start)+len(encoded))
		next = append(next, out[:r.start]...)
		next = append(next, encoded...)
		next = append(next, out[r.end:]...)
		out = next
	}
	return out, nil
}

func jsonObjectValueStart(body []byte, keyEnd int) (int, error) {
	i := skipJSONWhitespace(body, keyEnd)
	if i >= len(body) || body[i] != ':' {
		return 0, fmt.Errorf("json object key missing colon")
	}
	i = skipJSONWhitespace(body, i+1)
	if i >= len(body) {
		return 0, fmt.Errorf("json object value missing")
	}
	return i, nil
}

func skipJSONWhitespace(body []byte, i int) int {
	for i < len(body) {
		switch body[i] {
		case ' ', '\n', '\r', '\t':
			i++
		default:
			return i
		}
	}
	return i
}

// defaultSSEMaxEventBytes is the per-SSE-event cap default. 4 MiB
// comfortably exceeds any legitimate streaming chunk (OpenAI delta
// chunks are typically <1 KB; Gemini full-candidate events under 100
// KB; the biggest tool_call arguments deltas in practice <500 KB) while
// stopping the obvious OOM attack vector (single line with no newline).
// #46 2026-05-26.
const defaultSSEMaxEventBytes = 4_194_304 // 4 MiB

func newTransportClientSet(opts TransportOptions, dns *DNSCache) *transportClientSet {
	idleTimeout := 120 * time.Second
	if opts.IdleConnTimeoutMs > 0 {
		idleTimeout = time.Duration(opts.IdleConnTimeoutMs) * time.Millisecond
	}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	dialContext := dialer.DialContext
	if dns != nil {
		dialContext = dns.DialContext(dialer)
	}
	// ClientSessionCache enables TLS session resumption — subsequent
	// connections to the same upstream skip the full ~100ms handshake
	// (especially noticeable for cross-region upstreams). LRU cap 128
	// is well above the typical fleet of distinct upstream hosts;
	// per-host session data is small (KB-range) so capacity 128 is
	// negligible memory. Shared by both doTransport and streamTransport
	// — same upstream host, same TLS session pool.
	tlsCfg := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		ClientSessionCache: tls.NewLRUClientSessionCache(128),
	}

	doTransport := &http.Transport{
		DialContext:         dialContext,
		MaxIdleConns:        opts.MaxIdleConns,
		MaxIdleConnsPerHost: opts.MaxIdleConnsPerHost,
		MaxConnsPerHost:     opts.MaxConnsPerHost,
		IdleConnTimeout:     idleTimeout,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     tlsCfg,
		ForceAttemptHTTP2:   true,
		DisableCompression:  true,
	}

	// T96 (2026-05-21): floor raised 512 → 2048 to absorb 5%-active SSE
	// at 10k in-flight users (500 concurrent streams per upstream host)
	// without saturating the per-host TCP slot count. Per-host caps still
	// scale linearly with MaxConnsPerHost*4 for deployments that bump it
	// via config. Single-process upper bound = floor; production should
	// set MaxConnsPerHost = expected_RPS / (provider_p50_seconds * 4).
	streamMaxConns := max(opts.MaxConnsPerHost*4, 2048)
	streamTransport := &http.Transport{
		DialContext:         dialContext,
		MaxIdleConns:        opts.MaxIdleConns * 2,
		MaxIdleConnsPerHost: opts.MaxIdleConnsPerHost * 2,
		MaxConnsPerHost:     streamMaxConns,
		IdleConnTimeout:     idleTimeout,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     tlsCfg,
		ForceAttemptHTTP2:   true,
		DisableCompression:  true,
	}

	return &transportClientSet{
		doClient: &http.Client{
			Transport: doTransport,
		},
		streamClient: &http.Client{
			Transport: streamTransport,
		},
		doTransport:     doTransport,
		streamTransport: streamTransport,
	}
}

func (t *HTTPTransport) currentOptions() TransportOptions {
	return t.runtime().opts
}

// CurrentOptions returns the post-normalized TransportOptions snapshot.
// Exported for startup logging / admindebug surfaces that want to read the
// effective values (e.g. SSEKeepaliveIntervalMs after defaults applied).
// The returned struct is a copy; modifying it does not affect the
// transport.
func (t *HTTPTransport) CurrentOptions() TransportOptions {
	return t.currentOptions()
}

func (t *HTTPTransport) runtime() *transportRuntime {
	if t == nil {
		return &transportRuntime{}
	}
	if rt := t.rt.Load(); rt != nil {
		return rt
	}
	return &transportRuntime{}
}

func transportBucketKey(providerID, baseURL string) string {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		if providerID == "" {
			return "default"
		}
		return providerID + "|default"
	}
	if u, err := url.Parse(baseURL); err == nil && u.Host != "" {
		scheme := u.Scheme
		if scheme == "" {
			scheme = "http"
		}
		return providerID + "|" + scheme + "://" + u.Host
	}
	return providerID + "|" + strings.TrimRight(baseURL, "/")
}

func (t *HTTPTransport) clientSetForPlan(plan model.AttemptPlan) *transportClientSet {
	key := transportBucketKey(plan.ProviderID, plan.BaseURL)

	t.mu.RLock()
	if clients, ok := t.buckets[key]; ok {
		t.mu.RUnlock()
		return clients
	}
	t.mu.RUnlock()

	t.mu.Lock()
	defer t.mu.Unlock()
	if clients, ok := t.buckets[key]; ok {
		return clients
	}
	clients := newTransportClientSet(t.runtime().opts, t.dnsCache)
	t.buckets[key] = clients
	return clients
}

// buildUpstreamRequest is the dispatch decision point. When the fast path is
// eligible AND the request body is byte-for-byte safe to forward (matching
// model, no platform-internal fields), it forwards rc.RawBody unchanged via
// the adapter's RawRequestAdapter — skipping the StandardRequest
// decode/encode roundtrip entirely. Any failure in the fast path silently
// falls back to the standard path so behaviour is preserved on regression.
func (t *HTTPTransport) buildUpstreamRequest(adapter RequestAdapter, plan model.AttemptPlan, rc *model.RequestContext) (*http.Request, error) {
	if rc != nil {
		plan.GeminiAltSSE = rc.GeminiAltSSE
	}
	// 2026-05-25 observability: oncall must be able to tell, per request,
	// whether the upstream call took the byte-for-byte raw passthrough or
	// the convert path. The two paths have different field-retention
	// semantics — most importantly, raw passthrough preserves Anthropic
	// cache_control / tools cache_control / OpenAI vendor extensions
	// verbatim, while the convert path normalizes them and may drop them
	// (Anthropic cache_control on tools[] / image_url multimodal,
	// OpenAI max_tokens → max_completion_tokens rewrite that also
	// disturbs prefix cache hashing).
	pickedPath := "convert"
	skipReason := ""
	// #58 (2026-05-27): emit a single decision step per request rather than
	// a hot-path slog.Debug. The decision_steps slice is already O(N gates)
	// per request, so one more entry here costs nothing observable, and
	// operators investigating "did this request go raw / patch / convert?"
	// can join on RequestEvent without a separate log stream.
	//
	// Per-request slog.Debug was deliberately removed earlier (no value
	// in production, every-request noise); this restores the diagnostic
	// at the event-pipeline layer, where sampling / retention / dashboards
	// already handle volume.
	defer func() {
		if rc == nil {
			return
		}
		attrs := map[string]any{
			"path":              pickedPath,
			"skip_reason":       skipReason,
			"provider_id":       plan.ProviderID,
			"upstream_protocol": upstreamProtocolFromPlan(plan),
			"logical_model":     rc.Hints.Model,
			"upstream_model":    plan.UpstreamModel,
			"model_match":       rc.Hints.Model == plan.UpstreamModel,
			"requires_rewrite":  rc.RequiresUpstreamBodyRewrite,
			"responses_mode":    rc.ResponsesMode,
			"responses_native":  rc.ResponsesMode == model.ResponsesModeNativePassthrough,
			"raw_body_size":     len(rc.RawBody),
		}
		if plan.OutboundSpec != nil {
			attrs["response_bridge"] = plan.OutboundSpec.Bridge
			attrs["translator"] = plan.OutboundSpec.TranslatorKey
		}
		observe.RecordDecision(rc, "upstream", "build_path", pickedPath, "summary",
			model.EventPriorityNormal, attrs)
	}()

	if err := validateTranslatorKeyForExecution(plan); err != nil {
		pickedPath = "translator_guard"
		skipReason = "translator_outbound_mismatch"
		return nil, err
	}
	upstreamProto := upstreamProtocolFromPlan(plan)
	if !passthrough.SameWireCapabilityAdmissionDisabled(protocolFromRequest(rc), upstreamProto) {
		recordRequestParamPolicyDispositions(rc, plan)
		if err := enforceRequestParamPolicyRejects(rc, plan); err != nil {
			pickedPath = "request_param_policy_reject"
			skipReason = "request_param_policy_reject"
			return nil, err
		}
	}

	if canGeminiRawPassthrough(rc, upstreamProto) {
		if rawAdapter, ok := adapter.(RawRequestAdapter); ok {
			rawPlan := plan
			rawPlan.Stream = rc.Stream
			req, err := rawAdapter.BuildRequestRaw(rawPlan, rc.RawBody)
			if err == nil {
				pickedPath = "gemini_raw_passthrough"
				return req, nil
			}
			skipReason = "gemini_raw_adapter_build_failed"
		} else {
			skipReason = "adapter_no_raw_passthrough"
		}
	}

	rt := t.runtime()
	if canSameWireModelAliasPatch(rt.fastPath, rc, plan, upstreamProto) {
		if rawAdapter, ok := adapter.(RawRequestAdapter); ok {
			if patched, perr := patchJSONStringField(rc.RawBody, "model", plan.UpstreamModel); perr == nil {
				if req, rerr := rawAdapter.BuildRequestRaw(plan, patched); rerr == nil {
					pickedPath = sameWireModelPatchPath(rc)
					return req, nil
				}
				skipReason = "raw_adapter_build_failed"
			} else {
				skipReason = "same_wire_model_patch_failed"
			}
		} else {
			skipReason = "adapter_no_raw_passthrough"
		}
	}

	// Responses-native zero-copy passthrough. The alias-model case (#53) is
	// now handled above by canSameWireModelAliasPatch, which patches only the
	// top-level "model" key and raw-forwards every other field. Here the model
	// already matches UpstreamModel, so the raw body forwards untouched. The
	// model-match guard is load-bearing: if an alias ever reached this branch
	// (e.g. the patch above failed on a malformed body), zero-copying the
	// unpatched body would resurrect the #53 "unknown model" rejection — so we
	// fall through to the generic gate + convert path instead.
	if rc != nil &&
		rc.ResponsesMode == model.ResponsesModeNativePassthrough &&
		len(rc.RawBody) > 0 &&
		(rc.Hints.Model == "" || rc.Hints.Model == plan.UpstreamModel) {
		if rawAdapter, ok := adapter.(RawRequestAdapter); ok {
			pickedPath = "zero_copy_responses_native"
			return rawAdapter.BuildRequestRaw(plan, rc.RawBody)
		}
	}

	// Fast path is always attempted; eligibility is decided per-request by the
	// data-driven CanZeroCopyPassthrough gate (the global on/off env knob was
	// retired). Ineligible requests fall through to the standard convert path.
	if rt.fastPath.CanZeroCopyPassthrough(rc, plan, upstreamProto) {
		if rawAdapter, ok := adapter.(RawRequestAdapter); ok {
			if req, rerr := rawAdapter.BuildRequestRaw(plan, rc.RawBody); rerr == nil {
				pickedPath = "zero_copy_fast_path"
				return req, nil
			}
			skipReason = "raw_adapter_build_failed"
		} else {
			skipReason = "adapter_no_raw_passthrough"
		}
	} else {
		// Caller hit one of the CanZeroCopyPassthrough rejections.
		// Surface the most likely cause from rc state — these
		// branches mirror the conditions in fast_path.go
		// without re-running them.
		switch {
		case rc == nil || len(rc.RawBody) == 0:
			skipReason = "no_raw_body"
		case rc.Hints.Model == "" || rc.Hints.Model != plan.UpstreamModel:
			skipReason = "model_name_mismatch"
		case rc.RequiresUpstreamBodyRewrite:
			skipReason = "requires_body_rewrite"
		default:
			skipReason = "wire_protocol_or_other_eligibility_fail"
		}
	}
	if requiresGeminiNativePartsPassthrough(rc) {
		pickedPath = "gemini_native_parts_reject"
		skipReason = codeGeminiNativePartsRequirePassthrough
		recordGeminiNativePartsRequirePassthroughDisposition(rc, plan)
		return nil, geminiNativePartsRequirePassthroughError(rc)
	}
	if isAnthropicToOpenAIChatBridge(plan) {
		rawAdapter, ok := adapter.(RawRequestAdapter)
		if !ok {
			pickedPath = "anthropic_to_chat_raw_bridge"
			skipReason = "adapter_no_raw_passthrough"
			return nil, fmt.Errorf("bridge_raw_adapter_missing: bridge=%s adapter=%s", plan.OutboundSpec.Bridge, adapter.Name())
		}
		if rc == nil || len(rc.RawBody) == 0 {
			pickedPath = "anthropic_to_chat_raw_bridge"
			skipReason = "no_raw_body"
			return nil, &model.APIError{
				HTTPStatus: http.StatusBadRequest,
				Type:       "invalid_request_error",
				Code:       "unsupported_anthropic_bridge_field",
				Message:    "unsupported_anthropic_bridge_field: raw Anthropic request body is required",
				Param:      "body",
			}
		}
		recordConvertStripDispositions(rc, plan)
		body, _, _, err := anthropicchat.TranslateRequest(rc.RawBody, anthropicChatBridgeOptions(plan))
		if err != nil {
			pickedPath = "anthropic_to_chat_raw_bridge_reject"
			skipReason = "anthropic_to_chat_translate_failed"
			return nil, anthropicChatBridgeAPIError(err)
		}
		req, err := rawAdapter.BuildRequestRaw(plan, body)
		if err != nil {
			pickedPath = "anthropic_to_chat_raw_bridge"
			skipReason = "raw_adapter_build_failed"
			return nil, err
		}
		pickedPath = "anthropic_to_chat_raw_bridge"
		return req, nil
	}
	if isResponsesToOpenAIChatBridge(plan) {
		rawAdapter, ok := adapter.(RawRequestAdapter)
		if !ok {
			pickedPath = "responses_to_chat_raw_bridge"
			skipReason = "adapter_no_raw_passthrough"
			return nil, fmt.Errorf("bridge_raw_adapter_missing: bridge=%s adapter=%s", plan.OutboundSpec.Bridge, adapter.Name())
		}
		if rc == nil || len(rc.RawBody) == 0 {
			pickedPath = "responses_to_chat_raw_bridge"
			skipReason = "no_raw_body"
			return nil, &model.APIError{
				HTTPStatus: http.StatusBadRequest,
				Type:       "invalid_request_error",
				Code:       "missing_param",
				Message:    "missing_param: raw Responses request body is required",
				Param:      "body",
			}
		}
		body, _, decisions, err := responseschat.TranslateRequest(rc.RawBody, responsesChatBridgeOptions(plan))
		recordResponsesChatBridgeDecisions(rc, plan, decisions)
		if err != nil {
			pickedPath = "responses_to_chat_raw_bridge_reject"
			skipReason = "responses_to_chat_translate_failed"
			return nil, responsesChatBridgeAPIError(err)
		}
		req, err := rawAdapter.BuildRequestRaw(plan, body)
		if err != nil {
			pickedPath = "responses_to_chat_raw_bridge"
			skipReason = "raw_adapter_build_failed"
			return nil, err
		}
		pickedPath = "responses_to_chat_raw_bridge"
		return req, nil
	}
	// G6 raw-first convert-fallback guard (design §2.4/§2.5, risk R2):
	// decoder-admitted FeatureInventory marks are NOT representable in
	// rc.Std — letting adapter.BuildRequest synthesize from Std here would
	// silently drop them. Generalizes the gemini_native_parts_reject
	// pattern above: fail closed with the same deterministic error the
	// decode-time reject used, recorded as FieldDisposition evidence.
	// Raw paths (same-wire passthrough / zero-copy / explicit raw bridges)
	// have all returned before this point — the bridges own their own
	// fail-closed vocabulary reject.
	if rejectErr := featureInventoryConvertRejectError(rc); rejectErr != nil {
		pickedPath = "feature_inventory_convert_reject"
		skipReason = rejectErr.Code
		recordFeatureInventoryConvertRejectDisposition(rc, plan, rejectErr)
		return nil, rejectErr
	}
	// Convert path is taken (NOT zero-copy) — convert.StandardToX will strip
	// protocol-foreign fields. Record that as FieldDisposition evidence here
	// (and ONLY here, so we never claim a strip that a zero-copy passthrough
	// did not actually perform). PR11-C / deep-protocol-rigor §3.1.
	recordConvertStripDispositions(rc, plan)
	return adapter.BuildRequest(plan, rc.Std)
}

func sameWireModelPatchPath(rc *model.RequestContext) string {
	if rc != nil && rc.ResponsesMode == model.ResponsesModeNativePassthrough {
		return "responses_native_model_patch"
	}
	return "same_wire_model_patch"
}

func isAnthropicToOpenAIChatBridge(plan model.AttemptPlan) bool {
	return plan.OutboundSpec != nil && plan.OutboundSpec.Bridge == bindingspec.BridgeAnthropicToOpenAIChat
}

func isResponsesToOpenAIChatBridge(plan model.AttemptPlan) bool {
	return plan.OutboundSpec != nil && plan.OutboundSpec.Bridge == bindingspec.BridgeResponsesToChat
}

func anthropicChatBridgeOptions(plan model.AttemptPlan) anthropicchat.Options {
	if plan.OutboundSpec == nil {
		return anthropicchat.Options{UpstreamModel: plan.UpstreamModel}
	}
	return anthropicchat.Options{
		UpstreamModel:           plan.UpstreamModel,
		RequestFieldDisposition: plan.OutboundSpec.RequestFieldDisposition,
		RequestParamPolicy:      plan.OutboundSpec.RequestParamPolicy,
		CompatibilityMode:       plan.OutboundSpec.CompatibilityMode,
	}
}

func responsesChatBridgeOptions(plan model.AttemptPlan) responseschat.Options {
	if plan.OutboundSpec == nil {
		return responseschat.Options{UpstreamModel: plan.UpstreamModel}
	}
	return responseschat.Options{
		UpstreamModel:           plan.UpstreamModel,
		RequestFieldDisposition: plan.OutboundSpec.RequestFieldDisposition,
		RequestParamPolicy:      plan.OutboundSpec.RequestParamPolicy,
		CompatibilityMode:       plan.OutboundSpec.CompatibilityMode,
	}
}

func anthropicChatBridgeAPIError(err error) error {
	var bridgeErr *anthropicchat.Error
	if !errors.As(err, &bridgeErr) {
		return err
	}
	return &model.APIError{
		HTTPStatus: bridgeErr.HTTPStatus,
		Type:       bridgeErr.Type,
		Code:       bridgeErr.Code,
		Message:    bridgeErr.Message,
		Param:      bridgeErr.Param,
	}
}

func responsesChatBridgeAPIError(err error) error {
	var bridgeErr *responseschat.Error
	if !errors.As(err, &bridgeErr) {
		return err
	}
	return &model.APIError{
		HTTPStatus: bridgeErr.HTTPStatus,
		Type:       bridgeErr.Type,
		Code:       bridgeErr.Code,
		Message:    bridgeErr.Message,
		Param:      bridgeErr.Param,
	}
}

func recordResponsesChatBridgeDecisions(rc *model.RequestContext, plan model.AttemptPlan, decisions []diagnostics.Decision) {
	if rc == nil || len(decisions) == 0 {
		return
	}
	for _, decision := range decisions {
		action := fieldDispositionActionForBridgeDecision(decision.Action)
		if action == "" {
			continue
		}
		param := strings.TrimPrefix(decision.Path, "$.")
		rc.RecordFieldDisposition(model.FieldDisposition{
			Direction:    model.FieldDirectionRequest,
			FieldPath:    decision.Path,
			Action:       action,
			Reason:       decision.Reason,
			SourceStage:  "client_request",
			TargetStage:  "upstream_request",
			ProtocolFrom: rc.InboundProtocol,
			ProtocolTo:   outboundProtocol(plan),
			BindingName:  bindingName(plan),
			ProviderID:   plan.ProviderID,
			Param:        param,
			RawBodyKind:  "client_request",
		})
	}
}

func fieldDispositionActionForBridgeDecision(action string) string {
	switch action {
	case diagnostics.ActionDrop:
		return model.FieldActionDropped
	case diagnostics.ActionStrip:
		return model.FieldActionStripped
	case diagnostics.ActionReject:
		return model.FieldActionRejected
	case diagnostics.ActionSerialize:
		return model.FieldActionTranslated
	case diagnostics.ActionClamp:
		return model.FieldActionNormalized
	default:
		return ""
	}
}

func canGeminiRawPassthrough(rc *model.RequestContext, upstreamProtocol string) bool {
	return rc != nil &&
		rc.InboundProtocol == bindingspec.InboundGemini &&
		upstreamProtocol == bindingspec.OutboundGemini &&
		len(rc.RawBody) > 0 &&
		!rc.RequiresUpstreamBodyRewrite
}

func protocolFromRequest(rc *model.RequestContext) string {
	if rc == nil {
		return ""
	}
	return rc.InboundProtocol
}

func requiresGeminiNativePartsPassthrough(rc *model.RequestContext) bool {
	return rc != nil && rc.GeminiNativeParts.RequiresPassthrough
}

func recordGeminiNativePartsRequirePassthroughDisposition(rc *model.RequestContext, plan model.AttemptPlan) {
	if rc == nil {
		return
	}
	param := strings.Join(rc.GeminiNativeParts.Types, ",")
	rc.RecordFieldDisposition(model.FieldDisposition{
		Direction:     model.FieldDirectionRequest,
		FieldPath:     "$.contents[].parts[]",
		Action:        model.FieldActionRejected,
		Reason:        codeGeminiNativePartsRequirePassthrough,
		SourceStage:   "client_request",
		TargetStage:   "upstream_request",
		ProtocolFrom:  rc.InboundProtocol,
		ProtocolTo:    outboundProtocol(plan),
		BindingName:   bindingName(plan),
		ProviderID:    plan.ProviderID,
		Param:         param,
		RawBodyKind:   "client_request",
		ClientValue:   param,
		UpstreamValue: "",
	})
}

func geminiNativePartsRequirePassthroughError(rc *model.RequestContext) *model.APIError {
	partTypes := strings.Join(rc.GeminiNativeParts.Types, ", ")
	if partTypes == "" {
		partTypes = "native"
	}
	return &model.APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       codeGeminiNativePartsRequirePassthrough,
		Param:      "$.contents[].parts[]",
		Message:    fmt.Sprintf("%s: Gemini %s parts require same-protocol raw passthrough; selected path requires request body re-encoding", codeGeminiNativePartsRequirePassthrough, partTypes),
	}
}

// featureInventoryConvertRejectError is the G6 raw-first convert-fallback
// guard predicate: non-nil when rc carries decoder-registered
// FeatureInventory marks that the StandardRequest fallback would silently
// drop. Kind-aware so the client-visible error stays byte-identical to the
// legacy decode-time reject for the kinds that had one.
func featureInventoryConvertRejectError(rc *model.RequestContext) *model.APIError {
	if rc == nil || rc.FeatureInventory.Empty() {
		return nil
	}
	if mark, ok := rc.FeatureInventory.First(model.FeatureKindResponsesItem); ok {
		return model.UnsupportedResponsesItemTypeErrorFromMark(mark)
	}
	// Future kinds land here before anyone teaches this switch about them:
	// stay fail-closed with a self-describing generic error rather than
	// letting the convert path lose the feature silently.
	mark := rc.FeatureInventory.Marks[0]
	const code = "unmapped_feature_requires_passthrough"
	return &model.APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       code,
		Param:      mark.Path,
		Message:    fmt.Sprintf("%s: request feature %s=%q requires same-protocol raw passthrough; selected path requires request body re-encoding", code, mark.Kind, mark.Value),
	}
}

func recordFeatureInventoryConvertRejectDisposition(rc *model.RequestContext, plan model.AttemptPlan, rejectErr *model.APIError) {
	if rc == nil || rejectErr == nil {
		return
	}
	mark, ok := rc.FeatureInventory.First(model.FeatureKindResponsesItem)
	if !ok && !rc.FeatureInventory.Empty() {
		mark = rc.FeatureInventory.Marks[0]
	}
	rc.RecordFieldDisposition(model.FieldDisposition{
		Direction:     model.FieldDirectionRequest,
		FieldPath:     mark.Path,
		Action:        model.FieldActionRejected,
		Reason:        rejectErr.Code,
		SourceStage:   "client_request",
		TargetStage:   "upstream_request",
		ProtocolFrom:  rc.InboundProtocol,
		ProtocolTo:    outboundProtocol(plan),
		BindingName:   bindingName(plan),
		ProviderID:    plan.ProviderID,
		Param:         rejectErr.Param,
		RawBodyKind:   "client_request",
		ClientValue:   mark.Value,
		UpstreamValue: "",
	})
}

// recordConvertStripDispositions records FieldDisposition evidence for request
// fields the chosen translator will not preserve on the convert path. Keep this
// table aligned with convert.StandardToX behavior; it is evidence-only and must
// not change request routing or body construction.
func recordConvertStripDispositions(rc *model.RequestContext, plan model.AttemptPlan) {
	if rc == nil || rc.Std == nil || plan.OutboundSpec == nil {
		return
	}
	proto := outboundProtocol(plan)
	translator := effectiveRequestTranslator(plan)
	recordPath := func(fieldPath, action, reason, param, upstreamValue string) {
		rc.RecordFieldDisposition(model.FieldDisposition{
			Direction:     model.FieldDirectionRequest,
			FieldPath:     fieldPath,
			Action:        action,
			Reason:        reason,
			SourceStage:   "client_request",
			TargetStage:   "upstream_request",
			ProtocolFrom:  rc.InboundProtocol,
			ProtocolTo:    proto,
			BindingName:   bindingName(plan),
			ProviderID:    plan.ProviderID,
			Param:         param,
			UpstreamValue: upstreamValue,
			RawBodyKind:   "client_request",
		})
	}
	record := func(field, action, reason, param, upstreamValue string) {
		recordPath("$."+field, action, reason, param, upstreamValue)
	}
	recordDrop := func(field, reason string) {
		record(field, model.FieldActionDropped, reason, field, "")
	}
	recordStrip := func(field, reason string) {
		record(field, model.FieldActionStripped, reason, field, "")
	}
	recordStripPath := func(fieldPath, reason string) {
		recordPath(fieldPath, model.FieldActionStripped, reason, strings.TrimPrefix(fieldPath, "$."), "")
	}
	recordTranslate := func(field, reason, upstreamField string) {
		record(field, model.FieldActionTranslated, reason, field, upstreamField)
	}

	if plan.OutboundSpec.Bridge == bindingspec.BridgeAnthropicToOpenAIChat {
		for _, fieldPath := range bridges.AnthropicToOpenAIChatCacheControlFieldPaths(rc.RawBody, rc.Std) {
			recordStripPath(fieldPath, "cache_control_hint_not_forwarded")
		}
	}

	switch translator {
	case bindingspec.TranslatorStandardToOpenAI:
		recordOpenAIConvertDispositions(rc, plan, recordDrop, recordStrip, recordTranslate)
	case bindingspec.TranslatorStandardToAnthropic:
		recordAnthropicConvertDispositions(rc, recordDrop, recordTranslate)
	case bindingspec.TranslatorStandardToGemini:
		recordGeminiConvertDispositions(rc, recordDrop, recordTranslate)
	}
	for _, field := range model.UnmodeledRequestFields(rc.RawBody) {
		recordDrop(field, "unmodeled_request_field")
	}
}

func recordOpenAIConvertDispositions(rc *model.RequestContext, plan model.AttemptPlan, recordDrop, recordStrip func(field, reason string), recordTranslate func(field, reason, upstreamField string)) {
	if len(rc.Std.Metadata) > 0 {
		recordDrop("metadata", "forwarding_policy")
	}
	if len(rc.Std.Tags) > 0 {
		recordDrop("tags", "forwarding_policy")
	}
	if droppedTools := droppedBuiltinToolTypes(rc.Std.Tools); len(droppedTools) > 0 {
		rc.Hints.DroppedBuiltinTools = append(rc.Hints.DroppedBuiltinTools[:0], droppedTools...)
		recordDrop("tools", "builtin_tools_dropped")
	}
	if len(rc.Std.Thinking) > 0 && !requestFieldPreserved(plan, "thinking") {
		recordStrip("thinking", "protocol_foreign")
	}
	if rc.Std.ReasoningSplit != nil && !requestFieldPreserved(plan, "reasoning_split") {
		recordStrip("reasoning_split", "provider_extension_not_declared")
	}
	if rc.Std.MaxTokens > 0 {
		recordTranslate("max_tokens", "openai_modern_token_limit_alias", "$.max_completion_tokens")
	}
	if rc.Std.Reasoning != nil && rc.Std.ResolveReasoning() != nil {
		recordTranslate("reasoning", "reasoning_mapped", "$.reasoning_effort")
	}
	if rc.Std.ThinkingBudget != nil && rc.Std.ResolveReasoning() != nil {
		recordTranslate("thinking_budget", "openai_reasoning_effort", "$.reasoning_effort")
	} else if rc.Std.ThinkingBudget != nil {
		recordStrip("thinking_budget", "protocol_foreign")
	}
	if len(rc.Std.ToolChoice) > 0 {
		recordTranslate("tool_choice", "openai_tool_choice_normalization", "$.tool_choice")
	}
	if len(rc.Std.ResponseFormat) > 0 {
		recordTranslate("response_format", "openai_response_format_normalization", "$.response_format")
	}
	if rc.Std.TopK != nil {
		recordStrip("top_k", "protocol_foreign")
	}
	if len(rc.Std.SafetySettings) > 0 {
		recordStrip("safety_settings", "protocol_foreign")
	}
	if rc.Std.PreviousResponseID != "" {
		recordDrop("previous_response_id", "responses_state_not_supported_on_chat")
	}
	if rc.Std.Store != nil {
		recordDrop("store", "store_dropped")
	}
	if rc.Std.Truncation != "" && rc.Std.Truncation != "disabled" {
		recordDrop("truncation", "responses_state_not_supported_on_chat")
	}
}

func recordAnthropicConvertDispositions(rc *model.RequestContext, recordDrop func(field, reason string), recordTranslate func(field, reason, upstreamField string)) {
	if strings.TrimSpace(rc.Std.User) != "" {
		recordTranslate("user", "anthropic_metadata_user_id", "$.metadata.user_id")
	}
	if len(rc.Std.Metadata) > 0 {
		if strings.TrimSpace(rc.Std.User) == "" && strings.TrimSpace(rc.Std.Metadata["user_id"]) != "" {
			recordTranslate("metadata.user_id", "anthropic_metadata_user_id", "$.metadata.user_id")
		}
	}
	if anthropicMetadataHasDroppedKeys(rc.Std) {
		recordDrop("metadata", "forwarding_policy")
	}
	if len(rc.Std.Tags) > 0 {
		recordDrop("tags", "forwarding_policy")
	}
	if droppedTools := droppedBuiltinToolTypes(rc.Std.Tools); len(droppedTools) > 0 {
		rc.Hints.DroppedBuiltinTools = append(rc.Hints.DroppedBuiltinTools[:0], droppedTools...)
		recordDrop("tools", "builtin_tools_dropped")
	}
	if rc.Std.ReasoningSplit != nil {
		recordDrop("reasoning_split", "protocol_foreign")
	}
	if rc.Std.Reasoning != nil {
		recordTranslate("reasoning", "anthropic_thinking_synthesis", "$.thinking")
	}
	if rc.Std.ReasoningEffort != nil && *rc.Std.ReasoningEffort != "" {
		recordTranslate("reasoning_effort", "anthropic_thinking_synthesis", "$.thinking")
	}
	if rc.Std.ThinkingBudget != nil {
		recordTranslate("thinking_budget", "anthropic_thinking_synthesis", "$.thinking")
	}
	if len(rc.Std.ToolChoice) > 0 {
		recordTranslate("tool_choice", "anthropic_tool_choice_mapping", "$.tool_choice")
	}
	if rc.Std.ParallelToolCalls != nil {
		recordTranslate("parallel_tool_calls", "anthropic_parallel_tool_control_mapping", "$.tool_choice.disable_parallel_tool_use")
	}
	if len(rc.Std.ResponseFormat) > 0 {
		recordTranslate("response_format", "anthropic_output_config_mapping", "$.output_config")
	}
	if len(rc.Std.SafetySettings) > 0 {
		recordDrop("safety_settings", "protocol_foreign")
	}
	if rc.Std.PreviousResponseID != "" {
		recordDrop("previous_response_id", "responses_state_not_supported_on_messages")
	}
	if rc.Std.Store != nil {
		recordDrop("store", "responses_state_not_supported_on_messages")
	}
	if rc.Std.Truncation != "" {
		recordDrop("truncation", "responses_state_not_supported_on_messages")
	}
}

func anthropicMetadataHasDroppedKeys(std *model.StandardRequest) bool {
	if std == nil || len(std.Metadata) == 0 {
		return false
	}
	// Anthropic Messages only accepts the user_id metadata shape. If user is
	// already set, even metadata.user_id is ignored in favor of the canonical
	// user field and therefore needs drop evidence.
	if strings.TrimSpace(std.User) != "" {
		return true
	}
	for key := range std.Metadata {
		if key != "user_id" {
			return true
		}
	}
	return strings.TrimSpace(std.Metadata["user_id"]) == ""
}

func recordGeminiConvertDispositions(rc *model.RequestContext, recordDrop func(field, reason string), recordTranslate func(field, reason, upstreamField string)) {
	if len(rc.Std.Metadata) > 0 {
		recordDrop("metadata", "forwarding_policy")
	}
	if len(rc.Std.Tags) > 0 {
		recordDrop("tags", "forwarding_policy")
	}
	if droppedTools := droppedBuiltinToolTypes(rc.Std.Tools); len(droppedTools) > 0 {
		rc.Hints.DroppedBuiltinTools = append(rc.Hints.DroppedBuiltinTools[:0], droppedTools...)
		recordDrop("tools", "builtin_tools_dropped")
	}
	if len(rc.Std.Thinking) > 0 {
		recordDrop("thinking", "protocol_foreign")
	}
	if rc.Std.ReasoningSplit != nil {
		recordDrop("reasoning_split", "protocol_foreign")
	}
	if rc.Std.MaxTokens > 0 {
		recordTranslate("max_tokens", "gemini_generation_config_mapping", "$.generationConfig.maxOutputTokens")
	}
	if len(rc.Std.Stop) > 0 {
		recordTranslate("stop", "gemini_generation_config_mapping", "$.generationConfig.stopSequences")
	}
	if rc.Std.Reasoning != nil {
		recordTranslate("reasoning", "gemini_thinking_budget_mapping", "$.generationConfig.thinkingConfig.thinkingBudget")
	}
	if rc.Std.ReasoningEffort != nil && *rc.Std.ReasoningEffort != "" {
		recordTranslate("reasoning_effort", "gemini_thinking_budget_mapping", "$.generationConfig.thinkingConfig.thinkingBudget")
	}
	if rc.Std.ThinkingBudget != nil {
		recordTranslate("thinking_budget", "gemini_thinking_budget_mapping", "$.generationConfig.thinkingConfig.thinkingBudget")
	}
	if len(rc.Std.ToolChoice) > 0 {
		recordTranslate("tool_choice", "gemini_tool_config_mapping", "$.toolConfig")
	}
	if len(rc.Std.ResponseFormat) > 0 {
		recordTranslate("response_format", "gemini_response_schema_mapping", "$.generationConfig.responseSchema")
	}
	if rc.Std.PreviousResponseID != "" {
		recordDrop("previous_response_id", "responses_state_not_supported_on_generate_content")
	}
	if rc.Std.Store != nil {
		recordDrop("store", "responses_state_not_supported_on_generate_content")
	}
	if rc.Std.Truncation != "" {
		recordDrop("truncation", "responses_state_not_supported_on_generate_content")
	}
}

func requestFieldPreserved(plan model.AttemptPlan, field string) bool {
	if plan.OutboundSpec == nil {
		return false
	}
	switch plan.OutboundSpec.RequestFieldDisposition[field] {
	case capabilityprofile.FieldActionPreserve, capabilityprofile.FieldActionPassthroughRaw:
		return true
	default:
		return false
	}
}

func droppedBuiltinToolTypes(tools []model.StandardTool) []string {
	if len(tools) == 0 {
		return nil
	}
	out := make([]string, 0, len(tools))
	seen := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		if tool.IsFunction() {
			continue
		}
		toolType := tool.Type
		if toolType == "" {
			toolType = "(empty_type)"
		}
		if _, ok := seen[toolType]; ok {
			continue
		}
		seen[toolType] = struct{}{}
		out = append(out, toolType)
	}
	return out
}

func effectiveRequestTranslator(plan model.AttemptPlan) string {
	if plan.OutboundSpec == nil {
		return ""
	}
	switch plan.OutboundSpec.TranslatorKey {
	case bindingspec.TranslatorStandardToOpenAI, bindingspec.TranslatorStandardToAnthropic, bindingspec.TranslatorStandardToGemini:
		return plan.OutboundSpec.TranslatorKey
	case bindingspec.TranslatorResponsesToChat:
		// Responses-to-chat lowers into the selected outbound protocol's
		// normal chat translator.
	default:
		// Empty/passthrough uses the adapter's native StandardRequest converter.
	}
	switch plan.OutboundSpec.OutboundProtocol {
	case bindingspec.OutboundOpenAI, bindingspec.OutboundGLM, bindingspec.OutboundGLMCoding,
		bindingspec.OutboundDoubaoArk, bindingspec.OutboundAzureOpenAI:
		return bindingspec.TranslatorStandardToOpenAI
	case bindingspec.OutboundAnthropic:
		return bindingspec.TranslatorStandardToAnthropic
	case bindingspec.OutboundGemini:
		return bindingspec.TranslatorStandardToGemini
	default:
		return ""
	}
}

func recordRequestParamPolicyDispositions(rc *model.RequestContext, plan model.AttemptPlan) {
	if rc == nil || rc.Std == nil || plan.OutboundSpec == nil || len(plan.OutboundSpec.RequestParamPolicy) == 0 {
		return
	}
	for _, decision := range convert.EvaluateOpenAIRequestParamPolicy(rc.Std, plan.OutboundSpec.RequestParamPolicy) {
		if decision.Action == capabilityprofile.ParamPolicyActionPreserve {
			continue
		}
		dispositionAction, dispositionReason, willRewrite, shouldRecord := requestParamPolicyDisposition(decision.Action, plan.OutboundSpec.CompatibilityMode)
		if !shouldRecord {
			continue
		}
		if willRewrite {
			rc.RequiresUpstreamBodyRewrite = true
		}
		rc.RecordFieldDisposition(model.FieldDisposition{
			Direction:     model.FieldDirectionRequest,
			FieldPath:     decision.FieldPath,
			Action:        dispositionAction,
			Reason:        dispositionReason,
			SourceStage:   "client_request",
			TargetStage:   "upstream_request",
			ProtocolFrom:  rc.InboundProtocol,
			ProtocolTo:    outboundProtocol(plan),
			BindingName:   bindingName(plan),
			ProviderID:    plan.ProviderID,
			Param:         decision.Param,
			PolicySource:  "request_param_policy." + decision.Param,
			PolicyRef:     "request_param_policy." + decision.Param,
			ClientValue:   decision.ClientValue,
			UpstreamValue: upstreamValueForParamPolicy(decision, dispositionAction),
			RawBodyKind:   "client_request",
		})
	}
}

func enforceRequestParamPolicyRejects(rc *model.RequestContext, plan model.AttemptPlan) error {
	if rc == nil || rc.Std == nil || plan.OutboundSpec == nil || len(plan.OutboundSpec.RequestParamPolicy) == 0 {
		return nil
	}
	for _, decision := range convert.EvaluateOpenAIRequestParamPolicy(rc.Std, plan.OutboundSpec.RequestParamPolicy) {
		switch decision.Action {
		case capabilityprofile.ParamPolicyActionReject:
			return requestParamPolicyUnsupportedParamError(decision.Param)
		case capabilityprofile.ParamPolicyActionOmitWithWarning, capabilityprofile.ParamPolicyActionNormalizeWithWarning:
			if !capabilityprofile.CompatibilityOpenAIClientDefaultsEnabled(plan.OutboundSpec.CompatibilityMode) {
				return requestParamPolicyUnsupportedParamError(decision.Param)
			}
		}
	}
	return nil
}

func requestParamPolicyUnsupportedParamError(param string) error {
	return &model.APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       model.ErrUnsupportedParam.Code,
		Message:    model.ErrUnsupportedParam.Message,
		Param:      param,
	}
}

func requestParamPolicyDisposition(action string, mode *capabilityprofile.CompatibilityMode) (dispositionAction, reason string, willRewrite, shouldRecord bool) {
	switch action {
	case capabilityprofile.ParamPolicyActionOmitWithWarning, capabilityprofile.ParamPolicyActionNormalizeWithWarning:
		if !capabilityprofile.CompatibilityOpenAIClientDefaultsEnabled(mode) {
			return model.FieldActionRejected, "request_param_policy_compatibility_disabled", false, true
		}
		return fieldDispositionActionForParamPolicy(action), "request_param_policy", true, true
	case capabilityprofile.ParamPolicyActionOmit, capabilityprofile.ParamPolicyActionNormalize:
		return fieldDispositionActionForParamPolicy(action), "request_param_policy", true, true
	case capabilityprofile.ParamPolicyActionReject:
		return model.FieldActionRejected, "request_param_policy", false, true
	default:
		return "", "", false, false
	}
}

func upstreamValueForParamPolicy(decision convert.RequestParamPolicyDecision, dispositionAction string) string {
	if dispositionAction == model.FieldActionRejected {
		return decision.ClientValue
	}
	switch decision.Action {
	case capabilityprofile.ParamPolicyActionNormalize, capabilityprofile.ParamPolicyActionNormalizeWithWarning:
		return decision.Policy.FixedValue
	case capabilityprofile.ParamPolicyActionOmit, capabilityprofile.ParamPolicyActionOmitWithWarning:
		return ""
	default:
		return decision.ClientValue
	}
}

func fieldDispositionActionForParamPolicy(action string) string {
	switch action {
	case capabilityprofile.ParamPolicyActionOmit, capabilityprofile.ParamPolicyActionOmitWithWarning:
		return model.FieldActionOmitted
	case capabilityprofile.ParamPolicyActionNormalize, capabilityprofile.ParamPolicyActionNormalizeWithWarning:
		return model.FieldActionNormalized
	case capabilityprofile.ParamPolicyActionReject:
		return model.FieldActionRejected
	default:
		return action
	}
}

func bindingName(plan model.AttemptPlan) string {
	if plan.OutboundSpec == nil {
		return ""
	}
	return plan.OutboundSpec.BindingName
}

func outboundProtocol(plan model.AttemptPlan) string {
	if plan.OutboundSpec == nil {
		return ""
	}
	return plan.OutboundSpec.OutboundProtocol
}

// upstreamProtocolFromPlan returns the upstream wire protocol stamped by the
// planner. Transport must not infer protocol from provider_id or legacy
// api_type fields; missing OutboundSpec is a fail-closed signal for callers.
func upstreamProtocolFromPlan(plan model.AttemptPlan) string {
	if plan.OutboundSpec != nil {
		return plan.OutboundSpec.OutboundProtocol
	}
	return ""
}

// Client returns a generic non-streaming HTTP client built from the current
// transport options. Request-path forwarding uses per-host buckets instead.
func (t *HTTPTransport) Client() *http.Client {
	return t.runtime().defaultClient.doClient
}

func (t *HTTPTransport) UpdateTimeouts(timeoutMs, streamTimeoutMs, firstTokenTimeoutMs int) {
	t.mu.Lock()
	current := t.runtime()
	oldDefault := current.defaultClient
	oldBuckets := make([]*transportClientSet, 0, len(t.buckets))
	for _, clients := range t.buckets {
		oldBuckets = append(oldBuckets, clients)
	}

	nextOpts := current.opts
	if timeoutMs > 0 {
		nextOpts.TimeoutMs = timeoutMs
	}
	if streamTimeoutMs > 0 {
		nextOpts.StreamTimeoutMs = streamTimeoutMs
	}
	if firstTokenTimeoutMs > 0 {
		nextOpts.FirstTokenTimeoutMs = firstTokenTimeoutMs
	}
	nextOpts = normalizeTransportOptions(nextOpts)
	resizeStreamUsageDrainSem(nextOpts.StreamUsageDrainMaxConcurrent)
	t.rt.Store(&transportRuntime{
		defaultClient: newTransportClientSet(nextOpts, t.dnsCache),
		opts:          nextOpts,
		fastPath:      DefaultFastPathPolicy(),
	})

	rebuilt := make(map[string]*transportClientSet, len(t.buckets))
	for key := range t.buckets {
		rebuilt[key] = newTransportClientSet(nextOpts, t.dnsCache)
	}
	t.buckets = rebuilt
	t.mu.Unlock()

	if oldDefault != nil {
		oldDefault.closeIdle()
	}
	for _, clients := range oldBuckets {
		clients.closeIdle()
	}
}

// UpdateStreamUsageControls hot-applies idle + short-tail drain knobs without
// rebuilding HTTP client pools (they do not affect dial/pool settings).
// idleMs/drainMs follow normalize semantics: 0 keeps current until normalize
// reapplies defaults only when the stored value is 0 — callers should pass
// already-resolved platform values (positive, or negative to disable).
func (t *HTTPTransport) UpdateStreamUsageControls(idleMs, drainMs, drainMaxConcurrent int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	current := t.runtime()
	nextOpts := current.opts
	nextOpts.StreamIdleTimeoutMs = idleMs
	nextOpts.StreamUsageDrainMs = drainMs
	nextOpts.StreamUsageDrainMaxConcurrent = drainMaxConcurrent
	nextOpts = normalizeTransportOptions(nextOpts)
	resizeStreamUsageDrainSem(nextOpts.StreamUsageDrainMaxConcurrent)
	t.rt.Store(&transportRuntime{
		defaultClient: current.defaultClient,
		opts:          nextOpts,
		fastPath:      current.fastPath,
	})
}

func (t *HTTPTransport) Do(ctx context.Context, plan model.AttemptPlan, rc *model.RequestContext) *model.UpstreamResult {
	start := time.Now()
	opts := t.currentOptions()
	requestCtx := ctx

	// 2026-05-25 layer-separation safety net: planner's IsEnabled() filter
	// already removes admin-disabled / decrypt_failed keys at routing time,
	// but a thin race window exists between planner snapshot and dispatch
	// where Plaintext could have just been cleared (KMS reload). Sending
	// empty Authorization to upstream returns 401, ErrClassAuthInvalidKey
	// classifies it, CB Quarantine — all caused by gateway-side missing
	// crypto, NOT upstream issue. Reject at the production transport
	// boundary so CB / cooling / auth_health state stays clean.
	//
	// NoRetry: true makes dispatch's classifier treat this as a terminal
	// gateway error, not a retryable upstream failure → no CB state
	// pollution. Test transports (classifiedTransport / fakeTransport)
	// don't go through this code so unit tests with empty APIKey still
	// exercise their state-machine fixtures.
	if plan.APIKey == "" {
		slog.Warn("upstream transport: refusing to dispatch with empty plaintext",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"provider", plan.ProviderID,
			"upstream_key_id", plan.KeyID,
			"upstream_model", plan.UpstreamModel,
			"base_url", plan.EffectiveBaseURL(),
			"diagnostic_hint", "KMS decrypt race or status flipped between planner snapshot and dispatch",
		)
		return &model.UpstreamResult{
			Success:    false,
			StatusCode: 0,
			Error:      fmt.Errorf("gateway: upstream key plaintext unavailable for %s/%s (KMS decrypt race?)", plan.ProviderID, plan.KeyID),
			NoRetry:    true,
			Latency:    time.Since(start),
		}
	}

	var cancel context.CancelFunc
	if rc.Deadline.IsZero() {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(opts.TimeoutMs)*time.Millisecond)
	} else {
		// rc.Deadline is the single request-level timeout authority. WithDeadline
		// also preserves an earlier parent cancellation/deadline automatically.
		ctx, cancel = context.WithDeadline(ctx, rc.Deadline)
	}
	defer cancel()

	var req *http.Request
	var err error
	// Resolve adapter via the same provider profile + AdapterOverride path
	// the chat-completion request adapter uses. Switching on plan.ProviderID
	// directly mis-routes UUID / alias providers (e.g. provider_id="zhipu-prod"
	// or a UUID) to the default OpenAI adapter, which silently breaks
	// Azure / Gemini / Zhipu embeddings in production deployments. The
	// returned bundle key is one of providerprofile.Bundle* constants and
	// can be matched without re-encoding the provider naming convention.
	// The planner-stamped OutboundSpec selects the embed adapter, so
	// multi-binding providers (Zhipu glm-coding vs glm vs anthropic-compat)
	// do not collapse to a provider_id/default bundle.
	embAdapterBundle := t.adapters.ResolveAdapterKeyForPlan(plan)
	if len(rc.CountTokensBody) > 0 {
		// Anthropic /v1/messages/count_tokens: same body shape as
		// /v1/messages, only URL + response differ. Forward verbatim.
		// Only Anthropic ships this endpoint today; control-server
		// should only route Anthropic-family models here. Other
		// upstreams would return 404.
		req, err = buildAnthropicCountTokensRequest(plan, rc.CountTokensBody)
	} else if rc.RerankRequest != nil {
		adapter := t.adapters.ResolveRerankAdapterForPlan(plan)
		if adapter == nil {
			rc.MarkFailure("upstream", "internal_error", "no_adapter", errNoAdapter.Error(), http.StatusServiceUnavailable)
			return &model.UpstreamResult{
				StatusCode: http.StatusServiceUnavailable,
				NoRetry:    true,
				Error:      errNoAdapter,
				Latency:    time.Since(start),
				Normalized: &model.NormalizedError{
					Class:   model.ErrClassTerminalClient,
					Scope:   model.ScopeNone,
					Message: errNoAdapter.Error(),
				},
			}
		}
		req, err = adapter.BuildRerankRequest(plan, rc.RerankRequest)
	} else if len(rc.EmbeddingBody) > 0 {
		// Match against the canonical bundle key (production wiring goes
		// through NewDefaultAdapterRegistry which loads provider profiles)
		// and the raw provider id (test setups register adapters directly
		// without profiles, so ResolveAdapterKey falls back to the provider
		// id). "zhipu" alongside BundleGLM is the only mismatch today —
		// BundleGemini / BundleAzure equal their provider id verbatim.
		// PR-9 platforming: all embed adapters now live under
		// internal/upstream/protocol/embed/. The legacy upstream embed
		// types are kept for their tests only — no production callsite.
		switch embAdapterBundle {
		case providerprofile.BundleGemini:
			req, err = embed.NewGemini().BuildEmbeddingRequest(plan, rc.EmbeddingBody)
		case providerprofile.BundleAzure:
			req, err = embed.NewAzure().BuildEmbeddingRequest(plan, rc.EmbeddingBody)
		case providerprofile.BundleGLM, "zhipu":
			// P1-4 bug-fix: dual auth (JWT for id.secret keys, Bearer
			// otherwise). Legacy zhipu embed only accepted id.secret.
			req, err = embed.NewZhipu().BuildEmbeddingRequest(plan, rc.EmbeddingBody)
		case providerprofile.BundleDoubao:
			// P0-2 fix: /api/v3/embeddings (not /v1/embeddings) — would
			// 404 on the OpenAI default branch below.
			req, err = embed.NewDoubaoArk().BuildEmbeddingRequest(plan, rc.EmbeddingBody)
		default:
			// BundleOpenAI / BundleAnthropic share OpenAI embedding wire
			// format. Anthropic doesn't ship an embedding API; falling
			// through here yields ErrEndpointUnsupported at upstream.
			req, err = embed.NewOpenAI().BuildEmbeddingRequest(plan, rc.EmbeddingBody)
		}
	} else {
		// PR-22AN.6: same binding-aware lookup as the embed path above.
		adapter := t.adapters.ResolveRequestAdapterForPlan(plan)
		if adapter == nil {
			rc.MarkFailure("upstream", "internal_error", "no_adapter", errNoAdapter.Error(), http.StatusServiceUnavailable)
			return &model.UpstreamResult{
				StatusCode: http.StatusServiceUnavailable,
				NoRetry:    true,
				Error:      errNoAdapter,
				Latency:    time.Since(start),
				// 2026-05-25: missing adapter is GATEWAY config bug, not
				// upstream availability. Don't trip CB.
				Normalized: &model.NormalizedError{
					Class:   model.ErrClassTerminalClient,
					Scope:   model.ScopeNone,
					Message: errNoAdapter.Error(),
				},
			}
		}
		req, err = t.buildUpstreamRequest(adapter, plan, rc)
	}
	if err != nil {
		var apiErr *model.APIError
		if errors.As(err, &apiErr) {
			rc.MarkFailure("upstream", apiErr.Type, apiErr.Code, apiErr.Message, apiErr.HTTPStatus)
			return &model.UpstreamResult{
				StatusCode: apiErr.HTTPStatus,
				NoRetry:    true,
				Error:      apiErr,
				Latency:    time.Since(start),
				// 2026-05-25: build_request failures are GATEWAY-side
				// (adapter bug, nil StandardRequest, etc.) — NOT upstream
				// availability. Stamp Normalized.Class=TerminalClient so
				// CB classifier doesn't mistake the 503 for a transient
				// upstream failure. Without this, model_prober's hardcoded
				// "status >= 500 → TransientServer" branch trips CB based
				// on the gateway's own bugs (incident 2026-05-25: nil
				// StandardRequest from probe → 503 → CB Open).
				Normalized: &model.NormalizedError{
					Class:   model.ErrClassTerminalClient,
					Scope:   model.ScopeNone,
					Message: apiErr.Message,
				},
			}
		}
		rc.MarkFailure("upstream", "internal_error", "build_request_failed", err.Error(), http.StatusServiceUnavailable)
		return &model.UpstreamResult{
			StatusCode: http.StatusServiceUnavailable,
			NoRetry:    true,
			Error:      err,
			Latency:    time.Since(start),
			// Same reasoning as above — gateway-internal build failure
			// must not contaminate upstream CB.
			Normalized: &model.NormalizedError{
				Class:   model.ErrClassTerminalClient,
				Scope:   model.ScopeNone,
				Message: err.Error(),
			},
		}
	}
	req = prepareOutboundAttempt(req.WithContext(ctx), plan, rc)
	if opts.RawBodyCaptureEnabled {
		emitUpstreamRequestRawBody(opts.Emitter, rc, req)
	}

	clients := t.clientSetForPlan(plan)
	resp, err := clients.doClient.Do(req)
	if err != nil {
		if errors.Is(requestCtx.Err(), context.Canceled) && errors.Is(err, context.Canceled) {
			rc.MarkFailure("client", "client_error", model.CodeClientCancelled, err.Error(), model.StatusClientClosedRequest)
			return &model.UpstreamResult{
				StatusCode: model.StatusClientClosedRequest,
				Error:      err,
				NoRetry:    true,
				Latency:    time.Since(start),
			}
		}
		statusCode := 503
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			statusCode = 504
		} else if ctx.Err() == context.DeadlineExceeded {
			statusCode = 504
		}
		// #48 2026-05-26: cross-provider retry is idempotency-unsafe once
		// the request body has been flushed to the upstream — the upstream
		// may already be generating + consuming quota even though we
		// didn't see a response. Default-deny: only well-known
		// connection-phase errors (DNS / dial / TLS handshake / refused)
		// allow fall-through. Everything else marks NoRetry so the
		// executor stops at this provider rather than re-executing on
		// the next one.
		noRetry := !IsConnectionPhaseError(err)
		// 2026-05-25: connect-layer failure has no response body (we never
		// got that far) — only err.Error() carries the DNS / TCP / TLS /
		// timeout cause. MarkFailure stamps fail_code but intentionally
		// strips the message (see request_context.go), so without this
		// inline slog "upstream_connect_failed" is opaque.
		slog.Warn("upstream connect failed",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"path", rc.APIPath,
			"protocol", rc.InboundProtocol,
			"requested_model", rc.RequestedModel,
			"provider", plan.ProviderID,
			"upstream_key_id", plan.KeyID,
			"upstream_url", plan.EffectiveBaseURL(),
			"status", statusCode,
			"error", err.Error(),
			"timeout", errors.Is(ctx.Err(), context.DeadlineExceeded),
			"no_retry", noRetry,
			"elapsed_ms", time.Since(start).Milliseconds(),
		)
		rc.MarkFailure("upstream", "upstream_error", "upstream_connect_failed", err.Error(), statusCode)
		return &model.UpstreamResult{
			StatusCode: statusCode,
			Error:      err,
			NoRetry:    noRetry,
			Latency:    time.Since(start),
		}
	}
	defer resp.Body.Close()

	captureProviderResponseMeta(resp.Header, rc)
	rc.UpstreamRetryAfterMs = extractRetryAfterMs(resp.Header)

	body, tooLarge := readUpstreamBodyCapped(resp.Body, opts.MaxResponseBytes)
	if opts.RawBodyCaptureEnabled {
		observe.EmitUpstreamResponseRawBody(opts.Emitter, rc, resp.StatusCode, resp.Header, body)
	}
	if tooLarge {
		// BUG-10: upstream body exceeded the configured cap. Drop the
		// connection (defer resp.Body.Close handles it), emit a
		// dedicated 502 so SREs can distinguish "upstream sent garbage"
		// from "upstream is down". Log the response headers + the
		// partial body length so operators have something to triage.
		slog.Warn("upstream response exceeded max bytes",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"provider", plan.ProviderID,
			"upstream_key_id", plan.KeyID,
			"upstream_url", plan.EffectiveBaseURL(),
			"max_bytes", opts.MaxResponseBytes,
			"upstream_status", resp.StatusCode,
			"content_length", resp.ContentLength,
		)
		apiErr := model.ErrUpstreamResponseTooLarge.WithRequestID(rc.RequestID)
		rc.MarkFailure("upstream", apiErr.Type, apiErr.Code, apiErr.Message, apiErr.HTTPStatus)
		return &model.UpstreamResult{
			StatusCode: apiErr.HTTPStatus,
			NoRetry:    true,
			Error:      apiErr,
			Latency:    time.Since(start),
		}
	}
	if resp.StatusCode >= 400 {
		rc.MarkFailure("upstream", "upstream_error", "upstream_http_error", string(body), resp.StatusCode)
		// Provider error bodies can echo prompt text, tool arguments and
		// account identifiers. Central logs receive structural diagnostics
		// only; raw-body capture has its own explicit, disabled-by-default
		// audit pipeline and retention controls.
		slog.Warn("upstream error response",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"path", rc.APIPath,
			"method", rc.RequestMethod,
			"protocol", rc.InboundProtocol,
			"requested_model", rc.RequestedModel,
			"provider", plan.ProviderID,
			"upstream_key_id", plan.KeyID,
			"upstream_url", plan.EffectiveBaseURL(),
			"upstream_api_key_masked", model.MaskAPIKey(plan.APIKey),
			"status", resp.StatusCode,
			// 2026-05-25: upstream response headers are essential for triage
			// — vendor trace ids (x-request-id / anthropic-request-id /
			// x-amz-request-id), retry hints, CF edge ids — but logging the
			// whole header map is too noisy and may carry cookies on
			// misbehaving proxies. Inline-pick the high-signal ones.
			"upstream_request_id", resp.Header.Get("X-Request-Id"),
			"upstream_request_id_anthropic", resp.Header.Get("Anthropic-Request-Id"),
			"upstream_retry_after", resp.Header.Get("Retry-After"),
			"upstream_content_type", resp.Header.Get("Content-Type"),
			"upstream_cf_ray", resp.Header.Get("Cf-Ray"),
			"upstream_amz_request_id", resp.Header.Get("X-Amz-Request-Id"),
			"body_redacted", redactErrorBody(body, opts.UpstreamErrorBodyLogCapBytes),
			"body_size", len(body),
		)
	}

	// Gemini embedding response shape differs from OpenAI's; only the Gemini
	// bundle has a parser that flattens it back to the OpenAI wire format the
	// downstream layers expect. Use the same resolved bundle key as the
	// request build above so UUID / alias providers stay consistent.
	if len(rc.EmbeddingBody) > 0 && (embAdapterBundle == providerprofile.BundleGemini || embAdapterBundle == "gemini") && resp.StatusCode == 200 {
		if converted, convErr := embed.NewGemini().ParseEmbeddingResponse(body, rc.Model); convErr == nil {
			body = converted
		}
	}

	headers := make(map[string]string)
	for k := range resp.Header {
		headers[k] = resp.Header.Get(k)
	}

	result := &model.UpstreamResult{
		Success:                 resp.StatusCode >= 200 && resp.StatusCode < 300,
		StatusCode:              resp.StatusCode,
		Body:                    body,
		Headers:                 headers,
		Latency:                 time.Since(start),
		IsContextLengthExceeded: isContextLengthError(resp.StatusCode, body),
	}
	result.RetryAfterMs = rc.UpstreamRetryAfterMs
	// PR-22S.2: Normalize is called by the dispatch layer after transport
	// returns (upstream → response would be a cycle since response already
	// imports upstream). See dispatch.executor TryPlans for the wiring.
	return result
}

// readUpstreamBodyCapped reads body up to cap bytes. If body == cap exactly,
// returns (body, false). If more bytes are available than cap, returns
// (body[:cap] partial, true) so the caller knows the response was
// over-limit (BUG-10).
//
// cap <= 0 disables the cap entirely (only used for benchmarks). io.ReadAll
// errors are absorbed silently — they're treated as a normal short read in
// the current production path (matches the historical io.ReadAll(_,)
// behaviour) and the caller will surface the upstream's status code anyway.
func readUpstreamBodyCapped(r io.Reader, cap int) (body []byte, tooLarge bool) {
	if cap <= 0 {
		body, _ = io.ReadAll(r)
		return body, false
	}
	// Read cap+1 to detect overflow. If we hit cap+1 bytes the body is too
	// large; otherwise we got the full body within cap.
	lr := &io.LimitedReader{R: r, N: int64(cap) + 1}
	body, _ = io.ReadAll(lr)
	if len(body) > cap {
		return body[:cap], true
	}
	return body, false
}

// redactErrorBody produces a log-safe summary of an upstream error response.
// Provider error JSON commonly echoes back prompt text, tool call args,
// policy-hit reasons and sometimes account / org identifiers; passing the
// raw body to slog would leak all of that into the central log pipeline.
//
// V1 strategy: surface the structured error fields the JSON definitely has
// (error.type, error.code, message length) and drop everything else. Non-JSON
// bodies fall through to a length-only summary so an HTML error page doesn't
// sneak into a log line either. The full body stays available via the
// per-request _gateway audit trail behind a disclosure-policy gate.
//
// Spec: GW-3 (no full upstream-body logging on the synchronous transport).
// defaultUpstreamErrorBodyLogCap is the fallback cap when TransportOptions
// doesn't set UpstreamErrorBodyLogCapBytes. It bounds JSON inspection work;
// bytes beyond the cap are represented by a length-only summary.
const defaultUpstreamErrorBodyLogCap = 64 * 1024

func redactErrorBody(body []byte, limit int) string {
	if len(body) == 0 {
		return "<empty>"
	}
	if limit == 0 {
		limit = defaultUpstreamErrorBodyLogCap
	}
	// Negative limit ⇒ unlimited; mirror capUpstreamBody semantics. The
	// JSON probe below is O(body) so callers should think twice before
	// disabling the cap on a hot path.
	if limit > 0 && len(body) > limit {
		return fmt.Sprintf("<oversize body, %d bytes>", len(body))
	}
	var probe struct {
		Error struct {
			Type    string `json:"type"`
			Code    any    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		// Anthropic flat shape (error.type / error.message vs top-level type).
		Type   string `json:"type"`
		Status string `json:"status,omitempty"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		return fmt.Sprintf("<non-json, %d bytes>", len(body))
	}
	parts := make([]string, 0, 4)
	switch {
	case probe.Error.Type != "":
		parts = append(parts, "error_type="+probe.Error.Type)
	case probe.Type != "":
		parts = append(parts, "error_type="+probe.Type)
	}
	if probe.Error.Code != nil {
		parts = append(parts, fmt.Sprintf("error_code=%v", probe.Error.Code))
	}
	if probe.Status != "" {
		parts = append(parts, "status="+probe.Status)
	}
	if probe.Error.Message != "" {
		parts = append(parts, fmt.Sprintf("message_len=%d", len(probe.Error.Message)))
	}
	parts = append(parts, fmt.Sprintf("body_size=%d", len(body)))
	return "{" + strings.Join(parts, ",") + "}"
}

// isContextLengthError returns true when the upstream response indicates the
// request was rejected because the prompt/context exceeded the model's limit.
// Matches common error patterns from OpenAI, Anthropic, Gemini and compatible providers.
func isContextLengthError(statusCode int, body []byte) bool {
	if statusCode != 400 && statusCode != 422 {
		return false
	}
	lower := strings.ToLower(string(body))
	return strings.Contains(lower, "context_length_exceeded") ||
		strings.Contains(lower, "maximum context length") ||
		strings.Contains(lower, "prompt is too long") ||
		strings.Contains(lower, "too many tokens") ||
		strings.Contains(lower, "context window") ||
		strings.Contains(lower, "input is too long")
}
