package responseschat

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/bridge/bridgeutil/diagnostics"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	wireresponses "github.com/tokenplatform/gateway/internal/wire/responses"
)

// TestReasoningContentDispositionUsesRegisteredActions locks the invariant that
// the reasoning_content round-trip is gated on REGISTERED field_disposition
// actions. Both the gateway configsync validator and the publisher reject any
// binding whose field_disposition action is not in the published contract, so a
// non-registered value (e.g. an invented "require") would make the feature
// impossible to configure end-to-end.
func TestReasoningContentDispositionUsesRegisteredActions(t *testing.T) {
	for _, action := range []string{capabilityprofile.FieldActionPreserve, capabilityprofile.FieldActionAdapt} {
		if !capabilityprofile.IsFieldDispositionAction(action) {
			t.Fatalf("reasoning_content disposition %q is not a registered field_disposition action; control plane config would be rejected", action)
		}
	}
}

func TestTranslateRequestGoldenToolLoopReasoningStreamDecisions(t *testing.T) {
	raw := []byte(`{
		"model":"gpt-4o",
		"instructions":"be concise",
		"max_output_tokens":256,
		"temperature":0,
		"top_p":0,
		"stream":true,
		"store":false,
		"parallel_tool_calls":false,
		"tool_choice":{"type":"tool","name":"lookup_weather"},
		"text":{"format":{"type":"json_schema","schema":{"type":"object","properties":{"ok":{"type":"boolean"}}}}},
		"reasoning":{"effort":"medium"},
		"user":"u1",
		"tools":[
			{"type":"function","name":"lookup_weather","description":"Lookup weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}
		],
		"input":[
			{"type":"reasoning","summary":[{"type":"summary_text","text":"hidden"}]},
			{"type":"message","role":"developer","content":"follow policy"},
			{"type":"message","role":"user","content":[
				{"type":"input_text","text":"what is this"},
				{"type":"input_image","image_url":{"url":"https://example.com/x.png","detail":"high"}}
			]},
			{"type":"function_call","id":"fc_item_1","call_id":"call_1","name":"lookup_weather","arguments":null},
			{"type":"function_call","id":"fc_item_2","call_id":"call_2","name":"lookup_flights","arguments":{"from":"SFO","to":"JFK"}},
			{"type":"function_call_output","call_id":"call_1","output":{"temp":72}},
			{"type":"function_call_output","call_id":"call_2","output":"done"},
			{"type":"message","role":"user","content":"thanks"}
		]
	}`)
	want := []byte(`{
		"model":"glm-4.7",
		"messages":[
			{"role":"system","content":"be concise","refusal":null},
			{"role":"system","content":"follow policy","refusal":null},
			{"role":"user","content":[
				{"type":"text","text":"what is this"},
				{"type":"image_url","image_url":{"url":"https://example.com/x.png","detail":"high"}}
			],"refusal":null},
			{"role":"assistant","content":null,"refusal":null,"tool_calls":[
				{"id":"call_1","type":"function","function":{"name":"lookup_weather","arguments":"{}"}},
				{"id":"call_2","type":"function","function":{"name":"lookup_flights","arguments":"{\"from\":\"SFO\",\"to\":\"JFK\"}"}}
			]},
			{"role":"tool","tool_call_id":"call_1","content":"{\"temp\":72}","refusal":null},
			{"role":"tool","tool_call_id":"call_2","content":"done","refusal":null},
			{"role":"user","content":"thanks","refusal":null}
		],
		"max_tokens":256,
		"temperature":0,
		"top_p":0,
		"stream":true,
		"stream_options":{"include_usage":true},
		"parallel_tool_calls":false,
		"tool_choice":{"type":"function","function":{"name":"lookup_weather"}},
		"tools":[
			{"type":"function","function":{"name":"lookup_weather","description":"Lookup weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}
		],
		"response_format":{"type":"json_schema","json_schema":{"name":"response","schema":{"type":"object","properties":{"ok":{"type":"boolean"}}}}},
		"reasoning_effort":"medium",
		"user":"u1"
	}`)

	body, meta, decisions, err := TranslateRequest(raw, Options{UpstreamModel: "glm-4.7"})
	if err != nil {
		t.Fatalf("TranslateRequest: %v", err)
	}
	if !meta.Stream {
		t.Fatal("meta.Stream=false, want true")
	}
	assertCanonicalJSONEqual(t, body, want)
	assertDecisionsContain(t, decisions,
		diagnostics.Decision{Path: "$.store", Action: diagnostics.ActionDrop, Reason: "responses_state_not_forwarded"},
		diagnostics.Decision{Path: "$.input[0]", Action: diagnostics.ActionStrip, Reason: "reasoning_item_not_forwardable"},
		diagnostics.Decision{Path: "$.input[3].arguments", Action: diagnostics.ActionSerialize, Reason: "function_call_arguments"},
		diagnostics.Decision{Path: "$.input[4].arguments", Action: diagnostics.ActionSerialize, Reason: "function_call_arguments"},
		diagnostics.Decision{Path: "$.input[5].output", Action: diagnostics.ActionSerialize, Reason: "function_call_output_stringified"},
		diagnostics.Decision{Path: "$.stream_options.include_usage", Action: diagnostics.ActionSerialize, Reason: "stream_usage_required"},
	)
	t.Logf("new bridge chat body: %s", canonicalJSONForTest(t, body))
	decisionJSON, _ := json.Marshal(decisions)
	t.Logf("new bridge decisions: %s", decisionJSON)
}

