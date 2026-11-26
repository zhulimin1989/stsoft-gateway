package ingress

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

func testConfig() *infra.Config {
	return &infra.Config{
		Server:   infra.ServerConfig{Port: 8080, ReadTimeoutMs: 60000, WriteTimeoutMs: 300000},
		Upstream: infra.UpstreamConfig{BaseURL: "http://localhost:9999", TimeoutMs: 60000},
		Limits:   infra.LimitsConfig{MaxBodySize: 10485760, LocalQPS: 1000},
		Events:   infra.EventsConfig{RawBodyEventEnabled: true, RawBodyCaptureEnabled: true},
	}
}

func TestHealthCheck_Returns200(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
	var body map[string]string
	json.NewDecoder(w.Body).Decode(&body)
	if body["status"] != "ok" {
		t.Errorf("expected status ok, got %s", body["status"])
	}
}

func TestModels_Returns200_Empty(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}

	var body map[string]any
	json.NewDecoder(w.Body).Decode(&body)
	if body["object"] != "list" {
		t.Errorf("expected object=list, got %v", body["object"])
	}
	data := body["data"].([]any)
	if len(data) != 0 {
		t.Errorf("expected empty data for nil catalog, got %d", len(data))
	}
}

func TestModels_WithCatalog(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai-proxy", UpstreamName: "gpt-4o", Priority: 1,
		MaxOutput: 16384, ContextWindow: 128000,
		Capabilities: []string{"chat", "function_calling", "vision"}, CreatedAt: 1700000000,
		OwnedBy: "openai", // original vendor — distinct from routing-target ProviderID
	}})
	catalog.InjectSingleModel("claude-3-5-sonnet", []model.ModelRoute{{
		ProviderID: "anthropic", UpstreamName: "claude-3-5-sonnet-20241022", Priority: 1,
		MaxOutput: 8192, ContextWindow: 200000,
		Capabilities: []string{"chat", "function_calling"}, CreatedAt: 1700000000,
		OwnedBy: "anthropic",
	}})
	catalog.DefaultStrategies["gpt-4o"] = "weight"
	catalog.FallbackModels["gpt-4o"] = "gpt-4o-mini"

	srv := NewServer(testConfig(), nil, nil, ServerOptions{Catalog: catalog})
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}

	var body map[string]any
	json.NewDecoder(w.Body).Decode(&body)
	data := body["data"].([]any)
	if len(data) != 2 {
		t.Errorf("expected 2 models, got %d", len(data))
	}

	// Check each model has all required fields
	for _, item := range data {
		m := item.(map[string]any)
		if m["id"] == nil || m["object"] != "model" || m["owned_by"] == nil {
			t.Errorf("model entry missing basic fields: %v", m)
		}
		// T20 required fields
		if m["created"] == nil {
			t.Errorf("model %v missing created field", m["id"])
		}
		if m["context_window"] == nil {
			t.Errorf("model %v missing context_window field", m["id"])
		}
		if m["max_output_tokens"] == nil {
			t.Errorf("model %v missing max_output_tokens field", m["id"])
		}
		if m["id"] == "gpt-4o" {
			// 2026-05-26: routing-internal fields (default_strategy /
			// fallback_model / routes / providers / alias_target) are
			// no longer exposed on /v1/models — they leaked the
			// supply chain. Reverse assertions: those keys MUST be
			// absent so future code can't accidentally regress.
			for _, banned := range []string{"default_strategy", "fallback_model", "routes", "providers", "alias_target"} {
				if _, present := m[banned]; present {
					t.Errorf("/v1/models must not expose internal field %q (supply-chain leak); got value %v", banned, m[banned])
				}
			}
			// T60 follow-up: owned_by must be ORIGINAL vendor (the publisher-
			// supplied ModelCatalogEntry.OwnedBy), not the routing target
			// ProviderID. "openai-proxy" routes the request; "openai" owns
			// the model — the API contract reports the latter.
			if m["owned_by"] != "openai" {
				t.Errorf("expected owned_by=openai (original vendor), got %v — "+
					"likely falling back to routes[0].ProviderID", m["owned_by"])
			}
		}
	}
}

