package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/auth/keyhash"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

type wireAuthRedisMock struct {
	mu        sync.Mutex
	hashes    map[string]map[string]string
	strings   map[string]string
	hgetCalls int
}

func newWireAuthRedisMock() *wireAuthRedisMock {
	return &wireAuthRedisMock{
		hashes:  make(map[string]map[string]string),
		strings: make(map[string]string),
	}
}

func (m *wireAuthRedisMock) setHash(key, field, value string) {
	if m.hashes[key] == nil {
		m.hashes[key] = make(map[string]string)
	}
	m.hashes[key][field] = value
}

func (m *wireAuthRedisMock) Eval(_ context.Context, _ string, keys []string, args ...any) (any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(keys) == 0 {
		return nil, nil
	}
	if len(args) < 5 {
		return nil, nil
	}

	limit := toInt64WireAuth(args[0])
	incr := toInt64WireAuth(args[1])
	windowMs := toInt64WireAuth(args[2])
	name := toStringWireAuth(args[3])
	policyID := toStringWireAuth(args[4])

	key := keys[0]
	current, _ := strconv.ParseInt(m.strings[key], 10, 64)
	current += incr
	m.strings[key] = strconv.FormatInt(current, 10)

	if limit > 0 && current > limit {
		return []any{int64(0), name, current, policyID}, nil
	}
	_ = windowMs // TTL not simulated automatically — call ExpireRateLimitCounters to force expiry in tests that need window rollover.
	return []any{int64(1), "", int64(0), ""}, nil
}

// ExpireRateLimitCounters simulates Redis TTL expiry on every rate-limit
// key the mock has accumulated. Tests use this between phases to model
// "the 60s window elapsed; counters reset to 0 on the next request".
// The production gateway relies on Redis-side PEXPIRE for the same effect
// (see internal/auth/rate_limit_policy_evaluator.go:36-40).
//
// Filters on the gw2:rl: prefix so KeyValidator / idempotency / other
// non-rate-limit string-keyed Redis state stays intact across calls.
func (m *wireAuthRedisMock) ExpireRateLimitCounters() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k := range m.strings {
		if strings.HasPrefix(k, "gw2:rl:") {
			delete(m.strings, k)
		}
	}
}

func (m *wireAuthRedisMock) Get(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	val, ok := m.strings[key]
	if !ok {
		return "", infra.ErrRedisNil
	}
	return val, nil
}

func (m *wireAuthRedisMock) Set(_ context.Context, key string, value string, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.strings[key] = value
	return nil
}

func (m *wireAuthRedisMock) Incr(_ context.Context, key string) (int64, error) {
	return m.IncrBy(context.Background(), key, 1)
}

func (m *wireAuthRedisMock) IncrBy(_ context.Context, key string, delta int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	current, _ := strconv.ParseInt(m.strings[key], 10, 64)
	current += delta
	m.strings[key] = strconv.FormatInt(current, 10)
	return current, nil
}

func (m *wireAuthRedisMock) Decr(_ context.Context, key string) (int64, error) {
	return m.IncrBy(context.Background(), key, -1)
}

func (m *wireAuthRedisMock) Ping(_ context.Context) error { return nil }

func (m *wireAuthRedisMock) HGet(_ context.Context, key, field string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hgetCalls++
	if m.hashes[key] == nil {
		return "", infra.ErrRedisNil
	}
	val, ok := m.hashes[key][field]
	if !ok {
		return "", infra.ErrRedisNil
	}
	return val, nil
}

func (m *wireAuthRedisMock) HGetAll(_ context.Context, key string) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	src := m.hashes[key]
	if len(src) == 0 {
		return map[string]string{}, nil
	}
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out, nil
}

func (m *wireAuthRedisMock) hgetCallCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hgetCalls
}

func (m *wireAuthRedisMock) HSet(_ context.Context, key, field, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setHash(key, field, value)
	return nil
}

