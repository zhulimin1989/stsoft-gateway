package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type UsageSpec struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	// Raw: 非空则用这段 JSON 整段替换 usage block(OpenAI/Anthropic
	// 的 "usage" 或 Gemini 的 "usageMetadata"),让 scenario 能输出真实
	// vendor wire shape 的 nested 字段 — prompt_tokens_details /
	// cache_read_input_tokens / cachedContentTokenCount / thoughtsTokenCount
	// 等。供端到端 token_extras 抽取验证用(2026-05-21)。
	Raw json.RawMessage `json:"raw,omitempty"`
}

type StreamChunk struct {
	Type    string `json:"type"`
	Content string `json:"content"`
	// tool_call_delta — per OpenAI ChatCompletionMessageToolCallChunk wire spec.
	// First chunk sets ToolID + ToolName; following chunks only carry
	// ToolArgsFragment (incremental JSON fragment). Index identifies parallel
	// tool calls when the model picks more than one.
	ToolIndex        int    `json:"tool_index,omitempty"`
	ToolID           string `json:"tool_id,omitempty"`
	ToolName         string `json:"tool_name,omitempty"`
	ToolArgsFragment string `json:"tool_args_fragment,omitempty"`
}

type StreamSpec struct {
	ChunkIntervalMs   int           `json:"chunk_interval_ms"`
	Chunks            []StreamChunk `json:"chunks"`
	MalformedChunkAt  *int          `json:"malformed_chunk_at,omitempty"`
	DisconnectAtChunk *int          `json:"disconnect_at_chunk,omitempty"`
	// HangAfterChunk, once the named index has been flushed, holds the
	// socket open without further frames so idle/hard watchdogs can fire.
	HangAfterChunk  *int `json:"hang_after_chunk,omitempty"`
	HangForMs       int  `json:"hang_for_ms,omitempty"`
	LargeChunkBytes int  `json:"large_chunk_bytes"`
}

type Scenario struct {
	Provider          string            `json:"provider"`
	Model             string            `json:"model"`
	Mode              string            `json:"mode"`
	StatusCode        int               `json:"status_code"`
	Headers           map[string]string `json:"headers"`
	LatencyMs         int               `json:"latency_ms"`
	FirstTokenDelayMs int               `json:"first_token_delay_ms"`
	NeverRespond      bool              `json:"never_respond"`
	ErrorType         string            `json:"error_type"`
	Usage             *UsageSpec        `json:"usage,omitempty"`
	Stream            *StreamSpec       `json:"stream,omitempty"`
}

type RequestRecord struct {
	Time     time.Time         `json:"time"`
	Provider string            `json:"provider"`
	Model    string            `json:"model"`
	Path     string            `json:"path"`
	Headers  map[string]string `json:"headers"`
	Body     string            `json:"body"`
}

type State struct {
	mu        sync.RWMutex
	scenarios map[string]Scenario
	requests  []RequestRecord
}

const mockCreatedUnix = 1700000000

func newState() *State {
	s := &State{
		scenarios: map[string]Scenario{},
		requests:  make([]RequestRecord, 0, 1024),
	}
	s.seedDefaults()
	return s
}

func (s *State) seedDefaults() {
	s.scenarios[key("openai", "gpt-4o", "chat")] = Scenario{
		Provider:   "openai",
		Model:      "gpt-4o",
		Mode:       "chat",
		StatusCode: 200,
		Usage:      &UsageSpec{PromptTokens: 10, CompletionTokens: 20, TotalTokens: 30},
	}
	s.scenarios[key("openai", "gpt-4o", "stream")] = Scenario{
		Provider:   "openai",
		Model:      "gpt-4o",
		Mode:       "stream",
		StatusCode: 200,
		Usage:      &UsageSpec{PromptTokens: 10, CompletionTokens: 20, TotalTokens: 30},
		Stream: &StreamSpec{
			ChunkIntervalMs: 10,
			Chunks: []StreamChunk{
				{Type: "delta", Content: "hello"},
				{Type: "delta", Content: " world"},
				{Type: "usage"},
				{Type: "done"},
			},
		},
	}
}

func key(provider, model, mode string) string {
	return provider + ":" + model + ":" + mode
}

