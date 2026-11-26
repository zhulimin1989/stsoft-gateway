package upstream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerusage"
	"github.com/tokenplatform/gateway/internal/streaming"
	"github.com/tokenplatform/gateway/internal/streamtrack"
	"github.com/tokenplatform/gateway/internal/tokencount"
)

// Stream sends a streaming request via adapter, pipes SSE chunks to w, returns result.
func (t *HTTPTransport) Stream(ctx context.Context, plan model.AttemptPlan, rc *model.RequestContext, w http.ResponseWriter) *model.UpstreamResult {
	start := time.Now()
	opts := t.currentOptions()
	requestCtx := ctx
	type finalUsageInjector interface {
		InjectFinalUsageIfNeeded() error
	}
	usageInjector, _ := w.(finalUsageInjector)
	// PR-RM-C: separate interface for the response.completed EOF
	// safety-net. Some response.transform paths implement both (the
	// production Responses-compatible writer); generic writers (Anthropic
	// / Gemini formatters, raw passthrough) implement only the usage one.
	type finalCompletedInjector interface {
		InjectFinalCompletedIfNeeded() error
	}
	completedInjector, _ := w.(finalCompletedInjector)
	type sseEventPreparer interface {
		PrepareSSEEvent([]byte) error
	}
	eventPreparer, _ := w.(sseEventPreparer)
	type sseStreamFinalizer interface {
		FinalizeSSEStream() error
		FinalizeSSEStreamOnError(error) error
	}
	streamFinalizer, _ := w.(sseStreamFinalizer)

	// Check Flusher BEFORE writing any headers
	flusher, ok := w.(http.Flusher)
	if !ok {
		rc.MarkFailure("upstream", "internal_error", "no_flusher", errNoFlusher.Error(), 500)
		return &model.UpstreamResult{
			StatusCode: 500,
			Error:      errNoFlusher,
			Latency:    time.Since(start),
		}
	}

	// Use the lesser of configured stream timeout and remaining request deadline
	// as the HARD fuse. Idle timeout is a separate mid-stream silence watchdog
	// that stops client forwarding without immediately cancelling the upstream
	// (so a short-tail usage drain can still run).
	streamTimeout := time.Duration(opts.StreamTimeoutMs) * time.Millisecond
	if remaining := time.Until(rc.Deadline); remaining > 0 && remaining < streamTimeout {
		streamTimeout = remaining
	}
	// Detach from inbound cancel so a client hangup does not RST the upstream
	// body before the short-tail drain can read a usage frame already sent
	// (nprod: "切断时上游刚好已发尾部 usage"). TTFB / idle / hard / admin
	// drain still cancel this child context.
	ctx, cancel := context.WithCancel(context.WithoutCancel(requestCtx))
	defer cancel()
	// Captures upstream TCP conn after Do() so idle/hard can unblock Reads via
	// SetReadDeadline without tearing down the response body (see short-tail
	// drain). Declared early so timer closures can close over it.
	streamConn := &streamConnHolder{}

	// Phase 4.5: register this in-flight stream so it surfaces in
	// gw_inflight_streams and can be emergency-drained by upstream key
	// (POST /admindebug/streams/drain — key leak / upstream ban / mis-route).
	// Unregister on exit decrements the gauge no matter how the stream ends.
	streamtrack.Default().Register(rc.RequestID, plan.ProviderID, plan.KeyID, cancel)
	defer streamtrack.Default().Unregister(rc.RequestID)

	// TTFB watchdog: if upstream stalls before sending first data chunk,
	// cancel the stream context to free the SSE slot and provider concurrency.
	// B-07: ttfbFired is set BEFORE cancel() so downstream error branches
	// (Do() return / body-reader err) can distinguish "first-token timeout"
	// from generic context cancellation and surface 504 instead of 503.
	var firstTokenReceived atomic.Int32 // 0 = not yet; 1 = received
	var ttfbFired atomic.Bool
	var stopForward atomic.Bool
	var idleFired atomic.Bool
	var hardFired atomic.Bool
	var meteringOnlyEntered atomic.Bool
	// Per-provider TTFB override (gateway-local) wins over the global value;
	// falls through to opts.FirstTokenTimeoutMs when unset. See TransportOptions.
	ttfbMs := effectiveFirstTokenTimeoutMs(opts, plan.ProviderID)
	if ttfbMs > 0 {
		ttfbTimeout := time.Duration(ttfbMs) * time.Millisecond
		ttfbTimer := safeAfterFunc(ttfbTimeout, func() {
			if firstTokenReceived.Load() == 0 {
				slog.Warn("SSE first-token timeout, cancelling stream",
					"request_id", rc.RequestID,
					"client_request_id", rc.ClientRequestID,
					"key_id", rc.KeyID,
					"provider_id", plan.ProviderID,
					"ttfb_timeout_ms", ttfbMs,
				)
				ttfbFired.Store(true)
				cancel()
			}
		})
		defer stopTimer(ttfbTimer)
	}

	// Hard total fuse: stop client forward, keep reading upstream briefly for
	// trailing usage (metering-only), then cancel after StreamUsageDrainMs so
	// a silent upstream cannot pin a pod forever.
	hardTimer := safeAfterFunc(streamTimeout, func() {
		hardFired.Store(true)
		stopForward.Store(true)
		slog.Warn("SSE hard stream timeout, stopping forward",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"provider_id", plan.ProviderID,
			"stream_timeout_ms", streamTimeout.Milliseconds(),
			"drain_ms", opts.StreamUsageDrainMs,
			"mode", "metering_only_then_cancel",
		)
		scheduleBoundedUpstreamCancel(cancel, opts.StreamUsageDrainMs, rc, plan.ProviderID, "hard")
	})
	defer stopTimer(hardTimer)

	idleMs := effectiveStreamIdleTimeoutMs(opts, plan.ProviderID)
	var idleTimer *time.Timer
	resetIdle := func() {
		if idleMs <= 0 || firstTokenReceived.Load() == 0 {
			return
		}
		// Do not re-arm after idle/hard/stop already tripped — Reset on a
		// fired AfterFunc can schedule a second callback (Go timer footgun).
		if idleFired.Load() || hardFired.Load() || stopForward.Load() {
			return
		}
		d := time.Duration(idleMs) * time.Millisecond
		if idleTimer == nil {
			idleTimer = safeAfterFunc(d, func() {
				idleFired.Store(true)
				stopForward.Store(true)
				slog.Warn("SSE idle timeout, stopping forward",
					"request_id", rc.RequestID,
					"client_request_id", rc.ClientRequestID,
					"key_id", rc.KeyID,
					"provider_id", plan.ProviderID,
					"idle_timeout_ms", idleMs,
					"drain_ms", opts.StreamUsageDrainMs,
					"mode", "metering_only_then_cancel",
				)
				// Keep the HTTP body alive so trailing usage can still arrive;
				// cancel only after the short-tail budget (K8s hang bound).
				scheduleBoundedUpstreamCancel(cancel, opts.StreamUsageDrainMs, rc, plan.ProviderID, "idle")
			})
			return
		}
		idleTimer.Reset(d)
	}
	defer stopTimer(idleTimer)

	// Client abort must not share the upstream request context. Before the
	// first token, cancel Do() immediately (same 499/504 classification as
	// today). After the first token, stop client forward and keep the body
	// alive for StreamUsageDrainMs so a trailing usage frame already on the
	// wire can still be parsed.
	go func() {
		select {
		case <-requestCtx.Done():
			if firstTokenReceived.Load() == 0 {
				cancel()
				return
			}
			stopForward.Store(true)
			slog.Info("SSE inbound cancelled after first token; keeping upstream for short-tail usage drain",
				"request_id", rc.RequestID,
				"client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID,
				"provider_id", plan.ProviderID,
				"drain_ms", opts.StreamUsageDrainMs,
			)
			scheduleBoundedUpstreamCancel(cancel, opts.StreamUsageDrainMs, rc, plan.ProviderID, "client_gone")
		case <-ctx.Done():
		}
	}()

	// Resolve through the planner-stamped OutboundSpec so multi-binding
	// providers pick the right SSE parser + request adapter. Missing specs
	// fail closed in the registry instead of falling back to provider_id.
	adapter := t.adapters.ResolveRequestAdapterForPlan(plan)
	// Resolve the upstream protocol once so the SSE inner loop can dispatch
	// to a single protocol-specific parser per chunk instead of trying
	// multiple json.Unmarshal patterns. See sse_parsers.go.
	upstreamProtocol := upstreamProtocolFromPlan(plan)
	// new-api second-last usage lookback: updated on every OpenAI-wire data
	// payload; defer recovers when the final frame is empty/partial.
	var lastOpenAIData, prevOpenAIData []byte
	defer func() {
		recoverOpenAIUsageFromSecondLastFrame(rc, upstreamProtocol, lastOpenAIData, prevOpenAIData)
		finalizeOpenAIStreamUsageAuthority(rc, upstreamProtocol)
		// Prefer the last settleable frame body for Moonshot choice-level
		// cache aliases; fall back to prev when recover rewound authority.
		cacheBody := lastOpenAIData
		if !openAIDataHasSettleableUsage(cacheBody) && openAIDataHasSettleableUsage(prevOpenAIData) {
			cacheBody = prevOpenAIData
		}
		if bindingspec.WireProfileForProtocol(upstreamProtocol) == bindingspec.OutboundOpenAI {
			providerusage.ApplyVendorCacheUsageAliases(rc, cacheBody)
		}
		observe.RecordStreamUsageSource(rc, plan.ProviderID, upstreamProtocol)
		logStreamMeteringOutcome(rc, plan.ProviderID, upstreamProtocol)
	}()
	parseChunk := selectStreamParser(upstreamProtocol)
	if adapter == nil {
		rc.MarkFailure("upstream", "internal_error", "no_adapter", errNoAdapter.Error(), http.StatusServiceUnavailable)
		return &model.UpstreamResult{
			StatusCode: http.StatusServiceUnavailable,
			NoRetry:    true,
			Error:      errNoAdapter,
			Latency:    time.Since(start),
		}
	}
	// 2026-10-15: request build + RoundTrip live in a closure so the
	// stream_options-reject path below can replay the attempt exactly once
	// with the gateway's include_usage injection suppressed.
	var suppressOpenAIUsageForClient bool
	injectionSuppressed := false
	roundTrip := func() (*http.Response, *model.UpstreamResult) {
		req, err := t.buildUpstreamRequest(adapter, plan, rc)
		if err != nil {
			var apiErr *model.APIError
			if errors.As(err, &apiErr) {
				rc.MarkFailure("upstream", apiErr.Type, apiErr.Code, apiErr.Message, apiErr.HTTPStatus)
				return nil, &model.UpstreamResult{
					StatusCode: apiErr.HTTPStatus,
					NoRetry:    true,
					Error:      apiErr,
					Latency:    time.Since(start),
				}
			}
			rc.MarkFailure("upstream", "internal_error", "build_request_failed", err.Error(), http.StatusServiceUnavailable)
			return nil, &model.UpstreamResult{
				StatusCode: http.StatusServiceUnavailable,
				NoRetry:    true,
				Error:      err,
				Latency:    time.Since(start),
			}
		}
		if injectionSuppressed {
			// Replay after a stream_options 4xx reject: skip the gateway's
			// include_usage injection entirely — the upstream proved it does
			// not accept the field. Client-usage suppression still applies.
			suppressOpenAIUsageForClient = shouldSuppressOpenAIUsageForClient(rc)
		} else {
			suppress, perr := prepareOpenAIStreamingUsageRequest(req, plan, rc)
			if perr != nil {
				rc.MarkFailure("upstream", "internal_error", "stream_usage_request_shape_failed", perr.Error(), http.StatusServiceUnavailable)
				return nil, &model.UpstreamResult{
					StatusCode: http.StatusServiceUnavailable,
					NoRetry:    true,
					Error:      perr,
					Latency:    time.Since(start),
				}
			}
			suppressOpenAIUsageForClient = suppress
		}
		req = prepareOutboundAttempt(req.WithContext(ctx), plan, rc)
		req = withStreamConnCapture(req, streamConn)
		if opts.RawBodyCaptureEnabled {
			emitUpstreamRequestRawBody(opts.Emitter, rc, req)
		}

		resp, err := t.clientSetForPlan(plan).streamClient.Do(req)
		if err != nil {
			// Only cancellation of the caller-owned request context is a
			// downstream client abort. The child context is also cancelled by the
			// TTFB watchdog and the admin stream-drain path; those must retain their
			// existing timeout/internal classifications.
			if errors.Is(requestCtx.Err(), context.Canceled) && errors.Is(err, context.Canceled) {
				rc.MarkFailure("client", "client_error", model.CodeClientCancelled, err.Error(), model.StatusClientClosedRequest)
				return nil, &model.UpstreamResult{
					StatusCode: model.StatusClientClosedRequest,
					Error:      err,
					NoRetry:    true,
					Latency:    time.Since(start),
				}
			}
			statusCode := 503
			// P1-1 (2026-05-25): parity with non-streaming Do() path —
			// distinguish timeout-class failures (dial timeout, TLS handshake
			// timeout, request-write timeout) as 504 so operator metrics /
			// logs read consistently. Fallback behaviour is identical either
			// way (both 503 and 504 trip ShouldFallback() and ClassifyError
			// allows every recovery dimension on TransientServer/Network);
			// the change is purely about classification clarity.
			var netErr net.Error
			switch {
			case ctx.Err() == context.DeadlineExceeded:
				statusCode = 504
			case ttfbFired.Load():
				// B-07: ttfb watchdog fired during the HTTP RoundTrip / before
				// first body byte arrived — surface as 504 gateway timeout so
				// the caller can write a precise envelope (not generic 503
				// upstream_unavailable, which clients interpret as retryable).
				statusCode = 504
				rc.MarkDisconnect("first_token_timeout")
			case errors.As(err, &netErr) && netErr.Timeout():
				// Dial / TLS / connect-write timeout from the net stack.
				// Same 504 semantics as non-streaming Do() at transport.go:611.
				statusCode = 504
			}
			// #48 2026-05-26: same idempotency guard as transport.Do(). If
			// the request body has already been flushed to the upstream
			// (anything other than DNS / dial / TLS handshake / refused),
			// retrying to a different provider would double-execute the
			// turn. The TTFB-fired branch is a special case: the watchdog
			// cancels the context AFTER the request was likely sent (we
			// were waiting for the first token), so it's NOT safe to retry
			// to a different provider — the upstream may already be
			// generating. Force NoRetry there too.
			noRetry := !IsConnectionPhaseError(err)
			if ttfbFired.Load() {
				noRetry = true
			}
			rc.MarkFailure("upstream", "upstream_error", "stream_connect_failed", err.Error(), statusCode)
			return nil, &model.UpstreamResult{
				StatusCode: statusCode,
				Error:      err,
				NoRetry:    noRetry,
				Latency:    time.Since(start),
			}
		}
		return resp, nil
	}

	resp, errResult := roundTrip()
	if errResult != nil {
		return errResult
	}
	// 2026-10-15: a 4xx whose body names stream_options / include_usage while
	// the gateway (not the client) injected it ⇒ strip the injection and
	// replay the attempt once. A 4xx means generation never started, so
	// re-sending the body to the same attempt is safe (unlike post-TTFB
	// retries). Previously this was only counted via RecordStreamOptionsReject
	// and the request failed outright with the provider's 4xx.
	if resp.StatusCode >= 400 && shouldForceOpenAIStreamingUsage(plan, rc) && !clientAlreadyRequestedIncludeUsage(rc) {
		peek, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()
		if looksLikeStreamOptionsReject(resp.StatusCode, peek) {
			observe.RecordStreamOptionsReject(plan.ProviderID)
			slog.Warn("upstream rejected gateway-injected stream_options; retrying once without include_usage",
				"request_id", rc.RequestID,
				"client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID,
				"provider_id", plan.ProviderID,
				"status", resp.StatusCode,
			)
			injectionSuppressed = true
			resp, errResult = roundTrip()
			if errResult != nil {
				return errResult
			}
		} else {
			// Not an injection reject: restore the peeked body so the generic
			// >=400 branch below observes the same content as before.
			resp.Body = io.NopCloser(bytes.NewReader(peek))
		}
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		captureProviderResponseMeta(resp.Header, rc)
		rc.UpstreamRetryAfterMs = extractRetryAfterMs(resp.Header)
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		// Same redaction as the synchronous transport path: full provider
		// error JSON can echo prompts / tool args / account identifiers and
		// has no business landing in the central log. The body still flows
		// to the caller via UpstreamResult.Body for in-process diagnostics
		// (the audit trail / response surface its own disclosure-gated
		// summary upstream).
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
			// 2026-05-25: see transport.go for the rationale on per-header inline picks.
			"upstream_request_id", resp.Header.Get("X-Request-Id"),
			"upstream_request_id_anthropic", resp.Header.Get("Anthropic-Request-Id"),
			"upstream_retry_after", resp.Header.Get("Retry-After"),
			"upstream_content_type", resp.Header.Get("Content-Type"),
			"upstream_cf_ray", resp.Header.Get("Cf-Ray"),
			"upstream_amz_request_id", resp.Header.Get("X-Amz-Request-Id"),
			"body_redacted", redactErrorBody(errBody, opts.UpstreamErrorBodyLogCapBytes),
			"body_size", len(errBody),
		)
		if looksLikeStreamOptionsReject(resp.StatusCode, errBody) && shouldForceOpenAIStreamingUsage(plan, rc) {
			observe.RecordStreamOptionsReject(plan.ProviderID)
		}
		rc.MarkFailure("upstream", "upstream_error", "upstream_http_error", string(errUpstreamHTTPError), resp.StatusCode)
		// 8.3: an SSE-requested call whose upstream answers HTTP 4xx/5xx never
		// enters the frame loop — its body is a plain error envelope, not SSE.
		// The synchronous Do() path captures this as upstream_response; the SSE
		// path must do the same or the two diverge (no upstream_response event
		// for streaming upstream errors). Use the non-SSE emitter: this is a
		// whole HTTP body, not a frame.
		if opts.RawBodyCaptureEnabled {
			observe.EmitUpstreamResponseRawBody(opts.Emitter, rc, resp.StatusCode, resp.Header, errBody)
		}
		return &model.UpstreamResult{
			StatusCode:   resp.StatusCode,
			Error:        errUpstreamHTTPError,
			Body:         errBody,
			Latency:      time.Since(start),
			RetryAfterMs: rc.UpstreamRetryAfterMs,
		}
	}

	captureProviderResponseMeta(resp.Header, rc)
	rc.UpstreamRetryAfterMs = extractRetryAfterMs(resp.Header)

	// PR-2 SSE Hybrid: initialise the per-rc accumulator so per-frame
	// emits route into the buffer instead of producing N events on
	// the wire. We init it ONLY when:
	//   - raw body capture is enabled (no point buffering bytes
	//     nobody asked for)
	//   - SSE mode is hybrid (per_frame mode keeps the legacy 1
	//     event per frame behaviour — escape hatch)
	// Initialised AFTER the upstream response headers landed so a
	// 5xx pre-stream upstream error short-circuits without paying
	// the rc.SSECapture allocation.
	if opts.RawBodyCaptureEnabled && observe.IsSSEHybridEnabled() {
		rc.SSECapture = model.NewSSECapture(0)
	}

	// Past this point: writing to client, Streamed=true.
	// Cancel Server's WriteTimeout — SSE streams are long-lived,
	// relying on context deadline instead of the global WriteTimeout.
	ctl := http.NewResponseController(w)
	_ = ctl.SetWriteDeadline(time.Time{}) // zero = no deadline

	// P0-1 (2026-05-25): client-write serialization + keepalive injection.
	//
	// http.ResponseWriter is not safe for concurrent writes; the keepalive
	// goroutine (when enabled) and the main loop both write to `w`. We
	// serialize via clientWriteMu and track the last successful write time
	// in lastClientWriteNanos so the keepalive goroutine can suppress
	// itself when real frames are flowing.
	//
	// stopKA terminates the keepalive goroutine on Stream() return. Closed
	// via defer below so all return paths shut it down.
	var clientWriteMu sync.Mutex
	var lastClientWriteNanos atomic.Int64
	stopKA := make(chan struct{})
	keepaliveStarted := false
	defer close(stopKA)

	// B-07 (2026-05-23 P-65) historically delayed writing 200 + SSE headers
	// until upstream emitted the first SSE byte so the first-token watchdog
	// could still return a 504 envelope. Revised 2026-10-15 (new-api
	// startPingKeepAlive pattern): headers are committed as soon as the
	// upstream answers 2xx, and the keepalive goroutine starts immediately.
	// A long upstream TTFB (GLM thinking pre-generation silence) previously
	// let downstream ALB/CF idle timers (60-100s) cut the client connection
	// while the gateway was still waiting; now `: keepalive` comments hold
	// every downstream hop open during the wait. The 504 envelope survives
	// only for "upstream never produced a 2xx" (RoundTrip / 4xx-5xx above);
	// a TTFB fire after this point ends the stream as a classified
	// truncation (StreamEndFirstTokenTimeout) instead.
	headersWritten := false
	writeClientHeaders := func() {
		if headersWritten {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		// 2026-05-27: disable downstream proxy buffering. Without this an
		// nginx / ingress hop between the gateway and Cloudflare can buffer
		// the SSE stream — token frames AND the 15s keepalive comments
		// never reach CF, which then 504s at its 100s edge timeout while
		// the gateway is still happily streaming into the buffer (its own
		// stream_timeout 300s never trips). X-Accel-Buffering: no is the
		// standard signal nginx-family proxies honour to flush through
		// immediately. Belongs on every SSE response.
		w.Header().Set("X-Accel-Buffering", "no")
		w.Header().Set("X-Request-ID", rc.RequestID)
		// M-7 C3: pre-announce the X-Stream-Truncated trailer so HTTP/1.1
		// chunked clients (curl -v / debugging tools / observability
		// proxies) can read end-of-stream classification. Most SDKs ignore
		// trailers — that's fine; the existing internal events
		// (DisconnectStage / StreamEndReason) cover the gateway-side
		// observability path. This trailer is the wire-level mirror.
		w.Header().Set("Trailer", "X-Stream-Truncated")
		w.WriteHeader(resp.StatusCode)
		if sw, ok := w.(interface{ SetSSEStatusCode(int) }); ok {
			sw.SetSSEStatusCode(resp.StatusCode)
		}
		headersWritten = true
		lastClientWriteNanos.Store(time.Now().UnixNano())

		// Start keepalive ONCE after headers are committed. Since 2026-10-15
		// that commit happens at upstream 2xx, so ping covers the TTFB wait.
		// SSEKeepaliveIntervalMs <= 0 disables the feature entirely.
		if !keepaliveStarted && opts.SSEKeepaliveIntervalMs > 0 {
			keepaliveStarted = true
			startSSEKeepaliveLoop(
				ctx, stopKA,
				w, flusher, ctl,
				&clientWriteMu, &lastClientWriteNanos,
				opts, rc.RequestID, rc.ClientRequestID,
			)
		}
	}

	// 2026-10-15 (③): commit headers + start keepalive NOW — upstream has
	// already answered 2xx, so the 504-envelope window is closed anyway;
	// holding headers back only forfeits downstream idle-timer protection
	// during the TTFB wait. Single-threaded here; the keepalive goroutine
	// serializes with later loop writes via clientWriteMu.
	writeClientHeaders()

	reader := bufio.NewReaderSize(resp.Body, 64*1024)
	sawDone := false
	// M-7 C2: protocol-agnostic terminator detector via ChatAdapter.IsTerminalFrame.
	// OpenAI [DONE], Anthropic message_stop, Gemini finishReason, Cohere
	// message-end, OpenAI Responses response.completed/.failed/.incomplete
	// all funnel through this single boolean. sawDone (OpenAI-only) stays
	// for usage-injector trigger compatibility — sawTerminal is the
	// truncation-classification flag.
	type terminalFrameDetector interface {
		IsTerminalFrame(event []byte) bool
	}
	terminator, _ := adapter.(terminalFrameDetector)
	sawTerminal := false
	// Bifrost wait_for_usage / parked-after-finish:
	// after finish_reason, keep reading for trailing usage; abort after two
	// comment heartbeats (or idle) so parked sockets cannot hold the loop.
	finishReasonSeen := rc.FinishReason != ""
	trailingUsageSeen := providerUsageComplete(rc)
	endOnCommentAfterFinish := finishReasonSeen
	postFinishComments := 0
	parkedAfterFinish := false
	bodyExhausted := false
	var rawFrameSeq int64
	finalizeSSEStream := func() {
		if streamFinalizer == nil {
			return
		}
		if err := streamFinalizer.FinalizeSSEStream(); err != nil {
			slog.Warn("finalize SSE stream failed",
				"request_id", rc.RequestID,
				"client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID,
				"error", err)
		}
	}
	returnInboundGone := func() *model.UpstreamResult {
		endReason, failStage, failType, failCode := inboundGoneFailureLabels()
		rc.StreamEndReason = endReason
		shortTailDrainBeforeCancel(streamConn, cancel, reader, parseChunk, rc, opts, &sawDone, &sawTerminal, terminator, plan.ProviderID, true)
		applyStreamedTokenFallback(rc)
		errMsg := "inbound request cancelled"
		if requestCtx.Err() != nil {
			errMsg = requestCtx.Err().Error()
		}
		rc.MarkFailure(failStage, failType, failCode, errMsg, resp.StatusCode)
		rc.MarkDisconnect(failCode)
		if opts.RawBodyCaptureEnabled {
			observe.EmitUpstreamResponseSSETerminalRawBody(opts.Emitter, rc, resp.StatusCode, resp.Header, rawFrameSeq, rc.StreamEndReason)
			if cw, ok := w.(interface{ EmitRawBodyTerminal(string) }); ok {
				cw.EmitRawBodyTerminal(rc.StreamEndReason)
			}
		}
		return &model.UpstreamResult{
			Success:    false,
			StatusCode: resp.StatusCode,
			Streamed:   true,
			NoRetry:    true,
			Error:      requestCtx.Err(),
			Latency:    time.Since(start),
		}
	}

	finalizeSSEStreamOnError := func(cause error) {
		if streamFinalizer == nil {
			return
		}
		if err := streamFinalizer.FinalizeSSEStreamOnError(cause); err != nil {
			slog.Warn("finalize SSE stream after error failed",
				"request_id", rc.RequestID,
				"client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID,
				"error", err)
		}
	}

forwardLoop:
	for {
		// Idle/hard set stopForward but keep reading in metering-only mode until
		// usage is sealed or the delayed cancel (StreamUsageDrainMs) fires.
		// Breaking immediately here would drop in-flight trailing usage (S6).
		if stopForward.Load() && (acceptDrainedProviderUsage(rc) && rc.SSETerminalFrameSeen) {
			break forwardLoop
		}
		event, err := readSSEEvent(reader, opts.SSEMaxEventBytes)
		if err != nil {
			// Bifrost #3522: classify cancel/idle/hard BEFORE treating EOF as
			// a clean body end — a cancelled read can surface as EOF.
			if headersWritten && (idleFired.Load() || hardFired.Load()) {
				break forwardLoop
			}
			if err == io.EOF {
				bodyExhausted = true
				break forwardLoop
			}
			// #46 2026-05-26: oversize SSE event from upstream → 502 with a
			// dedicated disconnect classification so dashboards can tell
			// "upstream sent too much" apart from generic read errors.
			// Headers may or may not have flushed depending on when the
			// oversize frame landed in the stream — both branches handled
			// below by the existing headersWritten check.
			// Client hung up while we were blocked on the next upstream
			// Read. The upstream ctx is detached from inbound cancel, so
			// this branch usually runs after the short-tail drain budget
			// expires (delayed cancel) or on a mock that returns
			// context.Canceled. Child-only cancels (TTFB / idle / hard /
			// admin drain) leave requestCtx live and stay on the
			// provider_error / timeout paths.
			if headersWritten && firstTokenReceived.Load() == 1 &&
				errors.Is(requestCtx.Err(), context.Canceled) &&
				errors.Is(err, context.Canceled) {
				if model.GatewayDraining() {
					slog.Warn("SSE inbound request cancelled during gateway shutdown",
						"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
						"key_id", rc.KeyID, "error", err)
				} else {
					slog.Warn("SSE inbound request cancelled (client disconnect during upstream read)",
						"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
						"key_id", rc.KeyID, "error", err)
				}
				return returnInboundGone()
			}
			if errors.Is(err, ErrSSEEventOversize) {
				slog.Warn("SSE event exceeded max bytes; tearing stream down",
					"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
					"key_id", rc.KeyID, "max_bytes", opts.SSEMaxEventBytes,
					"provider", plan.ProviderID)
				rc.StreamEndReason = model.StreamEndProviderError
				// P1-b: drain buffered frames (usage / [DONE]) before estimating —
				// the oversize frame does not invalidate already-received metering.
				tryShortTailUsageDrain(reader, parseChunk, rc, opts, &sawDone, &sawTerminal, terminator, false, plan.ProviderID, cancel)
				applyStreamedTokenFallback(rc)
				rc.MarkFailure("upstream", "stream_error", "sse_event_oversize",
					"upstream SSE event exceeded SSEMaxEventBytes",
					http.StatusBadGateway)
				rc.MarkDisconnect("upstream_oversize_frame")
				if opts.RawBodyCaptureEnabled {
					observe.EmitUpstreamResponseSSETerminalRawBody(opts.Emitter, rc, resp.StatusCode, resp.Header, rawFrameSeq, rc.StreamEndReason)
					if cw, ok := w.(interface{ EmitRawBodyTerminal(string) }); ok {
						cw.EmitRawBodyTerminal(rc.StreamEndReason)
					}
				}
				return &model.UpstreamResult{
					Success:    false,
					StatusCode: http.StatusBadGateway,
					Streamed:   headersWritten,
					NoRetry:    true, // the upstream's wire shape is broken/malicious; retrying = same outcome
					Error:      err,
					Latency:    time.Since(start),
				}
			}
			slog.Warn("SSE read error, stream truncated",
				"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID, "error", err)
			rc.StreamEndReason = model.StreamEndProviderError
			// P1-b: read error does not invalidate frames already buffered in
			// bufio — drain them (usage / [DONE]) before estimating.
			tryShortTailUsageDrain(reader, parseChunk, rc, opts, &sawDone, &sawTerminal, terminator, false, plan.ProviderID, cancel)
			applyStreamedTokenFallback(rc)
			// 2026-10-15 early-flush: headers are committed at upstream 2xx, so
			// the legacy "504 envelope with unsent headers" branch is gone. A
			// pre-first-frame cancel that is NOT the client aborting is the
			// first-token watchdog (or admin drain): the client holds a 200 SSE
			// stream fed by keepalives — classify as first_token_timeout
			// truncation and close cleanly. NoRetry: the upstream may already
			// be generating (#48).
			if firstTokenReceived.Load() == 0 && !errors.Is(requestCtx.Err(), context.Canceled) {
				rc.MarkFailure("upstream", "stream_error", "first_token_timeout",
					"upstream did not emit a stream chunk within FirstTokenTimeoutMs",
					resp.StatusCode)
				rc.MarkDisconnect("first_token_timeout")
				rc.StreamEndReason = model.StreamEndFirstTokenTimeout
				func() {
					clientWriteMu.Lock()
					defer clientWriteMu.Unlock()
					finalizeSSEStreamOnError(err)
				}()
				if opts.RawBodyCaptureEnabled {
					observe.EmitUpstreamResponseSSETerminalRawBody(opts.Emitter, rc, resp.StatusCode, resp.Header, rawFrameSeq, rc.StreamEndReason)
					if cw, ok := w.(interface{ EmitRawBodyTerminal(string) }); ok {
						cw.EmitRawBodyTerminal(rc.StreamEndReason)
					}
				}
				return &model.UpstreamResult{
					Success:    false,
					StatusCode: resp.StatusCode,
					Streamed:   true, // headers + keepalives already on the wire
					NoRetry:    true,
					Error:      err,
					Latency:    time.Since(start),
				}
			}
			rc.MarkFailure("upstream", "stream_error", "sse_read_error", err.Error(), resp.StatusCode)
			rc.MarkDisconnect("sse_read_error")
			// M1: serialize finalize writes with the keepalive goroutine —
			// http.ResponseWriter is not safe for concurrent use. defer-based
			// unlock keeps the mutex released even if finalize panics.
			func() {
				clientWriteMu.Lock()
				defer clientWriteMu.Unlock()
				finalizeSSEStreamOnError(err)
			}()
			if opts.RawBodyCaptureEnabled {
				observe.EmitUpstreamResponseSSETerminalRawBody(opts.Emitter, rc, resp.StatusCode, resp.Header, rawFrameSeq, rc.StreamEndReason)
				if cw, ok := w.(interface{ EmitRawBodyTerminal(string) }); ok {
					cw.EmitRawBodyTerminal(rc.StreamEndReason)
				}
			}
			return &model.UpstreamResult{
				Success:    false,
				StatusCode: resp.StatusCode,
				Streamed:   true,
				Error:      err,
				Latency:    time.Since(start),
			}
		}

		select {
		case <-ctx.Done():
			// Idle/hard delayed cancel OR inbound client abort: do NOT discard
			// the event already read — it may be the trailing usage frame.
			// Fall through to parse (metering-only). Other child-only
			// cancellations keep the disconnect/return path below.
			if headersWritten && (idleFired.Load() || hardFired.Load() ||
				errors.Is(requestCtx.Err(), context.Canceled)) {
				break // leave select only; continue parsing below
			}
			slog.Warn("SSE context cancelled",
				"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID)
			// 2026-10-15 early-flush (ctx-cancel variant of the read-error path
			// above): pre-first-frame cancel that is not the client aborting =
			// first-token watchdog / admin drain ⇒ first_token_timeout
			// truncation on an already-committed 200 stream, not a 504 envelope.
			if firstTokenReceived.Load() == 0 && !errors.Is(requestCtx.Err(), context.Canceled) {
				rc.MarkFailure("upstream", "stream_error", "first_token_timeout",
					"upstream did not emit a stream chunk within FirstTokenTimeoutMs",
					resp.StatusCode)
				rc.MarkDisconnect("first_token_timeout")
				rc.StreamEndReason = model.StreamEndFirstTokenTimeout
				if opts.RawBodyCaptureEnabled {
					observe.EmitUpstreamResponseSSETerminalRawBody(opts.Emitter, rc, resp.StatusCode, resp.Header, rawFrameSeq, rc.StreamEndReason)
				}
				return &model.UpstreamResult{
					Success:    false,
					StatusCode: resp.StatusCode,
					Streamed:   true,
					NoRetry:    true,
					Error:      ctx.Err(),
					Latency:    time.Since(start),
				}
			}
			rc.StreamEndReason = model.StreamEndClientDisconnect
			tryShortTailUsageDrain(reader, parseChunk, rc, opts, &sawDone, &sawTerminal, terminator, false, plan.ProviderID, cancel)
			applyStreamedTokenFallback(rc)
			rc.MarkFailure("upstream", "disconnect", "sse_context_cancelled", ctx.Err().Error(), resp.StatusCode)
			rc.MarkDisconnect("sse_context_cancelled")
			if opts.RawBodyCaptureEnabled {
				observe.EmitUpstreamResponseSSETerminalRawBody(opts.Emitter, rc, resp.StatusCode, resp.Header, rawFrameSeq, rc.StreamEndReason)
				if cw, ok := w.(interface{ EmitRawBodyTerminal(string) }); ok {
					cw.EmitRawBodyTerminal(rc.StreamEndReason)
				}
			}
			return &model.UpstreamResult{
				Success:    false,
				StatusCode: resp.StatusCode,
				Streamed:   true,
				Error:      ctx.Err(),
				Latency:    time.Since(start),
			}
		default:
		}
		// NOTE: do NOT break on stopForward here — the event was already read
		// and must be parsed for metering. Client forward is skipped later
		// (metering-only mode) so trailing usage after idle is not discarded.

		// Bifrost SSEEndOnCommentAfterFinish: after finish_reason, two upstream
		// comment heartbeats mean the provider is only parking the socket.
		// Break before writing the aborting comment; do not wait the full idle.
		if endOnCommentAfterFinish && isSSECommentOnlyEvent(event) {
			postFinishComments++
			if postFinishComments >= postFinishCommentAbortThreshold {
				parkedAfterFinish = true
				slog.Warn("SSE parked after finish_reason (post-finish heartbeats); ending wait_for_usage",
					"request_id", rc.RequestID,
					"provider_id", plan.ProviderID,
					"post_finish_comments", postFinishComments,
					"trailing_usage_seen", trailingUsageSeen,
				)
				break forwardLoop
			}
		} else if isSSEBusinessEvent(event) {
			postFinishComments = 0
		}

		// M-7 C2: every adapter's terminator detection runs first so a
		// protocol-level end marker (OpenAI [DONE] / Anthropic message_stop
		// / Gemini finishReason / Cohere message-end / Responses
		// response.completed) prevents the trailing EOF from being
		// misclassified as truncation.
		terminalFrameThisEvent := false
		if terminator != nil && terminator.IsTerminalFrame(event) {
			sawTerminal = true
			terminalFrameThisEvent = true
		}
		if data, ok := extractSSEDataPayload(event); ok {
			if bytes.Equal(data, []byte("[DONE]")) {
				sawDone = true
				rc.SSETerminalFrameSeen = true
				rc.StreamEndReason = model.StreamEndNormal
				applyStreamedTokenFallback(rc)
				if usageInjector != nil {
					// M1: serialize the synthetic usage injection with the
					// keepalive goroutine's writes — http.ResponseWriter is not
					// safe for concurrent use. defer-based unlock survives a
					// panic inside the injector.
					var injectErr error
					func() {
						clientWriteMu.Lock()
						defer clientWriteMu.Unlock()
						injectErr = usageInjector.InjectFinalUsageIfNeeded()
					}()
					if injectErr != nil {
						slog.Warn("inject final usage chunk failed",
							"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
							"key_id", rc.KeyID, "error", injectErr)
					}
				}
			} else {
				// new-api port: remember penultimate OpenAI data frame so a
				// trailing empty/partial event cannot erase a settleable usage
				// snapshot that already arrived on the previous frame.
				if bindingspec.WireProfileForProtocol(upstreamProtocol) == bindingspec.OutboundOpenAI {
					if len(lastOpenAIData) > 0 {
						prevOpenAIData = append(prevOpenAIData[:0], lastOpenAIData...)
					}
					lastOpenAIData = append(lastOpenAIData[:0], data...)
				}
				// Record TTFB and disarm watchdog on first real content chunk.
				if firstTokenReceived.CompareAndSwap(0, 1) {
					rc.TTFBMs = time.Since(rc.StartTime).Milliseconds()
					resetIdle() // arm mid-stream idle clock after first token
				}
				// Single protocol-specific parse per chunk: extracts text
				// rune count, usage, and finish_reason in one Unmarshal.
				// Replaces the legacy 3+ bytes.Contains scans + 3-4
				// json.Unmarshal trial-and-error pattern.
				rc.SSEOutputChars += parseChunk(data, rc)
				if rc.FinishReason != "" {
					finishReasonSeen = true
					endOnCommentAfterFinish = true
				}
				if finishReasonSeen && providerUsageComplete(rc) {
					trailingUsageSeen = true
				}
			}
		}
		// Bifrost IdleTimeoutReader resets on any upstream bytes (n>0), including
		// comment keepalives during generation. After finish_reason we stop
		// resetting on comments so the 2-heartbeat parked abort can fire
		// (SSEEndOnCommentAfterFinish); business frames still reset.
		if isSSEBusinessEvent(event) {
			resetIdle()
		} else if !endOnCommentAfterFinish && isSSECommentOnlyEvent(event) && firstTokenReceived.Load() == 1 {
			resetIdle()
		}
		// Some Anthropic servers emit an event-only `message_stop` without a
		// JSON data payload. The adapter still recognizes the logical
		// terminator, but parseChunk has nothing to parse. Mark it here after
		// parsing so a normal data-bearing message_stop is not counted twice.
		if terminalFrameThisEvent && upstreamProtocol == bindingspec.OutboundAnthropic &&
			!rc.SSETerminalFrameSeen {
			rc.SSETerminalFrameSeen = true
			recordAnthropicTerminalUsageCompleteness(rc)
		}
		if opts.RawBodyCaptureEnabled {
			isFinal, reason := upstreamSSEFrameFinal(event, rc)
			observe.EmitUpstreamResponseSSEFrameRawBody(opts.Emitter, rc, resp.StatusCode, resp.Header, event, rawFrameSeq, isFinal, reason)
			rawFrameSeq++
		}
		if suppressOpenAIUsageForClient && len(event) > 0 {
			filtered, consumed, filterErr := filterOpenAIUsageForClient(event)
			if filterErr != nil {
				slog.Warn("filter client-visible OpenAI usage failed; forwarding original frame",
					"request_id", rc.RequestID,
					"client_request_id", rc.ClientRequestID,
					"key_id", rc.KeyID,
					"error", filterErr)
			} else if consumed {
				// The provider-only usage frame has already updated rc and raw
				// evidence above. The client did not opt into usage, so do not
				// expose this additional frame; the following [DONE] is still
				// forwarded by the normal loop.
				continue
			} else {
				event = filtered
			}
		}
		if len(event) > 0 && eventPreparer != nil {
			if err := eventPreparer.PrepareSSEEvent(event); err != nil {
				slog.Warn("SSE response transform failed; tearing stream down",
					"request_id", rc.RequestID,
					"client_request_id", rc.ClientRequestID,
					"key_id", rc.KeyID,
					"provider", plan.ProviderID,
					"error", err)
				rc.StreamEndReason = model.StreamEndTransformError
				// P1-b: transform failure is client-side; buffered upstream frames
				// (usage / [DONE]) are still valid metering evidence.
				tryShortTailUsageDrain(reader, parseChunk, rc, opts, &sawDone, &sawTerminal, terminator, false, plan.ProviderID, cancel)
				applyStreamedTokenFallback(rc)
				rc.MarkFailure("response", model.ErrResponseTransformFailed.Type, model.ErrResponseTransformFailed.Code,
					err.Error(), http.StatusBadGateway)
				if headersWritten {
					rc.MarkDisconnect("sse_transform_error")
				}
				// M1: serialize finalize writes with the keepalive goroutine —
				// http.ResponseWriter is not safe for concurrent use. defer-based
				// unlock keeps the mutex released even if finalize panics.
				func() {
					clientWriteMu.Lock()
					defer clientWriteMu.Unlock()
					finalizeSSEStreamOnError(err)
				}()
				if opts.RawBodyCaptureEnabled {
					observe.EmitUpstreamResponseSSETerminalRawBody(opts.Emitter, rc, resp.StatusCode, resp.Header, rawFrameSeq, rc.StreamEndReason)
					if cw, ok := w.(interface{ EmitRawBodyTerminal(string) }); ok {
						cw.EmitRawBodyTerminal(rc.StreamEndReason)
					}
				}
				return &model.UpstreamResult{
					Success:    false,
					StatusCode: http.StatusBadGateway,
					Streamed:   headersWritten,
					NoRetry:    headersWritten,
					Error:      model.ErrResponseTransformFailed,
					Latency:    time.Since(start),
				}
			}
		}

		// Idle/hard: stop client forward but keep parsing upstream frames for
		// metering until usage+[DONE] seal or delayed cancel.
		if stopForward.Load() {
			if meteringOnlyEntered.CompareAndSwap(false, true) {
				slog.Info("SSE metering-only mode entered",
					"request_id", rc.RequestID,
					"client_request_id", rc.ClientRequestID,
					"key_id", rc.KeyID,
					"provider_id", plan.ProviderID,
					"idle_fired", idleFired.Load(),
					"hard_fired", hardFired.Load(),
					"token_source", rc.TokenSource,
					"tokens", fmt.Sprintf("%d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens),
					"terminal_frame_seen", rc.SSETerminalFrameSeen,
				)
			}
			if (acceptDrainedProviderUsage(rc) && rc.SSETerminalFrameSeen) || sawDone || sawTerminal {
				slog.Info("SSE metering-only recovered provider usage",
					"request_id", rc.RequestID,
					"client_request_id", rc.ClientRequestID,
					"key_id", rc.KeyID,
					"provider_id", plan.ProviderID,
					"token_source", rc.TokenSource,
					"tokens", fmt.Sprintf("%d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens),
					"terminal_frame_seen", rc.SSETerminalFrameSeen,
					"saw_done", sawDone,
					"saw_terminal", sawTerminal,
					"idle_fired", idleFired.Load(),
					"hard_fired", hardFired.Load(),
				)
				break forwardLoop
			}
			continue forwardLoop
		}

		// Set write deadline only on lines that carry actual data to the client.
		// Blank separator lines don't warrant a syscall. A per-chunk timeout
		// caps how long a slow client may stall the upstream connection —
		// when it fires, the Write returns an error, we cancel the stream
		// ctx (via defer) and the upstream provider socket is released.
		// M2: the whole Write+Flush block holds clientWriteMu — empty separator
		// events are ResponseWriter calls too and must not race the keepalive
		// goroutine either. defer-based unlock survives a Write/Flush panic
		// (broken ResponseWriter) without wedging every later client write.
		werr := func() error {
			clientWriteMu.Lock()
			defer clientWriteMu.Unlock()
			if len(event) > 0 {
				// Headers + keepalive were committed right after the upstream
				// 2xx (2026-10-15 early-flush); writeClientHeaders() stays here
				// as an idempotent no-op for defence in depth.
				//
				// P0-1: both writeClientHeaders and the subsequent w.Write must
				// hold clientWriteMu to avoid racing the keepalive injection
				// path.
				writeClientHeaders()
				_ = ctl.SetWriteDeadline(time.Now().Add(time.Duration(opts.SSEWriteTimeoutMs) * time.Millisecond))
			}

			_, werr := w.Write(event)
			if werr == nil {
				lastClientWriteNanos.Store(time.Now().UnixNano())
				flusher.Flush()
			}
			return werr
		}()
		if werr != nil {
			// Slow / disconnected client is not a routine event — it ties up
			// upstream concurrency and provider quota until we tear it down.
			// Warn so it surfaces in central logs alongside other transport
			// disconnects.
			slog.Warn("SSE write failed (slow client / disconnect)",
				"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID, "error", werr,
				"write_timeout_ms", opts.SSEWriteTimeoutMs)
			rc.StreamEndReason = model.StreamEndClientDisconnect
			// P1-b: client is gone, but upstream may still deliver usage/[DONE]
			// within StreamUsageDrainMs. Prefer network drain while ctx is live
			// (defer cancel runs on return); fall back to bufio-only if no conn.
			shortTailDrainBeforeCancel(streamConn, cancel, reader, parseChunk, rc, opts, &sawDone, &sawTerminal, terminator, plan.ProviderID, true)
			applyStreamedTokenFallback(rc)
			rc.MarkFailure("upstream", "disconnect", "sse_write_failed", werr.Error(), resp.StatusCode)
			rc.MarkDisconnect("sse_write_failed")
			if opts.RawBodyCaptureEnabled {
				observe.EmitUpstreamResponseSSETerminalRawBody(opts.Emitter, rc, resp.StatusCode, resp.Header, rawFrameSeq, rc.StreamEndReason)
				if cw, ok := w.(interface{ EmitRawBodyTerminal(string) }); ok {
					cw.EmitRawBodyTerminal(rc.StreamEndReason)
				}
			}
			return &model.UpstreamResult{
				Success: false, StatusCode: resp.StatusCode, Streamed: true,
				Error: werr, Latency: time.Since(start),
			}
		}
		// PR-2 (2026-05-24): side-channel record of client-facing frames.
		// Runs AFTER the client write succeeds so the sink only sees bytes
		// the client actually got. Failure or panic in the sink must NOT
		// affect main delivery — wrapped in a defer/recover scope. PR-4
		// replaces this with formatter-aware classification (EmitX methods).
		// Keepalive frames are NOT mirrored — they are gateway-side
		// connection plumbing, not upstream content.
		mirrorFrameToSink(opts.Sink, event, rc.RequestID, rc.ClientRequestID, rc.KeyID)

		// OpenAI's [DONE] marker, once written and flushed to the client, seals
		// this attempt. Do not wait for the provider to also close its HTTP
		// body: some OpenAI-compatible upstreams keep the connection alive
		// briefly or surface request-context cancellation on the next Read.
		// Treating that transport cleanup signal as a fresh failure overwrote
		// normal_end and undercounted successful calls.
		//
		// This break is deliberately after the client write. A cancellation or
		// write error before the terminal frame reaches the client continues to
		// use the existing failure paths above.
		if sawDone {
			break forwardLoop
		}
	}

	switch {
	case parkedAfterFinish:
		// Bifrost #7108: finish_reason already delivered; upstream only
		// heartbeats. Client response is complete — meter via drain/tokenizer.
		rc.StreamEndReason = model.StreamEndParkedAfterFinish
		rc.MarkDisconnect("sse_parked_after_finish")
		if !trailingUsageSeen {
			slog.Warn("SSE parked after finish without provider usage; trying bounded network drain",
				"request_id", rc.RequestID,
				"provider_id", plan.ProviderID,
			)
			shortTailDrainBeforeCancel(streamConn, cancel, reader, parseChunk, rc, opts, &sawDone, &sawTerminal, terminator, plan.ProviderID, false)
		} else {
			cancel()
		}
	case idleFired.Load() && finishReasonSeen:
		// Idle after semantic finish ≡ parked (Bifrost ErrStreamIdleTimeout
		// + finishReason branch), not a mid-generation stall.
		rc.StreamEndReason = model.StreamEndParkedAfterFinish
		rc.MarkDisconnect("sse_parked_after_finish")
		if !trailingUsageSeen {
			shortTailDrainBeforeCancel(streamConn, cancel, reader, parseChunk, rc, opts, &sawDone, &sawTerminal, terminator, plan.ProviderID, false)
		} else {
			cancel()
		}
	case ttfbFired.Load():
		// 2026-10-15 early-flush: headers were committed at upstream 2xx, so
		// a TTFB fire can no longer produce the legacy 504 envelope — the
		// client holds a 200 SSE stream fed by keepalives. End it as a
		// classified truncation; try a bounded drain first in case the
		// first frame (and usage) arrives just as the watchdog fires.
		rc.StreamEndReason = model.StreamEndFirstTokenTimeout
		rc.MarkDisconnect("first_token_timeout")
		shortTailDrainBeforeCancel(streamConn, cancel, reader, parseChunk, rc, opts, &sawDone, &sawTerminal, terminator, plan.ProviderID, true)
	case idleFired.Load() || hardFired.Load():
		if idleFired.Load() {
			rc.StreamEndReason = model.StreamEndIdleTimeout
			rc.MarkDisconnect("sse_idle_timeout")
		} else {
			rc.StreamEndReason = model.StreamEndHardTimeout
			rc.MarkDisconnect("sse_stream_timeout")
		}
		// Network drain first (usage may still be in flight after idle), then
		// cancel. Budget = StreamUsageDrainMs; semaphore-capped for multi-pod.
		shortTailDrainBeforeCancel(streamConn, cancel, reader, parseChunk, rc, opts, &sawDone, &sawTerminal, terminator, plan.ProviderID, true)
	case errors.Is(requestCtx.Err(), context.Canceled) && !idleFired.Load() && !hardFired.Load():
		if model.GatewayDraining() {
			slog.Warn("SSE inbound request cancelled during gateway shutdown after metering",
				"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID)
		} else {
			slog.Info("SSE inbound cancelled; short-tail drain finished",
				"request_id", rc.RequestID,
				"client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID,
				"provider_id", plan.ProviderID,
				"token_source", rc.TokenSource,
				"tokens", fmt.Sprintf("%d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens),
				"terminal_frame_seen", rc.SSETerminalFrameSeen,
			)
		}
		return returnInboundGone()
	case bodyExhausted:
		observe.RecordStreamBodyExhausted(plan.ProviderID)
		// Bifrost StreamBodyExhausted: do not drain an already-consumed body
		// (unbounded drain can hang on keep-alive parked sockets).
		// Some OpenAI-compatible upstreams omit [DONE] after a complete usage
		// frame and just close. Seal metering authority on clean EOF so
		// finalizeOpenAIStreamUsageAuthority does not strip a real provider
		// claim (S4). Incomplete / early usage still fails acceptDrainedProviderUsage.
		if bindingspec.WireProfileForProtocol(upstreamProtocol) == bindingspec.OutboundOpenAI &&
			!rc.SSETerminalFrameSeen && acceptDrainedProviderUsage(rc) {
			rc.SSETerminalFrameSeen = true
			slog.Info("SSE sealed OpenAI metering on clean EOF without [DONE]",
				"request_id", rc.RequestID,
				"client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID,
				"provider_id", plan.ProviderID,
				"token_source", rc.TokenSource,
				"tokens", fmt.Sprintf("%d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens),
				"stream_end_reason", rc.StreamEndReason,
			)
		} else if bindingspec.WireProfileForProtocol(upstreamProtocol) == bindingspec.OutboundOpenAI &&
			!rc.SSETerminalFrameSeen && rc.TokenSource == "provider" {
			slog.Warn("SSE EOF with unconfirmed OpenAI provider usage (will finalize/estimate)",
				"request_id", rc.RequestID,
				"client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID,
				"provider_id", plan.ProviderID,
				"tokens", fmt.Sprintf("%d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens),
				"accept_drained", acceptDrainedProviderUsage(rc),
			)
		}
	case !sawDone && !sawTerminal && headersWritten:
		// Truncated without terminator — buffered leftovers only (conn may
		// already be dead; do not wait on the network).
		tryShortTailUsageDrain(reader, parseChunk, rc, opts, &sawDone, &sawTerminal, terminator, false, plan.ProviderID, cancel)
	}

	applyStreamedTokenFallback(rc)
	// M1: exit-path finalize + injections run while the keepalive goroutine is
	// still alive (stopKA closes via defer on return) — serialize all client
	// writes through clientWriteMu until then. defer-based unlock keeps the
	// mutex released even if a finalize/inject path panics.
	func() {
		clientWriteMu.Lock()
		defer clientWriteMu.Unlock()
		finalizeSSEStream()
		if !sawDone && usageInjector != nil {
			if err := usageInjector.InjectFinalUsageIfNeeded(); err != nil {
				slog.Warn("inject trailing final usage chunk failed",
					"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
					"key_id", rc.KeyID, "error", err)
			}
		}
		// PR-RM-C: hard guarantee a terminal response.completed for Compatible
		// /v1/responses streams. Sniff log 20260526T1044*: upstream emitted
		// Responses-style envelopes (response.created / output_text.delta) but
		// no response.completed, AND the usage-injection path also failed
		// (synthetic usage HasValues() = false when SSEOutputChars=0). Codex
		// looped on retry. Idempotent — the formatter's CompletedSent flag
		// suppresses if the inline-usage path already emitted.
		if completedInjector != nil {
			if err := completedInjector.InjectFinalCompletedIfNeeded(); err != nil {
				slog.Warn("inject trailing response.completed failed",
					"request_id", rc.RequestID, "client_request_id", rc.ClientRequestID,
					"key_id", rc.KeyID, "error", err)
			}
		}
	}()
	// M-7 (2026-05-23): EOF reached. Was the protocol's own end-of-stream
	// marker seen along the way?
	//   - OpenAI:           data: [DONE]
	//   - Anthropic:        event: message_stop
	//   - Gemini:           candidate with non-empty finishReason
	//   - Cohere V2:        event: message-end
	//   - OpenAI Responses: response.completed/.failed/.incomplete
	//
	// **Lenient policy** (aligns with LiteLLM / one-api / new-api /
	// BricksLLM OSS consensus — all 4 reference gateways treat
	// EOF-without-terminator as a normal end so customer SDKs don't
	// trip on real-world middleware that strips control frames):
	//   - Always return Success=true; client wire shape unchanged
	//   - Sticky observability marker on rc so SRE / UsageEvent /
	//     ErrorEvent / RequestEvent know whether the upstream actually
	//     emitted a terminator
	//   - X-Stream-Truncated HTTP/1.1 trailer for debug tooling when
	//     truncation detected (C3 trailer kept as opt-in signal)
	//
	// An earlier non-empty StreamEndReason (set by error / disconnect /
	// write-fail paths above) always wins — those are more specific.
	if rc.StreamEndReason == "" {
		if sawTerminal {
			rc.StreamEndReason = model.StreamEndNormal
		} else {
			// Truncation observed but not classified as failure. The
			// existing applyStreamedTokenFallback call earlier in this
			// function already set rc.DisconnectStage based on whether
			// any chars were received (stream_start / stream_mid), which
			// is the canonical signal the finalizer's stream_mid budget
			// rollback rule + ClassifyError.StreamMidAbort routing rely
			// on. We just need to label the reason here so dashboards
			// can grep on stream_end_reason="truncated".
			rc.StreamEndReason = model.StreamEndTruncated
			w.Header().Set(http.TrailerPrefix+"X-Stream-Truncated", "true")
		}
	}
	// PR-2 Hybrid: pre-PR-2 the final per-frame emit (carrying IsFinal=true
	// on [DONE] / message_stop) served as the de-facto terminal event.
	// Under hybrid per-frame emits become Append-only into rc.SSECapture, so
	// the aggregate never reaches the wire without an explicit terminal
	// drain here. Fired on every success-return path — earlier error /
	// disconnect paths above already invoked their own terminal emit.
	// per_frame mode leaves rc.SSECapture nil and the terminal call
	// produces a payload-less terminal marker, matching pre-PR-2 semantics
	// on the IsFinal frame.
	if opts.RawBodyCaptureEnabled {
		observe.EmitUpstreamResponseSSETerminalRawBody(opts.Emitter, rc, resp.StatusCode, resp.Header, rawFrameSeq, rc.StreamEndReason)
		if cw, ok := w.(interface{ EmitRawBodyTerminal(string) }); ok {
			cw.EmitRawBodyTerminal(rc.StreamEndReason)
		}
	}

	return &model.UpstreamResult{
		Success:    true,
		StatusCode: resp.StatusCode,
		Streamed:   true,
		Latency:    time.Since(start),
	}
}

func upstreamSSEFrameFinal(event []byte, rc *model.RequestContext) (bool, string) {
	if data, ok := extractSSEDataPayload(event); ok && bytes.Equal(data, []byte("[DONE]")) {
		return true, model.StreamEndNormal
	}
	if bytes.Contains(event, []byte("event: message_stop")) || bytes.Contains(event, []byte(`"type":"message_stop"`)) {
		return true, model.StreamEndNormal
	}
	if rc != nil && rc.StreamEndReason != "" && (bytes.Contains(event, []byte("[DONE]")) || bytes.Contains(event, []byte("message_stop"))) {
		return true, rc.StreamEndReason
	}
	return false, ""
}

var (
	errNoFlusher         = simpleError("response writer does not support Flush")
	errUpstreamHTTPError = simpleError("upstream HTTP error")
	errNoAdapter         = simpleError("no request adapter registered for provider")
)

// sseKeepaliveFrame is the SSE comment line injected during upstream
// silence. Per SSE spec, any line starting with ":" is a comment and is
// ignored by the EventSource API but still traverses every proxy / ALB /
// NAT on the wire — which is exactly what we need to keep their idle
// timers reset. Trailing "\n\n" terminates the event per SSE framing.
var sseKeepaliveFrame = []byte(": keepalive\n\n")

// startSSEKeepaliveLoop spawns a goroutine that injects SSE comment frames
// into the client connection during upstream silence. See the
// SSEKeepaliveIntervalMs doc on TransportOptions for the deployment
// rationale (P0-1, 2026-05-25).
//
// Contract:
//   - Caller MUST have already called writeClientHeaders() before invoking
//     this — otherwise the keepalive write would commit response headers
//     prematurely and forfeit the B-07 first-token-timeout 504 path.
//   - Caller passes a `stop` channel; closing it (via defer in Stream()) is
//     the canonical shutdown signal. ctx.Done() also stops the loop, so
//     normal cancellation propagates.
//   - All client writes are serialized through `mu`; the main loop holds
//     the same mutex for its real-frame writes. This is mandatory because
//     http.ResponseWriter is not safe for concurrent use.
//   - lastWriteNanos is the timestamp of the most recent successful client
//     write (real frame OR keepalive). The loop uses it to suppress
//     injection when real frames are flowing.
func startSSEKeepaliveLoop(
	ctx context.Context,
	stop <-chan struct{},
	w http.ResponseWriter,
	flusher http.Flusher,
	ctl *http.ResponseController,
	mu *sync.Mutex,
	lastWriteNanos *atomic.Int64,
	opts TransportOptions,
	requestID, clientRequestID string,
) {
	interval := time.Duration(opts.SSEKeepaliveIntervalMs) * time.Millisecond
	if interval <= 0 {
		return
	}
	// Check at 1/3 of the interval so a write that lands just after a tick
	// doesn't have to wait a full extra interval before the next check.
	// Floor at 25ms so tight test intervals stay responsive but a 15s
	// production interval doesn't burn a wakeup every 1ms.
	tickInterval := interval / 3
	if tickInterval < 25*time.Millisecond {
		tickInterval = 25 * time.Millisecond
	}
	writeTimeout := time.Duration(opts.SSEWriteTimeoutMs) * time.Millisecond
	go func() {
		ticker := time.NewTicker(tickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				// Fast pre-check outside the lock — the common case is "real
				// frame just flowed, nothing to do" and we want to avoid
				// contending with the main loop's hot write path.
				if now.UnixNano()-lastWriteNanos.Load() < int64(interval) {
					continue
				}
				// Defer-based unlock (closure) — a panic inside the keepalive
				// Write/Flush must not wedge the mutex for the rest of the
				// stream's client writes.
				skip, err := func() (skip bool, err error) {
					mu.Lock()
					defer mu.Unlock()
					// Re-check inside the lock to avoid TOCTOU: a real frame may
					// have been written between the pre-check and Lock().
					if time.Now().UnixNano()-lastWriteNanos.Load() < int64(interval) {
						return true, nil
					}
					_ = ctl.SetWriteDeadline(time.Now().Add(writeTimeout))
					_, err = w.Write(sseKeepaliveFrame)
					if err == nil {
						lastWriteNanos.Store(time.Now().UnixNano())
						flusher.Flush()
					}
					return false, err
				}()
				if skip {
					continue
				}
				if err != nil {
					// Client connection is gone. Do not log noisily — the
					// next real-frame write attempt (or upstream EOF) will
					// hit the canonical disconnect path with proper
					// classification and observability.
					// 2026-05-26: hot-path slog.Debug 关闭。
					// slog.Debug("SSE keepalive write failed; stopping injection",
					// 	"request_id", requestID, "client_request_id", clientRequestID, "error", err)
					return
				}
			}
		}
	}()
}

// mirrorFrameToSink (PR-2, 2026-05-24) side-channels each successfully-
// written client SSE frame into the streaming.StreamSink (typically
// MemorySink in PR-2). Hot-path constraints:
//   - MUST NOT block on anything; sink AppendFrame is in-memory only.
//   - MUST NOT propagate panic; sink failure is non-fatal to delivery.
//   - MUST NOT mutate the event bytes; sink does its own defensive copy.
//
// PR-4 replaces this with formatter-aware EmitX dispatch (FrameKind
// data / partial_error / done). For now every successful frame is
// classified as FrameKindData — accurate enough for byte-parity tests.
func mirrorFrameToSink(sink streaming.StreamSink, event []byte, requestID, clientRequestID, keyID string) {
	if sink == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			slog.Warn("streaming sink panicked; ignoring (side-channel)",
				"request_id", requestID, "client_request_id", clientRequestID,
				"key_id", keyID, "panic", r)
		}
	}()
	if _, err := sink.AppendFrame(context.Background(), streaming.FrameKindData, event); err != nil {
		slog.Warn("streaming sink AppendFrame failed (side-channel)",
			"request_id", requestID, "client_request_id", clientRequestID,
			"key_id", keyID, "error", err)
	}
}

func inboundGoneFailureLabels() (endReason, failStage, failType, failCode string) {
	if model.GatewayDraining() {
		return model.StreamEndServerShutdown, "runtime", "shutdown", "sse_server_shutdown"
	}
	return model.StreamEndClientDisconnect, "client", "disconnect", "sse_client_cancelled"
}

// applyStreamedTokenFallback estimates token counts when the provider didn't return
// a usage block or the stream was interrupted. Called on ALL Streamed=true return
// paths, because once the LLM accepts a request, at minimum input tokens are consumed.
//
// Estimation uses family-weighted local counting for text in hand
// (tokencount.Estimate / EstimateSampled) and byte/4 only for raw byte
// floors; TokenSource stays `estimated` either way. tiktoken was removed —
// OpenAI BPE tables do not support Chinese model families and must not be
// labeled as tokenizer-accurate for billing.
//
// Field-level provenance (2026-10-15): when Anthropic message_start has
// arrived but message_delta has not, real InputTokens are preserved with
// InputTokenSource=provider and only OutputTokens are estimated; input
// counted from the full request text is estimated_local. TokenSource
// remains the worst-case `estimated`, never `provider`.
func applyStreamedTokenFallback(rc *model.RequestContext) {
	if rc == nil {
		return
	}
	if rc.TotalTokens > 0 && (rc.TokenSource == "provider" || rc.TokenSource == "estimated") {
		return
	}
	providerSnapshot := rc.ProviderUsage
	if providerSnapshot == nil {
		providerSnapshot = rc.SSETerminalUsage
	}
	if providerSnapshot.IsCompleteAndValid() {
		// An explicit provider all-zero snapshot is a real NO_CHARGE usage
		// fact, not missing usage. TotalTokens alone cannot distinguish them.
		return
	}
	recordAnthropicFallbackUsageAnomaly(rc)
	if rc.DisconnectStage == "" {
		if rc.SSEOutputChars == 0 && len(rc.SSEOutputText) == 0 {
			rc.DisconnectStage = "stream_start" // headers received, no body data
		} else {
			rc.DisconnectStage = "stream_mid" // partial chunks received
		}
	}

	preservedInput := rc.InputTokens
	estModel := rc.Model
	if estModel == "" && rc.Std != nil {
		estModel = rc.Std.Model
	}

	if rc.InputTokens == 0 {
		inText := tokencount.StandardRequestText(rc.Std)
		images := tokencount.RequestImageTokens(estModel, rc.Std)
		if inText != "" {
			// Full request text in hand: family-weighted local count,
			// settleable independently of the output side (estimated_local).
			// Structural overhead (ChatML framing + per-image pricing) rides
			// along — new-api token_counter.go port, 2026-10-15.
			rc.InputTokens = tokencount.Estimate(estModel, inText)
			rc.InputTokens += tokencount.StructureOverload(estModel, rc.Std)
			rc.InputTokens += images
			rc.InputTokenSource = "estimated_local"
		}
		if rc.InputTokens == 0 && images > 0 {
			// Image-only prompt: never fall through to BodySize/4 — the
			// raw body is mostly base64 and would overcount by 10-100x.
			rc.InputTokens = tokencount.StructureOverload(estModel, rc.Std) + images
			rc.InputTokenSource = "estimated_local"
		}
		if rc.InputTokens == 0 && rc.BodySize > 0 {
			rc.InputTokens = tokencount.ByteEstimate(rc.BodySize)
			rc.InputTokenSource = "estimated"
		}
	} else if rc.InputTokenSource == "" && preservedInput > 0 {
		// Any InputTokens present before fallback came from a stream
		// parser (message_start, Gemini cumulative, OpenAI usage frame).
		// Do not require snapshot.InputTokens == preservedInput: Anthropic
		// cache hits store fresh-only on the snapshot and gross on rc, so
		// that equality 连坐-relabels real prompt as estimated.
		rc.InputTokenSource = "provider"
	}

	if rc.OutputTokens == 0 {
		// M3: the text sample is capped (64KiB) but SSEOutputChars is the
		// untruncated rune count — EstimateSampled extrapolates by rune ratio
		// so long streams do not settle at the sample's token count. The
		// result never drops below the legacy full-chars byte/4 floor: the
		// floor is exactly the pre-2026-10-15 estimator, so Latin prose keeps
		// the old conservative value while CJK-heavy output (where byte/4
		// badly undercounts) rises to the family-weighted figure.
		sample := string(rc.SSEOutputText)
		if sample != "" {
			estimated := tokencount.EstimateSampled(estModel, sample, rc.SSEOutputChars)
			fullChars := rc.SSEOutputChars
			if len(rc.SSEOutputText) > fullChars {
				fullChars = len(rc.SSEOutputText)
			}
			if floor := tokencount.ByteEstimate(fullChars); estimated < floor {
				estimated = floor
			}
			rc.OutputTokens = estimated
			rc.OutputTokenSource = "estimated"
			// new-api port (2026-10-15): +7 tokens per streamed tool call —
			// arguments text is inside the sample already; this is the
			// per-call framing (name/index) the text estimate cannot see.
			rc.OutputTokens += tokencount.ToolCallOverhead(rc.SSEToolCallCount)
		} else if rc.SSEOutputChars > 0 {
			rc.OutputTokens = tokencount.ByteEstimate(rc.SSEOutputChars)
			rc.OutputTokenSource = "estimated"
			rc.OutputTokens += tokencount.ToolCallOverhead(rc.SSEToolCallCount)
		} else if rc.SSEToolCallCount > 0 {
			// Tool-call-only stream (no text sample): framing cost alone.
			rc.OutputTokens = tokencount.ToolCallOverhead(rc.SSEToolCallCount)
			rc.OutputTokenSource = "estimated"
		}
	}

	if rc.InputTokens < 1 && (rc.OutputTokens > 0 || rc.SSEOutputChars > 0 || len(rc.SSEOutputText) > 0 || rc.BodySize > 0 || rc.Std != nil) {
		rc.InputTokens = 1
		if rc.InputTokenSource == "" {
			rc.InputTokenSource = "estimated"
		}
	}

	if rc.InputTokens > 0 || rc.OutputTokens > 0 {
		total, ok := checkedTokenSum(rc.InputTokens, rc.OutputTokens)
		if !ok {
			if rc.SSEInvalidCoreUsageFields&anthropicInvalidAggregate == 0 {
				observe.RecordSSEUsageMergeAnomaly(rc, "total_tokens", "invalid_value",
					rc.TotalTokens, math.MaxInt, rc.TotalTokens)
			}
			rc.SSEInvalidCoreUsageFields |= anthropicInvalidAggregate
			rc.TotalTokens = 0
			return
		}
		rc.TotalTokens = total
		rc.TokenSource = "estimated"
		slog.Warn("SSE streamed token fallback applied",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"provider_id", rc.ProviderID,
			"token_source", rc.TokenSource,
			"tokens", fmt.Sprintf("%d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens),
			"stream_end_reason", rc.StreamEndReason,
			"disconnect_stage", rc.DisconnectStage,
			"terminal_frame_seen", rc.SSETerminalFrameSeen,
			"sse_output_chars", rc.SSEOutputChars,
		)
	}
}

// logStreamMeteringOutcome emits a single end-of-stream metering breadcrumb.
// Warn on estimate / recon paths; Info when provider was recovered after a
// non-normal end (idle/parked/truncated/client disconnect).
func logStreamMeteringOutcome(rc *model.RequestContext, providerID, upstreamProtocol string) {
	if rc == nil || !rc.Stream {
		return
	}
	attrs := []any{
		"request_id", rc.RequestID,
		"client_request_id", rc.ClientRequestID,
		"key_id", rc.KeyID,
		"provider_id", providerID,
		"upstream_protocol", upstreamProtocol,
		"token_source", rc.TokenSource,
		"tokens", fmt.Sprintf("%d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens),
		"stream_end_reason", rc.StreamEndReason,
		"disconnect_stage", rc.DisconnectStage,
		"terminal_frame_seen", rc.SSETerminalFrameSeen,
		"status_code", rc.StatusCode,
	}
	switch rc.TokenSource {
	case "provider":
		switch rc.StreamEndReason {
		case model.StreamEndNormal, "":
			// Happy path — avoid per-request Info noise in production.
			return
		default:
			slog.Info("SSE stream metering settled as provider after non-normal end", attrs...)
		}
	case "estimated", "estimated_tokenizer":
		slog.Warn("SSE stream metering fell back to estimate", attrs...)
	default:
		if rc.TokenSource == "" && (rc.InputTokens > 0 || rc.OutputTokens > 0 || rc.SSEOutputChars > 0) {
			slog.Warn("SSE stream metering missing token_source after stream", attrs...)
		}
	}
}

func recordAnthropicFallbackUsageAnomaly(rc *model.RequestContext) {
	if rc == nil || anthropicUsageProtocol(rc) != bindingspec.OutboundAnthropic {
		return
	}
	// message_stop is parsed before the EOF fallback and already records a
	// precise missing/partial reason. Avoid counting that same request twice.
	if rc.SSETerminalFrameSeen {
		return
	}
	if rc.SSETerminalUsage != nil && rc.SSETerminalUsage.ProviderUsageComplete {
		return
	}
	// Without message_stop the stream is disconnected/truncated regardless
	// of whether one or more incomplete message_delta usage snapshots were
	// observed. Reserve missing/partial for a normal logical stop.
	observe.RecordSSEUsageMergeAnomaly(rc, "total_tokens", "terminal_usage_disconnected",
		rc.TotalTokens, 0, rc.TotalTokens)
}

func anthropicUsageProtocol(rc *model.RequestContext) string {
	if rc == nil {
		return ""
	}
	if rc.ExecutedOutboundProtocol != "" {
		return rc.ExecutedOutboundProtocol
	}
	if rc.UpstreamProtocol != "" {
		return rc.UpstreamProtocol
	}
	if rc.SSETerminalUsage != nil {
		return rc.SSETerminalUsage.OutboundProtocol
	}
	return ""
}

// deltaTextLen extracts the text content rune count from an SSE delta chunk.
// Used to accumulate rc.SSEOutputChars for fallback token estimation.
// Returns rune count (correct for CJK), not byte count.
func deltaTextLen(data []byte) int {
	// OpenAI: {"choices":[{"delta":{"content":"..."}}]}
	var openai struct {
		Choices []struct {
			Delta struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &openai); err == nil && len(openai.Choices) > 0 {
		total := 0
		for _, c := range openai.Choices {
			total += utf8.RuneCountInString(c.Delta.Content)
			total += utf8.RuneCountInString(c.Delta.ReasoningContent)
		}
		return total
	}

	// Anthropic: {"type":"content_block_delta","delta":{"type":"text_delta","text":"..."}}
	var anthropic struct {
		Delta struct {
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"delta"`
	}
	if err := json.Unmarshal(data, &anthropic); err == nil {
		total := utf8.RuneCountInString(anthropic.Delta.Text)
		total += utf8.RuneCountInString(anthropic.Delta.Thinking)
		if total > 0 {
			return total
		}
	}

	// Gemini: {"candidates":[{"content":{"parts":[{"text":"..."}]}}]}
	var gemini struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(data, &gemini); err == nil && len(gemini.Candidates) > 0 {
		total := 0
		for _, p := range gemini.Candidates[0].Content.Parts {
			total += utf8.RuneCountInString(p.Text)
		}
		return total
	}

	return 0
}

// extractFinishReason extracts the model's stop reason from an SSE data chunk.
// Supports OpenAI (finish_reason field) and Anthropic (stop_reason in delta).
func extractFinishReason(data []byte, rc *model.RequestContext) {
	if rc.FinishReason != "" {
		return // already set
	}
	var chunk struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		// Anthropic message_delta
		Delta struct {
			StopReason string `json:"stop_reason"`
		} `json:"delta"`
		Candidates []struct {
			Content struct {
				Parts []struct {
					FunctionCall *struct {
						Name string `json:"name"`
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(data, &chunk); err != nil {
		return
	}
	for _, c := range chunk.Choices {
		if c.FinishReason != "" && c.FinishReason != "null" {
			rc.FinishReason = c.FinishReason
			return
		}
	}
	if chunk.Delta.StopReason != "" {
		switch chunk.Delta.StopReason {
		case "end_turn":
			rc.FinishReason = "stop"
		case "max_tokens":
			rc.FinishReason = "length"
		case "tool_use":
			rc.FinishReason = "tool_calls"
		default:
			rc.FinishReason = chunk.Delta.StopReason
		}
		return
	}
	for _, candidate := range chunk.Candidates {
		if candidate.FinishReason != "" {
			hasFunctionCall := false
			for _, part := range candidate.Content.Parts {
				if part.FunctionCall != nil {
					hasFunctionCall = true
					break
				}
			}
			if hasFunctionCall && candidate.FinishReason == "STOP" {
				rc.FinishReason = "tool_calls"
				return
			}
			switch candidate.FinishReason {
			case "STOP":
				rc.FinishReason = "stop"
			case "MAX_TOKENS":
				rc.FinishReason = "length"
			case "FUNCTION_CALL":
				rc.FinishReason = "tool_calls"
			case "MALFORMED_FUNCTION_CALL":
				rc.FinishReason = "malformed_function_call"
			default:
				rc.FinishReason = candidate.FinishReason
			}
			return
		}
	}
}

type simpleError string

func (e simpleError) Error() string { return string(e) }
