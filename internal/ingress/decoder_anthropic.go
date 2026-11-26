package ingress

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

// anthropicRequest is the Anthropic Messages API request format.
// Design ref: 网关接口规范.md — Anthropic /v1/messages
type anthropicRequest struct {
	Model         string            `json:"model"`
	Messages      []anthropicMsg    `json:"messages"`
	MaxTokens     int               `json:"max_tokens"`
	System        json.RawMessage   `json:"system,omitempty"` // string or array
	Temperature   *float64          `json:"temperature,omitempty"`
	TopP          *float64          `json:"top_p,omitempty"`
	TopK          *int              `json:"top_k,omitempty"`
	StopSequences []string          `json:"stop_sequences,omitempty"`
	Stream        bool              `json:"stream,omitempty"`
	Tools         json.RawMessage   `json:"tools,omitempty"`
	ToolChoice    json.RawMessage   `json:"tool_choice,omitempty"`
	OutputConfig  json.RawMessage   `json:"output_config,omitempty"`
	Thinking      json.RawMessage   `json:"thinking,omitempty"` // extended thinking: {"type":"enabled","budget_tokens":N}
	Metadata      map[string]string `json:"metadata,omitempty"`
}

type anthropicMsg struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"` // string or array of content blocks
}

// DecodeAnthropicRequest parses an Anthropic /v1/messages request into StandardRequest.
// Design ref: 网关接口规范.md — Anthropic protocol entry point
func DecodeAnthropicRequest(r *http.Request, timeoutMs ...int) (*model.RequestContext, error) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, model.ErrPayloadTooLarge
		}
		return nil, model.ErrInvalidJSON
	}

	var req anthropicRequest
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawFields); err != nil {
		return nil, model.ErrInvalidJSON
	}
	if _, ok := rawFields["stream_options"]; ok {
		return nil, &model.APIError{
			HTTPStatus: 400,
			Type:       "invalid_request_error",
			Code:       "unsupported_anthropic_bridge_field",
			Message:    "stream_options is not supported by Anthropic Messages",
			Param:      "stream_options",
		}
	}
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, model.ErrInvalidJSON
	}

	if req.Model == "" {
		return nil, model.ErrMissingModel
	}
	if len(req.Messages) == 0 {
		return nil, model.ErrMissingMessages
	}
	if req.MaxTokens <= 0 {
		return nil, model.ErrMissingMaxTokens // Anthropic Messages API requires max_tokens
	}

	// Convert Anthropic messages → StandardMessage
	var stdMsgs []model.StandardMessage

	// System message: if present, insert as first message
	if len(req.System) > 0 {
		// System can be string or array — store as-is in Content
		stdMsgs = append(stdMsgs, model.StandardMessage{
			Role:    "system",
			Content: req.System,
		})
	}

	for _, msg := range req.Messages {
		stdMsgs = append(stdMsgs, model.StandardMessage{
			Role:    msg.Role,
			Content: msg.Content,
		})
	}

	// Build StandardRequest
	std := &model.StandardRequest{
		Model:                      req.Model,
		Messages:                   stdMsgs,
		MaxTokens:                  req.MaxTokens,
		Temperature:                req.Temperature,
		TopP:                       req.TopP,
		TopK:                       req.TopK,
		Stream:                     req.Stream,
		Stop:                       req.StopSequences,
		ToolChoice:                 req.ToolChoice,
		ResponseFormat:             req.OutputConfig,
		Thinking:                   req.Thinking,
		Metadata:                   req.Metadata,
		AnthropicRawTopLevelFields: cloneAnthropicRawTopLevelFields(rawFields),
	}
	if userID := strings.TrimSpace(req.Metadata["user_id"]); userID != "" {
		std.User = userID
	}

	if len(req.Tools) > 0 {
		tools, err := normalizeAnthropicStandardTools(req.Tools)
		if err != nil {
			var apiErr *model.APIError
			if errors.As(err, &apiErr) {
				return nil, apiErr
			}
			return nil, &model.APIError{
				HTTPStatus: 400,
				Type:       "invalid_request_error",
				Code:       "invalid_param",
				Message:    "tools field is not valid JSON",
				Param:      "tools",
			}
		}
		std.Tools = tools
	}

	timeout := 60000
	if len(timeoutMs) > 0 && timeoutMs[0] > 0 {
		timeout = timeoutMs[0]
	}
	rc := model.NewRequestContext(timeout)
	applyHTTPMetadata(rc, r)
	rc.InboundProtocol = "anthropic"
	rc.ResponseContract = model.ResponseContractAnthropic
	rc.Model = req.Model
	rc.Stream = req.Stream
	rc.MaxTokens = req.MaxTokens
	rc.BodySize = len(data)
	rc.RawBody = data
	rc.Std = std
	rc.SetVendorExtra("cache_write_ttl", detectCacheWriteTTL(data))
	// 2026-05-25: surface client-sent cache_control hints so oncall can
	// answer "did the client even ask for caching" before chasing why
	// the upstream usage shows cache_creation/cache_read=0. Lightweight
	// byte-scan — no JSON re-parse, just count occurrences of the literal
	// "cache_control" key. The exact positions (system / messages / tools)
	// can be recovered from the request body if needed; this log only
	// answers the binary "client did/didn't request caching" question
	// and how many spots they tagged. See 2026-05-25 缓存命中测试报告
	// follow-up: most "missing cache_*_input_tokens" reports actually
	// trace back to the client never having sent cache_control.
	// 2026-05-26: hot-path slog.Debug 关闭。
	// if cacheControlOccurrences := bytes.Count(data, []byte(`"cache_control"`)); cacheControlOccurrences > 0 {
	// 	slog.Debug("anthropic inbound cache_control hint",
	// 		"request_id", rc.RequestID,
	// 		"client_request_id", rc.ClientRequestID,
	// 		"occurrences", cacheControlOccurrences,
	// 	)
	// }
	// BUG-5: capture the client-sent anthropic-beta header so routing.Planner
	// can lift it onto plan.ClientAnthropicBeta. The Anthropic adapter unions
	// it with plan.AnthropicBeta (platform-forced) on the outbound request —
	// clients can add betas (e.g. anthropic-python prompt-caching helper) but
	// cannot remove platform-mandated flags. Empty string = client didn't ask.
	if beta := strings.TrimSpace(r.Header.Get("anthropic-beta")); beta != "" {
		rc.SetVendorExtra("client_anthropic_beta", beta)
	}

	rc.Hints = BuildAnthropicHintsFromDecoded(std)

	rc.CallType = "chat"
	populateClientContext(r, rc)
	populateStdContext(rc)

	// BUG-2: range-check numeric parameters. Anthropic profile caps
	// temperature at [0, 1] (NOT [0, 2] like OpenAI/Gemini).
	if err := ValidateStandardRequest(std, NumericProfileAnthropic); err != nil {
		return nil, err
	}

	return rc, nil
}

