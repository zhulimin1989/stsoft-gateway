package admindebug

// Endpoint-level tests for the handlers added in PR-22F/G/I/J. These are
// the testability gaps the PR submission process missed — they cover
// JSON shape + branch behaviour without requiring a live gateway / browser.
//
// Mock approach: a small infra.RedisClient stub covers Hash + Get methods
// needed by each handler. ConfigLoader is constructed with that mock, so
// loader.LoadAll / loader.BuildModelCatalog work end-to-end through the
// production code paths — admindebug handlers exercise the same code a
// real request would.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/outbox"
)

// adminTestRedis is the minimum infra.RedisClient surface every handler
// here touches (HGet / HGetAll / Get). Other methods are nil-safe
// returns — handlers under test never reach them.
type adminTestRedis struct {
	mu      sync.Mutex
	hashes  map[string]map[string]string
	strings map[string]string
}

func newAdminTestRedis() *adminTestRedis {
	return &adminTestRedis{
		hashes:  map[string]map[string]string{},
		strings: map[string]string{},
	}
}

func (r *adminTestRedis) putHash(key, field, value string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hashes[key] == nil {
		r.hashes[key] = map[string]string{}
	}
	r.hashes[key][field] = value
}

func (r *adminTestRedis) HGet(_ context.Context, key, field string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.hashes[key]; h != nil {
		if v, ok := h[field]; ok {
			return v, nil
		}
	}
	return "", infra.ErrRedisNil
}

func (r *adminTestRedis) HGetAll(_ context.Context, key string) (map[string]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	src := r.hashes[key]
	out := map[string]string{}
	for k, v := range src {
		out[k] = v
	}
	return out, nil
}

func (r *adminTestRedis) Get(_ context.Context, key string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if v, ok := r.strings[key]; ok {
		return v, nil
	}
	return "", infra.ErrRedisNil
}

// --- inert fillers (handlers under test never call these) ---

func (r *adminTestRedis) Set(_ context.Context, _, _ string, _ int) error { return nil }
func (r *adminTestRedis) HSet(_ context.Context, _, _, _ string) error    { return nil }
func (r *adminTestRedis) HDel(_ context.Context, _, _ string) error       { return nil }
func (r *adminTestRedis) Del(_ context.Context, _ string) error           { return nil }
func (r *adminTestRedis) Eval(_ context.Context, _ string, _ []string, _ ...any) (any, error) {
	return nil, nil
}
func (r *adminTestRedis) Incr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (r *adminTestRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) { return 0, nil }
func (r *adminTestRedis) Decr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (r *adminTestRedis) Ping(_ context.Context) error                               { return nil }
func (r *adminTestRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return make(chan string), nil
}
func (r *adminTestRedis) Publish(_ context.Context, _, _ string) error           { return nil }
func (r *adminTestRedis) PTTL(_ context.Context, _ string) (int64, error)        { return -2, nil }
func (r *adminTestRedis) Expire(_ context.Context, _ string, _ int) error        { return nil }
func (r *adminTestRedis) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
func (r *adminTestRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "", nil
}
func (r *adminTestRedis) Close() error { return nil }

func newAdminModule(redis infra.RedisClient) *module {
	loader := configsync.NewConfigLoader(redis)
	return &module{deps: &Deps{Redis: redis, Loader: loader}}
}

// TestHandleStateSummary_IncludesNodeIDAndRegion verifies the summary
// response surfaces NodeID + Region from Deps so multi-region operators
// can tell at a glance which gateway pod produced the response.
func TestHandleStateSummary_IncludesNodeIDAndRegion(t *testing.T) {
	redis := newAdminTestRedis()
	loader := configsync.NewConfigLoader(redis)
	m := &module{deps: &Deps{
		Redis:  redis,
		Loader: loader,
		NodeID: "gateway-pod-7",
		Region: "us-east-1",
	}}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/summary", nil)

	m.handleStateSummary(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200; body=%s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body parse: %v", err)
	}
	if resp["node_id"] != "gateway-pod-7" {
		t.Errorf("node_id: got %v want %q", resp["node_id"], "gateway-pod-7")
	}
	if resp["region"] != "us-east-1" {
		t.Errorf("region: got %v want %q", resp["region"], "us-east-1")
	}
}

