package upstream

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// prepareOpenAIStreamingUsageRequest is the single post-build request-shaping
// seam for native chat, adapter, bridge, and raw fast-path requests. It runs
// after the concrete http.Request exists and before raw-body capture / network
// send, so no construction path can silently bypass the metering policy.
//
// The return value tells the response loop whether the client explicitly opted
// into seeing usage chunks. Metering always consumes provider usage internally;
// for absent/empty/false client preferences, the downstream usage field/chunk
// is removed while [DONE] remains untouched.
func prepareOpenAIStreamingUsageRequest(req *http.Request, plan model.AttemptPlan, rc *model.RequestContext) (bool, error) {
	suppressClientUsage := shouldSuppressOpenAIUsageForClient(rc)
	if !shouldForceOpenAIStreamingUsage(plan, rc) {
		return suppressClientUsage, nil
	}
	if clientAlreadyRequestedIncludeUsage(rc) {
		return suppressClientUsage, nil
	}
	if req == nil || req.Body == nil {
		return suppressClientUsage, fmt.Errorf("openai streaming usage injection requires request body")
	}

	body, err := io.ReadAll(req.Body)
	if err != nil {
		return suppressClientUsage, fmt.Errorf("read upstream request for streaming usage injection: %w", err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(body, &wire); err != nil {
		return suppressClientUsage, fmt.Errorf("decode upstream request for streaming usage injection: %w", err)
	}

	streamOptions := make(map[string]json.RawMessage)
	if raw, ok := wire["stream_options"]; ok && len(bytes.TrimSpace(raw)) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if err := json.Unmarshal(raw, &streamOptions); err != nil {
			return suppressClientUsage, fmt.Errorf("decode upstream stream_options for usage injection: %w", err)
		}
	}
	streamOptions["include_usage"] = json.RawMessage("true")
	rawStreamOptions, err := json.Marshal(streamOptions)
	if err != nil {
		return suppressClientUsage, fmt.Errorf("encode upstream stream_options for usage injection: %w", err)
	}
	wire["stream_options"] = rawStreamOptions
	shaped, err := json.Marshal(wire)
	if err != nil {
		return suppressClientUsage, fmt.Errorf("encode upstream request for streaming usage injection: %w", err)
	}

	req.Body = io.NopCloser(bytes.NewReader(shaped))
	req.ContentLength = int64(len(shaped))
	return suppressClientUsage, nil
}

func shouldForceOpenAIStreamingUsage(plan model.AttemptPlan, rc *model.RequestContext) bool {
	if rc == nil || !rc.Stream || plan.OutboundSpec == nil {
		return false
	}
	if plan.OutboundSpec.StreamingUsageSupport != model.StreamingUsageSupportSupported {
		return false
	}
	// Capability + OpenAI wire only. Doubao (/api/v3/...) and Zhipu
	// (/api/paas/v4/...) share the OpenAI body/SSE dialect; gating on
	// PathTemplate == "/chat/completions" dropped those bindings and
	// silently skipped include_usage.
	return bindingspec.WireProfileForProtocol(plan.OutboundSpec.OutboundProtocol) == bindingspec.OutboundOpenAI
}

func clientAlreadyRequestedIncludeUsage(rc *model.RequestContext) bool {
	include, ok := clientIncludeUsagePreference(rc)
	return ok && include
}

func clientIncludeUsagePreference(rc *model.RequestContext) (include bool, ok bool) {
	if rc == nil || rc.Std == nil || len(rc.Std.StreamOptions) == 0 {
		return false, false
	}
	var streamOptions struct {
		IncludeUsage *bool `json:"include_usage"`
	}
	if err := json.Unmarshal(rc.Std.StreamOptions, &streamOptions); err != nil || streamOptions.IncludeUsage == nil {
		return false, false
	}
	return *streamOptions.IncludeUsage, true
}

func looksLikeStreamOptionsReject(status int, body []byte) bool {
	if status < 400 || status >= 500 || len(body) == 0 {
		return false
	}
	lower := bytes.ToLower(body)
	return bytes.Contains(lower, []byte("stream_options")) || bytes.Contains(lower, []byte("include_usage"))
}

func shouldSuppressOpenAIUsageForClient(rc *model.RequestContext) bool {
	if rc == nil || rc.InboundProtocol != bindingspec.InboundOpenAI ||
		rc.RequestContract != bindingspec.ContractChatCompletions || !rc.Stream {
		return false
	}
	if rc.Std == nil || len(rc.Std.StreamOptions) == 0 {
		return true
	}
	var streamOptions struct {
		IncludeUsage *bool `json:"include_usage"`
	}
	if err := json.Unmarshal(rc.Std.StreamOptions, &streamOptions); err != nil || streamOptions.IncludeUsage == nil {
		return true
	}
	return !*streamOptions.IncludeUsage
}

// openAIDataHasSettleableUsage mirrors new-api OaiStreamHandler's second-last
// frame guard: prompt_tokens > 0 and (completion_tokens > 0 || total_tokens > 0).
func openAIDataHasSettleableUsage(data []byte) bool {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return false
	}
	var envelope struct {
		Usage *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
			InputTokens      int `json:"input_tokens"`
			OutputTokens     int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.Usage == nil {
		return false
	}
	u := envelope.Usage
	prompt := u.PromptTokens
	if prompt == 0 {
		prompt = u.InputTokens
	}
	completion := u.CompletionTokens
	if completion == 0 {
		completion = u.OutputTokens
	}
	return prompt > 0 && (completion > 0 || u.TotalTokens > 0)
}

// recoverOpenAIUsageFromSecondLastFrame ports new-api's secondLastStreamData
// fallback: some domestic compatible gateways attach the cumulative usage
// object on the penultimate SSE data frame and follow with an empty/partial
// final frame. When the last frame is not settleable, re-apply the prior
// frame so metering does not fall through to estimated.
//
// Returns true when prevData was re-applied as provider authority.
func recoverOpenAIUsageFromSecondLastFrame(rc *model.RequestContext, upstreamProtocol string, lastData, prevData []byte) bool {
	if rc == nil || bindingspec.WireProfileForProtocol(upstreamProtocol) != bindingspec.OutboundOpenAI {
		return false
	}
	if openAIDataHasSettleableUsage(lastData) {
		return false
	}
	if !openAIDataHasSettleableUsage(prevData) {
		return false
	}
	// Bypass the SSETerminalFrameSeen guard in parseOpenAIStreamChunk: recovery
	// runs after the loop and must be allowed to restore a complete snapshot
	// that a trailing empty/partial frame may have invalidated.
	wasTerminal := rc.SSETerminalFrameSeen
	rc.SSETerminalFrameSeen = false
	parseOpenAIStreamChunk(prevData, rc)
	rc.SSETerminalFrameSeen = wasTerminal
	if rc.TokenSource != "provider" || rc.ProviderUsage == nil || !rc.ProviderUsage.IsCompleteAndValid() {
		return false
	}
	slog.Info("openai stream usage recovered from second-last SSE frame",
		"request_id", rc.RequestID,
		"provider_id", rc.ProviderID,
		"prompt_tokens", rc.InputTokens,
		"completion_tokens", rc.OutputTokens,
		"total_tokens", rc.TotalTokens,
	)
	return true
}

// finalizeOpenAIStreamUsageAuthority runs once after every Stream exit. A
// usage object observed before EOF is not terminal provider authority unless
// the same attempt also emitted the OpenAI protocol terminator. This prevents
// a half-closed stream from being mislabeled provider merely because an
// intermediate/provider-specific usage frame happened to arrive.
//
// SSETerminalFrameSeen alone is sufficient — including when StreamEndReason
// remains idle/hard/parked after short-tail drain recovered [DONE] without
// rewriting the causal end reason (H2). Incomplete provider claims are
// stripped and re-estimated via applyStreamedTokenFallback (byte/4,
// TokenSource=estimated). Already-settleable estimated labels are left alone.
func finalizeOpenAIStreamUsageAuthority(rc *model.RequestContext, upstreamProtocol string) {
	if rc == nil || bindingspec.WireProfileForProtocol(upstreamProtocol) != bindingspec.OutboundOpenAI {
		return
	}
	if rc.TokenSource != "provider" {
		return
	}
	if rc.SSETerminalFrameSeen {
		return
	}
	// Revoke unconfirmed completion authority only. Prompt tokens already
	// observed on the wire stay — wiping them here is the 连坐 that made
	// Billing protective-zero a real input. Same shape as
	// stripRejectedDrainedProviderUsage.
	prevIn, prevOut, prevTotal := rc.InputTokens, rc.OutputTokens, rc.TotalTokens
	slog.Warn("openai stream usage stripped: provider claim without terminal frame",
		"request_id", rc.RequestID,
		"client_request_id", rc.ClientRequestID,
		"key_id", rc.KeyID,
		"provider_id", rc.ProviderID,
		"stream_end_reason", rc.StreamEndReason,
		"had_prompt_tokens", prevIn,
		"had_completion_tokens", prevOut,
		"had_total_tokens", prevTotal,
		"reason", "openai_stream_missing_terminal",
	)
	rc.TokenSource = ""
	rc.OutputTokenSource = ""
	rc.TotalTokens = 0
	rc.OutputTokens = 0
	if rc.InputTokens > 0 {
		rc.InputTokenSource = "provider"
	} else {
		rc.InputTokenSource = ""
	}
	if rc.ProviderUsage != nil {
		rc.ProviderUsage.ProviderUsageComplete = false
		rc.ProviderUsage.InvalidReason = "openai_stream_missing_terminal"
	}
	if rc.SSETerminalUsage != nil {
		rc.SSETerminalUsage.ProviderUsageComplete = false
		if rc.SSETerminalUsage.InvalidReason == "" {
			rc.SSETerminalUsage.InvalidReason = "openai_stream_missing_terminal"
		}
	}
	applyStreamedTokenFallback(rc)
}

// filterOpenAIUsageForClient removes provider usage from a client-visible
// OpenAI Chat SSE frame after the original frame has already been parsed for
// metering and raw upstream evidence. Official usage-only frames (choices=[])
// are consumed entirely; providers that attach usage to a non-empty final
// choices frame keep the semantic choices while only the usage key is removed.
func filterOpenAIUsageForClient(event []byte) ([]byte, bool, error) {
	data, ok := extractSSEDataPayload(event)
	if !ok || bytes.Equal(data, []byte("[DONE]")) {
		return event, false, nil
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(data, &payload); err != nil {
		return event, false, nil
	}
	if _, ok := payload["usage"]; !ok {
		return event, false, nil
	}

	if rawChoices, ok := payload["choices"]; ok {
		var choices []json.RawMessage
		if json.Unmarshal(rawChoices, &choices) == nil && len(choices) == 0 {
			return nil, true, nil
		}
	}
	delete(payload, "usage")
	filtered, err := json.Marshal(payload)
	if err != nil {
		return event, false, err
	}
	return replaceSSEDataPayload(event, filtered), false, nil
}

func replaceSSEDataPayload(event, payload []byte) []byte {
	lines := bytes.SplitAfter(event, []byte("\n"))
	var out bytes.Buffer
	replaced := false
	for _, line := range lines {
		content := bytes.TrimSuffix(line, []byte("\n"))
		lineEnding := line[len(content):]
		trimmed := bytes.TrimSuffix(content, []byte("\r"))
		if bytes.HasPrefix(trimmed, []byte("data:")) {
			if replaced {
				continue
			}
			out.WriteString("data: ")
			out.Write(payload)
			out.Write(lineEnding)
			replaced = true
			continue
		}
		out.Write(line)
	}
	return out.Bytes()
}
