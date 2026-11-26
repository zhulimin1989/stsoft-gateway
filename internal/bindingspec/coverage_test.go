package bindingspec_test

import (
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/providerprofile"
)

// goldenRegisteredAPITypes locks the set of api_types the gateway currently
// registers (providerprofile builders + aliases). It is a regression guard:
// when someone adds or removes a provider api_type, this test fails and forces
// a conscious decision to also add the binding/compile rule (§12) for it,
// rather than letting a new api_type silently lack a protocol-bindings mapping.
//
// Sorted, includes aliases (zhipu -> glm family, azure -> azure_openai,
// doubao -> doubao_ark per the §12 compile table).
var goldenRegisteredAPITypes = []string{
	"anthropic",
	"ark",
	"azure",
	"cohere_v2",
	"doubao",
	"gemini",
	"glm",
	"glm_coding",
	"openai",
	"openai_responses",
	"zhipu",
}

func TestRegisteredAPITypesGolden(t *testing.T) {
	got := providerprofile.RegisteredAPITypes()
	if !reflect.DeepEqual(got, goldenRegisteredAPITypes) {
		t.Errorf("RegisteredAPITypes drifted from golden.\n got=%q\nwant=%q\n"+
			"If this is intentional, update goldenRegisteredAPITypes AND ensure the "+
			"new api_type has a §12 compile rule (legacy api_type -> outbound_protocol).",
			got, goldenRegisteredAPITypes)
	}
}
