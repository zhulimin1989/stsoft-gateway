package chat

import (
	"encoding/json"
	"io"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestOpenAIResponses_URLIsResponsesEndpoint(t *testing.T) {
	a := NewOpenAIResponses()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.openai.com",
		UpstreamModel: "gpt-4o-2024-08-06",
		APIKey:        "sk-test",
		AuthType:      "bearer",
	}
	std := &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	if want := "https://api.openai.com/v1/responses"; req.URL.String() != want {
		t.Errorf("url = %q, want %q (must hit /v1/responses)", req.URL.String(), want)
	}
}

// Native passthrough is the canonical entry point: raw Responses-shape
// body forwarded byte-for-byte. previous_response_id / store / reasoning
// fields are Responses-only — Compatible mode would strip them.
func TestOpenAIResponses_BuildRequestRaw_PassesBytesThrough(t *testing.T) {
	a := NewOpenAIResponses()
	plan := model.AttemptPlan{
		BaseURL:  "https://api.openai.com",
		APIKey:   "sk-x",
		AuthType: "bearer",
	}
	rawBody := []byte(`{"model":"gpt-4o","input":"hello","previous_response_id":"resp_abc","store":true}`)
	req, err := a.BuildRequestRaw(plan, rawBody)
	if err != nil {
		t.Fatalf("BuildRequestRaw: %v", err)
	}
	got, _ := io.ReadAll(req.Body)
	if string(got) != string(rawBody) {
		t.Errorf("body modified: got %q, want verbatim %q", got, rawBody)
	}
}

func TestOpenAIResponses_BuildRequest_RewritePathUsesResponsesInput(t *testing.T) {
	a := NewOpenAIResponses()
	plan := model.AttemptPlan{
		BaseURL:       "https://api.openai.com",
		UpstreamModel: "gpt-4o-real",
		APIKey:        "sk-test",
		AuthType:      "bearer",
	}
	std := &model.StandardRequest{
		Model:     "gpt-4o-alias",
		MaxTokens: 128,
		Messages: []model.StandardMessage{
			{Role: "system", Content: json.RawMessage(`"Only facts."`)},
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}

	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	body, _ := io.ReadAll(req.Body)
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal body: %v body=%s", err, body)
	}

	if req.URL.String() != "https://api.openai.com/v1/responses" {
		t.Fatalf("url = %q, want /v1/responses", req.URL.String())
	}
	if got["model"] != "gpt-4o-real" {
		t.Fatalf("model = %v, want upstream model body=%s", got["model"], body)
	}
	if got["instructions"] != "Only facts." {
		t.Fatalf("instructions = %v, want system text body=%s", got["instructions"], body)
	}
	if _, ok := got["messages"]; ok {
		t.Fatalf("Responses rewrite path must not send messages: %s", body)
	}
	input, ok := got["input"].([]any)
	if !ok || len(input) != 1 {
		t.Fatalf("input = %T %+v, want one item body=%s", got["input"], got["input"], body)
	}
	item, ok := input[0].(map[string]any)
	if !ok || item["role"] != "user" || item["content"] != "hi" {
		t.Fatalf("input[0] = %+v, want user hi body=%s", input[0], body)
	}
	maxOutput, ok := got["max_output_tokens"].(float64)
	if !ok || int(maxOutput) != 128 {
		t.Fatalf("max_output_tokens = %v, want 128 body=%s", got["max_output_tokens"], body)
	}
	if _, ok := got["max_tokens"]; ok {
		t.Fatalf("Responses rewrite path must not send max_tokens: %s", body)
	}
	if _, ok := got["max_completion_tokens"]; ok {
		t.Fatalf("Responses rewrite path must not send max_completion_tokens: %s", body)
	}
}

func TestOpenAIResponses_Auth(t *testing.T) {
	a := NewOpenAIResponses()
	bearer := model.AttemptPlan{BaseURL: "https://api.openai.com", APIKey: "sk-1", AuthType: "bearer"}
	req, _ := a.BuildRequestRaw(bearer, []byte(`{}`))
	if req.Header.Get("Authorization") != "Bearer sk-1" {
		t.Errorf("bearer header wrong: %q", req.Header.Get("Authorization"))
	}

	xak := model.AttemptPlan{BaseURL: "https://r.azure.com", APIKey: "az-1", AuthType: "x-api-key"}
	req2, _ := a.BuildRequestRaw(xak, []byte(`{}`))
	if req2.Header.Get("X-API-Key") != "az-1" {
		t.Errorf("X-API-Key wrong: %q", req2.Header.Get("X-API-Key"))
	}
	if req2.Header.Get("Authorization") != "" {
		t.Errorf("Authorization must be empty under x-api-key")
	}
}

