package ingress

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/model"
)

// Bug#3 (2026-05-22) — AbuseDetector over-eager.
//
// authAndDispatch + handleModels gate "should I feed the brute-force
// counter?" on apiErr.HTTPStatus == 401 || 403 alone. That catches:
//   - invalid_api_key (401)           — true brute-force signal
//   - api_key_revoked  (401)          — true brute-force signal
//   - api_key_expired  (401)          — true brute-force signal
//   - api_key_not_found(401)          — true brute-force signal
//   - key_suspended    (403)          — legitimate key, admin-paused
//   - ip_blocked       (403)          — IP whitelist failure on a legit key
//   - model_not_allowed(403)          — legit key, wrong model — perf-test smoke
//   - guardrail_violation (403)       — content rejection on a legit key
//
// A legit user running a perf test with the wrong model name (or hitting
// guardrails on a few prompts, or rotating IP off the whitelist) racks up
// 20 of these in 5 min → IP auto-banned for an hour → ALL subsequent
// requests get 403 ip_blocked even though the key + intent were fine.
// Symptom: "前面正常,后面都错".
//
// Fix: only record codes that genuinely indicate "credential not valid"
// — the original brute-force-scanner signal AbuseDetector was designed
// for. Everything else is a key-is-valid-but-request-denied case and
// MUST NOT feed the counter.
//
// This file pins the new selectivity. handle_models_abuse_feedback_test.go
// covers the same hook from the existing /v1/models site.

type fixedCodeChecker struct {
	status int
	code   string
	typ    string
}

func (c fixedCodeChecker) Name() string { return "fixed_code" }
func (c fixedCodeChecker) Check(_ *http.Request, _ *model.RequestContext) error {
	return &model.APIError{
		HTTPStatus: c.status,
		Type:       c.typ,
		Code:       c.code,
		Message:    "test",
	}
}

func TestAbuseFeedback_OnlyCredentialInvalidCodesRecord(t *testing.T) {
	cases := []struct {
		name         string
		status       int
		code         string
		typ          string
		shouldRecord bool
	}{
		// credential-invalid — true brute-force signal
		{"invalid_api_key", 401, "invalid_api_key", "authentication_error", true},
		{"api_key_not_found", 401, "api_key_not_found", "authentication_error", true},
		{"api_key_expired", 401, "api_key_expired", "authentication_error", true},
		{"api_key_revoked", 401, "api_key_revoked", "authentication_error", true},

		// 403 — legit key, request denied for other reasons. MUST NOT count.
		{"key_suspended_403", 403, "key_suspended", "permission_error", false},
		{"ip_blocked_whitelist_403", 403, "ip_blocked", "permission_error", false},
		{"model_not_allowed_403", 403, "model_not_allowed", "permission_error", false},
		{"guardrail_violation_403", 403, "guardrail_violation", "permission_error", false},

		// self-feedback: ip_blocklist + abuse_detector both emit code=ip_blocked
		// type=auth_error. Once banned, every subsequent request returns
		// this 403 — counting them would forever extend the ban TTL.
		{"ip_blocked_blocklist_self_feedback", 403, "ip_blocked", "auth_error", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, recorder := newModelsAbuseServer(t, fixedCodeChecker{
				status: tc.status, code: tc.code, typ: tc.typ,
			})

			req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
			req.RemoteAddr = "192.0.2.1:1234"
			req.Header.Set("X-Forwarded-For", "203.0.113.77")
			w := httptest.NewRecorder()
			srv.mux.ServeHTTP(w, req)

			if w.Code != tc.status {
				t.Fatalf("status: got %d want %d body=%s", w.Code, tc.status, w.Body.String())
			}
			got := recorder.snapshot()
			recorded := len(got) > 0
			if recorded != tc.shouldRecord {
				t.Fatalf("code=%s status=%d: shouldRecord=%v got recorded=%v (calls=%v)",
					tc.code, tc.status, tc.shouldRecord, recorded, got)
			}
		})
	}
}

// Ensure the abuse helper itself is hooked correctly — invoking via the
// auth.ShouldRecordAuthFailure path so the gateway-wide policy stays
// single-sourced and refactor-safe.
func TestShouldRecordAuthFailure_PolicyMatrix(t *testing.T) {
	cases := []struct {
		code string
		want bool
	}{
		{"invalid_api_key", true},
		{"api_key_not_found", true},
		{"api_key_expired", true},
		{"api_key_revoked", true},

		{"key_suspended", false},
		{"ip_blocked", false},
		{"ip_not_whitelisted", false},
		{"model_not_allowed", false},
		{"guardrail_violation", false},
		{"", false},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			err := &model.APIError{HTTPStatus: 403, Code: tc.code}
			if got := auth.ShouldRecordAuthFailure(err); got != tc.want {
				t.Errorf("code=%q: got %v want %v", tc.code, got, tc.want)
			}
		})
	}

	// nil safety: helper must not crash on nil
	if auth.ShouldRecordAuthFailure(nil) {
		t.Errorf("nil apiErr: want false")
	}
}
