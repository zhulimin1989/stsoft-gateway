package auth

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// idempotencyEvalSpy is a mock RedisClient that records every Eval call.
// Pulled into its own type (rather than reusing mockIdempotencyRedis from
// idempotency_checker_test.go) so the fail-open tests can pin the *exact*
// args passed to Lua — in particular ARGV[2] (the TTL the checker resolved
// against runtime SetTTL state).
type idempotencyEvalSpy struct {
	mockIdempotencyRedis
	calls []idempotencyEvalCall
}

type idempotencyEvalCall struct {
	keys []string
	args []any
}

func (s *idempotencyEvalSpy) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	s.calls = append(s.calls, idempotencyEvalCall{keys: append([]string(nil), keys...), args: append([]any(nil), args...)})
	return s.mockIdempotencyRedis.Eval(ctx, script, keys, args...)
}

func newIdempotencyEvalSpy() *idempotencyEvalSpy {
	return &idempotencyEvalSpy{mockIdempotencyRedis: mockIdempotencyRedis{data: make(map[string]string)}}
}

// TestIdempotency_RedisEvalError_FailsOpen pins the docs §4.3 fail-open
// contract: when redis.Eval returns an error, Check MUST return nil
// (allowing the request through) AND populate IdempotencyKey + bodyHash
// on rc so the response layer can still write the marker on success.
func TestIdempotency_RedisEvalError_FailsOpen(t *testing.T) {
	redis := newMockIdempotencyRedis()
	redis.err = errors.New("connection refused")
	checker := NewIdempotencyChecker(redis)

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-failopen")

	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)

	if err := checker.Check(req, rc); err != nil {
		t.Fatalf("fail-open contract: expected nil error on Redis Eval failure, got %v", err)
	}

	wantScope := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-failopen"
	wantHash := shortBodyHash([]byte(body))

	if rc.IdempotencyKey != wantScope {
		t.Errorf("fail-open path must still set rc.IdempotencyKey (so response layer can write marker); got %q", rc.IdempotencyKey)
	}
	if rc.IdempotencyBodyHash != wantHash {
		t.Errorf("fail-open path must still set rc.IdempotencyBodyHash; got %q want %q", rc.IdempotencyBodyHash, wantHash)
	}
}

// TestIdempotency_RedisEvalTimeout_FailsOpen exercises the timeout error
// class through ClassifyRedisError — we don't observe the metric directly
// (promauto registry is global) but we DO pin that a deadline-style error
// still produces fail-open without a panic.
func TestIdempotency_RedisEvalTimeout_FailsOpen(t *testing.T) {
	redis := newMockIdempotencyRedis()
	redis.err = errors.New("context deadline exceeded")
	checker := NewIdempotencyChecker(redis)

	body := `{"model":"gpt-4o"}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-timeout")

	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)

	if err := checker.Check(req, rc); err != nil {
		t.Fatalf("timeout error must fail open, got %v", err)
	}
}

// TestIdempotency_NilRedis_Bypasses pins that when the checker is wired
// with a nil RedisClient (e.g. local dev / degraded boot), Check is a
// no-op — returns nil and does NOT populate IdempotencyKey. This is the
// "no idempotency layer at all" path, distinct from fail-open.
func TestIdempotency_NilRedis_Bypasses(t *testing.T) {
	checker := NewIdempotencyChecker(nil)

	body := `{"model":"gpt-4o"}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-nilredis")

	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)

	if err := checker.Check(req, rc); err != nil {
		t.Fatalf("nil-redis bypass: expected nil, got %v", err)
	}
	if rc.IdempotencyKey != "" {
		t.Errorf("nil-redis bypass must NOT set IdempotencyKey (no marker can be written); got %q", rc.IdempotencyKey)
	}
	if rc.IdempotencyBodyHash != "" {
		t.Errorf("nil-redis bypass must NOT set IdempotencyBodyHash; got %q", rc.IdempotencyBodyHash)
	}
}

