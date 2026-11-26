package conformance

import (
	"strings"
	"testing"
)

func TestRunReleaseGate_DefaultMatrixPasses(t *testing.T) {
	result := RunReleaseGate("testdata")
	if len(result.Failures) != 0 {
		t.Fatalf("release gate failures: %v", result.Failures)
	}
	if result.Checked == 0 {
		t.Fatal("expected fixtures to be checked")
	}
}

func TestFormatValidationText_IncludesMatrixAndFailures(t *testing.T) {
	result := ValidationResult{
		Checked:    1,
		ByProvider: map[string]int{"moonshot": 1},
		ByScenario: map[string]int{"fixed_sampling_defaults": 1},
		Failures:   []string{"missing required provider: minimax"},
	}
	text := FormatValidationText(result)
	for _, want := range []string{
		"conformance: FAIL",
		"checked: 1",
		"- moonshot: 1",
		"- fixed_sampling_defaults: 1",
		"- missing required provider: minimax",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("report missing %q:\n%s", want, text)
		}
	}
}
