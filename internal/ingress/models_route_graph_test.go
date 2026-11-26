package ingress

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

type modelsRouteGraphMetaChecker struct {
	meta *model.KeyMeta
}

func (c modelsRouteGraphMetaChecker) Name() string { return "models-route-graph-meta" }

func (c modelsRouteGraphMetaChecker) Check(_ *http.Request, rc *model.RequestContext) error {
	rc.Meta = c.meta
	if c.meta != nil {
		rc.KeyID = c.meta.KeyID
		rc.ProductID = c.meta.ScopeAttrs["product_id"]
		rc.UserID = c.meta.ScopeAttrs["user_id"]
	}
	return nil
}

func TestModels_FiltersByProductRouteGraph(t *testing.T) {
	catalog := modelsRouteGraphCatalog()
	index := mustModelsRouteGraphIndex(t, configsync.ProductRouteEnforcementEnforce)
	chain := modelsRouteGraphAuthChain(&model.KeyMeta{
		KeyID:      "key-enforce",
		Status:     model.KeyStatusActive,
		ScopeAttrs: map[string]string{"product_id": "prod_route", "user_id": "user_route"},
	})

	srv := NewServer(testConfig(), nil, chain, ServerOptions{
		Catalog:                    catalog,
		ProductRouteIndex:          index,
		ProductRouteEnforceEnabled: true,
	})
	resp := getModelsForTest(t, srv, "/v1/models")

	if got, want := resp.ids, []string{"gpt-allowed"}; !stringSlicesForTestEqual(got, want) {
		t.Fatalf("visible models=%v, want %v; body=%s", got, want, resp.body)
	}
	assertNoInternalModelFields(t, resp.raw)
}

func TestModels_ShadowDoesNotFilter(t *testing.T) {
	catalog := modelsRouteGraphCatalog()
	index := mustModelsRouteGraphIndex(t, configsync.ProductRouteEnforcementShadow)
	chain := modelsRouteGraphAuthChain(&model.KeyMeta{
		KeyID:      "key-shadow",
		Status:     model.KeyStatusActive,
		ScopeAttrs: map[string]string{"product_id": "prod_route", "user_id": "user_route"},
	})

	srv := NewServer(testConfig(), nil, chain, ServerOptions{
		Catalog:                    catalog,
		ProductRouteIndex:          index,
		ProductRouteEnforceEnabled: true,
	})
	resp := getModelsForTest(t, srv, "/v1/models")

	if got, want := resp.ids, []string{"gpt-allowed", "gpt-removed"}; !stringSlicesForTestEqual(got, want) {
		t.Fatalf("shadow visible models=%v, want %v; body=%s", got, want, resp.body)
	}
}

func TestModels_EnforceGateOffDoesNotFilter(t *testing.T) {
	catalog := modelsRouteGraphCatalog()
	index := mustModelsRouteGraphIndex(t, configsync.ProductRouteEnforcementEnforce)
	chain := modelsRouteGraphAuthChain(&model.KeyMeta{
		KeyID:      "key-gate-off",
		Status:     model.KeyStatusActive,
		ScopeAttrs: map[string]string{"product_id": "prod_route", "user_id": "user_route"},
	})

	srv := NewServer(testConfig(), nil, chain, ServerOptions{
		Catalog:           catalog,
		ProductRouteIndex: index,
	})
	resp := getModelsForTest(t, srv, "/v1/models")

	if got, want := resp.ids, []string{"gpt-allowed", "gpt-removed"}; !stringSlicesForTestEqual(got, want) {
		t.Fatalf("gate-off visible models=%v, want %v; body=%s", got, want, resp.body)
	}
}

