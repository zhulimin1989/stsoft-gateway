package ingress

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func makeRequest(body string) *http.Request {
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func TestDecodeCompletionRequest_AssistantToolCallsEmptyArrayContentNormalizedToNull(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"weather in Beijing?"},{"role":"assistant","content":[],"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Beijing\"}"}}]},{"role":"tool","tool_call_id":"call_1","content":"Sunny 25C"}],"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("expected assistant tool_call content:[] to pass, got %v", err)
	}
	if len(rc.Std.Messages) != 3 {
		t.Fatalf("messages len = %d, want 3", len(rc.Std.Messages))
	}
	assertRawContentNullEquivalent(t, rc.Std.Messages[1].Content)
	assertRawBodyMessageContent(t, rc.RawBody, 1, "null")
}

func TestDecodeCompletionRequest_EmptyArrayContentRoleBoundaries(t *testing.T) {
	t.Run("user content empty array still rejected", func(t *testing.T) {
		_, err := DecodeCompletionRequest(makeRequest(`{"model":"gpt-4o","messages":[{"role":"user","content":[]}]}`))
		if err == nil {
			t.Fatal("expected user content:[] to be rejected")
		}
		if !strings.Contains(err.Error(), "content array must be non-empty") {
			t.Fatalf("expected empty array rejection, got %v", err)
		}
	})

	t.Run("tool content empty array normalized", func(t *testing.T) {
		body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_x","type":"function","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_x","content":[]}]}`
		rc, err := DecodeCompletionRequest(makeRequest(body))
		if err != nil {
			t.Fatalf("expected tool content:[] to pass, got %v", err)
		}
		assertRawContentNullEquivalent(t, rc.Std.Messages[2].Content)
		assertRawBodyMessageContent(t, rc.RawBody, 2, "null")
	})
}

