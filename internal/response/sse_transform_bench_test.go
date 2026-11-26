package response

import (
	"net/http"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

type benchResponseWriter struct {
	header http.Header
	bytes  int
	status int
}

func newBenchResponseWriter() *benchResponseWriter {
	return &benchResponseWriter{header: make(http.Header)}
}

func (w *benchResponseWriter) Header() http.Header {
	return w.header
}

func (w *benchResponseWriter) WriteHeader(statusCode int) {
	w.status = statusCode
}

func (w *benchResponseWriter) Write(p []byte) (int, error) {
	w.bytes += len(p)
	return len(p), nil
}

func (w *benchResponseWriter) Flush() {}

func benchmarkSSETransformWrite(b *testing.B, parser SSEEventParser, formatter ResponseFormatter, chunk []byte) {
	rc := &model.RequestContext{
		UpstreamModel: "gpt-4o",
		InputTokens:   12,
		OutputTokens:  8,
		TotalTokens:   20,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		writer := newBenchResponseWriter()
		tw := NewSSETransformWriter(writer, parser, formatter, rc)
		if _, err := tw.Write(chunk); err != nil {
			b.Fatalf("write failed: %v", err)
		}
	}
}

func BenchmarkSSETransformWriter_OpenAIToOpenAI(b *testing.B) {
	chunk := []byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hello\"}}]}\n\n")
	benchmarkSSETransformWrite(b, &namedFailingSSEParser{name: "openai_chat"}, NewOpenAIFormatter(), chunk)
}

func BenchmarkSSETransformWriter_OpenAIToAnthropic_Text(b *testing.B) {
	chunk := []byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}]}\n\n")
	benchmarkSSETransformWrite(b, &namedFailingSSEParser{name: "openai_chat"}, NewAnthropicFormatter(), chunk)
}

func BenchmarkSSETransformWriter_OpenAIToAnthropic_ToolCall(b *testing.B) {
	chunk := []byte("data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{\\\"q\\\":\\\"weather\\\"}\"}}]}}]}\n\n")
	benchmarkSSETransformWrite(b, &namedFailingSSEParser{name: "openai_chat"}, NewAnthropicFormatter(), chunk)
}
