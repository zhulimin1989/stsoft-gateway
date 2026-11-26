package ingress

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/model"
)

// mockDispatcher simulates a successful dispatch.
type mockDispatcher struct {
	called bool
	lastRC *model.RequestContext
}

func (d *mockDispatcher) ReleaseConcurrency(_ context.Context, _ *model.RequestContext) {}
func (d *mockDispatcher) Dispatch(w http.ResponseWriter, r *http.Request, rc *model.RequestContext) {
	d.called = true
	d.lastRC = rc
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	json.NewEncoder(w).Encode(map[string]any{"choices": []any{}})
}

type captureEmitter struct {
	request []*model.RequestEvent
	rawBody []*model.RawBodyEvent
}

func (e *captureEmitter) EmitUsage(_ *model.UsageEvent) {}

func (e *captureEmitter) EmitRequest(event *model.RequestEvent) {
	e.request = append(e.request, event)
}

func (e *captureEmitter) EmitOps(_ *model.OpsEvent) {}
func (e *captureEmitter) EmitRawBody(event *model.RawBodyEvent) {
	e.rawBody = append(e.rawBody, event)
}

type replayChecker struct{}

func (c *replayChecker) Check(_ *http.Request, _ *model.RequestContext) error {
	return &auth.IdempotencyReplayError{CachedResponse: `{"choices":[]}`}
}

func (c *replayChecker) Name() string { return "replay" }

// Test full middleware chain via Handler()
func TestHandler_FullChain_HealthCheck(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	handler := srv.Handler() // includes all middleware

	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/health", nil)
	handler.ServeHTTP(w, r)

	if w.Code != 200 {
		t.Errorf("expected 200, got %d", w.Code)
	}
	// Should have X-Request-ID from middleware
	if w.Header().Get("X-Request-ID") == "" {
		t.Error("expected X-Request-ID from middleware chain")
	}
}

// Test handleChatCompletions with dispatcher
func TestHandler_ChatCompletions_WithDispatcher(t *testing.T) {
	disp := &mockDispatcher{}
	srv := NewServer(testConfig(), disp, nil)
	handler := srv.Handler()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, r)

	if !disp.called {
		t.Error("expected dispatcher to be called")
	}
	if w.Code != 200 {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

// Test handleChatCompletions with invalid JSON
func TestHandler_ChatCompletions_InvalidJSON(t *testing.T) {
	srv := NewServer(testConfig(), &mockDispatcher{}, nil)
	handler := srv.Handler()

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader("{invalid}"))
	r.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, r)

	if w.Code != 400 {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

// Test handleChatCompletions with no dispatcher
func TestHandler_ChatCompletions_NilDispatcher(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	handler := srv.Handler()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, r)

	if w.Code != 500 {
		t.Errorf("expected 500, got %d", w.Code)
	}
}

// Test AccessLogMiddleware runs (check log doesn't panic)
func TestHandler_AccessLog_NoPanic(t *testing.T) {
	srv := NewServer(testConfig(), &mockDispatcher{}, nil)
	handler := srv.Handler()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	handler.ServeHTTP(w, r)
	// No panic = pass. AccessLog runs in middleware chain.
}

// Test body size limit via full chain
func TestHandler_BodyTooLarge(t *testing.T) {
	cfg := testConfig()
	cfg.Limits.MaxBodySize = 50 // very small

	srv := NewServer(cfg, &mockDispatcher{}, nil)
	handler := srv.Handler()

	bigBody := strings.Repeat("a", 100)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(bigBody))
	r.Header.Set("Content-Type", "application/json")
	r.ContentLength = int64(len(bigBody))
	handler.ServeHTTP(w, r)

	if w.Code != 413 {
		t.Errorf("expected 413, got %d", w.Code)
	}
}

// Test auth chain integration
func TestHandler_ChatCompletions_AuthRejects(t *testing.T) {
	chain := auth.NewChain()
	chain.Register(&rejectChecker{})
	srv := NewServer(testConfig(), &mockDispatcher{}, chain)
	handler := srv.Handler()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	handler.ServeHTTP(w, r)

	if w.Code != 401 {
		t.Errorf("expected 401, got %d", w.Code)
	}
}