// B-09 (2026-05-23 P-68) + B-10 (P-59): role enum + content shape strictness.
//
// Real OpenAI rejects messages where:
//   - role is not in [system, user, assistant, tool, developer]
//   - user/system content is null / number / empty array
//   - tool role appears without a prior assistant.tool_calls
//
// Previously gateway accepted ALL these (loose decoder), forwarded upstream,
// upstream behavior was unpredictable. Lock the validation at ingress.
func TestDecodeCompletionRequest_MessageValidation(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantPass bool
	}{
		// role enum
		{"unknown role wizard", `{"model":"gpt-4o","messages":[{"role":"wizard","content":"hi"}]}`, false},
		// content shape — user role
		{"user content null", `{"model":"gpt-4o","messages":[{"role":"user","content":null}]}`, false},
		{"user content number", `{"model":"gpt-4o","messages":[{"role":"user","content":42}]}`, false},
		{"user content empty array", `{"model":"gpt-4o","messages":[{"role":"user","content":[]}]}`, false},
		// content shape — system role
		{"system content null", `{"model":"gpt-4o","messages":[{"role":"system","content":null},{"role":"user","content":"hi"}]}`, false},
		// assistant + tool_calls + null content is legal
		{"assistant null content with tool_calls", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"x","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"x","content":"result"}]}`, true},
		// parallel tool calls produce multiple consecutive tool messages.
		{"parallel tool results", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_a","type":"function","function":{"name":"a","arguments":"{}"}},{"id":"call_b","type":"function","function":{"name":"b","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_a","content":"ra"},{"role":"tool","tool_call_id":"call_b","content":"rb"},{"role":"user","content":"continue"}]}`, true},
		// orphan tool messages are invalid OpenAI wire shape.
		{"orphan tool message as search context", `{"model":"gpt-4o","messages":[{"role":"tool","tool_call_id":"x","content":"r"},{"role":"user","content":"hi"}]}`, false},
		{"tool result unknown id", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_a","type":"function","function":{"name":"a","arguments":"{}"}},{"id":"call_b","type":"function","function":{"name":"b","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_a","content":"ra"},{"role":"tool","tool_call_id":"call_z","content":"rz"}]}`, false},
		{"tool result missing id", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_a","type":"function","function":{"name":"a","arguments":"{}"}}]},{"role":"tool","content":"ra"}]}`, false},
		{"user before pending tool result", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_a","type":"function","function":{"name":"a","arguments":"{}"}},{"id":"call_b","type":"function","function":{"name":"b","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_a","content":"ra"},{"role":"user","content":"continue"}]}`, false},
		{"duplicate assistant tool call id", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_a","type":"function","function":{"name":"a","arguments":"{}"}},{"id":"call_a","type":"function","function":{"name":"b","arguments":"{}"}}]}]}`, false},
		// only system, no user/assistant
		{"only system no user", `{"model":"gpt-4o","messages":[{"role":"system","content":"hi"}]}`, false},
		// valid baseline — must still pass
		{"valid simple", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`, true},
		{"valid system+user", `{"model":"gpt-4o","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"hi"}]}`, true},
		{"valid multi-turn", `{"model":"gpt-4o","messages":[{"role":"user","content":"a"},{"role":"assistant","content":"b"},{"role":"user","content":"c"}]}`, true},
		// developer role (gpt-5 era)
		{"valid developer role", `{"model":"gpt-4o","messages":[{"role":"developer","content":"strict"},{"role":"user","content":"hi"}]}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeCompletionRequest(makeRequest(tc.body))
			if tc.wantPass && err != nil {
				t.Errorf("expected accept, got %v", err)
			}
			if !tc.wantPass && err == nil {
				t.Errorf("expected rejection for %s", tc.body)
			}
		})
	}
}

func TestDecodeCompletionRequest_OrphanToolRejectedByDefault(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"tool","tool_call_id":"call_x","content":"result"}]}`
	_, err := DecodeCompletionRequest(makeRequest(body))
	if err == nil {
		t.Fatal("expected orphan tool message to be rejected")
	}
	assertInvalidToolLoopError(t, err, "messages[0]", "tool message must follow an assistant message with tool_calls")
}

func TestDecodeCompletionRequest_ValidToolLoopStillAllowed(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_x","type":"function","function":{"name":"get_weather","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_x","content":"sunny"}]}`
	if _, err := DecodeCompletionRequest(makeRequest(body)); err != nil {
		t.Fatalf("expected valid tool loop to pass, got %v", err)
	}
}

func TestDecodeCompletionRequest_MultipleToolResultsAllowed(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_a","type":"function","function":{"name":"a","arguments":"{}"}},{"id":"call_b","type":"function","function":{"name":"b","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_a","content":"result a"},{"role":"tool","tool_call_id":"call_b","content":"result b"}]}`
	if _, err := DecodeCompletionRequest(makeRequest(body)); err != nil {
		t.Fatalf("expected multiple tool results to pass, got %v", err)
	}
}

func TestDecodeCompletionRequest_PendingToolCallsRejectNonToolMessage(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_a","type":"function","function":{"name":"a","arguments":"{}"}},{"id":"call_b","type":"function","function":{"name":"b","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_a","content":"result a"},{"role":"assistant","content":"still waiting"}]}`
	_, err := DecodeCompletionRequest(makeRequest(body))
	if err == nil {
		t.Fatal("expected pending tool_calls to reject an interleaved non-tool message")
	}
	assertInvalidToolLoopError(t, err, "messages[3]", "non-tool message cannot appear before all pending tool_calls have tool results")
}

func TestDecodeCompletionRequest_DuplicateToolResultRejected(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_a","type":"function","function":{"name":"a","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_a","content":"result a"},{"role":"tool","tool_call_id":"call_a","content":"result a again"}]}`
	_, err := DecodeCompletionRequest(makeRequest(body))
	if err == nil {
		t.Fatal("expected duplicate tool result to be rejected")
	}
	assertInvalidToolLoopError(t, err, "messages[3].tool_call_id", `tool_call_id "call_a"`)
}

func assertInvalidToolLoopError(t *testing.T, err error, wantParam, wantMessage string) {
	t.Helper()

	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *model.APIError, got %T", err)
	}
	if apiErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("HTTPStatus = %d, want %d", apiErr.HTTPStatus, http.StatusBadRequest)
	}
	if apiErr.Type != "invalid_request_error" {
		t.Fatalf("Type = %q, want invalid_request_error", apiErr.Type)
	}
	if apiErr.Code != "invalid_param" {
		t.Fatalf("Code = %q, want invalid_param", apiErr.Code)
	}
	if apiErr.Param != wantParam {
		t.Fatalf("Param = %q, want %q", apiErr.Param, wantParam)
	}
	if !strings.Contains(apiErr.Message, wantMessage) {
		t.Fatalf("Message = %q, want substring %q", apiErr.Message, wantMessage)
	}
}

func assertRawContentNullEquivalent(t *testing.T, raw json.RawMessage) {
	t.Helper()

	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return
	}
	t.Fatalf("content = %s, want null-equivalent", raw)
}

func assertRawBodyMessageContent(t *testing.T, rawBody []byte, messageIndex int, want string) {
	t.Helper()

	var body struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil {
		t.Fatalf("normalized raw body is not JSON: %v\nbody=%s", err, rawBody)
	}
	if len(body.Messages) <= messageIndex {
		t.Fatalf("raw body messages len = %d, want index %d", len(body.Messages), messageIndex)
	}
	got := strings.TrimSpace(string(body.Messages[messageIndex].Content))
	if got != want {
		t.Fatalf("raw body messages[%d].content = %s, want %s\nbody=%s", messageIndex, got, want, rawBody)
	}
}

func TestDecodeCompletionRequest_AnthropicSpecificContentRejectedByDefault(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantPass bool
	}{
		{
			name:     "anthropic tool_result block",
			body:     `{"model":"kimi-k2.6","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_abc","content":"sunny"}]}]}`,
			wantPass: false,
		},
		{
			name:     "anthropic tool_use block",
			body:     `{"model":"kimi-k2.6","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"toolu_abc","name":"get_weather","input":{"city":"SF"}}]}]}`,
			wantPass: false,
		},
		{
			name:     "anthropic image source block",
			body:     `{"model":"kimi-k2.6","messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]}]}`,
			wantPass: false,
		},
		{
			name:     "openai image_url part",
			body:     `{"model":"kimi-k2.6","messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]}]}`,
			wantPass: true,
		},
		{
			name:     "openai text part",
			body:     `{"model":"kimi-k2.6","messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`,
			wantPass: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeCompletionRequest(makeRequest(tc.body))
			if tc.wantPass && err != nil {
				t.Fatalf("expected accept, got %v", err)
			}
			if !tc.wantPass {
				if err == nil {
					t.Fatalf("expected rejection")
				}
				if !strings.Contains(err.Error(), "cross_protocol_content_not_allowed") {
					t.Fatalf("expected cross_protocol_content_not_allowed, got %v", err)
				}
			}
		})
	}
}

// B-08 (2026-05-23 P-75): type mismatch on any decoder-typed field must
// surface as `400 invalid_type` with a specific param name, NOT the
// catch-all "Request body is not valid JSON". The body IS valid JSON;
// only the field value type doesn't match the expected type.
func TestDecodeCompletionRequest_TypeMismatch_FieldSpecificError(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantPart string // substring expected in either error.Param or error.Message
	}{
		{"temperature=string", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"temperature":"0.7"}`, "temperature"},
		{"seed=string", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"seed":"42"}`, "seed"},
		{"user=number", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"user":42}`, "user"},
		{"top_p=string", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"top_p":"0.5"}`, "top_p"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeCompletionRequest(makeRequest(tc.body))
			if err == nil {
				t.Fatalf("expected rejection for %s", tc.body)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.wantPart) {
				t.Errorf("expected error to mention %q; got: %s", tc.wantPart, msg)
			}
			// Critical: must NOT regress to the catch-all message
			if strings.Contains(msg, "Request body is not valid JSON") {
				t.Errorf("must NOT regress to generic invalid_request_body for type mismatch; got: %s", msg)
			}
		})
	}
}

