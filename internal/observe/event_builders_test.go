package observe

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

func baseRC() *model.RequestContext {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-123"
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.Model = "gpt-4o"
	rc.ProviderID = "openai"
	rc.UpstreamModel = "gpt-4o-2024-08-06"
	rc.StatusCode = 200
	rc.InputTokens = 10
	rc.OutputTokens = 20
	rc.TotalTokens = 30
	return rc
}

func TestBuildUsageEvent_BasicFields(t *testing.T) {
	rc := baseRC()
	e := BuildUsageEvent(rc)

	if e.RequestID != "req-123" {
		t.Errorf("RequestID: %q", e.RequestID)
	}
	if e.Labels["tenant_id"] != "tenant-1" {
		t.Errorf("Labels[tenant_id]: %q", e.Labels["tenant_id"])
	}
	if e.KeyID != "key-1" {
		t.Errorf("KeyID: %q", e.KeyID)
	}
	if e.APIKeyID == nil || *e.APIKeyID != "key-1" {
		t.Errorf("APIKeyID: %v", e.APIKeyID)
	}
	if e.Model != "gpt-4o" {
		t.Errorf("Model: %q", e.Model)
	}
	if e.Provider != "openai" {
		t.Errorf("Provider: %q", e.Provider)
	}
	if e.UpstreamModel != "gpt-4o-2024-08-06" {
		t.Errorf("UpstreamModel: %q", e.UpstreamModel)
	}
	if e.PromptTokens != 10 {
		t.Errorf("PromptTokens: %d", e.PromptTokens)
	}
	if e.CompletionTokens != 20 {
		t.Errorf("CompletionTokens: %d", e.CompletionTokens)
	}
	if e.TotalTokens != 30 {
		t.Errorf("TotalTokens: %d", e.TotalTokens)
	}
}

func TestBuildUsageEvent_RetiredAttributionFieldsRemainAbsent(t *testing.T) {
	raw, err := json.Marshal(BuildUsageEvent(baseRC()))
	if err != nil {
		t.Fatalf("marshal UsageEvent: %v", err)
	}

	var wire map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("unmarshal UsageEvent: %v", err)
	}
	for _, field := range []string{"virtual_key_id", "auth_type", "source", "service", "user_id", "tenant_id"} {
		if _, ok := wire[field]; ok {
			t.Errorf("retired UsageEvent v2 field %q must remain absent from new events", field)
		}
	}
}

func TestBuildUsageEvent_Status_Success(t *testing.T) {
	rc := baseRC()
	rc.StatusCode = 200
	e := BuildUsageEvent(rc)
	if e.Status != "success" {
		t.Errorf("expected status=success, got %q", e.Status)
	}
}

func TestBuildUsageEvent_Status_Failure(t *testing.T) {
	rc := baseRC()
	rc.StatusCode = 429
	e := BuildUsageEvent(rc)
	if e.Status != "failure" {
		t.Errorf("expected status=failure for 4xx, got %q", e.Status)
	}
}

func TestBuildUsageEvent_Status_Failure_Zero(t *testing.T) {
	rc := baseRC()
	rc.StatusCode = 0
	e := BuildUsageEvent(rc)
	if e.Status != "failure" {
		t.Errorf("expected status=failure for 0, got %q", e.Status)
	}
}

func TestBuildUsageEvent_TokenSource_DefaultsToProvider(t *testing.T) {
	rc := baseRC()
	rc.TokenSource = "" // not set
	rc.TotalTokens = 30
	e := BuildUsageEvent(rc)
	if e.TokenSource != "provider" {
		t.Errorf("expected TokenSource=provider when TotalTokens>0, got %q", e.TokenSource)
	}
}

func TestBuildUsageEvent_TokenSource_DefaultsToEstimated_WhenNoTokens(t *testing.T) {
	rc := baseRC()
	rc.TokenSource = ""
	rc.TotalTokens = 0
	rc.InputTokens = 0
	rc.OutputTokens = 0
	e := BuildUsageEvent(rc)
	if e.TokenSource != "estimated" {
		t.Errorf("expected TokenSource=estimated when TotalTokens=0, got %q", e.TokenSource)
	}
}

func TestBuildUsageEvent_TokenSource_Preserved(t *testing.T) {
	rc := baseRC()
	rc.TokenSource = "estimated"
	e := BuildUsageEvent(rc)
	if e.TokenSource != "estimated" {
		t.Errorf("expected TokenSource=estimated preserved, got %q", e.TokenSource)
	}
}