// TestHandleStateSummary_EmptyNodeIDAndRegion verifies the fields are
// still present (as empty strings) when Deps doesn't supply them, so
// downstream UI/tooling can rely on the keys existing.
func TestHandleStateSummary_EmptyNodeIDAndRegion(t *testing.T) {
	redis := newAdminTestRedis()
	loader := configsync.NewConfigLoader(redis)
	m := &module{deps: &Deps{Redis: redis, Loader: loader}}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/summary", nil)

	m.handleStateSummary(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200; body=%s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body parse: %v", err)
	}
	nodeID, hasNode := resp["node_id"]
	if !hasNode {
		t.Errorf("node_id key missing from response: %+v", resp)
	}
	if nodeID != "" {
		t.Errorf("node_id: got %v want empty string", nodeID)
	}
	region, hasRegion := resp["region"]
	if !hasRegion {
		t.Errorf("region key missing from response: %+v", resp)
	}
	if region != "" {
		t.Errorf("region: got %v want empty string", region)
	}
}

func TestHandleRedisInspect_MissingKeyIncludesRequestDiagnostics(t *testing.T) {
	m := newAdminModule(newAdminTestRedis())
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/redis/inspect?foo=bar", nil)

	m.handleRedisInspect(w, r)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status: got %d want 400; body=%s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body parse: %v", err)
	}
	errObj, _ := resp["error"].(map[string]any)
	if errObj["raw_query"] != "foo=bar" {
		t.Fatalf("raw_query missing from diagnostic response: %+v", errObj)
	}
	if errObj["request_uri"] == "" || errObj["path"] == "" {
		t.Fatalf("request_uri/path missing from diagnostic response: %+v", errObj)
	}
}

func TestHandleRedisInspect_HashFieldDrillDown(t *testing.T) {
	redis := newAdminTestRedis()
	redis.putHash("gw:model_catalog", "kimi-k2.6", `{"model_id":"kimi-k2.6","max_output":256000}`)
	m := newAdminModule(redis)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/redis/inspect?redis_key=gw%3Amodel_catalog&field=kimi-k2.6", nil)

	m.handleRedisInspect(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200; body=%s", w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body parse: %v", err)
	}
	if resp["type"] != "hash_field" || resp["field"] != "kimi-k2.6" {
		t.Fatalf("unexpected hash-field response: %+v", resp)
	}
	value, _ := resp["value"].(map[string]any)
	if value["max_output"] != float64(256000) {
		t.Fatalf("max_output = %v, want 256000; value=%+v", value["max_output"], value)
	}
}

func TestHandleRedisInspect_LegacyKeyQueryStillWorks(t *testing.T) {
	redis := newAdminTestRedis()
	redis.putHash("gw:model_catalog", "legacy", `{"model_id":"legacy"}`)
	m := newAdminModule(redis)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/redis/inspect?key=gw%3Amodel_catalog&field=legacy", nil)

	m.handleRedisInspect(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status: got %d want 200; body=%s", w.Code, w.Body.String())
	}
}

// =====================================================================
// PR-22G — EmitRecorder + handleEmitStats / handleEmitEvents
// =====================================================================

func TestEmitRecorder_RingBuffer_NewestFirst(t *testing.T) {
	rec := observe.NewInMemoryEmitRecorder(3)
	for i := 0; i < 5; i++ {
		rec.Record(observe.EmitRecord{
			Kind:   outbox.KindUsage,
			Topic:  "gateway.usage_events",
			Result: observe.EmitResultOK,
		})
	}
	if got := rec.BufferedTotal(); got != 3 {
		t.Fatalf("BufferedTotal: got %d want 3 (capacity)", got)
	}
	if got := rec.TotalSeen(); got != 5 {
		t.Fatalf("TotalSeen: got %d want 5 (lifetime)", got)
	}
	snap := rec.Snapshot("", "", 0)
	if len(snap) != 3 {
		t.Fatalf("Snapshot len: got %d want 3", len(snap))
	}
	// Snapshot is newest-first; seq numbers should be 5,4,3.
	if snap[0].Seq != 5 || snap[1].Seq != 4 || snap[2].Seq != 3 {
		t.Errorf("snapshot ordering wrong: %v %v %v", snap[0].Seq, snap[1].Seq, snap[2].Seq)
	}
}

