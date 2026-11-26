package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/auth/keyhash"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func crossProtocolAdapters() *upstream.AdapterRegistry {
	reg := upstream.NewAdapterRegistry()
	openai := chat.NewOpenAI()
	reg.RegisterRequest("openai", openai)
	reg.RegisterResponse("openai", openai)
	openaiResponses := chat.NewOpenAIResponses()
	reg.RegisterRequest("openai_responses", openaiResponses)
	reg.RegisterResponse("openai_responses", openaiResponses)
	anthropic := chat.NewAnthropic()
	reg.RegisterRequest("anthropic", anthropic)
	reg.RegisterResponse("anthropic", anthropic)
	gemini := chat.NewGemini()
	reg.RegisterRequest("gemini", gemini)
	reg.RegisterResponse("gemini", gemini)
	return reg
}

func crossProtocolFormatters() *respkg.FormatterRegistry {
	reg := respkg.NewFormatterRegistry()
	reg.Register(model.ResponseContractChatCompletions, respkg.NewOpenAIFormatter())
	reg.Register(model.ResponseContractResponses, respkg.NewResponsesFormatter())
	reg.Register(model.ResponseContractAnthropic, respkg.NewAnthropicFormatter())
	reg.Register(model.ResponseContractGemini, respkg.NewGeminiFormatter())
	return reg
}

func skipUnwhitelistedCrossProtocolSuccess(t *testing.T) {
	t.Helper()
	t.Skip("obsolete default cross-protocol success path; explicit bridge whitelist now fails this direction closed")
}

func newCrossProtocolGateway(modelID string, route model.ModelRoute, keys []model.PoolKey) http.Handler {
	return newCrossProtocolGatewayWithChain(modelID, route, keys, nil)
}

// newCrossProtocolGatewayWithChain wires a real auth.Chain into the
// cross-protocol gateway helper. Existing happy-path tests still call
// newCrossProtocolGateway (with chain=nil) — this variant exists for
// failure-path tests that need to exercise the actual auth.Chain →
// ingress decode → dispatcher pipeline (audit #97 — the bypass that
// makes cross-protocol E2Es silently skip auth/security).
//
// Pass a non-nil chain (typically built with auth.NewChain() + custom
// Checker fixtures) to assert auth rejection envelopes, rate limit
// behavior, abuse-detector wiring, etc. against the real protocol
// routing tables.
func newCrossProtocolGatewayWithChain(modelID string, route model.ModelRoute, keys []model.PoolKey, chain *auth.Chain) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel(modelID, []model.ModelRoute{defaultRouteCapsIfEmpty(route)})

	pool := model.NewKeyPool()
	pool.SetProviderKeys(route.ProviderID, keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	autoAuthorize := false
	if chain == nil {
		policy := e2eHighLossProductPolicy()
		planner.SetProductRouteIndex(e2eProtocolStrategyProductRouteIndex(policy))
		chain = e2eProtocolStrategyAuthChain(policy.ProductID)
		autoAuthorize = true
	}
	gates := providerctl.NewGateChain()
	adapters := crossProtocolAdapters()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, crossProtocolFormatters())

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, chain)
	handler := srv.Handler()
	if autoAuthorize {
		return e2eProtocolStrategyAuthorizeHandler(handler)
	}
	return handler
}

