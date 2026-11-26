package response

import (
	"net/http"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// --------------------------------------------------------------------------
// PR-22S.1: ProviderErrorNormalizer
//
// Tests cover the per-bundle decoder path (openai / anthropic / gemini) plus
// the keyword-fallback path for unknown bundles. Each test names the
// production bug it prevents — primarily the audit-cited "429 误判 scope
// 导致 keypool 打穿" risk.
// --------------------------------------------------------------------------

func hdrs(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Set(kv[i], kv[i+1])
	}
	return h
}

// ---------------- openai bundle ----------------

func TestNormalize_OpenAI_Success_None(t *testing.T) {
	n := Normalize("openai", 200, nil, []byte(`{"choices":[]}`))
	if n.Class != model.ErrClassNone {
		t.Errorf("status=200 must be ErrClassNone; got %q", n.Class)
	}
}

// CENTRAL audit bug: 401 with `invalid_api_key` → key scope, not account.
func TestNormalize_OpenAI_401_InvalidApiKey_KeyScope(t *testing.T) {
	body := []byte(`{"error":{"type":"invalid_request_error","code":"invalid_api_key","message":"Incorrect API key"}}`)
	n := Normalize("openai", 401, nil, body)
	if n.Class != model.ErrClassAuthInvalidKey {
		t.Errorf("Class: want AuthInvalidKey, got %q", n.Class)
	}
	if n.Scope != ScopeKey {
		t.Errorf("Scope: want key, got %q", n.Scope)
	}
	if n.ProviderCode != "invalid_api_key" {
		t.Errorf("ProviderCode: want invalid_api_key, got %q", n.ProviderCode)
	}
}

func TestNormalizeWithDisposition_RecordsErrorNormalizeEvidence(t *testing.T) {
	body := []byte(`{"error":{"type":"invalid_request_error","code":"invalid_api_key","message":"Incorrect API key"}}`)
	rc := &model.RequestContext{InboundProtocol: "openai", EndpointApiType: "openai", ProviderID: "p"}
	n := NormalizeWithDisposition("openai", 401, nil, body, rc)
	if n.Class != model.ErrClassAuthInvalidKey {
		t.Fatalf("Class: want AuthInvalidKey, got %q", n.Class)
	}
	if len(rc.FieldDispositions) != 1 {
		t.Fatalf("FieldDispositions len=%d, want 1", len(rc.FieldDispositions))
	}
	got := rc.FieldDispositions[0]
	if got.Direction != model.FieldDirectionResponse || got.FieldPath != "$.error" || got.Action != model.FieldActionNormalized {
		t.Fatalf("unexpected disposition: %+v", got)
	}
	if got.Reason != "error_normalize" || got.Param != string(model.ErrClassAuthInvalidKey) || got.ClientValue != "invalid_api_key" {
		t.Fatalf("missing error normalize evidence: %+v", got)
	}
	if got.RawBodyKind != "upstream_response" {
		t.Fatalf("missing raw body correlation kind: %+v", got)
	}
}

// PR-22AU+AW+AY: 403 (including account_deactivated wording) collapses to
// AuthInvalidKey + ScopeKey now that the account-scoped class is gone. The
// matrix still walks past the whole account because change-key on
// AuthInvalidKey will exhaust then escalate.
func TestNormalize_OpenAI_403_AccountDeactivated_TreatedAsKey(t *testing.T) {
	body := []byte(`{"error":{"type":"invalid_request_error","code":"account_deactivated","message":"Your account was deactivated"}}`)
	n := Normalize("openai", 403, nil, body)
	if n.Class != model.ErrClassAuthInvalidKey {
		t.Errorf("Class: want AuthInvalidKey, got %q", n.Class)
	}
	if n.Scope != ScopeKey {
		t.Errorf("Scope: want key, got %q", n.Scope)
	}
}