func TestModels_KeyMetaAllowedModelsConsistency(t *testing.T) {
	catalog := modelsRouteGraphCatalog()
	chain := modelsRouteGraphAuthChain(&model.KeyMeta{
		KeyID:                 "key-deny-all",
		Status:                model.KeyStatusActive,
		EnforceModelWhitelist: true,
		AllowedModels:         []string{},
		ScopeAttrs:            map[string]string{"product_id": "prod_route", "user_id": "user_route"},
	})

	srv := NewServer(testConfig(), nil, chain, ServerOptions{Catalog: catalog})
	resp := getModelsForTest(t, srv, "/v1/models")

	if len(resp.ids) != 0 {
		t.Fatalf("enforce_model_whitelist=true with empty allowed_models must return no models, got %v body=%s", resp.ids, resp.body)
	}
}

func TestModels_CompatibilityPaths(t *testing.T) {
	catalog := modelsRouteGraphCatalog()
	chain := modelsRouteGraphAuthChain(&model.KeyMeta{
		KeyID:                 "key-compat",
		Status:                model.KeyStatusActive,
		EnforceModelWhitelist: true,
		AllowedModels:         []string{"gpt-allowed"},
		ScopeAttrs:            map[string]string{"user_id": "user_route"},
	})
	chain.Register(auth.NewModelPermissionChecker())
	srv := NewServer(testConfig(), nil, chain, ServerOptions{Catalog: catalog})

	for _, path := range []string{"/models", "/v1/v1/models"} {
		t.Run(path, func(t *testing.T) {
			resp := getModelsForTest(t, srv, path)
			if resp.object != "list" {
				t.Fatalf("%s object=%q, want list; body=%s", path, resp.object, resp.body)
			}
			if got, want := resp.ids, []string{"gpt-allowed"}; !stringSlicesForTestEqual(got, want) {
				t.Fatalf("%s visible models=%v, want %v; body=%s", path, got, want, resp.body)
			}
		})
	}
}

func TestModels_LegacyKeyWithoutProductIDKeepsCatalog(t *testing.T) {
	catalog := modelsRouteGraphCatalog()
	index := mustModelsRouteGraphIndex(t, configsync.ProductRouteEnforcementEnforce)
	chain := modelsRouteGraphAuthChain(&model.KeyMeta{
		KeyID:      "key-legacy",
		Status:     model.KeyStatusActive,
		ScopeAttrs: map[string]string{"user_id": "user_route"},
	})

	srv := NewServer(testConfig(), nil, chain, ServerOptions{
		Catalog:                    catalog,
		ProductRouteIndex:          index,
		ProductRouteEnforceEnabled: true,
	})
	resp := getModelsForTest(t, srv, "/v1/models")

	if got, want := resp.ids, []string{"gpt-allowed", "gpt-removed"}; !stringSlicesForTestEqual(got, want) {
		t.Fatalf("legacy key visible models=%v, want %v; body=%s", got, want, resp.body)
	}
}

func TestModels_SetProductRouteIndexHotUpdatesVisibility(t *testing.T) {
	catalog := modelsRouteGraphCatalog()
	chain := modelsRouteGraphAuthChain(&model.KeyMeta{
		KeyID:      "key-hot",
		Status:     model.KeyStatusActive,
		ScopeAttrs: map[string]string{"product_id": "prod_route", "user_id": "user_route"},
	})

	srv := NewServer(testConfig(), nil, chain, ServerOptions{
		Catalog:                    catalog,
		ProductRouteEnforceEnabled: true,
	})
	before := getModelsForTest(t, srv, "/v1/models")
	if got, want := before.ids, []string{"gpt-allowed", "gpt-removed"}; !stringSlicesForTestEqual(got, want) {
		t.Fatalf("before hot update visible models=%v, want %v; body=%s", got, want, before.body)
	}

	srv.SetProductRouteIndex(mustModelsRouteGraphIndex(t, configsync.ProductRouteEnforcementEnforce))
	after := getModelsForTest(t, srv, "/v1/models")
	if got, want := after.ids, []string{"gpt-allowed"}; !stringSlicesForTestEqual(got, want) {
		t.Fatalf("after hot update visible models=%v, want %v; body=%s", got, want, after.body)
	}
}

func TestNormalizePathLabel_ModelsCompatibilityPaths(t *testing.T) {
	for _, path := range []string{"/v1/models", "/models", "/v1/v1/models"} {
		if got := normalizePathLabel(path); got != "models" {
			t.Fatalf("normalizePathLabel(%q)=%q, want models", path, got)
		}
	}
}