// Phase B #90 (2026-05-21): rc canonical cache/reasoning/audio/ttl fields
// removed. All breakdown counts live in rc.TokenExtras map; cache_write_ttl
// in rc.VendorExtras. Test verifies emit path forwards both maps to
// UsageEvent.token_extras / vendor_extras.
func TestBuildUsageEvent_TokenAndVendorExtras_AllFieldsProjected(t *testing.T) {
	rc := baseRC()
	rc.SetTokenExtra("reasoning_tokens", 30)
	rc.SetTokenExtra("cache_hit_tokens", 200)
	rc.SetTokenExtra("cache_write_tokens", 100)
	rc.SetTokenExtra("cache_miss_tokens", 50)
	rc.SetTokenExtra("audio_input_tokens", 75)
	rc.SetTokenExtra("audio_output_tokens", 40)
	rc.SetVendorExtra("cache_write_ttl", "5m")
	rc.EstimatedTotal = 200

	e := BuildUsageEvent(rc)
	if e.EstimatedTotal != 200 {
		t.Errorf("EstimatedTotal=%d, want 200", e.EstimatedTotal)
	}

	wantTokens := map[string]int64{
		"reasoning_tokens":    30,
		"cache_hit_tokens":    200,
		"cache_write_tokens":  100,
		"cache_miss_tokens":   50,
		"audio_input_tokens":  75,
		"audio_output_tokens": 40,
	}
	for k, want := range wantTokens {
		if got := e.TokenExtras[k]; got != want {
			t.Errorf("TokenExtras[%q]=%d, want %d", k, got, want)
		}
	}
	if got := e.VendorExtras["cache_write_ttl"]; got != "5m" {
		t.Errorf("VendorExtras[cache_write_ttl]=%q, want %q", got, "5m")
	}
}

// Inverse: zero values must NOT appear in TokenExtras / VendorExtras
// (compact maps,正如 user's 2026-05-21 prod event,claude-haiku 纯文本调用
// 全部 token 细分字段都不出现).
func TestBuildUsageEvent_TokenAndVendorExtras_ZerosOmitted(t *testing.T) {
	rc := baseRC() // no cache / reasoning / audio / ttl

	e := BuildUsageEvent(rc)

	// Either map can be nil OR empty — both are acceptable "no extras".
	if len(e.TokenExtras) != 0 {
		t.Errorf("TokenExtras should be empty when rc has no breakdowns; got %d entries: %v",
			len(e.TokenExtras), e.TokenExtras)
	}
	if len(e.VendorExtras) != 0 {
		t.Errorf("VendorExtras should be empty when no cache_write_ttl; got %d entries: %v",
			len(e.VendorExtras), e.VendorExtras)
	}

	// JSON marshal also should not include the keys.
	raw, _ := json.Marshal(e)
	var got map[string]any
	_ = json.Unmarshal(raw, &got)
	for _, k := range []string{"token_extras", "vendor_extras"} {
		if _, present := got[k]; present {
			t.Errorf("%q present in JSON despite zero values — omitempty regression?", k)
		}
	}
}

// Adapter-pushed extras (rc.TokenExtras / rc.VendorExtras with vendor-raw
// key names) merge with canonical-keyed projections. P0 #86 will use this
// path to push things like anthropic_ephemeral_5m_input_tokens directly.
func TestBuildUsageEvent_TokenExtras_AdapterPushedKeysMergeIn(t *testing.T) {
	rc := baseRC()
	rc.SetTokenExtra("cache_hit_tokens", 200) // canonical-keyed
	rc.TokenExtras["anthropic_ephemeral_5m_input_tokens"] = 148
	rc.TokenExtras["anthropic_ephemeral_1h_input_tokens"] = 100
	rc.TokenExtras["openai_accepted_prediction_tokens"] = 12
	rc.VendorExtras = map[string]string{
		"service_tier":       "priority",
		"system_fingerprint": "fp_abc123",
	}

	e := BuildUsageEvent(rc)
	checks := map[string]int64{
		"cache_hit_tokens":                    200,
		"anthropic_ephemeral_5m_input_tokens": 148,
		"anthropic_ephemeral_1h_input_tokens": 100,
		"openai_accepted_prediction_tokens":   12,
	}
	for k, want := range checks {
		if got := e.TokenExtras[k]; got != want {
			t.Errorf("TokenExtras[%q]=%d, want %d", k, got, want)
		}
	}
	if got := e.VendorExtras["service_tier"]; got != "priority" {
		t.Errorf("VendorExtras[service_tier]=%q, want priority", got)
	}
	if got := e.VendorExtras["system_fingerprint"]; got != "fp_abc123" {
		t.Errorf("VendorExtras[system_fingerprint]=%q, want fp_abc123", got)
	}
}