// B-05 (P-73): stop field accepts scalar string and ≤4-element array.
func TestDecodeCompletionRequest_StopField_AcceptsStringAndArray(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantStop []string
	}{
		{"scalar string", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stop":"END"}`, []string{"END"}},
		{"array of 4", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stop":["a","b","c","d"]}`, []string{"a", "b", "c", "d"}},
		{"null", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stop":null}`, nil},
		{"empty string", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stop":""}`, nil},
		{"absent", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc, err := DecodeCompletionRequest(makeRequest(tc.body))
			if err != nil {
				t.Fatalf("expected accept, got %v", err)
			}
			got := []string(rc.Std.Stop)
			if len(got) != len(tc.wantStop) {
				t.Fatalf("stop length: got %v, want %v", got, tc.wantStop)
			}
			for i := range tc.wantStop {
				if got[i] != tc.wantStop[i] {
					t.Errorf("stop[%d]: got %q, want %q", i, got[i], tc.wantStop[i])
				}
			}
		})
	}
}

// B-14 (P-73): stop array cap=4 enforced; B-05: non-string / non-array stop rejected.
func TestDecodeCompletionRequest_StopField_RejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"over cap 5", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stop":["a","b","c","d","e"]}`},
		{"number", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stop":42}`},
		{"object", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stop":{"x":1}}`},
		{"mixed-type array", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stop":["a",42]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeCompletionRequest(makeRequest(tc.body))
			if err == nil {
				t.Fatalf("expected rejection for %s", tc.body)
			}
		})
	}
}

// B-11 (P-62): function tools must declare type=function + non-empty
// function.name. Known non-function tools are preserved as Raw for
// capability-aware routing instead of being rejected as malformed functions.
func TestDecodeCompletionRequest_ToolsShapeValidation(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantPass bool
	}{
		{"valid function tool", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{"type":"object"}}}]}`, true},
		{"valid web search tool", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search_preview","search_context_size":"low"}]}`, true},
		{"valid mcp tool", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"mcp","server_label":"docs","server_url":"https://example.com/mcp"}]}`, true},
		{"empty tools array", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"tools":[]}`, true},
		{"tool no type", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"tools":[{"function":{"name":"f"}}]}`, false},
		{"tool unknown type", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"wizard","function":{"name":"f"}}]}`, false},
		{"tool missing function name", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{}}]}`, false},
		{"tool empty function name", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":""}}]}`, false},
		{"tool parameters as string", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":"not-an-object"}}]}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeCompletionRequest(makeRequest(tc.body))
			if tc.wantPass && err != nil {
				t.Errorf("expected accept, got %v", err)
			}
			if !tc.wantPass && err == nil {
				t.Errorf("expected rejection for %s", tc.body)
			}
		})
	}
}