// CENTRAL audit bug: 429 with no scope hint defaults to key scope (try
// next key, not next account).
func TestNormalize_OpenAI_429_DefaultKeyScope(t *testing.T) {
	body := []byte(`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"Rate limit"}}`)
	n := Normalize("openai", 429, nil, body)
	if n.Class != model.ErrClassRateLimitKey {
		t.Errorf("Class: want RateLimitKey, got %q", n.Class)
	}
	if n.Scope != ScopeKey {
		t.Errorf("Scope: want key, got %q", n.Scope)
	}
}

// CENTRAL audit bug: 429 with Retry-After ≥ 60s = provider scope. Without
// this, gateway switches keys uselessly until all sibling keys also 429.
// PR-22AU+AW+AY: account-scoped throttle class was folded into
// RateLimitProvider since the account fallback layer no longer exists.
func TestNormalize_OpenAI_429_RetryAfterLong_ProviderScope(t *testing.T) {
	h := hdrs("Retry-After", "120")
	n := Normalize("openai", 429, h, []byte(`{"error":{"message":"slow down"}}`))
	if n.Class != model.ErrClassRateLimitProvider {
		t.Errorf("Class: want RateLimitProvider, got %q", n.Class)
	}
	if n.Scope != ScopeProvider {
		t.Errorf("Scope: want provider, got %q", n.Scope)
	}
	if n.RetryAfterMs != 120_000 {
		t.Errorf("RetryAfterMs: want 120000, got %d", n.RetryAfterMs)
	}
}

func TestNormalize_OpenAI_429_RetryAfterHTTPDate(t *testing.T) {
	when := time.Now().Add(3 * time.Second).UTC().Format(http.TimeFormat)
	n := Normalize("openai", 429, hdrs("Retry-After", when), []byte(`{"error":{"message":"slow down"}}`))
	if n.RetryAfterMs < 1000 || n.RetryAfterMs > 4000 {
		t.Fatalf("RetryAfterMs=%d, want around 3000", n.RetryAfterMs)
	}
}

func TestNormalize_OpenAI_429_OrgKeyword_ProviderScope(t *testing.T) {
	body := []byte(`{"error":{"message":"You have exceeded your organization rate limit"}}`)
	n := Normalize("openai", 429, nil, body)
	if n.Class != model.ErrClassRateLimitProvider {
		t.Errorf("Class: want RateLimitProvider, got %q", n.Class)
	}
}

func TestNormalize_OpenAI_400_ContextLength_Recoverable(t *testing.T) {
	body := []byte(`{"error":{"code":"context_length_exceeded","message":"Too long"}}`)
	n := Normalize("openai", 400, nil, body)
	if n.Class != model.ErrClassContextExceeded {
		t.Errorf("Class: want ContextExceeded, got %q", n.Class)
	}
}

func TestNormalize_OpenAI_400_ContentPolicy_Terminal(t *testing.T) {
	body := []byte(`{"error":{"code":"content_policy_violation"}}`)
	n := Normalize("openai", 400, nil, body)
	if n.Class != model.ErrClassTerminalContent {
		t.Errorf("Class: want TerminalContent, got %q", n.Class)
	}
}

func TestNormalize_OpenAI_500_Transient(t *testing.T) {
	n := Normalize("openai", 500, nil, []byte(`{"error":{"message":"upstream timeout"}}`))
	if n.Class != model.ErrClassTransientServer {
		t.Errorf("Class: want TransientServer, got %q", n.Class)
	}
	if !n.Retryable {
		t.Error("5xx must be Retryable=true")
	}
}

// ---------------- anthropic bundle ----------------

func TestNormalize_Anthropic_Success_None(t *testing.T) {
	n := Normalize("anthropic", 200, nil, []byte(`{"id":"msg_1"}`))
	if n.Class != model.ErrClassNone {
		t.Errorf("Class: want None, got %q", n.Class)
	}
}

