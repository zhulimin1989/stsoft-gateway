package chat

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestGemini_BuildRequest_URLNonStreaming(t *testing.T) {
	a := NewGemini()
	plan := model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com",
		UpstreamModel: "gemini-2.0-flash",
		APIKey:        "ai-x",
	}
	std := &model.StandardRequest{
		Model:    "gemini-2.0-flash",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   false,
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	want := "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.0-flash:generateContent"
	if req.URL.String() != want {
		t.Errorf("url = %q, want %q", req.URL.String(), want)
	}
	if got := req.Header.Get("x-goog-api-key"); got != "ai-x" {
		t.Errorf("api key header = %q", got)
	}
}

func TestGemini_BuildRequest_URLStreaming(t *testing.T) {
	a := NewGemini()
	plan := model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com",
		UpstreamModel: "gemini-2.0-flash",
		APIKey:        "k",
	}
	std := &model.StandardRequest{
		Model:    "gemini-2.0-flash",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(req.URL.String(), ":streamGenerateContent") {
		t.Errorf("stream URL should end :streamGenerateContent, got %q", req.URL.String())
	}
}

func TestGemini_BuildRequest_StreamMirrorsAltSSE(t *testing.T) {
	a := NewGemini()
	std := &model.StandardRequest{
		Model:    "gemini-2.0-flash",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	cases := []struct {
		name         string
		altSSE       bool
		wantRawQuery string
	}{
		{name: "with alt sse", altSSE: true, wantRawQuery: "alt=sse"},
		{name: "without alt sse"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := a.BuildRequest(model.AttemptPlan{
				BaseURL:       "https://generativelanguage.googleapis.com",
				UpstreamModel: "gemini-2.0-flash",
				APIKey:        "k",
				GeminiAltSSE:  tc.altSSE,
			}, std)
			if err != nil {
				t.Fatal(err)
			}
			if got := req.URL.RawQuery; got != tc.wantRawQuery {
				t.Fatalf("raw query=%q, want %q; url=%s", got, tc.wantRawQuery, req.URL.String())
			}
		})
	}
}

func TestGemini_BuildRequest_APIVersionOverride(t *testing.T) {
	a := NewGemini()
	plan := model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com",
		UpstreamModel: "gemini-pro",
		APIKey:        "k",
		APIVersion:    "v1",
	}
	std := &model.StandardRequest{Model: "gemini-pro", Messages: []model.StandardMessage{}}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(req.URL.String(), "/v1/models/") {
		t.Errorf("APIVersion override should put /v1/ in URL, got %q", req.URL.String())
	}
	if strings.Contains(req.URL.String(), "/v1beta/") {
		t.Errorf("APIVersion override should NOT have /v1beta/ in URL, got %q", req.URL.String())
	}
}

func TestGemini_BuildRequest_BaseURLWithVersionSuffixDeduped(t *testing.T) {
	a := NewGemini()
	plan := model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com/v1beta",
		UpstreamModel: "gemini-2.0-flash",
		APIKey:        "k",
	}
	std := &model.StandardRequest{Model: "x", Messages: []model.StandardMessage{}}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(req.URL.String(), "/v1beta/v1beta/") {
		t.Errorf("doubled api-version segments: %q", req.URL.String())
	}
}

func TestGemini_BuildRequest_UsesOutboundSpec(t *testing.T) {
	a := NewGemini()
	plan := model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com",
		UpstreamModel: "gemini-2.0-flash",
		APIKey:        "ai-x",
		APIVersion:    "v1",
		OutboundSpec: &model.OutboundSpec{
			Method:       "POST",
			PathPrefix:   "/{api_version}",
			PathTemplate: "/models/{upstream_model}:{action}",
			AuthScheme:   "google-key",
		},
	}
	std := &model.StandardRequest{
		Model:    "gemini-2.0-flash",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	req, err := a.BuildRequest(plan, std)
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	want := "https://generativelanguage.googleapis.com/v1/models/gemini-2.0-flash:streamGenerateContent"
	if req.URL.String() != want {
		t.Fatalf("url=%q, want %q", req.URL.String(), want)
	}
	if got := req.Header.Get("x-goog-api-key"); got != "ai-x" {
		t.Fatalf("x-goog-api-key=%q, want ai-x", got)
	}
}

