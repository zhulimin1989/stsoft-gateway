package observe

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
)

// EE-1 / RequestEvent enrichment: Base.Labels mirrors rc.ScopeAttrs —
// reporting reading RequestEvent reaches the same consumption-context
// view without joining KeyMeta. (AllowanceBindings half of this contract
// removed in PR-22E along with the field.)
//
// Spec: docs/网关企业级标准_数据体系与代码差距分析_2026-05-13.md §10.3
func TestBuildRequestEvent_Base_Labels(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-labels"
	rc.ScopeAttrs = map[string]string{
		"tenant_id":    "t-1",
		"workspace_id": "ws-1",
		"cost_center":  "R&D",
	}
	rc.StatusCode = 200
	rc.StartTime = time.Now()

	event := BuildRequestEvent(rc)
	if event.Base.Labels["cost_center"] != "R&D" {
		t.Fatalf("Labels not propagated, got %+v", event.Base.Labels)
	}
}

func TestBuildRequestEvent_ResponsePathAndPatchedFields(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-response-path"
	rc.StartTime = time.Now()
	rc.StatusCode = 200
	rc.ResponseTransformMode = "contract_patch"
	rc.ResponsePatchedFields = []string{"usage.prompt_tokens_details.cached_tokens"}
	rc.ResponseDroppedFields = []string{"debug_field"}
	rc.ResponseSizeBytes = 123

	event := BuildRequestEvent(rc)
	if event == nil {
		t.Fatal("BuildRequestEvent returned nil")
	}
	if event.Usage.ResponsePath != "contract_patch" {
		t.Fatalf("ResponsePath=%q, want contract_patch", event.Usage.ResponsePath)
	}
	if len(event.Usage.PatchedFields) != 1 || event.Usage.PatchedFields[0] != "usage.prompt_tokens_details.cached_tokens" {
		t.Fatalf("PatchedFields=%v", event.Usage.PatchedFields)
	}
	if len(event.Usage.DroppedFields) != 1 || event.Usage.DroppedFields[0] != "debug_field" {
		t.Fatalf("DroppedFields=%v", event.Usage.DroppedFields)
	}

	rc.ResponsePatchedFields[0] = "mutated"
	rc.ResponseDroppedFields[0] = "mutated"
	if event.Usage.PatchedFields[0] == "mutated" || event.Usage.DroppedFields[0] == "mutated" {
		t.Fatalf("event must defensively clone response field slices: %+v", event.Usage)
	}
}

func TestBuildRequestEvent_ProtocolStrategyTrace(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-protocol-strategy"
	rc.StartTime = time.Now()
	rc.StatusCode = 200
	rc.ProtocolStrategyTrace = model.ProtocolStrategyTrace{
		EffectiveProtocolStrategy:       "auto",
		EffectiveProtocolStrategySource: "product_policy",
		EffectiveMaxAllowedLoss:         "low",
		Bridge:                          "responses_to_chat",
		BridgeLossyTier:                 "low",
		Degraded:                        true,
		DegradationSource:               model.ProtocolStrategyDegradationNoNative,
		ReasonCode:                      model.ProtocolStrategyReasonBridgeLowLoss,
	}

	event := BuildRequestEvent(rc)
	if event.Decision.EffectiveMaxAllowedLoss != "low" ||
		event.Decision.BridgeLossyTier != "low" ||
		event.Decision.ReasonCode != model.ProtocolStrategyReasonBridgeLowLoss ||
		!event.Decision.Degraded {
		t.Fatalf("protocol strategy trace not propagated: %+v", event.Decision)
	}
}

func TestBuildRequestEvent_PropagatesWorkspaceID(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-001"
	rc.ClientRequestID = "client-001"
	rc.ScopeAttrs = map[string]string{
		"tenant_id":    "tenant-001",
		"workspace_id": "workspace-001",
		"app_id":       "app-001",
	}
	rc.KeyID = "key-001"
	rc.KeyType = "sub_key"
	rc.ParentKeyID = "parent-001"
	rc.PolicyIDs = []string{"policy-a", "policy-b"}
	rc.ClientIP = "127.0.0.1"
	rc.UserAgent = "sdk-test"
	rc.StatusCode = 200
	rc.StartTime = time.Now().Add(-50 * time.Millisecond)

	event := BuildRequestEvent(rc)
	if event == nil {
		t.Fatal("expected event, got nil")
	}
	if event.Base.Labels["workspace_id"] != "workspace-001" {
		t.Fatalf("expected workspace_id label propagated, got %q", event.Base.Labels["workspace_id"])
	}
	if event.Base.Labels["tenant_id"] != "tenant-001" || event.Base.KeyID != "key-001" {
		t.Fatalf("expected identity fields preserved, got tenant=%q key=%q", event.Base.Labels["tenant_id"], event.Base.KeyID)
	}
}