func TestDecodeCompletionRequest_NonFunctionToolPreservedRaw(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search_preview","search_context_size":"low"}]}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("expected accept, got %v", err)
	}
	if len(rc.Std.Tools) != 1 {
		t.Fatalf("tools len = %d, want 1", len(rc.Std.Tools))
	}
	tool := rc.Std.Tools[0]
	if tool.Type != "web_search_preview" || tool.IsFunction() || len(tool.Raw) == 0 {
		t.Fatalf("non-function tool not preserved as Raw: %+v", tool)
	}
	if got := rc.Hints.BuiltinTools; len(got) != 1 || got[0] != "web_search_preview" {
		t.Fatalf("BuiltinTools = %v, want [web_search_preview]", got)
	}
}

// B-06 (P-62): tool_choice="required" + no tools → 400; tool_choice with
// function name not in tools → 400; unknown enum → 400.
func TestDecodeCompletionRequest_ToolChoiceValidation(t *testing.T) {
	withTool := func(extra string) string {
		return `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f","parameters":{}}}],` + extra + `}`
	}
	noTools := func(extra string) string {
		return `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],` + extra + `}`
	}
	cases := []struct {
		name     string
		body     string
		wantPass bool
	}{
		{"none + no tools", noTools(`"tool_choice":"none"`), true},
		{"auto + no tools", noTools(`"tool_choice":"auto"`), true},
		{"required + tools", withTool(`"tool_choice":"required"`), true},
		{"required + no tools", noTools(`"tool_choice":"required"`), false},
		{"unknown string", withTool(`"tool_choice":"banana"`), false},
		{"object with valid name", withTool(`"tool_choice":{"type":"function","function":{"name":"f"}}`), true},
		{"object auto alias", withTool(`"tool_choice":{"type":"auto"}`), true},
		{"object required alias", withTool(`"tool_choice":{"type":"required"}`), true},
		{"object with unknown name", withTool(`"tool_choice":{"type":"function","function":{"name":"nonexistent"}}`), false},
		{"object missing name", withTool(`"tool_choice":{"type":"function","function":{}}`), false},
		{"object wrong type", withTool(`"tool_choice":{"type":"wizard","function":{"name":"f"}}`), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeCompletionRequest(makeRequest(tc.body))
			if tc.wantPass && err != nil {
				t.Errorf("expected accept, got %v", err)
			}
			if !tc.wantPass && err == nil {
				t.Errorf("expected rejection for %s", tc.body)
			}
		})
	}
}

func TestDecode_ValidRequest(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Model != "gpt-4o" {
		t.Errorf("expected model gpt-4o, got %s", rc.Model)
	}
	if rc.Std == nil {
		t.Fatal("expected Std to be populated")
	}
	if rc.Std.Model != "gpt-4o" {
		t.Errorf("expected Std.Model=gpt-4o, got %s", rc.Std.Model)
	}
	if len(rc.Std.Messages) != 1 {
		t.Errorf("expected 1 message, got %d", len(rc.Std.Messages))
	}
}