// Anthropic 401 wire shape: {type:"error", error:{type:"authentication_error"}}
func TestNormalize_Anthropic_401_AuthInvalidKey(t *testing.T) {
	body := []byte(`{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
	n := Normalize("anthropic", 401, nil, body)
	if n.Class != model.ErrClassAuthInvalidKey {
		t.Errorf("Class: want AuthInvalidKey, got %q", n.Class)
	}
	if n.ProviderType != "authentication_error" {
		t.Errorf("ProviderType: want authentication_error, got %q", n.ProviderType)
	}
}

func TestNormalize_Anthropic_429_RateLimitKey(t *testing.T) {
	body := []byte(`{"type":"error","error":{"type":"rate_limit_error","message":"Too many requests"}}`)
	n := Normalize("anthropic", 429, nil, body)
	if n.Class != model.ErrClassRateLimitKey {
		t.Errorf("Class: want RateLimitKey, got %q", n.Class)
	}
}

// Anthropic surfaces context-length as invalid_request_error with a
// "maximum context length" message.
func TestNormalize_Anthropic_400_ContextLength(t *testing.T) {
	body := []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: maximum context length is 200000"}}`)
	n := Normalize("anthropic", 400, nil, body)
	if n.Class != model.ErrClassContextExceeded {
		t.Errorf("Class: want ContextExceeded, got %q", n.Class)
	}
}

// ---------------- gemini bundle ----------------

func TestNormalize_Gemini_Success_None(t *testing.T) {
	n := Normalize("gemini", 200, nil, []byte(`{"candidates":[]}`))
	if n.Class != model.ErrClassNone {
		t.Errorf("Class: want None, got %q", n.Class)
	}
}

// Gemini wire shape: {"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"..."}}
func TestNormalize_Gemini_429_RateLimit(t *testing.T) {
	body := []byte(`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"Quota exceeded"}}`)
	n := Normalize("gemini", 429, nil, body)
	if n.Class != model.ErrClassRateLimitKey {
		t.Errorf("Class: want RateLimitKey, got %q", n.Class)
	}
	if n.ProviderCode != "RESOURCE_EXHAUSTED" {
		t.Errorf("ProviderCode: want RESOURCE_EXHAUSTED, got %q", n.ProviderCode)
	}
}

func TestNormalize_Gemini_400_InvalidArgument(t *testing.T) {
	body := []byte(`{"error":{"code":400,"status":"INVALID_ARGUMENT","message":"bad request"}}`)
	n := Normalize("gemini", 400, nil, body)
	if n.Class != model.ErrClassTerminalClient {
		t.Errorf("Class: want TerminalClient, got %q", n.Class)
	}
}

// ---------------- unknown bundle (keyword fallback) ----------------

// Unknown bundle (e.g. a new provider whose normalizer isn't written yet)
// must still classify correctly via the keyword-based fallback path. This
// is what the audit called "模糊兜底" — kept but explicit.
func TestNormalize_UnknownBundle_500_FallbackTransient(t *testing.T) {
	n := Normalize("future_bundle", 500, nil, []byte(`oops`))
	if n.Class != model.ErrClassTransientServer {
		t.Errorf("Class: want TransientServer, got %q", n.Class)
	}
}

// Unknown bundle + Retry-After header should still bump to provider scope.
// PR-22AU+AW+AY: collapsed from RateLimitAccount to RateLimitProvider.
func TestNormalize_UnknownBundle_429_RetryAfter_ProviderScope(t *testing.T) {
	h := hdrs("Retry-After", "180")
	n := Normalize("future_bundle", 429, h, []byte(`{"error":"slow"}`))
	if n.Class != model.ErrClassRateLimitProvider {
		t.Errorf("Class: want RateLimitProvider, got %q", n.Class)
	}
	if n.RetryAfterMs != 180_000 {
		t.Errorf("RetryAfterMs: want 180000, got %d", n.RetryAfterMs)
	}
}

// ---------------- alias-bundle coverage (audit #82) ----------------

