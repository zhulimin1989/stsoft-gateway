package anthropic

import (
	"encoding/json"

	"github.com/tokenplatform/gateway/internal/bridge/bridgeutil/rawjson"
)

// Request is the Anthropic Messages request wire shape used by bridge-v2.
// Optional scalars are pointers so explicit zero/false stays distinguishable
// from absence while translating to another protocol.
type Request struct {
	Model         string
	Messages      []Message
	MaxTokens     int
	System        json.RawMessage
	Temperature   *float64
	TopP          *float64
	TopK          *int
	StopSequences []string
	Stream        *bool
	Tools         []json.RawMessage
	ToolChoice    json.RawMessage
	OutputConfig  json.RawMessage
	Thinking      json.RawMessage
	Metadata      map[string]json.RawMessage
	RawFields     map[string]json.RawMessage
}

type Message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

func Decode(raw []byte) (Request, error) {
	fields, err := rawjson.Object(raw)
	if err != nil {
		return Request{}, err
	}
	var wire struct {
		Model         string                     `json:"model"`
		Messages      []Message                  `json:"messages"`
		MaxTokens     int                        `json:"max_tokens"`
		System        json.RawMessage            `json:"system,omitempty"`
		Temperature   *float64                   `json:"temperature,omitempty"`
		TopP          *float64                   `json:"top_p,omitempty"`
		TopK          *int                       `json:"top_k,omitempty"`
		StopSequences []string                   `json:"stop_sequences,omitempty"`
		Stream        *bool                      `json:"stream,omitempty"`
		Tools         []json.RawMessage          `json:"tools,omitempty"`
		ToolChoice    json.RawMessage            `json:"tool_choice,omitempty"`
		OutputConfig  json.RawMessage            `json:"output_config,omitempty"`
		Thinking      json.RawMessage            `json:"thinking,omitempty"`
		Metadata      map[string]json.RawMessage `json:"metadata,omitempty"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return Request{}, err
	}
	return Request{
		Model:         wire.Model,
		Messages:      wire.Messages,
		MaxTokens:     wire.MaxTokens,
		System:        rawjson.Clone(wire.System),
		Temperature:   wire.Temperature,
		TopP:          wire.TopP,
		TopK:          wire.TopK,
		StopSequences: append([]string(nil), wire.StopSequences...),
		Stream:        wire.Stream,
		Tools:         cloneRawSlice(wire.Tools),
		ToolChoice:    rawjson.Clone(wire.ToolChoice),
		OutputConfig:  rawjson.Clone(wire.OutputConfig),
		Thinking:      rawjson.Clone(wire.Thinking),
		Metadata:      cloneRawMap(wire.Metadata),
		RawFields:     cloneRawMap(fields),
	}, nil
}

func cloneRawSlice(in []json.RawMessage) []json.RawMessage {
	if len(in) == 0 {
		return nil
	}
	out := make([]json.RawMessage, 0, len(in))
	for _, value := range in {
		out = append(out, rawjson.Clone(value))
	}
	return out
}

func cloneRawMap(in map[string]json.RawMessage) map[string]json.RawMessage {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage, len(in))
	for key, value := range in {
		out[key] = rawjson.Clone(value)
	}
	return out
}
