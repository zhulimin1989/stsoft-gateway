package response

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-26 #50 reproducer: Anthropic SSE message_start frame leaks
// the upstream msg_01XXX identifier to the client.
//
// disclosure_filter.FilterSSEChunkData inspects only top-level
// `model` and `system_fingerprint`. Anthropic message_start wraps
// everything inside `message.{id, model, ...}`, so neither field
// gets rewritten — the real upstream id (msg_01XXX) and the real
// upstream model (claude-sonnet-4-6-20250...) flow through to the
// client even under anonymized policy.
//
// For resale / multi-tenant deployments this breaks the gateway's
// "single brand" promise: customers can fingerprint the upstream
// vendor from the id format alone (Anthropic uses msg_01 prefix,
// OpenAI uses chatcmpl-, Gemini doesn't).
//
// Post-fix contract:
// - anonymized policy:
//   - message_start: message.id rewritten to gateway-derived value
//   - message_start: message.model rewritten per ModelFieldStrategy
//   - non-stream response body: top-level id rewritten (in addition
//     to top-level model)
// - transparent / debug policy: unchanged (preserve upstream id for
//   SRE)

const anthropicMessageStartChunk = `{
  "type": "message_start",
  "message": {
    "id": "msg_01ABCdef123456789",
    "type": "message",
    "role": "assistant",
    "model": "claude-sonnet-4-6-20250101",
    "content": [],
    "stop_reason": null,
    "stop_sequence": null,
    "usage": {"input_tokens": 12, "output_tokens": 1}
  }
}`

func TestFilterSSEChunkData_AnthropicMessageStart_Anonymized_IDRewritten(t *testing.T) {
	rc := &model.RequestContext{
		RequestID:      "11111111-2222-3333-4444-555555555555",
		RequestedModel: "claude-opus",
	}
	d := configsync.AnonymizedDisclosure
	out := FilterSSEChunkData([]byte(anthropicMessageStartChunk), rc, d)

	var payload map[string]any
	if err := json.Unmarshal(out, &payload); err != nil {
		t.Fatalf("filtered chunk must remain valid JSON; got %s (err=%v)", out, err)
	}
	msg, ok := payload["message"].(map[string]any)
	if !ok {
		t.Fatalf("message field lost during rewrite; got %s", out)
	}
	gotID, _ := msg["id"].(string)
	if gotID == "msg_01ABCdef123456789" {
		t.Fatalf("upstream id leaked under anonymized policy; got id=%q", gotID)
	}
	if !strings.HasPrefix(gotID, "msg_") {
		t.Errorf("rewritten id must keep msg_ prefix (Anthropic wire-shape spec); got %q", gotID)
	}
	// Model also rewritten under echo_logical strategy.
	if gotModel, _ := msg["model"].(string); gotModel == "claude-sonnet-4-6-20250101" {
		t.Errorf("upstream model leaked; got %q", gotModel)
	}
	if gotModel, _ := msg["model"].(string); gotModel != "claude-opus" {
		t.Errorf("model: got %q, want claude-opus (logical from rc.RequestedModel)", gotModel)
	}
}

func TestFilterSSEChunkData_AnthropicMessageStart_Transparent_Unchanged(t *testing.T) {
	rc := &model.RequestContext{
		RequestID:      "11111111-2222-3333-4444-555555555555",
		RequestedModel: "claude-opus",
	}
	d := configsync.ResolvedDisclosure{
		PassThroughSystemFingerprint: true,
		ModelFieldStrategy:           "echo_upstream",
	}
	out := FilterSSEChunkData([]byte(anthropicMessageStartChunk), rc, d)
	// Transparent mode short-circuits — bytes must be identical input.
	if string(out) != anthropicMessageStartChunk {
		t.Fatalf("transparent policy must NOT rewrite anything;\n got: %s\nwant: %s", out, anthropicMessageStartChunk)
	}
}

