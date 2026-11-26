package ingress

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestDecodeResponsesInput_TextMessageAllowed(t *testing.T) {
	msgs, err := parseResponsesInput(json.RawMessage(`[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]`))
	if err != nil {
		t.Fatalf("parseResponsesInput returned error: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("expected one message, got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != "user" {
		t.Fatalf("role=%q, want user", msgs[0].Role)
	}
	var parts []model.ContentPart
	if err := json.Unmarshal(msgs[0].Content, &parts); err != nil {
		t.Fatalf("decode content parts: %v content=%s", err, msgs[0].Content)
	}
	if len(parts) != 1 || parts[0].Type != "text" || parts[0].Text != "hello" {
		t.Fatalf("unexpected content parts: %+v", parts)
	}
}

func TestDecodeResponsesRequest_VideoContentParts(t *testing.T) {
	tests := []struct {
		name       string
		part       string
		wantURL    string
		wantDetail string
	}{
		{
			name:       "input_video_object",
			part:       `{"type":"input_video","video_url":{"url":"data:video/mp4;base64,AAAA","detail":"high"}}`,
			wantURL:    "data:video/mp4;base64,AAAA",
			wantDetail: "high",
		},
		{
			name:       "input_video_string",
			part:       `{"type":"input_video","video_url":"https://example.com/input-video.mp4","detail":"auto"}`,
			wantURL:    "https://example.com/input-video.mp4",
			wantDetail: "auto",
		},
		{
			name:       "video_url_object",
			part:       `{"type":"video_url","video_url":{"url":"https://example.com/output-video.mp4","detail":"high"}}`,
			wantURL:    "https://example.com/output-video.mp4",
			wantDetail: "high",
		},
		{
			name:       "video_url_string",
			part:       `{"type":"video_url","video_url":"https://example.com/clip.mp4","detail":"low"}`,
			wantURL:    "https://example.com/clip.mp4",
			wantDetail: "low",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"model":"kimi-k2.5","input":[{"type":"message","role":"user","content":[` + tc.part + `]}]}`
			r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))

			rc, err := DecodeResponsesRequest(r)
			if err != nil {
				t.Fatalf("DecodeResponsesRequest rejected video content part: %v", err)
			}
			if len(rc.Std.Messages) != 1 || rc.Std.Messages[0].Role != "user" {
				t.Fatalf("messages=%+v, want one user message", rc.Std.Messages)
			}
			var parts []struct {
				Type     string `json:"type"`
				VideoURL *struct {
					URL    string `json:"url"`
					Detail string `json:"detail"`
				} `json:"video_url"`
			}
			if err := json.Unmarshal(rc.Std.Messages[0].Content, &parts); err != nil {
				t.Fatalf("decode video content: %v content=%s", err, rc.Std.Messages[0].Content)
			}
			if len(parts) != 1 || parts[0].Type != "video_url" || parts[0].VideoURL == nil {
				t.Fatalf("video parts=%+v, want one video_url part", parts)
			}
			if parts[0].VideoURL.URL != tc.wantURL || parts[0].VideoURL.Detail != tc.wantDetail {
				t.Fatalf("video_url=%+v, want url=%q detail=%q", parts[0].VideoURL, tc.wantURL, tc.wantDetail)
			}
		})
	}
}

func TestParseResponsesContent_TextImageWireBytesUnchanged(t *testing.T) {
	got, err := parseResponsesContent(responsesInputItem{Content: json.RawMessage(`[
		{"type":"input_text","text":"describe"},
		{"type":"input_image","image_url":{"url":"https://example.com/x.png","detail":"high"}}
	]`)})
	if err != nil {
		t.Fatalf("parseResponsesContent: %v", err)
	}
	want := `[{"type":"text","text":"describe"},{"type":"image_url","image_url":{"url":"https://example.com/x.png","detail":"high"}}]`
	if string(got) != want {
		t.Fatalf("text/image wire bytes changed\n got: %s\nwant: %s", got, want)
	}
}

func TestParseResponsesContent_UnknownPartRejected(t *testing.T) {
	_, err := parseResponsesContent(responsesInputItem{Content: json.RawMessage(`[
		{"type":"agentic_magic_part","payload":"hidden"}
	]`)})
	if !errors.Is(err, model.ErrInvalidInput) {
		t.Fatalf("unknown content part err=%v, want ErrInvalidInput", err)
	}
}

func TestParseResponsesContent_InvalidVideoPayloadRejected(t *testing.T) {
	tests := []struct {
		name string
		part string
	}{
		{name: "video_url_missing_payload", part: `{"type":"video_url"}`},
		{name: "input_video_empty_object", part: `{"type":"input_video","video_url":{}}`},
		{name: "video_url_detail_only", part: `{"type":"video_url","video_url":{"detail":"high"}}`},
		{name: "input_video_wrong_type", part: `{"type":"input_video","video_url":123}`},
		{name: "video_url_null", part: `{"type":"video_url","video_url":null}`},
		{name: "input_video_empty_string", part: `{"type":"input_video","video_url":""}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseResponsesContent(responsesInputItem{Content: json.RawMessage(`[` + tc.part + `]`)})
			if !errors.Is(err, model.ErrInvalidInput) {
				t.Fatalf("invalid video payload err=%v, want ErrInvalidInput", err)
			}
		})
	}
}