func (m *wireAuthRedisMock) HDel(_ context.Context, key, field string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hashes[key] != nil {
		delete(m.hashes[key], field)
	}
	return nil
}

func (m *wireAuthRedisMock) Del(_ context.Context, _ string) error { return nil }

func (m *wireAuthRedisMock) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return make(chan string), nil
}

func (m *wireAuthRedisMock) Publish(_ context.Context, _ string, _ string) error { return nil }
func (m *wireAuthRedisMock) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "0-1", nil
}
func (m *wireAuthRedisMock) PTTL(_ context.Context, _ string) (int64, error) { return -2, nil }
func (m *wireAuthRedisMock) Close() error                                    { return nil }

type wireAuthNoopEmitter struct{}

func (wireAuthNoopEmitter) EmitUsage(_ *model.UsageEvent) {}
func (wireAuthNoopEmitter) EmitOps(_ *model.OpsEvent)     {}

type wireAuthDispatcher struct {
	calls int
}

func (d *wireAuthDispatcher) ReleaseConcurrency(_ context.Context, _ *model.RequestContext) {}

func (d *wireAuthDispatcher) Dispatch(w http.ResponseWriter, _ *http.Request, _ *model.RequestContext) {
	d.calls++
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{}})
}

func TestBuildAuthChain_RegistersExpectedCheckersInOrder(t *testing.T) {
	redis := newWireAuthRedisMock()
	cfg := &infra.Config{Environment: "dev", Auth: infra.AuthConfig{HMACSecret: wireAuthHMACSecret}}
	gwConfig := &configsync.GatewayConfig{
		Platform: &configsync.PlatformConfig{},
		Security: &configsync.SecurityPolicy{},
	}
	catalog := model.NewModelCatalog()

	chain, _ := buildAuthChain(cfg, gwConfig, catalog, redis, wireAuthNoopEmitter{})

	want := []string{
		// B1 fix: blacklist runs FIRST so bad IPs / revoked keys do not
		// consume the rate-limit counters legitimate users share.
		"ip_blocklist",
		"revoked_keys",
		"abuse_detector",
		// preauth_ip_limiter 已从主链路下线（见 wire_auth.go 2026-05-25 注释）
		"platform_limiter",
		"key_validator",
		"status_checker",
		"expiry_checker",
		// 2026-05-26: ip_whitelist 已从主链路下线(见 wire_auth.go 同日注释)。
		// 依赖 server.trusted_proxies 配齐 + 部署文档 + 启动 fail-fast 这三
		// 条修完后再决定是否恢复。
		// G7 ProductContext admission: MUST sit after the 401-class identity
		// checkers and BEFORE model_permission — ADR-0011 ordering: "key not
		// entitled to this gate's product" (product_context_mismatch) beats
		// "model not in whitelist" (model_not_allowed).
		"product_context",
		"model_permission",
		"guardrail_checker",
		"idempotency_checker",
		// tenant_bucket_checker removed (publisher V2 spec §23.1 — tenant-level
		// fairness moved out of gateway).
		"policy_resolver",
		// V1-G7: token-based single-call ceiling (O(1), no Redis)
		"single_call_cap",
		// V2: BalanceGate reads gw:key_balance Hash (publisher V2 spec §2.2 unit 2)
		"balance_gate",
		"unified_policy_gate",
	}
	if got := chain.Names(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected auth chain order:\nwant=%v\ngot =%v", want, got)
	}
}

