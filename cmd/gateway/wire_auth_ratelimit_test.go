package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// Rate-limit end-to-end coverage that drives requests through the REAL
// production wire (cmd/gateway buildAuthChain → ingress.NewServer.Handler)
// rather than a hand-rolled test chain. Pair with
// TestBuildAuthChain_DrivesIngressAuthFlow's "rpm exceeded" subtest which
// already pins the RPM path; the cases below extend that to:
//
//  1. TPM — symmetric to RPM but increments by estimated_total per request.
//  2. The four data-shape failure modes that silently DISABLE enforcement,
//     each of which has been seen in production triage as
//     "RPM/TPM 限制无效":
//       a. KeyMeta.Policies = nil  (publisher didn't write any policy)
//       b. Policy.Window = ""      (matchesRateLimitPolicy filters out)
//       c. Policy.LimitValue <= 0  (matchesRateLimitPolicy filters out)
//       d. Policy.Scope mismatched (matchesPolicySubject filters out)
//
// All four "silent disable" cases assert that ten requests pass without
// any 429 — that is the observable symptom an operator would see.
//
// Conformance contract: if any case (1) ever fails, the production chain
// has regressed and per-key rate limiting is broken across the platform.
// If any case (2a-d) ever starts FAILING (i.e. emitting 429), the
// matchesRateLimitPolicy semantics have changed and the publisher contract
// must be re-documented in the same commit.

// rateLimitTestPolicy builds an EffectivePolicy matching the shape
// publisher writes for per-key rate limits.
func rateLimitTestPolicy(metric, scopeID string, limit int64, window string) model.EffectivePolicy {
	return model.EffectivePolicy{
		Version:         model.PolicySchemaVersion,
		PolicyID:        "rate_limit.key." + scopeID + "." + metric + "." + window + ".window_reject.test",
		PolicyType:      "rate_limit",
		ControlSemantic: "window_reject",
		SubjectSide:     "user",
		Metric:          metric,
		Scope:           "key",
		ScopeID:         scopeID,
		Window:          window,
		LimitValue:      limit,
		RuntimeKeys: model.PolicyRuntimeKeys{
			Family:      "rl",
			CountSuffix: "key:{scope_id}:" + metric + ":{window}:{window_id}",
		},
	}
}

// buildRateLimitGateway is the common test scaffold: real production
// auth chain assembly wired into a real ingress server with a stub
// dispatcher that just echoes 200. Returns the server and dispatcher
// so tests can drive HTTP requests + assert dispatcher call counts.
func buildRateLimitGateway(t *testing.T, keymeta *model.KeyMeta, token string) (http.Handler, *wireAuthDispatcher) {
	t.Helper()
	redis := newWireAuthRedisMock()
	if keymeta != nil {
		metaJSON, err := json.Marshal(keymeta)
		if err != nil {
			t.Fatalf("marshal keymeta: %v", err)
		}
		redis.setHash(configsync.KeyKeymeta, keyHashWireAuth(token), string(metaJSON))
	}
	cfg := &infra.Config{
		Environment: "dev",
		Limits:      infra.LimitsConfig{MaxBodySize: 1 << 20},
		Auth:        infra.AuthConfig{HMACSecret: wireAuthHMACSecret},
	}
	gwConfig := &configsync.GatewayConfig{
		Platform: &configsync.PlatformConfig{},
		Security: &configsync.SecurityPolicy{},
	}
	catalog := model.NewModelCatalog()
	dispatcher := &wireAuthDispatcher{}
	chain, _ := buildAuthChain(cfg, gwConfig, catalog, redis, wireAuthNoopEmitter{})
	srv := ingress.NewServer(cfg, dispatcher, chain, ingress.ServerOptions{
		Catalog: catalog,
		Metrics: observe.NewNoopRecorder(),
	})
	return srv.Handler(), dispatcher
}

func postChat(handler http.Handler, token, body string) *httptest.ResponseRecorder {
	resp := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	handler.ServeHTTP(resp, req)
	return resp
}

