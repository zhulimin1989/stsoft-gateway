package ingress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/jobid"
	"github.com/tokenplatform/gateway/internal/model"
)

// --- test fixtures -----------------------------------------------------

var videoTestSecret = []byte("video-job-test-secret-32-bytes!!")

const (
	videoTestKID       = "kv1"
	videoTestProductID = "prod-1"
	videoTestUserID    = "user-1"
	videoTestKeyID     = "key-1"
	videoTestProvider  = "ark-prov"
	videoTestUpKeyRef  = "uk-1"
	videoTestUpTaskID  = "cgt-20260703-abc"
	videoTestPlaintext = "ark-upstream-plaintext-key"
)

// videoScopeChecker stamps the auth-derived identity the poll route reads
// for scope binding (product / user / inbound key).
type videoScopeChecker struct{}

func (videoScopeChecker) Name() string { return "video-scope" }

func (videoScopeChecker) Check(_ *http.Request, rc *model.RequestContext) error {
	rc.KeyID = videoTestKeyID
	rc.ProductID = videoTestProductID
	rc.UserID = videoTestUserID
	rc.Meta = &model.KeyMeta{KeyID: videoTestKeyID}
	return nil
}

// fakeVideoRedis implements VideoJobRedis with SET NX EX semantics (TTL
// ignored — tests manipulate the store directly to simulate expiry).
type fakeVideoRedis struct {
	mu    sync.Mutex
	store map[string]string
	fail  bool
}

func newFakeVideoRedis() *fakeVideoRedis {
	return &fakeVideoRedis{store: map[string]string{}}
}

func (f *fakeVideoRedis) Eval(_ context.Context, _ string, keys []string, args ...any) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("redis down")
	}
	if len(keys) == 0 {
		return nil, errors.New("no keys")
	}
	if _, exists := f.store[keys[0]]; exists {
		return nil, infra.ErrRedisNil // SET NX on existing key → Lua false → nil reply
	}
	val := ""
	if len(args) > 0 {
		val = fmt.Sprint(args[0])
	}
	f.store[keys[0]] = val
	return "OK", nil
}

func (f *fakeVideoRedis) del(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.store, key)
}

func (f *fakeVideoRedis) has(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.store[key]
	return ok
}

// videoUsageEmitter captures UsageEvents emitted by the poll route.
type videoUsageEmitter struct {
	mu     sync.Mutex
	events []*model.UsageEvent
}

func (e *videoUsageEmitter) EmitUsage(ev *model.UsageEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, ev)
}

func (e *videoUsageEmitter) EmitOps(_ *model.OpsEvent) {}

func (e *videoUsageEmitter) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.events)
}

// stubVideoUsageExtractor mirrors the locked response.ExtractArkVideoTaskUsage
// signature (T5 branch); terminal+billable on "succeeded".
func stubVideoUsageExtractor(body []byte) (map[string]string, string, bool, bool) {
	var v struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(body, &v)
	switch v.Status {
	case "succeeded":
		return map[string]string{"video_duration_seconds": "5", "video_resolution": "720p"}, v.Status, true, true
	case "failed":
		return nil, v.Status, true, false
	default:
		return nil, v.Status, false, false
	}
}

func videoTestCodec(t *testing.T) *jobid.Codec {
	t.Helper()
	codec, err := jobid.NewCodec(map[string][]byte{videoTestKID: videoTestSecret}, videoTestKID)
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	return codec
}

func mintVideoJobID(t *testing.T, codec *jobid.Codec, mutate func(*jobid.Payload)) string {
	t.Helper()
	now := time.Now()
	p := jobid.Payload{
		Wire:       "ark",
		ProviderID: videoTestProvider,
		Model:      "seedance-1-0-pro",
		UpTaskID:   videoTestUpTaskID,
		UpKeyRef:   videoTestUpKeyRef,
		ScopeHash:  jobid.ScopeHash(videoTestSecret, videoTestProductID, videoTestUserID, videoTestKeyID),
		IAT:        now.Unix(),
		EXP:        now.Add(7 * 24 * time.Hour).Unix(),
	}
	if mutate != nil {
		mutate(&p)
	}
	id, err := codec.Encode(p)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	return id
}

type videoJobServerConfig struct {
	codec     *jobid.Codec
	redis     VideoJobRedis
	extractor VideoUsageExtractor
	emitter   *videoUsageEmitter
	upstream  string // base URL of fake upstream
}