func TestBuildAuthChain_RetiredInternalHeadersDoNotBypassKeyLookup(t *testing.T) {
	redis := newWireAuthRedisMock()
	cfg := &infra.Config{
		Environment: "dev",
		Limits:      infra.LimitsConfig{MaxBodySize: 1 << 20},
		Auth: infra.AuthConfig{
			HMACSecret: wireAuthHMACSecret,
		},
	}
	gwConfig := &configsync.GatewayConfig{
		Platform: &configsync.PlatformConfig{},
		Security: &configsync.SecurityPolicy{},
	}
	chain, _ := buildAuthChain(cfg, gwConfig, model.NewModelCatalog(), redis, wireAuthNoopEmitter{})
	dispatcher := &wireAuthDispatcher{}
	server := ingress.NewServer(cfg, dispatcher, chain, ingress.ServerOptions{Emitter: wireAuthNoopEmitter{}})

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stream":false,"max_tokens":16}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer retired-service-token")
	req.Header.Set("X-Ruidong-Auth-Mode", "internal")
	req.Header.Set("X-Ruidong-Service", "user-api")
	req.Header.Set("X-Ruidong-Source", "playground")
	req.Header.Set("X-Ruidong-User-Id", "user-1")
	req.Header.Set("X-Ruidong-Tenant-Id", "tenant-1")
	rr := httptest.NewRecorder()
	server.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d body=%s", rr.Code, rr.Body.String())
	}
	if dispatcher.calls != 0 {
		t.Fatalf("dispatcher calls=%d, want 0", dispatcher.calls)
	}
	if calls := redis.hgetCallCount(); calls == 0 {
		t.Fatal("retired internal headers bypassed the regular API-key metadata lookup")
	}
	if !strings.Contains(rr.Body.String(), "invalid_api_key") {
		t.Fatalf("retired internal headers must use regular API-key validation: %s", rr.Body.String())
	}
}

func TestBuildAuthChain_DrivesIngressAuthFlow(t *testing.T) {
	now := time.Now().Unix()
	rpmPolicy := model.EffectivePolicy{
		Version:         model.PolicySchemaVersion,
		PolicyID:        "rate_limit.key.k-rpm.rpm.60s.window_reject.test",
		PolicyType:      "rate_limit",
		ControlSemantic: "window_reject",
		SubjectSide:     "user",
		Metric:          "rpm",
		Scope:           "key",
		ScopeID:         "k-rpm",
		Window:          "60s",
		LimitValue:      1,
		RuntimeKeys: model.PolicyRuntimeKeys{
			Family:      "rl",
			CountSuffix: "key:{scope_id}:rpm:{window}:{window_id}",
		},
	}

	tests := []struct {
		name       string
		token      string
		meta       *model.KeyMeta
		requests   int
		wantStatus int
		wantCode   string
		wantCalls  int
	}{
		{
			name:       "missing key",
			requests:   1,
			wantStatus: http.StatusUnauthorized,
			wantCode:   "missing_api_key",
			wantCalls:  0,
		},
		{
			name:  "valid key passes to dispatcher",
			token: "tk-valid-001",
			meta: &model.KeyMeta{
				SchemaVersion: model.PolicySchemaVersion,
				KeyID:         "k-valid",
				ScopeAttrs: map[string]string{
					"tenant_id":    "tenant-valid",
					"workspace_id": "ws-valid",
				},
				Status:        model.KeyStatusActive,
				ExpiresAt:     0,
				AllowedModels: []string{"gpt-4o"},
			},
			requests:   1,
			wantStatus: http.StatusOK,
			wantCalls:  1,
		},
		{
			name:  "expired key rejected",
			token: "tk-expired-001",
			meta: &model.KeyMeta{
				SchemaVersion: model.PolicySchemaVersion,
				KeyID:         "k-expired",
				ScopeAttrs: map[string]string{
					"tenant_id":    "tenant-expired",
					"workspace_id": "ws-expired",
				},
				Status:        model.KeyStatusActive,
				ExpiresAt:     now - 10,
				AllowedModels: []string{"gpt-4o"},
			},
			requests:   1,
			wantStatus: http.StatusUnauthorized,
			wantCode:   "api_key_expired",
			wantCalls:  0,
		},
		{
			name:  "rpm exceeded returns 429",
			token: "tk-rpm-001",
			meta: &model.KeyMeta{
				SchemaVersion: model.PolicySchemaVersion,
				KeyID:         "k-rpm",
				ScopeAttrs: map[string]string{
					"tenant_id":    "tenant-rpm",
					"workspace_id": "ws-rpm",
				},
				Status:        model.KeyStatusActive,
				ExpiresAt:     0,
				AllowedModels: []string{"gpt-4o"},
				Policies:      []model.EffectivePolicy{rpmPolicy},
			},
			requests:   2,
			wantStatus: http.StatusTooManyRequests,
			wantCode:   "rpm_exceeded",
			wantCalls:  1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			redis := newWireAuthRedisMock()
			if tt.meta != nil {
				metaJSON, err := json.Marshal(tt.meta)
				if err != nil {
					t.Fatalf("marshal keymeta: %v", err)
				}
				redis.setHash(configsync.KeyKeymeta, keyHashWireAuth(tt.token), string(metaJSON))
			}

			cfg := &infra.Config{Environment: "dev", Limits: infra.LimitsConfig{MaxBodySize: 1 << 20}, Auth: infra.AuthConfig{HMACSecret: wireAuthHMACSecret}}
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

			var lastResp *httptest.ResponseRecorder
			for i := 0; i < tt.requests; i++ {
				lastResp = httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
				req.Header.Set("Content-Type", "application/json")
				if tt.token != "" {
					req.Header.Set("Authorization", "Bearer "+tt.token)
				}
				srv.Handler().ServeHTTP(lastResp, req)
			}

			if lastResp == nil {
				t.Fatal("expected response recorder")
			}
			if lastResp.Code != tt.wantStatus {
				t.Fatalf("expected status %d, got %d body=%s", tt.wantStatus, lastResp.Code, lastResp.Body.String())
			}
			if dispatcher.calls != tt.wantCalls {
				t.Fatalf("expected dispatcher calls=%d, got %d", tt.wantCalls, dispatcher.calls)
			}
			if tt.wantCode != "" {
				if got := parseErrorCodeWireAuth(t, lastResp.Body.String()); got != tt.wantCode {
					t.Fatalf("expected error code %q, got %q body=%s", tt.wantCode, got, lastResp.Body.String())
				}
			}
		})
	}
}

