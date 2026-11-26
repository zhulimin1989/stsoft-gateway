package providerusage

import "testing"

func TestNormalizeGeminiTokenCounts_IncludesToolUseInPrompt(t *testing.T) {
	// Mirrors new-api TestGeminiChatHandlerCompletionTokensExcludeToolUsePromptTokens.
	in, out := NormalizeGeminiTokenCounts(151, 18329, 1089, 1120)
	if in != 18480 {
		t.Fatalf("input=%d, want 18480 (prompt+toolUse)", in)
	}
	if out != 2209 {
		t.Fatalf("output=%d, want 2209 (candidates+thoughts)", out)
	}
}

func TestNormalizeGeminiTokenCounts_ZeroToolUse(t *testing.T) {
	in, out := NormalizeGeminiTokenCounts(100, 0, 50, 0)
	if in != 100 || out != 50 {
		t.Fatalf("got in=%d out=%d, want 100/50", in, out)
	}
}
