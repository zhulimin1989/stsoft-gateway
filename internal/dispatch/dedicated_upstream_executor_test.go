package dispatch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/upstream"
)

type dedicatedCaptureTransport struct {
	mu    sync.Mutex
	plans []model.AttemptPlan
	res   *model.UpstreamResult
}

func (t *dedicatedCaptureTransport) Do(_ context.Context, plan model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.plans = append(t.plans, plan)
	if t.res != nil {
		return t.res
	}
	return &model.UpstreamResult{Success: true, StatusCode: 200, Body: []byte(`{"choices":[]}`)}
}

func (t *dedicatedCaptureTransport) Stream(_ context.Context, plan model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return t.Do(context.Background(), plan, nil)
}

type fakeDedicatedDecryptor struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (f *fakeDedicatedDecryptor) Decrypt(_ context.Context, ciphertext string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return "", f.err
	}
	return "plain-" + ciphertext, nil
}

func (f *fakeDedicatedDecryptor) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func dedicatedPlan(ciphertext string) model.AttemptPlan {
	return model.AttemptPlan{
		ProviderID:             "zhipu",
		KeyID:                  "uk-1",
		BaseURL:                "http://upstream",
		LogicalModel:           "glm-4.5",
		UpstreamModel:          "glm-4.5",
		AuthType:               "bearer",
		CredentialSource:       model.CredentialSourceDedicatedUpstream,
		DedicatedProviderID:    "zhipu",
		DedicatedUpstreamKeyID: "uk-1",
		SkipQuota:              true,
		SkipProviderRateLimit:  true,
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
				{ClientProtocol: "openai", ProviderID: "zhipu", ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough},
			},
		},
	}
}

func newDedicatedExecutor(transport upstream.Transport, decryptor model.DedicatedCredentialDecryptor) *Executor {
	e := NewExecutor(providerctl.NewGateChain(), transport, nil, nil, nil, nil)
	e.SetDedicatedCredentialCache(model.NewDedicatedCredentialCache(decryptor, model.DedicatedCredentialCacheOptions{
		TTL:         model.TestDedicatedCacheTTL,
		NegativeTTL: model.TestDedicatedNegativeCacheTTL,
		MaxEntries:  8,
	}))
	return e
}

func TestExecutor_DedicatedUpstreamDecryptsLazilyAndCaches(t *testing.T) {
	decryptor := &fakeDedicatedDecryptor{}
	transport := &dedicatedCaptureTransport{}
	e := newDedicatedExecutor(transport, decryptor)

	rc1 := model.NewRequestContext(60000)
	rc1.KeyID = "api-key-1"
	result := e.TryPlans(context.Background(), []model.AttemptPlan{dedicatedPlan("kms:cipher")}, rc1, httptest.NewRecorder())
	if result == nil || !result.Success {
		t.Fatalf("first request failed: %+v", result)
	}

	rc2 := model.NewRequestContext(60000)
	rc2.KeyID = "api-key-1"
	result = e.TryPlans(context.Background(), []model.AttemptPlan{dedicatedPlan("kms:cipher")}, rc2, httptest.NewRecorder())
	if result == nil || !result.Success {
		t.Fatalf("second request failed: %+v", result)
	}

	if decryptor.Calls() != 1 {
		t.Fatalf("decrypt calls = %d, want cache miss then hit", decryptor.Calls())
	}
	if len(transport.plans) != 2 {
		t.Fatalf("transport calls = %d", len(transport.plans))
	}
	for i, plan := range transport.plans {
		if plan.APIKey != "plain-kms:cipher" {
			t.Fatalf("transport plan %d APIKey = %q", i, plan.APIKey)
		}
	}
	if rc1.DecryptCacheHit {
		t.Fatal("first request should be decrypt cache miss")
	}
	if !rc2.DecryptCacheHit {
		t.Fatal("second request should be decrypt cache hit")
	}
}

func TestExecutor_DedicatedUpstreamDecryptFailureFailsClosedNoUpstreamCall(t *testing.T) {
	decryptor := &fakeDedicatedDecryptor{err: errors.New("kms unavailable")}
	transport := &dedicatedCaptureTransport{}
	e := newDedicatedExecutor(transport, decryptor)

	rc := model.NewRequestContext(60000)
	rc.KeyID = "api-key-1"
	result := e.TryPlans(context.Background(), []model.AttemptPlan{dedicatedPlan("kms:bad")}, rc, httptest.NewRecorder())
	if result == nil {
		t.Fatal("expected credential failure result")
	}
	if result.Success {
		t.Fatal("decrypt failure must not succeed")
	}
	if result.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("StatusCode = %d, want 503", result.StatusCode)
	}
	if !result.NoRetry {
		t.Fatal("credential failure must set NoRetry to prevent fallback")
	}
	if len(transport.plans) != 0 {
		t.Fatalf("upstream must not be called on decrypt failure, got %d calls", len(transport.plans))
	}
	if rc.CredentialSource != model.CredentialSourceDedicatedUpstream || rc.FallbackToPool {
		t.Fatalf("credential observability wrong: source=%q fallback_to_pool=%v", rc.CredentialSource, rc.FallbackToPool)
	}
	if rc.DecryptError == "" {
		t.Fatal("decrypt_error must be recorded without ciphertext/plaintext")
	}
}

