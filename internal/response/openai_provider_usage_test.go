package response

import (
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func TestOpenAINonStreamFastAndAdapterPathsShareProviderEvidence(t *testing.T) {
	raw := []byte(`{
		"id":"chatcmpl-kimi-evidence","object":"chat.completion","model":"kimi-k2.6",
		"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],
		"usage":{"prompt_tokens":8,"completion_tokens":2,"total_tokens":10,"cached_tokens":8}
	}`)

	fastRC := model.NewRequestContext(1_000)
	t.Cleanup(func() { model.ReleaseRequestContext(fastRC) })
	fastRC.ExecutedOutboundProtocol = bindingspec.OutboundOpenAI
	fastRC.StatusCode = 200
	ExtractUsage(raw, fastRC)

	stdResp, err := chat.NewOpenAI().ParseResponse(raw)
	if err != nil {
		t.Fatalf("adapter ParseResponse: %v", err)
	}
	adapterRC := model.NewRequestContext(1_000)
	t.Cleanup(func() { model.ReleaseRequestContext(adapterRC) })
	adapterRC.ExecutedOutboundProtocol = bindingspec.OutboundOpenAI
	adapterRC.StatusCode = 200
	applyUsageToRequestContext(adapterRC, stdResp.Usage)

	wantDimensions := []string{"input_tokens", "output_tokens", "cache_read_input_tokens"}
	for name, rc := range map[string]*model.RequestContext{"fast": fastRC, "adapter": adapterRC} {
		if rc.ProviderUsage == nil || !rc.ProviderUsage.IsCompleteAndValid() {
			t.Fatalf("%s provider snapshot=%+v, want complete", name, rc.ProviderUsage)
		}
		if rc.InputTokens != 8 || rc.OutputTokens != 2 || rc.TotalTokens != 10 || rc.TokenSource != "provider" {
			t.Fatalf("%s tokens=%d/%d/%d source=%q", name, rc.InputTokens, rc.OutputTokens, rc.TotalTokens, rc.TokenSource)
		}
		if got := rc.ProviderUsage.DimensionsPresent(); !sameOpenAIUsageDimensions(got, wantDimensions) {
			t.Fatalf("%s dimensions=%v, want %v", name, got, wantDimensions)
		}
		event := observe.BuildUsageEvent(rc)
		if event.UsageEvidence == nil || event.UsageEvidence.Status != model.UsageEvidenceStatusComplete ||
			event.UsageEvidence.Source != model.UsageEvidenceSourceProviderResponse ||
			!sameOpenAIUsageDimensions(event.UsageEvidence.DimensionsPresent, wantDimensions) ||
			!strings.HasPrefix(event.ProviderUsageHash, "sha256:") {
			t.Fatalf("%s UsageEvent evidence=%+v hash=%q", name, event.UsageEvidence, event.ProviderUsageHash)
		}
		if event.ProviderReconciliationRequired == nil || *event.ProviderReconciliationRequired {
			t.Fatalf("%s reconciliation=%v, want false", name, event.ProviderReconciliationRequired)
		}
	}
	if fastRC.ProviderUsage.Hash() != adapterRC.ProviderUsage.Hash() {
		t.Fatalf("fast/adapter provider hashes differ: %q vs %q",
			fastRC.ProviderUsage.Hash(), adapterRC.ProviderUsage.Hash())
	}
}

func TestOpenAINonStreamCompatibleAliasesUseOpenAIWireEvidence(t *testing.T) {
	raw := []byte(`{
		"id":"chatcmpl-compatible-evidence","object":"chat.completion","model":"compatible-model",
		"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],
		"usage":{"prompt_tokens":8,"completion_tokens":2,"total_tokens":10,"cached_tokens":8}
	}`)
	adapterResponse, err := chat.NewOpenAI().ParseResponse(raw)
	if err != nil {
		t.Fatalf("adapter ParseResponse: %v", err)
	}
	if adapterResponse.Usage.ProviderUsage == nil {
		t.Fatal("adapter provider snapshot is nil")
	}

	for _, protocol := range []string{
		bindingspec.OutboundOpenAI,
		bindingspec.OutboundGLM,
		bindingspec.OutboundGLMCoding,
		bindingspec.OutboundDoubaoArk,
		bindingspec.OutboundAzureOpenAI,
	} {
		t.Run(protocol, func(t *testing.T) {
			rc := model.NewRequestContext(1_000)
			t.Cleanup(func() { model.ReleaseRequestContext(rc) })
			rc.ExecutedOutboundProtocol = protocol
			ExtractUsage(raw, rc)

			if rc.ProviderUsage == nil || !rc.ProviderUsage.IsCompleteAndValid() {
				t.Fatalf("provider snapshot=%+v, want complete", rc.ProviderUsage)
			}
			if rc.ProviderUsage.OutboundProtocol != bindingspec.OutboundOpenAI {
				t.Fatalf("evidence protocol=%q, want OpenAI wire profile", rc.ProviderUsage.OutboundProtocol)
			}
			if rc.ProviderUsage.Hash() != adapterResponse.Usage.ProviderUsage.Hash() {
				t.Fatalf("fast/adapter provider hashes differ: %q vs %q",
					rc.ProviderUsage.Hash(), adapterResponse.Usage.ProviderUsage.Hash())
			}
		})
	}
}

func TestExtractUsage_OpenAIExplicitAllZeroDoesNotFallBack(t *testing.T) {
	rc := model.NewRequestContext(1_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ExecutedOutboundProtocol = bindingspec.OutboundOpenAI
	rc.BodySize = 128

	ExtractUsage([]byte(`{
		"id":"chatcmpl-zero","choices":[],
		"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0,
			"prompt_tokens_details":{"cached_tokens":0}}
	}`), rc)

	if rc.ProviderUsage == nil || !rc.ProviderUsage.IsCompleteAndValid() || rc.TokenSource != "provider" {
		t.Fatalf("snapshot=%+v source=%q, want authoritative provider zero", rc.ProviderUsage, rc.TokenSource)
	}
	if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 {
		t.Fatalf("explicit zero was estimated: %d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

func sameOpenAIUsageDimensions(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