func TestDecodeResponsesInput_FunctionCallAndOutputMapped(t *testing.T) {
	msgs, err := parseResponsesInput(json.RawMessage(`[
		{"type":"message","role":"user","content":"weather in SF?"},
		{"type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"SF\"}"},
		{"type":"function_call_output","call_id":"call_1","output":"sunny"}
	]`))
	if err != nil {
		t.Fatalf("parseResponsesInput returned error: %v", err)
	}
	if len(msgs) != 3 {
		t.Fatalf("expected 3 messages, got %d: %+v", len(msgs), msgs)
	}
	if msgs[1].Role != "assistant" || len(msgs[1].ToolCalls) != 1 {
		t.Fatalf("expected assistant tool call message, got %+v", msgs[1])
	}
	tc := msgs[1].ToolCalls[0]
	if tc.ID != "call_1" || tc.Type != "function" || tc.Function.Name != "get_weather" || tc.Function.Arguments != `{"city":"SF"}` {
		t.Fatalf("unexpected tool call: %+v", tc)
	}
	if len(msgs[1].Content) != 0 {
		t.Fatalf("assistant tool-call content=%s, want nil/null content", msgs[1].Content)
	}
	if msgs[2].Role != "tool" || msgs[2].ToolCallID != "call_1" {
		t.Fatalf("expected tool result message, got %+v", msgs[2])
	}
	var output string
	if err := json.Unmarshal(msgs[2].Content, &output); err != nil {
		t.Fatalf("decode tool output: %v content=%s", err, msgs[2].Content)
	}
	if output != "sunny" {
		t.Fatalf("tool output=%q, want sunny", output)
	}
}

func TestDecodeResponses_ParallelFunctionCallsMergedIntoOneAssistant(t *testing.T) {
	msgs, err := parseResponsesInput(json.RawMessage(`[
		{"type":"message","role":"user","content":"plan the trip"},
		{"type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"SF\"}"},
		{"type":"function_call","call_id":"call_2","name":"get_flights","arguments":{"from":"SFO","to":"JFK"}},
		{"type":"function_call_output","call_id":"call_1","output":"sunny"},
		{"type":"function_call_output","call_id":"call_2","output":"flight UA123"}
	]`))
	if err != nil {
		t.Fatalf("parseResponsesInput returned error: %v", err)
	}
	if len(msgs) != 4 {
		t.Fatalf("expected user + assistant + two tool messages, got %d: %+v", len(msgs), msgs)
	}
	assistant := msgs[1]
	if assistant.Role != "assistant" || len(assistant.ToolCalls) != 2 {
		t.Fatalf("expected one assistant message with two tool calls, got %+v", assistant)
	}
	for i, want := range []struct {
		id   string
		name string
		args string
	}{
		{id: "call_1", name: "get_weather", args: `{"city":"SF"}`},
		{id: "call_2", name: "get_flights", args: `{"from":"SFO","to":"JFK"}`},
	} {
		got := assistant.ToolCalls[i]
		if got.ID != want.id || got.Type != "function" || got.Function.Name != want.name || got.Function.Arguments != want.args {
			t.Fatalf("tool call %d=%+v, want id=%s name=%s args=%s", i, got, want.id, want.name, want.args)
		}
	}
	for i, wantID := range []string{"call_1", "call_2"} {
		msg := msgs[i+2]
		if msg.Role != "tool" || msg.ToolCallID != wantID {
			t.Fatalf("tool message %d=%+v, want tool_call_id=%s", i, msg, wantID)
		}
	}
}

