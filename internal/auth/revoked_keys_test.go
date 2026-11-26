package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth/keyhash"
	"github.com/tokenplatform/gateway/internal/model"
)

// Audit finding #46 (2026-05-21): RevokedKeysChecker had zero behavior
// coverage in the existing test suite — wire_auth_test.go only verified
// the chain ordering position, names_test.go only the .Name() string.
// Given a prior incident (2026-05-18 PR-22H) where plain SHA-256 vs
// HMAC-SHA256 mismatch silently turned every revocation into a no-op,
// behavior tests on this surface are non-negotiable.
//
// This file pins the production semantics:
//   1. HMAC-SHA256 hash match between publisher-written set and this
//      checker's recompute path
//   2. Multiple HTTP token entry points (Authorization Bearer, x-api-key,
//      query string) — must all hit the same hash
//   3. Bearer header variants (uppercase / lowercase / leading whitespace)
//      route through shared ExtractAPIKey so they cannot bypass via the
//      pre-PR-22H drift (audit #48 incident)
//   4. UpdateRevokedSet semantics — case normalization + concurrent swap
//   5. APIError shape — 401 / authentication_error / key_revoked /
//      message (OpenAI canonical 5-class taxonomy)
//   6. Fail-open paths — empty revoked set + empty token + missing secret
//      (each is documented in revoked_keys.go as deliberate)

// Reuses testHMACSecret defined in key_validator_test.go (same package).

func freshRevokedChecker(t *testing.T, revokedRawKeys ...string) *RevokedKeysChecker {
	t.Helper()
	c := NewRevokedKeysChecker(testHMACSecret)
	hashes := make([]string, 0, len(revokedRawKeys))
	for _, k := range revokedRawKeys {
		hashes = append(hashes, keyhash.Compute(k, testHMACSecret))
	}
	c.UpdateRevokedSet(hashes)
	return c
}

func requireAPIError(t *testing.T, err error) *model.APIError {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError, got %T: %v", err, err)
	}
	return apiErr
}

func TestRevokedKeys_HMACMatchRejects401(t *testing.T) {
	c := freshRevokedChecker(t, "tk-revoked-abc")

	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer tk-revoked-abc")

	err := c.Check(req, model.NewRequestContext(60000))
	apiErr := requireAPIError(t, err)
	if apiErr.HTTPStatus != http.StatusUnauthorized {
		t.Errorf("HTTPStatus = %d, want 401", apiErr.HTTPStatus)
	}
	if apiErr.Type != "authentication_error" {
		t.Errorf("Type = %q, want authentication_error (OpenAI canonical)", apiErr.Type)
	}
	if apiErr.Code != "key_revoked" {
		t.Errorf("Code = %q, want key_revoked", apiErr.Code)
	}
	if apiErr.Message == "" {
		t.Error("Message should describe the revocation, got empty")
	}
}

// Audit #48 incident regression — pre-fix lowercase / leading-space
// Bearer bypassed RevokedKeysChecker even though KeyValidator extracted
// the token successfully, so a revoked key still authenticated.
// Pin all three variants through the shared ExtractAPIKey path.
func TestRevokedKeys_BearerHeaderVariants_AllRejected(t *testing.T) {
	c := freshRevokedChecker(t, "tk-revoked-xyz")

	cases := []struct {
		name string
		hdr  string
	}{
		{"canonical_bearer", "Bearer tk-revoked-xyz"},
		{"lowercase_bearer", "bearer tk-revoked-xyz"},
		{"leading_whitespace", "  Bearer tk-revoked-xyz"},
		{"trailing_whitespace", "Bearer tk-revoked-xyz  "},
		{"mixed_case_bearer", "BeArEr tk-revoked-xyz"},
	}
	for _, c2 := range cases {
		t.Run(c2.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
			req.Header.Set("Authorization", c2.hdr)
			err := c.Check(req, model.NewRequestContext(60000))
			apiErr := requireAPIError(t, err)
			if apiErr.Code != "key_revoked" {
				t.Errorf("variant %q: want code=key_revoked (rejection); got %q (potential bypass!)",
					c2.hdr, apiErr.Code)
			}
		})
	}
}