func TestBuildRequestEvent_EmbedsMatchedPolicySummary(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-002"
	rc.StatusCode = 200
	rc.StartTime = time.Now().Add(-50 * time.Millisecond)
	rc.MatchedPolicies = model.PolicyMatchSet{
		Resolved: true,
		Concurrency: []model.EffectivePolicy{
			testutil.ConcurrencyPolicy("workspace", "w1", 5),
		},
		RateLimit: []model.EffectivePolicy{
			testutil.RateLimitPolicy("rpm", "key", "k1", 100),
		},
	}
	rc.PolicyGate = model.PolicyGateResult{
		Executed:           true,
		Decision:           "pass",
		CheckedComponents:  []string{"rate_limit", "concurrency"},
		MatchedPolicyTotal: 2,
		Components: []model.PolicyGateComponentResult{
			{
				Component: "rate_limit",
				Checker:   "combined_rate_limiter",
				Decision:  "pass",
				PolicyIDs: []string{"rl.key.k1.rpm"},
			},
			{
				Component:  "concurrency",
				Checker:    "concurrency_checker",
				Decision:   "pass",
				PolicyIDs:  []string{"cc.workspace.w1"},
				LeaseDelta: 1,
			},
		},
	}
	rc.ProviderGate = model.PolicyGateResult{
		Executed:           true,
		Decision:           "pass",
		CheckedComponents:  []string{"provider_tpm"},
		MatchedPolicyTotal: 1,
		Components: []model.PolicyGateComponentResult{{
			Component: "provider_tpm",
			Checker:   "combined_provider_gate",
			Decision:  "pass",
			PolicyIDs: []string{"rl.provider.openai.tpm"},
		}},
	}

	event := BuildRequestEvent(rc)
	if event == nil {
		t.Fatal("expected event, got nil")
	}
	if event.Decision.MatchedPolicies == nil {
		t.Fatal("expected matched policy summary to be embedded")
	}
	if event.Decision.MatchedPolicies.TotalCount != 2 {
		t.Fatalf("expected 2 matched policies, got %d", event.Decision.MatchedPolicies.TotalCount)
	}
	if len(event.Decision.MatchedPolicies.ConcurrencyPolicyIDs) != 1 {
		t.Fatalf("expected 1 matched concurrency policy, got %d", len(event.Decision.MatchedPolicies.ConcurrencyPolicyIDs))
	}
	if len(event.Decision.MatchedPolicies.RateLimitPolicyIDs) != 1 {
		t.Fatalf("expected 1 matched rate-limit policy, got %d", len(event.Decision.MatchedPolicies.RateLimitPolicyIDs))
	}
	if event.Decision.PolicyGate == nil {
		t.Fatal("expected policy gate result to be embedded")
	}
	if event.Decision.PolicyGate.Decision != "pass" {
		t.Fatalf("expected policy gate pass, got %q", event.Decision.PolicyGate.Decision)
	}
	if len(event.Decision.PolicyGate.CheckedComponents) != 2 {
		t.Fatalf("expected 2 checked components, got %d", len(event.Decision.PolicyGate.CheckedComponents))
	}
	if len(event.Decision.PolicyGate.Components) != 2 {
		t.Fatalf("expected 2 policy gate component results, got %d", len(event.Decision.PolicyGate.Components))
	}
	if event.Decision.PolicyGate.Components[1].LeaseDelta != 1 {
		t.Fatalf("expected concurrency lease delta 1, got %+v", event.Decision.PolicyGate.Components[1])
	}
	if event.Decision.ProviderGate == nil || event.Decision.ProviderGate.Decision != "pass" {
		t.Fatalf("expected provider gate pass, got %+v", event.Decision.ProviderGate)
	}
}

func TestBuildRequestEvent_EmbedsPolicyDetailsOnError(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-003"
	rc.StatusCode = 429
	rc.StartTime = time.Now().Add(-50 * time.Millisecond)
	rc.FailureStage = "auth"
	rc.FailureType = "rate_limited"
	rc.FailureCode = "rate_limited"
	rc.FailureMessage = "rpm exceeded"
	rc.MatchedPolicies = model.PolicyMatchSet{
		Resolved: true,
		RateLimit: []model.EffectivePolicy{
			testutil.RateLimitPolicy("rpm", "key", "k1", 100),
		},
		Concurrency: []model.EffectivePolicy{
			testutil.ConcurrencyPolicy("workspace", "w1", 2),
		},
	}
	rc.PolicyGate = model.PolicyGateResult{
		Executed:           true,
		Decision:           "reject",
		CheckedComponents:  []string{"concurrency", "rate_limit"},
		FailedComponent:    "rate_limit",
		MatchedPolicyTotal: 2,
		Components: []model.PolicyGateComponentResult{
			{
				Component:  "concurrency",
				Checker:    "concurrency_checker",
				Decision:   "pass",
				PolicyIDs:  []string{"cc.workspace.w1"},
				LeaseDelta: 1,
			},
			{
				Component: "rate_limit",
				Checker:   "combined_rate_limiter",
				Decision:  "reject",
				PolicyIDs: []string{"rl.key.k1.rpm"},
			},
		},
	}
	rc.ProviderGate = model.PolicyGateResult{
		Executed:          true,
		Decision:          "reject",
		CheckedComponents: []string{"provider_account_concurrency"},
		FailedComponent:   "provider_account_concurrency",
		Components: []model.PolicyGateComponentResult{{
			Component: "provider_account_concurrency",
			Checker:   "executor_provider_concurrency",
			Decision:  "reject",
		}},
	}

	event := BuildRequestEvent(rc)
	if event == nil || event.Error == nil {
		t.Fatal("expected error event payload to be built")
	}
	// Audit Phase 4 (2026-05-24): gate results live on Decision only —
	// Error no longer mirrors them. Inspect Decision for policy / provider
	// gate triage data.
	if event.Decision.PolicyGate == nil {
		t.Fatal("expected policy gate details on Decision")
	}
	if event.Decision.PolicyGate.FailedComponent != "rate_limit" {
		t.Fatalf("expected failed component rate_limit, got %q", event.Decision.PolicyGate.FailedComponent)
	}
	if event.Decision.MatchedPolicies == nil {
		t.Fatal("expected matched policy summary on Decision")
	}
	if event.Decision.MatchedPolicies.TotalCount != 2 {
		t.Fatalf("expected 2 matched policies, got %d", event.Decision.MatchedPolicies.TotalCount)
	}
	if len(event.Decision.MatchedPolicies.ConcurrencyPolicyIDs) != 1 {
		t.Fatalf("expected 1 concurrency policy id, got %d", len(event.Decision.MatchedPolicies.ConcurrencyPolicyIDs))
	}
	if event.Decision.ProviderGate == nil || event.Decision.ProviderGate.FailedComponent != "provider_account_concurrency" {
		t.Fatalf("expected provider gate failure details on Decision, got %+v", event.Decision.ProviderGate)
	}
}