func TestDecodeResponses_InterleavedFunctionCallsRemainAllowed(t *testing.T) {
	msgs, err := parseResponsesInput(json.RawMessage(`[
		{"type":"function_call","call_id":"call_1","name":"first","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_1","output":"done"},
		{"type":"function_call","call_id":"call_2","name":"second","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_2","output":"done"}
	]`))
	if err != nil {
		t.Fatalf("parseResponsesInput returned error: %v", err)
	}
	if len(msgs) != 4 {
		t.Fatalf("expected two assistant/tool pairs, got %d: %+v", len(msgs), msgs)
	}
	if len(msgs[0].ToolCalls) != 1 || msgs[0].ToolCalls[0].ID != "call_1" || msgs[1].ToolCallID != "call_1" {
		t.Fatalf("first tool pair malformed: %+v %+v", msgs[0], msgs[1])
	}
	if len(msgs[2].ToolCalls) != 1 || msgs[2].ToolCalls[0].ID != "call_2" || msgs[3].ToolCallID != "call_2" {
		t.Fatalf("second tool pair malformed: %+v %+v", msgs[2], msgs[3])
	}
}

func TestDecodeResponsesInput_FunctionCallOutputOrphanRejected(t *testing.T) {
	err := decodeResponsesInputError(t, `[{"type":"function_call_output","call_id":"call_1","output":"sunny"}]`)
	assertInvalidResponsesToolLifecycle(t, err, "input[0]", "tool message must follow an assistant message with tool_calls")
}

func TestDecodeResponsesInput_FunctionCallWithoutOutputRejectedAtInputIndex(t *testing.T) {
	err := decodeResponsesInputError(t, `[
		{"type":"message","role":"user","content":"weather in SF?"},
		{"type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{}"}
	]`)
	assertInvalidResponsesToolLifecycle(t, err, "input[1]", "assistant tool_calls must be followed by matching tool messages")
}

func TestDecodeResponsesInput_UnknownTypeRejected(t *testing.T) {
	err := decodeResponsesInputError(t, `[{"type":"agentic_magic","content":"hidden"}]`)
	assertUnsupportedResponsesItemType(t, err, "input[0].type", "agentic_magic")
}

func TestDecodeResponsesRequest_ReasoningItemStrippedWithDisposition(t *testing.T) {
	body := `{
		"model":"gpt-4o",
		"input":[
			{"type":"reasoning","summary":[{"type":"summary_text","text":"hidden chain"}]},
			{"type":"message","role":"user","content":"continue"}
		]
	}`
	rc, err := DecodeResponsesRequest(httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body)))
	if err != nil {
		t.Fatalf("DecodeResponsesRequest returned error: %v", err)
	}
	if len(rc.Std.Messages) != 1 || rc.Std.Messages[0].Role != "user" {
		t.Fatalf("reasoning item should be stripped, got messages=%+v", rc.Std.Messages)
	}
	if len(rc.FieldDispositions) != 1 {
		t.Fatalf("expected one reasoning strip disposition, got %+v", rc.FieldDispositions)
	}
	got := rc.FieldDispositions[0]
	if got.FieldPath != "$.input[0]" || got.Action != model.FieldActionStripped || got.Reason != "reasoning_item_not_forwardable" {
		t.Fatalf("unexpected disposition: %+v", got)
	}
}