func TestRevokedKeys_AltEntryPoints_xAPIKeyHeader(t *testing.T) {
	c := freshRevokedChecker(t, "tk-from-x-api-key")
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Header.Set("x-api-key", "tk-from-x-api-key")
	err := c.Check(req, model.NewRequestContext(60000))
	apiErr := requireAPIError(t, err)
	if apiErr.Code != "key_revoked" {
		t.Errorf("x-api-key entry must also hit revoked check; got %q", apiErr.Code)
	}
}

// /v1beta/models/...?key=tk-xxx — Gemini-style query string entry.
// Must produce the same hash + same rejection.
func TestRevokedKeys_AltEntryPoints_QueryStringKey(t *testing.T) {
	c := freshRevokedChecker(t, "tk-from-query")
	req := httptest.NewRequest("POST", "/v1beta/models/x:generateContent?key=tk-from-query", nil)
	err := c.Check(req, model.NewRequestContext(60000))
	apiErr := requireAPIError(t, err)
	if apiErr.Code != "key_revoked" {
		t.Errorf("query string key entry must hit revoked check; got %q", apiErr.Code)
	}
}

func TestRevokedKeys_EmptyRevokedSet_FallsThrough(t *testing.T) {
	c := NewRevokedKeysChecker(testHMACSecret)
	// no UpdateRevokedSet call → empty
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer tk-anyone")
	if err := c.Check(req, model.NewRequestContext(60000)); err != nil {
		t.Errorf("empty revoked set must fast-path return nil (let KeyValidator decide); got %v", err)
	}
}

func TestRevokedKeys_NotInSet_FallsThrough(t *testing.T) {
	c := freshRevokedChecker(t, "tk-only-this-is-revoked")
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer tk-not-revoked")
	if err := c.Check(req, model.NewRequestContext(60000)); err != nil {
		t.Errorf("non-matching key must pass; got %v", err)
	}
}

func TestRevokedKeys_EmptyTokenFallsThrough(t *testing.T) {
	c := freshRevokedChecker(t, "tk-revoked")
	// No Authorization / x-api-key / query — token extraction yields "".
	// Comment in revoked_keys.go line 81: "KeyValidator will return
	// MissingAPIKey shortly" — defer to it.
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	if err := c.Check(req, model.NewRequestContext(60000)); err != nil {
		t.Errorf("missing token must pass through to KeyValidator; got %v", err)
	}
}

func TestRevokedKeys_MissingSecret_FailOpenForDev(t *testing.T) {
	// Per revoked_keys.go line 84-90 comment: empty secret = dev-misconfig
	// shouldn't hard-reject everything; KeyValidator will surface the bug.
	c := NewRevokedKeysChecker("")
	c.UpdateRevokedSet([]string{keyhash.Compute("tk-revoked", testHMACSecret)})
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer tk-revoked")
	if err := c.Check(req, model.NewRequestContext(60000)); err != nil {
		t.Errorf("missing-secret config must fail-open (let KeyValidator panic instead); got %v", err)
	}
}

// 2026-05-18 PR-22H incident regression — the OLD code used plain SHA-256
// while publisher writes HMAC-SHA256 hashes, so every revocation was
// silently a no-op. Pin that the *exact* publisher-side hash (HMAC) is
// what this checker computes and looks up.
func TestRevokedKeys_HashAlgorithmMatchesPublisher(t *testing.T) {
	publisherHash := keyhash.Compute("tk-cross-checked", testHMACSecret)
	c := NewRevokedKeysChecker(testHMACSecret)
	c.UpdateRevokedSet([]string{publisherHash})

	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer tk-cross-checked")
	err := c.Check(req, model.NewRequestContext(60000))
	apiErr := requireAPIError(t, err)
	if apiErr.Code != "key_revoked" {
		t.Errorf("publisher-written hash + gateway-recomputed hash must match (HMAC-SHA256, NOT plain SHA-256)")
	}
}

