package ingress

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/model"
)

// Audit #44 regression: handleModels MUST populate rc.ClientIP /
// UserAgent / APIPath BEFORE running the auth chain. Without that,
// IP-based defenses (PreAuthIPLimiter / AbuseDetector /
// IPBlocklistChecker) all observe an empty ClientIP and silently fail
// open on /v1/models, even though they work correctly on every other
// inbound path.
//
// Test pattern: install a recording auth checker that captures the
// rc fields it sees, fire a /v1/models request with a known
// X-Forwarded-For, and assert the captured ClientIP / UserAgent /
// APIPath are non-empty + correct.

type recordingChecker struct {
	mu       sync.Mutex
	captured *model.RequestContext
}

func (c *recordingChecker) Name() string { return "recording" }
func (c *recordingChecker) Check(r *http.Request, rc *model.RequestContext) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Snapshot the relevant fields — caller releases rc to the pool
	// after handleModels returns, so we can't keep the pointer.
	c.captured = &model.RequestContext{
		ClientIP:        rc.ClientIP,
		UserAgent:       rc.UserAgent,
		APIPath:         rc.APIPath,
		ClientRequestID: rc.ClientRequestID,
		AppName:         rc.AppName,
		SessionID:       rc.SessionID,
		RequestID:       rc.RequestID,
	}
	return nil
}

func (c *recordingChecker) snapshot() *model.RequestContext {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.captured
}

func TestHandleModels_PopulatesClientContextBeforeAuth(t *testing.T) {
	// Trust the test loopback as a proxy hop so X-Forwarded-For is honored.
	SetTrustedProxies([]string{"192.0.2.1"})
	t.Cleanup(func() { SetTrustedProxies(nil) })

	rec := &recordingChecker{}
	chain := auth.NewChain()
	chain.RegisterAll(rec)

	srv := NewServer(testConfig(), nil, chain)

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "192.0.2.1:1234"
	req.Header.Set("X-Forwarded-For", "203.0.113.50")
	req.Header.Set("User-Agent", "test-client/1.0")
	req.Header.Set("X-App-Name", "billing-svc")
	req.Header.Set("X-Session-ID", "sess-abc")

	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	snap := rec.snapshot()
	if snap == nil {
		t.Fatal("auth chain not invoked — handleModels didn't call Check")
	}

	// THE BUG: pre-fix snap.ClientIP was "" because populateClientContext
	// was never called → IP blocklist / abuse detector see empty IP →
	// /v1/models bypasses every IP-based defense.
	if snap.ClientIP == "" {
		t.Error("ClientIP empty in auth chain — audit #44 regression " +
			"(IP-based defenses bypassed on /v1/models)")
	}
	if snap.ClientIP != "203.0.113.50" {
		t.Errorf("ClientIP: got %q want 203.0.113.50 (XFF)", snap.ClientIP)
	}
	if snap.UserAgent != "test-client/1.0" {
		t.Errorf("UserAgent: got %q", snap.UserAgent)
	}
	if snap.APIPath != "/v1/models" {
		t.Errorf("APIPath: got %q want /v1/models", snap.APIPath)
	}
	if snap.AppName != "billing-svc" {
		t.Errorf("AppName: got %q", snap.AppName)
	}
	if snap.SessionID != "sess-abc" {
		t.Errorf("SessionID: got %q", snap.SessionID)
	}
}

// Defense in depth: if a checker rejects the request (e.g. an
// IPBlocklistChecker), the rejection should still respect the
// populated ClientIP.
type rejectingIPChecker struct {
	blockedIP string
	saw       string
}

func (c *rejectingIPChecker) Name() string { return "block-by-ip" }
func (c *rejectingIPChecker) Check(_ *http.Request, rc *model.RequestContext) error {
	c.saw = rc.ClientIP
	if rc.ClientIP == c.blockedIP {
		return &model.APIError{
			HTTPStatus: http.StatusForbidden,
			Type:       "auth_error",
			Code:       "ip_blocked",
			Message:    "blocked",
		}
	}
	return nil
}

func TestHandleModels_IPBlocklistCanRejectByClientIP(t *testing.T) {
	SetTrustedProxies([]string{"192.0.2.1"})
	t.Cleanup(func() { SetTrustedProxies(nil) })

	ipChecker := &rejectingIPChecker{blockedIP: "203.0.113.50"}
	chain := auth.NewChain()
	chain.RegisterAll(ipChecker)

	srv := NewServer(testConfig(), nil, chain)

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "192.0.2.1:1234"
	req.Header.Set("X-Forwarded-For", "203.0.113.50")

	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Errorf("blocked IP must reject /v1/models with 403; got %d body=%s",
			w.Code, w.Body.String())
	}
	if ipChecker.saw != "203.0.113.50" {
		t.Errorf("IP checker saw %q want 203.0.113.50 (regression: pre-fix would be \"\")", ipChecker.saw)
	}
}
