package conformance

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	chatprotocol "github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func TestOpenAICompatibleResponseFixtures(t *testing.T) {
	paths := []string{
		"testdata/minimax_response_extensions.json",
		"testdata/deepseek_reasoning_content.json",
		"testdata/qwen_usage_token_extras.json",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			fixture := loadFixtureForTest(t, path)
			adapter := chatprotocol.NewOpenAI()
			resp, err := adapter.ParseResponse(fixture.Response.RawBody)
			if err != nil {
				t.Fatalf("ParseResponse: %v", err)
			}
			if len(resp.Choices) == 0 {
				t.Fatal("expected at least one choice")
			}
			msg := resp.Choices[0].Message
			if want := fixture.Response.ExpectedReasoningContent; want != "" && msg.ReasoningContent != want {
				t.Fatalf("reasoning_content=%q, want %q", msg.ReasoningContent, want)
			}
			if len(fixture.Response.ExpectedReasoningDetails) > 0 &&
				!jsonRawEqual(msg.ReasoningDetails, fixture.Response.ExpectedReasoningDetails) {
				t.Fatalf("reasoning_details=%s, want %s", msg.ReasoningDetails, fixture.Response.ExpectedReasoningDetails)
			}
			for key, want := range fixture.Response.ExpectedTokenExtras {
				got := resp.Usage.TokenExtras[key]
				if got != want {
					t.Fatalf("token_extra[%s]=%d, want %d; all=%+v", key, got, want, resp.Usage.TokenExtras)
				}
			}
			for key, want := range fixture.Response.ExpectedVendorExtras {
				got := resp.Usage.VendorExtras[key]
				if !vendorExtraMatches(got, want) {
					t.Fatalf("vendor_extra[%s]=%q, want %q; all=%+v", key, got, want, resp.Usage.VendorExtras)
				}
			}
		})
	}
}

func jsonRawEqual(got, want []byte) bool {
	var gotValue, wantValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		return false
	}
	if err := json.Unmarshal(want, &wantValue); err != nil {
		return false
	}
	return reflect.DeepEqual(gotValue, wantValue)
}

func TestFixtureValidator_CoversMiniMaxResponseExtensions(t *testing.T) {
	result := ValidateFixtureDir("testdata", ValidationOptions{
		RequireFixtures:   true,
		RequiredProviders: []string{"moonshot", "minimax", "deepseek", "qwen"},
		RequiredScenarios: []string{"fixed_sampling_defaults", "response_vendor_extensions", "reasoning", "usage"},
	})
	if len(result.Failures) != 0 {
		t.Fatalf("fixture validation failures: %v", result.Failures)
	}
}

func vendorExtraMatches(got, want string) bool {
	if got == want {
		return true
	}
	return strings.Contains(stripJSONWhitespace(got), stripJSONWhitespace(want))
}

func stripJSONWhitespace(in string) string {
	replacer := strings.NewReplacer(" ", "", "\n", "", "\t", "", "\r", "")
	return replacer.Replace(in)
}