// TestBuildRequestEvent_PlannerRejectAttrs_LandInError pins BUG-10
// (2026-05-21): when the planner rejects all routes pre-upstream (e.g.
// the request inferred capability "tools" but no route's Capabilities
// list contained it), the structured filter rejection details must
// surface on event.Error.RejectAttrs so admindebug operators can search
// by request_id and see exactly which capability/param was missing,
// instead of cross-searching ProcessEvent rows.
func TestBuildRequestEvent_PlannerRejectAttrs_LandInError(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-bug10"
	rc.StatusCode = 503
	rc.StartTime = time.Now().Add(-3 * time.Millisecond)
	rc.FailureStage = "routing"
	rc.FailureType = "server_error"
	rc.FailureCode = "capability_no_match"
	rc.FailureMessage = "policy_filter rejected all routes: missing capability tools"
	rc.FailureRejectAttrs = map[string]any{
		"reason":             "capability_no_match",
		"filtered_by":        "policy_filter",
		"requested_model":    "kimi-k2.6",
		"missing_capability": "tools",
		"route_capabilities": []string{"chat"},
	}

	event := BuildRequestEvent(rc)
	if event == nil || event.Error == nil {
		t.Fatal("expected failure event")
	}
	if event.Error.RejectAttrs == nil {
		t.Fatalf("RejectAttrs must be populated from rc.FailureRejectAttrs; got nil")
	}
	if event.Error.RejectAttrs["missing_capability"] != "tools" {
		t.Errorf("missing_capability must be 'tools' (incident: kimi-k2.6 + tools rejected); got %v",
			event.Error.RejectAttrs["missing_capability"])
	}
	if event.Error.RejectAttrs["filtered_by"] != "policy_filter" {
		t.Errorf("filtered_by must surface the rejecting filter name; got %v",
			event.Error.RejectAttrs["filtered_by"])
	}
	// Mutation guard: rejecting the same map from rc must not mutate event's
	// copy (we cloneAnyMap on the way in). Tweak rc, verify event unchanged.
	rc.FailureRejectAttrs["missing_capability"] = "MUTATED"
	if event.Error.RejectAttrs["missing_capability"] != "tools" {
		t.Errorf("event.RejectAttrs must be a deep copy; mutation of rc leaked through")
	}
}

// TestBuildRequestEvent_UpstreamStatusCode_UsesAttemptTruth pins BUG-8
// (2026-05-21): builder must read `event.Error.UpstreamStatusCode` from
// the last failure attempt's StatusCode, NOT from rc.FailureUpstreamStatus.
//
// Background: transport.go stamps the upstream's real 401 into
// rc.FailureUpstreamStatus first; then responder.go calls MarkFailure
// again with apiErr.HTTPStatus (the gateway's outbound 502 after error
// translation). The latest writer wins → rc.FailureUpstreamStatus ends
// up as 502, contradicting the field name and contradicting
// attempts[0].StatusCode (still 401) + ErrorEvent.StatusCode (also 401).
//
// Operators saw "upstream_status_code: 502" + "attempts[0].status_code:
// 401" in the same event and couldn't tell which was truthful → root
// cause pointed wrong way. Fix: prefer last failure attempt for the
// builder's UpstreamStatusCode.
func TestBuildRequestEvent_UpstreamStatusCode_UsesAttemptTruth(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-bug8"
	rc.StatusCode = 502 // gateway's client-facing status
	rc.StartTime = time.Now().Add(-5 * time.Millisecond)
	rc.FailureStage = "response"
	rc.FailureType = "server_error"
	rc.FailureCode = "upstream_key_invalid"
	rc.FailureMessage = "Upstream rejected gateway credentials"
	// Simulate the post-2026-05-21 BUG-7-fixed flow:
	//   transport sets FailureUpstreamStatus = 401 (upstream's real return)
	//   responder later calls MarkFailure(..., 502) and overwrites to 502
	// So the corrupted RC field now holds 502, but the attempt still has
	// the truthful 401 — builder must trust the attempt.
	rc.FailureUpstreamStatus = 502
	rc.EventAttempts = []model.RequestEventAttempt{{
		AttemptIndex: 1,
		ProviderID:   "other",
		Status:       "failure",
		StatusCode:   401, // upstream really returned 401
		ErrorClass:   string(model.ErrClassAuthInvalidKey),
	}}

	event := BuildRequestEvent(rc)
	if event == nil || event.Error == nil {
		t.Fatal("expected failure event")
	}
	if event.Error.UpstreamStatusCode != 401 {
		t.Errorf("UpstreamStatusCode must mirror upstream's truthful return (401 from attempts), got %d (corrupted RC value %d)",
			event.Error.UpstreamStatusCode, rc.FailureUpstreamStatus)
	}
}

