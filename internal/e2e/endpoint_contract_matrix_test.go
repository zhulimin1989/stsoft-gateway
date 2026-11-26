package e2e

import (
	"fmt"
	"sort"
	"strings"
	"testing"
)

type endpointContract string

const (
	contractPath     endpointContract = "path"
	contractHeader   endpointContract = "header"
	contractRequest  endpointContract = "request_body"
	contractResponse endpointContract = "response_body"
	contractStream   endpointContract = "streaming_event"
)

type endpointContractEntry struct {
	Endpoint string
	Contract endpointContract
	Status   string
	Evidence []string
}

var endpointContractStatuses = map[string]bool{
	"exact":            true,
	"adapted":          true,
	"unsupported":      true,
	"capability-bound": true,
	"n/a":              true,
}

// endpointContractCoverage is the executable counterpart to
// docs/protocol-mirror/2026-05-20-endpoint-contract-checklist.md.
// It answers: for each public endpoint and each contract axis we care about,
// which E2E test(s) prove the behaviour today?
var endpointContractCoverage = []endpointContractEntry{
	{"/v1/chat/completions", contractPath, "exact", []string{"TestE2E_OpenAIInboundToOpenAICompat"}},
	{"/v1/chat/completions", contractHeader, "exact", []string{"TestE2E_OpenAIInboundToOpenAICompat"}},
	{"/v1/chat/completions", contractRequest, "exact", []string{"TestE2E_OpenAIInboundWithTools", "TestE2E_OpenAIInbound_MaxTokensRewritten"}},
	{"/v1/chat/completions", contractResponse, "exact", []string{"TestE2E_OpenAIInboundToOpenAICompat"}},
	{"/v1/chat/completions", contractStream, "exact", []string{"TestE2E_Stream_OpenAI"}},

	{"/v1/responses", contractPath, "adapted", []string{"TestE2E_ResponsesInboundToOpenAIUpstream", "TestE2E_ResponsesInboundToAnthropicUpstream", "TestE2E_ResponsesInboundToGeminiUpstream"}},
	{"/v1/responses", contractHeader, "adapted", []string{"TestE2E_ResponsesInboundToGeminiUpstream"}},
	{"/v1/responses", contractRequest, "adapted", []string{"TestE2E_ResponsesInboundToOpenAIUpstream", "TestE2E_ResponsesInboundToAnthropicUpstream", "TestE2E_ResponsesInboundToGeminiUpstream"}},
	{"/v1/responses", contractResponse, "adapted", []string{"TestE2E_ResponsesInboundToOpenAIUpstream", "TestE2E_ResponsesInboundToAnthropicUpstream", "TestE2E_ResponsesInboundToGeminiUpstream"}},
	{"/v1/responses", contractStream, "adapted", []string{"TestE2E_ResponsesStream_OpenAIUpstream", "TestE2E_ResponsesStream_AnthropicUpstream", "TestE2E_ResponsesStream_GeminiUpstream"}},

	{"/v1/messages", contractPath, "exact", []string{"TestE2E_AnthropicInboundToAnthropic"}},
	{"/v1/messages", contractHeader, "exact", []string{"TestE2E_AnthropicInboundToAnthropic"}},
	{"/v1/messages", contractRequest, "exact", []string{"TestE2E_AnthropicInboundToolUse", "TestE2E_AnthropicInboundJSONMode"}},
	{"/v1/messages", contractResponse, "exact", []string{"TestE2E_AnthropicInboundToAnthropic", "TestE2E_AnthropicInboundToolUse"}},
	{"/v1/messages", contractStream, "exact", []string{"TestE2E_AnthropicInboundStreaming", "TestE2E_AnthropicInboundStreamingTools"}},

	{"/v1/messages/count_tokens", contractPath, "exact", []string{"TestE2E_AnthropicCountTokens_Passthrough"}},
	{"/v1/messages/count_tokens", contractHeader, "exact", []string{"TestE2E_AnthropicCountTokens_Passthrough"}},
	{"/v1/messages/count_tokens", contractRequest, "exact", []string{"TestE2E_AnthropicCountTokens_Passthrough"}},
	{"/v1/messages/count_tokens", contractResponse, "exact", []string{"TestE2E_AnthropicCountTokens_Passthrough"}},
	{"/v1/messages/count_tokens", contractStream, "n/a", nil},

	{"/v1beta/models/*:generateContent", contractPath, "exact", []string{"TestE2E_GeminiInboundToGemini"}},
	{"/v1beta/models/*:generateContent", contractHeader, "exact", []string{"TestE2E_GeminiInboundToGemini"}},
	{"/v1beta/models/*:generateContent", contractRequest, "exact", []string{"TestE2E_GeminiInboundJSONMode", "TestE2E_GeminiInboundVision"}},
	{"/v1beta/models/*:generateContent", contractResponse, "exact", []string{"TestE2E_GeminiInboundToGemini", "TestE2E_GeminiInboundFunctionCall"}},
	{"/v1beta/models/*:generateContent", contractStream, "n/a", nil},

	{"/v1beta/models/*:streamGenerateContent", contractPath, "exact", []string{"TestE2E_GeminiInboundStreaming"}},
	{"/v1beta/models/*:streamGenerateContent", contractHeader, "exact", []string{"TestE2E_GeminiInboundStreaming"}},
	{"/v1beta/models/*:streamGenerateContent", contractRequest, "exact", []string{"TestE2E_GeminiInboundStreamingTools"}},
	{"/v1beta/models/*:streamGenerateContent", contractResponse, "n/a", nil},
	{"/v1beta/models/*:streamGenerateContent", contractStream, "exact", []string{"TestE2E_GeminiInboundStreaming", "TestE2E_GeminiInboundStreamingTools"}},

	{"/v1/embeddings", contractPath, "exact", []string{"TestE2E_Embeddings_OpenAICompat"}},
	{"/v1/embeddings", contractHeader, "exact", []string{"TestE2E_Embeddings_OpenAICompat"}},
	{"/v1/embeddings", contractRequest, "exact", []string{"TestE2E_Embeddings_OpenAICompat"}},
	{"/v1/embeddings", contractResponse, "exact", []string{"TestE2E_Embeddings_OpenAICompat"}},
	{"/v1/embeddings", contractStream, "n/a", nil},

	{"/v1/rerank", contractPath, "exact", []string{"TestE2E_Rerank_CohereV2"}},
	{"/v1/rerank", contractHeader, "exact", []string{"TestE2E_Rerank_CohereV2"}},
	{"/v1/rerank", contractRequest, "exact", []string{"TestE2E_Rerank_CohereV2"}},
	{"/v1/rerank", contractResponse, "exact", []string{"TestE2E_Rerank_CohereV2"}},
	{"/v1/rerank", contractStream, "n/a", nil},

	{"/api/paas/v4/chat/completions", contractPath, "exact", []string{"TestE2E_ZhipuInboundEndpointAcceptsGLMSDKRequests"}},
	{"/api/paas/v4/chat/completions", contractHeader, "exact", []string{"TestE2E_OpenAIInboundToZhipuUpstream"}},
	{"/api/paas/v4/chat/completions", contractRequest, "exact", []string{"TestE2E_ZhipuNativeJSONMode", "TestE2E_ZhipuNativeVision"}},
	{"/api/paas/v4/chat/completions", contractResponse, "exact", []string{"TestE2E_ZhipuInboundEndpointAcceptsGLMSDKRequests"}},
	{"/api/paas/v4/chat/completions", contractStream, "exact", []string{"TestE2E_ZhipuNativeStream", "TestE2E_ZhipuNativeStreamingTools"}},

	{"/api/coding/paas/v4/chat/completions", contractPath, "exact", []string{"TestE2E_MultiBinding_CodingInbound_ResolvesToGLMCoding"}},
	{"/api/coding/paas/v4/chat/completions", contractHeader, "exact", []string{"TestE2E_MultiBinding_CodingInbound_ResolvesToGLMCoding"}},
	{"/api/coding/paas/v4/chat/completions", contractRequest, "exact", []string{"TestE2E_MultiBinding_CodingInbound_ResolvesToGLMCoding"}},
	{"/api/coding/paas/v4/chat/completions", contractResponse, "exact", []string{"TestE2E_MultiBinding_CodingInbound_ResolvesToGLMCoding"}},
	{"/api/coding/paas/v4/chat/completions", contractStream, "capability-bound", []string{"TestE2E_MultiBinding_CodingInbound_ResolvesToGLMCoding"}},

	{"/api/paas/v4/embeddings", contractPath, "exact", []string{"TestE2E_ZhipuEmbeddingsEndpoint"}},
	{"/api/paas/v4/embeddings", contractHeader, "exact", []string{"TestE2E_ZhipuEmbeddingsEndpoint"}},
	{"/api/paas/v4/embeddings", contractRequest, "exact", []string{"TestE2E_ZhipuEmbeddingsEndpoint"}},
	{"/api/paas/v4/embeddings", contractResponse, "exact", []string{"TestE2E_ZhipuEmbeddingsEndpoint"}},
	{"/api/paas/v4/embeddings", contractStream, "n/a", nil},

	{"/v1/models", contractPath, "exact", []string{"TestE2E_Models_NoAuthReturnsAll", "TestE2E_Models_InvalidKeyReturns401"}},
	{"/v1/models", contractHeader, "capability-bound", []string{"TestE2E_Models_InvalidKeyReturns401"}},
	{"/v1/models", contractRequest, "n/a", nil},
	{"/v1/models", contractResponse, "exact", []string{"TestE2E_Models_ProviderMetadataPresent", "TestE2E_Models_FilteredByKey"}},
	{"/v1/models", contractStream, "n/a", nil},

	{"/live", contractPath, "exact", []string{"TestE2E_LiveProbe_Contract"}},
	{"/live", contractHeader, "exact", []string{"TestE2E_LiveProbe_Contract"}},
	{"/live", contractRequest, "n/a", nil},
	{"/live", contractResponse, "exact", []string{"TestE2E_LiveProbe_Contract"}},
	{"/live", contractStream, "n/a", nil},

	{"/ready", contractPath, "exact", []string{"TestE2E_ReadyProbe_Contract"}},
	{"/ready", contractHeader, "exact", []string{"TestE2E_ReadyProbe_Contract"}},
	{"/ready", contractRequest, "n/a", nil},
	{"/ready", contractResponse, "exact", []string{"TestE2E_ReadyProbe_Contract"}},
	{"/ready", contractStream, "n/a", nil},

	{"/health", contractPath, "exact", []string{"TestE2E_HealthProbe_Contract"}},
	{"/health", contractHeader, "exact", []string{"TestE2E_HealthProbe_Contract"}},
	{"/health", contractRequest, "n/a", nil},
	{"/health", contractResponse, "exact", []string{"TestE2E_HealthProbe_Contract"}},
	{"/health", contractStream, "n/a", nil},
}