func TestTranslateRequestBridgesVideoContentParts(t *testing.T) {
	tests := []struct {
		name        string
		role        string
		part        string
		wantContent string
	}{
		{
			name:        "input_video_object_user",
			role:        "user",
			part:        `{"type":"input_video","video_url":{"url":"data:video/mp4;base64,AAAA","detail":"high"}}`,
			wantContent: `[{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AAAA","detail":"high"}}]`,
		},
		{
			name:        "input_video_string_assistant",
			role:        "assistant",
			part:        `{"type":"input_video","video_url":"https://example.com/input-video.mp4"}`,
			wantContent: `[{"type":"video_url","video_url":{"url":"https://example.com/input-video.mp4"}}]`,
		},
		{
			name:        "video_url_object_assistant",
			role:        "assistant",
			part:        `{"type":"video_url","video_url":{"url":"https://example.com/output-video.mp4","detail":"low"}}`,
			wantContent: `[{"type":"video_url","video_url":{"url":"https://example.com/output-video.mp4","detail":"low"}}]`,
		},
		{
			name:        "video_url_string_user",
			role:        "user",
			part:        `{"type":"video_url","video_url":"https://example.com/video.mp4","detail":"auto"}`,
			wantContent: `[{"type":"video_url","video_url":{"url":"https://example.com/video.mp4","detail":"auto"}}]`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(`{"model":"kimi-k2.5","input":[{"type":"message","role":"` + tc.role + `","content":[` + tc.part + `]}]}`)
			body, _, _, err := TranslateRequest(raw, Options{UpstreamModel: "kimi-k2.5"})
			if err != nil {
				t.Fatalf("TranslateRequest rejected video content part: %v", err)
			}
			got := decodeChatBodyForTest(t, body)
			if len(got.Messages) != 1 || got.Messages[0].Role != tc.role {
				t.Fatalf("messages=%+v, want one %s message body=%s", got.Messages, tc.role, body)
			}
			assertCanonicalJSONEqual(t, got.Messages[0].Content, []byte(tc.wantContent))
		})
	}
}

func TestBridgeContentTextImageWireBytesUnchanged(t *testing.T) {
	got, err := bridgeContent(wireresponses.InputItem{Content: json.RawMessage(`[
		{"type":"input_text","text":"describe"},
		{"type":"input_image","image_url":{"url":"https://example.com/x.png","detail":"high"}}
	]`)})
	if err != nil {
		t.Fatalf("bridgeContent: %v", err)
	}
	want := `[{"type":"text","text":"describe"},{"type":"image_url","image_url":{"url":"https://example.com/x.png","detail":"high"}}]`
	if string(got) != want {
		t.Fatalf("text/image wire bytes changed\n got: %s\nwant: %s", got, want)
	}
}