// TestModels_OwnedByFallsBackToProviderID pins the back-compat branch:
// when publisher hasn't populated ModelCatalogEntry.OwnedBy yet, the
// /v1/models endpoint must still report something usable. ProviderID is
// the safe stand-in until publisher catches up.
func TestModels_OwnedByFallsBackToProviderID(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("legacy-model", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "legacy-model", Priority: 1,
		// OwnedBy intentionally empty — simulates pre-T60-follow-up data.
	}})
	srv := NewServer(testConfig(), nil, nil, ServerOptions{Catalog: catalog})
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	var body map[string]any
	json.NewDecoder(w.Body).Decode(&body)
	data := body["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("expected 1 model, got %d", len(data))
	}
	m := data[0].(map[string]any)
	if m["owned_by"] != "openai" {
		t.Errorf("expected fallback owned_by=openai (ProviderID), got %v", m["owned_by"])
	}
}

// Design ref: T20 — 不同 Key 看到不同 models
func TestModels_WithCatalog_NoAuth_ReturnsAll(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{ProviderID: "openai", Priority: 1}})
	catalog.InjectSingleModel("claude-3", []model.ModelRoute{{ProviderID: "anthropic", Priority: 1}})

	// No auth chain → returns all models
	srv := NewServer(testConfig(), nil, nil, ServerOptions{Catalog: catalog})
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	var body map[string]any
	json.NewDecoder(w.Body).Decode(&body)
	data := body["data"].([]any)
	if len(data) != 2 {
		t.Errorf("expected 2 models without auth, got %d", len(data))
	}
}

func TestChatCompletions_NoDispatcher_Returns500(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	// No dispatcher → should handle gracefully (400 from empty body or 500)
	if w.Code != http.StatusBadRequest && w.Code != http.StatusInternalServerError {
		t.Errorf("expected 400 or 500, got %d", w.Code)
	}
}

// TestZhipuChatCompletions_RouteRegistered verifies that the Zhipu GLM-native
// path /api/paas/v4/chat/completions is wired to the ingress and reaches the
// handler — i.e. it is NOT 404. The handler reuses the OpenAI decoder, so an
// empty body produces a 400 (decode error). Without the route registration
// the response would be 404.
func TestZhipuChatCompletions_RouteRegistered(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/paas/v4/chat/completions", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code == http.StatusNotFound {
		t.Fatalf("GLM endpoint missing — got 404, expected handler to take the request")
	}
	if w.Code != http.StatusBadRequest && w.Code != http.StatusInternalServerError {
		t.Errorf("expected 400 or 500 for empty body, got %d", w.Code)
	}
}

// TestZhipuEmbeddings_RouteRegistered verifies the Zhipu GLM-native
// embeddings path is wired and reaches a handler.
func TestZhipuEmbeddings_RouteRegistered(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/paas/v4/embeddings", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code == http.StatusNotFound {
		t.Fatalf("GLM embeddings endpoint missing — got 404")
	}
	if w.Code != http.StatusBadRequest && w.Code != http.StatusInternalServerError {
		t.Errorf("expected 400 or 500 for empty body, got %d", w.Code)
	}
}

func TestResponses_NoDispatcher_Returns400Or500(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest && w.Code != http.StatusInternalServerError {
		t.Errorf("expected 400 or 500, got %d", w.Code)
	}
}

func TestServer_LiveProbe(t *testing.T) {
	srv := NewServer(&infra.Config{}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/live", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200 from /live, got %d", w.Code)
	}
}

func TestServer_ReadyProbe_WhenReady(t *testing.T) {
	ReadinessGate.Store(true)
	srv := NewServer(&infra.Config{}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/ready", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200 from /ready when gate=true, got %d", w.Code)
	}
}

func TestServer_ReadyProbe_503_When_NotReady(t *testing.T) {
	// 2026-05-24 audit [A][4]: /readyz now returns 503 when the readiness
	// gate is closed (draining or pre-startup), so k8s removes the pod
	// from LB rotation. Body still carries the precise state for human
	// debugging — that contract is preserved.
	ReadinessGate.Store(false)
	defer ReadinessGate.Store(true)
	srv := NewServer(&infra.Config{}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/ready", nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503 from /ready when not ready (audit [A][4]), got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "not_ready") && !strings.Contains(body, "draining") {
		t.Errorf("expected body to contain not_ready or draining marker, got %q", body)
	}
}