func TestDecodeResponsesRequest_AllowsCodexInterleavedToolHistory(t *testing.T) {
	body := `{
		"model":"gpt-4o",
		"stream":true,
		"parallel_tool_calls":false,
		"input":[
			{"type":"message","role":"user","content":"create hi.py and run it"},
			{"type":"function_call","call_id":"call_exec","name":"exec_command","arguments":"{\"cmd\":\"python3 hi.py\"}"},
			{"type":"reasoning","summary":[{"type":"summary_text","text":"need to inspect the command result"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"I'll run it now."}]},
			{"type":"function_call_output","call_id":"call_exec","output":"hello\n"}
		]
	}`
	rc, err := DecodeResponsesRequest(httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body)))
	if err != nil {
		t.Fatalf("DecodeResponsesRequest returned error for Codex interleaved tool history: %v", err)
	}
	if rc.InboundProtocol != "responses" {
		t.Fatalf("InboundProtocol=%q, want responses", rc.InboundProtocol)
	}
	if len(rc.Std.Messages) != 4 {
		t.Fatalf("Std.Messages len=%d, want 4: %+v", len(rc.Std.Messages), rc.Std.Messages)
	}
	if rc.Std.Messages[1].Role != "assistant" || len(rc.Std.Messages[1].ToolCalls) != 1 || rc.Std.Messages[1].ToolCalls[0].ID != "call_exec" {
		t.Fatalf("function_call not preserved as assistant tool call: %+v", rc.Std.Messages[1])
	}
	if rc.Std.Messages[2].Role != "assistant" {
		t.Fatalf("interleaved assistant message role=%q, want assistant", rc.Std.Messages[2].Role)
	}
	if rc.Std.Messages[3].Role != "tool" || rc.Std.Messages[3].ToolCallID != "call_exec" {
		t.Fatalf("function_call_output not preserved as tool result: %+v", rc.Std.Messages[3])
	}
	if len(rc.FieldDispositions) != 1 || rc.FieldDispositions[0].FieldPath != "$.input[2]" {
		t.Fatalf("reasoning disposition not recorded at input[2]: %+v", rc.FieldDispositions)
	}
}

func decodeResponsesInputError(t *testing.T, raw string) error {
	t.Helper()
	msgs, err := parseResponsesInput(json.RawMessage(raw))
	if err == nil {
		t.Fatalf("expected error, got msgs=%+v", msgs)
	}
	return err
}

func assertUnsupportedResponsesItemType(t *testing.T, err error, wantParam, wantType string) {
	t.Helper()
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err type=%T, want *model.APIError", err)
	}
	if apiErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("HTTPStatus=%d, want 400", apiErr.HTTPStatus)
	}
	if apiErr.Type != "invalid_request_error" {
		t.Fatalf("Type=%q, want invalid_request_error", apiErr.Type)
	}
	if apiErr.Code != "unsupported_responses_item_type" {
		t.Fatalf("Code=%q, want unsupported_responses_item_type", apiErr.Code)
	}
	if apiErr.Param != wantParam {
		t.Fatalf("Param=%q, want %q", apiErr.Param, wantParam)
	}
	for _, want := range []string{"unsupported_responses_item_type", wantType} {
		if !strings.Contains(apiErr.Message, want) {
			t.Fatalf("Message=%q, want substring %q", apiErr.Message, want)
		}
	}
}

func assertInvalidResponsesToolLifecycle(t *testing.T, err error, wantParam, wantMessageSubstring string) {
	t.Helper()
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err type=%T, want *model.APIError", err)
	}
	if apiErr.HTTPStatus != http.StatusBadRequest || apiErr.Type != "invalid_request_error" || apiErr.Code != "invalid_param" {
		t.Fatalf("unexpected APIError: %+v", apiErr)
	}
	if apiErr.Param != wantParam {
		t.Fatalf("Param=%q, want %q", apiErr.Param, wantParam)
	}
	if wantMessageSubstring != "" && !strings.Contains(apiErr.Message, wantMessageSubstring) {
		t.Fatalf("Message=%q, want substring %q", apiErr.Message, wantMessageSubstring)
	}
}

func TestDecodeResponsesRequest_StringInput(t *testing.T) {
	body := `{"model":"gpt-4o","input":"hello","max_output_tokens":128}`
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))

	rc, err := DecodeResponsesRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if rc.InboundProtocol != "responses" {
		t.Fatalf("expected responses protocol, got %q", rc.InboundProtocol)
	}
	if rc.Model != "gpt-4o" || rc.MaxTokens != 128 {
		t.Fatalf("expected model/max_tokens gpt-4o/128, got %s/%d", rc.Model, rc.MaxTokens)
	}
	if len(rc.Std.Messages) != 1 || rc.Std.Messages[0].Role != "user" {
		t.Fatalf("expected one user message, got %+v", rc.Std.Messages)
	}
	var text string
	if err := json.Unmarshal(rc.Std.Messages[0].Content, &text); err != nil {
		t.Fatalf("decode content: %v", err)
	}
	if text != "hello" {
		t.Fatalf("expected hello, got %q", text)
	}
}