func TestEmitRecorder_FilterByKindAndResult(t *testing.T) {
	rec := observe.NewInMemoryEmitRecorder(10)
	rec.Record(observe.EmitRecord{Kind: outbox.KindUsage, Result: observe.EmitResultOK})
	rec.Record(observe.EmitRecord{Kind: outbox.KindOps, Result: observe.EmitResultOK})
	rec.Record(observe.EmitRecord{Kind: outbox.KindUsage, Result: observe.EmitResultFailL2})

	usage := rec.Snapshot(outbox.KindUsage, "", 0)
	if len(usage) != 2 {
		t.Errorf("filter by kind=usage: got %d want 2", len(usage))
	}
	failL2 := rec.Snapshot("", observe.EmitResultFailL2, 0)
	if len(failL2) != 1 {
		t.Errorf("filter by result=fail_l2: got %d want 1", len(failL2))
	}
	counts := rec.Counts()
	if counts["usage:ok"] != 1 || counts["ops:ok"] != 1 || counts["usage:fail_l2"] != 1 {
		t.Errorf("Counts wrong: %+v", counts)
	}
}

func TestHandleEmitStats_NoRecorder_DisabledFlag(t *testing.T) {
	observe.SetEmitRecorder(nil)
	defer observe.SetEmitRecorder(nil)

	m := newAdminModule(newAdminTestRedis())
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/emit_stats", nil)
	m.handleEmitStats(w, r)
	if w.Code != 200 {
		t.Fatalf("status: got %d want 200", w.Code)
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body parse: %v", err)
	}
	if resp["enabled"] != false {
		t.Errorf("enabled: got %v want false", resp["enabled"])
	}
}

func TestHandleEmitStats_WithRecorder_ReturnsCounts(t *testing.T) {
	rec := observe.NewInMemoryEmitRecorder(100)
	rec.Record(observe.EmitRecord{Kind: outbox.KindUsage, Result: observe.EmitResultOK})
	rec.Record(observe.EmitRecord{Kind: outbox.KindOps, Result: observe.EmitResultFailL2})
	observe.SetEmitRecorder(rec)
	defer observe.SetEmitRecorder(nil)

	m := newAdminModule(newAdminTestRedis())
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/emit_stats", nil)
	m.handleEmitStats(w, r)

	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["enabled"] != true {
		t.Fatalf("enabled: got %v want true", resp["enabled"])
	}
	counts, _ := resp["counts"].(map[string]any)
	if counts["usage:ok"] != float64(1) || counts["ops:fail_l2"] != float64(1) {
		t.Errorf("counts: %+v", counts)
	}
}

func TestHandleEmitEvents_FilterAndPayloadPresent(t *testing.T) {
	rec := observe.NewInMemoryEmitRecorder(10)
	rec.Record(observe.EmitRecord{
		Kind:    outbox.KindUsage,
		Topic:   "gateway.usage_events",
		Result:  observe.EmitResultOK,
		Payload: json.RawMessage(`{"request_id":"r-1","tenant":"t-1"}`),
	})
	rec.Record(observe.EmitRecord{
		Kind:    outbox.KindOps,
		Topic:   "gateway.ops_events",
		Result:  observe.EmitResultFailL2,
		ErrMsg:  "kafka timeout",
		Payload: json.RawMessage(`{"request_id":"r-2"}`),
	})
	observe.SetEmitRecorder(rec)
	defer observe.SetEmitRecorder(nil)

	m := newAdminModule(newAdminTestRedis())
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/emit_events?kind=usage", nil)
	m.handleEmitEvents(w, r)

	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	events, _ := resp["events"].([]any)
	if len(events) != 1 {
		t.Fatalf("filter kind=usage: got %d events want 1", len(events))
	}
	first := events[0].(map[string]any)
	if first["kind"] != "usage" {
		t.Errorf("event kind: got %v want usage", first["kind"])
	}
	payload, ok := first["payload"].(map[string]any)
	if !ok || payload["request_id"] != "r-1" {
		t.Errorf("payload missing or wrong: %+v", first["payload"])
	}
}

// =====================================================================
// PR-22I — buildModelMapRows + handleStateModelMap
// =====================================================================