func TestTranslateRequestRejectsUnknownContentPart(t *testing.T) {
	_, _, _, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":[{"type":"message","role":"user","content":[{"type":"agentic_magic_part","payload":"hidden"}]}]
	}`), Options{UpstreamModel: "gpt-4o"})
	assertBridgeError(t, err, codeInvalidParam, "input")
}

func TestTranslateRequestRejectsInvalidVideoPayload(t *testing.T) {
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
			raw := []byte(`{"model":"gpt-4o","input":[{"type":"message","role":"user","content":[` + tc.part + `]}]}`)
			_, _, _, err := TranslateRequest(raw, Options{UpstreamModel: "gpt-4o"})
			assertBridgeError(t, err, codeInvalidParam, "input")
		})
	}
}

func TestTranslateRequestDropsBuiltinToolsForChatUpstream(t *testing.T) {
	// Chat Completions only understands function tools. Builtin/non-function
	// tools (web_search, namespace, mcp, ...) must be dropped — forwarding them
	// verbatim makes chat-only upstreams 4xx. The admission layer (responsesadmit,
	// PR-C) intentionally admits these and relies on this drop. Codex 0.141 always
	// sends web_search + namespace builtins, so this is load-bearing.
	body, _, decisions, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":"hi",
		"tools":[
			{"type":"function","name":"lookup","parameters":{"type":"object"}},
			{"type":"web_search_preview","search_context_size":"low"}
		]
	}`), Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("TranslateRequest: %v", err)
	}
	var got struct {
		Tools []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal body: %v body=%s", err, body)
	}
	if len(got.Tools) != 1 {
		t.Fatalf("tools len=%d, want 1 (builtin dropped, function kept) body=%s", len(got.Tools), body)
	}
	if got.Tools[0]["type"] != "function" {
		t.Fatalf("surviving tool must be the function tool, got %+v body=%s", got.Tools[0], body)
	}
	assertDecisionsContain(t, decisions,
		diagnostics.Decision{Path: "$.tools[1]", Action: diagnostics.ActionDrop, Reason: "builtin_tools_dropped"},
	)
}

func TestTranslateRequestRequiresReasoningContentFromSummaryForToolCall(t *testing.T) {
	body, _, decisions, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":[
			{"type":"message","role":"user","content":"what changed?"},
			{"type":"reasoning","summary":[{"type":"summary_text","text":"look up the latest status"}]},
			{"type":"function_call","call_id":"call_status","name":"status","arguments":{"repo":"gateway"}},
			{"type":"function_call_output","call_id":"call_status","output":"green"}
		]
	}`), Options{
		UpstreamModel: "deepseek-reasoner",
		RequestFieldDisposition: map[string]string{
			"reasoning_content": "adapt",
		},
	})
	if err != nil {
		t.Fatalf("TranslateRequest: %v decisions=%+v", err, decisions)
	}
	got := decodeChatBodyForTest(t, body)
	if len(got.Messages) != 3 {
		t.Fatalf("messages len=%d, want 3 body=%s", len(got.Messages), body)
	}
	assertToolCallsForTest(t, got.Messages[1], "call_status")
	if got.Messages[1].ReasoningContent != "look up the latest status" {
		t.Fatalf("reasoning_content=%q, want summary text body=%s", got.Messages[1].ReasoningContent, body)
	}
	assertDecisionsContain(t, decisions,
		diagnostics.Decision{Path: "$.input[1]", Action: diagnostics.ActionSerialize, Reason: "reasoning_content_forwarded"},
	)
	t.Logf("require reasoning summary chat body: %s", canonicalJSONForTest(t, body))
}

func TestTranslateRequestRequiresReasoningContentPlaceholderForAssistantToolCall(t *testing.T) {
	body, _, decisions, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":[
			{"type":"message","role":"user","content":"call a tool"},
			{"type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_lookup","output":"done"}
		]
	}`), Options{
		UpstreamModel: "deepseek-reasoner",
		RequestFieldDisposition: map[string]string{
			"reasoning_content": "adapt",
		},
	})
	if err != nil {
		t.Fatalf("TranslateRequest: %v decisions=%+v", err, decisions)
	}
	got := decodeChatBodyForTest(t, body)
	if len(got.Messages) != 3 {
		t.Fatalf("messages len=%d, want 3 body=%s", len(got.Messages), body)
	}
	assertToolCallsForTest(t, got.Messages[1], "call_lookup")
	if got.Messages[1].ReasoningContent != " " {
		t.Fatalf("reasoning_content=%q, want single-space placeholder body=%s", got.Messages[1].ReasoningContent, body)
	}
	assertDecisionsContain(t, decisions,
		diagnostics.Decision{Path: "$.input[1]", Action: diagnostics.ActionSerialize, Reason: "reasoning_content_placeholder_injected"},
	)
	t.Logf("require reasoning placeholder chat body: %s", canonicalJSONForTest(t, body))
}