func TestDecodeResponsesRequest_WithInstructionsAndRichContent(t *testing.T) {
	body := `{
		"model":"gpt-4o",
		"instructions":"be concise",
		"input":[
			{"role":"developer","content":"follow policy"},
			{"role":"user","content":[
				{"type":"input_text","text":"what is this"},
				{"type":"input_image","image_url":{"url":"https://example.com/x.png","detail":"high"}}
			]}
		]
	}`
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))

	rc, err := DecodeResponsesRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Std.Messages) != 3 {
		t.Fatalf("expected 3 messages, got %d", len(rc.Std.Messages))
	}
	if rc.Std.Messages[0].Role != "system" {
		t.Fatalf("expected instructions mapped to system, got %q", rc.Std.Messages[0].Role)
	}
	if rc.Std.Messages[1].Role != "system" {
		t.Fatalf("expected developer mapped to system, got %q", rc.Std.Messages[1].Role)
	}
	if !rc.HasVision {
		t.Fatal("expected HasVision=true")
	}
}

func TestDecodeResponsesRequest_AllowsStream(t *testing.T) {
	body := `{"model":"gpt-4o","input":"hi","stream":true}`
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))

	rc, err := DecodeResponsesRequest(r)
	if err != nil {
		t.Fatalf("expected nil error, got %v", err)
	}
	if !rc.Stream || rc.Std == nil || !rc.Std.Stream {
		t.Fatalf("expected stream=true propagated, got rc=%v std=%+v", rc.Stream, rc.Std)
	}
	if string(rc.Std.StreamOptions) != `{"include_usage":true}` {
		t.Fatalf("responses_to_chat stream must request upstream usage, got stream_options=%s", rc.Std.StreamOptions)
	}
	if includeUsage, ok := rc.ModelParameters["stream_options.include_usage"].(bool); !ok || !includeUsage {
		t.Fatalf("stream_options.include_usage model parameter = %v, want true", rc.ModelParameters["stream_options.include_usage"])
	}
}

func TestDecodeResponsesRequest_MapsTextFormatAndParallelToolCalls(t *testing.T) {
	body := `{
		"model":"gpt-4o",
		"input":"hi",
		"parallel_tool_calls":false,
		"text":{"format":{"type":"json_schema","json_schema":{"name":"answer","schema":{"type":"object"}}}}
	}`
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))

	rc, err := DecodeResponsesRequest(r)
	if err != nil {
		t.Fatalf("DecodeResponsesRequest: %v", err)
	}
	if rc.Std.ParallelToolCalls == nil || *rc.Std.ParallelToolCalls {
		t.Fatalf("parallel_tool_calls=false not preserved, got %v", rc.Std.ParallelToolCalls)
	}
	var responseFormat map[string]any
	if err := json.Unmarshal(rc.Std.ResponseFormat, &responseFormat); err != nil {
		t.Fatalf("response_format unmarshal: %v raw=%s", err, rc.Std.ResponseFormat)
	}
	if responseFormat["type"] != "json_schema" {
		t.Fatalf("text.format not mapped to response_format: %+v", responseFormat)
	}
	if got := rc.RequestRequirement.ParamValues[model.RequestParamParallelToolCalls]; got != "false" {
		t.Fatalf("request requirement parallel_tool_calls=%q want false", got)
	}
	if got := rc.RequestRequirement.ParamValues[model.RequestParamResponseFormat]; got != "json_schema" {
		t.Fatalf("request requirement response_format=%q want json_schema", got)
	}
}

func TestDecodeResponsesRequest_InvalidInput(t *testing.T) {
	body := `{"model":"gpt-4o","input":{"bad":true}}`
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))

	_, err := DecodeResponsesRequest(r)
	if err != model.ErrInvalidInput {
		t.Fatalf("expected ErrInvalidInput, got %v", err)
	}
}

// M-59 sibling (2026-05-23): same json.RawMessage("null") slips past
// `len(req.Input) == 0` on /v1/responses. parseResponsesInput then
// happily Unmarshal-into-string the literal null → returns an empty
// user message and forwards it upstream — wasting quota on a silent
// client mistake. Reject at the decoder boundary instead.
func TestDecodeResponsesRequest_NullInput_Rejected(t *testing.T) {
	body := `{"model":"gpt-4o","input":null}`
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))

	_, err := DecodeResponsesRequest(r)
	if err == nil {
		t.Fatalf("expected error for input:null, got nil")
	}
	if err != model.ErrMissingInput && err != model.ErrInvalidInput {
		t.Errorf("expected ErrMissingInput or ErrInvalidInput, got %v", err)
	}
}

