package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/runtime"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

type captureEventEmitter struct {
	usage   []*model.UsageEvent
	request []*model.RequestEvent
	ops     []*model.OpsEvent
}

type stubRequestFinalizer struct {
	settlement string
	calls      int
}

func (s *stubRequestFinalizer) Finalize(_ context.Context, _ *model.RequestContext) string {
	s.calls++
	if s.settlement == "" {
		return "skipped"
	}
	return s.settlement
}

func (e *captureEventEmitter) EmitUsage(event *model.UsageEvent) {
	if e == nil {
		return
	}
	e.usage = append(e.usage, event)
}

func (e *captureEventEmitter) EmitRequest(event *model.RequestEvent) {
	if e == nil {
		return
	}
	e.request = append(e.request, event)
}

func (e *captureEventEmitter) EmitOps(event *model.OpsEvent) {
	if e == nil {
		return
	}
	e.ops = append(e.ops, event)
}

func testAdapterRegistry() *upstream.AdapterRegistry {
	reg := upstream.NewAdapterRegistry()
	for _, providerID := range []string{"openai", "blocked", "allowed", "backup"} {
		openai := chat.NewOpenAI()
		reg.RegisterRequest(providerID, openai)
		reg.RegisterResponse(providerID, openai)
	}
	return reg
}

func dispatchProtocolBindings() []configsync.ProtocolBinding {
	return []configsync.ProtocolBinding{{
		Name:               "openai-chat",
		OutboundProtocol:   "openai",
		PathPrefix:         "/v1",
		AuthScheme:         "bearer",
		TranslatorKey:      "passthrough",
		CapabilityProfiles: []string{"openai.chat_completions.full"},
		Accepts: []configsync.BindingAccept{{
			Protocol:        "openai",
			Capabilities:    []string{"chat"},
			RequestContract: "chat_completions",
		}},
	}}
}

func installDispatchProviderSnapshot(planner *routing.DefaultPlanner, providerIDs ...string) {
	if len(providerIDs) == 0 {
		providerIDs = []string{"openai", "blocked", "allowed", "backup"}
	}
	snapshot := routing.MapProviderSnapshot{}
	for _, id := range providerIDs {
		snapshot[id] = configsync.ProviderInfo{ID: id, ProtocolBindings: dispatchProtocolBindings()}
	}
	planner.SetProviderSnapshot(snapshot)
}

func stampDispatchRequestMetadata(rc *model.RequestContext) {
	rc.InboundProtocol = "openai"
	rc.Capability = "chat"
	rc.RequestContract = "chat_completions"
}

func setupTestDispatcher(upstreamURL string) *Dispatcher {
	return setupTestDispatcherWithEmitter(upstreamURL, nil)
}

func setupTestDispatcherWithEmitter(upstreamURL string, emitter *captureEventEmitter) *Dispatcher {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: upstreamURL, Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{
		ID: "k1", ProviderID: "openai", Plaintext: "secret", Status: "enabled", Priority: 1,
	}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installDispatchProviderSnapshot(planner)
	planner.SetMaxFallbackDepth(1)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)

	return NewDispatcher(planner, gates, transport, catalog, pool, emitter, nil, adapters, nil)
}

func testStdReq() *model.StandardRequest {
	return &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
}

// Design ref: 测试用例 4.3.1 按优先级选择 → 成功转发
func TestDispatch_Success_NonStreaming(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{}, "usage": map[string]int{"total_tokens": 10}})
	}))
	defer up.Close()

	d := setupTestDispatcher(up.URL)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	if w.Code != 200 {
		t.Errorf("expected 200, got %d, body: %s", w.Code, w.Body.String())
	}
}

// Design ref: 测试用例 4.1.2 模型不存在
func TestDispatch_ModelNotFound(t *testing.T) {
	d := setupTestDispatcher("http://localhost:1")
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "nonexist"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	if w.Code != 400 {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

// Design ref: 测试用例 4.2.3 全部 Provider 不健康
func TestDispatch_NoAvailableProvider(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{ProviderID: "openai", BaseURL: "http://localhost:1", Priority: 1}})
	pool := model.NewKeyPool() // no keys → planner returns ErrNoAvailableProvider

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installDispatchProviderSnapshot(planner)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 1000}, adapters)
	d := NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	if w.Code != 503 {
		t.Errorf("expected 503, got %d", w.Code)
	}
}

func TestDispatch_SessionAffinityUnavailable(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://upstream", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{
		ID: "k1", ProviderID: "openai", Plaintext: "secret", Status: "enabled", Priority: 1,
	}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installDispatchProviderSnapshot(planner)
	planner.SetSessionAffinity(&stubAffinityLookup{
		aff: &routing.SessionAffinity{ProviderID: "openai", KeyID: "missing-key"},
	})
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 1000}, adapters)
	d := NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, nil, nil, adapters, nil)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()
	rc.Hints.PreviousResponseID = "resp_123"

	d.Dispatch(w, r, rc)

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d body=%s", w.Code, w.Body.String())
	}
	// Code is the stable, disclosure-mode-independent contract for
	// client-side switch logic. Message wording changes with the
	// disclosure policy (resale strips "upstream" — see
	// response/error_sanitize.go).
	if !strings.Contains(w.Body.String(), "session_affinity_unavailable") {
		t.Fatalf("expected session affinity error body, got %s", w.Body.String())
	}
}

