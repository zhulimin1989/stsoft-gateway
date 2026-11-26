package model

import (
	"testing"
	"time"
)

func TestNewRequestContext_GeneratesID(t *testing.T) {
	rc := NewRequestContext(60000)
	if rc.RequestID == "" {
		t.Error("expected non-empty RequestID")
	}
}

func TestNewRequestContext_SetsDeadline(t *testing.T) {
	rc := NewRequestContext(5000)
	if rc.Deadline.Before(time.Now()) {
		t.Error("expected deadline in the future")
	}
}

func TestNewRequestContext_UniqueIDs(t *testing.T) {
	rc1 := NewRequestContext(60000)
	rc2 := NewRequestContext(60000)
	if rc1.RequestID == rc2.RequestID {
		t.Error("expected unique IDs")
	}
}

func TestRemainingMs_Positive(t *testing.T) {
	rc := NewRequestContext(60000)
	if rc.RemainingMs() <= 0 {
		t.Error("expected positive remaining")
	}
}

func TestRemainingMs_NearZero(t *testing.T) {
	rc := NewRequestContext(1)
	time.Sleep(5 * time.Millisecond)
	if rc.RemainingMs() > 0 {
		t.Error("expected non-positive after expiry")
	}
}

func TestRequestContext_ExtractProductRouteScope(t *testing.T) {
	rc := NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{
		"product_id":    "prod_coding",
		"user_id":       "usr_1",
		"segment_ids":   "seg_vip,seg.beta,seg:test",
		"client_compat": "responses",
	}

	err := rc.ExtractProductRouteScope()
	if err != nil {
		t.Fatalf("ExtractProductRouteScope: %v", err)
	}
	if rc.ProductID != "prod_coding" || rc.UserID != "usr_1" {
		t.Fatalf("product/user fields not extracted: %+v", rc)
	}
	if got, want := rc.SegmentIDs, []string{"seg_vip", "seg.beta", "seg:test"}; !stringSlicesEqual(got, want) {
		t.Fatalf("SegmentIDs=%v, want %v", got, want)
	}
	if rc.ClientCompat != "responses" {
		t.Fatalf("ClientCompat=%q, want responses", rc.ClientCompat)
	}
}

func TestRequestContext_ExtractProductRouteScope_DefaultClientCompat(t *testing.T) {
	rc := NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"product_id": "prod_coding"}

	if err := rc.ExtractProductRouteScope(); err != nil {
		t.Fatalf("ExtractProductRouteScope: %v", err)
	}
	if rc.ClientCompat != "all" {
		t.Fatalf("ClientCompat=%q, want all", rc.ClientCompat)
	}
}

func TestRequestContext_ExtractProductRouteScope_RejectsBadSegmentIDs(t *testing.T) {
	tests := []struct {
		name       string
		segmentIDs string
	}{
		{name: "empty element", segmentIDs: "seg_a,,seg_b"},
		{name: "bad char", segmentIDs: "seg_a,seg/b"},
		{name: "too many", segmentIDs: "s01,s02,s03,s04,s05,s06,s07,s08,s09,s10,s11,s12,s13,s14,s15,s16,s17,s18,s19,s20,s21,s22,s23,s24,s25,s26,s27,s28,s29,s30,s31,s32,s33"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc := NewRequestContext(60000)
			rc.ScopeAttrs = map[string]string{"segment_ids": tt.segmentIDs}
			if err := rc.ExtractProductRouteScope(); err == nil {
				t.Fatal("ExtractProductRouteScope should reject invalid segment_ids")
			}
		})
	}
}

