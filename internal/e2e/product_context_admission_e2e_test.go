package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// G7 Phase A e2e: gate assertions injected via SetIngressAssertions (no
// production data source exists yet) drive the ProductContextChecker
// through the full ingress→auth pipeline. Covers the §3 acceptance
// surface: warn observes-and-passes, unasserted/unknown always pass,
// enforce+env-on rejects with the correct 403 envelope on all three
// inbound protocols, and the upstream is never touched on a reject.

func newProductContextGateway(
	t *testing.T,
	upstreamURL string,
	events *reliabilityEventCapture,
	enforceEnv bool,
	assertions map[string]model.GateAssertion,
	keys map[string]*model.KeyMeta,
) http.Handler {
	t.Helper()
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:    "openai",
		UpstreamName:  "gpt-4o",
		BaseURL:       upstreamURL,
		Priority:      1,
		Capabilities:  e2eDefaultRouteCapabilities,
		OwnedBy:       "openai",
		ContextWindow: 128000,
		MaxOutput:     4096,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{
		ID: "pc-openai-key", ProviderID: "openai", Plaintext: "openai-secret",
		Status: model.PoolKeyStatusEnabled, Priority: 1,
	}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, events, nil, adapters, nil)

	chain := auth.NewChain()
	chain.Register(auth.NewKeyValidator(e2eTestHMACSecret, &e2eKeyStore{data: keys}))
	chain.Register(auth.NewStatusChecker())
	chain.Register(auth.NewProductContextChecker(enforceEnv))
	chain.Register(auth.NewModelPermissionChecker())

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, chain, ingress.ServerOptions{
		Catalog: catalog,
		Emitter: events,
	})
	srv.SetIngressAssertions(assertions)
	return srv.Handler()
}

func productContextStepFromEvent(t *testing.T, ev *model.RequestEvent) model.RequestEventDecisionStep {
	t.Helper()
	for _, step := range ev.Decision.Steps {
		if step.Component == "product_context" {
			return step
		}
	}
	t.Fatalf("RequestEvent carries no product_context decision step: %+v", ev.Decision.Steps)
	return model.RequestEventDecisionStep{}
}

func TestE2E_ProductContextAdmission_WarnMismatchObservesAndPasses(t *testing.T) {
	var upstreamCalls atomic.Int64
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-g7-warn", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "warn mode lets me through"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5}))
	}))
	defer up.Close()

	const token = "rk-g7-warn-pass"
	events := &reliabilityEventCapture{}
	// Global env gate ON — warn mode alone must still keep traffic flowing
	// (per-gate mode is the first of the two gates).
	gateway := newIPv4TestServer(t, newProductContextGateway(t, up.URL, events, true,
		map[string]model.GateAssertion{
			"POST /v1/chat/completions": {Products: []string{"pc_glm_coding"}, Mode: model.GateAssertionModeWarn},
		},
		map[string]*model.KeyMeta{
			e2eKeyHash(token): productRouteE2EKeyMeta("key-g7-warn", "pc_payg"),
		}))
	defer gateway.Close()

	status, body := postChatWithBearer(t, gateway.URL, token, "gpt-4o")
	if status != http.StatusOK {
		t.Fatalf("warn-mode mismatch must pass, status=%d body=%s", status, body)
	}
	if got := upstreamCalls.Load(); got != 1 {
		t.Fatalf("upstream calls=%d, want 1", got)
	}

	ev := waitForRequestEvents(t, events, 1)[0]
	step := productContextStepFromEvent(t, ev)
	if step.Result != auth.ProductContextOutcomeWarnMismatch {
		t.Fatalf("decision outcome=%q, want warn_mismatch (attrs=%+v)", step.Result, step.Attributes)
	}
	if step.Priority != model.EventPriorityCritical {
		t.Errorf("warn_mismatch priority=%q, want critical", step.Priority)
	}
	if got := step.Attributes["gate_pattern"]; got != "POST /v1/chat/completions" {
		t.Errorf("gate_pattern=%v", got)
	}
	if got := step.Attributes["key_product"]; got != "pc_payg" {
		t.Errorf("key_product=%v", got)
	}
	t.Logf("warn-mode evidence: status=%d outcome=%s attrs=%s body=%s",
		status, step.Result, mustJSONForLog(t, step.Attributes), body)
}