func main() {
	port := 18080
	if v := os.Getenv("MOCKLLM_PORT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			port = n
		}
	}

	state := newState()
	mux := http.NewServeMux()

	mux.HandleFunc("GET /admin/state", func(w http.ResponseWriter, r *http.Request) {
		state.mu.RLock()
		defer state.mu.RUnlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"scenarios": len(state.scenarios),
			"requests":  len(state.requests),
		})
	})

	mux.HandleFunc("POST /admin/reset", func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		defer state.mu.Unlock()
		state.scenarios = map[string]Scenario{}
		state.requests = nil
		state.seedDefaults()
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("GET /admin/requests", func(w http.ResponseWriter, r *http.Request) {
		state.mu.RLock()
		defer state.mu.RUnlock()
		_ = json.NewEncoder(w).Encode(state.requests)
	})

	mux.HandleFunc("DELETE /admin/requests", func(w http.ResponseWriter, r *http.Request) {
		state.mu.Lock()
		defer state.mu.Unlock()
		state.requests = nil
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("PUT /admin/scenarios/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/admin/scenarios/")
		parts := strings.Split(rest, "/")
		if len(parts) != 2 {
			http.Error(w, "expected /admin/scenarios/{provider}/{model}", http.StatusBadRequest)
			return
		}

		var sc Scenario
		if err := json.NewDecoder(r.Body).Decode(&sc); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if sc.Provider == "" {
			sc.Provider = parts[0]
		}
		if sc.Model == "" {
			sc.Model = parts[1]
		}
		if sc.Mode == "" {
			sc.Mode = "chat"
		}
		state.mu.Lock()
		state.scenarios[key(sc.Provider, sc.Model, sc.Mode)] = sc
		state.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /admin/scenarios/bulk", func(w http.ResponseWriter, r *http.Request) {
		var list []Scenario
		if err := json.NewDecoder(r.Body).Decode(&list); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		state.mu.Lock()
		for _, sc := range list {
			if sc.Mode == "" {
				sc.Mode = "chat"
			}
			state.scenarios[key(sc.Provider, sc.Model, sc.Mode)] = sc
		}
		state.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /openai/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		handleOpenAIChat(state, w, r)
	})
	mux.HandleFunc("POST /openai/v1/embeddings", func(w http.ResponseWriter, r *http.Request) {
		handleOpenAIEmbed(state, w, r)
	})
	mux.HandleFunc("POST /anthropic/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		handleAnthropic(state, w, r)
	})
	mux.HandleFunc("POST /gemini/v1beta/models/", func(w http.ResponseWriter, r *http.Request) {
		handleGemini(state, w, r)
	})
	// Zhipu GLM Open Platform 用 /api/paas/v4/chat/completions(OpenAI 兼容 body)。
	// Doubao 火山方舟用 /api/v3/chat/completions(OpenAI 兼容 body)。Azure
	// OpenAI 用 /openai/deployments/{deployment}/chat/completions(OpenAI 兼容
	// body)。三条 wire path 都映射到 handleOpenAIChat,handler 内部按
	// scenario lookup(provider, model, mode)选 vendor-shape usage block。
	mux.HandleFunc("POST /api/paas/v4/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		handleOpenAIChat(state, w, r)
	})
	mux.HandleFunc("POST /api/v3/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		handleOpenAIChat(state, w, r)
	})
	mux.HandleFunc("POST /openai/deployments/", func(w http.ResponseWriter, r *http.Request) {
		handleOpenAIChat(state, w, r)
	})

	addr := fmt.Sprintf(":%d", port)
	log.Printf("mockllm listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}

func handleOpenAIChat(state *State, w http.ResponseWriter, r *http.Request) {
	body := mustReadBody(r)
	var req struct {
		Model          string          `json:"model"`
		Stream         bool            `json:"stream"`
		N              int             `json:"n"`
		MaxTokens      int             `json:"max_tokens"`
		MaxCompletion  int             `json:"max_completion_tokens"`
		ResponseFormat map[string]any  `json:"response_format"`
		ToolChoice     json.RawMessage `json:"tool_choice"`
		Tools          []struct {
			Type     string `json:"type"`
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	_ = json.Unmarshal(body, &req)

	mode := "chat"
	if req.Stream {
		mode = "stream"
	}
	sc := lookupScenario(state, "openai", req.Model, mode)
	recordRequest(state, "openai", req.Model, r, body)
	if !applyCommonBehavior(w, sc, mode == "stream") {
		return
	}

	if req.Stream {
		streamFinish := effectiveOpenAIFinishReason(req.MaxTokens, req.MaxCompletion)
		responseFormatType := strings.TrimSpace(strings.ToLower(stringValue(req.ResponseFormat["type"])))
		forceTool, forcedName := openAIToolChoice(req.ToolChoice)
		if forcedName == "" {
			forcedName = firstOpenAIToolName(req.Tools)
		}
		if forceTool && !streamHasToolCallDelta(sc.Stream) {
			// Synthesize a realistic OpenAI tool_calls SSE sequence so SDK
			// consumers can exercise BUG-FC-001 style fragment accumulation
			// end-to-end. Fragments split mid-key to mirror real model output.
			// We override any text-only default stream because tool_choice
			// with a real tool list signals the caller wants tool semantics.
			sc.Stream = &StreamSpec{
				Chunks: []StreamChunk{
					{Type: "tool_call_delta", ToolIndex: 0, ToolID: "call_mock_1", ToolName: forcedName, ToolArgsFragment: ""},
					{Type: "tool_call_delta", ToolIndex: 0, ToolArgsFragment: "{\"ci"},
					{Type: "tool_call_delta", ToolIndex: 0, ToolArgsFragment: "ty\":\"Sh"},
					{Type: "tool_call_delta", ToolIndex: 0, ToolArgsFragment: "anghai\"}"},
					{Type: "usage"},
					{Type: "done"},
				},
			}
			streamFinish = "tool_calls"
		} else if responseFormatType == "json_object" {
			sc.Stream = &StreamSpec{
				Chunks: []StreamChunk{
					{Type: "delta", Content: `{"ok":true}`},
					{Type: "usage"},
					{Type: "done"},
				},
			}
		} else if responseFormatType == "json_schema" {
			sc.Stream = &StreamSpec{
				Chunks: []StreamChunk{
					{Type: "delta", Content: mockJSONStringForSchema(schemaObject(req.ResponseFormat["json_schema"]))},
					{Type: "usage"},
					{Type: "done"},
				},
			}
		}
		writeOpenAIStream(w, sc, req.Model, streamFinish)
		return
	}

	choiceCount := req.N
	if choiceCount <= 0 {
		choiceCount = 1
	}
	finishReason := effectiveOpenAIFinishReason(req.MaxTokens, req.MaxCompletion)
	responseFormatType := strings.TrimSpace(strings.ToLower(stringValue(req.ResponseFormat["type"])))
	forceToolCalls, forcedToolName := openAIToolChoice(req.ToolChoice)
	if forcedToolName == "" {
		forcedToolName = firstOpenAIToolName(req.Tools)
	}
	choices := make([]any, 0, choiceCount)
	for i := 0; i < choiceCount; i++ {
		message := map[string]any{
			"role":    "assistant",
			"content": "hello from mockllm",
		}
		if forceToolCalls {
			finishReason = "tool_calls"
			message["content"] = ""
			message["tool_calls"] = []any{
				map[string]any{
					"id":   "call_mock_1",
					"type": "function",
					"function": map[string]any{
						"name":      forcedToolName,
						"arguments": `{"city":"Shanghai"}`,
					},
				},
			}
		} else if responseFormatType == "json_object" {
			message["content"] = `{"ok":true}`
		} else if responseFormatType == "json_schema" {
			message["content"] = mockJSONStringForSchema(schemaObject(req.ResponseFormat["json_schema"]))
		}
		choices = append(choices, map[string]any{
			"index":         i,
			"message":       message,
			"finish_reason": finishReason,
		})
	}

	resp := map[string]any{
		"id":      "mock-chat-1",
		"object":  "chat.completion",
		"created": mockCreatedUnix,
		"model":   req.Model,
		"choices": choices,
	}
	if sc.Usage != nil {
		if raw, ok := unmarshalRawUsage(sc.Usage.Raw); ok {
			resp["usage"] = raw
		} else {
			resp["usage"] = map[string]any{
				"prompt_tokens":     sc.Usage.PromptTokens,
				"completion_tokens": sc.Usage.CompletionTokens,
				"total_tokens":      sc.Usage.TotalTokens,
			}
		}
	}
	writeJSON(w, sc.statusCodeOr200(), resp)
}

// unmarshalRawUsage decodes a scenario's UsageSpec.Raw into a map for splicing
// into the response. Returns false on empty / malformed input so the caller
// falls back to the canonical 3-field shape.
func unmarshalRawUsage(raw json.RawMessage) (map[string]any, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, false
	}
	return out, true
}

func handleOpenAIEmbed(state *State, w http.ResponseWriter, r *http.Request) {
	body := mustReadBody(r)
	var req struct {
		Model          string          `json:"model"`
		Input          json.RawMessage `json:"input"`
		EncodingFormat string          `json:"encoding_format"`
		Dimensions     int             `json:"dimensions"`
	}
	_ = json.Unmarshal(body, &req)
	sc := lookupScenario(state, "openai", req.Model, "embed")
	recordRequest(state, "openai", req.Model, r, body)
	if !applyCommonBehavior(w, sc, false) {
		return
	}

	count := embeddingInputCount(req.Input)
	if count <= 0 {
		count = 1
	}
	vectorSize := req.Dimensions
	if vectorSize <= 0 {
		vectorSize = 3
	}
	data := make([]any, 0, count)
	for i := 0; i < count; i++ {
		data = append(data, map[string]any{
			"object":    "embedding",
			"index":     i,
			"embedding": mockEmbedding(req.EncodingFormat, vectorSize),
		})
	}

	resp := map[string]any{
		"object": "list",
		"data":   data,
		"model":  req.Model,
		"usage": map[string]any{
			"prompt_tokens": intMax(1, count*4),
			"total_tokens":  intMax(1, count*4),
		},
	}
	writeJSON(w, sc.statusCodeOr200(), resp)
}

func handleAnthropic(state *State, w http.ResponseWriter, r *http.Request) {
	body := mustReadBody(r)
	var req struct {
		Model        string          `json:"model"`
		Stream       bool            `json:"stream"`
		MaxTokens    int             `json:"max_tokens"`
		ToolChoice   json.RawMessage `json:"tool_choice"`
		OutputConfig json.RawMessage `json:"output_config"`
		Tools        []struct {
			Name string `json:"name"`
		} `json:"tools"`
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(body, &req)
	mode := "chat"
	if req.Stream {
		mode = "stream"
	}
	sc := lookupScenario(state, "anthropic", req.Model, mode)
	recordRequest(state, "anthropic", req.Model, r, body)
	if !applyCommonBehavior(w, sc, mode == "stream") {
		return
	}

	if req.Stream {
		if anthropicToolChoiceForcesTool(req.ToolChoice) {
			writeAnthropicStreamTool(w, sc, req.Model, firstAnthropicToolName(req.Tools))
			return
		}
		streamText := "hello"
		if hasAnthropicJSONSchemaOutput(req.OutputConfig) {
			streamText = mockJSONStringForSchema(anthropicOutputSchema(req.OutputConfig))
		}
		writeAnthropicStream(w, sc, req.Model, streamText)
		return
	}

	u := sc.usageOrDefault()
	contentText := anthropicMockText(req.Messages)
	stopReason := "end_turn"
	if req.MaxTokens > 0 && req.MaxTokens <= 5 {
		stopReason = "max_tokens"
	}
	content := []any{map[string]any{"type": "text", "text": contentText}}
	if anthropicToolChoiceForcesTool(req.ToolChoice) {
		toolName := firstAnthropicToolName(req.Tools)
		stopReason = "tool_use"
		content = []any{
			map[string]any{
				"type":  "tool_use",
				"id":    "toolu_mock_1",
				"name":  toolName,
				"input": map[string]any{"city": "Tokyo"},
			},
		}
	} else if hasAnthropicJSONSchemaOutput(req.OutputConfig) {
		content = []any{map[string]any{
			"type": "text",
			"text": mockJSONStringForSchema(anthropicOutputSchema(req.OutputConfig)),
		}}
	}
	usageBlock := map[string]any{
		"input_tokens":  u.PromptTokens,
		"output_tokens": u.CompletionTokens,
	}
	if raw, ok := unmarshalRawUsage(u.Raw); ok {
		usageBlock = raw
	}
	resp := map[string]any{
		"id":          "msg_mock_1",
		"type":        "message",
		"model":       req.Model,
		"role":        "assistant",
		"content":     content,
		"stop_reason": stopReason,
		"usage":       usageBlock,
	}
	writeJSON(w, sc.statusCodeOr200(), resp)
}

func handleGemini(state *State, w http.ResponseWriter, r *http.Request) {
	body := mustReadBody(r)
	modelName, stream := parseGeminiPath(r.URL.Path)
	mode := "chat"
	if stream {
		mode = "stream"
	}
	sc := lookupScenario(state, "gemini", modelName, mode)
	recordRequest(state, "gemini", modelName, r, body)
	if !applyCommonBehavior(w, sc, stream) {
		return
	}

	if stream {
		writeGeminiStream(w, sc)
		return
	}

	u := sc.usageOrDefault()
	usageMetadata := map[string]any{
		"promptTokenCount":     u.PromptTokens,
		"candidatesTokenCount": u.CompletionTokens,
		"totalTokenCount":      u.TotalTokens,
	}
	if raw, ok := unmarshalRawUsage(u.Raw); ok {
		usageMetadata = raw
	}
	resp := map[string]any{
		"candidates": []any{
			map[string]any{
				"index":        0,
				"finishReason": "STOP",
				"content": map[string]any{
					"role": "model",
					"parts": []any{
						map[string]any{"text": "hello from mockllm"},
					},
				},
			},
		},
		"usageMetadata": usageMetadata,
	}
	writeJSON(w, sc.statusCodeOr200(), resp)
}

func lookupScenario(state *State, provider, model, mode string) Scenario {
	state.mu.RLock()
	defer state.mu.RUnlock()
	if sc, ok := state.scenarios[key(provider, model, mode)]; ok {
		return sc
	}
	return Scenario{
		Provider:   provider,
		Model:      model,
		Mode:       mode,
		StatusCode: 200,
		Usage:      &UsageSpec{PromptTokens: 10, CompletionTokens: 20, TotalTokens: 30},
	}
}

func applyCommonBehavior(w http.ResponseWriter, sc Scenario, streaming bool) bool {
	for k, v := range sc.Headers {
		w.Header().Set(k, v)
	}
	if sc.LatencyMs > 0 {
		time.Sleep(time.Duration(sc.LatencyMs) * time.Millisecond)
	}
	if sc.NeverRespond {
		select {}
	}
	if sc.StatusCode >= 400 && !streaming {
		writeJSON(w, sc.StatusCode, map[string]any{
			"error": map[string]any{"message": "mock error", "type": "mock_error"},
		})
		return false
	}
	return true
}

func writeOpenAIStream(w http.ResponseWriter, sc Scenario, model, finishReason string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(sc.statusCodeOr200())
	f, _ := w.(http.Flusher)

	if sc.FirstTokenDelayMs > 0 {
		time.Sleep(time.Duration(sc.FirstTokenDelayMs) * time.Millisecond)
	}
	spec := sc.streamOrDefault()
	for i, ch := range spec.Chunks {
		if spec.ChunkIntervalMs > 0 {
			time.Sleep(time.Duration(spec.ChunkIntervalMs) * time.Millisecond)
		}
		if spec.MalformedChunkAt != nil && *spec.MalformedChunkAt == i {
			_, _ = io.WriteString(w, "data: {malformed-json}\n\n")
			if f != nil {
				f.Flush()
			}
			continue
		}
		if spec.DisconnectAtChunk != nil && *spec.DisconnectAtChunk == i {
			return
		}

		switch ch.Type {
		case "delta":
			delta := fmt.Sprintf("{\"content\":%q}", ch.Content)
			if i == 0 {
				delta = fmt.Sprintf("{\"role\":\"assistant\",\"content\":%q}", ch.Content)
			}
			payload := fmt.Sprintf("data: {\"id\":\"mock-chat-stream-1\",\"object\":\"chat.completion.chunk\",\"created\":%d,\"model\":%q,\"choices\":[{\"index\":0,\"delta\":%s}]}\n\n", mockCreatedUnix, model, delta)
			_, _ = io.WriteString(w, payload)
		case "tool_call_delta":
			// First tool chunk emits id + type:"function" + function.name +
			// empty arguments; following chunks only carry arguments fragment.
			// Marker = ToolID non-empty.
			fnFields := []string{}
			if ch.ToolName != "" {
				fnFields = append(fnFields, fmt.Sprintf("\"name\":%q", ch.ToolName))
			}
			fnFields = append(fnFields, fmt.Sprintf("\"arguments\":%q", ch.ToolArgsFragment))
			tcFields := []string{fmt.Sprintf("\"index\":%d", ch.ToolIndex)}
			if ch.ToolID != "" {
				tcFields = append(tcFields, fmt.Sprintf("\"id\":%q", ch.ToolID))
				tcFields = append(tcFields, "\"type\":\"function\"")
			}
			tcFields = append(tcFields, fmt.Sprintf("\"function\":{%s}", strings.Join(fnFields, ",")))
			deltaInner := fmt.Sprintf("\"tool_calls\":[{%s}]", strings.Join(tcFields, ","))
			// Per OpenAI wire, first delta of an assistant turn carries role.
			if ch.ToolID != "" {
				deltaInner = "\"role\":\"assistant\"," + deltaInner
			}
			payload := fmt.Sprintf("data: {\"id\":\"mock-chat-stream-1\",\"object\":\"chat.completion.chunk\",\"created\":%d,\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{%s}}]}\n\n", mockCreatedUnix, model, deltaInner)
			_, _ = io.WriteString(w, payload)
		case "usage":
			u := sc.usageOrDefault()
			usageJSON := ""
			if len(u.Raw) > 0 {
				usageJSON = string(u.Raw)
			} else {
				usageJSON = fmt.Sprintf("{\"prompt_tokens\":%d,\"completion_tokens\":%d,\"total_tokens\":%d}", u.PromptTokens, u.CompletionTokens, u.TotalTokens)
			}
			payload := fmt.Sprintf("data: {\"id\":\"mock-chat-stream-1\",\"object\":\"chat.completion.chunk\",\"created\":%d,\"model\":%q,\"choices\":[],\"usage\":%s}\n\n", mockCreatedUnix, model, usageJSON)
			_, _ = io.WriteString(w, payload)
		case "done":
			payload := fmt.Sprintf("data: {\"id\":\"mock-chat-stream-1\",\"object\":\"chat.completion.chunk\",\"created\":%d,\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":%q}]}\n\n", mockCreatedUnix, model, finishReason)
			_, _ = io.WriteString(w, payload)
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		case "finish":
			// finish_reason only — no [DONE]. Used to park wait_for_usage
			// behind post-finish comment heartbeats, or to test EOF-seal
			// after a trailing usage frame.
			payload := fmt.Sprintf("data: {\"id\":\"mock-chat-stream-1\",\"object\":\"chat.completion.chunk\",\"created\":%d,\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":%q}]}\n\n", mockCreatedUnix, model, finishReason)
			_, _ = io.WriteString(w, payload)
		case "comment":
			text := strings.TrimSpace(ch.Content)
			if text == "" {
				text = "keepalive"
			}
			_, _ = io.WriteString(w, ": "+text+"\n\n")
		case "done_marker":
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}
		if f != nil {
			f.Flush()
		}
		if spec.HangAfterChunk != nil && *spec.HangAfterChunk == i {
			hang := spec.HangForMs
			if hang <= 0 {
				hang = 20000
			}
			time.Sleep(time.Duration(hang) * time.Millisecond)
			return
		}
	}
}

