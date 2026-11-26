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

func newGeminiGateway(upstreamURL string, keys []model.PoolKey) http.Handler {
	return newCrossProtocolGateway("gemini-1.5-pro", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      upstreamURL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, keys)
}

func TestE2E_GeminiNativeFunctionCallRawPassthrough(t *testing.T) {
	assertGeminiNativePartRawPassthrough(t,
		"/v1beta/models/gemini-1.5-pro:generateContent",
		`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"city":"SF"}}}]}]}`,
		"/v1beta/models/gemini-1.5-pro:generateContent",
	)
}

func TestE2E_GeminiNativeFunctionResponseStreamRawPassthrough(t *testing.T) {
	assertGeminiNativePartRawPassthrough(t,
		"/v1beta/models/gemini-1.5-pro:streamGenerateContent",
		`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"get_weather","response":{"temp":65}}}]}]}`,
		"/v1beta/models/gemini-1.5-pro:streamGenerateContent",
	)
}

func TestE2E_GeminiStreamRawPassthroughMirrorsAltSSE(t *testing.T) {
	requestBody := `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"get_weather","response":{"temp":65}}}]}]}`
	cases := []struct {
		name         string
		requestPath  string
		wantRawQuery string
	}{
		{
			name:         "with alt sse",
			requestPath:  "/v1beta/models/gemini-1.5-pro:streamGenerateContent?alt=sse",
			wantRawQuery: "alt=sse",
		},
		{
			name:        "without alt sse",
			requestPath: "/v1beta/models/gemini-1.5-pro:streamGenerateContent",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var upstreamCalls atomic.Int32
			var gotRawQuery string
			up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upstreamCalls.Add(1)
				gotRawQuery = r.URL.RawQuery
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, `data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`+"\n\n")
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
			}))
			defer up.Close()

			gateway := newIPv4TestServer(t, newGeminiGateway(up.URL, []model.PoolKey{
				{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
			}))
			defer gateway.Close()

			resp, err := http.Post(gateway.URL+tc.requestPath, "application/json", strings.NewReader(requestBody))
			if err != nil {
				t.Fatalf("gateway request failed: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			responseBody, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("read response body: %v", err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, responseBody)
			}
			if calls := upstreamCalls.Load(); calls != 1 {
				t.Fatalf("mock upstream calls = %d, want 1", calls)
			}
			if gotRawQuery != tc.wantRawQuery {
				t.Fatalf("upstream raw query=%q, want %q", gotRawQuery, tc.wantRawQuery)
			}
		})
	}
}

func TestE2E_GeminiNativeFileDataRawPassthrough(t *testing.T) {
	assertGeminiNativePartRawPassthrough(t,
		"/v1beta/models/gemini-1.5-pro:generateContent",
		`{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"image/png","fileUri":"gs://bucket/image.png"}}]}]}`,
		"/v1beta/models/gemini-1.5-pro:generateContent",
	)
}

func TestE2E_GeminiRawPassthroughUsesUpstreamModelInURL(t *testing.T) {
	var upstreamCalls atomic.Int32
	var gotPath string
	var gotRawBody []byte
	requestBody := `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"q":"weather"}}}]}]}`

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

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gemini-client", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-upstream",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{
		{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1beta/models/gemini-client:generateContent", "application/json", strings.NewReader(requestBody))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, responseBody)
	}
	if !strings.Contains(string(responseBody), `"candidates"`) {
		t.Fatalf("expected Gemini response payload, got %s", responseBody)
	}
	if calls := upstreamCalls.Load(); calls != 1 {
		t.Fatalf("mock upstream calls = %d, want 1", calls)
	}
	if gotPath != "/v1beta/models/gemini-upstream:generateContent" {
		t.Fatalf("upstream path=%q", gotPath)
	}
	if string(gotRawBody) != requestBody {
		t.Fatalf("Gemini raw path must preserve raw body.\n got: %s\nwant: %s", gotRawBody, requestBody)
	}
}

func TestE2E_GeminiNativePartWithBodyRewriteRejectedBeforeUpstream(t *testing.T) {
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

	requestBody := `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"city":"SF"}}}]}],"generationConfig":{"temperature":0.9}}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gemini-1.5-pro:generateContent", "application/json", strings.NewReader(requestBody))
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
	if calls := upstreamCalls.Load(); calls != 0 {
		t.Fatalf("mock upstream calls = %d, want 0", calls)
	}
}

func assertGeminiNativePartRawPassthrough(t *testing.T, requestPath, requestBody, wantUpstreamPath string) {
	t.Helper()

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
		if strings.Contains(requestPath, "streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`+"\n\n")
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newGeminiGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+requestPath, "application/json", strings.NewReader(requestBody))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, responseBody)
	}
	responseText := string(responseBody)
	if strings.Contains(requestPath, "streamGenerateContent") {
		if !strings.Contains(responseText, `data:`) || !strings.Contains(responseText, `"candidates"`) {
			t.Fatalf("expected Gemini SSE payload, got %s", responseBody)
		}
	} else if !strings.Contains(responseText, `"candidates"`) {
		t.Fatalf("expected Gemini response payload, got %s", responseBody)
	}
	if calls := upstreamCalls.Load(); calls != 1 {
		t.Fatalf("mock upstream calls = %d, want 1", calls)
	}
	if gotPath != wantUpstreamPath {
		t.Fatalf("upstream path=%q, want %q", gotPath, wantUpstreamPath)
	}
	if string(gotRawBody) != requestBody {
		t.Fatalf("Gemini raw path must preserve raw body.\n got: %s\nwant: %s", gotRawBody, requestBody)
	}
}