// Audit #97 enabling-fix: cross-protocol E2E base must be able to host
// a real auth.Chain. Until now newCrossProtocolGateway hardcoded chain=nil,
// so the entire compat matrix proved nothing about auth/security wiring
// on cross-protocol surfaces — a regression in auth.Chain ordering /
// extractor / hash drift would never be caught by the matrix.
//
// This test demonstrates the new newCrossProtocolGatewayWithChain helper
// by exercising RevokedKeysChecker rejection on a cross-protocol path
// (OpenAI inbound → Anthropic upstream). It both:
//   - Provides drop-in coverage of #97's core concern (matrix that
//     actually runs auth checks).
//   - Establishes the pattern future fix-ups (#43 /v1/models, #52 zhipu
//     native, #58 gemini native, #62 cross-protocol, #78 anthropic
//     native, #93 gemini E2E auth) can copy verbatim — they all become
//     drop-in WithChain variants.
func TestE2E_CrossProtocol_AuthChain_RejectsRevokedKey(t *testing.T) {
	const (
		secret       = "test-cross-proto-hmac"
		revokedToken = "tk-cross-proto-revoked"
	)

	// Upstream that would happily return 200 if reached — proves the
	// chain rejected BEFORE dispatch.
	var upstreamCalls int
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"x"}`))
	}))
	defer up.Close()

	// Real auth.Chain with RevokedKeysChecker pre-seeded.
	checker := auth.NewRevokedKeysChecker(secret)
	checker.UpdateRevokedSet([]string{keyhash.Compute(revokedToken, secret)})
	chain := auth.NewChain()
	chain.Register(checker)

	gateway := newIPv4TestServer(t, newCrossProtocolGatewayWithChain("gpt-4o", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}, chain))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+revokedToken)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token via cross-protocol path must 401; got %d", resp.StatusCode)
	}
	if upstreamCalls != 0 {
		t.Errorf("upstream MUST NOT be reached on chain reject; got %d calls", upstreamCalls)
	}
	var env struct {
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&env)
	if env.Error.Code != "key_revoked" {
		t.Errorf("error.code: got %q want %q", env.Error.Code, "key_revoked")
	}
	if env.Error.Type != "authentication_error" {
		t.Errorf("error.type: got %q want %q", env.Error.Type, "authentication_error")
	}
}

func TestE2E_CrossProtocol_Error_OpenAIInboundToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    "overloaded_error",
				"message": "anthropic overloaded",
			},
			"request_id": "anth-upstream-1",
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	errObj, _ := payload["error"].(map[string]any)
	if errObj["type"] != "server_error" {
		t.Fatalf("expected OpenAI error.type=server_error, got %+v", errObj)
	}
	if errObj["code"] != "upstream_unavailable" {
		t.Fatalf("expected OpenAI error.code=upstream_unavailable, got %+v", errObj)
	}
}

func TestE2E_CrossProtocol_Error_AnthropicInboundToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"code":    429,
				"message": "quota exceeded",
				"status":  "RESOURCE_EXHAUSTED",
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["type"] != "error" {
		t.Fatalf("expected top-level anthropic type=error, got %+v", payload)
	}
	errObj, _ := payload["error"].(map[string]any)
	if errObj["type"] != "rate_limit_error" {
		t.Fatalf("expected Anthropic error.type=rate_limit_error, got %+v", errObj)
	}
	if errObj["code"] != "rpm_exceeded" {
		t.Fatalf("expected Anthropic error.code=rpm_exceeded, got %+v", errObj)
	}
}

func TestE2E_CrossProtocol_Error_GeminiInboundToOpenAICompatUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{
				"message": "model is required",
				"type":    "invalid_request_error",
				"code":    "missing_required_parameter",
				"param":   "model",
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gpt-4o:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	errObj, _ := payload["error"].(map[string]any)
	code, ok := errObj["code"].(float64)
	if !ok || int(code) != http.StatusBadRequest {
		t.Fatalf("expected Gemini numeric error.code=400, got %+v", errObj)
	}
	if errObj["status"] != "INVALID_ARGUMENT" {
		t.Fatalf("expected Gemini error.status=INVALID_ARGUMENT, got %+v", errObj)
	}
	details, _ := errObj["details"].([]any)
	if len(details) == 0 {
		t.Fatalf("expected Gemini error.details metadata, got %+v", errObj)
	}
	meta, _ := details[0].(map[string]any)["metadata"].(map[string]any)
	if meta["gateway_code"] != "invalid_request" {
		t.Fatalf("expected Gemini metadata.gateway_code=invalid_request, got %+v", meta)
	}
}

func TestE2E_CrossProtocol_System_OpenAIInboundToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_1",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": "ok"},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 3, "output_tokens": 4},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"system","content":"Be terse"},{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if gotBody["system"] != "Be terse" {
		t.Fatalf("expected top-level anthropic system, got %+v", gotBody["system"])
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("expected system removed from anthropic messages, got %+v", msgs)
	}
	if msgs[0].(map[string]any)["role"] != "user" {
		t.Fatalf("expected remaining anthropic message role=user, got %+v", msgs[0])
	}
}

func TestE2E_CrossProtocol_System_OpenAIInboundToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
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
						"parts": []any{map[string]any{"text": "ok"}},
					},
					"finishReason": "STOP",
				},
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"system","content":"Be terse"},{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	systemInstruction, _ := gotBody["systemInstruction"].(map[string]any)
	if systemInstruction == nil {
		t.Fatalf("expected Gemini systemInstruction, got %+v", gotBody)
	}
	parts, _ := systemInstruction["parts"].([]any)
	if len(parts) == 0 || parts[0].(map[string]any)["text"] != "Be terse" {
		t.Fatalf("expected Gemini systemInstruction parts text, got %+v", systemInstruction)
	}
	contents, _ := gotBody["contents"].([]any)
	if len(contents) != 1 {
		t.Fatalf("expected system removed from Gemini contents, got %+v", contents)
	}
}

func TestE2E_CrossProtocol_System_AnthropicInboundToOpenAICompatUpstream(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-1",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "ok"},
					"finish_reason": "stop",
				},
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":32,"system":"Reply in JSON only","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) < 2 {
		t.Fatalf("expected OpenAI messages with prepended system, got %+v", msgs)
	}
	if msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("expected first OpenAI message role=system, got %+v", msgs[0])
	}
	if msgs[0].(map[string]any)["content"] != "Reply in JSON only" {
		t.Fatalf("expected first OpenAI system content, got %+v", msgs[0])
	}
}

func TestE2E_CrossProtocol_System_GeminiInboundToOpenAICompatUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-1",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "ok"},
					"finish_reason": "stop",
				},
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"systemInstruction":{"role":"user","parts":[{"text":"You are helpful"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gpt-4o:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) < 2 {
		t.Fatalf("expected OpenAI messages with prepended system, got %+v", msgs)
	}
	if msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("expected first OpenAI message role=system, got %+v", msgs[0])
	}
	if msgs[0].(map[string]any)["content"] != "You are helpful" {
		t.Fatalf("expected first OpenAI system content, got %+v", msgs[0])
	}
}

// Cross-protocol E2E coverage for inbound/outbound protocol mismatches.
func TestE2E_OpenAIInboundToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotPath string
	var gotAPIKey string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAPIKey = r.Header.Get("x-api-key")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_1",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": "hello anthropic"},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 3, "output_tokens": 5},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("expected anthropic upstream path, got %q", gotPath)
	}
	if gotAPIKey != "anthropic-secret" {
		t.Fatalf("expected anthropic x-api-key, got %q", gotAPIKey)
	}
	if gotBody["model"] != "claude-3-5-sonnet" {
		t.Fatalf("expected anthropic upstream model claude-3-5-sonnet, got %+v", gotBody["model"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices, _ := payload["choices"].([]any)
	if len(choices) == 0 {
		t.Fatalf("expected OpenAI-format choices, got %+v", payload)
	}
	usage, _ := payload["usage"].(map[string]any)
	if int(usage["total_tokens"].(float64)) != 8 {
		t.Fatalf("expected total_tokens=8, got %+v", usage)
	}
}

func TestE2E_OpenAIInboundToolsToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_tool",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "tool_use", "id": "toolu_1", "name": "get_weather", "input": map[string]any{"location": "Tokyo"}},
			},
			"stop_reason": "tool_use",
			"usage":       map[string]int{"input_tokens": 5, "output_tokens": 7},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"gpt-4o",
		"messages":[{"role":"user","content":"weather in tokyo?"}],
		"tools":[{"type":"function","function":{"name":"get_weather","description":"Get weather","parameters":{"type":"object"}}}],
		"tool_choice":{"type":"function","function":{"name":"get_weather"}}
	}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	tools, _ := gotBody["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("expected one anthropic-native tool upstream, got %+v", gotBody)
	}
	tool0, _ := tools[0].(map[string]any)
	if tool0["name"] != "get_weather" {
		t.Fatalf("expected anthropic tool name get_weather, got %+v", tool0)
	}
	if _, ok := tool0["input_schema"].(map[string]any); !ok {
		t.Fatalf("expected anthropic input_schema, got %+v", tool0)
	}
	toolChoice, _ := gotBody["tool_choice"].(map[string]any)
	if toolChoice["type"] != "tool" || toolChoice["name"] != "get_weather" {
		t.Fatalf("expected anthropic tool_choice mapping, got %+v", gotBody["tool_choice"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices := payload["choices"].([]any)
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	toolCalls, _ := msg["tool_calls"].([]any)
	if len(toolCalls) != 1 {
		t.Fatalf("expected OpenAI tool_calls response, got %+v", payload)
	}
}

func TestE2E_OpenAIInboundVisionToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_vision",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": "looks like a cat"},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 8, "output_tokens": 6},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"gpt-4o",
		"messages":[{
			"role":"user",
			"content":[
				{"type":"image_url","image_url":{"url":"https://example.com/cat.png"}},
				{"type":"text","text":"describe the image"}
			]
		}]
	}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	messages, _ := gotBody["messages"].([]any)
	if len(messages) != 1 {
		t.Fatalf("expected one anthropic upstream message, got %+v", gotBody)
	}
	content, _ := messages[0].(map[string]any)["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("expected two anthropic content blocks, got %+v", messages[0])
	}
	if content[0].(map[string]any)["type"] != "image" {
		t.Fatalf("expected first anthropic content block to be image, got %+v", content[0])
	}
	source, _ := content[0].(map[string]any)["source"].(map[string]any)
	if source["type"] != "url" || source["media_type"] != "image/png" {
		t.Fatalf("expected anthropic image url source with media_type=image/png, got %+v", source)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices := payload["choices"].([]any)
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "looks like a cat" {
		t.Fatalf("expected OpenAI response content, got %+v", msg)
	}
}

func TestE2E_OpenAIInboundJSONModeToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_json",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": `{"answer":"ok"}`},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 8, "output_tokens": 6},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"gpt-4o",
		"response_format":{"type":"json_object"},
		"messages":[{"role":"user","content":"return json"}]
	}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	outputConfig, _ := gotBody["output_config"].(map[string]any)
	format, _ := outputConfig["format"].(map[string]any)
	schema, _ := format["schema"].(map[string]any)
	if format["type"] != "json_schema" {
		t.Fatalf("expected output_config.format.type=json_schema, got %+v", gotBody["output_config"])
	}
	if schema["type"] != "object" || schema["additionalProperties"] != true {
		t.Fatalf("expected json_object mapped to permissive object schema, got %+v", schema)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices := payload["choices"].([]any)
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != `{"answer":"ok"}` {
		t.Fatalf("expected OpenAI response content preserved, got %+v", msg)
	}
}

func TestE2E_Stream_OpenAIInboundToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotPath string
	var gotAPIKey string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAPIKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "event: message_start\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_stream\",\"model\":\"claude-3-5-sonnet\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_delta\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello anthropic stream\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_delta\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":6}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_stop\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_stop\"}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("expected anthropic upstream path, got %q", gotPath)
	}
	if gotAPIKey != "anthropic-secret" {
		t.Fatalf("expected anthropic x-api-key, got %q", gotAPIKey)
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	for _, token := range []string{`"content":"hello anthropic stream"`, `"finish_reason":"stop"`, `"usage"`, `data: [DONE]`} {
		if !strings.Contains(bodyText, token) {
			t.Fatalf("expected OpenAI stream body to contain %q, got %q", token, bodyText)
		}
	}
}

func TestE2E_Stream_OpenAIInboundStreamingToolsToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "event: content_block_start\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"lookup\",\"input\":{}}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_delta\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"q\\\":\\\"weather\\\"}\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_delta\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":7}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_stop\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_stop\"}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"gpt-4o",
		"stream":true,
		"messages":[{"role":"user","content":"weather?"}],
		"tools":[{"type":"function","function":{"name":"lookup","description":"lookup info","parameters":{"type":"object"}}}]
	}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	for _, token := range []string{`"tool_calls"`, `"id":"toolu_1"`, `"name":"lookup"`, `"arguments":"{\"q\":\"weather\"}"`, `"finish_reason":"tool_calls"`, `data: [DONE]`} {
		if !strings.Contains(bodyText, token) {
			t.Fatalf("expected OpenAI streaming tools body to contain %q, got %q", token, bodyText)
		}
	}
	// BUG-FC-001 regression guard (2026-05-23, token-platform-bug-report):
	// Anthropic's content_block_start carries `input:{}` as a placeholder;
	// gateway used to forward "{}" as the first OpenAI-shape arguments
	// chunk. SDKs concatenate arguments per tool_call index, producing
	// `{}{"q":"weather"}` — invalid JSON, breaking every downstream
	// parse. The accumulation across frames must yield a single valid
	// JSON object. Below mimics the client-side accumulator: scan each
	// data: line, extract delta.tool_calls[0].function.arguments, and
	// concat. Assert the joined string parses.
	var accumulated strings.Builder
	for _, line := range strings.Split(bodyText, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(line, "data: ")
		if payload == "[DONE]" {
			continue
		}
		var frame struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Function struct {
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(payload), &frame); err != nil {
			continue
		}
		for _, ch := range frame.Choices {
			for _, tc := range ch.Delta.ToolCalls {
				accumulated.WriteString(tc.Function.Arguments)
			}
		}
	}
	final := accumulated.String()
	if final == "" {
		t.Fatalf("no accumulated arguments captured — test parse logic regressed; body=%q", bodyText)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(final), &parsed); err != nil {
		t.Fatalf("BUG-FC-001 regression: client-side concatenated arguments is not valid JSON: %q (err=%v); each SSE frame's tool_calls[].function.arguments must concat into ONE object — the upstream placeholder `{}` MUST NOT be forwarded as the first chunk", final, err)
	}
	if parsed["q"] != "weather" {
		t.Errorf("accumulated arguments.q = %v, want weather; got=%q", parsed["q"], final)
	}
}

func TestE2E_Stream_OpenAIInboundToAnthropicUpstream_InjectsSyntheticUsage(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "event: message_start\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_stream\",\"model\":\"claude-3-5-sonnet\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_delta\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_stop\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_stop\"}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	if !strings.Contains(bodyText, `"usage":`) {
		t.Fatalf("expected synthetic usage chunk, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `data: [DONE]`) {
		t.Fatalf("expected final [DONE], got %q", bodyText)
	}
}

func TestE2E_Stream_AnthropicInboundJSONModeToOpenAICompatUpstream(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-json-stream\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"{\\\"answer\\\":\\\"ok\\\"}\"}}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-json-stream\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":8,\"completion_tokens\":6,\"total_tokens\":14}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"claude-3-5-sonnet",
		"stream":true,
		"max_tokens":64,
		"output_config":{"format":{"type":"json_schema","schema":{"type":"object","properties":{"answer":{"type":"string"}}}}},
		"messages":[{"role":"user","content":"return json"}]
	}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/messages", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}

	responseFormat, _ := gotBody["response_format"].(map[string]any)
	if responseFormat["type"] != "json_schema" {
		t.Fatalf("expected output_config mapped to OpenAI response_format, got %+v", gotBody["response_format"])
	}
	jsonSchema, _ := responseFormat["json_schema"].(map[string]any)
	schema, _ := jsonSchema["schema"].(map[string]any)
	properties, _ := schema["properties"].(map[string]any)
	answer, _ := properties["answer"].(map[string]any)
	if jsonSchema["name"] != "response" || answer["type"] != "string" {
		t.Fatalf("expected schema preserved, got %+v", gotBody["response_format"])
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	for _, token := range []string{`event: message_start`, `event: content_block_delta`, `{\"answer\":\"ok\"}`, `event: message_delta`, `"output_tokens":6`, `event: message_stop`} {
		if !strings.Contains(bodyText, token) {
			t.Fatalf("expected anthropic json stream body to contain %q, got %q", token, bodyText)
		}
	}
}

