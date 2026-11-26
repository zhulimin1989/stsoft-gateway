package anthropicchat

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/bridge/bridgeutil/diagnostics"
)

func TestTranslateRequestGoldenToolLoopCacheControlDecisions(t *testing.T) {
	fixture := loadBridgeFixture(t, "testdata/tool_loop_cache_control_decisions.json")
	body, meta, decisions, err := TranslateRequest(fixture.RawRequest, Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("TranslateRequest: %v", err)
	}
	if meta.Stream {
		t.Fatalf("meta.Stream=true, want false")
	}
	assertCanonicalJSONEqual(t, body, fixture.ExpectedChatBody)

	assertDecisionsContain(t, decisions, fixture.ExpectedDecisions...)
	decisionJSON, err := json.Marshal(decisions)
	if err != nil {
		t.Fatalf("marshal decisions: %v", err)
	}
	t.Logf("new bridge chat body: %s", canonicalJSONForTest(t, body))
	t.Logf("new bridge decisions: %s", decisionJSON)
}

type bridgeFixture struct {
	RawRequest        json.RawMessage        `json:"raw_request"`
	ExpectedChatBody  json.RawMessage        `json:"expected_chat_body"`
	ExpectedDecisions []diagnostics.Decision `json:"expected_decisions"`
}

func loadBridgeFixture(t *testing.T, path string) bridgeFixture {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	var fixture bridgeFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("unmarshal fixture %s: %v", path, err)
	}
	if len(fixture.RawRequest) == 0 || len(fixture.ExpectedChatBody) == 0 || len(fixture.ExpectedDecisions) == 0 {
		t.Fatalf("fixture %s missing raw_request, expected_chat_body, or expected_decisions", path)
	}
	return fixture
}

func TestTranslateRequestStreamForcesIncludeUsage(t *testing.T) {
	body, meta, decisions, err := TranslateRequest([]byte(`{
		"model":"claude-3-5-sonnet",
		"max_tokens":32,
		"stream":true,
		"messages":[{"role":"user","content":"hi"}]
	}`), Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("TranslateRequest: %v", err)
	}
	if !meta.Stream {
		t.Fatal("meta.Stream=false, want true")
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal body: %v body=%s", err, body)
	}
	streamOptions, ok := got["stream_options"].(map[string]any)
	if !ok || streamOptions["include_usage"] != true {
		t.Fatalf("stream_options.include_usage=true missing: %+v body=%s", got["stream_options"], body)
	}
	assertDecisionsContain(t, decisions,
		diagnostics.Decision{Path: "$.stream_options.include_usage", Action: diagnostics.ActionSerialize, Reason: "stream_usage_required"},
	)
}