// Task #3 (2026-05-23): lock the reason→code mapping so the next time
// someone refactors handlePlannerError they can't silently revert
// ReasonKeyAuthDegraded back to the default no_available_provider bucket.
//
// Background: PR-22BA shipped ReasonKeyAuthDegraded but the dispatch switch
// originally fell through to default → code=no_available_provider. Ops
// alerting routed those false positives to "catalog/publisher misconfig"
// runbook (chase phantom config bug), the real cause was "all candidate
// keys runtime-marked degraded by auth_health, sit tight or re-issue".
// Per-reason code lets ops route correctly.
func TestDispatch_HandlePlannerError_KeyAuthDegraded_EmitsSpecificCode(t *testing.T) {
	adapters := testAdapterRegistry()
	d := NewDispatcher(
		routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{}),
		providerctl.NewGateChain(),
		nil,
		nil,
		nil,
		nil,
		nil,
		adapters,
		nil,
	)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.RequestID = "req-auth-degraded-test"
	rc.Model = "gpt-4o"

	pe := &routing.PlannerError{
		Reason: routing.ReasonKeyAuthDegraded,
		Model:  "gpt-4o",
		Attrs: map[string]any{
			"requested_model":          "gpt-4o",
			"total_keys_across_routes": 2,
			"last_key_rejected_reason": "key_auth_degraded",
		},
	}

	d.handlePlannerError(w, rc, pe)

	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status: got %d, want 503; body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"code":"key_auth_degraded"`) {
		t.Errorf("expected code=key_auth_degraded in body, got: %s", body)
	}
	if strings.Contains(body, `"code":"no_available_provider"`) {
		t.Errorf("body must NOT contain no_available_provider (this is the regression we are locking against), got: %s", body)
	}
}

// BUG-4 (2026-05-23, probe-024 / 025 / 030 / 102 同根): capability
// mismatch — route catalog declares partial capabilities but lacks
// the one the request needs (tools / json_mode / reasoning / extended
// thinking / vision) — used to fall through to the default switch arm
// returning 503 `no_available_provider`. Anthropic-protocol writer
// renders 503 as `type:"overloaded_error"`, and Anthropic SDK then
// enters exponential backoff retry for what is actually a static
// client error (the route catalog is stable across the retry window).
// Probe-102 reproduced this with the canonical `thinking` field on
// claude-opus-4-7. Locks the new mapping in.
func TestDispatch_HandlePlannerError_CapabilityNoMatch_Returns422_NotOverloaded(t *testing.T) {
	adapters := testAdapterRegistry()
	d := NewDispatcher(
		routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{}),
		providerctl.NewGateChain(),
		nil,
		nil,
		nil,
		nil,
		nil,
		adapters,
		nil,
	)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.RequestID = "req-cap-mismatch-test"
	rc.Model = "claude-opus-4-7"
	rc.ResponseContract = model.ResponseContractAnthropic

	pe := &routing.PlannerError{
		Reason: routing.ReasonCapabilityNoMatch,
		Model:  "claude-opus-4-7",
		Attrs: map[string]any{
			"provider_id":           "anthropic",
			"missing_capability":    "reasoning",
			"required_capabilities": []string{"chat", "reasoning"},
			"route_capabilities":    []string{"chat", "tools"},
		},
	}

	d.handlePlannerError(w, rc, pe)

	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status: got %d, want 422; body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"code":"capability_not_supported"`) {
		t.Errorf("expected code=capability_not_supported, got: %s", body)
	}
	if !strings.Contains(body, `"type":"invalid_request_error"`) {
		t.Errorf("expected type=invalid_request_error (NOT server_error), got: %s", body)
	}
	if strings.Contains(body, `"code":"no_available_provider"`) {
		t.Errorf("body must NOT contain no_available_provider (regression we are locking against), got: %s", body)
	}
	// missing_capability must surface in metadata so SDK / ops can route by feature.
	if !strings.Contains(body, "reasoning") {
		t.Errorf("expected missing_capability=reasoning to surface in metadata, got: %s", body)
	}
	if !strings.Contains(body, `"reject_stage":"route_filter"`) {
		t.Errorf("expected reject_stage=route_filter metadata, got: %s", body)
	}
}

// Companion: same hard-error 422 mapping must trip for inbound-protocol
// mismatch (no route's provider supports the inbound bundle). Same
// reasoning — retry won't help, surface as client-side invalid_request.
func TestDispatch_HandlePlannerError_ProtocolNotSupported_Returns422(t *testing.T) {
	adapters := testAdapterRegistry()
	d := NewDispatcher(
		routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{}),
		providerctl.NewGateChain(),
		nil,
		nil,
		nil,
		nil,
		nil,
		adapters,
		nil,
	)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.RequestID = "req-proto-mismatch-test"
	rc.Model = "gpt-4o"

	pe := &routing.PlannerError{
		Reason: routing.ReasonProtocolNotSupported,
		Model:  "gpt-4o",
		Attrs: map[string]any{
			"provider_id":         "openai",
			"inbound_protocol":    "anthropic",
			"capability":          "count_tokens",
			"supported_protocols": []string{"openai", "openai_responses"},
		},
	}

	d.handlePlannerError(w, rc, pe)

	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status: got %d, want 422; body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"code":"capability_not_supported"`) {
		t.Errorf("expected code=capability_not_supported, got: %s", body)
	}
	if strings.Contains(body, `"code":"no_available_provider"`) {
		t.Errorf("body must NOT contain no_available_provider, got: %s", body)
	}
	if !strings.Contains(body, `"missing_capability":"count_tokens"`) {
		t.Errorf("expected missing_capability=count_tokens metadata, got: %s", body)
	}
	if !strings.Contains(body, `"reject_stage":"protocol_filter"`) {
		t.Errorf("expected reject_stage=protocol_filter metadata, got: %s", body)
	}
}

func TestDispatch_HandlePlannerError_BindingResolverRejectMetadata(t *testing.T) {
	adapters := testAdapterRegistry()
	d := NewDispatcher(
		routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{}),
		providerctl.NewGateChain(),
		nil,
		nil,
		nil,
		nil,
		nil,
		adapters,
		nil,
	)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.RequestID = "req-binding-resolver-test"
	rc.Model = "gpt-4o"

	pe := &routing.PlannerError{
		Reason: routing.ReasonProtocolNotSupported,
		Model:  "gpt-4o",
		Attrs: map[string]any{
			"evidence_source":    "protocol_binding",
			"inbound_protocol":   "anthropic",
			"missing_capability": "count_tokens",
		},
	}

	d.handlePlannerError(w, rc, pe)

	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status: got %d, want 422; body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"code":"capability_not_supported"`) {
		t.Errorf("expected code=capability_not_supported, got: %s", body)
	}
	if !strings.Contains(body, `"reject_stage":"binding_resolver"`) {
		t.Errorf("expected reject_stage=binding_resolver metadata, got: %s", body)
	}
	if !strings.Contains(body, `"missing_capability":"count_tokens"`) {
		t.Errorf("expected missing_capability=count_tokens metadata, got: %s", body)
	}
}

