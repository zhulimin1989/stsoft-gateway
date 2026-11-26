package upstream_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	gatewayresponse "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func TestStream_EOFWithoutDoneFinalizesResponsesToolLifecycle(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("response writer does not implement http.Flusher")
		}
		if _, err := fmt.Fprint(w, `data: {"id":"resp_eof","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_eof","type":"function","function":{"name":"lookup","arguments":"{\"q\""}}]}}]}`+"\n\n"); err != nil {
			t.Fatalf("write first tool chunk: %v", err)
		}
		flusher.Flush()
		if _, err := fmt.Fprint(w, `data: {"id":"resp_eof","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":":\"sf\"}"}}]}}]}`+"\n\n"); err != nil {
			t.Fatalf("write second tool chunk: %v", err)
		}
		flusher.Flush()
		// Close without data: [DONE]. The gateway must finalize the parser
		// session and still close the Responses tool lifecycle.
	}))
	defer up.Close()

	adapters := upstream.NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{
		StreamTimeoutMs:     30000,
		FirstTokenTimeoutMs: 5000,
	}, adapters)

	rec := httptest.NewRecorder()
	rc := model.NewRequestContext(30000)
	rc.Stream = true
	rc.InboundProtocol = "responses"
	rc.ResponseContract = model.ResponseContractResponses
	rc.ResponsesMode = model.ResponsesModeEmulated
	rc.UpstreamModel = "gpt-4o"
	rc.Std = &model.StandardRequest{
		Model:  "gpt-4o",
		Stream: true,
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`"call lookup"`),
		}},
	}
	writer := gatewayresponse.NewSSETransformWriter(rec, chat.NewOpenAI(), gatewayresponse.NewResponsesFormatter(), rc)
	plan := openAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", BaseURL: up.URL, UpstreamModel: "gpt-4o", APIKey: "test"})

	result := transport.Stream(context.Background(), plan, rc, writer)
	if !result.Success {
		t.Fatalf("expected lenient EOF success, got status=%d err=%v", result.StatusCode, result.Error)
	}
	body := rec.Body.String()
	wantOrder := []string{
		`"type":"response.output_item.added"`,
		`"type":"response.function_call_arguments.delta"`,
		`"type":"response.function_call_arguments.done"`,
		`"type":"response.output_item.done"`,
		`"type":"response.completed"`,
	}
	cursor := 0
	for _, want := range wantOrder {
		idx := strings.Index(body[cursor:], want)
		if idx < 0 {
			t.Fatalf("missing or out-of-order %q after cursor=%d; body:\n%s", want, cursor, body)
		}
		cursor += idx + len(want)
	}
	for _, want := range []string{
		`"call_id":"call_eof"`,
		`"name":"lookup"`,
		`"arguments":"{\"q\":\"sf\"}"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected finalized tool payload %q in body:\n%s", want, body)
		}
	}
	if rc.StreamEndReason != model.StreamEndTruncated {
		t.Fatalf("StreamEndReason=%q, want %q", rc.StreamEndReason, model.StreamEndTruncated)
	}
}

func openAIOutboundSpec(plan model.AttemptPlan) model.AttemptPlan {
	plan.OutboundSpec = &model.OutboundSpec{
		BindingName:      "openai-chat-test",
		OutboundProtocol: "openai",
		PathPrefix:       "/v1",
		Method:           http.MethodPost,
		PathTemplate:     "/chat/completions",
		AuthScheme:       "bearer",
		TranslatorKey:    "passthrough",
	}
	return plan
}