// TestIdempotency_NoHeader_ShortCircuits pins that missing Idempotency-Key
// header returns nil without touching Redis at all. Combined with the
// nil-redis test this proves Check has two early-return guards.
func TestIdempotency_NoHeader_ShortCircuits(t *testing.T) {
	redis := newIdempotencyEvalSpy()
	checker := NewIdempotencyChecker(redis)

	body := `{"model":"gpt-4o"}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	// deliberately no Idempotency-Key header

	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)

	if err := checker.Check(req, rc); err != nil {
		t.Fatalf("missing header: expected nil, got %v", err)
	}
	if len(redis.calls) != 0 {
		t.Errorf("missing Idempotency-Key must NOT call Redis Eval; got %d call(s)", len(redis.calls))
	}
}

// TestIdempotency_SetTTL_RuntimeMutation pins that SetTTL atomically swaps
// the retention window — the next Eval call must use the new TTL as
// ARGV[2]. This protects the platform_update Pub/Sub re-tune path.
func TestIdempotency_SetTTL_RuntimeMutation(t *testing.T) {
	spy := newIdempotencyEvalSpy()
	checker := NewIdempotencyCheckerWithTTL(spy, 3600)

	body := `{"x":1}`
	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)

	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-ttl-a")
	if err := checker.Check(req, rc); err != nil {
		t.Fatalf("first check: %v", err)
	}

	if len(spy.calls) != 1 {
		t.Fatalf("expected 1 Eval call, got %d", len(spy.calls))
	}
	if got := spy.calls[0].args[1]; got != 3600 {
		t.Errorf("initial TTL: expected ARGV[2]=3600, got %v (%T)", got, got)
	}

	// Now mutate at runtime and fire a fresh request.
	checker.SetTTL(7200)

	rc2 := model.NewRequestContext(60000)
	rc2.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc2.KeyID = "key-1"
	rc2.RawBody = []byte(body)
	req2 := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req2.Header.Set("Idempotency-Key", "idem-ttl-b")
	if err := checker.Check(req2, rc2); err != nil {
		t.Fatalf("second check: %v", err)
	}

	if len(spy.calls) != 2 {
		t.Fatalf("expected 2 Eval calls after second request, got %d", len(spy.calls))
	}
	if got := spy.calls[1].args[1]; got != 7200 {
		t.Errorf("after SetTTL(7200): expected ARGV[2]=7200, got %v (%T)", got, got)
	}
}

// TestIdempotency_SetTTL_NonPositiveFallsBackToDefault pins the defensive
// branch: SetTTL(0) and SetTTL(-1) must NOT silently disable retention.
// They fall back to DefaultIdempotencyTTLSec (24h).
func TestIdempotency_SetTTL_NonPositiveFallsBackToDefault(t *testing.T) {
	spy := newIdempotencyEvalSpy()
	checker := NewIdempotencyCheckerWithTTL(spy, 0) // forces default at construction

	body := `{"x":1}`
	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-ttl-default")
	if err := checker.Check(req, rc); err != nil {
		t.Fatalf("check: %v", err)
	}

	if got := spy.calls[0].args[1]; got != DefaultIdempotencyTTLSec {
		t.Errorf("ttlSec=0 at construction must fall back to default %d, got %v", DefaultIdempotencyTTLSec, got)
	}

	// Also exercise the negative-value runtime path.
	checker.SetTTL(-99)
	rc2 := model.NewRequestContext(60000)
	rc2.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc2.KeyID = "key-1"
	rc2.RawBody = []byte(body)
	req2 := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req2.Header.Set("Idempotency-Key", "idem-ttl-neg")
	if err := checker.Check(req2, rc2); err != nil {
		t.Fatalf("check2: %v", err)
	}
	if got := spy.calls[1].args[1]; got != DefaultIdempotencyTTLSec {
		t.Errorf("SetTTL(-99) must fall back to default %d, got %v", DefaultIdempotencyTTLSec, got)
	}
}

// TestIdempotency_SetScopeAttr_SwitchesIsolationDim pins that SetScopeAttr
// picks a different ScopeAttrs key for the scope prefix without restart.
// Defaults to "tenant_id"; after SetScopeAttr("org_id") the scope key
// must derive its first segment from rc.ScopeAttrs["org_id"].
func TestIdempotency_SetScopeAttr_SwitchesIsolationDim(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)

	body := `{"x":1}`
	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1", "org_id": "org-9"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)

	// Default attr ("tenant_id") — scope key starts with tenant-1.
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-attr-a")
	if err := checker.Check(req, rc); err != nil {
		t.Fatalf("check default attr: %v", err)
	}
	wantDefault := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-attr-a"
	if rc.IdempotencyKey != wantDefault {
		t.Errorf("default scope attr should be tenant_id; got scopeKey %q", rc.IdempotencyKey)
	}

	// Runtime swap to org_id — fresh request now scopes by org-9.
	checker.SetScopeAttr("org_id")
	rc2 := model.NewRequestContext(60000)
	rc2.ScopeAttrs = map[string]string{"tenant_id": "tenant-1", "org_id": "org-9"}
	rc2.KeyID = "key-1"
	rc2.RawBody = []byte(body)
	req2 := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req2.Header.Set("Idempotency-Key", "idem-attr-b")
	if err := checker.Check(req2, rc2); err != nil {
		t.Fatalf("check after SetScopeAttr: %v", err)
	}
	wantOrg := "gw2:idempotent:org-9:key-1:POST:/v1/chat/completions:idem-attr-b"
	if rc2.IdempotencyKey != wantOrg {
		t.Errorf("after SetScopeAttr(\"org_id\"), scope key should start with org-9; got %q", rc2.IdempotencyKey)
	}
}

// TestIdempotency_SetScopeAttr_EmptyFallsBackToTenant pins the defensive
// branch: SetScopeAttr("") must NOT make scope prefix empty (which would
// collapse every tenant into one bucket); it falls back to "tenant_id".
func TestIdempotency_SetScopeAttr_EmptyFallsBackToTenant(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)
	checker.SetScopeAttr("") // explicit empty after construction

	body := `{"x":1}`
	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1", "org_id": "org-9"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)

	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-empty-attr")
	if err := checker.Check(req, rc); err != nil {
		t.Fatalf("check: %v", err)
	}
	want := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-empty-attr"
	if rc.IdempotencyKey != want {
		t.Errorf("SetScopeAttr(\"\") must fall back to tenant_id; got scopeKey %q", rc.IdempotencyKey)
	}
}

// TestIdempotency_EmptyCachedValue_AllowsRetry pins the production
// branch where Lua returns an empty string for the existing key — this
// represents a prior request whose marker was cleared (failure path).
// The checker must treat it as a new request: nil error + populate
// IdempotencyKey / BodyHash so the response layer can re-write the marker.
func TestIdempotency_EmptyCachedValue_AllowsRetry(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)

	body := `{"x":1}`
	scopeKey := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-empty"
	redis.data[scopeKey] = "" // prior failure cleared the marker but left the key

	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-empty")

	if err := checker.Check(req, rc); err != nil {
		t.Fatalf("empty cached value must allow retry, got %v", err)
	}
	if rc.IdempotencyKey != scopeKey {
		t.Errorf("retry path must set rc.IdempotencyKey; got %q", rc.IdempotencyKey)
	}
	wantHash := shortBodyHash([]byte(body))
	if rc.IdempotencyBodyHash != wantHash {
		t.Errorf("retry path must set rc.IdempotencyBodyHash; got %q want %q", rc.IdempotencyBodyHash, wantHash)
	}
}

// TestIdempotency_LegacyRawReplayPath pins backward-compat: when the
// cached value is a raw JSON string (no "processing:" / "done:" prefix),
// the checker treats it as a legacy cached response and returns it
// via IdempotencyReplayError WITHOUT performing a hash check. This
// covers entries written by an older gateway version still in TTL.
func TestIdempotency_LegacyRawReplayPath(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	scopeKey := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-legacy"
	legacyCached := `{"choices":[{"message":{"role":"assistant","content":"legacy-cached"}}]}`
	redis.data[scopeKey] = legacyCached

	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-legacy")

	err := checker.Check(req, rc)
	replayErr, ok := err.(*IdempotencyReplayError)
	if !ok {
		t.Fatalf("legacy raw replay must return *IdempotencyReplayError, got %T: %v", err, err)
	}
	if replayErr.CachedResponse != legacyCached {
		t.Errorf("legacy raw replay must pass cached value through unchanged; got %q", replayErr.CachedResponse)
	}
	if rc.IdempotencyKey != scopeKey {
		t.Errorf("legacy raw replay must set rc.IdempotencyKey; got %q", rc.IdempotencyKey)
	}
	// Crucially: legacy path does NOT validate body hash — even a body
	// mismatch must pass through (this is the documented compat trade-off).
	rc2 := model.NewRequestContext(60000)
	rc2.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc2.KeyID = "key-1"
	rc2.RawBody = []byte(`{"completely":"different"}`)
	req2 := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"completely":"different"}`))
	req2.Header.Set("Idempotency-Key", "idem-legacy")

	err2 := checker.Check(req2, rc2)
	if _, ok := err2.(*IdempotencyReplayError); !ok {
		t.Errorf("legacy raw replay path is documented as no-hash-check passthrough; expected replay, got %T: %v", err2, err2)
	}
}

