package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestE2E_SameWireCapabilityAdmission_DefaultPassesThroughHighRiskFieldsRaw(t *testing.T) {
	var gotBody []byte
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotBody, err = io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read upstream body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-same-wire", "kimi-k2", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAICompatibleProviderGateway(
		"kimi-k2",
		model.ModelRoute{
			ProviderID:   "kimi",
			UpstreamName: "kimi-k2",
			BaseURL:      up.URL,
			AuthType:     "bearer",
			Priority:     1,
			Capabilities: []string{"chat"},
		},
		[]model.PoolKey{{ID: "k-kimi", ProviderID: "kimi", Plaintext: "kimi-secret", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	body := []byte(`{"model":"kimi-k2","messages":[{"role":"user","content":[{"type":"text","text":"describe this"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}],"tool_choice":"auto","response_format":{"type":"json_schema","json_schema":{"name":"answer","schema":{"type":"object","properties":{"ok":{"type":"boolean"}}}}},"reasoning_effort":"high","parallel_tool_calls":true}`)
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, b)
	}
	if !bytes.Equal(gotBody, body) {
		t.Fatalf("same-wire upstream body mismatch\n got: %s\nwant: %s", gotBody, body)
	}
}

func TestE2E_SameWireCapabilityAdmission_UpstreamRejectTaggedUpstream(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"error":{"message":"provider says tools unsupported secret-provider-id","type":"invalid_request_error","code":"unsupported_tools"}}`)
	}))
	defer up.Close()

	events := &protocolErrorE2EEventCapture{}
	gateway := newIPv4TestServer(t, newOpenAICompatibleProviderGatewayWithEmitter(
		"kimi-k2",
		model.ModelRoute{
			ProviderID:   "kimi",
			UpstreamName: "kimi-k2",
			BaseURL:      up.URL,
			AuthType:     "bearer",
			Priority:     1,
			Capabilities: []string{"chat"},
		},
		[]model.PoolKey{{ID: "k-kimi", ProviderID: "kimi", Plaintext: "kimi-secret", Status: "enabled", Priority: 1}},
		events,
	))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"kimi-k2","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f"}}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected upstream 422 to pass through, got %d body=%s", resp.StatusCode, body)
	}
	if bytes.Contains(body, []byte("secret-provider-id")) {
		t.Fatalf("client error body must be sanitized, got %s", body)
	}
	if len(events.requests) != 1 {
		t.Fatalf("expected exactly 1 RequestEvent, got %d", len(events.requests))
	}
	re := events.requests[0]
	if re.Error == nil {
		t.Fatalf("RequestEvent.Error must be populated: %+v", re)
	}
	if re.Error.ErrorSource != "upstream" {
		t.Fatalf("error_source=%q, want upstream; error=%+v", re.Error.ErrorSource, re.Error)
	}
	if re.Error.UpstreamStatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("upstream_status_code=%d, want 422", re.Error.UpstreamStatusCode)
	}
}
