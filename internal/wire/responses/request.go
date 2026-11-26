package responses

import (
	"encoding/json"

	"github.com/tokenplatform/gateway/internal/bridge/bridgeutil/rawjson"
)

// Request is the OpenAI Responses request wire shape used by bridge-v2.
// Optional scalars use pointers so explicit zero/false is distinguishable from
// absence while translating directly to another protocol.
type Request struct {
	Model              string
	Input              json.RawMessage
	Instructions       *string
	Stream             *bool
	StreamOptions      json.RawMessage
	MaxOutputTokens    *int
	Temperature        *float64
	TopP               *float64
	ToolChoice         json.RawMessage
	ParallelToolCalls  *bool
	Text               Text
	Metadata           map[string]json.RawMessage
	Tags               []json.RawMessage
	User               *string
	Tools              []json.RawMessage
	Reasoning          json.RawMessage
	PreviousResponseID *string
	Store              *bool
	Truncation         *string
	RawFields          map[string]json.RawMessage
}

type Text struct {
	Format json.RawMessage
}

type InputItem struct {
	Type      string          `json:"type,omitempty"`
	Role      string          `json:"role,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	Summary   json.RawMessage `json:"summary,omitempty"`
	Text      string          `json:"text,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Output    json.RawMessage `json:"output,omitempty"`
	Status    string          `json:"status,omitempty"`
}

type ContentItem struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	ImageURL json.RawMessage `json:"image_url,omitempty"`
	VideoURL json.RawMessage `json:"video_url,omitempty"`
	URL      string          `json:"url,omitempty"`
	Detail   string          `json:"detail,omitempty"`
}

type ImageRef struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type VideoRef struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

func Decode(raw []byte) (Request, error) {
	fields, err := rawjson.Object(raw)
	if err != nil {
		return Request{}, err
	}
	var wire struct {
		Model              string                     `json:"model"`
		Input              json.RawMessage            `json:"input"`
		Instructions       *string                    `json:"instructions,omitempty"`
		Stream             *bool                      `json:"stream,omitempty"`
		StreamOptions      json.RawMessage            `json:"stream_options,omitempty"`
		MaxOutputTokens    *int                       `json:"max_output_tokens,omitempty"`
		Temperature        *float64                   `json:"temperature,omitempty"`
		TopP               *float64                   `json:"top_p,omitempty"`
		ToolChoice         json.RawMessage            `json:"tool_choice,omitempty"`
		ParallelToolCalls  *bool                      `json:"parallel_tool_calls,omitempty"`
		Text               rawText                    `json:"text,omitempty"`
		Metadata           map[string]json.RawMessage `json:"metadata,omitempty"`
		Tags               []json.RawMessage          `json:"tags,omitempty"`
		User               *string                    `json:"user,omitempty"`
		Tools              []json.RawMessage          `json:"tools,omitempty"`
		Reasoning          json.RawMessage            `json:"reasoning,omitempty"`
		PreviousResponseID *string                    `json:"previous_response_id,omitempty"`
		Store              *bool                      `json:"store,omitempty"`
		Truncation         *string                    `json:"truncation,omitempty"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return Request{}, err
	}
	return Request{
		Model:              wire.Model,
		Input:              rawjson.Clone(wire.Input),
		Instructions:       cloneStringPtr(wire.Instructions),
		Stream:             cloneBoolPtr(wire.Stream),
		StreamOptions:      rawjson.Clone(wire.StreamOptions),
		MaxOutputTokens:    cloneIntPtr(wire.MaxOutputTokens),
		Temperature:        cloneFloatPtr(wire.Temperature),
		TopP:               cloneFloatPtr(wire.TopP),
		ToolChoice:         rawjson.Clone(wire.ToolChoice),
		ParallelToolCalls:  cloneBoolPtr(wire.ParallelToolCalls),
		Text:               Text{Format: rawjson.Clone(wire.Text.Format)},
		Metadata:           cloneRawMap(wire.Metadata),
		Tags:               cloneRawSlice(wire.Tags),
		User:               cloneStringPtr(wire.User),
		Tools:              cloneRawSlice(wire.Tools),
		Reasoning:          rawjson.Clone(wire.Reasoning),
		PreviousResponseID: cloneStringPtr(wire.PreviousResponseID),
		Store:              cloneBoolPtr(wire.Store),
		Truncation:         cloneStringPtr(wire.Truncation),
		RawFields:          cloneRawMap(fields),
	}, nil
}

type rawText struct {
	Format json.RawMessage `json:"format,omitempty"`
}

func cloneStringPtr(in *string) *string {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

func cloneBoolPtr(in *bool) *bool {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

func cloneIntPtr(in *int) *int {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

func cloneFloatPtr(in *float64) *float64 {
	if in == nil {
		return nil
	}
	out := *in
	return &out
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
