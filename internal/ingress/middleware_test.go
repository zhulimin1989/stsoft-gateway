package ingress

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/observe"
)

// ---- M-18 RejectMultipleAuthHeaders ----

func TestRejectMultipleAuthHeaders_SingleAuth_PassThrough(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(200)
	})
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer tk-001")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if !called {
		t.Error("expected next.ServeHTTP to be called")
	}
	if w.Code != 200 {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestRejectMultipleAuthHeaders_MultipleAuth_Reject400(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
	})
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Header.Add("Authorization", "Bearer tk-001")
	req.Header.Add("Authorization", "Bearer tk-attacker")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if called {
		t.Error("next.ServeHTTP should NOT be called for multi-auth request")
	}
	if w.Code != 400 {
		t.Errorf("expected 400, got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "multiple_authorization_headers") {
		t.Errorf("expected error code multiple_authorization_headers in body: %s", body)
	}
}

func TestRejectMultipleAuthHeaders_MultipleXApiKey_Reject400(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("POST", "/v1/messages", nil)
	req.Header.Add("x-api-key", "tk-001")
	req.Header.Add("x-api-key", "tk-attacker")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Errorf("expected 400, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "multiple_authorization_headers") {
		t.Errorf("expected multiple_authorization_headers in body: %s", w.Body.String())
	}
}

func TestRejectMultipleAuthHeaders_DuplicateSameXAPIKey_Reject400(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req.Header.Add("x-api-key", "tk-001")
	req.Header.Add("x-api-key", "tk-001")
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("same-name duplicate remains an RFC-invalid field: got %d want 400", w.Code)
	}
}

func TestRejectMultipleAuthHeaders_MultipleXGoogApiKey_Reject400(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("POST", "/v1beta/models/gpt-4.1:generateContent", nil)
	req.Header.Add("x-goog-api-key", "tk-001")
	req.Header.Add("x-goog-api-key", "tk-attacker")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestRejectMultipleAuthHeaders_EquivalentBearerAndXAPIKey_PassThrough(t *testing.T) {
	called := false
	var downstreamAuthorization, downstreamXAPIKey string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		downstreamAuthorization = r.Header.Get("Authorization")
		downstreamXAPIKey = r.Header.Get("X-Api-Key")
		w.WriteHeader(http.StatusOK)
	})
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("Authorization", "  bEaReR   tk-001  ")
	req.Header.Set("x-api-key", " tk-001 ")
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	if !called {
		t.Fatalf("equivalent Bearer + X-Api-Key must reach downstream; status=%d body=%s", w.Code, w.Body.String())
	}
	if w.Code != http.StatusOK {
		t.Fatalf("equivalent Bearer + X-Api-Key: got %d want 200; body=%s", w.Code, w.Body.String())
	}
	if downstreamAuthorization == "" || downstreamXAPIKey != "" {
		t.Fatalf("downstream auth must be canonicalized to Authorization only; Authorization=%q X-Api-Key=%q",
			downstreamAuthorization, downstreamXAPIKey)
	}
}

func TestRejectMultipleAuthHeaders_InvalidBearerPlusXAPIKey_Reject400(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req.Header.Set("Authorization", "Basic tk-001")
	req.Header.Set("x-api-key", "tk-001")
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid Authorization + X-Api-Key must remain ambiguous: got %d want 400", w.Code)
	}
}

// B-13 (2026-05-23 P-51): conflicting cross-scheme dual auth must be rejected. The
// original test asserted PASS-THROUGH for Bearer + X-Api-Key combo, but
// that locked the wrong behavior — Anthropic SDK auto-injects Authorization
// Bearer from ANTHROPIC_AUTH_TOKEN env even when the client explicitly
// sets x-api-key, producing TWO conflicting credentials. Gateway used to
// pick first via ExtractAPIKey, hiding the conflict; if a reverse proxy
// later normalizes / picks differently the credential confusion reopens
// the request-smuggling vector. RFC 9110 §11.6.2 spirit: at most ONE
// authentication credential per request.
func TestRejectMultipleAuthHeaders_BearerPlusXApiKey_Reject400(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("POST", "/v1/messages", nil)
	req.Header.Set("Authorization", "Bearer tk-001")
	req.Header.Set("x-api-key", "tk-002")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Errorf("Bearer + X-Api-Key cross-scheme must 400, got %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "multiple_authorization_headers") {
		t.Errorf("expected multiple_authorization_headers code: %s", w.Body.String())
	}
}