// Responses API response is fundamentally different from Chat
// Completions — the adapter MUST parse the output[].content[]
// structure correctly. This is the most important test: regression here
// means PR-14 returns empty text to client when upstream actually
// returned content.
func TestOpenAIResponses_ParseResponse_ResponsesShape(t *testing.T) {
	a := NewOpenAIResponses()
	body := []byte(`{
		"id": "resp_abc123",
		"object": "response",
		"status": "completed",
		"model": "gpt-4o-2024-08-06",
		"output": [{
			"id": "msg_1",
			"type": "message",
			"status": "completed",
			"role": "assistant",
			"content": [
				{"type": "output_text", "text": "Hello "},
				{"type": "output_text", "text": "world"}
			]
		}],
		"usage": {
			"input_tokens": 20,
			"output_tokens": 11,
			"total_tokens": 31,
			"output_tokens_details": {"reasoning_tokens": 3}
		}
	}`)
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if resp.ID != "resp_abc123" {
		t.Errorf("id = %q", resp.ID)
	}
	if resp.Model != "gpt-4o-2024-08-06" {
		t.Errorf("model = %q", resp.Model)
	}
	if resp.Choices[0].FinishReason != "stop" {
		t.Errorf("status=completed should map to finish_reason=stop, got %q", resp.Choices[0].FinishReason)
	}
	var content string
	_ = json.Unmarshal(resp.Choices[0].Message.Content, &content)
	if content != "Hello world" {
		t.Errorf("text flattening wrong: got %q, want 'Hello world'", content)
	}
	if resp.Usage.InputTokens != 20 || resp.Usage.OutputTokens != 11 || resp.Usage.TotalTokens != 31 {
		t.Errorf("usage = %+v", resp.Usage)
	}
	if resp.Usage.CompletionTokensDetails == nil || resp.Usage.CompletionTokensDetails.ReasoningTokens != 3 {
		t.Errorf("reasoning tokens lost: %+v", resp.Usage.CompletionTokensDetails)
	}
}

func TestOpenAIResponses_ParseResponse_CachedInputTokens(t *testing.T) {
	a := NewOpenAIResponses()
	body := []byte(`{
		"id":"r1","status":"completed","model":"gpt-4o",
		"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}],
		"usage":{
			"input_tokens":100,"output_tokens":5,"total_tokens":105,
			"input_tokens_details":{"cached_tokens":40}
		}
	}`)
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Usage.PromptCacheHitTokens != 40 || resp.Usage.CacheHitTokens != 40 {
		t.Errorf("cached_tokens not surfaced: %+v", resp.Usage)
	}
	if resp.Usage.PromptTokensDetails == nil || resp.Usage.PromptTokensDetails.CachedTokens != 40 {
		t.Errorf("PromptTokensDetails wrong: %+v", resp.Usage.PromptTokensDetails)
	}
}

// 2026-05-26 wire-shape conformance: openai_responses adapter mirrors the
// openai adapter — system_fingerprint / service_tier from upstream raw
// body must reach first-class StandardResponse fields (not only the
// VendorExtras billing line).
func TestOpenAIResponses_ParseResponse_LiftsSystemFingerprintAndServiceTierToFirstClass(t *testing.T) {
	body := []byte(`{
		"id": "resp_fp",
		"status": "completed",
		"model": "gpt-5.4",
		"system_fingerprint": "fp_responses_123",
		"service_tier": "default",
		"output": [{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],
		"usage": {"input_tokens":1,"output_tokens":1,"total_tokens":2}
	}`)
	resp, err := NewOpenAIResponses().ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if resp.SystemFingerprint == nil || *resp.SystemFingerprint != "fp_responses_123" {
		t.Errorf("SystemFingerprint first-class = %v, want fp_responses_123", resp.SystemFingerprint)
	}
	if resp.ServiceTier == nil || *resp.ServiceTier != "default" {
		t.Errorf("ServiceTier first-class = %v, want default", resp.ServiceTier)
	}
	if got := resp.Usage.VendorExtras["system_fingerprint"]; got != "fp_responses_123" {
		t.Errorf("VendorExtras backward-compat line must remain: got %q", got)
	}
}

