package ingress

import "testing"

func TestDefaultDecoderRegistry_PatternsIncludeAnthropicAndGemini(t *testing.T) {
	reg := DefaultDecoderRegistry()
	got := map[string]bool{}
	for _, pattern := range reg.Patterns() {
		got[pattern] = true
	}

	for _, want := range []string{
		"POST /v1/messages",
		"POST /v1beta/models/",
	} {
		if !got[want] {
			t.Fatalf("expected decoder pattern %q to be registered", want)
		}
	}
}