func TestRejectMultipleAuthHeaders_BearerPlusXGoogApiKey_Reject400(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("POST", "/v1beta/models/gemini-2.0-pro:generateContent", nil)
	req.Header.Set("Authorization", "Bearer tk-001")
	req.Header.Set("x-goog-api-key", "tk-002")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Errorf("Bearer + X-Goog-Api-Key cross-scheme must 400, got %d", w.Code)
	}
}

func TestRejectMultipleAuthHeaders_EquivalentBearerPlusXGoogApiKey_Reject400(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.0-pro:generateContent", nil)
	req.Header.Set("Authorization", "Bearer tk-001")
	req.Header.Set("x-goog-api-key", "tk-001")
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("Bearer + X-Goog-Api-Key is not an admitted alias pair: got %d want 400", w.Code)
	}
}

func TestRejectMultipleAuthHeaders_XApiKeyPlusXGoogApiKey_Reject400(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("POST", "/v1/messages", nil)
	req.Header.Set("x-api-key", "tk-001")
	req.Header.Set("x-goog-api-key", "tk-002")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Errorf("X-Api-Key + X-Goog-Api-Key cross-scheme must 400, got %d", w.Code)
	}
}

func TestRejectMultipleAuthHeaders_BearerPlusQueryKey_Reject400(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("POST", "/v1beta/models/gemini-2.0-pro:generateContent?key=tk-query", nil)
	req.Header.Set("Authorization", "Bearer tk-001")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Errorf("Bearer header + ?key= query cross-scheme must 400, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestRejectMultipleAuthHeaders_EquivalentBearerPlusQueryKey_Reject400(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.0-pro:generateContent?key=tk-001", nil)
	req.Header.Set("Authorization", "Bearer tk-001")
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("Bearer + query key is not an admitted alias pair: got %d want 400", w.Code)
	}
}

func TestRejectMultipleAuthHeaders_EquivalentBearerXAPIKeyAndXGoog_Reject400(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	req.Header.Set("Authorization", "Bearer tk-001")
	req.Header.Set("x-api-key", "tk-001")
	req.Header.Set("x-goog-api-key", "tk-001")
	w := httptest.NewRecorder()

	h.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("three auth sources must remain ambiguous: got %d want 400", w.Code)
	}
}

func TestRejectMultipleAuthHeaders_XApiKeyPlusQueryKey_Reject400(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("POST", "/v1/messages?key=tk-query", nil)
	req.Header.Set("x-api-key", "tk-001")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Errorf("X-Api-Key header + ?key= query cross-scheme must 400, got %d", w.Code)
	}
}

func TestRejectMultipleAuthHeaders_AdminDebugRedisInspect_KeyQueryIsNotCredential(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("GET", "/admindebug/redis/inspect?key=gw%3Amodel_catalog", nil)
	req.Header.Set("Authorization", "Bearer admin-secret")

	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if !called {
		t.Fatalf("admindebug ?key= query must not be classified as API credential; body=%s", w.Body.String())
	}
	if w.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200; body=%s", w.Code, w.Body.String())
	}
}

// Negative: query ?key= alone (no header) must pass — Gemini-style.
func TestRejectMultipleAuthHeaders_QueryKeyAlone_PassThrough(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(200)
	})
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("POST", "/v1beta/models/gemini-2.0-pro:generateContent?key=tk-only", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if !called {
		t.Errorf("single query ?key= should pass through")
	}
	if w.Code != 200 {
		t.Errorf("single query ?key= should be 200, got %d", w.Code)
	}
}

