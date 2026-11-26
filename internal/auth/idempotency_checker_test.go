package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

type mockIdempotencyRedis struct {
	data      map[string]string
	err       error
	evalCalls int // T74: count Eval invocations to prove local LRU bypasses Redis
}

func newMockIdempotencyRedis() *mockIdempotencyRedis {
	return &mockIdempotencyRedis{data: make(map[string]string)}
}

func (m *mockIdempotencyRedis) Eval(_ context.Context, _ string, keys []string, args ...any) (any, error) {
	m.evalCalls++
	if m.err != nil {
		return nil, m.err
	}
	key := keys[0]
	if existing, ok := m.data[key]; ok {
		return existing, nil
	}
	value, _ := args[0].(string)
	m.data[key] = value
	return nil, nil
}

func (m *mockIdempotencyRedis) Get(_ context.Context, key string) (string, error) {
	v, ok := m.data[key]
	if !ok {
		return "", infra.ErrRedisNil
	}
	return v, nil
}

func (m *mockIdempotencyRedis) Set(_ context.Context, key string, value string, _ int) error {
	m.data[key] = value
	return nil
}

func (m *mockIdempotencyRedis) Incr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (m *mockIdempotencyRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) { return 0, nil }
func (m *mockIdempotencyRedis) Decr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (m *mockIdempotencyRedis) Ping(_ context.Context) error                                { return nil }
func (m *mockIdempotencyRedis) Publish(_ context.Context, _ string, _ string) error        { return nil }
func (m *mockIdempotencyRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *mockIdempotencyRedis) HGet(_ context.Context, _, _ string) (string, error) { return "", nil }
func (m *mockIdempotencyRedis) HSet(_ context.Context, _, _, _ string) error         { return nil }
func (m *mockIdempotencyRedis) HDel(_ context.Context, _, _ string) error            { return nil }
func (m *mockIdempotencyRedis) Del(_ context.Context, _ string) error                 { return nil }
func (m *mockIdempotencyRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return make(chan string), nil
}
func (m *mockIdempotencyRedis) PTTL(_ context.Context, _ string) (int64, error) { return -2, nil }
func (m *mockIdempotencyRedis) Close() error                                     { return nil }

func TestIdempotency_FirstRequestMarksProcessing(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-1")

	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)

	if err := checker.Check(req, rc); err != nil {
		t.Fatalf("expected nil, got %v", err)
	}

	wantScope := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-1"
	wantHash := shortBodyHash([]byte(body))

	if rc.IdempotencyKey != wantScope {
		t.Fatalf("expected scope key %q, got %q", wantScope, rc.IdempotencyKey)
	}
	if rc.IdempotencyBodyHash != wantHash {
		t.Fatalf("expected body hash %q, got %q", wantHash, rc.IdempotencyBodyHash)
	}
	if got := redis.data[wantScope]; got != "processing:"+wantHash {
		t.Fatalf("expected redis marker %q, got %q", "processing:"+wantHash, got)
	}
}

func TestIdempotency_SuccessReplayReturnsCachedResponse(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-2")

	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)

	scopeKey := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-2"
	redis.data[scopeKey] = `{"choices":[{"message":{"role":"assistant","content":"cached"}}]}`

	err := checker.Check(req, rc)
	replayErr, ok := err.(*IdempotencyReplayError)
	if !ok {
		t.Fatalf("expected *IdempotencyReplayError, got %T: %v", err, err)
	}

	if rc.IdempotencyKey != scopeKey {
		t.Fatalf("expected scope key %q, got %q", scopeKey, rc.IdempotencyKey)
	}
	if replayErr.CachedResponse == "" {
		t.Fatal("expected cached response to be set")
	}
	if !strings.Contains(replayErr.CachedResponse, "cached") {
		t.Fatalf("expected cached response body, got %q", replayErr.CachedResponse)
	}
}

