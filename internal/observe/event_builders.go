package observe

import (
	"time"

	"github.com/google/uuid"
	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/buildinfo"
	"github.com/tokenplatform/gateway/internal/model"
)

// This file owns the projection from RequestContext into the terminal
// fact events the gateway publishes. Today that's just UsageEvent;
// BuildRequestEvent — the most complete fact projection — lives next
// door in request_event_builder.go.
//
// Audit Phase 7B (2026-05-24): BuildErrorEvent removed — failure detail
// now rides inside RequestEvent.Error + Decision.Attempts[], and
// platform-scoped failures (auth_health / kms_retry) emit OpsEvent
// instead. Per-vendor error context is captured by the request_event
// projection.

// cloneStringMap / cloneStringSlice / cloneAnyMap defensively copy mutable
// values off rc before BuildXxxEvent ships them through the buffered emitter
// channel — postProcess can mutate rc concurrently with the async drain.
// (Originally lived in process_event_builder.go; relocated here when that
// file retired in audit Phase 7B.)
func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneAnyMap(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneRequestRequirement(in model.RequestRequirement) model.RequestRequirement {
	return model.RequestRequirement{
		Task:               in.Task,
		InboundProtocol:    in.InboundProtocol,
		RequestContract:    in.RequestContract,
		OutputContract:     in.OutputContract,
		RequiredFeatures:   cloneStringSlice(in.RequiredFeatures),
		RequiredParams:     cloneStringSlice(in.RequiredParams),
		ParamValues:        cloneStringMap(in.ParamValues),
		FeatureConstraints: cloneStringMap(in.FeatureConstraints),
	}
}

func cloneFieldDispositions(in []model.FieldDisposition) []model.FieldDisposition {
	if len(in) == 0 {
		return nil
	}
	out := make([]model.FieldDisposition, len(in))
	copy(out, in)
	return out
}

func cloneFieldDispositionsWithRawBodyRefs(in []model.FieldDisposition, refs []model.RawBodyRef) []model.FieldDisposition {
	out := cloneFieldDispositions(in)
	if len(out) == 0 || len(refs) == 0 {
		return out
	}
	byKind := make(map[string]string, len(refs))
	for _, ref := range refs {
		if ref.EventID == "" || ref.CaptureKind == "" {
			continue
		}
		// Last ref wins so SSE aggregate/final refs replace per-frame refs.
		byKind[string(ref.CaptureKind)] = ref.EventID
	}
	for i := range out {
		if out[i].RawBodyEventID != "" || out[i].RawBodyKind == "" {
			continue
		}
		out[i].RawBodyEventID = byKind[out[i].RawBodyKind]
	}
	return out
}

func cloneFieldDispositionRefs(in []model.FieldDispositionRef) []model.FieldDispositionRef {
	if len(in) == 0 {
		return nil
	}
	out := make([]model.FieldDispositionRef, len(in))
	copy(out, in)
	return out
}

// requestedModel surfaces the original requested model — used for the
// "requested" vs "served" distinction on RequestEvent.Request.
func requestedModel(rc *model.RequestContext) string {
	if rc == nil {
		return ""
	}
	if rc.RequestedModel != "" {
		return rc.RequestedModel
	}
	return rc.Model
}

// cloneScopeLabels returns a defensive copy of rc.ScopeAttrs for inclusion in
// event labels, merging in the W3C-extracted rc.TraceID under the standard
// "trace_id" key (audit §7 #1). rc.TraceID is authoritative and overrides
// any ScopeAttrs["trace_id"] a publisher may have stuffed in. Returns nil
// when there's nothing to emit so the JSON marshaller omits the field.
//
// Spec: docs/2026-05-12-gateway-control-plane-contract.md A.5
func cloneScopeLabels(rc *model.RequestContext) map[string]string {
	if rc == nil {
		return nil
	}
	if len(rc.ScopeAttrs) == 0 && rc.TraceID == "" {
		return nil
	}
	out := make(map[string]string, len(rc.ScopeAttrs)+1)
	for k, v := range rc.ScopeAttrs {
		out[k] = v
	}
	if rc.TraceID != "" {
		out["trace_id"] = rc.TraceID // W3C value is authoritative
	}
	return out
}

// fieldTokenSource normalizes a field-level provenance label: an empty value
// inherits the request-level tokenSource, which is always the worst case — so
// "estimated" events without per-field detail keep the conservative label,
// while provider-authoritative requests keep "provider".
func fieldTokenSource(field, tokenSource string) string {
	if field != "" {
		return field
	}
	return tokenSource
}

// BuildUsageEvent creates a UsageEvent from the completed RequestContext.
//
// V2 (2026-05-13): UsageEvent is positioned as the "consumer-side cost
// identification fact" — raw token / cache / reasoning facts, scope
// attribution, routing facts, and per-policy deduction context. Gateway
// emits raw facts only; authoritative cost is computed downstream against
// tariff data the gateway doesn't carry.
//
// Spec:
//   - docs/2026-05-13-usage-event-v2-redesign.md
//   - docs/网关企业级标准_数据体系与代码差距分析_2026-05-13.md §7.2 / §9.2 / §10.2
func BuildUsageEvent(rc *model.RequestContext) *model.UsageEvent {
	now := time.Now()

	status := "success"
	if rc.StatusCode >= 400 || rc.StatusCode == 0 {
		status = "failure"
	}

	tokenSource := rc.TokenSource
	if tokenSource == "" {
		if rc.TotalTokens > 0 {
			tokenSource = "provider"
		} else {
			tokenSource = "estimated"
		}
	}
	usageEvidence, reconciliationRequired := buildUsageEvidence(rc)
	// 必须**快照**再取地址，不能写 &rc.Stream：事件是异步 drain 的（BufferedEmitter
	// 先入 channel、之后才序列化），而 rc 来自 pool、下次取出时整体 Reset ——
	// 指针指向 rc 字段会让序列化读到被复用后的值，静默写错 wire 数据。
	isStream := rc.Stream

	// Audit Phase 5 (2026-05-24): UsageEvent collapsed from 83 fields to
	// billing-only minimal core. Routing / failure / module trace / audit
	// fields all moved to RequestEvent (join by request_id).
	//
	// Clone slice/map references off rc — BufferedEmitter drains UsageEvent
	// asynchronously and postProcess runs eventually-consistent updates
	// after EmitTerminalFacts returns; direct references would race.
	return &model.UsageEvent{
		EventType: model.UsageEventType,
		Version:   model.UsageEventVersion,

		EventID:   uuid.New().String(),
		RequestID: rc.RequestID,
		Ts:        now.UnixNano(),

		KeyID:    rc.KeyID,
		APIKeyID: usageAPIKeyID(rc),
		EndUser:  rc.EndUser,

		Metadata: cloneStringMap(rc.Metadata),
		Tags:     cloneStringSlice(rc.Tags),

		Labels: cloneScopeLabels(rc),

		CallType:        rc.CallType,
		Model:           rc.Model,
		Provider:        rc.ProviderID,
		UpstreamModel:   rc.UpstreamModel,
		ResolvedApiType: resolvedUsageAPIType(rc),
		HasVision:       rc.HasVision,

		PromptTokens:      rc.InputTokens,
		CompletionTokens:  rc.OutputTokens,
		TotalTokens:       rc.TotalTokens,
		TokenSource:       tokenSource,
		InputTokenSource:  fieldTokenSource(rc.InputTokenSource, tokenSource),
		OutputTokenSource: fieldTokenSource(rc.OutputTokenSource, tokenSource),
		EstimatedTotal:    rc.EstimatedTotal,
		TokenExtras:       buildTokenExtras(rc),
		VendorExtras:      buildVendorExtras(rc),

		QuotaSettlement:  rc.RequestQuotaSettlement,
		UsageSemantic:    usageSemantic(rc),
		SettlementReason: settlementReason(rc),

		Status:             status,
		StatusCode:         rc.StatusCode,
		IsIdempotentReplay: rc.IsIdempotentReplay,

		UpstreamRequestID:              rc.UpstreamRequestID,
		UpstreamResponseID:             rc.ResponseID,
		UpstreamCorrelationID:          rc.UpstreamCorrelationID,
		UpstreamCorrelationMode:        rc.UpstreamCorrelationMode,
		UpstreamStarted:                rc.UpstreamStarted,
		ResponseStarted:                rc.ResponseStarted,
		ProviderCredentialRef:          rc.UpstreamKeyID,
		ProviderAccountRef:             rc.ProviderAccountRef,
		ProducerBuildSHA:               buildinfo.ProducerBuildSHA(),
		ProviderUsageHash:              providerUsageHash(rc),
		StreamEndReason:                rc.StreamEndReason,
		UsageEvidence:                  &usageEvidence,
		ProviderReconciliationRequired: &reconciliationRequired,
		IsStream:                       &isStream,

		StartTime: rc.StartTime.UnixNano(),
		EndTime:   now.UnixNano(),
	}
}

// resolvedUsageAPIType is an observability projection only. Protocol-binding
// plans intentionally may not carry the legacy compat api_type, so events fall
// back to the protocol that was actually executed. Routing and adapter
// selection must continue to use the immutable OutboundSpec instead.
func resolvedUsageAPIType(rc *model.RequestContext) string {
	if rc == nil {
		return ""
	}
	if rc.ExecutedApiType != "" {
		return rc.ExecutedApiType
	}
	return rc.ExecutedOutboundProtocol
}

// buildUsageEvidence projects request-local parser facts without inventing
// provider authority. Its reconciliation result is an internal provider-audit
// signal, not a customer-settlement verdict. In particular, the legacy
// TokenSource fallback in BuildUsageEvent turns positive totals with an empty
// rc.TokenSource into "provider" for wire compatibility; this function
// deliberately consults the original rc.TokenSource so missing provenance
// cannot become complete merely because counters happen to be non-zero.
func buildUsageEvidence(rc *model.RequestContext) (model.UsageEvidence, bool) {
	evidence := model.UsageEvidence{
		Source:            model.UsageEvidenceSourceUnknown,
		Status:            model.UsageEvidenceStatusMissing,
		Protocol:          usageEvidenceProtocol(rc),
		DimensionsPresent: make([]string, 0, 4),
	}
	if rc == nil {
		return evidence, true
	}

	// This field is a direct parser fact. StreamEndReason==normal is useful
	// when classifying a non-Anthropic stream below, but it must not be
	// rewritten into "terminal frame seen": normal completion and explicit
	// terminal-frame observation are distinct facts.
	evidence.TerminalFrameSeen = rc.SSETerminalFrameSeen
	providerSnapshot := rc.ProviderUsage
	if providerSnapshot == nil {
		providerSnapshot = rc.SSETerminalUsage
	}
	switch rc.TokenSource {
	case "provider":
		if rc.StreamEndReason == "" {
			evidence.Source = model.UsageEvidenceSourceProviderResponse
		} else {
			evidence.Source = model.UsageEvidenceSourceProviderTerminal
		}
	case "estimated", "estimated_tokenizer":
		evidence.Source = model.UsageEvidenceSourceGatewayEstimate
	case "image_count", "video_task":
		evidence.Source = model.UsageEvidenceSourceGatewayObserved
		evidence.Status = model.UsageEvidenceStatusComplete
		return evidence, false
	default:
		// An unset or unrecognized source is not evidence of provider truth.
		if providerSnapshot == nil {
			return evidence, true
		}
	}

	if providerSnapshot != nil {
		if providerSnapshot.Source != "" {
			evidence.Source = providerSnapshot.Source
		}
		if providerSnapshot.OutboundProtocol != "" {
			evidence.Protocol = providerSnapshot.OutboundProtocol
		}
		evidence.DimensionsPresent = providerSnapshot.DimensionsPresent()
		if providerSnapshot.InvalidReason != "" || providerSnapshot.InvalidCoreUsageFields != 0 || providerSnapshot.ProviderUsageClamped {
			evidence.Status = model.UsageEvidenceStatusInvalid
			return evidence, true
		}
		anyReported := len(evidence.DimensionsPresent) > 0
		if !anyReported {
			evidence.Status = model.UsageEvidenceStatusMissing
			return evidence, true
		}
		if !providerSnapshot.ProviderUsageComplete || !providerUsageRequiredDimensionsPresent(providerSnapshot) ||
			(evidence.Source == model.UsageEvidenceSourceProviderTerminal && !evidence.TerminalFrameSeen) ||
			rc.TokenSource != "provider" {
			evidence.Status = model.UsageEvidenceStatusPartial
			return evidence, true
		}
		evidence.Status = model.UsageEvidenceStatusComplete
		return evidence, false
	}

	if rc.TokenSource != "provider" {
		// A gateway estimate may be useful as an operational approximation,
		// but it is never a complete provider-usage fact.
		evidence.Status = model.UsageEvidenceStatusMissing
		return evidence, true
	}
	// Historical compatibility: narrow the strict no-snapshot rule to Anthropic
	// (the GLM undercount incident's protocol) and unknown protocols. Registered
	// non-Anthropic paths temporarily keep their historical complete verdict;
	// their empty dimensions_present remains visible to the additive evidence
	// evaluator. Delete this compatibility branch after those parsers emit
	// independent, presence-aware ProviderUsageSnapshot values. Regardless of
	// this evidence verdict, customer pricing/settlement remains a Billing-owned
	// decision over the numeric usage projection and tariff.
	if evidence.Protocol != bindingspec.OutboundAnthropic && bindingspec.IsOutboundProtocol(evidence.Protocol) {
		// Preserve the pre-contract abnormal-stream guard exactly. A provider
		// terminal observed before a later client disconnect remains settleable;
		// without that terminal fact, every non-normal stream end is partial.
		if rc.StreamEndReason != "" && !evidence.TerminalFrameSeen && rc.StreamEndReason != model.StreamEndNormal {
			evidence.Status = model.UsageEvidenceStatusPartial
			return evidence, true
		}
		evidence.Status = model.UsageEvidenceStatusComplete
		return evidence, false
	}
	// TokenSource is only a numeric provenance label. Anthropic and unknown
	// protocols without a presence-backed snapshot cannot claim authority.
	evidence.Status = model.UsageEvidenceStatusUnverified
	return evidence, true
}

func providerUsageRequiredDimensionsPresent(snapshot *model.ProviderUsageSnapshot) bool {
	if snapshot == nil {
		return false
	}
	if snapshot.OutboundProtocol == "anthropic" {
		return (snapshot.Source != model.UsageEvidenceSourceProviderTerminal || snapshot.TerminalUsageObserved) &&
			snapshot.InputTokensReported && snapshot.OutputTokensReported &&
			snapshot.CacheReadInputTokensReported && snapshot.CacheCreationInputTokensReported
	}
	return snapshot.InputTokensReported && snapshot.OutputTokensReported
}

func providerUsageHash(rc *model.RequestContext) string {
	if rc == nil {
		return ""
	}
	snapshot := rc.ProviderUsage
	if snapshot == nil {
		snapshot = rc.SSETerminalUsage
	}
	return snapshot.Hash()
}

func usageEvidenceProtocol(rc *model.RequestContext) string {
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

func usageAPIKeyID(rc *model.RequestContext) *string {
	if rc == nil || rc.KeyID == "" {
		return nil
	}
	keyID := rc.KeyID
	return &keyID
}

// buildTokenExtras forwards rc.TokenExtras to UsageEvent.token_extras with
// non-zero filter. Phase B #90 (2026-05-21): canonical-field projection
// (rc.CacheHitTokens etc.) removed — all writers (responder /
// usage_extractor / SSE accumulators / decoder) now write directly to
// rc.TokenExtras via SetTokenExtra helper.
func buildTokenExtras(rc *model.RequestContext) map[string]int64 {
	if rc == nil || len(rc.TokenExtras) == 0 {
		return nil
	}
	out := make(map[string]int64, len(rc.TokenExtras))
	for k, v := range rc.TokenExtras {
		if v > 0 {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// buildVendorExtras forwards rc.VendorExtras to UsageEvent.vendor_extras
// with non-empty filter. Phase B #90 (2026-05-21): canonical CacheWriteTTL
// field removed — decoder.go now writes directly to rc.VendorExtras via
// SetVendorExtra helper.
func buildVendorExtras(rc *model.RequestContext) map[string]string {
	if rc == nil || len(rc.VendorExtras) == 0 {
		return nil
	}
	out := make(map[string]string, len(rc.VendorExtras))
	for k, v := range rc.VendorExtras {
		if v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
