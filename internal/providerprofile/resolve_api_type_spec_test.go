package providerprofile

import "testing"

// PR-22AN.5: ResolveAPITypeSpec is the single helper that collapses
// "given api_type X, what does the rest of the system need?" into one
// resolved struct. Planner / transport / validator / precheck all
// consume it; without it they drift on their own ad-hoc derivations
// and a new protocol family ends up half-wired.

func TestResolveAPITypeSpec_KnownApiType(t *testing.T) {
	// "openai" is a built-in builder registered in package init.
	spec, ok := ResolveAPITypeSpec("openai")
	if !ok {
		t.Fatal("openai must resolve")
	}
	if spec.APIType != "openai" {
		t.Fatalf("APIType normalized to lower-cased input, got %q", spec.APIType)
	}
	if spec.UpstreamProtocol == "" {
		t.Fatal("UpstreamProtocol must be populated from Profile")
	}
	if spec.BundleKey == "" {
		t.Fatal("BundleKey must default to UpstreamProtocol when AdapterBundle empty")
	}
	if spec.DefaultAuthType == "" {
		t.Fatal("DefaultAuthType must default to bearer when Profile didn't set one")
	}
}

func TestResolveAPITypeSpec_UnknownApiType(t *testing.T) {
	spec, ok := ResolveAPITypeSpec("not-a-real-provider")
	if ok {
		t.Fatalf("unknown api_type must return ok=false, got spec=%+v", spec)
	}
	// APIType field is still populated so callers can include it in
	// error messages without re-passing the original input.
	if spec.APIType != "not-a-real-provider" {
		t.Fatalf("APIType should still echo the input, got %q", spec.APIType)
	}
	if spec.BundleKey != "" || spec.UpstreamProtocol != "" {
		t.Fatalf("derived fields should be zero on unknown api_type, got %+v", spec)
	}
}

func TestResolveAPITypeSpec_NormalisesWhitespaceAndCase(t *testing.T) {
	spec, ok := ResolveAPITypeSpec("  OpenAI  ")
	if !ok {
		t.Fatal("whitespace-padded uppercased api_type must still resolve")
	}
	if spec.APIType != "openai" {
		t.Fatalf("APIType should be normalised lower-case-no-whitespace, got %q", spec.APIType)
	}
}

// All currently-registered api_types must resolve cleanly — catches
// the case where a new builder forgets to set UpstreamProtocol /
// DefaultAuthType and downstream code silently picks the bearer
// fallback. The test prints which one is missing rather than just
// "false" so the bug location is obvious.
func TestResolveAPITypeSpec_AllRegistered_HaveFullSpec(t *testing.T) {
	for _, at := range RegisteredAPITypes() {
		spec, ok := ResolveAPITypeSpec(at)
		if !ok {
			t.Errorf("registered api_type %q failed to resolve", at)
			continue
		}
		if spec.UpstreamProtocol == "" {
			t.Errorf("api_type %q: empty UpstreamProtocol — builder must set it explicitly", at)
		}
		if spec.BundleKey == "" {
			t.Errorf("api_type %q: empty BundleKey — should default to UpstreamProtocol", at)
		}
	}
}
