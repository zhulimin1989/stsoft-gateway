package providerprofile

import (
	"testing"
)

// RegisterProfileBuilderAlias makes an existing api_type accessible under a
// second name without duplicating the builder. Used for legacy callers
// that still send the old vendor-name convention (e.g. `api_type:"zhipu"`
// when the canonical name is now `glm`). Behaviour:
//   - alias resolves to same Profile as canonical
//   - RegisteredAPITypes() still includes the alias (so validation accepts it)
//   - RegisteredAPITypeAliases() surfaces the alias→canonical mapping for log/UI

func TestRegisterProfileBuilderAlias_ResolvesViaCanonicalBuilder(t *testing.T) {
	resetForTest(t)
	called := 0
	canonicalBuilder := func(id string) Profile {
		called++
		return Profile{ID: id, UpstreamProtocol: "test-proto", DefaultAuthType: AuthBearer}
	}
	RegisterProfileBuilder("test-canonical", canonicalBuilder)
	RegisterProfileBuilderAlias("test-alias", "test-canonical")

	canonicalProfile := buildViaPublic(t, "test-canonical")
	aliasProfile := buildViaPublic(t, "test-alias")

	if canonicalProfile.UpstreamProtocol != aliasProfile.UpstreamProtocol {
		t.Errorf("alias profile differs from canonical: %+v vs %+v", aliasProfile, canonicalProfile)
	}
	if called < 2 {
		t.Errorf("builder must be invoked through both names; called=%d", called)
	}
}

func TestRegisterProfileBuilderAlias_AliasAppearsInRegisteredAPITypes(t *testing.T) {
	resetForTest(t)
	RegisterProfileBuilder("test-canonical", testNoopBuilder)
	RegisterProfileBuilderAlias("test-alias", "test-canonical")

	all := RegisteredAPITypes()
	if !containsString(all, "test-canonical") {
		t.Errorf("canonical missing from RegisteredAPITypes: %v", all)
	}
	if !containsString(all, "test-alias") {
		t.Errorf("alias missing from RegisteredAPITypes (validation path needs it): %v", all)
	}
}

func TestRegisteredAPITypeAliases_ReturnsOnlyAliases(t *testing.T) {
	resetForTest(t)
	RegisterProfileBuilder("test-canonical", testNoopBuilder)
	RegisterProfileBuilder("test-other", testNoopBuilder)
	RegisterProfileBuilderAlias("test-alias", "test-canonical")

	aliases := RegisteredAPITypeAliases()
	if got := aliases["test-alias"]; got != "test-canonical" {
		t.Errorf("alias map[test-alias]=%q, want test-canonical", got)
	}
	if _, found := aliases["test-canonical"]; found {
		t.Errorf("canonical should not appear in alias map: %v", aliases)
	}
	if _, found := aliases["test-other"]; found {
		t.Errorf("unrelated canonical should not appear in alias map: %v", aliases)
	}
}

func TestRegisterProfileBuilderAlias_PanicsOnUnknownCanonical(t *testing.T) {
	resetForTest(t)
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic when canonical not registered, got none")
		}
	}()
	RegisterProfileBuilderAlias("test-alias", "test-nonexistent")
}

func TestRegisterProfileBuilderAlias_PanicsOnAliasCollidingWithBuilder(t *testing.T) {
	resetForTest(t)
	RegisterProfileBuilder("test-canonical", testNoopBuilder)
	RegisterProfileBuilder("test-collision", testNoopBuilder)
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic when alias name collides with existing builder, got none")
		}
	}()
	RegisterProfileBuilderAlias("test-collision", "test-canonical")
}

func TestRegisterProfileBuilderAlias_PanicsOnAliasCollidingWithAlias(t *testing.T) {
	resetForTest(t)
	RegisterProfileBuilder("test-canonical", testNoopBuilder)
	RegisterProfileBuilderAlias("test-alias", "test-canonical")
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic when alias is registered twice, got none")
		}
	}()
	RegisterProfileBuilderAlias("test-alias", "test-canonical")
}

// Live-data sanity: builtin_glm.go registers "zhipu" as an alias for "glm"
// (the canonical Zhipu GLM api_type). The legacy vendor-name convention
// is documented in builtin_glm.go:4-6; this test pins the production
// expectation so a future refactor that flips it back to a duplicate
// RegisterProfileBuilder call surfaces here.
func TestBuiltin_ZhipuIsAliasOfGLM(t *testing.T) {
	aliases := RegisteredAPITypeAliases()
	if got := aliases["zhipu"]; got != "glm" {
		t.Errorf("aliases[zhipu]=%q, want glm — legacy compat at builtin_glm.go:17", got)
	}
}

// ── Helpers ──

func resetForTest(t *testing.T) {
	t.Helper()
	profileBuildersMu.Lock()
	defer profileBuildersMu.Unlock()
	prevBuilders := profileBuilders
	prevAliases := profileAliases
	profileBuilders = map[string]ProfileBuilder{}
	profileAliases = map[string]string{}
	t.Cleanup(func() {
		profileBuildersMu.Lock()
		defer profileBuildersMu.Unlock()
		profileBuilders = prevBuilders
		profileAliases = prevAliases
	})
}

func testNoopBuilder(id string) Profile {
	return Profile{ID: id, UpstreamProtocol: "noop", DefaultAuthType: AuthBearer}
}

func buildViaPublic(t *testing.T, apiType string) Profile {
	t.Helper()
	b, ok := GetProfileBuilder(apiType)
	if !ok {
		t.Fatalf("GetProfileBuilder(%q) returned false", apiType)
	}
	return b("test-id")
}

func containsString(s []string, target string) bool {
	for _, v := range s {
		if v == target {
			return true
		}
	}
	return false
}
