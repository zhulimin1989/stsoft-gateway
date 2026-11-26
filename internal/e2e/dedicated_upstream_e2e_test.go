package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

type e2eRejectingGate struct{}

func (e2eRejectingGate) Name() string { return "rejecting_gate" }

func (e2eRejectingGate) Check(context.Context, model.AttemptPlan, *model.RequestContext) error {
	return errors.New("provider gate should be skipped for dedicated upstream")
}

type e2eDedicatedDecryptor struct {
	mu        sync.Mutex
	calls     int
	plaintext string
	err       error
}

type e2eCountingDecryptor struct {
	mu    sync.Mutex
	calls int
	inner model.DedicatedCredentialDecryptor
}

func (d *e2eCountingDecryptor) Decrypt(ctx context.Context, ciphertext string) (string, error) {
	d.mu.Lock()
	d.calls++
	d.mu.Unlock()
	return d.inner.Decrypt(ctx, ciphertext)
}

func (d *e2eCountingDecryptor) Calls() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

func (d *e2eDedicatedDecryptor) Decrypt(context.Context, string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	if d.err != nil {
		return "", d.err
	}
	if d.plaintext == "" {
		return "dedicated-secret", nil
	}
	return d.plaintext, nil
}

func (d *e2eDedicatedDecryptor) Calls() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

func TestE2E_DedicatedUpstreamForwardsUserKeySkipsKeyPoolAndProviderGate(t *testing.T) {
	var mu sync.Mutex
	var authHeaders []string
	var paths []string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		paths = append(paths, r.URL.Path)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-dedicated", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "dedicated ok"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 3, "completion_tokens": 4, "total_tokens": 7}))
	}))
	defer up.Close()

	localEnvelope := dedicatedLocalEnvelopeForTest(t, "dedicated-secret")
	localDecryptor, err := infra.NewLocalKMSDecryptor(dedicatedLocalSecretForTest)
	if err != nil {
		t.Fatalf("local decryptor: %v", err)
	}
	decryptor := &e2eCountingDecryptor{
		inner: model.NewDedicatedEnvelopeDecryptor(model.DedicatedEnvelopeDecryptorOptions{
			Local:      localDecryptor,
			AllowLocal: true,
		}),
	}
	dispatcher := newDedicatedE2EDispatcher(t, up.URL, decryptor, true)

	rc1 := dedicatedE2ERC("api-key-1", localEnvelope)
	resp1 := dispatchDedicatedE2E(t, dispatcher, rc1)
	if resp1.Code != http.StatusOK {
		t.Fatalf("first dedicated request status = %d, body=%s", resp1.Code, resp1.Body.String())
	}
	if rc1.ProviderID != "dedicated-openai" || rc1.CredentialSource != model.CredentialSourceDedicatedUpstream {
		t.Fatalf("dedicated request used wrong provider/source: provider=%q source=%q", rc1.ProviderID, rc1.CredentialSource)
	}
	if rc1.DecryptCacheHit {
		t.Fatal("first dedicated request should be a KMS cache miss")
	}
	if !hasDecisionStep(rc1, "flow_control", "provider_gate_chain", "skip") {
		t.Fatalf("dedicated request must record provider gate skip, steps=%+v", rc1.EventDecisionSteps)
	}

	rc2 := dedicatedE2ERC("api-key-1", localEnvelope)
	resp2 := dispatchDedicatedE2E(t, dispatcher, rc2)
	if resp2.Code != http.StatusOK {
		t.Fatalf("second dedicated request status = %d, body=%s", resp2.Code, resp2.Body.String())
	}
	if !rc2.DecryptCacheHit {
		t.Fatal("second dedicated request should be a KMS cache hit")
	}
	if decryptor.Calls() != 1 {
		t.Fatalf("decrypt calls = %d, want one miss then cache hit", decryptor.Calls())
	}

	mu.Lock()
	gotAuth := append([]string(nil), authHeaders...)
	gotPaths := append([]string(nil), paths...)
	mu.Unlock()
	if len(gotAuth) != 2 {
		t.Fatalf("upstream calls = %d, want 2", len(gotAuth))
	}
	for i, auth := range gotAuth {
		if auth != "Bearer dedicated-secret" {
			t.Fatalf("upstream call %d Authorization = %q, want dedicated user key", i, auth)
		}
	}
	for i, path := range gotPaths {
		if path != "/v1/chat/completions" {
			t.Fatalf("upstream call %d path = %q", i, path)
		}
	}

	event := observe.BuildRequestEvent(rc2)
	if event.Request.CredentialSource != model.CredentialSourceDedicatedUpstream ||
		event.Request.DedicatedProviderID != "dedicated-openai" ||
		event.Request.DecryptCacheHit == nil || !*event.Request.DecryptCacheHit ||
		event.Request.FallbackToPool == nil || *event.Request.FallbackToPool {
		t.Fatalf("dedicated observability missing: %+v", event.Request)
	}
	eventBytes, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal request event: %v", err)
	}
	if bytes.Contains(eventBytes, []byte("dedicated-secret")) || bytes.Contains(eventBytes, []byte(localEnvelope)) {
		t.Fatalf("request event leaked plaintext or ciphertext: %s", eventBytes)
	}
	t.Logf("dedicated evidence: upstream_auth=%v gate_skip=%v decrypt_calls=%d cache_hit_first=%v cache_hit_second=%v credential_source=%s dedicated_provider_id=%s upstream_key_id=%s fallback_to_pool=%v event_secret_scan=clean",
		maskBearerHeaders(gotAuth),
		hasDecisionStep(rc2, "flow_control", "provider_gate_chain", "skip"),
		decryptor.Calls(),
		rc1.DecryptCacheHit,
		rc2.DecryptCacheHit,
		event.Request.CredentialSource,
		event.Request.DedicatedProviderID,
		event.Request.UpstreamKeyID,
		*event.Request.FallbackToPool,
	)
}