func writeAnthropicStream(w http.ResponseWriter, sc Scenario, model, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(sc.statusCodeOr200())
	f, _ := w.(http.Flusher)
	if sc.FirstTokenDelayMs > 0 {
		time.Sleep(time.Duration(sc.FirstTokenDelayMs) * time.Millisecond)
	}
	u := sc.usageOrDefault()
	// Split Raw across Anthropic wire phases per spec
	// (docs.anthropic.com/en/api/messages-streaming):
	//   message_start.message.usage:
	//       input_tokens + cache_creation_input_tokens + cache_read_input_tokens
	//       (output_tokens is 0 at start)
	//   message_delta.usage:
	//       output_tokens (only). Cache fields are NOT repeated here in the
	//       official wire — Anthropic SSE emits them once on message_start.
	startUsageJSON, deltaUsageJSON := splitAnthropicRawUsage(u)
	// Anthropic Messages Streaming wire sequence per
	// docs.anthropic.com/en/api/messages-streaming:
	//   message_start → content_block_start(text) → content_block_delta(text_delta) →
	//   content_block_stop → message_delta → message_stop
	//
	// 2026-05-24 fix: previously this path skipped content_block_start and
	// content_block_stop. The official Anthropic SDK accumulates content blocks
	// into a slice indexed by the `index` field — without content_block_start
	// the slice is empty and content_block_delta lookup raises IndexError. The
	// SDK-compat suite (tests/anthropic/test_chat.py, test_streaming_tools.py,
	// test_json_mode.py) reliably tripped on this. The tool-use branch (see
	// writeAnthropicStreamTool below) already followed the canonical sequence;
	// only the plain-text path was non-conforming.
	emit := func(payload string) {
		_, _ = io.WriteString(w, "data: "+payload+"\n\n")
		if f != nil {
			f.Flush()
		}
	}
	if text == "" {
		text = "hello"
	}
	emit(fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_stream","model":%q,"usage":%s}}`, model, startUsageJSON))
	emit(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
	emit(fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, text))
	emit(`{"type":"content_block_stop","index":0}`)
	emit(fmt.Sprintf(`{"type":"message_delta","usage":%s,"delta":{"stop_reason":"end_turn"}}`, deltaUsageJSON))
	emit(`{"type":"message_stop"}`)
}

// writeAnthropicStreamTool emits the Anthropic SSE wire sequence for a tool
// use turn, per docs.anthropic.com/en/api/messages-streaming. The key wire
// property is that content_block_start carries `input: {}` as a placeholder
// and the actual JSON arguments arrive as multiple input_json_delta frames
// whose partial_json strings concatenate to a valid JSON object — clients
// MUST accumulate the strings, not merge into the empty {} placeholder.
// This is the BUG-FC-001 contract on the Anthropic side.
func writeAnthropicStreamTool(w http.ResponseWriter, sc Scenario, model, toolName string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(sc.statusCodeOr200())
	f, _ := w.(http.Flusher)
	if sc.FirstTokenDelayMs > 0 {
		time.Sleep(time.Duration(sc.FirstTokenDelayMs) * time.Millisecond)
	}
	u := sc.usageOrDefault()
	startUsageJSON, deltaUsageJSON := splitAnthropicRawUsage(u)
	if toolName == "" {
		toolName = "mock_tool"
	}
	write := func(event, data string) {
		_, _ = io.WriteString(w, fmt.Sprintf("event: %s\ndata: %s\n\n", event, data))
		if f != nil {
			f.Flush()
		}
	}
	write("message_start",
		fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_tool_mock_1","type":"message","role":"assistant","model":%q,"content":[],"stop_reason":null,"stop_sequence":null,"usage":%s}}`, model, startUsageJSON))
	write("content_block_start",
		fmt.Sprintf(`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_mock_1","name":%q,"input":{}}}`, toolName))
	// partial_json fragments — split mid-key/mid-value to mirror real model
	// output and force clients to accumulate before parsing.
	fragments := []string{`{\"ci`, `ty\":\"Tok`, `yo\"}`}
	for _, frag := range fragments {
		write("content_block_delta",
			fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"%s"}}`, frag))
	}
	write("content_block_stop", `{"type":"content_block_stop","index":0}`)
	write("message_delta",
		fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":%s}`, deltaUsageJSON))
	write("message_stop", `{"type":"message_stop"}`)
}