func TestIdempotency_SuccessReplay_DoneFormat_MatchingHash(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-done-1")

	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)

	scopeKey := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-done-1"
	bodyHash := shortBodyHash([]byte(body))
	cachedJSON := `{"choices":[{"message":{"role":"assistant","content":"cached"}}]}`
	redis.data[scopeKey] = "done:" + bodyHash + ":" + cachedJSON

	err := checker.Check(req, rc)
	replayErr, ok := err.(*IdempotencyReplayError)
	if !ok {
		t.Fatalf("expected *IdempotencyReplayError, got %T: %v", err, err)
	}
	if replayErr.CachedResponse != cachedJSON {
		t.Errorf("expected cached JSON body, got %q", replayErr.CachedResponse)
	}
}

func TestIdempotency_SuccessReplay_DoneFormat_HashMismatch_Returns422(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", "idem-done-2")

	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)

	scopeKey := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-done-2"
	// Store response from a DIFFERENT body
	redis.data[scopeKey] = "done:differenthash00:" + `{"choices":[{"message":{"content":"other"}}]}`

	err := checker.Check(req, rc)
	if err != model.ErrIdempotencyConflict {
		t.Errorf("expected ErrIdempotencyConflict (422), got %T: %v", err, err)
	}
}

func shortBodyHash(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:8])
}

// T74 (2026-05-21): IdempotencyChecker local LRU. Goal — duplicate-retry
// burst with same (scope_key, body_hash) within 1-2s should skip the
// Redis EVAL entirely after the first call. Cache only terminal "done:"
// results (Redis state stable for 24h TTL); never cache "processing:"
// (transient state, can flip to "done" while cached → would incorrectly
// stay 409 instead of replaying). Body hash mismatch must still 409.

func TestIdempotency_LocalCache_DoneResult_SecondCallSkipsRedis(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)

	scopeKey := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-cache-1"
	bodyHash := shortBodyHash([]byte(body))
	cachedJSON := `{"choices":[{"message":{"content":"cached body"}}]}`
	redis.data[scopeKey] = "done:" + bodyHash + ":" + cachedJSON

	makeReq := func() *http.Request {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Idempotency-Key", "idem-cache-1")
		return req
	}

	// Call 1: pulls from Redis, populates local cache.
	err1 := checker.Check(makeReq(), rc)
	if _, ok := err1.(*IdempotencyReplayError); !ok {
		t.Fatalf("call 1: expected IdempotencyReplayError, got %T: %v", err1, err1)
	}
	if redis.evalCalls != 1 {
		t.Fatalf("call 1: expected 1 Eval, got %d", redis.evalCalls)
	}

	// Call 2 + 3 + 4: hit local cache, no Redis Eval.
	for i := 2; i <= 4; i++ {
		rc2 := model.NewRequestContext(60000)
		rc2.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
		rc2.KeyID = "key-1"
		rc2.RawBody = []byte(body)
		err := checker.Check(makeReq(), rc2)
		if _, ok := err.(*IdempotencyReplayError); !ok {
			t.Fatalf("call %d: expected IdempotencyReplayError, got %T: %v", i, err, err)
		}
	}
	if redis.evalCalls != 1 {
		t.Errorf("calls 2-4 must hit local cache (0 extra Eval); got %d total Eval calls", redis.evalCalls)
	}
}

func TestIdempotency_LocalCache_ProcessingResult_NotCached(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)

	scopeKey := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-proc"
	bodyHash := shortBodyHash([]byte(body))
	redis.data[scopeKey] = "processing:" + bodyHash // in-flight, NOT terminal

	makeReq := func() *http.Request {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Idempotency-Key", "idem-proc")
		return req
	}

	// Call 1: hits Redis, sees "processing:", returns 409. Must NOT cache.
	err1 := checker.Check(makeReq(), rc)
	if err1 == nil {
		t.Fatal("call 1: expected 409 processing, got nil")
	}
	apiErr, ok := err1.(*model.APIError)
	if !ok || apiErr.Code != "idempotency_conflict" {
		t.Fatalf("call 1: expected APIError code=idempotency_conflict, got %T: %v", err1, err1)
	}
	if redis.evalCalls != 1 {
		t.Fatalf("call 1: expected 1 Eval, got %d", redis.evalCalls)
	}

	// Call 2: must re-hit Redis (processing state is transient, might have
	// transitioned to "done:" between calls). Local cache must NOT short-circuit.
	rc2 := model.NewRequestContext(60000)
	rc2.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc2.KeyID = "key-1"
	rc2.RawBody = []byte(body)
	_ = checker.Check(makeReq(), rc2)
	if redis.evalCalls != 2 {
		t.Errorf("processing: must NOT populate local cache (state can flip to done); got %d Eval calls (expected 2)", redis.evalCalls)
	}
}

