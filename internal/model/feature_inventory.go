package model

import (
	"fmt"
	"net/http"
	"strings"
)

// Feature inventory — G6 ingress raw-first (design/G6-ingress-raw-first.md
// §2.2/§2.3, ADR-0009 §6/§8/§10).
//
// Decoders historically REJECTED request features outside their mapping
// vocabulary at decode time (400 before routing), which mis-hits native
// same-dialect passthrough: the raw bytes could have been forwarded
// verbatim, the gateway had no business judging body semantics. The
// raw-first migration turns those semantic hard-rejects into FACT
// REGISTRATION: the decoder records "the client sent feature X at path Y"
// here and lets the layers that actually know the selected channel decide —
// planner candidate admission (responsesadmit), dispatch final-selection
// contract enforcement, the transport convert-fallback guard, and the
// bridge's own fail-closed reject.
//
// Semantics:
//   - Only features the decoder does NOT recognize (or knows the bridge
//     cannot map) are registered. Normal content never lands here, so the
//     inventory stays small enough for DecisionTrace attributes.
//   - This is a request-scoped, gateway-process-internal record. It is NOT
//     a capability axis (Capability-Axis Freeze holds), does not enter
//     binding/contract schemas, and mirrors the rc.Hints.BuiltinTools
//     "record the fact, route layers decide" precedent.
//   - GeminiNativeParts and Hints.BuiltinTools remain separate during the
//     first batch (design §2.3: 并存不迁移); folding them into kinds
//     "gemini_part" / "builtin_tool" is a later, observability-safe step.
//     Commit D uses Kind="gemini_part" for the previously HARD-REJECTED
//     gemini part fields only (executableCode / codeExecutionResult /
//     unknown fields); the pre-existing GeminiNativeParts marker for
//     functionCall / functionResponse / fileData keeps its own channel.

// FeatureMark kinds. Values are stable strings — they surface in
// DecisionTrace attributes and metric labels.
const (
	// FeatureKindResponsesItem marks an OpenAI Responses input[] item type
	// outside the decoder/bridge mapping vocabulary (e.g. "web_search_call",
	// "computer_call", "item_reference", "mcp_call").
	FeatureKindResponsesItem = "responses_item"
	// FeatureKindGeminiPart marks a Gemini content part field outside the
	// decoder's mapping vocabulary (e.g. "executableCode",
	// "codeExecutionResult", or any unmodeled field name). Under raw_first
	// these ALSO fold into the existing rc.GeminiNativeParts marker so the
	// transport's established post-planner reject
	// (gemini_native_parts_require_passthrough) fail-closes every non-raw
	// path — the inventory mark is the fact register / observability side.
	FeatureKindGeminiPart = "gemini_part"
)

// FeatureMark is a single registered request fact: feature Kind/Value and
// the first path it appeared at (client-side JSON path, e.g. "$.input[3]").
type FeatureMark struct {
	Kind  string
	Value string
	Path  string
}

// FeatureInventory is an ordered, (Kind,Value)-deduped set of FeatureMarks.
// The zero value is ready to use. Stored by value on RequestContext, so
// Reset()'s whole-struct replacement clears it (pinned by
// TestRequestContext_Reset_ClearsFeatureInventory).
type FeatureInventory struct {
	Marks []FeatureMark
}

// Add registers a mark, deduping on (Kind,Value) — first-seen Path wins.
// Returns true when the mark was newly added (callers use this to keep
// per-request metric increments deduped).
func (f *FeatureInventory) Add(mark FeatureMark) bool {
	for _, got := range f.Marks {
		if got.Kind == mark.Kind && got.Value == mark.Value {
			return false
		}
	}
	f.Marks = append(f.Marks, mark)
	return true
}

// Empty reports whether no marks are registered.
func (f FeatureInventory) Empty() bool { return len(f.Marks) == 0 }

// Values returns the mark values of the given kind in first-seen order.
func (f FeatureInventory) Values(kind string) []string {
	var out []string
	for _, mark := range f.Marks {
		if mark.Kind == kind {
			out = append(out, mark.Value)
		}
	}
	return out
}

// MarksOf returns the marks of the given kind in first-seen order.
func (f FeatureInventory) MarksOf(kind string) []FeatureMark {
	var out []FeatureMark
	for _, mark := range f.Marks {
		if mark.Kind == kind {
			out = append(out, mark)
		}
	}
	return out
}

// First returns the first-seen mark of the given kind.
func (f FeatureInventory) First(kind string) (FeatureMark, bool) {
	for _, mark := range f.Marks {
		if mark.Kind == kind {
			return mark, true
		}
	}
	return FeatureMark{}, false
}

// ResponsesItemErrorParam derives the client-visible error param from a
// responses_item mark's Path: "$.input[3]" → "input[3].type" — the exact
// param the legacy decode-time reject produced, so the post-planner 4xx
// stays byte-compatible (design R5).
func (m FeatureMark) ResponsesItemErrorParam() string {
	return strings.TrimPrefix(m.Path, "$.") + ".type"
}

// UnsupportedResponsesItemTypeError builds the deterministic 4xx for a
// Responses input[] item type outside the gateway's mapping vocabulary.
// Code / type / param are byte-identical to the historical decode-time
// reject and to the bridge's own L3 fail-closed reject code
// (bridge/responseschat/request.go), so the raw-first migration moves
// WHERE the reject fires without changing how clients key off it.
//
// The MESSAGE was reworded by G6 commit C (错误文案归位): the legacy text
// blamed the "stateless responses_to_chat bridge" for every reject — but
// this error also fires at decode time on requests that would never route
// through that bridge, which misled operators during triage. The wording
// now states the two facts that hold on every path (gateway request
// parsing does not yet support the item type; the responses_to_chat
// bridge cannot map it) and deliberately does NOT promise raw-first
// passthrough behavior — whether a native route exists is a deployment
// question. Shared by all four reject paths, which therefore stay
// wording-identical by construction:
//   - ingress decode (legacy_reject / shadow modes),
//   - dispatch planner-error mapping (bridge-only candidates all rejected),
//   - dispatch final-selection enforcement (enforceResponsesContract),
//   - transport convert-fallback guard.
func UnsupportedResponsesItemTypeError(param, itemType string) *APIError {
	const code = "unsupported_responses_item_type"
	return &APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       code,
		Param:      param,
		Message:    fmt.Sprintf("%s: Responses input item type %q is not yet supported by gateway request parsing, and the responses_to_chat bridge cannot map it", code, itemType),
	}
}

// UnsupportedResponsesItemTypeErrorFromMark is the FeatureMark-shaped
// convenience wrapper used by the post-planner enforcement points.
func UnsupportedResponsesItemTypeErrorFromMark(mark FeatureMark) *APIError {
	return UnsupportedResponsesItemTypeError(mark.ResponsesItemErrorParam(), mark.Value)
}