func TestGemini_BuildRequest_UsesOutboundSpecQueryTemplate(t *testing.T) {
	a := NewGemini()
	plan := model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com/v1",
		UpstreamModel: "gemini-2.0-flash",
		APIKey:        "ai-x",
		APIVersion:    "v1",
		OutboundSpec: &model.OutboundSpec{
			PathPrefix:    "/{api_version}",
			PathTemplate:  "/models/{upstream_model}:{action}",
			QueryTemplate: "alt=sse&model={upstream_model}",
			AuthScheme:    "google-key",
		},
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{
		Model:    "gemini-2.0-flash",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	want := "https://generativelanguage.googleapis.com/v1/models/gemini-2.0-flash:streamGenerateContent?alt=sse&model=gemini-2.0-flash"
	if req.URL.String() != want {
		t.Fatalf("url=%q, want %q", req.URL.String(), want)
	}
}

func TestGemini_BuildRequest_NilOutboundSpecUsesLegacy(t *testing.T) {
	a := NewGemini()
	plan := model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com",
		UpstreamModel: "gemini-2.0-flash",
		APIKey:        "ai-x",
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{
		Model:    "gemini-2.0-flash",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	want := "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.0-flash:generateContent"
	if req.URL.String() != want {
		t.Fatalf("url=%q, want legacy URL %q", req.URL.String(), want)
	}
}

func TestGemini_BuildRequest_OutboundSpecSlashNormalization(t *testing.T) {
	a := NewGemini()
	plan := model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com/v1beta/",
		UpstreamModel: "gemini-2.0-flash",
		APIKey:        "ai-x",
		OutboundSpec: &model.OutboundSpec{
			PathPrefix:   "/{api_version}/",
			PathTemplate: "/models/{upstream_model}:{action}",
		},
	}
	req, err := a.BuildRequest(plan, &model.StandardRequest{
		Model:    "gemini-2.0-flash",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	})
	if err != nil {
		t.Fatalf("BuildRequest: %v", err)
	}
	want := "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.0-flash:generateContent"
	if req.URL.String() != want {
		t.Fatalf("url=%q, want normalized %q", req.URL.String(), want)
	}
}

func TestGemini_ParseResponse_TextAndUsage(t *testing.T) {
	a := NewGemini()
	body := []byte(`{
		"candidates": [{
			"content": {"role":"model","parts":[{"text":"Hello"},{"text":" world"}]},
			"finishReason":"STOP",
			"index":0
		}],
		"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}
	}`)
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if resp.Usage.PromptTokens != 5 || resp.Usage.TotalTokens != 7 {
		t.Errorf("usage = %+v", resp.Usage)
	}
	if len(resp.Choices) != 1 {
		t.Fatalf("choices = %d", len(resp.Choices))
	}
	// Two text parts → joined with no separator into one string content.
	var content string
	_ = json.Unmarshal(resp.Choices[0].Message.Content, &content)
	if content != "Hello world" {
		t.Errorf("content = %q, want Hello world", content)
	}
	// Role mapping: Gemini "model" → standard "assistant".
	if resp.Choices[0].Message.Role != "assistant" {
		t.Errorf("role = %q, want assistant", resp.Choices[0].Message.Role)
	}
	// Finish reason mapping STOP → stop.
	if resp.Choices[0].FinishReason != "stop" {
		t.Errorf("finish_reason = %q, want stop", resp.Choices[0].FinishReason)
	}
}

func TestGemini_ParseResponse_ToolCall(t *testing.T) {
	a := NewGemini()
	body := []byte(`{
		"candidates": [{
			"content":{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"city":"NYC"}}}]},
			"finishReason":"STOP",
			"index":0
		}]
	}`)
	resp, err := a.ParseResponse(body)
	if err != nil {
		t.Fatalf("ParseResponse: %v", err)
	}
	if resp.Choices[0].FinishReason != "tool_calls" {
		t.Errorf("finish_reason STOP should map to tool_calls, got %q", resp.Choices[0].FinishReason)
	}
	if len(resp.Choices[0].Message.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d", len(resp.Choices[0].Message.ToolCalls))
	}
	tc := resp.Choices[0].Message.ToolCalls[0]
	if tc.Function.Name != "get_weather" {
		t.Errorf("tool name = %q", tc.Function.Name)
	}
}

// Gemini has no explicit stream terminator — adapter synthesizes a Done
// event when any candidate carries finishReason. This is the critical
// invariant that downstream formatters depend on for [DONE] emission.
func TestGemini_ParseSSEEvents_SynthesizesDoneOnFinishReason(t *testing.T) {
	a := NewGemini()
	line := []byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"bye"}]},"finishReason":"STOP","index":0}]}`)
	events, err := a.ParseSSEEvents(line)
	if err != nil {
		t.Fatalf("ParseSSEEvents: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2 (1 delta + 1 synth Done)", len(events))
	}
	if events[0].TextDelta != "bye" || events[0].FinishReason != "stop" {
		t.Errorf("delta event = %+v", events[0])
	}
	if !events[1].Done {
		t.Errorf("second event must be Done=true, got %+v", events[1])
	}
}

func TestGemini_ParseSSEEvents_ToolCallStopMapsToToolCalls(t *testing.T) {
	a := NewGemini()
	line := []byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"city":"NYC"}}}]},"finishReason":"STOP","index":0}]}`)
	events, err := a.ParseSSEEvents(line)
	if err != nil {
		t.Fatalf("ParseSSEEvents: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2 (1 delta + 1 synth Done)", len(events))
	}
	if events[0].FinishReason != "tool_calls" {
		t.Fatalf("finish_reason = %q, want tool_calls", events[0].FinishReason)
	}
	if len(events[0].ToolCallDeltas) != 1 {
		t.Fatalf("tool call deltas = %d, want 1", len(events[0].ToolCallDeltas))
	}
	if !events[1].Done {
		t.Fatalf("second event must be Done=true, got %+v", events[1])
	}
}

