package upstream

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

var (
	benchOpenAIEvent    = []byte("data: {\"id\":\"chatcmpl-bench\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hello world\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":8,\"total_tokens\":20}}\n\n")
	benchAnthropicEvent = []byte("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":18,\"cache_creation_input_tokens\":2,\"cache_read_input_tokens\":3}}\n\n")
	benchGeminiEvent    = []byte("data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hello world\"},{\"functionCall\":{\"name\":\"lookup\"}}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":6,\"totalTokenCount\":16}}\n\n")
)

func benchmarkSSEChunk(b *testing.B, event []byte, protocol string) {
	parser := selectStreamParser(protocol)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rc := &model.RequestContext{}
		payload, ok := extractSSEDataPayload(event)
		if !ok {
			b.Fatal("expected SSE payload")
		}
		_ = parser(payload, rc)
	}
}

func BenchmarkSSEChunk_OpenAI(b *testing.B) {
	benchmarkSSEChunk(b, benchOpenAIEvent, bindingspec.OutboundOpenAI)
}

func BenchmarkSSEChunk_Anthropic(b *testing.B) {
	benchmarkSSEChunk(b, benchAnthropicEvent, bindingspec.OutboundAnthropic)
}

func BenchmarkSSEChunk_Gemini(b *testing.B) {
	benchmarkSSEChunk(b, benchGeminiEvent, bindingspec.OutboundGemini)
}