const dedicatedLocalSecretForTest = "dedicated-local-secret-for-e2e"

func dedicatedLocalEnvelopeForTest(t *testing.T, plaintext string) string {
	t.Helper()
	payload, err := infra.LocalKMSEncrypt(dedicatedLocalSecretForTest, plaintext)
	if err != nil {
		t.Fatalf("local encrypt: %v", err)
	}
	return "kms:" + payload
}

func TestE2E_OrdinaryUserStillUsesSharedKeyPool(t *testing.T) {
	var gotAuth string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-pool", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "pool ok"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5}))
	}))
	defer up.Close()

	dispatcher := newDedicatedE2EDispatcher(t, up.URL, &e2eDedicatedDecryptor{plaintext: "dedicated-secret"}, false)
	rc := ordinaryE2ERC("api-key-ordinary")
	resp := dispatchDedicatedE2E(t, dispatcher, rc)
	if resp.Code != http.StatusOK {
		t.Fatalf("ordinary request status = %d, body=%s", resp.Code, resp.Body.String())
	}
	if gotAuth != "Bearer pool-secret" {
		t.Fatalf("ordinary request Authorization = %q, want shared pool key", gotAuth)
	}
	if rc.CredentialSource == model.CredentialSourceDedicatedUpstream || rc.DecryptCacheHit {
		t.Fatalf("ordinary request must not use dedicated credential fields: source=%q cache_hit=%v", rc.CredentialSource, rc.DecryptCacheHit)
	}
	t.Logf("ordinary evidence: upstream_auth=%s credential_source=%q decrypt_cache_hit=%v", maskBearer(gotAuth), rc.CredentialSource, rc.DecryptCacheHit)
}

func TestE2E_DedicatedUpstream401And429DoNotFallbackToSharedPool(t *testing.T) {
	for _, tc := range []struct {
		name       string
		statusCode int
	}{
		{name: "upstream_401", statusCode: http.StatusUnauthorized},
		{name: "upstream_429", statusCode: http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotAuth string
			var calls int

			up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				gotAuth = r.Header.Get("Authorization")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.statusCode)
				_, _ = w.Write([]byte(`{"error":{"message":"dedicated upstream rejected key"}}`))
			}))
			defer up.Close()

			dispatcher := newDedicatedE2EDispatcher(t, up.URL, &e2eDedicatedDecryptor{plaintext: "dedicated-secret"}, false)
			rc := dedicatedE2ERC("api-key-1", "kms:cipher")
			resp := dispatchDedicatedE2E(t, dispatcher, rc)
			if resp.Code != tc.statusCode {
				t.Fatalf("status = %d, want upstream status %d, body=%s", resp.Code, tc.statusCode, resp.Body.String())
			}
			if calls != 1 {
				t.Fatalf("upstream calls = %d, want exactly one dedicated attempt", calls)
			}
			if gotAuth != "Bearer dedicated-secret" {
				t.Fatalf("Authorization = %q, want dedicated user key", gotAuth)
			}
			if rc.FallbackToPool {
				t.Fatal("dedicated upstream failure must not fallback to shared pool")
			}
			if rc.UpstreamStatus != tc.statusCode {
				t.Fatalf("UpstreamStatus = %d, want %d", rc.UpstreamStatus, tc.statusCode)
			}
			t.Logf("fail_closed evidence: case=%s response_status=%d upstream_calls=%d upstream_auth=%s fallback_to_pool=%v upstream_status=%d",
				tc.name, resp.Code, calls, maskBearer(gotAuth), rc.FallbackToPool, rc.UpstreamStatus)
		})
	}
}

