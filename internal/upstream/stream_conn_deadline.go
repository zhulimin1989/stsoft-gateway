package upstream

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// streamConnHolder captures the upstream TCP connection for a single Stream
// attempt so idle/hard fuses can unblock a stuck body Read via
// SetReadDeadline WITHOUT cancelling the request context. That keeps the
// HTTP response body alive long enough for a bounded short-tail usage drain
// (StreamUsageDrainMs) — critical for multi-pod K8s: drain is wall-clock
// capped + semaphore-limited, then cancel() always runs to release the conn.
type streamConnHolder struct {
	mu sync.Mutex
	c  net.Conn
}

func (h *streamConnHolder) set(c net.Conn) {
	if h == nil || c == nil {
		return
	}
	h.mu.Lock()
	h.c = c
	h.mu.Unlock()
}

// setReadDeadline returns false when no conn is available (caller should
// fall back to context cancel to unblock the forward loop).
func (h *streamConnHolder) setReadDeadline(t time.Time) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	c := h.c
	h.mu.Unlock()
	if c == nil {
		return false
	}
	return c.SetReadDeadline(t) == nil
}

func (h *streamConnHolder) clearReadDeadline() {
	_ = h.setReadDeadline(time.Time{})
}

// withStreamConnCapture composes httptrace.GotConn onto req so Stream can
// deadline the body read independently of ctx cancel.
//
// H1: HTTP/2 conns are deliberately NOT captured. h2 multiplexes every
// concurrent stream over one shared conn whose readLoop blocks on a single
// Read; arming a read deadline there wakes the loop with a timeout and kills
// ALL streams on that connection — sibling requests that never touched the
// drain path. (x/net/http2 traceGotConn hands out the underlying cc.tconn.)
// On h2 the unblock falls back to ctx cancel + the drain's wall-clock budget.
//
// Known edge (backlog, not reachable today): h2c — plaintext HTTP/2 without
// ALPN — is detected via ConnectionState().NegotiatedProtocol, which only
// exists on *tls.Conn. A future h2c deployment (custom DialTLS/AllowHTTP)
// would hand us a plain conn, the assertion below would fail, and the shared
// conn would be held (deadline collateral damage back). If h2c is ever
// enabled, key the capture off the negotiated protocol reported by the
// transport instead.
func withStreamConnCapture(req *http.Request, h *streamConnHolder) *http.Request {
	if req == nil || h == nil {
		return req
	}
	return req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			// Interface assertion instead of *tls.Conn so tests can fake it;
			// *tls.Conn satisfies the same shape at runtime.
			if cs, ok := info.Conn.(interface{ ConnectionState() tls.ConnectionState }); ok &&
				cs.ConnectionState().NegotiatedProtocol == "h2" {
				return
			}
			h.set(info.Conn)
		},
	}))
}

// armDrainReadDeadline extends the conn read deadline to cover the short-tail
// drain budget. Returns whether network drain is viable (conn present).
func armDrainReadDeadline(h *streamConnHolder, drainMs int) bool {
	if drainMs <= 0 {
		return false
	}
	// Small slack so the last bounded read inside drain can finish.
	budget := time.Duration(drainMs)*time.Millisecond + 100*time.Millisecond
	return h.setReadDeadline(time.Now().Add(budget))
}