func TestE2E_Stream_AnthropicInboundJSONModeToOpenAICompatUpstream_InjectsSyntheticUsage(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-json-stream\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"{\\\"answer\\\":\\\"ok\\\"}\"},\"finish_reason\":\"stop\"}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"claude-3-5-sonnet",
		"stream":true,
		"max_tokens":64,
		"output_config":{"format":{"type":"json_schema","schema":{"type":"object","properties":{"answer":{"type":"string"}}}}},
		"messages":[{"role":"user","content":"return json"}]
	}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/messages", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()

	responseFormat, _ := gotBody["response_format"].(map[string]any)
	if responseFormat["type"] != "json_schema" {
		t.Fatalf("expected output_config mapped to OpenAI response_format, got %+v", gotBody["response_format"])
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	if !strings.Contains(bodyText, `"usage":`) {
		t.Fatalf("expected synthetic anthropic usage event, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `event: message_stop`) {
		t.Fatalf("expected message_stop, got %q", bodyText)
	}
}

func TestE2E_OpenAIInboundToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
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
			"usageMetadata": map[string]int{"promptTokenCount": 4, "candidatesTokenCount": 6, "totalTokenCount": 10},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1beta/models/gemini-1.5-pro:generateContent" {
		t.Fatalf("expected Gemini upstream path, got %q", gotPath)
	}
	if gotAPIKey != "gemini-secret" {
		t.Fatalf("expected Gemini API key header, got %q", gotAPIKey)
	}
	contents, _ := gotBody["contents"].([]any)
	if len(contents) == 0 {
		t.Fatalf("expected Gemini contents payload, got %+v", gotBody)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices, _ := payload["choices"].([]any)
	if len(choices) == 0 {
		t.Fatalf("expected OpenAI-format choices, got %+v", payload)
	}
}