// splitAnthropicRawUsage projects a scenario Raw usage block into the two
// Anthropic SSE wire halves per Anthropic Messages Streaming spec:
//   - message_start.usage carries input-side fields (input_tokens,
//     cache_creation_input_tokens, cache_read_input_tokens, cache_creation
//     sub-object, server_tool_use, container_use_input_tokens) and
//     output_tokens=0
//   - message_delta.usage carries only output_tokens
//
// Falls back to scenario PromptTokens / CompletionTokens when Raw is absent.
func splitAnthropicRawUsage(u UsageSpec) (startJSON, deltaJSON string) {
	if len(u.Raw) == 0 {
		startJSON = fmt.Sprintf("{\"input_tokens\":%d,\"output_tokens\":0}", u.PromptTokens)
		deltaJSON = fmt.Sprintf("{\"output_tokens\":%d}", u.CompletionTokens)
		return
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(u.Raw, &raw); err != nil {
		startJSON = fmt.Sprintf("{\"input_tokens\":%d,\"output_tokens\":0}", u.PromptTokens)
		deltaJSON = fmt.Sprintf("{\"output_tokens\":%d}", u.CompletionTokens)
		return
	}
	// Anthropic input-side fields go on message_start.
	startFields := map[string]json.RawMessage{
		"output_tokens": json.RawMessage("0"),
	}
	for _, k := range []string{"input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens", "cache_creation", "server_tool_use", "container_use_input_tokens", "service_tier"} {
		if v, ok := raw[k]; ok {
			startFields[k] = v
		}
	}
	if startBytes, err := json.Marshal(startFields); err == nil {
		startJSON = string(startBytes)
	} else {
		startJSON = fmt.Sprintf("{\"input_tokens\":%d,\"output_tokens\":0}", u.PromptTokens)
	}
	// message_delta carries only output_tokens (per Anthropic SSE spec).
	if v, ok := raw["output_tokens"]; ok {
		deltaJSON = fmt.Sprintf("{\"output_tokens\":%s}", string(v))
	} else {
		deltaJSON = fmt.Sprintf("{\"output_tokens\":%d}", u.CompletionTokens)
	}
	return
}

func writeGeminiStream(w http.ResponseWriter, sc Scenario) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(sc.statusCodeOr200())
	f, _ := w.(http.Flusher)
	if sc.FirstTokenDelayMs > 0 {
		time.Sleep(time.Duration(sc.FirstTokenDelayMs) * time.Millisecond)
	}
	_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hello\"}]}}]}\n\n")
	if f != nil {
		f.Flush()
	}
	u := sc.usageOrDefault()
	usageJSON := ""
	if len(u.Raw) > 0 {
		usageJSON = string(u.Raw)
	} else {
		usageJSON = fmt.Sprintf("{\"promptTokenCount\":%d,\"candidatesTokenCount\":%d,\"totalTokenCount\":%d}", u.PromptTokens, u.CompletionTokens, u.TotalTokens)
	}
	_, _ = io.WriteString(w, fmt.Sprintf("data: {\"candidates\":[{\"finishReason\":\"STOP\"}],\"usageMetadata\":%s}\n\n", usageJSON))
	if f != nil {
		f.Flush()
	}
}

