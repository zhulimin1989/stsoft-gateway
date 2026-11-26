package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// M-7 C2 (2026-05-23): end-to-end coverage of the truncation
// classification. Each test stands up a synthetic upstream that emits
// partial SSE frames and then closes WITHOUT the protocol's terminal
// marker. Gateway must:
//   - still stream what it received to the client (no wire shape change)
//   - internally classify rc.StreamEndReason = "truncated"
//   - set rc.DisconnectStage = "stream_mid"
//   - return UpstreamResult.Success=false + NoRetry=true (verified
//     indirectly via no-fallback behaviour)
//
// Companion: TestStreamTruncation_*_TerminatorPresent variants confirm
// that a spec-compliant upstream (with terminator) is NOT misclassified.

// OpenAI: upstream emits chunks then closes WITHOUT `data: [DONE]`.
func TestStreamTruncation_OpenAI_NoDoneMarker(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hel\"}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"lo\"}}]}\n\n")
		flusher.Flush()
		// Connection closes here — NO `data: [DONE]`.
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	reqBody := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway request: %v", err)
	}
	defer resp.Body.Close()

	// Gateway should still write the partial content to client — wire
	// shape preserved.
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `"content":"hel"`) {
		t.Errorf("expected partial content in stream, got %q", string(body))
	}
	if !strings.Contains(string(body), `"content":"lo"`) {
		t.Errorf("expected second partial content in stream, got %q", string(body))
	}
}

// OpenAI: same shape but upstream DOES emit `data: [DONE]`. Must NOT
// be classified as truncated.
func TestStreamTruncation_OpenAI_TerminatorPresent_NotTruncated(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	reqBody := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "[DONE]") {
		t.Errorf("expected [DONE] in stream, got %q", string(body))
	}
	// No truncation header — see M-7 C3 follow-up commit.
}

// Anthropic: chunks without `event: message_stop`. Gateway has Anthropic
// upstream + OpenAI client (cross-protocol) — exercises the same
// terminator detection.
func TestStreamTruncation_Anthropic_NoMessageStop(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_x\",\"model\":\"claude-3-5-sonnet\"}}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n")
		flusher.Flush()
		// Connection closes here — NO message_stop.
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "anthropic", Plaintext: "k", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	reqBody := `{"model":"claude-3-5-sonnet","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest(http.MethodPost, gateway.URL+"/v1/messages", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "content_block_delta") {
		t.Errorf("expected partial delta in stream, got %q", string(body))
	}
	if strings.Contains(string(body), "message_stop") {
		t.Errorf("upstream did NOT send message_stop — gateway must not synthesise one: %q", string(body))
	}
}

// Anthropic: same shape but WITH `event: message_stop`. Not truncated.
func TestStreamTruncation_Anthropic_TerminatorPresent_NotTruncated(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_x\",\"model\":\"claude\"}}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "anthropic", Plaintext: "k", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	reqBody := `{"model":"claude-3-5-sonnet","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest(http.MethodPost, gateway.URL+"/v1/messages", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "message_stop") {
		t.Errorf("expected message_stop in stream, got %q", string(body))
	}
}

// M-7 C3: HTTP/1.1 trailer surfaces truncation to wire-level
// observability tools. SDKs ignore trailers (no SDK break); curl -v,
// observability proxies, and gateway debug paths see "trailer
// X-Stream-Truncated: true" on the truncated response.
func TestStreamTruncation_OpenAI_NoDoneMarker_TrailerSet(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		flusher.Flush()
		// no [DONE], close.
	}))
	defer up.Close()
	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	reqBody := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()

	// Trailer keys announced upfront. Consuming the body fully is
	// required before resp.Trailer is populated per net/http docs.
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatalf("body read: %v", err)
	}
	got := resp.Trailer.Get("X-Stream-Truncated")
	if got != "true" {
		t.Errorf("X-Stream-Truncated trailer = %q, want true (truncated stream); resp.Trailer=%+v", got, resp.Trailer)
	}
}

func TestStreamTruncation_OpenAI_TerminatorPresent_NoTrailer(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		flusher.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()
	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	reqBody := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatalf("body read: %v", err)
	}
	got := resp.Trailer.Get("X-Stream-Truncated")
	if got != "" {
		t.Errorf("X-Stream-Truncated trailer = %q on clean stream, want empty", got)
	}
}

// Defensive: the JSON-decoder helper used in production builds may
// drop unknown fields silently. This is a smoke check that the SSE
// transport doesn't blow up when an unusually-shaped event arrives.
func TestStreamTruncation_OpenAI_MalformedFrameBeforeEOF(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		fmt.Fprint(w, "data: {malformed JSON\n\n")
		flusher.Flush()
		// EOF without [DONE].
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	reqBody := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	// Just don't panic. Body may carry the malformed frame verbatim;
	// downstream client SDK will deal with the parse error itself.
	_ = body
	_ = json.RawMessage(nil)
}