func TestDispatch_HandlePlannerError_BindingAdmissionPrefersPreciseMissingCapability(t *testing.T) {
	adapters := testAdapterRegistry()
	d := NewDispatcher(
		routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{}),
		providerctl.NewGateChain(),
		nil,
		nil,
		nil,
		nil,
		nil,
		adapters,
		nil,
	)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.RequestID = "req-binding-admission-test"
	rc.Model = "gpt-4o"

	pe := &routing.PlannerError{
		Reason: routing.ReasonProtocolNotSupported,
		Model:  "gpt-4o",
		Attrs: map[string]any{
			"evidence_source":  "binding_capability",
			"capability":       "chat",
			"missing_feature":  "server_side_tools",
			"inbound_protocol": "openai",
		},
	}

	d.handlePlannerError(w, rc, pe)

	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status: got %d, want 422; body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"reject_stage":"binding_admission"`) {
		t.Errorf("expected reject_stage=binding_admission metadata, got: %s", body)
	}
	if !strings.Contains(body, `"missing_capability":"server_side_tools"`) {
		t.Errorf("expected precise missing_capability=server_side_tools metadata, got: %s", body)
	}
}

// B-03 (2026-05-23): planner业务错(`*model.APIError`)被 dispatch 错分发为 502。
//
// 历史:planner.go 在 max_tokens 超 model max_output 时返 `*model.APIError`
// (HTTPStatus=400, Code=invalid_param, Param=max_tokens)。但 dispatch.go 的
// 错误分支只 `errors.As(err, &pe *PlannerError)` —— APIError 不匹配,落到
// else 分支被无脑替换成 `ErrUpstreamUnavailable`(502 upstream_unavailable)。
// 客户端看到 502 触发 retry / fallback / CB,但根因是 400 client error,retry
// 永远救不回。
//
// 锁:dispatch 错误处理必须先识别 APIError 透传(保 status/code/param),其次
// PlannerError,最后才落 ErrUpstreamUnavailable。
func TestDispatch_HandlePlanError_APIErrorPreservesStatusAndParam(t *testing.T) {
	adapters := testAdapterRegistry()
	d := NewDispatcher(
		routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{}),
		providerctl.NewGateChain(),
		nil,
		nil,
		nil,
		nil,
		nil,
		adapters,
		nil,
	)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.RequestID = "req-api-err-test"
	rc.Model = "gpt-4o"

	apiErr := &model.APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       "invalid_param",
		Message:    `max_tokens (999999) exceeds model's max_output_tokens (16384) for "gpt-4o"`,
		Param:      "max_tokens",
	}

	d.handlePlanError(w, rc, apiErr)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d, want 400; body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"code":"invalid_param"`) {
		t.Errorf("expected code=invalid_param, got: %s", body)
	}
	if !strings.Contains(body, `"param":"max_tokens"`) {
		t.Errorf("expected param=max_tokens, got: %s", body)
	}
	if strings.Contains(body, `"code":"upstream_unavailable"`) {
		t.Errorf("body must NOT contain upstream_unavailable (P-69 regression), got: %s", body)
	}
	if w.Code == http.StatusBadGateway {
		t.Errorf("must NOT 502: planner business 4xx 不能被吞成 upstream_unavailable")
	}
}

// 配套:PlannerError 仍走 handlePlannerError 路径,保 503 体系不退化。
func TestDispatch_HandlePlanError_PlannerErrorDelegates(t *testing.T) {
	adapters := testAdapterRegistry()
	d := NewDispatcher(
		routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{}),
		providerctl.NewGateChain(),
		nil,
		nil,
		nil,
		nil,
		nil,
		adapters,
		nil,
	)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.RequestID = "req-plan-err-test"
	rc.Model = "gpt-4o"

	pe := &routing.PlannerError{
		Reason: routing.ReasonModelNotFound,
		Model:  "no-such-model",
	}

	d.handlePlanError(w, rc, pe)

	body := w.Body.String()
	if !strings.Contains(body, `"code":"model_not_found"`) {
		t.Errorf("expected code=model_not_found (from handlePlannerError ReasonModelNotFound), got: %s", body)
	}
}

// 配套:未知 error 类型仍落 502 upstream_unavailable(保留兜底语义)。
func TestDispatch_HandlePlanError_UnknownErrorFallsThroughTo502(t *testing.T) {
	adapters := testAdapterRegistry()
	d := NewDispatcher(
		routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{}),
		providerctl.NewGateChain(),
		nil,
		nil,
		nil,
		nil,
		nil,
		adapters,
		nil,
	)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.RequestID = "req-unknown-err-test"
	rc.Model = "gpt-4o"

	d.handlePlanError(w, rc, fmt.Errorf("synthetic unknown planner failure"))

	if w.Code != http.StatusBadGateway {
		t.Fatalf("unknown error type must fall through to 502; got %d, body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"code":"upstream_unavailable"`) {
		t.Errorf("expected code=upstream_unavailable for unknown error, got: %s", body)
	}
}

type stubAffinityLookup struct {
	aff *routing.SessionAffinity
	err error
}

func (s *stubAffinityLookup) Get(_ context.Context, _ string) (*routing.SessionAffinity, error) {
	return s.aff, s.err
}

// Design ref: 测试用例 4.5.2 Key1 失败 Key2 成功 (Fallback)
func TestDispatch_Fallback_SecondKeySucceeds(t *testing.T) {
	callCount := 0
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		if callCount == 1 {
			w.WriteHeader(500) // first attempt fails
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{}})
	}))
	defer up.Close()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
		{ID: "k2", ProviderID: "openai", Plaintext: "s2", Status: "enabled", Priority: 2},
	})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installDispatchProviderSnapshot(planner)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	d := NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	if w.Code != 200 {
		t.Errorf("expected 200 after fallback, got %d", w.Code)
	}
	if callCount < 2 {
		t.Errorf("expected at least 2 upstream calls, got %d", callCount)
	}
}

// Design ref: 测试用例 4.5.3 所有 Key 失败
func TestDispatch_AllAttemptsFail(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	defer up.Close()

	d := setupTestDispatcher(up.URL)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	// When all plans fail, the gateway now returns the last upstream status code
	// (and body) so the client sees the actual error rather than a generic 502.
	if w.Code != 500 {
		t.Errorf("expected 500 (last upstream status) after all failures, got %d", w.Code)
	}
}

func TestDispatch_EmitsRequestEvent(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{}, "usage": map[string]int{"total_tokens": 10}})
	}))
	defer up.Close()

	emitter := &captureEventEmitter{}
	d := setupTestDispatcherWithEmitter(up.URL, emitter)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	if len(emitter.request) != 1 {
		t.Fatalf("expected 1 request event, got %d", len(emitter.request))
	}
	event := emitter.request[0]
	if event.Usage.Status != "success" {
		t.Fatalf("expected success request event, got %+v", event)
	}
	foundRoutingPass := false
	for _, step := range event.Decision.Steps {
		if step.Stage == "routing" && step.Component == "planner" && step.Result == "pass" {
			foundRoutingPass = true
			break
		}
	}
	if !foundRoutingPass {
		t.Fatal("expected routing planner pass step")
	}
	if len(event.Decision.Attempts) == 0 || event.Decision.Attempts[0].Status != "success" {
		t.Fatalf("expected success attempt record, got %+v", event.Decision.Attempts)
	}
}

func TestDispatch_ModelNotFound_EmitsFailureRequestEvent(t *testing.T) {
	emitter := &captureEventEmitter{}
	d := setupTestDispatcherWithEmitter("http://localhost:1", emitter)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "nonexist"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	if len(emitter.request) != 1 {
		t.Fatalf("expected 1 request event, got %d", len(emitter.request))
	}
	event := emitter.request[0]
	if event.Usage.Status != "failure" {
		t.Fatalf("expected failure request event, got %+v", event)
	}
	if event.Error == nil || event.Error.Code != "model_not_found" {
		t.Fatalf("expected routing error, got %+v", event.Error)
	}
	if len(event.Decision.Steps) == 0 || event.Decision.Steps[0].Result != "reject" {
		t.Fatalf("expected first step to be reject, got %+v", event.Decision.Steps)
	}
}