func newVideoJobServer(t *testing.T, cfgIn videoJobServerConfig) *Server {
	t.Helper()
	chain := auth.NewChain()
	chain.Register(videoScopeChecker{})
	pool := &model.KeyPool{}
	pool.SwapKeys(map[string][]model.PoolKey{
		videoTestProvider: {{
			ID: videoTestUpKeyRef, ProviderID: videoTestProvider,
			Plaintext: videoTestPlaintext, Status: model.PoolKeyStatusEnabled,
		}},
	})
	resolver := modelsProviderResolver{
		videoTestProvider: configsync.ProviderInfo{
			ID: videoTestProvider, Status: "active", BaseURL: cfgIn.upstream,
		},
	}
	var emitter *videoUsageEmitter
	if cfgIn.emitter != nil {
		emitter = cfgIn.emitter
	} else {
		emitter = &videoUsageEmitter{}
	}
	return NewServer(nil, nil, chain, ServerOptions{
		Emitter:             emitter,
		ProviderResolver:    resolver,
		KeyPool:             pool,
		VideoJobCodec:       cfgIn.codec,
		VideoJobRedis:       cfgIn.redis,
		VideoUsageExtractor: cfgIn.extractor,
	})
}

func pollVideoJob(t *testing.T, srv *Server, id string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v3/contents/generations/tasks/"+id, nil)
	req.Header.Set("Authorization", "Bearer sk-test")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	return w
}

func newArkFakeUpstream(t *testing.T, status int, body string, sawAuth *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantPath := "/api/v3/contents/generations/tasks/" + videoTestUpTaskID
		if r.URL.Path != wantPath {
			t.Errorf("upstream path = %q, want %q", r.URL.Path, wantPath)
		}
		if r.Method != http.MethodGet {
			t.Errorf("upstream method = %s, want GET", r.Method)
		}
		if sawAuth != nil {
			*sawAuth = r.Header.Get("Authorization")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
}

// --- failure matrix ----------------------------------------------------

func TestVideoJobPoll_RunningIDSwappedBack(t *testing.T) {
	codec := videoTestCodec(t)
	var sawAuth string
	up := newArkFakeUpstream(t, http.StatusOK,
		`{"id":"`+videoTestUpTaskID+`","status":"running","model":"seedance-1-0-pro"}`, &sawAuth)
	defer up.Close()
	emitter := &videoUsageEmitter{}
	srv := newVideoJobServer(t, videoJobServerConfig{
		codec: codec, redis: newFakeVideoRedis(), extractor: stubVideoUsageExtractor,
		emitter: emitter, upstream: up.URL,
	})
	id := mintVideoJobID(t, codec, nil)

	w := pollVideoJob(t, srv, id)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("X-Gateway-Content-Delivery"); got != "direct-url" {
		t.Fatalf("X-Gateway-Content-Delivery = %q, want direct-url", got)
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("response not JSON: %v", err)
	}
	if resp["id"] != id {
		t.Fatalf("id = %v, want gateway job id", resp["id"])
	}
	if resp["status"] != "running" {
		t.Fatalf("status field = %v", resp["status"])
	}
	if strings.Contains(w.Body.String(), "cgt-") {
		t.Fatal("upstream task id leaked into client response")
	}
	if sawAuth != "Bearer "+videoTestPlaintext {
		t.Fatalf("upstream Authorization = %q", sawAuth)
	}
	if emitter.count() != 0 {
		t.Fatalf("non-terminal poll emitted %d usage events, want 0", emitter.count())
	}
}

func TestVideoJobPoll_SucceededBillsExactlyOnce(t *testing.T) {
	codec := videoTestCodec(t)
	up := newArkFakeUpstream(t, http.StatusOK,
		`{"id":"`+videoTestUpTaskID+`","status":"succeeded"}`, nil)
	defer up.Close()
	redis := newFakeVideoRedis()
	emitter := &videoUsageEmitter{}
	srv := newVideoJobServer(t, videoJobServerConfig{
		codec: codec, redis: redis, extractor: stubVideoUsageExtractor,
		emitter: emitter, upstream: up.URL,
	})
	id := mintVideoJobID(t, codec, nil)
	hash := jobid.Hash(id)

	w := pollVideoJob(t, srv, id)
	if w.Code != http.StatusOK {
		t.Fatalf("first poll status = %d, body = %s", w.Code, w.Body.String())
	}
	if emitter.count() != 1 {
		t.Fatalf("first terminal poll emitted %d usage events, want 1", emitter.count())
	}
	if !redis.has("video:bill:" + hash) {
		t.Fatal("billing SETNX key missing after first terminal poll")
	}
	ev := emitter.events[0]
	if ev.TokenSource != "video_task" {
		t.Fatalf("TokenSource = %q, want video_task", ev.TokenSource)
	}
	if ev.TotalTokens != 0 || ev.PromptTokens != 0 || ev.CompletionTokens != 0 {
		t.Fatalf("tokens must be zero, got %d/%d/%d", ev.PromptTokens, ev.CompletionTokens, ev.TotalTokens)
	}
	if ev.TokenExtras["video_duration_seconds"] != 5 {
		t.Fatalf("TokenExtras = %v", ev.TokenExtras)
	}
	if ev.VendorExtras["video_operation"] != "poll" {
		t.Fatalf("VendorExtras = %v", ev.VendorExtras)
	}
	if ev.Model != "seedance-1-0-pro" || ev.Provider != videoTestProvider {
		t.Fatalf("Model/Provider = %q/%q", ev.Model, ev.Provider)
	}

	// Second terminal poll: free the poll-interval bucket but keep the
	// billing claim — must NOT emit a second event.
	redis.del("video:poll:" + hash)
	w2 := pollVideoJob(t, srv, id)
	if w2.Code != http.StatusOK {
		t.Fatalf("second poll status = %d", w2.Code)
	}
	if emitter.count() != 1 {
		t.Fatalf("second terminal poll re-emitted usage: %d events", emitter.count())
	}
}

func TestVideoJobPoll_BadSignature403(t *testing.T) {
	codec := videoTestCodec(t)
	otherCodec, err := jobid.NewCodec(map[string][]byte{videoTestKID: []byte("a-completely-different-secret!!!")}, videoTestKID)
	if err != nil {
		t.Fatalf("NewCodec: %v", err)
	}
	srv := newVideoJobServer(t, videoJobServerConfig{
		codec: codec, redis: newFakeVideoRedis(), extractor: stubVideoUsageExtractor,
		upstream: "http://127.0.0.1:1",
	})
	id := mintVideoJobID(t, otherCodec, nil) // signed with wrong secret

	w := pollVideoJob(t, srv, id)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body = %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "invalid_job_id") {
		t.Fatalf("body = %s, want invalid_job_id", w.Body.String())
	}
}