func TestTranslateRequestPreservesNoReasoningContentWithoutPlaceholder(t *testing.T) {
	body, _, decisions, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":[
			{"type":"message","role":"user","content":"call a tool"},
			{"type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_lookup","output":"done"}
		]
	}`), Options{
		UpstreamModel: "deepseek-chat",
		RequestFieldDisposition: map[string]string{
			"reasoning_content": "preserve",
		},
	})
	if err != nil {
		t.Fatalf("TranslateRequest: %v decisions=%+v", err, decisions)
	}
	assertMessageFieldAbsentForTest(t, body, 1, "reasoning_content")
	got := decodeChatBodyForTest(t, body)
	assertToolCallsForTest(t, got.Messages[1], "call_lookup")
	t.Logf("preserve no-placeholder chat body: %s", canonicalJSONForTest(t, body))
}

func TestTranslateRequestPreservesReasoningContentFromSummary(t *testing.T) {
	body, _, decisions, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":[
			{"type":"message","role":"user","content":"what changed?"},
			{"type":"reasoning","summary":[
				{"type":"summary_text","text":"inspect repository"},
				{"type":"summary_text","text":"then call status"}
			]},
			{"type":"function_call","call_id":"call_status","name":"status","arguments":{}},
			{"type":"function_call_output","call_id":"call_status","output":"green"}
		]
	}`), Options{
		UpstreamModel: "deepseek-reasoner",
		RequestFieldDisposition: map[string]string{
			"reasoning_content": "preserve",
		},
	})
	if err != nil {
		t.Fatalf("TranslateRequest: %v decisions=%+v", err, decisions)
	}
	got := decodeChatBodyForTest(t, body)
	assertToolCallsForTest(t, got.Messages[1], "call_status")
	if got.Messages[1].ReasoningContent != "inspect repository\nthen call status" {
		t.Fatalf("reasoning_content=%q, want joined summary text body=%s", got.Messages[1].ReasoningContent, body)
	}
	assertDecisionsContain(t, decisions,
		diagnostics.Decision{Path: "$.input[1]", Action: diagnostics.ActionSerialize, Reason: "reasoning_content_forwarded"},
	)
	t.Logf("preserve reasoning summary chat body: %s", canonicalJSONForTest(t, body))
}

func TestTranslateRequestPreservesReasoningContentFromContentFallback(t *testing.T) {
	body, _, decisions, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":[
			{"type":"message","role":"user","content":"what changed?"},
			{"type":"reasoning","content":[{"type":"reasoning_text","text":"legacy content reasoning"}]},
			{"type":"function_call","call_id":"call_status","name":"status","arguments":{}},
			{"type":"function_call_output","call_id":"call_status","output":"green"}
		]
	}`), Options{
		UpstreamModel: "deepseek-reasoner",
		RequestFieldDisposition: map[string]string{
			"reasoning_content": "preserve",
		},
	})
	if err != nil {
		t.Fatalf("TranslateRequest: %v decisions=%+v", err, decisions)
	}
	got := decodeChatBodyForTest(t, body)
	assertToolCallsForTest(t, got.Messages[1], "call_status")
	if got.Messages[1].ReasoningContent != "legacy content reasoning" {
		t.Fatalf("reasoning_content=%q, want content fallback text body=%s", got.Messages[1].ReasoningContent, body)
	}
	assertDecisionsContain(t, decisions,
		diagnostics.Decision{Path: "$.input[1]", Action: diagnostics.ActionSerialize, Reason: "reasoning_content_forwarded"},
	)
	t.Logf("preserve reasoning content fallback chat body: %s", canonicalJSONForTest(t, body))
}

func TestTranslateRequestDefaultDispositionStripsReasoningForOpenAIAndGLM(t *testing.T) {
	raw := []byte(`{
		"model":"gpt-4o",
		"input":[
			{"type":"message","role":"user","content":"start"},
			{"type":"reasoning","summary":[{"type":"summary_text","text":"hidden chain"}]},
			{"type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_lookup","output":"done"}
		]
	}`)
	for _, upstreamModel := range []string{"gpt-4o", "glm-5"} {
		t.Run(upstreamModel, func(t *testing.T) {
			body, _, decisions, err := TranslateRequest(raw, Options{UpstreamModel: upstreamModel})
			if err != nil {
				t.Fatalf("TranslateRequest: %v decisions=%+v", err, decisions)
			}
			want := []byte(`{
				"model":"` + upstreamModel + `",
				"messages":[
					{"role":"user","content":"start","refusal":null},
					{"role":"assistant","content":null,"refusal":null,"tool_calls":[
						{"id":"call_lookup","type":"function","function":{"name":"lookup","arguments":"{}"}}
					]},
					{"role":"tool","tool_call_id":"call_lookup","content":"done","refusal":null}
				]
			}`)
			assertCanonicalJSONEqual(t, body, want)
			assertMessageFieldAbsentForTest(t, body, 1, "reasoning_content")
			assertDecisionsContain(t, decisions,
				diagnostics.Decision{Path: "$.input[1]", Action: diagnostics.ActionStrip, Reason: "reasoning_item_not_forwardable"},
			)
			t.Logf("default strip %s chat body: %s", upstreamModel, canonicalJSONForTest(t, body))
		})
	}
}

func TestTranslateRequestCanonicalizesAssistantTextBetweenToolCallAndOutput(t *testing.T) {
	body, _, decisions, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":[
			{"type":"message","role":"user","content":"start"},
			{"type":"function_call","call_id":"call_a","name":"lookup","arguments":{"q":"sf"}},
			{"type":"message","role":"assistant","content":"I need the lookup result."},
			{"type":"function_call_output","call_id":"call_a","output":"sunny"},
			{"type":"message","role":"user","content":"continue"}
		]
	}`), Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("TranslateRequest: %v decisions=%+v", err, decisions)
	}
	want := []byte(`{
		"model":"gpt-4o",
		"messages":[
			{"role":"user","content":"start","refusal":null},
			{"role":"assistant","content":"I need the lookup result.","refusal":null,"tool_calls":[
				{"id":"call_a","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"sf\"}"}}
			]},
			{"role":"tool","tool_call_id":"call_a","content":"sunny","refusal":null},
			{"role":"user","content":"continue","refusal":null}
		]
	}`)
	assertCanonicalJSONEqual(t, body, want)
	t.Logf("assistant text between call/output canonical chat body: %s", canonicalJSONForTest(t, body))
}

