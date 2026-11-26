package ingress

import (
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// TestDecoderRegistry_CapabilityContract_ValidAndExpected locks every default
// decoder's Capability()/RequestContract() to a known value AND asserts those
// values are registered bindingspec enums (PR3.2). The per-pattern want map
// also guards registry membership: a new decoder added without updating this
// test fails on the "unexpected pattern" branch.
func TestDecoderRegistry_CapabilityContract_ValidAndExpected(t *testing.T) {
	want := map[string]struct{ cap, contract string }{
		"POST /v1/chat/completions":                 {bindingspec.CapabilityChat, bindingspec.ContractChatCompletions},
		"POST /v1/responses":                        {bindingspec.CapabilityChat, bindingspec.ContractResponses},
		"POST /v1/messages":                         {bindingspec.CapabilityChat, bindingspec.ContractAnthropicMessages},
		"POST /v1beta/models/":                      {bindingspec.CapabilityChat, bindingspec.ContractGeminiGenerate},
		"POST /v1/embeddings":                       {bindingspec.CapabilityEmbeddings, bindingspec.ContractEmbeddings},
		"POST /v1/messages/count_tokens":            {bindingspec.CapabilityCountTokens, bindingspec.ContractAnthropicCountTokens},
		"POST /v1/rerank":                           {bindingspec.CapabilityRerank, bindingspec.ContractRerank},
		"POST /v1/images/generations":               {bindingspec.CapabilityImageGeneration, bindingspec.ContractImageGenerations},
		"POST /api/v3/contents/generations/tasks":   {bindingspec.CapabilityVideoGeneration, bindingspec.ContractArkVideoTaskCreate},
		"POST /api/paas/v4/chat/completions":        {bindingspec.CapabilityChat, bindingspec.ContractChatCompletions},
		"POST /api/coding/paas/v4/chat/completions": {bindingspec.CapabilityChat, bindingspec.ContractChatCompletions},
		"POST /api/paas/v4/embeddings":              {bindingspec.CapabilityEmbeddings, bindingspec.ContractEmbeddings},
	}

	r := DefaultDecoderRegistry()
	seen := 0
	r.Each(func(d InboundDecoder) {
		// Always-valid: declared values must be registered enums.
		if !bindingspec.IsCapability(d.Capability()) {
			t.Errorf("%s: Capability()=%q not a registered bindingspec capability", d.Pattern(), d.Capability())
		}
		if !bindingspec.IsRequestContract(d.RequestContract()) {
			t.Errorf("%s: RequestContract()=%q not a registered bindingspec contract", d.Pattern(), d.RequestContract())
		}
		// Expected per-decoder values.
		w, ok := want[d.Pattern()]
		if !ok {
			t.Errorf("unexpected decoder pattern %q — add it to the want map with its capability/contract", d.Pattern())
			return
		}
		seen++
		if d.Capability() != w.cap {
			t.Errorf("%s: Capability()=%q want %q", d.Pattern(), d.Capability(), w.cap)
		}
		if d.RequestContract() != w.contract {
			t.Errorf("%s: RequestContract()=%q want %q", d.Pattern(), d.RequestContract(), w.contract)
		}
	})
	if seen != len(want) {
		t.Errorf("registry exercised %d decoders, want map has %d entries", seen, len(want))
	}
}

func TestStampDecoderMetadata_RebuildsRequestRequirementWithStaticFacts(t *testing.T) {
	rc := &model.RequestContext{
		Std: &model.StandardRequest{
			Stream:     true,
			ToolChoice: json.RawMessage(`"auto"`),
			Tools: []model.StandardTool{{
				Type:     "function",
				Function: model.ToolFunction{Name: "lookup"},
			}},
		},
	}
	populateStdContext(rc)
	if rc.RequestRequirement.Task != "" || rc.RequestRequirement.RequestContract != "" {
		t.Fatalf("pre-stamp requirement unexpectedly had static facts: %+v", rc.RequestRequirement)
	}

	stampDecoderMetadata(rc, chatCompletionDecoder{})

	req := rc.RequestRequirement
	if req.Task != bindingspec.CapabilityChat {
		t.Fatalf("request requirement task = %q, want %q", req.Task, bindingspec.CapabilityChat)
	}
	if req.RequestContract != bindingspec.ContractChatCompletions {
		t.Fatalf("request requirement contract = %q, want %q", req.RequestContract, bindingspec.ContractChatCompletions)
	}
	if !contains(req.RequiredParams, model.RequestParamTools) || !contains(req.RequiredParams, model.RequestParamToolChoice) {
		t.Fatalf("request requirement lost tool params: %+v", req)
	}
	if req.FeatureConstraints[model.RequestFeatureStreamingTools] != "required" {
		t.Fatalf("streaming tools constraint = %q, want required", req.FeatureConstraints[model.RequestFeatureStreamingTools])
	}
}

func contains(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