func TestDispatch_RequestEventIncludesUsageAndSettlement(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"finish_reason": "stop"}},
			"usage": map[string]int{
				"prompt_tokens":     3,
				"completion_tokens": 7,
				"total_tokens":      10,
			},
		})
	}))
	defer up.Close()

	emitter := &captureEventEmitter{}
	d := setupTestDispatcherWithEmitter(up.URL, emitter)
	finalizer := &stubRequestFinalizer{settlement: "settled"}
	d.SetRequestFinalizer(finalizer)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	if finalizer.calls != 1 {
		t.Fatalf("expected finalizer to run once, got %d", finalizer.calls)
	}
	if len(emitter.request) != 1 {
		t.Fatalf("expected 1 request event, got %d", len(emitter.request))
	}
	event := emitter.request[0]
	// Audit Phase 4 (2026-05-24): RequestEventUsage no longer carries
	// QuotaSettlement (settlement is authoritative on UsageEvent per §10.3).
	// FinishReason stays on RequestEvent.Usage as a lifecycle fact.
	if event.Usage.FinishReason != "stop" {
		t.Fatalf("expected finish_reason=stop, got %+v", event.Usage)
	}
	if len(emitter.usage) != 1 {
		t.Fatalf("expected 1 usage event, got %d", len(emitter.usage))
	}
	if emitter.usage[0].QuotaSettlement != "settled" {
		t.Fatalf("expected quota settlement on usage event, got %+v", emitter.usage[0])
	}
}

// Design ref: 测试用例 4.5.4 deadline 不足
func TestDispatch_DeadlineExhausted(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500) // always fail to trigger fallback
	}))
	defer up.Close()

	d := setupTestDispatcher(up.URL)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()
	rc.Deadline = time.Now().Add(1 * time.Millisecond) // almost expired

	d.Dispatch(w, r, rc)

	if w.Code != 502 {
		t.Errorf("expected 502 due to deadline, got %d", w.Code)
	}
}

// Design ref: review-1 问题1 — 非流式返回结构化结果
func TestDispatch_ResponseContainsRequestID(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[]}`))
	}))
	defer up.Close()

	d := setupTestDispatcher(up.URL)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.RequestID = "test-id-123"
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	if w.Header().Get("X-Request-ID") != "test-id-123" {
		t.Errorf("expected X-Request-ID=test-id-123, got %s", w.Header().Get("X-Request-ID"))
	}
}

// Test SSE streaming dispatch
func TestDispatch_SSE_Success(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	d := setupTestDispatcher(up.URL)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.Stream = true
	rc.Std = testStdReq()
	rc.Std.Stream = true
	rc.Hints.DroppedBuiltinTools = []string{"web_search_preview", "code_interpreter", "web_search_preview"}

	d.Dispatch(w, r, rc)

	if w.Header().Get("Content-Type") != "text/event-stream" {
		t.Errorf("expected text/event-stream, got %s", w.Header().Get("Content-Type"))
	}
	if got := w.Header().Get("X-Gateway-Dropped-Tools"); got != "web_search_preview,code_interpreter" {
		t.Fatalf("X-Gateway-Dropped-Tools = %q, want web_search_preview,code_interpreter", got)
	}
	if !strings.Contains(w.Body.String(), "hi") {
		t.Error("expected SSE body to contain 'hi'")
	}
}

// Test gate rejection triggers fallback
func TestDispatch_GateRejects(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[]}`))
	}))
	defer up.Close()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "blocked", BaseURL: up.URL, Priority: 1},
		{ProviderID: "allowed", BaseURL: up.URL, Priority: 2},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("blocked", []model.PoolKey{{ID: "k1", ProviderID: "blocked", Plaintext: "s", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("allowed", []model.PoolKey{{ID: "k2", ProviderID: "allowed", Plaintext: "s", Status: "enabled", Priority: 1}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installDispatchProviderSnapshot(planner)
	gates := providerctl.NewGateChain()
	gates.Register(&blockGate{blockedProvider: "blocked"})
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	d := NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	// Should fall through to "allowed" provider
	if w.Code != 200 {
		t.Errorf("expected 200 after gate skips blocked provider, got %d", w.Code)
	}
}

func TestDispatch_HealthFilterSkipsOpenProvider(t *testing.T) {
	var primaryCalls int
	var backupCalls int

	primary := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls++
		w.WriteHeader(500)
	}))
	defer primary.Close()

	backup := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "backup ok"}}},
			"usage":   map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5},
		})
	}))
	defer backup.Close()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: primary.URL, Priority: 1},
		{ProviderID: "backup", UpstreamName: "gpt-4o", BaseURL: backup.URL, Priority: 2},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("backup", []model.PoolKey{{ID: "k2", ProviderID: "backup", Plaintext: "s2", Status: "enabled", Priority: 1}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installDispatchProviderSnapshot(planner)
	// Force the openai provider-model CB Open so ScopedHealthFilter rejects it.
	scoped := runtime.NewScopedCB(runtime.ScopedCBConfig{})
	scoped.SetStateFromRemote("pm",
		runtime.ProviderModelScope(model.AttemptPlan{ProviderID: "openai", BaseURL: primary.URL, UpstreamModel: "gpt-4o"}),
		runtime.StateOpen)
	planner.RegisterFilter(routing.NewScopedHealthFilter(scoped))
	planner.SetScopedHealthChecker(scoped)

	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	d := NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	if w.Code != 200 {
		t.Fatalf("expected 200 routed to healthy backup, got %d", w.Code)
	}
	if primaryCalls != 0 {
		t.Fatalf("expected unhealthy primary to be skipped entirely, got %d calls", primaryCalls)
	}
	if backupCalls != 1 {
		t.Fatalf("expected exactly one backup call, got %d", backupCalls)
	}
	if rc.ProviderID != "backup" {
		t.Fatalf("expected winning provider backup, got %q", rc.ProviderID)
	}
}

// Audit #102 regression: provider A's key-route entering Open MUST NOT
// take down provider B. Single most important failure-mode test for the
// scoped-CB design — if key-route trip cascades to a global 503, the
// "isolation" claim of the multi-layer CB design is empty.
//
// Setup: 2 providers, A's key-route directly tripped via RecordFailure
// (deterministic — no upstream calls needed to set up). Request goes
// through real planner + real ScopedCB. Assert routing lands on B.
func TestDispatch_KeyRouteOpen_OtherProviderStillRoutes(t *testing.T) {
	var primaryCalls int
	var backupCalls int

	primary := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls++
		w.WriteHeader(500)
	}))
	defer primary.Close()

	backup := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "backup ok"}}},
			"usage":   map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5},
		})
	}))
	defer backup.Close()

	primaryKey := model.PoolKey{ID: "k-primary", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1}
	backupKey := model.PoolKey{ID: "k-backup", ProviderID: "backup", Plaintext: "s2", Status: "enabled", Priority: 1}

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: primary.URL, Priority: 1},
		{ProviderID: "backup", UpstreamName: "gpt-4o", BaseURL: backup.URL, Priority: 2},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{primaryKey})
	pool.SetProviderKeys("backup", []model.PoolKey{backupKey})

	// Real ScopedCB with low threshold so RecordFailure can deterministically
	// open the key-route. Window/MinRequests=1 → single failure trips.
	scoped := runtime.NewScopedCB(runtime.ScopedCBConfig{
		KeyRoute: runtime.CBConfig{
			Window: 2, FailThreshold: 1, MinRequests: 1,
			RecoveryCount: 3, OpenDuration: 30 * time.Second, ProbeLimit: 1,
		},
	})
	// Trip ONLY provider A's key-route (not B's). Use the exact scope
	// production planner+executor use — provider+account+key+baseURL+upstreamModel.
	primaryPlan := model.AttemptPlan{
		ProviderID:    "openai",
		KeyID:         "k-primary",
		BaseURL:       primary.URL,
		UpstreamModel: "gpt-4o",
	}
	scoped.SetStateFromRemote("kr", runtime.KeyRouteScope(primaryPlan), runtime.StateOpen)
	primaryRoute := catalog.Resolve("gpt-4o")[0]
	if scoped.IsKeyHealthy(primaryRoute, primaryKey) {
		t.Fatalf("setup: expected provider A's key-route to be Open after SetStateFromRemote")
	}

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installDispatchProviderSnapshot(planner)
	planner.RegisterFilter(routing.NewScopedHealthFilter(scoped))
	planner.SetScopedHealthChecker(scoped)

	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	d := NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	if w.Code != 200 {
		t.Fatalf("expected 200 routed to healthy backup, got %d body=%s", w.Code, w.Body.String())
	}
	if primaryCalls != 0 {
		t.Errorf("provider A's open key-route must NOT be hit, got %d calls", primaryCalls)
	}
	if backupCalls != 1 {
		t.Errorf("provider B must serve exactly 1 request, got %d", backupCalls)
	}
	if rc.ProviderID != "backup" {
		t.Errorf("expected ProviderID=backup, got %q (cross-provider isolation broken)", rc.ProviderID)
	}
}