func TestE2E_ProductContextAdmission_UnassertedAndUnknownAlwaysPass(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-g7-pass", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5}))
	}))
	defer up.Close()

	const (
		paygToken        = "rk-g7-unasserted"
		productlessToken = "rk-g7-productless"
	)
	events := &reliabilityEventCapture{}
	// Env ON and the /v1/messages gate is enforce — but /v1/chat/completions
	// carries no assertion (unasserted) and the productless key hits the
	// asserted gate via a key that has no product_id (unknown). Both pass.
	gateway := newIPv4TestServer(t, newProductContextGateway(t, up.URL, events, true,
		map[string]model.GateAssertion{
			"POST /v1/chat/completions": {Products: []string{"pc_glm_coding"}, Mode: model.GateAssertionModeEnforce},
		},
		map[string]*model.KeyMeta{
			e2eKeyHash(paygToken):        productRouteE2EKeyMeta("key-g7-unassert", "pc_payg"),
			e2eKeyHash(productlessToken): productRouteE2EKeyMeta("key-g7-productless", ""),
		}))
	defer gateway.Close()

	// unknown: productless key through the ENFORCED gate, env on → passes.
	status, body := postChatWithBearer(t, gateway.URL, productlessToken, "gpt-4o")
	if status != http.StatusOK {
		t.Fatalf("productless key must never be rejected (R1), status=%d body=%s", status, body)
	}
	ev := waitForRequestEvents(t, events, 1)[0]
	step := productContextStepFromEvent(t, ev)
	if step.Result != auth.ProductContextOutcomeUnknown {
		t.Fatalf("outcome=%q, want unknown", step.Result)
	}
	t.Logf("unknown evidence: status=%d attrs=%s", status, mustJSONForLog(t, step.Attributes))

	// unasserted: same key/product mix but an EMPTY assertion index — the
	// gate is unasserted, so even env-on cannot make it reject (this is
	// exactly the production Phase A steady state).
	unassertedEvents := &reliabilityEventCapture{}
	unassertedGateway := newIPv4TestServer(t, newProductContextGateway(t, up.URL, unassertedEvents, true,
		nil,
		map[string]*model.KeyMeta{
			e2eKeyHash(paygToken): productRouteE2EKeyMeta("key-g7-unassert", "pc_payg"),
		}))
	defer unassertedGateway.Close()

	status, body = postChatWithBearer(t, unassertedGateway.URL, paygToken, "gpt-4o")
	if status != http.StatusOK {
		t.Fatalf("unasserted gate must pass, status=%d body=%s", status, body)
	}
	unassertedEv := waitForRequestEvents(t, unassertedEvents, 1)[0]
	unassertedStep := productContextStepFromEvent(t, unassertedEv)
	if unassertedStep.Result != auth.ProductContextOutcomeUnasserted {
		t.Fatalf("outcome=%q, want unasserted", unassertedStep.Result)
	}
	if unassertedStep.Priority != model.EventPriorityNormal {
		t.Errorf("unasserted priority=%q, want normal", unassertedStep.Priority)
	}
	t.Logf("unasserted evidence: status=%d attrs=%s", status, mustJSONForLog(t, unassertedStep.Attributes))
}