// G4 P1 (design/G4-wire-purity-migration.md §1.1): both zhipu URLs stamp
// InboundProtocol "openai" — the client speaks the openai chat_completions
// dialect on these paths; the endpoint identity stays observable through
// CallType + EndpointApiType, which must NOT change. This test deliberately
// replaced the pre-G4 lock (InboundProtocol=glm/glm_coding): the old stamps
// are the vendor-as-protocol pollution G4 removes, and configsync load
// normalization rewrites the matching accepts rows in the same release.
func TestZhipuDecoders_StampOpenAIInboundProtocol(t *testing.T) {
	cases := []struct {
		name            string
		path            string
		decode          func(*http.Request, int) (*model.RequestContext, error)
		wantCallType    string
		wantEndpointAPI string
	}{
		{
			name:            "std_glm_url",
			path:            "/api/paas/v4/chat/completions",
			decode:          zhipuChatDecoder{}.Decode,
			wantCallType:    "zhipu_chat",
			wantEndpointAPI: "glm",
		},
		{
			name:            "coding_url",
			path:            "/api/coding/paas/v4/chat/completions",
			decode:          zhipuCodingChatDecoder{}.Decode,
			wantCallType:    "zhipu_coding_chat",
			wantEndpointAPI: "glm_coding",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"model":"glm-4","messages":[{"role":"user","content":"hi"}]}`
			r := httptest.NewRequest("POST", tc.path, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")

			rc, err := tc.decode(r, 30000)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if rc.InboundProtocol != "openai" {
				t.Fatalf("expected InboundProtocol=openai, got %q", rc.InboundProtocol)
			}
			if rc.CallType != tc.wantCallType {
				t.Fatalf("expected CallType=%s, got %q", tc.wantCallType, rc.CallType)
			}
		})
	}
	// EndpointApiType continuity is locked by
	// TestDecoderRegistry_EndpointApiTypeMapping (endpoint_api_type_test.go).
}

func TestDecode_WithStream(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stream":true}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !rc.Stream {
		t.Error("expected stream=true")
	}
	if !rc.Std.Stream {
		t.Error("expected Std.Stream=true")
	}
}

func TestDecode_WithStreamOptions(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true}}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(rc.Std.StreamOptions) != `{"include_usage":true}` {
		t.Fatalf("expected stream_options to be preserved, got %s", rc.Std.StreamOptions)
	}
	if rc.ModelParameters == nil {
		t.Fatal("expected ModelParameters to be populated")
	}
	if includeUsage, ok := rc.ModelParameters["stream_options.include_usage"].(bool); !ok || !includeUsage {
		t.Fatalf("expected stream_options.include_usage=true, got %+v", rc.ModelParameters)
	}
}

// TestRegression_B12_StreamOptionsNonBoolPassesThrough is an explicitly-named
// regression test for the B-12 case (stream_options.include_usage type).
//
// IMPORTANT — this test locks CURRENT behavior, which DIFFERS from the
// audit doc's expectation. The audit (docs/2026-05-24-test-coverage-gap-audit.md
// §6) claimed B-12 was "indirectly covered via B-08 TypeMismatch" and would
// return 400 for non-bool include_usage. Probing the decoder at
// decoder.go:546-553 shows it actually uses a silent
// `json.Unmarshal(...) == nil && include_usage != nil` guard:
//   - non-bool include_usage → json.Unmarshal fails into `IncludeUsage=nil`
//     → ModelParameters NOT populated; outer stream_options bytes are
//     preserved and forwarded upstream verbatim.
//   - non-object stream_options (string/array/null) → same outcome.
//
// This means the gateway forwards the malformed stream_options to upstream,
// which then rejects it. This is at-odds with OpenAI's spec (include_usage
// must be a bool) but per user decision 2026-05-24 we lock the current
// pass-through behavior here as the explicit B-12 regression marker, with
// the spec-compliance gap left as a follow-up (NOT in this audit's scope).
func TestRegression_B12_StreamOptionsNonBoolPassesThrough(t *testing.T) {
	cases := []struct {
		name string
		body string
		// wantStreamOptionsBytes is the raw JSON the decoder must preserve
		// verbatim in rc.Std.StreamOptions so it can be forwarded upstream.
		wantStreamOptionsBytes string
	}{
		{
			name:                   "include_usage=string",
			body:                   `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":"yes"}}`,
			wantStreamOptionsBytes: `{"include_usage":"yes"}`,
		},
		{
			name:                   "include_usage=number",
			body:                   `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":1}}`,
			wantStreamOptionsBytes: `{"include_usage":1}`,
		},
		{
			name:                   "stream_options=string_not_object",
			body:                   `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":"not_an_object"}`,
			wantStreamOptionsBytes: `"not_an_object"`,
		},
		{
			name:                   "stream_options=array",
			body:                   `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":["arr"]}`,
			wantStreamOptionsBytes: `["arr"]`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc, err := DecodeCompletionRequest(makeRequest(tc.body))
			if err != nil {
				t.Fatalf("B-12: decoder must NOT 400 on non-bool include_usage (current pass-through contract): %v", err)
			}
			// Outer stream_options bytes are preserved verbatim — this is
			// what gets forwarded upstream for OpenAI/etc. to validate.
			if string(rc.Std.StreamOptions) != tc.wantStreamOptionsBytes {
				t.Fatalf("B-12: stream_options not preserved verbatim\n got: %s\nwant: %s", rc.Std.StreamOptions, tc.wantStreamOptionsBytes)
			}
			// ModelParameters MUST NOT carry a synthesized include_usage —
			// the gateway has no business inventing a bool when the input
			// wasn't a bool.
			if v, present := rc.ModelParameters["stream_options.include_usage"]; present {
				t.Fatalf("B-12: ModelParameters must not synthesize include_usage from non-bool input, got %v (%T)", v, v)
			}
		})
	}
}