// shortTailDrainBeforeCancel runs a bounded short-tail usage drain, then
// always cancel() so multi-pod gateways never leak upstream connections.
//
// When preferNetwork is true and a conn was captured, the drain may read the
// live body for at most StreamUsageDrainMs (also semaphore-capped). Otherwise
// only bufio leftovers are consumed. cancel is invoked even when drain is
// skipped/disabled — callers rely on this to release the attempt promptly.
func shortTailDrainBeforeCancel(
	holder *streamConnHolder,
	cancel context.CancelFunc,
	reader *bufio.Reader,
	parseChunk func([]byte, *model.RequestContext) int,
	rc *model.RequestContext,
	opts TransportOptions,
	sawDone *bool,
	sawTerminal *bool,
	terminator interface{ IsTerminalFrame([]byte) bool },
	providerID string,
	preferNetwork bool,
) {
	allowNetwork := preferNetwork && opts.StreamUsageDrainMs > 0
	beforeSource, beforeIn, beforeOut, beforeTotal := "", 0, 0, 0
	if rc != nil {
		beforeSource, beforeIn, beforeOut, beforeTotal = rc.TokenSource, rc.InputTokens, rc.OutputTokens, rc.TotalTokens
	}
	if allowNetwork {
		// Best-effort: extend conn deadline when captured. Network drain still
		// proceeds via readSSEEventBounded wall clock when no conn is held.
		_ = armDrainReadDeadline(holder, opts.StreamUsageDrainMs)
	}
	result := tryShortTailUsageDrain(reader, parseChunk, rc, opts, sawDone, sawTerminal, terminator, allowNetwork, providerID, cancel)
	afterSource, afterIn, afterOut, afterTotal, terminal := "", 0, 0, 0, false
	endReason := ""
	reqID, clientReqID, keyID := "", "", ""
	if rc != nil {
		afterSource, afterIn, afterOut, afterTotal = rc.TokenSource, rc.InputTokens, rc.OutputTokens, rc.TotalTokens
		terminal = rc.SSETerminalFrameSeen
		endReason = rc.StreamEndReason
		reqID, clientReqID, keyID = rc.RequestID, rc.ClientRequestID, rc.KeyID
	}
	slog.Info("SSE short-tail drain before cancel finished",
		"request_id", reqID,
		"client_request_id", clientReqID,
		"key_id", keyID,
		"provider_id", providerID,
		"prefer_network", preferNetwork,
		"allow_network", allowNetwork,
		"drain_ms", opts.StreamUsageDrainMs,
		"drain_result", string(result),
		"stream_end_reason", endReason,
		"before_token_source", beforeSource,
		"before_tokens", fmt.Sprintf("%d/%d/%d", beforeIn, beforeOut, beforeTotal),
		"after_token_source", afterSource,
		"after_tokens", fmt.Sprintf("%d/%d/%d", afterIn, afterOut, afterTotal),
		"terminal_frame_seen", terminal,
	)
	if cancel != nil {
		cancel()
	}
	holder.clearReadDeadline()
}

// scheduleBoundedUpstreamCancel delays cancel by drainMs so metering-only
// forward can still observe trailing usage. drainMs<=0 cancels immediately
// (fail-closed for hang safety when drain is disabled).
func scheduleBoundedUpstreamCancel(cancel context.CancelFunc, drainMs int, rc *model.RequestContext, providerID, fuse string) {
	if cancel == nil {
		return
	}
	reqID, clientReqID, keyID := "", "", ""
	if rc != nil {
		reqID, clientReqID, keyID = rc.RequestID, rc.ClientRequestID, rc.KeyID
	}
	if drainMs <= 0 {
		slog.Info("SSE upstream cancel immediate (drain disabled)",
			"request_id", reqID,
			"client_request_id", clientReqID,
			"key_id", keyID,
			"provider_id", providerID,
			"fuse", fuse,
			"drain_ms", drainMs,
		)
		cancel()
		return
	}
	slog.Info("SSE upstream cancel scheduled after drain budget",
		"request_id", reqID,
		"client_request_id", clientReqID,
		"key_id", keyID,
		"provider_id", providerID,
		"fuse", fuse,
		"drain_ms", drainMs,
	)
	safeAfterFunc(time.Duration(drainMs)*time.Millisecond, cancel)
}

// safeAfterFunc is time.AfterFunc with recover so a panicking timer
// callback cannot crash the process (Bifrost CloseWithError / AfterFunc
// recover). context.CancelFunc is already idempotent.
func safeAfterFunc(d time.Duration, fn func()) *time.Timer {
	if fn == nil {
		return nil
	}
	return time.AfterFunc(d, func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("timer callback panic recovered", "panic", r)
			}
		}()
		fn()
	})
}

func stopTimer(t *time.Timer) {
	if t != nil {
		t.Stop()
	}
}