// TestBuildRequestEvent_UpstreamStatusCode_FallsBackWhenNoAttempts:
// for routing-stage / planner failures where no upstream attempt was
// ever made, EventAttempts is empty and the builder falls back to
// rc.FailureUpstreamStatus. That fallback represents "where the
// failure landed" (e.g., 503 for planner reject), which is acceptable
// because there's no truer source.
func TestBuildRequestEvent_UpstreamStatusCode_FallsBackWhenNoAttempts(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-bug8-fallback"
	rc.StatusCode = 503
	rc.StartTime = time.Now().Add(-5 * time.Millisecond)
	rc.FailureStage = "routing"
	rc.FailureType = "server_error"
	rc.FailureCode = "no_available_provider"
	rc.FailureMessage = "no plans"
	rc.FailureUpstreamStatus = 503
	// EventAttempts intentionally empty — planner rejected before upstream

	event := BuildRequestEvent(rc)
	if event == nil || event.Error == nil {
		t.Fatal("expected failure event")
	}
	if event.Error.UpstreamStatusCode != 503 {
		t.Errorf("with no attempts, must fall back to FailureUpstreamStatus=503, got %d",
			event.Error.UpstreamStatusCode)
	}
}

// TestBuildRequestEvent_UpstreamStatusCode_PrefersLastFailureAttempt:
// multi-attempt scenario — fallback chain where attempt 1 hit 401,
// attempt 2 hit 503, attempt 3 hit 401. Builder should use attempt 3's
// 401 (the last-failure-wins matches "attempts walk left-to-right; last
// one is the final state when result is nil").
func TestBuildRequestEvent_UpstreamStatusCode_PrefersLastFailureAttempt(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-bug8-multi"
	rc.StatusCode = 502
	rc.StartTime = time.Now().Add(-5 * time.Millisecond)
	rc.FailureStage = "upstream"
	rc.FailureType = "server_error"
	rc.FailureCode = "upstream_unavailable"
	rc.FailureUpstreamStatus = 502 // corrupted by responder
	rc.EventAttempts = []model.RequestEventAttempt{
		{AttemptIndex: 1, Status: "failure", StatusCode: 401},
		{AttemptIndex: 2, Status: "failure", StatusCode: 503},
		{AttemptIndex: 3, Status: "failure", StatusCode: 401},
	}

	event := BuildRequestEvent(rc)
	if event == nil || event.Error == nil {
		t.Fatal("expected failure event")
	}
	if event.Error.UpstreamStatusCode != 401 {
		t.Errorf("must use last-failure-attempt status (401), got %d", event.Error.UpstreamStatusCode)
	}
}

func TestBuildRequestEvent_RecordsModelResolutionAndFallbackPolicy(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-004"
	rc.StatusCode = 200
	rc.StartTime = time.Now().Add(-20 * time.Millisecond)
	rc.RequestedModel = "gpt-4o-latest"
	rc.Model = "gpt-4o-latest"
	rc.ResolvedModel = "gpt-4o"
	rc.ModelResolution = "alias"
	rc.AllowFallback = true
	rc.RoutingStrategy = "weight"
	rc.RoutingReason = "request_header"
	rc.FallbackPolicy = "request_header"
	allowFallback := true
	rc.RoutePolicy = &model.RoutePolicy{AllowFallback: &allowFallback}

	event := BuildRequestEvent(rc)
	if event == nil {
		t.Fatal("expected event")
	}
	if event.Decision.ResolvedModel != "gpt-4o" || event.Decision.ModelResolution != "alias" {
		t.Fatalf("expected model resolution captured, got %+v", event.Decision)
	}
	if !event.Decision.AllowFallback || event.Decision.FallbackPolicySource != "request_header" {
		t.Fatalf("expected fallback policy captured, got %+v", event.Decision)
	}
	if event.Request.RoutePolicyAllowFallback == nil || !*event.Request.RoutePolicyAllowFallback {
		t.Fatalf("expected request route allow_fallback copied, got %+v", event.Request.RoutePolicyAllowFallback)
	}
}

func TestBuildRequestEvent_AllowFallbackFalseDoesNotFlipFromSource(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-004b"
	rc.StatusCode = 200
	rc.StartTime = time.Now().Add(-20 * time.Millisecond)
	rc.Model = "gpt-4o"
	rc.ResolvedModel = "gpt-4o"
	rc.ModelResolution = "direct"
	rc.AllowFallback = false
	rc.FallbackPolicy = "request_header"

	event := BuildRequestEvent(rc)
	if event == nil {
		t.Fatal("expected event")
	}
	if event.Decision.AllowFallback {
		t.Fatalf("expected allow_fallback=false, got %+v", event.Decision)
	}
	if event.Decision.FallbackPolicySource != "request_header" {
		t.Fatalf("expected request_header source preserved, got %+v", event.Decision)
	}
}