type modelsForTestResponse struct {
	object string
	ids    []string
	raw    []map[string]any
	body   string
}

func getModelsForTest(t *testing.T, srv *Server, path string) modelsForTestResponse {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("%s status=%d body=%s", path, w.Code, w.Body.String())
	}
	var payload struct {
		Object string           `json:"object"`
		Data   []map[string]any `json:"data"`
	}
	body := w.Body.String()
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("%s decode: %v body=%s", path, err, body)
	}
	ids := make([]string, 0, len(payload.Data))
	for _, entry := range payload.Data {
		id, _ := entry["id"].(string)
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return modelsForTestResponse{object: payload.Object, ids: ids, raw: payload.Data, body: body}
}

func modelsRouteGraphAuthChain(meta *model.KeyMeta) *auth.Chain {
	chain := auth.NewChain()
	chain.Register(modelsRouteGraphMetaChecker{meta: meta})
	return chain
}

func modelsRouteGraphCatalog() *model.ModelCatalog {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-allowed", []model.ModelRoute{{
		ProviderID:    "pc_allowed",
		UpstreamName:  "gpt-allowed",
		Priority:      1,
		OwnedBy:       "openai",
		ContextWindow: 128000,
		MaxOutput:     4096,
	}})
	catalog.InjectSingleModel("gpt-removed", []model.ModelRoute{{
		ProviderID:    "pc_removed",
		UpstreamName:  "gpt-removed",
		Priority:      1,
		OwnedBy:       "openai",
		ContextWindow: 128000,
		MaxOutput:     4096,
	}})
	return catalog
}

func mustModelsRouteGraphIndex(t *testing.T, enforcement string) *configsync.ProductRouteIndex {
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
			"prod_route": {
				ProductID:             "prod_route",
				Status:                "active",
				Revision:              12,
				RouteGraphRequired:    true,
				RouteGraphEnforcement: enforcement,
				RouteGraph: configsync.ProductRouteGraph{
					SchemaVersion: configsync.ProductRouteGraphSchemaVersion,
					DefaultTarget: configsync.ProductRouteTarget{
						TargetType: configsync.ProductRouteTargetProductChannel,
						TargetID:   "pc_allowed",
					},
					ProductChannels: []configsync.ProductRouteChannel{
						{
							ID:            "pc_allowed",
							ChannelID:     "ch_allowed",
							ProviderID:    "pc_allowed",
							Status:        "active",
							AllowedModels: []string{"gpt-allowed"},
							Priority:      1,
							Weight:        100,
						},
						{
							ID:            "pc_removed",
							ChannelID:     "ch_removed",
							ProviderID:    "pc_removed",
							Status:        "active",
							AllowedModels: []string{"gpt-removed"},
							Priority:      2,
							Weight:        1,
						},
					},
					Assignments: []configsync.ProductRouteAssignment{{
						ID:           "assign-user",
						ProductID:    "prod_route",
						SubjectType:  configsync.ProductRouteSubjectUser,
						SubjectID:    "user_route",
						ModelPattern: "*",
						TargetType:   configsync.ProductRouteTargetProductChannel,
						TargetID:     "pc_allowed",
						Mode:         configsync.ProductRouteAssignmentOnly,
						Priority:     1,
					}},
				},
			},
		},
	}
	index, err := configsync.CompileProductRouteIndex(cfg)
	if err != nil {
		t.Fatalf("CompileProductRouteIndex: %v", err)
	}
	return index
}

func assertNoInternalModelFields(t *testing.T, entries []map[string]any) {
	t.Helper()
	for _, entry := range entries {
		for _, banned := range []string{"routes", "providers", "channel", "channels", "allowed_channel_ids", "provider_id"} {
			if _, ok := entry[banned]; ok {
				t.Fatalf("/v1/models exposed internal field %q in entry %+v", banned, entry)
			}
		}
	}
}

func stringSlicesForTestEqual(a, b []string) bool {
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