// OpenAI inbound → Gemini upstream streaming. Gateway converts client-side
// stream:true into Gemini streamGenerateContent and the response chunks are
// re-shaped into OpenAI chat.completion.chunk SSE.
func TestE2E_Stream_OpenAIInboundToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotPath string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello\"}]}}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\" world\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":3,\"candidatesTokenCount\":4,\"totalTokenCount\":7}}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
	if gotPath != "/v1beta/models/gemini-1.5-pro:streamGenerateContent" {
		t.Fatalf("expected Gemini streamGenerateContent path, got %q", gotPath)
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	// OpenAI 流式 chunk 必须含 chat.completion.chunk + delta.content
	if !strings.Contains(bodyText, `"chat.completion.chunk"`) {
		t.Fatalf("expected OpenAI chat.completion.chunk envelope, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "hello") || !strings.Contains(bodyText, "world") {
		t.Fatalf("expected text deltas in stream, got %q", bodyText)
	}
}

// OpenAI inbound → Gemini upstream tool call. OpenAI tools[] 转成
// Gemini functionDeclarations，Gemini 上游 functionCall 回填成 OpenAI
// tool_calls 数组。
func TestE2E_OpenAIInboundToolsToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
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

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"weather?"}],"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	// 上游应收到 Gemini functionDeclarations 形态
	tools, _ := gotBody["tools"].([]any)
	if len(tools) == 0 {
		t.Fatalf("expected Gemini tools payload forwarded, got %+v", gotBody)
	}
	fnDecls, _ := tools[0].(map[string]any)["functionDeclarations"].([]any)
	if len(fnDecls) == 0 {
		t.Fatalf("expected functionDeclarations group, got %+v", tools[0])
	}
	if fnDecls[0].(map[string]any)["name"] != "get_weather" {
		t.Fatalf("expected functionDeclaration name=get_weather, got %+v", fnDecls[0])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices, _ := payload["choices"].([]any)
	if len(choices) == 0 {
		t.Fatalf("expected OpenAI choices, got %+v", payload)
	}
	choice := choices[0].(map[string]any)
	if reason, _ := choice["finish_reason"].(string); reason != "tool_calls" {
		t.Fatalf("expected finish_reason=tool_calls, got %q", reason)
	}
	msg, _ := choice["message"].(map[string]any)
	tc, _ := msg["tool_calls"].([]any)
	if len(tc) == 0 {
		t.Fatalf("expected OpenAI tool_calls in response, got %+v", msg)
	}
	first := tc[0].(map[string]any)
	fn, _ := first["function"].(map[string]any)
	if fn["name"] != "get_weather" {
		t.Fatalf("expected tool_call function name=get_weather, got %+v", fn)
	}
	if args, _ := fn["arguments"].(string); !strings.Contains(args, "Tokyo") {
		t.Fatalf("expected tool_call arguments to contain Tokyo, got %q", args)
	}
}

// OpenAI inbound → Gemini upstream streaming tool call. Gemini 流式 functionCall
// 通常是一次性吐出（非 partial JSON），网关需要把它转成 OpenAI streaming
// tool_calls delta（一次到位的 arguments）。
func TestE2E_Stream_OpenAIInboundStreamingToolsToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, `data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"location":"Tokyo"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":3,"totalTokenCount":7}}`+"\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"weather?"}],"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	if !strings.Contains(bodyText, `"tool_calls"`) {
		t.Fatalf("expected tool_calls in OpenAI stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `get_weather`) {
		t.Fatalf("expected tool name in OpenAI stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "Tokyo") {
		t.Fatalf("expected tool arguments in OpenAI stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `"finish_reason":"tool_calls"`) {
		t.Fatalf("expected OpenAI finish_reason=tool_calls in stream, got %q", bodyText)
	}
}

// OpenAI inbound → Gemini upstream JSON mode. 当前 gateway 对 OpenAI inbound
// 的 response_format 跨协议翻译尚未落到 Gemini 的 responseMimeType（任务追踪
// #95 主体只覆盖 Gemini→Gemini 透传），但矩阵承诺 e2e 流通：客户端发
// response_format，gateway 转发请求到 Gemini，Gemini 返回 JSON 字符串，
// gateway 包成 OpenAI choices.message.content。
func TestE2E_OpenAIInboundJSONModeToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"weather Tokyo"}],"response_format":{"type":"json_object"}}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices, _ := payload["choices"].([]any)
	if len(choices) == 0 {
		t.Fatalf("expected choices, got %+v", payload)
	}
	msg, _ := choices[0].(map[string]any)["message"].(map[string]any)
	content, _ := msg["content"].(string)
	if !strings.Contains(content, `"city":"Tokyo"`) {
		t.Fatalf("expected JSON content surfaced to OpenAI client, got %q", content)
	}
}

// OpenAI inbound → Gemini upstream vision. OpenAI multimodal content
// (image_url 内的 data URL) 转成 Gemini parts 里的 inlineData base64 块。
func TestE2E_OpenAIInboundVisionToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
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
						"parts": []any{map[string]any{"text": "an apple"}},
					},
					"finishReason": "STOP",
				},
			},
			"usageMetadata": map[string]int{"promptTokenCount": 50, "candidatesTokenCount": 3, "totalTokenCount": 53},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	// OpenAI multimodal: image_url 用 data URL 形式
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":[{"type":"text","text":"what is in this?"},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkAAIAAAoAAv/lxKUAAAAASUVORK5CYII="}}]}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	contents := gotBody["contents"].([]any)
	if len(contents) == 0 {
		t.Fatalf("expected Gemini contents, got %+v", gotBody)
	}
	parts, _ := contents[0].(map[string]any)["parts"].([]any)
	// 必须包含 inlineData part
	hasInline := false
	for _, p := range parts {
		if pm, ok := p.(map[string]any); ok {
			if inline, ok := pm["inlineData"].(map[string]any); ok {
				if inline["mimeType"] == "image/png" {
					if data, _ := inline["data"].(string); strings.HasPrefix(data, "iVBORw0KGgo") {
						hasInline = true
						break
					}
				}
			}
		}
	}
	if !hasInline {
		t.Fatalf("expected OpenAI image_url translated to Gemini inlineData, got parts=%+v", parts)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices, _ := payload["choices"].([]any)
	if len(choices) == 0 {
		t.Fatalf("expected OpenAI choices, got %+v", payload)
	}
}

func TestE2E_AnthropicInboundToOpenAICompatUpstream(t *testing.T) {
	var gotPath string
	var gotAuth string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-1",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "hello openai"},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]int{"prompt_tokens": 2, "completion_tokens": 4, "total_tokens": 6},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("expected OpenAI upstream path, got %q", gotPath)
	}
	if gotAuth != "Bearer openai-secret" {
		t.Fatalf("expected bearer auth, got %q", gotAuth)
	}
	if gotBody["model"] != "gpt-4o" {
		t.Fatalf("expected OpenAI upstream model gpt-4o, got %+v", gotBody["model"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["type"] != "message" {
		t.Fatalf("expected Anthropic response type=message, got %+v", payload["type"])
	}
	content, _ := payload["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("expected Anthropic content blocks, got %+v", payload)
	}
}

func TestE2E_AnthropicInboundToolsToOpenAICompatUpstream(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-tool",
			"choices": []any{
				map[string]any{
					"index": 0,
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []any{
							map[string]any{
								"id":   "call_1",
								"type": "function",
								"function": map[string]any{
									"name":      "get_weather",
									"arguments": `{"location":"Tokyo"}`,
								},
							},
						},
					},
					"finish_reason": "tool_calls",
				},
			},
			"usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 7, "total_tokens": 12},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"claude-3-5-sonnet",
		"max_tokens":64,
		"messages":[{"role":"user","content":"weather?"}],
		"tools":[{"name":"get_weather","description":"Get weather","input_schema":{"type":"object"}}],
		"tool_choice":{"type":"tool","name":"get_weather"}
	}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	tools, _ := gotBody["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("expected one OpenAI tool upstream, got %+v", gotBody)
	}
	tool0, _ := tools[0].(map[string]any)
	function, _ := tool0["function"].(map[string]any)
	if tool0["type"] != "function" || function["name"] != "get_weather" {
		t.Fatalf("expected OpenAI function tool upstream, got %+v", tool0)
	}
	toolChoice, _ := gotBody["tool_choice"].(map[string]any)
	fnChoice, _ := toolChoice["function"].(map[string]any)
	if toolChoice["type"] != "function" || fnChoice["name"] != "get_weather" {
		t.Fatalf("expected anthropic tool_choice mapped to OpenAI function choice, got %+v", gotBody["tool_choice"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	content := payload["content"].([]any)
	block := content[0].(map[string]any)
	if block["type"] != "tool_use" || block["name"] != "get_weather" {
		t.Fatalf("expected Anthropic tool_use response, got %+v", payload)
	}
}

func TestE2E_AnthropicInboundVisionToOpenAICompatUpstream(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-vision",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "looks like a cat"},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]int{"prompt_tokens": 8, "completion_tokens": 6, "total_tokens": 14},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"claude-3-5-sonnet",
		"max_tokens":64,
		"messages":[{
			"role":"user",
			"content":[
				{"type":"image","source":{"type":"url","url":"https://example.com/cat.png","media_type":"image/png"}},
				{"type":"text","text":"describe the image"}
			]
		}]
	}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, bodyBytes)
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("expected one OpenAI message upstream, got %+v", gotBody)
	}
	content, _ := msgs[0].(map[string]any)["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("expected OpenAI content parts upstream, got %+v", msgs[0])
	}
	image, _ := content[0].(map[string]any)["image_url"].(map[string]any)
	if image["url"] != "https://example.com/cat.png" {
		t.Fatalf("expected Anthropic image source URL mapped to OpenAI image_url, got %+v", content[0])
	}
}