func TestBuildRequestEvent_IncludesProcessRegion(t *testing.T) {
	original := processRegionValue()
	t.Cleanup(func() { SetProcessRegion(original) })
	SetProcessRegion("cn-hz-a")

	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-region"
	rc.StatusCode = 200
	rc.StartTime = time.Now().Add(-10 * time.Millisecond)

	event := BuildRequestEvent(rc)
	if event == nil {
		t.Fatal("expected event")
	}
	if event.Decision.Region != "cn-hz-a" {
		t.Fatalf("expected region cn-hz-a, got %q", event.Decision.Region)
	}
}

func TestBuildRequestEvent_RegionDefaultsToEmpty(t *testing.T) {
	original := processRegionValue()
	t.Cleanup(func() { SetProcessRegion(original) })
	SetProcessRegion("")

	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-no-region"
	rc.StatusCode = 200
	rc.StartTime = time.Now().Add(-10 * time.Millisecond)

	event := BuildRequestEvent(rc)
	if event == nil {
		t.Fatal("expected event")
	}
	if event.Decision.Region != "" {
		t.Fatalf("expected empty region, got %q", event.Decision.Region)
	}
}

func TestBuildRequestEvent_EmbedsDecisionStepCodes(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-steps"
	rc.StatusCode = 200
	rc.StartTime = time.Now().Add(-20 * time.Millisecond)

	RecordDecision(rc, "auth", "auth_chain", "pass", "summary", model.EventPriorityNormal, map[string]any{
		"checker_count": 3,
	})
	RecordDecision(rc, "flow_control", "provider_account_concurrency", "reject", "detail", model.EventPriorityCritical, nil)

	event := BuildRequestEvent(rc)
	if event == nil {
		t.Fatal("expected event")
	}
	if len(event.Decision.Steps) != 2 {
		t.Fatalf("expected 2 decision steps, got %d", len(event.Decision.Steps))
	}
	if got := event.Decision.Steps[0].StepCode; got != "auth.chain" {
		t.Fatalf("expected auth.chain, got %q", got)
	}
	if got := event.Decision.Steps[1].StepCode; got != "flow_control.provider_account_concurrency" {
		t.Fatalf("expected provider account concurrency step code, got %q", got)
	}
}

func TestBuildRequestEvent_RawBodyRefs(t *testing.T) {
	rc := model.NewRequestContext(1000)
	rc.RequestID = "req-raw-ref"
	rc.StatusCode = 200
	rc.AddRawBodyRef(model.RawBodyRef{
		EventID:          "raw-1",
		CaptureKind:      model.RawBodyCaptureClientRequest,
		PayloadStorage:   model.RawBodyStorageInline,
		PayloadSizeBytes: 12,
		PayloadSHA256:    "abc",
	})

	event := BuildRequestEvent(rc)
	if len(event.RawBodyRefs) != 1 {
		t.Fatalf("expected one raw body ref, got %d", len(event.RawBodyRefs))
	}
	if event.RawBodyRefs[0].EventID != "raw-1" || event.RawBodyRefs[0].PayloadSizeBytes != 12 {
		t.Fatalf("unexpected raw body refs: %+v", event.RawBodyRefs)
	}
}

func TestBuildRequestEvent_FieldDispositionRawBodyEventID(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-field-raw"
	rc.AddRawBodyRef(model.RawBodyRef{
		EventID:        "raw-upstream-response",
		CaptureKind:    model.RawBodyCaptureUpstreamResponse,
		PayloadStorage: model.RawBodyStorageExternal,
	})
	rc.RecordFieldDisposition(model.FieldDisposition{
		Direction:   model.FieldDirectionResponse,
		FieldPath:   "$.usage",
		Action:      model.FieldActionExtracted,
		RawBodyKind: string(model.RawBodyCaptureUpstreamResponse),
	})

	event := BuildRequestEvent(rc)
	if len(event.FieldDispositions) != 1 {
		t.Fatalf("expected one field disposition, got %d", len(event.FieldDispositions))
	}
	if got := event.FieldDispositions[0].RawBodyEventID; got != "raw-upstream-response" {
		t.Fatalf("RawBodyEventID=%q, want raw-upstream-response; disposition=%+v", got, event.FieldDispositions[0])
	}
}

// Phase 3 (audit §5.2): RequestEvent.Request must expose the upstream
// wire protocol + the resolved api_type so consumers can answer
// "which protocol family handled this request" without joining UsageEvent.
// These two fields are also the承接面 for the ErrorEvent retirement —
// today the only events carrying them are UsageEvent + ErrorEvent; once
// ErrorEvent retires (audit §5.3), RequestEvent must already carry them.
func TestBuildRequestEvent_FillsUpstreamProtocolAndResolvedApiType(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-proto-binding"
	rc.UpstreamProtocol = "anthropic"
	rc.ExecutedApiType = "glm" // rc field name; surfaced as RequestEvent.Request.ResolvedApiType for wire parity
	rc.StatusCode = 200
	rc.StartTime = time.Now()

	event := BuildRequestEvent(rc)
	if event.Request.UpstreamProtocol != "anthropic" {
		t.Errorf("Request.UpstreamProtocol = %q, want anthropic", event.Request.UpstreamProtocol)
	}
	if event.Request.ResolvedApiType != "glm" {
		t.Errorf("Request.ResolvedApiType = %q, want glm", event.Request.ResolvedApiType)
	}
}

