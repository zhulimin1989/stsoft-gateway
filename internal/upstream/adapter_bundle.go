package upstream

import "github.com/tokenplatform/gateway/internal/upstream/protocol"

// ProtocolAdapterBundle groups request/response adapters for one upstream
// adapter bundle key. In the common case the key matches the upstream
// protocol ("openai", "anthropic", "gemini", "glm"), while provider-specific
// bundles such as "azure" can override request construction without changing
// the semantic upstream protocol.
type ProtocolAdapterBundle struct {
	Request  RequestAdapter
	Response ResponseAdapter
	Rerank   protocol.RerankAdapter
}
