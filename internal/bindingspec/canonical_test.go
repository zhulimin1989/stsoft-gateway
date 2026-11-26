package bindingspec

import "testing"

// G4 D2 canonicalization table (design/G4-wire-purity-migration.md §3.0 D2 /
// §7 commit 3). NOT wired to any caller yet — Phase 1 connects it at binding
// load. These tests pin the table's semantics ahead of that wiring.
func TestCanonicalProtocol_LegacyVendorValues(t *testing.T) {
	cases := []struct {
		value         string
		wantCanonical string
		wantBundle    string
	}{
		{OutboundGLM, OutboundOpenAI, "glm"},
		{OutboundGLMCoding, OutboundOpenAI, "glm"},
		{OutboundDoubaoArk, OutboundOpenAI, "doubao"},
		{OutboundAzureOpenAI, OutboundOpenAI, "azure"},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			canonical, bundle, isLegacy := CanonicalProtocol(tc.value)
			if !isLegacy {
				t.Fatalf("CanonicalProtocol(%q) isLegacy=false, want true", tc.value)
			}
			if canonical != tc.wantCanonical {
				t.Fatalf("canonical=%q, want %q", canonical, tc.wantCanonical)
			}
			if bundle != tc.wantBundle {
				t.Fatalf("bundle=%q, want %q", bundle, tc.wantBundle)
			}
			// The canonical value must be a real pure dialect, and the bundle
			// preserved by normalization must be exactly the bundle the legacy
			// value resolves today — normalization must never change which
			// adapter executes the request (D2 safety property).
			if !IsOutboundProtocol(canonical) {
				t.Fatalf("canonical %q is not a registered outbound protocol", canonical)
			}
			legacyBundle, ok := AdapterBundleKey(tc.value)
			if !ok || bundle != legacyBundle {
				t.Fatalf("bundle %q != AdapterBundleKey(%q)=%q (ok=%v)", bundle, tc.value, legacyBundle, ok)
			}
		})
	}
}

// glm / glm_coding also appear as legacy INBOUND accepts values; their
// canonical dialect must be a registered inbound protocol so accepts-side
// normalization lands on a decodable value.
func TestCanonicalProtocol_LegacyInboundValuesNormalizeToInboundDialect(t *testing.T) {
	for _, value := range []string{InboundGLM, InboundGLMCoding} {
		canonical, _, isLegacy := CanonicalProtocol(value)
		if !isLegacy {
			t.Fatalf("CanonicalProtocol(%q) isLegacy=false, want true", value)
		}
		if !IsInboundProtocol(canonical) {
			t.Fatalf("canonical %q for inbound legacy %q is not a registered inbound protocol", canonical, value)
		}
	}
}

// Pure dialects (and unknown values) pass through untouched: canonical
// echoes the input, no bundle override, isLegacy=false. openai_responses is
// intentionally NOT in the table — its rename to "responses" is a Phase 3
// decision (design §1.6) and must not ride along with the vendor cleanup.
func TestCanonicalProtocol_NonLegacyPassthrough(t *testing.T) {
	values := []string{
		OutboundOpenAI,
		OutboundAnthropic,
		OutboundGemini,
		OutboundOpenAIResponses,
		OutboundCohereV2,
		InboundResponses,
		"",
		"not_a_protocol",
	}
	for _, value := range values {
		canonical, bundle, isLegacy := CanonicalProtocol(value)
		if isLegacy {
			t.Fatalf("CanonicalProtocol(%q) isLegacy=true, want false", value)
		}
		if canonical != value {
			t.Fatalf("canonical=%q, want passthrough %q", canonical, value)
		}
		if bundle != "" {
			t.Fatalf("bundle=%q, want empty for non-legacy value %q", bundle, value)
		}
	}
}

// The table enumerates exactly the four legacy vendor values — nothing may
// sneak in (or drop out) without failing this pin.
func TestRegisteredLegacyVendorProtocols_Exact(t *testing.T) {
	got := RegisteredLegacyVendorProtocols()
	want := []string{OutboundAzureOpenAI, OutboundDoubaoArk, OutboundGLM, OutboundGLMCoding}
	if len(got) != len(want) {
		t.Fatalf("legacy vendor protocols=%v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("legacy vendor protocols=%v, want %v", got, want)
		}
	}
}