// Mid-stream chunks (no finishReason) must NOT synthesize a Done event.
// Otherwise downstream formatters would write a premature terminator.
func TestGemini_ParseSSEEvents_NoDoneOnPartialChunk(t *testing.T) {
	a := NewGemini()
	line := []byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"index":0}]}`)
	events, err := a.ParseSSEEvents(line)
	if err != nil {
		t.Fatalf("ParseSSEEvents: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1 (mid-stream chunk)", len(events))
	}
	if events[0].Done {
		t.Errorf("mid-stream event must not be Done=true")
	}
}

// Empty-candidate chunk (usage-only frame at stream end) emits one event
// carrying just Usage so SSEState's accumulator gets the final tokens.
func TestGemini_ParseSSEEvents_UsageOnlyFrame(t *testing.T) {
	a := NewGemini()
	line := []byte(`data: {"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":20,"totalTokenCount":30}}`)
	events, err := a.ParseSSEEvents(line)
	if err != nil {
		t.Fatalf("ParseSSEEvents: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	if events[0].Usage == nil || events[0].Usage.TotalTokens != 30 {
		t.Errorf("usage = %+v", events[0].Usage)
	}
}

// Multi-candidate (n>1) fan-out: each candidate keeps its own
// OutputIndex; usage attaches to candidate 0 only.
func TestGemini_ParseSSEEvents_FansOutMultiCandidate(t *testing.T) {
	a := NewGemini()
	line := []byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"A"}]},"index":0},{"content":{"role":"model","parts":[{"text":"B"}]},"index":1}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}}`)
	events, err := a.ParseSSEEvents(line)
	if err != nil {
		t.Fatalf("ParseSSEEvents: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2 (one per candidate, no finish so no Done synth)", len(events))
	}
	if events[0].TextDelta != "A" || events[0].OutputIndex != 0 {
		t.Errorf("event 0 = %+v", events[0])
	}
	if events[1].TextDelta != "B" || events[1].OutputIndex != 1 {
		t.Errorf("event 1 = %+v", events[1])
	}
	if events[0].Usage == nil {
		t.Errorf("usage must attach to candidate 0")
	}
	if events[1].Usage != nil {
		t.Errorf("usage must NOT attach to candidate 1 (double-count guard)")
	}
}