func TestTranslateRequestRejectsUnsupportedTopLevelFields(t *testing.T) {
	cases := []struct {
		name  string
		field string
		body  string
		code  string
	}{
		{name: "top_k", field: "top_k", body: `"top_k":4,`, code: "unsupported_anthropic_bridge_field"},
		{name: "thinking", field: "thinking", body: `"thinking":{"type":"enabled","budget_tokens":1024},`, code: "unsupported_anthropic_bridge_field"},
		{name: "mcp_servers", field: "mcp_servers", body: `"mcp_servers":[{"type":"url","url":"https://mcp.example.test"}],`, code: "cross_protocol_content_not_allowed"},
		{name: "metadata_extra", field: "metadata", body: `"metadata":{"user_id":"u1","trace":"x"},`, code: "unsupported_anthropic_bridge_field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, decisions, err := TranslateRequest([]byte(`{
				"model":"claude-3-5-sonnet",
				"max_tokens":32,
				`+tc.body+`
				"messages":[{"role":"user","content":"hi"}]
			}`), Options{UpstreamModel: "gpt-4o"})
			assertBridgeError(t, err, tc.code, tc.field)
			assertDecisionsContain(t, decisions,
				diagnostics.Decision{Path: "$." + tc.field, Action: diagnostics.ActionReject, Reason: tc.code},
			)
		})
	}
}

func TestTranslateRequestRejectsToolResultAfterText(t *testing.T) {
	_, _, decisions, err := TranslateRequest([]byte(`{
		"model":"claude-3-5-sonnet",
		"max_tokens":32,
		"messages":[
			{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"lookup","input":{"q":"weather"}}]},
			{"role":"user","content":[{"type":"text","text":"hi"},{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]}
		]
	}`), Options{UpstreamModel: "gpt-4o"})
	assertBridgeError(t, err, "anthropic_bridge_tool_loop_interrupted", "messages[1].content[1]")
	assertDecisionsContain(t, decisions,
		diagnostics.Decision{Path: "$.messages[1].content[1]", Action: diagnostics.ActionReject, Reason: "anthropic_bridge_tool_loop_interrupted"},
	)
}

func assertBridgeError(t *testing.T, err error, code, param string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected bridge error")
	}
	var bridgeErr *Error
	if !errors.As(err, &bridgeErr) {
		t.Fatalf("expected *Error, got %T: %v", err, err)
	}
	if bridgeErr.Code != code || bridgeErr.Param != param {
		t.Fatalf("error=(code:%q param:%q), want (code:%q param:%q): %+v", bridgeErr.Code, bridgeErr.Param, code, param, bridgeErr)
	}
}

func assertCanonicalJSONEqual(t *testing.T, got, want []byte) {
	t.Helper()
	gotCanonical := canonicalJSONForTest(t, got)
	wantCanonical := canonicalJSONForTest(t, want)
	if !reflect.DeepEqual(gotCanonical, wantCanonical) {
		t.Fatalf("canonical JSON mismatch\ngot:  %s\nwant: %s", gotCanonical, wantCanonical)
	}
}

func canonicalJSONForTest(t *testing.T, raw []byte) []byte {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("unmarshal canonical JSON: %v raw=%s", err, raw)
	}
	out, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal canonical JSON: %v", err)
	}
	return out
}

func assertDecisionsContain(t *testing.T, got []diagnostics.Decision, want ...diagnostics.Decision) {
	t.Helper()
	for _, expected := range want {
		found := false
		for _, decision := range got {
			if decision == expected {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing decision %+v in %+v", expected, got)
		}
	}
}

func TestTranslateRequestPromptCacheKeyPassthrough(t *testing.T) {
	body, _, _, err := TranslateRequest([]byte(`{
		"model":"claude-3-5-sonnet",
		"max_tokens":32,
		"prompt_cache_key":"conv-123",
		"messages":[{"role":"user","content":"hi"}]
	}`), Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("TranslateRequest: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal body: %v body=%s", err, body)
	}
	if got["prompt_cache_key"] != "conv-123" {
		t.Fatalf("prompt_cache_key=%v, want conv-123 body=%s", got["prompt_cache_key"], body)
	}

	body, _, _, err = TranslateRequest([]byte(`{
		"model":"claude-3-5-sonnet",
		"max_tokens":32,
		"messages":[{"role":"user","content":"hi"}]
	}`), Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("TranslateRequest without key: %v", err)
	}
	got = nil
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal body: %v body=%s", err, body)
	}
	if _, ok := got["prompt_cache_key"]; ok {
		t.Fatalf("prompt_cache_key must stay absent when caller omitted it, body=%s", body)
	}
}

func TestTranslateRequestPromptCacheKeyRejectsNonString(t *testing.T) {
	_, _, _, err := TranslateRequest([]byte(`{
		"model":"claude-3-5-sonnet",
		"max_tokens":32,
		"prompt_cache_key":{"id":1},
		"messages":[{"role":"user","content":"hi"}]
	}`), Options{UpstreamModel: "gpt-4o"})
	var bridgeErr *Error
	if !errors.As(err, &bridgeErr) || bridgeErr.Param != "prompt_cache_key" {
		t.Fatalf("err=%v, want bridge error on prompt_cache_key", err)
	}
}
