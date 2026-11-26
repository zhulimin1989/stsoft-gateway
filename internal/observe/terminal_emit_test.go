package observe

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/tokenplatform/gateway/internal/model"
)

// terminalCaptureEmitter records every event emit so EmitTerminalFacts
// assertions can verify the full set was fired in the right order.
//
// Audit Phase 7B (2026-05-24): ErrorEvent / ProcessEvent retired —
// captures only the surviving terminal facts (Request + Usage + Ops).
type terminalCaptureEmitter struct {
	usage   []*model.UsageEvent
	request []*model.RequestEvent
	ops     []*model.OpsEvent
}

func (e *terminalCaptureEmitter) EmitUsage(ev *model.UsageEvent) { e.usage = append(e.usage, ev) }
func (e *terminalCaptureEmitter) EmitOps(ev *model.OpsEvent)     { e.ops = append(e.ops, ev) }
func (e *terminalCaptureEmitter) EmitRequest(ev *model.RequestEvent) {
	e.request = append(e.request, ev)
}

func TestEmitTerminalFacts_SuccessEmitsRequestAndUsageOnly(t *testing.T) {
	emitter := &terminalCaptureEmitter{}
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-success"
	rc.ScopeAttrs = map[string]string{"tenant_id": "t-1"}
	rc.KeyID = "k-1"
	rc.Model = "gpt-4o"
	rc.ProviderID = "openai"
	rc.StatusCode = 200
	rc.InputTokens = 10
	rc.OutputTokens = 20
	rc.TotalTokens = 30
	rc.StartTime = time.Now().Add(-50 * time.Millisecond)

	EmitTerminalFacts(emitter, rc, "settled")

	if len(emitter.request) != 1 {
		t.Fatalf("expected 1 RequestEvent, got %d", len(emitter.request))
	}
	if len(emitter.usage) != 1 {
		t.Fatalf("expected 1 UsageEvent, got %d", len(emitter.usage))
	}
	if emitter.usage[0].Status != "success" {
		t.Fatalf("usage status: %q", emitter.usage[0].Status)
	}
	if rc.RequestQuotaSettlement != "settled" {
		t.Fatalf("quotaSettlement not propagated to rc: %q", rc.RequestQuotaSettlement)
	}
}

