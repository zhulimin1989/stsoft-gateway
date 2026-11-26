package upstream

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math/rand"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// errSSEBoundedReadNeedsUnblock is returned when a wall-clock bounded
// SSE read is requested without a callback that can unblock the underlying
// Read. Timeout cannot return otherwise — the goroutine hangs on the body.
var errSSEBoundedReadNeedsUnblock = errors.New("sse bounded read requires unblock callback")

// Package-level short-tail drain gate. Sized by StreamUsageDrainMaxConcurrent
// (default 64). Drains are synchronous inside Stream(), so graceful shutdown
// that waits for SSE active count already covers them; the WaitGroup is an
// extra barrier for shutdownDeps.waitUsageDrain.
var (
	streamUsageDrainSem      atomic.Pointer[chan struct{}]
	streamUsageDrainWG       sync.WaitGroup
	streamUsageDrainMu       sync.Mutex
	streamUsageDrainShutdown sync.Mutex
	streamUsageDrainWaiting  bool
)

func resizeStreamUsageDrainSem(maxConcurrent int) {
	streamUsageDrainMu.Lock()
	defer streamUsageDrainMu.Unlock()
	if maxConcurrent <= 0 {
		streamUsageDrainSem.Store(nil)
		return
	}
	cur := streamUsageDrainSem.Load()
	if cur != nil && cap(*cur) == maxConcurrent {
		return
	}
	sem := make(chan struct{}, maxConcurrent)
	streamUsageDrainSem.Store(&sem)
}

// acquiredDrainSlot holds the semaphore channel the caller acquired so
// release hits the same buffer even if resizeStreamUsageDrainSem swapped
// the atomic pointer mid-flight.
type acquiredDrainSlot struct {
	sem chan struct{}
}

func tryAcquireStreamUsageDrain() *acquiredDrainSlot {
	p := streamUsageDrainSem.Load()
	if p == nil {
		return nil
	}
	sem := *p
	// Add under the shutdown mutex so WaitStreamUsageDrains cannot observe
	// counter==0 between a successful acquire and Add (N2).
	streamUsageDrainShutdown.Lock()
	if streamUsageDrainWaiting {
		streamUsageDrainShutdown.Unlock()
		return nil
	}
	select {
	case sem <- struct{}{}:
		streamUsageDrainWG.Add(1)
		streamUsageDrainShutdown.Unlock()
		return &acquiredDrainSlot{sem: sem}
	default:
		streamUsageDrainShutdown.Unlock()
		return nil
	}
}

func (s *acquiredDrainSlot) release() {
	if s == nil || s.sem == nil {
		return
	}
	select {
	case <-s.sem:
	default:
	}
	streamUsageDrainWG.Done()
}