func TestIdempotency_LocalCache_DoneResult_BodyHashMismatch_Still409(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)

	scopeKey := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-mismatch"
	// Redis pre-populated with done state from a DIFFERENT body hash.
	redis.data[scopeKey] = "done:differenthashXX:" + `{"choices":[{"message":{"content":"orig"}}]}`

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	mkReq := func() (*http.Request, *model.RequestContext) {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Idempotency-Key", "idem-mismatch")
		rc := model.NewRequestContext(60000)
		rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
		rc.KeyID = "key-1"
		rc.RawBody = []byte(body)
		return req, rc
	}

	// Call 1: Redis returns "done:differenthashXX:..."; body hash differs;
	// must return ErrIdempotencyConflict (422 — same key, different body).
	req1, rc1 := mkReq()
	if err := checker.Check(req1, rc1); err != model.ErrIdempotencyConflict {
		t.Fatalf("call 1: expected ErrIdempotencyConflict, got %T: %v", err, err)
	}

	// Call 2: same scope, same body → would hit local cache if naively cached.
	// Conflict handling must still apply (cached Lua result string contains
	// the original body's hash, parser still detects mismatch).
	req2, rc2 := mkReq()
	if err := checker.Check(req2, rc2); err != model.ErrIdempotencyConflict {
		t.Errorf("call 2: cached entry must still 422 on hash mismatch, got %T: %v", err, err)
	}
}

func TestIdempotency_LocalCache_TTLExpires_FallsThroughToRedis(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	scopeKey := "gw2:idempotent:tenant-1:key-1:POST:/v1/chat/completions:idem-ttl"
	bodyHash := shortBodyHash([]byte(body))
	cachedJSON := `{"choices":[{"message":{"content":"cached"}}]}`
	redis.data[scopeKey] = "done:" + bodyHash + ":" + cachedJSON

	mkReq := func() (*http.Request, *model.RequestContext) {
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Idempotency-Key", "idem-ttl")
		rc := model.NewRequestContext(60000)
		rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
		rc.KeyID = "key-1"
		rc.RawBody = []byte(body)
		return req, rc
	}

	// Configure ultra-short local TTL via test hook so we can age out the
	// entry without sleeping seconds. The hook is package-private and only
	// used by tests — production uses the default ttl.
	checker.SetLocalCacheTTLForTest(50 * time.Millisecond)

	req1, rc1 := mkReq()
	_ = checker.Check(req1, rc1)
	if redis.evalCalls != 1 {
		t.Fatalf("call 1: want 1 Eval, got %d", redis.evalCalls)
	}

	// Age out: advance the package-private clock past TTL.
	time.Sleep(75 * time.Millisecond)

	req2, rc2 := mkReq()
	_ = checker.Check(req2, rc2)
	if redis.evalCalls != 2 {
		t.Errorf("expired local cache entry must fall through to Redis; got %d total Evals (expected 2)", redis.evalCalls)
	}
}

func (m *mockIdempotencyRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) { return "", nil }

func (m *mockIdempotencyRedis) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *mockIdempotencyRedis) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }

// ---- M-10 Idempotency-Key validation tests ----

func newIdemReqWithKey(t *testing.T, idemKey string) (*http.Request, *model.RequestContext) {
	t.Helper()
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	rc := model.NewRequestContext(60000)
	rc.ScopeAttrs = map[string]string{"tenant_id": "tenant-1"}
	rc.KeyID = "key-1"
	rc.RawBody = []byte(body)
	return req, rc
}

func TestIdempotencyKey_Validation_Empty_PassThrough(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)
	req, rc := newIdemReqWithKey(t, "")
	if err := checker.Check(req, rc); err != nil {
		t.Fatalf("empty idem-key should pass through (no idempotency), got %v", err)
	}
	if rc.IdempotencyKey != "" {
		t.Errorf("expected empty IdempotencyKey, got %q", rc.IdempotencyKey)
	}
}

