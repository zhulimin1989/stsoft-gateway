package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/runtime"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// memSessionStore is an in-memory ResponseStore for e2e tests. It implements
// both runtime.ResponseStore.Put (used by dispatch write-back) and
// routing.SessionAffinityLookup.Get (used by Planner). task #103.
type memSessionStore struct {
	mu    sync.Mutex
	store map[string]runtime.ResponseAffinity
}

func newMemSessionStore() *memSessionStore {
	return &memSessionStore{store: make(map[string]runtime.ResponseAffinity)}
}

func (m *memSessionStore) Put(_ context.Context, id string, aff runtime.ResponseAffinity) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.store[id] = aff
	return nil
}

func (m *memSessionStore) Get(_ context.Context, id string) (*routing.SessionAffinity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	aff, ok := m.store[id]
	if !ok {
		return nil, nil
	}
	return &routing.SessionAffinity{
		ProviderID: aff.ProviderID,
		KeyID:      aff.KeyID,
	}, nil
}

// newStatefulGateway builds a gateway with two routes for the same logical
// model so we can verify session affinity actually narrows the candidate
// list. Both routes point to upstream HTTP servers the test controls.
func newStatefulGateway(modelID string, routes []model.ModelRoute, keys []model.PoolKey, store *memSessionStore) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel(modelID, routes)

	pool := model.NewKeyPool()
	for _, k := range keys {
		pool.SetProviderKeys(k.ProviderID, append(pool.ProviderKeys()[k.ProviderID], k))
	}

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	planner.SetSessionAffinity(store)
	// Stateful Responses tests send previous_response_id / store on the
	// second turn. Post-2026-05-26, the gateway permanently rejects
	// stateful fields on Compatible bindings (enforceResponsesContract
	// returns 400 responses_native_required), so any test that exercises
	// stateful affinity MUST register a native openai_responses binding.
	providerIDs := make(map[string]struct{}, len(routes))
	for _, r := range routes {
		providerIDs[r.ProviderID] = struct{}{}
	}
	snapshot := routing.MapProviderSnapshot{}
	for id := range providerIDs {
		snapshot[id] = configsync.ProviderInfo{
			ID:               id,
			ProtocolBindings: e2eProtocolBindings([]string{"openai_responses"}),
		}
	}
	planner.SetProviderSnapshot(snapshot)
	gates := providerctl.NewGateChain()
	adapters := crossProtocolAdapters()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, crossProtocolFormatters())
	dispatcher.SetResponseStore(store)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

// task #103: first turn lands on whichever route, response.id gets stored;
// second turn carrying previous_response_id MUST land on the same key.
func TestE2E_ResponsesStatefulAffinity_RoutesSecondTurnToSameKey(t *testing.T) {
	var hits1, hits2 int
	var mu sync.Mutex

	makeUpstream := func(label string, hitCounter *int) *ipv4TestServer {
		return newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			*hitCounter++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "chatcmpl-" + label + "-resp",
				"choices": []any{
					map[string]any{
						"index":         0,
						"message":       map[string]any{"role": "assistant", "content": "from " + label},
						"finish_reason": "stop",
					},
				},
				"usage": map[string]int{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
			})
		}))
	}

	up1 := makeUpstream("k1", &hits1)
	up2 := makeUpstream("k2", &hits2)
	defer up1.Close()
	defer up2.Close()

	store := newMemSessionStore()
	gateway := newIPv4TestServer(t, newStatefulGateway("gpt-4o",
		[]model.ModelRoute{
			{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up1.URL, Priority: 1},
			{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up2.URL, Priority: 2},
		},
		[]model.PoolKey{
			{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret-1", Status: "enabled", Priority: 1},
			{ID: "k2", ProviderID: "openai", Plaintext: "openai-secret-2", Status: "enabled", Priority: 2},
		}, store))
	defer gateway.Close()

	// Turn 1: no previous_response_id. With PriorityModelSelector, route priority
	// 1 (up1) should win. Affinity write-back should map response id → k1.
	body1 := `{"model":"gpt-4o","input":"hello"}`
	resp1, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body1))
	if err != nil {
		t.Fatalf("turn 1 request failed: %v", err)
	}
	defer resp1.Body.Close()
	body1Bytes, _ := io.ReadAll(resp1.Body)
	var payload1 map[string]any
	if err := json.Unmarshal(body1Bytes, &payload1); err != nil {
		t.Fatalf("decode turn 1 response: %v", err)
	}
	respID := payload1["id"].(string)
	if respID == "" {
		t.Fatalf("turn 1 missing response id, got %+v", payload1)
	}
	if hits1 != 1 || hits2 != 0 {
		t.Fatalf("turn 1 expected up1 hit, got hits1=%d hits2=%d", hits1, hits2)
	}

	// Turn 2: send previous_response_id back. Affinity should collapse plans
	// to the same upstream (up1 again), even though PriorityModelSelector would
	// otherwise still pick priority 1 anyway — the meaningful test below
	// flips the priorities.
	body2 := `{"model":"gpt-4o","input":"continue","previous_response_id":"` + respID + `"}`
	resp2, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body2))
	if err != nil {
		t.Fatalf("turn 2 request failed: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("turn 2 expected 200, got %d", resp2.StatusCode)
	}
	if hits1 != 2 || hits2 != 0 {
		t.Fatalf("turn 2 expected affinity to up1 (hits1=2 hits2=0), got hits1=%d hits2=%d", hits1, hits2)
	}
}

