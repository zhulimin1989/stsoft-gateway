package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestE2E_GeminiSafetyAndThinkingParams(t *testing.T) {
	var gotPath string
	var gotKey string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-goog-api-key")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode upstream body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{map[string]any{
				"index":        0,
				"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": "ok"}}},
				"finishReason": "STOP",
			}},
			"usageMetadata": map[string]int{"promptTokenCount": 1, "candidatesTokenCount": 1, "totalTokenCount": 2},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gemini-1.5-pro", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
		Capabilities: []string{"chat", "reasoning"},
	}, []model.PoolKey{{ID: "k-gemini", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"contents":[{"role":"user","parts":[{"text":"hi"}]}],
		"generationConfig":{"temperature":0.2,"topP":0.9,"topK":32,"maxOutputTokens":128,"thinkingConfig":{"thinkingBudget":4096}},
		"safetySettings":[{"category":"HARM_CATEGORY_DANGEROUS_CONTENT","threshold":"BLOCK_ONLY_HIGH"}]
	}`
	resp, err := http.Post(gateway.URL+"/v1beta/models/gemini-1.5-pro:generateContent", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var payload map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&payload)
		t.Fatalf("expected 200, got %d body=%+v", resp.StatusCode, payload)
	}

	if gotPath != "/v1beta/models/gemini-1.5-pro:generateContent" {
		t.Fatalf("expected Gemini upstream path, got %q", gotPath)
	}
	if gotKey != "gemini-secret" {
		t.Fatalf("expected x-goog-api-key forwarded, got %q", gotKey)
	}
	gen, _ := gotBody["generationConfig"].(map[string]any)
	assertJSONNumber(t, gen, "temperature", 0.2)
	assertJSONNumber(t, gen, "topP", 0.9)
	assertJSONNumber(t, gen, "topK", 32)
	assertJSONNumber(t, gen, "maxOutputTokens", 128)
	thinking, _ := gen["thinkingConfig"].(map[string]any)
	assertJSONNumber(t, thinking, "thinkingBudget", 4096)
	safety, _ := gotBody["safetySettings"].([]any)
	if len(safety) != 1 {
		t.Fatalf("expected one safetySettings entry, got body=%+v", gotBody)
	}
	first, _ := safety[0].(map[string]any)
	if first["category"] != "HARM_CATEGORY_DANGEROUS_CONTENT" || first["threshold"] != "BLOCK_ONLY_HIGH" {
		t.Fatalf("safetySettings not preserved: %+v", first)
	}
}