func TestE2E_AnthropicInboundJSONModeToOpenAICompatUpstream(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-json",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": `{"answer":"ok"}`},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]int{"prompt_tokens": 8, "completion_tokens": 6, "total_tokens": 14},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"claude-3-5-sonnet",
		"max_tokens":64,
		"output_config":{"format":{"type":"json_schema","schema":{"type":"object","properties":{"answer":{"type":"string"}}}}},
		"messages":[{"role":"user","content":"return json"}]
	}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	responseFormat, _ := gotBody["response_format"].(map[string]any)
	if responseFormat["type"] != "json_schema" {
		t.Fatalf("expected output_config mapped to OpenAI response_format, got %+v", gotBody["response_format"])
	}
	jsonSchema, _ := responseFormat["json_schema"].(map[string]any)
	schema, _ := jsonSchema["schema"].(map[string]any)
	properties, _ := schema["properties"].(map[string]any)
	answer, _ := properties["answer"].(map[string]any)
	if jsonSchema["name"] != "response" || answer["type"] != "string" {
		t.Fatalf("expected schema preserved, got %+v", gotBody["response_format"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	content := payload["content"].([]any)
	if content[0].(map[string]any)["text"] != `{"answer":"ok"}` {
		t.Fatalf("expected Anthropic text response, got %+v", payload)
	}
}

func TestE2E_AnthropicToolHistoryToOpenAICompatUpstream(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-followup",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "weather is sunny"},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]int{"prompt_tokens": 9, "completion_tokens": 5, "total_tokens": 14},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"claude-3-5-sonnet",
		"max_tokens":64,
		"messages":[
			{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"location":"Tokyo"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]}
		]
	}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, bodyBytes)
	}
	msgs := e2eSlice(t, gotBody["messages"], "messages")
	if len(msgs) != 2 {
		t.Fatalf("expected assistant tool call and tool result upstream, got %+v", gotBody)
	}
	assistant := e2eMap(t, msgs[0], "messages[0]")
	toolCalls := e2eSlice(t, assistant["tool_calls"], "messages[0].tool_calls")
	if len(toolCalls) != 1 {
		t.Fatalf("expected assistant.tool_calls, got %+v", assistant)
	}
	tool := e2eMap(t, msgs[1], "messages[1]")
	if tool["role"] != "tool" || tool["tool_call_id"] != "toolu_1" {
		t.Fatalf("expected matching OpenAI tool message, got %+v", tool)
	}
}

func TestE2E_Stream_AnthropicInboundToOpenAICompatUpstream(t *testing.T) {
	var gotPath string
	var gotAuth string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-stream\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello openai stream\"}}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/messages", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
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
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("expected OpenAI upstream path, got %q", gotPath)
	}
	if gotAuth != "Bearer openai-secret" {
		t.Fatalf("expected bearer auth, got %q", gotAuth)
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	for _, token := range []string{`event: message_start`, `event: content_block_start`, `event: content_block_delta`, `hello openai stream`, `event: message_stop`} {
		if !strings.Contains(bodyText, token) {
			t.Fatalf("expected anthropic stream body to contain %q, got %q", token, bodyText)
		}
	}
}

func TestE2E_Stream_AnthropicInboundToOpenAICompatUpstream_StrictEventOrder(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-strict\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hello\"}}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-strict\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\" strict\"}}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-strict\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":4,\"completion_tokens\":2,\"total_tokens\":6}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/messages", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	got := anthropicSSEEventNames(bodyText)
	want := []string{
		"message_start",
		"content_block_start",
		"content_block_delta",
		"content_block_delta",
		"content_block_stop",
		"message_delta",
		"message_stop",
	}
	if !stringSlicesEqual(got, want) {
		t.Fatalf("Anthropic SSE event order mismatch\ngot:  %+v\nwant: %+v\nbody:\n%s", got, want, bodyText)
	}
	for _, token := range []string{
		`"type":"message_start"`,
		`"id":"chatcmpl-strict"`,
		`"type":"content_block_start"`,
		`"content_block":{"text":"","type":"text"}`,
		`"type":"content_block_delta"`,
		`"text":"hello"`,
		`"text":" strict"`,
		`"type":"content_block_stop"`,
		`"type":"message_delta"`,
		`"stop_reason":"end_turn"`,
		// 2026-05-25 wire-conformance fix: usage now always emits the
		// cache_*_input_tokens fields (0 when no cache), matching real
		// Anthropic API. The token assertion is split into two checks
		// so the test doesn't break on future field-order changes.
		`"input_tokens":4`,
		`"output_tokens":2`,
		`"cache_creation_input_tokens":0`,
		`"cache_read_input_tokens":0`,
		`"type":"message_stop"`,
	} {
		if !strings.Contains(bodyText, token) {
			t.Fatalf("strict Anthropic stream missing token %q; body:\n%s", token, bodyText)
		}
	}
}