func TestBuildRequestEvent_FillsDedicatedCredentialFacts(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-dedicated-upstream"
	rc.StatusCode = 200
	rc.StartTime = time.Now()
	rc.CredentialSource = model.CredentialSourceDedicatedUpstream
	rc.DedicatedProviderID = "dedicated-openai"
	rc.UpstreamKeyID = "uk-1"
	rc.DedicatedUpstreamKeyID = "uk-1"
	rc.DecryptCacheHit = false
	rc.FallbackToPool = false
	rc.UpstreamStatus = 200

	event := BuildRequestEvent(rc)
	if event.Request.CredentialSource != model.CredentialSourceDedicatedUpstream {
		t.Fatalf("CredentialSource = %q", event.Request.CredentialSource)
	}
	if event.Request.DedicatedProviderID != "dedicated-openai" || event.Request.UpstreamKeyID != "uk-1" {
		t.Fatalf("dedicated identifiers missing: %+v", event.Request)
	}
	if event.Request.DecryptCacheHit == nil || *event.Request.DecryptCacheHit {
		t.Fatalf("decrypt_cache_hit must be explicitly false on cache miss: %+v", event.Request.DecryptCacheHit)
	}
	if event.Request.FallbackToPool == nil || *event.Request.FallbackToPool {
		t.Fatalf("fallback_to_pool must be explicitly false: %+v", event.Request.FallbackToPool)
	}
	if event.Request.UpstreamStatus != 200 {
		t.Fatalf("UpstreamStatus = %d", event.Request.UpstreamStatus)
	}
}

// F3 (review 2026-05-24): per-attempt ResolvedApiType lets multi-binding
// fallback chains expose which binding each attempt used. Without this,
// only the final-attempt binding survives on the top-level Request field.
func TestBuildRequestEvent_AttemptResolvedApiType_Filled(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-multi-binding"
	rc.StatusCode = 200
	rc.StartTime = time.Now()
	plan1 := model.AttemptPlan{
		ProviderID:      "zhipu",
		ResolvedApiType: "glm_coding",
	}
	plan2 := model.AttemptPlan{
		ProviderID:      "zhipu",
		ResolvedApiType: "anthropic",
	}
	rc.AddAttempt(plan1, 0, &model.UpstreamResult{StatusCode: 500}, "failure")
	rc.AddAttempt(plan2, 1, &model.UpstreamResult{StatusCode: 200, Success: true}, "success")

	event := BuildRequestEvent(rc)
	if len(event.Decision.Attempts) != 2 {
		t.Fatalf("expected 2 attempts, got %d", len(event.Decision.Attempts))
	}
	if event.Decision.Attempts[0].ResolvedApiType != "glm_coding" {
		t.Errorf("attempt[0].ResolvedApiType = %q, want glm_coding", event.Decision.Attempts[0].ResolvedApiType)
	}
	if event.Decision.Attempts[1].ResolvedApiType != "anthropic" {
		t.Errorf("attempt[1].ResolvedApiType = %q, want anthropic", event.Decision.Attempts[1].ResolvedApiType)
	}
}

func TestBuildRequestEvent_OmitsUpstreamProtocolAndResolvedApiType_WhenEmpty(t *testing.T) {
	// Pre-attempt failures (auth reject / ingress validation) won't have
	// either field set — make sure the JSON marshaller omits them and
	// doesn't surface them as empty strings to consumers.
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-pre-attempt-fail"
	rc.StatusCode = 401
	rc.StartTime = time.Now()

	event := BuildRequestEvent(rc)
	if event.Request.UpstreamProtocol != "" {
		t.Errorf("Request.UpstreamProtocol should be empty when rc.UpstreamProtocol unset, got %q", event.Request.UpstreamProtocol)
	}
	if event.Request.ResolvedApiType != "" {
		t.Errorf("Request.ResolvedApiType should be empty when rc.ExecutedApiType unset, got %q", event.Request.ResolvedApiType)
	}
}