// TestBuildAuthChain_TPMExceeded pins TPM enforcement on the real
// production wire.
//
// TPM counts ESTIMATED TOKENS per request, not request count.
// estimateTokens (tpm_checker.go:101) returns
//
//	bodySize/4 + min(max_tokens, 4096)/2
//
// with floors of 1 on each side. A default Chat Completions request
// without explicit max_tokens lands at ~2063 tokens, so TPM=1 — the
// simplest possible "one unit allowed" case symmetric to RPM=1 — means
// the VERY FIRST request rejects: TPM=1 can never admit any real call
// because the minimum estimated total is 2 (input ≥ 1, output ≥ 1).
//
// This is the cleanest proof that:
//  1. TPM is enforced at all (request → 429, not 200)
//  2. The unit is tokens, not requests (1 request already rejects)
//  3. Reject reaches the response wire with the correct code + headers
//  4. Counter stays sticky across attempts (sending two requests does
//     NOT accidentally admit either)
func TestBuildAuthChain_TPMExceeded(t *testing.T) {
	const token = "tk-tpm-001"
	meta := &model.KeyMeta{
		SchemaVersion: model.PolicySchemaVersion,
		KeyID:         "k-tpm",
		Status:        model.KeyStatusActive,
		AllowedModels: []string{"gpt-4o"},
		ScopeAttrs:    map[string]string{"tenant_id": "tenant-tpm"},
		Policies: []model.EffectivePolicy{
			// TPM=1: tighter than the smallest possible request's
			// estimated tokens (2). Any real call must reject.
			rateLimitTestPolicy("tpm", "k-tpm", 1, "60s"),
		},
	}
	handler, dispatcher := buildRateLimitGateway(t, meta, token)

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`

	for i := range 2 {
		resp := postChat(handler, token, body)
		if resp.Code != http.StatusTooManyRequests {
			t.Fatalf("request #%d: TPM=1 must reject (estimated tokens ≥ 2 > 1); got %d body=%s",
				i+1, resp.Code, resp.Body.String())
		}
		if got := parseErrorCodeWireAuth(t, resp.Body.String()); got != "tpm_exceeded" {
			t.Fatalf("request #%d: expected tpm_exceeded code, got %q body=%s", i+1, got, resp.Body.String())
		}
		if got := resp.Header().Get("Retry-After"); got == "" {
			t.Fatalf("request #%d: 429 response must carry Retry-After header for client back-off", i+1)
		}
	}
	if dispatcher.calls != 0 {
		t.Fatalf("dispatcher MUST NOT be invoked when TPM rejects every request; got %d calls", dispatcher.calls)
	}
}

// TestBuildAuthChain_RateLimitWindowRollover pins the "after the 60s
// window expires, the limit resets and traffic resumes" behavior that
// the fixed-window + Redis-PEXPIRE algorithm relies on
// (rate_limit_policy_evaluator.go:36-40 sets PEXPIRE on first INCR;
// Redis deletes the key when TTL elapses; the next request finds no
// key and starts a fresh window with a new PEXPIRE).
//
// In real Redis the kernel ticks the clock for us; in tests
// ExpireRateLimitCounters() simulates that elapsed TTL deterministically
// without time.Sleep. Without this coverage a future regression that
// e.g. drops the PEXPIRE call (counter becomes effectively infinite
// because it never expires) or re-keys on every request (limit becomes
// a no-op) would not be caught by the existing "limit exceeded" tests.
func TestBuildAuthChain_RateLimitWindowRollover(t *testing.T) {
	const token = "tk-rpm-rollover"
	meta := &model.KeyMeta{
		SchemaVersion: model.PolicySchemaVersion,
		KeyID:         "k-rollover",
		Status:        model.KeyStatusActive,
		AllowedModels: []string{"gpt-4o"},
		ScopeAttrs:    map[string]string{"tenant_id": "tenant-rollover"},
		Policies: []model.EffectivePolicy{
			rateLimitTestPolicy("rpm", "k-rollover", 1, "60s"),
		},
	}

	redis := newWireAuthRedisMock()
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("marshal keymeta: %v", err)
	}
	redis.setHash(configsync.KeyKeymeta, keyHashWireAuth(token), string(metaJSON))

	cfg := &infra.Config{
		Environment: "dev",
		Limits:      infra.LimitsConfig{MaxBodySize: 1 << 20},
		Auth:        infra.AuthConfig{HMACSecret: wireAuthHMACSecret},
	}
	gwConfig := &configsync.GatewayConfig{
		Platform: &configsync.PlatformConfig{},
		Security: &configsync.SecurityPolicy{},
	}
	catalog := model.NewModelCatalog()
	dispatcher := &wireAuthDispatcher{}
	chain, _ := buildAuthChain(cfg, gwConfig, catalog, redis, wireAuthNoopEmitter{})
	srv := ingress.NewServer(cfg, dispatcher, chain, ingress.ServerOptions{
		Catalog: catalog,
		Metrics: observe.NewNoopRecorder(),
	})
	handler := srv.Handler()
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`

	// Phase 1: inside the first window — 1 admit, 1 reject.
	if resp := postChat(handler, token, body); resp.Code != http.StatusOK {
		t.Fatalf("phase1 req#1: RPM=1 first request should admit; got %d", resp.Code)
	}
	if resp := postChat(handler, token, body); resp.Code != http.StatusTooManyRequests {
		t.Fatalf("phase1 req#2: RPM=1 second request should reject; got %d", resp.Code)
	}
	if got := dispatcher.calls; got != 1 {
		t.Fatalf("phase1: dispatcher should be called exactly once; got %d", got)
	}

	// Phase 2: simulate Redis TTL expiring the counter. Real prod does
	// this automatically 60s after the window's first INCR; the mock
	// needs an explicit nudge.
	redis.ExpireRateLimitCounters()

	// Phase 3: next window — 1 admit again, then 1 reject again. If the
	// rollover were broken (e.g. PEXPIRE dropped, counter persisted past
	// TTL), req#3 would still reject and the test would fail.
	if resp := postChat(handler, token, body); resp.Code != http.StatusOK {
		t.Fatalf("phase3 req#3: after window expiry, fresh window must admit; got %d body=%s", resp.Code, resp.Body.String())
	}
	if resp := postChat(handler, token, body); resp.Code != http.StatusTooManyRequests {
		t.Fatalf("phase3 req#4: new window second request should reject; got %d body=%s", resp.Code, resp.Body.String())
	}
	if got := dispatcher.calls; got != 2 {
		t.Fatalf("end-state: dispatcher should be called exactly twice (once per window); got %d", got)
	}
}

