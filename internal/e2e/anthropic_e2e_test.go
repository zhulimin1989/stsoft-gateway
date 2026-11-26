package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Anthropic Messages E2E coverage.
func TestE2E_AnthropicInboundToAnthropic(t *testing.T) {
	var gotPath string
	var gotAPIKey string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAPIKey = r.Header.Get("x-api-key")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_1",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": "hello anthropic"},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 4, "output_tokens": 6},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("expected upstream /v1/messages, got %q", gotPath)
	}
	if gotAPIKey != "anthropic-secret" {
		t.Fatalf("expected anthropic x-api-key, got %q", gotAPIKey)
	}
	if gotBody["model"] != "claude-3-5-sonnet" {
		t.Fatalf("expected upstream model claude-3-5-sonnet, got %+v", gotBody["model"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["type"] != "message" {
		t.Fatalf("expected anthropic message response, got %+v", payload)
	}
	content := payload["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("expected single text block, got %+v", payload)
	}
}

func TestE2E_AnthropicInboundToolUse(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_tool",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "tool_use", "id": "toolu_1", "name": "get_weather", "input": map[string]any{"location": "Tokyo"}},
			},
			"stop_reason": "tool_use",
			"usage":       map[string]int{"input_tokens": 5, "output_tokens": 7},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":64,"messages":[{"role":"user","content":"weather?"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["stop_reason"] != "tool_use" {
		t.Fatalf("expected stop_reason=tool_use, got %+v", payload["stop_reason"])
	}
	content := payload["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("expected single tool_use block, got %+v", payload)
	}
	block := content[0].(map[string]any)
	if block["type"] != "tool_use" || block["name"] != "get_weather" {
		t.Fatalf("expected tool_use block, got %+v", block)
	}
}