// task #103: when the affinity record points to a key that the planner
// would *not* normally pick (i.e. lower priority), affinity must still
// override the selector. This is the substantive test — it would fail
// without filterPlansByAffinity.
//
// Uses one upstream URL and detects the actual key picked via the
// Authorization header (each key has a distinct secret), since the planner
// pairs routes × keys and the URL-per-key trick would fail.
func TestE2E_ResponsesStatefulAffinity_OverridesSelectorPriority(t *testing.T) {
	var seenAuth string
	var mu sync.Mutex

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenAuth = r.Header.Get("Authorization")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-resp",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "ok"},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]int{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
		})
	}))
	defer up.Close()

	// Pre-seed as if a prior turn had landed on k2 (LOWER priority).
	store := newMemSessionStore()
	preID := "chatcmpl-prior-on-k2"
	_ = store.Put(context.Background(), preID, runtime.ResponseAffinity{
		ProviderID:    "openai",
		KeyID:         "k2",
		UpstreamModel: "gpt-4o",
	})

	gateway := newIPv4TestServer(t, newStatefulGateway("gpt-4o",
		[]model.ModelRoute{
			{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1},
		},
		[]model.PoolKey{
			{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret-1", Status: "enabled", Priority: 1},
			{ID: "k2", ProviderID: "openai", Plaintext: "openai-secret-2", Status: "enabled", Priority: 2},
		}, store))
	defer gateway.Close()

	body := `{"model":"gpt-4o","input":"continue","previous_response_id":"` + preID + `"}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	// Without affinity, PriorityKeySelector would pick k1 (priority 1) →
	// Authorization "Bearer openai-secret-1". Affinity must force k2.
	if seenAuth != "Bearer openai-secret-2" {
		t.Fatalf("expected affinity to override priority and route to k2, got Authorization=%q", seenAuth)
	}
}

// task #103: an unknown previous_response_id (TTL expired / never stored)
// must NOT block the request — fall through to normal routing.
func TestE2E_ResponsesStatefulAffinity_MissFallsThroughToNormalRouting(t *testing.T) {
	var hits int
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-fresh",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "ok"},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	defer up.Close()

	store := newMemSessionStore() // empty — guaranteed miss
	gateway := newIPv4TestServer(t, newStatefulGateway("gpt-4o",
		[]model.ModelRoute{
			{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1},
		},
		[]model.PoolKey{
			{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1},
		}, store))
	defer gateway.Close()

	body := `{"model":"gpt-4o","input":"hi","previous_response_id":"chatcmpl-does-not-exist"}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("affinity miss should fail-open, got status %d", resp.StatusCode)
	}
	if hits != 1 {
		t.Fatalf("expected normal routing to upstream, got hits=%d", hits)
	}
}

// task #103: store=false opts the turn out of affinity write-back. Followups
// carrying that response.id must NOT find any record (treat as miss).
func TestE2E_ResponsesStatefulAffinity_StoreFalseSkipsWriteBack(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-no-store",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "no-store"},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	defer up.Close()

	store := newMemSessionStore()
	gateway := newIPv4TestServer(t, newStatefulGateway("gpt-4o",
		[]model.ModelRoute{
			{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1},
		},
		[]model.PoolKey{
			{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1},
		}, store))
	defer gateway.Close()

	body := `{"model":"gpt-4o","input":"hi","store":false}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	// Verify no record was written.
	aff, _ := store.Get(context.Background(), "chatcmpl-no-store")
	if aff != nil {
		t.Fatalf("store=false should suppress affinity write-back, got %+v", aff)
	}
}