func TestBuildModelMapRows_AllVerdictBranches(t *testing.T) {
	gw := configsync.EmptyGatewayConfig()
	// 1. usable: model + active route + active provider + 1 enabled key
	gw.ModelCatalog["gpt-4o"] = configsync.ModelCatalogEntry{ModelID: "gpt-4o", DisplayName: "GPT-4o"}
	gw.Routes["gpt-4o"] = configsync.RouteConfig{
		ModelID: "gpt-4o",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o-2024", Status: "active", Priority: 1},
		},
	}
	gw.Providers["openai"] = configsync.ProviderInfo{ID: "openai", Status: "active"}
	gw.KeyPools["openai"] = configsync.KeyPoolConfig{Entries: []configsync.KeyPoolEntry{
		{KeyID: "k1", Status: "enabled"},
	}}
	// 2. no_active_keys: route + provider OK but pool empty
	gw.ModelCatalog["claude-3"] = configsync.ModelCatalogEntry{ModelID: "claude-3"}
	gw.Routes["claude-3"] = configsync.RouteConfig{
		ModelID: "claude-3",
		Providers: []configsync.RouteEntry{
			{ProviderID: "anthropic", Status: "active"},
		},
	}
	gw.Providers["anthropic"] = configsync.ProviderInfo{ID: "anthropic", Status: "active"}
	// (no KeyPools entry → no_active_keys)
	// 3. provider_disabled
	gw.ModelCatalog["gemini-1.5"] = configsync.ModelCatalogEntry{ModelID: "gemini-1.5"}
	gw.Routes["gemini-1.5"] = configsync.RouteConfig{
		Providers: []configsync.RouteEntry{
			{ProviderID: "gemini", Status: "active"},
		},
	}
	gw.Providers["gemini"] = configsync.ProviderInfo{ID: "gemini", Status: "disabled"}
	// 4. route_disabled
	gw.ModelCatalog["kimi-k2"] = configsync.ModelCatalogEntry{ModelID: "kimi-k2"}
	gw.Routes["kimi-k2"] = configsync.RouteConfig{
		Providers: []configsync.RouteEntry{
			{ProviderID: "kimi", Status: "disabled"},
		},
	}
	gw.Providers["kimi"] = configsync.ProviderInfo{ID: "kimi", Status: "active"}
	// 5. provider_not_found
	gw.ModelCatalog["mystery-model"] = configsync.ModelCatalogEntry{ModelID: "mystery-model"}
	gw.Routes["mystery-model"] = configsync.RouteConfig{
		Providers: []configsync.RouteEntry{
			{ProviderID: "never-registered", Status: "active"},
		},
	}
	// 6. no_route_configured: model in catalog, no Routes
	gw.ModelCatalog["orphan-model"] = configsync.ModelCatalogEntry{ModelID: "orphan-model"}
	// 7. orphan_route: routes has entry, ModelCatalog doesn't
	gw.Routes["zombie-route"] = configsync.RouteConfig{
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", Status: "active"},
		},
	}

	rows := buildModelMapRows(gw)
	verdicts := map[string]int{}
	for _, row := range rows {
		verdicts[row.Verdict]++
	}
	want := map[string]int{
		"usable":              1,
		"no_active_keys":      1,
		"provider_disabled":   1,
		"route_disabled":      1,
		"provider_not_found":  1,
		"no_route_configured": 1,
		"orphan_route":        1,
	}
	for k, v := range want {
		if verdicts[k] != v {
			t.Errorf("verdict %q: got %d want %d (full map: %+v)", k, verdicts[k], v, verdicts)
		}
	}
}

func TestBuildModelMapRows_KeypoolCoolingDegraded(t *testing.T) {
	gw := configsync.EmptyGatewayConfig()
	gw.ModelCatalog["m"] = configsync.ModelCatalogEntry{ModelID: "m"}
	gw.Routes["m"] = configsync.RouteConfig{
		Providers: []configsync.RouteEntry{{ProviderID: "p", Status: "active"}},
	}
	gw.Providers["p"] = configsync.ProviderInfo{ID: "p", Status: "active"}
	gw.KeyPools["p"] = configsync.KeyPoolConfig{Entries: []configsync.KeyPoolEntry{
		{KeyID: "k1", Status: "cooling"},
	}}
	rows := buildModelMapRows(gw)
	if len(rows) != 1 || rows[0].Verdict != "degraded_cooling" {
		t.Fatalf("expected degraded_cooling, got %+v", rows)
	}
	if rows[0].KeypoolCooling != 1 {
		t.Errorf("KeypoolCooling: got %d want 1", rows[0].KeypoolCooling)
	}
}