func TestUpstreamResult_ShouldFallback(t *testing.T) {
	tests := []struct {
		name     string
		r        UpstreamResult
		expected bool
	}{
		{"success", UpstreamResult{Success: true}, false},
		{"streamed", UpstreamResult{Streamed: true}, false},
		{"500", UpstreamResult{StatusCode: 500}, true},
		{"429", UpstreamResult{StatusCode: 429}, true},
		{"400", UpstreamResult{StatusCode: 400}, false},
		{"503", UpstreamResult{StatusCode: 503}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.r.ShouldFallback() != tt.expected {
				t.Errorf("expected %v", tt.expected)
			}
		})
	}
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Task 1 — verify new RequestContext fields compile and zero-value correctly.
func TestRequestContext_NewFields_ZeroValue(t *testing.T) {
	rc := NewRequestContext(60000)

	if rc.ClientIP != "" {
		t.Error("ClientIP should be empty")
	}
	if rc.UserAgent != "" {
		t.Error("UserAgent should be empty")
	}
	if rc.APIPath != "" {
		t.Error("APIPath should be empty")
	}
	if rc.ScopeAttrs["app_id"] != "" {
		t.Error("ScopeAttrs[app_id] should be empty")
	}
	if rc.KeyType != "" {
		t.Error("KeyType should be empty")
	}
	if rc.ParentKeyID != "" {
		t.Error("ParentKeyID should be empty")
	}
	if rc.PolicyIDs != nil {
		t.Error("PolicyIDs should be nil")
	}
	if rc.AppName != "" {
		t.Error("AppName should be empty")
	}
	if rc.SessionID != "" {
		t.Error("SessionID should be empty")
	}
	if rc.CallType != "" {
		t.Error("CallType should be empty")
	}
	if rc.EndUser != "" {
		t.Error("EndUser should be empty")
	}
	if rc.MessageCount != 0 {
		t.Error("MessageCount should be 0")
	}
	if rc.HasToolCalls {
		t.Error("HasToolCalls should be false")
	}
	if rc.HasVision {
		t.Error("HasVision should be false")
	}
	if rc.ModelParameters != nil {
		t.Error("ModelParameters should be nil")
	}
	if rc.Metadata != nil {
		t.Error("Metadata should be nil")
	}
	if rc.Tags != nil {
		t.Error("Tags should be nil")
	}
	if rc.RoutePolicy != nil {
		t.Error("RoutePolicy should be nil")
	}
	if rc.RequestedModel != "" {
		t.Error("RequestedModel should be empty")
	}
	if rc.ResolvedModel != "" {
		t.Error("ResolvedModel should be empty")
	}
	if rc.ModelResolution != "" {
		t.Error("ModelResolution should be empty")
	}
	if rc.AllowFallback {
		t.Error("AllowFallback should be false")
	}
	if rc.RoutingStrategy != "" {
		t.Error("RoutingStrategy should be empty")
	}
	if rc.RoutingReason != "" {
		t.Error("RoutingReason should be empty")
	}
	if rc.FallbackPolicy != "" {
		t.Error("FallbackPolicy should be empty")
	}
	if rc.AuthCacheHit != "" {
		t.Error("AuthCacheHit should be empty")
	}
	if rc.IsIdempotentReplay {
		t.Error("IsIdempotentReplay should be false")
	}
	if rc.UpstreamKeyID != "" {
		t.Error("UpstreamKeyID should be empty")
	}
	if rc.IsFallback {
		t.Error("IsFallback should be false")
	}
	if rc.FallbackCount != 0 {
		t.Error("FallbackCount should be 0")
	}
	if rc.UpstreamRequestID != "" {
		t.Error("UpstreamRequestID should be empty")
	}
	if rc.TTFBMs != 0 {
		t.Error("TTFBMs should be 0")
	}
	if rc.FinishReason != "" {
		t.Error("FinishReason should be empty")
	}
	if rc.ResponseSizeBytes != 0 {
		t.Error("ResponseSizeBytes should be 0")
	}
	if rc.DisconnectStage != "" {
		t.Error("DisconnectStage should be empty")
	}
	if rc.TokenSource != "" {
		t.Error("TokenSource should be empty")
	}
	if rc.TokenExtra("cache_hit_tokens") != 0 {
		t.Error("cache_hit_tokens should be 0")
	}
	if rc.TokenExtra("cache_write_tokens") != 0 {
		t.Error("cache_write_tokens should be 0")
	}
	if rc.TokenExtra("cache_miss_tokens") != 0 {
		t.Error("cache_miss_tokens should be 0")
	}
}