// Q2 review (2026-05-24): RequestEvent.Trace 8 module-timing fields took
// over from the retired UsageEvent.ModuleTrace block in audit Phase 5;
// the old TestBuildUsageEvent_ModuleTrace test was deleted but no
// equivalent test was added at the time. Without this coverage, a
// regression that silently drops one *_Us assignment in BuildRequestEvent
// would never trip — Trace fields are pure value-passthrough, so the
// generic happy-path tests don't reach them.
func TestBuildRequestEvent_TraceTiming_AllStagesProjected(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-trace"
	rc.StatusCode = 200
	rc.StartTime = time.Now()
	// Distinct non-zero values so a mis-wired field (e.g. AuthUs ↔ RoutingUs swap)
	// shows up immediately rather than relying on a single value matching.
	rc.Trace.IngressUs = 11
	rc.Trace.AuthUs = 22
	rc.Trace.RoutingUs = 33
	rc.Trace.FlowControlUs = 44
	rc.Trace.AdaptUs = 55
	rc.Trace.ForwardUs = 66
	rc.Trace.ResponseUs = 77
	rc.Trace.DispatchUs = 88

	event := BuildRequestEvent(rc)
	checks := []struct {
		name string
		got  int64
		want int64
	}{
		{"IngressUs", event.Trace.IngressUs, 11},
		{"AuthUs", event.Trace.AuthUs, 22},
		{"RoutingUs", event.Trace.RoutingUs, 33},
		{"FlowControlUs", event.Trace.FlowControlUs, 44},
		{"AdaptUs", event.Trace.AdaptUs, 55},
		{"ForwardUs", event.Trace.ForwardUs, 66},
		{"ResponseUs", event.Trace.ResponseUs, 77},
		{"DispatchUs", event.Trace.DispatchUs, 88},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("Trace.%s = %d, want %d (regression: %s field projection broken)",
				c.name, c.got, c.want, c.name)
		}
	}
}

func TestBuildRequestEvent_TraceTiming_OmitsZerosOnWire(t *testing.T) {
	// omitempty contract on the int64 fields means a request that never
	// touched a stage (e.g. pre-auth reject) doesn't pollute the wire JSON
	// with `"adapt_us": 0` etc.
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-zero-trace"
	rc.StatusCode = 401
	rc.StartTime = time.Now()
	rc.Trace.IngressUs = 5 // only one stage actually ran
	event := BuildRequestEvent(rc)

	raw, err := json.Marshal(event.Trace)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got := string(raw)
	if !strings.Contains(got, `"ingress_us":5`) {
		t.Errorf("ingress_us must appear on wire when non-zero: %s", got)
	}
	for _, banned := range []string{`"auth_us":0`, `"routing_us":0`, `"flow_control_us":0`,
		`"adapt_us":0`, `"forward_us":0`, `"response_us":0`, `"dispatch_us":0`} {
		if strings.Contains(got, banned) {
			t.Errorf("omitempty broken: %q in %s", banned, got)
		}
	}
}

// Q3 review (2026-05-24): BuildRequestEvent must clone the slice / map
// fields it reads off rc — the buffered emitter drains async, and
// dispatch.postProcess keeps mutating rc after EmitTerminalFacts returns
// (token-source upgrade, scope flags, etc.). Without defensive copies,
// a late mutation would race with the consumer reading the event.
//
// Phase 5 simplified TestBuildUsageEvent_DefensivelyClonesMutableFields to
// only cover Metadata + Tags. PolicyIDs and ModelParameters moved to
// RequestEvent — they need the same pin here or a regression that drops
// the cloneStringSlice/cloneAnyMap call goes undetected.
func TestBuildRequestEvent_DefensivelyClones_PolicyIDsAndModelParameters(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-clone"
	rc.StatusCode = 200
	rc.StartTime = time.Now()
	rc.PolicyIDs = []string{"policy-a"}
	rc.ModelParameters = map[string]any{"temperature": 0.7}

	event := BuildRequestEvent(rc)

	// Mutate rc AFTER build — simulates postProcess racing against the
	// async drain goroutine reading event fields downstream.
	rc.PolicyIDs[0] = "MUTATED"
	rc.PolicyIDs = append(rc.PolicyIDs, "added-later")
	rc.ModelParameters["temperature"] = "MUTATED"
	rc.ModelParameters["added_after"] = 99

	if got := event.Base.PolicyIDs[0]; got != "policy-a" {
		t.Errorf("PolicyIDs slice not cloned (in-place mutation leaked): got %q", got)
	}
	if got := len(event.Base.PolicyIDs); got != 1 {
		t.Errorf("PolicyIDs slice not cloned (append leaked): got %d entries", got)
	}
	if got := event.Request.ModelParameters["temperature"]; got != 0.7 {
		t.Errorf("ModelParameters map not cloned (value mutation leaked): got %v", got)
	}
	if _, exists := event.Request.ModelParameters["added_after"]; exists {
		t.Errorf("ModelParameters map not cloned (post-build key leaked into event)")
	}
}

// Tags / Metadata defensive clone is already covered on the UsageEvent
// path (TestBuildUsageEvent_DefensivelyClonesMutableFields); pin it for
// RequestEvent too so a divergence in clone discipline can't slip in
// between the two builders.
func TestBuildRequestEvent_DefensivelyClones_MetadataAndTags(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-clone-meta"
	rc.StatusCode = 200
	rc.StartTime = time.Now()
	rc.Metadata = map[string]string{"team": "search"}
	rc.Tags = []string{"prod"}

	event := BuildRequestEvent(rc)

	rc.Metadata["team"] = "MUTATED"
	rc.Metadata["added"] = "leaked"
	rc.Tags[0] = "MUTATED"

	if got := event.Request.Metadata["team"]; got != "search" {
		t.Errorf("Metadata not cloned: got %q", got)
	}
	if _, exists := event.Request.Metadata["added"]; exists {
		t.Errorf("Metadata map post-build key leaked into event")
	}
	if got := event.Request.Tags[0]; got != "prod" {
		t.Errorf("Tags not cloned: got %q", got)
	}
}