func TestE2E_ProductContextAdmission_EnforceModeEnvOffPasses(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-g7-envoff", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "env gate closed"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5}))
	}))
	defer up.Close()

	const token = "rk-g7-env-off"
	events := &reliabilityEventCapture{}
	// Per-gate mode enforce but env gate OFF → double-gate rule keeps traffic
	// flowing and downgrades the observation to warn_mismatch.
	gateway := newIPv4TestServer(t, newProductContextGateway(t, up.URL, events, false,
		map[string]model.GateAssertion{
			"POST /v1/chat/completions": {Products: []string{"pc_glm_coding"}, Mode: model.GateAssertionModeEnforce},
		},
		map[string]*model.KeyMeta{
			e2eKeyHash(token): productRouteE2EKeyMeta("key-g7-envoff", "pc_payg"),
		}))
	defer gateway.Close()

	status, body := postChatWithBearer(t, gateway.URL, token, "gpt-4o")
	if status != http.StatusOK {
		t.Fatalf("enforce-mode with env off must pass, status=%d body=%s", status, body)
	}
	ev := waitForRequestEvents(t, events, 1)[0]
	step := productContextStepFromEvent(t, ev)
	if step.Result != auth.ProductContextOutcomeWarnMismatch {
		t.Fatalf("outcome=%q, want warn_mismatch", step.Result)
	}
}

