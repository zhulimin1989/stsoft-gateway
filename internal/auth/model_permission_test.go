package auth

import (
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-16 (B 方案): EnforceModelWhitelist toggles enforcement. Legacy
// data (field absent) deserialises to false, preserving the old "skip
// check" behaviour.

// EnforceModelWhitelist=false (default / legacy data) ⇒ no check, regardless of AllowedModels.
func TestModelPermission_EnforceFalse_AlwaysAllowed(t *testing.T) {
	c := NewModelPermissionChecker()
	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o"
	// EnforceModelWhitelist defaults to false (legacy shape).
	rc.Meta = &model.KeyMeta{AllowedModels: []string{}}

	if err := c.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Errorf("enforce=false should always allow (legacy compat): %v", err)
	}
}

// BUG-14 (2026-05-21): semantic flip — a populated AllowedModels list is now
// authoritative on the dispatch path, regardless of EnforceModelWhitelist.
// The pre-BUG-14 semantic ("enforce=false ignores list") was inconsistent
// with /v1/models listing handler (ingress/server.go:357) which filters
// whenever the list is non-empty. That divergence silently bypassed the
// user's restriction on POST /v1/chat/completions while listing gave a
// false sense of security. After this fix:
//
//	AllowedModels=[A] + Enforce=false + Model=B → DENY (publisher data
//	                                                    interpreted fail-safe)
//	AllowedModels=[A] + Enforce=false + Model=A → ALLOW
//	AllowedModels=[]  + Enforce=false           → ALLOW ALL (legacy compat)
//	AllowedModels=[A] + Enforce=true  + Model=B → DENY (unchanged)
//	AllowedModels=[]  + Enforce=true            → DENY ALL (explicit deny)
//
// Publisher should still set Enforce=true when populating the list; this
// gateway change is a defense-in-depth fail-safe against publisher misconfig.
func TestModelPermission_PopulatedList_EnforcesEvenWithoutToggle(t *testing.T) {
	c := NewModelPermissionChecker()
	rc := model.NewRequestContext(60000)
	rc.Model = "claude-sonnet" // not in list
	// NOTE: EnforceModelWhitelist intentionally omitted (false), matching the
	// observed publisher misconfig — the gateway must still enforce.
	rc.Meta = &model.KeyMeta{AllowedModels: []string{"gpt-4o"}}

	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != model.ErrModelNotAllowed {
		t.Errorf("populated list must deny non-listed model even with Enforce=false, got: %v", err)
	}
}

// Companion to the above — populated list + listed model + Enforce=false
// must still pass (only non-listed models get rejected).
func TestModelPermission_PopulatedList_AllowsListedModel(t *testing.T) {
	c := NewModelPermissionChecker()
	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o"
	rc.Meta = &model.KeyMeta{AllowedModels: []string{"gpt-4o"}}

	if err := c.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Errorf("populated list must allow listed model regardless of toggle: %v", err)
	}
}

// Design ref: 测试用例 2.6.2 在白名单中
func TestModelPermission_EnforceTrue_Allowed(t *testing.T) {
	c := NewModelPermissionChecker()
	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o"
	rc.Meta = &model.KeyMeta{
		EnforceModelWhitelist: true,
		AllowedModels:         []string{"gpt-4o", "claude-sonnet"},
	}

	if err := c.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Errorf("model in list should be allowed: %v", err)
	}
}

// Design ref: 测试用例 2.6.3 不在白名单
func TestModelPermission_EnforceTrue_NotAllowed(t *testing.T) {
	c := NewModelPermissionChecker()
	rc := model.NewRequestContext(60000)
	rc.Model = "claude-sonnet"
	rc.Meta = &model.KeyMeta{
		EnforceModelWhitelist: true,
		AllowedModels:         []string{"gpt-4o"},
	}

	if err := c.Check(httptest.NewRequest("POST", "/", nil), rc); err != model.ErrModelNotAllowed {
		t.Errorf("expected ErrModelNotAllowed, got: %v", err)
	}
}

// Design ref: 测试用例 2.6.4 大小写严格匹配
func TestModelPermission_EnforceTrue_CaseSensitive(t *testing.T) {
	c := NewModelPermissionChecker()
	rc := model.NewRequestContext(60000)
	rc.Model = "GPT-4O"
	rc.Meta = &model.KeyMeta{
		EnforceModelWhitelist: true,
		AllowedModels:         []string{"gpt-4o"},
	}

	if err := c.Check(httptest.NewRequest("POST", "/", nil), rc); err != model.ErrModelNotAllowed {
		t.Errorf("expected ErrModelNotAllowed for case mismatch, got: %v", err)
	}
}

func TestModelPermission_EnforceTrue_AliasResolvedToCanonical(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.AliasModels["gpt-4o-latest"] = "gpt-4o"

	c := NewModelPermissionChecker(catalog)
	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o-latest"
	rc.Meta = &model.KeyMeta{
		EnforceModelWhitelist: true,
		AllowedModels:         []string{"gpt-4o"},
	}

	if err := c.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Errorf("alias resolved to canonical should pass: %v", err)
	}
}

func TestModelPermission_EnforceTrue_SkipsModelsListingEndpoint(t *testing.T) {
	c := NewModelPermissionChecker()
	for _, path := range []string{"/v1/models", "/models", "/v1/v1/models"} {
		t.Run(path, func(t *testing.T) {
			rc := model.NewRequestContext(60000)
			rc.Model = ""
			rc.Meta = &model.KeyMeta{
				EnforceModelWhitelist: true,
				AllowedModels:         []string{"gpt-4o"},
			}

			if err := c.Check(httptest.NewRequest("GET", path, nil), rc); err != nil {
				t.Fatalf("%s should bypass model whitelist enforcement and filter later in the handler: %v", path, err)
			}
		})
	}
}