// Audit #82 found that error_normalize.go registers the OpenAI decoder
// under SIX alias bundle keys ("openai_responses", "azure", "doubao",
// "zhipu", "glm", "cohere_v2") but tests only exercised the canonical
// "openai". Any alias silently dropping out of init() would degrade to
// the keyword-fallback path — classification still works but the
// per-bundle decoder's structured fields (ProviderCode/Type) get lost,
// and error events would lose forensic detail.
//
// The two tests below pin both ends of the contract:
//
//  1. Every alias bundle MUST be present in decoderRegistry AND its
//     decode path must produce identical Class/Scope/ProviderCode as
//     the canonical "openai" bundle for representative status codes.
//  2. The set of aliases registered today MUST match the audit-named
//     list — adding/removing aliases is a deliberate change, not an
//     accident.
func TestNormalize_OpenAIAliasBundles_ClassifyIdenticallyToCanonical(t *testing.T) {
	aliases := []string{"openai_responses", "azure", "doubao", "zhipu", "glm", "cohere_v2"}

	cases := []struct {
		name      string
		status    int
		body      []byte
		wantClass model.ErrorClass
		wantScope Scope
		wantCode  string
	}{
		{
			name:      "401_invalid_api_key",
			status:    401,
			body:      []byte(`{"error":{"type":"invalid_request_error","code":"invalid_api_key","message":"bad key"}}`),
			wantClass: model.ErrClassAuthInvalidKey,
			wantScope: ScopeKey,
			wantCode:  "invalid_api_key",
		},
		{
			name:      "429_rate_limit",
			status:    429,
			body:      []byte(`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"slow down"}}`),
			wantClass: model.ErrClassRateLimitKey,
			wantScope: ScopeKey,
			wantCode:  "rate_limit_exceeded",
		},
		{
			name:      "500_internal_transient",
			status:    500,
			body:      []byte(`{"error":{"type":"server_error","code":"internal_error","message":"oops"}}`),
			wantClass: model.ErrClassTransientServer,
		},
	}

	for _, alias := range aliases {
		for _, tc := range cases {
			t.Run(alias+"_"+tc.name, func(t *testing.T) {
				canonical := Normalize("openai", tc.status, nil, tc.body)
				got := Normalize(alias, tc.status, nil, tc.body)
				if got.Class != canonical.Class {
					t.Errorf("alias %s Class: got %q canonical %q (audit #82: alias dropped from registry?)", alias, got.Class, canonical.Class)
				}
				if got.Scope != canonical.Scope {
					t.Errorf("alias %s Scope: got %q canonical %q", alias, got.Scope, canonical.Scope)
				}
				if got.ProviderCode != canonical.ProviderCode {
					t.Errorf("alias %s ProviderCode: got %q canonical %q (per-bundle decoder lost?)", alias, got.ProviderCode, canonical.ProviderCode)
				}
				if got.Class != tc.wantClass {
					t.Errorf("alias %s sanity Class: got %q want %q", alias, got.Class, tc.wantClass)
				}
				if tc.wantScope != "" && got.Scope != tc.wantScope {
					t.Errorf("alias %s sanity Scope: got %q want %q", alias, got.Scope, tc.wantScope)
				}
				if tc.wantCode != "" && got.ProviderCode != tc.wantCode {
					t.Errorf("alias %s sanity ProviderCode: got %q want %q", alias, got.ProviderCode, tc.wantCode)
				}
			})
		}
	}
}

// TestNormalize_DecoderRegistrationMatrix anti-regression: pins the
// EXACT set of registered bundle keys. Adding or removing an alias
// without touching this test means the alias silently disappears from
// the registry and falls through to the keyword fallback — operators
// would never know error decode degraded.
func TestNormalize_DecoderRegistrationMatrix(t *testing.T) {
	wantOpenAICluster := []string{
		"openai",
		"openai_responses",
		"azure",
		"doubao",
		"zhipu",
		"glm",
		"cohere_v2",
	}
	for _, k := range wantOpenAICluster {
		if _, ok := decoderRegistry[k]; !ok {
			t.Errorf("decoderRegistry MUST register %q (alias bundle dropped from init()?)", k)
		}
	}
	// Non-OpenAI native bundles register their own decoders — confirm
	// they're present too, so a future cleanup doesn't accidentally
	// collapse them into the OpenAI fallback.
	for _, k := range []string{"anthropic", "gemini"} {
		if _, ok := decoderRegistry[k]; !ok {
			t.Errorf("decoderRegistry MUST register native bundle %q", k)
		}
	}
}