func TestVideoJobPoll_Malformed403(t *testing.T) {
	codec := videoTestCodec(t)
	srv := newVideoJobServer(t, videoJobServerConfig{
		codec: codec, redis: newFakeVideoRedis(), extractor: stubVideoUsageExtractor,
		upstream: "http://127.0.0.1:1",
	})
	w := pollVideoJob(t, srv, "video_not-a-real-id")
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", w.Code)
	}
	if !strings.Contains(w.Body.String(), "invalid_job_id") {
		t.Fatalf("body = %s", w.Body.String())
	}
}

func TestVideoJobPoll_Expired410(t *testing.T) {
	codec := videoTestCodec(t)
	srv := newVideoJobServer(t, videoJobServerConfig{
		codec: codec, redis: newFakeVideoRedis(), extractor: stubVideoUsageExtractor,
		upstream: "http://127.0.0.1:1",
	})
	id := mintVideoJobID(t, codec, func(p *jobid.Payload) {
		p.EXP = time.Now().Add(-time.Hour).Unix()
	})
	w := pollVideoJob(t, srv, id)
	if w.Code != http.StatusGone {
		t.Fatalf("status = %d, want 410; body = %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "job_expired") {
		t.Fatalf("body = %s", w.Body.String())
	}
}

func TestVideoJobPoll_ScopeMismatch403(t *testing.T) {
	codec := videoTestCodec(t)
	up := newArkFakeUpstream(t, http.StatusOK, `{"id":"x","status":"running"}`, nil)
	defer up.Close()
	srv := newVideoJobServer(t, videoJobServerConfig{
		codec: codec, redis: newFakeVideoRedis(), extractor: stubVideoUsageExtractor,
		upstream: up.URL,
	})
	// Same signing secret, but scope bound to a different product/user/key.
	id := mintVideoJobID(t, codec, func(p *jobid.Payload) {
		p.ScopeHash = jobid.ScopeHash(videoTestSecret, "other-product", "other-user", "other-key")
	})
	w := pollVideoJob(t, srv, id)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body = %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "invalid_job_id") {
		t.Fatalf("body = %s", w.Body.String())
	}
}

func TestVideoJobPoll_WrongWire403(t *testing.T) {
	codec := videoTestCodec(t)
	srv := newVideoJobServer(t, videoJobServerConfig{
		codec: codec, redis: newFakeVideoRedis(), extractor: stubVideoUsageExtractor,
		upstream: "http://127.0.0.1:1",
	})
	id := mintVideoJobID(t, codec, func(p *jobid.Payload) { p.Wire = "not-ark" })
	w := pollVideoJob(t, srv, id)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body = %s", w.Code, w.Body.String())
	}
}