// NOTE: TestBuildUsageEvent_V2_RoutingFacts and TestBuildUsageEvent_NewClientFields
// were removed in audit Phase 5 (2026-05-24) — UsageEvent no longer carries
// routing facts (ActualModel/FallbackChain/AccountID) or client attribution
// (RequesterIP/UserAgent/APIPath/AppName/SessionID/InboundProtocol/IsStream).
// Those live on RequestEvent now; consumers join by request_id. CallType is
// retained on UsageEvent because price tables differ per call type.

func TestBuildUsageEvent_MetadataAndTags(t *testing.T) {
	rc := baseRC()
	rc.Metadata = map[string]string{"env": "prod"}
	rc.Tags = []string{"team-a", "priority:high"}
	e := BuildUsageEvent(rc)
	if e.Metadata["env"] != "prod" {
		t.Errorf("Metadata.env: %q", e.Metadata["env"])
	}
	if len(e.Tags) != 2 || e.Tags[0] != "team-a" {
		t.Errorf("Tags: %v", e.Tags)
	}
}

// TestBuildUsageEvent_UpstreamReconciliation pins the fields billing
// uses for reconciliation against the upstream — narrowed in Phase 5
// from the larger UpstreamExecution/QualityFields tests.
func TestBuildUsageEvent_UpstreamReconciliation(t *testing.T) {
	rc := baseRC()
	rc.UpstreamRequestID = "upstream-req-789"
	rc.ResponseID = "upstream-response-456"
	rc.UpstreamKeyID = "provider-credential-123"
	rc.IsIdempotentReplay = true
	e := BuildUsageEvent(rc)
	if e.UpstreamRequestID != "upstream-req-789" {
		t.Errorf("UpstreamRequestID: %q", e.UpstreamRequestID)
	}
	if !e.IsIdempotentReplay {
		t.Error("IsIdempotentReplay should be true")
	}
	if e.UpstreamResponseID != "upstream-response-456" {
		t.Errorf("UpstreamResponseID: %q", e.UpstreamResponseID)
	}
	if e.ProviderCredentialRef != "provider-credential-123" {
		t.Errorf("ProviderCredentialRef: %q", e.ProviderCredentialRef)
	}
}

