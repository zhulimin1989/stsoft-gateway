package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/model"
)

// ============================================================
// G6 ingress raw-first — commit D regression locks (design §3 Phase G).
// Behavior matrix pinned here:
//
//   mode=legacy_reject (default): executableCode part → decode-time 400
//     unsupported_gemini_part, byte-compatible with pre-commit-D.
//   mode=shadow: identical 400 (divergence metric asserted at decoder
//     unit level).
//   mode=raw_first:
//     gemini same-wire binding → 200, upstream receives the client bytes
//       verbatim (existing gemini_raw_passthrough).
//     no raw path (body rewrite forces re-encoding) → 400 with the
//       EXISTING post-planner code gemini_native_parts_require_passthrough
//       (the fold into GeminiNativeParts is the whole mechanism — no new
//       transport reject point).
// ============================================================

const rawFirstGeminiEnv = "GATEWAY_INGRESS_RAWFIRST_GEMINI"

const rawFirstGeminiE2EBody = `{"contents":[{"role":"user","parts":[{"text":"run it"}]},{"role":"model","parts":[{"executableCode":{"language":"PYTHON","code":"print(1)"}}]}]}`

// rawFirstGeminiErrorEnvelope mirrors the Gemini-dialect error rendering
// the responder emits for gemini inbound requests: numeric HTTP code,
// google.rpc status string, and the gateway code/type tucked into
// DebugInfo details metadata.
type rawFirstGeminiErrorEnvelope struct {
	Error struct {
		Code    int    `json:"code"`
		Status  string `json:"status"`
		Message string `json:"message"`
		Details []struct {
			Metadata map[string]string `json:"metadata"`
		} `json:"details"`
	} `json:"error"`
}

func postRawFirstGemini(t *testing.T, gatewayURL string) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Post(gatewayURL+"/v1beta/models/gemini-1.5-pro:generateContent",
		"application/json", strings.NewReader(rawFirstGeminiE2EBody))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp, body
}

func assertRawFirstGeminiLegacyRejectBody(t *testing.T, body []byte) {
	t.Helper()
	var envelope rawFirstGeminiErrorEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode error envelope: %v body=%s", err, body)
	}
	if envelope.Error.Code != http.StatusBadRequest {
		t.Fatalf("error.code=%d, want 400; body=%s", envelope.Error.Code, body)
	}
	if envelope.Error.Status != "INVALID_ARGUMENT" {
		t.Fatalf("error.status=%q, want INVALID_ARGUMENT; body=%s", envelope.Error.Status, body)
	}
	foundGatewayCode := false
	for _, d := range envelope.Error.Details {
		if d.Metadata["gateway_code"] == "unsupported_gemini_part" {
			foundGatewayCode = true
		}
	}
	if !foundGatewayCode {
		t.Fatalf("details metadata must carry gateway_code=unsupported_gemini_part; body=%s", body)
	}
	wantMsg := `unsupported_gemini_part: Gemini part executableCode is not yet modeled by the gateway`
	if !strings.Contains(envelope.Error.Message, wantMsg) {
		t.Fatalf("error.message drifted:\n got: %q\nwant substring: %q", envelope.Error.Message, wantMsg)
	}
}

func rawFirstGeminiRejectMatrixCase(t *testing.T, mode string) {
	t.Helper()
	t.Setenv(rawFirstGeminiEnv, mode)
	var upstreamCalls atomic.Int32
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[]}`)
	}))
	defer up.Close()
	gateway := newIPv4TestServer(t, newGeminiGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	resp, body := postRawFirstGemini(t, gateway.URL)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("mode=%q status=%d, want 400; body=%s", mode, resp.StatusCode, body)
	}
	assertRawFirstGeminiLegacyRejectBody(t, body)
	if calls := upstreamCalls.Load(); calls != 0 {
		t.Fatalf("upstream must never be contacted on decode reject, got %d calls", calls)
	}
}

// Lock ①: default mode (env unset) — decode-time 400 with the exact
// legacy error surface, upstream untouched.
func TestE2E_RawFirstGemini_DefaultLegacyReject_ExecutableCode400(t *testing.T) {
	rawFirstGeminiRejectMatrixCase(t, "")
}

// Lock ④: shadow mode behavior == legacy byte-for-byte.
func TestE2E_RawFirstGemini_ShadowMode_ExecutableCode400(t *testing.T) {
	rawFirstGeminiRejectMatrixCase(t, "shadow")
}

// Lock ②a: raw_first + gemini same-wire binding — 200 and the upstream
// receives the client's bytes verbatim (existing gemini_raw_passthrough).
func TestE2E_RawFirstGemini_SameWire_ExecutableCodePassesThroughVerbatim(t *testing.T) {
	t.Setenv(rawFirstGeminiEnv, "raw_first")
	var upstreamCalls atomic.Int32
	var gotPath string
	var gotRawBody []byte
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		gotPath = r.URL.Path
		var err error
		gotRawBody, err = io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read upstream body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
	}))
	defer up.Close()
	gateway := newIPv4TestServer(t, newGeminiGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	resp, body := postRawFirstGemini(t, gateway.URL)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200; body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"candidates"`) {
		t.Fatalf("expected Gemini response payload, got %s", body)
	}
	if calls := upstreamCalls.Load(); calls != 1 {
		t.Fatalf("upstream calls=%d, want 1", calls)
	}
	if gotPath != "/v1beta/models/gemini-1.5-pro:generateContent" {
		t.Fatalf("upstream path=%q, want /v1beta/models/gemini-1.5-pro:generateContent", gotPath)
	}
	if string(gotRawBody) != rawFirstGeminiE2EBody {
		t.Fatalf("upstream body must be byte-identical to client body:\n got: %s\nwant: %s", gotRawBody, rawFirstGeminiE2EBody)
	}
}