func TestE2E_GeminiTextInputStillWorks(t *testing.T) {
	var upstreamCalls atomic.Int32
	var gotBody map[string]any
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"index": 0,
					"content": map[string]any{
						"role":  "model",
						"parts": []any{map[string]any{"text": "hello gemini"}},
					},
					"finishReason": "STOP",
				},
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newGeminiGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gemini-1.5-pro:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		responseBody, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, responseBody)
	}
	if calls := upstreamCalls.Load(); calls != 1 {
		t.Fatalf("mock upstream calls = %d, want 1", calls)
	}
	contents, _ := gotBody["contents"].([]any)
	if len(contents) != 1 {
		t.Fatalf("expected one Gemini content, got %+v", gotBody)
	}
	parts, _ := contents[0].(map[string]any)["parts"].([]any)
	if len(parts) != 1 {
		t.Fatalf("expected text part forwarded, got %+v", parts)
	}
	part, ok := parts[0].(map[string]any)
	if !ok || part["text"] != "hi" {
		t.Fatalf("expected text part forwarded, got %+v", parts)
	}
}

// Gemini generateContent / streamGenerateContent E2E coverage.
func TestE2E_GeminiInboundToGemini(t *testing.T) {
	var gotPath string
	var gotAPIKey string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAPIKey = r.Header.Get("x-goog-api-key")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"index": 0,
					"content": map[string]any{
						"role":  "model",
						"parts": []any{map[string]any{"text": "hello gemini"}},
					},
					"finishReason": "STOP",
				},
			},
			"usageMetadata": map[string]int{"promptTokenCount": 5, "candidatesTokenCount": 7, "totalTokenCount": 12},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newGeminiGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gemini-1.5-pro:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1beta/models/gemini-1.5-pro:generateContent" {
		t.Fatalf("expected Gemini generateContent path, got %q", gotPath)
	}
	if gotAPIKey != "gemini-secret" {
		t.Fatalf("expected Gemini API key header, got %q", gotAPIKey)
	}
	contents, _ := gotBody["contents"].([]any)
	if len(contents) != 1 {
		t.Fatalf("expected Gemini contents request, got %+v", gotBody)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	candidates, _ := payload["candidates"].([]any)
	if len(candidates) != 1 {
		t.Fatalf("expected Gemini candidates response, got %+v", payload)
	}
}

func TestE2E_GeminiInboundFunctionCall(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"index": 0,
					"content": map[string]any{
						"role": "model",
						"parts": []any{
							map[string]any{
								"functionCall": map[string]any{
									"name": "get_weather",
									"args": map[string]any{"location": "Tokyo"},
								},
							},
						},
					},
					"finishReason": "STOP",
				},
			},
			"usageMetadata": map[string]int{"promptTokenCount": 4, "candidatesTokenCount": 3, "totalTokenCount": 7},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newGeminiGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"weather?"}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gemini-1.5-pro:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	candidates := payload["candidates"].([]any)
	candidate := candidates[0].(map[string]any)
	if candidate["finishReason"] != "STOP" {
		t.Fatalf("expected finishReason STOP, got %+v", candidate["finishReason"])
	}
	parts := candidate["content"].(map[string]any)["parts"].([]any)
	functionCall := parts[0].(map[string]any)["functionCall"].(map[string]any)
	if functionCall["name"] != "get_weather" {
		t.Fatalf("expected functionCall get_weather, got %+v", functionCall)
	}
}

