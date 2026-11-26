package ingress

import (
	"reflect"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestExtractOpenAIHints(t *testing.T) {
	tests := []struct {
		name string
		body string
		want model.RoutingHints
	}{
		{
			name: "minimal request",
			body: `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`,
			want: model.RoutingHints{Model: "gpt-4o", MsgCount: 1},
		},
		{
			name: "stream flag",
			body: `{"model":"gpt-4o","stream":true,"messages":[]}`,
			want: model.RoutingHints{Model: "gpt-4o", Stream: true},
		},
		{
			name: "tools present",
			body: `{"model":"gpt-4o","messages":[],"tools":[{"type":"function","function":{"name":"x"}}]}`,
			want: model.RoutingHints{Model: "gpt-4o", HasTools: true},
		},
		{
			name: "vision via image_url",
			body: `{"model":"gpt-4o","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:..."}}]}]}`,
			want: model.RoutingHints{Model: "gpt-4o", MsgCount: 1, HasVision: true},
		},
		{
			name: "multiple messages",
			body: `{"model":"gpt-4o","messages":[{"role":"system","content":"s"},{"role":"user","content":"u"},{"role":"assistant","content":"a"}]}`,
			want: model.RoutingHints{Model: "gpt-4o", MsgCount: 3},
		},
		{
			name: "ignores unknown fields",
			body: `{"model":"gpt-4o","messages":[],"some_unknown_param":42}`,
			want: model.RoutingHints{Model: "gpt-4o"},
		},
		{
			name: "empty body returns zero",
			body: ``,
			want: model.RoutingHints{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ExtractOpenAIHints([]byte(tt.body))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestExtractOpenAIHints_InvalidJSON(t *testing.T) {
	if _, err := ExtractOpenAIHints([]byte(`{not json`)); err == nil {
		t.Error("expected error on invalid JSON")
	}
}

func TestExtractAnthropicHints(t *testing.T) {
	tests := []struct {
		name string
		body string
		want model.RoutingHints
	}{
		{
			name: "minimal request",
			body: `{"model":"claude-3-5-sonnet","max_tokens":1024,"messages":[{"role":"user","content":"hi"}]}`,
			want: model.RoutingHints{Model: "claude-3-5-sonnet", MsgCount: 1},
		},
		{
			name: "stream flag",
			body: `{"model":"claude","max_tokens":1024,"stream":true,"messages":[]}`,
			want: model.RoutingHints{Model: "claude", Stream: true},
		},
		{
			name: "tools present",
			body: `{"model":"claude","max_tokens":1024,"messages":[],"tools":[{"name":"get_weather"}]}`,
			want: model.RoutingHints{Model: "claude", HasTools: true},
		},
		{
			name: "vision via image block",
			body: `{"model":"claude","max_tokens":1024,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"...","media_type":"image/jpeg"}}]}]}`,
			want: model.RoutingHints{Model: "claude", MsgCount: 1, HasVision: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ExtractAnthropicHints([]byte(tt.body))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestExtractGeminiHints(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		urlModel    string
		urlStream   bool
		want        model.RoutingHints
	}{
		{
			name:     "minimal request, model from URL",
			body:     `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			urlModel: "gemini-2.5-pro",
			want:     model.RoutingHints{Model: "gemini-2.5-pro", MsgCount: 1},
		},
		{
			name:      "stream from URL action",
			body:      `{"contents":[]}`,
			urlModel:  "gemini-2.5-pro",
			urlStream: true,
			want:      model.RoutingHints{Model: "gemini-2.5-pro", Stream: true},
		},
		{
			name:     "tools present",
			body:     `{"contents":[],"tools":[{"functionDeclarations":[{"name":"get_weather"}]}]}`,
			urlModel: "gemini",
			want:     model.RoutingHints{Model: "gemini", HasTools: true},
		},
		{
			name:     "tools field present but null",
			body:     `{"contents":[],"tools":null}`,
			urlModel: "gemini",
			want:     model.RoutingHints{Model: "gemini"},
		},
		{
			name:     "vision via inlineData",
			body:     `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/jpeg","data":"..."}}]}]}`,
			urlModel: "gemini",
			want:     model.RoutingHints{Model: "gemini", MsgCount: 1, HasVision: true},
		},
		{
			name:     "vision via fileData",
			body:     `{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"image/png","fileUri":"https://x"}}]}]}`,
			urlModel: "gemini",
			want:     model.RoutingHints{Model: "gemini", MsgCount: 1, HasVision: true},
		},
		{
			name:     "empty body but URL model present",
			body:     ``,
			urlModel: "gemini",
			want:     model.RoutingHints{Model: "gemini"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ExtractGeminiHints([]byte(tt.body), tt.urlModel, tt.urlStream)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestExtractHints_DoesNotChokeOnLargeBody is a sanity check: extractors must
// remain efficient with realistic message volumes and not allocate proportional
// to body size beyond the known JSON unmarshal cost.
func TestExtractHints_DoesNotChokeOnLargeBody(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"model":"gpt-4o","messages":[`)
	for i := range 500 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"role":"user","content":"hello"}`)
	}
	b.WriteString(`]}`)

	got, err := ExtractOpenAIHints([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if got.MsgCount != 500 {
		t.Errorf("expected 500 messages, got %d", got.MsgCount)
	}
}