func parseGeminiPath(path string) (string, bool) {
	rest := strings.TrimPrefix(path, "/gemini/v1beta/models/")
	stream := strings.HasSuffix(rest, ":streamGenerateContent")
	if idx := strings.Index(rest, ":"); idx > 0 {
		rest = rest[:idx]
	}
	return "gemini/" + rest, stream
}

func recordRequest(state *State, provider, model string, r *http.Request, body []byte) {
	headers := make(map[string]string)
	for k, vals := range r.Header {
		if len(vals) > 0 {
			headers[k] = vals[0]
		}
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	state.requests = append(state.requests, RequestRecord{
		Time:     time.Now(),
		Provider: provider,
		Model:    model,
		Path:     r.URL.Path,
		Headers:  headers,
		Body:     string(body),
	})
}

func mustReadBody(r *http.Request) []byte {
	defer r.Body.Close()
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	return body
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s Scenario) statusCodeOr200() int {
	if s.StatusCode == 0 {
		return http.StatusOK
	}
	return s.StatusCode
}

func (s Scenario) usageOrDefault() UsageSpec {
	if s.Usage != nil {
		return *s.Usage
	}
	return UsageSpec{PromptTokens: 10, CompletionTokens: 20, TotalTokens: 30}
}

func (s Scenario) streamOrDefault() StreamSpec {
	if s.Stream != nil {
		return *s.Stream
	}
	return StreamSpec{
		ChunkIntervalMs: 10,
		Chunks: []StreamChunk{
			{Type: "delta", Content: "hello"},
			{Type: "usage"},
			{Type: "done"},
		},
	}
}

func streamHasToolCallDelta(s *StreamSpec) bool {
	if s == nil {
		return false
	}
	for _, ch := range s.Chunks {
		if ch.Type == "tool_call_delta" {
			return true
		}
	}
	return false
}

func effectiveOpenAIFinishReason(maxTokens, maxCompletion int) string {
	limit := maxTokens
	if limit <= 0 {
		limit = maxCompletion
	}
	if limit > 0 && limit <= 80 {
		return "length"
	}
	return "stop"
}

func embeddingInputCount(raw json.RawMessage) int {
	if len(raw) == 0 || string(raw) == "null" {
		return 0
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return 1
	}
	var arr []string
	if err := json.Unmarshal(raw, &arr); err == nil {
		return len(arr)
	}
	return 1
}

func mockEmbedding(format string, dimensions int) any {
	values := make([]float64, dimensions)
	for i := range values {
		values[i] = float64(i+1) / 10.0
	}
	if strings.EqualFold(strings.TrimSpace(format), "base64") {
		raw := make([]byte, dimensions)
		for i := range raw {
			raw[i] = byte((i + 1) % 251)
		}
		return base64.StdEncoding.EncodeToString(raw)
	}
	return values
}

func anthropicMockText(messages []struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if !strings.EqualFold(messages[i].Role, "user") {
			continue
		}
		text := anthropicContentText(messages[i].Content)
		if strings.Contains(strings.ToLower(text), "what's my name") || strings.Contains(strings.ToLower(text), "what is my name") {
			return "Your name is Bob."
		}
		break
	}
	return "hello from mockllm"
}

