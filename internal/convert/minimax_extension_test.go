package convert

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestStandardToOpenAI_MiniMaxExtensionFieldsPreservedByDisposition(t *testing.T) {
	reasoningSplit := true
	body, err := StandardToOpenAI(&model.StandardRequest{
		Model:          "MiniMax-M3",
		Messages:       []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Thinking:       json.RawMessage(`{"type":"adaptive"}`),
		ReasoningSplit: &reasoningSplit,
	}, Options{
		UpstreamModel: "MiniMax-M3",
		RequestFieldDisposition: map[string]string{
			"thinking":        "preserve",
			"reasoning_split": "preserve",
		},
	})
	if err != nil {
		t.Fatalf("StandardToOpenAI: %v", err)
	}
	s := string(body)
	if !strings.Contains(s, `"thinking":{"type":"adaptive"}`) {
		t.Fatalf("expected MiniMax thinking to be preserved, got %s", s)
	}
	if !strings.Contains(s, `"reasoning_split":true`) {
		t.Fatalf("expected MiniMax reasoning_split to be preserved, got %s", s)
	}
}

func TestStandardToOpenAI_MiniMaxExtensionFieldsDroppedByDefault(t *testing.T) {
	reasoningSplit := true
	body, err := StandardToOpenAI(&model.StandardRequest{
		Model:          "gpt-4o",
		Messages:       []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Thinking:       json.RawMessage(`{"type":"adaptive"}`),
		ReasoningSplit: &reasoningSplit,
	}, Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("StandardToOpenAI: %v", err)
	}
	s := string(body)
	if strings.Contains(s, `"thinking"`) || strings.Contains(s, `"reasoning_split"`) {
		t.Fatalf("default OpenAI path must drop vendor extensions, got %s", s)
	}
}