// SSE: response.output_text.delta carries `delta` string + content_index.
// This is the canonical text-streaming event.
func TestOpenAIResponses_ParseSSEEvent_OutputTextDelta(t *testing.T) {
	a := NewOpenAIResponses()
	line := []byte(`data: {"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_1","content_index":0,"delta":"Hello"}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatal(err)
	}
	if ev == nil {
		t.Fatal("ev = nil")
	}
	if ev.TextDelta != "Hello" {
		t.Errorf("delta = %q", ev.TextDelta)
	}
	if ev.NativeEventType != "response.output_text.delta" {
		t.Errorf("native event type wrong: %q", ev.NativeEventType)
	}
	if ev.OutputIndex != 0 {
		t.Errorf("content_index → OutputIndex: got %d", ev.OutputIndex)
	}
}

// response.completed carries the final response object with usage +
// status. Adapter must mark Done=true so downstream formatters emit
// terminator frames.
func TestOpenAIResponses_ParseSSEEvent_CompletedCarriesUsageAndDone(t *testing.T) {
	a := NewOpenAIResponses()
	line := []byte(`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","model":"gpt-4o","output":[],"usage":{"input_tokens":20,"output_tokens":11,"total_tokens":31}}}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatal(err)
	}
	if ev == nil || !ev.Done {
		t.Fatalf("ev = %+v, want Done=true", ev)
	}
	if ev.FinishReason != "stop" {
		t.Errorf("finish_reason = %q, want stop", ev.FinishReason)
	}
	if ev.Usage == nil || ev.Usage.InputTokens != 20 || ev.Usage.OutputTokens != 11 {
		t.Errorf("usage = %+v", ev.Usage)
	}
	if ev.ID != "resp_1" || ev.Model != "gpt-4o" {
		t.Errorf("metadata wrong: id=%q model=%q", ev.ID, ev.Model)
	}
}

func TestOpenAIResponses_ParseSSEEvent_CreatedAndInProgressForwardMetadata(t *testing.T) {
	a := NewOpenAIResponses()
	for _, evType := range []string{"response.created", "response.in_progress"} {
		body := `data: {"type":"` + evType + `","response":{"id":"resp_2","model":"gpt-4o","status":"in_progress"}}`
		ev, err := a.ParseSSEEvent([]byte(body))
		if err != nil {
			t.Fatalf("%s: %v", evType, err)
		}
		if ev == nil || ev.NativeEventType != evType || ev.ID != "resp_2" {
			t.Errorf("%s: ev = %+v", evType, ev)
		}
		if ev.Done {
			t.Errorf("%s must NOT be Done — model still generating", evType)
		}
	}
}

func TestOpenAIResponses_ParseSSEEvent_Failed(t *testing.T) {
	a := NewOpenAIResponses()
	line := []byte(`data: {"type":"response.failed","response":{"id":"r","status":"failed","error":{"code":"rate_limit_exceeded","message":"..."}}}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatal(err)
	}
	if ev == nil || !ev.Done {
		t.Fatalf("ev = %+v, want Done=true", ev)
	}
	if ev.FinishReason != "error" {
		t.Errorf("failed → finish_reason=error, got %q", ev.FinishReason)
	}
}

func TestOpenAIResponses_ParseSSEEvent_UnknownEventSkipped(t *testing.T) {
	a := NewOpenAIResponses()
	line := []byte(`data: {"type":"response.output_item.added","item":{"id":"x"}}`)
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		t.Fatal(err)
	}
	if ev != nil {
		t.Errorf("unknown future event should produce nil ev (forward compat), got %+v", ev)
	}
}

func TestOpenAIResponses_Name(t *testing.T) {
	if got, want := NewOpenAIResponses().Name(), "openai_responses"; got != want {
		t.Errorf("Name() = %q, want %q", got, want)
	}
}

func TestOpenAIResponses_StatusMapping(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"completed", "stop"},
		{"incomplete", "length"},
		{"failed", "error"},
		{"cancelled", "error"},
		{"in_progress", ""},
		{"future_unknown", "future_unknown"},
	}
	for _, tc := range cases {
		if got := mapResponsesStatus(tc.in); got != tc.want {
			t.Errorf("map(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
