package response

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// gatewayMessageID returns an Anthropic-shaped message identifier
// derived from rc.RequestID. Deterministic per request so retries /
// multiple filtered chunks of the same response surface the same id.
// Falls back to a fresh UUID when rc is missing, which only happens
// in test edge paths — production always carries a request id.
//
// #50 2026-05-26.
func gatewayMessageID(rc *model.RequestContext) string {
	if rc != nil && rc.RequestID != "" {
		return "msg_" + rc.RequestID
	}
	return "msg_" + uuid.NewString()
}

// anonymizeUpstreamErrorMessage rewrites a Go net/http error string into a
// stable, supply-chain-safe phrasing for customer-facing responses. Used
// when DisclosurePolicy hides upstream details (anonymized mode).
//
// Input shapes (from net/http error formatting):
//
//	`Post "http://18.141.210.162:3000/api/v1/...": context deadline exceeded`
//	`Post "http://gw.example/...": dial tcp 1.2.3.4:443: connect: connection refused`
//	`Post "https://api.openai.com/v1/...": EOF`
//
// All of these carry the upstream URL/IP/port as a quoted token; we
// cannot let them through to anonymized customers. The fallback maps
// the underlying error class (timeout / refused / EOF / etc) to a
// stable customer-facing message keyed on rough heuristics on the raw
// string — net/http error types aren't typed in a way we can
// errors.Is on at this layer.
//
// rawMsg may be empty (no underlying error) — in that case we return
// the standard HTTP status text.
func anonymizeUpstreamErrorMessage(rawMsg string, statusCode int) string {
	low := strings.ToLower(rawMsg)
	switch {
	case strings.Contains(low, "context deadline exceeded"),
		strings.Contains(low, "client.timeout exceeded"):
		return "Upstream request timed out"
	case strings.Contains(low, "connection refused"):
		return "Upstream connection refused"
	case strings.Contains(low, "no such host"):
		return "Upstream host unreachable"
	case strings.Contains(low, "tls handshake"):
		return "Upstream TLS handshake failed"
	case strings.Contains(low, "eof"):
		return "Upstream closed connection unexpectedly"
	case rawMsg == "":
		return "Upstream returned " + http.StatusText(statusCode)
	default:
		// Generic fallback. We don't pass through the raw message
		// because it almost always contains the URL.
		return "Upstream request failed"
	}
}

// disclosure_filter applies the resolved disclosure policy to a successful
// response body (or per-chunk SSE payload). Two transforms today:
//
//  1. system_fingerprint stripping — when the policy disallows passing
//     it through, we delete the field entirely. This field is OpenAI-
//     specific and identifies upstream provider on every successful
//     response, making it the single biggest leak in resale mode.
//
//  2. model field rewriting — per ModelFieldStrategy:
//     "echo_upstream"  → keep upstream's value (default debug behavior)
//     "echo_logical"   → replace with the customer's logical model name
//     "redact"         → set to empty string
//     The customer otherwise sees the upstream's specific model version
//     (e.g. "gpt-4-0613" or "claude-3-opus-20240229") which fingerprints
//     the provider via naming convention alone.
//
// Both filters are best-effort: if the body isn't valid JSON or marshal
// fails, we return the original bytes unchanged so the customer's call
// doesn't break. Worst case is "leak persists", not "request fails".
//
// The filter is a no-op when the policy is fully transparent
// (PassThroughSystemFingerprint=true && ModelFieldStrategy=="echo_upstream"),
// which is the debug/transparent preset case — short-circuit for hot path.