func TestE2E_ProductContextAdmission_EnforceRejects403AcrossProtocols(t *testing.T) {
	var upstreamCalls atomic.Int64
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer up.Close()

	const token = "rk-g7-enforce-reject"
	events := &reliabilityEventCapture{}
	gateway := newIPv4TestServer(t, newProductContextGateway(t, up.URL, events, true,
		map[string]model.GateAssertion{
			"POST /v1/chat/completions": {Products: []string{"pc_glm_coding"}, Mode: model.GateAssertionModeEnforce},
			"POST /v1/messages":         {Products: []string{"pc_glm_coding"}, Mode: model.GateAssertionModeEnforce},
			"POST /v1beta/models/":      {Products: []string{"pc_glm_coding"}, Mode: model.GateAssertionModeEnforce},
			"GET /v1/models":            {Products: []string{"pc_glm_coding"}, Mode: model.GateAssertionModeEnforce},
		},
		map[string]*model.KeyMeta{
			e2eKeyHash(token): productRouteE2EKeyMeta("key-g7-reject", "pc_payg"),
		}))
	defer gateway.Close()

	assertNoLeak := func(t *testing.T, body string) {
		t.Helper()
		if strings.Contains(body, "pc_glm_coding") || strings.Contains(body, "pc_payg") {
			t.Errorf("internal product IDs leaked to client wire: %s", body)
		}
	}

	// --- OpenAI inbound: flat error envelope ---
	status, body := postChatWithBearer(t, gateway.URL, token, "gpt-4o")
	if status != http.StatusForbidden {
		t.Fatalf("openai inbound status=%d body=%s, want 403", status, body)
	}
	var openaiPayload struct {
		Error struct {
			Type      string `json:"type"`
			Code      string `json:"code"`
			Message   string `json:"message"`
			RequestID string `json:"request_id"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &openaiPayload); err != nil {
		t.Fatalf("decode openai error body: %v (%s)", err, body)
	}
	if openaiPayload.Error.Type != "permission_error" || openaiPayload.Error.Code != "product_context_mismatch" {
		t.Fatalf("openai envelope type=%q code=%q, want permission_error/product_context_mismatch",
			openaiPayload.Error.Type, openaiPayload.Error.Code)
	}
	if openaiPayload.Error.Message == "" {
		t.Error("openai envelope message empty")
	}
	assertNoLeak(t, body)
	t.Logf("openai 403 evidence: %s", body)

	// Reject decision evidence rides the RequestEvent.
	ev := waitForRequestEvents(t, events, 1)[0]
	step := productContextStepFromEvent(t, ev)
	if step.Result != auth.ProductContextOutcomeReject {
		t.Fatalf("decision outcome=%q, want reject", step.Result)
	}
	if step.Priority != model.EventPriorityCritical {
		t.Errorf("reject priority=%q, want critical", step.Priority)
	}
	t.Logf("reject decision evidence: %s", mustJSONForLog(t, step.Attributes))

	// --- Anthropic inbound: type:error envelope ---
	status, body = postProductContextAnthropic(t, gateway.URL, token)
	if status != http.StatusForbidden {
		t.Fatalf("anthropic inbound status=%d body=%s, want 403", status, body)
	}
	var anthropicPayload struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &anthropicPayload); err != nil {
		t.Fatalf("decode anthropic error body: %v (%s)", err, body)
	}
	if anthropicPayload.Type != "error" {
		t.Errorf("anthropic outer type=%q, want error", anthropicPayload.Type)
	}
	if anthropicPayload.Error.Type != "permission_error" || anthropicPayload.Error.Code != "product_context_mismatch" {
		t.Fatalf("anthropic envelope type=%q code=%q, want permission_error/product_context_mismatch",
			anthropicPayload.Error.Type, anthropicPayload.Error.Code)
	}
	assertNoLeak(t, body)
	t.Logf("anthropic 403 evidence: %s", body)

	// --- Gemini inbound: google.rpc.Status envelope ---
	status, body = postProductContextGemini(t, gateway.URL, token)
	if status != http.StatusForbidden {
		t.Fatalf("gemini inbound status=%d body=%s, want 403", status, body)
	}
	var geminiPayload struct {
		Error struct {
			Code    int    `json:"code"`
			Status  string `json:"status"`
			Message string `json:"message"`
			Details []struct {
				Metadata map[string]any `json:"metadata"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &geminiPayload); err != nil {
		t.Fatalf("decode gemini error body: %v (%s)", err, body)
	}
	if geminiPayload.Error.Code != http.StatusForbidden || geminiPayload.Error.Status != "PERMISSION_DENIED" {
		t.Fatalf("gemini envelope code=%d status=%q, want 403/PERMISSION_DENIED",
			geminiPayload.Error.Code, geminiPayload.Error.Status)
	}
	foundGatewayCode := false
	for _, d := range geminiPayload.Error.Details {
		if d.Metadata["gateway_code"] == "product_context_mismatch" {
			foundGatewayCode = true
		}
	}
	if !foundGatewayCode {
		t.Errorf("gemini details missing gateway_code=product_context_mismatch: %s", body)
	}
	assertNoLeak(t, body)
	t.Logf("gemini 403 evidence: %s", body)

	// --- GET /v1/models runs the same chain via handleModels stamping ---
	status, body = productRouteGetModelsWithBearerPath(t, gateway.URL, "/v1/models", token)
	if status != http.StatusForbidden {
		t.Fatalf("GET /v1/models status=%d body=%s, want 403", status, body)
	}
	if !strings.Contains(body, `"product_context_mismatch"`) {
		t.Fatalf("GET /v1/models error body missing product_context_mismatch: %s", body)
	}
	assertNoLeak(t, body)
	t.Logf("models 403 evidence: %s", body)

	// A rejected request must never touch the upstream (fails before plan).
	if got := upstreamCalls.Load(); got != 0 {
		t.Fatalf("upstream calls=%d, want 0 — enforce reject leaked past auth", got)
	}
}

func postProductContextAnthropic(t *testing.T, gatewayURL, token string) (int, string) {
	t.Helper()
	body := `{"model":"claude-3-5-sonnet","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, gatewayURL+"/v1/messages", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build anthropic request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", token)
	req.Header.Set("anthropic-version", "2023-06-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("anthropic request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read anthropic body: %v", err)
	}
	return resp.StatusCode, strings.TrimSpace(string(respBody))
}

func postProductContextGemini(t *testing.T, gatewayURL, token string) (int, string) {
	t.Helper()
	body := `{"contents":[{"parts":[{"text":"hi"}]}]}`
	req, err := http.NewRequest(http.MethodPost,
		gatewayURL+"/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build gemini request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gemini request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read gemini body: %v", err)
	}
	return resp.StatusCode, strings.TrimSpace(string(respBody))
}