func TestTranslateRequestKeepsSeparateAssistantBatchesAcrossToolRounds(t *testing.T) {
	body, _, _, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":[
			{"type":"message","role":"user","content":"start"},
			{"type":"function_call","call_id":"call_a","name":"first","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_a","output":"done-a"},
			{"type":"message","role":"assistant","content":"First result is done."},
			{"type":"function_call","call_id":"call_b","name":"second","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_b","output":"done-b"}
		]
	}`), Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("TranslateRequest: %v", err)
	}
	got := decodeChatBodyForTest(t, body)
	if len(got.Messages) != 5 {
		t.Fatalf("messages len=%d, want 5 body=%s", len(got.Messages), body)
	}
	assertToolCallsForTest(t, got.Messages[1], "call_a")
	assertToolMessageForTest(t, got.Messages[2], "call_a")
	assertRawStringForTest(t, got.Messages[3].Content, "First result is done.")
	assertToolCallsForTest(t, got.Messages[3], "call_b")
	assertToolMessageForTest(t, got.Messages[4], "call_b")
}

func TestTranslateRequestCanonicalizesParallelToolOutputsAdjacentInToolCallOrder(t *testing.T) {
	body, _, _, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":[
			{"type":"message","role":"user","content":"plan"},
			{"type":"function_call","call_id":"call_a","name":"a","arguments":"{}"},
			{"type":"function_call","call_id":"call_b","name":"b","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_b","output":"B"},
			{"type":"function_call_output","call_id":"call_a","output":"A"}
		]
	}`), Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("TranslateRequest: %v", err)
	}
	got := decodeChatBodyForTest(t, body)
	if len(got.Messages) != 4 {
		t.Fatalf("messages len=%d, want 4 body=%s", len(got.Messages), body)
	}
	assertToolCallsForTest(t, got.Messages[1], "call_a", "call_b")
	assertToolMessageForTest(t, got.Messages[2], "call_a")
	assertToolMessageForTest(t, got.Messages[3], "call_b")
}