func TestServerTimeoutSettersSwapRuntimeSnapshot(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	if got := srv.defaultTimeout(); got != 60000 {
		t.Fatalf("default timeout = %d, want 60000", got)
	}
	if got := srv.streamTimeout(); got != 1800000 {
		t.Fatalf("stream timeout = %d, want 1800000", got)
	}
	if got := srv.maxClientTimeout(); got != 600000 {
		t.Fatalf("max client timeout = %d, want 600000", got)
	}

	srv.SetDefaultTimeoutMs(1234)
	srv.SetStreamTimeoutMs(5678)
	srv.SetMaxClientTimeoutMs(9012)

	if got := srv.defaultTimeout(); got != 1234 {
		t.Fatalf("default timeout = %d, want 1234", got)
	}
	if got := srv.streamTimeout(); got != 5678 {
		t.Fatalf("stream timeout = %d, want 5678", got)
	}
	if got := srv.maxClientTimeout(); got != 9012 {
		t.Fatalf("max client timeout = %d, want 9012", got)
	}

	// Non-positive updates should be ignored so a bad hot reload cannot zero out runtime timeouts.
	srv.SetDefaultTimeoutMs(0)
	srv.SetStreamTimeoutMs(-1)
	srv.SetMaxClientTimeoutMs(0)
	if got := srv.defaultTimeout(); got != 1234 {
		t.Fatalf("default timeout after invalid update = %d, want 1234", got)
	}
	if got := srv.streamTimeout(); got != 5678 {
		t.Fatalf("stream timeout after invalid update = %d, want 5678", got)
	}
	if got := srv.maxClientTimeout(); got != 9012 {
		t.Fatalf("max client timeout after invalid update = %d, want 9012", got)
	}
}

func TestServerMaxBodySizeHotUpdateAffectsExistingHandler(t *testing.T) {
	cfg := testConfig()
	cfg.Limits.MaxBodySize = 100
	srv := NewServer(cfg, nil, nil)
	srv.Mux().HandleFunc("POST /body", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := srv.Handler()

	req := httptest.NewRequest(http.MethodPost, "/body", strings.NewReader("12345"))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("initial body limit should allow request, got %d", w.Code)
	}

	srv.SetMaxBodySize(3)
	req = httptest.NewRequest(http.MethodPost, "/body", strings.NewReader("12345"))
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("updated body limit should reject request, got %d", w.Code)
	}

	srv.SetMaxBodySize(0)
	req = httptest.NewRequest(http.MethodPost, "/body", strings.NewReader("12345"))
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("invalid body limit update must be ignored, got %d", w.Code)
	}
}

func TestServerAdjustTimeoutUsesLatestRuntimeSettings(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	srv.SetDefaultTimeoutMs(1500)
	srv.SetStreamTimeoutMs(9000)
	srv.SetMaxClientTimeoutMs(2500)

	rc := model.NewRequestContext(1000)
	defer model.ReleaseRequestContext(rc)
	rc.StartTime = time.Unix(1700000000, 0)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	srv.adjustTimeout(req, rc)
	if got := rc.Deadline.Sub(rc.StartTime); got != 1500*time.Millisecond {
		t.Fatalf("default deadline delta = %s, want 1500ms", got)
	}

	rc.Stream = true
	srv.adjustTimeout(req, rc)
	if got := rc.Deadline.Sub(rc.StartTime); got != 9*time.Second {
		t.Fatalf("stream deadline delta = %s, want 9s", got)
	}

	rc.Stream = false
	req.Header.Set("X-Request-Timeout", "8000")
	srv.adjustTimeout(req, rc)
	if got := rc.Deadline.Sub(rc.StartTime); got != 2500*time.Millisecond {
		t.Fatalf("non-stream header should clamp to max_client_timeout 2500ms, got %s", got)
	}
	if !rc.ClientTimeoutOverride {
		t.Fatal("valid X-Request-Timeout should mark client timeout override")
	}

	rc.Stream = true
	req.Header.Set("X-Request-Timeout", "8000")
	srv.adjustTimeout(req, rc)
	if got := rc.Deadline.Sub(rc.StartTime); got != 8*time.Second {
		t.Fatalf("stream header 8000 < stream_timeout 9000 should win, got %s", got)
	}
	if !rc.ClientTimeoutOverride {
		t.Fatal("stream header should still mark client timeout override")
	}

	req.Header.Set("X-Request-Timeout", "12000")
	srv.adjustTimeout(req, rc)
	if got := rc.Deadline.Sub(rc.StartTime); got != 9*time.Second {
		t.Fatalf("stream header 12000 should clamp to stream_timeout 9000, got %s", got)
	}

	req.Header.Set("X-Request-Timeout", "8000junk")
	srv.adjustTimeout(req, rc)
	if rc.ClientTimeoutOverride {
		t.Fatal("invalid X-Request-Timeout must not mark client timeout override")
	}
	if got := rc.Deadline.Sub(rc.StartTime); got != 9*time.Second {
		t.Fatalf("invalid client timeout should preserve stream default, got %s", got)
	}

	rc.Stream = false
	srv.adjustTimeout(req, rc)
	if got := rc.Deadline.Sub(rc.StartTime); got != 1500*time.Millisecond {
		t.Fatalf("invalid client timeout should preserve non-stream default, got %s", got)
	}
}