// Lock ②b: raw_first + no raw path — a request-param-policy body rewrite
// disqualifies raw passthrough, so the EXISTING transport post-planner
// reject fires with the established code
// (gemini_native_parts_require_passthrough), before any upstream contact.
// Mirrors TestE2E_GeminiNativePartWithBodyRewriteRejectedBeforeUpstream,
// which pins the same behavior for the always-marked functionCall part.
func TestE2E_RawFirstGemini_NoRawPath_ExecutableCodePostPlannerReject(t *testing.T) {
	t.Setenv(rawFirstGeminiEnv, "raw_first")
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")

	var upstreamCalls atomic.Int32
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"candidates":[]}`))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gemini-1.5-pro", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
		RequestParamPolicy: map[string]capabilityprofile.RequestParamPolicy{
			"temperature": {
				Category:         capabilityprofile.ParamPolicyCategorySampling,
				UpstreamBehavior: capabilityprofile.ParamPolicyUpstreamFixed,
				FixedValue:       "0.2",
				OnEqual:          capabilityprofile.ParamPolicyActionOmit,
				OnMismatch:       capabilityprofile.ParamPolicyActionOmitWithWarning,
			},
		},
	}, []model.PoolKey{
		{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	requestBody := `{"contents":[{"role":"model","parts":[{"executableCode":{"language":"PYTHON","code":"print(1)"}}]}],"generationConfig":{"temperature":0.9}}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gemini-1.5-pro:generateContent",
		"application/json", strings.NewReader(requestBody))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d body=%s", resp.StatusCode, responseBody)
	}
	if !strings.Contains(string(responseBody), "gemini_native_parts_require_passthrough") {
		t.Fatalf("expected gemini_native_parts_require_passthrough body, got %s", responseBody)
	}
	if !strings.Contains(string(responseBody), "executableCode") {
		t.Fatalf("reject should name the folded part type, got %s", responseBody)
	}
	if calls := upstreamCalls.Load(); calls != 0 {
		t.Fatalf("mock upstream calls = %d, want 0", calls)
	}
}

// Default-mode e2e sanity: a fully-mapped request behaves identically in
// all three modes (the switch only ever touches unmodeled part fields).
func TestE2E_RawFirstGemini_MappedInput_AllModesIdentical(t *testing.T) {
	for _, mode := range []string{"", "shadow", "raw_first"} {
		t.Run("mode="+mode, func(t *testing.T) {
			t.Setenv(rawFirstGeminiEnv, mode)
			var upstreamCalls atomic.Int32
			var gotRawBody []byte
			up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upstreamCalls.Add(1)
				var err error
				gotRawBody, err = io.ReadAll(r.Body)
				if err != nil {
					t.Fatalf("read upstream body: %v", err)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
			}))
			defer up.Close()
			gateway := newIPv4TestServer(t, newGeminiGateway(up.URL, []model.PoolKey{
				{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
			}))
			defer gateway.Close()

			body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
			resp, err := http.Post(gateway.URL+"/v1beta/models/gemini-1.5-pro:generateContent",
				"application/json", strings.NewReader(body))
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			respBody, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d, want 200; body=%s", resp.StatusCode, respBody)
			}
			if string(gotRawBody) != body {
				t.Fatalf("upstream body mismatch: got %s want %s", gotRawBody, body)
			}
		})
	}
}