// G7 R8: Reset() is a whole-struct replacement, so GateAssertion resets to
// nil for free — this test pins that invariant against a future refactor
// of Reset into field-by-field clearing that could leak a previous
// request's gate assertion through the sync.Pool.
func TestRequestContext_Reset_ClearsGateAssertion(t *testing.T) {
	rc := NewRequestContext(60000)
	rc.GateAssertion = &GateAssertion{
		Pattern:  "POST /api/coding/paas/v4/chat/completions",
		Products: []string{"pc_glm_coding"},
		Mode:     GateAssertionModeEnforce,
	}
	rc.Reset(60000)
	if rc.GateAssertion != nil {
		t.Fatalf("Reset must clear GateAssertion, got %+v", rc.GateAssertion)
	}
}

func TestResetUpstreamAttemptIdentity_ClearsCorrelationAndLifecycle(t *testing.T) {
	rc := NewRequestContext(60_000)
	t.Cleanup(func() { ReleaseRequestContext(rc) })
	rc.UpstreamRequestID = "provider-request-failed-attempt"
	rc.UpstreamCorrelationID = "gateway-request-failed-attempt"
	rc.UpstreamCorrelationMode = RequestCorrelationGatewayHeaderAndUserAgent
	rc.UpstreamStarted = true
	rc.ResponseStarted = true

	rc.ResetUpstreamAttemptIdentity()

	if rc.UpstreamRequestID != "" || rc.UpstreamCorrelationID != "" || rc.UpstreamCorrelationMode != "" {
		t.Fatalf("identity not cleared: provider=%q correlation=%q/%q",
			rc.UpstreamRequestID, rc.UpstreamCorrelationID, rc.UpstreamCorrelationMode)
	}
	if rc.UpstreamStarted || rc.ResponseStarted {
		t.Fatalf("lifecycle not cleared: %v/%v", rc.UpstreamStarted, rc.ResponseStarted)
	}
}

func TestAddAttempt_SnapshotsCorrelationBeforeFallbackReset(t *testing.T) {
	rc := NewRequestContext(60_000)
	t.Cleanup(func() { ReleaseRequestContext(rc) })
	rc.UpstreamCorrelationID = "gateway-attempt-1"
	rc.UpstreamCorrelationMode = RequestCorrelationGatewayHeaderAndUserAgent
	rc.UpstreamStarted = true
	rc.ResponseStarted = false
	plan := AttemptPlan{ProviderID: "p1", KeyID: "k1", UpstreamModel: "m1"}
	rc.AddAttempt(plan, 1, &UpstreamResult{StatusCode: 504}, "fallback")
	rc.ResetUpstreamAttemptIdentity()

	if len(rc.EventAttempts) != 1 {
		t.Fatalf("attempts=%d", len(rc.EventAttempts))
	}
	got := rc.EventAttempts[0]
	if got.UpstreamCorrelationID != "gateway-attempt-1" ||
		got.UpstreamCorrelationMode != RequestCorrelationGatewayHeaderAndUserAgent ||
		!got.UpstreamStarted || got.ResponseStarted {
		t.Fatalf("attempt snapshot=%+v", got)
	}
	if rc.UpstreamCorrelationID != "" || rc.UpstreamStarted {
		t.Fatalf("next attempt inherited correlation/lifecycle: %+v", rc)
	}
}