func TestHandleStateModelMap_ReturnsJoinedJSON(t *testing.T) {
	redis := newAdminTestRedis()
	// Seed Redis with minimal data so loader.LoadAll returns it.
	redis.putHash("gw:model_catalog", "gpt-4o",
		`{"model_id":"gpt-4o","display_name":"GPT-4o"}`)
	redis.putHash("gw:routes", "gpt-4o",
		`{"model_id":"gpt-4o","providers":[{"provider_id":"openai","status":"active"}]}`)
	redis.putHash("gw:providers", "openai",
		`{"id":"openai","status":"active","name":"OpenAI","protocol_bindings":[{"name":"openai-chat","outbound_protocol":"openai","path_prefix":"/v1","auth_scheme":"bearer","translator":"passthrough","accepts":[{"protocol":"openai","capabilities":["chat"],"request_contract":"chat_completions"}]}]}`)

	m := newAdminModule(redis)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/model_map", nil)
	m.handleStateModelMap(w, r)
	if w.Code != 200 {
		t.Fatalf("status: %d body: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	rows, _ := resp["rows"].([]any)
	if len(rows) == 0 {
		t.Fatalf("rows empty; body: %s", w.Body.String())
	}
	first := rows[0].(map[string]any)
	if first["model_id"] != "gpt-4o" {
		t.Errorf("first row model_id: %v", first["model_id"])
	}
	// pool is empty → no_active_keys
	if first["verdict"] != "no_active_keys" {
		t.Errorf("expected no_active_keys (no keypool), got %v", first["verdict"])
	}
}

// =====================================================================
// PR-22J — handleStateResolveModel
// =====================================================================

func TestHandleStateResolveModel_MissingParam(t *testing.T) {
	m := newAdminModule(newAdminTestRedis())
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/resolve_model", nil)
	m.handleStateResolveModel(w, r)
	if w.Code != 400 {
		t.Fatalf("expected 400 missing model, got %d", w.Code)
	}
}

func TestHandleStateResolveModel_ModelNotFound(t *testing.T) {
	m := newAdminModule(newAdminTestRedis())
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/resolve_model?model=nonexistent", nil)
	m.handleStateResolveModel(w, r)
	if w.Code != 200 {
		t.Fatalf("status: %d body: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	errObj, _ := resp["error"].(map[string]any)
	if errObj == nil || errObj["reason"] != "MODEL_NOT_FOUND" {
		// PlannerError.Reason canonical string — match either case as a safety net.
		if errObj == nil || !strings.Contains(strings.ToLower(errObj["reason"].(string)), "model_not_found") {
			t.Errorf("expected MODEL_NOT_FOUND reason, got %+v", resp["error"])
		}
	}
}

func TestHandleStateResolveModel_HappyPath(t *testing.T) {
	redis := newAdminTestRedis()
	redis.putHash("gw:model_catalog", "gpt-4o",
		`{"model_id":"gpt-4o","display_name":"GPT-4o","capabilities":["chat"]}`)
	redis.putHash("gw:routes", "gpt-4o",
		`{"model_id":"gpt-4o","providers":[{"provider_id":"openai","upstream_model":"gpt-4o-2024","status":"active"}]}`)
	redis.putHash("gw:providers", "openai",
		`{"id":"openai","status":"active","name":"OpenAI","protocol_bindings":[{"name":"openai-chat","outbound_protocol":"openai","path_prefix":"/v1","auth_scheme":"bearer","translator":"passthrough","accepts":[{"protocol":"openai","capabilities":["chat"],"request_contract":"chat_completions"}]}]}`)

	m := newAdminModule(redis)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/resolve_model?model=gpt-4o", nil)
	m.handleStateResolveModel(w, r)
	if w.Code != 200 {
		t.Fatalf("status: %d body: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["error"] != nil {
		t.Fatalf("unexpected error: %v", resp["error"])
	}
	result, _ := resp["result"].(map[string]any)
	if result == nil {
		t.Fatalf("missing result in resp: %+v", resp)
	}
	evals, _ := result["evaluations"].([]any)
	if len(evals) != 1 {
		t.Fatalf("expected 1 evaluation, got %d", len(evals))
	}
	first := evals[0].(map[string]any)
	if first["provider_id"] != "openai" || first["accepted"] != true {
		t.Errorf("evaluation: %+v", first)
	}
	binding, _ := first["binding"].(map[string]any)
	if binding == nil || binding["name"] != "openai-chat" || binding["outbound_protocol"] != "openai" {
		t.Fatalf("missing binding capability debug info: %+v", first)
	}
	if binding["effective_capability"] == nil || binding["capability_decision"] == nil {
		t.Fatalf("binding debug must include effective capability and decision: %+v", binding)
	}
}

func TestHandleStateResolveModel_CountTokensBindingReject(t *testing.T) {
	redis := newAdminTestRedis()
	redis.putHash("gw:model_catalog", "claude-sonnet",
		`{"model_id":"claude-sonnet","display_name":"Claude Sonnet","capabilities":["chat"]}`)
	redis.putHash("gw:routes", "claude-sonnet",
		`{"model_id":"claude-sonnet","providers":[{"provider_id":"anthropic","upstream_model":"claude-sonnet","status":"active"}]}`)
	redis.putHash("gw:providers", "anthropic",
		`{"id":"anthropic","status":"active","name":"Anthropic","base_url":"https://api.anthropic.com","protocol_bindings":[{"name":"anthropic-messages","outbound_protocol":"anthropic","path_prefix":"/v1","auth_scheme":"x-api-key","translator":"passthrough","accepts":[{"protocol":"anthropic","capabilities":["chat"],"request_contract":"anthropic_messages"}]}]}`)

	m := newAdminModule(redis)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/admindebug/state/resolve_model", strings.NewReader(
		`{"model":"claude-sonnet","inbound_protocol":"anthropic","capability":"count_tokens","request_contract":"anthropic_count_tokens"}`,
	))
	m.handleStateResolveModel(w, r)
	if w.Code != 200 {
		t.Fatalf("status: %d body: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	result, _ := resp["result"].(map[string]any)
	evals, _ := result["evaluations"].([]any)
	if len(evals) != 1 {
		t.Fatalf("expected 1 evaluation, got %+v", result)
	}
	first := evals[0].(map[string]any)
	if first["accepted"] != false || first["reject_stage"] != "binding" {
		t.Fatalf("route must be rejected at binding stage: %+v", first)
	}
	binding, _ := first["binding"].(map[string]any)
	if binding["binding_error"] != "binding_not_available" || binding["missing_capability"] != "count_tokens" {
		t.Fatalf("binding diagnostics missing count_tokens reject: %+v", binding)
	}
}

// =====================================================================
// PR-22F — handleStateKeyMeta (single + all)
// =====================================================================

func TestHandleStateKeyMeta_AllMode_HGETALLs(t *testing.T) {
	redis := newAdminTestRedis()
	redis.putHash("gw:keymeta", "deadbeef01",
		`{"key_id":"k-1","status":"active"}`)
	redis.putHash("gw:keymeta", "deadbeef02",
		`{"key_id":"k-2","status":"disabled"}`)

	m := newAdminModule(redis)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/keymeta", nil)
	m.handleStateKeyMeta(w, r)
	if w.Code != 200 {
		t.Fatalf("status: %d body: %s", w.Code, w.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["count"] != float64(2) {
		t.Errorf("count: got %v want 2", resp["count"])
	}
	keymetas, _ := resp["keymetas"].(map[string]any)
	if _, ok := keymetas["deadbeef01"]; !ok {
		t.Errorf("missing deadbeef01 in keymetas: %+v", keymetas)
	}
}

func TestHandleStateKeyMeta_SingleHash_HGetsCorrectKey(t *testing.T) {
	redis := newAdminTestRedis()
	// Pre-22F bug was Get("gw:keymeta:"+hash) — this test ensures the
	// fix uses HGet("gw:keymeta", hash) instead.
	redis.putHash("gw:keymeta", "abcd",
		`{"key_id":"k-99","status":"active"}`)

	m := newAdminModule(redis)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/admindebug/state/keymeta?hash=abcd", nil)
	m.handleStateKeyMeta(w, r)
	var resp map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["found"] != true {
		t.Fatalf("expected found=true (post-bug-fix), got %+v", resp)
	}
	meta, _ := resp["meta"].(map[string]any)
	if meta["key_id"] != "k-99" {
		t.Errorf("meta.key_id: got %v want k-99", meta["key_id"])
	}
}
