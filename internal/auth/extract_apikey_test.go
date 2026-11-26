package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth/keyhash"
	"github.com/tokenplatform/gateway/internal/model"
)

// Audit #48 regression suite. The bug:
//   - KeyValidator.extractKey was lenient (TrimSpace + ToLower("bearer "))
//   - RevokedKeysChecker had a private strict copy (HasPrefix "Bearer ")
//   - Net effect: a revoked key sent with "bearer ..." or "  Bearer ..."
//     passed KeyValidator (authenticated) but bypassed the revoked check
//
// These tests pin (a) the shared extractor's lenient behavior and
// (b) the actual end-to-end revoke detection across the bypass variants.

func TestExtractAPIKey_BearerLowercase(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("Authorization", "bearer tk-aaa")
	if got := ExtractAPIKey(r); got != "tk-aaa" {
		t.Errorf("lowercase bearer: got %q want %q", got, "tk-aaa")
	}
}

func TestExtractAPIKey_BearerMixedCase(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("Authorization", "BeArEr tk-bbb")
	if got := ExtractAPIKey(r); got != "tk-bbb" {
		t.Errorf("mixed case: got %q want %q", got, "tk-bbb")
	}
}

func TestExtractAPIKey_BearerLeadingWhitespace(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("Authorization", "   Bearer tk-ccc")
	if got := ExtractAPIKey(r); got != "tk-ccc" {
		t.Errorf("leading space: got %q want %q", got, "tk-ccc")
	}
}

func TestExtractAPIKey_BearerExtraInternalWhitespace(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("Authorization", "Bearer   tk-ddd  ")
	if got := ExtractAPIKey(r); got != "tk-ddd" {
		t.Errorf("trailing/inner space: got %q want %q", got, "tk-ddd")
	}
}

func TestExtractAPIKey_FallbackXAPIKey(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.Header.Set("x-api-key", "tk-anthropic")
	if got := ExtractAPIKey(r); got != "tk-anthropic" {
		t.Errorf("x-api-key: got %q", got)
	}
}

func TestExtractAPIKey_FallbackXGoogAPIKey(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1beta/models/x:generateContent", nil)
	r.Header.Set("x-goog-api-key", "tk-gemini")
	if got := ExtractAPIKey(r); got != "tk-gemini" {
		t.Errorf("x-goog-api-key: got %q", got)
	}
}

func TestExtractAPIKey_FallbackQueryParam(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1beta/models/x:generateContent?key=tk-from-query", nil)
	if got := ExtractAPIKey(r); got != "tk-from-query" {
		t.Errorf("query param: got %q", got)
	}
}

// Authorization beats the x-api-key fallback.
func TestExtractAPIKey_PriorityOrder(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/messages?key=q", nil)
	r.Header.Set("Authorization", "Bearer tk-auth")
	r.Header.Set("x-api-key", "tk-xapi")
	r.Header.Set("x-goog-api-key", "tk-goog")
	if got := ExtractAPIKey(r); got != "tk-auth" {
		t.Errorf("priority: got %q want tk-auth", got)
	}
}

func TestExtractAPIKey_BearerEmptyTokenFallsThrough(t *testing.T) {
	// "Bearer  " with no token after — should fall through to x-api-key.
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("Authorization", "Bearer  ")
	r.Header.Set("x-api-key", "tk-fallback")
	if got := ExtractAPIKey(r); got != "tk-fallback" {
		t.Errorf("empty bearer fallthrough: got %q", got)
	}
}

func TestExtractAPIKey_NoHeaders(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	if got := ExtractAPIKey(r); got != "" {
		t.Errorf("no headers: got %q want empty", got)
	}
}

// ===== End-to-end revocation tests: the actual bug scenario =====

// CENTRAL bug it prevents: revoked key passed via "bearer" lowercase
// (the on-wire form used by some SDKs that emit normalized header
// casing) used to slip past RevokedKeysChecker. KeyValidator further
// downstream would authenticate via lenient parsing → revoked key
// authenticated as a valid customer.
func TestRevokedKeysChecker_LowercaseBearer_DetectsRevocation(t *testing.T) {
	const secret = "test-secret"
	const token = "tk-revoked-xyz"
	c := NewRevokedKeysChecker(secret)
	c.UpdateRevokedSet([]string{keyhash.Compute(token, secret)})

	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("Authorization", "bearer "+token) // lowercase — pre-fix bypass vector

	rc := &model.RequestContext{}
	err := c.Check(r, rc)
	if err == nil {
		t.Fatal("lowercase bearer bypass — revoked key not detected (BUG)")
	}
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected APIError, got %T", err)
	}
	if apiErr.Code != "key_revoked" {
		t.Errorf("code: got %q want key_revoked", apiErr.Code)
	}
}