func TestE2E_EndpointContractMatrix_StatusesValid(t *testing.T) {
	for _, entry := range endpointContractCoverage {
		if !endpointContractStatuses[entry.Status] {
			t.Fatalf("endpoint=%s contract=%s has invalid status %q", entry.Endpoint, entry.Contract, entry.Status)
		}
	}
}

func TestE2E_EndpointContractMatrix_NoDuplicateCells(t *testing.T) {
	seen := make(map[string]struct{}, len(endpointContractCoverage))
	for _, entry := range endpointContractCoverage {
		key := fmt.Sprintf("%s|%s", entry.Endpoint, entry.Contract)
		if _, ok := seen[key]; ok {
			t.Fatalf("duplicate endpoint contract cell %s", key)
		}
		seen[key] = struct{}{}
	}
}

func TestE2E_EndpointContractMatrix_EvidencePresentWhenApplicable(t *testing.T) {
	for _, entry := range endpointContractCoverage {
		if entry.Status == "n/a" {
			continue
		}
		if len(entry.Evidence) == 0 {
			t.Fatalf("endpoint=%s contract=%s status=%s must cite at least one evidence test",
				entry.Endpoint, entry.Contract, entry.Status)
		}
	}
}

func TestE2E_EndpointContractMatrix_EvidenceTestsResolveToRealFunctions(t *testing.T) {
	defined, err := collectTestFunctionNames(".")
	if err != nil {
		t.Fatalf("scan package test files: %v", err)
	}

	var missing []string
	for _, entry := range endpointContractCoverage {
		for _, name := range entry.Evidence {
			if _, ok := defined[name]; !ok {
				missing = append(missing, fmt.Sprintf("%s %s -> %s", entry.Endpoint, entry.Contract, name))
			}
		}
	}

	if len(missing) > 0 {
		sort.Strings(missing)
		t.Fatalf("endpoint contract matrix cites phantom test names:\n%s", strings.Join(missing, "\n"))
	}
}