type writeDeadlineRecorder struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (w *writeDeadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func TestServerAdjustWriteDeadlineFollowsRequestDeadline(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	rc := model.NewRequestContext(1000)
	defer model.ReleaseRequestContext(rc)
	w := &writeDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}

	srv.adjustWriteDeadline(w, rc)

	want := rc.Deadline.Add(responseWriteGrace)
	if !w.deadline.Equal(want) {
		t.Fatalf("write deadline = %s, want %s", w.deadline, want)
	}
}

func TestServerAdjustWriteDeadlineOverridesHTTPServerCap(t *testing.T) {
	srv := NewServer(testConfig(), nil, nil)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := model.NewRequestContext(250)
		defer model.ReleaseRequestContext(rc)
		srv.adjustWriteDeadline(w, rc)
		time.Sleep(100 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	})

	up := httptest.NewUnstartedServer(handler)
	up.Config.WriteTimeout = 40 * time.Millisecond
	up.Start()
	defer up.Close()

	resp, err := up.Client().Get(up.URL)
	if err != nil {
		t.Fatalf("request-level write deadline should outlive server cap: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status=%d, want %d", resp.StatusCode, http.StatusNoContent)
	}
}

func TestAdjustTimeout_NonStreamDefaultIsCappedWithoutHeader(t *testing.T) {
	srv := &Server{}
	srv.SetDefaultTimeoutMs(600000)
	srv.SetStreamTimeoutMs(1800000)
	srv.SetMaxClientTimeoutMs(240000)

	req := httptest.NewRequest("POST", "/v1/messages", nil)
	rc := &model.RequestContext{StartTime: time.Now()}
	rc.Stream = false
	srv.adjustTimeout(req, rc)

	if got := rc.Deadline.Sub(rc.StartTime); got != 240*time.Second {
		t.Fatalf("无 header 的非流式请求也必须被上限截断，got %s want 240s", got)
	}
	if rc.ClientTimeoutOverride {
		t.Fatal("无 header 不得标记 client timeout override")
	}
}

func TestAdjustTimeout_NonStreamInvalidHeaderIsAlsoCapped(t *testing.T) {
	srv := &Server{}
	srv.SetDefaultTimeoutMs(600000)
	srv.SetStreamTimeoutMs(1800000)
	srv.SetMaxClientTimeoutMs(240000)

	req := httptest.NewRequest("POST", "/v1/messages", nil)
	req.Header.Set("X-Request-Timeout", "not-a-number")
	rc := &model.RequestContext{StartTime: time.Now()}
	rc.Stream = false
	srv.adjustTimeout(req, rc)

	if got := rc.Deadline.Sub(rc.StartTime); got != 240*time.Second {
		t.Fatalf("非法 header 落回 default 后仍须被上限截断，got %s want 240s", got)
	}
}

func TestAdjustTimeout_StreamDefaultNotCappedByMaxClientTimeout(t *testing.T) {
	srv := &Server{}
	srv.SetDefaultTimeoutMs(60000)
	srv.SetStreamTimeoutMs(1800000)
	srv.SetMaxClientTimeoutMs(240000)

	req := httptest.NewRequest("POST", "/v1/messages", nil)
	rc := &model.RequestContext{StartTime: time.Now()}
	rc.Stream = true
	srv.adjustTimeout(req, rc)

	if got := rc.Deadline.Sub(rc.StartTime); got != 1800*time.Second {
		t.Fatalf("流式默认值不应被 max_client_timeout 截断，got %s want 1800s", got)
	}
}