// TestBuildAuthChain_BalanceGate_E2E exercises the publisher V2 KeyBalance
// contract end-to-end against the real auth chain (KeyValidator → ... →
// BalanceGate → UnifiedPolicyGate → dispatcher). It simulates the exact
// Redis writes publisher.SetKeyBalance emits and asserts that:
//
//   - balance=1 (or absent during V1 transition) → 200, dispatcher invoked
//   - balance=0 + reason → 402 with code matching the reason, dispatcher NOT invoked
//   - flipping back to 1 (via HSET + HDEL reason, mirroring publisher) → 200 again
//
// If this test ever starts failing it means a config / wire regression
// silently broke the only contract by which control-server billing can
// stop spending — fail loud, not silent.
func TestBuildAuthChain_BalanceGate_E2E(t *testing.T) {
	const (
		token = "tk-balance-001"
		keyID = "k-balance-001"
	)
	meta := &model.KeyMeta{
		SchemaVersion: model.PolicySchemaVersion,
		KeyID:         keyID,
		ScopeAttrs:    map[string]string{"tenant_id": "tenant-balance", "workspace_id": "ws-balance"},
		Status:        model.KeyStatusActive,
		AllowedModels: []string{"gpt-4o"},
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("marshal meta: %v", err)
	}

	redis := newWireAuthRedisMock()
	redis.setHash(configsync.KeyKeymeta, keyHashWireAuth(token), string(metaJSON))

	cfg := &infra.Config{Environment: "dev", Limits: infra.LimitsConfig{MaxBodySize: 1 << 20}, Auth: infra.AuthConfig{HMACSecret: wireAuthHMACSecret}}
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

	send := func(t *testing.T) *httptest.ResponseRecorder {
		t.Helper()
		resp := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		srv.Handler().ServeHTTP(resp, req)
		return resp
	}

	// Phase 1: pre-publisher state — gw:key_balance Hash is empty.
	// Per V1 transition semantics, absent field admits.
	t.Run("absent_field_admits", func(t *testing.T) {
		dispatcher.calls = 0
		resp := send(t)
		if resp.Code != http.StatusOK {
			t.Fatalf("absent balance field should admit: got %d body=%s", resp.Code, resp.Body.String())
		}
		if dispatcher.calls != 1 {
			t.Fatalf("dispatcher should be invoked: calls=%d", dispatcher.calls)
		}
	})

	// Phase 2: publisher.SetKeyBalance(KeyID, false, "balance_depleted") writes:
	//   HSET gw:key_balance_reason field=keyID value=reason
	//   HSET gw:key_balance        field=keyID value="0"
	// Gateway should reject the very next request — no control-server
	// intermediary, no Pub/Sub subscription required for correctness
	// (every BalanceGate call HGets fresh).
	t.Run("publisher_sets_zero_then_gateway_denies", func(t *testing.T) {
		redis.setHash("gw:key_balance_reason", keyID, "balance_depleted")
		redis.setHash("gw:key_balance", keyID, "0")

		dispatcher.calls = 0
		resp := send(t)
		if resp.Code != http.StatusPaymentRequired {
			t.Fatalf("balance=0 should deny with 402: got %d body=%s", resp.Code, resp.Body.String())
		}
		if dispatcher.calls != 0 {
			t.Fatalf("dispatcher MUST NOT be invoked after deny: calls=%d", dispatcher.calls)
		}
		if got := parseErrorCodeWireAuth(t, resp.Body.String()); got != "balance_depleted" {
			t.Fatalf("error code: got %q want balance_depleted; body=%s", got, resp.Body.String())
		}
	})

	// Phase 3: publisher.SetKeyBalance(KeyID, true, "") writes:
	//   HSET gw:key_balance field=keyID value="1"
	//   HDEL gw:key_balance_reason field=keyID
	// The next request should resume.
	t.Run("publisher_sets_one_then_gateway_admits_again", func(t *testing.T) {
		redis.setHash("gw:key_balance", keyID, "1")
		_ = redis.HDel(context.Background(), "gw:key_balance_reason", keyID)

		dispatcher.calls = 0
		resp := send(t)
		if resp.Code != http.StatusOK {
			t.Fatalf("balance=1 should admit again: got %d body=%s", resp.Code, resp.Body.String())
		}
		if dispatcher.calls != 1 {
			t.Fatalf("dispatcher should be invoked after refill: calls=%d", dispatcher.calls)
		}
	})

	// Phase 4: writer set "0" but forgot the reason key — gateway still
	// denies with a fallback code so the failure is unambiguous to
	// downstream consumers (portal / billing alerts).
	t.Run("zero_without_reason_still_denies_with_fallback", func(t *testing.T) {
		_ = redis.HDel(context.Background(), "gw:key_balance_reason", keyID)
		redis.setHash("gw:key_balance", keyID, "0")

		dispatcher.calls = 0
		resp := send(t)
		if resp.Code != http.StatusPaymentRequired {
			t.Fatalf("balance=0 (no reason) should still deny: got %d", resp.Code)
		}
		if dispatcher.calls != 0 {
			t.Fatalf("dispatcher MUST NOT be invoked: calls=%d", dispatcher.calls)
		}
		if got := parseErrorCodeWireAuth(t, resp.Body.String()); got != "balance_depleted" {
			t.Fatalf("missing reason should fall back to balance_depleted, got %q", got)
		}
	})
}