func TestVideoJobPoll_Upstream404Passthrough(t *testing.T) {
	codec := videoTestCodec(t)
	up := newArkFakeUpstream(t, http.StatusNotFound, `{"error":{"code":"NotFound","message":"task not found"}}`, nil)
	defer up.Close()
	emitter := &videoUsageEmitter{}
	srv := newVideoJobServer(t, videoJobServerConfig{
		codec: codec, redis: newFakeVideoRedis(), extractor: stubVideoUsageExtractor,
		emitter: emitter, upstream: up.URL,
	})
	id := mintVideoJobID(t, codec, nil)
	w := pollVideoJob(t, srv, id)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 passthrough", w.Code)
	}
	if !strings.Contains(w.Body.String(), "NotFound") {
		t.Fatalf("upstream error body not passed through: %s", w.Body.String())
	}
	if emitter.count() != 0 {
		t.Fatal("404 must not bill")
	}
}

func TestVideoJobPoll_NoCodec503(t *testing.T) {
	srv := newVideoJobServer(t, videoJobServerConfig{
		codec: nil, redis: newFakeVideoRedis(), extractor: stubVideoUsageExtractor,
		upstream: "http://127.0.0.1:1",
	})
	// A structurally valid id minted by some codec — must still 503 before decode.
	codec := videoTestCodec(t)
	id := mintVideoJobID(t, codec, nil)
	w := pollVideoJob(t, srv, id)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body = %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "video_jobs_unavailable") {
		t.Fatalf("body = %s", w.Body.String())
	}
}

func TestVideoJobPoll_UpstreamKeyMissing503(t *testing.T) {
	codec := videoTestCodec(t)
	up := newArkFakeUpstream(t, http.StatusOK, `{"id":"x","status":"running"}`, nil)
	defer up.Close()
	srv := newVideoJobServer(t, videoJobServerConfig{
		codec: codec, redis: newFakeVideoRedis(), extractor: stubVideoUsageExtractor,
		upstream: up.URL,
	})
	id := mintVideoJobID(t, codec, func(p *jobid.Payload) { p.UpKeyRef = "uk-not-in-pool" })
	w := pollVideoJob(t, srv, id)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body = %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "upstream_credential_unavailable") {
		t.Fatalf("body = %s", w.Body.String())
	}
}

func TestVideoJobPoll_Throttle429(t *testing.T) {
	codec := videoTestCodec(t)
	up := newArkFakeUpstream(t, http.StatusOK, `{"id":"`+videoTestUpTaskID+`","status":"running"}`, nil)
	defer up.Close()
	redis := newFakeVideoRedis()
	srv := newVideoJobServer(t, videoJobServerConfig{
		codec: codec, redis: redis, extractor: stubVideoUsageExtractor,
		upstream: up.URL,
	})
	id := mintVideoJobID(t, codec, nil)

	if w := pollVideoJob(t, srv, id); w.Code != http.StatusOK {
		t.Fatalf("first poll status = %d", w.Code)
	}
	w2 := pollVideoJob(t, srv, id)
	if w2.Code != http.StatusTooManyRequests {
		t.Fatalf("second poll status = %d, want 429", w2.Code)
	}
	if got := w2.Header().Get("Retry-After"); got != "2" {
		t.Fatalf("Retry-After = %q, want 2", got)
	}
}

func TestVideoJobPoll_RedisDownFailOpenNoBilling(t *testing.T) {
	codec := videoTestCodec(t)
	up := newArkFakeUpstream(t, http.StatusOK, `{"id":"`+videoTestUpTaskID+`","status":"succeeded"}`, nil)
	defer up.Close()
	redis := newFakeVideoRedis()
	redis.fail = true
	emitter := &videoUsageEmitter{}
	srv := newVideoJobServer(t, videoJobServerConfig{
		codec: codec, redis: redis, extractor: stubVideoUsageExtractor,
		emitter: emitter, upstream: up.URL,
	})
	id := mintVideoJobID(t, codec, nil)
	w := pollVideoJob(t, srv, id)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (throttle fails open)", w.Code)
	}
	// Phase 1 decision: billing without a reachable dedupe claim would risk
	// double-charge — prefer under-billing (宁漏勿重).
	if emitter.count() != 0 {
		t.Fatalf("redis-down poll emitted %d usage events, want 0", emitter.count())
	}
}
