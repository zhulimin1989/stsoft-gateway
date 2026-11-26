package response

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
)

func TestWriteResponseHeaders_RequestID(t *testing.T) {
	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-123"

	WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)

	if w.Header().Get("X-Request-ID") != "req-123" {
		t.Errorf("expected req-123, got %s", w.Header().Get("X-Request-ID"))
	}
}

func TestWriteResponseHeaders_AnthropicRequestIDAlias(t *testing.T) {
	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-123"
	rc.InboundProtocol = "anthropic"

	WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)

	if w.Header().Get("Request-Id") != "req-123" {
		t.Fatalf("expected Request-Id=req-123, got %q", w.Header().Get("Request-Id"))
	}
}

func TestWriteResponseHeaders_ClientRequestIDAndRetryAfter(t *testing.T) {
	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-123"
	rc.ClientRequestID = "client-123"
	rc.UpstreamRetryAfterMs = 1500

	WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)

	if w.Header().Get("X-Client-Request-ID") != "client-123" {
		t.Fatalf("expected X-Client-Request-ID=client-123, got %q", w.Header().Get("X-Client-Request-ID"))
	}
	if w.Header().Get("Retry-After") != "2" {
		t.Fatalf("expected Retry-After=2, got %q", w.Header().Get("Retry-After"))
	}
}

func TestWriteResponseHeaders_DroppedTools(t *testing.T) {
	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-123"
	rc.Hints.DroppedBuiltinTools = []string{"web_search_preview", "code_interpreter", "web_search_preview"}

	WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)

	if got := w.Header().Get("X-Gateway-Dropped-Tools"); got != "web_search_preview,code_interpreter" {
		t.Fatalf("expected dropped tools header, got %q", got)
	}
}

func TestWriteResponseHeaders_DroppedToolsAbsent(t *testing.T) {
	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-123"

	WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)

	if got := w.Header().Get("X-Gateway-Dropped-Tools"); got != "" {
		t.Fatalf("expected no dropped tools header, got %q", got)
	}
}

func TestWriteResponseHeaders_ProtocolStrategyDiagnostics(t *testing.T) {
	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-123"
	rc.ProtocolStrategyTrace = model.ProtocolStrategyTrace{
		EffectiveMaxAllowedLoss: "low",
		BridgeLossyTier:         "low",
		Degraded:                true,
		ReasonCode:              model.ProtocolStrategyReasonBridgeLowLoss,
	}

	WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)

	if got := w.Header().Get("X-Gateway-Protocol-Max-Loss"); got != "low" {
		t.Fatalf("X-Gateway-Protocol-Max-Loss=%q, want low", got)
	}
	if got := w.Header().Get("X-Gateway-Protocol-Bridge-Lossy-Tier"); got != "low" {
		t.Fatalf("X-Gateway-Protocol-Bridge-Lossy-Tier=%q, want low", got)
	}
	if got := w.Header().Get("X-Gateway-Protocol-Reason"); got != model.ProtocolStrategyReasonBridgeLowLoss {
		t.Fatalf("X-Gateway-Protocol-Reason=%q, want %q", got, model.ProtocolStrategyReasonBridgeLowLoss)
	}
	if got := w.Header().Get("X-Gateway-Protocol-Degraded"); got != "true" {
		t.Fatalf("X-Gateway-Protocol-Degraded=%q, want true", got)
	}
}

func TestWriteResponseHeaders_RateLimitRPM(t *testing.T) {
	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.Meta = testutil.NewKeyMetaWithPolicies("k1", testutil.RateLimitPolicy("rpm", "key", "k1", 1000))
	rc.RPMRemaining = 995

	WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)

	if w.Header().Get("X-RateLimit-Limit-RPM") != "1000" {
		t.Errorf("expected Limit-RPM=1000, got %s", w.Header().Get("X-RateLimit-Limit-RPM"))
	}
	if w.Header().Get("X-RateLimit-Remaining-RPM") != "995" {
		t.Errorf("expected Remaining-RPM=995, got %s", w.Header().Get("X-RateLimit-Remaining-RPM"))
	}
}

func TestWriteResponseHeaders_RateLimitTPM(t *testing.T) {
	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.Meta = testutil.NewKeyMetaWithPolicies("k1", testutil.RateLimitPolicy("tpm", "key", "k1", 50000))

	WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)

	if w.Header().Get("X-RateLimit-Limit-TPM") != "50000" {
		t.Errorf("expected 50000, got %s", w.Header().Get("X-RateLimit-Limit-TPM"))
	}
}

func TestWriteResponseHeaders_ModelID_Anonymized(t *testing.T) {
	// Anonymized mode: X-Model-ID must be the LOGICAL model (ActualModel),
	// never the wire-protocol upstream string. X-Upstream-Request-ID must
	// be omitted (provider fingerprint).
	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.ActualModel = "gpt-4o"                   // logical model post-fallback
	rc.UpstreamModel = "gpt-4-turbo-2024-04-09" // wire string — must NOT leak
	rc.RoutingStrategy = "weight"
	rc.RoutingReason = "request_header"
	rc.FallbackCount = 1
	rc.UpstreamRequestID = "req_anthropic_011CSWpW" // would fingerprint Anthropic
	rc.TokenSource = "provider"

	WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)

	if got := w.Header().Get("X-Model-ID"); got != "gpt-4o" {
		t.Errorf("X-Model-ID = %q, want logical name gpt-4o", got)
	}
	if got := w.Header().Get("X-Model-ID"); got == "gpt-4-turbo-2024-04-09" {
		t.Fatalf("REGRESSION: X-Model-ID leaked upstream wire model %q in anonymized mode", got)
	}
	if got := w.Header().Get("X-Upstream-Request-ID"); got != "" {
		t.Fatalf("REGRESSION: X-Upstream-Request-ID leaked %q in anonymized mode", got)
	}
	if w.Header().Get("X-Routing-Strategy") != "weight" {
		t.Errorf("expected X-Routing-Strategy=weight, got %s", w.Header().Get("X-Routing-Strategy"))
	}
	if w.Header().Get("X-Routing-Reason") != "request_header" {
		t.Errorf("expected X-Routing-Reason=request_header, got %s", w.Header().Get("X-Routing-Reason"))
	}
	if w.Header().Get("X-Fallback-Count") != "1" {
		t.Errorf("expected X-Fallback-Count=1, got %s", w.Header().Get("X-Fallback-Count"))
	}
	if w.Header().Get("X-Token-Source") != "provider" {
		t.Errorf("expected X-Token-Source=provider, got %s", w.Header().Get("X-Token-Source"))
	}
}