func TestBuildAuthChain_AcceptsAllClientAuthFormats(t *testing.T) {
	meta := &model.KeyMeta{
		SchemaVersion: model.PolicySchemaVersion,
		KeyID:         "k-auth",
		Status:        model.KeyStatusActive,
	}

	tests := []struct {
		name string
		path string
		body string
		set  func(req *http.Request)
	}{
		{
			name: "authorization_bearer",
			path: "/v1/chat/completions",
			body: `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`,
			set: func(req *http.Request) {
				req.Header.Set("Authorization", "Bearer tk-valid-001")
			},
		},
		{
			name: "equivalent_authorization_and_x_api_key",
			path: "/v1/chat/completions",
			body: `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`,
			set: func(req *http.Request) {
				req.Header.Set("Authorization", "Bearer tk-valid-001")
				req.Header.Set("x-api-key", "tk-valid-001")
			},
		},
		{
			name: "anthropic_equivalent_authorization_and_x_api_key",
			path: "/v1/messages",
			body: `{"model":"claude-3-5-sonnet","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`,
			set: func(req *http.Request) {
				req.Header.Set("Authorization", "Bearer tk-valid-001")
				req.Header.Set("x-api-key", "tk-valid-001")
			},
		},
		{
			name: "anthropic_x_api_key",
			path: "/v1/messages",
			body: `{"model":"claude-3-5-sonnet","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`,
			set: func(req *http.Request) {
				req.Header.Set("x-api-key", "tk-valid-001")
			},
		},
		{
			name: "gemini_x_goog_api_key",
			path: "/v1beta/models/gemini-1.5-pro:generateContent",
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			set: func(req *http.Request) {
				req.Header.Set("x-goog-api-key", "tk-valid-001")
			},
		},
		{
			name: "query_param_key",
			path: "/v1beta/models/gemini-1.5-pro:generateContent?key=tk-valid-001",
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			set:  func(_ *http.Request) {},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			redis := newWireAuthRedisMock()
			metaJSON, err := json.Marshal(meta)
			if err != nil {
				t.Fatalf("marshal keymeta: %v", err)
			}
			// All 4 sub-tests share the same token "tk-valid-001".
			redis.setHash(configsync.KeyKeymeta, keyHashWireAuth("tk-valid-001"), string(metaJSON))

			cfg := &infra.Config{Environment: "dev", Limits: infra.LimitsConfig{MaxBodySize: 1 << 20}, Auth: infra.AuthConfig{HMACSecret: wireAuthHMACSecret}}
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

			req := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			tt.set(req)

			resp := httptest.NewRecorder()
			srv.Handler().ServeHTTP(resp, req)

			if resp.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d body=%s", resp.Code, resp.Body.String())
			}
			if dispatcher.calls != 1 {
				t.Fatalf("expected dispatcher to be called once, got %d", dispatcher.calls)
			}
		})
	}
}

