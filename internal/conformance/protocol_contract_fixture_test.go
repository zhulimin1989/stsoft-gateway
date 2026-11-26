package conformance

import (
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/convert"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestAnthropicProtocolContractFixtures(t *testing.T) {
	paths := []string{
		"testdata/protocol_anthropic_metadata_user_id.json",
		"testdata/protocol_anthropic_parallel_tool_calls_mapping.json",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			fixture := loadFixtureForTest(t, path)
			var std model.StandardRequest
			if err := json.Unmarshal(fixture.Request.ClientBody, &std); err != nil {
				t.Fatalf("unmarshal client_body as StandardRequest: %v", err)
			}
			upstreamBody, err := convert.StandardToAnthropic(&std, convert.Options{UpstreamModel: fixture.Model})
			if err != nil {
				t.Fatalf("StandardToAnthropic: %v", err)
			}
			for _, field := range fixture.Request.ExpectedPresentFields {
				if !topLevelFieldExists(upstreamBody, field) {
					t.Fatalf("expected upstream field %q to be present; upstream=%s", field, upstreamBody)
				}
			}
			assertAnthropicContractScenario(t, fixture.Scenario, upstreamBody)
		})
	}
}

func TestOpenAIResponsesProtocolContractFixtures(t *testing.T) {
	paths := []string{
		"testdata/protocol_openai_responses_rewrite_shape.json",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			fixture := loadFixtureForTest(t, path)
			var std model.StandardRequest
			if err := json.Unmarshal(fixture.Request.ClientBody, &std); err != nil {
				t.Fatalf("unmarshal client_body as StandardRequest: %v", err)
			}
			upstreamBody, err := convert.StandardToOpenAIResponses(&std, convert.Options{UpstreamModel: fixture.Model})
			if err != nil {
				t.Fatalf("StandardToOpenAIResponses: %v", err)
			}
			for _, field := range fixture.Request.ExpectedPresentFields {
				if !topLevelFieldExists(upstreamBody, field) {
					t.Fatalf("expected upstream field %q to be present; upstream=%s", field, upstreamBody)
				}
			}
			assertOpenAIResponsesContractScenario(t, fixture.Scenario, upstreamBody)
		})
	}
}

func assertAnthropicContractScenario(t *testing.T, scenario string, upstreamBody []byte) {
	t.Helper()
	var got map[string]json.RawMessage
	if err := json.Unmarshal(upstreamBody, &got); err != nil {
		t.Fatalf("unmarshal upstream body: %v", err)
	}
	switch scenario {
	case "protocol_anthropic_metadata_user_id":
		var metadata map[string]string
		if err := json.Unmarshal(got["metadata"], &metadata); err != nil {
			t.Fatalf("metadata must be object: %v upstream=%s", err, upstreamBody)
		}
		if metadata["user_id"] != "user-123" || len(metadata) != 1 {
			t.Fatalf("metadata=%+v, want only user_id=user-123; upstream=%s", metadata, upstreamBody)
		}
	case "protocol_anthropic_parallel_tool_calls_mapping":
		var toolChoice map[string]any
		if err := json.Unmarshal(got["tool_choice"], &toolChoice); err != nil {
			t.Fatalf("tool_choice must be object: %v upstream=%s", err, upstreamBody)
		}
		if toolChoice["type"] != "auto" || toolChoice["disable_parallel_tool_use"] != true {
			t.Fatalf("tool_choice=%+v, want type=auto disable_parallel_tool_use=true; upstream=%s", toolChoice, upstreamBody)
		}
	}
}

func assertOpenAIResponsesContractScenario(t *testing.T, scenario string, upstreamBody []byte) {
	t.Helper()
	var got map[string]json.RawMessage
	if err := json.Unmarshal(upstreamBody, &got); err != nil {
		t.Fatalf("unmarshal upstream body: %v", err)
	}
	switch scenario {
	case "protocol_openai_responses_rewrite_shape":
		if _, ok := got["messages"]; ok {
			t.Fatalf("Responses rewrite body must not include messages: %s", upstreamBody)
		}
		if _, ok := got["max_tokens"]; ok {
			t.Fatalf("Responses rewrite body must not include max_tokens: %s", upstreamBody)
		}
		if _, ok := got["max_completion_tokens"]; ok {
			t.Fatalf("Responses rewrite body must not include max_completion_tokens: %s", upstreamBody)
		}
		var instructions string
		if err := json.Unmarshal(got["instructions"], &instructions); err != nil || instructions != "Keep it short." {
			t.Fatalf("instructions=%q err=%v upstream=%s", instructions, err, upstreamBody)
		}
		var input []map[string]any
		if err := json.Unmarshal(got["input"], &input); err != nil || len(input) != 2 {
			t.Fatalf("input=%+v err=%v upstream=%s", input, err, upstreamBody)
		}
		if input[0]["role"] != "user" {
			t.Fatalf("input[0]=%+v, want user upstream=%s", input[0], upstreamBody)
		}
		userContent := fixtureSlice(t, input[0]["content"], "input[0].content")
		userPart := fixtureMap(t, userContent[0], "input[0].content[0]")
		if userPart["type"] != "input_text" || userPart["text"] != "hi" {
			t.Fatalf("input[0].content[0]=%+v, want input_text hi upstream=%s", userPart, upstreamBody)
		}
		if input[1]["role"] != "assistant" {
			t.Fatalf("input[1]=%+v, want assistant upstream=%s", input[1], upstreamBody)
		}
		assistantContent := fixtureSlice(t, input[1]["content"], "input[1].content")
		assistantPart := fixtureMap(t, assistantContent[0], "input[1].content[0]")
		if assistantPart["type"] != "output_text" || assistantPart["text"] != "hello" {
			t.Fatalf("input[1].content[0]=%+v, want output_text hello upstream=%s", assistantPart, upstreamBody)
		}
	default:
		t.Fatalf("unexpected scenario %q", scenario)
	}
}

func TestFixtureValidator_CoversProtocolContractFixtures(t *testing.T) {
	result := ValidateFixtureDir("testdata", ValidationOptions{
		RequireFixtures:   true,
		RequiredProviders: []string{"anthropic"},
		RequiredScenarios: []string{"protocol_anthropic_metadata_user_id", "protocol_anthropic_parallel_tool_calls_mapping", "protocol_openai_responses_rewrite_shape"},
	})
	if len(result.Failures) != 0 {
		t.Fatalf("fixture validation failures: %v", result.Failures)
	}
}