func TestRevokedKeysChecker_LeadingSpaceBearer_DetectsRevocation(t *testing.T) {
	const secret = "test-secret"
	const token = "tk-revoked-xyz"
	c := NewRevokedKeysChecker(secret)
	c.UpdateRevokedSet([]string{keyhash.Compute(token, secret)})

	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("Authorization", "  Bearer "+token) // leading whitespace — pre-fix bypass vector

	if err := c.Check(r, &model.RequestContext{}); err == nil {
		t.Fatal("leading-space Bearer bypass — revoked key not detected (BUG)")
	}
}

// Same lookup priority must hold across both extractors (KeyValidator
// + RevokedKeysChecker). Validate by sending tokens via each channel
// and asserting the revoked check fires.
func TestRevokedKeysChecker_RevocationViaXAPIKey(t *testing.T) {
	const secret = "test-secret"
	const token = "tk-anthropic-revoked"
	c := NewRevokedKeysChecker(secret)
	c.UpdateRevokedSet([]string{keyhash.Compute(token, secret)})

	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.Header.Set("x-api-key", token)
	if err := c.Check(r, &model.RequestContext{}); err == nil {
		t.Fatal("x-api-key path: revoked key not detected")
	}
}

func TestRevokedKeysChecker_RevocationViaXGoogAPIKey(t *testing.T) {
	const secret = "test-secret"
	const token = "tk-gemini-revoked"
	c := NewRevokedKeysChecker(secret)
	c.UpdateRevokedSet([]string{keyhash.Compute(token, secret)})

	r := httptest.NewRequest(http.MethodPost, "/v1beta/models/x:generateContent", nil)
	r.Header.Set("x-goog-api-key", token)
	if err := c.Check(r, &model.RequestContext{}); err == nil {
		t.Fatal("x-goog-api-key path: revoked key not detected")
	}
}

func TestRevokedKeysChecker_NonRevokedPasses(t *testing.T) {
	const secret = "test-secret"
	c := NewRevokedKeysChecker(secret)
	c.UpdateRevokedSet([]string{keyhash.Compute("tk-revoked", secret)})

	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("Authorization", "Bearer tk-not-revoked")
	if err := c.Check(r, &model.RequestContext{}); err != nil {
		t.Errorf("non-revoked must pass; got %v", err)
	}
}

func TestRevokedKeysChecker_NoTokenPasses(t *testing.T) {
	// No token → KeyValidator handles MissingAPIKey. Revoked checker fails open.
	c := NewRevokedKeysChecker("test-secret")
	c.UpdateRevokedSet([]string{keyhash.Compute("tk-revoked", "test-secret")})

	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	if err := c.Check(r, &model.RequestContext{}); err != nil {
		t.Errorf("no token must fail open; got %v", err)
	}
}

func TestRevokedKeysChecker_EmptyRevokedSet_NoOp(t *testing.T) {
	c := NewRevokedKeysChecker("test-secret")
	// No UpdateRevokedSet call → revoked map empty.

	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("Authorization", "Bearer tk-whatever")
	if err := c.Check(r, &model.RequestContext{}); err != nil {
		t.Errorf("empty revoked set must short-circuit; got %v", err)
	}
}

// Drift-check: KeyValidator.extractKey and RevokedKeysChecker MUST
// extract the same token for the same headers. If anyone reintroduces
// a local copy of the extractor, this test catches it by comparing
// hashes derived from both paths.
func TestExtractAPIKey_DriftCheck_KeyValidatorSeesSameToken(t *testing.T) {
	v := NewKeyValidator("test-secret", nil)
	cases := []struct {
		name        string
		headerName  string
		headerValue string
	}{
		{"bearer-lower", "Authorization", "bearer tk-1"},
		{"bearer-mixed", "Authorization", "BeArEr tk-2"},
		{"bearer-leading-space", "Authorization", "  Bearer tk-3"},
		{"x-api-key", "x-api-key", "tk-4"},
		{"x-goog-api-key", "x-goog-api-key", "tk-5"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/", nil)
			r.Header.Set(c.headerName, c.headerValue)
			fromShared := ExtractAPIKey(r)
			fromValidator := v.extractKey(r)
			if fromShared != fromValidator {
				t.Errorf("extractor drift! shared=%q validator=%q", fromShared, fromValidator)
			}
		})
	}
}