func TestEmitTerminalFacts_TerminalInputMismatchAlertsBeforeUsageEmit(t *testing.T) {
	sseUsageMergeAnomalies.Reset()
	emitter := &terminalCaptureEmitter{}
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.RequestID = "req-glm52-terminal-mismatch"
	rc.ProviderID = "zhipu-anthropic-line"
	rc.ExecutedOutboundProtocol = "anthropic"
	rc.StatusCode = 200
	rc.TokenSource = "provider"
	rc.StartTime = time.Now().Add(-50 * time.Millisecond)

	// Simulate the pre-fix bad projection: final fresh input 250 was seen,
	// but prompt_tokens contains cache only, so downstream regular input is 0.
	rc.InputTokens = 140352
	rc.OutputTokens = 165
	rc.TotalTokens = 140517
	rc.SetTokenExtra("cache_read_input_tokens", 140352)
	rc.SSETerminalUsage = &model.SSETerminalUsageSnapshot{
		OutboundProtocol:             "anthropic",
		ProviderUsageComplete:        true,
		InputTokens:                  250,
		OutputTokens:                 165,
		CacheReadInputTokens:         140352,
		PromptTokens:                 140602,
		TotalTokens:                  140767,
		InputTokensReported:          true,
		OutputTokensReported:         true,
		CacheReadInputTokensReported: true,
	}

	counter := sseUsageMergeAnomalies.WithLabelValues(
		"zhipu-anthropic-line", "anthropic", "input_tokens", "merge_mismatch")
	before := testutil.ToFloat64(counter)
	EmitTerminalFacts(emitter, rc, "settled")
	after := testutil.ToFloat64(counter)

	if after-before != 1 {
		t.Fatalf("input merge_mismatch counter delta=%v, want 1", after-before)
	}
	if len(emitter.usage) != 1 || len(emitter.request) != 1 {
		t.Fatalf("emitted request/usage=%d/%d, want 1/1", len(emitter.request), len(emitter.usage))
	}
	regularInput := emitter.usage[0].PromptTokens - int(emitter.usage[0].TokenExtras["cache_read_input_tokens"])
	if regularInput != 0 {
		t.Fatalf("fault-injected regular input=%d, want 0", regularInput)
	}

	foundInputAlert := false
	for _, alert := range emitter.request[0].Alerts {
		if alert.Type == "usage_merge" && alert.Code == "merge_mismatch" &&
			alert.Attributes["field"] == "input_tokens" {
			foundInputAlert = true
			if alert.Attributes["reported_value"] != 140602 ||
				alert.Attributes["merged_value"] != 140352 ||
				alert.Attributes["terminal_field_reported"] != true {
				t.Fatalf("input mismatch alert attributes=%+v", alert.Attributes)
			}
		}
	}
	if !foundInputAlert {
		t.Fatalf("RequestEvent alerts=%+v, want input_tokens merge_mismatch", emitter.request[0].Alerts)
	}
	wire, err := json.Marshal(emitter.request[0])
	if err != nil {
		t.Fatalf("marshal RequestEvent: %v", err)
	}
	if !strings.Contains(string(wire), `"code":"merge_mismatch"`) ||
		!strings.Contains(string(wire), `"terminal_field_reported":true`) {
		t.Fatalf("RequestEvent wire lost terminal mismatch alert: %s", wire)
	}
	t.Logf("actual RequestEvent alert wire: %s", wire)
}

func TestEmitTerminalFacts_PartialTerminalInputMismatchStillAlerts(t *testing.T) {
	sseUsageMergeAnomalies.Reset()
	emitter := &terminalCaptureEmitter{}
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.RequestID = "req-glm52-partial-terminal-mismatch"
	rc.ProviderID = "zhipu-anthropic-line"
	rc.ExecutedOutboundProtocol = "anthropic"
	rc.StatusCode = 200
	rc.TokenSource = "provider"
	rc.StartTime = time.Now().Add(-50 * time.Millisecond)

	// The terminal delta explicitly reported fresh input, but did not carry
	// enough other dimensions to mark the whole provider snapshot complete.
	// The gateway projection still contains cache only, reproducing the loss
	// that must alert independently of ProviderUsageComplete.
	rc.InputTokens = 140352
	rc.OutputTokens = 0
	rc.TotalTokens = 140352
	rc.SetTokenExtra("cache_read_input_tokens", 140352)
	rc.SSETerminalUsage = &model.SSETerminalUsageSnapshot{
		OutboundProtocol:             "anthropic",
		ProviderUsageComplete:        false,
		InputTokens:                  250,
		CacheReadInputTokens:         140352,
		PromptTokens:                 140602,
		TotalTokens:                  140602,
		InputTokensReported:          true,
		CacheReadInputTokensReported: true,
	}

	counter := sseUsageMergeAnomalies.WithLabelValues(
		"zhipu-anthropic-line", "anthropic", "input_tokens", "merge_mismatch")
	before := testutil.ToFloat64(counter)
	EmitTerminalFacts(emitter, rc, "settled")
	after := testutil.ToFloat64(counter)

	if after-before != 1 {
		t.Fatalf("partial input merge_mismatch counter delta=%v, want 1", after-before)
	}
	if len(emitter.usage) != 1 || len(emitter.request) != 1 {
		t.Fatalf("emitted request/usage=%d/%d, want 1/1", len(emitter.request), len(emitter.usage))
	}
	found := false
	for _, alert := range emitter.request[0].Alerts {
		if alert.Type == "usage_merge" && alert.Code == "merge_mismatch" &&
			alert.Attributes["field"] == "input_tokens" &&
			alert.Attributes["reported_value"] == 140602 &&
			alert.Attributes["merged_value"] == 140352 {
			found = true
		}
	}
	if !found {
		t.Fatalf("RequestEvent alerts=%+v, want partial input_tokens merge_mismatch", emitter.request[0].Alerts)
	}
}

