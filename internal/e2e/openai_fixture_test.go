package e2e

import "encoding/json"

const openAITestCreatedUnix = 1710000000

func openAIChatCompletionResponse(id, modelName string, choices []any, usage map[string]int) map[string]any {
	payload := map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": openAITestCreatedUnix,
		"model":   modelName,
		"choices": choices,
	}
	if usage != nil {
		payload["usage"] = usage
	}
	return payload
}

func openAIChatCompletionChunkData(id, modelName string, choices []any, usage map[string]int) string {
	payload := map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": openAITestCreatedUnix,
		"model":   modelName,
		"choices": choices,
	}
	if usage != nil {
		payload["usage"] = usage
	}
	body, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return "data: " + string(body) + "\n\n"
}