// Audit #108 regression: the FULL closed loop
//
//	[req 1] A returns 5xx → executor records 1 failure on A's key-route → fall to B → 200
//	[req 2] A returns 5xx → executor records 2 failures (TRIP) → fall to B → 200
//	[req 3] planner's IsKeyHealthy filters A out → request hits B directly
//
// This is the realistic "one provider's key starts erroring" -> "fleet
// switches over" flow. Each segment is tested elsewhere (executor records
// failure; CB trips on threshold; planner skips unhealthy keys) but no
// existing test runs all three through one Dispatcher with a real
// ScopedCB to prove the wires connect.
func TestDispatch_5xxTripsKeyRoute_NextRequestSkipsToOtherProvider(t *testing.T) {
	var primaryCalls, backupCalls int

	primary := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls++
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"error":{"message":"primary down"}}`))
	}))
	defer primary.Close()

	backup := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "backup ok"}}},
			"usage":   map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5},
		})
	}))
	defer backup.Close()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: primary.URL, Priority: 1},
		{ProviderID: "backup", UpstreamName: "gpt-4o", BaseURL: backup.URL, Priority: 2},
	})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k-primary", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("backup", []model.PoolKey{{ID: "k-backup", ProviderID: "backup", Plaintext: "s2", Status: "enabled", Priority: 1}})

	// Low-threshold real CB: 2 consecutive 5xx trips the key-route.
	scoped := runtime.NewScopedCB(runtime.ScopedCBConfig{
		KeyRoute: runtime.CBConfig{
			Window: 4, FailThreshold: 2, MinRequests: 2,
			RecoveryCount: 3, OpenDuration: 30 * time.Second, ProbeLimit: 1,
		},
	})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installDispatchProviderSnapshot(planner)
	planner.RegisterFilter(routing.NewScopedHealthFilter(scoped))
	planner.SetScopedHealthChecker(scoped)

	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	d := NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)
	d.SetScopedCB(scoped)

	dispatchOnce := func(label string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", nil)
		rc := model.NewRequestContext(60000)
		stampDispatchRequestMetadata(rc)
		rc.Model = "gpt-4o"
		rc.Std = testStdReq()
		d.Dispatch(w, r, rc)
		if w.Code != 200 {
			t.Fatalf("%s: expected 200 (backup should serve), got %d body=%s", label, w.Code, w.Body.String())
		}
		return w
	}

	// Request 1: A 5xx (count 1), B serves OK. A's key-route at 1 failure.
	dispatchOnce("req1")
	if primaryCalls != 1 || backupCalls != 1 {
		t.Fatalf("after req1: primary=%d backup=%d, want 1/1", primaryCalls, backupCalls)
	}

	// Request 2: A 5xx (count 2 → TRIP), B serves OK. A's key-route now Open.
	dispatchOnce("req2")
	if primaryCalls != 2 || backupCalls != 2 {
		t.Fatalf("after req2: primary=%d backup=%d, want 2/2", primaryCalls, backupCalls)
	}
	primaryRoute := catalog.Resolve("gpt-4o")[0]
	primaryKey := pool.ProviderKeys()["openai"][0]
	if scoped.IsKeyHealthy(primaryRoute, primaryKey) {
		t.Fatalf("after req2: A's key-route should be Open (2 consecutive 5xx, threshold=2)")
	}

	// Request 3: planner skips A via IsKeyHealthy. primary MUST NOT see traffic.
	dispatchOnce("req3")
	if primaryCalls != 2 {
		t.Errorf("req3 closed-loop broken: A's open key-route should have been filtered, got primary=%d (expected to stay at 2)", primaryCalls)
	}
	if backupCalls != 3 {
		t.Errorf("req3 closed-loop broken: backup should be served directly, got backup=%d (expected 3)", backupCalls)
	}
}

// Test upstream 4xx (client error) — don't fallback
func TestDispatch_Upstream4xx_NoFallback(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		w.Write([]byte(`{"error":{"message":"bad request"}}`))
	}))
	defer up.Close()

	d := setupTestDispatcher(up.URL)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	if w.Code != 400 {
		t.Errorf("expected 400 forwarded, got %d", w.Code)
	}
}

// TestDispatch_FallbackModelNotPermitted verifies that a fallback model
// that's not in allowed_models is NOT used — preventing permission bypass.
func TestDispatch_FallbackModelNotPermitted(t *testing.T) {
	callCount := 0
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.WriteHeader(500) // always fail to trigger fallback
	}))
	defer up.Close()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1,
	}})
	catalog.InjectSingleModel("gpt-4-turbo", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4-turbo", BaseURL: up.URL, Priority: 1,
	}})
	// Set gpt-4-turbo as the fallback for gpt-4o
	catalog.FallbackModels["gpt-4o"] = "gpt-4-turbo"

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{
		ID: "k1", ProviderID: "openai", Plaintext: "s", Status: "enabled", Priority: 1,
	}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installDispatchProviderSnapshot(planner)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 2000}, adapters)
	d := NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()
	allowFallback := true
	rc.RoutePolicy = &model.RoutePolicy{AllowFallback: &allowFallback}
	// Key only allows gpt-4o, NOT gpt-4-turbo
	rc.Meta = &model.KeyMeta{
		Status:        "active",
		AllowedModels: []string{"gpt-4o"},
	}

	d.Dispatch(w, r, rc)

	// Should fail (503 since primary exhausted and fallback blocked)
	if w.Code == 200 {
		t.Error("expected non-200 when fallback model is not permitted")
	}
	// The fallback model (gpt-4-turbo) should NOT have been called
	// (only gpt-4o was tried, which failed, and gpt-4-turbo is blocked)
	// We can verify by checking that only one provider was called (gpt-4o only)
	// This is implicit: if gpt-4-turbo were called, the test server would count +1 per attempt
}

func TestDispatch_RoutePolicyDisablesFallbackModel(t *testing.T) {
	callCount := 0
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.WriteHeader(500)
	}))
	defer up.Close()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1,
	}})
	catalog.InjectSingleModel("gpt-4o-mini", []model.ModelRoute{{
		ProviderID: "backup", UpstreamName: "gpt-4o-mini", BaseURL: up.URL, Priority: 1,
	}})
	catalog.FallbackModels["gpt-4o"] = "gpt-4o-mini"

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "s", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("backup", []model.PoolKey{{ID: "k2", ProviderID: "backup", Plaintext: "s", Status: "enabled", Priority: 1}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installDispatchProviderSnapshot(planner)
	planner.SetMaxFallbackDepth(1)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 2000}, adapters)
	d := NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	allowFallback := false
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.RequestedModel = "gpt-4o"
	rc.RoutePolicy = &model.RoutePolicy{AllowFallback: &allowFallback}
	rc.Std = testStdReq()

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	d.Dispatch(w, r, rc)

	if callCount != 1 {
		t.Fatalf("expected only primary model attempt when fallback disabled, got %d calls", callCount)
	}
}

func TestDispatch_ModelFallbackOn5xx(t *testing.T) {
	var primaryCalls int
	var fallbackCalls int

	primary := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls++
		w.WriteHeader(500)
		w.Write([]byte(`{"error":{"message":"primary down"}}`))
	}))
	defer primary.Close()

	fallback := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackCalls++
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`))
	}))
	defer fallback.Close()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: primary.URL, Priority: 1,
	}})
	catalog.InjectSingleModel("gpt-4o-mini", []model.ModelRoute{{
		ProviderID: "backup", UpstreamName: "gpt-4o-mini", BaseURL: fallback.URL, Priority: 1,
	}})
	catalog.FallbackModels["gpt-4o"] = "gpt-4o-mini"

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "s", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("backup", []model.PoolKey{{ID: "k2", ProviderID: "backup", Plaintext: "s", Status: "enabled", Priority: 1}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installDispatchProviderSnapshot(planner)
	planner.SetMaxFallbackDepth(1) // enable fallback chain expansion
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 2000}, adapters)
	d := NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.RequestedModel = "gpt-4o"
	rc.Std = testStdReq()
	allowFallback := true
	rc.RoutePolicy = &model.RoutePolicy{AllowFallback: &allowFallback}

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	d.Dispatch(w, r, rc)

	if w.Code != 200 {
		t.Fatalf("expected 200 after model fallback, got %d body=%s", w.Code, w.Body.String())
	}
	if primaryCalls != 1 || fallbackCalls != 1 {
		t.Fatalf("expected one primary and one fallback call, got primary=%d fallback=%d", primaryCalls, fallbackCalls)
	}
	// rc.Model is immutable (= the requested model); rc.ActualModel records
	// what actually served. rc.ProviderID reflects the upstream of the
	// winning attempt.
	if rc.Model != "gpt-4o" {
		t.Fatalf("expected rc.Model unchanged at gpt-4o, got %q", rc.Model)
	}
	if rc.ActualModel != "gpt-4o-mini" || rc.ProviderID != "backup" {
		t.Fatalf("expected fallback to gpt-4o-mini @ backup, got actual_model=%q provider=%q", rc.ActualModel, rc.ProviderID)
	}
	if !rc.IsFallback || rc.FallbackCount != 1 {
		t.Fatalf("expected fallback markers set, got IsFallback=%v count=%d", rc.IsFallback, rc.FallbackCount)
	}
	if len(rc.FallbackChain) != 2 || rc.FallbackChain[0] != "gpt-4o" || rc.FallbackChain[1] != "gpt-4o-mini" {
		t.Errorf("expected FallbackChain=[gpt-4o gpt-4o-mini], got %v", rc.FallbackChain)
	}
}

