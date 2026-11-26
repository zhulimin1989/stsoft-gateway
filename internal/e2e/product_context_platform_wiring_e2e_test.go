package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// G7 Phase B e2e: the publisher golden fixture JSON — the exact bytes the
// publisher writes to gw:platform:config — is fed through the gateway's
// production parsing lane (json.Unmarshal → ResolvePlatformWithDefaults →
// CompileIngressAssertions → SetIngressAssertions), then real HTTP traffic
// proves the checker observes warn_mismatch through the full ingress→auth
// pipeline, and a hot snapshot swap atomically replaces the index.
//
// g7GoldenPlatformConfigJSON is copied VERBATIM from publisher origin/test
// (5a1b959) contracts/golden/platform_config.g7_ingress_assertions.json —
// keep byte-identical to that file when the contract evolves.
const g7GoldenPlatformConfigJSON = `{
  "schema_version": 1,
  "revision": 1751400000000000,
  "platform_rpm": 60000,
  "platform_cc": 512,
  "default_provider_strategy": "weighted",
  "default_timeout_ms": 30000,
  "stream_timeout_ms": 300000,
  "first_token_timeout_ms": 15000,
  "attempt_timeout_ms": 60000,
  "max_body_size": 10485760,
  "max_fallback_depth": 3,
  "ingress_product_assertions": [
    {
      "pattern": "POST /api/coding/paas/v4/chat/completions",
      "allowed_products": ["pc_glm_coding"],
      "mode": "warn"
    },
    {
      "pattern": "POST /v1/messages",
      "allowed_products": ["pc_payg", "pc_glm_coding", "pc_kimi_coding"],
      "mode": "enforce"
    },
    {
      "pattern": "GET /v1/models",
      "allowed_products": ["pc_payg"]
    }
  ]
}`

// compileGoldenPlatformAssertions runs the golden bytes through the same
// lane production uses: unmarshal → per-field merge with defaults →
// compile. Returns the compiled index ready for SetIngressAssertions.
func compileGoldenPlatformAssertions(t *testing.T) map[string]model.GateAssertion {
	t.Helper()
	raw := []byte(g7GoldenPlatformConfigJSON)
	var redisCfg configsync.PlatformConfig
	if err := json.Unmarshal(raw, &redisCfg); err != nil {
		t.Fatalf("unmarshal golden platform config: %v", err)
	}
	resolved, _ := configsync.ResolvePlatformWithDefaults(&redisCfg, raw, nil)
	if len(resolved.IngressProductAssertions) != 3 {
		t.Fatalf("resolved assertions = %d entries, want 3: %+v",
			len(resolved.IngressProductAssertions), resolved.IngressProductAssertions)
	}
	index := configsync.CompileIngressAssertions(resolved.IngressProductAssertions)
	if len(index) != 3 {
		t.Fatalf("compiled index = %d entries, want 3: %+v", len(index), index)
	}
	return index
}

