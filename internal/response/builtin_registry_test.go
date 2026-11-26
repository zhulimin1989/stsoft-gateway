package response

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestNewDefaultFormatterRegistry(t *testing.T) {
	reg := NewDefaultFormatterRegistry()

	cases := []string{
		model.ResponseContractChatCompletions,
		model.ResponseContractResponses,
		model.ResponseContractAnthropic,
		model.ResponseContractGemini,
	}
	for _, contract := range cases {
		if got := reg.Get(contract); got == nil {
			t.Fatalf("expected formatter for contract %q", contract)
		}
	}
}