func TestRequestContext_Reset_ClearsSSETerminalUsage(t *testing.T) {
	rc := NewRequestContext(60_000)
	t.Cleanup(func() { ReleaseRequestContext(rc) })
	rc.SSETerminalUsage = &SSETerminalUsageSnapshot{
		OutboundProtocol:    "anthropic",
		InputTokens:         250,
		InputTokensReported: true,
	}
	rc.ProviderUsage = rc.SSETerminalUsage
	rc.ProviderAccountRef = "provider-account-zhipu-overseas-1"
	rc.SSETerminalFrameSeen = true
	rc.SSEInvalidCoreUsageFields = 3

	rc.Reset(60_000)

	if rc.SSETerminalUsage != nil {
		t.Fatalf("SSETerminalUsage leaked across Reset: %+v", rc.SSETerminalUsage)
	}
	if rc.ProviderUsage != nil {
		t.Fatalf("ProviderUsage leaked across Reset: %+v", rc.ProviderUsage)
	}
	if rc.ProviderAccountRef != "" {
		t.Fatalf("ProviderAccountRef leaked across Reset: %q", rc.ProviderAccountRef)
	}
	if rc.SSETerminalFrameSeen {
		t.Fatal("SSETerminalFrameSeen leaked across Reset")
	}
	if rc.SSEInvalidCoreUsageFields != 0 {
		t.Fatalf("SSEInvalidCoreUsageFields leaked across Reset: %d", rc.SSEInvalidCoreUsageFields)
	}
}

// G7 R8 companion: the pool round-trip must never hand out a context that
// still carries the previous request's GateAssertion.
func TestRequestContext_PoolRecycle_NoGateAssertionLeak(t *testing.T) {
	rc := NewRequestContext(60000)
	rc.GateAssertion = &GateAssertion{
		Pattern:  "POST /v1/messages",
		Products: []string{"pc_payg"},
		Mode:     GateAssertionModeWarn,
	}
	ReleaseRequestContext(rc)
	// sync.Pool gives no identity guarantee; drain several acquisitions so
	// the recycled object is very likely observed.
	for i := 0; i < 8; i++ {
		got := NewRequestContext(60000)
		if got.GateAssertion != nil {
			t.Fatalf("recycled RequestContext leaked GateAssertion: %+v", got.GateAssertion)
		}
	}
}

