package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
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

type productRouteUpstreamCall struct {
	Path  string
	Model string
	Auth  string
}

type productRouteUpstreamRecorder struct {
	mu    sync.Mutex
	calls []productRouteUpstreamCall
}

func (r *productRouteUpstreamRecorder) record(call productRouteUpstreamCall) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *productRouteUpstreamRecorder) snapshot() []productRouteUpstreamCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]productRouteUpstreamCall, len(r.calls))
	copy(out, r.calls)
	return out
}

func (r *productRouteUpstreamRecorder) Do(_ context.Context, plan model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	upstreamModel := plan.UpstreamModel
	if upstreamModel == "" {
		upstreamModel = plan.LogicalModel
	}
	auth := ""
	if plan.APIKey != "" {
		auth = "Bearer " + plan.APIKey
	}
	r.record(productRouteUpstreamCall{
		Path:  "/v1/chat/completions",
		Model: upstreamModel,
		Auth:  auth,
	})
	body, err := json.Marshal(openAIChatCompletionResponse("chatcmpl-route-isolation", upstreamModel, []any{
		map[string]any{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": "route graph isolation ok"},
			"finish_reason": "stop",
		},
	}, map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5}))
	if err != nil {
		return &model.UpstreamResult{StatusCode: http.StatusInternalServerError, Error: err}
	}
	return &model.UpstreamResult{
		Success:    true,
		StatusCode: http.StatusOK,
		Body:       body,
		Headers:    map[string]string{"Content-Type": "application/json"},
	}
}

func (r *productRouteUpstreamRecorder) Stream(ctx context.Context, plan model.AttemptPlan, rc *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return r.Do(ctx, plan, rc)
}