func TestRejectMultipleAuthHeaders_NoAuth_PassThrough(t *testing.T) {
	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(200)
	})
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if !called {
		t.Error("no auth headers should pass through (downstream will 401)")
	}
}

func TestRejectMultipleAuthHeaders_OpenAIPath_OpenAIEnvelope(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	req.Header.Add("Authorization", "Bearer a")
	req.Header.Add("Authorization", "Bearer b")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body not valid JSON: %s", w.Body.String())
	}
	errObj, _ := body["error"].(map[string]any)
	if errObj == nil {
		t.Fatalf("missing error object in OpenAI envelope: %s", w.Body.String())
	}
	if code, _ := errObj["code"].(string); code != "multiple_authorization_headers" {
		t.Errorf("expected code multiple_authorization_headers, got %v", errObj["code"])
	}
}

func TestRejectMultipleAuthHeaders_AnthropicPath_AnthropicEnvelope(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("POST", "/v1/messages", nil)
	req.Header.Add("Authorization", "Bearer a")
	req.Header.Add("Authorization", "Bearer b")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body not valid JSON: %s", w.Body.String())
	}
	// Anthropic envelope: top-level type:"error"
	if topType, _ := body["type"].(string); topType != "error" {
		t.Errorf("expected top-level type:error, got %v", body["type"])
	}
}

// ---- BUG-1 ProtocolErrorFallback (404/405 → JSON envelope) ----

func newProtocolErrorFallbackMux(t *testing.T) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	mux.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	mux.HandleFunc("POST /v1beta/models/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	// M-60: /v1/models is an exact-match GET; /v1/models/{id} (singular
	// retrieve) is NOT registered — must fall through to ProtocolErrorFallback.
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	return ProtocolErrorFallback(mux)
}

// M-60 (probe-106 mid-flight finding, 2026-05-23): `GET /v1/models/{id}`
// (OpenAI's singular model-retrieve endpoint) is NOT registered by the
// gateway. ServeMux falls through to http.NotFound → text/plain
// "404 page not found\n". Probe-106 reported clients receive the raw
// text body, breaking OpenAI SDK error-type parsing. BUG-1's
// ProtocolErrorFallback was supposed to cover exactly this case.
// Verify here whether it does — if test passes, M-60 is a false alarm
// (probe likely hit the gateway before BUG-1 shipped, or via a path
// the middleware doesn't cover). If it fails, BUG-1 has a hole.
func TestProtocolErrorFallback_404_ModelsRetrieveSubpath_OpenAIEnvelope(t *testing.T) {
	h := newProtocolErrorFallbackMux(t)
	req := httptest.NewRequest("GET", "/v1/models/gpt-4o", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 404 {
		t.Errorf("expected 404 for /v1/models/{id}, got %d", w.Code)
	}
	ct := w.Header().Get("Content-Type")
	if !strings.HasPrefix(ct, "application/json") {
		t.Errorf("expected JSON envelope, got Content-Type=%q body=%s", ct, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, "page not found") {
		t.Errorf("expected JSON envelope but got Go stdlib text body: %s", body)
	}
	if !strings.Contains(body, `"code":"not_found"`) {
		t.Errorf("expected not_found code, got: %s", body)
	}
}

func TestProtocolErrorFallback_HappyPath_PassThrough(t *testing.T) {
	h := newProtocolErrorFallbackMux(t)
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Errorf("expected 200 (handler ran), got %d", w.Code)
	}
}

func TestProtocolErrorFallback_GET_OnPOST_OpenAIEnvelope(t *testing.T) {
	h := newProtocolErrorFallbackMux(t)
	req := httptest.NewRequest("GET", "/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 405 {
		t.Errorf("expected 405, got %d", w.Code)
	}
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Errorf("expected JSON Content-Type, got %q", w.Header().Get("Content-Type"))
	}
	body := w.Body.String()
	if !strings.Contains(body, `"code":"method_not_allowed"`) {
		t.Errorf("expected method_not_allowed code, got: %s", body)
	}
	if !strings.Contains(body, `"type":"invalid_request_error"`) {
		t.Errorf("expected invalid_request_error, got: %s", body)
	}
}