// PR-22AN.13 retired the X-Gateway-Responses-Mode header. The decoder
// always sets ResponsesMode=Compatible; the dispatch-side post-planner
// gate flips it to NativePassthrough when plan.ResolvedApiType is
// "openai_responses". Tests pin both: header presence is tolerated
// (warn-and-continue) by default, rejected when STRICT env is set.
func TestDecodeResponsesRequest_ModeAlwaysCompatibleByDefault(t *testing.T) {
	body := `{"model":"gpt-4o","input":"hi"}`

	t.Run("no-header-compatible", func(t *testing.T) {
		r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
		rc, err := DecodeResponsesRequest(r)
		if err != nil {
			t.Fatal(err)
		}
		if rc.ResponsesMode != model.ResponsesModeCompatible {
			t.Errorf("default mode = %q, want compatible", rc.ResponsesMode)
		}
	})

	t.Run("header-native-still-compatible-decoder-side", func(t *testing.T) {
		// PR-22AN.13: header value is ignored. Native vs Compatible is
		// decided by the planner-resolved api_type, not the header.
		// rc.ResponsesMode stays Compatible at decode time; dispatch
		// flips it post-planner if api_type=openai_responses.
		r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
		r.Header.Set("X-Gateway-Responses-Mode", "native")
		rc, err := DecodeResponsesRequest(r)
		if err != nil {
			t.Fatal(err)
		}
		if rc.ResponsesMode != model.ResponsesModeCompatible {
			t.Errorf("header value must NOT switch ResponsesMode; got %q want compatible (decoder-side)", rc.ResponsesMode)
		}
	})

	t.Run("any-header-value-tolerated-by-default", func(t *testing.T) {
		// No GATEWAY_RESPONSES_MODE_HEADER_STRICT env → header is
		// merely logged + ignored.
		r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
		r.Header.Set("X-Gateway-Responses-Mode", "anything-here")
		_, err := DecodeResponsesRequest(r)
		if err != nil {
			t.Errorf("default mode must tolerate header presence; got err=%v", err)
		}
	})
}

// Post-2026-05-26 refactor: decoder is the authoritative parser for
// /v1/responses inbound and preserves EVERY tool, including non-function
// types, via StandardTool.Raw. The "drop or not" decision moved to the
// convert layer (Chat / Anthropic / Gemini adapters filter non-function
// tools at marshal time + warn). rc.Hints.BuiltinTools records the FACT
// that the client sent these types; DroppedBuiltinTools is filled later
// by convert if-and-only-if a Compatible adapter actually filters them.
//
// This test pins the decoder side: all 4 tools retained, BuiltinTools
// records 3 non-function types, DroppedBuiltinTools left nil (decoder
// doesn't fill it).
func TestDecodeResponsesRequest_PreservesAllTools_RecordsBuiltinFact(t *testing.T) {
	body := `{
		"model":"gpt-4o",
		"input":"hi",
		"tools":[
			{"type":"function","name":"get_weather","parameters":{}},
			{"type":"web_search_preview"},
			{"type":"code_interpreter"},
			{"type":"file_search","name":"search_docs"},
			{"type":"web_search_preview"}
		]
	}`
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	rc, err := DecodeResponsesRequest(r)
	if err != nil {
		t.Fatal(err)
	}

	// std.Tools preserves ALL 5 tools (function + non-function, including
	// the duplicate web_search_preview — convert layer is responsible for
	// any de-duplication if its target wire protocol cares).
	if got := len(rc.Std.Tools); got != 5 {
		t.Fatalf("expected all 5 tools retained, got %d: %+v", got, rc.Std.Tools)
	}
	// Function tool: structurally decoded.
	if !rc.Std.Tools[0].IsFunction() || rc.Std.Tools[0].Function.Name != "get_weather" {
		t.Errorf("expected get_weather as IsFunction tool at index 0, got %+v", rc.Std.Tools[0])
	}
	// Non-function tool: Raw populated with the original wire JSON.
	if rc.Std.Tools[1].Type != "web_search_preview" || len(rc.Std.Tools[1].Raw) == 0 {
		t.Errorf("expected web_search_preview with non-empty Raw, got %+v", rc.Std.Tools[1])
	}
	if rc.Std.Tools[1].IsFunction() {
		t.Errorf("web_search_preview must report !IsFunction(), got true")
	}

	// hints.BuiltinTools: dedup'd, first-seen, ONLY non-function types.
	got := rc.Hints.BuiltinTools
	want := []string{"web_search_preview", "code_interpreter", "file_search"}
	if len(got) != len(want) {
		t.Fatalf("BuiltinTools len: got %d %v, want %d %v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("BuiltinTools[%d]: got %q, want %q", i, got[i], want[i])
		}
	}

	// DroppedBuiltinTools MUST stay nil at decoder layer — decoder is not
	// allowed to predict which routing path will be picked.
	if rc.Hints.DroppedBuiltinTools != nil {
		t.Errorf("decoder must NOT pre-fill DroppedBuiltinTools, got %v", rc.Hints.DroppedBuiltinTools)
	}
}

