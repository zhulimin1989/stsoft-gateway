package conformance

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/capabilityspec"
)

// M3: any capability profile whose merged effective set claims
// FeatureStreamingUsage must also support ParamStreamOptions with the
// include_usage field. Gateway force-injects stream_options.include_usage=true
// when StreamingUsageSupport=supported; a mismatched declaration would 4xx
// every stream or silently skip metering.
func TestStreamingUsageProfilesDeclareStreamOptionsIncludeUsage(t *testing.T) {
	names := capabilityprofile.RegisteredProfiles()
	if len(names) == 0 {
		t.Fatal("empty capability profile registry")
	}
	checked := 0
	for _, name := range names {
		eff, err := capabilityprofile.Merge([]string{name}, capabilityprofile.Contract{})
		if err != nil {
			t.Fatalf("Merge(%q): %v", name, err)
		}
		if !containsString(eff.SupportedFeatures, capabilityspec.FeatureStreamingUsage) {
			continue
		}
		checked++
		if !containsString(eff.SupportedParams, capabilityspec.ParamStreamOptions) {
			t.Errorf("profile %q supports FeatureStreamingUsage but omits ParamStreamOptions", name)
			continue
		}
		fields := eff.ParamConstraints[capabilityspec.ParamStreamOptions]
		if !containsString(fields, "include_usage") {
			t.Errorf("profile %q stream_options ParamConstraints must include include_usage; got %v", name, fields)
		}
	}
	if checked == 0 {
		t.Fatal("no Builtin profile declares FeatureStreamingUsage — contract unenforced")
	}
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