func TestTranslateRequestDropsFunctionCallMissingOutputByDefault(t *testing.T) {
	body, _, decisions, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":[
			{"type":"message","role":"user","content":"start"},
			{"type":"function_call","call_id":"call_missing","name":"lookup","arguments":"{}"},
			{"type":"message","role":"user","content":"continue"}
		]
	}`), Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("TranslateRequest: %v decisions=%+v", err, decisions)
	}
	got := decodeChatBodyForTest(t, body)
	if len(got.Messages) != 2 {
		t.Fatalf("messages len=%d, want 2 body=%s", len(got.Messages), body)
	}
	if got.Messages[0].Role != "user" || got.Messages[1].Role != "user" {
		t.Fatalf("missing-output function_call should be dropped, body=%s", body)
	}
	assertDecisionsContain(t, decisions,
		diagnostics.Decision{Path: "$.input[1]", Action: diagnostics.ActionDrop, Reason: "function_call_output_missing"},
	)
}

func TestTranslateRequestDropsOrphanFunctionCallOutput(t *testing.T) {
	body, _, decisions, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":[
			{"type":"message","role":"user","content":"start"},
			{"type":"function_call_output","call_id":"call_orphan","output":"ignored"},
			{"type":"message","role":"user","content":"continue"}
		]
	}`), Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("TranslateRequest: %v decisions=%+v", err, decisions)
	}
	got := decodeChatBodyForTest(t, body)
	if len(got.Messages) != 2 {
		t.Fatalf("messages len=%d, want 2 body=%s", len(got.Messages), body)
	}
	for _, msg := range got.Messages {
		if msg.Role == "tool" {
			t.Fatalf("orphan function_call_output must not emit role=tool, body=%s", body)
		}
	}
	assertDecisionsContain(t, decisions,
		diagnostics.Decision{Path: "$.input[1]", Action: diagnostics.ActionDrop, Reason: "function_call_output_orphan"},
	)
}

func TestValidateToolAdjacencyRejectsNonToolBeforePendingResults(t *testing.T) {
	err := validateToolAdjacency([]chatMessage{
		{
			Role: "assistant",
			ToolCalls: []toolCall{{
				ID:       "call_a",
				Type:     "function",
				Function: functionCall{Name: "lookup", Arguments: "{}"},
			}},
		},
		{Role: "user", Content: json.RawMessage(`"interrupt"`)},
	}, [][]int{{0}, {1}})
	assertBridgeError(t, err, "tool_adjacency_violation", "input[1]")
}

func TestTranslateRequestCodexLikeMultiTurnToolHistoryEvidence(t *testing.T) {
	body, _, decisions, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"store":false,
		"stream":true,
		"max_output_tokens":512,
		"parallel_tool_calls":false,
		"tools":[
			{"type":"function","name":"shell","parameters":{"type":"object","properties":{"cmd":{"type":"string"}}}},
			{"type":"web_search_preview","search_context_size":"low"}
		],
		"input":[
			{"type":"message","role":"user","content":"inspect the gateway repo"},
			{"type":"reasoning","summary":[{"type":"summary_text","text":"need repo context"}]},
			{"type":"function_call","call_id":"call_pwd","name":"shell","arguments":{"cmd":"pwd"}},
			{"type":"message","role":"assistant","content":"I need the working tree before editing."},
			{"type":"function_call_output","call_id":"call_pwd","output":{"stdout":"/Users/jackwu/Projects/token-platform/tokenplatform-gateway"}},
			{"type":"message","role":"assistant","content":"The gateway repo is confirmed."},
			{"type":"function_call","call_id":"call_rg","name":"shell","arguments":{"cmd":"rg -n bridgeInput internal/bridge/responseschat/request.go"}},
			{"type":"function_call_output","call_id":"call_rg","output":"internal/bridge/responseschat/request.go:205:func bridgeInput(...)"},
			{"type":"message","role":"user","content":"now make the adjacency fix"}
		]
	}`), Options{UpstreamModel: "glm-5"})
	if err != nil {
		t.Fatalf("TranslateRequest: %v decisions=%+v", err, decisions)
	}
	got := decodeChatBodyForTest(t, body)
	if len(got.Messages) != 6 {
		t.Fatalf("messages len=%d, want 6 body=%s", len(got.Messages), body)
	}
	assertToolCallsForTest(t, got.Messages[1], "call_pwd")
	assertToolMessageForTest(t, got.Messages[2], "call_pwd")
	assertRawStringForTest(t, got.Messages[3].Content, "The gateway repo is confirmed.")
	assertToolCallsForTest(t, got.Messages[3], "call_rg")
	assertToolMessageForTest(t, got.Messages[4], "call_rg")
	assertDecisionsContain(t, decisions,
		diagnostics.Decision{Path: "$.input[1]", Action: diagnostics.ActionStrip, Reason: "reasoning_item_not_forwardable"},
		diagnostics.Decision{Path: "$.tools[1]", Action: diagnostics.ActionDrop, Reason: "builtin_tools_dropped"},
		diagnostics.Decision{Path: "$.store", Action: diagnostics.ActionDrop, Reason: "responses_state_not_forwarded"},
		diagnostics.Decision{Path: "$.stream_options.include_usage", Action: diagnostics.ActionSerialize, Reason: "stream_usage_required"},
	)
	t.Logf("codex-like multi-turn canonical chat body: %s", canonicalJSONForTest(t, body))
	decisionJSON, _ := json.Marshal(decisions)
	t.Logf("codex-like decisions: %s", decisionJSON)
}

func TestTranslateRequestStripsResponsesStateFieldsWithoutRejecting(t *testing.T) {
	body, _, decisions, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":"hi",
		"store":false,
		"previous_response_id":"resp_previous",
		"truncation":"auto"
	}`), Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("TranslateRequest: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal body: %v body=%s", err, body)
	}
	for _, field := range []string{"store", "previous_response_id", "truncation"} {
		if _, ok := got[field]; ok {
			t.Fatalf("%s must not be forwarded to chat upstream: %s", field, body)
		}
	}
	assertDecisionsContain(t, decisions,
		diagnostics.Decision{Path: "$.store", Action: diagnostics.ActionDrop, Reason: "responses_state_not_forwarded"},
		diagnostics.Decision{Path: "$.previous_response_id", Action: diagnostics.ActionDrop, Reason: "responses_state_not_forwarded"},
		diagnostics.Decision{Path: "$.truncation", Action: diagnostics.ActionDrop, Reason: "responses_state_not_forwarded"},
	)
}