func TestFilterSSEChunkData_AnthropicMessageStart_Anonymized_StableIDAcrossCallsSameRC(t *testing.T) {
	// Same rc → same rewritten id (so if the same chunk gets re-filtered
	// for some reason, or if other id-bearing artifacts exist in the
	// future, they all line up).
	rc := &model.RequestContext{RequestID: "11111111-2222-3333-4444-555555555555"}
	d := configsync.AnonymizedDisclosure

	out1 := FilterSSEChunkData([]byte(anthropicMessageStartChunk), rc, d)
	out2 := FilterSSEChunkData([]byte(anthropicMessageStartChunk), rc, d)

	extract := func(b []byte) string {
		var p map[string]any
		_ = json.Unmarshal(b, &p)
		msg, _ := p["message"].(map[string]any)
		id, _ := msg["id"].(string)
		return id
	}
	if extract(out1) != extract(out2) {
		t.Fatalf("rewritten id must be stable for same rc; got %q vs %q", extract(out1), extract(out2))
	}
}

// Non-message_start Anthropic chunks (content_block_delta, message_delta,
// content_block_stop, message_stop) carry NO id/model fields, so the
// filter must leave them untouched even under anonymized policy.
func TestFilterSSEChunkData_AnthropicContentBlockDelta_AnonymizedNoOp(t *testing.T) {
	chunk := `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`
	d := configsync.AnonymizedDisclosure
	out := FilterSSEChunkData([]byte(chunk), &model.RequestContext{}, d)
	if string(out) != chunk {
		t.Fatalf("non-message_start chunk must be unchanged; got: %s\nwant: %s", out, chunk)
	}
}

// FilterJSONResponseBody on a non-stream Anthropic response body must
// rewrite the top-level id (where the leak lives in non-stream mode).
const anthropicNonStreamResponseBody = `{
  "id": "msg_01XYZpqr987654321",
  "type": "message",
  "role": "assistant",
  "model": "claude-sonnet-4-6-20250101",
  "content": [{"type":"text","text":"hi"}],
  "stop_reason": "end_turn",
  "stop_sequence": null,
  "usage": {"input_tokens": 12, "output_tokens": 1}
}`

func TestFilterJSONResponseBody_Anthropic_Anonymized_TopLevelIDRewritten(t *testing.T) {
	rc := &model.RequestContext{
		RequestID:      "11111111-2222-3333-4444-555555555555",
		RequestedModel: "claude-opus",
	}
	d := configsync.AnonymizedDisclosure
	out := FilterJSONResponseBody([]byte(anthropicNonStreamResponseBody), rc, d)

	var payload map[string]any
	if err := json.Unmarshal(out, &payload); err != nil {
		t.Fatalf("filtered body must remain valid JSON; got %s (err=%v)", out, err)
	}
	gotID, _ := payload["id"].(string)
	if gotID == "msg_01XYZpqr987654321" {
		t.Fatalf("upstream id leaked in non-stream response; got %q", gotID)
	}
	if !strings.HasPrefix(gotID, "msg_") {
		t.Errorf("rewritten id must keep msg_ prefix; got %q", gotID)
	}
	// Model rewrite via existing logic still works.
	if gotModel, _ := payload["model"].(string); gotModel != "claude-opus" {
		t.Errorf("model: got %q, want claude-opus", gotModel)
	}
}

// OpenAI-shape SSE chunk (the legacy disclosure_filter test surface)
// must still work — model and system_fingerprint at top level rewritten,
// nothing else touched.
func TestFilterSSEChunkData_OpenAI_Anonymized_StillWorks(t *testing.T) {
	chunk := `{"id":"chatcmpl-abc","object":"chat.completion.chunk","model":"gpt-4o-2024-08-06","system_fingerprint":"fp_xxx","choices":[{"index":0,"delta":{"content":"hi"}}]}`
	rc := &model.RequestContext{RequestID: "req-1", RequestedModel: "gpt-4o"}
	d := configsync.AnonymizedDisclosure
	out := FilterSSEChunkData([]byte(chunk), rc, d)
	if strings.Contains(string(out), "fp_xxx") {
		t.Errorf("system_fingerprint must be stripped; got %s", out)
	}
	if strings.Contains(string(out), "gpt-4o-2024-08-06") {
		t.Errorf("upstream model must be rewritten; got %s", out)
	}
}