func TestEmitTerminalFacts_TerminalInputMissingProjectionEmitsPartialEvidenceAndAlerts(t *testing.T) {
	sseUsageMergeAnomalies.Reset()
	emitter := &terminalCaptureEmitter{}
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.RequestID = "req-glm52-terminal-usage-missing"
	rc.ProviderID = "zhipu-anthropic-line"
	rc.ExecutedOutboundProtocol = "anthropic"
	rc.StatusCode = 200
	rc.StartTime = time.Now().Add(-50 * time.Millisecond)
	rc.SSETerminalUsage = &model.SSETerminalUsageSnapshot{
		OutboundProtocol:      "anthropic",
		ProviderUsageComplete: true,
		InputTokens:           250,
		PromptTokens:          250,
		TotalTokens:           250,
		InputTokensReported:   true,
		OutputTokensReported:  true,
	}

	counter := sseUsageMergeAnomalies.WithLabelValues(
		"zhipu-anthropic-line", "anthropic", "input_tokens", "merge_mismatch")
	before := testutil.ToFloat64(counter)
	EmitTerminalFacts(emitter, rc, "settled")
	after := testutil.ToFloat64(counter)

	if after-before != 1 {
		t.Fatalf("input merge_mismatch counter delta=%v, want 1", after-before)
	}
	if len(emitter.request) != 1 || len(emitter.usage) != 1 {
		t.Fatalf("emitted request/usage=%d/%d, want 1/1 so partial provider evidence is retained",
			len(emitter.request), len(emitter.usage))
	}
	usage := emitter.usage[0]
	if usage.UsageEvidence == nil || usage.UsageEvidence.Status != model.UsageEvidenceStatusPartial ||
		usage.ProviderReconciliationRequired == nil || !*usage.ProviderReconciliationRequired {
		t.Fatalf("UsageEvent evidence=%+v reconciliation=%v, want partial/true",
			usage.UsageEvidence, usage.ProviderReconciliationRequired)
	}
	found := false
	for _, alert := range emitter.request[0].Alerts {
		if alert.Type == "usage_merge" && alert.Code == "merge_mismatch" &&
			alert.Attributes["field"] == "input_tokens" && alert.Attributes["merged_value"] == 0 {
			found = true
		}
	}
	if !found {
		t.Fatalf("RequestEvent alerts=%+v, want missing input_tokens merge_mismatch", emitter.request[0].Alerts)
	}
}

// Failure path with no token facts (typical pre-upstream reject or upstream
// 4xx/5xx that never streamed a body): UsageEvent skipped because rc has
// nothing to meter. Filter changed from status-based to token-fact-based on
// 2026-05-22: see terminal_emit.go hasUsageFact comment for the BUG-16
// interaction that motivated the change.
//
// Audit Phase 7B (2026-05-24): ErrorEvent retired entirely. Failure detail
// rides RequestEvent.Error now; this test only pins UsageEvent suppression.
func TestEmitTerminalFacts_FailureWithoutTokenFacts_SkipsUsage(t *testing.T) {
	emitter := &terminalCaptureEmitter{}
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-fail"
	rc.StatusCode = 502
	rc.FailureStage = "upstream"
	rc.FailureType = "upstream_error"
	rc.FailureCode = "upstream_http_error"
	rc.FailureMessage = "bad gateway"
	rc.StartTime = time.Now()

	EmitTerminalFacts(emitter, rc, "rollback")

	if len(emitter.request) != 1 {
		t.Fatalf("expected 1 RequestEvent, got %d", len(emitter.request))
	}
	if len(emitter.usage) != 0 {
		t.Fatalf("no-token-fact failure must NOT emit UsageEvent, got %d", len(emitter.usage))
	}
	// RequestEvent.Error carries the failure detail post-Phase-7B.
	re := emitter.request[0]
	if re.Error == nil || re.Error.Stage != "upstream" {
		t.Fatalf("RequestEvent.Error fields lost: %+v", re.Error)
	}
}