// Gemini inbound 流式 tool call —— Gemini 上游在 streamGenerateContent 中
// 把 functionCall 当作一个 part 一次性吐出（而非拆 partial JSON），网关原样
// 透传给 Gemini 客户端。
func TestE2E_GeminiInboundStreamingTools(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, `data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"location":"Tokyo"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":3,"totalTokenCount":7}}`+"\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newGeminiGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"weather?"}]}],"tools":[{"functionDeclarations":[{"name":"get_weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gemini-1.5-pro:streamGenerateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	if !strings.Contains(bodyText, `"functionCall"`) {
		t.Fatalf("expected functionCall in streamed Gemini chunks, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `"name":"get_weather"`) {
		t.Fatalf("expected tool name in streamed Gemini chunks, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `"finishReason":"STOP"`) {
		t.Fatalf("expected STOP finishReason in stream, got %q", bodyText)
	}
}

// Gemini inbound JSON mode — task #95 透传 responseMimeType + responseSchema
// 到 generationConfig；上游按 schema 返回 JSON，网关 wire 不动。
func TestE2E_GeminiInboundJSONMode(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"index": 0,
					"content": map[string]any{
						"role":  "model",
						"parts": []any{map[string]any{"text": `{"city":"Tokyo","temp":22}`}},
					},
					"finishReason": "STOP",
				},
			},
			"usageMetadata": map[string]int{"promptTokenCount": 4, "candidatesTokenCount": 8, "totalTokenCount": 12},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newGeminiGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"weather Tokyo"}]}],"generationConfig":{"responseMimeType":"application/json","responseSchema":{"type":"object","properties":{"city":{"type":"string"},"temp":{"type":"integer"}}}}}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gemini-1.5-pro:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	gen, _ := gotBody["generationConfig"].(map[string]any)
	if gen == nil {
		t.Fatalf("expected generationConfig forwarded, got %+v", gotBody)
	}
	if gen["responseMimeType"] != "application/json" {
		t.Fatalf("expected responseMimeType=application/json, got %v", gen["responseMimeType"])
	}
	schema, _ := gen["responseSchema"].(map[string]any)
	if schema == nil || schema["type"] != "object" {
		t.Fatalf("expected responseSchema forwarded, got %+v", gen["responseSchema"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	candidates, _ := payload["candidates"].([]any)
	if len(candidates) == 0 {
		t.Fatalf("expected response candidates, got %+v", payload)
	}
	parts := candidates[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
	text, _ := parts[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `"city":"Tokyo"`) {
		t.Fatalf("expected JSON-shaped output, got %q", text)
	}
}

// Gemini inbound vision — multimodal 请求带 inlineData（base64 图）+ text，
// 网关原样透传给 Gemini 上游，上游基于图片回答。
func TestE2E_GeminiInboundVision(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"index": 0,
					"content": map[string]any{
						"role":  "model",
						"parts": []any{map[string]any{"text": "a small red apple"}},
					},
					"finishReason": "STOP",
				},
			},
			"usageMetadata": map[string]int{"promptTokenCount": 50, "candidatesTokenCount": 5, "totalTokenCount": 55},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newGeminiGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	// 1×1 透明 png 的最小 base64
	body := `{"contents":[{"role":"user","parts":[{"text":"what is in this image?"},{"inlineData":{"mimeType":"image/png","data":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkAAIAAAoAAv/lxKUAAAAASUVORK5CYII="}}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gemini-1.5-pro:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	contents := gotBody["contents"].([]any)
	if len(contents) != 1 {
		t.Fatalf("expected 1 content, got %+v", contents)
	}
	parts, _ := contents[0].(map[string]any)["parts"].([]any)
	if len(parts) != 2 {
		t.Fatalf("expected 2 parts (text+inlineData), got %+v", parts)
	}
	// 第二个 part 必须是 inlineData 透传过去
	inline, ok := parts[1].(map[string]any)["inlineData"].(map[string]any)
	if !ok {
		t.Fatalf("expected inlineData part forwarded, got %+v", parts[1])
	}
	if inline["mimeType"] != "image/png" {
		t.Fatalf("expected mimeType=image/png, got %v", inline["mimeType"])
	}
	if data, _ := inline["data"].(string); !strings.HasPrefix(data, "iVBORw0KGgo") {
		t.Fatalf("expected base64 image data forwarded, got %q", data)
	}
}

func TestE2E_GeminiInboundStreaming(t *testing.T) {
	var gotPath string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello\"}]}}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\" world\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":4,\"candidatesTokenCount\":3,\"totalTokenCount\":7}}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newGeminiGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gemini-1.5-pro:streamGenerateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if gotPath != "/v1beta/models/gemini-1.5-pro:streamGenerateContent" {
		t.Fatalf("expected Gemini streamGenerateContent path, got %q", gotPath)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	if !strings.Contains(bodyText, "\"text\":\"hello\"") {
		t.Fatalf("expected first streamed Gemini chunk, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "\"finishReason\":\"STOP\"") {
		t.Fatalf("expected final streamed Gemini finishReason, got %q", bodyText)
	}
}