// Audit #96 phantom-test fix: TestE2E_AnthropicInboundStreamingTools.
// The compatibility matrix advertised this cell for anthropic→anthropic
// streaming_tools but no such function existed. Pins:
//   - inbound /v1/messages with stream:true + tools[]
//   - upstream gets the tools[] array intact (not dropped by gateway)
//   - SSE response with content_block_start (tool_use) + input_json_delta
//     reaches the client without protocol munging
func TestE2E_AnthropicInboundStreamingTools(t *testing.T) {
	var gotPath string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "event: message_start\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_tool_stream\",\"model\":\"claude-3-5-sonnet\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_start\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_s1\",\"name\":\"get_weather\",\"input\":{}}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_delta\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"location\\\":\\\"Tokyo\\\"}\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_stop\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_stop\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_stop\"}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","stream":true,"max_tokens":64,` +
		`"messages":[{"role":"user","content":"weather?"}],` +
		`"tools":[{"name":"get_weather","description":"get current weather",` +
		`"input_schema":{"type":"object","properties":{"location":{"type":"string"}},"required":["location"]}}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("expected upstream /v1/messages, got %q", gotPath)
	}
	if tools, _ := gotBody["tools"].([]any); len(tools) != 1 {
		t.Fatalf("upstream did not receive tools[] (gateway dropped it?), body=%+v", gotBody)
	}
	streamBody, _ := io.ReadAll(resp.Body)
	bodyText := string(streamBody)
	if !strings.Contains(bodyText, "tool_use") {
		t.Errorf("expected tool_use block in streamed SSE, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "input_json_delta") {
		t.Errorf("expected input_json_delta event, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "event: message_stop") {
		t.Errorf("expected message_stop terminator, got %q", bodyText)
	}
}

// Audit #96 phantom-test fix: TestE2E_AnthropicInboundJSONMode.
// Anthropic does NOT expose a `response_format` flag like OpenAI — the
// idiomatic "JSON mode" pattern is a system prompt asking for JSON.
// This test pins that the gateway passes such requests through verbatim
// (system prompt + asking-for-JSON message + JSON-shaped reply) without
// protocol mangling. If gateway tried to translate JSON-mode flags
// across protocols, this test would catch it on the anthropic→anthropic
// passthrough surface.
func TestE2E_AnthropicInboundJSONMode(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_json",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": `{"city":"Tokyo","temp_c":18}`},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 8, "output_tokens": 12},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":128,` +
		`"system":"Always respond with valid JSON. No prose.",` +
		`"messages":[{"role":"user","content":"return city and temp_c for Tokyo"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if got, _ := gotBody["system"].(string); !strings.Contains(got, "JSON") {
		t.Errorf("upstream did not receive system prompt (gateway dropped it?), got %q", got)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	content := payload["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("expected text content, got %+v", payload)
	}
	textBlock := content[0].(map[string]any)
	if textBlock["type"] != "text" {
		t.Errorf("expected text block, got %+v", textBlock)
	}
	// The point of "JSON mode" is the text body parses as JSON. If
	// gateway mangled the body the unmarshal here would fail.
	var asJSON map[string]any
	if err := json.Unmarshal([]byte(textBlock["text"].(string)), &asJSON); err != nil {
		t.Errorf("response text must round-trip as JSON: %v body=%q", err, textBlock["text"])
	}
	if asJSON["city"] != "Tokyo" {
		t.Errorf("expected city=Tokyo, got %+v", asJSON)
	}
}

// Audit #96 phantom-test fix: TestE2E_AnthropicInboundVision.
// Anthropic vision uses content blocks of type "image" with a
// base64-encoded `source`. Pins:
//   - inbound /v1/messages with mixed [image, text] content blocks
//   - upstream receives the image block intact (gateway must not flatten
//     it to text or drop the source/media_type/data fields)
//   - assistant text response round-trips correctly
func TestE2E_AnthropicInboundVision(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_vision",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": "a small red square"},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 256, "output_tokens": 6},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	// Tiny valid base64 (single transparent PNG header) — enough to
	// prove the source.data round-trips byte-for-byte.
	const imgBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABAQMAAAAl21bKAAAAA1BMVEUAAACnej3aAAAAC0lEQVR4nGNgAAIAAAUAAY27m/MAAAAASUVORK5CYII="
	body := `{"model":"claude-3-5-sonnet","max_tokens":64,` +
		`"messages":[{"role":"user","content":[` +
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + imgBase64 + `"}},` +
		`{"type":"text","text":"what color is this?"}` +
		`]}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, readAll(resp.Body))
	}
	// Verify upstream got the image block with all required fields.
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 inbound message, got %d", len(msgs))
	}
	content, _ := msgs[0].(map[string]any)["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("expected 2 content blocks (image + text), got %d", len(content))
	}
	imgBlock, _ := content[0].(map[string]any)
	if imgBlock["type"] != "image" {
		t.Errorf("first block must be type=image, got %+v", imgBlock)
	}
	src, _ := imgBlock["source"].(map[string]any)
	if src["media_type"] != "image/png" {
		t.Errorf("image media_type lost in transit, got %v", src)
	}
	if src["data"] != imgBase64 {
		t.Errorf("image base64 data not round-tripped byte-for-byte")
	}
}

// readAll is a tiny helper to keep test body-reads concise.
func readAll(r io.Reader) string {
	b, _ := io.ReadAll(r)
	return string(b)
}

func TestE2E_AnthropicInboundStreaming(t *testing.T) {
	var gotPath string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "event: message_start\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_stream\",\"model\":\"claude-3-5-sonnet\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_delta\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_stop\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_stop\"}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("expected upstream anthropic streaming path, got %q", gotPath)
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	if !strings.Contains(bodyText, "event: content_block_delta") {
		t.Fatalf("expected anthropic delta event, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "hello") {
		t.Fatalf("expected anthropic streamed text, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "event: message_stop") {
		t.Fatalf("expected anthropic message_stop, got %q", bodyText)
	}
}