// A request that was fully written to the provider but lost its response
// before authoritative usage arrived is materially different from a local
// pre-upstream rejection. Even with zero known tokens it must leave a UsageEvent
// anchor so provider-statement reconciliation has a request/account/model/time
// tuple to work from. The anchor is evidence only; it must not pretend that the
// gateway knows the provider's request id or token totals.
func TestEmitTerminalFacts_WrittenUpstreamRequestWithoutUsage_EmitsReconciliationAnchor(t *testing.T) {
	emitter := &terminalCaptureEmitter{}
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.RequestID = "gw-req-timeout-1"
	rc.ProviderID = "deepseek"
	rc.ProviderAccountRef = "provider-account-tokenhub-main"
	rc.UpstreamKeyID = "credential-ref-1"
	rc.Model = "deepseek-v4-flash"
	rc.UpstreamModel = "deepseek-v4-flash"
	rc.ExecutedOutboundProtocol = "openai"
	rc.StatusCode = 504
	rc.FailureStage = "upstream"
	rc.FailureType = "upstream_error"
	rc.FailureCode = "stream_connect_failed"
	rc.UpstreamStarted = true
	rc.ResponseStarted = false
	rc.UpstreamCorrelationID = "gw-req-timeout-1"
	rc.UpstreamCorrelationMode = model.RequestCorrelationGatewayHeaderAndUserAgent
	rc.StartTime = time.Now().Add(-2 * time.Second)
	counter := providerReconciliationAnchorTotal.WithLabelValues(
		"deepseek", "openai", "unknown", model.RequestCorrelationGatewayHeaderAndUserAgent)
	before := testutil.ToFloat64(counter)

	EmitTerminalFacts(emitter, rc, "rollback")
	if delta := testutil.ToFloat64(counter) - before; delta != 1 {
		t.Fatalf("provider reconciliation metric delta=%v, want 1", delta)
	}

	if len(emitter.request) != 1 || len(emitter.usage) != 1 {
		t.Fatalf("emitted request/usage=%d/%d, want 1/1", len(emitter.request), len(emitter.usage))
	}
	foundAlert := false
	for _, alert := range emitter.request[0].Alerts {
		if alert.Code == "provider_reconciliation_anchor" && alert.Severity == "critical" {
			foundAlert = true
			if alert.Attributes["correlation_present"] != true || alert.Attributes["upstream_started"] != true {
				t.Fatalf("reconciliation alert attributes=%+v", alert.Attributes)
			}
		}
	}
	if !foundAlert {
		t.Fatalf("RequestEvent alerts=%+v, want provider_reconciliation_anchor", emitter.request[0].Alerts)
	}
	event := emitter.usage[0]
	if event.PromptTokens != 0 || event.CompletionTokens != 0 || event.TotalTokens != 0 {
		t.Fatalf("reconciliation anchor invented tokens: %+v", event)
	}
	if event.UpstreamRequestID != "" {
		t.Fatalf("gateway correlation must not impersonate provider request id: %q", event.UpstreamRequestID)
	}
	if !event.UpstreamStarted || event.ResponseStarted {
		t.Fatalf("upstream lifecycle=%v/%v, want true/false", event.UpstreamStarted, event.ResponseStarted)
	}
	if event.UpstreamCorrelationID != "gw-req-timeout-1" ||
		event.UpstreamCorrelationMode != model.RequestCorrelationGatewayHeaderAndUserAgent {
		t.Fatalf("correlation=%q/%q", event.UpstreamCorrelationID, event.UpstreamCorrelationMode)
	}
	if event.UsageEvidence == nil || event.UsageEvidence.Status != model.UsageEvidenceStatusMissing ||
		event.ProviderReconciliationRequired == nil || !*event.ProviderReconciliationRequired {
		t.Fatalf("evidence=%+v reconciliation=%v, want missing/true",
			event.UsageEvidence, event.ProviderReconciliationRequired)
	}
	wire, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		`"upstream_started":true`,
		`"upstream_correlation_id":"gw-req-timeout-1"`,
		`"upstream_correlation_mode":"gateway_header_and_user_agent"`,
		`"provider_reconciliation_required":true`,
	} {
		if !strings.Contains(string(wire), field) {
			t.Fatalf("UsageEvent wire missing %s: %s", field, wire)
		}
	}
}