func TestDecode_WithMaxTokens(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"max_tokens":100}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.MaxTokens != 100 {
		t.Errorf("expected max_tokens=100, got %d", rc.MaxTokens)
	}
}

func TestDecode_WithTemperature(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"temperature":0.5}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Std.Temperature == nil || *rc.Std.Temperature != 0.5 {
		t.Error("expected temperature=0.5")
	}
}

func TestDecode_InvalidJSON(t *testing.T) {
	_, err := DecodeCompletionRequest(makeRequest("{invalid"))
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestDecode_MissingModel(t *testing.T) {
	_, err := DecodeCompletionRequest(makeRequest(`{"messages":[{"role":"user","content":"hi"}]}`))
	if err == nil {
		t.Fatal("expected error for missing model")
	}
}

func TestDecode_MissingMessages(t *testing.T) {
	_, err := DecodeCompletionRequest(makeRequest(`{"model":"gpt-4o"}`))
	if err == nil {
		t.Fatal("expected error for missing messages")
	}
}

func TestDecode_EmptyMessages(t *testing.T) {
	_, err := DecodeCompletionRequest(makeRequest(`{"model":"gpt-4o","messages":[]}`))
	if err == nil {
		t.Fatal("expected error for empty messages")
	}
}

func TestDecode_BodySize(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.BodySize != len(body) {
		t.Errorf("expected BodySize=%d, got %d", len(body), rc.BodySize)
	}
}

func TestDecode_UsesContextRequestID(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	r := makeRequest(body)

	handler := RequestIDMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc, err := DecodeCompletionRequest(r)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		middlewareID := GetRequestID(r)
		if rc.RequestID != middlewareID {
			t.Errorf("expected rc.RequestID=%s, got %s", middlewareID, rc.RequestID)
		}
	}))

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
}