func TestWriteResponseHeaders_ModelID_Debug(t *testing.T) {
	// Debug / transparent mode: X-Upstream-Request-ID is allowed.
	// X-Model-ID still uses ActualModel (logical), the upstream wire
	// string only surfaces in metadata.upstream_raw.
	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.ActualModel = "gpt-4o"
	rc.UpstreamRequestID = "req_anthropic_011CSWpW"

	d := configsync.DisclosurePolicy{Mode: "debug"}.Resolve()
	WriteResponseHeaders(w, rc, d)

	if got := w.Header().Get("X-Upstream-Request-ID"); got != "req_anthropic_011CSWpW" {
		t.Errorf("debug mode should pass X-Upstream-Request-ID, got %q", got)
	}
}

func TestPreferLogicalModelHeader_FallbackChain(t *testing.T) {
	// ActualModel wins. RequestedModel is fallback. Model is last resort.
	// UpstreamModel never surfaces.
	rc := &model.RequestContext{
		RequestedModel: "gpt-4o",
		ActualModel:    "gpt-4o-mini", // fallback engaged
		UpstreamModel:  "gpt-4-turbo-2024-04-09",
	}
	if got := preferLogicalModelHeader(rc); got != "gpt-4o-mini" {
		t.Errorf("ActualModel should win, got %q", got)
	}
	rc.ActualModel = ""
	if got := preferLogicalModelHeader(rc); got != "gpt-4o" {
		t.Errorf("RequestedModel fallback, got %q", got)
	}
	rc.RequestedModel = ""
	rc.Model = "client-asked"
	if got := preferLogicalModelHeader(rc); got != "client-asked" {
		t.Errorf("Model last-resort, got %q", got)
	}
}

func TestWriteProviderHeader(t *testing.T) {
	w := httptest.NewRecorder()
	WriteProviderHeader(w, "openai", true)

	if w.Header().Get("X-Provider") != "openai" {
		t.Errorf("expected openai, got %s", w.Header().Get("X-Provider"))
	}
}

func TestWriteProviderHeader_Empty(t *testing.T) {
	w := httptest.NewRecorder()
	WriteProviderHeader(w, "", true)

	if w.Header().Get("X-Provider") != "" {
		t.Error("expected empty for empty provider")
	}
}

func TestWriteProviderHeader_Disabled(t *testing.T) {
	w := httptest.NewRecorder()
	WriteProviderHeader(w, "openai", false)

	if w.Header().Get("X-Provider") != "" {
		t.Errorf("expected empty when disabled, got %s", w.Header().Get("X-Provider"))
	}
}

func TestWriteResponseHeaders_UsesMatchedPoliciesWhenAvailable(t *testing.T) {
	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.Meta = testutil.NewKeyMetaWithPolicies(
		"k1",
		testutil.RateLimitPolicy("rpm", "key", "k1", 1000),
	)
	rc.MatchedPolicies = model.PolicyMatchSet{
		Resolved: true,
	}

	WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)

	if got := w.Header().Get("X-RateLimit-Limit-RPM"); got != "" {
		t.Fatalf("expected no RPM header when no matched rate policies exist, got %q", got)
	}
}

func TestWriteResponseHeaders_NilMeta(t *testing.T) {
	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.ActualModel = "gpt-4o"

	WriteResponseHeaders(w, rc, configsync.AnonymizedDisclosure)
	if w.Header().Get("X-Model-ID") != "gpt-4o" {
		t.Error("X-Model-ID should still be set without Meta")
	}
}

func TestStandardizeUpstreamError_429(t *testing.T) {
	err := StandardizeUpstreamError(429)
	if err.HTTPStatus != http.StatusTooManyRequests {
		t.Errorf("expected 429, got %d", err.HTTPStatus)
	}
}

func TestStandardizeUpstreamError_500(t *testing.T) {
	err := StandardizeUpstreamError(500)
	if err.HTTPStatus != http.StatusBadGateway {
		t.Errorf("expected 502, got %d", err.HTTPStatus)
	}
}

func TestStandardizeUpstreamError_401_Hidden(t *testing.T) {
	err := StandardizeUpstreamError(401)
	if err.HTTPStatus != http.StatusBadGateway {
		t.Errorf("expected 502, got %d", err.HTTPStatus)
	}
}

func TestStandardizeUpstreamError_200_NoError(t *testing.T) {
	if StandardizeUpstreamError(200) != nil {
		t.Error("expected nil for 200")
	}
}

func TestStandardizeUpstreamError_400(t *testing.T) {
	err := StandardizeUpstreamError(400)
	if err.HTTPStatus != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", err.HTTPStatus)
	}
}