// FilterJSONResponseBody applies disclosure rules to a successful JSON
// response body and returns the (possibly rewritten) bytes.
func FilterJSONResponseBody(body []byte, rc *model.RequestContext, d configsync.ResolvedDisclosure) []byte {
	if d.PassThroughSystemFingerprint && d.ModelFieldStrategy == "echo_upstream" {
		return body
	}
	if len(body) == 0 {
		return body
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return body
	}

	mutated := false
	if !d.PassThroughSystemFingerprint {
		if _, ok := obj["system_fingerprint"]; ok {
			delete(obj, "system_fingerprint")
			mutated = true
		}
	}
	if newModel, replace := rewriteModelField(obj, rc, d); replace {
		v, err := json.Marshal(newModel)
		if err == nil {
			obj["model"] = v
			mutated = true
		}
	}
	// #50: Anthropic non-stream response carries the upstream message
	// identifier at top-level `id` (e.g. msg_01XXX). Resale / multi-
	// tenant clients can fingerprint the upstream vendor from the id
	// prefix alone. Rewrite when policy is non-transparent. Detected
	// via `type:"message"` so non-Anthropic shapes (OpenAI chat
	// completions don't have `type:"message"` at root) aren't touched.
	if isAnthropicMessageBody(obj) {
		if _, hasID := obj["id"]; hasID {
			if v, err := json.Marshal(gatewayMessageID(rc)); err == nil {
				obj["id"] = v
				mutated = true
			}
		}
	}
	if !mutated {
		return body
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

// isAnthropicMessageBody reports whether the top-level JSON object
// looks like an Anthropic non-stream response (has `type:"message"`).
// OpenAI chat-completions, Gemini, and other shapes don't carry this
// type tag, so the check is a narrow discriminator.
func isAnthropicMessageBody(obj map[string]json.RawMessage) bool {
	rawType, ok := obj["type"]
	if !ok {
		return false
	}
	return string(rawType) == `"message"`
}

// FilterSSEChunkData applies the same rules to one SSE event's data
// payload. SSE chunks usually carry only `delta.content` after the
// first chunk, so model + system_fingerprint may be absent — we still
// run the same logic; missing fields are harmless. Special token
// "[DONE]" and JSON parse failures pass through unchanged.
func FilterSSEChunkData(payload []byte, rc *model.RequestContext, d configsync.ResolvedDisclosure) []byte {
	if d.PassThroughSystemFingerprint && d.ModelFieldStrategy == "echo_upstream" {
		return payload
	}
	if len(payload) == 0 {
		return payload
	}
	// "[DONE]" sentinel — never rewrite
	if len(payload) >= 6 && string(payload[:6]) == "[DONE]" {
		return payload
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(payload, &obj); err != nil {
		return payload
	}

	mutated := false
	if !d.PassThroughSystemFingerprint {
		if _, ok := obj["system_fingerprint"]; ok {
			delete(obj, "system_fingerprint")
			mutated = true
		}
	}
	if newModel, replace := rewriteModelField(obj, rc, d); replace {
		v, err := json.Marshal(newModel)
		if err == nil {
			obj["model"] = v
			mutated = true
		}
	}
	// #50: Anthropic message_start chunks carry the upstream
	// identifier nested at `message.id` and the upstream model at
	// `message.model`. The top-level rewriters above don't see these.
	// Detect message_start via the type tag and rewrite the nested
	// object in place when policy is non-transparent.
	if isAnthropicMessageStartChunk(obj) {
		if newMsgRaw, changed := rewriteAnthropicNestedMessage(obj["message"], rc, d); changed {
			obj["message"] = newMsgRaw
			mutated = true
		}
	}
	if !mutated {
		return payload
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return payload
	}
	return out
}

// isAnthropicMessageStartChunk reports whether an SSE data payload is
// the Anthropic message_start frame. Narrow discriminator so
// content_block_delta / message_delta / etc. are no-op.
func isAnthropicMessageStartChunk(obj map[string]json.RawMessage) bool {
	rawType, ok := obj["type"]
	if !ok {
		return false
	}
	if string(rawType) != `"message_start"` {
		return false
	}
	_, hasMessage := obj["message"]
	return hasMessage
}

// rewriteAnthropicNestedMessage applies id + model rewrites to the
// nested message object inside an Anthropic SSE message_start frame.
// Returns (newRaw, true) when the object was rewritten.
func rewriteAnthropicNestedMessage(raw json.RawMessage, rc *model.RequestContext, d configsync.ResolvedDisclosure) (json.RawMessage, bool) {
	if len(raw) == 0 {
		return raw, false
	}
	var msg map[string]json.RawMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return raw, false
	}
	mutated := false
	if _, hasID := msg["id"]; hasID {
		if v, err := json.Marshal(gatewayMessageID(rc)); err == nil {
			msg["id"] = v
			mutated = true
		}
	}
	if newModel, replace := rewriteModelField(msg, rc, d); replace {
		if v, err := json.Marshal(newModel); err == nil {
			msg["model"] = v
			mutated = true
		}
	}
	if !mutated {
		return raw, false
	}
	out, err := json.Marshal(msg)
	if err != nil {
		return raw, false
	}
	return out, true
}

// rewriteModelField returns (newValue, true) when the model field
// should be rewritten on the response body, or ("", false) when it
// should be left alone. echo_upstream and any unknown strategy fall
// through to "leave alone" so we never accidentally redact in a
// misconfigured state. Also returns false when the original body has
// no `model` key at all (no point inserting one).
func rewriteModelField(obj map[string]json.RawMessage, rc *model.RequestContext, d configsync.ResolvedDisclosure) (string, bool) {
	if _, exists := obj["model"]; !exists {
		return "", false
	}
	switch d.ModelFieldStrategy {
	case "echo_logical":
		if rc == nil {
			return "", false
		}
		// Prefer the customer's literal request name if we recorded
		// it; otherwise the resolved logical model.
		if rc.RequestedModel != "" {
			return rc.RequestedModel, true
		}
		if rc.Model != "" {
			return rc.Model, true
		}
		return "", false
	case "redact":
		return "", true
	default:
		return "", false
	}
}