func anthropicSSEEventNames(body string) []string {
	var events []string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "event: ") {
			events = append(events, strings.TrimSpace(strings.TrimPrefix(line, "event: ")))
		}
	}
	return events
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestE2E_Stream_AnthropicInboundStreamingToolsToOpenAICompatUpstream(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-tool-stream\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{\\\"q\\\":\\\"weather\\\"}\"}}]}}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"claude-3-5-sonnet",
		"stream":true,
		"max_tokens":64,
		"messages":[{"role":"user","content":"weather?"}],
		"tools":[{"name":"lookup","description":"lookup info","input_schema":{"type":"object"}}],
		"tool_choice":{"type":"tool","name":"lookup"}
	}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/messages", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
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

	tools, _ := gotBody["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("expected one OpenAI tool upstream, got %+v", gotBody)
	}
	toolChoice, _ := gotBody["tool_choice"].(map[string]any)
	fnChoice, _ := toolChoice["function"].(map[string]any)
	if toolChoice["type"] != "function" || fnChoice["name"] != "lookup" {
		t.Fatalf("expected anthropic tool_choice mapped to OpenAI function choice, got %+v", gotBody["tool_choice"])
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	for _, token := range []string{`event: message_start`, `event: content_block_start`, `"type":"tool_use"`, `"name":"lookup"`, `"partial_json":"{\"q\":\"weather\"}"`, `event: message_stop`} {
		if !strings.Contains(bodyText, token) {
			t.Fatalf("expected anthropic streaming tools body to contain %q, got %q", token, bodyText)
		}
	}
}

func TestE2E_GeminiInboundToOpenAICompatUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotPath string
	var gotAuth string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-1",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "hello from openai"},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]int{"prompt_tokens": 3, "completion_tokens": 4, "total_tokens": 7},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gpt-4o:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("expected OpenAI upstream path, got %q", gotPath)
	}
	if gotAuth != "Bearer openai-secret" {
		t.Fatalf("expected bearer auth, got %q", gotAuth)
	}
	if gotBody["model"] != "gpt-4o" {
		t.Fatalf("expected upstream model gpt-4o, got %+v", gotBody["model"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	candidates, _ := payload["candidates"].([]any)
	if len(candidates) == 0 {
		t.Fatalf("expected Gemini response candidates, got %+v", payload)
	}
}

// Gemini 流式 :streamGenerateContent → OpenAI-compat /v1/chat/completions
// stream:true。OpenAI 流式 chunks 重打成 Gemini SSE candidates / content /
// parts 序列。
func TestE2E_Stream_GeminiInboundToOpenAICompatUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotPath string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hello\"}}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\" world\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":4,\"total_tokens\":7}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gpt-4o:streamGenerateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("expected OpenAI upstream path, got %q", gotPath)
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	// Gemini 流式 chunks: candidates + content.parts
	if !strings.Contains(bodyText, `"candidates"`) {
		t.Fatalf("expected Gemini candidates envelope in stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "hello") || !strings.Contains(bodyText, "world") {
		t.Fatalf("expected text deltas in Gemini stream, got %q", bodyText)
	}
}

// Gemini functionDeclarations → OpenAI tools[]，OpenAI tool_calls 回填成
// Gemini functionCall part。
func TestE2E_GeminiInboundToolsToOpenAICompatUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-tool-1",
			"choices": []any{
				map[string]any{
					"index": 0,
					"message": map[string]any{
						"role":    "assistant",
						"content": nil,
						"tool_calls": []any{
							map[string]any{
								"id":   "call_1",
								"type": "function",
								"function": map[string]any{
									"name":      "get_weather",
									"arguments": `{"location":"Tokyo"}`,
								},
							},
						},
					},
					"finish_reason": "tool_calls",
				},
			},
			"usage": map[string]int{"prompt_tokens": 4, "completion_tokens": 3, "total_tokens": 7},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"weather?"}]}],"tools":[{"functionDeclarations":[{"name":"get_weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gpt-4o:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	// 上游必须收到 OpenAI tools[] 形态
	tools, _ := gotBody["tools"].([]any)
	if len(tools) == 0 {
		t.Fatalf("expected OpenAI tools[] payload, got %+v", gotBody)
	}
	first, _ := tools[0].(map[string]any)
	if first["type"] != "function" {
		t.Fatalf("expected tools[0].type=function, got %+v", first)
	}
	fn, _ := first["function"].(map[string]any)
	if fn["name"] != "get_weather" {
		t.Fatalf("expected function name=get_weather, got %+v", fn)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	candidates, _ := payload["candidates"].([]any)
	if len(candidates) == 0 {
		t.Fatalf("expected Gemini candidates, got %+v", payload)
	}
	cand0 := candidates[0].(map[string]any)
	if cand0["finishReason"] != "STOP" {
		t.Fatalf("expected finishReason=STOP, got %+v", cand0["finishReason"])
	}
	parts, _ := cand0["content"].(map[string]any)["parts"].([]any)
	hasFnCall := false
	for _, p := range parts {
		if pm, ok := p.(map[string]any); ok {
			if fc, ok := pm["functionCall"].(map[string]any); ok {
				if fc["name"] == "get_weather" {
					args, _ := fc["args"].(map[string]any)
					if args["location"] != "Tokyo" {
						t.Fatalf("expected functionCall.args.location=Tokyo, got %+v", args)
					}
					hasFnCall = true
				}
			}
		}
	}
	if !hasFnCall {
		t.Fatalf("expected Gemini functionCall part, got %+v", parts)
	}
}

// Gemini 流式 + tools。OpenAI streaming tool_call delta 累积成 Gemini 单个
// functionCall part 输出。
func TestE2E_Stream_GeminiInboundStreamingToolsToOpenAICompatUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		// OpenAI streaming tool_call 的典型 chunk 序列：先吐 name，再 partial args。
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":""}}]}}]}`+"\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"location\":\"Tokyo\"}"}}]}}]}`+"\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":4,"completion_tokens":3,"total_tokens":7}}`+"\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"weather?"}]}],"tools":[{"functionDeclarations":[{"name":"get_weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gpt-4o:streamGenerateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	if !strings.Contains(bodyText, `"functionCall"`) {
		t.Fatalf("expected functionCall in Gemini stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "get_weather") {
		t.Fatalf("expected tool name in Gemini stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "Tokyo") {
		t.Fatalf("expected tool args in Gemini stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `"finishReason":"STOP"`) {
		t.Fatalf("expected Gemini finishReason=STOP in stream, got %q", bodyText)
	}
}

// Gemini responseMimeType / responseSchema → OpenAI response_format
// 跨协议翻译尚未实装；此测试只验证 e2e 流通：Gemini 客户端发结构化输出
// 请求，gateway 转给 OpenAI 上游，上游返回 JSON 文本，gateway 包成
// Gemini parts.text。
func TestE2E_GeminiInboundJSONModeToOpenAICompatUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-json",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": `{"city":"Tokyo","temp":22}`},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]int{"prompt_tokens": 4, "completion_tokens": 8, "total_tokens": 12},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"weather Tokyo"}]}],"generationConfig":{"responseMimeType":"application/json","responseSchema":{"type":"object","properties":{"city":{"type":"string"},"temp":{"type":"integer"}}}}}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gpt-4o:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	candidates, _ := payload["candidates"].([]any)
	if len(candidates) == 0 {
		t.Fatalf("expected candidates, got %+v", payload)
	}
	parts, _ := candidates[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
	text, _ := parts[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `"city":"Tokyo"`) {
		t.Fatalf("expected JSON content surfaced as Gemini text, got %q", text)
	}
}

// Gemini inlineData (base64 image) → OpenAI image_url data URL。
func TestE2E_GeminiInboundVisionToOpenAICompatUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-vision",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "an apple"},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]int{"prompt_tokens": 50, "completion_tokens": 3, "total_tokens": 53},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"what is in this?"},{"inlineData":{"mimeType":"image/png","data":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkAAIAAAoAAv/lxKUAAAAASUVORK5CYII="}}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gpt-4o:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	// OpenAI 上游应收到 messages[].content 数组里有 image_url part
	messages, _ := gotBody["messages"].([]any)
	if len(messages) == 0 {
		t.Fatalf("expected OpenAI messages, got %+v", gotBody)
	}
	hasImageURL := false
	for _, m := range messages {
		mm, _ := m.(map[string]any)
		// content 可能是 string 或 []object
		if contentArr, ok := mm["content"].([]any); ok {
			for _, c := range contentArr {
				cm, _ := c.(map[string]any)
				if cm["type"] == "image_url" {
					if iu, ok := cm["image_url"].(map[string]any); ok {
						if url, _ := iu["url"].(string); strings.HasPrefix(url, "data:image/png;base64,iVBORw0KGgo") {
							hasImageURL = true
						}
					}
				}
			}
		}
	}
	if !hasImageURL {
		t.Fatalf("expected Gemini inlineData translated to OpenAI image_url data URL, got %+v", messages)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	candidates, _ := payload["candidates"].([]any)
	if len(candidates) == 0 {
		t.Fatalf("expected Gemini candidates, got %+v", payload)
	}
}