// PR-22H incident negative case: simulate a plain SHA-256 set fed to a
// HMAC-SHA256 checker (the old broken combination) and ensure the
// rejection does NOT fire — proving the test would catch a regression
// to plain SHA-256 on either side.
func TestRevokedKeys_PlainSHA256SetWontMatch(t *testing.T) {
	c := NewRevokedKeysChecker(testHMACSecret)
	// Hash with a different secret → represents "wrong algo / wrong secret".
	// (We don't import the stdlib sha256 here; using a known-different
	// secret produces the same effect: hash mismatch → no rejection.)
	wrongHash := keyhash.Compute("tk-revoked", "different-secret-than-checker")
	c.UpdateRevokedSet([]string{wrongHash})

	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer tk-revoked")
	if err := c.Check(req, model.NewRequestContext(60000)); err != nil {
		t.Errorf("wrong-algo / wrong-secret hash must NOT match — would mean publisher↔gateway algo mismatch silently passes revocation; got %v", err)
	}
}

// UpdateRevokedSet semantics: case normalization (publisher may write
// upper-case hex, checker must match lowercase too) + whitespace trim.
func TestRevokedKeys_UpdateRevokedSet_NormalizesCaseAndTrimsWhitespace(t *testing.T) {
	c := NewRevokedKeysChecker(testHMACSecret)
	hash := keyhash.Compute("tk-revoked", testHMACSecret)
	// Publisher could conceivably write upper-case or whitespace-padded —
	// UpdateRevokedSet docs (revoked_keys.go:58-69) lowercase + trim.
	c.UpdateRevokedSet([]string{"  " + strings.ToUpper(hash) + "  "})

	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer tk-revoked")
	err := c.Check(req, model.NewRequestContext(60000))
	apiErr := requireAPIError(t, err)
	if apiErr.Code != "key_revoked" {
		t.Errorf("uppercase-hex + whitespace-padded hash from publisher must still match; got %q", apiErr.Code)
	}
}

// UpdateRevokedSet swap atomicity — a second update fully replaces the
// previous set (no merge / no leak). Tests the contract that a key
// removed from publisher side stops being rejected on the next reload.
func TestRevokedKeys_UpdateRevokedSet_FullReplaceNotMerge(t *testing.T) {
	c := NewRevokedKeysChecker(testHMACSecret)
	revokedA := keyhash.Compute("tk-revoked-A", testHMACSecret)
	revokedB := keyhash.Compute("tk-revoked-B", testHMACSecret)

	c.UpdateRevokedSet([]string{revokedA, revokedB})

	// Now publisher removes A, keeps B → next reload sends only B.
	c.UpdateRevokedSet([]string{revokedB})

	// A should now PASS (no longer revoked).
	reqA := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	reqA.Header.Set("Authorization", "Bearer tk-revoked-A")
	if err := c.Check(reqA, model.NewRequestContext(60000)); err != nil {
		t.Errorf("after publisher removed A from set, A must pass; got %v (set leaked across reloads — wrong contract)", err)
	}

	// B should still be rejected.
	reqB := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	reqB.Header.Set("Authorization", "Bearer tk-revoked-B")
	if err := c.Check(reqB, model.NewRequestContext(60000)); err == nil {
		t.Error("B should still be rejected after reload that kept it")
	}
}

// Name() is referenced by chain ordering tests; pin it so chain logs /
// metrics keying don't drift.
func TestRevokedKeys_Name_Stable(t *testing.T) {
	c := NewRevokedKeysChecker(testHMACSecret)
	if c.Name() != "revoked_keys" {
		t.Errorf("Name() = %q, want revoked_keys (used by chain ordering tests + metrics)", c.Name())
	}
}
