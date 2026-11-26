package ingress

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
)

type errorEnvelope struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    string `json:"code"`
	} `json:"error"`
}

// Audit #66/#77/#92: every inbound protocol must produce a sane error
// envelope on the two most basic failure paths — decode failure (invalid
// JSON body) and pre-auth rejection (no API key). Before this test the
// only fully-pinned cell was OpenAI chat. Anthropic / Gemini / Responses
// could silently drift to OpenAI-shaped envelopes (or worse) and no
// test would catch it.
//
// Shape contract per protocol (from internal/response/protocol_error.go):
//   - OpenAI chat / Responses: {"error":{"message","type","code"}}
//     wantType is a string from OpenAI's canonical 5 (invalid_request_error,
//     authentication_error, permission_error, rate_limit_error, server_error)
//   - Anthropic: {"type":"error","error":{"type","code","message"},"request_id"?}
//     type is mapped via mapAnthropicErrorType — HTTP-status-driven, NOT
//     the gateway's internal canonical name (e.g. 400 → invalid_request_error,
//     401 → authentication_error, 500 → api_error)
//   - Gemini: {"error":{"code":<int>,"message","status":"<ENUM>","details":[
//     {"@type":"type.googleapis.com/google.rpc.DebugInfo","metadata":{
//     "gateway_code","gateway_type"}}]}}
//     code is the numeric HTTP status; status follows google.rpc; gateway's
//     canonical code lives in details[0].metadata.gateway_code.
func TestContracts_ErrorShapeUnified(t *testing.T) {
	chain := auth.NewChain()
	chain.Register(&rejectChecker{})
	srv := NewServer(testConfig(), &mockDispatcher{}, chain)
	handler := srv.Handler()

	invalidJSONBody := "{invalid}"
	emptyAuthBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	anthropicBody := `{"model":"claude-3-5-sonnet","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
	geminiBody := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	responsesBody := `{"model":"gpt-4o","input":"hi"}`

	type assertion struct {
		// OpenAI-flat (Chat / Responses) AND Anthropic both surface
		// strings in error.type / error.code; the difference is the
		// Anthropic outer envelope adds top-level type:"error" + the
		// error type is HTTP-status-driven instead of gateway-canonical.
		shape      string // "openai_flat" | "anthropic" | "gemini"
		httpStatus int
		// For openai_flat / anthropic
		wantErrType string
		wantErrCode string
		// For gemini
		wantGeminiStatus      string // INVALID_ARGUMENT / UNAUTHENTICATED / ...
		wantGeminiGatewayCode string // gateway internal code in details metadata
	}

	tests := []struct {
		name string
		path string
		body string
		want assertion
	}{
		// --- OpenAI Chat (existing baseline; keep) ---
		{
			name: "chat invalid_json",
			path: "/v1/chat/completions",
			body: invalidJSONBody,
			want: assertion{shape: "openai_flat", httpStatus: 400, wantErrType: "invalid_request_error", wantErrCode: "invalid_request"},
		},
		{
			name: "chat auth_reject",
			path: "/v1/chat/completions",
			body: emptyAuthBody,
			want: assertion{shape: "openai_flat", httpStatus: 401, wantErrType: "authentication_error", wantErrCode: "missing_api_key"},
		},

		// --- /v1/responses (gateway routes through OpenAI-flat writer) ---
		{
			name: "responses invalid_json",
			path: "/v1/responses",
			body: invalidJSONBody,
			want: assertion{shape: "openai_flat", httpStatus: 400, wantErrType: "invalid_request_error", wantErrCode: "invalid_request"},
		},
		{
			name: "responses auth_reject",
			path: "/v1/responses",
			body: responsesBody,
			want: assertion{shape: "openai_flat", httpStatus: 401, wantErrType: "authentication_error", wantErrCode: "missing_api_key"},
		},

		// --- Anthropic /v1/messages (writeAnthropicError) ---
		// Note Anthropic's type mapping is HTTP-status-driven:
		// 400 → invalid_request_error, 401 → authentication_error.
		{
			name: "anthropic invalid_json",
			path: "/v1/messages",
			body: invalidJSONBody,
			want: assertion{shape: "anthropic", httpStatus: 400, wantErrType: "invalid_request_error", wantErrCode: "invalid_request"},
		},
		{
			name: "anthropic auth_reject",
			path: "/v1/messages",
			body: anthropicBody,
			want: assertion{shape: "anthropic", httpStatus: 401, wantErrType: "authentication_error", wantErrCode: "missing_api_key"},
		},

		// --- Gemini /v1beta/models/.../generateContent (writeGeminiError) ---
		// google.rpc.Status shape: error.code is the int HTTP status,
		// error.status is the enum, gateway code lives in details metadata.
		{
			name: "gemini invalid_json",
			path: "/v1beta/models/gemini-1.5-pro:generateContent",
			body: invalidJSONBody,
			want: assertion{shape: "gemini", httpStatus: 400, wantGeminiStatus: "INVALID_ARGUMENT", wantGeminiGatewayCode: "invalid_request"},
		},
		{
			name: "gemini auth_reject",
			path: "/v1beta/models/gemini-1.5-pro:generateContent",
			body: geminiBody,
			want: assertion{shape: "gemini", httpStatus: 401, wantGeminiStatus: "UNAUTHENTICATED", wantGeminiGatewayCode: "missing_api_key"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, jsonRequest(http.MethodPost, tt.path, tt.body))

			if w.Code != tt.want.httpStatus {
				t.Fatalf("status: want %d, got %d body=%s", tt.want.httpStatus, w.Code, w.Body.String())
			}
			if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
				t.Fatalf("Content-Type: want JSON, got %q", ct)
			}
			if w.Header().Get("X-Request-ID") == "" {
				t.Fatal("X-Request-ID header must be set on every error path")
			}

			switch tt.want.shape {
			case "openai_flat":
				assertOpenAIFlatEnvelope(t, w.Body.Bytes(), tt.want.wantErrType, tt.want.wantErrCode)
			case "anthropic":
				assertAnthropicEnvelope(t, w.Body.Bytes(), tt.want.wantErrType, tt.want.wantErrCode)
			case "gemini":
				assertGeminiEnvelope(t, w.Body.Bytes(), tt.want.httpStatus, tt.want.wantGeminiStatus, tt.want.wantGeminiGatewayCode)
			}
		})
	}
}

func assertOpenAIFlatEnvelope(t *testing.T, body []byte, wantType, wantCode string) {
	t.Helper()
	var env errorEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("openai_flat: decode envelope: %v\nbody=%s", err, body)
	}
	if env.Error.Message == "" {
		t.Errorf("openai_flat: error.message must not be empty, body=%s", body)
	}
	if env.Error.Type != wantType {
		t.Errorf("openai_flat: error.type=%q, want %q", env.Error.Type, wantType)
	}
	if env.Error.Code != wantCode {
		t.Errorf("openai_flat: error.code=%q, want %q", env.Error.Code, wantCode)
	}
}

func assertAnthropicEnvelope(t *testing.T, body []byte, wantType, wantCode string) {
	t.Helper()
	var payload struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
		Error     struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("anthropic: decode envelope: %v\nbody=%s", err, body)
	}
	if payload.Type != "error" {
		t.Errorf("anthropic: outer type=%q, want \"error\"", payload.Type)
	}
	if payload.Error.Message == "" {
		t.Errorf("anthropic: error.message must not be empty, body=%s", body)
	}
	if payload.Error.Type != wantType {
		t.Errorf("anthropic: error.type=%q, want %q (HTTP-status-driven mapping in mapAnthropicErrorType)", payload.Error.Type, wantType)
	}
	if payload.Error.Code != wantCode {
		t.Errorf("anthropic: error.code=%q, want %q", payload.Error.Code, wantCode)
	}
}

func assertGeminiEnvelope(t *testing.T, body []byte, wantHTTP int, wantStatus, wantGatewayCode string) {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("gemini: decode envelope: %v\nbody=%s", err, body)
	}
	errObj, ok := payload["error"].(map[string]any)
	if !ok {
		t.Fatalf("gemini: error object missing, body=%s", body)
	}
	codeFloat, _ := errObj["code"].(float64)
	if int(codeFloat) != wantHTTP {
		t.Errorf("gemini: error.code=%v, want numeric %d", errObj["code"], wantHTTP)
	}
	if msg, _ := errObj["message"].(string); msg == "" {
		t.Errorf("gemini: error.message must not be empty, body=%s", body)
	}
	if status, _ := errObj["status"].(string); status != wantStatus {
		t.Errorf("gemini: error.status=%q, want %q", status, wantStatus)
	}
	details, _ := errObj["details"].([]any)
	if len(details) == 0 {
		t.Fatalf("gemini: error.details required (carries gateway_code), body=%s", body)
	}
	d0, _ := details[0].(map[string]any)
	if d0["@type"] != "type.googleapis.com/google.rpc.DebugInfo" {
		t.Errorf("gemini: details[0].@type=%q, want type.googleapis.com/google.rpc.DebugInfo", d0["@type"])
	}
	meta, _ := d0["metadata"].(map[string]any)
	if meta["gateway_code"] != wantGatewayCode {
		t.Errorf("gemini: details[0].metadata.gateway_code=%q, want %q", meta["gateway_code"], wantGatewayCode)
	}
}

func TestContracts_RequestBodyTooLarge(t *testing.T) {
	cfg := testConfig()
	cfg.Limits.MaxBodySize = 16

	srv := NewServer(cfg, &mockDispatcher{}, nil)
	handler := srv.Handler()

	tests := []struct {
		name string
		path string
		body string
	}{
		{
			name: "openai chat",
			path: "/v1/chat/completions",
			body: strings.Repeat("a", 64),
		},
		{
			name: "responses",
			path: "/v1/responses",
			body: strings.Repeat("r", 64),
		},
		{
			name: "anthropic messages",
			path: "/v1/messages",
			body: strings.Repeat("b", 64),
		},
		{
			name: "gemini generate",
			path: "/v1beta/models/gemini-1.5-pro:generateContent",
			body: strings.Repeat("c", 64),
		},
		{
			name: "embeddings",
			path: "/v1/embeddings",
			body: strings.Repeat("d", 64),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := jsonRequest(http.MethodPost, tt.path, tt.body)
			req.ContentLength = int64(len(tt.body))
			handler.ServeHTTP(w, req)

			if w.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("expected 413, got %d", w.Code)
			}

			// Gemini follows google.rpc.Status: code is numeric HTTP
			// status, gateway's string code lives under details.metadata.
			// The unified errorEnvelope shape (string code) only fits
			// the OpenAI / Anthropic / Responses paths.
			if strings.HasPrefix(tt.path, "/v1beta/") {
				var payload map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
					t.Fatalf("unmarshal gemini error envelope: %v", err)
				}
				errObj, _ := payload["error"].(map[string]any)
				code, _ := errObj["code"].(float64)
				if int(code) != http.StatusRequestEntityTooLarge {
					t.Fatalf("expected numeric code 413, got %v (%T)", errObj["code"], errObj["code"])
				}
				details, _ := errObj["details"].([]any)
				if len(details) == 0 {
					t.Fatalf("expected gateway_code in details metadata, got %+v", errObj)
				}
				d0, _ := details[0].(map[string]any)
				meta, _ := d0["metadata"].(map[string]any)
				if meta["gateway_code"] != "payload_too_large" {
					t.Fatalf("expected gateway_code=payload_too_large, got %v", meta["gateway_code"])
				}
				return
			}

			var env errorEnvelope
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatalf("unmarshal error envelope: %v", err)
			}
			if env.Error.Code != "payload_too_large" {
				t.Fatalf("expected payload_too_large, got %q", env.Error.Code)
			}
			if env.Error.Type != "invalid_request_error" {
				t.Fatalf("expected invalid_request_error, got %q", env.Error.Type)
			}
		})
	}
}

func TestHandler_ResponsesModeHeader_StrictMode_Returns400(t *testing.T) {
	t.Setenv("GATEWAY_RESPONSES_MODE_HEADER_STRICT", "true")

	srv := NewServer(testConfig(), &mockDispatcher{}, nil)
	handler := srv.Handler()

	req := jsonRequest(http.MethodPost, "/v1/responses", `{"model":"gpt-4o","input":"hi"}`)
	req.Header.Set("X-Gateway-Responses-Mode", "native")

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: want 400, got %d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("Content-Type: want JSON, got %q", ct)
	}
	if w.Header().Get("X-Request-ID") == "" {
		t.Fatal("X-Request-ID header must be set on retired-header rejection")
	}
	assertOpenAIFlatEnvelope(
		t,
		w.Body.Bytes(),
		"invalid_request_error",
		"responses_mode_header_retired",
	)
}

func TestHandler_AllInboundProtocols_RejectProviderPrefixedModel(t *testing.T) {
	srv := NewServer(testConfig(), &mockDispatcher{}, nil)
	handler := srv.Handler()

	tests := []struct {
		name      string
		path      string
		body      string
		wantShape string
	}{
		{
			name:      "openai chat",
			path:      "/v1/chat/completions",
			body:      `{"model":"openai/gpt-4o","messages":[{"role":"user","content":"hi"}]}`,
			wantShape: "openai_flat",
		},
		{
			name:      "responses",
			path:      "/v1/responses",
			body:      `{"model":"openai/gpt-4o","input":"hi"}`,
			wantShape: "openai_flat",
		},
		{
			name:      "embeddings",
			path:      "/v1/embeddings",
			body:      `{"model":"openai/text-embedding-3-small","input":"hi"}`,
			wantShape: "openai_flat",
		},
		{
			name:      "anthropic messages",
			path:      "/v1/messages",
			body:      `{"model":"anthropic/claude-3-5-sonnet","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
			wantShape: "anthropic",
		},
		{
			name:      "anthropic count_tokens",
			path:      "/v1/messages/count_tokens",
			body:      `{"model":"anthropic/claude-3-5-sonnet","messages":[{"role":"user","content":"hi"}]}`,
			wantShape: "anthropic",
		},
		{
			name:      "rerank",
			path:      "/v1/rerank",
			body:      `{"model":"cohere/rerank-v3.5","query":"hi","documents":["a"]}`,
			wantShape: "openai_flat",
		},
		{
			name:      "glm chat",
			path:      "/api/paas/v4/chat/completions",
			body:      `{"model":"zhipu/glm-4","messages":[{"role":"user","content":"hi"}]}`,
			wantShape: "openai_flat",
		},
		{
			name:      "glm coding",
			path:      "/api/coding/paas/v4/chat/completions",
			body:      `{"model":"zhipu/glm-4","messages":[{"role":"user","content":"hi"}]}`,
			wantShape: "openai_flat",
		},
		{
			name:      "glm embeddings",
			path:      "/api/paas/v4/embeddings",
			body:      `{"model":"zhipu/embedding-3","input":"hi"}`,
			wantShape: "openai_flat",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, jsonRequest(http.MethodPost, tt.path, tt.body))

			if w.Code != http.StatusBadRequest {
				t.Fatalf("status: want 400, got %d body=%s", w.Code, w.Body.String())
			}
			if w.Header().Get("X-Request-ID") == "" {
				t.Fatal("X-Request-ID header must be set on model-format rejection")
			}

			switch tt.wantShape {
			case "anthropic":
				assertAnthropicEnvelope(t, w.Body.Bytes(), "invalid_request_error", "invalid_model_format")
			default:
				assertOpenAIFlatEnvelope(t, w.Body.Bytes(), "invalid_request_error", "invalid_model_format")
			}
		})
	}
}

func jsonRequest(method, path, body string) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}