func TestProtocolErrorFallback_PreservesAllowHeader(t *testing.T) {
	h := newProtocolErrorFallbackMux(t)
	req := httptest.NewRequest("PUT", "/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 405 {
		t.Errorf("expected 405, got %d", w.Code)
	}
	if allow := w.Header().Get("Allow"); !strings.Contains(allow, "POST") {
		t.Errorf("expected Allow header preserved (containing POST), got %q", allow)
	}
}

func TestProtocolErrorFallback_404_UnknownPath_DefaultEnvelope(t *testing.T) {
	h := newProtocolErrorFallbackMux(t)
	req := httptest.NewRequest("POST", "/v1/wrong-endpoint", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 404 {
		t.Errorf("expected 404, got %d", w.Code)
	}
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Errorf("expected JSON Content-Type, got %q", w.Header().Get("Content-Type"))
	}
	body := w.Body.String()
	if !strings.Contains(body, `"code":"not_found"`) {
		t.Errorf("expected not_found code, got: %s", body)
	}
}

func TestProtocolErrorFallback_GET_Anthropic_AnthropicEnvelope(t *testing.T) {
	h := newProtocolErrorFallbackMux(t)
	req := httptest.NewRequest("GET", "/v1/messages", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 405 {
		t.Errorf("expected 405, got %d", w.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body not JSON: %s", w.Body.String())
	}
	if topType, _ := body["type"].(string); topType != "error" {
		t.Errorf("expected anthropic envelope top-level type:error, got %v", body["type"])
	}
}

func TestProtocolErrorFallback_GET_Gemini_GeminiEnvelope(t *testing.T) {
	h := newProtocolErrorFallbackMux(t)
	req := httptest.NewRequest("GET", "/v1beta/models/gpt-4.1:generateContent", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 405 {
		t.Errorf("expected 405, got %d", w.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body not JSON: %s", w.Body.String())
	}
	errObj, _ := body["error"].(map[string]any)
	if errObj == nil {
		t.Fatalf("missing error object: %s", w.Body.String())
	}
	// 405 → UNIMPLEMENTED per gRPC canonical mapping (see
	// mapGeminiErrorStatus). Some older test data expected
	// INVALID_ARGUMENT — that was incorrect.
	if st, _ := errObj["status"].(string); st != "UNIMPLEMENTED" {
		t.Errorf("expected Gemini status:UNIMPLEMENTED for 405, got %v", errObj["status"])
	}
}

func TestProtocolErrorFallback_OPTIONS_405(t *testing.T) {
	h := newProtocolErrorFallbackMux(t)
	req := httptest.NewRequest("OPTIONS", "/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 405 {
		t.Errorf("expected 405, got %d", w.Code)
	}
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Errorf("expected JSON envelope on OPTIONS 405, got CT=%q body=%s",
			w.Header().Get("Content-Type"), w.Body.String())
	}
}

func TestRejectMultipleAuthHeaders_GeminiPath_GeminiEnvelope(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	h := RejectMultipleAuthHeaders(inner)
	req := httptest.NewRequest("POST", "/v1beta/models/gpt-4.1:generateContent", nil)
	req.Header.Add("Authorization", "Bearer a")
	req.Header.Add("Authorization", "Bearer b")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body not valid JSON: %s", w.Body.String())
	}
	errObj, _ := body["error"].(map[string]any)
	if errObj == nil {
		t.Fatalf("missing error object in Gemini envelope: %s", w.Body.String())
	}
	// Gemini envelope: status:"INVALID_ARGUMENT"
	if st, _ := errObj["status"].(string); st != "INVALID_ARGUMENT" {
		t.Errorf("expected Gemini status:INVALID_ARGUMENT, got %v", errObj["status"])
	}
}

func TestRequestIDMiddleware_GeneratesID(t *testing.T) {
	var capturedHeader string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedHeader = w.Header().Get("X-Request-ID")
		w.WriteHeader(200)
	})

	h := RequestIDMiddleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if capturedHeader == "" {
		t.Error("expected X-Request-ID to be set during handler")
	}
	if w.Header().Get("X-Request-ID") == "" {
		t.Error("expected X-Request-ID in response header")
	}
}