// TestIdempotency_ProcessingMatchingHash_Returns409Conflict pins the
// in-flight branch: a concurrent identical request lands while the
// original is still being processed. Must return APIError with code
// "idempotency_conflict" + 409 + "Request is being processed" message.
func TestIdempotency_ProcessingMatchingHash_Returns409Conflict(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)

	body := `{"x":1}`
	bodyHash := shortBodyHash([]byte(body))
	scopeKey := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-inflight"
	redis.data[scopeKey] = "processing:" + bodyHash

	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-inflight")

	err := checker.Check(req, rc)
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError on in-flight collision, got %T: %v", err, err)
	}
	if apiErr.HTTPStatus != 409 {
		t.Errorf("expected 409 Conflict, got %d", apiErr.HTTPStatus)
	}
	if apiErr.Code != "idempotency_conflict" {
		t.Errorf("expected code idempotency_conflict, got %q", apiErr.Code)
	}
	if !strings.Contains(apiErr.Message, "being processed") {
		t.Errorf("expected message to mention 'being processed', got %q", apiErr.Message)
	}
}

// TestIdempotency_ProcessingHashMismatch_ReturnsConflict pins that an
// in-flight marker with a DIFFERENT body hash returns the typed
// ErrIdempotencyConflict (key reused with different body), distinct
// from the matching-hash "still processing" APIError above.
func TestIdempotency_ProcessingHashMismatch_ReturnsConflict(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)

	body := `{"x":1}`
	scopeKey := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-collide"
	redis.data[scopeKey] = "processing:" + "deadbeefcafebabe"

	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-collide")

	err := checker.Check(req, rc)
	if err != model.ErrIdempotencyConflict {
		t.Errorf("expected ErrIdempotencyConflict on processing/hash-mismatch, got %T: %v", err, err)
	}
}