func TestEmitTerminalFacts_ExplicitProviderAllZeroEmitsNoChargeUsage(t *testing.T) {
	emitter := &terminalCaptureEmitter{}
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.RequestID = "req-provider-zero"
	rc.ProviderID = "anthropic"
	rc.ExecutedOutboundProtocol = "anthropic"
	rc.StatusCode = 200
	rc.TokenSource = "provider"
	rc.ProviderUsage = &model.ProviderUsageSnapshot{
		OutboundProtocol:                 "anthropic",
		Source:                           model.UsageEvidenceSourceProviderResponse,
		ProviderUsageComplete:            true,
		InputTokensReported:              true,
		OutputTokensReported:             true,
		CacheReadInputTokensReported:     true,
		CacheCreationInputTokensReported: true,
	}

	EmitTerminalFacts(emitter, rc, "settled")

	if len(emitter.usage) != 1 {
		t.Fatalf("authoritative provider zero must emit one NO_CHARGE UsageEvent, got %d", len(emitter.usage))
	}
	event := emitter.usage[0]
	if event.PromptTokens != 0 || event.CompletionTokens != 0 || event.TotalTokens != 0 || event.TokenSource != "provider" {
		t.Fatalf("NO_CHARGE UsageEvent tokens=%d/%d/%d source=%q",
			event.PromptTokens, event.CompletionTokens, event.TotalTokens, event.TokenSource)
	}
	if event.UsageEvidence == nil || event.UsageEvidence.Status != model.UsageEvidenceStatusComplete ||
		event.ProviderReconciliationRequired == nil || *event.ProviderReconciliationRequired {
		t.Fatalf("NO_CHARGE evidence=%+v reconciliation=%v", event.UsageEvidence, event.ProviderReconciliationRequired)
	}
}

// SSE mid-stream disconnect: upstream actually accepted the request and
// streamed partial output, then the connection broke. applyStreamedTokenFallback
// has filled rc with estimated tokens + disconnect_stage. UsageEvent MUST
// be emitted because real token consumption happened — RequestEvent.Usage
// no longer carries tokens after BUG-16 (2026-05-21), so without UsageEvent
// these tokens vanish from the event stream entirely.
func TestEmitTerminalFacts_StreamMidDisconnect_EmitsUsage(t *testing.T) {
	emitter := &terminalCaptureEmitter{}
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-mid-disc"
	rc.StatusCode = 503
	rc.FailureDisconnect = true
	rc.FailureStage = "upstream"
	rc.FailureType = "disconnect"
	rc.FailureCode = "sse_context_cancelled"
	rc.DisconnectStage = "stream_mid"
	rc.TokenSource = "estimated"
	rc.InputTokens = 20
	rc.OutputTokens = 35
	rc.TotalTokens = 55
	rc.StartTime = time.Now().Add(-100 * time.Millisecond)

	EmitTerminalFacts(emitter, rc, "settled")

	if len(emitter.request) != 1 {
		t.Fatalf("expected 1 RequestEvent, got %d", len(emitter.request))
	}
	if len(emitter.usage) != 1 {
		t.Fatalf("stream_mid disconnect with token facts MUST emit UsageEvent, got %d", len(emitter.usage))
	}
	u := emitter.usage[0]
	if u.Status != "failure" {
		t.Errorf("UsageEvent Status: want failure (token facts on failed request), got %q", u.Status)
	}
	// DisconnectStage moved off UsageEvent in Phase 5; verify on rc directly
	// (RequestEvent.Usage carries it for audit).
	if rc.DisconnectStage != "stream_mid" {
		t.Errorf("DisconnectStage lost on rc: %q", rc.DisconnectStage)
	}
	if u.TotalTokens != 55 || u.PromptTokens != 20 || u.CompletionTokens != 35 {
		t.Errorf("token fields lost: prompt=%d completion=%d total=%d", u.PromptTokens, u.CompletionTokens, u.TotalTokens)
	}
	if u.TokenSource != "estimated" {
		t.Errorf("TokenSource lost: %q", u.TokenSource)
	}
}

