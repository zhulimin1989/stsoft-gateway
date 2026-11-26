package routing

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
)

func TestAdminShadowHandler_RequiresSecretWhenConfigured(t *testing.T) {
	cs := NewInMemoryClusterShadow(60 * time.Second)
	h := NewAdminShadowHandler(cs, "secret-XYZ", "cn-hz-a")

	// No header → 401.
	req := httptest.NewRequest(http.MethodGet, "/control/routing/shadow", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Result().StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing secret should 401, got %d", w.Result().StatusCode)
	}

	// Wrong header → 401.
	req2 := httptest.NewRequest(http.MethodGet, "/control/routing/shadow", nil)
	req2.Header.Set("X-Gateway-Admin-Secret", "wrong")
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req2)
	if w2.Result().StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong secret should 401, got %d", w2.Result().StatusCode)
	}
}

func TestAdminShadowHandler_DisabledWhenSecretEmpty(t *testing.T) {
	// When operator hasn't configured a secret, the endpoint must refuse
	// outright — accidentally exposing the snapshot without auth would be
	// worse than 503.
	cs := NewInMemoryClusterShadow(60 * time.Second)
	h := NewAdminShadowHandler(cs, "", "cn-hz-a")
	req := httptest.NewRequest(http.MethodGet, "/control/routing/shadow", nil)
	req.Header.Set("X-Gateway-Admin-Secret", "anything")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Result().StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("missing secret config should 503, got %d", w.Result().StatusCode)
	}
}

func TestAdminShadowHandler_ReturnsCurrentClusterShadow(t *testing.T) {
	clk := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	cs := NewInMemoryClusterShadow(300 * time.Second).WithClock(clk)
	cs.Replace(map[Scope]ShadowEntry{
		{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}: {
			P50Ms: 120, P95Ms: 400, TTFBP50Ms: 80, MeanMs: 150,
			LastSeenUnixMs: clk.Now().UnixMilli(), BoundsVersion: 1,
		},
	})

	h := NewAdminShadowHandler(cs, "secret", "cn-hz-a")
	req := httptest.NewRequest(http.MethodGet, "/control/routing/shadow", nil)
	req.Header.Set("X-Gateway-Admin-Secret", "secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Result().StatusCode != http.StatusOK {
		t.Fatalf("want 200, got %d", w.Result().StatusCode)
	}
	if ct := w.Result().Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}

	var resp AdminShadowResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Region != "cn-hz-a" {
		t.Fatalf("region = %q, want cn-hz-a", resp.Region)
	}
	if len(resp.Scopes) != 1 {
		t.Fatalf("want 1 scope, got %d", len(resp.Scopes))
	}
	scopeKey := "openai|https://x|gpt-4o"
	entry, ok := resp.Scopes[scopeKey]
	if !ok {
		t.Fatalf("missing scope %q in response", scopeKey)
	}
	if entry.P50Ms != 120 || entry.P95Ms != 400 || entry.MeanMs != 150 {
		t.Fatalf("entry mismatch: %+v", entry)
	}
}

func TestAdminShadowHandler_OnlyGET(t *testing.T) {
	cs := NewInMemoryClusterShadow(60 * time.Second)
	h := NewAdminShadowHandler(cs, "secret", "r")
	req := httptest.NewRequest(http.MethodPost, "/control/routing/shadow", nil)
	req.Header.Set("X-Gateway-Admin-Secret", "secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Result().StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("non-GET should 405, got %d", w.Result().StatusCode)
	}
}

func TestAdminShadowHandler_NilShadowReturns503(t *testing.T) {
	// Defensive: if the shadow wasn't initialized (shadow_mode=off and the
	// admin server was wired anyway), respond 503 instead of panicking.
	h := NewAdminShadowHandler(nil, "secret", "r")
	req := httptest.NewRequest(http.MethodGet, "/control/routing/shadow", nil)
	req.Header.Set("X-Gateway-Admin-Secret", "secret")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Result().StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("nil shadow should 503, got %d", w.Result().StatusCode)
	}
}