// WaitStreamUsageDrains blocks until in-flight short-tail drains finish or
// ctx is done. Used by graceful shutdown as a belt-and-suspenders barrier.
func WaitStreamUsageDrains(ctx context.Context) {
	streamUsageDrainShutdown.Lock()
	streamUsageDrainWaiting = true
	streamUsageDrainShutdown.Unlock()
	defer func() {
		streamUsageDrainShutdown.Lock()
		streamUsageDrainWaiting = false
		streamUsageDrainShutdown.Unlock()
	}()

	done := make(chan struct{})
	go func() {
		streamUsageDrainWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// isSSEBusinessEvent reports whether an SSE event should reset the stream
// idle watchdog. Comment-only frames (": keepalive") and ping/heartbeat
// event names do not count — they are connection plumbing, not upstream
// generation progress.
func isSSEBusinessEvent(event []byte) bool {
	if len(event) == 0 {
		return false
	}
	eventName := ""
	hasData := false
	for _, line := range bytes.Split(event, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if len(line) == 0 || line[0] == ':' {
			continue
		}
		if bytes.HasPrefix(line, []byte("event:")) {
			eventName = string(bytes.TrimSpace(line[len("event:"):]))
			continue
		}
		if bytes.HasPrefix(line, []byte("data:")) {
			hasData = true
		}
	}
	switch eventName {
	case "ping", "heartbeat", "keepalive":
		return false
	}
	return hasData || eventName != ""
}

// isSSECommentOnlyEvent reports whether every non-empty line is an SSE comment
// (": ..."). Bifrost ends post-finish parked streams after two such heartbeats
// (maximhq/bifrost SSEEndOnCommentAfterFinish) so trailing usage waits stay bounded.
func isSSECommentOnlyEvent(event []byte) bool {
	if len(event) == 0 {
		return false
	}
	sawComment := false
	for _, line := range bytes.Split(event, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if len(line) == 0 {
			continue
		}
		if line[0] == ':' {
			sawComment = true
			continue
		}
		return false
	}
	return sawComment
}

// postFinishCommentAbortThreshold matches Bifrost's defaultSSEDataReader:
// two heartbeats after finish_reason mean the upstream is only holding the
// socket open; a single keepalive that straddles the trailing usage chunk
// must not end the wait early.
const postFinishCommentAbortThreshold = 2

func providerUsageComplete(rc *model.RequestContext) bool {
	if rc == nil {
		return false
	}
	snap := rc.ProviderUsage
	if snap == nil {
		snap = rc.SSETerminalUsage
	}
	return snap.IsCompleteAndValid() && rc.TokenSource == "provider"
}

func streamNeedsUsageDrain(rc *model.RequestContext) bool {
	if rc == nil {
		return false
	}
	// P1-a: on the OpenAI wire the [DONE] terminator is the finalize-time
	// authority confirmation (finalizeOpenAIStreamUsageAuthority strips an
	// unsealed provider claim). A complete snapshot without it is NOT yet
	// sealed — a buffered drain may still find [DONE], so do not skip.
	// Other wires seal authority with the snapshot itself (Gemini cumulative
	// usageMetadata / Responses response.completed / Anthropic message_delta).
	openAIWireMissingTerminal := openAIWireMissingTerminalConfirm(rc)
	if rc.TokenSource == "provider" && !openAIWireMissingTerminal {
		snap := rc.ProviderUsage
		if snap == nil {
			snap = rc.SSETerminalUsage
		}
		if snap.IsCompleteAndValid() {
			return false
		}
	}
	if rc.TotalTokens > 0 && rc.TokenSource == "provider" && !openAIWireMissingTerminal {
		return false
	}
	// Only worth draining when the upstream already produced billable work.
	return rc.SSEOutputChars > 0 || len(rc.SSEOutputText) > 0 || rc.InputTokens > 0 ||
		rc.TTFBMs > 0 || rc.SSETerminalFrameSeen
}

// openAIWireMissingTerminalConfirm reports whether this request ran on the
// OpenAI wire and the [DONE] terminator has not been seen — finalize-time
// provider authority confirmation is still outstanding (P1).
func openAIWireMissingTerminalConfirm(rc *model.RequestContext) bool {
	return rc != nil && rc.ExecutedOutboundProtocol != "" &&
		bindingspec.WireProfileForProtocol(rc.ExecutedOutboundProtocol) == bindingspec.OutboundOpenAI &&
		!rc.SSETerminalFrameSeen
}

func acceptDrainedProviderUsage(rc *model.RequestContext) bool {
	if rc == nil {
		return false
	}
	snap := rc.ProviderUsage
	if snap == nil {
		snap = rc.SSETerminalUsage
	}
	if !snap.IsCompleteAndValid() {
		return false
	}
	if rc.InputTokens < 0 || rc.OutputTokens < 0 || rc.TotalTokens < 0 {
		return false
	}
	// Reject absurd output relative to observed streamed text when we have
	// a non-trivial text sample (chars/4 is a loose ceiling ×8 for
	// tokenizer variance + reasoning). Missing text skips this check.
	if rc.SSEOutputChars > 64 && rc.OutputTokens > 0 {
		looseCap := (rc.SSEOutputChars / 2) + 256
		if looseCap < 256 {
			looseCap = 256
		}
		if rc.OutputTokens > looseCap*8 {
			return false
		}
	}
	return rc.TokenSource == "provider" && rc.TotalTokens >= 0
}

type streamUsageDrainResult string

const (
	drainResultRecovered        streamUsageDrainResult = "recovered"
	drainResultMissed           streamUsageDrainResult = "missed"
	drainResultSkippedBusy      streamUsageDrainResult = "skipped_busy"
	drainResultSkippedDisabled  streamUsageDrainResult = "skipped_disabled"
	drainResultSkippedUnneeded  streamUsageDrainResult = "skipped_unneeded"
	drainResultSkippedExhausted streamUsageDrainResult = "skipped_exhausted"
	drainResultSkippedParked    streamUsageDrainResult = "skipped_parked"
	drainResultRejectedInvalid  streamUsageDrainResult = "rejected_invalid"
	// P1-c: usage recovered on the OpenAI wire but the [DONE] terminator never
	// arrived — finalize will still downgrade to settleable estimation, so the
	// drain must not count it as a plain recovered.
	drainResultRecoveredUnconfirmed streamUsageDrainResult = "recovered_unconfirmed"
)

// tryShortTailUsageDrain reads remaining SSE frames without forwarding them
// to the client, applying parseChunk so a trailing usage frame can upgrade
// TokenSource to provider. allowNetwork=false only consumes bufio leftovers
// (post-cancel); allowNetwork=true keeps reading until drain budget expires.
func tryShortTailUsageDrain(
	reader *bufio.Reader,
	parseChunk func([]byte, *model.RequestContext) int,
	rc *model.RequestContext,
	opts TransportOptions,
	sawDone *bool,
	sawTerminal *bool,
	terminator interface{ IsTerminalFrame([]byte) bool },
	allowNetwork bool,
	providerID string,
	unblock func(),
) streamUsageDrainResult {
	if opts.StreamUsageDrainMs <= 0 {
		observe.RecordStreamUsageDrain(providerID, string(drainResultSkippedDisabled))
		return drainResultSkippedDisabled
	}
	if !streamNeedsUsageDrain(rc) {
		observe.RecordStreamUsageDrain(providerID, string(drainResultSkippedUnneeded))
		return drainResultSkippedUnneeded
	}
	// Parked sockets only hold heartbeats. Network drain cannot invent
	// usage and can pin the drain semaphore. Consume leftover bufio
	// frames only — do not use Buffered()==0 as a general "empty body"
	// signal: a fresh bufio.Reader over a bytes.Reader reports 0 until
	// the first Peek/Read even when the underlying reader has data.
	if rc != nil && rc.StreamEndReason == model.StreamEndParkedAfterFinish {
		allowNetwork = false
		if reader == nil || reader.Buffered() == 0 {
			observe.RecordStreamUsageDrain(providerID, string(drainResultSkippedParked))
			return drainResultSkippedParked
		}
	}
	slot := tryAcquireStreamUsageDrain()
	if slot == nil {
		observe.RecordStreamUsageDrain(providerID, string(drainResultSkippedBusy))
		return drainResultSkippedBusy
	}
	defer slot.release()

	drainBudget := jitteredDrainBudget(opts.StreamUsageDrainMs)
	deadline := time.Now().Add(drainBudget)
	slog.Info("SSE short-tail usage drain started",
		"request_id", rc.RequestID,
		"provider_id", providerID,
		"drain_ms", opts.StreamUsageDrainMs,
		"drain_budget_ms", drainBudget.Milliseconds(),
		"allow_network", allowNetwork,
		"buffered", reader.Buffered(),
	)

	recovered := false
	for time.Now().Before(deadline) {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		// Wall-clock budget must bound the Read itself: parked keep-alive
		// sockets block forever inside readSSEEvent, and checking the deadline
		// only between iterations cannot interrupt a stuck Read (Bifrost
		// abandons instead; we race the read against the remaining budget).
		event, err := readSSEEventBounded(reader, opts.SSEMaxEventBytes, remaining, unblock)
		if err != nil {
			if errors.Is(err, errSSEBoundedReadNeedsUnblock) {
				// Programmer error, not a network condition: without an unblock
				// callback a parked socket would hang the drain goroutine for the
				// full budget. Fail loudly — a silent break here would look
				// exactly like "upstream had nothing more to send".
				slog.Error("SSE usage drain lost unblock callback; aborting network drain",
					"request_id", rc.RequestID,
					"client_request_id", rc.ClientRequestID,
					"key_id", rc.KeyID,
					"provider_id", providerID,
				)
			}
			break
		}
		if terminator != nil && terminator.IsTerminalFrame(event) {
			if sawTerminal != nil {
				*sawTerminal = true
			}
		}
		if data, ok := extractSSEDataPayload(event); ok {
			if bytes.Equal(data, []byte("[DONE]")) {
				// Metering authority only: do NOT set *sawDone. The client never
				// received this frame; leaving sawDone false lets
				// InjectFinalUsageIfNeeded still emit trailing usage/[DONE]
				// on the client wire after drain returns (L1).
				_ = sawDone
				rc.SSETerminalFrameSeen = true
				// Keep idle/hard/truncated end reasons — drain recovers
				// metering, not the causal classification of why forward stopped.
				if rc.StreamEndReason == "" {
					rc.StreamEndReason = model.StreamEndNormal
				}
			} else {
				rc.SSEOutputChars += parseChunk(data, rc)
			}
		}
		if acceptDrainedProviderUsage(rc) {
			recovered = true
			// Keep scanning buffered frames for [DONE]/protocol terminal so
			// finalizeOpenAIStreamUsageAuthority can retain provider authority
			// (H2). Do not return early — usage and [DONE] often arrive as
			// consecutive buffered frames.
		}
		// Buffered-only drains: once the bufio buffer is empty after a
		// successful pull, further Reads would block on the (often cancelled
		// or parked) body. Stop rather than waiting out the wall clock.
		if !allowNetwork && reader.Buffered() == 0 {
			break
		}
		// After recovery + terminal seal, nothing left to gain from more reads.
		if recovered && rc.SSETerminalFrameSeen {
			break
		}
	}
	if recovered {
		if openAIWireMissingTerminalConfirm(rc) {
			// P1-c: usage recovered but the [DONE] terminator never arrived —
			// finalize will still downgrade to settleable estimation. Report it
			// distinctly so the recovered metric does not overstate sealing.
			observe.RecordStreamUsageDrain(providerID, string(drainResultRecoveredUnconfirmed))
			slog.Info("SSE short-tail usage drain recovered usage without [DONE]; finalize will downgrade",
				"request_id", rc.RequestID,
				"provider_id", providerID,
				"input_tokens", rc.InputTokens,
				"output_tokens", rc.OutputTokens,
			)
			return drainResultRecoveredUnconfirmed
		}
		observe.RecordStreamUsageDrain(providerID, string(drainResultRecovered))
		slog.Info("SSE short-tail usage drain recovered provider usage",
			"request_id", rc.RequestID,
			"provider_id", providerID,
			"input_tokens", rc.InputTokens,
			"output_tokens", rc.OutputTokens,
			"terminal_seen", rc.SSETerminalFrameSeen,
		)
		return drainResultRecovered
	}

	if rc.TokenSource == "provider" && !acceptDrainedProviderUsage(rc) {
		// Dirty / incomplete / loose-cap-rejected claim — strip AND invalidate
		// the still-complete snapshot so applyStreamedTokenFallback can run
		// (N1: otherwise IsCompleteAndValid early-returns with TotalTokens=0).
		stripRejectedDrainedProviderUsage(rc, "drain_rejected_invalid")
		observe.RecordStreamUsageDrain(providerID, string(drainResultRejectedInvalid))
		return drainResultRejectedInvalid
	}
	observe.RecordStreamUsageDrain(providerID, string(drainResultMissed))
	return drainResultMissed
}

// stripRejectedDrainedProviderUsage clears a provider claim that drain could
// not accept, and invalidates ProviderUsage / SSETerminalUsage so fallback
// estimation is not blocked by a still-complete snapshot (N1).
func stripRejectedDrainedProviderUsage(rc *model.RequestContext, reason string) {
	if rc == nil {
		return
	}
	rc.TokenSource = ""
	rc.OutputTokenSource = ""
	rc.TotalTokens = 0
	// Drop output so tokenizer/chars fallback can replace an absurd or
	// incomplete claim; keep InputTokens when present (usually trustworthy).
	rc.OutputTokens = 0
	if rc.InputTokens > 0 {
		rc.InputTokenSource = "provider"
	}
	if rc.ProviderUsage != nil {
		rc.ProviderUsage.ProviderUsageComplete = false
		if rc.ProviderUsage.InvalidReason == "" {
			rc.ProviderUsage.InvalidReason = reason
		}
	}
	if rc.SSETerminalUsage != nil {
		rc.SSETerminalUsage.ProviderUsageComplete = false
		if rc.SSETerminalUsage.InvalidReason == "" {
			rc.SSETerminalUsage.InvalidReason = reason
		}
	}
}

// readSSEEventBounded bounds a single SSE read with a wall-clock budget
// without spawning a per-event goroutine (Bifrost IdleTimeoutReader).
// On timeout it calls unblock (typically request cancel / body close) so
// the synchronous Read returns; callers must supply unblock whenever the
// underlying body can block. Partial events already in bufio still need
// this because the remainder of the event lives on the body (L2).
func readSSEEventBounded(reader *bufio.Reader, maxBytes int, budget time.Duration, unblock func()) ([]byte, error) {
	if budget <= 0 {
		return nil, context.DeadlineExceeded
	}
	if unblock == nil {
		return nil, errSSEBoundedReadNeedsUnblock
	}
	var timedOut atomic.Bool
	timer := safeAfterFunc(budget, func() {
		timedOut.Store(true)
		unblock()
	})
	defer stopTimer(timer)
	ev, err := readSSEEvent(reader, maxBytes)
	if ev != nil {
		return ev, err
	}
	if timedOut.Load() {
		return nil, context.DeadlineExceeded
	}
	return nil, err
}

// jitteredDrainBudget shortens the configured drain window by 0–20% so
// concurrent hard-fuse waves do not all hit the semaphore in the same
// millisecond. The cancel/deadline arm still uses the full configured ms.
func jitteredDrainBudget(drainMs int) time.Duration {
	if drainMs <= 0 {
		return 0
	}
	scale := 0.8 + rand.Float64()*0.2
	ms := int(float64(drainMs) * scale)
	if ms < 1 {
		ms = 1
	}
	return time.Duration(ms) * time.Millisecond
}