func TestDispatch_ModelFallbackNotUsedOn429(t *testing.T) {
	var primaryCalls int
	var fallbackCalls int

	primary := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls++
		w.WriteHeader(429)
		w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer primary.Close()

	fallback := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackCalls++
		w.WriteHeader(200)
		w.Write([]byte(`{"choices":[]}`))
	}))
	defer fallback.Close()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: primary.URL, Priority: 1,
	}})
	catalog.InjectSingleModel("gpt-4o-mini", []model.ModelRoute{{
		ProviderID: "backup", UpstreamName: "gpt-4o-mini", BaseURL: fallback.URL, Priority: 1,
	}})
	catalog.FallbackModels["gpt-4o"] = "gpt-4o-mini"

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "s", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("backup", []model.PoolKey{{ID: "k2", ProviderID: "backup", Plaintext: "s", Status: "enabled", Priority: 1}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installDispatchProviderSnapshot(planner)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 2000}, adapters)
	d := NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.Model = "gpt-4o"
	rc.RequestedModel = "gpt-4o"
	rc.Std = testStdReq()

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/", nil)
	d.Dispatch(w, r, rc)

	if primaryCalls != 1 || fallbackCalls != 0 {
		t.Fatalf("expected only primary call for 429, got primary=%d fallback=%d", primaryCalls, fallbackCalls)
	}
	if w.Code != 429 {
		t.Fatalf("expected 429 passthrough without model fallback, got %d", w.Code)
	}
}