func anthropicContentText(content any) string {
	switch v := content.(type) {
	case string:
		return v
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			block, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if text, _ := block["text"].(string); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, " ")
	default:
		return ""
	}
}

func intMax(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func stringValue(v any) string {
	s, _ := v.(string)
	return s
}

func schemaObject(v any) map[string]any {
	obj, _ := v.(map[string]any)
	if schema, _ := obj["schema"].(map[string]any); len(schema) > 0 {
		return schema
	}
	return obj
}

func mockJSONStringForSchema(schema map[string]any) string {
	if len(schema) == 0 {
		return `{"ok":true}`
	}
	raw, err := json.Marshal(mockJSONValueForSchema(schema))
	if err != nil {
		return `{"ok":true}`
	}
	return string(raw)
}

func mockJSONValueForSchema(spec map[string]any) any {
	typ := strings.TrimSpace(strings.ToLower(stringValue(spec["type"])))
	switch typ {
	case "array":
		itemSpec, _ := spec["items"].(map[string]any)
		return []any{mockJSONValueForSchema(itemSpec)}
	case "string":
		return "mock-string"
	case "number":
		return 0.91
	case "integer":
		return 7
	case "boolean":
		return true
	case "object", "":
		props, _ := spec["properties"].(map[string]any)
		if len(props) == 0 {
			return map[string]any{"ok": true}
		}
		out := make(map[string]any, len(props))
		for name, rawProp := range props {
			propSpec, _ := rawProp.(map[string]any)
			out[name] = mockJSONValueForSchema(propSpec)
		}
		return out
	default:
		return "mock-value"
	}
}

func openAIToolChoice(raw json.RawMessage) (bool, string) {
	if len(raw) == 0 || string(raw) == "null" {
		return false, ""
	}
	var mode string
	if err := json.Unmarshal(raw, &mode); err == nil {
		return strings.EqualFold(mode, "required"), ""
	}
	var obj struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return false, ""
	}
	if strings.EqualFold(obj.Type, "function") {
		return true, obj.Function.Name
	}
	return strings.EqualFold(obj.Type, "required"), obj.Function.Name
}

func firstOpenAIToolName(tools []struct {
	Type     string `json:"type"`
	Function struct {
		Name string `json:"name"`
	} `json:"function"`
}) string {
	for _, tool := range tools {
		if strings.TrimSpace(tool.Function.Name) != "" {
			return tool.Function.Name
		}
	}
	return "mock_tool"
}

func anthropicToolChoiceForcesTool(raw json.RawMessage) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	var obj struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return false
	}
	return strings.EqualFold(obj.Type, "any") || strings.EqualFold(obj.Type, "tool")
}

func firstAnthropicToolName(tools []struct {
	Name string `json:"name"`
}) string {
	for _, tool := range tools {
		if strings.TrimSpace(tool.Name) != "" {
			return tool.Name
		}
	}
	return "mock_tool"
}

func hasAnthropicJSONSchemaOutput(raw json.RawMessage) bool {
	return len(anthropicOutputSchema(raw)) > 0
}

func anthropicOutputSchema(raw json.RawMessage) map[string]any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil
	}
	format, _ := obj["format"].(map[string]any)
	if !strings.EqualFold(stringValue(format["type"]), "json_schema") {
		return nil
	}
	schema, _ := format["schema"].(map[string]any)
	return schema
}
