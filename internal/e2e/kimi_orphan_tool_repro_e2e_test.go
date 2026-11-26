package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestE2E_KimiAnthropicToolResultRejectedBeforeOpenAICompatibleUpstream(t *testing.T) {
	fixture, err := os.ReadFile("testdata/kimi_repro_orphan_tool.json")
	if err != nil {
		t.Fatalf("read repro fixture: %v", err)
	}

	var upstreamCalls atomic.Int32
	var capturedMu sync.Mutex
	var capturedBodies [][]byte
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		body, _ := io.ReadAll(r.Body)
		capturedMu.Lock()
		capturedBodies = append(capturedBodies, append([]byte(nil), body...))
		capturedMu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-kimi", "kimi-k2.6", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "should not be called"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newKimiOpenAICompatibleFixtureGateway(up.URL))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", bytes.NewReader(fixture))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	responseBody, _ := io.ReadAll(resp.Body)

	capturedMu.Lock()
	bodies := append([][]byte(nil), capturedBodies...)
	capturedMu.Unlock()
	for _, body := range bodies {
		assertNoOrphanToolMessages(t, body)
	}
	if calls := upstreamCalls.Load(); calls != 0 {
		t.Fatalf("Kimi orphan tool repro must be rejected before upstream, calls=%d body=%s", calls, bytes.Join(bodies, []byte("\n")))
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 invalid_request_error, got %d body=%s", resp.StatusCode, responseBody)
	}
	var payload struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Param   string `json:"param"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(responseBody, &payload); err != nil {
		t.Fatalf("decode error response: %v body=%s", err, responseBody)
	}
	if payload.Error.Type != "invalid_request_error" {
		t.Fatalf("error.type=%q, want invalid_request_error; body=%s", payload.Error.Type, responseBody)
	}
	if payload.Error.Code != "cross_protocol_content_not_allowed" {
		t.Fatalf("error.code=%q, want cross_protocol_content_not_allowed; body=%s", payload.Error.Code, responseBody)
	}
	if payload.Error.Param != "messages[0].content" {
		t.Fatalf("error.param=%q, want messages[0].content; body=%s", payload.Error.Param, responseBody)
	}
	if !strings.Contains(payload.Error.Message, "cross_protocol_content_not_allowed") {
		t.Fatalf("expected cross_protocol_content_not_allowed, got %q", payload.Error.Message)
	}
}

func TestE2E_KimiOpenAINativeContentPartsStillReachOpenAICompatibleUpstream(t *testing.T) {
	var upstreamCalls atomic.Int32
	var capturedMu sync.Mutex
	var capturedBody []byte
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		body, _ := io.ReadAll(r.Body)
		capturedMu.Lock()
		capturedBody = append(capturedBody[:0], body...)
		capturedMu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-kimi-native-parts", "kimi-k2.6", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 3, "completion_tokens": 1, "total_tokens": 4}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newKimiOpenAICompatibleFixtureGateway(up.URL))
	defer gateway.Close()

	requestBody := []byte(`{"model":"kimi-k2.6","messages":[{"role":"user","content":[{"type":"text","text":"describe this image"},{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}]}`)
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", bytes.NewReader(requestBody))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	responseBody, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for OpenAI-native content parts, got %d body=%s", resp.StatusCode, responseBody)
	}
	if calls := upstreamCalls.Load(); calls != 1 {
		t.Fatalf("expected one upstream call for OpenAI-native content parts, got %d", calls)
	}
	capturedMu.Lock()
	body := append([]byte(nil), capturedBody...)
	capturedMu.Unlock()
	assertNoOrphanToolMessages(t, body)
	if !bytes.Contains(body, []byte(`"type":"image_url"`)) {
		t.Fatalf("expected OpenAI image_url part to reach upstream, body=%s", body)
	}
	if bytes.Contains(body, []byte(`"type":"tool_result"`)) || bytes.Contains(body, []byte(`"role":"tool"`)) {
		t.Fatalf("OpenAI-native content path must not synthesize tool_result/role=tool, body=%s", body)
	}
}

func newKimiOpenAICompatibleFixtureGateway(upstreamURL string) http.Handler {
	return newOpenAICompatibleProviderGateway(
		"kimi-k2.6",
		model.ModelRoute{
			ProviderID:    "kimi",
			UpstreamName:  "kimi-k2.6",
			BaseURL:       upstreamURL,
			AuthType:      "bearer",
			Priority:      1,
			Capabilities:  []string{"chat", "tools", "vision"},
			ContextWindow: 128000,
			MaxOutput:     16000,
		},
		[]model.PoolKey{{ID: "k-kimi", ProviderID: "kimi", Plaintext: "kimi-secret", Status: "enabled", Priority: 1}},
	)
}

func assertNoOrphanToolMessages(t *testing.T, openaiBody []byte) {
	t.Helper()

	var payload struct {
		Messages []struct {
			Role       string `json:"role"`
			ToolCallID string `json:"tool_call_id"`
			ToolCalls  []struct {
				ID string `json:"id"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(openaiBody, &payload); err != nil {
		t.Fatalf("decode captured OpenAI-compatible body: %v body=%s", err, openaiBody)
	}

	pending := map[string]struct{}{}
	completed := map[string]struct{}{}
	for i, msg := range payload.Messages {
		switch msg.Role {
		case "assistant":
			if len(pending) > 0 {
				t.Fatalf("message[%d] assistant appeared before pending tool results were resolved: %v", i, pending)
			}
			for _, toolCall := range msg.ToolCalls {
				if toolCall.ID == "" {
					t.Fatalf("message[%d] assistant tool_call missing id", i)
				}
				if _, ok := pending[toolCall.ID]; ok {
					t.Fatalf("message[%d] duplicate assistant tool_call id %q", i, toolCall.ID)
				}
				pending[toolCall.ID] = struct{}{}
			}
		case "tool":
			if msg.ToolCallID == "" {
				t.Fatalf("message[%d] role=tool missing tool_call_id", i)
			}
			if _, ok := completed[msg.ToolCallID]; ok {
				t.Fatalf("message[%d] duplicate role=tool result for %q", i, msg.ToolCallID)
			}
			if _, ok := pending[msg.ToolCallID]; !ok {
				t.Fatalf("message[%d] orphan role=tool with unknown tool_call_id %q", i, msg.ToolCallID)
			}
			delete(pending, msg.ToolCallID)
			completed[msg.ToolCallID] = struct{}{}
		default:
			if len(pending) > 0 {
				t.Fatalf("message[%d] role=%q appeared before pending tool results were resolved: %v", i, msg.Role, pending)
			}
		}
	}
	if len(pending) > 0 {
		t.Fatalf("captured body ended with pending tool results unresolved: %v", pending)
	}
}
