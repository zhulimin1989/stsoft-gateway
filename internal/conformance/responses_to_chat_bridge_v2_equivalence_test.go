package conformance

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bridge/responseschat"
	"github.com/tokenplatform/gateway/internal/convert"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestResponsesToChatBridgeV2EquivalentToLegacyRequestOracle(t *testing.T) {
	cases := []struct {
		name     string
		raw      []byte
		fixture  string
		wantKind string
	}{
		{fixture: "testdata/responses_to_chat_tool_loop_allowed.json", wantKind: "allowed"},
		{fixture: "testdata/responses_to_chat_parallel_tool_loop_allowed.json", wantKind: "allowed"},
		{
			name:     "string_input_edge_allowed",
			wantKind: "allowed",
			raw: []byte(`{
				"model":"gpt-4o",
				"input":"hello",
				"max_output_tokens":128,
				"temperature":0,
				"top_p":0,
				"stream":true,
				"store":false
			}`),
		},
		{
			name:     "instructions_rich_content_edge_allowed",
			wantKind: "allowed",
			raw: []byte(`{
				"model":"gpt-4o",
				"instructions":"be concise",
				"parallel_tool_calls":false,
				"input":[
					{"type":"message","role":"developer","content":"follow policy"},
					{"type":"message","role":"user","content":[
						{"type":"input_text","text":"describe"},
						{"type":"input_image","image_url":{"url":"https://example.com/x.png","detail":"high"}}
					]}
				]
				}`),
		},
		{
			name:     "video_content_parts_edge_allowed",
			wantKind: "allowed",
			raw: []byte(`{
					"model":"kimi-k2.5",
					"input":[{
						"type":"message",
						"role":"user",
						"content":[
							{"type":"input_text","text":"describe this clip"},
							{"type":"input_video","video_url":{"url":"data:video/mp4;base64,AAAA","detail":"high"}},
							{"type":"video_url","video_url":"https://example.com/clip.mp4"}
						]
					}]
				}`),
		},
		{
			name:     "unsupported_type_rejected",
			wantKind: "rejected",
			raw:      []byte(`{"model":"gpt-4o","input":[{"type":"agentic_magic","content":"hidden"}]}`),
		},
		{
			name:     "missing_function_call_id_rejected",
			wantKind: "rejected",
			raw:      []byte(`{"model":"gpt-4o","input":[{"type":"function_call","name":"lookup","arguments":"{}"}]}`),
		},
		{
			name:     "function_call_without_output_bridge_drops_call",
			wantKind: "bridge_allowed_legacy_rejected",
			raw: []byte(`{
				"model":"gpt-4o",
				"input":[
					{"type":"message","role":"user","content":"weather in SF?"},
					{"type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{}"}
				]
			}`),
		},
		{
			name:     "null_input_rejected",
			wantKind: "rejected",
			raw:      []byte(`{"model":"gpt-4o","input":null}`),
		},
	}

	for _, tc := range cases {
		t.Run(responseCaseName(t, tc), func(t *testing.T) {
			raw := tc.raw
			modelName := "gpt-4o"
			scenario := tc.name
			if tc.fixture != "" {
				fixture := loadFixtureForTest(t, tc.fixture)
				raw = fixture.Request.ClientBody
				modelName = fixture.Model
				scenario = fixture.Scenario
			}

			legacy, legacyErr := legacyResponsesToChat(raw, modelName)
			next, _, _, nextErr := responseschat.TranslateRequest(raw, responseschat.Options{UpstreamModel: modelName})
			if tc.wantKind == "bridge_allowed_legacy_rejected" {
				if legacyErr == nil {
					t.Fatalf("legacy path returned nil error for %s, want reject", scenario)
				}
				if nextErr != nil {
					t.Fatalf("new TranslateRequest for %s: %v", scenario, nextErr)
				}
				t.Logf("%s intentionally diverges from legacy: missing tool output is dropped by raw bridge", scenario)
				return
			}
			if tc.wantKind == "rejected" {
				legacyCode, legacyParam := legacyResponsesError(t, legacyErr)
				nextCode, nextParam := responsesBridgeError(t, nextErr)
				if legacyCode != nextCode || legacyParam != nextParam {
					t.Fatalf("reject diff for %s\nold: code=%s param=%s\nnew: code=%s param=%s", scenario, legacyCode, legacyParam, nextCode, nextParam)
				}
				t.Logf("%s reject diff: <none> code=%s param=%s", scenario, nextCode, nextParam)
				return
			}
			if legacyErr != nil {
				t.Fatalf("legacy ResponsesToOpenAIChat: %v", legacyErr)
			}
			if nextErr != nil {
				t.Fatalf("new TranslateRequest: %v", nextErr)
			}
			legacyCanonical := canonicalJSONBytes(t, legacy)
			nextCanonical := canonicalJSONBytes(t, next)
			if !reflect.DeepEqual(nextCanonical, legacyCanonical) {
				t.Fatalf("canonical diff for %s\nold: %s\nnew: %s", scenario, legacyCanonical, nextCanonical)
			}
			t.Logf("%s canonical diff: <none>", scenario)
		})
	}
}

func responseCaseName(t *testing.T, tc struct {
	name     string
	raw      []byte
	fixture  string
	wantKind string
}) string {
	t.Helper()
	if tc.name != "" {
		return tc.name
	}
	return strings.TrimPrefix(tc.fixture, "testdata/")
}

func legacyResponsesToChat(raw []byte, modelName string) ([]byte, error) {
	req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	rc, err := ingress.DecodeResponsesRequest(req)
	if err != nil {
		return nil, err
	}
	return convert.ResponsesToOpenAIChat(rc.Std, convert.Options{UpstreamModel: modelName})
}

func legacyResponsesError(t *testing.T, err error) (code, param string) {
	t.Helper()
	if err == nil {
		t.Fatal("legacy path returned nil error, want reject")
	}
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("legacy error type %T, want *model.APIError: %v", err, err)
	}
	return apiErr.Code, apiErr.Param
}

func responsesBridgeError(t *testing.T, err error) (code, param string) {
	t.Helper()
	if err == nil {
		t.Fatal("new path returned nil error, want reject")
	}
	var bridgeErr *responseschat.Error
	if !errors.As(err, &bridgeErr) {
		t.Fatalf("new error type %T, want *responseschat.Error: %v", err, err)
	}
	return bridgeErr.Code, bridgeErr.Param
}

func TestResponsesToChatBridgeV2TextFormatJSONSchemaMatchesSpecShape(t *testing.T) {
	body, _, _, err := responseschat.TranslateRequest([]byte(`{
		"model":"gpt-4o",
		"input":"hi",
		"text":{"format":{"type":"json_schema","schema":{"type":"object"}}}
	}`), responseschat.Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("TranslateRequest: %v", err)
	}
	var got struct {
		ResponseFormat struct {
			Type       string `json:"type"`
			JSONSchema struct {
				Name   string          `json:"name"`
				Schema json.RawMessage `json:"schema"`
			} `json:"json_schema"`
		} `json:"response_format"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal body: %v body=%s", err, body)
	}
	if got.ResponseFormat.Type != "json_schema" || got.ResponseFormat.JSONSchema.Name != "response" || len(got.ResponseFormat.JSONSchema.Schema) == 0 {
		t.Fatalf("unexpected response_format: %+v body=%s", got.ResponseFormat, body)
	}
}