// SSE stream_start disconnect: headers arrived from upstream but the body
// disconnected before any content chunk. applyStreamedTokenFallback still
// computes estimated input tokens (min 1 if any signal). UsageEvent must
// emit because something was consumed.
func TestEmitTerminalFacts_StreamStartDisconnect_EmitsUsageWithFallbackTokens(t *testing.T) {
	emitter := &terminalCaptureEmitter{}
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-start-disc"
	rc.StatusCode = 503
	rc.FailureDisconnect = true
	rc.FailureStage = "upstream"
	rc.FailureType = "disconnect"
	rc.DisconnectStage = "stream_start"
	rc.TokenSource = "estimated"
	rc.InputTokens = 1 // applyStreamedTokenFallback floor when any signal exists
	rc.OutputTokens = 0
	rc.TotalTokens = 1
	rc.StartTime = time.Now()

	EmitTerminalFacts(emitter, rc, "rollback")

	if len(emitter.usage) != 1 {
		t.Fatalf("stream_start disconnect with input-token fallback MUST emit UsageEvent, got %d", len(emitter.usage))
	}
	if emitter.usage[0].PromptTokens != 1 {
		t.Errorf("PromptTokens lost: %d", emitter.usage[0].PromptTokens)
	}
	// DisconnectStage moved off UsageEvent in Phase 5; verify on rc.
	if rc.DisconnectStage != "stream_start" {
		t.Errorf("DisconnectStage lost on rc: %q", rc.DisconnectStage)
	}
}

// Pre-upstream reject (auth fail, idempotency replay, routing reject etc.):
// no upstream call ever happened, applyStreamedTokenFallback never ran,
// rc has zero token facts. UsageEvent must NOT be emitted — billing has
// nothing to bill against.
func TestEmitTerminalFacts_PreUpstreamReject_NoUsageEvent(t *testing.T) {
	emitter := &terminalCaptureEmitter{}
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-auth-fail"
	rc.StatusCode = 401
	rc.FailureStage = "auth"
	rc.FailureType = "invalid_api_key"
	rc.FailureCode = "invalid_api_key"
	rc.StartTime = time.Now()

	EmitTerminalFacts(emitter, rc, "skipped")

	if len(emitter.usage) != 0 {
		t.Fatalf("pre-upstream reject must NOT emit UsageEvent, got %d", len(emitter.usage))
	}
	if len(emitter.request) != 1 {
		t.Fatalf("expected 1 RequestEvent (carries failure detail), got %d", len(emitter.request))
	}
}