// wireAuthHMACSecret is the fixed secret used by every wire_auth_test
// fixture. keyHashWireAuth must use the same value when computing
// expected Redis Hash fields, otherwise KeyValidator's HMAC-keyed digest
// won't match the seeded data.
const wireAuthHMACSecret = "wire-auth-test-hmac-fixture"

func keyHashWireAuth(token string) string {
	return keyhash.Compute(token, wireAuthHMACSecret)
}

// Audit #46 regression: prior coverage of RevokedKeysChecker existed only
// at the checker-unit level (internal/auth/extract_apikey_test.go). The
// audit flagged that the real ingress → auth.Chain → RevokedKeysChecker
// path had no behavioral coverage, so any chain-ordering regression or
// HMAC drift could silently re-admit revoked keys. This test wires the
// FULL chain via buildAuthChain and proves:
//
//   - revoked key hashed with HMAC-SHA256 + the gateway's secret matches
//   - rejection fires at the chain level (not just unit), HTTP 401 + body
//     {error:{type:"authentication_error", code:"key_revoked"}}
//   - all 4 extraction sources (Bearer / lowercase Bearer / x-api-key /
//     x-goog-api-key / ?key=) trigger the same rejection
//   - dispatcher is NEVER reached when the chain rejects — proves the
//     checker runs BEFORE KeyValidator / rate limit counters (chain order
//     in wire_auth.go:69-70)
//
// Bug it would catch: any future refactor that re-introduces a divergent
// extractor in RevokedKeysChecker, or moves the checker after rate-limit
// counters, or breaks the HMAC keyhash contract → revoked keys silently
// re-admitted.
func TestBuildAuthChain_RevokedKey_RejectsAcross4Sources(t *testing.T) {
	const (
		revokedToken = "tk-revoked-001"
		validToken   = "tk-valid-001"
		keyID        = "k-valid-001"
	)
	meta := &model.KeyMeta{
		SchemaVersion: model.PolicySchemaVersion,
		KeyID:         keyID,
		Status:        model.KeyStatusActive,
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("marshal meta: %v", err)
	}

	// Pre-seed KeyValidator's Redis with the VALID token so the chain
	// would have reached dispatcher absent the revoked check. This
	// strengthens the "dispatcher NOT called" assertion — proves the
	// revoked checker fired BEFORE KeyValidator (chain order: revoked
	// runs at position 2, KeyValidator at position 6; if revoked
	// silently no-op'd the valid path would 200).
	redis := newWireAuthRedisMock()
	redis.setHash(configsync.KeyKeymeta, keyHashWireAuth(validToken), string(metaJSON))

	cfg := &infra.Config{Environment: "dev", Limits: infra.LimitsConfig{MaxBodySize: 1 << 20}, Auth: infra.AuthConfig{HMACSecret: wireAuthHMACSecret}}
	gwConfig := &configsync.GatewayConfig{
		Platform: &configsync.PlatformConfig{},
		Security: &configsync.SecurityPolicy{
			// Same HMAC compute path the publisher uses. Mirrors what
			// configsync.LoadSecurity returns from SMEMBERS gw:revoked_keys.
			RevokedKeys: []string{keyhash.Compute(revokedToken, wireAuthHMACSecret)},
		},
	}
	catalog := model.NewModelCatalog()
	dispatcher := &wireAuthDispatcher{}
	chain, _ := buildAuthChain(cfg, gwConfig, catalog, redis, wireAuthNoopEmitter{})
	srv := ingress.NewServer(cfg, dispatcher, chain, ingress.ServerOptions{
		Catalog: catalog,
		Metrics: observe.NewNoopRecorder(),
	})

	tests := []struct {
		name string
		path string
		body string
		set  func(req *http.Request)
	}{
		{
			name: "Authorization_Bearer",
			path: "/v1/chat/completions",
			body: `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`,
			set: func(req *http.Request) {
				req.Header.Set("Authorization", "Bearer "+revokedToken)
			},
		},
		{
			name: "Authorization_bearer_lowercase",
			path: "/v1/chat/completions",
			body: `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`,
			set: func(req *http.Request) {
				// Audit #48: pre-fix bypass vector — lowercase "bearer"
				// extracted by KeyValidator but skipped by RevokedKeys.
				// Now MUST extract identically (extract_apikey.go shared).
				req.Header.Set("Authorization", "bearer "+revokedToken)
			},
		},
		{
			name: "x_api_key",
			path: "/v1/messages",
			body: `{"model":"claude-3-5-sonnet","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`,
			set: func(req *http.Request) {
				req.Header.Set("x-api-key", revokedToken)
			},
		},
		{
			name: "x_goog_api_key",
			path: "/v1beta/models/gemini-1.5-pro:generateContent",
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			set: func(req *http.Request) {
				req.Header.Set("x-goog-api-key", revokedToken)
			},
		},
		{
			name: "query_param_key",
			path: "/v1beta/models/gemini-1.5-pro:generateContent?key=" + revokedToken,
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			set:  func(_ *http.Request) {},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dispatcher.calls = 0
			req := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			tt.set(req)
			resp := httptest.NewRecorder()
			srv.Handler().ServeHTTP(resp, req)

			if resp.Code != http.StatusUnauthorized {
				t.Fatalf("revoked key via %s must yield 401; got %d body=%s", tt.name, resp.Code, resp.Body.String())
			}
			if dispatcher.calls != 0 {
				t.Errorf("dispatcher MUST NOT be invoked on revoked key; got calls=%d (chain order broken or checker no-op?)", dispatcher.calls)
			}
			// Envelope shape varies by inbound protocol (writeAnthropicError /
			// writeGeminiError / model.WriteError). Pull gateway code +
			// canonical type from whichever path applies; both must end up
			// as "key_revoked" + "authentication_error" or the audit #46
			// guarantees are broken.
			gotCode, gotType := parseRevokedEnvelope(t, tt.path, resp.Body.Bytes())
			if gotCode != "key_revoked" {
				t.Errorf("gateway code: got %q want %q (HMAC keyhash drift?)", gotCode, "key_revoked")
			}
			if gotType != "authentication_error" {
				t.Errorf("gateway type: got %q want %q (audit #46 OpenAI canonical fix)", gotType, "authentication_error")
			}
		})
	}

	// Non-revoked sibling path: same chain, valid token, must still
	// reach dispatcher. Pins the "revoked check doesn't fail-closed for
	// everyone" anti-regression — a future bug that always-rejects via
	// some bad extract would catch this.
	t.Run("non_revoked_passes_to_dispatcher", func(t *testing.T) {
		dispatcher.calls = 0
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+validToken)
		resp := httptest.NewRecorder()
		srv.Handler().ServeHTTP(resp, req)

		if resp.Code != http.StatusOK {
			t.Fatalf("non-revoked valid token must reach dispatcher; got %d body=%s", resp.Code, resp.Body.String())
		}
		if dispatcher.calls != 1 {
			t.Errorf("dispatcher should be invoked exactly once; got %d", dispatcher.calls)
		}
	})
}