func TestRequestContext_NewFields_Assignment(t *testing.T) {
	rc := NewRequestContext(60000)
	rc.ClientIP = "1.2.3.4"
	rc.UserAgent = "openai-python/1.0"
	rc.APIPath = "/v1/chat/completions"
	rc.ScopeAttrs = map[string]string{"app_id": "app-1"}
	rc.KeyType = "sub_key"
	rc.ParentKeyID = "parent-key-1"
	rc.PolicyIDs = []string{"policy-a", "policy-b"}
	rc.AppName = "myapp"
	rc.SessionID = "sess-123"
	rc.CallType = "chat"
	rc.EndUser = "user@example.com"
	rc.MessageCount = 3
	rc.HasToolCalls = true
	rc.ModelParameters = map[string]any{"temperature": 0.7}
	rc.Metadata = map[string]string{"env": "prod"}
	rc.Tags = []string{"billing:team-a"}
	rc.RoutePolicy = &RoutePolicy{PreferredProviders: []string{"openai", "azure"}, MaxAttempts: 2, Strategy: "weight"}
	rc.RequestedModel = "gpt-4o"
	rc.ResolvedModel = "gpt-4o"
	rc.ModelResolution = "direct"
	rc.AllowFallback = true
	rc.RoutingStrategy = "weight"
	rc.RoutingReason = "request_header"
	rc.FallbackPolicy = "request_header"
	rc.AuthCacheHit = "lru"
	rc.IsIdempotentReplay = true
	rc.UpstreamKeyID = "key-uuid-123"
	rc.IsFallback = true
	rc.FallbackCount = 2
	rc.UpstreamRequestID = "req_abc"
	rc.TTFBMs = 150
	rc.FinishReason = "stop"
	rc.ResponseSizeBytes = 1024
	rc.DisconnectStage = "stream_mid"
	rc.TokenSource = "provider"
	rc.SetTokenExtra("cache_hit_tokens", 11)
	rc.SetTokenExtra("cache_write_tokens", 3)
	rc.SetTokenExtra("cache_miss_tokens", 2)

	if rc.ClientIP != "1.2.3.4" {
		t.Error("ClientIP")
	}
	if rc.ScopeAttrs["app_id"] != "app-1" {
		t.Error("ScopeAttrs[app_id]")
	}
	if rc.KeyType != "sub_key" {
		t.Error("KeyType")
	}
	if rc.ParentKeyID != "parent-key-1" {
		t.Error("ParentKeyID")
	}
	if len(rc.PolicyIDs) != 2 {
		t.Error("PolicyIDs")
	}
	if rc.CallType != "chat" {
		t.Error("CallType")
	}
	if rc.MessageCount != 3 {
		t.Error("MessageCount")
	}
	if rc.ModelParameters["temperature"] != 0.7 {
		t.Error("ModelParameters")
	}
	if rc.Metadata["env"] != "prod" {
		t.Error("Metadata")
	}
	if len(rc.Tags) != 1 || rc.Tags[0] != "billing:team-a" {
		t.Error("Tags")
	}
	if rc.RoutePolicy == nil || rc.RoutePolicy.Strategy != "weight" {
		t.Error("RoutePolicy")
	}
	if rc.ResolvedModel != "gpt-4o" || rc.ModelResolution != "direct" {
		t.Error("Model resolution metadata")
	}
	if !rc.AllowFallback {
		t.Error("AllowFallback")
	}
	if rc.RoutingStrategy != "weight" || rc.RoutingReason != "request_header" {
		t.Error("Routing metadata")
	}
	if rc.FallbackPolicy != "request_header" {
		t.Error("FallbackPolicy")
	}
	if !rc.IsFallback || rc.FallbackCount != 2 {
		t.Error("Fallback fields")
	}
	if rc.TTFBMs != 150 {
		t.Error("TTFBMs")
	}
	if rc.FinishReason != "stop" {
		t.Error("FinishReason")
	}
	if rc.DisconnectStage != "stream_mid" {
		t.Error("DisconnectStage")
	}
	if rc.TokenSource != "provider" {
		t.Error("TokenSource")
	}
	if rc.TokenExtra("cache_hit_tokens") != 11 {
		t.Error("cache_hit_tokens")
	}
	if rc.TokenExtra("cache_write_tokens") != 3 {
		t.Error("cache_write_tokens")
	}
	if rc.TokenExtra("cache_miss_tokens") != 2 {
		t.Error("cache_miss_tokens")
	}
}

func TestRequestContext_RecordFieldDisposition(t *testing.T) {
	rc := NewRequestContext(60000)
	rc.RecordFieldDisposition(FieldDisposition{
		Direction:   FieldDirectionRequest,
		FieldPath:   "metadata",
		Action:      FieldActionStripped,
		Reason:      "provider_forward_policy",
		SourceStage: "convert",
	})
	rc.RecordFieldDisposition(FieldDisposition{FieldPath: "missing_direction", Action: FieldActionDropped})

	if got := len(rc.FieldDispositions); got != 1 {
		t.Fatalf("FieldDispositions len = %d, want 1", got)
	}
	if got := rc.FieldDispositions[0].FieldPath; got != "metadata" {
		t.Fatalf("FieldPath = %q, want metadata", got)
	}
}

func TestRequestContext_RecordFieldDispositionRef(t *testing.T) {
	rc := NewRequestContext(60000)
	rc.RecordFieldDispositionRef(FieldDispositionRef{
		EventID:          "field-evidence-1",
		PayloadStorage:   FieldDispositionStorageExternal,
		PayloadURI:       "s3://bucket/key.json",
		PayloadSizeBytes: 123,
		PayloadSHA256:    "abc",
	})
	rc.RecordFieldDispositionRef(FieldDispositionRef{PayloadURI: "missing-event-id"})

	if got := len(rc.FieldDispositionRefs); got != 1 {
		t.Fatalf("FieldDispositionRefs len = %d, want 1", got)
	}
	if got := rc.FieldDispositionRefs[0].PayloadURI; got != "s3://bucket/key.json" {
		t.Fatalf("PayloadURI = %q, want s3://bucket/key.json", got)
	}
}
