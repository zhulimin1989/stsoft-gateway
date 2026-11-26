package providerprofile

import "testing"

// TestBuiltinProfileBuildersPresent verifies that every protocol family
// shipped with the gateway has a registered ProfileBuilder keyed by its
// api_type wire value. Built-ins are registered via init() in each
// builtin_<protocol>.go file; this test catches accidental deletions
// that would silently break provider resolution.
func TestBuiltinProfileBuildersPresent(t *testing.T) {
	cases := []struct {
		apiType      string
		wantProtocol string
		wantBundle   string
	}{
		{"openai", "openai", "openai"},
		{"doubao", "openai", "doubao"},
		{"azure", "openai", "azure"},
		{"anthropic", "anthropic", "anthropic"},
		{"gemini", "gemini", "gemini"},
		{"glm", "glm", "glm"},
		{"zhipu", "glm", "glm"}, // backward-compat alias for legacy callers
	}
	for _, c := range cases {
		builder, ok := GetProfileBuilder(c.apiType)
		if !ok {
			t.Errorf("missing ProfileBuilder for api_type=%q", c.apiType)
			continue
		}
		p := builder("test-id")
		if p.UpstreamProtocol != c.wantProtocol {
			t.Errorf("api_type=%q: protocol=%q want %q", c.apiType, p.UpstreamProtocol, c.wantProtocol)
		}
		if p.BundleKey() != c.wantBundle {
			t.Errorf("api_type=%q: bundle=%q want %q", c.apiType, p.BundleKey(), c.wantBundle)
		}
		if p.ID != "test-id" {
			t.Errorf("api_type=%q: ID=%q want %q", c.apiType, p.ID, "test-id")
		}
	}
}

func TestGetProfileBuilder_UnknownReturnsFalse(t *testing.T) {
	if _, ok := GetProfileBuilder("definitely-not-a-real-api-type"); ok {
		t.Fatal("expected false for unknown api_type")
	}
}

func TestRegistry_Reset_ClearsAll(t *testing.T) {
	reg := NewRegistry()
	reg.Register(Profile{ID: "a", UpstreamProtocol: "openai"})
	reg.Register(Profile{ID: "b", UpstreamProtocol: "openai"})
	if _, ok := reg.Get("a"); !ok {
		t.Fatal("setup: a should exist before Reset")
	}
	reg.Reset()
	if _, ok := reg.Get("a"); ok {
		t.Error("Reset should drop registered profile a")
	}
	if _, ok := reg.Get("b"); ok {
		t.Error("Reset should drop registered profile b")
	}
}

func TestRegistryRejectsDuplicate(t *testing.T) {
	reg := NewRegistry()
	reg.Register(Profile{ID: "openai", UpstreamProtocol: "openai"})

	defer func() {
		if recover() == nil {
			t.Fatal("expected duplicate registration panic")
		}
	}()
	reg.Register(Profile{ID: "openai", UpstreamProtocol: "openai"})
}
