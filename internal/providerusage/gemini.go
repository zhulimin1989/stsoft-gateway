package providerusage

// NormalizeGeminiTokenCounts ports new-api relayconvert.UsageFromGeminiMetadata
// settlement math onto gateway counters:
//
//	prompt      = promptTokenCount + toolUsePromptTokenCount
//	completion  = candidatesTokenCount + thoughtsTokenCount
//
// Gemini's totalTokenCount already includes tool-use prompt and thoughts.
// Leaving toolUse out of InputTokens while keeping provider TotalTokens
// makes Billing's prompt+completion≠total invariant fire a protective zero
// on otherwise-valid Gemini tool calls.
func NormalizeGeminiTokenCounts(promptTokenCount, toolUsePromptTokenCount, candidatesTokenCount, thoughtsTokenCount int) (input, output int) {
	if promptTokenCount < 0 {
		promptTokenCount = 0
	}
	if toolUsePromptTokenCount < 0 {
		toolUsePromptTokenCount = 0
	}
	if candidatesTokenCount < 0 {
		candidatesTokenCount = 0
	}
	if thoughtsTokenCount < 0 {
		thoughtsTokenCount = 0
	}
	return promptTokenCount + toolUsePromptTokenCount, candidatesTokenCount + thoughtsTokenCount
}