func TestTranslateRequestRejectsUnsupportedInputItem(t *testing.T) {
	_, _, decisions, err := TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":[{"type":"agentic_magic","content":"hidden"}]
	}`), Options{UpstreamModel: "gpt-4o"})
	assertBridgeError(t, err, "unsupported_responses_item_type", "input[0].type")
	assertDecisionsContain(t, decisions,
		diagnostics.Decision{Path: "$.input[0].type", Action: diagnostics.ActionReject, Reason: "unsupported_responses_item_type"},
	)
}

type chatBodyForTest struct {
	Messages []chatMessage `json:"messages"`
}

func decodeChatBodyForTest(t *testing.T, body []byte) chatBodyForTest {
	t.Helper()
	var got chatBodyForTest
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal chat body: %v body=%s", err, body)
	}
	return got
}

func assertToolCallsForTest(t *testing.T, msg chatMessage, ids ...string) {
	t.Helper()
	if msg.Role != "assistant" {
		t.Fatalf("role=%q, want assistant: %+v", msg.Role, msg)
	}
	if len(msg.ToolCalls) != len(ids) {
		t.Fatalf("tool_calls len=%d, want %d: %+v", len(msg.ToolCalls), len(ids), msg.ToolCalls)
	}
	for i, id := range ids {
		if msg.ToolCalls[i].ID != id {
			t.Fatalf("tool_calls[%d].id=%q, want %q: %+v", i, msg.ToolCalls[i].ID, id, msg.ToolCalls)
		}
	}
}

func assertToolMessageForTest(t *testing.T, msg chatMessage, id string) {
	t.Helper()
	if msg.Role != "tool" || msg.ToolCallID != id {
		t.Fatalf("tool message=(role:%q tool_call_id:%q), want (tool %q): %+v", msg.Role, msg.ToolCallID, id, msg)
	}
}

func assertRawStringForTest(t *testing.T, raw json.RawMessage, want string) {
	t.Helper()
	var got string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("content must be JSON string: %v raw=%s", err, raw)
	}
	if got != want {
		t.Fatalf("content=%q, want %q", got, want)
	}
}

func assertMessageFieldAbsentForTest(t *testing.T, body []byte, index int, field string) {
	t.Helper()
	var got struct {
		Messages []map[string]json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal chat body: %v body=%s", err, body)
	}
	if index < 0 || index >= len(got.Messages) {
		t.Fatalf("message index %d out of range len=%d body=%s", index, len(got.Messages), body)
	}
	if _, ok := got.Messages[index][field]; ok {
		t.Fatalf("messages[%d].%s must be absent: %s", index, field, body)
	}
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