// blockGate rejects a specific provider.
type blockGate struct {
	blockedProvider string
}

func (g *blockGate) Check(_ context.Context, plan model.AttemptPlan, _ *model.RequestContext) error {
	if plan.ProviderID == g.blockedProvider {
		return fmt.Errorf("blocked")
	}
	return nil
}
func (g *blockGate) Name() string { return "block_gate" }

type mockFinalizeRedis struct {
	evals int
	sets  map[string]string
	index map[string]string
	args  []any
}

func (m *mockFinalizeRedis) Eval(_ context.Context, _ string, _ []string, args ...any) (any, error) {
	m.evals++
	m.args = append([]any(nil), args...)
	return "settled", nil
}
func (m *mockFinalizeRedis) Get(_ context.Context, _ string) (string, error) { return "", nil }
func (m *mockFinalizeRedis) Set(_ context.Context, key, value string, _ int) error {
	if m.sets == nil {
		m.sets = map[string]string{}
	}
	m.sets[key] = value
	return nil
}
func (m *mockFinalizeRedis) Incr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *mockFinalizeRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) {
	return 0, nil
}
func (m *mockFinalizeRedis) Decr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *mockFinalizeRedis) Ping(_ context.Context) error                    { return nil }
func (m *mockFinalizeRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *mockFinalizeRedis) HGet(_ context.Context, _, _ string) (string, error) { return "", nil }
func (m *mockFinalizeRedis) HSet(_ context.Context, key, field, value string) error {
	if key == finalizePendingLedgerIndexKey {
		if m.index == nil {
			m.index = map[string]string{}
		}
		m.index[field] = value
	}
	return nil
}
func (m *mockFinalizeRedis) HDel(_ context.Context, key, field string) error {
	if key == finalizePendingLedgerIndexKey && m.index != nil {
		delete(m.index, field)
	}
	return nil
}
func (m *mockFinalizeRedis) Del(_ context.Context, _ string) error { return nil }
func (m *mockFinalizeRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return nil, nil
}
func (m *mockFinalizeRedis) PTTL(_ context.Context, _ string) (int64, error) { return -1, nil }
func (m *mockFinalizeRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "0-1", nil
}
func (m *mockFinalizeRedis) Publish(_ context.Context, _, _ string) error { return nil }
func (m *mockFinalizeRedis) Close() error                                 { return nil }

func TestRedisRequestFinalizer_FinalizesAndClearsFlags(t *testing.T) {
	redis := &mockFinalizeRedis{}
	finalizer := NewRedisRequestFinalizer(redis)
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.RequestID = "req-finalize"
	rc.KeyID = "k1"
	rc.TotalTokens = 42
	rc.BudgetReservations = []model.BudgetReservation{{PolicyID: "bp1", PendingKey: "gw2:budget:provider:openai:token:2026-05:pending", SettledKey: "gw2:budget:provider:openai:token:2026-05:settled", Reserved: 42, Selected: true, RetentionTTLSeconds: 172800}}
	rc.ConcurrencyLeases = []model.ConcurrencyLease{{CountKey: "gw2:cc:key:k1:cc:count", HolderID: rc.RequestID}, {CountKey: "gw2:cc:platform:default:cc:count", HolderID: rc.RequestID}, {CountKey: "gw2:cc:sse:key:k1:count", HolderID: rc.RequestID}}

	settlement := finalizer.Finalize(context.Background(), rc)
	// T70 (2026-05-21): Eval + HDel run async; tests must Wait for the
	// async settle to complete before asserting on Redis call counts.
	finalizer.Wait(context.Background())

	if settlement != "settled" {
		t.Fatalf("expected settled, got %s", settlement)
	}
	// 2026-05-24 audit [E][1]: finalize is no longer single-EVAL. The
	// orchestration runs claim → per-lease → per-budget → commit, each
	// in its own Lua/Redis call to keep each operation single-slot on
	// Redis Cluster. Minimum 2 evals (claim + commit); typical workload
	// with N leases adds N more.
	if redis.evals < 2 {
		t.Fatalf("expected ≥2 Redis Evals (claim + commit post-refactor), got %d", redis.evals)
	}
	if len(redis.index) != 0 {
		t.Fatalf("expected finalize index cleaned up, got %#v", redis.index)
	}
	if len(rc.ConcurrencyLeases) != 0 {
		t.Fatal("expected finalize to clear concurrency leases")
	}
	if len(rc.BudgetReservations) != 0 {
		t.Fatal("expected finalize to clear budget reservations")
	}
	// Hash-tagged ledger key shape (audit [E][1]).
	rawLedger, ok := redis.sets[ledgerKeyFor("req-finalize")]
	if !ok {
		t.Fatalf("expected pending finalize ledger at %s; sets=%+v",
			ledgerKeyFor("req-finalize"), redis.sets)
	}
	var ledger finalizePendingLedger
	if err := json.Unmarshal([]byte(rawLedger), &ledger); err != nil {
		t.Fatalf("unmarshal persisted ledger: %v", err)
	}
	if len(ledger.BudgetReservations) != 1 || !ledger.BudgetReservations[0].Selected {
		t.Fatalf("expected selected budget reservation persisted in ledger, got %+v", ledger.BudgetReservations)
	}
	if got := ledger.BudgetReservations[0].RetentionTTLSeconds; got != 172800 {
		t.Fatalf("expected budget retention ttl to round-trip, got %d", got)
	}
	// 2026-05-24 audit [E][1]: post-refactor the budget retention TTL no
	// longer rides as an ARGV arg. It's consumed by the client-side
	// alignCounterTTL helper that issues a direct Expire(pending_key, ttl)
	// after IncrBy. Lua argv shape is reduced to just (quota_action,
	// finalize_ttl) for the commit Eval. The ledger round-trip (asserted
	// above) is the canonical signal that retention info survived.
}

func TestQuotaSettlementMode_RollsBackBudgetReservationsWithoutUsage(t *testing.T) {
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.BudgetReservations = []model.BudgetReservation{{
		PolicyID:   "bp1",
		PendingKey: "gw2:budget:provider:openai:token:2026-05:pending",
		Reserved:   12,
	}}

	if got := quotaSettlementMode(rc); got != "rollback" {
		t.Fatalf("expected rollback when only budget reservations exist, got %q", got)
	}
}

// D 方案：pass-through 风格的流式断开计费。覆盖 4 个分支。

func makeRCWithReservation() *model.RequestContext {
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.BudgetReservations = []model.BudgetReservation{{
		PolicyID:   "b1",
		PendingKey: "gw2:budget:provider:openai:token:2026-05:pending",
		SettledKey: "gw2:budget:provider:openai:token:2026-05:settled",
		Reserved:   100,
	}}
	return rc
}