func TestExecutor_DedicatedUpstreamRejectsProviderAccountRefEqualToDecryptedPlaintext(t *testing.T) {
	for _, warmCache := range []bool{false, true} {
		name := "decrypt_miss"
		if warmCache {
			name = "decrypt_cache_hit"
		}
		t.Run(name, func(t *testing.T) {
			decryptor := &fakeDedicatedDecryptor{}
			transport := &dedicatedCaptureTransport{}
			e := newDedicatedExecutor(transport, decryptor)

			if warmCache {
				warmRC := model.NewRequestContext(60000)
				warmRC.KeyID = "api-key-1"
				warmResult := e.TryPlans(context.Background(), []model.AttemptPlan{dedicatedPlan("kms:cipher")}, warmRC, httptest.NewRecorder())
				if warmResult == nil || !warmResult.Success {
					t.Fatalf("cache warm request failed: %+v", warmResult)
				}
			}

			plan := dedicatedPlan("kms:cipher")
			providerAccountRef := "plain-kms:cipher"
			plan.ProviderAccountRef = providerAccountRef
			plan.DedicatedUpstream.ProviderAccountRef = providerAccountRef

			rc := model.NewRequestContext(60000)
			rc.KeyID = "api-key-1"
			result := e.TryPlans(context.Background(), []model.AttemptPlan{plan}, rc, httptest.NewRecorder())
			if result == nil || result.Success {
				t.Fatalf("provider account ref credential conflict must fail closed: %+v", result)
			}
			if result.StatusCode != http.StatusInternalServerError {
				t.Fatalf("StatusCode = %d, want 500 config error", result.StatusCode)
			}
			if !result.NoRetry {
				t.Fatal("credential identity conflict must set NoRetry")
			}
			wantTransportCalls := 0
			if warmCache {
				wantTransportCalls = 1
			}
			if len(transport.plans) != wantTransportCalls {
				t.Fatalf("conflicting request reached upstream: got %d transport calls, want %d", len(transport.plans), wantTransportCalls)
			}
			if rc.DecryptCacheHit != warmCache {
				t.Fatalf("DecryptCacheHit = %v, want %v", rc.DecryptCacheHit, warmCache)
			}
			if rc.DecryptError != "config_error" {
				t.Fatalf("DecryptError = %q, want redacted config_error", rc.DecryptError)
			}
			if result.Error != nil && strings.Contains(result.Error.Error(), providerAccountRef) {
				t.Fatal("failure result leaked provider account ref / plaintext credential")
			}
		})
	}
}

func TestExecutor_DedicatedUpstream401DoesNotRecordSharedAuthHealth(t *testing.T) {
	decryptor := &fakeDedicatedDecryptor{}
	transport := &dedicatedCaptureTransport{res: &model.UpstreamResult{StatusCode: http.StatusUnauthorized, Body: []byte(`{"error":"bad key"}`)}}
	e := newDedicatedExecutor(transport, decryptor)
	authHealth := &recordingAuthHealth{}
	e.SetAuthHealth(authHealth)

	rc := model.NewRequestContext(60000)
	rc.KeyID = "api-key-1"
	result := e.TryPlans(context.Background(), []model.AttemptPlan{dedicatedPlan("kms:cipher")}, rc, httptest.NewRecorder())
	if result == nil || result.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected upstream 401 passthrough, got %+v", result)
	}
	if authHealth.failures != 0 {
		t.Fatalf("dedicated 401 must not mark shared PoolKey auth health, failures=%d", authHealth.failures)
	}
	if result.ShouldFallback() {
		t.Fatal("dedicated upstream 401 must not fallback to pool")
	}
	if rc.UpstreamStatus != http.StatusUnauthorized {
		t.Fatalf("rc.UpstreamStatus = %d", rc.UpstreamStatus)
	}
}

type recordingAuthHealth struct {
	failures int
	success  int
}

func (r *recordingAuthHealth) RecordFailure(context.Context, string, string, string) {
	r.failures++
}

func (r *recordingAuthHealth) RecordSuccess(context.Context, string) {
	r.success++
}