// TestBuildAuthChain_RateLimitSilentlyDisabled is the FAILURE-MODE
// repro for the operator-facing "RPM/TPM 限制无效" symptom — KeyMeta
// shapes that publisher might actually write but that result in NO
// rate-limit enforcement (10 requests all pass with 200, no 429).
//
// These are the silent failure modes operators should suspect FIRST
// when the gateway appears to not enforce limits. To distinguish from
// publisher-side contract violations (which yield 500 instead of
// silent-pass), see TestBuildAuthChain_RateLimitContractRejected below.
//
// If a regression ever flips one of these subtests from "10 passes" to
// "429 after N requests", it means matchesRateLimitPolicy started
// accepting a broken policy shape and the publisher contract has drifted
// — that warrants attention at the contract level, not "fix the test".
func TestBuildAuthChain_RateLimitSilentlyDisabled(t *testing.T) {
	const token = "tk-silent-disable"
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`

	tests := []struct {
		name string
		meta *model.KeyMeta
	}{
		{
			name: "Policies_nil_publisher_never_wrote_policy",
			meta: &model.KeyMeta{
				SchemaVersion: model.PolicySchemaVersion,
				KeyID:         "k-no-pol",
				Status:        model.KeyStatusActive,
				AllowedModels: []string{"gpt-4o"},
				ScopeAttrs:    map[string]string{"tenant_id": "tenant-silent"},
				// Policies left nil — the local-seed default
				// (cmd/local-seed/main.go:109-114 omits the field entirely)
				// and a real publisher misconfiguration both land here.
			},
		},
		{
			name: "Policy_LimitValue_zero_filtered_by_matcher",
			meta: &model.KeyMeta{
				SchemaVersion: model.PolicySchemaVersion,
				KeyID:         "k-zero-limit",
				Status:        model.KeyStatusActive,
				AllowedModels: []string{"gpt-4o"},
				ScopeAttrs:    map[string]string{"tenant_id": "tenant-silent"},
				Policies: []model.EffectivePolicy{
					// LimitValue=0 — matchesRateLimitPolicy
					// (quota_policy_runtime.go:86) filters out via
					// `policy.LimitValue <= 0`.
					rateLimitTestPolicy("rpm", "k-zero-limit", 0, "60s"),
				},
			},
		},
		{
			name: "Policy_Scope_mismatch_filtered_by_subject_check",
			meta: &model.KeyMeta{
				SchemaVersion: model.PolicySchemaVersion,
				KeyID:         "k-scope-mismatch",
				Status:        model.KeyStatusActive,
				AllowedModels: []string{"gpt-4o"},
				ScopeAttrs:    map[string]string{"tenant_id": "tenant-silent"},
				Policies: []model.EffectivePolicy{
					// scope=key but ScopeID points at a DIFFERENT key —
					// matchesPolicySubject (quota_policy_runtime.go:138)
					// returns false because rc.KeyID="k-scope-mismatch"
					// != ScopeID="k-other". Publishers that copy-paste
					// policies between keys without updating ScopeID
					// land here.
					rateLimitTestPolicy("rpm", "k-other", 1, "60s"),
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, dispatcher := buildRateLimitGateway(t, tt.meta, token)
			for i := range 10 {
				resp := postChat(handler, token, body)
				if resp.Code != http.StatusOK {
					t.Fatalf("request #%d should pass (rate-limit silently disabled by data shape); got %d body=%s",
						i+1, resp.Code, resp.Body.String())
				}
			}
			if dispatcher.calls != 10 {
				t.Fatalf("expected all 10 requests to reach dispatcher (no enforcement); got %d calls", dispatcher.calls)
			}
		})
	}
}

// TestBuildAuthChain_RateLimitContractRejected pins the DISTINCT symptom
// where publisher writes a policy that fails KeyMeta contract validation:
// the request returns 422 invalid_key_policy (NOT 500 internal_error, NOT
// silent pass). Operators triaging "限制无效" should rule this out by
// checking for `keymeta contract validation failed` lines in gateway slog
// — which now pair with an `invalid_key_policy` error_code in the
// `<== 请求结束` summary line.
//
// Why 422 and not 500: 422 + invalid_request_error tells well-behaved
// SDKs to fail fast rather than retry-with-backoff (which would burn
// quota on a request that can never succeed until publisher fixes the
// policy). It also lets ops dashboards split "real internal bug" from
// "config-side broken" without grepping slog detail.
//
// Cases covered today:
//   - Policy.ControlSemantic=window_reject + Policy.Window="" →
//     contract validator rejects because window_reject without a window
//     is a publisher bug. (See internal/auth/policy_contract.go +
//     model.ErrInvalidKeyPolicy.)
func TestBuildAuthChain_RateLimitContractRejected(t *testing.T) {
	const token = "tk-contract-fail"
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`

	meta := &model.KeyMeta{
		SchemaVersion: model.PolicySchemaVersion,
		KeyID:         "k-no-window",
		Status:        model.KeyStatusActive,
		AllowedModels: []string{"gpt-4o"},
		ScopeAttrs:    map[string]string{"tenant_id": "tenant-contract"},
		Policies: []model.EffectivePolicy{
			// Window="" with ControlSemantic="window_reject" violates
			// the publisher contract. Gateway logs
			// "keymeta contract validation failed" + returns 422
			// invalid_key_policy.
			rateLimitTestPolicy("rpm", "k-no-window", 1, ""),
		},
	}

	handler, dispatcher := buildRateLimitGateway(t, meta, token)
	resp := postChat(handler, token, body)

	if resp.Code != http.StatusUnprocessableEntity {
		t.Fatalf("policy with window_reject + empty Window should yield 422 invalid_key_policy; got %d body=%s",
			resp.Code, resp.Body.String())
	}
	if dispatcher.calls != 0 {
		t.Fatalf("dispatcher MUST NOT be invoked on contract validation failure; got %d", dispatcher.calls)
	}
	if got := parseErrorCodeWireAuth(t, resp.Body.String()); got != "invalid_key_policy" {
		t.Fatalf("expected invalid_key_policy code on contract violation, got %q body=%s", got, resp.Body.String())
	}
}