func TestRequestIDMiddleware_IgnoresClientID(t *testing.T) {
	var capturedID string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedID = w.Header().Get("X-Request-ID")
		w.WriteHeader(200)
	})

	h := RequestIDMiddleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Request-ID", "client-123")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if capturedID == "client-123" {
		t.Error("should NOT use client-provided request ID as internal ID")
	}
	if w.Header().Get("X-Client-Request-ID") != "client-123" {
		t.Error("should preserve client ID as X-Client-Request-ID")
	}
}

func TestRequestIDMiddleware_PreservesRequestIDHeaderAlias(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})

	h := RequestIDMiddleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Request-ID", "req-alias-123")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Header().Get("X-Client-Request-ID") != "req-alias-123" {
		t.Fatalf("expected Request-ID to be preserved as X-Client-Request-ID, got %q", w.Header().Get("X-Client-Request-ID"))
	}
}

// ---- W3C traceparent propagation (audit §7 #1) ----
//
// Gateway must propagate the W3C traceparent header so external OTEL/Jaeger/
// Tempo systems can join their distributed traces with gateway events.
// We extract trace_id (the 32-hex middle segment) and surface it on
// rc.ScopeAttrs["trace_id"] so it flows into every event's Labels map
// without each event builder having to know about W3C.
//
// Format: {version}-{trace_id}-{parent_id}-{flags}
//
//	version:   2 hex chars (always "00" today)
//	trace_id:  32 hex chars (16 bytes)
//	parent_id: 16 hex chars (8 bytes)
//	flags:     2 hex chars
//
// All-zero trace_id is explicitly invalid per the W3C spec.

func TestTracePropagationMiddleware_ExtractsValidTraceID(t *testing.T) {
	const want = "0af7651916cd43dd8448eb211c80319c"
	var got string
	inner := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = GetTraceID(r)
	})
	h := TracePropagationMiddleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("traceparent", "00-"+want+"-b7ad6b7169203331-01")
	h.ServeHTTP(httptest.NewRecorder(), req)

	if got != want {
		t.Errorf("trace_id = %q, want %q", got, want)
	}
}

func TestTracePropagationMiddleware_NoHeader_EmptyTraceID(t *testing.T) {
	var got string
	inner := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = GetTraceID(r)
	})
	h := TracePropagationMiddleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	h.ServeHTTP(httptest.NewRecorder(), req)

	if got != "" {
		t.Errorf("trace_id = %q, want empty when no traceparent header", got)
	}
}

func TestTracePropagationMiddleware_MalformedHeader_DroppedSilently(t *testing.T) {
	cases := []struct {
		name   string
		header string
	}{
		{"missing_segments", "00-deadbeef"},
		{"trace_id_too_short", "00-deadbeef-b7ad6b7169203331-01"},
		{"trace_id_too_long", "00-0af7651916cd43dd8448eb211c80319cAA-b7ad6b7169203331-01"},
		{"trace_id_non_hex", "00-zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz-b7ad6b7169203331-01"},
		{"version_not_hex", "zz-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			inner := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got = GetTraceID(r)
			})
			h := TracePropagationMiddleware(inner)
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("traceparent", tc.header)
			h.ServeHTTP(httptest.NewRecorder(), req)

			if got != "" {
				t.Errorf("malformed traceparent %q should yield empty trace_id, got %q", tc.header, got)
			}
		})
	}
}

func TestTracePropagationMiddleware_AllZeroTraceID_Rejected(t *testing.T) {
	// W3C spec: an all-zero trace_id is explicitly invalid. Treat as if
	// no traceparent was sent so we don't pollute downstream with a
	// useless join key.
	var got string
	inner := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = GetTraceID(r)
	})
	h := TracePropagationMiddleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("traceparent", "00-00000000000000000000000000000000-b7ad6b7169203331-01")
	h.ServeHTTP(httptest.NewRecorder(), req)

	if got != "" {
		t.Errorf("all-zero trace_id must be rejected, got %q", got)
	}
}

