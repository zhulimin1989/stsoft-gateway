package conformance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateFixtureDir_ProfileCoverageGateFailsWhenRequiredScenarioMissing(t *testing.T) {
	dir := t.TempDir()
	writeProfileGateFixture(t, dir, "declares_extension.json", Fixture{
		Provider:         "minimax",
		Model:            "MiniMax-M1",
		OutboundProtocol: "openai_chat_completions",
		Profiles:         []string{"minimax.openai_chat.response_extensions"},
		Scenario:         "config_policy_merge",
		Admission: AdmissionFixture{
			ExpectedDecision: "allow",
			Binding: AdmissionBinding{
				Name:               "minimax-openai",
				TranslatorKey:      "openai",
				CapabilityProfiles: []string{"minimax.openai_chat.response_extensions"},
			},
		},
	})

	result := ValidateFixtureDir(dir, ValidationOptions{
		RequireFixtures: true,
		RequiredProfileCoverage: map[string][]string{
			"minimax.openai_chat.response_extensions": {"response_vendor_extensions"},
		},
	})

	if len(result.Failures) != 1 {
		t.Fatalf("failures=%v, want one profile coverage failure", result.Failures)
	}
	want := "profile minimax.openai_chat.response_extensions declares capability but lacks required fixture scenario: response_vendor_extensions"
	if !strings.Contains(result.Failures[0], want) {
		t.Fatalf("failure=%q, want contains %q", result.Failures[0], want)
	}
}

func TestValidateFixtureDir_ProfileCoverageGatePassesWhenScenarioCovered(t *testing.T) {
	dir := t.TempDir()
	writeProfileGateFixture(t, dir, "declares_extension.json", Fixture{
		Provider:         "minimax",
		Model:            "MiniMax-M1",
		OutboundProtocol: "openai_chat_completions",
		Profiles:         []string{"minimax.openai_chat.response_extensions"},
		Scenario:         "config_policy_merge",
		Admission: AdmissionFixture{
			ExpectedDecision: "allow",
			Binding: AdmissionBinding{
				Name:               "minimax-openai",
				TranslatorKey:      "openai",
				CapabilityProfiles: []string{"minimax.openai_chat.response_extensions"},
			},
		},
	})
	writeProfileGateFixture(t, dir, "covers_extension.json", Fixture{
		Provider:         "minimax",
		Model:            "MiniMax-M1",
		OutboundProtocol: "openai_chat_completions",
		Profiles:         []string{"minimax.openai_chat.response_extensions"},
		Scenario:         "response_vendor_extensions",
		Response: ResponseFixture{
			RawBody:              json.RawMessage(`{"choices":[{"message":{"content":"ok"}}],"reasoning_details":[{"text":"why"}]}`),
			ExpectedVendorExtras: map[string]string{"reasoning_details": `[{"text":"why"}]`},
		},
	})

	result := ValidateFixtureDir(dir, ValidationOptions{
		RequireFixtures: true,
		RequiredProfileCoverage: map[string][]string{
			"minimax.openai_chat.response_extensions": {"response_vendor_extensions"},
		},
	})

	if len(result.Failures) != 0 {
		t.Fatalf("fixture validation failures: %v", result.Failures)
	}
	if result.ByProfile["minimax.openai_chat.response_extensions"] != 2 {
		t.Fatalf("profile count=%d, want 2", result.ByProfile["minimax.openai_chat.response_extensions"])
	}
}

func writeProfileGateFixture(t *testing.T, dir, name string, fixture Fixture) {
	t.Helper()
	data, err := json.Marshal(fixture)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
}