// Anthropic message_start before disconnect: provider already streamed
// the truthful input_tokens count, but the body never finished. rc carries
// provider-sourced InputTokens; TokenSource is "estimated" because the
// fallback marks it that way (real output count is missing). UsageEvent
// must still emit — the input-side fact is now real provider data, not
// an estimate, and downstream billing wants it.
func TestEmitTerminalFacts_AnthropicProviderInputOnDisconnect_EmitsUsage(t *testing.T) {
	emitter := &terminalCaptureEmitter{}
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-anthropic-disc"
	rc.StatusCode = 503
	rc.FailureDisconnect = true
	rc.FailureStage = "upstream"
	rc.FailureType = "disconnect"
	rc.DisconnectStage = "stream_mid"
	rc.TokenSource = "estimated" // applyStreamedTokenFallback marks as estimated
	rc.InputTokens = 100         // provider truth from message_start
	rc.OutputTokens = 0
	rc.TotalTokens = 100
	rc.StartTime = time.Now()

	EmitTerminalFacts(emitter, rc, "settled")

	if len(emitter.usage) != 1 {
		t.Fatalf("Anthropic provider-input on disconnect MUST emit UsageEvent, got %d", len(emitter.usage))
	}
	if emitter.usage[0].PromptTokens != 100 {
		t.Errorf("provider-truth InputTokens lost: %d", emitter.usage[0].PromptTokens)
	}
}

// TokenExtras-only path: vendor-specific token counters (cache_read,
// reasoning, audio etc.) arrived before disconnect but neither
// prompt/completion totals did. hasUsageFact must catch this so billing
// can still see the vendor extras.
func TestEmitTerminalFacts_TokenExtrasOnly_EmitsUsage(t *testing.T) {
	emitter := &terminalCaptureEmitter{}
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-extras-only"
	rc.StatusCode = 503
	rc.FailureDisconnect = true
	rc.DisconnectStage = "stream_start"
	rc.SetTokenExtra("cache_read_input_tokens", 42)
	rc.StartTime = time.Now()

	EmitTerminalFacts(emitter, rc, "rollback")

	if len(emitter.usage) != 1 {
		t.Fatalf("TokenExtras-only fact MUST emit UsageEvent, got %d", len(emitter.usage))
	}
	if emitter.usage[0].TokenExtras["cache_read_input_tokens"] != 42 {
		t.Errorf("TokenExtras lost: %+v", emitter.usage[0].TokenExtras)
	}
}

func TestEmitTerminalFacts_IdempotentOnDoubleCall(t *testing.T) {
	emitter := &terminalCaptureEmitter{}
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-once"
	rc.StatusCode = 200
	// Token facts present so the new token-fact-based UsageEvent filter
	// lets the first call through — otherwise the assertion would test
	// the wrong thing (no-emit vs no-double-emit).
	rc.InputTokens = 5
	rc.OutputTokens = 7
	rc.TotalTokens = 12
	rc.StartTime = time.Now()

	EmitTerminalFacts(emitter, rc, "settled")
	EmitTerminalFacts(emitter, rc, "settled")

	if len(emitter.request) != 1 || len(emitter.usage) != 1 {
		t.Fatalf("double call must NOT double-emit; got request=%d usage=%d", len(emitter.request), len(emitter.usage))
	}
}

func TestEmitTerminalFacts_NilEmitterIsNoop(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.StatusCode = 200
	rc.StartTime = time.Now()
	// Should not panic.
	EmitTerminalFacts(nil, rc, "settled")
}

// Phase 7B (2026-05-24): panic detail now rides RequestEvent.Error instead
// of a dedicated ErrorEvent. This test pins that contract.
func TestEmitTerminalFacts_PanicIsTreatedAsFailure(t *testing.T) {
	emitter := &terminalCaptureEmitter{}
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-panic"
	rc.PanicValue = "nil pointer"
	rc.StatusCode = 500
	rc.StartTime = time.Now()

	EmitTerminalFacts(emitter, rc, "")

	if len(emitter.request) != 1 {
		t.Fatalf("panic must produce RequestEvent, got %d", len(emitter.request))
	}
	if emitter.request[0].Error == nil {
		t.Fatalf("RequestEvent.Error must carry panic detail")
	}
}