// newPlatformWiredProductContextGateway mirrors newProductContextGateway
// but returns the *ingress.Server so tests can drive hot snapshot swaps
// (SetIngressAssertions) mid-flight — exactly what the platform_update
// lane does in production.
func newPlatformWiredProductContextGateway(
	t *testing.T,
	upstreamURL string,
	events *reliabilityEventCapture,
	enforceEnv bool,
	keys map[string]*model.KeyMeta,
) *ingress.Server {
	t.Helper()
	// Provider "zhipu": the e2e provider snapshot helper grants it the
	// glm+glm_coding protocol bindings, which the coding gate's inbound
	// protocol (glm_coding) needs to resolve a binding. Body shape stays
	// OpenAI-compatible, so the plain openai-format upstream fake serves it.
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:    "zhipu",
		UpstreamName:  "gpt-4o",
		BaseURL:       upstreamURL,
		Priority:      1,
		Capabilities:  e2eDefaultRouteCapabilities,
		OwnedBy:       "zhipu",
		ContextWindow: 128000,
		MaxOutput:     4096,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("zhipu", []model.PoolKey{{
		ID: "pc-zhipu-key", ProviderID: "zhipu", Plaintext: "zhipu-secret",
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

	return ingress.NewServer(testGatewayConfig(), dispatcher, chain, ingress.ServerOptions{
		Catalog: catalog,
		Emitter: events,
	})
}

// postCodingChatWithBearer drives the GLM coding gate — golden fixture
// entry 1, decoder pattern "POST /api/coding/paas/v4/chat/completions"
// (OpenAI-compatible body shape).
func postCodingChatWithBearer(t *testing.T, gatewayURL, token, modelID string) (int, string) {
	t.Helper()
	body := `{"model":"` + modelID + `","messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, gatewayURL+"/api/coding/paas/v4/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build coding chat request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("coding chat request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read coding chat body: %v", err)
	}
	return resp.StatusCode, strings.TrimSpace(string(respBody))
}

func TestE2E_G7PhaseB_GoldenPlatformConfig_WarnMismatchAndHotSwap(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-g7-pb", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "golden fixture wired"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5}))
	}))
	defer up.Close()

	const token = "rk-g7-pb-golden"
	events := &reliabilityEventCapture{}
	// pc_payg key hitting the coding gate: the golden fixture asserts that
	// gate serves only pc_glm_coding, mode=warn — so even with the global
	// env gate ON the request must pass while recording warn_mismatch.
	srv := newPlatformWiredProductContextGateway(t, up.URL, events, true,
		map[string]*model.KeyMeta{
			e2eKeyHash(token): productRouteE2EKeyMeta("key-g7-pb", "pc_payg"),
		})
	srv.SetIngressAssertions(compileGoldenPlatformAssertions(t))
	gateway := newIPv4TestServer(t, srv.Handler())
	defer gateway.Close()

	// --- 1. Golden assertions live: warn_mismatch observed, request 200 ---
	status, body := postCodingChatWithBearer(t, gateway.URL, token, "gpt-4o")
	if status != http.StatusOK {
		t.Fatalf("warn-mode coding gate must pass, status=%d body=%s", status, body)
	}
	ev := waitForRequestEvents(t, events, 1)[0]
	step := productContextStepFromEvent(t, ev)
	if step.Result != auth.ProductContextOutcomeWarnMismatch {
		t.Fatalf("outcome=%q, want warn_mismatch (attrs=%+v)", step.Result, step.Attributes)
	}
	if got := step.Attributes["gate_pattern"]; got != "POST /api/coding/paas/v4/chat/completions" {
		t.Errorf("gate_pattern=%v, want the coding decoder pattern", got)
	}
	if got := step.Attributes["key_product"]; got != "pc_payg" {
		t.Errorf("key_product=%v, want pc_payg", got)
	}
	t.Logf("golden fixture warn evidence: status=%d outcome=%s attrs=%s",
		status, step.Result, mustJSONForLog(t, step.Attributes))

	// --- 2. Hot swap: new payload allows pc_payg on the coding gate ⇒ the
	// index is replaced atomically and the same key now records match. ---
	swapped := configsync.CompileIngressAssertions([]configsync.IngressProductAssertion{
		{Pattern: "POST /api/coding/paas/v4/chat/completions", AllowedProducts: []string{"pc_payg"}, Mode: "warn"},
	})
	srv.SetIngressAssertions(swapped)

	status, body = postCodingChatWithBearer(t, gateway.URL, token, "gpt-4o")
	if status != http.StatusOK {
		t.Fatalf("post-swap request must pass, status=%d body=%s", status, body)
	}
	ev = waitForRequestEvents(t, events, 2)[1]
	step = productContextStepFromEvent(t, ev)
	if step.Result != auth.ProductContextOutcomeMatch {
		t.Fatalf("post-swap outcome=%q, want match (attrs=%+v)", step.Result, step.Attributes)
	}

	// --- 3. Publisher rollback: payload without the field ⇒ nil ⇒ index
	// cleared ⇒ gate reverts to unasserted (pre-G7 behavior). ---
	var rollback configsync.PlatformConfig
	if err := json.Unmarshal([]byte(`{"platform_rpm":60000}`), &rollback); err != nil {
		t.Fatalf("unmarshal rollback payload: %v", err)
	}
	srv.SetIngressAssertions(configsync.CompileIngressAssertions(rollback.IngressProductAssertions))

	status, body = postCodingChatWithBearer(t, gateway.URL, token, "gpt-4o")
	if status != http.StatusOK {
		t.Fatalf("post-rollback request must pass, status=%d body=%s", status, body)
	}
	ev = waitForRequestEvents(t, events, 3)[2]
	step = productContextStepFromEvent(t, ev)
	if step.Result != auth.ProductContextOutcomeUnasserted {
		t.Fatalf("post-rollback outcome=%q, want unasserted (attrs=%+v)", step.Result, step.Attributes)
	}
	t.Logf("hot-swap + rollback evidence: final outcome=%s", step.Result)
}