func TestBuildRequestEvent_IncludesRequestRequirement(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-requirement"
	rc.StatusCode = 200
	rc.StartTime = time.Now()
	rc.RequestRequirement = model.RequestRequirement{
		Task:             "chat",
		InboundProtocol:  "openai",
		RequestContract:  "chat_completions",
		RequiredFeatures: []string{model.RequestFeatureFunctionTools},
		RequiredParams:   []string{model.RequestParamTools, model.RequestParamToolChoice},
		ParamValues:      map[string]string{model.RequestParamToolChoice: "auto"},
	}

	event := BuildRequestEvent(rc)

	if got := event.Request.RequestRequirement.Task; got != "chat" {
		t.Fatalf("RequestRequirement.Task = %q, want chat", got)
	}
	if got := event.Request.RequestRequirement.ParamValues[model.RequestParamToolChoice]; got != "auto" {
		t.Fatalf("tool_choice param value = %q, want auto", got)
	}
}

func TestBuildRequestEvent_DefensivelyClones_RequestRequirement(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-requirement-clone"
	rc.StatusCode = 200
	rc.StartTime = time.Now()
	rc.RequestRequirement = model.RequestRequirement{
		RequiredFeatures:   []string{model.RequestFeatureFunctionTools},
		RequiredParams:     []string{model.RequestParamTools},
		ParamValues:        map[string]string{model.RequestParamToolChoice: "auto"},
		FeatureConstraints: map[string]string{model.RequestFeatureStreamingTools: "required"},
	}

	event := BuildRequestEvent(rc)

	rc.RequestRequirement.RequiredFeatures[0] = "MUTATED"
	rc.RequestRequirement.RequiredParams[0] = "MUTATED"
	rc.RequestRequirement.ParamValues[model.RequestParamToolChoice] = "MUTATED"
	rc.RequestRequirement.FeatureConstraints[model.RequestFeatureStreamingTools] = "MUTATED"

	if got := event.Request.RequestRequirement.RequiredFeatures[0]; got != model.RequestFeatureFunctionTools {
		t.Fatalf("RequiredFeatures not cloned: got %q", got)
	}
	if got := event.Request.RequestRequirement.RequiredParams[0]; got != model.RequestParamTools {
		t.Fatalf("RequiredParams not cloned: got %q", got)
	}
	if got := event.Request.RequestRequirement.ParamValues[model.RequestParamToolChoice]; got != "auto" {
		t.Fatalf("ParamValues not cloned: got %q", got)
	}
	if got := event.Request.RequestRequirement.FeatureConstraints[model.RequestFeatureStreamingTools]; got != "required" {
		t.Fatalf("FeatureConstraints not cloned: got %q", got)
	}
}

func TestBuildRequestEvent_IncludesFieldDispositions(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-field-disposition"
	rc.StatusCode = 200
	rc.StartTime = time.Now()
	rc.FieldDispositions = []model.FieldDisposition{{
		Direction:     model.FieldDirectionRequest,
		FieldPath:     "metadata",
		Action:        model.FieldActionStripped,
		Reason:        "provider_forward_policy",
		SourceStage:   "convert",
		ClientValue:   "0.7",
		UpstreamValue: "1",
		PolicyRef:     "request_param_policy.temperature",
	}}

	event := BuildRequestEvent(rc)

	if got := len(event.FieldDispositions); got != 1 {
		t.Fatalf("FieldDispositions len = %d, want 1", got)
	}
	if got := event.FieldDispositions[0].Action; got != model.FieldActionStripped {
		t.Fatalf("Action = %q, want stripped", got)
	}
	if got := event.FieldDispositions[0].ClientValue; got != "0.7" {
		t.Fatalf("ClientValue = %q, want 0.7", got)
	}
}

func TestBuildRequestEvent_DefensivelyClones_FieldDispositions(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-field-disposition-clone"
	rc.StatusCode = 200
	rc.StartTime = time.Now()
	rc.FieldDispositions = []model.FieldDisposition{{Direction: model.FieldDirectionResponse, FieldPath: "usage.reasoning_tokens", Action: model.FieldActionExtracted}}

	event := BuildRequestEvent(rc)
	rc.FieldDispositions[0].Action = "MUTATED"

	if got := event.FieldDispositions[0].Action; got != model.FieldActionExtracted {
		t.Fatalf("FieldDispositions not cloned: got %q", got)
	}
}

func TestBuildRequestEvent_IncludesAndClonesFieldDispositionRefs(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-field-disposition-ref"
	rc.StatusCode = 200
	rc.StartTime = time.Now()
	rc.RecordFieldDispositionRef(model.FieldDispositionRef{
		EventID:          "field-evidence-1",
		PayloadStorage:   model.FieldDispositionStorageExternal,
		PayloadURI:       "s3://bucket/key.json",
		PayloadSizeBytes: 123,
		PayloadSHA256:    "abc",
	})

	event := BuildRequestEvent(rc)
	rc.FieldDispositionRefs[0].PayloadURI = "MUTATED"

	if got := len(event.FieldDispositionRefs); got != 1 {
		t.Fatalf("FieldDispositionRefs len = %d, want 1", got)
	}
	if got := event.FieldDispositionRefs[0].PayloadURI; got != "s3://bucket/key.json" {
		t.Fatalf("FieldDispositionRefs not cloned: got %q", got)
	}
}