// M-62 (2026-05-23): cross-protocol finish_reason fidelity. Gemini's
// finishReason enum has safety variants (SAFETY / RECITATION / BLOCKLIST
// / PROHIBITED_CONTENT / SPII) that don't map 1:1 to OpenAI's canonical
// set. Pre-fix they leaked verbatim → OpenAI-SDK clients saw unknown
// literals and silently fell into default handling, masking
// content-filter triggers from dashboards & safety pipelines. Lock the
// canonical mapping here so future Gemini-spec additions get explicit
// triage instead of silent passthrough.
func TestGemini_MapFinishReason_OpenAICanonical(t *testing.T) {
	cases := []struct {
		in              string
		hasFunctionCall bool
		want            string
	}{
		// Natural stops.
		{"STOP", false, "stop"},
		{"STOP", true, "tool_calls"}, // STOP + functionCall = tool_calls
		{"MAX_TOKENS", false, "length"},
		// Tool-call paths.
		{"FUNCTION_CALL", false, "tool_calls"},
		{"MALFORMED_FUNCTION_CALL", false, "malformed_function_call"},
		// Safety / content-filter family — all collapse to canonical
		// content_filter so OpenAI SDKs see the spec value.
		{"SAFETY", false, "content_filter"},
		{"RECITATION", false, "content_filter"},
		{"BLOCKLIST", false, "content_filter"},
		{"PROHIBITED_CONTENT", false, "content_filter"},
		{"SPII", false, "content_filter"},
		// Generic non-error terminations → natural stop.
		{"LANGUAGE", false, "stop"},
		{"OTHER", false, "stop"},
		{"FINISH_REASON_UNSPECIFIED", false, "stop"},
		// Forward-compat: unknown future values passthrough so a new
		// Gemini reason isn't silently mis-classified by a stale mapping.
		{"SOME_FUTURE_REASON", false, "SOME_FUTURE_REASON"},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got := mapGeminiFinishReason(tc.in, tc.hasFunctionCall)
			if got != tc.want {
				t.Errorf("mapGeminiFinishReason(%q, hasFC=%v) = %q; want %q",
					tc.in, tc.hasFunctionCall, got, tc.want)
			}
		})
	}
}

func TestGemini_Name(t *testing.T) {
	if got, want := NewGemini().Name(), "gemini_generate"; got != want {
		t.Errorf("Name() = %q, want %q", got, want)
	}
}

func TestGemini_BuildRequestRaw_PreservesBodyAndUsesURLAction(t *testing.T) {
	a := NewGemini()
	body := []byte(`{"contents":[{"role":"user","parts":[{"functionCall":{"name":"lookup","args":{"q":"weather"}}}]}]}`)
	cases := []struct {
		name   string
		stream bool
		action string
	}{
		{name: "non-stream", action: "generateContent"},
		{name: "stream", stream: true, action: "streamGenerateContent"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := a.BuildRequestRaw(model.AttemptPlan{
				BaseURL:       "https://generativelanguage.googleapis.com/v1beta",
				UpstreamModel: "gemini-upstream",
				APIKey:        "gemini-secret",
				Stream:        tc.stream,
			}, body)
			if err != nil {
				t.Fatalf("BuildRequestRaw: %v", err)
			}
			wantURL := "https://generativelanguage.googleapis.com/v1beta/models/gemini-upstream:" + tc.action
			if req.URL.String() != wantURL {
				t.Fatalf("URL=%q, want %q", req.URL.String(), wantURL)
			}
			if got := req.Header.Get("x-goog-api-key"); got != "gemini-secret" {
				t.Fatalf("x-goog-api-key=%q", got)
			}
			gotBody, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if string(gotBody) != string(body) {
				t.Fatalf("raw body changed\n got: %s\nwant: %s", gotBody, body)
			}
		})
	}
}

func TestGemini_BuildRequestRaw_StreamMirrorsAltSSE(t *testing.T) {
	a := NewGemini()
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	cases := []struct {
		name         string
		altSSE       bool
		wantRawQuery string
	}{
		{name: "with alt sse", altSSE: true, wantRawQuery: "alt=sse"},
		{name: "without alt sse"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := a.BuildRequestRaw(model.AttemptPlan{
				BaseURL:       "https://generativelanguage.googleapis.com/v1beta",
				UpstreamModel: "gemini-upstream",
				APIKey:        "gemini-secret",
				Stream:        true,
				GeminiAltSSE:  tc.altSSE,
			}, body)
			if err != nil {
				t.Fatalf("BuildRequestRaw: %v", err)
			}
			if got := req.URL.RawQuery; got != tc.wantRawQuery {
				t.Fatalf("raw query=%q, want %q; url=%s", got, tc.wantRawQuery, req.URL.String())
			}
		})
	}
}