func TestDecode_PreservesToolCalls(t *testing.T) {
	body := `{
		"model":"gpt-4o",
		"messages":[{"role":"user","content":"hi"}],
		"tools":[{"type":"function","function":{"name":"get_weather","description":"Get weather"}}]
	}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rc.Std.Tools) != 1 {
		t.Errorf("expected 1 tool, got %d", len(rc.Std.Tools))
	}
	if rc.Std.Tools[0].Function.Name != "get_weather" {
		t.Errorf("expected get_weather, got %s", rc.Std.Tools[0].Function.Name)
	}
}

// Task 2 tests — ingress extraction of client context and request properties.

func makeRequestWithHeaders(body string, headers map[string]string) *http.Request {
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return r
}

func TestDecode_PopulatesClientIP(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	r := makeRequestWithHeaders(body, nil)
	r.RemoteAddr = "203.0.113.5:54321"
	rc, err := DecodeCompletionRequest(r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.ClientIP != "203.0.113.5" {
		t.Errorf("expected ClientIP=203.0.113.5, got %q", rc.ClientIP)
	}
}

func TestDecode_PopulatesUserAgent(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	r := makeRequestWithHeaders(body, map[string]string{"User-Agent": "openai-python/1.35.0"})
	rc, err := DecodeCompletionRequest(r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.UserAgent != "openai-python/1.35.0" {
		t.Errorf("expected UserAgent=openai-python/1.35.0, got %q", rc.UserAgent)
	}
}

func TestDecode_PopulatesAPIPath(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	r := makeRequestWithHeaders(body, nil)
	rc, err := DecodeCompletionRequest(r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.APIPath != "/v1/chat/completions" {
		t.Errorf("expected APIPath=/v1/chat/completions, got %q", rc.APIPath)
	}
}

func TestDecode_PopulatesAppNameAndSessionID(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	r := makeRequestWithHeaders(body, map[string]string{
		"X-App-Name":   "billing-service",
		"X-Session-ID": "sess-abc123",
	})
	rc, err := DecodeCompletionRequest(r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.AppName != "billing-service" {
		t.Errorf("expected AppName=billing-service, got %q", rc.AppName)
	}
	if rc.SessionID != "sess-abc123" {
		t.Errorf("expected SessionID=sess-abc123, got %q", rc.SessionID)
	}
}

func TestDecode_PopulatesCanonicalClientRequestID(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	r := makeRequestWithHeaders(body, map[string]string{
		"Request-ID": "req-legacy-1",
	})
	rc, err := DecodeCompletionRequest(r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.ClientRequestID != "req-legacy-1" {
		t.Fatalf("expected canonical client request id req-legacy-1, got %q", rc.ClientRequestID)
	}
}

func TestDecode_PopulatesCallType_Chat(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.CallType != "chat" {
		t.Errorf("expected CallType=chat, got %q", rc.CallType)
	}
}

func TestDecode_PopulatesEndUser(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"user":"alice@example.com"}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.EndUser != "alice@example.com" {
		t.Errorf("expected EndUser=alice@example.com, got %q", rc.EndUser)
	}
}

func TestDecode_PopulatesMessageCount(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"system","content":"You are helpful"},{"role":"user","content":"hi"}]}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.MessageCount != 2 {
		t.Errorf("expected MessageCount=2, got %d", rc.MessageCount)
	}
}

func TestDecode_PopulatesHasToolCalls(t *testing.T) {
	body := `{
		"model":"gpt-4o",
		"messages":[{"role":"user","content":"what is the weather?"}],
		"tools":[{"type":"function","function":{"name":"get_weather","description":"Get weather"}}]
	}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !rc.HasToolCalls {
		t.Error("expected HasToolCalls=true when tools provided")
	}
}

func TestDecode_PopulatesModelParameters(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"temperature":0.8,"max_tokens":500}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.ModelParameters == nil {
		t.Fatal("expected ModelParameters to be non-nil")
	}
	if rc.ModelParameters["temperature"] != 0.8 {
		t.Errorf("expected temperature=0.8, got %v", rc.ModelParameters["temperature"])
	}
	if rc.ModelParameters["max_tokens"] != 500 {
		t.Errorf("expected max_tokens=500, got %v", rc.ModelParameters["max_tokens"])
	}
}

func TestDecode_PopulatesMetadataAndTags(t *testing.T) {
	body := `{
		"model":"gpt-4o",
		"messages":[{"role":"user","content":"hi"}],
		"metadata":{"env":"prod","team":"billing"},
		"tags":["priority:high","billing:team-a"]
	}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Metadata["env"] != "prod" {
		t.Errorf("expected metadata.env=prod, got %q", rc.Metadata["env"])
	}
	if len(rc.Tags) != 2 || rc.Tags[0] != "priority:high" {
		t.Errorf("expected 2 tags starting with priority:high, got %v", rc.Tags)
	}
}

func TestDecode_HasVision_ImageURL(t *testing.T) {
	body := `{
		"model":"gpt-4o",
		"messages":[{
			"role":"user",
			"content":[{"type":"image_url","image_url":{"url":"https://example.com/img.png"}},{"type":"text","text":"describe"}]
		}]
	}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !rc.HasVision {
		t.Error("expected HasVision=true when image_url in content")
	}
}

