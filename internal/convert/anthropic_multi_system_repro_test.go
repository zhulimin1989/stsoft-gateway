package convert

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-26 #57 reproducer: splitSystemMessages overwrites
// systemContent on every loop iteration, so when an OpenAI request
// carries multiple system messages (common pattern: system #1 = role
// definition, system #2 = runtime RAG/user-prefs/safety) only the LAST
// one survives the OpenAI→Anthropic conversion. The first system
// message — typically the role/persona constraint — silently
// vanishes.
//
// Post-fix contract:
// - 0 system messages → systemContent is nil (unchanged)
// - 1 system message → systemContent is the original Content
//   bytewise (unchanged, zero-overhead happy path)
// - N system messages, all plain strings → joined with "\n\n",
//   re-marshalled as a single JSON string
// - N system messages, any non-string content (multimodal /
//   content-block array) → built as Anthropic's
//   array-of-content-blocks form, in original order

func TestSplitSystemMessages_MultipleStrings_AllPreserved(t *testing.T) {
	messages := []model.StandardMessage{
		{Role: "system", Content: jsonStr("You are a helpful assistant.")},
		{Role: "system", Content: jsonStr("Cite sources when possible.")},
		{Role: "user", Content: jsonStr("Hi.")},
	}
	systemContent, nonSystem := splitSystemMessages(messages)

	if len(nonSystem) != 1 || nonSystem[0].Role != "user" {
		t.Fatalf("non-system messages wrong: %+v", nonSystem)
	}

	var got string
	if err := json.Unmarshal(systemContent, &got); err != nil {
		t.Fatalf("expected joined string content; unmarshal err=%v body=%s", err, systemContent)
	}
	if !strings.Contains(got, "helpful assistant") {
		t.Errorf("first system message lost (this is the #57 bug); got %q", got)
	}
	if !strings.Contains(got, "Cite sources") {
		t.Errorf("second system message lost; got %q", got)
	}
	// Order preserved.
	if strings.Index(got, "helpful assistant") > strings.Index(got, "Cite sources") {
		t.Errorf("system message order reversed; got %q", got)
	}
	// Separator pinned so future formatter tweaks don't silently change
	// what the upstream sees.
	if got != "You are a helpful assistant.\n\nCite sources when possible." {
		t.Errorf("expected exact concatenation; got %q", got)
	}
}

func TestSplitSystemMessages_SingleString_BytewiseUnchanged(t *testing.T) {
	// Single system message: must pass through with NO re-marshal —
	// preserves any existing wire shape (cache_control, raw bytes,
	// etc.) byte-for-byte.
	raw := json.RawMessage(`"You are a helpful assistant."`)
	messages := []model.StandardMessage{
		{Role: "system", Content: raw},
		{Role: "user", Content: jsonStr("Hi.")},
	}
	systemContent, _ := splitSystemMessages(messages)
	if string(systemContent) != string(raw) {
		t.Fatalf("single system message must round-trip byte-for-byte; got %s, want %s", systemContent, raw)
	}
}

func TestSplitSystemMessages_NoSystem_NilContent(t *testing.T) {
	messages := []model.StandardMessage{
		{Role: "user", Content: jsonStr("Hi.")},
	}
	systemContent, _ := splitSystemMessages(messages)
	if systemContent != nil {
		t.Fatalf("no system messages → nil systemContent; got %s", systemContent)
	}
}

func TestSplitSystemMessages_MultipleWithBlockArray_BuildsAnthropicArrayForm(t *testing.T) {
	// One system is plain string, another is a content-block array
	// (e.g. with cache_control). Result MUST be an Anthropic array
	// preserving every entry's structure — flattening the second into
	// its constituent blocks, wrapping the string as a text block.
	first := json.RawMessage(`"Always reply concisely."`)
	second := json.RawMessage(`[{"type":"text","text":"Use citations.","cache_control":{"type":"ephemeral"}}]`)
	messages := []model.StandardMessage{
		{Role: "system", Content: first},
		{Role: "system", Content: second},
		{Role: "user", Content: jsonStr("Hi.")},
	}
	systemContent, _ := splitSystemMessages(messages)

	var arr []map[string]any
	if err := json.Unmarshal(systemContent, &arr); err != nil {
		t.Fatalf("expected array-of-blocks; unmarshal err=%v body=%s", err, systemContent)
	}
	if len(arr) != 2 {
		t.Fatalf("expected 2 blocks (string wrapped + array flattened); got %d (%s)", len(arr), systemContent)
	}
	if arr[0]["type"] != "text" || arr[0]["text"] != "Always reply concisely." {
		t.Errorf("block[0] = %+v; want wrapped text block", arr[0])
	}
	if arr[1]["type"] != "text" || arr[1]["text"] != "Use citations." {
		t.Errorf("block[1] = %+v; want flattened content block", arr[1])
	}
	if cc, _ := arr[1]["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
		t.Errorf("cache_control lost from second block; got %+v", arr[1])
	}
}

func TestSplitSystemMessages_OrderingAcrossUserInterleavedSystems(t *testing.T) {
	// System messages aren't always contiguous — some OpenAI clients
	// interleave system between user/assistant for context-switching.
	// Order of system messages MUST be preserved in their original
	// appearance order, and non-system messages MUST also retain order.
	messages := []model.StandardMessage{
		{Role: "system", Content: jsonStr("sys-A")},
		{Role: "user", Content: jsonStr("u1")},
		{Role: "system", Content: jsonStr("sys-B")},
		{Role: "assistant", Content: jsonStr("a1")},
		{Role: "system", Content: jsonStr("sys-C")},
		{Role: "user", Content: jsonStr("u2")},
	}
	systemContent, nonSystem := splitSystemMessages(messages)

	var got string
	_ = json.Unmarshal(systemContent, &got)
	if got != "sys-A\n\nsys-B\n\nsys-C" {
		t.Errorf("system order wrong; got %q want sys-A\\n\\nsys-B\\n\\nsys-C", got)
	}
	if len(nonSystem) != 3 || nonSystem[0].Role != "user" || nonSystem[1].Role != "assistant" || nonSystem[2].Role != "user" {
		t.Errorf("non-system order wrong; got %+v", nonSystem)
	}
}

// helper
func jsonStr(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}