func TestBuildUsageEvent_UsageEvidenceClassification(t *testing.T) {
	tests := []struct {
		name                  string
		configure             func(*model.RequestContext)
		wantSource            string
		wantStatus            string
		wantTerminalFrameSeen bool
		wantReconciliation    bool
	}{
		{
			name: "complete provider terminal usage",
			configure: func(rc *model.RequestContext) {
				rc.TokenSource = "provider"
				rc.ExecutedOutboundProtocol = "anthropic"
				rc.StreamEndReason = model.StreamEndNormal
				rc.SSETerminalFrameSeen = true
				rc.SSETerminalUsage = &model.SSETerminalUsageSnapshot{
					OutboundProtocol:                 "anthropic",
					ProviderUsageComplete:            true,
					InputTokensReported:              true,
					OutputTokensReported:             true,
					CacheReadInputTokensReported:     true,
					CacheCreationInputTokensReported: true,
				}
			},
			wantSource:            "provider_terminal",
			wantStatus:            "complete",
			wantTerminalFrameSeen: true,
			wantReconciliation:    false,
		},
		{
			name: "partial provider terminal usage",
			configure: func(rc *model.RequestContext) {
				rc.TokenSource = "estimated"
				rc.ExecutedOutboundProtocol = "anthropic"
				rc.StreamEndReason = model.StreamEndNormal
				rc.SSETerminalFrameSeen = true
				rc.SSETerminalUsage = &model.SSETerminalUsageSnapshot{
					OutboundProtocol:     "anthropic",
					InputTokensReported:  true,
					OutputTokensReported: false,
				}
			},
			wantSource:            "gateway_estimate",
			wantStatus:            "partial",
			wantTerminalFrameSeen: true,
			wantReconciliation:    true,
		},
		{
			name: "missing provider usage",
			configure: func(rc *model.RequestContext) {
				rc.InputTokens = 0
				rc.OutputTokens = 0
				rc.TotalTokens = 0
				rc.TokenSource = ""
				rc.ExecutedOutboundProtocol = "anthropic"
				rc.StreamEndReason = model.StreamEndTruncated
			},
			wantSource:         "unknown",
			wantStatus:         "missing",
			wantReconciliation: true,
		},
		{
			name: "invalid provider terminal usage",
			configure: func(rc *model.RequestContext) {
				rc.TokenSource = "estimated"
				rc.ExecutedOutboundProtocol = "anthropic"
				rc.StreamEndReason = model.StreamEndNormal
				rc.SSETerminalFrameSeen = true
				rc.SSETerminalUsage = &model.SSETerminalUsageSnapshot{
					OutboundProtocol:       "anthropic",
					InvalidCoreUsageFields: 1,
					InputTokensReported:    true,
					OutputTokensReported:   true,
				}
			},
			wantSource:            "gateway_estimate",
			wantStatus:            "invalid",
			wantTerminalFrameSeen: true,
			wantReconciliation:    true,
		},
		{
			name: "estimated fallback is never complete evidence",
			configure: func(rc *model.RequestContext) {
				rc.TokenSource = "estimated"
				rc.ExecutedOutboundProtocol = "openai"
				rc.StreamEndReason = model.StreamEndTruncated
			},
			wantSource:         "gateway_estimate",
			wantStatus:         "missing",
			wantReconciliation: true,
		},
		{
			name: "legacy OpenAI provider source temporarily remains complete without snapshot",
			configure: func(rc *model.RequestContext) {
				rc.TokenSource = "provider"
				rc.ExecutedOutboundProtocol = "openai"
				rc.StreamEndReason = model.StreamEndNormal
			},
			wantSource:         "provider_terminal",
			wantStatus:         "complete",
			wantReconciliation: false,
		},
		{
			name: "legacy Gemini provider source temporarily remains complete without snapshot",
			configure: func(rc *model.RequestContext) {
				rc.TokenSource = "provider"
				rc.ExecutedOutboundProtocol = "gemini"
				rc.StreamEndReason = ""
			},
			wantSource:         "provider_response",
			wantStatus:         "complete",
			wantReconciliation: false,
		},
		{
			name: "legacy OpenAI truncated stream remains partial without snapshot",
			configure: func(rc *model.RequestContext) {
				rc.TokenSource = "provider"
				rc.ExecutedOutboundProtocol = "openai"
				rc.StreamEndReason = model.StreamEndTruncated
				rc.SSETerminalFrameSeen = false
			},
			wantSource:         "provider_terminal",
			wantStatus:         "partial",
			wantReconciliation: true,
		},
		{
			name: "legacy Gemini client disconnect remains partial without snapshot",
			configure: func(rc *model.RequestContext) {
				rc.TokenSource = "provider"
				rc.ExecutedOutboundProtocol = "gemini"
				rc.StreamEndReason = model.StreamEndClientDisconnect
				rc.SSETerminalFrameSeen = false
			},
			wantSource:         "provider_terminal",
			wantStatus:         "partial",
			wantReconciliation: true,
		},
		{
			name: "legacy Gemini client disconnect after terminal remains complete without snapshot",
			configure: func(rc *model.RequestContext) {
				rc.TokenSource = "provider"
				rc.ExecutedOutboundProtocol = "gemini"
				rc.StreamEndReason = model.StreamEndClientDisconnect
				rc.SSETerminalFrameSeen = true
			},
			wantSource:            "provider_terminal",
			wantStatus:            "complete",
			wantTerminalFrameSeen: true,
			wantReconciliation:    false,
		},
		{
			name: "Anthropic provider source without independent snapshot stays unverified",
			configure: func(rc *model.RequestContext) {
				rc.TokenSource = "provider"
				rc.ExecutedOutboundProtocol = "anthropic"
				rc.StreamEndReason = model.StreamEndNormal
			},
			wantSource:         "provider_terminal",
			wantStatus:         "unverified",
			wantReconciliation: true,
		},
		{
			name: "provider label without protocol evidence is unverified",
			configure: func(rc *model.RequestContext) {
				rc.TokenSource = "provider"
				rc.ExecutedOutboundProtocol = ""
				rc.UpstreamProtocol = ""
			},
			wantSource:         "provider_response",
			wantStatus:         "unverified",
			wantReconciliation: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc := baseRC()
			tt.configure(rc)
			e := BuildUsageEvent(rc)
			if e.UsageEvidence == nil {
				t.Fatal("UsageEvidence=nil on newly built event")
			}
			if e.UsageEvidence.Source != tt.wantSource || e.UsageEvidence.Status != tt.wantStatus {
				t.Fatalf("UsageEvidence=%+v, want source=%q status=%q", e.UsageEvidence, tt.wantSource, tt.wantStatus)
			}
			if e.UsageEvidence.TerminalFrameSeen != tt.wantTerminalFrameSeen {
				t.Errorf("TerminalFrameSeen=%t, want %t", e.UsageEvidence.TerminalFrameSeen, tt.wantTerminalFrameSeen)
			}
			if e.ProviderReconciliationRequired == nil || *e.ProviderReconciliationRequired != tt.wantReconciliation {
				t.Errorf("ProviderReconciliationRequired=%v, want %t", e.ProviderReconciliationRequired, tt.wantReconciliation)
			}
		})
	}
}