func TestDecode_HasVision_False_TextOnly(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"just text"}]}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.HasVision {
		t.Error("expected HasVision=false for text-only messages")
	}
}

func TestDecode_XForwardedFor_RealIP(t *testing.T) {
	SetTrustedProxies(nil)
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	r := makeRequestWithHeaders(body, map[string]string{
		"X-Forwarded-For": "10.0.0.1, 172.16.0.1",
	})
	r.RemoteAddr = "192.168.1.1:1234"
	rc, err := DecodeCompletionRequest(r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// No trusted proxies configured → RealIP returns RemoteAddr
	if rc.ClientIP != "192.168.1.1" {
		t.Errorf("expected 192.168.1.1 from RemoteAddr (no trusted proxies), got %q", rc.ClientIP)
	}
}

func TestDecode_XForwardedFor_UsesTrustedProxyConfig(t *testing.T) {
	SetTrustedProxies([]string{"192.168.1.1/32", "172.16.0.1/32"})
	defer SetTrustedProxies(nil)

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	r := makeRequestWithHeaders(body, map[string]string{
		"X-Forwarded-For": "203.0.113.9, 172.16.0.1",
	})
	r.RemoteAddr = "192.168.1.1:1234"
	rc, err := DecodeCompletionRequest(r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.ClientIP != "203.0.113.9" {
		t.Fatalf("expected real client ip from trusted proxy chain, got %q", rc.ClientIP)
	}
}

func TestDecode_XForwardedFor_IgnoresSpoofedHeaderFromUntrustedRemote(t *testing.T) {
	SetTrustedProxies([]string{"10.0.0.1/32"})
	defer SetTrustedProxies(nil)

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	r := makeRequestWithHeaders(body, map[string]string{
		"X-Forwarded-For": "203.0.113.9, 10.0.0.1",
	})
	r.RemoteAddr = "198.51.100.7:1234"
	rc, err := DecodeCompletionRequest(r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.ClientIP != "198.51.100.7" {
		t.Fatalf("expected untrusted remote addr to win over spoofed XFF, got %q", rc.ClientIP)
	}
}

func TestParseTrustedProxies_SupportsPlainIPs(t *testing.T) {
	nets := ParseTrustedProxies([]string{"10.0.0.1", "2001:db8::1"})
	if len(nets) != 2 {
		t.Fatalf("expected 2 trusted proxy CIDRs, got %d", len(nets))
	}
	if !nets[0].Contains(net.ParseIP("10.0.0.1")) {
		t.Fatal("expected ipv4 plain IP to normalize to /32")
	}
	if !nets[1].Contains(net.ParseIP("2001:db8::1")) {
		t.Fatal("expected ipv6 plain IP to normalize to /128")
	}
}

// task #94: 客户端发 max_completion_tokens（OpenAI o1/o3 系列必需）应被识别并归一到 MaxTokens
func TestDecode_MaxCompletionTokens_RecognizedAndNormalized(t *testing.T) {
	body := `{"model":"o1-preview","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":2048}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.MaxTokens != 2048 {
		t.Errorf("expected MaxTokens=2048 from max_completion_tokens, got %d", rc.MaxTokens)
	}
	if rc.Std == nil {
		t.Fatal("expected Std attached to context")
	}
	if rc.Std.MaxCompletionTokens != 0 {
		t.Errorf("expected MaxCompletionTokens cleared after normalize, got %d", rc.Std.MaxCompletionTokens)
	}
	if rc.Std.MaxTokens != 2048 {
		t.Errorf("expected Std.MaxTokens=2048, got %d", rc.Std.MaxTokens)
	}
}

// task #94: 客户端同时发两个字段时，max_completion_tokens 优先（覆盖 max_tokens）
func TestDecode_MaxCompletionTokens_OverridesMaxTokens(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"max_tokens":500,"max_completion_tokens":4096}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.MaxTokens != 4096 {
		t.Errorf("max_completion_tokens should win, got MaxTokens=%d (want 4096)", rc.MaxTokens)
	}
}

// task #94: 仅发 max_tokens（老客户端 / 老模型）保持兼容
func TestDecode_OnlyLegacyMaxTokens_StillWorks(t *testing.T) {
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"max_tokens":1024}`
	rc, err := DecodeCompletionRequest(makeRequest(body))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.MaxTokens != 1024 {
		t.Errorf("expected MaxTokens=1024, got %d", rc.MaxTokens)
	}
}
