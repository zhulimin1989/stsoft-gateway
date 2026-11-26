package response

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-25 wire-shape conformance for Gemini generateContent
// non-streaming responses. Same pattern as Anthropic / OpenAI suites.
//
// Real Gemini generateContent response always carries:
//   - candidates[].{content, finishReason, index}
//   - candidates[].content.{role, parts}
//   - usageMetadata.{promptTokenCount, candidatesTokenCount, totalTokenCount}
//
// Static analysis of formatter_gemini.go found two omitempty traps:
//   - geminiResponse.UsageMetadata: omitempty drops the object when no
//     tokens reported (real API: always emits, even with all-zero counts)
//   - geminiCandidate.FinishReason: omitempty drops empty string
//     (real API: always emits "STOP" / "MAX_TOKENS" / etc. on terminal)

func TestGeminiFormatter_AlwaysEmitsUsageMetadata(t *testing.T) {
	// Even when no tokens reported, usageMetadata key must exist (real
	// Gemini emits with all-zero counts in that case).
	f := NewGeminiFormatter()
	std := &model.StandardResponse{
		ID:    "g-1",
		Model: "gemini-2.0-flash",
		Choices: []model.StandardChoice{{
			Index:        0,
			FinishReason: "stop",
			Message: model.StandardMessage{
				Role:    "assistant",
				Content: jsonStr("hello"),
			},
		}},
		// Usage left zero — the bug-trigger condition.
	}
	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	if _, present := parsed["usageMetadata"]; !present {
		t.Fatalf("usageMetadata key must always be present (zero values OK); raw=%s", data)
	}
}

func TestGeminiFormatter_AlwaysEmitsFinishReason(t *testing.T) {
	// Real Gemini emits finishReason on every terminal candidate
	// ("STOP" / "MAX_TOKENS" / "SAFETY" / etc.). Absence makes the
	// google-genai SDK read None and downstream branching breaks.
	f := NewGeminiFormatter()
	std := &model.StandardResponse{
		ID:    "g-1",
		Model: "gemini-2.0-flash",
		Choices: []model.StandardChoice{{
			Index:        0,
			FinishReason: "", // bug-trigger: empty maps to "" via Gemini mapping
			Message: model.StandardMessage{
				Role:    "assistant",
				Content: jsonStr("hello"),
			},
		}},
	}
	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	candidates, ok := parsed["candidates"].([]any)
	if !ok || len(candidates) == 0 {
		t.Fatalf("candidates missing or empty; raw=%s", data)
	}
	cand := candidates[0].(map[string]any)
	if _, present := cand["finishReason"]; !present {
		t.Fatalf("candidates[0].finishReason must always be present on terminal; raw=%s", data)
	}
}

func TestGeminiFormatter_UsageMetadataAlwaysHasThreeTokenFields(t *testing.T) {
	f := NewGeminiFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	usage, ok := parsed["usageMetadata"].(map[string]any)
	if !ok {
		t.Fatalf("usageMetadata not an object; raw=%s", data)
	}
	for _, k := range []string{"promptTokenCount", "candidatesTokenCount", "totalTokenCount"} {
		if _, present := usage[k]; !present {
			t.Errorf("usageMetadata.%s missing; raw=%s", k, data)
		}
	}
}

func TestGeminiFormatter_CandidateContentHasRoleAndParts(t *testing.T) {
	f := NewGeminiFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	cand := parsed["candidates"].([]any)[0].(map[string]any)
	content, ok := cand["content"].(map[string]any)
	if !ok {
		t.Fatalf("candidate.content not an object; raw=%s", data)
	}
	if v, _ := content["role"].(string); v != "model" {
		t.Errorf("content.role must be 'model' (Gemini convention); got %v", content["role"])
	}
	if _, present := content["parts"]; !present {
		t.Errorf("content.parts must be present; raw=%s", data)
	}
}

func TestGeminiFormatter_FullWireShape_TerminalMessage(t *testing.T) {
	f := NewGeminiFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)

	if _, present := parsed["candidates"]; !present {
		t.Errorf("top-level candidates missing; raw=%s", data)
	}
	if _, present := parsed["usageMetadata"]; !present {
		t.Errorf("top-level usageMetadata missing; raw=%s", data)
	}
	candidates := parsed["candidates"].([]any)
	for i, c := range candidates {
		ch := c.(map[string]any)
		for _, k := range []string{"content", "finishReason", "index"} {
			if _, present := ch[k]; !present {
				t.Errorf("candidates[%d].%s missing; raw=%s", i, k, data)
			}
		}
	}
}

// jsonStr is a tiny helper to build a JSON-string raw message
// ("hello" → `"hello"`) so test fixtures stay terse.
func jsonStr(s string) []byte {
	return []byte(`"` + s + `"`)
}