func TestE2E_ProductRouteEnforceModelsAndDispatchEvidence(t *testing.T) {
	const (
		enforceToken = "rk-product-enforce"
		shadowToken  = "rk-product-shadow"
		legacyToken  = "rk-product-legacy"
	)

	recorder := &productRouteUpstreamRecorder{}
	upstream := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		recorder.record(productRouteUpstreamCall{
			Path:  r.URL.Path,
			Model: body.Model,
			Auth:  r.Header.Get("Authorization"),
		})
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-route-graph", body.Model, []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "route graph ok"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5}))
	}))
	defer upstream.Close()

	events := &reliabilityEventCapture{}
	gateway := newIPv4TestServer(t, newProductRouteEnforceGateway(t, upstream.URL, events, enforceToken, shadowToken, legacyToken))
	defer gateway.Close()

	status, body := productRouteGetModelsWithBearerPath(t, gateway.URL, "/v1/models", enforceToken)
	if status != http.StatusOK {
		t.Fatalf("enforce /v1/models status=%d body=%s", status, body)
	}
	enforceIDs := modelIDsFromDedicatedPassthroughBody(t, body)
	if !stringSlicesE2EEqual(enforceIDs, []string{"gpt-allowed"}) {
		t.Fatalf("enforce /v1/models ids=%v want [gpt-allowed] body=%s", enforceIDs, body)
	}
	t.Logf("enforce /v1/models response: status=%d ids=%v body=%s", status, enforceIDs, body)

	for _, path := range []string{"/models", "/v1/v1/models"} {
		status, body = productRouteGetModelsWithBearerPath(t, gateway.URL, path, enforceToken)
		if status != http.StatusOK {
			t.Fatalf("enforce %s status=%d body=%s", path, status, body)
		}
		ids := modelIDsFromDedicatedPassthroughBody(t, body)
		if !stringSlicesE2EEqual(ids, []string{"gpt-allowed"}) {
			t.Fatalf("enforce %s ids=%v want [gpt-allowed] body=%s", path, ids, body)
		}
		t.Logf("compat %s response: status=%d ids=%v body=%s", path, status, ids, body)
	}

	beforeCalls := len(recorder.snapshot())
	status, body = postChatWithBearer(t, gateway.URL, enforceToken, "gpt-removed")
	if status != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"no_available_provider"`) {
		t.Fatalf("enforce removed model status=%d body=%s", status, body)
	}
	if afterCalls := len(recorder.snapshot()); afterCalls != beforeCalls {
		t.Fatalf("enforce removed model must not call upstream, before=%d after=%d calls=%+v", beforeCalls, afterCalls, recorder.snapshot())
	}
	rejectEvent := waitForRequestEvents(t, events, 1)[0]
	if rejectEvent.Error == nil {
		t.Fatalf("removed model RequestEvent must carry error: %+v", rejectEvent)
	}
	if got := rejectEvent.Error.RejectAttrs["reason"]; got != string(routing.ReasonProductRouteFailClosed) {
		t.Fatalf("RequestEvent reject reason=%v want %s attrs=%+v", got, routing.ReasonProductRouteFailClosed, rejectEvent.Error.RejectAttrs)
	}
	if got := rejectEvent.Error.RejectAttrs["error_code"]; got != routing.ProductRouteModelNotAllowed {
		t.Fatalf("RequestEvent route error_code=%v want %s attrs=%+v", got, routing.ProductRouteModelNotAllowed, rejectEvent.Error.RejectAttrs)
	}
	t.Logf("enforce removed chat response: status=%d body=%s", status, body)
	t.Logf("enforce removed RequestEvent: error_code=%s reject_reason=%v route_error_code=%v reject_attrs=%s",
		rejectEvent.Error.Code,
		rejectEvent.Error.RejectAttrs["reason"],
		rejectEvent.Error.RejectAttrs["error_code"],
		mustJSONForLog(t, rejectEvent.Error.RejectAttrs),
	)

	status, body = postChatWithBearer(t, gateway.URL, enforceToken, "gpt-allowed")
	if status != http.StatusOK {
		t.Fatalf("enforce allowed model status=%d body=%s", status, body)
	}
	assertLatestProductRouteCall(t, recorder, productRouteUpstreamCall{
		Path:  "/v1/chat/completions",
		Model: "gpt-allowed",
		Auth:  "Bearer pc-allowed-secret",
	})
	allowedEvent := waitForRequestEvents(t, events, 2)[1]
	t.Logf("enforce allowed chat response: status=%d body=%s", status, body)
	t.Logf("enforce allowed RequestEvent: provider=%s upstream_model=%s status=%s reason=%s",
		allowedEvent.Request.ProviderID,
		allowedEvent.Request.UpstreamModel,
		allowedEvent.Usage.Status,
		allowedEvent.Decision.ReasonCode,
	)

	status, body = productRouteGetModelsWithBearerPath(t, gateway.URL, "/v1/models", shadowToken)
	if status != http.StatusOK {
		t.Fatalf("shadow /v1/models status=%d body=%s", status, body)
	}
	shadowIDs := modelIDsFromDedicatedPassthroughBody(t, body)
	if !stringSlicesE2EEqual(shadowIDs, []string{"gpt-allowed", "gpt-removed"}) {
		t.Fatalf("shadow /v1/models ids=%v want all catalog body=%s", shadowIDs, body)
	}
	t.Logf("shadow /v1/models response: status=%d ids=%v body=%s", status, shadowIDs, body)

	status, body = postChatWithBearer(t, gateway.URL, shadowToken, "gpt-removed")
	if status != http.StatusOK {
		t.Fatalf("shadow removed model should dispatch, status=%d body=%s", status, body)
	}
	assertLatestProductRouteCall(t, recorder, productRouteUpstreamCall{
		Path:  "/v1/chat/completions",
		Model: "gpt-removed",
		Auth:  "Bearer pc-removed-secret",
	})
	shadowEvent := waitForRequestEvents(t, events, 3)[2]
	t.Logf("shadow removed chat response: status=%d body=%s", status, body)
	t.Logf("shadow removed RequestEvent: provider=%s upstream_model=%s status=%s",
		shadowEvent.Request.ProviderID,
		shadowEvent.Request.UpstreamModel,
		shadowEvent.Usage.Status,
	)

	status, body = productRouteGetModelsWithBearerPath(t, gateway.URL, "/v1/models", legacyToken)
	if status != http.StatusOK {
		t.Fatalf("legacy /v1/models status=%d body=%s", status, body)
	}
	legacyIDs := modelIDsFromDedicatedPassthroughBody(t, body)
	if !stringSlicesE2EEqual(legacyIDs, []string{"gpt-allowed", "gpt-removed"}) {
		t.Fatalf("legacy /v1/models ids=%v want all catalog body=%s", legacyIDs, body)
	}
	t.Logf("legacy /v1/models response: status=%d ids=%v body=%s", status, legacyIDs, body)
}

func TestE2E_ProductRouteIndexIsolationWithRejectedProduct(t *testing.T) {
	const (
		paygToken  = "rk-product-payg"
		badToken   = "rk-product-bad"
		otherToken = "rk-product-other"
	)

	recorder := &productRouteUpstreamRecorder{}
	events := &reliabilityEventCapture{}
	index := mustProductRouteIsolationE2EIndex(t)
	rejections := index.Rejections()
	if len(rejections) != 1 {
		t.Fatalf("index rejections=%+v, want one codingplan-resale rejection", rejections)
	}
	t.Logf("route index rejection evidence: %s", mustJSONForLog(t, rejections[0]))

	gateway := newProductRouteIsolationGateway(t, events, index, recorder, paygToken, badToken, otherToken)

	status, body := productRouteGetModelsWithBearerHandler(t, gateway, "/v1/models", paygToken)
	if status != http.StatusOK {
		t.Fatalf("PAYG /v1/models status=%d body=%s", status, body)
	}
	paygIDs := modelIDsFromDedicatedPassthroughBody(t, body)
	if !stringSlicesE2EEqual(paygIDs, []string{"gpt-allowed"}) {
		t.Fatalf("PAYG /v1/models ids=%v want [gpt-allowed] body=%s", paygIDs, body)
	}
	t.Logf("PAYG /v1/models response: status=%d ids=%v body=%s", status, paygIDs, body)

	beforeCalls := len(recorder.snapshot())
	status, body = postChatWithBearerHandler(t, gateway, paygToken, "gpt-removed")
	if status != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"no_available_provider"`) {
		t.Fatalf("PAYG removed-model chat status=%d body=%s", status, body)
	}
	if afterCalls := len(recorder.snapshot()); afterCalls != beforeCalls {
		t.Fatalf("PAYG removed model must not call upstream, before=%d after=%d calls=%+v", beforeCalls, afterCalls, recorder.snapshot())
	}
	paygEvent := waitForRequestEvents(t, events, 1)[0]
	if paygEvent.Error == nil {
		t.Fatalf("PAYG removed-model RequestEvent must carry error: %+v", paygEvent)
	}
	if got := paygEvent.Error.RejectAttrs["reason"]; got != string(routing.ReasonProductRouteFailClosed) {
		t.Fatalf("PAYG removed-model reason=%v want %s attrs=%+v", got, routing.ReasonProductRouteFailClosed, paygEvent.Error.RejectAttrs)
	}
	if got := paygEvent.Error.RejectAttrs["error_code"]; got != routing.ProductRouteModelNotAllowed {
		t.Fatalf("PAYG removed-model route error_code=%v want %s attrs=%+v", got, routing.ProductRouteModelNotAllowed, paygEvent.Error.RejectAttrs)
	}
	t.Logf("PAYG removed-model chat response: status=%d body=%s", status, body)
	t.Logf("PAYG removed-model RequestEvent: error_code=%s reject_attrs=%s",
		paygEvent.Error.Code,
		mustJSONForLog(t, paygEvent.Error.RejectAttrs),
	)

	beforeCalls = len(recorder.snapshot())
	status, body = postChatWithBearerHandler(t, gateway, badToken, "gpt-allowed")
	if status != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"no_available_provider"`) {
		t.Fatalf("rejected product chat status=%d body=%s", status, body)
	}
	if afterCalls := len(recorder.snapshot()); afterCalls != beforeCalls {
		t.Fatalf("rejected product must not call upstream, before=%d after=%d calls=%+v", beforeCalls, afterCalls, recorder.snapshot())
	}
	badEvent := waitForRequestEvents(t, events, 2)[1]
	if badEvent.Error == nil {
		t.Fatalf("rejected product RequestEvent must carry error: %+v", badEvent)
	}
	if got := badEvent.Error.RejectAttrs["reason"]; got != string(routing.ReasonProductRouteFailClosed) {
		t.Fatalf("rejected product reason=%v want %s attrs=%+v", got, routing.ReasonProductRouteFailClosed, badEvent.Error.RejectAttrs)
	}
	if got := badEvent.Error.RejectAttrs["error_code"]; got != routing.ProductRoutePolicyRejected {
		t.Fatalf("rejected product route error_code=%v want %s attrs=%+v", got, routing.ProductRoutePolicyRejected, badEvent.Error.RejectAttrs)
	}
	t.Logf("rejected product chat response: status=%d body=%s", status, body)
	t.Logf("rejected product RequestEvent: error_code=%s reject_attrs=%s",
		badEvent.Error.Code,
		mustJSONForLog(t, badEvent.Error.RejectAttrs),
	)

	status, body = productRouteGetModelsWithBearerHandler(t, gateway, "/v1/models", badToken)
	if status != http.StatusOK {
		t.Fatalf("rejected product /v1/models status=%d body=%s", status, body)
	}
	badIDs := modelIDsFromDedicatedPassthroughBody(t, body)
	if len(badIDs) != 0 {
		t.Fatalf("rejected product /v1/models ids=%v want empty body=%s", badIDs, body)
	}
	t.Logf("rejected product /v1/models response: status=%d ids=%v body=%s", status, badIDs, body)

	status, body = productRouteGetModelsWithBearerHandler(t, gateway, "/v1/models", otherToken)
	if status != http.StatusOK {
		t.Fatalf("unrelated product /v1/models status=%d body=%s", status, body)
	}
	otherIDs := modelIDsFromDedicatedPassthroughBody(t, body)
	if !stringSlicesE2EEqual(otherIDs, []string{"gpt-allowed", "gpt-removed"}) {
		t.Fatalf("unrelated product /v1/models ids=%v want full catalog body=%s", otherIDs, body)
	}
	t.Logf("unrelated product /v1/models response: status=%d ids=%v body=%s", status, otherIDs, body)

	status, body = postChatWithBearerHandler(t, gateway, otherToken, "gpt-removed")
	if status != http.StatusOK {
		t.Fatalf("unrelated product removed model should dispatch, status=%d body=%s", status, body)
	}
	assertLatestProductRouteCall(t, recorder, productRouteUpstreamCall{
		Path:  "/v1/chat/completions",
		Model: "gpt-removed",
		Auth:  "Bearer pc-removed-secret",
	})
	otherEvent := waitForRequestEvents(t, events, 3)[2]
	t.Logf("unrelated product chat response: status=%d body=%s", status, body)
	t.Logf("unrelated product RequestEvent: provider=%s upstream_model=%s status=%s",
		otherEvent.Request.ProviderID,
		otherEvent.Request.UpstreamModel,
		otherEvent.Usage.Status,
	)
}

func newProductRouteEnforceGateway(t *testing.T, upstreamURL string, events *reliabilityEventCapture, enforceToken, shadowToken, legacyToken string) http.Handler {
	t.Helper()
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-allowed", []model.ModelRoute{{
		ProviderID:    "pc_allowed",
		UpstreamName:  "gpt-allowed",
		BaseURL:       upstreamURL,
		Priority:      1,
		Capabilities:  e2eDefaultRouteCapabilities,
		OwnedBy:       "openai",
		ContextWindow: 128000,
		MaxOutput:     4096,
	}})
	catalog.InjectSingleModel("gpt-removed", []model.ModelRoute{{
		ProviderID:    "pc_removed",
		UpstreamName:  "gpt-removed",
		BaseURL:       upstreamURL,
		Priority:      1,
		Capabilities:  e2eDefaultRouteCapabilities,
		OwnedBy:       "openai",
		ContextWindow: 128000,
		MaxOutput:     4096,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("pc_allowed", []model.PoolKey{{ID: "pc-allowed-key", ProviderID: "pc_allowed", Plaintext: "pc-allowed-secret", Status: model.PoolKeyStatusEnabled, Priority: 1}})
	pool.SetProviderKeys("pc_removed", []model.PoolKey{{ID: "pc-removed-key", ProviderID: "pc_removed", Plaintext: "pc-removed-secret", Status: model.PoolKeyStatusEnabled, Priority: 1}})

	index := mustProductRouteE2EIndex(t)
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	planner.SetProductRouteIndex(index)
	planner.SetProductRouteEnforceEnabled(true)

	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, events, nil, adapters, nil)

	store := &e2eKeyStore{data: map[string]*model.KeyMeta{
		e2eKeyHash(enforceToken): productRouteE2EKeyMeta("key-enforce", "prod_enforce"),
		e2eKeyHash(shadowToken):  productRouteE2EKeyMeta("key-shadow", "prod_shadow"),
		e2eKeyHash(legacyToken):  productRouteE2EKeyMeta("key-legacy", ""),
	}}
	chain := auth.NewChain()
	chain.Register(auth.NewKeyValidator(e2eTestHMACSecret, store))
	chain.Register(auth.NewStatusChecker())
	chain.Register(auth.NewModelPermissionChecker())

	return ingress.NewServer(testGatewayConfig(), dispatcher, chain, ingress.ServerOptions{
		Catalog:                    catalog,
		Emitter:                    events,
		ProductRouteIndex:          index,
		ProductRouteEnforceEnabled: true,
	}).Handler()
}

func newProductRouteIsolationGateway(t *testing.T, events *reliabilityEventCapture, index *configsync.ProductRouteIndex, transport upstream.Transport, paygToken, badToken, otherToken string) http.Handler {
	t.Helper()
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-allowed", []model.ModelRoute{{
		ProviderID:    "pc_allowed",
		UpstreamName:  "gpt-allowed",
		BaseURL:       "https://inprocess-upstream.test",
		Priority:      1,
		Capabilities:  e2eDefaultRouteCapabilities,
		OwnedBy:       "openai",
		ContextWindow: 128000,
		MaxOutput:     4096,
	}})
	catalog.InjectSingleModel("gpt-removed", []model.ModelRoute{{
		ProviderID:    "pc_removed",
		UpstreamName:  "gpt-removed",
		BaseURL:       "https://inprocess-upstream.test",
		Priority:      1,
		Capabilities:  e2eDefaultRouteCapabilities,
		OwnedBy:       "openai",
		ContextWindow: 128000,
		MaxOutput:     4096,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("pc_allowed", []model.PoolKey{{ID: "pc-allowed-key", ProviderID: "pc_allowed", Plaintext: "pc-allowed-secret", Status: model.PoolKeyStatusEnabled, Priority: 1}})
	pool.SetProviderKeys("pc_removed", []model.PoolKey{{ID: "pc-removed-key", ProviderID: "pc_removed", Plaintext: "pc-removed-secret", Status: model.PoolKeyStatusEnabled, Priority: 1}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	planner.SetProductRouteIndex(index)
	planner.SetProductRouteEnforceEnabled(true)

	adapters := testAdapterRegistry()
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, events, nil, adapters, nil)

	store := &e2eKeyStore{data: map[string]*model.KeyMeta{
		e2eKeyHash(paygToken):  productRouteE2EKeyMeta("key-payg", "prod_payg"),
		e2eKeyHash(badToken):   productRouteE2EKeyMeta("key-bad", "codingplan-resale"),
		e2eKeyHash(otherToken): productRouteE2EKeyMeta("key-other", "prod_other"),
	}}
	chain := auth.NewChain()
	chain.Register(auth.NewKeyValidator(e2eTestHMACSecret, store))
	chain.Register(auth.NewStatusChecker())
	chain.Register(auth.NewModelPermissionChecker())

	return ingress.NewServer(testGatewayConfig(), dispatcher, chain, ingress.ServerOptions{
		Catalog:                    catalog,
		Emitter:                    events,
		ProductRouteIndex:          index,
		ProductRouteEnforceEnabled: true,
	}).Handler()
}

func productRouteE2EKeyMeta(keyID, productID string) *model.KeyMeta {
	scopeAttrs := map[string]string{"user_id": "user_route"}
	if productID != "" {
		scopeAttrs["product_id"] = productID
	}
	return &model.KeyMeta{
		KeyID:      keyID,
		Status:     model.KeyStatusActive,
		ScopeAttrs: scopeAttrs,
	}
}

func mustProductRouteE2EIndex(t *testing.T) *configsync.ProductRouteIndex {
	t.Helper()
	cfg := &configsync.GatewayConfig{
		Providers: map[string]configsync.ProviderInfo{
			"pc_allowed": {ID: "pc_allowed"},
			"pc_removed": {ID: "pc_removed"},
		},
		Routes: map[string]configsync.RouteConfig{
			"gpt-allowed": {ModelID: "gpt-allowed", Providers: []configsync.RouteEntry{{ProviderID: "pc_allowed"}}},
			"gpt-removed": {ModelID: "gpt-removed", Providers: []configsync.RouteEntry{{ProviderID: "pc_removed"}}},
		},
		KeyPools: map[string]configsync.KeyPoolConfig{
			"pc_allowed": {Meta: configsync.KeyPoolMeta{ProviderID: "pc_allowed"}},
			"pc_removed": {Meta: configsync.KeyPoolMeta{ProviderID: "pc_removed"}},
		},
		ProductPolicies: map[string]configsync.ProductRuntimePolicy{
			"prod_enforce": productRouteE2EPolicy("prod_enforce", configsync.ProductRouteEnforcementEnforce),
			"prod_shadow":  productRouteE2EPolicy("prod_shadow", configsync.ProductRouteEnforcementShadow),
		},
	}
	index, err := configsync.CompileProductRouteIndex(cfg)
	if err != nil {
		t.Fatalf("CompileProductRouteIndex: %v", err)
	}
	if rejections := index.Rejections(); len(rejections) > 0 {
		t.Fatalf("unexpected route graph rejections: %+v", rejections)
	}
	return index
}

func mustProductRouteIsolationE2EIndex(t *testing.T) *configsync.ProductRouteIndex {
	t.Helper()
	cfg := &configsync.GatewayConfig{
		Providers: map[string]configsync.ProviderInfo{
			"pc_allowed": {ID: "pc_allowed"},
			"pc_removed": {ID: "pc_removed"},
		},
		Routes: map[string]configsync.RouteConfig{
			"gpt-allowed": {ModelID: "gpt-allowed", Providers: []configsync.RouteEntry{{ProviderID: "pc_allowed"}}},
			"gpt-removed": {ModelID: "gpt-removed", Providers: []configsync.RouteEntry{{ProviderID: "pc_removed"}}},
		},
		KeyPools: map[string]configsync.KeyPoolConfig{
			"pc_allowed": {Meta: configsync.KeyPoolMeta{ProviderID: "pc_allowed"}},
			"pc_removed": {Meta: configsync.KeyPoolMeta{ProviderID: "pc_removed"}},
		},
		ProductPolicies: map[string]configsync.ProductRuntimePolicy{
			"prod_payg":         productRouteE2EPolicy("prod_payg", configsync.ProductRouteEnforcementEnforce),
			"codingplan-resale": productRouteRejectedE2EPolicy("codingplan-resale"),
		},
	}
	index, err := configsync.CompileProductRouteIndex(cfg)
	if err != nil {
		t.Fatalf("CompileProductRouteIndex: %v", err)
	}
	if _, ok := index.Get("prod_payg"); !ok {
		t.Fatalf("prod_payg graph missing; rejections=%+v", index.Rejections())
	}
	rej, ok := index.ProductFailClosed("codingplan-resale")
	if !ok {
		t.Fatalf("codingplan-resale must be fail-closed; rejections=%+v", index.Rejections())
	}
	if rej.BadProviderID != "pc_missing" {
		t.Fatalf("BadProviderID=%q, want pc_missing; rejection=%+v", rej.BadProviderID, rej)
	}
	return index
}

func productRouteE2EPolicy(productID, enforcement string) configsync.ProductRuntimePolicy {
	return configsync.ProductRuntimePolicy{
		SchemaVersion:         configsync.ProductRuntimePolicySchemaVersion,
		ProductID:             productID,
		Status:                "active",
		Revision:              3001,
		RouteGraphRequired:    true,
		RouteGraphEnforcement: enforcement,
		RouteGraph: configsync.ProductRouteGraph{
			SchemaVersion: configsync.ProductRouteGraphSchemaVersion,
			DefaultTarget: configsync.ProductRouteTarget{
				TargetType: configsync.ProductRouteTargetProductChannel,
				TargetID:   "pc_allowed",
			},
			ProductChannels: []configsync.ProductRouteChannel{{
				ID:            "pc_allowed",
				ChannelID:     "ch_allowed",
				ProviderID:    "pc_allowed",
				Status:        "active",
				AllowedModels: []string{"gpt-allowed"},
				Priority:      1,
				Weight:        100,
			}},
			Assignments: []configsync.ProductRouteAssignment{{
				ID:           "assign-user",
				ProductID:    productID,
				SubjectType:  configsync.ProductRouteSubjectUser,
				SubjectID:    "user_route",
				ModelPattern: "*",
				TargetType:   configsync.ProductRouteTargetProductChannel,
				TargetID:     "pc_allowed",
				Mode:         configsync.ProductRouteAssignmentOnly,
				Priority:     1,
			}},
		},
	}
}

func productRouteRejectedE2EPolicy(productID string) configsync.ProductRuntimePolicy {
	policy := productRouteE2EPolicy(productID, configsync.ProductRouteEnforcementEnforce)
	policy.RouteGraph.ProductChannels[0].ProviderID = "pc_missing"
	return policy
}

func productRouteGetModelsWithBearerPath(t *testing.T, gatewayURL, path, token string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, gatewayURL+path, nil)
	if err != nil {
		t.Fatalf("new models request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("models request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read models body: %v", err)
	}
	return resp.StatusCode, strings.TrimSpace(string(body))
}

func productRouteGetModelsWithBearerHandler(t *testing.T, handler http.Handler, path, token string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	return resp.Code, strings.TrimSpace(resp.Body.String())
}

func postChatWithBearerHandler(t *testing.T, handler http.Handler, token, modelID string) (int, string) {
	t.Helper()
	body := `{"model":"` + modelID + `","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	return resp.Code, strings.TrimSpace(resp.Body.String())
}

func assertLatestProductRouteCall(t *testing.T, recorder *productRouteUpstreamRecorder, want productRouteUpstreamCall) {
	t.Helper()
	calls := recorder.snapshot()
	if len(calls) == 0 {
		t.Fatal("no upstream calls recorded")
	}
	got := calls[len(calls)-1]
	if got.Path != want.Path || got.Model != want.Model || got.Auth != want.Auth {
		t.Fatalf("latest upstream call mismatch\n got: %+v\nwant: %+v\nall: %+v", got, want, calls)
	}
}

func stringSlicesE2EEqual(a, b []string) bool {
	a = append([]string(nil), a...)
	b = append([]string(nil), b...)
	sort.Strings(a)
	sort.Strings(b)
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

func mustJSONForLog(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal log value: %v", err)
	}
	return string(data)
}