func TestIdempotencyKey_Validation_ValidUUID_PassThrough(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)
	req, rc := newIdemReqWithKey(t, "550e8400-e29b-41d4-a716-446655440000")
	if err := checker.Check(req, rc); err != nil {
		t.Fatalf("valid UUID should pass, got %v", err)
	}
}

func TestIdempotencyKey_Validation_TokenSafeChars_PassThrough(t *testing.T) {
	cases := []string{
		"idem-1",
		"abc_123",
		"req.v2~final",
		"01ARZ3NDEKTSV4RRFFQ69G5FAV",  // ULID
		"a",                              // shortest valid (1 char)
	}
	for _, k := range cases {
		redis := newMockIdempotencyRedis()
		checker := NewIdempotencyChecker(redis)
		req, rc := newIdemReqWithKey(t, k)
		if err := checker.Check(req, rc); err != nil {
			t.Errorf("token-safe key %q should pass, got %v", k, err)
		}
	}
}

func TestIdempotencyKey_Validation_TooLong_Reject(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)
	longKey := strings.Repeat("a", 129) // 129 chars > 128 limit
	req, rc := newIdemReqWithKey(t, longKey)
	err := checker.Check(req, rc)
	if err == nil {
		t.Fatal("expected error for 129-char idem-key")
	}
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError, got %T", err)
	}
	if apiErr.Code != "invalid_idempotency_key" {
		t.Errorf("expected code invalid_idempotency_key, got %q", apiErr.Code)
	}
	if apiErr.HTTPStatus != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", apiErr.HTTPStatus)
	}
}

func TestIdempotencyKey_Validation_ControlChars_Reject(t *testing.T) {
	cases := []string{
		"abc\ndef",
		"abc\rdef",
		"abc\x00def",
		"abc\tdef",
		"abc\x7fdef", // DEL char
	}
	for _, k := range cases {
		redis := newMockIdempotencyRedis()
		checker := NewIdempotencyChecker(redis)
		req, rc := newIdemReqWithKey(t, k)
		err := checker.Check(req, rc)
		if err == nil {
			t.Errorf("control char in key %q should be rejected", k)
			continue
		}
		apiErr, ok := err.(*model.APIError)
		if !ok || apiErr.Code != "invalid_idempotency_key" {
			t.Errorf("key %q expected invalid_idempotency_key, got %v", k, err)
		}
	}
}

func TestIdempotencyKey_Validation_NonASCII_Reject(t *testing.T) {
	cases := []string{
		"emoji-😀-key",
		"中文-key",
		"key-‮-rtl", // RTL override
	}
	for _, k := range cases {
		redis := newMockIdempotencyRedis()
		checker := NewIdempotencyChecker(redis)
		req, rc := newIdemReqWithKey(t, k)
		err := checker.Check(req, rc)
		if err == nil {
			t.Errorf("non-ASCII key %q should be rejected", k)
			continue
		}
		apiErr, _ := err.(*model.APIError)
		if apiErr == nil || apiErr.Code != "invalid_idempotency_key" {
			t.Errorf("key %q expected invalid_idempotency_key, got %v", k, err)
		}
	}
}

func TestIdempotencyKey_Validation_Space_Reject(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)
	req, rc := newIdemReqWithKey(t, "abc def")
	err := checker.Check(req, rc)
	apiErr, _ := err.(*model.APIError)
	if apiErr == nil || apiErr.Code != "invalid_idempotency_key" {
		t.Errorf("space in key should be rejected, got %v", err)
	}
}

func TestIdempotencyKey_Validation_LengthBoundary128_PassThrough(t *testing.T) {
	redis := newMockIdempotencyRedis()
	checker := NewIdempotencyChecker(redis)
	exactKey := strings.Repeat("a", 128) // 128 chars = upper bound
	req, rc := newIdemReqWithKey(t, exactKey)
	if err := checker.Check(req, rc); err != nil {
		t.Errorf("128-char key (upper bound) should pass, got %v", err)
	}
}