func TestQuotaSettlementMode_StreamMidWithProviderUsage_Settles(t *testing.T) {
	rc := makeRCWithReservation()
	rc.TotalTokens = 80
	rc.TokenSource = "provider"
	rc.DisconnectStage = "stream_mid"

	if got := quotaSettlementMode(rc); got != "settled" {
		t.Fatalf("provider partial usage should settle, got %q", got)
	}
}

func TestQuotaSettlementMode_StreamMidWithEstimated_RollsBack(t *testing.T) {
	rc := makeRCWithReservation()
	rc.TotalTokens = 20 // bytes/4 estimate
	rc.TokenSource = "estimated"
	rc.DisconnectStage = "stream_mid"

	if got := quotaSettlementMode(rc); got != "rollback" {
		t.Fatalf("estimated mid-stream disconnect must rollback (not customer-settleable), got %q", got)
	}
}

func TestQuotaSettlementMode_StreamMidWithEstimatedLocalInput_PartialSettles(t *testing.T) {
	// Stream cut mid-way: input counted from the exact full request text,
	// output only a partial-text estimate. Settle input, roll output back.
	rc := makeRCWithReservation()
	rc.InputTokens = 98
	rc.OutputTokens = 15512
	rc.TotalTokens = 15610
	rc.TokenSource = "estimated"
	rc.InputTokenSource = "estimated_local"
	rc.OutputTokenSource = "estimated"
	rc.DisconnectStage = "stream_mid"

	if got := quotaSettlementMode(rc); got != "partial_settled_input" {
		t.Fatalf("trustworthy input side should partially settle, got %q", got)
	}
	if got := chargeTokensForSettlement(rc, "partial_settled_input"); got != 98 {
		t.Fatalf("partial settle must charge input only, got %d", got)
	}
}

func TestQuotaSettlementMode_StreamMidWithProviderInput_PartialSettles(t *testing.T) {
	// Anthropic message_start arrived with real input tokens but the stream
	// died before message_delta — provider-authoritative input settles.
	rc := makeRCWithReservation()
	rc.InputTokens = 40
	rc.TotalTokens = 45
	rc.TokenSource = "estimated"
	rc.InputTokenSource = "provider"
	rc.OutputTokenSource = "estimated"
	rc.DisconnectStage = "stream_mid"

	if got := quotaSettlementMode(rc); got != "partial_settled_input" {
		t.Fatalf("provider input side should partially settle, got %q", got)
	}
}

func TestQuotaSettlementMode_StreamMidWithByteEstimatedInput_RollsBack(t *testing.T) {
	// Raw byte-size estimate on the input side is not settleable.
	rc := makeRCWithReservation()
	rc.InputTokens = 30
	rc.TotalTokens = 50
	rc.TokenSource = "estimated"
	rc.InputTokenSource = "estimated"
	rc.DisconnectStage = "stream_mid"

	if got := quotaSettlementMode(rc); got != "rollback" {
		t.Fatalf("byte-estimated input must still rollback, got %q", got)
	}
}

func TestQuotaSettlementMode_StreamStart_AlwaysRollsBack(t *testing.T) {
	// Headers received but no SSE chunk. Even if input estimation set
	// TotalTokens, we can't tie that to upstream's actual billing.
	rc := makeRCWithReservation()
	rc.TotalTokens = 5
	rc.TokenSource = "estimated"
	rc.DisconnectStage = "stream_start"

	if got := quotaSettlementMode(rc); got != "rollback" {
		t.Fatalf("stream_start disconnect must rollback, got %q", got)
	}
}

func TestQuotaSettlementMode_StreamStart_WithProviderUsage_RollsBack(t *testing.T) {
	// Very rare: upstream emitted usage before any content chunk. The
	// disconnect happened too early to trust the figure — choose
	// conservative rollback consistent with the docs in §9.11.
	rc := makeRCWithReservation()
	rc.TotalTokens = 5
	rc.TokenSource = "provider"
	rc.DisconnectStage = "stream_start"

	if got := quotaSettlementMode(rc); got != "rollback" {
		t.Fatalf("stream_start disconnect must rollback even with provider usage, got %q", got)
	}
}

func TestQuotaSettlementMode_NonStreaming_Settles(t *testing.T) {
	// Non-streaming requests don't set DisconnectStage. Provider usage
	// settles in full.
	rc := makeRCWithReservation()
	rc.TotalTokens = 120
	rc.TokenSource = "provider"

	if got := quotaSettlementMode(rc); got != "settled" {
		t.Fatalf("non-streaming with usage should settle, got %q", got)
	}
}

func TestQuotaSettlementMode_NonStreamingEstimated_PartialSettles(t *testing.T) {
	// Non-stream 200 with full body in hand but no provider usage: settle
	// the local input count, waive estimated output (same as Billing).
	rc := makeRCWithReservation()
	rc.Stream = false
	rc.InputTokens = 80
	rc.OutputTokens = 40
	rc.TotalTokens = 120
	rc.TokenSource = "estimated"
	rc.InputTokenSource = "estimated_local"
	rc.OutputTokenSource = "estimated_local"

	if got := quotaSettlementMode(rc); got != "partial_settled_input" {
		t.Fatalf("non-stream estimated_local input should partially settle, got %q", got)
	}
	if got := chargeTokensForSettlement(rc, "partial_settled_input"); got != 80 {
		t.Fatalf("partial settle must charge input only, got %d", got)
	}
}

func TestQuotaSettlementMode_NoReservation_StreamStart_IsSkipped(t *testing.T) {
	// Without a reservation, even a stream_start disconnect is a no-op:
	// nothing was held, nothing to rollback.
	rc := model.NewRequestContext(60000)
	stampDispatchRequestMetadata(rc)
	rc.DisconnectStage = "stream_start"

	if got := quotaSettlementMode(rc); got != "skipped" {
		t.Fatalf("no reservation should be skipped, got %q", got)
	}
}

func TestNormalizeReservationRetentionTTLSeconds_BackfillsLegacyPeriodBuckets(t *testing.T) {
	if got := normalizeReservationRetentionTTLSeconds("lifetime", 0); got != 0 {
		t.Fatalf("expected lifetime ttl=0, got %d", got)
	}
	if got := normalizeReservationRetentionTTLSeconds("2099", 0); got <= 31*24*3600 {
		t.Fatalf("expected yearly period ttl to exceed legacy 31d, got %d", got)
	}
	if got := normalizeReservationRetentionTTLSeconds("", 0); got != 31*24*3600 {
		t.Fatalf("expected empty period fallback to legacy 31d, got %d", got)
	}
}

func (m *mockFinalizeRedis) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *mockFinalizeRedis) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
