package conformance

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bridge/anthropicchat"
	"github.com/tokenplatform/gateway/internal/convert/bridges"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestAnthropicToChatBridgeV2EquivalentToLegacyRequestOracle(t *testing.T) {
	cases := []struct {
		path     string
		wantKind string
	}{
		{path: "testdata/anthropic_to_openai_chat_text_allowed.json", wantKind: "allowed"},
		{path: "testdata/anthropic_to_openai_chat_tool_loop_allowed.json", wantKind: "allowed"},
		{path: "testdata/anthropic_to_openai_chat_tool_result_then_text_allowed.json", wantKind: "allowed"},
		{path: "testdata/anthropic_to_openai_chat_real_claude_code_shape_allowed.json", wantKind: "allowed"},
		{path: "testdata/anthropic_to_openai_chat_image_blocks_allowed.json", wantKind: "allowed"},
		{path: "testdata/anthropic_to_openai_chat_tool_choice_none_allowed.json", wantKind: "allowed"},
		{path: "testdata/anthropic_to_openai_chat_tool_choice_named_allowed.json", wantKind: "allowed"},
		{path: "testdata/anthropic_to_openai_chat_output_config_json_schema_allowed.json", wantKind: "allowed"},
		{path: "testdata/anthropic_to_openai_chat_multi_system_allowed.json", wantKind: "allowed"},
		{path: "testdata/anthropic_to_openai_chat_interrupted_tool_loop_rejected.json", wantKind: "rejected"},
		{path: "testdata/anthropic_to_openai_chat_orphan_tool_result_rejected.json", wantKind: "rejected"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			fixture := loadFixtureForTest(t, tc.path)
			req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(string(fixture.Request.ClientBody)))
			req.Header.Set("Content-Type", "application/json")
			rc, err := ingress.DecodeAnthropicRequest(req)
			if err != nil {
				t.Fatalf("DecodeAnthropicRequest: %v", err)
			}

			legacy, err := bridges.AnthropicToOpenAIChat(rc.Std, bridges.AnthropicToOpenAIChatOptions{UpstreamModel: fixture.Model})
			next, _, _, nextErr := anthropicchat.TranslateRequest(fixture.Request.ClientBody, anthropicchat.Options{UpstreamModel: fixture.Model})
			if tc.wantKind == "rejected" {
				legacyCode, legacyParam := legacyBridgeError(t, err)
				nextCode, nextParam := newBridgeError(t, nextErr)
				if legacyCode != nextCode || legacyParam != nextParam {
					t.Fatalf("reject diff for %s\nold: code=%s param=%s\nnew: code=%s param=%s", fixture.Scenario, legacyCode, legacyParam, nextCode, nextParam)
				}
				t.Logf("%s reject diff: <none> code=%s param=%s", fixture.Scenario, nextCode, nextParam)
				return
			}
			if err != nil {
				t.Fatalf("legacy AnthropicToOpenAIChat: %v", err)
			}
			if nextErr != nil {
				t.Fatalf("new TranslateRequest: %v", nextErr)
			}
			legacyCanonical := canonicalJSONBytes(t, legacy)
			nextCanonical := canonicalJSONBytes(t, next)
			if !reflect.DeepEqual(nextCanonical, legacyCanonical) {
				t.Fatalf("canonical diff for %s\nold: %s\nnew: %s", fixture.Scenario, legacyCanonical, nextCanonical)
			}
			t.Logf("%s canonical diff: <none>", fixture.Scenario)
		})
	}
}

func legacyBridgeError(t *testing.T, err error) (code, param string) {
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

func newBridgeError(t *testing.T, err error) (code, param string) {
	t.Helper()
	if err == nil {
		t.Fatal("new path returned nil error, want reject")
	}
	var bridgeErr *anthropicchat.Error
	if !errors.As(err, &bridgeErr) {
		t.Fatalf("new error type %T, want *anthropicchat.Error: %v", err, err)
	}
	return bridgeErr.Code, bridgeErr.Param
}

func canonicalJSONBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatalf("decode canonical JSON: %v raw=%s", err, raw)
	}
	out, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal canonical JSON: %v", err)
	}
	return out
}