func newDedicatedE2EDispatcher(t *testing.T, upstreamURL string, decryptor model.DedicatedCredentialDecryptor, rejectGate bool) *dispatch.Dispatcher {
	t.Helper()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		defaultRouteCapsIfEmpty(model.ModelRoute{
			ProviderID:   "shared-openai",
			UpstreamName: "gpt-4o",
			BaseURL:      upstreamURL,
			Priority:     1,
		}),
		defaultRouteCapsIfEmpty(model.ModelRoute{
			ProviderID:   "dedicated-openai",
			UpstreamName: "gpt-4o",
			BaseURL:      upstreamURL,
			Priority:     9,
		}),
	})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("shared-openai", []model.PoolKey{
		{ID: "pool-key", ProviderID: "shared-openai", Plaintext: "pool-secret", Status: model.PoolKeyStatusEnabled, Priority: 1},
	})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{
		"shared-openai": {
			ID:               "shared-openai",
			BaseURL:          upstreamURL,
			Status:           "active",
			ProtocolBindings: e2eProtocolBindingsForProvider("shared-openai"),
		},
		"dedicated-openai": {
			ID:                "dedicated-openai",
			BaseURL:           upstreamURL,
			Status:            "active",
			Visibility:        configsync.ProviderVisibilityDedicatedOnly,
			VisibilityPresent: true,
			CredentialSource:  model.CredentialSourceDedicatedUpstream,
			AllowedRouteKinds: []string{configsync.ProviderRouteKindDedicated},
			ProtocolBindings:  e2eProtocolBindingsForProvider("dedicated-openai"),
		},
	})

	gates := providerctl.NewGateChain()
	if rejectGate {
		gates.Register(e2eRejectingGate{})
	}
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)
	dispatcher.SetDedicatedCredentialCache(model.NewDedicatedCredentialCache(decryptor, model.DedicatedCredentialCacheOptions{
		TTL:         model.TestDedicatedCacheTTL,
		NegativeTTL: model.TestDedicatedNegativeCacheTTL,
		MaxEntries:  8,
	}))
	return dispatcher
}

func dispatchDedicatedE2E(t *testing.T, dispatcher *dispatch.Dispatcher, rc *model.RequestContext) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(rc.RawBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	dispatcher.Dispatch(rec, req, rc)
	return rec
}

func dedicatedE2ERC(apiKeyID, ciphertext string) *model.RequestContext {
	rc := baseE2ERC(apiKeyID)
	rc.Meta = &model.KeyMeta{
		KeyID:         apiKeyID,
		Status:        model.KeyStatusActive,
		AllowedModels: []string{"gpt-4o"},
		DedicatedUpstream: &model.DedicatedUpstreamCredential{
			UpstreamKeyID:          "uk-1",
			Ciphertext:             ciphertext,
			CiphertextVersion:      1,
			CiphertextSHA256:       "sha256:" + ciphertext,
			KMSKeyID:               "kms-key-coding",
			Status:                 model.DedicatedUpstreamStatusActive,
			ExpiresAt:              1893456000,
			UpdatedAt:              "2026-06-15T00:00:00Z",
			FallbackAllowed:        false,
			FallbackAllowedPresent: true,
			Endpoints: []model.DedicatedUpstreamEndpoint{
				{ClientProtocol: "openai", ProviderID: "dedicated-openai", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
			},
		},
	}
	return rc
}

func ordinaryE2ERC(apiKeyID string) *model.RequestContext {
	rc := baseE2ERC(apiKeyID)
	rc.Meta = &model.KeyMeta{
		KeyID:         apiKeyID,
		Status:        model.KeyStatusActive,
		AllowedModels: []string{"gpt-4o"},
	}
	return rc
}

func baseE2ERC(apiKeyID string) *model.RequestContext {
	body := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)
	rc := model.NewRequestContext(60000)
	rc.KeyID = apiKeyID
	rc.Model = "gpt-4o"
	rc.Hints = model.RoutingHints{Model: "gpt-4o"}
	rc.RequestMethod = http.MethodPost
	rc.APIPath = "/v1/chat/completions"
	rc.InboundProtocol = bindingspec.InboundOpenAI
	rc.ResponseContract = model.ResponseContractChatCompletions
	rc.Capability = bindingspec.CapabilityChat
	rc.RequestContract = bindingspec.ContractChatCompletions
	rc.Std = &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}
	rc.RawBody = body
	rc.BodySize = len(body)
	rc.MessageCount = 1
	return rc
}

func hasDecisionStep(rc *model.RequestContext, stage, component, result string) bool {
	for _, step := range rc.EventDecisionSteps {
		if step.Stage == stage && step.Component == component && step.Result == result {
			return true
		}
	}
	return false
}

func maskBearerHeaders(headers []string) []string {
	out := make([]string, 0, len(headers))
	for _, header := range headers {
		out = append(out, maskBearer(header))
	}
	return out
}

func maskBearer(header string) string {
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return header
	}
	return prefix + model.MaskAPIKey(strings.TrimPrefix(header, prefix))
}