func TestHandler_GeminiMissingModel_EmitsRequestEvent(t *testing.T) {
	emitter := &captureEmitter{}
	srv := NewServer(testConfig(), &mockDispatcher{}, nil, ServerOptions{Emitter: emitter})
	handler := srv.Handler()

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1beta/models/:generateContent", strings.NewReader(`{}`))
	r.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, r)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", w.Code)
	}
	if len(emitter.request) != 1 {
		t.Fatalf("expected 1 request event, got %d", len(emitter.request))
	}
	event := emitter.request[0]
	if event.Usage.Status != "failure" {
		t.Fatalf("expected failure request event, got %+v", event)
	}
	if len(event.Decision.Steps) != 1 || event.Decision.Steps[0].Component != "request_decode" || event.Decision.Steps[0].Result != "reject" {
		t.Fatalf("expected decode reject step, got %+v", event.Decision.Steps)
	}
}

func TestHandler_RawBodyCapture_ClientRequestRefsRequestEvent(t *testing.T) {
	emitter := &captureEmitter{}
	srv := NewServer(testConfig(), &mockDispatcher{}, nil, ServerOptions{Emitter: emitter, RawBodyCaptureEnabled: true})
	handler := srv.Handler()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer secret")
	handler.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if len(emitter.rawBody) != 1 {
		t.Fatalf("expected one raw body event, got %d", len(emitter.rawBody))
	}
	raw := emitter.rawBody[0]
	if raw.CaptureKind != model.RawBodyCaptureClientRequest || raw.PayloadStorage != model.RawBodyStorageInline {
		t.Fatalf("unexpected raw body event: %+v", raw)
	}
	if _, ok := raw.Headers["Authorization"]; ok {
		t.Fatalf("authorization header must be stripped: %+v", raw.Headers)
	}
	if len(srv.dispatcher.(*mockDispatcher).lastRC.RawBodyRefs) != 1 {
		t.Fatalf("expected one raw ref on request context, got %+v", srv.dispatcher.(*mockDispatcher).lastRC.RawBodyRefs)
	}
	refs := srv.dispatcher.(*mockDispatcher).lastRC.RawBodyRefs
	if refs[0].EventID != raw.EventID || refs[0].CaptureKind != model.RawBodyCaptureClientRequest {
		t.Fatalf("request context raw refs do not point at raw body event: refs=%+v raw=%+v", refs, raw)
	}
}

func TestHandler_AuthReject_EmitsRequestEvent(t *testing.T) {
	emitter := &captureEmitter{}
	chain := auth.NewChain()
	chain.Register(&rejectChecker{})
	srv := NewServer(testConfig(), &mockDispatcher{}, chain, ServerOptions{Emitter: emitter})
	handler := srv.Handler()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, r)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", w.Code)
	}
	if len(emitter.request) != 1 {
		t.Fatalf("expected 1 request event, got %d", len(emitter.request))
	}
	event := emitter.request[0]
	if event.Usage.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected unauthorized request event, got %+v", event)
	}
	if len(event.Decision.Steps) != 1 || event.Decision.Steps[0].Component != "auth_chain" || event.Decision.Steps[0].Result != "reject" {
		t.Fatalf("expected auth reject step, got %+v", event.Decision.Steps)
	}
}

func TestHandler_IdempotencyReplay_EmitsRequestEvent(t *testing.T) {
	emitter := &captureEmitter{}
	chain := auth.NewChain()
	chain.Register(&replayChecker{})
	srv := NewServer(testConfig(), &mockDispatcher{}, chain, ServerOptions{Emitter: emitter})
	handler := srv.Handler()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if got := w.Header().Get("X-Idempotent-Replayed"); got != "true" {
		t.Fatalf("expected replay header, got %q", got)
	}
	if len(emitter.request) != 1 {
		t.Fatalf("expected 1 request event, got %d", len(emitter.request))
	}
	event := emitter.request[0]
	if len(event.Decision.Steps) != 1 || event.Decision.Steps[0].Result != "replay" {
		t.Fatalf("expected replay step, got %+v", event.Decision.Steps)
	}
	if !event.Request.IsIdempotentReplay {
		t.Fatalf("expected request event to mark replay, got %+v", event.Request)
	}
}

// rejectChecker always returns 401.
type rejectChecker struct{}

func (c *rejectChecker) Check(_ *http.Request, _ *model.RequestContext) error {
	return model.ErrMissingAPIKey
}
func (c *rejectChecker) Name() string { return "reject" }