func TestRecoverMiddleware_CatchesPanic(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("test panic")
	})

	h := RecoverMiddleware(inner)
	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("expected 500 after panic, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "internal_error") {
		t.Error("expected standard error format in response")
	}
}

func TestBodySizeMiddleware_RejectsLargeBody(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})

	h := BodySizeMiddleware(100)(inner)
	body := strings.NewReader(strings.Repeat("a", 101))
	req := httptest.NewRequest("POST", "/", body)
	req.Header.Set("Content-Length", "101")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("expected 413, got %d", w.Code)
	}
}

func TestBodySizeMiddleware_AllowsNormalBody(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})

	h := BodySizeMiddleware(100)(inner)
	body := strings.NewReader(strings.Repeat("a", 100))
	req := httptest.NewRequest("POST", "/", body)
	req.Header.Set("Content-Length", "100")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestBodySizeMiddleware_ExactLimit(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})

	h := BodySizeMiddleware(50)(inner)
	body := strings.NewReader(strings.Repeat("a", 50))
	req := httptest.NewRequest("POST", "/", body)
	req.Header.Set("Content-Length", "50")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("expected 200 at exact limit, got %d", w.Code)
	}
}

func TestAccessLogMiddleware_DoesNotPanic(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	h := AccessLogMiddleware(observe.NewNoopRecorder())(inner)
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Errorf("expected 200, got %d", w.Code)
	}
}

func TestMaxConnectionsMiddleware_InflightTracking(t *testing.T) {
	ConnectionMetrics.ActiveRequests.Store(0)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ConnectionMetrics.ActiveRequestCount() != 1 {
			t.Errorf("expected 1 inflight during request, got %d", ConnectionMetrics.ActiveRequestCount())
		}
		w.WriteHeader(200)
	})
	h := MaxConnectionsMiddleware(1000, observe.NewNoopRecorder())(inner)
	req := httptest.NewRequest("GET", "/health", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if ConnectionMetrics.ActiveRequestCount() != 0 {
		t.Errorf("expected 0 after request, got %d", ConnectionMetrics.ActiveRequestCount())
	}
}

func TestReadinessMiddleware_AllowsWhenReady(t *testing.T) {
	ReadinessGate.Store(true)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	h := ReadinessMiddleware(inner)
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Errorf("expected 200 when gate=true, got %d", w.Code)
	}
}

func TestReadinessMiddleware_Blocks503WhenDraining(t *testing.T) {
	ReadinessGate.Store(false)
	defer ReadinessGate.Store(true)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	h := ReadinessMiddleware(inner)
	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503 when draining, got %d", w.Code)
	}
}

func TestReadinessMiddleware_AllowsProbesWhenDraining(t *testing.T) {
	ReadinessGate.Store(false)
	defer ReadinessGate.Store(true)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	})
	h := ReadinessMiddleware(inner)
	for _, path := range []string{"/live", "/ready", "/health"} {
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Errorf("probe %s should get 200 even when draining, got %d", path, w.Code)
		}
	}
}

func TestChain_Order(t *testing.T) {
	var order []string
	m1 := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			order = append(order, "m1-before")
			next.ServeHTTP(w, r)
			order = append(order, "m1-after")
		})
	}
	m2 := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			order = append(order, "m2-before")
			next.ServeHTTP(w, r)
			order = append(order, "m2-after")
		})
	}
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		order = append(order, "handler")
	})

	h := Chain(inner, m1, m2)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))

	expected := []string{"m1-before", "m2-before", "handler", "m2-after", "m1-after"}
	if len(order) != len(expected) {
		t.Fatalf("expected %d calls, got %d: %v", len(expected), len(order), order)
	}
	for i, v := range expected {
		if order[i] != v {
			t.Errorf("position %d: expected %s, got %s", i, v, order[i])
		}
	}
}
