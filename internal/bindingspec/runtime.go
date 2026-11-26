package bindingspec

import (
	"net/url"
	"sort"
)

// PathTemplate returns the protocol endpoint template for a resolved outbound
// protocol and request contract. Provider-specific roots stay in
// ProtocolBinding.PathPrefix; this table only describes the protocol path.
func PathTemplate(outboundProtocol, capability, requestContract string) (string, bool) {
	key := runtimeKey{outboundProtocol: outboundProtocol, capability: capability, contract: requestContract}
	tpl, ok := pathTemplates[key]
	return tpl, ok
}

// QueryTemplate returns the protocol endpoint query-string template for a
// resolved outbound protocol and request contract. Empty/absent means the
// endpoint has no required query string.
func QueryTemplate(outboundProtocol, capability, requestContract string) (string, bool) {
	key := runtimeKey{outboundProtocol: outboundProtocol, capability: capability, contract: requestContract}
	tpl, ok := queryTemplates[key]
	return tpl, ok
}

// OutboundSupportsCapability reports whether the outbound protocol can express
// the capability under ANY request contract. This is the capability-level
// ProtocolRegistry.supports check (design §7.2 / §15.4): used by the
// BindingResolver to reject a binding whose outbound protocol simply has no
// verb for the capability (e.g. count_tokens on glm), independent of contract.
// The exact contract-specific endpoint is resolved later via PathTemplate.
func OutboundSupportsCapability(outboundProtocol, capability string) bool {
	for k := range pathTemplates {
		if k.outboundProtocol == outboundProtocol && k.capability == capability {
			return true
		}
	}
	return false
}

// AdapterBundleKey returns the upstream adapter bundle that implements an
// outbound protocol. This replaces the legacy api_type -> providerprofile
// lookup on the request hot path.
func AdapterBundleKey(outboundProtocol string) (string, bool) {
	key, ok := adapterBundleKeys[outboundProtocol]
	return key, ok
}

// RuntimeEndpoint declares the endpoint path/query template for one
// outbound_protocol + capability + request_contract tuple.
type RuntimeEndpoint struct {
	OutboundProtocol string `json:"outbound_protocol"`
	Capability       string `json:"capability"`
	RequestContract  string `json:"request_contract"`
	PathTemplate     string `json:"path_template"`
	QueryTemplate    string `json:"query_template,omitempty"`
}

// RegisteredRuntimeEndpoints returns the canonical path/query endpoint matrix.
func RegisteredRuntimeEndpoints() []RuntimeEndpoint {
	out := make([]RuntimeEndpoint, 0, len(pathTemplates))
	for key, path := range pathTemplates {
		endpoint := RuntimeEndpoint{
			OutboundProtocol: key.outboundProtocol,
			Capability:       key.capability,
			RequestContract:  key.contract,
			PathTemplate:     path,
		}
		if query, ok := queryTemplates[key]; ok {
			endpoint.QueryTemplate = query
		}
		out = append(out, endpoint)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.OutboundProtocol != b.OutboundProtocol {
			return a.OutboundProtocol < b.OutboundProtocol
		}
		if a.Capability != b.Capability {
			return a.Capability < b.Capability
		}
		return a.RequestContract < b.RequestContract
	})
	return out
}

// ArkVideoTaskPath returns the upstream path suffix for polling/cancelling a
// single Ark video generation task.
func ArkVideoTaskPath(taskID string) string {
	return "/contents/generations/tasks/" + url.PathEscape(taskID)
}

type runtimeKey struct {
	outboundProtocol string
	capability       string
	contract         string
}

var pathTemplates = map[runtimeKey]string{
	{OutboundOpenAI, CapabilityChat, ContractChatCompletions}:                "/chat/completions",
	{OutboundOpenAI, CapabilityEmbeddings, ContractEmbeddings}:               "/embeddings",
	{OutboundOpenAI, CapabilityImageGeneration, ContractImageGenerations}:    "/images/generations",
	{OutboundArk, CapabilityVideoGeneration, ContractArkVideoTaskCreate}:     "/contents/generations/tasks",
	{OutboundOpenAI, CapabilityChat, ContractResponses}:                      "/chat/completions",
	{OutboundOpenAI, CapabilityChat, ContractAnthropicMessages}:              "/chat/completions",
	{OutboundOpenAIResponses, CapabilityChat, ContractResponses}:             "/responses",
	{OutboundAnthropic, CapabilityChat, ContractAnthropicMessages}:           "/messages",
	{OutboundAnthropic, CapabilityCountTokens, ContractAnthropicCountTokens}: "/messages/count_tokens",
	{OutboundGemini, CapabilityChat, ContractGeminiGenerate}:                 "/models/{upstream_model}:{action}",
	{OutboundGemini, CapabilityEmbeddings, ContractEmbeddings}:               "/models/{upstream_model}:embedContent",
	{OutboundGLM, CapabilityChat, ContractChatCompletions}:                   "/chat/completions",
	{OutboundGLM, CapabilityEmbeddings, ContractEmbeddings}:                  "/embeddings",
	{OutboundGLMCoding, CapabilityChat, ContractChatCompletions}:             "/chat/completions",
	{OutboundDoubaoArk, CapabilityChat, ContractChatCompletions}:             "/chat/completions",
	{OutboundDoubaoArk, CapabilityEmbeddings, ContractEmbeddings}:            "/embeddings",
	{OutboundAzureOpenAI, CapabilityChat, ContractChatCompletions}:           "/chat/completions",
	{OutboundAzureOpenAI, CapabilityEmbeddings, ContractEmbeddings}:          "/embeddings",
	{OutboundCohereV2, CapabilityRerank, ContractRerank}:                     "/rerank",
}

var queryTemplates = map[runtimeKey]string{
	{OutboundAzureOpenAI, CapabilityChat, ContractChatCompletions}:  "api-version={api_version}",
	{OutboundAzureOpenAI, CapabilityEmbeddings, ContractEmbeddings}: "api-version={api_version}",
}

var adapterBundleKeys = map[string]string{
	OutboundOpenAI:          "openai",
	OutboundOpenAIResponses: "openai_responses",
	OutboundAnthropic:       "anthropic",
	OutboundGemini:          "gemini",
	OutboundGLM:             "glm",
	OutboundGLMCoding:       "glm",
	OutboundDoubaoArk:       "doubao",
	OutboundAzureOpenAI:     "azure",
	OutboundCohereV2:        "cohere",
}
