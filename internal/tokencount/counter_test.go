package tokencount

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestByteEstimate_Floor(t *testing.T) {
	if got := ByteEstimate(0); got != 1 {
		t.Fatalf("ByteEstimate(0)=%d, want 1", got)
	}
	if got := ByteEstimate(3); got != 1 {
		t.Fatalf("ByteEstimate(3)=%d, want 1", got)
	}
	if got := ByteEstimate(8); got != 2 {
		t.Fatalf("ByteEstimate(8)=%d, want 2", got)
	}
}

func TestDefaultCounter_CountText_FamilyWeighted(t *testing.T) {
	c := NewDefaultCounter()
	const text = "abcdefgh" // single Latin word run
	if got := c.CountText("gpt-5.4", text); got != 1 {
		t.Fatalf("CountText openai=%d, want 1 (0.75 ceil)", got)
	}
	if got := c.CountText("qwen-max", text); got != 2 {
		t.Fatalf("CountText unknown family=%d, want 2 (1.02 ceil)", got)
	}
	if got := c.CountText("gpt-4o", ""); got != 0 {
		t.Fatalf("empty=%d, want 0", got)
	}
}

func TestModelFamily_Classification(t *testing.T) {
	cases := map[string]Family{
		"gpt-4o":                   FamilyOpenAI,
		"azure/gpt-5.4-2026-01-01": FamilyOpenAI,
		"claude-opus-4-7":          FamilyClaude,
		"us.anthropic.claude-v1:0": FamilyClaude,
		"gemini-2.5-pro":           FamilyGemini,
		"glm-5.3":                  FamilyZhipu,
		"zhipu-glm-4-plus":         FamilyZhipu,
		"qwen-max":                 FamilyUnknown,
		"doubao-seed-1-6":          FamilyUnknown,
	}
	for model, want := range cases {
		if got := ModelFamily(model); got != want {
			t.Errorf("ModelFamily(%q)=%q, want %q", model, got, want)
		}
	}
}

func TestEstimate_CJKBeatsByte4(t *testing.T) {
	// 100 Chinese chars: byte/4 would give 300/4=75; zhipu weight 1.0 → ~100.
	text := strings.Repeat("汉", 100)
	got := Estimate("glm-5.3", text)
	if got != 100 {
		t.Fatalf("Estimate zhipu CJK=%d, want 100", got)
	}
	if byte4 := ByteEstimate(len(text)); got <= byte4 {
		t.Fatalf("weighted %d should exceed byte/4 %d for CJK", got, byte4)
	}
}

func TestEstimateSampled_ExtrapolatesByRunes(t *testing.T) {
	sample := strings.Repeat("汉", 100)
	got := EstimateSampled("glm-5.3", sample, 400)
	if got != 400 {
		t.Fatalf("EstimateSampled=%d, want 400 (4x rune extrapolation)", got)
	}
	// totalRunes <= sample runes: no extrapolation.
	if got := EstimateSampled("glm-5.3", sample, 50); got != 100 {
		t.Fatalf("EstimateSampled no-extrapolation=%d, want 100", got)
	}
}

func TestDefaultCounter_CountTextBounded_CapsAndExtrapolates(t *testing.T) {
	c := NewDefaultCounter()
	text := strings.Repeat("a", 4096)
	got := c.CountTextBounded(context.Background(), "gpt-4o", text, 1024, 128)
	if !got.Fallback {
		t.Fatal("byte/4 path must mark Fallback=true")
	}
	if !got.Capped {
		t.Fatal("expected capped sample")
	}
	// sample 1024 bytes → 256 tokens, extrapolate to 4096 → 1024
	if got.Tokens != 1024 {
		t.Fatalf("Tokens=%d, want 1024", got.Tokens)
	}
}

func TestEstimateRequestInput_UsesByteFloor(t *testing.T) {
	rc := &model.RequestContext{
		Model:    "qwen-max",
		BodySize: 40, // floor 10
		Std: &model.StandardRequest{
			Model: "qwen-max",
			Messages: []model.StandardMessage{
				{Role: "user", Content: json.RawMessage(`"abcd"`)}, // 4 chars + newline from flatten
			},
		},
	}
	got := EstimateRequestInput(context.Background(), rc, BoundedOptions{})
	if got < 10 {
		t.Fatalf("EstimateRequestInput=%d, want >= body floor 10", got)
	}
}

func TestEstimateRequestInput_VisionDoesNotUseBodySizeFloor(t *testing.T) {
	// 200KB of base64 would be ~50k tokens at BodySize/4; a 1024² gpt-4o
	// image is 85+170*4 = 765. The structured image price must win.
	imageJSON := `[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` +
		strings.Repeat("A", 200000) + `"}}]`
	rc := &model.RequestContext{
		Model:    "gpt-4o",
		BodySize: 200000,
		Std: &model.StandardRequest{
			Model: "gpt-4o",
			Messages: []model.StandardMessage{
				{Role: "user", Content: json.RawMessage(imageJSON)},
			},
		},
	}
	got := EstimateRequestInput(context.Background(), rc, BoundedOptions{})
	bodyFloor := ByteEstimate(200000)
	if got >= bodyFloor {
		t.Fatalf("EstimateRequestInput=%d used BodySize floor %d; want image-tile estimate", got, bodyFloor)
	}
	if got < 85 || got > 2000 {
		t.Fatalf("EstimateRequestInput=%d, want near gpt-4o 1024² image (~765) plus 'hi'", got)
	}
}