// parseRevokedEnvelope extracts (gateway_code, gateway_type) from an
// error response, accounting for the three inbound-protocol envelope
// shapes WriteProtocolError produces:
//
//   - OpenAI flat (/v1/chat/completions, /v1/responses, /v1/embeddings):
//     {"error":{"type","code"}}
//   - Anthropic (/v1/messages): {"type":"error","error":{"type","code"}}
//   - Gemini (/v1beta/models/...): {"error":{"code":<int>,"status",
//     "details":[{"metadata":{"gateway_code","gateway_type"}}]}}
//
// Returns ("", "") on parse failure so callers can fail clearly.
func parseRevokedEnvelope(t *testing.T, path string, body []byte) (code, typ string) {
	t.Helper()
	if strings.HasPrefix(path, "/v1beta/") {
		var payload struct {
			Error struct {
				Details []struct {
					Metadata map[string]string `json:"metadata"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Fatalf("decode gemini envelope: %v body=%s", err, body)
		}
		if len(payload.Error.Details) == 0 {
			t.Fatalf("gemini envelope missing details: %s", body)
		}
		return payload.Error.Details[0].Metadata["gateway_code"], payload.Error.Details[0].Metadata["gateway_type"]
	}
	// OpenAI flat + Anthropic share the same error.{type,code} leaf
	// position (Anthropic just wraps it in an outer envelope).
	var payload struct {
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode error response: %v body=%s", err, body)
	}
	return payload.Error.Code, payload.Error.Type
}

func parseErrorCodeWireAuth(t *testing.T, body string) string {
	t.Helper()
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode error response: %v body=%s", err, body)
	}
	return payload.Error.Code
}

func toInt64WireAuth(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int64:
		return x
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	default:
		return 0
	}
}

func toStringWireAuth(v any) string {
	switch x := v.(type) {
	case string:
		return x
	default:
		return fmt.Sprint(v)
	}
}

func (m *wireAuthRedisMock) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *wireAuthRedisMock) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