func cloneAnthropicRawTopLevelFields(fields map[string]json.RawMessage) map[string]json.RawMessage {
	if len(fields) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage, len(fields))
	for key, value := range fields {
		out[key] = append(json.RawMessage(nil), value...)
	}
	return out
}

func normalizeAnthropicStandardTools(raw json.RawMessage) ([]model.StandardTool, error) {
	var rawTools []json.RawMessage
	if err := json.Unmarshal(raw, &rawTools); err != nil {
		return nil, err
	}

	out := make([]model.StandardTool, 0, len(rawTools))
	for i, rawTool := range rawTools {
		var head struct {
			Type         string              `json:"type"`
			Name         string              `json:"name"`
			Description  string              `json:"description,omitempty"`
			InputSchema  json.RawMessage     `json:"input_schema,omitempty"`
			Function     *model.ToolFunction `json:"function,omitempty"`
			CacheControl json.RawMessage     `json:"cache_control,omitempty"`
		}
		if err := json.Unmarshal(rawTool, &head); err != nil {
			return nil, err
		}
		if head.Type == "function" {
			if head.Function == nil {
				param := "tools[" + strconv.Itoa(i) + "].function"
				return nil, invalidParam(param, param+" is required when tools[].type is function")
			}
			if strings.TrimSpace(head.Function.Name) == "" {
				param := "tools[" + strconv.Itoa(i) + "].function.name"
				return nil, invalidParam(param, param+" is required")
			}
			out = append(out, model.StandardTool{
				Type:                  "function",
				Function:              *head.Function,
				AnthropicCacheControl: append(json.RawMessage(nil), head.CacheControl...),
			})
			continue
		}
		if head.Type != "" {
			rawCopy := append(json.RawMessage(nil), rawTool...)
			out = append(out, model.StandardTool{
				Type: head.Type,
				Raw:  rawCopy,
			})
			continue
		}
		if strings.TrimSpace(head.Name) == "" {
			param := "tools[" + strconv.Itoa(i) + "].name"
			return nil, invalidParam(param, param+" is required")
		}
		out = append(out, model.StandardTool{
			Type: "function",
			Function: model.ToolFunction{
				Name:        head.Name,
				Description: head.Description,
				Parameters:  head.InputSchema,
			},
			AnthropicCacheControl: append(json.RawMessage(nil), head.CacheControl...),
		})
	}
	return out, nil
}