// ============================================================================
// Anthropic inbound → Gemini upstream（matrix pair anthropic→gemini）
// ============================================================================

// Anthropic /v1/messages → Gemini generateContent。客户端发 Anthropic 格式，
// gateway 翻译成 Gemini 上游请求，响应再回填成 Anthropic content blocks。
func TestE2E_AnthropicInboundToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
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
						"parts": []any{map[string]any{"text": "hello from gemini"}},
					},
					"finishReason": "STOP",
				},
			},
			"usageMetadata": map[string]int{"promptTokenCount": 3, "candidatesTokenCount": 5, "totalTokenCount": 8},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1beta/models/gemini-1.5-pro:generateContent" {
		t.Fatalf("expected Gemini upstream path, got %q", gotPath)
	}
	if gotAPIKey != "gemini-secret" {
		t.Fatalf("expected Gemini API key header, got %q", gotAPIKey)
	}
	contents, _ := gotBody["contents"].([]any)
	if len(contents) == 0 {
		t.Fatalf("expected Gemini contents payload, got %+v", gotBody)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["type"] != "message" {
		t.Fatalf("expected Anthropic response type=message, got %+v", payload["type"])
	}
	contentBlocks, _ := payload["content"].([]any)
	if len(contentBlocks) == 0 {
		t.Fatalf("expected Anthropic content blocks, got %+v", payload)
	}
}

