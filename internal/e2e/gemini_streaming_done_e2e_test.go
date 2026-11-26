package e2e

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// TestE2E_Stream_GeminiUpstreamToOpenAI_EmitsDoneFrame guards against
// the regression where Gemini upstream → OpenAI client streams ended
// without a `data: [DONE]` terminator. Gemini signals end-of-stream by
// closing the HTTP body (no explicit terminator chunk), so the gateway
// must synthesise one for OpenAI/Anthropic clients that block waiting
// for [DONE]/message_stop.
//
// Before the fix: ParseEvent never set event.Done and sse_transport.go
// EOF path called only InjectFinalUsageIfNeeded — the formatter's
// `if event.Done { return [DONE] }` branch was unreachable.
//
// After the fix: sse_transport.go EOF also calls InjectFinalDoneIfNeeded,
// which writes a synthetic Done event through the formatter.
func TestE2E_Stream_GeminiUpstreamToOpenAI_EmitsDoneFrame(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		// Two content chunks then close — no done marker, mirroring
		// Gemini's real wire behaviour.
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello\"}]},\"index\":0}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\" world\"}]},\"finishReason\":\"STOP\",\"index\":0}],\"usageMetadata\":{\"promptTokenCount\":5,\"candidatesTokenCount\":3,\"totalTokenCount\":8}}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-2.0-flash",
		BaseURL:      up.URL,
		AuthType:     "x-goog-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"gpt-4o",
		"stream":true,
		"messages":[{"role":"user","content":"say hello"}]
	}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)

	if !strings.Contains(bodyText, `"content":"hello"`) {
		t.Errorf("expected first content chunk in stream, got: %q", bodyText)
	}
	if !strings.Contains(bodyText, `"content":" world"`) {
		t.Errorf("expected second content chunk in stream, got: %q", bodyText)
	}
	if !strings.Contains(bodyText, `data: [DONE]`) {
		t.Fatalf("REGRESSION: Gemini upstream → OpenAI client stream missing [DONE] terminator; clients would stall. Body:\n%s", bodyText)
	}
}

// TestE2E_Stream_GeminiUpstreamToAnthropicClient_EmitsMessageStop is the
// Anthropic-client counterpart of the above. Same regression vector:
// Gemini doesn't emit message_stop natively, so the gateway must
// synthesise it for Anthropic-format consumers.
func TestE2E_Stream_GeminiUpstreamToAnthropicClient_EmitsMessageStop(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hi\"}]},\"finishReason\":\"STOP\",\"index\":0}],\"usageMetadata\":{\"promptTokenCount\":2,\"candidatesTokenCount\":1,\"totalTokenCount\":3}}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-2.0-flash",
		BaseURL:      up.URL,
		AuthType:     "x-goog-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"claude-3-5-sonnet",
		"stream":true,
		"max_tokens":100,
		"messages":[{"role":"user","content":"say hi"}]
	}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/messages", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	if !strings.Contains(bodyText, "message_stop") {
		t.Fatalf("REGRESSION: Gemini upstream → Anthropic client stream missing message_stop; clients stall. Body:\n%s", bodyText)
	}
}
