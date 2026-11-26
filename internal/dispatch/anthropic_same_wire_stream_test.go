package dispatch

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/upstream"
)

const anthropicNativeTextStream = `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"glm-4.7","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}

event: ping
data: {"type":"ping"}

event: content_block_start
data: {"index":0,"type":"content_block_start","content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"index":0,"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}

event: content_block_stop
data: {"index":0,"type":"content_block_stop"}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}

event: message_stop
data: {"type":"message_stop"}

`

func TestExecutor_WrapStreamWriter_AnthropicSameWireNativeSSEBytePassthrough(t *testing.T) {
	exec := NewExecutor(
		providerctl.NewGateChain(),
		nil,
		upstream.NewDefaultAdapterRegistry(nil),
		respkg.NewDefaultFormatterRegistry(),
		nil,
		nil,
	)
	rec := httptest.NewRecorder()
	rc := model.NewRequestContext(5000)
	rc.InboundProtocol = bindingspec.InboundAnthropic
	rc.ResponseContract = model.ResponseContractAnthropic
	rc.ProviderID = "glm-anthropic"
	rc.Hints.Model = "glm-4.7"
	plan := model.AttemptPlan{
		ProviderID:    "glm-anthropic",
		LogicalModel:  "glm-4.7",
		UpstreamModel: "glm-4.7",
		OutboundSpec: &model.OutboundSpec{
			OutboundProtocol: bindingspec.OutboundAnthropic,
			TranslatorKey:    bindingspec.TranslatorPassthrough,
		},
		ProtocolStrategyTrace: model.ProtocolStrategyTrace{
			EffectiveProtocolStrategy: "passthrough_only",
			ReasonCode:                model.ProtocolStrategyReasonNativePassthrough,
		},
	}

	writer := exec.wrapStreamWriter(rec, rc, plan, rc.ResponseContract, configsync.AnonymizedDisclosure)
	writeSSEFrames(t, writer, anthropicNativeTextStream)

	body := rec.Body.Bytes()
	if err := respkg.CheckAnthropicSSEWire(body); err != nil {
		t.Fatalf("same-wire anthropic stream must remain a single valid lifecycle: %v\nbody:\n%s", err, body)
	}
	assertEventCount(t, body, "message_start", 1)
	assertEventCount(t, body, "content_block_start", 1)
	assertEventCount(t, body, "message_stop", 1)
}

func writeSSEFrames(t *testing.T, writer interface{ Write([]byte) (int, error) }, stream string) {
	t.Helper()
	for _, frame := range strings.SplitAfter(stream, "\n\n") {
		if strings.TrimSpace(frame) == "" {
			continue
		}
		if _, err := writer.Write([]byte(frame)); err != nil {
			t.Fatalf("write SSE frame: %v", err)
		}
	}
}

func assertEventCount(t *testing.T, body []byte, event string, want int) {
	t.Helper()
	got := strings.Count(string(body), "event: "+event+"\n")
	if got != want {
		t.Fatalf("event %s count = %d, want %d\nbody:\n%s", event, got, want, body)
	}
}