// Anthropic 流式 /v1/messages → Gemini streamGenerateContent。Gemini SSE
// 重打成 Anthropic message_start / content_block_delta / message_delta /
// message_stop 序列。
func TestE2E_Stream_AnthropicInboundToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotPath string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello\"}]}}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\" world\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":3,\"candidatesTokenCount\":4,\"totalTokenCount\":7}}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":32,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
	if gotPath != "/v1beta/models/gemini-1.5-pro:streamGenerateContent" {
		t.Fatalf("expected Gemini streamGenerateContent path, got %q", gotPath)
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	// Anthropic 流式 envelope：必有 message_start 和 content_block_delta
	if !strings.Contains(bodyText, "message_start") {
		t.Fatalf("expected Anthropic message_start in stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "content_block_delta") {
		t.Fatalf("expected Anthropic content_block_delta in stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "hello") || !strings.Contains(bodyText, "world") {
		t.Fatalf("expected text deltas in Anthropic stream, got %q", bodyText)
	}
}

// Anthropic tools → Gemini functionDeclarations，functionCall 回填成
// Anthropic tool_use content block。
func TestE2E_AnthropicInboundToolsToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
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

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":32,"messages":[{"role":"user","content":"weather?"}],"tools":[{"name":"get_weather","input_schema":{"type":"object","properties":{"location":{"type":"string"}}}}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	tools, _ := gotBody["tools"].([]any)
	if len(tools) == 0 {
		t.Fatalf("expected Gemini tools payload, got %+v", gotBody)
	}
	fnDecls, _ := tools[0].(map[string]any)["functionDeclarations"].([]any)
	if len(fnDecls) == 0 || fnDecls[0].(map[string]any)["name"] != "get_weather" {
		t.Fatalf("expected functionDeclaration get_weather, got %+v", tools[0])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["stop_reason"] != "tool_use" {
		t.Fatalf("expected Anthropic stop_reason=tool_use, got %+v", payload["stop_reason"])
	}
	contentBlocks, _ := payload["content"].([]any)
	hasToolUse := false
	for _, b := range contentBlocks {
		bm, _ := b.(map[string]any)
		if bm["type"] == "tool_use" && bm["name"] == "get_weather" {
			hasToolUse = true
			input, _ := bm["input"].(map[string]any)
			if input["location"] != "Tokyo" {
				t.Fatalf("expected tool_use.input.location=Tokyo, got %+v", input)
			}
		}
	}
	if !hasToolUse {
		t.Fatalf("expected Anthropic tool_use block, got %+v", contentBlocks)
	}
}

// Anthropic 流式 + tools。Gemini 上游 functionCall 一次性吐出，gateway 转成
// Anthropic streaming 的 content_block_start (tool_use) +
// content_block_delta (input_json_delta) 序列。
func TestE2E_Stream_AnthropicInboundStreamingToolsToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, `data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"location":"Tokyo"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":3,"totalTokenCount":7}}`+"\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":32,"stream":true,"messages":[{"role":"user","content":"weather?"}],"tools":[{"name":"get_weather","input_schema":{"type":"object","properties":{"location":{"type":"string"}}}}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	// Anthropic streaming tool_use 序列必有 tool_use content block 启动 + args
	if !strings.Contains(bodyText, "tool_use") {
		t.Fatalf("expected tool_use in Anthropic stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "get_weather") {
		t.Fatalf("expected tool name in Anthropic stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "Tokyo") {
		t.Fatalf("expected tool args in Anthropic stream, got %q", bodyText)
	}
}

// Anthropic 没有 native JSON mode 字段，跨协议时本测试只验证 e2e 流通：
// Anthropic 客户端发请求，gateway 转 Gemini 上游，上游返回 JSON 字符串
// 文本，gateway 包成 Anthropic text content block。
func TestE2E_AnthropicInboundJSONModeToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	// Anthropic 协议自身没有 response_format，靠 system prompt 强约束。
	body := `{"model":"claude-3-5-sonnet","max_tokens":64,"system":"Reply in JSON only","messages":[{"role":"user","content":"weather Tokyo"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	contentBlocks, _ := payload["content"].([]any)
	if len(contentBlocks) == 0 {
		t.Fatalf("expected content blocks, got %+v", payload)
	}
	text, _ := contentBlocks[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `"city":"Tokyo"`) {
		t.Fatalf("expected JSON content surfaced as Anthropic text, got %q", text)
	}
}

// Anthropic vision content block (image source.type=base64) → Gemini parts
// 里的 inlineData base64。
func TestE2E_AnthropicInboundVisionToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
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
						"parts": []any{map[string]any{"text": "an apple"}},
					},
					"finishReason": "STOP",
				},
			},
			"usageMetadata": map[string]int{"promptTokenCount": 50, "candidatesTokenCount": 3, "totalTokenCount": 53},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	// Anthropic vision: image content block 用 source.type=base64
	body := `{"model":"claude-3-5-sonnet","max_tokens":64,"messages":[{"role":"user","content":[{"type":"text","text":"what is in this?"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkAAIAAAoAAv/lxKUAAAAASUVORK5CYII="}}]}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	contents := gotBody["contents"].([]any)
	if len(contents) == 0 {
		t.Fatalf("expected Gemini contents, got %+v", gotBody)
	}
	parts, _ := contents[0].(map[string]any)["parts"].([]any)
	hasInline := false
	for _, p := range parts {
		if pm, ok := p.(map[string]any); ok {
			if inline, ok := pm["inlineData"].(map[string]any); ok {
				if inline["mimeType"] == "image/png" {
					if data, _ := inline["data"].(string); strings.HasPrefix(data, "iVBORw0KGgo") {
						hasInline = true
						break
					}
				}
			}
		}
	}
	if !hasInline {
		t.Fatalf("expected Anthropic image block translated to Gemini inlineData, got parts=%+v", parts)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	contentBlocks, _ := payload["content"].([]any)
	if len(contentBlocks) == 0 {
		t.Fatalf("expected Anthropic content blocks, got %+v", payload)
	}
}

// ============================================================================
// Gemini inbound → Anthropic upstream（matrix pair gemini→anthropic）
// ============================================================================

// Gemini /v1beta/models/{m}:generateContent → Anthropic /v1/messages。
func TestE2E_GeminiInboundToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotPath string
	var gotAPIKey string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAPIKey = r.Header.Get("x-api-key")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_1",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": "hello from anthropic"},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 3, "output_tokens": 5},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/claude-3-5-sonnet:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("expected Anthropic upstream path, got %q", gotPath)
	}
	if gotAPIKey != "anthropic-secret" {
		t.Fatalf("expected x-api-key=anthropic-secret, got %q", gotAPIKey)
	}
	if gotBody["model"] != "claude-3-5-sonnet" {
		t.Fatalf("expected upstream model claude-3-5-sonnet, got %+v", gotBody["model"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	candidates, _ := payload["candidates"].([]any)
	if len(candidates) == 0 {
		t.Fatalf("expected Gemini candidates response, got %+v", payload)
	}
}

// Gemini 流式 :streamGenerateContent → Anthropic /v1/messages stream:true。
// Anthropic SSE message_start / content_block_delta / message_stop 重打成
// Gemini SSE candidates / content / parts。
func TestE2E_Stream_GeminiInboundToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotPath string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"role\":\"assistant\",\"model\":\"claude-3-5-sonnet\",\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\" world\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/claude-3-5-sonnet:streamGenerateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("expected Anthropic upstream path, got %q", gotPath)
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	if !strings.Contains(bodyText, `"candidates"`) {
		t.Fatalf("expected Gemini candidates envelope in stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "hello") || !strings.Contains(bodyText, "world") {
		t.Fatalf("expected text deltas in Gemini stream, got %q", bodyText)
	}
}

// Gemini functionDeclarations → Anthropic tools[name+input_schema]，
// Anthropic tool_use block 回填成 Gemini functionCall part。
func TestE2E_GeminiInboundToolsToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_tool",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{
					"type":  "tool_use",
					"id":    "toolu_1",
					"name":  "get_weather",
					"input": map[string]any{"location": "Tokyo"},
				},
			},
			"stop_reason": "tool_use",
			"usage":       map[string]int{"input_tokens": 4, "output_tokens": 3},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"weather?"}]}],"tools":[{"functionDeclarations":[{"name":"get_weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/claude-3-5-sonnet:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	tools, _ := gotBody["tools"].([]any)
	if len(tools) == 0 {
		t.Fatalf("expected Anthropic tools[] payload, got %+v", gotBody)
	}
	tool0, _ := tools[0].(map[string]any)
	if tool0["name"] != "get_weather" {
		t.Fatalf("expected tools[0].name=get_weather, got %+v", tool0)
	}
	if _, ok := tool0["input_schema"]; !ok {
		t.Fatalf("expected tools[0].input_schema, got %+v", tool0)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	candidates, _ := payload["candidates"].([]any)
	if len(candidates) == 0 {
		t.Fatalf("expected Gemini candidates, got %+v", payload)
	}
	cand0 := candidates[0].(map[string]any)
	if cand0["finishReason"] != "STOP" {
		t.Fatalf("expected finishReason=STOP, got %+v", cand0["finishReason"])
	}
	parts, _ := cand0["content"].(map[string]any)["parts"].([]any)
	hasFnCall := false
	for _, p := range parts {
		if pm, ok := p.(map[string]any); ok {
			if fc, ok := pm["functionCall"].(map[string]any); ok {
				if fc["name"] == "get_weather" {
					args, _ := fc["args"].(map[string]any)
					if args["location"] != "Tokyo" {
						t.Fatalf("expected functionCall.args.location=Tokyo, got %+v", args)
					}
					hasFnCall = true
				}
			}
		}
	}
	if !hasFnCall {
		t.Fatalf("expected Gemini functionCall part, got %+v", parts)
	}
}

// Gemini 流式 + tools。Anthropic streaming tool_use block 累积转成 Gemini
// functionCall part。
func TestE2E_Stream_GeminiInboundStreamingToolsToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"role\":\"assistant\",\"model\":\"claude-3-5-sonnet\",\"usage\":{\"input_tokens\":4,\"output_tokens\":1}}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"get_weather\",\"input\":{}}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"location\\\":\\\"Tokyo\\\"}\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":3}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"weather?"}]}],"tools":[{"functionDeclarations":[{"name":"get_weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/claude-3-5-sonnet:streamGenerateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	if !strings.Contains(bodyText, `"functionCall"`) {
		t.Fatalf("expected functionCall in Gemini stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "get_weather") {
		t.Fatalf("expected tool name in Gemini stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "Tokyo") {
		t.Fatalf("expected tool args in Gemini stream, got %q", bodyText)
	}
}

// Gemini responseMimeType / Schema → Anthropic 没有原生 JSON mode。测试只
// 验证 e2e 流通：上游返回 JSON 文本，gateway 包成 Gemini parts.text。
func TestE2E_GeminiInboundJSONModeToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_json",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": `{"city":"Tokyo","temp":22}`},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 4, "output_tokens": 8},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"weather Tokyo"}]}],"generationConfig":{"responseMimeType":"application/json","responseSchema":{"type":"object","properties":{"city":{"type":"string"},"temp":{"type":"integer"}}}}}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/claude-3-5-sonnet:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	candidates, _ := payload["candidates"].([]any)
	if len(candidates) == 0 {
		t.Fatalf("expected Gemini candidates, got %+v", payload)
	}
	parts, _ := candidates[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
	text, _ := parts[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, `"city":"Tokyo"`) {
		t.Fatalf("expected JSON content surfaced as Gemini text, got %q", text)
	}
}

// Gemini inlineData → Anthropic image content block (source.type=base64)。
func TestE2E_GeminiInboundVisionToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_vision",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": "an apple"},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 50, "output_tokens": 3},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"contents":[{"role":"user","parts":[{"text":"what is in this?"},{"inlineData":{"mimeType":"image/png","data":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkAAIAAAoAAv/lxKUAAAAASUVORK5CYII="}}]}]}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/claude-3-5-sonnet:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	// Anthropic 上游必须收到 messages[].content 数组里的 image content block
	messages, _ := gotBody["messages"].([]any)
	if len(messages) == 0 {
		t.Fatalf("expected Anthropic messages, got %+v", gotBody)
	}
	hasImage := false
	for _, m := range messages {
		mm, _ := m.(map[string]any)
		if blocks, ok := mm["content"].([]any); ok {
			for _, b := range blocks {
				bm, _ := b.(map[string]any)
				if bm["type"] == "image" {
					if src, ok := bm["source"].(map[string]any); ok {
						if src["type"] == "base64" && src["media_type"] == "image/png" {
							if data, _ := src["data"].(string); strings.HasPrefix(data, "iVBORw0KGgo") {
								hasImage = true
							}
						}
					}
				}
			}
		}
	}
	if !hasImage {
		t.Fatalf("expected Gemini inlineData translated to Anthropic image block, got %+v", messages)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	candidates, _ := payload["candidates"].([]any)
	if len(candidates) == 0 {
		t.Fatalf("expected Gemini candidates, got %+v", payload)
	}
}
