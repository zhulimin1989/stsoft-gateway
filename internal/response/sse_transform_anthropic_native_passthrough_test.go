package response

import (
	"bytes"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func TestSSETransformWriter_AnthropicFormatter_NativeAnthropicEventBytePassthrough(t *testing.T) {
	input := []byte("event: message_start\n" +
		"data: {\"type\":\"message_start\",\"usage\":{\"input_tokens\":0,\"output_tokens\":0,\"cache_creation_input_tokens\":0,\"cache_read_input_tokens\":0},\"vendor_marker\":\"keep\"}\n\n")
	rec := httptest.NewRecorder()
	writer := NewSSETransformWriter(rec, chat.NewAnthropic(), NewAnthropicFormatter(), nil)

	if _, err := writer.Write(input); err != nil {
		t.Fatalf("write native anthropic event: %v", err)
	}
	if got := rec.Body.Bytes(); !bytes.Equal(got, input) {
		t.Fatalf("native anthropic event must byte-pass through\n got:\n%s\nwant:\n%s", got, input)
	}
}