// 反面: 全部 function 工具时, BuiltinTools 应为 nil 而不是空 slice
// (零值即 nil, 让 RequestEvent JSON marshal 时直接 omitempty)。
func TestDecodeResponsesRequest_AllFunctionTools_NoHintsEntry(t *testing.T) {
	body := `{"model":"gpt-4o","input":"hi","tools":[{"type":"function","name":"t1","parameters":{}}]}`
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	rc, err := DecodeResponsesRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if rc.Hints.BuiltinTools != nil {
		t.Errorf("expected nil BuiltinTools when no built-ins, got %v", rc.Hints.BuiltinTools)
	}
	if rc.Hints.DroppedBuiltinTools != nil {
		t.Errorf("expected nil DroppedBuiltinTools when nothing dropped, got %v", rc.Hints.DroppedBuiltinTools)
	}
}

func TestParseAllResponsesTools_StandardFunctionToolIsNotBuiltin(t *testing.T) {
	raw := []json.RawMessage{
		json.RawMessage(`{"type":"function","name":"lookup_order","description":"Lookup an order","parameters":{"type":"object","properties":{"order_id":{"type":"string"}},"required":["order_id"]}}`),
	}

	tools, builtinToolTypes, err := parseAllResponsesTools(raw)
	if err != nil {
		t.Fatalf("parseAllResponsesTools returned error: %v", err)
	}
	if len(tools) != 1 {
		t.Fatalf("tools len: got %d want 1: %+v", len(tools), tools)
	}
	if !tools[0].IsFunction() {
		t.Fatalf("standard Responses function tool must decode as function, got %+v", tools[0])
	}
	if tools[0].Function.Name != "lookup_order" {
		t.Fatalf("function name: got %q want lookup_order", tools[0].Function.Name)
	}
	if len(tools[0].Raw) != 0 {
		t.Fatalf("function tool must not be preserved as builtin Raw payload, got Raw=%s", tools[0].Raw)
	}
	if builtinToolTypes != nil {
		t.Fatalf("standard Responses function tool must not be reported in BuiltinTools, got %v", builtinToolTypes)
	}
}

func TestDecodeResponsesRequest_HeaderStrictMode_Rejects(t *testing.T) {
	t.Setenv("GATEWAY_RESPONSES_MODE_HEADER_STRICT", "true")
	body := `{"model":"gpt-4o","input":"hi"}`
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	r.Header.Set("X-Gateway-Responses-Mode", "native")
	_, err := DecodeResponsesRequest(r)
	if err == nil {
		t.Fatal("strict mode must reject the legacy header")
	}
	if err != model.ErrResponsesModeHeaderRetired {
		t.Errorf("err: got %v want ErrResponsesModeHeaderRetired", err)
	}
}

func TestDecodeResponsesRequest_HeaderAbsent_NoRejectionInStrictMode(t *testing.T) {
	// Strict mode only rejects the header when it's present. Absence
	// is the happy path under both default and strict policies.
	t.Setenv("GATEWAY_RESPONSES_MODE_HEADER_STRICT", "true")
	body := `{"model":"gpt-4o","input":"hi"}`
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	if _, err := DecodeResponsesRequest(r); err != nil {
		t.Errorf("strict mode + no header must succeed; got %v", err)
	}
}