func TestBuildUsageEvent_WireAlwaysCarriesEvidenceVerdict(t *testing.T) {
	raw, err := json.Marshal(BuildUsageEvent(baseRC()))
	if err != nil {
		t.Fatalf("marshal UsageEvent: %v", err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("decode UsageEvent: %v", err)
	}
	if _, ok := wire["usage_evidence"]; !ok {
		t.Fatalf("usage_evidence absent from new UsageEvent wire: %s", raw)
	}
	if _, ok := wire["provider_reconciliation_required"]; !ok {
		t.Fatalf("provider_reconciliation_required absent from new UsageEvent wire: %s", raw)
	}
}

func TestBuildUsageEvent_AbsentTokenSourceCannotBecomeCompleteEvidence(t *testing.T) {
	rc := baseRC() // positive totals trigger the legacy TokenSource="provider" fallback
	rc.TokenSource = ""
	e := BuildUsageEvent(rc)

	if e.TokenSource != "provider" {
		t.Fatalf("legacy TokenSource fallback changed: got %q", e.TokenSource)
	}
	if e.UsageEvidence == nil || e.ProviderReconciliationRequired == nil ||
		e.UsageEvidence.Status == "complete" || !*e.ProviderReconciliationRequired {
		t.Fatalf("missing source provenance must not be represented as complete evidence: %+v", e)
	}
}

func TestBuildUsageEvent_Timing(t *testing.T) {
	rc := baseRC()
	before := time.Now().UnixNano()
	e := BuildUsageEvent(rc)
	after := time.Now().UnixNano()

	if e.StartTime != rc.StartTime.UnixNano() {
		t.Errorf("StartTime mismatch")
	}
	if e.EndTime < before || e.EndTime > after {
		t.Errorf("EndTime should be between before (%d) and after (%d), got %d", before, after, e.EndTime)
	}
	// LatencyMs is intentionally NOT a field on UsageEvent — consumers
	// derive it from EndTime - StartTime. See
	// memory feedback_event_facts_only.
	if e.Ts <= 0 {
		t.Errorf("Ts should be a positive nanosecond timestamp, got %d", e.Ts)
	}
}

// TestBuildUsageEvent_BillingDimensions pins the request-derived fields
// that affect price computation. MessageCount / HasToolCalls /
// ModelParameters were removed in Phase 5 — they're request facts, not
// billing inputs. HasVision stays (vision-token rates differ).
func TestBuildUsageEvent_BillingDimensions(t *testing.T) {
	rc := baseRC()
	rc.HasVision = true
	rc.EndUser = "user@example.com"
	e := BuildUsageEvent(rc)
	if !e.HasVision {
		t.Error("HasVision should be true")
	}
	if e.EndUser != "user@example.com" {
		t.Errorf("EndUser: %q", e.EndUser)
	}
}

// NOTE: TestBuildUsageEvent_RoutingAndKeyLayering and
// TestBuildUsageEvent_ModuleTrace removed in audit Phase 5 (2026-05-24)
// — routing chain + module trace live on RequestEvent now. The remaining
// key layering coverage (KeyType / ParentKeyID / PolicyIDs) belongs to
// RequestEvent.Base tests.

// Design ref: 测试用例 5.4.2 event_id 唯一
func TestBuildUsageEvent_UniqueIDs(t *testing.T) {
	rc := model.NewRequestContext(60000)
	e1 := BuildUsageEvent(rc)
	e2 := BuildUsageEvent(rc)

	if e1.EventID == e2.EventID {
		t.Error("expected unique EventIDs")
	}
}

// NOTE: TestBuildErrorEvent_* removed in audit Phase 7B (2026-05-24) —
// BuildErrorEvent retired entirely (failure detail rides RequestEvent.Error
// + Decision.Attempts[] now).

func TestBuildUsageEvent_PopulatesLabels(t *testing.T) {
	rc := baseRC()
	rc.ScopeAttrs = map[string]string{
		"tenant":    "tenant-1",
		"workspace": "engineering",
		"app":       "billing-app",
	}
	e := BuildUsageEvent(rc)
	if len(e.Labels) != 3 {
		t.Fatalf("Labels should have 3 entries, got %d: %v", len(e.Labels), e.Labels)
	}
	if e.Labels["tenant"] != "tenant-1" || e.Labels["workspace"] != "engineering" || e.Labels["app"] != "billing-app" {
		t.Fatalf("Labels mismatch: %v", e.Labels)
	}
	// Defensive copy — mutating event labels must not affect rc.
	e.Labels["tenant"] = "MUTATED"
	if rc.ScopeAttrs["tenant"] != "tenant-1" {
		t.Fatalf("event Labels must be a defensive copy; rc.ScopeAttrs was mutated to %q", rc.ScopeAttrs["tenant"])
	}
}

func TestBuildUsageEvent_NilLabelsWhenEmpty(t *testing.T) {
	rc := baseRC()
	rc.ScopeAttrs = nil // explicitly clear so we can assert Labels stays nil
	e := BuildUsageEvent(rc)
	if e.Labels != nil {
		t.Fatalf("Labels should be nil when rc.ScopeAttrs empty (omitempty), got %v", e.Labels)
	}
}

// 2026-05-18 (PR-22E): TestBuildUsageEvent_AllowanceBindings* removed —
// AllowanceBindings field is gone from both KeyMeta and UsageEvent.
// BalanceGate (gw:key_balance Hash) replaced the gw:allow:* multi-binding
// admission scheme.

// PR-22AN.15: multi-binding providers (Zhipu glm/glm_coding/anthropic
// behind one ProviderID) need resolved_api_type in UsageEvent so cost
// attribution + analytics can slice by protocol. Empty for legacy
// single-protocol providers and pre-AN.4 events.
func TestBuildUsageEvent_ResolvedApiType_FromExecutedField(t *testing.T) {
	rc := baseRC()
	rc.ExecutedApiType = "anthropic" // executor stamps this from plan.ResolvedApiType
	e := BuildUsageEvent(rc)
	if e.ResolvedApiType != "anthropic" {
		t.Errorf("ResolvedApiType: want %q, got %q", "anthropic", e.ResolvedApiType)
	}
}

func TestBuildUsageEvent_ResolvedApiType_FallsBackToExecutedOutboundProtocol(t *testing.T) {
	rc := baseRC()
	rc.ExecutedApiType = ""
	rc.ExecutedOutboundProtocol = "anthropic"
	e := BuildUsageEvent(rc)
	if e.ResolvedApiType != "anthropic" {
		t.Errorf("ResolvedApiType: want executed outbound protocol %q, got %q", "anthropic", e.ResolvedApiType)
	}
}

func TestBuildUsageEvent_ResolvedApiType_EmptyWhenNotSet(t *testing.T) {
	rc := baseRC()
	// ExecutedApiType not set — pre-AN.4 path or single-protocol provider.
	e := BuildUsageEvent(rc)
	if e.ResolvedApiType != "" {
		t.Errorf("ResolvedApiType must be empty when ExecutedApiType isn't set; got %q", e.ResolvedApiType)
	}
}

// Envelope identity — billing strict-validates UsageEvent on
// event_type=="usage" && version=="v2" (post-BUG-16 schema where
// cache/reasoning/audio counts live in token_extras instead of canonical
// top-level fields). Without these wire fields the message gets
// silently dropped as `event_type_missing`. See
// docs/2026-05-21-schema-evolution-audit.md §4 P0-1.
func TestBuildUsageEvent_EnvelopeFields(t *testing.T) {
	rc := baseRC()
	e := BuildUsageEvent(rc)

	if e.EventType != model.UsageEventType {
		t.Errorf("EventType=%q, want %q", e.EventType, model.UsageEventType)
	}
	if e.Version != model.UsageEventVersion {
		t.Errorf("Version=%q, want %q", e.Version, model.UsageEventVersion)
	}

	// Wire-level: envelope must serialize at top level (no omitempty),
	// otherwise zero-value default would suppress the field and billing
	// strict-validation skips the message.
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := string(top["event_type"]); got != `"usage"` {
		t.Errorf("wire event_type=%s, want \"usage\"", got)
	}
	if got := string(top["version"]); got != `"v2"` {
		t.Errorf("wire version=%s, want \"v2\"", got)
	}
}

// NOTE: TestBuildUsageEvent_PopulatesRegionFromProcessRegion removed in
// audit Phase 5 (2026-05-24) — UsageEvent.Region dropped. Region is a
// routing fact; consumers needing it join RequestEvent.Decision.Region.

// BuildUsageEvent must defensively clone all map/slice fields it pulls off
// rc. BufferedEmitter ships UsageEvent through a channel + async drain
// goroutine, and postProcess runs eventually-consistent updates AFTER
// EmitTerminalFacts returns — anything that mutates rc.Metadata / Tags
// in that window would otherwise leak into the already-built event.
// PolicyIDs / ModelParameters dropped from UsageEvent in Phase 5, but
// Metadata + Tags retained for business-tagged billing.
func TestBuildUsageEvent_DefensivelyClonesMutableFields(t *testing.T) {
	rc := baseRC()
	rc.Metadata = map[string]string{"cost_center": "team-1"}
	rc.Tags = []string{"env-prod"}

	e := BuildUsageEvent(rc)

	rc.Metadata["cost_center"] = "MUTATED"
	rc.Tags[0] = "MUTATED"
	rc.Metadata["added_after"] = "should-not-appear"

	if got := e.Metadata["cost_center"]; got != "team-1" {
		t.Errorf("Metadata not cloned: got %q after rc mutation", got)
	}
	if _, exists := e.Metadata["added_after"]; exists {
		t.Errorf("Metadata map not cloned: post-build rc additions leaked into event")
	}
	if got := e.Tags[0]; got != "env-prod" {
		t.Errorf("Tags not cloned: got %q after rc mutation", got)
	}
}

// ---- W3C trace_id propagation to event Labels (audit §7 #1) ----
//
// rc.TraceID (extracted by TracePropagationMiddleware from the inbound
// traceparent header) must surface on every event's Labels["trace_id"] so
// external OTEL/Tempo/Jaeger systems can join distributed traces with
// gateway events. Tests pin that contract at the event-build boundary
// — once Labels is stamped here, every downstream sink (Kafka / Redis /
// log) carries the same key.

func TestCloneScopeLabels_StampsTraceIDFromRC(t *testing.T) {
	rc := &model.RequestContext{
		TraceID: "0af7651916cd43dd8448eb211c80319c",
	}
	labels := cloneScopeLabels(rc)
	if labels["trace_id"] != "0af7651916cd43dd8448eb211c80319c" {
		t.Errorf("labels[trace_id] = %q, want value from rc.TraceID", labels["trace_id"])
	}
}

func TestCloneScopeLabels_EmptyTraceID_NoTraceIDKey(t *testing.T) {
	rc := &model.RequestContext{
		ScopeAttrs: map[string]string{"tenant_id": "t1"},
	}
	labels := cloneScopeLabels(rc)
	if _, ok := labels["trace_id"]; ok {
		t.Errorf("empty rc.TraceID should not add trace_id key, got %+v", labels)
	}
}

func TestCloneScopeLabels_RCTraceIDOverridesScopeAttrsTraceID(t *testing.T) {
	// rc.TraceID is the W3C-extracted value (authoritative). If a publisher
	// somehow stuffed "trace_id" into ScopeAttrs (out-of-spec), the W3C
	// value wins to prevent confused-deputy join breakage.
	rc := &model.RequestContext{
		ScopeAttrs: map[string]string{"trace_id": "from-scope", "tenant_id": "t1"},
		TraceID:    "0af7651916cd43dd8448eb211c80319c",
	}
	labels := cloneScopeLabels(rc)
	if labels["trace_id"] != "0af7651916cd43dd8448eb211c80319c" {
		t.Errorf("rc.TraceID must override ScopeAttrs[trace_id], got %q", labels["trace_id"])
	}
	if labels["tenant_id"] != "t1" {
		t.Errorf("other ScopeAttrs preserved, got %q", labels["tenant_id"])
	}
}

func TestBuildUsageEvent_LabelsCarryTraceID(t *testing.T) {
	rc := baseRC()
	rc.TraceID = "0af7651916cd43dd8448eb211c80319c"
	ev := BuildUsageEvent(rc)
	if ev.Labels["trace_id"] != "0af7651916cd43dd8448eb211c80319c" {
		t.Errorf("UsageEvent.Labels[trace_id] = %q, want from rc.TraceID", ev.Labels["trace_id"])
	}
}

// TestUsageEvent_FieldSet_MinimalCore pins the post-Phase 5 UsageEvent field
// set (audit doc 2026-05-24 §10.3): billing / metering projection only.
// New fields require a documented billing consumer; "might be useful for
// downstream" is not sufficient — that's what RequestEvent is for.
//
// Touching this list = touching the wire contract. Update the audit doc
// and follow the event-schema evolution rules for compatible additions.
func TestUsageEvent_FieldSet_MinimalCore(t *testing.T) {
	want := map[string]bool{
		// envelope
		"EventType": true, "Version": true, "EventID": true, "RequestID": true, "Ts": true,
		// attribution (the six internal-service fields are v2 tombstones)
		"KeyID": true, "APIKeyID": true, "VirtualKeyID": true,
		"AuthType": true, "Source": true, "Service": true, "UserID": true, "TenantID": true,
		"EndUser": true,
		// business labels
		"Labels": true, "Metadata": true, "Tags": true,
		// billing dimensions
		"Model": true, "Provider": true, "UpstreamModel": true,
		"CallType": true, "HasVision": true, "ResolvedApiType": true,
		// token metering (§10.3 core)
		"PromptTokens": true, "CompletionTokens": true, "TotalTokens": true,
		"TokenSource": true, "EstimatedTotal": true,
		// InputTokenSource / OutputTokenSource (2026-10-15): billing 消费方是
		// codesphere-billing 的部分结算政策 —— token_source=estimated 时按
		// 字段级 provenance 独立结算 prompt 侧（provider / estimated_local
		// 可结，estimated 不可结），修复流式中断把确定性 input 连坐归零
		// （unsafe_estimated_usage 整单 $0，网关净亏 prompt 成本）。
		"InputTokenSource": true, "OutputTokenSource": true,
		"TokenExtras": true, "VendorExtras": true,
		// settlement (§10.3 core)
		"QuotaSettlement": true,
		// usage_semantic: billing/ops protocol family (openai_chat covers
		// Doubao/Zhipu/DeepSeek/Kimi). Orthogonal to TokenSource.
		"UsageSemantic": true,
		// settlement_reason: why this request is (not) customer-settleable.
		// Billing keeps CUSTOMER_PROTECTIVE_ZERO on estimated; this field
		// is the explicit reason so consumers do not infer from disconnect_stage.
		"SettlementReason": true,
		// status (drives skip / charge decision)
		"Status": true, "StatusCode": true,
		// skip-charge condition
		"IsIdempotentReplay": true,
		// reconciliation join
		"UpstreamRequestID": true, "UpstreamResponseID": true,
		"UpstreamCorrelationID": true, "UpstreamCorrelationMode": true,
		"UpstreamStarted": true, "ResponseStarted": true,
		"ProviderCredentialRef": true, "ProviderAccountRef": true,
		"ProducerBuildSHA": true, "ProviderUsageHash": true, "StreamEndReason": true,
		"UsageEvidence":                  true,
		"ProviderReconciliationRequired": true,
		// IsStream 的 billing 消费方（本门禁要求"documented billing consumer"）：
		// billing 的 provisional-exposure writer 只在 is_stream === false 时登记
		// 平台暂估敞口（非流式超时/客户端取消导致上游已产 token 但未完整投递）。
		// 它**不能**用 StreamEndReason 推断：该字段 rc 级赋值分散 12 处、重试时会被
		// 主动清空，"出口必非空"依赖 sse_transport 出口兜底与所有早退路径都不带正
		// output，是每次改动都要重审的推断。缺失 ≠ false（缺失=旧 producer，须排除）。
		"IsStream": true,
		// billing time bounds
		"StartTime": true, "EndTime": true,
		// open extension
		"Attributes": true,
	}

	var ev model.UsageEvent
	rt := reflect.TypeOf(ev)
	got := make(map[string]bool, rt.NumField())
	for i := 0; i < rt.NumField(); i++ {
		got[rt.Field(i).Name] = true
	}

	for f := range want {
		if !got[f] {
			t.Errorf("required field missing from UsageEvent: %s", f)
		}
	}
	for f := range got {
		if !want[f] {
			t.Errorf("unexpected field on UsageEvent (must be billing-justified): %s", f)
		}
	}
	if t.Failed() {
		t.Logf("expected %d fields, got %d", len(want), len(got))
	}
}
